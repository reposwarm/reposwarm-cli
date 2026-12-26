package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// archHubDir is where the worker writes its results in local hub mode.
const archHubDir = "/data/arch-hub"

// hubSetting matches the settings that decide where the results go: the hub
// itself, and the logins that a hub on a git host needs.
var hubSetting = regexp.MustCompile(`^(ARCH_HUB|GITHUB|GITLAB|BITBUCKET|AZURE_DEVOPS|CODECOMMIT|GIT_USER)_`)

// hubSettings returns the lines of worker.env for the hub, none without a hub.
func hubSettings(workerEnv *envFile) *envFile {
	kept := &envFile{}
	if workerEnv.get("ARCH_HUB_MODE") == "" && workerEnv.get("ARCH_HUB_BASE_URL") == "" {
		return kept
	}
	for _, line := range workerEnv.lines {
		if key, _, ok := envLine(line); ok && hubSetting.MatchString(key) {
			kept.lines = append(kept.lines, line)
		}
	}
	return kept
}

// hubMount is the entry in the worker's volumes that puts the results of a
// local hub in a folder of this machine.
type hubMount struct {
	source string
	lines  string // as in docker-compose.yml, "" without a mount
}

// readHubMount finds the entry for target in a compose file.
func readHubMount(compose []byte, target string) hubMount {
	doc, err := parseCompose(compose)
	if err != nil {
		return hubMount{}
	}
	volumes := mapGet(doc.service("worker"), "volumes")
	if volumes == nil {
		return hubMount{}
	}
	short := regexp.MustCompile(`^(.+):` + regexp.QuoteMeta(target) + `/?(:[^:/]*)?$`)
	for _, item := range volumes.Content {
		item = deref(item)
		source := ""
		if item.Kind == yaml.MappingNode {
			if to, from := mapGet(item, "target"), mapGet(item, "source"); to != nil && from != nil && strings.TrimSuffix(to.Value, "/") == target {
				source = from.Value
			}
		} else if found := short.FindStringSubmatch(item.Value); found != nil {
			source = found[1]
		}
		if source == "" {
			continue
		}
		text, err := yaml.Marshal([]*yaml.Node{item})
		if err != nil {
			return hubMount{}
		}
		lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
		return hubMount{source, "      " + strings.Join(lines, "\n      ") + "\n"}
	}
	return hubMount{}
}

// isVolume tells whether the results are in a Docker volume, not a folder.
func (m hubMount) isVolume() bool {
	return m.source != "" && !strings.ContainsAny(m.source[:1], "/.~$")
}

// localHub returns where the worker of an install writes its results. lost
// means that they went to a volume of Docker: the settings name a local hub, but
// docker-compose.yml has no folder for it.
func localHub(composeDir string, workerEnv *envFile) (mount hubMount, lost bool) {
	if workerEnv.get("ARCH_HUB_MODE") != "local" {
		return hubMount{}, false
	}
	target := strings.TrimSuffix(workerEnv.get("ARCH_HUB_LOCAL_PATH"), "/")
	if target == "" {
		target = archHubDir
	}
	compose, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err == nil {
		mount = readHubMount(compose, target)
	}
	if mount.source != "" || target != archHubDir {
		return mount, false // a path of the user's own is not ours to mount
	}
	home, _ := os.UserHomeDir()
	mount.source = filepath.Join(home, ".reposwarm", "arch-hub")
	mount.lines = fmt.Sprintf("      - %s:%s\n", mount.source, archHubDir)
	return mount, err == nil
}

// LocalHubFolder returns the folder on this machine with the results of the
// worker, "" when they go elsewhere.
func LocalHubFolder(installDir string) string {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	workerEnv, err := readEnvFile(filepath.Join(composeDir, "worker.env"))
	if err != nil {
		return ""
	}
	mount, _ := localHub(composeDir, workerEnv)
	return mount.source
}

const lostHubVolume = "reposwarm_config-data"

// lostHubLook lists the results in the volume. The folder that is mounted over
// them hides them from the worker.
const lostHubLook = "docker run --rm -v " + lostHubVolume + ":/old:ro --entrypoint ls ghcr.io/reposwarm/worker:latest -l /old/arch-hub"

// checkArchHub refuses a set-up that would lose results of a local hub.
func checkArchHub(installDir string, replace bool) error {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	workerEnv, err := readEnvFile(filepath.Join(composeDir, "worker.env"))
	if err != nil {
		return err
	}
	mount, lost := localHub(composeDir, workerEnv)
	if mount.isVolume() {
		return fmt.Errorf("docker-compose.yml keeps your results in the Docker volume %s, and the set-up cannot write that line again; nothing was changed. Put them in a folder first: reposwarm config arch-hub local <path>", mount.source)
	}
	if lost && replace {
		return fmt.Errorf(`the worker has no folder for its results, so they can be in the Docker volume %s, which a replace deletes; nothing was changed.
  See them:             %s
  Give the folder back: reposwarm stop, then reposwarm new --local without --force`, lostHubVolume, lostHubLook)
	}
	return nil
}

// lostHubMessage says what became of a hub that had no folder.
func lostHubMessage(folder string) string {
	return fmt.Sprintf(`The worker had no folder for its results. New results go to %s again.
  Newer ones can be in the Docker volume %s. Nothing was moved or deleted. To see them:
    %s
  Copy what you need before an uninstall or a replace: those delete the volume.
  Were your results in another folder? reposwarm config arch-hub local <path>`, folder, lostHubVolume, lostHubLook)
}
