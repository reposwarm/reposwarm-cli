package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// portEntry matches a compose short-syntax port entry, e.g. `- "5432:5432"`,
// `- "${API_PORT:-3000}:3000"` or `- "127.0.0.1:8000:8000"`.
// Group 2 is a host IP already present (then group 3 is the rest).
var portEntry = regexp.MustCompile(`^(\s+- )"?((?:[0-9.]+|\[[0-9a-fA-F:.]+\]):)?((?:\$\{[A-Z_]+(?::-[0-9]+)?\}|[0-9]+):[0-9]+(?:/tcp|/udp)?)"?\s*$`)

// fakeKeyLines are the made-up AWS keys older CLI releases wrote into the
// api, worker and ui services.
var fakeKeyLines = map[string]bool{
	"- AWS_ACCESS_KEY_ID=${AWS_ACCESS_KEY_ID:-fakeAccessKey}":         true,
	"- AWS_SECRET_ACCESS_KEY=${AWS_SECRET_ACCESS_KEY:-fakeSecretKey}": true,
}

// SecureExistingCompose updates a docker-compose.yml written by an older CLI
// release in place, keeping every other line (extra services, mounts, edits):
// the API and web page ports are bound to bindAddress, other port entries
// with no host IP to 127.0.0.1, the fake AWS key lines are removed, the worker
// gets the start command that sets a dummy key only when it has no real AWS
// credentials, and ~/.aws is mounted read-only into the worker when it exists.
// AWS keys an old .env passed to the containers move to worker.env so they
// keep working. It reports whether the compose file changed.
func SecureExistingCompose(installDir, bindAddress string) (bool, error) {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	bind, err := config.NormalizeBindAddress(bindAddress)
	if err != nil {
		return false, err
	}
	composePath := filepath.Join(composeDir, "docker-compose.yml")
	data, err := os.ReadFile(composePath)
	if err != nil {
		return false, fmt.Errorf("reading docker-compose.yml: %w", err)
	}
	orig := string(data)
	hadFakeKeys := false
	var out []string
	service := ""
	workerHasCommand := serviceHasKey(orig, "worker", "command")
	for _, line := range strings.Split(orig, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(trimmed, ":") {
			service = strings.TrimSuffix(trimmed, ":")
		} else if line != "" && !strings.HasPrefix(line, " ") {
			service = ""
		}
		if fakeKeyLines[trimmed] {
			hadFakeKeys = true
			continue
		}
		if m := portEntry.FindStringSubmatch(line); m != nil && service != "" {
			// The API and web page follow bindAddress; other services get
			// 127.0.0.1 only when they have no host IP (a user's own choice
			// for them is kept).
			if service == "api" || service == "ui" {
				line = fmt.Sprintf(`%s"%s:%s"`, m[1], composeHost(bind), m[3])
			} else if m[2] == "" {
				line = fmt.Sprintf(`%s"%s:%s"`, m[1], composeHost(internalBind), m[3])
			}
		}
		out = append(out, line)
		if line == "  worker:" && !workerHasCommand {
			out = append(out, workerCommandBlock()...)
			workerHasCommand = true
		}
	}
	updated := strings.Join(out, "\n")
	if hadFakeKeys {
		if err := migrateDotEnvAWS(composeDir); err != nil {
			return false, err
		}
	}
	if updated != orig {
		if err := os.WriteFile(composePath, []byte(updated), 0644); err != nil {
			return false, fmt.Errorf("writing docker-compose.yml: %w", err)
		}
	}
	if dir := hostAWSDir(); dir != "" && !strings.Contains(updated, ":/home/app/.aws") {
		if err := UpdateComposeWorkerMount(installDir, dir, "/home/app/.aws:ro"); err != nil {
			return true, err
		}
		return true, nil
	}
	return updated != orig, nil
}

// serviceHasKey reports whether a compose service block has a 4-space key.
func serviceHasKey(compose, service, key string) bool {
	in := false
	for _, line := range strings.Split(compose, "\n") {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
			in = strings.TrimSpace(line) == service+":"
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			in = false
		}
		if in && strings.HasPrefix(line, "    "+key+":") {
			return true
		}
	}
	return false
}

// workerCommandBlock is the worker `command:` of TemporalComposeLocalWith.
func workerCommandBlock() []string {
	lines := []string{"    command:", "      - /bin/sh", "      - -c", "      - |"}
	for _, l := range strings.Split(strings.TrimRight(workerDummyAWSScript, "\n"), "\n") {
		lines = append(lines, "        "+strings.ReplaceAll(l, "$", "$$"))
	}
	return lines
}

// migrateDotEnvAWS moves the AWS keys an old .env fed into the removed
// `${AWS_ACCESS_KEY_ID:-fakeAccessKey}` lines into worker.env (unless
// worker.env already names an identity), and drops them from .env.
func migrateDotEnvAWS(composeDir string) error {
	envPath := filepath.Join(composeDir, ".env")
	data, err := os.ReadFile(envPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	vals := map[string]string{}
	var keep []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '='); i > 0 {
			k := strings.TrimSpace(line[:i])
			if k == "AWS_ACCESS_KEY_ID" || k == "AWS_SECRET_ACCESS_KEY" {
				vals[k] = line[i+1:]
				continue
			}
		}
		keep = append(keep, line)
	}
	if len(vals) == 0 {
		return nil
	}
	if err := mergeHostAWSIntoWorkerEnv(filepath.Join(composeDir, "worker.env"), func(k string) string { return vals[k] }); err != nil {
		return err
	}
	return os.WriteFile(envPath, []byte(strings.Join(keep, "\n")), 0600)
}
