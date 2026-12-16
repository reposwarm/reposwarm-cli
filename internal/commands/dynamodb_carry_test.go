package commands

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// fakeDocker stands in for the docker CLI: one container ("ddb1") whose
// files are a map, every call recorded. Nothing real runs.
type fakeDocker struct {
	ids     string            // compose ps -a -q output
	files   map[string][]byte // container path -> content
	calls   []string
	failOn  string // a call prefix that fails
	corrupt bool   // cp into the container writes half the file
}

func (f *fakeDocker) run(dir string, args ...string) ([]byte, error) {
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.failOn != "" && strings.HasPrefix(call, f.failOn) {
		return []byte("Error response from daemon: boom"), errors.New("exit 1")
	}
	switch args[0] {
	case "compose":
		return []byte(f.ids), nil
	case "stop", "start":
		return []byte(args[1]), nil
	case "cp":
		from, to := args[1], args[2]
		if p, ok := strings.CutPrefix(from, "ddb1:"); ok {
			b, ok := f.files[p]
			if !ok {
				return []byte("Error response from daemon: Could not find the file " + p + " in container ddb1"), errors.New("exit 1")
			}
			return nil, os.WriteFile(to, b, 0o600)
		}
		if p, ok := strings.CutPrefix(to, "ddb1:"); ok {
			b, err := os.ReadFile(from)
			if err != nil {
				return nil, err
			}
			if f.corrupt {
				b = b[:len(b)/2]
			}
			f.files[p] = b
			return nil, nil
		}
	}
	return nil, errors.New("unexpected docker call: " + call)
}

var (
	sqliteDB   = []byte("SQLite format 3\x00 tables: keepme, reposwarm-cache")
	otherDB    = []byte("SQLite format 3\x00 a different database")
	layerPath  = bootstrap.DynamoDBOldDBPath
	volumePath = bootstrap.DynamoDBDataDir + "/shared-local-instance.db"
)

func carryRun(t *testing.T, f *fakeDocker, discard bool) (dir, compose string, err error) {
	t.Helper()
	main, rerr := os.ReadFile("../bootstrap/testdata/compose-main-6b6855b.yml")
	if rerr != nil {
		t.Fatal(rerr)
	}
	compose = string(main)
	dir = localInstall(t, compose)
	orig := dockerRun
	dockerRun = f.run
	t.Cleanup(func() { dockerRun = orig })
	discardLocalDB = discard
	t.Cleanup(func() { discardLocalDB = false })
	oldJSON := flagJSON
	flagJSON = true // notes to stderr, quiet
	t.Cleanup(func() { flagJSON = oldJSON })
	err = secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir))
	return dir, compose, err
}

func composeNow(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, config.ComposeSubDir, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The tables reach the volume, are verified, and only then is the file
// changed; the container is left stopped for the recreate.
func TestCarryDynamoDB_CopiesVerifiesThenWrites(t *testing.T) {
	f := &fakeDocker{ids: "ddb1\n", files: map[string][]byte{layerPath: sqliteDB}}
	dir, compose, err := carryRun(t, f, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"compose ps -a -q dynamodb-local",
		"stop ddb1",
		"cp ddb1:" + layerPath,
		"cp ddb1:" + volumePath, // volume must be empty
		"cp ",                   // copy in
		"cp ddb1:" + volumePath, // read back
	}
	if len(f.calls) != len(want) {
		t.Fatalf("calls %q", f.calls)
	}
	for i, w := range want {
		if !strings.HasPrefix(f.calls[i], w) {
			t.Errorf("call %d = %q, want %q...", i, f.calls[i], w)
		}
	}
	if !strings.HasSuffix(f.calls[4], " ddb1:"+volumePath) {
		t.Errorf("copy in = %q", f.calls[4])
	}
	if string(f.files[volumePath]) != string(sqliteDB) {
		t.Error("volume does not hold the tables")
	}
	got := composeNow(t, dir)
	if got == compose || !strings.Contains(got, `"-dbPath", "`+bootstrap.DynamoDBDataDir+`"`) || !strings.Contains(got, "user: root") {
		t.Errorf("compose not updated:\n%s", got)
	}
	staged, _ := filepath.Glob(filepath.Join(dir, config.ComposeSubDir, ".dynamodb-carry-*", "shared-local-instance.db"))
	if len(staged) != 1 {
		t.Errorf("no staged copy kept: %v", staged)
	}
	// Second upgrade: the file is already on -dbPath; no docker call at all.
	f.calls = nil
	if err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir)); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || composeNow(t, dir) != got {
		t.Errorf("second upgrade: calls %q", f.calls)
	}
}

// Every way the copy can fail stops before the file changes, restarts the
// old container once it was stopped, never overwrites the volume, and says
// how to go on.
func TestCarryDynamoDB_RefusesAndChangesNothing(t *testing.T) {
	cases := []struct {
		name        string
		f           *fakeDocker
		wantErr     string
		wantRestart bool
	}{
		{"no container", &fakeDocker{ids: "", files: map[string][]byte{}}, "container is not there", false},
		{"two containers", &fakeDocker{ids: "ddb1\nddb2\n", files: map[string][]byte{}}, "more than one", false},
		{"ps fails", &fakeDocker{ids: "ddb1", files: map[string][]byte{}, failOn: "compose"}, "could not list", false},
		{"stop fails", &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: sqliteDB}, failOn: "stop"}, "could not be stopped", false},
		{"copy out fails", &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: sqliteDB}, failOn: "cp ddb1:" + layerPath}, "could not be copied out", true},
		{"not a database", &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: []byte("half")}}, "not a complete database", true},
		{"volume holds another database", &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: sqliteDB, volumePath: otherDB}}, "already holds a different database", true},
		{"volume unreadable", &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: sqliteDB}, failOn: "cp ddb1:" + volumePath}, "volume could not be read", true},
		{"copy in is partial", &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: sqliteDB}, corrupt: true}, "does not match", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			volBefore, hadVol := c.f.files[volumePath]
			dir, compose, err := carryRun(t, c.f, false)
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			if c.wantErr != "already holds a different database" && !strings.Contains(err.Error(), "--discard-local-db") {
				t.Errorf("no way on named: %v", err)
			}
			if !strings.Contains(err.Error(), "Nothing was changed") {
				t.Errorf("err does not say nothing changed: %v", err)
			}
			if composeNow(t, dir) != compose {
				t.Error("compose changed")
			}
			if bak, _ := filepath.Glob(filepath.Join(dir, config.ComposeSubDir, "*.bak.*")); len(bak) != 0 {
				t.Errorf("backups made: %v", bak)
			}
			restarted := false
			for _, cl := range c.f.calls {
				restarted = restarted || cl == "start ddb1"
			}
			if restarted != c.wantRestart {
				t.Errorf("restarted = %v, want %v (%q)", restarted, c.wantRestart, c.f.calls)
			}
			if hadVol && string(c.f.files[volumePath]) != string(volBefore) {
				t.Error("volume database overwritten")
			}
		})
	}
}

func TestCarryDynamoDB_NothingToCarryOrAlreadyThere(t *testing.T) {
	t.Run("no tables yet", func(t *testing.T) {
		f := &fakeDocker{ids: "ddb1", files: map[string][]byte{}}
		dir, compose, err := carryRun(t, f, false)
		if err != nil {
			t.Fatal(err)
		}
		if composeNow(t, dir) == compose {
			t.Error("compose not updated")
		}
		if _, ok := f.files[volumePath]; ok {
			t.Error("something copied")
		}
	})
	t.Run("an earlier run already copied it", func(t *testing.T) {
		f := &fakeDocker{ids: "ddb1", files: map[string][]byte{layerPath: sqliteDB, volumePath: sqliteDB}}
		dir, compose, err := carryRun(t, f, false)
		if err != nil {
			t.Fatal(err)
		}
		if composeNow(t, dir) == compose {
			t.Error("compose not updated")
		}
		for _, cl := range f.calls {
			if strings.HasSuffix(cl, " ddb1:"+volumePath) && !strings.HasPrefix(cl, "cp ddb1:") {
				t.Errorf("copied over the volume: %q", cl)
			}
		}
	})
}

// --discard-local-db: no docker call, the file is updated, a warning says
// the tables are lost.
func TestCarryDynamoDB_DiscardFlag(t *testing.T) {
	f := &fakeDocker{ids: "", files: map[string][]byte{}}
	dir, compose, err := carryRun(t, f, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Errorf("docker called: %q", f.calls)
	}
	if composeNow(t, dir) == compose {
		t.Error("compose not updated")
	}
}

func TestUpgradeCmd_HasDiscardFlag(t *testing.T) {
	if newUpgradeCmd("1.0.0").Flags().Lookup("discard-local-db") == nil {
		t.Fatal("no --discard-local-db flag")
	}
}
