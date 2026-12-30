// Package azvcs is the Azure DevOps provider adapter: the provider verbs that
// scripts/pipeline-vcs.sh answered for vcs.provider azure in Talos v0.29.0, with
// the same arguments, standard output and exit statuses, over the Azure DevOps
// REST API instead of the az command line.
//
// Configuration that Options has no field for comes from Options.Env. A config
// key is read from TALOS_CFG_ followed by the key in upper case with every dot
// as an underscore (merge.method is TALOS_CFG_MERGE_METHOD, a list has one entry
// per line). A key that is not there takes the v0.29.0 default. A key that is
// there but empty counts as set, as in the config files.
//
// The common policy and routing stay with the caller: approvals, the landing
// lock and tree check, the write journal and the hand events.
package azvcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Options configures an Adapter. Values are taken as the config holds them:
// Repo and Project are literal names, never percent-encoded ones.
type Options struct {
	// Dir is the checkout the caller works in: relative paths and git use it.
	// Repo is vcs.repo ("name" or "project/name"); when it is empty the name
	// comes from the origin remote in Dir, where it is percent-encoded.
	// Base is base_branch. Org is vcs.azure.org_url, Project vcs.azure.project.
	// Endpoint, when set, is the organization URL that requests go to instead
	// of Org. Token is a personal access token or an Entra access token.
	Dir, Repo, Base, Org, Project, Endpoint, Token string

	// Env holds NAME=value entries. Nil means the environment of this process.
	Env []string

	// Client sends the requests. Its redirect policy and cookie jar are not
	// used: no redirect is ever followed with the token.
	Client *http.Client
}

// Adapter answers provider verbs for one repository. It is safe for concurrent
// use: every Do keeps its own state.
type Adapter struct {
	opts    Options
	env     map[string]string
	client  *http.Client
	api     string
	auth    string
	secrets []string
	authErr string
}

// failure is the error of a verb that ended with a non-zero status.
type failure struct {
	code      int
	text      string
	ambiguous bool
	cause     error
}

// Error returns what the command line printed on standard error.
func (f *failure) Error() string { return f.text }

// ExitCode returns the status the command line exited with.
func (f *failure) ExitCode() int { return f.code }

// Ambiguous reports that a write got no reliable answer: it may have been
// applied, so it must not be repeated before it was looked up.
func (f *failure) Ambiguous() bool { return f.ambiguous }

// Unwrap returns the context error that ended the call, if any.
func (f *failure) Unwrap() error { return f.cause }

type notesKey struct{}

// WithNotes returns a context whose Do calls hand every line a successful verb
// would have printed on standard error to sink. The lines of a failed verb are
// the text of its error instead.
func WithNotes(ctx context.Context, sink func(line string)) context.Context {
	return context.WithValue(ctx, notesKey{}, sink)
}

type designDraftKey struct{}

// WithDesignDraftPosted notifies the caller as soon as Azure accepts a draft,
// before read-back, promotion or cleanup can fail or be interrupted.
func WithDesignDraftPosted(ctx context.Context, notify func()) context.Context {
	return context.WithValue(ctx, designDraftKey{}, notify)
}

// New checks the options and returns the adapter. It makes no request. A
// missing organization, project, repository or token is reported by the verbs
// that need it.
func New(opts Options) (*Adapter, error) {
	a := &Adapter{opts: opts, env: map[string]string{}}
	entries := opts.Env
	if entries == nil {
		entries = os.Environ()
	}
	for _, entry := range entries {
		if name, value, ok := strings.Cut(entry, "="); ok && name != "" {
			a.env[name] = value
		}
	}
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, &failure{code: 1, text: "azvcs: the working directory cannot be resolved"}
	}
	a.opts.Dir = abs
	a.opts.Org = strings.TrimRight(strings.TrimSpace(opts.Org), "/")
	if a.api, err = organizationURL(a.opts.Org, opts.Endpoint); err != nil {
		return nil, &failure{code: 1, text: "azvcs: " + err.Error()}
	}
	a.setToken()
	client := http.Client{Timeout: 5 * time.Minute}
	if opts.Client != nil {
		client = *opts.Client
	}
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a.client = &client
	return a, nil
}

// organizationURL returns the base URL of every request, "" when nothing names
// an organization. An organization given as a bare name is under Endpoint, else
// under the hosted service.
func organizationURL(org, endpoint string) (string, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	switch {
	case org == "" && endpoint == "":
		return "", nil
	case org == "" || endpoint != "" && strings.Contains(org, "://"):
		return checkedURL(endpoint)
	case strings.Contains(org, "://"):
		return checkedURL(org)
	case strings.ContainsAny(org, "/\\") || org == "." || org == "..":
		return "", errors.New("the organization must be an https URL such as https://dev.azure.com/acme")
	case endpoint == "":
		endpoint = "https://dev.azure.com"
	}
	return checkedURL(endpoint + "/" + quote(org, ""))
}

// checkedURL refuses a base that could send the token somewhere unsafe: plain
// http is only for a loopback host.
func checkedURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || strings.ContainsAny(raw, " \t\r\n\"") {
		return "", errors.New("the organization URL is not a valid URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", errors.New("the organization URL must not hold credentials, a query or a fragment")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return "", errors.New("the organization URL must be https")
	}
	return raw, nil
}

// setToken prepares the Authorization header. An Entra access token is a JWT
// and goes as a bearer token; anything else is a personal access token, which
// goes as the password of basic authentication.
func (a *Adapter) setToken() {
	token := strings.TrimSpace(a.opts.Token)
	if token == "" {
		token = strings.TrimSpace(a.env["AZURE_DEVOPS_EXT_PAT"])
	}
	if token == "" {
		a.authErr = "could not get an Azure DevOps access token — set AZURE_DEVOPS_EXT_PAT (or the variable vcs.token_env names) or vcs.token_command; 'az login' is used only for a hosted organization when vcs.token_env is unset"
		return
	}
	for _, r := range token {
		if r < 0x21 || r > 0x7e || r == '"' {
			a.authErr = "the Azure DevOps access token holds a character that no token has"
			return
		}
	}
	a.secrets = []string{token}
	if strings.HasPrefix(token, "eyJ") && strings.Count(token, ".") == 2 {
		a.auth = "Bearer " + token
		return
	}
	basic := basicCredentials(token)
	a.secrets = append(a.secrets, basic)
	a.auth = "Basic " + basic
}

// redact removes the credentials from a text that leaves the adapter.
func (a *Adapter) redact(text string) string {
	for _, secret := range a.secrets {
		text = strings.ReplaceAll(text, secret, "[redacted]")
	}
	return text
}

// configDefaults are the v0.29.0 table defaults of the keys the verbs read.
var configDefaults = map[string]string{
	"board.azure_states.done":       "Done",
	"comments.enabled":              "true",
	"comments.header":               "**Agent:** {role} (talos)",
	"comments.templates_dir":        "templates/comments",
	"design.approval":               "none",
	"issues.assignee":               "self",
	"limits.max_conflict_rounds":    "3",
	"limits.max_fix_attempts":       "3",
	"limits.max_retries":            "5",
	"limits.max_total_dispatches":   "8",
	"markers.verify_authors":        "true",
	"merge.forbidden_files_replace": "false",
	"merge.method":                  "squash",
	"vcs.azure.work_item_type":      "Product Backlog Item",
	"verify.ci_requeue_stuck":       "true",
}

// configured returns a config key that the caller passed.
func (a *Adapter) configured(key string) (string, bool) {
	name := "TALOS_CFG_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
	value, ok := a.env[name]
	return value, ok
}

// cfg returns a config key, or its default.
func (a *Adapter) cfg(key string) string {
	if value, ok := a.configured(key); ok {
		return value
	}
	if key == "limits.max_fix_attempts" {
		if n, err := strconv.Atoi(a.env["MAX_FIX_ATTEMPTS"]); err == nil && n >= 1 && n <= 100 {
			return strconv.Itoa(n)
		}
	}
	return configDefaults[key]
}

// limit returns a numeric limit. A value that is no number is an error: a cap
// that cannot be read must not read as no cap.
func (c *call) limit(key string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(c.a.cfg(key)))
	if err != nil || n < 0 {
		c.say("pipeline-vcs: %s: %s must be a non-negative integer", c.verb, key)
		return 0, false
	}
	return n, true
}

// shared is what one Do keeps for all the verbs it runs.
type shared struct {
	repo         string
	repoResolved bool
	outcome      string
	login        string
	lastErr      *apiError
	ambiguous    bool
}

// call is one verb on its way: its arguments, its output and its messages.
type call struct {
	a      *Adapter
	ctx    context.Context
	verb   string
	args   []string
	stdin  []byte
	dry    bool
	out    bytes.Buffer
	notes  []string
	shared *shared

	draft      bool   // create-pr --draft
	sha        string // --sha
	guarded    bool   // merge-pr with a landing snapshot
	noComment  bool   // close-issue --no-comment
	onWorkItem bool   // mark-needs-owner --work-item
	body       string // the body file or staged text of the verb
	review     string // TALOS_DESIGN_REVIEW of a nested view-issue
	attach     attachment
	prune      pruning
}

// child prepares a verb that another verb runs.
func (c *call) child(verb string, args ...string) *call {
	return &call{a: c.a, ctx: c.ctx, verb: verb, args: args, dry: c.dry, shared: c.shared}
}

// say adds one message for standard error.
func (c *call) say(format string, args ...any) {
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}

// fail adds one message and returns the status to end with.
func (c *call) fail(code int, format string, args ...any) int {
	c.say(format, args...)
	return code
}

// println writes one line to standard output.
func (c *call) println(line string) {
	c.out.WriteString(line)
	c.out.WriteByte('\n')
}

// dryRun prints the preview line of a verb.
func (c *call) dryRun(words ...string) int {
	kept := []string{"[dry-run]"}
	for _, word := range words {
		if word != "" {
			kept = append(kept, word)
		}
	}
	c.println(strings.Join(kept, " "))
	return 0
}

// arg returns an argument, "" when it is not there.
func (c *call) arg(i int) string {
	if i < len(c.args) {
		return c.args[i]
	}
	return ""
}

// environ returns a variable the caller passed.
func (c *call) environ(name string) string { return c.a.env[name] }

// readVerbs change nothing. Only they run under TALOS_RESULT_READONLY=1.
var readVerbs = set("capabilities", "resolve-repo", "slug-for", "current-user", "user-id", "issue-assignees",
	"list-assignees", "list-sprint", "list-issues", "view-issue", "has-spec", "check-epic-acceptance",
	"read-comments", "previous-comment", "read-attempt", "check-attempt", "list-prs", "view-pr", "diff-pr",
	"pr-files", "pr-head", "pr-head-ref", "pr-merge-commit", "pr-state", "pr-behind", "pr-is-draft",
	"pr-mergeable", "pr-closes-issue", "check-approval-sha", "check-pr-body", "check-pr-files",
	"check-closing-keyword", "find-pr", "base-protection", "required-roles", "pr-ci-runs", "pr-checks",
	"pr-checks-required", "ref-checks-required", "ci-failure-excerpt", "rate-limit", "list-default-commits",
	"list-regresses", "list-merged-prs")

// commonVerbs are answered by the command line for every provider alike, or are
// the approval policy: they are refused here, never answered with nothing.
var commonVerbs = set("capabilities", "resolve-repo", "slug-for", "draft-append", "assert-sync",
	"forbidden-files-patterns", "forbidden-files-judge", "design-copy", "design-serve", "design-kit",
	"design-write", "check-approval-sha", "post-approval", "post-verdict", "required-roles")

func set(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}

// Do runs one provider verb and returns its standard output. The error of a
// non-zero status has ExitCode() int; its text is what the command line would
// have printed on standard error. Standard output can be set beside an error,
// as for pr-is-draft, whose status 1 comes with "ready".
func (a *Adapter) Do(ctx context.Context, verb string, args []string, stdin []byte) (stdout []byte, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c := &call{a: a, ctx: ctx, verb: verb, stdin: stdin, shared: &shared{}}
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			c.dry = true
		case "--allow-closed":
		default:
			c.args = append(c.args, arg)
		}
	}
	code := c.run()
	if code == 0 {
		if sink, ok := ctx.Value(notesKey{}).(func(line string)); ok && sink != nil {
			for _, line := range c.notes {
				sink(a.redact(line))
			}
		}
		return c.out.Bytes(), nil
	}
	text := strings.Join(c.notes, "\n")
	if last := c.shared.lastErr; last != nil && !strings.Contains(text, last.Error()) {
		text = strings.TrimSuffix("pipeline-vcs: "+verb+": "+last.Error()+"\n"+text, "\n")
	}
	if text == "" {
		text = fmt.Sprintf("pipeline-vcs: %s: exit status %d", verb, code)
	}
	return c.out.Bytes(), &failure{code: code, text: a.redact(text), ambiguous: c.shared.ambiguous, cause: ctx.Err()}
}

// run is the command line from its arguments to its exit status.
func (c *call) run() int {
	if c.verb == "" {
		return c.fail(1, "Usage: talos vcs [--dry-run] <verb> [args...]")
	}
	if c.environ("TALOS_RESULT_READONLY") == "1" && !readVerbs[c.verb] {
		return c.fail(2, "pipeline-vcs: reason=result-readonly")
	}
	if code, refused := c.refused(); refused {
		return code
	}
	for _, step := range []func() int{c.takeFlags, c.resolveRepo, c.takeBody, c.designGuard} {
		if code := step(); code != 0 {
			return code
		}
	}
	switch c.verb {
	case "pr-is-draft", "pr-closes-issue", "ready-pr", "draft-pr":
		return c.draftGate()
	case "create-pr":
		if c.draft {
			return c.draftGate()
		}
	}
	return c.dispatch()
}

// refused answers the verbs that Azure DevOps has no counterpart for, with the
// status each one had, and those that are not this adapter's.
func (c *call) refused() (int, bool) {
	switch {
	case commonVerbs[c.verb]:
		return c.fail(2, "pipeline-vcs: %s: answered by the common command line, not by the azure adapter", c.verb), true
	case c.verb == "update-branch":
		return c.fail(2, "pipeline-vcs: update-branch: not implemented for azure"), true
	case c.verb == "pr-ci-runs":
		return c.fail(2, "pipeline-vcs: pr-ci-runs: not supported for provider azure (exit 2, unverified)"), true
	case c.verb == "enqueue-pr" || c.verb == "rate-limit" || c.verb == "cancel-pr-runs" ||
		c.verb == "cancel-ref-runs" || c.verb == "list-sprint":
		return c.fail(2, "pipeline-vcs: %s: not implemented for provider 'azure'", c.verb), true
	case c.verb == "renders-mermaid":
		return 1, true
	case c.verb == "ci-failure-excerpt":
		if c.dry {
			return c.dryRun("ci-failure-excerpt: the azure provider has no CI log reader"), true
		}
		c.println("ci-failure-excerpt: unavailable (the azure provider has no CI log reader)")
		return 0, true
	case !c.known():
		return c.fail(1, "pipeline-vcs: unknown verb: %s", printable(c.verb)), true
	}
	return 0, false
}

// known reports whether dispatch has the verb.
func (c *call) known() bool {
	_, ok := verbs[c.verb]
	return ok
}

// verbs are the supported verbs, by name. It is filled in init because the
// verbs run one another.
var verbs map[string]func(*call) int

func init() {
	verbs = map[string]func(*call) int{
		"approve-pr":            (*call).approvePR,
		"assign-issue":          (*call).assignIssueVerb,
		"assign-pr":             (*call).assignPR,
		"attach-design":         (*call).attachDesign,
		"attach-files":          (*call).attachFiles,
		"batch-members":         (*call).batchMembers,
		"check-attempt":         (*call).checkAttempt,
		"check-closing-keyword": (*call).checkClosingKeyword,
		"check-epic-acceptance": (*call).checkEpicAcceptance,
		"check-pr-body":         (*call).checkPRBody,
		"check-pr-files":        (*call).checkPRFiles,
		"checkout-pr":           (*call).checkoutPR,
		"close-issue":           (*call).closeIssue,
		"comment-issue":         (*call).commentIssue,
		"comment-pr":            (*call).commentPR,
		"conflict-files":        (*call).conflictFiles,
		"create-issue":          (*call).createIssue,
		"create-pr":             (*call).createPR,
		"current-user":          (*call).currentUser,
		"diff-pr":               (*call).diffPR,
		"draft-pr":              (*call).setDraft,
		"edit-pr-body":          (*call).editPRBody,
		"evidence-prune":        (*call).evidencePrune,
		"find-pr":               (*call).findPR,
		"has-spec":              (*call).hasSpec,
		"issue-assignees":       (*call).issueAssignees,
		"label-issue":           (*call).labelIssue,
		"label-pr":              (*call).labelPR,
		"list-assignees":        (*call).listAssignees,
		"list-default-commits":  (*call).listDefaultCommits,
		"list-issues":           (*call).listIssues,
		"list-merged-prs":       (*call).listMergedPRs,
		"list-needs-owner":      (*call).listNeedsOwner,
		"list-prs":              (*call).listPRs,
		"list-regresses":        (*call).listRegresses,
		"mark-needs-owner":      (*call).markNeedsOwner,
		"merge-pr":              (*call).mergePR,
		"post-design":           (*call).postSection,
		"post-threat-model":     (*call).postSection,
		"pr-checks":             (*call).prChecks,
		"pr-checks-required":    (*call).prChecksRequired,
		"pr-closes-issue":       (*call).prClosesIssue,
		"pr-files":              (*call).prFilesVerb,
		"pr-head":               (*call).prHead,
		"pr-head-ref":           (*call).prHeadRef,
		"pr-is-draft":           (*call).prIsDraft,
		"pr-merge-commit":       (*call).prMergeCommit,
		"pr-mergeable":          (*call).prMergeable,
		"pr-state":              (*call).prState,
		"previous-comment":      (*call).previousComment,
		"read-attempt":          (*call).readAttemptVerb,
		"read-comments":         (*call).readComments,
		"ready-pr":              (*call).setDraft,
		"record-attempt":        (*call).recordAttempt,
		"ref-checks-required":   (*call).refChecksRequired,
		"rerun-ci":              (*call).rerunCI,
		"unassign-issue":        (*call).unassignIssue,
		"upsert-pr-comment":     (*call).upsertPRComment,
		"view-issue":            (*call).viewIssue,
		"view-pr":               (*call).viewPR,
	}
}

func (c *call) dispatch() int { return verbs[c.verb](c) }

// draftGate lets only a verdict through: any other end of these verbs is status
// 2 with nothing on standard output. A preview verifies nothing.
func (c *call) draftGate() int {
	code := c.dispatch()
	out := strings.TrimRight(c.out.String(), "\n")
	c.out.Reset()
	verdict := false
	switch c.verb {
	case "pr-is-draft":
		verdict = !c.dry && (code == 0 && out == "draft" || code == 1 && out == "ready")
	case "pr-closes-issue":
		verdict = !c.dry && code == 0 && (out == "closes" || out == "part-of")
	default:
		verdict = code == 0
	}
	if verdict {
		if out != "" {
			c.println(out)
		}
		return code
	}
	if c.dry && out != "" {
		c.say("%s", out)
	}
	return 2
}

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// takeFlags takes the flags that the command line keeps from the provider.
func (c *call) takeFlags() int {
	switch c.verb {
	case "create-pr":
		if len(c.args) > 3 {
			kept := append([]string{}, c.args[:3]...)
			for _, arg := range c.args[3:] {
				if arg == "--draft" {
					c.draft = true
				} else {
					kept = append(kept, arg)
				}
			}
			c.args = kept
		}
		if c.arg(1) == "-" {
			title := ""
			for _, line := range strings.Split(string(c.stdin), "\n") {
				if title = strings.TrimSpace(line); title != "" {
					break
				}
			}
			if title == "" {
				return c.fail(1, "pipeline-vcs: create-pr: no title on stdin")
			}
			c.args[1] = title
		}
	case "merge-pr", "rerun-ci":
		if code := c.takeSHA(); code != 0 {
			return code
		}
	case "ready-pr", "draft-pr":
		kept := []string{}
		for i := 0; i < len(c.args); i++ {
			if c.args[i] == "--issue" && i+1 < len(c.args) {
				i++
				continue
			}
			kept = append(kept, c.args[i])
		}
		c.args = kept
	case "list-issues":
		for _, arg := range c.args {
			if arg == "--issue" {
				return c.fail(2, "pipeline-vcs: list-issues: --issue is not implemented for provider azure")
			}
		}
	}
	if c.verb == "merge-pr" {
		return c.takeSnapshot()
	}
	return 0
}

// takeSHA takes --sha <sha>. A bad value ends the verb before any request.
func (c *call) takeSHA() int {
	kept := []string{}
	for i := 0; i < len(c.args); i++ {
		if c.args[i] != "--sha" {
			kept = append(kept, c.args[i])
			continue
		}
		i++
		c.sha = c.arg(i)
		if !shaPattern.MatchString(c.sha) {
			word := "re-run"
			if c.verb == "merge-pr" {
				word = "merged"
			}
			return c.fail(1, "pipeline-vcs: %s: --sha needs a 40-character lowercase hex commit sha (got '%s'); nothing %s",
				c.verb, printable(c.sha), word)
		}
	}
	c.args = kept
	return 0
}

var positivePattern = regexp.MustCompile(`^[1-9][0-9]*$`)

// takeSnapshot checks the landing snapshot of a guarded merge. A partial one
// must never select the unguarded merge.
func (c *call) takeSnapshot() int {
	present := false
	for _, name := range []string{"TALOS_MERGE_ISSUE", "TALOS_MERGE_PR_LABELS", "TALOS_MERGE_ISSUE_LABELS",
		"TALOS_MERGE_BASE_SHA", "TALOS_MERGE_TREE"} {
		if _, ok := c.a.env[name]; ok {
			present = true
		}
	}
	if !present {
		return 0
	}
	c.guarded = true
	_, prLabels := c.a.env["TALOS_MERGE_PR_LABELS"]
	_, issueLabels := c.a.env["TALOS_MERGE_ISSUE_LABELS"]
	base, tree := c.environ("TALOS_MERGE_BASE_SHA"), c.environ("TALOS_MERGE_TREE")
	valid := c.sha != "" && positivePattern.MatchString(c.arg(0)) &&
		positivePattern.MatchString(c.environ("TALOS_MERGE_ISSUE")) && prLabels && issueLabels
	if base+tree != "" && (!shaPattern.MatchString(base) || !shaPattern.MatchString(tree)) {
		valid = false
	}
	if !valid {
		return c.fail(5, "pipeline-vcs: merge-pr: invalid landing snapshot; nothing merged")
	}
	return 0
}

// resolveRepo sets the literal repository name. A configured name is taken as
// it is; the origin remote carries an encoded one, which is decoded once.
func (c *call) resolveRepo() int {
	if c.shared.repoResolved {
		return 0
	}
	c.shared.repoResolved = true
	invalid := 1
	if c.guarded {
		invalid = 5
	}
	name := c.a.opts.Repo
	if name == "" {
		name = c.environ("PIPELINE_REPO")
	}
	fromOrigin := name == ""
	if fromOrigin {
		remote, _, code := c.git("remote", "get-url", "origin")
		if code != 0 {
			return 0
		}
		name = strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(string(remote), "\n"), "/"), ".git")
	}
	name = name[strings.LastIndex(name, "/")+1:]
	ok := true
	if fromOrigin && strings.Contains(name, "%") {
		name, ok = unquote(name)
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\") || printable(name) != name {
		ok = false
	}
	if !ok {
		return c.fail(invalid, "pipeline-vcs: invalid Azure repository segment; set vcs.repo")
	}
	c.shared.repo = name
	return 0
}

// base returns base_branch, "" when it is not set.
func (c *call) base() string {
	if c.a.opts.Base != "" {
		return c.a.opts.Base
	}
	return c.environ("PIPELINE_BASE_BRANCH")
}

// baseOrDefault returns base_branch, else the branch origin/HEAD names, else main.
func (c *call) baseOrDefault() string {
	if base := c.base(); base != "" {
		return base
	}
	if out, _, code := c.git("symbolic-ref", "refs/remotes/origin/HEAD"); code == 0 {
		if base := strings.TrimPrefix(strings.TrimSpace(string(out)), "refs/remotes/origin/"); base != "" {
			return base
		}
	}
	return "main"
}

// git runs one git command in the checkout and returns its output, its messages
// and its exit status. No shell is involved.
func (c *call) git(args ...string) ([]byte, string, int) {
	return c.gitIn(c.a.opts.Dir, args...)
}

func (c *call) gitIn(dir string, args ...string) ([]byte, string, int) {
	cmd := exec.CommandContext(c.ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = c.a.opts.Env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), stderr.String(), 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return stdout.Bytes(), stderr.String(), exit.ExitCode()
	}
	return stdout.Bytes(), stderr.String(), 127
}

// stateDir returns <git common dir>/talos, made on demand, "" outside a
// repository.
func (c *call) stateDir() string {
	common := c.commonDir()
	if common == "" {
		return ""
	}
	state := filepath.Join(common, "talos")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return ""
	}
	return state
}

func (c *call) commonDir() string {
	out, _, code := c.git("rev-parse", "--git-common-dir")
	common := strings.TrimRight(string(out), "\n")
	if code != 0 || common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(c.a.opts.Dir, common)
	}
	if real, err := filepath.EvalSymlinks(common); err == nil {
		common = real
	}
	if info, err := os.Stat(common); err != nil || !info.IsDir() {
		return ""
	}
	return common
}

// path returns a caller's path, relative ones under the working directory.
func (c *call) path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(c.a.opts.Dir, name)
}

const (
	commentMax = 65536  // characters: the comment limit every provider is held to
	bodyBytes  = 120000 // bytes: the cap below Linux's single-argument limit
)

// readText reads a body file as $(cat file) does. big is set for a file that
// cannot fit the character cap; it is not read.
func (c *call) readText(name string) (text string, big, ok bool) {
	if name == "" {
		return "", false, false
	}
	full := c.path(name)
	if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() && info.Size() > 4*commentMax {
		return "", true, true
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", false, false
	}
	return shellText(data), false, true
}

// shellText is what a command substitution keeps of an output.
func shellText(data []byte) string {
	return strings.TrimRight(strings.ReplaceAll(string(data), "\x00", ""), "\n")
}

// stdinText reads a `--body-file -` body.
func (c *call) stdinText() (string, bool) {
	if c.stdin == nil {
		c.say("pipeline-vcs: %s --body-file -: stdin is closed or a terminal; pipe the text in (heredoc)", c.verb)
		return "", false
	}
	return shellText(c.stdin), true
}

// capped reports whether a body is within both size caps.
func (c *call) capped(body string) bool {
	if utf8.RuneCountInString(body) > commentMax {
		c.say("pipeline-vcs: %s: body is longer than %d characters (GitHub's limit); nothing posted.", c.verb, commentMax)
		return false
	}
	if len(body) > bodyBytes {
		c.say("pipeline-vcs: %s: body is longer than %d bytes (Linux caps one argument at 128 KiB); nothing posted.", c.verb, bodyBytes)
		return false
	}
	return true
}

// takeBody checks the arguments and turns every spelling of a body into the
// positional one, before any request.
func (c *call) takeBody() int {
	switch c.verb {
	case "edit-pr-body", "comment-issue", "comment-pr":
		return c.takeComment()
	case "approve-pr", "close-issue", "mark-needs-owner":
		return c.takeFreeText()
	case "create-issue", "create-pr":
		return c.takeBodyFile()
	case "check-pr-body":
		if !numeric(c.arg(0)) {
			return c.fail(2, "pipeline-vcs: check-pr-body: <pr> must be a number (got '%s')", printable(c.arg(0)))
		}
	case "list-needs-owner":
		return c.checkListNeedsOwner()
	case "upsert-pr-comment":
		return c.takeMarkerBody()
	case "attach-files", "attach-design":
		return c.takeAttachments()
	case "evidence-prune":
		return c.takePruneFlags()
	}
	return 0
}

const editUsage = "Usage: edit-pr-body <pr> --body-file <path|->"

func (c *call) takeComment() int {
	if c.verb == "edit-pr-body" {
		switch {
		case !numeric(c.arg(0)):
			return c.fail(2, "pipeline-vcs: edit-pr-body: <pr> must be a number (got '%s'); %s", printable(c.arg(0)), editUsage)
		case len(c.args) == 2 && c.args[1] == "--body-file":
			return c.fail(2, "pipeline-vcs: edit-pr-body: --body-file needs a value; %s", editUsage)
		case len(c.args) != 3 || c.args[1] != "--body-file":
			return c.fail(2, "pipeline-vcs: edit-pr-body: the body comes only from --body-file <path|->; %s", editUsage)
		}
	}
	if len(c.args) < 2 {
		return c.fail(1, "pipeline-vcs: %s: Usage: %s <number> <body> | <number> --body-file <path|->", c.verb, c.verb)
	}
	if c.args[1] == "-" || c.args[1] == "--body" && c.arg(2) == "-" {
		return c.fail(1, "pipeline-vcs: %s: a body of exactly '-' is not stdin; use: %s <number> --body-file - (text on stdin). Nothing posted.",
			c.verb, c.verb)
	}
	fromFile := false
	if len(c.args) >= 3 {
		switch c.args[1] {
		case "--body-file":
			fromFile = true
			body, ok := "", false
			if c.args[2] == "-" {
				if body, ok = c.stdinText(); !ok {
					return 1
				}
			} else {
				big := false
				body, big, ok = c.readText(c.args[2])
				if !ok {
					return c.fail(1, "pipeline-vcs: %s --body-file: cannot read '%s'", c.verb, printable(c.args[2]))
				}
				if big {
					return c.fail(1, "pipeline-vcs: %s: body is longer than %d characters (GitHub's comment limit); nothing posted.", c.verb, commentMax)
				}
			}
			c.args = []string{c.args[0], body}
		case "--body":
			c.args = []string{c.args[0], c.args[2]}
		}
	}
	body := c.args[1]
	if strings.HasPrefix(body, "--") {
		c.say("pipeline-vcs: %s: body looks like a flag ('%s'), not comment text.", c.verb, printable(body))
		c.say("              Usage: %s <number> <body>            # body is POSITIONAL", c.verb)
		return c.fail(1, "              or:    %s <number> --body-file <path>", c.verb)
	}
	if !fromFile && body != "" && !strings.ContainsAny(body, " \t\r\n\v\f") {
		if info, err := os.Stat(c.path(body)); err == nil && info.Mode().IsRegular() {
			c.say("pipeline-vcs: %s: body looks like a file path ('%s'), not comment text.", c.verb, printable(body))
			c.say("pipeline-vcs:   Use --body-file to post a file:")
			return c.fail(1, "pipeline-vcs:     talos vcs %s %s --body-file %s", c.verb, printable(c.args[0]), printable(body))
		}
	}
	if utf8.RuneCountInString(body) > commentMax {
		return c.fail(1, "pipeline-vcs: %s: body is longer than %d characters (GitHub's comment limit); nothing posted.", c.verb, commentMax)
	}
	if len(body) > bodyBytes {
		return c.fail(1, "pipeline-vcs: %s: body is longer than %d bytes (Linux caps one argument at 128 KiB); nothing posted.", c.verb, bodyBytes)
	}
	if left := c.placeholders(body); left != "" {
		c.say("pipeline-vcs: %s: body still contains unsubstituted template placeholder(s): %s -- nothing posted.", c.verb, left)
		return c.fail(1, "              Export each variable before rendering the template (see SKILL.md \"Stage comment convention\").")
	}
	if c.verb == "edit-pr-body" && strings.TrimSpace(body) == "" {
		return c.fail(1, "pipeline-vcs: edit-pr-body: the body is empty; nothing changed")
	}
	return 0
}

func (c *call) takeFreeText() int {
	if c.verb == "close-issue" && len(c.args) == 2 && c.args[1] == "--no-comment" {
		c.args = c.args[:1]
		c.noComment = true
	}
	if c.verb == "mark-needs-owner" && len(c.args) >= 3 && c.args[len(c.args)-1] == "--work-item" {
		c.args = c.args[:len(c.args)-1]
		c.onWorkItem = true
	}
	if len(c.args) >= 3 && c.args[1] == "--body-file" {
		body, ok := "", false
		if c.args[2] == "-" {
			if body, ok = c.stdinText(); !ok {
				return 1
			}
		} else {
			big := false
			body, big, ok = c.readText(c.args[2])
			if !ok {
				return c.fail(1, "pipeline-vcs: %s --body-file: cannot read '%s'", c.verb, printable(c.args[2]))
			}
			if big {
				return c.fail(1, "pipeline-vcs: %s: body is longer than %d characters (GitHub's limit); nothing posted.", c.verb, commentMax)
			}
		}
		c.args = []string{c.args[0], body}
		if !c.capped(body) {
			return 1
		}
	}
	if c.verb != "mark-needs-owner" {
		return 0
	}
	const usage = "Usage: mark-needs-owner <n> <text> | <n> --body-file <path|-> [--work-item]"
	switch {
	case !numeric(c.arg(0)):
		return c.fail(1, "pipeline-vcs: mark-needs-owner: <n> must be a number (got '%s')", printable(c.arg(0)))
	case len(c.args) != 2:
		return c.fail(1, "pipeline-vcs: mark-needs-owner: %s", usage)
	case strings.HasPrefix(c.args[1], "--"):
		return c.fail(1, "pipeline-vcs: mark-needs-owner: text looks like a flag ('%s'); %s", printable(c.args[1]), usage)
	case strings.TrimSpace(c.args[1]) == "":
		return c.fail(1, "pipeline-vcs: mark-needs-owner: the text is empty; nothing posted")
	case !c.capped(c.args[1]):
		return 1
	}
	return 0
}

// takeBodyFile reads the body file of create-issue and create-pr, and keeps the
// refusals of values that az would have read a local file for: callers rely on
// them, so they stay although nothing here reads a file for an "@".
func (c *call) takeBodyFile() int {
	title, file := c.arg(0), c.arg(1)
	if c.verb == "create-pr" {
		title, file = c.arg(1), c.arg(2)
	}
	if code := c.refuseAtFile("title '"+printable(title)+"'", true, title); code != 0 {
		return code
	}
	if c.verb == "create-issue" {
		for i := 2; i < len(c.args); i++ {
			if c.args[i] != "--label" {
				continue
			}
			if i+1 >= len(c.args) {
				break
			}
			i++
			if code := c.refuseAtFile("label '"+printable(c.args[i])+"'", true, c.args[i]); code != 0 {
				return code
			}
		}
	}
	data, err := []byte(nil), errors.New("no file")
	if file != "" {
		data, err = os.ReadFile(c.path(file))
	}
	if err != nil {
		return c.fail(1, "pipeline-vcs: %s: cannot read '%s'", c.verb, printable(file))
	}
	c.body = shellText(data)
	if c.verb == "create-pr" {
		return c.refuseAtFile("body file '"+printable(file)+"'", false, c.body)
	}
	return 0
}

func (c *call) refuseAtFile(what string, keyed bool, value string) int {
	form := "@<file>"
	if keyed {
		form = "@<file> or <key>=@<file>"
	}
	if strings.HasPrefix(value, "@") || keyed && strings.Contains(value, "=@") {
		return c.fail(2, "pipeline-vcs: %s: refusing %s: az would read a local file for the %s form", c.verb, what, form)
	}
	return 0
}

var (
	placeholderToken = regexp.MustCompile(`\$(?:(\$)|\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))`)
	placeholderFence = regexp.MustCompile("^\\s{0,3}(`{3,}|~{3,})")
	backtickRun      = regexp.MustCompile("`+")
)

func placeholderNames(text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range placeholderToken.FindAllStringSubmatch(text, -1) {
		if m[1] == "" {
			out[m[2]+m[3]] = true
		}
	}
	return out
}

// placeholders returns the comment-template variables a body still holds
// outside code, sorted and joined with spaces.
func (c *call) placeholders(body string) string {
	known := set("ATTENTION_REPORT", "BLOCKED_BY", "DETAILS", "HEADER", "PR", "SUMMARY", "VERDICT")
	if dir := c.a.cfg("comments.templates_dir"); dir != "" {
		files, _ := filepath.Glob(filepath.Join(c.path(dir), "*.md"))
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil || !utf8.Valid(data) {
				c.say("pipeline-vcs: placeholder guard: skipping unreadable template %s", printable(file))
				continue
			}
			for name := range placeholderNames(string(data)) {
				known[name] = true
			}
		}
	}
	var prose, held []string
	fence := ""
	for _, line := range splitLines(body) {
		m := placeholderFence.FindStringSubmatch(line)
		switch {
		case fence == "" && m != nil:
			fence, held = m[1], []string{line}
		case fence == "":
			prose = append(prose, line)
		default:
			held = append(held, line)
			if m != nil && strings.HasPrefix(m[1], fence) {
				fence, held = "", nil
			}
		}
	}
	prose = append(prose, held...)
	for i, line := range prose {
		prose[i] = stripCode(line)
	}
	var left []string
	for name := range placeholderNames(strings.Join(prose, "\n")) {
		if known[name] {
			left = append(left, name)
		}
	}
	return strings.Join(sorted(left), " ")
}

// stripCode removes inline code: a run of k backticks opens a span that the next
// run of exactly k closes, and an unmatched run is text.
func stripCode(line string) string {
	runs := backtickRun.FindAllStringIndex(line, -1)
	next := make([]int, len(runs))
	last := map[int]int{}
	for i := len(runs) - 1; i >= 0; i-- {
		size := runs[i][1] - runs[i][0]
		next[i] = -1
		if j, ok := last[size]; ok {
			next[i] = j
		}
		last[size] = i
	}
	var out strings.Builder
	pos := 0
	for i := 0; i < len(runs); {
		if next[i] < 0 {
			i++
			continue
		}
		out.WriteString(line[pos:runs[i][0]])
		pos = runs[next[i]][1]
		i = next[i] + 1
	}
	out.WriteString(line[pos:])
	return out.String()
}
