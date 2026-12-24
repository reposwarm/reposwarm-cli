package bootstrap

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func listen(t *testing.T, addr string) (net.Listener, string) {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	t.Cleanup(func() { l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return l, port
}

func TestPortInUseSeesEveryListener(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "0.0.0.0:0", "[::]:0", "[::1]:0"} {
		t.Run(addr, func(t *testing.T) {
			l, port := listen(t, addr)
			if !PortInUse("127.0.0.1", port) {
				t.Error("a listener was not seen")
			}
			l.Close()
			if PortInUse("127.0.0.1", port) {
				t.Error("the port is still in use after the listener ended")
			}
		})
	}
}

// A browser tab that is connected to port 3000 does not take the port.
func TestPortInUseIgnoresAConnectedProgram(t *testing.T) {
	l, port := listen(t, "127.0.0.1:0")
	client, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	l.Close()

	if PortInUse("127.0.0.1", port) {
		t.Error("a program that is only connected counts as taking the port")
	}
}

func TestPortHolder(t *testing.T) {
	const (
		noDocker = "exit 0"
		proxy    = "echo my-web"
	)
	tests := []struct{ name, docker, lsof, want string }{
		{"a program", noDocker, `printf 'p77\ncnode\nf12\n'`, "node (PID 77)"},
		{"Docker's proxy, which lsof does not show", proxy, "exit 1", "Docker container my-web"},
		{"no lsof", noDocker, "", "could not be named"},
		{"no lsof, no docker", "", "", "could not be named"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			for name, body := range map[string]string{"docker": tc.docker, "lsof": tc.lsof} {
				if body == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if got := portHolder("3000"); !strings.Contains(got, tc.want) {
				t.Errorf("portHolder = %q, want %q in it", got, tc.want)
			}
		})
	}
}
