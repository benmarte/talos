package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	configName = "talos.pipeline"
	configFile = configName + ".json"

	gitTimeout = 10 * time.Second

	maxNodes = 100000 // expanded values in one layer value; real config is a few hundred
	maxDepth = 64
)

// loader resolves one configuration. It stops by panicking with an abort, which
// catch turns back into an error at the package boundary, so a refusal deep in a
// walk cannot be skipped by a caller that forgets to look.
type loader struct {
	ctx context.Context
	dir string // the caller's working directory, absolute
	env map[string]string

	warnings   []string
	loadErrors []string // the layers that did not parse: "project", "global"
	vcsDropped bool

	harness, harnessOrigin string

	gitSeen     map[string]gitResult
	dirResolved bool
	globalOnly  bool
	projDir     string
	projDirOK   bool

	userProject    *object // the projects.<slug> section, as merged
	userProjectKey string
	profile        profileState

	run *runState // nil outside a sealed run
	// opReach is the run's pinned operator-selected profiles (#1712).
	opReach *object
}

type abort struct{ err error }

func (l *loader) fail(code int, reason, format string, args ...any) {
	panic(abort{&Error{
		ExitCode: code,
		Reason:   reason,
		Message:  "pipeline-config: " + fmt.Sprintf(format, args...),
		Warnings: slices.Clone(l.warnings),
	}})
}

func catch(err *error) {
	switch r := recover().(type) {
	case nil:
	case abort:
		*err = r.err
	default:
		panic(r)
	}
}

func (l *loader) checkContext() {
	if err := l.ctx.Err(); err != nil {
		panic(abort{err})
	}
}

func newLoader(ctx context.Context, dir string, env []string) (*loader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("config: working directory: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("config: working directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("config: working directory: %s is not a directory", printablePath(abs))
	}
	if env == nil {
		env = os.Environ()
	}
	l := &loader{ctx: ctx, dir: abs, env: map[string]string{}, gitSeen: map[string]gitResult{}}
	for _, kv := range env {
		if name, value, ok := strings.Cut(kv, "="); ok && name != "" {
			l.env[name] = value
		}
	}
	l.guardAttempts()
	l.detectHarness()
	return l, nil
}

func (l *loader) isSet(name string) bool {
	_, ok := l.env[name]
	return ok
}

// abs resolves a path against the caller's directory without cleaning it, so a
// ".." after a symlink means what it means to the kernel.
func (l *loader) abs(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	return l.dir + "/" + path
}

// note records a diagnostic. warn records one that a sealed run refuses to go on
// with: there, anything ignored would be a setting nobody approved.
func (l *loader) note(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func (l *loader) warn(format string, args ...any) {
	if l.run != nil {
		l.reject("")
	}
	l.note("pipeline-config: [warn] "+format, args...)
}

func (l *loader) partial(what string) {
	l.warn("reason=partial-read %s", what)
}

// profileFail stops the load over an unusable profile or model source.
func (l *loader) profileFail(reason, format string, args ...any) {
	if l.run != nil {
		l.reject("")
	}
	l.fail(ExitProfile, reason, "reason="+reason+" "+format, args...)
}

// guardAttempts drops a MAX_FIX_ATTEMPTS that is not an integer from 1 to 100
// before any layer reads it, so a bad value leaves the lower layers in force.
func (l *loader) guardAttempts() {
	const name = "MAX_FIX_ATTEMPTS"
	v := l.env[name]
	if v == "" {
		return
	}
	if len(v) <= 3 && allBytes(v, isDigit) {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
			return
		}
	}
	l.note("pipeline-config: MAX_FIX_ATTEMPTS must be an integer from 1 to 100 -- ignoring it")
	delete(l.env, name)
}

func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

var harnessName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
})

func (l *loader) detectHarness() {
	if declared := l.env["TALOS_HARNESS"]; declared != "" {
		name := strings.ToLower(declared)
		switch {
		case name == "claude" || name == "claudecode" || name == "claude-code":
			l.harness, l.harnessOrigin = "claude-code", "env"
			return
		case harnessName().MatchString(name):
			l.harness, l.harnessOrigin = name, "env"
			return
		}
		l.note("pipeline-config: [warn] TALOS_HARNESS is not a harness name (1-32 of a-z 0-9 . _ -) -- ignoring it")
	}
	if l.env["CLAUDECODE"] == "1" {
		l.harness, l.harnessOrigin = "claude-code", "detected"
		return
	}
	l.harness, l.harnessOrigin = "unknown", "none"
}

// ── git ─────────────────────────────────────────────────────────────────────

type gitResult struct {
	out, errText []byte
	code         int
	ran          bool // git started and exited by itself
}

func (r gitResult) ok() bool { return r.ran && r.code == 0 }

// refused reports git turning down a checkout over who owns it, which is not
// the same answer as "not a checkout".
func (r gitResult) refused() bool {
	return r.ran && r.code == 128 && (bytes.Contains(r.errText, []byte("dubious ownership")) ||
		bytes.Contains(r.errText, []byte("safe.directory")))
}

// git runs one read-only git command in the caller's directory and environment.
// Each distinct command runs once per load.
func (l *loader) git(args ...string) gitResult {
	key := strings.Join(args, "\x00")
	if r, ok := l.gitSeen[key]; ok {
		return r
	}
	l.checkContext()
	var r gitResult
	if path := l.findProgram("git", false); path != "" {
		ctx, cancel := context.WithTimeout(l.ctx, gitTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir = l.dir
		cmd.Env = l.childEnv()
		cmd.WaitDelay = time.Second
		var out, errText bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errText
		err := cmd.Run()
		l.checkContext()
		var exit *exec.ExitError
		switch {
		case err == nil:
			r = gitResult{out: out.Bytes(), errText: errText.Bytes(), ran: true}
		case errors.As(err, &exit) && exit.ExitCode() >= 0:
			r = gitResult{out: out.Bytes(), errText: errText.Bytes(), code: exit.ExitCode(), ran: true}
		}
	}
	l.gitSeen[key] = r
	return r
}

func (l *loader) childEnv() []string {
	out := make([]string, 0, len(l.env)+1)
	for name, value := range l.env {
		if name != "PWD" {
			out = append(out, name+"="+value)
		}
	}
	slices.Sort(out)
	return append(out, "PWD="+l.dir)
}

// gitText is a command's trimmed output, or "" when it has no answer. git not
// answering at all is recorded, because a layer may be missing for it.
func (l *loader) gitText(args ...string) string {
	r := l.git(args...)
	switch {
	case !r.ran:
		l.partial("git did not answer -- the user file's projects section may be missing")
		return ""
	case r.refused():
		l.partial("git refused the checkout (ownership) -- the user file's projects section may be missing")
		return ""
	case r.code != 0:
		return ""
	}
	return strip(string(r.out))
}

// findProgram looks name up on the caller's PATH. Relative PATH entries count
// only for a presence check, never for a program this package runs itself.
func (l *loader) findProgram(name string, relative bool) string {
	path := l.env["PATH"]
	if path == "" {
		path = "/bin:/usr/bin"
	}
	for _, dir := range strings.Split(path, ":") {
		if !strings.HasPrefix(dir, "/") {
			if !relative {
				continue
			}
			dir = l.abs(dir)
		}
		full := dir + "/" + name
		if info, err := os.Stat(full); err != nil || info.IsDir() {
			continue
		}
		if syscall.Access(full, 1) == nil {
			return full
		}
	}
	return ""
}

// ── Files ───────────────────────────────────────────────────────────────────

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// realpath resolves every symlink of an absolute path and, unlike
// filepath.EvalSymlinks, accepts a path whose tail does not exist.
func realpath(path string) string {
	rest := strings.Split(path, "/")
	cur := "/"
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		target, err := os.Readlink(next)
		if err != nil || links >= 255 {
			cur = next
			continue
		}
		links++
		if strings.HasPrefix(target, "/") {
			cur = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return cur
}

func printablePath(path string) string {
	var b strings.Builder
	for _, r := range path {
		if printable(string(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

// problem is why a file may not be used, and what to do about it.
type problem struct{ why, fix string }

// trustProblem checks a user-level file before it is read. A config file drives
// commands, so it must be the user's own and writable by nobody else; a secret
// file must also be a plain file with mode 0600 outside every git work tree.
func trustProblem(path string, secret bool) *problem {
	uid := uint32(os.Geteuid())
	shown := printablePath(path)
	info, err := os.Lstat(path)
	if err != nil {
		return &problem{"cannot stat it", "check the path"}
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		if secret {
			return &problem{"it is a symbolic link", "use a regular file: chmod 600 it and put it here, not a link"}
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			return &problem{"the symbolic link is not owned by you", "recreate it as your own user"}
		}
		if info, err = os.Stat(path); err != nil {
			return &problem{"the symbolic link points nowhere", "fix or remove the link"}
		}
	}
	if !info.Mode().IsRegular() {
		return &problem{"it is not a regular file", "replace it with one"}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return &problem{"cannot tell who owns it", "check the file"}
	}
	if st.Uid != uid {
		fix := "recreate it as your own user"
		if secret {
			fix += ", then chmod 600 it"
		}
		return &problem{fmt.Sprintf("it is owned by uid %d, not by you (uid %d)", st.Uid, uid), fix}
	}
	mode := uint32(st.Mode) & 0o7777
	if !secret {
		if mode&0o022 != 0 {
			return &problem{fmt.Sprintf("mode is %04o: group- or world-writable", mode), "run: chmod go-w '" + shown + "'"}
		}
		return nil
	}
	if mode != 0o600 {
		return &problem{fmt.Sprintf("mode is %04o, want 0600", mode), "run: chmod 600 '" + shown + "'"}
	}
	for d := filepath.Dir(realpath(path)); ; d = filepath.Dir(d) {
		if exists(filepath.Join(d, ".git")) {
			return &problem{"it is inside the git work tree " + printablePath(d),
				"move it outside every repository, e.g. to ~/.talos/.env"}
		}
		if d == filepath.Dir(d) {
			return nil
		}
	}
}

var errChanged = errors.New("the file changed while it was read")

// readOwned reads a file that trustProblem accepts, checking the open file too,
// so a swap between the check and the read is refused.
func readOwned(path string) ([]byte, *syscall.Stat_t, error) {
	if trustProblem(path, false) != nil {
		return nil, nil, fs.ErrPermission
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	open, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	named, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	st, ok := open.Sys().(*syscall.Stat_t)
	if !ok || !open.Mode().IsRegular() || st.Uid != uint32(os.Geteuid()) ||
		uint32(st.Mode)&0o022 != 0 || !os.SameFile(open, named) {
		return nil, nil, errChanged
	}
	raw, err := io.ReadAll(f)
	return raw, st, err
}

// errorKind names a failure without its text, which may quote the file.
func errorKind(err error) string {
	switch {
	case errors.Is(err, errJSON), errors.Is(err, errUTF8):
		return err.Error()
	case errors.Is(err, fs.ErrPermission):
		return "PermissionError"
	case errors.Is(err, fs.ErrNotExist):
		return "FileNotFoundError"
	}
	return "OSError"
}

// ── Where the layers are ────────────────────────────────────────────────────

// userDir is the user-level directory, or "" when neither variable names one.
func (l *loader) userDir() string {
	if home := l.env["TALOS_HOME"]; home != "" {
		return home
	}
	if home := l.env["HOME"]; home != "" {
		return home + "/.talos"
	}
	return ""
}

// projectDir is the prefix of the project layer's directory: "" for the
// caller's own directory, else the git top level with a trailing slash. The
// second result is false when neither holds a talos.pipeline.* file.
func (l *loader) projectDir() (string, bool) {
	if l.dirResolved {
		return l.projDir, l.projDirOK
	}
	l.dirResolved = true
	holds := func(prefix string) bool {
		for _, ext := range []string{".json", ".yml", ".yaml"} {
			if isFile(l.abs(prefix + configName + ext)) {
				return true
			}
		}
		return false
	}
	if holds("") {
		l.projDirOK = true
		return "", true
	}
	if r := l.git("rev-parse", "--show-toplevel"); r.ok() {
		if top := strings.TrimRight(string(r.out), "\n"); top != "" && holds(top+"/") {
			l.projDir, l.projDirOK = top+"/", true
		}
	}
	return l.projDir, l.projDirOK
}

// projectPath is the project layer as the caller names it, or "" for none.
func (l *loader) projectPath() string {
	if blob := l.env["TALOS_RUN_BASE_BLOB"]; blob != "" {
		return "git:" + blob
	}
	pointer := l.env["TALOS_RUN_PROJECT"]
	if pointer == "" {
		pointer = l.env["PIPELINE_CONFIG"]
	}
	if pointer == "" {
		prefix, ok := l.projectDir()
		if !ok {
			return ""
		}
		pointer = prefix + configFile
	}
	if isFile(l.abs(pointer)) {
		return pointer
	}
	return ""
}

func (l *loader) userPath() string {
	dir := l.userDir()
	if dir == "" {
		return ""
	}
	if path := dir + "/" + configFile; isFile(l.abs(path)) {
		return path
	}
	return ""
}

// safePath neutralises control bytes, so a path can never forge a line.
func safePath(path string) string {
	b := []byte(path)
	for i, c := range b {
		if c < 0x20 || c == 0x7f {
			b[i] = '?'
		}
	}
	return string(b)
}

// gateProblem is one layer directory the load must not guess about.
type gateProblem struct{ reason, text string }

func strayProblem(winner string, hasWinner bool, strays []string) *gateProblem {
	shown := make([]string, len(strays))
	for i, s := range strays {
		shown[i] = safePath(s)
	}
	winner = safePath(winner)
	if hasWinner {
		return &gateProblem{"config-shadowed", fmt.Sprintf(
			"reason=config-shadowed winner=%s also-present=%s rm %s  # or merge them into the winner first",
			winner, strings.Join(shown, ","), strings.Join(shown, " "))}
	}
	return &gateProblem{"config-legacy-file", fmt.Sprintf(
		"reason=config-legacy-file %s -- convert it by hand to %s (the YAML converter is in git history, #553)",
		strings.Join(shown, " "), winner)}
}

func (l *loader) strays(prefix string) []string {
	var out []string
	for _, ext := range []string{".yml", ".yaml"} {
		if isFile(l.abs(prefix + configName + ext)) {
			out = append(out, prefix+configName+ext)
		}
	}
	return out
}

func (l *loader) projectProblem() *gateProblem {
	if l.env["TALOS_RUN_BASE_BLOB"] != "" {
		return nil
	}
	if pointer := l.env["PIPELINE_CONFIG"]; pointer != "" {
		if strings.HasSuffix(pointer, ".yml") || strings.HasSuffix(pointer, ".yaml") {
			dir := "."
			if i := strings.LastIndex(pointer, "/"); i >= 0 {
				dir = pointer[:i]
			}
			return strayProblem(dir+"/"+configFile, false, []string{pointer})
		}
		if !isFile(l.abs(pointer)) {
			return &gateProblem{"config-pointer-missing", "reason=config-pointer-missing " + safePath(pointer)}
		}
		return nil
	}
	prefix, ok := l.projectDir()
	if !ok {
		return nil
	}
	strays := l.strays(prefix)
	if len(strays) == 0 {
		return nil
	}
	return strayProblem(prefix+configFile, isFile(l.abs(prefix+configFile)), strays)
}

func (l *loader) userProblem() *gateProblem {
	dir := l.userDir()
	// Only the literal working directory is exempt when a pointer bypasses
	// the project gate. Keep the user's spelling for this comparison.
	if dir == "" || dir == l.dir {
		return nil
	}
	if l.env["PIPELINE_CONFIG"] == "" {
		if prefix, ok := l.projectDir(); ok && prefix != "" &&
			realpath(l.abs(dir)) == realpath(l.abs(prefix)) {
			return nil
		}
	}
	strays := l.strays(dir + "/")
	if len(strays) == 0 {
		return nil
	}
	return strayProblem(dir+"/"+configFile, isFile(l.abs(dir+"/"+configFile)), strays)
}

// gate refuses a config set it would have to guess about, before any value
// resolves.
func (l *loader) gate() {
	var reason string
	var lines []string
	for _, p := range []*gateProblem{l.projectProblem(), l.userProblem()} {
		if p == nil {
			continue
		}
		if reason == "" {
			reason = p.reason
		}
		lines = append(lines, p.text)
	}
	if reason != "" {
		l.fail(ExitUnreadable, reason, "%s", strings.Join(lines, "\npipeline-config: "))
	}
}

// ── Layers ──────────────────────────────────────────────────────────────────

type layers struct {
	project, user *object
	files         *object // the file layers merged, before profile and environment
	merged        *object
}

// loadLayers merges global < repo < projects.<slug> before profile selection,
// environment overrides and inferred values.
func (l *loader) loadLayers(projectPath, userPath string) layers {
	if l.run != nil {
		projectPath = l.beginRun(projectPath, userPath)
	}
	var project *object
	if projectPath != "" {
		v, err := l.parseProject(projectPath)
		if project = mapping(v); err != nil || project == nil {
			project = nil
			l.loadErrors = append(l.loadErrors, "project")
			l.warn("config %s could not be parsed (malformed JSON or not a mapping) -- "+
				"every key falls back to the user-level layer or its default", pyRepr(projectPath))
		}
	}
	project = l.guardProject(project, projectPath)
	user := l.loadUser(userPath, projectPath)
	files := deepMerge(deepMerge(user, project), l.userProject)
	if l.run != nil {
		files = l.mergeRun(files, user)
	}
	return layers{project: project, user: user, files: files}
}

// resolve applies the active profile, the environment and the inferences.
func (l *loader) resolve(ls *layers) {
	l.validateModelSources(ls.files, deepMerge(ls.user, l.userProject))
	merged := l.applyEnv(l.applyProfile(ls.files))
	if l.run != nil {
		merged = l.pinAvailability(merged)
	}
	merged = l.applyProfileCap(merged)
	if l.profile.active != "" {
		merged = withEntry(merged, "agents", "profile", l.profile.active)
	}
	if l.riskPolicy(merged) && mapping(merged.at("pipeline")).at("consolidate_roles") == nil {
		merged = withEntry(merged, "pipeline", "consolidate_roles", true)
	}
	ls.merged = merged
}

// withEntry returns o with section.key set, sharing everything else.
func withEntry(o *object, section, key string, v any) *object {
	body := mapping(o.at(section)).clone()
	body.set(key, v)
	out := o.clone()
	out.set(section, body)
	return out
}

func (l *loader) parseProject(path string) (any, error) {
	if l.run != nil {
		return l.parseSealed(path), nil
	}
	raw, err := os.ReadFile(l.abs(path))
	if err != nil {
		return nil, err
	}
	return parseJSON(raw, false)
}

// guardProject drops what a repository file may not hold.
func (l *loader) guardProject(project *object, path string) *object {
	what := "config " + pyRepr(path)
	if project == nil {
		return newObject()
	}
	project = l.checkAgents(l.dropSecrets(project, what), what)
	project = l.dropModelAllow(project, what)
	project = l.dropUserOnly(project, what)
	if project.has("projects") {
		project = project.clone()
		project.del("projects") // names nothing in a repository file
	}
	return project
}

func (l *loader) loadUser(path, projectPath string) *object {
	none := newObject()
	if path == "" {
		return none
	}
	full := l.abs(path)
	if projectPath != "" && realpath(full) == realpath(l.abs(projectPath)) {
		return none // one file is one layer
	}
	shown := pyRepr(path)
	if p := trustProblem(full, false); p != nil {
		l.warn("refusing global config %s: %s; %s -- using defaults", shown, p.why, p.fix)
		return none
	}
	var v any
	raw, _, err := readOwned(full)
	if err == nil {
		v, err = parseJSON(raw, l.run != nil)
	}
	if err != nil {
		l.loadErrors = append(l.loadErrors, "global")
		l.warn("user-level config %s unreadable or malformed (%s) -- ignoring it", shown, errorKind(err))
		return none
	}
	if v == nil {
		l.warn("user-level config %s is empty -- ignoring it", shown)
		return none
	}
	user := mapping(v)
	if user == nil {
		l.warn("user-level config %s must be a mapping -- ignoring it", shown)
		return none
	}
	if l.run != nil {
		l.checkSealedUser(user)
	}
	what := "user-level config " + shown
	// Scanned first: the scan bounds how deep the later walks can go.
	user = l.dropSecrets(user, what)
	user = l.dropRepoOnly(l.checkAgents(user, what), nil, shown)
	return l.takeProjects(user, path, shown)
}

// ── Secret-shaped values ────────────────────────────────────────────────────

type secretShape struct {
	label string
	rx    *regexp.Regexp
}

// secretShapes is the list in scripts/pipeline-secret-shapes.py, in its order.
// Its look-behind is spelled as an optional leading character here, and its
// look-ahead always holds after a greedy match, so it is left out.
var secretShapes = sync.OnceValue(func() []secretShape {
	list := []struct{ label, rx string }{
		{"a Slack token", `xox[abposr]-[A-Za-z0-9-]{8,}`},
		{"a Slack webhook URL", `hooks\.slack\.com/services/[A-Za-z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]{20,}`},
		{"a Discord webhook URL", `discord(?:app)?\.com/api/(?:v\p{Nd}+/)?webhooks/\p{Nd}+/[A-Za-z0-9_-]{20,}`},
		{"a Teams webhook URL", `office(?:365)?\.com/webhook(?:b2)?/[0-9A-Fa-f]{8}-[0-9A-Fa-f-]{20,}`},
		{"a GitHub token", `gh[pousr]_[A-Za-z0-9]{20,}`},
		{"a GitHub token", `github_pat_[A-Za-z0-9_]{20,}`},
		{"a GitLab token", `glpat-[A-Za-z0-9_-]{20,}`},
		{"an API key", `(?:^|[^A-Za-z0-9_-])sk-[A-Za-z0-9_-]{20,}`},
		{"an AWS access key", `AKIA[0-9A-Z]{16}`},
		{"a private key", `-----BEGIN [A-Z ]*PRIVATE KEY`},
		{"a Nostr secret key", `nsec1[02-9ac-hj-np-z]{16,}`},
	}
	out := make([]secretShape, len(list))
	for i, s := range list {
		out[i] = secretShape{s.label, regexp.MustCompile(s.rx)}
	}
	return out
})

// secretLabel says what kind of secret s looks like, or "". A value that starts
// "env:" is a reference and is never checked.
func secretLabel(s string) string {
	if strings.HasPrefix(s, "env:") {
		return ""
	}
	for _, shape := range secretShapes() {
		if shape.rx.MatchString(s) {
			return shape.label
		}
	}
	return ""
}

// dropSecrets copies a file layer without its secret-shaped strings and without
// anything nested or repeated past the bounds. A message names the key, never
// the value.
func (l *loader) dropSecrets(o *object, what string) *object {
	drop := func(where, why string) {
		if where == "vcs" || strings.HasPrefix(where, "vcs.") && slices.Contains(vcsKeys, where[len("vcs."):]) {
			l.vcsDropped = true
		}
		l.warn("%s: key %s %s -- ignoring it", what, cut(pyRepr(where), 80), why)
	}
	var scan func(v any, where string, depth int) (kept any, size int, ok bool)
	scan = func(v any, where string, depth int) (any, int, bool) {
		var out any
		size := 1
		switch x := v.(type) {
		case *object:
			if depth >= maxDepth {
				drop(where, "is nested too deeply")
				return nil, 0, false
			}
			m := newObject()
			for _, k := range x.names() {
				sub := k
				if where != "" {
					sub = where + "." + k
				}
				kept, n, ok := scan(x.vals[k], sub, depth+1)
				size += n
				if ok {
					m.set(k, kept)
				}
			}
			out = m
		case []any:
			if depth >= maxDepth {
				drop(where, "is nested too deeply")
				return nil, 0, false
			}
			list := []any{}
			for i, item := range x {
				kept, n, ok := scan(item, fmt.Sprintf("%s[%d]", where, i), depth+1)
				size += n
				if ok {
					list = append(list, kept)
				}
			}
			out = list
		case string:
			if label := secretLabel(x); label != "" {
				l.warn("%s: key %s holds %s; move the value to ~/.talos/.env and reference it as env:NAME -- ignoring it",
					what, cut(pyRepr(where), 80), label)
				return nil, 0, false
			}
			return x, 1, true
		default:
			return v, 1, true
		}
		if size > maxNodes {
			drop(where, "expands to too many values (nested too deep)")
			return nil, 0, false
		}
		return out, size, true
	}
	kept, _, ok := scan(o, "", 0)
	if !ok {
		return newObject()
	}
	return mapping(kept)
}

// ── Scope ───────────────────────────────────────────────────────────────────

// repoOnly reports a leaf that only the repository's own file may set: one that
// equals a repo-scoped template, is a scalar where such a template's mapping
// belongs, or sits below a template that ends in "*".
func repoOnly(parts []string) bool {
	for _, r := range schema().rows {
		if r.scope != "repo" {
			continue
		}
		if len(parts) > len(r.parts) && r.parts[len(r.parts)-1] != "*" {
			continue
		}
		n := min(len(parts), len(r.parts))
		if matchTemplate(r.parts[:n], parts[:n]) {
			return true
		}
	}
	return false
}

func (l *loader) dropRepoOnly(o *object, parts []string, shown string) *object {
	out := newObject()
	for _, k := range o.names() {
		v := o.vals[k]
		sub := append(slices.Clone(parts), k)
		if m := mapping(v); m != nil {
			// A mapping the drops emptied is not left behind.
			if kept := l.dropRepoOnly(m, sub, shown); kept.size() > 0 || m.size() == 0 {
				out.set(k, kept)
			}
			continue
		}
		if !repoOnly(sub) {
			out.set(k, v)
			continue
		}
		if v != nil {
			l.warn("user-level config %s: ignoring repo-only key %s (set it in the repo's config file, not the user-level one)",
				shown, cut(pyRepr(strings.Join(sub, ".")), 80))
		}
	}
	return out
}

// dropUserOnly removes the keys that are one choice per machine (scope "user"):
// they count only at the top level of the user-level file.
func (l *loader) dropUserOnly(o *object, what string) *object {
	for _, r := range schema().rows {
		if r.scope != "user" || len(r.parts) != 2 {
			continue
		}
		body := mapping(o.at(r.parts[0]))
		if !body.has(r.parts[1]) {
			continue
		}
		body = body.clone()
		body.del(r.parts[1])
		o = o.clone()
		o.set(r.parts[0], body)
		l.warn("%s: ignoring key '%s' (honoured from the user-level file's top level only)", what, r.key)
	}
	return o
}

// dropModelAllow removes agents.model_from_allow from a repository file: the
// list of hosts a model source may name is the user's own.
func (l *loader) dropModelAllow(o *object, what string) *object {
	const key = "model_from_allow"
	agents := mapping(o.at("agents"))
	if agents == nil {
		return o
	}
	agents = agents.clone()
	if agents.has(key) {
		agents.del(key)
		l.warn("%s: ignoring agents.%s (honoured from the user-level file only)", what, key)
	}
	if profiles := mapping(agents.at("profiles")); profiles != nil {
		profiles = profiles.clone()
		for _, name := range profiles.names() {
			body := mapping(profiles.vals[name])
			if !body.has(key) {
				continue
			}
			body = body.clone()
			body.del(key)
			profiles.set(name, body)
			l.warn("%s: ignoring agents.profiles.%s.%s (honoured from the user-level file only)",
				what, cut(pyRepr(name), 40), key)
		}
		agents.set("profiles", profiles)
	}
	out := o.clone()
	out.set("agents", agents)
	return out
}

// ── The per-project section of the user file ────────────────────────────────

// checkoutSlug is the map registry's owner/repo key for this checkout, or "". A
// linked worktree counts as the checkout it was cut from; a submodule is itself.
func (l *loader) checkoutSlug(userPath, top, common string) string {
	if top == "" {
		if top = l.gitText("rev-parse", "--show-toplevel"); top == "" {
			return ""
		}
	}
	top = l.abs(top)
	root := realpath(top)
	if !isDir(top + "/.git") {
		if common == "" {
			common = l.gitText("rev-parse", "--git-common-dir")
		}
		if common != "" {
			if common = realpath(l.abs(common)); filepath.Base(common) == ".git" {
				root = filepath.Dir(common)
			}
		}
	}
	index := filepath.Dir(l.abs(userPath)) + "/maps/index.json"
	if !exists(index) || l.run == nil && !isFile(index) {
		return ""
	}
	var raw []byte
	var err error
	if l.run != nil {
		raw, _, err = readOwned(index)
	} else {
		raw, err = os.ReadFile(index)
	}
	var v any
	if err == nil {
		v, err = parseJSON(raw, l.run != nil)
	}
	registry := mapping(v)
	if err != nil || registry == nil {
		if l.run != nil {
			l.reject("project-binding-unverified")
		}
		return ""
	}
	found := ""
	for _, slug := range sortedCopy(registry.names()) {
		entry, _ := mapping(registry.vals[slug]).at("root").(string)
		if entry == "" || realpath(l.abs(entry)) != root {
			continue
		}
		if l.run == nil {
			return slug // two entries for one root: the first one, every time
		}
		if found != "" || !validSlug(slug) {
			l.reject("project-binding-unverified")
		}
		found = slug
	}
	return found
}

func validSlug(slug string) bool {
	segments := strings.Split(slug, "/")
	if len(segments) < 2 {
		return false
	}
	for _, s := range segments {
		if s == "" || !allBytes(s, isNameByte) {
			return false
		}
	}
	return true
}

func isNameByte(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '_' || c == '-'
}

// takeProjects removes the user file's "projects" key, which names a layer and
// not a value, and keeps this checkout's section as that layer.
func (l *loader) takeProjects(user *object, userPath, shown string) *object {
	section, ok := user.get("projects")
	if !ok {
		return user
	}
	user = user.clone()
	user.del("projects")
	if section == nil || l.globalOnly {
		return user
	}
	projects := mapping(section)
	if projects == nil {
		l.warn("user-level config %s: projects must be a mapping of \"owner/repo\" slugs -- ignoring it", shown)
		return user
	}
	var slug string
	if l.run != nil {
		slug = l.run.slug
	} else {
		slug = l.checkoutSlug(userPath, "", "")
	}
	if slug == "" || !projects.has(slug) {
		return user
	}
	label := shown + ": projects." + cut(pyRepr(slug), 60)
	what := "user-level config " + label
	body := mapping(projects.vals[slug])
	if body == nil {
		l.warn("%s must be a mapping -- ignoring it", what)
		return user
	}
	body = l.dropSecrets(body, what)
	body = l.dropRepoOnly(l.checkAgents(body, what), nil, label)
	body = l.dropUserOnly(body, what)
	if body.has("projects") {
		l.warn("%s: projects is read one level deep only -- ignoring it", what)
		body = body.clone()
		body.del("projects")
	}
	if body.size() > 0 {
		l.userProject = body
		l.userProjectKey = "projects." + slug
	}
	return user
}

// ── Environment ─────────────────────────────────────────────────────────────

// applyEnv lays each key's environment variable, when set and not empty, over
// the merged files.
func (l *loader) applyEnv(o *object) *object {
	for _, r := range schema().rows {
		if r.env == "" || r.wildcard() {
			continue
		}
		if v := l.env[r.env]; v != "" {
			o = setPath(o, r.parts, v)
		}
	}
	return o
}

// setPath returns o with the value at parts set; a scalar in the way of the path
// gives place to a mapping.
func setPath(o *object, parts []string, v any) *object {
	out := o.clone()
	if len(parts) == 1 {
		out.set(parts[0], v)
	} else {
		out.set(parts[0], setPath(mapping(o.at(parts[0])), parts[1:], v))
	}
	return out
}

// ── LLM profiles ────────────────────────────────────────────────────────────

type profileState struct {
	aware     bool
	names     []string
	resolved  map[string]*object // agents.* as each profile sees it
	states    map[string]profileStatus
	requested string
	origin    string // where the active profile came from: env, config or fallback
	active    string
	mode      string
	skipped   []SkippedProfile
	max       *big.Int // the active profile's cap on issues.max_parallel
	capped    bool
}

type profileStatus struct {
	mode, runner string
	cli          bool
	reason       string // why it cannot be used, or ""
}

var (
	profileModes = []string{"native", "adapter", "inline"}
	runnerIDs    = []string{"claude", "pi", "codex", "gemini", "antigravity", "custom"}
)

// runnerProgram is the program a runner needs on PATH, or "".
func runnerProgram(runner string) string {
	switch runner {
	case "claude", "pi", "codex", "gemini":
		return runner
	case "antigravity":
		return "agy"
	}
	return ""
}

func validProfileName(name string) bool {
	if name == "" || len(name) > 32 || name[0] == '_' || name[0] == '-' {
		return false
	}
	return allBytes(name, func(c byte) bool { return isNameByte(c) && c != '.' })
}

func isMode(v any) bool {
	s, ok := v.(string)
	return ok && slices.Contains(profileModes, s)
}

// checkAgents ignores an agents value that is not a mapping, so it cannot erase
// the other layer's keys, and drops what a profile cannot hold.
func (l *loader) checkAgents(o *object, what string) *object {
	v := o.at("agents")
	if v == nil {
		return o
	}
	agents := mapping(v)
	if agents == nil {
		l.warn("%s: agents must be a mapping -- ignoring it", what)
		o = o.clone()
		o.del("agents")
		return o
	}
	agents = agents.clone()
	if mode := agents.at("mode"); mode != nil && !isMode(mode) {
		l.warn("%s: agents.mode must be native, adapter or inline -- got: %s -- ignoring it", what, cut(pyRepr(mode), 40))
		agents.del("mode")
	}
	if v := agents.at("profiles"); v != nil {
		if profiles := mapping(v); profiles != nil {
			agents.set("profiles", l.checkProfiles(profiles, what))
		} else {
			l.warn("%s: agents.profiles must be a mapping -- ignoring it", what)
			agents.del("profiles")
		}
	}
	o = o.clone()
	o.set("agents", agents)
	return o
}

func (l *loader) checkProfiles(profiles *object, what string) *object {
	out := newObject()
	for _, name := range profiles.names() {
		if !validProfileName(name) {
			l.warn("%s: ignoring profile name %s (1-32 characters of A-Z a-z 0-9 _ -, starting with a letter or digit)",
				what, cut(pyRepr(name), 40))
			continue
		}
		body := mapping(profiles.vals[name])
		if body == nil {
			l.warn("%s: agents.profiles.%s must be a mapping -- ignoring it", what, name)
			continue
		}
		if mode := body.at("mode"); mode != nil && !isMode(mode) {
			l.warn("%s: agents.profiles.%s.mode must be native, adapter or inline -- got: %s -- ignoring it",
				what, name, cut(pyRepr(mode), 40))
			body = body.clone()
			body.del("mode")
		}
		out.set(name, body)
	}
	return out
}

func runnerOf(agents *object) string {
	if s, _ := agents.at("runner").(string); s != "" {
		return s
	}
	return "claude"
}

// effectiveMode is agents.mode when set, else what agents.subagents, the runner
// and the harness decide.
func (l *loader) effectiveMode(agents *object) string {
	if mode := agents.at("mode"); isMode(mode) {
		return mode.(string)
	}
	sub := "auto"
	if v, ok := agents.get("subagents"); ok {
		sub = strings.ToLower(strip(pyStr(v)))
	}
	runner := runnerOf(agents)
	switch {
	case sub == "true":
		return "native"
	case sub != "false" && (l.harness == "claude-code" || l.harness == "unknown" && runner == "claude"):
		return "native"
	case runner == "pi":
		return "inline"
	}
	return "adapter"
}

func (l *loader) profileStatus(agents *object) profileStatus {
	st := profileStatus{mode: l.effectiveMode(agents), runner: runnerOf(agents)}
	if st.runner == "custom" {
		cmd := agents.at("runner_cmd")
		st.cli = truthy(cmd) && strip(pyStr(cmd)) != ""
	} else if program := runnerProgram(st.runner); program != "" {
		st.cli = l.findProgram(program, true) != ""
	}
	switch {
	case st.mode == "native" && l.harness != "claude-code" && l.harness != "unknown":
		st.reason = "mode-" + st.mode + "-unsupported-by-" + l.harness
	case st.cli:
	case st.runner == "custom":
		st.reason = "runner-custom-has-no-runner_cmd"
	default:
		st.reason = "runner-" + cut(safeName(st.runner), 20) + "-not-on-path"
	}
	return st
}

// safeName replaces every character a reason line may not carry.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && isNameByte(byte(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

func safeRole(role string) string { return cut(safeName(role), 40) }

type roleRef struct{ role, profile string }

// roleRefs lists the role entries that borrow another profile's connection.
func roleRefs(roles any) []roleRef {
	var out []roleRef
	m := mapping(roles)
	for _, role := range m.names() {
		if s, _ := mapping(m.vals[role]).at("profile").(string); strip(s) != "" {
			out = append(out, roleRef{role, strip(s)})
		}
	}
	return out
}

// checkRoleRefs refuses a role that borrows from a profile which is missing, is
// its own owner or points back: a role borrows a connection for one hop. It runs
// whatever the active profile is.
func (l *loader) checkRoleRefs(agents, profiles *object, names []string, active string) {
	type site struct {
		owner string
		ref   roleRef
	}
	var sites []site
	for _, ref := range roleRefs(agents.at("roles")) {
		sites = append(sites, site{active, ref})
	}
	for _, name := range names {
		for _, ref := range roleRefs(mapping(profiles.vals[name]).at("roles")) {
			sites = append(sites, site{name, ref})
		}
	}
	for _, s := range sites {
		role, target := safeRole(s.ref.role), s.ref.profile
		if !slices.Contains(names, target) {
			l.profileFail("role-profile-unknown", "role=%s name=%s valid=%s",
				role, cut(pyRepr(target), 40), joinOr(sortedCopy(names), "none"))
		}
		if target == s.owner {
			l.profileFail("role-profile-cycle", "role=%s name=%s owner=%s", role, target, s.owner)
		}
		for _, back := range roleRefs(mapping(profiles.vals[target]).at("roles")) {
			if back.role == s.ref.role && (back.profile == target || back.profile == s.owner) {
				l.profileFail("role-profile-cycle", "role=%s name=%s via=%s", role, target, back.profile)
			}
		}
	}
}

func joinOr(names []string, empty string) string {
	if len(names) == 0 {
		return empty
	}
	return strings.Join(names, ",")
}

// checkProfileCaps refuses a max_parallel that is not a positive integer in any
// profile, the active one or not.
func (l *loader) checkProfileCaps(profiles *object, names []string) {
	for _, name := range names {
		v, ok := mapping(profiles.vals[name]).get("max_parallel")
		if !ok {
			continue
		}
		if n, ok := wholeValue(v); !ok || n.Sign() < 1 {
			l.profileFail("profile-max-parallel-invalid", "key=agents.profiles.%s.max_parallel value=%s",
				safeRole(name), cut(pyRepr(v), 40))
		}
	}
}

func profileNames(profiles *object) []string {
	var names []string
	for _, name := range profiles.names() {
		if validProfileName(name) && mapping(profiles.vals[name]) != nil {
			names = append(names, name)
		}
	}
	return names
}

// overlayProfile is the base agents.* with a profile's keys on top. The roles
// merge role by role: a null drops that role, a mapping merges key by key.
func overlayProfile(base, profile *object) *object {
	out := base.clone()
	for _, k := range profile.names() {
		v := profile.vals[k]
		if k == "profile" || k == "profiles" {
			continue
		}
		own, roles := mapping(v), mapping(out.at(k))
		if k != "roles" || own == nil || roles == nil {
			out.set(k, v)
			continue
		}
		roles = roles.clone()
		for _, role := range own.names() {
			entry := own.vals[role]
			em, rm := mapping(entry), mapping(roles.at(role))
			switch {
			case entry == nil:
				roles.del(role)
			case em != nil && rm != nil:
				roles.set(role, deepMerge(rm, em))
			default:
				roles.set(role, entry)
			}
		}
		out.set(k, roles)
	}
	return out
}

func (l *loader) applyProfile(merged *object) *object {
	agents := mapping(merged.at("agents"))
	profiles := mapping(agents.at("profiles"))
	p := &l.profile
	names := profileNames(profiles)
	l.checkRoleRefs(agents, profiles, names, "")
	l.checkProfileCaps(profiles, names)

	requested, origin := strip(l.env["TALOS_PROFILE"]), "env"
	if requested == "" {
		s, _ := agents.at("profile").(string)
		requested, origin = strip(s), "config"
	}
	*p = profileState{names: names}
	if len(names) == 0 && requested == "" && l.harnessOrigin != "env" {
		return merged
	}
	base := agents.clone()
	base.del("profile")
	base.del("profiles")
	p.aware = true
	p.requested, p.origin = requested, origin
	p.mode = l.effectiveMode(base)
	p.resolved = map[string]*object{}
	p.states = map[string]profileStatus{}
	for _, name := range names {
		p.resolved[name] = overlayProfile(base, mapping(profiles.vals[name]))
		p.states[name] = l.profileStatus(p.resolved[name])
	}
	if requested == "" {
		return merged
	}
	if p.resolved[requested] == nil {
		l.profileFail("profile-unknown", "name=%s origin=%s valid=%s",
			cut(pyRepr(requested), 40), origin, joinOr(names, "none"))
	}
	active := l.selectProfile(requested)

	next := agents.clone()
	for _, k := range p.resolved[active].names() {
		if k != "max_parallel" { // belongs to the profile, never to agents.*
			next.set(k, p.resolved[active].vals[k])
		}
	}
	// Checked again with the active profile as owner: a role that names the
	// profile already running would borrow its own connection.
	l.checkRoleRefs(next, profiles, names, active)
	p.active = active
	if active != requested {
		p.origin = "fallback"
	}
	p.mode = p.states[active].mode
	if n, ok := wholeValue(mapping(profiles.vals[active]).at("max_parallel")); ok {
		p.max = n
	}
	out := merged.clone()
	out.set("agents", next)
	return out
}

// selectProfile walks the requested profile and its fallback profiles and takes
// the first usable one, noting why it passed over each of the others.
func (l *loader) selectProfile(requested string) string {
	p := &l.profile
	candidates := []string{requested}
	if fallback, ok := p.resolved[requested].at("fallback").([]any); ok {
		for _, v := range fallback {
			if name, _ := v.(string); name != requested && p.resolved[name] != nil {
				candidates = append(candidates, name)
			}
		}
	}
	if l.run != nil && !l.run.creating {
		pinned := l.pinString("active")
		if p.resolved[pinned] == nil {
			l.reject("")
		}
		candidates = []string{pinned}
	}
	var down map[string]downMark
	if len(candidates) > 1 {
		down = l.downConnections()
	}
	held := ""
	optional := l.run == nil && l.env["TALOS_PROFILE_RUNNER_OPTIONAL"] == "1"
	for _, name := range candidates {
		st := p.states[name]
		mark, marked := down[st.runner]
		if !marked {
			mark, marked = down["profile:"+name+":"+st.runner]
		}
		switch {
		case st.reason != "":
			p.skipped = append(p.skipped, SkippedProfile{name, st.reason})
			if !strings.HasPrefix(st.reason, "runner-") || !strings.HasSuffix(st.reason, "-not-on-path") {
				optional = false
			}
		case marked:
			if held == "" {
				held = name
			}
			p.skipped = append(p.skipped, SkippedProfile{name, "provider-down until=" + mark.until + " reason=" + mark.reason})
		default:
			return name
		}
	}
	if held != "" {
		// Every usable candidate is marked down: the mark is advisory, and a
		// stopped run is worse, so the first of them runs anyway.
		at := slices.Index(candidates, held)
		p.skipped = slices.DeleteFunc(p.skipped, func(s SkippedProfile) bool {
			return slices.Index(candidates, s.Name) >= at
		})
		return held
	}
	if optional {
		return requested // a caller that dispatches nothing needs no runner
	}
	reasons := make([]string, len(p.skipped))
	for i, s := range p.skipped {
		reasons[i] = s.Name + ":" + s.Reason
	}
	l.profileFail("profile-unusable", "requested=%s harness=%s skipped=%s",
		cut(pyRepr(requested), 40), l.harness, strings.Join(reasons, ","))
	return ""
}

// applyProfileCap lowers issues.max_parallel to the active profile's cap. It is
// a ceiling only: a smaller or unset value stays as it is.
func (l *loader) applyProfileCap(merged *object) *object {
	p := &l.profile
	if p.active == "" || p.max == nil {
		return merged
	}
	cur, ok := intValue(mapping(merged.at("issues")).at("max_parallel"))
	if !ok || cur.Cmp(p.max) <= 0 {
		return merged
	}
	p.capped = true
	return withEntry(merged, "issues", "max_parallel", normInt(p.max))
}

// ── Connections marked down ─────────────────────────────────────────────────

type downMark struct{ until, reason string }

var (
	markTime = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)
	})
	markProfile = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^profile:[A-Za-z0-9][A-Za-z0-9_-]{0,31}:([a-z]+)$`)
	})
)

// downConnections reads the marks the failover chain leaves in
// .talos/providers.json beside the common git directory. A mark is advisory: a
// missing or corrupt file means nothing is down.
func (l *loader) downConnections() map[string]downMark {
	r := l.git("rev-parse", "--git-common-dir")
	common := strings.TrimRight(string(r.out), "\n")
	if r.ran && r.code == 128 && !r.refused() {
		return nil // not a checkout
	}
	if !r.ok() || common == "" {
		l.partial("the provider-down marks were not read -- treating every runner as up")
		return nil
	}
	path := filepath.Dir(l.abs(common)) + "/.talos/providers.json"
	if !isFile(path) {
		return nil
	}
	raw, err := os.ReadFile(path)
	var v any
	if err == nil {
		v, err = parseJSON(raw, false)
	}
	kind := "ValueError"
	if err != nil {
		kind = errorKind(err)
	}
	marks := mapping(v)
	if marks == nil {
		l.note("pipeline-agent: [warn] %s unreadable or corrupt (%s) -- treating every runner as up", pyRepr(path), kind)
		return nil
	}
	down := map[string]downMark{}
	now := time.Now().UTC()
	for _, name := range marks.names() {
		entry := mapping(marks.vals[name])
		until, _ := entry.at("down_until").(string)
		if !markTime().MatchString(until) {
			continue
		}
		if t, err := time.Parse("2006-01-02T15:04:05Z", until); err != nil || !t.After(now) {
			continue
		}
		if slices.Contains(runnerIDs, name) {
			if entry.at("scope") == "bare" {
				continue // the bare runner's own mark says nothing of a profile
			}
		} else if m := markProfile().FindStringSubmatch(name); m == nil || !slices.Contains(runnerIDs, m[1]) {
			continue
		}
		reason := ""
		if v, ok := entry.get("reason"); ok {
			reason = pyStr(v)
		}
		down[name] = downMark{until, markReason(reason)}
	}
	return down
}

func markReason(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && (isNameByte(byte(r)) || r == ':') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return cut(b.String(), 60)
}

// ── Model sources ───────────────────────────────────────────────────────────

// validateModelSources stops the load over a model_from URL that could make a
// stage fetch from a host the user did not allow.
func (l *loader) validateModelSources(merged, userOnly *object) {
	allow := map[string]bool{}
	hosts, _ := mapping(userOnly.at("agents")).at("model_from_allow").([]any)
	for _, v := range hosts {
		if h, _ := v.(string); strip(h) != "" {
			allow[strings.ToLower(strip(h))] = true
		}
	}
	check := func(key string, v any) {
		if s, ok := v.(string); v == nil || ok && strip(s) == "" {
			return
		}
		if why := modelSourceProblem(v, allow); why != "" {
			l.profileFail("model-from-refused", "key=%s why=%s", cut(safeName(key), 80), why)
		}
	}
	agents := mapping(merged.at("agents"))
	check("agents.model_from", agents.at("model_from"))
	profiles := mapping(agents.at("profiles"))
	for _, name := range profiles.names() {
		check("agents.profiles."+name+".model_from", mapping(profiles.vals[name]).at("model_from"))
	}
}

// modelSourceProblem is "" for a URL that may be fetched. It splits the URL the
// way Python's urlsplit does, because the fetch goes through that, and refuses
// what the two could read differently.
func modelSourceProblem(v any, allow map[string]bool) string {
	const notAllowed = "host-not-allowed"
	url, ok := v.(string)
	if !ok {
		return "scheme"
	}
	url = strings.TrimLeftFunc(url, func(r rune) bool { return r <= ' ' })
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	scheme, rest, ok := strings.Cut(url, ":")
	if !ok || !validScheme(scheme) {
		scheme, rest = "", url
	}
	netloc := ""
	if after, ok := strings.CutPrefix(rest, "//"); ok {
		netloc = after
		if i := strings.IndexAny(after, "/?#"); i >= 0 {
			netloc = after[:i]
		}
	}
	host := netloc[strings.LastIndex(netloc, "@")+1:]
	if strings.ContainsAny(host, "[]") {
		inner, port, closed := strings.Cut(strings.TrimPrefix(host, "["), "]")
		addr, err := netip.ParseAddr(inner)
		if !strings.HasPrefix(host, "[") || !closed || err != nil || !addr.Is6() ||
			port != "" && !strings.HasPrefix(port, ":") {
			return notAllowed
		}
		host = inner
	} else {
		host, _, _ = strings.Cut(host, ":")
	}
	if scheme = strings.ToLower(scheme); scheme != "http" && scheme != "https" {
		return "scheme"
	}
	if strings.Contains(netloc, "@") {
		return "userinfo"
	}
	if !allBytes(netloc, func(c byte) bool { return c > ' ' && c < 0x7f && c != '\\' }) {
		return notAllowed
	}
	host = strings.ToLower(host)
	if host == "localhost" || host != "" && allow[host] {
		return ""
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
		return ""
	}
	return notAllowed
}

func validScheme(s string) bool {
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z') {
		return false
	}
	return allBytes(s, func(c byte) bool { return c == '+' || isNameByte(c) && c != '_' })
}
