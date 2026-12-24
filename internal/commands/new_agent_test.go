package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// stubCodingAgent makes `claude` the only program on the PATH: a stub that
// leaves a marker file. It returns the marker's path: the file exists once
// the coding agent was started.
func stubCodingAgent(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "agent-ran")
	stub := "#!/bin/sh\necho ran >> '" + marker + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return marker
}

// A coding agent installs software and can spend money. `new` starts one
// only when a person says yes at a terminal, or with --agent.
func TestNewStartsACodingAgentOnlyWhenAsked(t *testing.T) {
	tests := []struct {
		name     string
		terminal bool
		typed    string
		flags    []string
		wantRun  bool
	}{
		{"no terminal, end of input", false, "", nil, false},
		{"no terminal, an empty line", false, "\n", nil, false},
		{"no terminal, a piped yes", false, "y\n", nil, false},
		{"--for-agent, no terminal", false, "", []string{"--for-agent"}, false},
		{"--for-agent at a terminal", true, "y\n", []string{"--for-agent"}, false},
		{"terminal, Ctrl-D", true, "", nil, false},
		{"terminal, no", true, "n\n", nil, false},
		{"terminal, only Enter", true, "\n", nil, true},
		{"terminal, yes", true, "yes\n", nil, true},
		{"--agent, no terminal", false, "", []string{"--agent"}, true},
		{"--agent with --for-agent", false, "", []string{"--agent", "--for-agent"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			marker := stubCodingAgent(t)
			stdinFrom(t, tc.typed)
			if tc.terminal {
				atATerminal(t)
			}
			dir := t.TempDir()

			if _, err := runCmd(t, append([]string{"new", "--dir", dir}, tc.flags...)...); err != nil {
				t.Fatalf("new: %v", err)
			}

			_, err := os.Stat(marker)
			if ran := err == nil; ran != tc.wantRun {
				t.Errorf("coding agent started = %v, want %v", ran, tc.wantRun)
			}
			if _, err := os.Stat(filepath.Join(dir, "REPOSWARM_INSTALL.md")); err != nil {
				t.Errorf("the guide was not written: %v", err)
			}
		})
	}
}
