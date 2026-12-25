package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dockerInstall is what `new --local` leaves: every service in a container. The
// docker of the sandbox knows which of them runs.
func dockerInstall(t *testing.T, running ...string) *sandbox {
	t.Helper()
	s := newSandbox(t)
	api, ui := s.ports()
	s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiUrl":"http://127.0.0.1:%s/v1","apiToken":"x","apiPort":%q,"uiPort":%q}`, api, api, ui))
	s.install(".reposwarm")
	s.write(".reposwarm", "temporal/docker-compose.yml", strings.Replace(ourCompose, "volumes:\n  temporal-data:",
		"  worker:\n    image: ghcr.io/reposwarm/worker:latest\n  ui:\n    image: ghcr.io/reposwarm/ui:latest\nvolumes:\n  temporal-data:", 1))
	s.write("../state", "keep", "")
	for _, service := range running {
		s.write("../state", service, "running\n")
	}
	docker := `#!/bin/sh
echo "$*" >> "$HOME/../docker.log"
for service; do :; done
case "$*" in
*"$FAIL"*) [ -z "$FAIL" ] || { echo "docker says no" >&2; exit 1; } ;;
esac
case "$COMPOSE_PROJECT_NAME $*" in
" "* | *" compose -p reposwarm -f docker-compose.yml "*) ;;
*" compose "*) exit 0 ;; # the project in the shell has no containers
esac
state="$HOME/../state/$service"
case "$*" in
ps*) echo "$OTHER_FOLDER" ;;
compose*" ps --format json"*)
	health=healthy
	[ -z "$CRASHES" ] || health=
	[ -f "$state" ] && read -r now < "$state" && echo "{\"Service\":\"$service\",\"State\":\"$now\",\"Health\":\"$health\"}"
	[ -z "$CRASHES" ] || echo exited > "$state" ;;
compose*" ps "*) [ -f "$state" ] && read -r now < "$state" && [ "$now" != exited ] && echo "$now" ;;
compose*" up "*) echo running > "$state" ;;
compose*" stop "*) for service; do [ -f "$HOME/../state/$service" ] && echo exited > "$HOME/../state/$service"; done ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(s.path, "docker"), []byte(docker), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *sandbox) state(service string) string {
	data, _ := os.ReadFile(filepath.Join(s.home, "../state", service))
	return strings.TrimSpace(string(data))
}

func failedRun(out string) bool { return strings.Contains(out, "exit status 1") }

// In a Docker install a stop and a start are for the container, also when a
// folder with the source is left.
func TestStopAndStartInADockerInstall(t *testing.T) {
	for _, service := range []string{"api", "worker", "ui"} {
		for _, leftover := range []bool{false, true} {
			for _, flags := range [][]string{nil, {"--local"}} {
				t.Run(fmt.Sprint(service, " leftover clone ", leftover, flags), func(t *testing.T) {
					s := dockerInstall(t, "api", "worker", "ui")
					if leftover {
						repo := map[string]string{"api": "reposwarm-api", "worker": "reposwarm", "ui": "reposwarm-ui"}[service]
						s.clone(".reposwarm", service, "https://github.com/reposwarm/"+repo+".git")
					}

					out := s.run("", nil, append([]string{"stop", service}, flags...)...)
					if s.state(service) != "exited" || failedRun(out) || !strings.Contains(out, service+" stopped") {
						t.Errorf("after the stop: %s; output:\n%s", s.state(service), out)
					}

					out = s.run("", nil, append([]string{"stop", service}, flags...)...)
					if failedRun(out) || !strings.Contains(out, service+" is not running") {
						t.Errorf("a second stop:\n%s", out)
					}

					out = s.run("", nil, append([]string{"start", service}, flags...)...)
					if s.state(service) != "running" || failedRun(out) || !strings.Contains(out, service+" started") {
						t.Errorf("after the start: %s; output:\n%s", s.state(service), out)
					}

					out = s.run("", nil, append([]string{"start", service}, flags...)...)
					if !failedRun(out) || !strings.Contains(out, service+" is already running") {
						t.Errorf("a second start:\n%s", out)
					}

					if !leftover {
						s.wantGone(out, filepath.Join(".reposwarm", service)) // no clone of the source
					}
					s.wantGone(out, filepath.Join(".reposwarm", service, service+".pid"))
					for _, other := range []string{"api", "worker", "ui"} {
						if s.state(other) != "running" {
							t.Errorf("%s is %s", other, s.state(other))
						}
					}
				})
			}
		}
	}
}

func TestStopOfAllInADockerInstall(t *testing.T) {
	s := dockerInstall(t, "postgres", "temporal", "api", "worker", "ui")
	out := s.run("", nil, "stop")
	for _, service := range []string{"postgres", "temporal", "api", "worker", "ui"} {
		if s.state(service) != "exited" {
			t.Errorf("%s is %s", service, s.state(service))
		}
	}
	if failedRun(out) || !strings.Contains(out, "Stopped 4/4 services") {
		t.Errorf("output:\n%s", out)
	}
}

// A container that crashes and starts again and again, or is paused, can be
// stopped too.
func TestStopOfAContainerThatRestarts(t *testing.T) {
	for _, state := range []string{"restarting", "paused"} {
		s := dockerInstall(t)
		s.write("../state", "worker", state+"\n")
		if out := s.run("", nil, "stop", "worker"); s.state("worker") != "exited" || failedRun(out) {
			t.Errorf("%s worker: %s; output:\n%s", state, s.state("worker"), out)
		}
	}
}

func TestStartOfAContainerThatCrashesFails(t *testing.T) {
	s := dockerInstall(t)
	if out := s.run("", []string{"CRASHES=1"}, "start", "worker"); !failedRun(out) || !strings.Contains(out, "exited after starting") {
		t.Errorf("output:\n%s", out)
	}
}

// The start and the look at its health are for the same project.
func TestStartWithAnotherProjectInTheShell(t *testing.T) {
	s := dockerInstall(t)
	if out := s.run("", []string{"COMPOSE_PROJECT_NAME=mine"}, "start", "worker"); failedRun(out) || s.state("worker") != "running" {
		t.Errorf("worker: %s; output:\n%s", s.state("worker"), out)
	}
}

// The API starts processes, and it can be the one of another machine. An
// install in the current folder is found, too.
func TestStartAndStopOfAContainerDoNotAskTheAPI(t *testing.T) {
	for _, folder := range []string{".reposwarm", ""} {
		for _, args := range [][]string{{"stop", "worker"}, {"start", "worker"}, {"stop"}, {"start", "temporal"}} {
			t.Run(folder+strings.Join(args, " "), func(t *testing.T) {
				s := dockerInstall(t)
				asked := make(chan string, 9)
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Path, "/services/") {
						asked <- r.URL.Path
					}
					fmt.Fprint(w, `{"data":{"status":"stopped"}}`)
				}))
				defer api.Close()
				s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiUrl":%q,"apiToken":"x"}`, api.URL+"/v1"))
				if folder == "" {
					if err := os.Rename(filepath.Join(s.home, ".reposwarm/temporal"), filepath.Join(s.home, "temporal")); err != nil {
						t.Fatal(err)
					}
				}
				if out := s.run("", nil, args...); len(asked) > 0 {
					t.Errorf("the API was asked: %s; output:\n%s", <-asked, out)
				}
			})
		}
	}
}

// One typing error in the compose file of an old install does not take start
// and stop away from its services, which are processes.
func TestStopOfASourceServiceNextToABrokenComposeFile(t *testing.T) {
	s := sourceInstall(t)
	s.write(".reposwarm", "temporal/docker-compose.yml", ourCompose+"  broken: [\n")
	cmd := s.program(".reposwarm/worker", runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	if out := s.run("", nil, "stop", "worker", "--local"); alive(cmd) || failedRun(out) {
		t.Errorf("alive = %v; output:\n%s", alive(cmd), out)
	}
}

// Without the source, a broken compose file is no reason to clone it.
func TestStartWithABrokenComposeFile(t *testing.T) {
	s := dockerInstall(t)
	s.write(".reposwarm", "temporal/docker-compose.yml", ourCompose+"  broken: [\n")
	out := s.run("", nil, "start", "worker")
	if !failedRun(out) || !strings.Contains(out, "docker-compose.yml: ") || strings.Contains(out, "cloning") {
		t.Errorf("output:\n%s", out)
	}
}

// A project of the user can have a service called worker.
func TestStopLeavesTheContainerOfAUsersProjectAlone(t *testing.T) {
	s := dockerInstall(t, "worker")
	s.write(".reposwarm", "temporal/docker-compose.yml", "services:\n  worker:\n    image: mine\n")
	if out := s.run("", nil, "stop", "worker"); s.state("worker") != "running" {
		t.Errorf("worker: %s; output:\n%s", s.state("worker"), out)
	}
}

// An earlier release started a second worker on the host, next to the container.
func TestStopAlsoEndsTheWorkerThatAnEarlierStartPutOnTheHost(t *testing.T) {
	for _, container := range []string{"running", "exited"} {
		t.Run(container, func(t *testing.T) {
			s := dockerInstall(t)
			s.write("../state", "worker", container+"\n")
			s.clone(".reposwarm", "worker", "https://github.com/reposwarm/reposwarm.git")
			cmd := s.program(".reposwarm/worker", runs)
			s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))

			out := s.run("", nil, "start", "worker")
			if !failedRun(out) || !strings.Contains(out, "already running") || s.state("worker") != container {
				t.Errorf("a start beside it: %s; output:\n%s", s.state("worker"), out)
			}

			out = s.run("", nil, "stop", "worker")
			if alive(cmd) || s.state("worker") != "exited" || failedRun(out) {
				t.Errorf("alive = %v, container %s; output:\n%s", alive(cmd), s.state("worker"), out)
			}
		})
	}
}

// A worker on the host that is not surely ours is named: with the container
// there would be two.
func TestAWorkerOnTheHostNextToDockerIsNamed(t *testing.T) {
	for _, pidFile := range []bool{false, true} {
		t.Run(fmt.Sprint("in an old pid file ", pidFile), func(t *testing.T) {
			s := dockerInstall(t, "worker")
			s.clone(".reposwarm", "worker", "https://github.com/reposwarm/reposwarm.git")
			cmd := s.program(".reposwarm/worker", runs)
			if pidFile {
				path := s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
				old := time.Now().Add(-time.Hour)
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			named := fmt.Sprintf("kill %d", cmd.Process.Pid)

			out := s.run("", nil, "stop", "worker")
			if s.state("worker") != "exited" || !alive(cmd) || !failedRun(out) || !strings.Contains(out, named) {
				t.Errorf("container %s, alive = %v; output:\n%s", s.state("worker"), alive(cmd), out)
			}
			out = s.run("", nil, "start", "worker")
			if s.state("worker") != "exited" || !failedRun(out) || !strings.Contains(out, named) {
				t.Errorf("a start beside it: %s; output:\n%s", s.state("worker"), out)
			}
		})
	}
}

// Docker does not answer: the worker on the host is stopped all the same.
func TestStopEndsOurWorkerOnTheHostWithoutDocker(t *testing.T) {
	s := dockerInstall(t, "worker")
	s.clone(".reposwarm", "worker", "https://github.com/reposwarm/reposwarm.git")
	cmd := s.program(".reposwarm/worker", runs)
	s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
	out := s.run("", []string{"FAIL= ps "}, "stop", "worker")
	if alive(cmd) || !failedRun(out) || !strings.Contains(out, "docker says no") {
		t.Errorf("alive = %v; output:\n%s", alive(cmd), out)
	}
}

// Not our program, not our container: both live on.
func TestStopAndStartInDockerLeaveOthersAlone(t *testing.T) {
	t.Run("a program", func(t *testing.T) {
		s := dockerInstall(t, "worker")
		s.clone(".reposwarm", "worker", "https://github.com/reposwarm/reposwarm.git")
		cmd := s.program("", runs)
		s.write(".reposwarm/worker", "worker.pid", fmt.Sprint(cmd.Process.Pid))
		if out := s.run("", nil, "stop", "worker"); !alive(cmd) || s.state("worker") != "exited" || failedRun(out) {
			t.Errorf("alive = %v, container %s; output:\n%s", alive(cmd), s.state("worker"), out)
		}
	})
	for _, command := range []string{"stop", "start"} {
		t.Run(command+", the containers of another folder", func(t *testing.T) {
			s := dockerInstall(t)
			other := filepath.Dir(s.write("other/temporal", "docker-compose.yml", ""))
			out := s.run("", []string{"OTHER_FOLDER=" + other}, command, "worker")
			if log := s.dockerLog(); !failedRun(out) || !strings.Contains(out, other) || strings.Contains(log, " stop ") || strings.Contains(log, " up ") {
				t.Errorf("docker: %s\noutput:\n%s", log, out)
			}
		})
	}
}

// A script sees from the exit code that something still runs.
func TestAFailedStopFails(t *testing.T) {
	for _, args := range [][]string{{"stop", "worker"}, {"stop"}, {"stop", "worker", "--json"}, {"stop", "--json"}} {
		for _, fails := range []string{" stop ", " ps "} { // docker cannot stop it, or does not answer
			t.Run(strings.Join(args, " ")+" /"+fails, func(t *testing.T) {
				s := dockerInstall(t, "temporal", "api", "worker", "ui")
				out := s.run("", []string{"FAIL=" + fails}, args...)
				if !failedRun(out) || !strings.Contains(out, "not stopped: ") || !strings.Contains(out, "docker says no") {
					t.Errorf("output:\n%s", out)
				}
			})
		}
	}

	t.Run("a program that is not surely ours", func(t *testing.T) {
		s := sourceInstall(t)
		cmd := s.program(".reposwarm/worker", runs)
		if out := s.run("", nil, "stop", "worker", "--local"); !alive(cmd) || !failedRun(out) {
			t.Errorf("alive = %v; output:\n%s", alive(cmd), out)
		}
	})
}

func TestStopOfWhatDoesNotRunIsNoFailure(t *testing.T) {
	for _, args := range [][]string{{"stop", "worker"}, {"stop"}, {"stop", "worker", "--json"}, {"stop", "--json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			s := sourceInstall(t) // without a compose file
			out := s.run("", nil, append(args, "--local")...)
			if failedRun(out) || strings.Contains(out, "error") {
				t.Errorf("output:\n%s", out)
			}
			if args[len(args)-1] == "--json" && !json.Valid([]byte(out)) {
				t.Errorf("no valid JSON:\n%s", out)
			}
		})
	}
}

// The first installs have a compose file for Temporal only.
func TestStopAndStartOfASourceServiceNextToTemporalInDocker(t *testing.T) {
	s := sourceInstall(t)
	s.write(".reposwarm", "temporal/docker-compose.yml", strings.Replace(ourCompose, "  api:\n    image: ghcr.io/reposwarm/api:latest\n", "", 1))
	s.npm()
	api, _ := s.ports()
	s.run("", nil, "start", "api", "--local")
	s.wantServes(api, "api")
	out := s.run("", nil, "stop", "api", "--local")
	if log := s.dockerLog(); failedRun(out) || strings.Contains(log, " up ") || strings.Contains(log, " stop ") {
		t.Errorf("docker: %s\noutput:\n%s", log, out)
	}
}
