package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// checkNoForeignFiles refuses an installDir where the set-up would write over
// a compose file or .env that RepoSwarm did not make.
func checkNoForeignFiles(installDir string) error {
	if IsOurInstall(installDir) {
		return nil
	}
	composePath := filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	envPath := filepath.Join(installDir, ComposeSubDir, ".env")
	foreign := ""
	if _, err := os.Stat(composePath); !os.IsNotExist(err) {
		foreign = composePath
	} else if env, err := os.ReadFile(envPath); !os.IsNotExist(err) && !strings.Contains(string(env), "API_BEARER_TOKEN=") {
		foreign = envPath
	}
	if foreign == "" {
		return nil
	}
	return fmt.Errorf("%s was not made by RepoSwarm and would be overwritten; nothing was changed. Move it away, or choose another folder with --dir", foreign)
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
	workerEnv := filepath.Join(composeDir, "worker.env")
	if _, err := os.Lstat(workerEnv); err == nil {
		backup := workerEnv + ".bak." + time.Now().UTC().Format("20060102T150405Z")
		if err := os.Rename(workerEnv, backup); err != nil {
			return "", fmt.Errorf("keeping the old worker.env: %w", err)
		}
		kept = append(kept, "the old worker.env as "+backup)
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
