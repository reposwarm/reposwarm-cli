package bootstrap

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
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

func mainCompose(t *testing.T) string { return readFile(t, "testdata/compose-main-6b6855b.yml") }

// install makes an install dir with the given compose file (and optional
// .env / worker.env) and a fresh HOME (with ~/.aws/config when aws is set).
func install(t *testing.T, compose string, aws bool, files map[string]string) (installDir string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if aws {
		writeFile(t, filepath.Join(home, ".aws", "config"), "[profile dev]\nregion = us-east-1\nsso_session = dev\n")
	}
	installDir = t.TempDir()
	writeFile(t, filepath.Join(installDir, ComposeSubDir, "docker-compose.yml"), compose)
	for name, body := range files {
		writeFile(t, filepath.Join(installDir, ComposeSubDir, name), body)
	}
	return installDir
}

func composeFile(dir string) string { return filepath.Join(dir, ComposeSubDir, "docker-compose.yml") }

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	es, _ := os.ReadDir(filepath.Join(dir, ComposeSubDir))
	for _, e := range es {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// decoded checks a compose text by YAML: every port has a host IP that is
// loopback, or bind for api/ui, or listed in allowOpen ("svc|entry").
func checkDecoded(t *testing.T, text, bind string, allowOpen ...string) map[string]map[string]any {
	t.Helper()
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, text)
	}
	allowed := map[string]bool{}
	for _, a := range allowOpen {
		allowed[a] = true
	}
	for name, svc := range doc.Services {
		for _, e := range portEntries(svc["ports"]) {
			ok := isLoopback(e.ip) || ((name == "api" || name == "ui") && e.ip == bind) || allowed[name+"|"+e.text]
			if !ok {
				t.Errorf("%s: port %q has host %q", name, e.text, e.ip)
			}
		}
		if env, ok := svc["environment"]; ok && isFakeKey(strings.Join(strings.Fields(strings.Trim(strings.ReplaceAll(strings.ReplaceAll(fmtAny(env), "[", " "), "]", " "), " ")), " ")) {
			t.Errorf("%s: fake key left", name)
		}
	}
	var cmd []string
	for _, c := range doc.Services["worker"]["command"].([]any) {
		cmd = append(cmd, c.(string))
	}
	if !equalStrings(cmd, workerCommand()) {
		t.Errorf("worker command = %q", cmd)
	}
	return doc.Services
}

// mixedIndent doubles the indent of the worker service only, so the file
// mixes 2- and 4-space blocks.
func mixedIndent(s string) string {
	i := strings.Index(s, "  worker:\n")
	j := strings.Index(s, "\n  ui:\n")
	if i < 0 || j < i {
		return s
	}
	body := s[i+len("  worker:\n") : j+1]
	body = indentTo4(body)
	return s[:i+len("  worker:\n")] + body + s[j+1:]
}

func indentTo4(s string) string {
	s = strings.ReplaceAll(s, "      - path: ./worker.env\n        required: false\n", "      - {path: ./worker.env, required: false}\n")
	re := regexp.MustCompile(`(?m)^( +)`)
	return re.ReplaceAllStringFunc(s, func(m string) string { return m + m })
}

// The tester's variants, each upgraded twice.
func TestSecureExistingCompose_Variants(t *testing.T) {
	main := mainCompose(t)
	withExtras := strings.Replace(main, "volumes:\n  temporal-data:", `  # a user service
  extra:
    image: example/extra
    ports:
      - "9000:3000"   # trailing comment
      - '9002:9002'
      - 9001:9001
      - "9100-9105:9100-9105"
      - "9200"
      - 9201
      - "9300:9300/udp"
      - target: 80
        published: "8080"
        protocol: tcp
    environment:
      - FOO=bar # comment
  flowlist:
    image: example/flow
    ports: ["9090:9090", '9091:9091']

volumes:
  temporal-data:`, 1)
	anchors := `x-common: &common
  restart: on-failure
  ports:
    - "7000:7000"

name: reposwarm
services:
  postgres:
    <<: *common
    image: postgres:16-alpine
  api:
    image: ghcr.io/reposwarm/api:latest
    ports:
      - "${API_PORT:-3000}:3000"
    environment:
      - AWS_ACCESS_KEY_ID=${AWS_ACCESS_KEY_ID:-fakeAccessKey}
      - AWS_SECRET_ACCESS_KEY=${AWS_SECRET_ACCESS_KEY:-fakeSecretKey}
  worker:
    image: ghcr.io/reposwarm/worker:latest
    network_mode: host
    environment:
      - AWS_ACCESS_KEY_ID=${AWS_ACCESS_KEY_ID:-fakeAccessKey}
      - AWS_SECRET_ACCESS_KEY=${AWS_SECRET_ACCESS_KEY:-fakeSecretKey}
`
	variants := map[string]string{
		"main 6b6855b":    main,
		"CRLF":            strings.ReplaceAll(main, "\n", "\r\n"),
		"4-space indent":  indentTo4(main),
		"4-space + CRLF":  strings.ReplaceAll(indentTo4(main), "\n", "\r\n"),
		"comments":        strings.ReplaceAll(strings.Replace(main, "services:\n", "# top comment\nservices:\n  # services comment\n", 1), "    ports:\n", "    ports: # ports\n"),
		"extra services":  withExtras,
		"anchors + merge": anchors,
		"no final EOL":    strings.TrimRight(main, "\n"),
		"mixed indent":    mixedIndent(main),
		"indentless seqs": regexp.MustCompile(`(?m)^(    (?:ports|volumes|environment):\n)((?:      - .*\n)+)`).ReplaceAllStringFunc(main, func(m string) string { return strings.ReplaceAll(m, "\n      - ", "\n    - ") }),
	}
	if variants["mixed indent"] == main || variants["indentless seqs"] == main {
		t.Fatal("variant fixture did not apply")
	}
	for name, compose := range variants {
		for _, aws := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " + ~/.aws", false: ""}[aws], func(t *testing.T) {
				dir := install(t, compose, aws, nil)
				rep, err := SecureExistingCompose(dir, "", "")
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				if !rep.Changed || len(rep.Backups) != 1 {
					t.Fatalf("changed=%v backups=%v", rep.Changed, rep.Backups)
				}
				if readFile(t, rep.Backups[0]) != compose {
					t.Error("backup is not the original")
				}
				got := readFile(t, composeFile(dir))
				svcs := checkDecoded(t, got, "127.0.0.1")
				if strings.Contains(got, "fakeAccessKey") || strings.Contains(got, "fakeSecretKey") {
					t.Error("fake key left")
				}
				if strings.Contains(compose, "\r\n") != strings.Contains(got, "\r\n") || (strings.Contains(compose, "\r\n") && strings.Count(got, "\n") != strings.Count(got, "\r\n")) {
					t.Error("line ends changed or mixed")
				}
				// The user's own lines are still there.
				for _, keep := range []string{"# top comment", "# trailing comment", "FOO=bar # comment", "x-common: &common", "<<: *common", "# ports"} {
					if strings.Contains(compose, keep) && !strings.Contains(got, keep) {
						t.Errorf("lost %q", keep)
					}
				}
				if name == "extra services" {
					want := map[string]bool{`127.0.0.1:9000:3000`: true, `127.0.0.1:9002:9002`: true, `127.0.0.1:9001:9001`: true,
						`127.0.0.1:9100-9105:9100-9105`: true, `127.0.0.1::9200`: true, `127.0.0.1::9201`: true, `127.0.0.1:9300:9300/udp`: true}
					for _, e := range portEntries(svcs["extra"]["ports"]) {
						if !want[e.text] && !strings.Contains(e.text, "host_ip:127.0.0.1") {
							t.Errorf("extra port %q", e.text)
						}
					}
					if !strings.Contains(got, `'127.0.0.1:9002:9002'`) || !strings.Contains(got, `"127.0.0.1:9000:3000"   # trailing comment`) {
						t.Error("quote style or comment not kept")
					}
				}
				hasMount := strings.Contains(got, "target: /home/app/.aws")
				if hasMount != aws || rep.AWSMounted != aws {
					t.Errorf("mount = %v (report %v), want %v", hasMount, rep.AWSMounted, aws)
				}
				// Twice changes nothing.
				rep2, err := SecureExistingCompose(dir, "", "")
				if err != nil || rep2.Changed || len(rep2.Written) != 0 || len(rep2.Backups) != 0 {
					t.Fatalf("second run: %+v %v", rep2, err)
				}
				if readFile(t, composeFile(dir)) != got {
					t.Error("second run changed the file")
				}
			})
		}
	}
}

func TestSecureExistingCompose_RefusesAndChangesNothing(t *testing.T) {
	main := mainCompose(t)
	cases := map[string]string{
		"not YAML":               "services: [\n  : x\n\t- bad",
		"no services":            "name: x\n",
		"no worker":              strings.Replace(main, "  worker:\n", "  notworker:\n", 1),
		"worker has own command": strings.Replace(main, "  worker:\n    image: ghcr.io/reposwarm/worker:latest\n", "  worker:\n    image: ghcr.io/reposwarm/worker:latest\n    command: [\"python\", \"-m\", \"other\"]\n", 1),
		"flow long-syntax port":  strings.Replace(main, "      - \"8000:8000\"\n", "      - {target: 8000, published: 8000}\n", 1),
		"flow worker":            "services:\n  worker: {image: w}\n",
		"fake key in flow env":   strings.Replace(main, "  ui:\n", "  extra:\n    image: e\n    environment: [\"AWS_ACCESS_KEY_ID=${AWS_ACCESS_KEY_ID:-fakeAccessKey}\"]\n\n  ui:\n", 1),
	}
	for name, compose := range cases {
		t.Run(name, func(t *testing.T) {
			dir := install(t, compose, true, map[string]string{".env": "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=s\n"})
			before := listDir(t, dir)
			rep, err := SecureExistingCompose(dir, "", "")
			if err == nil {
				t.Fatalf("accepted: %+v\n%s", rep, readFile(t, composeFile(dir)))
			}
			if readFile(t, composeFile(dir)) != compose {
				t.Error("file changed")
			}
			if after := listDir(t, dir); strings.Join(after, ",") != strings.Join(before, ",") {
				t.Errorf("files %v -> %v", before, after)
			}
			if !strings.Contains(readFile(t, filepath.Join(dir, ComposeSubDir, ".env")), "AKIAOLD") {
				t.Error(".env changed")
			}
		})
	}
	// An unfixable entry is named in the error.
	dir := install(t, cases["flow long-syntax port"], false, nil)
	_, err := SecureExistingCompose(dir, "", "")
	if err == nil || !strings.Contains(err.Error(), "dynamodb-local") {
		t.Errorf("error does not name the open entry: %v", err)
	}
}

func TestSecureExistingCompose_UserExplicitAddressKept(t *testing.T) {
	compose := strings.Replace(mainCompose(t), `      - "5432:5432"`, `      - "0.0.0.0:5432:5432"`, 1)
	dir := install(t, compose, false, nil)
	rep, err := SecureExistingCompose(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := readFile(t, composeFile(dir))
	checkDecoded(t, got, "127.0.0.1", "postgres|0.0.0.0:5432:5432")
	if !strings.Contains(got, `"0.0.0.0:5432:5432"`) {
		t.Error("user's explicit address changed")
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "postgres: 0.0.0.0:5432:5432 is on 0.0.0.0, which you set yourself") {
		t.Errorf("no warning: %v", rep.Warnings)
	}
}

func TestSecureExistingCompose_FollowsBindAddress(t *testing.T) {
	dir := install(t, mainCompose(t), false, nil)
	for _, c := range []struct{ bind, host string }{{"0.0.0.0", "0.0.0.0"}, {"::1", "[::1]"}, {"127.0.0.1", "127.0.0.1"}, {"", "127.0.0.1"}} {
		rep, err := SecureExistingCompose(dir, c.bind, "")
		if err != nil {
			t.Fatal(err)
		}
		got := readFile(t, composeFile(dir))
		ports := composePorts(t, got)
		if ports["api"][0] != c.host+":${API_PORT:-3000}:3000" || ports["ui"][0] != c.host+":${UI_PORT:-3001}:3000" || ports["temporal-ui"][0] != "127.0.0.1:8233:8080" {
			t.Errorf("bind %q: %v", c.bind, ports)
		}
		if c.bind == "0.0.0.0" && !strings.Contains(strings.Join(rep.Warnings, "\n"), "open on all interfaces") {
			t.Errorf("no warning for 0.0.0.0: %v", rep.Warnings)
		}
	}
	before := readFile(t, composeFile(dir))
	for _, bad := range []string{"localhost", "junk", "192.168.1.5", "::"} {
		if _, err := SecureExistingCompose(dir, bad, ""); err == nil {
			t.Errorf("bindAddress %q accepted", bad)
		}
	}
	if readFile(t, composeFile(dir)) != before {
		t.Error("a refused bindAddress changed the file")
	}
}

func TestSecureExistingCompose_DotEnvKeys(t *testing.T) {
	cases := []struct {
		name, dotEnv, workerEnv string
		wantDotEnv, wantWorker  string
		wantNote                string
	}{
		{"moved when worker.env names nobody",
			"API_BEARER_TOKEN=tok\n# keep\nAWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n",
			"# my notes\nARCH_HUB_MODE=local\n\nGITHUB_TOKEN=g\n",
			"API_BEARER_TOKEN=tok\n# keep\n",
			"# my notes\nARCH_HUB_MODE=local\n\nGITHUB_TOKEN=g\nAWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "Moved"},
		{"kept when worker.env names a profile",
			"AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "AWS_PROFILE=dev\n",
			"AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "AWS_PROFILE=dev\n", "Choose one"},
		{"kept when worker.env has a Bedrock API key",
			"AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "AWS_BEARER_TOKEN_BEDROCK=b\n",
			"AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "AWS_BEARER_TOKEN_BEDROCK=b\n", "Choose one"},
		{"incomplete pair kept",
			"AWS_ACCESS_KEY_ID=AKIAOLD\n", "",
			"AWS_ACCESS_KEY_ID=AKIAOLD\n", "", "Choose one"},
		{"CRLF .env",
			"API_BEARER_TOKEN=tok\r\nAWS_ACCESS_KEY_ID=AKIAOLD\r\nAWS_SECRET_ACCESS_KEY=old\r\n", "",
			"API_BEARER_TOKEN=tok\r\n", "AWS_ACCESS_KEY_ID=AKIAOLD\nAWS_SECRET_ACCESS_KEY=old\n", "Moved"},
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
			if got := readFile(t, filepath.Join(dir, ComposeSubDir, ".env")); got != c.wantDotEnv {
				t.Errorf(".env = %q, want %q", got, c.wantDotEnv)
			}
			we, _ := os.ReadFile(filepath.Join(dir, ComposeSubDir, "worker.env"))
			if string(we) != c.wantWorker {
				t.Errorf("worker.env = %q, want %q", we, c.wantWorker)
			}
			if !strings.Contains(strings.Join(rep.Notes, "\n"), c.wantNote) {
				t.Errorf("notes %v lack %q", rep.Notes, c.wantNote)
			}
			for _, n := range append(rep.Notes, rep.Warnings...) {
				if strings.Contains(n, "AKIAOLD") || strings.Contains(n, "=old") {
					t.Errorf("a secret reached the output: %q", n)
				}
			}
			// Every changed file was backed up first.
			for _, w := range rep.Written {
				found := false
				for _, b := range rep.Backups {
					found = found || strings.HasPrefix(b, w+".bak.")
				}
				if _, err := os.Stat(w + ".bak"); err == nil {
					t.Error("unexpected .bak")
				}
				if !found && filepath.Base(w) != "worker.env" || (!found && c.workerEnv != "") {
					t.Errorf("%s written without a backup (%v)", w, rep.Backups)
				}
			}
			if fi, _ := os.Stat(filepath.Join(dir, ComposeSubDir, ".env")); fi.Mode().Perm() != 0o600 {
				t.Errorf(".env mode %v", fi.Mode().Perm())
			}
		})
	}
}

func TestSecureExistingCompose_AWSMountOnlyWhenNeeded(t *testing.T) {
	cases := []struct {
		name, workerEnv, mode string
		awsDir                bool
		want                  bool
	}{
		{"no worker identity, ~/.aws has a profile", "", "", true, true},
		{"AWS_PROFILE in worker.env", "AWS_PROFILE=dev\n", "", true, true},
		{"key pair in worker.env", "AWS_ACCESS_KEY_ID=AKIA1\nAWS_SECRET_ACCESS_KEY=s\n", "", true, false},
		{"Bedrock API key in worker.env", "AWS_BEARER_TOKEN_BEDROCK=b\n", "", true, false},
		{"no ~/.aws", "AWS_PROFILE=dev\n", "", false, false},
		{"opt-out", "AWS_PROFILE=dev\n", "off", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{}
			if c.workerEnv != "" {
				files["worker.env"] = c.workerEnv
			}
			dir := install(t, mainCompose(t), c.awsDir, files)
			rep, err := SecureExistingCompose(dir, "", c.mode)
			if err != nil {
				t.Fatal(err)
			}
			got := readFile(t, composeFile(dir))
			if has := strings.Contains(got, "target: /home/app/.aws"); has != c.want || rep.AWSMounted != c.want {
				t.Errorf("mounted = %v / %v, want %v", has, rep.AWSMounted, c.want)
			}
			// A mount that is no longer needed is removed on the next run.
			if c.want {
				writeFile(t, filepath.Join(dir, ComposeSubDir, "worker.env"), "AWS_ACCESS_KEY_ID=AKIA1\nAWS_SECRET_ACCESS_KEY=s\n")
				if _, err := SecureExistingCompose(dir, "", c.mode); err != nil {
					t.Fatal(err)
				}
				after := readFile(t, composeFile(dir))
				if strings.Contains(after, "/home/app/.aws") {
					t.Error("unneeded mount kept")
				}
				checkDecoded(t, after, "127.0.0.1")
			}
		})
	}
}

func TestSecureExistingCompose_HomePathsAreSafe(t *testing.T) {
	for _, home := range []string{"a:b", "x$HOME", "c #d", "sp ace", `q"uote`} {
		t.Run(home, func(t *testing.T) {
			h := filepath.Join(t.TempDir(), home)
			writeFile(t, filepath.Join(h, ".aws", "config"), "[default]\nsso_session = s\n")
			t.Setenv("HOME", h)
			dir := t.TempDir()
			writeFile(t, composeFile(dir), mainCompose(t))
			rep, err := SecureExistingCompose(dir, "", "")
			if err != nil {
				t.Fatal(err)
			}
			got := readFile(t, composeFile(dir))
			svcs := checkDecoded(t, got, "127.0.0.1")
			if strings.Contains(home, `"`) {
				if rep.AWSMounted || !strings.Contains(strings.Join(rep.Warnings, "\n"), "not mounting") {
					t.Errorf("quote path mounted: %+v", rep)
				}
				return
			}
			var src string
			for _, v := range svcs["worker"]["volumes"].([]any) {
				if m, ok := v.(map[string]any); ok && m["target"] == "/home/app/.aws" {
					src = strings.ReplaceAll(m["source"].(string), "$$", "$")
				}
			}
			if src != filepath.Join(h, ".aws") {
				t.Errorf("source %q, want %q", src, filepath.Join(h, ".aws"))
			}
		})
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
		{"profile appended, comments kept", "# mine\nX=1\n\nB=2\n", map[string]string{"AWS_PROFILE": "dev"}, "# mine\nX=1\n\nB=2\nAWS_PROFILE=dev\n"},
		{"keys beat profile", "", map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "s", "AWS_PROFILE": "dev"}, "AWS_ACCESS_KEY_ID=AKIA1\nAWS_SECRET_ACCESS_KEY=s\n"},
		{"saved profile wins", "AWS_PROFILE=saved\n", map[string]string{"AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "s"}, "AWS_PROFILE=saved\n"},
		{"saved bedrock key wins", "AWS_BEARER_TOKEN_BEDROCK=b\n", map[string]string{"AWS_PROFILE": "dev"}, "AWS_BEARER_TOKEN_BEDROCK=b\n"},
		{"commented-out key does not count", "# AWS_PROFILE=old\n", map[string]string{"AWS_PROFILE": "dev"}, "# AWS_PROFILE=old\nAWS_PROFILE=dev\n"},
		{"CRLF file stays CRLF", "X=1\r\n", map[string]string{"AWS_PROFILE": "dev"}, "X=1\r\nAWS_PROFILE=dev\r\n"},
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
				if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
					t.Errorf("mode %v", fi.Mode().Perm())
				}
			}
		})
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
	secretish := []string{"AKIAREALKEY", "realsecret", "sessiontok", "sk-ant-x", "ghp_x"}
	cases := []struct {
		name        string
		shell       map[string]string
		awsDir      bool
		mode        string
		wantWorker  string // "" = no worker.env
		wantMount   bool
		wantNoCreds bool
	}{
		{"real env keys (+ ~/.aws: not needed)", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAREALKEY", "AWS_SECRET_ACCESS_KEY": "realsecret", "AWS_SESSION_TOKEN": "sessiontok", "AWS_REGION": "eu-west-1", "ANTHROPIC_API_KEY": "sk-ant-x", "GITHUB_TOKEN": "ghp_x"}, true, "",
			"AWS_ACCESS_KEY_ID=AKIAREALKEY\nAWS_SECRET_ACCESS_KEY=realsecret\nAWS_SESSION_TOKEN=sessiontok\n", false, false},
		{"AWS_PROFILE", map[string]string{"AWS_PROFILE": "dev"}, true, "", "AWS_PROFILE=dev\n", true, false},
		{"AWS_PROFILE, opt-out", map[string]string{"AWS_PROFILE": "dev"}, true, "off", "AWS_PROFILE=dev\n", false, false},
		{"~/.aws only (SSO / default profile)", nil, true, "", "", true, false},
		{"no credentials", map[string]string{"ANTHROPIC_API_KEY": "sk-ant-x"}, false, "", "", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			awsDir := ""
			if c.awsDir {
				awsDir = filepath.Join(dir, "home", ".aws")
				writeFile(t, filepath.Join(awsDir, "config"), "[default]\nsso_session = s\n")
			}
			tdir := filepath.Join(dir, ComposeSubDir)
			_ = os.MkdirAll(tdir, 0o755)
			p := &recPrinter{}
			log := NewInstallLog(dir)
			defer log.Close()
			err := writeLocalStackFiles(tdir, "127.0.0.1", &Config{APIPort: "3000", UIPort: "3001", MountAWSDir: c.mode}, "tok123", func(k string) string { return c.shell[k] }, awsDir, p, log, &LocalSetupResult{})
			if err != nil {
				t.Fatal(err)
			}
			compose := readFile(t, filepath.Join(tdir, "docker-compose.yml"))
			checkDecoded(t, compose, "127.0.0.1")
			if has := strings.Contains(compose, "/home/app/.aws"); has != c.wantMount {
				t.Errorf("mount = %v, want %v", has, c.wantMount)
			}
			notice := strings.Contains(strings.Join(p.warnings, "\n"), "can read every profile")
			if notice != c.wantMount {
				t.Errorf("mount notice = %v, want %v", notice, c.wantMount)
			}
			dotEnv := readFile(t, filepath.Join(tdir, ".env"))
			for _, s := range secretish {
				if strings.Contains(dotEnv, s) {
					t.Errorf(".env holds a credential %q", s)
				}
			}
			if !strings.Contains(dotEnv, "API_BEARER_TOKEN=tok123\n") {
				t.Errorf(".env = %q", dotEnv)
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
			warned := strings.Contains(strings.Join(p.warnings, "\n"), "No AWS credentials found")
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

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := writeFileAtomic(p, []byte("a"), 0o640); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if names := listNames(dir); len(names) != 1 {
		t.Errorf("temp file left: %v", names)
	}
	if err := writeFileAtomic(filepath.Join(dir, "missing", "f"), []byte("a"), 0o600); err == nil {
		t.Error("write into a missing dir succeeded")
	}
}

func listNames(dir string) []string {
	var n []string
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		n = append(n, e.Name())
	}
	return n
}

func fmtAny(v any) string { b, _ := yaml.Marshal(v); return string(b) }
