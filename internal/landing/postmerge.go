package landing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file finishes a confirmed merge: comments, closes, labels, board moves,
// checkouts and notices, each recorded so that a second run neither repeats nor
// skips it.

// Warning is one item that did not go through: `warn reason=<Reason> ...`.
type Warning struct {
	Reason string
	Issue  int
	PR     int
	Detail string
}

func (w Warning) String() string {
	var b strings.Builder
	b.WriteString("warn reason=" + w.Reason)
	if w.PR > 0 {
		b.WriteString(" pr=" + strconv.Itoa(w.PR))
	}
	if w.Issue > 0 {
		b.WriteString(" issue=" + strconv.Itoa(w.Issue))
	}
	if w.Detail != "" {
		b.WriteString(" " + w.Detail)
	}
	return b.String()
}

// holds reports a warning that keeps the landing pending. Display and
// notification failures alone must not hold it up.
func (w Warning) holds() bool {
	switch w.Reason {
	case "trust-unverified", "comments-unreadable", "comment-failed", "close-failed", "landing-retry",
		"closing-unverified", "issue-state-unverified", "worktree-remove-failed",
		"batch-members-unreadable", "landing-write-failed":
		return true
	}
	return false
}

// CheckoutState is the state line of `pipeline-worktree.sh to-base`.
type CheckoutState string

const (
	CheckoutReturned CheckoutState = "returned"
	CheckoutSynced   CheckoutState = "synced"
	CheckoutKept     CheckoutState = "kept"
	CheckoutFailed   CheckoutState = "failed"
)

// Checkout is where one issue's checkout was left.
type Checkout struct {
	Issue int
	State CheckoutState
	// Reason explains a failed return: dirty, switch-failed or pull-failed.
	Reason string
	// KeptBranch says that the issue's branch was not deleted, because it is in
	// use or its tip is not the merged head.
	KeptBranch bool
}

// DueKind names an action the caller has to deliver.
type DueKind string

const (
	DueNotice        DueKind = "notice"
	DueMergedNotice  DueKind = "merged-notice"
	DueClosedNotice  DueKind = "closed-notice"
	DueMergedEvent   DueKind = "merged-event"
	DueClosedEvent   DueKind = "closed-event"
	DueSpend         DueKind = "spend"
	DueSiblingNotice DueKind = "sibling-notice"
	DueBlockedNotice DueKind = "blocked-notice"
)

// Due is an action that v0.29.0 made through pipeline-notify.sh,
// pipeline-hooks.sh or pipeline-events.sh. This package runs none of them. The
// step of a landing's action is recorded before the action is handed out, so a
// crash can lose one but never repeats it.
type Due struct {
	Kind  DueKind
	Issue int
	PR    int
	// Event is the first argument of the notice or event: orchestrator, merged,
	// issue-closed, info or blocked.
	Event string
	// Role is the stage role of an event.
	Role string
	// Subject and Message are a notice's text. An event has its summary in
	// Message.
	Subject string
	Message string
	// CIRuns is the --ci-runs value of the merged event, empty when unknown.
	CIRuns string
	// UserHook says that delivering the action in full runs the repository's
	// hooks.post_stage command.
	UserHook bool
	// Handled says that Options.OnDue took the action without an error.
	Handled bool
}

// Sibling is another open pull request looked at after the merge. Action is
// clean, unverified, mergebase, update-branch or developer.
type Sibling struct {
	PR     int
	Action string
}

// PostMerge reports the bookkeeping of one confirmed merge.
type PostMerge struct {
	// Complete says that everything required went through and the record is gone.
	Complete  bool
	Checkouts []Checkout
	// Requeued lists issues that were queued or reopened since, and left alone.
	Requeued  []int
	SavedWork []string
	Siblings  []Sibling
	Due       []Due
	Warnings  []Warning
}

// settled is the rule for dropping the only recovery record: one good checkout
// per issue, and no warning about a required step.
func (p *PostMerge) settled(issues int) bool {
	if len(p.Checkouts) != issues {
		return false
	}
	for _, c := range p.Checkouts {
		if c.State != CheckoutReturned && c.State != CheckoutSynced && c.State != CheckoutKept {
			return false
		}
	}
	for _, w := range p.Warnings {
		if w.holds() {
			return false
		}
	}
	return true
}

// ── comments and trust ──────────────────────────────────────────────────────

type comment struct {
	login string
	body  string
}

// parseComments reads a read-comments answer. An object without a comment list
// is not an empty thread.
func parseComments(out string) ([]comment, bool) {
	o, ok := jsonObject([]byte(out))
	if !ok {
		return nil, false
	}
	items, ok := jsonArray(o["comments"])
	if !ok {
		return nil, false
	}
	list := make([]comment, 0, len(items))
	for _, item := range items {
		c, ok := jsonObject(item)
		if !ok {
			return nil, false
		}
		body, ok := jsonString(c["body"])
		if !ok {
			return nil, false
		}
		var login string
		if author, ok := jsonObject(c["author"]); ok {
			login, _ = jsonString(author["login"])
		}
		list = append(list, comment{login: login, body: body})
	}
	return list, true
}

// trustSet says whose markers count.
type trustSet struct {
	on     bool
	logins []string
}

func (t trustSet) trusts(login string) bool { return !t.on || login != "" && has(t.logins, login) }

func (t trustSet) count(comments []comment, marker string) int {
	n := 0
	for _, c := range comments {
		if strings.Contains(c.body, marker) && t.trusts(c.login) {
			n++
		}
	}
	return n
}

// trust resolves who may author a counted marker: markers.trusted_authors and
// the authenticated login, unless markers.verify_authors is false. soft is the
// rule after a merge: with nobody to trust, no marker counts. Otherwise an
// identity that is merely unknown counts every marker, and one that was refused
// stops.
func (s *Service) trust(ctx context.Context, soft bool) (trustSet, time.Duration, error) {
	if s.cfg.str("markers.verify_authors") == "false" {
		return trustSet{}, 0, nil
	}
	var t trustSet
	for _, login := range strings.Split(s.cfg.str("markers.trusted_authors"), "\n") {
		if login != "" {
			t.logins = append(t.logins, login)
		}
	}
	r := s.do(ctx, nil, "current-user")
	switch {
	case r.code == ExitRateLimited && !soft:
		return t, retryAfter(r.text()), errLimited
	case r.code == 0 && strings.TrimSpace(r.out) != "":
		t.logins = append(t.logins, r.out)
	case r.code == 0 || r.code == 1:
		t.on = soft
	default:
		t.on = true
	}
	if len(t.logins) > 0 {
		t.on = true
		return t, 0, nil
	}
	if t.on && !soft {
		return t, 0, stop("trust-unverified")
	}
	return t, 0, nil
}

func (s *Service) issueComments(ctx context.Context, issue int) reply {
	args := []string{strconv.Itoa(issue)}
	// GitLab and Azure number issues apart from pull requests.
	switch s.cfg.str("vcs.provider") {
	case "gitlab", "azure":
		args = append(args, "--work-item")
	}
	return s.do(ctx, nil, "read-comments", args...)
}

// ── the run ─────────────────────────────────────────────────────────────────

type issueState int

const (
	issueUnknown issueState = iota
	issueOpen
	issueReady
	issueClosed
)

type bookkeeping struct {
	s    *Service
	lock *BaseLock
	rec  *Record
	who  trustSet
	out  PostMerge
	// A manual run holds the base lock but writes only its own receipt.
	manual *manualRun
	// open is the open-issue list of the comment phase, nil until it is read.
	open map[int][]string
	// comments keeps each issue's thread for its design line.
	comments map[int][]comment
}

// postMerge runs the bookkeeping of a landing the provider confirmed. The
// caller holds the base lock.
func (s *Service) postMerge(ctx context.Context, lock *BaseLock, rec *Record) PostMerge {
	b := &bookkeeping{s: s, lock: lock, rec: rec, comments: map[int][]comment{}}
	b.run(ctx)
	return b.out
}

func (b *bookkeeping) run(ctx context.Context) {
	// Take the record over, and only for the repository it was written for.
	scope, err := b.s.scope(ctx, b.lock.base)
	if err != nil || scope != b.rec.Scope || saveRecord(b.lock.paths.record, b.lock.lock, b.rec, b.rec.Steps) != nil {
		b.warn("landing-write-failed", b.rec.Lead)
		return
	}
	lead := b.rec.Lead
	ready := true
	b.who, _, _ = b.s.trust(ctx, true)
	if b.who.on && len(b.who.logins) == 0 {
		b.warn("trust-unverified", lead)
		ready = false
	}
	// Phase one is a barrier across the recorded batch: no close, board move,
	// sync, worktree removal or notice before every required comment is there.
	for _, n := range b.rec.Issues {
		if ready {
			ready = b.prepare(ctx, n)
		}
	}
	if ready && !b.rec.Has(lead, StepRequeued) && !b.rec.Has(lead, StepSiblings) {
		if b.mark(lead, StepSiblings) {
			b.siblings(ctx)
		} else {
			ready = false
		}
	}
	for _, n := range b.rec.Issues {
		if b.rec.Has(n, StepRequeued) {
			b.out.Requeued = append(b.out.Requeued, n)
			b.out.Checkouts = append(b.out.Checkouts, Checkout{Issue: n, State: CheckoutKept})
			continue
		}
		// The checkout is returned even when the barrier did not open.
		if b.checkout(ctx, n) && ready {
			b.complete(ctx, n)
		}
	}
}

func (b *bookkeeping) warn(reason string, issue int) {
	b.out.Warnings = append(b.out.Warnings, Warning{Reason: reason, Issue: issue})
}

// mark records a step, durably, before the caller goes on.
func (b *bookkeeping) mark(issue int, step Step) bool {
	if b.rec.Has(issue, step) {
		return true
	}
	steps := b.rec.Steps + "," + strconv.Itoa(issue) + "." + string(step)
	path := b.lock.paths.record
	if b.manual != nil {
		if !absent(path) {
			b.warn("landing-write-failed", issue)
			return false
		}
		path = b.manual.path
	}
	if saveRecord(path, b.lock.lock, b.rec, steps) != nil {
		b.warn("landing-write-failed", issue)
		return false
	}
	return true
}

// state reads an issue. Only GitHub's complete open list proves closure by
// absence, and an unreadable label set never proves that an open issue has not
// been queued again.
func (b *bookkeeping) state(ctx context.Context, issue int, fresh bool) issueState {
	if m := b.manual; m != nil {
		state, lead := b.manualIssue(ctx, issue)
		if m.Member && lead != m.lead || !m.Member && lead != 0 || !b.allowed(ctx, issue) {
			return issueUnknown
		}
		return state
	}
	var labels []string
	if b.s.cfg.github() {
		if fresh {
			b.open = nil
		}
		if b.open == nil {
			r := b.s.do(ctx, nil, "list-issues")
			if r.code != 0 {
				return issueUnknown
			}
			b.open = openIssues(r.out)
		}
		if b.open == nil {
			return issueUnknown
		}
		found, ok := b.open[issue]
		if !ok {
			return issueClosed
		}
		if found == nil {
			return issueUnknown
		}
		labels = found
	} else {
		r := b.s.do(ctx, nil, "view-issue", strconv.Itoa(issue))
		o, ok := jsonObject([]byte(r.out))
		if r.code != 0 || !ok {
			return issueUnknown
		}
		if labels, ok = labelNames(o, true); !ok {
			return issueUnknown
		}
	}
	if has(labels, labelReady) {
		return issueReady
	}
	return issueOpen
}

// openIssues maps each open issue to its labels. nil means that the list is no
// list of issues; a nil label set means that this issue cannot be judged.
func openIssues(out string) map[int][]string {
	items, ok := jsonArray([]byte(out))
	if !ok {
		return nil
	}
	open := make(map[int][]string, len(items))
	for _, item := range items {
		o, ok := jsonObject(item)
		if !ok {
			return nil
		}
		n, err := strconv.Atoi(string(o["number"]))
		if err != nil || n <= 0 {
			return nil
		}
		labels, ok := labelNames(o, true)
		if _, twice := open[n]; twice || !ok {
			labels = nil
		}
		open[n] = labels
	}
	return open
}

// reopened reports an issue somebody wants worked on again: queued, or, where a
// reopen can be told, open after a recorded close.
func (b *bookkeeping) reopened(issue int, state issueState) bool {
	return state == issueReady || state == issueOpen && (b.manual != nil || b.s.cfg.github()) && b.rec.Has(issue, StepClosed)
}

func (b *bookkeeping) prepare(ctx context.Context, n int) bool {
	if b.rec.Has(n, StepRequeued) {
		return true
	}
	state := b.state(ctx, n, false)
	if state == issueUnknown {
		b.warn("issue-state-unverified", n)
		return false
	}
	if b.reopened(n, state) {
		return b.requeue(ctx, n)
	}
	if state == issueClosed && !b.mark(n, StepClosed) {
		return false
	}
	pr := strconv.Itoa(b.rec.PR)
	// The recorded batch already links this PR to the issue. A manual
	// reconciliation must still prove that link, even for a closed issue.
	var mode Step
	if state == issueClosed && b.manual == nil {
		mode = StepCloses
		// A later closure changes the board destination, not the role of
		// a PR whose part-of comment was already recorded.
		if b.rec.Has(n, StepPartOf) {
			mode = StepPartOf
		}
	} else {
		r := b.s.do(ctx, nil, "pr-closes-issue", pr, strconv.Itoa(n))
		if r.code == 0 && (r.out == "closes" || r.out == "part-of") {
			mode = Step(r.out)
		}
	}
	started := b.rec.Has(n, StepCloses) || b.rec.Has(n, StepPartOf)
	// A member must be explicitly closed by this PR. The provider also
	// answers part-of for issues it does not mention at all.
	unlinked := b.manual != nil && mode == StepPartOf && (b.manual.Member || state == issueClosed)
	if mode == "" || started && !b.rec.Has(n, mode) || unlinked {
		b.out.Warnings = append(b.out.Warnings, Warning{Reason: "closing-unverified", Issue: n, PR: b.rec.PR})
		return false
	}
	marker := "<!-- talos:issue-closed pr=" + pr + " -->"
	if mode == StepPartOf {
		marker = "<!-- talos:part-of pr=" + pr + " -->"
	}
	r := b.s.issueComments(ctx, n)
	thread, ok := parseComments(r.out)
	if r.code == 0 && ok && b.who.on {
		for _, c := range thread {
			// A marker nobody can be named for is neither ours nor a stranger's.
			if c.login == "" && strings.Contains(c.body, marker) {
				ok = false
			}
		}
	}
	if r.code != 0 || !ok {
		b.warn("comments-unreadable", n)
		return false
	}
	b.comments[n] = thread
	if b.rec.Has(n, mode) {
		// A manual receipt reserves the comment before sending. Recover only
		// from the provider's trusted marker, never by resending it.
		if b.manual != nil && b.who.count(thread, marker) == 0 {
			b.warn("comment-failed", n)
			return false
		}
		return true
	}
	if b.who.count(thread, marker) > 0 {
		// A lost comment response cannot be told from a previous send.
		if !b.mark(n, StepSilent) {
			return false
		}
	} else if b.s.cfg.str("comments.header") != "" {
		if b.manual != nil && (!b.allowed(ctx, n) || !b.mark(n, mode)) {
			return false
		}
		if !b.comment(ctx, n, mode, marker) {
			b.warn("comment-failed", n)
			return false
		}
	} else if b.manual != nil {
		b.warn("comment-failed", n)
		return false
	}
	return b.mark(n, mode)
}

func (b *bookkeeping) comment(ctx context.Context, n int, mode Step, marker string) bool {
	args := []string{strconv.Itoa(n), "--body-file", "-"}
	var body string
	if mode == StepCloses {
		body = b.s.closedComment(n, b.rec.PR)
		if body == "" {
			return false
		}
		args = append(args, "--allow-closed")
	} else {
		body = fmt.Sprintf("PR #%d merged (part of #%d)", b.rec.PR, n)
	}
	return b.s.do(ctx, []byte(body+"\n"+marker+"\n"), "comment-issue", args...).code == 0
}

// optional reserves a best-effort board or label write before attempting it, so
// a lost response consumes one of three tries. Required reads, comments and
// closes never expire.
func (b *bookkeeping) optional(ctx context.Context, n int, step Step, board string) bool {
	if b.rec.Has(n, step) || b.rec.Has(n, step+"-last") {
		return true
	}
	try := Step("-first")
	// Outside the merge journal a failed write has no safe retry budget.
	if b.manual != nil && !b.allowed(ctx, n) {
		b.warn("issue-owner-unverified", n)
		return false
	}
	if b.manual != nil || b.rec.Has(n, step+"-second") {
		try = "-last"
	} else if b.rec.Has(n, step+"-first") {
		try = "-second"
	}
	if !b.mark(n, step+try) {
		return false
	}
	issue, reason := strconv.Itoa(n), "close-label-failed"
	var ok bool
	switch step {
	case StepLabelled:
		ok = b.s.locked(ctx, b.lock.paths, nil, "label-issue", issue, "--add", labelMerged).code == 0
	case StepCleared:
		ok = b.s.locked(ctx, b.lock.paths, nil, "label-issue", issue, "--remove", labelMerged).code == 0
	case StepStage:
		reason = "stage-label-failed"
		args := []string{issue}
		for _, role := range stageRoles {
			args = append(args, "--remove", "talos:stage:"+role)
		}
		ok = b.s.locked(ctx, b.lock.paths, nil, "label-issue", args...).code == 0
	case StepBoard, stepBoardDone:
		reason = "board-failed"
		// Never race a housekeeping send or wait on its network call.
		// Contention takes the same deferred path as an unavailable board.
		sender, err := acquireLock(ctx, b.lock.paths.boardRepair(n), 0)
		if err == nil {
			defer sender.release()
			ok = b.s.opt.Workspace.MoveBoard(ctx, n, board) == nil
		}
		// A confirmed manual move also supersedes older repairs for this
		// issue, but a failed manual move still gets no retry budget.
		if ok && b.setBoardRepair(ctx, n, "") != nil {
			b.warn("board-repair-unread", n)
		}
	}
	if ok {
		return b.mark(n, step)
	}
	b.warn(reason, n)
	// The merge is confirmed and the board is not critical: its move is kept
	// for housekeeping, outside the receipt, which settles and frees the base
	// for the next landing (#1755). The board is never reported as moved.
	if board != "" && b.manual == nil && b.setBoardRepair(ctx, n, board) == nil && b.mark(n, step+"-last") {
		b.out.Warnings = append(b.out.Warnings, Warning{Reason: "board-deferred", Issue: n, Detail: "status=" + board})
		return true
	}
	again := "landing-retry"
	if try == "-last" {
		again = "landing-retries-exhausted"
	}
	b.out.Warnings = append(b.out.Warnings, Warning{Reason: again, Issue: n, Detail: "step=" + string(step)})
	return true
}

var stageRoles = []string{"validator", "pm", "designer", "developer", "reviewer", "security", "adversarial", "docs", "qa"}

func (b *bookkeeping) checkout(ctx context.Context, n int) bool {
	c := b.s.opt.Workspace.ToBase(ctx, n, b.rec.Head)
	c.Issue = n
	if c.KeptBranch {
		b.warn("branch-left", n)
	}
	switch c.State {
	case CheckoutReturned, CheckoutSynced, CheckoutKept:
		b.out.Checkouts = append(b.out.Checkouts, c)
		return true
	}
	c.State = CheckoutFailed
	if c.Reason == "" {
		c.Reason = "no-state-line"
	}
	b.out.Checkouts = append(b.out.Checkouts, c)
	b.out.Warnings = append(b.out.Warnings, Warning{Reason: "checkout-return-failed", Issue: n, Detail: "reason=" + c.Reason})
	return false
}

func (b *bookkeeping) complete(ctx context.Context, n int) {
	// A GitHub issue can close between the part-of comment and the board
	// move, even during the same run. Do not move a closed issue back.
	closes := b.rec.Has(n, StepCloses)
	if closes || b.rec.Has(n, StepClosed) || b.manual == nil && b.s.cfg.github() {
		if !b.checkClosingState(ctx, n) {
			return
		}
	}
	mode, board := StepPartOf, "In progress"
	if closes {
		mode = StepCloses
		if !b.close(ctx, n) {
			return
		}
	}
	if b.rec.Has(n, StepClosed) {
		board = "Done"
	}
	// Azure's close already sets Done. Repeating it can reclose a reopen.
	if mode != StepCloses || b.s.cfg.str("vcs.provider") != "azure" {
		if !b.optional(ctx, n, b.rec.boardStep(n), board) {
			return
		}
	}
	if !b.rec.Has(n, StepRemoved) {
		if b.manual != nil && !b.allowed(ctx, n) {
			b.warn("issue-owner-unverified", n)
			return
		}
		saved, err := b.s.opt.Workspace.RemoveWorktrees(ctx, n)
		b.out.SavedWork = append(b.out.SavedWork, saved...)
		if err != nil {
			b.warn("worktree-remove-failed", n)
			return
		}
		if !b.mark(n, StepRemoved) {
			return
		}
	}
	if b.s.cfg.is("roles.designer", "true") && !b.rec.Has(n, StepDesign) &&
		(b.manual == nil || !b.manual.Heal && b.manual.first) {
		if !b.mark(n, StepDesign) {
			return
		}
		b.design(ctx, n)
	}
	if !b.rec.Has(n, StepSilent) {
		b.messages(ctx, n, mode)
	}
}

// A later repair must not move a requeued issue, even after the ready
// label is gone and its landing receipt has been removed.
func (b *bookkeeping) requeue(ctx context.Context, n int) bool {
	if b.manual == nil && b.setBoardRepair(ctx, n, "") != nil {
		b.warn("board-repair-unread", n)
	}
	return b.mark(n, StepRequeued)
}

// The comments and syncs may have taken minutes. Never close or move to Done
// an issue that was queued or reopened meanwhile.
func (b *bookkeeping) checkClosingState(ctx context.Context, n int) bool {
	state := b.state(ctx, n, true)
	if state == issueUnknown {
		b.warn("issue-state-unverified", n)
		return false
	}
	if b.reopened(n, state) {
		if b.requeue(ctx, n) {
			b.out.Requeued = append(b.out.Requeued, n)
		}
		return false
	}
	return state != issueClosed || b.mark(n, StepClosed)
}

// close closes the issue and settles its labels. false ends the issue's work.
func (b *bookkeeping) close(ctx context.Context, n int) bool {
	retry := b.rec.Has(n, StepRetry)
	if !b.rec.Has(n, StepClosed) {
		// The manual path has no outstanding merge intent to recover. A
		// previously reserved close may still be in flight, even on an open
		// read. Only a subsequently observed closure settles it.
		if b.manual != nil {
			if retry {
				b.warn("close-failed", n)
				return false
			}
			r := b.s.do(ctx, nil, "pr-closes-issue", strconv.Itoa(b.rec.PR), strconv.Itoa(n))
			if r.code != 0 || r.out != "closes" {
				b.warn("closing-unverified", n)
				return false
			}
			if !b.mark(n, StepRetry) {
				return false
			}
		}
		args := []string{strconv.Itoa(n), "--no-comment"}
		var r reply
		if b.s.cfg.str("vcs.provider") == "azure" { // its close also strips tags
			r = b.s.locked(ctx, b.lock.paths, nil, "close-issue", args...)
		} else {
			r = b.s.do(ctx, nil, "close-issue", args...)
		}
		if r.code == 0 && b.manual != nil {
			if observed, _ := b.manualIssue(ctx, n); observed != issueClosed {
				b.warn("issue-state-unverified", n)
				return false
			}
		}
		if r.code != 0 {
			b.warn("close-failed", n)
			if b.mark(n, StepRetry) {
				b.optional(ctx, n, StepLabelled, "")
			}
			return false
		}
		if !b.mark(n, StepClosed) {
			return false
		}
	}
	if retry && (b.manual == nil || b.rec.Has(n, StepLabelled+"-last")) || b.rec.Has(n, StepSilent) {
		if !b.optional(ctx, n, StepCleared, "") {
			return false
		}
	}
	return !b.s.cfg.is("board.stage_label", "true") || b.optional(ctx, n, StepStage, "")
}

// messages hands out the notices and events of a finished issue. Each is
// recorded on its own first, so a kill neither replays one nor skips the rest.
func (b *bookkeeping) messages(ctx context.Context, n int, mode Step) {
	pr, issue := strconv.Itoa(b.rec.PR), "#"+strconv.Itoa(n)
	closed := mode == StepCloses
	end := "part of " + issue + ", issue stays open"
	if closed {
		end = "issue closed"
	} else if b.rec.Has(n, StepClosed) {
		end = "part of " + issue
	}
	b.once(ctx, n, StepNotice, Due{Kind: DueNotice, Event: "orchestrator", Subject: issue,
		Message: "all stages passed — merged PR #" + pr + ", " + end})
	b.once(ctx, n, StepMergedNotice, Due{Kind: DueMergedNotice, Event: "merged", Subject: issue,
		Message: "PR #" + pr + " merged"})
	if closed {
		b.once(ctx, n, StepClosedNotice, Due{Kind: DueClosedNotice, Event: "issue-closed", Subject: issue,
			Message: "issue resolved"})
	}
	b.once(ctx, n, StepMergedEvent, Due{Kind: DueMergedEvent, Event: "merged", Role: "orchestrator",
		Message: "PR #" + pr + " merged", CIRuns: b.rec.CIRuns, UserHook: true})
	if closed {
		b.once(ctx, n, StepClosedEvent, Due{Kind: DueClosedEvent, Event: "issue-closed", Role: "orchestrator",
			Message: "issue resolved", UserHook: true})
	}
	b.once(ctx, n, StepSpend, Due{Kind: DueSpend})
}

func (b *bookkeeping) once(ctx context.Context, n int, step Step, d Due) {
	if b.rec.Has(n, step) || !b.mark(n, step) {
		return
	}
	d.Issue, d.PR = n, b.rec.PR
	// A member can be ours even when the lead is not. Never use that
	// member's bookkeeping to upsert a comment on another operator's PR.
	if m := b.manual; m != nil && m.Member && d.Kind == DueSpend && !b.allowed(ctx, m.lead) {
		b.warn("spend-upsert-failed", n)
		return
	}
	b.hand(ctx, d)
}

func (b *bookkeeping) hand(ctx context.Context, d Due) {
	if b.s.opt.OnDue != nil {
		err := b.s.opt.OnDue(ctx, d)
		d.Handled = err == nil
		if err != nil {
			b.out.Warnings = append(b.out.Warnings, Warning{Reason: "notify-failed", Issue: d.Issue, Detail: "kind=" + string(d.Kind)})
		}
	}
	b.out.Due = append(b.out.Due, d)
}

// ── the closing comment ─────────────────────────────────────────────────────

const maxTemplate = 1 << 20

var placeholderRE = regexp.MustCompile(`\$(?:(\$)|([_A-Za-z][_A-Za-z0-9]*)|\{([_A-Za-z][_A-Za-z0-9]*)\}|)`)

// closedComment renders issue-closed.md. A template that is missing or cannot
// render gives the inline body of the stage comment convention.
func (s *Service) closedComment(issue, pr int) string {
	return s.orchestratorComment("issue-closed", issue, pr, "CLOSED", "all stages passed", "")
}

func (s *Service) orchestratorComment(template string, issue, pr int, verdict, summary, details string) string {
	vars := map[string]string{
		"HEADER":  strings.ReplaceAll(s.cfg.str("comments.header"), "{role}", "orchestrator"),
		"ISSUE":   "#" + strconv.Itoa(issue),
		"PR":      "PR #" + strconv.Itoa(pr),
		"VERDICT": verdict,
		"SUMMARY": summary,
		"DETAILS": details,
	}
	dir := s.cfg.str("comments.templates_dir")
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(s.opt.Root, dir)
	}
	name := filepath.Join(dir, template+".md")
	if fi, err := os.Stat(name); err != nil || !fi.Mode().IsRegular() {
		name = filepath.Join(s.opt.Root, ".claude", "talos", "templates", "comments", template+".md")
	}
	if fi, err := os.Stat(name); err == nil && fi.Mode().IsRegular() && fi.Size() <= maxTemplate {
		if text, err := os.ReadFile(name); err == nil {
			if body, ok := substitute(string(text), vars); ok {
				return strings.TrimSpace(body)
			}
		}
	}
	body := vars["HEADER"] + "\n\n" + verdict + " - " + summary
	if details != "" {
		body += "\n\n" + details
	}
	return body
}

// substitute is Python's string.Template.substitute: one unknown name or stray
// dollar sign fails the whole template.
func substitute(text string, vars map[string]string) (string, bool) {
	ok := true
	out := placeholderRE.ReplaceAllStringFunc(text, func(m string) string {
		if m == "$$" {
			return "$"
		}
		name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(m, "$"), "{"), "}")
		v, known := vars[name]
		if !known {
			ok = false
		}
		return v
	})
	return out, ok
}

// ── the design line ─────────────────────────────────────────────────────────

var (
	designRE  = regexp.MustCompile(`(?m)^## Design[ \t]*$`)
	sectionRE = regexp.MustCompile(`(?m)^## `)
	flowRE    = regexp.MustCompile(`(?mi)^[ \t]*kind[ \t]*:[ \t]*flow[ \t]*$`)
)

// flowDesign is the `## Design` section of the newest trusted PM spec, when its
// kind is flow.
func (b *bookkeeping) flowDesign(n int) string {
	var headers []string
	for _, role := range []string{"pm", "threat", "designer"} {
		if h := strings.TrimSpace(strings.ReplaceAll(b.s.cfg.str("comments.header"), "{role}", role)); h != "" {
			headers = append(headers, h)
		}
	}
	spec := ""
	for _, c := range b.comments[n] {
		body := strings.ReplaceAll(c.body, "\r\n", "\n")
		var top []string
		for _, line := range strings.Split(body, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				top = append(top, line)
			}
		}
		if len(top) > 0 && has(headers, top[0]) {
			top = top[1:]
		}
		if len(top) > 0 && strings.HasPrefix(top[0], "**PM spec:**") && b.who.trusts(c.login) {
			spec = body
		}
	}
	at := designRE.FindStringIndex(spec)
	if at == nil {
		return ""
	}
	section := spec[at[1]:]
	if next := sectionRE.FindStringIndex(section); next != nil {
		section = section[:next[0]]
	}
	section = strings.TrimSpace(section)
	if !flowRE.MatchString(strings.NewReplacer("*", "", "`", "").Replace(section)) {
		return ""
	}
	var keep []string
	for _, line := range strings.Split(section, "\n") {
		if !strings.Contains(line, "<!-- talos:") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n") + "\n"
}

// design adds the `Built in PR` line to the issue's flow design. The step is
// reserved, so a failure is reported and not tried again.
func (b *bookkeeping) design(ctx context.Context, n int) {
	section := b.flowDesign(n)
	if section == "" {
		return
	}
	if err := b.attachDesign(ctx, n, section); err != nil {
		b.warn("design-comment-failed", n)
	}
}

func (b *bookkeeping) attachDesign(ctx context.Context, n int, section string) error {
	pr := strconv.Itoa(b.rec.PR)
	r := b.s.do(ctx, nil, "pr-merge-commit", pr)
	if r.code != 0 || !shaRE.MatchString(r.out) {
		return errors.New("landing: the merge commit cannot be read")
	}
	// The verb takes the section only as a file.
	f, err := os.CreateTemp("", "talos-design-*.md")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(section)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return b.s.do(ctx, nil, "attach-design", strconv.Itoa(n), "--merged", pr, r.out[:8], "--section-file", f.Name()).err
}

// ── siblings ────────────────────────────────────────────────────────────────

var issueBranchRE = regexp.MustCompile(`^(?:fix|feat|refactor|chore|docs|test|perf|ci|build|style)/issue-([0-9]{1,9})(?:-|$)`)

// The stage and approval labels that mark a pull request as Talos's own.
var talosLabels = []string{
	"pipeline:ready", "pipeline:confirmed", "pipeline:dev", "pipeline:review", labelApproved,
	labelBlocked, "pipeline:spec-unusable", labelNeedsOwner, labelMerged,
	"pipeline:epic-decomposed", "pipeline:epic-children-done",
	labelQAPass, "review:approved", "security:approved", "adversarial:approved", "docs:done",
}

// pipelinePRs lists the open pipeline pull requests of a list-prs answer that
// target base, in ascending order.
func pipelinePRs(out, base string) ([]int, bool) {
	items, ok := jsonArray([]byte(out))
	if !ok {
		return nil, false
	}
	var prs []int
	for _, item := range items {
		o, ok := jsonObject(item)
		if !ok {
			return nil, false
		}
		n, err := strconv.Atoi(string(o["number"]))
		head, _ := jsonString(o["headRefName"])
		target, _ := jsonString(o["baseRefName"])
		if err != nil || target != base || !issueBranchRE.MatchString(head) {
			continue
		}
		labels, _ := labelNames(o, false)
		own := string(o["isCrossRepository"]) == "false"
		for _, l := range labels {
			own = own || has(talosLabels, l)
		}
		if own {
			prs = append(prs, n)
		}
	}
	sort.Ints(prs)
	return prs, true
}

// siblings syncs the other open pipeline pull requests with the base that just
// moved. The step is reserved: a sync that was cut short is not repeated.
func (b *bookkeeping) siblings(ctx context.Context) {
	if b.s.queueMode() != queueOff || b.s.cfg.str("merge.auto_sync") != "true" {
		return
	}
	r := b.s.do(ctx, nil, "list-prs")
	prs, ok := pipelinePRs(r.out, b.lock.base)
	if r.code != 0 || !ok {
		b.warn("siblings-unlisted", b.rec.Lead)
		return
	}
	for _, pr := range prs {
		if pr != b.rec.PR {
			b.out.Siblings = append(b.out.Siblings, Sibling{PR: pr, Action: b.sibling(ctx, pr)})
		}
	}
}

func (b *bookkeeping) sibling(ctx context.Context, pr int) string {
	id := strconv.Itoa(pr)
	if m := b.manual; m != nil {
		r := b.s.do(ctx, nil, "pr-head-ref", id)
		match := issueBranchRE.FindStringSubmatch(r.out)
		if r.code != 0 || match == nil {
			return "unverified"
		}
		n, err := strconv.Atoi(match[1])
		if err != nil || n <= 0 || !b.allowed(ctx, n) {
			return "unverified"
		}
		fresh, ok, err := m.lease.take(ctx, n)
		if err != nil || !ok {
			return "unverified"
		}
		if fresh {
			defer func() {
				if m.lease.releaseOwn(context.WithoutCancel(ctx), n) != nil {
					b.warn("lease-release-failed", n)
				}
			}()
		}
	}
	known := false
	if b.s.cfg.github() {
		if r := b.s.do(ctx, nil, "conflict-files", id); r.code == 0 {
			if r.out == "" {
				return "clean"
			}
			known = true
		}
	}
	if !known {
		switch b.s.do(ctx, nil, "pr-mergeable", id).code {
		case 0:
			return "clean"
		case 1:
		default:
			return "unverified"
		}
	}
	// A manual reconciliation cannot distinguish a failed mechanical push
	// from a lost acknowledgement. Do not follow it with a second write.
	via, err := b.s.syncBase(ctx, pr, b.manual == nil)
	if err != nil || b.s.do(ctx, nil, "pr-mergeable", id).code == 1 {
		return "developer"
	}
	lead := "#" + strconv.Itoa(b.rec.Lead)
	b.hand(ctx, Due{
		Kind: DueSiblingNotice, Issue: b.rec.Lead, PR: pr, Event: "info", Subject: "merge-base",
		Message: fmt.Sprintf("%s sibling PR #%d synced with new base (%s)", lead, pr, via),
	})
	return via
}
