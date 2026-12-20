package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// githubAnswers makes every release request get this status and body.
func githubAnswers(t *testing.T, status int, body string) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	t.Cleanup(func() {
		http.DefaultTransport = old
		output.JSONWritten = false
	})
}

// A release that cannot be read is a failed command: exit 1 in every
// output mode, as the README says of any command.
func TestChangelogFailsWhenTheReleaseCannotBeRead(t *testing.T) {
	for _, mode := range []string{"", "--for-agent", "--json"} {
		t.Run("mode "+mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			githubAnswers(t, 404, `{"message":"Not Found"}`)

			args := []string{"changelog", "9.9.9"}
			if mode != "" {
				args = append(args, mode)
			}
			_, err := runCmd(t, args...)

			if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
				t.Errorf("err = %v, want one that names HTTP 404", err)
			}
		})
	}
}

// Under --json the failure is one object with "success": false.
func TestChangelogJSONFailureSaysSuccessFalse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	githubAnswers(t, 404, `{"message":"Not Found"}`)

	out, _ := runCmd(t, "changelog", "9.9.9", "--json")

	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out)
	}
	if got["success"] != false {
		t.Errorf(`"success" = %v, want false`, got["success"])
	}
	if got["version"] != "9.9.9" || got["error"] != "HTTP 404" {
		t.Errorf("version %v, error %v: want 9.9.9 and HTTP 404", got["version"], got["error"])
	}
	if !output.JSONWritten {
		t.Error("JSONWritten is false: printError would add a second object")
	}
}

// A release that can be read still succeeds, with no "success" key added.
func TestChangelogSucceedsWhenTheReleaseCanBeRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	githubAnswers(t, 200, `{"body":"## What's Changed\n\n• fix: a\n"}`)

	out, err := runCmd(t, "changelog", "1.2.3", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out)
	}
	if _, has := got["success"]; has || got["version"] != "1.2.3" {
		t.Errorf("got %v, want version and changes only", got)
	}
}

// Every way a release can fail to be read is a failure, not only a 404.
func TestChangelogFailsOnAnyUnreadableAnswer(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"rate limit", 403, `{"message":"rate limit"}`},
		{"server error", 500, "boom"},
		{"an answer that is not JSON", 200, "<html>"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			githubAnswers(t, tc.status, tc.body)

			out, err := runCmd(t, "changelog", "9.9.9", "--json")

			if err == nil {
				t.Error("want an error, got success")
			}
			var got map[string]any
			if jsonErr := json.Unmarshal([]byte(out), &got); jsonErr != nil || got["success"] != false {
				t.Errorf("want one JSON object with success false, got: %s", out)
			}
		})
	}
}

// What stays on stdout when it fails: the link for a person, nothing for
// an agent (its error line goes to stderr, as for any failed command).
func TestChangelogFailureStdout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	githubAnswers(t, 404, `{"message":"Not Found"}`)

	out, _ := runCmd(t, "changelog", "9.9.9")
	if !strings.Contains(out, "View online: ") || !strings.Contains(out, "/tag/v9.9.9") {
		t.Errorf("text mode: want the View online link, got: %q", out)
	}

	out, _ = runCmd(t, "changelog", "9.9.9", "--for-agent")
	if out != "" {
		t.Errorf("--for-agent: want nothing on stdout, got: %q", out)
	}
}
