package commands

import (
	"sort"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// sayRemovedKeys names the keys whose old value a provider command removed from
// worker.env and says how to set again those that are saved nowhere else.
// removed maps each key to that value, which is never shown.
// provider is the one that is in use now.
// isSwitch says that it was another one before.
func sayRemovedKeys(removed map[string]string, provider string, isSwitch bool) {
	saved := savedProviderConfig()
	var names, lost []string
	for key, value := range removed {
		value = strings.Trim(value, `"'`)
		if value == "" || key == "CLAUDE_CODE_USE_BEDROCK" || key == "CLAUDE_PROVIDER" {
			continue // not the user's: every switch to bedrock writes them
		}
		names = append(names, key)
		if !savedInConfig(saved, provider, key, value) {
			lost = append(lost, key)
		}
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	sort.Strings(lost)
	say("note", "Old values removed from worker.env: "+strings.Join(names, ", "))
	if len(lost) > 0 {
		how := "set it"
		if isSwitch {
			how = "switch back and set it"
		}
		say("warning", "Not saved anywhere else: "+strings.Join(lost, ", ")+". To use one again, "+how+": reposwarm config worker-env set <KEY> <value>")
	}
}

func savedProviderConfig() config.ProviderConfig {
	cfg, err := config.LoadFile()
	if err != nil {
		return config.ProviderConfig{}
	}
	return cfg.ProviderConfig
}

// isSavedPairValue reports whether a key or URL of the worker is one of the config.
func isSavedPairValue(saved config.ProviderConfig, value string) bool {
	value = unquoted(value)
	return value == saved.APIKey || value == saved.ProxyKey || sameAddress(value, saved.ProxyURL)
}

// savedInConfig reports whether the CLI config holds the value too. A value of
// the provider in use does not count: this command replaced it in the config,
// or is about to.
func savedInConfig(saved config.ProviderConfig, provider, key, value string) bool {
	switch key {
	case "ANTHROPIC_API_KEY":
		return (value == saved.APIKey && provider != string(config.ProviderAnthropic)) ||
			(value == saved.ProxyKey && provider != string(config.ProviderLiteLLM))
	case "ANTHROPIC_BASE_URL":
		return value == saved.ProxyURL
	case "AWS_PROFILE":
		return value == saved.AWSProfile
	}
	return false
}

// providerInFile returns the provider a worker.env was written for. It can
// differ from the config: 'config set provider' changes only the config.
func providerInFile(env map[string]string) string {
	switch {
	case env["CLAUDE_CODE_USE_BEDROCK"] == "1":
		return string(config.ProviderBedrock)
	case env["ANTHROPIC_BASE_URL"] != "":
		return string(config.ProviderLiteLLM)
	}
	return string(config.ProviderAnthropic)
}
