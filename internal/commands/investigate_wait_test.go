package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// fastWait makes --wait poll every millisecond and give a run up after 5
// failed reads, so tests do not sleep.
func fastWait(t *testing.T) {
	t.Helper()
	poll, misses := waitPoll, waitMaxMisses
	waitPoll, waitMaxMisses = time.Millisecond, 5
	t.Cleanup(func() { waitPoll, waitMaxMisses = poll, misses })
}

// jsonLines checks that every line of out is one JSON object and returns them.
func jsonLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var objs []map[string]any
	for i, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %d is not one JSON object (%v): %q\nall:\n%s", i+1, err, line, out)
		}
		objs = append(objs, m)
	}
	return objs
}

// runAPI is a fake reposwarm-api for --wait: start replies, per-run status
// sequences, older runs of the same repo, and wiki sections.
type runAPI struct {
	mu        sync.Mutex
	startCode map[string]int            // repo -> status of POST /investigate/single (default 202)
	startBody map[string]map[string]any // repo -> reply body
	statuses  map[string][]string       // workflow id -> statuses, one per read; the last repeats
	fail      map[string]int            // workflow id -> reads that answer 503 first
	reads     map[string]int            // workflow id -> GET /workflows/<id> count
	sections  []map[string]any          // GET /wiki/<repo> sections
	repos     []string                  // GET /repos
}

const newRunStart = "2026-12-15T22:44:56.252046Z"

// olderRuns are earlier runs of my-repo, as GET /workflows lists them: the
// newest is Terminated. The run a start creates is not in the list yet.
var olderRuns = []map[string]any{
	{"workflowId": "investigate-single-my-repo-1797373867", "status": "Terminated", "type": "InvestigateSingleRepoWorkflow",
		"startTime": "2026-12-15T22:31:07.886257Z", "closeTime": "2026-12-15T22:31:33.601535Z"},
	{"workflowId": "investigate-single-my-repo-1797373838", "status": "Completed", "type": "InvestigateSingleRepoWorkflow",
		"startTime": "2026-12-15T22:30:38.847207Z", "closeTime": "2026-12-15T22:35:32.720748Z"},
}

func newRunAPI() *runAPI {
	a := &runAPI{
		startCode: map[string]int{}, startBody: map[string]map[string]any{},
		statuses: map[string][]string{}, fail: map[string]int{}, reads: map[string]int{},
		repos: []string{"my-repo"},
	}
	// 17 sections from the earlier run, 2 from the new one.
	for _, s := range investigationSteps {
		a.sections = append(a.sections, map[string]any{"id": s.ID, "createdAt": "2026-12-15T22:35:00Z"})
	}
	a.sections[0]["createdAt"] = "2026-12-15T22:46:00Z"
	a.sections[1]["createdAt"] = "2026-12-15T22:47:00Z"
	return a
}

func (a *runAPI) serve(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		reply := func(code int, body any) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(body)
		}
		path := r.URL.EscapedPath()
		switch {
		case r.Method == "POST" && path == "/investigate/single":
			var req struct {
				RepoName string `json:"repo_name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			code := a.startCode[req.RepoName]
			body, ok := a.startBody[req.RepoName]
			if !ok {
				body = map[string]any{"workflowId": "run-" + req.RepoName, "status": "started"}
			}
			if code == 0 || code == 202 {
				reply(202, map[string]any{"data": body})
			} else {
				reply(code, body)
			}
		case r.Method == "GET" && path == "/workflows":
			reply(200, map[string]any{"data": map[string]any{"executions": olderRuns}})
		case r.Method == "GET" && strings.HasPrefix(path, "/workflows/"):
			id := strings.TrimPrefix(path, "/workflows/")
			a.reads[id]++
			if a.fail[id] > 0 {
				a.fail[id]--
				reply(503, map[string]any{"error": "temporal unavailable"})
				return
			}
			seq, ok := a.statuses[id]
			if !ok {
				reply(404, map[string]any{"error": "Workflow not found"})
				return
			}
			n := a.reads[id] - 1
			if n >= len(seq) {
				n = len(seq) - 1
			}
			reply(200, map[string]any{"data": map[string]any{"workflowId": id, "status": seq[n], "startTime": newRunStart}})
		case r.Method == "GET" && strings.HasPrefix(path, "/wiki/"):
			reply(200, map[string]any{"data": map[string]any{"repo": "my-repo", "sections": a.sections}})
		case r.Method == "GET" && path == "/repos":
			var list []map[string]any
			for _, name := range a.repos {
				list = append(list, map[string]any{"name": name, "enabled": true})
			}
			reply(200, map[string]any{"data": list})
		default:
			reply(404, map[string]any{"error": "not found"})
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{"apiUrl": srv.URL, "apiToken": "test-token"})
}

// R3-2: --wait follows the run the start returned, never an older run of
// the same repo, and counts only the steps that run wrote.
func TestWaitFollowsTheStartedRun(t *testing.T) {
	fastWait(t)
	a := newRunAPI()
	a.statuses["run-my-repo"] = []string{"Running", "Running", "Running", "Completed"}
	a.serve(t)

	out, _, err := runCmdStderr(t, "investigate", "my-repo", "--force", "--json", "--wait")
	if err != nil {
		t.Fatalf("err = %v, want nil (run completed)\n%s", err, out)
	}
	objs := jsonLines(t, out)
	steps := 0
	for _, o := range objs {
		if o["workflowId"] != "run-my-repo" {
			t.Errorf("line about another run: %v", o)
		}
		if o["event"] == "step_complete" {
			steps++
		}
	}
	last := objs[len(objs)-1]
	if last["event"] != "workflow_done" || last["status"] != "Completed" {
		t.Errorf("last line = %v, want workflow_done Completed", last)
	}
	if steps != 2 {
		t.Errorf("%d step_complete lines, want 2 (sections of the earlier run must not count)", steps)
	}
	if a.reads["run-my-repo"] != 4 {
		t.Errorf("read the run %d times, want 4 (until it completed)", a.reads["run-my-repo"])
	}
	for _, old := range olderRuns {
		if a.reads[old["workflowId"].(string)] > 0 {
			t.Errorf("read older run %s", old["workflowId"])
		}
	}

	// Text mode follows the same run.
	a.reads = map[string]int{}
	out, err = runCmd(t, "investigate", "my-repo", "--force", "--wait")
	if err != nil || strings.Contains(out, "No active investigation") || !strings.Contains(out, "Investigation complete") {
		t.Errorf("text --wait: err = %v\n%s", err, out)
	}
}

// The exit code follows the run's end state: 0 only for Completed.
func TestWaitExitCodeMatchesRunEnd(t *testing.T) {
	for _, end := range []string{"Completed", "Failed", "Terminated", "Timed_out", "Canceled"} {
		for _, mode := range [][]string{{"--json"}, {}} {
			t.Run(end+strings.Join(mode, ""), func(t *testing.T) {
				fastWait(t)
				a := newRunAPI()
				a.statuses["run-my-repo"] = []string{"Running", end}
				a.serve(t)
				args := append([]string{"investigate", "my-repo", "--force", "--wait"}, mode...)
				out, err := runCmd(t, args...)
				if (err == nil) != (end == "Completed") {
					t.Errorf("err = %v for a run that ended %s", err, end)
				}
				if len(mode) > 0 {
					last := jsonLines(t, out)
					if l := last[len(last)-1]; l["status"] != end {
						t.Errorf("last line = %v, want status %s", l, end)
					}
				}
			})
		}
	}
}

func TestWaitStartReplies(t *testing.T) {
	tests := []struct {
		name    string
		code    int
		body    map[string]any
		args    []string
		wantErr string // "" = success
	}{
		{"409 names the running run: follow it", 409,
			map[string]any{"error": "an investigation of 'my-repo' is already running (busy-1)", "workflowId": "busy-1"},
			[]string{"--json", "--wait"}, ""},
		{"409 names no run", 409, map[string]any{"error": "workflow already running for this repo"},
			[]string{"--json", "--wait"}, "did not name the running investigation"},
		{"409 without --wait", 409, map[string]any{"error": "already running", "workflowId": "busy-1"},
			nil, "API error (409)"},
		{"202 without an id", 202, map[string]any{"status": "started"},
			[]string{"--wait"}, "returned no workflow id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fastWait(t)
			a := newRunAPI()
			a.startCode["my-repo"], a.startBody["my-repo"] = tt.code, tt.body
			a.statuses["busy-1"] = []string{"Running", "Completed"}
			a.serve(t)
			out, stderr, err := runCmdStderr(t, append([]string{"investigate", "my-repo", "--force"}, tt.args...)...)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				objs := jsonLines(t, out)
				if l := objs[len(objs)-1]; l["workflowId"] != "busy-1" || l["status"] != "Completed" {
					t.Errorf("last line = %v, want busy-1 Completed", l)
				}
				if !strings.Contains(stderr, "already running (busy-1); following it") {
					t.Errorf("stderr does not say it follows the running run: %q", stderr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
			if a.reads["busy-1"] > 0 {
				t.Errorf("followed busy-1 although it should not")
			}
		})
	}
}

// A run that cannot be read is given up after waitMaxMisses reads in a row;
// a short API outage is ridden out.
func TestWaitLostAndOutage(t *testing.T) {
	fastWait(t)
	a := newRunAPI() // no statuses: GET /workflows/run-my-repo answers 404
	a.serve(t)
	out, err := runCmd(t, "investigate", "my-repo", "--force", "--json", "--wait")
	if err == nil || !strings.Contains(err.Error(), "lost track of investigation run-my-repo") {
		t.Errorf("vanished run: err = %v", err)
	}
	if l := jsonLines(t, out); l[len(l)-1]["event"] != "workflow_lost" {
		t.Errorf("last line = %v, want workflow_lost", l[len(l)-1])
	}

	a.statuses["run-my-repo"] = []string{"Completed"}
	a.fail["run-my-repo"] = 4 // below waitMaxMisses
	a.reads = map[string]int{}
	if _, err := runCmd(t, "investigate", "my-repo", "--force", "--json", "--wait"); err != nil {
		t.Errorf("4 failed reads then Completed: err = %v", err)
	}
}

// --all --wait follows every run it started by id, writes JSON Lines, and
// fails when one run fails or one start fails.
func TestWaitAllOneRepoFails(t *testing.T) {
	fastWait(t)
	a := newRunAPI()
	a.repos = []string{"good", "bad", "broken"}
	a.statuses["run-good"] = []string{"Running", "Completed"}
	a.statuses["run-bad"] = []string{"Running", "Running", "Failed"}
	a.startCode["broken"], a.startBody["broken"] = 500, map[string]any{"error": "boom"}
	a.serve(t)

	out, err := runCmd(t, "investigate", "--all", "--force", "--json", "--wait")
	if err == nil || !strings.Contains(err.Error(), "2 of 3 investigations did not complete") {
		t.Errorf("err = %v", err)
	}
	ends := map[string]any{}
	var last map[string]any
	for _, o := range jsonLines(t, out) {
		switch o["event"] {
		case "workflow_done":
			ends[o["repo"].(string)] = o["status"]
		case "start_failed":
			ends[o["repo"].(string)] = "start_failed"
		}
		last = o
	}
	if ends["good"] != "Completed" || ends["bad"] != "Failed" || ends["broken"] != "start_failed" {
		t.Errorf("ends = %v", ends)
	}
	if last["event"] != "all_done" || last["completed"] != float64(1) {
		t.Errorf("last line = %v, want all_done with 1 completed", last)
	}

	// All complete: exit 0.
	a.repos = []string{"good"}
	a.reads = map[string]int{}
	if _, err := runCmd(t, "investigate", "--all", "--force", "--wait"); err != nil {
		t.Errorf("all completed: err = %v", err)
	}
}

// run 5 R5-8: a re-run that reused every section (same commit and
// prompts) ended Completed with "completed: 0" of 17. workflow_done now
// counts reused sections as completed, and says how many this run wrote.
func TestWaitDoneCountsKeptSections(t *testing.T) {
	for _, c := range []struct {
		name                     string
		fresh                    int    // sections written by the new run
		end                      string // the run's end state
		completed, written, kept float64
	}{
		{"all reused", 0, "Completed", 17, 0, 17},
		{"two written", 2, "Completed", 17, 2, 15},
		// round 2: a run that did not complete counts only what it wrote.
		{"failed: only written counts", 2, "Failed", 2, 2, 15},
		{"terminated, none written", 0, "Terminated", 0, 0, 17},
	} {
		t.Run(c.name, func(t *testing.T) {
			fastWait(t)
			a := newRunAPI()
			for i, s := range a.sections {
				s["createdAt"] = "2026-12-15T22:35:00Z"
				if i < c.fresh {
					s["createdAt"] = "2026-12-15T22:46:00Z"
				}
			}
			a.statuses["run-my-repo"] = []string{"Running", c.end}
			a.serve(t)
			out, _, err := runCmdStderr(t, "investigate", "my-repo", "--force", "--json", "--wait")
			if (err != nil) != (c.end != "Completed") {
				t.Fatalf("err = %v\n%s", err, out)
			}
			objs := jsonLines(t, out)
			last := objs[len(objs)-1]
			if last["event"] != "workflow_done" || last["completed"] != c.completed || last["written"] != c.written || last["kept"] != c.kept || last["total"] != float64(17) {
				t.Errorf("workflow_done = %v", last)
			}
		})
	}
}
