package bootstrap

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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

// A service that hangs gets SIGKILL, and so does the command it runs.
func TestStopKillsAServiceThatHangs(t *testing.T) {
	old := workerTime
	workerTime = 2 * time.Second
	t.Cleanup(func() { workerTime = old })
	for service, program := range map[string]string{"worker": "python", "api": "node"} {
		t.Run(service, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), program)
			if err := os.WriteFile(path, []byte("#!/bin/sh\ntrap '' TERM\nwhile :; do sleep 0.1; done\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(path)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			go func() { _ = cmd.Wait(); close(ended) }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
			time.Sleep(200 * time.Millisecond) // the script sets its trap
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
			if want := map[string]int{"worker": 1, "api": 0}[service]; said != want {
				t.Errorf("said it waits %d times, want %d", said, want)
			}
		})
	}
}
