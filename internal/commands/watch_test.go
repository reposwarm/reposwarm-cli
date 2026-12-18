package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// watchOne runs watchSingle against a fake API. answer gets the number of
// the poll (1, 2, ...) and gives the HTTP code and body to send. ended is
// false when the watch was still polling after 5 seconds.
func watchOne(t *testing.T, answer func(poll int) (int, map[string]any)) (polls int, err error, ended bool) {
	t.Helper()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code, body := answer(int(count.Add(1)))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	output.InitFormatter(false)

	done := make(chan error, 1)
	go func() { done <- watchSingle(api.New(srv.URL, "test-token"), "wf-1", 1) }()
	select {
	case err := <-done:
		return int(count.Load()), err, true
	case <-time.After(5 * time.Second):
		return int(count.Load()), nil, false
	}
}

func runWithStatus(status string) (int, map[string]any) {
	return 200, map[string]any{"data": map[string]any{"workflowId": "wf-1", "status": status}}
}

// The API names a canceled run "Canceled" (one l). The watch must end on it.
func TestWatchSingleEndsOnCanceled(t *testing.T) {
	polls, err, ended := watchOne(t, func(int) (int, map[string]any) {
		return runWithStatus("Canceled")
	})
	if !ended {
		t.Fatal("watch is still polling a Canceled run")
	}
	if err != nil || polls != 1 {
		t.Fatalf("watch of a Canceled run: %d polls, error %v", polls, err)
	}
}

// An id the API does not know (404) will never appear: stop with the error.
func TestWatchSingleStopsOnUnknownID(t *testing.T) {
	polls, err, ended := watchOne(t, func(int) (int, map[string]any) {
		return 404, map[string]any{"error": "Workflow not found"}
	})
	if !ended {
		t.Fatal("watch is still polling an id the API answered 404 for")
	}
	if err == nil || polls != 1 {
		t.Fatalf("watch of an unknown id: %d polls, error %v", polls, err)
	}
}

// Continued_as_new is the same run under a new run id, and a 500 or a 401
// can pass: the watch goes on through them and ends when the run completes.
func TestWatchSingleKeepsWatching(t *testing.T) {
	polls, err, ended := watchOne(t, func(poll int) (int, map[string]any) {
		switch poll {
		case 1:
			return runWithStatus("Continued_as_new")
		case 2:
			return 500, map[string]any{"error": "boom"}
		case 3:
			return 401, map[string]any{"error": "unauthorized"}
		}
		return runWithStatus("Completed")
	})
	if !ended || err != nil || polls != 4 {
		t.Fatalf("ended %v after %d polls, error %v; want the end at poll 4", ended, polls, err)
	}
}
