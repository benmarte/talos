package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func (e *Engine) nextFailure(ctx context.Context, err error) (router.Result, error) {
	if ctx.Err() != nil {
		return router.Result{}, ctx.Err()
	}
	var read *router.CollectError
	if errors.As(err, &read) && read.Read == "current-user" {
		if read.Cause == "auth" {
			return routeFailure(&router.Stop{Reason: router.StopIdentityRefused})
		}
		return router.Result{Action: router.Action{Kind: router.Wait, Reason: router.WaitIdentity, RetryAfter: 60}}, nil
	}
	stop := router.StopFor(err)
	if stop == nil && provider.ExitCode(err) == 7 {
		stop = router.RateLimitStop(err.Error())
	}
	if stop == nil {
		return router.Result{}, err
	}
	if stop.Reason == router.StopRateLimited {
		now, err := strconv.ParseInt(envValue(e.Env, "TALOS_NOW"), 10, 64)
		if err != nil {
			now = time.Now().Unix()
		}
		a, _ := stop.RetryAction(now)
		return router.Result{Action: a}, nil
	}
	return router.Result{Stop: stop}, nil
}

// TakeNext makes a single observation of the queue. A leased design sync or a
// provider deferral can require another decision, but never another collection
// or a second attempt at the same write. Only dispatch and merge transfer work.
func (e *Engine) TakeNext(ctx context.Context, store *leases.Store, issue int) (router.Result, error) {
	var state *router.State
	r, err := e.takeNext(ctx, store, issue, &state, func(err error) {
		if note := CollectNote("next", err); note != "" {
			decisionWarning(e.Warn, note)
		}
	}, true)
	e.Snapshot(ctx, state)
	return r, err
}

// CollectNote is the stderr line of a manual verb whose collect failed. The
// stop or wait line on stdout names the read; this one says what was wrong with
// it. It never repeats a provider's own words, which can hold private data.
func CollectNote(verb string, err error) string {
	var failed *router.CollectError
	var limited *router.RateLimited
	var text string
	switch {
	case errors.As(err, &limited):
		text = limited.Error()
	case errors.As(err, &failed) && failed.Read != "ci-wait": // that one quotes a local file error
		text = failed.Error()
	default:
		return ""
	}
	return strings.TrimSuffix(bookkeeping.Render([]bookkeeping.Line{{Key: "note", Value: "gate=" + verb + " msg=" + text}}), "\n")
}

// Let the retry policy observe the same blockers the router saw. A second
// read here could silently include a new, human-applied block. unread, when set,
// is told of a failed collect. holds is set for `talos next`, the router of
// execution.orchestrator: llm: an issue whose developer question holds its PR
// (#1766) is answered as an owner wait it cannot route past, with nothing
// written. The foreground leaves it to OwnerHold, which also resumes the
// developer round from a trusted reply.
func (e *Engine) takeNext(ctx context.Context, store *leases.Store, issue int, snapshot **router.State, unread func(error), holds bool) (router.Result, error) {
	if err := e.checkRoute(ctx); err != nil {
		return e.nextFailure(ctx, err)
	}
	if issue < 0 {
		return routeFailure(&router.Stop{Reason: router.StopUsage})
	}
	if envValue(e.Env, "TALOS_CLAIM_STATE") == "off:identity-refused" {
		return routeFailure(&router.Stop{Reason: router.StopIdentityRefused})
	}
	if store == nil {
		return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return e.nextFailure(ctx, err)
	}
	o, err := router.RouteOptionsFromLookup(e.routeLookup)
	if err != nil {
		return e.nextFailure(ctx, err)
	}
	if raw := envValue(e.Env, "TALOS_PROVIDER_DEFERRED"); raw != "" {
		for word := range strings.SplitSeq(raw, ",") {
			n, err := router.ParseIssue(word)
			if err != nil {
				return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
			}
			o.Deferred = append(o.Deferred, n)
		}
	}
	s, err := e.Collect(ctx, issue)
	if err != nil {
		if unread != nil && ctx.Err() == nil {
			unread(err)
		}
		return e.nextFailure(ctx, err)
	}
	if snapshot != nil {
		*snapshot = s
	}
	busy, err := store.LiveIssues()
	if err != nil {
		return leaseFailure(err)
	}
	for _, n := range busy {
		o.Leased = append(o.Leased, int(n))
	}
	common := filepath.Dir(store.Path())
	checker := e.RouteCriteria()
	var waiting *runner.ProviderWait
	var owner *router.Result // the first issue a developer question holds
	for {
		r, err := e.Next(ctx, s, issue, func(opts *router.RouteOptions) {
			opts.Leased, opts.DesignSynced, opts.Deferred = o.Leased, o.DesignSynced, o.Deferred
			opts.Criteria, opts.Evidence = checker, true
		})
		if err != nil {
			return e.nextFailure(ctx, err)
		}
		if r.Stop != nil {
			return e.nextFailure(ctx, r.Stop)
		}
		a := r.Action
		if issue != 0 && a.Issue != 0 && issue != a.Issue {
			return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
		}
		if a.Kind == router.DesignSync {
			if a.Issue <= 0 || o.DesignApproval != "owner" || slices.Contains(o.DesignSynced, a.Issue) {
				return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
			}
			o.DesignSynced = append(o.DesignSynced, a.Issue)
			if err := e.routeDesignSync(ctx, store, a.Issue); err != nil {
				if ctx.Err() != nil {
					return router.Result{}, ctx.Err()
				}
				var failure *leases.Error
				if errors.As(err, &failure) {
					if failure.Reason == leases.ReasonHeld {
						continue // the router now parks this issue for sync
					}
					return leaseFailure(err)
				}
				decisionWarning(e.Warn, fmt.Sprintf("warn reason=design-sync-failed issue=%d", a.Issue))
				if errors.Is(err, errDesignIdentity) {
					decisionWarning(e.Warn, fmt.Sprintf("note reason=design-identity issue=%d msg=%s", a.Issue, designIdentityHint))
				}
				if issue == 0 && e.hold != nil && designScoped(err) {
					// One failed approval request holds only its own issue (#1660).
					e.hold(a.Issue, "design-sync-failed")
					o.Deferred = append(o.Deferred, a.Issue)
					continue
				}
				return e.nextFailure(ctx, err)
			}
			continue
		}
		if issue == 0 && a.Kind == router.Wait && a.Reason == router.WaitDraft {
			status, err := store.Check(int64(a.Issue))
			if err != nil {
				return leaseFailure(err)
			}
			if status.State == leases.StateHeld {
				r = leaseWait(status.RetryAfter)
			}
		}
		if held, ok := nextHold(holds, common, a); ok {
			if issue == 0 && !slices.Contains(o.Deferred, a.Issue) {
				// It holds only its own issue: the others are routed on.
				o.Deferred = append(o.Deferred, a.Issue)
				if owner == nil {
					owner = &held
				}
				continue
			}
			return held, nil
		}
		asked, err := e.rewriteSpec(ctx, s, policy, &r)
		if err != nil {
			return e.nextFailure(ctx, err)
		}
		if a.Kind == router.Wait && a.Reason == router.WaitHumanMerge && r.Action.Kind == router.Dispatch && issue == 0 &&
			len(o.Leased) >= o.MaxParallel && !slices.Contains(o.Leased, a.Issue) {
			slices.Sort(o.Leased)
			r = router.Result{Action: router.Action{Kind: router.Wait, Reason: router.WaitCap, Held: o.Leased}}
		}
		a = r.Action
		switch a.Kind {
		case router.Dispatch, router.Merge:
			if a.Issue <= 0 || a.Kind == router.Merge && a.PR <= 0 {
				return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
			}
			if a.Kind == router.Dispatch {
				w, err := e.providerAnswer(ctx, common, a)
				if err != nil {
					return e.nextFailure(ctx, err)
				}
				if w != nil {
					if waiting == nil || w.RetryAfter < waiting.RetryAfter {
						waiting = w
					}
					if issue == 0 && !slices.Contains(o.Deferred, a.Issue) {
						o.Deferred = append(o.Deferred, a.Issue)
						continue
					}
					r = providerWait(waiting)
				}
			}
		case router.Wait:
			if waiting != nil {
				r = providerWait(waiting)
			} else if owner != nil {
				if r = *owner; r.Stop != nil {
					return r, nil
				}
			}
		case router.AskOwner:
		default:
			return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
		}
		busy := o.Leased
		if r.Action.Kind == router.Dispatch && r.Action.Stage == router.StageDeveloper {
			// What goes back to the developer hands nothing off.
			busy = append(slices.Clip(busy), r.Action.Issue)
		}
		e.recordHandoffs(ctx, common, s, policy, busy)
		if stop := e.contextStop(ctx, s, r.Action); stop != nil {
			return e.nextFailure(ctx, stop)
		}
		if err := ctx.Err(); err != nil {
			return router.Result{}, err
		}
		if r.Action.Kind == router.Dispatch || r.Action.Kind == router.Merge {
			return e.takeRoute(ctx, store, s, r, asked)
		}
		return r, nil
	}
}

// A handoff records observed evidence, not the mere absence of more work in
// the router. Failure to prove a candidate is never a driver failure.

func (e *Engine) recordHandoffs(ctx context.Context, common string, state *router.State, policy *router.StagePolicy, leased []int) {
	if len(state.PRs) == 0 || decisionKey(e.Config, "events.enabled") == "false" {
		return
	}
	var candidates []router.PR
	var checked, qaAfterCI bool
	for _, pr := range state.PRs {
		if pr.Owner || pr.N <= 0 || pr.Issue <= 0 || !receiptSHA.MatchString(pr.Head) || slices.Contains(leased, pr.Issue) {
			continue
		}
		switch pr.Stage {
		case router.PRReady, router.PRCI, router.PRHumanMerge, router.PRMerge, router.StageQA:
		default:
			continue
		}
		if len(pr.Open) > 0 || pr.Stage == router.StageQA {
			if len(pr.Open) > 1 || len(pr.Open) == 1 && pr.Open[0] != router.StageQA {
				continue
			}
			if !checked {
				checked = true
				if decisionKey(e.Config, "verify.qa_mode") == "ci" && decisionKey(e.Config, "merge.required_checks") != "" {
					d, err := resolveDecisions(ctx, e, false, nil)
					qaAfterCI = err == nil && d.ReadyGate != "qa-local" && d.QueueCI != "candidate"
				}
			}
			if !qaAfterCI {
				continue
			}
		}
		candidates = append(candidates, pr)
	}
	if len(candidates) == 0 {
		return
	}
	name, _ := e.Config.Text("events.path")
	path, err := events.ResolvePath(common, name)
	if err != nil {
		return
	}
	rows, _, err := events.Read(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	repo, _ := e.Config.Text("repo")
	if repo == "" {
		repo, _ = e.Config.Text("vcs.repo")
	}
	history := events.HandoffHistory(rows, repo)
	for _, p := range candidates {
		if history.Excludes(p.Issue, p.N, p.Head) || ctx.Err() != nil {
			continue
		}
		if e.handoffProven(ctx, state, policy, p) && ctx.Err() == nil {
			row := events.Event{"event": "engineering_handoff", "role": "orchestrator", "repo": repo,
				"issue": p.Issue, "pr": p.N, "sha": p.Head, "stage": p.Stage}
			if err := events.Append(ctx, path, row); err != nil {
				return
			}
		}
	}
}

func (e *Engine) handoffProven(ctx context.Context, state *router.State, policy *router.StagePolicy, pr router.PR) bool {
	n := strconv.Itoa(pr.N)
	if _, err := e.Gate.Do(ctx, "pr-mergeable", []string{n}, nil); err != nil {
		return false
	}
	_, err := e.Gate.Do(ctx, "pr-checks-required", []string{n, "--no-requeue"}, nil)
	if err != nil {
		switch {
		case strings.Contains(err.Error(), "pr-checks-required: unread:"):
			return false
		case provider.ExitCode(err) == 2 && strings.Contains(err.Error(), "pr-checks-required: pending or missing:"):
		case provider.ExitCode(err) == 1 && strings.Contains(err.Error(), "merge.required_checks is empty") && decisionKey(e.Config, "merge.required_checks") == "":
		default:
			return false
		}
	}
	s := routeSpec{e: e, issue: pr.Issue, pr: pr.N}
	if s.compare(ctx) != nil || !(s.status == "same" || s.status == "keep" && !s.qa) {
		return false
	}
	if check, err := s.mapping(ctx, state, policy); err != nil || !check.OK {
		return false
	}
	if owed, _, err := s.intake(ctx, state, policy); err != nil || owed != "" {
		return false
	}
	out, err := e.Gate.Do(ctx, "pr-head", []string{n}, nil)
	return err == nil && strings.TrimRight(string(out), "\n") == pr.Head
}

func providerWait(w *runner.ProviderWait) router.Result {
	return router.Result{Action: router.Action{Kind: router.Wait, Reason: w.Reason, RetryAfter: w.RetryAfter,
		Account: w.Account, Until: w.Until, Model: w.Model}}
}

// Only the first line of a kept round is relevant to admission. Never read
// the summary here or follow a link to one.
func keptHead(path string) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	line, err := bufio.NewReaderSize(f, 41).ReadSlice('\n')
	if err != nil || !receiptSHA.Match(line[:len(line)-1]) {
		return ""
	}
	return string(line[:len(line)-1])
}

func (e *Engine) providerAnswer(ctx context.Context, common string, a router.Action) (*runner.ProviderWait, error) {
	if decisionKey(e.Config, "admission.provider_slots") == "" {
		info, err := os.Stat(filepath.Join(filepath.Dir(common), ".talos", "providers.json"))
		if errors.Is(err, os.ErrNotExist) || err == nil && info.Size() == 0 {
			return nil, nil
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, &router.Stop{Reason: router.StopConfigInvalid}
		}
	}
	role := a.Stage
	if a.PR > 0 && role != router.StageDeveloper && a.Reason != "spec-repair" {
		// A kept fix at this head runs before the selected reviewer.
		n := strconv.Itoa(a.PR)
		if kept := keptHead(filepath.Join(common, "talos-fix-resume."+n)); kept != "" {
			out, err := e.Gate.Do(ctx, "pr-head", []string{n}, nil)
			if err != nil {
				return nil, err
			}
			if strings.TrimRight(string(out), "\n") == kept {
				role = router.StageDeveloper
			}
		}
	}
	r, err := e.stageRunner()
	if err != nil {
		return nil, &router.Stop{Reason: router.StopConfigInvalid}
	}
	models, err := e.runModels()
	if err != nil {
		return nil, &router.Stop{Reason: router.StopConfigInvalid}
	}
	wait, err := r.Availability(runner.Request{Role: role, Issue: a.Issue, Models: models, Dir: e.Dir, Env: e.Env, Driven: true}, common)
	if err != nil {
		return nil, &router.Stop{Reason: router.StopConfigInvalid}
	}
	return wait, nil
}

// Approval reads must use the provider's verified projection. Neither a label
// nor a comment body supplied separately from it is an owner decision.
func (e *Engine) ownerDocument(ctx context.Context, issue int) ([]byte, error) {
	return e.Gate.Do(provider.WithDesignReview(ctx, "owner"), "view-issue", []string{strconv.Itoa(issue), "--spec"}, nil)
}

func (e *Engine) designStill(ctx context.Context, s *router.State, result router.Result) (bool, error) {
	a := result.Action
	if a.PR != 0 || decisionKey(e.Config, "design.approval") != "owner" ||
		(a.Stage != router.StageDeveloper && a.Stage != router.StageDesigner && a.Stage != router.StageThreat) {
		return true, nil
	}
	was, found := result.Evidence.DesignGates[a.Issue]
	if !found {
		// A developer fix on an open PR is already past the design gate.
		return a.Stage == router.StageDeveloper && slices.ContainsFunc(s.PRs, func(pr router.PR) bool { return pr.Issue == a.Issue }), nil
	}
	doc, err := e.ownerDocument(ctx, a.Issue)
	if err != nil {
		return false, err
	}
	g, err := router.OwnerDesignGate(doc)
	if err != nil || g.Key() != was {
		return false, err
	}
	if a.Stage != router.StageDeveloper {
		return true, nil
	}
	members, ok := result.Evidence.DesignMembers[a.Issue]
	if !ok || (g.State != router.DesignApproved && g.State != router.DesignMissing) {
		return false, nil
	}
	out, err := e.Gate.Do(ctx, "batch-members", []string{strconv.Itoa(a.Issue)}, nil)
	if err != nil {
		return false, err
	}
	for row := range strings.Lines(string(out)) {
		word := strings.TrimSuffix(strings.TrimSuffix(row, "\n"), "\r")
		n, err := router.ParseIssue(word)
		if err != nil || strconv.Itoa(n) != word || !strings.HasPrefix(members, word+" ") {
			return false, nil
		}
		doc, err := e.ownerDocument(ctx, n)
		if err != nil {
			return false, err
		}
		g, err := router.OwnerDesignGate(doc)
		if err != nil || (g.State != router.DesignApproved && g.State != router.DesignMissing) {
			return false, err
		}
		members, ok = strings.CutPrefix(members, word+" "+g.Key()+"\n")
		if !ok {
			return false, nil
		}
	}
	return members == "", nil
}

func (e *Engine) routeDesignSync(ctx context.Context, store *leases.Store, issue int) error {
	grant, err := store.Acquire(ctx, int64(issue), nil)
	if err != nil {
		return err
	}
	l := routeLease{store, grant.Lease}
	defer e.releaseRoute(l)
	return e.syncLeasedDesign(ctx, issue, false, l)
}

// syncDesign runs after the designer, under the lease held by done.
func (e *Engine) syncDesign(ctx context.Context, issue int, afterDesigner bool) error {
	if err := e.checkRoute(ctx); err != nil {
		return err
	}
	store, err := e.LeaseStore()
	if err != nil {
		return err
	}
	status, err := store.Check(int64(issue))
	if err != nil {
		return err
	}
	if status.Lease == nil || status.Lease.PID != int64(store.HolderPID()) {
		return &router.Stop{Reason: router.StopDesignSyncFailed}
	}
	return e.syncLeasedDesign(ctx, issue, afterDesigner, routeLease{store, *status.Lease})
}

func (e *Engine) syncLeasedDesign(ctx context.Context, issue int, afterDesigner bool, l routeLease) error {
	failed := &router.Stop{Reason: router.StopDesignSyncFailed}
	if decisionKey(e.Config, "design.approval") != "owner" || issue <= 0 {
		return failed
	}
	n := strconv.Itoa(issue)
	posted := false
	for {
		doc, err := e.ownerDocument(ctx, issue)
		if err != nil {
			if !posted && provider.ExitCode(err) == 7 {
				return err
			}
			return failed
		}
		note, remove, add, err := router.OwnerPlan(doc, afterDesigner)
		if err != nil || posted && note != "" {
			return failed // never replay an unconfirmed request
		}
		if err := e.checkRoute(ctx); err != nil {
			return err
		}
		if err := l.check(ctx); err != nil {
			return err
		}
		if note != "" {
			if _, err := e.Gate.Do(provider.WithDesignSync(ctx), "comment-issue", []string{n, "--body-file", "-"}, []byte(note)); err != nil {
				return failed
			}
			posted = true
			continue // Only the post-write projection may authorize label changes.
		}
		if len(remove)+len(add) == 0 {
			gate, err := router.OwnerDesignGate(doc)
			if err == nil && gate.Hint == "design-identity" {
				return errDesignIdentity
			}
			if err != nil || gate.State == router.DesignBlocked || posted && gate.State == router.DesignMissing ||
				gate.Hint == "design-events-unread" {
				return failed
			}
			return nil
		}
		args := []string{n}
		for _, label := range remove {
			args = append(args, "--remove", label)
		}
		for _, label := range add {
			args = append(args, "--add", label)
		}
		if _, err := e.Gate.Do(provider.WithDesignSync(ctx), "label-issue", args, nil); err != nil {
			return failed
		}
		return nil
	}
}

// routeSpec shares the exact checked projection with the chosen dispatch. A
// failed read stays failed for this pass; it is never retried into a new spec.
type routeSpec struct {
	e      *Engine
	issue  int
	pr     int
	doc    []byte
	err    error
	asked  string
	status string
	qa     bool
}

func (s *routeSpec) document(ctx context.Context) ([]byte, error) {
	if s.doc == nil && s.err == nil {
		mode := "0"
		switch decisionKey(s.e.Config, "design.approval") {
		case "owner":
			mode = "owner"
		case "pm":
			if decisionKey(s.e.Config, "roles.designer") == "true" {
				mode = "1"
			}
		}
		s.doc, s.err = s.e.Gate.Do(provider.WithDesignReview(ctx, mode), "view-issue", []string{strconv.Itoa(s.issue), "--spec"}, nil)
		if s.err == nil && len(s.doc) == 0 {
			s.err = &router.Stop{Reason: router.StopStateUnavailable}
		}
	}
	return s.doc, s.err
}

func (s *routeSpec) compare(ctx context.Context) error {
	s.status = "unread"
	thread, err := s.e.Gate.Do(ctx, "read-comments", []string{strconv.Itoa(s.pr)}, nil)
	if err != nil {
		if provider.ExitCode(err) == 7 || ctx.Err() != nil {
			return err
		}
		return nil
	}
	if !json.Valid(thread) {
		return nil
	}
	stamp, ok := bookkeeping.ReadSpecStamp(ctx, s.e.Gate, s.e.Config.Get, thread)
	if !ok {
		return nil
	}
	if stamp.Key == "" {
		s.status = "none"
		return nil
	}
	doc, err := s.document(ctx)
	if err != nil {
		if provider.ExitCode(err) == 7 || ctx.Err() != nil {
			return err
		}
		return nil
	}
	key, err := router.SpecKey(doc)
	if err != nil {
		return nil
	}
	s.qa = stamp.QA
	switch {
	case key == stamp.Key:
		s.status = "same"
	case stamp.Markers != "" && router.MarkerOnlyChange(doc, stamp.Markers, strings.Split(stamp.Tests, ",")):
		s.status, s.asked = "keep", key
	default:
		s.status = "changed"
	}
	return nil
}

func (s *routeSpec) qaApplies(ctx context.Context, state *router.State, policy *router.StagePolicy) (bool, error) {
	if !policy.Enabled[router.StageQA] || len(policy.When[router.StageQA]) == 0 {
		return policy.Enabled[router.StageQA], nil
	}
	if s.pr == 0 {
		doc, err := s.document(ctx)
		if err != nil {
			return false, err
		}
		return policy.StageApplies(router.StageQA, doc)
	}
	for _, p := range state.PRs {
		if p.N == s.pr && p.QAApplicable != nil {
			return *p.QAApplicable, nil
		}
	}
	doc, err := s.e.Gate.Do(ctx, "view-pr", []string{strconv.Itoa(s.pr)}, nil)
	if err != nil {
		return false, err
	}
	var view struct {
		Labels []struct{ Name string } `json:"labels"`
	}
	if json.Unmarshal(doc, &view) != nil || view.Labels == nil {
		return false, &router.Stop{Reason: router.StopStateUnavailable}
	}
	labels := make([]string, len(view.Labels))
	for i, l := range view.Labels {
		if l.Name == "" {
			return false, &router.Stop{Reason: router.StopStateUnavailable}
		}
		labels[i] = l.Name
	}
	active, err := s.e.Gate.ActiveApprovals(ctx, s.pr, labels, true)
	return slices.Contains(active, router.StageQA), err
}

// Only a parser refusal can send work back to PM. A missing checklist on an
// issue which never had a PM spec is not itself grounds for repair.
func (s *routeSpec) mapping(ctx context.Context, state *router.State, policy *router.StagePolicy) (criteria.SpecCheckResult, error) {
	applies, err := s.qaApplies(ctx, state, policy)
	if err != nil || !applies {
		return criteria.SpecCheckResult{OK: err == nil}, err
	}
	doc, err := s.document(ctx)
	if err != nil {
		return criteria.SpecCheckResult{}, err
	}
	text, err := criteria.SpecText(doc)
	if err != nil {
		return criteria.SpecCheckResult{}, &router.Stop{Reason: router.StopStateUnavailable}
	}
	check := criteria.SpecCheck([]byte(text))
	if check.Slug == criteria.SlugCriteriaMissing && !bookkeeping.HasPostedSpec(doc) {
		return criteria.SpecCheckResult{OK: true}, nil
	}
	return check, nil
}

// usable judges the spec of an issue whose spec stages were skipped, where the
// question is not only whether a posted mapping parses but whether QA could use
// the spec at all. A failed read is an error, never an unusable spec.
func (s *routeSpec) usable(ctx context.Context, qa bool) (criteria.SpecCheckResult, error) {
	doc, err := s.document(ctx)
	if err != nil {
		return criteria.SpecCheckResult{}, err
	}
	text, err := criteria.SpecText(doc)
	if err != nil {
		return criteria.SpecCheckResult{}, &router.Stop{Reason: router.StopStateUnavailable}
	}
	if check := criteria.SpecCheck([]byte(text)); !check.OK && (qa || check.Slug == criteria.SlugCriteriaMissing) {
		return check, nil
	}
	spec := (&criteria.Engine{Client: s.e.Gate}).SpecUsable(ctx, strconv.Itoa(s.issue), doc, !qa)
	switch {
	case ctx.Err() != nil:
		return criteria.SpecCheckResult{}, ctx.Err()
	case spec.Why == "":
		return criteria.SpecCheckResult{OK: true}, nil
	case strings.HasPrefix(spec.Why, "batch members unreadable"):
		return criteria.SpecCheckResult{}, &router.Stop{Reason: router.StopStateUnavailable}
	}
	return criteria.SpecCheckResult{Slug: router.WaitSpecFault, Reason: spec.Why}, nil
}

// intake is the spec stage that the issue of an open PR still owes: the
// validator while it is only ready, else the PM. It is empty when the issue is
// past its intake, has a spec QA can use, or has neither stage in its flow.
func (s *routeSpec) intake(ctx context.Context, state *router.State, policy *router.StagePolicy) (string, criteria.SpecCheckResult, error) {
	var check criteria.SpecCheckResult
	label := ""
	for _, p := range state.PRs {
		if p.N == s.pr {
			label = p.Intake
		}
	}
	if label == "" {
		return "", check, nil
	}
	qa, err := s.qaApplies(ctx, state, policy)
	if err != nil {
		return "", check, err
	}
	if check, err = s.usable(ctx, qa); err != nil || check.OK {
		return "", check, err
	}
	stages := []string{router.StagePM}
	if label == router.ReadyLabel {
		stages = []string{router.StageValidator, router.StagePM}
	}
	for _, stage := range stages {
		on, err := policy.StageApplies(stage, s.doc)
		if err != nil {
			return "", check, &router.Stop{Reason: router.StopStateUnavailable}
		}
		if on {
			return stage, check, nil
		}
	}
	return "", check, nil
}

// refusalLine can be quoted in a comment: it never carries a marker.
func refusalLine(check criteria.SpecCheckResult) string {
	return strings.ReplaceAll(check.Line(), "<!--", "<!- -")
}

func (s *routeSpec) repair(ctx context.Context, policy *router.StagePolicy, check criteria.SpecCheckResult) (router.Action, error) {
	decisionWarning(s.e.Warn, refusalLine(check))
	pm, err := policy.StageApplies(router.StagePM, s.doc)
	if err != nil {
		return router.Action{}, &router.Stop{Reason: router.StopStateUnavailable}
	}
	if pm {
		_, err = s.e.Gate.Do(ctx, "check-attempt", []string{strconv.Itoa(s.issue)}, nil)
		switch {
		case err == nil:
		case provider.ExitCode(err) == 1 && (strings.Contains(err.Error(), "max_total_dispatches") || strings.Contains(err.Error(), "pm consecutive attempts")):
			pm = false
		case provider.ExitCode(err) == 1 && strings.Contains(err.Error(), "max_fix_attempts"):
		case provider.ExitCode(err) == 7:
			return router.Action{}, err
		default:
			return router.Action{}, &router.Stop{Reason: router.StopStateUnavailable}
		}
	}
	if pm {
		return router.Action{Kind: router.Dispatch, Stage: router.StagePM, Reason: "spec-repair", Issue: s.issue, PR: s.pr}, nil
	}
	return router.Action{Kind: router.Wait, Reason: router.WaitSpecFault, Issue: s.issue, Fault: check.Slug}, nil
}

func (e *Engine) rewriteSpec(ctx context.Context, state *router.State, policy *router.StagePolicy, result *router.Result) (string, error) {
	a := result.Action
	s := routeSpec{e: e, issue: a.Issue, pr: a.PR, doc: result.Evidence.Specs[a.Issue]}
	compare := false
	switch {
	case a.Kind == router.Dispatch && a.Stage == router.StageDeveloper:
		if a.PR == 0 {
			for _, p := range state.PRs {
				if p.Issue == a.Issue {
					s.pr, compare = p.N, true
					break
				}
			}
		}
	case a.Kind == router.Dispatch && a.Stage == router.StagePM:
		if a.Shape != "" || !slices.Contains(result.Evidence.SpecDeclined, a.Issue) {
			return "", nil
		}
	case a.Kind == router.Merge, a.Kind == router.Dispatch && a.PR > 0,
		a.Kind == router.Wait && (a.Reason == router.WaitDraft || a.Reason == router.WaitHumanMerge):
		compare = true
	default:
		return "", nil
	}
	if s.issue <= 0 || compare && s.pr <= 0 {
		return "", &router.Stop{Reason: router.StopStateUnavailable}
	}
	unread := router.Action{Kind: router.Wait, Reason: router.WaitSpecUnread, Issue: s.issue, PR: s.pr}
	owed := false
	if compare && a.Stage != router.StageDeveloper {
		// The PR does not stand in for the spec stages: without a spec there is
		// nothing to review, test or merge it against. PM takes the repair
		// shape, which leaves the work with this PR and not a new developer.
		stage, check, err := s.intake(ctx, state, policy)
		switch {
		case err != nil && (provider.ExitCode(err) == 7 || ctx.Err() != nil):
			return "", err
		case err != nil && s.err == nil:
			return "", &router.Stop{Reason: router.StopStateUnavailable}
		case err != nil:
			a, owed = unread, true
		case stage == router.StageValidator:
			decisionWarning(e.Warn, refusalLine(check))
			a, owed = router.Action{Kind: router.Dispatch, Stage: stage, Issue: s.issue}, true
		case stage == router.StagePM:
			if a, err = s.repair(ctx, policy, check); err != nil {
				return "", err
			}
			owed = true
		}
	}
	if compare && !owed {
		if err := s.compare(ctx); err != nil {
			return "", err
		}
		switch s.status {
		case "unread":
			decisionWarning(e.Warn, fmt.Sprintf("warn reason=spec-stamp-unread issue=%d pr=%d", s.issue, s.pr))
			if a.Kind == router.Merge {
				a = unread
			}
		case "changed":
			a = router.Action{Kind: router.Dispatch, Stage: router.StageDeveloper, Reason: "spec-changed", Issue: s.issue, PR: s.pr}
		case "keep":
			if s.qa && decisionKey(e.Config, "roles.qa") != "false" && (a.Kind == router.Merge || a.Reason == router.WaitHumanMerge) {
				a = router.Action{Kind: router.Dispatch, Stage: router.StageQA, Issue: s.issue, PR: s.pr}
			}
		}
	}
	if !owed && (a.Kind == router.Dispatch || a.Reason == router.WaitDraft) {
		check, err := s.mapping(ctx, state, policy)
		if err != nil {
			if provider.ExitCode(err) == 7 || ctx.Err() != nil {
				return "", err
			}
			if s.err == nil || s.pr == 0 {
				return "", &router.Stop{Reason: router.StopStateUnavailable}
			}
			a = unread
		} else if !check.OK {
			a, err = s.repair(ctx, policy, check)
			if err != nil {
				return "", err
			}
		}
	}
	if s.doc != nil && s.err == nil {
		if result.Evidence.Specs == nil {
			result.Evidence.Specs = map[int][]byte{}
		}
		result.Evidence.Specs[s.issue] = s.doc
	}
	if a.Kind != router.Merge && a.Stage != router.StageQA {
		result.Due = nil
	}
	result.Action = a
	return s.asked, nil
}
