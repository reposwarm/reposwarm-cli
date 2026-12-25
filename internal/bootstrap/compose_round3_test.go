package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A port or network_mode holding a variable is checked with the variable
// filled in (shell, then temporal/.env), or refused: never written into a
// file compose cannot run or that opens a port.
func TestSecureExistingCompose_VariablesInPorts(t *testing.T) {
	main := mainCompose(t)
	pg := `      - "5432:5432"`
	cases := []struct {
		name, compose, dotEnv string
		shell                 map[string]string
		wantErr               string // "" = secured
	}{
		{"main's API_PORT from .env", main, "API_PORT=3000\nUI_PORT=3001\n", nil, ""},
		{"API_PORT unset uses the default", main, "", nil, ""},
		{"whole entry is a variable holding a host", strings.Replace(main, pg, `      - "${PGPORTS}"`, 1), "PGPORTS=0.0.0.0:5432:5432\n", nil, "changes its host address"},
		{"published part holds a host", strings.Replace(main, pg, `      - "${PGHOST}:5432"`, 1), "PGHOST=0.0.0.0:5432\n", nil, "PGHOST"},
		{"shell value wins over .env", strings.Replace(main, pg, `      - "${PGP:-5432}:5432"`, 1), "PGP=5432\n", map[string]string{"PGP": "0.0.0.0:5432"}, "PGP"},
		{"API_PORT is junk", main, "API_PORT=abc\n", nil, "not a port entry"},
		{"unsupported form", strings.Replace(main, pg, `      - "${PGP:?set it}:5432"`, 1), "", nil, "cannot be checked"},
		{"junk entry is refused, not patched", strings.Replace(main, pg, `      - "é"`, 1), "", nil, "not a port entry"},
		{"network_mode variable", strings.Replace(main, "    image: postgres:16-alpine\n", "    image: postgres:16-alpine\n    network_mode: ${NM}\n", 1), "NM=host\n", nil, "network_mode holds a variable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.compose == main && c.wantErr != "" && !strings.Contains(c.dotEnv, "API_PORT") {
				t.Fatal("fixture did not apply")
			}
			for k, v := range c.shell {
				t.Setenv(k, v)
			}
			files := map[string]string{}
			if c.dotEnv != "" {
				files[".env"] = c.dotEnv
			}
			dir := install(t, c.compose, false, files)
			before := listDir(t, dir)
			_, err := SecureExistingCompose(dir, "", "")
			if c.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want %q\n%s", err, c.wantErr, readFile(t, composeFile(dir)))
			}
			if readFile(t, composeFile(dir)) != c.compose {
				t.Error("file changed")
			}
			if after := listDir(t, dir); strings.Join(after, ",") != strings.Join(before, ",") {
				t.Errorf("files %v -> %v", before, after)
			}
		})
	}
}

func TestInterpolate(t *testing.T) {
	vars := func(k string) (string, bool) {
		v, ok := map[string]string{"A": "1", "E": ""}[k]
		return v, ok
	}
	for in, want := range map[string]string{
		"${A}": "1", "$A": "1", "${A:-9}": "1", "${E:-9}": "9", "${E-9}": "", "${U-9}": "9", "${U}": "", "$$A": "$A", "x${A}y": "x1y",
	} {
		if got, err := interpolate(in, vars); err != nil || got != want {
			t.Errorf("interpolate(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"${A:?x}", "${A:+x}", "${A:-${B}}", "$", "${"} {
		if _, err := interpolate(bad, vars); err == nil {
			t.Errorf("interpolate(%q) accepted", bad)
		}
	}
}

// mountAwsDir from a hand-edited config: any case of "off" is off; an
// unknown value refuses with nothing written. It never fails open.
func TestMountAWSDirValues(t *testing.T) {
	for _, c := range []struct {
		mode    string
		wantErr bool
		mount   bool
	}{{"OFF", false, false}, {" Off ", false, false}, {"AUTO", false, true}, {"", false, true}, {"no", true, false}, {"false", true, false}, {"0", true, false}} {
		t.Run("upgrade "+c.mode, func(t *testing.T) {
			dir := install(t, mainCompose(t), true, map[string]string{"worker.env": "AWS_PROFILE=dev\n"})
			rep, err := SecureExistingCompose(dir, "", c.mode)
			if c.wantErr {
				if err == nil || !strings.Contains(err.Error(), "mountAwsDir") {
					t.Fatalf("err = %v", err)
				}
				if readFile(t, composeFile(dir)) != mainCompose(t) {
					t.Error("file changed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if rep.AWSMounted != c.mount {
				t.Errorf("mounted = %v, want %v", rep.AWSMounted, c.mount)
			}
		})
		t.Run("setup "+c.mode, func(t *testing.T) {
			dir := t.TempDir()
			awsDir := filepath.Join(dir, "home", ".aws")
			writeFile(t, filepath.Join(awsDir, "config"), "[default]\nsso_session = s\n")
			tdir := filepath.Join(dir, ComposeSubDir)
			_ = os.MkdirAll(tdir, 0o755)
			log := NewInstallLog(dir)
			defer log.Close()
			err := writeLocalStackFiles(tdir, "127.0.0.1", &Config{APIPort: "3000", UIPort: "3001", MountAWSDir: c.mode}, "tok", func(string) string { return "" }, awsDir, &recPrinter{}, log, &LocalSetupResult{})
			if c.wantErr {
				if err == nil {
					t.Fatal("accepted")
				}
				if _, err := os.Stat(filepath.Join(tdir, "docker-compose.yml")); err == nil {
					t.Error("compose written")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if has := strings.Contains(readFile(t, filepath.Join(tdir, "docker-compose.yml")), "/home/app/.aws"); has != c.mount {
				t.Errorf("mount = %v, want %v", has, c.mount)
			}
		})
	}
}

// A symlinked or read-only compose file (or .env) is refused, nothing written.
func TestSecureExistingCompose_LinksAndReadOnly(t *testing.T) {
	t.Run("symlinked compose", func(t *testing.T) {
		dir := install(t, mainCompose(t), false, nil)
		target := filepath.Join(t.TempDir(), "dotfiles-compose.yml")
		writeFile(t, target, mainCompose(t))
		os.Remove(composeFile(dir))
		if err := os.Symlink(target, composeFile(dir)); err != nil {
			t.Fatal(err)
		}
		before := listDir(t, dir)
		_, err := SecureExistingCompose(dir, "", "")
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("err = %v", err)
		}
		if fi, _ := os.Lstat(composeFile(dir)); fi.Mode()&os.ModeSymlink == 0 {
			t.Error("link replaced")
		}
		if readFile(t, target) != mainCompose(t) || strings.Join(listDir(t, dir), ",") != strings.Join(before, ",") {
			t.Error("something changed")
		}
	})
	for _, name := range []string{"docker-compose.yml", ".env"} {
		t.Run("read-only "+name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root writes any file")
			}
			env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
			dir := install(t, mainCompose(t), false, map[string]string{".env": env})
			p := filepath.Join(dir, ComposeSubDir, name)
			os.Chmod(p, 0o444)
			before := listDir(t, dir)
			_, err := SecureExistingCompose(dir, "", "")
			if err == nil || !strings.Contains(err.Error(), "read-only") {
				t.Fatalf("err = %v", err)
			}
			if readFile(t, composeFile(dir)) != mainCompose(t) || readFile(t, filepath.Join(dir, ComposeSubDir, ".env")) != env {
				t.Error("a file changed")
			}
			if strings.Join(listDir(t, dir), ",") != strings.Join(before, ",") {
				t.Error("files added")
			}
		})
	}
}

// A failed later write puts back every file already written.
func TestSecureExistingCompose_FailedWriteRestores(t *testing.T) {
	env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
	for _, failOn := range []string{".env", "docker-compose.yml"} {
		t.Run(failOn, func(t *testing.T) {
			dir := install(t, mainCompose(t), false, map[string]string{".env": env, "worker.env": "# mine\n"})
			cdir := filepath.Join(dir, ComposeSubDir)
			orig := writeSecured
			defer func() { writeSecured = orig }()
			writeSecured = func(path string, data []byte, mode os.FileMode) error {
				if filepath.Base(path) == failOn {
					return errors.New("disk full")
				}
				return orig(path, data, mode)
			}
			_, err := SecureExistingCompose(dir, "", "")
			if err == nil || !strings.Contains(err.Error(), "earlier files restored") {
				t.Fatalf("err = %v", err)
			}
			if readFile(t, composeFile(dir)) != mainCompose(t) {
				t.Error("compose not restored")
			}
			if readFile(t, filepath.Join(cdir, ".env")) != env {
				t.Error(".env not restored")
			}
			if got := readFile(t, filepath.Join(cdir, "worker.env")); got != "# mine\n" {
				t.Errorf("worker.env not restored: %q", got)
			}
		})
	}
}

// The final check rejects a worker command that is there but not ours.
func TestCheckSecuredCompose_WorkerCommandMustMatch(t *testing.T) {
	orig, good := securedMain(t, false)
	bad := strings.Replace(good, "exec python -m investigate_worker", "exec python -m something_else", 1)
	if bad == good {
		t.Fatal("fixture did not apply")
	}
	err := checkSecuredCompose([]byte(orig), []byte(bad), "127.0.0.1", false, &SecureReport{}, nil)
	if err == nil || !strings.Contains(err.Error(), "start command") {
		t.Errorf("err = %v", err)
	}
}

// Setup on 0.0.0.0 says plainly that the stack has no login.
func TestWriteLocalStackFiles_OpenBindWarns(t *testing.T) {
	for bind, want := range map[string]bool{"0.0.0.0": true, "127.0.0.1": false, "::1": false} {
		dir := t.TempDir()
		tdir := filepath.Join(dir, ComposeSubDir)
		_ = os.MkdirAll(tdir, 0o755)
		log := NewInstallLog(dir)
		p := &recPrinter{}
		err := writeLocalStackFiles(tdir, bind, &Config{APIPort: "3000", UIPort: "3001"}, "tok", func(string) string { return "" }, "", p, log, &LocalSetupResult{})
		log.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(p.warnings, "\n"), "with no login"); got != want {
			t.Errorf("%s: warned = %v, want %v (%v)", bind, got, want, p.warnings)
		}
	}
}

// A symlinked .env or worker.env that the upgrade would write is refused,
// with nothing written and the link left in place.
func TestSecureExistingCompose_SymlinkedEnvFiles(t *testing.T) {
	env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
	for _, name := range []string{".env", "worker.env"} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{".env": env}
			dir := install(t, mainCompose(t), false, files)
			cdir := filepath.Join(dir, ComposeSubDir)
			target := filepath.Join(t.TempDir(), "dotfiles-"+name)
			body := env
			if name == "worker.env" {
				body = "# mine\n"
			}
			writeFile(t, target, body)
			os.Remove(filepath.Join(cdir, name))
			if err := os.Symlink(target, filepath.Join(cdir, name)); err != nil {
				t.Fatal(err)
			}
			before := listDir(t, dir)
			_, err := SecureExistingCompose(dir, "", "")
			if err == nil || !strings.Contains(err.Error(), "symbolic link") {
				t.Fatalf("err = %v", err)
			}
			if fi, _ := os.Lstat(filepath.Join(cdir, name)); fi.Mode()&os.ModeSymlink == 0 {
				t.Error("link replaced")
			}
			if readFile(t, target) != body || readFile(t, composeFile(dir)) != mainCompose(t) {
				t.Error("a file changed")
			}
			if strings.Join(listDir(t, dir), ",") != strings.Join(before, ",") {
				t.Error("files added")
			}
		})
	}
}

// DynamoDB Local keeps its tables on its volume: fresh files and upgraded
// ones; a command or user of the user's own is refused, not patched.
func TestDynamoDBOnVolume(t *testing.T) {
	fresh := TemporalComposeLocalWith(ComposeOptions{})
	svcs := checkDecoded(t, fresh, "127.0.0.1")
	if p := checkDynamoDB(svcs["dynamodb-local"]); len(p) != 0 {
		t.Errorf("fresh compose: %v", p)
	}
	dir := install(t, mainCompose(t), false, nil)
	rep, err := SecureExistingCompose(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DynamoDBMove {
		t.Error("old command not reported for carry-over")
	}
	got := readFile(t, composeFile(dir))
	if p := checkDynamoDB(checkDecoded(t, got, "127.0.0.1")["dynamodb-local"]); len(p) != 0 {
		t.Errorf("upgraded: %v\n%s", p, got)
	}
	rep2, err := SecureExistingCompose(dir, "", "")
	if err != nil || rep2.Changed || rep2.DynamoDBMove {
		t.Errorf("second run: %+v %v", rep2, err)
	}
	old := `    command: ["-jar", "DynamoDBLocal.jar", "-sharedDb"]`
	for name, repl := range map[string]string{
		"own command":        `    command: ["-jar", "DynamoDBLocal.jar", "-inMemory"]`,
		"no command":         ``,
		"multi-line command": "    command:\n      - -jar\n      - DynamoDBLocal.jar\n      - -sharedDb",
		"own user":           old + "\n    user: dynamodblocal",
		"no data volume":     old + "\n    tmpfs: /x",
	} {
		t.Run(name, func(t *testing.T) {
			c := strings.Replace(mainCompose(t), old, repl, 1)
			if name == "no data volume" {
				c = strings.Replace(c, "      - dynamodb-data:/home/dynamodblocal/data\n", "      - dynamodb-data:/elsewhere\n", 1)
			}
			if c == mainCompose(t) {
				t.Fatal("fixture did not apply")
			}
			dir := install(t, c, false, nil)
			if _, err := SecureExistingCompose(dir, "", ""); err == nil || !strings.Contains(err.Error(), "dynamodb-local") {
				t.Fatalf("err = %v", err)
			}
			if readFile(t, composeFile(dir)) != c {
				t.Error("file changed")
			}
		})
	}
	// The final check refuses a result without -dbPath or root.
	orig, good := securedMain(t, false)
	for _, bad := range []string{
		strings.Replace(good, `"-sharedDb", "-dbPath", "/home/dynamodblocal/data"]`, `"-sharedDb"]`, 1),
		strings.Replace(good, "    user: root\n", "", 1),
	} {
		if bad == good {
			t.Fatal("fixture did not apply")
		}
		if err := checkSecuredCompose([]byte(orig), []byte(bad), "127.0.0.1", false, &SecureReport{}, nil); err == nil || !strings.Contains(err.Error(), "dynamodb-local") {
			t.Errorf("err = %v", err)
		}
	}
}

// After a good carry, a failed write undoes the carry once every file is
// back; if a file cannot be put back the carry is kept (the volume copy is
// then the only one the new file can use).
func TestSecureExistingCompose_CarryUndo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
	for _, restoreFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("restoreFails=%v", restoreFails), func(t *testing.T) {
			dir := install(t, mainCompose(t), false, map[string]string{".env": env, "worker.env": "# mine\n"})
			cdir := filepath.Join(dir, ComposeSubDir)
			orig := writeSecured
			defer func() { writeSecured = orig }()
			n := 0
			writeSecured = func(path string, data []byte, mode os.FileMode) error {
				if n++; n == 2 {
					if restoreFails {
						_ = os.Chmod(cdir, 0o500)
						t.Cleanup(func() { _ = os.Chmod(cdir, 0o700) })
					}
					return errors.New("disk full")
				}
				return orig(path, data, mode)
			}
			carried, undone := 0, 0
			_, err := SecureExistingComposeWith(dir, "", "", func() (func(), error) {
				carried++
				return func() { undone++ }, nil
			})
			_ = os.Chmod(cdir, 0o700)
			if err == nil || carried != 1 {
				t.Fatalf("err = %v, carried %d", err, carried)
			}
			if restoreFails {
				if undone != 0 || !strings.Contains(err.Error(), "restoring the earlier files also failed") {
					t.Errorf("undone %d, err = %v", undone, err)
				}
				return
			}
			if undone != 1 || !strings.Contains(err.Error(), "carry-over was undone") {
				t.Errorf("undone %d, err = %v", undone, err)
			}
			if readFile(t, composeFile(dir)) != mainCompose(t) {
				t.Error("compose not restored")
			}
		})
	}
}

// Every compose up here that may recreate DynamoDB Local asks first, and
// does not run on a refusal.
func TestComposeUpPathsAskFirst(t *testing.T) {
	dir := install(t, mainCompose(t), false, nil)
	t.Setenv("PATH", t.TempDir()) // no docker
	orig := BeforeComposeUp
	defer func() { BeforeComposeUp = orig }()
	asked := 0
	BeforeComposeUp = func(string) (func(), error) { asked++; return nil, errors.New("refused here") }
	if err := LocalRestart(dir, "api", &Config{}); err == nil || err.Error() != "refused here" {
		t.Errorf("restart: %v", err)
	}
	if err := localStartTemporal(dir, &Config{}); err == nil || err.Error() != "refused here" {
		t.Errorf("start: %v", err)
	}
	docker := DockerCombined
	defer func() { DockerCombined = docker }()
	DockerCombined = func(string, ...string) ([]byte, error) { return nil, nil }
	if err := LocalStart(dir, "api", &Config{}); err == nil || err.Error() != "refused here" {
		t.Errorf("start of a container: %v", err)
	}
	if asked != 3 {
		t.Errorf("asked %d", asked)
	}
	if ComposeKeepsDynamoDBOnVolume(filepath.Join(dir, ComposeSubDir)) {
		t.Error("main's file reported on the volume")
	}
	if _, err := SecureExistingCompose(dir, "", ""); err != nil {
		t.Fatal(err)
	}
	if !ComposeKeepsDynamoDBOnVolume(filepath.Join(dir, ComposeSubDir)) {
		t.Error("secured file not reported on the volume")
	}
}
