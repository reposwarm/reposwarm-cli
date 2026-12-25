package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// recordingServer answers every request (PUTs with putStatus) and keeps the
// JSON body of each POST /investigate/single.
type recordingServer struct {
	mu     sync.Mutex
	bodies []map[string]any
	puts   []string
}

func newRecordingServer(t *testing.T, putStatus int, cfg map[string]any) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		defer rs.mu.Unlock()
		switch {
		case r.Method == http.MethodPut:
			rs.puts = append(rs.puts, r.URL.Path)
			w.WriteHeader(putStatus)
			if putStatus >= 400 {
				_, _ = w.Write([]byte(`{"error":"stub refused"}`))
				return
			}
		case r.URL.Path == "/investigate/single":
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			rs.bodies = append(rs.bodies, body)
		}
		_, _ = w.Write([]byte(`{"data":{"workflowId":"wf-1"}}`))
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["apiUrl"], cfg["apiToken"] = srv.URL, "test-token"
	writeTestConfig(t, cfg)
	return rs
}

func writeTestConfig(t *testing.T, cfg map[string]any) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".reposwarm")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func loadTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestInvestigateSendsModelOnlyWhenChosen(t *testing.T) {
	tests := []struct {
		name string
		cfg  map[string]any
		args []string
		want any // nil: no "model" key
	}{
		{"fresh install", nil, nil, nil},
		{"legacy built-in default", map[string]any{"defaultModel": "us.anthropic.claude-sonnet-4-6"}, nil, nil},
		{"legacy saved choice", map[string]any{"defaultModel": "claude-opus-5-5"}, nil, "claude-opus-5-5"},
		{"chosen default", map[string]any{"defaultModel": config.DefaultModelID, "modelChosen": true}, nil, config.DefaultModelID},
		{"flag", nil, []string{"--model", "claude-haiku-5-5"}, "claude-haiku-5-5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rs := newRecordingServer(t, 200, tt.cfg)
			args := append([]string{"investigate", "my-repo", "--force", "--json"}, tt.args...)
			if _, err := runCmd(t, args...); err != nil {
				t.Fatalf("investigate: %v", err)
			}
			if len(rs.bodies) != 1 {
				t.Fatalf("got %d investigate requests", len(rs.bodies))
			}
			got, has := rs.bodies[0]["model"]
			if (tt.want == nil && has) || (tt.want != nil && got != tt.want) {
				t.Errorf("body = %v, want model %v", rs.bodies[0], tt.want)
			}
			// The API ignores chunk_size on single runs; it goes only when set.
			if _, has := rs.bodies[0]["chunk_size"]; has {
				t.Errorf("chunk_size sent without --chunk-size: %v", rs.bodies[0])
			}
		})
	}
}

func TestConfigModelSetGuards(t *testing.T) {
	newRecordingServer(t, 200, nil)
	for _, in := range []string{"", "  ", "claude-3-5-sonnet-20241022", "us.anthropic.claude-opus-4-6-v1:0"} {
		if _, err := runCmd(t, "config", "model", "set", in); err == nil {
			t.Errorf("config model set %q was accepted", in)
		}
	}
	if cfg := loadTestConfig(t); cfg.ModelChosen || cfg.ChosenModel() != "" {
		t.Fatalf("refused input changed the config: %+v", cfg)
	}

	if _, err := runCmd(t, "config", "model", "set", " SONNET "); err != nil {
		t.Fatal(err)
	}
	if cfg := loadTestConfig(t); cfg.DefaultModel != "claude-sonnet-5-5" || cfg.ChosenModel() != "claude-sonnet-5-5" {
		t.Errorf("SONNET saved as %q (chosen %q)", cfg.DefaultModel, cfg.ChosenModel())
	}
}

func TestConfigModelSetLiteLLMKeepsName(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{"providerConfig": map[string]any{"provider": "litellm"}})
	if _, err := runCmd(t, "config", "model", "set", " My-Proxy-Model "); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).ChosenModel(); got != "My-Proxy-Model" {
		t.Errorf("litellm model saved as %q", got)
	}
}

func TestConfigModelSetSyncReportsFailure(t *testing.T) {
	rs := newRecordingServer(t, 500, nil)
	out, err := runCmd(t, "config", "model", "set", "opus", "--sync")
	if err == nil {
		t.Fatalf("failed sync returned no error; output: %s", out)
	}
	if !strings.Contains(err.Error(), "worker env not updated") || !strings.Contains(err.Error(), "local config was saved") {
		t.Errorf("error = %v", err)
	}
	if strings.Contains(out, "synced") {
		t.Errorf("output claims a sync: %s", out)
	}
	if len(rs.puts) != 1 {
		t.Errorf("puts = %v", rs.puts)
	}
	if got := loadTestConfig(t).ChosenModel(); got != "claude-opus-5-5" {
		t.Errorf("local config not saved: %q", got)
	}

	rs2 := newRecordingServer(t, 200, nil)
	if _, err := runCmd(t, "config", "model", "set", "opus", "--sync"); err != nil || len(rs2.puts) != 1 {
		t.Errorf("working sync: err=%v puts=%v", err, rs2.puts)
	}
}

func TestProviderSetupReportsSyncFailure(t *testing.T) {
	rs := newRecordingServer(t, 500, nil)
	out, err := runCmd(t, "config", "provider", "setup", "--non-interactive", "--provider", "litellm",
		"--proxy-url", "http://127.0.0.1:9", "--proxy-key", "fake-proxy-key")
	if err == nil {
		t.Fatalf("failed sync returned no error; output: %s", out)
	}
	if !strings.Contains(err.Error(), "worker env not updated") || !strings.Contains(err.Error(), "local config was saved") {
		t.Errorf("error = %v", err)
	}
	if strings.Contains(out, "synced") {
		t.Errorf("output claims a sync: %s", out)
	}
	retry := "Retry: reposwarm config provider setup --non-interactive --provider litellm --proxy-url http://127.0.0.1:9 --proxy-key <proxy-key>"
	if !strings.Contains(err.Error(), retry) || strings.Contains(err.Error(), "fake-proxy-key") {
		t.Errorf("retry hint wrong or leaks the key: %v", err)
	}
	if len(rs.puts) == 0 {
		t.Error("no worker env PUTs were tried")
	}
	cfg := loadTestConfig(t)
	if cfg.EffectiveProvider() != config.ProviderLiteLLM {
		t.Errorf("local config not saved: %+v", cfg.ProviderConfig)
	}
	// No --model in non-interactive mode: the "sonnet" fallback is not a choice.
	if cfg.ChosenModel() != "" {
		t.Errorf("fallback model counted as chosen: %q", cfg.ChosenModel())
	}
}

func TestDoctorConfigCheckReadsSavedModels(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{
		"defaultModel": "claude-3-5-sonnet-20241022",
		"providerConfig": map[string]any{
			"modelPins": map[string]string{"sonnet": "sonnet-3.5"},
		},
	})
	checks := checkConfig()
	var names []string
	for _, c := range checks {
		if strings.HasPrefix(c.Name, "Model: ") {
			names = append(names, c.Name)
		}
	}
	if strings.Join(names, ",") != "Model: pin sonnet,Model: defaultModel" {
		t.Fatalf("model checks = %v", names)
	}
	acts := buildRecommendedActions(checks)
	if len(acts) < 2 || acts[0].cmd != "reposwarm config model pin" || !strings.HasPrefix(acts[1].cmd, "reposwarm config model set") {
		t.Errorf("actions = %+v, want the pin fix first", acts)
	}
}

// captureStderr runs f and returns what it wrote to os.Stderr.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	f()
	w.Close()
	os.Stderr = old
	b, _ := io.ReadAll(r)
	return string(b)
}

// Each command that starts a run uses one rule: --model, else a model saved
// on purpose, else none. A retired saved model is never sent.
func TestRunCommandsShareModelRule(t *testing.T) {
	cmds := map[string][]string{
		"investigate": {"investigate", "my-repo", "--force", "--json"},
		"retry":       {"workflows", "retry", "investigate-single-my-repo-1797356359", "-y", "--json"},
	}
	tests := []struct {
		name       string
		cfg        map[string]any
		flag       string
		want       any // nil: no "model" key
		wantNotice bool
	}{
		{"fresh install", nil, "", nil, false},
		{"saved choice", map[string]any{"defaultModel": "claude-opus-5-5", "modelChosen": true}, "", "claude-opus-5-5", false},
		{"legacy saved choice", map[string]any{"defaultModel": "claude-opus-5-5"}, "", "claude-opus-5-5", false},
		{"flag over saved", map[string]any{"defaultModel": "claude-opus-5-5", "modelChosen": true}, "claude-haiku-5-5", "claude-haiku-5-5", false},
		{"v1.3.186 setup default", map[string]any{"defaultModel": "claude-sonnet-4-20250514"}, "", nil, true},
		{"v1.3.186 bedrock setup default", map[string]any{"defaultModel": "us.anthropic.claude-sonnet-4-20250514-v1:0",
			"providerConfig": map[string]any{"provider": "bedrock", "awsRegion": "eu-west-1"}}, "", nil, true},
		{"retired, chosen", map[string]any{"defaultModel": "claude-opus-4-20250514", "modelChosen": true}, "", nil, true},
		{"flag over retired", map[string]any{"defaultModel": "claude-sonnet-4-20250514"}, "claude-haiku-5-5", "claude-haiku-5-5", false},
	}
	for cmdName, base := range cmds {
		for _, tt := range tests {
			t.Run(cmdName+"/"+tt.name, func(t *testing.T) {
				cfg := map[string]any{}
				for k, v := range tt.cfg {
					cfg[k] = v
				}
				rs := newRecordingServer(t, 200, cfg)
				args := append([]string{}, base...)
				if tt.flag != "" {
					args = append(args, "--model", tt.flag)
				}
				var err error
				stderr := captureStderr(t, func() { _, err = runCmd(t, args...) })
				if err != nil {
					t.Fatalf("%v: %v", args, err)
				}
				if len(rs.bodies) != 1 {
					t.Fatalf("got %d investigate requests", len(rs.bodies))
				}
				got, has := rs.bodies[0]["model"]
				if (tt.want == nil && has) || (tt.want != nil && got != tt.want) {
					t.Errorf("body = %v, want model %v", rs.bodies[0], tt.want)
				}
				hasNotice := strings.Contains(stderr, "retired") && strings.Contains(stderr, config.WorkerOwnModel)
				if hasNotice != tt.wantNotice {
					t.Errorf("stderr notice = %v, want %v: %q", hasNotice, tt.wantNotice, stderr)
				}
			})
		}
	}
}

func TestProviderSetModelMarksChoice(t *testing.T) {
	newRecordingServer(t, 200, nil)
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--model", "sonnet"); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).ChosenModel(); got != "us.anthropic.claude-sonnet-5-5" {
		t.Errorf("provider set --model sonnet: chosen = %q", got)
	}
	// Without --model the switch keeps the (unset) marker.
	newRecordingServer(t, 200, nil)
	if _, err := runCmd(t, "config", "provider", "set", "bedrock"); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).ChosenModel(); got != "" {
		t.Errorf("provider set without --model: chosen = %q", got)
	}
}

func TestConfigShowNamesWorkerModel(t *testing.T) {
	newRecordingServer(t, 200, nil)
	out, err := runCmd(t, "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, config.WorkerOwnModel) || strings.Contains(out, config.DefaultModelID) {
		t.Errorf("config show on a fresh install:\n%s", out)
	}
}

const urlPassword = "SECRETURLPW777"

func TestProviderSetupNeverPrintsURLPassword(t *testing.T) {
	t.Cleanup(func() { flagAPIUrl = "" }) // --api-url sets a package flag
	rs := newRecordingServer(t, 500, nil)
	_ = rs
	cfg := loadTestConfig(t)
	apiURL := strings.Replace(cfg.APIUrl, "http://", "http://u:"+urlPassword+"@", 1)
	var err error
	var out string
	stderr := captureStderr(t, func() {
		out, err = runCmd(t, "config", "provider", "setup", "--non-interactive", "--provider", "litellm",
			"--proxy-url", "http://user:"+urlPassword+"@127.0.0.1:4000", "--api-url", apiURL)
	})
	if err == nil {
		t.Fatal("failed sync returned no error")
	}
	for name, text := range map[string]string{"stdout": out, "stderr": stderr, "error": err.Error()} {
		if strings.Contains(text, urlPassword) {
			t.Errorf("%s prints the URL password: %s", name, text)
		}
	}
	if !strings.Contains(err.Error(), "--proxy-url <http://user:xxxxx@127.0.0.1:4000>") || !strings.Contains(err.Error(), "--api-url <http://u:xxxxx@") {
		t.Errorf("retry hint lost the redacted URLs: %v", err)
	}
	if !strings.Contains(out, "http://user:xxxxx@127.0.0.1:4000") {
		t.Errorf("Proxy URL summary line missing or not redacted:\n%s", out)
	}
}

func TestScreensNeverPrintURLPassword(t *testing.T) {
	newRecordingServer(t, 200, nil)
	cfg := loadTestConfig(t)
	writeTestConfig(t, map[string]any{
		"apiUrl":         strings.Replace(cfg.APIUrl, "http://", "http://u:"+urlPassword+"@", 1),
		"apiToken":       "test-token",
		"providerConfig": map[string]any{"provider": "litellm", "proxyUrl": "http://user:" + urlPassword + "@127.0.0.1:4000"},
	})
	for _, args := range [][]string{
		{"config", "show"}, {"config", "show", "--json"},
		{"config", "provider", "show"}, {"config", "provider", "show", "--json"},
		{"url", "api"}, {"url", "api", "--json"}, {"url", "all"}, {"url", "all", "--json"},
		{"status"}, {"status", "--json"},
	} {
		out, _ := runCmd(t, args...)
		if strings.Contains(out, urlPassword) {
			t.Errorf("%v prints the URL password:\n%s", args, out)
		}
	}
	for _, c := range checkConfig() {
		if strings.Contains(c.Message, urlPassword) {
			t.Errorf("doctor %s prints the URL password: %s", c.Name, c.Message)
		}
	}
}

func TestConfigModelShowNamesWorkerModel(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{"defaultModel": "us.anthropic.claude-sonnet-4-20250514-v1:0"})
	out, err := runCmd(t, "config", "model", "show")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, config.WorkerOwnModel) || strings.Contains(out, "claude-sonnet-4-20250514") {
		t.Errorf("config model show:\n%s", out)
	}
}

// No API token: setup prints the worker env to set by hand. The proxy URL in
// it must not carry the password.
func TestProviderSetupManualEnvHidesURLPassword(t *testing.T) {
	t.Cleanup(func() { flagAPIUrl = "" }) // --api-url sets a package flag
	t.Setenv("HOME", t.TempDir())
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	out, err := runCmd(t, "config", "provider", "setup", "--non-interactive", "--provider", "litellm",
		"--proxy-url", "http://user:"+urlPassword+"@127.0.0.1:4000", "--api-url", "http://127.0.0.1:9/v1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ANTHROPIC_BASE_URL=http://user:xxxxx@127.0.0.1:4000") || strings.Contains(out, urlPassword) {
		t.Errorf("manual env list:\n%s", out)
	}
}

const proxyPassword = "PROXYPW9q7"

// litellmWorkerHome serves a worker env whose ANTHROPIC_BASE_URL holds a password.
func litellmWorkerHome(t *testing.T) {
	t.Helper()
	srv, cleanup := testServer(t, map[string]any{
		"GET /workers/worker-1/env": map[string]any{"entries": []map[string]any{
			{"key": "ANTHROPIC_BASE_URL", "value": "http://puser:" + proxyPassword + "@127.0.0.1:4000", "set": true},
			{"key": "ANTHROPIC_API_KEY", "value": "sk-fake-proxy-key-123456", "set": true},
			{"key": "ANTHROPIC_MODEL", "value": "claude-sonnet-5-5", "set": true},
		}},
	})
	t.Cleanup(cleanup)
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{
		"apiUrl": srv.URL, "apiToken": "test-token",
		"providerConfig": map[string]any{"provider": "litellm", "proxyUrl": "http://127.0.0.1:4000"},
	})
}

func TestProviderShowHidesWorkerProxyPassword(t *testing.T) {
	litellmWorkerHome(t)
	for _, args := range [][]string{{"config", "provider", "show"}, {"config", "provider", "show", "--for-agent"}} {
		out, err := runCmd(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, proxyPassword) || !strings.Contains(out, "http://puser:xxxxx@127.0.0.1:4000") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}

func TestDoctorProxyCheckHidesPassword(t *testing.T) {
	litellmWorkerHome(t)
	found := false
	for _, c := range checkProviderCredentials(nil) {
		if strings.Contains(c.Message, proxyPassword) {
			t.Errorf("doctor %s prints the password: %s", c.Name, c.Message)
		}
		if c.Name == "LiteLLM proxy URL" && c.Message == "http://puser:xxxxx@127.0.0.1:4000" {
			found = true
		}
	}
	if !found {
		t.Error("doctor has no redacted LiteLLM proxy URL check")
	}
}

func TestConfigSetHidesURLPassword(t *testing.T) {
	newRecordingServer(t, 200, nil)
	for _, key := range []string{"apiUrl", "proxyUrl"} {
		for _, mode := range [][]string{nil, {"--for-agent"}, {"--json"}} {
			args := append([]string{"config", "set", key, "http://apiuser:" + urlPassword + "@127.0.0.1:1/v1"}, mode...)
			out, err := runCmd(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, urlPassword) || !strings.Contains(out, "apiuser:xxxxx@") {
				t.Errorf("%v: %s", args, out)
			}
		}
	}
	if cfg := loadTestConfig(t); !strings.Contains(cfg.APIUrl, urlPassword) || !strings.Contains(cfg.ProviderConfig.ProxyURL, urlPassword) {
		t.Errorf("saved values lost the password: %q %q", cfg.APIUrl, cfg.ProviderConfig.ProxyURL)
	}
}

func TestStatusHidesUnparseableURLPassword(t *testing.T) {
	newRecordingServer(t, 200, nil)
	writeTestConfig(t, map[string]any{"apiUrl": "http://u:odd%zz" + urlPassword + "@127.0.0.1:1/v1", "apiToken": "test-token"})
	var out string
	var err error
	stderr := captureStderr(t, func() { out, err = runCmd(t, "status", "--for-agent") })
	text := out + stderr
	if err != nil {
		text += err.Error()
	}
	if strings.Contains(text, urlPassword) || strings.Contains(text, "odd%zz") {
		t.Errorf("status leaks the password: %s", text)
	}
}
