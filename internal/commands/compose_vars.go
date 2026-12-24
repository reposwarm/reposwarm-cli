package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
)

// syncComposeVar makes a setting that is written to worker.env reach the
// containers of a Docker install (see bootstrap.ComposeDefaults), and says
// what the user must still do. An empty value removes the setting. Any other
// key, and an install without Docker, is left alone.
//
// Another value in temporal/.env is replaced only when replace is true: it can
// come from the shell at install time, or be set by hand.
func syncComposeVar(composeDir, key, value string, replace bool) {
	def, ok := bootstrap.ComposeDefaults[key]
	compose, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err != nil || !ok {
		return
	}
	if strings.Contains(string(compose), key+"=") && !strings.Contains(string(compose), "${"+key) {
		say("warning", fmt.Sprintf("docker-compose.yml sets %s itself, so the containers keep that value. Change it there", key))
		return
	}
	inFile, err := bootstrap.ReadComposeEnv(composeDir, key)
	if err != nil {
		say("warning", fmt.Sprintf("Could not read temporal/.env, so the containers may not get %s: %v", key, err))
		return
	}

	old, wanted := orDefault(inFile, def), orDefault(value, def)
	if inFile != "" && old != wanted && !replace {
		fix := "reposwarm config worker-env set " + key + " " + wanted
		if key == "AWS_REGION" && value != "" {
			fix = "reposwarm config provider set bedrock --region " + wanted
		}
		say("warning", fmt.Sprintf("The containers use %s=%s from temporal/.env, not %s. To change it: %s", key, old, wanted, fix))
		wanted = old
	} else if inFile != value {
		if err := bootstrap.WriteComposeEnv(composeDir, key, value); err != nil {
			say("warning", fmt.Sprintf("Could not write temporal/.env, so the containers keep %s=%s: %v. Set %s=%s there by hand", key, old, err, key, wanted))
			return
		}
	}

	if inShell, set := os.LookupEnv(key); set && orDefault(inShell, def) != wanted {
		say("warning", fmt.Sprintf("%s=%s in this shell wins over %s when containers are started from it. Run 'unset %s', then: reposwarm restart worker",
			key, inShell, wanted, key))
	}
	if old != wanted {
		say("note", fmt.Sprintf("The API container gets %s=%s after: reposwarm restart api", key, wanted))
	}
}

// unsetComposeVar follows a removal from worker.env, where the setting had the
// value before. The same value in temporal/.env goes too, another one stays.
func unsetComposeVar(composeDir, key, before string) {
	inFile, err := bootstrap.ReadComposeEnv(composeDir, key)
	syncComposeVar(composeDir, key, "", err == nil && inFile == before)
}
