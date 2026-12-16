package commands

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

type preflightCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // "ok", "fail", "warn"
	Message string `json:"message"`
}

func newPreflightCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "preflight [repo]",
		Short: "Verify system readiness for an investigation",
		Long: `Run pre-flight checks without triggering an investigation.
Verifies API, Temporal, workers, environment, and optionally repo access.

Examples:
  reposwarm preflight              # System readiness check
  reposwarm preflight is-odd       # Check system + repo accessibility`,
		Args: friendlyMaxArgs(1, "reposwarm preflight [repo]\n\nExample:\n  reposwarm preflight is-odd"),
		RunE: func(cmd *cobra.Command, args []string) error {
			repo := ""
			if len(args) > 0 {
				repo = args[0]
			}

			chosen := ""
			if cfg, err := config.Load(); err == nil {
				chosen = cfg.ChosenModel()
			}
			checks := runPreflightChecks(repo, chosen)

			if flagJSON {
				ok, warn, fail := 0, 0, 0
				for _, c := range checks {
					switch c.Status {
					case "ok":
						ok++
					case "warn":
						warn++
					case "fail":
						fail++
					}
				}
				return output.JSON(map[string]any{
					"checks": checks,
					"ready":  fail == 0,
					"ok":     ok,
					"warn":   warn,
					"fail":   fail,
					"repo":   repo,
				})
			}

			F := output.F
			title := "Pre-Flight Check: system"
			if repo != "" {
				title = fmt.Sprintf("Pre-Flight Check: %s", repo)
			}
			F.Section(title)

			fail := 0
			for _, c := range checks {
				switch c.Status {
				case "ok":
					F.Printf("  %s %s: %s\n", output.Green("[OK]"), c.Name, c.Message)
				case "warn":
					F.Printf("  %s %s: %s\n", output.Yellow("[WARN]"), c.Name, c.Message)
				case "fail":
					F.Printf("  %s %s: %s\n", output.Red("[FAIL]"), c.Name, c.Message)
					fail++
				}
			}

			F.Println()
			if fail > 0 {
				F.Error(fmt.Sprintf("System not ready — %d issue(s) to resolve", fail))
			} else {
				F.Success("Ready to investigate ✅")
			}
			return nil
		},
	}

	return cmd
}

// model is the model the run will send ("" for none); the preflight command
// passes the saved choice.
func runPreflightChecks(repo, model string) []preflightCheck {
	var checks []preflightCheck

	// 1. API health
	client, err := getClient()
	if err != nil {
		checks = append(checks, preflightCheck{"API", "fail", fmt.Sprintf("cannot create client: %s", err)})
		return checks
	}

	start := time.Now()
	health, err := client.Health(ctx())
	latency := time.Since(start)
	if err != nil {
		checks = append(checks, preflightCheck{"API", "fail", fmt.Sprintf("unreachable: %s", err)})
		return checks
	}
	checks = append(checks, preflightCheck{"API", "ok", fmt.Sprintf("healthy (%dms)", latency.Milliseconds())})

	// 2. Temporal
	if health.Temporal.Connected {
		checks = append(checks, preflightCheck{"Temporal", "ok", "connected"})
	} else {
		checks = append(checks, preflightCheck{"Temporal", "fail", "not connected"})
	}

	// 3. Workers — for Docker installs, check container status directly
	cfg, cfgErr := config.Load()
	isDocker := cfgErr == nil && (cfg.IsDockerInstall() || bootstrap.IsDockerInstall(cfg.EffectiveInstallDir()))

	workers := gatherWorkerInfo(client)
	var view workerView
	if !isDocker {
		view = loadWorkerView(client, workers)
	}
	if view.Remote {
		checks = append(checks, remoteWorkerCheck(health))
		checks = append(checks, preflightCheck{"Worker env", "warn", remoteNotChecked})
	} else {
		checks = append(checks, localWorkerCheck(cfg, isDocker, workers, health.Temporal.TaskQueue))
		checks = append(checks, workerEnvCheck(cfg, cfgErr, isDocker, view))
	}

	// 5. Repo access (if specified)
	if repo != "" {
		repoCheck := checkRepoAccess(repo)
		checks = append(checks, repoCheck)
	}

	// 6. Arch-hub target — verify repo exists and git token can push to it
	checks = append(checks, checkArchHub(cfg, cfgErr, isDocker, view)...)

	// 7. Model the run will send: model (--model or the saved choice), else
	// none, and the worker uses its own.
	if model == "" {
		model = config.WorkerOwnModel
	}
	checks = append(checks, preflightCheck{"Model", "ok", model})

	return checks
}

// localWorkerCheck judges a worker the API (or Docker) can see directly.
func localWorkerCheck(cfg *config.Config, isDocker bool, workers []api.WorkerInfo, queue string) preflightCheck {
	healthy := 0
	if isDocker {
		// Overlay real Docker container status
		dockerServices, _ := bootstrap.DockerComposeServices(cfg.EffectiveInstallDir())
		for _, ds := range dockerServices {
			if ds.Service == "worker" && ds.State == "running" {
				healthy = 1
				for i := range workers {
					workers[i].Status = "healthy"
				}
				break
			}
		}
	} else {
		for _, w := range workers {
			if w.Status == "healthy" {
				healthy++
			}
		}
	}

	if healthy > 0 {
		return preflightCheck{"Workers", "ok", fmt.Sprintf("%d healthy on %s", healthy, queue)}
	}
	if len(workers) == 0 {
		return preflightCheck{"Workers", "fail", "no workers detected"}
	}
	var reasons []string
	for _, w := range workers {
		if w.Status != "healthy" {
			reason := fmt.Sprintf("%s: %s", w.Name, w.Status)
			if len(w.EnvErrors) > 0 {
				reason += fmt.Sprintf(" (missing: %s)", strings.Join(w.EnvErrors, ", "))
			}
			reasons = append(reasons, reason)
		}
	}
	return preflightCheck{"Workers", "fail", fmt.Sprintf("0 of %d healthy on %s\n       %s",
		len(workers), queue, strings.Join(reasons, "\n       "))}
}

// workerEnvCheck checks that the worker has every required setting. Docker
// installs read the local worker.env and container; others ask the API which
// keys are set (names only).
func workerEnvCheck(cfg *config.Config, cfgErr error, isDocker bool, view workerView) preflightCheck {
	envSet := view.Set
	if isDocker {
		envSet = make(map[string]bool)
		workerEnv, _ := bootstrap.ReadWorkerEnvFile(cfg.EffectiveInstallDir())
		containerEnv, _ := bootstrap.DockerServiceEnv(cfg.EffectiveInstallDir(), "worker")
		for _, m := range []map[string]string{workerEnv, containerEnv} {
			for k, v := range m {
				if v != "" {
					envSet[k] = true
				}
			}
		}
	} else if !view.EnvRead {
		return preflightCheck{"Worker env", "warn", "could not check (API endpoint unavailable)"}
	}

	required := map[string]bool{}
	if cfgErr == nil {
		for _, req := range config.RequiredEnvVarsWithGit(&cfg.ProviderConfig, cfg.GitProvider) {
			if req.Required {
				required[req.Key] = true
			}
		}
	}
	if len(required) == 0 {
		// Fallback: at minimum check for a model var
		required["ANTHROPIC_MODEL"] = true
	}

	var missing []string
	for req := range required {
		if !envSet[req] {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return preflightCheck{"Worker env", "fail", fmt.Sprintf("missing: %s", strings.Join(missing, ", "))}
	}
	return preflightCheck{"Worker env", "ok", "all required vars set"}
}

func checkRepoAccess(repo string) preflightCheck {
	// Try GitHub first
	urls := []string{
		fmt.Sprintf("https://github.com/%s", repo),
		fmt.Sprintf("https://api.github.com/repos/%s", repo),
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for _, url := range urls {
		req, _ := http.NewRequestWithContext(context.Background(), "HEAD", url, nil)
		if req == nil {
			continue
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 400 {
				return preflightCheck{"Repository", "ok", fmt.Sprintf("accessible (%s)", url)}
			}
		}
	}

	// If repo has no slash, it's just a name — try looking up the URL from the API
	if !strings.Contains(repo, "/") {
		// Try fetching the repo's URL from the RepoSwarm API
		if apiClient, err := getClient(); err == nil {
			var repoResp struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			}
			if err := apiClient.Get(context.Background(), "/repos/"+api.PathSegment(repo), &repoResp); err == nil && repoResp.URL != "" {
				// Extract owner/repo from the URL
				if strings.Contains(repoResp.URL, "github.com/") {
					parts := strings.TrimPrefix(repoResp.URL, "https://github.com/")
					parts = strings.TrimPrefix(parts, "http://github.com/")
					parts = strings.TrimSuffix(parts, ".git")
					if strings.Contains(parts, "/") {
						// Re-check with the full owner/repo
						return checkRepoAccess(parts)
					}
				}
			}
		}
		return preflightCheck{"Repository", "warn", fmt.Sprintf("'%s' — cannot verify accessibility (no owner/repo format)", repo)}
	}

	return preflightCheck{"Repository", "warn", fmt.Sprintf("could not verify access to '%s'", repo)}
}

func checkArchHub(cfg *config.Config, cfgErr error, isDocker bool, view workerView) []preflightCheck {
	var checks []preflightCheck

	if !isDocker {
		return []preflightCheck{archHubFromAPI(view)}
	}

	// Docker installs: read the local worker env (values stay on this host)
	env := map[string]string{}
	if cfgErr == nil {
		workerEnv, _ := bootstrap.ReadWorkerEnvFile(cfg.EffectiveInstallDir())
		for k, v := range workerEnv {
			env[k] = v
		}
		containerEnv, _ := bootstrap.DockerServiceEnv(cfg.EffectiveInstallDir(), "worker")
		for k, v := range containerEnv {
			env[k] = v
		}
	}

	baseURL := env["ARCH_HUB_BASE_URL"]
	repoName := env["ARCH_HUB_REPO_NAME"]
	if repoName == "" {
		repoName = "architecture-hub" // worker default
	}
	archHubMode := env["ARCH_HUB_MODE"]

	// Local mode: just verify ARCH_HUB_LOCAL_PATH is set
	if archHubMode == "local" {
		localPath := env["ARCH_HUB_LOCAL_PATH"]
		if localPath == "" {
			checks = append(checks, preflightCheck{
				"Arch-hub",
				"fail",
				"ARCH_HUB_MODE=local but ARCH_HUB_LOCAL_PATH not set",
			})
			return checks
		}
		checks = append(checks, preflightCheck{
			"Arch-hub",
			"ok",
			fmt.Sprintf("local mode (container path: %s)", localPath),
		})
		return checks
	}

	// Check 1: ARCH_HUB_BASE_URL is configured (not default placeholder)
	if baseURL == "" || baseURL == "https://github.com/your-org" {
		checks = append(checks, preflightCheck{
			"Arch-hub",
			"fail",
			"ARCH_HUB_BASE_URL not configured — investigation results won't be saved to git\n" +
				"       Fix: reposwarm config worker-env set ARCH_HUB_BASE_URL https://github.com/YOUR-ORG\n" +
				"       Or re-run setup: reposwarm new --local --arch-hub-url https://github.com/YOUR-ORG",
		})
		return checks
	}

	// Check 2: Resolve the full repo path and verify it exists
	// Extract owner/repo from base URL + repo name
	fullRepoURL := fmt.Sprintf("%s/%s", strings.TrimSuffix(baseURL, "/"), repoName)

	// Try to access via GitHub API
	ownerRepo := ""
	if strings.Contains(fullRepoURL, "github.com/") {
		parts := strings.SplitN(strings.TrimPrefix(fullRepoURL, "https://github.com/"), "/", 3)
		if len(parts) >= 2 {
			ownerRepo = parts[0] + "/" + parts[1]
		}
	}

	if ownerRepo == "" {
		checks = append(checks, preflightCheck{"Arch-hub", "warn", fmt.Sprintf("cannot parse owner/repo from '%s'", fullRepoURL)})
		return checks
	}

	// Check 3: Verify repo exists and is accessible
	gitToken := env["GITHUB_TOKEN"]
	httpClient := &http.Client{Timeout: 10 * time.Second}

	apiURL := fmt.Sprintf("https://api.github.com/repos/%s", ownerRepo)
	req, _ := http.NewRequestWithContext(context.Background(), "GET", apiURL, nil)
	if req != nil {
		if gitToken != "" {
			req.Header.Set("Authorization", "token "+gitToken)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			checks = append(checks, preflightCheck{"Arch-hub", "fail", fmt.Sprintf("cannot reach %s: %s", ownerRepo, err)})
			return checks
		}
		resp.Body.Close()

		if resp.StatusCode == 404 {
			msg := fmt.Sprintf("repo '%s' not found", ownerRepo)
			if gitToken == "" {
				msg += " (no GITHUB_TOKEN — may need auth for private repos)"
			}
			checks = append(checks, preflightCheck{"Arch-hub", "fail", msg})
			return checks
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			checks = append(checks, preflightCheck{"Arch-hub", "fail", fmt.Sprintf("auth failed for '%s' (HTTP %d) — check GITHUB_TOKEN permissions", ownerRepo, resp.StatusCode)})
			return checks
		}
		if resp.StatusCode >= 400 {
			checks = append(checks, preflightCheck{"Arch-hub", "fail", fmt.Sprintf("unexpected HTTP %d for '%s'", resp.StatusCode, ownerRepo)})
			return checks
		}
	}

	// Check 4: Verify push access (check repo permissions)
	if gitToken != "" {
		apiURL := fmt.Sprintf("https://api.github.com/repos/%s", ownerRepo)
		req, _ := http.NewRequestWithContext(context.Background(), "GET", apiURL, nil)
		if req != nil {
			req.Header.Set("Authorization", "token "+gitToken)
			req.Header.Set("Accept", "application/vnd.github.v3+json")
			resp, err := httpClient.Do(req)
			if err == nil {
				defer resp.Body.Close()
				// GitHub returns permissions in the repo response
				// We'd need to parse JSON, but for now existence + auth is good enough
				checks = append(checks, preflightCheck{
					"Arch-hub",
					"ok",
					fmt.Sprintf("'%s' accessible with token", ownerRepo),
				})
				return checks
			}
		}
	}

	checks = append(checks, preflightCheck{
		"Arch-hub",
		"ok",
		fmt.Sprintf("'%s' exists (push access not verified — no GITHUB_TOKEN)", ownerRepo),
	})
	return checks
}

// archHubFromAPI checks the arch-hub settings the API reports as set. It
// sees key names only, so it cannot test the hub repo itself.
func archHubFromAPI(view workerView) preflightCheck {
	switch {
	case view.Remote:
		return preflightCheck{"Arch-hub", "warn", remoteNotChecked}
	case !view.EnvRead:
		return preflightCheck{"Arch-hub", "warn", "could not check (API endpoint unavailable)"}
	case view.Set["ARCH_HUB_LOCAL_PATH"]:
		return preflightCheck{"Arch-hub", "ok", "ARCH_HUB_LOCAL_PATH set"}
	case view.Set["ARCH_HUB_BASE_URL"]:
		return preflightCheck{"Arch-hub", "ok", "ARCH_HUB_BASE_URL set (hub repo access not verified)"}
	}
	return preflightCheck{"Arch-hub", "fail",
		"ARCH_HUB_BASE_URL not configured — investigation results won't be saved to git\n" +
			"       Fix: reposwarm config worker-env set ARCH_HUB_BASE_URL https://github.com/YOUR-ORG\n" +
			"       Or re-run setup: reposwarm new --local --arch-hub-url https://github.com/YOUR-ORG"}
}
