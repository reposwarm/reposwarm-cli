package commands

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

func newWorkflowsPruneCmd() *cobra.Command {
	var (
		older  string
		status string
		dryRun bool
		yes    bool
	)

	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Terminate old open workflows; report closed ones (the API cannot delete runs)",
		Long: `Terminate matching open workflows, and report matching closed ones.

The API has no route that deletes a run, so prune removes nothing from
Temporal's history: closed runs (completed, failed, terminated, cancelled,
timed out) are listed as kept and stay until Temporal's retention period for
the namespace ends. Open runs (only matched with --status, e.g. running) are
terminated, each by its run id. Any failed call is shown and counted, and
the command then exits non-zero.

Examples:
  reposwarm workflows prune --dry-run                     # What would happen
  reposwarm workflows prune --status running --older 24h  # Terminate runs open for more than 24h
  reposwarm workflows prune --status failed               # Lists failed runs; they are kept`,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := getClient()
			if err != nil {
				return err
			}

			// Parse --older duration
			var minAge time.Duration
			if older != "" {
				d, err := parseDuration(older)
				if err != nil {
					return fmt.Errorf("invalid --older value: %s (use: 1h, 24h, 7d)", older)
				}
				minAge = d
			}

			// Parse --status filter
			statusFilter := map[string]bool{}
			if status != "" {
				for _, s := range strings.Split(status, ",") {
					statusFilter[strings.TrimSpace(strings.ToUpper(s))] = true
				}
			} else {
				for s := range closedStatuses {
					statusFilter[s] = true
				}
			}

			// shortcut: reads one page of 100 runs (the API gives no next
			// page token yet, R5-7); prune again to reach older ones.
			var result api.WorkflowsResponse
			if err := client.Get(ctx(), "/workflows?pageSize=100", &result); err != nil {
				return err
			}

			var runs []pruneRun
			for _, w := range result.Executions {
				upper := strings.ToUpper(w.Status)
				if !statusFilter[upper] {
					continue
				}

				if minAge > 0 {
					closeTime := w.CloseTime
					if closeTime == "" {
						closeTime = w.StartTime
					}
					t, err := time.Parse(time.RFC3339, closeTime)
					if err != nil {
						continue
					}
					if time.Since(t) < minAge {
						continue
					}
				}

				age := "?"
				if t, err := time.Parse(time.RFC3339, w.StartTime); err == nil {
					age = formatRelativeTime(time.Since(t))
				}
				outcome := "terminate"
				if closedStatuses[upper] {
					outcome = "kept"
				}
				runs = append(runs, pruneRun{WorkflowID: w.WorkflowID, RunID: w.RunID, Status: w.Status, Age: age, Outcome: outcome})
			}
			toEnd := 0
			for _, r := range runs {
				if r.Outcome == "terminate" {
					toEnd++
				}
			}

			if dryRun {
				for i := range runs {
					if runs[i].Outcome == "terminate" {
						runs[i].Outcome = "would_terminate"
					}
				}
				if flagJSON {
					return output.JSON(map[string]any{
						"dryRun": true, "count": len(runs), "wouldTerminate": toEnd,
						"kept": len(runs) - toEnd, "deleted": 0, "candidates": nonNil(runs),
					})
				}
				printPruneRuns(runs)
				output.F.Info(fmt.Sprintf("Would terminate %d open run(s); %d closed run(s) would be kept (the API cannot delete runs)", toEnd, len(runs)-toEnd))
				return nil
			}

			if toEnd > 0 && !yes && !flagJSON {
				fmt.Printf("  Terminate %d open workflow run(s)? [y/N] ", toEnd)
				var confirm string
				fmt.Scanln(&confirm)
				if strings.ToLower(confirm) != "y" {
					output.F.Info("Cancelled")
					return nil
				}
			}

			terminated, failed := 0, 0
			for i := range runs {
				r := &runs[i]
				if r.Outcome != "terminate" {
					continue
				}
				body := map[string]string{"reason": "Pruned via CLI"}
				if r.RunID != "" {
					body["runId"] = r.RunID // end only this run, never a newer one of the same id
				}
				var termResult any
				if err := client.Post(ctx(), "/workflows/"+url.PathEscape(r.WorkflowID)+"/terminate", body, &termResult); err != nil {
					r.Outcome, r.Error = "failed", err.Error()
					failed++
					continue
				}
				r.Outcome = "terminated"
				terminated++
			}
			kept := len(runs) - terminated - failed

			if flagJSON {
				if err := output.JSON(map[string]any{
					"terminated": terminated, "deleted": 0, "kept": kept, "failed": failed, "runs": nonNil(runs),
				}); err != nil {
					return err
				}
			} else {
				printPruneRuns(runs)
				if len(runs) > 0 {
					output.F.Println()
				}
				msg := fmt.Sprintf("Terminated %d, deleted 0, kept %d closed, failed %d", terminated, kept, failed)
				if failed > 0 {
					output.F.Warning(msg)
				} else {
					output.F.Info(msg)
				}
				if kept > 0 {
					output.F.Info("Closed runs stay in Temporal's history until its retention period ends; the API has no route to delete them")
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d of %d terminate call(s) failed", failed, terminated+failed)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&older, "older", "", "Only workflows older than this (e.g. 1h, 24h, 7d)")
	cmd.Flags().StringVar(&status, "status", "", "Comma-separated statuses (default: the closed ones: completed,failed,terminated,canceled,cancelled,timed_out)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would happen, call nothing")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	return cmd
}

// closedStatuses are the end states of a run: terminate refuses them, and the
// API cannot delete them.
var closedStatuses = map[string]bool{
	"COMPLETED": true, "FAILED": true, "TERMINATED": true, "CANCELED": true,
	"CANCELLED": true, "TIMED_OUT": true, "CONTINUED_AS_NEW": true,
}

// pruneRun is one matched run and what prune did with it: kept (closed),
// terminated, failed (with the error), or would_terminate (--dry-run).
type pruneRun struct {
	WorkflowID string `json:"workflowId"`
	RunID      string `json:"runId,omitempty"`
	Status     string `json:"status"`
	Age        string `json:"age"`
	Outcome    string `json:"outcome"`
	Error      string `json:"error,omitempty"`
}

func nonNil(r []pruneRun) []pruneRun {
	if r == nil {
		return []pruneRun{}
	}
	return r
}

func printPruneRuns(runs []pruneRun) {
	if len(runs) == 0 {
		output.F.Info("No matching workflow runs")
		return
	}
	for _, r := range runs {
		line := fmt.Sprintf("  - %s (%s, %s ago): %s", safeText(r.WorkflowID), safeText(r.Status), r.Age, strings.ReplaceAll(r.Outcome, "_", " "))
		if r.Error != "" {
			line += ": " + safeText(r.Error)
		}
		output.F.Printf("%s\n", line)
	}
}

// parseDuration handles durations with day support (e.g. "7d", "24h", "30m")
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "d") {
		days := strings.TrimSuffix(s, "d")
		var n int
		if _, err := fmt.Sscanf(days, "%d", &n); err != nil {
			return 0, err
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}
