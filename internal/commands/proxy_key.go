package commands

import (
	"fmt"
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
	say("warning", "The worker still uses the URL in ANTHROPIC_BASE_URL. The CLI cannot tell whether ANTHROPIC_API_KEY belongs to it or is your Anthropic key, so both stay. To use Anthropic, set your Anthropic key if it is not that one yet, remove the URL, then restart the worker:")
	say("note", "  "+setAnthropicKeyCommand)
	say("note", "  reposwarm config worker-env unset ANTHROPIC_BASE_URL")
}

const (
	setAnthropicKeyCommand = "reposwarm config worker-env set ANTHROPIC_API_KEY <your Anthropic key>"
	clearProxyKeyCommand   = "reposwarm config set proxyKey ''"
)

func sayAnthropicKeyNeeded() {
	say("warning", "The LiteLLM proxy key is not used for Anthropic. Set an Anthropic key, then restart the worker:")
	say("note", "  "+setAnthropicKeyCommand)
	if saved := savedProviderConfig(); saved.APIKey != "" && saved.APIKey == saved.ProxyKey {
		say("note", "The saved Anthropic key is the saved proxy key too. If it is right for Anthropic, run '"+clearProxyKeyCommand+"', then: reposwarm config provider set anthropic")
	}
}

// sayWhatASwitchLeaves follows a switch without Docker, after vars were sent.
// writeErr says that not all of them arrived.
// The API shows its values masked, so the CLI cannot tell whose a key is and
// removes none: it names what the other providers left there, and the commands
// that finish the switch.
func sayWhatASwitchLeaves(client *api.Client, oldProvider, provider string, vars map[string]string, writeErr error) {
	if oldProvider == provider {
		return
	}
	var env struct {
		Entries []struct {
			Key    string `json:"key"`
			Source string `json:"source"`
			Set    bool   `json:"set"`
		} `json:"entries"`
	}
	if err := client.Get(ctx(), "/workers/worker-1/env", &env); err != nil {
		say("warning", fmt.Sprintf("Could not look for settings of %s that the worker still has: %v. When the API works, see what is there: reposwarm config worker-env list", oldProvider, err))
		return
	}
	var left []string
	hasKey := false
	for _, entry := range env.Entries {
		if !entry.Set || entry.Source != ".env" { // the API cannot remove one of its own environment
			continue
		}
		hasKey = hasKey || entry.Key == "ANTHROPIC_API_KEY"
		if _, isNew := vars[entry.Key]; isNew {
			continue
		}
		for owner, keys := range providerExclusiveVars {
			if owner != provider && slices.Contains(keys, entry.Key) {
				left = append(left, entry.Key)
			}
		}
	}
	slices.Sort(left)

	// The key first: without the URL it would go to Anthropic.
	needsKey := provider == string(config.ProviderAnthropic) && (vars["ANTHROPIC_API_KEY"] == "" || writeErr != nil) && hasKey &&
		(oldProvider == string(config.ProviderLiteLLM) || slices.Contains(left, "ANTHROPIC_BASE_URL"))
	if needsKey {
		say("warning", "ANTHROPIC_API_KEY in the worker env may be the LiteLLM proxy's key. Set your Anthropic key first:")
		say("note", "  "+setAnthropicKeyCommand)
	}
	if len(left) > 0 {
		say("warning", "Still in the worker env, so the worker may keep using it: "+strings.Join(left, ", ")+". Nothing was removed. To remove what you do not need, then restart the worker:")
		for _, key := range left {
			say("note", "  reposwarm config worker-env unset "+key)
		}
	}
}
