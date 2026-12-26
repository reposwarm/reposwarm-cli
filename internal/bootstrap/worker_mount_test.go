package bootstrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	hubLine  = "      - /srv/hub:" + archHubDir + "\n"
	awsFirst = "      - type: bind\n"
)

// composeWithVolumes is a small compose file with these lines for the worker.
func composeWithVolumes(worker string) string {
	return "services:\n  api:\n    image: a\n    volumes:\n      - config-data:/data\n\n  worker:\n    image: w\n" + worker + "\n  ui:\n    image: u\nvolumes:\n  config-data:\n"
}

// Earlier releases wrote the hub line into the middle of the AWS mount.
// Such a file is mended, whatever the user asks for.
func TestHubMountMendsTheFileOfAnEarlierRelease(t *testing.T) {
	whole := TemporalComposeLocalWith(ComposeOptions{AWSDir: "/home/u/cloud"})
	for _, end := range []string{"\n", "\r\n"} {
		whole := strings.ReplaceAll(whole, "\n", end)
		cut := strings.Replace(whole, strings.TrimSpace(awsFirst)+end, strings.TrimSpace(awsFirst)+end+hubLine, 1)
		if _, err := parseCompose([]byte(cut)); err == nil {
			t.Fatal("the file is not broken")
		}

		dir := install(t, cut, false, nil)
		if err := RemoveComposeWorkerMount(dir, archHubDir); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, composeFile(dir)); got != whole {
			t.Errorf("after the removal:\n%s", serviceBlock(got, "worker"))
		}

		dir = install(t, cut, false, nil)
		if err := UpdateComposeWorkerMount(dir, "/srv/new", archHubDir); err != nil {
			t.Fatal(err)
		}
		got := readFile(t, composeFile(dir))
		if strings.Replace(got, "      - /srv/new:"+archHubDir+end, "", 1) != whole {
			t.Errorf("after the change:\n%s", serviceBlock(got, "worker"))
		}
		if mounts := workerMounts(t, got); !strings.Contains(mounts, archHubDir) || !strings.Contains(mounts, AWSContainerDir) {
			t.Errorf("mounts = %s", mounts)
		}
	}
}

// Whatever the layout, only the line of the hub comes and goes.
func TestHubMountChangesOnlyItsLine(t *testing.T) {
	for name, compose := range map[string]string{
		"no volumes":            composeWithVolumes(""),
		"comments":              composeWithVolumes("    volumes: # mine\n      # data\n      - config-data:/data # all\n      # end\n"),
		"lists with no indent":  composeWithVolumes("    volumes:\n    - config-data:/data\n    environment:\n    - A=b\n"),
		"a comment at worker":   strings.Replace(composeWithVolumes("    volumes:\n      - config-data:/data\n"), "worker:", "worker: # mine", 1),
		"four spaces":           "services:\n    worker:\n        image: w\n        volumes:\n            - config-data:/data\n",
		"the end of the file":   "services:\n  worker:\n    image: w\n    volumes:\n      - a:/a\n      - type: bind\n        source: /b\n        target: /b",
		"windows line ends":     strings.ReplaceAll(composeWithVolumes("    volumes:\n      - config-data:/data\n"), "\n", "\r\n"),
		"mixed line ends":       composeWithVolumes("    volumes:\r\n      - config-data:/data\n"),
		"a variable in another": composeWithVolumes("    volumes:\n      - ${CACHE}:${CACHE}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			dir := install(t, compose, false, nil)
			for _, folder := range []string{"/srv/one", "/srv/my hub #2 $x"} {
				if err := UpdateComposeWorkerMount(dir, folder, archHubDir); err != nil {
					t.Fatal(err)
				}
				got := readFile(t, composeFile(dir))
				if mounts := workerMounts(t, got); strings.Count(mounts, archHubDir) != 1 || !strings.Contains(got, strings.ReplaceAll(folder, "$", "$$")+":"+archHubDir) {
					t.Errorf("mounts = %s\n%s", mounts, got)
				}
			}
			if err := RemoveComposeWorkerMount(dir, archHubDir); err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, composeFile(dir)); strings.TrimSuffix(got, "\n") != strings.TrimSuffix(compose, "\n") {
				t.Errorf("after both:\n%q\nbefore:\n%q", got, compose)
			}
		})
	}
}

// A form that cannot be edited for sure stays byte for byte, and the error says
// what to do. A removal with nothing to remove is fine.
func TestHubMountLeavesAFormItCannotEditAlone(t *testing.T) {
	const update, remove = 1, 2
	for name, tc := range map[string]struct {
		compose string
		fails   int
	}{
		"a list on one line":       {composeWithVolumes("    volumes: [\"config-data:/data\"]\n"), update},
		"the hub in such a list":   {composeWithVolumes("    volumes: [\"config-data:/data\", \"/srv/hub:/data/arch-hub\"]\n"), update | remove},
		"a list of two services":   {strings.Replace(composeWithVolumes("    volumes: *v\n"), "volumes:\n      - config", "volumes: &v\n"+hubLine+"      - config", 1), update | remove},
		"volumes from a merge":     {"x-b: &b\n  volumes:\n    - config-data:/data\n" + composeWithVolumes("    <<: *b\n"), update},
		"an anchor in use":         {composeWithVolumes("    volumes:\n      - &h /srv/hub:/data/arch-hub\n    labels:\n      - *h\n"), update | remove},
		"a file on one line":       {`{"services":{"worker":{"image":"w","volumes":["/srv/hub:/data/arch-hub"]}}}`, update | remove},
		"an empty worker":          {"services:\n  worker: {}\n", update},
		"line ends of an old Mac":  {strings.ReplaceAll(composeWithVolumes("    volumes:\n"+hubLine), "\n", "\r"), update | remove},
		"no worker":                {"services:\n  api:\n    image: a\n", update},
		"no YAML":                  {composeWithVolumes("    volumes:\n" + hubLine + "  : bad: [\n"), update | remove},
		"an entry over many lines": {composeWithVolumes("    volumes:\n      - >-\n        /srv/hub:/data/arch-hub\n"), update | remove},
	} {
		t.Run(name, func(t *testing.T) {
			dir := install(t, tc.compose, false, nil)
			for _, change := range []struct {
				kind int
				err  error
				word string
			}{
				{update, UpdateComposeWorkerMount(dir, "/srv/new", archHubDir), "/srv/new:" + archHubDir},
				{remove, RemoveComposeWorkerMount(dir, archHubDir), "Take the entry"},
			} {
				if fails := tc.fails&change.kind != 0; fails != (change.err != nil) || fails && !strings.Contains(change.err.Error(), change.word) {
					t.Errorf("err = %v, want one with %q: %v", change.err, change.word, fails)
				}
			}
			if got := readFile(t, composeFile(dir)); got != tc.compose {
				t.Errorf("the file changed:\n%s", got)
			}
		})
	}
}

// The way out that the error names works.
func TestHubMountTakesTheEntryThatTheUserAdded(t *testing.T) {
	compose := composeWithVolumes("    volumes: [\"config-data:/data\", \"/srv/new:/data/arch-hub\"]\n")
	dir := install(t, compose, false, nil)
	if err := UpdateComposeWorkerMount(dir, "/srv/new", archHubDir); err != nil {
		t.Error(err)
	}
	if got := readFile(t, composeFile(dir)); got != compose {
		t.Errorf("the file changed:\n%s", got)
	}
}

func TestHubMountRefusesAFolderThatDockerCannotMount(t *testing.T) {
	compose := composeWithVolumes("")
	dir := install(t, compose, false, nil)
	if err := UpdateComposeWorkerMount(dir, "/srv/a:b", archHubDir); err == nil {
		t.Error("no error")
	}
	if got := readFile(t, composeFile(dir)); got != compose {
		t.Errorf("the file changed:\n%s", got)
	}
}

// A file behind a link stays there.
func TestHubMountKeepsALink(t *testing.T) {
	dir := install(t, composeWithVolumes(""), false, nil)
	real := filepath.Join(t.TempDir(), "mine.yml")
	if err := os.Rename(composeFile(dir), real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, composeFile(dir)); err != nil {
		t.Fatal(err)
	}
	if err := UpdateComposeWorkerMount(dir, "/srv/hub", archHubDir); err != nil {
		t.Fatal(err)
	}
	if target, _ := os.Readlink(composeFile(dir)); target != real || !strings.Contains(readFile(t, real), "/srv/hub:") {
		t.Errorf("link to %q, file:\n%s", target, readFile(t, real))
	}
}
