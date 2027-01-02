//go:build darwin || linux

package lanes

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Role is the stage whose unfinished work Save and Restore move.
type Role string

const (
	RoleDeveloper Role = "developer"
	RoleDocs      Role = "docs"
)

func (role Role) check() error {
	if role != RoleDeveloper && role != RoleDocs {
		return refuse("role", "%q is neither developer nor docs", string(role))
	}
	return nil
}

// ── Files that may not be committed ─────────────────────────────────────────

// ForbiddenFiles is the rule for paths that must never be committed or pushed.
// Patterns are shell globs in which * also matches a slash, compared without
// case with the whole path and with its last element.
type ForbiddenFiles struct {
	Patterns []string // merge.forbidden_files, added to the built-in ones
	Replace  bool     // merge.forbidden_files_replace: Patterns alone
	Allow    []string // merge.forbidden_files_allow
}

var builtinForbidden = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.secrets", "secrets.*",
	"*id_rsa*", "*id_ecdsa*", "*id_ed25519*", "*id_dsa*", "*.ppk", "*.jks", "*.keystore", "*.pkcs12", "*.kdbx", "*.ovpn",
	".netrc", "_netrc", ".npmrc", ".pypirc", ".git-credentials",
	"credentials.json", "*-credentials.json", "*_credentials.json",
	".aws/credentials", "*/.aws/credentials", ".docker/config.json", "*/.docker/config.json",
}

func cleanPatterns(in []string) []string {
	var out []string
	for _, line := range strings.Split(strings.Join(in, "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// DenyPatterns resolves the deny list, including the built-in protections
// unless the operator supplied a nonempty replacement.
func (f ForbiddenFiles) DenyPatterns() []string {
	deny := cleanPatterns(f.Patterns)
	if f.Replace && len(deny) > 0 {
		return deny
	}
	out := make([]string, len(builtinForbidden), len(builtinForbidden)+len(deny))
	copy(out, builtinForbidden)
	return append(out, deny...)
}

// Judge returns the forbidden ones of paths. An allow list with an entry so broad
// that it would exempt what a pattern guards allows nothing, and those entries are
// returned as rejected.
func (f ForbiddenFiles) Judge(paths []string) (forbidden, rejected []string) {
	deny := f.DenyPatterns()
	allow := cleanPatterns(f.Allow)
	for _, entry := range allow {
		if tooBroad(entry, deny) {
			rejected = append(rejected, entry)
		}
	}
	if len(rejected) > 0 {
		allow = nil
	}
	for _, path := range paths {
		// A path with line breaks is forbidden when any of its lines is.
		for _, line := range strings.FieldsFunc(path, func(c rune) bool { return c == '\n' || c == '\r' }) {
			line = strings.TrimSpace(line)
			if line != "" && !matchesAny(line, allow) && matchesAny(line, deny) {
				forbidden = append(forbidden, path)
				break
			}
		}
	}
	return forbidden, rejected
}

var globClass = regexp.MustCompile(`\[[^\]]*\]`)

// tooBroad tries an allow entry on a plain name made from every deny pattern, at
// the root and in two directories. Only the exact text of a pattern without
// wildcards may exempt that name: that is a decision, not an accident.
func tooBroad(entry string, deny []string) bool {
	for _, pattern := range deny {
		if !strings.ContainsAny(pattern, "*?[]") && entry == pattern {
			continue
		}
		name := strings.NewReplacer("*", "x", "?", "x").Replace(globClass.ReplaceAllString(pattern, "x"))
		for _, dir := range []string{"", "sub/dir/", "config/"} {
			if matchesAny(dir+name, []string{entry}) {
				return true
			}
		}
	}
	return false
}

func matchesAny(path string, globs []string) bool {
	path = strings.ToLower(path)
	base := path[strings.LastIndexByte(path, '/')+1:]
	return slices.ContainsFunc(globs, func(glob string) bool {
		pattern := []rune(strings.ToLower(glob))
		return globMatch(pattern, []rune(base)) || globMatch(pattern, []rune(path))
	})
}

// globMatch is the fnmatch of the reference: *, ?, [set] and [!set], and nothing
// is special about a slash or a leading dot.
func globMatch(pattern, s []rune) bool {
	p, i := 0, 0
	star, mark := -1, 0
	for i < len(s) {
		if p < len(pattern) {
			if pattern[p] == '*' {
				star, mark = p, i
				p++
				continue
			}
			if n, ok := matchRune(pattern[p:], s[i]); ok {
				p += n
				i++
				continue
			}
		}
		if star < 0 {
			return false
		}
		mark++
		p, i = star+1, mark
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// matchRune matches c with the first element of pattern and returns the length of
// that element.
func matchRune(pattern []rune, c rune) (int, bool) {
	switch pattern[0] {
	case '?':
		return 1, true
	case '[':
		end := 1
		if end < len(pattern) && pattern[end] == '!' {
			end++
		}
		if end < len(pattern) && pattern[end] == ']' {
			end++
		}
		for end < len(pattern) && pattern[end] != ']' {
			end++
		}
		if end >= len(pattern) {
			return 1, c == '[' // no closing bracket: a plain character
		}
		set := pattern[1:end]
		negated := set[0] == '!'
		if negated {
			set = set[1:]
		}
		found := false
		for k := 0; k < len(set); k++ {
			if k+2 < len(set) && set[k+1] == '-' {
				found = found || set[k] <= c && c <= set[k+2]
				k += 2
				continue
			}
			found = found || set[k] == c
		}
		return end + 1, found != negated
	}
	return 1, pattern[0] == c
}

// ── What a checkout held when a stage started ───────────────────────────────

func (r *Repo) handoffDir(ctx context.Context) (string, error) {
	state, err := r.StateDir(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(state, "handoff"), nil
}

// privateDir makes the handoff directory with mode 0700 and refuses links.
func privateDir(dir string, files ...string) error {
	for _, path := range append([]string{filepath.Dir(dir), dir}, files...) {
		if info, err := os.Lstat(path); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return refuse("handoff", "%s is a symbolic link", path)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

type changedFile struct {
	status string // the two letters of git status
	path   string
	digest string // what the file holds; empty when it cannot be compared
}

// changedFiles lists what differs from HEAD or is new, with its content's digest.
func (r *Repo) changedFiles(ctx context.Context) ([]changedFile, error) {
	entries, err := r.list(ctx, "--no-optional-locks", "status", "--porcelain", "-z", "--no-renames", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var files []changedFile
	for _, entry := range entries {
		if len(entry) > 3 {
			files = append(files, changedFile{entry[:2], entry[3:], digestFile(filepath.Join(r.dir, entry[3:]))})
		}
	}
	return files, nil
}

func digestFile(path string) string {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return "-"
	case err != nil:
		return ""
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return ""
		}
		sum := sha1.Sum([]byte(target))
		return "l" + hex.EncodeToString(sum[:])
	case !info.Mode().IsRegular():
		return ""
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	sum := sha1.New()
	if _, err := io.Copy(sum, f); err != nil {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// loadDirty reads a stage-start record: the checkout, then path and digest pairs.
// No record, another checkout's and an unreadable one are all empty.
func loadDirty(path, top string) map[string]string {
	files := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return files
	}
	words := strings.Split(string(data), "\x00")
	if len(words)%2 != 0 || words[len(words)-1] != "" || realPath(words[0]) != realPath(top) {
		return files
	}
	for i := 1; i+1 < len(words); i += 2 {
		files[words[i]] = words[i+1]
	}
	return files
}

// WriteBaseline records what the current checkout holds before a stage of an issue
// starts. Checkpoint and Save then leave the files that were new already where they
// are, and DocsPushed counts only what the stage changed.
func (r *Repo) WriteBaseline(ctx context.Context, issue int) error {
	if err := checkIssue(issue); err != nil {
		return err
	}
	top, err := r.top(ctx)
	if err != nil {
		return err
	}
	w := r.at(top)
	dir, err := w.handoffDir(ctx)
	if err != nil {
		return err
	}
	baseline := filepath.Join(dir, strconv.Itoa(issue)+".baseline")
	record := filepath.Join(dir, strconv.Itoa(issue)+".dirty")
	if err := privateDir(dir, baseline, record); err != nil {
		return err
	}
	earlier := loadDirty(record, top)
	if err := removeFile(record); err != nil {
		return err
	}
	untracked, err := w.list(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	files, err := w.changedFiles(ctx)
	if err != nil {
		return err
	}
	now := map[string]string{}
	for _, f := range files {
		if f.digest != "" {
			now[f.path] = f.digest
		}
	}
	mark, err := w.gitPath(ctx, restoredMark)
	if err != nil {
		return err
	}
	if lexists(mark) {
		// Restored work still counts as the stage's own.
		maps.DeleteFunc(earlier, func(path, digest string) bool { return now[path] != digest })
		now = earlier
	}
	if err := replaceFile(baseline, joinNUL(append([]string{top}, untracked...)), 0o600); err != nil {
		return err
	}
	words := []string{top}
	for _, path := range slices.Sorted(maps.Keys(now)) {
		words = append(words, path, now[path])
	}
	return replaceFile(record, joinNUL(words), 0o600)
}

// restoredMark is a file of the worktree's git directory: the checkout holds
// restored work that is not on origin yet.
const restoredMark = "talos-restored"

// stageAll stages the stage's changes: everything, except the untracked files that
// the baseline of this checkout lists. It returns those. A baseline that cannot be
// read stages nothing.
func (r *Repo) stageAll(ctx context.Context, op, baseline string) ([]string, error) {
	var records []string
	if lexists(baseline) {
		data, err := readSmall(baseline, 64<<20)
		records = strings.Split(string(data), "\x00")
		if err != nil || len(records) < 2 || records[0] == "" || records[len(records)-1] != "" {
			return nil, refuse(op, "cannot read the stage-start baseline, nothing is staged")
		}
	}
	if len(records) == 0 || records[0] != r.dir {
		_, err := r.git(ctx, "add", "-A")
		return nil, err
	}
	old := records[1 : len(records)-1]
	untracked, err := r.list(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	var fresh, left []string
	known := make(map[string]bool, len(old))
	for _, path := range old {
		known[path] = true
	}
	for _, path := range untracked {
		if known[path] {
			left = append(left, path)
		} else {
			fresh = append(fresh, path)
		}
	}
	if _, err := r.git(ctx, "add", "-u"); err != nil {
		return nil, err
	}
	if err := r.addPaths(ctx, fresh, "add"); err != nil {
		return nil, err
	}
	if len(left) > 0 {
		r.warn("lanes: %s: left %d untracked file(s) that predate the stage: %s", op, len(left), showPaths(left))
	}
	return left, nil
}

// addPaths runs a `git add` command line on literal paths.
func (r *Repo) addPaths(ctx context.Context, paths []string, add ...string) error {
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"--literal-pathspecs"}, add...)
	args = append(args, "--pathspec-from-file=-", "--pathspec-file-nul")
	_, err := r.run(ctx, joinNUL(paths), nil, args...)
	return err
}

// unstageForbidden takes every path out of the index that may not be committed:
// Talos's own files and those the forbidden-files rule names. A path exactly as
// the base branch has it, or a commit of the base that is being merged, is the
// base's and stays: without it the merge would revert it.
func (r *Repo) unstageForbidden(ctx context.Context, op string) ([]string, error) {
	hits, err := r.forbiddenStaged(ctx, op)
	for _, path := range hits {
		if err != nil {
			break
		}
		if _, rerr := r.git(ctx, "--literal-pathspecs", "reset", "-q", "HEAD", "--", path); rerr != nil {
			_, err = r.git(ctx, "--literal-pathspecs", "rm", "-q", "--cached", "--", path)
		}
		r.warn("lanes: %s: not staging path: %s (forbidden-file pattern or Talos-internal)", op, showPaths([]string{path}))
	}
	if err != nil {
		// Nothing may be committed without the rule. Unlike reset, read-tree does
		// not end a merge in progress.
		_, _ = r.git(context.WithoutCancel(ctx), "read-tree", "HEAD")
		return nil, fmt.Errorf("lanes: %s: the forbidden files could not be left out, nothing is staged: %w", op, err)
	}
	return hits, nil
}

func (r *Repo) forbiddenStaged(ctx context.Context, op string) ([]string, error) {
	staged, err := r.list(ctx, "diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil || len(staged) == 0 {
		return nil, err
	}
	forbidden, rejected := r.opts.Forbidden.Judge(staged)
	for _, entry := range rejected {
		r.warn("lanes: %s: merge.forbidden_files_allow entry %q is too broad, so nothing is allowed", op, entry)
	}
	hits := slices.DeleteFunc(slices.Clone(staged), func(path string) bool {
		return !strings.HasPrefix(path, ".talos/") && !strings.HasPrefix(path, ".claude/worktrees/") && !slices.Contains(forbidden, path)
	})
	if len(hits) == 0 {
		return nil, nil
	}
	bases, err := r.baseCommits(ctx)
	if err != nil {
		return nil, err
	}
	for _, base := range bases {
		differs, err := r.list(ctx, "diff", "--cached", "--name-only", "--no-renames", "-z", base)
		if err != nil {
			return nil, err
		}
		hits = slices.DeleteFunc(hits, func(path string) bool { return !slices.Contains(differs, path) })
	}
	return hits, nil
}

// baseCommits is origin's base branch and the commits of it that are being merged.
func (r *Repo) baseCommits(ctx context.Context) ([]string, error) {
	name, err := r.baseBranch(ctx)
	if err != nil || name == "" {
		return nil, err
	}
	base, err := r.commit(ctx, "refs/remotes/origin/"+name)
	if err != nil || base == "" {
		return nil, err
	}
	heads, _, err := r.mergeHeads(ctx)
	if err != nil {
		return nil, err
	}
	bases := []string{base}
	for _, head := range heads {
		if on, err := r.test(ctx, "merge-base", "--is-ancestor", head, base); err != nil {
			return nil, err
		} else if on {
			bases = append(bases, head)
		}
	}
	return bases, nil
}

// mergeHeads reads the merge in progress of this checkout.
func (r *Repo) mergeHeads(ctx context.Context) (heads []string, merging bool, err error) {
	path, err := r.gitPath(ctx, "MERGE_HEAD")
	if err != nil {
		return nil, false, err
	}
	data, err := readSmall(path, 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	heads = strings.Fields(string(data))
	for _, head := range heads {
		if !commitID.MatchString(head) {
			return nil, false, refuse("merge", "MERGE_HEAD cannot be read")
		}
	}
	return heads, true, nil
}

// showPaths is up to three names for a person. File names are data: no control
// character gets through.
func showPaths(paths []string) string {
	shown := make([]string, 0, 3)
	for _, path := range paths[:min(3, len(paths))] {
		shown = append(shown, strings.Map(func(c rune) rune {
			if unicode.IsPrint(c) {
				return c
			}
			return '?'
		}, path))
	}
	return strings.Join(shown, ", ")
}

// ── Checkpoint ──────────────────────────────────────────────────────────────

// CheckpointOptions say what Checkpoint records and whether it pushes.
type CheckpointOptions struct {
	Local         bool          // commit, but do not push
	Runner        string        // else TALOS_RUNNER of the environment
	Model         string        // else TALOS_MODEL of the environment
	Update        HandoffUpdate // fields left out keep their previous value
	InvalidUpdate bool          // reject only the handoff, after preserving the work
}

// CheckpointResult is what Checkpoint did. It is valid beside an error that is
// ErrPushFailed or ErrHandoffRejected.
type CheckpointResult struct {
	Branch  string
	Commit  string // HEAD after the checkpoint
	Pushed  bool
	Denied  bool     // origin refused this account
	Left    []string // untracked files that predate the stage
	Skipped []string // files that may not be committed
}

var pushDenied = regexp.MustCompile(`(?i)HTTP 403|returned error: 403|doesn't have GitHub access|Permission to .* denied|permission denied`)

// Checkpoint commits the work on an issue's branch, pushes it without force and
// refreshes the handoff. The checkout must be on that branch. A failed push keeps
// the commit, and a rejected handoff keeps both and the previous handoff.
func (r *Repo) Checkpoint(ctx context.Context, issue int, opts CheckpointOptions) (CheckpointResult, error) {
	var result CheckpointResult
	if err := checkIssue(issue); err != nil {
		return result, err
	}
	branch, err := r.branch(ctx)
	if err != nil {
		return result, err
	}
	if issueIn(issueBranchForm, branch) != issue {
		return result, refuse("checkpoint", "the current branch %q is not an issue-%d branch, nothing is staged", branch, issue)
	}
	top, err := r.top(ctx)
	if err != nil {
		return result, err
	}
	w := r.at(top)
	dir, err := w.handoffDir(ctx)
	if err != nil {
		return result, err
	}
	result.Branch = branch
	if result.Left, err = w.stageAll(ctx, "checkpoint", filepath.Join(dir, strconv.Itoa(issue)+".baseline")); err != nil {
		return result, err
	}
	if result.Skipped, err = w.unstageForbidden(ctx, "checkpoint"); err != nil {
		return result, err
	}
	same, err := w.test(ctx, "diff", "--cached", "--quiet")
	if err != nil {
		return result, err
	}
	if !same {
		if _, err := w.git(ctx, "commit", "-q", "-m", fmt.Sprintf("wip(#%d): checkpoint", issue)); err != nil {
			return result, err
		}
	}
	if result.Commit, err = w.commit(ctx, "HEAD"); err != nil {
		return result, err
	}
	var pushErr error
	if !opts.Local {
		if _, err := w.git(ctx, "push", "-q", "-u", "origin", "HEAD:refs/heads/"+branch); err != nil {
			pushErr = fmt.Errorf("%w: %w", ErrPushFailed, err)
			result.Denied = pushDenied.MatchString(err.Error())
		} else {
			result.Pushed = true
			if mark, err := w.gitPath(ctx, restoredMark); err == nil {
				_ = removeFile(mark)
			}
		}
	}
	handoffErr := w.worktreeLock(ctx, func(context.Context) error {
		return w.writeHandoff(dir, issue, branch, result.Commit, opts)
	})
	if handoffErr != nil {
		handoffErr = fmt.Errorf("%w: %w", ErrHandoffRejected, handoffErr)
	}
	return result, errors.Join(pushErr, handoffErr)
}

// ── Handoff ─────────────────────────────────────────────────────────────────

const maxHandoff = 8192

var (
	// ErrHandoffRejected marks a handoff that was not written; the previous one
	// is kept.
	ErrHandoffRejected = errors.New("lanes: handoff rejected")
	// ErrNoHandoff is returned by ReadHandoff when the issue has none.
	ErrNoHandoff = errors.New("lanes: no handoff")
)

// Verify is the last verification of a stage.
type Verify struct {
	Cmd     string   `json:"cmd"`
	RC      int      `json:"rc"`
	Failing []string `json:"failing"`
}

// Handoff tells the next stage of an issue where the last one stopped. It lives
// in the state directory with mode 0600, on this machine only.
type Handoff struct {
	Version           int      `json:"v"`
	Issue             int      `json:"issue"`
	Branch            string   `json:"branch"`
	Head              string   `json:"head"`
	Stage             string   `json:"stage"`
	CriteriaDone      []int    `json:"criteria_done"`
	CriteriaRemaining []int    `json:"criteria_remaining"`
	LastVerify        *Verify  `json:"last_verify,omitempty"`
	Decisions         []string `json:"decisions"`
	NextStep          string   `json:"next_step"`
	Runner            string   `json:"runner,omitempty"`
	Model             string   `json:"model,omitempty"`
	Time              string   `json:"ts"`

	// Version 2 is the developer brief: where a stage stopped, for a person or
	// the next developer. Every field below is empty in a version 1 file.
	Repo     string     `json:"repo,omitempty"`     // see repoID
	Base     string     `json:"base,omitempty"`     // the base branch of the run
	Spec     *SpecID    `json:"spec,omitempty"`     // the spec the work was done against
	WIP      *WIPID     `json:"wip,omitempty"`      // what became of the unfinished work
	Stop     string     `json:"stop,omitempty"`     // key=value facts of why the stage stopped
	Verified []Evidence `json:"verified,omitempty"` // criteria with recorded check evidence
	Pending  string     `json:"pending,omitempty"`  // the work left
}

// SpecID names one spec: its comment ("body" for the issue body) and the hash
// of its text.
type SpecID struct {
	Comment string `json:"comment"`
	Hash    string `json:"hash"`
}

// WIP statuses of a brief. Only saved names a ref and a commit.
const (
	WIPSaved   = "saved"
	WIPPartial = "partial"
	WIPUnsaved = "unsaved"
	WIPClean   = "clean"
)

// WIPID is the saved-work identity of a brief.
type WIPID struct {
	Status string `json:"status"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// Evidence is a criterion that a recorded check passed.
type Evidence struct {
	Criterion int    `json:"ac"`
	Check     string `json:"check"`
}

// HandoffUpdate changes a handoff. A nil field is left as it was; an empty list
// is a value.
type HandoffUpdate struct {
	ClearLastVerify   bool // explicit JSON null; omission retains the last result
	Stage             *string
	CriteriaDone      []int
	CriteriaRemaining []int
	LastVerify        *Verify
	Decisions         []string
	NextStep          *string
}

var (
	handoffRequired = []string{"v", "issue", "branch", "head", "stage", "criteria_done", "criteria_remaining", "decisions",
		"next_step", "ts"}
	handoffOptional = []string{"last_verify", "runner", "model", "repo", "base", "spec", "wip", "stop", "verified", "pending"}

	stageText   = regexp.MustCompile(`^[a-z0-9 :_-]+$`)
	failingText = regexp.MustCompile(`^[A-Za-z0-9_./:\[\]-]+$`)
	timeText    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)
	runnerText  = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]+$`)
	repoText    = regexp.MustCompile(`^[0-9a-f]{16}$`)
	baseText    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	commentText = regexp.MustCompile(`^(?:body|[0-9]{1,20})$`)
	hashText    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	wipRefText  = regexp.MustCompile(`^refs/talos/wip/[0-9]+/[a-z]+$`)
	factsText   = regexp.MustCompile(`^[A-Za-z0-9 =_.:/@+\[\]-]*$`)

	secretName = regexp.MustCompile(`(?i)TOKEN|KEY|SECRET|PASSWORD`)
	secretText = regexp.MustCompile(`gh[pousr]_|github_pat_|glpat-|(?:^|[^A-Za-z0-9])sk-|xox[abposr]-|AKIA[0-9A-Z]{16}|-----BEGIN` +
		`|eyJ[\w-]+\.[\w-]+\.[\w-]+|://[^/\s:@]*:[^/\s@]*@|hooks\.slack\.com/services/|/api/(?:v[0-9]+/)?webhooks/` +
		`|office(?:365)?\.com/webhook|nsec1`)
	secretWord = regexp.MustCompile(`(?i)bearer |(?:token|secret|password|api[_-]?key)\s*[=:]`)
	longRun    = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
)

// randomRun finds a long run with a segment of 20 or more characters that mixes
// letters and digits: a random token, while branch and variable names pass.
func randomRun(s string) bool {
	for _, run := range longRun.FindAllString(s, -1) {
		for _, segment := range strings.FieldsFunc(run, func(c rune) bool { return c == '-' || c == '_' }) {
			if len(segment) >= 20 && strings.ContainsAny(segment, "0123456789") && strings.Trim(segment, "0123456789") != "" {
				return true
			}
		}
	}
	return false
}

// handoffCheck validates a handoff on write and on read. It names the field that
// is wrong and never its value, which may be a secret.
type handoffCheck struct {
	secrets []string
	err     error
}

func (r *Repo) handoffCheck() *handoffCheck {
	c := &handoffCheck{}
	for _, kv := range r.environ() {
		if name, value, _ := strings.Cut(kv, "="); len(value) >= 8 && secretName.MatchString(name) {
			c.secrets = append(c.secrets, value)
		}
	}
	return c
}

func (c *handoffCheck) fail(field string) {
	if c.err == nil {
		c.err = refuse("handoff", "%s is not valid", field)
	}
}

func (c *handoffCheck) text(field, value string, limit int, form *regexp.Regexp) {
	bad := !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit || form != nil && !form.MatchString(value) ||
		strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
	if bad {
		c.fail(field)
	}
}

func (c *handoffCheck) open(field, value string, limit int, form *regexp.Regexp) {
	c.text(field, value, limit, form)
	if secretText.MatchString(value) || secretWord.MatchString(value) || randomRun(value) ||
		slices.ContainsFunc(c.secrets, func(secret string) bool { return strings.Contains(value, secret) }) {
		c.fail(field + " (it looks like a credential)")
	}
}

func (c *handoffCheck) numbers(field string, values []int) {
	if values == nil || len(values) > 100 || slices.ContainsFunc(values, func(n int) bool { return n <= 0 || n >= 10000 }) {
		c.fail(field)
	}
}

func (c *handoffCheck) handoff(h Handoff, issue int) error {
	if h.Version != 1 && h.Version != 2 || h.Issue != issue {
		c.fail("v/issue")
	}
	if h.Version == 2 {
		c.brief(h)
	} else if h.Repo != "" || h.Base != "" || h.Spec != nil || h.WIP != nil || h.Stop != "" || h.Verified != nil || h.Pending != "" {
		c.fail("v/brief fields")
	}
	c.text("branch", h.Branch, 200, regexp.MustCompile(fmt.Sprintf(`^%s/issue-%d-[A-Za-z0-9._/-]*$`, branchPrefixes, issue)))
	c.text("head", h.Head, 64, commitID)
	c.text("ts", h.Time, 20, timeText)
	if h.Runner != "" {
		c.open("runner", h.Runner, 80, runnerText)
	}
	if h.Model != "" {
		c.open("model", h.Model, 80, runnerText)
	}
	c.open("stage", h.Stage, 40, stageText)
	c.numbers("criteria_done", h.CriteriaDone)
	c.numbers("criteria_remaining", h.CriteriaRemaining)
	if v := h.LastVerify; v != nil {
		c.open("last_verify.cmd", v.Cmd, 200, nil)
		if len(v.Failing) > 20 {
			c.fail("last_verify.failing")
		}
		for _, name := range v.Failing {
			c.open("last_verify.failing", name, 120, failingText)
		}
	}
	if h.Decisions == nil || len(h.Decisions) > 8 {
		c.fail("decisions")
	}
	for _, decision := range h.Decisions {
		c.open("decisions", decision, 200, nil)
	}
	c.open("next_step", h.NextStep, 200, nil)
	return c.err
}

// brief checks the fields that only version 2 has. Its size caps are the reason
// a brief cannot hold a transcript: pending text 300 characters, each evidence
// line 200, 20 criteria.
func (c *handoffCheck) brief(h Handoff) {
	c.text("repo", h.Repo, 16, repoText)
	c.text("base", h.Base, 100, baseText)
	if h.Spec == nil {
		c.fail("spec")
	} else {
		c.text("spec.comment", h.Spec.Comment, 20, commentText)
		c.text("spec.hash", h.Spec.Hash, 64, hashText)
	}
	switch w := h.WIP; {
	case w == nil:
		c.fail("wip")
	case w.Status == WIPSaved:
		c.text("wip.ref", w.Ref, 100, wipRefText)
		c.text("wip.commit", w.Commit, 64, commitID)
	case w.Status == WIPPartial || w.Status == WIPUnsaved || w.Status == WIPClean:
		if w.Ref != "" || w.Commit != "" {
			c.fail("wip")
		}
	default:
		c.fail("wip.status")
	}
	c.open("stop", h.Stop, 200, factsText)
	if len(h.Verified) > 20 {
		c.fail("verified")
	}
	for _, v := range h.Verified {
		if v.Criterion <= 0 || v.Criterion >= 10000 {
			c.fail("verified")
		}
		c.open("verified.check", v.Check, 200, nil)
	}
	c.open("pending", h.Pending, 300, nil)
}

// encodeHandoff is one line of plain ASCII JSON, within the size limit.
func encodeHandoff(h Handoff) ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(h); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, c := range b.String() {
		switch {
		case c < utf8.RuneSelf:
			out.WriteByte(byte(c))
		case c > 0xffff:
			high, low := utf16.EncodeRune(c)
			fmt.Fprintf(&out, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&out, `\u%04x`, c)
		}
	}
	if out.Len() > maxHandoff {
		return nil, refuse("handoff", "it is over %d bytes", maxHandoff)
	}
	return out.Bytes(), nil
}

func (r *Repo) loadHandoff(dir string, issue int) (Handoff, error) {
	var h Handoff
	data, err := readSmall(filepath.Join(dir, strconv.Itoa(issue)+".json"), maxHandoff+1)
	if err != nil {
		return h, err
	}
	if len(data) > maxHandoff {
		return h, refuse("handoff", "it is over %d bytes", maxHandoff)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return h, refuse("handoff", "it is not a JSON object")
	}
	known := append(slices.Clone(handoffRequired), handoffOptional...)
	if !hasKeys(keys, handoffRequired, known) {
		return h, refuse("handoff", "its keys are not valid")
	}
	if raw, ok := keys["last_verify"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		var verify map[string]json.RawMessage
		if json.Unmarshal(raw, &verify) != nil || !hasKeys(verify, []string{"cmd", "rc"}, []string{"cmd", "rc", "failing"}) {
			return h, refuse("handoff", "last_verify is not valid")
		}
	}
	if err := json.Unmarshal(data, &h); err != nil {
		return h, refuse("handoff", "a field has the wrong type")
	}
	if h.LastVerify != nil && h.LastVerify.Failing == nil {
		h.LastVerify.Failing = []string{}
	}
	return h, r.handoffCheck().handoff(h, issue)
}

func hasKeys(object map[string]json.RawMessage, required, known []string) bool {
	for _, key := range required {
		if _, ok := object[key]; !ok {
			return false
		}
	}
	for key := range object {
		if !slices.Contains(known, key) {
			return false
		}
	}
	return true
}

func (r *Repo) writeHandoff(dir string, issue int, branch, head string, opts CheckpointOptions) error {
	if opts.InvalidUpdate || opts.Update.ClearLastVerify && opts.Update.LastVerify != nil {
		return refuse("handoff", "invalid handoff input")
	}
	h, err := r.loadHandoff(dir, issue)
	if err != nil || h.Branch != branch {
		h = Handoff{Stage: "checkpoint", CriteriaDone: []int{}, CriteriaRemaining: []int{}, Decisions: []string{}}
	}
	update := opts.Update
	if update.Stage != nil {
		h.Stage = *update.Stage
	}
	if update.CriteriaDone != nil {
		h.CriteriaDone = update.CriteriaDone
	}
	if update.CriteriaRemaining != nil {
		h.CriteriaRemaining = update.CriteriaRemaining
	}
	if update.ClearLastVerify {
		h.LastVerify = nil
	} else if update.LastVerify != nil {
		verify := *update.LastVerify
		if verify.Failing == nil {
			verify.Failing = []string{}
		}
		h.LastVerify = &verify
	}
	if update.Decisions != nil {
		h.Decisions = update.Decisions
	}
	if update.NextStep != nil {
		h.NextStep = *update.NextStep
	}
	// A checkpoint keeps the brief of the driver and moves its head.
	h.Version, h.Issue, h.Branch, h.Head = max(h.Version, 1), issue, branch, head
	if h.Runner = opts.Runner; h.Runner == "" {
		h.Runner = r.getenv("TALOS_RUNNER")
	}
	if h.Model = opts.Model; h.Model == "" {
		h.Model = r.getenv("TALOS_MODEL")
	}
	h.Time = time.Now().UTC().Format("2006-01-02T15:04:05Z")
	if err := r.handoffCheck().handoff(h, issue); err != nil {
		return err
	}
	data, err := encodeHandoff(h)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, strconv.Itoa(issue)+".json")
	if err := privateDir(dir, path); err != nil {
		return err
	}
	return replaceFile(path, data, 0o600)
}

// ReadHandoff returns the handoff of an issue. One that is invalid, or whose
// branch is gone or no longer has its head, is an error: it would mislead the next
// stage.
func (r *Repo) ReadHandoff(ctx context.Context, issue int) (Handoff, error) {
	if err := checkIssue(issue); err != nil {
		return Handoff{}, err
	}
	dir, err := r.handoffDir(ctx)
	if err != nil {
		return Handoff{}, err
	}
	h, err := r.loadHandoff(dir, issue)
	if errors.Is(err, fs.ErrNotExist) {
		return Handoff{}, ErrNoHandoff
	}
	if err != nil {
		return Handoff{}, err
	}
	for _, ref := range []string{"refs/heads/" + h.Branch, "refs/remotes/origin/" + h.Branch} {
		tip, err := r.commit(ctx, ref)
		if err != nil {
			return Handoff{}, err
		}
		if tip == "" {
			continue
		}
		if _, err := r.git(ctx, "merge-base", "--is-ancestor", h.Head, tip); err == nil {
			return h, nil
		}
		break
	}
	return Handoff{}, refuse("handoff", "it is stale: the branch is gone or no longer has its head")
}

// ── Unfinished work under a private ref ─────────────────────────────────────
//
// One commit under refs/talos/wip/<issue>/<role>. Its tree is the checkout as the
// stage left it, its first parent the stage's HEAD, and further parents the heads
// of a merge in progress. Two lines of its message are read back: `Talos-Branch:`,
// the issue branch it was on, and `Talos-Index:`, its last parent, a commit that
// holds the index of a merge with one directory per stage (0 to 3) and MERGE_MSG
// as its message. Every worktree of the clone sees the ref and nothing pushes it.

// SaveState is the answer of Save.
type SaveState string

const (
	SaveDone        SaveState = "saved"
	SaveNothing     SaveState = "nothing"     // there was nothing to save
	SaveUnsupported SaveState = "unsupported" // a repository inside the checkout, which one commit cannot hold
)

// SaveResult is what Save did.
type SaveResult struct {
	State   SaveState
	Ref     string
	Commit  string
	Left    []string // untracked files that predate the stage, still on disk
	Skipped []string // files that may not be committed, still on disk
}

// SaveCovers reports whether Save can hold all of the current checkout: it has no
// checked-out submodule and no nested repository.
func (r *Repo) SaveCovers(ctx context.Context) (bool, error) {
	top, err := r.top(ctx)
	if err != nil {
		return false, err
	}
	nested, err := r.at(top).nested(ctx)
	return err == nil && !nested, err
}

// submodules lists the paths of the index that are commits of another repository.
func (r *Repo) submodules(ctx context.Context) ([]string, error) {
	entries, err := r.list(ctx, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if meta, path, ok := strings.Cut(entry, "\t"); ok && strings.HasPrefix(meta, "160000 ") {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func (r *Repo) nested(ctx context.Context) (bool, error) {
	links, err := r.submodules(ctx)
	if err != nil {
		return false, err
	}
	for _, link := range links {
		if lexists(filepath.Join(r.dir, link, ".git")) {
			return true, nil
		}
	}
	untracked, err := r.list(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	// Git lists an untracked repository as a directory, with a final slash.
	return slices.ContainsFunc(untracked, func(p string) bool { return strings.HasSuffix(p, "/") }), err
}

// Save takes a stage's unfinished work out of the current checkout: local commits,
// changes, new files, deletions and a merge in progress become one commit under
// refs/talos/wip/<issue>/<role>. An earlier save that is still there is renamed
// first, never replaced. For a developer the checkout is then detached at origin's
// base branch and the local issue branch deleted; for docs it stays on its branch,
// at origin's head.
//
// The checkout is only left once the ref holds all of it. Until then nothing of it
// is written, so every error leaves it as it was unless it says otherwise. No hook
// runs and nothing is signed.
func (r *Repo) Save(ctx context.Context, issue int, role Role) (SaveResult, error) {
	var result SaveResult
	if err := errors.Join(checkIssue(issue), role.check()); err != nil {
		return result, err
	}
	top, err := r.top(ctx)
	if err != nil {
		return result, err
	}
	w := r.at(top)
	dir, err := w.handoffDir(ctx)
	if err != nil {
		return result, err
	}
	if busy := w.StageWriter(ctx, 0); busy.Held() {
		return result, refuse("save", "a stage is still writing here (%s)", busy.Reason)
	}
	// The markers of a lane home are not work: saving them would take them away.
	if err := w.ignoreInTree(ctx, ".talos/", homeMarker, autoMarker, claimName); err != nil {
		return result, err
	}
	if nested, err := w.nested(ctx); err != nil {
		return result, refuse("save", "git could not list the checkout")
	} else if nested {
		result.State = SaveUnsupported
		return result, nil
	}
	at, err := w.commit(ctx, "HEAD")
	if err != nil {
		return result, err
	}
	if at == "" {
		return result, refuse("save", "HEAD is not a commit")
	}
	for _, name := range []string{"rebase-merge", "rebase-apply", "sequencer", "CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		if path, err := w.gitPath(ctx, name); err != nil {
			return result, err
		} else if lexists(path) {
			return result, refuse("save", "a rebase, cherry-pick or revert is in progress (%s)", name)
		}
	}
	current, err := w.branch(ctx)
	if err != nil {
		return result, err
	}
	// A developer that has not made the issue's branch yet: its files are saved for
	// no branch, and commits that another local branch has stay there.
	branch, elsewhere := current, "--remotes=origin"
	if role == RoleDeveloper && issueIn(issueTailForm, current) != issue {
		branch, elsewhere = "", "--glob=refs/*"
	}

	// Everything below works on a copy of the index.
	index, err := w.gitPath(ctx, "index")
	if err != nil {
		return result, err
	}
	if lexists(index + ".lock") {
		return result, refuse("save", "%s.lock exists", index)
	}
	scratch, err := os.MkdirTemp("", "talos-save-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(scratch)
	started := time.Now()
	copied := filepath.Join(scratch, "index")
	if err := copyIndex(index, copied); err != nil {
		return result, refuse("save", "cannot copy the index")
	}
	ix := w.withIndex(copied)
	parents, stages := []string{at}, ""
	heads, merging, err := w.mergeHeads(ctx)
	if err != nil {
		return result, err
	}
	unmerged, err := ix.git(ctx, "ls-files", "-u")
	if err != nil {
		return result, err
	}
	if merging || len(unmerged) > 0 {
		if stages, err = ix.packIndex(ctx, scratch); err != nil {
			return result, err
		}
		parents = append(append(parents, heads...), stages)
	}
	if result.Left, err = ix.stageAll(ctx, "save", filepath.Join(dir, strconv.Itoa(issue)+".baseline")); err != nil {
		return result, err
	}
	if result.Skipped, err = ix.unstageForbidden(ctx, "save"); err != nil {
		return result, err
	}
	if whole, err := ix.test(ctx, "diff", "--quiet"); err != nil {
		return result, err
	} else if !whole {
		return result, refuse("save", "a change to a tracked file cannot be saved")
	}
	if stages == "" {
		same, err := ix.test(ctx, "diff", "--cached", "--quiet")
		if err != nil {
			return result, err
		}
		local, err := w.line(ctx, "rev-list", "--max-count=1", "HEAD", "--not", elsewhere)
		if err != nil {
			return result, err
		}
		if same && local == "" {
			result.State = SaveNothing
			return result, nil
		}
	}

	// Where the checkout goes is known before anything is written.
	target := branch
	if role == RoleDocs {
		if branch == "" {
			return result, refuse("save", "there is docs work on a detached HEAD")
		}
		_ = w.fetchBranch(ctx, branch) // best effort: origin's branch as it was last seen
	} else if target, err = w.baseBranch(ctx); err != nil {
		return result, err
	}
	if id, err := w.commit(ctx, "refs/remotes/origin/"+target); err != nil {
		return result, err
	} else if id == "" || target == "" {
		return result, refuse("save", "origin/%s is unknown", target)
	}
	tree, err := ix.line(ctx, "write-tree")
	if err != nil {
		return result, err
	}
	message := fmt.Sprintf("wip(#%d): unfinished %s work\n\nTalos-Branch: %s\n", issue, role, branch)
	if stages != "" {
		message += "Talos-Index: " + stages + "\n"
	}
	wip, err := w.commitTree(ctx, message, tree, parents...)
	if err != nil {
		return result, err
	}

	// From here on a cancellation would only leave the move half done.
	if err := ctx.Err(); err != nil {
		return result, err
	}
	ctx = context.WithoutCancel(ctx)
	ref := issueRef("wip", issue, string(role))
	old, err := w.resolve(ctx, ref)
	if err != nil {
		return result, err
	}
	if old != "" {
		if _, err := w.quiet(ctx, "update-ref", ref+"-"+old[:8], old); err != nil {
			return result, err
		}
	}
	// With the old value, so a save that ran beside this one is never replaced. An
	// empty old value means that the ref must not exist.
	if _, err := w.quiet(ctx, "update-ref", ref, wip, old); err != nil {
		return result, err
	}
	if held, err := w.resolve(ctx, ref+"^{tree}"); err != nil || held != tree {
		return result, refuse("save", "%s does not hold the work", ref)
	}
	// The work is safe. The index and then HEAD become that commit; no file changes.
	err = installIndex(index, copied, started)
	if err == nil {
		_, err = w.quiet(ctx, "checkout", "-q", "--detach", wip, "--")
	}
	if err != nil {
		return result, fmt.Errorf("lanes: save: could not leave the checkout (the work is also in %s): %w", ref, err)
	}
	if role == RoleDocs {
		_, err = w.quiet(ctx, "checkout", "-q", "--no-track", "-B", branch, "refs/remotes/origin/"+target, "--")
	} else {
		_, err = w.quiet(ctx, "checkout", "-q", "--detach", "refs/remotes/origin/"+target, "--")
	}
	if err != nil {
		// An untracked file is in the way of the target: put the work back.
		if uerr := w.unpack(ctx, wip, current, at, at, scratch); uerr != nil {
			return result, fmt.Errorf("lanes: save: could not go back (the work is in %s): %w", ref, uerr)
		}
		undo := []string{"update-ref", ref, old, wip}
		if old == "" {
			undo = []string{"update-ref", "-d", ref, wip}
		}
		if _, uerr := w.quiet(ctx, undo...); uerr != nil {
			r.warn("lanes: save: %v", uerr)
		}
		return result, fmt.Errorf("lanes: save: %w", errors.Join(refuse("save", "git refused to check out origin/%s", target), err))
	}
	if role == RoleDeveloper && branch != "" {
		if err := w.deleteBranch(ctx, branch, at); err != nil {
			r.warn("lanes: save: branch %s is kept: %v", branch, err)
		}
	}
	if mark, err := w.gitPath(ctx, restoredMark); err == nil {
		_ = removeFile(mark)
	}
	result.State, result.Ref, result.Commit = SaveDone, ref, wip
	return result, nil
}

// copyIndex copies an index and dates the copy before every file. Git then compares
// contents, so an edit in the second of the last index write is seen too.
func copyIndex(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		return err
	}
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	return os.Chtimes(to, old, old)
}

// installIndex makes a file the checkout's index under git's own lock. The index is
// dated at, before which its contents were read, so git looks at every file changed
// since.
func installIndex(index, from string, at time.Time) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	lock := index + ".lock"
	if err := createExclusive(lock, string(data), 0o666); err != nil {
		return err
	}
	err = os.Chtimes(lock, at, at)
	if err == nil {
		err = os.Rename(lock, index)
	}
	if err != nil {
		_ = os.Remove(lock)
	}
	return err
}

// commitTree makes a commit without a hook, a signature or a branch that moves.
func (r *Repo) commitTree(ctx context.Context, message, tree string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	out, err := r.run(ctx, []byte(message), []string{
		"GIT_AUTHOR_NAME=talos", "GIT_AUTHOR_EMAIL=talos@localhost",
		"GIT_COMMITTER_NAME=talos", "GIT_COMMITTER_EMAIL=talos@localhost",
	}, args...)
	id := strings.TrimSpace(string(out))
	if err == nil && !commitID.MatchString(id) {
		err = refuse("commit", "git printed no commit id")
	}
	return id, err
}

// packIndex commits the index of a merge, or of unresolved files, as a tree with
// one directory per stage. Intent-to-add entries are new files, not staged content,
// and are left out.
func (r *Repo) packIndex(ctx context.Context, scratch string) (string, error) {
	intended, err := r.list(ctx, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z")
	if err != nil {
		return "", err
	}
	entries, err := r.list(ctx, "ls-files", "-s", "-z")
	if err != nil {
		return "", err
	}
	var packed []string
	for _, entry := range entries {
		meta, path, ok := strings.Cut(entry, "\t")
		words := strings.Fields(meta) // mode, object, stage
		if !ok || len(words) != 3 {
			return "", refuse("save", "the index cannot be read")
		}
		if !slices.Contains(intended, path) {
			packed = append(packed, words[0]+" "+words[1]+" 0\t"+words[2]+"/"+path)
		}
	}
	stages := r.withIndex(filepath.Join(scratch, "stages"))
	if _, err := stages.run(ctx, joinNUL(packed), nil, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := stages.line(ctx, "write-tree")
	if err != nil {
		return "", err
	}
	path, err := r.gitPath(ctx, "MERGE_MSG")
	if err != nil {
		return "", err
	}
	message, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return r.commitTree(ctx, string(message), tree)
}

// unpack turns a checkout that is clean and detached at wip back into unfinished
// work: at the commit at, on branch unless it is empty, with the rest as uncommitted
// changes. Only the index and refs change, no file does. New files are
// intent-to-add, so `git diff` shows them. A merge gets its own index back, so what
// git staged stays staged and a conflict stays unresolved. tip is what branch must
// be at now; empty means that it must not exist.
func (r *Repo) unpack(ctx context.Context, wip, branch, at, tip, scratch string) error {
	if branch != "" {
		if _, err := r.quiet(ctx, "update-ref", "refs/heads/"+branch, at, tip); err != nil {
			return err
		}
		if _, err := r.quiet(ctx, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
			return err
		}
	} else if _, err := r.quiet(ctx, "update-ref", "--no-deref", "HEAD", at); err != nil {
		return err
	}
	_, stages, err := r.wipFields(ctx, wip)
	if err != nil {
		return err
	}
	if stages == "" {
		_, err := r.quiet(ctx, "reset", "-q", "-N", "HEAD", "--")
		return err
	}
	entries, err := r.list(ctx, "ls-tree", "-r", "-z", stages)
	if err != nil {
		return err
	}
	for i, entry := range entries {
		meta, path, _ := strings.Cut(entry, "\t")
		words := strings.Fields(meta) // mode, type, object
		stage, name, ok := strings.Cut(path, "/")
		if !ok || len(words) != 3 {
			return refuse("restore", "the saved index cannot be read")
		}
		entries[i] = words[0] + " " + words[2] + " " + stage + "\t" + name
	}
	scratchIndex := filepath.Join(scratch, "unpack")
	if err := removeFile(scratchIndex); err != nil {
		return err
	}
	started := time.Now()
	ix := r.withIndex(scratchIndex)
	if _, err := ix.git(ctx, "read-tree", "--empty"); err != nil {
		return err
	}
	if _, err := ix.run(ctx, joinNUL(entries), nil, "update-index", "-z", "--index-info"); err != nil {
		return err
	}
	fresh, err := ix.list(ctx, "diff-index", "--cached", "--name-only", "--no-renames", "--diff-filter=D", "-z", wip)
	if err != nil {
		return err
	}
	if err := ix.addPaths(ctx, fresh, "add", "-f", "-N"); err != nil {
		return err
	}
	_, _ = ix.git(ctx, "update-index", "-q", "--refresh") // it fails on the conflicts that it reports
	index, err := r.gitPath(ctx, "index")
	if err != nil {
		return err
	}
	if err := installIndex(index, scratchIndex, started); err != nil {
		return err
	}
	message, err := r.line(ctx, "log", "-1", "--format=%B", stages)
	if err != nil {
		return err
	}
	if message != "" {
		if err := r.writeGitFile(ctx, "MERGE_MSG", message+"\n"); err != nil {
			return err
		}
	}
	heads, err := r.savedMerge(ctx, wip, stages)
	if err != nil || len(heads) == 0 {
		return err
	}
	return r.writeGitFile(ctx, "MERGE_HEAD", strings.Join(heads, "\n")+"\n")
}

func (r *Repo) writeGitFile(ctx context.Context, name, data string) error {
	path, err := r.gitPath(ctx, name)
	if err != nil {
		return err
	}
	return replaceFile(path, []byte(data), 0o666)
}

// wipFields reads the branch and the index commit from a saved commit's message.
func (r *Repo) wipFields(ctx context.Context, wip string) (branch, stages string, err error) {
	message, err := r.line(ctx, "log", "-1", "--format=%B", wip)
	if err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(message, "\n") {
		if value, ok := strings.CutPrefix(line, "Talos-Branch:"); ok && branch == "" {
			branch = strings.TrimSpace(value)
		} else if value, ok := strings.CutPrefix(line, "Talos-Index:"); ok && stages == "" {
			stages = strings.TrimSpace(value)
		}
	}
	if branch != "" {
		if err := r.checkBranch(ctx, branch); err != nil {
			return "", "", err
		}
	}
	if stages != "" && !commitID.MatchString(stages) {
		return "", "", refuse("restore", "the saved commit cannot be read")
	}
	return branch, stages, nil
}

// savedMerge lists the commits that the saved merge was merging.
func (r *Repo) savedMerge(ctx context.Context, wip, stages string) ([]string, error) {
	line, err := r.line(ctx, "rev-list", "--parents", "--max-count=1", wip)
	if err != nil {
		return nil, err
	}
	words := strings.Fields(line) // the commit, the stage's HEAD, then the others
	if len(words) < 2 {
		return nil, refuse("restore", "the saved commit cannot be read")
	}
	return slices.DeleteFunc(words[2:], func(id string) bool { return id == stages }), nil
}

// HeldFile is a guarded config file that the saved work had changed. The checkout
// has the version of From instead.
type HeldFile struct {
	Path string
	From string
}

// RestoreState is the answer of Restore.
type RestoreState string

const (
	RestoreNone RestoreState = "none" // nothing was saved
	RestoreDone RestoreState = "restored"
	RestoreKept RestoreState = "kept" // the ref stays, see Why; nothing was touched
)

// RestoreResult is what Restore did.
type RestoreResult struct {
	State  RestoreState
	Commit string
	Branch string   // the branch the checkout is on now; empty on a detached HEAD
	Merge  []string // the heads of the merge that is in progress again

	// Why the work stays under its ref: "submodule", "origin-unread", "head-moved",
	// "checkout-dirty", "branch-held", "branch-ahead" or "checkout-refused".
	Why string
	Ref string // where the work is; after a restore, the kept ref of Held files

	Held  []HeldFile
	Older []SavedRef // earlier saves of the same role that nothing restored
}

// Restore puts saved work back in the current checkout: the branch, its local
// commits, the rest as uncommitted changes, and a merge in progress with its index.
// For docs the local commits come back as changes too. Work whose place has changed
// stays under its ref, and the answer says why.
//
// The ref goes last, once the work is back, so a restore that is cut short leaves
// the work in both places. A guarded config file that the stage changed is not put
// back; the saved commit then stays under refs/talos/kept.
func (r *Repo) Restore(ctx context.Context, issue int, role Role) (RestoreResult, error) {
	var result RestoreResult
	if err := errors.Join(checkIssue(issue), role.check()); err != nil {
		return result, err
	}
	top, err := r.top(ctx)
	if err != nil {
		return result, err
	}
	w := r.at(top)
	ref := issueRef("wip", issue, string(role))
	if result.Older, err = w.savedRefs(ctx, ref+"-*", "older"); err != nil {
		return result, err
	}
	wip, err := w.commit(ctx, ref)
	if err != nil {
		return result, err
	}
	if wip == "" {
		result.State = RestoreNone
		return result, nil
	}
	result.State, result.Commit, result.Ref = RestoreKept, wip, ref
	branch, stages, err := w.wipFields(ctx, wip)
	if err != nil {
		return result, err
	}
	at, err := w.commit(ctx, wip+"^1")
	if err != nil {
		return result, err
	}
	if at == "" {
		return result, refuse("restore", "the saved commit cannot be read")
	}
	origin, tip, why, err := w.restorable(ctx, wip, branch)
	if err != nil || why != "" {
		result.Why = why
		return result, err
	}
	// The guarded files are read before the checkout moves.
	start, err := w.mergeBase(ctx, orHead(origin), wip)
	if err == nil && start == "" {
		start, err = w.commit(ctx, "HEAD")
	}
	if err != nil {
		return result, err
	}
	held, err := w.changedConfig(ctx, wip, stages, start, at)
	if err != nil {
		return result, err
	}
	kept := ref
	if len(held) > 0 {
		if kept, err = w.keepRef(ctx, issue, ref, wip); err != nil {
			return result, err
		}
	}
	// Docs skips its push on a clean tree, so its own commits come back as changes.
	if role == RoleDocs && origin != "" {
		at = origin
	}
	scratch, err := os.MkdirTemp("", "talos-restore-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(scratch)
	if at, err = w.withoutConfig(ctx, at, held, scratch); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	ctx = context.WithoutCancel(ctx)
	if _, err := w.quiet(ctx, "checkout", "-q", "--detach", wip, "--"); err != nil {
		result.Why = "checkout-refused"
		return result, nil
	}
	lost := func(err error) error {
		return fmt.Errorf("lanes: restore: half done (the work is in %s): %w", ref, err)
	}
	if err := w.unpack(ctx, wip, branch, at, tip, scratch); err != nil {
		return result, lost(err)
	}
	if origin != "" {
		_, _ = w.quiet(ctx, "branch", "-q", "--set-upstream-to=origin/"+branch, branch)
	}
	for _, f := range held {
		if err := w.putBack(ctx, f); err != nil {
			return result, lost(err)
		}
	}
	if err := w.writeGitFile(ctx, restoredMark, wip+"\n"); err != nil {
		return result, lost(err)
	}
	// What is untracked now predates the stage that starts.
	if err := w.WriteBaseline(ctx, issue); err != nil {
		r.warn("lanes: restore: %v", err)
	}
	if result.Merge, err = w.savedMerge(ctx, wip, stages); err != nil {
		return result, lost(err)
	}
	if _, err := w.quiet(ctx, "update-ref", "-d", ref, wip); err != nil {
		r.warn("lanes: restore: %s stays: %v", ref, err)
	}
	result.State, result.Branch, result.Held, result.Ref = RestoreDone, branch, held, ""
	if len(held) > 0 {
		result.Ref = kept
	}
	return result, nil
}

func orHead(commit string) string {
	if commit == "" {
		return "HEAD"
	}
	return commit
}

// restorable checks that saved work can go back into this checkout. origin is the
// head of origin's branch, empty when it has none, and tip that of the local one.
func (r *Repo) restorable(ctx context.Context, wip, branch string) (origin, tip, why string, err error) {
	if nested, err := r.nested(ctx); err != nil {
		return "", "", "", err
	} else if nested {
		return "", "", "submodule", nil
	}
	if branch != "" {
		if ferr := r.fetchBranch(ctx, branch); ferr == nil {
			if origin, err = r.commit(ctx, "refs/remotes/origin/"+branch); err != nil {
				return "", "", "", err
			}
		} else if _, lerr := r.git(ctx, "ls-remote", "--exit-code", "origin", "refs/heads/"+branch); gitCode(lerr) != 2 {
			// Only 2 says that origin has no such branch. Anything else leaves the
			// head unknown, and an old tracking ref must not stand in for it.
			return "", "", "origin-unread", ctx.Err()
		}
	}
	if origin != "" {
		if part, err := r.test(ctx, "merge-base", "--is-ancestor", origin, wip); err != nil {
			return "", "", "", err
		} else if !part {
			return "", "", "head-moved", nil
		}
	}
	clean, err := r.test(ctx, "diff", "--quiet", "HEAD")
	if err != nil {
		return "", "", "", err
	}
	lost, err := r.unreferenced(ctx, "HEAD")
	if err != nil {
		return "", "", "", err
	}
	if !clean || lost {
		return "", "", "checkout-dirty", nil
	}
	if branch == "" {
		return origin, "", "", nil
	}
	if held, err := r.heldElsewhere(ctx, branch); err != nil {
		return "", "", "", err
	} else if held {
		return "", "", "branch-held", nil
	}
	if tip, err = r.commit(ctx, "refs/heads/"+branch); err != nil || tip == "" {
		return origin, "", "", err
	}
	ahead, err := r.line(ctx, "rev-list", "--max-count=1", tip, "--not", wip)
	if err != nil {
		return "", "", "", err
	}
	if ahead != "" {
		return "", "", "branch-ahead", nil
	}
	return origin, tip, "", nil
}

func (r *Repo) mergeBase(ctx context.Context, a, b string) (string, error) {
	base, err := r.line(ctx, "merge-base", a, b)
	if gitCode(err) == 1 {
		return "", nil
	}
	return base, err
}

// guardedPaths are the guarded config files inside this checkout, relative to it. A
// file reached through a link is both the link and its target.
func (r *Repo) guardedPaths() []string {
	files := r.opts.GuardedFiles
	if files == nil {
		files = []string{"talos.pipeline.json"}
	}
	top := realPath(r.dir)
	var paths []string
	for _, file := range files {
		if !filepath.IsAbs(file) {
			file = filepath.Join(r.dir, file)
		}
		for _, path := range []string{filepath.Join(realPath(filepath.Dir(file)), filepath.Base(file)), realPath(file)} {
			rel, err := filepath.Rel(top, path)
			if err == nil && rel != "." && within(top, path) && !slices.Contains(paths, rel) {
				paths = append(paths, rel)
			}
		}
	}
	return paths
}

// changedConfig finds the guarded files whose version in the saved work, or in the
// stage's own commits, the stage made: it is not the version the work began on, nor
// the base branch's, nor that of a commit being merged. From is where the checkout
// goes back to: the start, or the base as the work had merged it when the base
// changed the file since.
func (r *Repo) changedConfig(ctx context.Context, wip, stages, start, at string) ([]HeldFile, error) {
	paths := r.guardedPaths()
	if len(paths) == 0 {
		return nil, nil
	}
	known := []string{start}
	was, now := start, start
	name, err := r.baseBranch(ctx)
	if err != nil {
		return nil, err
	}
	base, err := r.commit(ctx, "refs/remotes/origin/"+name)
	if err != nil {
		return nil, err
	}
	if base != "" {
		known = append(known, base)
		before, err := r.mergeBase(ctx, start, base)
		if err != nil {
			return nil, err
		}
		after, err := r.mergeBase(ctx, wip, base)
		if err != nil {
			return nil, err
		}
		if before != "" && after != "" {
			was, now = before, after
		}
	}
	heads, err := r.savedMerge(ctx, wip, stages)
	if err != nil {
		return nil, err
	}
	known = append(known, heads...)
	var held []HeldFile
	for _, path := range paths {
		version := map[string]string{}
		for _, commit := range append([]string{wip, at, was, now}, known...) {
			if version[commit], err = r.resolve(ctx, commit+":"+path); err != nil {
				return nil, err
			}
		}
		made := func(commit string) bool {
			return !slices.ContainsFunc(known, func(k string) bool { return version[k] == version[commit] })
		}
		if made(wip) || made(at) {
			from := start
			if version[was] != version[now] {
				from = now
			}
			held = append(held, HeldFile{Path: path, From: from})
		}
	}
	return held, nil
}

// withoutConfig returns at, or one commit on top of it that undoes the stage's
// change to the held files, so that a push carries none.
func (r *Repo) withoutConfig(ctx context.Context, at string, held []HeldFile, scratch string) (string, error) {
	if len(held) == 0 {
		return at, nil
	}
	ix := r.withIndex(filepath.Join(scratch, "config"))
	if _, err := ix.git(ctx, "read-tree", at); err != nil {
		return "", err
	}
	for _, f := range held {
		entry, err := ix.line(ctx, "--literal-pathspecs", "ls-tree", f.From, "--", f.Path)
		if err != nil {
			return "", err
		}
		args := []string{"update-index", "--force-remove", "--", f.Path}
		if entry != "" {
			words := strings.Fields(entry) // mode, type, object, path
			if len(words) < 4 {
				return "", refuse("restore", "%s cannot be read", f.Path)
			}
			args = []string{"update-index", "--add", "--cacheinfo", words[0] + "," + words[2] + "," + f.Path}
		}
		if _, err := ix.git(ctx, args...); err != nil {
			return "", err
		}
	}
	tree, err := ix.line(ctx, "write-tree")
	if err != nil {
		return "", err
	}
	if same, err := r.resolve(ctx, at+"^{tree}"); err != nil || same == tree {
		return at, err
	}
	return r.commitTree(ctx, "chore(talos): leave the guarded config as it was\n", tree, at)
}

// putBack gives a held file the version it had before the stage.
func (r *Repo) putBack(ctx context.Context, f HeldFile) error {
	id, err := r.resolve(ctx, f.From+":"+f.Path)
	if err != nil {
		return err
	}
	if id != "" {
		_, err := r.quiet(ctx, "--literal-pathspecs", "checkout", "-q", f.From, "--", f.Path)
		return err
	}
	if _, err := r.quiet(ctx, "--literal-pathspecs", "rm", "-q", "-f", "--cached", "--ignore-unmatch", "--", f.Path); err != nil {
		return err
	}
	return removeFile(filepath.Join(r.dir, f.Path))
}

// keepRef puts a saved commit under refs/talos/kept, which nothing deletes.
func (r *Repo) keepRef(ctx context.Context, issue int, ref, commit string) (string, error) {
	role, _, _ := strings.Cut(ref[strings.LastIndexByte(ref, '/')+1:], "-")
	kept := issueRef("kept", issue, role+"-"+commit[:8])
	_, err := r.quiet(ctx, "update-ref", kept, commit)
	return kept, err
}

func (r *Repo) savedRefs(ctx context.Context, pattern, why string) ([]SavedRef, error) {
	out, err := r.line(ctx, "for-each-ref", "--format=%(objectname) %(refname)", pattern)
	if err != nil {
		return nil, err
	}
	var refs []SavedRef
	for _, line := range strings.Split(out, "\n") {
		if commit, ref, ok := strings.Cut(line, " "); ok {
			refs = append(refs, SavedRef{Ref: ref, Commit: commit, Why: why})
		}
	}
	return refs, nil
}

// SavedWork lists the saved work of an issue that no Restore has put back.
func (r *Repo) SavedWork(ctx context.Context, issue int) ([]SavedRef, error) {
	if err := checkIssue(issue); err != nil {
		return nil, err
	}
	return r.savedRefs(ctx, issueRef("wip", issue, ""), "unrestored")
}

// keepSaved moves the saved work of a finished issue to names nothing deletes.
func (r *Repo) keepSaved(ctx context.Context, issue int) ([]SavedRef, error) {
	refs, err := r.SavedWork(ctx, issue)
	if err != nil {
		return nil, err
	}
	for i, saved := range refs {
		kept, err := r.keepRef(ctx, issue, saved.Ref, saved.Commit)
		if err != nil {
			r.warn("lanes: %s stays: %v", saved.Ref, err)
			continue
		}
		if _, err := r.quiet(ctx, "update-ref", "-d", saved.Ref, saved.Commit); err != nil {
			r.warn("lanes: %s stays too: %v", saved.Ref, err)
		}
		refs[i].Ref = kept
	}
	return refs, nil
}

// ── Docs ────────────────────────────────────────────────────────────────────

// CommitDocs is the one git write of the docs stage: it commits the named files and
// pushes them to the pull request's head branch, which the checkout must be on. The
// repository's commit hooks run. An empty message gets the default one. It returns
// HEAD, also beside an ErrPushFailed.
func (r *Repo) CommitDocs(ctx context.Context, pr int, message string, files ...string) (string, error) {
	const op = "commit-docs"
	if pr < 1 || len(files) == 0 {
		return "", refuse(op, "a pull request and at least one file are needed")
	}
	if role := r.getenv("TALOS_ROLE"); role != "" && role != string(RoleDocs) {
		return "", refuse(op, "this is the docs stage's alone")
	}
	branch, err := r.branch(ctx)
	if err != nil {
		return "", err
	}
	base, err := r.baseBranch(ctx)
	if err != nil {
		return "", err
	}
	if branch == "" {
		return "", refuse(op, "the checkout is not on a branch")
	}
	if branch == "main" || branch == "master" || branch == base {
		return "", refuse(op, "the checkout is on %s, a base branch", branch)
	}
	head, err := r.prHead(ctx, pr)
	if err != nil {
		return "", err
	}
	if branch != head {
		return "", refuse(op, "the checkout is on %s, not the head branch of pull request %d", branch, pr)
	}
	if clean, err := r.test(ctx, "diff", "--cached", "--quiet"); err != nil {
		return "", err
	} else if !clean {
		return "", refuse(op, "the index already has staged changes")
	}
	for _, file := range files {
		if !r.docsFile(ctx, file) {
			return "", refuse(op, "not a file of this checkout: %s", showPaths([]string{file}))
		}
	}
	// The index was clean, so a refusal from here on only has to empty it.
	unstage := func(err error) (string, error) {
		_, _ = r.git(context.WithoutCancel(ctx), "reset", "-q")
		return "", err
	}
	// Without -f git itself refuses an ignored path and one outside the checkout.
	if _, err := r.git(ctx, append([]string{"--literal-pathspecs", "add", "--"}, files...)...); err != nil {
		return unstage(err)
	}
	top, err := r.top(ctx)
	if err != nil {
		return unstage(err)
	}
	hits, err := r.at(top).forbiddenStaged(ctx, op)
	if err != nil {
		return unstage(err)
	}
	if len(hits) > 0 {
		return unstage(refuse(op, "a forbidden-files pattern matches %s", showPaths(hits)))
	}
	same, err := r.test(ctx, "diff", "--cached", "--quiet")
	if err != nil {
		return unstage(err)
	}
	if !same {
		if strings.TrimSpace(message) == "" {
			message = fmt.Sprintf("docs: update docs (#%d)", pr)
		}
		if _, err := r.git(ctx, "commit", "-q", "-m", message); err != nil {
			return unstage(err)
		}
	}
	commit, err := r.commit(ctx, "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := r.git(ctx, "push", "-q", "origin", "HEAD:refs/heads/"+branch); err != nil {
		return commit, fmt.Errorf("%w: %w", ErrPushFailed, err)
	}
	return commit, nil
}

// docsFile is true for a regular file, or a tracked one that was deleted.
func (r *Repo) docsFile(ctx context.Context, file string) bool {
	path := file
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.dir, path)
	}
	if info, err := os.Lstat(path); err == nil {
		return info.Mode().IsRegular()
	}
	_, err := r.git(ctx, "--literal-pathspecs", "ls-files", "--error-unmatch", "--", file)
	return err == nil
}

// DocsPushed returns nil when nothing of a docs branch is missing from the pull
// request's head: no local commit, and in the worktree that has the branch no change
// or new file since the stage started. head is that commit; empty is origin's
// branch, fetched. With skipped set, for a round in which no docs stage ran, only
// uncommitted documentation counts. What cannot be read is missing.
func (r *Repo) DocsPushed(ctx context.Context, branch, head string, skipped bool) error {
	const op = "docs-pushed"
	if err := r.checkBranch(ctx, branch); err != nil {
		return err
	}
	if head != "" && !commitID.MatchString(head) {
		return refuse(op, "%q is not a commit id", head)
	}
	base, err := r.baseBranch(ctx)
	if err != nil {
		return err
	}
	if branch == "main" || branch == "master" || branch == base {
		return nil // docs never commits there
	}
	tip, err := r.commit(ctx, "refs/heads/"+branch)
	if err != nil || tip == "" {
		return err
	}
	known := ""
	if head != "" {
		if known, err = r.commit(ctx, head); err != nil {
			return err
		}
	}
	if known == "" {
		if err := r.fetchBranch(ctx, branch); err != nil {
			return err
		}
		if head == "" {
			head = "refs/remotes/origin/" + branch
		}
	}
	ahead, err := r.line(ctx, "rev-list", "--max-count=1", head+".."+tip)
	if err != nil {
		return err
	}
	if ahead != "" {
		return refuse(op, "%s has commits that are not in the pull request's head", branch)
	}
	trees, err := r.Worktrees(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(trees, func(w Worktree) bool { return w.Branch == branch })
	if i < 0 || !isDir(trees[i].Path) {
		return nil
	}
	holder := r.at(trees[i].Path)
	if skipped {
		edits, err := holder.git(ctx, "--no-optional-locks", "status", "--porcelain", "--untracked-files=no", "--", "*.md", "docs")
		if err != nil {
			return err
		}
		if len(edits) > 0 {
			return refuse(op, "%s has documentation edits that are not committed", holder.dir)
		}
		return nil
	}
	dir, err := r.handoffDir(ctx)
	if err != nil {
		return err
	}
	files, err := holder.changedFiles(ctx)
	if err != nil {
		return err
	}
	before := map[string]string{}
	if issue := issueIn(issueTailForm, branch); issue != 0 {
		before = loadDirty(filepath.Join(dir, strconv.Itoa(issue)+".dirty"), holder.dir)
	}
	var changed, fresh []string
	for _, f := range files {
		switch {
		case f.digest != "" && before[f.path] == f.digest:
		case f.status != "??":
			changed = append(changed, f.path)
		case !strings.HasPrefix(f.path, ".talos/") && !strings.HasPrefix(f.path, ".claude/worktrees/") && !strings.HasPrefix(f.path, ".talos-lane-"):
			fresh = append(fresh, f.path)
		}
	}
	if len(changed) > 0 {
		return refuse(op, "%s has changes that are not committed: %s (commit-docs)", holder.dir, showPaths(changed))
	}
	if len(fresh) > 0 {
		return refuse(op, "%s has new files that were never committed: %s (commit-docs)", holder.dir, showPaths(fresh))
	}
	return nil
}
