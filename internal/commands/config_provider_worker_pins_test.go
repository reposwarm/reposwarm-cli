package commands

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
)

const (
	opusLine   = "ANTHROPIC_DEFAULT_OPUS_MODEL"
	sonnetLine = "ANTHROPIC_DEFAULT_SONNET_MODEL"
	haikuLine  = "ANTHROPIC_DEFAULT_HAIKU_MODEL"
)

// dockerInstallWithEnv makes a throwaway Docker install and returns the path
// of its worker.env. There is no docker in PATH, so nothing can start.
func dockerInstallWithEnv(t *testing.T, providerConfig map[string]any, workerEnv string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	installDir := t.TempDir()
	composeDir := filepath.Join(installDir, bootstrap.ComposeSubDir)
	if err := os.MkdirAll(composeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(composeDir, "docker-compose.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(composeDir, "worker.env")
	if workerEnv != "" {
		if err := os.WriteFile(path, []byte(workerEnv), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTestConfig(t, map[string]any{"installDir": installDir, "providerConfig": providerConfig})
	return path
}

// pinLines returns the ANTHROPIC_DEFAULT_*_MODEL lines of a worker.env.
func pinLines(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, _ := strings.Cut(line, "=")
		if strings.HasPrefix(key, "ANTHROPIC_DEFAULT_") {
			lines[key] = value
		}
	}
	return lines
}

// The worker reads its pins from worker.env. After a change of provider the
// old provider's pins must be gone from there too, not only from the config.
func TestProviderSwitchRemovesOldPinsFromWorkerEnv(t *testing.T) {
	pinAndSync := [][]string{
		{"config", "model", "pin"},
		{"config", "provider", "set", "bedrock", "--region", "us-west-2"},
	}
	setupPinned := [][]string{{"config", "provider", "setup", "--provider", "bedrock", "--pin"}}
	tests := []struct {
		name   string
		before [][]string
		change [][]string
	}{
		{"model pin, then set anthropic", pinAndSync, [][]string{{"config", "provider", "set", "anthropic"}}},
		{"model pin, then set litellm", pinAndSync, [][]string{{"config", "provider", "set", "litellm"}}},
		{"setup --pin, then set anthropic", setupPinned, [][]string{{"config", "provider", "set", "anthropic"}}},
		{"setup --pin, then setup anthropic", setupPinned, [][]string{{"config", "provider", "setup", "--provider", "anthropic", "--api-key", "k"}}},
		// `config set provider` changes only the config, so the next command
		// sees no change of provider. The file still holds Bedrock's values.
		{"config set provider, then set anthropic", pinAndSync, [][]string{
			{"config", "set", "provider", "anthropic"},
			{"config", "provider", "set", "anthropic"},
		}},
		{"config set provider, then set litellm", pinAndSync, [][]string{
			{"config", "set", "provider", "litellm"},
			{"config", "provider", "set", "litellm"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "GITHUB_TOKEN=ghp_FAKE\n")
			for _, args := range tc.before {
				if _, err := runCmd(t, args...); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
			}
			if got := pinLines(t, path); len(got) != 3 {
				t.Fatalf("pins in worker.env before the change = %v, want three", got)
			}
			for _, args := range tc.change {
				if _, err := runCmd(t, args...); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
			}
			if got := pinLines(t, path); len(got) != 0 {
				t.Errorf("old pins are left in worker.env: %v", got)
			}
			data, _ := os.ReadFile(path)
			if !strings.Contains(string(data), "GITHUB_TOKEN=ghp_FAKE\n") {
				t.Errorf("another line was lost:\n%s", data)
			}
		})
	}
}

// With the same provider a pin that is dropped from the config leaves
// worker.env as well. A line the user set by hand is not ours to remove.
func TestSameProviderRemovesOnlyDroppedPinsFromWorkerEnv(t *testing.T) {
	const (
		bad  = "claude-sonnet-5-5" // Bedrock cannot use it
		good = "us.anthropic.claude-opus-4-6-v1"
		hand = "us.anthropic.claude-sonnet-4-6"
	)
	set := []string{"config", "provider", "set", "bedrock"}
	setup := []string{"config", "provider", "setup", "--provider", "bedrock"}
	tests := []struct {
		name      string
		pins      map[string]string
		workerEnv string
		args      []string
		want      map[string]string
	}{
		{"a dropped pin", map[string]string{"sonnet": bad, "opus": good}, sonnetLine + "=" + bad + "\n", set,
			map[string]string{opusLine: good}},
		{"a dropped pin, no worker.env", map[string]string{"sonnet": bad, "opus": good}, "", set,
			map[string]string{opusLine: good}},
		{"a line set by hand", nil, "CLAUDE_CODE_USE_BEDROCK=1\n" + sonnetLine + "=" + hand + "\n", set,
			map[string]string{sonnetLine: hand}},
		{"a line set by hand over a kept pin", map[string]string{"sonnet": "us.anthropic.claude-sonnet-5-5", "opus": good}, sonnetLine + "=" + hand + "\n", set,
			map[string]string{sonnetLine: hand, opusLine: good}},
		{"a line set by hand over a dropped pin", map[string]string{"sonnet": bad}, sonnetLine + "=" + hand + "\n", set,
			map[string]string{sonnetLine: hand}},
		{"setup --pin=false clears its pins", map[string]string{"opus": good}, opusLine + "=" + good + "\n" + haikuLine + "=" + hand + "\n", append(setup, "--pin=false"),
			map[string]string{haikuLine: hand}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "modelPins": tc.pins}, tc.workerEnv)
			if _, err := runCmd(t, tc.args...); err != nil {
				t.Fatal(err)
			}
			if got := pinLines(t, path); !maps.Equal(got, tc.want) {
				t.Errorf("pins in worker.env = %v, want %v", got, tc.want)
			}
		})
	}
}

// --pin asks for a fresh set, so it replaces a line set by hand too.
func TestPinFlagReplacesALineInWorkerEnv(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, sonnetLine+"=us.anthropic.claude-sonnet-4-6\n")
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--pin"); err != nil {
		t.Fatal(err)
	}
	if got := pinLines(t, path)[sonnetLine]; got != "us.anthropic.claude-sonnet-5-5" {
		t.Errorf("sonnet pin in worker.env = %q, want the fresh one", got)
	}
}

// A switch with --pin removes the old lines and writes the new provider's.
func TestSwitchWithPinWritesTheNewPins(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "anthropic"}, sonnetLine+"=claude-sonnet-4-6\n")
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--pin"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		opusLine:   "us.anthropic.claude-opus-5-5",
		sonnetLine: "us.anthropic.claude-sonnet-5-5",
		haikuLine:  "us.anthropic.claude-haiku-5-5",
	}
	if got := pinLines(t, path); !maps.Equal(got, want) {
		t.Errorf("pins in worker.env = %v, want %v", got, want)
	}
}

// Only pin lines are left as they are: a new region replaces the old one.
func TestNewRegionReplacesTheLineInWorkerEnv(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "AWS_REGION=us-east-1\n")
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--region", "us-west-2"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "AWS_REGION=us-west-2\n") {
		t.Errorf("the new region is not in worker.env:\n%s", data)
	}
}

// --check compares worker.env with what was written. A line that was left
// alone is not missing.
func TestProviderCheckAcceptsALineSetByHand(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{
		"provider":  "bedrock",
		"modelPins": map[string]string{"sonnet": "us.anthropic.claude-sonnet-5-5"},
	}, sonnetLine+"=us.anthropic.claude-sonnet-4-6\n")
	out, err := runCmd(t, "config", "provider", "set", "bedrock", "--check")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "missing vars") {
		t.Errorf("the check fails on a line set by hand:\n%s", out)
	}
}

// The provider in the config decides what a change is, also when the file
// has no Bedrock values to show it.
func TestSwitchToBedrockRemovesOldPinLines(t *testing.T) {
	for _, command := range [][]string{
		{"config", "provider", "set", "bedrock"},
		{"config", "provider", "setup", "--provider", "bedrock"},
	} {
		t.Run(command[2], func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "anthropic"}, sonnetLine+"=claude-sonnet-4-6\n")
			if _, err := runCmd(t, command...); err != nil {
				t.Fatal(err)
			}
			if got := pinLines(t, path); len(got) != 0 {
				t.Errorf("old pins are left in worker.env: %v", got)
			}
		})
	}
}

// These lines fit the provider in the config, so they stay.
func TestAnthropicKeepsItsOwnPinLines(t *testing.T) {
	const line = "claude-sonnet-5-5"
	tests := []struct {
		name      string
		pins      map[string]string
		workerEnv string
		args      []string
	}{
		{"the file still has Bedrock's values", nil, "CLAUDE_CODE_USE_BEDROCK=1\n",
			[]string{"config", "provider", "set", "anthropic"}},
		{"setup --pin pins the same ID again", map[string]string{"sonnet": line}, "",
			[]string{"config", "provider", "setup", "--provider", "anthropic", "--api-key", "k", "--pin"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "anthropic", "modelPins": tc.pins}, tc.workerEnv+sonnetLine+"="+line+"\n")
			if _, err := runCmd(t, tc.args...); err != nil {
				t.Fatal(err)
			}
			if got := pinLines(t, path)[sonnetLine]; got != line {
				t.Errorf("sonnet pin in worker.env = %q, want %q", got, line)
			}
		})
	}
}
