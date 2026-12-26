package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

type preparedReview struct {
	x    Execution
	plan stagePlan
}
type reviewAnswer struct {
	x   Execution
	err error
}

func reviewOrder(role string) int {
	switch role {
	case router.StageReviewer:
		return 1
	case router.StageSecurity:
		return 2
	case router.StageAdversarial:
		return 3
	}
	return 0
}

// Never speculate across a spend/slot decision, a hook, or an observer. Runner
// preflight separately checks account, model, tools and fallback restrictions.
func (e *Engine) mayOverlap(req prompt.Request, run bookkeeping.StageRun) bool {
	if reviewOrder(req.Role) == 0 || req.Shape != prompt.First || len(req.Prior) != 0 || req.PR <= 0 || run.EnvRetried ||
		envValue(e.Env, "TALOS_STAGE_RESULTS") != "1" || envValue(e.Env, "TALOS_PARALLEL_REVIEWS") != "1" || envValue(e.Env, "TALOS_BUDGET_STRICT") == "1" {
		return false
	}
	if !run.InBatch && !req.Draft && decisionKey(e.Config, "roles.fix_on_first_findings") != "true" {
		return false
	}
	for _, v := range e.Env {
		if strings.HasPrefix(v, "TALOS_RESOURCE_SLOTS=") {
			return false
		}
	}
	for _, key := range []string{"hooks.pre_dispatch", "hooks.post_stage", "admission.provider_slots", "observers"} {
		if s, _ := e.Config.Text(key); s != "" && s != "[]" {
			return false
		}
	}
	budget, _ := e.Config.Text("limits.tokens_per_issue")
	return budget == "" || budget == "0"
}

func (e *Engine) reviewCheckout(ctx context.Context, head string) bool {
	repo := NewRepository(e.Dir, e.Env)
	if current, err := repo.Commit(ctx, "HEAD"); err != nil || current != head {
		return false
	}
	if dirty, err := e.Lanes.Dirty(ctx); err != nil || len(dirty) != 0 {
		return false
	}
	file, err := repo.git(ctx, "rev-parse", "--path-format=absolute", "--git-path", "talos-restored")
	if err != nil {
		return false
	}
	path := strings.TrimSuffix(string(file), "\n")
	if !filepath.IsAbs(path) {
		return false
	}
	_, err = os.Lstat(path)
	return os.IsNotExist(err)
}

// A missing label is not enough on its own. Respect the live decision about
// specialists, order and exclusions, and never infer past an intervening stage.
func (e *Engine) dueReviews(ctx context.Context, req prompt.Request, head string, round *bookkeeping.Round) []string {
	snap, err := e.Gate.Snapshot(ctx, req.PR)
	if err != nil || snap.Head != head || snap.Base != e.Base || slices.Contains(snap.Labels, "pipeline:blocked") || slices.Contains(snap.Labels, "pipeline:needs-owner") {
		return nil
	}
	raw, err := e.Gate.Do(ctx, "view-issue", []string{strconv.Itoa(req.Issue)}, nil)
	var issue struct {
		Labels []sweepLabel
		State  string
	}
	if err != nil || json.Unmarshal(raw, &issue) != nil || !strings.EqualFold(issue.State, "open") || issue.Labels == nil || slices.Contains(issue.Labels, "pipeline:blocked") || slices.Contains(issue.Labels, "pipeline:needs-owner") || slices.Contains(issue.Labels, "") {
		return nil
	}
	active, err := e.Gate.ActiveApprovals(ctx, req.PR, snap.Labels, true)
	if err != nil {
		return nil
	}
	missing, err := e.Gate.MissingApprovals(ctx, req.PR, snap.Labels, head)
	if err != nil {
		return nil
	}
	due := make(map[string]bool, len(missing))
	for _, a := range missing {
		due[a.Role] = true
	}
	if !due[req.Role] {
		return nil
	}
	if round != nil {
		active = round.Batch
	}
	start := slices.Index(active, req.Role)
	if start < 0 {
		return nil
	}
	roles := []string{req.Role}
	last := reviewOrder(req.Role)
	for _, role := range active[start+1:] {
		if role == router.StageQA {
			continue
		}
		if reviewOrder(role) <= last {
			break
		}
		if !due[role] {
			if slices.ContainsFunc(review.Approvals(), func(a review.Approval) bool { return a.Role == role && slices.Contains(snap.Labels, a.Label) }) {
				break
			}
			continue
		}
		roles = append(roles, role)
		last = reviewOrder(role)
	}
	return roles
}

func sameReview(a, b Execution) bool {
	return a.Request.Issue == b.Request.Issue && a.Request.PR == b.Request.PR && a.Request.Role == b.Request.Role && a.Request.Shape == b.Request.Shape && a.Request.Draft == b.Request.Draft &&
		a.Dispatch.SHA == b.Dispatch.SHA && a.Dispatch.Epoch == b.Dispatch.Epoch && a.Request.ResultContext != "" && a.Request.ResultContext == b.Request.ResultContext && a.Request.ReviewKey == b.Request.ReviewKey
}

func (f *foreground) executeWithReviews(ctx context.Context, req prompt.Request, run bookkeeping.StageRun, round *bookkeeping.Round) (Execution, error) {
	e := f.e
	serial := func() (Execution, error) { f.reviews = nil; return e.Execute(ctx, req, f.detached, f.opt.Stderr) }
	stale := func() (Execution, error) {
		f.reviews = nil
		return Execution{Request: req}, &prompt.Stop{Reason: "result-inputs", Code: 1}
	}
	if len(f.reviews) > 0 && f.reviews[0].x.Request.Role != req.Role {
		f.reviews = nil
	}
	if !e.mayOverlap(req, run) || !e.reviewCheckout(ctx, run.Head) {
		if len(f.reviews) > 0 {
			return stale()
		}
		return serial()
	}
	roles := e.dueReviews(ctx, req, run.Head, round)
	// Re-pin the lead after inference too: a changed issue body or epoch need
	// not move the PR head. Recheck each remaining role at settlement time.
	current := func(saved reviewAnswer) bool {
		var now preparedReview
		_, err := e.execute(ctx, req, f.detached, io.Discard, &now)
		return err == nil && sameReview(saved.x, now.x)
	}
	if len(f.reviews) > 0 {
		saved := f.reviews[0]
		if len(roles) == 0 || !current(saved) {
			return stale()
		}
		f.reviews = f.reviews[1:]
		return saved.x, saved.err
	}
	if len(roles) < 2 {
		return serial()
	}
	jobs := make([]preparedReview, 0, len(roles))
	for _, role := range roles {
		r := req
		r.Role = role
		r.Dispatch.SHA = run.Head
		var job preparedReview
		if _, err := e.execute(ctx, r, f.detached, io.Discard, &job); err != nil {
			break
		}
		if len(jobs) > 0 {
			first := jobs[0].x
			// Base and spec are shared; the profile hash is role-specific.
			pin := strings.SplitN(first.Request.ResultContext, ":", 3)
			next := strings.SplitN(job.x.Request.ResultContext, ":", 3)
			if first.Dispatch.Epoch != job.x.Dispatch.Epoch || len(pin) != 3 || len(next) != 3 || pin[0] != next[0] || pin[1] != next[1] {
				return stale()
			}
		}
		jobs = append(jobs, job)
	}
	if len(jobs) < 2 {
		return serial()
	}
	if head, s := f.head(ctx, req.PR); s.Kind != "" || head != run.Head || !e.reviewCheckout(ctx, run.Head) {
		return jobs[0].x, &prompt.Stop{Reason: "head-moved", Code: 1}
	}
	if fresh := e.dueReviews(ctx, req, run.Head, round); len(fresh) < len(jobs) || !slices.Equal(fresh[:len(jobs)], roles[:len(jobs)]) {
		return stale()
	}
	for _, job := range jobs {
		if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
			return job.x, errors.New("review admission changed")
		}
		if err := e.RecordDispatch(ctx, job.x.Request, job.plan.rendered); err != nil {
			return job.x, err
		}
		job.plan.rendered.Prompt = append(job.plan.rendered.Prompt, prompt.ReadsHeadInPlace(run.Head)...)
	}
	if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
		return jobs[0].x, errors.New("review admission changed")
	}
	answers := parallelJudgments(ctx, jobs, f.opt.Stderr, e)
	for _, a := range answers {
		if a.x.Result.ExitCode == runner.ExitConfigMutated || a.x.Result.Mutated != "" {
			return a.x, errors.New("review changed configuration")
		}
		if slices.ContainsFunc(a.x.Result.Attempts, func(v runner.Attempt) bool { return v.GroupAlive }) {
			return a.x, errors.New("review process group still alive")
		}
	}
	if ctx.Err() != nil {
		return answers[0].x, context.Cause(ctx)
	}
	if config.CheckRun(ctx, e.Dir, e.Env) != nil || !e.reviewCheckout(ctx, run.Head) {
		return answers[0].x, errors.New("review inputs changed")
	}
	if answers[0].err == nil && answers[0].x.Result.ExitCode == 0 {
		if len(e.dueReviews(ctx, req, run.Head, round)) == 0 || !current(answers[0]) {
			return stale()
		}
		f.reviews = answers[1:]
	}
	return answers[0].x, answers[0].err
}

func parallelJudgments(ctx context.Context, jobs []preparedReview, stderr io.Writer, e *Engine) []reviewAnswer {
	answers := make([]reviewAnswer, len(jobs))
	diagnostics := make([]bytes.Buffer, len(jobs))
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := *e
			local.Warn = func(line string) { diagnostics[i].WriteString(line + "\n") }
			job.plan.ask.Stderr = &diagnostics[i]
			answers[i].x, answers[i].err = local.launchStage(ctx, job.x, job.plan, i == 0)
		}()
	}
	wg.Wait()
	for i := range diagnostics {
		_, _ = diagnostics[i].WriteTo(stderr)
	}
	return answers
}

// Inference alone can run concurrently. A result never flows straight to the
// provider: reacquire the lease and go through the normal stage settlement.
func (f *foreground) applyReviews(ctx context.Context, s bookkeeping.Step) bookkeeping.Step {
	defer func() { f.reviews = nil }()
	for len(f.reviews) > 0 && s.Kind == bookkeeping.StepNext && !f.retry.again {
		before := len(f.reviews)
		x := f.reviews[0].x
		req := x.Request
		if held := f.acquire(ctx, req.Issue); held.Kind != "" {
			return held
		}
		if held := f.checkOpen(ctx, req.Issue, req.PR); held.Kind != "" {
			return held
		}
		if len(f.e.dueReviews(ctx, req, x.Dispatch.SHA, nil)) == 0 {
			break
		}
		s = f.advance(ctx, f.runStage(ctx, prompt.Request{Issue: req.Issue, PR: req.PR, Role: req.Role}, nil))
		if len(f.reviews) >= before {
			break
		}
	}
	return s
}
