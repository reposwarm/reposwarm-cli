package commands

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// localInstall makes a HOME with a config pointing at an install dir that
// holds the given compose file. PATH has no docker, so nothing can start.
func localInstall(t *testing.T, compose string) (installDir string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	// No real docker: a test that wants calls installs its own fake.
	orig := dockerRun
	dockerRun = func(string, ...string) ([]byte, []byte, error) {
		t.Errorf("unexpected docker call")
		return nil, nil, errors.New("no docker in tests")
	}
	t.Cleanup(func() { dockerRun = orig })
	installDir = filepath.Join(home, "rs")
	cdir := filepath.Join(installDir, config.ComposeSubDir)
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".reposwarm"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"installDir": "` + installDir + `"}`
	if err := os.WriteFile(filepath.Join(home, ".reposwarm", "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return installDir
}

// `upgrade all` secures the compose file before any docker command: a file
// it cannot secure stops it there.
func TestUpgradeDockerServices_SecuresComposeFirst(t *testing.T) {
	localInstall(t, "not: [valid")
	err := upgradeDockerServices(false)
	if err == nil || !strings.Contains(err.Error(), "updating docker-compose.yml") {
		t.Fatalf("err = %v (want the compose check to run before docker)", err)
	}
}

// With --json, warnings, backups and the ~/.aws notice go to stderr.
func TestSecureCompose_JSONModeKeepsWarnings(t *testing.T) {
	main, err := os.ReadFile("../bootstrap/testdata/compose-main-6b6855b.yml")
	if err != nil {
		t.Fatal(err)
	}
	compose := strings.Replace(string(main), `      - "5432:5432"`, `      - "0.0.0.0:5432:5432"`, 1)
	dir := localInstall(t, compose)
	if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".aws", "config"), []byte("[default]\nsso_session = s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := flagJSON
	flagJSON = true
	defer func() { flagJSON = old }()
	discardLocalDB = true
	defer func() { discardLocalDB = false }()
	r, w, _ := os.Pipe()
	oldErr := os.Stderr
	os.Stderr = w
	err = secureCompose(&config.Config{}, filepath.Join(dir, config.ComposeSubDir))
	w.Close()
	os.Stderr = oldErr
	got, _ := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"warning: postgres: 0.0.0.0:5432:5432", "backup: ", "docker-compose.yml.bak.", "warning: ~/.aws is mounted"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("stderr lacks %q:\n%s", want, got)
		}
	}
}

// A kept open port is listed, and the summary says the others are on
// 127.0.0.1 "except those listed above".
func TestSecureCompose_SummaryNamesExceptions(t *testing.T) {
	main, err := os.ReadFile("../bootstrap/testdata/compose-main-6b6855b.yml")
	if err != nil {
		t.Fatal(err)
	}
	old := flagJSON
	flagJSON = false
	defer func() { flagJSON = old }()
	discardLocalDB = true
	defer func() { discardLocalDB = false }()
	for _, c := range []struct {
		compose string
		want    bool
	}{
		{strings.Replace(string(main), `      - "5432:5432"`, `      - "0.0.0.0:5432:5432"`, 1), true},
		{string(main), false},
	} {
		dir := localInstall(t, c.compose)
		r, w, _ := os.Pipe()
		oldOut := os.Stdout
		os.Stdout = w
		err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir))
		w.Close()
		os.Stdout = oldOut
		got, _ := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(got), "other services on 127.0.0.1 except those listed above"); has != c.want {
			t.Errorf("except-clause = %v, want %v:\n%s", has, c.want, got)
		}
	}
}
