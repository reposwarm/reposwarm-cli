package commands

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
)

const (
	urlA = "http://a.example:4000"
	urlB = "http://b.example:4000"
)

func anthropicKey(key string) string { return "ANTHROPIC_API_KEY=" + key + "\n" }

func proxyPair(url, key string) string {
	return "ANTHROPIC_BASE_URL=" + url + "\n" + anthropicKey(key)
}

// keepCase is a second 'config provider setup'. The keys and URL are those
// of the config and the worker.
type keepCase struct {
	name       string
	saved      map[string]any
	env        string
	args       []string
	wantSaved  map[string]any // of apiKey, proxyUrl and proxyKey
	wantWorker string
	says       string
}

var keepCases = []keepCase{
	{"anthropic, only a model", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, anthropicKey("ant-saved"),
		setupProvider("anthropic", "--model", "opus"), map[string]any{"apiKey": "ant-saved"}, anthropicKey("ant-saved"), ""},
	{"litellm, only a model", map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "key-a"}, proxyPair(urlA, "key-a"),
		setupProvider("litellm", "--model", "opus"), map[string]any{"proxyUrl": urlA, "proxyKey": "key-a"}, proxyPair(urlA, "key-a"), ""},
	{"litellm, another URL", map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "key-a"}, proxyPair(urlA, "key-a"),
		setupProvider("litellm", "--proxy-url", urlB), map[string]any{"proxyUrl": urlB}, "ANTHROPIC_BASE_URL=" + urlB + "\n", "--proxy-key"},
	{"a key set by hand in the worker stays", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, anthropicKey("ant-hand"),
		setupProvider("anthropic", "--model", "opus"), map[string]any{"apiKey": "ant-saved"}, anthropicKey("ant-hand"), "reposwarm config provider set anthropic"},
}

func keysAndURL(env map[string]string) map[string]string {
	found := map[string]string{}
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"} {
		if value, ok := env[key]; ok {
			found[key] = value
		}
	}
	return found
}

func checkKept(t *testing.T, tc keepCase, env func() map[string]string) {
	t.Helper()
	out, err := runCmd(t, tc.args...)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := keysAndURL(env()), envOf(tc.wantWorker); !maps.Equal(got, want) {
		t.Errorf("worker = %v, want %v\n%s", got, want, out)
	}
	pc := loadTestConfig(t).ProviderConfig
	got := map[string]any{}
	for name, value := range map[string]string{"apiKey": pc.APIKey, "proxyUrl": pc.ProxyURL, "proxyKey": pc.ProxyKey} {
		if value != "" {
			got[name] = value
		}
	}
	if !reflect.DeepEqual(got, tc.wantSaved) {
		t.Errorf("config = %v, want %v", got, tc.wantSaved)
	}
	if !strings.Contains(out, tc.says) {
		t.Errorf("the output lacks %q:\n%s", tc.says, out)
	}
	for _, secret := range []string{"ant-saved", "ant-hand", "ant-shell", "key-a", "key-hand"} {
		if strings.Contains(out, secret) {
			t.Errorf("the output shows %s:\n%s", secret, out)
		}
	}
}

// In a second set-up nothing given means keep, and a key stays with its
// provider and its URL.
func TestProviderSetupKeepsWhatIsNotGiven(t *testing.T) {
	savedA := map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "key-a"}
	keptA := map[string]any{"proxyUrl": urlA, "proxyKey": "key-a"}
	const bedrockEnv = "CLAUDE_CODE_USE_BEDROCK=1\n"
	tests := append([]keepCase{
		{"no key in the worker: the saved one goes there", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, "",
			setupProvider("anthropic"), map[string]any{"apiKey": "ant-saved"}, anthropicKey("ant-saved"), ""},
		{"a proxy's key in the worker makes room for the saved one", map[string]any{"provider": "anthropic", "apiKey": "ant-saved", "proxyKey": "key-a"}, proxyPair(urlA, "key-a"),
			setupProvider("anthropic"), map[string]any{"apiKey": "ant-saved", "proxyKey": "key-a"}, anthropicKey("ant-saved"), ""},
		{"a gateway set by hand stays with its key", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, proxyPair(urlB, "key-hand"),
			setupProvider("anthropic"), map[string]any{"apiKey": "ant-saved"}, proxyPair(urlB, "key-hand"), ""},
		{"the saved key next to a proxy URL that was left", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, proxyPair(urlB, "ant-saved"),
			setupProvider("anthropic"), map[string]any{"apiKey": "ant-saved"}, anthropicKey("ant-saved"), "ANTHROPIC_BASE_URL"},
		{"back to anthropic", map[string]any{"provider": "bedrock", "apiKey": "ant-saved"}, bedrockEnv,
			setupProvider("anthropic"), map[string]any{"apiKey": "ant-saved"}, anthropicKey("ant-saved"), ""},
		{"back to litellm", map[string]any{"provider": "bedrock", "proxyUrl": urlA, "proxyKey": "key-a"}, bedrockEnv,
			setupProvider("litellm"), keptA, proxyPair(urlA, "key-a"), ""},
		{"back to litellm at another URL", map[string]any{"provider": "bedrock", "proxyUrl": urlA, "proxyKey": "key-a"}, bedrockEnv,
			setupProvider("litellm", "--proxy-url", urlB), map[string]any{"proxyUrl": urlB}, "ANTHROPIC_BASE_URL=" + urlB + "\n", "--proxy-key"},
		{"anthropic to litellm", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, anthropicKey("ant-saved"),
			setupProvider("litellm", "--proxy-url", urlB), map[string]any{"apiKey": "ant-saved", "proxyUrl": urlB}, "ANTHROPIC_BASE_URL=" + urlB + "\n", ""},
		{"the same URL again", savedA, proxyPair(urlA, "key-a"),
			setupProvider("litellm", "--proxy-url", urlA), keptA, proxyPair(urlA, "key-a"), ""},
		{"a new key for the saved URL", savedA, proxyPair(urlA, "key-a"),
			setupProvider("litellm", "--proxy-key", "key-new"), map[string]any{"proxyUrl": urlA, "proxyKey": "key-new"}, proxyPair(urlA, "key-new"), ""},
		{"no key any more", savedA, proxyPair(urlA, "key-a"),
			setupProvider("litellm", "--proxy-key", ""), map[string]any{"proxyUrl": urlA}, "ANTHROPIC_BASE_URL=" + urlA + "\n", ""},
		{"a proxy set by hand in the worker stays", savedA, proxyPair(urlB, "key-hand"),
			setupProvider("litellm"), keptA, proxyPair(urlB, "key-hand"), "reposwarm config provider set litellm"},
		{"the URL the worker has already", savedA, proxyPair(urlB, "key-hand"),
			setupProvider("litellm", "--proxy-url", urlB), map[string]any{"proxyUrl": urlB}, proxyPair(urlB, "key-hand"), ""},
		{"the saved URL again, the worker has only the key", savedA, anthropicKey("key-a"),
			setupProvider("litellm", "--proxy-url", urlA), keptA, proxyPair(urlA, "key-a"), ""},
		{"the saved URL again, a key set by hand", savedA, proxyPair(urlA, "key-hand"),
			setupProvider("litellm", "--proxy-url", urlA), keptA, proxyPair(urlA, "key-hand"), "reposwarm config provider set litellm"},
		{"only the config has the new URL", map[string]any{"provider": "litellm", "proxyUrl": urlB, "proxyKey": "key-a"}, proxyPair(urlA, "key-a"),
			setupProvider("litellm", "--proxy-url", urlB), map[string]any{"proxyUrl": urlB}, "ANTHROPIC_BASE_URL=" + urlB + "\n", "--proxy-key"},
		{"one key saved for both", map[string]any{"provider": "anthropic", "apiKey": "key-a", "proxyKey": "key-a"}, anthropicKey("key-a"),
			setupProvider("anthropic"), map[string]any{"apiKey": "key-a", "proxyKey": "key-a"}, "", setAnthropicKey},
		{"a saved proxy key without a URL is not sent", map[string]any{"provider": "bedrock", "proxyKey": "key-a"}, bedrockEnv,
			setupProvider("litellm"), map[string]any{"proxyKey": "key-a"}, "", "--proxy-url"},
	}, keepCases...)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, tc.saved, tc.env)
			checkKept(t, tc, func() map[string]string { return readEnvLines(path) })
		})
	}
}

// Without Docker the API shows no key, only that there is one.
func TestProviderSetupKeepsWhatIsNotGivenBehindTheAPI(t *testing.T) {
	for _, tc := range keepCases {
		t.Run(tc.name, func(t *testing.T) {
			checkKept(t, tc, envStoreAPI(t, tc.saved, tc.env, 0))
		})
	}
	t.Run("a key that cannot be removed gets no other URL", func(t *testing.T) {
		stored := envStoreAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "key-a"}, proxyPair(urlA, "key-a"), 500)
		_, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlB)...)
		if err == nil || !strings.Contains(err.Error(), "reposwarm config worker-env unset ANTHROPIC_API_KEY") {
			t.Errorf("error = %v, want one that says how to remove the key", err)
		}
		if got, want := keysAndURL(stored()), envOf(proxyPair(urlA, "key-a")); !maps.Equal(got, want) {
			t.Errorf("worker = %v, want %v", got, want)
		}
	})
}

// A proxy key whose URL was refused would go to Anthropic.
func TestProviderSetupSendsNoProxyKeyWithoutItsURL(t *testing.T) {
	envStoreAPI(t, map[string]any{"provider": "litellm"}, "", refusePuts)
	_, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlA, "--proxy-key", "key-new")...)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_BASE_URL:") || strings.Contains(err.Error(), "ANTHROPIC_API_KEY:") {
		t.Errorf("error = %v, want the URL refused and the key not tried", err)
	}
}

// Without Docker, what a second set-up sends and whether the key in the worker
// goes first. The API shows a key as "***", and a URL with a password too.
func TestKeySetupBehindTheAPI(t *testing.T) {
	const (
		secretURL = "http://user:pw@a.example:4000"
		masked    = "http...4000"
		hidden    = "***"
	)
	const saved, both = "ant-saved", "ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY"
	tests := []struct {
		name       string
		provider   config.Provider
		saved      config.ProviderConfig
		worker     string
		unreadable bool
		url, key   string // given now
		noKey      bool   // --proxy-key ""
		wantSent   string
		wantRemove bool
		says       string
	}{
		{name: "anthropic, a gateway URL in the worker", provider: "anthropic", saved: config.ProviderConfig{APIKey: saved}, worker: proxyPair(urlB, hidden), says: "worker-env unset ANTHROPIC_BASE_URL"},
		{name: "anthropic, a gateway URL and no key", provider: "anthropic", saved: config.ProviderConfig{APIKey: saved}, worker: "ANTHROPIC_BASE_URL=" + urlB, says: "worker-env unset ANTHROPIC_BASE_URL"},
		{name: "anthropic, a new key and a gateway URL", provider: "anthropic", worker: proxyPair(urlB, hidden), key: "ant-new", says: "worker-env unset ANTHROPIC_BASE_URL"},
		{name: "anthropic, a new key", provider: "anthropic", saved: config.ProviderConfig{APIKey: saved}, worker: anthropicKey(hidden), key: "ant-new", wantSent: "ANTHROPIC_API_KEY"},
		{name: "anthropic, the worker cannot be read", provider: "anthropic", saved: config.ProviderConfig{APIKey: saved}, unreadable: true},
		{name: "litellm, the worker cannot be read", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, unreadable: true, says: "neither was sent"},
		{name: "a new URL, the worker cannot be read", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, unreadable: true, url: urlB, says: "no longer saved"},
		{name: "an Anthropic key and a saved URL without a key", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA}, worker: anthropicKey(hidden), says: "worker-env unset ANTHROPIC_API_KEY"},
		{name: "an Anthropic key and a saved proxy", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, worker: anthropicKey(hidden), wantSent: both, wantRemove: true},
		{name: "another URL in the worker, no key saved", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA}, worker: proxyPair(urlB, hidden), says: "worker-env unset ANTHROPIC_API_KEY"},
		{name: "another URL in the worker, no key there", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, worker: "ANTHROPIC_BASE_URL=" + urlB, says: "not the saved one"},
		{name: "a hidden URL that can be the saved one", provider: "litellm", saved: config.ProviderConfig{ProxyURL: secretURL}, worker: proxyPair(masked, hidden), url: secretURL, says: "worker-env unset ANTHROPIC_API_KEY"},
		{name: "a hidden URL that cannot be the saved one", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA}, worker: proxyPair(masked, hidden), url: urlA, wantSent: "ANTHROPIC_BASE_URL", wantRemove: true},
		{name: "a new URL with a password", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA}, worker: proxyPair(masked, hidden), url: secretURL, wantSent: "ANTHROPIC_BASE_URL", wantRemove: true},
		{name: "a new URL and key", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, worker: proxyPair(urlA, hidden), url: urlB, key: "key-b", wantSent: both, wantRemove: true},
		{name: "a new key", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, worker: proxyPair(urlA, hidden), key: "key-new", wantSent: both},
		{name: "no key any more", provider: "litellm", saved: config.ProviderConfig{ProxyURL: urlA, ProxyKey: "key-a"}, worker: proxyPair(urlA, hidden), noKey: true, wantSent: "ANTHROPIC_BASE_URL", wantRemove: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pc := tc.saved
			pc.Provider = tc.provider
			k := keySetup{provider: tc.provider, sameAsOld: true, saved: pc, urlGiven: tc.url != "", keyGiven: tc.key != "" || tc.noKey}
			client := envAPI(t, tc.worker, tc.unreadable)
			var vars map[string]string
			var remove bool
			output.InitFormatter(false)
			var err error
			stdout, stderr, _ := captureStd(t, func() {
				apiKey, proxyKey := "", tc.key
				if tc.provider == config.ProviderAnthropic {
					apiKey, proxyKey = tc.key, ""
				}
				if err = k.apply(&pc, apiKey, tc.url, proxyKey); err != nil {
					return
				}
				vars = keysAndURL(config.WorkerEnvVars(&pc, "sonnet"))
				remove, err = k.fitWorker(&pc, vars, client)
				k.say(pc)
			})
			if err != nil {
				t.Fatal(err)
			}
			out := stdout + stderr
			if got := strings.Join(sendOrder(vars), " and "); got != tc.wantSent {
				t.Errorf("sends %q, want %q", got, tc.wantSent)
			}
			if remove != tc.wantRemove {
				t.Errorf("removes the worker's key = %v, want %v", remove, tc.wantRemove)
			}
			if !strings.Contains(out, tc.says) {
				t.Errorf("the output lacks %q:\n%s", tc.says, out)
			}
		})
	}
}

// envAPI is an API whose worker has env. The values are shown as they are.
func envAPI(t *testing.T, env string, refuses bool) *api.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuses {
			w.WriteHeader(500)
			return
		}
		var entries []map[string]any
		for key, value := range envOf(env) {
			entries = append(entries, map[string]any{"key": key, "value": value, "source": ".env", "set": true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"entries": entries}})
	}))
	t.Cleanup(srv.Close)
	return api.New(srv.URL, "tok")
}

// The new key can belong to either URL, so the user has to say.
func TestProviderSetupAsksWhichURLANewKeyIsFor(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "key-a"}, proxyPair(urlB, "key-hand"))
	configPath, _ := config.ConfigPath()
	before, _ := os.ReadFile(configPath)
	_, err := runCmd(t, setupProvider("litellm", "--proxy-key", "key-new")...)
	if err == nil || !strings.Contains(err.Error(), "--proxy-url") {
		t.Errorf("error = %v, want one that asks for --proxy-url", err)
	}
	if after, _ := os.ReadFile(configPath); string(after) != string(before) {
		t.Errorf("the config changed:\n%s", after)
	}
	if got, want := keysAndURL(readEnvLines(path)), envOf(proxyPair(urlB, "key-hand")); !maps.Equal(got, want) {
		t.Errorf("worker = %v, want %v", got, want)
	}
}

// A key in the shell is used when none is saved. It does not replace a saved one.
func TestProviderSetupAndAKeyInTheShell(t *testing.T) {
	for _, tc := range []keepCase{
		{"none saved", map[string]any{"provider": "anthropic"}, "", setupProvider("anthropic"), map[string]any{"apiKey": "ant-shell"}, anthropicKey("ant-shell"), ""},
		{"another one saved", map[string]any{"provider": "anthropic", "apiKey": "ant-saved"}, anthropicKey("ant-saved"),
			setupProvider("anthropic"), map[string]any{"apiKey": "ant-saved"}, anthropicKey("ant-saved"), `--api-key "$ANTHROPIC_API_KEY"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, tc.saved, tc.env)
			t.Setenv("ANTHROPIC_API_KEY", "ant-shell")
			checkKept(t, tc, func() map[string]string { return readEnvLines(path) })
		})
	}
}

func TestProviderSetupKeepsTheModel(t *testing.T) {
	const sonnet, opus = "us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"
	tests := []struct {
		name, saved string
		chosen      bool
		provider    string
		want        string
		wantChosen  bool
	}{
		{"a chosen one", opus, true, "bedrock", opus, true},
		{"one with no alias", "arn:aws:bedrock:us-east-1:1:inference-profile/x", true, "bedrock", "arn:aws:bedrock:us-east-1:1:inference-profile/x", true},
		{"one that a release chose", "us.anthropic.claude-sonnet-4-6", false, "bedrock", sonnet, false},
		{"its alias", "opus", true, "bedrock", opus, true},
		{"another provider names it in its own way", opus, true, "anthropic", "claude-opus-5-5", true},
		{"another provider cannot use it", "arn:aws:bedrock:us-east-1:1:inference-profile/x", true, "anthropic", "claude-sonnet-5-5", false},
		{"LiteLLM's name for one", "openai/gpt-4o", true, "bedrock", sonnet, false},
		{"another name of a LiteLLM model", "my-gateway-model", true, "bedrock", sonnet, false},
		{"a retired one", "claude-sonnet-4-20250514", true, "bedrock", sonnet, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "")
			cfg := loadTestConfig(t)
			cfg.DefaultModel, cfg.ModelChosen = tc.saved, tc.chosen
			if err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			out, err := runCmd(t, setupProvider(tc.provider)...)
			if err != nil {
				t.Fatal(err)
			}
			if gone := tc.chosen && !tc.wantChosen && config.RetiredModelReason(tc.saved) == ""; strings.Contains(out, "The saved model "+tc.saved) != gone {
				t.Errorf("says that the model is gone = %v, want %v:\n%s", !gone, gone, out)
			}
			cfg = loadTestConfig(t)
			if cfg.DefaultModel != tc.want || cfg.ModelChosen != tc.wantChosen {
				t.Errorf("model = %q, chosen %v; want %q, %v", cfg.DefaultModel, cfg.ModelChosen, tc.want, tc.wantChosen)
			}
			if got := readEnvLines(path)["ANTHROPIC_MODEL"]; got != tc.want {
				t.Errorf("ANTHROPIC_MODEL in the worker = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProviderSetupKeepsThePins(t *testing.T) {
	const good, bad, hand = "us.anthropic.claude-opus-4-6-v1", "claude-sonnet-5-5", "us.anthropic.claude-sonnet-4-6"
	tests := []struct {
		name  string
		args  []string
		want  map[string]string
		lines map[string]string
	}{
		{"nothing given", setupProvider("bedrock"), map[string]string{"opus": good}, map[string]string{opusLine: hand}},
		{"a model by its alias", setupProvider("bedrock", "--model", "opus"), map[string]string{"opus": good}, map[string]string{opusLine: hand}},
		{"--pin=false", setupProvider("bedrock", "--pin=false"), nil, map[string]string{opusLine: hand}},
		{"another provider", setupProvider("anthropic", "--api-key", "k"), nil, map[string]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "modelPins": map[string]string{"opus": good, "sonnet": bad}},
				opusLine+"="+hand+"\n"+sonnetLine+"="+bad+"\n")
			if _, err := runCmd(t, tc.args...); err != nil {
				t.Fatal(err)
			}
			cfg := loadTestConfig(t)
			if got := cfg.ProviderConfig.ModelPins; !maps.Equal(got, tc.want) {
				t.Errorf("pins = %v, want %v", got, tc.want)
			}
			if got := pinLines(t, path); !maps.Equal(got, tc.lines) {
				t.Errorf("pin lines = %v, want %v", got, tc.lines)
			}
			if tc.name == "a model by its alias" && cfg.DefaultModel != good {
				t.Errorf("model = %q, want the pinned one", cfg.DefaultModel)
			}
		})
	}
}

// Enter keeps every saved answer.
func TestProviderWizardEnterKeepsWhatIsSaved(t *testing.T) {
	for _, saved := range []map[string]any{
		{"provider": "anthropic", "apiKey": "ant-saved"},
		{"provider": "litellm", "proxyUrl": "http://user:secretpw@a.example:4000", "proxyKey": "key-a"},
		{"provider": "bedrock", "bedrockAuth": "access-keys", "awsRegion": "eu-west-1", "modelPins": map[string]any{"opus": "us.anthropic.claude-opus-4-6-v1"}},
	} {
		t.Run(saved["provider"].(string), func(t *testing.T) {
			dockerInstallWithEnv(t, saved, "")
			if _, err := runCmd(t, "config", "model", "set", "opus"); err != nil {
				t.Fatal(err)
			}
			path, _ := config.ConfigPath()
			before := readConfigFile(t, path)
			atATerminal(t)
			stdinFrom(t, "\n\n\n\n\n\n")

			out, err := runCmd(t, "config", "provider", "setup")

			if err != nil {
				t.Fatal(err)
			}
			if after := readConfigFile(t, path); !reflect.DeepEqual(after, before) {
				t.Errorf("config = %v\nwant %v", after, before)
			}
			for _, secret := range []string{"ant-saved", "key-a", "secretpw"} {
				if strings.Contains(out, secret) {
					t.Errorf("the output shows %s:\n%s", secret, out)
				}
			}
		})
	}
}

// A new URL typed in the wizard does not get the saved key.
func TestProviderWizardOffersNoKeyForAnotherURL(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "key-a"}, proxyPair(urlA, "key-a"))
	atATerminal(t)
	stdinFrom(t, "\n"+urlB+"\n\n\n\n")
	out, err := runCmd(t, "config", "provider", "setup")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "key (blank if none)") {
		t.Errorf("the wizard offers the saved key for another URL:\n%s", out)
	}
	if got := loadTestConfig(t).ProviderConfig; got.ProxyURL != urlB || got.ProxyKey != "" {
		t.Errorf("config = %q with key %q, want %s with none", got.ProxyURL, got.ProxyKey, urlB)
	}
	if got := keysAndURL(readEnvLines(path)); got["ANTHROPIC_BASE_URL"] != urlB || got["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("worker = %v, want %s with no key", got, urlB)
	}
}

// Ctrl-D at any question stops the wizard before anything changes.
func TestProviderWizardStopsAtTheEndOfTheInput(t *testing.T) {
	for _, typed := range []string{"", "9\n", "\n", "2\n", "2\n\n2\nAKNEW\n", "3\n", "1\n\n", "1\nnew-key\nopus\n"} {
		t.Run(typed, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair)
			configPath, _ := config.ConfigPath()
			before, _ := os.ReadFile(configPath)
			atATerminal(t)
			stdinFrom(t, typed)

			_, err := runCmd(t, "config", "provider", "setup")

			if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
				t.Errorf("error = %v, want one that says nothing was changed", err)
			}
			if after, _ := os.ReadFile(configPath); string(after) != string(before) {
				t.Errorf("the config changed:\n%s", after)
			}
			if after, _ := os.ReadFile(path); string(after) != oldPair {
				t.Errorf("worker.env changed:\n%s", after)
			}
		})
	}
}

// A saved key was not typed now, so the output must not show it.
func TestProviderSetupJSONHidesASavedKey(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{"provider": "litellm", "proxyUrl": "http://user:secretpw@a.example", "proxyKey": "saved-key-a"}, "")
	out, err := runCmd(t, append(setupProvider("litellm"), "--json")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "saved-key-a") || strings.Contains(out, "secretpw") {
		t.Errorf("the output shows the saved key or the password:\n%s", out)
	}
	if !strings.Contains(out, "ANTHROPIC_API_KEY") {
		t.Errorf("the output does not name the key it sent:\n%s", out)
	}
}

func readConfigFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	return values
}
