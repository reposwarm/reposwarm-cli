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
	at     string // the folder in the worker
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

// readHubMount finds the entry for target, or for the nearest folder above it, in
// a compose file. Its variables are
// filled in: the set-up does not keep every line of .env.
func readHubMount(compose []byte, target string, vars func(string) (string, bool)) (found hubMount, err error) {
	doc, parseErr := parseCompose(compose)
	if parseErr != nil {
		for _, m := range brokenMount.FindAllStringSubmatch(string(compose), -1) {
			found = hubMount{m[1], archHubDir, m[0] + "\n"}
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
	for _, item := range volumes.Content { // docker takes the last one of two
		item = deref(item)
		written, _ := yaml.Marshal(item)
		notFilled := fillIn(item, vars)
		source, to := "", mountTarget(item)
		if parts := shortMount.FindStringSubmatch(item.Value); parts != nil {
			source, to = parts[1], parts[2]
		} else if from := mapGet(item, "source"); from != nil {
			source = from.Value
		}
		to = path.Clean(to)
		above := to == target || strings.HasPrefix(target, to+"/")
		if notFilled != nil && (above || strings.Contains(string(written), target)) || above && source == "" {
			err = errors.New("the folder of your results in docker-compose.yml cannot be read. " + otherPlace)
			continue
		}
		if !above || len(to) < len(found.at) {
			continue
		}
		text, marshalErr := yaml.Marshal([]*yaml.Node{item})
		if err = marshalErr; err == nil {
			lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
			found = hubMount{strings.ReplaceAll(source, "$$", "$"), to, "      " + strings.Join(lines, "\n      ") + "\n"}
		}
	}
	return found, err
}

// fillIn writes the values of variables into an entry of the volumes. One that is
// not set, such as a variable of another shell, is an error.
func fillIn(node *yaml.Node, vars func(string) (string, bool)) error {
	if node.Kind == yaml.ScalarNode && strings.Contains(node.Value, "$") {
		for _, m := range varRE.FindAllStringSubmatch(strings.ReplaceAll(node.Value, "$$", ""), -1) {
			if _, set := vars(m[1] + m[4]); !set && m[2] == "" {
				return fmt.Errorf("%s is not set", m[1]+m[4])
			}
		}
		value, err := interpolate(node.Value, vars)
		if err != nil {
			return err
		}
		node.Value, node.Tag = strings.ReplaceAll(value, "$", "$$"), "" // "true" is not text
	}
	for i, child := range node.Content {
		child = deref(child) // an alias has no anchor in the new file
		if err := fillIn(child, vars); err != nil {
			return err
		}
		child.Anchor = ""
		node.Content[i] = child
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
	vars := nestedVars(dotEnv)
	for _, name := range []string{"docker-compose.override.yml", "docker-compose.override.yaml", "compose.override.yml", "compose.override.yaml"} {
		if data, err := os.ReadFile(filepath.Join(composeDir, name)); err == nil {
			// The set-up leaves this file, and docker merges it.
			if mount, err := readHubMount(data, target, vars); err == nil && mount.source != "" {
				return hubMount{source: mount.source, at: mount.at}, false, nil
			}
		}
	}
	compose, noFile := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if noFile == nil {
		mount, err = readHubMount(compose, target, vars)
		if err == nil && mount.isVolume() && mount.source != dataVolume {
			err = fmt.Errorf("docker-compose.yml keeps your results in the Docker volume %s, and the set-up does not write such a line. Copy what you need from it. %s", mount.source, otherPlace)
		}
	}
	if err != nil || mount.source != "" && mount.source != dataVolume {
		return mount, false, err
	}
	if target != archHubDir && !strings.HasPrefix(target, archHubDir+"/") { // a path of the user's own is not ours to mount
		return hubMount{source: mount.source, at: mount.at}, false, nil
	}
	home, _ := os.UserHomeDir()
	mount.source, mount.at = filepath.Join(home, ".reposwarm", "arch-hub"), archHubDir
	mount.lines = mountLine(mount.source, archHubDir) + "\n"
	return mount, noFile == nil, nil
}

// nestedVars is composeVars for values that hold a variable too.
func nestedVars(dotEnv *envFile) func(string) (string, bool) {
	plain := composeVars(dotEnv)
	return func(key string) (string, bool) {
		value, set := plain(key)
		if full, err := interpolate(value, plain); err == nil {
			value = full
		}
		return value, set
	}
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
	hubPath := path.Clean(cmp.Or(workerEnv.get("ARCH_HUB_LOCAL_PATH"), archHubDir))
	switch {
	case mode == "" && url == "":
		return ""
	case mount.source != "" && !mount.isVolume():
		return mount.source + strings.TrimPrefix(hubPath, mount.at)
	case mode == "local":
		return hubPath + " in the worker"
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

// dataVolume is the volume of the worker's /data, and lostHubVolume its name in docker.
const (
	dataVolume    = "config-data"
	lostHubVolume = "reposwarm_" + dataVolume
)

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
	if err == nil && replace && mount.source == dataVolume {
		hubPath := path.Clean(workerEnv.get("ARCH_HUB_LOCAL_PATH"))
		err = fmt.Errorf("your results are in the Docker volume %s, which a replace deletes. See them, and copy what you need: %s. Then name a folder: reposwarm config arch-hub local <path>",
			lostHubVolume, strings.Replace(lostHubLook, "/old/arch-hub", "/old"+strings.TrimPrefix(hubPath, mount.at), 1))
	} else if err == nil && replace && mount.isVolume() {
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
