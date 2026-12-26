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

		dir = install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + entry + "\n"}), false, nil)
		if err := RemoveComposeWorkerMount(dir, archHubDir); err != nil {
			t.Fatal(err)
		}
		if compose := readFile(t, composeFile(dir)); compose != TemporalComposeLocal() {
			t.Errorf("%s, removed:\n%s", entry, serviceBlock(compose, "worker"))
		}
	}
}

// Docker drops a comment after a value and takes "export" before a name.
func TestLocalHubReadsAsDockerDoes(t *testing.T) {
	const env = "ARCH_HUB_MODE=local\n"
	for _, tc := range []struct{ name, env, entry, folder string }{
		{"a comment after the mode", "ARCH_HUB_MODE=local # mine\n", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"a comment after the path", env + "ARCH_HUB_LOCAL_PATH='/data/arch-hub' # here\n", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"export and quotes", "export ARCH_HUB_MODE=\"local\"\n", "- /srv/hub:/data/arch-hub", "/srv/hub"},
		{"a double slash", env, "- /srv/hub:/data//arch-hub", "/srv/hub"},
		{"broken by an earlier release", env, "- type: bind\n      - /srv/hub:/data/arch-hub\n        source: \"/srv/cloud\"\n        target: /x", "/srv/hub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + tc.entry + "\n"}), false, map[string]string{
				"worker.env": tc.env,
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
			if !strings.Contains(workerMounts(t, again), "arch-hub") {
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

// The set-up does not keep the variables of .env nor an anchor, so it cannot take
// such an entry over. It says so before it changes anything.
func TestLocalHubRefusesAnEntryThatNeedsMore(t *testing.T) {
	for entry, fails := range map[string]bool{
		"- ${DIR}/results:/data/arch-hub":       true,
		"- ${DIR:-/srv}/results:/data/arch-hub": true,
		"- /srv/hub:${AT}":                      true,
		"- ${BOTH}":                             true,
		"- type: bind\n        source: /srv/hub\n        target: ${AT}":                            true,
		"- type: bind\n        source: /srv/hub\n        target: /data/arch-hub\n        bind: *b": true,
		"- /data/arch-hub":                           true,
		"- /srv/$$x:/data/arch-hub":                  false,
		"- /srv/hub:/data/arch-hub\n      - ${BOTH}": false,
	} {
		compose := strings.Replace(TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + entry + "\n"}), "services:", "x-b: &b\n  create_host_path: true\nservices:", 1)
		dir := install(t, compose, false, map[string]string{"worker.env": "ARCH_HUB_MODE=local\n"})
		if err := checkArchHub(dir, false); (err != nil) != fails || fails && !strings.Contains(err.Error(), "config arch-hub local") {
			t.Errorf("%s: err = %v", entry, err)
		}
	}
}

// The worker can take its volumes from another place, which is not read here.
func TestLocalHubRefusesVolumesFromAnotherPlace(t *testing.T) {
	for _, from := range []string{"<<: *b", "extends: base"} {
		compose := "x-b: &b\n  volumes:\n    - /srv/hub:/data/arch-hub\n" + composeWithVolumes("    "+from+"\n")
		dir := install(t, compose, false, map[string]string{"worker.env": "ARCH_HUB_MODE=local\n"})
		if err := checkArchHub(dir, false); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("%s: err = %v", from, err)
		}
	}
}

// docker merges an override by target, so the nearest mount of both files counts.
func TestLocalHubTakesTheNearestMountOfBothFiles(t *testing.T) {
	for _, tc := range []struct{ name, entry, override, folder, lines string }{
		{"above the hub", "- /srv/hub:/data/arch-hub", "- /mnt/big:/data", "/srv/hub", "      - /srv/hub:/data/arch-hub\n"},
		{"the hub itself", "- /srv/hub:/data/arch-hub", "- /mnt/hub:/data/arch-hub", "/mnt/hub", ""},
		{"all data, no hub", "- config-data:/data", "- /mnt/big:/data", "/mnt/big", ""},
	} {
		dir := install(t, TemporalComposeLocalWith(ComposeOptions{hubMount: "      " + tc.entry + "\n"}), false, map[string]string{
			"worker.env":                  "ARCH_HUB_MODE=local\n",
			"docker-compose.override.yml": "services:\n  worker:\n    volumes:\n      " + tc.override + "\n",
		})
		workerEnv, _ := readPlainEnv(filepath.Join(dir, ComposeSubDir, "worker.env"))
		mount, lost, err := localHub(filepath.Join(dir, ComposeSubDir), workerEnv)
		if err != nil || lost || mount.source != tc.folder || mount.lines != tc.lines {
			t.Errorf("%s: mount = %+v, lost = %v, err = %v", tc.name, mount, lost, err)
		}
	}
}
