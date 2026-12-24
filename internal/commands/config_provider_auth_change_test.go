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

	{"setup: api-keys to half a new pair", "api-keys", oldPair + "AWS_BEARER_TOKEN_BEDROCK=BK\n", setupBedrock("--auth-method", "access-keys", "--aws-key", "AKNEW"),
		"AWS_ACCESS_KEY_ID=AKNEW\nAWS_SECRET_ACCESS_KEY=SKOLD\nAWS_BEARER_TOKEN_BEDROCK=BK\n"},
	// Without a credential for the new method the old one is all there is.
	{"set: keys to api-keys, no Bedrock key", "access-keys", oldPair + oldToken, setBedrock("--auth-method", "api-keys", "--check"), oldPair + oldToken},
	{"set: keys to profile, no profile", "access-keys", oldPair, setBedrock("--auth-method", "profile"), oldPair},
	{"set: keys to sso, no profile", "access-keys", oldPair, setBedrock("--auth-method", "sso"), oldPair},
	{"set: api-keys to keys, no pair", "api-keys", "AWS_BEARER_TOKEN_BEDROCK=BK\n", setBedrock("--auth-method", "access-keys"), "AWS_BEARER_TOKEN_BEDROCK=BK\n"},
	{"set: api-keys to keys, half a pair", "api-keys", "AWS_ACCESS_KEY_ID=AK\nAWS_BEARER_TOKEN_BEDROCK=BK\n", setBedrock("--auth-method", "access-keys"),
		"AWS_ACCESS_KEY_ID=AK\nAWS_BEARER_TOKEN_BEDROCK=BK\n"},
	{"setup: keys to api-keys, no Bedrock key", "access-keys", oldPair, setupBedrock("--auth-method", "api-keys"), oldPair},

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
	{"setup: same method, no key", "access-keys", allOld, setupBedrock("--auth-method", "access-keys"), allOld},
	{"setup: no method", "access-keys", allOld, setupBedrock("--model", "opus"), allOld},
	// The keys go to the saved method, so the old token does not fit them.
	{"setup: a new pair, no method", "access-keys", oldPair + oldToken, setupBedrock("--aws-key", "AKNEW", "--aws-secret", "SKNEW"),
		"AWS_ACCESS_KEY_ID=AKNEW\nAWS_SECRET_ACCESS_KEY=SKNEW\n"},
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

// mountAWSFolder writes a docker-compose.yml that gives the worker ~/.aws.
func mountAWSFolder(t *testing.T, workerEnvPath string) {
	t.Helper()
	compose := strings.TrimSuffix(workerEnvPath, "worker.env") + "docker-compose.yml"
	mounted := "services:\n  worker:\n    volumes:\n      - type: bind\n        source: \"/h/.aws\"\n        target: /home/app/.aws\n"
	if err := os.WriteFile(compose, []byte(mounted), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAuthMethodChangeDropsOldCredentialsFromWorkerEnv(t *testing.T) {
	tests := append(slices.Clone(authChanges),
		// The token belongs to this pair; giving the pair again changes nothing.
		authChange{"setup: the same pair again", "access-keys", oldPair + oldToken,
			setupBedrock("--auth-method", "access-keys", "--aws-key", "AKOLD", "--aws-secret", "SKOLD"), oldPair + oldToken},
		authChange{"setup: the same pair again, in quotes before", "access-keys", "AWS_ACCESS_KEY_ID=\"AKOLD\"\nAWS_SECRET_ACCESS_KEY='SKOLD'\n" + oldToken,
			setupBedrock("--auth-method", "access-keys", "--aws-key", "AKOLD", "--aws-secret", "SKOLD"), oldPair + oldToken},
		// An API key for Bedrock does not open CodeCommit.
		authChange{"setup: keys to api-keys, CodeCommit needs the keys", "access-keys", "CODECOMMIT_ENABLED=true\n" + oldPair,
			setupBedrock("--auth-method", "api-keys", "--bedrock-key", "BK"), oldPair + "AWS_BEARER_TOKEN_BEDROCK=BK\n"})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": tc.saved}, "GITHUB_TOKEN=ghp_FAKE\n"+tc.env)
			mountAWSFolder(t, path)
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

// With Docker the worker reads worker.env. The API of --api-url can be another
// server's, so nothing is deleted there.
func TestAuthMethodChangeLeavesTheAPIAloneWithDocker(t *testing.T) {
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
	if got := awsCredentials(readEnvLines(composeDir + "/worker.env")); len(got) != 0 {
		t.Errorf("worker.env still has %v", got)
	}
	if got := awsCredentials(stored()); !maps.Equal(got, envOf(oldPair)) {
		t.Errorf("the API has %v, want what it had", got)
	}
}

const ( // for envStoreAPI
	refusePuts    = -2
	masksSettings = -3
)

// envStoreAPI fakes the API of an install without Docker: it keeps the
// worker env behind the API, starting with env, and returns a function that
// reads it. The status refuse, if not 0, is the answer to every DELETE; -1
// means that the API does not even list the env, refusePuts that it takes no
// new value, masksSettings that ?reveal=true does not show a profile name.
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
			if refuse == -1 {
				w.WriteHeader(500)
				_, _ = w.Write([]byte(`{"error":"stub refused"}`))
				return
			}
			entries := []map[string]any{{"key": "AWS_PROFILE", "value": "x", "source": "environment", "set": true}}
			for key, value := range stored {
				if key != "AWS_PROFILE" || r.URL.Query().Get("reveal") != "true" || refuse == masksSettings {
					value = "***"
				}
				entries = append(entries, map[string]any{"key": key, "value": value, "source": ".env", "set": true})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"entries": entries}})
			return
		case http.MethodPut:
			if refuse == refusePuts {
				w.WriteHeader(500)
				_, _ = w.Write([]byte(`{"error":"stub refused"}`))
				return
			}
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
	slow := []string{"setup: keys to iam-role", "setup: a new pair", "setup: same method, no key", "setup: keys to api-keys, no Bedrock key"}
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
			if tc.name == "set: keys to api-keys" { // DynamoDB needs the pair
				want = envOf(tc.env)
			}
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
		for _, refuse := range []int{500, -1, refusePuts} {
			t.Run(fmt.Sprintf("the API refuses (%d): %s", refuse, args[2]), func(t *testing.T) {
				fix := fix
				if refuse == -1 { // the CLI does not know what is there
					fix = "reposwarm config worker-env list"
				}
				stored := envStoreAPI(t, saved, oldPair, refuse)
				out, err := runCmd(t, args...)
				if got := awsCredentials(stored()); !maps.Equal(got, envOf(oldPair)) {
					t.Errorf("credentials behind the API = %v, want the old pair", got)
				}
				if args[2] == "setup" && refuse == 500 {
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
			if !strings.Contains(out, "reposwarm config worker-env list") {
				t.Errorf("the output does not say where to look:\n%s", out)
			}
		})
	}
}

// The new key comes first: when the API refuses it, the old ones must stay.
func TestAFailedNewCredentialKeepsTheOldOnes(t *testing.T) {
	stored := envStoreAPI(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair+oldToken, refusePuts)
	_, err := runCmd(t, setupBedrock("--auth-method", "api-keys", "--bedrock-key", "BK")...)
	if err == nil {
		t.Error("want an error")
	}
	if got := awsCredentials(stored()); !maps.Equal(got, envOf(oldPair+oldToken)) {
		t.Errorf("credentials behind the API = %v, want the old ones", got)
	}
}

// afterKeptProfile are ordinary commands that name no profile.
var afterKeptProfile = [][]string{
	setBedrock("--model", "opus"),
	setupBedrock("--model", "haiku"),
	{"config", "set", "provider", "bedrock"},
	{"config", "worker-env", "set", "LOG_LEVEL", "debug"},
	setBedrock("--auth-method", "sso", "--check"),
	setBedrock("--region", "eu-west-1"),
}

// withCat puts 'cat' in PATH, with which 'worker-env set' reads worker.env.
func withCat(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink("/bin/cat", dir+"/cat"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// checkProfileStays runs the commands and wants the worker's profile, and the
// one in the config, to be as given after each of them.
func checkProfileStays(t *testing.T, env func() map[string]string, worker, saved string, commands ...[]string) {
	t.Helper()
	for _, args := range append([][]string{nil}, commands...) {
		if args != nil {
			if _, err := runCmd(t, args...); err != nil {
				t.Fatalf("%v: %v", args, err)
			}
		}
		if got := env()["AWS_PROFILE"]; got != worker {
			t.Errorf("after %v: AWS_PROFILE = %q, want %q", args, got, worker)
		}
		if got := loadTestConfig(t).ProviderConfig.AWSProfile; got != saved {
			t.Errorf("after %v: the config has the profile %q, want %q", args, got, saved)
		}
	}
}

// A profile set by hand is not replaced by the saved one when none is given.
func TestSetupKeepsAProfileSetByHand(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{}, "")
	withCat(t)
	for _, args := range [][]string{
		setupBedrock("--auth-method", "profile", "--aws-profile", "corp"),
		{"config", "worker-env", "set", "AWS_PROFILE", "team"},
		setupBedrock("--model", "opus"),
	} {
		if _, err := runCmd(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	env := func() map[string]string { return readEnvLines(path) }
	checkProfileStays(t, env, "team", "team", afterKeptProfile...)

	// A name the user gives is used.
	if _, err := runCmd(t, setupBedrock("--aws-profile", "third")...); err != nil {
		t.Fatal(err)
	}
	checkProfileStays(t, env, "third", "third", afterKeptProfile...)
}

// 'provider set' takes no profile, so it never replaces the worker's.
func TestProviderSetKeepsAProfileSetByHand(t *testing.T) {
	path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "profile", "awsProfile": "corp"}, "AWS_PROFILE=\"team\"\n")
	withCat(t)
	out, err := runCmd(t, setBedrock("--model", "opus")...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "AWS_PROFILE=team") {
		t.Errorf("the output does not name the profile that stays:\n%s", out)
	}
	checkProfileStays(t, func() map[string]string { return readEnvLines(path) }, `"team"`, "team", afterKeptProfile...)
}

// The wizard shows the saved profile, or "default". When Enter leaves another
// one in the worker, the user must hear of it.
func TestAProfileThatStaysIsNamed(t *testing.T) {
	for _, saved := range []string{"", "corp"} {
		path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys", "awsProfile": saved}, oldPair)
		withCat(t)
		mountAWSFolder(t, path)
		if _, err := runCmd(t, "config", "worker-env", "set", "AWS_PROFILE", "team"); err != nil {
			t.Fatal(err)
		}
		atATerminal(t)
		stdinFrom(t, "2\n\n3\n\n\n\n")
		out, err := runCmd(t, "config", "provider", "setup")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "AWS_PROFILE=team") {
			t.Errorf("the output does not name the profile that stays:\n%s", out)
		}
		checkProfileStays(t, func() map[string]string { return readEnvLines(path) }, "team", "team", afterKeptProfile...)
	}
}

// Without Docker the name comes from the API. When the API does not show it,
// the worker's profile and the one in the config both stay as they are.
func TestAKeptProfileBehindTheAPI(t *testing.T) {
	saved := map[string]any{"provider": "bedrock", "bedrockAuth": "profile", "awsProfile": "corp"}
	commands := [][]string{setBedrock("--model", "opus"), {"config", "set", "provider", "bedrock"}, {"config", "model", "pin"},
		setBedrock("--auth-method", "sso"), setupBedrock("--model", "haiku"), setBedrock()}
	for name, tc := range map[string]struct {
		api  int
		want string // in the config
	}{
		"the API shows it": {0, "team"}, "the API masks it": {masksSettings, "corp"}, "the API lists nothing": {-1, "corp"},
	} {
		t.Run(name, func(t *testing.T) {
			stored := envStoreAPI(t, saved, "AWS_PROFILE=team\n", tc.api)
			out, err := runCmd(t, setBedrock("--region", "eu-west-1")...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "worker-env set AWS_PROFILE") {
				t.Errorf("the output does not say how to set another profile:\n%s", out)
			}
			checkProfileStays(t, stored, "team", tc.want, commands...)
		})
	}
	t.Run("the wizard's default is not saved", func(t *testing.T) {
		stored := envStoreAPI(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair+"AWS_PROFILE=team\n", masksSettings)
		atATerminal(t)
		stdinFrom(t, "2\n\n3\n\n\n\n")
		if _, err := runCmd(t, "config", "provider", "setup"); err != nil {
			t.Fatal(err)
		}
		checkProfileStays(t, stored, "team", "", setBedrock("--model", "opus"))
	})
	t.Run("a worker with no profile gets the saved one", func(t *testing.T) {
		stored := envStoreAPI(t, saved, "", 0)
		checkProfileStays(t, stored, "", "corp")
		if _, err := runCmd(t, setBedrock()...); err != nil {
			t.Fatal(err)
		}
		checkProfileStays(t, stored, "corp", "corp", commands...)
	})
}

// A name with a comment behind it is not one the CLI can read.
func TestAProfileWithACommentIsNotSaved(t *testing.T) {
	const line = `"team" # note`
	path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "profile", "awsProfile": "corp"}, "AWS_PROFILE="+line+"\n")
	withCat(t)
	checkProfileStays(t, func() map[string]string { return readEnvLines(path) }, line, "corp", afterKeptProfile...)
}

// The config can hold a name that never reached the worker. It is replaced by
// the worker's, so the output names it.
func TestTheProfileThatLeavesTheConfigIsNamed(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "profile", "awsProfile": "newprof"}, "AWS_PROFILE=team\n")
	out, err := runCmd(t, setBedrock()...)
	if err != nil || !strings.Contains(out, "newprof") {
		t.Errorf("does not name newprof (%v):\n%s", err, out)
	}
}

func TestModelPinSendsTheProfileOnlyToAWorkerWithoutOne(t *testing.T) {
	saved := map[string]any{"provider": "bedrock", "bedrockAuth": "profile", "awsProfile": "corp"}
	for env, want := range map[string]string{"": "corp", "AWS_PROFILE=team\n": "team"} {
		stored := envStoreAPI(t, saved, env, 0)
		if _, err := runCmd(t, "config", "model", "pin"); err != nil {
			t.Fatal(err)
		}
		if got := stored()["AWS_PROFILE"]; got != want {
			t.Errorf("worker with %q: AWS_PROFILE = %q, want %q", env, got, want)
		}
	}
}

func TestHalfAPairIsNamedWithoutAMethodToo(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair)
	out, err := runCmd(t, setupBedrock("--aws-key", "AKNEW")...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "worker-env set AWS_SECRET_ACCESS_KEY") {
		t.Errorf("the missing half is not named:\n%s", out)
	}
}

// The old session token does not fit a new pair. Half of one leaves it there, so
// the commands that finish the pair must name it too.
func TestHalfANewPairNamesTheOldToken(t *testing.T) {
	const unsetToken = "reposwarm config worker-env unset AWS_SESSION_TOKEN"
	for _, half := range [][]string{{"--aws-key", "AKNEW"}, {"--aws-secret", "SKNEW"}} {
		path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair+oldToken)
		withCat(t)
		out, err := runCmd(t, setupBedrock(half...)...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, unsetToken) {
			t.Errorf("%v: the old token is not named:\n%s", half, out)
		}
		for _, line := range strings.Split(out, "\n") {
			if _, command, found := strings.Cut(line, "reposwarm config worker-env "); found {
				args := strings.Fields(strings.Replace(command, "<value>", "OTHERHALF", 1))
				if _, err := runCmd(t, append([]string{"config", "worker-env"}, args...)...); err != nil {
					t.Fatalf("%q: %v", command, err)
				}
			}
		}
		if _, err := runCmd(t, setBedrock("--model", "opus")...); err != nil {
			t.Fatal(err)
		}
		got := awsCredentials(readEnvLines(path))
		if _, hasToken := got["AWS_SESSION_TOKEN"]; hasToken || len(got) != 2 {
			t.Errorf("%v: after the printed commands the worker has %v, want a pair and no token", half, got)
		}
	}
	// The same half, or no token: nothing to say.
	for env, key := range map[string]string{oldPair: "AKNEW", oldPair + oldToken: "AKOLD"} {
		dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, env)
		if out, err := runCmd(t, setupBedrock("--aws-key", key)...); err != nil || strings.Contains(out, "AWS_SESSION_TOKEN") {
			t.Errorf("speaks of a token (%v):\n%s", err, out)
		}
	}
}

// Naming the method once more does not make the missing key appear.
func TestAMissingCredentialIsNamedEveryTime(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "api-keys"}, "")
	out, err := runCmd(t, setBedrock("--auth-method", "api-keys", "--check")...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "worker-env set AWS_BEARER_TOKEN_BEDROCK") {
		t.Errorf("the output does not name the missing key:\n%s", out)
	}
}

func TestAMissingCredentialIsNamedWithTheCommandThatSetsIt(t *testing.T) {
	for method, want := range map[string]string{
		"api-keys": "reposwarm config worker-env set AWS_BEARER_TOKEN_BEDROCK",
		"profile":  "reposwarm config worker-env set AWS_PROFILE",
	} {
		dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": "access-keys"}, oldPair)
		out, err := runCmd(t, setBedrock("--auth-method", method, "--check")...)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{want, "reposwarm config worker-env unset AWS_ACCESS_KEY_ID"} {
			if !strings.Contains(out, text) {
				t.Errorf("%s: the output does not say %q:\n%s", method, text, out)
			}
		}
	}
}

// In the wizard only a typed answer is a choice.
func TestWizardAuthQuestion(t *testing.T) {
	keys := oldPair + oldToken
	tests := []struct {
		name, saved, profile, env, typed, want string
		savedAfter, profileAfter               string
	}{
		{"Enter, access-keys saved", "access-keys", "", keys, "2\nus-west-2\n\n\n\n", keys, "access-keys", ""},
		{"Enter, nothing saved", "", "", keys, "2\nus-west-2\n\n\n\n", keys, "iam-role", ""},
		{"Enter, a profile saved", "profile", "corp", "AWS_PROFILE=corp\n", "2\nus-west-2\n\n\n\n", "AWS_PROFILE=corp\n", "profile", "corp"},
		{"iam-role typed", "access-keys", "", keys, "2\nus-west-2\n1\n\n\n", "", "iam-role", ""},
		{"profile typed, with a name", "access-keys", "", keys, "2\nus-west-2\n3\ncorp\n\n\n", "AWS_PROFILE=corp\n", "profile", "corp"},
		{"profile typed, Enter keeps the saved name", "access-keys", "corp", keys, "2\nus-west-2\n3\n\n\n\n", "AWS_PROFILE=corp\n", "profile", "corp"},
		{"profile typed, no name", "access-keys", "", keys, "2\nus-west-2\n3\n\n\n\n", keys + "AWS_PROFILE=default\n", "profile", "default"},
		{"api-keys typed, no key", "access-keys", "", keys, "2\nus-west-2\n4\n\n\n\n", keys, "api-keys", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock", "bedrockAuth": tc.saved, "awsProfile": tc.profile}, tc.env)
			mountAWSFolder(t, path)
			atATerminal(t)
			stdinFrom(t, tc.typed)
			out, err := runCmd(t, "config", "provider", "setup")
			if err != nil {
				t.Fatal(err)
			}
			if got, want := awsCredentials(readEnvLines(path)), envOf(tc.want); !maps.Equal(got, want) {
				t.Errorf("credentials in worker.env = %v, want %v\n%s", got, want, out)
			}
			saved := loadTestConfig(t).ProviderConfig
			if string(saved.BedrockAuth) != tc.savedAfter || saved.AWSProfile != tc.profileAfter {
				t.Errorf("saved %q and profile %q, want %q and %q", saved.BedrockAuth, saved.AWSProfile, tc.savedAfter, tc.profileAfter)
			}
			enter := "Enter keeps " + tc.saved
			if tc.saved == "" {
				enter = "Enter changes no credential"
			}
			if !strings.Contains(out, enter) {
				t.Errorf("the question does not say %q:\n%s", enter, out)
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

		if got := awsCredentials(readEnvLines(path)); got["AWS_ACCESS_KEY_ID"] == "" {
			t.Errorf("%v: the keys went although the profile cannot work: %v", args, got)
		}

		mountAWSFolder(t, path)
		if out, _ = runCmd(t, args...); strings.Contains(out, "reposwarm upgrade all") {
			t.Errorf("%v: the folder is mounted, but the output asks for an upgrade:\n%s", args, out)
		}
	}
}
