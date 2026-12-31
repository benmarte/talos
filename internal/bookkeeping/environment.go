package bookkeeping

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
)

// A positive classification, never a guess from words in the evidence.
func environmentQA(message []byte) bool {
	for line := range strings.SplitSeq(string(message), "\n") {
		if strip(line) != "" {
			reason, ok := strings.CutPrefix(line, "FAIL: environment: ")
			return ok && strip(reason) != ""
		}
	}
	return false
}

var contraryQA = regexp.MustCompile(`(?m)^[ \t]*(?:AC[0-9]+[ \t]+FAIL\b|red-unusable\b|(?:qa-run: verdict )?(?:BLOCKED\b|FAIL\b)|--- FAIL:)`)

func retryableQA(run *StageRun, o *Outcome) bool {
	if run.Role != "qa" || o.Verdict != "FAIL" || run.CIRed || run.QARunFailed || !environmentQA(o.Message) {
		return false
	}
	_, details, _ := strings.Cut(strings.TrimLeft(string(o.Message), asciiSpace), "\n")
	return !contraryQA.Match(run.QARun) && !contraryQA.MatchString(details)
}

func noCodeChange(message []byte) bool {
	switch strip(openingLine(string(message))) {
	case "DONE: no code change", "done, no code change", "done, no code change, no push":
		return true
	}
	return false
}

// A developer's assertion is not evidence of what is open. Read the trusted
// judgments again and require terminal green checks on the unchanged head.
func (c *call) environmentFix(ctx context.Context, run *StageRun) (bool, error) {
	if !c.k.commentsOn() || !sha40.MatchString(run.HeadBefore) {
		return false, nil
	}
	t, err := c.trusted(ctx)
	if err != nil || !t.on {
		return false, err
	}
	thread, err := c.ask(ctx, "read-comments", num(run.PR))
	if err != nil || !thread.ok() {
		return false, err
	}
	list, ok := decodeComments(thread.out)
	if !ok || !openEnvironmentQA(list, t, c.k.cfg("comments.header"), run.HeadBefore) {
		return false, nil
	}
	checks, err := c.ask(ctx, "pr-checks-required", num(run.PR), "--no-requeue")
	if err != nil || !checks.ok() {
		return false, err
	}
	head, err := c.head(ctx, run.PR, true)
	return head == run.HeadBefore, err
}

func openReviewFindings(list []comment, t trust, header string) bool {
	seen := make(map[string]bool)
	for i := len(list) - 1; i >= 0; i-- {
		m := list[i]
		if !t.allows(m) {
			continue
		}
		role := findingRole(m.body, header)
		if !contains(reviewRoles, role) || seen[role] {
			continue
		}
		if findingLine.MatchString(m.body) {
			return true
		}
		if mark := approvalMark.FindStringSubmatch(lastLine(m.body)); mark != nil && mark[1] == role {
			seen[role] = true
		}
	}
	return false
}

func openEnvironmentQA(list []comment, t trust, header, head string) bool {
	if !t.on || openReviewFindings(list, t, header) {
		return false
	}
	g, err := readGate(list, t, header)
	if err != nil {
		return false
	}
	for i := len(list) - 1; i >= 0; i-- {
		m := list[i]
		if !t.allows(m) {
			continue
		}
		mark := lastLine(m.body)
		if !qaVerdictMark.MatchString(mark) && findingRole(m.body, header) != "qa" {
			continue
		}
		if !g.allows(i, "qa") || !qaFailMark.MatchString(mark) || !strings.HasPrefix(mark, "<!-- talos:qa-verdict sha="+head+" ") || findingRole(m.body, header) != "qa" {
			return false
		}
		// post-verdict renders a summary, then the original QA message.
		_, rest, _ := strings.Cut(m.body, "\n")
		verdict, details, _ := strings.Cut(lstrip(rest), "\n")
		if !qaFailed.MatchString(verdict) || !environmentQA([]byte(details)) {
			return false
		}
		_, evidence, _ := strings.Cut(lstrip(details), "\n")
		return !contraryQA.MatchString(evidence)
	}
	return false
}

// Done releases the lease. Plan here, but only consume the shared retry and
// retire stale labels once the foreground owns the issue again.
func (c *call) retryQA(ctx context.Context, issue, pr int, head, source string) (Step, error) {
	r := &Round{Issue: issue, PR: pr, Head: head, RetrySource: source}
	if _, _, err := c.retryAvailable(ctx, r); err != nil {
		return Step{}, err
	}
	return Step{Kind: StepRetryQA, Round: r}, nil
}

// One file per PR and head: force-pushing A -> B -> A does not grant A a
// second retry. Admission and launch are separate durable transitions.
type qaRetryState struct {
	path   string
	issue  int
	source string
	used   bool
}

func (k *Keeper) qaRetryState(pr int, head string) (qaRetryState, error) {
	var state qaRetryState
	unreadable := stop("state-unavailable pr=" + num(pr) + " detail=qa-retry-unreadable")
	if !sha40.MatchString(head) {
		return state, unreadable
	}
	path, ok := k.stateFile("talos-qa-retry."+head, pr)
	if !ok {
		return state, unreadable
	}
	state.path = path
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return state, unreadable
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return state, unreadable
	}
	if string(data) == "dispatched\n" {
		state.used = true
		return state, nil
	}
	fields := strings.Fields(string(data))
	if len(fields) != 3 || fields[0] != "pending" || positive(fields[1]) == 0 ||
		(fields[2] != "owner" && fields[2] != "qa" && fields[2] != "developer") {
		return state, unreadable
	}
	state.issue, state.source = positive(fields[1]), fields[2]
	return state, nil
}

func (c *call) retryAvailable(ctx context.Context, r *Round) (string, bool, error) {
	head, err := c.head(ctx, r.PR, true)
	if err != nil {
		return "", false, err
	}
	if head != r.Head {
		return "", false, failed("qa", "head-moved")
	}
	state, err := c.k.qaRetryState(r.PR, head)
	if err != nil {
		return "", false, err
	}
	if state.used {
		c.blockLabels(ctx, r.Issue, r.PR)
		return "", false, end("reason=qa-environment-retry-exhausted issue=" + num(r.Issue) + " pr=" + num(r.PR) + " head=" + head + " count=1 max=1 source=" + r.RetrySource)
	}
	if state.source != "" && (state.issue != r.Issue || state.source != r.RetrySource) {
		return "", false, stop("qa-retry-pending-mismatch pr=" + num(r.PR))
	}
	return state.path, state.source != "", nil
}

// PendingRetryQA reconnects ordinary QA routing after an admission wait.
// An owner retry must instead re-enter through the trusted reply and hold.
func (k *Keeper) PendingRetryQA(issue, pr int, head string) (*Round, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	state, err := k.qaRetryState(pr, head)
	if err != nil || state.source == "" {
		return nil, err
	}
	if state.issue != issue || state.source == "owner" {
		return nil, errors.New("QA retry requires its original issue and authorization")
	}
	return &Round{Issue: issue, PR: pr, Head: head, RetrySource: state.source, Leased: true}, nil
}

// DispatchRetryQA consumes only the admission that reached runner launch.
// The caller holds the lease and has pinned the request to the live head.
func (k *Keeper) DispatchRetryQA(ctx context.Context, r *Round) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	path, pending, err := k.runCall(r.Issue).retryAvailable(ctx, r)
	if err != nil {
		return err
	}
	if !pending {
		return errors.New("QA retry has no admission")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return k.writeState(path, "talos-qa-retry.*", []byte("dispatched\n"))
}

// The merge gate recovers a lost label. Unless a newer verdict supersedes
// it, merely removing qa:pass cannot retire an old approval.
func (c *call) excludeLostQA(ctx context.Context, pr int, head string) error {
	t, err := c.trusted(ctx)
	if err != nil {
		return err
	}
	thread, err := c.ask(ctx, "read-comments", num(pr))
	if err != nil {
		return err
	}
	list, ok := decodeComments(thread.out)
	if !thread.ok() || !ok {
		return stop("state-unavailable detail=qa-retry-comments")
	}
	g, err := readGate(list, t, c.k.cfg("comments.header"))
	if err != nil {
		return stop("state-unavailable detail=qa-retry-generation")
	}
	for i, m := range list {
		if t.allows(m) && lastLine(m.body) == "<!-- talos:approval sha="+head+" role=qa -->" && g.allows(i, "qa") {
			return stop("qa-retry-approval-recoverable pr=" + num(pr))
		}
	}
	return nil
}

func (c *call) completeOwnerQA(ctx context.Context, d Done) error {
	head, err := c.head(ctx, d.PR, true)
	if err != nil {
		return err
	}
	if head != d.ownerRetryHead {
		return failed("qa", "head-moved")
	}
	if d.Verdict == "FAIL" {
		if err := c.excludeLostQA(ctx, d.PR, head); err != nil {
			return err
		}
	} else {
		fresh, err := c.approvalFresh(ctx, "qa", d.PR)
		if err != nil {
			return err
		}
		if !fresh {
			return stop("qa-retry-approval-unproven pr=" + num(d.PR))
		}
	}
	return c.finishOwnerRetryQA(ctx, d.Issue, d.PR)
}

// StartRetryQA admits the retry under the issue lease. Removing qa:pass
// before unblocking keeps even an interrupted redispatch from using it.
func (k *Keeper) StartRetryQA(ctx context.Context, r *Round) Step {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.runCall(r.Issue)
	return c.step(Step{}, c.startRetryQA(ctx, r))
}

func (c *call) startRetryQA(ctx context.Context, r *Round) error {
	path, pending, err := c.retryAvailable(ctx, r)
	if err != nil {
		return err
	}
	if c.k.cfg("roles.qa") == "false" {
		return stop("qa-disabled")
	}
	flow, err := c.active(ctx, 0, nil, false)
	if err != nil {
		return err
	}
	if contains(flow.Conditional, "qa") {
		active, err := c.active(ctx, r.PR, nil, false)
		if err != nil {
			return err
		}
		if !contains(active.Active, "qa") {
			return stop("qa-inactive")
		}
	}
	if r.RetrySource != "owner" {
		if err := c.excludeLostQA(ctx, r.PR, r.Head); err != nil {
			c.blockLabels(ctx, r.Issue, r.PR)
			return err
		}
	}
	if c.k.env.Mapping != nil {
		ok, err := c.k.env.Mapping(ctx, r.PR, r.Issue)
		if err != nil || !ok {
			return stop("state-unavailable detail=qa-retry-mapping")
		}
	}
	g := c.k.gate(ctx, GateAsk{Issue: r.Issue, PR: r.PR, Stage: "qa", Head: r.Head, Fresh: true,
		retryPath: path, retrySource: r.RetrySource, retryPending: pending})
	c.held = append(c.held, g.Held...)
	c.relay(g.Warnings)
	switch g.Verdict {
	case "redispatch":
		c.k.dropAttemptKey(r.PR)
	case "block":
		return end("verdict=block reason=" + g.Value("reason") + " issue=" + num(r.Issue) + " pr=" + num(r.PR))
	case "wait":
		return end("action=wait reason=" + g.Value("reason") + " retry_after_s=" + g.Value("retry_after_s"))
	default:
		if g.Stop != "" {
			return endWith(g.Stop, g.Exit)
		}
		return stop("state-unavailable")
	}
	c.warn("qa-environment-retry", "issue="+num(r.Issue), "pr="+num(r.PR), "head="+r.Head, "count=1", "max=1", "source="+r.RetrySource)
	return nil
}
