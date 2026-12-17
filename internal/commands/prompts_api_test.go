package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// promptsAPI is a stub of reposwarm-api 752190f src/routes/prompts.ts and
// src/routes/config.ts: the same methods, paths, body fields and answer
// shapes (prompt fields as in src/services/dynamodb.ts mapPrompt). Any
// other method or path gets the API's 404, so a PATCH fails here as it
// does on the real API.
type promptsAPI struct {
	mu      sync.Mutex
	prompts map[string]map[string]any
	config  map[string]any
	sent    []string         // "METHOD RequestURI"
	bodies  []map[string]any // request bodies, in order (nil for none)
}

func newPromptsAPI(t *testing.T) *promptsAPI {
	t.Helper()
	s := &promptsAPI{
		prompts: map[string]map[string]any{
			"p1": {"name": "p1", "displayName": "p1", "description": "d", "content": "v1 text", "order": 2, "enabled": true,
				"type": "base", "version": 1, "createdAt": "c", "updatedAt": "u",
				"context": []any{map[string]any{"type": "step", "val": "hl_overview"}}},
			"p3": {"name": "p3", "content": "c", "type": "base&x", "version": 1, "enabled": true},
		},
		config: map[string]any{"defaultModel": "m", "chunkSize": 10, "sleepDuration": 2000, "parallelLimit": 3, "tokenLimit": 200000, "scheduleExpression": "rate(6 hours)"},
	}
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
	return s
}

func (s *promptsAPI) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		_ = json.Unmarshal(b, &body)
	}
	s.sent = append(s.sent, r.Method+" "+r.RequestURI)
	s.bodies = append(s.bodies, body)
	send := func(code int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	data := func(v any) { send(200, map[string]any{"data": v}) }
	fail := func(code int, msg string) { send(code, map[string]any{"error": msg}) }
	merge := func(p map[string]any, kv map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range p {
			out[k] = v
		}
		for k, v := range kv {
			out[k] = v
		}
		return out
	}
	seg := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	n := len(seg)
	if seg[0] == "config" && n == 1 {
		switch r.Method {
		case http.MethodGet:
			data(s.config)
		case http.MethodPut: // config.ts:19
			s.config = merge(s.config, body)
			data(s.config)
		default:
			fail(404, "Not found")
		}
		return
	}
	if seg[0] == "ask" && n == 1 && r.Method == http.MethodPost && body["question"] == "boom" {
		fail(500, "Internal server error")
		return
	}
	if seg[0] == "ask" && n == 1 && r.Method == http.MethodPost { // ask.ts:210 shape: 200, data.success false
		data(map[string]any{"success": false, "error": "No model configured"})
		return
	}
	if seg[0] != "prompts" {
		fail(404, "Not found")
		return
	}
	// route is the Express pattern matched: "GET ", "PUT /:", "PUT /:/order", "GET /types".
	route := r.Method + " "
	switch {
	case n == 2 && strings.EqualFold(seg[1], "types") && r.Method == http.MethodGet: // Express ignores case
		route += "/types"
	case n == 3 && strings.EqualFold(seg[1], "types") && r.Method == http.MethodGet: // prompts.ts:12 comes before /:name/versions
		route += "/types/:"
	case n == 2:
		route += "/:"
	case n == 3:
		route += "/:/" + seg[2]
	}
	var p map[string]any
	if n >= 2 {
		p = s.prompts[seg[1]]
	}
	switch {
	case route == "GET " && n == 1: // prompts.ts:37
		var out []any
		for _, v := range s.prompts {
			if t := r.URL.Query().Get("type"); t == "" || v["type"] == t {
				out = append(out, v)
			}
		}
		data(out)
	case route == "GET /types/:":
		fail(404, "Type not found")
	case route == "GET /types": // prompts.ts:7
		data([]any{map[string]any{"type": "detection", "description": "found by files", "additionalPrompts": []any{}, "detectionPatterns": map[string]any{}}})
	case route == "POST " && n == 1: // prompts.ts:48
		name, _ := body["name"].(string)
		content, _ := body["content"].(string)
		if name == "" || content == "" {
			fail(400, "name and content are required")
			return
		}
		order, ok := body["order"]
		if !ok {
			order = 999 // order ?? 999
		}
		p := map[string]any{"name": name, "content": content, "description": body["description"], "order": order, "type": body["type"], "version": 1, "enabled": true}
		s.prompts[name] = p
		send(201, map[string]any{"data": p})
	case route == "GET /:" && seg[1] == "boom": // a store failure
		fail(500, "Internal server error")
	case route == "GET /:": // prompts.ts:59
		if p == nil {
			fail(404, "Prompt not found")
			return
		}
		data(p)
	case route == "PUT /:": // prompts.ts:65
		if p == nil {
			fail(404, "Prompt not found")
			return
		}
		up := map[string]any{}
		for _, k := range []string{"content", "description", "type", "order", "enabled", "context"} {
			if v, ok := body[k]; ok {
				up[k] = v
			}
		}
		if len(up) == 0 {
			fail(400, "No update fields provided")
			return
		}
		v := p["version"].(int)
		if _, ok := up["content"]; ok {
			v++
		}
		up["version"] = v
		s.prompts[seg[1]] = merge(p, up)
		data(s.prompts[seg[1]])
	case route == "GET /:/versions": // prompts.ts:117, dynamodb.ts listPromptVersions
		data([]any{map[string]any{"name": seg[1], "version": 1, "content": "v1 text", "createdBy": "cli-user", "createdAt": "t1"}})
	case route == "PUT /:/order": // prompts.ts:92
		if p == nil {
			fail(404, "Prompt not found")
			return
		}
		pos, ok := body["position"].(float64)
		if !ok || pos < 1 {
			fail(400, "Valid position required")
			return
		}
		s.prompts[seg[1]] = merge(p, map[string]any{"order": pos})
		data(s.prompts[seg[1]])
	case route == "PUT /:/toggle": // prompts.ts:101
		if p == nil {
			fail(404, "Prompt not found")
			return
		}
		en, _ := body["enabled"].(bool) // !!enabled
		s.prompts[seg[1]] = merge(p, map[string]any{"enabled": en})
		data(s.prompts[seg[1]])
	case route == "PUT /:/context": // prompts.ts:109
		if p == nil {
			fail(404, "Prompt not found")
			return
		}
		s.prompts[seg[1]] = merge(p, map[string]any{"context": body["context"]})
		data(s.prompts[seg[1]])
	case route == "POST /:/rollback" || route == "PUT /:/rollback": // prompts.ts:130-143
		if p == nil {
			fail(404, "Prompt not found")
			return
		}
		if tv, _ := body["toVersion"].(float64); tv != 1 {
			fail(404, "Target version not found")
			return
		}
		s.prompts[seg[1]] = merge(p, map[string]any{"content": "v1 text", "version": p["version"].(int) + 1})
		data(s.prompts[seg[1]])
	default:
		fail(404, "Not found")
	}
}

func (s *promptsAPI) last() (string, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sent) == 0 {
		return "", nil
	}
	return s.sent[len(s.sent)-1], s.bodies[len(s.bodies)-1]
}

func jsonOut(t *testing.T, out string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return m
}

func wantBody(t *testing.T, got map[string]any, want string) {
	t.Helper()
	g, _ := json.Marshal(got)
	if string(g) != want {
		t.Errorf("body = %s, want %s", g, want)
	}
}

// Each command sends the method, path and body the API accepts and shows
// the API's answer.
func TestPromptsCommandsMatchAPI(t *testing.T) {
	t.Run("update", func(t *testing.T) {
		s := newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "update", "p1", "--template", "v2 text", "--description", "nd", "--json")
		if err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		line, body := s.last()
		if line != "PUT /prompts/p1" {
			t.Errorf("sent %q", line)
		}
		wantBody(t, body, `{"content":"v2 text","description":"nd"}`)
		m := jsonOut(t, out)
		if m["content"] != "v2 text" || m["version"] != float64(2) {
			t.Errorf("answer not shown: %v", m)
		}
		out, err = runCmd(t, "prompts", "update", "p1", "--description", "x")
		if err != nil || !strings.Contains(out, "now v2") {
			t.Errorf("human: err %v, %q", err, out)
		}
	})
	t.Run("toggle", func(t *testing.T) {
		s := newPromptsAPI(t)
		for _, want := range []bool{false, true} {
			out, err := runCmd(t, "prompts", "toggle", "p1", "--json")
			if err != nil {
				t.Fatalf("err %v\n%s", err, out)
			}
			line, body := s.last()
			if line != "PUT /prompts/p1/toggle" {
				t.Errorf("sent %q", line)
			}
			b, _ := json.Marshal(map[string]bool{"enabled": want})
			wantBody(t, body, string(b))
			if m := jsonOut(t, out); m["enabled"] != want {
				t.Errorf("enabled = %v, want %v", m["enabled"], want)
			}
		}
		out, err := runCmd(t, "prompts", "toggle", "p1")
		if err != nil || !strings.Contains(out, "disabled") {
			t.Errorf("human: err %v, %q", err, out)
		}
	})
	t.Run("order", func(t *testing.T) {
		s := newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "order", "p1", "3", "--json")
		if err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		line, body := s.last()
		if line != "PUT /prompts/p1/order" {
			t.Errorf("sent %q", line)
		}
		wantBody(t, body, `{"position":3}`)
		if m := jsonOut(t, out); m["order"] != float64(3) {
			t.Errorf("order = %v", m["order"])
		}
		if _, err := runCmd(t, "prompts", "order", "p1", "0"); err == nil || !strings.Contains(err.Error(), "Valid position required") {
			t.Errorf("order 0: %v", err)
		}
	})
	t.Run("context", func(t *testing.T) {
		s := newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "context", "p1", "Focus on X", "--json")
		if err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		line, body := s.last()
		if line != "PUT /prompts/p1/context" {
			t.Errorf("sent %q", line)
		}
		wantBody(t, body, `{"context":"Focus on X"}`)
		if m := jsonOut(t, out); m["context"] != "Focus on X" {
			t.Errorf("context = %v", m["context"])
		}
		out, err = runCmd(t, "prompts", "show", "p1")
		if err != nil || !strings.Contains(out, "Focus on X") || strings.Contains(out, `"Focus on X"`) {
			t.Errorf("show: err %v, %q", err, out)
		}
	})
	t.Run("create", func(t *testing.T) {
		s := newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "create", "p2", "--template", "body", "--json")
		if err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		line, body := s.last()
		if line != "POST /prompts" || body["content"] != "body" {
			t.Errorf("sent %q %v", line, body)
		}
	})
	t.Run("rollback", func(t *testing.T) {
		s := newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "rollback", "p1", "1", "--json")
		if err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		line, body := s.last()
		if line != "POST /prompts/p1/rollback" {
			t.Errorf("sent %q", line)
		}
		wantBody(t, body, `{"toVersion":1}`)
	})
	t.Run("show and list read content and a list context", func(t *testing.T) {
		newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "show", "p1", "--raw")
		if err != nil || !strings.HasPrefix(out, "v1 text\n  If") {
			t.Errorf("show --raw: err %v, %q", err, out)
		}
		out, err = runCmd(t, "prompts", "show", "p1")
		if err != nil || !strings.Contains(out, `"val":"hl_overview"`) {
			t.Errorf("show: err %v, %q", err, out)
		}
		if out, err := runCmd(t, "prompts", "list", "--json"); err != nil || !strings.Contains(out, `"p1"`) {
			t.Errorf("list: err %v, %q", err, out)
		}
	})
	t.Run("versions", func(t *testing.T) {
		newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "versions", "p1")
		if err != nil || !strings.Contains(out, "cli-user") {
			t.Errorf("versions: err %v, %q", err, out)
		}
	})
	t.Run("list --type", func(t *testing.T) {
		s := newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "list", "--type", "base&x", "--json")
		if err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		if line, _ := s.last(); line != "GET /prompts?type=base%26x" {
			t.Errorf("sent %q", line)
		}
	})
	t.Run("types", func(t *testing.T) {
		newPromptsAPI(t)
		out, err := runCmd(t, "prompts", "types")
		if err != nil || !strings.Contains(out, "found by files") || !strings.Contains(out, "detection") {
			t.Errorf("types: err %v, %q", err, out)
		}
	})
	t.Run("config server-set", func(t *testing.T) {
		s := newPromptsAPI(t)
		if out, err := runCmd(t, "config", "server-set", "chunkSize", "20"); err != nil {
			t.Fatalf("err %v\n%s", err, out)
		}
		line, body := s.last()
		if line != "PUT /config" {
			t.Errorf("sent %q", line)
		}
		wantBody(t, body, `{"chunkSize":20}`)
		if _, err := runCmd(t, "config", "server-set", "defaultModel", "m2"); err != nil {
			t.Fatal(err)
		}
		_, body = s.last()
		wantBody(t, body, `{"defaultModel":"m2"}`)
		if _, err := runCmd(t, "config", "server-set", "chunkSize", "ten"); err == nil {
			t.Error("chunkSize ten accepted")
		}
		out, err := runCmd(t, "config", "server", "--json")
		if err != nil || !strings.Contains(out, `"chunkSize": 20`) && !strings.Contains(out, `"chunkSize":20`) {
			t.Errorf("read back: err %v, %q", err, out)
		}
	})
}
