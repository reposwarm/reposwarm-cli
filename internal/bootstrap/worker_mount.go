package bootstrap

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ErrMountForm is a readable docker-compose.yml with volumes that cannot be edited.
var ErrMountForm = errors.New("the worker's volumes are written in a way that this command cannot edit")

// UpdateComposeWorkerMount makes hostPath the worker's only mount at
// containerPath in docker-compose.yml.
func UpdateComposeWorkerMount(installDir, hostPath, containerPath string) error {
	if strings.Contains(hostPath, ":") {
		return fmt.Errorf("docker cannot mount a folder with \":\" in its path: %s", hostPath)
	}
	mount := shortSyntax(hostPath, containerPath)
	return changeWorkerMount(installDir, containerPath, mount,
		"Put this in the volumes of the worker, as the only entry for "+containerPath+", and run the command again: "+volumeEntry(mount))
}

// RemoveComposeWorkerMount removes the worker's mounts at containerPath from
// docker-compose.yml.
func RemoveComposeWorkerMount(installDir, containerPath string) error {
	return changeWorkerMount(installDir, containerPath, "",
		"Take the entry for "+containerPath+" out of the volumes of the worker, and run the command again")
}

// shortSyntax is a mount as docker reads it. A "$" in a folder name is no variable.
func shortSyntax(hostPath, containerPath string) string {
	return strings.ReplaceAll(hostPath, "$", "$$") + ":" + containerPath
}

// volumeEntry is the line for a mount in the volumes, with quotes when it needs them.
func volumeEntry(mount string) string {
	text, _ := yaml.Marshal([]string{mount})
	return strings.TrimSpace(string(text))
}

// changeWorkerMount writes what editWorkerMount returns. byHand tells the user
// what to do when the file has a form that cannot be edited.
func changeWorkerMount(installDir, target, mount, byHand string) error {
	composePath := filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	compose, err := os.ReadFile(composePath)
	if err != nil {
		return fmt.Errorf("reading docker-compose.yml: %w", err)
	}
	edited, err := editWorkerMount(compose, target, mount)
	if err != nil {
		return fmt.Errorf("docker-compose.yml was not changed: %w. %s", err, byHand)
	}
	if bytes.Equal(edited, compose) {
		return nil
	}
	if behind, err := filepath.EvalSymlinks(composePath); err == nil {
		composePath = behind // write the file behind a link, keep the link
	}
	mode := fileMode(composePath, 0644)
	if mode&0o200 == 0 {
		return errors.New("docker-compose.yml was not changed: it is read-only")
	}
	return writeFileAtomic(composePath, edited, mode)
}

// editWorkerMount puts mount in the place of the worker's mounts at target, or
// only removes them when mount is empty. The parsed file says which lines those
// are. The result is parsed too: when anything else differs, it is an error.
func editWorkerMount(compose []byte, target, mount string) ([]byte, error) {
	compose = mendMount(compose)
	root, err := composeRoot(compose)
	if err != nil {
		return nil, err
	}
	services := mapGet(root, "services")
	worker := mapGet(services, "worker")
	volumes := mapGet(worker, "volumes")
	var items, old []*yaml.Node
	if volumes != nil {
		items = volumes.Content
	}
	for _, item := range items {
		if _, to := mountParts(item); to == target {
			old = append(old, item)
		}
	}
	switch {
	case mount == "" && len(old) == 0:
		return compose, nil
	case mount != "" && len(old) == 1 && old[0].Value == mount:
		return compose, nil
	case worker == nil || worker.Kind != yaml.MappingNode || len(worker.Content) == 0:
		return nil, errors.New("it has no settings for the worker")
	}

	lines := strings.SplitAfter(string(compose), "\n")
	if lastLine(root) > len(lines) {
		return nil, errors.New("it has line ends that this command does not know")
	}
	var add []string
	at := 0 // add goes after this many lines
	switch {
	case mount == "":
	case volumes == nil:
		indent := strings.Repeat(" ", worker.Content[0].Column-1)
		at, add = mapKey(deref(services), "worker").Line, []string{indent + "volumes:", indent + "  " + volumeEntry(mount)}
	case len(items) == 0:
		key := mapKey(worker, "volumes")
		at, add = key.Line, []string{strings.Repeat(" ", key.Column+1) + volumeEntry(mount)}
	default:
		indent, _, _ := strings.Cut(lines[items[0].Line-1], "-")
		at, add = lastLine(items[len(items)-1]), []string{indent + volumeEntry(mount)}
		if len(old) > 0 {
			at = old[0].Line - 1
		}
	}
	if len(add) > 0 && at == 0 {
		return nil, ErrMountForm // the whole file is on one line
	}
	drop := map[int]bool{}
	for _, item := range old {
		for line := item.Line; line <= lastLine(item); line++ {
			drop[line] = true
		}
	}
	if mount == "" && len(old) == len(items) {
		drop[mapKey(worker, "volumes").Line] = true // docker takes no empty list
	}

	var out strings.Builder
	for i := 0; i <= len(lines); i++ {
		if i > 0 && !drop[i] {
			out.WriteString(lines[i-1])
		}
		if i == at && len(add) > 0 {
			end := "\n"
			if strings.HasSuffix(lines[at-1], "\r\n") {
				end = "\r\n"
			}
			if !strings.HasSuffix(lines[at-1], "\n") {
				out.WriteString(end)
			}
			out.WriteString(strings.Join(add, end) + end)
		}
	}
	edited := []byte(out.String())
	if !onlyMountDiffers(compose, edited, items, old, mount) {
		return nil, ErrMountForm
	}
	return edited, nil
}

// onlyMountDiffers tells that edited holds what compose holds, with mount in the
// place of the old ones.
func onlyMountDiffers(compose, edited []byte, items, old []*yaml.Node, mount string) bool {
	var want, got map[string]any
	if yaml.Unmarshal(compose, &want) != nil || yaml.Unmarshal(edited, &got) != nil {
		return false
	}
	services, _ := want["services"].(map[string]any)
	worker, _ := services["worker"].(map[string]any)
	before, _ := worker["volumes"].([]any)
	if len(before) != len(items) || worker == nil {
		return false
	}
	var volumes []any
	place := func() {
		if mount != "" {
			volumes = append(volumes, mount)
			mount = ""
		}
	}
	for i, item := range items {
		if slices.Contains(old, item) {
			place()
		} else {
			volumes = append(volumes, before[i])
		}
	}
	place()
	if worker["volumes"] = volumes; len(volumes) == 0 {
		delete(worker, "volumes")
	}
	return reflect.DeepEqual(want, got)
}

// composeRoot parses a compose file.
func composeRoot(compose []byte) (*yaml.Node, error) {
	var file yaml.Node
	if err := yaml.Unmarshal(compose, &file); err != nil {
		return nil, fmt.Errorf("it is not valid YAML (%w)", err)
	}
	if len(file.Content) == 0 {
		return nil, errors.New("it is empty")
	}
	return file.Content[0], nil
}

var (
	shortMount = regexp.MustCompile(`^(.*):(/[^:$}]*)(:[^:/]*)?$`)
	// cutMount is a mount of the hub in the middle of an entry of more lines, such
	// as the one for ~/.aws. Earlier releases wrote it there.
	cutMount = regexp.MustCompile(`(?m)^( +- \w+:.*\n)( +- /.+:` + archHubDir + `\r?\n)( +\w+:)`)
)

// mendMount puts the mount of the hub in front of the entry that it cuts in two.
// docker cannot read such a file.
func mendMount(compose []byte) []byte {
	if _, err := composeRoot(compose); err == nil {
		return compose
	}
	mended := cutMount.ReplaceAll(compose, []byte("$2$1$3"))
	if _, err := composeRoot(mended); err != nil {
		return compose
	}
	return mended
}

// mountParts returns the two sides of an entry of the volumes. target is "" when
// it cannot be read, for example because of a variable.
func mountParts(item *yaml.Node) (source, target string) {
	item = deref(item)
	if item.Kind == yaml.MappingNode {
		if from := mapGet(item, "source"); from != nil {
			source = from.Value
		}
		if to := mapGet(item, "target"); to != nil && !strings.Contains(to.Value, "$") {
			target = to.Value
		}
	} else if parts := shortMount.FindStringSubmatch(item.Value); parts != nil {
		source, target = parts[1], parts[2]
	} else if strings.HasPrefix(item.Value, "/") && !strings.ContainsAny(item.Value, ":$") {
		target = item.Value // a volume without a name
	}
	if target != "" {
		target = path.Clean(target)
	}
	return source, target
}
