package commands

import (
	"bufio"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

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
	if model == "" || cfg.EffectiveProvider() == provider {
		return model
	}
	// Asked for no provider's ID, ModelForProvider gives the alias itself.
	if alias := config.ModelForProvider(model, cfg.EffectiveProvider(), "", nil); alias != model {
		return alias
	}
	return ""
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
// the user did not name. removeKey says that the key in the worker belongs to
// another URL and must go before the new URL arrives.
func (k *keySetup) fitWorker(pc config.ProviderConfig, vars map[string]string, client *api.Client) (removeKey bool, err error) {
	if k.keyGiven && (k.urlGiven || k.provider == config.ProviderAnthropic) {
		return false, nil // nothing is left open
	}
	if k.provider == config.ProviderLiteLLM && !k.keyGiven && pc.ProxyURL == "" {
		delete(vars, "ANTHROPIC_API_KEY") // without a URL it would go to Anthropic
	}
	if !k.sameAsOld || k.provider == config.ProviderBedrock {
		return false, nil // the saved values take the place of the old provider's
	}
	worker, readErr := k.readWorker(client)
	switch {
	case k.provider == config.ProviderAnthropic:
		k.fitAnthropic(pc, vars, worker, readErr)
	case k.provider == config.ProviderLiteLLM && k.keyGiven:
		url := unquoted(worker["ANTHROPIC_BASE_URL"])
		if url != "" && pc.ProxyURL != "" && url != pc.ProxyURL && !isMasked(url) {
			return false, fmt.Errorf("the worker uses the proxy URL %s, but the saved one is %s: say which one the key is for with --proxy-url <url>. Nothing was changed",
				config.RedactURL(url), config.RedactURL(pc.ProxyURL))
		}
	case k.provider == config.ProviderLiteLLM && k.urlGiven:
		return k.fitNewURL(pc, vars, worker, readErr), nil
	case k.provider == config.ProviderLiteLLM:
		k.fitSavedProxy(pc, vars, worker, readErr)
	}
	return false, nil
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
	key := unquoted(worker["ANTHROPIC_API_KEY"])
	if readErr == nil && (key == "" || key == pc.ProxyKey) {
		return
	}
	delete(vars, "ANTHROPIC_API_KEY")
	if readErr == nil && key != pc.APIKey && k.savedAnthropicKey() != "" {
		k.sayWorkerKeepsItsOwn("ANTHROPIC_API_KEY", key)
	}
}

// fitSavedProxy: the worker's URL and key stay together.
func (k *keySetup) fitSavedProxy(pc config.ProviderConfig, vars, worker map[string]string, readErr error) {
	url, key := unquoted(worker["ANTHROPIC_BASE_URL"]), unquoted(worker["ANTHROPIC_API_KEY"])
	if readErr == nil && url == "" {
		return // the saved URL and key go there
	}
	if key != "" || url != pc.ProxyURL {
		delete(vars, "ANTHROPIC_API_KEY")
	}
	delete(vars, "ANTHROPIC_BASE_URL")
	k.keepLine(vars, worker, "ANTHROPIC_BASE_URL")
	k.keepLine(vars, worker, "ANTHROPIC_API_KEY")
	if readErr == nil && pc.ProxyURL != "" && (url != pc.ProxyURL || (key != "" && key != pc.ProxyKey)) {
		k.sayWorkerKeepsItsOwn("proxy URL and key", key)
	}
}

// fitNewURL reports whether the key in the worker must go: it belongs to the
// URL that the worker has now.
func (k *keySetup) fitNewURL(pc config.ProviderConfig, vars, worker map[string]string, readErr error) (removeKey bool) {
	url := unquoted(worker["ANTHROPIC_BASE_URL"])
	hidden := isMasked(url) && pc.ProxyURL == k.saved.ProxyURL
	if readErr == nil && (url == pc.ProxyURL || hidden) {
		if worker["ANTHROPIC_API_KEY"] != "" {
			delete(vars, "ANTHROPIC_API_KEY")
			k.keepLine(vars, worker, "ANTHROPIC_API_KEY")
		}
		return false
	}
	_, replaced := vars["ANTHROPIC_API_KEY"]
	return k.composeDir == "" && !replaced && (readErr != nil || worker["ANTHROPIC_API_KEY"] != "")
}

// keepLine is for Docker, where a key of LiteLLM that is not in vars leaves
// worker.env. The API changes only what it is sent.
func (k *keySetup) keepLine(vars, worker map[string]string, name string) {
	if value, ok := worker[name]; ok && k.composeDir != "" {
		vars[name] = value
	}
}

func (k *keySetup) sayWorkerKeepsItsOwn(what, key string) {
	why := "not the saved one"
	if key == "" || isMasked(key) {
		why = "and the CLI cannot see whether it is the saved one"
	}
	say("note", fmt.Sprintf("The worker keeps its own %s, %s. This sends the saved one: reposwarm config provider set %s", what, why, k.provider))
}

// say tells what the config has that this set-up did not use.
func (k *keySetup) say(pc config.ProviderConfig) {
	const give = "reposwarm config provider setup --non-interactive --provider "
	switch {
	case k.provider == config.ProviderAnthropic && !k.keyGiven && k.shellKey != "" && k.savedAnthropicKey() != "" && k.shellKey != k.saved.APIKey:
		say("warning", "ANTHROPIC_API_KEY in the shell is not the saved key and was not used. To use it: "+give+`anthropic --api-key "$ANTHROPIC_API_KEY"`)
	case k.provider == config.ProviderLiteLLM && !k.keyGiven && k.changesURL(pc.ProxyURL) && k.saved.ProxyKey != "":
		say("warning", "The saved proxy key belongs to the old URL, so it was removed and not sent to the new one. If the new one needs a key: "+give+"litellm --proxy-key <key>")
	case k.provider == config.ProviderLiteLLM && !k.keyGiven && pc.ProxyURL == "" && pc.ProxyKey != "":
		say("warning", "No proxy URL is saved, so the saved proxy key was not sent. Set both: "+give+"litellm --proxy-url <url> --proxy-key <key>")
	}
}

// printable returns vars with a key or URL that the user did not type now hidden.
func (k *keySetup) printable(vars map[string]string) map[string]string {
	shown := map[string]string{}
	for name, value := range vars {
		switch {
		case name == "ANTHROPIC_API_KEY" && (!k.keyGiven || k.fromShell):
			value = config.MaskedToken(value)
		case name == "ANTHROPIC_BASE_URL" && !k.urlGiven:
			value = config.RedactURL(value)
		}
		shown[name] = value
	}
	return shown
}

// removeWorkerKey removes the key of the old URL behind the API.
func removeWorkerKey(client *api.Client) error {
	var resp any
	if err := client.Delete(ctx(), "/workers/worker-1/env/ANTHROPIC_API_KEY", &resp); err != nil {
		return errors.New("the key of the old URL could not be removed, so the new URL was not sent; after a retry, run: " + unsetCommand("ANTHROPIC_API_KEY") + ": " + err.Error())
	}
	say("note", "Removed ANTHROPIC_API_KEY from the worker env: it belonged to the old proxy URL")
	return nil
}
