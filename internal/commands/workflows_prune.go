package commands

import (
	"bufio"
	"fmt"
	"io"
	"net/url"
	"os"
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
the command then exits non-zero. Prune follows the API's page token for up
to 20 pages of 100 runs; if it stops before the last page (the cap, or a
page token it has already seen) it says so and exits non-zero, after
doing what it was asked on the runs it read.
Answering N (or anything but y) at the confirm prompt terminates nothing
and exits 0, even on a partial list: nothing was done, so nothing failed.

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

			listed, err := listAllWorkflows(client)
			if err != nil {
				return err
			}

			var runs []pruneRun
			for _, w := range listed.executions {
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
					if err := output.JSON(map[string]any{
						"dryRun": true, "count": len(runs), "wouldTerminate": toEnd,
						"kept": len(runs) - toEnd, "deleted": 0, "candidates": nonNil(runs),
						"pages": listed.pages, "incomplete": listed.incomplete,
					}); err != nil {
						return err
					}
					return listed.err()
				}
				printPruneRuns(runs)
				output.F.Info(fmt.Sprintf("Would terminate %d open run(s); %d closed run(s) would be kept (the API cannot delete runs)", toEnd, len(runs)-toEnd))
				listed.warn()
				return listed.err()
			}

			if toEnd > 0 && !yes && !flagJSON {
				listed.warn() // before the question, so the answer knows it
				fmt.Printf("  Terminate %d open workflow run(s)? [y/N] ", toEnd)
				line, _ := bufio.NewReader(pruneStdin).ReadString('\n')
				if confirm := strings.ToLower(strings.TrimSpace(line)); confirm != "y" {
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
				if err := client.Post(ctx(), "/workflows/"+api.PathSegment(r.WorkflowID)+"/terminate", body, &termResult); err != nil {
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
					"pages": listed.pages, "incomplete": listed.incomplete,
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
				if toEnd == 0 || yes {
					listed.warn()
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d of %d terminate call(s) failed", failed, terminated+failed)
			}
			return listed.err()
		},
	}

	cmd.Flags().StringVar(&older, "older", "", "Only workflows older than this (e.g. 1h, 24h, 7d)")
	cmd.Flags().StringVar(&status, "status", "", "Comma-separated statuses (default: the closed ones: completed,failed,terminated,canceled,cancelled,timed_out)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would happen, call nothing")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation")
	return cmd
}

// pruneStdin is where the y/N answer is read from; tests replace it.
var pruneStdin io.Reader = os.Stdin

// prunePageSize and prunePageCap bound the list: prune reads at most
// prunePageCap pages of prunePageSize runs.
const (
	prunePageSize = 100
	prunePageCap  = 20
)

// listedRuns is every run prune read, how many pages that took, and, when
// it could not read them all, why (empty when it read every page).
type listedRuns struct {
	executions []api.WorkflowExecution
	pages      int
	incomplete string
}

// warn says, in words, that prune did not see every run.
func (l listedRuns) warn() {
	if l.incomplete != "" {
		output.F.Warning(fmt.Sprintf("Not every run was read: %s. Only the first %d run(s) were looked at; prune again to reach the rest.", l.incomplete, len(l.executions)))
	}
}

// err makes the exit code non-zero when not every run was read, so a
// script that reads only the exit code does not take it as complete.
func (l listedRuns) err() error {
	if l.incomplete == "" {
		return nil
	}
	return fmt.Errorf("not every run was read (%s)", l.incomplete)
}

// listAllWorkflows follows nextPageToken until the API gives none, up to
// prunePageCap pages. An API without paging gives no token: one page.
func listAllWorkflows(client *api.Client) (listedRuns, error) {
	var l listedRuns
	seen, runSeen := map[string]bool{}, map[string]bool{}
	token := ""
	for {
		path := fmt.Sprintf("/workflows?pageSize=%d", prunePageSize)
		if token != "" {
			path += "&nextPageToken=" + url.QueryEscape(token)
		}
		var page api.WorkflowsResponse
		if err := client.Get(ctx(), path, &page); err != nil {
			return l, err
		}
		l.pages++
		for _, w := range page.Executions {
			// a run that moved between pages while they were read is listed once
			if k := w.WorkflowID + "\x00" + w.RunID; !runSeen[k] {
				runSeen[k] = true
				l.executions = append(l.executions, w)
			}
		}
		token = page.NextPageToken
		switch {
		case token == "":
			return l, nil
		case seen[token]:
			l.incomplete = fmt.Sprintf("the API gave the same page token twice (after page %d)", l.pages)
			return l, nil
		case l.pages >= prunePageCap:
			l.incomplete = fmt.Sprintf("stopped at the cap of %d pages of %d runs", prunePageCap, prunePageSize)
			return l, nil
		}
		seen[token] = true
	}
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
