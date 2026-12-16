package bootstrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if err := checkSecuredCompose([]byte(orig), []byte(good), "127.0.0.1", true, &SecureReport{}, nil); err != nil {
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
			err := checkSecuredCompose([]byte(orig), []byte(bad), "127.0.0.1", true, &SecureReport{}, nil)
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
		// Second helper review.
		{"sibling compose.yaml", main, map[string]string{"compose.yaml": "services:\n  r:\n    ports: [\"6379:6379\"]\n"}, "runs it instead"},
		{"sibling docker-compose.yaml", main, map[string]string{"docker-compose.yaml": "services: {}\n"}, "runs it instead"},
		{"COMPOSE_FILE in .env", main, map[string]string{".env": "COMPOSE_FILE=docker-compose.yml:extra.yml\n", "extra.yml": "services:\n  api:\n    ports: !override [\"3000:3000\"]\n"}, "COMPOSE_FILE"},
		{"extends from another file", strings.Replace(main, "  ui:\n", "  cache:\n    extends: {file: other.yml, service: open}\n\n  ui:\n", 1), map[string]string{"other.yml": "services:\n  open:\n    image: r\n    ports: [\"6379:6379\"]\n"}, "extends"},
		{"host network on another service", strings.Replace(main, "    image: amazon/dynamodb-local:latest\n", "    image: amazon/dynamodb-local:latest\n    network_mode: host\n", 1), nil, "network_mode: host"},
		{"worker entrypoint", strings.Replace(main, worker, worker+"    entrypoint: [\"python\"]\n", 1), nil, "entrypoint"},
		{"value continues on the next line after a fake key", strings.Replace(main, "  ui:\n", "  extra:\n    image: e\n    environment:\n      FOO: bar\n      AWS_SECRET_ACCESS_KEY: fakeSecretKey\n        trailing\n\n  ui:\n", 1), nil, "settings other than ports"},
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
	writeFile(t, filepath.Join(withCfg, "config"), "[default]\ncredential_process = /bin/true\n")
	withCreds := t.TempDir()
	writeFile(t, filepath.Join(withCreds, "credentials"), "[default]\naws_access_key_id = AKIA1\naws_secret_access_key = s\n")
	empty := t.TempDir()
	regionOnly := t.TempDir()
	writeFile(t, filepath.Join(regionOnly, "config"), "[default]\nregion = us-east-1\n[profile x]\noutput = json\n")
	writeFile(t, filepath.Join(regionOnly, "credentials"), "")
	cases := []struct {
		name, env, dir string
		want           bool
	}{
		{"profile and key pair: profile wins", "AWS_PROFILE=dev\nAWS_ACCESS_KEY_ID=A\nAWS_SECRET_ACCESS_KEY=s\n", withCfg, true},
		{"profile, empty ~/.aws", "AWS_PROFILE=dev\n", empty, true},
		{"nothing, config file", "", withCfg, true},
		{"nothing, credentials file", "", withCreds, true},
		{"nothing, empty ~/.aws", "", empty, false},
		{"nothing, config with only a region", "", regionOnly, false},
		{"profile, config with only a region (AWS_PROFILE still mounts)", "AWS_PROFILE=x\n", regionOnly, true},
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

func TestSecureExistingCompose_RefusesShellComposeFile(t *testing.T) {
	dir := install(t, mainCompose(t), false, nil)
	t.Setenv("COMPOSE_FILE", "other.yml")
	if _, err := SecureExistingCompose(dir, "", ""); err == nil || !strings.Contains(err.Error(), "COMPOSE_FILE") {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, composeFile(dir)) != mainCompose(t) {
		t.Error("file changed")
	}
}

// The worker's volumes list shared with api by an anchor: adding the
// ~/.aws mount would give it to api too, so it is refused.
func TestSecureExistingCompose_SharedVolumesListRefused(t *testing.T) {
	c := strings.Replace(mainCompose(t), "      - config-data:/data\n\n  ui:", "      - config-data:/data\n\n  ui:", 1)
	c = strings.Replace(c, "  worker:\n    image: ghcr.io/reposwarm/worker:latest\n", "  worker:\n    image: ghcr.io/reposwarm/worker:latest\n", 1)
	// api gets an anchored list; the worker's own list becomes an alias of it.
	i := strings.Index(c, "  worker:\n")
	wv := strings.Index(c[i:], "    volumes:\n      - config-data:/data\n")
	if wv < 0 {
		t.Fatal("fixture: worker volumes not found")
	}
	c = c[:i+wv] + "    volumes: *shared\n" + c[i+wv+len("    volumes:\n      - config-data:/data\n"):]
	c = strings.Replace(c, "  api:\n", "  api:\n    volumes: &shared\n      - config-data:/data\n", 1)
	if strings.Count(c, "  api:\n    volumes: &shared") != 1 {
		t.Fatal("fixture did not apply")
	}
	dir := install(t, c, true, nil)
	_, err := SecureExistingCompose(dir, "", "")
	if err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Fatalf("err = %v\n%s", err, readFile(t, composeFile(dir)))
	}
	if readFile(t, composeFile(dir)) != c {
		t.Error("file changed")
	}
}

// A read-write ~/.aws mount spelled with "//" is still seen and removed.
func TestSecureExistingCompose_AWSTargetSpellings(t *testing.T) {
	for _, target := range []string{"/home/app//.aws", "/home/app/./.aws", "/home/app/.aws/"} {
		t.Run(target, func(t *testing.T) {
			c := strings.Replace(mainCompose(t), "      - config-data:/data\n\n  ui:", "      - config-data:/data\n      - /home/u/.aws:"+target+"\n\n  ui:", 1)
			dir := install(t, c, true, map[string]string{"worker.env": "AWS_ACCESS_KEY_ID=AKIA1\nAWS_SECRET_ACCESS_KEY=s\n"})
			_, err := SecureExistingCompose(dir, "", "")
			got := readFile(t, composeFile(dir))
			if err == nil && strings.Contains(got, "/home/u/.aws") {
				t.Errorf("rw mount kept:\n%s", got)
			}
		})
	}
}

// worker.env naming a role, container credentials or a credential process
// is another identity: the .env pair is not moved.
func TestSecureExistingCompose_OtherIdentitiesKept(t *testing.T) {
	for _, we := range []string{
		"# my role\nAWS_ROLE_ARN=arn:aws:iam::1:role/r\nAWS_WEB_IDENTITY_TOKEN_FILE=/tok\n",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI=http://x\n",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/v2/x\n",
		"AWS_CREDENTIAL_PROCESS=x\n",
		"AWS_DEFAULT_PROFILE=dev\n",
	} {
		env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
		dir := install(t, mainCompose(t), false, map[string]string{".env": env, "worker.env": we})
		rep, err := SecureExistingCompose(dir, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(dir, ComposeSubDir, "worker.env")); got != we {
			t.Errorf("worker.env %q -> %q", we, got)
		}
		if got := readFile(t, filepath.Join(dir, ComposeSubDir, ".env")); got != env {
			t.Errorf(".env changed: %q", got)
		}
		if !strings.Contains(strings.Join(rep.Notes, "\n"), "Choose one") {
			t.Errorf("notes %v", rep.Notes)
		}
	}
}

// A value that would change meaning unquoted in worker.env is not moved.
func TestSecureExistingCompose_OddValuesNotMoved(t *testing.T) {
	for _, secret := range []string{"'ab$cd#x y'", "\"abc #def\"", "a b", "x$y"} {
		env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=" + secret + "\n"
		dir := install(t, mainCompose(t), false, map[string]string{".env": env})
		rep, err := SecureExistingCompose(dir, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(dir, ComposeSubDir, ".env")); got != env {
			t.Errorf("%s: .env changed: %q", secret, got)
		}
		if _, err := os.Stat(filepath.Join(dir, ComposeSubDir, "worker.env")); err == nil {
			t.Errorf("%s: worker.env written", secret)
		}
		if !strings.Contains(strings.Join(rep.Notes, "\n"), "by hand") {
			t.Errorf("%s: notes %v", secret, rep.Notes)
		}
	}
	if !plainEnvValue("wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY") || plainEnvValue("") {
		t.Error("plainEnvValue")
	}
}

// When every environment entry was a fake key, the key goes too (no null).
func TestSecureExistingCompose_EmptyEnvironmentRemoved(t *testing.T) {
	c := "services:\n  api:\n    image: a\n    environment:\n      - AWS_ACCESS_KEY_ID=${AWS_ACCESS_KEY_ID:-fakeAccessKey}\n      - AWS_SECRET_ACCESS_KEY=${AWS_SECRET_ACCESS_KEY:-fakeSecretKey}\n    ports:\n      - \"3000:3000\"\n  worker:\n    image: w\n    environment:\n      AWS_ACCESS_KEY_ID: fakeAccessKey\n"
	dir := install(t, c, false, nil)
	if _, err := SecureExistingCompose(dir, "", ""); err != nil {
		t.Fatal(err)
	}
	svcs := checkDecoded(t, readFile(t, composeFile(dir)), "127.0.0.1")
	for _, name := range []string{"api", "worker"} {
		if _, ok := svcs[name]["environment"]; ok {
			t.Errorf("%s keeps an environment key:\n%s", name, readFile(t, composeFile(dir)))
		}
	}
}

// If a later backup cannot be written, earlier backups are removed and
// nothing is changed.
func TestSecureExistingCompose_FailedBackupLeavesNothing(t *testing.T) {
	env := "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n"
	dir := install(t, mainCompose(t), false, map[string]string{".env": env})
	cdir := filepath.Join(dir, ComposeSubDir)
	now := time.Now().UTC()
	for i := -1; i < 5; i++ {
		os.MkdirAll(filepath.Join(cdir, ".env.bak."+now.Add(time.Duration(i)*time.Second).Format("20060102T150405Z"), "x"), 0o755)
	}
	before := listDir(t, dir)
	if _, err := SecureExistingCompose(dir, "", ""); err == nil {
		t.Fatal("no error")
	}
	if after := listDir(t, dir); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("files %v -> %v", before, after)
	}
	if readFile(t, composeFile(dir)) != mainCompose(t) || readFile(t, filepath.Join(cdir, ".env")) != env {
		t.Error("a file changed")
	}
}

func TestHasCredentialSource(t *testing.T) {
	for text, want := range map[string]bool{
		"[default]\nregion = us-east-1\n":                   false,
		"[default]\n# aws_access_key_id = AKIA\n":           false,
		"[profile a]\nsso_session = s\n":                    true,
		"[sso-session s]\nsso_start_url = https://x\n":      true,
		"[default]\ncredential_process = x\n":               true,
		"[profile r]\nrole_arn = arn\nsource_profile = a\n": true,
		"[default]\nAWS_ACCESS_KEY_ID=AKIA\n":               true,
		"[p]\nweb_identity_token_file = /t\n":               true,
		"[p]\ncredential_source = Ec2InstanceMetadata\n":    true,
		"[p]\nlogin_session = x\n":                          true,
	} {
		if got := hasCredentialSource(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// A ~/.aws file the CLI cannot read may still hold credentials the worker
// can read, so it counts as a credential source.
func TestAWSDirHasProfiles_Unreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	if err := os.WriteFile(p, []byte("[default]\nregion = us-east-1\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if !awsDirHasProfiles(dir) {
		t.Error("unreadable config not counted")
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if awsDirHasProfiles(dir) {
		t.Error("region-only config counted")
	}
}
