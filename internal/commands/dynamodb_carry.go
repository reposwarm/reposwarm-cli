package commands

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// dockerRun runs one docker command in dir and returns stdout, and stderr
// separately (warnings there must not be read as output). Tests replace it;
// nothing else here starts a process.
var dockerRun = func(dir string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.Command("docker", args...)
	cmd.Dir = dir
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}

// discardLocalDB is --discard-local-db: go on with an upgrade even when
// DynamoDB Local's tables cannot be carried over.
var discardLocalDB bool

const dynamoDBFile = "shared-local-instance.db"

// inspectFormat gives image|status|working dir|mount destinations|command.
// Status, not .State.Running: Running is also true for a paused or
// restarting container, which serves nothing.
const inspectFormat = `{{.Image}}|{{.State.Status}}|{{.Config.WorkingDir}}|{{range .Mounts}}{{.Destination}} {{end}}|{{json .Config.Cmd}}`

var containerIDRE = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

// carryScript runs in a one-off container that shares the old container's
// volumes (--volumes-from) and sees the staged copy at /carry. The tables
// reach their final name only through a rename after a full, checked copy,
// so DynamoDB Local can never open a partial file. A database already in
// the volume is never overwritten. Its last line is the outcome.
const carryScript = `set -e
f=` + bootstrap.DynamoDBDataDir + `/` + dynamoDBFile + `
src=/carry/` + dynamoDBFile + `
want=$(sha256sum < "$src")
if [ -e "$f" ]; then
  if [ "$(sha256sum < "$f")" = "$want" ]; then echo SAME; exit 0; fi
  echo DIFFERENT; exit 3
fi
rm -f "$f.part"
cp "$src" "$f.part"
sync
[ "$(sha256sum < "$f.part")" = "$want" ] || { rm -f "$f.part"; echo PARTIAL; exit 4; }
mv "$f.part" "$f"
[ "$(sha256sum < "$f")" = "$want" ] || { echo BADMOVE; exit 5; }
echo CARRIED`

// undoScript removes the copy carryScript made, only if it is still the
// staged file (nothing has written to it since).
const undoScript = `f=` + bootstrap.DynamoDBDataDir + `/` + dynamoDBFile + `
[ -e "$f" ] && [ "$(sha256sum < "$f")" = "$(sha256sum < /carry/` + dynamoDBFile + `)" ] && rm -f "$f"
echo UNDONE`

// carryDynamoDBData copies DynamoDB Local's tables out of the old
// container's own layer (where the old -sharedDb command kept them) into
// its volume, before the compose file is changed. Order: find the one old
// container by its id; check it mounts a volume at the data path; stop it
// (so the file is complete); refuse if SQLite left a journal (not closed
// cleanly); copy the file out to a staging dir; check its SQLite header;
// then carryScript puts it in the volume. Any failure restarts the old
// container (if it was running), changes nothing and says how to go on. On success the
// container stays stopped and undo puts everything back (remove our copy,
// restart) for a later failure. The staged copy is kept as a backup.
//
// With secured (the file already keeps the tables on the volume), it is the
// check before any recreate: no container, or one already started with
// -dbPath, means nothing to do and undo is nil. A container without -dbPath
// (an earlier upgrade was cut off before its recreate, and it may have been
// started and written to since) is carried like an old one: SAME goes on,
// DIFFERENT refuses, never overwriting either copy.
func carryDynamoDBData(composeDir string, discard, secured bool) (undo func(), err error) {
	nothing := func() {}
	if discard && !secured {
		say("warning", "--discard-local-db: the tables in the old DynamoDB Local container are not carried over and are lost when it is recreated")
		return nothing, nil
	}
	lost := func(why string) error {
		return fmt.Errorf("upgrading would lose the tables in DynamoDB Local (your local results): %s. Nothing was changed. To go on and lose them: reposwarm upgrade --discard-local-db", why)
	}
	out, errOut, err := dockerRun(composeDir, "compose", "ps", "-a", "-q", "dynamodb-local")
	if err != nil {
		return nil, lost("docker could not list the DynamoDB Local container" + inParens(firstLine(errOut)))
	}
	ids := strings.Fields(string(out))
	switch {
	case len(ids) == 0 && secured:
		// An upgrade cut off after it removed the old container and before
		// it recreated it. The file keeps the tables on the volume, where
		// the carry put them, so create the container there now rather
		// than go on with DynamoDB Local down.
		return nil, recreateDownDynamoDB(composeDir, "had no container")
	case len(ids) == 0:
		return nil, lost("its container is not there, so they cannot be copied")
	case len(ids) > 1:
		return nil, lost("there is more than one DynamoDB Local container, so it is not clear which holds them")
	case !containerIDRE.MatchString(ids[0]):
		return nil, lost("docker gave an unexpected container id")
	}
	id := ids[0]
	out, errOut, err = dockerRun(composeDir, "inspect", "-f", inspectFormat, id)
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 5)
	if err != nil || len(parts) != 5 || parts[0] == "" {
		return nil, lost("its container could not be inspected" + inParens(firstLine(errOut)))
	}
	image, running, workDir := parts[0], parts[1] == "running", parts[2]
	if strings.Contains(parts[4], `"-dbPath"`) {
		// Already started on the volume: its tables are there.
		if secured && !running {
			// Created, exited, paused or restarting (e.g. a create that
			// failed after the cut left it Created, with no network): not
			// a database. Starting
			// it as it is may leave it unreachable, so recreate it.
			return nil, recreateDownDynamoDB(composeDir, "was not running")
		}
		if secured {
			return nil, nil
		}
		return nothing, nil
	}
	if discard {
		say("warning", "--discard-local-db: the tables in the old DynamoDB Local container are not carried over and are lost when it is recreated")
		return nothing, nil
	}
	mounted := false
	for _, d := range strings.Fields(parts[3]) {
		mounted = mounted || d == bootstrap.DynamoDBDataDir
	}
	if !mounted {
		return nil, lost("its container has no volume at " + bootstrap.DynamoDBDataDir + ", so a copy there would not survive the recreate")
	}
	if workDir != path.Dir(bootstrap.DynamoDBOldDBPath) {
		return nil, lost("its container runs in " + workDir + ", not " + path.Dir(bootstrap.DynamoDBOldDBPath) + ", so it is not clear where its tables are")
	}
	if _, errOut, err := dockerRun(composeDir, "stop", id); err != nil {
		return nil, lost("its container could not be stopped" + inParens(firstLine(errOut)))
	}
	// Put the old container back as it was: start it only if it was up
	// (running, paused or restarting; the stop above ended all three).
	wasUp := running || parts[1] == "paused" || parts[1] == "restarting"
	restart := func() {
		if wasUp {
			_, _, _ = dockerRun(composeDir, "start", id)
		}
	}
	w := &carryWatch{dir: composeDir, id: id}
	if w.startedAt, err = w.state(); err != nil {
		restart()
		return nil, lost("its container could not be inspected after it was stopped (" + err.Error() + ")")
	}
	watch = w
	stage, err := os.MkdirTemp(composeDir, ".dynamodb-carry-")
	if err != nil {
		restart()
		return nil, lost("no staging directory (" + err.Error() + ")")
	}
	for _, j := range []string{"-journal", "-wal"} {
		if _, _, err := dockerRun(composeDir, "cp", id+":"+bootstrap.DynamoDBOldDBPath+j, stage+"/"+dynamoDBFile+j); err == nil {
			_ = os.RemoveAll(stage)
			restart()
			return nil, lost("the database was not closed cleanly (a " + dynamoDBFile + j + " file is there); start and stop DynamoDB Local once (docker compose restart dynamodb-local), then run the upgrade again")
		}
	}
	src := stage + "/" + dynamoDBFile
	if _, errOut, err := dockerRun(composeDir, "cp", id+":"+bootstrap.DynamoDBOldDBPath, src); err != nil {
		if cpNotFound(errOut) {
			_ = os.RemoveAll(stage)
			say("note", "DynamoDB Local had no tables yet; nothing to carry over")
			return restart, nil
		}
		restart()
		return nil, lost("they could not be copied out of the container" + inParens(firstLine(errOut)))
	}
	if err := checkSQLite(src); err != nil {
		restart()
		return nil, lost("the copied file is not a complete database (" + err.Error() + "); it is kept in " + stage)
	}
	helper := func(script string) (string, error) {
		out, errOut, err := dockerRun(composeDir, "run", "--rm", "--volumes-from", id, "-v", stage+":/carry:ro", "--user", "root", "--entrypoint", "/bin/sh", image, "-c", script)
		last := ""
		if l := strings.Fields(string(out)); len(l) > 0 {
			last = l[len(l)-1]
		}
		if err != nil && last == "" {
			last = "ERROR " + firstLine(errOut)
		}
		return last, err
	}
	if err := watch.check(); err != nil {
		return nil, lost(err.Error())
	}
	switch res, _ := helper(carryScript); res {
	case "CARRIED":
		pruneStages(composeDir, stage)
		say("note", "Carried DynamoDB Local's tables onto its volume; a copy stays in "+src+" (it can be deleted once DynamoDB Local works)")
		return func() {
			_, _ = helper(undoScript)
			restart()
		}, nil
	case "SAME":
		pruneStages(composeDir, stage)
		say("note", "DynamoDB Local's tables are already on its volume; a copy stays in "+src+" (it can be deleted once DynamoDB Local works)")
		return restart, nil
	case "DIFFERENT":
		restart()
		return nil, fmt.Errorf("the DynamoDB Local volume already holds a different database (%s), and the old container has its own (copied to %s); not overwriting either. Nothing was changed. Choose one, in %s:\n"+
			"  keep the old container's tables: docker run --rm --volumes-from %s -u root --entrypoint rm %s -f %s && reposwarm upgrade all\n"+
			"  keep the volume's tables:        docker compose rm -sf dynamodb-local && reposwarm upgrade all --discard-local-db",
			bootstrap.DynamoDBDataDir+"/"+dynamoDBFile, src, composeDir, id, image, bootstrap.DynamoDBDataDir+"/"+dynamoDBFile)
	default:
		restart()
		return nil, lost("they could not be copied into the volume and checked (" + res + "); a good copy is in " + src)
	}
}

// cpNotFound reports docker cp's "no such file" answer (not "No such
// container: <id>", which has a space after the colon).
func cpNotFound(errOut []byte) bool {
	s := string(errOut)
	return strings.Contains(s, "Could not find the file") || strings.Contains(s, "No such container:path")
}

// checkSQLite checks a SQLite header.
func checkSQLite(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 16)
	if _, err := io.ReadFull(f, head); err != nil || !bytes.Equal(head, []byte("SQLite format 3\x00")) {
		return errors.New("no SQLite header")
	}
	return nil
}

// inParens is " (s)", or "" when s is empty.
func inParens(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// say prints a note or warning; with --json it goes to stderr.
func say(kind, msg string) {
	if flagJSON {
		fmt.Fprintln(os.Stderr, kind+": "+msg)
		return
	}
	if kind == "warning" {
		output.F.Warning(msg)
		return
	}
	output.Infof("%s", msg)
}

// pruneStages removes the staged copies of earlier attempts after a verified
// carry, keeping keep (the newest).
func pruneStages(composeDir, keep string) {
	old, _ := filepath.Glob(filepath.Join(composeDir, ".dynamodb-carry-*"))
	for _, d := range old {
		if d != keep {
			_ = os.RemoveAll(d)
		}
	}
}

// ensureDynamoDBOnVolume runs before every docker compose up that may
// recreate DynamoDB Local. When the file keeps its tables on the volume but
// the container that exists does not (an upgrade cut off before its
// recreate), it carries them and recreates DynamoDB Local, or refuses.
func ensureDynamoDBOnVolume(composeDir string) error {
	if !bootstrap.ComposeKeepsDynamoDBOnVolume(composeDir) {
		return nil
	}
	watch = nil
	undo, err := carryDynamoDBData(composeDir, discardLocalDB, true)
	if err != nil || undo == nil {
		return err
	}
	if err := watch.removeOld(); err != nil {
		undo()
		return fmt.Errorf("%s; DynamoDB Local was not recreated and its carry-over was undone. Run the upgrade again when nothing else starts it", err)
	}
	return recreateDynamoDB(composeDir)
}

// carryWatch remembers the old container the carry stopped, so the upgrade
// can tell, before the helper and before the recreate, that nothing (a
// restart of another service, a hand-run docker start) started it again
// and wrote rows the copy lacks.
type carryWatch struct{ dir, id, startedAt string }

// watch is the container the last carry stopped (nil: none).
var watch *carryWatch

const stateFormat = `{{.State.Running}}|{{.State.StartedAt}}`

func (w *carryWatch) state() (string, error) {
	out, errOut, err := dockerRun(w.dir, "inspect", "-f", stateFormat, w.id)
	if err != nil {
		return "", errors.New(firstLine(errOut))
	}
	return strings.TrimSpace(string(out)), nil
}

func (w *carryWatch) check() error {
	if w == nil {
		return nil
	}
	now, err := w.state()
	if err != nil {
		return fmt.Errorf("the old DynamoDB Local container could not be checked (%s)", err)
	}
	if now != w.startedAt || strings.HasPrefix(now, "true|") {
		return errors.New("the old DynamoDB Local container was started again during the upgrade (by another command?), so it may hold rows the copy lacks")
	}
	return nil
}

// removeOld is the last step before DynamoDB Local is recreated: it checks
// again that the old container was not started since the carry, then
// removes it with a plain docker rm, which docker refuses while the
// container runs. So a container started after the check (and still
// running) is never removed, and its rows are never lost. The window left:
// a start, a write and a stop that all happen between the check and the rm
// (two back-to-back docker calls). Docker has no "remove only if not
// started since" call, so that window cannot be closed from here.
func (w *carryWatch) removeOld() error {
	if w == nil {
		return nil
	}
	if err := w.check(); err != nil {
		return err
	}
	if _, errOut, err := dockerRun(w.dir, "rm", w.id); err != nil {
		if e := strings.ToLower(string(errOut)); strings.Contains(e, "running container") || strings.Contains(e, "container is running") || strings.Contains(e, "stop the container") {
			return errors.New("the old DynamoDB Local container was started again during the upgrade (by another command?), so it may hold rows the copy lacks")
		}
		return fmt.Errorf("the old DynamoDB Local container could not be removed (%s)", firstLine(errOut))
	}
	return nil
}

// lockAndEnsure is bootstrap.BeforeComposeUp for restart and start: it
// takes the upgrade lock for the whole up, so it never starts the old
// DynamoDB Local container in the middle of an upgrade's carry.
func lockAndEnsure(composeDir string) (func(), error) {
	release, err := lockUpgrade(composeDir)
	if err != nil {
		return nil, err
	}
	if err := ensureDynamoDBOnVolume(composeDir); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// recreateCmd recreates DynamoDB Local from the file, on its volume. It is
// also the way out printed when that fails: a plain "up" of a container a
// failed create left behind can start it with no network.
const recreateCmd = "docker compose up -d --no-deps --force-recreate dynamodb-local"

// recreateDynamoDB recreates DynamoDB Local from the file, on its volume
// (after removeOld has removed the old container, or when it is down).
func recreateDynamoDB(composeDir string) error {
	if _, errOut, err := dockerRun(composeDir, strings.Fields(recreateCmd)[1:]...); err != nil {
		return fmt.Errorf("docker-compose.yml keeps DynamoDB Local's tables on its volume and they are there (a copy is in temporal/.dynamodb-carry-* when an upgrade carried them), but DynamoDB Local could not be created on it (%s). It is down; nothing else was changed. Run: %s (in %s), then this command again", composeError(errOut, err), recreateCmd, composeDir)
	}
	return nil
}

// recreateDownDynamoDB is the one answer when the file keeps the tables on
// the volume but DynamoDB Local is not up (no container, or one that is
// not running): recreate it there, or fail so the command exits non-zero.
func recreateDownDynamoDB(composeDir, state string) error {
	if err := recreateDynamoDB(composeDir); err != nil {
		return fmt.Errorf("DynamoDB Local %s: %w", state, err)
	}
	say("info", "DynamoDB Local "+state+"; it was recreated on its volume")
	return nil
}

// composeError picks the error out of docker compose's stderr, which
// starts with progress lines ("Container x  Creating"): the lines that
// name an error, else the last line, else err itself.
func composeError(errOut []byte, err error) string {
	var hits []string
	last := ""
	for _, l := range strings.Split(string(errOut), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		last = l
		if strings.Contains(strings.ToLower(l), "error") {
			hits = append(hits, l)
		}
	}
	switch {
	case len(hits) > 0:
		return strings.Join(hits, "; ")
	case last != "":
		return last
	}
	return err.Error()
}

func init() { bootstrap.BeforeComposeUp = lockAndEnsure }

// lockUpgrade takes temporal/.upgrade.lock so two upgrades of one install
// cannot run at once. It is an flock: the kernel drops it when the process
// ends, even on SIGKILL, so a killed run never leaves a stale lock.
func lockUpgrade(composeDir string) (release func(), err error) {
	p := filepath.Join(composeDir, ".upgrade.lock")
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the upgrade lock %s: %w", p, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another reposwarm upgrade is running for this install (or a restart or start of it; lock %s); nothing was changed. Wait for it to finish, then run this again", p)
	}
	return func() { f.Close() }, nil
}
