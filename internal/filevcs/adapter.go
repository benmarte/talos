// Package filevcs is the offline "file" provider of Talos: the work items are
// the checklist lines of one local markdown file (plan.md), and the check
// evidence of a commit is a table under the Git common directory. It answers
// the verbs of pipeline-vcs.sh v0.29.0 as that provider did, and never uses the
// network.
package filevcs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// EnvRequiredChecks names the Env entry that carries the resolved
	// merge.required_checks, one check name per line.
	EnvRequiredChecks = "TALOS_REQUIRED_CHECKS"
	// EnvTemplatesDir names the Env entry that carries the resolved
	// comments.templates_dir. Unset means templates/comments under Options.Dir.
	EnvTemplatesDir = "TALOS_COMMENT_TEMPLATES_DIR"

	defaultPlan      = "plan.md"
	defaultTemplates = "templates/comments"
)

// Options configures an Adapter.
type Options struct {
	// Dir is the directory the command runs in: relative paths start here and
	// Git is asked here. Empty means the current directory.
	Dir string
	// Repo is only what resolve-repo prints.
	Repo string
	// Base, Org and Project are not used by the file provider.
	Base, Org, Project string
	// Endpoint is the plan file, the resolved vcs.file.source.path. Empty
	// means plan.md. A relative path starts at Dir.
	Endpoint string
	// Token is not used; it is only kept out of messages.
	Token string
	// Env is the environment as "NAME=value" entries. Nil means the
	// environment of this process.
	Env []string
	// Client is not used: this provider makes no request.
	Client *http.Client
}

// Adapter answers provider verbs from local files. It is safe for concurrent
// use, also by several processes on one plan file.
type Adapter struct {
	dir   string
	repo  string
	plan  string
	token string
	env   []string

	mu      sync.Mutex
	notices []string
}

// exitError is a refusal or a verdict with the exit status of the reference
// command line.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// ExitCode returns the process exit status that belongs to the error.
func (e *exitError) ExitCode() int { return e.code }

func fail(code int, format string, args ...any) error {
	return &exitError{code: code, msg: fmt.Sprintf(format, args...)}
}

// New returns an Adapter for the plan file named by opts. The file itself is
// not read here: it need not exist until a verb needs it.
func New(opts Options) (*Adapter, error) {
	a := &Adapter{repo: opts.Repo, token: opts.Token}
	if opts.Env != nil {
		a.env = append([]string{}, opts.Env...)
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, a.clean(fail(1, "pipeline-vcs: file provider: could not resolve the working directory: %v", cause(err)))
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, a.clean(fail(1, "pipeline-vcs: file provider: could not read the directory %s: %v", dir, cause(err)))
	}
	if !st.IsDir() {
		return nil, a.clean(fail(1, "pipeline-vcs: file provider: %s is not a directory", dir))
	}
	a.dir = dir
	plan := opts.Endpoint
	if plan == "" {
		plan = defaultPlan
	}
	if strings.Contains(plan, "://") || strings.ContainsAny(plan, "\x00\r\n") {
		return nil, fail(1, "pipeline-vcs: file provider: the plan file must be a local path")
	}
	a.plan = a.resolve(plan)
	return a, nil
}

// Notices returns the messages the reference writes to stderr although the verb
// succeeds (the no-op notes, a fallback note, a passed check summary), oldest
// first, and forgets them. With concurrent calls to Do they are not separated
// by call.
func (a *Adapter) Notices() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := a.notices
	a.notices = nil
	return n
}

func (a *Adapter) notice(format string, args ...any) {
	msg := a.redact(fmt.Sprintf(format, args...))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.notices = append(a.notices, msg)
}

// Do runs one provider verb and returns what the reference prints on stdout. A
// non-zero status is an error with an ExitCode method whose text is the stderr
// message; stdout can be non-empty beside it (a failed check table, UNKNOWN).
// --dry-run and --allow-closed are accepted anywhere in args. A nil stdin is a
// closed one; an empty, non-nil one is empty input.
func (a *Adapter) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	out, err := a.do(ctx, verb, args, stdin)
	return out, a.clean(err)
}

// call is one verb after the global flags are taken out of its arguments.
type call struct {
	verb  string
	args  []string
	stdin []byte
	dry   bool
}

// arg returns argument i, or "" when it was not given.
func (c *call) arg(i int) string {
	if i < len(c.args) {
		return c.args[i]
	}
	return ""
}

func newCall(verb string, args []string, stdin []byte) *call {
	c := &call{verb: verb, stdin: stdin}
	for _, v := range args {
		switch v {
		case "--dry-run":
			c.dry = true
		case "--allow-closed":
		default:
			c.args = append(c.args, v)
		}
	}
	return c
}

// readVerbs are the verbs a read-only judgment run (TALOS_RESULT_READONLY=1)
// may call. list-issues and view-issue are left out on purpose: here they can
// write ids into the plan.
var readVerbs = wordSet(`capabilities resolve-repo slug-for current-user user-id issue-assignees
	list-assignees list-sprint has-spec check-epic-acceptance read-comments previous-comment
	read-attempt check-attempt list-prs view-pr diff-pr pr-files pr-head pr-head-ref
	pr-merge-commit pr-state pr-behind pr-is-draft pr-mergeable pr-closes-issue
	check-approval-sha check-pr-body check-pr-files check-closing-keyword find-pr
	base-protection required-roles pr-ci-runs pr-checks pr-checks-required ref-checks-required
	ci-failure-excerpt rate-limit list-default-commits list-regresses list-merged-prs`)

// commonVerbs do not depend on the provider. The caller answers them once for
// all providers.
var commonVerbs = wordSet(`capabilities slug-for assert-sync draft-append design-write design-copy
	design-serve design-kit forbidden-files-patterns forbidden-files-judge`)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

func (a *Adapter) do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if verb == "" {
		return nil, fail(1, "Usage: pipeline-vcs.sh [--dry-run] <verb> [args...]")
	}
	c := newCall(verb, args, stdin)
	if v, _ := a.lookup("TALOS_RESULT_READONLY"); v == "1" && !readVerbs[verb] {
		return nil, fail(2, "pipeline-vcs: reason=result-readonly")
	}
	switch verb {
	case "list-issues", "view-issue", "comment-issue", "close-issue", "create-issue", "batch-members":
		return a.issues(ctx, c)
	case "ref-checks-required":
		return a.refChecksRequired(ctx, c)
	case "pr-checks-required":
		if _, err := takeWait(c.args); err != nil {
			return nil, err
		}
		// Closed, not open: a file plan has no PR whose checks could pass.
		return nil, fail(1, "pipeline-vcs: pr-checks-required: not supported for provider file (fail closed)")
	case "resolve-repo":
		if a.repo == "" {
			return nil, fail(1, "pipeline-vcs: resolve-repo: vcs.repo is not set")
		}
		return []byte(a.repo + "\n"), nil
	}
	return a.withoutPRs(c)
}

var sha40 = regexp.MustCompile(`^[0-9a-f]{40}$`)

// takeSHA removes every --sha <sha> from the arguments and returns the last
// value. done is the word for what did not happen when the value is bad.
func (c *call) takeSHA(done string) (string, error) {
	sha := ""
	var keep []string
	for i := 0; i < len(c.args); i++ {
		if c.args[i] != "--sha" {
			keep = append(keep, c.args[i])
			continue
		}
		i++
		sha = c.arg(i)
		if !sha40.MatchString(sha) {
			return "", fail(1, "pipeline-vcs: %s: --sha needs a 40-character lowercase hex commit sha (got '%s'); nothing %s", c.verb, sha, done)
		}
	}
	c.args = keep
	return sha, nil
}

// withoutPRs answers every other verb. The file provider has no pull requests,
// labels, assignees or hosted CI, so each answer is a fixed no-op, a refusal or
// a usage error, with the status the reference gives it.
func (a *Adapter) withoutPRs(c *call) ([]byte, error) {
	switch c.verb {
	case "create-pr":
		if c.arg(1) == "-" && firstTextLine(c.stdin) == "" {
			return nil, fail(1, "pipeline-vcs: create-pr: no title on stdin")
		}
		return a.noop("file mode: no PR created — developer should commit to branch and record it via comment-issue")

	case "merge-pr":
		if _, err := c.takeSHA("merged"); err != nil {
			return nil, err
		}
		for _, name := range []string{"ISSUE", "PR_LABELS", "ISSUE_LABELS", "BASE_SHA", "TREE"} {
			if _, set := a.lookup("TALOS_MERGE_" + name); set {
				return nil, fail(5, "pipeline-vcs: merge-pr: invalid landing snapshot; nothing merged")
			}
		}
		return a.noop("file mode: no PR to merge — orchestrator should close-issue directly after verifying the branch")

	case "enqueue-pr":
		if _, err := c.takeSHA("queued"); err != nil {
			return nil, err
		}
		return nil, notImplemented(2, c.verb)

	case "rerun-ci":
		sha, err := c.takeSHA("re-run")
		if err != nil {
			return nil, err
		}
		if sha != "" {
			return nil, fail(1, "pipeline-vcs: rerun-ci --sha: not supported for provider file")
		}
		return a.notApplicable(c.verb)

	case "check-pr-body":
		if !allDigits(c.arg(0)) {
			return nil, fail(2, "pipeline-vcs: check-pr-body: <pr> must be a number (got '%s')", c.arg(0))
		}
		return a.notApplicable(c.verb)

	case "diff-pr", "pr-checks", "list-prs", "view-pr", "find-pr", "check-pr-files", "pr-files",
		"check-closing-keyword", "check-epic-acceptance":
		return a.notApplicable(c.verb)

	case "assign-pr":
		return a.noop("file mode: assign-pr not applicable — no PRs in file mode")

	case "checkout-pr":
		return a.noop("file mode: checkout-pr not applicable — use 'git checkout <branch>'")

	case "approve-pr":
		if err := a.bodyFlag(c); err != nil {
			return nil, err
		}
		return a.noop("file mode: approve-pr not applicable — no PR review in file mode")

	case "label-pr":
		for i := 1; i < len(c.args); i++ {
			if c.args[i] != "--add" {
				continue
			}
			if i++; i >= len(c.args) {
				return nil, fail(2, "pipeline-vcs: label-pr: --add needs a value; Usage: label-pr <n> [--add <label>]... [--remove <label>]... [--require-marker]")
			}
		}
		return a.noop("file mode: label tracking not applicable (pipeline state = checkbox)")

	case "label-issue":
		return a.noop("file mode: label tracking not applicable (pipeline state = checkbox)")

	case "ready-pr", "draft-pr", "pr-is-draft", "pr-ci-runs", "pr-closes-issue":
		return nil, fail(2, "pipeline-vcs: %s: not supported for provider file (exit 2, unverified)", c.verb)

	case "update-branch":
		return nil, fail(2, "file mode: update-branch not applicable in file mode")

	case "issue-assignees", "unassign-issue", "list-assignees":
		return nil, fail(2, "file mode: %s not applicable in file mode", c.verb)

	case "current-user":
		return nil, fail(1, "pipeline-vcs: current-user: no identity in file mode")

	case "list-default-commits", "list-regresses":
		return nil, fail(1, "pipeline-vcs: %s: not available for provider file (no commits or PR bodies to read)", c.verb)

	case "pr-mergeable":
		return []byte("UNKNOWN\n"), fail(2, "file mode: pr-mergeable not applicable in file mode")

	case "ci-failure-excerpt":
		return []byte("ci-failure-excerpt: unavailable (the file provider has no CI log reader)\n"), nil

	case "renders-mermaid":
		return nil, fail(1, "pipeline-vcs: renders-mermaid: provider file does not draw mermaid blocks")

	case "edit-pr-body", "mark-needs-owner", "list-needs-owner", "upsert-pr-comment", "attach-files",
		"attach-design", "evidence-prune", "list-merged-prs", "rate-limit", "cancel-pr-runs",
		"cancel-ref-runs", "list-sprint":
		return nil, notImplemented(2, c.verb)

	case "has-spec", "post-approval", "post-verdict", "conflict-files":
		return nil, notImplemented(1, c.verb)

	case "post-threat-model", "post-design":
		if !allDigits(c.arg(0)) || len(c.args) != 3 || c.args[1] != "--body-file" {
			return nil, fail(2, "pipeline-vcs: %s: Usage: %s <n> --body-file <path|->", c.verb, c.verb)
		}
		return nil, notImplemented(2, c.verb)

	case "previous-comment":
		if !regexp.MustCompile(`^[1-9][0-9]*$`).MatchString(c.arg(0)) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(c.arg(1)) {
			return nil, fail(2, "pipeline-vcs: usage: previous-comment <pr> <sha256>")
		}
		return nil, unknownVerb("read-comments")

	case "check-approval-sha":
		requireCI := slices.Contains(c.args, "--require-ci")
		rest := slices.DeleteFunc(slices.Clone(c.args), func(s string) bool { return s == "--require-ci" })
		if requireCI && !c.dry && len(rest) > 0 && allDigits(rest[0]) {
			return nil, fail(1, "check-approval-sha: ci: missing")
		}
		return nil, unknownVerb(c.verb)

	case "required-roles":
		if !allDigits(c.arg(0)) {
			return nil, fail(1, "pipeline-vcs: required-roles: PR number must be numeric (got '%s')", c.arg(0))
		}
		return nil, fail(1, "pipeline-vcs: required-roles: the stage policy is resolved by the caller, not by provider file; require every enabled role")

	case "comment-pr":
		if err := a.commentBody(c); err != nil {
			return nil, err
		}
		return nil, unknownVerb(c.verb)
	}
	if commonVerbs[c.verb] {
		return nil, fail(2, "pipeline-vcs: %s: does not depend on the provider and is not handled by provider file", c.verb)
	}
	return nil, unknownVerb(c.verb)
}

// noop is a verb the reference accepts without doing anything: exit 0, nothing
// on stdout, one note.
func (a *Adapter) noop(note string) ([]byte, error) {
	a.notice("%s", note)
	return nil, nil
}

func (a *Adapter) notApplicable(verb string) ([]byte, error) {
	return a.noop("file mode: " + verb + " not applicable in file mode")
}

func notImplemented(code int, verb string) error {
	return fail(code, "pipeline-vcs: %s: not implemented for provider 'file'", verb)
}

func unknownVerb(verb string) error {
	return fail(1, "pipeline-vcs: unknown verb in file mode: %s", verb)
}

// lookup reads one variable of the environment the adapter was given. As in a
// process environment built from such a list, the last entry of a name wins.
func (a *Adapter) lookup(name string) (string, bool) {
	if a.env == nil {
		return os.LookupEnv(name)
	}
	for i := len(a.env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(a.env[i], "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

// resolve makes a path absolute against the working directory. It is not
// cleaned, so a message shows the path as it was configured.
func (a *Adapter) resolve(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return a.dir + string(filepath.Separator) + path
}

// git runs one local, read-only Git query and returns its output without the
// final newline.
func (a *Adapter) git(ctx context.Context, args ...string) (string, error) {
	path, _ := a.lookup("PATH")
	var executable string
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		name := filepath.Join(dir, "git")
		if info, err := os.Stat(name); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
			executable = name
			break
		}
	}
	if executable == "" {
		return "", exec.ErrNotFound
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = a.dir
	cmd.Env = a.env
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// clean removes the token and control characters from an error's text.
func (a *Adapter) clean(err error) error {
	if err == nil {
		return nil
	}
	var e *exitError
	if !errors.As(err, &e) {
		return &exitError{code: 1, msg: a.redact(err.Error())}
	}
	return &exitError{code: e.code, msg: a.redact(e.msg)}
}

func (a *Adapter) redact(s string) string {
	if a.token != "" {
		s = strings.ReplaceAll(s, a.token, "[redacted]")
	}
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// cause is the reason inside an os error, without the path or paths of it.
func cause(err error) error {
	var p *os.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	var l *os.LinkError
	if errors.As(err, &l) {
		return l.Err
	}
	return err
}
