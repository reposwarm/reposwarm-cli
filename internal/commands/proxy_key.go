package commands

import (
	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// The worker reads LiteLLM's proxy key and Anthropic's own key from the same
// variable, ANTHROPIC_API_KEY. It is a proxy key while ANTHROPIC_BASE_URL is
// set: once that URL is gone, the worker would send it to Anthropic.

// holdsProxyKey reports whether ANTHROPIC_API_KEY in a worker.env is the key
// of a LiteLLM proxy. 'config provider set litellm' with no saved URL writes
// the key alone; then the saved key tells.
func holdsProxyKey(env map[string]string, oldProvider string) bool {
	if env["ANTHROPIC_API_KEY"] == "" {
		return false
	}
	if env["ANTHROPIC_BASE_URL"] != "" {
		return true
	}
	cfg, err := config.LoadFile()
	return err == nil && oldProvider == string(config.ProviderLiteLLM) &&
		env["ANTHROPIC_API_KEY"] == cfg.ProviderConfig.ProxyKey
}

func sayAnthropicKeyNeeded() {
	say("warning", "The LiteLLM proxy key is not used for Anthropic. Set an Anthropic key: reposwarm config provider setup --provider anthropic --api-key <key>")
}

// dropProxyBehindAPI removes a LiteLLM proxy URL and its key from the worker
// env behind the API. Call it on a change to anthropic, before the new values
// are sent. newKey says that they hold an Anthropic key. With Docker (quiet)
// the worker reads worker.env and the API only has a copy, so nothing is said.
func dropProxyBehindAPI(client *api.Client, newKey, quiet bool) {
	var env struct {
		Entries []struct {
			Key    string `json:"key"`
			Source string `json:"source"`
			Set    bool   `json:"set"`
		} `json:"entries"`
	}
	if err := client.Get(ctx(), "/workers/worker-1/env", &env); err != nil {
		return // both stay, so the key still goes to the proxy
	}
	inFile := map[string]bool{}
	for _, entry := range env.Entries {
		inFile[entry.Key] = entry.Set && entry.Source == ".env"
	}
	if !inFile["ANTHROPIC_BASE_URL"] {
		return
	}

	// The key first: without its URL it would go to Anthropic.
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"} {
		if !inFile[key] {
			continue
		}
		var resp any
		if err := client.Delete(ctx(), "/workers/worker-1/env/"+api.PathSegment(key), &resp); err != nil {
			if !quiet {
				say("warning", "Could not remove the LiteLLM settings, so the worker still uses the proxy. Run both: reposwarm config worker-env unset ANTHROPIC_API_KEY; reposwarm config worker-env unset ANTHROPIC_BASE_URL")
			}
			return
		}
	}
	if inFile["ANTHROPIC_API_KEY"] && !newKey && !quiet {
		sayAnthropicKeyNeeded()
	}
}
