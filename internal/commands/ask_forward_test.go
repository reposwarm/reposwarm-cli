package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubAskCLI puts an `ask` program on PATH that only writes the arguments
// it got to a file. It returns that file's path.
func stubAskCLI(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "ask-args")
	stub := "#!/bin/sh\necho \"$@\" >> '" + argsFile + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "ask"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return argsFile
}

func askAPI(t *testing.T) {
	t.Helper()
	_, cleanup := testServer(t, map[string]any{
		"POST /ask": map[string]any{
			"success": true,
			"answer":  "Use `reposwarm repos add`.",
			"model":   "claude-haiku-5-5",
		},
	})
	t.Cleanup(cleanup)
}

// A usage question belongs to the API. An installed ask CLI (the README
// tells users to install it) must not take it away, with any output flag.
func TestAskUsesTheAPIWhenAnAskCLIIsInstalled(t *testing.T) {
	for _, flag := range []string{"--json", "--for-agent", ""} {
		t.Run("flag "+flag, func(t *testing.T) {
			askAPI(t)
			argsFile := stubAskCLI(t)

			args := []string{"ask", "how do I add a repo"}
			if flag != "" {
				args = append(args, flag)
			}
			out, err := runCmd(t, args...)

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got, _ := os.ReadFile(argsFile); len(got) > 0 {
				t.Errorf("the question went to the ask CLI: %s", got)
			}
			if !strings.Contains(out, "repos add") {
				t.Errorf("want the API's answer, got: %s", out)
			}
			if flag == "--json" && !strings.Contains(out, `"success": true`) {
				t.Errorf("want the API's JSON, got: %s", out)
			}
		})
	}
}

// With no API configured, the ask CLI is the fallback for a person.
func TestAskFallsBackToTheAskCLIWithoutAnAPI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	argsFile := stubAskCLI(t)

	if _, err := runCmd(t, "ask", "how do I add a repo"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, _ := os.ReadFile(argsFile); strings.TrimSpace(string(got)) != "how do I add a repo" {
		t.Errorf("ask CLI got %q, want the question", got)
	}
}

// The ask CLI knows nothing of --json or --for-agent: a machine reader gets
// the API config error, not another program's output.
func TestAskDoesNotForwardMachineOutput(t *testing.T) {
	for _, flag := range []string{"--json", "--for-agent"} {
		t.Run(flag, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("REPOSWARM_API_URL", "")
			t.Setenv("REPOSWARM_API_TOKEN", "")
			argsFile := stubAskCLI(t)

			_, err := runCmd(t, "ask", "how do I add a repo", flag)

			if err == nil {
				t.Error("want the API config error, got success")
			}
			if got, _ := os.ReadFile(argsFile); len(got) > 0 {
				t.Errorf("the question went to the ask CLI: %s", got)
			}
		})
	}
}
