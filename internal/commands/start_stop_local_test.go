package commands

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// A Next.js app of the user has a name that lsof on Linux cannot read, and
// here is no lsof at all.
func TestStartNamesTheProgramOnThePort(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("elsewhere lsof names it")
	}
	s := sourceInstall(t)
	s.npm()
	api, _ := s.ports()
	cmd := s.oldUI(api)
	s.write(".reposwarm/ui", "ui.pid", "") // not known as ours
	out := s.run("", nil, "start", "api", "--local")
	if !strings.Contains(out, fmt.Sprintf("(PID %d)", cmd.Process.Pid)) || !alive(cmd) {
		t.Errorf("alive = %v; the program is not named:\n%s", alive(cmd), out)
	}
}

func TestStartSaysThatTwoServicesHaveOnePort(t *testing.T) {
	s := sourceInstall(t)
	s.npm()
	api, _ := s.ports()
	s.oldUI(api)
	s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiPort":%q,"uiPort":%q}`, api, api))
	out := s.run("", nil, "start", "api", "--local")
	if !strings.Contains(out, "is set for both") {
		t.Errorf("the settings are not named:\n%s", out)
	}
}

// A restart that cannot succeed must not stop what runs.
func TestRestartAtATakenPortStopsNothing(t *testing.T) {
	s := sourceInstall(t)
	cmd := s.program(".reposwarm/api", runs)
	s.write(".reposwarm/api", "api.pid", fmt.Sprint(cmd.Process.Pid))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiPort":"%d"}`, l.Addr().(*net.TCPAddr).Port))
	out := s.run("", nil, "restart", "api", "--local")
	if !alive(cmd) || !strings.Contains(out, "exit status 1") {
		t.Errorf("alive = %v; output:\n%s", alive(cmd), out)
	}
}

func TestRestartOfANumberedWorkerDoesNotCrash(t *testing.T) {
	s := sourceInstall(t)
	if out := s.run("", nil, "restart", "worker-1", "--local"); strings.Contains(out, "panic") {
		t.Error(out)
	}
}

// Both wait for the same worker to end; only one may start the next.
func TestTwoRestartsStartOneWorker(t *testing.T) {
	s := sourceInstall(t)
	s.write(".reposwarm/worker", "src/worker.py", "")
	python := s.write(".reposwarm/worker", ".venv/bin/python", "#!/bin/sh\necho $$ >> ../../started\n"+runs)
	if err := os.Chmod(python, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := s.program(".reposwarm/worker", "trap 'sleep 3; exit' TERM; "+runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	outs := make(chan string, 2)
	for range 2 {
		go func() { outs <- s.run("", nil, "restart", "worker", "--local") }()
	}
	out := <-outs + <-outs
	data, _ := os.ReadFile(filepath.Join(s.home, "started"))
	pids := strings.Fields(string(data))
	for _, pid := range pids {
		n, _ := strconv.Atoi(pid)
		t.Cleanup(func() { _ = syscall.Kill(n, syscall.SIGKILL) })
	}
	if len(pids) != 1 || !strings.Contains(out, "another reposwarm command") {
		t.Errorf("workers started: %d, want 1; output:\n%s", len(pids), out)
	}
}

// The API would end the worker after 2 seconds.
func TestStopDoesNotAskTheAPIToStopOurWorker(t *testing.T) {
	for _, command := range []string{"stop", "restart"} {
		t.Run(command, func(t *testing.T) {
			s := sourceInstall(t)
			asked := make(chan string, 9)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/services/") {
					asked <- r.URL.Path
				}
				fmt.Fprint(w, `{"data":{"status":"stopped"}}`)
			}))
			defer api.Close()
			s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiUrl":%q,"apiToken":"x"}`, api.URL+"/v1"))
			cmd := s.program(".reposwarm/worker", runs)
			s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
			out := s.run("", nil, command, "worker")
			if len(asked) > 0 || alive(cmd) {
				t.Errorf("the API was asked: %d, alive = %v; output:\n%s", len(asked), alive(cmd), out)
			}
		})
	}
}

// One edited line in the compose file of an old install does not make it foreign.
func TestStopTemporalWithAnEditedComposeFile(t *testing.T) {
	s := sourceInstall(t)
	s.write(".reposwarm", "temporal/docker-compose.yml", "services:\n  postgres:\n    volumes:\n      - ./pgdata:/var/lib/postgresql/data\n  temporal:\n    image: temporalio/auto-setup:latest\n")
	out := s.run("", nil, "stop", "temporal", "--local")
	if !strings.Contains(s.dockerLog(), "stop postgres temporal") {
		t.Errorf("docker: %s\noutput: %s", s.dockerLog(), out)
	}
	s.run("", nil, "restart", "temporal", "--local", "--wait=false")
	if !strings.Contains(s.dockerLog(), "--force-recreate temporal") {
		t.Errorf("docker: %s", s.dockerLog())
	}
}

func TestRestartOfAllStartsTemporalFirst(t *testing.T) {
	s := sourceInstall(t)
	if err := os.RemoveAll(filepath.Join(s.home, ".reposwarm/ui")); err != nil {
		t.Fatal(err)
	}
	s.write(".reposwarm", "temporal/docker-compose.yml", strings.Replace(ourCompose, "  api:\n    image: ghcr.io/reposwarm/api:latest\n", "", 1))
	s.npm()
	s.ports()
	out := s.run("", nil, "restart", "--local", "--wait=false")
	if temporal, worker := strings.Index(out, "temporal restarted"), strings.Index(out, "worker:"); temporal < 0 || worker < temporal {
		t.Errorf("the worker came before Temporal:\n%s", out)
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

// inTerminal starts the CLI in a process group of its own, as a shell does for
// each command, and waits until the output has the text.
func (s *sandbox) inTerminal(until string, args ...string) (cmd *exec.Cmd, output func() string) {
	s.t.Helper()
	path := filepath.Join(s.home, "..", "output.txt")
	file, err := os.Create(path)
	if err != nil {
		s.t.Fatal(err)
	}
	defer file.Close()
	cmd = exec.Command(s.bin, args...)
	cmd.Dir = s.home
	cmd.Env = []string{"HOME=" + s.home, "PATH=" + s.path, "NO_COLOR=1"}
	cmd.Stdout, cmd.Stderr = file, file
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	output = func() string { data, _ := os.ReadFile(path); return string(data) }
	for end := time.Now().Add(20 * time.Second); !strings.Contains(output(), until); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			_ = cmd.Process.Kill()
			s.t.Fatalf("no %q in the output:\n%s", until, output())
		}
	}
	return cmd, output
}

// ctrlC does what a terminal does: each process in the group gets the signal.
func ctrlC(cmd *exec.Cmd) error {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	return cmd.Wait()
}

func TestCtrlCDuringARestartEndsOnlyTheCLI(t *testing.T) {
	s := sourceInstall(t)
	s.npm()
	api, ui := s.ports()
	worker := s.program(".reposwarm/worker", "trap : TERM; "+runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(worker.Process.Pid))
	cmd, output := s.inTerminal("finish the work it has", "restart", "--local", "--wait=false")

	err := ctrlC(cmd)

	if err == nil || err.Error() != "signal: interrupt" { // a shell script stops only then
		t.Errorf("the CLI ended with %v", err)
	}
	s.wantServes(api, "api")
	s.wantServes(ui, "ui")
	for _, want := range []string{"api: runs (PID", "ui: runs (PID", fmt.Sprintf("worker: runs (PID %d), but was told to end", worker.Process.Pid)} {
		if !strings.Contains(output(), want) {
			t.Errorf("no %q in the output:\n%s", want, output())
		}
	}
	// What the new services started ends with them.
	s.run("", nil, "stop", "api", "--local")
	if resp, err := http.Get("http://127.0.0.1:" + api); err == nil {
		resp.Body.Close()
		t.Error("the api still serves after a stop")
	}
}

func TestCtrlCDuringAStartSaysWhatRuns(t *testing.T) {
	s := sourceInstall(t)
	s.ports()
	npm := filepath.Join(s.path, "npm")
	if err := os.WriteFile(npm, []byte("#!/bin/sh\necho started >&2\n"+runs), 0o755); err != nil { // never answers
		t.Fatal(err)
	}
	cmd, output := s.inTerminal("Starting api", "start", "api")
	pid := ""
	for end := time.Now().Add(5 * time.Second); pid == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(filepath.Join(s.home, ".reposwarm/api/api.pid"))
		pid = string(data)
	}
	_ = ctrlC(cmd)
	if n, _ := strconv.Atoi(pid); n > 1 {
		t.Cleanup(func() { _ = syscall.Kill(n, syscall.SIGKILL) })
	}
	if want := "api: runs (PID " + pid + ")"; !lives(pid) || !strings.Contains(output(), want) {
		t.Errorf("api lives = %v; no %q in the output:\n%s", lives(pid), want, output())
	}
}

// The API gives the worker the settings in worker/.env, over those of the shell.
func TestStartGivesTheWorkerItsEnvFile(t *testing.T) {
	s := sourceInstall(t)
	s.write(".reposwarm/worker", "src/worker.py", "")
	python := s.write(".reposwarm/worker", ".venv/bin/python", "#!/bin/sh\nexport -p > ../../env.tmp\nmv ../../env.tmp ../../env\n")
	if err := os.Chmod(python, 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(".reposwarm/worker", ".env", "# mine\nGITHUB_TOKEN = no\n GITHUB_TOKEN= a=b \r\nAWS_REGION=eu-west-1\nANTHROPIC_MODEL=\"m\"\nLOG_LEVEL=DEBUG\nexport MAX_TOKENS=1\nPATH=/secret-path\nBITBUCKET_USERNAME=a\x01b\n")
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mv, filepath.Join(s.path, "mv")); err != nil {
		t.Fatal(err)
	}

	out := s.run("", []string{"GITHUB_TOKEN=shell", "GITLAB_TOKEN=shell"}, "restart", "worker", "--local")

	env := ""
	for end := time.Now().Add(5 * time.Second); env == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(filepath.Join(s.home, "env"))
		env = string(data)
	}
	env = strings.NewReplacer("'", "", "\\", "").Replace(env)
	for _, want := range []string{"GITHUB_TOKEN=a=b\n", "GITLAB_TOKEN=shell\n", "AWS_REGION=eu-west-1\n", "LOG_LEVEL=DEBUG\n", "TEMPORAL_NAMESPACE=default\n"} {
		if !strings.Contains(strings.ReplaceAll(env, "\"", ""), want) {
			t.Errorf("the worker did not get %q:\n%s", want, env)
		}
	}
	for _, bad := range []string{"secret-path", "MAX_TOKENS", "BITBUCKET_USERNAME"} {
		if strings.Contains(env, bad) {
			t.Errorf("the worker got %s:\n%s", bad, env)
		}
	}
	for _, name := range []string{"PATH", "BITBUCKET_USERNAME"} {
		if !strings.Contains(out, name) {
			t.Errorf("%s is not named:\n%s", name, out)
		}
	}
	if strings.Contains(out, "a=b") || strings.Contains(out, "secret-path") || strings.Contains(out, "eu-west-1") {
		t.Errorf("a value is shown:\n%s", out)
	}
}

// "Nothing was stopped" must be true for a restart of all, too.
func TestRestartOfAllAtATakenPortStopsNothing(t *testing.T) {
	for _, taken := range []string{"api", "ui", "the same port for both"} {
		t.Run(taken, func(t *testing.T) {
			s := sourceInstall(t)
			s.npm()
			api, ui := s.ports()
			s.run("", nil, "start", "api", "--local")
			s.run("", nil, "start", "ui", "--local")
			s.wantServes(api, "api")
			s.wantServes(ui, "ui")
			worker := s.program(".reposwarm/worker", runs)
			s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(worker.Process.Pid))
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			other := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			newAPI, newUI := api, ui
			switch taken {
			case "api":
				newAPI = other
			case "ui":
				newUI = other
			default:
				newUI = api
			}
			s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiPort":%q,"uiPort":%q}`, newAPI, newUI))

			out := s.run("", nil, "restart", "--local", "--wait=false")

			s.wantServes(api, "api")
			s.wantServes(ui, "ui")
			if !alive(worker) || !strings.Contains(out, "Nothing was stopped") || !strings.Contains(out, "exit status 1") {
				t.Errorf("worker alive = %v; output:\n%s", alive(worker), out)
			}
		})
	}
}

// A restart that cannot read the worker's settings must leave the worker alone.
func TestRestartWithAnUnreadableEnvFileKeepsTheWorker(t *testing.T) {
	s := sourceInstall(t)
	env := filepath.Join(s.home, ".reposwarm/worker/.env")
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(env, 0o755); err != nil { // root can read every file, but not a folder
		t.Fatal(err)
	}
	worker := s.program(".reposwarm/worker", runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(worker.Process.Pid))
	out := s.run("", nil, "restart", "worker", "--local")
	if !alive(worker) || !strings.Contains(out, "exit status 1") {
		t.Errorf("alive = %v; output:\n%s", alive(worker), out)
	}
}

// The key of one provider must not meet the URL of another: worker/.env can
// hold what was right before a provider switch.
func TestWorkerKeyAndURLAreOfOneProvider(t *testing.T) {
	tests := []struct{ name, provider, file, want string }{
		{"to a proxy", `{"provider":"litellm","proxyUrl":"http://new","proxyKey":"proxy-key"}`, "ANTHROPIC_API_KEY=old-key\n", "http://new proxy-key"},
		{"from a proxy", `{"provider":"anthropic","apiKey":"own-key"}`, "ANTHROPIC_BASE_URL=http://old\n", " own-key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := sourceInstall(t)
			s.write(".reposwarm", "config.json", `{"providerConfig":`+tt.provider+`}`)
			s.write(".reposwarm/worker", "src/worker.py", "")
			s.write(".reposwarm/worker", ".env", tt.file)
			python := s.write(".reposwarm/worker", ".venv/bin/python", "#!/bin/sh\necho \"$ANTHROPIC_BASE_URL $ANTHROPIC_API_KEY.\" > ../../got\n")
			if err := os.Chmod(python, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{"start", "restart"} {
				out := s.run("", nil, command, "worker", "--local")
				got := ""
				for end := time.Now().Add(5 * time.Second); !strings.HasSuffix(got, ".\n") && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					data, _ := os.ReadFile(filepath.Join(s.home, "got"))
					got = string(data)
				}
				if got != tt.want+".\n" {
					t.Errorf("%s: the worker got %q, want %q; output:\n%s", command, got, tt.want, out)
				}
				if strings.Contains(out, "http://") || strings.Contains(out, "-key") {
					t.Errorf("%s: a value is shown:\n%s", command, out)
				}
				_ = os.Remove(filepath.Join(s.home, "got"))
			}
		})
	}
}

// The file has a key, but next to the URL of a proxy: it is not Anthropic's.
func TestRestartThatFindsNoKeyKeepsTheWorker(t *testing.T) {
	s := sourceInstall(t)
	s.write(".reposwarm", "config.json", `{"providerConfig":{"provider":"anthropic"}}`)
	s.write(".reposwarm/worker", ".env", "ANTHROPIC_BASE_URL=http://old\nANTHROPIC_API_KEY=proxy-key\n")
	worker := s.program(".reposwarm/worker", runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(worker.Process.Pid))
	out := s.run("", nil, "restart", "worker", "--local")
	if !alive(worker) || !strings.Contains(out, "exit status 1") {
		t.Errorf("alive = %v; output:\n%s", alive(worker), out)
	}
	for _, want := range []string{"The worker was not stopped", "ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL", "--api-key"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "http://old") || strings.Contains(out, "proxy-key") {
		t.Errorf("a value is shown:\n%s", out)
	}
}

func TestCtrlCWhileTemporalStops(t *testing.T) {
	for name, ps := range map[string]string{"docker answers": "echo running", "docker hangs": "exec sleep 60"} {
		t.Run(name, func(t *testing.T) {
			s := sourceInstall(t)
			s.install(".reposwarm")
			sleep, err := exec.LookPath("sleep")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(sleep, filepath.Join(s.path, "sleep")); err != nil {
				t.Fatal(err)
			}
			docker := "#!/bin/sh\ncase \"$*\" in *' stop '*) echo stopping >&2; echo x > \"$HOME/stopping\"; exec sleep 60;; *'ps --format'*) " + ps + ";; esac\n"
			if err := os.WriteFile(filepath.Join(s.path, "docker"), []byte(docker), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd, output := s.inTerminal("", "stop", "temporal", "--local")
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(s.home, "stopping")); err == nil {
					break
				}
			}
			begin := time.Now()
			_ = ctrlC(cmd)
			want := map[string]string{"docker answers": "temporal: runs, but was told to end", "docker hangs": "temporal: not known"}[name]
			if !strings.Contains(output(), want) || time.Since(begin) > 10*time.Second {
				t.Errorf("after %v no %q in the output:\n%s", time.Since(begin), want, output())
			}
		})
	}
}
