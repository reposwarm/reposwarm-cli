package commands

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

const secretURL = "http://user:pwd12345@c.example:4000"

// ownerOf is the URL that each key of these tests belongs to, "" for Anthropic.
var ownerOf = map[string]string{
	"sk-ant-saved": "", "sk-ant-typed": "", "sk-ant-hand": "",
	"sk-proxy-a": urlA, "sk-proxy-a2": urlA, "sk-proxy-b": urlB, "sk-proxy-c": secretURL,
}

// workerAPI is the API of an install without Docker. It masks as reposwarm-api
// does: every key, and a URL that holds a password. refuse holds requests such
// as "GET" or "PUT ANTHROPIC_API_KEY" that it answers with 500.
type workerAPI struct {
	env     map[string]string
	refuse  []string
	deleted []string
	atWrong []string // keys that the worker had with a URL that is not theirs
}

func (a *workerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/workers/worker-1/env/")
	if slices.Contains(a.refuse, r.Method) || slices.Contains(a.refuse, r.Method+" "+name) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"stub refused"}`))
		return
	}
	var data any = map[string]any{}
	switch r.Method {
	case http.MethodPut:
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		a.env[name] = body["value"]
		if name == "ANTHROPIC_API_KEY" {
			a.checkPair()
		}
	case http.MethodDelete:
		delete(a.env, name)
		a.deleted = append(a.deleted, name)
	case http.MethodPost: // the inference check uses the pair
		a.checkPair()
		data = map[string]any{"success": true}
	default:
		entries := []map[string]any{}
		for key, value := range a.env {
			if strings.Contains(key, "KEY") || strings.Contains(value, "@") || r.URL.Query().Get("reveal") != "true" {
				value = maskedByAPI(value)
			}
			entries = append(entries, map[string]any{"key": key, "value": value, "source": ".env", "set": true})
		}
		data = map[string]any{"entries": entries}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func maskedByAPI(value string) string {
	if len(value) > 8 {
		return value[:4] + "..." + value[len(value)-4:]
	}
	return "***"
}

func (a *workerAPI) checkPair() {
	key, url := a.env["ANTHROPIC_API_KEY"], a.env["ANTHROPIC_BASE_URL"]
	if owner := ownerOf[key]; key != "" && url != "" && owner != url {
		a.atWrong = append(a.atWrong, key+" at "+url)
	}
}

func startWorkerAPI(t *testing.T, saved map[string]any, env string) *workerAPI {
	t.Helper()
	a := &workerAPI{env: envOf(env)}
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{"apiUrl": srv.URL, "apiToken": "tok", "installDir": t.TempDir(), "providerConfig": saved})
	return a
}

func (a *workerAPI) want(t *testing.T, out, env string) {
	t.Helper()
	a.checkPair()
	if len(a.atWrong) > 0 {
		t.Errorf("keys at a wrong URL: %v\n%s", a.atWrong, out)
	}
	if got, want := keysAndURL(a.env), envOf(env); !maps.Equal(got, want) {
		t.Errorf("worker = %v, want %v\n%s", got, want, out)
	}
}

// runPrinted runs the commands that out prints on lines of their own.
func runPrinted(t *testing.T, out string) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		_, command, found := strings.Cut(line, "  reposwarm ")
		if !found {
			continue
		}
		command = strings.Replace(command, "<your Anthropic key>", "sk-ant-typed", 1)
		if printed, err := runCmd(t, strings.Fields(command)...); err != nil {
			t.Errorf("%q: %v\n%s", command, err, printed)
		}
	}
}

// Back to Anthropic while the worker still has the proxy: its key stays here
// until the URL is gone, and the printed commands finish the switch.
func TestNoAnthropicKeyNextToAProxyURL(t *testing.T) {
	proxyThenAnthropic := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	noKey := map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	tests := []struct {
		name  string
		saved map[string]any
		args  []string
		typed string // in the wizard
		after string
	}{
		{"setup", proxyThenAnthropic, setupProvider("anthropic"), "", "sk-ant-saved"},
		{"setup --json", proxyThenAnthropic, append(setupProvider("anthropic"), "--json"), "", "sk-ant-saved"},
		{"setup --for-agent", proxyThenAnthropic, []string{"config", "provider", "setup", "--for-agent", "--provider", "anthropic"}, "", "sk-ant-saved"},
		{"the wizard", proxyThenAnthropic, []string{"config", "provider", "setup"}, "1\n\n\n\n", "sk-ant-saved"},
		{"a typed key", proxyThenAnthropic, setupProvider("anthropic", "--api-key", "sk-ant-typed"), "", "sk-ant-typed"},
		{"provider set", proxyThenAnthropic, setProvider("anthropic"), "", "sk-ant-saved"},
		{"no Anthropic key, setup", noKey, setupProvider("anthropic"), "", "sk-ant-typed"},
		{"no Anthropic key, provider set", noKey, setProvider("anthropic"), "", "sk-ant-typed"},
		{"no Anthropic key and no switch", map[string]any{"provider": "anthropic"}, setupProvider("anthropic"), "", "sk-ant-typed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := startWorkerAPI(t, tc.saved, proxyPair(urlA, "sk-proxy-a"))
			if tc.typed != "" {
				atATerminal(t)
				stdinFrom(t, tc.typed)
			}
			out, stderr, err := runCmdStderr(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			out += stderr
			a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
			if len(a.deleted) > 0 {
				t.Errorf("the switch deleted %v", a.deleted)
			}
			runPrinted(t, out)
			a.want(t, out, anthropicKey(tc.after))
		})
	}
}

// Anthropic's own address is no proxy.
func TestAnAnthropicKeyGoesToAnthropicsOwnURL(t *testing.T) {
	const own = "https://api.anthropic.com"
	for _, args := range [][]string{setupProvider("anthropic", "--api-key", "sk-ant-typed"), setProvider("anthropic")} {
		a := startWorkerAPI(t, map[string]any{"provider": "bedrock", "apiKey": "sk-ant-typed"}, "ANTHROPIC_BASE_URL="+own+"\n")
		out, err := runCmd(t, args...)
		if err != nil || a.env["ANTHROPIC_API_KEY"] != "sk-ant-typed" {
			t.Errorf("%v: worker = %v (%v)\n%s", args, a.env, err, out)
		}
	}
	const amazon = "ANTHROPIC_BASE_URL=https://bedrock-runtime.us-east-1.amazonaws.com\n"
	a := startWorkerAPI(t, map[string]any{"provider": "bedrock"}, amazon)
	out, err := runCmd(t, setupProvider("anthropic", "--api-key", "sk-ant-typed")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, amazon)
}

// The URL of a worker that cannot be read is unknown, so nothing goes next to it.
func TestNoKeyForAWorkerThatCannotBeRead(t *testing.T) {
	saved := map[string]any{"provider": "anthropic", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	for _, args := range [][]string{
		setupProvider("anthropic", "--api-key", "sk-ant-typed"),
		setProvider("anthropic"),
		setupProvider("litellm", "--proxy-key", "sk-proxy-a2"),
		setupProvider("litellm", "--proxy-url", urlA),
		setProvider("litellm"),
	} {
		t.Run(strings.Join(args[1:], " "), func(t *testing.T) {
			a := startWorkerAPI(t, saved, proxyPair(urlB, "sk-proxy-b"))
			a.refuse = []string{"GET"}
			out, err := runCmd(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			a.want(t, out, proxyPair(urlB, "sk-proxy-b"))
			if !strings.Contains(out, "neither was sent") {
				t.Errorf("does not say that no key was sent:\n%s", out)
			}
		})
	}
}

// What somebody set by hand in the worker is not replaced without a word.
func TestHandSetValuesBehindTheAPI(t *testing.T) {
	t.Run("a hidden URL and a new key", func(t *testing.T) {
		a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(secretURL, "sk-proxy-c"))
		_, err := runCmd(t, setupProvider("litellm", "--proxy-key", "sk-proxy-a2")...)
		if err == nil || !strings.Contains(err.Error(), "--proxy-url") {
			t.Errorf("error = %v, want one that asks for --proxy-url", err)
		}
		a.want(t, "", proxyPair(secretURL, "sk-proxy-c"))
		if got := loadTestConfig(t).ProviderConfig.ProxyKey; got != "sk-proxy-a" {
			t.Errorf("the config changed: proxy key %q", got)
		}
	})
	t.Run("an Anthropic key, over a switch", func(t *testing.T) {
		a := startWorkerAPI(t, map[string]any{"provider": "bedrock", "apiKey": "sk-ant-saved"}, anthropicKey("sk-ant-hand"))
		out, err := runCmd(t, setupProvider("anthropic")...)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, out, anthropicKey("sk-ant-hand"))
		if !strings.Contains(out, "keeps its own ANTHROPIC_API_KEY") {
			t.Errorf("does not name the key:\n%s", out)
		}
		runPrinted(t, out)
		a.want(t, out, anthropicKey("sk-ant-saved"))
	})
	t.Run("a key that a switch replaces is named", func(t *testing.T) {
		a := startWorkerAPI(t, map[string]any{"provider": "anthropic", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, anthropicKey("sk-ant-hand"))
		out, err := runCmd(t, setupProvider("litellm")...)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
		if !strings.Contains(out, "replaces the ANTHROPIC_API_KEY") {
			t.Errorf("does not name the key:\n%s", out)
		}
	})
}

// A proxy URL with no key of its own would get the Anthropic key of the worker.
func TestNoProxyURLNextToAnAnthropicKey(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "anthropic", "apiKey": "sk-ant-saved"}, anthropicKey("sk-ant-saved"))
	out, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlA)...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, anthropicKey("sk-ant-saved"))
	runPrinted(t, out)
	a.want(t, out, "ANTHROPIC_BASE_URL="+urlA+"\n")
}

// A key that is refused after its URL was taken: the URL goes back, so the old
// key is not left next to it. The printed retry then makes the right pair.
func TestARefusedProxyKeyLeavesNoWrongPair(t *testing.T) {
	saved := map[string]any{"provider": "anthropic", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	for _, before := range []string{anthropicKey("sk-ant-saved"), proxyPair(urlB, "sk-proxy-b")} {
		a := startWorkerAPI(t, saved, before)
		a.refuse = []string{"PUT ANTHROPIC_API_KEY"}
		var retry string
		for range 2 { // the retry can be refused too
			args := setupProvider("litellm", "--proxy-url", urlA)
			if retry != "" {
				args = strings.Fields(retry)
			}
			out, err := runCmd(t, args...)
			if err == nil {
				t.Fatalf("no error:\n%s", out)
			}
			if a.checkPair(); len(a.atWrong) > 0 {
				t.Fatalf("keys at a wrong URL: %v\n%v", a.atWrong, err)
			}
			if retry == "" && !maps.Equal(keysAndURL(a.env), envOf(before)) {
				t.Errorf("worker = %v, want it as it was", a.env)
			}
			_, retry, _ = strings.Cut(err.Error(), "Retry: reposwarm ")
		}
		a.refuse = nil
		out, err := runCmd(t, strings.Fields(retry)...)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
	}

	t.Run("the URL cannot go back", func(t *testing.T) {
		a := startWorkerAPI(t, saved, anthropicKey("sk-ant-saved"))
		a.refuse = []string{"PUT ANTHROPIC_API_KEY", "DELETE"}
		for _, args := range [][]string{setupProvider("litellm"), setProvider("litellm", "--check")} {
			if _, _ = runCmd(t, args...); len(a.atWrong) > 0 {
				t.Fatalf("%v: the inference check used %v", args, a.atWrong)
			}
			a.env = envOf(anthropicKey("sk-ant-saved"))
		}
		if _, err := runCmd(t, "config", "set", "provider", "anthropic"); err != nil {
			t.Fatal(err)
		}
		_, err := runCmd(t, setupProvider("litellm")...)
		if err == nil || !strings.Contains(err.Error(), "before a retry, run: reposwarm config worker-env unset ANTHROPIC_API_KEY") {
			t.Errorf("error = %v, want one that says how to remove the old key", err)
		}
	})
}

// A refused key is told, also by the command that the output prints as the cure,
// and neither the old proxy key nor the new URL is left where it does harm.
func TestProviderSetTellsARefusedKey(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	t.Run("the API hides the old URL", func(t *testing.T) {
		a := startWorkerAPI(t, saved, proxyPair(secretURL, "sk-proxy-c"))
		a.refuse = []string{"PUT ANTHROPIC_API_KEY"}
		out, err := runCmd(t, setProvider("litellm", "--check")...)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, out, "ANTHROPIC_BASE_URL="+urlA+"\n")
		if !strings.Contains(out, "Could not set worker env ANTHROPIC_API_KEY") {
			t.Errorf("does not say that the key was refused:\n%s", out)
		}
	})
	t.Run("anthropic, after the URL is gone", func(t *testing.T) {
		saved := maps.Clone(saved)
		saved["provider"] = "anthropic"
		a := startWorkerAPI(t, saved, anthropicKey("sk-proxy-a"))
		a.refuse = []string{"PUT ANTHROPIC_API_KEY"}
		out, err := runCmd(t, setProvider("anthropic")...)
		if err != nil || !strings.Contains(out, "may be a LiteLLM proxy's key") {
			t.Errorf("does not say whose key is left (%v):\n%s", err, out)
		}
	})
}

// Anthropic's own address in the worker is no proxy that a switch has to keep.
func TestASwitchToLiteLLMReplacesAnthropicsOwnURL(t *testing.T) {
	saved := map[string]any{"provider": "anthropic", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	for _, args := range [][]string{setupProvider("litellm"), setupProvider("litellm", "--proxy-key", "sk-proxy-a")} {
		a := startWorkerAPI(t, saved, proxyPair("https://api.anthropic.com", "sk-ant-saved"))
		out, err := runCmd(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
	}
}

func TestTheRetryRepeatsThatThereIsNoKey(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA}, "")
	a.refuse = []string{"PUT"}
	_, err := runCmd(t, setupProvider("litellm", "--proxy-key", "")...)
	if err == nil || !strings.Contains(err.Error(), "--proxy-key ''") {
		t.Errorf("error = %v, want a retry with --proxy-key ''", err)
	}
}

// A key that only the shell has is not saved by 'provider set', so the printed
// commands must not count on it.
func TestProviderSetWithAKeyInTheShellCanBeFinishedElsewhere(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(urlA, "sk-proxy-a"))
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-saved")
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
	t.Setenv("ANTHROPIC_API_KEY", "")
	runPrinted(t, out)
	a.want(t, out, anthropicKey("sk-ant-typed"))

	// Nor may they send a key to a URL that could not be seen.
	a = startWorkerAPI(t, map[string]any{"provider": "litellm"}, proxyPair(urlA, "sk-proxy-a"))
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-saved")
	a.refuse = []string{"GET"}
	if out, err = runCmd(t, setProvider("anthropic")...); err != nil {
		t.Fatal(err)
	}
	a.refuse = nil
	runPrinted(t, out)
	a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
}

// A check of the old URL and key says nothing about the new provider.
func TestNoInferenceCheckWhenTheKeyWasHeldBack(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	for _, args := range [][]string{append(setupProvider("anthropic"), "--json"), setProvider("anthropic", "--check", "--json")} {
		startWorkerAPI(t, saved, proxyPair(urlA, "sk-proxy-a"))
		out, stderr, err := runCmdStderr(t, args...)
		var result map[string]any
		if err != nil || json.Unmarshal([]byte(out), &result) != nil {
			t.Fatalf("%v: %v, no JSON in %q", args, err, out)
		}
		if result["inferenceCheck"] == true || !strings.Contains(stderr, "Inference check skipped") {
			t.Errorf("%v: %s\n%s", args, out, stderr)
		}
	}
}

func TestTheRetryHasNoBrokenURL(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm"}, "")
	a.refuse = []string{"PUT"}
	_, err := runCmd(t, setupProvider("litellm", "--proxy-url", secretURL)...)
	if err == nil || strings.Contains(err.Error(), "pwd12345") || !strings.Contains(err.Error(), "--proxy-url <http://user:xxxxx@") {
		t.Errorf("error = %v, want a retry that asks for the URL", err)
	}
}
