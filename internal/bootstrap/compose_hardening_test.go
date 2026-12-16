package bootstrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// securedMain returns main's compose and the text SecureExistingCompose
// makes of it (with the ~/.aws mount when aws is set).
func securedMain(t *testing.T, aws bool) (orig, secured string) {
	t.Helper()
	orig = mainCompose(t)
	dir := install(t, orig, aws, nil)
	if _, err := SecureExistingCompose(dir, "", ""); err != nil {
		t.Fatal(err)
	}
	return orig, readFile(t, composeFile(dir))
}

// The final check stands on its own: each broken result is caught even if
// the patcher had produced it.
func TestCheckSecuredCompose_CatchesEachBrokenResult(t *testing.T) {
	orig, good := securedMain(t, true)
	if err := checkSecuredCompose([]byte(orig), []byte(good), "127.0.0.1", true, &SecureReport{}); err != nil {
		t.Fatalf("good result refused: %v", err)
	}
	must := func(t *testing.T, s, old, new string) string {
		t.Helper()
		if !strings.Contains(s, old) {
			t.Fatalf("fixture lacks %q", old)
		}
		return strings.Replace(s, old, new, 1)
	}
	cases := []struct{ name, old, new, want string }{
		{"port left open", `"127.0.0.1:5432:5432"`, `"5432:5432"`, "postgres: 5432:5432"},
		{"address the user never wrote", `"127.0.0.1:5432:5432"`, `"0.0.0.0:5432:5432"`, "postgres"},
		{"host is a variable", `"127.0.0.1:5432:5432"`, `"${PGHOST}:5432:5432"`, "not an IP address"},
		{"worker command missing", "    command:\n      - /bin/sh", "    xcommand:\n      - /bin/sh", "worker"},
		{"fake key back", "      - LOCAL_TESTING=true\n", "      - LOCAL_TESTING=true\n      - AWS_ACCESS_KEY_ID=fakeAccessKey\n", "worker"},
		{"mount writable", "read_only: true", "read_only: false", "read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad := must(t, good, c.old, c.new)
			err := checkSecuredCompose([]byte(orig), []byte(bad), "127.0.0.1", true, &SecureReport{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}

// Helper-agent findings: each of these must be refused, with nothing changed.
func TestSecureExistingCompose_RefusesWhatItCannotCheck(t *testing.T) {
	main := mainCompose(t)
	worker := "  worker:\n    image: ghcr.io/reposwarm/worker:latest\n"
	cases := []struct {
		name, compose string
		files         map[string]string
		want          string
	}{
		{"second YAML document", main + "---\nservices:\n  x:\n    ports: [\"9999:9999\"]\n", nil, "more than one YAML document"},
		{"include", "include:\n  - other.yml\n" + main, nil, "include"},
		{"override file", main, map[string]string{"docker-compose.override.yml": "services:\n  api:\n    ports: [\"3000:3000\"]\n"}, "override"},
		{"compose.override.yaml", main, map[string]string{"compose.override.yaml": "services: {}\n"}, "override"},
		{"worker with merge key", "x-base: &base\n  volumes:\n    - data:/data\n" + strings.Replace(main, worker, worker+"    <<: *base\n", 1), nil, "merge key"},
		{"variable host", strings.Replace(main, `      - "5432:5432"`, `      - "${PGHOST}:5432:5432"`, 1), nil, "not an IP address"},
		{"localhost host", strings.Replace(main, `      - "5432:5432"`, `      - "localhost:5432:5432"`, 1), nil, "not an IP address"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := install(t, c.compose, false, c.files)
			before := listDir(t, dir)
			_, err := SecureExistingCompose(dir, "", MountAWSDirOff)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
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

// api and ui follow bindAddress from any all-interfaces spelling.
func TestSecureExistingCompose_RebindsAnyAllInterfacesForm(t *testing.T) {
	for _, host := range []string{"[::]", "::", "0", "0.0.0.0"} {
		t.Run(host, func(t *testing.T) {
			c := strings.Replace(mainCompose(t), `"${API_PORT:-3000}:3000"`, `"`+host+`:${API_PORT:-3000}:3000"`, 1)
			dir := install(t, c, false, nil)
			if _, err := SecureExistingCompose(dir, "", ""); err != nil {
				t.Fatal(err)
			}
			got := readFile(t, composeFile(dir))
			if p := composePorts(t, got)["api"][0]; p != "127.0.0.1:${API_PORT:-3000}:3000" {
				t.Errorf("api port %q", p)
			}
			checkDecoded(t, got, "127.0.0.1")
		})
	}
	// A long-syntax host_ip reached through a merge key is rebound too, or
	// refused; never left on 0.0.0.0.
	c := "x-p: &p\n  host_ip: 0.0.0.0\n" + strings.Replace(mainCompose(t), "      - \"${API_PORT:-3000}:3000\"\n", "      - <<: *p\n        target: 3000\n        published: 3000\n", 1)
	dir := install(t, c, false, nil)
	if _, err := SecureExistingCompose(dir, "", ""); err == nil {
		checkDecoded(t, readFile(t, composeFile(dir)), "127.0.0.1")
	}
}

// .env keys written "KEY: value", quoted values, and multi-line values.
func TestSecureExistingCompose_DotEnvForms(t *testing.T) {
	cases := []struct {
		name, dotEnv, workerEnv string
		wantMoved               bool
		wantNote                string
	}{
		{"colon form", "AWS_ACCESS_KEY_ID: AKIAOLD\nAWS_SECRET_ACCESS_KEY: old\n", "", true, "Moved"},
		{"quoted", "AWS_ACCESS_KEY_ID=\"AKIAOLD\"\nAWS_SECRET_ACCESS_KEY='old'\n", "", true, "Moved"},
		{"export", "export AWS_ACCESS_KEY_ID=AKIAOLD\nexport AWS_SECRET_ACCESS_KEY=old\n", "", true, "Moved"},
		{"multi-line value in .env", "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\nCERT=\"line1\nline2\"\n", "", false, "multi-line"},
		{"multi-line value in worker.env", "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "NOTE=\"a\nb\"\n", false, "multi-line"},
		{"empty quoted profile does not count", "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "AWS_PROFILE=\"\"\n", true, "Moved"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{".env": c.dotEnv}
			if c.workerEnv != "" {
				files["worker.env"] = c.workerEnv
			}
			dir := install(t, mainCompose(t), false, files)
			rep, err := SecureExistingCompose(dir, "", "")
			if err != nil {
				t.Fatal(err)
			}
			dotEnv := readFile(t, filepath.Join(dir, ComposeSubDir, ".env"))
			we, _ := os.ReadFile(filepath.Join(dir, ComposeSubDir, "worker.env"))
			moved := !strings.Contains(dotEnv, "AKIAOLD") && strings.Contains(string(we), "AKIAOLD")
			if moved != c.wantMoved {
				t.Errorf("moved = %v; .env %q worker.env %q", moved, dotEnv, we)
			}
			if !c.wantMoved && (dotEnv != c.dotEnv || string(we) != c.workerEnv) {
				t.Errorf("files changed: .env %q worker.env %q", dotEnv, we)
			}
			if !strings.Contains(strings.Join(rep.Notes, "\n"), c.wantNote) {
				t.Errorf("notes %v lack %q", rep.Notes, c.wantNote)
			}
			if c.wantMoved {
				if _, err := SecureExistingCompose(dir, "", ""); err != nil {
					t.Fatal(err)
				}
				we2, _ := os.ReadFile(filepath.Join(dir, ComposeSubDir, "worker.env"))
				if strings.Count(string(we2), "AKIAOLD") != 1 {
					t.Errorf("second run changed worker.env: %q", we2)
				}
			}
		})
	}
}

// Once the compose file has no fake keys, .env keys are the user's own
// interpolation values and stay where they are.
func TestSecureExistingCompose_SecuredFileLeavesDotEnvAlone(t *testing.T) {
	_, secured := securedMain(t, false)
	env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
	dir := install(t, secured, false, map[string]string{".env": env})
	rep, err := SecureExistingCompose(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, ComposeSubDir, ".env")); got != env {
		t.Errorf(".env = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ComposeSubDir, "worker.env")); err == nil {
		t.Error("worker.env written")
	}
	if rep.Changed || len(rep.Backups) != 0 {
		t.Errorf("second pass changed things: %+v", rep)
	}
}

func TestWorkerNeedsAWSDir(t *testing.T) {
	withCfg := t.TempDir()
	writeFile(t, filepath.Join(withCfg, "config"), "[default]\n")
	withCreds := t.TempDir()
	writeFile(t, filepath.Join(withCreds, "credentials"), "[default]\n")
	empty := t.TempDir()
	cases := []struct {
		name, env, dir string
		want           bool
	}{
		{"profile and key pair: profile wins", "AWS_PROFILE=dev\nAWS_ACCESS_KEY_ID=A\nAWS_SECRET_ACCESS_KEY=s\n", withCfg, true},
		{"profile, empty ~/.aws", "AWS_PROFILE=dev\n", empty, true},
		{"nothing, config file", "", withCfg, true},
		{"nothing, credentials file", "", withCreds, true},
		{"nothing, empty ~/.aws", "", empty, false},
		{"key pair", "AWS_ACCESS_KEY_ID=A\nAWS_SECRET_ACCESS_KEY=s\n", withCfg, false},
		{"half a key pair", "AWS_ACCESS_KEY_ID=A\n", withCfg, true},
		{"bedrock key", "AWS_BEARER_TOKEN_BEDROCK=b\n", withCfg, false},
		{"empty quoted profile", "AWS_PROFILE=\"\"\n", empty, false},
		{"no dir", "AWS_PROFILE=dev\n", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := workerNeedsAWSDir(parseEnvFile([]byte(c.env)), c.dir); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestEnvFileForms(t *testing.T) {
	f := parseEnvFile([]byte("# c\nexport A=1\nB: 2\nC=\"3\"\nD=''\nE=\"open\nrest\"\n"))
	for k, want := range map[string]string{"A": "1", "B": "2", "C": "3", "D": "", "#": ""} {
		if got := f.get(k); got != want {
			t.Errorf("get(%s) = %q, want %q", k, got, want)
		}
	}
	if !f.multiLine() {
		t.Error("multi-line value not seen")
	}
	if parseEnvFile([]byte("A=\"x\"\nB='y'\n")).multiLine() {
		t.Error("closed quotes seen as multi-line")
	}
	// A worker.env with a multi-line value gets no appended keys.
	dir := t.TempDir()
	p := filepath.Join(dir, "worker.env")
	body := "NOTE=\"a\nb\"\n"
	writeFile(t, p, body)
	env := map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "s"}
	if err := mergeHostAWSIntoWorkerEnv(p, func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
	if readFile(t, p) != body {
		t.Errorf("appended to a multi-line worker.env: %q", readFile(t, p))
	}
}

// A read-write ~/.aws mount the user added is never kept as it is: it is
// removed when not needed, and refused or made read-only when needed.
func TestSecureExistingCompose_ReadWriteAWSMount(t *testing.T) {
	c := strings.Replace(mainCompose(t), "      - config-data:/data\n\n  ui:", "      - config-data:/data\n      - /home/u/.aws:/home/app/.aws\n\n  ui:", 1)
	if !strings.Contains(c, "/home/u/.aws") {
		t.Fatal("fixture did not apply")
	}
	for _, aws := range []bool{false, true} {
		dir := install(t, c, aws, nil)
		_, err := SecureExistingCompose(dir, "", "")
		got := readFile(t, composeFile(dir))
		if err != nil {
			if got != c {
				t.Error("refused but changed")
			}
			continue
		}
		if strings.Contains(got, "/home/u/.aws:/home/app/.aws\n") {
			t.Errorf("aws=%v: rw mount kept:\n%s", aws, got)
		}
	}
}
