package commands

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// sourceInstall is an install of the first releases: the services are
// processes on the host.
func sourceInstall(t *testing.T) *sandbox {
	s := newSandbox(t)
	s.config("")
	for service, repo := range map[string]string{"api": "reposwarm-api", "worker": "reposwarm", "ui": "reposwarm-ui"} {
		s.clone(".reposwarm", service, "https://github.com/reposwarm/"+repo+".git")
	}
	return s
}

func TestStopEndsOnlyItsOwnProcess(t *testing.T) {
	tests := []struct {
		name, dir, script string
		pidFileAge        time.Duration
		inPidFile, stops  bool
	}{
		{"ours", ".reposwarm/worker", runs, 0, true, true},
		{"ours, hangs", ".reposwarm/worker", hangs, 0, true, true},
		{"old number, another folder", "", runs, 0, true, false},
		{"old number, same folder", ".reposwarm/worker", runs, time.Hour, true, false},
		{"no pid file", ".reposwarm/worker", runs, 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := sourceInstall(t)
			cmd := s.program(tt.dir, tt.script)
			if tt.inPidFile {
				path := s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
				when := time.Now().Add(-tt.pidFileAge)
				if err := os.Chtimes(path, when, when); err != nil {
					t.Fatal(err)
				}
			}

			out := s.run("", nil, "stop", "worker", "--local")

			time.Sleep(100 * time.Millisecond)
			if alive(cmd) == tt.stops {
				t.Errorf("alive = %v, want %v; output:\n%s", alive(cmd), !tt.stops, out)
			}
			if tt.stops {
				s.wantGone(out, ".reposwarm/worker/worker.pid")
			} else if !strings.Contains(out, fmt.Sprintf("kill %d", cmd.Process.Pid)) {
				t.Errorf("the process and the command to stop it are not named:\n%s", out)
			}
		})
	}
}

// npm starts node: stopping only npm leaves node on the port.
func TestStopEndsWhatTheServiceStarted(t *testing.T) {
	s := sourceInstall(t)
	cmd := s.program(".reposwarm/worker", "sh -c '"+runs+"' & echo $! > child.pid; wait")
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	data, err := os.ReadFile(filepath.Join(s.home, ".reposwarm/worker/child.pid"))
	if err != nil {
		t.Fatal(err)
	}

	out := s.run("", nil, "stop", "worker", "--local")

	if lives(string(data)) {
		t.Errorf("the child still runs; output:\n%s", out)
	}
}

func TestStartStopsAtATakenPort(t *testing.T) {
	for _, service := range []string{"api", "ui", "temporal"} {
		t.Run(service, func(t *testing.T) {
			s := sourceInstall(t)
			s.install(".reposwarm")
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiPort":%q,"uiPort":%q,"temporalPort":%q}`, port, port, port))

			out := s.run("", nil, "start", service, "--local")

			if !strings.Contains(out, "port "+port) || !strings.Contains(out, "exit status 1") {
				t.Errorf("no error that names the port:\n%s", out)
			}
			if strings.Contains(s.dockerLog(), "up") {
				t.Errorf("docker: %s", s.dockerLog())
			}
		})
	}
}

// After a restart of the machine another program can have the old number.
func TestStartIsNotFooledByAnOldPidFile(t *testing.T) {
	s := sourceInstall(t)
	cmd := s.program("", runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	out := s.run("", nil, "start", "worker", "--local")
	if strings.Contains(out, "already running") || !alive(cmd) {
		t.Errorf("alive = %v; output:\n%s", alive(cmd), out)
	}
}

func TestStopTemporalStopsOnlyItsOwnProject(t *testing.T) {
	s := sourceInstall(t)
	s.install(".reposwarm")
	env := []string{"COMPOSE_PROJECT_NAME=mine", "COMPOSE_FILE=/mine.yml"}
	s.run("", env, "stop", "temporal", "--local")
	if !strings.Contains(s.dockerLog(), "compose -p reposwarm -f docker-compose.yml stop postgres temporal api") {
		t.Errorf("docker: %s", s.dockerLog())
	}

	s = sourceInstall(t)
	s.write(".reposwarm", "temporal/docker-compose.yml", "services:\n  db:\n    image: postgres\n")
	s.run("", nil, "stop", "temporal", "--local")
	if s.dockerLog() != "" {
		t.Errorf("docker: %s", s.dockerLog())
	}
}

// A project of the user can have folders called api, worker and temporal.
func TestStartAndStopLeaveAProjectOfTheUserAlone(t *testing.T) {
	for _, installDir := range []string{"", "home"} { // found in the current folder, or configured
		for _, args := range [][]string{
			{"stop", "worker"}, {"start", "worker"}, {"restart", "worker"},
			{"stop", "temporal"}, {"start", "temporal"}, {"restart", "temporal"},
		} {
			t.Run(installDir+strings.Join(args, " "), func(t *testing.T) {
				s := newSandbox(t)
				if installDir != "" {
					installDir = s.home
				}
				s.config(installDir)
				s.write("worker", "worker.log", "mine")
				s.write("temporal", "docker-compose.yml", "services:\n  temporal:\n    image: mine\n")
				cmd := s.program("worker", runs)
				s.write("worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))

				out := s.run("", nil, append(args, "--local")...)

				if !alive(cmd) {
					t.Errorf("the user's program was killed:\n%s", out)
				}
				s.wantThere(out, "worker/worker.pid")
				if data, _ := os.ReadFile(filepath.Join(s.home, "worker/worker.log")); string(data) != "mine" {
					t.Errorf("worker.log = %q", data)
				}
				if log := s.dockerLog(); strings.Contains(log, " up") || strings.Contains(log, " stop") {
					t.Errorf("docker: %s", log)
				}
				if data, _ := os.ReadFile(filepath.Join(s.home, ".reposwarm/config.json")); installDir == "" && strings.Contains(string(data), "installDir") {
					t.Errorf("the folder was saved as the install folder: %s", data)
				}
			})
		}
	}
}

func TestStartDoesNotStartASecondWorker(t *testing.T) {
	s := sourceInstall(t)
	cmd := s.program(".reposwarm/worker", runs)
	out := s.run("", nil, "start", "worker", "--local")
	if !strings.Contains(out, fmt.Sprintf("kill %d", cmd.Process.Pid)) {
		t.Errorf("the running worker is not named:\n%s", out)
	}
}

// The API starts the worker; stopping the API must not end an investigation.
func TestStopAPILeavesTheWorkerItStarted(t *testing.T) {
	s := sourceInstall(t)
	cmd := s.program(".reposwarm/api", ownGroups+"sh -c '"+runs+"' & echo $! > ../../child.pid; wait")
	s.write(".reposwarm/api", "api.pid", fmt.Sprint(cmd.Process.Pid))
	data, _ := os.ReadFile(filepath.Join(s.home, "child.pid"))
	child, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	out := s.run("", nil, "stop", "api", "--local")
	if alive(cmd) || !lives(fmt.Sprint(child)) {
		t.Errorf("api alive = %v, worker lives = %v; output:\n%s", alive(cmd), lives(fmt.Sprint(child)), out)
	}
}

// A fork, a mirror, an ssh alias, a link: still RepoSwarm's worker.
func TestStopEndsAWorkerFromAFork(t *testing.T) {
	s := newSandbox(t)
	s.config("")
	s.clone("dev", "worker", "git@github-work:me/reposwarm.git")
	s.write(".reposwarm/temporal", "x", "")
	if err := os.Symlink(filepath.Join(s.home, "dev/worker"), filepath.Join(s.home, ".reposwarm/worker")); err != nil {
		t.Fatal(err)
	}
	cmd := s.program("dev/worker", runs)
	s.write("dev/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	out := s.run("", nil, "stop", "worker", "--local")
	if alive(cmd) {
		t.Errorf("the worker still runs:\n%s", out)
	}
}

// The clock was changed: which process it is cannot be told, but a second
// worker must not start.
func TestRestartDoesNotAddAWorker(t *testing.T) {
	s := sourceInstall(t)
	cmd := s.program(".reposwarm/worker", runs)
	path := s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	when := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	out := s.run("", nil, "restart", "worker", "--local")
	if !strings.Contains(out, fmt.Sprintf("already running (PID %d)", cmd.Process.Pid)) {
		t.Errorf("no word about the running worker:\n%s", out)
	}
}

// The worker ends only when the work it has is done or reported: about 100
// seconds. The command it runs for that work must live on too.
func TestStopLetsTheWorkerFinishItsWork(t *testing.T) {
	for _, args := range [][]string{{"stop", "worker", "--local"}, {"restart", "worker", "--local"}, {"uninstall", "--force"}} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()
			s := sourceInstall(t)
			cmd := s.program(".reposwarm/worker", "sh -c 'sleep 12; echo done > ../../finished' & work=$!\ntrap 'wait $work; exit' TERM; "+runs)
			s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))

			out := s.run("", nil, args...)

			if alive(cmd) {
				t.Errorf("the worker still runs:\n%s", out)
			}
			s.wantThere(out, "finished")
			if !strings.Contains(out, "finish the work it has") {
				t.Errorf("the output does not say why it waits:\n%s", out)
			}
		})
	}
}

// TestHelperServes is no test: it is the program "node" of the tests below. It
// answers on $PORT with the name of its folder.
func TestHelperServes(t *testing.T) {
	if os.Getenv("HELPER_SERVES") == "" {
		t.Skip("started by other tests")
	}
	dir, _ := os.Getwd()
	err := http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, filepath.Base(dir))
	}))
	t.Fatal(err)
}

// npm puts an npm in the sandbox that serves on $PORT, or on 3000 without one,
// as next dev does.
func (s *sandbox) npm() {
	s.t.Helper()
	self, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(s.path, "node")); err != nil {
		s.t.Fatal(err)
	}
	npm := "#!/bin/sh\nHELPER_SERVES=1 PORT=${PORT:-3000} exec node '-test.run=^TestHelperServes$'\n"
	if err := os.WriteFile(filepath.Join(s.path, "npm"), []byte(npm), 0o755); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() {
		for _, service := range []string{"api", "ui"} {
			data, _ := os.ReadFile(filepath.Join(s.home, ".reposwarm", service, service+".pid"))
			if pid, _ := strconv.Atoi(string(data)); pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

// oldUI starts the UI as earlier releases did: on the port of the API.
func (s *sandbox) oldUI(port string) *exec.Cmd {
	s.t.Helper()
	cmd := exec.Command(filepath.Join(s.path, "npm"), "run", "dev")
	cmd.Dir = filepath.Join(s.home, ".reposwarm/ui")
	cmd.Env = []string{"PATH=" + s.path, "PORT=" + port}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	s.write(".reposwarm/ui", "ui.pid", fmt.Sprint(cmd.Process.Pid))
	s.wantServes(port, "ui")
	return cmd
}

// wantServes waits until the service answers on the port.
func (s *sandbox) wantServes(port, service string) {
	s.t.Helper()
	got := ""
	for end := time.Now().Add(5 * time.Second); got != service && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if resp, err := http.Get("http://127.0.0.1:" + port); err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			got = string(body)
		}
	}
	if got != service {
		s.t.Errorf("port %s is served by %q, want %q", port, got, service)
	}
}

// ports saves a config with free ports for the API and the UI.
func (s *sandbox) ports() (api, ui string) {
	s.t.Helper()
	var ports []string
	for range 2 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			s.t.Fatal(err)
		}
		defer l.Close()
		ports = append(ports, strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
	}
	s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiPort":%q,"uiPort":%q}`, ports[0], ports[1]))
	return ports[0], ports[1]
}

func TestStartUIUsesItsOwnPort(t *testing.T) {
	s := sourceInstall(t)
	s.npm()
	api, ui := s.ports()
	out := s.run("", []string{"PORT=" + api}, "start", "ui", "--local")
	s.wantServes(ui, "ui")
	if t.Failed() {
		t.Log(out)
	}
}

func TestStartAPINamesOurUIOnItsPort(t *testing.T) {
	s := sourceInstall(t)
	s.npm()
	api, _ := s.ports()
	cmd := s.oldUI(api)
	out := s.run("", nil, "start", "api", "--local")
	if !strings.Contains(out, fmt.Sprintf("RepoSwarm's own ui (PID %d)", cmd.Process.Pid)) || !strings.Contains(out, "reposwarm stop ui") {
		t.Errorf("the ui and the command that helps are not named:\n%s", out)
	}
	if !alive(cmd) {
		t.Errorf("the ui was stopped:\n%s", out)
	}
}

func TestRestartOfAllPutsEachServiceOnItsPort(t *testing.T) {
	// The old installs from source have a compose file without the api and the ui.
	oldCompose := strings.Replace(ourCompose, "  api:\n    image: ghcr.io/reposwarm/api:latest\n", "", 1)
	for name, compose := range map[string]string{"with Temporal": oldCompose, "without Temporal": ""} {
		t.Run(name, func(t *testing.T) {
			s := sourceInstall(t)
			s.npm()
			if compose != "" {
				s.write(".reposwarm", "temporal/docker-compose.yml", compose)
			}
			api, ui := s.ports()
			s.oldUI(api)
			out := s.run("", nil, "restart", "--local", "--wait=false")
			s.wantServes(api, "api")
			s.wantServes(ui, "ui")
			if strings.Contains(s.dockerLog(), "--force-recreate api") {
				t.Errorf("docker: %s", s.dockerLog())
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}
