package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// workerEnvFile returns the settings in worker/.env as the API reads them when
// it starts the worker (reposwarm-api, src/routes/services.ts and workers.ts):
// quotes stay, the last of two lines wins, and a key that is not a setting of
// the worker is left out, because it could make the worker's tools run a
// command. Names are shown, values never.
func workerEnvFile(path string, cfg *Config) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the worker's settings: %w", err)
	}
	vars := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if key, value, found := strings.Cut(line, "="); found && key != "" && line[0] != '#' {
			vars[key] = strings.TrimSpace(value)
		}
	}
	var env, leftOut, differ []string
	for key, value := range vars {
		if !config.WorkerEnvKeyAllowed(key) || strings.ContainsFunc(value, breaksLine) {
			leftOut = append(leftOut, key)
			continue
		}
		env = append(env, key+"="+value)
		if saved, ok := cfg.ProviderEnvVars[key]; ok && saved != value {
			differ = append(differ, key)
		}
	}
	// On stderr: with --json only the result goes to stdout.
	note := func(names []string, text string) {
		if len(names) > 0 {
			slices.Sort(names)
			fmt.Fprintf(os.Stderr, "  ℹ %s %s: %q\n", path, text, names)
		}
	}
	note(leftOut, "has lines that the worker does not get, they are not settings of RepoSwarm")
	note(differ, "wins over 'reposwarm config' for")
	return env, nil
}

func breaksLine(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }
