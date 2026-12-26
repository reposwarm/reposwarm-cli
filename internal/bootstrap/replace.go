package bootstrap

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// checkInstallFolder refuses an installDir where the set-up would write over a
// file that RepoSwarm did not make, or would stop or remove containers that
// were started from another folder.
func checkInstallFolder(installDir string) error {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	// docker compose takes these names too, the first two before ours.
	foreign := []string{"compose.yaml", "compose.yml", "docker-compose.yaml"}
	ours := IsOurInstall(installDir)
	if !ours {
		foreign = append(foreign, "docker-compose.yml")
		// uninstall leaves our .env when it has lines of the user. The set-up
		// renames such a file and names it.
		if data, err := os.ReadFile(filepath.Join(composeDir, ".env")); err != nil || !strings.Contains("\n"+string(data), "\nAPI_BEARER_TOKEN=") {
			foreign = append(foreign, ".env")
		}
	}
	for _, name := range foreign {
		path := filepath.Join(composeDir, name)
		if _, err := os.Lstat(path); err == nil { // Lstat: a link to nowhere is a file of the user too
			return fmt.Errorf("%s was not made by RepoSwarm; nothing was changed. Move it away, or choose another folder with --dir", path)
		}
	}
	if env, err := os.ReadFile(filepath.Join(composeDir, ".env")); err == nil {
		for _, key := range []string{"COMPOSE_FILE", "COMPOSE_PROJECT_NAME"} {
			if strings.Contains(string(env), key) {
				return fmt.Errorf("%s in %s can point docker compose at another project; nothing was changed. Remove that line first", key, filepath.Join(composeDir, ".env"))
			}
		}
	}
	projects := []string{"reposwarm"} // what the new compose file is called
	if data, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml")); err == nil && !strings.Contains("\n"+string(data), "\nname: reposwarm") {
		projects = append(projects, ComposeSubDir) // the oldest installs have the name of their folder
	}
	for _, project := range projects {
		if other := otherProjectFolder(project, composeDir); other != "" {
			return fmt.Errorf("there are containers of the Docker project %q that were started from %s, and this set-up would take them over; nothing was changed. Use the install there, or remove its containers first (this keeps their data): docker compose -p %s down", project, other, project)
		}
	}
	return nil
}

// isOurEnv tells whether a .env has only the lines that the set-up writes.
func isOurEnv(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		key, _, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "", "API_BEARER_TOKEN", "API_PORT", "UI_PORT", "AWS_REGION", "DYNAMODB_TABLE":
		default:
			return false
		}
	}
	return true
}

// otherProjectFolder returns the folder of containers that belong to the
// Docker project but were started from another folder than composeDir, or "".
// All installs share a project name, so docker compose in composeDir would
// stop, replace or remove those too.
func otherProjectFolder(project, composeDir string) string {
	own, _ := os.Stat(composeDir) // nil for a new folder
	out, _ := exec.Command("docker", "ps", "-a", "--filter", "label=com.docker.compose.project="+project,
		"--format", `{{.Label "com.docker.compose.project.working_dir"}}`).Output()
	for _, dir := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		info, err := os.Stat(dir)
		// A folder that is gone was moved or deleted: nobody uses it.
		if dir == "" || os.IsNotExist(err) || (err == nil && own != nil && os.SameFile(info, own)) {
			continue
		}
		return dir
	}
	return ""
}

// setAside renames a file that the set-up writes again and returns its new
// path, or "" when there is no such file.
func setAside(path string) (string, error) {
	if _, err := os.Lstat(path); err != nil {
		return "", nil
	}
	backup := path + ".bak." + time.Now().UTC().Format("20060102T150405Z")
	if err := os.Rename(path, backup); err != nil {
		return "", fmt.Errorf("keeping the old %s: %w", filepath.Base(path), err)
	}
	return backup, nil
}

// removeOldStack removes the containers and volumes of the install in
// installDir. It deletes no file: the set-up writes its own files again, and
// everything else in the folder can be the user's. The returned message says
// what was kept.
func removeOldStack(installDir string, log *InstallLog) (string, error) {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	if out, err := log.RunCmd(composeDir, "docker", "compose", "down", "-v"); err != nil {
		return "", fmt.Errorf("removing the old containers and data: %w\n%s", err, out)
	}
	CleanupOldProjectContainers(composeDir)

	kept := []string{"config.json"}
	if home, err := os.UserHomeDir(); err == nil {
		archHub := filepath.Join(home, ".reposwarm", "arch-hub")
		if _, err := os.Stat(archHub); err == nil {
			kept = append(kept, archHub)
		}
	}
	// worker.env can hold tokens that exist nowhere else.
	path := filepath.Join(composeDir, "worker.env")
	workerEnv, err := readEnvFile(path)
	if err != nil {
		return "", err
	}
	backup, err := setAside(path)
	if err != nil {
		return "", err
	}
	if backup != "" {
		kept = append(kept, "the old worker.env as "+backup)
	}
	if hub := hubSettings(workerEnv); len(hub.lines) > 0 {
		if err := writeFileAtomic(path, hub.bytes(), 0600); err != nil {
			return "", fmt.Errorf("keeping the hub settings: %w", err)
		}
		kept = append(kept, "the hub and git settings in the new worker.env")
	}
	msg := "Old containers and their data removed. Kept: " + strings.Join(kept, ", ")
	return msg + processesLeft(installDir), nil
}

// processesLeft names the live processes in the .pid files of an old source
// install. They are not killed: the system can have given the number to
// another program since.
func processesLeft(installDir string) string {
	left := ""
	for _, service := range []string{"api", "worker", "ui"} {
		pidFile := filepath.Join(installDir, service, service+".pid")
		data, err := os.ReadFile(pidFile)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 0 || syscall.Kill(pid, 0) != nil {
			continue
		}
		left += fmt.Sprintf(". Not stopped: process %d, named in %s. If it is still the old %s, stop it with: kill %d", pid, pidFile, service, pid)
	}
	return left
}
