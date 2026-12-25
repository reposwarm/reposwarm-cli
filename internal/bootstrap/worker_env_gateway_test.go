package bootstrap

import (
	"maps"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// Each provider, with the key in each place, against a gateway in each place.
// "file>AWS" says that the worker sends the key of worker/.env to AWS.
func TestWhereEachKeyGoes(t *testing.T) {
	const (
		gatewayKey = "ANTHROPIC_AUTH_TOKEN"
		headers    = "ANTHROPIC_CUSTOM_HEADERS"
	)
	gateways := []struct {
		name  string
		file  string
		shell map[string]string
	}{
		{"none", "", nil},
		{"file", "ANTHROPIC_BASE_URL=v-filegw\n", nil},
		{"empty line", "ANTHROPIC_BASE_URL=\n", nil},
		{"shell", "", map[string]string{"ANTHROPIC_BASE_URL": "v-shgw", gatewayKey: "v-token", headers: "v-head"}},
		{"shell, only a token", "", map[string]string{gatewayKey: "v-token"}},
		{"empty line and shell", "ANTHROPIC_BASE_URL=\n", map[string]string{"ANTHROPIC_BASE_URL": "v-shgw", gatewayKey: "v-token", headers: "v-head"}},
		{"file and shell", "ANTHROPIC_BASE_URL=v-filegw\n", map[string]string{"ANTHROPIC_BASE_URL": "v-shgw", gatewayKey: "v-token", headers: "v-head"}},
		{"shell, for Bedrock", "", map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": "v-shbedrock"}},
	}
	key := func(name string) func(string) map[string]string {
		return func(place string) map[string]string { return map[string]string{name: "v-" + place} }
	}
	pair := func(place string) map[string]string {
		return map[string]string{"AWS_ACCESS_KEY_ID": "v-" + place, "AWS_SECRET_ACCESS_KEY": "v-" + place + "-secret"}
	}
	anthropicKey, bedrockKey := key("ANTHROPIC_API_KEY"), key("AWS_BEARER_TOKEN_BEDROCK")
	bedrock := func(auth config.BedrockAuthMethod) config.ProviderConfig {
		return config.ProviderConfig{Provider: config.ProviderBedrock, BedrockAuth: auth}
	}
	anthropic, litellm, none := config.ProviderConfig{Provider: config.ProviderAnthropic}, config.ProviderConfig{Provider: config.ProviderLiteLLM}, config.ProviderConfig{}

	tests := []struct {
		name  string
		saved config.ProviderConfig
		login func(place string) map[string]string
		place string    // of the key
		want  [8]string // one for each gateway
	}{
		{"anthropic", config.ProviderConfig{Provider: config.ProviderAnthropic, APIKey: "v-config"}, anthropicKey, "config",
			[8]string{"config>Anthropic", "config>Anthropic", "config>Anthropic", "config>Anthropic", "config>Anthropic", "config>Anthropic", "config>Anthropic", "config>Anthropic"}},
		{"anthropic", anthropic, anthropicKey, "file",
			[8]string{"file>Anthropic", refused, "file>Anthropic", refused, refused, refused, refused, "file>Anthropic"}},
		{"anthropic", anthropic, anthropicKey, "shell",
			[8]string{"shell>Anthropic", "shell>Anthropic", "shell>Anthropic", "shell>shgw", "shell>Anthropic", "shell>shgw", "shell>shgw", "shell>Anthropic"}},
		{"anthropic", anthropic, anthropicKey, "file and shell",
			[8]string{"file>Anthropic", "shell>Anthropic", "file>Anthropic", "shell>shgw", "shell>Anthropic", "shell>shgw", "shell>shgw", "file>Anthropic"}},

		{"litellm", config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyURL: "v-proxy", ProxyKey: "v-config"}, anthropicKey, "config",
			[8]string{"config>proxy", "config>proxy", "config>proxy", "config>proxy", "config>proxy", "config>proxy", "config>proxy", "config>proxy"}},
		{"litellm, only a URL", config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyURL: "v-proxy"}, anthropicKey, "shell",
			[8]string{"shell>proxy", "shell>proxy", "shell>proxy", refused, "shell>proxy", refused, refused, "shell>proxy"}},
		{"litellm, only a key", config.ProviderConfig{Provider: config.ProviderLiteLLM, ProxyKey: "v-config"}, anthropicKey, "config",
			[8]string{refused, refused, refused, refused, refused, refused, refused, refused}},
		{"litellm", litellm, anthropicKey, "file",
			[8]string{refused, "file>filegw", refused, refused, refused, refused, refused, refused}},
		{"litellm", litellm, anthropicKey, "shell",
			[8]string{refused, refused, refused, "shell>shgw", refused, "shell>shgw", "shell>shgw", refused}},
		{"litellm", litellm, anthropicKey, "file and shell",
			[8]string{refused, "file>filegw", refused, "shell>shgw", refused, "shell>shgw", "shell>shgw", refused}},

		{"bedrock, access-keys", bedrock(config.BedrockAuthAccessKeys), pair, "file",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", refused}},
		{"bedrock, access-keys", bedrock(config.BedrockAuthAccessKeys), pair, "shell",
			[8]string{"shell>AWS", "shell>AWS", "shell>AWS", "shell>AWS", "shell>AWS", "shell>AWS", "shell>AWS", "shell>shbedrock"}},
		{"bedrock, access-keys", bedrock(config.BedrockAuthAccessKeys), pair, "file and shell",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "shell>shbedrock"}},
		{"bedrock, api-keys", bedrock(config.BedrockAuthAPIKeys), bedrockKey, "file",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", refused}},
		{"bedrock, api-keys", bedrock(config.BedrockAuthAPIKeys), bedrockKey, "file and shell",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "shell>shbedrock"}},
		{"bedrock, the old name api-key", bedrock("api-key"), bedrockKey, "file",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", refused}},
		{"bedrock, the old name long-term-keys", bedrock(config.BedrockAuthLongTermKeys), pair, "file",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", refused}},
		{"bedrock, no method", bedrock(""), bedrockKey, "file",
			[8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", ">shbedrock"}},
		{"bedrock, iam-role", bedrock(config.BedrockAuthIAMRole), pair, "file",
			[8]string{">AWS", ">AWS", ">AWS", ">AWS", ">AWS", ">AWS", ">AWS", ">shbedrock"}},

		// Without a provider worker/.env wins. For whom a key without a URL is
		// cannot be told when the shell has a gateway, so it is not sent.
		{"no provider", none, anthropicKey, "file",
			[8]string{"file>Anthropic", "file>filegw", "file>Anthropic", refused, "file>Anthropic", "file>Anthropic", "file>filegw", "file>Anthropic"}},
		{"no provider", none, anthropicKey, "shell",
			[8]string{"shell>Anthropic", "shell>filegw", "shell>Anthropic", "shell>shgw", "shell>Anthropic", "shell>shgw", ">filegw", "shell>Anthropic"}},
		{"no provider", none, anthropicKey, "file and shell",
			[8]string{"file>Anthropic", "file>filegw", "file>Anthropic", refused, "file>Anthropic", "file>Anthropic", "file>filegw", "file>Anthropic"}},
		{"no provider, Bedrock in the file", none, func(place string) map[string]string {
			return map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "v-" + place}
		}, "file", [8]string{"file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", "file>AWS", refused}},
	}
	for _, tt := range tests {
		for i, gateway := range gateways {
			t.Run(tt.name+" / key: "+tt.place+" / gateway: "+gateway.name, func(t *testing.T) {
				file, shell := gateway.file, maps.Clone(gateway.shell)
				if shell == nil {
					shell = map[string]string{}
				}
				if strings.Contains(tt.place, "file") {
					for name, value := range tt.login("file") {
						file += name + "=" + value + "\n"
					}
				}
				if strings.Contains(tt.place, "shell") {
					maps.Copy(shell, tt.login("shell"))
				}

				env, said, err := startEnv(t, tt.saved, file, shell)

				got := refused
				if err == nil {
					got = sent(env)
				}
				if got != tt.want[i] {
					t.Errorf("got %s, want %s; said:\n%s", got, tt.want[i], said)
				}
				if strings.Contains(said, "v-") {
					t.Errorf("a value is shown:\n%s", said)
				}
				// The headers of the shell's gateway can hold a key too.
				if to := strings.SplitN(got, ">", 2); err == nil && shell[headers] != "" && to[1] != "shgw" && to[1] != "AWS" && env[headers] != "" {
					t.Errorf("the headers for the shell's gateway go to %s", to[1])
				}
			})
		}
	}
}

// A key that the shell has too is for the gateway of the shell.
func TestTheKeyOfTheShellsGatewayGoesThere(t *testing.T) {
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		shell := map[string]string{"ANTHROPIC_BASE_URL": "v-shgw", name: "v-same"}
		for place, saved := range map[string]config.ProviderConfig{
			"config": {Provider: config.ProviderAnthropic, APIKey: "v-same"},
			"file":   {},
		} {
			t.Run(name+" / "+place, func(t *testing.T) {
				file := map[string]string{"file": "ANTHROPIC_API_KEY=v-same\n"}[place]
				env, said, err := startEnv(t, saved, file, shell)
				if err != nil || sent(env) != "same>shgw" {
					t.Errorf("got %s, err = %v; said:\n%s", sent(env), err, said)
				}
			})
		}
	}
}

// sent shows which key the worker's Claude client sends, and where. The client
// for Bedrock does not read ANTHROPIC_BASE_URL.
func sent(env map[string]string) string {
	key, to, direct := env["ANTHROPIC_API_KEY"], env["ANTHROPIC_BASE_URL"], "Anthropic"
	if env["CLAUDE_CODE_USE_BEDROCK"] == "1" {
		key, to, direct = env["AWS_BEARER_TOKEN_BEDROCK"]+env["AWS_ACCESS_KEY_ID"], env["ANTHROPIC_BEDROCK_BASE_URL"], "AWS"
	}
	if to == "" {
		to = direct
	}
	return strings.ReplaceAll(key+">"+to, "v-", "")
}

// The command for the role of the machine deletes the keys that the user has.
func TestTheCommandThatDeletesKeysSaysSo(t *testing.T) {
	saved := config.ProviderConfig{Provider: config.ProviderBedrock, BedrockAuth: config.BedrockAuthAccessKeys}
	_, said, err := startEnv(t, saved, fileLogin, map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": "v-gw"})
	blocked, deletes, command := strings.Index(said, "ANTHROPIC_BEDROCK_BASE_URL"), strings.Index(said, "deletes the AWS keys"), strings.Index(said, "--auth-method iam-role")
	if err == nil || blocked < 0 || deletes < blocked || command < deletes {
		t.Errorf("err = %v; said:\n%s", err, said)
	}
}
