package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// hostAWSDir returns ~/.aws when it exists (mounted read-only into the worker
// for profile and SSO credentials), else "".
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

// hasAnyAWSCredentials reports whether the shell or ~/.aws gives an AWS
// identity the setup can see. An instance role cannot be seen from here.
func hasAnyAWSCredentials(getenv func(string) string, awsDir string) bool {
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_PROFILE", "AWS_BEARER_TOKEN_BEDROCK", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"} {
		if getenv(k) != "" {
			return true
		}
	}
	if awsDir == "" {
		return false
	}
	for _, f := range []string{"credentials", "config"} {
		if _, err := os.Stat(filepath.Join(awsDir, f)); err == nil {
			return true
		}
	}
	return false
}

// workerEnvAWSIdentityKeys are worker.env keys that already name an AWS
// identity; when any is present the shell's credentials are not added.
var workerEnvAWSIdentityKeys = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_BEARER_TOKEN_BEDROCK"}

// mergeHostAWSIntoWorkerEnv copies the shell's AWS identity into worker.env so
// the API and worker use it: the key pair (with its session token), else
// AWS_PROFILE. Nothing is added when worker.env already names an identity
// (so a saved setup is never overridden), when the shell has none, or when a
// value holds a line break. The file is written (0600) only when changed.
func mergeHostAWSIntoWorkerEnv(path string, getenv func(string) string) error {
	existing := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.IndexByte(line, '='); i > 0 && !strings.HasPrefix(line, "#") {
			existing[line[:i]] = line[i+1:]
		}
	}
	for _, k := range workerEnvAWSIdentityKeys {
		if existing[k] != "" {
			return nil
		}
	}
	add := map[string]string{}
	if id, secret := getenv("AWS_ACCESS_KEY_ID"), getenv("AWS_SECRET_ACCESS_KEY"); id != "" && secret != "" {
		add["AWS_ACCESS_KEY_ID"], add["AWS_SECRET_ACCESS_KEY"] = id, secret
		if tok := getenv("AWS_SESSION_TOKEN"); tok != "" {
			add["AWS_SESSION_TOKEN"] = tok
		}
	} else if p := getenv("AWS_PROFILE"); p != "" {
		add["AWS_PROFILE"] = p
	}
	for _, v := range add {
		if strings.ContainsAny(v, "\r\n") {
			return nil
		}
	}
	if len(add) == 0 {
		return nil
	}
	for k, v := range add {
		existing[k] = v
	}
	keys := make([]string, 0, len(existing))
	for k := range existing {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + existing[k] + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(b.String()), 0600)
}

// checkPort refuses anything but a decimal TCP port 1-65535.
func checkPort(p string) error {
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
		return fmt.Errorf("port %q must be a number from 1 to 65535", p)
	}
	return nil
}
