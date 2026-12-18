package commands

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/api"
)

// oneJSONObject parses out as exactly one JSON object.
func oneJSONObject(t *testing.T, out string) map[string]any {
	t.Helper()
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&m); err != nil || dec.More() {
		t.Fatalf("stdout is not one JSON object: %q", out)
	}
	return m
}

// status fails (exit 1) when the health call fails. Under --json it still
// prints its own {"connected": false, ...} object first.
func TestStatusFailsWhenTheAPIDoesNotAnswer(t *testing.T) {
	_, cleanup := testServer(t, nil) // every path answers 404
	defer cleanup()

	if _, err := runCmd(t, "status"); err == nil {
		t.Error("status: no error though /health answered 404")
	}

	out, err := runCmd(t, "status", "--json")
	if err == nil {
		t.Error("status --json: no error though /health answered 404")
	}
	m := oneJSONObject(t, out)
	if m["connected"] != false || m["error"] == nil {
		t.Errorf("status --json printed %v, want connected false and an error", m)
	}
}

// logs fails (exit 1) when no service's logs could be read.
func TestLogsFailsWhenNothingCouldBeRead(t *testing.T) {
	_, cleanup := testServer(t, nil) // every path answers 404
	defer cleanup()

	for _, args := range [][]string{
		{"logs", "worker"},
		{"logs", "worker", "--json"},
		{"logs"},
		{"logs", "--json"},
	} {
		out, err := runCmd(t, args...)
		var he *api.HTTPError
		if !errors.As(err, &he) || he.StatusCode != 404 {
			t.Errorf("%v: error = %v, want the API's 404", args, err)
		}
		if args[len(args)-1] == "--json" && out != "" {
			t.Errorf("%v: stdout = %q, want nothing (the error object is printed later)", args, out)
		}
	}
}

// logs with no service named still succeeds when at least one was read.
func TestLogsSucceedsWhenOneServiceAnswers(t *testing.T) {
	_, cleanup := testServer(t, map[string]any{
		"/services/worker/logs": map[string]any{"service": "worker", "lines": []string{"hello"}, "total": 1},
	})
	defer cleanup()

	out, err := runCmd(t, "logs", "--json")
	if err != nil {
		t.Fatalf("logs --json: %v", err)
	}
	if m := oneJSONObject(t, out); m["service"] != "worker" {
		t.Errorf("logs --json printed %v, want the worker's logs", m)
	}
	if _, err := runCmd(t, "logs"); err != nil {
		t.Errorf("logs: %v", err)
	}
}

// Under --json, a stop the API carried out is counted in "stopped".
func TestStopJSONCountsAStopDoneByTheAPI(t *testing.T) {
	_, cleanup := testServer(t, map[string]any{
		"POST /services/worker/stop": map[string]any{"status": "stopped"},
	})
	defer cleanup()
	t.Chdir(t.TempDir()) // no local install here: only the API can stop it

	out, err := runCmd(t, "stop", "worker", "--json")
	if err != nil {
		t.Fatalf("stop worker --json: %v", err)
	}
	m := oneJSONObject(t, out)
	if m["stopped"] != float64(1) || m["total"] != float64(1) {
		t.Errorf("stop worker --json printed %v, want stopped 1 of 1", m)
	}
}
