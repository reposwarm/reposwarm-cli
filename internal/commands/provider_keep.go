package commands

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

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

// keySetup is what a provider command does to the Anthropic key and to the URL
// and key of a LiteLLM proxy. A key stays with its provider and its URL.
type keySetup struct {
	provider   config.Provider
	sameAsOld  bool                  // no change of provider
	saved      config.ProviderConfig // before this command
	keyGiven   bool                  // the user gave a key now, or said that there is none
	urlGiven   bool
	onlySaved  bool   // the URL and key given are the saved ones: 'provider set'
	fromShell  bool   // the key given is shellKey
	shellKey   string // ANTHROPIC_API_KEY of the shell, "" when it is a proxy's or a gateway's
	composeDir string // "" without Docker: the worker env is behind the API

	// Set by fitWorker.
	worker    map[string]string // what the worker has
	move      keyMove
	noURL     bool // LiteLLM without a URL, here and in the worker
	told      bool // the output says already what to do with its key and URL
	unchecked bool // the worker's key may not be for its URL: no inference check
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
	return k.urlGiven && !sameAddress(proxyURL, k.saved.ProxyURL)
}

// say tells what the config has that this set-up did not use.
func (k *keySetup) say(pc config.ProviderConfig) {
	const give = "reposwarm config provider setup --non-interactive --provider "
	switch {
	case k.provider == config.ProviderAnthropic && !k.keyGiven && k.shellKey != "" && k.savedAnthropicKey() != "" && k.shellKey != k.saved.APIKey:
		say("warning", "ANTHROPIC_API_KEY in the shell is not the saved key and was not used. To use it: "+give+`anthropic --api-key "$ANTHROPIC_API_KEY"`)
	case k.provider == config.ProviderAnthropic && pc.APIKey == "" && os.Getenv("ANTHROPIC_API_KEY") != pc.ProxyKey && os.Getenv("ANTHROPIC_API_KEY") != "" && config.IsGateway(os.Getenv("ANTHROPIC_BASE_URL")):
		say("warning", "ANTHROPIC_API_KEY in the shell was not used: next to ANTHROPIC_BASE_URL in the shell it is a gateway's key. If it is your Anthropic key: "+give+`anthropic --api-key "$ANTHROPIC_API_KEY"`+". To use the gateway: "+give+`litellm --proxy-url "$ANTHROPIC_BASE_URL" --proxy-key "$ANTHROPIC_API_KEY"`)
	case k.provider == config.ProviderLiteLLM && !k.keyGiven && pc.ProxyKey == "" && k.saved.ProxyKey != "":
		say("warning", "The saved proxy key is not known to be for this URL, so it is no longer saved and was not sent. If the proxy needs a key: "+give+"litellm --proxy-key <key>")
	case k.noURL, k.provider == config.ProviderLiteLLM && !k.keyGiven && pc.ProxyURL == "" && pc.ProxyKey != "":
		say("warning", "No proxy URL is saved, so no proxy key was sent: without a URL it can go to Anthropic. Give both: "+give+"litellm --proxy-url <url> --proxy-key <key>")
	}
}

// printable returns vars with a key or URL that the user did not type now hidden.
func (k *keySetup) printable(vars map[string]string) map[string]string {
	shown := maps.Clone(vars)
	areWorkers := k.move != sendOurs // what stays there, not what was given
	if _, ok := vars["ANTHROPIC_API_KEY"]; ok && (!k.keyGiven || k.fromShell || areWorkers) {
		shown["ANTHROPIC_API_KEY"] = "<the saved key>"
	}
	if url, ok := vars["ANTHROPIC_BASE_URL"]; ok && (!k.urlGiven || areWorkers) {
		shown["ANTHROPIC_BASE_URL"] = config.RedactURL(url)
	}
	return shown
}
