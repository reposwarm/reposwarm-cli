package commands

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// fakeStack answers like reposwarm-api main for one kind of stack.
type fakeStack struct {
	workers   []map[string]any // GET /workers
	env       []map[string]any // GET /workers/worker-1/env entries
	inference map[string]any   // POST /workers/worker-1/inference-check
	start     map[string]any   // POST /investigate/single

	workersFail  bool           // GET /workers answers 500
	temporalDown bool           // /health says Temporal is not connected
	worker       map[string]any // /health worker (nil: connected, count 1)

	mu      sync.Mutex
	reveals int // env requests that asked for revealed values
	starts  int // investigate requests
}

// ecsBedrockStack is the API on ECS with the worker in its own task: no
// worker .env and no worker process on the API host, Bedrock via the task
// role. The values mirror the 2026-12-15 AWS run.
func ecsBedrockStack() *fakeStack {
	return &fakeStack{
		workers: []map[string]any{{"name": "worker-1", "status": "stopped", "taskQueue": "investigate-task-queue",
			"envStatus": "2 errors", "envErrors": []string{"ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"}, "host": "ip-10-0-1-5"}},
		env: []map[string]any{
			{"key": "ANTHROPIC_API_KEY", "value": "(not set)", "source": "—", "set": false},
			{"key": "ANTHROPIC_MODEL", "value": "(not set)", "source": "—", "set": false},
			{"key": "AWS_REGION", "value": "***", "source": "environment", "set": true},
		},
		inference: map[string]any{"success": false, "provider": "anthropic", "authMethod": "unknown",
			"error": "No model configured", "hint": "Run: reposwarm config provider setup"},
	}
}

// localStack is a source install: the API reads the worker .env on its host.
func localStack(worker map[string]any, env ...map[string]any) *fakeStack {
	return &fakeStack{
		workers:   []map[string]any{worker},
		env:       env,
		inference: map[string]any{"success": true, "latencyMs": 50},
	}
}

func dotEnv(key string, set bool) map[string]any {
	if !set {
		return map[string]any{"key": key, "value": "(not set)", "source": "—", "set": false}
	}
	return map[string]any{"key": key, "value": "FAKE...val1", "source": ".env", "set": true}
}

func (s *fakeStack) healthWorker() map[string]any {
	if s.worker != nil {
		return s.worker
	}
	return map[string]any{"connected": true, "count": 1}
}

// serve starts the fake API and points an isolated HOME's CLI config at it.
func (s *fakeStack) serve(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
		switch r.Method + " " + r.URL.Path {
		case "GET /health":
			reply(map[string]any{"status": "healthy", "version": "1.0.0",
				"temporal": map[string]any{"connected": !s.temporalDown, "namespace": "default", "taskQueue": "investigate-task-queue"},
				"dynamodb": map[string]any{"connected": true},
				"worker":   s.healthWorker()})
		case "GET /workers":
			if s.workersFail {
				w.WriteHeader(500)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "boom"})
				return
			}
			reply(map[string]any{"workers": s.workers, "total": len(s.workers)})
		case "GET /workers/worker-1/env":
			if r.URL.Query().Get("reveal") != "" {
				s.reveals++
			}
			reply(map[string]any{"envFile": "/opt/reposwarm/worker/.env", "entries": s.env})
		case "POST /workers/worker-1/inference-check":
			reply(s.inference)
		case "POST /investigate/single":
			s.starts++
			start := s.start
			if start == nil {
				start = map[string]any{"workflowId": "investigate-single-my-repo-1", "status": "started"}
			}
			reply(start)
		case "GET /workflows":
			reply(map[string]any{"executions": []any{}})
		case "GET /repos":
			reply([]map[string]any{{"name": "my-repo", "enabled": true}})
		case "GET /workflows/investigate-single-my-repo-1":
			reply(map[string]any{"workflowId": "investigate-single-my-repo-1", "status": "Completed",
				"startTime": "2026-12-15T22:00:00Z"})
		case "POST /workflows/investigate-single-my-repo-1/terminate":
			reply(map[string]any{"ok": true})
		default:
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{"apiUrl": srv.URL, "apiToken": "test-token"})
}

// runCmdStderr runs a command and returns its stdout and stderr.
func runCmdStderr(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	oldErr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	var errBuf bytes.Buffer
	done := make(chan struct{})
	go func() { _, _ = errBuf.ReadFrom(r); close(done) }()
	out, err := runCmd(t, args...)
	w.Close()
	<-done
	os.Stderr = oldErr
	return out, errBuf.String(), err
}

type checkJSON struct {
	Name, Status, Message string
}

func preflightJSON(t *testing.T) (bool, map[string]checkJSON) {
	t.Helper()
	out, err := runCmd(t, "preflight", "--json")
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	var r struct {
		Ready  bool        `json:"ready"`
		Checks []checkJSON `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("preflight output %q: %v", out, err)
	}
	byName := map[string]checkJSON{}
	for _, c := range r.Checks {
		byName[c.Name] = c
	}
	return r.Ready, byName
}

func TestPreflightOnStacks(t *testing.T) {
	tests := []struct {
		name      string
		stack     *fakeStack
		ready     bool
		failCheck string // a check that must fail
	}{
		{"ECS Bedrock stack, worker connected", ecsBedrockStack(), true, ""},
		{"local, worker stopped", localStack(
			map[string]any{"name": "worker-1", "status": "stopped", "envStatus": "OK"},
			dotEnv("ANTHROPIC_API_KEY", true), dotEnv("ANTHROPIC_MODEL", true)), false, "Workers"},
		{"local, no credentials", localStack(
			map[string]any{"name": "worker-1", "status": "failed", "pid": 4242,
				"envStatus": "1 errors", "envErrors": []string{"ANTHROPIC_API_KEY"}},
			dotEnv("ANTHROPIC_API_KEY", false), dotEnv("ANTHROPIC_MODEL", true)), false, "Workers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.stack.serve(t)
			ready, checks := preflightJSON(t)
			if ready != tt.ready {
				t.Errorf("ready = %v, want %v; checks %+v", ready, tt.ready, checks)
			}
			if tt.failCheck != "" && checks[tt.failCheck].Status != "fail" {
				t.Errorf("%s = %+v, want fail", tt.failCheck, checks[tt.failCheck])
			}
			if tt.stack.reveals != 0 {
				t.Errorf("pre-flight asked for revealed worker values %d times", tt.stack.reveals)
			}
		})
	}
}

func TestPreflightRemoteSaysWhatItChecked(t *testing.T) {
	ecsBedrockStack().serve(t)
	_, checks := preflightJSON(t)
	if w := checks["Workers"]; w.Status != "ok" || !strings.Contains(w.Message, "API reports 1 connected") {
		t.Errorf("Workers = %+v", w)
	}
	if e := checks["Worker env"]; e.Status != "warn" || !strings.Contains(e.Message, "not checked") {
		t.Errorf("Worker env = %+v, want warn 'not checked'", e)
	}
}

// An API too old to name each value's source cannot show the worker is
// remote; its own status stays the verdict.
func TestPreflightOldAPIWithoutSource(t *testing.T) {
	s := ecsBedrockStack()
	for _, e := range s.env {
		delete(e, "source")
	}
	s.serve(t)
	if ready, checks := preflightJSON(t); ready || checks["Workers"].Status != "fail" {
		t.Errorf("ready = %v, Workers = %+v; want not ready", ready, checks["Workers"])
	}
}

func TestInvestigateRunsWithoutForceOnECS(t *testing.T) {
	s := ecsBedrockStack()
	s.serve(t)
	if _, err := runCmd(t, "investigate", "my-repo"); err != nil {
		t.Fatalf("investigate without --force: %v", err)
	}
	if s.starts != 1 || s.reveals != 0 {
		t.Errorf("starts = %d, reveals = %d; want 1, 0", s.starts, s.reveals)
	}
}

func TestInvestigateRefusesStoppedLocalWorker(t *testing.T) {
	s := localStack(map[string]any{"name": "worker-1", "status": "stopped", "envStatus": "OK"},
		dotEnv("ANTHROPIC_API_KEY", true), dotEnv("ANTHROPIC_MODEL", true))
	s.serve(t)
	if _, err := runCmd(t, "investigate", "my-repo"); err == nil || s.starts != 0 || s.reveals != 0 {
		t.Errorf("err = %v, starts = %d, reveals = %d; want pre-flight failure, no start, no reveal",
			err, s.starts, s.reveals)
	}
}

type doctorJSON struct {
	Checks []checkJSON `json:"checks"`
}

func runDoctor(t *testing.T) map[string]checkJSON {
	t.Helper()
	out, err := runCmd(t, "doctor", "--json")
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	var d doctorJSON
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("doctor output %q: %v", out, err)
	}
	byName := map[string]checkJSON{}
	for _, c := range d.Checks {
		byName[c.Name] = c
	}
	return byName
}

func TestDoctorOnECSBedrockStack(t *testing.T) {
	s := ecsBedrockStack()
	s.serve(t)
	checks := runDoctor(t)
	for name, c := range checks {
		// DNS and GitHub depend on this machine's network, not the stack.
		if c.Status == "fail" && name != "DNS" {
			t.Errorf("doctor failed %q on a healthy remote stack: %s", name, c.Message)
		}
	}
	if _, ok := checks["Anthropic API key"]; ok {
		t.Error("doctor demanded a local Anthropic API key for a remote worker")
	}
	if c := checks["Inference check"]; c.Status != "warn" || !strings.Contains(c.Message, "API's own check") {
		t.Errorf("Inference check = %+v", c)
	}
	if s.reveals != 0 {
		t.Errorf("doctor asked for revealed values of a remote worker %d times", s.reveals)
	}
}

func TestDoctorLocalMissingCredentials(t *testing.T) {
	localStack(map[string]any{"name": "worker-1", "status": "failed", "pid": 4242,
		"envStatus": "1 errors", "envErrors": []string{"ANTHROPIC_API_KEY"}},
		dotEnv("ANTHROPIC_API_KEY", false), dotEnv("ANTHROPIC_MODEL", true)).serve(t)
	checks := runDoctor(t)
	if c := checks["Anthropic API key"]; c.Status != "fail" {
		t.Errorf("Anthropic API key = %+v, want fail", c)
	}
}

func TestGitHubAPICheck(t *testing.T) {
	for code, want := range map[int]string{200: "ok", 301: "ok", 403: "warn", 429: "warn", 500: "warn"} {
		if got := githubAPICheck(code).Status; got != want {
			t.Errorf("HTTP %d: %s, want %s", code, got, want)
		}
	}
}

const notSent = "model 'claude-3-opus-20240229' not sent (not a current model in the table); the run uses the worker's own model"

func warnedStack() *fakeStack {
	s := ecsBedrockStack()
	s.start = map[string]any{"workflowId": "investigate-single-my-repo-1", "status": "started",
		"warnings": []string{notSent}, "ignored": []string{"chunk_size"}}
	return s
}

func TestInvestigateShowsAPIWarnings(t *testing.T) {
	cases := [][]string{
		{"investigate", "my-repo", "--model", "claude-3-opus-20240229"},
		{"investigate", "--all", "--force", "--model", "claude-3-opus-20240229"},
		{"workflows", "retry", "investigate-single-my-repo-1", "-y"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			warnedStack().serve(t)
			_, stderr, err := runCmdStderr(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stderr, notSent) || !strings.Contains(stderr, "API ignored: chunk_size") {
				t.Errorf("stderr lacks the API's warnings: %q", stderr)
			}

			out, err := runCmd(t, append(args, "--json")...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "not sent (not a current model") {
				t.Errorf("--json output lacks the warnings: %s", out)
			}
		})
	}
}

// An API that sends no warnings field still starts cleanly and prints none.
func TestInvestigateOldAPIWithoutWarnings(t *testing.T) {
	ecsBedrockStack().serve(t)
	_, stderr, err := runCmdStderr(t, "investigate", "my-repo", "--force")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr, "⚠") {
		t.Errorf("warning printed with none from the API: %q", stderr)
	}
}

// A failed worker list is missing evidence, not proof the worker is remote.
func TestPreflightWorkersCallFails(t *testing.T) {
	s := ecsBedrockStack()
	s.workersFail = true
	s.serve(t)
	if ready, checks := preflightJSON(t); ready || checks["Workers"].Status != "fail" {
		t.Errorf("ready = %v, Workers = %+v; want not ready", ready, checks["Workers"])
	}
}

// Doctor on a healthy remote stack recommends no local-only fix: provider
// setup would write a worker .env through the API and flip the stack local.
func TestDoctorRemoteRecommendsNoLocalSetup(t *testing.T) {
	ecsBedrockStack().serve(t)
	out, err := runCmd(t, "doctor")
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"config provider setup", "config worker-env set"} {
		if strings.Contains(out, cmd) {
			t.Errorf("doctor recommends %q on a remote stack:\n%s", cmd, out)
		}
	}
}

func TestInvestigateJSONWaitKeepsWarnings(t *testing.T) {
	fastWait(t)
	warnedStack().serve(t)
	out, stderr, err := runCmdStderr(t, "investigate", "my-repo", "--force", "--json", "--wait")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, notSent) {
		t.Errorf("--json --wait: stderr lacks the warning: %q", stderr)
	}
	jsonLines(t, out) // stdout is JSON Lines, warnings are not on it
}

// On a remote stack doctor must not advise reposwarm restart, which acts on
// this machine, even when the stack's Temporal is down.
func TestDoctorRemoteTemporalDownNoLocalRestart(t *testing.T) {
	s := ecsBedrockStack()
	s.temporalDown = true
	s.serve(t)
	out, _ := runCmd(t, "doctor")
	if !strings.Contains(out, "Temporal") || strings.Contains(out, "restart temporal") {
		t.Errorf("doctor on a remote stack with Temporal down:\n%s", out)
	}
	out, _ = runCmd(t, "doctor", "--fix")
	if strings.Contains(out, "restart temporal") {
		t.Errorf("doctor --fix on a remote stack advises restart temporal:\n%s", out)
	}
}

// A local stack with Temporal down still gets the restart advice.
func TestDoctorLocalTemporalDownAdvisesRestart(t *testing.T) {
	s := localStack(map[string]any{"name": "worker-1", "status": "running", "pid": 4242, "envStatus": "OK"},
		dotEnv("ANTHROPIC_API_KEY", true), dotEnv("ANTHROPIC_MODEL", true))
	s.temporalDown = true
	s.serve(t)
	out, _ := runCmd(t, "doctor")
	if !strings.Contains(out, "reposwarm restart temporal") {
		t.Errorf("doctor on a local stack with Temporal down gives no restart advice:\n%s", out)
	}
}

// Advice names the env var, not the check's label.
func TestDoctorAdviceUsesEnvKeyName(t *testing.T) {
	tests := []struct{ check, want string }{
		{"Anthropic API key", "reposwarm config worker-env set ANTHROPIC_API_KEY <value>"},
		{"AWS profile", "reposwarm config worker-env set AWS_PROFILE <value>"},
		{"LiteLLM proxy URL", "reposwarm config worker-env set ANTHROPIC_BASE_URL <value>"},
		{"ANTHROPIC_MODEL", "reposwarm config worker-env set ANTHROPIC_MODEL <value>"},
		{"AWS credentials", "reposwarm config provider setup"},
	}
	for _, tt := range tests {
		acts := buildRecommendedActions([]checkResult{{tt.check, "fail", "NOT SET"}})
		if len(acts) != 1 || acts[0].cmd != tt.want {
			t.Errorf("%s: actions %+v, want %q", tt.check, acts, tt.want)
		}
	}
}

const hostile = "model \x1b[2Jx\x1b]0;pwned\x07 not sent\rOVERWRITE\u009b\x7f"

func TestSafeText(t *testing.T) {
	if got, want := safeText(hostile), "model x not sentOVERWRITE"; got != want {
		t.Errorf("safeText = %q, want %q", got, want)
	}
}

func TestInvestigateStripsControlCodesFromWarnings(t *testing.T) {
	s := ecsBedrockStack()
	s.start = map[string]any{"workflowId": "investigate-single-my-repo-1", "warnings": []string{hostile}}
	s.serve(t)
	_, stderr, err := runCmdStderr(t, "investigate", "my-repo", "--force")
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(stderr, "\x1b\r\x07\x7f") || strings.ContainsRune(stderr, 0x9b) || !strings.Contains(stderr, "not sentOVERWRITE") {
		t.Errorf("stderr = %q, want the warning without control codes", stderr)
	}
	out, err := runCmd(t, "investigate", "my-repo", "--force", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var r struct{ Warnings []string }
	if json.Unmarshal([]byte(out), &r) != nil || len(r.Warnings) != 1 || r.Warnings[0] != hostile {
		t.Errorf("--json warnings = %q, want the raw value", r.Warnings)
	}
}
