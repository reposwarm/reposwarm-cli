package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// bedrockCredentialKeys are the worker env keys each Bedrock auth method uses.
// iam-role uses none.
var bedrockCredentialKeys = map[config.BedrockAuthMethod][]string{
	config.BedrockAuthAccessKeys: {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"},
	config.BedrockAuthProfile:    {"AWS_PROFILE", "AWS_DEFAULT_PROFILE"},
	config.BedrockAuthSSO:        {"AWS_PROFILE", "AWS_DEFAULT_PROFILE"},
	config.BedrockAuthAPIKeys:    {"AWS_BEARER_TOKEN_BEDROCK"},
}

// credentialsOfOtherMethods returns the credential keys method does not use.
func credentialsOfOtherMethods(method config.BedrockAuthMethod) []string {
	if parsed, err := config.ParseBedrockAuth(string(method)); err == nil {
		method = parsed // an old config can hold "long-term-keys"
	}
	var keys []string
	for _, methodKeys := range bedrockCredentialKeys {
		for _, key := range methodKeys {
			if !slices.Contains(bedrockCredentialKeys[method], key) && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// oldCredentialKeys returns the worker env keys that must go when the user
// chooses an auth method: the AWS SDK uses whatever credential it finds, not
// the one of the chosen method. saved is the method in the config. chosen is
// the one the user named, "" for none. given holds the credentials the user
// gave with it, current the worker env as far as it is known.
//
// With the same method and no credential given, nothing goes.
func oldCredentialKeys(saved, chosen config.BedrockAuthMethod, given, current map[string]string) []string {
	if parsed, err := config.ParseBedrockAuth(string(saved)); err == nil {
		saved = parsed // an old config can hold "long-term-keys"
	}
	if chosen == "" || (chosen == saved && len(given) == 0) {
		return nil
	}
	keys := credentialsOfOtherMethods(chosen)
	// A session token is only valid with the key pair it came with.
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		if value, ok := given[key]; ok && value != current[key] {
			return append(keys, "AWS_SESSION_TOKEN")
		}
	}
	return keys
}

// dropOldCredentials removes the credentials that oldCredentialKeys names from
// the worker env: from worker.env in composeDir ("" without Docker) and from
// the env behind the API (client is nil when there is none). It returns the
// keys the worker can still find. The next run sees no change of method, so
// it would not remove them: the user is told how to.
func dropOldCredentials(composeDir string, client *api.Client, saved, chosen config.BedrockAuthMethod, given map[string]string) (left []string) {
	var env map[string]string
	envPath := filepath.Join(composeDir, "worker.env")
	if composeDir != "" {
		env = readEnvLines(envPath)
	}
	keys := oldCredentialKeys(saved, chosen, given, env)
	if len(keys) == 0 {
		return nil
	}

	var notRemoved []string
	for _, key := range keys {
		if client != nil {
			var resp any
			if err := client.Delete(ctx(), "/workers/worker-1/env/"+api.PathSegment(key), &resp); err == nil {
				continue
			} else if composeDir != "" {
				client = nil // with Docker the API only has a copy: do not wait for it again
			}
		}
		notRemoved = append(notRemoved, key)
	}

	if composeDir == "" {
		left = notRemoved
		if len(left) < len(keys) {
			say("note", "Old AWS credentials are removed from the worker env.")
		}
	} else {
		var removed []string
		for _, key := range keys {
			if _, ok := env[key]; ok {
				delete(env, key)
				removed = append(removed, key)
			}
		}
		if len(removed) == 0 {
			return nil
		}
		if err := writeWorkerEnvMap(envPath, env); err != nil {
			left = removed
		} else {
			say("note", "Removed the old AWS credentials from worker.env: "+strings.Join(removed, ", "))
		}
	}

	if len(left) > 0 {
		say("warning", "Old AWS credentials were not removed, so the worker may still use them. Remove each one that is set, then restart the worker:")
		for _, key := range left {
			say("note", "  reposwarm config worker-env unset "+key)
		}
	}
	return left
}

// checkBedrockCredentials looks at a Docker install after a Bedrock command
// and says what keeps the worker from using the saved auth method.
func checkBedrockCredentials(composeDir string, method config.BedrockAuthMethod) {
	env := readEnvLines(filepath.Join(composeDir, "worker.env"))
	var others []string
	for _, key := range credentialsOfOtherMethods(method) {
		if env[key] != "" {
			others = append(others, key)
		}
	}
	if len(others) > 0 {
		say("warning", fmt.Sprintf("The auth method is %s, but worker.env also holds %s, and the worker can use that instead. To remove one: reposwarm config worker-env unset <KEY>",
			orDefault(string(method), "iam-role"), strings.Join(others, ", ")))
	}

	if method != config.BedrockAuthProfile && method != config.BedrockAuthSSO {
		return
	}
	compose, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err == nil && !strings.Contains(string(compose), bootstrap.AWSContainerDir) {
		say("warning", "The worker does not see ~/.aws, so it cannot use a profile. Unless mountAwsDir is off, this mounts it: reposwarm upgrade all")
	}
}
