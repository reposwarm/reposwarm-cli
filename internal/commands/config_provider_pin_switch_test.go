package commands

import "testing"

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
