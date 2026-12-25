package commands

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

var errInputEnded = errors.New("the input ended before the last question: nothing was changed")

// answers reads what a person types in the wizard. Once the input has ended
// (Ctrl-D) every further question is skipped.
type answers struct {
	reader *bufio.Reader
	ended  bool
}

// ask prints the label and reads one line. A last line without a line break
// counts too.
func (a *answers) ask(label string) string {
	if a.ended {
		return ""
	}
	fmt.Printf("  %s: ", label)
	line, err := a.reader.ReadString('\n')
	line = strings.TrimSpace(line)
	if err != nil && line == "" {
		a.ended = true
		fmt.Println()
	}
	return line
}

// keptModel returns the model for a set-up that names none: the one the user
// chose before, or "" for the built-in choice. After a change of provider only
// a model with an alias can stay, because the other provider has its own ID for it.
func keptModel(cfg *config.Config, provider config.Provider) string {
	model := cfg.ChosenModel()
	if config.ResolveModel(model, provider, nil) != model {
		return model // 'config set defaultModel opus' saves the alias
	}
	if model == "" || (cfg.EffectiveProvider() == provider && modelFitsProvider(model, provider)) {
		return model
	}
	// Asked for no provider's ID, ModelForProvider gives the alias itself.
	if alias := config.ModelForProvider(model, cfg.EffectiveProvider(), "", nil); alias != model {
		return alias
	}
	return ""
}

// modelFitsProvider reports whether a saved model can be one of the provider.
// 'config set provider' leaves a model without an alias as it is, so the config
// can name LiteLLM's "openai/gpt-4o" with Bedrock.
func modelFitsProvider(model string, provider config.Provider) bool {
	switch provider {
	case config.ProviderAnthropic:
		return strings.HasPrefix(model, "claude-")
	case config.ProviderBedrock:
		isID := strings.Contains(model, ".") && !strings.Contains(model, "/") // us.anthropic.claude-...
		return isID || strings.HasPrefix(model, "arn:")
	}
	return true // a LiteLLM proxy names its own models
}

// keySetup is what a provider set-up does to the Anthropic key and to the URL
// and key of a LiteLLM proxy. A key stays with its provider and its URL.
type keySetup struct {
	provider   config.Provider
	sameAsOld  bool                  // no change of provider
	saved      config.ProviderConfig // before this set-up
	keyGiven   bool                  // the user gave a key now, or said that there is none
	urlGiven   bool
	fromShell  bool   // the key given is shellKey
	shellKey   string // ANTHROPIC_API_KEY of the shell, "" when it is the proxy's
	composeDir string // "" without Docker: the worker env is behind the API

	worker map[string]string // what the worker has, set by fitWorker
	told   bool              // the output says already what to do with its key and URL
	held   bool              // key and URL were not sent
}

// apply puts the key and URL in pc. What was not given stays as it is saved.
func (k *keySetup) apply(pc *config.ProviderConfig, apiKey, proxyURL, proxyKey string) error {
	switch k.provider {
	case config.ProviderAnthropic:
		if apiKey == "" && k.savedAnthropicKey() == "" {
			apiKey = k.shellKey
			k.keyGiven, k.fromShell = apiKey != "", apiKey != ""
		}
		if apiKey == "" {
			return nil
		}
		if apiKey == pc.ProxyKey {
			return fmt.Errorf("this key is saved as the LiteLLM proxy key, so it is not used for Anthropic; if it is your Anthropic key too, first run: %s", clearProxyKeyCommand)
		}
		pc.APIKey = apiKey

	case config.ProviderLiteLLM:
		if k.keyGiven || k.changesURL(proxyURL) {
			pc.ProxyKey = proxyKey
		}
		if k.urlGiven {
			pc.ProxyURL = proxyURL
		}
	}
	return nil
}

// savedAnthropicKey is "" too when the saved key is also the proxy's: that one
// is never used for Anthropic.
func (k *keySetup) savedAnthropicKey() string {
	if k.saved.APIKey == k.saved.ProxyKey {
		return ""
	}
	return k.saved.APIKey
}

func (k *keySetup) changesURL(proxyURL string) bool {
	return k.urlGiven && proxyURL != k.saved.ProxyURL
}

// fitWorker makes vars, the values to send, leave alone what the worker has and
// the user did not name. removeKey says that the key behind the API must go
// before vars are sent: it belongs to another URL, or the user wants none.
func (k *keySetup) fitWorker(pc *config.ProviderConfig, vars map[string]string, client *api.Client) (removeKey bool, err error) {
	isAnthropic := k.provider == config.ProviderAnthropic
	if k.provider == config.ProviderBedrock {
		return false, nil
	}
	if !isAnthropic && !k.keyGiven && pc.ProxyURL == "" {
		delete(vars, "ANTHROPIC_API_KEY") // without a URL it would go to Anthropic
	}
	if !k.sameAsOld && k.composeDir != "" {
		return false, nil // writeWorkerEnvForProvider names what it replaces
	}
	worker, readErr := k.readWorker(client)
	k.worker = maps.Clone(worker)
	if !k.sameAsOld && !isAnthropic && !isGateway(unquoted(worker["ANTHROPIC_BASE_URL"])) {
		delete(worker, "ANTHROPIC_BASE_URL") // Anthropic's own address gives way to the proxy's
	}
	switch {
	case readErr != nil:
	case isAnthropic:
		k.fitAnthropic(*pc, vars, worker)
	case !k.keyGiven && !k.urlGiven:
		removeKey = k.fitSavedProxy(*pc, vars, worker)
	default:
		removeKey, err = k.fitGivenProxy(pc, vars, worker)
	}
	if err != nil || k.composeDir != "" || client == nil {
		return removeKey, err
	}
	if !removeKey && holdBack(*pc, vars, worker, readErr) {
		k.told, k.held = true, true
	}
	sayReplaced(vars, k.worker)
	return removeKey, nil
}

// holdBack is the one rule for a worker behind the API: a key is sent only when
// the URL next to it is known, and a proxy URL only when the key next to it is
// known. Otherwise it takes both out of vars, the values to send, and says why
// and how to go on.
func holdBack(pc config.ProviderConfig, vars, worker map[string]string, readErr error) bool {
	_, sendsKey := vars["ANTHROPIC_API_KEY"]
	newURL, sendsURL := vars["ANTHROPIC_BASE_URL"]
	url, key := unquoted(worker["ANTHROPIC_BASE_URL"]), unquoted(worker["ANTHROPIC_API_KEY"])
	var why, remove string
	switch {
	case !sendsKey && !sendsURL:
		return false
	case readErr != nil:
		why = fmt.Sprintf("Could not see which URL and key the worker has, so neither was sent: a key could go to the wrong place (%v). When the API works, send them, then restart the worker:", readErr)
	case pc.Provider == config.ProviderAnthropic && isGateway(url):
		why, remove = "The worker has a proxy URL in ANTHROPIC_BASE_URL, so the Anthropic key was not sent: it would go there. To use Anthropic, remove the URL, send the key, then restart the worker:", "ANTHROPIC_BASE_URL"
	case pc.Provider == config.ProviderLiteLLM && !sendsKey && key != "" && url != newURL:
		why, remove = "The worker has an ANTHROPIC_API_KEY that is not known to be for this proxy, so the proxy URL was not sent: that key would go there. To use the proxy, remove the key, send the URL, then restart the worker:", "ANTHROPIC_API_KEY"
	default:
		return false
	}
	delete(vars, "ANTHROPIC_API_KEY")
	delete(vars, "ANTHROPIC_BASE_URL")
	say("warning", why)
	if remove != "" {
		say("note", "  "+unsetCommand(remove))
	}
	if pc.Provider == config.ProviderAnthropic && pc.APIKey == "" { // it is only in the shell
		say("note", "  reposwarm config provider setup --non-interactive --provider anthropic --api-key <your Anthropic key>")
	} else {
		say("note", "  reposwarm config provider set "+string(pc.Provider))
	}
	return true
}

// sayReplaced names the key and URL of the worker that vars, the values to send,
// replace. Someone may have set them by hand.
func sayReplaced(vars, worker map[string]string) {
	for _, name := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"} {
		if value, sends := vars[name]; sends && worker[name] != "" && unquoted(worker[name]) != value {
			say("note", "This replaces the "+name+" that the worker has")
		}
	}
}

// isGateway reports whether a base URL is somebody else's than Anthropic's.
func isGateway(baseURL string) bool {
	u, err := url.Parse(baseURL)
	return baseURL != "" && (err != nil || !strings.EqualFold(u.Hostname(), "api.anthropic.com"))
}

func (k *keySetup) readWorker(client *api.Client) (map[string]string, error) {
	switch {
	case k.composeDir != "":
		return readEnvLines(filepath.Join(k.composeDir, "worker.env")), nil
	case client != nil:
		return workerEnvBehindAPI(client)
	}
	return nil, nil // nothing will be sent
}

// fitAnthropic: a key in the worker stays, unless it is the proxy's.
func (k *keySetup) fitAnthropic(pc config.ProviderConfig, vars, worker map[string]string) {
	key := unquoted(worker["ANTHROPIC_API_KEY"])
	if k.keyGiven || key == "" || key == pc.ProxyKey || (k.composeDir == "" && isGateway(unquoted(worker["ANTHROPIC_BASE_URL"]))) {
		return
	}
	delete(vars, "ANTHROPIC_API_KEY")
	if k.composeDir != "" && worker["ANTHROPIC_BASE_URL"] != "" {
		return // writeWorkerEnvForProvider tells
	}
	if key != pc.APIKey && k.savedAnthropicKey() != "" {
		k.told = true
		say("note", "The worker keeps its own ANTHROPIC_API_KEY, "+notTheSaved(isMasked(key))+". This sends the saved one:")
		say("note", "  reposwarm config provider set anthropic")
	}
}

// fitSavedProxy is for a set-up that names neither URL nor key: those of the
// worker stay together, and one that has no URL gets the saved ones.
func (k *keySetup) fitSavedProxy(pc config.ProviderConfig, vars, worker map[string]string) (removeKey bool) {
	const setSaved = "  reposwarm config provider set litellm"
	url, key := unquoted(worker["ANTHROPIC_BASE_URL"]), unquoted(worker["ANTHROPIC_API_KEY"])
	_, sendsKey := vars["ANTHROPIC_API_KEY"]
	if url == "" {
		return k.sameAsOld && key != "" && sendsKey && k.composeDir == ""
	}

	if key != "" || url != pc.ProxyURL {
		delete(vars, "ANTHROPIC_API_KEY")
	}
	delete(vars, "ANTHROPIC_BASE_URL")
	k.keepLine(vars, worker, "ANTHROPIC_BASE_URL")
	k.keepLine(vars, worker, "ANTHROPIC_API_KEY")
	if pc.ProxyURL == "" || (url == pc.ProxyURL && (key == "" || key == pc.ProxyKey)) {
		return false
	}
	k.told = true
	say("note", "The worker keeps its own proxy URL and key, "+notTheSaved(isMasked(url) || (url == pc.ProxyURL && isMasked(key)))+". This sends the saved ones:")
	if pc.ProxyKey == "" && k.composeDir == "" {
		say("note", "  "+unsetCommand("ANTHROPIC_API_KEY")) // first: it must not go to the saved URL
	}
	say("note", setSaved)
	return false
}

// fitGivenProxy is for a set-up that names the URL, the key or both.
func (k *keySetup) fitGivenProxy(pc *config.ProviderConfig, vars, worker map[string]string) (removeKey bool, err error) {
	url, key := unquoted(worker["ANTHROPIC_BASE_URL"]), unquoted(worker["ANTHROPIC_API_KEY"])
	if !k.urlGiven && pc.ProxyURL != "" && url != "" && url != pc.ProxyURL {
		return false, fmt.Errorf("the worker uses the proxy URL %s, "+notTheSaved(isMasked(url))+", %s: say which one you mean with --proxy-url <url>. Nothing was changed",
			config.RedactURL(url), config.RedactURL(pc.ProxyURL))
	}
	sameURL := url == pc.ProxyURL
	if !k.keyGiven && sameURL && key != "" {
		delete(vars, "ANTHROPIC_API_KEY")
		k.keepLine(vars, worker, "ANTHROPIC_API_KEY")
		if pc.ProxyKey != "" && key != pc.ProxyKey {
			k.told = true
			say("note", "The worker keeps its own ANTHROPIC_API_KEY, "+notTheSaved(isMasked(key))+". This sends the saved one:")
			say("note", "  reposwarm config provider set litellm")
		}
		return false, nil
	}
	if !k.keyGiven && !sameURL && url != "" && key != "" && key == pc.ProxyKey {
		pc.ProxyKey = "" // the worker uses it with another URL
		delete(vars, "ANTHROPIC_API_KEY")
	}
	if k.composeDir != "" || !k.sameAsOld {
		return false, nil // with Docker a key that is not in vars leaves worker.env; a switch removes nothing
	}
	// The API hides a URL with a password. It can be the saved one, so a key
	// next to it is not removed: holdBack asks.
	_, replaced := vars["ANTHROPIC_API_KEY"]
	mayBeSame := isMasked(url) && strings.Contains(pc.ProxyURL, "@") && !k.changesURL(pc.ProxyURL)
	if !replaced && !k.keyGiven && mayBeSame {
		return false, nil
	}
	return key != "" && !(sameURL && replaced), nil
}

// keepLine is for Docker, where a key of LiteLLM that is not in vars leaves
// worker.env. The API changes only what it is sent.
func (k *keySetup) keepLine(vars, worker map[string]string, name string) {
	if value, ok := worker[name]; ok && k.composeDir != "" {
		vars[name] = value
	}
}

func notTheSaved(hidden bool) string {
	if hidden {
		return "and the CLI cannot see whether that is the saved one"
	}
	return "which is not the saved one"
}

// say tells what the config has that this set-up did not use.
func (k *keySetup) say(pc config.ProviderConfig) {
	const give = "reposwarm config provider setup --non-interactive --provider "
	switch {
	case k.provider == config.ProviderAnthropic && !k.keyGiven && k.shellKey != "" && k.savedAnthropicKey() != "" && k.shellKey != k.saved.APIKey:
		say("warning", "ANTHROPIC_API_KEY in the shell is not the saved key and was not used. To use it: "+give+`anthropic --api-key "$ANTHROPIC_API_KEY"`)
	case k.provider == config.ProviderLiteLLM && !k.keyGiven && pc.ProxyKey == "" && k.saved.ProxyKey != "":
		say("warning", "The saved proxy key is not known to be for this URL, so it is no longer saved and was not sent. If the proxy needs a key: "+give+"litellm --proxy-key <key>")
	case k.provider == config.ProviderLiteLLM && !k.keyGiven && pc.ProxyURL == "" && pc.ProxyKey != "":
		say("warning", "No proxy URL is saved, so the saved proxy key was not sent. Give both: "+give+"litellm --proxy-url <url> --proxy-key <key>")
	}
}

// printable returns vars with a key or URL that the user did not type now hidden.
func (k *keySetup) printable(vars map[string]string) map[string]string {
	shown := maps.Clone(vars)
	if _, ok := vars["ANTHROPIC_API_KEY"]; ok && (!k.keyGiven || k.fromShell) {
		shown["ANTHROPIC_API_KEY"] = "<the saved key>"
	}
	if url, ok := vars["ANTHROPIC_BASE_URL"]; ok && !k.urlGiven {
		shown["ANTHROPIC_BASE_URL"] = config.RedactURL(url)
	}
	return shown
}

// sendOrder returns the names in vars, the proxy URL first: without it the proxy
// key must not be sent.
func sendOrder(vars map[string]string) []string {
	names := slices.Sorted(maps.Keys(vars))
	if i := slices.Index(names, "ANTHROPIC_BASE_URL"); i > 0 {
		names = append([]string{"ANTHROPIC_BASE_URL"}, slices.Delete(names, i, i+1)...)
	}
	return names
}

// sendWorkerVars sends vars to the worker behind the API, which had the values
// in worker. A key is not tried when its URL was refused, and a URL goes back
// when its key was refused. It returns the errors by name.
func sendWorkerVars(client *api.Client, vars, worker map[string]string) map[string]error {
	refused := map[string]error{}
	for _, name := range sendOrder(vars) {
		if name == "ANTHROPIC_API_KEY" && refused["ANTHROPIC_BASE_URL"] != nil {
			continue
		}
		err := putWorkerVar(client, name, vars[name])
		if err != nil && name == "ANTHROPIC_API_KEY" {
			err = putURLBack(client, vars, worker, err)
		}
		if err != nil {
			refused[name] = err
		}
	}
	return refused
}

func putWorkerVar(client *api.Client, name, value string) error {
	var resp any
	return client.Put(ctx(), "/workers/worker-1/env/"+api.PathSegment(name), map[string]string{"value": value}, &resp)
}

// putURLBack follows a refused key: the old key must not stay next to the new
// URL. When the old URL is hidden and so cannot go back, the old key leaves.
func putURLBack(client *api.Client, vars, worker map[string]string, refused error) error {
	newURL, sent := vars["ANTHROPIC_BASE_URL"]
	oldURL := worker["ANTHROPIC_BASE_URL"]
	if !sent || newURL == unquoted(oldURL) || worker["ANTHROPIC_API_KEY"] == "" {
		return refused
	}
	var err error
	switch {
	case oldURL == "":
		var resp any
		err = client.Delete(ctx(), "/workers/worker-1/env/ANTHROPIC_BASE_URL", &resp)
	case isMasked(oldURL):
		if err = removeWorkerKey(client); err == nil {
			return refused
		}
	default:
		err = putWorkerVar(client, "ANTHROPIC_BASE_URL", oldURL)
	}
	if err != nil {
		return fmt.Errorf("%w; the old key is now next to the new URL (%v), so before a retry, run: %s", refused, err, unsetCommand("ANTHROPIC_API_KEY"))
	}
	return fmt.Errorf("%w; the URL is as it was, so the old key is not used with the new one", refused)
}

// removeWorkerKey removes the ANTHROPIC_API_KEY behind the API.
func removeWorkerKey(client *api.Client) error {
	var resp any
	if err := client.Delete(ctx(), "/workers/worker-1/env/ANTHROPIC_API_KEY", &resp); err != nil {
		return fmt.Errorf("the old key in the worker could not be removed, so neither URL nor key was sent (%w); before a retry, run: %s", err, unsetCommand("ANTHROPIC_API_KEY"))
	}
	say("note", "Removed the old ANTHROPIC_API_KEY from the worker env")
	return nil
}
