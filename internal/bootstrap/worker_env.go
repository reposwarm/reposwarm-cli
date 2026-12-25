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
		"AWS_CREDENTIAL_EXPIRATION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_BEARER_TOKEN_BEDROCK"}
	// With one of these the shell names its own gateway: a key of the file is not for it.
	// The worker's client for Bedrock reads only the second one.
	claudeGateway  = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS"}
	bedrockGateway = []string{"ANTHROPIC_BEDROCK_BASE_URL"}
	providerKeys   = slices.Concat(endpointKeys, awsLoginKeys, []string{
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
//	bedrock    the login of the auth       half of a key pair, a pair with a session token
//	           method in the config        (the worker does not get that), iam-role
//
// Nothing is taken when the shell names a gateway for that provider. unread are the keys of lines
// that the worker does not get, such as "export ANTHROPIC_BASE_URL".
// All else stays out, models too: a name does not tell which provider it is for.
func takenFromFile(saved config.ProviderConfig, file map[string]string, unread []string) []string {
	if len(gatewayOf(saved.Provider, os.Getenv)) > 0 {
		return nil
	}
	key, hasURL := unquote(file["ANTHROPIC_API_KEY"]), unquote(file["ANTHROPIC_BASE_URL"]) != ""
	switch saved.Provider {
	case config.ProviderAnthropic:
		if saved.APIKey == "" && key != "" && !hasURL && !slices.ContainsFunc(unread, isBaseURL) && key != saved.ProxyKey {
			return []string{"ANTHROPIC_API_KEY"}
		}
	case config.ProviderLiteLLM:
		if saved.ProxyURL == "" && saved.ProxyKey == "" && key != "" && hasURL && key != saved.APIKey {
			return endpointKeys
		}
	case config.ProviderBedrock:
		bearer, pair, profile := []string{"AWS_BEARER_TOKEN_BEDROCK"}, []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, []string{"AWS_PROFILE"}
		if slices.Contains(unread, "AWS_SESSION_TOKEN") {
			pair = append(pair, "AWS_SESSION_TOKEN") // never whole
		}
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
			if !slices.ContainsFunc(login, func(k string) bool { return unquote(file[k]) == "" }) {
				return login
			}
		}
	}
	return nil
}

// gatewayOf returns the settings in get that name a gateway for the provider.
func gatewayOf(provider config.Provider, get func(string) string) []string {
	keys := claudeGateway
	if provider == config.ProviderBedrock {
		keys = bedrockGateway
	}
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return get(key) == "" })
}

// notForShellsGateway returns what the shell has for its own gateway, when the
// config or worker/.env sends the worker somewhere else.
func notForShellsGateway(saved config.ProviderConfig, file map[string]string) []string {
	shellURL := os.Getenv("ANTHROPIC_BASE_URL")
	fileURL, inFile := file["ANTHROPIC_BASE_URL"]
	elsewhere := false
	switch saved.Provider {
	case config.ProviderAnthropic:
		elsewhere = saved.APIKey != "" && !isShellsKey(saved.APIKey)
	case config.ProviderLiteLLM:
		elsewhere = saved.ProxyURL != "" && saved.ProxyURL != shellURL ||
			saved.ProxyURL == "" && saved.ProxyKey != "" && !isShellsKey(saved.ProxyKey)
	case "": // an empty line with a key says: not a gateway
		elsewhere = inFile && fileURL != shellURL && (fileURL != "" || file["ANTHROPIC_API_KEY"] != "")
	}
	if shellURL == "" || !elsewhere {
		return nil
	}
	return slices.DeleteFunc(append(slices.Clone(claudeGateway), "ANTHROPIC_API_KEY"), func(key string) bool { return os.Getenv(key) == "" })
}

// isShellsKey tells whether the shell has the same key: then it is for the shell's gateway.
func isShellsKey(key string) bool {
	return key == os.Getenv("ANTHROPIC_API_KEY") || key == os.Getenv("ANTHROPIC_AUTH_TOKEN")
}

// strayKey returns an error when worker/.env, without a provider in the config,
// has a key and the shell a gateway. For whom the key is cannot be told.
func strayKey(file map[string]string, env []string) error {
	key, gateway := "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"
	same := isShellsKey(file[key])
	cure := "put its URL in worker/.env too, as " + gateway + "=<url>"
	if lastValue(env, "CLAUDE_CODE_USE_BEDROCK") == "1" || lastValue(env, "CLAUDE_PROVIDER") == "bedrock" {
		key, gateway = "AWS_BEARER_TOKEN_BEDROCK", "ANTHROPIC_BEDROCK_BASE_URL"
		same = file[key] == os.Getenv(key)
		cure = "set " + key + " in the shell too"
	}
	if file[key] == "" || file[gateway] != "" || lastValue(env, gateway) == "" || same {
		return nil
	}
	return fmt.Errorf("the worker would send %s of worker/.env to the gateway that %s in the shell names. If the key is not for that gateway: unset %s, then run this again. If it is: %s", key, gateway, gateway, cure)
}

// without returns the lines of env that set none of the keys.
func without(env, keys []string) []string {
	return slices.DeleteFunc(env, func(line string) bool {
		key, _, _ := strings.Cut(line, "=")
		return slices.Contains(keys, key)
	})
}

func isBaseURL(key string) bool { return strings.Contains(strings.ToUpper(key), "ANTHROPIC_BASE_URL") }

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
	if method, err := config.ParseBedrockAuth(string(saved.BedrockAuth)); err == nil {
		saved.BedrockAuth = method // an old config can hold an old name, such as "api-key"
	}
	if keys := notForShellsGateway(saved, file); len(keys) > 0 {
		shell = without(shell, keys)
		notes = append(notes, "Not used from the shell: "+showNames(keys)+". They are for a gateway, and 'reposwarm config' or worker/.env sends the worker somewhere else. To use that gateway: reposwarm config provider setup, then choose litellm")
	}
	// An empty line sets nothing: it must not take away what the shell or the config gives.
	maps.DeleteFunc(file, func(_, value string) bool { return value == "" })
	if saved.Provider != "" {
		taken := takenFromFile(saved, file, unknown)
		for _, set := range [][]string{endpointKeys, awsLoginKeys} {
			if slices.ContainsFunc(taken, func(key string) bool { return slices.Contains(set, key) }) {
				// The file gives this set whole: nothing of the shell may mix in.
				shell = without(shell, set)
				maps.DeleteFunc(settings, func(key, _ string) bool { return slices.Contains(set, key) })
			}
		}
		var unused []string
		for key, value := range file {
			if slices.Contains(providerKeys, key) && !slices.Contains(taken, key) {
				if value != settings[key] {
					unused = append(unused, key)
				}
				delete(file, key)
			}
		}
		if len(unused) > 0 {
			notes = append(notes, fmt.Sprintf("worker/.env: not used with %s, the provider in 'reposwarm config': %s. Delete what is old there, or choose what the worker uses: reposwarm config provider setup", saved.Provider, showNames(unused)))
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
	if saved.Provider == "" {
		if err := strayKey(file, env); err != nil {
			return nil, nil, err
		}
	}
	if missing := missingLogin(saved, env); missing != "" {
		return nil, nil, errors.New(strings.Join(append([]string{missing}, notes...), "\n  "))
	}
	return env, notes, nil
}

// lastValue returns the value of key in env. Of two lines the last one counts.
func lastValue(env []string, key string) string {
	for _, line := range slices.Backward(env) {
		if k, value, _ := strings.Cut(line, "="); k == key {
			return value
		}
	}
	return ""
}

// missingLogin says what the provider in the config needs and env does not
// have, and how to set it. The worker ends at once without it.
func missingLogin(saved config.ProviderConfig, env []string) string {
	get := func(key string) string { return lastValue(env, key) }
	if saved.Provider != config.ProviderBedrock && (get("CLAUDE_CODE_USE_BEDROCK") == "1" || get("CLAUDE_PROVIDER") == "bedrock") {
		return "" // the shell sends the worker to Bedrock
	}
	hasAWSLogin := func() bool {
		return get("AWS_SHARED_CREDENTIALS_FILE") != "" || get("AWS_CONFIG_FILE") != "" || hasAnyAWSCredentials(get, hostAWSDir())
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
		if saved.BedrockAuth != "" && saved.BedrockAuth != config.BedrockAuthIAMRole && !hasAWSLogin() {
			what, command = "AWS login", "put the lines for "+string(saved.BedrockAuth)+" in worker/.env. Or, for the role of this machine, run the next command: it deletes the AWS keys and the profile name saved for the worker, and the CLI keeps no copy. reposwarm config provider setup --non-interactive --provider bedrock --auth-method iam-role"
		}
	}
	if what == "" {
		return ""
	}
	blocked := ""
	if gateway := gatewayOf(saved.Provider, get); len(gateway) > 0 {
		blocked = " A key in worker/.env is not used while the shell or the config names a gateway: " + showNames(gateway) + "."
	}
	return fmt.Sprintf("the worker would have no %s for %s, the provider in 'reposwarm config'.%s To set it: %s", what, saved.Provider, blocked, command)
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
