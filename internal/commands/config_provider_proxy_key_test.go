package commands

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

type proxyKeyCase struct {
	name  string
	saved map[string]any
	env   map[string]string // the worker env before
	cmds  [][]string
	key   string // ANTHROPIC_API_KEY after, "" for none
	told  bool   // the output says how to set an Anthropic key
}

// LiteLLM's proxy key and Anthropic's key are both ANTHROPIC_API_KEY. Without
// the proxy URL the worker would send the proxy key to Anthropic.
var proxyKeyCases = []proxyKeyCase{
	{"set anthropic", savedLiteLLM, proxyEnv, [][]string{setProvider("anthropic")}, "", true},
	{"setup anthropic", savedLiteLLM, proxyEnv, [][]string{setupProvider("anthropic")}, "", true},
	{"setup anthropic with a key", savedLiteLLM, proxyEnv, [][]string{setupProvider("anthropic", "--api-key", "sk-ant-new")}, "sk-ant-new", false},
	{"a saved Anthropic key takes its place", map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved"}, proxyEnv,
		[][]string{setProvider("anthropic")}, "sk-ant-saved", false},
	{"config set provider first", savedLiteLLM, proxyEnv, [][]string{{"config", "set", "provider", "anthropic"}, setProvider("anthropic")}, "", true},
	{"over bedrock", savedLiteLLM, proxyEnv, [][]string{setProvider("bedrock"), setProvider("anthropic")}, "", false},
	{"anthropic again keeps a key set by hand", map[string]any{"provider": "anthropic"}, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand"},
		[][]string{setProvider("anthropic"), setupProvider("anthropic")}, "sk-ant-hand", false},
	{"only the config said litellm", map[string]any{"provider": "anthropic"}, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand"},
		[][]string{{"config", "set", "provider", "litellm"}, setProvider("anthropic")}, "sk-ant-hand", false},
	{"a gateway URL and key set by hand", map[string]any{"provider": "anthropic"},
		map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand", "ANTHROPIC_BASE_URL": "http://gateway"}, [][]string{setProvider("anthropic")}, "sk-ant-hand", false},
	{"a gateway set by hand, and a saved key", map[string]any{"provider": "anthropic", "apiKey": "sk-ant-saved"},
		map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand", "ANTHROPIC_BASE_URL": "http://gateway"}, [][]string{setProvider("anthropic")}, "sk-ant-saved", false},
	{"the saved URL with a key set by hand, only the config changed", map[string]any{"provider": "litellm", "proxyUrl": "http://proxy.example:4000", "proxyKey": "other"},
		map[string]string{"ANTHROPIC_API_KEY": `"other"`, "ANTHROPIC_BASE_URL": "http://proxy.example:4000"},
		[][]string{{"config", "set", "provider", "anthropic"}, setupProvider("anthropic", "--api-key", "sk-ant-new")}, "sk-ant-new", false},
	{"litellm again keeps its key", savedLiteLLM, proxyEnv, [][]string{setProvider("litellm")}, "sk-proxy", false},
}

var (
	savedLiteLLM = map[string]any{"provider": "litellm", "proxyUrl": "http://proxy.example:4000", "proxyKey": "sk-proxy"}
	proxyEnv     = map[string]string{"ANTHROPIC_API_KEY": "sk-proxy", "ANTHROPIC_BASE_URL": "http://proxy.example:4000"}
)

func checkProxyKey(t *testing.T, tc proxyKeyCase, behindAPI bool, env func() map[string]string) {
	t.Helper()
	var out string
	for _, args := range tc.cmds {
		text, err := runCmd(t, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		out += text
	}
	got := env()
	if got["ANTHROPIC_API_KEY"] != tc.key {
		t.Errorf("ANTHROPIC_API_KEY = %q, want %q", got["ANTHROPIC_API_KEY"], tc.key)
	}
	// Without Docker the key is still there after the step over bedrock.
	told := tc.told || (behindAPI && tc.name == "over bedrock")
	toProxy := tc.key == "sk-proxy"
	if behindAPI && tc.env["ANTHROPIC_BASE_URL"] == "http://gateway" {
		toProxy = true // the CLI cannot tell whose key it is, so both stay
	}
	if _, hasURL := got["ANTHROPIC_BASE_URL"]; hasURL != toProxy {
		t.Errorf("the proxy URL is there = %v, want %v", hasURL, toProxy)
	}
	if says := strings.Contains(out, "Set an Anthropic key"); says != told {
		t.Errorf("says how to set an Anthropic key = %v, want %v:\n%s", says, told, out)
	}
	if strings.Contains(out, "sk-proxy") {
		t.Errorf("the output shows the proxy key:\n%s", out)
	}
}

func TestProxyKeyNeverBecomesTheAnthropicKeyInWorkerEnv(t *testing.T) {
	for _, tc := range proxyKeyCases {
		t.Run(tc.name, func(t *testing.T) {
			var lines strings.Builder
			for key, value := range tc.env {
				lines.WriteString(key + "=" + value + "\n")
			}
			path := dockerInstallWithEnv(t, tc.saved, lines.String())
			checkProxyKey(t, tc, false, func() map[string]string { return readEnvLines(path) })
		})
	}

	// 'provider set litellm' without a URL writes the key alone.
	t.Run("config set provider first, no URL", func(t *testing.T) {
		path := dockerInstallWithEnv(t, map[string]any{"provider": "anthropic", "proxyKey": "sk-proxy"}, "ANTHROPIC_API_KEY=sk-proxy\n")
		if _, err := runCmd(t, setProvider("anthropic")...); err != nil {
			t.Fatal(err)
		}
		if key, left := readEnvLines(path)["ANTHROPIC_API_KEY"]; left {
			t.Errorf("ANTHROPIC_API_KEY = %q is left", key)
		}
	})
	t.Run("a proxy key without a URL", func(t *testing.T) {
		path := dockerInstallWithEnv(t, map[string]any{"provider": "litellm", "proxyKey": "sk-proxy"}, "ANTHROPIC_API_KEY=sk-proxy\n")
		if _, err := runCmd(t, setProvider("anthropic")...); err != nil {
			t.Fatal(err)
		}
		if key, left := readEnvLines(path)["ANTHROPIC_API_KEY"]; left {
			t.Errorf("ANTHROPIC_API_KEY = %q is left", key)
		}
	})
}

// fakeWorkerEnvAPI fakes the API of an install without Docker. It keeps the
// worker env, starting with env, and returns a function that reads it. It
// refuses to delete the key named refuse.
func fakeWorkerEnvAPI(t *testing.T, saved map[string]any, env map[string]string, refuse string) func() map[string]string {
	t.Helper()
	var mu sync.Mutex
	stored := maps.Clone(env)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/workers/worker-1/env/")
		var data any = map[string]any{}
		switch {
		case r.Method == http.MethodPut:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			stored[key] = body["value"]
		case r.Method == http.MethodDelete && key == refuse:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":"stub refused"}`))
			return
		case r.Method == http.MethodDelete:
			delete(stored, key)
		case r.URL.Path == "/workers/worker-1/env":
			entries := []map[string]any{}
			if _, ok := stored["ANTHROPIC_BASE_URL"]; !ok { // the API's own, which it cannot delete
				entries = append(entries, map[string]any{"key": "ANTHROPIC_BASE_URL", "value": "http...hese", "source": "environment", "set": true})
			}
			for key := range stored {
				value := "***" // as the API masks it
				if v := stored[key]; len(v) > 8 {
					value = v[:4] + "..." + v[len(v)-4:]
				}
				entries = append(entries, map[string]any{"key": key, "value": value, "source": ".env", "set": true})
			}
			data = map[string]any{"entries": entries}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{"apiUrl": srv.URL, "apiToken": "tok", "installDir": t.TempDir(), "providerConfig": saved})
	return func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(stored)
	}
}

func TestProxyKeyNeverBecomesTheAnthropicKeyBehindTheAPI(t *testing.T) {
	for _, tc := range proxyKeyCases {
		t.Run(tc.name, func(t *testing.T) {
			checkProxyKey(t, tc, true, fakeWorkerEnvAPI(t, tc.saved, tc.env, ""))
		})
	}
}

// Without Docker the switch to a proxy without a key leaves the user's own
// Anthropic key. The CLI must not delete the only copy of it.
func TestAKeyThatMayNotBeTheProxysStaysBehindTheAPI(t *testing.T) {
	start := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand", "ANTHROPIC_BASE_URL": "http://p"}
	env := fakeWorkerEnvAPI(t, map[string]any{"provider": "litellm", "proxyUrl": "http://p"}, start, "")
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	if got := env(); got["ANTHROPIC_API_KEY"] != "sk-ant-hand" || got["ANTHROPIC_BASE_URL"] == "" {
		t.Errorf("the env behind the API = %v, want the key and its URL", got)
	}
	if !strings.Contains(out, "worker-env unset ANTHROPIC_BASE_URL") {
		t.Errorf("the output does not say that the worker still uses the proxy:\n%s", out)
	}
}

func TestProxyKeyWithoutAURLIsRemovedBehindTheAPI(t *testing.T) {
	env := fakeWorkerEnvAPI(t, map[string]any{"provider": "litellm", "proxyKey": "sk-proxy"}, map[string]string{"ANTHROPIC_API_KEY": "sk-proxy"}, "")
	if _, err := runCmd(t, setProvider("anthropic")...); err != nil {
		t.Fatal(err)
	}
	if key, left := env()["ANTHROPIC_API_KEY"]; left {
		t.Errorf("ANTHROPIC_API_KEY = %q is left", key)
	}
}

func TestAProxyURLSetByHandIsNamedBehindTheAPI(t *testing.T) {
	env := fakeWorkerEnvAPI(t, map[string]any{"provider": "litellm"}, map[string]string{"ANTHROPIC_BASE_URL": "http://hand"}, "")
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	if _, left := env()["ANTHROPIC_BASE_URL"]; left || !strings.Contains(out, "ANTHROPIC_BASE_URL") {
		t.Errorf("the URL is left = %v, or was removed without a word:\n%s", left, out)
	}
}

// A proxy key that cannot be deleted must keep its URL: with it, it still goes
// to the proxy.
func TestProxyURLStaysWithAKeyThatCannotBeDeleted(t *testing.T) {
	env := fakeWorkerEnvAPI(t, savedLiteLLM, proxyEnv, "ANTHROPIC_API_KEY")
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	if got := env(); got["ANTHROPIC_BASE_URL"] == "" {
		t.Error("the proxy URL was deleted, so the worker sends the proxy key to Anthropic")
	}
	if !strings.Contains(out, "reposwarm config worker-env unset ANTHROPIC_API_KEY") {
		t.Errorf("the output does not say how to remove the key:\n%s", out)
	}
}
