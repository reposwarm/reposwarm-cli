package commands

import (
	"fmt"
	"os"
	"strings"
	"time"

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
  reposwarm investigate is-odd --model claude-opus-5-5`,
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
								_ = client.Post(ctx(), "/workflows/"+w.WorkflowID+"/terminate", body, &termResult)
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
							return output.JSON(map[string]any{
								"error":   "pre-flight failed",
								"checks":  checks,
								"hint":    "Use --force to skip pre-flight checks",
							})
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
					return err
				}
				if flagJSON && !wait {
					return output.JSON(result)
				}
				if !flagJSON {
					output.Successf("Investigation started for %s", output.Bold(repoArg))
				}
				// --json --wait prints progress JSON, not this reply: the notes
				// go to stderr so stdout stays one JSON document.
				printNotes("", startNotes(result))

				// If --wait, watch the progress
				if wait {
					if !flagJSON {
						output.F.Info("Watching progress...")
						output.F.Println()
					}
					// Call the existing showRepoProgress function with wait=true
					return showRepoProgress(repoArg, true)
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
							return output.JSON(map[string]any{
								"error":  "pre-flight failed",
								"checks": checks,
							})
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
						if !flagJSON {
							output.F.Warning(fmt.Sprintf("Failed to start %s: %v", repoName, err))
						}
						continue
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
				if started == 0 && skipped == 0 {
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

				// If --wait, poll until all workflows complete
				if wait {
					if !flagJSON {
						output.F.Info("Watching progress...")
						output.F.Println()
					}

					// Poll every 10 seconds
					for {
						// Get current workflow statuses
						var result api.WorkflowsResponse
						if err := client.Get(ctx(), "/workflows?pageSize=100", &result); err != nil {
							return err
						}

						// Count running workflows
						runningCount := 0
						for _, w := range result.Executions {
							if w.Type == "InvestigateSingleRepoWorkflow" && w.Status == "Running" {
								runningCount++
							}
						}

						// Show overview progress
						if err := showOverviewProgress(); err != nil {
							return err
						}

						// Exit when no more running workflows
						if runningCount == 0 {
							if !flagJSON {
								output.F.Println()
								output.Successf("All investigations complete!")
							}
							break
						}

						// Wait before next poll
						time.Sleep(10 * time.Second)
					}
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
	cmd.Flags().BoolVar(&wait, "wait", false, "Wait and watch progress until investigation completes")
	return cmd
}
