package commands

import (
	"sort"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// sayRemovedKeys names the keys whose old value a provider command removed from
// worker.env and says how to set again those that are saved nowhere else.
// removed maps each key to that value, which is never shown.
func sayRemovedKeys(removed map[string]string) {
	saved := config.ProviderConfig{}
	if cfg, err := config.LoadFile(); err == nil {
		saved = cfg.ProviderConfig
	}
	var names, lost []string
	for key, value := range removed {
		if value == "" || key == "CLAUDE_CODE_USE_BEDROCK" || key == "CLAUDE_PROVIDER" {
			continue // not the user's: every switch to bedrock writes them
		}
		names = append(names, key)
		if !comesBack(saved, key, value) {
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
		say("warning", "Not saved anywhere else: "+strings.Join(lost, ", ")+". To use one again, switch back and set it: reposwarm config worker-env set <KEY> <value>")
	}
}

// comesBack reports whether the CLI config holds this value too, so that
// 'config provider set' writes it again after a switch back.
func comesBack(saved config.ProviderConfig, key, value string) bool {
	switch key {
	case "ANTHROPIC_API_KEY":
		return value == saved.APIKey || value == saved.ProxyKey
	case "ANTHROPIC_BASE_URL":
		return value == saved.ProxyURL
	case "AWS_PROFILE":
		usesProfile := saved.BedrockAuth == config.BedrockAuthProfile || saved.BedrockAuth == config.BedrockAuthSSO
		return usesProfile && value == saved.AWSProfile
	}
	return false
}
