// Package testguard keeps the tests off the machine that they run on: its HOME,
// its docker, its installed programs and its network. The CLI upgrades, stops
// and removes a RepoSwarm that it finds there. Only tests import this package.
package testguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// refused are the programs that a test must bring itself, as a stub.
var refused = []string{"docker", "docker-compose", "reposwarm", "ask", "claude", "codex", "cursor", "aider", "aws", "gh", "npm", "open", "xdg-open"}

const refusal = "#!/bin/sh\necho \"tests do not run the real ${0##*/}\" >&2\nexit 1\n"

// Run is the TestMain of a package. The tests get an empty HOME, a PATH where
// the refused programs fail, and a network that ends at this machine.
func Run(m *testing.M) {
	if os.Getenv("HELPER_SERVES") != "" || os.Getenv("RS_HELPER_ARGS") != "" {
		StayLocal()
		m.Run() // a program of another test, which set its environment
		return
	}
	root, err := os.MkdirTemp("", "reposwarm-tests-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(root)
	if err := isolate(root); err != nil {
		panic(err)
	}
	m.Run()
}

func isolate(root string) error {
	home, bin := filepath.Join(root, "home"), filepath.Join(root, "bin")
	for _, dir := range []string{home, bin} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	for _, name := range refused {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(refusal), 0o755); err != nil {
			return err
		}
	}
	for _, line := range os.Environ() {
		if name, _, _ := strings.Cut(line, "="); ofTheShell(name) {
			os.Unsetenv(name)
		}
	}
	// Some tests build the CLI. Go keeps its cache and modules under HOME.
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		if out, err := exec.Command("go", "env", name).Output(); err == nil {
			os.Setenv(name, strings.TrimSpace(string(out)))
		}
	}
	for _, name := range []string{"go", "git"} { // often not in a system folder
		if path, err := exec.LookPath(name); err == nil {
			if path, err = filepath.Abs(path); err != nil {
				return err
			}
			if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
				return err
			}
		}
	}
	os.Setenv("PATH", bin+":/usr/bin:/bin:/usr/sbin:/sbin")
	os.Setenv("HOME", home)
	os.Setenv("DOCKER_HOST", "unix://"+filepath.Join(root, "no-docker.sock"))
	StayLocal()
	return nil
}

// ofTheShell tells whether a setting can lead a test to a real API, repository,
// account or Docker project. A test sets those that it needs.
func ofTheShell(name string) bool {
	if name == "REPOSWARM_TEST_BOTO3_PYTHON" {
		return false
	}
	family, _, _ := strings.Cut(name, "_")
	return name == "GITHUB_TOKEN" || slices.Contains([]string{"REPOSWARM", "ASKBOX", "GIT", "GH", "GITLAB", "AWS", "ANTHROPIC", "CLAUDE", "COMPOSE", "DOCKER"}, family)
}

// ourPorts are those of a RepoSwarm. One can run on this machine.
var ourPorts = []string{"3000", "3001", "5432", "7233", "8000", "8233"}

// StayLocal refuses requests to other machines and to a RepoSwarm on this one,
// and questions for the names of other machines.
func StayLocal() {
	refuse := func(_ context.Context, _, address string) (net.Conn, error) {
		return nil, fmt.Errorf("tests have no network: %s", address)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if ip := net.ParseIP(host); host != "localhost" && !ip.IsLoopback() || slices.Contains(ourPorts, port) {
			return refuse(ctx, network, address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	http.DefaultTransport = transport
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("tests have no network")
	}}
}
