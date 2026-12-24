package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SourceServices are the services that the first releases ran as processes on
// the host, each in its own folder with a .pid file. Docker runs them now.
var SourceServices = []string{"api", "worker", "ui"}

// serviceCommand is what the command of each service looks like.
var serviceCommand = map[string]*regexp.Regexp{
	"api":    regexp.MustCompile(`\b(npm|node)\b`),
	"ui":     regexp.MustCompile(`\b(npm|node|next)\b`),
	"worker": regexp.MustCompile(`(?i)python`),
}

// nodeChild is what npm and node start for the api and the ui. The error page
// of next dev also starts the user's editor, which must live on.
var nodeChild = regexp.MustCompile(`^(\S*/)?(npm|node|next\S*|sh -c)( |$)`)

// process is one row of the process table.
type process struct {
	pid, ppid int
	group     int // what one command started; a program with its own terminal or life has its own
	started   time.Time
	args      string
}

// ServiceProcess is the live process that has the number in a .pid file.
type ServiceProcess struct {
	process
	Service string
	Ours    bool // false: another program, or it cannot be told
}

// command is the command of the process, cut to a length that a person reads.
func (p process) command() string {
	args := []rune(p.args)
	if len(args) > 80 {
		args = append(args[:80], '…')
	}
	return string(args)
}

// String names the process for a person: number and command.
func (p process) String() string {
	if p.args == "" {
		return fmt.Sprintf("process %d", p.pid)
	}
	return fmt.Sprintf("process %d (%s)", p.pid, p.command())
}

// LeftAlone says that a process was not stopped, and how to stop it.
func (p ServiceProcess) LeftAlone() string {
	return fmt.Sprintf("%s has the number in %s.pid but cannot be told to be RepoSwarm's %s, so it is left alone. If it is yours to stop: kill %d",
		p.process, p.Service, p.Service, p.pid)
}

// processTable returns the live processes by number.
func processTable() (map[int]process, error) {
	cmd := exec.Command("ps", "-A", "-ww", "-o", "pid=,ppid=,pgid=,stat=,lstart=,args=")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	table := map[int]process{}
	for _, line := range strings.Split(string(out), "\n") {
		// 12 1 12 Ss Thu Dec 24 08:57:00 2026 npm start
		f := strings.Fields(line)
		if len(f) < 9 || strings.HasPrefix(f[3], "Z") { // Z: ended, not yet collected
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		group, _ := strconv.Atoi(f[2])
		started, err := time.Parse("Jan 2 15:04:05 2006", strings.Join(f[5:9], " "))
		if err != nil {
			return nil, fmt.Errorf("listing processes: %w", err)
		}
		table[pid] = process{pid, ppid, group, started, strings.Join(f[9:], " ")}
	}
	return table, nil
}

// workingDir returns the folder a process runs in, or "" when it cannot be read.
func workingDir(pid int) string {
	if runtime.GOOS == "linux" {
		dir, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
		return dir
	}
	out, _ := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n") {
			return line[1:]
		}
	}
	return ""
}

// listensOn tells whether a process of this user listens on a TCP port.
func (p process) listensOn(port string) bool {
	if runtime.GOOS != "linux" {
		out, _ := exec.Command("lsof", "-a", "-nP", "-p", strconv.Itoa(p.pid), "-iTCP:"+port, "-sTCP:LISTEN", "-t").Output()
		return len(out) > 0
	}
	// lsof on Linux does not see a process with a name like "next-server (v16".
	number, _ := strconv.Atoi(port)
	sockets := map[string]bool{}
	for _, table := range []string{"tcp", "tcp6"} {
		data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", p.pid, table))
		for _, line := range strings.Split(string(data), "\n") {
			// 0: 0100007F:0BB8 00000000:0000 0A ... inode; 0A is LISTEN
			f := strings.Fields(line)
			if len(f) > 9 && f[3] == "0A" && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", number)) {
				sockets["socket:["+f[9]+"]"] = true
			}
		}
	}
	dir := fmt.Sprintf("/proc/%d/fd", p.pid)
	return slices.ContainsFunc(names(dir), func(fd string) bool {
		target, _ := os.Readlink(filepath.Join(dir, fd))
		return sockets[target]
	})
}

// ownPortHolder returns our own service that listens on a port, or nil.
func ownPortHolder(installDir, port string, cfg *Config) *ServiceProcess {
	for _, service := range SourceServices {
		p := FindService(installDir, service, cfg)
		if p == nil || !p.Ours {
			continue
		}
		tree := map[int]process{p.pid: p.process}
		_ = refresh(tree, service)
		for _, q := range tree {
			if q.listensOn(port) {
				return p
			}
		}
	}
	return nil
}

// runsIn tells whether a process looks like the service and runs in its folder.
func (p process) runsIn(installDir, service string) bool {
	if !serviceCommand[service].MatchString(p.args) {
		return false
	}
	dir, err := os.Stat(workingDir(p.pid))
	own, ownErr := os.Stat(filepath.Join(installDir, service))
	return err == nil && ownErr == nil && os.SameFile(dir, own)
}

// FindService returns the live process that has the number in the service's
// .pid file, or nil. The system gives the number of an ended process to
// another program later, so the process is ours only when it looks like the
// service, runs in its folder and began before the file was written, and the
// folder has RepoSwarm's code.
func FindService(installDir, service string, cfg *Config) *ServiceProcess {
	path := filepath.Join(installDir, service, service+".pid")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return nil
	}
	table, err := processTable()
	if err != nil {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return nil
		}
		return &ServiceProcess{process{pid: pid}, service, false}
	}
	p, live := table[pid]
	if !live {
		return nil
	}
	info, err := os.Stat(path)
	// A minute of slack: the clock can have been corrected since.
	ours := err == nil && p.started.Before(info.ModTime().Add(time.Minute)) && p.runsIn(installDir, service) &&
		isServiceFolder(filepath.Join(installDir, service), cfg)
	return &ServiceProcess{p, service, ours}
}

// workerTime is how long the worker gets to end. After SIGTERM it finishes the
// work it has or reports it as failed, which takes it up to 120 seconds
// (shutdown_grace_seconds in investigate_worker.py). Work that is cut off is
// tried again only after its timeout, up to 15 minutes later.
var workerTime = 2 * time.Minute

// stopStep is one try to end a service.
type stopStep struct {
	signal   syscall.Signal
	wait     time.Duration
	mainOnly bool // leave what the process started alone, while it runs
}

// Stop ends the process and what it started in its process group: first with SIGTERM, and
// with SIGKILL when it hangs. A child with its own group lives on: the API
// starts the worker and the UI that way, and a terminal has one too. Stop
// refuses a process that is not ours. say gets a line for the person when the
// worker takes its time.
func (p *ServiceProcess) Stop(say func(string)) error {
	if !p.Ours {
		return errors.New(p.LeftAlone())
	}
	// npm does not always pass a signal on, so each process gets its own.
	steps := []stopStep{{syscall.SIGTERM, 10 * time.Second, false}, {syscall.SIGKILL, 3 * time.Second, false}}
	if p.Service == "worker" { // it still needs the commands that it runs
		steps = append([]stopStep{{syscall.SIGTERM, workerTime, true}}, steps...)
	}
	tree := map[int]process{p.pid: p.process}
	for _, step := range steps {
		signaled := map[int]bool{}
		said := false
		for begin := time.Now(); time.Since(begin) < step.wait; time.Sleep(100 * time.Millisecond) {
			if err := refresh(tree, p.Service); err != nil {
				return err
			}
			if len(tree) == 0 {
				return nil
			}
			if _, runs := tree[p.pid]; step.mainOnly && !runs {
				break
			}
			changing.Lock()
			toldToEnd[p.Service] = true
			for pid := range tree {
				if !signaled[pid] && (pid == p.pid || !step.mainOnly) { // once each: a second SIGTERM can cut a clean end short
					_ = syscall.Kill(pid, step.signal)
					signaled[pid] = true
				}
			}
			changing.Unlock()
			if step.mainOnly && !said && time.Since(begin) > time.Second {
				say(fmt.Sprintf("The worker (PID %d) can finish the work it has. Waiting up to %.0f seconds for it...", p.pid, workerTime.Seconds()))
				said = true
			}
		}
	}
	for _, q := range tree {
		return fmt.Errorf("the %s did not stop: %s. Stop it with: kill -9 %d", p.Service, q, q.pid)
	}
	return nil
}

// refresh drops the processes that ended from the tree and adds what the
// others started since. The start time tells a process from a later one with
// the same number; it moves a little when the clock is corrected.
func refresh(tree map[int]process, service string) error {
	table, err := processTable()
	if err != nil {
		return err
	}
	for pid, p := range tree {
		if now, ok := table[pid]; !ok || now.started.Sub(p.started).Abs() > 5*time.Second {
			delete(tree, pid)
		}
	}
	// This command can run in a shell or an agent that the service started.
	callers := map[int]bool{}
	for p, ok := table[os.Getpid()]; ok && !callers[p.pid]; p, ok = table[p.ppid] {
		callers[p.pid] = true
	}
	for grown := true; grown; {
		grown = false
		for pid, p := range table {
			parent, ok := tree[p.ppid]
			_, known := tree[pid]
			if ok && !known && p.group == parent.group && !callers[pid] && (service == "worker" || nodeChild.MatchString(p.args)) {
				tree[pid] = p
				grown = true
			}
		}
	}
	return nil
}

// strays returns the processes that look like the service and run in its
// folder but are not in its .pid file: an earlier stop can have left them, or a
// person started them by hand.
func strays(installDir, service string, cfg *Config) []process {
	table, err := processTable()
	if err != nil {
		return nil
	}
	started := FindService(installDir, service, cfg)
	var found []process
	for _, p := range table {
		// Its children have its folder too.
		inTree := false
		for q, ok := p, started != nil; ok && !inTree && q.pid > 1; q, ok = table[q.ppid] {
			inTree = q.pid == started.pid
		}
		if !inTree && p.runsIn(installDir, service) {
			found = append(found, p)
		}
	}
	slices.SortFunc(found, func(a, b process) int { return a.pid - b.pid })
	return found
}

// Strays names the strays of a service. They are for the person to stop.
func Strays(installDir, service string, cfg *Config) []string {
	var lines []string
	for _, p := range strays(installDir, service, cfg) {
		lines = append(lines, fmt.Sprintf("%s runs in %s but was not started by reposwarm, or was left by an earlier stop. If it is yours to stop: kill %d",
			p, filepath.Join(installDir, service), p.pid))
	}
	return lines
}
