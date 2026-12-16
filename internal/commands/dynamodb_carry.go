package commands

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// dockerRun runs one docker command in dir and returns its combined
// output. Tests replace it; nothing else here starts a process.
var dockerRun = func(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("docker", args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

// discardLocalDB is --discard-local-db: go on with an upgrade even when
// DynamoDB Local's tables cannot be carried over.
var discardLocalDB bool

const dynamoDBFile = "shared-local-instance.db"

// carryDynamoDBData copies DynamoDB Local's tables out of the old
// container's own layer (where the old -sharedDb command kept them) into
// its volume, before the container is recreated with -dbPath on that
// volume. Order: find the one old container, stop it (so the file is
// complete), copy the file out to a staging dir next to the compose file,
// check it is a SQLite file, make sure the volume holds no other database,
// copy it in, copy it back and compare SHA-256. The container stays stopped
// for the recreate that follows. Any failure restarts it, changes nothing
// else and says how to go on with --discard-local-db. The staged copy is
// kept as a backup.
func carryDynamoDBData(composeDir string, discard bool) error {
	if discard {
		say("warning", "--discard-local-db: the tables in the old DynamoDB Local container are not carried over and are lost when it is recreated")
		return nil
	}
	lost := func(why string) error {
		return fmt.Errorf("upgrading would lose the tables in DynamoDB Local (your local results): %s. Nothing was changed. To go on and lose them: reposwarm upgrade --discard-local-db", why)
	}
	out, err := dockerRun(composeDir, "compose", "ps", "-a", "-q", "dynamodb-local")
	if err != nil {
		return lost("docker could not list the DynamoDB Local container (" + firstLine(out) + ")")
	}
	ids := strings.Fields(string(out))
	switch {
	case len(ids) == 0:
		return lost("its container is not there, so they cannot be copied")
	case len(ids) > 1:
		return lost("there is more than one DynamoDB Local container, so it is not clear which holds them")
	}
	id := ids[0]
	if out, err := dockerRun(composeDir, "stop", id); err != nil {
		return lost("its container could not be stopped (" + firstLine(out) + ")")
	}
	restart := func() { _, _ = dockerRun(composeDir, "start", id) }
	stage := filepath.Join(composeDir, ".dynamodb-carry-"+time.Now().UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(stage, 0o700); err != nil {
		restart()
		return lost("no staging directory (" + err.Error() + ")")
	}
	src := filepath.Join(stage, dynamoDBFile)
	out, err = dockerRun(composeDir, "cp", id+":"+bootstrap.DynamoDBOldDBPath, src)
	if err != nil {
		if cpNotFound(out) {
			_ = os.RemoveAll(stage)
			say("note", "DynamoDB Local had no tables yet; nothing to carry over")
			return nil
		}
		restart()
		return lost("they could not be copied out of the container (" + firstLine(out) + ")")
	}
	sum, err := sqliteSum(src)
	if err != nil {
		restart()
		return lost("the copied file is not a complete database (" + err.Error() + "); it is kept in " + stage)
	}
	inVolume := bootstrap.DynamoDBDataDir + "/" + dynamoDBFile
	before := filepath.Join(stage, "volume-before.db")
	out, err = dockerRun(composeDir, "cp", id+":"+inVolume, before)
	switch {
	case err == nil:
		if got, _ := fileSum(before); got == sum {
			_ = os.Remove(before)
			say("note", "DynamoDB Local's tables are already on its volume (a copy is in "+src+")")
			return nil
		}
		restart()
		return fmt.Errorf("the DynamoDB Local volume already holds a different database, and the container has its own; not overwriting either. Nothing was changed. Both are copied to %s (%s from the container, volume-before.db from the volume): put the one to keep in the volume as %s, or run reposwarm upgrade --discard-local-db to keep the volume's", stage, dynamoDBFile, dynamoDBFile)
	case !cpNotFound(out):
		restart()
		return lost("the volume could not be read (" + firstLine(out) + ")")
	}
	if out, err := dockerRun(composeDir, "cp", src, id+":"+inVolume); err != nil {
		restart()
		return lost("they could not be copied into the volume (" + firstLine(out) + "); a good copy is in " + src)
	}
	after := filepath.Join(stage, "volume-after.db")
	if _, err := dockerRun(composeDir, "cp", id+":"+inVolume, after); err != nil {
		restart()
		return lost("the copy in the volume could not be read back; a good copy is in " + src)
	}
	if got, err := fileSum(after); err != nil || got != sum {
		restart()
		return lost("the copy in the volume does not match (it may be partial, and the next upgrade will refuse to overwrite it); a good copy is in " + src)
	}
	_ = os.Remove(after)
	say("note", "Carried DynamoDB Local's tables onto its volume; a copy stays in "+src)
	return nil
}

// cpNotFound reports docker cp's "no such file" answer.
func cpNotFound(out []byte) bool {
	s := string(out)
	return strings.Contains(s, "Could not find the file") || strings.Contains(s, "No such container:path")
}

// sqliteSum checks a SQLite header and returns the file's SHA-256.
func sqliteSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 16)
	if _, err := io.ReadFull(f, head); err != nil || !bytes.Equal(head, []byte("SQLite format 3\x00")) {
		return "", errors.New("no SQLite header")
	}
	return fileSum(path)
}

func fileSum(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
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
