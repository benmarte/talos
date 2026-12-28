package landing

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TryBase takes the same lock as a landing, without waiting. A nil lock means
// busy. An existing intent is not ours to recover, even for the same PR.
func (s *Service) TryBase(ctx context.Context) (*BaseLock, error) {
	base, err := s.base(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return nil, err
	}
	l, err := acquireLock(ctx, p.baseLock, 0)
	if errors.Is(err, errLockTimeout) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !absent(p.record) {
		l.release()
		return nil, nil
	}
	return &BaseLock{base: base, paths: p, lock: l}, nil
}

// ManualRequest selects one issue. Member never expands to the lead or any
// other issue. Operator is the resolved claim filter, not an assignee to add.
type ManualRequest struct {
	PR, Issue    int
	Heal, Member bool
	Lead         int // when expanding a known batch, require this exact lead
	Handoff      bool
	CIRuns       string
	Details      string
	Operator     string
	Check        func(context.Context) error
	OnDue        func(context.Context, Due) error
}

// ManualResult distinguishes a completed part-of merge from a proven close.
// Members is the provider's open batch, not permission to act on its issues.
type ManualResult struct {
	Post     PostMerge
	Members  []int
	Recorded bool
	Closed   bool
	PartOf   bool
}

// Capture rate limits even in shared helpers that normally turn them into
// warnings. Do not let a later call in this pass retry the failed operation.
type manualClient struct {
	Client
	limited error
}

func (c *manualClient) Do(ctx context.Context, verb string, args []string, body []byte) ([]byte, error) {
	if c.limited != nil {
		return nil, c.limited
	}
	if verb == "pr-checks-required" {
		args = append(slices.Clip(args), "--no-requeue")
	}
	out, err := c.Client.Do(ctx, verb, args, body)
	var status interface{ ExitCode() int }
	if errors.As(err, &status) && status.ExitCode() == ExitRateLimited {
		c.limited = err
	}
	return out, err
}

type manualRun struct {
	ManualRequest
	path   string
	client *manualClient
	lease  *ledger
	line   string
	lead   int
	first  bool
}

// Manual reconciles an externally landed PR, or posts a human handoff. Only
// this issue's receipt is writable. It is never a merge intent and cannot be
// consumed by Recover, which would otherwise widen the scope of a later run.
func (s *Service) Manual(ctx context.Context, lock *BaseLock, req ManualRequest) (res ManualResult, err error) {
	if req.PR <= 0 || req.Issue <= 0 || req.Check == nil || req.Member && !req.Heal || req.Lead < 0 || req.Lead != 0 && !req.Member ||
		req.Handoff && (req.Heal || req.CIRuns != "") || !req.Handoff && req.Details != "" {
		return res, stop("usage")
	}
	if req.CIRuns != "" {
		if _, ok := parseDigits(req.CIRuns); !ok {
			return res, stop("usage")
		}
	}
	if !lock.held() || !absent(lock.paths.record) {
		return res, stop("landing-pending")
	}
	base, err := s.base(ctx)
	if err != nil || base != lock.base || s.cfg.str("vcs.provider") == "file" {
		return res, stop("base-unresolved")
	}
	paths, err := s.paths(ctx, base)
	if err != nil || paths != lock.paths {
		return res, stop("state-unavailable")
	}
	scope, err := s.scope(ctx, base)
	if err != nil {
		return res, stop("scope-unresolved")
	}
	client := &manualClient{Client: s.opt.Client}
	local := *s
	local.opt.Client = client
	if req.OnDue != nil {
		local.opt.OnDue = req.OnDue
	}
	m := &manualRun{ManualRequest: req, client: client, lease: s.ledger(paths), lead: req.Issue}
	b := &bookkeeping{s: &local, lock: lock, manual: m, comments: map[int][]comment{}}
	n := req.Issue
	defer func() {
		res.Post = b.out
		if client.limited != nil {
			err = client.limited
		}
	}()
	if !b.allowed(ctx, n) {
		return res, stop("issue-owner-unverified")
	}
	fresh, ok, err := m.lease.take(ctx, n)
	if err != nil || !ok {
		return res, stop("lease-held")
	}
	defer func() {
		if fresh || !req.Heal && !req.Handoff && b.out.Complete {
			// Never release a replacement grant, even one with the same PID.
			err := m.lease.locked(context.WithoutCancel(ctx), func() error {
				current, err := m.lease.scan(n, time.Now().Unix())
				if err != nil || m.line == "" || current != m.line {
					return errLeaseLedger
				}
				return m.lease.rewrite(n, "")
			})
			if err != nil {
				b.warn("lease-release-failed", n)
			}
		}
	}()
	m.line, err = m.lease.scan(n, time.Now().Unix())
	if err != nil || m.line == "" || !m.lease.own(m.line) && m.line != m.lease.sessionClaims[n] {
		return res, stop("lease-held")
	}
	state, lead := b.manualIssue(ctx, n)
	if state == issueUnknown || state == issueReady || req.Handoff && state != issueOpen {
		return res, stop("issue-state-unverified")
	}
	if req.Member != (lead != 0) || req.Lead != 0 && req.Lead != lead {
		return res, stop("batch-members-unreadable")
	}
	if req.Member {
		m.lead = lead
	}
	head, err := b.manualPR(ctx)
	if err != nil {
		return res, err
	}
	if !req.Handoff {
		if err := local.verify(ctx, req.PR, "", base, head); err != nil {
			return res, stop("merge-unverified")
		}
		batch, ok := local.batch(ctx, m.lead)
		if !ok || req.Member && !slices.Contains(batch[1:], n) {
			return res, stop("batch-members-unreadable")
		}
		if !req.Member {
			res.Members = batch[1:]
		}
	}
	b.who, _, _ = local.trust(ctx, true)
	if b.who.on && len(b.who.logins) == 0 {
		return res, stop("trust-unverified")
	}
	b.rec = &Record{Scope: scope, PR: req.PR, Lead: n, Head: head, CIRuns: req.CIRuns, Issues: []int{n}}
	if req.Handoff {
		return res, b.handoff(ctx)
	}
	if !b.receipt(ctx, "post-merge") {
		return res, stop("landing-write-failed")
	}
	started := b.rec.Has(n, StepCloses) || b.rec.Has(n, StepPartOf)
	if !b.prepare(ctx, n) || b.rec.Has(n, StepRequeued) {
		return res, stop("closing-unverified")
	}
	res.Recorded = started || b.rec.Has(n, StepSilent)
	m.first = !res.Recorded
	res.PartOf = b.rec.Has(n, StepPartOf)
	if !res.Recorded && !req.Heal && !b.rec.Has(n, StepSiblings) {
		if !b.mark(n, StepSiblings) {
			return res, stop("landing-write-failed")
		}
		b.siblings(ctx)
	}
	if !b.allowed(ctx, n) {
		return res, stop("issue-owner-unverified")
	}
	// Asked again by hand, the checkout is what may have moved since.
	if (!b.rec.Has(n, StepRemoved) || !req.Heal) && !b.checkout(ctx, n) {
		return res, stop("checkout-return-failed")
	}
	b.complete(ctx, n)
	res.Closed = !res.PartOf && b.rec.Has(n, StepClosed) && !b.rec.Has(n, StepRequeued)
	b.out.Complete = b.rec.Has(n, StepRemoved) && (res.PartOf || res.Closed)
	if !b.out.Complete {
		return res, stop("post-merge-failed")
	}
	return res, nil
}

// allowed checks the grant again after potentially slow provider or git reads.
func (b *bookkeeping) allowed(ctx context.Context, n int) bool {
	m := b.manual
	if !b.lock.held() || !absent(b.lock.paths.record) || m.Check(ctx) != nil || m.client.limited != nil {
		return false
	}
	if m.Operator != "" {
		r := b.s.do(ctx, nil, "issue-assignees", strconv.Itoa(n))
		owned := false
		for login := range strings.SplitSeq(r.out, "\n") {
			owned = owned || strings.EqualFold(login, m.Operator)
		}
		if r.code != 0 || !owned {
			return false
		}
	}
	if n == m.Issue && m.line != "" {
		line, err := m.lease.scan(n, time.Now().Unix())
		return err == nil && line == m.line
	}
	return true
}

var batchLine = regexp.MustCompile(`(?m)^[ \t]*Batched into:[ \t]*#([1-9][0-9]*)(?:[^0-9]|$)`)

// Re-read the actual issue, including closed ones which have disappeared from
// list-issues. Never infer closure from an incomplete provider projection.
func (b *bookkeeping) manualIssue(ctx context.Context, n int) (issueState, int) {
	id := strconv.Itoa(n)
	r := b.s.do(ctx, nil, "view-issue", id)
	o, ok := jsonObject([]byte(r.out))
	if r.code != 0 || !ok || o["pull_request"] != nil || o["number"] != nil && string(o["number"]) != id {
		return issueUnknown, 0
	}
	labels, ok := labelNames(o, true)
	if !ok || has(labels, labelBlocked) || has(labels, labelNeedsOwner) {
		return issueUnknown, 0
	}
	state, _ := jsonString(o["state"])
	provider := b.s.cfg.str("vcs.provider")
	status := issueOpen
	if state == "closed" || provider == "azure" && (strings.EqualFold(state, "closed") || strings.EqualFold(state, "done")) {
		status = issueClosed
	} else if !openState(provider, state) {
		return issueUnknown, 0
	} else if has(labels, labelReady) {
		return issueReady, 0
	}
	body, readable := jsonString(o["body"])
	var lead int
	for _, label := range labels {
		if strings.HasPrefix(label, "epic:") {
			if !readable {
				return issueUnknown, 0
			}
			matches := batchLine.FindAllStringSubmatch(body, 2)
			if len(matches) > 0 {
				lead, _ = strconv.Atoi(matches[0][1])
				if len(matches) != 1 || lead <= 0 || lead == n {
					return issueUnknown, 0
				}
			}
			break
		}
	}
	return status, lead
}

// part-of is also the provider's answer for a completely unrelated issue.
// Require a matching branch or a positive closing link to the lead, and never
// adopt another issue's pipeline branch as our own.
func (b *bookkeeping) manualPR(ctx context.Context) (string, error) {
	m := b.manual
	pr, lead := strconv.Itoa(m.PR), strconv.Itoa(m.lead)
	r := b.s.do(ctx, nil, "view-pr", pr)
	o, ok := jsonObject([]byte(r.out))
	id := o["number"]
	branch, _ := jsonString(o["headRefName"])
	if b.s.cfg.str("vcs.provider") == "azure" {
		id = o["pullRequestId"]
		branch, _ = jsonString(o["sourceRefName"])
		branch = strings.TrimPrefix(branch, "refs/heads/")
	}
	if r.code != 0 || !ok || string(id) != pr || prBase(o) != b.lock.base || !validBranch(branch) {
		return "", stop("merge-unverified")
	}
	if match := issueBranchRE.FindStringSubmatch(branch); match != nil {
		if match[1] != lead {
			return "", stop("closing-unverified")
		}
	} else if r := b.s.do(ctx, nil, "pr-closes-issue", pr, lead); r.code != 0 || r.out != "closes" {
		return "", stop("closing-unverified")
	}
	want := "merged"
	if m.Handoff {
		want = "open"
	}
	if r := b.s.do(ctx, nil, "pr-state", pr); r.code != 0 || r.out != want {
		return "", stop("merge-unverified")
	}
	r = b.s.do(ctx, nil, "pr-head", pr)
	if head, _ := jsonString(o["headRefOid"]); r.code != 0 || !ValidHead(r.out) || head != "" && head != r.out {
		return "", stop("head-unresolved")
	}
	return r.out, nil
}

// A separate per-issue receipt retains reservations across invocations, even
// when a write lost its acknowledgement. Reuse the checked, synced record I/O
// but never the name or lifecycle of a pending landing.
func (b *bookkeeping) receipt(ctx context.Context, kind string) bool {
	r := b.rec
	if !b.allowed(ctx, r.Lead) {
		return false
	}
	name := fmt.Sprintf("%s-%s-%d-%d", kind, r.Scope, r.PR, r.Lead)
	if b.manual.Handoff {
		name += "-" + r.Head
	}
	path := filepath.Join(filepath.Dir(b.lock.paths.record), name)
	b.manual.path = path
	if absent(path) {
		return beginRecord(path, b.lock.lock, r) == nil
	}
	prior, err := readRecord(path)
	if err != nil {
		return false
	}
	r.CIRuns = prior.CIRuns
	if prior.key() != r.key() {
		return false
	}
	b.rec = prior
	return true
}

func (b *bookkeeping) handoff(ctx context.Context) error {
	m := b.manual
	if b.s.cfg.str("comments.header") == "" {
		return stop("handoff-unverified")
	}
	// Read the real gate but do not apply its writes. A just-applied approved
	// label makes the gate wait for the human, not request a second label.
	gate, err := b.s.Gate(ctx, GateRequest{PR: m.PR, Issue: m.Issue, Head: b.rec.Head})
	if err != nil || gate.Base != b.lock.base || gate.Verdict != VerdictHandoff &&
		!(gate.Verdict == VerdictWait && gate.Reason == "awaiting-human-merge") {
		return stop("handoff-unverified")
	}
	marker := fmt.Sprintf("<!-- talos:handoff issue=%d head=%s -->", m.Issue, b.rec.Head)
	pr := strconv.Itoa(m.PR)
	r := b.s.do(ctx, nil, "read-comments", pr)
	thread, ok := parseComments(r.out)
	if r.code != 0 || !ok {
		return stop("comments-unreadable")
	}
	for _, c := range thread {
		if b.who.on && c.login == "" && strings.Contains(c.body, marker) {
			return stop("comments-unreadable")
		}
	}
	if b.who.count(thread, marker) != 0 {
		return nil
	}
	body := b.s.orchestratorComment("approved", m.Issue, m.PR, "APPROVED", "all stages passed — needs a human merge", m.Details)
	if body == "" {
		return stop("comment-failed")
	}
	if head, err := b.manualPR(ctx); err != nil || head != b.rec.Head {
		return stop("handoff-unverified")
	}
	if state, lead := b.manualIssue(ctx, m.Issue); state != issueOpen || lead != 0 {
		return stop("issue-state-unverified")
	}
	if !b.receipt(ctx, "handoff") {
		return stop("handoff-unverified")
	}
	if b.rec.Has(m.Issue, StepNotice) {
		return stop("handoff-unconfirmed") // reserved before, and never seen since
	}
	if !b.mark(m.Issue, StepNotice) {
		return stop("handoff-unverified")
	}
	if r := b.s.do(ctx, []byte(body+"\n"+marker+"\n"), "comment-pr", pr, "--body-file", "-"); r.code != 0 {
		b.warn("comment-failed", m.Issue)
	}
	b.hand(ctx, Due{Kind: DueNotice, Issue: m.Issue, PR: m.PR, Event: "orchestrator", Subject: "#" + strconv.Itoa(m.Issue),
		Message: "all stages passed — PR #" + pr + " needs a human merge"})
	return nil
}
