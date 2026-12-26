package bootstrap

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const stopTimeLine = "    stop_grace_period: 120s\n"

// Docker kills a container 10 seconds after a stop. The worker needs up to 120
// to end its work or give it back.
func TestTheWorkerGetsTimeToStop(t *testing.T) {
	if worker := serviceBlock(TemporalComposeLocal(), "worker"); !strings.Contains(worker, stopTimeLine) {
		t.Errorf("the worker of a new install:\n%s", worker)
	}
	for _, tc := range []struct{ name, compose, want string }{
		{"the oldest file", mainCompose(t), stopTimeLine},
		{"without the line", strings.Replace(TemporalComposeLocal(), stopTimeLine, "", 1), stopTimeLine},
		{"a time of the user", strings.Replace(TemporalComposeLocal(), stopTimeLine, "    stop_grace_period: 5m # mine\n", 1), "    stop_grace_period: 5m # mine\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := install(t, tc.compose, false, nil)
			if _, err := SecureExistingCompose(dir, "", "off"); err != nil {
				t.Fatal(err)
			}
			after := readFile(t, composeFile(dir))
			if !strings.Contains(serviceBlock(after, "worker"), tc.want) || strings.Count(after, "stop_grace_period:") != 1 {
				t.Errorf("after the upgrade:\n%s", serviceBlock(after, "worker"))
			}
			rep, err := SecureExistingCompose(dir, "", "off")
			if err != nil || rep.Changed {
				t.Errorf("a second upgrade: changed = %v, err = %v", rep.Changed, err)
			}
		})
	}
}

// A file where the line cannot be put says so.
func TestAnUpgradeNamesAMissingStopTime(t *testing.T) {
	compose := strings.Replace(strings.Replace(TemporalComposeLocal(), stopTimeLine, "", 1), "  worker:\n", "  worker: &w\n", 1)
	rep, err := SecureExistingCompose(install(t, compose, false, nil), "", "off")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "stop_grace_period: 120s") {
		t.Errorf("warnings: %v", rep.Warnings)
	}
}

// A person who waits for docker learns why. A quick stop says nothing.
func TestASlowStopSaysWhy(t *testing.T) {
	stops := map[string]func(dir string) error{
		"stop":      func(dir string) error { return LocalStop(dir, "worker", &Config{}) },
		"stop all":  func(dir string) error { return LocalStop(dir, "temporal", &Config{}) },
		"restart":   func(dir string) error { return LocalRestart(dir, "worker", &Config{}) },
		"uninstall": RemoveStack,
	}
	for name, stop := range stops {
		for _, slow := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				dir := install(t, TemporalComposeLocal(), false, nil)
				t.Setenv("PATH", t.TempDir())
				before, docker := slowStop, DockerCombined
				t.Cleanup(func() { slowStop, DockerCombined = before, docker })
				slowStop = 50 * time.Millisecond
				DockerCombined = func(_ string, args ...string) ([]byte, error) {
					line := strings.Join(args, " ")
					if slow && (strings.Contains(line, " stop") || strings.Contains(line, " down") || strings.Contains(line, "--force-recreate")) {
						time.Sleep(200 * time.Millisecond)
					}
					return []byte("running\n"), nil
				}

				said := stderrOf(t, func() {
					if err := stop(dir); err != nil {
						t.Error(err)
					}
				})

				if got := strings.Contains(said, "up to 2 minutes"); got != slow {
					t.Errorf("slow = %v, stderr:\n%s", slow, said)
				}
			})
		}
	}
}

// The container of an older install has no time of its own, whatever the file says now.
func TestAnUpgradeGivesTheOldWorkerTime(t *testing.T) {
	for has, want := range map[string]bool{"<nil>": true, "<no value>": true, "120": false, "300": false} {
		docker := DockerCombined
		t.Cleanup(func() { DockerCombined = docker })
		var calls []string
		DockerCombined = func(_ string, args ...string) ([]byte, error) {
			calls = append(calls, strings.Join(args, " "))
			if args[0] == "inspect" {
				return []byte(has + "\n"), nil
			}
			return []byte("abc123\n"), nil
		}
		startAgain := StopOldWorker(t.TempDir())
		if got := strings.Contains(strings.Join(calls, "\n"), "compose stop -t 120 worker"); got != want {
			t.Errorf("StopTimeout %s: stopped first = %v, want %v:\n%v", has, got, want, calls)
		}
		startAgain() // the upgrade failed
		if got := strings.Contains(strings.Join(calls, "\n"), "compose start worker"); got != want {
			t.Errorf("StopTimeout %s: started again = %v, want %v:\n%v", has, got, want, calls)
		}
	}
}

func stderrOf(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = old }()
	run()
	_, _ = file.Seek(0, io.SeekStart)
	data, _ := io.ReadAll(file)
	return string(data)
}
