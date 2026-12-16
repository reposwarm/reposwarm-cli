package commands

import (
	"encoding/json"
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
	ids        string            // compose ps -a -q stdout
	psStderr   string            // compose ps stderr (warnings)
	mounts     []string          // nil means the data volume
	layer      map[string][]byte // container layer path -> content
	volume     map[string][]byte // volume path -> content
	calls      []string
	failOn     string // a call prefix that fails
	failStderr string // its stderr ("" means a one-line daemon error)
	partial    bool   // the helper's copy is short (PARTIAL)
	stopped    bool   // the old container was not running
	status     string // .State.Status when not "" (paused, restarting); else running or exited
	workDir    string // "" means the image's /home/dynamodblocal
	cmd        string // "" means main's -sharedDb command (no -dbPath)
	started    int    // how often the container was started (StartedAt)
	removed    bool   // the old container was removed (docker rm)
	// before runs just before the first call with that prefix (once):
	// another command acting while the upgrade is paused there.
	before map[string]func(*fakeDocker)
}

func (f *fakeDocker) run(dir string, args ...string) ([]byte, []byte, error) {
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	for p, fn := range f.before {
		if strings.HasPrefix(call, p) {
			delete(f.before, p)
			fn(f)
		}
	}
	if f.failOn != "" && strings.HasPrefix(call, f.failOn) {
		e := f.failStderr
		if e == "" {
			e = "Error response from daemon: boom"
		}
		return nil, []byte(e), errors.New("exit 1")
	}
	switch args[0] {
	case "compose":
		if args[1] == "ps" {
			return []byte(f.ids), []byte(f.psStderr), nil
		}
		// compose up: dynamodb-local is now a new container on the volume.
		if args[len(args)-1] == "dynamodb-local" {
			f.ids = ddbID + "\n"
			f.cmd = `["-jar","DynamoDBLocal.jar","-sharedDb","-dbPath","/home/dynamodblocal/data"]`
			f.layer = map[string][]byte{}
			f.stopped, f.status = false, ""
		}
		return nil, nil, nil
	case "inspect":
		if args[2] == stateFormat {
			return []byte(fmt.Sprintf("%v|t%d\n", !f.stopped, f.started)), nil, nil
		}
		m := f.mounts
		if m == nil {
			m = []string{"/x", bootstrap.DynamoDBDataDir}
		}
		wd := f.workDir
		if wd == "" {
			wd = "/home/dynamodblocal"
		}
		cmd := f.cmd
		if cmd == "" {
			cmd = `["-jar","DynamoDBLocal.jar","-sharedDb"]`
		}
		status := f.status
		if status == "" {
			status = "running"
			if f.stopped {
				status = "exited"
			}
		}
		return []byte(fmt.Sprintf("sha256:img|%s|%s|%s |%s\n", status, wd, strings.Join(m, " "), cmd)), nil, nil
	case "stop":
		f.stopped = true
		return []byte(args[1]), nil, nil
	case "rm":
		force := false
		for _, a := range args[1:] {
			force = force || a == "-f" || a == "--force"
		}
		if !f.stopped && !force {
			return nil, []byte(`Error response from daemon: cannot remove container "/reposwarm-dynamodb": container is running: stop the container before removing or force remove`), errors.New("exit 1")
		}
		f.ids, f.removed = "", true
		return []byte(args[len(args)-1]), nil, nil
	case "start":
		if f.stopped {
			f.stopped, f.started = false, f.started+1
		}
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
	defer func() {
		if r := recover(); r != nil {
			if r != (killed{}) {
				panic(r)
			}
			err = errKilled
		}
	}()
	err = secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir))
	return dir, compose, err
}

// killed stands for a SIGKILL of the upgrade at one docker call (a before
// hook panics with it; carryRun turns it into errKilled).
type killed struct{}

var errKilled = errors.New("killed")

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
		"inspect -f "+stateFormat,
		"cp "+ddbID+":"+layerPath+"-journal",
		"cp "+ddbID+":"+layerPath+"-wal",
		"cp "+ddbID+":"+layerPath+" ",
		"inspect -f "+stateFormat,
		"run --rm --volumes-from "+ddbID+" -v ",
		"inspect -f "+stateFormat,
		"rm "+ddbID,
		recreate,
	)
	if !strings.Contains(f.calls[8], " --user root --entrypoint /bin/sh sha256:img -c ") {
		t.Errorf("helper = %q", f.calls[8])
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
	// Second upgrade: the file is secured and the container is on the
	// volume, so it only looks.
	checkCalls(t, f.calls, "compose ps -a -q dynamodb-local", "inspect -f")
	if composeNow(t, dir) != got {
		t.Error("second upgrade changed the file")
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
		{"was paused: started again", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: []byte("half")}, status: "paused"}, "not a complete database", true},
		{"was restarting: started again", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: []byte("half")}, status: "restarting"}, "not a complete database", true},
		{"was created: left stopped", &fakeDocker{ids: ddbID, layer: map[string][]byte{layerPath: []byte("half")}, status: "created"}, "not a complete database", false},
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
			if c.wantErr == "already holds a different database" {
				// Both ways out, as commands.
				for _, w := range []string{"docker run --rm --volumes-from " + ddbID + " -u root --entrypoint rm sha256:img -f " + volumePath + " && reposwarm upgrade all", "docker compose rm -sf dynamodb-local && reposwarm upgrade all --discard-local-db"} {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("no %q in: %v", w, err)
					}
				}
			} else if !strings.Contains(err.Error(), "--discard-local-db") {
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
	if err == nil || !strings.Contains(err.Error(), "could not be created") || !strings.Contains(err.Error(), "Run: "+recreateCmd+" (in") {
		t.Fatalf("err = %v", err)
	}
	if !f.removed {
		t.Error("the old container was not removed before the up")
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

// cutOff runs an upgrade that dies after the file is written but before
// the old DynamoDB Local container is removed and recreated (a SIGKILL at
// the docker rm): the file is secured, the old container is stopped with
// its tables still in its layer, and the volume holds the carried copy.
func cutOff(t *testing.T) (*fakeDocker, string) {
	t.Helper()
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	f.before = map[string]func(*fakeDocker){"rm ": func(*fakeDocker) { panic(killed{}) }}
	dir, compose, err := carryRun(t, f, false)
	if err != errKilled || composeNow(t, dir) == compose || f.removed {
		t.Fatal("cut-off fixture: file not written or container removed")
	}
	f.before, f.stopped, f.calls = nil, true, nil
	return f, dir
}

var carrySteps = []string{
	"compose ps -a -q dynamodb-local", "inspect -f", "stop " + ddbID, "inspect -f " + stateFormat,
	"cp " + ddbID + ":" + layerPath + "-journal", "cp " + ddbID + ":" + layerPath + "-wal",
	"cp " + ddbID + ":" + layerPath + " ", "inspect -f " + stateFormat, "run --rm --volumes-from " + ddbID,
}

// K4: a rerun looks at the container, not only the file: it carries
// (SAME) and recreates DynamoDB Local on the volume.
func TestCarryDynamoDB_CutOffThenRerun(t *testing.T) {
	f, dir := cutOff(t)
	if err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir)); err != nil {
		t.Fatal(err)
	}
	checkCalls(t, f.calls, append(carrySteps, "inspect -f "+stateFormat, "rm "+ddbID, recreate)...)
	if !strings.Contains(f.cmd, "-dbPath") || string(f.volume[volumePath]) != string(sqliteDB) {
		t.Errorf("not recreated on the volume: %s", f.cmd)
	}
}

// K4b: after the cut the old container was started and written to. The
// rerun finds its layer differs from the volume and refuses: it neither
// recreates (which would drop the new rows) nor overwrites the volume.
func TestCarryDynamoDB_CutOffThenWrittenThenUpgrade(t *testing.T) {
	f, dir := cutOff(t)
	newer := []byte("SQLite format 3\x00 tables: keepme + written-after-kill")
	f.layer[layerPath], f.stopped = newer, false
	err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir))
	if err == nil || !strings.Contains(err.Error(), "already holds a different database") {
		t.Fatalf("err = %v", err)
	}
	checkCalls(t, f.calls, append(carrySteps, "start "+ddbID)...)
	if string(f.layer[layerPath]) != string(newer) || string(f.volume[volumePath]) != string(sqliteDB) {
		t.Error("a copy was overwritten or dropped")
	}
	staged, _ := filepath.Glob(filepath.Join(dir, config.ComposeSubDir, ".dynamodb-carry-*", dynamoDBFile))
	kept := false
	for _, p := range staged {
		b, _ := os.ReadFile(p)
		kept = kept || string(b) == string(newer)
	}
	if !kept {
		t.Error("the newer rows have no staged copy")
	}
}

// `upgrade worker` after the cut: it brings DynamoDB Local onto its volume
// before anything else, and refuses (no pull, no up) when it cannot.
func TestUpgradeWorker_AfterCutOff(t *testing.T) {
	t.Run("same data: recreated", func(t *testing.T) {
		f, _ := cutOff(t)
		err := upgradeDockerService("worker", false)
		checkCalls(t, f.calls, append(carrySteps, "inspect -f "+stateFormat, "rm "+ddbID, recreate)...)
		// The pull then fails: there is no docker in the test PATH.
		if err == nil || !strings.Contains(err.Error(), "pull worker failed") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("newer rows: refuses", func(t *testing.T) {
		f, _ := cutOff(t)
		f.layer[layerPath] = []byte("SQLite format 3\x00 newer")
		err := upgradeDockerService("worker", false)
		if err == nil || !strings.Contains(err.Error(), "checking DynamoDB Local") {
			t.Fatalf("err = %v", err)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "compose up") {
				t.Errorf("recreated: %q", c)
			}
		}
	})
	t.Run("no container: creates it on the volume", func(t *testing.T) {
		f, _ := cutOff(t)
		f.ids = ""
		err := upgradeDockerService("worker", false)
		checkCalls(t, f.calls, "compose ps -a -q dynamodb-local", recreate)
		if err == nil || !strings.Contains(err.Error(), "pull worker failed") {
			t.Errorf("did not go on to the worker: %v", err)
		}
	})
}

// The check before a recreate does nothing for a file that still keeps
// the tables in the container (the up does not change that container).
func TestEnsureDynamoDB_OldFileUntouched(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	main, _ := os.ReadFile("../bootstrap/testdata/compose-main-6b6855b.yml")
	dir := localInstall(t, string(main))
	dockerRun = f.run
	if err := ensureDynamoDBOnVolume(filepath.Join(dir, config.ComposeSubDir)); err != nil || len(f.calls) != 0 {
		t.Errorf("err = %v, calls %q", err, f.calls)
	}
	if bootstrap.BeforeComposeUp == nil {
		t.Error("bootstrap's compose up paths are not guarded")
	}
}

// A second upgrade of the same install refuses at once and touches no
// container; the lock goes with the first.
func TestUpgrade_Lock(t *testing.T) {
	f, dir := cutOff(t)
	cd := filepath.Join(dir, config.ComposeSubDir)
	release, err := lockUpgrade(cd)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() error{
		func() error { return upgradeDockerServices(false) },
		func() error { return upgradeDockerService("worker", false) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "another reposwarm upgrade is running") {
			t.Errorf("err = %v", err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("docker called: %q", f.calls)
	}
	release()
	again, err := lockUpgrade(cd)
	if err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	again()
}

// A verified carry removes the staged copies of earlier attempts and
// keeps its own.
func TestCarryDynamoDB_PrunesOldStages(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	main, _ := os.ReadFile("../bootstrap/testdata/compose-main-6b6855b.yml")
	dir := localInstall(t, string(main))
	cd := filepath.Join(dir, config.ComposeSubDir)
	for _, d := range []string{".dynamodb-carry-1", ".dynamodb-carry-2"} {
		_ = os.MkdirAll(filepath.Join(cd, d), 0o700)
		_ = os.WriteFile(filepath.Join(cd, d, dynamoDBFile), otherDB, 0o600)
	}
	dockerRun = f.run
	oldJSON := flagJSON
	flagJSON = true
	t.Cleanup(func() { flagJSON = oldJSON })
	if err := secureCompose(&config.Config{MountAWSDir: "off"}, cd); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(cd, ".dynamodb-carry-*"))
	if len(left) != 1 || strings.HasSuffix(left[0], "-1") || strings.HasSuffix(left[0], "-2") {
		t.Errorf("stages left: %v", left)
	}
}

// Round 5 follow-up: restart and start never run while an upgrade holds
// the lock (paused in its carry); they fail, with the reason in --json too.
func TestRestartDuringPausedUpgrade(t *testing.T) {
	for _, args := range [][]string{{"restart", "api"}, {"restart", "api", "--json"}, {"restart", "worker"}, {"start", "temporal", "--local", "--json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			f, dir := cutOff(t)
			release, err := lockUpgrade(filepath.Join(dir, config.ComposeSubDir))
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			out, _, err := runCmdStderr(t, args...)
			if err == nil {
				t.Fatalf("exit 0 while an upgrade runs: out %q", out)
			}
			isJSON := args[len(args)-1] == "--json"
			if isJSON && (!strings.Contains(out, `"status": "error"`) || !strings.Contains(out, "another reposwarm upgrade is running")) {
				t.Errorf("json: %q", out)
			}
			if len(f.calls) != 0 {
				t.Errorf("docker called: %q", f.calls)
			}
		})
	}
}

// run-4d X4/X5: after a cut, the old container was started and written to;
// `restart` refuses (DIFFERENT) and now exits non-zero, also with --json.
func TestRestartRefusalExitsNonZero(t *testing.T) {
	for _, json := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", json), func(t *testing.T) {
			f, _ := cutOff(t)
			f.layer[layerPath], f.stopped = []byte("SQLite format 3\x00 newer"), false
			args := []string{"restart", "worker"}
			if json {
				args = append(args, "--json")
			}
			out, _, err := runCmdStderr(t, args...)
			if err == nil {
				t.Fatal("exit 0 on a refusal")
			}
			if json {
				// run-4e B2 was a report error: the one-service form already
				// carries the service, its status and the refusal. Keep it so.
				var got []map[string]any
				if err := jsonUnmarshal(out, &got); err != nil || len(got) != 1 {
					t.Fatalf("json: %v %q", err, out)
				}
				if got[0]["service"] != "worker" || got[0]["status"] != "error" || got[0]["mode"] != "local" ||
					!strings.Contains(fmt.Sprint(got[0]["error"]), "different database") {
					t.Errorf("json: %q", out)
				}
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, "compose up") {
					t.Errorf("recreated: %q", c)
				}
			}
		})
	}
}

// run-4d L2: the old container is started again (a restart of another
// service, a hand-run docker start) while the upgrade is paused in its
// carry. Before the helper: refuse, nothing changed. After the helper and
// before the recreate: put the files back, undo the copy, refuse.
func TestCarryDynamoDB_StartedDuringCarry(t *testing.T) {
	newer := []byte("SQLite format 3\x00 L2-during-pause")
	startIt := func(f *fakeDocker) { f.stopped, f.started, f.layer[layerPath] = false, f.started+1, newer }
	for _, at := range []string{"cp " + ddbID + ":" + layerPath + " ", "run --rm"} {
		t.Run(at, func(t *testing.T) {
			f := newFake(map[string][]byte{layerPath: sqliteDB})
			f.before = map[string]func(*fakeDocker){at: startIt}
			dir, compose, err := carryRun(t, f, false)
			if err == nil || !strings.Contains(err.Error(), "started again during the upgrade") || !strings.Contains(err.Error(), "Nothing was changed") {
				t.Fatalf("err = %v", err)
			}
			if composeNow(t, dir) != compose {
				t.Error("compose not put back")
			}
			if _, ok := f.volume[volumePath]; ok {
				t.Error("copy left in the volume")
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, "compose up") || (at != "run --rm" && strings.HasPrefix(c, "run --rm")) {
					t.Errorf("went on: %q", c)
				}
			}
			if string(f.layer[layerPath]) != string(newer) || f.stopped {
				t.Error("the old container's new rows or state were touched")
			}
		})
	}
	t.Run("after a cut, in the check before a recreate", func(t *testing.T) {
		f, dir := cutOff(t)
		f.before = map[string]func(*fakeDocker){"run --rm": startIt}
		err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir))
		if err == nil || !strings.Contains(err.Error(), "started again during the upgrade") {
			t.Fatalf("err = %v", err)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "compose up") {
				t.Errorf("recreated: %q", c)
			}
		}
	})
}

// The SAME path prunes older staged copies too.
func TestCarryDynamoDB_SamePrunes(t *testing.T) {
	f, dir := cutOff(t)
	cd := filepath.Join(dir, config.ComposeSubDir)
	_ = os.MkdirAll(filepath.Join(cd, ".dynamodb-carry-old"), 0o700)
	if err := secureCompose(&config.Config{MountAWSDir: "off"}, cd); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(cd, ".dynamodb-carry-*"))
	if len(left) != 1 || strings.HasSuffix(left[0], "-old") {
		t.Errorf("stages left: %v (calls %q)", left, f.calls)
	}
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// run-4e B1: the old container is started and written to right before the
// recreate (after the last StartedAt check). docker rm refuses a running
// container, so the upgrade stops there: nothing is recreated, the files
// and the carry are put back, and the new rows stay in the old container.
func TestCarryDynamoDB_StartedJustBeforeRecreate(t *testing.T) {
	newer := []byte("SQLite format 3\x00 B1-row-before-recreate")
	startIt := func(f *fakeDocker) { f.stopped, f.started, f.layer[layerPath] = false, f.started+1, newer }
	t.Run("upgrade", func(t *testing.T) {
		f := newFake(map[string][]byte{layerPath: sqliteDB})
		f.before = map[string]func(*fakeDocker){"rm ": startIt}
		dir, compose, err := carryRun(t, f, false)
		if err == nil || !strings.Contains(err.Error(), "started again during the upgrade") || !strings.Contains(err.Error(), "Nothing was changed") {
			t.Fatalf("err = %v", err)
		}
		if composeNow(t, dir) != compose {
			t.Error("compose not put back")
		}
		if _, ok := f.volume[volumePath]; ok {
			t.Error("copy left in the volume")
		}
		if f.removed || string(f.layer[layerPath]) != string(newer) {
			t.Error("the old container or its new row is gone")
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "compose up") {
				t.Errorf("recreated: %q", c)
			}
		}
	})
	t.Run("after a cut, the check before a recreate", func(t *testing.T) {
		f, dir := cutOff(t)
		f.before = map[string]func(*fakeDocker){"rm ": startIt}
		err := secureCompose(&config.Config{MountAWSDir: "off"}, filepath.Join(dir, config.ComposeSubDir))
		if err == nil || !strings.Contains(err.Error(), "started again during the upgrade") {
			t.Fatalf("err = %v", err)
		}
		if f.removed || string(f.layer[layerPath]) != string(newer) {
			t.Error("the old container or its new row is gone")
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "compose up") {
				t.Errorf("recreated: %q", c)
			}
		}
	})
	t.Run("rm fails for another reason: stop, undo", func(t *testing.T) {
		f := newFake(map[string][]byte{layerPath: sqliteDB})
		f.failOn = "rm "
		dir, compose, err := carryRun(t, f, false)
		if err == nil || !strings.Contains(err.Error(), "could not be removed") || composeNow(t, dir) != compose {
			t.Fatalf("err = %v", err)
		}
		if _, ok := f.volume[volumePath]; ok {
			t.Error("copy left in the volume")
		}
	})
}

// fakeBootstrapDocker stands in for bootstrap's own docker calls (status
// and compose up) and its port freeing; it records them. The compose
// project reports api as running and temporal as stopped, the state run 4e
// left: `start temporal` must not stop at "already running".
func fakeBootstrapDocker(t *testing.T) *[]string {
	t.Helper()
	var calls []string
	origD, origF := bootstrap.DockerCombined, bootstrap.FreePort
	bootstrap.DockerCombined = func(dir string, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		calls = append(calls, call)
		if strings.HasPrefix(call, "compose ps") {
			if args[len(args)-1] == "temporal" {
				return nil, nil // temporal is stopped
			}
			return []byte("running\nrunning\n"), nil // api, worker
		}
		return nil, nil
	}
	bootstrap.FreePort = func(port string) { calls = append(calls, "free "+port) }
	t.Cleanup(func() { bootstrap.DockerCombined, bootstrap.FreePort = origD, origF })
	return &calls
}

// Run 4e 1e: the upgrade check in `start temporal` was never reached,
// because the status check counted any running container of the project
// as temporal. Over a cut-off upgrade it now runs: same data goes on to
// the up after DynamoDB Local is recreated; newer rows refuse, with no up.
func TestStartTemporal_AfterCutOff(t *testing.T) {
	t.Run("same data: recreated, then up", func(t *testing.T) {
		f, _ := cutOff(t)
		bs := fakeBootstrapDocker(t)
		out, _, err := runCmdStderr(t, "start", "temporal", "--local", "--json")
		if err != nil {
			t.Fatalf("err = %v, out %q, calls %q", err, out, *bs)
		}
		checkCalls(t, f.calls, append(carrySteps, "inspect -f "+stateFormat, "rm "+ddbID, recreate)...)
		if got := strings.Join(*bs, "|"); !strings.HasSuffix(got, "compose up -d") || !strings.Contains(out, `"status": "started"`) {
			t.Errorf("bootstrap calls %q, out %q", *bs, out)
		}
	})
	t.Run("newer rows: refuses, no up", func(t *testing.T) {
		f, _ := cutOff(t)
		f.layer[layerPath], f.stopped = []byte("SQLite format 3\x00 newer"), false
		bs := fakeBootstrapDocker(t)
		out, _, err := runCmdStderr(t, "start", "temporal", "--local", "--json")
		if err == nil || !strings.Contains(out, "different database") || !strings.Contains(out, `"status": "error"`) {
			t.Fatalf("err = %v, out %q", err, out)
		}
		for _, c := range append(append([]string{}, f.calls...), *bs...) {
			if strings.HasPrefix(c, "compose up") || strings.HasPrefix(c, "free ") {
				t.Errorf("went on: %q", c)
			}
		}
	})
	t.Run("temporal itself running: says so without a PID 0", func(t *testing.T) {
		cutOff(t)
		fakeBootstrapDocker(t) // restores the real one at the end
		bootstrap.DockerCombined = func(dir string, args ...string) ([]byte, error) { return []byte("running\n"), nil }
		out, _, err := runCmdStderr(t, "start", "temporal", "--local", "--json")
		if err == nil || !strings.Contains(out, "temporal is already running") || strings.Contains(out, "PID 0") {
			t.Fatalf("err = %v, out %q", err, out)
		}
	})
}

// cutAfterRm is an upgrade killed (SIGKILL) after it removed the old
// DynamoDB Local container and before it recreated it: the file keeps the
// tables on the volume, the carry put them there, and no container exists.
func cutAfterRm(t *testing.T) (*fakeDocker, string) {
	t.Helper()
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	f.before = map[string]func(*fakeDocker){recreate: func(*fakeDocker) { panic(killed{}) }}
	dir, _, err := carryRun(t, f, false)
	if err != errKilled || !f.removed || f.ids != "" || string(f.volume[volumePath]) != string(sqliteDB) {
		t.Fatalf("cut-after-rm fixture: err %v removed %v ids %q", err, f.removed, f.ids)
	}
	f.before, f.calls = nil, nil
	return f, dir
}

// run-4f E2h: after a cut right after the docker rm, restart worker and
// upgrade worker said "updated"/"healthy" and exited 0 with DynamoDB Local
// down. Now the check before any compose up creates it on its volume, or
// stops with a way out; the tables stay on the volume either way.
func TestCarryDynamoDB_CutAfterRemove(t *testing.T) {
	create := recreate
	created := func(t *testing.T, f *fakeDocker) {
		t.Helper()
		if f.ids == "" || !strings.Contains(f.cmd, "-dbPath") {
			t.Errorf("DynamoDB Local not created on its volume (ids %q, cmd %s)", f.ids, f.cmd)
		}
		if string(f.volume[volumePath]) != string(sqliteDB) {
			t.Error("the tables on the volume changed")
		}
	}
	t.Run("restart: check before compose up creates it", func(t *testing.T) {
		f, dir := cutAfterRm(t)
		release, err := lockAndEnsure(filepath.Join(dir, config.ComposeSubDir))
		if err != nil {
			t.Fatal(err)
		}
		release()
		checkCalls(t, f.calls, "compose ps -a -q dynamodb-local", create)
		created(t, f)
	})
	t.Run("upgrade worker: creates it before the worker", func(t *testing.T) {
		f, _ := cutAfterRm(t)
		upgradeDockerService("worker", false) // stops at the fake's pull
		if len(f.calls) < 2 || f.calls[1] != create {
			t.Fatalf("calls %q, want %q second", f.calls, create)
		}
		created(t, f)
	})
	t.Run("create fails: non-zero with a way out, worker untouched", func(t *testing.T) {
		for _, run := range []struct {
			name string
			do   func(dir string) error
		}{
			{"upgrade worker", func(string) error { return upgradeDockerService("worker", false) }},
			{"restart worker", func(string) error { _, _, err := runCmdStderr(t, "restart", "worker"); return err }},
			{"restart worker --json", func(string) error { _, _, err := runCmdStderr(t, "restart", "worker", "--json"); return err }},
		} {
			t.Run(run.name, func(t *testing.T) {
				f, dir := cutAfterRm(t)
				f.failOn = create
				err := run.do(dir)
				if run.name == "upgrade worker" && (err == nil || !strings.Contains(err.Error(), "could not be created on it (") ||
					!strings.Contains(err.Error(), "Run: docker compose up -d --no-deps --force-recreate dynamodb-local (in")) {
					t.Errorf("err = %v", err)
				}
				if err == nil {
					t.Error("exit 0 with DynamoDB Local down")
				}
				for _, c := range f.calls {
					if c != "compose ps -a -q dynamodb-local" && c != create {
						t.Errorf("went on after the failed create: %q", c)
					}
				}
				if string(f.volume[volumePath]) != string(sqliteDB) {
					t.Error("the tables on the volume changed")
				}
			})
		}
	})
}

// Round 2: the remove before a recreate is not forced, so docker refuses
// it while the old container runs. The fake honours -f, so a forced remove
// would take the running container and its newer row.
func TestCarryDynamoDB_RemoveIsNotForced(t *testing.T) {
	f := newFake(map[string][]byte{layerPath: sqliteDB})
	f.before = map[string]func(*fakeDocker){"rm ": func(f *fakeDocker) { f.stopped = false }}
	_, _, err := carryRun(t, f, false)
	if err == nil || !strings.Contains(err.Error(), "started again during the upgrade") {
		t.Fatalf("err = %v", err)
	}
	if f.removed {
		t.Error("a running container was removed")
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "rm ") && (strings.Contains(c, " -f") || strings.Contains(c, "--force")) {
			t.Errorf("forced remove: %q", c)
		}
	}
}

// run-4g E2i/E2j: after the cut, the create failed (port held) and left a
// DynamoDB Local container in Created state with no network. The next
// restart, upgrade and start saw "a container" and went on, exit 0, with
// DynamoDB Local down; the printed way out (a plain up) started that
// container still unreachable. A container on the volume that is not
// running now counts as no database: it is recreated, or the command
// fails with the real compose error and the --force-recreate way out.
func TestCarryDynamoDB_DownContainerAfterFailedCreate(t *testing.T) {
	// leftCreated is a failed create that leaves the new container Created.
	leftCreated := func(f *fakeDocker) {
		f.ids, f.stopped, f.layer = ddbID+"\n", true, map[string][]byte{}
		f.cmd = `["-jar","DynamoDBLocal.jar","-sharedDb","-dbPath","/home/dynamodblocal/data"]`
	}
	progress := " Container reposwarm-dynamodb  Creating\n Container reposwarm-dynamodb  Created\n" +
		"Error response from daemon: failed to set up container networking: Bind for 127.0.0.1:8000 failed: port is already allocated\n"
	failing := func(t *testing.T) (*fakeDocker, string) {
		f, dir := cutAfterRm(t)
		f.failStderr = progress
		f.failOn = recreate
		f.before = map[string]func(*fakeDocker){recreate: leftCreated}
		if err := upgradeDockerService("worker", false); err == nil {
			t.Fatal("the first failed create exited 0")
		}
		if f.ids == "" || !f.stopped {
			t.Fatal("fixture: no Created container left")
		}
		f.calls = nil
		return f, dir
	}
	wayOut := func(t *testing.T, msg string) {
		t.Helper()
		if !strings.Contains(msg, "Run: "+recreateCmd+" (in") {
			t.Errorf("way out is not the --force-recreate command: %s", msg)
		}
		if strings.Contains(msg, "Run: docker compose up -d dynamodb-local") {
			t.Errorf("prints the plain up that leaves it with no network: %s", msg)
		}
		if !strings.Contains(msg, "port is already allocated") || strings.Contains(msg, "(Container reposwarm-dynamodb  Creating)") {
			t.Errorf("not the real compose error: %s", msg)
		}
	}
	t.Run("still failing: every command exits non-zero", func(t *testing.T) {
		for _, run := range []struct {
			name string
			do   func() (string, error)
		}{
			{"upgrade worker", func() (string, error) { err := upgradeDockerService("worker", false); return fmt.Sprint(err), err }},
			{"upgrade all", func() (string, error) { err := upgradeDockerServices(false); return fmt.Sprint(err), err }},
			{"restart worker", func() (string, error) { o, e, err := runCmdStderr(t, "restart", "worker"); return o + e, err }},
			{"restart worker --json", func() (string, error) { o, _, err := runCmdStderr(t, "restart", "worker", "--json"); return o, err }},
			{"restart (all) --json", func() (string, error) { o, _, err := runCmdStderr(t, "restart", "--json"); return o, err }},
			{"start temporal", func() (string, error) {
				fakeBootstrapDocker(t)
				o, e, err := runCmdStderr(t, "start", "temporal")
				return o + e + fmt.Sprint(err), err
			}},
		} {
			t.Run(run.name, func(t *testing.T) {
				f, _ := failing(t)
				f.before = nil // still fails, the Created container stays
				msg, err := run.do()
				if err == nil {
					t.Fatalf("exit 0 with DynamoDB Local down:\n%s", msg)
				}
				if strings.Contains(msg, "restarted") || strings.Contains(msg, "healthy") || strings.Contains(msg, "updated") {
					t.Errorf("prints success:\n%s", msg)
				}
				if strings.HasSuffix(run.name, "--json") {
					var got []map[string]any
					if err := jsonUnmarshal(msg, &got); err != nil || len(got) == 0 {
						t.Fatalf("json: %v %q", err, msg)
					}
					for _, g := range got {
						if g["status"] != "error" {
							t.Errorf("json status %v: %q", g["status"], msg)
						}
					}
					msg = fmt.Sprint(got[0]["error"])
				}
				wayOut(t, msg)
				if len(f.calls) == 0 || f.calls[len(f.calls)-1] != recreate {
					t.Errorf("did not try to recreate it, or went on after: %q", f.calls)
				}
			})
		}
	})
	t.Run("port free again: recreated, not started as it is", func(t *testing.T) {
		f, dir := failing(t)
		f.failOn, f.before = "", nil
		release, err := lockAndEnsure(filepath.Join(dir, config.ComposeSubDir))
		if err != nil {
			t.Fatal(err)
		}
		release()
		for _, c := range f.calls {
			if strings.HasPrefix(c, "start ") {
				t.Errorf("started the Created container as it is: %q", c)
			}
		}
		if f.calls[len(f.calls)-1] != recreate || f.stopped {
			t.Errorf("not recreated: %q", f.calls)
		}
		if string(f.volume[volumePath]) != string(sqliteDB) {
			t.Error("the tables on the volume changed")
		}
	})
	t.Run("running on the volume: nothing to do", func(t *testing.T) {
		f, dir := cutAfterRm(t)
		leftCreated(f)
		f.stopped = false
		release, err := lockAndEnsure(filepath.Join(dir, config.ComposeSubDir))
		if err != nil {
			t.Fatal(err)
		}
		release()
		checkCalls(t, f.calls, "compose ps -a -q dynamodb-local", "inspect -f")
		if len(f.calls) != 2 {
			t.Errorf("calls %q", f.calls)
		}
	})
}

func TestComposeError(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{" Container x  Creating\nError response from daemon: port is already allocated\n", "Error response from daemon: port is already allocated"},
		{" Container x  Creating\n Container x  Created\nsomething broke\n", "something broke"},
		{"Error response from daemon: port is already allocated\n Container x  Stopped\n", "Error response from daemon: port is already allocated"},
		{"", "exit status 1"},
		{"Error response from daemon: first\n Container x  Created\nError: second\n", "Error response from daemon: first; Error: second"},
	} {
		if got := composeError([]byte(c.in), errors.New("exit status 1")); got != c.want {
			t.Errorf("composeError(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// onVolumeAs is a DynamoDB Local container already on the volume (-dbPath)
// in the given docker state.
func onVolumeAs(f *fakeDocker, status string) {
	f.ids, f.layer, f.status = ddbID+"\n", map[string][]byte{}, status
	f.cmd = `["-jar","DynamoDBLocal.jar","-sharedDb","-dbPath","/home/dynamodblocal/data"]`
	// .State.Running is true for paused and restarting.
	f.stopped = status != "running" && status != "paused" && status != "restarting"
}

// A paused or restarting DynamoDB Local reports .State.Running true but
// serves nothing: it is down, the same as Exited. It is recreated on its
// volume, never started as it is, and a failed recreate exits non-zero.
func TestCarryDynamoDB_PausedOrRestartingIsDown(t *testing.T) {
	for _, status := range []string{"paused", "restarting", "exited", "created", "dead"} {
		t.Run(status+" is recreated", func(t *testing.T) {
			f, dir := cutAfterRm(t)
			onVolumeAs(f, status)
			release, err := lockAndEnsure(filepath.Join(dir, config.ComposeSubDir))
			if err != nil {
				t.Fatal(err)
			}
			release()
			for _, c := range f.calls {
				if strings.HasPrefix(c, "start ") {
					t.Errorf("started it as it is: %q", c)
				}
			}
			if f.calls[len(f.calls)-1] != recreate {
				t.Errorf("not recreated: %q", f.calls)
			}
			if string(f.volume[volumePath]) != string(sqliteDB) {
				t.Error("the tables on the volume changed")
			}
		})
		t.Run(status+", recreate fails: restart worker --json exits non-zero", func(t *testing.T) {
			f, _ := cutAfterRm(t)
			onVolumeAs(f, status)
			f.failOn = recreate
			o, _, err := runCmdStderr(t, "restart", "worker", "--json")
			if err == nil {
				t.Fatalf("exit 0 with DynamoDB Local %s:\n%s", status, o)
			}
			var got []map[string]any
			if err := jsonUnmarshal(o, &got); err != nil || len(got) == 0 {
				t.Fatalf("json: %v %q", err, o)
			}
			if got[0]["status"] != "error" || !strings.Contains(fmt.Sprint(got[0]["error"]), "was not running") {
				t.Errorf("json %q", o)
			}
		})
	}
	t.Run("running: nothing to do", func(t *testing.T) {
		f, dir := cutAfterRm(t)
		onVolumeAs(f, "running")
		release, err := lockAndEnsure(filepath.Join(dir, config.ComposeSubDir))
		if err != nil {
			t.Fatal(err)
		}
		release()
		checkCalls(t, f.calls, "compose ps -a -q dynamodb-local", "inspect -f")
	})
}

// An old (unsecured) file with a stopped container already on -dbPath:
// its tables are on the volume, so there is nothing to carry, and the
// check does not recreate it from the old file (that would drop -dbPath).
func TestCarryDynamoDB_UnsecuredFileStoppedDbPathContainer(t *testing.T) {
	f := newFake(map[string][]byte{})
	onVolumeAs(f, "exited")
	orig := dockerRun
	dockerRun = f.run
	t.Cleanup(func() { dockerRun = orig })
	undo, err := carryDynamoDBData(t.TempDir(), false, false)
	if err != nil || undo == nil {
		t.Fatalf("undo %v err %v", undo != nil, err)
	}
	checkCalls(t, f.calls, "compose ps -a -q dynamodb-local", "inspect -f")
}

func TestInParens(t *testing.T) {
	if got := "could not be inspected" + inParens(firstLine(nil)); got != "could not be inspected" {
		t.Errorf("%q", got)
	}
	if got := inParens(firstLine([]byte("boom\nmore"))); got != " (boom)" {
		t.Errorf("%q", got)
	}
}
