package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// sandbox is a throwaway HOME with a real CLI binary, which uninstall can
// delete, and a docker that only writes down what it was asked.
type sandbox struct {
	t               *testing.T
	home, bin, path string
}

// builtCLI builds the CLI once and returns the program.
var builtCLI = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "reposwarm-test")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "reposwarm")
	if out, err := exec.Command("go", "build", "-o", path, "../testguard/reposwarm").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w\n%s", err, out)
	}
	return os.ReadFile(path)
})

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	root := t.TempDir()
	s := &sandbox{t: t, home: filepath.Join(root, "home"), bin: filepath.Join(root, "cli", "reposwarm"), path: filepath.Join(root, "path")}
	cli, err := builtCLI()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.bin, cli, 0o755); err != nil {
		t.Fatal(err)
	}
	s.write("", "code.txt", "mine")
	if err := os.Mkdir(s.path, 0o755); err != nil {
		t.Fatal(err)
	}
	// Only these programs: no pgrep, kill or lsof can reach the machine.
	for _, name := range []string{"git", "ps"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(s.path, name)); err != nil {
			t.Fatal(err)
		}
	}
	docker := "#!/bin/sh\necho \"$*\" >> \"$HOME/../docker.log\"\ncase \"$*\" in ps*) echo \"$OTHER_FOLDER\";; esac\n"
	if err := os.WriteFile(filepath.Join(s.path, "docker"), []byte(docker), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *sandbox) write(dir, name, text string) string {
	s.t.Helper()
	path := filepath.Join(s.home, dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return path
}

func (s *sandbox) git(dir string, args ...string) {
	s.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = filepath.Join(s.home, dir)
	cmd.Env = append(os.Environ(), "HOME="+s.home)
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// noPort is the port of Temporal in a sandbox: nobody listens there, while a real
// one can run on 7233.
const noPort = "1"

// config saves a config.json that names installDir ("" is the default folder).
func (s *sandbox) config(installDir string) {
	data, _ := json.Marshal(config.Config{InstallDir: installDir, TemporalPort: noPort})
	s.write(".reposwarm", "config.json", string(data))
}

const ourCompose = `name: reposwarm
services:
  postgres:
    volumes:
      - temporal-data:/var/lib/postgresql/data
  temporal:
    environment:
      - SKIP_DEFAULT_NAMESPACE_CREATION=false
  api:
    image: ghcr.io/reposwarm/api:latest
volumes:
  temporal-data:
`

// install writes what `new --local` writes.
func (s *sandbox) install(dir string) {
	s.write(dir, "temporal/docker-compose.yml", ourCompose)
	s.write(dir, "temporal/.env", "API_BEARER_TOKEN=x\nAPI_PORT=3000\nUI_PORT=3001\n")
	s.write(dir, "temporal/worker.env", "GITHUB_TOKEN=x\n")
	s.write(dir, "temporal/worker.env.bak.20261224T085700Z", "GITHUB_TOKEN=x\n")
	s.write(dir, "temporal/.upgrade.lock", "")
	s.write(dir, "temporal/.dynamodb-carry-123/shared-local-instance.db", "x")
	s.write(dir, "logs/install-20261224-085700.log", "RepoSwarm Install Log\n")
	s.write(dir, "INSTALL.md", "# RepoSwarm Local Installation Guide\n")
	s.write(dir, "REPOSWARM_INSTALL.md", "# REPOSWARM_INSTALL.md — Agent Instructions\n")
}

// clone writes a service folder as the first releases left it.
func (s *sandbox) clone(dir, service, url string) {
	at := filepath.Join(dir, service)
	s.write(at, "main.txt", "code")
	s.write(at, ".gitignore", ".env*\nnode_modules/\ntemp/\n.venv\n__pycache__/\n")
	s.git(at, "init", "-q", "-b", "main")
	s.git(at, "remote", "add", "origin", url)
	s.git(at, "add", ".")
	s.git(at, "commit", "-qm", "code")
	s.git(at, "update-ref", "refs/remotes/origin/main", "HEAD")
	s.write(at, map[string]string{"api": ".env", "worker": ".env", "ui": ".env.local"}[service], "PORT=3000\n")
	s.write(at, service+".log", "started\n")
}

func (s *sandbox) run(typed string, env []string, args ...string) string {
	s.t.Helper()
	cmd := exec.Command(s.bin, args...)
	cmd.Dir = s.home
	cmd.Env = append([]string{"HOME=" + s.home, "PATH=" + s.path, "NO_COLOR=1"}, env...)
	cmd.Stdin = strings.NewReader(typed)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out) + "\n[" + err.Error() + "]"
	}
	return string(out)
}

func (s *sandbox) dockerLog() string {
	data, _ := os.ReadFile(filepath.Join(s.home, "..", "docker.log"))
	return string(data)
}

func (s *sandbox) wantThere(out string, names ...string) {
	s.t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(s.home, name)); err != nil {
			s.t.Errorf("%s is gone; output:\n%s", name, out)
		}
	}
}

func (s *sandbox) wantGone(out string, names ...string) {
	s.t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(s.home, name)); err == nil {
			s.t.Errorf("%s is still there; output:\n%s", name, out)
		}
	}
}

func TestUninstallKeepsTheFilesOfTheUser(t *testing.T) {
	for _, dir := range []string{"projects", ".", ".reposwarm"} {
		for _, flag := range []string{"--force", "--for-agent", ""} {
			t.Run(dir+" "+flag, func(t *testing.T) {
				s := newSandbox(t)
				s.config(filepath.Join(s.home, dir))
				s.install(dir)
				mine := []string{"code.txt"}
				for _, name := range []string{
					"mywork/code.txt", "logs/my.log", "logs/install-20260101-000000.log", "README.md",
					"temporal/notes.txt", "temporal/compose.yaml", "temporal/.dynamodb-carry-123/notes.txt",
					"temporal/.env.bak.20261224T085700Z",
				} {
					s.write(dir, name, "MINE=1\n")
					mine = append(mine, filepath.Join(dir, name))
				}
				s.write(".reposwarm", "arch-hub/repo.arch.md", "result")
				s.write(".reposwarm", "providers.json", "{}")

				args := []string{"uninstall"}
				if flag != "" {
					args = append(args, flag)
				}
				out := s.run("yes\n", nil, args...)

				s.wantThere(out, append(mine, ".reposwarm/arch-hub/repo.arch.md", ".reposwarm/providers.json")...)
				s.wantGone(out, ".reposwarm/config.json", filepath.Join(dir, "INSTALL.md"), filepath.Join(dir, "REPOSWARM_INSTALL.md"),
					filepath.Join(dir, "temporal/docker-compose.yml"), filepath.Join(dir, "temporal/.env"), filepath.Join(dir, "temporal/worker.env"),
					filepath.Join(dir, "temporal/worker.env.bak.20261224T085700Z"), filepath.Join(dir, "logs/install-20261224-085700.log"))
				keep := strings.Index(out, "Will Keep")
				if keep < 0 || keep > strings.Index(out, "Removing files") {
					t.Errorf("the kept files are not listed before the removal:\n%s", out)
				}
				if !strings.Contains(out, "arch-hub (your results)") {
					t.Errorf("arch-hub is not named:\n%s", out)
				}
			})
		}
	}
}

func TestUninstallRemovesAPlainInstallCompletely(t *testing.T) {
	for _, dir := range []string{".reposwarm", "reposwarm"} {
		t.Run(dir, func(t *testing.T) {
			s := newSandbox(t)
			s.config(filepath.Join(s.home, dir))
			s.install(dir)
			s.clone(dir, "api", "https://github.com/loki-bedlam/reposwarm-api.git")
			s.write(dir, "api/node_modules/x/index.js", "x")
			s.clone(dir, "worker", "https://github.com/royosherove/repo-swarm.git")
			s.write(dir, "worker/__pycache__/x.pyc", "x")
			s.clone(dir, "ui", "https://github.com/reposwarm/reposwarm-ui.git")
			// next dev writes these, and the worker leaves empty temp folders
			s.write(dir, "ui/AGENTS.md", "<!-- BEGIN:nextjs-agent-rules -->\nx\n<!-- END:nextjs-agent-rules -->\n\n<!-- BEGIN:nextjs-agent-upgrade -->\nx\n<!-- END:nextjs-agent-upgrade -->\n")
			if err := os.MkdirAll(filepath.Join(s.home, dir, "worker/temp/x"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(s.home, ".reposwarm/arch-hub"), 0o755); err != nil { // the set-up makes it empty
				t.Fatal(err)
			}

			out := s.run("yes\n", nil, "uninstall")

			s.wantGone(out, ".reposwarm", dir)
			s.wantThere(out, "code.txt")
			if _, err := os.Stat(s.bin); err == nil {
				t.Errorf("the CLI is still there:\n%s", out)
			}
			if !strings.Contains(s.dockerLog(), "down -v") {
				t.Errorf("containers were not removed: %s", s.dockerLog())
			}
		})
	}
}

func TestUninstallKeepsWorkInAServiceFolder(t *testing.T) {
	const ours = "https://github.com/reposwarm/reposwarm-api.git"
	tests := map[string]func(s *sandbox){
		"no git":       func(s *sandbox) { s.write("p/api", "main.txt", "mine") },
		"another repo": func(s *sandbox) { s.clone("p", "api", "https://github.com/me/api.git") },
		"own clone, no log": func(s *sandbox) {
			s.clone("p", "api", ours)
			_ = os.Remove(filepath.Join(s.home, "p/api/api.log"))
		},
		"new file":     func(s *sandbox) { s.clone("p", "api", ours); s.write("p/api", "new.txt", "mine") },
		"ignored file": func(s *sandbox) { s.clone("p", "api", ours); s.write("p/api", "temp/x", "mine") },
		"changed file": func(s *sandbox) { s.clone("p", "api", ours); s.write("p/api", "main.txt", "mine") },
		"hidden change": func(s *sandbox) {
			s.clone("p", "api", ours)
			s.git("p/api", "update-index", "--assume-unchanged", "main.txt")
			s.write("p/api", "main.txt", "mine")
		},
		"commit": func(s *sandbox) {
			s.clone("p", "api", ours)
			s.git("p/api", "commit", "-q", "--allow-empty", "-m", "mine")
		},
		"commit on another branch": func(s *sandbox) {
			s.clone("p", "api", ours)
			s.git("p/api", "checkout", "-qb", "mine")
			s.git("p/api", "commit", "-q", "--allow-empty", "-m", "mine")
			s.git("p/api", "checkout", "-q", "main")
		},
		"commit with only a tag": func(s *sandbox) {
			s.clone("p", "api", ours)
			s.git("p/api", "checkout", "-q", "--detach")
			s.git("p/api", "commit", "-q", "--allow-empty", "-m", "mine")
			s.git("p/api", "tag", "mine")
			s.git("p/api", "checkout", "-q", "main")
		},
		"commit after a hard reset": func(s *sandbox) {
			s.clone("p", "api", ours)
			s.git("p/api", "commit", "-q", "--allow-empty", "-m", "mine")
			s.git("p/api", "reset", "-q", "--hard", "HEAD^")
		},
		"stash": func(s *sandbox) {
			s.clone("p", "api", ours)
			s.write("p/api", "main.txt", "mine")
			s.git("p/api", "stash", "-q")
		},
		"link": func(s *sandbox) {
			s.clone("elsewhere", "api", ours)
			s.write("p", "x", "")
			_ = os.Symlink(filepath.Join(s.home, "elsewhere/api"), filepath.Join(s.home, "p/api"))
		},
	}
	for name, setUp := range tests {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			s.config(filepath.Join(s.home, "p"))
			s.install("p")
			setUp(s)

			out := s.run("", nil, "uninstall", "--force")

			s.wantThere(out, "p/api/main.txt")
			if !strings.Contains(out, "p/api (") {
				t.Errorf("the kept folder has no reason:\n%s", out)
			}
		})
	}
}

func TestUninstallKeepsLinksAndWhatIsBehindThem(t *testing.T) {
	s := newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	for _, name := range []string{"config.json", "temporal/worker.env"} {
		link := filepath.Join(s.home, ".reposwarm", name)
		target := filepath.Join(s.home, "dotfiles", filepath.Base(name))
		s.write("dotfiles", "x", "")
		if err := os.Rename(link, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	out := s.run("", nil, "uninstall", "--force")
	s.wantThere(out, "dotfiles/config.json", "dotfiles/worker.env")
}

func TestUninstallKeepConfig(t *testing.T) {
	for _, dir := range []string{".reposwarm", "p"} {
		s := newSandbox(t)
		s.config(filepath.Join(s.home, dir))
		s.install(dir)
		out := s.run("", nil, "uninstall", "--force", "--keep-config")
		s.wantThere(out, ".reposwarm/config.json", filepath.Join(dir, "temporal/worker.env"))
		s.wantGone(out, filepath.Join(dir, "temporal/docker-compose.yml"), filepath.Join(dir, "logs"))
	}

	s := newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	s.write(".reposwarm", "temporal/.env", "API_BEARER_TOKEN=x\nANTHROPIC_API_KEY=x\n")
	s.clone(".reposwarm", "worker", "https://github.com/reposwarm/reposwarm.git")
	s.clone(".reposwarm", "api", "https://github.com/reposwarm/reposwarm-api.git")
	s.clone(".reposwarm", "ui", "https://github.com/reposwarm/reposwarm-ui.git")
	out := s.run("", nil, "uninstall", "--force", "--keep-config")
	s.wantThere(out, ".reposwarm/temporal/.env", ".reposwarm/worker/.env", ".reposwarm/api/.env", ".reposwarm/ui/.env.local")
}

func TestUninstallChangesNothing(t *testing.T) {
	for name, run := range map[string]func(s *sandbox) string{
		"end of input": func(s *sandbox) string { return s.run("", nil, "uninstall") },
		"no":           func(s *sandbox) string { return s.run("no\n", nil, "uninstall") },
		"json":         func(s *sandbox) string { return s.run("yes\n", nil, "uninstall", "--json", "--force") },
		"broken config": func(s *sandbox) string {
			s.write(".reposwarm", "config.json", "{")
			return s.run("yes\n", nil, "uninstall", "--force")
		},
		"relative folder, run elsewhere": func(s *sandbox) string {
			s.config("sub")
			return s.run("yes\n", nil, "uninstall", "--force")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			s.config("")
			s.install(".reposwarm")
			out := run(s)
			s.wantThere(out, ".reposwarm/config.json", ".reposwarm/temporal/docker-compose.yml", ".reposwarm/INSTALL.md", "../cli/reposwarm")
			if log := s.dockerLog(); log != "" {
				t.Errorf("docker was called: %s", log)
			}
		})
	}
}

func TestUninstallTouchesOnlyItsOwnDockerProject(t *testing.T) {
	s := newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	s.write("other/temporal", "x", "")
	out := s.run("", []string{"OTHER_FOLDER=" + filepath.Join(s.home, "other/temporal")}, "uninstall", "--force")
	if strings.Contains(s.dockerLog(), "down") || !strings.Contains(out, "other/temporal") {
		t.Errorf("docker: %s\noutput: %s", s.dockerLog(), out)
	}

	s = newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	s.run("", []string{"COMPOSE_PROJECT_NAME=mine", "COMPOSE_FILE=/mine.yml"}, "uninstall", "--force")
	if !strings.Contains(s.dockerLog(), "compose -p reposwarm -f docker-compose.yml down -v") {
		t.Errorf("docker: %s", s.dockerLog())
	}

	s = newSandbox(t)
	s.config(filepath.Join(s.home, "p"))
	s.write("p", "temporal/docker-compose.yml", "services:\n  db:\n    image: postgres\n")
	s.write("p", "temporal/worker.env", "MINE=1")
	out = s.run("", nil, "uninstall", "--force")
	s.wantThere(out, "p/temporal/docker-compose.yml", "p/temporal/worker.env")
	if s.dockerLog() != "" {
		t.Errorf("docker: %s", s.dockerLog())
	}

	// One of our images does not make the user's file ours.
	s = newSandbox(t)
	s.config(filepath.Join(s.home, "p"))
	s.write("p", "temporal/docker-compose.yml", "name: shop\nservices:\n  ask:\n    image: ghcr.io/reposwarm/askbox:latest\n")
	s.write("p", "temporal/.env", "GITHUB_TOKEN=x\n")
	out = s.run("", nil, "uninstall", "--force")
	s.wantThere(out, "p/temporal/docker-compose.yml", "p/temporal/.env")
	if s.dockerLog() != "" {
		t.Errorf("docker: %s", s.dockerLog())
	}

	// Something of the user in our file: its container and all data stay.
	for name, compose := range map[string]string{
		"volume":          ourCompose + "  my-data:\n",
		"service":         strings.Replace(ourCompose, "services:\n", "services:\n  shop:\n    image: shop\n", 1),
		"second document": ourCompose + "---\nservices:\n  shop:\n    image: shop\n",
		"include":         ourCompose + "include:\n  - ../shop.yml\n",
		"another volume":  strings.Replace(ourCompose, "  temporal-data:\n", "  temporal-data:\n    name: shop-db\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			s.config("")
			s.install(".reposwarm")
			s.write(".reposwarm", "temporal/docker-compose.yml", compose)
			out := s.run("", nil, "uninstall", "--force")
			s.wantThere(out, ".reposwarm/temporal/docker-compose.yml", ".reposwarm/temporal/worker.env")
			if name == "second document" { // cannot be read, so all of it is left alone
				if s.dockerLog() != "" && strings.Contains(s.dockerLog(), "compose -p") {
					t.Errorf("docker: %s", s.dockerLog())
				}
				return
			}
			if log := s.dockerLog(); strings.Contains(log, "down") || !strings.Contains(log, "rm --stop --force postgres temporal api") {
				t.Errorf("docker: %s", log)
			}
		})
	}

	// Releases before v1.3.117 named the project after its folder: "temporal".
	s = newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	compose := strings.Replace(ourCompose, "name: reposwarm\nservices:\n", "services:\n  shop:\n    image: shop\n", 1)
	s.write(".reposwarm", "temporal/docker-compose.yml", compose)
	out = s.run("", []string{"OTHER_FOLDER=" + filepath.Join(s.home, ".reposwarm/temporal")}, "uninstall", "--force")
	if log := s.dockerLog(); !strings.Contains(out, "all data stays") || strings.Contains(log, "volume rm") || strings.Contains(log, "rm -f") {
		t.Errorf("docker: %s\noutput: %s", log, out)
	}

	// One edited line does not make our file foreign.
	s = newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	s.write(".reposwarm", "temporal/docker-compose.yml", `name: reposwarm
services:
  postgres:
    container_name: reposwarm-postgres
    volumes:
      - ./data:/var/lib/postgresql/data
  temporal:
    container_name: reposwarm-temporal
  dynamodb-local:
    container_name: reposwarm-dynamodb
`)
	out = s.run("", nil, "uninstall", "--force")
	if !strings.Contains(s.dockerLog(), "down -v") {
		t.Errorf("docker: %s\n%s", s.dockerLog(), out)
	}

	for _, line := range []string{"COMPOSE_PROJECT_NAME=${USER}-swarm", "export COMPOSE_PROJECT_NAME=${X}"} {
		s = newSandbox(t)
		s.config("")
		s.install(".reposwarm")
		s.write(".reposwarm", "temporal/.env", line+"\n")
		s.run("", nil, "uninstall", "--force")
		if s.dockerLog() != "" {
			t.Errorf("%s: docker: %s", line, s.dockerLog())
		}
	}

	// The project cannot be read: no other project is touched.
	s = newSandbox(t)
	s.config("")
	s.install(".reposwarm")
	s.write(".reposwarm", "temporal/docker-compose.yml", strings.Replace(ourCompose, "name: reposwarm", "name: ${P:-reposwarm}", 1))
	out = s.run("", nil, "uninstall", "--force")
	s.wantThere(out, ".reposwarm/temporal/docker-compose.yml")
	if log := s.dockerLog(); log != "" {
		t.Errorf("docker: %s", log)
	}
}

// program starts a shell script that runs in dir and looks like python, or like
// node in an api folder.
func (s *sandbox) program(dir, script string) *exec.Cmd {
	s.t.Helper()
	name := "python"
	if filepath.Base(dir) == "api" {
		name = "node"
	}
	path := s.write("tools", name, "#!/bin/sh\n"+script)
	if err := os.Chmod(path, 0o755); err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command(path, "-m", "src.worker")
	cmd.Dir = filepath.Join(s.home, dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	s.t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // the group of our own child only
		<-ended
	})
	time.Sleep(200 * time.Millisecond) // the script sets its trap
	return cmd
}

func alive(cmd *exec.Cmd) bool { return cmd.Process.Signal(syscall.Signal(0)) == nil }

const (
	runs = "while :; do sleep 0.1; done"
	// Each child gets a process group of its own. dash cannot do that without a
	// terminal, bash can.
	ownGroups = "[ -n \"$BASH_VERSION\" ] || exec bash \"$0\" \"$@\"\nset -m\n"
	// The new child begins one second after the signal.
	restarts = `trap 'sleep 1; sh -c "trap \"\" TERM; while :; do sleep 0.1; done" & echo $! > "../../child.pid"' TERM; ` + runs
)

// lives tells whether a process runs; one that ended but was not collected
// by its parent does not count.
func lives(pid string) bool {
	state, _ := exec.Command("ps", "-o", "stat=", "-p", strings.TrimSpace(pid)).Output()
	st := strings.TrimSpace(string(state))
	return st != "" && !strings.HasPrefix(st, "Z")
}

func TestUninstallStopsOnlyItsOwnProcesses(t *testing.T) {
	tests := []struct {
		name, dir, script string
		pidFileAge        time.Duration
		inPidFile, stops  bool
	}{
		{"the user's own folder", "own/worker", runs, 0, true, false},
		// The api, for a worker gets 2 minutes; TestStopKillsAServiceThatHangs has one.
		{"ours, starts a new child when stopped", ".reposwarm/api", restarts, 0, true, true},
		{"ours", ".reposwarm/worker", runs, 0, true, true},
		{"in another folder", "", runs, 0, true, false},
		{"younger than the pid file", ".reposwarm/worker", runs, time.Hour, true, false},
		{"not in a pid file", ".reposwarm/worker", runs, 0, false, false},
		{"another worker", "", runs, 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSandbox(t)
			install, service, repo := ".reposwarm", "worker", "reposwarm"
			if tt.dir == ".reposwarm/api" {
				service, repo = "api", "reposwarm-api"
			}
			if tt.dir == "own/worker" {
				install = "own"
				s.write("own/worker", "main.txt", "")
				s.write("own/worker", "worker.log", "")
			} else {
				s.clone(install, service, "https://github.com/reposwarm/"+repo+".git")
			}
			s.config(filepath.Join(s.home, install))
			s.install(install)
			cmd := s.program(tt.dir, tt.script)
			if tt.inPidFile {
				path := s.write(filepath.Join(install, service), service+".pid", fmt.Sprint(cmd.Process.Pid))
				when := time.Now().Add(-tt.pidFileAge)
				if err := os.Chtimes(path, when, when); err != nil {
					t.Fatal(err)
				}
			}

			out := s.run("", nil, "uninstall", "--force")

			time.Sleep(100 * time.Millisecond)
			data, err := os.ReadFile(filepath.Join(s.home, "child.pid"))
			if err == nil && lives(string(data)) {
				t.Errorf("the child still runs; output:\n%s", out)
			}
			if started := err == nil; started != (tt.script == restarts) {
				t.Errorf("started a child = %v", started)
			}
			if tt.dir == ".reposwarm/worker" && !tt.stops {
				s.wantThere(out, ".reposwarm/worker/main.txt") // a program runs there
			}
			if alive(cmd) == tt.stops {
				t.Errorf("alive = %v, want %v; output:\n%s", alive(cmd), !tt.stops, out)
			}
			named := strings.Contains(out, fmt.Sprintf("kill %d", cmd.Process.Pid))
			if want := !tt.stops && (tt.inPidFile || tt.dir != ""); named != want {
				t.Errorf("names the process it leaves = %v, want %v; output:\n%s", named, want, out)
			}
		})
	}
}

// The API starts the worker in a process group of its own. It is another
// service, with its own .pid file.
func TestUninstallLeavesAProgramThatHasItsOwnGroup(t *testing.T) {
	s := newSandbox(t)
	s.config("")
	s.clone(".reposwarm", "worker", "git@github-work:me/reposwarm.git") // a fork through an ssh alias
	cmd := s.program(".reposwarm/worker", ownGroups+"sh -c '"+runs+"' & echo $! > ../../child.pid; wait")
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	data, err := os.ReadFile(filepath.Join(s.home, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

	out := s.run("", nil, "uninstall", "--force")

	if alive(cmd) {
		t.Errorf("the worker still runs:\n%s", out)
	}
	if !lives(fmt.Sprint(child)) {
		t.Errorf("the program with its own group was stopped:\n%s", out)
	}
	s.wantThere(out, ".reposwarm/worker/main.txt")
}

// The error page of next dev opens the user's editor.
func TestUninstallLeavesTheEditorThatNextOpened(t *testing.T) {
	s := newSandbox(t)
	s.config("")
	s.clone(".reposwarm", "api", "https://github.com/RepoSwarm/RepoSwarm-API.git")
	editor := s.write("tools", "vim", "#!/bin/sh\n"+runs)
	if err := os.Chmod(editor, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := s.program(".reposwarm/api", editor+" main.txt & echo $! > ../../child.pid; wait")
	s.write(".reposwarm/api", "api.pid", fmt.Sprint(cmd.Process.Pid))
	data, _ := os.ReadFile(filepath.Join(s.home, "child.pid"))

	out := s.run("", nil, "uninstall", "--force")

	if alive(cmd) || !lives(string(data)) {
		t.Errorf("api alive = %v, editor lives = %v; output:\n%s", alive(cmd), lives(string(data)), out)
	}
}
