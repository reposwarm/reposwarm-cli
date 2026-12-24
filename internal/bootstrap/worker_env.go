package bootstrap

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// Settings that say which provider the worker uses, and with what. AWS_DEFAULT_REGION
// is not one: the worker calls Bedrock in AWS_REGION, which the config always gives.
var (
	endpointKeys = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"}
	awsLoginKeys = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN",
		"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_BEARER_TOKEN_BEDROCK"}
	providerKeys = slices.Concat(endpointKeys, awsLoginKeys, []string{
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_PROVIDER", "AWS_REGION",
		"ANTHROPIC_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "CLAUDE_MODEL", "MODEL", "MODEL_ID",
		"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"})
)

// takenFromFile is the rule for provider settings in worker/.env. The config
// decides the provider and its own values win. The file only adds one whole set
// that the config does not have, and only when that set is surely the provider's:
//
//	provider   taken from the file         not taken when
//	anthropic  the key                     the file has a URL too, or it is the saved proxy key
//	litellm    the URL and its key         one of the two is missing, or it is the saved Anthropic key
//	bedrock    the login of the auth       half of a key pair, iam-role
//	           method in the config
//
// All else stays out, models too: a name does not tell which provider it is for.
func takenFromFile(saved config.ProviderConfig, file map[string]string) []string {
	key, hasURL := unquote(file["ANTHROPIC_API_KEY"]), file["ANTHROPIC_BASE_URL"] != ""
	switch saved.Provider {
	case config.ProviderAnthropic:
		if saved.APIKey == "" && key != "" && !hasURL && key != saved.ProxyKey {
			return []string{"ANTHROPIC_API_KEY"}
		}
	case config.ProviderLiteLLM:
		if saved.ProxyURL == "" && saved.ProxyKey == "" && key != "" && hasURL && key != saved.APIKey {
			return endpointKeys
		}
	case config.ProviderBedrock:
		bearer, pair, profile := []string{"AWS_BEARER_TOKEN_BEDROCK"}, []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, []string{"AWS_PROFILE"}
		var logins [][]string
		switch saved.BedrockAuth {
		case config.BedrockAuthAPIKeys:
			logins = [][]string{bearer}
		case config.BedrockAuthAccessKeys, config.BedrockAuthLongTermKeys:
			logins = [][]string{pair}
		case config.BedrockAuthProfile, config.BedrockAuthSSO:
			if saved.AWSProfile == "" {
				logins = [][]string{profile}
			}
		case "": // not chosen: what the worker would pick
			logins = [][]string{bearer, pair, profile}
		}
		for _, login := range logins {
			if !slices.ContainsFunc(login, func(k string) bool { return file[k] == "" }) {
				return login
			}
		}
	}
	return nil
}

// workerEnv returns the environment of a worker that the CLI starts: the shell,
// then the config, then worker/.env, which wins except for provider settings
// (see takenFromFile). The notes name what the file does not give and what it
// changes, never a value. An error means that the worker cannot work.
func workerEnv(installDir string, cfg *Config) (env, notes []string, err error) {
	text, err := readWorkerEnv(installDir)
	if err != nil {
		return nil, nil, err
	}
	settings := workerSettings(cfg)
	file, unknown := parseWorkerEnv(text)
	if len(unknown) > 0 {
		notes = append(notes, "worker/.env: the worker does not get "+showNames(unknown)+": not a setting that RepoSwarm passes on, or a control character in the value")
	}
	shell, saved := os.Environ(), cfg.Provider
	if saved.Provider != "" {
		taken := takenFromFile(saved, file)
		for _, set := range [][]string{endpointKeys, awsLoginKeys} {
			if slices.ContainsFunc(taken, func(key string) bool { return slices.Contains(set, key) }) {
				// The file gives this set whole: nothing of the shell may mix in.
				shell = slices.DeleteFunc(shell, func(line string) bool {
					key, _, _ := strings.Cut(line, "=")
					return slices.Contains(set, key)
				})
				maps.DeleteFunc(settings, func(key, _ string) bool { return slices.Contains(set, key) })
			}
		}
		var unused []string
		for key, value := range file {
			if slices.Contains(providerKeys, key) && !slices.Contains(taken, key) {
				if value != "" && value != settings[key] {
					unused = append(unused, key)
				}
				delete(file, key)
			}
		}
		if len(unused) > 0 {
			notes = append(notes, fmt.Sprintf("worker/.env: not used with %s, the provider in 'reposwarm config': %s. Delete them there, or choose what the worker uses: reposwarm config provider setup", saved.Provider, showNames(unused)))
		}
		if saved.Provider != config.ProviderBedrock && slices.ContainsFunc(unused, func(key string) bool { return slices.Contains(awsLoginKeys, key) }) {
			notes = append(notes, "If the worker needs that AWS login for CodeCommit, set it in the shell before you start the worker")
		}
	}

	var differ []string
	for key, value := range file {
		given, isGiven := settings[key]
		// These two pick the provider, also when the config gives no value.
		picks := saved.Provider == "" && (key == "CLAUDE_CODE_USE_BEDROCK" || key == "ANTHROPIC_BASE_URL")
		if (isGiven || picks) && value != given {
			differ = append(differ, key)
		}
	}
	if len(differ) > 0 {
		notes = append(notes, "worker/.env wins over 'reposwarm config' for "+showNames(differ)+". To use the config, delete the line there")
	}

	env = slices.Concat(shell, envLines(settings), envLines(file))
	if missing := missingLogin(saved, env); missing != "" {
		return nil, nil, errors.New(strings.Join(append([]string{missing}, notes...), "\n  "))
	}
	return env, notes, nil
}

// missingLogin says what the provider in the config needs and env does not
// have, and how to set it. The worker ends at once without it.
func missingLogin(saved config.ProviderConfig, env []string) string {
	get := func(key string) string {
		for _, line := range slices.Backward(env) { // the last one counts
			if k, value, _ := strings.Cut(line, "="); k == key {
				return value
			}
		}
		return ""
	}
	what, command := "", ""
	switch saved.Provider {
	case config.ProviderAnthropic:
		if get("ANTHROPIC_API_KEY") == "" {
			what, command = "ANTHROPIC_API_KEY", "reposwarm config provider setup --non-interactive --provider anthropic --api-key <key>"
		}
	case config.ProviderLiteLLM:
		if get("ANTHROPIC_BASE_URL") == "" || get("ANTHROPIC_API_KEY") == "" {
			what, command = "proxy URL with its key", "reposwarm config provider setup --non-interactive --provider litellm --proxy-url <url> --proxy-key <key> (any text as key when the proxy wants none)"
		}
	case config.ProviderBedrock:
		// Without a method, or with iam-role, the machine's role can give the login.
		if saved.BedrockAuth != "" && saved.BedrockAuth != config.BedrockAuthIAMRole && !hasAnyAWSCredentials(get, hostAWSDir()) {
			what, command = "AWS login", "put the lines for "+string(saved.BedrockAuth)+" in worker/.env, or choose another way: reposwarm config provider setup"
		}
	}
	if what == "" {
		return ""
	}
	return fmt.Sprintf("the worker would have no %s for %s, the provider in 'reposwarm config'. To set it: %s", what, saved.Provider, command)
}

// workerSettings are what the config gives the worker.
func workerSettings(cfg *Config) map[string]string {
	table := orDefaultStr(cfg.DynamoDBTable, "reposwarm-cache")
	settings := map[string]string{
		"TEMPORAL_SERVER_URL": "localhost:" + orDefaultStr(cfg.TemporalPort, "7233"),
		"TEMPORAL_NAMESPACE":  "default",
		"TEMPORAL_TASK_QUEUE": "investigate-task-queue",
		"AWS_REGION":          orDefaultStr(cfg.Region, "us-east-1"),
		"DYNAMODB_TABLE":      table,
		"DYNAMODB_TABLE_NAME": table,
		"DYNAMODB_ENDPOINT":   "http://localhost:8000",
		"DEFAULT_MODEL":       orDefaultStr(cfg.DefaultModel, config.DefaultModelID),
	}
	maps.Copy(settings, cfg.ProviderEnvVars) // CLAUDE_CODE_USE_BEDROCK, ANTHROPIC_API_KEY and so on
	return settings
}

func envLines(vars map[string]string) []string {
	var lines []string
	for key, value := range vars {
		lines = append(lines, key+"="+value)
	}
	return lines
}
