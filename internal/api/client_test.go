package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestGetUnwrapsData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"name": "repo1"}, {"name": "repo2"}},
		})
	}))
	defer server.Close()

	client := New(server.URL, "test-token")
	var repos []map[string]string
	if err := client.Get(context.Background(), "", &repos); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(repos) != 2 {
		t.Errorf("got %d repos, want 2", len(repos))
	}
}

func TestGet401(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
	}))
	defer server.Close()

	client := New(server.URL, "bad-token")
	var result any
	err := client.Get(context.Background(), "/repos", &result)
	if err == nil {
		t.Fatal("expected error for 401")
	}
	if err.Error() == "" {
		t.Error("error message should not be empty")
	}
}

func TestGet404(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
	}))
	defer server.Close()

	client := New(server.URL, "token")
	var result any
	err := client.Get(context.Background(), "/missing", &result)
	if err == nil {
		t.Fatal("expected error for 404")
	}
}

func TestPost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("missing Content-Type header")
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]bool{"success": true},
		})
	}))
	defer server.Close()

	client := New(server.URL, "token")
	var result map[string]bool
	body := map[string]string{"name": "test"}
	if err := client.Post(context.Background(), "/repos", body, &result); err != nil {
		t.Fatalf("Post: %v", err)
	}
	if !result["success"] {
		t.Error("expected success=true")
	}
}

func TestHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"status":  "healthy",
				"version": "1.0.0",
				"temporal": map[string]any{"connected": true},
				"dynamodb": map[string]any{"connected": true},
			},
		})
	}))
	defer server.Close()

	client := New(server.URL, "token")
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Status != "healthy" {
		t.Errorf("status = %s, want healthy", health.Status)
	}
	if health.Version != "1.0.0" {
		t.Errorf("version = %s, want 1.0.0", health.Version)
	}
}

func TestConnectionError(t *testing.T) {
	client := New("http://localhost:1", "token")
	err := client.Get(context.Background(), "/health", nil)
	if err == nil {
		t.Fatal("expected connection error")
	}
}

// A URL that does not parse (a raw % in the password) must not be quoted in
// the error: the parse error carries the whole URL.
func TestRequestErrorHidesURLPassword(t *testing.T) {
	c := New("http://u:odd%zzSECRET@127.0.0.1:1/v1", "test-token")
	var out any
	err := c.Get(context.Background(), "/health", &out)
	if err == nil {
		t.Fatal("bad URL gave no error")
	}
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "odd") {
		t.Errorf("error leaks the password: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid API URL") {
		t.Errorf("error does not name the cause: %v", err)
	}
}

// API error text reaches the terminal without control codes; the raw reply
// stays in HTTPError.Body for callers that read fields from it.
func TestErrorTextHasNoControlCodes(t *testing.T) {
	hostile := "boom \x1b[2Jcleared\x07\r\u009b"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		json.NewEncoder(w).Encode(map[string]string{"error": hostile, "workflowId": "wf-1"})
	}))
	defer server.Close()

	err := New(server.URL, "t").Get(context.Background(), "/x", nil)
	if err == nil || err.Error() != "API error (409): boom cleared" {
		t.Fatalf("err = %q, want the text without control codes", err)
	}
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != 409 || !strings.Contains(string(he.Body), "wf-1") {
		t.Errorf("HTTPError = %+v", he)
	}
}

// The API's own reason for a 4xx is shown; a URL password in that reason or
// in the path is not.
func TestHTTPErrorShowsAPIReason(t *testing.T) {
	tests := []struct {
		name, path, body string
		code             int
		want             []string
		notWant          []string
	}{
		{"404 reason and path", "/prompts/p1/rollback", `{"error":"Target version not found"}`, 404,
			[]string{"not found (404): Target version not found (/prompts/p1/rollback)"}, nil},
		{"404 bare repeat of the status", "/x", `{"error":"Not found"}`, 404,
			[]string{"not found (404): /x"}, []string{"Not found"}},
		{"404 no body", "/x", ``, 404, []string{"not found (404): /x"}, nil},
		{"401 reason", "/repos", `{"error":"Invalid or expired token"}`, 401,
			[]string{"authentication failed (401): Invalid or expired token: run 'reposwarm config init'"}, nil},
		{"401 no body", "/repos", ``, 401, []string{"authentication failed (401): run 'reposwarm config init'"}, nil},
		{"409 reason", "/prompts", `{"error":"Prompt already exists"}`, 409, []string{"API error (409): Prompt already exists"}, nil},
		{"404 reason with a URL password", "/repos/x", `{"error":"no repo https://u:pw-SECRET@github.com/x"}`, 404,
			[]string{"https://u:xxxxx@github.com/x"}, []string{"pw-SECRET"}},
		{"400 reason with a URL password", "/repos", `{"error":"bad url git://u:pw-SECRET@h/x"}`, 400,
			[]string{"API error (400): bad url git://u:xxxxx@h/x"}, []string{"pw-SECRET"}},
		{"400 raw body with a URL password", "/repos", `oops https://u:pw-SECRET@h/`, 400,
			[]string{"https://u:xxxxx@h/"}, []string{"pw-SECRET"}},
		{"404 path holds a URL password", "/repos/" + PathSegment("https://u:pw-SECRET@github.com/x/y"), `{"error":"Repository not found"}`, 404,
			[]string{"Repository not found (/repos/https://u:xxxxx@github.com/x/y)"}, []string{"pw-SECRET"}},
		{"404 path holds a password with a quote", "/repos/" + PathSegment("https://u:it's@h/x"), `{"error":"Repository not found"}`, 404,
			nil, []string{"it's", "it%27s"}},
		{"control codes in the reason", "/x", "{\"error\":\"bad\\u001b[31m red\\r\"}", 400,
			[]string{"API error (400): bad red"}, []string{"\x1b", "\r"}},
		{"token as URL user name", "/repos", `{"error":"clone https://ghp_SECRET5USERTOKEN@github.com/x failed"}`, 400,
			[]string{"clone https://xxxxx@github.com/x failed"}, []string{"ghp_SECRET5USERTOKEN"}},
		{"token as user name in the path", "/repos/" + PathSegment("https://ghp_SECRET5@github.com/x/y"), `{"error":"Repository not found"}`, 404,
			[]string{"(/repos/https://xxxxx@github.com/x/y)"}, []string{"ghp_SECRET5"}},
		{"direction overrides dropped", "/x", "{\"error\":\"a\u202eb\u2066c\u2069d\"}", 400,
			[]string{"API error (400): abcd"}, nil},
		{"404 plain path stays encoded", "/prompts/" + PathSegment("a/b"), `{"error":"Prompt not found"}`, 404,
			[]string{"(/prompts/a%2Fb)"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.code)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			err := New(server.URL, "tok").Get(context.Background(), tt.path, nil)
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(err.Error(), w) {
					t.Errorf("error %q holds %q", err, w)
				}
			}
		})
	}
}

// A long API reason is cut, with a marker, on every code; a cut never
// splits a UTF-8 character.
func TestHTTPErrorCutsLongReason(t *testing.T) {
	for _, code := range []int{400, 401, 404, 500} {
		for _, fill := range []string{"B", "é", "€"} {
			reason := "x" + strings.Repeat(fill, 1000000/len(fill)) // "x" puts the cut inside a character
			body, _ := json.Marshal(map[string]string{"error": reason})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write(body)
			}))
			err := New(server.URL, "tok").Get(context.Background(), "/prompts/p1", nil)
			server.Close()
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if len(msg) > 500 || !strings.Contains(msg, fmt.Sprintf("...(cut: %d bytes in all)", len(reason))) || !utf8.ValidString(msg) {
				t.Errorf("%d %q: %d bytes: %.120q", code, fill, len(msg), msg)
			}
		}
	}
}
