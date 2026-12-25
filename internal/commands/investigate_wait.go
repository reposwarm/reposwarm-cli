package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// waitPoll is how often --wait reads a run's status; tests shorten it.
var waitPoll = 3 * time.Second

// settleTime is how long a restarted worker gets before the inference check.
// The tests set it to 0.
var settleTime = 3 * time.Second

// waitMaxMisses is how many status reads in a row may fail (API down, run
// not found) before --wait gives the run up as lost: about a minute.
var waitMaxMisses = 20

// startedRunID is the workflow id in a start reply, or "" when it has none.
// The id is opaque: it is only ever passed back to the API.
func startedRunID(reply any) string {
	raw, err := json.Marshal(reply)
	if err != nil {
		return ""
	}
	var r struct {
		WorkflowID string `json:"workflowId"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.WorkflowID
}

// alreadyRunning reports whether a start failed with 409 (a run of this repo
// is already going) and returns the running workflow id the API named, if any.
func alreadyRunning(err error) (string, bool) {
	var he *api.HTTPError
	if !errors.As(err, &he) || he.StatusCode != 409 {
		return "", false
	}
	var r struct {
		WorkflowID string `json:"workflowId"`
		Data       struct {
			WorkflowID string `json:"workflowId"`
		} `json:"data"`
	}
	_ = json.Unmarshal(he.Body, &r)
	if r.WorkflowID != "" {
		return r.WorkflowID, true
	}
	return r.Data.WorkflowID, true
}

// runFinished reports whether a status is an end state. "" (not read yet),
// Running and Continued_as_new (same id, a new run) are not.
func runFinished(status string) bool {
	switch strings.ToLower(status) {
	case "", "running", "continued_as_new", "continuedasnew":
		return false
	}
	return true
}

// runResult is nil when the run completed, else an error naming its end state.
func runResult(workflowID, status string) error {
	if strings.EqualFold(status, "completed") {
		return nil
	}
	return fmt.Errorf("investigation %s ended with status %s", workflowID, safeText(status))
}

// runPoller reads one run's status by its id, riding out short API outages.
type runPoller struct {
	client *api.Client
	id     string
	misses int
}

// poll returns the run's status and start time. A failed read returns
// status "" and no error until waitMaxMisses reads in a row have failed;
// then the run is reported lost.
func (p *runPoller) poll() (string, string, error) {
	status, start, err := getWorkflowStatus(p.client, p.id)
	if err == nil {
		p.misses = 0
		return status, start, nil
	}
	p.misses++
	if p.misses >= waitMaxMisses || errors.Is(err, api.ErrRefused) {
		return "", "", fmt.Errorf("lost track of investigation %s after %d failed reads: %w (it may still be running; check: reposwarm wf status %s)",
			p.id, p.misses, err, p.id)
	}
	return "", "", nil
}

// stepsSince returns the repo's wiki sections written at or after the run's
// start, so sections left by an earlier run of the same repo do not count.
// A time that does not parse counts the section.
func stepsSince(client *api.Client, repoName, runStart string) map[string]bool {
	var index api.WikiIndex
	if err := client.Get(ctx(), "/wiki/"+api.PathSegment(repoName), &index); err != nil {
		return map[string]bool{}
	}
	start, startErr := time.Parse(time.RFC3339Nano, runStart)
	done := map[string]bool{}
	for _, s := range index.Sections {
		if startErr == nil {
			if t, err := time.Parse(time.RFC3339Nano, s.CreatedAt); err == nil && t.Before(start) {
				continue
			}
		}
		done[s.Name()] = true
	}
	return done
}

// followedRun is one run that investigate --all --wait follows.
type followedRun struct {
	repo, id string
}

// followRuns waits until every run has ended. It prints one line (JSON Lines
// in --json mode) as each run ends, then a summary, and returns an error
// unless every run completed and none failed to start (startFailed).
func followRuns(client *api.Client, runs []followedRun, startFailed int) error {
	pollers := make([]*runPoller, len(runs))
	for i, r := range runs {
		pollers[i] = &runPoller{client: client, id: r.id}
	}
	ended := make([]bool, len(runs))
	completed, notCompleted, left := 0, 0, len(runs)
	for left > 0 {
		for i, r := range runs {
			if ended[i] {
				continue
			}
			status, _, err := pollers[i].poll()
			if err != nil {
				status = "lost"
				fmt.Fprintf(os.Stderr, "  ⚠ %s: %s\n", r.repo, err)
			} else if !runFinished(status) {
				continue
			}
			ended[i] = true
			left--
			ok := runResult(r.id, status) == nil
			if ok {
				completed++
			} else {
				notCompleted++
			}
			if flagJSON {
				_ = output.JSONLine(map[string]any{"event": "workflow_done", "repo": r.repo, "workflowId": r.id, "status": status})
			} else if ok {
				output.Successf("%s completed", output.Bold(r.repo))
			} else {
				output.F.Printf("  %s %s ended with status: %s\n", output.Red("✗"), output.Bold(r.repo), safeText(status))
			}
		}
		if left > 0 {
			time.Sleep(waitPoll)
		}
	}
	if flagJSON {
		_ = output.JSONLine(map[string]any{"event": "all_done", "completed": completed,
			"notCompleted": notCompleted, "startFailed": startFailed, "total": len(runs) + startFailed})
	} else {
		output.F.Println()
		output.F.Printf("  Completed: %d  Not completed: %d  Failed to start: %d\n", completed, notCompleted, startFailed)
	}
	if notCompleted > 0 || startFailed > 0 {
		return fmt.Errorf("%d of %d investigations did not complete", notCompleted+startFailed, len(runs)+startFailed)
	}
	return nil
}

// notice prints a note about the wait on stderr, so --json stdout stays a
// clean stream.
func notice(msg string) {
	fmt.Fprintf(os.Stderr, "  ⚠ %s\n", msg)
}
