package bootstrap

import (
	"path/filepath"
	"strings"
	"testing"
)

// workerMounts returns the container paths of the worker's volumes.
func workerMounts(t *testing.T, compose string) string {
	t.Helper()
	doc, err := parseCompose([]byte(compose))
	if err != nil {
		t.Fatalf("%v\n%s", err, compose)
	}
	var targets []string
	for _, item := range mapGet(doc.service("worker"), "volumes").Content {
		targets = append(targets, mountTarget(item))
	}
	return strings.Join(targets, " ")
}

// The mount of the AWS folder has more than one line. The folder of the hub must
// not be written into the middle of it.
func TestHubMountNextToAMountOfMoreLines(t *testing.T) {
	const awsAndHub = "/data " + AWSContainerDir + " " + archHubDir
	dir := install(t, TemporalComposeLocalWith(ComposeOptions{AWSDir: "/home/u/cloud"}), false, nil)
	for _, folder := range []string{"/srv/one", "/srv/two"} {
		if err := UpdateComposeWorkerMount(dir, folder, archHubDir); err != nil {
			t.Fatal(err)
		}
		compose := readFile(t, composeFile(dir))
		if got := workerMounts(t, compose); got != awsAndHub || !strings.Contains(compose, folder+":"+archHubDir) {
			t.Errorf("mounts = %s\n%s", got, serviceBlock(compose, "worker"))
		}
	}
	if err := RemoveComposeWorkerMount(dir, archHubDir); err != nil {
		t.Fatal(err)
	}
	if got := workerMounts(t, readFile(t, composeFile(dir))); got != "/data "+AWSContainerDir {
		t.Errorf("mounts after the removal = %s", got)
	}
}

// Whatever way the user wrote the entry, one entry is left.
func TestHubMountTakesThePlaceOfEveryForm(t *testing.T) {
	for _, entry := range []string{
		"- /srv/old:/data/arch-hub:z",
		`- "/srv/my old:/data/arch-hub/"`,
		"- type: bind\n        source: /srv/old\n        target: /data/arch-hub",
		"- type: bind\n        source: /srv/old\n        target: /data/arch-hub\n\n      # mine\n        read_only: false",
		"- /srv/old:/data/arch-hub\r",
	} {
		dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + entry + "\n"}), false, nil)
		if err := UpdateComposeWorkerMount(dir, "/srv/new", archHubDir); err != nil {
			t.Fatal(err)
		}
		if compose := readFile(t, composeFile(dir)); strings.Contains(compose, "old") || strings.Count(workerMounts(t, compose), archHubDir) != 1 {
			t.Errorf("%s:\n%s", entry, serviceBlock(compose, "worker"))
		}
	}
}

// Docker drops a comment after a value, takes "export" before a name, and fills
// in variables anywhere in an entry.
func TestLocalHubReadsAsDockerDoes(t *testing.T) {
	const env = "ARCH_HUB_MODE=local\n"
	for _, tc := range []struct{ name, env, entry, folder string }{
		{"a comment after the mode", "ARCH_HUB_MODE=local # mine\n", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"a comment after the path", env + "ARCH_HUB_LOCAL_PATH='/data/arch-hub' # here\n", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"export and quotes", "export ARCH_HUB_MODE=\"local\"\n", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"a variable with a comment", env, "- ${DIR}:/data/arch-hub", "/srv/x"},
		{"variables all over", env, "- ${DIR}/a:${AT}:${HOW}", "/srv/x/a"},
		{"variables in long syntax", env, "- type: bind\n        source: ${DIR}\n        target: ${AT}\n        read_only: ${RO}", "/srv/x"},
		{"a variable in a variable", env, "- ${NEST}:/data/arch-hub", "/srv/x/n"},
		{"a double slash", env, "- /srv/hub:/data//arch-hub", "/srv/hub"},
		{"broken by an earlier release", env, "- type: bind\n      - /srv/hub:/data/arch-hub\n        source: \"/srv/cloud\"\n        target: /x", "/srv/hub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + tc.entry + "\n"}), false, map[string]string{
				"worker.env": tc.env,
				".env":       "DIR=/srv/x # note\nAT=\"/data/arch-hub\"\nHOW=rw\nRO=false\nNEST=${DIR}/n\n",
			})
			if err := checkArchHub(dir, true); err != nil {
				t.Fatal(err)
			}
			if got := DescribeArchHub(dir); got != tc.folder {
				t.Errorf("results go to %q, want %q", got, tc.folder)
			}
			workerEnv, err := readPlainEnv(filepath.Join(dir, ComposeSubDir, "worker.env"))
			if err != nil {
				t.Fatal(err)
			}
			mount, lost, err := localHub(filepath.Join(dir, ComposeSubDir), workerEnv)
			if err != nil || lost {
				t.Fatalf("lost = %v, err = %v", lost, err)
			}
			again := TemporalComposeLocalWith(ComposeOptions{hubMount: mount.lines})
			if strings.Contains(mount.lines, "${") || strings.Contains(mount.lines, `"false"`) || !strings.Contains(workerMounts(t, again), "arch-hub") {
				t.Errorf("the new entry:\n%s", mount.lines)
			}
		})
	}
}

// A login with a comment after it is whole, and a replace keeps it.
func TestHubSettingsKeepLinesWithComments(t *testing.T) {
	const lines = "ARCH_HUB_BASE_URL=\"https://github.com/o\" # corp\nGITHUB_TOKEN=\"ghp_FAKE\" # till may\n"
	if got := string(hubSettings(parseEnvFile([]byte(lines + "OTHER=1\n"))).bytes()); got != lines {
		t.Errorf("kept:\n%s", got)
	}
	if got := string(hubSettings(parseEnvFile([]byte("ARCH_HUB_MODE=git\nGITLAB_TOKEN=\"a\nb\"\n"))).bytes()); got != "ARCH_HUB_MODE=git\n" {
		t.Errorf("a cut value was kept:\n%s", got)
	}
}

// A replace deletes a volume that an override names, with the results in it.
func TestAReplaceStopsAtAHubVolumeInAnOverride(t *testing.T) {
	dir := install(t, TemporalComposeLocal(), false, map[string]string{
		"worker.env":                  "ARCH_HUB_MODE=local\n",
		"docker-compose.override.yml": "services:\n  worker:\n    volumes:\n      - mine:/data/arch-hub\nvolumes:\n  mine:\n",
	})
	if err := checkArchHub(dir, false); err != nil {
		t.Errorf("a set-up that keeps the data: %v", err)
	}
	if err := checkArchHub(dir, true); err == nil || !strings.Contains(err.Error(), "mine") || !strings.Contains(err.Error(), "Copy what you need") {
		t.Errorf("err = %v, want one that names the volume and says to copy", err)
	}
}

// A file that cannot be read can name a folder. Nothing is written over it.
func TestLocalHubStopsAtABrokenComposeFile(t *testing.T) {
	for _, entry := range []string{"- ~/hub:/data/arch-hub", "- /srv/hub:/data/arch-hub:z"} {
		dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + entry + "\n"})+"  : bad: [\n", false, map[string]string{"worker.env": "ARCH_HUB_MODE=local\n"})
		if err := checkArchHub(dir, false); err == nil || !strings.Contains(err.Error(), "Repair") {
			t.Errorf("%s: err = %v, want one that says to repair the file", entry, err)
		}
	}
}

// The results can be in a folder below the one that is mounted.
func TestLocalHubFindsTheMountAboveThePath(t *testing.T) {
	for _, tc := range []struct{ name, path, entry, folder string }{
		{"below the hub's folder", "/data/arch-hub/team", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"the folder of all data", "/data/arch-hub", "- /srv/all:/data", "/srv/all"},
		{"the nearest", "/data/arch-hub/team", "- /srv/team:/data/arch-hub/team\n      - /srv/hub:/data/arch-hub", "/srv/team"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + tc.entry + "\n"}), false, map[string]string{
				"worker.env": "ARCH_HUB_MODE=local\nARCH_HUB_LOCAL_PATH=" + tc.path + "\n",
			})
			workerEnv, _ := readPlainEnv(filepath.Join(dir, ComposeSubDir, "worker.env"))
			mount, lost, err := localHub(filepath.Join(dir, ComposeSubDir), workerEnv)
			if err != nil || lost || mount.source != tc.folder || !strings.Contains(mount.lines, tc.folder+":") {
				t.Errorf("mount = %+v, lost = %v, err = %v", mount, lost, err)
			}
		})
	}
}

// A path of the user's own in the volume stays there; only a replace deletes it.
func TestAReplaceStopsAtAPathInTheVolume(t *testing.T) {
	dir := install(t, TemporalComposeLocal(), false, map[string]string{"worker.env": "ARCH_HUB_MODE=local\nARCH_HUB_LOCAL_PATH=/data/results\n"})
	if err := checkArchHub(dir, false); err != nil {
		t.Error(err)
	}
	if err := checkArchHub(dir, true); err == nil || !strings.Contains(err.Error(), "/old/results") {
		t.Errorf("err = %v, want one that shows the results", err)
	}
	if got := DescribeArchHub(dir); got != "/data/results in the worker" {
		t.Errorf("results go to %q", got)
	}
}

// A variable of another shell leaves a path that is not the user's folder.
func TestLocalHubRefusesAnUnsetVariable(t *testing.T) {
	for entry, fails := range map[string]bool{"- ${NOT_SET}/results:/data/arch-hub": true, "- $NOT_SET/results:/data/arch-hub": true, "- ${NOT_SET:-/srv}/results:/data/arch-hub": false, "- /srv/$$x:/data/arch-hub": false} {
		dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + entry + "\n"}), false, map[string]string{"worker.env": "ARCH_HUB_MODE=local\n"})
		if err := checkArchHub(dir, false); (err != nil) != fails {
			t.Errorf("%s: err = %v", entry, err)
		}
	}
}

// An alias has no anchor in the new file.
func TestLocalHubWritesAnAliasOut(t *testing.T) {
	compose := TemporalComposeLocalWith(ComposeOptions{hubMount: "      - type: bind\n        source: /srv/hub\n        target: /data/arch-hub\n        bind: *b\n"})
	compose = strings.Replace(compose, "services:", "x-b: &b\n  create_host_path: true\nservices:", 1)
	dir := install(t, compose, false, map[string]string{"worker.env": "ARCH_HUB_MODE=local\n"})
	workerEnv, _ := readPlainEnv(filepath.Join(dir, ComposeSubDir, "worker.env"))
	mount, _, err := localHub(filepath.Join(dir, ComposeSubDir), workerEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := workerMounts(t, TemporalComposeLocalWith(ComposeOptions{hubMount: mount.lines})); got != "/data /data/arch-hub" {
		t.Errorf("mounts = %s", got)
	}
}

// A layout that the edit does not know is named and left as it is.
func TestHubMountLeavesAnUnknownLayoutAlone(t *testing.T) {
	plain := TemporalComposeLocal()
	for name, compose := range map[string]string{
		"a comment after volumes": strings.Replace(plain, "    volumes:\n      - config-data:/data\n\n  ui:", "    volumes: # mine\n      - config-data:/data\n\n  ui:", 1),
		"a flow list":             strings.Replace(plain, "    volumes:\n      - config-data:/data\n\n  ui:", "    volumes: [\"config-data:/data\"]\n\n  ui:", 1),
		"a comment after worker":  strings.Replace(plain, "  worker:\n", "  worker: # mine\n", 1),
	} {
		if compose == plain {
			t.Fatalf("%s: the text was not changed", name)
		}
		dir := install(t, compose, false, nil)
		if err := UpdateComposeWorkerMount(dir, "/srv/hub", archHubDir); err == nil || !strings.Contains(err.Error(), "/srv/hub:/data/arch-hub") {
			t.Errorf("%s: err = %v, want one with the line to add", name, err)
		}
		if after := readFile(t, composeFile(dir)); after != compose {
			t.Errorf("%s: the file changed", name)
		}
	}
}
