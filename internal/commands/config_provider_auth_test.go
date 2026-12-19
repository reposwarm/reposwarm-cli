package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `config provider set --auth-method` must store only an auth method the
// worker env table knows; anything else is refused and nothing is saved.
func TestProviderSetChecksAuthMethod(t *testing.T) {
	tests := []struct {
		value string
		saved string // "" means the command must fail
	}{
		{"iam-role", "iam-role"},
		{"access-keys", "access-keys"},
		{"profile", "profile"},
		{"sso", "sso"},
		{"api-keys", "api-keys"},
		{"long-term-keys", "access-keys"}, // old name for access-keys
		{"api-key", "api-keys"},           // the old help text named this one
		// Any letter case and outer blanks are taken; the stored name is
		// always the lower-case one.
		{"IAM-ROLE", "iam-role"},
		{" iam-role ", "iam-role"},
		{"Access-Keys", "access-keys"},
		{"API-KEY", "api-keys"},
		{"LONG-TERM-KEYS", "access-keys"},
		{"nonsense", ""},
		{"IAM ROLE", ""},
	}
	for _, tc := range tests {
		t.Run(tc.value, func(t *testing.T) {
			_, cleanup := testServer(t, nil)
			defer cleanup()
			path := filepath.Join(os.Getenv("HOME"), ".reposwarm", "config.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			_, err = runCmd(t, "config", "provider", "set", "bedrock", "--auth-method", tc.value)

			after, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.saved == "" {
				if err == nil || !strings.Contains(err.Error(), tc.value) {
					t.Errorf("error = %v, want one that names %q", err, tc.value)
				}
				if string(after) != string(before) {
					t.Errorf("the config file changed:\n%s", after)
				}
				return
			}
			if err != nil {
				t.Fatalf("provider set: %v", err)
			}
			var cfg struct {
				ProviderConfig struct {
					BedrockAuth string `json:"bedrockAuth"`
				} `json:"providerConfig"`
			}
			if err := json.Unmarshal(after, &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.ProviderConfig.BedrockAuth != tc.saved {
				t.Errorf("saved bedrockAuth = %q, want %q", cfg.ProviderConfig.BedrockAuth, tc.saved)
			}
		})
	}
}

// The help must name the real auth methods.
func TestProviderSetAuthMethodHelp(t *testing.T) {
	cmd, _, _ := NewRootCmd("test").Find([]string{"config", "provider", "set"})
	usage := cmd.Flags().Lookup("auth-method").Usage
	for _, word := range []string{"iam-role", "access-keys", "profile", "sso", "api-keys"} {
		if !strings.Contains(usage, word) {
			t.Errorf("--auth-method help %q does not name %s", usage, word)
		}
	}
	if strings.Contains(usage, "long-term-keys") || strings.HasSuffix(usage, "api-key") {
		t.Errorf("--auth-method help %q names a method that is not real", usage)
	}
}
