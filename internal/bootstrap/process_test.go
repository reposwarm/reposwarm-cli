package bootstrap

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The first look comes at once, not after a wait: each start would take it.
func TestWaitForHTTPLooksAtOnce(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	if err := waitForHTTP(server.URL, time.Second); err != nil {
		t.Error(err)
	}
}

// A service that hangs gets SIGKILL, and so does the command it runs, also one
// that it starts when it is told to end.
func TestStopKillsAServiceThatHangs(t *testing.T) {
	old := workerTime
	workerTime = 2 * time.Second
	t.Cleanup(func() { workerTime = old })
	const runs = "while :; do sleep 0.1; done"
	hangs := "trap '' TERM; " + runs
	startsAChild := `trap 'sleep 1; sh -c "trap \"\" TERM; ` + runs + `" & echo $! > "$0.child"' TERM; ` + runs
	for name, tt := range map[string]struct{ service, program, script string }{
		"worker":                     {"worker", "python", hangs},
		"worker that starts a child": {"worker", "python", startsAChild},
		"api":                        {"api", "node", hangs},
	} {
		service, program := tt.service, tt.program
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), program)
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tt.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(path)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			go func() { _ = cmd.Wait(); close(ended) }()
			t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-ended })
			time.Sleep(200 * time.Millisecond) // the script sets its trap
			// Each waits more than 10 seconds. Not before the start: a program that
			// was just written does not start while another test starts one.
			t.Parallel()
			table, err := processTable()
			if err != nil {
				t.Fatal(err)
			}

			p := &ServiceProcess{table[cmd.Process.Pid], service, true}
			said := 0
			if err := p.Stop(func(string) { said++ }); err != nil {
				t.Error(err)
			}

			select {
			case <-ended:
			case <-time.After(time.Second):
				t.Error("it still runs")
			}
			child, err := os.ReadFile(path + ".child")
			if started := err == nil; started != (tt.script == startsAChild) {
				t.Errorf("started a child = %v", started)
			}
			table, err = processTable()
			if err != nil {
				t.Fatal(err)
			}
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(child))); table[pid].pid != 0 {
				t.Errorf("its child still runs: %s", table[pid])
			}
			if want := map[string]int{"worker": 1, "api": 0}[service]; said != want {
				t.Errorf("said it waits %d times, want %d", said, want)
			}
		})
	}
}
