package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// smallModel holds a model ID in the form of its provider, as defaultModel
// does. Each command that switches the provider must rewrite it.
func TestProviderSwitchRewritesTheSmallModel(t *testing.T) {
	commands := []struct {
		name string
		args []string // the new provider is added
	}{
		{"config provider set", []string{"config", "provider", "set"}},
		{"config provider setup", []string{"config", "provider", "setup", "--non-interactive", "--provider"}},
		{"config set provider", []string{"config", "set", "provider"}},
	}
	tests := []struct {
		name     string
		from, to config.Provider
		saved    string
		want     string
	}{
		{"anthropic to bedrock", "anthropic", "bedrock", "claude-haiku-5-5", "us.anthropic.claude-haiku-5-5"},
		{"bedrock to anthropic", "bedrock", "anthropic", "us.anthropic.claude-haiku-5-5", "claude-haiku-5-5"},
		{"bedrock to litellm", "bedrock", "litellm", "us.anthropic.claude-haiku-5-5", "claude-haiku-5-5"},
		{"no saved provider means anthropic", "", "bedrock", "claude-haiku-5-5", "us.anthropic.claude-haiku-5-5"},
		{"the same provider", "bedrock", "bedrock", "us.anthropic.claude-haiku-5-5", "us.anthropic.claude-haiku-5-5"},
		{"an alias", "anthropic", "bedrock", "haiku", "haiku"},
		{"a custom ID", "anthropic", "bedrock", "my-model", "my-model"},
		{"not set", "anthropic", "bedrock", "", ""},
	}
	for _, command := range commands {
		for _, tc := range tests {
			t.Run(command.name+"/"+tc.name, func(t *testing.T) {
				// No API token: the worker sync and its wait are skipped.
				t.Setenv("HOME", t.TempDir())
				t.Setenv("REPOSWARM_API_TOKEN", "")
				config.ResetProvidersCache()
				t.Cleanup(config.ResetProvidersCache)
				cfg := &config.Config{}
				cfg.ProviderConfig.Provider = tc.from
				cfg.ProviderConfig.SmallModel = tc.saved
				if err := config.Save(cfg); err != nil {
					t.Fatal(err)
				}

				if _, err := runCmd(t, append(command.args, string(tc.to))...); err != nil {
					t.Fatal(err)
				}

				if got := loadTestConfig(t).ProviderConfig.SmallModel; got != tc.want {
					t.Errorf("saved smallModel = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// An API server's table can give an alias another ID on LiteLLM. With no
// change of provider the saved smallModel is the user's choice and stays.
func TestSameProviderKeepsTheSmallModel(t *testing.T) {
	builtIn, err := os.ReadFile("../config/providers.json")
	if err != nil {
		t.Fatal(err)
	}
	head, litellm, ok := strings.Cut(string(builtIn), `"litellm"`)
	if !ok {
		t.Fatal("no litellm in providers.json")
	}
	table := head + `"litellm"` + strings.ReplaceAll(litellm, `"claude-haiku-5-5"`, `"proxy/haiku"`)

	for _, args := range [][]string{
		{"config", "provider", "set", "litellm"},
		{"config", "provider", "setup", "--non-interactive", "--provider", "litellm"},
		{"config", "set", "provider", "litellm"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("REPOSWARM_API_TOKEN", "")
			cfg := &config.Config{}
			cfg.ProviderConfig.Provider = config.ProviderLiteLLM
			cfg.ProviderConfig.SmallModel = "claude-haiku-5-5"
			if err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".reposwarm", "providers.json"), []byte(table), 0o600); err != nil {
				t.Fatal(err)
			}
			config.ResetProvidersCache()
			t.Cleanup(config.ResetProvidersCache)

			if _, err := runCmd(t, args...); err != nil {
				t.Fatal(err)
			}
			if got := loadTestConfig(t).ProviderConfig.SmallModel; got != "claude-haiku-5-5" {
				t.Errorf("saved smallModel = %q, want it unchanged", got)
			}
		})
	}
}
