package bootstrap

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path"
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

// cutComment drops a comment after the value of a line in an env file.
func cutComment(value string) string {
	if strings.HasPrefix(value, `"`) || strings.HasPrefix(value, "'") {
		if end := strings.Index(value[1:], value[:1]); end >= 0 {
			return value[:end+2]
		}
		return value
	}
	value, _, _ = strings.Cut(value, " #")
	return strings.TrimSpace(value)
}

// readPlainEnv reads an env file as docker does: without the comments.
func readPlainEnv(path string) (*envFile, error) {
	file, err := readEnvFile(path)
	if err != nil {
		return nil, err
	}
	plain := &envFile{}
	for _, line := range file.lines {
		if key, value, ok := envLine(line); ok {
			plain.lines = append(plain.lines, key+"="+cutComment(value))
		}
	}
	return plain, nil
}

// hubSettings returns the lines of worker.env for the hub, none without a hub.
func hubSettings(workerEnv *envFile) *envFile {
	kept := &envFile{}
	if workerEnv.get("ARCH_HUB_MODE") == "" && workerEnv.get("ARCH_HUB_BASE_URL") == "" {
		return kept
	}
	for _, line := range workerEnv.lines {
		// A value of more than one line stays in the backup only.
		if key, value, ok := envLine(line); ok && hubSetting.MatchString(key) && !openQuote(cutComment(value)) {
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

// isVolume tells that the results are in a volume of docker, not in a folder.
func (m hubMount) isVolume() bool {
	return m.source != "" && !strings.ContainsAny(m.source[:1], "/.~")
}

var (
	shortMount = regexp.MustCompile(`^(.*):(/[^:]*)(:[^:/]*)?$`)
	// brokenMount is what an earlier release wrote into the middle of another
	// entry. docker cannot read such a file.
	brokenMount = regexp.MustCompile(`(?m)^      - (/.+):` + archHubDir + `$`)
)

const otherPlace = "Name another place first: reposwarm config arch-hub local <path>, or reposwarm config arch-hub github --url <url>"

// readHubMount finds the entry for target in a compose file. Its variables are
// filled in: the set-up does not keep every line of .env.
func readHubMount(compose []byte, target string, vars func(string) (string, bool)) (found hubMount, err error) {
	doc, parseErr := parseCompose(compose)
	if parseErr != nil {
		for _, m := range brokenMount.FindAllStringSubmatch(string(compose), -1) {
			found = hubMount{m[1], m[0] + "\n"}
		}
		if found.source == "" && strings.Contains(string(compose), target) {
			return found, fmt.Errorf("the folder of your results is not known: %w. Repair that file first", parseErr)
		}
		return found, nil
	}
	volumes := mapGet(doc.service("worker"), "volumes")
	if volumes == nil {
		return hubMount{}, nil
	}
	for _, item := range volumes.Content { // docker takes the last one
		item = deref(item)
		written, _ := yaml.Marshal(item)
		notFilled := fillIn(item, vars)
		source, to := "", mountTarget(item)
		if parts := shortMount.FindStringSubmatch(item.Value); parts != nil {
			source, to = parts[1], parts[2]
		} else if from := mapGet(item, "source"); from != nil {
			source = from.Value
		}
		if notFilled != nil && strings.Contains(string(written), target) || path.Clean(to) == target && source == "" {
			err = errors.New("the folder of your results in docker-compose.yml cannot be read. " + otherPlace)
			continue
		}
		if path.Clean(to) != target {
			continue
		}
		text, marshalErr := yaml.Marshal([]*yaml.Node{item})
		if err = marshalErr; err == nil {
			lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
			found = hubMount{strings.ReplaceAll(source, "$$", "$"), "      " + strings.Join(lines, "\n      ") + "\n"}
		}
	}
	return found, err
}

// fillIn writes the values of variables into an entry of the volumes.
func fillIn(node *yaml.Node, vars func(string) (string, bool)) error {
	if node.Kind == yaml.ScalarNode && strings.Contains(node.Value, "$") {
		value, err := interpolate(node.Value, vars)
		if err != nil {
			return err
		}
		node.Value, node.Tag = strings.ReplaceAll(value, "$", "$$"), "" // "true" is not text
	}
	for _, child := range node.Content {
		if err := fillIn(child, vars); err != nil {
			return err
		}
	}
	return nil
}

// localHub returns where the worker of an install writes its results. workerEnv
// comes from readPlainEnv. lost means that they went to a volume of Docker: the
// settings name a local hub, but docker-compose.yml has no folder for it.
func localHub(composeDir string, workerEnv *envFile) (mount hubMount, lost bool, err error) {
	if workerEnv.get("ARCH_HUB_MODE") != "local" {
		return hubMount{}, false, nil
	}
	target := path.Clean(cmp.Or(workerEnv.get("ARCH_HUB_LOCAL_PATH"), archHubDir))
	dotEnv, err := readPlainEnv(filepath.Join(composeDir, ".env"))
	if err != nil {
		return hubMount{}, false, err
	}
	plain := composeVars(dotEnv)
	vars := func(key string) (string, bool) {
		value, set := plain(key)
		if full, err := interpolate(value, plain); err == nil { // a value can hold a variable too
			value = full
		}
		return value, set
	}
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
		if err == nil && mount.isVolume() {
			err = fmt.Errorf("docker-compose.yml keeps your results in the Docker volume %s, and the set-up does not write such a line. Copy what you need from it. %s", mount.source, otherPlace)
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
	workerEnv, err := readPlainEnv(filepath.Join(composeDir, "worker.env"))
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
	return withoutLogin(strings.TrimSuffix(url, "/")) + "/" + cmp.Or(workerEnv.get("ARCH_HUB_REPO_NAME"), "architecture-hub")
}

// withoutLogin hides a user and password in a URL, also in one without "https://".
func withoutLogin(url string) string {
	if at := strings.LastIndex(url, "@"); at >= 0 && !strings.Contains(url, "://") {
		return "xxxxx" + url[at:]
	}
	return config.RedactURL(url)
}

const lostHubVolume = "reposwarm_config-data"

// lostHubLook lists the results in the volume. The folder that is mounted over
// them hides them from the worker.
const lostHubLook = "docker run --rm -v " + lostHubVolume + ":/old:ro --entrypoint ls ghcr.io/reposwarm/worker:latest -l /old/arch-hub"

// checkArchHub refuses a set-up that would lose results of a local hub.
func checkArchHub(installDir string, replace bool) error {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	workerEnv, err := readPlainEnv(filepath.Join(composeDir, "worker.env"))
	if err != nil {
		return err
	}
	mount, lost, err := localHub(composeDir, workerEnv)
	if err == nil && replace && mount.isVolume() {
		err = fmt.Errorf("your results are in the Docker volume %s, which a replace deletes. Copy what you need from it, then take its line out of the override file next to docker-compose.yml", mount.source)
	}
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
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
