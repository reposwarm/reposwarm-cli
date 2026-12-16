package bootstrap

import (
	"crypto/sha1"
	"encoding/hex"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// runWorkerScript runs the rendered start script under sh with a stub
// `python`: `-I -c` (the credential check, isolated) exits as chain says ("ok", "none",
// "hang"); `-m investigate_worker` prints the AWS_ env it got.
func runWorkerScript(t *testing.T, env map[string]string, chain string) (stdout, stderr string, took time.Duration) {
	t.Helper()
	script := renderedWorkerScript(t, TemporalComposeLocal())
	bin := t.TempDir()
	check := "exit 1"
	switch chain {
	case "ok":
		check = "exit 0"
	case "hang":
		check = "exec sleep 30"
	}
	stub := "#!/bin/sh\nif [ \"$1\" = -I ] && [ \"$2\" = -c ]; then\n  case \"$3\" in *get_frozen_credentials*) " + check + " ;; esac\n  exit 3\nfi\necho \"ARGS=$*\"\nenv | grep '^AWS_' | sort\n"
	if err := os.WriteFile(filepath.Join(bin, "python"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, se.String())
	}
	return so.String(), se.String(), time.Since(start)
}

const dummyLine = "AWS_ACCESS_KEY_ID=DUMMYFORDYNAMODBLOCALONLY"

func TestWorkerScript_DummyOnlyWhenTheChainResolvesNothing(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		chain     string
		wantDummy bool
		wantErr   string
	}{
		{"chain resolves nothing", nil, "none", true, "dummy key for DynamoDB Local only"},
		{"anthropic only", map[string]string{"ANTHROPIC_API_KEY": "k"}, "none", true, ""},
		{"CLAUDE_CODE_USE_BEDROCK=true is not bedrock (worker reads == '1')", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "true"}, "none", true, ""},
		{"CLAUDE_CODE_USE_BEDROCK=0", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0"}, "none", true, ""},
		{"profile set but unusable (expired SSO, missing credential_process)", map[string]string{"AWS_PROFILE": "dev"}, "none", true, ""},
		{"session token left over", map[string]string{"AWS_SESSION_TOKEN": "stale"}, "none", true, ""},
		{"check hangs (slow IMDS / SSO): capped, then dummy", nil, "hang", true, ""},
		{"chain resolves (keys, profile, SSO, role)", map[string]string{"AWS_PROFILE": "dev"}, "ok", false, ""},
		{"env keys", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAREAL", "AWS_SECRET_ACCESS_KEY": "s"}, "ok", false, ""},
		{"bedrock via CLAUDE_CODE_USE_BEDROCK=1, nothing resolves", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, "none", false, "Bedrock is selected but the worker found no usable AWS credentials"},
		{"bedrock via CLAUDE_PROVIDER, nothing resolves", map[string]string{"CLAUDE_PROVIDER": "bedrock"}, "none", false, "Bedrock is selected"},
		{"bedrock, chain resolves", map[string]string{"CLAUDE_PROVIDER": "bedrock"}, "ok", false, ""},
		// Bedrock API key: boto3 does not count it, so DynamoDB Local gets the dummy;
		// AnthropicBedrock sends the token as a Bearer header and never signs with env keys.
		{"bedrock API key only", map[string]string{"CLAUDE_PROVIDER": "bedrock", "CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "tok"}, "none", true, "Bedrock uses the API key in AWS_BEARER_TOKEN_BEDROCK; setting a dummy AWS key for DynamoDB Local only"},
		{"bedrock API key, provider unset", map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "tok"}, "none", true, "Bedrock uses the API key"},
		{"bedrock API key and real keys", map[string]string{"CLAUDE_PROVIDER": "bedrock", "AWS_BEARER_TOKEN_BEDROCK": "tok", "AWS_ACCESS_KEY_ID": "AKIAREAL", "AWS_SECRET_ACCESS_KEY": "s"}, "ok", false, ""},
		// A profile dropped for the dummy is named, with the cap when it timed out.
		{"slow profile: named, cap stated", map[string]string{"AWS_PROFILE": "slowvpn"}, "hang", true, "AWS profile slowvpn did not resolve"},
		// Keys the user set are never overwritten, even when they do not resolve.
		{"key pair, profile missing: profile dropped, pair kept", map[string]string{"AWS_PROFILE": "nope", "AWS_ACCESS_KEY_ID": "AKIAREAL", "AWS_SECRET_ACCESS_KEY": "s"}, "none", false, "AWS profile nope does not resolve; it is not used for this run, the key pair in worker.env is"},
		{"key id only", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAREAL"}, "none", false, "only half of an AWS key pair"},
		{"secret only", map[string]string{"AWS_SECRET_ACCESS_KEY": "s"}, "none", false, "only half of an AWS key pair"},
		{"both profiles: the one boto3 uses is named", map[string]string{"AWS_PROFILE": "good", "AWS_DEFAULT_PROFILE": "nope"}, "none", true, "AWS profile nope did not resolve"},
		{"profile name with a newline stays on one line", map[string]string{"AWS_PROFILE": "a\nreposwarm: forged"}, "none", true, "AWS profile areposwarm: forged did not resolve"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.chain == "hang" && testing.Short() {
				t.Skip("slow")
			}
			out, errOut, took := runWorkerScript(t, c.env, c.chain)
			if !strings.Contains(out, "ARGS=-m investigate_worker") {
				t.Fatalf("worker not started: %q", out)
			}
			if got := strings.Contains(out, dummyLine); got != c.wantDummy {
				t.Errorf("dummy = %v, want %v\n%s", got, c.wantDummy, out)
			}
			if !c.wantDummy && c.env["AWS_SECRET_ACCESS_KEY"] != "" && c.env["AWS_ACCESS_KEY_ID"] != "" && c.chain == "none" && strings.Contains(out, "AWS_PROFILE=") {
				t.Errorf("an unloadable profile kept next to a full key pair:\n%s", out)
			}
			if c.chain != "hang" && strings.Contains(errOut, "within 8 s") {
				t.Errorf("timeout claimed for an instant failure: %q", errOut)
			}
			if c.wantDummy && (strings.Contains(out, "AWS_PROFILE=") || strings.Contains(out, "AWS_DEFAULT_PROFILE=")) {
				t.Errorf("an unusable profile rides with the dummy (boto3 would still raise ProfileNotFound):\n%s", out)
			}
			if c.wantDummy && strings.Contains(out, "AWS_SESSION_TOKEN=") {
				t.Errorf("a session token rides with the dummy:\n%s", out)
			}
			if !c.wantDummy && strings.Contains(out, "DUMMY") {
				t.Errorf("dummy leaked:\n%s", out)
			}
			if v := c.env["AWS_ACCESS_KEY_ID"]; v != "" && !strings.Contains(out, "AWS_ACCESS_KEY_ID="+v+"\n") {
				t.Errorf("real key changed:\n%s", out)
			}
			if c.wantDummy && c.env["AWS_BEARER_TOKEN_BEDROCK"] != "" && !strings.Contains(out, "AWS_BEARER_TOKEN_BEDROCK="+c.env["AWS_BEARER_TOKEN_BEDROCK"]+"\n") {
				t.Errorf("bearer token changed:\n%s", out)
			}
			if strings.Contains(errOut, "Run: reposwarm config provider setup") && c.env["AWS_BEARER_TOKEN_BEDROCK"] != "" {
				t.Errorf("false provider-setup line for a Bedrock API key user: %q", errOut)
			}
			if c.chain == "hang" && c.wantDummy && !strings.Contains(errOut, "did not finish within 8 s") {
				t.Errorf("timeout not stated: %q", errOut)
			}
			if c.wantErr != "" && !strings.Contains(errOut, c.wantErr) {
				t.Errorf("stderr %q lacks %q", errOut, c.wantErr)
			}
			if c.chain == "hang" && (took < time.Duration(workerCredCheckSeconds-1)*time.Second || took > time.Duration(workerCredCheckSeconds+5)*time.Second) {
				t.Errorf("check took %v, want about %ds", took, workerCredCheckSeconds)
			}
		})
	}
}

// TestWorkerCredCheck_RealBoto3 runs the exact credential check against real
// boto3 (the worker's version) with throwaway AWS files. Set
// REPOSWARM_TEST_BOTO3_PYTHON to a python that has boto3; it is skipped
// otherwise, except on GitHub Actions, where CI installs the worker's boto3. Nothing here can reach AWS: IMDS points at a
// local listener, there is no network for SSO refresh, HOME is a temp dir.
func TestWorkerCredCheck_RealBoto3(t *testing.T) {
	py := boto3Python(t)
	// IMDS stand-ins: one refuses (closed port), one hangs (accepts, never answers).
	refuse, _ := net.Listen("tcp", "127.0.0.1:0")
	refuseAddr := refuse.Addr().String()
	refuse.Close()
	hang, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hang.Close()
	go func() {
		for {
			c, err := hang.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	expired := time.Now().Add(-2 * time.Hour).UTC().Format("2006-01-02T15:04:05Z")
	cases := []struct {
		name       string
		files      map[string]string // relative to ~/.aws
		env        map[string]string
		imds       string
		unreadable bool // files mode 000
		want       bool
	}{
		{"nothing", nil, nil, refuseAddr, false, false},
		{"config with region only", map[string]string{"config": "[default]\nregion = us-east-1\n"}, nil, refuseAddr, false, false},
		{"credentials file", map[string]string{"credentials": "[default]\naws_access_key_id = AKIAEXAMPLE\naws_secret_access_key = s\n"}, nil, refuseAddr, false, true},
		{"profile via AWS_PROFILE", map[string]string{"credentials": "[dev]\naws_access_key_id = AKIAEXAMPLE\naws_secret_access_key = s\n"}, map[string]string{"AWS_PROFILE": "dev"}, refuseAddr, false, true},
		{"env keys", nil, map[string]string{"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "AWS_SECRET_ACCESS_KEY": "s"}, refuseAddr, false, true},
		{"missing credential_process", map[string]string{"config": "[default]\ncredential_process = /nonexistent/aws-vault exec x\n"}, nil, refuseAddr, false, false},
		{"expired SSO token", map[string]string{
			"config": "[default]\nsso_session = s\nsso_account_id = 111111111111\nsso_role_name = r\nregion = us-east-1\n[sso-session s]\nsso_start_url = https://example.awsapps.com/start\nsso_region = us-east-1\n",
			"sso/cache/" + ssoCacheName("s") + ".json": `{"startUrl":"https://example.awsapps.com/start","region":"us-east-1","accessToken":"x","expiresAt":"` + expired + `"}`,
		}, nil, refuseAddr, false, false},
		{"unreadable credentials file", map[string]string{"credentials": "[default]\naws_access_key_id = AKIAEXAMPLE\naws_secret_access_key = s\n"}, nil, refuseAddr, true, false},
		{"slow IMDS", nil, nil, hang.Addr().String(), false, false},
		// boto3 does not count a Bedrock API key as an AWS credential.
		{"Bedrock API key only", nil, map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "tok", "CLAUDE_PROVIDER": "bedrock", "CLAUDE_CODE_USE_BEDROCK": "1"}, refuseAddr, false, false},
		// A boto3.py in the working directory or on PYTHONPATH that claims
		// success is ignored (python -I).
		{"planted boto3.py", nil, map[string]string{"PYTHONPATH": "."}, refuseAddr, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.unreadable && os.Geteuid() == 0 {
				t.Skip("root reads any file")
			}
			home := t.TempDir()
			for rel, body := range c.files {
				p := filepath.Join(home, ".aws", rel)
				os.MkdirAll(filepath.Dir(p), 0o700)
				mode := os.FileMode(0o600)
				if c.unreadable {
					mode = 0
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				os.Chmod(p, mode)
			}
			cmd := exec.Command("timeout", "8", py, "-I", "-c", workerCredCheck)
			cmd.Dir = t.TempDir()
			if c.name == "planted boto3.py" {
				writeFile(t, filepath.Join(cmd.Dir, "boto3.py"), "import sys\nsys.exit(0)\n")
			}
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin",
				"AWS_EC2_METADATA_SERVICE_ENDPOINT=http://" + c.imds + "/",
				"AWS_EC2_METADATA_SERVICE_ENDPOINT_MODE=IPv4", "AWS_DEFAULT_REGION=us-east-1"}
			for k, v := range c.env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			start := time.Now()
			err := cmd.Run()
			if got := err == nil; got != c.want {
				t.Errorf("resolves = %v, want %v (%v)", got, c.want, err)
			}
			if took := time.Since(start); took > 9*time.Second {
				t.Errorf("took %v, cap is 8s", took)
			}
		})
	}
}

// ssoCacheName is botocore's cache file name for an sso-session.
func ssoCacheName(session string) string {
	h := sha1.Sum([]byte(session))
	return hex.EncodeToString(h[:])
}

// TestWorkerScript_RealBoto3 runs the whole rendered start script with real
// boto3 behind the credential check and as the "worker": it prints the key
// boto3 resolves then (what the worker's DynamoDB client gets).
func TestWorkerScript_RealBoto3(t *testing.T) {
	py := boto3Python(t)
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "python"), "#!/bin/sh\nif [ \"$1\" = -I ]; then exec "+py+" \"$@\"; fi\n"+py+" -I -c 'import boto3\ntry:\n  print(\"RESOLVED=\" + boto3.Session().get_credentials().get_frozen_credentials().access_key)\nexcept Exception as e:\n  print(\"RESOLVED=NONE \" + type(e).__name__)'\nenv | grep '^AWS_' | sort\n")
	os.Chmod(filepath.Join(bin, "python"), 0o755)
	cases := []struct {
		name      string
		env       map[string]string
		resolved  string
		keep      string // env line that must survive
		wantErr   string
		forbidErr string
	}{
		{"Bedrock API key only", map[string]string{"CLAUDE_PROVIDER": "bedrock", "CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "tok"}, "DUMMYFORDYNAMODBLOCALONLY", "AWS_BEARER_TOKEN_BEDROCK=tok", "Bedrock uses the API key", "provider setup"},
		{"nothing", nil, "DUMMYFORDYNAMODBLOCALONLY", "", "no usable AWS credentials", "within 8 s"},
		{"key pair + missing profile", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAUSER", "AWS_SECRET_ACCESS_KEY": "s", "AWS_PROFILE": "nope"}, "AKIAUSER", "AWS_ACCESS_KEY_ID=AKIAUSER", "profile nope does not resolve", "DUMMY"},
		{"key pair + empty profile", map[string]string{"AWS_ACCESS_KEY_ID": "AKIAUSER", "AWS_SECRET_ACCESS_KEY": "s", "AWS_PROFILE": ""}, "AKIAUSER", "AWS_ACCESS_KEY_ID=AKIAUSER", "", "DUMMY"},
		{"valid profile", map[string]string{"AWS_PROFILE": "good"}, "AKIAGOOD", "AWS_PROFILE=good", "", "reposwarm:"},
		{"good AWS_PROFILE, missing AWS_DEFAULT_PROFILE", map[string]string{"AWS_PROFILE": "good", "AWS_DEFAULT_PROFILE": "nope"}, "DUMMYFORDYNAMODBLOCALONLY", "", "AWS profile nope did not resolve", "profile good"},
		{"missing profile, Bedrock off", map[string]string{"AWS_PROFILE": "nope"}, "DUMMYFORDYNAMODBLOCALONLY", "", "AWS profile nope did not resolve", "within 8 s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, filepath.Join(home, ".aws", "config"), "[profile good]\naws_access_key_id = AKIAGOOD\naws_secret_access_key = s\n")
			cmd := exec.Command("sh", "-c", workerDummyAWSScript)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true", "AWS_DEFAULT_REGION=us-east-1"}
			for k, v := range c.env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v\n%s\n%s", err, out, stderr.String())
			}
			if !strings.Contains(string(out), "RESOLVED="+c.resolved+"\n") {
				t.Errorf("worker resolves wrong key, want %s:\n%s\n%s", c.resolved, out, stderr.String())
			}
			if c.keep != "" && !strings.Contains(string(out), c.keep+"\n") {
				t.Errorf("lost %q:\n%s", c.keep, out)
			}
			if c.wantErr != "" && !strings.Contains(stderr.String(), c.wantErr) {
				t.Errorf("stderr %q lacks %q", stderr.String(), c.wantErr)
			}
			if c.forbidErr != "" && strings.Contains(stderr.String(), c.forbidErr) {
				t.Errorf("stderr %q has %q", stderr.String(), c.forbidErr)
			}
		})
	}
}

// DynamoDB Local (3.3.2) refuses an access key with anything but letters and
// digits, so the dummy must be letters and digits only, and so must every
// key the generated stack hands to DynamoDB Local.
func TestDummyKeyIsOneDynamoDBLocalAccepts(t *testing.T) {
	ok := regexp.MustCompile(`^[A-Za-z0-9]+$`)
	if !ok.MatchString(workerDummyKey) {
		t.Fatalf("dummy key %q has a character DynamoDB Local refuses", workerDummyKey)
	}
	m := regexp.MustCompile(`AWS_(?:ACCESS_KEY_ID|SECRET_ACCESS_KEY)=([^ \n]+)`).FindAllStringSubmatch(workerDummyAWSScript, -1)
	if len(m) != 2 {
		t.Fatalf("script sets %d keys, want 2", len(m))
	}
	for _, x := range m {
		if !ok.MatchString(x[1]) {
			t.Errorf("script sets %q", x[0])
		}
	}
	for _, c := range []string{TemporalComposeLocalWith(ComposeOptions{}), TemporalComposeLocalWith(ComposeOptions{BindAddress: "0.0.0.0", AWSDir: "/home/u/.aws"})} {
		for _, x := range regexp.MustCompile(`AWS_(?:ACCESS_KEY_ID|SECRET_ACCESS_KEY)=([^ \n]+)`).FindAllStringSubmatch(c, -1) {
			if !ok.MatchString(x[1]) {
				t.Errorf("compose hands DynamoDB Local %q", x[0])
			}
		}
	}
}

// boto3Python is REPOSWARM_TEST_BOTO3_PYTHON, checked to import boto3. The
// test is skipped when it is unset, but not on GitHub Actions: CI sets it
// (.github/workflows/ci.yml), so these rows can never be skipped there.
func boto3Python(t *testing.T) string {
	t.Helper()
	py := os.Getenv("REPOSWARM_TEST_BOTO3_PYTHON")
	if py == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("REPOSWARM_TEST_BOTO3_PYTHON is not set in CI; the real-boto3 rows must run there")
		}
		t.Skip("REPOSWARM_TEST_BOTO3_PYTHON not set")
	}
	out, err := exec.Command(py, "-I", "-c", "import boto3, botocore; print(boto3.__version__, botocore.__version__)").CombinedOutput()
	if err != nil {
		t.Fatalf("%s cannot import boto3: %v\n%s", py, err, out)
	}
	t.Logf("boto3, botocore: %s", strings.TrimSpace(string(out)))
	return py
}
