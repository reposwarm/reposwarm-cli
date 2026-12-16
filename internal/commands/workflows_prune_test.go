package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// pruneAPI is a fake API for prune: a list of runs and, per workflow id, the
// HTTP status its terminate call answers (200 when not set). It records every
// terminate call with its body.
type pruneAPI struct {
	mu      sync.Mutex
	runs    []map[string]any
	answer  map[string]int
	calls   []string
	bodies  []map[string]any
	listErr int
}

func (p *pruneAPI) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && r.URL.Path == "/workflows" {
			if p.listErr != 0 {
				w.WriteHeader(p.listErr)
				json.NewEncoder(w).Encode(map[string]string{"error": "list broke"})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"executions": p.runs}})
			return
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/terminate") {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/workflows/"), "/terminate")
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			p.mu.Lock()
			p.calls = append(p.calls, id)
			p.bodies = append(p.bodies, body)
			p.mu.Unlock()
			if code := p.answer[id]; code != 0 && code != 200 {
				w.WriteHeader(code)
				json.NewEncoder(w).Encode(map[string]string{"error": "terminate answered " + http.StatusText(code)})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"terminated": true}})
			return
		}
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	orig := os.Getenv("HOME")
	os.Setenv("HOME", home)
	t.Cleanup(func() { os.Setenv("HOME", orig) })
	os.MkdirAll(home+"/.reposwarm", 0o700)
	cfg, _ := json.Marshal(map[string]any{"apiUrl": srv.URL, "apiToken": "test-token"})
	os.WriteFile(home+"/.reposwarm/config.json", cfg, 0o600)
}

func pruneRunsFixture() []map[string]any {
	return []map[string]any{
		{"workflowId": "wf-run-1", "runId": "r1", "status": "Running", "startTime": "2026-01-01T00:00:00Z"},
		{"workflowId": "wf-run-2", "runId": "r2", "status": "Running", "startTime": "2026-01-01T00:00:00Z"},
		{"workflowId": "wf-run-3", "runId": "r3", "status": "Running", "startTime": "2026-01-01T00:00:00Z"},
		{"workflowId": "wf-done-1", "runId": "r4", "status": "Completed", "startTime": "2026-01-01T00:00:00Z", "closeTime": "2026-01-01T01:00:00Z"},
		{"workflowId": "wf-failed-1", "runId": "r5", "status": "Failed", "startTime": "2026-01-01T00:00:00Z", "closeTime": "2026-01-01T01:00:00Z"},
	}
}

type pruneJSON struct {
	Terminated int                               `json:"terminated"`
	Deleted    int                               `json:"deleted"`
	Kept       int                               `json:"kept"`
	Failed     int                               `json:"failed"`
	Pruned     *int                              `json:"pruned"`
	Runs       []struct{ Outcome, Error string } `json:"runs"`
}

// R4-7: prune said "Pruned N" while it removed nothing and ignored every
// error. Now each outcome is counted, a failed call is shown, and any
// failure makes the exit code non-zero.
func TestPrune_SaysWhatHappened(t *testing.T) {
	cases := []struct {
		name                     string
		runs                     []map[string]any
		status                   string
		answer                   map[string]int
		wantCalls                []string
		terminated, kept, failed int
		wantErr                  bool
	}{
		{name: "no runs", runs: []map[string]any{}},
		{name: "default: closed runs are kept, no call", runs: pruneRunsFixture(), kept: 2},
		{name: "running: all terminated", runs: pruneRunsFixture(), status: "running",
			wantCalls: []string{"wf-run-1", "wf-run-2", "wf-run-3"}, terminated: 3},
		{name: "a 404 is a failure", runs: pruneRunsFixture(), status: "running", answer: map[string]int{"wf-run-1": 404},
			wantCalls: []string{"wf-run-1", "wf-run-2", "wf-run-3"}, terminated: 2, failed: 1, wantErr: true},
		{name: "a 500 mid-list: the rest still run", runs: pruneRunsFixture(), status: "running", answer: map[string]int{"wf-run-2": 500},
			wantCalls: []string{"wf-run-1", "wf-run-2", "wf-run-3"}, terminated: 2, failed: 1, wantErr: true},
		{name: "a 409 (closed since the list) is a failure", runs: pruneRunsFixture(), status: "running,completed", answer: map[string]int{"wf-run-3": 409},
			wantCalls: []string{"wf-run-1", "wf-run-2", "wf-run-3"}, terminated: 2, kept: 1, failed: 1, wantErr: true},
	}
	for _, c := range cases {
		for _, asJSON := range []bool{true, false} {
			name := c.name
			if asJSON {
				name += " --json"
			}
			t.Run(name, func(t *testing.T) {
				p := &pruneAPI{runs: c.runs, answer: c.answer}
				p.start(t)
				args := []string{"wf", "prune", "-y"}
				if c.status != "" {
					args = append(args, "--status", c.status)
				}
				if asJSON {
					args = append(args, "--json")
				}
				out, err := runCmd(t, args...)
				if (err != nil) != c.wantErr {
					t.Fatalf("err = %v, want error %v\n%s", err, c.wantErr, out)
				}
				if strings.Join(p.calls, ",") != strings.Join(c.wantCalls, ",") {
					t.Errorf("terminate calls %q, want %q", p.calls, c.wantCalls)
				}
				for i, b := range p.bodies {
					if b["runId"] == nil || b["runId"] == "" {
						t.Errorf("call %d sent no runId: %v", i, b)
					}
				}
				if strings.Contains(out, "Pruned") {
					t.Errorf("still says Pruned:\n%s", out)
				}
				if asJSON {
					var got pruneJSON
					if err := json.Unmarshal([]byte(out), &got); err != nil {
						t.Fatalf("bad JSON: %v\n%s", err, out)
					}
					if got.Terminated != c.terminated || got.Kept != c.kept || got.Failed != c.failed || got.Deleted != 0 || got.Pruned != nil {
						t.Errorf("counts %+v, want terminated %d kept %d failed %d", got, c.terminated, c.kept, c.failed)
					}
					if len(got.Runs) != c.terminated+c.kept+c.failed {
						t.Errorf("runs %d", len(got.Runs))
					}
					for _, r := range got.Runs {
						if (r.Outcome == "failed") != (r.Error != "") {
							t.Errorf("run %+v: a failure must carry its error, and only a failure", r)
						}
					}
					return
				}
				want := []string{"Terminated " + itoa(c.terminated), "deleted 0", "kept " + itoa(c.kept) + " closed", "failed " + itoa(c.failed)}
				for _, w := range want {
					if !strings.Contains(out, w) {
						t.Errorf("output lacks %q:\n%s", w, out)
					}
				}
				if c.failed > 0 && !strings.Contains(out, "): failed: ") {
					t.Errorf("failure not shown:\n%s", out)
				}
			})
		}
	}
}

// --dry-run calls nothing and says what would happen to each run.
func TestPrune_DryRun(t *testing.T) {
	p := &pruneAPI{runs: pruneRunsFixture()}
	p.start(t)
	out, err := runCmd(t, "wf", "prune", "--dry-run", "--status", "running,failed", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got["wouldTerminate"] != float64(3) || got["kept"] != float64(1) || got["deleted"] != float64(0) || len(p.calls) != 0 {
		t.Errorf("dry run %v, calls %q", got, p.calls)
	}
}

// A list that fails stops prune with an error before any call.
func TestPrune_ListFails(t *testing.T) {
	p := &pruneAPI{listErr: 500}
	p.start(t)
	if _, err := runCmd(t, "wf", "prune", "-y", "--json"); err == nil || len(p.calls) != 0 {
		t.Errorf("err = %v, calls %q", err, p.calls)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
