package commands

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

var knownServices = []string{"api", "worker", "temporal", "ui"}

// resolveInstallDir finds the local installation directory.
// Checks the configured installDir first, then tries cwd and cwd/reposwarm.
// Supports both local (api/ + worker/ subdirs) and Docker-only (temporal/docker-compose.yml) installs.
// Updates config if found in an alternative location.
func resolveInstallDir(cfg *config.Config) (string, error) {
	installDir := cfg.EffectiveInstallDir()
	if flagVerbose {
		output.F.Info(fmt.Sprintf("[verbose] Checking installDir: %s", installDir))
		output.F.Info(fmt.Sprintf("[verbose]   IsLocalInstall (api/ or worker/): %v", bootstrap.IsLocalInstall(installDir)))
		output.F.Info(fmt.Sprintf("[verbose]   IsDockerInstall (temporal/docker-compose.yml): %v", bootstrap.IsDockerInstall(installDir)))
	}
	if bootstrap.IsLocalInstall(installDir) || bootstrap.IsDockerInstall(installDir) {
		return installDir, nil
	}

	cwd, _ := os.Getwd()
	for _, candidate := range []string{cwd, filepath.Join(cwd, "reposwarm")} {
		if flagVerbose {
			output.F.Info(fmt.Sprintf("[verbose] Checking candidate: %s", candidate))
			output.F.Info(fmt.Sprintf("[verbose]   IsLocalInstall: %v, IsDockerInstall: %v", bootstrap.IsLocalInstall(candidate), bootstrap.IsDockerInstall(candidate)))
		}
		// Not only by the names of its folders: this can be a project of the user.
		if bootstrap.IsInstallFolder(candidate, toBsConfig(cfg)) {
			cfg.InstallDir = candidate
			// cfg may hold env overrides, which are for this run only:
			// save the new dir in a copy read from the file.
			if fileCfg, err := config.LoadFile(); err == nil {
				fileCfg.InstallDir = candidate
				_ = config.Save(fileCfg)
			}
			return candidate, nil
		}
	}

	return "", fmt.Errorf("no local installation found at %s (checked for api/, worker/ subdirs and temporal/docker-compose.yml)\nRun 'reposwarm new --local' to set up, or set it with: reposwarm config set installDir /path/to/install", installDir)
}

func newServicesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "services",
		Short: "Show all running RepoSwarm services",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Check if this is a Docker install — use docker compose ps directly
			cfg, _ := config.Load()
			if cfg != nil {
				installDir := cfg.EffectiveInstallDir()
				if (cfg.IsDockerInstall() || bootstrap.IsDockerInstall(installDir)) {
					return showDockerServices(installDir)
				}
			}

			client, err := getClient()
			if err != nil {
				return err
			}

			var services []api.ServiceInfo
			if err := client.Get(ctx(), "/services", &services); err != nil {
				return fmt.Errorf("failed to list services: %w", err)
			}

			if flagJSON {
				return output.JSON(services)
			}

			F := output.F
			running := 0
			for _, s := range services {
				if s.Status == "running" {
					running++
				}
			}
			F.Section(fmt.Sprintf("Services (%d/%d running)", running, len(services)))

			headers := []string{"Service", "PID", "Status", "Port", "Manager"}
			var rows [][]string
			for _, s := range services {
				pid := "—"
				if s.PID > 0 {
					pid = fmt.Sprint(s.PID)
				}
				statusStr := s.Status
				switch s.Status {
				case "running":
					statusStr = output.Green("running")
				case "stopped":
					statusStr = output.Dim("stopped")
				}
				port := "—"
				if s.Port > 0 {
					port = fmt.Sprint(s.Port)
				}
				manager := s.Manager
				if manager == "" {
					manager = "—"
				}
				rows = append(rows, []string{s.Name, pid, statusStr, port, manager})
			}

			output.Table(headers, rows)
			F.Println()
			return nil
		},
	}
	return cmd
}

func showDockerServices(installDir string) error {
	services, err := bootstrap.DockerComposeServices(installDir)
	if err != nil {
		return fmt.Errorf("failed to list Docker services: %w", err)
	}

	if flagJSON {
		return output.JSON(services)
	}

	F := output.F
	running := 0
	for _, s := range services {
		if s.State == "running" {
			running++
		}
	}
	F.Section(fmt.Sprintf("Services (%d/%d running) — Docker Compose", running, len(services)))

	cfg, _ := config.Load()

	headers := []string{"Service", "Container", "Status", "Health", "URL"}
	var rows [][]string
	for _, s := range services {
		stateStr := s.State
		switch s.State {
		case "running":
			stateStr = output.Green("running")
		case "exited":
			stateStr = output.Red("exited")
		case "restarting":
			stateStr = output.Yellow("restarting")
		}
		health := s.Health
		if health == "" {
			health = "—"
		} else if health == "healthy" {
			health = output.Green("healthy")
		} else if health == "unhealthy" {
			health = output.Red("unhealthy")
		}

		// Build URL from service name and config ports
		url := "—"
		if s.State == "running" && cfg != nil {
			switch s.Service {
			case "ui":
				url = fmt.Sprintf("http://localhost:%s", cfg.EffectiveUIPort())
			case "api":
				url = fmt.Sprintf("http://localhost:%s", cfg.EffectiveAPIPort())
			case "temporal-ui":
				url = fmt.Sprintf("http://localhost:%s", cfg.EffectiveTemporalUIPort())
			}
		}

		rows = append(rows, []string{s.Service, s.Name, stateStr, health, url})
	}

	output.Table(headers, rows)
	F.Println()
	return nil
}
func newRestartCmd() *cobra.Command {
	var wait bool
	var timeout int
	var local bool

	cmd := &cobra.Command{
		Use:   "restart [service]",
		Short: "Restart one or all RepoSwarm services",
		Long: `Restart a RepoSwarm service or all services. Tries the API first,
falls back to local process management if the API is unreachable.

Examples:
  reposwarm restart           # Restart all services
  reposwarm restart worker    # Restart the worker
  reposwarm restart api       # Restart the API server
  reposwarm restart --local   # Force local restart`,
		Args: friendlyMaxArgs(1, "reposwarm restart [service]\n\nServices: api, worker, temporal, ui\n\nExample:\n  reposwarm restart worker"),
		RunE: func(cmd *cobra.Command, args []string) error {
			services := knownServices
			if len(args) > 0 {
				svc := args[0]
				if !isKnownService(svc) {
					return fmt.Errorf("unknown service: %s (must be one of: %s)",
						svc, strings.Join(knownServices, ", "))
				}
				services = []string{svc}
			}

			// For Docker installs, always use local restart (docker compose up --force-recreate)
			// The API restart endpoint uses plain "docker restart" which doesn't re-read
			// env_file changes. Local restart uses --force-recreate which applies new env vars.
			cfg, cfgErr := config.Load()
			isDocker := cfgErr == nil && (cfg.IsDockerInstall() || bootstrap.IsDockerInstall(cfg.EffectiveInstallDir()))
			if isDocker || slices.Contains(services, "worker") && runsOurWorker(cfg) {
				local = true
			}

			// Before the API or this command stops anything.
			if len(args) == 0 {
				if err := checkPortsForRestart(cfg); err != nil {
					if flagJSON {
						var results []map[string]any
						for _, svc := range services {
							results = append(results, map[string]any{"service": svc, "status": "error", "error": err.Error(), "mode": "local"})
						}
						_ = output.JSON(results)
					}
					return err
				}
			}

			// Try API first
			if !local {
				client, err := getClient()
				if err == nil {
					apiWorked := true
					var results []map[string]any
					for _, svc := range services {
						var resp map[string]any
						err := client.Post(ctx(), "/services/"+svc+"/restart", nil, &resp)

						result := map[string]any{"service": svc}
						if err != nil {
							result["status"] = "error"
							result["error"] = err.Error()
							apiWorked = false
						} else {
							result["status"] = resp["status"]
							result["pid"] = resp["pid"]
						}
						results = append(results, result)

						if !flagJSON {
							if err != nil {
								output.F.Printf("  %s %s: %v\n", output.Red("✗"), svc, err)
							} else {
								output.F.Printf("  %s %s restarted", output.Green("✓"), svc)
								if pid, ok := resp["pid"]; ok && pid != nil && pid != float64(0) {
									output.F.Printf(" (PID %.0f)", pid)
								}
								fmt.Println()
							}
						}
					}

					if apiWorked {
						if wait && !flagJSON {
							output.F.Info("Waiting for healthy...")
							deadline := time.Now().Add(time.Duration(timeout) * time.Second)
							for time.Now().Before(deadline) {
								_, err := client.Health(ctx())
								if err == nil {
									output.Successf("Services healthy")
									break
								}
								time.Sleep(2 * time.Second)
							}
						}
						if flagJSON {
							return output.JSON(results)
						}
						return nil
					}
					// Some services failed via API — fall through to local
					if !flagJSON {
						output.F.Warning("Some services failed via API, falling back to local restart...")
					}
				} else if !flagJSON {
					output.F.Warning("API unreachable, using local restart...")
				}
			}

			// Local fallback. A service that did not restart (a refusal such
			// as the DynamoDB Local check) is shown, kept in the JSON, and
			// makes the command fail.
			var results []map[string]any
			var failed []string
			defer sayWhatRunsWhenBrokenOff(cfg, services)()
			if len(args) == 0 {
				services = restartOrder(cfg)
			}
			for _, svc := range services {
				if note, err := restartLocalWithWait(svc, wait, timeout); err != nil {
					failed = append(failed, svc)
					results = append(results, map[string]any{"service": svc, "status": "error", "error": err.Error(), "mode": "local"})
					if !flagJSON {
						output.F.Printf("  %s %s: %v\n", output.Red("✗"), svc, err)
					}
				} else {
					result := map[string]any{"service": svc, "status": "restarted", "mode": "local"}
					if note != "" {
						result["note"] = note
					}
					results = append(results, result)
				}
			}
			if flagJSON {
				if err := output.JSON(results); err != nil {
					return err
				}
			}
			if len(failed) > 0 {
				return fmt.Errorf("not restarted: %s", strings.Join(failed, ", "))
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&wait, "wait", true, "Wait for service to be healthy after restart")
	cmd.Flags().IntVar(&timeout, "timeout", 30, "Max seconds to wait for healthy; a container gets up to 60 more while docker does not know its health yet")
	cmd.Flags().BoolVar(&local, "local", false, "Force local restart (skip API)")
	return cmd
}

func newStartCmd() *cobra.Command {
	var wait bool
	var local bool

	cmd := &cobra.Command{
		Use:   "start [service]",
		Short: "Start a RepoSwarm service",
		Long: `Start a RepoSwarm service. Tries the API first, falls back to local
process management if the API is unreachable (e.g. when starting the API itself).
In a Docker install it does not ask the API: it starts the container.

Use --local to skip the API.

Examples:
  reposwarm start api           # Start the API (uses local fallback automatically)
  reposwarm start worker        # Start the worker
  reposwarm start --local api   # Force local start (skip API call)`,
		Args:  friendlyExactArgs(1, "reposwarm start <service>\n\nServices: api, worker, temporal, ui\n\nExample:\n  reposwarm start worker"),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc := args[0]
			if !isKnownService(svc) {
				return fmt.Errorf("unknown service: %s", svc)
			}

			cfg, _ := config.Load()
			docker := runsInDocker(cfg, svc)

			// Try API first (unless --local, starting the API itself, or a
			// container: the API starts a process)
			if !local && svc != "api" && !docker {
				client, err := getClient()
				if err == nil {
					var resp map[string]any
					if err := client.Post(ctx(), "/services/"+svc+"/start", nil, &resp); err == nil {
						if flagJSON {
							return output.JSON(resp)
						}
						output.Successf("%s started (via API)", svc)
						if wait {
							return waitForHealthy(client, svc, 30)
						}
						return nil
					}
					// API call failed — fall through to local
					if !flagJSON {
						output.F.Warning(fmt.Sprintf("API call failed, falling back to local start..."))
					}
				}
			}

			// Local fallback: start the process or the container directly
			defer sayWhatRunsWhenBrokenOff(cfg, args)()
			return startLocal(svc, wait && docker && svc != "temporal")
		},
	}

	cmd.Flags().BoolVar(&wait, "wait", true, "Wait for service to be healthy")
	cmd.Flags().BoolVar(&local, "local", false, "Force local start (skip API)")
	return cmd
}

func newStopCmd() *cobra.Command {
	var local bool

	cmd := &cobra.Command{
		Use:   "stop [service]",
		Short: "Stop one or all RepoSwarm services",
		Long: `Stop a RepoSwarm service or all services. Tries the API first, falls back to local
process management if the API is unreachable. In a Docker install it does not ask
the API: it stops the container. The exit code is 1 when a service did not stop, and 0
when it was not running.

Examples:
  reposwarm stop              # Stop all services
  reposwarm stop worker       # Stop only the worker
  reposwarm stop --local api  # Force local stop`,
		Args:  friendlyMaxArgs(1, "reposwarm stop [service]\n\nServices: api, worker, temporal, ui\n\nExamples:\n  reposwarm stop         # Stop all services\n  reposwarm stop worker  # Stop specific service"),
		RunE: func(cmd *cobra.Command, args []string) error {
			// If no service specified, stop all services
			var services []string
			if len(args) == 0 {
				services = []string{"api", "worker", "ui", "temporal"} // a stop of temporal stops all containers
			} else {
				svc := args[0]
				if !isKnownService(svc) {
					return fmt.Errorf("unknown service: %s (must be one of: %s)",
						svc, strings.Join(knownServices, ", "))
				}
				services = []string{svc}
			}

			// Try API first (unless --local)
			var results []map[string]any
			stoppedCount := 0
			var failed []string
			cfg, _ := config.Load()
			defer sayWhatRunsWhenBrokenOff(cfg, services)()

			for _, svc := range services {
				result := map[string]any{"service": svc}

				// Try API first (unless --local, stopping the API itself, or a container)
				if !local && svc != "api" && !runsInDocker(cfg, svc) && !(svc == "worker" && runsOurWorker(cfg)) {
					client, err := getClient()
					if err == nil {
						var resp map[string]any
						bootstrap.ToldToEnd(svc, true)
						err := client.Post(ctx(), "/services/"+svc+"/stop", nil, &resp)
						bootstrap.ToldToEnd(svc, false)
						if err == nil {
							status, _ := resp["status"].(string)
							result["status"] = status
							if status == "stopped" {
								stoppedCount++
							}

							if flagJSON {
								results = append(results, result)
							} else {
								if status == "stopped" {
									output.Successf("%s stopped", svc)
								} else if status == "not_found" {
									output.F.Info(fmt.Sprintf("%s is not running", svc))
								} else {
									output.F.Error(fmt.Sprintf("%s: unexpected status: %s", svc, status))
								}
							}
							if status != "stopped" && status != "not_found" {
								failed = append(failed, svc)
							}
							continue
						}
						if !flagJSON && len(services) == 1 {
							output.F.Warning("API call failed, falling back to local stop...")
						}
					}
				}

				// Local fallback
				result["mode"] = "local"
				if err := stopLocal(svc); errors.Is(err, bootstrap.ErrNotRunning) {
					result["status"] = "not_found" // as the API says it
					text := err.Error()
					if host := apiOnAnotherMachine(cfg); host != "" && runsInDocker(cfg, svc) {
						note := fmt.Sprintf("Only this machine was looked at, not %s, where the API is", host)
						result["note"] = note
						text += ". " + note
					}
					if !flagJSON {
						output.F.Info(text)
					}
				} else if err != nil {
					failed = append(failed, svc)
					result["status"] = "error"
					result["error"] = err.Error()
					if !flagJSON {
						output.F.Printf("  %s %s: %v\n", output.Red("✗"), svc, err)
					}
				} else {
					result["status"] = "stopped"
					stoppedCount++
				}
				if flagJSON {
					results = append(results, result)
				}
			}

			if flagJSON {
				if err := output.JSON(map[string]any{
					"stopped": stoppedCount,
					"total":   len(services),
					"results": results,
				}); err != nil {
					return err
				}
			} else if len(services) > 1 && stoppedCount > 0 {
				output.F.Println()
				output.Successf("Stopped %d/%d services", stoppedCount, len(services))
			}
			if len(failed) > 0 {
				return fmt.Errorf("not stopped: %s", strings.Join(failed, ", "))
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&local, "local", false, "Force local stop (skip API)")
	return cmd
}

// containerWait is how many seconds a started container gets to be healthy; a
// restart has --timeout for it.
// While docker does not know its health yet it gets containerStartingWait more:
// our images look at it every 30 seconds. The tests shorten both.
var containerWait, containerStartingWait = 30, 60

// waitUntilHealthy waits until the container is healthy. When docker still does
// not know its health at the end that is no failure, and the note says so.
func waitUntilHealthy(look func(installDir, svc string, seconds, startingSeconds int) (bool, error), installDir, svc string, seconds int) (note string, err error) {
	starting, err := look(installDir, svc, seconds, containerStartingWait)
	if starting {
		return fmt.Sprintf("%s runs, but docker does not know its health yet, so it can still fail. To see it: reposwarm services", svc), nil
	}
	return "", err
}

// startLocal starts a service by spawning the process, or its container in a
// Docker install. For the API it returns when the API answers.
func startLocal(svc string, waitForContainer bool) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	installDir, err := resolveInstallDir(cfg)
	if err != nil {
		return err
	}

	bsCfg := toBsConfig(cfg)

	if !flagJSON {
		output.F.Info(fmt.Sprintf("Starting %s locally from %s...", svc, installDir))
	}

	err = bootstrap.LocalStart(installDir, svc, bsCfg)
	note := ""
	if err == nil && waitForContainer {
		note, err = waitUntilHealthy(bootstrap.WaitForStartedContainer, installDir, svc, containerWait)
	}
	if err != nil {
		if flagJSON {
			_ = output.JSON(map[string]any{"service": svc, "status": "error", "error": err.Error(), "mode": "local"})
		}
		return err
	}

	if flagJSON {
		result := map[string]any{"service": svc, "status": "started", "mode": "local"}
		if note != "" {
			result["note"] = note
		}
		return output.JSON(result)
	}

	output.Successf("%s started (local)", svc)
	if note != "" {
		output.F.Info(note)
	}
	return nil
}

// stopLocal stops a service using PID files, or its container in a Docker
// install.
func stopLocal(svc string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	installDir, err := resolveInstallDir(cfg)
	if err != nil {
		return err
	}

	bsCfg := toBsConfig(cfg)
	if err := bootstrap.LocalStop(installDir, svc, bsCfg); err != nil {
		return err
	}

	if !flagJSON {
		output.Successf("%s stopped (local)", svc)
	}
	return nil
}

// apiOnAnotherMachine returns the host of the API in the config, or "" when it
// is this machine.
func apiOnAnotherMachine(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	u, err := url.Parse(cfg.APIUrl)
	if err != nil {
		return ""
	}
	host, own := u.Hostname(), "localhost"
	if name, err := os.Hostname(); err == nil {
		own = name
	}
	if ip := net.ParseIP(host); ip.IsLoopback() || ip.IsUnspecified() || strings.EqualFold(host, "localhost") || strings.EqualFold(host, own) {
		return ""
	}
	return host
}

// runsInDocker tells whether a start and a stop of the service are for its
// container. Temporal goes with the worker: the API can be on another machine.
func runsInDocker(cfg *config.Config, svc string) bool {
	if cfg == nil {
		return false
	}
	installDir, err := resolveInstallDir(cfg)
	if svc == "temporal" {
		svc = "worker"
	}
	return err == nil && bootstrap.RunsInDocker(installDir, svc, toBsConfig(cfg))
}

// runsOurWorker tells whether the worker is a process on this machine. The API
// would end it after 2 seconds; the CLI lets it finish its work.
func runsOurWorker(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	p := bootstrap.FindService(cfg.EffectiveInstallDir(), "worker", toBsConfig(cfg))
	return p != nil && p.Ours
}

// sayWhatRunsWhenBrokenOff makes a Ctrl-C tell which of the services run. In a
// Docker install a Ctrl-C ends the command as before.
func sayWhatRunsWhenBrokenOff(cfg *config.Config, services []string) (done func()) {
	if cfg == nil {
		return func() {}
	}
	installDir, err := resolveInstallDir(cfg)
	fromSource := func(service string) bool { return bootstrap.RunsFromSource(installDir, service) }
	if err != nil || !slices.ContainsFunc(bootstrap.SourceServices, fromSource) {
		return func() {}
	}
	bsCfg := toBsConfig(cfg)
	return bootstrap.WhenBrokenOff(func() {
		bootstrap.SayWhatRuns(os.Stderr, installDir, services, bsCfg)
	})
}

// checkPortsForRestart returns an error when a restart of all services would
// find the port of the API or the UI taken.
func checkPortsForRestart(cfg *config.Config) error {
	if cfg == nil {
		return nil
	}
	installDir, err := resolveInstallDir(cfg)
	if err != nil {
		return nil // each service says so
	}
	return bootstrap.CheckPortsForRestart(installDir, toBsConfig(cfg))
}

// restartOrder returns all services in the order of a local restart. On an
// install from source it also stops the UI: one that an earlier release started
// can be on the port that the API needs.
func restartOrder(cfg *config.Config) []string {
	if cfg == nil {
		return knownServices
	}
	installDir, err := resolveInstallDir(cfg)
	fromSource := func(service string) bool { return bootstrap.RunsFromSource(installDir, service) }
	if err != nil || !slices.ContainsFunc(bootstrap.SourceServices, fromSource) {
		return knownServices
	}
	if fromSource("ui") {
		_ = bootstrap.LocalStop(installDir, "ui", toBsConfig(cfg)) // when it does not stop, its restart says so
	}
	// The worker ends when it finds no Temporal, and can take minutes to stop.
	return []string{"temporal", "api", "ui", "worker"}
}

// restartLocal restarts a service locally.
func restartLocal(svc string) error {
	_, err := restartLocalWithWait(svc, false, 0)
	return err
}

// restartLocalWithWait returns a note when the container runs, but docker does
// not know its health yet.
func restartLocalWithWait(svc string, wait bool, timeout int) (note string, err error) {
	cfg, err := config.Load()
	if err != nil {
		return "", fmt.Errorf("loading config: %w", err)
	}
	installDir, err := resolveInstallDir(cfg)
	if err != nil {
		return "", err
	}

	bsCfg := toBsConfig(cfg)
	if err := bootstrap.LocalRestart(installDir, svc, bsCfg); err != nil {
		return "", err
	}

	if !flagJSON {
		output.Successf("%s restarted (local)", svc)
	}

	// Wait for Docker container health if requested
	if wait && (cfg.IsDockerInstall() || bootstrap.IsDockerInstall(installDir)) && !bootstrap.RunsFromSource(installDir, svc) {
		if !flagJSON {
			output.F.Info(fmt.Sprintf("Waiting for %s to be healthy...", svc))
		}
		note, err = waitUntilHealthy(bootstrap.WaitForRestartedContainer, installDir, svc, timeout)
		if err != nil {
			return "", err
		}
		if !flagJSON && note != "" {
			output.F.Info(note)
		} else if !flagJSON {
			output.Successf("%s is healthy", svc)
		}

		// Additional verification for worker: check env vars loaded
		if svc == "worker" {
			// Wait a bit for worker to fully initialize
			time.Sleep(3 * time.Second)

			// Check for env errors via API
			client, err := getClient()
			if err == nil {
				workers := gatherWorkerInfo(client)
				for _, w := range workers {
					// Filter out false-positive errors (e.g. ANTHROPIC_API_KEY on Bedrock)
					filteredErrors := filterEnvErrors(w.EnvErrors)
					if len(filteredErrors) > 0 {
						if !flagJSON {
							output.F.Warning(fmt.Sprintf("Worker restarted but has env errors: %s", strings.Join(filteredErrors, ", ")))
							output.F.Warning("Run: reposwarm doctor to diagnose")
						}
						break
					}
				}
			}
		}
	}

	return note, nil
}

func toBsConfig(cfg *config.Config) *bootstrap.Config {
	bsCfg := &bootstrap.Config{
		APIPort:        cfg.EffectiveAPIPort(),
		UIPort:         cfg.EffectiveUIPort(),
		BindAddress:    cfg.BindAddress,
		MountAWSDir:    cfg.MountAWSDir,
		TemporalPort:   cfg.EffectiveTemporalPort(),
		TemporalUIPort: cfg.EffectiveTemporalUIPort(),
		DynamoDBTable:  cfg.EffectiveDynamoDBTable(),
		DefaultModel:   cfg.EffectiveModel(),
		Region:         cfg.Region,
		WorkerRepoURL:  cfg.EffectiveWorkerRepoURL(),
		APIRepoURL:     cfg.EffectiveAPIRepoURL(),
		UIRepoURL:      cfg.EffectiveUIRepoURL(),
	}
	// Include provider env vars so worker gets CLAUDE_CODE_USE_BEDROCK etc.
	bsCfg.ProviderEnvVars = config.WorkerEnvVars(&cfg.ProviderConfig, cfg.EffectiveModel())
	bsCfg.Provider = cfg.ProviderConfig
	return bsCfg
}

func waitForHealthy(client *api.Client, svc string, timeoutSec int) error {
	output.F.Info("Waiting for healthy...")
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	for time.Now().Before(deadline) {
		health, err := client.Health(ctx())
		if err == nil && (svc != "worker" || health.Worker.Connected) {
			output.Successf("%s healthy", svc)
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	output.F.Warning("Health check timed out")
	return nil
}

func isKnownService(name string) bool {
	for _, s := range knownServices {
		if s == name {
			return true
		}
	}
	if strings.HasPrefix(name, "worker-") {
		return true
	}
	return false
}
