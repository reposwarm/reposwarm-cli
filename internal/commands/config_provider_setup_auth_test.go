package commands

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// `config provider setup --auth-method` must store only an auth method the
// worker env table knows, as `config provider set` does. The two old names
// are stored under the real ones.
func TestProviderSetupChecksAuthMethod(t *testing.T) {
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
		{"api-key", "api-keys"},           // old help word of `provider set`
		// Any letter case and outer blanks are taken; the stored name is
		// always the lower-case one.
		{"IAM-ROLE", "iam-role"},
		{" iam-role ", "iam-role"},
		{"Access-Keys", "access-keys"},
		{"API-KEY", "api-keys"},
		{"LONG-TERM-KEYS", "access-keys"},
	}
	for _, tc := range tests {
		t.Run(tc.value, func(t *testing.T) {
			// No API token: the worker sync and its wait are skipped.
			t.Setenv("HOME", t.TempDir())
			t.Setenv("REPOSWARM_API_TOKEN", "")
			_, err := runCmd(t, "config", "provider", "setup", "--non-interactive",
				"--provider", "bedrock", "--auth-method", tc.value)
			if err != nil {
				t.Fatalf("provider setup: %v", err)
			}
			if got := string(loadTestConfig(t).ProviderConfig.BedrockAuth); got != tc.saved {
				t.Errorf("saved bedrockAuth = %q, want %q", got, tc.saved)
			}
		})
	}
}

// A name that is no auth method is refused before anything is sent to the
// worker or saved.
func TestProviderSetupRefusesUnknownAuthMethod(t *testing.T) {
	for _, value := range []string{"nonsense", "IAM ROLE"} {
		t.Run(value, func(t *testing.T) {
			rs := newRecordingServer(t, 200, nil)
			path := filepath.Join(os.Getenv("HOME"), ".reposwarm", "config.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			_, err = runCmd(t, "config", "provider", "setup", "--non-interactive",
				"--provider", "bedrock", "--auth-method", value)

			if err == nil || !strings.Contains(err.Error(), value) {
				t.Errorf("error = %v, want one that names %q", err, value)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Errorf("the config file changed:\n%s", after)
			}
			if len(rs.puts) != 0 {
				t.Errorf("worker env was written: %v", rs.puts)
			}
		})
	}
}

// The keys a user gives must reach the worker under an old name too.
func TestProviderSetupSendsKeysForOldAuthNames(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string // worker env names that must be sent
	}{
		{"api-key", []string{"--auth-method", "api-key", "--bedrock-key", "bk"},
			[]string{"AWS_BEARER_TOKEN_BEDROCK"}},
		{"long-term-keys", []string{"--auth-method", "long-term-keys", "--aws-key", "AKIAX", "--aws-secret", "s"},
			[]string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}},
		{"ACCESS-KEYS", []string{"--auth-method", "ACCESS-KEYS", "--aws-key", "AKIAX", "--aws-secret", "s"},
			[]string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rs := newRecordingServer(t, 200, nil)
			args := append([]string{"config", "provider", "setup", "--non-interactive", "--provider", "bedrock"}, tc.args...)
			if _, err := runCmd(t, args...); err != nil {
				t.Fatalf("provider setup: %v", err)
			}
			for _, name := range tc.want {
				if !slices.Contains(rs.puts, "/workers/worker-1/env/"+name) {
					t.Errorf("%s was not sent to the worker; sent: %v", name, rs.puts)
				}
			}
		})
	}
}

// The help must name the real auth methods.
func TestProviderSetupAuthMethodHelp(t *testing.T) {
	cmd, _, _ := NewRootCmd("test").Find([]string{"config", "provider", "setup"})
	usage := cmd.Flags().Lookup("auth-method").Usage
	for _, word := range []string{"iam-role", "access-keys", "profile", "sso", "api-keys"} {
		if !strings.Contains(usage, word) {
			t.Errorf("--auth-method help %q does not name %s", usage, word)
		}
	}
}
