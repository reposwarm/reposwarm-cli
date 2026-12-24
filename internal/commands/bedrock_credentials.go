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
	// The AWS SDK prefers AWS_DEFAULT_PROFILE to the AWS_PROFILE given now.
	if _, ok := given["AWS_PROFILE"]; ok {
		keys = append(keys, "AWS_DEFAULT_PROFILE")
	}
	return keys
}

// dropOldCredentials removes the credentials that oldCredentialKeys names from
// the worker env: from worker.env in composeDir, or without Docker (composeDir
// is "") from the env behind the API (client is nil when there is none). It
// returns the keys the worker may still find. The next run sees no change of
// method and would not remove them, so the user is told how to.
func dropOldCredentials(composeDir string, client *api.Client, saved, chosen config.BedrockAuthMethod, given map[string]string) (left []string) {
	var removed []string
	if composeDir == "" {
		removed, left = dropFromWorkerAPI(client, oldCredentialKeys(saved, chosen, given, nil))
	} else {
		envPath := filepath.Join(composeDir, "worker.env")
		keys := oldCredentialKeys(saved, chosen, given, readEnvLines(envPath))
		removed, left = dropFromWorkerEnvFile(envPath, keys)
		// The API has a copy that only its own answers use, so nothing is said.
		dropFromWorkerAPI(client, keys)
	}
	if len(removed) > 0 {
		say("note", "Removed the old AWS credentials from the worker env: "+strings.Join(removed, ", ")+". The CLI keeps no copy of an AWS key or token")
	}
	if len(left) > 0 {
		say("warning", "Old AWS credentials were not removed, so the worker may still use them. Remove each one that is set, then restart the worker:")
		for _, key := range left {
			say("note", "  "+unsetCommand(key))
		}
	}
	return left
}

func unsetCommand(key string) string {
	return "reposwarm config worker-env unset " + key
}

func dropFromWorkerEnvFile(path string, keys []string) (removed, left []string) {
	env := readEnvLines(path)
	for _, key := range keys {
		if _, ok := env[key]; ok {
			delete(env, key)
			removed = append(removed, key)
		}
	}
	if len(removed) == 0 {
		return nil, nil
	}
	if err := writeWorkerEnvMap(path, env); err != nil {
		return nil, removed
	}
	return removed, nil
}

func dropFromWorkerAPI(client *api.Client, keys []string) (removed, left []string) {
	if client == nil || len(keys) == 0 {
		return nil, keys
	}
	present, err := workerEnvBehindAPI(client)
	if err != nil {
		return nil, keys
	}
	for _, key := range keys {
		if _, ok := present[key]; !ok {
			continue
		}
		var resp any
		if err := client.Delete(ctx(), "/workers/worker-1/env/"+api.PathSegment(key), &resp); err != nil {
			left = append(left, key)
		} else {
			removed = append(removed, key)
		}
	}
	return removed, left
}

// checkBedrockCredentials says what keeps the worker from using the saved auth
// method: a credential of another one, or a profile it cannot read.
func checkBedrockCredentials(composeDir string, client *api.Client, method config.BedrockAuthMethod) {
	present := map[string]string{}
	if composeDir != "" {
		present = readEnvLines(filepath.Join(composeDir, "worker.env"))
	} else if client != nil {
		present, _ = workerEnvBehindAPI(client) // unknown when it fails
	}
	var others []string
	for _, key := range credentialsOfOtherMethods(method) {
		if present[key] != "" {
			others = append(others, key)
		}
	}
	if len(others) > 0 {
		say("warning", fmt.Sprintf("The auth method is %s, but the worker env also holds %s, and the worker can use that instead. To remove one: %s",
			orDefault(string(method), "iam-role"), strings.Join(others, ", "), unsetCommand("<KEY>")))
	}

	if composeDir == "" || (method != config.BedrockAuthProfile && method != config.BedrockAuthSSO) {
		return
	}
	compose, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err == nil && !strings.Contains(string(compose), bootstrap.AWSContainerDir) {
		say("warning", "The worker does not see ~/.aws, so it cannot use a profile. If this machine has ~/.aws and mountAwsDir is not off, this mounts it: reposwarm upgrade all")
	}
}
