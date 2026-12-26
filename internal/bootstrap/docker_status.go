package bootstrap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ComposeSubDir is the subdirectory within installDir for docker-compose.yml.
const ComposeSubDir = "temporal"

// DockerService represents a Docker Compose service status.
type DockerService struct {
	Name    string `json:"Name"`
	Service string `json:"Service"`
	State   string `json:"State"`
	Status  string `json:"Status"`
	Health  string `json:"Health"`
	Ports   string `json:"Publishers"`
}

// dockerServiceJSON is the raw JSON from docker compose ps --format json.
type dockerServiceJSON struct {
	Name       string `json:"Name"`
	Service    string `json:"Service"`
	State      string `json:"State"`
	Status     string `json:"Status"`
	Health     string `json:"Health"`
	Publishers []struct {
		URL           string `json:"URL"`
		TargetPort    int    `json:"TargetPort"`
		PublishedPort int    `json:"PublishedPort"`
		Protocol      string `json:"Protocol"`
	} `json:"Publishers"`
}

// IsDockerInstall checks if the install dir has a docker-compose.yml.
func IsDockerInstall(installDir string) bool {
	composePath := filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	_, err := os.Stat(composePath)
	return err == nil
}

// IsOurInstall tells whether installDir holds a temporal/docker-compose.yml
// that RepoSwarm wrote. A user can have a "temporal" folder too.
func IsOurInstall(installDir string) bool {
	data, err := os.ReadFile(filepath.Join(installDir, ComposeSubDir, "docker-compose.yml"))
	return err == nil && isOurCompose(data)
}

// isOurCompose tells whether RepoSwarm wrote a compose file. It looks at more
// than one place, so that a line the user edited does not lock them out of
// their install, and one of our images in a file of the user does not make it
// ours.
func isOurCompose(data []byte) bool {
	text := string(data)
	has := func(parts ...string) bool {
		return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(text, part) })
	}
	// Every release wrote the first pair. The other two came later.
	return has("SKIP_DEFAULT_NAMESPACE_CREATION=false", "temporal-data:/var/lib/postgresql/data") ||
		has("container_name: reposwarm-temporal", "container_name: reposwarm-postgres", "container_name: reposwarm-dynamodb") ||
		has("image: ghcr.io/reposwarm/api:", "image: ghcr.io/reposwarm/worker:", "image: ghcr.io/reposwarm/ui:")
}

// DockerComposeServices returns the status of all Docker Compose services.
func DockerComposeServices(installDir string) ([]DockerService, error) {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	cmd := exec.Command("docker", "compose", "ps", "--format", "json", "-a")
	cmd.Dir = composeDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker compose ps failed: %w\n%s", err, string(out))
	}

	// docker compose ps --format json outputs one JSON object per line (NDJSON)
	var services []DockerService
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var raw dockerServiceJSON
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}
		svc := DockerService{
			Name:    raw.Name,
			Service: raw.Service,
			State:   raw.State,
			Status:  raw.Status,
			Health:  raw.Health,
		}
		// Format ports
		var ports []string
		for _, p := range raw.Publishers {
			if p.PublishedPort > 0 {
				ports = append(ports, fmt.Sprintf("%d→%d", p.PublishedPort, p.TargetPort))
			}
		}
		svc.Ports = strings.Join(ports, ", ")
		services = append(services, svc)
	}
	return services, nil
}

// DockerServiceEnv reads env vars from a running Docker Compose service.
func DockerServiceEnv(installDir, service string) (map[string]string, error) {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	cmd := exec.Command("docker", "compose", "exec", "-T", service, "env")
	cmd.Dir = composeDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker compose exec env failed: %w", err)
	}

	env := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		if idx := strings.IndexByte(line, '='); idx > 0 {
			env[line[:idx]] = line[idx+1:]
		}
	}
	return env, nil
}

// ReadWorkerEnvFile reads the worker.env file from the install directory.
func ReadWorkerEnvFile(installDir string) (map[string]string, error) {
	envPath := filepath.Join(installDir, ComposeSubDir, "worker.env")
	cmd := exec.Command("cat", envPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("no worker.env file found")
	}

	env := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '='); idx > 0 {
			env[line[:idx]] = line[idx+1:]
		}
	}
	return env, nil
}

// CleanupOldProjectContainers removes containers from the old "temporal" project name.
// This handles the migration from the old naming (temporal-api-1, temporal-worker-1, etc.)
// to the new "reposwarm" project name (reposwarm-api, reposwarm-worker, etc.).
// Only containers started from composeDir count: the user can have a project
// called "temporal" too.
func CleanupOldProjectContainers(composeDir string) {
	dir, err := filepath.Abs(composeDir)
	if err != nil {
		return
	}
	out, err := exec.Command("docker", "ps", "-a", "-q",
		"--filter", "label=com.docker.compose.project=temporal",
		"--filter", "label=com.docker.compose.project.working_dir="+dir).Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return
	}

	ids := strings.Fields(strings.TrimSpace(string(out)))
	if len(ids) > 0 {
		args := append([]string{"rm", "-f"}, ids...)
		exec.Command("docker", args...).Run()
	}

	// Also remove old volumes
	for _, vol := range []string{"temporal_temporal-data", "temporal_dynamodb-data", "temporal_config-data", "temporal_askbox-output", "temporal_askbox-arch-hub"} {
		exec.Command("docker", "volume", "rm", "-f", vol).Run()
	}
}

// WaitForDockerHealth waits for a Docker container to report healthy status.
// For containers with a healthcheck, it waits for health="healthy".
// For containers without a healthcheck (health=""), it polls twice with a gap
// to verify the container stays in "running" state (not just momentarily).
// Returns nil if healthy within timeout, error otherwise.
func WaitForDockerHealth(installDir, service string, timeoutSec int) error {
	_, err := waitForHealth(installDir, service, timeoutSec, 0, "compose")
	return err
}

// WaitForStartedContainer is WaitForDockerHealth for the project that LocalStart
// uses, also when the shell names another one. It waits startingSec longer while
// docker does not know the health yet. starting tells that this is still so at
// the end: the container runs, and the error says only how long the wait was.
func WaitForStartedContainer(installDir, service string, timeoutSec, startingSec int) (starting bool, err error) {
	project, err := ownProject(filepath.Join(installDir, ComposeSubDir))
	if err != nil {
		return false, err
	}
	return waitForHealth(installDir, service, timeoutSec, startingSec, "compose", "-p", project, "-f", "docker-compose.yml")
}

// WaitForRestartedContainer is WaitForStartedContainer for the project that
// LocalRestart uses.
func WaitForRestartedContainer(installDir, service string, timeoutSec, startingSec int) (starting bool, err error) {
	return waitForHealth(installDir, service, timeoutSec, startingSec, "compose")
}

func waitForHealth(installDir, service string, timeoutSec, startingSec int, compose ...string) (starting bool, err error) {
	ps := slices.Concat(compose, []string{"ps", "--format", "json", service})
	composeDir := filepath.Join(installDir, ComposeSubDir)
	begin, status := time.Now(), ""
	waited := func(seconds int) bool { return time.Since(begin) >= time.Duration(seconds)*time.Second }

	for !waited(timeoutSec) || starting && !waited(timeoutSec+startingSec) {
		cmd := exec.Command("docker", ps...)
		cmd.Dir = composeDir
		out, err := cmd.Output()
		status = ""
		if err == nil { // a look that failed tells nothing new
			starting = false
		}
		if err == nil && len(out) > 0 {
			var raw dockerServiceJSON
			if json.Unmarshal(bytes.TrimSpace(out), &raw) == nil {
				health := strings.ToLower(raw.Health)
				state := strings.ToLower(raw.State)
				if health == "healthy" {
					return false, nil
				}
				starting, status = health == "starting" && state == "running", raw.Status
				// For containers without a healthcheck, verify stability
				if health == "" && state == "running" {
					// Wait and re-check to confirm the container stays running
					time.Sleep(3 * time.Second)
					cmd2 := exec.Command("docker", ps...)
					cmd2.Dir = composeDir
					out2, err2 := cmd2.Output()
					if err2 == nil && len(out2) > 0 {
						var raw2 dockerServiceJSON
						if json.Unmarshal(bytes.TrimSpace(out2), &raw2) == nil {
							state2 := strings.ToLower(raw2.State)
							if state2 == "running" {
								return false, nil
							}
							return false, fmt.Errorf("container %s exited after starting (state: %s)", service, state2)
						}
					}
				}
			}
		}
		time.Sleep(2 * time.Second)
	}
	if startingSec > 0 && starting && strings.Contains(status, "second") { // "Up 9 seconds": less than the wait
		return false, fmt.Errorf("container %s restarted during the wait (%s). See: reposwarm logs %s", service, status, service)
	}
	return starting, fmt.Errorf("timeout waiting for %s to be healthy (%ds)", service, timeoutSec)
}
