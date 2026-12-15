package commands

import (
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

func TestSavedModelChecksFlagRetiredConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)

	cfg := &config.Config{DefaultModel: "sonnet-3.5"}
	cfg.ProviderConfig.Provider = config.ProviderBedrock
	cfg.ProviderConfig.SmallModel = "claude-haiku-4-5-20241022"
	cfg.ProviderConfig.ModelPins = map[string]string{
		"sonnet": "us.anthropic.claude-sonnet-4-20250514-v1:0",
		"opus":   "us.anthropic.claude-opus-5-5",
	}
	checks := savedModelChecks(cfg)
	want := map[string]string{
		"Model: defaultModel": "reposwarm config model set sonnet",
		"Model: smallModel":   "reposwarm config set smallModel us.anthropic.claude-haiku-5-5",
		"Model: pin sonnet":   "reposwarm config model pin",
	}
	if len(checks) != len(want) {
		t.Fatalf("got %d checks, want %d: %+v", len(checks), len(want), checks)
	}
	for _, c := range checks {
		if c.Status != "fail" || !strings.Contains(c.Message, want[c.Name]) {
			t.Errorf("%s: %s %q, want fail with %q", c.Name, c.Status, c.Message, want[c.Name])
		}
	}
	if acts := buildRecommendedActions(checks); len(acts) != 3 {
		t.Errorf("recommended actions = %+v, want 3", acts)
	}

	if got := savedModelChecks(&config.Config{DefaultModel: config.DefaultModelID}); len(got) != 0 {
		t.Errorf("current model flagged: %+v", got)
	}
}

func TestWorkerEnvModelChecksFlagRetiredEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)

	env := map[string]string{
		"ANTHROPIC_MODEL":              "claude-sonnet-5-5",
		"ANTHROPIC_SMALL_FAST_MODEL":   "claude-haiku-4-5-20241022",
		"ANTHROPIC_DEFAULT_OPUS_MODEL": "claude-opus-4-20250514",
	}
	checks := workerEnvModelChecks(config.ProviderAnthropic, env)
	want := map[string]string{
		"Model: ANTHROPIC_SMALL_FAST_MODEL":   "is not a real model ID. Fix: reposwarm config worker-env set ANTHROPIC_SMALL_FAST_MODEL claude-haiku-5-5",
		"Model: ANTHROPIC_DEFAULT_OPUS_MODEL": "is retired. Fix: reposwarm config worker-env set ANTHROPIC_DEFAULT_OPUS_MODEL claude-opus-5-5",
	}
	if len(checks) != len(want) {
		t.Fatalf("got %d checks, want %d: %+v", len(checks), len(want), checks)
	}
	for _, c := range checks {
		if !strings.Contains(c.Message, want[c.Name]) {
			t.Errorf("%s: %q, want %q", c.Name, c.Message, want[c.Name])
		}
	}
}

func TestConfigSetRejectsRetiredModel(t *testing.T) {
	cfg := config.DefaultConfig()
	if err := config.Set(cfg, "defaultModel", "claude-3-5-sonnet-20241022"); err == nil {
		t.Error("config set defaultModel accepted a retired model")
	}
	if err := config.Set(cfg, "smallModel", "claude-haiku-4-5-20241022"); err == nil {
		t.Error("config set smallModel accepted a fake model")
	}
	if err := config.Set(cfg, "defaultModel", "claude-opus-5-5"); err != nil {
		t.Errorf("config set defaultModel rejected a current model: %v", err)
	}
}
