package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// awsContainerDir is where the worker image's user (app) reads ~/.aws.
const awsContainerDir = "/home/app/.aws"

// hostAWSDir returns ~/.aws when it exists, else "".
func hostAWSDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(home, ".aws")
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return dir
	}
	return ""
}

// awsDirHasProfiles reports whether ~/.aws has a credential source the
// worker could use (keys, SSO, a credential process, a role); a file that
// only sets a region does not count. A file it cannot read counts.
func awsDirHasProfiles(awsDir string) bool {
	if awsDir == "" {
		return false
	}
	for _, f := range []string{"credentials", "config"} {
		b, err := os.ReadFile(filepath.Join(awsDir, f))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return true // cannot tell; the worker may read it, so mount
		}
		if hasCredentialSource(string(b)) {
			return true
		}
	}
	return false
}

// credentialSourceKeys are the ~/.aws settings that give boto3 credentials;
// a file with none of them (only a region, say) gives the worker nothing.
var credentialSourceKeys = map[string]bool{
	"aws_access_key_id": true, "credential_process": true, "sso_session": true, "sso_start_url": true,
	"role_arn": true, "web_identity_token_file": true, "credential_source": true, "login_session": true,
}

func hasCredentialSource(text string) bool {
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		if i := strings.IndexByte(t, '='); i > 0 && credentialSourceKeys[strings.ToLower(strings.TrimSpace(t[:i]))] {
			return true
		}
	}
	return false
}

// hasAnyAWSCredentials reports whether the shell or ~/.aws gives an AWS
// identity the setup can see. An instance role cannot be seen from here.
func hasAnyAWSCredentials(getenv func(string) string, awsDir string) bool {
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_PROFILE", "AWS_BEARER_TOKEN_BEDROCK", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"} {
		if getenv(k) != "" {
			return true
		}
	}
	return awsDirHasProfiles(awsDir)
}

// workerEnvAWSIdentityKeys are worker.env keys that already name an AWS
// identity; when any is present the shell's credentials are not added.
var workerEnvAWSIdentityKeys = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_BEARER_TOKEN_BEDROCK",
	"AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CREDENTIAL_PROCESS"}

// envFile is a KEY=VALUE file kept line for line, so comments, blank lines
// and order survive; new keys are appended.
type envFile struct {
	lines []string // without line ends
	crlf  bool
}

func parseEnvFile(data []byte) *envFile {
	s := string(data)
	f := &envFile{crlf: strings.Contains(s, "\r\n")}
	s = strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s != "" {
		f.lines = strings.Split(s, "\n")
	}
	return f
}

func readEnvFile(path string) (*envFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &envFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseEnvFile(data), nil
}

// get returns the last value of key (as docker compose reads it) and whether
// it is set to a non-empty value.
func (f *envFile) get(key string) string {
	v := ""
	for _, l := range f.lines {
		if k, val, ok := envLine(l); ok && k == key {
			v = unquote(val)
		}
	}
	return v
}

// envLine splits a dotenv line into key and raw value. Like compose's
// parser it takes "KEY=value", "KEY: value" and a leading "export ".
func envLine(l string) (key, val string, ok bool) {
	t := strings.TrimSpace(l)
	if t == "" || strings.HasPrefix(t, "#") {
		return "", "", false
	}
	t = strings.TrimPrefix(t, "export ")
	i := strings.IndexAny(t, "=:")
	if i <= 0 {
		return "", "", false
	}
	return strings.TrimSpace(t[:i]), strings.TrimSpace(t[i+1:]), true
}

// unquote drops one pair of matching quotes ("" and ” are empty).
func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// openQuote reports a value that starts a quoted string it does not end on
// the same line (a multi-line value).
func openQuote(raw string) bool {
	return raw != "" && (raw[0] == '"' || raw[0] == '\'') && (len(raw) < 2 || raw[len(raw)-1] != raw[0])
}

// multiLine reports whether any line of the file starts a multi-line value,
// so appending to it or moving values out of it is not safe.
func (f *envFile) multiLine() bool {
	for _, l := range f.lines {
		if _, v, ok := envLine(l); ok && openQuote(v) {
			return true
		}
	}
	return false
}

// hasIdentity reports whether the file names an AWS identity.
func (f *envFile) hasIdentity() bool {
	for _, k := range workerEnvAWSIdentityKeys {
		if f.get(k) != "" {
			return true
		}
	}
	return false
}

// add appends KEY=VALUE lines.
func (f *envFile) add(kv ...[2]string) {
	for _, p := range kv {
		f.lines = append(f.lines, p[0]+"="+p[1])
	}
}

// remove deletes every line that sets key.
func (f *envFile) remove(key string) {
	var keep []string
	for _, l := range f.lines {
		if k, _, ok := envLine(l); ok && k == key {
			continue
		}
		keep = append(keep, l)
	}
	f.lines = keep
}

func (f *envFile) bytes() []byte {
	if len(f.lines) == 0 {
		return nil
	}
	eol := "\n"
	if f.crlf {
		eol = "\r\n"
	}
	return []byte(strings.Join(f.lines, eol) + eol)
}

// shellAWSIdentity returns the shell's AWS identity to copy into worker.env:
// the key pair (with its session token), else AWS_PROFILE; nil when there
// is none or a value holds a line break.
func shellAWSIdentity(getenv func(string) string) [][2]string {
	var add [][2]string
	if id, secret := getenv("AWS_ACCESS_KEY_ID"), getenv("AWS_SECRET_ACCESS_KEY"); id != "" && secret != "" {
		add = append(add, [2]string{"AWS_ACCESS_KEY_ID", id}, [2]string{"AWS_SECRET_ACCESS_KEY", secret})
		if tok := getenv("AWS_SESSION_TOKEN"); tok != "" {
			add = append(add, [2]string{"AWS_SESSION_TOKEN", tok})
		}
	} else if p := getenv("AWS_PROFILE"); p != "" {
		add = append(add, [2]string{"AWS_PROFILE", p})
	}
	for _, kv := range add {
		if strings.ContainsAny(kv[1], "\r\n") {
			return nil
		}
	}
	return add
}

// mergeHostAWSIntoWorkerEnv appends the shell's AWS identity to worker.env so
// the API and worker use it. Nothing is added when worker.env already names
// an identity (a saved setup is never overridden) or the shell has none.
// Existing lines are kept as they are. The file is written (0600, by temp
// file and rename) only when something is added.
func mergeHostAWSIntoWorkerEnv(path string, getenv func(string) string) error {
	f, err := readEnvFile(path)
	if err != nil {
		return err
	}
	if f.hasIdentity() || f.multiLine() {
		return nil
	}
	add := shellAWSIdentity(getenv)
	if len(add) == 0 {
		return nil
	}
	f.add(add...)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return writeFileAtomic(path, f.bytes(), 0600)
}

// workerNeedsAWSDir reports whether the worker's chosen identity needs ~/.aws:
// worker.env names AWS_PROFILE, or it has neither a key pair nor a Bedrock
// API key and ~/.aws has a profile or SSO config.
func workerNeedsAWSDir(workerEnv *envFile, awsDir string) bool {
	if awsDir == "" {
		return false
	}
	if workerEnv.get("AWS_PROFILE") != "" {
		return true
	}
	keyPair := workerEnv.get("AWS_ACCESS_KEY_ID") != "" && workerEnv.get("AWS_SECRET_ACCESS_KEY") != ""
	if keyPair || workerEnv.get("AWS_BEARER_TOKEN_BEDROCK") != "" {
		return false
	}
	return awsDirHasProfiles(awsDir)
}

// checkMountPath refuses a host path compose or YAML cannot carry safely.
func checkMountPath(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("~/.aws path %q is not absolute", p)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			return fmt.Errorf("~/.aws path %q has a character the compose file cannot hold (control character, quote or backslash)", p)
		}
	}
	return nil
}

// awsMountItem returns the long-syntax volume entry that mounts awsDir
// read-only at the worker's ~/.aws. The path is double-quoted (so ':', ' #'
// and spaces are plain text) and '$' is doubled (no compose interpolation).
// The caller has checked it with checkMountPath.
func awsMountItem(indent, awsDir string) []string {
	src := strings.ReplaceAll(awsDir, "$", "$$")
	return []string{
		indent + "- type: bind",
		indent + `  source: "` + src + `"`,
		indent + "  target: " + awsContainerDir,
		indent + "  read_only: true",
	}
}

// checkPort refuses anything but a decimal TCP port 1-65535.
func checkPort(p string) error {
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
		return fmt.Errorf("port %q must be a number from 1 to 65535", p)
	}
	return nil
}

// writeFileAtomic writes data to a temp file in path's directory and renames
// it over path, so a crash never leaves a half-written file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, mode)
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		os.Remove(name)
	}
	return werr
}
