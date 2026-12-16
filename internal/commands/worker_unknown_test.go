package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

// The API's /health when it could not read Temporal (reposwarm-api main).
var unknownWorker = map[string]any{"connected": false, "count": nil, "status": "unknown"}

var stoppedWorker = map[string]any{"connected": false, "count": 0, "status": "stopped"}

// An unknown worker is not reported as "no worker connected" (that is a
// claim the API did not make) by doctor, preflight or status.
func TestWorkerUnknownIsNotNoWorker(t *testing.T) {
	for _, c := range []struct {
		name   string
		worker map[string]any
		want   string // in the message
		not    string
	}{
		{"unknown", unknownWorker, "unknown: the API could not read the workers from Temporal", "no worker connected"},
		{"stopped", stoppedWorker, "no worker connected", "unknown"},
	} {
		t.Run(c.name+" doctor", func(t *testing.T) {
			s := ecsBedrockStack()
			s.worker = c.worker
			s.serve(t)
			w := runDoctor(t)["Worker"]
			if w.Status != "warn" || !strings.Contains(w.Message, c.want) || strings.Contains(w.Message, c.not) {
				t.Errorf("doctor Worker = %+v", w)
			}
		})
		t.Run(c.name+" preflight", func(t *testing.T) {
			s := ecsBedrockStack()
			s.worker = c.worker
			s.serve(t)
			ok, checks := preflightJSON(t)
			w := checks["Workers"]
			if ok || w.Status != "fail" || !strings.Contains(w.Message, c.want) || strings.Contains(w.Message, c.not) {
				t.Errorf("preflight ok %v, Workers = %+v", ok, w)
			}
		})
	}
	t.Run("unknown status", func(t *testing.T) {
		s := ecsBedrockStack()
		s.worker = unknownWorker
		s.serve(t)
		out, err := runCmd(t, "status")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "unknown: the API could not read the workers") || strings.Count(out, "DISCONNECTED") != 0 {
			t.Errorf("status:\n%s", out)
		}
		out, err = runCmd(t, "status", "--json")
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(out), &got); err != nil || got["workerStatus"] != "unknown" || got["worker"] != false {
			t.Errorf("status --json: %v %s", err, out)
		}
	})
	t.Run("stopped status", func(t *testing.T) {
		s := ecsBedrockStack()
		s.worker = stoppedWorker
		s.serve(t)
		out, _ := runCmd(t, "status")
		if !strings.Contains(out, "DISCONNECTED") || strings.Contains(out, "unknown") {
			t.Errorf("status:\n%s", out)
		}
	})
}

// Prune help says what N on the confirm prompt exits with.
func TestPruneHelpSaysCancelExitCode(t *testing.T) {
	long := newWorkflowsPruneCmd().Long
	if !strings.Contains(long, "Answering N") || !strings.Contains(long, "exits 0, even on a partial list") {
		t.Errorf("help:\n%s", long)
	}
}
