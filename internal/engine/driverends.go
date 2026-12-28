package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// This file holds the ends of a pull request in the driver that are neither a
// merge nor a stage: red CI, a merge left to a person, an armed pull request and
// the receipt of another landing.

type driverGateKey struct{}

// driverGate marks a merge gate that the driver asks. The driver answers red CI
// itself, so the gate leaves the conversion to a draft to it: a pull request
// whose fix rounds are used up stays as it is.
func driverGate(ctx context.Context) context.Context {
	return context.WithValue(ctx, driverGateKey{}, true)
}

func dropDriverWrites(ctx context.Context, r *landing.GateResult) {
	if ctx.Value(driverGateKey{}) == nil || r.Reason != "ci-failed" {
		return
	}
	r.Writes = slices.DeleteFunc(r.Writes, func(w landing.PlannedWrite) bool { return w.Verb == "draft-pr" })
}

// ── red CI ──────────────────────────────────────────────────────────────────

// ciRound answers required CI that stayed red after its re-runs. A round that an
// earlier run began at this head goes on; else the failing checks are the
// findings of a new one, which the attempt ledger counts and bounds.
func (f *foreground) ciRound(ctx context.Context, a router.Action, gate landing.GateResult) bookkeeping.Step {
	if s, ok := f.keeper.ResumeRound(ctx, a.PR, a.Issue, true); ok {
		return s
	}
	head, s := f.head(ctx, a.PR)
	if s.Kind != "" {
		return s
	}
	if head != gate.Head {
		// The findings are for another commit. Judge the new one first.
		f.retry.again = true
		return loopNext()
	}
	return roundStep(bookkeeping.CIRound(a.PR, a.Issue, gate.FailedChecks, f.runLinks(ctx, a.PR, gate.FailedChecks)))
}

var actionsRun = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/actions/runs/[0-9]+`)

// runLinks are the run addresses of the failed checks, only this repository's
// own: a check's link is whatever the application that made it wrote.
func (f *foreground) runLinks(ctx context.Context, pr int, failed string) []string {
	slug, err := f.e.Gate.Do(ctx, "resolve-repo", nil, nil)
	if err != nil {
		return nil
	}
	rows, _ := f.e.Gate.Do(ctx, "pr-checks", []string{strconv.Itoa(pr)}, nil)
	names := strings.Split(failed, ", ")
	var links []string
	for row := range strings.SplitSeq(string(rows), "\n") {
		cells := strings.Split(row, "\t")
		if len(cells) < 4 || !slices.Contains(names, cells[0]) || cells[1] == "pass" {
			continue
		}
		m := actionsRun.FindStringSubmatch(cells[3])
		if m != nil && strings.EqualFold(m[1], strings.TrimSpace(string(slug))) && !slices.Contains(links, m[0]) && len(links) < 5 {
			links = append(links, m[0])
		}
	}
	return links
}

// redraft puts the pull request back into the draft order before a CI fix is
// pushed: it is a draft again and QA has to pass at the new head.
func (f *foreground) redraft(ctx context.Context, r *bookkeeping.Round) bookkeeping.Step {
	d, err := f.e.Decisions(ctx, r.Issue)
	if err != nil {
		return loopError("draft-resolve-failed")
	}
	if !d.Draft {
		return bookkeeping.Step{}
	}
	pr := strconv.Itoa(r.PR)
	out, err := f.e.Gate.Do(ctx, "pr-is-draft", []string{pr}, nil)
	switch word := strings.TrimSpace(string(out)); {
	case err == nil && word == "draft":
	case provider.ExitCode(err) == 1 && word == "ready":
		if s := f.beforeWrite(ctx, r.Issue); s.Kind != "" {
			return s
		}
		if _, err := f.e.Gate.Do(ctx, "draft-pr", []string{pr}, nil); err != nil {
			return loopError("draft-pr-failed")
		}
	default:
		return loopError("draft-unverified")
	}
	if s := f.beforeWrite(ctx, r.Issue); s.Kind != "" {
		return s
	}
	if _, err := f.e.Gate.Do(ctx, "label-pr", []string{pr, "--remove", "qa:pass"}, nil); err != nil {
		fmt.Fprintf(f.opt.Stdout, "warn reason=label-failed pr=%d\n", r.PR)
	}
	return bookkeeping.Step{}
}

// ── a merge that a person makes ─────────────────────────────────────────────

func humanMergeDetails(why string) string {
	switch why {
	case landing.HumanMergeRepo:
		return "- Why: this repository does not allow auto-merge (its setting \"Allow auto-merge\" is off), so Talos does not merge.\n- Next: a person approves and merges this pull request."
	case landing.HumanMergeRefused:
		return "- Why: GitHub refused to arm auto-merge at this head because the repository does not allow it, so Talos does not merge.\n- Next: a person approves and merges this pull request."
	}
	return "- Why: `merge.auto` is off in this project, so Talos does not merge.\n- Next: a person approves and merges this pull request."
}

// humanMerge ends a pull request that passed every gate and carries
// pipeline:approved with the hand-off to a person, once per head.
func (f *foreground) humanMerge(ctx context.Context, a router.Action, gate landing.GateResult) bookkeeping.Step {
	if f.human[a.PR] != gate.Head {
		if s := f.clearHolder(ctx, a, gate); s.Kind != "" {
			return s
		}
		if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
			return s
		}
		lock, err := f.e.Landing.TryBase(ctx)
		if err != nil {
			return loopError("scratch-unavailable")
		}
		if lock == nil {
			return loopStop(fmt.Sprintf("action=wait reason=landing-busy pr=%d issue=%d", a.PR, a.Issue))
		}
		var out bytes.Buffer
		req := landing.ManualRequest{PR: a.PR, Issue: a.Issue, Handoff: true, Details: humanMergeDetails(gate.HumanMerge)}
		_, err = f.e.postIssue(ctx, lock, req, true, &out, f.opt.Stderr)
		lock.Release()
		for line := range strings.SplitSeq(out.String(), "\n") {
			if strings.HasPrefix(line, "warn ") {
				fmt.Fprintln(f.opt.Stdout, line)
			}
		}
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		var stop *landing.StopError
		switch {
		case err == nil:
		case errors.As(err, &stop) && stop.Reason == "handoff-unconfirmed":
			// An earlier run died around its comment. Never send it twice.
			fmt.Fprintf(f.opt.Stdout, "warn reason=handoff-unconfirmed pr=%d issue=%d\n", a.PR, a.Issue)
		case provider.ExitCode(err) == landing.ExitRateLimited:
			return f.providerReadFailure(ctx, err)
		case stop != nil:
			return loopError(fmt.Sprintf("%s pr=%d issue=%d", stop.Reason, a.PR, a.Issue))
		default:
			return loopError("state-unavailable")
		}
		if f.human == nil {
			f.human = map[int]string{}
		}
		f.human[a.PR] = gate.Head
		if f.opt.Issue == 0 {
			// This one is done here. The rest of the queue goes on.
			return loopNext()
		}
	}
	return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitHumanMerge, PR: a.PR, Issue: a.Issue})
}

// handedOff answers whether this run already left the pull request to a person
// at the head that was just routed.
func (f *foreground) handedOff(state *router.State, pr int) bool {
	head := f.human[pr]
	if head == "" || state == nil {
		return false
	}
	return slices.ContainsFunc(state.PRs, func(p router.PR) bool { return p.N == pr && p.Head == head })
}

// humanWait takes a finished pull request that the router leaves to a person
// through the merge gate, which this wait did not pass, and hands it off.
func (f *foreground) humanWait(ctx context.Context, a router.Action) bookkeeping.Step {
	if s := f.acquire(ctx, a.Issue); s.Kind != "" {
		return s
	}
	if s := f.admit(ctx, a.Issue, a.PR); s.Kind != "" {
		return s
	}
	f.retry.pr = a.PR
	return f.advance(ctx, f.merge(ctx, router.Action{Kind: router.Merge, PR: a.PR, Issue: a.Issue}))
}

// ── the receipt of another landing ──────────────────────────────────────────

func (f *foreground) clearHolder(ctx context.Context, a router.Action, gate landing.GateResult) bookkeeping.Step {
	var notes landingTrouble
	r, err := f.e.Landing.ClearHolder(context.WithValue(notes.keep(ctx), landingDriverKey{}, f), a.PR, a.Issue, gate.Base)
	if err != nil {
		notes.tell(f.e.Warn)
		return loopError("merge-failed recovery=unverified")
	}
	return f.holder(ctx, a.Issue, r, &notes)
}

// holder reports the receipt that a landing or a hand-off met. Once it is
// settled the pull request is routed again from fresh reads.
func (f *foreground) holder(ctx context.Context, issue int, r landing.Result, notes *landingTrouble) bookkeeping.Step {
	if r.Holder == nil {
		return bookkeeping.Step{}
	}
	h := r.Holder
	if r.Outcome == landing.OutcomeRegate {
		switch r.Settled {
		case landing.RecoveryDone:
			fmt.Fprintf(f.opt.Stdout, "recovered=pr=%d issue=%d\n", h.PR, h.Lead)
		case landing.RecoveryRetired:
			f.tell(ctx, fmt.Sprintf("the unfinished landing of PR #%d (issue #%d) can no longer happen; its receipt is retired", h.PR, h.Lead))
		}
		f.retry.again = true
		return loopNext()
	}
	notes.tell(f.e.Warn)
	f.tell(ctx, r.Explain())
	if r.Outcome == landing.OutcomeRateLimited {
		return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitRateLimited, RetryAfter: int(r.RetryAfter.Seconds())})
	}
	// The receipt stays, pending or unproven. It holds its own issues and this
	// merge, not the rest of an untargeted run (#1707).
	if f.holdLanding(h) {
		f.hold(issue, true, "landing-receipt-pending")
		return loopNext()
	}
	word := "busy"
	if r.Pending {
		word = "unverified"
	}
	return loopError(fmt.Sprintf("merge-failed recovery=%s pending_pr=%d pending_issue=%d detail=%s", word, h.PR, h.Lead, r.Detail))
}

func (f *foreground) tell(ctx context.Context, text string) {
	planNotes("post-merge", "landing", text, func(line string) {
		if f.e.Warn != nil {
			f.e.Warn(line)
		}
	})
}

// ── armed pull requests ─────────────────────────────────────────────────────

// settleArmed looks at what became of the pull requests that earlier runs
// armed. A changed one is disarmed before anything else runs.
// repairBoards retries the board moves that earlier landings left (#1755). It
// never stops the run and never blocks a landing: a failure is a warning.
func (f *foreground) repairBoards(ctx context.Context) {
	if f.e.Landing == nil {
		return
	}
	found, err := f.e.Landing.RepairBoards(ctx)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(f.opt.Stdout, "warn reason=board-repair-unread")
	}
	for _, one := range found {
		switch one.State {
		case landing.BoardMoved:
			fmt.Fprintf(f.opt.Stdout, "board-repaired issue=%d tries=%d\n", one.Issue, one.Tries)
		case landing.BoardPending:
			fmt.Fprintf(f.opt.Stdout, "warn reason=board-repair-pending issue=%d tries=%d max=%d\n", one.Issue, one.Tries, landing.BoardRepairTries)
		case landing.BoardExhausted:
			fmt.Fprintf(f.opt.Stdout, "warn reason=board-repair-exhausted issue=%d tries=%d\n", one.Issue, one.Tries)
			f.tell(ctx, fmt.Sprintf("the board card of issue #%d could not be moved after %d tries; move it by hand (the merge and the rest of its bookkeeping are done)", one.Issue, one.Tries))
		default:
			fmt.Fprintf(f.opt.Stdout, "warn reason=board-repair-unreadable issue=%d\n", one.Issue)
		}
	}
}

func (f *foreground) settleArmed(ctx context.Context) bookkeeping.Step {
	var notes landingTrouble
	found, err := f.e.Landing.SettleArmed(context.WithValue(notes.keep(ctx), landingDriverKey{}, f), f.opt.Issue)
	if ctx.Err() != nil {
		return f.stopped(ctx)
	}
	if err != nil {
		notes.tell(f.e.Warn)
		return loopError("state-unavailable detail=armed-unread")
	}
	for _, one := range found {
		rec := one.Record
		f.warnings(one.Recovery.Warnings)
		f.postMerge(one.Recovery.Post)
		switch one.State {
		case landing.ArmedLanded:
			f.result.Issue = rec.Lead
			fmt.Fprintf(f.opt.Stdout, "recovered=pr=%d issue=%d\n", rec.PR, rec.Lead)
			return loopStop("merged pr=" + strconv.Itoa(rec.PR))
		case landing.ArmedOff:
			if one.Detail != "closed" && one.Detail != "settled" {
				f.tell(ctx, fmt.Sprintf("auto-merge of PR #%d was switched off: %s since it was armed at %s", rec.PR, armedWhy(one.Detail), rec.Head))
			}
		case landing.ArmedUnclear:
			notes.tell(f.e.Warn)
			f.tell(ctx, fmt.Sprintf("PR #%d was armed at %s and could not be checked (%s); look at its merge box", rec.PR, rec.Head, one.Detail))
			if f.opt.Issue == 0 || rec.Names(f.opt.Issue) || one.Detail == "disarm-failed" || one.Detail == "disarm-unproven" {
				return loopError(fmt.Sprintf("merge-failed recovery=unverified pending_pr=%d detail=%s", rec.PR, one.Detail))
			}
		}
	}
	return loopNext()
}

func armedWhy(detail string) string {
	switch detail {
	case "head-changed":
		return "its head changed"
	case "base-changed":
		return "its base branch changed"
	case "blocked-label":
		return "it was labelled blocked"
	}
	return "it changed"
}

// refusalDetail is the bounded cause on a stop line of a refused merge.
func refusalDetail(r landing.Result) string {
	switch {
	case r.Refusal.Reason != "":
		return " detail=" + r.Refusal.Reason
	case r.Reason != "" && r.Reason != "merge-refused":
		return " detail=" + r.Reason
	}
	return ""
}
