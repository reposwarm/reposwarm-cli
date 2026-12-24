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
// because it could make the worker's tools run a command. The notes tell which
// keys were left out and which differ from given, never a value.
func parseWorkerEnv(text string, given []string) (env, notes []string) {
	vars := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimFunc(line, blank)
		if key, value, found := strings.Cut(line, "="); found && key != "" && line[0] != '#' {
			vars[key] = strings.TrimFunc(value, blank)
		}
	}
	var leftOut, differ []string
	for key, value := range vars {
		if !config.WorkerEnvKeyAllowed(key) || strings.ContainsFunc(value, breaksLine) {
			leftOut = append(leftOut, key)
			continue
		}
		env = append(env, key+"="+value)
		sameKey := func(kv string) bool { return strings.HasPrefix(kv, key+"=") }
		// The last two pick the provider, also when the config gives no value.
		matters := slices.ContainsFunc(given, sameKey) || key == "CLAUDE_CODE_USE_BEDROCK" || key == "ANTHROPIC_BASE_URL"
		if matters && !slices.Contains(given, key+"="+value) {
			differ = append(differ, key)
		}
	}
	if len(leftOut) > 0 {
		notes = append(notes, "worker/.env: the worker does not get "+showNames(leftOut)+": not a setting that RepoSwarm passes on, or a control character in the value")
	}
	if len(differ) > 0 {
		notes = append(notes, "worker/.env wins over 'reposwarm config' for "+showNames(differ)+". To use the config, delete the line there")
	}
	return env, notes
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
