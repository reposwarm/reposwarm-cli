package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
)

// isComposeVar reports the worker settings that docker-compose.yml passes to
// the containers as ${KEY:-default}. Compose fills them in from the shell or
// from temporal/.env, and the result wins over worker.env.
func isComposeVar(key string) bool {
	return key == "AWS_REGION" || key == "DYNAMODB_TABLE"
}

// writeComposeVar writes a setting that the user named in this command to
// temporal/.env too, so that it reaches the containers of a Docker install, and
// says what the user must still do. An empty value removes it. Any other key,
// and an install without Docker, is left alone.
func writeComposeVar(composeDir, key, value string) {
	compose, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err != nil || !isComposeVar(key) {
		return
	}
	old, err := bootstrap.ReadComposeEnv(composeDir, key)
	if err == nil && old != value {
		err = bootstrap.WriteComposeEnv(composeDir, key, value)
	}
	if err != nil {
		say("warning", fmt.Sprintf("Could not write temporal/.env, so the containers do not get %s=%s: %v. Set it there by hand", key, value, err))
		return
	}
	if old != value {
		say("note", fmt.Sprintf("The API container gets the new %s after: reposwarm restart api", key))
	}
	if value == "" {
		return
	}
	if setsItself(string(compose), key, value) {
		say("warning", fmt.Sprintf("docker-compose.yml sets %s itself, so a container with such a line keeps that value. Change it there too", key))
	}
	if inShell, set := os.LookupEnv(key); set && inShell != value {
		say("warning", fmt.Sprintf("%s=%s in this shell wins over %s when containers are started from it. Run 'unset %s', then: reposwarm restart worker",
			key, inShell, value, key))
	}
}

// setsItself reports whether docker-compose.yml gives key a fixed value other
// than wanted, instead of taking it from .env ("$KEY" or "${KEY...}").
func setsItself(compose, key, wanted string) bool {
	line := regexp.MustCompile(`(?m)^[ \t]*(?:- *)?["']?` + key + `["']?[ \t]*[=:][ \t]*["']?([^\s"'#]+)`)
	for _, found := range line.FindAllStringSubmatch(compose, -1) {
		if value := found[1]; !strings.HasPrefix(value, "$") && value != wanted {
			return true
		}
	}
	return false
}

// unsetComposeVar follows a removal from worker.env, where the setting had the
// value before. The same value in temporal/.env goes too. Another one stays: it
// can come from the shell at install time, or be set by hand.
func unsetComposeVar(composeDir, key, before string) {
	inFile, err := bootstrap.ReadComposeEnv(composeDir, key)
	if !isComposeVar(key) || err != nil || inFile == "" {
		return
	}
	if inFile == before {
		writeComposeVar(composeDir, key, "")
		return
	}
	say("warning", fmt.Sprintf("The containers still use %s=%s from temporal/.env. To change it: reposwarm config worker-env set %s <value>", key, inFile, key))
}

// sayOtherRegion speaks up when the user named no region and the saved one is
// not what the containers use. Nothing is written.
func sayOtherRegion(composeDir, saved string) {
	inFile, err := bootstrap.ReadComposeEnv(composeDir, "AWS_REGION")
	if err != nil || inFile == saved || (inFile == "" && saved == "us-east-1") {
		return // with no line in .env, docker-compose.yml gives us-east-1
	}
	say("warning", fmt.Sprintf("The saved region is %s, but the containers take theirs from temporal/.env, which has %s. To use the saved one: reposwarm config provider set bedrock --region %s",
		saved, orDefault(inFile, "none"), saved))
}
