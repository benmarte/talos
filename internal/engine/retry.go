package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

type missingCheck struct {
	pr, count    int
	head, checks string
}

type retryState struct {
	waits, reads, quota int
	target, pr, cap     int
	again, ran          bool
	missing             missingCheck
	visited             []int
	held                []int // issues held until a pass makes progress (hold.go)
	blocks              []router.Mark
	observed            bool
	told                map[int]bool // positive issue or negative PR; true if absent from collect
}

func (r *retryState) reset() {
	r.waits, r.reads, r.quota = 0, 0, 0
	r.missing = missingCheck{}
	r.visited, r.held = nil, nil
	r.blocks, r.observed = nil, true
}

// Transient CI exclusions belong to this walk, not to another run or to a
// child agent. Feed them to both routing and SleepCap through the same view.
func (f *foreground) routeEngine() *Engine {
	if len(f.retry.visited) == 0 && len(f.qaPending) == 0 && len(f.human) == 0 {
		return f.e
	}
	e := *f.e
	e.Env = slices.Clone(e.Env)
	if len(f.retry.visited) > 0 {
		var ids strings.Builder
		for _, pr := range f.retry.visited {
			fmt.Fprintf(&ids, ",%d", pr)
		}
		e.Env = append(e.Env, "TALOS_CI_VISITED="+ids.String())
	}
	if len(f.human) > 0 {
		var ids strings.Builder
		for pr := range f.human {
			fmt.Fprintf(&ids, ",%d", pr)
		}
		e.Env = append(e.Env, "TALOS_HUMAN_MERGE="+ids.String())
	}
	if len(f.qaPending) > 0 {
		var ended strings.Builder
		for head, count := range f.qaPending {
			for range min(count, 2) {
				fmt.Fprintf(&ended, " %d:%s", head.PR, head.Head)
			}
		}
		e.Env = append(e.Env, "TALOS_CI_REPEAT="+ended.String())
	}
	return &e
}

// A retry is authorized by a read result, never by parsing a terminal step.
// In particular StopLabelFailed, StopRecordFailed and StopDesignSyncFailed
// are not safe just because the router groups them under ClassState.
func (f *foreground) readFailure(ctx context.Context, err error) bookkeeping.Step {
	if s := f.stopped(ctx); s.Kind != "" {
		return s
	}
	r, err := f.e.nextFailure(ctx, err)
	if err != nil {
		return loopError("state-unavailable")
	}
	if r.Stop == nil {
		return f.wait(ctx, r.Action)
	}
	if r.Stop.Reason == router.StopStateUnavailable && f.opt.WaitRetry && f.retry.reads < 5 {
		return f.wait(ctx, router.Action{Kind: router.Wait, Reason: string(r.Stop.Reason)})
	}
	s := loopStop(strings.TrimPrefix(r.Stop.String(), "stop "))
	if r.Stop.Reason != router.StopDuplicatePR {
		s.Exit = 1
	}
	return s
}

// Only use this for a known read, never for an unclassified route failure
// (which can come from a sync, unpark or lease transfer).
func (f *foreground) providerReadFailure(ctx context.Context, err error) bookkeeping.Step {
	if router.StopFor(err) == nil && provider.ExitCode(err) != 7 {
		err = &router.Stop{Reason: router.StopStateUnavailable}
	}
	return f.readFailure(ctx, err)
}

func isProviderWait(reason string) bool {
	return reason == "provider-slot" || reason == "provider-quota"
}

// The runner checks its write journal before returning Quota. Execute saves
// developer/docs work on failure and joins any save error to the stage error.
// Neither a failed save nor a new, unreported PR permits a second dispatch.
func (f *foreground) providerRetry(ctx context.Context, x *Execution, run *bookkeeping.StageRun, err error, stop bookkeeping.Step) bookkeeping.Step {
	r := &x.Result
	var a router.Action
	switch {
	case r.Wait != nil && r.ExitCode == runner.ExitGaveUp && isProviderWait(r.Wait.Reason):
		a = providerWait(r.Wait).Action
	case r.Quota != nil && len(r.Attempts) != 0:
		last := r.Attempts[len(r.Attempts)-1]
		a = router.Action{Kind: router.Wait, Reason: "provider-quota", Account: last.Account, Model: r.Quota.Model, RetryAfter: r.Quota.Seconds}
		if a.Model != "" {
			a.Account = "model:" + a.Account + ":" + a.Model
		}
		if r.Quota.Read {
			f.retry.quota = 0
		} else {
			f.retry.quota++
		}
	default:
		return stop
	}
	var joined interface{ Unwrap() []error }
	if x.work != nil && errors.As(err, &joined) {
		return loopError("work-unsaved issue=" + strconv.Itoa(run.Issue))
	}
	if dirty, err := f.e.Lanes.Dirty(ctx); err != nil || len(dirty) != 0 {
		return stop
	}
	if x.work != nil && x.work != f.e.Lanes {
		if dirty, err := x.work.Dirty(ctx); err != nil || len(dirty) != 0 {
			return stop
		}
	}
	if run.Role == router.StageDeveloper && run.PR == 0 && r.Quota != nil {
		open, known := f.keeper.OpenPRs(ctx, run.Issue)
		if !known || !run.OpenKnown || !slices.Equal(open, run.OpenBefore) {
			return loopError("quota-resume-unread issue=" + strconv.Itoa(run.Issue))
		}
	}
	// The next queue walk can choose a different model or account while
	// this one is down. If nothing can start it returns the earliest mark.
	if f.opt.Issue == 0 && a.Reason == "provider-quota" && (a.Model != "" || decisionKey(f.e.Config, "admission.provider_slots") != "") &&
		f.providerMarks().Watch(a.Account) > 0 {
		f.retry.again = true
		return loopNext()
	}
	return f.wait(ctx, a)
}

func (f *foreground) providerMarks() runner.DownMarks {
	common := filepath.Dir(f.leases.Path())
	return runner.DownMarks{Path: filepath.Join(filepath.Dir(common), ".talos", "providers.json")}
}

// A missing check must be the last diagnostic and name the pinned head.
// An earlier pending read in the same probe breaks the consecutive count.
func (r *retryState) missingOnHead(text, head string) string {
	var last string
	pending, missing := 0, 0
	for line := range strings.SplitSeq(text, "\n") {
		const key = "pr-checks-required: "
		if i := strings.Index(line, key); i >= 0 {
			last = strings.TrimSpace(line[i+len(key):])
			if strings.HasPrefix(last, "pending or missing: ") {
				pending++
			}
			if strings.HasPrefix(last, "missing: head="+head+" ") {
				missing++
			}
		}
	}
	if pending != missing {
		r.missing = missingCheck{}
	}
	names, ok := strings.CutPrefix(last, "missing: head="+head+" ")
	if !ok {
		return ""
	}
	return names
}

func (r *retryState) countMissing(a router.Action) bool {
	if (a.Reason != router.WaitCI && a.Reason != router.WaitCIPending) || a.CheckState != "missing" ||
		a.PR <= 0 || !landing.ValidHead(a.CheckHead) || a.Checks == "" {
		r.missing = missingCheck{}
		return false
	}
	m := &r.missing
	if m.pr != a.PR || m.head != a.CheckHead || m.checks != a.Checks {
		*m = missingCheck{pr: a.PR, head: a.CheckHead, checks: a.Checks}
	}
	m.count++
	return m.count > 4
}

func waitIssue(issue int) string {
	if issue == 0 {
		return "queue"
	}
	return strconv.Itoa(issue)
}

func waitDetails(a router.Action) string {
	return strings.TrimPrefix(a.String(), "action=wait reason="+a.Reason)
}

// wait handles only typed waits. A sleep returns to the router; it must not
// re-enter a keeper callback or continue the operation that just gave way.
func (f *foreground) wait(ctx context.Context, a router.Action) bookkeeping.Step {
	if s := f.stopped(ctx); s.Kind != "" {
		return s
	}
	if a.Kind != router.Wait || a.Reason == "" {
		return loopError("state-unavailable")
	}
	switch a.Reason {
	case router.WaitNone, router.WaitOwner, router.WaitBlocked, router.WaitDraft, router.WaitHumanMerge, router.WaitCI,
		router.WaitCIPending, router.WaitLease, router.WaitCap, router.WaitIdentity, router.WaitTheirs, router.WaitUnassigned,
		router.WaitBatched, router.WaitDependency, router.WaitSpecUnread, router.WaitRateLimited, "state-unavailable",
		"base-synced", "ci-rerun", "approvals-missing", "draft-pr", "conflict-check-unverified", "stale-approvals",
		"verify-slot", "provider-quota", "provider-slot", "checkout-held":
	default:
		return loopStop(a.String())
	}
	if f.opt.Issue > 0 && (a.Reason == router.WaitBlocked || a.Reason == router.WaitOwner || a.Reason == router.WaitNone) {
		if a.On == "pr" || a.On == "issue" || a.On == "both" {
			fmt.Fprintf(f.opt.Stderr, "talos run: a person has to act: %s, then: talos run --issue %d\n", personHint(a, f.opt.Issue), f.opt.Issue)
			return loopStop(a.String())
		}
		if strings.HasPrefix(a.Hint, "add-label:") {
			return loopStop(a.String())
		}
	}
	unread := f.opt.Issue > 0 && a.Reason == router.WaitCI && a.CheckState == "unread"
	read := unread || a.Reason == router.WaitIdentity || a.Reason == "state-unavailable"
	parkedCI := a.Reason == router.WaitCIPending && f.retry.pr > 0
	visitSiblings := parkedCI && f.opt.Issue == 0
	if !f.opt.WaitRetry && !visitSiblings || a.Hint == router.HintCIRepeat || read && f.retry.reads >= 5 {
		if unread || a.Reason == "state-unavailable" {
			return loopError("state-unavailable")
		}
		return loopStop(a.String())
	}
	if f.opt.Issue > 0 && f.retry.countMissing(a) {
		checks := waitDetails(router.Action{Kind: router.Wait, Reason: router.WaitCI, Checks: a.Checks})
		return loopError(fmt.Sprintf("required-check-missing pr=%d%s", a.PR, checks))
	}
	driverIssue := f.leased
	if f.leased != 0 {
		if _, err := f.leases.ReleaseOwn(int64(f.leased)); err != nil {
			return loopError("lease-release-failed")
		}
		f.leased = 0
	}
	f.retry.observed = true
	if read {
		// A failed read cannot establish that a later block was already there.
		f.retry.blocks = nil
		f.retry.cap = 0
	}
	if visitSiblings {
		// The record is durable. Give the rest of the queue a turn first.
		f.retry.visited = append(f.retry.visited, a.PR)
		f.retry.again = true
		return loopNext()
	}
	if parkedCI {
		f.retry.cap = 60
	}
	var resume func(context.Context) error
	if f.retry.cap > 0 {
		var err error
		resume, err = parkForRetry(ctx, f.e, a)
		if err != nil {
			return f.parkFailure(ctx, err)
		}
	}
	if s := f.sleepForRetry(ctx, a, driverIssue, read, unread); s.Kind != "" {
		return s
	}
	if resume != nil {
		if err := resume(ctx); err != nil {
			return f.parkFailure(ctx, err)
		}
	}
	f.retry.visited = nil
	f.retry.again = true
	return loopNext()
}

func (f *foreground) sleepForRetry(ctx context.Context, a router.Action, driverIssue int, read, unread bool) bookkeeping.Step {
	reason, seconds, attempt := a.Reason, a.RetryAfter, 1
	var keys string
	var marks runner.DownMarks
	var marked int
	switch {
	case read:
		seconds = 30 << f.retry.reads
		f.retry.reads++
		attempt = f.retry.reads
		if unread {
			reason = "checks-unread"
			if f.retry.pr != 0 {
				keys = " pr=" + strconv.Itoa(a.PR)
			}
		}
		keys += " issue=" + waitIssue(max(f.retry.target, f.opt.Issue))
	case a.Reason == "provider-quota":
		f.retry.reads = 0
		if f.retry.quota > 0 {
			attempt = f.retry.quota
			seconds = min(900<<min(attempt-1, 5), 21600)
		}
		if seconds < 1 {
			seconds = 900
		}
		keys = quotaDetails(a, seconds, f.retry.quota > 0)
		if f.leases != nil && a.Account != "" {
			marks = f.providerMarks()
			// An unreadable file (-1) starts no watch: the wait sleeps in full.
			if marked = max(marks.Watch(a.Account), 0); marked > 0 {
				keys += " file=" + marks.Path
			}
		}
	default:
		f.retry.reads = 0
		if seconds <= 0 && a.Reason != "stale-approvals" && a.Reason != router.WaitLease {
			seconds = 60 << min(f.retry.waits, 4)
		}
		f.retry.waits++
		attempt = f.retry.waits
		if a.Reason != router.WaitRateLimited || f.retry.pr == 0 && a.Issue == 0 && driverIssue == 0 {
			seconds = min(seconds, 900)
		}
		switch a.Reason {
		case router.WaitBlocked, router.WaitOwner, router.WaitCI, router.WaitCIPending:
			if a.Reason == router.WaitCIPending {
				a.CheckState, a.CheckHead = "", ""
			}
			if a.RetryAfter == 0 {
				keys = waitDetails(a)
			}
		case router.WaitRateLimited, "base-synced", "ci-rerun", "approvals-missing", "draft-pr", "conflict-check-unverified", "stale-approvals", "verify-slot":
			pr := a.PR
			if pr == 0 {
				pr = f.retry.pr
			}
			if pr > 0 {
				keys = " pr=" + strconv.Itoa(pr)
			}
			if a.Issue != 0 {
				driverIssue = a.Issue
			}
			if driverIssue == 0 {
				driverIssue = f.opt.Issue
			}
			keys += " issue=" + waitIssue(driverIssue)
		}
	}
	if f.retry.cap > 0 {
		seconds = min(seconds, f.retry.cap)
	}
	f.stage(ctx, "wait-"+reason, f.opt.Issue, a.PR)
	fmt.Fprintf(f.opt.Stderr, "wait-retry sleep=%d reason=%s attempt=%d%s\n", seconds, reason, attempt, keys)
	start := time.Now()
	err := retrySleep(ctx, f.e.Env, seconds, func() bool {
		// Only a mark read as gone ends the wait early; an unreadable file (-1) does not.
		return f.driver != nil && f.driver.StopPending() ||
			marked > 0 && int(time.Since(start)/time.Second) < marked && marks.Watch(a.Account) == 0
	})
	if err != nil && ctx.Err() == nil && marked == 0 {
		return loopStop("reason=stop-requested")
	}
	return f.stopped(ctx)
}

func (f *foreground) parkFailure(ctx context.Context, err error) bookkeeping.Step {
	if s := f.stopped(ctx); s.Kind != "" {
		return s
	}
	return parkFailure(err)
}

func quotaDetails(a router.Action, seconds int, unread bool) string {
	account := a.Account
	if strings.HasPrefix(account, "model:") {
		account = account[:strings.LastIndexByte(account, ':')]
	}
	name := account[strings.LastIndexByte(account, ':')+1:]
	if !runner.ID(name).Valid() {
		name = "unknown"
	}
	until := a.Until
	if _, err := time.Parse(time.RFC3339, until); err != nil || unread {
		until = time.Now().UTC().Add(time.Duration(seconds) * time.Second).Format(time.RFC3339)
	}
	keys := " runner=" + name + " until=" + until
	if a.Model != "" && modelName.MatchString(a.Model) {
		keys += " model=" + a.Model
	}
	if unread {
		keys += " reset=unread"
	}
	return keys
}

func retrySleep(ctx context.Context, env []string, seconds int, stop func() bool) error {
	tick := time.Second
	if scale, err := strconv.ParseFloat(envValue(env, "TALOS_RETRY_SLEEP_SCALE"), 64); err == nil && scale >= 0 && scale < 1 {
		tick = time.Duration(scale * float64(tick))
	}
	start := time.Now()
	var clock *time.Ticker
	for remaining := seconds; ; remaining-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if stop != nil && stop() {
			return context.Canceled
		}
		if remaining <= 0 || tick == 0 || int(time.Since(start)/time.Second) >= seconds {
			return nil
		}
		if clock == nil {
			clock = time.NewTicker(tick)
			defer clock.Stop()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-clock.C:
		}
	}
}

// A blocked fixing round removes both labels. It may only remove a subset of
// those seen in the first readable snapshot, never a new label or an owner hold.
func (r *retryState) canResumeBlock(state *router.State, a router.Action, opt RunOptions) bool {
	if state == nil || opt.Issue == 0 || opt.Refill != "" {
		return false
	}
	if !r.observed {
		r.observed = true
		if a.CheckState != "unread" {
			r.blocks = state.Blocked
		}
	}
	if a.Reason != router.WaitBlocked || a.Issue != opt.Issue || a.PR <= 0 || a.Hint != "" || len(r.blocks) == 0 {
		return false
	}
	if !slices.ContainsFunc(state.PRs, func(pr router.PR) bool {
		return pr.N == a.PR && pr.Issue == a.Issue && pr.Stage == router.PRBlocked && !pr.Owner
	}) {
		return false
	}
	for _, owner := range state.Owners {
		if owner.Kind != "issue" && owner.N == a.PR || owner.Kind != "pr" && owner.N == a.Issue {
			return false
		}
	}
	found := false
	for _, m := range state.Blocked {
		if m.Kind == "PR" && m.N == a.PR || m.Kind == "issue" && m.N == a.Issue {
			if !slices.Contains(r.blocks, m) {
				return false
			}
			found = true
		}
	}
	return found
}

func personHint(a router.Action, issue int) string {
	where := "issue " + strconv.Itoa(issue)
	switch a.On {
	case "pr":
		where = "PR " + strconv.Itoa(a.PR)
	case "both":
		where = "PR " + strconv.Itoa(a.PR) + " and " + where
	}
	switch a.Hint {
	case "design-setup":
		return "design.approval is owner but design.approvers names nobody. Set it to the accounts that decide"
	case "design-approver":
		return "the design label on " + where + " was not added by an account in design.approvers, or an approver's request for changes was taken off by someone else. An approver has to remove the label and add their own"
	case "design-feedback":
		return where + " has design:changes but no comment from an approver after the review request. Say what to change"
	case "design-unchanged":
		return "the designer left the design of " + where + " as it was. Comment what to change, or replace design:changes with design:approved"
	case "design-disabled":
		return where + " asks for design changes but the designer stage is off for it. Turn roles.designer on, or post a changed spec"
	case "design-spec":
		return "the review snapshot of " + where + " cannot be verified. Post the design in a **PM spec:** comment"
	case "design-review":
		return "the design of " + where + " waits for its owner. Add design:approved, or design:changes and a comment"
	case "spec-unusable":
		return "pipeline:blocked on " + where + ", for its unusable spec. Correct the spec and remove the label"
	case bookkeeping.HoldQuestion:
		return "the developer stopped on " + where + " for a decision. Reply to its question there; removing labels does not move it on"
	case bookkeeping.HoldCommentsOff:
		return "the developer stopped on " + where + " for a decision, and comments.enabled is off, so it cannot be asked. Turn comments on; the next run asks the question there"
	}
	if member, ok := strings.CutPrefix(a.Hint, "design-member:"); ok {
		if n, err := router.ParseIssue(member); err == nil {
			return fmt.Sprintf("the design of #%d, a batch member of #%d, is not approved, and a member gets no review of its own. Move that design into the spec of #%d and post the spec of #%d without it, or remove the \"Batched into: #%d\" line from #%d", n, issue, issue, n, issue, n)
		}
	}
	if strings.HasPrefix(a.Hint, "design") {
		return "the design of " + where + " cannot go on by itself. Settle it there"
	}
	if a.Reason == router.WaitBlocked {
		return "pipeline:blocked on " + where + ". Fix what blocked it and remove the label"
	}
	return "an open question (pipeline:needs-owner) on " + where + ". Answer it there"
}

func personID(a router.Action) int {
	if a.Issue > 0 {
		return a.Issue
	}
	return -a.PR
}

func stillBlocked(state *router.State, id int) bool {
	if slices.Contains(state.Held, id) {
		return true
	}
	for _, m := range state.Blocked {
		if m.Kind == "issue" && m.N == id || m.Kind == "PR" && m.N == -id {
			return true
		}
	}
	for _, o := range state.Owners {
		if o.Status != "answered" && (o.Kind != "pr" && o.N == id || o.Kind != "issue" && o.N == -id) {
			return true
		}
	}
	for _, p := range state.PRs {
		if p.Issue == id && (p.Stage == router.PRBlocked || p.Owner && !slices.ContainsFunc(state.Owners, func(o router.OwnerEntry) bool {
			return o.Kind != "issue" && o.N == p.N && o.Status == "answered"
		})) {
			return true
		}
	}
	return false
}

func (r *retryState) forgetCleared(state *router.State, a router.Action) {
	if a.Kind == router.Dispatch || a.Kind == router.Merge {
		delete(r.told, personID(a))
	}
	if state == nil {
		return
	}
	person := a.Reason == router.WaitOwner || a.Reason == router.WaitBlocked
	for id, unlisted := range r.told {
		switch {
		case stillBlocked(state, id):
			r.told[id] = false
		case person && (id == personID(a) || slices.Contains(a.Also, id)):
			r.told[id] = true
		case !unlisted || person || a.Reason == router.WaitNone:
			delete(r.told, id)
		}
	}
}

// Consume the notice before sending it: a lost response is not evidence
// that a person has not already received the notice.
func (f *foreground) tellBlocked(ctx context.Context, state *router.State, a router.Action) {
	if a.Reason != router.WaitBlocked && a.Reason != router.WaitOwner {
		return
	}
	if f.retry.told == nil {
		f.retry.told = make(map[int]bool)
	}
	tell := func(id int) {
		if _, sent := f.retry.told[id]; sent || id == 0 {
			return
		}
		f.retry.told[id] = state == nil || !stillBlocked(state, id)
		n := bookkeeping.Notice{Name: "blocked", Ref: "#" + strconv.Itoa(id), Issue: id}
		if id < 0 {
			n.Ref, n.Issue = "PR #"+strconv.Itoa(-id), 0
		}
		n.Text = "Talos waits for a person on " + n.Ref + ": answer the question, or fix what blocked it and remove pipeline:blocked"
		if id == a.Issue && strings.HasPrefix(a.Hint, "design-member:") {
			n.Text = "Talos waits for a person on " + n.Ref + ": " + personHint(a, id)
		} else if id == a.Issue && strings.HasPrefix(a.Hint, "design-") {
			n.Text = "Talos waits for a design decision on " + n.Ref + " (" + a.Hint + "): see its latest design review request"
		}
		if err := f.e.notice(ctx, n); err != nil {
			fmt.Fprintf(f.opt.Stdout, "warn reason=notify-failed issue=%d\n", n.Issue)
		}
	}
	if a.On != "" {
		tell(personID(a))
	}
	for _, id := range a.Also {
		tell(id)
	}
}
