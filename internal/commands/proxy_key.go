package commands

import (
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// The worker reads LiteLLM's proxy key and Anthropic's own key from the same
// variable, ANTHROPIC_API_KEY. It is a proxy key while ANTHROPIC_BASE_URL is
// set: once that URL is gone, the worker would send it to Anthropic.

// holdsProxyKey reports whether ANTHROPIC_API_KEY in a worker.env is the key
// of a LiteLLM proxy: it is the saved proxy key, or it sits next to the URL of
// one. A URL counts when the provider was litellm, or when it is the saved
// one ('config set provider' changes only the config). Any other URL and key
// were set by hand for something else.
func holdsProxyKey(env map[string]string, oldProvider string) bool {
	key, url := strings.Trim(env["ANTHROPIC_API_KEY"], `"'`), strings.Trim(env["ANTHROPIC_BASE_URL"], `"'`)
	if key == "" {
		return false
	}
	saved := savedProviderConfig()
	return key == saved.ProxyKey ||
		(url != "" && (oldProvider == string(config.ProviderLiteLLM) || url == saved.ProxyURL))
}

func sayAnthropicKeyNeeded() {
	say("warning", "The LiteLLM proxy key is not used for Anthropic. Set an Anthropic key: reposwarm config provider setup --provider anthropic --api-key <key>")
}

// maskedByAPI hides a value the way the API does in its answers.
func maskedByAPI(value string) string {
	if len(value) > 8 {
		return value[:4] + "..." + value[len(value)-4:]
	}
	return "***"
}

// dropProxyBehindAPI removes a LiteLLM proxy URL and its key from the worker
// env behind the API. Call it on a change to anthropic, before the new values
// are sent. newKey says that they hold an Anthropic key. With Docker (quiet)
// the worker reads worker.env and the API only has a copy, so nothing is said.
func dropProxyBehindAPI(client *api.Client, oldProvider string, newKey, quiet bool) {
	tell := func(msg string) {
		if !quiet {
			say("warning", msg)
		}
	}
	saved := savedProviderConfig()
	wasLiteLLM := oldProvider == string(config.ProviderLiteLLM)
	env, err := workerEnvBehindAPI(client)
	if err != nil {
		if wasLiteLLM || saved.ProxyURL != "" {
			tell("Could not check the worker for LiteLLM settings, so it may still use the proxy. When the API works, look for ANTHROPIC_BASE_URL in: reposwarm config worker-env list")
		}
		return // both stay, so a proxy key still goes to the proxy
	}
	key, hasKey := env["ANTHROPIC_API_KEY"]
	url, hasURL := env["ANTHROPIC_BASE_URL"]
	isProxyKey := hasKey && saved.ProxyKey != "" && key == maskedByAPI(saved.ProxyKey)
	isProxyURL := hasURL && (wasLiteLLM || (saved.ProxyURL != "" && url == maskedByAPI(saved.ProxyURL)))
	if !isProxyURL && !isProxyKey {
		return // a URL set by hand for something else stays, as holdsProxyKey says
	}
	if hasKey && !isProxyKey && !newKey {
		// Without Docker a switch to a proxy leaves the user's Anthropic key.
		tell("The worker still uses the proxy: its key may be the proxy's or your own Anthropic key, so nothing was removed. " +
			"If it is the proxy's: reposwarm config provider setup --provider anthropic --api-key <key>. " +
			"If it is your own: reposwarm config worker-env unset ANTHROPIC_BASE_URL")
		return
	}

	// The key first: without its URL it would go to Anthropic.
	var removed []string
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"} {
		if _, ok := env[name]; !ok {
			continue
		}
		var resp any
		if err := client.Delete(ctx(), "/workers/worker-1/env/"+api.PathSegment(name), &resp); err != nil {
			fix := "reposwarm config worker-env unset ANTHROPIC_BASE_URL"
			if hasKey && !newKey {
				fix = "reposwarm config worker-env unset ANTHROPIC_API_KEY, then " + fix
			}
			tell("Could not remove the LiteLLM settings, so the worker still uses the proxy. Run: " + fix)
			return
		}
		removed = append(removed, name)
	}
	if quiet {
		return
	}
	say("note", "Removed the LiteLLM settings from the worker env: "+strings.Join(removed, ", "))
	if hasKey && !newKey {
		sayAnthropicKeyNeeded()
	}
}
