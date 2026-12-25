package commands

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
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
	{"over bedrock", savedLiteLLM, proxyEnv, [][]string{setProvider("bedrock"), setProvider("anthropic")}, "", true},
	{"anthropic again keeps a key set by hand", map[string]any{"provider": "anthropic"}, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand"},
		[][]string{setProvider("anthropic"), setupProvider("anthropic")}, "sk-ant-hand", false},
	{"only the config said litellm", map[string]any{"provider": "anthropic"}, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand"},
		[][]string{{"config", "set", "provider", "litellm"}, setProvider("anthropic")}, "sk-ant-hand", false},
	{"a gateway URL and key set by hand", map[string]any{"provider": "anthropic"},
		map[string]string{"ANTHROPIC_API_KEY": "sk-ant-hand", "ANTHROPIC_BASE_URL": "http://gateway"}, [][]string{setProvider("anthropic")}, "sk-ant-hand", true},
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

func checkProxyKey(t *testing.T, tc proxyKeyCase, env func() map[string]string) {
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
	// A hand-set key next to a URL may belong to it, so both stay.
	wantURL := tc.key == "sk-proxy" || (tc.key == "sk-ant-hand" && tc.env["ANTHROPIC_BASE_URL"] != "")
	if _, hasURL := got["ANTHROPIC_BASE_URL"]; hasURL != wantURL {
		t.Errorf("the proxy URL is there = %v, want %v", hasURL, wantURL)
	}
	if says := strings.Contains(out, setAnthropicKey); says != tc.told {
		t.Errorf("says how to set an Anthropic key = %v, want %v:\n%s", says, tc.told, out)
	}
	if strings.Contains(out, "sk-proxy") {
		t.Errorf("the output shows the proxy key:\n%s", out)
	}
}

const setAnthropicKey = "reposwarm config worker-env set ANTHROPIC_API_KEY"

func TestProxyKeyNeverBecomesTheAnthropicKeyInWorkerEnv(t *testing.T) {
	for _, tc := range proxyKeyCases {
		t.Run(tc.name, func(t *testing.T) {
			var lines strings.Builder
			for key, value := range tc.env {
				lines.WriteString(key + "=" + value + "\n")
			}
			path := dockerInstallWithEnv(t, tc.saved, lines.String())
			checkProxyKey(t, tc, func() map[string]string { return readEnvLines(path) })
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
// worker env, starting with env, and returns a function that reads it. down
// makes it refuse to list the env.
func fakeWorkerEnvAPI(t *testing.T, saved map[string]any, env map[string]string, down bool) func() map[string]string {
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
			if body["value"] == "refused" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"stub refused"}`))
				return
			}
			stored[key] = body["value"]
		case down && r.Method == http.MethodGet:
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

// The key in the shell is the proxy's: it must not become the Anthropic key.
func TestAProxyKeyInTheShellIsNoAnthropicKey(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "proxyUrl": "http://proxy:4000", "proxyKey": "sk-proxyPPPP9999"}
	const lines = "ANTHROPIC_API_KEY=sk-proxyPPPP9999\nANTHROPIC_BASE_URL=http://proxy:4000\n"
	for _, args := range [][]string{setProvider("anthropic"), setupProvider("anthropic")} {
		t.Run("Docker: "+args[2], func(t *testing.T) {
			path := dockerInstallWithEnv(t, saved, lines)
			t.Setenv("ANTHROPIC_API_KEY", "sk-proxyPPPP9999")
			if _, err := runCmd(t, args...); err != nil {
				t.Fatal(err)
			}
			if key, left := readEnvLines(path)["ANTHROPIC_API_KEY"]; left {
				t.Errorf("ANTHROPIC_API_KEY = %q is left", key)
			}
			if key := loadTestConfig(t).ProviderConfig.APIKey; key != "" {
				t.Errorf("%q was saved as the Anthropic key", key)
			}
		})
		t.Run("no Docker: "+args[2], func(t *testing.T) {
			before := map[string]string{"ANTHROPIC_API_KEY": "sk-proxyPPPP9999", "ANTHROPIC_BASE_URL": "http://proxy:4000"}
			env := fakeWorkerEnvAPI(t, saved, before, false)
			t.Setenv("ANTHROPIC_API_KEY", "sk-proxyPPPP9999")
			if _, err := runCmd(t, args...); err != nil {
				t.Fatal(err)
			}
			if got := env(); got["ANTHROPIC_BASE_URL"] != "http://proxy:4000" {
				t.Errorf("the proxy URL is gone, so the proxy key goes to Anthropic: %v", got)
			}
		})
	}
	t.Run("given by flag", func(t *testing.T) {
		path := dockerInstallWithEnv(t, saved, lines)
		_, err := runCmd(t, setupProvider("anthropic", "--api-key", "sk-proxyPPPP9999")...)
		if err == nil || !strings.Contains(err.Error(), "reposwarm config set proxyKey ''") {
			t.Errorf("error = %v, want one that says how to use the key for Anthropic", err)
		}
		if got := readEnvLines(path); got["ANTHROPIC_BASE_URL"] == "" || loadTestConfig(t).ProviderConfig.Provider != "litellm" {
			t.Errorf("something changed: %v", got)
		}
		// The advice works.
		if _, err := runCmd(t, "config", "set", "proxyKey", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := runCmd(t, setupProvider("anthropic", "--api-key", "sk-proxyPPPP9999")...); err != nil {
			t.Fatal(err)
		}
		if got := readEnvLines(path); got["ANTHROPIC_API_KEY"] != "sk-proxyPPPP9999" || got["ANTHROPIC_BASE_URL"] != "" {
			t.Errorf("worker.env = %v, want the key and no proxy URL", got)
		}
	})
}

// Without Docker the CLI sees masked values, so it deletes nothing. It names
// what a switch leaves and prints the commands that finish it.
func TestASwitchWithoutDockerDeletesNothing(t *testing.T) {
	gateway := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-SAVEDKEY1234", "ANTHROPIC_BASE_URL": "https://gateway.other.com"}
	aws := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "AKFAKEFAKE1"}
	const unset = "reposwarm config worker-env unset "
	tests := []struct {
		name  string
		saved map[string]any
		env   map[string]string
		args  []string
		says  []string // nil: nothing about keys that are left
	}{
		{"litellm to anthropic", savedLiteLLM, proxyEnv, setProvider("anthropic"), []string{setAnthropicKey, unset + "ANTHROPIC_BASE_URL"}},
		{"setup, with a new key", savedLiteLLM, proxyEnv, setupProvider("anthropic", "--api-key", "sk-ant-new"), []string{unset + "ANTHROPIC_BASE_URL"}},
		{"a proxy set by hand", map[string]any{"provider": "litellm"}, proxyEnv, setProvider("anthropic"), []string{setAnthropicKey, unset + "ANTHROPIC_BASE_URL"}},
		{"litellm to bedrock", savedLiteLLM, proxyEnv, setProvider("bedrock"), []string{unset + "ANTHROPIC_API_KEY", unset + "ANTHROPIC_BASE_URL"}},
		{"bedrock to anthropic", map[string]any{"provider": "bedrock", "apiKey": "sk-ant"}, aws, setProvider("anthropic"), []string{unset + "CLAUDE_CODE_USE_BEDROCK", unset + "AWS_ACCESS_KEY_ID"}},
		{"no switch: a gateway in the worker", map[string]any{"provider": "anthropic", "apiKey": "sk-ant-SAVEDKEY1234", "proxyUrl": "https://litellm.corp.com", "proxyKey": "sk-proxyPPPP9999"},
			gateway, setProvider("anthropic", "--model", "opus"), []string{unset + "ANTHROPIC_BASE_URL"}},
		{"no switch: the Anthropic key is the saved proxy key too", map[string]any{"provider": "anthropic", "proxyKey": "sk-ant-REALKEY5678"},
			map[string]string{"ANTHROPIC_API_KEY": "sk-ant-REALKEY5678"}, setProvider("anthropic", "--model", "opus"), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := fakeWorkerEnvAPI(t, tc.saved, tc.env, false)
			out, err := runCmd(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			got := env()
			for key := range tc.env {
				if got[key] == "" {
					t.Errorf("%s was deleted", key)
				}
			}
			for _, want := range tc.says {
				if !strings.Contains(out, want) {
					t.Errorf("the output does not say %q:\n%s", want, out)
				}
			}
			if tc.says == nil && strings.Contains(out, "worker-env") {
				t.Errorf("speaks of keys that are left:\n%s", out)
			}
		})
	}
}

// The commands as printed: after them the Anthropic key goes to Anthropic.
func TestThePrintedCommandsFinishASwitchWithoutDocker(t *testing.T) {
	env := fakeWorkerEnvAPI(t, map[string]any{"provider": "litellm"},
		map[string]string{"ANTHROPIC_API_KEY": "sk-proxyHAND9999", "ANTHROPIC_BASE_URL": "https://litellm.corp.com"}, false)
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, line := range strings.Split(out, "\n") {
		_, command, found := strings.Cut(line, "reposwarm config worker-env ")
		if !found {
			continue
		}
		ran++
		args := strings.Fields(strings.Replace(command, "<your Anthropic key>", "sk-ant-REALKEY5678", 1))
		if _, err := runCmd(t, append([]string{"config", "worker-env"}, args...)...); err != nil {
			t.Errorf("%q: %v", command, err)
		}
	}
	got := env()
	if _, hasURL := got["ANTHROPIC_BASE_URL"]; ran != 2 || hasURL || got["ANTHROPIC_API_KEY"] != "sk-ant-REALKEY5678" {
		t.Errorf("after %d commands the env is %v\n%s", ran, got, out)
	}
}

// The saved key is not even tried while the worker has the proxy URL.
func TestASwitchSendsTheKeyAfterTheURLIsGone(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "proxyUrl": "http://p", "proxyKey": "sk-proxy", "apiKey": "refused"}
	fakeWorkerEnvAPI(t, saved, proxyEnv, false)
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	url, key := strings.Index(out, "worker-env unset ANTHROPIC_BASE_URL"), strings.Index(out, "config provider set anthropic")
	if url < 0 || key < url {
		t.Errorf("does not say to remove the URL before the key is sent:\n%s", out)
	}
}

func TestASwitchSaysWhenTheAPICannotList(t *testing.T) {
	fakeWorkerEnvAPI(t, savedLiteLLM, proxyEnv, true)
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "reposwarm config worker-env list") {
		t.Errorf("does not say where to look:\n%s", out)
	}
}

// A key that is not the saved proxy key may be the user's Anthropic key, set
// just before the switch, or a newer proxy key. Key and URL both stay: nothing
// is lost and nothing goes to Anthropic.
func TestASwitchKeepsAKeyThatMayNotBeTheProxys(t *testing.T) {
	const unsetURL = "reposwarm config worker-env unset ANTHROPIC_BASE_URL"
	for _, args := range [][]string{setProvider("anthropic"), setupProvider("anthropic")} {
		path := dockerInstallWithEnv(t, savedLiteLLM, "ANTHROPIC_API_KEY=sk-ant-NEWKEY222222\nANTHROPIC_BASE_URL=http://proxy.example:4000\n")
		for range 2 { // the second run sees no switch
			out, err := runCmd(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			got := readEnvLines(path)
			if got["ANTHROPIC_API_KEY"] != "sk-ant-NEWKEY222222" || got["ANTHROPIC_BASE_URL"] == "" {
				t.Errorf("%v: worker.env = %v, want the key and its URL", args, got)
			}
			if !strings.Contains(out, unsetURL) || !strings.Contains(out, setAnthropicKey) {
				t.Errorf("%v: does not say how to finish:\n%s", args, out)
			}
		}
	}
}

// 'setup' drops the saved Anthropic key when none is given. With the same key
// saved for the proxy, that copy is the last one: do not advise to clear it.
func TestASwitchDoesNotAdviseToClearTheLastCopy(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{"provider": "litellm", "apiKey": "sk-ant-ONEKEY4444", "proxyUrl": "http://proxy:4000", "proxyKey": "sk-ant-ONEKEY4444"},
		"ANTHROPIC_API_KEY=sk-ant-ONEKEY4444\nANTHROPIC_BASE_URL=http://proxy:4000\n")
	out, err := runCmd(t, setupProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "config set proxyKey") || !strings.Contains(out, setAnthropicKey) {
		t.Errorf("wrong advice:\n%s", out)
	}
}

// A model change must not put an older saved key back.
func TestSetupKeepsAnAnthropicKeySetByHand(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "anthropic", "apiKey": "sk-ant-OLDKEY111111"}, "ANTHROPIC_API_KEY=sk-ant-OLDKEY111111\n")
	for _, args := range [][]string{{"config", "worker-env", "set", "ANTHROPIC_API_KEY", "sk-ant-NEWKEY222222"}, setupProvider("anthropic", "--model", "opus")} {
		if _, err := runCmd(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	if got := readEnvLines(path)["ANTHROPIC_API_KEY"]; got != "sk-ant-NEWKEY222222" {
		t.Errorf("ANTHROPIC_API_KEY = %q, want the key set by hand", got)
	}
}

// One key saved for both providers counts as the proxy's, so a switch to
// Anthropic can leave the worker with none. It says so every time.
func TestASwitchToAnthropicSaysWhenTheWorkerHasNoKey(t *testing.T) {
	const oneKey = "sk-ant-ONEKEY4444"
	toBedrock := [][]string{
		setupProvider("anthropic", "--api-key", oneKey),
		setupProvider("litellm", "--proxy-url", "http://proxy:4000", "--proxy-key", oneKey),
		setProvider("bedrock"),
	}
	for name, last := range map[string][]string{"set": setProvider("anthropic", "--check"), "setup, the key in the shell": setupProvider("anthropic")} {
		t.Run(name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{}, "")
			for _, args := range toBedrock {
				if _, err := runCmd(t, args...); err != nil {
					t.Fatal(err)
				}
			}
			if last[2] == "setup" {
				t.Setenv("ANTHROPIC_API_KEY", oneKey)
			}
			for _, args := range [][]string{last, setProvider("anthropic"), setupProvider("anthropic", "--model", "opus"),
				setProvider("bedrock"), {"config", "set", "provider", "anthropic"}, setProvider("anthropic")} {
				out, err := runCmd(t, args...)
				if err != nil {
					t.Fatal(err)
				}
				key, says := readEnvLines(path)["ANTHROPIC_API_KEY"], strings.Contains(out, setAnthropicKey)
				if toAnthropic := args[1] == "provider" && args[len(args)-1] != "bedrock"; key != "" || says != toAnthropic {
					t.Errorf("after %v: key %q, says how to set one = %v, want no key and %v:\n%s", args, key, says, toAnthropic, out)
				}
				if strings.Contains(out, oneKey) {
					t.Errorf("the output shows the key:\n%s", out)
				}
			}
		})
	}
	t.Run("never had one", func(t *testing.T) {
		dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "CLAUDE_CODE_USE_BEDROCK=1\n")
		out, err := runCmd(t, setProvider("anthropic")...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, setAnthropicKey) || strings.Contains(out, "LiteLLM") {
			t.Errorf("does not just say how to set a key:\n%s", out)
		}
	})
}

func TestASwitchToAnthropicWithoutDockerSaysWhenThereIsNoKey(t *testing.T) {
	bedrock := map[string]any{"provider": "bedrock"}
	for name, tc := range map[string]struct {
		saved map[string]any
		env   map[string]string
		down  bool
	}{
		"no key":                     {bedrock, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, false},
		"a key the API did not take": {map[string]any{"provider": "bedrock", "apiKey": "refused"}, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, false},
		"the API cannot list":        {bedrock, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, true},
		// The key can be the proxy's, also when the switch comes from bedrock.
		"a proxy key left there": {map[string]any{"provider": "bedrock", "proxyKey": "sk-proxy"}, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_API_KEY": "sk-proxy"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeWorkerEnvAPI(t, tc.saved, tc.env, tc.down)
			out, err := runCmd(t, setProvider("anthropic")...)
			if err != nil {
				t.Fatal(err)
			}
			key, unset := strings.Index(out, setAnthropicKey), strings.Index(out, "worker-env unset CLAUDE_CODE_USE_BEDROCK")
			if key < 0 || (!tc.down && unset < key) {
				t.Errorf("does not ask for a key first:\n%s", out)
			}
			if name != "no key" {
				return
			}
			// The next run is no switch, but there is still no key.
			if out, err = runCmd(t, setProvider("anthropic")...); err != nil || !strings.Contains(out, setAnthropicKey) {
				t.Errorf("the second run does not ask for a key (%v):\n%s", err, out)
			}
			if _, err := runCmd(t, "config", "worker-env", "set", "ANTHROPIC_API_KEY", "sk-ant-REALKEY5678"); err != nil {
				t.Fatal(err)
			}
			if out, err = runCmd(t, setProvider("anthropic")...); err != nil || strings.Contains(out, setAnthropicKey) {
				t.Errorf("asks for a key that is there (%v):\n%s", err, out)
			}
		})
	}
	t.Run("no API", func(t *testing.T) {
		fakeWorkerEnvAPI(t, bedrock, nil, false)
		writeTestConfig(t, map[string]any{"installDir": t.TempDir(), "providerConfig": bedrock})
		for _, args := range [][]string{setProvider("anthropic"), setupProvider("anthropic")} {
			out, err := runCmd(t, args...)
			if err != nil || !strings.Contains(out, setAnthropicKey) {
				t.Errorf("%v: does not say how to set a key (%v):\n%s", args, err, out)
			}
		}
	})
}

// Without a URL LiteLLM's key goes to Anthropic once Bedrock is switched off, so
// the output must not say how to do that.
func TestALiteLLMWithoutAURLKeepsBedrock(t *testing.T) {
	const newKey = "sk-proxyNEW00002"
	env := fakeWorkerEnvAPI(t, map[string]any{"provider": "litellm", "proxyUrl": "http://proxy:4000", "proxyKey": "sk-proxyPPPP9999"},
		map[string]string{"ANTHROPIC_API_KEY": "sk-proxyPPPP9999", "ANTHROPIC_BASE_URL": "http://proxy:4000"}, false)
	run := func(args ...string) string {
		t.Helper()
		out, err := runCmd(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(out, "\n") {
			if _, unset, found := strings.Cut(line, "reposwarm config worker-env unset "); found {
				if _, err := runCmd(t, "config", "worker-env", "unset", strings.TrimSpace(unset)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got := env(); got["ANTHROPIC_API_KEY"] == newKey && got["ANTHROPIC_BASE_URL"] == "" && got["CLAUDE_CODE_USE_BEDROCK"] == "" {
			t.Errorf("after %v and the printed commands the proxy key goes to Anthropic:\n%s", args, out)
		}
		return out
	}
	const setURL = "reposwarm config worker-env set ANTHROPIC_BASE_URL"
	run(setProvider("bedrock")...)
	run("config", "set", "proxyUrl", "") // a set-up would send the saved one
	if out := run(setupProvider("litellm", "--proxy-key", newKey)...); !strings.Contains(out, setURL) {
		t.Errorf("does not say that the URL is missing:\n%s", out)
	}
	run(setProvider("litellm")...)
	run("config", "set", "provider", "litellm")
	run(setProvider("bedrock")...)
	if out := run(setProvider("litellm")...); !strings.Contains(out, setURL) {
		t.Errorf("does not say that the URL is missing:\n%s", out)
	}

	// With the URL the switch can be finished.
	run("config", "set", "proxyUrl", "http://proxy:4000")
	run(setProvider("bedrock")...)
	run(setProvider("litellm")...)
	if got := env(); got["ANTHROPIC_API_KEY"] != newKey || got["ANTHROPIC_BASE_URL"] == "" || got["CLAUDE_CODE_USE_BEDROCK"] != "" {
		t.Errorf("the switch to LiteLLM is not finished: %v", got)
	}
}

// The worker has no key either when worker.env could not be written.
func TestASwitchThatCannotWriteSaysWhenThereIsNoKey(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write a read-only file")
	}
	for _, args := range [][]string{setProvider("anthropic"), setProvider("anthropic", "--json"), setupProvider("anthropic", "--api-key", "sk-ant-new")} {
		for env, want := range map[string]bool{"CLAUDE_CODE_USE_BEDROCK=1\n": true, "ANTHROPIC_API_KEY=sk-ant-old\n": false} {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, env)
			if err := os.Chmod(path, 0o400); err != nil {
				t.Fatal(err)
			}
			out, stderr, _ := runCmdStderr(t, args...)
			if got := strings.Contains(out+stderr, setAnthropicKey); got != want {
				t.Errorf("%v with %q: says how to set a key = %v, want %v:\n%s%s", args, env, got, want, out, stderr)
			}
		}
	}
}

// A key saved for both providers leaves with every switch: the advice to set
// one must say so, or the user sets the same key again and again.
func TestOneKeyForBothIsSaidNotToLast(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "apiKey": "sk-one", "proxyKey": "sk-one"}, "")
	for range 2 {
		out, err := runCmd(t, setProvider("anthropic")...)
		if err != nil || !strings.Contains(out, "removes it again") {
			t.Errorf("does not say that the key will not last (%v):\n%s", err, out)
		}
		if err := os.WriteFile(path, []byte("ANTHROPIC_API_KEY=sk-one\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
