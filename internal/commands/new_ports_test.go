package commands

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// stubPortTools puts an lsof that names process 4242 ("node") on every port
// and a kill that only writes a log on the PATH of stubDocker. The docker
// there logs too, and says that the services api and ui run. It returns the
// directory of kill.log and docker.log.
func stubPortTools(t *testing.T) string {
	t.Helper()
	logs := t.TempDir()
	stubs := map[string]string{
		"lsof":   "case \"$1\" in -ti) echo 4242;; *) printf 'p4242\\ncnode\\n';; esac\n",
		"kill":   "echo \"$*\" >> '" + logs + "/kill.log'\n",
		"docker": "echo \"$*\" >> '" + logs + "/docker.log'\ncase \"$*\" in 'compose ps --services --status running --status restarting') printf 'api\\nui\\n';; ps*) ;; *) echo '{\"State\":\"running\",\"Health\":\"healthy\"}';; esac\n",
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return logs
}

// takenPort makes a port that something listens on the API port. The other
// ports count as free, whatever runs on this machine.
func takenPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	inUse := bootstrap.PortInUse
	bootstrap.PortInUse = func(_, p string) bool { return p == port }
	t.Cleanup(func() { bootstrap.PortInUse = inUse })
	cfg := loadTestConfig(t)
	cfg.APIPort = port
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	return port
}

// A taken port stops `new --local`. It kills nothing and writes nothing.
func TestNewLocalStopsAtATakenPort(t *testing.T) {
	for _, flag := range []string{"", "--force", "--json", "--for-agent"} {
		t.Run(flag, func(t *testing.T) {
			savedBedrockConfig(t)
			fakeHTTP(t, func(*http.Request) int { return 200 })
			stubDocker(t)
			logs := stubPortTools(t)
			port := takenPort(t)
			stdinFrom(t, "y\n")
			dir := filepath.Join(t.TempDir(), "install")
			args := []string{"new", "--local", "--dir", dir}
			if flag != "" {
				args = append(args, flag)
			}

			out, err := runCmd(t, args...)

			said := out
			if err != nil {
				said = err.Error()
			} else if flag != "--json" {
				t.Errorf("no error:\n%s", out)
			}
			for _, want := range []string{port, "API server", "node (PID 4242)", "reposwarm stop"} {
				if !strings.Contains(said, want) {
					t.Errorf("the error lacks %q:\n%s", want, said)
				}
			}
			if flag == "--json" {
				var doc bootstrap.LocalSetupResult
				if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Success {
					t.Errorf("want one JSON document with success false, got (%v):\n%s", err, out)
				}
			}
			if killed, err := os.ReadFile(filepath.Join(logs, "kill.log")); err == nil {
				t.Errorf("kill was called: %s", killed)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("%s was made although the set-up stopped", dir)
			}
			wantBedrockKept(t)
		})
	}
}

// Our own containers hold the ports of a running install: they are stopped
// before the check. When another program holds a port, they run again after.
func TestNewLocalStopsItsOwnStackBeforeThePortCheck(t *testing.T) {
	savedBedrockConfig(t)
	asked := map[string]bool{}
	fakeHTTP(t, func(r *http.Request) int {
		if first := !asked[r.URL.String()]; first {
			asked[r.URL.String()] = true
			return 503 // or `new` would ask about the running install
		}
		return 200
	})
	stubDocker(t)
	logs := stubPortTools(t)
	takenPort(t)
	stdinFrom(t, "y\n")
	dir := t.TempDir()
	composePath := filepath.Join(dir, bootstrap.ComposeSubDir, "docker-compose.yml")
	if err := os.MkdirAll(filepath.Dir(composePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte(bootstrap.TemporalComposeLocal()), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := runCmd(t, "new", "--local", "--dir", dir); err == nil {
		t.Error("no error at a taken port")
	}

	data, _ := os.ReadFile(filepath.Join(logs, "docker.log"))
	docker := string(data)
	stop, start := strings.Index(docker, "compose stop\n"), strings.Index(docker, "compose start api ui\n")
	if stop < 0 || start < stop {
		t.Errorf("want compose stop, then compose start api ui:\n%s", docker)
	}
	if strings.Contains(docker, "compose down") || strings.Contains(docker, "compose up") {
		t.Errorf("the containers were removed or replaced:\n%s", docker)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("something was written: %v", entries)
	}
}

// Two services cannot share a port. The set-up says so before it changes
// anything, not docker after it.
func TestNewLocalStopsAtAPortUsedTwice(t *testing.T) {
	savedBedrockConfig(t)
	cfg := loadTestConfig(t)
	cfg.APIPort = "5432"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	fakeHTTP(t, func(*http.Request) int { return 200 })
	stubDocker(t)
	stdinFrom(t, "y\n")
	dir := filepath.Join(t.TempDir(), "install")

	_, err := runCmd(t, "new", "--local", "--dir", dir)

	if err == nil || !strings.Contains(err.Error(), "port 5432 (PostgreSQL): the API server has this port too") {
		t.Errorf("error = %v, want one that names both services", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("%s was made although the set-up stopped", dir)
	}
}

// docker compose takes API_PORT from the shell before our .env: the API
// would get a port that nobody checked.
func TestNewLocalUsesThePortsOfTheConfig(t *testing.T) {
	savedBedrockConfig(t)
	t.Setenv("API_PORT", "9000")
	t.Setenv("UI_PORT", "9001")
	fakeHTTP(t, func(*http.Request) int { return 200 })
	stubDocker(t)
	log := filepath.Join(t.TempDir(), "docker.log")
	stub := "#!/bin/sh\necho \"$* [$API_PORT$UI_PORT]\" >> '" + log + "'\n[ \"$1\" = ps ] || echo '{\"State\":\"running\",\"Health\":\"healthy\"}'\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	stdinFrom(t, "")
	if _, err := runCmd(t, "new", "--local", "--dir", filepath.Join(t.TempDir(), "install")); err != nil {
		t.Fatal(err)
	}
	docker, _ := os.ReadFile(log)
	if !strings.Contains(string(docker), "compose up -d []\n") {
		t.Errorf("docker compose saw the ports of the shell:\n%s", docker)
	}
}
