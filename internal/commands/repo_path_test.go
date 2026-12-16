package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// pathNames are repo names as the API lists them. Each must reach the API
// as one path segment that decodes back to exactly the name.
var pathNames = []string{
	"jonschlinkert/is-odd", // owner/repo start (R6-1)
	"a%2Fb",                // a literal %2F typed by the user: the name, not a/b
	"50%off",
	"a b",
	"a?b",
	"a#b",
	"..",
	".",
	"é/日本",
	"github.com~o~r",
	"../escape",
	`a\b`,
	"plain",
}

// segmentAPI is a fake API that routes the way Express does: it splits the
// raw (escaped) path on "/" and decodes each segment on its own. A name sent
// unencoded becomes extra segments (404), as on the real API.
type segmentAPI struct {
	mu     sync.Mutex
	paths  []string // raw paths, as sent
	missed []string // requests no route matched (404 or 400)
}

func (s *segmentAPI) start(t *testing.T) {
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

func known(name string) bool {
	for _, n := range pathNames {
		if n == name {
			return true
		}
	}
	return false
}

func (s *segmentAPI) serve(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		raw += "?" + r.URL.RawQuery
	}
	s.mu.Lock()
	s.paths = append(s.paths, r.Method+" "+raw)
	s.mu.Unlock()
	reply := func(code int, v any) {
		if code >= 400 {
			s.mu.Lock()
			s.missed = append(s.missed, r.Method+" "+raw)
			s.mu.Unlock()
		}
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
	section := func(repo, id string) map[string]any {
		return map[string]any{"repo": repo, "section": id, "content": "doc of " + repo + " / " + id, "createdAt": "now"}
	}
	switch {
	case len(seg) == 1 && seg[0] == "wiki":
		var repos []map[string]any
		for _, n := range pathNames {
			repos = append(repos, map[string]any{"name": n, "sectionCount": 1})
		}
		reply(200, map[string]any{"repos": repos})
	case len(seg) == 2 && seg[0] == "wiki" && known(seg[1]):
		reply(200, map[string]any{"repo": seg[1], "hasDocs": true,
			"sections": []map[string]any{{"id": "hl_overview", "createdAt": "now"}, {"id": "a/b sec?", "createdAt": "now"}}})
	case len(seg) == 3 && seg[0] == "wiki" && known(seg[1]) && (seg[2] == "hl_overview" || seg[2] == "a/b sec?"):
		reply(200, section(seg[1], seg[2]))
	case len(seg) == 2 && seg[0] == "repos" && known(seg[1]):
		reply(200, map[string]any{"name": seg[1], "url": "https://github.com/" + seg[1], "enabled": true})
	case len(seg) >= 2 && seg[0] == "workflows" && strings.HasPrefix(seg[1], "investigate-single-") && known(strings.TrimPrefix(seg[1], "investigate-single-")):
		switch {
		case len(seg) == 2:
			reply(200, map[string]any{"workflowId": seg[1], "runId": "r1", "status": "Running", "type": "InvestigateSingleRepoWorkflow"})
		case len(seg) == 3 && seg[2] == "history":
			reply(200, map[string]any{"events": []any{}})
		case len(seg) == 3 && (seg[2] == "terminate" || seg[2] == "cancel"):
			reply(200, map[string]any{"ok": true})
		default:
			reply(404, nil)
		}
	default:
		reply(404, nil)
	}
}

func (s *segmentAPI) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// R6-1: every name `results list` shows opens through every command that
// puts a repo name (or a workflow id holding one) into an API path.
func TestRepoNameIsOnePathSegment(t *testing.T) {
	for _, name := range pathNames {
		wf := "investigate-single-" + name
		for _, c := range []struct {
			cmd  []string
			want string // in stdout
		}{
			{[]string{"results", "sections", name, "--json"}, `"hl_overview"`},
			{[]string{"results", "read", name, "--json"}, "doc of " + name + " / a/b sec?"},
			{[]string{"results", "read", name, "hl_overview", "--json"}, "doc of " + name + " / hl_overview"},
			{[]string{"results", "read", name, "a/b sec?", "--raw"}, "doc of " + name + " / a/b sec?"},
			{[]string{"results", "meta", name, "--json"}, `"hasDocs": true`},
			{[]string{"results", "meta", name, "hl_overview", "--json"}, `"section": "hl_overview"`},
			{[]string{"results", "export", name}, "doc of " + name + " / hl_overview"},
			{[]string{"results", "diff", name, "plain", "--json"}, ""},
			{[]string{"results", "diff", name, "plain", "hl_overview", "--json"}, `"created1": "now"`},
			{[]string{"results", "report", name}, "doc of " + name + " / hl_overview"},
			{[]string{"repos", "show", name, "--json"}, "https://github.com/"},
			{[]string{"workflows", "status", wf, "--json"}, "InvestigateSingleRepoWorkflow"},
			{[]string{"workflows", "history", wf, "--json", "--run-id", "r 1&x"}, ""},
			{[]string{"workflows", "terminate", wf, "-y", "--json"}, ""},
			{[]string{"workflows", "cancel", wf, "--json"}, ""},
		} {
			t.Run(name+" "+strings.Join(c.cmd[:2], " "), func(t *testing.T) {
				api := &segmentAPI{}
				api.start(t)
				out, err := runCmd(t, c.cmd...)
				if err != nil {
					t.Fatalf("%q: %v\nsent %q\n%s", c.cmd, err, api.sent(), out)
				}
				want := c.want
				if strings.HasPrefix(want, "doc of ") && strings.Contains(strings.Join(c.cmd, " "), "--json") {
					b, _ := json.Marshal(want)
					want = strings.Trim(string(b), `"`)
				}
				if !strings.Contains(out, want) {
					t.Errorf("%q: no %q in:\n%s", c.cmd, want, out)
				}
				// A fallback (cancel -> terminate) or a skipped section
				// must not hide a request the API could not route.
				api.mu.Lock()
				if len(api.missed) > 0 {
					t.Errorf("%q: not routed: %q", c.cmd, api.missed)
				}
				api.mu.Unlock()
				for _, p := range api.sent() {
					for _, s := range strings.Split(strings.SplitN(p, "?", 2)[0], "/") {
						if s == "." || s == ".." {
							t.Errorf("sent a dot segment: %s", p)
						}
					}
				}
			})
		}
	}
}

// The history run id is a query value: it is escaped, not sent raw.
func TestWorkflowHistoryRunIDEscaped(t *testing.T) {
	api := &segmentAPI{}
	api.start(t)
	if _, err := runCmd(t, "workflows", "history", "investigate-single-a b", "--run-id", "r 1&x=y", "--json"); err != nil {
		t.Fatal(err)
	}
	got := api.sent()
	if len(got) != 1 || got[0] != "GET /workflows/investigate-single-a%20b/history?runId=r+1%26x%3Dy" {
		t.Errorf("sent %q", got)
	}
}

// An empty name is refused before any request (it would hit another route:
// "/wiki/" is the list), with a non-zero exit, also under --json.
func TestEmptyRepoNameRefused(t *testing.T) {
	for _, args := range [][]string{
		{"results", "read", ""},
		{"results", "read", "", "--json"},
		{"results", "sections", "", "--json"},
		{"results", "read", "plain", "", "--json"},
		{"results", "meta", "", "--json"},
		{"repos", "show", "", "--json"},
		{"repos", "remove", "", "-y", "--json"},
		{"workflows", "status", "", "--json"},
		{"workflows", "cancel", "", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			api := &segmentAPI{}
			api.start(t)
			out, err := runCmd(t, args...)
			if err == nil || !strings.Contains(err.Error(), "empty name") {
				t.Fatalf("err %v\n%s", err, out)
			}
			if strings.Contains(out, "{") {
				t.Errorf("printed data on a refusal:\n%s", out)
			}
			for _, p := range api.sent() {
				if strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
					t.Errorf("sent %q", p)
				}
			}
		})
	}
}

// results export -d and --all write one file per repo inside the dir, even
// for names with a "/" or "..".
func TestExportFileStaysInDir(t *testing.T) {
	api := &segmentAPI{}
	api.start(t)
	root := t.TempDir()
	dir := filepath.Join(root, "out")
	if _, err := runCmd(t, "results", "export", "--all", "-d", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, "results", "export", "../escape", "-d", dir); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 1 || ents[0].Name() != "out" {
		t.Errorf("wrote outside the dir: %v", ents)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != len(pathNames) {
		t.Errorf("%d files for %d repos: %v", len(files), len(pathNames), files)
	}
	for _, want := range []string{"jonschlinkert~is-odd.arch.md", "..~escape.arch.md", "a~b.arch.md", "é~日本.arch.md"} {
		b, err := os.ReadFile(filepath.Join(dir, want))
		if err != nil || !strings.Contains(string(b), "doc of ") {
			t.Errorf("%s: %v %q", want, err, b)
		}
	}
}
