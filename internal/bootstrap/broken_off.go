package bootstrap

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// changing is held while one step changes what runs. A broken-off command takes it
// and keeps it, so it ends between two steps: no service is left without its
// .pid file, and no further one is started or stopped.
var changing sync.Mutex

// toldToEnd has the services that this command told to end.
var toldToEnd = map[string]bool{}

// ToldToEnd notes that a service is told to end, by docker or the API.
func ToldToEnd(service string, told bool) {
	changing.Lock()
	defer changing.Unlock()
	toldToEnd[service] = told
}

// goOn returns unless this command was broken off.
func goOn() {
	changing.Lock()
	changing.Unlock()
}

// WhenBrokenOff calls say when a signal, such as Ctrl-C or a closed terminal,
// ends this command. A second signal ends it at once. After done the signals
// work as usual.
func WhenBrokenOff(say func()) (done func()) {
	signals := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) { // nohup ignores SIGHUP, for the services too
			signal.Notify(signals, sig)
		}
	}
	finished := make(chan struct{})
	go func() {
		select {
		case <-finished:
		case sig := <-signals:
			changing.Lock()
			signal.Stop(signals)
			say()
			_ = syscall.Kill(os.Getpid(), sig.(syscall.Signal)) // a script that runs us sees the signal
		}
	}()
	return func() {
		changing.Lock()
		defer changing.Unlock()
		signal.Stop(signals)
		close(finished)
	}
}

// SayWhatRuns tells which of the services run, for a person who broke a command
// off. Temporal is last: docker can take its time, or hang.
func SayWhatRuns(w io.Writer, installDir string, services []string, cfg *Config) {
	fmt.Fprint(w, "\n  Broken off. Now:\n")
	for _, service := range services {
		if service != "temporal" {
			status, err := LocalServiceStatus(installDir, service, cfg)
			if err == nil { // worker-2 has no process of its own
				fmt.Fprintf(w, "    %s: %s\n", service, status.words())
			}
		}
	}
	if !slices.Contains(services, "temporal") {
		return
	}
	words := make(chan string, 1)
	go func() {
		status, _ := LocalServiceStatus(installDir, "temporal", cfg)
		words <- status.words()
	}()
	select {
	case text := <-words:
		fmt.Fprintf(w, "    temporal: %s\n", text)
	case <-time.After(3 * time.Second):
		fmt.Fprintln(w, "    temporal: not known, docker does not answer")
	}
}

func (s *ServiceStatus) words() string {
	if !s.Running {
		return "does not run"
	}
	text := "runs"
	if s.PID != 0 {
		text = fmt.Sprintf("runs (PID %d)", s.PID)
	}
	if toldToEnd[s.Name] {
		text += ", but was told to end and will not be started again"
	}
	return text
}

// launch starts a service and writes its .pid file. The service gets a process
// group of its own: a Ctrl-C in this terminal ends this command only.
func launch(cmd *exec.Cmd, pidFile string) error {
	changing.Lock()
	defer changing.Unlock()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	delete(toldToEnd, strings.TrimSuffix(filepath.Base(pidFile), ".pid"))
	os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", cmd.Process.Pid)), 0644)
	return nil
}
