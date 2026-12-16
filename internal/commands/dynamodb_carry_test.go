package commands

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

const ddbID = "0123456789ab"

// fakeDocker stands in for the docker CLI: one old DynamoDB Local container
// whose layer and volume are maps, every call recorded. The helper
// container ("run") is simulated from the staged file on disk. Nothing
// real runs.
type fakeDocker struct {
	ids      string            // compose ps -a -q stdout
	psStderr string            // compose ps stderr (warnings)
	mounts   []string          // nil means the data volume
	layer    map[string][]byte // container layer path -> content
	volume   map[string][]byte // volume path -> content
	calls    []string
	failOn   string // a call prefix that fails
	partial  bool   // the helper's copy is short (PARTIAL)
	stopped  bool   // the old container was not running
	workDir  string // "" means the image's /home/dynamodblocal
}

func (f *fakeDocker) run(dir string, args ...string) ([]byte, []byte, error) {
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.failOn != "" && strings.HasPrefix(call, f.failOn) {
		return nil, []byte("Error response from daemon: boom"), errors.New("exit 1")
	}
	switch args[0] {
	case "compose":
		if args[1] == "ps" {
			return []byte(f.ids), []byte(f.psStderr), nil
		}
		return nil, nil, nil // compose up
	case "inspect":
		m := f.mounts
		if m == nil {
			m = []string{"/x", bootstrap.DynamoDBDataDir}
		}
		wd := f.workDir
		if wd == "" {
			wd = "/home/dynamodblocal"
		}
		return []byte(fmt.Sprintf("sha256:img|%v|%s|%s \n", !f.stopped, wd, strings.Join(m, " "))), nil, nil
	case "stop", "start":
		return []byte(args[1]), nil, nil
	case "cp":
		p, _ := strings.CutPrefix(args[1], ddbID+":")
		b, ok := f.layer[p]
		if !ok {
			return nil, []byte("Error response from daemon: Could not find the file " + p + " in container " + ddbID), errors.New("exit 1")
		}
		return nil, nil, os.WriteFile(args[2], b, 0o600)
	case "run":
		return f.helper(args)
	}
	return nil, nil, errors.New("unexpected docker call: " + call)
}

func (f *fakeDocker) helper(args []string) ([]byte, []byte, error) {
	var stage string
	for i, a := range args {
		if a == "-v" {
			stage = strings.TrimSuffix(args[i+1], ":/carry:ro")
		}
	}
	staged, err := os.ReadFile(filepath.Join(stage, dynamoDBFile))
	if err != nil {
		return nil, nil, err
	}
	have, ok := f.volume[volumePath]
	switch args[len(args)-1] {
	case carryScript:
		switch {
		case ok && string(have) == string(staged):
			return []byte("SAME\n"), nil, nil
		case ok:
			return []byte("DIFFERENT\n"), nil, errors.New("exit 3")
		case f.partial:
			return []byte("PARTIAL\n"), nil, errors.New("exit 4")
		}
		f.volume[volumePath] = staged
		return []byte("CARRIED\n"), nil, nil
	case undoScript:
		if ok && string(have) == string(staged) {
			delete(f.volume, volumePath)
		}
		return []byte("UNDONE\n"), nil, nil
	}
	return nil, nil, errors.New("unexpected script")
}

func newFake(layer map[string][]byte) *fakeDocker {
	return &fakeDocker{ids: ddbID + "\n", layer: layer, volume: map[string][]byte{}}
}

var (
	sqliteDB   = []byte("SQLite format 3\x00 tables: keepme, reposwarm-cache")
	otherDB    = []byte("SQLite format 3\x00 a different database")
	layerPath  = bootstrap.DynamoDBOldDBPath
	volumePath = bootstrap.DynamoDBDataDir + "/" + dynamoDBFile
	recreate   = "compose up -d --no-deps --force-recreate dynamodb-local"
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

func checkCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("call %d = %q, want %q...", i, got[i], w)
		}
	}
}

// The tables reach the volume through the helper, and only then is the file
// changed and DynamoDB Local recreated on it. A second upgrade does nothing.
func TestCarryDynamoDB_CopiesVerifiesThenWrites(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	dir, compose, err := carryRun(t, f, false)
	if err != nil {
		t.Fatal(err)
	}
	checkCalls(t, f.calls,
		"compose ps -a -q dynamodb-local",
		"inspect -f",
		"stop "+ddbID,
		"cp "+ddbID+":"+layerPath+"-journal",
		"cp "+ddbID+":"+layerPath+"-wal",
		"cp "+ddbID+":"+layerPath+" ",
		"run --rm --volumes-from "+ddbID+" -v ",
		recreate,
	)
	if !strings.Contains(f.calls[6], " --user root --entrypoint /bin/sh sha256:img -c ") {
		t.Errorf("helper = %q", f.calls[6])
	}
	if string(f.volume[volumePath]) != string(sqliteDB) {
		t.Error("volume does not hold the tables")
	}
	got := composeNow(t, dir)
	if got == compose || !strings.Contains(got, `"-dbPath", "`+bootstrap.DynamoDBDataDir+`"`) || !strings.Contains(got, "user: root") {
		t.Errorf("compose not updated:\n%s", got)
	}
	staged, _ := filepath.Glob(filepath.Join(dir, config.ComposeSubDir, ".dynamodb-carry-*", dynamoDBFile))
	if len(staged) != 1 {
		t.Errorf("no staged copy kept: %v", staged)
	}
	f.calls = nil
	if err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir)); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || composeNow(t, dir) != got {
		t.Errorf("second upgrade: calls %q", f.calls)
	}
}

// Every way the carry can fail stops before the file changes, restarts the
// old container once it was stopped, never overwrites the volume, and says
// how to go on.
func TestCarryDynamoDB_RefusesAndChangesNothing(t *testing.T) {
	db := map[string][]byte{layerPath: sqliteDB}
	cases := []struct {
		name        string
		f           *fakeDocker
		wantErr     string
		wantRestart bool
	}{
		{"no container", &fakeDocker{ids: "", layer: db}, "container is not there", false},
		{"two containers", &fakeDocker{ids: ddbID + "\nfedcba987654\n", layer: db}, "more than one", false},
		{"odd id", &fakeDocker{ids: "ddb1\n", layer: db}, "unexpected container id", false},
		{"ps fails", &fakeDocker{ids: ddbID, layer: db, failOn: "compose ps"}, "could not list", false},
		{"inspect fails", &fakeDocker{ids: ddbID, layer: db, failOn: "inspect"}, "could not be inspected", false},
		{"no volume mount", &fakeDocker{ids: ddbID, layer: db, mounts: []string{"/elsewhere"}}, "has no volume at", false},
		{"stop fails", &fakeDocker{ids: ddbID, layer: db, failOn: "stop"}, "could not be stopped", false},
		{"own working dir", &fakeDocker{ids: ddbID, layer: db, workDir: "/data"}, "not clear where its tables are", false},
		{"was stopped: left stopped", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: []byte("half")}, stopped: true}, "not a complete database", false},
		{"journal left", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: sqliteDB, layerPath + "-journal": []byte("j")}}, "not closed cleanly", true},
		{"wal left", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: sqliteDB, layerPath + "-wal": []byte("w")}}, "not closed cleanly", true},
		{"copy out fails", &fakeDocker{ids: ddbID, layer: db, failOn: "cp " + ddbID + ":" + layerPath + " "}, "could not be copied out", true},
		{"not a database", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: []byte("half")}}, "not a complete database", true},
		{"volume holds another database", &fakeDocker{ids: ddbID, layer: db, volume: map[string][]byte{volumePath: otherDB}}, "already holds a different database", true},
		{"copy in is partial", &fakeDocker{ids: ddbID, layer: db, partial: true}, "PARTIAL", true},
		{"helper fails to start", &fakeDocker{ids: ddbID, layer: db, failOn: "run"}, "ERROR", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.f.volume == nil {
				c.f.volume = map[string][]byte{}
			}
			volBefore, hadVol := c.f.volume[volumePath]
			dir, compose, err := carryRun(t, c.f, false)
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			discardAdvice := strings.Contains(err.Error(), "--discard-local-db")
			if differ := c.wantErr == "already holds a different database"; discardAdvice == differ {
				t.Errorf("--discard-local-db advice = %v: %v", discardAdvice, err)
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
				restarted = restarted || cl == "start "+ddbID
				if strings.HasPrefix(cl, "compose up") {
					t.Errorf("recreated: %q", cl)
				}
			}
			if restarted != c.wantRestart {
				t.Errorf("restarted = %v, want %v (%q)", restarted, c.wantRestart, c.f.calls)
			}
			if hadVol && string(c.f.volume[volumePath]) != string(volBefore) {
				t.Error("volume database overwritten")
			}
			if !hadVol && c.f.volume[volumePath] != nil {
				t.Error("volume left with a copy")
			}
		})
	}
}

// Warnings on stderr do not become container ids.
func TestCarryDynamoDB_StderrWarningsIgnored(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	f.psStderr = "WARN[0000] The \"X\" variable is not set. Defaulting to a blank string.\n"
	if _, _, err := carryRun(t, f, false); err != nil {
		t.Fatal(err)
	}
}

func TestCarryDynamoDB_NothingToCarryOrAlreadyThere(t *testing.T) {
	t.Run("no tables yet", func(t *testing.T) {
		f := newFake(map[string][]byte{})
		dir, compose, err := carryRun(t, f, false)
		if err != nil {
			t.Fatal(err)
		}
		if composeNow(t, dir) == compose {
			t.Error("compose not updated")
		}
		if len(f.volume) != 0 {
			t.Error("something copied")
		}
		if f.calls[len(f.calls)-1] != recreate {
			t.Errorf("not recreated: %q", f.calls)
		}
	})
	t.Run("an earlier run already copied it", func(t *testing.T) {
		f := newFake(map[string][]byte{layerPath: sqliteDB})
		f.volume[volumePath] = sqliteDB
		dir, compose, err := carryRun(t, f, false)
		if err != nil {
			t.Fatal(err)
		}
		if composeNow(t, dir) == compose {
			t.Error("compose not updated")
		}
	})
}

// A failed recreate after a good carry stops the upgrade with an error
// that says the tables are on the volume and how to go on.
func TestCarryDynamoDB_RecreateFails(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	f.failOn = "compose up"
	dir, compose, err := carryRun(t, f, false)
	if err == nil || !strings.Contains(err.Error(), "could not be recreated") || !strings.Contains(err.Error(), "Do not start the old container") {
		t.Fatalf("err = %v", err)
	}
	if composeNow(t, dir) == compose || string(f.volume[volumePath]) != string(sqliteDB) {
		t.Error("carry not kept")
	}
}

// A compose file that cannot be written after a good carry undoes the
// carry (our copy leaves the volume) and restarts the old container.
func TestCarryDynamoDB_UndoOnLaterFailure(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	main, err := os.ReadFile("../bootstrap/testdata/compose-main-6b6855b.yml")
	if err != nil {
		t.Fatal(err)
	}
	dir := localInstall(t, string(main))
	cd := filepath.Join(dir, config.ComposeSubDir)
	orig := dockerRun
	t.Cleanup(func() { dockerRun = orig })
	oldJSON := flagJSON
	flagJSON = true
	t.Cleanup(func() { flagJSON = oldJSON })
	// The backup write fails: a directory sits where the backup would go
	// (any stamp), made after the carry ran.
	dockerRun = func(d string, args ...string) ([]byte, []byte, error) {
		o, e, err := f.run(d, args...)
		if args[0] == "run" && strings.HasSuffix(args[len(args)-1], "CARRIED") {
			_ = os.Chmod(cd, 0o500)
			t.Cleanup(func() { _ = os.Chmod(cd, 0o700) })
		}
		return o, e, err
	}
	err = secureCompose(&config.Config{MountAWSDir: "off"}, cd)
	_ = os.Chmod(cd, 0o700)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err == nil || !strings.Contains(err.Error(), "carry-over was undone") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := f.volume[volumePath]; ok {
		t.Error("copy left in the volume")
	}
	if last := f.calls[len(f.calls)-1]; last != "start "+ddbID {
		t.Errorf("old container not restarted: %q", f.calls)
	}
	if composeNow(t, dir) != string(main) {
		t.Error("compose changed")
	}
}

// --discard-local-db: no docker call, the file is updated; the next
// recreate drops the old tables, as the warning says.
func TestCarryDynamoDB_DiscardFlag(t *testing.T) {
	f := &fakeDocker{ids: "", volume: map[string][]byte{}}
	dir, compose, err := carryRun(t, f, true)
	if err != nil {
		t.Fatal(err)
	}
	checkCalls(t, f.calls)
	if composeNow(t, dir) == compose {
		t.Error("compose not updated")
	}
}

func TestUpgradeCmd_HasDiscardFlag(t *testing.T) {
	if newUpgradeCmd("1.0.0").Flags().Lookup("discard-local-db") == nil {
		t.Fatal("no --discard-local-db flag")
	}
}

// The helper scripts themselves, run by the host's /bin/sh against temp
// dirs standing in for the volume and the staged copy (no container).
func TestCarryScripts_RealShell(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	run := func(t *testing.T, script, vol, stage string) (string, int) {
		s := strings.ReplaceAll(script, bootstrap.DynamoDBDataDir, vol)
		s = strings.ReplaceAll(s, "/carry/", stage+"/")
		out, err := exec.Command("/bin/sh", "-c", s).Output()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return strings.TrimSpace(string(out)), code
	}
	setup := func(t *testing.T) (vol, stage string) {
		vol, stage = t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(stage, dynamoDBFile), sqliteDB, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Run("carry then same then undo", func(t *testing.T) {
		vol, stage := setup(t)
		if out, code := run(t, carryScript, vol, stage); out != "CARRIED" || code != 0 {
			t.Fatalf("%q %d", out, code)
		}
		if b, _ := os.ReadFile(filepath.Join(vol, dynamoDBFile)); string(b) != string(sqliteDB) {
			t.Error("not copied")
		}
		if _, err := os.Stat(filepath.Join(vol, dynamoDBFile+".part")); err == nil {
			t.Error(".part left")
		}
		if out, code := run(t, carryScript, vol, stage); out != "SAME" || code != 0 {
			t.Errorf("second: %q %d", out, code)
		}
		if out, _ := run(t, undoScript, vol, stage); out != "UNDONE" {
			t.Errorf("undo: %q", out)
		}
		if _, err := os.Stat(filepath.Join(vol, dynamoDBFile)); err == nil {
			t.Error("undo left the copy")
		}
	})
	t.Run("different is kept", func(t *testing.T) {
		vol, stage := setup(t)
		_ = os.WriteFile(filepath.Join(vol, dynamoDBFile), otherDB, 0o600)
		if out, code := run(t, carryScript, vol, stage); out != "DIFFERENT" || code != 3 {
			t.Errorf("%q %d", out, code)
		}
		if out, _ := run(t, undoScript, vol, stage); out != "UNDONE" {
			t.Errorf("undo: %q", out)
		}
		if b, _ := os.ReadFile(filepath.Join(vol, dynamoDBFile)); string(b) != string(otherDB) {
			t.Error("different database touched")
		}
	})
	t.Run("copy fails", func(t *testing.T) {
		vol, stage := setup(t)
		_ = os.Chmod(vol, 0o500)
		defer os.Chmod(vol, 0o700)
		if os.Geteuid() == 0 {
			t.Skip("root")
		}
		if _, code := run(t, carryScript, vol, stage); code == 0 {
			t.Error("succeeded on a read-only volume")
		}
		if _, err := os.Stat(filepath.Join(vol, dynamoDBFile)); err == nil {
			t.Error("file at the real name")
		}
	})
}
