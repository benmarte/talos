package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// Sweep reconciles hosted issues and stale local work. The arguments protect
// this run's worktrees; they are not a grant to act on the listed issues.
func (e *Engine) Sweep(ctx context.Context, issues []int, stdout, stderr io.Writer) int {
	if slices.ContainsFunc(issues, func(n int) bool { return n <= 0 }) {
		fmt.Fprintln(stdout, "stop reason=usage")
		return 2
	}
	if e.Landing == nil || e.Lanes == nil {
		fmt.Fprintln(stdout, "stop reason=scratch-unavailable")
		return 1
	}
	if err := e.WorktreeAccess(ctx, "sweep", 0, 0, ""); err != nil {
		var stop *router.Stop
		switch {
		case errors.As(err, &stop):
			fmt.Fprintln(stdout, stop)
		case envValue(e.Env, "TALOS_RESULT_READONLY") == "1" || envValue(e.Env, "TALOS_RESULT_CONTEXT") != "" ||
			envValue(e.Env, "TALOS_ROLE") != "" || envValue(e.Env, "TALOS_DISPATCH_ID") != "":
			fmt.Fprintln(stdout, "stop reason=result-readonly")
		default:
			fmt.Fprintln(stdout, "stop reason=scratch-unavailable")
		}
		return 1
	}
	lock, err := e.Landing.TryBase(ctx)
	if err != nil {
		fmt.Fprintln(stdout, "stop reason=scratch-unavailable")
		return 1
	}
	skip := lock == nil
	if lock != nil {
		defer lock.Release()
		pending, err := e.Landing.Pending(ctx)
		skip = err != nil || pending != nil
	}
	if skip {
		fmt.Fprintln(stdout, "sweep=skipped\nwarn reason=landing-pending")
		return 0
	}
	e.sweepObservers(ctx)
	if ctx.Err() != nil {
		return 1
	}
	fmt.Fprintln(stdout, "sweep=done")
	s := hostedSweep{e: e, lock: lock, out: stdout, diag: stderr}
	s.run(ctx, issues)
	if ctx.Err() != nil {
		return 1
	}
	return 0
}

type hostedSweep struct {
	e         *Engine
	lock      *landing.BaseLock
	out, diag io.Writer
}

func (s *hostedSweep) do(ctx context.Context, verb string, args []string, body []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = provider.WithNotices(ctx, func(line string) {
		io.WriteString(s.diag, bookkeeping.Render([]bookkeeping.Line{{Key: "note", Value: "sweep=" + verb + " msg=" + line}}))
	})
	out, err := s.e.Gate.Do(ctx, verb, args, body)
	if err != nil && ctx.Err() == nil && s.e.filePlan() {
		planNote(s.diag, "sweep", verb, err.Error()) // such as a missing plan file
	}
	return out, err
}

// A provider throttle ends this pass, including when the throttled operation
// was a write. It isn't a negative verdict and must never trigger a retry here.
func (s *hostedSweep) interrupted(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	var limited *router.RateLimited
	if provider.ExitCode(err) != 7 && !errors.As(err, &limited) {
		return false
	}
	result, _ := s.e.nextFailure(ctx, err)
	fmt.Fprintf(s.out, "wait reason=rate-limited retry_after_s=%d\n", result.Action.RetryAfter)
	return true
}

func (e *Engine) sweepScope(ctx context.Context, data []byte) (string, error) {
	me, err := e.operator(ctx)
	if err != nil {
		return ",", err
	}
	if me == "" {
		return "-", nil
	}
	scope, err := e.routeReads().SweepScope(ctx, data, me)
	if err != nil {
		return ",", err
	}
	return scope, nil
}

func (s *hostedSweep) run(ctx context.Context, keep []int) {
	data, err := s.do(ctx, "list-issues", nil, nil)
	if s.interrupted(ctx, err) {
		return
	}
	var plan *sweepPlan
	if err == nil {
		if s.e.filePlan() {
			plan = readPlanItems(data)
		} else {
			plan = readSweepIssues(data)
		}
	}
	if plan == nil {
		fmt.Fprintln(s.out, "warn reason=issues-unlisted")
	} else {
		scope, err := s.e.sweepScope(ctx, data)
		if s.interrupted(ctx, err) {
			return
		}
		if err != nil {
			var read *router.CollectError
			if errors.As(err, &read) && read.Read == "current-user" {
				fmt.Fprintln(s.out, "warn reason=identity-unavailable")
			} else {
				fmt.Fprintln(s.out, "warn reason=assignees-unlisted")
			}
		}
		if scope == "," {
			plan = nil
		} else {
			plan.scope(scope)
			if !s.heal(ctx, plan) {
				return
			}
		}
	}

	result, err := s.e.sweepWorktreesHeld(ctx, keep)
	if err != nil {
		fmt.Fprintln(s.out, "warn reason=worktree-sweep-failed")
	} else if !result.LanesShared {
		io.WriteString(s.out, bookkeeping.Render([]bookkeeping.Line{{Key: "worktree_sweep", Value: sweepSummary(result)}}))
	}
	data, err = s.do(ctx, "list-prs", nil, nil)
	if s.interrupted(ctx, err) {
		return
	}
	var prs sweepPulls
	if err == nil {
		prs = readSweepPulls(data, s.e.Base)
	}
	if prs.inFlight == nil {
		fmt.Fprintln(s.out, "warn reason=prs-unlisted")
	}
	var blocked, ready []int
	var epics []*sweepIssue
	if plan != nil {
		trust := s.e.Gate.Trust(ctx)
		if trust.Verify && trust.Login == "" && len(trust.Authors) == 0 {
			fmt.Fprintln(s.out, "warn reason=trust-unverified issue=")
		}
		blocked, epics, ready = plan.rest(prs, trust, decisionKey(s.e.Config, "roles.planner") == "true")
	}
	s.backlog(ctx, blocked, prs.blocked)
	for _, epic := range epics {
		if !s.epic(ctx, epic) {
			return
		}
	}
	for _, n := range ready {
		_, err := s.do(ctx, "label-issue", []string{strconv.Itoa(n), "--add", router.ReadyLabel}, nil)
		if s.interrupted(ctx, err) {
			return
		}
		if err != nil {
			fmt.Fprintf(s.out, "warn reason=unblock-failed issue=%d\n", n)
		} else {
			fmt.Fprintf(s.out, "unblocked=%d\n", n)
		}
	}
}

func (s *hostedSweep) heal(ctx context.Context, plan *sweepPlan) bool {
	for i := range plan.issues {
		issue := &plan.issues[i]
		if !issue.mine || issue.attempted || !issue.pipeline && issue.lead == 0 {
			continue
		}
		n := issue.Number
		lookup := n
		if issue.lead != 0 {
			lookup = issue.lead
		}
		data, err := s.do(ctx, "find-pr", []string{strconv.Itoa(lookup), "merged"}, nil)
		if s.interrupted(ctx, err) {
			return false
		}
		if provider.ExitCode(err) == 2 {
			fmt.Fprintf(s.out, "warn reason=find-pr-unverified issue=%d\n", n)
			continue
		}
		pr, ok := sweepMergedPR(data)
		if err != nil || !ok {
			fmt.Fprintf(s.out, "warn reason=find-pr-failed issue=%d\n", n)
			continue
		}
		if pr == 0 {
			continue
		}
		if !s.healOne(ctx, plan, issue, pr, issue.lead != 0) {
			return false
		}
		if issue.lead == 0 {
			for _, member := range plan.members[n] {
				if !member.attempted && !s.healOne(ctx, plan, member, pr, true) {
					return false
				}
			}
		}
	}
	return true
}

func (s *hostedSweep) healOne(ctx context.Context, plan *sweepPlan, issue *sweepIssue, pr int, member bool) bool {
	issue.attempted = true
	fmt.Fprintf(s.out, "heal=%d pr=%d\n", issue.Number, pr)
	err := s.e.healMerged(withNoteKey(ctx, "sweep"), s.lock, pr, issue.Number, member, s.out, s.diag)
	if err == nil {
		delete(plan.open, issue.Number)
	}
	return !s.interrupted(ctx, err)
}

func (s *hostedSweep) epic(ctx context.Context, issue *sweepIssue) bool {
	const label = "pipeline:epic-children-done"
	n := strconv.Itoa(issue.Number)
	carried := slices.Contains(issue.Labels, label)
	details, err := s.do(ctx, "check-epic-acceptance", []string{n}, nil)
	if s.interrupted(ctx, err) {
		return false
	}
	switch provider.ExitCode(err) {
	case 0:
		_, err = s.do(ctx, "close-issue", []string{n, "All sub-issues resolved."}, nil)
		if s.interrupted(ctx, err) {
			return false
		}
		if err != nil {
			fmt.Fprintf(s.out, "warn reason=epic-close-failed issue=%s\n", n)
			return true
		}
		if carried {
			_, err = s.do(ctx, "label-issue", []string{n, "--remove", label}, nil)
			if s.interrupted(ctx, err) {
				return false
			}
			if err != nil {
				fmt.Fprintf(s.out, "warn reason=epic-label-failed issue=%s\n", n)
			}
		}
		fmt.Fprintf(s.out, "epic=%s action=closed\n", n)
	case 2:
		fmt.Fprintf(s.out, "warn reason=epic-acceptance-unsupported epic=%s\n", n)
	default:
		// An unreadable description isn't a list of unticked boxes.
		if provider.ExitCode(err) != 1 || len(details) == 0 {
			fmt.Fprintf(s.out, "warn reason=epic-acceptance-unverified epic=%s\n", n)
			return true
		}
		if carried {
			fmt.Fprintf(s.out, "epic=%s action=waiting\n", n)
			return true
		}
		_, err = s.do(ctx, "label-issue", []string{n, "--add", label}, nil)
		if s.interrupted(ctx, err) {
			return false
		}
		if err != nil {
			fmt.Fprintf(s.out, "warn reason=epic-label-failed issue=%s\n", n)
			return true
		}
		body := s.e.epicComment(n, string(details))
		if body != "" {
			_, err = s.do(ctx, "comment-issue", []string{n, "--body-file", "-"}, []byte(body+"\n"))
			if s.interrupted(ctx, err) {
				return false
			}
		}
		if body == "" || err != nil {
			fmt.Fprintf(s.out, "warn reason=epic-comment-failed issue=%s\n", n)
		}
		fmt.Fprintf(s.out, "epic=%s action=pending\n", n)
	}
	return true
}

func sweepSummary(result lanes.SweepResult) string {
	kept := 0
	for _, tree := range result.Preserved {
		if tree.Reason != "lane-home" && tree.Reason != "current-checkout" {
			kept++
		}
	}
	units := "KMGT"
	value := float64((result.Freed + 1023) / 1024)
	for value >= 1024 && len(units) > 1 {
		value /= 1024
		units = units[1:]
	}
	precision := 1
	if value == float64(int64(value)) {
		precision = 0
	}
	line := fmt.Sprintf("talos:worktree-sweep removed=%d kept=%d freed=%.*f%s branches_deleted=%d", len(result.Removed), kept, precision, value, units[:1], len(result.Branches))
	if len(result.Branches) > 0 {
		line += " branches=" + strings.Join(result.Branches, ",")
	}
	return line
}
