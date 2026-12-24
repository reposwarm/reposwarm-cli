package bootstrap

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// PortInUse tells whether a program listens on a port that the stack needs at
// the host address. A program that is only connected to such a port somewhere
// does not count. Tests replace it, so no test depends on the host's ports.
var PortInUse = func(host, port string) bool {
	l, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err == nil {
		l.Close()
	} else if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	// macOS allows the listen above next to a program on all addresses, and
	// "localhost" can mean ::1. Ask whether somebody answers there.
	for _, local := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(local, port), time.Second)
		if err == nil {
			conn.Close()
			return true
		}
	}
	return false
}

// checkPortsFree stops the stack in installDir, which holds the ports of a
// running install, and then returns an error when another program listens on a
// port of the new stack. It kills nothing and writes nothing; on an error the
// services it stopped run again.
func checkPortsFree(installDir string, cfg *Config, printer Printer) error {
	bind, err := checkStackSettings(cfg)
	if err != nil {
		return nil // setupDocker reports it
	}
	printer.Section("Checking ports")
	startAgain := stopOwnStack(filepath.Join(installDir, ComposeSubDir), printer)

	// What docker-compose.yml publishes; only the API and UI ports can change.
	ports := []struct{ name, host, port string }{
		{"API server", bind, cfg.APIPort},
		{"web UI", bind, cfg.UIPort},
		{"Temporal", internalBind, "7233"},
		{"Temporal UI", internalBind, "8233"},
		{"DynamoDB Local", internalBind, "8000"},
		{"PostgreSQL", internalBind, "5432"},
	}
	var taken []string
	for _, p := range ports {
		if PortInUse(p.host, p.port) {
			taken = append(taken, fmt.Sprintf("  port %s (%s): %s", p.port, p.name, portHolder(p.port)))
		}
	}
	if len(taken) == 0 {
		printer.Success("All ports are free")
		return nil
	}
	startAgain()
	return fmt.Errorf(`RepoSwarm needs ports that other programs use:
%s
Nothing was changed. Stop these programs, then run this command again.
  An old RepoSwarm install from source: reposwarm stop
  Another port for the API or the web UI: reposwarm config set apiPort <port> (or uiPort)`, strings.Join(taken, "\n"))
}

// stopOwnStack stops the containers of the compose file in composeDir, if
// there is one. The returned function starts the same services again.
func stopOwnStack(composeDir string, printer Printer) (startAgain func()) {
	if _, err := os.Stat(filepath.Join(composeDir, "docker-compose.yml")); err != nil {
		return func() {}
	}
	compose := func(args ...string) string {
		cmd := exec.Command("docker", append([]string{"compose"}, args...)...)
		cmd.Dir = composeDir
		out, _ := cmd.Output() // a stack that did not stop shows up as a taken port
		return string(out)
	}
	running := strings.Fields(compose("ps", "--services", "--status", "running"))
	printer.Info("Stopping existing containers...")
	compose("stop")
	printer.Success("Existing containers stopped")
	return func() {
		if len(running) > 0 {
			compose(append([]string{"start"}, running...)...)
		}
	}
}

// portHolder names what listens on port. Docker is asked first: its proxy
// belongs to root, so lsof does not show it to a normal user.
func portHolder(port string) string {
	out, _ := exec.Command("docker", "ps", "--filter", "publish="+port, "--format", "{{.Names}}").Output()
	if name, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n"); name != "" {
		return fmt.Sprintf("Docker container %s (docker stop %s)", name, name)
	}
	out, _ = exec.Command("lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-Fpc").Output()
	pid := ""
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "p") {
			pid = line[1:]
		} else if strings.HasPrefix(line, "c") {
			return fmt.Sprintf("%s (PID %s)", line[1:], pid)
		}
	}
	return "a program that could not be named (lsof is missing, or it runs as another user)"
}
