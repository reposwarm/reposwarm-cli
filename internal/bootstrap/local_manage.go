package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// ServiceStatus holds runtime info about a locally managed service.
type ServiceStatus struct {
	Name    string `json:"name"`
	Running bool   `json:"running"`
	PID     int    `json:"pid,omitempty"`
	Port    string `json:"port,omitempty"`
}

// serviceInfo maps service names to their subdirectory, start command, and port config key.
type serviceInfo struct {
	Dir      string   // subdirectory under install dir
	PIDFile  string   // PID file name
	Port     func(*Config) string
}

var serviceMap = map[string]serviceInfo{
	"api":      {Dir: "api", PIDFile: "api.pid", Port: func(c *Config) string { return c.APIPort }},
	"worker":   {Dir: "worker", PIDFile: "worker.pid", Port: func(c *Config) string { return "" }},
	"ui":       {Dir: "ui", PIDFile: "ui.pid", Port: func(c *Config) string { return c.UIPort }},
	"temporal": {Dir: "temporal", PIDFile: "", Port: func(c *Config) string { return c.TemporalPort }},
}

// serviceRepoURL returns the git clone URL for a service, or "" if unknown.
func serviceRepoURL(service string, cfg *Config) string {
	switch service {
	case "api":
		if cfg.APIRepoURL != "" {
			return cfg.APIRepoURL
		}
		return "https://github.com/reposwarm/reposwarm-api.git"
	case "worker":
		if cfg.WorkerRepoURL != "" {
			return cfg.WorkerRepoURL
		}
		return "https://github.com/reposwarm/reposwarm.git"
	case "ui":
		if cfg.UIRepoURL != "" {
			return cfg.UIRepoURL
		}
		return "https://github.com/reposwarm/reposwarm-ui.git"
	default:
		return ""
	}
}

// IsLocalInstall checks whether a local installation exists at the given directory.
func IsLocalInstall(installDir string) bool {
	// Check if at least the api or worker subdirectory exists
	for _, sub := range []string{"api", "worker"} {
		if _, err := os.Stat(filepath.Join(installDir, sub)); err == nil {
			return true
		}
	}
	return false
}

// LocalServiceStatus returns the status of a locally installed service.
func LocalServiceStatus(installDir string, service string, cfg *Config) (*ServiceStatus, error) {
	info, ok := serviceMap[service]
	if !ok {
		return nil, fmt.Errorf("unknown service: %s", service)
	}

	status := &ServiceStatus{Name: service}
	if info.Port != nil {
		status.Port = info.Port(cfg)
	}

	if service == "temporal" {
		// Check docker compose
		// Only the temporal service: in a Docker install the same compose
		// project also runs api, worker and ui.
		out, err := DockerCombined(filepath.Join(installDir, ComposeSubDir), "compose", "ps", "--format", "{{.State}}", "temporal")
		if err == nil && strings.Contains(string(out), "running") {
			status.Running = true
		}
		return status, nil
	}

	// A process in the service's folder can be ours although it looks younger
	// than its .pid file (the clock was changed), and without a command ps
	// failed. Nothing is stopped here: a start says that the service runs.
	if p := FindService(installDir, service, cfg); p != nil && p.canBeOurs(installDir) {
		status.Running = true
		status.PID = p.pid
	}
	return status, nil
}

// canBeOurs tells whether the process in the .pid file can be the service,
// although it is not sure. Without a command ps failed.
func (p *ServiceProcess) canBeOurs(installDir string) bool {
	return p.Ours || p.args == "" || p.runsIn(installDir, p.Service)
}

// DockerCombined runs one docker command in dir and returns its combined
// output. Tests replace it, so no test starts docker.
var DockerCombined = func(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("docker", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	// A Ctrl-C ends docker too, sometimes before this program sees it.
	if code := cmd.ProcessState.ExitCode(); cmd.ProcessState != nil && (code == -1 || code == 130) {
		time.Sleep(time.Second)
	}
	return out, err
}

// checkPortFree returns an error that names the program on a port the service
// needs. It stops nothing: the program can be the user's.
func checkPortFree(installDir, service, port string, cfg *Config) error {
	if !PortInUse("0.0.0.0", port) {
		return nil
	}
	// Earlier releases started the UI without a port: it took the API's.
	if p := ownPortHolder(installDir, port, cfg); p != nil && serviceMap[p.Service].Port(cfg) == port {
		return fmt.Errorf("port %s is set for both the %s and the %s, so the %s was not started\n  Choose another port for one of them: reposwarm config set %sPort <port>", port, p.Service, service, service, service)
	} else if p != nil {
		return fmt.Errorf("port %s is in use by RepoSwarm's own %s (PID %d), so the %s was not started\n  Run: reposwarm stop %s, then reposwarm start %s, then reposwarm start %s", port, p.Service, p.pid, service, p.Service, service, p.Service)
	}
	return fmt.Errorf("port %s is in use by %s, so the %s was not started\n  If that program is yours to stop: kill <PID>. Or choose another port with 'reposwarm config set', then start again", port, portHolder(port), service)
}

var workerModule = regexp.MustCompile(`-m (src\.worker|worker\.main)\b`)

// isOurStack tells whether the compose file is ours. Next to a clone of our
// code one with Temporal in it is, also when the user edited it.
func isOurStack(installDir string, cfg *Config) bool {
	if IsOurInstall(installDir) {
		return true
	}
	services, _, _ := ownServices(filepath.Join(installDir, ComposeSubDir))
	return slices.Contains(services, "temporal") && IsInstallFolder(installDir, cfg)
}

// lockService keeps a second command from starting the same service: two
// restarts would wait for one worker to end and then each start a new one. The
// lock is on the service's folder, so it leaves no file.
func lockService(installDir, service string) (release func(), err error) {
	dir, err := os.Open(filepath.Join(installDir, service))
	if err != nil {
		return func() {}, nil // no folder yet: the start clones it or says so
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		dir.Close()
		return nil, fmt.Errorf("another reposwarm command is starting or restarting the %s; wait until it is done", service)
	}
	return func() { dir.Close() }, nil
}

// LocalStart starts a service locally by spawning the process directly.
// This is the fallback when the API server is unreachable.
func LocalStart(installDir string, service string, cfg *Config) error {
	release, err := lockService(installDir, service)
	if err != nil {
		return err
	}
	defer release()
	return start(installDir, service, cfg)
}

func start(installDir string, service string, cfg *Config) error {
	info, ok := serviceMap[service]
	if !ok {
		return fmt.Errorf("unknown service: %s", service)
	}

	svcDir := filepath.Join(installDir, info.Dir)
	if RunsInDocker(installDir, service, cfg) {
		return startContainer(installDir, service, cfg)
	}
	if _, err := os.Stat(svcDir); os.IsNotExist(err) {
		// Try to auto-clone the missing service
		repoURL := serviceRepoURL(service, cfg)
		if repoURL != "" {
			fmt.Printf("  ℹ %s not found, cloning from %s...\n", service, repoURL)
			os.MkdirAll(installDir, 0755)
			cloneCmd := exec.Command("git", "clone", repoURL, info.Dir)
			cloneCmd.Dir = installDir
			if out, err := cloneCmd.CombinedOutput(); err != nil {
				return fmt.Errorf("auto-clone failed: %w\n%s\nRun 'reposwarm new --local' to set up manually", err, string(out))
			}
			// Run npm install for Node.js services
			if service == "api" || service == "ui" {
				fmt.Printf("  ℹ Installing %s dependencies...\n", service)
				npmCmd := exec.Command("npm", "install")
				npmCmd.Dir = svcDir
				if out, err := npmCmd.CombinedOutput(); err != nil {
					return fmt.Errorf("npm install failed: %w\n%s", err, string(out))
				}
				// Build for API
				if service == "api" {
					fmt.Printf("  ℹ Building %s...\n", service)
					buildCmd := exec.Command("npm", "run", "build")
					buildCmd.Dir = svcDir
					if out, err := buildCmd.CombinedOutput(); err != nil {
						return fmt.Errorf("npm build failed: %w\n%s", err, string(out))
					}
				}
			}
		} else {
			return fmt.Errorf("%s directory not found at %s (run 'reposwarm new --local' first)", service, svcDir)
		}
	}

	// Check if already running
	status, _ := LocalServiceStatus(installDir, service, cfg)
	if status != nil && status.Running {
		if status.PID == 0 {
			return fmt.Errorf("%s is already running", service)
		}
		return fmt.Errorf("%s is already running (PID %d)", service, status.PID)
	}

	if service != "temporal" && !isServiceFolder(svcDir, cfg) {
		return fmt.Errorf("%s is not a clone of RepoSwarm's %s, so nothing was started. If it is, name its git URL first: reposwarm config set %sRepoUrl <url>", svcDir, service, service)
	}
	if err := noOtherWorker(installDir, service, cfg); err != nil {
		return err
	}

	switch service {
	case "temporal":
		return localStartTemporal(installDir, cfg)
	case "api":
		return localStartAPI(installDir, cfg)
	case "worker":
		return localStartWorker(installDir, cfg)
	case "ui":
		return localStartUI(installDir, cfg)
	default:
		return fmt.Errorf("don't know how to start %s locally", service)
	}
}

// otherWorkers returns the workers on the host that are not in the .pid file.
// The api and the ui have a port to tell.
func otherWorkers(installDir, service string, cfg *Config) []process {
	if service != "worker" {
		return nil
	}
	return slices.DeleteFunc(strays(installDir, service, cfg), func(p process) bool { return !workerModule.MatchString(p.args) })
}

func noOtherWorker(installDir, service string, cfg *Config) error {
	for _, p := range otherWorkers(installDir, service, cfg) {
		return fmt.Errorf("the worker was not started, one runs already: %s. If it is yours to stop: kill %d", p, p.pid)
	}
	return nil
}

// ErrNotRunning is the error of a stop that found nothing to stop.
var ErrNotRunning = errors.New("is not running")

// LocalStop stops a locally running service.
func LocalStop(installDir string, service string, cfg *Config) error {
	goOn()
	if service == "temporal" {
		composeDir := filepath.Join(installDir, ComposeSubDir)
		if !IsDockerInstall(installDir) {
			return fmt.Errorf("temporal %w here (no docker-compose.yml in %s)", ErrNotRunning, composeDir)
		}
		if !isOurStack(installDir, cfg) {
			return fmt.Errorf("no docker-compose.yml of RepoSwarm in %s; nothing was stopped", composeDir)
		}
		project, err := ownProject(composeDir)
		if err != nil {
			return err
		}
		services, _, err := ownServices(composeDir)
		if err != nil {
			return err
		}
		ToldToEnd(service, true)
		if out, err := composeOwn(composeDir, project, append([]string{"stop"}, services...)...); err != nil {
			return fmt.Errorf("docker compose stop failed: %w\n%s", err, out)
		}
		ToldToEnd(service, false)
		return nil
	}

	info, ok := serviceMap[service]
	if !ok {
		return fmt.Errorf("unknown service: %s", service)
	}

	pidPath := filepath.Join(installDir, info.Dir, info.PIDFile)
	p := FindService(installDir, service, cfg)
	if RunsInDocker(installDir, service, cfg) {
		err := stopContainer(installDir, service)
		// An earlier release could start the service on the host too.
		var left []string
		for _, q := range otherWorkers(installDir, service, cfg) {
			left = append(left, fmt.Sprintf("%s. If it is yours to stop: kill %d", q, q.pid))
		}
		if p != nil && p.Ours {
			if stopErr := p.Stop(sayOnStderr); stopErr != nil {
				left = append(left, stopErr.Error())
			} else {
				os.Remove(pidPath)
				if errors.Is(err, ErrNotRunning) {
					err = nil // the one on the host did
				}
			}
		} else if p != nil && p.canBeOurs(installDir) {
			left = append(left, p.LeftAlone())
		}
		if len(left) == 0 {
			return err
		}
		container := "its container does not run"
		if err != nil && !errors.Is(err, ErrNotRunning) {
			container = err.Error()
		}
		return fmt.Errorf("%s still runs outside Docker: %s; %s", service, strings.Join(left, "; "), container)
	}
	if p == nil {
		if strays := Strays(installDir, service, cfg); len(strays) > 0 {
			return fmt.Errorf("%s has no running process in its PID file, but %s", service, strings.Join(strays, "; "))
		}
		if _, err := os.Stat(pidPath); err != nil {
			return fmt.Errorf("%s %w (no PID file)", service, ErrNotRunning)
		}
		if dir := filepath.Dir(pidPath); !isServiceFolder(dir, cfg) {
			return fmt.Errorf("%s %w; %s is not a clone of RepoSwarm's %s and was left alone", service, ErrNotRunning, dir, service)
		}
		os.Remove(pidPath)
		return nil // it ended by itself
	}
	if err := p.Stop(sayOnStderr); err != nil {
		return err
	}
	os.Remove(pidPath)
	return nil
}

// sayOnStderr tells the person something: with --json only the result goes to stdout.
func sayOnStderr(line string) { fmt.Fprintf(os.Stderr, "  ℹ %s\n", line) }

// RunsFromSource tells whether a service is a process on the host. An old
// install from source has a compose file too, for Temporal only.
func RunsFromSource(installDir, service string) bool {
	if !slices.Contains(SourceServices, service) || !isDir(filepath.Join(installDir, service)) {
		return false
	}
	if !IsDockerInstall(installDir) {
		return true
	}
	inDocker, _, err := ownServices(filepath.Join(installDir, ComposeSubDir))
	return err == nil && !slices.Contains(inDocker, service)
}

// RunsInDocker tells whether a start and a stop of the service are for its
// container: our compose file has the service. A folder with the source can be
// left next to it.
func RunsInDocker(installDir, service string, cfg *Config) bool {
	if !slices.Contains(SourceServices, service) || !IsDockerInstall(installDir) || !isOurStack(installDir, cfg) {
		return false
	}
	services, _, err := ownServices(filepath.Join(installDir, ComposeSubDir))
	if err != nil { // start and stop report it, unless the service surely runs from source
		text, _ := os.ReadFile(filepath.Join(installDir, ComposeSubDir, "docker-compose.yml"))
		return !isDir(filepath.Join(installDir, service)) || strings.Contains(string(text), "ghcr.io/reposwarm/"+service+":")
	}
	return slices.Contains(services, service)
}

// containerState returns the state that docker gives a service, such as
// "running" or "restarting", or "" when it has no container or a stopped one.
func containerState(composeDir, project, service string) (string, error) {
	out, err := composeOwn(composeDir, project, "ps", "--format", "{{.State}}", service)
	if err != nil {
		return "", fmt.Errorf("docker compose ps failed: %w\n%s", err, out)
	}
	for _, line := range strings.Split(out, "\n") { // docker can print a warning too
		if state := strings.TrimSpace(line); slices.Contains([]string{"running", "restarting", "paused"}, state) {
			return state, nil
		}
	}
	return "", nil
}

// containerProject is ownProject, and an error when a compose file of the user
// names another project: restart and the install use that one.
func containerProject(composeDir string) (string, error) {
	project, err := ownProject(composeDir)
	if err != nil {
		return "", err
	}
	files := []string{"docker-compose.override.yml", "docker-compose.override.yaml"}
	if env, err := readEnvFile(filepath.Join(composeDir, ".env")); err == nil {
		if env.get("COMPOSE_PROJECT_NAME") != "" {
			return project, nil // it wins over the files
		}
		if named := env.get("COMPOSE_FILE"); named != "" {
			files = strings.Split(named, ":")
		}
	}
	for _, name := range files {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(composeDir, name)
		}
		data, _ := os.ReadFile(path)
		if m := composeNameLine.FindSubmatch(data); m != nil && string(m[1]) != project {
			return "", fmt.Errorf("%s names the Docker project %q, not %q, so nothing was started or stopped. Take the name out, or use docker compose in %s", name, m[1], project, composeDir)
		}
	}
	return project, nil
}

func startContainer(installDir, service string, cfg *Config) error {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	if _, _, err := ownServices(composeDir); err != nil {
		return err
	}
	project, err := containerProject(composeDir)
	if err != nil {
		return err
	}
	if p := FindService(installDir, service, cfg); p != nil && p.Ours {
		return fmt.Errorf("%s is already running (PID %d), not in Docker but from %s\n  Run: reposwarm stop %s, then reposwarm start %s", service, p.pid, filepath.Join(installDir, service), service, service)
	} else if p != nil && p.canBeOurs(installDir) {
		return fmt.Errorf("%s was not started: %s", service, p.LeftAlone())
	}
	state, err := containerState(composeDir, project, service)
	if err != nil {
		return err
	}
	if state == "running" {
		return fmt.Errorf("%s is already running", service)
	}
	if err := noOtherWorker(installDir, service, cfg); err != nil {
		return err
	}
	// No check of the port: docker reads it from temporal/.env, and names it when it is taken.
	release, err := beforeComposeUp(composeDir)
	if err != nil {
		return err
	}
	defer release()
	// Without -f: compose must also take the user's docker-compose.override.yml, or
	// COMPOSE_FILE in .env. With other files it makes the containers again that
	// this one needs, without the user's settings. COMPOSE_FILE in the shell stays
	// out: it is for another project, and its services would take the place of ours.
	if os.Getenv("COMPOSE_FILE") != "" {
		sayOnStderr("COMPOSE_FILE in the shell is not used. To use it for RepoSwarm, put it in " + filepath.Join(composeDir, ".env"))
		os.Unsetenv("COMPOSE_FILE")
	}
	if out, err := DockerCombined(composeDir, "compose", "-p", project, "up", "-d", service); err != nil {
		return fmt.Errorf("docker compose up failed: %w\n%s", err, string(out))
	}
	return nil
}

func stopContainer(installDir, service string) error {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	if _, _, err := ownServices(composeDir); err != nil {
		return err
	}
	project, err := containerProject(composeDir)
	if err != nil {
		return err
	}
	state, err := containerState(composeDir, project, service)
	if err != nil {
		return err
	}
	if state == "" {
		return fmt.Errorf("%s %w", service, ErrNotRunning)
	}
	if out, err := composeOwn(composeDir, project, "stop", service); err != nil {
		return fmt.Errorf("docker compose stop failed: %w\n%s", err, out)
	}
	return nil
}

// inDocker tells whether a restart of the service is for docker compose.
func inDocker(installDir, service string) bool {
	return IsDockerInstall(installDir) && !RunsFromSource(installDir, service)
}

// CheckPortsForRestart returns an error when a restart of all services would
// stop the API or the UI and then find its port taken. Our own services do not
// count: they are stopped first.
func CheckPortsForRestart(installDir string, cfg *Config) error {
	if inDocker(installDir, "api") && inDocker(installDir, "ui") {
		return nil
	}
	if cfg.APIPort == cfg.UIPort {
		return fmt.Errorf("port %s is set for both the api and the ui\n  Choose another port for one of them: reposwarm config set uiPort <port>\n  Nothing was stopped. To restart only one service: reposwarm restart worker", cfg.APIPort)
	}
	for _, service := range []string{"api", "ui"} {
		port := serviceMap[service].Port(cfg)
		if inDocker(installDir, service) || ownPortHolder(installDir, port, cfg) != nil {
			continue
		}
		if err := checkPortFree(installDir, service, port, cfg); err != nil {
			return fmt.Errorf("%w\n  Nothing was stopped. To restart only one service: reposwarm restart worker", err)
		}
	}
	return nil
}

// LocalRestart stops then starts a service.
func LocalRestart(installDir string, service string, cfg *Config) error {
	goOn()
	// Check if this is a Docker Compose install
	composePath := filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	if inDocker(installDir, service) {
		// Docker install: use docker compose up -d --force-recreate
		// (not "restart" — restart doesn't re-read env_file changes)
		if !isOurStack(installDir, cfg) {
			return fmt.Errorf("%s was not made by RepoSwarm; nothing was started", composePath)
		}
		composeDir := filepath.Join(installDir, ComposeSubDir)
		release, err := beforeComposeUp(composeDir)
		if err != nil {
			return err
		}
		defer release()
		if out, err := DockerCombined(composeDir, "compose", "up", "-d", "--force-recreate", service); err != nil {
			return fmt.Errorf("docker compose recreate failed: %w\n%s", err, string(out))
		}
		return nil
	}

	// Source-based install: stop then start
	release, err := lockService(installDir, service)
	if err != nil {
		return err
	}
	defer release()
	if service == "api" || service == "ui" {
		port := serviceMap[service].Port(cfg)
		if p := ownPortHolder(installDir, port, cfg); p == nil || p.Service != service {
			if err := checkPortFree(installDir, service, port, cfg); err != nil {
				return fmt.Errorf("%w\n  Nothing was stopped", err)
			}
		}
	}
	if service == "worker" {
		if _, _, err := workerEnv(installDir, cfg); err != nil {
			return fmt.Errorf("%w\n  The worker was not stopped", err)
		}
	}
	LocalStop(installDir, service, cfg)
	time.Sleep(1 * time.Second)
	return start(installDir, service, cfg)
}

func localStartTemporal(installDir string, cfg *Config) error {
	temporalDir := filepath.Join(installDir, ComposeSubDir)
	composePath := filepath.Join(temporalDir, "docker-compose.yml")
	if _, err := os.Stat(composePath); os.IsNotExist(err) {
		return fmt.Errorf("docker-compose.yml not found at %s", composePath)
	}
	if !isOurStack(installDir, cfg) {
		return fmt.Errorf("%s was not made by RepoSwarm; nothing was started", composePath)
	}

	release, err := beforeComposeUp(temporalDir)
	if err != nil {
		return err
	}
	defer release()
	if err := checkPortFree(installDir, "temporal", cfg.TemporalPort, cfg); err != nil {
		return err
	}

	if out, err := DockerCombined(temporalDir, "compose", "up", "-d"); err != nil {
		return fmt.Errorf("docker compose up failed: %w\n%s", err, string(out))
	}
	return nil
}

func localStartAPI(installDir string, cfg *Config) error {
	apiDir := filepath.Join(installDir, "api")

	if err := checkPortFree(installDir, "api", orDefaultStr(cfg.APIPort, "3000"), cfg); err != nil {
		return err
	}

	logFile, err := os.Create(filepath.Join(apiDir, "api.log"))
	if err != nil {
		return fmt.Errorf("creating log file: %w", err)
	}

	// Read token from config
	token := readTokenFromConfig(installDir)

	startCmd := exec.Command("npm", "start")
	startCmd.Dir = apiDir
	startCmd.Stdout = logFile
	startCmd.Stderr = logFile
	startCmd.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%s", orDefaultStr(cfg.APIPort, "3000")),
		fmt.Sprintf("TEMPORAL_SERVER_URL=localhost:%s", orDefaultStr(cfg.TemporalPort, "7233")),
		"TEMPORAL_NAMESPACE=default",
		"TEMPORAL_TASK_QUEUE=investigate-task-queue",
		fmt.Sprintf("AWS_REGION=%s", orDefaultStr(cfg.Region, "us-east-1")),
		fmt.Sprintf("DYNAMODB_TABLE=%s", orDefaultStr(cfg.DynamoDBTable, "reposwarm-cache")),
		"DYNAMODB_ENDPOINT=http://localhost:8000",
		fmt.Sprintf("API_BEARER_TOKEN=%s", token),
		// No AWS key here: the API gives its DynamoDB Local client its own
		// dummy, and real credentials come from the user's environment.
	)
	err = launch(startCmd, filepath.Join(apiDir, "api.pid"))
	logFile.Close()
	if err != nil {
		return fmt.Errorf("starting API: %w", err)
	}

	// Wait for API to be ready
	if err := waitForHTTP(fmt.Sprintf("http://localhost:%s/v1/health", orDefaultStr(cfg.APIPort, "3000")), 30*time.Second); err != nil {
		return fmt.Errorf("API started but not responding after 30s (check %s/api.log)", apiDir)
	}
	return nil
}

func localStartWorker(installDir string, cfg *Config) error {
	workerDir := filepath.Join(installDir, "worker")

	pythonPath := filepath.Join(workerDir, ".venv", "bin", "python")
	if _, err := os.Stat(pythonPath); os.IsNotExist(err) {
		return fmt.Errorf("Python venv not found at %s (run 'reposwarm new --local' first)", pythonPath)
	}

	env, notes, err := workerEnv(installDir, cfg)
	if err != nil {
		return err
	}
	for _, note := range notes { // on stderr: with --json only the result goes to stdout
		fmt.Fprintf(os.Stderr, "  ℹ %s\n", note)
	}

	logFile, err := os.Create(filepath.Join(workerDir, "worker.log"))
	if err != nil {
		return fmt.Errorf("creating log file: %w", err)
	}

	workerModule := "worker.main"
	if _, err := os.Stat(filepath.Join(workerDir, "src")); err == nil {
		workerModule = "src.worker"
	}

	startCmd := exec.Command(pythonPath, "-m", workerModule)
	startCmd.Dir = workerDir
	startCmd.Stdout = logFile
	startCmd.Stderr = logFile
	startCmd.Env = env
	err = launch(startCmd, filepath.Join(workerDir, "worker.pid"))
	logFile.Close()
	if err != nil {
		return fmt.Errorf("starting worker: %w", err)
	}
	return nil
}

func localStartUI(installDir string, cfg *Config) error {
	uiDir := filepath.Join(installDir, "ui")

	if err := checkPortFree(installDir, "ui", orDefaultStr(cfg.UIPort, "3001"), cfg); err != nil {
		return err
	}

	logFile, err := os.Create(filepath.Join(uiDir, "ui.log"))
	if err != nil {
		return fmt.Errorf("creating log file: %w", err)
	}

	startCmd := exec.Command("npm", "run", "dev")
	startCmd.Dir = uiDir
	startCmd.Stdout = logFile
	startCmd.Stderr = logFile
	startCmd.Env = append(os.Environ(), "PORT="+orDefaultStr(cfg.UIPort, "3001")) // next dev takes 3000 without it, the API's
	err = launch(startCmd, filepath.Join(uiDir, "ui.pid"))
	logFile.Close()
	if err != nil {
		return fmt.Errorf("starting UI: %w", err)
	}
	return nil
}

// readTokenFromConfig reads the API token from the CLI config file.
func readTokenFromConfig(installDir string) string {
	// Try reading from ~/.reposwarm/config.json
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, ".reposwarm", "config.json"))
	if err != nil {
		return ""
	}
	// Simple extraction without importing encoding/json to avoid heavy deps
	// Look for "apiToken": "..."
	s := string(data)
	idx := strings.Index(s, `"apiToken"`)
	if idx < 0 {
		return ""
	}
	rest := s[idx:]
	q1 := strings.Index(rest, `: "`)
	if q1 < 0 {
		return ""
	}
	rest = rest[q1+3:]
	q2 := strings.Index(rest, `"`)
	if q2 < 0 {
		return ""
	}
	return rest[:q2]
}

func orDefaultStr(val, def string) string {
	if val == "" {
		return def
	}
	return val
}
