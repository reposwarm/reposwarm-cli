package commands

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
)

// installedOnce runs `new --local --for-agent` and then the given commands. It
// returns the install folder and a switch: up says whether the stack answers.
func installedOnce(t *testing.T, commands ...[]string) (dir string, up func(bool)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	t.Setenv("AWS_REGION", "")
	running := true
	asked := map[string]bool{}
	fakeHTTP(t, func(r *http.Request) int {
		first := !asked[r.URL.String()]
		asked[r.URL.String()] = true
		if first && !running {
			return 503
		}
		return 200
	})
	stubDocker(t)
	stdinFrom(t, "")
	for _, args := range append([][]string{{"new", "--local", "--for-agent"}}, commands...) {
		if out, err := runCmd(t, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	return filepath.Join(os.Getenv("HOME"), ".reposwarm"), func(answers bool) {
		running = answers
		clear(asked)
	}
}

// hubAndRegion returns what decides where the results go and which region the
// containers use, and the saved config. The token is new at each set-up.
func hubAndRegion(t *testing.T, dir string) map[string]string {
	t.Helper()
	saved := map[string]string{}
	for _, name := range []string{"temporal/docker-compose.yml", "temporal/worker.env", "temporal/.env", "config.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		saved[name] = regexp.MustCompile(`[0-9a-f]{64}`).ReplaceAllString(string(data), "<token>")
	}
	return saved
}

func hubLines(workerEnv string) string {
	return strings.Join(regexp.MustCompile(`(?m)^(ARCH_HUB|GITHUB_TOKEN).*$`).FindAllString(workerEnv, -1), "\n")
}

var (
	otherFolder = func(home string) []string { return []string{"config", "arch-hub", "local", filepath.Join(home, "hub")} }
	github      = []string{"config", "arch-hub", "github", "--url", "https://github.com/my-org", "--repo", "hub", "--token", "ghp_FAKE"}
)

// A second set-up leaves the place of the results and the region as they are.
func TestNewLocalAgainKeepsHubAndRegion(t *testing.T) {
	hubs := map[string]func(dir string) error{
		"default folder": func(string) error { return nil },
		"another folder": func(dir string) error { _, err := runCmd(t, otherFolder(filepath.Dir(dir))...); return err },
		"github":         func(string) error { _, err := runCmd(t, github...); return err },
	}
	ways := []struct {
		name    string
		flags   []string
		replace bool
	}{
		{"a person", nil, false},
		{"--for-agent", []string{"--for-agent"}, false},
		{"--json", []string{"--json"}, false},
		{"a person, replace", []string{"--force"}, true},
		{"--for-agent, replace", []string{"--for-agent", "--force"}, true},
		{"--json, replace", []string{"--json", "--force"}, true},
	}
	for hub, set := range hubs {
		for _, way := range ways {
			t.Run(hub+", "+way.name, func(t *testing.T) {
				dir, up := installedOnce(t,
					[]string{"config", "worker-env", "set", "AWS_REGION", "eu-west-1"},
					[]string{"config", "worker-env", "set", "DYNAMODB_TABLE", "mine"})
				if err := set(dir); err != nil {
					t.Fatal(err)
				}
				before := hubAndRegion(t, dir)
				up(way.replace)

				out, err := runCmd(t, append([]string{"new", "--local"}, way.flags...)...)
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}

				after := hubAndRegion(t, dir)
				if way.replace { // the provider settings go, as the README says
					before["temporal/worker.env"], after["temporal/worker.env"] = hubLines(before["temporal/worker.env"]), hubLines(after["temporal/worker.env"])
				}
				for name := range before {
					if before[name] != after[name] {
						t.Errorf("%s before:\n%s\nafter:\n%s", name, before[name], after[name])
					}
				}
				if strings.Contains(out, "config-data") {
					t.Errorf("the output speaks of lost results:\n%s", out)
				}
			})
		}
	}
}

// A region in the shell is no order to change the saved one.
func TestNewLocalAgainNamesTheOtherRegionOfTheShell(t *testing.T) {
	dir, up := installedOnce(t, []string{"config", "worker-env", "set", "AWS_REGION", "eu-west-1"})
	t.Setenv("AWS_REGION", "us-west-2")
	up(false)
	out, warnings, err := runCmdStderr(t, "new", "--local", "--for-agent")
	if err != nil {
		t.Fatal(err)
	}
	out += warnings
	if env := hubAndRegion(t, dir)["temporal/.env"]; !strings.Contains(env, "AWS_REGION=eu-west-1\n") {
		t.Errorf(".env:\n%s", env)
	}
	if !strings.Contains(out, "config worker-env set AWS_REGION us-west-2") {
		t.Errorf("the output does not say how to change the region:\n%s", out)
	}
}

// The set-up drops the other lines of .env, so the values are written out.
func TestNewLocalAgainFillsInTheRegion(t *testing.T) {
	dir, up := installedOnce(t)
	writeTree(t, dir, map[string]string{"temporal/.env": "API_BEARER_TOKEN=x\nREG=eu-west-1\nAWS_REGION=${REG}\nDYNAMODB_TABLE=${REG}-t # mine\n"})
	up(false)
	if _, err := runCmd(t, "new", "--local", "--for-agent"); err != nil {
		t.Fatal(err)
	}
	if env := hubAndRegion(t, dir)["temporal/.env"]; !strings.Contains(env, "AWS_REGION=eu-west-1\nDYNAMODB_TABLE=eu-west-1-t\n") {
		t.Errorf(".env:\n%s", env)
	}
}

// An earlier release dropped the region. Which one is right cannot be told, so
// the output says it.
func TestNewLocalAgainNamesALostBedrockRegion(t *testing.T) {
	dir, up := installedOnce(t, []string{"config", "provider", "setup", "--non-interactive", "--provider", "bedrock", "--auth-method", "iam-role", "--region", "eu-west-1"})
	writeTree(t, dir, map[string]string{"temporal/.env": "API_BEARER_TOKEN=x\nAPI_PORT=3000\nUI_PORT=3001\n"})
	up(false)
	out, warnings, err := runCmdStderr(t, "new", "--local", "--for-agent")
	if err != nil {
		t.Fatal(err)
	}
	if want := "config provider set bedrock --region eu-west-1"; !strings.Contains(out+warnings, want) {
		t.Errorf("the output lacks %q:\n%s%s", want, out, warnings)
	}
}

// A flag is an order: the results go to GitHub, and only there.
func TestNewLocalAgainWithAHubFlag(t *testing.T) {
	dir, up := installedOnce(t)
	up(false)
	if out, err := runCmd(t, "new", "--local", "--for-agent", "--arch-hub-url", "https://github.com/my-org"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	saved := hubAndRegion(t, dir)
	if env := saved["temporal/worker.env"]; !strings.Contains(env, "ARCH_HUB_MODE=git\n") || !strings.Contains(env, "ARCH_HUB_BASE_URL=https://github.com/my-org\n") {
		t.Errorf("worker.env:\n%s", env)
	}
	if strings.Contains(saved["temporal/docker-compose.yml"], ":/data/arch-hub") {
		t.Error("the local folder is still mounted")
	}
}

// loseTheMount leaves what a second set-up by an earlier release left.
func loseTheMount(t *testing.T, dir string) {
	t.Helper()
	if err := bootstrap.RemoveComposeWorkerMount(dir, "/data/arch-hub"); err != nil {
		t.Fatal(err)
	}
}

// The mount comes back, and the user learns where newer results can be.
func TestNewLocalGivesALostHubFolderBack(t *testing.T) {
	for _, flags := range [][]string{nil, {"--for-agent"}, {"--json"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			dir, up := installedOnce(t)
			before := hubAndRegion(t, dir)
			loseTheMount(t, dir)
			up(false)
			log := logDocker(t)

			out, warnings, err := runCmdStderr(t, append([]string{"new", "--local"}, flags...)...)
			if err != nil {
				t.Fatal(err)
			}
			out += warnings

			if after := hubAndRegion(t, dir); after["temporal/docker-compose.yml"] != before["temporal/docker-compose.yml"] {
				t.Errorf("docker-compose.yml:\n%s", after["temporal/docker-compose.yml"])
			}
			for _, want := range []string{"docker run --rm -v reposwarm_config-data:/old:ro", "config arch-hub local"} {
				if !strings.Contains(out, want) {
					t.Errorf("the output lacks %q:\n%s", want, out)
				}
			}
			if docker, _ := os.ReadFile(log); strings.Contains(string(docker), "down -v") || strings.Contains(string(docker), "volume") {
				t.Errorf("data was touched:\n%s", docker)
			}
		})
	}
}

// A replace deletes the volume, so it stops while results can be there.
func TestNewLocalReplacesNoInstallWithResultsInTheVolume(t *testing.T) {
	dir, up := installedOnce(t)
	loseTheMount(t, dir)
	before := hubAndRegion(t, dir)
	up(true)
	log := logDocker(t)

	_, err := runCmd(t, "new", "--local", "--for-agent", "--force")

	if err == nil || !strings.Contains(err.Error(), "reposwarm_config-data") || !strings.Contains(err.Error(), "reposwarm stop") {
		t.Errorf("error = %v, want one that names the volume and the way out", err)
	}
	for name, text := range hubAndRegion(t, dir) {
		if text != before[name] {
			t.Errorf("%s changed:\n%s", name, text)
		}
	}
	if docker, _ := os.ReadFile(log); strings.Contains(string(docker), "down") || strings.Contains(string(docker), "stop") {
		t.Errorf("containers were touched:\n%s", docker)
	}
}

// The user can have written the entry another way.
func TestNewLocalAgainKeepsTheUsersOwnMount(t *testing.T) {
	for _, entry := range []string{
		`- "/srv/my hub:/data/arch-hub"`,
		`- /srv/hub:/data/arch-hub:z`,
		`- ./hub:/data/arch-hub/`,
		"- type: bind\n        source: /srv/hub\n        target: /data/arch-hub",
	} {
		t.Run(entry, func(t *testing.T) {
			dir, up := installedOnce(t)
			path := filepath.Join(dir, "temporal", "docker-compose.yml")
			compose, _ := os.ReadFile(path)
			mine := regexp.MustCompile(`- .*:/data/arch-hub`).ReplaceAllLiteralString(string(compose), entry)
			if err := os.WriteFile(path, []byte(mine), 0o644); err != nil {
				t.Fatal(err)
			}
			up(false)
			if out, err := runCmd(t, "new", "--local", "--for-agent"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if after, _ := os.ReadFile(path); string(after) != mine {
				t.Errorf("docker-compose.yml:\n%s", after)
			}
		})
	}
}

// composeWith puts another entry for the hub in docker-compose.yml.
func composeWith(t *testing.T, dir, entry string) {
	t.Helper()
	path := filepath.Join(dir, "temporal", "docker-compose.yml")
	compose, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mine := regexp.MustCompile(`- .*:/data/arch-hub`).ReplaceAllLiteralString(string(compose), entry)
	if err := os.WriteFile(path, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
}

// docker takes the last of two entries: "config arch-hub local" adds one next
// to an entry that the user wrote another way.
func TestNewLocalAgainTakesTheMountInUse(t *testing.T) {
	dir, up := installedOnce(t)
	composeWith(t, dir, "- /srv/old:/data/arch-hub:z")
	if _, err := runCmd(t, "config", "arch-hub", "local", filepath.Join(filepath.Dir(dir), "hub")); err != nil {
		t.Fatal(err)
	}
	up(false)
	out, err := runCmd(t, "new", "--local", "--for-agent")
	if err != nil {
		t.Fatal(err)
	}
	if compose := hubAndRegion(t, dir)["temporal/docker-compose.yml"]; strings.Contains(compose, "/srv/old") || !strings.Contains(compose, filepath.Dir(dir)+"/hub:/data/arch-hub") {
		t.Errorf("docker-compose.yml:\n%s", compose)
	}
	if !strings.Contains(out, "results go to "+filepath.Join(filepath.Dir(dir), "hub")) {
		t.Errorf("the output names another folder:\n%s", out)
	}
}

// The set-up drops the user's lines in .env, so the folder is written out.
func TestNewLocalAgainFillsInAVariableOfTheMount(t *testing.T) {
	for _, entry := range []string{
		"- ${HUBDIR}/x$$y:/data/arch-hub",
		"- type: bind\n        source: ${HUBDIR}/x$$y\n        target: /data/arch-hub",
	} {
		t.Run(entry, func(t *testing.T) {
			dir, up := installedOnce(t)
			composeWith(t, dir, entry)
			writeTree(t, dir, map[string]string{"temporal/.env": "API_BEARER_TOKEN=x\nHUBDIR=/srv/hub\n"})
			up(false)
			if _, err := runCmd(t, "new", "--local", "--for-agent"); err != nil {
				t.Fatal(err)
			}
			if compose := hubAndRegion(t, dir)["temporal/docker-compose.yml"]; !strings.Contains(compose, "/srv/hub/x$$y") || strings.Contains(compose, "HUBDIR") {
				t.Errorf("docker-compose.yml:\n%s", compose)
			}
		})
	}
}

// Where the results are cannot be read, so nothing is written over.
func TestNewLocalAgainStopsAtAMountItCannotRead(t *testing.T) {
	for _, entry := range []string{"- ${NOT_SET}:/data/arch-hub", "- ${HUBDIR:?}:/data/arch-hub", "- type: volume\n        source: myhub\n        target: /data/arch-hub"} {
		t.Run(entry, func(t *testing.T) {
			dir, up := installedOnce(t)
			composeWith(t, dir, entry)
			before := hubAndRegion(t, dir)
			up(false)
			_, err := runCmd(t, "new", "--local", "--for-agent")
			if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
				t.Errorf("error = %v", err)
			}
			if after := hubAndRegion(t, dir); after["temporal/docker-compose.yml"] != before["temporal/docker-compose.yml"] {
				t.Error("docker-compose.yml changed")
			}
			// The way out that the error names.
			if _, err := runCmd(t, "config", "arch-hub", "local", filepath.Join(t.TempDir(), "hub")); err != nil {
				t.Fatal(err)
			}
			up(false)
			if _, err := runCmd(t, "new", "--local", "--for-agent"); err != nil {
				t.Errorf("after the way out: %v", err)
			}
		})
	}
}

// The folder can be in the user's override, which docker merges.
func TestNewLocalAgainSeesTheMountInAnOverride(t *testing.T) {
	dir, up := installedOnce(t)
	loseTheMount(t, dir)
	writeTree(t, dir, map[string]string{"temporal/docker-compose.override.yml": "services:\n  worker:\n    volumes:\n      - /srv/hub:/data/arch-hub\n"})
	before := hubAndRegion(t, dir)
	up(false)
	out, warnings, err := runCmdStderr(t, "new", "--local", "--for-agent")
	if err != nil {
		t.Fatal(err)
	}
	if out += warnings; strings.Contains(out, "config-data") || !strings.Contains(out, "results go to /srv/hub") {
		t.Errorf("output:\n%s", out)
	}
	if after := hubAndRegion(t, dir); after["temporal/docker-compose.yml"] != before["temporal/docker-compose.yml"] {
		t.Errorf("docker-compose.yml:\n%s", after["temporal/docker-compose.yml"])
	}
}

// The set-up writes DYNAMODB_TABLE itself, so it is no line of the user.
func TestNewLocalAgainMakesNoBackupForTheTable(t *testing.T) {
	dir, up := installedOnce(t, []string{"config", "worker-env", "set", "DYNAMODB_TABLE", "mine"})
	up(false)
	if _, err := runCmd(t, "new", "--local", "--for-agent"); err != nil {
		t.Fatal(err)
	}
	if backups, _ := filepath.Glob(filepath.Join(dir, "temporal", ".env.bak.*")); len(backups) > 0 {
		t.Errorf("backups: %v", backups)
	}
}

func TestNewLocalAgainHidesALoginInTheHubURL(t *testing.T) {
	_, up := installedOnce(t, []string{"config", "arch-hub", "github", "--url", "https://u:s3cret@git.corp/o"})
	up(false)
	if out, err := runCmd(t, "new", "--local", "--for-agent"); err != nil || strings.Contains(out, "s3cret") || !strings.Contains(out, "git.corp/o/architecture-hub") {
		t.Errorf("err = %v; output:\n%s", err, out)
	}
}

// A volume of the user's own needs lines that the set-up does not write.
func TestNewLocalAgainStopsAtAVolumeForTheHub(t *testing.T) {
	dir, up := installedOnce(t)
	path := filepath.Join(dir, "temporal", "docker-compose.yml")
	compose, _ := os.ReadFile(path)
	mine := regexp.MustCompile(`- .*:/data/arch-hub`).ReplaceAllString(string(compose), "- myhub:/data/arch-hub") + "  myhub:\n"
	if err := os.WriteFile(path, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	up(false)
	_, err := runCmd(t, "new", "--local", "--for-agent")
	if err == nil || !strings.Contains(err.Error(), "myhub") {
		t.Errorf("error = %v, want one that names the volume", err)
	}
	if after, _ := os.ReadFile(path); string(after) != mine {
		t.Error("docker-compose.yml changed")
	}
}
