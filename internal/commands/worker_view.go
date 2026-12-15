package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode"

	"github.com/reposwarm/reposwarm-cli/internal/api"
)

// workerView is what the API can see of worker-1.
//
// The API judges a worker from a worker .env file and a process on its own
// host. When the worker runs elsewhere (ECS, EKS: env from the task, Bedrock
// through the task role) the API has neither, so its "stopped" status and its
// env errors describe a missing local file, not the worker. Remote marks that
// case, so callers use what the API does know (/health) and do not demand
// local-only settings.
type workerView struct {
	Remote  bool            // the API sees no worker .env and no worker process
	EnvRead bool            // GET /workers/worker-1/env answered
	Set     map[string]bool // keys the API reports as set; names only, never values
}

// loadWorkerView asks the API what it sees of the worker. It never asks for
// revealed values: presence is all a check needs.
func loadWorkerView(client *api.Client, workers []api.WorkerInfo) workerView {
	v := workerView{Set: map[string]bool{}}
	var resp struct {
		Entries []struct {
			Key    string `json:"key"`
			Set    bool   `json:"set"`
			Source string `json:"source"`
		} `json:"entries"`
	}
	if err := client.Get(ctx(), "/workers/worker-1/env", &resp); err != nil {
		return v
	}
	v.EnvRead = true
	named, local := false, false
	for _, e := range resp.Entries {
		if e.Set {
			v.Set[e.Key] = true
		}
		if e.Source != "" {
			named = true
		}
		if e.Source == ".env" {
			local = true
		}
	}
	for _, w := range workers {
		if w.PID > 0 {
			local = true
		}
	}
	// No remote verdict on missing evidence: an API that names no source, or
	// a worker list that failed or came back empty, keeps the strict checks.
	// shortcut: a local install with no worker .env and a stopped worker looks
	// remote too; upgrade when the API reports Temporal pollers per worker.
	v.Remote = named && !local && len(workers) > 0
	return v
}

// remoteWorkerCheck judges a remote worker from /health, the only worker
// signal the API has for it.
func remoteWorkerCheck(health *api.HealthResponse) preflightCheck {
	if health.Worker.Connected && health.Worker.Count > 0 {
		return preflightCheck{"Workers", "ok", fmt.Sprintf(
			"API reports %d connected on %s (worker runs off the API host; its process and settings are not visible)",
			health.Worker.Count, health.Temporal.TaskQueue)}
	}
	return preflightCheck{"Workers", "fail", fmt.Sprintf(
		"API reports no worker connected on %s — investigations will queue but not run", health.Temporal.TaskQueue)}
}

// remoteMark is in every message about a remote worker's settings. Doctor
// recommends no local-only fix for such a check: writing a worker .env
// through the API would make the stack look local and fail again.
const remoteMark = "remote worker"

// remoteNotChecked is the message for a setting the API cannot read on a
// remote worker.
const remoteNotChecked = "not checked: " + remoteMark + " (runs off the API host), so the API cannot read its settings"

// startNotes returns what the API said about a start request beyond
// success: its warnings (model not sent, name mapped) and the fields it
// ignored. An older API sends neither; then it is empty.
func startNotes(reply any) []string {
	raw, err := json.Marshal(reply)
	if err != nil {
		return nil
	}
	var r struct {
		Warnings []string `json:"warnings"`
		Ignored  []string `json:"ignored"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	notes := append([]string{}, r.Warnings...)
	if len(r.Ignored) > 0 {
		notes = append(notes, "API ignored: "+strings.Join(r.Ignored, ", "))
	}
	return notes
}

// printNotes shows API notes on stderr, with terminal control codes removed.
// Callers skip it in plain --json mode, where the printed reply keeps them raw.
func printNotes(prefix string, notes []string) {
	for _, n := range notes {
		fmt.Fprintf(os.Stderr, "  ⚠ %s%s\n", prefix, safeText(n))
	}
}

// escSeq matches ESC-led terminal sequences: CSI (ESC [ ... final), OSC
// (ESC ] ... BEL or ESC \\), and two-byte escapes.
var escSeq = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[ -~]?`)

// safeText drops terminal control codes (ESC sequences, C0 incl. \r, DEL,
// C1) from text that came from the API before it reaches a terminal.
func safeText(s string) string {
	s = escSeq.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
