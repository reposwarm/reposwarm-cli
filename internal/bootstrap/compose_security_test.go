package bootstrap

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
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
	for _, dir := range []string{"/home/u/.aws", "/home/a:b/.aws", "/home/x$HOME/.aws", "/home/c #d/.aws", "/home/sp ace/.aws"} {
		with := TemporalComposeLocalWith(ComposeOptions{AWSDir: dir})
		var doc struct {
			Services map[string]struct {
				Volumes []any `yaml:"volumes"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal([]byte(with), &doc); err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		found := 0
		for name, svc := range doc.Services {
			for _, v := range svc.Volumes {
				m, ok := v.(map[string]any)
				if !ok || m["target"] != "/home/app/.aws" {
					continue
				}
				found++
				if name != "worker" || m["type"] != "bind" || m["read_only"] != true {
					t.Errorf("%s: bad mount in %s: %v", dir, name, m)
				}
				// compose turns $$ back into $; the source is the exact path.
				if src := strings.ReplaceAll(m["source"].(string), "$$", "$"); src != dir {
					t.Errorf("source = %q, want %q", src, dir)
				}
				if strings.Contains(strings.ReplaceAll(m["source"].(string), "$$", ""), "$") {
					t.Errorf("unescaped $ in %q", m["source"])
				}
			}
		}
		if found != 1 {
			t.Errorf("%s: %d ~/.aws mounts, want 1 (worker only)", dir, found)
		}
	}
	if strings.Contains(TemporalComposeLocal(), "/home/app/.aws") {
		t.Error("no ~/.aws mount expected without AWSDir")
	}
	for _, bad := range []string{"relative/.aws", "/home/q\"/.aws", "/home/b\\s/.aws", "/home/n\nl/.aws"} {
		if checkMountPath(bad) == nil {
			t.Errorf("checkMountPath(%q) accepted", bad)
		}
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
	for _, compose := range []string{TemporalComposeLocal(), strings.Join(workerCommandLines("    "), "\n")} {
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
		if n < 10 || !strings.Contains(compose, "$${CLAUDE_PROVIDER:-}") {
			t.Errorf("worker script not found or not escaped (%d lines)", n)
		}
	}
}
