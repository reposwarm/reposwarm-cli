package commands

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// A first install with no AWS keys in the shell has no worker.env yet when
// the git step of `new --local` runs. The step must create it.
func TestGitStepWithoutWorkerEnv(t *testing.T) {
	tests := []struct {
		name  string
		typed string // token, org URL, repo name
		want  string
	}{
		{"a token", "ghp_FAKE\n\n\n",
			"ARCH_HUB_REPO_NAME=architecture-hub\nGITHUB_TOKEN=ghp_FAKE\n"},
		{"only Enter", "\n\n\n",
			"ARCH_HUB_REPO_NAME=architecture-hub\n"},
		{"all answers", "ghp_FAKE\nhttps://github.com/o\nhub\n",
			"ARCH_HUB_BASE_URL=https://github.com/o\nARCH_HUB_REPO_NAME=hub\nGITHUB_TOKEN=ghp_FAKE\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The hub check asks GitHub: answer it here.
			old := http.DefaultTransport
			http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = old })

			installDir := t.TempDir()
			composeDir := filepath.Join(installDir, bootstrap.ComposeSubDir)
			if err := os.MkdirAll(composeDir, 0o755); err != nil {
				t.Fatal(err)
			}

			setupArchHub(bufio.NewReader(strings.NewReader(tc.typed)), &config.Config{InstallDir: installDir})

			got, err := os.ReadFile(filepath.Join(composeDir, "worker.env"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("worker.env = %q, want %q", got, tc.want)
			}
		})
	}
}
