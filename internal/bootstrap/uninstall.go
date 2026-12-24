package bootstrap

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// Removal is what uninstall removes from the disk and what it keeps. It holds
// only names that the installer or the CLI made: every other file in the same
// folders can be the user's.
type Removal struct {
	Stack  bool     // the Docker containers and their data
	Files  []string // single files
	Clones []string // api, worker and ui of an install from source
	Kept   []string // for the user: what stays and why

	dirs []string        // removed when they are empty at the end
	kept map[string]bool // the paths behind Kept
	cfg  *config.Config
}

// Local tells whether there is more to remove than the CLI and its config.
func (r *Removal) Local() bool { return r.Stack || len(r.Clones) > 0 }

const (
	backupTime = `\.bak\.\d{8}T\d{6}Z` // setAside and SecureExistingCompose
	tempPart   = `\.tmp\d+`            // writeFileAtomic, cut off
)

var (
	composeName   = regexp.MustCompile(`^(docker-compose\.yml(` + backupTime + `)?|\.docker-compose\.yml.*` + tempPart + `)$`)
	dotEnvName    = regexp.MustCompile(`^(\.env(` + backupTime + `)?|\.\.env.*` + tempPart + `)$`)
	workerEnvName = regexp.MustCompile(`^(worker\.env(` + backupTime + `)?|\.worker\.env.*` + tempPart + `)$`)
	carryName     = regexp.MustCompile(`^\.dynamodb-carry-\d+$`)
	carryFileName = regexp.MustCompile(`^shared-local-instance\.db(-\w+)?$`)
	installLog    = regexp.MustCompile(`^install-\d{8}-\d{6}\.log$`)
)

// PlanRemoval looks at the install and changes nothing.
func PlanRemoval(installDir, configDir string, keepConfig bool, cfg *config.Config) *Removal {
	r := &Removal{cfg: cfg, Stack: IsOurInstall(installDir), kept: map[string]bool{}}

	composeDir := filepath.Join(installDir, ComposeSubDir)
	// In another folder "temporal" can be the user's own.
	if r.Stack || sameFile(installDir, configDir) {
		r.planComposeDir(composeDir, keepConfig)
	}
	for _, service := range SourceServices {
		r.planClone(filepath.Join(installDir, service))
	}
	logs := filepath.Join(installDir, "logs")
	for _, name := range names(logs) {
		if path := filepath.Join(logs, name); !isLink(logs) && installLog.MatchString(name) && startsWith(path, "RepoSwarm Install Log") {
			r.addFile(path)
		}
	}
	for name, title := range map[string]string{
		"INSTALL.md":           "# RepoSwarm Local Installation Guide",
		"REPOSWARM_INSTALL.md": "# REPOSWARM_INSTALL.md",
	} {
		if path := filepath.Join(installDir, name); startsWith(path, title) {
			r.addFile(path)
		}
	}

	configFile := filepath.Join(configDir, "config.json")
	if keepConfig {
		r.keep(configFile, "--keep-config")
	} else {
		r.addFile(configFile)
	}
	archHub := filepath.Join(configDir, "arch-hub")
	if len(names(archHub)) > 0 {
		r.keep(archHub, "your results")
	}

	if r.Local() || sameFile(installDir, configDir) {
		r.dirs = append(r.dirs, composeDir, logs, installDir)
	}
	r.dirs = append(r.dirs, archHub, configDir)
	// The deepest first: a folder can be empty only after those in it.
	slices.SortStableFunc(r.dirs, func(a, b string) int { return len(b) - len(a) })
	r.dirs = slices.Compact(r.dirs)
	r.keepTheRest()
	return r
}

func (r *Removal) planComposeDir(dir string, keepConfig bool) {
	if isLink(dir) {
		r.keep(dir, "a link")
		return
	}
	for _, name := range names(dir) {
		path := filepath.Join(dir, name)
		data, _ := os.ReadFile(path)
		switch {
		case composeName.MatchString(name) && isOurCompose(string(data)):
			r.addFile(path)
		case name == ".upgrade.lock":
			r.addFile(path)
		case dotEnvName.MatchString(name):
			if onlyInstallerKeys(data) {
				r.addFile(path)
			} else {
				r.keep(path, "has lines of yours")
			}
		case workerEnvName.MatchString(name):
			if keepConfig {
				r.keep(path, "--keep-config; it can hold keys and tokens")
			} else {
				r.addFile(path)
			}
		case carryName.MatchString(name) && !isLink(path):
			for _, copied := range names(path) {
				if carryFileName.MatchString(copied) {
					r.addFile(filepath.Join(path, copied))
				}
			}
			r.dirs = append(r.dirs, path)
		}
	}
}

func (r *Removal) planClone(dir string) {
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	if reason := whyKeepClone(dir, r.cfg); reason != "" {
		r.keep(dir, reason)
		return
	}
	r.Clones = append(r.Clones, dir)
}

// addFile takes a file that is ours by name. The CLI never makes a link, so a
// link and the file behind it are the user's.
func (r *Removal) addFile(path string) {
	info, err := os.Lstat(path)
	if err != nil {
		return
	}
	if !info.Mode().IsRegular() {
		r.keep(path, "a link, or not a plain file")
		return
	}
	r.Files = append(r.Files, path)
}

func (r *Removal) keep(path, reason string) {
	if _, err := os.Lstat(path); err == nil {
		r.Kept = append(r.Kept, fmt.Sprintf("%s (%s)", path, reason))
		r.kept[path] = true
	}
}

// keepTheRest names what else is in our folders.
func (r *Removal) keepTheRest() {
	for _, dir := range slices.Backward(r.dirs) {
		if r.kept[dir] {
			continue
		}
		var rest []string
		for _, name := range names(dir) {
			path := filepath.Join(dir, name)
			if !slices.Contains(r.Files, path) && !slices.Contains(r.Clones, path) && !slices.Contains(r.dirs, path) && !r.kept[path] {
				rest = append(rest, name)
			}
		}
		if n := len(rest); n > 5 {
			rest = append(rest[:5], fmt.Sprintf("and %d more", n-5))
		}
		if len(rest) > 0 {
			r.Kept = append(r.Kept, fmt.Sprintf("everything else in %s: %s", dir, strings.Join(rest, ", ")))
		}
	}
}

// Remove deletes what the plan names and returns what went wrong.
func (r *Removal) Remove() []error {
	var errs []error
	for _, path := range r.Files {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	for _, dir := range r.Clones {
		// The user can have changed something while the question was open.
		if reason := whyKeepClone(dir, r.cfg); reason != "" {
			errs = append(errs, fmt.Errorf("%s was kept: %s", dir, reason))
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
		}
	}
	home, _ := os.UserHomeDir()
	for _, dir := range r.dirs {
		if !isLink(dir) && !sameFile(dir, home) {
			_ = os.Remove(dir) // refuses a folder with something in it
		}
	}
	return errs
}

// ourRepos are the places that a release cloned the services from.
var ourRepos = regexp.MustCompile(`^(https://|git@|ssh://git@)github\.com[/:](reposwarm/reposwarm(-api|-ui)?|loki-bedlam/reposwarm-(api|ui)|royosherove/repo-swarm)(\.git)?/?$`)

// generated is what the installer, npm, pip and the services themselves leave
// in each clone.
var generated = map[string][]string{
	"api":    {"node_modules", "dist", ".env", "api.log", "api.pid"},
	"ui":     {"node_modules", ".next", ".env.local", "ui.log", "ui.pid", "next-env.d.ts", "tsconfig.tsbuildinfo"},
	"worker": {".venv", ".env", "worker.log", "worker.pid", "temp", "src/temp", "src/investigator/temp"},
}

// whyKeepClone returns why a service folder must stay, or "" when it is a
// clone that the installer made and that holds no work of the user.
func whyKeepClone(dir string, cfg *config.Config) string {
	service := filepath.Base(dir)
	gitDir := filepath.Join(dir, ".git")
	// The installer made the log at the first start. A clone without it is the
	// user's own: the installer took an existing folder as it was.
	log, logErr := os.Lstat(filepath.Join(dir, service+".log"))
	info, err := os.Lstat(gitDir)
	if isLink(dir) || err != nil || !info.IsDir() || logErr != nil || !log.Mode().IsRegular() {
		return "not made by RepoSwarm"
	}
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"--git-dir", gitDir, "--work-tree", dir}, args...)...)
		cmd.Dir = dir
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
		out, err := cmd.Output()
		return string(out), err
	}
	url, err := git("config", "--get", "remote.origin.url")
	url = strings.TrimSpace(url)
	if err == nil && !ourRepos.MatchString(url) && url != serviceRepoURL(service, &Config{
		APIRepoURL: cfg.APIRepoURL, WorkerRepoURL: cfg.WorkerRepoURL, UIRepoURL: cfg.UIRepoURL}) {
		return "a clone of " + url
	}
	for _, check := range []struct {
		args   []string
		reason string
	}{
		{[]string{"rev-list", "-n1", "--branches", "HEAD", "--not", "--remotes"}, "has commits that are nowhere else"},
		{[]string{"stash", "list"}, "has a git stash"},
	} {
		out, gitErr := git(check.args...)
		if gitErr != nil {
			err = gitErr
		} else if out != "" {
			return check.reason
		}
	}
	trees, treesErr := git("worktree", "list", "--porcelain")
	tracked, trackedErr := git("ls-files", "-v")
	status, statusErr := git("status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--ignored=matching")
	for _, e := range []error{err, treesErr, trackedErr, statusErr} {
		if e != nil {
			return fmt.Sprintf("git could not tell whether it holds work of yours: %v", e)
		}
	}
	if strings.Count("\n"+trees, "\nworktree ") > 1 {
		return "has other git worktrees"
	}
	for _, line := range strings.Split(tracked, "\n") {
		// Small letters and S: git was told not to look for changes.
		if line != "" && line[0] != 'H' {
			return "git does not check " + line[2:] + " for changes"
		}
	}
	for _, hook := range names(filepath.Join(gitDir, "hooks")) {
		if !strings.HasSuffix(hook, ".sample") {
			return "has a git hook: " + hook
		}
	}
	for _, line := range strings.Split(status, "\x00") {
		if line != "" && !isGenerated(dir, service, line[:2], strings.TrimSuffix(line[3:], "/")) {
			return "has a file or change of yours: " + line[3:]
		}
	}
	return ""
}

// isGenerated tells whether a line of git status is not the user's work.
func isGenerated(dir, service, state, path string) bool {
	if state != "??" && state != "!!" {
		return state == " M" && path == "package-lock.json" // npm install rewrites it
	}
	if isLink(filepath.Join(dir, path)) {
		return false
	}
	base := filepath.Base(path)
	return slices.Contains(generated[service], path) ||
		service == "worker" && (base == "__pycache__" || strings.HasSuffix(base, ".egg-info"))
}

// ownProject returns the Docker project of the install. All installs share a
// project name, so it is an error when the containers belong to another folder.
func ownProject(composeDir string) (string, error) {
	project := composeProject(composeDir)
	if other := otherProjectFolder(project, composeDir); other != "" {
		return "", fmt.Errorf("the containers of the Docker project %q were started from %s, so they and their data were left alone", project, other)
	}
	return project, nil
}

// composeOwn runs docker compose on our own compose file and project. -p and
// -f win over COMPOSE_PROJECT_NAME and COMPOSE_FILE in the shell, and over
// another compose file in the folder.
func composeOwn(composeDir, project string, args ...string) (string, error) {
	out, err := DockerCombined(composeDir, append([]string{"compose", "-p", project, "-f", "docker-compose.yml"}, args...)...)
	return strings.TrimSpace(string(out)), err
}

// RemoveStack removes the containers and data of the install in installDir.
func RemoveStack(installDir string) error {
	composeDir := filepath.Join(installDir, ComposeSubDir)
	project, err := ownProject(composeDir)
	if err != nil {
		return err
	}
	if out, err := composeOwn(composeDir, project, "down", "-v"); err != nil {
		return fmt.Errorf("docker compose down: %w\n%s\n    Containers and data can be left. To remove them: docker compose -p %s down -v", err, out, project)
	}
	CleanupOldProjectContainers(composeDir)
	return nil
}

var (
	composeNameLine = regexp.MustCompile(`(?m)^name:\s*["']?([a-z0-9][a-z0-9_-]*)`)
	envProjectLine  = regexp.MustCompile(`(?m)^\s*COMPOSE_PROJECT_NAME\s*=\s*["']?([a-z0-9][a-z0-9_-]*)`)
)

// composeProject returns the Docker project of the compose file, found the way
// docker compose finds it: .env, then the name in the file, then the folder.
func composeProject(composeDir string) string {
	env, _ := os.ReadFile(filepath.Join(composeDir, ".env"))
	compose, _ := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if m := envProjectLine.FindSubmatch(env); m != nil {
		return string(m[1])
	}
	if m := composeNameLine.FindSubmatch(compose); m != nil {
		return string(m[1])
	}
	return ComposeSubDir
}

// installerKeys are the .env keys that some release wrote.
var installerKeys = map[string]bool{
	"API_BEARER_TOKEN": true, "API_PORT": true, "UI_PORT": true, "AWS_REGION": true,
	// Until December 2026 the set-up copied these from the shell.
	"ANTHROPIC_API_KEY": true, "CLAUDE_CODE_USE_BEDROCK": true, "AWS_ACCESS_KEY_ID": true,
	"AWS_SECRET_ACCESS_KEY": true, "AWS_SESSION_TOKEN": true, "AWS_BEARER_TOKEN_BEDROCK": true,
	"AWS_PROFILE": true, "ANTHROPIC_BASE_URL": true, "ANTHROPIC_MODEL": true,
	"GITHUB_TOKEN": true, "GITLAB_TOKEN": true,
}

// onlyInstallerKeys tells whether a .env has no line that the user added.
func onlyInstallerKeys(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if key, _, _ := strings.Cut(line, "="); line != "" && !installerKeys[key] {
			return false
		}
	}
	return true
}

// names returns the names in a folder; none when it cannot be read.
func names(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// startsWith tells whether a plain file begins with text.
func startsWith(path, text string) bool {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(text))
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == text
}
