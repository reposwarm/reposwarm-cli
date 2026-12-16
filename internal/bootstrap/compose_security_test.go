package bootstrap

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// composePorts returns service -> published port entries (quotes removed).
func composePorts(t *testing.T, compose string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	service, inPorts := "", false
	for _, line := range strings.Split(compose, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(trimmed, ":") {
			service, inPorts = strings.TrimSuffix(trimmed, ":"), false
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			service, inPorts = "", false
			continue
		}
		if strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     ") {
			inPorts = trimmed == "ports:"
			continue
		}
		if inPorts && strings.HasPrefix(trimmed, "- ") {
			out[service] = append(out[service], strings.Trim(strings.TrimPrefix(trimmed, "- "), `"`))
		}
	}
	return out
}

// serviceBlock returns the lines of one service.
func serviceBlock(compose, service string) string {
	var b strings.Builder
	in := false
	for _, line := range strings.Split(compose, "\n") {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
			in = strings.TrimSpace(line) == service+":"
		} else if line != "" && !strings.HasPrefix(line, " ") {
			in = false
		}
		if in {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

var internalServices = []string{"postgres", "temporal", "temporal-ui", "dynamodb-local"}

func TestCompose_EveryPortBoundToAHostIP(t *testing.T) {
	cases := []struct{ bind, pub string }{
		{"", "127.0.0.1"},
		{"127.0.0.1", "127.0.0.1"},
		{"::1", "[::1]"},
		{"0.0.0.0", "0.0.0.0"},
	}
	for _, c := range cases {
		t.Run("bind="+c.bind, func(t *testing.T) {
			ports := composePorts(t, TemporalComposeLocalWith(ComposeOptions{BindAddress: c.bind}))
			want := map[string][]string{
				"postgres":       {"127.0.0.1:5432:5432"},
				"temporal":       {"127.0.0.1:7233:7233"},
				"temporal-ui":    {"127.0.0.1:8233:8080"},
				"dynamodb-local": {"127.0.0.1:8000:8000"},
				"api":            {c.pub + ":${API_PORT:-3000}:3000"},
				"ui":             {c.pub + ":${UI_PORT:-3001}:3000"},
			}
			if len(ports) != len(want) {
				t.Fatalf("services with ports = %v, want %d services", ports, len(want))
			}
			for svc, w := range want {
				if strings.Join(ports[svc], ",") != strings.Join(w, ",") {
					t.Errorf("%s ports = %v, want %v", svc, ports[svc], w)
				}
			}
			if _, ok := ports["worker"]; ok {
				t.Error("worker (host network) must publish no port")
			}
		})
	}
}

func TestCompose_DefaultIsLoopbackOnly(t *testing.T) {
	for svc, entries := range composePorts(t, TemporalComposeLocal()) {
		for _, e := range entries {
			if !strings.HasPrefix(e, "127.0.0.1:") {
				t.Errorf("%s publishes %q, not on 127.0.0.1", svc, e)
			}
		}
	}
}

func TestCompose_NoFakeAWSKeysOutsideWorkerScript(t *testing.T) {
	compose := TemporalComposeLocalWith(ComposeOptions{AWSDir: "/home/u/.aws"})
	if strings.Contains(strings.ToLower(compose), "fake") {
		t.Error("compose still contains a fake key")
	}
	for _, svc := range []string{"api", "ui", "postgres", "temporal", "temporal-ui", "dynamodb-local"} {
		if b := serviceBlock(compose, svc); strings.Contains(b, "AWS_ACCESS_KEY_ID") || strings.Contains(b, "AWS_SECRET_ACCESS_KEY") {
			t.Errorf("%s gets an AWS key:\n%s", svc, b)
		}
	}
	worker := serviceBlock(compose, "worker")
	env := worker[strings.Index(worker, "    environment:"):strings.Index(worker, "    command:")]
	if strings.Contains(env, "AWS_ACCESS_KEY_ID") || strings.Contains(env, "AWS_SECRET_ACCESS_KEY") {
		t.Errorf("worker environment sets an AWS key:\n%s", env)
	}
	// The only key in the file is the worker's plainly named dummy.
	keyRe := regexp.MustCompile(`AWS_(ACCESS_KEY_ID|SECRET_ACCESS_KEY)=(\S+)`)
	for _, m := range keyRe.FindAllStringSubmatch(compose, -1) {
		if m[2] != "DUMMY_FOR_DYNAMODB_LOCAL_ONLY" {
			t.Errorf("unexpected key value %q", m[0])
		}
	}
}

func TestCompose_AWSDirMountedReadOnlyIntoWorkerOnly(t *testing.T) {
	with := TemporalComposeLocalWith(ComposeOptions{AWSDir: "/home/u/.aws"})
	if !strings.Contains(serviceBlock(with, "worker"), "      - /home/u/.aws:/home/app/.aws:ro\n") {
		t.Errorf("worker has no read-only ~/.aws mount:\n%s", serviceBlock(with, "worker"))
	}
	if strings.Count(with, ":/home/app/.aws") != 1 {
		t.Error("~/.aws must be mounted into the worker only")
	}
	if strings.Contains(TemporalComposeLocal(), ":/home/app/.aws") {
		t.Error("no ~/.aws mount expected without AWSDir")
	}
}

// renderedWorkerScript returns the worker start script as the container's
// shell receives it (compose turns $$ into $).
func renderedWorkerScript(t *testing.T, compose string) string {
	t.Helper()
	w := serviceBlock(compose, "worker")
	i := strings.Index(w, "      - |\n")
	if i < 0 {
		t.Fatalf("worker has no script:\n%s", w)
	}
	var lines []string
	for _, l := range strings.Split(w[i+len("      - |\n"):], "\n") {
		if !strings.HasPrefix(l, "        ") {
			break
		}
		lines = append(lines, strings.ReplaceAll(strings.TrimPrefix(l, "        "), "$$", "$"))
	}
	if strings.Contains(w[:i], "$") && !strings.Contains(w[:i], "${") {
		t.Fatalf("unescaped $ before the script")
	}
	return strings.Join(lines, "\n") + "\n"
}

// runWorkerScript runs the script with sh, a fake HOME, a stub curl
// (imds: "", "token" or "role") and a stub python that prints its env.
func runWorkerScript(t *testing.T, script string, env map[string]string, imds string, awsFiles ...string) (stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{home, bin} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range awsFiles {
		p := filepath.Join(home, ".aws", f)
		_ = os.MkdirAll(filepath.Dir(p), 0755)
		_ = os.WriteFile(p, []byte("[default]\n"), 0600)
	}
	curl := "#!/bin/sh\nexit 7\n"
	switch imds {
	case "token":
		curl = "#!/bin/sh\ncase \"$*\" in *api/token*) echo tok ;; *) exit 22 ;; esac\n"
	case "empty-role":
		curl = "#!/bin/sh\ncase \"$*\" in *api/token*) echo tok ;; esac\n"
	case "role":
		curl = "#!/bin/sh\ncase \"$*\" in *api/token*) echo tok ;; *security-credentials*) echo my-role ;; esac\n"
	}
	_ = os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0755)
	_ = os.WriteFile(filepath.Join(bin, "python"), []byte("#!/bin/sh\necho \"ARGS=$*\"\nenv | grep '^AWS_' | sort\n"), 0755)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, se.String())
	}
	return so.String(), se.String()
}

func TestWorkerScript_DummyOnlyWithoutAnyRealCredentials(t *testing.T) {
	script := renderedWorkerScript(t, TemporalComposeLocalWith(ComposeOptions{AWSDir: "/x/.aws"}))
	dummy := "AWS_ACCESS_KEY_ID=DUMMY_FOR_DYNAMODB_LOCAL_ONLY"
	cases := []struct {
		name      string
		env       map[string]string
		imds      string
		awsFiles  []string
		wantDummy bool
		wantInErr string
	}{
		{"no credentials at all", nil, "", nil, true, "dummy key for DynamoDB Local only"},
		{"anthropic provider, no AWS", map[string]string{"ANTHROPIC_API_KEY": "k"}, "", nil, true, ""},
		{"CLAUDE_CODE_USE_BEDROCK=0 is not bedrock", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0"}, "", nil, true, ""},
		{"IMDS without a role", nil, "token", nil, true, ""},
		{"IMDS with an empty role list", nil, "empty-role", nil, true, ""},
		{"env keys", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAREAL", "AWS_SECRET_ACCESS_KEY": "s"}, "", nil, false, ""},
		{"secret only", map[string]string{"AWS_SECRET_ACCESS_KEY": "s"}, "", nil, false, ""},
		{"session token", map[string]string{"AWS_SESSION_TOKEN": "t"}, "", nil, false, ""},
		{"AWS_PROFILE", map[string]string{"AWS_PROFILE": "dev"}, "", nil, false, ""},
		{"AWS_DEFAULT_PROFILE", map[string]string{"AWS_DEFAULT_PROFILE": "dev"}, "", nil, false, ""},
		{"Bedrock API key", map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "b"}, "", nil, false, ""},
		{"web identity", map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": "/t"}, "", nil, false, ""},
		{"container credentials", map[string]string{"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": "/v2/x"}, "", nil, false, ""},
		{"~/.aws/credentials (mounted)", nil, "", []string{"credentials"}, false, ""},
		{"~/.aws/config only (SSO)", nil, "", []string{"config"}, false, ""},
		{"instance role", nil, "role", nil, false, ""},
		{"bedrock, no credentials", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, "", nil, false, "Bedrock is selected but the worker has no AWS credentials"},
		{"CLAUDE_PROVIDER=bedrock, no credentials", map[string]string{"CLAUDE_PROVIDER": "bedrock"}, "", nil, false, "Bedrock is selected"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, errOut := runWorkerScript(t, script, c.env, c.imds, c.awsFiles...)
			if !strings.Contains(out, "ARGS=-m investigate_worker") {
				t.Fatalf("worker not started: %q", out)
			}
			if got := strings.Contains(out, dummy); got != c.wantDummy {
				t.Errorf("dummy set = %v, want %v\nenv:\n%s", got, c.wantDummy, out)
			}
			if !c.wantDummy && strings.Contains(out, "DUMMY") {
				t.Errorf("a dummy value leaked:\n%s", out)
			}
			if v := c.env["AWS_ACCESS_KEY_ID"]; v != "" && !strings.Contains(out, "AWS_ACCESS_KEY_ID="+v) {
				t.Errorf("real key was changed:\n%s", out)
			}
			if c.wantInErr != "" && !strings.Contains(errOut, c.wantInErr) {
				t.Errorf("stderr %q does not say %q", errOut, c.wantInErr)
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// oldInstall makes an install dir with the compose file main 6b6855b wrote,
// plus an arch-hub mount and an extra user service.
func oldInstall(t *testing.T) (installDir, composePath string) {
	t.Helper()
	installDir = t.TempDir()
	old := readFile(t, "testdata/compose-main-6b6855b.yml")
	old = strings.Replace(old, "      - config-data:/data\n\n  ui:", "      - config-data:/data\n      - /home/u/.reposwarm/arch-hub:/data/arch-hub\n\n  ui:", 1)
	old = strings.Replace(old, "volumes:\n  temporal-data:", "  extra:\n    image: example/extra\n    ports:\n      - 9999:9999\n      - \"0.0.0.0:9998:9998\"\n\nvolumes:\n  temporal-data:", 1)
	composePath = filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	writeFile(t, composePath, old)
	return installDir, composePath
}

func TestSecureExistingCompose_UpgradesAnOldInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFile(t, filepath.Join(home, ".aws", "config"), "[profile dev]\n")
	installDir, composePath := oldInstall(t)
	dotEnv := filepath.Join(installDir, ComposeSubDir, ".env")
	writeFile(t, dotEnv, "API_BEARER_TOKEN=tok\nAPI_PORT=3000\nAWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=oldsecret\n")

	changed, err := SecureExistingCompose(installDir, "")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got := readFile(t, composePath)
	ports := composePorts(t, got)
	for _, svc := range internalServices {
		for _, e := range ports[svc] {
			if !strings.HasPrefix(e, "127.0.0.1:") {
				t.Errorf("%s: %q", svc, e)
			}
		}
	}
	if ports["api"][0] != "127.0.0.1:${API_PORT:-3000}:3000" || ports["ui"][0] != "127.0.0.1:${UI_PORT:-3001}:3000" {
		t.Errorf("api/ui ports = %v %v", ports["api"], ports["ui"])
	}
	if strings.Join(ports["extra"], ",") != "127.0.0.1:9999:9999,0.0.0.0:9998:9998" {
		t.Errorf("extra service ports = %v (unbound one gets 127.0.0.1, a user's own host IP is kept)", ports["extra"])
	}
	if strings.Contains(got, "fake") {
		t.Error("fake keys left")
	}
	worker := serviceBlock(got, "worker")
	if strings.Count(worker, "    command:") != 1 || !strings.Contains(worker, "exec python -m investigate_worker") {
		t.Errorf("worker start command missing:\n%s", worker)
	}
	for _, want := range []string{"/home/u/.reposwarm/arch-hub:/data/arch-hub", filepath.Join(home, ".aws") + ":/home/app/.aws:ro", "config-data:/data"} {
		if !strings.Contains(worker, "      - "+want+"\n") {
			t.Errorf("worker volume %q missing:\n%s", want, worker)
		}
	}
	// The old .env keys reached the containers; they now live in worker.env.
	we := readFile(t, filepath.Join(installDir, ComposeSubDir, "worker.env"))
	if !strings.Contains(we, "AWS_ACCESS_KEY_ID=AKIAOLD\n") || !strings.Contains(we, "AWS_SECRET_ACCESS_KEY=oldsecret\n") {
		t.Errorf("worker.env = %q", we)
	}
	if e := readFile(t, dotEnv); strings.Contains(e, "AWS_") || !strings.Contains(e, "API_BEARER_TOKEN=tok") {
		t.Errorf(".env = %q", e)
	}
	// The worker script in the upgraded file behaves like a fresh one.
	if renderedWorkerScript(t, got) != workerDummyAWSScript {
		t.Error("upgraded worker script differs from the generated one")
	}

	// Idempotent.
	again, err := SecureExistingCompose(installDir, "")
	if err != nil || again {
		t.Errorf("second run changed=%v err=%v", again, err)
	}
	if readFile(t, composePath) != got {
		t.Error("second run rewrote the file")
	}
}

func TestSecureExistingCompose_FollowsBindAddress(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installDir, composePath := oldInstall(t)
	for _, c := range []struct{ bind, host string }{{"0.0.0.0", "0.0.0.0"}, {"::1", "[::1]"}, {"127.0.0.1", "127.0.0.1"}} {
		if _, err := SecureExistingCompose(installDir, c.bind); err != nil {
			t.Fatal(err)
		}
		ports := composePorts(t, readFile(t, composePath))
		if ports["api"][0] != c.host+":${API_PORT:-3000}:3000" || ports["ui"][0] != c.host+":${UI_PORT:-3001}:3000" {
			t.Errorf("bind %s: api/ui = %v %v", c.bind, ports["api"], ports["ui"])
		}
		if ports["temporal-ui"][0] != "127.0.0.1:8233:8080" {
			t.Errorf("bind %s moved temporal-ui: %v", c.bind, ports["temporal-ui"])
		}
	}
	before := readFile(t, composePath)
	for _, bad := range []string{"localhost", "junk", "192.168.1.5", "::"} {
		if _, err := SecureExistingCompose(installDir, bad); err == nil {
			t.Errorf("bindAddress %q accepted", bad)
		}
	}
	if readFile(t, composePath) != before {
		t.Error("a refused bindAddress changed the file")
	}
}

func TestSecureExistingCompose_KeepsSavedWorkerIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installDir, _ := oldInstall(t)
	dir := filepath.Join(installDir, ComposeSubDir)
	writeFile(t, filepath.Join(dir, ".env"), "AWS_ACCESS_KEY_ID=AKIASHELL\nAWS_SECRET_ACCESS_KEY=s\n")
	writeFile(t, filepath.Join(dir, "worker.env"), "AWS_PROFILE=dev\nCLAUDE_CODE_USE_BEDROCK=1\n")
	if _, err := SecureExistingCompose(installDir, ""); err != nil {
		t.Fatal(err)
	}
	if we := readFile(t, filepath.Join(dir, "worker.env")); we != "AWS_PROFILE=dev\nCLAUDE_CODE_USE_BEDROCK=1\n" {
		t.Errorf("worker.env changed: %q", we)
	}
}

func TestMergeHostAWSIntoWorkerEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		name, existing string
		shell          map[string]string
		want           string // "" = file not written
	}{
		{"no shell creds", "", nil, ""},
		{"key pair + token", "", map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "s", "AWS_SESSION_TOKEN": "t"}, "AWS_ACCESS_KEY_ID=AKIA1\nAWS_SECRET_ACCESS_KEY=s\nAWS_SESSION_TOKEN=t\n"},
		{"key without secret is ignored", "", map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1"}, ""},
		{"profile", "X=1\n", map[string]string{"AWS_PROFILE": "dev"}, "AWS_PROFILE=dev\nX=1\n"},
		{"keys beat profile", "", map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "s", "AWS_PROFILE": "dev"}, "AWS_ACCESS_KEY_ID=AKIA1\nAWS_SECRET_ACCESS_KEY=s\n"},
		{"saved profile wins", "AWS_PROFILE=saved\n", map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "s"}, "AWS_PROFILE=saved\n"},
		{"saved bedrock key wins", "AWS_BEARER_TOKEN_BEDROCK=b\n", map[string]string{"AWS_PROFILE": "dev"}, "AWS_BEARER_TOKEN_BEDROCK=b\n"},
		{"line break refused", "", map[string]string{"AWS_PROFILE": "dev\nCLAUDE_PROVIDER=x"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "worker.env")
			if c.existing != "" {
				writeFile(t, p, c.existing)
			}
			if err := mergeHostAWSIntoWorkerEnv(p, env(c.shell)); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(p)
			switch {
			case c.want == "" && c.existing == "":
				if err == nil {
					t.Errorf("file written: %q", got)
				}
			case c.want == "":
				if string(got) != c.existing {
					t.Errorf("file = %q, want unchanged", got)
				}
			default:
				if string(got) != c.want {
					t.Errorf("file = %q, want %q", got, c.want)
				}
				if fi, _ := os.Stat(p); fi.Mode().Perm() != 0600 {
					t.Errorf("mode %v", fi.Mode().Perm())
				}
			}
		})
	}
}

func TestCheckPort(t *testing.T) {
	for _, ok := range []string{"1", "3000", "65535"} {
		if checkPort(ok) != nil {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "0", "65536", "03000", "3000 ", "0.0.0.0:3000", "3000:3000", "-1", "abc"} {
		if checkPort(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSetupSourcesHaveNoFakeKeys(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	sort.Strings(files)
	re := regexp.MustCompile(`AWS_(ACCESS_KEY_ID|SECRET_ACCESS_KEY)=(local|fake)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if re.MatchString(readFile(t, f)) {
			t.Errorf("%s writes a fake AWS key", f)
		}
	}
}

// Compose interpolates every single $ in the file, so each $ in the worker
// script must be written as $$ or the script would run with values blanked.
func TestCompose_WorkerScriptDollarsEscaped(t *testing.T) {
	for _, compose := range []string{TemporalComposeLocal(), strings.Join(workerCommandBlock(), "\n")} {
		n := 0
		for _, l := range strings.Split(compose[strings.Index(compose, "      - |"):], "\n") {
			if !strings.HasPrefix(l, "        ") {
				continue
			}
			n++
			if strings.Contains(strings.ReplaceAll(l, "$$", ""), "$") {
				t.Errorf("unescaped $ in worker script line %q", l)
			}
		}
		if n < 10 || !strings.Contains(compose, "$${AWS_ACCESS_KEY_ID:-}") {
			t.Errorf("worker script not found or not escaped (%d lines)", n)
		}
	}
}

type recPrinter struct{ warnings []string }

func (p *recPrinter) Section(string)        {}
func (p *recPrinter) Info(string)           {}
func (p *recPrinter) Success(string)        {}
func (p *recPrinter) Warning(m string)      { p.warnings = append(p.warnings, m) }
func (p *recPrinter) Error(string)          {}
func (p *recPrinter) Printf(string, ...any) {}

func TestWriteLocalStackFiles_FreshInstall(t *testing.T) {
	cfg := &Config{APIPort: "3000", UIPort: "3001"}
	secretish := []string{"AKIAREALKEY", "realsecret", "sessiontok", "sk-ant-x", "ghp_x"}
	cases := []struct {
		name        string
		shell       map[string]string
		awsDir      bool
		wantWorker  string // "" = no worker.env
		wantNoCreds bool
	}{
		{"real env keys", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAREALKEY", "AWS_SECRET_ACCESS_KEY": "realsecret", "AWS_SESSION_TOKEN": "sessiontok", "AWS_REGION": "eu-west-1", "ANTHROPIC_API_KEY": "sk-ant-x", "GITHUB_TOKEN": "ghp_x"}, false,
			"AWS_ACCESS_KEY_ID=AKIAREALKEY\nAWS_SECRET_ACCESS_KEY=realsecret\nAWS_SESSION_TOKEN=sessiontok\n", false},
		{"AWS_PROFILE", map[string]string{"AWS_PROFILE": "dev"}, true, "AWS_PROFILE=dev\n", false},
		{"~/.aws only (SSO / default profile)", nil, true, "", false},
		{"no credentials", map[string]string{"ANTHROPIC_API_KEY": "sk-ant-x"}, false, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			awsDir := ""
			if c.awsDir {
				awsDir = filepath.Join(dir, "home", ".aws")
				writeFile(t, filepath.Join(awsDir, "config"), "[default]\n")
			}
			tdir := filepath.Join(dir, ComposeSubDir)
			_ = os.MkdirAll(tdir, 0755)
			p := &recPrinter{}
			log := NewInstallLog(dir)
			defer log.Close()
			err := writeLocalStackFiles(tdir, "127.0.0.1", cfg, "tok123", func(k string) string { return c.shell[k] }, awsDir, p, log)
			if err != nil {
				t.Fatal(err)
			}
			compose := readFile(t, filepath.Join(tdir, "docker-compose.yml"))
			if (awsDir != "") != strings.Contains(compose, awsDir+":/home/app/.aws:ro") {
				t.Errorf("~/.aws mount present = %v, want %v", !c.awsDir, c.awsDir)
			}
			dotEnv := readFile(t, filepath.Join(tdir, ".env"))
			for _, s := range secretish {
				if strings.Contains(dotEnv, s) {
					t.Errorf(".env holds a credential %q:\n%s", s, dotEnv)
				}
			}
			if !strings.Contains(dotEnv, "API_BEARER_TOKEN=tok123\n") {
				t.Errorf(".env = %q", dotEnv)
			}
			if c.shell["AWS_REGION"] != "" && !strings.Contains(dotEnv, "AWS_REGION=eu-west-1\n") {
				t.Errorf("region not passed: %q", dotEnv)
			}
			we, err := os.ReadFile(filepath.Join(tdir, "worker.env"))
			if c.wantWorker == "" {
				if err == nil {
					t.Errorf("worker.env written: %q", we)
				}
			} else if string(we) != c.wantWorker {
				t.Errorf("worker.env = %q, want %q", we, c.wantWorker)
			}
			if strings.Contains(string(we)+dotEnv, "DUMMY") {
				t.Error("a dummy key was written to a file")
			}
			warned := false
			for _, w := range p.warnings {
				warned = warned || strings.Contains(w, "No AWS credentials found")
			}
			if warned != c.wantNoCreds {
				t.Errorf("no-credentials warning = %v, want %v (%v)", warned, c.wantNoCreds, p.warnings)
			}
		})
	}
}

func TestCheckStackSettings(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want string
	}{
		{Config{APIPort: "3000", UIPort: "3001"}, "127.0.0.1"},
		{Config{APIPort: "3000", UIPort: "3001", BindAddress: "0.0.0.0"}, "0.0.0.0"},
		{Config{APIPort: "3000", UIPort: "3001", BindAddress: "::1"}, "::1"},
	} {
		got, err := checkStackSettings(&c.cfg)
		if err != nil || got != c.want {
			t.Errorf("%+v: %q %v", c.cfg, got, err)
		}
	}
	for _, bad := range []Config{
		{APIPort: "3000", UIPort: "3001", BindAddress: "localhost"},
		{APIPort: "3000", UIPort: "3001", BindAddress: "junk"},
		{APIPort: "0.0.0.0:3000", UIPort: "3001"},
		{APIPort: "3000", UIPort: ""},
	} {
		if _, err := checkStackSettings(&bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
