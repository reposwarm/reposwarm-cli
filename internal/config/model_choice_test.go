package config

import "testing"

func TestChosenModel(t *testing.T) {
	tests := []struct {
		name   string
		model  string
		chosen bool
		want   string
	}{
		{"fresh install", DefaultModelID, false, ""},
		{"empty", "", false, ""},
		{"empty with marker", "", true, ""},
		{"v1.3.186 default", "us.anthropic.claude-sonnet-4-6", false, ""},
		{"current default after provider switch", "us.anthropic.claude-sonnet-5-5", false, ""},
		{"v1.3.186 default after provider switch", "claude-sonnet-4-6", false, ""},
		{"legacy saved choice", "claude-opus-5-5", false, "claude-opus-5-5"},
		{"legacy litellm name", "my-proxy-model", false, "my-proxy-model"},
		{"chosen default", DefaultModelID, true, DefaultModelID},
		{"chosen bedrock default", "us.anthropic.claude-sonnet-4-6", true, "us.anthropic.claude-sonnet-4-6"},
		{"hand-edited padding", " claude-opus-5-5 ", false, "claude-opus-5-5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{DefaultModel: tt.model, ModelChosen: tt.chosen}
			if got := c.ChosenModel(); got != tt.want {
				t.Errorf("ChosenModel() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSetDefaultModelMarksChoice(t *testing.T) {
	cfg := DefaultConfig()
	if err := Set(cfg, "defaultModel", " CLAUDE-OPUS-5-5 "); err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultModel != "claude-opus-5-5" || !cfg.ModelChosen {
		t.Errorf("got %q chosen=%v, want claude-opus-5-5 chosen", cfg.DefaultModel, cfg.ModelChosen)
	}
	if err := Set(cfg, "defaultModel", DefaultModelID); err != nil || cfg.ChosenModel() != DefaultModelID {
		t.Errorf("explicit default not kept as a choice: %v %q", err, cfg.ChosenModel())
	}
	if err := Set(cfg, "defaultModel", ""); err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultModel != "" || cfg.ModelChosen || cfg.ChosenModel() != "" {
		t.Errorf("reset left %q chosen=%v", cfg.DefaultModel, cfg.ModelChosen)
	}
}

func TestNormalizeModelInput(t *testing.T) {
	tests := []struct {
		in       string
		provider Provider
		want     string
		wantErr  bool
	}{
		{"", ProviderAnthropic, "", true},
		{"   ", ProviderLiteLLM, "", true},
		{"SONNET", ProviderAnthropic, "sonnet", false},
		{" Claude-Opus-5-5 ", ProviderBedrock, "claude-opus-5-5", false},
		{"US.Anthropic.Claude-Sonnet-5-5", ProviderBedrock, "us.anthropic.claude-sonnet-5-5", false},
		{"arn:aws:bedrock:eu-west-1:123456789012:application-inference-profile/AbC", ProviderBedrock,
			"arn:aws:bedrock:eu-west-1:123456789012:application-inference-profile/AbC", false},
		{" My-Proxy-Model ", ProviderLiteLLM, "My-Proxy-Model", false},
		{"gpt-4o-mini", ProviderLiteLLM, "gpt-4o-mini", false},
	}
	for _, tt := range tests {
		got, err := NormalizeModelInput(tt.in, tt.provider)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("NormalizeModelInput(%q, %s) = %q, %v; want %q, err=%v", tt.in, tt.provider, got, err, tt.want, tt.wantErr)
		}
	}
}

// IDs that are on no exact list, so only the prefix rules catch them.
func TestRetiredModelReasonPrefixRules(t *testing.T) {
	for _, id := range []string{
		"claude-3-9-sonnet-20990101",
		"us.anthropic.claude-3-9-opus-20990101-v1:0",
		"global.anthropic.claude-3-9-haiku-20990101",
		"claude-2.1",
		"claude-instant-1.2",
	} {
		if RetiredModelReason(id) == "" {
			t.Errorf("%s not flagged as retired", id)
		}
	}
	if r := RetiredModelReason("claude-sonnet-5-5"); r != "" {
		t.Errorf("current model flagged: %s", r)
	}
}

func TestDefaultSmallModelFallback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ResetProvidersCache()
	t.Cleanup(ResetProvidersCache)
	// An unknown provider has no bundle: the fallback must be a current model.
	got := DefaultSmallModel(Provider("no-such-provider"))
	if got != "claude-haiku-5-5" || RetiredModelReason(got) != "" {
		t.Errorf("fallback small model = %q, want claude-haiku-5-5", got)
	}
}
