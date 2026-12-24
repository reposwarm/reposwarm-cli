package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The API sends ANTHROPIC_SMALL_FAST_MODEL to the provider as it is, so an
// alias must be resolved before it goes to the worker env.
func TestWorkerEnvVarsResolveTheSmallModel(t *testing.T) {
	ResetProvidersCache()
	t.Cleanup(ResetProvidersCache)
	t.Setenv("HOME", t.TempDir()) // built-in provider table, no API

	tests := []struct {
		name     string
		provider Provider
		small    string
		pins     map[string]string
		want     string
	}{
		{"alias on bedrock", ProviderBedrock, "haiku", nil, "us.anthropic.claude-haiku-5-5"},
		{"alias on anthropic", ProviderAnthropic, "haiku", nil, "claude-haiku-5-5"},
		{"a pinned alias", ProviderBedrock, "haiku", map[string]string{"haiku": "pinned"}, "pinned"},
		{"a full ID", ProviderBedrock, "my-model", nil, "my-model"},
		{"not set", ProviderBedrock, "", nil, "us.anthropic.claude-haiku-5-5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pc := &ProviderConfig{Provider: tc.provider, SmallModel: tc.small, ModelPins: tc.pins}
			if got := WorkerEnvVars(pc, "sonnet")["ANTHROPIC_SMALL_FAST_MODEL"]; got != tc.want {
				t.Errorf("ANTHROPIC_SMALL_FAST_MODEL = %q, want %q", got, tc.want)
			}
		})
	}
}

// An API server's table can hold an alias that Bedrock does not have. A
// model that is not set must not match that gap.
func TestModelForProviderKeepsAnUnsetModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Cleanup(ResetProvidersCache)
	pf, err := loadEmbeddedProviders()
	if err != nil {
		t.Fatal(err)
	}
	pf.Providers["anthropic"].Models["new-model"] = "claude-new"
	data, err := json.Marshal(pf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".reposwarm"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".reposwarm", "providers.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ResetProvidersCache()

	if got := ModelForProvider("", ProviderBedrock, ProviderAnthropic, nil); got != "" {
		t.Errorf("ModelForProvider(\"\") = %q, want it unset", got)
	}
}
