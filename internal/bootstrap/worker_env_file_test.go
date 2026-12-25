package bootstrap

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// What reposwarm-api reads from the same bytes.
func TestWorkerEnvFileIsReadAsTheAPIReadsIt(t *testing.T) {
	data := "\ufeffGITHUB_TOKEN=a\r\n#LOG_LEVEL=no\nMODEL=\"q\" \nMAX_TOKENS=1\nMAX_TOKENS=2\nCLAUDE_MODEL=\nMODEL_ID=x\u0085\nDEFAULT_REPO_URL=x\u0086\n" +
		"LASTLINESECRETabc123==\nHTTPS_PROXY=hidden\nAWS_REGION=eu-west-1"
	env, leftOut := parseWorkerEnv(data)
	want := map[string]string{"AWS_REGION": "eu-west-1", "CLAUDE_MODEL": "", "DEFAULT_REPO_URL": "x\u0086", "GITHUB_TOKEN": "a", "MAX_TOKENS": "2", "MODEL": "\"q\""}
	if !maps.Equal(env, want) {
		t.Errorf("env = %q\nwant  %q", env, want)
	}
	if said := showNames(leftOut); said != "HTTPS_PROXY, MODEL_ID, 1 more" {
		t.Errorf("left out: %s", said)
	}
}

// startEnv is what a start and a restart give the worker, with no login on the
// machine but the one in shell. all is every word the user can see.
func startEnv(t *testing.T, saved config.ProviderConfig, file string, shell map[string]string) (env map[string]string, all string, err error) {
	t.Helper()
	dir := t.TempDir()
	for _, key := range append([]string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_SHARED_CREDENTIALS_FILE", "AWS_CONFIG_FILE",
		"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_BEDROCK_BASE_URL", "GITHUB_TOKEN"}, providerKeys...) {
		t.Setenv(key, shell[key])
		if _, set := shell[key]; !set {
			os.Unsetenv(key)
		}
	}
	t.Setenv("HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "worker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worker", ".env"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Provider: saved, ProviderEnvVars: config.WorkerEnvVars(&saved, config.DefaultModelID)}
	lines, notes, err := workerEnv(dir, cfg)
	all = strings.Join(notes, "\n")
	if err != nil {
		all += err.Error()
	}
	env = map[string]string{}
	for _, line := range lines { // the last one counts, as in exec
		key, value, _ := strings.Cut(line, "=")
		env[key] = value
	}
	return env, all, err
}

// login shows the provider settings that decide where a key goes.
func login(env map[string]string) string {
	var got []string
	for _, key := range slices.Concat([]string{"CLAUDE_CODE_USE_BEDROCK"}, endpointKeys, awsLoginKeys) {
		if env[key] != "" {
			got = append(got, env[key])
		}
	}
	return strings.Join(got, " ")
}

const (
	fileKey   = "ANTHROPIC_API_KEY=v-file-key\n"
	fileURL   = "ANTHROPIC_BASE_URL=v-file-url\n"
	fileID    = "AWS_ACCESS_KEY_ID=v-file-id\n"
	fileLogin = fileID + "AWS_SECRET_ACCESS_KEY=v-file-secret\n"
	bedrockOn = "CLAUDE_CODE_USE_BEDROCK=1\nCLAUDE_PROVIDER=bedrock\n"
	refused   = "refused"
)

// Each provider in the config, against each provider in worker/.env, both with
// full, half and no credentials.
func TestProviderInConfigAgainstProviderInWorkerEnv(t *testing.T) {
	files := []struct{ name, text string }{
		{"empty", ""},
		{"anthropic", fileKey},
		{"proxy", fileURL + fileKey}, {"proxy, no key", fileURL},
		{"bedrock", bedrockOn + fileLogin}, {"bedrock, half a pair", bedrockOn + fileID}, {"bedrock, no login", bedrockOn},
	}
	bedrock := func(auth config.BedrockAuthMethod) config.ProviderConfig {
		return config.ProviderConfig{Provider: config.ProviderBedrock, BedrockAuth: auth}
	}
	tests := []struct {
		name  string
		saved config.ProviderConfig
		want  [7]string // one for each file
	}{
		{"anthropic", config.ProviderConfig{Provider: config.ProviderAnthropic, APIKey: "v-own"},
			[7]string{"v-own", "v-own", "v-own", "v-own", "v-own", "v-own", "v-own"}},
		{"anthropic, no key", config.ProviderConfig{Provider: config.ProviderAnthropic},
			[7]string{refused, "v-file-key", refused, refused, refused, refused, refused}},
		{"anthropic, the file has the proxy key", config.ProviderConfig{Provider: config.ProviderAnthropic, ProxyKey: "v-file-key"},
			[7]string{refused, refused, refused, refused, refused, refused, refused}},
		{"litellm", config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyURL: "v-px", ProxyKey: "v-pk"},
			[7]string{"v-px v-pk", "v-px v-pk", "v-px v-pk", "v-px v-pk", "v-px v-pk", "v-px v-pk", "v-px v-pk"}},
		{"litellm, only a URL", config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyURL: "v-px"},
			[7]string{refused, refused, refused, refused, refused, refused, refused}},
		{"litellm, only a key", config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyKey: "v-pk"},
			[7]string{refused, refused, refused, refused, refused, refused, refused}},
		{"litellm, nothing", config.ProviderConfig{Provider: config.ProviderLiteLLM},
			[7]string{refused, refused, "v-file-url v-file-key", refused, refused, refused, refused}},
		{"litellm, the file has the Anthropic key", config.ProviderConfig{Provider: config.ProviderLiteLLM, APIKey: "v-file-key"},
			[7]string{refused, refused, refused, refused, refused, refused, refused}},
		{"bedrock, method not chosen", bedrock(""), [7]string{"1", "1", "1", "1", "1 v-file-id v-file-secret", "1", "1"}},
		{"bedrock, iam-role", bedrock(config.BedrockAuthIAMRole), [7]string{"1", "1", "1", "1", "1", "1", "1"}},
		{"bedrock, access-keys", bedrock(config.BedrockAuthAccessKeys), [7]string{refused, refused, refused, refused, "1 v-file-id v-file-secret", refused, refused}},
		{"bedrock, profile", config.ProviderConfig{Provider: config.ProviderBedrock, BedrockAuth: config.BedrockAuthProfile, AWSProfile: "v-prof"},
			[7]string{"1 v-prof", "1 v-prof", "1 v-prof", "1 v-prof", "1 v-prof", "1 v-prof", "1 v-prof"}},
		{"no provider: the file is used whole", config.ProviderConfig{},
			[7]string{"", "v-file-key", "v-file-url v-file-key", "v-file-url", "1 v-file-id v-file-secret", "1 v-file-id", "1"}},
	}
	for _, tt := range tests {
		for i, file := range files {
			t.Run(tt.name+" / "+file.name, func(t *testing.T) {
				// A model, a region and a token stand in each file.
				env, said, err := startEnv(t, tt.saved, file.text+"AWS_REGION=v-old-region\nANTHROPIC_MODEL=v-old-model\nGITHUB_TOKEN=v-token\n", nil)
				if strings.Contains(said, "v-") {
					t.Errorf("a value is shown:\n%s", said)
				}
				got := login(env)
				if err != nil {
					got = refused
				}
				if got != tt.want[i] {
					t.Errorf("got %q, want %q\n%s", got, tt.want[i], said)
				}
				// Every line of the file that the worker does not get is named.
				for _, line := range strings.Split(strings.TrimSpace(file.text), "\n") {
					key, value, _ := strings.Cut(line, "=")
					if err != nil && tt.saved.Provider == config.ProviderBedrock && strings.HasPrefix(key, "CLAUDE_") {
						continue // the same in the config
					}
					if value != "" && env[key] != value && !strings.Contains(said, key) {
						t.Errorf("%s is not named:\n%s", key, said)
					}
				}
				if err != nil {
					return
				}
				if fromFile := env["AWS_REGION"] == "v-old-region" && env["ANTHROPIC_MODEL"] == "v-old-model"; fromFile != (tt.saved.Provider == "") {
					t.Errorf("region %q, model %q", env["AWS_REGION"], env["ANTHROPIC_MODEL"])
				}
				if env["GITHUB_TOKEN"] != "v-token" || !strings.Contains(said, "AWS_REGION") {
					t.Errorf("token %q; said:\n%s", env["GITHUB_TOKEN"], said)
				}
			})
		}
	}
}

// Other logins for Bedrock, and a shell that has a login too: a set is never mixed.
func TestWorkerLoginIsOneSet(t *testing.T) {
	const bearer = "AWS_BEARER_TOKEN_BEDROCK=v-bearer\n"
	bedrock := func(auth config.BedrockAuthMethod) config.ProviderConfig {
		return config.ProviderConfig{Provider: config.ProviderBedrock, BedrockAuth: auth}
	}
	anthropic, litellm := config.ProviderConfig{Provider: config.ProviderAnthropic}, config.ProviderConfig{Provider: config.ProviderLiteLLM}
	tests := []struct {
		name  string
		saved config.ProviderConfig
		file  string
		shell map[string]string
		want  string
	}{
		{"the Bedrock key only", bedrock(config.BedrockAuthAPIKeys), fileLogin + bearer, nil, "1 v-bearer"},
		{"the profile only", bedrock(config.BedrockAuthSSO), fileLogin + "AWS_PROFILE=v-prof\n", nil, "1 v-prof"},
		{"no session of the shell", bedrock(config.BedrockAuthAccessKeys), fileLogin, map[string]string{"AWS_ACCESS_KEY_ID": "v-sh", "AWS_SESSION_TOKEN": "v-sh", "AWS_PROFILE": "v-sh"}, "1 v-file-id v-file-secret"},
		{"the shell's own", bedrock(config.BedrockAuthAccessKeys), fileID, map[string]string{"AWS_ACCESS_KEY_ID": "v-shid", "AWS_SECRET_ACCESS_KEY": "v-shsecret"}, "1 v-shid v-shsecret"},
		{"the shell has a URL: its own key", anthropic, fileKey, map[string]string{"ANTHROPIC_BASE_URL": "v-shurl", "ANTHROPIC_API_KEY": "v-shkey"}, "v-shurl v-shkey"},
		{"the shell has a URL, no key", anthropic, fileKey, map[string]string{"ANTHROPIC_BASE_URL": "v-shurl"}, refused},
		{"the shell has headers for its gateway", anthropic, fileKey, map[string]string{"ANTHROPIC_CUSTOM_HEADERS": "v-sh"}, refused},
		{"the shell has a token for its gateway", litellm, fileURL + fileKey, map[string]string{"ANTHROPIC_AUTH_TOKEN": "v-sh"}, refused},
		{"the shell has a Bedrock URL", bedrock(config.BedrockAuthAPIKeys), bearer, map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": "v-sh"}, refused},
		{"the shell's key gives way", anthropic, fileKey, map[string]string{"ANTHROPIC_API_KEY": "v-sh"}, "v-file-key"},
		{"a URL that the worker cannot read", anthropic, "export " + fileURL + fileKey, nil, refused},
		{"a URL in small letters", anthropic, "anthropic_base_url=v-x\n" + fileKey, nil, refused},
		{"a URL of two quotes", litellm, "ANTHROPIC_BASE_URL=\"\"\n" + fileKey, nil, refused},
		{"a pair without its session", bedrock(config.BedrockAuthAccessKeys), fileLogin + "AWS_SESSION_TOKEN=v-x\n", map[string]string{"AWS_PROFILE": "v-shprof"}, "1 v-shprof"},
		{"a profile of two quotes", bedrock(config.BedrockAuthProfile), "AWS_PROFILE=\"\"\n", map[string]string{"AWS_ACCESS_KEY_ID": "v-shid", "AWS_SECRET_ACCESS_KEY": "v-shsecret"}, "1 v-shid v-shsecret"},
		{"Bedrock chosen in the shell", anthropic, "", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_PROFILE": "v-shprof"}, "1 v-shprof"},
		{"a credentials file named in the shell", bedrock(config.BedrockAuthAccessKeys), "", map[string]string{"AWS_SHARED_CREDENTIALS_FILE": "v-sh"}, "1"},
		{"no provider, an empty line", config.ProviderConfig{}, "ANTHROPIC_API_KEY=\n", map[string]string{"ANTHROPIC_API_KEY": "v-shkey"}, "v-shkey"},
		{"no key of the shell", litellm, fileURL, map[string]string{"ANTHROPIC_API_KEY": "v-sh"}, refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, said, err := startEnv(t, tt.saved, tt.file, tt.shell)
			got := login(env)
			if err != nil {
				got = refused
			}
			if got != tt.want || strings.Contains(said, "v-") {
				t.Errorf("got %q, want %q; said:\n%s", got, tt.want, said)
			}
		})
	}
}

// Without a provider in the config the file wins, and what picks another one is named.
func TestWorkerEnvFileThatPicksAnotherProviderIsNamed(t *testing.T) {
	_, said, _ := startEnv(t, config.ProviderConfig{}, "CLAUDE_CODE_USE_BEDROCK=1\nANTHROPIC_BASE_URL=http://proxy\nGITHUB_TOKEN=x\n", nil)
	if !strings.Contains(said, "for ANTHROPIC_BASE_URL, CLAUDE_CODE_USE_BEDROCK.") {
		t.Errorf("said %q", said)
	}
}

// Start and restart both use the rule, and a restart asks it before the worker is stopped.
func TestStartAndRestartUseTheProviderInConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, key := range slices.Concat(claudeGateway, bedrockGateway, providerKeys) {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, "worker", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(".git/config", "[remote \"origin\"]\n\turl = https://github.com/reposwarm/reposwarm.git\n", 0o644)
	write(".git/HEAD", "ref: refs/heads/main\n", 0o644)
	write("src/worker.py", "", 0o644)
	write(".env", fileURL+fileKey, 0o600)
	write(".venv/bin/python", "#!/bin/sh\necho \"$ANTHROPIC_BASE_URL $ANTHROPIC_API_KEY.\" > got\nwhile :; do sleep 0.1; done\n", 0o755)
	with := func(saved config.ProviderConfig) *Config {
		return &Config{Provider: saved, ProviderEnvVars: config.WorkerEnvVars(&saved, "m")}
	}
	wantGot := func(want string) {
		t.Helper()
		got := ""
		for end := time.Now().Add(5 * time.Second); got != want+".\n" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			data, _ := os.ReadFile(filepath.Join(dir, "worker", "got"))
			got = string(data)
		}
		if got != want+".\n" {
			t.Errorf("the worker got %q, want %q", got, want)
		}
	}
	pid := func() int {
		status, _ := LocalServiceStatus(dir, "worker", &Config{})
		return status.PID
	}

	if err := LocalStart(dir, "worker", with(config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyURL: "px", ProxyKey: "pk"})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = LocalStop(dir, "worker", &Config{}) })
	wantGot("px pk")

	before := pid()
	err := LocalRestart(dir, "worker", with(config.ProviderConfig{Provider: config.ProviderAnthropic}))
	if err == nil || !strings.Contains(err.Error(), "The worker was not stopped") || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL") || strings.Contains(err.Error(), "v-") {
		t.Errorf("err = %v", err)
	}
	if before == 0 || pid() != before {
		t.Errorf("PID %d, then %d", before, pid())
	}

	if err := LocalRestart(dir, "worker", with(config.ProviderConfig{Provider: config.ProviderAnthropic, APIKey: "own"})); err != nil {
		t.Fatal(err)
	}
	wantGot(" own")
}

// The env template of the worker has "GITHUB_TOKEN=": it takes no token away.
func TestEmptyLineInWorkerEnvKeepsTheShellsValue(t *testing.T) {
	env, _, _ := startEnv(t, config.ProviderConfig{}, "GITHUB_TOKEN=\n", map[string]string{"GITHUB_TOKEN": "v-shell"})
	if env["GITHUB_TOKEN"] != "v-shell" {
		t.Errorf("token = %q", env["GITHUB_TOKEN"])
	}
}
