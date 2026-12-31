package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

// A partly settled batch is not discoverable from the ready queue once a
// finding blocked the PR. Store only the unfinished reviews, never an
// authorization to write. Keep v0.29's provider-batch wire format.
type savedBatch struct {
	Role        string `json:"role"`
	Issue       string `json:"issue"`
	PR          string `json:"pr"`
	Line        string `json:"line"`
	Shape       string `json:"shape"`
	First       string `json:"batch_first"`
	Left        string `json:"batch_left"`
	FixStage    string `json:"fix_stage"`
	FixHead     string `json:"fix_head"`
	Candidate   string `json:"ci_sha"`
	Red         string `json:"red"`
	Head        string `json:"head"`
	IssueLabels string `json:"issue_labels"`
	PRLabels    string `json:"pr_labels"`
	Spec        string `json:"spec_key"`
	Prior       string `json:"prior"`
	Summary     string `json:"batch_sum"`
}

func (b *savedBatch) round(issue int) (*bookkeeping.Round, error) {
	pr, err := router.ParseIssue(b.PR)
	if err != nil || b.PR != strconv.Itoa(pr) || b.Issue != strconv.Itoa(issue) || reviewOrder(b.Role) == 0 ||
		!slices.Contains(bookkeeping.Roles, b.First) || b.Shape != "" && b.Shape != string(prompt.First) ||
		!landing.ValidHead(b.Head) || b.Spec == "" || b.FixHead != "" && b.FixHead != b.Head ||
		b.Candidate != "" && !landing.ValidHead(b.Candidate) || b.Red != "" && b.Red != "queue" && b.Red != "checks" ||
		b.Prior != "" || strings.ContainsRune(b.Summary, 0) || b.IssueLabels != "" && b.IssueLabels != bookkeeping.LabelBlocked ||
		b.PRLabels != "" && b.PRLabels != bookkeeping.LabelBlocked {
		return nil, errors.New("unreadable batch")
	}
	left := strings.Fields(b.Left)
	if len(left) > 0 {
		if left[0] != b.Role || reviewOrder(b.First) == 0 || b.Summary == "" {
			return nil, errors.New("unbound review")
		}
		last := reviewOrder(b.First)
		for _, role := range left {
			if reviewOrder(role) <= last {
				return nil, errors.New("out of order review")
			}
			last = reviewOrder(role)
		}
	}
	return &bookkeeping.Round{Issue: issue, PR: pr, Stage: b.First, Batch: left, Summary: []byte(b.Summary), Red: b.Red,
		Head: b.Head, Leased: true, Resumed: true, FromMerge: true}, nil
}

func (f *foreground) saveBatch(ctx context.Context, run *bookkeeping.StageRun, round *bookkeeping.Round) bookkeeping.Step {
	if s := f.beforeWrite(ctx, run.Issue); s.Kind != "" {
		return s
	}
	state, err := f.e.replayState(ctx, run.Issue, run.PR)
	if err != nil {
		return loopError("quota-resume-unread issue=" + strconv.Itoa(run.Issue))
	}
	if !state.open || state.owner || state.head != run.Head {
		return bookkeeping.Step{}
	}
	b := savedBatch{Role: run.Role, Issue: strconv.Itoa(run.Issue), PR: strconv.Itoa(run.PR), First: round.Stage,
		Line: fmt.Sprintf("dispatch stage=%s pr=%d issue=%d", run.Role, run.PR, run.Issue),
		Left: strings.Join(round.Batch, " "), Head: state.head, Spec: state.spec, Summary: string(round.Summary),
		Red: round.Red, Candidate: f.candidate, IssueLabels: state.issueBlock, PRLabels: state.prBlock}
	if len(round.Batch) == 0 {
		b.FixStage, b.FixHead = round.Stage, round.Head
	}
	if _, err := b.round(run.Issue); err != nil {
		return loopError("state-unavailable")
	}
	dir := filepath.Join(filepath.Dir(f.leases.Path()), "talos")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return loopError("scratch-unavailable")
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return loopError("scratch-unavailable")
	}
	tmp, err := os.CreateTemp(dir, ".batch-*")
	if err != nil {
		return loopError("scratch-unavailable")
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(b)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return loopError("scratch-unavailable")
	}
	if _, err := f.leases.Renew(ctx, int64(run.Issue), nil, nil); err != nil {
		return loopError("lease-lost issue=" + b.Issue)
	}
	if os.Rename(tmp.Name(), filepath.Join(dir, "provider-batch."+b.Issue)) != nil {
		return loopError("scratch-unavailable")
	}
	return bookkeeping.Step{}
}

func (f *foreground) resumeBatch(ctx context.Context, issue int, path string) (*runner.ProviderWait, bookkeeping.Step) {
	unread := loopError("quota-resume-unread issue=" + strconv.Itoa(issue))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, bookkeeping.Step{}
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, unread
	}
	data, err := readQAResults(path)
	var b savedBatch
	if err != nil || json.Unmarshal(data, &b) != nil {
		return nil, unread
	}
	r, err := b.round(issue)
	if err != nil {
		return nil, unread
	}
	state, err := f.e.replayState(ctx, issue, r.PR)
	if err != nil {
		return nil, unread
	}
	valid := state.open && !state.owner && state.head == b.Head && state.spec == b.Spec &&
		(state.issueBlock == "" || state.issueBlock == b.IssueLabels) && (state.prBlock == "" || state.prBlock == b.PRLabels)
	if valid {
		open, ok := f.keeper.OpenPRs(ctx, issue)
		if !ok || len(open) > 1 {
			return nil, unread
		}
		valid = len(open) == 1 && open[0] == r.PR
	}
	if valid {
		w, err := f.available(ctx, deferredStage{issue: issue, role: b.Role})
		if err != nil {
			return nil, loopError("config-invalid")
		}
		if w != nil {
			return w, bookkeeping.Step{}
		}
		snap, err := f.e.Gate.Snapshot(ctx, r.PR)
		if err != nil || snap.Head != r.Head || snap.Base != f.e.Base {
			return nil, unread
		}
		active, err := f.e.Gate.ActiveApprovals(ctx, r.PR, snap.Labels, true)
		if err != nil {
			return nil, unread
		}
		for _, role := range r.Batch {
			if !slices.Contains(active, role) {
				valid = false
				break
			}
		}
		if len(r.Batch) > 0 && slices.ContainsFunc(review.Approvals(), func(a review.Approval) bool { return a.Role == b.Role && slices.Contains(snap.Labels, a.Label) }) {
			check, err := f.e.Gate.CheckApproval(ctx, r.PR, review.CheckOptions{ActiveOnly: true, StaleList: true})
			if err != nil || check.Head != r.Head {
				return nil, unread
			}
			if check.Current || len(check.Stale) > 0 && !slices.ContainsFunc(check.Stale, func(a review.StaleApproval) bool { return a.Role == b.Role }) {
				r.Batch = r.Batch[1:]
			}
		}
	}
	if valid {
		if s := f.admit(ctx, issue, r.PR); s.Kind != "" {
			return nil, s
		}
	} else {
		// A superseding human hold is not the batch's own block.
		f.retry.blocks, f.retry.observed = nil, true
	}
	if s := f.beforeWrite(ctx, issue); s.Kind != "" {
		return nil, s
	}
	if now, err := os.Lstat(path); err != nil || !os.SameFile(info, now) || os.Remove(path) != nil {
		return nil, unread
	}
	if !valid {
		return nil, bookkeeping.Step{}
	}
	f.result.Issue, f.retry.pr, f.candidate = issue, r.PR, b.Candidate
	return nil, f.advance(ctx, roundStep(r))
}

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
			if due[role] {
				break
			}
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
	// This is inside the stage renewal scope. A read failure must not
	// release its lease and enter a wait from inside that scope.
	if head, err := e.Gate.Do(ctx, "pr-head", []string{strconv.Itoa(req.PR)}, nil); err != nil || strings.TrimRight(string(head), "\n") != run.Head || !e.reviewCheckout(ctx, run.Head) {
		return jobs[0].x, &prompt.Stop{Reason: "head-moved", Code: 1, Err: err}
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
	f.classifyAnswers(answers)
	for _, a := range answers {
		if a.x.Result.ExitCode == runner.ExitConfigMutated || a.x.Result.Mutated != "" {
			return a.x, errors.New("review changed configuration")
		}
		if a.x.Result.Wrote != "" || a.x.Result.Refused != "" {
			return a.x, &prompt.Stop{Reason: "write-unverified", Code: 1}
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

// classifyAnswers logs every failed judge of a parallel round now: the lead's
// failure ends the round, and the others' answers would otherwise be dropped.
func (f *foreground) classifyAnswers(answers []reviewAnswer) {
	for i := range answers {
		if answers[i].err != nil || answers[i].x.Result.ExitCode != 0 {
			f.classifyFailure(&answers[i].x)
		}
	}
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
