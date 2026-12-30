// Package provider routes Talos verbs using one resolved configuration.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/azvcs"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/filevcs"
	"github.com/benmarte/talos/internal/ghvcs"
	"github.com/benmarte/talos/internal/glvcs"
	"github.com/benmarte/talos/internal/hostauth"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
)

type failure struct {
	code int
	text string
}

func (e failure) Error() string { return "provider: " + e.text }
func (e failure) ExitCode() int { return e.code }

// ExitCode preserves provider verdicts, even when a caller wraps an error.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var status interface{ ExitCode() int }
	if errors.As(err, &status) {
		if n := status.ExitCode(); n > 0 {
			return n
		}
	}
	var cfg *config.Error
	if errors.As(err, &cfg) {
		return cfg.ExitCode
	}
	return 1
}

type adapter interface {
	Do(context.Context, string, []string, []byte) ([]byte, error)
}

type options ghvcs.Options

func connect(name string, o options) (adapter, error) {
	switch name {
	case "github", "github-api":
		return ghvcs.New(ghvcs.Options(o))
	case "gitlab":
		return glvcs.New(glvcs.Options{Dir: o.Dir, Repo: o.Repo, Base: o.Base, Env: o.Env, Endpoint: o.Endpoint, Token: o.Token, Client: o.Client})
	case "azure":
		return azvcs.New(azvcs.Options{Dir: o.Dir, Repo: o.Repo, Base: o.Base, Env: o.Env, Token: o.Token, Client: o.Client, Org: o.Org, Project: o.Project})
	case "file":
		return filevcs.New(filevcs.Options{Dir: o.Dir, Repo: o.Repo, Base: o.Base, Env: o.Env, Endpoint: o.Endpoint})
	}
	return nil, failure{2, "reason=unsupported-host"}
}

type plan struct {
	Compatible       bool   `json:"compatible"`
	Reason           string `json:"reason"`
	Source           string `json:"source"`
	Host             string `json:"host"`
	Tracker          string `json:"tracker"`
	Review           string `json:"review"`
	CI               string `json:"ci"`
	Runner           string `json:"runner"`
	Model            string `json:"model"`
	HostedReview     bool   `json:"hosted_review"`
	ConditionalMerge bool   `json:"conditional_merge"`
	CancelRuns       bool   `json:"cancel_runs"`
}

func github(name string) bool { return name == "github" || name == "github-api" }

func selection(c *config.Config) plan {
	// RunnerPolicy supplies only typed, allowlisted names, never commands,
	// credentials or a model name. Don't flatten arbitrary JSON into a verb.
	p := plan{Reason: "config-unreadable"}
	fields := strings.Fields(c.RunnerPolicy())
	if len(fields) != 8 || len(c.LoadErrors()) != 0 {
		return p
	}
	p.Host, p.Source, p.Tracker, p.Review, p.CI = fields[0], fields[1], fields[2], fields[3], fields[4]
	p.Runner, p.Model = fields[6], fields[7]
	p.HostedReview = github(p.Review) || p.Review == "gitlab" || p.Review == "azure"
	p.ConditionalMerge, p.CancelRuns = p.HostedReview, github(p.CI)
	same := func(name string) bool { return name == p.Host || github(name) && github(p.Host) }
	switch {
	case p.Source != "git":
		p.Reason = "unsupported-source"
	case p.Host == "invalid":
		p.Reason = "unsupported-host"
	case !same(p.Tracker):
		p.Reason = "incompatible-tracker"
	case !same(p.Review):
		p.Reason = "incompatible-review"
	case p.CI == "file" && p.Host != "file" && fields[5] != "checks":
		p.Reason = "file-ci-requires-checks"
	case p.CI != "file" && !same(p.CI):
		p.Reason = "incompatible-ci"
	default:
		p.Reason, p.Compatible = "", true
	}
	return p
}

// Client holds a checkout and its configuration, not a logged-in session.
// Credentials are resolved only for the adapter that will handle a call.
type Client struct {
	cfg                                  *config.Config
	plan                                 plan
	opts                                 options
	env                                  []string
	tokenEnv, tokenCommand, boardCommand string
	writeLog                             string
	checks                               []string
	connect                              func(string, options) (adapter, error)
}

var _ lanes.Provider = (*Client)(nil)

// MirrorIssues hands the board's add to GitHub's create-issue, which calls it
// for a new pipeline issue when board.enabled and board.project_number are
// set (#1770). Call it once, before the client is shared; nil unwires it.
func (c *Client) MirrorIssues(add func(ctx context.Context, issue int, labels []string) error) {
	c.opts.BoardAdd = add
}

func (c *Client) String() string   { return "provider.Client{...}" }
func (c *Client) GoString() string { return c.String() }

// Open is offline: even a capabilities query must not run a credential
// command, invoke a CLI or touch the worktree. nil env means os.Environ.
func Open(ctx context.Context, dir string, env []string, cfg *config.Config) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unreadable := failure{2, "reason=config-unreadable"}
	if cfg == nil {
		return nil, unreadable
	}
	c := &Client{plan: selection(cfg), connect: connect, cfg: cfg}
	if c.plan.Reason == "config-unreadable" {
		return nil, unreadable
	}
	// LoadErrors covers parse failures, but Load can also discard an
	// untrusted global layer or a secret-shaped credential setting. Never
	// authenticate as the operator in place of such a discarded setting.
	for _, warning := range cfg.Warnings() {
		if strings.Contains(warning, "refusing global config ") ||
			strings.Contains(warning, "user-level config ") && strings.HasSuffix(warning, "-- ignoring it") ||
			strings.Contains(warning, "key 'vcs.") && strings.HasSuffix(warning, "-- ignoring it") ||
			strings.Contains(warning, "key 'board.token_command'") && strings.HasSuffix(warning, "-- ignoring it") {
			return nil, unreadable
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	c.env = slices.DeleteFunc(lanes.GitEnv(env), reserved)
	c.opts.Dir = abs
	if c.getenv("PIPELINE_CONFIG") != "" && cfg.Sources().Project == "" {
		return nil, unreadable
	}
	for key, dst := range map[string]*string{
		"base_branch": &c.opts.Base, "vcs.repo": &c.opts.Repo,
		"vcs.azure.org_url": &c.opts.Org, "vcs.azure.project": &c.opts.Project,
		"vcs.token_env":     &c.tokenEnv,
		"vcs.token_command": &c.tokenCommand, "board.token_command": &c.boardCommand,
	} {
		if value, set := cfg.Get(key); set {
			s, ok := value.(string)
			if !ok || strings.IndexByte(s, 0) >= 0 {
				return nil, unreadable
			}
			*dst = s
		}
	}
	if c.plan.Host == "file" {
		path, _ := cfg.Get("vcs.file.source.path")
		var ok bool
		if c.opts.Endpoint, ok = path.(string); !ok || hasControl(c.opts.Endpoint) {
			return nil, unreadable
		}
	}
	if !c.settings(cfg) {
		return nil, unreadable
	}
	// The client owns the journal. In particular, don't also let GitLab's
	// standalone adapter append to it (or open it through a symlink).
	c.opts.Env = slices.DeleteFunc(c.opts.Env, func(entry string) bool {
		path, ok := strings.CutPrefix(entry, "TALOS_WRITE_LOG=")
		if ok {
			c.writeLog = path
		}
		return ok
	})
	return c, nil
}

func (c *Client) lookup(name string) (string, bool) {
	for i := len(c.env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(c.env[i], "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

func (c *Client) getenv(names ...string) string {
	for _, name := range names {
		if v, ok := c.lookup(name); ok && v != "" {
			return v
		}
	}
	return ""
}

func readOnly(verb string) bool {
	switch verb {
	case "capabilities", "resolve-repo", "slug-for", "current-user", "user-id", "issue-assignees", "list-assignees", "list-sprint",
		"list-issues", "view-issue", "has-spec", "check-epic-acceptance", "read-comments", "previous-comment", "read-attempt", "check-attempt",
		"list-prs", "view-pr", "diff-pr", "pr-files", "pr-head", "pr-head-ref", "pr-merge-commit", "pr-state", "pr-behind",
		"pr-auto-merge", "pr-is-draft", "pr-mergeable", "pr-closes-issue", "check-approval-sha", "check-pr-body", "check-pr-files",
		"check-closing-keyword", "find-pr", "base-protection", "required-roles", "pr-ci-runs", "pr-checks",
		"pr-checks-required", "ref-checks-required", "ci-failure-excerpt", "rate-limit", "list-default-commits", "list-regresses", "list-merged-prs":
		return true
	}
	return false
}

func (p plan) route(verb string, args []string) (string, error) {
	switch verb {
	case "list-issues", "view-issue", "comment-issue", "label-issue", "close-issue", "create-issue", "assign-issue",
		"issue-assignees", "unassign-issue", "list-assignees", "list-sprint", "has-spec", "check-epic-acceptance",
		"read-attempt", "check-attempt", "record-attempt", "post-threat-model", "post-design", "attach-design", "batch-members":
		return p.Tracker, nil
	case "read-comments", "mark-needs-owner":
		if len(args) > 1 && args[len(args)-1] == "--work-item" {
			return p.Tracker, nil
		}
	case "pr-checks", "pr-checks-required", "ref-checks-required", "ci-failure-excerpt", "pr-ci-runs", "rerun-ci", "cancel-pr-runs", "cancel-ref-runs":
		if p.CI == "file" && p.Host != "file" {
			switch verb {
			case "pr-checks", "pr-checks-required", "ref-checks-required":
			case "rerun-ci":
				return "", failure{1, "rerun-ci: not supported by file CI"} // 2 would mean running
			default:
				return "", failure{2, verb + ": not supported by file CI"}
			}
		}
		return p.CI, nil
	}
	return p.Review, nil
}

// Do dispatches one verb. Never retry on another transport: even a failed
// call may have published a change. Some nonzero verdicts carry stdout.
func (c *Client) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := c.plan
	if verb == "capabilities" {
		if p.Host == "file" {
			p.Host, p.Review = "none", "none"
		}
		out, err := json.Marshal(p)
		if !p.Compatible {
			err = failure{2, "reason=" + p.Reason}
		}
		return append(out, '\n'), err
	}
	if c.getenv("TALOS_RESULT_READONLY") == "1" && (!readOnly(verb) || p.Tracker == "file" && (verb == "list-issues" || verb == "view-issue")) {
		return nil, failure{2, "reason=result-readonly"}
	}
	if !p.Compatible {
		code := 2
		if verb == "ref-checks-required" {
			code = 3
		} else if p.Reason == "unsupported-host" {
			switch verb {
			case "pr-is-draft", "pr-ci-runs", "ready-pr", "draft-pr", "pr-closes-issue", "create-pr":
			default:
				code = 1
			}
		}
		return nil, failure{code, "reason=" + p.Reason}
	}
	if out, err, handled := c.localDesign(ctx, verb, args, stdin); handled {
		return out, err
	}
	dry := slices.Contains(args, "--dry-run")
	pos := args
	if dry || slices.Contains(args, "--allow-closed") {
		pos = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == "--dry-run" || s == "--allow-closed" })
	}
	switch verb {
	case "slug-for", "forbidden-files-patterns", "forbidden-files-judge", "assert-sync", "renders-mermaid":
		return c.local(ctx, verb, pos, stdin, dry)
	}
	name, err := p.route(verb, pos)
	if err != nil {
		return nil, err
	}
	if verb == "resolve-repo" && name != "file" {
		o := c.opts
		// Auto-detected Azure remotes are not reusable repo settings.
		// Only reduce project/name to name when forming an API request.
		if name == "azure" {
			if o.Repo == "" || hasControl(o.Repo) {
				return nil, failure{1, "cannot resolve repository; set vcs.repo"}
			}
			return []byte(o.Repo + "\n"), nil
		}
		if err := c.repository(ctx, name, &o); err != nil {
			return nil, err
		}
		return []byte(o.Repo + "\n"), nil
	}
	if verb == "ref-checks-required" && (len(pos) != 1 || !validRef.MatchString(pos[0]) || strings.Contains(pos[0], "..") || len(c.checks) == 0) {
		return nil, failure{3, "ref-checks-required: need a valid ref and merge.required_checks"}
	}
	switch verb {
	case "pr-auto-merge", "disarm-pr":
		// Only on GitHub does a landing arm a pull request.
		if !github(name) {
			return map[string][]byte{"pr-auto-merge": []byte("off\n"), "disarm-pr": nil}[verb], nil
		}
	case "list-sprint", "rate-limit", "cancel-pr-runs", "cancel-ref-runs":
		if !github(name) {
			return nil, failure{2, verb + ": not implemented for provider '" + name + "'"}
		}
	case "batch-members":
		if len(pos) == 0 || !digits.MatchString(pos[0]) {
			return nil, failure{2, "batch-members: usage: batch-members <lead>"}
		}
	case "list-issues", "list-needs-owner":
		if !github(name) && slices.Contains(pos, "--issue") {
			return nil, failure{2, verb + ": --issue is not implemented for provider " + name}
		}
	case "pr-ci-runs":
		if !github(name) {
			return nil, failure{2, verb + ": not supported for provider " + name + " (exit 2, unverified)"}
		}
	case "update-branch":
		if name == "azure" {
			return nil, failure{2, verb + ": not implemented for azure"}
		}
	case "enqueue-pr", "merge-pr", "rerun-ci":
		// Validate the pin before credential discovery, including on providers
		// without a merge queue. A malformed pin is always usage error 1.
		for i, arg := range pos {
			if arg != "--sha" {
				continue
			}
			pin := ""
			if i+1 < len(pos) {
				pin = pos[i+1]
			}
			if !sha.MatchString(pin) {
				word := "re-run"
				if verb == "merge-pr" {
					word = "merged"
				} else if verb == "enqueue-pr" {
					word = "queued"
				}
				return nil, failure{1, verb + ": --sha needs a 40-character lowercase hex commit sha (got '" + pin + "'); nothing " + word}
			}
		}
		if verb == "enqueue-pr" && !github(name) && name != "gitlab" {
			return nil, failure{2, verb + ": not implemented for provider '" + name + "'"}
		}
	case "ci-failure-excerpt":
		if dry {
			return []byte(ghvcs.ExcerptPreview("")), nil
		}
		if !github(name) {
			return []byte("ci-failure-excerpt: unavailable (the " + name + " provider has no CI log reader)\n"), nil
		}
		if len(args) > 0 && args[0] == "--run" {
			// A linked run of this repository (#1754): any failed job, no
			// required-check list needed. The adapter checks the identity.
			if len(args) != 2 && (len(args) != 4 || args[2] != "--job") || !digits.MatchString(args[1]) || len(args) == 4 && !digits.MatchString(args[3]) {
				return []byte("ci-failure-excerpt: unavailable (usage: ci-failure-excerpt --run <run> [--job <job>])\n"), nil
			}
		} else if len(pos) != 1 || !digits.MatchString(pos[0]) && !sha.MatchString(pos[0]) {
			return []byte("ci-failure-excerpt: unavailable (usage: ci-failure-excerpt <pr|sha>)\n"), nil
		} else if len(c.checks) == 0 {
			return []byte("ci-failure-excerpt: unavailable (merge.required_checks is empty)\n"), nil
		}
	}
	if name == "file" && (verb == "ref-checks-required" || p.Host != "file") {
		return c.fileChecks(ctx, verb, args)
	}
	if name == "azure" && verb == "pr-checks-required" && c.getenv("TALOS_RESULT_READONLY") == "1" && !slices.Contains(args, "--no-requeue") {
		args = append(slices.Clip(args), "--no-requeue")
	}
	a, err := c.adapter(ctx, name, verb, args...)
	if err != nil {
		if verb == "ci-failure-excerpt" && ctx.Err() == nil {
			return []byte("ci-failure-excerpt: unavailable (the excerpt could not be read)\n"), nil
		}
		return nil, c.setupError(ctx, verb, args, err)
	}
	if name == "azure" && verb == "post-design" && !dry && c.writeLog != "" {
		// Journal the first accepted write, not the later promotion. Even
		// a failed verification can leave a comment behind.
		ctx = azvcs.WithDesignDraftPosted(ctx, func() { c.journal("comment-issue", nil, nil) })
		return dispatch(ctx, a, verb, args, stdin)
	}
	out, err := dispatch(ctx, a, verb, args, stdin)
	if dry {
		return out, err
	}
	if c.writeLog != "" {
		c.journal(verb, out, err)
	}
	if ExitCode(err) == 7 {
		return out, err
	}
	if c.plan.Host == "file" && ExitCode(err) == 2 && (verb == "pr-is-draft" || verb == "pr-ci-runs" || verb == "pr-closes-issue") {
		return nil, err // no pull request in a plan: the adapter says so itself
	}
	switch verb {
	case "pr-is-draft":
		s := string(bytes.TrimRight(out, "\n"))
		if !(err == nil && s == "draft" || ExitCode(err) == 1 && s == "ready") {
			return nil, failure{2, "unverified draft status"}
		}
	case "pr-ci-runs":
		if err != nil || !digits.Match(bytes.TrimRight(out, "\n")) {
			return nil, failure{2, "unverified CI run count"}
		}
	case "pr-closes-issue":
		s := string(bytes.TrimRight(out, "\n"))
		if err != nil || s != "closes" && s != "part-of" {
			return nil, failure{2, "unverified closing keyword"}
		}
	}
	return out, err
}

func (c *Client) setupError(ctx context.Context, verb string, args []string, err error) error {
	// Only pre-dispatch failures can prove that no guarded merge was sent.
	switch verb {
	case "batch-members":
		return failure{3, "batch-members: could not read the issue list: " + err.Error()}
	case "merge-pr":
		if c.guardedMerge(ctx) {
			return failure{5, "guarded merge not sent: " + err.Error()}
		}
	case "ref-checks-required":
		return failure{3, "nothing judged: " + err.Error()}
	case "pr-is-draft", "pr-ci-runs", "pr-closes-issue", "ready-pr", "draft-pr":
		return failure{2, "unverified: " + err.Error()}
	case "create-pr":
		if slices.Contains(args, "--draft") {
			return failure{2, "draft not created: " + err.Error()}
		}
	}
	return err
}

var (
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	digits   = regexp.MustCompile(`^[0-9]+$`)
	validRef = regexp.MustCompile(`^[a-zA-Z0-9._/][a-zA-Z0-9._/-]*$`)
	sha      = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) >= 0
}

func (c *Client) commandToken(ctx context.Context, command, reason string) (string, error) {
	token, err := hostauth.CommandToken(ctx, c.opts.Dir, c.env, c.cfg, command)
	if err != nil || token == "" || hasControl(token) {
		return "", failure{1, "reason=" + reason}
	}
	return token, nil
}

func (c *Client) credential(ctx context.Context, name, endpoint string) (string, error) {
	if c.tokenEnv != "" && !envName.MatchString(c.tokenEnv) {
		return "", failure{1, "invalid vcs.token_env name"}
	}
	if c.tokenCommand != "" {
		return c.commandToken(ctx, c.tokenCommand, "token-command-failed")
	}
	var token string
	switch name {
	case "github", "github-api":
		token = c.getenv(c.tokenEnv, "GITHUB_TOKEN", "GH_TOKEN")
	case "gitlab":
		token = c.getenv(c.tokenEnv, "GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN")
	case "azure":
		token = c.getenv(c.tokenEnv, "AZURE_DEVOPS_EXT_PAT")
	}
	if name == "github-api" && token == "" {
		return "", failure{1, "github-api requires GITHUB_TOKEN or GH_TOKEN"}
	}
	// Only consult a stored login when no other identity was requested.
	// Bind the lookup to the API host, never a CLI's current account host.
	if token == "" && c.tokenEnv == "" {
		switch name {
		case "github":
			if host := c.getenv("GH_HOST"); host == "" || strings.EqualFold(host, "github.com") {
				token = c.output(ctx, "gh", "auth", "token", "--hostname", "github.com")
			}
		case "gitlab":
			token = c.gitlabLogin(ctx, endpoint)
		case "azure":
			// Entra's DevOps resource token is not scoped to an arbitrary
			// organization URL supplied by a checkout.
			if hostedAzure(c.opts.Org) {
				token = c.output(ctx, "az", "account", "get-access-token", "--resource", "499b84ac-1321-427f-aa17-267ca6975798", "--query", "accessToken", "--output", "tsv")
			}
		}
	}
	if hasControl(token) || token != "" && strings.TrimSpace(token) == "" {
		return "", failure{1, "invalid provider credential"}
	}
	return token, nil
}

// BoardToken resolves a credential for the configured board's HTTP requests.
// A configured GitHub board identity is independent of the repository login.
func (c *Client) BoardToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.getenv("TALOS_RESULT_READONLY") == "1" {
		return "", failure{2, "reason=result-readonly"}
	}
	if !c.plan.Compatible {
		return "", failure{2, "reason=" + c.plan.Reason}
	}
	host := c.plan.Host
	if github(host) {
		if c.boardCommand != "" {
			return c.commandToken(ctx, c.boardCommand, "board-token-command-failed")
		}
	} else if host != "azure" {
		return "", failure{2, "reason=unsupported-board"}
	}
	token, err := c.credential(ctx, host, c.opts.Endpoint)
	if err == nil && token == "" {
		return "", failure{1, "reason=missing-board-credential"}
	}
	return token, err
}

func hostedAzure(org string) bool {
	if !strings.Contains(org, "://") {
		return org != "" && !strings.ContainsAny(org, "/\\")
	}
	u, err := url.Parse(org)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "dev.azure.com" || strings.HasSuffix(host, ".visualstudio.com")
}

func (c *Client) adapter(ctx context.Context, name, verb string, args ...string) (adapter, error) {
	o := c.opts
	if verb == "merge-pr" {
		if snapshot, ok := landing.SnapshotFrom(ctx); ok {
			o.Env = scopedEnv(o.Env, "TALOS_MERGE_", snapshot.Environ()...)
		}
	}
	if verb == "attach-files" {
		if head, ok := ctx.Value(evidenceHeadKey{}).(string); ok {
			if !sha.MatchString(head) {
				return nil, failure{2, "attach-files: invalid tested revision"}
			}
			o.Env = scopedEnv(o.Env, "TALOS_EVIDENCE_HEAD=", "TALOS_EVIDENCE_HEAD="+head)
		}
	}
	if (verb == "comment-issue" || verb == "label-issue") && ctx.Value(designSyncKey{}) == true {
		o.Env = append(slices.Clip(o.Env), "TALOS_DESIGN_SYNC=1")
	}
	if verb == "view-issue" && slices.Contains(args, "--spec") {
		if mode, ok := ctx.Value(designReviewKey{}).(string); ok {
			switch mode {
			case "1", "owner", "0":
				o.Env = scopedEnv(o.Env, "TALOS_DESIGN_REVIEW=", "TALOS_DESIGN_REVIEW="+mode)
			default:
				return nil, failure{2, "view-issue: invalid design review mode"}
			}
		}
	}
	if name == "file" {
		return c.connect(name, o)
	}
	// Azure replaces the whole tag set, even for removals. Its preview
	// needs the current tags; conflict-files likewise reads the source ref.
	// All other previews can be produced without credentials or requests.
	preview := slices.Contains(args, "--dry-run")
	if preview && !(name == "azure" && (verb == "label-issue" || verb == "close-issue" || verb == "conflict-files")) {
		if o.Repo != "" {
			if err := c.repository(ctx, name, &o); err != nil {
				return nil, err
			}
		} else if name == "github-api" {
			o.Endpoint = "https://api.github.com"
		}
		o.Client = &http.Client{Transport: previewTransport{}}
		return c.connect(name, o)
	}
	// Azure Boards scopes work items by organization or project. Do not
	// require a Git remote for a board-only checkout.
	if name != "azure" || o.Repo != "" || !azureBoardsVerb(verb, args) {
		if err := c.repository(ctx, name, &o); err != nil {
			return nil, err
		}
	}
	o.Base = c.baseBranch(ctx)
	var err error
	o.Token, err = c.credential(ctx, name, o.Endpoint)
	if err != nil {
		return nil, err
	}
	if verb == "list-sprint" && github(name) && c.boardCommand != "" {
		board, err := c.commandToken(ctx, c.boardCommand, "board-token-command-failed")
		if err != nil {
			return nil, err
		}
		// Only this GraphQL call gets a board token. Its repo is resolved
		// already, so the adapter needs no child process. The command itself
		// never enters Env; ghvcs checks only whether it is configured.
		o.Env = append(slices.Clip(o.Env), "TALOS_CFG_BOARD_TOKEN_COMMAND=1", "TALOS_BOARD_TOKEN="+board)
	}
	o.Client = &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	if preview {
		o.Client.Transport = previewTransport{read: http.DefaultTransport}
	}
	return c.connect(name, o)
}

func azureBoardsVerb(verb string, args []string) bool {
	switch verb {
	case "current-user", "assign-issue", "issue-assignees", "unassign-issue", "list-assignees",
		"list-issues", "view-issue", "comment-issue", "close-issue", "label-issue", "create-issue",
		"has-spec", "check-epic-acceptance", "read-attempt", "check-attempt", "record-attempt",
		"post-threat-model", "post-design", "batch-members":
		return true
	case "read-comments", "mark-needs-owner":
		return slices.Contains(args, "--work-item")
	}
	return false
}

func (c *Client) git(ctx context.Context, args ...string) string {
	return c.output(ctx, "git", args...)
}

// Never substitute the process PATH or a checkout-relative executable for
// the caller's git or login helper.
func (c *Client) output(ctx context.Context, program string, args ...string) string {
	out, _ := c.commandOutput(ctx, program, args...)
	return out
}

func (c *Client) commandOutput(ctx context.Context, program string, args ...string) (string, bool) {
	cmd := c.command(ctx, program, args...)
	if cmd == nil {
		return "", false
	}
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSuffix(string(out), "\n"), true
}

// command finds program in an absolute PATH entry only; nil means none.
func (c *Client) command(ctx context.Context, program string, args ...string) *exec.Cmd {
	for _, dir := range filepath.SplitList(c.getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, program)
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			continue
		}
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir, cmd.Env, cmd.Stderr = c.opts.Dir, c.env, io.Discard
		cmd.WaitDelay = time.Second
		return cmd
	}
	return nil
}

// A git credential reply is a few short lines; anything larger is refused.
const maxCredentialReply = 64 << 10

var plainHost = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

// credentialHost is the host a stored login may be asked for: an https
// endpoint's plain hostname. Ports, userinfo and IP literals in brackets
// are refused; it is not known that glab matches a host with a port.
func credentialHost(endpoint string) (string, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host != u.Hostname() || !plainHost.MatchString(u.Host) {
		return "", false
	}
	return u.Host, true
}

// gitlabLogin asks glab's git credential helper (glab has no `auth token`)
// for the endpoint host's stored token. Any doubt means no token.
func (c *Client) gitlabLogin(ctx context.Context, endpoint string) string {
	host, ok := credentialHost(endpoint)
	if !ok {
		return ""
	}
	cmd := c.command(ctx, "glab", "auth", "git-credential", "get")
	if cmd == nil {
		return ""
	}
	var out cappedBuffer
	cmd.Stdin = strings.NewReader("protocol=https\nhost=" + host + "\n\n")
	cmd.Stdout = &out
	if cmd.Run() != nil || out.over {
		return ""
	}
	return credentialPassword(out.buf.String(), host)
}

// cappedBuffer keeps draining the helper past the cap so it cannot block,
// but remembers that the reply was too large.
type cappedBuffer struct {
	buf  bytes.Buffer
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.over || b.buf.Len()+len(p) > maxCredentialReply {
		b.over = true
	} else {
		b.buf.Write(p)
	}
	return len(p), nil
}

// credentialPassword accepts a git credential reply only with exactly one
// non-blank password and host and protocol lines that echo the request.
// Blank lines may only end the reply.
func credentialPassword(reply, host string) string {
	if !utf8.ValidString(reply) {
		return ""
	}
	lines := strings.Split(reply, "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	password, passwords := "", 0
	for _, line := range lines {
		key, value, ok := strings.Cut(line, "=")
		if !ok || hasControl(line) {
			return ""
		}
		switch key {
		case "password":
			password, passwords = value, passwords+1
		case "host":
			if !strings.EqualFold(value, host) {
				return ""
			}
		case "protocol":
			if value != "https" {
				return ""
			}
		}
	}
	if passwords != 1 || strings.TrimSpace(password) == "" {
		return ""
	}
	return password
}

func (c *Client) repository(ctx context.Context, name string, o *options) error {
	bad := failure{1, "cannot resolve repository; set vcs.repo"}
	repo := o.Repo
	origin := repo == ""
	if origin {
		repo = c.git(ctx, "remote", "get-url", "origin")
	}
	if repo == "" || hasControl(repo) {
		return bad
	}
	if name == "github-api" {
		o.Endpoint = "https://api.github.com"
	}
	if name == "gitlab" {
		var ok bool
		repo, o.Endpoint, ok = c.gitlabProject(ctx, repo, origin)
		if !ok {
			return bad
		}
	} else if origin {
		host, path, _ := remoteParts(repo)
		hostname, _, _ := strings.Cut(host, ":")
		if host == "" || github(name) && !strings.EqualFold(hostname, "github.com") && !strings.EqualFold(hostname, "ssh.github.com") {
			return bad
		}
		repo = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	}
	if name == "azure" {
		if !origin && strings.Contains(repo, ":") {
			return bad
		}
		repo = repo[strings.LastIndexByte(repo, '/')+1:]
		if origin {
			var err error
			repo, err = url.PathUnescape(repo)
			if err != nil {
				return bad
			}
		}
		if repo == "" || repo == "." || repo == ".." || !utf8.ValidString(repo) || hasControl(repo) || strings.ContainsAny(repo, `/\`) {
			return bad
		}
	} else {
		parts := strings.Split(repo, "/")
		if len(parts) < 2 || github(name) && len(parts) != 2 {
			return bad
		}
		for _, part := range parts {
			if part == "" || part == "." || part == ".." || strings.ContainsAny(part, " @:?%#\\") {
				return bad
			}
		}
	}
	o.Repo = repo
	return nil
}

// Keep the escaped path until the Azure repository segment is decoded. SSH
// ports are not web ports, and remote logins never belong in an API endpoint.
func remoteParts(raw string) (host, path string, web bool) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
			return "", "", false
		}
		host = u.Hostname()
		web = u.Scheme == "https" || u.Scheme == "http"
		if web {
			host = u.Host
		}
		return host, strings.TrimPrefix(u.EscapedPath(), "/"), web
	}
	prefix, path, ok := strings.Cut(raw, ":")
	if !ok || strings.Contains(prefix, "/") {
		return "", "", false
	}
	return prefix[strings.LastIndexByte(prefix, '@')+1:], path, false
}

// Resolve the host and project together. Passing only the path loses the
// identity of a configured self-hosted URL when origin points elsewhere.
func (c *Client) gitlabProject(ctx context.Context, repo string, origin bool) (string, string, bool) {
	endpoint := c.getenv("GITLAB_HOST", "GL_HOST")
	remote := origin || strings.Contains(repo, ":")
	var host string
	var web bool
	if remote {
		host, repo, web = remoteParts(repo)
		if host == "" || strings.EqualFold(host, "github.com") {
			return "", "", false
		}
		repo = strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
	} else if endpoint == "" {
		// A namespace alone does not select an instance.
		host, _, _ = remoteParts(c.git(ctx, "remote", "get-url", "origin"))
		if host == "" || strings.EqualFold(host, "github.com") {
			host = "gitlab.com"
		}
	}
	if endpoint == "" {
		endpoint = host
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false
	}
	if web {
		if !strings.EqualFold(u.Host, host) {
			return "", "", false
		}
		sub := strings.TrimSuffix(strings.Trim(u.EscapedPath(), "/"), "api/v4")
		repo = strings.TrimPrefix(repo, strings.TrimRight(sub, "/")+"/")
	} else if remote && !strings.EqualFold(u.Hostname(), host) {
		return "", "", false
	}
	return repo, endpoint, true
}

// For hosted review with file CI, never ask the host for check results.
// Fence the local evidence read with two independent PR head reads.
func (c *Client) fileChecks(ctx context.Context, verb string, args []string) ([]byte, error) {
	env := c.opts.Env
	if c.plan.Host != "file" {
		env = append(slices.Clip(env), filevcs.EnvRequiredChecks+"="+strings.Join(c.checks, "\n"))
	}
	local, err := filevcs.New(filevcs.Options{Dir: c.opts.Dir, Env: env})
	if err != nil {
		return nil, c.setupError(ctx, verb, args, err)
	}
	if verb == "ref-checks-required" {
		return dispatch(ctx, local, verb, args, nil)
	}

	var review adapter
	var rateLimit error
	head := func(ctx context.Context, pr string) (string, error) {
		if review == nil {
			uncached := *c
			uncached.opts.Env = scopedEnv(c.opts.Env, "TALOS_PASS_CACHE=", "TALOS_PASS_CACHE=")
			review, err = uncached.adapter(ctx, c.plan.Review, "pr-head")
			if err != nil {
				return "", err
			}
		}
		out, err := review.Do(ctx, "pr-head", []string{pr}, nil)
		if ExitCode(err) == 7 {
			rateLimit = err
		}
		return strings.TrimSuffix(string(out), "\n"), err
	}
	read := func(args []string) ([]byte, error) {
		rateLimit = nil
		out, err := local.HostedPRChecks(ctx, verb, args, head)
		if rateLimit != nil {
			return nil, rateLimit
		}
		if notify, _ := ctx.Value(noticesKey{}).(func(string)); notify != nil {
			for _, line := range local.Notices() {
				notify(line)
			}
		}
		return out, err
	}
	if verb == "pr-checks-required" && github(c.plan.Review) && slices.Contains(args, "--wait") {
		return ghvcs.WaitForLocalChecks(ctx, c.opts.Dir, env, args, read)
	}
	return read(args)
}

func (c *Client) PRHeadBranch(ctx context.Context, pr int) (string, error) {
	out, err := c.Do(ctx, "pr-head-ref", []string{strconv.Itoa(pr)}, nil)
	if err != nil {
		return "", err
	}
	branch := strings.TrimSuffix(string(out), "\n")
	if branch == "" || hasControl(branch) {
		return "", errors.New("provider: unreadable PR head branch")
	}
	return branch, nil
}

type pull struct {
	Branch string `json:"headRefName"`
	Head   string `json:"headRefOid"`
	State  string `json:"state"`
}

func (c *Client) pulls(ctx context.Context, verb string, args []string) ([]pull, error) {
	out, err := c.Do(ctx, verb, args, nil)
	if err != nil {
		return nil, err
	}
	// A missing or partial answer must not authorize a branch sweep.
	var rows []pull
	if verb == "find-pr" {
		// find-pr emits one JSON object per match. An empty successful
		// stream is distinct from a truncated final record.
		for line := range bytes.SplitSeq(out, []byte{'\n'}) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var row pull
			if json.Unmarshal(line, &row) != nil {
				return nil, errors.New("provider: unreadable merged PR")
			}
			rows = append(rows, row)
		}
	} else if json.Unmarshal(out, &rows) != nil || rows == nil {
		return nil, errors.New("provider: unreadable PR list")
	}
	for _, row := range rows {
		if row.Branch == "" || hasControl(row.Branch) {
			return nil, errors.New("provider: missing PR head branch")
		}
	}
	return rows, nil
}

func (c *Client) OpenPRHeads(ctx context.Context) ([]string, error) {
	if c.plan.Host == "file" {
		// A checklist file has no pull requests, which is not the same as a
		// list that could not be read.
		return nil, nil
	}
	rows, err := c.pulls(ctx, "list-prs", nil)
	if err != nil {
		return nil, err
	}
	heads := make([]string, len(rows))
	for i, row := range rows {
		heads[i] = row.Branch
	}
	return heads, nil
}

func (c *Client) MergedPRs(ctx context.Context, issue int) ([]lanes.PullRequest, error) {
	rows, err := c.pulls(ctx, "find-pr", []string{strconv.Itoa(issue), "merged"})
	if err != nil {
		return nil, err
	}
	prs := make([]lanes.PullRequest, len(rows))
	for i, row := range rows {
		if !strings.EqualFold(row.State, "merged") || !sha.MatchString(row.Head) {
			return nil, errors.New("provider: unverified merged PR head")
		}
		prs[i] = lanes.PullRequest{Branch: row.Branch, Head: row.Head}
	}
	return prs, nil
}
