package bootstrap

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
)

// changing is held while one step changes what runs. A broken-off command takes it
// and keeps it, so it ends between two steps: no service is left without its
// .pid file, and no further one is started or stopped.
var changing sync.Mutex

// toldToEnd has the processes that got a signal from this command.
var toldToEnd = map[int]bool{}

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

// WhatRuns tells which of the services run, for a person who broke a command off.
func WhatRuns(installDir string, services []string, cfg *Config) string {
	var b strings.Builder
	b.WriteString("\n  Broken off. Now:\n")
	for _, service := range services {
		status, err := LocalServiceStatus(installDir, service, cfg)
		switch {
		case err != nil: // worker-2 has no process of its own
		case !status.Running:
			fmt.Fprintf(&b, "    %s: does not run\n", service)
		case toldToEnd[status.PID]:
			fmt.Fprintf(&b, "    %s: runs (PID %d), but was told to end and will not be started again\n", service, status.PID)
		case status.PID == 0:
			fmt.Fprintf(&b, "    %s: runs\n", service)
		default:
			fmt.Fprintf(&b, "    %s: runs (PID %d)\n", service, status.PID)
		}
	}
	return b.String()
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
	os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", cmd.Process.Pid)), 0644)
	return nil
}
