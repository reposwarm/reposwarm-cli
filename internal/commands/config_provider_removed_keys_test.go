package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

func setProvider(name string, more ...string) []string {
	return append([]string{"config", "provider", "set", name}, more...)
}

func setupProvider(name string, more ...string) []string {
	return append([]string{"config", "provider", "setup", "--non-interactive", "--provider", name}, more...)
}

// A switch removes the other providers' keys from worker.env. The user must
// hear which ones, and how to get back those that are saved nowhere else.
func TestProviderSwitchNamesTheKeysItRemoves(t *testing.T) {
	const setAgain = "reposwarm config worker-env set"
	bedrock := map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}
	tests := []struct {
		name    string
		saved   map[string]any
		env     string
		args    []string
		removed []string // named in the output and gone from the file
		lost    bool     // the output says how to set a key again
	}{
		{"set: AWS keys", bedrock, "AWS_ACCESS_KEY_ID=FAKEID\nAWS_SECRET_ACCESS_KEY=FAKESECRET\nAWS_SESSION_TOKEN=FAKETOKEN\n",
			setProvider("anthropic"), []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}, true},
		{"setup: AWS keys", bedrock, "AWS_ACCESS_KEY_ID=FAKEID\nAWS_SECRET_ACCESS_KEY=FAKESECRET\n",
			setupProvider("anthropic", "--api-key", "NEWKEY"), []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, true},
		{"set: a Bedrock API key", bedrock, "AWS_BEARER_TOKEN_BEDROCK=FAKEBEARER\n",
			setProvider("litellm"), []string{"AWS_BEARER_TOKEN_BEDROCK"}, true},
		{"set: an Anthropic key set by hand", map[string]any{"provider": "anthropic"}, "ANTHROPIC_API_KEY=FAKEBYHAND\n",
			setProvider("bedrock"), []string{"ANTHROPIC_API_KEY"}, true},
		{"set: an Anthropic key in the config", map[string]any{"provider": "anthropic", "apiKey": "FAKESAVED"}, "ANTHROPIC_API_KEY=FAKESAVED\n",
			setProvider("bedrock"), []string{"ANTHROPIC_API_KEY"}, false},
		{"set: a profile in the config", map[string]any{"provider": "bedrock", "bedrockAuth": "profile", "awsProfile": "FAKECORP"}, "AWS_PROFILE=FAKECORP\n",
			setProvider("anthropic"), []string{"AWS_PROFILE"}, false},
		{"set: a proxy URL set by hand", map[string]any{"provider": "litellm"}, "ANTHROPIC_BASE_URL=http://FAKEHOST\n",
			setProvider("bedrock"), []string{"ANTHROPIC_BASE_URL"}, true},
		{"set: an Anthropic key replaced by the proxy key", map[string]any{"provider": "anthropic", "proxyUrl": "http://p", "proxyKey": "k"},
			"ANTHROPIC_API_KEY=FAKEBYHAND\n", setProvider("litellm"), []string{"ANTHROPIC_API_KEY"}, true},
		{"setup: a new key for the same provider", map[string]any{"provider": "anthropic"}, "ANTHROPIC_API_KEY=FAKEBYHAND\n",
			setupProvider("anthropic", "--api-key", "NEWKEY"), nil, false},
		{"set: nothing to remove", bedrock, "CLAUDE_CODE_USE_BEDROCK=1\nCLAUDE_PROVIDER=bedrock\n", setProvider("anthropic"), nil, false},
		{"set: the same provider", bedrock, "AWS_ACCESS_KEY_ID=FAKEID\nAWS_SECRET_ACCESS_KEY=FAKESECRET\n", setProvider("bedrock"), nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, tc.saved, "GITHUB_TOKEN=ghp_OTHER\n"+tc.env)
			out, err := runCmd(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			env := readEnvLines(path)
			for _, key := range tc.removed {
				if strings.Contains(env[key], "FAKE") {
					t.Errorf("%s is still in worker.env", key)
				}
				if !strings.Contains(out, key) {
					t.Errorf("the output does not name %s:\n%s", key, out)
				}
			}
			if strings.Contains(out, "FAKE") {
				t.Errorf("the output shows a value:\n%s", out)
			}
			if got := strings.Contains(out, "removed from worker.env"); got != (len(tc.removed) > 0) {
				t.Errorf("says that keys were removed = %v:\n%s", got, out)
			}
			if got := strings.Contains(out, setAgain); got != tc.lost {
				t.Errorf("says how to set a key again = %v, want %v:\n%s", got, tc.lost, out)
			}
		})
	}
}

func TestProviderSwitchNamesRemovedKeysOnStderrWithJSON(t *testing.T) {
	for _, args := range [][]string{setProvider("anthropic", "--json"), setProvider("anthropic", "--check", "--json"), setupProvider("anthropic", "--api-key", "k", "--json")} {
		dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "AWS_BEARER_TOKEN_BEDROCK=FAKEBEARER\n")
		out, stderr, err := runCmdStderr(t, args...)
		var result map[string]any
		if err != nil || json.Unmarshal([]byte(out), &result) != nil {
			t.Errorf("%v: stdout is not one JSON object (%v):\n%s", args, err, out)
		}
		if !strings.Contains(stderr, "AWS_BEARER_TOKEN_BEDROCK") || strings.Contains(stderr, "FAKE") {
			t.Errorf("%v: stderr = %q, want the name of the key and not its value", args, stderr)
		}
	}
}
