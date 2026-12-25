package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
state="$HOME/../state/$service"
case "$*" in
compose*" ps --format json"*) [ -f "$state" ] && read -r now < "$state" && echo "{\"Service\":\"$service\",\"State\":\"$now\",\"Health\":\"healthy\"}" ;;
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

// A container that crashes and starts again and again can be stopped too.
func TestStopOfAContainerThatRestarts(t *testing.T) {
	s := dockerInstall(t)
	s.write("../state", "worker", "restarting\n")
	if out := s.run("", nil, "stop", "worker"); s.state("worker") != "exited" || failedRun(out) {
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
			docker, err := os.ReadFile(filepath.Join(s.path, "docker"))
			if err != nil {
				t.Fatal(err)
			}
			// As the docker of newSandbox: "docker ps" names the folder of the containers.
			other := strings.Replace(string(docker), "exit 0\n", "case \"$*\" in ps*) echo /elsewhere/temporal;; esac\nexit 0\n", 1)
			if err := os.WriteFile(filepath.Join(s.path, "docker"), []byte(other), 0o755); err != nil {
				t.Fatal(err)
			}
			out := s.run("", nil, command, "worker")
			if log := s.dockerLog(); !failedRun(out) || !strings.Contains(out, "/elsewhere/temporal") || strings.Contains(log, " stop ") || strings.Contains(log, " up ") {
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
