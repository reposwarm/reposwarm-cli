package config

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultModelID is the model used when nothing else is configured. It is the
// plain Claude API ID: the worker maps it to its Bedrock ID on Bedrock, while a
// Bedrock ID as the default would fail on the direct API.
const DefaultModelID = "claude-sonnet-5-5"

// retiredModels are retired everywhere (same list as the worker's
// RETIRED_MODELS in reposwarm/reposwarm src/model_ids.py).
var retiredModels = map[string]bool{
	"claude-sonnet-4-20250514":   true,
	"claude-opus-4-20250514":     true,
	"claude-3-7-sonnet-20250219": true,
	"claude-3-5-sonnet-20241022": true,
	"claude-3-5-sonnet-20240620": true,
	"claude-3-5-haiku-20241022":  true,
	"claude-3-opus-20240229":     true,
	"claude-3-sonnet-20240229":   true,
	"claude-3-haiku-20240307":    true,
}

// fakeModels never existed, but older CLI bundles wrote them.
var fakeModels = map[string]bool{
	"claude-haiku-4-5-20241022":         true,
	"us.anthropic.claude-opus-4-6":      true,
	"us.anthropic.claude-opus-4-6-v1:0": true,
	"us.anthropic.claude-haiku-4-5":     true,
}

// removedAliases were aliases in older CLI bundles. They are no longer
// resolved, so a saved value is sent to the worker as is and rejected.
var removedAliases = map[string]bool{
	"sonnet-3.5": true,
}

var bedrockVersionSuffix = regexp.MustCompile(`-v\d+(:\d+)?$`)

// RetiredModelReason says why a model ID or alias will be rejected by the
// worker, or returns "" when it is not on a known-bad list. It does not try to
// accept or reject IDs it does not know (proxies name their own models).
func RetiredModelReason(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if fakeModels[id] {
		return fmt.Sprintf("%s is not a real model ID", id)
	}
	if removedAliases[id] {
		return fmt.Sprintf("alias %s was removed (its model is retired)", id)
	}
	base := id
	if i := strings.LastIndex(base, "anthropic."); i >= 0 && !strings.HasPrefix(base, "arn:") {
		base = bedrockVersionSuffix.ReplaceAllString(base[i+len("anthropic."):], "")
	}
	if retiredModels[base] || strings.HasPrefix(base, "claude-3-") ||
		strings.HasPrefix(base, "claude-2") || strings.HasPrefix(base, "claude-instant") {
		return fmt.Sprintf("%s is retired", id)
	}
	return ""
}

// NormalizeModelInput cleans a model name or alias the user typed. It refuses
// an empty name and trims spaces, which the worker rejects on every provider.
// It lower-cases the name, because the worker rejects upper-case Claude IDs,
// except on LiteLLM (the proxy names its own models, any case) and for ARNs.
func NormalizeModelInput(input string, provider Provider) (string, error) {
	m := strings.TrimSpace(input)
	if m == "" {
		return "", fmt.Errorf("model name is empty")
	}
	if provider != ProviderLiteLLM && !strings.HasPrefix(m, "arn:") {
		if strings.HasPrefix(strings.ToLower(m), "arn:") {
			// The rest of an ARN is case-sensitive, so do not lower-case it.
			return "", fmt.Errorf("model ARN must start with lower-case 'arn:' (got %q)", m[:4])
		}
		m = strings.ToLower(m)
	}
	return m, nil
}

// ModelEnvVars are the worker env vars that hold model IDs.
var ModelEnvVars = []string{
	"ANTHROPIC_MODEL",
	"ANTHROPIC_SMALL_FAST_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
}
