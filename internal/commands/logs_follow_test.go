package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/api"
)

// logRound is what the API answers one service in one poll.
type logRound struct {
	lines []string // the tail the API returns
	total int      // lines in the whole log file
	fail  bool     // answer 404
}

// followLogsAgainst runs followLogs for as many rounds as the longest
// script, against an API that answers each service from its script. It
// returns what was printed.
func followLogsAgainst(t *testing.T, scripts map[string][]logRound) (string, error) {
	t.Helper()
	var mu sync.Mutex
	polls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc := strings.Split(strings.TrimPrefix(r.URL.Path, "/services/"), "/")[0]
		mu.Lock()
		round := scripts[svc][polls[svc]]
		polls[svc]++
		mu.Unlock()
		if round.fail {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"service": svc, "lines": round.lines, "total": round.total,
		}})
	}))
	t.Cleanup(srv.Close)

	var services []string
	rounds := 0
	for _, svc := range []string{"api", "worker"} {
		if script, ok := scripts[svc]; ok {
			services = append(services, svc)
			rounds = max(rounds, len(script))
		}
	}

	done := 0
	var err error
	out, _, _ := captureStd(t, func() {
		err = followLogs(api.New(srv.URL, "test-token"), services, 200, func() bool {
			done++
			return done < rounds
		})
	})
	return out, err
}

func TestLogsFollowPrintsEachLineOnce(t *testing.T) {
	tests := []struct {
		name   string
		rounds []logRound
		want   string
	}{
		{
			"nothing new: nothing printed again",
			[]logRound{
				{lines: []string{"a", "b"}, total: 2},
				{lines: []string{"a", "b"}, total: 2},
				{lines: []string{"a", "b"}, total: 2},
			},
			"a\nb\n",
		},
		{
			"only the new lines",
			[]logRound{
				{lines: []string{"a", "b"}, total: 2},
				{lines: []string{"a", "b", "c"}, total: 3},
				{lines: []string{"a", "b", "c", "d", "e"}, total: 5},
			},
			"a\nb\nc\nd\ne\n",
		},
		{
			"the tail is a window of a longer file",
			[]logRound{
				{lines: []string{"y", "z"}, total: 900},
				{lines: []string{"z", "new"}, total: 901},
			},
			"y\nz\nnew\n",
		},
		{
			"more new lines than the tail holds: the whole tail",
			[]logRound{
				{lines: []string{"a", "b"}, total: 2},
				{lines: []string{"p", "q"}, total: 50},
			},
			"a\nb\np\nq\n",
		},
		{
			"a shorter file is a new file: the whole tail",
			[]logRound{
				{lines: []string{"a", "b", "c"}, total: 3},
				{lines: []string{"fresh"}, total: 1},
			},
			"a\nb\nc\nfresh\n",
		},
		{
			"an empty log that gets its first lines",
			[]logRound{
				{lines: []string{}, total: 0},
				{lines: []string{"first"}, total: 1},
			},
			"first\n",
		},
		{
			"a line caught half-written is printed again when it is whole",
			[]logRound{
				{lines: []string{"a", "half"}, total: 2},
				{lines: []string{"a", "half-done", "next"}, total: 3},
			},
			"a\nhalf\nhalf-done\nnext\n",
		},
		{
			"a new file with as many lines: the whole tail",
			[]logRound{
				{lines: []string{"a", "b", "c"}, total: 3},
				{lines: []string{"x", "y", "z"}, total: 3},
			},
			"a\nb\nc\nx\ny\nz\n",
		},
		{
			"a new file with more lines: the whole tail",
			[]logRound{
				{lines: []string{"a", "b", "c"}, total: 3},
				{lines: []string{"v", "w", "x", "y", "z"}, total: 5},
			},
			"a\nb\nc\nv\nw\nx\ny\nz\n",
		},
		{
			"an API that sends no line count: new lines by content",
			[]logRound{
				{lines: []string{"a", "b"}},
				{lines: []string{"a", "b"}},
				{lines: []string{"b", "c", "d"}},
			},
			"a\nb\nc\nd\n",
		},
		{
			"a line count smaller than the tail is not trusted",
			[]logRound{
				{lines: []string{"a", "b", "c"}, total: 1},
				{lines: []string{"a", "b", "c", "d", "e"}, total: 1},
			},
			"a\nb\nc\nd\ne\n",
		},
		{
			"the same line written again is printed again",
			[]logRound{
				{lines: []string{"tick", "tick"}, total: 2},
				{lines: []string{"tick", "tick", "tick"}, total: 3},
			},
			"tick\ntick\ntick\n",
		},
		{
			"a file cut down to its own first line",
			[]logRound{
				{lines: []string{"a", "b", "c"}, total: 3},
				{lines: []string{"a"}, total: 1},
			},
			"a\nb\nc\na\n",
		},
		{
			"a tail that grew though the count did not",
			[]logRound{
				{lines: []string{"a"}, total: 5},
				{lines: []string{"a", "b", "c"}, total: 5},
			},
			"a\na\nb\nc\n",
		},
		{
			"no line count and repeated lines: the longest overlap",
			[]logRound{
				{lines: []string{"t", "t"}},
				{lines: []string{"t", "t", "c"}},
			},
			"t\nt\nc\n",
		},
		{
			"a poll that fails in the middle is skipped",
			[]logRound{
				{lines: []string{"a"}, total: 1},
				{fail: true},
				{lines: []string{"a", "b"}, total: 2},
			},
			"a\nb\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := followLogsAgainst(t, map[string][]logRound{"worker": tc.rounds})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if out != tc.want {
				t.Errorf("printed %q, want %q", out, tc.want)
			}
		})
	}
}

// Like `logs` without -f: when no service can be read there is nothing to
// follow, and saying nothing for ever hides it.
func TestLogsFollowFailsWhenNothingCanBeReadAtTheStart(t *testing.T) {
	out, err := followLogsAgainst(t, map[string][]logRound{
		"api":    {{fail: true}, {fail: true}},
		"worker": {{fail: true}, {fail: true}},
	})
	if err == nil || !strings.Contains(err.Error(), "no logs could be read") {
		t.Errorf("err = %v, want 'no logs could be read'", err)
	}
	if out != "" {
		t.Errorf("printed %q, want nothing", out)
	}
}

// One service down is not a failure while another answers.
func TestLogsFollowGoesOnWhenOneServiceAnswers(t *testing.T) {
	out, err := followLogsAgainst(t, map[string][]logRound{
		"api":    {{fail: true}, {fail: true}},
		"worker": {{lines: []string{"a"}, total: 1}, {lines: []string{"a"}, total: 1}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Count(out, "a\n") != 1 {
		t.Errorf("printed %q, want the worker line once", out)
	}
}
