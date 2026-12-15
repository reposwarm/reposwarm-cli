package commands

import (
	"fmt"
	"sort"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// savedModelChecks flags model IDs in the CLI config that the worker rejects
// (retired, never real, or a removed alias). It only reports: it never edits
// the user's config.
func savedModelChecks(cfg *config.Config) []checkResult {
	var results []checkResult
	// Pins first: while a stale pin exists, 'config model set <alias>' resolves
	// to it and fails, so the pin fix has to come before the defaultModel fix.
	aliases := make([]string, 0, len(cfg.ProviderConfig.ModelPins))
	for alias := range cfg.ProviderConfig.ModelPins {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		if reason := config.RetiredModelReason(cfg.ProviderConfig.ModelPins[alias]); reason != "" {
			results = append(results, checkResult{"Model: pin " + alias, "fail",
				fmt.Sprintf("pinned model %s. Fix: reposwarm config model pin", reason)})
		}
	}
	if reason := config.RetiredModelReason(cfg.DefaultModel); reason != "" {
		results = append(results, checkResult{"Model: defaultModel", "fail",
			fmt.Sprintf("saved model %s. Fix: reposwarm config model set sonnet --sync", reason)})
	}
	if reason := config.RetiredModelReason(cfg.ProviderConfig.SmallModel); reason != "" {
		results = append(results, checkResult{"Model: smallModel", "fail",
			fmt.Sprintf("saved small model %s. Fix: reposwarm config set smallModel %s",
				reason, config.DefaultSmallModel(cfg.EffectiveProvider()))})
	}
	return results
}

// workerEnvModelChecks flags model env vars in the worker env that the worker
// rejects, and names the value to set instead. It never edits worker.env.
func workerEnvModelChecks(provider config.Provider, env map[string]string) []checkResult {
	var results []checkResult
	for _, key := range config.ModelEnvVars {
		reason := config.RetiredModelReason(env[key])
		if reason == "" {
			continue
		}
		results = append(results, checkResult{"Model: " + key, "fail",
			fmt.Sprintf("worker model %s. Fix: reposwarm config worker-env set %s %s",
				reason, key, replacementModel(provider, key))})
	}
	return results
}

// replacementModel is the current model for a worker model env var.
func replacementModel(provider config.Provider, key string) string {
	switch key {
	case "ANTHROPIC_SMALL_FAST_MODEL":
		return config.DefaultSmallModel(provider)
	case "ANTHROPIC_MODEL":
		return config.ResolveModel("sonnet", provider, nil)
	}
	// ANTHROPIC_DEFAULT_<ALIAS>_MODEL
	alias := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(key, "ANTHROPIC_DEFAULT_"), "_MODEL"))
	return config.ResolveModel(alias, provider, nil)
}

// aliasList names the model aliases in the provider bundle, sorted.
func aliasList() string {
	var names []string
	for _, a := range config.KnownAliases() {
		names = append(names, a.Alias)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
