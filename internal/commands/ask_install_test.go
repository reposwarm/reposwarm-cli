package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// stubInstaller makes a machine with no API config where `sh` and `curl`
// are stubs that only leave a marker file. It returns the marker's path:
// the file exists once the installer line was run.
func stubInstaller(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")

	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "installer-ran")
	stub := "#!/bin/sh\necho ran >> '" + marker + "'\n"
	for _, name := range []string{"sh", "curl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	return marker
}

// stdinFrom makes os.Stdin a pipe that holds typed and then ends.
func stdinFrom(t *testing.T, typed string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(typed); err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; r.Close() })
}

func installerRan(t *testing.T, marker string) bool {
	t.Helper()
	_, err := os.Stat(marker)
	return err == nil
}

// A script, a CI job or an agent has no terminal and can type no answer.
// The installer downloads and runs code: it must not run for them.
func TestAskDoesNotInstallWithoutATerminal(t *testing.T) {
	tests := []struct {
		name  string
		typed string
	}{
		{"end of input", ""},
		{"an empty line", "\n"},
		{"a piped yes", "y\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			marker := stubInstaller(t)
			stdinFrom(t, tc.typed)

			_, err := runCmd(t, "ask", "how do I add a repo")

			if installerRan(t, marker) {
				t.Error("the installer ran with no terminal to ask on")
			}
			if err == nil {
				t.Error("want the API config error (exit 1), got success")
			}
		})
	}
}

// atATerminal makes the command believe a person is typing on stdin.
func atATerminal(t *testing.T) {
	t.Helper()
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
}

// At a terminal the installer runs on a typed yes and on nothing else.
func TestAskInstallsOnlyOnATypedYes(t *testing.T) {
	tests := []struct {
		name    string
		typed   string
		wantRun bool
	}{
		{"y", "y\n", true},
		{"yes, any case", "  YES \n", true},
		{"only Enter", "\n", false},
		{"n", "n\n", false},
		{"Ctrl-D", "", false},
		{"a y with no Enter before the end of input", "y", false},
		{"another word", "yep\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			marker := stubInstaller(t)
			atATerminal(t)
			stdinFrom(t, tc.typed)

			_, err := runCmd(t, "ask", "how do I add a repo")

			if got := installerRan(t, marker); got != tc.wantRun {
				t.Errorf("installer ran = %v, want %v", got, tc.wantRun)
			}
			if !tc.wantRun && err == nil {
				t.Error("want the API config error (exit 1), got success")
			}
			if tc.wantRun && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

// --json and --for-agent never ask, terminal or not.
func TestAskDoesNotInstallForMachineOutput(t *testing.T) {
	for _, flag := range []string{"--json", "--for-agent"} {
		t.Run(flag, func(t *testing.T) {
			marker := stubInstaller(t)
			atATerminal(t)
			stdinFrom(t, "y\n")

			_, err := runCmd(t, "ask", flag, "how do I add a repo")

			if installerRan(t, marker) {
				t.Error("the installer ran")
			}
			if err == nil {
				t.Error("want the API config error (exit 1), got success")
			}
		})
	}
}
