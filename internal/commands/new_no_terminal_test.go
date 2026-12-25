package commands

import (
	"bufio"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// savedBedrockConfig makes a throwaway HOME whose config names Bedrock.
func savedBedrockConfig(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	cfg := &config.Config{DefaultModel: "us.anthropic.claude-opus-5-5", ModelChosen: true}
	cfg.ProviderConfig.Provider = config.ProviderBedrock
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

func wantBedrockKept(t *testing.T) {
	t.Helper()
	cfg := loadTestConfig(t)
	if got := cfg.ProviderConfig.Provider; got != config.ProviderBedrock {
		t.Errorf("saved provider = %q, want bedrock", got)
	}
	if got := cfg.DefaultModel; got != "us.anthropic.claude-opus-5-5" {
		t.Errorf("saved defaultModel = %q, want it unchanged", got)
	}
}

// fakeHTTP answers every request of the process and records it.
func fakeHTTP(t *testing.T, status func(*http.Request) int) *[]string {
	t.Helper()
	var requests []string
	old := http.DefaultTransport
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.String())
		return &http.Response{StatusCode: status(r), Body: http.NoBody, Request: r}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	return &requests
}

// The wizard's defaults are for a person who presses Enter. With no terminal
// they would replace the saved provider.
func TestProviderSetupWithoutATerminalNeedsTheFlag(t *testing.T) {
	for _, typed := range []string{"", "\n\n\n\n", "2\n"} {
		t.Run(typed, func(t *testing.T) {
			savedBedrockConfig(t)
			stdinFrom(t, typed)

			_, err := runCmd(t, "config", "provider", "setup")

			if err == nil || !strings.Contains(err.Error(), "reposwarm config provider setup --provider anthropic --api-key <key>") {
				t.Errorf("error = %v, want one that names a command to run instead", err)
			}
			wantBedrockKept(t)
		})
	}
}

// The flags need no terminal.
func TestProviderSetupWithFlagsNeedsNoTerminal(t *testing.T) {
	savedBedrockConfig(t)
	stdinFrom(t, "")
	if _, err := runCmd(t, "config", "provider", "setup", "--provider", "anthropic", "--api-key", "k"); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).ProviderConfig.Provider; got != config.ProviderAnthropic {
		t.Errorf("saved provider = %q, want anthropic", got)
	}
}

// `new --local` in a script starts the stack and leaves the saved provider
// and the git settings alone.
func TestNewLocalWithoutATerminalKeepsTheProvider(t *testing.T) {
	for _, typed := range []string{"", "y\ny\n2\n\n\n\n\n"} {
		t.Run(typed, func(t *testing.T) {
			savedBedrockConfig(t)
			fakeHTTP(t, func(*http.Request) int { return 200 })
			stubDocker(t)
			stdinFrom(t, typed)
			dir := filepath.Join(t.TempDir(), "install")

			out, err := runCmd(t, "new", "--local", "--dir", dir)
			if err != nil {
				t.Fatalf("new --local: %v\n%s", err, out)
			}

			wantBedrockKept(t)
			if got := loadTestConfig(t).InstallDir; got != dir {
				t.Errorf("saved installDir = %q, want %q: the stack was not set up", got, dir)
			}
			workerEnv, err := os.ReadFile(filepath.Join(dir, bootstrap.ComposeSubDir, "worker.env"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(workerEnv), "ARCH_HUB") || strings.Contains(string(workerEnv), "ANTHROPIC") {
				t.Errorf("provider or git settings were written with nobody to answer:\n%s", workerEnv)
			}
			for _, text := range []string{"The saved provider was kept: bedrock\n", "reposwarm config provider set bedrock\n", "reposwarm restart worker\n"} {
				if !strings.Contains(out, text) {
					t.Errorf("the output lacks %q:\n%s", text, out)
				}
			}
			if strings.Contains(out, "No provider was set") {
				t.Errorf("the output says that no provider was set:\n%s", out)
			}
		})
	}
}

// With no provider saved, `new --local` says so. The command it names must
// work where it is printed: without a terminal that takes --provider.
func TestNewLocalSaysHowToSetTheProvider(t *testing.T) {
	const (
		notSet      = "No provider was set"
		withFlag    = "reposwarm config provider setup --provider "
		interactive = "Skipped. Configure later: reposwarm config provider setup\n"
	)
	tests := []struct {
		name     string
		terminal bool
		want     []string
		wantNot  []string
	}{
		{"no terminal", false, []string{
			notSet,
			withFlag + "anthropic --api-key <key>\n",
			withFlag + "bedrock --region <region>\n",
			withFlag + "litellm --proxy-url <url>\n",
		}, []string{interactive}},
		{"a no at a terminal", true, []string{interactive}, []string{notSet, withFlag}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("ANTHROPIC_API_KEY", "")
			t.Setenv("REPOSWARM_API_TOKEN", "")
			fakeHTTP(t, func(*http.Request) int { return 200 })
			stubDocker(t)
			stdinFrom(t, "")
			if tc.terminal {
				atATerminal(t)
			}

			out, err := runCmd(t, "new", "--local", "--dir", filepath.Join(t.TempDir(), "install"))
			if err != nil {
				t.Fatalf("new --local: %v\n%s", err, out)
			}

			for _, text := range tc.want {
				if !strings.Contains(out, text) {
					t.Errorf("the output lacks %q:\n%s", text, out)
				}
			}
			for _, text := range tc.wantNot {
				if strings.Contains(out, text) {
					t.Errorf("the output has %q:\n%s", text, out)
				}
			}
			if got := loadTestConfig(t).ProviderConfig.Provider; got != "" {
				t.Errorf("saved provider = %q, want none", got)
			}
		})
	}
}

// `config worker-env set` writes to worker.env only when the file is there.
// `new --local` prints that command, so it must leave the file, also when no
// provider was set and the shell has no AWS keys to put in it.
func TestNewLocalLeavesAWorkerEnv(t *testing.T) {
	const token, hub = "GITHUB_TOKEN=ghp_FAKE\n", "ARCH_HUB_BASE_URL=https://github.com/o\n"
	git := [][]string{
		{"config", "worker-env", "set", "GITHUB_TOKEN", "ghp_FAKE"},
		{"config", "worker-env", "set", "ARCH_HUB_BASE_URL", "https://github.com/o"},
	}
	provider := []string{"config", "provider", "setup", "--provider", "anthropic", "--api-key", "k"}
	tests := []struct {
		name     string
		terminal bool
		steps    [][]string
		want     []string
	}{
		{"a no at a terminal", true, git, []string{token, hub}},
		{"git, then the provider", false, [][]string{git[0], git[1], provider}, []string{token, hub, "ANTHROPIC_API_KEY=k\n"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := freshNewLocal(t, "\nn\nn\n", tc.terminal, "") // ready, provider, git
			path := filepath.Join(dir, bootstrap.ComposeSubDir, "worker.env")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != 0o600 {
				t.Errorf("worker.env mode = %o, want 600", got)
			}
			for _, args := range tc.steps {
				if _, err := runCmd(t, args...); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tc.want {
				if !strings.Contains(string(data), line) {
					t.Errorf("worker.env lacks %q:\n%s", line, data)
				}
			}
		})
	}
}

// A worker.env that is already there keeps every byte and its mode.
func TestNewLocalLeavesAnExistingWorkerEnvAlone(t *testing.T) {
	const before = "# mine\nGITHUB_TOKEN=ghp_FAKE\n\nB=2\nA=1"
	dir, out := freshNewLocal(t, "", false, before)
	if !strings.Contains(out, "Configure provider now?") {
		t.Fatalf("the set-up did not run:\n%s", out)
	}
	path := filepath.Join(dir, bootstrap.ComposeSubDir, "worker.env")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != before {
		t.Errorf("worker.env = %q, want it unchanged", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("worker.env mode = %o, want 640 as before", info.Mode().Perm())
	}
}

// worker.env can be a link to a file that is not there yet.
func TestEnsureWorkerEnvCreatesTheTargetOfALink(t *testing.T) {
	dir := t.TempDir()
	composeDir := filepath.Join(dir, bootstrap.ComposeSubDir)
	if err := os.MkdirAll(composeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "secrets.env")
	if err := os.Symlink(target, filepath.Join(composeDir, "worker.env")); err != nil {
		t.Fatal(err)
	}
	if err := ensureWorkerEnv(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Error(err)
	}
}

// "Restart worker?" does what the answer says.
func TestNewLocalRestartsTheWorkerOnlyOnAYes(t *testing.T) {
	const restarting = "Restarting worker..."
	tests := []struct {
		name        string
		answer      string
		wantRestart bool
	}{
		{"y", "y\n", true},
		{"n", "n\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Answers: ready, provider, four times Enter in the wizard,
			// restart, git.
			_, out := freshNewLocal(t, "\ny\n"+"\n\n\n\n"+tc.answer+"n\n", true, "")
			if !strings.Contains(out, "Restart worker to apply new settings?") {
				t.Fatalf("the question was not asked:\n%s", out)
			}
			if got := strings.Contains(out, restarting); got != tc.wantRestart {
				t.Errorf("restarted = %v, want %v:\n%s", got, tc.wantRestart, out)
			}
		})
	}
}

// freshNewLocal runs `new --local` with nothing saved and no AWS keys in the
// shell, and returns the install directory and the output. A workerEnv other
// than "" is there before the run, with mode 0640.
func freshNewLocal(t *testing.T, typed string, terminal bool, workerEnv string) (dir, out string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	asked := map[string]bool{}
	fakeHTTP(t, func(r *http.Request) int {
		first := !asked[r.URL.String()]
		asked[r.URL.String()] = true
		if first && workerEnv != "" {
			return 503 // nothing runs yet, or `new` would stop at the old install
		}
		return 200
	})
	stubDocker(t)
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE"} {
		t.Setenv(key, "")
	}
	if terminal {
		atATerminal(t)
		typeLineByLine(t, typed)
	} else {
		stdinFrom(t, typed)
	}
	dir = filepath.Join(t.TempDir(), "install")
	if workerEnv != "" {
		composeDir := filepath.Join(dir, bootstrap.ComposeSubDir)
		if err := os.MkdirAll(composeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(composeDir, "worker.env"), []byte(workerEnv), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runCmd(t, "new", "--local", "--dir", dir)
	if err != nil {
		t.Fatalf("new --local: %v\n%s", err, out)
	}
	return dir, out
}

// typeLineByLine makes each read of stdin give one line at most, as a terminal
// does: the questions of one command do not share a reader, and one that reads
// ahead takes the answers of the next.
func typeLineByLine(t *testing.T, typed string) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, w := os.NewFile(uintptr(fds[0]), "stdin"), os.NewFile(uintptr(fds[1]), "typed")
	for _, line := range strings.SplitAfter(typed, "\n") {
		if line == "" {
			continue
		}
		if _, err := w.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; r.Close(); w.Close() })
}

// stubDocker leaves a PATH with a docker that starts nothing and says all
// is well.
func stubDocker(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	stubs := map[string]string{
		"docker": "#!/bin/sh\necho '{\"State\":\"running\",\"Health\":\"healthy\"}'\n",
		"git":    "#!/bin/sh\necho git version 2.0\n",
	}
	for name, stub := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := exec.LookPath("cat") // reads worker.env
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cat, filepath.Join(bin, "cat")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	portInUse := bootstrap.PortInUse
	bootstrap.PortInUse = func(string, string) bool { return false }
	t.Cleanup(func() { bootstrap.PortInUse = portInUse })
	// A key pair in the shell: the set-up writes it to worker.env.
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFAKE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fake")
}

// A private repo is created on GitHub only when a person says yes.
func TestArchHubRepoIsCreatedOnlyOnATypedYes(t *testing.T) {
	tests := []struct {
		name       string
		terminal   bool
		answer     string // to "Create it now?"
		wantCreate bool
	}{
		{"no terminal, end of input", false, "", false},
		{"no terminal, a piped yes", false, "y\n", false},
		{"terminal, Ctrl-D", true, "", false},
		{"terminal, no", true, "n\n", false},
		{"terminal, only Enter", true, "\n", true},
		{"terminal, y", true, "y\n", true},
		{"terminal, yes", true, "yes\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.terminal {
				atATerminal(t)
			}
			requests := fakeHTTP(t, func(r *http.Request) int {
				if r.Method == http.MethodPost {
					return 201
				}
				return 404 // the hub repo does not exist
			})
			installDir := t.TempDir()
			composeDir := filepath.Join(installDir, bootstrap.ComposeSubDir)
			if err := os.MkdirAll(composeDir, 0o755); err != nil {
				t.Fatal(err)
			}
			env := "ARCH_HUB_BASE_URL=https://github.com/o\nARCH_HUB_REPO_NAME=hub\nGITHUB_TOKEN=ghp_FAKE\n"
			if err := os.WriteFile(filepath.Join(composeDir, "worker.env"), []byte(env), 0o600); err != nil {
				t.Fatal(err)
			}

			// Enter twice: keep the hub URL and the repo name.
			reader := bufio.NewReader(strings.NewReader("\n\n" + tc.answer))
			setupArchHub(reader, &config.Config{InstallDir: installDir})

			created := false
			for _, r := range *requests {
				created = created || strings.HasPrefix(r, "POST ")
			}
			if created != tc.wantCreate {
				t.Errorf("repo created = %v, want %v; requests: %v", created, tc.wantCreate, *requests)
			}
		})
	}
}
