//go:build darwin || linux

package lanes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/leases"
)

// GitEnv binds Git to the requested checkout and disables repository hooks and
// filesystem monitors. Return an invalid count rather than silently dropping
// malformed command-scope settings and running with another configuration.
func GitEnv(env []string) []string {
	return gitEnv(env, false)
}

// CommitEnv keeps the operator's commit hooks for an explicit docs commit.
// It never turns hooks back on if the caller disabled them.
func CommitEnv(env []string) []string {
	return gitEnv(env, true)
}

func gitEnv(env []string, hooks bool) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+5)
	count := 0
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_CONFIG_COUNT":
			n, err := strconv.ParseUint(value, 10, 31)
			if err != nil || n > uint64(len(env)/2) {
				return append(out, "GIT_CONFIG_COUNT=invalid")
			}
			count = int(n)
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CONFIG_PARAMETERS":
			continue
		default:
			out = append(out, entry)
		}
	}
	for _, setting := range [][2]string{{"core.hooksPath", os.DevNull}, {"core.fsmonitor", "false"}} {
		if hooks && setting[0] == "core.hooksPath" {
			continue
		}
		i := strconv.Itoa(count)
		out = append(out, "GIT_CONFIG_KEY_"+i+"="+setting[0], "GIT_CONFIG_VALUE_"+i+"="+setting[1])
		count++
	}
	return append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(count))
}

// Provider is what the package needs from the hosted service. Every method may
// fail; an answer that cannot be had is never read as "none".
type Provider interface {
	// PRHeadBranch is the head branch name of a pull request.
	PRHeadBranch(ctx context.Context, pr int) (string, error)
	// OpenPRHeads lists the head branch names of all open pull requests.
	OpenPRHeads(ctx context.Context) ([]string, error)
	// MergedPRs lists the merged pull requests of an issue.
	MergedPRs(ctx context.Context, issue int) ([]PullRequest, error)
}

// PullRequest is the head of one pull request.
type PullRequest struct {
	Branch string
	Head   string // full commit id
}

// Options configure a Repo. The zero value is the default configuration of
// v0.29.0.
type Options struct {
	BaseBranch     string         // base_branch; empty is origin's default branch, else main or master
	LanesDir       string         // run.lanes_dir, relative to the top level; empty is the top level's parent
	MaxLanes       int            // run.max_lanes; below 1 is 4
	StaleThreshold int            // execution.worktree_warn_threshold; below 1 is 10
	Forbidden      ForbiddenFiles // merge.forbidden_files and its two companions
	GuardedFiles   []string       // config files Restore never changes; nil is talos.pipeline.json at the top level
	Provider       Provider       // nil: the steps that need the hosted service return ErrNoProvider
	Env            []string       // environment of git and its hooks; nil is os.Environ()
	Warn           func(string)   // one line per call; nil drops them
}

// Repo is a checkout of a repository. Its methods act on that checkout as the
// current one, and through it on every worktree of the repository. A Repo holds
// no lock and no open file, and is safe for concurrent use.
type Repo struct {
	dir   string
	opts  Options
	extra []string // environment of one operation, such as a scratch index
}

var (
	// ErrNoProvider is returned where Options.Provider is needed and nil.
	ErrNoProvider = errors.New("lanes: no provider is configured")
	// ErrPRBranchUnread marks a failed provider lookup, not a refused branch
	// or a failure inspecting the local worktrees.
	ErrPRBranchUnread = errors.New("lanes: cannot read the head branch")
	// ErrPushFailed marks a commit that is kept locally because the push failed.
	ErrPushFailed = errors.New("lanes: push failed; the commit is kept locally")
)

// RefusedError is a step that was not taken because it could lose or publish
// something. Nothing was changed unless the reason says so.
type RefusedError struct {
	Op     string
	Reason string
}

func (e *RefusedError) Error() string { return "lanes: " + e.Op + ": " + e.Reason }

func refuse(op, format string, args ...any) error {
	return &RefusedError{Op: op, Reason: fmt.Sprintf(format, args...)}
}

// GitError is a git command that failed.
type GitError struct {
	Args   []string
	Code   int // -1 when git did not run or was killed
	Stderr string
	Err    error
}

func (e *GitError) Error() string {
	msg := "git " + strings.Join(e.Args, " ") + ": " + e.Err.Error()
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

func (e *GitError) Unwrap() error { return e.Err }

func gitCode(err error) int {
	var g *GitError
	if errors.As(err, &g) {
		return g.Code
	}
	return -1
}

// Open returns the Repo of a checkout. dir may be any directory inside it.
func Open(ctx context.Context, dir string, opts Options) (*Repo, error) {
	r := &Repo{dir: realPath(dir), opts: opts}
	if _, err := r.line(ctx, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("lanes: open %s: %w", dir, err)
	}
	if opts.BaseBranch != "" {
		if err := r.checkBranch(ctx, opts.BaseBranch); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Dir is the directory the Repo acts in, with links resolved.
func (r *Repo) Dir() string { return r.dir }

func (r *Repo) at(dir string) *Repo { return &Repo{dir: dir, opts: r.opts} }

func (r *Repo) withIndex(path string) *Repo {
	return &Repo{dir: r.dir, opts: r.opts, extra: []string{"GIT_INDEX_FILE=" + path}}
}

func (r *Repo) warn(format string, args ...any) {
	if r.opts.Warn != nil {
		r.opts.Warn(fmt.Sprintf(format, args...))
	}
}

// ── Git ─────────────────────────────────────────────────────────────────────

// Variables that would point git at another repository or change what a path
// means. Git reads only the directory it is given.
var droppedEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY",
	"GIT_NAMESPACE", "GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS",
}

func (r *Repo) environ() []string {
	env := r.opts.Env
	if env == nil {
		env = os.Environ()
	}
	kept := make([]string, 0, len(env)+2)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(droppedEnv, name) {
			kept = append(kept, kv)
		}
	}
	return append(kept, "GIT_TERMINAL_PROMPT=0")
}

func (r *Repo) getenv(name string) string {
	value := ""
	for _, kv := range r.environ() {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			value = v
		}
	}
	return value
}

// run executes git with an argument list, never through a shell. A done ctx
// asks git to stop with TERM, so that it removes its lock files.
func (r *Repo) run(ctx context.Context, stdin []byte, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(append(r.environ(), r.extra...), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	code := -1
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	}
	return stdout.Bytes(), &GitError{Args: args, Code: code, Stderr: strings.TrimSpace(stderr.String()), Err: err}
}

func (r *Repo) git(ctx context.Context, args ...string) ([]byte, error) {
	return r.run(ctx, nil, nil, args...)
}

// line is git's output without its final newlines.
func (r *Repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.git(ctx, args...)
	return strings.TrimRight(string(out), "\n"), err
}

// list is git's NUL-terminated output.
func (r *Repo) list(ctx context.Context, args ...string) ([]string, error) {
	out, err := r.git(ctx, args...)
	return splitNUL(out), err
}

// quiet runs git without the repository's hooks.
func (r *Repo) quiet(ctx context.Context, args ...string) (string, error) {
	return r.line(ctx, append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
}

// test is for the commands that answer with their status: 0 is yes, 1 is no, and
// anything else is an error.
func (r *Repo) test(ctx context.Context, args ...string) (bool, error) {
	_, err := r.git(ctx, args...)
	if err == nil {
		return true, nil
	}
	if gitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

func splitNUL(b []byte) []string {
	var out []string
	for _, item := range strings.Split(string(b), "\x00") {
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func joinNUL(items []string) []byte {
	var b bytes.Buffer
	for _, item := range items {
		b.WriteString(item)
		b.WriteByte(0)
	}
	return b.Bytes()
}

var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// commit resolves rev to a commit id, or "" when there is no such commit.
func (r *Repo) commit(ctx context.Context, rev string) (string, error) {
	return r.resolve(ctx, rev+"^{commit}")
}

func (r *Repo) resolve(ctx context.Context, rev string) (string, error) {
	id, err := r.line(ctx, "rev-parse", "--quiet", "--verify", rev)
	if err != nil {
		if gitCode(err) >= 0 {
			return "", nil
		}
		return "", err
	}
	return id, nil
}

func (r *Repo) top(ctx context.Context) (string, error) {
	return r.line(ctx, "rev-parse", "--show-toplevel")
}

// branch is the checked-out branch, or "" on a detached HEAD.
func (r *Repo) branch(ctx context.Context) (string, error) {
	name, err := r.line(ctx, "symbolic-ref", "-q", "--short", "HEAD")
	if gitCode(err) == 1 {
		return "", nil
	}
	return name, err
}

// gitPath is a file of this worktree's git directory, absolute.
func (r *Repo) gitPath(ctx context.Context, name string) (string, error) {
	path, err := r.line(ctx, "rev-parse", "--git-path", name)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.dir, path)
	}
	return path, nil
}

// commonDir is the git directory that every worktree of the repository shares.
func (r *Repo) commonDir(ctx context.Context) (string, error) {
	path, err := r.line(ctx, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.dir, path)
	}
	return realPath(path), nil
}

// StateDir is <git common dir>/talos, where run state lives outside every
// checkout. It is made with mode 0700 when absent.
func (r *Repo) StateDir(ctx context.Context) (string, error) {
	common, err := r.commonDir(ctx)
	if err != nil {
		return "", err
	}
	state := filepath.Join(common, "talos")
	if isDir(state) {
		return state, nil
	}
	if err := os.Mkdir(state, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return state, nil
}

func (r *Repo) checkBranch(ctx context.Context, name string) error {
	if name == "" || strings.HasPrefix(name, "-") {
		return refuse("branch", "%q is not a valid branch name", name)
	}
	if _, err := r.git(ctx, "check-ref-format", "refs/heads/"+name); err != nil {
		return refuse("branch", "%q is not a valid branch name", name)
	}
	return nil
}

func checkIssue(n int) error {
	if n < 1 || n > 999_999_999 {
		return refuse("issue", "%d is not an issue number", n)
	}
	return nil
}

// defaultBranch is origin's default branch as "origin/<name>", else a local main
// or master, else "".
func (r *Repo) defaultBranch(ctx context.Context) (string, error) {
	ref, err := r.line(ctx, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
	if err == nil && ref != "" {
		return ref, nil
	}
	if err != nil && gitCode(err) < 0 {
		return "", err
	}
	for _, name := range []string{"main", "master"} {
		id, err := r.commit(ctx, "refs/heads/"+name)
		if err != nil {
			return "", err
		}
		if id != "" {
			return name, nil
		}
	}
	return "", nil
}

// baseBranch is the configured base branch, else the default one, or "".
func (r *Repo) baseBranch(ctx context.Context) (string, error) {
	if r.opts.BaseBranch != "" {
		return r.opts.BaseBranch, nil
	}
	name, err := r.defaultBranch(ctx)
	return strings.TrimPrefix(name, "origin/"), err
}

func (r *Repo) fetchBranch(ctx context.Context, branch string) error {
	_, err := r.git(ctx, "fetch", "-q", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	return err
}

// unpushed reports whether rev has a commit that no remote-tracking ref has.
func (r *Repo) unpushed(ctx context.Context, rev string) (bool, error) {
	out, err := r.line(ctx, "rev-list", "--max-count=1", rev, "--not", "--remotes")
	return out != "", err
}

// unreferenced reports whether rev has a commit that no ref of any kind has.
func (r *Repo) unreferenced(ctx context.Context, rev string) (bool, error) {
	out, err := r.line(ctx, "rev-list", "--max-count=1", rev, "--not", "--glob=refs/*")
	return out != "", err
}

// ── Branch names ────────────────────────────────────────────────────────────

// The prefixes of a pipeline branch, <prefix>/issue-<N>-<slug>.
const branchPrefixes = `(?:fix|feat|refactor|chore|docs|test|perf|ci|build|style)`

var (
	issueBranchForm = regexp.MustCompile(`^` + branchPrefixes + `/issue-([0-9]+)-`)
	issueTailForm   = regexp.MustCompile(`^` + branchPrefixes + `/issue-([0-9]+)(?:-|$)`)
	issueDirForm    = regexp.MustCompile(`issue-([0-9]+)`)
)

func issueIn(form *regexp.Regexp, s string) int {
	m := form.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func issueRef(kind string, issue int, rest string) string {
	return "refs/talos/" + kind + "/" + strconv.Itoa(issue) + "/" + rest
}

// ── Listing ─────────────────────────────────────────────────────────────────

// Worktree is one record of `git worktree list`.
type Worktree struct {
	Path   string
	Head   string
	Branch string // short name; empty on a detached HEAD
	Main   bool   // the first record: never removed
	Issue  int    // the issue it belongs to; 0 when that is not known
}

// Worktrees lists every worktree of the repository, the main one first.
func (r *Repo) Worktrees(ctx context.Context) ([]Worktree, error) {
	sep := "\x00"
	out, err := r.git(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		sep = "\n" // git before 2.36
		if out, err = r.git(ctx, "worktree", "list", "--porcelain"); err != nil {
			return nil, err
		}
	}
	var trees []Worktree
	for _, field := range strings.Split(string(out), sep) {
		key, value, _ := strings.Cut(field, " ")
		if key == "worktree" {
			trees = append(trees, Worktree{Path: value, Main: len(trees) == 0})
			continue
		}
		if len(trees) == 0 {
			continue
		}
		last := &trees[len(trees)-1]
		switch key {
		case "HEAD":
			last.Head = value
		case "branch":
			last.Branch = strings.TrimPrefix(value, "refs/heads/")
		}
	}
	if len(trees) == 0 {
		return nil, refuse("worktrees", "git listed none")
	}
	for i := range trees {
		trees[i].Issue = worktreeIssue(trees[i])
	}
	return trees, nil
}

// worktreeIssue reads the issue from the directory name, the branch, or the tag
// file, in that order.
func worktreeIssue(w Worktree) int {
	if n := issueIn(issueDirForm, filepath.Base(w.Path)); n != 0 {
		return n
	}
	if n := issueIn(issueBranchForm, w.Branch); n != 0 {
		return n
	}
	data, err := readSmall(filepath.Join(w.Path, ".talos", "env"), 64<<10)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "TALOS_ISSUE_NUMBER="); ok {
			if n, err := strconv.ParseUint(value, 10, 31); err == nil && n > 0 {
				return int(n)
			}
		}
	}
	return 0
}

// inside is true when dir is the current checkout or a directory above it.
func (r *Repo) inside(dir string) bool {
	if within(realPath(dir), r.dir) {
		return true
	}
	here, err := os.Getwd()
	return err == nil && within(realPath(dir), realPath(here))
}

// within is true when path is dir or below it. Both are resolved.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func isLaneHome(path string) bool { return isRegular(filepath.Join(path, homeMarker)) }

// Listing is the answer of List.
type Listing struct {
	Worktrees []Worktree // those of an issue branch or an agent session
	Stale     int        // how many of them are no lane home and not the current checkout
	Warn      bool       // Stale is over Options.StaleThreshold
}

// List returns the worktrees on an issue branch and those an agent harness made
// (branch worktree-agent-<hash>).
func (r *Repo) List(ctx context.Context) (Listing, error) {
	trees, err := r.Worktrees(ctx)
	if err != nil {
		return Listing{}, err
	}
	var listing Listing
	for _, w := range trees {
		if issueIn(issueBranchForm, w.Branch) == 0 && !strings.HasPrefix(w.Branch, "worktree-agent-") {
			continue
		}
		listing.Worktrees = append(listing.Worktrees, w)
		if !isLaneHome(w.Path) && !r.inside(w.Path) {
			listing.Stale++
		}
	}
	limit := r.opts.StaleThreshold
	if limit < 1 {
		limit = 10
	}
	listing.Warn = listing.Stale > limit
	return listing, nil
}

// WorktreeStatus counts what the repository holds.
type WorktreeStatus struct {
	Worktrees int   // all but the main one
	Dirty     int   // those with changes, or that git cannot read
	Branches  int   // local branches
	Bytes     int64 // disk use of .talos/worktrees and the legacy .claude/worktrees
}

// Status counts worktrees, dirty ones and local branches.
func (r *Repo) Status(ctx context.Context) (WorktreeStatus, error) {
	trees, err := r.Worktrees(ctx)
	if err != nil {
		return WorktreeStatus{}, err
	}
	var status WorktreeStatus
	for _, w := range trees[1:] {
		status.Worktrees++
		if !isDir(w.Path) {
			continue
		}
		if out, err := r.at(w.Path).git(ctx, "status", "--porcelain"); err != nil || len(out) > 0 {
			status.Dirty++
		}
	}
	heads, err := r.line(ctx, "for-each-ref", "--format=%(refname)", "refs/heads/")
	if err != nil {
		return WorktreeStatus{}, err
	}
	status.Branches = len(strings.Fields(heads))
	for _, root := range []string{".talos", ".claude"} {
		status.Bytes += diskUse(filepath.Join(trees[0].Path, root, "worktrees"))
	}
	return status, nil
}

func diskUse(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok {
				total += int64(stat.Blocks) * 512
			}
		}
		return nil
	})
	return total
}

// ── Removal ─────────────────────────────────────────────────────────────────

// Preserved is a worktree that was left alone, and why.
type Preserved struct {
	Worktree
	Reason string
}

// SavedRef names work that is under a local ref.
type SavedRef struct {
	Ref    string
	Commit string
	Why    string
}

// RemoveResult is what Remove did.
type RemoveResult struct {
	Removed   []Worktree
	Deleted   []string // git's sentence on each branch that went with its worktree
	Preserved []Preserved
	Saved     []SavedRef // saved work that no Restore came back for, moved under refs/talos/kept
}

func (r *Repo) worktreeLock(ctx context.Context, fn func(context.Context) error) error {
	common, err := r.commonDir(ctx)
	if err != nil {
		return err
	}
	return WithLock(ctx, filepath.Join(common, "talos-worktree"), 10*time.Second, func(s string) { r.warn("%s", s) }, fn)
}

// Remove removes every worktree of an issue whose pull request has merged, and
// its local branch. A lane home, the current checkout, and a worktree that is in
// use, dirty, unpushed or unreadable are preserved.
func (r *Repo) Remove(ctx context.Context, issue int) (RemoveResult, error) {
	var result RemoveResult
	if err := checkIssue(issue); err != nil {
		return result, err
	}
	err := r.worktreeLock(ctx, func(ctx context.Context) error {
		trees, err := r.Worktrees(ctx)
		if err != nil {
			return err
		}
		for _, w := range trees {
			if w.Main || w.Issue != issue {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if reason := r.removeOne(ctx, w, trees); reason != "" {
				result.Preserved = append(result.Preserved, Preserved{w, reason})
				continue
			}
			result.Removed = append(result.Removed, w)
			if left, err := r.commit(ctx, "refs/heads/"+w.Branch); w.Branch != "" && err == nil && left == "" {
				result.Deleted = append(result.Deleted, r.deletedBranch(ctx, w.Branch, w.Head))
			}
		}
		r.tidy(ctx, trees[0].Path)
		if len(result.Removed) > 0 {
			// The handoff goes with the worktree it described.
			if dir, err := r.handoffDir(ctx); err == nil {
				for _, suffix := range []string{".json", ".baseline", ".dirty"} {
					_ = os.Remove(filepath.Join(dir, strconv.Itoa(issue)+suffix))
				}
			} else {
				r.warn("lanes: the handoff of #%d is left in place: %v", issue, err)
			}
		}
		result.Saved, err = r.keepSaved(ctx, issue)
		return err
	})
	return result, err
}

// removeOne removes one worktree and its branch, or says why it is preserved.
func (r *Repo) removeOne(ctx context.Context, w Worktree, all []Worktree) string {
	switch {
	case isLaneHome(w.Path):
		return "lane-home"
	case r.inside(w.Path):
		return "current-checkout"
	}
	if w.Branch != "" {
		base, err := r.baseBranch(ctx)
		if err != nil || base == "" || w.Branch == base || w.Branch == "main" || w.Branch == "master" {
			return "protected-branch"
		}
	}
	if isDir(w.Path) {
		if reason := r.preserveReason(ctx, w, all); reason != "" {
			return reason
		}
	} else if _, err := os.Lstat(w.Path); !errors.Is(err, fs.ErrNotExist) {
		return "status-failed"
	} else if lost, err := r.unpushed(ctx, w.Head); err != nil || lost {
		return "unpushed"
	}
	if err := r.removeTree(ctx, w.Path); err != nil {
		return "remove-failed"
	}
	if w.Branch != "" {
		if err := r.deleteBranch(ctx, w.Branch, w.Head); err != nil {
			r.warn("lanes: branch %s is kept: %v", w.Branch, err)
		}
	}
	return ""
}

// preserveReason is the one gate before a worktree is deleted. Whatever cannot
// be read counts against it. all is the current list of worktrees.
func (r *Repo) preserveReason(ctx context.Context, w Worktree, all []Worktree) string {
	if busy := r.at(w.Path).InUse(ctx); busy.Held() {
		return busy.Reason
	}
	if hasNested(w, all) {
		return "nested"
	}
	status, err := r.at(w.Path).git(ctx, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return "status-failed"
	}
	var reasons []string
	if len(status) > 0 {
		reasons = append(reasons, "dirty")
	}
	if r.ahead(ctx, w) {
		reasons = append(reasons, "unpushed")
	}
	return strings.Join(reasons, ",")
}

// hasNested is true when another worktree lies under w's directory. Git's status
// does not show it, and removing w would delete it with its work.
func hasNested(w Worktree, all []Worktree) bool {
	return slices.ContainsFunc(all, func(o Worktree) bool { return o.Path != w.Path && within(w.Path, o.Path) })
}

// ahead reports whether the worktree's HEAD has commits that its upstream, or
// without one the default branch, lacks. A detached HEAD is ahead when no ref has
// its commits. Anything that cannot be told is ahead.
func (r *Repo) ahead(ctx context.Context, w Worktree) bool {
	if w.Branch == "" {
		lost, err := r.at(w.Path).unreferenced(ctx, "HEAD")
		return err != nil || lost
	}
	ref := "refs/heads/" + w.Branch
	base, err := r.line(ctx, "for-each-ref", "--format=%(upstream)", ref)
	if err != nil {
		return true
	}
	if base != "" {
		if id, err := r.commit(ctx, base); err != nil {
			return true
		} else if id == "" {
			base = "" // deleted on the remote and pruned
		}
	}
	if base == "" {
		if base, err = r.defaultBranch(ctx); err != nil || base == "" {
			return true
		}
		if base == w.Branch {
			return false
		}
		if short, ok := strings.CutPrefix(base, "origin/"); ok {
			base = "refs/remotes/origin/" + short
		} else {
			base = "refs/heads/" + base
		}
	}
	count, err := r.line(ctx, "rev-list", "--count", base+".."+ref)
	return err != nil || count != "0"
}

// removeTree has git remove a worktree. It is never forced on a directory that
// exists: git checks once more that nothing in it would be lost, which closes the
// gap after our own check.
func (r *Repo) removeTree(ctx context.Context, path string) error {
	if !isDir(path) {
		_, err := r.git(ctx, "worktree", "remove", "--force", path)
		return err
	}
	_, err := r.git(ctx, "worktree", "remove", path)
	return err
}

// deleteBranch deletes a local branch that is still at tip and that no worktree
// has checked out or is rebasing.
func (r *Repo) deleteBranch(ctx context.Context, branch, tip string) error {
	trees, err := r.Worktrees(ctx)
	if err != nil {
		return err
	}
	for _, w := range trees {
		if w.Branch == branch {
			return refuse("delete "+branch, "it is checked out at %s", w.Path)
		}
		if w.Branch != "" || !isDir(w.Path) {
			continue
		}
		for _, name := range []string{"rebase-merge/head-name", "rebase-apply/head-name"} {
			path, err := r.at(w.Path).gitPath(ctx, name)
			if err != nil {
				return err
			}
			if data, err := readSmall(path, 4096); err == nil && strings.TrimSpace(string(data)) == "refs/heads/"+branch {
				return refuse("delete "+branch, "it is being rebased at %s", w.Path)
			}
		}
	}
	if _, err := r.quiet(ctx, "update-ref", "--no-deref", "-d", "refs/heads/"+branch, tip); err != nil {
		return err
	}
	// A branch without tracking configuration has no section to remove.
	_, _ = r.git(ctx, "config", "--local", "--remove-section", "branch."+branch)
	return nil
}

// tidy prunes records of worktrees that are gone, and the legacy worktree root
// once it is empty.
func (r *Repo) tidy(ctx context.Context, main string) {
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		r.warn("lanes: %v", err)
	}
	_ = syscall.Rmdir(filepath.Join(main, ".claude", "worktrees"))
}

// SweepOptions change what Sweep may do.
type SweepOptions struct {
	// AllLanes sweeps although several lane homes share the repository. Without
	// it such a sweep does nothing: it could delete another lane's worktree.
	AllLanes bool
	// Leases supplies the run's clock and reclaim policy for the clone's
	// ledger. Without one, use the checkout's ledger and the default policy.
	Leases *leases.Store
}

// SweepResult is what Sweep did.
type SweepResult struct {
	Removed        []Worktree
	Preserved      []Preserved
	Branches       []string // merged local branches that were deleted
	Freed          int64    // bytes
	LanesShared    bool     // nothing was swept: see SweepOptions.AllLanes
	BranchesUnread bool     // open pull requests could not be listed, so nothing was swept
}

// Sweep removes idle, tagged Talos worktrees and merged issue branches. The
// caller's issue list and every open PR (any base or fork) protect both.
func (r *Repo) Sweep(ctx context.Context, open []int, opts SweepOptions) (SweepResult, error) {
	var result SweepResult
	err := r.worktreeLock(ctx, func(ctx context.Context) error {
		trees, err := r.Worktrees(ctx)
		if err != nil {
			return err
		}
		homes := 0
		for _, w := range trees {
			if isLaneHome(w.Path) {
				homes++
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if homes > 1 && !opts.AllLanes {
			result.LanesShared = true
			return nil
		}
		var heads []string
		if r.opts.Provider == nil {
			err = ErrNoProvider
		} else {
			heads, err = r.opts.Provider.OpenPRHeads(ctx)
		}
		if err != nil {
			result.BranchesUnread = true
			r.warn("lanes: sweep: the open pull requests could not be listed, nothing is deleted")
			return ctx.Err()
		}
		keep := make(map[int]bool, len(open)+len(heads))
		for _, n := range open {
			keep[n] = true
		}
		for _, head := range heads {
			if n := issueIn(issueTailForm, head); n != 0 {
				keep[n] = true
			}
		}
		origin, err := r.defaultBranch(ctx)
		if err != nil {
			return err
		}
		origin = strings.TrimPrefix(origin, "origin/")
		base := r.opts.BaseBranch
		if base == "" {
			base = origin
		}
		if base == "" {
			return refuse("sweep", "cannot determine the base branch")
		}
		path, err := leases.LedgerPath(r.dir, nil)
		if err != nil {
			return err
		}
		store := opts.Leases
		if store == nil {
			store, err = leases.Open(leases.Options{Path: path, Now: time.Now, OtherUsersLive: true})
			if err != nil {
				return err
			}
		} else if store.Path() != path {
			return refuse("sweep", "lease ledger belongs to another checkout")
		}
		s := sweepScope{store, keep, base, origin}
		for _, w := range trees[1:] {
			if err := ctx.Err(); err != nil {
				return err
			}
			reason, freed := r.sweepOne(ctx, w, trees, s)
			if reason != "" {
				result.Preserved = append(result.Preserved, Preserved{w, reason})
				continue
			}
			result.Freed += freed
			result.Removed = append(result.Removed, w)
		}
		// Never run a blanket git worktree prune here: it also drops records
		// of unavailable, unrelated checkouts.
		return r.sweepBranches(ctx, &result, s)
	})
	return result, err
}

type sweepScope struct {
	store        *leases.Store
	keep         map[int]bool
	base, origin string
}

func (s sweepScope) protected(branch string) bool {
	return branch == s.base || branch == s.origin || branch == "main" || branch == "master"
}

// A name containing issue-N alone is not a grant to delete a checkout.
// Require the tag we wrote, at the original path, agreeing with the branch.
func (r *Repo) sweepOne(ctx context.Context, w Worktree, all []Worktree, s sweepScope) (string, int64) {
	switch {
	case isLaneHome(w.Path):
		return "lane-home", 0
	case r.inside(w.Path):
		return "current-checkout", 0
	case s.keep[w.Issue]:
		return "open", 0
	case s.protected(w.Branch):
		return "protected-branch", 0
	case checkIssue(w.Issue) != nil || issueIn(issueBranchForm, w.Branch) != w.Issue:
		return "unmanaged", 0
	}
	dir := filepath.Join(w.Path, ".talos")
	if realPath(dir) != dir {
		return "unmanaged", 0
	}
	tag, err := readSmall(filepath.Join(dir, "env"), 64<<10)
	if err != nil || string(tag) != fmt.Sprintf("TALOS_ISSUE_NUMBER=%d\nTALOS_WORKTREE_PATH=%s\n", w.Issue, w.Path) {
		return "unmanaged", 0
	}
	tree := r.at(w.Path)
	if ignored, err := tree.test(ctx, "check-ignore", "-q", "--", ".talos/env"); err != nil || !ignored {
		return "unmanaged", 0
	}
	if reason := r.preserveReason(ctx, w, all); reason != "" {
		return reason, 0
	}
	if lost, err := r.unpushed(ctx, w.Head); err != nil || lost {
		return "unpushed", 0
	}
	size := diskUse(w.Path)
	// Network reads and the potentially expensive scan are over. Recheck
	// identity, writers and lease at removal, and never force Git past dirt.
	var ran bool
	err = withDirLock(ctx, w.Path, func() error {
		// ClaimLane publishes under the same directory lock. Do not wait
		// for that lock while holding the clone-wide lease ledger.
		if isLaneHome(w.Path) || readClaim(filepath.Join(w.Path, claimName)).exists {
			return refuse("sweep", "claimed")
		}
		var err error
		ran, err = s.store.WithUnleased(ctx, int64(w.Issue), func() error {
			branch, err := tree.line(ctx, "symbolic-ref", "-q", "HEAD")
			if err != nil || branch != "refs/heads/"+w.Branch {
				return refuse("sweep", "checkout changed")
			}
			if tip, err := tree.commit(ctx, "HEAD"); err != nil || tip != w.Head {
				return refuse("sweep", "head changed")
			}
			if tree.InUse(ctx).Held() {
				return refuse("sweep", "claimed")
			}
			_, err = r.git(ctx, "worktree", "remove", w.Path)
			return err
		})
		return err
	})
	if err != nil {
		return "remove-failed", 0
	}
	if !ran {
		return "leased", 0
	}
	return "", size
}

// A remote-tracking copy of an issue branch is not evidence of a merge.
// Require inclusion on the base or a merged PR at the exact tip.
func (r *Repo) sweepBranches(ctx context.Context, result *SweepResult, s sweepScope) error {
	out, err := r.line(ctx, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads/")
	if err != nil {
		return err
	}
	for line := range strings.Lines(out) {
		tip, ref, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		branch := strings.TrimPrefix(ref, "refs/heads/")
		issue := issueIn(issueBranchForm, branch)
		if !ok || checkIssue(issue) != nil || s.protected(branch) || s.keep[issue] {
			continue
		}
		// A checked-out branch is never a deletion candidate. In particular,
		// don't look up a remote merge for a busy or dirty worktree.
		if slices.ContainsFunc(result.Preserved, func(p Preserved) bool { return p.Branch == branch }) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		merged, err := r.test(ctx, "merge-base", "--is-ancestor", tip, "refs/remotes/origin/"+s.base)
		if (err != nil || !merged) && !r.mergedAt(ctx, issue, branch, tip) {
			continue
		}
		ran, err := s.store.WithUnleased(ctx, int64(issue), func() error {
			return r.deleteBranch(ctx, branch, tip)
		})
		if ran && err == nil {
			result.Branches = append(result.Branches, branch)
		}
	}
	return ctx.Err()
}

func (r *Repo) mergedAt(ctx context.Context, issue int, branch, tip string) bool {
	merged, err := r.opts.Provider.MergedPRs(ctx, issue)
	return err == nil && slices.Contains(merged, PullRequest{Branch: branch, Head: tip})
}

// ── Creation ────────────────────────────────────────────────────────────────

// ignoreInTree adds patterns to info/exclude, so that no `git add -A` commits
// Talos's own files. Without patterns it adds the three every checkout needs. It
// never touches a tracked file.
func (r *Repo) ignoreInTree(ctx context.Context, patterns ...string) error {
	if len(patterns) == 0 {
		patterns = []string{".talos/", homeMarker, autoMarker}
	}
	common, err := r.commonDir(ctx)
	if err != nil {
		return err
	}
	info := filepath.Join(common, "info")
	if err := os.MkdirAll(info, 0o777); err != nil {
		return err
	}
	path := filepath.Join(info, "exclude")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	present := strings.Split(string(data), "\n")
	var add strings.Builder
	if len(data) > 0 && data[len(data)-1] != '\n' {
		add.WriteByte('\n') // or the first pattern would merge into the last rule
	}
	missing := false
	for _, pattern := range patterns {
		if !slices.Contains(present, pattern) {
			missing = true
			add.WriteString(pattern + "\n")
		}
	}
	if !missing {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	_, err = f.WriteString(add.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// writeTag records the issue of the worktree at the top level this Repo is in.
func (r *Repo) writeTag(ctx context.Context, issue int) error {
	if err := r.ignoreInTree(ctx); err != nil {
		return err
	}
	dir := filepath.Join(r.dir, ".talos")
	if err := os.Mkdir(dir, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	// A branch could hold a link by that name, leading out of the checkout.
	if info, err := os.Lstat(dir); err != nil {
		return err
	} else if !info.IsDir() {
		return refuse("tag", "%s is not a directory", dir)
	}
	tag := fmt.Sprintf("TALOS_ISSUE_NUMBER=%d\nTALOS_WORKTREE_PATH=%s\n", issue, r.dir)
	return replaceFile(filepath.Join(dir, "env"), []byte(tag), 0o666)
}

// Tag records that the current checkout belongs to an issue, so that Remove and
// Sweep know it. The main worktree is refused: a tag would make it disposable.
func (r *Repo) Tag(ctx context.Context, issue int) error {
	if err := checkIssue(issue); err != nil {
		return err
	}
	return r.worktreeLock(ctx, func(ctx context.Context) error {
		top, err := r.top(ctx)
		if err != nil {
			return err
		}
		trees, err := r.Worktrees(ctx)
		if err != nil {
			return err
		}
		if realPath(trees[0].Path) == realPath(top) {
			return refuse("tag", "refusing to tag the main worktree -- this would make the orchestrator's own checkout look like a disposable issue worktree to remove/sweep")
		}
		return r.at(top).writeTag(ctx, issue)
	})
}

func worktreeDir(root, branch string) string {
	return filepath.Join(root, ".talos", "worktrees", strings.ReplaceAll(branch, "/", "-"))
}

// Create makes a worktree for an issue on a new branch off the default branch and
// returns its path, .talos/worktrees/<branch with "-" for "/"> in the current
// checkout.
func (r *Repo) Create(ctx context.Context, issue int, branch string) (string, error) {
	if err := checkIssue(issue); err != nil {
		return "", err
	}
	if err := r.checkBranch(ctx, branch); err != nil {
		return "", err
	}
	path := worktreeDir(r.dir, branch)
	err := r.worktreeLock(ctx, func(ctx context.Context) error {
		base, err := r.defaultBranch(ctx)
		if err != nil {
			return err
		}
		if base == "" {
			return refuse("create", "there is no origin/HEAD and no local main or master")
		}
		if lexists(path) {
			return refuse("create", "%s already exists", path)
		}
		// Best effort: an unreachable origin leaves the base as it was last seen.
		_, _ = r.git(ctx, "fetch", "-q", "origin", strings.TrimPrefix(base, "origin/"))
		if _, err := r.git(ctx, "worktree", "add", "-q", "-b", branch, path, base); err != nil {
			return err
		}
		return r.at(path).writeTag(ctx, issue)
	})
	if err != nil {
		return "", err
	}
	return path, nil
}

func (r *Repo) prHead(ctx context.Context, pr int) (string, error) {
	if r.opts.Provider == nil {
		return "", ErrNoProvider
	}
	branch, err := r.opts.Provider.PRHeadBranch(ctx, pr)
	if err != nil {
		return "", fmt.Errorf("%w of pull request %d: %w", ErrPRBranchUnread, pr, err)
	}
	return branch, r.checkBranch(ctx, branch)
}

// PRWorktree returns a worktree on the head branch of a pull request. One that
// has the branch already is used as it is; otherwise one is made from origin's
// branch. A local branch that has diverged is refused, and nothing is left.
func (r *Repo) PRWorktree(ctx context.Context, issue, pr int) (string, error) {
	if err := checkIssue(issue); err != nil {
		return "", err
	}
	path := ""
	err := r.worktreeLock(ctx, func(ctx context.Context) error {
		branch, err := r.prHead(ctx, pr)
		if err != nil {
			return err
		}
		trees, err := r.Worktrees(ctx)
		if err != nil {
			return err
		}
		for _, w := range trees {
			if w.Branch != branch || !isDir(w.Path) {
				continue
			}
			if busy := r.at(w.Path).StageWriter(ctx, 0); busy.Held() {
				return refuse("pr-worktree", "%s has %s and is in use (%s)", w.Path, branch, busy.Reason)
			}
			// Only a stage worktree of Talos's own is reused: a person's checkout
			// or another lane keeps its branch and its work (#1756).
			if w.Main || isLaneHome(w.Path) {
				return refuse("pr-worktree", "%s has %s and is another checkout; it is left as it is", w.Path, branch)
			}
			path = w.Path
			return nil
		}
		main := r.at(trees[0].Path)
		dir := worktreeDir(main.dir, branch)
		if lexists(dir) {
			return refuse("pr-worktree", "%s exists and does not have %s", dir, branch)
		}
		if err := r.fetchBranch(ctx, branch); err != nil {
			return err
		}
		remote := "refs/remotes/origin/" + branch
		local, err := r.commit(ctx, "refs/heads/"+branch)
		if err != nil {
			return err
		}
		if local != "" {
			if _, err := r.git(ctx, "worktree", "add", "-q", dir, branch); err != nil {
				return err
			}
			if _, err := r.at(dir).git(ctx, "merge", "-q", "--ff-only", remote); err != nil {
				if rerr := r.removeTree(context.WithoutCancel(ctx), dir); rerr != nil {
					r.warn("lanes: %v", rerr)
				}
				return refuse("pr-worktree", "the local %s has diverged from origin's", branch)
			}
		} else if _, err := r.git(ctx, "worktree", "add", "-q", "--track", "-b", branch, dir, remote); err != nil {
			return err
		}
		ignored, err := main.test(ctx, "check-ignore", "-q", "--", dir)
		if err != nil {
			return err
		}
		if !ignored {
			if err := main.ignoreInTree(ctx, "/.talos/worktrees/"); err != nil {
				return err
			}
		}
		path = dir
		return r.at(dir).writeTag(ctx, issue)
	})
	if err != nil {
		return "", err
	}
	return path, nil
}

// BranchHold is the answer of FreePRBranch.
type BranchHold struct {
	State string // "free", "freed" or "held"
	Why   string // why it is held
	Path  string // the worktree that has, or had, the branch
}

// FreePRBranch frees the head branch of a pull request for the current checkout
// when another worktree has it. The holder goes only when it is idle, clean and
// fully on origin; otherwise the answer names it and nothing is touched. leased
// says that a run works on the issue.
func (r *Repo) FreePRBranch(ctx context.Context, issue, pr int, leased bool) (BranchHold, error) {
	var hold BranchHold
	err := r.worktreeLock(ctx, func(ctx context.Context) error {
		branch, err := r.prHead(ctx, pr)
		if err != nil {
			return err
		}
		// A lease for this issue cannot authorize removing another issue's holder.
		if other := issueIn(issueTailForm, branch); other != 0 && other != issue {
			return refuse("free-pr-branch", "the head branch of pull request %d names issue %d, not %d", pr, other, issue)
		}
		top, err := r.top(ctx)
		if err != nil {
			return err
		}
		trees, err := r.Worktrees(ctx)
		if err != nil {
			return err
		}
		hold, err = r.freeBranch(ctx, branch, top, trees, leased)
		return err
	})
	return hold, err
}

func (r *Repo) freeBranch(ctx context.Context, branch, top string, trees []Worktree, leased bool) (BranchHold, error) {
	i := slices.IndexFunc(trees, func(w Worktree) bool { return w.Branch == branch })
	if i < 0 || realPath(trees[i].Path) == realPath(top) {
		return BranchHold{State: "free"}, nil
	}
	w := trees[i]
	held := func(why string) (BranchHold, error) { return BranchHold{State: "held", Why: why, Path: w.Path}, nil }
	if w.Main {
		return held("main-worktree")
	}
	if !isDir(w.Path) {
		if _, err := r.git(ctx, "worktree", "prune"); err != nil {
			return held("remove-failed")
		}
		now, err := r.Worktrees(ctx)
		if err != nil {
			return BranchHold{}, err
		}
		if slices.ContainsFunc(now, func(o Worktree) bool { return o.Path == w.Path }) {
			return held("remove-failed")
		}
		return BranchHold{State: "freed", Path: w.Path}, nil
	}
	if isLaneHome(w.Path) {
		return held("lane-home")
	}
	if r.inside(w.Path) {
		return held("current-checkout")
	}
	if leased || r.at(w.Path).InUse(ctx).Held() {
		return held("leased")
	}
	if hasNested(w, trees) {
		return held("nested")
	}
	status, err := r.at(w.Path).git(ctx, "status", "--porcelain")
	if err != nil {
		return held("status-failed")
	}
	if len(status) > 0 {
		return held("dirty")
	}
	// A failed fetch, or no such branch on origin, proves nothing pushed.
	if r.fetchBranch(ctx, branch) != nil {
		return held("unpushed")
	}
	count, err := r.line(ctx, "rev-list", "--count", "refs/remotes/origin/"+branch+".."+w.Head)
	if err != nil || count != "0" {
		return held("unpushed")
	}
	if r.removeTree(ctx, w.Path) != nil {
		return held("remove-failed")
	}
	if err := r.deleteBranch(ctx, branch, w.Head); err != nil {
		r.warn("lanes: branch %s is kept: %v", branch, err)
	}
	return BranchHold{State: "freed", Path: w.Path}, nil
}

// ReleasePRBranch moves this checkout off the head branch of a pull request
// that a stage left it on (a pushed fix, a QA checkout, a CI wait), so that a
// stage worktree can have the branch and the next stage or run starts clean
// (#1756). It detaches at origin's base and keeps the local branch. Only this
// checkout is touched, and only when it is idle, clean and wholly on origin;
// otherwise the answer names why and nothing changes. "free": this checkout
// does not have the branch.
func (r *Repo) ReleasePRBranch(ctx context.Context, pr int) (BranchHold, error) {
	var hold BranchHold
	err := r.worktreeLock(ctx, func(ctx context.Context) error {
		// A detached or base checkout has no branch to give: no provider read.
		current, err := r.branch(ctx)
		hold.State = "free"
		if err != nil || current == "" {
			return err
		}
		if base, err := r.baseBranch(ctx); err != nil || current == base {
			return err
		}
		branch, err := r.prHead(ctx, pr)
		if err != nil || current != branch {
			return err
		}
		top, err := r.top(ctx)
		if err != nil {
			return err
		}
		held := func(why string) error { hold = BranchHold{State: "held", Why: why, Path: top}; return nil }
		if !isLaneHome(top) {
			return held("not-a-lane") // a person's own checkout is never moved
		}
		if r.StageWriter(ctx, 0).Held() {
			return held("in-use")
		}
		dirty, err := r.dirtyPaths(ctx, "--untracked-files=normal")
		if err != nil {
			return held("status-failed")
		}
		if len(dirty) > 0 {
			return held("dirty")
		}
		// A failed fetch proves nothing pushed; local commits stay where they are.
		if r.fetchBranch(ctx, branch) != nil {
			return held("unpushed")
		}
		if count, err := r.line(ctx, "rev-list", "--count", "refs/remotes/origin/"+branch+"..HEAD"); err != nil || count != "0" {
			return held("unpushed")
		}
		base, err := r.baseBranch(ctx)
		if err != nil || base == "" || r.fetchBranch(ctx, base) != nil {
			return held("base-unread")
		}
		if _, err := r.git(ctx, "checkout", "-q", "--detach", "refs/remotes/origin/"+base, "--"); err != nil {
			return held("switch-failed")
		}
		hold = BranchHold{State: "freed", Path: top}
		return nil
	})
	return hold, err
}

// ── Back to the base ────────────────────────────────────────────────────────

// BaseReturn is the answer of ToBase.
type BaseReturn struct {
	State      string // "returned", "synced", "kept" or "failed"
	Reason     string // for "failed": "dirty", "switch-failed" or "pull-failed"
	Detail     string // git's own words
	KeptBranch string // the issue branch, when it was not deleted
	Deleted    string // git's sentence on the issue branch, when it was
	Saved      string // the ref that keeps local commits no remote has
}

// ToBase puts the current checkout back on the base branch after the pull request
// of an issue merged. It moves off the issue's branch or a detached HEAD, never
// off another branch, and never with a tracked change. landed, when not empty, is
// the merged head: the branch is then deleted only at that commit.
func (r *Repo) ToBase(ctx context.Context, issue int, landed string) (BaseReturn, error) {
	if err := checkIssue(issue); err != nil {
		return BaseReturn{}, err
	}
	if landed != "" && !commitID.MatchString(landed) {
		return BaseReturn{}, refuse("to-base", "%q is not a commit id", landed)
	}
	branch, err := r.branch(ctx)
	if err != nil {
		return BaseReturn{}, err
	}
	base, err := r.baseBranch(ctx)
	if err != nil {
		return BaseReturn{}, err
	}
	failed := func(reason string, err error) (BaseReturn, error) {
		if cerr := ctx.Err(); cerr != nil {
			return BaseReturn{}, cerr
		}
		result := BaseReturn{State: "failed", Reason: reason, KeptBranch: branch}
		if err != nil {
			result.Detail = err.Error()
		}
		return result, nil
	}
	if base != "" && branch == base {
		if _, err := r.git(ctx, "pull", "--ff-only", "-q"); err != nil {
			return failed("pull-failed", err)
		}
		return BaseReturn{State: "synced"}, nil
	}
	if branch != "" && issueIn(issueBranchForm, branch) != issue {
		return BaseReturn{State: "kept"}, nil
	}
	for _, args := range [][]string{{"diff", "--quiet"}, {"diff", "--cached", "--quiet"}} {
		if clean, err := r.test(ctx, args...); err != nil || !clean {
			return failed("dirty", err)
		}
	}
	if base == "" {
		return failed("switch-failed", refuse("to-base", "no base branch is known"))
	}
	tip, err := r.commit(ctx, "HEAD")
	if err != nil {
		return BaseReturn{}, err
	}
	// Commits that only this HEAD or branch names stay under a ref of their own.
	saved := ""
	if tip != "" && tip != landed {
		var lost bool
		if branch == "" {
			lost, err = r.unreferenced(ctx, tip)
		} else {
			lost, err = r.unpushed(ctx, tip)
		}
		if err != nil {
			return BaseReturn{}, err
		}
		if lost && (branch == "" || landed == "") {
			saved = issueRef("kept", issue, "checkout-"+tip[:8])
			if _, err := r.quiet(ctx, "update-ref", saved, tip); err != nil {
				return BaseReturn{}, err
			}
		}
	}
	elsewhere, err := r.heldElsewhere(ctx, base)
	if err != nil {
		return BaseReturn{}, err
	}
	if elsewhere {
		// Git refuses a second checkout of the base, so detach at origin's.
		if err := r.fetchBranch(ctx, base); err != nil {
			return failed("pull-failed", err)
		}
		if _, err := r.git(ctx, "checkout", "-q", "--detach", "refs/remotes/origin/"+base, "--"); err != nil {
			return failed("switch-failed", err)
		}
	} else {
		if _, err := r.git(ctx, "checkout", "-q", base, "--"); err != nil {
			return failed("switch-failed", err)
		}
		if _, err := r.git(ctx, "pull", "--ff-only", "-q"); err != nil {
			return failed("pull-failed", err)
		}
	}
	result := BaseReturn{State: "returned", Saved: saved}
	if branch != "" {
		expected := tip
		if landed != "" {
			expected = landed
		}
		if err := r.deleteBranch(ctx, branch, expected); err != nil {
			result.KeptBranch, result.Detail = branch, err.Error()
		} else {
			result.Deleted = r.deletedBranch(ctx, branch, expected)
		}
	}
	return result, nil
}

// deletedBranch is git's own sentence for a branch that is gone. The commit is
// what brings it back.
func (r *Repo) deletedBranch(ctx context.Context, branch, tip string) string {
	short, err := r.line(ctx, "rev-parse", "--short", tip)
	if err != nil || short == "" {
		short = tip
	}
	return fmt.Sprintf("Deleted branch %s (was %s).", branch, short)
}

// heldElsewhere reports whether a worktree other than this checkout has branch.
func (r *Repo) heldElsewhere(ctx context.Context, branch string) (bool, error) {
	top, err := r.top(ctx)
	if err != nil {
		return false, err
	}
	trees, err := r.Worktrees(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(trees, func(w Worktree) bool { return w.Branch == branch && w.Path != top }), nil
}
