package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
)

// syncComposeVar makes a setting that was written to worker.env reach the
// containers of a Docker install (see bootstrap.ComposeDefaults), and says
// what the user must still do. An empty value removes the setting. Any other
// key, and an install without Docker, is left alone.
//
// before is the value worker.env had. chosen says that the user named value in
// this command. When they did not, a different value in temporal/.env stays:
// it came from the shell at install time, or was set by hand.
func syncComposeVar(composeDir, key, before, value string, chosen bool) {
	def, ok := bootstrap.ComposeDefaults[key]
	if _, err := os.Stat(filepath.Join(composeDir, "docker-compose.yml")); err != nil || !ok {
		return
	}
	inFile, err := bootstrap.ReadComposeEnv(composeDir, key)
	if err != nil {
		say("warning", fmt.Sprintf("Could not read temporal/.env, so the containers may not get %s: %v", key, err))
		return
	}
	old, wanted := orDefault(inFile, def), orDefault(value, def)

	if inFile != "" && inFile != before && old != wanted && !chosen {
		fix := "reposwarm config worker-env set " + key + " " + wanted
		if key == "AWS_REGION" {
			fix = "reposwarm config provider set bedrock --region " + wanted
		}
		say("warning", fmt.Sprintf("The containers use %s=%s from temporal/.env, not %s. To change it: %s", key, old, wanted, fix))
		return
	}
	if inFile != value {
		if err := bootstrap.WriteComposeEnv(composeDir, key, value); err != nil {
			say("warning", fmt.Sprintf("Could not write temporal/.env, so the containers keep %s=%s: %v", key, old, err))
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
