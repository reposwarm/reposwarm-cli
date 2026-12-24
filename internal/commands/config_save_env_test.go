package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// envOverrideHome gives a throwaway HOME and sets REPOSWARM_API_TOKEN and
// REPOSWARM_API_URL, the URL being a server that records the token of each
// call. file is config.json before the run; "" means no file yet. It
// returns the path of config.json and a function that gives the tokens seen.
func envOverrideHome(t *testing.T, envToken, file string) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokens = append(tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("REPOSWARM_API_TOKEN", envToken)
	t.Setenv("REPOSWARM_API_URL", srv.URL)
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)

	path := filepath.Join(home, ".reposwarm", "config.json")
	if file != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return path, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tokens...)
	}
}

// typeOnStdin makes the command read text as if a person typed it.
func typeOnStdin(t *testing.T, text string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; r.Close() })
	go func() {
		_, _ = w.WriteString(text)
		w.Close()
	}()
}

// checkEnvOverridesOffDisk reads the saved config.json. It must hold
// neither env value; when the file had its own token and URL, those stay.
func checkEnvOverridesOffDisk(t *testing.T, path, envToken, wantToken, wantURL string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), envToken) || strings.Contains(string(data), os.Getenv("REPOSWARM_API_URL")) {
		t.Errorf("an env override was saved to disk:\n%s", data)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["apiToken"] != wantToken {
		t.Errorf("saved apiToken = %v, want %q", saved["apiToken"], wantToken)
	}
	if wantURL != "" && saved["apiUrl"] != wantURL {
		t.Errorf("saved apiUrl = %v, want %q", saved["apiUrl"], wantURL)
	}
	return saved
}

// REPOSWARM_API_TOKEN and REPOSWARM_API_URL override the config file for
// one run. A command that saves another setting must not write them to
// disk, and its own API calls in that run must still use them.
func TestConfigCommandsKeepEnvOverridesOffDisk(t *testing.T) {
	const envToken = "env-secret-token"
	const fileToken, fileURL = "file-token", "http://filehost:3000/v1"

	commands := []struct {
		name  string
		args  []string
		stdin string
		saved string // text the saved file must hold: the command did its work
	}{
		{"model set", []string{"config", "model", "set", "opus", "--sync"}, "", `"defaultModel": "claude-opus-5-5"`},
		{"model pin", []string{"config", "model", "pin"}, "", `"modelPins"`},
		{"git set", []string{"config", "git", "set", "github"}, "ghp_typed\n", `"gitProvider": "github"`},
		{"git setup", []string{"config", "git", "setup"}, "github\nghp_typed\n", `"gitProvider": "github"`},
		{"provider set", []string{"config", "provider", "set", "bedrock"}, "", `"provider": "bedrock"`},
		{"provider setup", []string{"config", "provider", "setup", "--non-interactive", "--provider", "anthropic", "--api-key", "sk-x"},
			"", `"provider": "anthropic"`},
	}
	files := []struct {
		name, file, wantToken, wantURL string
	}{
		{"first run, no file", "", "", ""},
		{"file has its own values", `{"apiUrl":"` + fileURL + `","apiToken":"` + fileToken + `"}`, fileToken, fileURL},
	}
	for _, c := range commands {
		for _, f := range files {
			t.Run(c.name+", "+f.name, func(t *testing.T) {
				path, tokensSeen := envOverrideHome(t, envToken, f.file)
				if c.stdin != "" {
					typeOnStdin(t, c.stdin)
				}

				if _, err := runCmd(t, c.args...); err != nil {
					t.Fatalf("%v: %v", c.args, err)
				}

				checkEnvOverridesOffDisk(t, path, envToken, f.wantToken, f.wantURL)
				if data, _ := os.ReadFile(path); !strings.Contains(string(data), c.saved) {
					t.Errorf("saved file does not hold %s:\n%s", c.saved, data)
				}
				seen := tokensSeen()
				if len(seen) == 0 {
					t.Error("no API call reached the env URL")
				}
				for _, token := range seen {
					if token != envToken {
						t.Errorf("an API call used token %q, want the env token", token)
					}
				}
			})
		}
	}
}

// start, stop and restart save the install dir when they find the install
// in the current directory. That save must not carry the env overrides.
func TestResolveInstallDirKeepsEnvOverridesOffDisk(t *testing.T) {
	const envToken = "env-secret-token"
	const fileToken, fileURL = "file-token", "http://filehost:3000/v1"

	files := []struct {
		name, file, wantToken, wantURL string
	}{
		{"first run, no file", "", "", ""},
		{"file has its own values", `{"apiUrl":"` + fileURL + `","apiToken":"` + fileToken + `"}`, fileToken, fileURL},
	}
	for _, f := range files {
		t.Run(f.name, func(t *testing.T) {
			path, _ := envOverrideHome(t, envToken, f.file)
			install := t.TempDir() // an install in the current directory, none in HOME
			compose := filepath.Join(install, "temporal", "docker-compose.yml")
			if err := os.Mkdir(filepath.Dir(compose), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(compose, []byte(ourCompose), 0600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(install)
			cfg, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}

			got, err := resolveInstallDir(cfg)
			if err != nil {
				t.Fatal(err)
			}

			cwd, _ := os.Getwd()
			if got != cwd || cfg.InstallDir != cwd {
				t.Errorf("resolveInstallDir = %q, cfg.InstallDir = %q, want %q", got, cfg.InstallDir, cwd)
			}
			if cfg.APIToken != envToken {
				t.Errorf("the run's config lost the env token: %q", cfg.APIToken)
			}
			saved := checkEnvOverridesOffDisk(t, path, envToken, f.wantToken, f.wantURL)
			if saved["installDir"] != cwd {
				t.Errorf("saved installDir = %v, want %q", saved["installDir"], cwd)
			}
		})
	}
}
