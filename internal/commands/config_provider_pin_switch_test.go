package commands

import (
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// Pins hold the model IDs of the provider they were made for. A switch to
// another provider must not resolve the model through them.
func TestProviderSetIgnoresPinsOfTheOldProvider(t *testing.T) {
	tests := []struct {
		name      string
		from      string
		switchTo  []string
		wantModel string
	}{
		{"anthropic to bedrock", "anthropic", []string{"bedrock"}, "us.anthropic.claude-sonnet-5-5"},
		{"anthropic to bedrock with --model", "anthropic", []string{"bedrock", "--model", "sonnet"}, "us.anthropic.claude-sonnet-5-5"},
		{"bedrock to anthropic", "bedrock", []string{"anthropic"}, "claude-sonnet-5-5"},
		{"bedrock to anthropic with --model", "bedrock", []string{"anthropic", "--model", "sonnet"}, "claude-sonnet-5-5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newRecordingServer(t, 200, nil)
			steps := [][]string{
				{"config", "provider", "set", tc.from},
				{"config", "model", "set", "sonnet"},
				{"config", "model", "pin"},
				append([]string{"config", "provider", "set"}, tc.switchTo...),
			}
			for _, step := range steps {
				if _, err := runCmd(t, step...); err != nil {
					t.Fatalf("%v: %v", step, err)
				}
			}

			if got := loadTestConfig(t).DefaultModel; got != tc.wantModel {
				t.Errorf("saved defaultModel = %q, want %q", got, tc.wantModel)
			}
		})
	}
}

// With the same provider the pins are still the right ones: `provider set`
// resolves through them as before.
func TestProviderSetKeepsPinsOfTheSameProvider(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{
		"providerConfig": map[string]any{
			"provider":  "bedrock",
			"modelPins": map[string]string{"sonnet": "my-pinned-id"},
		},
	})
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--model", "sonnet"); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).DefaultModel; got != "my-pinned-id" {
		t.Errorf("saved defaultModel = %q, want the pinned ID", got)
	}
}

// `config set provider` is a provider switch too: the saved model and pins
// are the old provider's IDs and must not be left behind.
func TestConfigSetProviderSwitchesModelAndDropsPins(t *testing.T) {
	tests := []struct {
		name      string
		from, to  string
		wantModel string
	}{
		{"anthropic to bedrock", "anthropic", "bedrock", "us.anthropic.claude-sonnet-5-5"},
		{"bedrock to anthropic", "bedrock", "anthropic", "claude-sonnet-5-5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newRecordingServer(t, 200, nil)
			steps := [][]string{
				{"config", "provider", "set", tc.from},
				{"config", "model", "set", "sonnet"},
				{"config", "model", "pin"},
				{"config", "set", "provider", tc.to},
			}
			for _, step := range steps {
				if _, err := runCmd(t, step...); err != nil {
					t.Fatalf("%v: %v", step, err)
				}
			}

			cfg := loadTestConfig(t)
			if cfg.DefaultModel != tc.wantModel {
				t.Errorf("saved defaultModel = %q, want %q", cfg.DefaultModel, tc.wantModel)
			}
			if len(cfg.ProviderConfig.ModelPins) != 0 {
				t.Errorf("saved pins = %v, want none", cfg.ProviderConfig.ModelPins)
			}

			// The later quick-switch must keep the right ID.
			if _, err := runCmd(t, "config", "provider", "set", tc.to); err != nil {
				t.Fatal(err)
			}
			if got := loadTestConfig(t).DefaultModel; got != tc.wantModel {
				t.Errorf("after provider set: defaultModel = %q, want %q", got, tc.wantModel)
			}
		})
	}
}

// Setting the provider it already has is no switch: model and pins stay.
func TestConfigSetSameProviderKeepsModelAndPins(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{
		"defaultModel": "my-pinned-id",
		"modelChosen":  true,
		"providerConfig": map[string]any{
			"provider":  "bedrock",
			"modelPins": map[string]string{"sonnet": "my-pinned-id"},
		},
	})
	if _, err := runCmd(t, "config", "set", "provider", "bedrock"); err != nil {
		t.Fatal(err)
	}
	cfg := loadTestConfig(t)
	if cfg.DefaultModel != "my-pinned-id" {
		t.Errorf("saved defaultModel = %q, want it unchanged", cfg.DefaultModel)
	}
	if cfg.ProviderConfig.ModelPins["sonnet"] != "my-pinned-id" {
		t.Errorf("saved pins = %v, want them unchanged", cfg.ProviderConfig.ModelPins)
	}
}

// `provider set` with the provider it already has is how the region or the
// auth method is changed. The saved pins are still right and must stay. Only
// a real switch drops them.
func TestProviderSetDropsPinsOnlyOnASwitch(t *testing.T) {
	const bedrockPin, anthropicPin = "us.anthropic.claude-sonnet-4-6", "claude-sonnet-4-6"
	const inferenceProfile = "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc"
	tests := []struct {
		name     string
		saved    string
		pin      string
		args     []string
		wantPins bool
	}{
		{"a new region", "bedrock", bedrockPin, []string{"bedrock", "--region", "us-west-2"}, true},
		{"a new auth method", "bedrock", bedrockPin, []string{"bedrock", "--auth-method", "profile"}, true},
		{"a new model", "bedrock", bedrockPin, []string{"bedrock", "--model", "opus"}, true},
		{"nothing new", "bedrock", bedrockPin, []string{"bedrock"}, true},
		{"an inference profile", "bedrock", inferenceProfile, []string{"bedrock"}, true},
		{"litellm, its own name", "litellm", "my-proxy-model", []string{"litellm"}, true},
		{"litellm, an Anthropic ID", "litellm", anthropicPin, []string{"litellm"}, true},
		{"litellm, a Bedrock ID", "litellm", bedrockPin, []string{"litellm"}, true},
		{"no saved provider means anthropic", "", anthropicPin, []string{"anthropic"}, true},
		{"a switch", "bedrock", bedrockPin, []string{"anthropic"}, false},
		{"a switch to litellm", "bedrock", bedrockPin, []string{"litellm"}, false},
		{"a switch from no saved provider", "", anthropicPin, []string{"bedrock"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newRecordingServer(t, 200, map[string]any{
				"providerConfig": map[string]any{
					"provider":  tc.saved,
					"modelPins": map[string]string{"sonnet": tc.pin},
				},
			})
			out, err := runCmd(t, append([]string{"config", "provider", "set"}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "Dropped model pins") {
				t.Errorf("a warning about a pin the provider can use:\n%s", out)
			}
			pins := loadTestConfig(t).ProviderConfig.ModelPins
			if tc.wantPins && pins["sonnet"] != tc.pin {
				t.Errorf("saved pins = %v, want them unchanged", pins)
			}
			if !tc.wantPins && len(pins) != 0 {
				t.Errorf("saved pins = %v, want none", pins)
			}
		})
	}
}

// Releases before v1.3.212 kept the old provider's pins on `config set
// provider`, and a pinned model can be retired. The worker cannot use such a
// pin: `provider set` drops it, says so, and keeps the good ones.
func TestProviderSetDropsPinsTheProviderCannotUse(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		badPin   string
		goodPin  string
	}{
		{"an Anthropic ID on bedrock", "bedrock", "claude-sonnet-5-5", "us.anthropic.claude-opus-4-6-v1"},
		{"a Bedrock ID on anthropic", "anthropic", "us.anthropic.claude-sonnet-5-5", "claude-opus-4-6"},
		{"another region's Bedrock ID on anthropic", "anthropic", "eu.anthropic.claude-sonnet-5-5", "claude-opus-4-6"},
		{"a Bedrock ARN on anthropic", "anthropic", "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc", "claude-opus-4-6"},
		{"a retired model", "bedrock", "us.anthropic.claude-3-5-haiku-20241022-v1:0", "us.anthropic.claude-opus-4-6-v1"},
		{"a retired model on litellm", "litellm", "claude-3-5-haiku-20241022", "my-proxy-model"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newRecordingServer(t, 200, map[string]any{
				"providerConfig": map[string]any{
					"provider":  tc.provider,
					"modelPins": map[string]string{"sonnet": tc.badPin, "opus": tc.goodPin},
				},
			})
			out, err := runCmd(t, "config", "provider", "set", tc.provider, "--model", "sonnet")
			if err != nil {
				t.Fatal(err)
			}
			cfg := loadTestConfig(t)
			pins := cfg.ProviderConfig.ModelPins
			if _, ok := pins["sonnet"]; ok || pins["opus"] != tc.goodPin {
				t.Errorf("saved pins = %v, want only opus", pins)
			}
			if want := config.ResolveModel("sonnet", config.Provider(tc.provider), nil); cfg.DefaultModel != want {
				t.Errorf("saved defaultModel = %q, want %q", cfg.DefaultModel, want)
			}
			if !strings.Contains(out, tc.badPin) {
				t.Errorf("the output does not name the dropped pin:\n%s", out)
			}
		})
	}
}

// An API server's table can lack an alias on Bedrock: `config model pin` then
// saves an empty pin. It must not be sent as an empty model name.
func TestProviderSetDropsAnEmptyPin(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{
		"providerConfig": map[string]any{
			"provider":  "bedrock",
			"modelPins": map[string]string{"sonnet": ""},
		},
	})
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--model", "sonnet"); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).DefaultModel; got != "us.anthropic.claude-sonnet-5-5" {
		t.Errorf("saved defaultModel = %q, want the built-in ID", got)
	}
}

// Changing the region is no choice of a model: only --model replaces the one
// the user chose, also when a kept pin says something else for its alias.
func TestProviderSetSameProviderKeepsTheChosenModel(t *testing.T) {
	const older, chosen = "us.anthropic.claude-sonnet-4-6", "us.anthropic.claude-sonnet-5-5"
	tests := []struct {
		name      string
		pins      map[string]string
		args      []string
		wantModel string
	}{
		{"with a kept pin", map[string]string{"sonnet": older}, nil, chosen},
		{"with a kept pin and --pin", map[string]string{"sonnet": older}, []string{"--pin"}, chosen},
		{"without pins", nil, nil, chosen},
		{"with --model", map[string]string{"sonnet": older}, []string{"--model", "sonnet"}, older},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newRecordingServer(t, 200, map[string]any{
				"defaultModel":   older,
				"providerConfig": map[string]any{"provider": "bedrock", "modelPins": tc.pins},
			})
			steps := [][]string{
				{"config", "provider", "set", "bedrock", "--region", "us-west-2"},
				{"config", "model", "set", chosen},
				append([]string{"config", "provider", "set", "bedrock", "--region", "us-east-2"}, tc.args...),
			}
			for _, step := range steps {
				if _, err := runCmd(t, step...); err != nil {
					t.Fatalf("%v: %v", step, err)
				}
			}
			cfg := loadTestConfig(t)
			if cfg.DefaultModel != tc.wantModel {
				t.Errorf("saved defaultModel = %q, want %q", cfg.DefaultModel, tc.wantModel)
			}
			if !cfg.ModelChosen {
				t.Error("the model no longer counts as the user's choice")
			}
		})
	}
}

// --pin writes a fresh set, so a dropped pin needs no warning.
func TestProviderSetWithPinReplacesABadPinQuietly(t *testing.T) {
	newRecordingServer(t, 200, map[string]any{
		"providerConfig": map[string]any{
			"provider":  "bedrock",
			"modelPins": map[string]string{"sonnet": "claude-sonnet-5-5"},
		},
	})
	out, err := runCmd(t, "config", "provider", "set", "bedrock", "--pin")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Dropped model pins") {
		t.Errorf("a warning about a pin that was replaced:\n%s", out)
	}
	if got := loadTestConfig(t).ProviderConfig.ModelPins["sonnet"]; got != "us.anthropic.claude-sonnet-5-5" {
		t.Errorf("saved sonnet pin = %q, want the Bedrock ID", got)
	}
}

// `config model pin` writes every pin anew. It is no advice while good pins
// are left: it would overwrite them.
func TestProviderSetAdvisesToPinAgainOnlyWithNoPinLeft(t *testing.T) {
	const badPin, goodPin = "claude-sonnet-5-5", "us.anthropic.claude-opus-4-6-v1"
	tests := []struct {
		name       string
		pins       map[string]string
		wantAdvice bool
	}{
		{"a good pin is left", map[string]string{"sonnet": badPin, "opus": goodPin}, false},
		{"no pin is left", map[string]string{"sonnet": badPin}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newRecordingServer(t, 200, map[string]any{
				"providerConfig": map[string]any{"provider": "bedrock", "modelPins": tc.pins},
			})
			out, err := runCmd(t, "config", "provider", "set", "bedrock")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "sonnet="+badPin) {
				t.Errorf("the output does not name the dropped pin:\n%s", out)
			}
			if got := strings.Contains(out, "reposwarm config model pin"); got != tc.wantAdvice {
				t.Errorf("advice to pin again = %v, want %v:\n%s", got, tc.wantAdvice, out)
			}
			if got := strings.Contains(out, "The other pins were kept."); got == tc.wantAdvice {
				t.Errorf("says that other pins were kept = %v, want %v:\n%s", got, !tc.wantAdvice, out)
			}
		})
	}
}
