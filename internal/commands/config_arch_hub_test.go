package commands

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestConfigArchHubShowCmd(t *testing.T) {
	// Set up a fake home with a config file
	_, cleanup := testServer(t, nil)
	defer cleanup()

	// The command should exist and run without error (even if no worker.env exists)
	out, err := runCmd(t, "config", "arch-hub", "show", "--json")
	if err != nil {
		t.Fatalf("config arch-hub show --json: %v", err)
	}
	// Should contain mode field
	if !strings.Contains(out, `"mode"`) {
		t.Errorf("output should contain mode field, got: %s", out)
	}
}

func TestConfigArchHubLocalValidatesPath(t *testing.T) {
	_, cleanup := testServer(t, nil)
	defer cleanup()

	// "local" without a path argument should fail
	_, err := runCmd(t, "config", "arch-hub", "local")
	if err == nil {
		t.Error("expected error when no path argument provided")
	}
}

func TestConfigArchHubGitHubHasFlags(t *testing.T) {
	root := NewRootCmd("test")

	// Navigate to the github subcommand
	configCmd, _, _ := root.Find([]string{"config", "arch-hub", "github"})
	if configCmd == nil {
		t.Fatal("config arch-hub github command not found")
	}

	// Verify flags exist
	for _, flagName := range []string{"url", "repo", "token"} {
		f := configCmd.Flags().Lookup(flagName)
		if f == nil {
			t.Errorf("flag --%s not found on config arch-hub github", flagName)
		}
	}
}

func TestConfigArchHubGitHubRequiresURL(t *testing.T) {
	_, cleanup := testServer(t, nil)
	defer cleanup()

	// github without --url should fail
	_, err := runCmd(t, "config", "arch-hub", "github")
	if err == nil {
		t.Error("expected error when --url not provided")
	}
}

func TestConfigArchHubSubcommandsRegistered(t *testing.T) {
	root := NewRootCmd("test")

	// Find the config arch-hub command
	configCmd, _, _ := root.Find([]string{"config", "arch-hub"})
	if configCmd == nil {
		t.Fatal("config arch-hub command not found")
	}

	expected := map[string]bool{"local": false, "github": false, "show": false}
	for _, sub := range configCmd.Commands() {
		if _, ok := expected[sub.Name()]; ok {
			expected[sub.Name()] = true
		}
	}

	for name, found := range expected {
		if !found {
			t.Errorf("subcommand %q not registered under config arch-hub", name)
		}
	}
}

// Earlier releases wrote the folder of the hub into the middle of the
// mount for ~/.aws. A change of the hub mends the file.
func TestConfigArchHubMendsTheFileOfAnEarlierRelease(t *testing.T) {
	const aws = "      - type: bind\n        source: \"/srv/cloud\"\n        target: /home/app/.aws\n        read_only: true\n"
	const data = "    volumes:\n      - config-data:/data\n"
	for _, args := range [][]string{{"config", "arch-hub", "github", "--url", "https://github.com/my-org"}, {"config", "arch-hub", "local", "/srv/new"}} {
		t.Run(args[2], func(t *testing.T) {
			dir, _ := installedOnce(t)
			if args[2] == "local" {
				args[3] = filepath.Join(filepath.Dir(dir), "new")
			}
			composePath := filepath.Join(dir, "temporal", "docker-compose.yml")
			compose, err := os.ReadFile(composePath)
			if err != nil {
				t.Fatal(err)
			}
			hub := regexp.MustCompile(`      - .*:/data/arch-hub\n`).FindString(string(compose))
			before, after, _ := strings.Cut(strings.Replace(string(compose), hub, "", 1), "  worker:\n")
			whole := before + "  worker:\n" + strings.Replace(after, data, data+aws, 1)
			broken := strings.Replace(whole, aws, strings.Replace(aws, "bind\n", "bind\n"+hub, 1), 1)
			if err := os.WriteFile(composePath, []byte(broken), 0o644); err != nil {
				t.Fatal(err)
			}

			if out, err := runCmd(t, args...); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}

			got, _ := os.ReadFile(composePath)
			if args[2] == "local" {
				whole = strings.Replace(whole, aws, "      - "+args[3]+":/data/arch-hub\n"+aws, 1)
			}
			if string(got) != whole {
				t.Errorf("docker-compose.yml:\n%s", got)
			}
		})
	}
}

// A change that fails leaves the old hub as it was, in both files.
func TestConfigArchHubThatFailsChangesNothing(t *testing.T) {
	github := []string{"config", "arch-hub", "github", "--url", "https://github.com/my-org"}
	local := []string{"config", "arch-hub", "local", "new"}
	for _, tc := range []struct {
		name     string
		args     []string
		readOnly bool // worker.env, else the hub is in a list on one line
		want     string
	}{
		{"local, a list on one line", local, false, "run the command again"},
		{"local, a read-only worker.env", local, true, "worker.env"},
		{"github, a read-only worker.env", github, true, "worker.env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := installedOnce(t)
			if tc.readOnly {
				if err := os.Chmod(filepath.Join(dir, "temporal", "worker.env"), 0o400); err != nil {
					t.Fatal(err)
				}
			} else {
				hubOnOneLine(t, dir)
			}
			before := hubAndRegion(t, dir)
			t.Chdir(t.TempDir())
			log := logDocker(t)

			if _, err := runCmd(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one with %q", err, tc.want)
			}

			for name, text := range hubAndRegion(t, dir) {
				if text != before[name] {
					t.Errorf("%s changed:\n%s", name, text)
				}
			}
			if docker, _ := os.ReadFile(log); len(docker) > 0 {
				t.Errorf("docker was called:\n%s", docker)
			}
		})
	}
}

// hubOnOneLine writes the worker's volumes as a list that the CLI cannot edit.
func hubOnOneLine(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "temporal", "docker-compose.yml")
	compose, _ := os.ReadFile(path)
	oneLine := regexp.MustCompile(`      - config-data:/data\n\n?(      - .*:/data/arch-hub)\n`).ReplaceAllString(string(compose), "        [ config-data:/data, /srv/hub:/data/arch-hub ]\n")
	if err := os.WriteFile(path, []byte(oneLine), 0o644); err != nil || oneLine == string(compose) {
		t.Fatal("the file was not changed", err)
	}
}

// With git a folder that stays mounted does no harm.
func TestConfigArchHubGitHubGoesOnWithAFolderItCannotTakeOut(t *testing.T) {
	dir, _ := installedOnce(t)
	hubOnOneLine(t, dir)
	before := hubAndRegion(t, dir)
	out, warnings, err := runCmdStderr(t, "config", "arch-hub", "github", "--url", "https://github.com/my-org")
	if err != nil || !strings.Contains(out+warnings, "stays mounted") {
		t.Errorf("err = %v, output:\n%s%s", err, out, warnings)
	}
	after := hubAndRegion(t, dir)
	if after["temporal/docker-compose.yml"] != before["temporal/docker-compose.yml"] || !strings.Contains(after["temporal/worker.env"], "ARCH_HUB_MODE=git\n") {
		t.Errorf("worker.env:\n%s", after["temporal/worker.env"])
	}
}
