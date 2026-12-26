package bootstrap

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Removal is what uninstall removes from the disk and what it keeps. It holds
// only names that the installer or the CLI made: every other file in the same
// folders can be the user's.
type Removal struct {
	Stack  bool     // the Docker containers and their data
	Added  []string // services and volumes the user added to our compose file: the data stays
	Files  []string // single files
	Clones []string // api, worker and ui of an install from source
	Kept   []string // for the user: what stays and why

	dirs []string        // removed when they are empty at the end
	kept map[string]bool // the paths behind Kept
	cfg  *Config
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
func PlanRemoval(installDir, configDir string, keepConfig bool, cfg *Config) *Removal {
	r := &Removal{cfg: cfg, kept: map[string]bool{}}

	composeDir := filepath.Join(installDir, ComposeSubDir)
	compose, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	r.Stack = isOurCompose(compose)
	if r.Stack {
		r.Added = addedToCompose(compose)
	}
	switch {
	case len(r.Added) > 0:
		r.keep(composeDir, "docker-compose.yml also has "+strings.Join(r.Added, ", "))
	case err == nil && !r.Stack:
		r.keep(composeDir, "docker-compose.yml is not as RepoSwarm made it, so its containers stay too")
	case r.Stack || sameFile(installDir, configDir):
		r.planComposeDir(composeDir, keepConfig)
	default: // "temporal" can be the user's own
		r.keep(filepath.Join(composeDir, "worker.env"), "it can hold keys; not certainly RepoSwarm's without a docker-compose.yml")
	}
	for _, service := range SourceServices {
		r.planClone(filepath.Join(installDir, service), keepConfig)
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
		case composeName.MatchString(name) && isOurCompose(data) && len(addedToCompose(data)) == 0:
			r.addFile(path)
		case name == ".upgrade.lock":
			r.addFile(path)
		case dotEnvName.MatchString(name):
			// new --local renames a .env with other lines than its own four
			// to .env.bak and tells the user that it is kept.
			switch {
			case !onlyInstallerKeys(data) || name != ".env" && !isOurEnv(data):
				r.keep(path, "has lines of yours")
			case keepConfig && !isOurEnv(data):
				r.keep(path, "--keep-config; it can hold keys")
			default:
				r.addFile(path)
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

func (r *Removal) planClone(dir string, keepConfig bool) {
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	if reason := whyKeepClone(dir, r.cfg); reason != "" {
		r.keep(dir, reason)
		return
	}
	if keepConfig && (isFile(filepath.Join(dir, ".env")) || isFile(filepath.Join(dir, ".env.local"))) {
		r.keep(dir, "--keep-config; its .env can hold keys")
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
var ourRepos = regexp.MustCompile(`(?i)^(https://|git@|ssh://git@)github\.com[/:](reposwarm/reposwarm(-api|-ui)?|loki-bedlam/reposwarm-(api|ui)|royosherove/repo-swarm)(\.git)?/?$`)

// generated is what the installer, npm, pip and the services themselves leave
// in each clone. The worker's temp folders are not here: they can hold results.
var generated = map[string][]string{
	"api":    {"node_modules", "dist", ".env", "api.log", "api.pid"},
	"ui":     {"node_modules", ".next", ".env.local", "ui.log", "ui.pid", "next-env.d.ts", "tsconfig.tsbuildinfo"},
	"worker": {".venv", ".env", "worker.log", "worker.pid"},
}

// cloneGit runs git on a service folder and on no repository around it.
func cloneGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--git-dir", filepath.Join(dir, ".git"), "--work-tree", dir}, args...)...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	out, err := cmd.Output()
	return string(out), err
}

// originURL returns where a service folder was cloned from.
func originURL(dir string) (string, error) {
	url, err := cloneGit(dir, "config", "--get", "remote.origin.url")
	return strings.TrimSpace(url), err
}

var (
	// repoName is in the URL of our repositories, also of a fork, a mirror or an
	// ssh alias.
	repoName  = regexp.MustCompile(`(?i)[/:][^/:]*(reposwarm|repo-swarm)[^/:]*/?$`)
	remoteURL = regexp.MustCompile(`(?m)^\s*url\s*=\s*(\S+)`)
)

// isServiceFolder tells whether RepoSwarm's code is in a service folder, so
// that what the .pid file there names is a service of RepoSwarm. The user can
// have a folder called "api" too.
func isServiceFolder(dir string, cfg *Config) bool {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return false
	}
	var urls []string
	if out, err := cloneGit(dir, "config", "--get-regexp", `^remote\..*\.url$`); err == nil {
		urls = strings.Fields(out)
	} else if data, err := os.ReadFile(filepath.Join(dir, ".git", "config")); err == nil { // no git here
		for _, m := range remoteURL.FindAllStringSubmatch(string(data), -1) {
			urls = append(urls, m[1])
		}
	}
	return slices.ContainsFunc(urls, func(url string) bool {
		return repoName.MatchString(url) || url == serviceRepoURL(filepath.Base(dir), cfg)
	})
}

// IsInstallFolder tells whether dir holds our stack or the code of a service.
// A folder called "api" or "temporal" alone says nothing.
func IsInstallFolder(dir string, cfg *Config) bool {
	return IsOurInstall(dir) || slices.ContainsFunc(SourceServices, func(service string) bool {
		return isServiceFolder(filepath.Join(dir, service), cfg)
	})
}

// notOurClone returns why a service folder is not a clone that the installer
// made and may be deleted, or "" when it is.
func notOurClone(dir string, cfg *Config) string {
	service := filepath.Base(dir)
	// The installer made the log at the first start. A clone without it is the
	// user's own: the installer took an existing folder as it was.
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	if isLink(dir) || err != nil || !info.IsDir() || !isFile(filepath.Join(dir, service+".log")) {
		return "not made by RepoSwarm"
	}
	url, err := originURL(dir)
	if err != nil {
		return fmt.Sprintf("git could not tell where it comes from: %v", err)
	}
	if !ourRepos.MatchString(url) && url != serviceRepoURL(service, cfg) {
		return "a clone of " + url
	}
	return ""
}

// whyKeepClone returns why a service folder must stay, or "" when it is a
// clone that the installer made and that holds no work of the user.
func whyKeepClone(dir string, cfg *Config) string {
	if reason := notOurClone(dir, cfg); reason != "" {
		return reason
	}
	installDir, service := filepath.Dir(dir), filepath.Base(dir)
	if p := FindService(installDir, service, cfg); p != nil && !p.Ours || len(Strays(installDir, service, cfg)) > 0 {
		return "a process that is not certainly RepoSwarm's can be using it"
	}
	git := func(args ...string) (string, error) { return cloneGit(dir, args...) }
	commits, err := git("rev-list", "-n1", "--all", "--reflog", "HEAD", "--not", "--remotes")
	if commits != "" {
		return "has commits, or a git stash, that are nowhere else"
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
	for _, hook := range names(filepath.Join(dir, ".git", "hooks")) {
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

var nextBlock = regexp.MustCompile(`(?s)<!-- BEGIN:nextjs-agent-[a-z-]+ -->.*?<!-- END:nextjs-agent-[a-z-]+ -->`)

// holdsNoFile tells whether path is a folder with only folders in it.
func holdsNoFile(path string) bool {
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return false
	}
	return filepath.WalkDir(path, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			err = fs.ErrExist
		}
		return err
	}) == nil
}

// isGenerated tells whether a line of git status is not the user's work.
func isGenerated(dir, service, state, path string) bool {
	if state != "??" && state != "!!" {
		return state == " M" && path == "package-lock.json" // npm install rewrites it
	}
	if isLink(filepath.Join(dir, path)) {
		return false
	}
	if service == "ui" && path == "AGENTS.md" { // next dev writes these blocks
		data, _ := os.ReadFile(filepath.Join(dir, path))
		return len(bytes.TrimSpace(nextBlock.ReplaceAll(data, nil))) == 0
	}
	if holdsNoFile(filepath.Join(dir, path)) { // the worker leaves an empty temp folder
		return true
	}
	base := filepath.Base(path)
	return slices.Contains(generated[service], path) ||
		service == "worker" && (base == "__pycache__" || strings.HasSuffix(base, ".egg-info"))
}

// ownProject returns the Docker project of the install. All installs share a
// project name, so it is an error when the containers belong to another folder.
func ownProject(composeDir string) (string, error) {
	project := composeProject(composeDir)
	if project == "" {
		return "", errors.New("the Docker project name in docker-compose.yml or .env cannot be read, so its containers were left alone")
	}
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
	services, added, err := ownServices(composeDir)
	if err != nil {
		return err
	}
	args := []string{"down", "-v"}
	if added {
		args = append([]string{"rm", "--stop", "--force"}, services...)
	}
	defer SayWhySlow()()
	if out, err := composeOwn(composeDir, project, args...); err != nil {
		return fmt.Errorf("docker compose %s: %w\n%s\n    Containers and data can be left. To remove the containers and keep all data: docker compose -p %s down", args[0], err, out, project)
	}
	if !added { // it removes every container and volume of an old install, also what the user added
		CleanupOldProjectContainers(composeDir)
	}
	return nil
}

// ownServices returns our services in the compose file, and whether the user
// added something to it.
func ownServices(composeDir string) (services []string, added bool, err error) {
	data, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err != nil {
		return nil, false, err
	}
	file, err := readComposeNames(data)
	if err != nil {
		return nil, false, fmt.Errorf("docker-compose.yml: %w; its containers were left alone", err)
	}
	for _, name := range composeServices {
		if _, ok := file.Services[name]; ok {
			services = append(services, name)
		}
	}
	if len(services) == 0 {
		return nil, false, errors.New("docker-compose.yml has no service of RepoSwarm; its containers were left alone")
	}
	return services, len(addedToCompose(data)) > 0, nil
}

var (
	composeNameLine = regexp.MustCompile(`(?m)^name:\s*["']?([a-z0-9][a-z0-9_-]*)["']?\s*(#.*)?$`)
	anyNameLine     = regexp.MustCompile(`(?m)^["']?name["']?\s*:`)
	envProjectLine  = regexp.MustCompile(`(?m)^\s*(?:export\s+)?COMPOSE_PROJECT_NAME\s*=\s*["']?([a-z0-9][a-z0-9_-]*)["']?\s*$`)
	anyProjectLine  = regexp.MustCompile(`(?m)^\s*(export\s+)?COMPOSE_PROJECT_NAME\b`)
)

// composeProject returns the Docker project of the compose file, found the way
// docker compose finds it: .env, then the name in the file, then the folder. It
// is "" when the name cannot be read, such as one with a variable in it.
func composeProject(composeDir string) string {
	env, _ := os.ReadFile(filepath.Join(composeDir, ".env"))
	compose, _ := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if m := envProjectLine.FindSubmatch(env); m != nil {
		return string(m[1])
	}
	if anyProjectLine.Match(env) {
		return ""
	}
	if m := composeNameLine.FindSubmatch(compose); m != nil {
		return string(m[1])
	}
	if anyNameLine.Match(compose) {
		return ""
	}
	return ComposeSubDir
}

// What the compose files of all releases had.
var (
	composeServices = []string{"postgres", "temporal", "temporal-ui", "dynamodb-local", "api", "worker", "ui", "askbox"}
	composeVolumes  = []string{"temporal-data", "dynamodb-data", "config-data", "askbox-output", "askbox-arch-hub"}
)

type composeNames struct {
	Services map[string]any
	Volumes  map[string]map[string]any
	Rest     map[string]any `yaml:",inline"`
}

func readComposeNames(data []byte) (file composeNames, err error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&file); err != nil {
		return file, err
	}
	var more any
	if err := decoder.Decode(&more); err != io.EOF {
		return file, errors.New("it has a second document")
	}
	return file, nil
}

// addedToCompose names what no release wrote: services, volumes, and other
// parts such as include, which brings in more of them.
func addedToCompose(data []byte) []string {
	file, err := readComposeNames(data)
	if err != nil {
		return []string{"text that cannot be read (" + err.Error() + ")"}
	}
	var added []string
	for name := range file.Services {
		if !slices.Contains(composeServices, name) {
			added = append(added, "the service "+name)
		}
	}
	for name, options := range file.Volumes {
		if !slices.Contains(composeVolumes, name) || len(options) > 0 { // options can name another volume
			added = append(added, "the volume "+name)
		}
	}
	for key := range file.Rest {
		if key != "name" && key != "version" {
			added = append(added, key)
		}
	}
	if anyNameLine.Match(data) && !composeNameLine.Match(data) {
		added = append(added, "a name with a variable")
	}
	slices.Sort(added)
	return added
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

func isFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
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
