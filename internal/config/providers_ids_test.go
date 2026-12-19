package config

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"testing"
)

// embeddedProvidersSHA256 pins the embedded providers.json to reposwarm-api's
// src/providers.json (main 1b26df0). The two files are byte-identical.
//
// To refresh after the API bundle changes:
//
//	curl -sSf https://raw.githubusercontent.com/reposwarm/reposwarm-api/main/src/providers.json \
//	  -o internal/config/providers.json
//	sha256sum internal/config/providers.json   # paste the hash below
//
// then update knownGoodModels to match the new table.
const embeddedProvidersSHA256 = "0c0ddc302cfedf7b26643be3536b52f02b333874c6035b2cc25a885aabff9810"

// knownGoodModels is the agreed model table, per provider: alias -> ID. Every
// ID is accepted by the worker's validator (reposwarm/reposwarm src/model_ids.py).
var knownGoodModels = map[Provider]map[string]string{
	ProviderAnthropic: {
		"sonnet":     "claude-sonnet-5-5",
		"opus":       "claude-opus-5-5",
		"haiku":      "claude-haiku-5-5",
		"fable":      "claude-fable-5-2",
		"sonnet-4.6": "claude-sonnet-4-6",
		"opus-4.6":   "claude-opus-4-6",
	},
	ProviderBedrock: {
		"sonnet":     "us.anthropic.claude-sonnet-5-5",
		"opus":       "us.anthropic.claude-opus-5-5",
		"haiku":      "us.anthropic.claude-haiku-5-5",
		"fable":      "us.anthropic.claude-fable-5-2",
		"sonnet-4.6": "us.anthropic.claude-sonnet-4-6",
		"opus-4.6":   "us.anthropic.claude-opus-4-6-v1",
	},
	ProviderLiteLLM: {
		"sonnet":     "claude-sonnet-5-5",
		"opus":       "claude-opus-5-5",
		"haiku":      "claude-haiku-5-5",
		"fable":      "claude-fable-5-2",
		"sonnet-4.6": "claude-sonnet-4-6",
		"opus-4.6":   "claude-opus-4-6",
	},
}

var knownGoodSmallModels = map[Provider]string{
	ProviderAnthropic: "claude-haiku-5-5",
	ProviderBedrock:   "us.anthropic.claude-haiku-5-5",
	ProviderLiteLLM:   "claude-haiku-5-5",
}

// neverShip lists retired and fake IDs that older bundles shipped.
var neverShip = []string{
	"claude-sonnet-4-20250514", "claude-opus-4-20250514", "claude-3-7-sonnet-20250219",
	"claude-3-5-sonnet-20241022", "claude-3-5-sonnet-20240620", "claude-3-5-haiku-20241022",
	"claude-3-opus-20240229", "claude-3-sonnet-20240229", "claude-3-haiku-20240307",
	"claude-haiku-4-5-20241022", "us.anthropic.claude-opus-4-6", "us.anthropic.claude-opus-4-6-v1:0",
	"us.anthropic.claude-haiku-4-5", "us.anthropic.claude-sonnet-4-20250514-v1:0",
	"us.anthropic.claude-3-5-sonnet-20241022-v2:0", "sonnet-3.5",
}

func TestEmbeddedProvidersMatchAPIBundle(t *testing.T) {
	data, err := embeddedProviders.ReadFile("providers.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != embeddedProvidersSHA256 {
		t.Errorf("embedded providers.json sha256 = %s, want %s (copy reposwarm-api src/providers.json; see the comment above embeddedProvidersSHA256)", got, embeddedProvidersSHA256)
	}
}

func TestEmbeddedModelIDsAreKnownGood(t *testing.T) {
	pf, err := loadEmbeddedProviders()
	if err != nil {
		t.Fatal(err)
	}
	for provider, want := range knownGoodModels {
		b, ok := pf.Providers[string(provider)]
		if !ok {
			t.Fatalf("provider %s missing from embedded bundle", provider)
		}
		if len(b.Models) != len(want) {
			t.Errorf("%s: %d aliases, want %d (%v)", provider, len(b.Models), len(want), sortedKeys(b.Models))
		}
		for alias, id := range b.Models {
			if want[alias] != id {
				t.Errorf("%s: alias %s = %q, want %q", provider, alias, id, want[alias])
			}
			if reason := RetiredModelReason(id); reason != "" {
				t.Errorf("%s: alias %s: %s", provider, alias, reason)
			}
		}
		if _, ok := b.Models[b.Default]; !ok {
			t.Errorf("%s: defaultModel %q is not an alias", provider, b.Default)
		}
		if b.SmallMod != knownGoodSmallModels[provider] {
			t.Errorf("%s: defaultSmallModel = %q, want %q", provider, b.SmallMod, knownGoodSmallModels[provider])
		}
		for _, bad := range neverShip {
			for alias, id := range b.Models {
				if id == bad || alias == bad {
					t.Errorf("%s: alias %s ships never-ship ID %s", provider, alias, bad)
				}
			}
			if b.SmallMod == bad {
				t.Errorf("%s: defaultSmallModel is never-ship ID %s", provider, bad)
			}
		}
	}
}

func TestEveryAliasResolvesToKnownGood(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no ~/.reposwarm: use the embedded bundle
	ResetProvidersCache()
	t.Cleanup(ResetProvidersCache)

	for provider, want := range knownGoodModels {
		for alias, id := range want {
			if got := ResolveModel(alias, provider, nil); got != id {
				t.Errorf("ResolveModel(%q, %s) = %q, want %q", alias, provider, got, id)
			}
		}
		if got := DefaultSmallModel(provider); got != knownGoodSmallModels[provider] {
			t.Errorf("DefaultSmallModel(%s) = %q, want %q", provider, got, knownGoodSmallModels[provider])
		}
		vars := WorkerEnvVars(&ProviderConfig{Provider: provider}, DefaultConfig().DefaultModel)
		for _, key := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_SMALL_FAST_MODEL"} {
			if reason := RetiredModelReason(vars[key]); reason != "" || vars[key] == "" {
				t.Errorf("%s default worker env %s = %q %s", provider, key, vars[key], reason)
			}
		}
	}
	if (&Config{}).EffectiveModel() != DefaultModelID || DefaultConfig().DefaultModel != DefaultModelID {
		t.Errorf("code default model is not %s", DefaultModelID)
	}
}

func TestRetiredModelReason(t *testing.T) {
	for _, id := range neverShip {
		if RetiredModelReason(id) == "" {
			t.Errorf("RetiredModelReason(%q) = \"\", want a reason", id)
		}
	}
	for _, ids := range knownGoodModels {
		for _, id := range ids {
			if r := RetiredModelReason(id); r != "" {
				t.Errorf("RetiredModelReason(%q) = %q, want \"\"", id, r)
			}
		}
	}
	for _, id := range []string{
		"", "custom-proxy-model", "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		"global.anthropic.claude-sonnet-4-6", "claude-sonnet-4-5-20250929",
		"arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc",
	} {
		if r := RetiredModelReason(id); r != "" {
			t.Errorf("RetiredModelReason(%q) = %q, want \"\"", id, r)
		}
	}
	if r := RetiredModelReason("claude-haiku-4-5-20241022"); !strings.Contains(r, "not a real model") {
		t.Errorf("fake ID reason = %q", r)
	}
	if r := RetiredModelReason("anthropic.claude-3-haiku-20240307-v1:0"); !strings.Contains(r, "retired") {
		t.Errorf("Bedrock retired ID reason = %q", r)
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
