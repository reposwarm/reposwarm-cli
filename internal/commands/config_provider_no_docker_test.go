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
	env      map[string]string
	refuse   []string
	hidesAll bool // also what is no secret
	deleted  []string
	atWrong  []string // keys that the worker had with a URL that is not theirs
	between  []string // the same, after a request that removed one of the two
	checked  []string // keys that the inference check used, each with its URL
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
		if name == "ANTHROPIC_API_KEY" || name == "ANTHROPIC_BASE_URL" {
			a.checkPair()
		}
	case http.MethodDelete:
		delete(a.env, name)
		a.deleted = append(a.deleted, name)
		if wrong := wrongPair(a.env); wrong != "" {
			a.between = append(a.between, wrong)
		}
	case http.MethodPost: // the inference check uses the pair, or Bedrock
		if a.env["CLAUDE_CODE_USE_BEDROCK"] != "1" {
			a.checkPair()
			a.checked = append(a.checked, a.env["ANTHROPIC_API_KEY"]+" at "+a.env["ANTHROPIC_BASE_URL"])
		}
		data = map[string]any{"success": true}
	default:
		entries := []map[string]any{}
		for key, value := range a.env {
			if a.hidesAll || strings.Contains(key, "KEY") || strings.Contains(value, "@") || r.URL.Query().Get("reveal") != "true" {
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
	if wrong := wrongPair(a.env); wrong != "" {
		a.atWrong = append(a.atWrong, wrong)
	}
}

// wrongPair returns the worker's key and URL when the key is not for that URL.
// With no URL it goes to Anthropic, so there a proxy key is wrong.
func wrongPair(env map[string]string) string {
	key, url := env["ANTHROPIC_API_KEY"], env["ANTHROPIC_BASE_URL"]
	if key == "" || ownerOf[key] == strings.TrimPrefix(url, "https://api.anthropic.com") {
		return ""
	}
	return key + " at " + url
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

// Back to Anthropic while the worker has the saved proxy: one command, and no key
// meets the wrong company on the way.
func TestBackToAnthropicWithOneCommand(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	noKey := map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	secret := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": secretURL, "proxyKey": "sk-proxy-c"}
	onlyURL := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA}
	tests := []struct {
		name   string
		saved  map[string]any
		worker string
		args   []string
		typed  string // in the wizard
		after  string // "" for no key
	}{
		{"setup", saved, proxyPair(urlA, "sk-proxy-a"), setupProvider("anthropic"), "", "sk-ant-saved"},
		{"setup --json", saved, proxyPair(urlA, "sk-proxy-a"), append(setupProvider("anthropic"), "--json"), "", "sk-ant-saved"},
		{"setup --for-agent", saved, proxyPair(urlA, "sk-proxy-a"), []string{"config", "provider", "setup", "--for-agent", "--provider", "anthropic"}, "", "sk-ant-saved"},
		{"the wizard", saved, proxyPair(urlA, "sk-proxy-a"), []string{"config", "provider", "setup"}, "1\n\n\n\n", "sk-ant-saved"},
		{"a typed key", saved, proxyPair(urlA, "sk-proxy-a"), setupProvider("anthropic", "--api-key", "sk-ant-typed"), "", "sk-ant-typed"},
		{"provider set", saved, proxyPair(urlA, "sk-proxy-a"), setProvider("anthropic", "--check"), "", "sk-ant-saved"},
		{"the API hides the URL", secret, proxyPair(secretURL, "sk-proxy-c"), setupProvider("anthropic"), "", "sk-ant-saved"},
		{"a quoted key", saved, proxyPair(urlA, `"sk-proxy-a"`), setupProvider("anthropic"), "", "sk-ant-saved"},
		{"the proxy needs no key", onlyURL, "ANTHROPIC_BASE_URL=" + urlA + "\n", setupProvider("anthropic"), "", "sk-ant-saved"},
		{"only the proxy key is left", saved, anthropicKey("sk-proxy-a"), setupProvider("anthropic"), "", "sk-ant-saved"},
		{"no Anthropic key, setup", noKey, proxyPair(urlA, "sk-proxy-a"), setupProvider("anthropic"), "", ""},
		{"no Anthropic key, provider set", noKey, proxyPair(urlA, "sk-proxy-a"), setProvider("anthropic", "--check"), "", ""},
		{"no Anthropic key, only the proxy key is left", noKey, anthropicKey("sk-proxy-a"), setupProvider("anthropic"), "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := startWorkerAPI(t, tc.saved, tc.worker)
			if tc.typed != "" {
				atATerminal(t)
				stdinFrom(t, tc.typed)
			}
			out, stderr, err := runCmdStderr(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			out += stderr
			if tc.after == "" {
				a.want(t, out, "")
				if !strings.Contains(out, setAnthropicKey) {
					t.Errorf("does not say how to set a key:\n%s", out)
				}
			} else {
				a.want(t, out, anthropicKey(tc.after))
			}
			if len(a.between) > 0 {
				t.Errorf("on the way the worker had %v", a.between)
			}
			for _, name := range slices.Sorted(maps.Keys(envOf(tc.worker))) {
				if !strings.Contains(out, name) {
					t.Errorf("does not name %s, which left the worker:\n%s", name, out)
				}
			}
		})
	}
}

// The ways back that the second review tried, from two ordinary set-ups. All end
// with the right key, and no step shows a key to the wrong company.
func TestEveryWayBackToAnthropicEndsWithTheRightKey(t *testing.T) {
	const wizard = "the wizard"
	unset := []string{"config", "worker-env", "unset", "ANTHROPIC_BASE_URL"}
	setup, set := setupProvider("anthropic"), setProvider("anthropic")
	for _, tc := range []struct {
		name, shell string
		steps       [][]string
		want        string
	}{
		{"setup, URL, provider set", "", [][]string{setup, unset, set}, "sk-ant-saved"},
		{"URL, setup", "", [][]string{unset, setup}, "sk-ant-saved"},
		{"URL, setup, the key in the shell", "sk-ant-saved", [][]string{unset, setup}, "sk-ant-saved"},
		{"URL, the wizard", "", [][]string{unset, {wizard}}, "sk-ant-saved"},
		{"URL, provider set", "", [][]string{unset, setProvider("anthropic", "--check")}, "sk-ant-saved"},
		{"setup, URL, setup", "", [][]string{setup, unset, setup}, "sk-ant-saved"},
		{"setup, URL, setup, the key in the shell", "sk-ant-saved", [][]string{setup, unset, setup}, "sk-ant-saved"},
		{"setup, URL, setup with a typed key", "", [][]string{setup, unset, setupProvider("anthropic", "--api-key", "sk-ant-typed")}, "sk-ant-typed"},
		{"provider set, URL, setup with a model", "", [][]string{set, unset, setupProvider("anthropic", "--model", "opus")}, "sk-ant-saved"},
		{"the wizard, URL, the wizard", "", [][]string{{wizard}, unset, {wizard}}, "sk-ant-saved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := startWorkerAPI(t, map[string]any{}, "")
			atATerminal(t)
			steps := append([][]string{setupProvider("anthropic", "--api-key", "sk-ant-saved"),
				setupProvider("litellm", "--proxy-url", urlA, "--proxy-key", "sk-proxy-a")}, tc.steps...)
			for i, args := range steps {
				if i == 2 {
					t.Setenv("ANTHROPIC_API_KEY", tc.shell)
				}
				if args[0] == wizard {
					stdinFrom(t, "1\n\n\n\n")
					args = []string{"config", "provider", "setup"}
				}
				if out, err := runCmd(t, args...); err != nil || len(a.atWrong) > 0 {
					t.Fatalf("%v: %v, wrong pairs %v\n%s", args, err, a.atWrong, out)
				}
			}
			a.want(t, "", anthropicKey(tc.want))
			for _, checked := range a.checked {
				if strings.HasPrefix(checked, "sk-proxy") && strings.HasSuffix(checked, " at ") {
					t.Errorf("the inference check showed a proxy key to Anthropic: %v", a.checked)
				}
			}
		})
	}
}

// A proxy key that is not the saved one cannot be told from an Anthropic key.
// It stays, and it is not shown to Anthropic to find out.
func TestAnUnknownKeyIsNotCheckedAtAnthropic(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, anthropicKey("sk-proxy-a2"))
	out, err := runCmd(t, setupProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.checked) > 0 || !strings.Contains(out, "Inference check skipped") {
		t.Errorf("the inference check used %v\n%s", a.checked, out)
	}
	runPrinted(t, out)
	a.want(t, out, anthropicKey("sk-ant-saved"))
}

// The URL or the key in the worker is not a saved one: both stay, and the printed
// commands finish the switch.
func TestNoAnthropicKeyNextToAnUnknownPair(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	for _, worker := range []string{proxyPair(urlB, "sk-proxy-b"), proxyPair(urlA, "sk-proxy-a2"), proxyPair(urlB, "sk-proxy-a")} {
		for _, args := range [][]string{setupProvider("anthropic"), append(setupProvider("anthropic"), "--json")} {
			a := startWorkerAPI(t, saved, worker)
			before := maps.Clone(a.env)
			out, stderr, err := runCmdStderr(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			out += stderr
			if !maps.Equal(keysAndURL(a.env), before) || len(a.checked) > 0 {
				t.Errorf("worker = %v, want %v and no check; checked %v\n%s", a.env, before, a.checked, out)
			}
			a.atWrong = nil
			runPrinted(t, out)
			a.want(t, out, anthropicKey("sk-ant-saved"))
		}
	}
}

// The worker has the saved URL, with a password, and a key set by hand. 'provider
// set' has no other key to send, so the two stay and are checked.
func TestProviderSetKeepsAHandSetKeyAtTheSavedURL(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": secretURL}, proxyPair(secretURL, "sk-proxy-c"))
	out, err := runCmd(t, setProvider("litellm", "--model", "opus", "--check")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, proxyPair(secretURL, "sk-proxy-c"))
	if len(a.checked) != 1 || strings.Contains(out, "worker-env unset") {
		t.Errorf("checked %v\n%s", a.checked, out)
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
		if !strings.Contains(out, "The old ANTHROPIC_API_KEY left the worker. It is not a saved one") {
			t.Errorf("does not name the key:\n%s", out)
		}
	})
}

// A proxy URL with no key of its own would get the Anthropic key of the worker.
// The saved one makes room; another one stays until the user removes it.
func TestNoProxyURLNextToAnAnthropicKey(t *testing.T) {
	for _, key := range []string{"sk-ant-saved", "sk-ant-hand"} {
		a := startWorkerAPI(t, map[string]any{"provider": "anthropic", "apiKey": "sk-ant-saved"}, anthropicKey(key))
		out, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlA)...)
		if err != nil {
			t.Fatal(err)
		}
		if key == "sk-ant-hand" {
			a.want(t, out, anthropicKey(key))
			runPrinted(t, out)
		}
		a.want(t, out, "ANTHROPIC_BASE_URL="+urlA+"\n")
		if !strings.Contains(out, "ANTHROPIC_API_KEY") {
			t.Errorf("does not name the key:\n%s", out)
		}
	}
}

// The worker uses the saved proxy key with another URL. Either URL can be the one
// that the key is for, so it is not sent, and it is not lost.
func TestASavedProxyKeyIsNotMovedToAnotherURL(t *testing.T) {
	for name, tc := range map[string]struct {
		savedURL string
		args     []string
	}{
		"the URL in the worker was set by hand": {urlA, setupProvider("litellm", "--proxy-url", urlA)},
		"only the config has the new URL":       {urlB, setupProvider("litellm", "--proxy-url", urlB)},
		"nothing given":                         {urlB, setupProvider("litellm")},
		"provider set":                          {urlB, setProvider("litellm", "--check")},
	} {
		t.Run(name, func(t *testing.T) {
			workerURL := urlA
			if tc.savedURL == urlA {
				workerURL = urlB
			}
			a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": tc.savedURL, "proxyKey": "sk-proxy-a"}, proxyPair(workerURL, "sk-proxy-a"))
			before := maps.Clone(a.env)
			out, err := runCmd(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(keysAndURL(a.env), before) || len(a.checked) > 0 {
				t.Errorf("worker = %v, want %v; checked %v\n%s", a.env, before, a.checked, out)
			}
			if got := loadTestConfig(t).ProviderConfig.ProxyKey; got != "sk-proxy-a" {
				t.Errorf("saved proxy key = %q\n%s", got, out)
			}
			if !strings.Contains(out, "--proxy-url <url> --proxy-key <key>") || strings.Contains(out, "provider set litellm") {
				t.Errorf("does not ask for the URL with its key:\n%s", out)
			}
		})
	}
}

// An API that hides every value shows the worker's URL as "http...4000".
func TestASetUpAgainBehindAnAPIThatHidesAll(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(urlA, "sk-proxy-a"))
	a.hidesAll = true
	out, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlA, "--model", "opus")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
	if got := loadTestConfig(t).ProviderConfig.ProxyKey; got != "sk-proxy-a" {
		t.Errorf("saved proxy key = %q", got)
	}
	if strings.Contains(out, "nothing was sent") {
		t.Errorf("takes the saved URL for another one:\n%s", out)
	}
}

func TestASlashAtTheEndIsNoOtherURL(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(urlA, "sk-proxy-a"))
	out, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlA+"/")...)
	if err != nil {
		t.Fatal(err)
	}
	if got := keysAndURL(a.env); got["ANTHROPIC_API_KEY"] != "sk-proxy-a" || got["ANTHROPIC_BASE_URL"] != urlA+"/" {
		t.Errorf("worker = %v\n%s", got, out)
	}
}

// The shell holds the key that the worker uses with the proxy: it is the proxy's,
// although it is not the saved one.
func TestAKeyThatTheWorkerUsesWithTheProxyIsNoAnthropicKey(t *testing.T) {
	saved := map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
	for _, args := range [][]string{setupProvider("anthropic"), setProvider("anthropic", "--check")} {
		check := func(t *testing.T, out string, env map[string]string) {
			t.Helper()
			if got, want := keysAndURL(env), envOf(proxyPair(urlA, "sk-proxy-a2")); !maps.Equal(got, want) {
				t.Errorf("%v: worker = %v, want %v\n%s", args, got, want, out)
			}
			if got := loadTestConfig(t).ProviderConfig.APIKey; got != "" {
				t.Errorf("%v: %q was saved as the Anthropic key", args, got)
			}
		}
		a := startWorkerAPI(t, saved, proxyPair(urlA, "sk-proxy-a2"))
		t.Setenv("ANTHROPIC_API_KEY", "sk-proxy-a2")
		out, err := runCmd(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		if check(t, out, a.env); len(a.checked) > 0 {
			t.Errorf("%v: checked %v", args, a.checked)
		}
		// The key is still in the shell, so only a saved one keeps it out.
		runPrinted(t, out)
		a.checked = nil
		for _, again := range [][]string{args, setupProvider("anthropic", "--model", "opus")} {
			if out, err := runCmd(t, again...); err != nil || a.env["ANTHROPIC_API_KEY"] != "sk-ant-typed" {
				t.Errorf("%v after the printed commands: worker = %v (%v)\n%s", again, a.env, err, out)
			}
		}
		if args[2] == "setup" {
			path := dockerInstallWithEnv(t, saved, proxyPair(urlA, "sk-proxy-a2"))
			t.Setenv("ANTHROPIC_API_KEY", "sk-proxy-a2")
			if out, err = runCmd(t, args...); err != nil {
				t.Fatal(err)
			}
			check(t, out, readEnvLines(path))
		}
	}
}

// The same key with no URL is the Anthropic key.
func TestAKeyInTheShellAndInTheWorkerIsSaved(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "anthropic"}, anthropicKey("sk-ant-saved"))
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-saved")
	out, err := runCmd(t, setupProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, anthropicKey("sk-ant-saved"))
	if got := loadTestConfig(t).ProviderConfig.APIKey; got != "sk-ant-saved" || len(a.checked) != 1 {
		t.Errorf("saved key %q, checked %v\n%s", got, a.checked, out)
	}
}

// The API shows every key of up to eight letters as "***".
func TestTwoShortKeysAreNotTakenForOne(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-1234"}, proxyPair(urlA, "sk-1234"))
	a.refuse = []string{"PUT ANTHROPIC_API_KEY"}
	if _, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlB, "--proxy-key", "sk-5678")...); err == nil {
		t.Error("no error")
	}
	if got := keysAndURL(a.env); got["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("worker = %v, want no old key at the new URL", got)
	}

	a = startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-1234"}, proxyPair(urlA, "sk-1234"))
	a.refuse = []string{"PUT ANTHROPIC_BASE_URL"}
	if _, err := runCmd(t, setupProvider("litellm", "--proxy-url", urlA+"/")...); err == nil || a.env["ANTHROPIC_API_KEY"] != "sk-1234" {
		t.Errorf("error = %v, worker = %v; want the key left at its URL", err, a.env)
	}

	a = startWorkerAPI(t, map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-1234"}, proxyPair(urlA, "sk-9999"))
	out, err := runCmd(t, setupProvider("litellm")...)
	if err != nil || !strings.Contains(out, "cannot see whether it was the same") {
		t.Errorf("does not name the key that it replaced (%v):\n%s", err, out)
	}
}

// A pair or a provider that is not known to be right is not checked.
func TestNoInferenceCheckWithAKeyOfAnother(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(urlB, "sk-ant-saved"))
	if out, err := runCmd(t, setupProvider("litellm")...); err != nil || len(a.checked) > 0 {
		t.Errorf("checked %v (%v)\n%s", a.checked, err, out)
	}
	a = startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyKey": "sk-proxy-a"}, anthropicKey("sk-proxy-a"))
	a.refuse = []string{"PUT CLAUDE_CODE_USE_BEDROCK"}
	if out, err := runCmd(t, setupProvider("bedrock")...); err == nil || len(a.checked) > 0 {
		t.Errorf("checked %v (%v)\n%s", a.checked, err, out)
	}
}

// Nothing given, no proxy key saved: the worker's own pair stays, and the printed
// commands do not send its key to the saved URL.
func TestThePrintedCommandsLeaveAnotherProxy(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA}, proxyPair(urlB, "sk-proxy-b"))
	out, err := runCmd(t, setupProvider("litellm")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, proxyPair(urlB, "sk-proxy-b"))
	runPrinted(t, out)
	a.want(t, out, "ANTHROPIC_BASE_URL="+urlA+"\n")
}

// The old key leaves before the URL changes, so a request that is refused leaves
// no wrong pair. The printed retry then makes the right one.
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
			_, retry, _ = strings.Cut(err.Error(), "Retry: reposwarm ")
		}
		a.refuse = nil
		out, err := runCmd(t, strings.Fields(retry)...)
		if err != nil {
			t.Fatal(err)
		}
		a.want(t, out, proxyPair(urlA, "sk-proxy-a"))
	}

	t.Run("the old key cannot leave", func(t *testing.T) {
		a := startWorkerAPI(t, saved, anthropicKey("sk-ant-saved"))
		a.refuse = []string{"DELETE"}
		_, err := runCmd(t, setupProvider("litellm")...)
		if err == nil || !strings.Contains(err.Error(), "before a retry, run: reposwarm config worker-env unset ANTHROPIC_API_KEY") {
			t.Errorf("error = %v, want one that says how to remove the old key", err)
		}
		a.want(t, "", anthropicKey("sk-ant-saved"))
	})
	t.Run("the proxy URL cannot leave", func(t *testing.T) {
		a := startWorkerAPI(t, map[string]any{"provider": "litellm", "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(urlA, "sk-proxy-a"))
		a.refuse = []string{"DELETE ANTHROPIC_BASE_URL"}
		_, err := runCmd(t, setupProvider("anthropic")...)
		if err == nil || !strings.Contains(err.Error(), "no key was sent") || len(a.checked) > 0 {
			t.Errorf("error = %v, checked %v; want one that says that no key was sent", err, a.checked)
		}
		a.want(t, "", "ANTHROPIC_BASE_URL="+urlA+"\n")
		a.refuse = nil
		_, retry, _ := strings.Cut(err.Error(), "Retry: reposwarm ")
		if _, err := runCmd(t, strings.Fields(retry)...); err != nil {
			t.Fatal(err)
		}
		a.want(t, "", anthropicKey("sk-ant-saved"))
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
// commands must not count on it. The worker has a pair that is not saved.
func TestProviderSetWithAKeyInTheShellCanBeFinishedElsewhere(t *testing.T) {
	a := startWorkerAPI(t, map[string]any{"provider": "litellm", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}, proxyPair(urlB, "sk-proxy-b"))
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-saved")
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil {
		t.Fatal(err)
	}
	a.want(t, out, proxyPair(urlB, "sk-proxy-b"))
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
		startWorkerAPI(t, saved, proxyPair(urlB, "sk-proxy-b"))
		out, stderr, err := runCmdStderr(t, args...)
		var result map[string]any
		if err != nil || json.Unmarshal([]byte(out), &result) != nil {
			t.Fatalf("%v: %v, no JSON in %q", args, err, out)
		}
		if result["inferenceCheck"] != false || !strings.Contains(stderr, "Inference check skipped") {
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
