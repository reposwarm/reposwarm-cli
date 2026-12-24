package commands

import (
	"fmt"
	"net"
	"os"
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
