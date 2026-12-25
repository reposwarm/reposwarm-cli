package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// readWorkerEnv returns the text of worker/.env, or "" without one.
func readWorkerEnv(installDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(installDir, "worker", ".env"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the worker's settings cannot be read: %w", err)
	}
	return string(data), nil
}

// settingName is a key that is safe to show: a line of a longer secret can look
// like a key too.
var settingName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

// parseWorkerEnv reads worker/.env as the API does when it starts the worker
// (reposwarm-api, src/routes/services.ts and workers.ts): quotes stay, the last
// of two lines wins, and a key that is not a setting of the worker is left out,
// because it could make the worker's tools run a command.
func parseWorkerEnv(text string) (env map[string]string, leftOut []string) {
	env = map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimFunc(line, blank)
		if key, value, found := strings.Cut(line, "="); found && key != "" && line[0] != '#' {
			env[key] = strings.TrimFunc(value, blank)
		}
	}
	for key, value := range env {
		if !config.WorkerEnvKeyAllowed(key) || strings.ContainsFunc(value, breaksLine) {
			if unquote(value) != "" { // an empty line gives nothing to miss
				leftOut = append(leftOut, key)
			}
			delete(env, key)
		}
	}
	return env, leftOut
}

func showNames(keys []string) string {
	slices.Sort(keys)
	var shown []string
	for _, key := range keys {
		if settingName.MatchString(key) && len(shown) < 20 {
			shown = append(shown, key)
		}
	}
	if more := len(keys) - len(shown); more > 0 {
		shown = append(shown, fmt.Sprintf("%d more", more))
	}
	return strings.Join(shown, ", ")
}

// blank is what trim removes in JavaScript.
func blank(r rune) bool { return r == '\ufeff' || unicode.IsSpace(r) && r != '\u0085' }

// breaksLine is UNSAFE_ENV_VALUE of the API.
func breaksLine(r rune) bool {
	return r < ' ' || r == '\u007f' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}
