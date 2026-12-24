package bootstrap

import (
	"slices"
	"strings"
	"testing"
)

// What reposwarm-api reads from the same bytes.
func TestWorkerEnvFileIsReadAsTheAPIReadsIt(t *testing.T) {
	data := "\ufeffGITHUB_TOKEN=a\r\n#LOG_LEVEL=no\nMODEL=\"q\" \nMAX_TOKENS=1\nMAX_TOKENS=2\nCLAUDE_MODEL=\nMODEL_ID=x\u0085\nDEFAULT_REPO_URL=x\u0086\n" +
		"LASTLINESECRETabc123==\nHTTPS_PROXY=hidden\nAWS_REGION=eu-west-1"
	env, notes := parseWorkerEnv(data, []string{"AWS_REGION=us-east-1", "MAX_TOKENS=2"})
	slices.Sort(env)
	want := []string{"AWS_REGION=eu-west-1", "CLAUDE_MODEL=", "DEFAULT_REPO_URL=x\u0086", "GITHUB_TOKEN=a", "MAX_TOKENS=2", "MODEL=\"q\""}
	if !slices.Equal(env, want) {
		t.Errorf("env = %q\nwant  %q", env, want)
	}
	said := strings.Join(notes, "\n")
	for _, name := range []string{"HTTPS_PROXY", "MODEL_ID", "1 more", "AWS_REGION"} {
		if !strings.Contains(said, name) {
			t.Errorf("no %q in:\n%s", name, said)
		}
	}
	for _, secret := range []string{"LASTLINE", "hidden", "eu-west-1", "MAX_TOKENS"} {
		if strings.Contains(said, secret) {
			t.Errorf("%q is shown:\n%s", secret, said)
		}
	}
}

// After a switch to Anthropic the config gives no Bedrock setting, but an old
// one in the file still sends the work to Bedrock.
func TestWorkerEnvFileThatPicksAnotherProviderIsNamed(t *testing.T) {
	_, notes := parseWorkerEnv("CLAUDE_CODE_USE_BEDROCK=1\nANTHROPIC_BASE_URL=http://proxy\nGITHUB_TOKEN=x\n", []string{"ANTHROPIC_MODEL=m"})
	if len(notes) != 1 || !strings.Contains(notes[0], "for ANTHROPIC_BASE_URL, CLAUDE_CODE_USE_BEDROCK.") {
		t.Errorf("notes = %q", notes)
	}
}
