package bootstrap

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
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
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return get(key) == "" || IsNoGateway(get(key)) })
}

// vendorHost is Anthropic itself, or Bedrock. Other names below amazonaws.com can
// be anyone's gateway, such as a load balancer.
var vendorHost = regexp.MustCompile(`^(api\.anthropic\.com|([a-z0-9-]+\.)?bedrock-runtime(-fips)?\.[a-z0-9-]+\.(vpce\.)?amazonaws\.com)$`)

// IsNoGateway reports whether a base URL is the vendor's own address.
func IsNoGateway(text string) bool {
	u, err := url.Parse(text)
	return err == nil && vendorHost.MatchString(u.Hostname())
}

// keepApart keeps a key away from a gateway that it is not for. given is what
// the config and worker/.env give the worker; direct says that worker/.env sends
// its key to Anthropic. It returns what of the shell must stay out: the shell's
// gateway and its keys when the worker goes somewhere else. It is an error when
// the worker would go to the shell's gateway with a key that is not the shell's:
// for whom that key is cannot be told.
func keepApart(saved config.ProviderConfig, given map[string]string, direct bool) (out []string, err error) {
	inShell := func(keys ...string) []string {
		return slices.DeleteFunc(keys, func(key string) bool { return os.Getenv(key) == "" })
	}
	either := func(key string) string { return cmp.Or(given[key], os.Getenv(key)) }
	set := inShell("ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS")
	shellURL, key, ownURL := os.Getenv("ANTHROPIC_BASE_URL"), given["ANTHROPIC_API_KEY"], given["ANTHROPIC_BASE_URL"]

	if either("CLAUDE_CODE_USE_BEDROCK") == "1" || either("CLAUDE_PROVIDER") == "bedrock" {
		bearer := given["AWS_BEARER_TOKEN_BEDROCK"]
		if gateway := os.Getenv("ANTHROPIC_BEDROCK_BASE_URL"); gateway != "" && !IsNoGateway(gateway) {
			if bearer != "" && bearer != os.Getenv("AWS_BEARER_TOKEN_BEDROCK") {
				return nil, notTold("AWS_BEARER_TOKEN_BEDROCK", "ANTHROPIC_BEDROCK_BASE_URL", "set the key in the shell too")
			}
			return nil, nil // its headers can be in the shell
		}
		if shellURL == "" {
			return nil, nil
		}
		return set, nil
	}

	// A key that the config has for the other provider.
	others := map[config.Provider]string{config.ProviderAnthropic: saved.ProxyKey, config.ProviderLiteLLM: saved.APIKey}[saved.Provider]
	switch {
	case shellURL != "" && (direct || ownURL != "" && strings.TrimRight(unquote(ownURL), "/") != strings.TrimRight(shellURL, "/")):
		if saved.Provider == "" && key == "" && len(inShell("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN")) > 0 {
			return nil, errors.New("the worker would have no key for the gateway in worker/.env: the key in the shell is for another one, which ANTHROPIC_BASE_URL in the shell names. Put ANTHROPIC_API_KEY=<key> in worker/.env, or unset ANTHROPIC_BASE_URL, then run this again")
		}
		return set, nil
	case shellURL == "" || saved.Provider != config.ProviderLiteLLM && IsNoGateway(shellURL):
		if key == "" && others != "" && os.Getenv("ANTHROPIC_API_KEY") == others {
			return []string{"ANTHROPIC_API_KEY"}, nil
		}
	case ownURL == "" && key != "" && key != os.Getenv("ANTHROPIC_API_KEY") && key != os.Getenv("ANTHROPIC_AUTH_TOKEN"):
		return nil, notTold("ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "reposwarm config provider setup --non-interactive --provider litellm --proxy-url <url> --proxy-key <key>")
	}
	return nil, nil
}

func notTold(key, gateway, cure string) error {
	unset := []string{gateway}
	for _, name := range claudeGateway { // a token and headers of the gateway go with its URL
		if gateway == "ANTHROPIC_BASE_URL" && name != gateway && os.Getenv(name) != "" {
			unset = append(unset, name)
		}
	}
	return fmt.Errorf("the worker would send %s of 'reposwarm config' or worker/.env to the gateway that %s in the shell names, and that key is not the shell's. If the key is not for that gateway: unset %s, then run this again. If it is: %s", key, gateway, strings.Join(unset, " "), cure)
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
	fileURL, hasLine := file["ANTHROPIC_BASE_URL"]
	direct := saved.Provider == "" && hasLine && fileURL == "" && file["ANTHROPIC_API_KEY"] != ""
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

	given := maps.Clone(settings)
	maps.Copy(given, file)
	out, err := keepApart(saved, given, direct)
	if err != nil {
		return nil, nil, err
	}
	if len(out) > 0 {
		shell = without(shell, out)
		notes = append(notes, "Not used from the shell: "+showNames(out)+". It is for another gateway or provider than the worker uses. See 'reposwarm config show' and worker/.env")
	}

	env = slices.Concat(shell, envLines(given))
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
