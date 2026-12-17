package commands

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// GET /prompts/types is the type list, so a prompt named "types" is read
// from GET /prompts; its versions route is the prompt type "versions", so
// that and create are refused before any request.
func TestPromptNamedTypes(t *testing.T) {
	s := newPromptsAPI(t)
	s.prompts["types"] = map[string]any{"name": "types", "content": "types body", "type": "base", "version": 1, "enabled": true}
	out, err := runCmd(t, "prompts", "show", "types", "--json")
	if err != nil {
		t.Fatalf("show: %v\n%s", err, out)
	}
	if m := jsonOut(t, out); m["content"] != "types body" {
		t.Errorf("show answer %v", m)
	}
	if line, _ := s.last(); line != "GET /prompts" {
		t.Errorf("show sent %q", line)
	}
	out, err = runCmd(t, "prompts", "toggle", "types", "--json")
	if err != nil {
		t.Fatalf("toggle: %v\n%s", err, out)
	}
	line, body := s.last()
	if line != "PUT /prompts/types/toggle" {
		t.Errorf("toggle sent %q", line)
	}
	wantBody(t, body, `{"enabled":false}`)

	s.prompts["Types"] = map[string]any{"name": "Types", "content": "Types body", "type": "base", "version": 1, "enabled": true}
	out, err = runCmd(t, "prompts", "show", "Types", "--json")
	if err != nil || jsonOut(t, out)["content"] != "Types body" {
		t.Errorf("show Types: %v %s", err, out)
	}
	s.sent = nil
	for _, args := range [][]string{
		{"prompts", "versions", "types"},
		{"prompts", "versions", "Types"},
		{"prompts", "create", "types", "--template", "x"},
		{"prompts", "create", "TYPES", "--template", "x"},
	} {
		if _, err := runCmd(t, args...); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%v: err %v", args, err)
		}
	}
	if len(s.sent) != 0 {
		t.Errorf("refused names sent %v", s.sent)
	}
	delete(s.prompts, "types")
	if _, err := runCmd(t, "prompts", "show", "types"); err == nil || !strings.Contains(err.Error(), "no prompt named") {
		t.Errorf("missing types: %v", err)
	}
}

// A name "type_<t>" is the API row of prompt type <t>; every prompts
// command that takes a name refuses it with no request.
func TestPromptNameTypePrefixRefused(t *testing.T) {
	s := newPromptsAPI(t)
	for _, name := range []string{"type_", "type_x", "type_frontend", "type_Back end"} {
		if _, err := runCmd(t, "prompts", "update", name, "--description", "d"); err == nil || !strings.Contains(err.Error(), `starts with "type_"`) {
			t.Errorf("update %q: err %v", name, err)
		}
	}
	for _, args := range [][]string{
		{"show", "type_backend"},
		{"create", "type_backend", "--template", "x"},
		{"update", "type_backend", "--description", "d"},
		{"delete", "-y", "type_backend"},
		{"toggle", "type_backend"},
		{"order", "type_backend", "2"},
		{"context", "type_backend", "c"},
		{"versions", "type_backend"},
		{"rollback", "type_backend", "1"},
	} {
		_, err := runCmd(t, append([]string{"prompts"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), `starts with "type_"`) {
			t.Errorf("%v: err %v", args, err)
		}
	}
	if len(s.sent) != 0 {
		t.Errorf("sent %v", s.sent)
	}
}

// Without --order no order is sent and the API stores 999, which "prompts
// order" accepts; an --order under 1 is refused before sending.
func TestPromptsCreateOrder(t *testing.T) {
	s := newPromptsAPI(t)
	out, err := runCmd(t, "prompts", "create", "p2", "--template", "b", "--json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	_, body := s.last()
	if _, ok := body["order"]; ok {
		t.Errorf("order sent: %v", body)
	}
	if m := jsonOut(t, out); m["order"] != float64(999) {
		t.Errorf("stored order %v", m["order"])
	}
	if _, err := runCmd(t, "prompts", "order", "p2", "999"); err != nil {
		t.Errorf("order 999: %v", err)
	}
	if _, err := runCmd(t, "prompts", "create", "p4", "--template", "b", "--order", "3"); err != nil {
		t.Fatal(err)
	}
	_, body = s.last()
	if body["order"] != float64(3) {
		t.Errorf("order 3 sent as %v", body["order"])
	}
	s.sent = nil
	for _, o := range []string{"0", "-1"} {
		if _, err := runCmd(t, "prompts", "create", "p5", "--template", "b", "--order", o); err == nil || !strings.Contains(err.Error(), "1 or more") {
			t.Errorf("--order %s: %v", o, err)
		}
	}
	if len(s.sent) != 0 {
		t.Errorf("sent %v", s.sent)
	}
}

// toggle sends no PUT when it cannot read the current state.
func TestPromptsToggleStopsWhenGetFails(t *testing.T) {
	for _, name := range []string{"boom", "nosuch"} {
		s := newPromptsAPI(t)
		if _, err := runCmd(t, "prompts", "toggle", name); err == nil {
			t.Errorf("%s: no error", name)
		}
		for _, l := range s.sent {
			if strings.HasPrefix(l, "PUT") {
				t.Errorf("%s: sent %q after a failed GET", name, l)
			}
		}
	}
}

// Every number key of config server-set goes as a number; a non-number is
// refused with no request; other keys go as text.
func TestServerSetNumberKeys(t *testing.T) {
	for _, key := range []string{"chunkSize", "sleepDuration", "parallelLimit", "tokenLimit"} {
		t.Run(key, func(t *testing.T) {
			s := newPromptsAPI(t)
			if out, err := runCmd(t, "config", "server-set", key, "7"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			_, body := s.last()
			wantBody(t, body, `{"`+key+`":7}`)
			s.sent = nil
			if _, err := runCmd(t, "config", "server-set", key, "7x"); err == nil || !strings.Contains(err.Error(), "whole number") {
				t.Errorf("7x: %v", err)
			}
			if len(s.sent) != 0 {
				t.Errorf("sent %v", s.sent)
			}
		})
	}
	s := newPromptsAPI(t)
	if _, err := runCmd(t, "config", "server-set", "scheduleExpression", "7"); err != nil {
		t.Fatal(err)
	}
	_, body := s.last()
	wantBody(t, body, `{"scheduleExpression":"7"}`)
}

// TestHelperExecute is not a test: TestJSONErrors runs the test binary
// with RS_HELPER_ARGS to run Execute as the real binary does.
func TestHelperExecute(t *testing.T) {
	if os.Getenv("RS_HELPER_ARGS") == "" {
		t.Skip("helper")
	}
	var args []string
	_ = json.Unmarshal([]byte(os.Getenv("RS_HELPER_ARGS")), &args)
	os.Args = append([]string{"reposwarm"}, args...)
	Execute("test")
	os.Exit(0)
}

// With --json a failing command prints one JSON object on stdout, nothing
// on stderr, and exits 1; without it, the text line goes to stderr.
func TestJSONErrors(t *testing.T) {
	newPromptsAPI(t)
	var extraEnv []string
	run := func(args ...string) (string, string, int) {
		t.Helper()
		a, _ := json.Marshal(args)
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperExecute$")
		cmd.Env = append(append(os.Environ(), "RS_HELPER_ARGS="+string(a), "NO_COLOR=1"), extraEnv...)
		var out, errb strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return out.String(), errb.String(), code
	}
	tests := []struct {
		args   []string
		reason string
		status float64 // 0: not an API answer
	}{
		{[]string{"prompts", "rollback", "p1", "9"}, "Target version not found", 404},
		{[]string{"prompts", "show", "nosuch"}, "Prompt not found", 404},
		{[]string{"prompts", "order", "p1", "0"}, "Valid position required", 400},
		{[]string{"prompts", "toggle", "boom"}, "Internal server error", 500},
		{[]string{"prompts", "versions", "types"}, "refused", 0},
		{[]string{"config", "server-set", "tokenLimit", "x"}, "whole number", 0},
		{[]string{"prompts", "show"}, "reposwarm prompts show <name>", 0},
		{[]string{"prompts", "show", "--bogus"}, "unknown flag: --bogus", 0},
		{[]string{"nosuchcmd"}, "unknown command", 0},
	}
	for _, v := range []string{"1", "t", "T", "TRUE", "true", "True"} {
		tests = append(tests, struct {
			args   []string
			reason string
			status float64
		}{[]string{"prompts", "show", "--bogus", "--json=" + v}, "unknown flag: --bogus", 0})
	}
	for _, tt := range tests {
		args := tt.args
		if !strings.HasPrefix(args[len(args)-1], "--json=") {
			args = append(args, "--json")
		}
		out, errOut, code := run(args...)
		if code != 1 || errOut != "" {
			t.Errorf("%v --json: exit %d, stderr %q", tt.args, code, errOut)
		}
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(out))
		if err := dec.Decode(&m); err != nil || dec.More() {
			t.Errorf("%v --json: stdout is not one JSON object: %q", tt.args, out)
			continue
		}
		e, _ := m["error"].(string)
		if m["success"] != false || !strings.Contains(e, tt.reason) {
			t.Errorf("%v --json: %v", tt.args, m)
		}
		if st, _ := m["status"].(float64); st != tt.status {
			t.Errorf("%v --json: status %v, want %v", tt.args, m["status"], tt.status)
		}
		if strings.HasPrefix(tt.args[len(tt.args)-1], "--json=") {
			continue
		}
		out, errOut, code = run(tt.args...)
		if code != 1 || out != "" || !strings.Contains(errOut, tt.reason) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", tt.args, code, out, errOut)
		}
	}
	// A false value, or a --json after "--" (an argument, not the flag),
	// keeps the text line.
	for _, args := range [][]string{
		{"prompts", "show", "--bogus", "--json=0"},
		{"prompts", "show", "--bogus", "--json=false"},
		{"prompts", "show", "--bogus", "--json", "--json=false"},
		{"prompts", "show", "--bogus", "--", "--json"},
	} {
		out, errOut, code := run(args...)
		if code != 1 || out != "" || !strings.Contains(errOut, "unknown flag: --bogus") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	// ask prints its own JSON error object; it now also exits 1, with no
	// second object.
	// investigate prints its own pre-flight JSON (the stub has no /health)
	// and exits 1.
	for _, args := range [][]string{{"investigate", "my-repo", "--json"}} {
		out, _, code := run(args...)
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(out))
		if err := dec.Decode(&m); err != nil || dec.More() || m["error"] != "pre-flight failed" || code != 1 {
			t.Errorf("%v: exit %d, stdout %q", args, code, out)
		}
	}
	// (PATH has no "ask" program, so plain ask asks the API.)
	extraEnv = []string{"PATH=" + t.TempDir()}
	// The stub's POST /ask answers 200 {"success":false}; /ask/arch is a 404.
	for _, c := range []struct {
		args   []string
		reason string
	}{
		{[]string{"ask", "--arch", "q", "--json"}, "ask failed"},
		{[]string{"ask", "q", "--json"}, "No model configured"},
		{[]string{"ask", "boom", "--json"}, "ask failed"},
	} {
		args := c.args
		out, errOut, code := run(args...)
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(out))
		if err := dec.Decode(&m); err != nil || dec.More() || m["success"] != false || code != 1 || !strings.Contains(errOut, c.reason) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

// A command that already printed its own JSON gets no second object.
func TestPrintErrorAfterOwnJSON(t *testing.T) {
	old := flagJSON
	flagJSON, output.JSONWritten = true, true
	defer func() { flagJSON, output.JSONWritten = old, false }()
	output.InitFormatter(false)
	out, errOut, _ := captureStd(t, func() { printError(os.ErrNotExist) })
	if out != "" || !strings.Contains(errOut, "file does not exist") {
		t.Errorf("stdout %q, stderr %q", out, errOut)
	}
}

func captureStd(t *testing.T, f func()) (string, string, error) {
	t.Helper()
	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() {
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		done <- b.String()
	}()
	errOut := captureStderr(t, f)
	w.Close()
	os.Stdout = oldOut
	return <-done, errOut, nil
}
