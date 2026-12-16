package scripts

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fakeBin = "#!/bin/sh\necho \"reposwarm version 1.3.200\"\n"

func sumHex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// release is what the fake server serves for one tag: file name -> body.
// A body of "\x00cut" is served cut short (Content-Length larger than the body).
type release map[string]string

func fakeServer(t *testing.T, latest string, tags map[string]release) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/releases/latest":
			http.Redirect(w, r, "/releases/tag/"+latest, http.StatusFound)
		case strings.HasPrefix(p, "/releases/tag/"):
			w.Write([]byte("<html>release page</html>"))
		case strings.HasPrefix(p, "/releases/download/"):
			parts := strings.Split(strings.TrimPrefix(p, "/releases/download/"), "/")
			if len(parts) != 2 {
				http.NotFound(w, r)
				return
			}
			body, ok := tags[parts[0]][parts[1]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if body == "\x00cut" {
				w.Header().Set("Content-Length", "100000")
				w.Write([]byte(fakeBin))
				return
			}
			w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/releases"
}

// toolDir builds a PATH with only the tools install.sh needs, a fake uname,
// and the chosen hash tool ("sha256sum", "shasum" or "").
func toolDir(t *testing.T, osName, arch, hashTool string) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{"sh", "tr", "awk", "mktemp", "rm", "curl", "grep", "sort", "chmod", "mkdir", "mv"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not found", tool)
		}
		if err := os.Symlink(p, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("uname", "case \"$1\" in -s) echo "+osName+";; -m) echo "+arch+";; esac\n")
	real, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("sha256sum not found")
	}
	switch hashTool {
	case "sha256sum":
		os.Symlink(real, filepath.Join(dir, "sha256sum"))
	case "shasum": // macOS: shasum -a 256 FILE
		write("shasum", "[ \"$1\" = -a ] && [ \"$2\" = 256 ] || exit 2\nexec "+real+" \"$3\"\n")
	}
	return dir
}

type run struct {
	out       string
	err       error
	installed string // installed binary content, "" if none
}

func runInstall(t *testing.T, url, path string, env ...string) run {
	t.Helper()
	home := t.TempDir()
	inst := filepath.Join(home, "bin")
	cmd := exec.Command(filepath.Join(path, "sh"), "../install.sh")
	cmd.Env = append([]string{"PATH=" + path, "HOME=" + home, "INSTALL_DIR=" + inst, "REPOSWARM_RELEASES_URL=" + url}, env...)
	out, err := cmd.CombinedOutput()
	b, _ := os.ReadFile(filepath.Join(inst, "reposwarm"))
	return run{string(out), err, string(b)}
}

func TestInstallSh(t *testing.T) {
	good := sumHex(fakeBin)
	bad := sumHex("tampered")
	sums := func(lines ...string) string { return strings.Join(lines, "\n") + "\n" }
	okRel := release{"reposwarm-linux-arm64": fakeBin, "reposwarm-darwin-amd64": fakeBin,
		"SHA256SUMS": sums(good+"  reposwarm-darwin-amd64", good+"  reposwarm-linux-arm64")}

	tests := []struct {
		name     string
		latest   string
		tags     map[string]release
		os, arch string
		hash     string
		env      []string
		wantOK   bool
		wantOut  string
	}{
		{"latest, matching hash", "v1.3.200", map[string]release{"v1.3.200": okRel}, "Linux", "aarch64", "sha256sum", nil, true, "sha256 checked"},
		{"macOS with only shasum", "v1.3.200", map[string]release{"v1.3.200": okRel}, "Darwin", "x86_64", "shasum", nil, true, "sha256 checked"},
		{"no hash tool", "v1.3.200", map[string]release{"v1.3.200": okRel}, "Linux", "aarch64", "", nil, false, "Need sha256sum or shasum"},
		{"tampered binary", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": "tampered!",
			"SHA256SUMS": sums(good + "  reposwarm-linux-arm64")}}, "Linux", "aarch64", "sha256sum", nil, false, "Checksum mismatch"},
		{"sums lists a different hash", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": sums(bad + "  reposwarm-linux-arm64")}}, "Linux", "aarch64", "sha256sum", nil, false, "Checksum mismatch"},
		{"missing SHA256SUMS on a new release", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin}},
			"Linux", "aarch64", "sha256sum", nil, false, "Could not download SHA256SUMS"},
		{"missing SHA256SUMS, override does not apply to new releases", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin}},
			"Linux", "aarch64", "sha256sum", []string{"REPOSWARM_ALLOW_UNVERIFIED=1"}, false, "Could not download SHA256SUMS"},
		{"sums has no line for this binary", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": sums(good + "  reposwarm-linux-amd64")}}, "Linux", "aarch64", "sha256sum", nil, false, "no line for reposwarm-linux-arm64"},
		{"name is only a prefix", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": sums(good + "  reposwarm-linux-arm64.bak")}}, "Linux", "aarch64", "sha256sum", nil, false, "no line"},
		{"conflicting lines", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": sums(good+"  reposwarm-linux-arm64", bad+"  reposwarm-linux-arm64")}}, "Linux", "aarch64", "sha256sum", nil, false, "more than one"},
		{"short hash", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": sums(good[:63] + "  reposwarm-linux-arm64")}}, "Linux", "aarch64", "sha256sum", nil, false, "bad hash"},
		{"CRLF, extra blanks, star, upper case", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": "\r\n  " + strings.ToUpper(good) + " \t *reposwarm-linux-arm64  \r\n"}}, "Linux", "aarch64", "sha256sum", nil, true, "sha256 checked"},
		{"wrong arch", "v1.3.200", map[string]release{"v1.3.200": okRel}, "Linux", "riscv64", "sha256sum", nil, false, "Unsupported architecture"},
		{"arch with no asset", "v1.3.200", map[string]release{"v1.3.200": okRel}, "Linux", "x86_64", "sha256sum", nil, false, "Could not download reposwarm-linux-amd64"},
		{"download cut short", "v1.3.200", map[string]release{"v1.3.200": {"reposwarm-linux-arm64": "\x00cut",
			"SHA256SUMS": sums(good + "  reposwarm-linux-arm64")}}, "Linux", "aarch64", "sha256sum", nil, false, "Could not download"},
		{"pinned version", "v1.3.200", map[string]release{"v1.3.200": {}, "v1.3.195": okRel}, "Linux", "aarch64", "sha256sum",
			[]string{"REPOSWARM_VERSION=v1.3.195"}, true, "v1.3.195"},
		{"pinned old version, no sums", "v1.3.200", map[string]release{"v1.3.150": {"reposwarm-linux-arm64": fakeBin}}, "Linux", "aarch64", "sha256sum",
			[]string{"REPOSWARM_VERSION=1.3.150"}, false, "REPOSWARM_ALLOW_UNVERIFIED=1"},
		{"pinned old version, no sums, override", "v1.3.200", map[string]release{"v1.3.150": {"reposwarm-linux-arm64": fakeBin}}, "Linux", "aarch64", "sha256sum",
			[]string{"REPOSWARM_VERSION=1.3.150", "REPOSWARM_ALLOW_UNVERIFIED=1"}, true, "NOT checked"},
		{"pinned old version with a bad sums file, override", "v1.3.200", map[string]release{"v1.3.150": {"reposwarm-linux-arm64": fakeBin,
			"SHA256SUMS": sums(bad + "  reposwarm-linux-arm64")}}, "Linux", "aarch64", "sha256sum",
			[]string{"REPOSWARM_VERSION=1.3.150", "REPOSWARM_ALLOW_UNVERIFIED=1"}, false, "Checksum mismatch"},
		{"pinned version not a version", "v1.3.200", map[string]release{"v1.3.200": okRel}, "Linux", "aarch64", "sha256sum",
			[]string{"REPOSWARM_VERSION=1.3.200/../x"}, false, "Not a release version"},
		{"latest tag not a version", "nightly", map[string]release{"nightly": okRel}, "Linux", "aarch64", "sha256sum", nil, false, "Not a release version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := fakeServer(t, tt.latest, tt.tags)
			r := runInstall(t, url, toolDir(t, tt.os, tt.arch, tt.hash), tt.env...)
			if tt.wantOK != (r.err == nil) {
				t.Fatalf("wantOK=%v, err=%v\n%s", tt.wantOK, r.err, r.out)
			}
			if !strings.Contains(r.out, tt.wantOut) {
				t.Fatalf("output lacks %q:\n%s", tt.wantOut, r.out)
			}
			if tt.wantOK && r.installed != fakeBin {
				t.Fatalf("installed binary differs: %q", r.installed)
			}
			if !tt.wantOK && r.installed != "" {
				t.Fatalf("a refused install left a binary behind:\n%s", r.out)
			}
		})
	}
}

func TestSha256SumsScript(t *testing.T) {
	dir := t.TempDir()
	names := []string{"reposwarm-linux-arm64", "reposwarm-darwin-amd64", "reposwarm-darwin-arm64", "reposwarm-linux-amd64"}
	for i, n := range names {
		os.WriteFile(filepath.Join(dir, n), []byte(strings.Repeat("x", i+1)), 0o755)
	}
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("not a binary"), 0o644)
	if out, err := exec.Command("sh", "sha256sums.sh", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, n := range []string{"reposwarm-darwin-amd64", "reposwarm-darwin-arm64", "reposwarm-linux-amd64", "reposwarm-linux-arm64"} {
		body, _ := os.ReadFile(filepath.Join(dir, n))
		want += sumHex(string(body)) + "  " + n + "\n"
	}
	if string(b) != want {
		t.Fatalf("SHA256SUMS =\n%s\nwant\n%s", b, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "SHA256SUMS.tmp")); err == nil {
		t.Fatal("temp file left behind")
	}

	if out, err := exec.Command("sh", "sha256sums.sh", t.TempDir()).CombinedOutput(); err == nil {
		t.Fatalf("an empty dir must fail:\n%s", out)
	}
}
