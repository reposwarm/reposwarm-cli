package commands

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// The worker reads LiteLLM's proxy key and Anthropic's own key from the same
// variable, ANTHROPIC_API_KEY. It is a proxy key while ANTHROPIC_BASE_URL is
// set: once that URL is gone, the worker would send it to Anthropic.

// holdsProxyKey reports whether ANTHROPIC_API_KEY in a worker.env is the saved
// key of the LiteLLM proxy.
func holdsProxyKey(env map[string]string) bool {
	key := unquoted(env["ANTHROPIC_API_KEY"])
	return key != "" && key == savedProviderConfig().ProxyKey
}

// holdsUnknownKey reports whether another key sits next to a base URL. It can
// be a newer key of that proxy, or the user's Anthropic key.
func holdsUnknownKey(env map[string]string) bool {
	return unquoted(env["ANTHROPIC_API_KEY"]) != "" && unquoted(env["ANTHROPIC_BASE_URL"]) != "" && !holdsProxyKey(env)
}

func unquoted(value string) string { return strings.Trim(value, `"'`) }

func sayUnknownKeyStays() {
	say("warning", "The worker still uses the URL in ANTHROPIC_BASE_URL. The CLI cannot tell whether ANTHROPIC_API_KEY belongs to it or is your Anthropic key, so both stay. To use Anthropic, remove the URL, set your Anthropic key if it is not that one yet, then restart the worker:")
	say("note", "  "+unsetCommand("ANTHROPIC_BASE_URL"))
	if os.Getenv("ANTHROPIC_API_KEY") != "" { // it would replace one that is not saved
		say("note", "  "+giveAnthropicKeyCommand)
		return
	}
	say("note", "  "+setAnthropicKeyCommand)
}

const (
	giveAnthropicKeyCommand = "reposwarm config provider setup --non-interactive --provider anthropic --api-key <your Anthropic key>"

	setAnthropicKeyCommand = "reposwarm config worker-env set ANTHROPIC_API_KEY <your Anthropic key>"
	clearProxyKeyCommand   = "reposwarm config set proxyKey ''"
)

// sayAnthropicKeyNeeded follows a switch to Anthropic that left the worker with
// no key.
func sayAnthropicKeyNeeded() {
	why := ""
	switch saved := savedProviderConfig(); {
	case saved.ProxyKey == "":
	case saved.ProxyKey == saved.APIKey:
		why = " The key saved for Anthropic is also saved as the LiteLLM proxy key, so it is not used. In a Docker install the next switch to Anthropic removes it again if you set the same key."
	default:
		why = " The LiteLLM proxy key is not used for Anthropic."
	}
	say("warning", "The CLI sees no Anthropic key in the worker env."+why+" Set one, then restart the worker:")
	say("note", "  "+setAnthropicKeyCommand)
}

// sayWhatASwitchLeaves follows a provider command without Docker, after vars were
// sent. writeErr says that not all of them arrived; client is nil when there is
// no API.
// It names what the other providers left there, and the commands that finish the
// switch. told says that the output did so already for the key and the URL, which
// fitWorker decides on.
func sayWhatASwitchLeaves(client *api.Client, oldProvider, provider string, vars map[string]string, writeErr error, told bool) {
	isSwitch := oldProvider != provider
	needsKey := !told && provider == string(config.ProviderAnthropic) && (vars["ANTHROPIC_API_KEY"] == "" || writeErr != nil)
	if !isSwitch && !needsKey {
		return
	}
	var env map[string]string
	err := writeErr
	if client != nil {
		env, err = workerEnvBehindAPI(client)
	}
	if err != nil {
		if client != nil && isSwitch {
			say("warning", fmt.Sprintf("Could not look for settings of %s that the worker still has: %v. When the API works, see what is there: reposwarm config worker-env list", oldProvider, err))
		}
		if needsKey {
			say("warning", "The CLI cannot see whether the worker has an Anthropic key or a proxy URL. When the API works, remove such a URL, then set a key if there is none:")
			say("note", "  "+unsetCommand("ANTHROPIC_BASE_URL"))
			say("note", "  "+setAnthropicKeyCommand)
		}
		return
	}
	var left []string
	hasKey, hasURL := env["ANTHROPIC_API_KEY"] != "", env["ANTHROPIC_BASE_URL"] != ""
	urlFirst := needsKey && isGateway(unquoted(env["ANTHROPIC_BASE_URL"]))
	for name := range env {
		_, isNew := vars[name]
		isPair := name == "ANTHROPIC_API_KEY" || name == "ANTHROPIC_BASE_URL"
		if isNew || (told && isPair) || (urlFirst && name == "ANTHROPIC_BASE_URL") {
			continue
		}
		for owner, keys := range providerExclusiveVars {
			if owner != provider && slices.Contains(keys, name) {
				left = append(left, name)
			}
		}
	}
	slices.Sort(left)

	if urlFirst && hasKey {
		sayUnknownKeyStays()
	} else if urlFirst {
		say("warning", "The worker has a proxy URL in ANTHROPIC_BASE_URL, and an Anthropic key would go there. Remove the URL first:")
		say("note", "  "+unsetCommand("ANTHROPIC_BASE_URL"))
		sayAnthropicKeyNeeded()
	} else if needsKey && !hasKey {
		sayAnthropicKeyNeeded()
	} else if needsKey && (isSwitch || writeErr != nil) {
		say("warning", "ANTHROPIC_API_KEY in the worker env may be a LiteLLM proxy's key. If it is not your Anthropic key, set that first:")
		say("note", "  "+setAnthropicKeyCommand)
	}
	if !isSwitch {
		return
	}
	if !told && provider == string(config.ProviderLiteLLM) && !hasURL {
		say("warning", "The CLI sees no LiteLLM URL in the worker env, and without one a key there can go to Anthropic. Give the URL first:")
		say("note", "  reposwarm config provider setup --non-interactive --provider litellm --proxy-url <url> --proxy-key <key>")
		if len(left) > 0 {
			say("note", "Until then keep what the worker still has: "+strings.Join(left, ", ")+". After that, remove it with 'worker-env unset' and restart the worker")
		}
		return
	}
	if len(left) > 0 {
		say("warning", "Still in the worker env, so the worker may keep using it: "+strings.Join(left, ", ")+". Nothing was removed. To remove what you do not need, then restart the worker:")
		for _, key := range left {
			say("note", "  reposwarm config worker-env unset "+key)
		}
	}
}
