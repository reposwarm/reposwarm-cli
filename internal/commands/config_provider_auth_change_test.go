package commands

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

const (
	oldPair  = "AWS_ACCESS_KEY_ID=AKOLD\nAWS_SECRET_ACCESS_KEY=SKOLD\n"
	oldToken = "AWS_SESSION_TOKEN=TOKOLD\n"
	allOld   = oldPair + oldToken + "AWS_PROFILE=OLDPROF\nAWS_BEARER_TOKEN_BEDROCK=BKOLD\n"
)

// awsCredentials returns the AWS credential values among a worker's env.
func awsCredentials(env map[string]string) map[string]string {
	found := map[string]string{}
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_BEARER_TOKEN_BEDROCK"} {
		if value, ok := env[key]; ok {
			found[key] = value
		}
	}
	return found
}

type authChange struct {
	name  string
	saved string // the auth method in the config
	env   string // worker.env before
	args  []string
	want  string // the credentials after
}

func setBedrock(args ...string) []string {
	return append([]string{"config", "provider", "set", "bedrock"}, args...)
}

func setupBedrock(args ...string) []string {
	return append([]string{"config", "provider", "setup", "--non-interactive", "--provider", "bedrock"}, args...)
}

// After a change of auth method the worker must not find a credential of the
// old one: the AWS SDK would use it. Without a change nothing is removed.
var authChanges = []authChange{
	{"set: keys to iam-role", "access-keys", oldPair + oldToken, setBedrock("--auth-method", "iam-role"), ""},
	{"set: keys to profile", "access-keys", oldPair + oldToken + "AWS_PROFILE=corp\n", setBedrock("--auth-method", "profile"), "AWS_PROFILE=corp\n"},
	{"set: keys to api-keys", "access-keys", oldPair + "AWS_BEARER_TOKEN_BEDROCK=BK\n", setBedrock("--auth-method", "api-keys"), "AWS_BEARER_TOKEN_BEDROCK=BK\n"},
	{"set: api-keys to keys", "api-keys", oldPair + oldToken + "AWS_BEARER_TOKEN_BEDROCK=BK\n", setBedrock("--auth-method", "access-keys"), oldPair + oldToken},
	{"set: profile to iam-role", "profile", "AWS_PROFILE=corp\nAWS_DEFAULT_PROFILE=corp\n", setBedrock("--auth-method", "iam-role"), ""},
	{"set: profile to sso", "profile", "AWS_PROFILE=corp\n", setBedrock("--auth-method", "sso"), "AWS_PROFILE=corp\n"},
	{"set: first method, keys from the shell", "", oldPair + oldToken, setBedrock("--auth-method", "iam-role"), ""},
	{"set: same method", "iam-role", allOld, setBedrock("--auth-method", "iam-role", "--region", "eu-west-1"), allOld},
	{"set: same method, old name", "long-term-keys", allOld, setBedrock("--auth-method", "access-keys"), allOld},
	{"set: no method", "access-keys", allOld, setBedrock("--region", "eu-west-1"), allOld},

	{"setup: keys to iam-role", "access-keys", oldPair + oldToken, setupBedrock("--auth-method", "iam-role"), ""},
	{"setup: keys to profile", "access-keys", oldPair + oldToken, setupBedrock("--auth-method", "profile", "--aws-profile", "corp"), "AWS_PROFILE=corp\n"},
	{"setup: keys to api-keys", "access-keys", oldPair, setupBedrock("--auth-method", "api-keys", "--bedrock-key", "BK"), "AWS_BEARER_TOKEN_BEDROCK=BK\n"},
	{"setup: api-keys to keys", "api-keys", "AWS_BEARER_TOKEN_BEDROCK=BK\n", setupBedrock("--auth-method", "access-keys", "--aws-key", "AKNEW", "--aws-secret", "SKNEW"),
		"AWS_ACCESS_KEY_ID=AKNEW\nAWS_SECRET_ACCESS_KEY=SKNEW\n"},
	{"setup: a new pair", "access-keys", allOld, setupBedrock("--auth-method", "access-keys", "--aws-key", "AKNEW", "--aws-secret", "SKNEW"),
		"AWS_ACCESS_KEY_ID=AKNEW\nAWS_SECRET_ACCESS_KEY=SKNEW\n"},
	{"setup: only the secret is new", "access-keys", oldPair + oldToken, setupBedrock("--auth-method", "access-keys", "--aws-key", "AKOLD", "--aws-secret", "SKNEW"),
		"AWS_ACCESS_KEY_ID=AKOLD\nAWS_SECRET_ACCESS_KEY=SKNEW\n"},
	{"setup: only the key ID is new", "access-keys", oldPair + oldToken, setupBedrock("--auth-method", "access-keys", "--aws-key", "AKNEW", "--aws-secret", "SKOLD"),
		"AWS_ACCESS_KEY_ID=AKNEW\nAWS_SECRET_ACCESS_KEY=SKOLD\n"},
	// AWS_DEFAULT_PROFILE wins over AWS_PROFILE in the worker's AWS SDK.
	{"setup: a new profile", "profile", "AWS_PROFILE=OLDPROF\nAWS_DEFAULT_PROFILE=OLDPROF\n", setupBedrock("--auth-method", "profile", "--aws-profile", "corp"), "AWS_PROFILE=corp\n"},
	{"setup: another provider", "access-keys", "AWS_SESSION_TOKEN=TOKOLD\n",
		[]string{"config", "provider", "setup", "--non-interactive", "--provider", "anthropic", "--auth-method", "iam-role"}, "AWS_SESSION_TOKEN=TOKOLD\n"},
	{"setup: same method, no key", "access-keys", allOld, setupBedrock("--auth-method", "access-keys"), allOld},
	{"setup: no method", "access-keys", allOld, setupBedrock("--model", "opus"), allOld},
}

func envOf(text string) map[string]string {
	env := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			env[key] = value
		}
	}
	return env
}

func TestAuthMethodChangeDropsOldCredentialsFromWorkerEnv(t *testing.T) {
	tests := append(slices.Clone(authChanges),
		// The token belongs to this pair; giving the pair again changes nothing.
		authChange{"setup: the same pair again", "access-keys", oldPair + oldToken,
			setupBedrock("--auth-method", "access-keys", "--aws-key", "AKOLD", "--aws-secret", "SKOLD"), oldPair + oldToken})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": tc.saved}, "GITHUB_TOKEN=ghp_FAKE\n"+tc.env)
			out, err := runCmd(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			env := readEnvLines(path)
			if got, want := awsCredentials(env), envOf(tc.want); !maps.Equal(got, want) {
				t.Errorf("credentials in worker.env = %v, want %v", got, want)
			}
			if env["GITHUB_TOKEN"] != "ghp_FAKE" {
				t.Error("GITHUB_TOKEN was lost")
			}
			for key, value := range envOf(tc.env) {
				if _, kept := env[key]; kept {
					continue
				}
				if !strings.Contains(out, key) {
					t.Errorf("the output does not say that %s was removed:\n%s", key, out)
				}
				if strings.Contains(out, value) {
					t.Errorf("the output shows the value of %s:\n%s", key, out)
				}
			}
		})
	}
}

// With Docker the API has a copy, which 'config worker-env list' shows.
func TestAuthMethodChangeCleansTheAPICopyWithDocker(t *testing.T) {
	stored := envStoreAPI(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair, 0)
	composeDir := loadTestConfig(t).InstallDir + "/temporal"
	if err := os.MkdirAll(composeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"docker-compose.yml": "services: {}\n", "worker.env": oldPair} {
		if err := os.WriteFile(composeDir+"/"+name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runCmd(t, setBedrock("--auth-method", "iam-role")...); err != nil {
		t.Fatal(err)
	}
	if got := awsCredentials(stored()); len(got) != 0 {
		t.Errorf("the API still has %v", got)
	}
}

// envStoreAPI fakes the API of an install without Docker: it keeps the
// worker env behind the API, starting with env, and returns a function that
// reads it. The status refuse, if not 0, is the answer to every DELETE; if it
// is negative, the API does not even list the env.
func envStoreAPI(t *testing.T, providerConfig map[string]any, env string, refuse int) func() map[string]string {
	t.Helper()
	var mu sync.Mutex
	stored := envOf(env)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/workers/worker-1/env/")
		switch r.Method {
		case http.MethodGet:
			if refuse < 0 {
				w.WriteHeader(500)
				_, _ = w.Write([]byte(`{"error":"stub refused"}`))
				return
			}
			entries := []map[string]any{{"key": "AWS_PROFILE", "value": "x", "source": "environment", "set": true}}
			for key := range stored {
				entries = append(entries, map[string]any{"key": key, "value": "***", "source": ".env", "set": true})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"entries": entries}})
			return
		case http.MethodPut:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			stored[key] = body["value"]
		case http.MethodDelete:
			if refuse > 0 {
				w.WriteHeader(refuse)
				_, _ = w.Write([]byte(`{"error":"stub refused"}`))
				return
			}
			delete(stored, key)
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{
		"apiUrl": srv.URL, "apiToken": "tok", "installDir": t.TempDir(), "providerConfig": providerConfig,
	})
	return func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(stored)
	}
}

func TestAuthMethodChangeDropsOldCredentialsBehindTheAPI(t *testing.T) {
	// Each setup run waits 3 s for the worker: these cover its three branches.
	slow := []string{"setup: keys to iam-role", "setup: a new pair", "setup: same method, no key"}
	for _, tc := range authChanges {
		if tc.args[2] == "setup" && !slices.Contains(slow, tc.name) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			stored := envStoreAPI(t, map[string]any{"provider": "bedrock", "bedrockAuth": tc.saved}, tc.env, 0)
			out, err := runCmd(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			got, want := awsCredentials(stored()), envOf(tc.want)
			if !maps.Equal(got, want) {
				t.Errorf("credentials behind the API = %v, want %v", got, want)
			}
			for key := range envOf(tc.env) {
				if _, kept := got[key]; !kept && !strings.Contains(out, key) {
					t.Errorf("the output does not say that %s was removed:\n%s", key, out)
				}
			}
		})
	}
}

func TestAuthMethodChangeSaysNothingWhenNothingWasThere(t *testing.T) {
	stored := envStoreAPI(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, "", 0)
	out, err := runCmd(t, setBedrock("--auth-method", "iam-role")...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Removed") || strings.Contains(out, "unset") || len(awsCredentials(stored())) != 0 {
		t.Errorf("speaks of credentials that were never there:\n%s", out)
	}
}

// The next run sees no change of method any more, so a credential that could
// not be removed must be named, with the command that removes it.
func TestAuthMethodChangeSaysWhatItCouldNotRemove(t *testing.T) {
	const fix = "reposwarm config worker-env unset AWS_ACCESS_KEY_ID"
	saved := map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}
	for _, args := range [][]string{setBedrock("--auth-method", "iam-role"), setupBedrock("--auth-method", "iam-role")} {
		for _, refuse := range []int{500, -1} {
			t.Run(fmt.Sprintf("the API refuses (%d): %s", refuse, args[2]), func(t *testing.T) {
				envStoreAPI(t, saved, oldPair, refuse)
				out, err := runCmd(t, args...)
				if args[2] == "setup" {
					// The error offers a retry, which would not remove the key.
					if err == nil || !strings.Contains(err.Error(), fix) {
						t.Errorf("error = %v, want one that names %q", err, fix)
					}
				}
				if !strings.Contains(out, fix) {
					t.Errorf("the output does not name %q:\n%s", fix, out)
				}
			})
		}
		t.Run("no API token: "+args[2], func(t *testing.T) {
			envStoreAPI(t, saved, oldPair, 0)
			writeTestConfig(t, map[string]any{"installDir": t.TempDir(), "providerConfig": saved})
			out, err := runCmd(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, fix) {
				t.Errorf("the output does not name %q:\n%s", fix, out)
			}
		})
	}
}

func TestAuthMethodChangeWithAReadOnlyWorkerEnv(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write a read-only file")
	}
	path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	out, _ := runCmd(t, setBedrock("--auth-method", "iam-role")...)
	if !strings.Contains(out, "worker-env unset AWS_ACCESS_KEY_ID") || strings.Contains(out, "Removed") {
		t.Errorf("the output does not say that the keys are still there:\n%s", out)
	}
}

// A credential of another method that stays (the method did not change) can
// still win over the chosen one, so the user must hear of it.
func TestProviderCommandsNameCredentialsOfAnotherMethod(t *testing.T) {
	for _, args := range [][]string{setBedrock("--auth-method", "iam-role"), setupBedrock()} {
		dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "iam-role"}, oldPair)
		out, err := runCmd(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "AWS_ACCESS_KEY_ID") || !strings.Contains(out, "worker-env unset") {
			t.Errorf("%v: the output does not name the keys that are left:\n%s", args, out)
		}

		envStoreAPI(t, map[string]any{"provider": "bedrock", "bedrockAuth": "iam-role"}, oldPair, 0)
		if out, err = runCmd(t, args...); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "AWS_ACCESS_KEY_ID") || !strings.Contains(out, "worker-env unset") {
			t.Errorf("%v, no Docker: the output does not name the keys that are left:\n%s", args, out)
		}
	}
}

func TestAuthMethodChangeKeepsStdoutJSON(t *testing.T) {
	for _, args := range [][]string{setBedrock("--auth-method", "iam-role", "--json"), setupBedrock("--auth-method", "iam-role", "--json")} {
		path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair)
		out, stderr, err := runCmdStderr(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Errorf("stdout is not one JSON object: %v\n%s", err, out)
		}
		if !strings.Contains(stderr, "AWS_ACCESS_KEY_ID") {
			t.Errorf("stderr does not name the removed keys:\n%s", stderr)
		}
		if got := awsCredentials(readEnvLines(path)); len(got) != 0 {
			t.Errorf("credentials left in worker.env: %v", got)
		}
	}
}

// Old keys used to hide that the worker cannot read the profile.
func TestProfileAuthSaysWhenTheWorkerHasNoAWSFolder(t *testing.T) {
	saved := map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}
	for _, args := range [][]string{setBedrock("--auth-method", "profile"), setupBedrock("--auth-method", "profile", "--aws-profile", "corp")} {
		path := dockerInstallWithEnv(t, saved, oldPair)
		out, err := runCmd(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "reposwarm upgrade all") {
			t.Errorf("%v: the output does not say how ~/.aws gets to the worker:\n%s", args, out)
		}

		compose := strings.TrimSuffix(path, "worker.env") + "docker-compose.yml"
		mounted := "services:\n  worker:\n    volumes:\n      - type: bind\n        source: \"/h/.aws\"\n        target: /home/app/.aws\n"
		if err := os.WriteFile(compose, []byte(mounted), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, _ = runCmd(t, args...); strings.Contains(out, "reposwarm upgrade all") {
			t.Errorf("%v: the folder is mounted, but the output asks for an upgrade:\n%s", args, out)
		}
	}
}
