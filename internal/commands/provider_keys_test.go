package commands

import (
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// The table in provider_keys.go, cell by cell: without Docker, then with it.
func TestWhatHappensToTheWorkersURLAndKey(t *testing.T) {
	const send, keep, hold, ask = sendOurs, keepWorkers, holdBack, askURL
	type cells [3]keyMove // the worker has: no key, our key, another key
	type given struct{ url, key bool }
	nothing, aURL, aKey, both := given{}, given{url: true}, given{key: true}, given{true, true}
	const urlAndKey, onlyURL, onlyKey, neither = "URL and key", "URL", "key", "nothing"

	tests := []struct {
		name      string
		provider  config.Provider
		workerURL owner
		haveOurs  string // what there is to send
		given     given
		want      cells
		docker    cells
	}{
		{"no URL", "anthropic", nobody, onlyKey, nothing, cells{send, send, keep}, cells{send, send, keep}},
		{"no URL, a key given", "anthropic", nobody, onlyKey, aKey, cells{send, send, send}, cells{send, send, send}},
		{"our proxy", "anthropic", ours, onlyKey, nothing, cells{send, send, hold}, cells{send, send, hold}},
		{"our proxy, a key given", "anthropic", ours, onlyKey, aKey, cells{send, send, send}, cells{send, send, send}},
		{"our proxy, no Anthropic key", "anthropic", ours, neither, nothing, cells{send, send, hold}, cells{send, send, hold}},
		{"no URL, no Anthropic key", "anthropic", nobody, neither, nothing, cells{send, send, keep}, cells{send, send, keep}},
		{"another URL", "anthropic", another, onlyKey, nothing, cells{hold, hold, hold}, cells{send, send, hold}},
		{"another URL, a key given", "anthropic", another, onlyKey, aKey, cells{hold, hold, hold}, cells{send, send, send}},

		{"this URL", "litellm", ours, urlAndKey, nothing, cells{send, send, keep}, cells{send, send, keep}},
		{"this URL, given", "litellm", ours, urlAndKey, aURL, cells{send, send, keep}, cells{send, send, keep}},
		{"this URL, a key given", "litellm", ours, urlAndKey, aKey, cells{send, send, send}, cells{send, send, send}},
		{"this URL, 'no key' given", "litellm", ours, onlyURL, aKey, cells{send, send, send}, cells{send, send, send}},
		{"no URL", "litellm", nobody, urlAndKey, nothing, cells{send, send, send}, cells{send, send, send}},
		{"no URL, and no proxy key", "litellm", nobody, onlyURL, aURL, cells{send, send, hold}, cells{send, send, send}},
		{"another URL", "litellm", another, urlAndKey, nothing, cells{keep, keep, keep}, cells{keep, keep, keep}},
		{"another URL, a key given", "litellm", another, urlAndKey, aKey, cells{ask, ask, ask}, cells{ask, ask, ask}},
		{"another URL, a URL given", "litellm", another, onlyURL, aURL, cells{send, send, hold}, cells{send, send, send}},
		{"another URL, both given", "litellm", another, urlAndKey, both, cells{send, send, send}, cells{send, send, send}},
		{"no URL here or there", "litellm", nobody, neither, nothing, cells{hold, hold, hold}, cells{send, send, send}},
		{"no URL here, another there", "litellm", another, neither, nothing, cells{keep, keep, keep}, cells{keep, keep, keep}},
		{"no URL here, a key given for the one there", "litellm", another, onlyKey, aKey, cells{send, send, send}, cells{send, send, send}},
	}
	for _, tc := range tests {
		for composeDir, want := range map[string]cells{"": tc.want, "/compose": tc.docker} {
			for i, workerKey := range []owner{nobody, ours, another} {
				k := keySetup{provider: tc.provider, composeDir: composeDir, urlGiven: tc.given.url, keyGiven: tc.given.key}
				sendsURL := tc.haveOurs == urlAndKey || tc.haveOurs == onlyURL
				sendsKey := tc.haveOurs == urlAndKey || tc.haveOurs == onlyKey
				if got := k.decide(tc.workerURL, workerKey, sendsURL, sendsKey); got != want[i] {
					t.Errorf("%s, %s, Docker %q, key %d: %d, want %d", tc.provider, tc.name, composeDir, workerKey, got, want[i])
				}
			}
		}
	}
}
