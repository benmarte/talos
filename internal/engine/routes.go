package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// Each walk has its own diagnostics. In particular, a warning about an
// unverified reply must belong to that list-needs-owner call, not a previous
// read or a concurrent collect.
type routeClient struct {
	client router.Client
	notes  strings.Builder
}

func (r *routeClient) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	r.notes.Reset()
	ctx = provider.WithNotices(ctx, func(line string) {
		r.notes.WriteString(line)
		r.notes.WriteByte('\n')
	})
	return r.client.Do(ctx, verb, args, stdin)
}

func (e *Engine) routeReads() *router.Reads {
	client := &routeClient{client: e.Gate}
	r := &router.Reads{Client: client, Diagnostics: client.notes.String}
	if raw := envValue(e.Env, "TALOS_STATUS_READ_DEADLINE"); len(raw) <= 4 {
		if seconds, err := strconv.ParseUint(raw, 10, 16); err == nil && seconds <= 3600 {
			r.PhaseDeadline = time.Duration(seconds) * time.Second
		}
	}
	return r
}

// A table default of false is not a repository opt-out. Keep the distinction
// for the router just as the approval gate does for required-roles.
func (e *Engine) routeLookup(key string) (any, bool) {
	value, ok := e.Config.Get(key)
	switch key {
	case "pipeline.consolidate_roles":
		if value == false && !consolidationOff(e.Config) {
			return nil, false
		}
	case "vcs.tracker", "vcs.review":
		if value == "" {
			return nil, false
		}
	}
	return value, ok
}

// operator resolves only the read filter. An identity failure must never
// silently widen that filter to every operator's issues.
func (e *Engine) operator(ctx context.Context) (string, error) {
	if decisionKey(e.Config, "vcs.provider") == "file" || decisionKey(e.Config, "issues.claim") == "false" {
		return "", nil
	}
	assignee, _ := e.Config.Text("issues.assignee")
	assignee = strings.TrimSpace(assignee)
	switch strings.ToLower(assignee) {
	case "", "none":
		return "", nil
	case "self":
		name, _ := e.Config.Text("identity.name")
		if name = strings.TrimSpace(name); name != "" {
			return name, nil
		}
	default:
		return assignee, nil
	}
	lookup, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	out, err := e.Gate.Do(lookup, "current-user", nil, nil)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil {
		if name := strings.TrimSpace(string(out)); name != "" && !strings.ContainsAny(name, "\r\n") {
			return name, nil
		}
	}
	cause := "failed"
	if provider.ExitCode(err) == 3 {
		cause = "auth"
	} else if lookup.Err() != nil {
		cause = "deadline"
	}
	return "", &router.CollectError{Read: "current-user", Cause: cause, Message: "current-user lookup failed: the operator's issues are unknown"}
}

// Collect reads the hosted pipeline. A file plan has no PR listing or labels;
// the provider's empty list-prs answer is not a successful empty hosted state.
func (e *Engine) Collect(ctx context.Context, issue int) (*router.State, error) {
	if issue < 0 {
		return nil, &router.Stop{Reason: router.StopUsage}
	}
	summary := envValue(e.Env, "TALOS_SPRINT_CALLER") == "summary"
	o, err := router.CollectOptionsFromLookup(e.routeLookup, router.Resolved{BaseBranch: e.Base, Issue: issue, Summary: summary})
	if err != nil {
		return nil, err
	}
	if (decisionKey(e.Config, "map.enabled") == "true" || envValue(e.Env, "TALOS_MAP_REFRESH") == "1") && envValue(e.Env, "TALOS_RESULT_READONLY") != "1" {
		o.Titles = func(rows []router.IssueTitle) { projectmap.CacheTitles(ctx, e.Dir, e.Env, e.Config, rows) }
	}
	o.Me, err = e.operator(ctx)
	if err != nil {
		return nil, err
	}
	d, err := collectDecisions(ctx, e)
	if err != nil {
		return nil, err
	}
	o.PRDraft, o.ReadyGate, o.QueueCI = d.Draft, d.ReadyGate, d.QueueCI
	for id := range strings.SplitSeq(envValue(e.Env, "TALOS_HUMAN_MERGE"), ",") {
		if pr, err := router.ParseIssue(id); err == nil {
			o.HumanMerge = append(o.HumanMerge, pr)
		}
	}
	o.CI, err = e.ciRun(ctx, d.QueueCI)
	if err != nil {
		return nil, err
	}
	state, err := e.routeReads().Collect(provider.WithDesignReview(ctx, "0"), o)
	if err == nil && summary && !o.Scoped {
		state, _, err = router.ApplyCIWaits(state, o.CI, true)
	}
	return state, err
}

func routeFailure(err error) (router.Result, error) {
	if stop := router.StopFor(err); stop != nil {
		return router.Result{Stop: stop}, nil
	}
	return router.Result{}, err
}

// A base commit is required only when a UI design cites a component. Delay
// resolution until that check, then use one immutable tree for the whole walk.
type designTree func() (fs.FS, error)

func (resolve designTree) Open(name string) (fs.File, error) {
	tree, err := resolve()
	if err != nil {
		return nil, err
	}
	return tree.Open(name)
}

// Next decides only. The driver supplies its leases, evidence requirements
// and spec checks, and confirms a due CI wait after acquiring a lease.
func (e *Engine) Next(ctx context.Context, state *router.State, issue int, options func(*router.RouteOptions)) (router.Result, error) {
	if err := ctx.Err(); err != nil {
		return router.Result{}, err
	}
	if issue < 0 {
		return routeFailure(&router.Stop{Reason: router.StopUsage})
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return routeFailure(err)
	}
	o, err := router.RouteOptionsFromLookup(e.routeLookup)
	if err != nil {
		return routeFailure(err)
	}
	if decisionKey(e.Config, "vcs.provider") == "file" {
		return routeFailure(&router.Stop{Reason: router.StopStateUnavailable, Detail: "list-prs:invalid"})
	}
	if state == nil || state.Scoped && (issue == 0 || state.Scope != issue) {
		return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
	}
	o.Issue = issue
	o.HighRiskFirst = envValue(e.Env, "TALOS_RISK_ORDER") == "high-first"
	o.BudgetStrict = envValue(e.Env, "TALOS_BUDGET_STRICT") == "1"
	o.Budget = e.Budget
	for i := len(e.Env) - 1; i >= 0; i-- {
		if slots, ok := strings.CutPrefix(e.Env[i], "TALOS_RESOURCE_SLOTS="); ok {
			o.Slots, err = router.ParseSlots(slots)
			if err != nil {
				return routeFailure(err)
			}
			break
		}
	}
	if options != nil {
		options(&o)
	}
	if o.Issue != issue {
		return routeFailure(&router.Stop{Reason: router.StopUsage})
	}
	if o.CI == nil && len(state.PRs) > 0 && e.Lanes != nil {
		// Only a QA-side wait depends on the candidate policy. Don't probe
		// base protection again to route an unrelated review or a merge.
		queueCI := "pr"
		if decisionKey(e.Config, "verify.qa_mode") == "ci" && slices.ContainsFunc(state.PRs, func(p router.PR) bool {
			return !p.CIExempt && (p.Stage == router.StageQA || p.Stage == router.PRReady)
		}) {
			d, err := e.Decisions(ctx, issue)
			if err != nil {
				return routeFailure(err)
			}
			queueCI = d.QueueCI
		}
		o.CI, err = e.ciRun(ctx, queueCI)
		if err != nil {
			return routeFailure(err)
		}
	}
	mode := "0"
	switch o.DesignApproval {
	case "owner":
		mode = "owner"
	case "pm":
		if len(policy.Order([]string{router.StageDesigner}, o.Roles)) != 0 {
			mode = "1"
			if o.BaseTree == nil {
				o.BaseTree = designTree(sync.OnceValues(func() (fs.FS, error) {
					return NewRepository(e.Dir, e.Env).BaseTree(ctx, "refs/remotes/origin/"+e.Base)
				}))
			}
		}
	}
	r := router.Router{Policy: policy, Reads: e.routeReads(), Options: o}
	return r.Next(provider.WithDesignReview(ctx, mode), state)
}

// CI waits are shared by worktrees, never by bases or provider selections.
// Like _talos_ci_init, derive the directory rather than trusting TALOS_CI_DIR
// (a stale record can be deleted or replaced by a probe).
func (e *Engine) ciRun(ctx context.Context, queueCI string) (*router.CIRun, error) {
	if e.Lanes == nil || decisionKey(e.Config, "vcs.provider") == "file" {
		return nil, nil
	}
	dir, err := e.ciDir(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &router.CollectError{Read: "ci-wait", Cause: "failed", Message: "the CI wait directory is unavailable: " + err.Error()}
	}
	run := &router.CIRun{Store: router.DirCIStore(dir), Now: time.Now().Unix(), SkipQA: decisionKey(e.Config, "verify.qa_mode") != "ci" || queueCI == "candidate"}
	if raw := envValue(e.Env, "TALOS_NOW"); raw != "" {
		run.Now, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, &router.CollectError{Read: "ci-wait", Cause: "invalid", Message: "invalid TALOS_NOW"}
		}
	}
	for id := range strings.SplitSeq(envValue(e.Env, "TALOS_CI_VISITED"), ",") {
		if pr, err := router.ParseIssue(id); err == nil {
			run.Visited = append(run.Visited, pr)
		}
	}
	for token := range strings.FieldsSeq(envValue(e.Env, "TALOS_CI_REPEAT")) {
		id, head, ok := strings.Cut(token, ":")
		if pr, err := router.ParseIssue(id); ok && err == nil {
			run.Ended = append(run.Ended, router.CIHead{PR: pr, Head: head})
		}
	}
	return run, nil
}

func (e *Engine) ciDir(ctx context.Context) (string, error) {
	state, err := e.Lanes.StateDir(ctx)
	if err != nil {
		return "", err
	}
	if fi, err := os.Lstat(state); err != nil || !fi.IsDir() {
		return "", errors.New("unsafe state directory")
	}
	repo := NewRepository(e.Dir, e.Env)
	origin, _ := repo.git(ctx, "remote", "get-url", "origin")
	var identity strings.Builder
	identity.WriteString(strings.TrimRight(string(origin), "\n"))
	identity.WriteByte(0)
	identity.WriteString(e.Base)
	identity.WriteByte(0)
	for _, key := range []string{"vcs.provider", "vcs.repo", "PIPELINE_REPO", "vcs.review", "vcs.ci", "vcs.tracker", "vcs.azure.org_url", "vcs.azure.project"} {
		if key == "PIPELINE_REPO" {
			identity.WriteString(envValue(e.Env, key))
		} else {
			v, _ := e.Config.Text(key)
			identity.WriteString(v)
		}
		identity.WriteByte(0)
	}
	// Git selects the repository's object format. No -w: the identity can
	// contain an authenticated origin and must not be persisted as a blob.
	cmd := exec.CommandContext(ctx, "git", "hash-object", "--stdin")
	cmd.Dir, cmd.Env, cmd.Stdin = e.Dir, repo.env, strings.NewReader(identity.String())
	out, err := cmd.Output()
	id := strings.TrimSuffix(string(out), "\n")
	if err != nil || !objectID.MatchString(id) {
		return "", errors.New("cannot fingerprint CI scope")
	}
	dir := filepath.Join(state, "ci-"+id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if !os.IsExist(err) {
			return "", err
		}
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return "", errors.New("unsafe CI directory")
		}
	}
	return dir, nil
}
