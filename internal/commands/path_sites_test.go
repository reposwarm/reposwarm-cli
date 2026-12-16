package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Names with a "/" so a raw (unescaped) name at any call site changes the
// request line the test expects.
const (
	siteRepo   = "o/r"
	siteRepo2  = "o/r2"
	siteSec    = "s/1"
	siteWF     = "investigate-single-o/r-1765891234567"
	sitePrompt = "p/q"
	siteWorker = "w/1"
	siteKey    = "A/B"
	siteAsk    = "ask/1"
)

// siteAPI answers every route the commands below call, for the names above
// only, and records each raw request line. Host-control routes
// (any non-GET to /workers/:id/restart or /services/...) are never served:
// a call to one is recorded as forbidden and the test fails.
type siteAPI struct {
	wfStatus  string // status of siteWF in GET /workflows
	noPrompts bool   // GET /prompts is empty (prompts list then samples the wiki)
	noCancel  bool   // POST /workflows/:id/cancel 404s, as on the real API
	runningN  int    // GET /workflows/:id answers Running this many times first

	mu        sync.Mutex
	sent      []string
	forbidden []string
}

func (s *siteAPI) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if err := os.MkdirAll(dir+"/.reposwarm", 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"apiUrl": srv.URL, "apiToken": "test-token"})
	if err := os.WriteFile(dir+"/.reposwarm/config.json", cfg, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *siteAPI) serve(w http.ResponseWriter, r *http.Request) {
	line := r.Method + " " + r.URL.EscapedPath()
	s.mu.Lock()
	s.sent = append(s.sent, line)
	s.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": v})
	}
	var seg []string
	for _, p := range strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/") {
		d, err := url.PathUnescape(p)
		if err != nil {
			reply(400, nil)
			return
		}
		seg = append(seg, d)
	}
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	wf := map[string]any{"workflowId": siteWF, "runId": "r1", "status": s.wfStatus, "type": "InvestigateSingleRepoWorkflow", "startTime": old}
	section := map[string]any{"repo": siteRepo, "section": "hl_overview", "content": "doc of " + siteRepo, "createdAt": old}
	n := len(seg)
	at := func(i int, v string) bool { return n > i && seg[i] == v }
	switch {
	case r.Method != http.MethodGet && ((at(0, "workers") && n == 3 && seg[2] == "restart") || at(0, "services")):
		s.mu.Lock()
		s.forbidden = append(s.forbidden, line)
		s.mu.Unlock()
		reply(404, nil)
	case at(0, "health"):
		reply(200, map[string]any{"status": "healthy", "temporal": map[string]any{"connected": true, "taskQueue": "q"},
			"dynamodb": map[string]any{"connected": true}, "worker": map[string]any{"connected": true, "count": 1, "status": "healthy"}})
	case at(0, "wiki") && n == 1:
		reply(200, map[string]any{"repos": []map[string]any{{"name": siteRepo, "sectionCount": 2}, {"name": siteRepo2, "sectionCount": 2}}})
	case at(0, "wiki") && n == 2 && (seg[1] == siteRepo || seg[1] == siteRepo2):
		reply(200, map[string]any{"repo": seg[1], "hasDocs": true, "sections": []map[string]any{{"id": "hl_overview", "createdAt": old}, {"id": siteSec, "createdAt": old}}})
	case at(0, "wiki") && n == 3 && (seg[1] == siteRepo || seg[1] == siteRepo2) && (seg[2] == "hl_overview" || seg[2] == siteSec):
		reply(200, section)
	case at(0, "workflows") && n == 1:
		reply(200, map[string]any{"executions": []any{wf}})
	case at(0, "workflows") && n >= 2 && seg[1] == siteWF:
		switch {
		case n == 2 && s.runningN > 0:
			s.mu.Lock()
			s.runningN--
			s.mu.Unlock()
			reply(200, wf)
		case n == 2:
			done := map[string]any{}
			for k, v := range wf {
				done[k] = v
			}
			done["status"] = "Completed"
			reply(200, done)
		case n == 3 && seg[2] == "history":
			reply(200, map[string]any{"events": []any{}})
		case n == 3 && seg[2] == "cancel" && s.noCancel:
			reply(404, nil)
		case n == 3 && (seg[2] == "terminate" || seg[2] == "cancel"):
			reply(200, map[string]any{"ok": true})
		default:
			reply(404, nil)
		}
	case at(0, "repos") && n == 1:
		reply(200, []map[string]any{{"name": siteRepo, "url": "https://github.com/" + siteRepo, "enabled": true}})
	case at(0, "repos") && n == 2 && seg[1] == siteRepo:
		reply(200, map[string]any{"name": siteRepo, "url": "https://github.com/" + siteRepo, "enabled": true})
	case at(0, "investigate") && at(1, "single"):
		reply(200, map[string]any{"workflowId": siteWF, "status": "started"})
	case at(0, "prompts") && n == 1:
		if s.noPrompts {
			reply(200, []any{})
			return
		}
		reply(200, []map[string]any{{"name": sitePrompt, "type": "base", "enabled": true}})
	case at(0, "prompts") && n >= 2 && seg[1] == sitePrompt:
		reply(200, map[string]any{"name": sitePrompt, "template": "t", "versions": []any{}})
	case at(0, "prompts") && n == 3 && seg[1] == "types" && seg[2] == sitePrompt:
		reply(200, []map[string]any{{"name": sitePrompt}})
	case at(0, "workers") && n == 1:
		reply(200, map[string]any{"workers": []map[string]any{{"name": siteWorker, "status": "healthy"}}, "total": 1, "healthy": 1})
	case at(0, "workers") && n >= 2 && seg[1] == siteWorker:
		reply(200, map[string]any{"name": siteWorker, "status": "healthy", "entries": []any{}})
	case at(0, "workers") && at(1, "worker-1") && at(2, "env") && n == 4 && seg[3] == siteKey:
		reply(200, map[string]any{"ok": true})
	case at(0, "ask") && at(1, "arch") && n == 3 && seg[2] == siteAsk:
		reply(200, map[string]any{"askId": siteAsk, "status": "completed", "answer": "ok"})
	default:
		reply(404, nil)
	}
}

// Every changed call site, driven through its command against the fake
// API: the expected request line holds the name as one escaped segment, so
// a raw name at that site fails here.
func TestPathSiteEachCommand(t *testing.T) {
	esc := func(s string) string { return strings.NewReplacer("/", "%2F").Replace(s) }
	R, W := esc(siteRepo), esc(siteWF)
	tmpl := t.TempDir() + "/t.md"
	if err := os.WriteFile(tmpl, []byte("template"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		args      []string
		want      string // a request line that must be sent
		wfStatus  string
		noPrompts bool
		opt       func(*siteAPI)
	}{
		{"results search index", []string{"results", "search", "doc", "--json"}, "GET /wiki/" + R, "Completed", false, nil},
		{"results search section", []string{"results", "search", "doc", "--json"}, "GET /wiki/" + R + "/hl_overview", "Completed", false, nil},
		{"results audit", []string{"results", "audit", "--json"}, "GET /wiki/" + R, "Completed", false, nil},
		{"repos enable", []string{"repos", "enable", siteRepo, "--json"}, "PATCH /repos/" + R, "Completed", false, nil},
		{"repos disable", []string{"repos", "disable", siteRepo, "--json"}, "PATCH /repos/" + R, "Completed", false, nil},
		{"repos remove", []string{"repos", "remove", siteRepo, "-y", "--json"}, "DELETE /repos/" + R, "Completed", false, nil},
		{"workflows retry", []string{"workflows", "retry", siteWF, "-y", "--json"}, "POST /workflows/" + W + "/terminate", "Running", false, nil},
		{"workflows prune", []string{"workflows", "prune", "--status", "running", "-y", "--json"}, "POST /workflows/" + W + "/terminate", "Running", false, nil},
		{"workflows watch", []string{"workflows", "watch", siteWF, "--interval", "1"}, "GET /workflows/" + W, "Running", false, nil},
		{"errors history", []string{"errors", "--json"}, "GET /workflows/" + W + "/history", "Failed", false, nil},
		{"errors stall check", []string{"errors", "--json"}, "GET /workflows/" + W + "/history", "Running", false, nil},
		{"dashboard --json", []string{"dashboard", "--json"}, "GET /wiki/" + R, "Running", false, nil},
		{"doctor stalled check", []string{"doctor", "--json"}, "GET /wiki/" + R, "Running", false, nil},
		{"investigate --replace", []string{"investigate", siteRepo, "--replace", "--force", "--json"}, "POST /workflows/" + W + "/terminate", "Running", false, nil},
		{"investigate --wait", []string{"investigate", siteRepo, "--force", "--wait", "--json"}, "GET /workflows/" + W, "Running", false, nil},
		{"investigate --wait docs", []string{"investigate", siteRepo, "--force", "--wait", "--json"}, "GET /wiki/" + R, "Running", false, nil},
		{"watch --repo status", []string{"workflows", "progress", "--repo", siteRepo, "--json"}, "GET /workflows/" + W, "Running", false, nil},
		{"watch --repo docs", []string{"workflows", "progress", "--repo", siteRepo, "--json"}, "GET /wiki/" + R, "Running", false, nil},
		{"prompts list sampling", []string{"prompts", "list", "--json"}, "GET /wiki/" + R, "Completed", true, nil},
		{"prompts list --type", []string{"prompts", "list", "--type", sitePrompt, "--json"}, "GET /prompts/types/" + esc(sitePrompt), "Completed", false, nil},
		{"prompts show", []string{"prompts", "show", sitePrompt, "--json"}, "GET /prompts/" + esc(sitePrompt), "Completed", false, nil},
		{"prompts delete", []string{"prompts", "delete", sitePrompt, "-y", "--json"}, "DELETE /prompts/" + esc(sitePrompt), "Completed", false, nil},
		{"prompts toggle", []string{"prompts", "toggle", sitePrompt, "--json"}, "PATCH /prompts/" + esc(sitePrompt) + "/toggle", "Completed", false, nil},
		{"prompts order", []string{"prompts", "order", sitePrompt, "2", "--json"}, "PATCH /prompts/" + esc(sitePrompt) + "/order", "Completed", false, nil},
		{"prompts context", []string{"prompts", "context", sitePrompt, "x", "--json"}, "PATCH /prompts/" + esc(sitePrompt) + "/context", "Completed", false, nil},
		{"prompts versions", []string{"prompts", "versions", sitePrompt, "--json"}, "GET /prompts/" + esc(sitePrompt) + "/versions", "Completed", false, nil},
		{"prompts rollback", []string{"prompts", "rollback", sitePrompt, "1", "--json"}, "POST /prompts/" + esc(sitePrompt) + "/rollback", "Completed", false, nil},
		{"workers show", []string{"workers", "show", siteWorker, "--json"}, "GET /workers/" + esc(siteWorker), "Completed", false, nil},
		{"results diff repo2 index", []string{"results", "diff", siteRepo2, siteRepo, "--json"}, "GET /wiki/" + R, "Completed", false, nil},
		{"results diff repo1 section", []string{"results", "diff", siteRepo, siteRepo2, siteSec, "--json"}, "GET /wiki/" + R + "/" + esc(siteSec), "Completed", false, nil},
		{"results diff repo2 section", []string{"results", "diff", siteRepo2, siteRepo, siteSec, "--json"}, "GET /wiki/" + R + "/" + esc(siteSec), "Completed", false, nil},
		{"results meta section", []string{"results", "meta", siteRepo, siteSec, "--json"}, "GET /wiki/" + R + "/" + esc(siteSec), "Completed", false, nil},
		{"results search all sections", []string{"results", "search", "doc", "--json"}, "GET /wiki/" + R + "/" + esc(siteSec), "Completed", false, nil},
		{"prompts list sampling 2nd repo", []string{"prompts", "list", "--json"}, "GET /wiki/" + esc(siteRepo2), "Completed", true, nil},
		{"workflows cancel fallback terminate", []string{"workflows", "cancel", siteWF, "--json"}, "POST /workflows/" + W + "/terminate", "Running", false, func(s *siteAPI) { s.noCancel = true }},
		{"workflows status -v history", []string{"workflows", "status", siteWF, "-v"}, "GET /workflows/" + W + "/history", "Running", false, nil},
		{"workers show env", []string{"workers", "show", siteWorker}, "GET /workers/" + esc(siteWorker) + "/env", "Completed", false, nil},
		{"investigate --wait docs while running", []string{"investigate", siteRepo, "--force", "--wait", "--json"}, "GET /wiki/" + R, "Running", false, func(s *siteAPI) { s.runningN = 2 }},
		{"prompts update", []string{"prompts", "update", sitePrompt, "--template-file", tmpl, "--json"}, "PATCH /prompts/" + esc(sitePrompt), "Completed", false, nil},
		{"worker-env set", []string{"config", "worker-env", "set", siteKey, "v", "--json"}, "PUT /workers/worker-1/env/" + esc(siteKey), "Completed", false, nil},
		{"worker-env unset", []string{"config", "worker-env", "unset", siteKey, "--json"}, "DELETE /workers/worker-1/env/" + esc(siteKey), "Completed", false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := &siteAPI{wfStatus: c.wfStatus, noPrompts: c.noPrompts}
			if c.opt != nil {
				c.opt(api)
			}
			api.start(t)
			oldPoll := waitPoll
			waitPoll = 10 * time.Millisecond
			t.Cleanup(func() { waitPoll = oldPoll })
			out, err := runCmd(t, c.args...)
			api.mu.Lock()
			defer api.mu.Unlock()
			found := false
			for _, l := range api.sent {
				found = found || l == c.want
			}
			if !found {
				t.Errorf("%q: %q not sent (err %v)\nsent %q\n%s", c.args, c.want, err, api.sent, out)
			}
			if len(api.forbidden) > 0 {
				t.Errorf("called a host-control route: %q", api.forbidden)
			}
		})
	}
}

// MF-1: a refused request (empty id) ends the poll loops at once with a
// non-zero exit; it is not a poll failure to retry.
func TestRefusalEndsPollLoops(t *testing.T) {
	api := &siteAPI{wfStatus: "Running"}
	api.start(t)
	done := make(chan error, 1)
	go func() {
		_, err := runCmd(t, "workflows", "watch", "", "--interval", "1")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "refused: empty name") {
			t.Errorf("watch \"\": %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal(`workflows watch "" still polling after 10 s`)
	}
	client, err := getClient()
	if err != nil {
		t.Fatal(err)
	}
	p := &runPoller{client: client, id: ""}
	if _, _, err := p.poll(); err == nil || !strings.Contains(err.Error(), "refused: empty name") {
		t.Errorf("runPoller on a refusal: %v (misses %d)", err, p.misses)
	}
	if len(api.sent) != 0 {
		t.Errorf("a refused request was sent: %q", api.sent)
	}
}

// export --all: two names that map to one file are not overwritten; the
// later one is skipped with a message and the command exits non-zero.
func TestExportAllCollisionSkipped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		seg := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
		var v any
		switch len(seg) {
		case 1:
			v = map[string]any{"repos": []map[string]any{{"name": "a/b"}, {"name": "a~b"}, {"name": "c"}}}
		case 2:
			v = map[string]any{"sections": []map[string]any{{"id": "s"}}}
		case 3:
			name, _ := url.PathUnescape(seg[1])
			v = map[string]any{"content": "doc of " + name}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": v})
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	_ = os.MkdirAll(home+"/.reposwarm", 0o700)
	cfg, _ := json.Marshal(map[string]any{"apiUrl": srv.URL, "apiToken": "test-token"})
	_ = os.WriteFile(home+"/.reposwarm/config.json", cfg, 0o600)
	dir := t.TempDir()
	out, errOut, err := runCmdStderr(t, "results", "export", "--all", "-d", dir)
	if err == nil || !strings.Contains(err.Error(), "1 of 3 repos were not exported") {
		t.Errorf("exit 0 or wrong error: %v\n%s%s", err, out, errOut)
	}
	if !strings.Contains(out+errOut, "Skipped a~b: its file a~b.arch.md was already written for a/b") {
		t.Errorf("no skip message:\n%s%s", out, errOut)
	}
	b, _ := os.ReadFile(dir + "/a~b.arch.md")
	if !strings.Contains(string(b), "doc of a/b") {
		t.Errorf("a~b.arch.md overwritten: %q", b)
	}
	if _, err := os.Stat(dir + "/c.arch.md"); err != nil {
		t.Errorf("c not exported: %v", err)
	}
}
