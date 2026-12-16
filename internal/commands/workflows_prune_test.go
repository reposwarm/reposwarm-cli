package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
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
	// pages, when set, answers the list by the nextPageToken asked for
	// ("" is the first page); a token with no entry is a 400.
	pages map[string]prunePage
	asked []string
}

type prunePage struct {
	runs []map[string]any
	next string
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
			if p.pages != nil {
				tok := r.URL.Query().Get("nextPageToken")
				p.mu.Lock()
				p.asked = append(p.asked, tok)
				p.mu.Unlock()
				pg, ok := p.pages[tok]
				if !ok {
					w.WriteHeader(400)
					json.NewEncoder(w).Encode(map[string]string{"error": "nextPageToken is not valid"})
					return
				}
				data := map[string]any{"executions": pg.runs}
				if pg.next != "" {
					data["nextPageToken"] = pg.next
				}
				json.NewEncoder(w).Encode(map[string]any{"data": data})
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

func runningRun(id string) map[string]any {
	return map[string]any{"workflowId": id, "runId": "r-" + id, "status": "Running", "startTime": "2026-01-01T00:00:00Z"}
}

type prunePagedJSON struct {
	Terminated int    `json:"terminated"`
	Kept       int    `json:"kept"`
	Pages      int    `json:"pages"`
	Incomplete string `json:"incomplete"`
}

// Round 2: the API pages /workflows with nextPageToken (api PR #41). Prune
// reads every page, stops at a token it has already seen and at a page cap,
// and says so when it did not read every run.
func TestPrune_Pages(t *testing.T) {
	loopPages := map[string]prunePage{
		"":   {runs: []map[string]any{runningRun("a")}, next: "t1"},
		"t1": {runs: []map[string]any{runningRun("b")}, next: "t2"},
		"t2": {runs: []map[string]any{runningRun("c")}, next: "t1"},
	}
	capPages := map[string]prunePage{}
	for i := 0; i < prunePageCap+5; i++ {
		tok := ""
		if i > 0 {
			tok = "p" + itoa(i)
		}
		capPages[tok] = prunePage{runs: []map[string]any{runningRun("cap-" + itoa(i))}, next: "p" + itoa(i+1)}
	}
	cases := []struct {
		name       string
		pages      map[string]prunePage
		wantAsked  []string
		wantCalls  int
		incomplete string // part of the reason; "" means every page was read
	}{
		{name: "two pages", pages: map[string]prunePage{
			"":        {runs: []map[string]any{runningRun("a"), runningRun("b")}, next: "tok/2+="},
			"tok/2+=": {runs: []map[string]any{runningRun("c"), runningRun("b")}},
		}, wantAsked: []string{"", "tok/2+="}, wantCalls: 3},
		{name: "API without a token field", pages: map[string]prunePage{
			"": {runs: []map[string]any{runningRun("a"), runningRun("b")}},
		}, wantAsked: []string{""}, wantCalls: 2},
		{name: "token loop", pages: loopPages, wantAsked: []string{"", "t1", "t2"}, wantCalls: 3, incomplete: "same page token twice"},
		{name: "page cap", pages: capPages, wantCalls: prunePageCap, incomplete: "cap of 20 pages"},
	}
	for _, c := range cases {
		for _, asJSON := range []bool{true, false} {
			name := c.name
			if asJSON {
				name += " --json"
			}
			t.Run(name, func(t *testing.T) {
				p := &pruneAPI{pages: c.pages}
				p.start(t)
				args := []string{"wf", "prune", "-y", "--status", "running"}
				if asJSON {
					args = append(args, "--json")
				}
				out, err := runCmd(t, args...)
				// round 3: a prune that did not read every page exits non-zero
				if (err != nil) != (c.incomplete != "") {
					t.Fatalf("err = %v, want an error only when incomplete (%q)\n%s", err, c.incomplete, out)
				}
				if err != nil && !strings.Contains(err.Error(), c.incomplete) {
					t.Errorf("error does not say why: %v", err)
				}
				if c.wantAsked != nil && strings.Join(p.asked, ",") != strings.Join(c.wantAsked, ",") {
					t.Errorf("asked tokens %q, want %q", p.asked, c.wantAsked)
				}
				if len(p.asked) > prunePageCap {
					t.Errorf("read %d pages, cap is %d", len(p.asked), prunePageCap)
				}
				if len(p.calls) != c.wantCalls {
					t.Errorf("terminate calls %q, want %d", p.calls, c.wantCalls)
				}
				if asJSON {
					var got prunePagedJSON
					if err := json.Unmarshal([]byte(out), &got); err != nil {
						t.Fatalf("not JSON: %v\n%s", err, out)
					}
					if got.Terminated != c.wantCalls || got.Pages != len(p.asked) {
						t.Errorf("terminated %d pages %d, want %d and %d", got.Terminated, got.Pages, c.wantCalls, len(p.asked))
					}
					if (c.incomplete == "") != (got.Incomplete == "") || !strings.Contains(got.Incomplete, c.incomplete) {
						t.Errorf("incomplete %q, want %q", got.Incomplete, c.incomplete)
					}
					return
				}
				said := strings.Contains(out, "Not every run was read")
				if said != (c.incomplete != "") || !strings.Contains(out, c.incomplete) {
					t.Errorf("words do not match incomplete=%q:\n%s", c.incomplete, out)
				}
			})
		}
	}
}

// Round 2: the y/N prompt. Only y or Y terminates; n, an empty line and EOF
// cancel with no call.
func TestPrune_Prompt(t *testing.T) {
	for _, c := range []struct {
		name, in  string
		wantCalls int
	}{
		{"n", "n\n", 0}, {"empty line", "\n", 0}, {"EOF", "", 0}, {"yes word", "yes\n", 0},
		{"y", "y\n", 3}, {"Y", "Y\n", 3}, {"y with spaces", "  y  \n", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &pruneAPI{runs: pruneRunsFixture()}
			p.start(t)
			orig := pruneStdin
			pruneStdin = strings.NewReader(c.in)
			t.Cleanup(func() { pruneStdin = orig })
			out, err := runCmd(t, "wf", "prune", "--status", "running")
			if err != nil {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if len(p.calls) != c.wantCalls {
				t.Errorf("calls %q, want %d\n%s", p.calls, c.wantCalls, out)
			}
			if c.wantCalls == 0 && !strings.Contains(out, "Cancelled") {
				t.Errorf("no Cancelled:\n%s", out)
			}
		})
	}
}

// Round 2: --older on a closed run is measured from its close time, not its
// start time; a run with no close time falls back to its start time.
func TestPrune_OlderUsesCloseTime(t *testing.T) {
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	runs := []map[string]any{
		// started long ago, closed just now: not older than 24h
		{"workflowId": "closed-recent", "runId": "r1", "status": "Failed", "startTime": at(72 * time.Hour), "closeTime": at(time.Hour)},
		// closed long ago
		{"workflowId": "closed-old", "runId": "r2", "status": "Failed", "startTime": at(72 * time.Hour), "closeTime": at(48 * time.Hour)},
		// no close time: start time counts
		{"workflowId": "no-close", "runId": "r3", "status": "Failed", "startTime": at(48 * time.Hour)},
		{"workflowId": "new", "runId": "r4", "status": "Failed", "startTime": at(time.Hour)},
	}
	p := &pruneAPI{runs: runs}
	p.start(t)
	out, err := runCmd(t, "wf", "prune", "--older", "24h", "--json")
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	var got struct {
		Runs []struct{ WorkflowID string } `json:"runs"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	var ids []string
	for _, r := range got.Runs {
		ids = append(ids, r.WorkflowID)
	}
	if strings.Join(ids, ",") != "closed-old,no-close" {
		t.Errorf("matched %q, want closed-old,no-close", ids)
	}
}

// Round 3: when not every run was read, the warning comes before the y/N
// question, and --dry-run exits non-zero too.
func TestPrune_IncompleteWarnsFirst(t *testing.T) {
	pages := map[string]prunePage{
		"":   {runs: []map[string]any{runningRun("a")}, next: "t1"},
		"t1": {runs: []map[string]any{runningRun("b")}, next: "t1"},
	}
	t.Run("prompt", func(t *testing.T) {
		p := &pruneAPI{pages: pages}
		p.start(t)
		orig := pruneStdin
		pruneStdin = strings.NewReader("n\n")
		t.Cleanup(func() { pruneStdin = orig })
		out, err := runCmd(t, "wf", "prune", "--status", "running")
		w, q := strings.Index(out, "Not every run was read"), strings.Index(out, "[y/N]")
		if w < 0 || q < 0 || w > q {
			t.Errorf("warning at %d, question at %d:\n%s", w, q, out)
		}
		if strings.Count(out, "Not every run was read") != 1 {
			t.Errorf("warned more than once:\n%s", out)
		}
		if err != nil || len(p.calls) != 0 {
			t.Errorf("cancel: err %v, calls %q", err, p.calls)
		}
	})
	t.Run("prompt answered y: one warning, non-zero", func(t *testing.T) {
		p := &pruneAPI{pages: pages}
		p.start(t)
		orig := pruneStdin
		pruneStdin = strings.NewReader("y\n")
		t.Cleanup(func() { pruneStdin = orig })
		out, err := runCmd(t, "wf", "prune", "--status", "running")
		if n := strings.Count(out, "Not every run was read"); n != 1 {
			t.Errorf("warned %d times:\n%s", n, out)
		}
		if err == nil || len(p.calls) != 2 {
			t.Errorf("err %v, calls %q", err, p.calls)
		}
	})
	for _, asJSON := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry-run json=%v", asJSON), func(t *testing.T) {
			p := &pruneAPI{pages: pages}
			p.start(t)
			args := []string{"wf", "prune", "--status", "running", "--dry-run"}
			if asJSON {
				args = append(args, "--json")
			}
			out, err := runCmd(t, args...)
			if err == nil || !strings.Contains(err.Error(), "same page token twice") {
				t.Errorf("err = %v\n%s", err, out)
			}
			if asJSON && !strings.Contains(out, `"incomplete": "the API gave the same page token twice`) {
				t.Errorf("json:\n%s", out)
			}
		})
	}
}
