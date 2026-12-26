package commands

import (
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// The table in provider_keys.go, cell by cell: without Docker, with it, and with it
// when the provider changes.
func TestWhatHappensToTheWorkersURLAndKey(t *testing.T) {
	const send, keep, hold, ask = sendOurs, keepWorkers, holdBack, askURL
	type cells [3]keyMove // the worker has: no key, our key, another key
	type given struct{ url, key, saved bool }
	nothing, aURL, aKey, both := given{}, given{url: true}, given{key: true}, given{url: true, key: true}
	savedKey := given{key: true, saved: true} // 'provider set' gives it
	const urlAndKey, onlyURL, onlyKey, neither = "URL and key", "URL", "key", "nothing"
	all := func(move keyMove) cells { return cells{move, move, move} }

	tests := []struct {
		name      string
		provider  config.Provider
		workerURL owner
		haveOurs  string // what there is to send
		given     given
		want      cells
		docker    cells
		change    cells
	}{
		{"no URL", "anthropic", nobody, onlyKey, nothing, cells{send, send, keep}, cells{send, send, keep}, all(send)},
		{"no URL, a key given", "anthropic", nobody, onlyKey, aKey, all(send), all(send), all(send)},
		{"our proxy", "anthropic", ours, onlyKey, nothing, cells{send, send, hold}, cells{send, send, hold}, all(send)},
		{"our proxy, a key given", "anthropic", ours, onlyKey, aKey, all(send), all(send), all(send)},
		{"our proxy, no Anthropic key", "anthropic", ours, neither, nothing, cells{send, send, hold}, cells{send, send, hold}, cells{send, send, hold}},
		{"no URL, no Anthropic key", "anthropic", nobody, neither, nothing, cells{send, send, keep}, cells{send, send, keep}, cells{send, send, keep}},
		{"another URL", "anthropic", another, onlyKey, nothing, all(hold), all(hold), cells{send, hold, send}},
		{"another URL, 'provider set'", "anthropic", another, onlyKey, savedKey, all(hold), all(hold), cells{send, hold, send}},
		{"another URL, no Anthropic key", "anthropic", another, neither, nothing, all(hold), all(hold), all(hold)},
		{"another URL, a key given", "anthropic", another, onlyKey, aKey, all(hold), all(send), all(send)},

		{"this URL", "litellm", ours, urlAndKey, nothing, cells{send, send, keep}, cells{send, send, keep}, all(send)},
		{"this URL, and no proxy key", "litellm", ours, onlyURL, nothing, cells{send, send, keep}, cells{send, send, keep}, cells{send, send, keep}},
		{"this URL, given", "litellm", ours, urlAndKey, aURL, cells{send, send, keep}, cells{send, send, keep}, all(send)},
		{"this URL, a key given", "litellm", ours, urlAndKey, aKey, all(send), all(send), all(send)},
		{"this URL, 'no key' given", "litellm", ours, onlyURL, aKey, all(send), all(send), all(send)},
		{"no URL", "litellm", nobody, urlAndKey, nothing, all(send), all(send), all(send)},
		{"no URL, and no proxy key", "litellm", nobody, onlyURL, aURL, cells{send, send, hold}, all(send), all(send)},
		{"another URL", "litellm", another, urlAndKey, nothing, all(keep), all(keep), all(send)},
		{"another URL, a key given", "litellm", another, urlAndKey, aKey, all(ask), all(ask), all(send)},
		{"another URL, a URL given", "litellm", another, onlyURL, aURL, cells{send, send, hold}, all(send), all(send)},
		{"another URL, both given", "litellm", another, urlAndKey, both, all(send), all(send), all(send)},
		{"no URL here or there", "litellm", nobody, neither, nothing, all(hold), all(send), all(send)},
		{"no URL here, another there", "litellm", another, neither, nothing, all(keep), all(keep), cells{keep, send, keep}},
		{"no URL here, a key given for the one there", "litellm", another, onlyKey, aKey, all(send), all(send), all(send)},
	}
	for _, tc := range tests {
		for _, install := range []struct {
			name, composeDir string
			sameAsOld        bool
			want             cells
		}{{"no Docker", "", false, tc.want}, {"Docker", "/compose", true, tc.docker}, {"Docker, a switch", "/compose", false, tc.change}} {
			for i, workerKey := range []owner{nobody, ours, another} {
				k := keySetup{provider: tc.provider, composeDir: install.composeDir, sameAsOld: install.sameAsOld,
					urlGiven: tc.given.url, keyGiven: tc.given.key, onlySaved: tc.given.saved}
				sendsURL := tc.haveOurs == urlAndKey || tc.haveOurs == onlyURL
				sendsKey := tc.haveOurs == urlAndKey || tc.haveOurs == onlyKey
				if got := k.decide(tc.workerURL, workerKey, sendsURL, sendsKey); got != install.want[i] {
					t.Errorf("%s, %s, %s, key %d: %d, want %d", tc.provider, tc.name, install.name, workerKey, got, install.want[i])
				}
			}
		}
	}
}
