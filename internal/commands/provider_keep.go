package commands

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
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
	if !k.sameAsOld {
		return false, nil // the saved values take the place of the old provider's
	}
	worker, readErr := k.readWorker(client)
	switch {
	case isAnthropic:
		k.fitAnthropic(*pc, vars, worker, readErr)
		return false, nil
	case !k.keyGiven && !k.urlGiven:
		return k.fitSavedProxy(*pc, vars, worker, readErr), nil
	}
	return k.fitGivenProxy(pc, vars, worker, readErr)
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
func (k *keySetup) fitAnthropic(pc config.ProviderConfig, vars, worker map[string]string, readErr error) {
	key, given := unquoted(worker["ANTHROPIC_API_KEY"]), k.keyGiven
	hasURL := k.composeDir == "" && worker["ANTHROPIC_BASE_URL"] != "" // with Docker the URL goes when the key does
	if !hasURL && (given || (readErr == nil && (key == "" || key == pc.ProxyKey))) {
		return
	}
	delete(vars, "ANTHROPIC_API_KEY")
	switch {
	case readErr != nil: // sayWhatASwitchLeaves tells
	case hasURL && key != "" && !given:
		sayUnknownKeyStays()
	case hasURL && (given || k.savedAnthropicKey() != ""):
		say("warning", "The worker has a proxy URL in ANTHROPIC_BASE_URL, so the Anthropic key was saved but not sent: it would go there. To use Anthropic, remove the URL, send the key, then restart the worker:")
		say("note", "  "+unsetCommand("ANTHROPIC_BASE_URL"))
		say("note", "  reposwarm config provider set anthropic")
	case hasURL:
		say("warning", "The worker has a proxy URL in ANTHROPIC_BASE_URL, and an Anthropic key would go there. Remove the URL first:")
		say("note", "  "+unsetCommand("ANTHROPIC_BASE_URL"))
	case worker["ANTHROPIC_BASE_URL"] != "": // writeWorkerEnvForProvider tells
	case key != pc.APIKey && k.savedAnthropicKey() != "":
		say("note", "The worker keeps its own ANTHROPIC_API_KEY, "+notTheSaved(isMasked(key))+". This sends the saved one:")
		say("note", "  reposwarm config provider set anthropic")
	}
}

// fitSavedProxy is for a set-up that names neither URL nor key: those of the
// worker stay together, and one that has no URL gets the saved ones.
func (k *keySetup) fitSavedProxy(pc config.ProviderConfig, vars, worker map[string]string, readErr error) (removeKey bool) {
	const setSaved = "  reposwarm config provider set litellm"
	url, key := unquoted(worker["ANTHROPIC_BASE_URL"]), unquoted(worker["ANTHROPIC_API_KEY"])
	_, sendsKey := vars["ANTHROPIC_API_KEY"]
	switch {
	case readErr != nil:
		delete(vars, "ANTHROPIC_API_KEY")
		delete(vars, "ANTHROPIC_BASE_URL")
		say("warning", fmt.Sprintf("Could not see which proxy URL and key the worker has, so none was sent: %v", readErr))
		return false
	case url == "" && key != "" && !sendsKey && pc.ProxyURL != "" && k.composeDir == "":
		delete(vars, "ANTHROPIC_BASE_URL")
		say("warning", "The worker has an ANTHROPIC_API_KEY and no proxy URL, so the saved URL was not sent: that key would go there. To use the proxy, remove the key, send the URL, then restart the worker:")
		say("note", "  "+unsetCommand("ANTHROPIC_API_KEY"))
		say("note", setSaved)
		return false
	case url == "":
		return key != "" && sendsKey && k.composeDir == ""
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
	say("note", "The worker keeps its own proxy URL and key, "+notTheSaved(isMasked(url) || (url == pc.ProxyURL && isMasked(key)))+". This sends the saved ones:")
	if pc.ProxyKey == "" && k.composeDir == "" {
		say("note", "  "+unsetCommand("ANTHROPIC_API_KEY")) // first: it must not go to the saved URL
	}
	say("note", setSaved)
	return false
}

// fitGivenProxy is for a set-up that names the URL, the key or both.
func (k *keySetup) fitGivenProxy(pc *config.ProviderConfig, vars, worker map[string]string, readErr error) (removeKey bool, err error) {
	url, key := unquoted(worker["ANTHROPIC_BASE_URL"]), unquoted(worker["ANTHROPIC_API_KEY"])
	if !k.urlGiven && pc.ProxyURL != "" && url != "" && url != pc.ProxyURL && !isMasked(url) {
		return false, fmt.Errorf("the worker uses the proxy URL %s, but the saved one is %s: say which one you mean with --proxy-url <url>. Nothing was changed",
			config.RedactURL(url), config.RedactURL(pc.ProxyURL))
	}
	// The API hides a URL that holds a password.
	hidden := isMasked(url) && strings.Contains(pc.ProxyURL, "@") && !k.changesURL(pc.ProxyURL)
	sameURL := readErr == nil && (url == pc.ProxyURL || hidden)
	if !k.keyGiven && sameURL && key != "" {
		delete(vars, "ANTHROPIC_API_KEY")
		k.keepLine(vars, worker, "ANTHROPIC_API_KEY")
		return false, nil
	}
	if !k.keyGiven && !sameURL && key != "" && key == pc.ProxyKey {
		pc.ProxyKey = "" // the worker uses it with another URL
		delete(vars, "ANTHROPIC_API_KEY")
	}
	if k.composeDir != "" {
		return false, nil // a key that is not in vars leaves worker.env
	}
	_, replaced := vars["ANTHROPIC_API_KEY"]
	return (key != "" || readErr != nil) && !(sameURL && replaced), nil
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

// removeWorkerKey removes the ANTHROPIC_API_KEY behind the API.
func removeWorkerKey(client *api.Client) error {
	var resp any
	if err := client.Delete(ctx(), "/workers/worker-1/env/ANTHROPIC_API_KEY", &resp); err != nil {
		return fmt.Errorf("the old key in the worker could not be removed, so neither URL nor key was sent (%w); before a retry, run: %s", err, unsetCommand("ANTHROPIC_API_KEY"))
	}
	say("note", "Removed the old ANTHROPIC_API_KEY from the worker env")
	return nil
}
