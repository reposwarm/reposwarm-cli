package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

// The API's copy can be older, newer or empty: the worker reads worker.env.
func TestProviderShowReadsWorkerEnv(t *testing.T) {
	const gateway = "ANTHROPIC_BASE_URL=https://gw.example\nANTHROPIC_API_KEY=sk-ant-saved\nANTHROPIC_MODEL=claude-opus-5-5\n"
	const bedrock = "CLAUDE_CODE_USE_BEDROCK=1\nCLAUDE_PROVIDER=bedrock\nAWS_REGION=us-east-1\nANTHROPIC_MODEL=" + oldModel + "\n"
	for _, tc := range []struct {
		name, provider, env, apiCopy string
		worker                       string
		says                         string // "" for no complaint
	}{
		{"bedrock", "bedrock", bedrock, "", "bedrock", ""},
		{"bedrock, quoted", "bedrock", strings.Replace(bedrock, "=1\n", "=\"1\"\n", 1), "", "bedrock", ""},
		{"anthropic, bedrock before", "anthropic", "ANTHROPIC_API_KEY=sk-ant-saved\nANTHROPIC_MODEL=claude-opus-5-5\n", bedrock, "anthropic", ""},
		{"anthropic, an own gateway", "anthropic", gateway, "", "anthropic", ""},
		{"litellm", "litellm", proxyPair(urlA, "sk-proxy-a") + "ANTHROPIC_MODEL=m\n", "", "litellm", ""},
		{"litellm, no key", "litellm", "ANTHROPIC_BASE_URL=" + urlA + "\nANTHROPIC_MODEL=m\n", "", "litellm", ""},
		{"only the config changed", "bedrock", proxyPair(urlA, "sk-proxy-a") + "ANTHROPIC_MODEL=m\n", bedrock, "litellm", "reposwarm config provider set bedrock"},
		{"the proxy's URL was left", "anthropic", proxyPair(urlA, "sk-proxy-a") + "ANTHROPIC_MODEL=m\n", "", "litellm", "reposwarm config provider set anthropic"},
		{"no key", "anthropic", "ANTHROPIC_MODEL=claude-opus-5-5\n", gateway, "anthropic", "NOT SET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := map[string]any{"provider": tc.provider, "apiKey": "sk-ant-saved", "proxyUrl": urlA, "proxyKey": "sk-proxy-a"}
			for _, stack := range []string{"up", "down"} {
				if stack == "up" {
					dockerInstallWithAPI(t, saved, tc.env, tc.apiCopy)
				} else {
					dockerInstallWithEnv(t, saved, tc.env)
				}
				out, err := runCmd(t, "config", "provider", "show")
				if err != nil {
					t.Fatal(err)
				}
				complains := strings.Contains(out, "drift") || strings.Contains(out, "NOT SET") || strings.Contains(out, "validation failed")
				if complains != (tc.says != "") || !strings.Contains(out, tc.says) {
					t.Errorf("stack %s: complains = %v, want %q:\n%s", stack, complains, tc.says, out)
				}
				if strings.Contains(out, "sk-") {
					t.Errorf("shows a key:\n%s", out)
				}
				out, err = runCmd(t, "config", "provider", "show", "--json")
				var result map[string]any
				if err != nil || json.Unmarshal([]byte(out), &result) != nil || result["workerProvider"] != tc.worker {
					t.Errorf("stack %s: workerProvider = %v, want %s (%v)", stack, result["workerProvider"], tc.worker, err)
				}
			}
		})
	}
}

func TestModelShowReadsWorkerEnv(t *testing.T) {
	dockerInstallWithAPI(t, map[string]any{"provider": "bedrock"}, "ANTHROPIC_MODEL=the-workers\n", "ANTHROPIC_MODEL=the-copy\n")
	out, err := runCmd(t, "config", "model", "show")
	if err != nil || !strings.Contains(out, "the-workers") || strings.Contains(out, "the-copy") {
		t.Errorf("%v\n%s", err, out)
	}
}
