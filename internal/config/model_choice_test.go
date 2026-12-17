package config

import (
	"strings"
	"testing"
)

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

// v1.3.186 'config provider setup' without --model saved these retired IDs.
var v186SetupDefaults = []string{"claude-sonnet-4-20250514", "us.anthropic.claude-sonnet-4-20250514-v1:0"}

func TestRetiredSavedModelIsNeverSent(t *testing.T) {
	for _, m := range append(v186SetupDefaults, "claude-opus-4-20250514", "sonnet-3.5") {
		for _, chosen := range []bool{false, true} {
			c := &Config{DefaultModel: m, ModelChosen: chosen}
			if got := c.ChosenModel(); got != "" {
				t.Errorf("ChosenModel(%q, chosen=%v) = %q, want none", m, chosen, got)
			}
			got, notice := c.RunModel("")
			if got != "" || !strings.Contains(notice, m) || !strings.Contains(notice, WorkerOwnModel) ||
				!strings.Contains(notice, "reposwarm config model set") {
				t.Errorf("RunModel(%q) = %q, notice %q", m, got, notice)
			}
			if got, notice := c.RunModel("claude-opus-5-5"); got != "claude-opus-5-5" || notice != "" {
				t.Errorf("flag lost over retired %q: %q %q", m, got, notice)
			}
			if c.ModelLabel() != WorkerOwnModel {
				t.Errorf("ModelLabel(%q) = %q", m, c.ModelLabel())
			}
		}
	}
}

func TestRunModelOrder(t *testing.T) {
	saved := &Config{DefaultModel: "claude-opus-5-5", ModelChosen: true}
	fresh := DefaultConfig()
	tests := []struct {
		cfg  *Config
		flag string
		want string
	}{
		{saved, "claude-haiku-5-5", "claude-haiku-5-5"},
		{saved, "", "claude-opus-5-5"},
		{fresh, "", ""},
		{fresh, "claude-haiku-5-5", "claude-haiku-5-5"},
	}
	for _, tt := range tests {
		if got, notice := tt.cfg.RunModel(tt.flag); got != tt.want || notice != "" {
			t.Errorf("RunModel(%q) on %q = %q, %q; want %q", tt.flag, tt.cfg.DefaultModel, got, notice, tt.want)
		}
	}
	if fresh.ModelLabel() != WorkerOwnModel || saved.ModelLabel() != "claude-opus-5-5" {
		t.Errorf("labels: %q %q", fresh.ModelLabel(), saved.ModelLabel())
	}
}

func TestNormalizeModelInputRefusesUpperCaseARN(t *testing.T) {
	for _, in := range []string{"ARN:aws:bedrock:eu-west-1:123:inference-profile/X", "Arn:aws:bedrock:us-east-1:123:application-inference-profile/AbC"} {
		if got, err := NormalizeModelInput(in, ProviderBedrock); err == nil || !strings.Contains(err.Error(), "arn:") {
			t.Errorf("NormalizeModelInput(%q) = %q, %v; want refused", in, got, err)
		}
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"http://u:SECRETURLPW777@127.0.0.1:4000", "http://u:xxxxx@127.0.0.1:4000"},
		{"https://user:p%40ss@proxy.example.com/v1", "https://user:xxxxx@proxy.example.com/v1"},
		{"http://localhost:3000/v1", "http://localhost:3000/v1"},
		{"http://user@host:4000", "http://xxxxx@host:4000"},
		{"https://ghp_TOKEN123@github.com/x", "https://xxxxx@github.com/x"},
		{"https://u:@h/x", "https://u:xxxxx@h/x"},
		{"", ""},
		{"http://u:SECRET@[bad", "(url hidden: contains '@')"},
	}
	for _, tt := range tests {
		if got := RedactURL(tt.in); got != tt.want {
			t.Errorf("RedactURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
