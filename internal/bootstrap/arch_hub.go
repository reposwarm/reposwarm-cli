package bootstrap

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/reposwarm/reposwarm-cli/internal/config"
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
		// A value of more than one line stays in the backup only.
		if key, value, ok := envLine(line); ok && hubSetting.MatchString(key) && !openQuote(value) {
			kept.lines = append(kept.lines, line)
		}
	}
	return kept
}

// hubMount is the entry in the worker's volumes that puts the results of a
// local hub in a folder of this machine.
type hubMount struct {
	source string
	lines  string // for docker-compose.yml, "" without a mount
}

// readHubMount finds the entry for target in a compose file. Its variables are
// filled in: the set-up does not keep every line of .env.
func readHubMount(compose []byte, target string, vars func(string) (string, bool)) (found hubMount, err error) {
	doc, err := parseCompose(compose)
	if err != nil {
		return hubMount{}, err
	}
	volumes := mapGet(doc.service("worker"), "volumes")
	if volumes == nil {
		return hubMount{}, nil
	}
	short := regexp.MustCompile(`^(.+)(:` + regexp.QuoteMeta(target) + `/?(?::[^:/]*)?)$`)
	for _, item := range volumes.Content { // docker takes the last one
		item = deref(item)
		source, rest := item, ""
		if item.Kind == yaml.MappingNode {
			to := mapGet(item, "target")
			source = mapGet(item, "source")
			if to == nil || source == nil || strings.TrimSuffix(to.Value, "/") != target {
				continue
			}
		} else if parts := short.FindStringSubmatch(item.Value); parts != nil {
			item.Value, rest = parts[1], parts[2]
		} else {
			continue
		}
		folder, bad := interpolate(source.Value, vars)
		if bad != nil || folder == "" {
			err = fmt.Errorf("the folder %q of your results in docker-compose.yml cannot be read", source.Value)
			continue
		}
		source.Value = strings.ReplaceAll(folder, "$", "$$") + rest
		var text []byte
		if text, err = yaml.Marshal([]*yaml.Node{item}); err != nil {
			continue
		}
		lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
		found = hubMount{folder, "      " + strings.Join(lines, "\n      ") + "\n"}
	}
	return found, err
}

// localHub returns where the worker of an install writes its results. lost
// means that they went to a volume of Docker: the settings name a local hub, but
// docker-compose.yml has no folder for it.
func localHub(composeDir string, workerEnv *envFile) (mount hubMount, lost bool, err error) {
	if workerEnv.get("ARCH_HUB_MODE") != "local" {
		return hubMount{}, false, nil
	}
	target := cmp.Or(strings.TrimSuffix(workerEnv.get("ARCH_HUB_LOCAL_PATH"), "/"), archHubDir)
	dotEnv, err := readEnvFile(filepath.Join(composeDir, ".env"))
	if err != nil {
		return hubMount{}, false, err
	}
	vars := composeVars(dotEnv)
	for _, name := range []string{"docker-compose.override.yml", "docker-compose.override.yaml", "compose.override.yml", "compose.override.yaml"} {
		if data, err := os.ReadFile(filepath.Join(composeDir, name)); err == nil {
			// The set-up leaves this file, and docker merges it.
			if mount, err := readHubMount(data, target, vars); err == nil && mount.source != "" {
				return hubMount{source: mount.source}, false, nil
			}
		}
	}
	compose, noFile := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if noFile == nil {
		mount, err = readHubMount(compose, target, vars)
		if err == nil && mount.source != "" && !strings.ContainsAny(mount.source[:1], "/.~") {
			err = fmt.Errorf("docker-compose.yml keeps your results in the Docker volume %s, and the set-up does not write such a line", mount.source)
		}
	}
	if err != nil || mount.source != "" || target != archHubDir { // a path of the user's own is not ours to mount
		return mount, false, err
	}
	home, _ := os.UserHomeDir()
	mount.source = filepath.Join(home, ".reposwarm", "arch-hub")
	mount.lines = fmt.Sprintf("      - %s:%s\n", mount.source, archHubDir)
	return mount, noFile == nil, nil
}

// DescribeArchHub names the place of the results for a person, "" when the
// worker has no hub.
func DescribeArchHub(installDir string) string {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	workerEnv, err := readEnvFile(filepath.Join(composeDir, "worker.env"))
	if err != nil {
		return ""
	}
	mode, url := workerEnv.get("ARCH_HUB_MODE"), workerEnv.get("ARCH_HUB_BASE_URL")
	mount, _, _ := localHub(composeDir, workerEnv)
	switch {
	case mode == "" && url == "":
		return ""
	case mount.source != "":
		return mount.source
	case mode == "local":
		return workerEnv.get("ARCH_HUB_LOCAL_PATH") + " in the worker"
	case url == "":
		return "no place yet: ARCH_HUB_BASE_URL is not set"
	}
	return config.RedactURL(strings.TrimSuffix(url, "/")) + "/" + cmp.Or(workerEnv.get("ARCH_HUB_REPO_NAME"), "architecture-hub")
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
	_, lost, err := localHub(composeDir, workerEnv)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed. Name a folder first: reposwarm config arch-hub local <path>. Or repair %s", err, filepath.Join(composeDir, "docker-compose.yml"))
	}
	if lost && replace {
		return errors.New(`the worker has no folder for its results, so they can be in the Docker volume ` + lostHubVolume + `, which a replace deletes; nothing was changed.
  1. See them, and copy what you need: ` + lostHubLook + `
  2. Give the folder back: reposwarm stop, then reposwarm new --local without --force
  From then on a replace deletes the volume without asking again.`)
	}
	return nil
}

// lostHubMessage says what became of a hub that had no folder.
func lostHubMessage(folder string) string {
	return fmt.Sprintf(`The worker had no folder for its results. %s is mounted again.
  Newer results can be in the Docker volume %s. Nothing was moved or deleted. To see them:
    %s
  Copy what you need before an uninstall or a replace: those delete the volume.
  Were your results in another folder? reposwarm config arch-hub local <path>`, folder, lostHubVolume, lostHubLook)
}
