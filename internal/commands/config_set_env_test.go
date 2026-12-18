package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// REPOSWARM_API_TOKEN and REPOSWARM_API_URL override the config file for
// one run. `config set` on another key must not write them to disk.
func TestConfigSetKeepsEnvOverridesOffDisk(t *testing.T) {
	const envToken, envURL = "env-secret-token", "http://envhost:9/v1"

	tests := []struct {
		name      string
		file      string // config.json before the run; "" means no file yet
		args      []string
		wantToken string
		wantURL   string // "" means: anything but the env URL
	}{
		{"first run, no file", "", []string{"region", "eu-west-1"}, "", ""},
		{"file has its own values", `{"apiUrl":"http://filehost:3000/v1","apiToken":"file-token"}`,
			[]string{"region", "eu-west-1"}, "file-token", "http://filehost:3000/v1"},
		{"the token itself is set", `{"apiToken":"file-token"}`,
			[]string{"apiToken", "new-token"}, "new-token", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("REPOSWARM_API_TOKEN", envToken)
			t.Setenv("REPOSWARM_API_URL", envURL)
			path := filepath.Join(home, ".reposwarm", "config.json")
			if tc.file != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.file), 0600); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := runCmd(t, append([]string{"config", "set"}, tc.args...)...); err != nil {
				t.Fatalf("config set %v: %v", tc.args, err)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), envToken) || strings.Contains(string(data), envURL) {
				t.Errorf("an env override was saved to disk:\n%s", data)
			}
			var saved map[string]any
			if err := json.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			if saved["apiToken"] != tc.wantToken {
				t.Errorf("saved apiToken = %v, want %q", saved["apiToken"], tc.wantToken)
			}
			if tc.wantURL != "" && saved["apiUrl"] != tc.wantURL {
				t.Errorf("saved apiUrl = %v, want %q", saved["apiUrl"], tc.wantURL)
			}
			if saved[tc.args[0]] != tc.args[1] {
				t.Errorf("saved %s = %v, want %q", tc.args[0], saved[tc.args[0]], tc.args[1])
			}
		})
	}
}
