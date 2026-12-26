package testguard

import (
	"os"
	"testing"
)

// A setting of the shell can lead a test to a real API or repository.
func TestIsolateDropsSettingsOfTheShell(t *testing.T) {
	for name, stays := range map[string]bool{
		"REPOSWARM_API_URL":           false,
		"ASKBOX_URL":                  false,
		"GIT_DIR":                     false,
		"COMPOSE_FILE":                false,
		"REPOSWARM_TEST_BOTO3_PYTHON": true, // CI names a python for one test
		"GITHUB_ACTIONS":              true,
	} {
		if !ofTheShell(name) != stays {
			t.Errorf("%s stays = %v, want %v", name, !stays, stays)
		}
	}
	for _, name := range []string{"HOME", "PATH", "DOCKER_HOST", "GOCACHE", "GOMODCACHE", "GOPATH"} {
		t.Setenv(name, os.Getenv(name)) // back to what it was after the test
	}
	t.Setenv("GIT_DIR", "/nowhere")
	if err := isolate(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if dir, set := os.LookupEnv("GIT_DIR"); set {
		t.Errorf("GIT_DIR is still %q", dir)
	}
}
