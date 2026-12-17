package commands

import (
	"fmt"
	"os"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

// runModel is the model to send with a run that starts now: the --model flag,
// else a model the user saved on purpose, else "" (the worker's own). It
// prints a notice on stderr when a saved model is skipped as retired.
func runModel(cfg *config.Config, flag string) string {
	if cfg == nil {
		return flag
	}
	m, notice := cfg.RunModel(flag)
	if notice != "" {
		fmt.Fprintln(os.Stderr, "  ⚠ "+notice)
	}
	return m
}

func newInvestigateCmd() *cobra.Command {
	var model string
	var chunkSize, parallel int
	var all, force, replace, dryRun, wait bool

	cmd := &cobra.Command{
		Use:   "investigate [repo]",
		Short: "Trigger architecture investigation",
		Long: `Trigger an AI-powered architecture investigation for one or all repos.

Examples:
  reposwarm investigate is-odd              # Single repo
  reposwarm investigate --all               # All enabled repos
  reposwarm investigate is-odd --model claude-opus-5-5
  reposwarm investigate is-odd --wait       # Follow this run to its end

--wait follows the run this command started (or, when the API answers that
one is already running, the run it names) by its workflow id. Exit code 0
only when that run completed; non-zero when it failed, was terminated or
canceled, timed out, or could not be read for about a minute.

--json without --wait prints one JSON document. --json --wait prints JSON
Lines: one compact JSON object per line (step_complete ..., then
workflow_done; with --all, start_failed, workflow_done per repo and a last
all_done). In workflow_done, written is the sections this run wrote, kept
the ones an earlier run wrote and this one reused (same commit and prompts),
and completed is written + kept when the run completed, else written.
Warnings go to stderr.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := getClient()
			if err != nil {
				return err
			}

			cfg, _ := config.Load()
			model = runModel(cfg, model)
			// chunkSize is sent only when --chunk-size is given: the API
			// ignores it on single-repo runs and names it in "ignored".

			if len(args) > 0 {
				repoArg := args[0]

				// --replace: terminate existing workflow for this repo
				if replace {
					var wfResult api.WorkflowsResponse
					if err := client.Get(ctx(), "/workflows?pageSize=50", &wfResult); err == nil {
						for _, w := range wfResult.Executions {
							if (w.Status == "RUNNING" || w.Status == "Running") && repoName(w.WorkflowID) == repoArg {
								if !flagJSON {
									output.F.Warning(fmt.Sprintf("Terminating existing workflow: %s", w.WorkflowID))
								}
								body := map[string]string{"reason": "Replaced via investigate --replace"}
								var termResult any
								_ = client.Post(ctx(), "/workflows/"+api.PathSegment(w.WorkflowID)+"/terminate", body, &termResult)
							}
						}
					}
				}

				// Pre-flight checks (unless --force)
				if !force {
					checks := runPreflightChecks(repoArg, model)
					failed := 0
					for _, c := range checks {
						if c.Status == "fail" {
							failed++
						}
					}
					if failed > 0 {
						if flagJSON {
							_ = output.JSON(map[string]any{
								"error":   "pre-flight failed",
								"checks":  checks,
								"hint":    "Use --force to skip pre-flight checks",
							})
							return fmt.Errorf("pre-flight failed (%d issues)", failed)
						}
						output.F.Println()
						output.F.Error("Cannot start investigation: pre-flight checks failed")
						output.F.Println()
						for _, c := range checks {
							switch c.Status {
							case "ok":
								output.F.Printf("  %s %s: %s\n", output.Green("[OK]"), c.Name, c.Message)
							case "fail":
								output.F.Printf("  %s %s: %s\n", output.Red("[FAIL]"), c.Name, c.Message)
							case "warn":
								output.F.Printf("  %s %s: %s\n", output.Yellow("[WARN]"), c.Name, c.Message)
							}
						}
						output.F.Println()
						output.F.Info("Run: reposwarm doctor for full diagnostics")
						output.F.Info("Use: reposwarm investigate " + repoArg + " --force to start anyway")
						return fmt.Errorf("pre-flight failed (%d issues)", failed)
					}

					if !flagJSON && !dryRun {
						// Show passing pre-flight summary
						healthy := 0
						for _, c := range checks {
							if c.Status == "ok" {
								healthy++
							}
						}
						output.F.Printf("  %s Pre-flight passed (%d checks)\n", output.Green("✓"), healthy)
					}
				}

				if dryRun {
					if flagJSON {
						checks := runPreflightChecks(repoArg, model)
						return output.JSON(map[string]any{
							"dryRun": true,
							"checks": checks,
						})
					}
					output.F.Success("Dry run complete — pre-flight passed")
					return nil
				}

				// Single repo
				req := api.InvestigateRequest{
					RepoName:  repoArg,
					Model:     model,
					ChunkSize: chunkSize,
					Force:     force,
				}
				var result any
				if err := client.Post(ctx(), "/investigate/single", req, &result); err != nil {
					runningID, running := alreadyRunning(err)
					if !running || !wait {
						return err
					}
					// 409: a run of this repo is going. Follow that one, by
					// the id the API named; never guess it from the repo name.
					if runningID == "" {
						return fmt.Errorf("%w; the API did not name the running investigation, so --wait cannot follow it (see: reposwarm wf list)", err)
					}
					notice(fmt.Sprintf("An investigation of %s is already running (%s); following it", repoArg, safeText(runningID)))
					return watchRepoUntilDone(client, repoArg, runningID, model)
				}
				if flagJSON && !wait {
					return output.JSON(result)
				}
				if !flagJSON {
					output.Successf("Investigation started for %s", output.Bold(repoArg))
				}
				// --json --wait prints progress as JSON Lines, not this reply:
				// the notes go to stderr so stdout holds only the stream.
				printNotes("", startNotes(result))

				if wait {
					// Follow the run this start created, by its id.
					runID := startedRunID(result)
					if runID == "" {
						return fmt.Errorf("the API started %s but returned no workflow id, so --wait cannot follow it (see: reposwarm wf list)", repoArg)
					}
					if !flagJSON {
						output.F.Info("Watching progress...")
						output.F.Println()
					}
					return watchRepoUntilDone(client, repoArg, runID, model)
				}
				return nil
			}

			if all {
				// Fetch enabled repos from API (not the worker's internal repos.json)
				var enabledReposList []struct {
					Name    string `json:"name"`
					Enabled bool   `json:"enabled"`
				}
				if err := client.Get(ctx(), "/repos", &enabledReposList); err != nil {
					return fmt.Errorf("fetching repos: %w", err)
				}

				// Filter to enabled repos
				var enabledRepos []string
				for _, r := range enabledReposList {
					if r.Enabled {
						enabledRepos = append(enabledRepos, r.Name)
					}
				}

				if len(enabledRepos) == 0 {
					return fmt.Errorf("no enabled repos found\n  Add repos first: reposwarm repos add <name> --url <url> --source GitHub")
				}

				// Pre-flight (check once, not per repo)
				if !force {
					checks := runPreflightChecks("", model)
					failed := 0
					for _, c := range checks {
						if c.Status == "fail" {
							failed++
						}
					}
					if failed > 0 {
						if flagJSON {
							_ = output.JSON(map[string]any{
								"error":  "pre-flight failed",
								"checks": checks,
							})
							return fmt.Errorf("pre-flight failed (%d issues)", failed)
						}
						output.F.Error("Cannot start: pre-flight checks failed")
						for _, c := range checks {
							switch c.Status {
							case "ok":
								output.F.Printf("  %s %s: %s\n", output.Green("[OK]"), c.Name, c.Message)
							case "fail":
								output.F.Printf("  %s %s: %s\n", output.Red("[FAIL]"), c.Name, c.Message)
							}
						}
						return fmt.Errorf("pre-flight failed (%d issues)", failed)
					}
					if !flagJSON {
						healthy := 0
						for _, c := range checks {
							if c.Status == "ok" {
								healthy++
							}
						}
						output.F.Printf("  %s Pre-flight passed (%d checks)\n", output.Green("✓"), healthy)
					}
				}

				if dryRun {
					if flagJSON {
						return output.JSON(map[string]any{"dryRun": true, "repos": enabledRepos})
					}
					output.Successf("Dry run: would investigate %d repos: %s", len(enabledRepos), strings.Join(enabledRepos, ", "))
					return nil
				}

				// Check for recent investigations (unless --force)
				var recentlyInvestigated map[string]string // repoName -> time ago string
				if !force {
					recentlyInvestigated = checkRecentInvestigations(client, enabledRepos)
				}

				// Start individual investigations for each enabled repo
				started := 0
				skipped := 0
				startFailed := 0             // with --wait, starts that cannot be followed
				var followed []followedRun   // runs --wait follows, by id
				warnings := map[string][]string{} // repo -> what the API said beyond "started"
				for _, repoName := range enabledRepos {
					// Skip if recently investigated (unless --force)
					if timeAgo, wasRecent := recentlyInvestigated[repoName]; wasRecent {
						skipped++
						if !flagJSON {
							output.F.Printf("  %s Skipping %s (investigated %s)\n",
								output.Dim("⊘"), output.Bold(repoName), timeAgo)
						}
						continue
					}

					req := api.InvestigateRequest{
						RepoName:  repoName,
						Model:     model,
						ChunkSize: chunkSize,
						Force:     force,
					}
					var result any
					if err := client.Post(ctx(), "/investigate/single", req, &result); err != nil {
						if runningID, running := alreadyRunning(err); running && runningID != "" && wait {
							notice(fmt.Sprintf("%s is already running (%s); following it", repoName, safeText(runningID)))
							followed = append(followed, followedRun{repoName, runningID})
							continue
						}
						startFailed++
						if !flagJSON {
							output.F.Warning(fmt.Sprintf("Failed to start %s: %v", repoName, err))
						} else if wait {
							_ = output.JSONLine(map[string]any{"event": "start_failed", "repo": repoName, "error": err.Error()})
						}
						continue
					}
					if runID := startedRunID(result); runID != "" {
						followed = append(followed, followedRun{repoName, runID})
					} else if wait {
						startFailed++
						notice(fmt.Sprintf("%s: the API returned no workflow id, so --wait cannot follow it", repoName))
					}
					started++
					if !flagJSON {
						output.Successf("Investigation started for %s", output.Bold(repoName))
					}
					notes := startNotes(result)
					if !flagJSON || wait {
						printNotes(repoName+": ", notes)
					}
					if len(notes) > 0 {
						warnings[repoName] = notes
					}
				}

				if flagJSON && !wait {
					out := map[string]any{
						"started": started,
						"skipped": skipped,
						"total":   len(enabledRepos),
						"repos":   enabledRepos,
					}
					if len(warnings) > 0 {
						out["warnings"] = warnings
					}
					return output.JSON(out)
				}
				if started == 0 && skipped == 0 && len(followed) == 0 {
					return fmt.Errorf("failed to start any investigations")
				}
				if !flagJSON {
					output.F.Println()
					if skipped > 0 {
						output.Successf("Started %d/%d investigations (%d skipped, use --force to override)", started, len(enabledRepos), skipped)
					} else {
						output.Successf("Started %d/%d investigations", started, len(enabledRepos))
					}
				}

				// If --wait, follow each run by its id until all have ended
				if wait {
					if !flagJSON {
						output.F.Info("Watching progress...")
						output.F.Println()
					}
					return followRuns(client, followed, startFailed)
				}
				return nil
			}

			return fmt.Errorf("specify a repo name or use --all\n\nExamples:\n  reposwarm investigate my-repo\n  reposwarm investigate --all")
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "Investigate all enabled repos")
	cmd.Flags().StringVar(&model, "model", "", "Model ID (default from config)")
	cmd.Flags().IntVar(&chunkSize, "chunk-size", 0, "Files per chunk (sent only when set; the API ignores it on single-repo runs)")
	cmd.Flags().IntVar(&parallel, "parallel", 3, "Parallel limit (daily only)")
	cmd.Flags().BoolVar(&force, "force", false, "Skip pre-flight checks and re-investigate recently completed repos")
	cmd.Flags().BoolVar(&replace, "replace", false, "Terminate existing workflow for this repo before starting")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Run pre-flight only, don't create workflow")
	cmd.Flags().BoolVar(&wait, "wait", false, "Follow the started run until it ends; exit 0 only if it completed (with --json: JSON Lines)")
	return cmd
}
