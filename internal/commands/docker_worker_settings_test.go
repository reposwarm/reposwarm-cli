package commands

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dockerInstallWithAPI is a Docker install whose API runs. The API has its own
// copy of the settings, which the worker does not read.
func dockerInstallWithAPI(t *testing.T, saved map[string]any, workerEnv, apiCopy string) (path string, a *workerAPI) {
	t.Helper()
	a = startWorkerAPI(t, saved, apiCopy)
	apiURL := loadTestConfig(t).APIUrl
	path = dockerInstallWithEnv(t, saved, workerEnv)
	cfg := loadTestConfig(t)
	writeTestConfig(t, map[string]any{"apiUrl": apiURL, "apiToken": "tok", "installDir": cfg.InstallDir, "providerConfig": saved})
	return path, a
}

const oldModel = "us.anthropic.claude-sonnet-5-5"

func TestAModelChangeReachesTheDockerWorker(t *testing.T) {
	saved := map[string]any{"provider": "bedrock"}
	const before = "ANTHROPIC_MODEL=" + oldModel + "\nGITHUB_TOKEN=ghp_FAKE\n" + haikuLine + "=by-hand\n"
	sync := []string{"config", "model", "set", "opus", "--sync"}
	choose := []string{"config", "model", "set", "opus"}
	pin := []string{"config", "model", "pin"}
	pins := map[string]string{
		opusLine:   "us.anthropic.claude-opus-5-5",
		sonnetLine: "us.anthropic.claude-sonnet-5-5",
		haikuLine:  "us.anthropic.claude-haiku-5-5",
	}
	for _, tc := range []struct {
		name string
		cmds [][]string
		want map[string]string
	}{
		{"set --sync", [][]string{sync}, map[string]string{"ANTHROPIC_MODEL": "us.anthropic.claude-opus-5-5", haikuLine: "by-hand"}},
		{"set, then pin", [][]string{choose, pin}, withModel(pins, "us.anthropic.claude-opus-5-5")},
		{"pin, no model chosen", [][]string{pin}, withModel(pins, oldModel)},
	} {
		check := func(t *testing.T, path string) {
			t.Helper()
			for _, args := range tc.cmds {
				out, err := runCmd(t, args...)
				if err != nil {
					t.Fatalf("%v: %v", args, err)
				}
				if (args[2] == "pin" || len(args) == 5) && !strings.Contains(out, "reposwarm restart worker") {
					t.Errorf("%v does not ask for a restart:\n%s", args, out)
				}
			}
			want := maps.Clone(tc.want)
			want["GITHUB_TOKEN"] = "ghp_FAKE"
			if got := readEnvLines(path); !maps.Equal(got, want) {
				t.Errorf("worker.env = %v\nwant %v", got, want)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			path, a := dockerInstallWithAPI(t, saved, before, "")
			check(t, path)
			if got := a.env["ANTHROPIC_MODEL"]; got != tc.want["ANTHROPIC_MODEL"] && tc.name != "pin, no model chosen" {
				t.Errorf("the API's copy still has the model %q", got)
			}
		})
		t.Run(tc.name+", the stack is down", func(t *testing.T) {
			check(t, dockerInstallWithEnv(t, saved, before))
		})
	}
}

// 'config set provider' changes only the config: the worker still runs the other
// provider, which cannot use the new names.
func TestNoModelForAWorkerOfAnotherProvider(t *testing.T) {
	for _, tc := range []struct{ provider, env, want string }{
		{"bedrock", anthropicKey("sk-ant-saved") + "ANTHROPIC_MODEL=claude-sonnet-5-5\n", "reposwarm config provider set bedrock"},
		{"anthropic", "CLAUDE_CODE_USE_BEDROCK=1\nANTHROPIC_MODEL=" + oldModel + "\n", "reposwarm config provider set anthropic"},
		{"anthropic", "CLAUDE_CODE_USE_BEDROCK=\"1\"\nANTHROPIC_MODEL=" + oldModel + "\n", "reposwarm config provider set anthropic"},
		{"litellm", anthropicKey("sk-ant-saved") + "ANTHROPIC_MODEL=claude-sonnet-5-5\n", "reposwarm config provider set litellm"},
	} {
		for _, args := range [][]string{{"config", "model", "set", "opus", "--sync"}, {"config", "model", "pin"}} {
			path := dockerInstallWithEnv(t, map[string]any{"provider": tc.provider, "apiKey": "sk-ant-saved"}, tc.env)
			out, err := runCmd(t, args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, %v: error = %v\n%s", tc.provider, args, err, out)
			}
			if got := readEnvLines(path); !maps.Equal(got, envOf(tc.env)) {
				t.Errorf("%s, %v: worker.env = %v", tc.provider, args, got)
			}
			if _, err := runCmd(t, setProvider(tc.provider)...); err != nil { // what the error says
				t.Fatal(err)
			}
			model := loadTestConfig(t).DefaultModel
			if got := readEnvLines(path)["ANTHROPIC_MODEL"]; model != "" && got != model {
				t.Errorf("%s, %v: the model is %q after the printed command, want %q", tc.provider, args, got, model)
			}
		}
	}
}

func TestAModelForAWorkerOfTheSameProvider(t *testing.T) {
	for _, tc := range []struct{ name, provider, env string }{
		{"nothing yet", "litellm", ""},
		{"an own gateway", "anthropic", proxyPair("https://gw.example", "sk-ant-saved")},
		{"an own gateway without a key", "anthropic", "ANTHROPIC_BASE_URL=https://gw.example\n"},
		{"a proxy without a key", "litellm", "ANTHROPIC_BASE_URL=" + urlA + "\n"},
		{"quoted, with a base URL", "bedrock", "CLAUDE_CODE_USE_BEDROCK=\"1\"\nANTHROPIC_BASE_URL=https://gw.example\n"},
	} {
		path := dockerInstallWithEnv(t, map[string]any{"provider": tc.provider, "apiKey": "sk-ant-saved", "proxyUrl": urlA}, tc.env)
		out, err := runCmd(t, "config", "model", "set", "my-model", "--sync")
		if tc.provider != "litellm" {
			out, err = runCmd(t, "config", "model", "set", "opus", "--sync")
		}
		if err != nil || readEnvLines(path)["ANTHROPIC_MODEL"] != loadTestConfig(t).DefaultModel {
			t.Errorf("%s: %v, worker.env %v\n%s", tc.name, err, readEnvLines(path), out)
		}
	}
}

func TestPinNamesAHandSetModelThatItReplaces(t *testing.T) {
	dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "CLAUDE_CODE_USE_BEDROCK=1\nANTHROPIC_MODEL=by-hand\n")
	if _, err := runCmd(t, "config", "model", "set", "opus"); err != nil {
		t.Fatal(err)
	}
	for _, names := range []bool{true, false} { // the second time it is gone
		out, err := runCmd(t, "config", "model", "pin")
		if err != nil || strings.Contains(out, "by-hand") != names {
			t.Errorf("names the old model = %v, want %v (%v):\n%s", !names, names, err, out)
		}
	}
}

func withModel(pins map[string]string, model string) map[string]string {
	env := maps.Clone(pins)
	env["ANTHROPIC_MODEL"] = model
	return env
}

func TestAModelChangeThatCannotBeWrittenFails(t *testing.T) {
	for _, args := range [][]string{{"config", "model", "set", "opus", "--sync"}, {"config", "model", "pin"}} {
		path := dockerInstallWithEnv(t, map[string]any{"provider": "bedrock"}, "")
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := runCmd(t, args...)
		if err == nil || !strings.Contains(err.Error(), "worker env not updated") {
			t.Errorf("%v: error = %v\n%s", args, err, out)
		}
	}
}

// An old install from source can have a "temporal" folder. Its worker reads what
// the API writes.
func TestAWorkerFromSourceGetsTheModelFromTheAPI(t *testing.T) {
	path, a := dockerInstallWithAPI(t, map[string]any{"provider": "bedrock"}, "ANTHROPIC_MODEL="+oldModel+"\n", "ANTHROPIC_MODEL="+oldModel+"\n")
	if err := os.Mkdir(filepath.Join(filepath.Dir(path), "..", "worker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "docker-compose.yml"), []byte(usersCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, "config", "model", "set", "opus", "--sync"); err != nil {
		t.Fatal(err)
	}
	if got := a.env["ANTHROPIC_MODEL"]; got != "us.anthropic.claude-opus-5-5" {
		t.Errorf("the model behind the API = %q", got)
	}
	a.refuse = []string{"PUT"}
	if _, err := runCmd(t, "config", "model", "set", "haiku", "--sync"); err == nil {
		t.Error("no error when the API refuses the model")
	}
	if out, _ := runCmd(t, setProvider("bedrock")...); !strings.Contains(out, "Could not set worker env") {
		t.Errorf("does not say that the API refused:\n%s", out)
	}
}

// With the stack down worker.env is all that the worker needs.
func TestProviderSetWithTheStackDown(t *testing.T) {
	path, a := dockerInstallWithAPI(t, map[string]any{"provider": "bedrock", "apiKey": "sk-ant-saved"}, "", "")
	a.refuse = []string{"GET", "PUT", "DELETE"}
	out, err := runCmd(t, setProvider("anthropic")...)
	if err != nil || readEnvLines(path)["ANTHROPIC_API_KEY"] != "sk-ant-saved" {
		t.Errorf("worker.env = %v (%v)", readEnvLines(path), err)
	}
	if strings.Contains(out, "Could not set worker env") {
		t.Errorf("complains although worker.env is written:\n%s", out)
	}
}
