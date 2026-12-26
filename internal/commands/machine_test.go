package commands

import (
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// The tests run commands such as upgrade and uninstall. None may reach the
// RepoSwarm, the docker or the network of the machine that they run on.
func TestTheTestsStayOffTheMachine(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if home := os.Getenv("HOME"); home == me.HomeDir {
		t.Errorf("HOME is the real one, %s", home)
	}
	for _, program := range []string{"docker", "reposwarm", "ask", "claude", "codex"} {
		path, err := exec.LookPath(program)
		if err != nil || !strings.HasPrefix(path, filepath.Clean(os.TempDir())) {
			t.Errorf("%s is %q (%v), want one that refuses", program, path, err)
		}
	}
	// An address that nobody has, and the API of a RepoSwarm on this machine.
	for _, url := range []string{"http://192.0.2.1/", "http://localhost:3000/"} {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "tests have no network") {
			t.Errorf("a request to %s: %v", url, err)
		}
	}
}
