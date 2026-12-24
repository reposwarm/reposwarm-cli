package commands

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// An install from source: `start api` starts npm and waits until the API answers.
func TestStartAPILocallyEndsWell(t *testing.T) {
	s := newSandbox(t)
	s.clone(".reposwarm", "api", "https://github.com/reposwarm/reposwarm-api.git")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().(*net.TCPAddr)
	l.Close()
	s.write(".reposwarm", "config.json", fmt.Sprintf(`{"apiPort":%q}`, strconv.Itoa(addr.Port)))
	if err := os.WriteFile(filepath.Join(s.path, "npm"), []byte("#!/bin/sh\n: > ../../npm-ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The API of this test: it listens once npm was called.
	api := &http.Server{Addr: addr.String(), Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":{"status":"healthy"}}`)
	})}
	t.Cleanup(func() { api.Close() })
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(s.home, "npm-ran")); err == nil {
				_ = api.ListenAndServe()
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()

	out := s.run("", nil, "start", "api")

	if strings.Contains(out, "panic") || strings.Contains(out, "exit status") || !strings.Contains(out, "api started") {
		t.Errorf("output:\n%s", out)
	}
}
