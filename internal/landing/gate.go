package landing

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Verdict is the merge gate's answer. The zero value is no answer.
type Verdict int

const (
	VerdictNone Verdict = iota
	// VerdictMerge: every gate passed.
	VerdictMerge
	// VerdictWait: ask again later.
	VerdictWait
	// VerdictRedispatch: a stage has to run again.
	VerdictRedispatch
	// VerdictBlock: a human has to act.
	VerdictBlock
	// VerdictHandoff: merge.auto is off, or GitHub explicitly refused to arm
	// auto-merge at this head, so a human merges.
	VerdictHandoff
	// VerdictEnqueue: every gate passed, and merge.queue says that the pull
	// request goes to a merge queue instead.
	VerdictEnqueue
)

func (v Verdict) String() string {
	switch v {
	case VerdictMerge:
		return "merge"
	case VerdictWait:
		return "wait"
	case VerdictRedispatch:
		return "redispatch"
	case VerdictBlock:
		return "block"
	case VerdictHandoff:
		return "handoff"
	case VerdictEnqueue:
		return "enqueue"
	}
	return "none"
}

// StopError is a gate that could not judge: `stop reason=<Reason>`.
type StopError struct {
	Reason string
}

func (e *StopError) Error() string { return "landing: stop reason=" + e.Reason }

func stop(reason string) error { return &StopError{Reason: reason} }

// GateRequest names the pull request to judge.
type GateRequest struct {
	PR    int
	Issue int
	// Head is the head to judge. When empty, the gate reads it once.
	Head string
	// DraftFlow is the effective pr.draft, as pipeline-draft-check.sh resolves
	// it, and CIParallel the effective ci.parallel_with_qa. They choose between
	// waiting and redispatching; no value of them lets a draft through.
	DraftFlow  bool
	CIParallel bool
	// QueueCINote is the resolved protection note, emitted at the draft step.
	QueueCINote string
	// AfterRecovery rechecks labels without repeating the evidence read or
	// planning a second attempt at the same lost stamp.
	AfterRecovery bool
}

// ValidHead reports whether head is a complete, lowercase gate pin.
func ValidHead(head string) bool { return shaRE.MatchString(head) }

// Valid checks the gate's arguments before resolving any provider policy.
func (r GateRequest) Valid() bool {
	return r.PR > 0 && r.Issue > 0 && (r.Head == "" || ValidHead(r.Head))
}

// WriteKind says how a planned write is made.
type WriteKind int

const (
	// WriteProvider is one Client call.
	WriteProvider WriteKind = iota
	// WriteSync brings the pull request's branch up to date with its base:
	// Workspace.SyncBase, else update-branch where Fallback allows it.
	WriteSync
)

// PlannedWrite is a write that v0.29.0's gate made itself. This gate only
// reads: it returns them, and Apply makes them when the caller says so.
type PlannedWrite struct {
	Kind  WriteKind
	PR    int
	Verb  string
	Args  []string
	Stdin []byte
	// AfterPrevious: only when the write before it went through.
	AfterPrevious bool
	// Fallback allows update-branch when the mechanical sync cannot run.
	Fallback bool
	// CheckConflict rechecks a confirmed conflict after update-branch.
	// A sync just to bring a clean branch up to date needs no such check.
	CheckConflict bool
}

// GateResult is one verdict with its detail.
type GateResult struct {
	Verdict Verdict
	Reason  string
	PR      int
	Issue   int
	// Head is the commit that was judged, and Base the pull request's target.
	Head string
	Base string
	// PRLabels and IssueLabels are the label sets that were judged.
	PRLabels    []string
	IssueLabels []string
	// Missing names absent approval labels, NeverApproved the roles that have
	// not approved this head, Stale the roles whose approval is for another head.
	Missing       []string
	NeverApproved []string
	Stale         []string
	// Recovered names only stamps that were successfully reapplied.
	Recovered []string
	// Conflicts are the paths that conflict with the base, where they are known.
	Conflicts []string
	// FailedChecks are the names of the required checks that failed.
	FailedChecks string
	// Attempt is the number of the CI re-run that is due.
	Attempt int
	// CIRuns is the CI run count to record, read while the head branch exists.
	CIRuns     string
	RetryAfter time.Duration
	// Queue is the effective queue of VerdictEnqueue: "talos" or "provider".
	Queue string
	// HumanMerge says why a human merges, empty when the merge is automatic.
	HumanMerge string
	// QueueAuthors is the resolved trust set for a Talos queue read. Empty
	// means the author check is off; an unresolved required identity stops.
	QueueAuthors []string
	// Writes and Due are what the gate's answer calls for, in order.
	Writes   []PlannedWrite
	Due      []Due
	Warnings []Warning
	Notes    []string
}

// Grant is the authorization request of a merge verdict. The caller passes it
// to Authorize when it decides to merge.
func (r GateResult) Grant() (Grant, error) {
	if r.Verdict != VerdictMerge {
		return Grant{}, fmt.Errorf("%w: the verdict is %s", ErrUnauthorized, r.Verdict)
	}
	g := Grant{
		Verdict: r.Verdict, PR: r.PR, Issue: r.Issue, Head: r.Head, Base: r.Base,
		PRLabels: r.PRLabels, IssueLabels: r.IssueLabels, CIRuns: r.CIRuns,
	}
	return g.clone(), nil
}

var errLimited = errors.New("landing: rate limited")

type gate struct {
	s   *Service
	req GateRequest
	res GateResult

	pr, issue string
	// conflict-files on GitHub, pr-mergeable elsewhere, read once by conflict.
	conflictRead bool
	conflictCode int
}

// Gate judges a pull request in the order of `talos.sh gate merge`, from fresh
// reads and without a write. It returns a *StopError when it cannot judge.
func (s *Service) Gate(ctx context.Context, req GateRequest) (GateResult, error) {
	if !req.Valid() {
		return GateResult{}, stop("usage")
	}
	g := &gate{s: s, req: req, pr: strconv.Itoa(req.PR), issue: strconv.Itoa(req.Issue)}
	g.res = GateResult{PR: req.PR, Issue: req.Issue, Head: req.Head}
	err := g.judge(ctx)
	if errors.Is(err, errLimited) {
		g.end(VerdictWait, "rate-limited")
		err = nil
	}
	if err != nil {
		g.res.Verdict = VerdictNone
	}
	return g.res, err
}

// call reads one verb. A rate limit ends the gate as a wait, whatever the read
// was for.
func (g *gate) call(ctx context.Context, verb string, args ...string) (reply, error) {
	r := g.s.do(ctx, nil, verb, args...)
	if r.code == ExitRateLimited {
		g.res.RetryAfter = retryAfter(r.text())
		return r, errLimited
	}
	return r, ctx.Err()
}

func (g *gate) end(v Verdict, reason string) { g.res.Verdict, g.res.Reason = v, reason }

func (g *gate) plan(verb string, stdin string, args ...string) {
	w := PlannedWrite{PR: g.req.PR, Verb: verb, Args: args}
	if stdin != "" {
		w.Stdin = []byte(stdin)
	}
	g.res.Writes = append(g.res.Writes, w)
}

func (g *gate) comment(body string) { g.plan("comment-pr", body+"\n", g.pr, "--body-file", "-") }

// PlanBlock replaces the pending action with the label, comment and notice
// for a human to clear. Role disagreements and queue ejections use it too.
func (r *GateResult) PlanBlock(reason, comment, notice string) {
	pr := strconv.Itoa(r.PR)
	r.Verdict, r.Reason = VerdictBlock, reason
	r.Writes = []PlannedWrite{
		{PR: r.PR, Verb: "label-pr", Args: []string{pr, "--add", labelBlocked}},
		{PR: r.PR, Verb: "comment-pr", Args: []string{pr, "--body-file", "-"}, Stdin: []byte(comment + "\n")},
	}
	r.Due = []Due{{
		Kind: DueBlockedNotice, Issue: r.Issue, PR: r.PR, Event: "blocked",
		Subject: "#" + strconv.Itoa(r.Issue), Message: notice,
	}}
}

// RateLimited returns the same wait for queue operations as for gate reads.
func (r *GateResult) RateLimited(err error) {
	r.Verdict, r.Reason = VerdictWait, "rate-limited"
	r.RetryAfter = retryAfter(err.Error())
}

func (g *gate) judge(ctx context.Context) error {
	for _, step := range []func(context.Context) error{
		g.head, g.ready, g.approvals, g.files, g.closing, g.checklist,
		g.confirmedConflict, g.draft, g.checks, g.baseState, g.handoff,
	} {
		if err := step(ctx); err != nil || g.res.Verdict != VerdictNone {
			return err
		}
	}
	return errors.New("landing: the gate ended without a verdict")
}

// 0. One head is judged from here on.
func (g *gate) head(ctx context.Context) error {
	if g.res.Head != "" {
		return nil
	}
	head, err := g.liveHead(ctx)
	g.res.Head = head
	return err
}

func (g *gate) liveHead(ctx context.Context) (string, error) {
	r, err := g.call(ctx, "pr-head", g.pr)
	if err != nil {
		return "", err
	}
	if r.code != 0 || !ValidHead(r.out) {
		return "", stop("head-unresolved")
	}
	return r.out, nil
}

// 1. Labels, then the approvals of the enabled roles.
func (g *gate) ready(ctx context.Context) error {
	r, err := g.call(ctx, "view-pr", g.pr)
	if err != nil {
		return err
	}
	if r.code != 0 {
		return stop("view-failed")
	}
	view, ok := jsonObject([]byte(r.out))
	if !ok {
		return stop("labels-unreadable")
	}
	if g.res.PRLabels, ok = labelNames(view, true); !ok {
		return stop("labels-unreadable")
	}
	g.res.Base = prBase(view)

	if r, err = g.call(ctx, "view-issue", g.issue); err != nil {
		return err
	}
	if r.code != 0 {
		return stop("view-failed")
	}
	if view, ok = jsonObject([]byte(r.out)); !ok {
		return stop("labels-unreadable")
	}
	if g.res.IssueLabels, ok = labelNames(view, true); !ok {
		return stop("labels-unreadable")
	}

	if g.labelled(labelBlocked) {
		g.end(VerdictWait, "blocked-label")
		return nil
	}
	if g.labelled(labelNeedsOwner) {
		// The guarded merge refuses this label, so the gate says so first.
		g.end(VerdictWait, "needs-owner-label")
		return nil
	}
	if g.labelled(labelSkipQA) {
		return nil
	}
	missing, err := g.s.opt.Approvals.Missing(ctx, g.req.PR, g.res.Head,
		append([]string{}, g.res.PRLabels...), append([]string{}, g.res.IssueLabels...))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return stop("state-unavailable")
	}
	if len(missing) == 0 {
		return nil
	}
	if !g.req.AfterRecovery {
		if err := g.evidence(ctx, missing); err != nil {
			return err
		}
	}
	// A draft that only lacks QA has not had its QA run yet, so a confirmed
	// conflict must not park it here.
	if g.req.DraftFlow && len(missing) == 1 && missing[0] == labelQAPass {
		if r, err = g.call(ctx, "pr-is-draft", g.pr); err != nil {
			return err
		}
		if r.code == 0 && r.out == "draft" {
			if err := g.confirmedConflict(ctx); err != nil || g.res.Verdict != VerdictNone {
				g.res.Missing = nil
				return err
			}
		}
	}
	g.res.Missing = missing
	g.end(VerdictWait, "approvals-missing")
	return nil
}

func (g *gate) labelled(name string) bool {
	return has(g.res.PRLabels, name) || has(g.res.IssueLabels, name)
}

var evidenceRE = regexp.MustCompile(`^evidence role=([a-z]+) label=([a-z:]+) state=([a-z]+)$`)

// evidence tells an approval label that was lost, and can be put back from its
// marker, from one that was never earned at this head.
func (g *gate) evidence(ctx context.Context, missing []string) error {
	r, err := g.call(ctx, "check-approval-sha", g.pr, "--evidence-list")
	if err != nil || r.code != 0 {
		return err
	}
	for _, line := range strings.Split(r.out, "\n") {
		m := evidenceRE.FindStringSubmatch(line)
		if m == nil || !has(missing, m[2]) {
			continue
		}
		switch m[3] {
		case "lost":
			g.plan("post-approval", "", g.pr, m[1], "--recover-only")
		case "missing":
			g.res.NeverApproved = append(g.res.NeverApproved, m[1])
		}
	}
	return nil
}

// The approval roles in the order their re-stamps run, with their labels.
var approvalRoles = [][2]string{
	{"qa", labelQAPass},
	{"docs", "docs:done"},
	{"reviewer", "review:approved"},
	{"security", "security:approved"},
	{"adversarial", "adversarial:approved"},
}

var staleRE = regexp.MustCompile(`^stale role=([^ ]*)(?: .*)? label=`)

// 2. Every approval label present was earned at the judged head.
func (g *gate) approvals(ctx context.Context) error {
	r, err := g.call(ctx, "check-approval-sha", g.pr, "--stale-list", "--head", g.res.Head, "--active-only")
	if err != nil || r.code == 0 {
		return err
	}
	var roles []string
	for _, line := range strings.Split(r.out, "\n") {
		if m := staleRE.FindStringSubmatch(line); m != nil {
			roles = append(roles, m[1])
		}
	}
	for _, a := range approvalRoles {
		if has(roles, a[0]) {
			g.res.Stale = append(g.res.Stale, a[0])
			g.plan("label-pr", "", g.pr, "--remove", a[1])
		}
	}
	if len(g.res.Stale) == 0 {
		return stop("approval-sha-failed")
	}
	g.comment("Stale approvals reset for re-review: " + strings.Join(g.res.Stale, ",") + "\n\n" + r.text())
	g.end(VerdictRedispatch, "stale-approvals")
	return nil
}

// 3. Forbidden files; skip-qa never waives them.
func (g *gate) files(ctx context.Context) error {
	r, err := g.call(ctx, "check-pr-files", g.pr)
	if err != nil {
		return err
	}
	switch r.code {
	case 0:
	case 1:
		g.res.PlanBlock("forbidden-files", r.out+"\n"+r.text(), "forbidden files in PR #"+g.pr)
	default:
		return stop("unsupported-verb:check-pr-files")
	}
	return nil
}

// 4. The closing keyword, for the lead and then every member of its batch.
func (g *gate) closing(ctx context.Context) error {
	if err := g.closes(ctx, g.issue); err != nil || g.res.Verdict != VerdictNone {
		return err
	}
	r, err := g.call(ctx, "batch-members", g.issue)
	if err != nil {
		return err
	}
	switch r.code {
	case 0:
	case 3:
		g.end(VerdictWait, "closing-keyword-unverified")
		return nil
	default:
		return nil // a provider without the verb has no batches
	}
	for _, member := range strings.Split(r.out, "\n") {
		if !digitsRE.MatchString(member) {
			continue
		}
		if err := g.closes(ctx, member); err != nil || g.res.Verdict != VerdictNone {
			return err
		}
	}
	return nil
}

func (g *gate) closes(ctx context.Context, issue string) error {
	if issue != g.issue {
		r, err := g.call(ctx, "pr-closes-issue", g.pr, issue)
		if err != nil {
			return err
		}
		switch {
		case r.code == 0 && r.out == "closes":
		case r.code == 0 && r.out == "part-of":
			g.res.PlanBlock("closing-keyword",
				fmt.Sprintf("PR #%s has no closing keyword for #%s, a member of the batch led by #%s", g.pr, issue, g.issue),
				fmt.Sprintf("no closing keyword for batch member #%s in PR #%s", issue, g.pr))
			return nil
		default:
			g.end(VerdictWait, "closing-keyword-unverified")
			return nil
		}
	}
	r, err := g.call(ctx, "check-closing-keyword", g.pr, issue)
	if err != nil {
		return err
	}
	switch r.code {
	case 0:
		_, rest, unverified := strings.Cut(r.out, "talos:closing-keyword-unverified")
		if unverified && strings.Contains(rest, "reason=siblings-capped") {
			g.res.PlanBlock("siblings-capped", r.out, "closing keyword unverified for PR #"+g.pr+": siblings capped")
		} else if unverified {
			g.end(VerdictWait, "closing-keyword-unverified")
		}
	case 1:
		g.res.PlanBlock("closing-keyword", r.text(), "closing keyword in PR #"+g.pr+" with sibling PRs open")
	default:
		return stop("unsupported-verb:check-closing-keyword")
	}
	return nil
}

// 4b. The pull request body, only when the repository names a checklist.
func (g *gate) checklist(ctx context.Context) error {
	if g.s.cfg.str("developer.checklist") == "" {
		return nil
	}
	r, err := g.call(ctx, "check-pr-body", g.pr)
	if err != nil {
		return err
	}
	switch r.code {
	case 0:
	case 1:
		g.res.PlanBlock("pr-body-checklist", r.text(), "PR #"+g.pr+" body lacks a required section")
	default:
		return stop("unsupported-verb:check-pr-body")
	}
	return nil
}

// 4c. A confirmed conflict with the base, ahead of the draft and CI gates: such
// a pull request gets no CI run, so a wait on it would never end. The
// provider's mergeable field lags a push, so away from GitHub a conflict counts
// only when the local trial merge is not clean either.
func (g *gate) confirmedConflict(ctx context.Context) error {
	if g.conflictRead {
		return nil
	}
	if g.s.cfg.github() {
		r, err := g.call(ctx, "conflict-files", g.pr)
		if err != nil {
			return err
		}
		g.conflictRead, g.conflictCode = true, r.code
		if r.code == 0 && r.out != "" {
			g.res.Conflicts = strings.Split(r.out, "\n")
			g.end(VerdictRedispatch, "merge-conflict")
			g.sync(g.s.cfg.str("merge.auto_sync") == "true")
		}
		return nil
	}
	r, err := g.call(ctx, "pr-mergeable", g.pr)
	if err != nil {
		return err
	}
	g.conflictRead, g.conflictCode = true, r.code
	if r.code != 1 {
		return nil
	}
	if r, err = g.call(ctx, "conflict-files", g.pr); err != nil {
		return err
	}
	if r.code != 0 || r.out != "" {
		if r.code == 0 {
			g.res.Conflicts = strings.Split(r.out, "\n")
		}
		g.end(VerdictRedispatch, "merge-conflict")
	}
	return nil
}

func (g *gate) sync(fallback bool) {
	g.res.Writes = append(g.res.Writes, PlannedWrite{
		Kind: WriteSync, PR: g.req.PR, Fallback: fallback, CheckConflict: len(g.res.Conflicts) != 0,
	})
}

// 5. A draft never passes.
func (g *gate) draft(ctx context.Context) error {
	if g.req.QueueCINote != "" && g.s.queueMode() == queueTalos {
		g.res.Notes = append(g.res.Notes, g.req.QueueCINote)
	}
	r, err := g.call(ctx, "pr-is-draft", g.pr)
	if err != nil {
		return err
	}
	switch {
	case r.code == 0 && r.out == "draft":
		g.end(VerdictRedispatch, "draft-pr")
	case r.code == 1 && r.out == "ready":
	default:
		return stop("draft-unverified")
	}
	return nil
}

var failedChecks = regexp.MustCompile(`pr-checks-required: failed: ([^\n]*)`)

// 6. Required CI. A red check is re-run at most twice per head.
func (g *gate) checks(ctx context.Context) error {
	r, err := g.call(ctx, "pr-checks-required", g.pr)
	if err != nil {
		return err
	}
	failure := r.text()
	switch {
	case r.code == 0:
		return nil
	case r.code == 2:
		if strings.Contains(failure, "pr-checks-required: unread:") {
			return stop("ci-unverified")
		}
		g.end(VerdictWait, "ci-pending")
		return nil
	case !strings.Contains(failure, "pr-checks-required: failed:"):
		return stop("ci-unverified")
	}
	if m := failedChecks.FindStringSubmatch(failure); m != nil {
		g.res.FailedChecks = m[1]
	}
	head, err := g.liveHead(ctx)
	if err != nil {
		return err
	}
	who, limited, err := g.s.trust(ctx, false)
	if err != nil {
		g.res.RetryAfter = limited
		return err
	}
	if r, err = g.call(ctx, "read-comments", g.pr); err != nil {
		return err
	}
	comments, ok := parseComments(r.out)
	if r.code != 0 || !ok {
		return stop("comments-unreadable")
	}
	marker := "<!-- talos:ci-rerun " + head + " -->"
	if n := who.count(comments, marker); n < 2 {
		g.plan("rerun-ci", "", g.pr)
		g.comment(fmt.Sprintf("CI re-run %d of 2 for this head.\n%s", n+1, marker))
		g.res.Writes[len(g.res.Writes)-1].AfterPrevious = true
		g.res.Attempt = n + 1
		g.end(VerdictWait, "ci-rerun")
		return nil
	}
	marker = "<!-- talos:ci-failed " + head + " -->"
	if who.count(comments, marker) == 0 {
		g.comment("CI still failing after 2 re-runs for this head; not merging.\n\n" + failure + "\n" + marker)
	}
	if !g.req.DraftFlow {
		g.end(VerdictWait, "ci-failed")
		return nil
	}
	if g.req.CIParallel {
		// The fix push would burn a CI run on a ready pull request.
		g.plan("draft-pr", "", g.pr)
	}
	g.end(VerdictRedispatch, "ci-failed")
	return nil
}

// 7. The base: a conflict check that cannot run never ends in a merge, a lagging
// CONFLICTING waits, and a pull request behind its base is synced first, since
// its CI ran against an older base.
func (g *gate) baseState(ctx context.Context) error {
	if !g.s.cfg.github() {
		switch g.conflictCode {
		case 0:
		case 1:
			g.end(VerdictWait, "base-synced")
		default:
			g.end(VerdictWait, "conflict-check-unverified")
		}
		return nil
	}
	if g.conflictCode != 0 {
		g.end(VerdictWait, "conflict-check-unverified")
		return nil
	}
	r, err := g.call(ctx, "pr-mergeable", g.pr)
	if err != nil {
		return err
	}
	if r.code == 1 {
		g.end(VerdictWait, "base-synced")
		return nil
	}
	if g.s.cfg.str("merge.require_current_base") != "true" || g.s.cfg.str("merge.queue") != "off" {
		return nil
	}
	if r, err = g.call(ctx, "pr-behind", g.pr); err != nil {
		return err
	}
	switch r.code {
	case 0:
	case 1:
		g.sync(true)
		g.end(VerdictWait, "base-behind")
	default:
		g.end(VerdictWait, "base-check-unverified")
	}
	return nil
}

// 8. A human merge, a queue, or the merge.
func (g *gate) handoff(ctx context.Context) error {
	why, err := g.humanMerge(ctx)
	if err != nil {
		return err
	}
	if g.res.HumanMerge = why; why != "" {
		if why != HumanMergeConfig {
			g.res.Notes = append(g.res.Notes, "human_merge="+why)
		}
		if has(g.res.PRLabels, labelApproved) {
			g.end(VerdictWait, "awaiting-human-merge")
			return nil
		}
		g.plan("label-pr", "", g.pr, "--add", labelApproved)
		g.end(VerdictHandoff, "")
		return nil
	}
	switch mode := g.s.queueMode(); mode {
	case queueOff:
	case queueUnsupported:
		g.end(VerdictBlock, "merge-queue-unsupported")
		return nil
	default:
		if !validBranch(g.res.Base) {
			g.end(VerdictWait, "queue-state-unverified")
			return nil
		}
		if mode == queueTalos {
			trust, limited, err := g.s.trust(ctx, false)
			if err != nil {
				g.res.RetryAfter = limited
				return err
			}
			g.res.QueueAuthors = trust.logins
		}
		g.res.Queue = mode
		g.end(VerdictEnqueue, "")
		return nil
	}
	// The merge deletes the head branch, so the count is read now.
	if g.req.DraftFlow {
		r, err := g.call(ctx, "pr-ci-runs", g.pr)
		if err != nil {
			return err
		}
		if r.code == 0 && digitsRE.MatchString(r.out) {
			g.res.CIRuns = r.out
		} else {
			g.res.Warnings = append(g.res.Warnings, Warning{Reason: "ci-runs-unrecorded", PR: g.req.PR})
		}
	}
	g.end(VerdictMerge, "")
	return nil
}

const (
	queueOff         = "off"
	queueTalos       = "talos"
	queueProvider    = "provider"
	queueUnsupported = "unsupported"
)

// queueMode is the effective merge.queue on this provider.
func (s *Service) queueMode() string {
	provider := s.cfg.str("vcs.provider")
	github := provider == "" || s.cfg.github()
	switch s.cfg.str("merge.queue") {
	case "off":
		return queueOff
	case "talos":
		return queueTalos
	case "github":
		if github {
			return queueProvider
		}
		return queueUnsupported
	case "native":
		if github || provider == "gitlab" {
			return queueProvider
		}
		return queueTalos
	}
	return queueUnsupported
}

// WriteResult is the outcome of one planned write.
type WriteResult struct {
	Write PlannedWrite
	// Skipped: the write it depends on did not go through.
	Skipped bool
	// Via is mergebase or update-branch for a sync that went through.
	Via string
	Err error
	// A successful update can still leave a conflict. Keep the read verdict
	// separate from Err: the write itself succeeded.
	conflictReason string
	retryAfter     time.Duration
}

// Apply makes a gate's planned writes, in order. A failed one does not stop the
// others. It never merges.
func (s *Service) Apply(ctx context.Context, writes []PlannedWrite) ([]WriteResult, error) {
	base, err := s.base(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return nil, err
	}
	results := make([]WriteResult, 0, len(writes))
	previous := true
	for _, w := range writes {
		res := WriteResult{Write: w}
		switch {
		case w.AfterPrevious && !previous:
			res.Skipped = true
		case w.Kind == WriteSync:
			res.Via, res.Err = s.syncBase(ctx, w.PR, w.Fallback)
			if w.CheckConflict && res.Via == "update-branch" {
				res.conflictReason, res.retryAfter = s.conflictAfterUpdate(ctx, w.PR)
			}
		case w.Verb == "label-pr":
			res.Err = s.locked(ctx, p, w.Stdin, w.Verb, w.Args...).err
		case w.Verb == "comment-pr" || w.Verb == "post-approval" || w.Verb == "rerun-ci" || w.Verb == "draft-pr":
			res.Err = s.do(ctx, w.Stdin, w.Verb, w.Args...).err
		default:
			res.Err = fmt.Errorf("landing: %q is not a gate write", w.Verb)
		}
		previous = !res.Skipped && res.Err == nil
		results = append(results, res)
	}
	return results, nil
}

// After is the answer once the planned writes were applied, in the words of
// v0.29.0's gate: a sync that went through waits for CI at the new head instead
// of a developer round, and a write that the answer depends on can fail it.
// A rate-limited follow-up read also sets RetryAfter on the gate result.
func (r *GateResult) After(results []WriteResult) (Verdict, string) {
	for _, w := range results {
		ok := w.Err == nil && !w.Skipped
		switch {
		case w.Write.Kind == WriteSync && ok:
			switch w.conflictReason {
			case "":
				return VerdictWait, "base-synced"
			case "merge-conflict":
				return VerdictRedispatch, w.conflictReason
			default:
				r.RetryAfter = w.retryAfter
				return VerdictWait, w.conflictReason
			}
		case w.Write.Kind == WriteSync && r.Reason == "base-behind":
			return VerdictWait, "base-check-unverified"
		case w.Write.Verb == "rerun-ci" && !ok:
			return VerdictWait, "rerun-unsupported"
		case w.Write.Verb == "draft-pr" && !ok:
			return VerdictNone, "draft-pr-failed"
		case r.Verdict == VerdictHandoff && !ok:
			return VerdictNone, "handoff-label-failed"
		}
	}
	return r.Verdict, r.Reason
}

// conflictAfterUpdate returns a reason to override the normal wait for CI.
// A CONFLICTING read can lag the update: require a fresh, successful trial
// with actual conflicting paths before spending a developer round.
func (s *Service) conflictAfterUpdate(ctx context.Context, pr int) (string, time.Duration) {
	id := strconv.Itoa(pr)
	mergeable := s.do(ctx, nil, "pr-mergeable", id)
	switch mergeable.code {
	case ExitRateLimited:
		return "rate-limited", retryAfter(mergeable.text())
	case 1:
		trial := s.do(ctx, nil, "conflict-files", id)
		switch {
		case trial.code == ExitRateLimited:
			return "rate-limited", retryAfter(trial.text())
		case trial.code != 0:
			return "conflict-check-unverified", 0
		case strings.TrimSpace(trial.out) != "":
			return "merge-conflict", 0
		}
	}
	return "", 0
}

// syncBase brings a pull request's branch up to date with its base.
func (s *Service) syncBase(ctx context.Context, pr int, fallback bool) (string, error) {
	err := s.opt.Workspace.SyncBase(ctx, pr)
	if err == nil {
		return "mergebase", nil
	}
	if !fallback || ctx.Err() != nil {
		return "", err
	}
	if r := s.do(ctx, nil, "update-branch", strconv.Itoa(pr)); r.err != nil {
		return "", r.err
	}
	return "update-branch", nil
}

// ConflictSummary is the text of the developer's merge-base round for a
// merge-conflict redispatch. findings is QA's output when QA failed on the same
// head, else empty; it goes in as given, so the caller delimits it.
func ConflictSummary(pr int, paths []string, findings string) string {
	do := "resolve the conflicts and push"
	if findings != "" {
		do = "resolve the conflicts, fix what QA reported below and push"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "PR #%d conflicts with the base branch. Merge the base branch into the PR branch, %s.\n", pr, do)
	if len(paths) > 0 {
		b.WriteString("\nConflicting paths:\n")
		for _, p := range paths {
			if p != "" {
				b.WriteString("- " + p + "\n")
			}
		}
	}
	if findings != "" {
		b.WriteString("\n" + findings)
	}
	return b.String()
}
