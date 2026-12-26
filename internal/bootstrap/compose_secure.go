package bootstrap

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// SecureReport says what SecureExistingCompose did. Warnings and Notes are
// for the user; they never hold a secret.
type SecureReport struct {
	Changed    bool     // docker-compose.yml was rewritten
	Written    []string // every file written
	Backups    []string // backup copies made before the first change
	AWSMounted bool     // the result mounts ~/.aws into the worker
	// DynamoDBMove: the old file kept DynamoDB Local's tables in the
	// container layer; they must be carried onto the volume before the
	// container is recreated.
	DynamoDBMove bool
	// Carried is set when the carry hook ran and succeeded.
	Carried  bool
	Warnings []string
	Notes    []string
}

// MountAWSDirOff is the mountAwsDir value that never mounts ~/.aws.
const MountAWSDirOff = "off"

// SecureExistingCompose updates the docker-compose.yml of an install made by
// an older release, in place. It reads the file as YAML and edits only the
// text spans it must, so every other line (indent, comments, anchors, extra
// services, CRLF) stays as it was:
//   - port entries with no host IP get one: the API and web page get
//     bindAddress, everything else 127.0.0.1; an API / web page entry on one
//     of the bindAddress values follows the current one; any other host IP
//     the user wrote is kept (and listed when it is not loopback);
//   - the fake AWS key lines are removed;
//   - the worker gets the start command that sets a dummy key only when it
//     has no usable AWS credentials;
//   - the worker gets the time it needs to stop, unless the file says one;
//   - ~/.aws is mounted read-only into the worker only when its identity
//     needs it (see workerNeedsAWSDir), unless mountAWSDir is "off"; a mount
//     that is no longer needed is removed;
//   - AWS keys an old .env fed into the removed lines move to worker.env,
//     unless worker.env already names another identity (then they stay and a
//     note says to choose).
//
// The result is parsed again and checked. If the file does not parse, a
// change cannot be made safely, or the check fails, nothing is written and
// an error says why. Before the first write each file is backed up; files
// are written by temp file and rename, and restored from the backups if a
// later write fails. A second run changes nothing.
func SecureExistingCompose(installDir, bindAddress, mountAWSDir string) (*SecureReport, error) {
	return SecureExistingComposeWith(installDir, bindAddress, mountAWSDir, nil)
}

// SecureExistingComposeWith is SecureExistingCompose with carry, which runs
// when the old file kept DynamoDB Local's tables in the container layer:
// after every check and before any file is backed up or written. If carry
// fails, nothing is written. If a later backup or write fails, the undo it
// returned is called. A nil carry skips it (tests, no containers).
func SecureExistingComposeWith(installDir, bindAddress, mountAWSDir string, carry func() (undo func(), err error)) (*SecureReport, error) {
	bind, err := config.NormalizeBindAddress(bindAddress)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(installDir, ComposeSubDir)
	composePath := filepath.Join(dir, "docker-compose.yml")
	envPath := filepath.Join(dir, ".env")
	workerEnvPath := filepath.Join(dir, "worker.env")
	mountAWSDir, err = config.NormalizeMountAWSDir(mountAWSDir)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(composePath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("docker-compose.yml is a symbolic link; not changing it (writing would replace the link with a file). Copy the target over the link and run again, or secure the target by hand")
	}
	orig, err := os.ReadFile(composePath)
	if err != nil {
		return nil, fmt.Errorf("reading docker-compose.yml: %w", err)
	}
	doc, err := parseCompose(orig)
	if err != nil {
		return nil, err
	}
	for _, o := range []string{"docker-compose.override.yml", "docker-compose.override.yaml", "compose.override.yml", "compose.override.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, o)); err == nil {
			return nil, fmt.Errorf("%s sits next to docker-compose.yml and docker compose merges it, so its ports cannot be checked here; not changing anything. Move its settings into docker-compose.yml, or secure it by hand", o)
		}
	}
	for _, o := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, o)); err == nil {
			return nil, fmt.Errorf("%s sits next to docker-compose.yml and docker compose runs it instead, so securing docker-compose.yml would not help; not changing anything. Remove or rename it", o)
		}
	}
	if os.Getenv("COMPOSE_FILE") != "" {
		return nil, errors.New("COMPOSE_FILE is set in this shell, so docker compose may run other files; not changing anything. Unset it and run again")
	}
	rep := &SecureReport{}

	// .env keys the old fake-key lines passed to the containers.
	dotEnv, err := readEnvFile(envPath)
	if err == nil && (dotEnv.get("COMPOSE_FILE") != "" || dotEnv.get("COMPOSE_PATH_SEPARATOR") != "") {
		return nil, errors.New("temporal/.env sets COMPOSE_FILE, so docker compose may run other files whose ports cannot be checked here; not changing anything. Remove that line and run again")
	}
	if err != nil {
		return nil, err
	}
	workerEnv, err := readEnvFile(workerEnvPath)
	if err != nil {
		return nil, err
	}
	newDotEnv, newWorkerEnv := dotEnv, workerEnv
	if doc.hasFakeKeys() {
		newDotEnv, newWorkerEnv = planDotEnvMove(dotEnv, workerEnv, rep)
	}

	awsDir := ""
	if mountAWSDir != MountAWSDirOff {
		awsDir = hostAWSDir()
		if awsDir != "" {
			if err := checkMountPath(awsDir); err != nil {
				rep.Warnings = append(rep.Warnings, err.Error()+"; not mounting it into the worker")
				awsDir = ""
			}
		}
	}
	wantMount := workerNeedsAWSDir(newWorkerEnv, awsDir)

	p := newPatcher(orig)
	if err := doc.plan(p, bind, wantMount, awsDir, rep); err != nil {
		return nil, err
	}
	updated := p.apply()
	if err := checkSecuredCompose(orig, updated, bind, wantMount, rep, composeVars(newDotEnv)); err != nil {
		return nil, err
	}
	rep.AWSMounted = wantMount

	type write struct {
		path string
		data []byte
		mode os.FileMode
	}
	var writes []write
	if b := newWorkerEnv.bytes(); string(b) != string(workerEnv.bytes()) {
		writes = append(writes, write{workerEnvPath, b, 0600})
	}
	if string(updated) != string(orig) {
		writes = append(writes, write{composePath, updated, fileMode(composePath, 0644)})
		rep.Changed = true
	}
	if b := newDotEnv.bytes(); string(b) != string(dotEnv.bytes()) {
		writes = append(writes, write{envPath, b, 0600})
	}
	if len(writes) == 0 {
		return rep, nil
	}
	// A file we would replace must be a plain, writable file: a link would be
	// replaced by a copy, and a read-only file is one the user locked.
	for _, w := range writes {
		fi, err := os.Lstat(w.path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is a symbolic link or not a plain file; not changing anything", filepath.Base(w.path))
		}
		if fi.Mode().Perm()&0o200 == 0 {
			return nil, fmt.Errorf("%s is read-only; not changing anything. Make it writable (chmod u+w %s) and run again", filepath.Base(w.path), w.path)
		}
	}
	undo := func() {}
	if rep.DynamoDBMove && carry != nil {
		u, err := carry()
		if err != nil {
			return nil, err
		}
		if u != nil {
			undo = u
		}
		rep.Carried = true
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	backups := map[string]string{}
	for _, w := range writes {
		data, err := os.ReadFile(w.path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		bak := w.path + ".bak." + stamp
		if err := writeFileAtomic(bak, data, fileMode(w.path, 0600)); err != nil {
			for _, b := range rep.Backups {
				os.Remove(b)
			}
			undo()
			return nil, fmt.Errorf("backing up %s: %w; nothing was changed%s", filepath.Base(w.path), err, undoneNote(rep))
		}
		backups[w.path] = bak
		rep.Backups = append(rep.Backups, bak)
	}
	for i, w := range writes {
		if err := writeSecured(w.path, w.data, w.mode); err != nil {
			// Put back what was already written. The carry is undone only if
			// every file is back, so the old layout never meets an empty volume.
			restored := true
			for _, done := range writes[:i] {
				if bak, ok := backups[done.path]; ok {
					data, rerr := os.ReadFile(bak)
					restored = restored && rerr == nil && writeFileAtomic(done.path, data, done.mode) == nil
				} else if rerr := os.Remove(done.path); rerr != nil && !os.IsNotExist(rerr) {
					restored = false
				}
			}
			if !restored {
				return nil, fmt.Errorf("writing %s: %w; restoring the earlier files also failed (backups: %s). DynamoDB Local's tables are on its volume; do not start the old container", filepath.Base(w.path), err, strings.Join(rep.Backups, ", "))
			}
			undo()
			return nil, fmt.Errorf("writing %s: %w (earlier files restored%s)", filepath.Base(w.path), err, undoneNote(rep))
		}
		rep.Written = append(rep.Written, w.path)
	}
	return rep, nil
}

// undoneNote tells the user the data carry-over was put back too.
func undoneNote(rep *SecureReport) string {
	if rep.Carried {
		return "; the DynamoDB Local carry-over was undone and its old container restarted"
	}
	return ""
}

func fileMode(path string, def os.FileMode) os.FileMode {
	if fi, err := os.Stat(path); err == nil {
		return fi.Mode().Perm()
	}
	return def
}

// planDotEnvMove moves AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY from .env
// to worker.env. A key leaves .env only when it is written to worker.env in
// this run.
func planDotEnvMove(dotEnv, workerEnv *envFile, rep *SecureReport) (*envFile, *envFile) {
	id, secret := dotEnv.get("AWS_ACCESS_KEY_ID"), dotEnv.get("AWS_SECRET_ACCESS_KEY")
	if id == "" && secret == "" {
		return dotEnv, workerEnv
	}
	if dotEnv.multiLine() || workerEnv.multiLine() {
		rep.Notes = append(rep.Notes, "temporal/.env holds an AWS key the old compose file gave the containers, but .env or worker.env has a multi-line quoted value, so it was not moved. Move the key pair into worker.env by hand, or delete it from .env.")
		return dotEnv, workerEnv
	}
	if workerEnv.hasIdentity() || id == "" || secret == "" {
		rep.Notes = append(rep.Notes, "temporal/.env holds an AWS key the old compose file gave the containers, but worker.env already names an AWS identity (or the key pair is incomplete). The containers now use worker.env only. Choose one: move the .env key pair into worker.env, or delete it from .env. Nothing was moved.")
		return dotEnv, workerEnv
	}
	if !plainEnvValue(id) || !plainEnvValue(secret) {
		rep.Notes = append(rep.Notes, "temporal/.env holds an AWS key pair the old compose file gave the containers, but a value has characters (such as $, # or spaces) that would change meaning in worker.env, so it was not moved. Move it into worker.env by hand, or delete it from .env.")
		return dotEnv, workerEnv
	}
	nw := &envFile{lines: append([]string(nil), workerEnv.lines...), crlf: workerEnv.crlf}
	nw.add([2]string{"AWS_ACCESS_KEY_ID", id}, [2]string{"AWS_SECRET_ACCESS_KEY", secret})
	nd := &envFile{lines: append([]string(nil), dotEnv.lines...), crlf: dotEnv.crlf}
	nd.remove("AWS_ACCESS_KEY_ID")
	nd.remove("AWS_SECRET_ACCESS_KEY")
	rep.Notes = append(rep.Notes, "Moved the AWS key pair from temporal/.env to worker.env (the containers read only worker.env now).")
	return nd, nw
}

// composeDoc is a parsed compose file.
type composeDoc struct {
	root     *yaml.Node // document's mapping
	services *yaml.Node // services mapping
}

func parseCompose(data []byte) (*composeDoc, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	var n yaml.Node
	if err := dec.Decode(&n); err != nil {
		return nil, fmt.Errorf("docker-compose.yml is not valid YAML (%v); not changing it", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, errors.New("docker-compose.yml holds more than one YAML document; not changing it")
	} else if err.Error() != "EOF" {
		return nil, fmt.Errorf("docker-compose.yml is not valid YAML (%v); not changing it", err)
	}
	if n.Kind != yaml.DocumentNode || len(n.Content) != 1 || n.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("docker-compose.yml is not a compose file (no top-level mapping); not changing it")
	}
	d := &composeDoc{root: n.Content[0]}
	if mapKey(d.root, "include") != nil || mapKey(d.root, "<<") != nil {
		return nil, errors.New("docker-compose.yml uses include: or a top-level merge key, so not every port can be checked; not changing it")
	}
	d.services = mapGet(d.root, "services")
	if d.services == nil || d.services.Kind != yaml.MappingNode {
		return nil, errors.New("docker-compose.yml has no services mapping; not changing it")
	}
	return d, nil
}

// mapGet returns the value of key in a mapping node, following aliases.
func mapGet(m *yaml.Node, key string) *yaml.Node {
	m = deref(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return deref(m.Content[i+1])
		}
	}
	return nil
}

func mapKey(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i]
		}
	}
	return nil
}

// mapVal returns the value node for key as written (an alias is not followed).
func mapVal(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func (d *composeDoc) service(name string) *yaml.Node { return mapGet(d.services, name) }

// serviceNames in file order.
func (d *composeDoc) serviceNames() []string {
	var names []string
	for i := 0; i+1 < len(d.services.Content); i += 2 {
		names = append(names, d.services.Content[i].Value)
	}
	return names
}

func isFakeKey(v string) bool {
	return strings.Contains(v, "fakeAccessKey") || strings.Contains(v, "fakeSecretKey")
}

func (d *composeDoc) hasFakeKeys() bool {
	for _, name := range d.serviceNames() {
		env := mapGet(d.service(name), "environment")
		if env == nil {
			continue
		}
		for _, n := range env.Content {
			if isFakeKey(n.Value) {
				return true
			}
		}
	}
	return false
}

// plan records every edit. It refuses (error) what it cannot do safely.
func (d *composeDoc) plan(p *patcher, bind string, wantMount bool, awsDir string, rep *SecureReport) error {
	seen := map[*yaml.Node]string{}
	for _, name := range d.serviceNames() {
		svc := d.service(name)
		if svc == nil || svc.Kind != yaml.MappingNode {
			continue
		}
		host, follow := internalBind, false
		if name == "api" || name == "ui" {
			host, follow = bind, true
		}
		for _, ports := range portLists(svc) {
			if prev, ok := seen[ports]; ok {
				if prev != host {
					return fmt.Errorf("services share one ports list with different bind addresses (%s); not changing the file", name)
				}
				continue
			}
			seen[ports] = host
			for _, item := range ports.Content {
				p.planPort(name, deref(item), host, follow, rep)
			}
		}
		if env := mapGet(svc, "environment"); env != nil {
			if err := p.planFakeKeys(name, env); err != nil {
				return err
			}
			p.dropEmptyEnv(svc, env)
		}
	}
	if ddb := d.service("dynamodb-local"); ddb != nil {
		if err := p.planDynamoDB(ddb, rep); err != nil {
			return err
		}
	}
	worker := d.service("worker")
	if worker == nil {
		return errors.New("docker-compose.yml has no worker service; not changing it")
	}
	if worker.Kind != yaml.MappingNode || worker.Style&yaml.FlowStyle != 0 || len(worker.Content) == 0 {
		return errors.New("the worker service is not a block mapping; not changing the file")
	}
	if mapKey(worker, "<<") != nil {
		return errors.New("the worker service uses a merge key (<<), so its command and volumes cannot be changed safely; not changing the file")
	}
	if err := p.planWorkerCommand(worker); err != nil {
		return err
	}
	p.planWorkerStopTime(worker, rep)
	return p.planAWSMount(worker, wantMount, awsDir, rep)
}

// portLists returns the service's own ports list and any merged in with <<.
func portLists(svc *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	if ports := mapGet(svc, "ports"); ports != nil && ports.Kind == yaml.SequenceNode {
		out = append(out, ports)
	}
	if merge := mapGet(svc, "<<"); merge != nil {
		srcs := []*yaml.Node{merge}
		if merge.Kind == yaml.SequenceNode {
			srcs = merge.Content
		}
		for _, s := range srcs {
			if mapKey(deref(s), "ports") != nil && mapKey(svc, "ports") == nil {
				out = append(out, portLists(deref(s))...)
			}
		}
	}
	return out
}

// patcher collects edits against the original text, by line and rune column.
type patcher struct {
	lines   []string // without line ends
	eol     string
	final   bool // text ended with a line end
	spans   map[int][]span
	inserts map[int][]string // after line index
	deletes map[int]bool
}

type span struct {
	from, to int // rune columns, 0-based, to exclusive
	text     string
}

func newPatcher(data []byte) *patcher {
	s := string(data)
	p := &patcher{eol: "\n", spans: map[int][]span{}, inserts: map[int][]string{}, deletes: map[int]bool{}}
	if strings.Contains(s, "\r\n") {
		p.eol = "\r\n"
	}
	p.final = strings.HasSuffix(s, "\n")
	s = strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	p.lines = strings.Split(s, "\n")
	return p
}

func (p *patcher) line(n *yaml.Node) []rune { return []rune(p.lines[n.Line-1]) }

func (p *patcher) apply() []byte {
	var out []string
	for i, l := range p.lines {
		if !p.deletes[i] {
			r := []rune(l)
			sp := p.spans[i]
			sort.Slice(sp, func(a, b int) bool { return sp[a].from > sp[b].from })
			for _, s := range sp {
				r = append(append(append([]rune{}, r[:s.from]...), []rune(s.text)...), r[s.to:]...)
			}
			out = append(out, string(r))
		}
		out = append(out, p.inserts[i]...)
	}
	s := strings.Join(out, p.eol)
	if p.final {
		s += p.eol
	}
	return []byte(s)
}

// scalarSpan returns the rune columns of a single-line scalar's source text,
// or ok=false when the source does not match the parsed value.
func (p *patcher) scalarSpan(n *yaml.Node) (int, int, bool) {
	if n.Kind != yaml.ScalarNode || n.Line < 1 || n.Line > len(p.lines) {
		return 0, 0, false
	}
	r := p.line(n)
	from := n.Column - 1
	var raw string
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		raw = `"` + n.Value + `"`
	case n.Style&yaml.SingleQuotedStyle != 0:
		raw = "'" + n.Value + "'"
	case n.Style == 0 || n.Style == yaml.TaggedStyle:
		raw = n.Value
	default:
		return 0, 0, false
	}
	to := from + len([]rune(raw))
	if from < 0 || to > len(r) || string(r[from:to]) != raw {
		return 0, 0, false
	}
	return from, to, true
}

// splitPort splits a short-syntax port into host IP and the rest
// ("" ip when there is none). ${...} counts as one token.
func splitPort(v string) (ip, rest string, ok bool) {
	if strings.HasPrefix(v, "[") {
		i := strings.Index(v, "]:")
		if i < 0 {
			return "", "", false
		}
		return v[1:i], v[i+2:], true
	}
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(v); i++ {
		switch {
		case strings.HasPrefix(v[i:], "${"):
			depth++
			i++
		case v[i] == '}' && depth > 0:
			depth--
		case v[i] == ':' && depth == 0:
			parts = append(parts, v[start:i])
			start = i + 1
		}
	}
	parts = append(parts, v[start:])
	switch {
	case len(parts) <= 2:
		return "", v, true
	case len(parts) == 3:
		return parts[0], parts[1] + ":" + parts[2], true
	default: // unbracketed IPv6 host
		return strings.Join(parts[:len(parts)-2], ":"), parts[len(parts)-2] + ":" + parts[len(parts)-1], true
	}
}

// bindValues are the host IPs bindAddress can take; an API / web page entry
// on one of them follows the current bindAddress.
func isBindValue(ip string) bool {
	if _, err := config.NormalizeBindAddress(ip); err == nil && strings.TrimSpace(ip) != "" {
		return true
	}
	x := net.ParseIP(strings.Trim(ip, "[]"))
	return x != nil && x.IsUnspecified() || ip == "0"
}

func (p *patcher) planPort(svc string, item *yaml.Node, host string, follow bool, rep *SecureReport) {
	switch item.Kind {
	case yaml.ScalarNode:
		ip, rest, ok := splitPort(item.Value)
		if !ok {
			return // the check reports it
		}
		if ip != "" && !(follow && isBindValue(ip)) {
			return // explicit address: kept (the check lists it if not loopback)
		}
		newVal := composeHost(host) + ":" + rest
		if !strings.Contains(rest, ":") {
			newVal = composeHost(host) + "::" + rest // bare container port
		}
		if newVal == item.Value {
			return
		}
		from, to, ok := p.scalarSpan(item)
		if !ok {
			return
		}
		q := `"`
		if item.Style&yaml.SingleQuotedStyle != 0 {
			q = "'"
		}
		p.spans[item.Line-1] = append(p.spans[item.Line-1], span{from, to, q + newVal + q})
	case yaml.MappingNode:
		if hip := mapGet(item, "host_ip"); hip != nil {
			if follow && isBindValue(hip.Value) && hip.Value != host {
				if from, to, ok := p.scalarSpan(hip); ok {
					p.spans[hip.Line-1] = append(p.spans[hip.Line-1], span{from, to, `"` + host + `"`})
				}
			}
			return
		}
		if item.Style&yaml.FlowStyle != 0 || len(item.Content) < 2 {
			return
		}
		k, v := item.Content[0], item.Content[1]
		if v.Kind != yaml.ScalarNode || v.Line != k.Line {
			return
		}
		lead := p.line(k)[:k.Column-1]
		if strings.Trim(string(lead), " -") != "" {
			return
		}
		indent := strings.Repeat(" ", k.Column-1)
		p.inserts[k.Line-1] = append(p.inserts[k.Line-1], indent+`host_ip: "`+host+`"`)
	}
}

// dropEmptyEnv deletes an "environment:" key line whose block entries are
// all fake keys, so no empty (null) environment is left behind.
func (p *patcher) dropEmptyEnv(svc, env *yaml.Node) {
	raw := mapVal(svc, "environment")
	k := mapKey(svc, "environment")
	if raw != env || env.Anchor != "" || env.Style&yaml.FlowStyle != 0 || len(env.Content) == 0 || k == nil || !p.lineStartsWith(k) || env.Line <= k.Line {
		return
	}
	step := 1
	if env.Kind == yaml.MappingNode {
		step = 2
	}
	for i := step - 1; i < len(env.Content); i += step {
		if !isFakeKey(env.Content[i].Value) {
			return
		}
	}
	if strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(p.line(k)[k.Column-1:])), "#", 2)[0]) != "environment:" {
		return
	}
	p.deletes[k.Line-1] = true
}

// planFakeKeys deletes the fake-key environment lines.
func (p *patcher) planFakeKeys(svc string, env *yaml.Node) error {
	switch env.Kind {
	case yaml.SequenceNode:
		for _, it := range env.Content {
			if !isFakeKey(it.Value) {
				continue
			}
			if env.Style&yaml.FlowStyle != 0 || !p.aloneOnLine(it, "- ") {
				return fmt.Errorf("cannot remove the fake AWS key from %s's environment safely; remove it by hand", svc)
			}
			p.deletes[it.Line-1] = true
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(env.Content); i += 2 {
			k, v := env.Content[i], env.Content[i+1]
			if !isFakeKey(v.Value) {
				continue
			}
			if env.Style&yaml.FlowStyle != 0 || k.Line != v.Line || !p.lineStartsWith(k) {
				return fmt.Errorf("cannot remove the fake AWS key from %s's environment safely; remove it by hand", svc)
			}
			p.deletes[k.Line-1] = true
		}
	}
	return nil
}

// aloneOnLine: the line is only "<indent>- <scalar>[ # comment]".
func (p *patcher) aloneOnLine(n *yaml.Node, prefix string) bool {
	from, to, ok := p.scalarSpan(n)
	if !ok {
		return false
	}
	r := p.line(n)
	before := strings.TrimSpace(string(r[:from]))
	after := strings.TrimSpace(string(r[to:]))
	return before == strings.TrimSpace(prefix) && (after == "" || strings.HasPrefix(after, "#"))
}

func (p *patcher) lineStartsWith(k *yaml.Node) bool {
	return strings.TrimSpace(string(p.line(k)[:k.Column-1])) == ""
}

// workerCommandLines is the worker `command:` of TemporalComposeLocalWith.
func workerCommandLines(indent string) []string {
	lines := []string{indent + "command:", indent + "  - /bin/sh", indent + "  - -c", indent + "  - |"}
	for _, l := range strings.Split(strings.TrimRight(workerDummyAWSScript, "\n"), "\n") {
		lines = append(lines, indent+"    "+strings.ReplaceAll(l, "$", "$$"))
	}
	return lines
}

// workerCommand is the command value as compose reads it (before $$ -> $).
func workerCommand() []string {
	return []string{"/bin/sh", "-c", strings.ReplaceAll(workerDummyAWSScript, "$", "$$")}
}

func (p *patcher) planWorkerCommand(worker *yaml.Node) error {
	if cmd := mapGet(worker, "command"); cmd != nil {
		var got []string
		if cmd.Decode(&got) == nil && equalStrings(got, workerCommand()) {
			return nil
		}
		return errors.New("the worker service has its own command, so the start command that handles AWS credentials cannot be added; not changing the file")
	}
	first := worker.Content[0]
	key := p.workerKeyLine(worker)
	if key < 0 || !p.lineStartsWith(first) {
		return errors.New("cannot find where to add the worker start command; not changing the file")
	}
	p.inserts[key] = append(p.inserts[key], workerCommandLines(strings.Repeat(" ", first.Column-1))...)
	return nil
}

// workerKeyLine is the 0-based line of "worker:" (the line before the
// mapping's first key, when that key starts its own line).
func (p *patcher) workerKeyLine(worker *yaml.Node) int {
	first := worker.Content[0]
	for i := first.Line - 2; i >= 0; i-- {
		t := strings.TrimSpace(p.lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasSuffix(strings.SplitN(t, " #", 2)[0], ":") {
			return i
		}
		return -1
	}
	return -1
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// mountTarget returns the container path of a volume entry.
// isAWSTarget reports a container path that is the worker's ~/.aws, in any
// spelling ("//", "/./", trailing "/").
func isAWSTarget(t string) bool {
	return t != "" && path.Clean(t) == AWSContainerDir
}

func mountTarget(n *yaml.Node) string {
	n = deref(n)
	switch n.Kind {
	case yaml.ScalarNode:
		parts := strings.Split(n.Value, ":")
		if len(parts) >= 2 {
			return parts[1]
		}
	case yaml.MappingNode:
		if t := mapGet(n, "target"); t != nil {
			return t.Value
		}
	}
	return ""
}

func lastLine(n *yaml.Node) int {
	l := n.Line
	for _, c := range n.Content {
		if x := lastLine(c); x > l {
			l = x
		}
	}
	return l
}

func (p *patcher) planAWSMount(worker *yaml.Node, want bool, awsDir string, rep *SecureReport) error {
	if raw := mapVal(worker, "volumes"); raw != nil && (raw.Kind == yaml.AliasNode || raw.Anchor != "") {
		return errors.New("the worker's volumes list is shared with another service through an anchor, so the ~/.aws mount cannot be changed for the worker alone; not changing the file")
	}
	vols := mapGet(worker, "volumes")
	var existing *yaml.Node
	if vols != nil && vols.Kind == yaml.SequenceNode {
		for _, it := range vols.Content {
			if isAWSTarget(mountTarget(it)) {
				existing = it
			}
		}
	}
	switch {
	case want && existing != nil, !want && existing == nil:
		return nil
	case !want:
		if vols.Style&yaml.FlowStyle != 0 {
			rep.Warnings = append(rep.Warnings, "the worker mounts ~/.aws but its identity does not need it; remove that volume by hand (flow-style list)")
			return nil
		}
		for l := existing.Line; l <= lastLine(existing); l++ {
			p.deletes[l-1] = true
		}
		return nil
	}
	if vols == nil {
		first := worker.Content[0]
		key := p.workerKeyLine(worker)
		if key < 0 {
			return errors.New("cannot find where to add the ~/.aws mount; not changing the file")
		}
		ind := strings.Repeat(" ", first.Column-1)
		p.inserts[key] = append(p.inserts[key], ind+"volumes:")
		p.inserts[key] = append(p.inserts[key], awsMountItem(ind+"  ", awsDir)...)
		return nil
	}
	if vols.Kind != yaml.SequenceNode || vols.Style&yaml.FlowStyle != 0 || len(vols.Content) == 0 {
		rep.Warnings = append(rep.Warnings, "could not add the ~/.aws mount to the worker (its volumes are not a block list); profiles and SSO will not work in the worker")
		return nil
	}
	firstItem := vols.Content[0]
	r := p.line(firstItem)
	dash := strings.LastIndex(string(r[:firstItem.Column-1]), "-")
	if dash < 0 || strings.TrimSpace(string(r[:dash])) != "" {
		rep.Warnings = append(rep.Warnings, "could not add the ~/.aws mount to the worker (unusual volumes layout)")
		return nil
	}
	end := lastLine(vols) - 1
	p.inserts[end] = append(p.inserts[end], awsMountItem(string(r[:dash]), awsDir)...)
	return nil
}

// checkSecuredCompose parses the patched file and checks the outcome: every
// port entry of every service has a host IP that is loopback, the
// bindAddress (API and web page), or one the user wrote in the original;
// the worker has the start command; no fake key is left; the ~/.aws mount
// matches wantMount. Entries still on all interfaces are listed.
func checkSecuredCompose(orig, updated []byte, bind string, wantMount bool, rep *SecureReport, vars func(string) (string, bool)) error {
	var before, after struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(orig, &before); err != nil {
		return fmt.Errorf("docker-compose.yml is not valid YAML (%v); not changing it", err)
	}
	if err := yaml.Unmarshal(updated, &after); err != nil {
		return fmt.Errorf("the patched docker-compose.yml did not parse (%v); not changing it", err)
	}
	userIPs := map[string]bool{}
	for name, svc := range before.Services {
		for _, e := range portEntries(svc["ports"]) {
			if e.ip != "" {
				userIPs[name+"|"+e.ip] = true
			}
		}
	}
	var open, problems []string
	problems = append(problems, changedSettings(orig, updated, before.Services, after.Services)...)
	for name, svc := range after.Services {
		if nm, _ := svc["network_mode"].(string); strings.Contains(nm, "$") {
			problems = append(problems, name+": network_mode holds a variable ("+nm+"), so it cannot be checked")
		}
		if list, ok := svc["ports"].([]any); ok {
			for _, it := range list {
				if s, ok := it.(string); ok {
					if msg := portSyntaxProblem(s, vars); msg != "" {
						problems = append(problems, name+": "+msg)
					}
				}
			}
		}
		if _, ok := svc["extends"]; ok {
			problems = append(problems, name+": uses extends:, so its ports come from elsewhere and cannot be checked")
		}
		if nm, _ := svc["network_mode"].(string); nm == "host" && name != "worker" {
			problems = append(problems, name+": uses network_mode: host, so everything it listens on is open on all interfaces")
		}
	}
	if ddb, ok := after.Services["dynamodb-local"]; ok {
		problems = append(problems, checkDynamoDB(ddb)...)
	}
	if _, ok := after.Services["worker"]["entrypoint"]; ok {
		problems = append(problems, "worker: has its own entrypoint:, so the start command would not run as written")
	}
	names := make([]string, 0, len(after.Services))
	for n := range after.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		svc := after.Services[name]
		for _, e := range portEntries(svc["ports"]) {
			ipOK := net.ParseIP(strings.Trim(e.ip, "[]")) != nil
			follows := name == "api" || name == "ui"
			switch {
			case e.ip == "":
				open = append(open, fmt.Sprintf("%s: %s", name, e.text))
			case !ipOK:
				problems = append(problems, fmt.Sprintf("%s: %s has host %q, which is not an IP address (an empty variable would mean all interfaces)", name, e.text, e.ip))
			case isLoopback(e.ip):
			case (name == "api" || name == "ui") && e.ip == bind:
				if !isLoopback(bind) {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %s is open on all interfaces (bindAddress %s)", name, e.text, bind))
				}
			case follows && isBindValue(e.ip):
				problems = append(problems, fmt.Sprintf("%s: %s is on %s, not on bindAddress %s", name, e.text, e.ip, bind))
			case userIPs[name+"|"+e.ip]:
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %s is on %s, which you set yourself; kept as it is", name, e.text, e.ip))
			default:
				problems = append(problems, fmt.Sprintf("%s: %s", name, e.text))
			}
		}
		if env, ok := svc["environment"]; ok && isFakeKey(fmt.Sprint(env)) {
			problems = append(problems, name+": a fake AWS key is still set")
		}
	}
	for _, o := range open {
		rep.Warnings = append(rep.Warnings, "open on all interfaces, could not be fixed: "+o)
	}
	worker := after.Services["worker"]
	var cmd []string
	if raw, ok := worker["command"].([]any); ok {
		for _, c := range raw {
			cmd = append(cmd, fmt.Sprint(c))
		}
	}
	if !equalStrings(cmd, workerCommand()) {
		problems = append(problems, "worker: the start command is missing")
	}
	mounted := false
	if vols, ok := worker["volumes"].([]any); ok {
		for _, v := range vols {
			switch x := v.(type) {
			case string:
				if parts := strings.Split(x, ":"); len(parts) >= 2 && isAWSTarget(parts[1]) {
					mounted = true
					if len(parts) < 3 || !strings.Contains(","+parts[2]+",", ",ro,") {
						problems = append(problems, "worker: ~/.aws is mounted read-write ("+x+"); make it read-only (:ro)")
					}
				}
			case map[string]any:
				if t, _ := x["target"].(string); isAWSTarget(t) {
					mounted = true
					if ro, _ := x["read_only"].(bool); !ro {
						problems = append(problems, "worker: ~/.aws is not mounted read-only")
					}
				}
			}
		}
	}
	if wantMount && !mounted {
		rep.Warnings = append(rep.Warnings, "the worker's identity needs ~/.aws but it is not mounted")
	}
	if len(open) > 0 || len(problems) > 0 {
		all := append(append([]string{}, problems...), open...)
		return fmt.Errorf("docker-compose.yml could not be secured, so it was not changed:\n  %s", strings.Join(all, "\n  "))
	}
	return nil
}

func isLoopback(ip string) bool {
	x := net.ParseIP(strings.Trim(ip, "[]"))
	return x != nil && x.IsLoopback()
}

type portEntry struct{ ip, text string }

// portEntries reads a decoded ports list (short or long syntax).
func portEntries(v any) []portEntry {
	list, _ := v.([]any)
	var out []portEntry
	for _, it := range list {
		switch x := it.(type) {
		case string:
			ip, _, ok := splitPort(x)
			if !ok {
				ip = ""
			}
			out = append(out, portEntry{ip, x})
		case int:
			out = append(out, portEntry{"", fmt.Sprint(x)})
		case map[string]any:
			ip, _ := x["host_ip"].(string)
			out = append(out, portEntry{ip, fmt.Sprintf("%v", x)})
		default:
			out = append(out, portEntry{"", fmt.Sprint(x)})
		}
	}
	return out
}

// changedSettings lists services whose settings changed in ways the patch
// must never make: anything but ports, the worker's command, added stop time
// and ~/.aws mount, and the fake-key environment entries. Top-level keys other than
// services must not change at all.
func changedSettings(orig, updated []byte, before, after map[string]map[string]any) []string {
	var out []string
	var b, a map[string]any
	_ = yaml.Unmarshal(orig, &b)
	_ = yaml.Unmarshal(updated, &a)
	delete(b, "services")
	delete(a, "services")
	// Shared blocks (x-… anchors) may hold ports or fake keys the patch fixed.
	for _, m := range []map[string]any{b, a} {
		for k, v := range m {
			if vm, ok := v.(map[string]any); ok {
				m[k] = managedOut("", vm)
			}
		}
	}
	if !reflect.DeepEqual(b, a) {
		out = append(out, "top-level settings outside services changed")
	}
	for name, svc := range before {
		got, ok := after[name]
		if !ok {
			out = append(out, name+": service lost")
			continue
		}
		kept := managedOut(name, got)
		if name == "worker" {
			kept = withoutAddedStopTime(svc, kept)
		}
		if !reflect.DeepEqual(managedOut(name, svc), kept) {
			out = append(out, name+": settings other than ports, the worker command and stop time, the ~/.aws mount and the fake keys changed")
		}
	}
	if len(after) != len(before) {
		out = append(out, "the list of services changed")
	}
	return out
}

// managedOut copies a decoded service without the parts the patch may change.
func managedOut(name string, svc map[string]any) map[string]any {
	c := map[string]any{}
	for k, v := range svc {
		c[k] = v
	}
	delete(c, "ports")
	if name == "dynamodb-local" {
		delete(c, "command")
		delete(c, "user")
	}
	if name == "worker" {
		delete(c, "command")
		if vols, ok := c["volumes"].([]any); ok {
			var keep []any
			for _, v := range vols {
				t := ""
				switch x := v.(type) {
				case string:
					if parts := strings.Split(x, ":"); len(parts) >= 2 {
						t = parts[1]
					}
				case map[string]any:
					t, _ = x["target"].(string)
				}
				if !isAWSTarget(t) {
					keep = append(keep, v)
				}
			}
			if len(keep) == 0 {
				delete(c, "volumes")
			} else {
				c["volumes"] = keep
			}
		}
	}
	switch env := c["environment"].(type) {
	case nil:
		delete(c, "environment")
	case []any:
		var keep []any
		for _, e := range env {
			if !isFakeKey(fmt.Sprint(e)) {
				keep = append(keep, e)
			}
		}
		if len(keep) == 0 {
			delete(c, "environment")
		} else {
			c["environment"] = keep
		}
	case map[string]any:
		keep := map[string]any{}
		for k, v := range env {
			if !isFakeKey(fmt.Sprint(v)) {
				keep[k] = v
			}
		}
		if len(keep) == 0 {
			delete(c, "environment")
		} else {
			c["environment"] = keep
		}
	}
	return c
}

// plainEnvValue reports a value that reads the same unquoted in an env_file:
// only the characters AWS keys and secrets use.
func plainEnvValue(v string) bool {
	for _, r := range v {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '/' || r == '+' || r == '=' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return v != ""
}

// writeSecured writes one file of an upgrade; tests replace it to make a
// later write fail.
var writeSecured = writeFileAtomic

// composeVars looks a name up the way compose fills in ${VAR}: the shell
// first, then temporal/.env.
func composeVars(dotEnv *envFile) func(string) (string, bool) {
	return func(k string) (string, bool) {
		if v, ok := os.LookupEnv(k); ok {
			return v, true
		}
		if dotEnv != nil {
			for _, l := range dotEnv.lines {
				if key, _, ok := envLine(l); ok && key == k {
					return dotEnv.get(k), true
				}
			}
		}
		return "", false
	}
}

var (
	varRE      = regexp.MustCompile(`\$(?:\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?-)([^${}]*))?\}|([A-Za-z_][A-Za-z0-9_]*))`)
	portRestRE = regexp.MustCompile(`^(?:(?:[0-9]+(?:-[0-9]+)?)?:)?[0-9]+(?:-[0-9]+)?(?:/(?:tcp|udp|sctp))?$`)
)

// interpolate fills in ${VAR}, ${VAR:-default}, ${VAR-default} and $VAR, and
// turns $$ into $. Any other form is an error: it cannot be checked here.
func interpolate(s string, vars func(string) (string, bool)) (string, error) {
	if vars == nil {
		vars = os.LookupEnv
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "$$") {
			b.WriteByte('$')
			i += 2
			continue
		}
		m := varRE.FindStringSubmatchIndex(s[i:])
		if m == nil || m[0] != 0 {
			return "", fmt.Errorf("a variable form other than ${VAR}, ${VAR:-default} or $VAR")
		}
		name, op, def := "", "", ""
		if m[2] >= 0 {
			name = s[i+m[2] : i+m[3]]
		} else {
			name = s[i+m[8] : i+m[9]]
		}
		if m[4] >= 0 {
			op, def = s[i+m[4]:i+m[5]], s[i+m[6]:i+m[7]]
		}
		v, set := vars(name)
		switch {
		case op == ":-" && v == "", op == "-" && !set:
			v = def
		}
		b.WriteString(v)
		i += m[1]
	}
	return b.String(), nil
}

// portSyntaxProblem checks a short-syntax port entry after its variables
// are filled in: it must be [host:][published:]container[/proto] with the
// same host as written, so no variable can move it to another address.
func portSyntaxProblem(raw string, vars func(string) (string, bool)) string {
	v, err := interpolate(raw, vars)
	if err != nil {
		return fmt.Sprintf("%s uses %v, so it cannot be checked", raw, err)
	}
	rawIP, _, _ := splitPort(raw)
	ip, rest, ok := splitPort(v)
	if !ok || !portRestRE.MatchString(rest) {
		return fmt.Sprintf("%s is not a port entry compose can run (with variables filled in: %q)", raw, v)
	}
	if want, _ := interpolate(rawIP, vars); ip != want {
		return fmt.Sprintf("%s changes its host address once variables are filled in (%q)", raw, v)
	}
	return ""
}

// DynamoDBDataDir is where DynamoDB Local keeps its tables: the mounted
// dynamodb-data volume, so they survive a container being recreated.
const DynamoDBDataDir = "/home/dynamodblocal/data"

// DynamoDBOldDBPath is where the old command form (-sharedDb, no -dbPath)
// left the tables: the working directory, in the container's own layer.
const DynamoDBOldDBPath = "/home/dynamodblocal/shared-local-instance.db"

var (
	dynamoDBOldCommand  = []string{"-jar", "DynamoDBLocal.jar", "-sharedDb"}
	dynamoDBCommand     = []string{"-jar", "DynamoDBLocal.jar", "-sharedDb", "-dbPath", DynamoDBDataDir}
	dynamoDBCommandFlow = `["-jar", "DynamoDBLocal.jar", "-sharedDb", "-dbPath", "` + DynamoDBDataDir + `"]`
)

// planDynamoDB moves DynamoDB Local's tables onto its volume: the old
// command gets -dbPath, and the service runs as root so it can write to the
// volume (Docker creates the mount point owned by root). A command or user
// of the user's own is refused. rep.DynamoDBMove tells the caller that the
// tables in the old container must be carried over before it is recreated.
func (p *patcher) planDynamoDB(svc *yaml.Node, rep *SecureReport) error {
	if svc.Kind != yaml.MappingNode || svc.Style&yaml.FlowStyle != 0 || len(svc.Content) == 0 || mapKey(svc, "<<") != nil {
		return errors.New("the dynamodb-local service is not a plain block mapping, so its data path cannot be set; not changing the file")
	}
	hasMount := false
	if vols := mapGet(svc, "volumes"); vols != nil && vols.Kind == yaml.SequenceNode {
		for _, it := range vols.Content {
			if t := mountTarget(it); t != "" && path.Clean(t) == DynamoDBDataDir {
				hasMount = true
			}
		}
	}
	if !hasMount {
		return errors.New("dynamodb-local mounts no volume at " + DynamoDBDataDir + ", so its tables cannot be kept on one; not changing the file")
	}
	first := svc.Content[0]
	key := p.workerKeyLine(svc)
	if key < 0 || !p.lineStartsWith(first) {
		return errors.New("cannot find where to change the dynamodb-local service; not changing the file")
	}
	ind := strings.Repeat(" ", first.Column-1)
	var got []string
	cmd := mapGet(svc, "command")
	if cmd == nil || cmd.Decode(&got) != nil {
		return errors.New("dynamodb-local has no command list of the form this release writes; not changing the file")
	}
	switch {
	case equalStrings(got, dynamoDBCommand):
	case equalStrings(got, dynamoDBOldCommand):
		k := mapKey(svc, "command")
		if cmd.Style&yaml.FlowStyle == 0 || k.Line != cmd.Line || lastLine(cmd) != cmd.Line || !p.lineStartsWith(k) {
			return errors.New("dynamodb-local's command is not on one line, so it cannot be updated safely; not changing the file")
		}
		p.deletes[k.Line-1] = true
		p.inserts[key] = append(p.inserts[key], ind+"command: "+dynamoDBCommandFlow)
		rep.DynamoDBMove = true
	default:
		return errors.New("dynamodb-local has its own command, so its data path cannot be set; not changing the file")
	}
	switch u := mapGet(svc, "user"); {
	case u == nil:
		p.inserts[key] = append(p.inserts[key], ind+"user: root")
	case u.Kind == yaml.ScalarNode && (u.Value == "root" || u.Value == "0" || u.Value == "0:0"):
	default:
		return errors.New("dynamodb-local runs as a user of your own, which may not be able to write to its volume; not changing the file")
	}
	return nil
}

// checkDynamoDB: the tables are on the volume and the service can write it.
func checkDynamoDB(svc map[string]any) []string {
	var out []string
	var cmd []string
	if raw, ok := svc["command"].([]any); ok {
		for _, c := range raw {
			cmd = append(cmd, fmt.Sprint(c))
		}
	}
	if !equalStrings(cmd, dynamoDBCommand) {
		out = append(out, "dynamodb-local: its tables are not stored on its volume (-dbPath "+DynamoDBDataDir+")")
	}
	if u := fmt.Sprint(svc["user"]); u != "root" && u != "0" && u != "0:0" {
		out = append(out, "dynamodb-local: does not run as root, so it may not be able to write to its volume")
	}
	return out
}

// ComposeKeepsDynamoDBOnVolume reports whether the docker-compose.yml in
// composeDir runs DynamoDB Local with its tables on its volume (-dbPath).
// Only then may an old container, which still keeps them in its own
// layer, be carried over and recreated.
func ComposeKeepsDynamoDBOnVolume(composeDir string) bool {
	b, err := os.ReadFile(filepath.Join(composeDir, "docker-compose.yml"))
	if err != nil {
		return false
	}
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if yaml.Unmarshal(b, &doc) != nil {
		return false
	}
	svc, ok := doc.Services["dynamodb-local"]
	return ok && len(checkDynamoDB(svc)) == 0
}

// BeforeComposeUp runs before a docker compose up that may recreate or
// start DynamoDB Local (set by the commands package; nil in tests). It
// takes the install's upgrade lock, so no up runs while an upgrade is in
// the middle of its carry, then carries tables from an old container that
// still keeps them in its layer and recreates it, or refuses. The up must
// not run on an error; release drops the lock after the up.
var BeforeComposeUp func(composeDir string) (release func(), err error)

func beforeComposeUp(composeDir string) (release func(), err error) {
	if BeforeComposeUp == nil {
		return func() {}, nil
	}
	return BeforeComposeUp(composeDir)
}
