package commands

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// usersCompose is a compose file that somebody else wrote. A folder called
// "temporal" with such a file is common: Temporal has its own.
const usersCompose = "services:\n  temporal:\n    image: temporalio/auto-setup:1.29\n"

// newLocalOverAnswers runs `new --local` while something answers with 200 on
// every port, and returns the output and the docker commands.
func newLocalOverAnswers(t *testing.T, typed string, args ...string) (out, docker string, err error) {
	t.Helper()
	fakeHTTP(t, func(*http.Request) int { return 200 })
	stubDocker(t)
	log := logDocker(t)
	stdinFrom(t, typed)
	out, err = runCmd(t, append([]string{"new", "--local"}, args...)...)
	data, _ := os.ReadFile(log)
	return out, string(data), err
}

// logDocker makes the docker of stubDocker write its arguments to a file.
// It lists one old container, "old1".
func logDocker(t *testing.T) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "docker.log")
	stub := "#!/bin/sh\necho \"$*\" >> '" + log + "'\ncase \"$1\" in ps) echo old1;; *) echo '{\"State\":\"running\",\"Health\":\"healthy\"}';; esac\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return log
}

// writeTree writes files (path below dir -> content).
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func wantTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("a file is gone: %v", err)
		} else if string(got) != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// A folder of the user's own is not an install, whatever answers on the ports.
func TestNewLocalKeepsAFolderThatIsNotAnInstall(t *testing.T) {
	mine := map[string]string{"mywork/code.txt": "precious", "logs/mine.log": "mine", "api/main.go": "mine"}
	for _, tc := range []struct{ name, typed, flag string }{
		{"--force", "", "--force"},
		{"d, then no to the plan", "d\nn\n", ""},
		{"d, then yes", "d\ny\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			savedBedrockConfig(t)
			dir := filepath.Join(t.TempDir(), "projects")
			writeTree(t, dir, mine)
			args := []string{"--dir", dir}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}

			out, docker, err := newLocalOverAnswers(t, tc.typed, args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}

			wantTree(t, dir, mine)
			if strings.Contains(docker, "down -v") {
				t.Errorf("volumes were removed for a folder that is no install:\n%s", docker)
			}
			if strings.Contains(out, "Existing Installation Detected") {
				t.Errorf("a folder of the user's own was called an install:\n%s", out)
			}
		})
	}
}

// A running install that is replaced loses its containers and their data.
// Files stay, also the settings and the results in the default folder.
func TestNewLocalReplacesAnInstallAndKeepsFiles(t *testing.T) {
	keep := map[string]string{
		"arch-hub/repo.arch.md":                "results",
		"notes.txt":                            "mine",
		"temporal/.dynamodb-carry-1/shared.db": "tables",
		"api/patch.diff":                       "mine",
	}
	for _, tc := range []struct{ name, typed, flag string }{
		{"--force", "", "--force"},
		{"--force --json", "", "--json"},
		{"d and yes", "d\ny\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			savedBedrockConfig(t)
			dir := filepath.Join(os.Getenv("HOME"), ".reposwarm")
			writeTree(t, dir, keep)
			writeTree(t, dir, map[string]string{
				"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal(),
				"temporal/worker.env":         "GITHUB_TOKEN=ghp_FAKE\n",
			})
			args := []string{}
			switch tc.flag {
			case "--json":
				args = append(args, "--force", "--json")
			case "--force":
				args = append(args, "--force")
			}

			out, docker, err := newLocalOverAnswers(t, tc.typed, args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}

			wantTree(t, dir, keep)
			wantBedrockKept(t)
			if !strings.Contains(docker, "compose down -v\n") {
				t.Errorf("the old containers and volumes were not removed:\n%s", docker)
			}
			for _, kept := range []string{filepath.Join(dir, "arch-hub"), "config.json", "worker.env.bak."} {
				if !strings.Contains(out, kept) {
					t.Errorf("the output does not say that %s was kept:\n%s", kept, out)
				}
			}
			backups, _ := filepath.Glob(filepath.Join(dir, "temporal", "worker.env.bak.*"))
			if len(backups) != 1 {
				t.Fatalf("worker.env backups = %v, want one", backups)
			}
			if got, _ := os.ReadFile(backups[0]); string(got) != "GITHUB_TOKEN=ghp_FAKE\n" {
				t.Errorf("worker.env backup = %q", got)
			}
			if tc.flag == "--json" {
				var doc map[string]any
				if err := json.Unmarshal([]byte(out), &doc); err != nil {
					t.Errorf("the output is not one JSON document: %v\n%s", err, out)
				}
			}
		})
	}
}

// "No" to the plan comes before anything is torn down.
func TestNewLocalNoToThePlanChangesNothing(t *testing.T) {
	savedBedrockConfig(t)
	dir := filepath.Join(os.Getenv("HOME"), ".reposwarm")
	files := map[string]string{
		"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal(),
		"temporal/.env":               "API_BEARER_TOKEN=old\n",
		"temporal/worker.env":         "GITHUB_TOKEN=ghp_FAKE\n",
		"arch-hub/repo.arch.md":       "results",
	}
	writeTree(t, dir, files)

	out, docker, err := newLocalOverAnswers(t, "d\nn\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	wantTree(t, dir, files)
	wantBedrockKept(t)
	if strings.Contains(docker, "down") || strings.Contains(docker, "rm") {
		t.Errorf("docker was asked to remove something after a no:\n%s", docker)
	}
	if !strings.Contains(out, "Delete the containers and data") {
		t.Errorf("the plan does not say what is deleted:\n%s", out)
	}
}

// The set-up writes temporal/docker-compose.yml and temporal/.env. It must not
// write over somebody else's.
func TestNewLocalRefusesATemporalFolderOfTheUser(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"docker-compose.yml", map[string]string{"temporal/docker-compose.yml": usersCompose}},
		{".env", map[string]string{"temporal/.env": "MY_API_BEARER_TOKEN=x\nPASSWORD=mine\n"}},
		{"compose.yaml", map[string]string{"temporal/compose.yaml": usersCompose}}, // docker compose prefers it to ours
		{"compose.yml", map[string]string{"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal(), "temporal/compose.yml": usersCompose}},
	} {
		for _, flag := range []string{"--force", "--json", "--for-agent"} {
			if len(tc.files) > 1 && flag != "--force" {
				continue // `new` stops earlier: the install runs
			}
			t.Run(tc.name+" "+flag, func(t *testing.T) {
				savedBedrockConfig(t)
				dir := t.TempDir()
				writeTree(t, dir, tc.files)

				out, docker, err := newLocalOverAnswers(t, "", "--dir", dir, flag)

				wantTree(t, dir, tc.files)
				if strings.Contains(docker, "compose down") || strings.Contains(docker, "compose up") {
					t.Errorf("docker compose ran on the user's file:\n%s", docker)
				}
				said := out
				if err != nil {
					said += err.Error()
				} else if flag != "--json" {
					t.Errorf("no error:\n%s", out)
				}
				if want := filepath.Join(dir, "temporal", tc.name); !strings.Contains(said, want) {
					t.Errorf("the error does not name %s:\n%s", want, said)
				}
				if entries, _ := os.ReadDir(dir); len(entries) != 1 {
					t.Errorf("something was written next to temporal: %v", entries)
				}
			})
		}
	}
}

// The number in an old .pid file can belong to any program by now.
func TestNewLocalKillsNoProcessFromAPIDFile(t *testing.T) {
	kill, err := exec.LookPath("kill")
	if err != nil {
		t.Skip("no kill command")
	}
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- other.Wait() }()
	t.Cleanup(func() { _ = other.Process.Kill() })

	savedBedrockConfig(t)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal(),
		"worker/worker.pid":           fmt.Sprint(other.Process.Pid),
	})
	fakeHTTP(t, func(*http.Request) int { return 200 })
	stubDocker(t)
	if err := os.Symlink(kill, filepath.Join(os.Getenv("PATH"), "kill")); err != nil {
		t.Fatal(err)
	}
	stdinFrom(t, "")

	out, err := runCmd(t, "new", "--local", "--force", "--dir", dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("a program that is not ours was killed: %v", err)
	}
	select {
	case err := <-ended:
		t.Fatalf("a program that is not ours was killed: %v", err)
	default:
	}
	if want := fmt.Sprintf("kill %d", other.Process.Pid); !strings.Contains(out, want) {
		t.Errorf("the output does not name the process that was left (%q):\n%s", want, out)
	}
}

// Containers of the old "temporal" project are removed only when they were
// started from this install. The user can have a project of that name.
func TestNewLocalCleansUpOnlyItsOwnOldContainers(t *testing.T) {
	savedBedrockConfig(t)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal()})

	_, docker, err := newLocalOverAnswers(t, "", "--force", "--dir", dir)
	if err != nil {
		t.Fatal(err)
	}

	want := "label=" + "com.docker.compose.project.working_dir=" + filepath.Join(dir, config.ComposeSubDir)
	for _, line := range strings.Split(docker, "\n") {
		if strings.HasPrefix(line, "ps -a -q") && !strings.Contains(line, want) {
			t.Errorf("containers are looked up without %q: %s", want, line)
		}
	}
	if !strings.Contains(docker, "rm -f old1") {
		t.Errorf("the old containers of this install were not removed:\n%s", docker)
	}
}

// Enter at the plan is a yes, the end of input is not: it would delete data
// that nobody agreed to delete.
func TestNewLocalReplacesNothingWithoutAnAnswer(t *testing.T) {
	for _, typed := range []string{"d\n", "d k\n"} {
		t.Run(typed, func(t *testing.T) {
			savedBedrockConfig(t)
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal()})

			out, docker, err := newLocalOverAnswers(t, typed, "--dir", dir)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(docker, "compose down") {
				t.Errorf("the install was removed without a yes:\n%s\n%s", docker, out)
			}
		})
	}
}

// Every install has the same project name in Docker. "up" in one folder takes
// over the containers of an install in another, and "down -v" deletes its data.
func TestNewLocalLeavesAnInstallInAnotherFolderAlone(t *testing.T) {
	install := map[string]string{"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal()}
	for _, tc := range []struct {
		name       string
		files      map[string]string
		unreadable bool // the other folder
	}{
		{"both are installs", install, false},
		{"a new folder", nil, false},
		{"the other folder cannot be read", install, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			savedBedrockConfig(t)
			dir, parent := t.TempDir(), t.TempDir()
			other := filepath.Join(parent, "temporal")
			writeTree(t, dir, tc.files)
			writeTree(t, other, map[string]string{"docker-compose.yml": "x"})
			if tc.unreadable {
				if os.Geteuid() == 0 {
					t.Skip("root reads everything")
				}
				if err := os.Chmod(parent, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
			}
			fakeHTTP(t, func(*http.Request) int { return 200 })
			stubDocker(t)
			log := logDocker(t)
			stub := "#!/bin/sh\necho \"$*\" >> '" + log + "'\ncase \"$1\" in ps) echo '" + other + "';; *) echo ok;; esac\n"
			if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "docker"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			stdinFrom(t, "")

			_, err := runCmd(t, "new", "--local", "--force", "--dir", dir)

			if err == nil || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), "docker compose -p reposwarm down") {
				t.Errorf("error = %v, want one that names %s and the way out", err, other)
			}
			docker, _ := os.ReadFile(log)
			if strings.Contains(string(docker), "compose down") || strings.Contains(string(docker), "compose up") {
				t.Errorf("the other install was touched:\n%s", docker)
			}
			wantTree(t, dir, tc.files)
		})
	}
}

// docker compose reads COMPOSE_FILE from our .env too, before we write it.
func TestNewLocalRefusesAnEnvThatNamesAnotherProject(t *testing.T) {
	for _, line := range []string{"COMPOSE_FILE=../mine/compose.yaml", "COMPOSE_PROJECT_NAME=mine"} {
		t.Run(line, func(t *testing.T) {
			savedBedrockConfig(t)
			dir := t.TempDir()
			files := map[string]string{
				"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal(),
				"temporal/.env":               "API_BEARER_TOKEN=old\n" + line + "\n",
			}
			writeTree(t, dir, files)

			_, docker, err := newLocalOverAnswers(t, "", "--force", "--dir", dir)

			if err == nil || !strings.Contains(err.Error(), "COMPOSE_") {
				t.Errorf("error = %v, want one about the line in .env", err)
			}
			if strings.Contains(docker, "compose down") {
				t.Errorf("docker compose ran on the other project:\n%s", docker)
			}
			wantTree(t, dir, files)
		})
	}
}

// An open connection to port 3000 makes the CLI itself a user of that port,
// and the set-up frees its ports with kill -9.
func TestIsServiceUpLeavesNoConnectionOpen(t *testing.T) {
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "{}") }))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.Start()
	defer srv.Close()
	if !isServiceUp(srv.URL) {
		t.Fatal("the server was not seen")
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Error("the connection stays open after the check")
	}
}

// The user can have added lines to our .env. The set-up writes it again, also
// when uninstall removed the rest and left only that file.
func TestNewLocalKeepsLinesTheUserAddedToEnv(t *testing.T) {
	const env = "API_BEARER_TOKEN=old\nMY_SECRET=only-copy\n"
	for _, tc := range []struct {
		name, flag string
		files      map[string]string
	}{
		{"over an install", "--force", map[string]string{"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal(), "temporal/.env": env}},
		{"after an uninstall", "--force", map[string]string{"temporal/.env": env}},
		{"after an uninstall, json", "--json", map[string]string{"temporal/.env": env}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			savedBedrockConfig(t)
			dir := t.TempDir()
			writeTree(t, dir, tc.files)

			out, _, err := newLocalOverAnswers(t, "", tc.flag, "--dir", dir)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(out, ".env.bak.") {
				t.Errorf("the output does not name the backup:\n%s", out)
			}
			backups, _ := filepath.Glob(filepath.Join(dir, "temporal", ".env.bak.*"))
			if len(backups) != 1 {
				t.Fatalf(".env backups = %v, want one", backups)
			}
			wantTree(t, filepath.Dir(backups[0]), map[string]string{filepath.Base(backups[0]): env})
		})
	}
}

func TestNewLocalWithABrokenConfigChangesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(os.Getenv("HOME"), ".reposwarm")
	files := map[string]string{"config.json": "{broken", "temporal/docker-compose.yml": bootstrap.TemporalComposeLocal()}
	writeTree(t, dir, files)

	_, docker, err := newLocalOverAnswers(t, "", "--force")

	if err == nil || !strings.Contains(err.Error(), "config") {
		t.Errorf("error = %v, want one about config.json", err)
	}
	wantTree(t, dir, files)
	if strings.Contains(docker, "compose down") {
		t.Errorf("the install was removed:\n%s", docker)
	}
}

// COMPOSE_FILE in the shell would point docker compose at another project.
func TestNewLocalIgnoresComposeFileOfTheShell(t *testing.T) {
	savedBedrockConfig(t)
	t.Setenv("COMPOSE_FILE", "/elsewhere/compose.yaml")
	t.Setenv("COMPOSE_PROJECT_NAME", "elsewhere")
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"temporal/docker-compose.yml": bootstrap.TemporalComposeLocal()})
	fakeHTTP(t, func(*http.Request) int { return 200 })
	stubDocker(t)
	log := filepath.Join(t.TempDir(), "docker.log")
	stub := "#!/bin/sh\necho \"$* [$COMPOSE_FILE$COMPOSE_PROJECT_NAME]\" >> '" + log + "'\n[ \"$1\" = ps ] || echo '{\"State\":\"running\",\"Health\":\"healthy\"}'\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	stdinFrom(t, "")
	if _, err := runCmd(t, "new", "--local", "--force", "--dir", dir); err != nil {
		t.Fatal(err)
	}
	docker, _ := os.ReadFile(log)
	if !strings.Contains(string(docker), "compose down -v []\n") {
		t.Errorf("docker compose saw the shell's project:\n%s", docker)
	}
}
