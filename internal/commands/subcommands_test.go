package commands

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

// groupPaths walks the real tree and returns the words of every group (a
// command with subcommands and no action of its own before the rule), root
// first as an empty path.
func groupPaths(t *testing.T) [][]string {
	t.Helper()
	var out [][]string
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		if c.HasSubCommands() {
			out = append(out, path)
		}
		for _, sub := range c.Commands() {
			walk(sub, append(append([]string{}, path...), sub.Name()))
		}
	}
	walk(NewRootCmd("test"), nil)
	return out
}

// TestRootKeepsCobraCheck: the root still fails on an unknown word before
// -v/--version and --help, and "help <topic>" still names an unknown topic.
func TestRootKeepsCobraCheck(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"zz"}, {"zz", "-v"}, {"zz", "--version"}, {"--version", "zz"}, {"zz", "--help"}, {"zz", "--json"}} {
		if _, err := runCmd(t, args...); err == nil || !strings.Contains(err.Error(), `unknown command "zz" for "reposwarm"`) {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	checkJSONError(t, []string{"zz", "--json"}, "zz")
	help, _, err := runCmdHelp(t, "help", "zz")
	if err != nil || !strings.Contains(help, "Unknown help topic") {
		t.Errorf("help zz: err = %v, out %q", err, help)
	}
	for _, args := range [][]string{{}, {"--help"}, {"-v"}} {
		if _, err := runCmd(t, args...); err != nil {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	if help, _, _ := runCmdHelp(t); strings.Contains(help, "reposwarm [flags]") {
		t.Errorf("root help shows a run line")
	}
}

func isUnknownRule(c *cobra.Command) bool {
	return c.RunE != nil && reflect.ValueOf(c.RunE).Pointer() == reflect.ValueOf(unknownSubcommand).Pointer()
}

// TestEveryGroupRefusesUnknownSubcommand covers each group in the tree,
// including any group added later: an unknown word fails and names the word
// and the group, --json prints one JSON error object, no word and --help
// still succeed.
func TestEveryGroupRefusesUnknownSubcommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	groups := groupPaths(t)[1:] // the root keeps cobra's own check, see TestRootKeepsCobraCheck
	if len(groups) < 12 {       // completion and 11 of ours on 3310b14
		t.Fatalf("walk found %d groups under the root, want at least 12", len(groups))
	}
	const word = "zz-not-a-subcommand"
	for _, g := range groups {
		name := "reposwarm " + strings.Join(g, " ")
		t.Run(name, func(t *testing.T) {
			_, err := runCmd(t, append(append([]string{}, g...), word)...)
			if !errors.Is(err, errUnknownSubcommand) {
				t.Fatalf("unknown word: err = %v, want unknown command", err)
			}
			if msg := err.Error(); !strings.Contains(msg, `"`+word+`"`) || !strings.Contains(msg, `"`+strings.TrimSpace(name)+`"`) {
				t.Errorf("message %q does not name the word and the group", msg)
			}
			_, err = runCmd(t, append(append([]string{}, g...), word, "--verbose")...)
			if !errors.Is(err, errUnknownSubcommand) {
				t.Errorf("unknown word plus flag: err = %v", err)
			}
			if _, err := runCmd(t, append(append([]string{}, g...), "--", word)...); !errors.Is(err, errUnknownSubcommand) {
				t.Errorf("-- before the word: err = %v", err)
			}
			checkJSONError(t, append(append([]string{}, g...), word, "--json"), word)
			help, stdout, err := runCmdHelp(t, g...)
			if err != nil || !strings.Contains(help, "Available Commands:") || strings.Contains(stdout, "agent and not a human") {
				t.Errorf("no word: err = %v, help %q, stdout %q; want help only", err, help, stdout)
			}
			if strings.Contains(help, name+" [flags]") {
				t.Errorf("group help shows a run line %q", name+" [flags]")
			}
			if _, err := runCmd(t, append(append([]string{}, g...), "--help")...); err != nil {
				t.Errorf("--help: err = %v", err)
			}
			if _, err := runCmd(t, append(append([]string{}, g...), word, "--help")...); err != nil {
				t.Errorf("unknown word with --help: err = %v", err)
			}
		})
	}
}

// runCmdHelp is runCmd that also returns what cobra wrote to its own
// output (help text).
func runCmdHelp(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	root := NewRootCmd("test")
	var buf strings.Builder
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs(args)
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	done := make(chan string)
	go func() {
		var b strings.Builder
		p := make([]byte, 4096)
		for {
			n, err := r.Read(p)
			b.Write(p[:n])
			if err != nil {
				break
			}
		}
		done <- b.String()
	}()
	err := root.Execute()
	w.Close()
	os.Stdout = old
	return buf.String(), <-done, err
}

// checkJSONError runs args and prints the error the way Execute does, then
// wants exactly one JSON object on stdout.
func checkJSONError(t *testing.T, args []string, word string) {
	t.Helper()
	output.JSONWritten = false
	out, err := runCmd(t, args...)
	if err == nil {
		t.Fatalf("--json: err = nil")
	}
	oldArgs := os.Args // printError also reads --json from the command line
	os.Args = append([]string{"reposwarm"}, args...)
	defer func() { os.Args = oldArgs }()
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	printError(err)
	w.Close()
	os.Stdout = old
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := r.Read(buf)
		b.Write(buf[:n])
		if rerr != nil {
			break
		}
	}
	out += b.String()
	dec := json.NewDecoder(strings.NewReader(out))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("--json stdout %q is not JSON: %v", out, err)
	}
	if dec.More() {
		t.Errorf("--json stdout has more than one value: %q", out)
	}
	if obj["success"] != false || !strings.Contains(obj["error"].(string), word) {
		t.Errorf("--json object = %v", obj)
	}
}

// TestOnlyGroupsGetTheRule shows commands with their own action (all
// commands that take free words) keep it.
func TestOnlyGroupsGetTheRule(t *testing.T) {
	var walk func(c *cobra.Command)
	n := 0
	walk = func(c *cobra.Command) {
		if (c.HasParent() && c.HasSubCommands()) != isUnknownRule(c) {
			t.Errorf("%s: group=%v rule=%v", c.CommandPath(), c.HasSubCommands(), isUnknownRule(c))
		}
		if !c.HasSubCommands() {
			n++
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCmd("test"))
	if n < 70 {
		t.Errorf("walk saw %d leaf commands, want at least 70", n)
	}
}

// TestFreeWordsStillReachLeaves runs read-only commands that take a free
// word against a test server: the word reaches the command, not the rule.
func TestFreeWordsStillReachLeaves(t *testing.T) {
	_, cleanup := testServer(t, map[string]any{})
	defer cleanup()
	for _, args := range [][]string{
		{"repos", "show", "zz-repo"},
		{"prompts", "show", "zz-prompt"},
		{"workflows", "status", "zz-wf"},
		{"workers", "show", "zz-worker"},
		{"results", "sections", "zz-repo"},
	} {
		_, err := runCmd(t, args...)
		if err == nil || errors.Is(err, errUnknownSubcommand) {
			t.Errorf("%v: err = %v, want the command's own 404 error", args, err)
		}
	}
}

func TestUnknownSubcommandText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := []struct {
		name string
		args []string
		want []string
		not  []string
	}{
		{"prefix of a real name", []string{"config", "server-show"}, []string{"did you mean server?"}, nil},
		{"one letter off", []string{"workflows", "lst"}, []string{"did you mean list?"}, nil},
		{"upper case", []string{"config", "SERVER"}, []string{`"SERVER"`, "server"}, nil},
		{"two levels deep", []string{"config", "arch-hub", "githb"}, []string{`"reposwarm config arch-hub"`, "did you mean github?"}, nil},
		{"empty word", []string{"config", ""}, []string{`unknown command "" for "reposwarm config"; run`}, []string{"did you mean"}},
		{"real name after --", []string{"config", "--", "show"}, []string{`"show"`, "drop the --"}, []string{"did you mean"}},
		{"escape and bidi codes", []string{"config", "a\x1b[31mb\x1b]0;t\x07c‮d⁦e"}, []string{`"abcde"`}, []string{"\x1b", "‮", "⁦"}},
		{"url password", []string{"config", "https://u:pw-zz@h/x"}, []string{"https://u:xxxxx@h/x"}, []string{"pw-zz"}},
		{"long word", []string{"config", strings.Repeat("y", 5000)}, []string{"(cut: 5000 bytes in all)"}, []string{strings.Repeat("y", 400)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runCmd(t, tc.args...)
			if !errors.Is(err, errUnknownSubcommand) {
				t.Fatalf("err = %v", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("message %q lacks %q", err.Error(), w)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(err.Error(), w) {
					t.Errorf("message %q holds %q", err.Error(), w)
				}
			}
		})
	}
}

// TestAliasesStillWork: an alias of a subcommand is a real word.
func TestAliasesStillWork(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// "env" is the alias of "config worker-env"; with no word it prints help.
	for _, args := range [][]string{{"config", "env"}, {"wf"}, {"res"}, {"worker"}} {
		if _, err := runCmd(t, args...); err != nil {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

// TestResultsGroupHelpHasNoMoveHint: the results hint is for its commands,
// not for the group's own help or a mistyped word.
func TestResultsGroupHelpHasNoMoveHint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"results"}, {"results", "zz"}} {
		_, stderr, _ := runCmdStderr(t, args...)
		if strings.Contains(stderr, "moving to the standalone") {
			t.Errorf("%v: stderr has the move hint: %q", args, stderr)
		}
	}
}
