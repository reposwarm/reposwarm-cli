package commands

import (
	"fmt"
	"maps"
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

// keyWalk is a random sequence of set-ups, switches and values set by hand. It
// follows each key: only the user may put one next to a URL that is not its own.
// A proxy key with no URL is such a pair too: it goes to Anthropic.
type keyWalk struct {
	t      *testing.T
	pick   *rand.Rand
	api    *workerAPI // nil with Docker
	path   string     // worker.env with Docker
	log    []string
	faults []string
}

func (w *keyWalk) env() map[string]string {
	if w.api != nil {
		return maps.Clone(w.api.env)
	}
	return readEnvLines(w.path)
}

func (w *keyWalk) one(of ...string) string { return of[w.pick.Intn(len(of))] }

var proxyKeyOf = map[string][]string{urlA: {"sk-proxy-a", "sk-proxy-a2"}, urlB: {"sk-proxy-b"}, secretURL: {"sk-proxy-c"}}

// command returns the arguments, and what to type in the wizard.
func (w *keyWalk) command() (args []string, typed string) {
	url := w.one(urlA, urlB, secretURL)
	anthropic, key := w.one("sk-ant-saved", "sk-ant-typed"), w.one(proxyKeyOf[url]...)
	saved := loadTestConfig(w.t).ProviderConfig
	switch w.pick.Intn(14) {
	case 0, 1:
		args = setupProvider("anthropic")
	case 2:
		args = setupProvider("anthropic", "--api-key", anthropic)
	case 3:
		args = setupProvider("litellm")
	case 4:
		args = setupProvider("litellm", "--proxy-url", url)
	case 5, 6:
		args = setupProvider("litellm", "--proxy-url", url, "--proxy-key", key)
	case 7:
		if saved.ProxyURL == "" {
			return setupProvider("bedrock"), ""
		}
		args = setupProvider("litellm", "--proxy-key", w.one(append(proxyKeyOf[saved.ProxyURL], "")...))
	case 8:
		args = setupProvider("bedrock")
	case 9:
		return append(setProvider(w.one("anthropic", "litellm", "bedrock")), w.one("--check", "--json", "--check=false")), ""
	case 10:
		return []string{"config", "worker-env", "set", "ANTHROPIC_API_KEY", w.one("sk-ant-hand", key)}, ""
	case 11:
		return []string{"config", "worker-env", "set", "ANTHROPIC_BASE_URL", url}, ""
	case 12:
		return []string{"config", "worker-env", "unset", w.one("ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL")}, ""
	default:
		return []string{"config", "provider", "setup"}, w.one("\n\n\n\n\n", "1\n\n\n\n", "1\n"+anthropic+"\n\n\n", "2\n\n\n\n\n", "3\n\n\n\n\n", "3\n"+url+"\n"+key+"\n\n\n")
	}
	if w.pick.Intn(4) == 0 {
		args = append(args, w.one("--json", "--for-agent"))
	}
	return args, ""
}

func (w *keyWalk) run(args []string, typed string) (string, error) {
	before := w.env()
	saved := loadTestConfig(w.t).ProviderConfig
	if w.api != nil {
		w.api.atWrong, w.api.between, w.api.checked = nil, nil, nil
	}
	w.t.Setenv("ANTHROPIC_API_KEY", w.one("", "", "", "sk-ant-saved"))
	if typed != "" {
		stdinFrom(w.t, typed)
	}
	out, stderr, err := runCmdStderr(w.t, args...)
	out += stderr
	if err != nil {
		out += err.Error()
	}
	after := w.env()
	w.log = append(w.log, fmt.Sprintf("$ %s %q\n  worker %v\n  config %+v\n%s", strings.Join(args, " "), typed, keysAndURL(after), loadTestConfig(w.t).ProviderConfig, out))
	if args[1] == "worker-env" {
		return out, err // the user's own doing
	}
	fault := func(text string) { w.faults = append(w.faults, text) }
	pair := func(env map[string]string) string {
		return env["ANTHROPIC_API_KEY"] + " at " + env["ANTHROPIC_BASE_URL"]
	}
	wrong := &workerAPI{env: after}
	if wrong.checkPair(); w.api != nil {
		wrong.atWrong = append(append(wrong.atWrong, w.api.atWrong...), w.api.between...)
		for _, checked := range w.api.checked {
			// Also when the user made the pair: a proxy key without a URL
			key, isAlone := strings.CutSuffix(checked, " at ")
			if isAlone && ownerOf[key] != "" {
				fault("a proxy key was shown to Anthropic: " + key)
			}
		}
	}
	for _, found := range wrong.atWrong {
		if found != pair(before) {
			fault("wrong pair: " + found)
		}
	}
	setWithDocker := w.api == nil && args[2] == "set" // sends the saved values and names none
	for name, was := range keysAndURL(before) {
		known := w.api == nil && (was == saved.APIKey || was == saved.ProxyKey || was == saved.ProxyURL)
		if after[name] != was && !known && !setWithDocker && !strings.Contains(out, name) {
			fault("replaced in silence: " + name)
		}
	}
	return out, err
}

var (
	cureInError = regexp.MustCompile(`run: reposwarm (config worker-env unset \w+)`)
	retryLine   = regexp.MustCompile(`Retry: reposwarm (.*)`)
)

// follow runs what the output says to run, in its order.
func (w *keyWalk) follow(args []string, typed, out string) {
	for _, cure := range cureInError.FindAllStringSubmatch(out, -1) {
		_, _ = w.run(strings.Fields(cure[1]), "")
	}
	if retry := retryLine.FindStringSubmatch(out); retry != nil {
		if typed != "" {
			_, _ = w.run(args, typed)
			return
		}
		_, _ = w.run(args, "") // the same flags, with the keys filled in
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if _, command, found := strings.Cut(line, "  reposwarm "); found && !strings.Contains(command, "<") {
			_, _ = w.run(strings.Fields(command), "")
		}
	}
}

func TestNoKeyMeetsAWrongURLInRandomSequences(t *testing.T) {
	const walks = 150
	atATerminal(t)
	for seed := range walks {
		w := &keyWalk{t: t, pick: rand.New(rand.NewSource(int64(seed)))}
		if seed%3 == 0 {
			w.path = dockerInstallWithEnv(t, map[string]any{}, "")
		} else {
			w.api = startWorkerAPI(t, map[string]any{}, "")
		}
		for range 6 {
			args, typed := w.command()
			if w.api != nil && w.pick.Intn(4) == 0 && args[1] != "worker-env" {
				w.api.refuse = []string{w.one("GET", "PUT", "DELETE", "PUT ANTHROPIC_API_KEY", "PUT ANTHROPIC_BASE_URL", "DELETE ANTHROPIC_API_KEY", "DELETE ANTHROPIC_BASE_URL")}
			}
			out, _ := w.run(args, typed)
			if w.api != nil {
				w.api.refuse = nil
			}
			if w.pick.Intn(2) == 0 {
				w.follow(args, typed, out)
			}
			if len(w.faults) > 0 {
				t.Errorf("seed %d: %v\n%s", seed, w.faults, strings.Join(w.log, "\n"))
				break
			}
		}
	}
}
