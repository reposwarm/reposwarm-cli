package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const otherDotEnv = "# made by new --local\nAPI_BEARER_TOKEN=t\nAPI_PORT=3000\n"

// dockerInstallWithDotEnv makes a Docker install and returns a function that
// reads a key of temporal/.env. It fails when another line was lost.
func dockerInstallWithDotEnv(t *testing.T, providerConfig map[string]any, workerEnv, dotEnv string) func(key string) string {
	t.Helper()
	t.Setenv("AWS_REGION", "") // puts the real value back after the test
	os.Unsetenv("AWS_REGION")
	path := filepath.Join(filepath.Dir(dockerInstallWithEnv(t, providerConfig, workerEnv)), ".env")
	if err := os.WriteFile(path, []byte(otherDotEnv+dotEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(key string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(data), otherDotEnv) {
			t.Errorf("another line of .env changed:\n%s", data)
		}
		if n := strings.Count(string(data), key+"="); n > 1 {
			t.Errorf("%d lines set %s:\n%s", n, key, data)
		}
		return readEnvLines(path)[key]
	}
}

// docker-compose.yml sets AWS_REGION for the containers from temporal/.env,
// and that wins over worker.env. A region that is only in worker.env is lost.
func TestRegionReachesTheContainers(t *testing.T) {
	setup := []string{"config", "provider", "setup", "--non-interactive", "--provider", "bedrock"}
	set := []string{"config", "provider", "set", "bedrock"}
	tests := []struct {
		name      string
		saved     string // awsRegion in the config
		workerEnv string
		dotEnv    string
		cmds      [][]string
		want      string // AWS_REGION in .env after; "" means no line
	}{
		{"setup --region", "", "", "", [][]string{append(setup, "--region", "eu-west-1")}, "eu-west-1"},
		{"set --region", "", "", "", [][]string{append(set, "--region", "eu-west-1")}, "eu-west-1"},
		{"worker-env set", "", "A=b\n", "", [][]string{{"config", "worker-env", "set", "AWS_REGION", "eu-west-1"}}, "eu-west-1"},
		{"a given region replaces one from the shell", "", "", "AWS_REGION=us-east-2\n", [][]string{append(set, "--region", "eu-west-1")}, "eu-west-1"},
		{"two regions, one after the other", "", "", "", [][]string{append(setup, "--region", "eu-west-1"), append(set, "--region", "us-west-2")}, "us-west-2"},
		{"back to the default", "", "", "", [][]string{append(set, "--region", "eu-west-1"), append(set, "--region", "us-east-1")}, "us-east-1"},
		// Only a region named in the command goes to .env, never a saved one.
		{"a model change, nothing in .env", "", "", "", [][]string{append(set, "--model", "opus")}, ""},
		{"setup with a model, nothing in .env", "", "", "", [][]string{append(setup, "--model", "opus")}, ""},
		{"a model change, a region is saved", "eu-central-1", "", "", [][]string{append(set, "--model", "opus")}, ""},
		{"setup with a model, a region is saved", "eu-central-1", "", "", [][]string{append(setup, "--model", "opus")}, ""},
		{"a model change after worker-env set", "", "", "", [][]string{append(setup, "--region", "eu-west-1"),
			{"config", "worker-env", "set", "AWS_REGION", "us-west-2"}, append(set, "--model", "opus")}, "us-west-2"},
		{"no region given: one from the shell stays", "", "", "AWS_REGION=us-east-2\n", [][]string{set}, "us-east-2"},
		{"setup with no region: one from the shell stays", "", "", "AWS_REGION=us-east-2\n", [][]string{setup}, "us-east-2"},
		{"setup --region replaces one from the shell", "", "", "AWS_REGION=us-east-2\n", [][]string{append(setup, "--region", "eu-west-1")}, "eu-west-1"},
		// The same region in both files does not mean that the CLI chose it.
		{"no region saved: one in both files stays", "", "AWS_REGION=eu-west-1\n", "AWS_REGION=eu-west-1\n", [][]string{append(set, "--model", "opus")}, "eu-west-1"},
		{"setup --region, then setup without", "", "", "", [][]string{append(setup, "--region", "eu-west-1"), append(setup, "--model", "opus")}, "eu-west-1"},
		{"setup --region us-east-1 is a choice", "", "", "AWS_REGION=us-east-2\n", [][]string{append(setup, "--region", "us-east-1")}, "us-east-1"},
		// 'setup' saves us-east-1 when no region is named, so that one is no choice.
		{"only the default is saved", "us-east-1", "AWS_REGION=eu-west-1\n", "AWS_REGION=eu-west-1\n", [][]string{append(set, "--model", "opus")}, "eu-west-1"},
		{"a saved region, another one in .env", "eu-west-1", "AWS_REGION=eu-west-1\n", "AWS_REGION=us-east-2\n", [][]string{set}, "us-east-2"},
		{"another provider changes nothing", "eu-west-1", "AWS_REGION=eu-west-1\n", "AWS_REGION=eu-west-1\n",
			[][]string{{"config", "provider", "set", "anthropic", "--region", "us-west-2"}}, "eu-west-1"},
		{"worker-env unset", "", "A=b\n", "", [][]string{
			{"config", "worker-env", "set", "AWS_REGION", "eu-west-1"}, {"config", "worker-env", "unset", "AWS_REGION"}}, ""},
		{"worker-env unset keeps one from the shell", "", "A=b\n", "AWS_REGION=us-east-2\n",
			[][]string{{"config", "worker-env", "unset", "AWS_REGION"}}, "us-east-2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dotEnv := dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock", "awsRegion": tc.saved}, tc.workerEnv, tc.dotEnv)
			for _, args := range tc.cmds {
				if _, err := runCmd(t, args...); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
			}
			if got := dotEnv("AWS_REGION"); got != tc.want {
				t.Errorf("AWS_REGION in temporal/.env = %q, want %q", got, tc.want)
			}
		})
	}
}

// DYNAMODB_TABLE has the same line in docker-compose.yml.
func TestTableReachesTheContainers(t *testing.T) {
	dotEnv := dockerInstallWithDotEnv(t, nil, "A=b\n", "")
	if _, err := runCmd(t, "config", "worker-env", "set", "DYNAMODB_TABLE", "mine"); err != nil {
		t.Fatal(err)
	}
	if got := dotEnv("DYNAMODB_TABLE"); got != "mine" {
		t.Errorf("DYNAMODB_TABLE in temporal/.env = %q, want mine", got)
	}
}

func TestRegionOutputSaysWhatIsLeftToDo(t *testing.T) {
	const restartAPI = "reposwarm restart api"
	region := []string{"config", "provider", "set", "bedrock", "--region", "eu-west-1"}
	commands := [][]string{region,
		{"config", "provider", "setup", "--non-interactive", "--provider", "bedrock", "--region", "eu-west-1"},
		{"config", "worker-env", "set", "AWS_REGION", "eu-west-1"}}
	for _, args := range commands {
		t.Run(args[2], func(t *testing.T) {
			dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "A=b\n", "")
			out, err := runCmd(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, restartAPI) {
				t.Errorf("no word on the API container:\n%s", out)
			}
			// Again: nothing is new, so there is nothing to say.
			if out, _ = runCmd(t, args...); strings.Contains(out, restartAPI) {
				t.Errorf("asks for an API restart although nothing changed:\n%s", out)
			}
		})
	}

	t.Run("a region in the shell wins", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "", "")
		t.Setenv("AWS_REGION", "ap-south-1")
		out, err := runCmd(t, region...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "ap-south-1") || !strings.Contains(out, "this shell") {
			t.Errorf("no word on the region in the shell:\n%s", out)
		}
	})

	t.Run("a line written in docker-compose.yml hides no other word", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "", "")
		compose := filepath.Join(loadTestConfig(t).InstallDir, "temporal", "docker-compose.yml")
		if err := os.WriteFile(compose, []byte("  ui:\n      - AWS_REGION=eu-central-1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AWS_REGION", "ap-south-1")
		out, _ := runCmd(t, region...)
		for _, want := range []string{"docker-compose.yml sets AWS_REGION itself", "ap-south-1", restartAPI} {
			if !strings.Contains(out, want) {
				t.Errorf("no word on %q:\n%s", want, out)
			}
		}
	})

	t.Run("another region in .env stays", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock", "awsRegion": "eu-west-1"}, "", "AWS_REGION=us-east-2\n")
		out, err := runCmd(t, "config", "provider", "set", "bedrock")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "us-east-2") || !strings.Contains(out, "--region eu-west-1") || strings.Contains(out, restartAPI) {
			t.Errorf("no word on the region that is really used:\n%s", out)
		}
	})

	t.Run("unset does not advise a change of provider", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "anthropic"}, "A=b\n", "AWS_REGION=us-east-2\n")
		out, _ := runCmd(t, "config", "worker-env", "unset", "AWS_REGION")
		if !strings.Contains(out, "worker-env set AWS_REGION <value>") || strings.Contains(out, "provider set") {
			t.Errorf("wrong advice:\n%s", out)
		}
	})

	t.Run("a region written in docker-compose.yml", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "", "")
		compose := filepath.Join(loadTestConfig(t).InstallDir, "temporal", "docker-compose.yml")
		if err := os.WriteFile(compose, []byte("services:\n  api:\n    environment:\n      - AWS_REGION=eu-central-1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, _ := runCmd(t, region...)
		if !strings.Contains(out, "docker-compose.yml sets AWS_REGION itself") {
			t.Errorf("does not say that the region cannot arrive:\n%s", out)
		}
		for text, itself := range map[string]bool{
			"  ui:\n      - AWS_REGION=${AWS_REGION:-us-east-1}\n  api:\n      - AWS_REGION=eu-central-1\n": true,
			"      AWS_REGION: eu-central-1\n":                      true,
			"      - AWS_REGION=eu-central-1 # was ${AWS_REGION}\n": true,
			"      - AWS_REGION=$AWS_REGION\n":                      false,
			"      AWS_REGION: \"${AWS_REGION:-us-east-1}\"\n":      false,
			"      - AWS_REGION=eu-west-1\n":                        false, // the wanted one
			"      # - AWS_REGION=eu-central-1\n":                   false,
			"      - MY_AWS_REGION=eu-central-1\n":                  false,
		} {
			if err := os.WriteFile(compose, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			out, _ := runCmd(t, region...)
			if strings.Contains(out, "sets AWS_REGION itself") != itself {
				t.Errorf("%q: says that the file sets it itself = %v, want %v", text, !itself, itself)
			}
		}
	})

	t.Run(".env is read-only", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "", "")
		if err := os.Chmod(filepath.Join(loadTestConfig(t).InstallDir, "temporal", ".env"), 0o400); err != nil {
			t.Fatal(err)
		}
		out, _ := runCmd(t, region...)
		if !strings.Contains(out, "Could not write temporal/.env") {
			t.Errorf("does not say that .env was not written:\n%s", out)
		}
	})

	t.Run("the worker needs a restart too, also without an API token", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "", "")
		if out, _ := runCmd(t, region...); !strings.Contains(out, "reposwarm restart worker") {
			t.Errorf("no word on the worker:\n%s", out)
		}
	})

	t.Run("json", func(t *testing.T) {
		dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "A=b\n", "")
		for _, args := range commands {
			out, _, err := runCmdStderr(t, append(args, "--json")...)
			var result map[string]any
			if err != nil || json.Unmarshal([]byte(out), &result) != nil {
				t.Errorf("%v: stdout is not one JSON object (%v):\n%s", args, err, out)
			}
		}
	})
}

// A fresh install can have no worker.env: 'worker-env set' then goes to the API.
func TestRegionReachesTheContainersWithoutAWorkerEnv(t *testing.T) {
	workerEnvAPI(t)
	composeDir := filepath.Join(loadTestConfig(t).InstallDir, "temporal")
	if err := os.MkdirAll(composeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(composeDir, "docker-compose.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, "config", "worker-env", "set", "AWS_REGION", "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	if got := readEnvLines(filepath.Join(composeDir, ".env"))["AWS_REGION"]; got != "eu-west-1" {
		t.Errorf("AWS_REGION in temporal/.env = %q, want eu-west-1", got)
	}
	// The CLI cannot know who set it, so it says that the region stays.
	out, err := runCmd(t, "config", "worker-env", "unset", "AWS_REGION")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "temporal/.env") {
		t.Errorf("unset does not say that the containers keep the region:\n%s", out)
	}
}

// Without Docker nothing reads temporal/.env.
func TestRegionWithoutDockerWritesNoDotEnv(t *testing.T) {
	workerEnvAPI(t)
	installDir := loadTestConfig(t).InstallDir
	if _, err := runCmd(t, "config", "provider", "set", "bedrock", "--region", "eu-west-1"); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(installDir, "*", ".env")); len(left) != 0 {
		t.Errorf("files were written: %v", left)
	}
}

// Reviewer's case: the user changed the default in docker-compose.yml. A model
// change must leave the containers there.
func TestAModelChangeKeepsTheRegionOfAnEditedComposeFile(t *testing.T) {
	for _, args := range [][]string{
		{"config", "provider", "set", "bedrock", "--model", "opus"},
		{"config", "provider", "setup", "--provider", "bedrock", "--model", "opus"},
	} {
		dotEnv := dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock"}, "", "")
		compose := filepath.Join(loadTestConfig(t).InstallDir, "temporal", "docker-compose.yml")
		if err := os.WriteFile(compose, []byte("services:\n  worker:\n    environment:\n      - AWS_REGION=${AWS_REGION:-eu-central-1}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := runCmd(t, args...); err != nil {
			t.Fatal(err)
		}
		if got := dotEnv("AWS_REGION"); got != "" {
			t.Errorf("%v wrote AWS_REGION=%s to temporal/.env", args, got)
		}
	}
}

// In the wizard Enter keeps the saved region and writes no .env. A typed one
// counts, us-east-1 too.
func TestWizardRegionQuestion(t *testing.T) {
	for _, tc := range []struct{ name, saved, typed, dotEnv, config string }{
		{"Enter, a region saved", "eu-west-1", "", "us-east-2", "eu-west-1"},
		{"Enter, none saved", "", "", "us-east-2", "us-east-1"},
		{"typed", "eu-west-1", "us-west-2", "us-west-2", "us-west-2"},
		{"us-east-1 typed", "eu-west-1", "us-east-1", "us-east-1", "us-east-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dotEnv := dockerInstallWithDotEnv(t, map[string]any{"provider": "bedrock", "awsRegion": tc.saved}, "", "AWS_REGION=us-east-2\n")
			atATerminal(t)
			stdinFrom(t, "2\n"+tc.typed+"\n\n\n\n")
			out, err := runCmd(t, "config", "provider", "setup")
			if err != nil {
				t.Fatal(err)
			}
			if got := dotEnv("AWS_REGION"); got != tc.dotEnv {
				t.Errorf("AWS_REGION in temporal/.env = %q, want %q\n%s", got, tc.dotEnv, out)
			}
			if got := loadTestConfig(t).ProviderConfig.AWSRegion; got != tc.config {
				t.Errorf("saved region = %q, want %q", got, tc.config)
			}
		})
	}
}
