package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/queue"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

// A dispatch is local to Resolve/Record/Settle. In particular the provider's
// process environment never becomes the identity of the next dispatch.
type executionKey struct{}

type stageEvidence struct {
	role      string
	issue, pr int
	pin       prompt.Dispatch
	identity  events.Identity
	model     string
	runner    string
}

// WithExecution carries the driver's own receipt, never the agent's account of
// which PR, inputs or head it judged. Keeper serializes updates to the effect.
func WithExecution(ctx context.Context, x Execution) context.Context {
	s := &stageEvidence{role: x.Request.Role, issue: x.Request.Issue, pr: x.Request.PR, pin: x.Dispatch,
		identity: events.Identity{DispatchID: x.Dispatch.ID, InputSHA: x.Dispatch.SHA, ResultContext: x.Request.ResultContext}}
	if n := len(x.Result.Attempts); n != 0 {
		a := &x.Result.Attempts[n-1]
		s.model, s.runner = a.Model, string(a.Runner)
	}
	return context.WithValue(ctx, executionKey{}, s)
}

func evidence(ctx context.Context) *stageEvidence {
	s, _ := ctx.Value(executionKey{}).(*stageEvidence)
	return s
}

var errJudgment = errors.New("engine: unverified stage judgment")

func (e *Engine) judgment(ctx context.Context, role string, pr int) (review.Judgment, error) {
	s := evidence(ctx)
	if e.Lanes == nil || s == nil || s.role != role || pr <= 0 || pr != s.pr || s.identity.ResultContext == "" ||
		!receiptID.MatchString(s.pin.ID) || !receiptSHA.MatchString(s.pin.SHA) {
		return review.Judgment{}, errJudgment
	}
	state, err := e.Lanes.StateDir(ctx)
	if err != nil {
		return review.Judgment{}, err
	}
	j, err := review.LoadJudgment(state, "stage-result", pr, role, review.Dispatch{
		Role: role, PR: pr, ID: s.pin.ID, Head: s.pin.SHA, Started: true, ResultContext: s.identity.ResultContext,
	})
	if err != nil || j.Head != s.pin.SHA || j.Epoch != s.pin.Epoch {
		return review.Judgment{}, errJudgment
	}
	return j, nil
}

func (e *Engine) startStamp(ctx context.Context, role string, pr int) (bookkeeping.StageStart, error) {
	j, err := e.judgment(ctx, role, pr)
	if err != nil {
		return bookkeeping.StageStart{}, err
	}
	return bookkeeping.StageStart{Head: j.Head, Dispatch: evidence(ctx).pin.ID, Epoch: j.Epoch}, nil
}

// createIssue hands the text over in a file of its own. The keeper names stdin,
// as every verb with a --body-file may, but create-issue takes the name of a
// file on every host: "-" would be one called that.
func (c keeperClient) createIssue(ctx context.Context, args []string, body []byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "talos-issue-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	args = slices.Clone(args)
	args[1] = filepath.Join(dir, "body.md")
	if err := os.WriteFile(args[1], body, 0o600); err != nil {
		return nil, err
	}
	return c.e.Gate.Do(ctx, "create-issue", args, nil)
}

// The checkout-wide gate deliberately has no driver's dispatch in its options.
// Post the two structured judgments through its typed methods, rechecking the
// receipt at the boundary. Everything else, including manual writes, uses Do.
type keeperClient struct {
	e     *Engine
	store *leases.Store
}

func (c keeperClient) Do(ctx context.Context, verb string, args []string, body []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := evidence(ctx)
	switch verb {
	case "comment-issue", "comment-pr", "label-pr", "label-issue", "draft-pr", "upsert-pr-comment", "record-attempt", "create-issue", "close-issue", "mark-needs-owner", "post-approval", "post-verdict":
		if err := c.e.checkRoute(ctx); err != nil {
			return nil, err
		}
	}
	if s == nil || verb != "post-approval" && verb != "post-verdict" {
		if (verb == "label-issue" || verb == "label-pr") && c.e.Warn != nil && c.e.filePlan() {
			// The write succeeds without a label: say where the state is.
			ctx = provider.WithNotices(ctx, c.e.Warn)
		}
		if verb == "create-issue" && len(args) > 1 && args[1] == "-" {
			return c.createIssue(ctx, args, body)
		}
		return c.e.Gate.Do(ctx, verb, args, body)
	}
	want := []string{strconv.Itoa(s.pr), s.role}
	if verb == "post-verdict" {
		want = append(want, "--fail")
	}
	want = append(want, "--issue", strconv.Itoa(s.issue), "--body-file", "-")
	if !slices.Equal(args, want) || verb == "post-verdict" && s.role != "qa" {
		return nil, errJudgment
	}
	if err := c.held(s.issue); err != nil {
		return nil, err
	}
	j, err := c.e.judgment(ctx, s.role, s.pr)
	if err != nil {
		return nil, err
	}
	var result review.PostResult
	if verb == "post-approval" {
		result, err = c.e.Gate.PostApproval(ctx, review.ApprovalRequest{PR: s.pr, Issue: s.issue, Role: s.role, Body: body, Judgment: j})
		if err == nil && (!result.Stamped || result.Head != j.Head) {
			err = errJudgment
		}
	} else {
		result, err = c.e.Gate.PostVerdict(ctx, review.VerdictRequest{PR: s.pr, Issue: s.issue, Body: body, Judgment: j})
	}
	for _, line := range result.Notes {
		decisionWarning(c.e.Warn, line)
	}
	return []byte(result.Line), err
}

func (c keeperClient) held(issue int) error {
	status, err := c.store.Check(int64(issue))
	if err != nil {
		return err
	}
	if status.Lease == nil || status.Lease.PID != int64(c.store.HolderPID()) {
		return errors.New("engine: issue lease lost")
	}
	return nil
}

func (c keeperClient) release(_ context.Context, issue int) error {
	status, err := c.store.Check(int64(issue))
	if err != nil || status.Lease == nil {
		return err
	}
	if status.Lease.PID != int64(c.store.HolderPID()) {
		return errors.New("engine: refusing to release another holder's lease")
	}
	_, err = c.store.ReleaseLease(*status.Lease)
	return err
}

// Bookkeeper creates a fresh run's memory. Owed checks and kept rounds live
// next to the shared ledger, not under the individual worktree.
func (e *Engine) Bookkeeper(ctx context.Context, store *leases.Store) (*bookkeeping.Keeper, error) {
	if err := e.checkRoute(ctx); err != nil {
		return nil, err
	}
	if store == nil {
		var err error
		store, err = e.LeaseStore()
		if err != nil {
			return nil, err
		}
	}
	client := keeperClient{e, store}
	log := &keeperLog{e: e}
	env := bookkeeping.Env{
		StateDir: filepath.Dir(store.Path()), Note: e.Warn,
		Event: log.event, Effect: log.effect, Findings: log.findings,
		Notify: e.notice, Board: e.moveCard, Spend: e.spend,
		Observers: e.manualObservers, PostObservers: e.postObservers,
		LeaseRelease: client.release, Budget: e.roundBudget, ReviewKey: e.reviewKey,
		BaseBranch: func(context.Context) string { return e.Base },
		PreCIGate: func(ctx context.Context) bool {
			d, err := resolveDecisions(ctx, e, false, nil)
			return err == nil && (d.ReadyGate == "qa-local" || d.QueueCI == "candidate")
		},
		Redraw: e.redraw, Notices: provider.WithNotices,
		QueueEjected: e.queueEjected, Stamp: e.startStamp, QAChecks: client.qaChecks,
		Identity: func(ctx context.Context, issue int, role string) (string, error) {
			s := evidence(ctx)
			if s == nil || s.issue != issue || s.role != role || s.identity.ResultContext == "" {
				return "", errJudgment
			}
			if err := client.held(issue); err != nil {
				return "", err
			}
			return e.liveIdentity(ctx, issue, role)
		},
		Design: bookkeeping.Design{
			Decide: e.designDecision, Changed: e.designChanged, Stamp: e.designStamp,
			Sync: func(ctx context.Context, issue int) error { return e.syncDesign(ctx, issue, true) },
		},
	}
	if err := e.BindCriteria(ctx, &env, store); err != nil {
		return nil, err
	}
	return bookkeeping.New(client, e.Config.Get, env)
}

func (e *Engine) moveCard(ctx context.Context, issue int, column string) (bookkeeping.BoardAnswer, error) {
	if err := e.checkRoute(ctx); err != nil {
		return bookkeeping.BoardAnswer{}, err
	}
	err := e.Board.Move(ctx, issue, column)
	answer := bookkeeping.BoardAnswer{Unverified: err != nil}
	if err == nil {
		answer.Note = e.Board.Skipped(issue, column)
	}
	if err != nil && strings.Contains(err.Error(), "reason=board-token-needed") {
		answer.TokenNeeded = "issue=" + strconv.Itoa(issue)
	}
	return answer, err
}

func (e *Engine) roundBudget(ctx context.Context, issue int) (bookkeeping.Budget, error) {
	code, line, err := e.Budget(ctx, issue)
	b := bookkeeping.Budget{Strict: envValue(e.Env, "TALOS_BUDGET_STRICT") == "1", Line: line, State: "unknown"}
	if err == nil {
		if line == "" && code == 0 {
			b.State = "ok" // the guard is off
		} else if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "talos:budget" {
			b.State = fields[1]
		}
	}
	return b, err
}

func (e *Engine) queueEjected(ctx context.Context, pr int, head string) (bool, error) {
	trust := e.Gate.Trust(ctx)
	if trust.Verify && trust.Login == "" && len(trust.Authors) == 0 {
		return false, errors.New("engine: unverified queue author")
	}
	mark, err := e.queueMark(ctx, strconv.Itoa(pr), trust)
	if err != nil || mark.Kind == queue.MarkerCorrupt || mark.Kind == queue.MarkerUnconfirmed {
		return false, errors.New("engine: unreadable queue marker")
	}
	return mark.Kind == queue.MarkerEjected && mark.LeaveReason == "" && mark.Base == e.Base && mark.Head == head, nil
}

// Recompute the exact same digest as Execute, re-resolving the profile on
// the current remote base. No worktree override or inherited context counts.
func (e *Engine) liveIdentity(ctx context.Context, issue int, role string) (string, error) {
	if err := e.checkRoute(ctx); err != nil {
		return "", err
	}
	scripts, err := e.scriptsDir()
	if err != nil {
		return "", err
	}
	renderer, err := prompt.New(prompt.Options{Files: talos.Assets(), Client: e.Gate, Config: e.Config.Get, ScriptsDir: scripts, Checkout: e.Dir})
	if err != nil {
		return "", err
	}
	profile, base, err := e.stageProfile(ctx, renderer, e.Dir, role, true)
	if err != nil || len(profile) == 0 {
		return "", errJudgment
	}
	return e.resultIdentity(ctx, issue, base, profile)
}

var reviewGuide = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

func (e *Engine) reviewKey(ctx context.Context, role string, pr, issue int, base, specKey string) (string, error) {
	if base != e.Base || pr <= 0 || issue <= 0 || role != "reviewer" && role != "security" && role != "adversarial" {
		return "", errJudgment
	}
	identity, err := e.liveIdentity(ctx, issue, role)
	if err != nil {
		return "", err
	}
	path, _ := e.Config.Text("review.guide")
	for strings.HasPrefix(path, "./") {
		path = path[2:]
	}
	var blob string
	if path != "" {
		if !reviewGuide.MatchString(path) || !fs.ValidPath(path) || path == "." {
			return "", errJudgment
		}
		commit, _, _ := strings.Cut(identity, ":")
		entry, err := NewRepository(e.Dir, e.Env).git(ctx, "ls-tree", "--full-tree", commit, "--", path)
		if err != nil {
			return "", err
		}
		if len(entry) != 0 {
			fields := strings.Fields(string(entry))
			if len(fields) != 4 || fields[1] != "blob" || fields[3] != path || !receiptSHA.MatchString(fields[2]) {
				return "", errJudgment
			}
			blob = fields[2]
		}
	}
	return review.ReviewKey(role, pr, identity, specKey, blob), nil
}

func (e *Engine) pmGate(ctx context.Context, doc []byte) (router.DesignGate, error) {
	return router.PMDesignGate(doc, designTree(sync.OnceValues(func() (fs.FS, error) {
		return NewRepository(e.Dir, e.Env).BaseTree(ctx, "refs/remotes/origin/"+e.Base)
	})))
}

func (e *Engine) pmProposal(ctx context.Context, issue int) (router.DesignGate, error) {
	doc, err := e.Gate.Do(provider.WithDesignReview(ctx, "1"), "view-issue", []string{strconv.Itoa(issue), "--spec"}, nil)
	if err != nil {
		return router.DesignGate{}, err
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return router.DesignGate{}, err
	}
	for _, role := range []string{router.StageDesigner, router.StagePM} {
		if applies, err := policy.StageApplies(role, doc); err != nil || !applies {
			return router.DesignGate{}, errors.New("design review not applicable")
		}
	}
	return e.pmGate(ctx, doc)
}

func (e *Engine) designDecision(ctx context.Context, issue int, summary []byte) ([]byte, error) {
	g, err := e.pmProposal(ctx, issue)
	if err != nil {
		return nil, err
	}
	return g.PMDecision(issue, summary)
}

func (e *Engine) designChanged(ctx context.Context, issue int) error {
	g, err := e.pmProposal(ctx, issue)
	if err != nil {
		return err
	}
	switch g.State {
	case router.DesignMissing, router.DesignAwaitsReview, router.DesignApproved:
		return nil
	}
	return errors.New("designer left a rejected or unverifiable proposal")
}

func (e *Engine) designStamp(ctx context.Context, issue int, doc []byte) (string, []byte, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	mode := decisionKey(e.Config, "design.approval")
	if mode != "owner" && (mode != "pm" || decisionKey(e.Config, "roles.designer") != "true") {
		return "", doc, nil
	}
	if doc == nil {
		gate := "owner"
		if mode == "pm" {
			gate = "1"
		}
		var err error
		doc, err = e.Gate.Do(provider.WithDesignReview(ctx, gate), "view-issue", []string{strconv.Itoa(issue), "--spec"}, nil)
		if err != nil {
			return "", nil, err
		}
	}
	if _, err := checkedSpec(issue, doc); err != nil {
		return "", nil, err
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return "", nil, err
	}
	applies, err := policy.StageApplies(router.StageDesigner, doc)
	if err != nil {
		return "", nil, err
	}
	var g router.DesignGate
	if mode == "owner" {
		g, err = router.OwnerDesignGate(doc)
		if err == nil && !applies && g.State == router.DesignMissing {
			return "", doc, nil
		}
	} else if !applies {
		return "", doc, nil
	} else {
		g, err = e.pmGate(ctx, doc)
	}
	if err != nil {
		return "", nil, err
	}
	text, err := g.Provenance(issue)
	return text, doc, err
}

// A successful local QA answer is not proof of CI. Only a positive terminal
// read can release the held result; a timeout parks the PR without a write.
func (c keeperClient) qaChecks(ctx context.Context, pr, issue int) (bookkeeping.ChecksAnswer, error) {
	var answer bookkeeping.ChecksAnswer
	s := evidence(ctx)
	if s == nil || s.role != "qa" || s.pr != pr || s.issue != issue || !landing.ValidHead(s.pin.SHA) {
		return answer, errJudgment
	}
	d, err := resolveDecisions(ctx, c.e, true, nil)
	if err != nil || !d.ParallelCI {
		return answer, err // beforeQA already supplied CIRed for serial CI
	}
	ci, err := c.e.ciRun(ctx, "pr")
	if err != nil || ci == nil {
		return answer, errors.New("engine: CI state unavailable")
	}
	seconds, _ := strconv.Atoi(decisionKey(c.e.Config, "verify.ci_wait_s"))
	scale, err := strconv.ParseFloat(envValue(c.e.Env, "TALOS_RETRY_SLEEP_SCALE"), 64)
	if err != nil || !(scale >= 0 && scale <= 1) {
		scale = 1
	}
	start := time.Now()
	args := []string{strconv.Itoa(pr)}
	// Execute's heartbeat ends before Resolve runs. A pending QA check can
	// outlive the lease even when a single polling interval would fit in it.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	renew := c.store.StartRenewing(ctx, int64(issue), leases.RenewOptions{OnResult: func(err error) {
		if err != nil {
			cancel()
		}
	}})
	defer renew.Stop()
	for slept, step := 0, 30; ; step = min(step*2, 120) {
		if err := c.e.checkRoute(ctx); err != nil {
			return answer, err
		}
		if err := c.held(issue); err != nil {
			return answer, err
		}
		out, err := c.e.Gate.Do(ctx, "pr-head", args, nil)
		if err != nil || strings.TrimRight(string(out), "\n") != s.pin.SHA {
			return answer, errJudgment
		}
		_, err = c.e.Gate.Do(ctx, "pr-checks-required", args, nil)
		switch {
		case err == nil, provider.ExitCode(err) == 1 && strings.Contains(err.Error(), "pr-checks-required: failed:"):
			answer.Red = err != nil
			return answer, ci.Clear(pr, issue, s.pin.SHA)
		case provider.ExitCode(err) != 2 || !strings.Contains(err.Error(), "pr-checks-required: pending or missing:"):
			return answer, errors.New("engine: required checks unverified")
		}
		if envValue(c.e.Env, "TALOS_NOW") == "" {
			ci.Now = time.Now().Unix()
		}
		if err := ci.Park(pr, issue, s.pin.SHA, "qa-pending"); err != nil {
			return answer, err
		}
		pause := min(step, seconds-max(slept, int(time.Since(start)/time.Second)))
		if pause <= 0 {
			answer.End = fmt.Sprintf("action=wait reason=ci-pending pr=%d issue=%d", pr, issue)
			return answer, nil
		}
		if _, err := c.store.Renew(ctx, int64(issue), nil, nil); err != nil {
			return answer, err
		}
		select {
		case <-ctx.Done():
			return answer, ctx.Err()
		case <-time.After(time.Duration(float64(pause) * scale * float64(time.Second))):
			slept += pause
		}
	}
}

// The hand-driven stage protocol stores pass/fail authority outside the
// checkout, keyed by POSIX cksum of the observers root.
func observerRootID(root string) string {
	var crc uint32
	add := func(b byte) {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	for i := range len(root) {
		add(root[i])
	}
	for length := len(root); length > 0; length >>= 8 {
		add(byte(length))
	}
	return strconv.FormatUint(uint64(^crc), 10)
}

// Read only the expected private record, never a path from the stage.
func observerRecord(root *os.Root, path string, private bool, dst any) bool {
	if root == nil || !filepath.IsLocal(path) {
		return false
	}
	for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
		fi, err := root.Lstat(dir)
		if err != nil || !fi.IsDir() || fi.Mode().Perm()&0022 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return false
		}
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) ||
		private && (fi.Mode().Perm() != 0600 || fi.Sys().(*syscall.Stat_t).Nlink != 1) {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	return err == nil && json.Unmarshal(data, dst) == nil
}

func (e *Engine) manualObservers(ctx context.Context, role string, issue, pr int, _ string) bookkeeping.ObserverReport {
	var report bookkeeping.ObserverReport
	raw, _ := e.Config.Get("observers")
	configured, _ := raw.([]any)
	if len(configured) == 0 || evidence(ctx) != nil {
		return report
	}
	n := strconv.Itoa(issue)
	p := ""
	if pr != 0 {
		p = strconv.Itoa(pr)
	}
	var state, home *os.Root
	var root string
	if e.Lanes != nil {
		if dir, err := e.Lanes.StateDir(ctx); err == nil {
			if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && fi.Mode().Perm()&0022 == 0 && fi.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) {
				root = filepath.Join(dir, "observers")
				state, _ = os.OpenRoot(dir)
				if state != nil {
					defer state.Close()
				}
			}
		}
	}
	base := envValue(e.Env, "TALOS_HOME")
	if base == "" {
		base = filepath.Join(envValue(e.Env, "HOME"), ".talos")
	}
	if filepath.IsAbs(base) {
		if fi, err := os.Lstat(base); err == nil && fi.IsDir() && fi.Mode().Perm()&0022 == 0 && fi.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) {
			home, _ = os.OpenRoot(base)
			if home != nil {
				defer home.Close()
			}
		}
	}
	var section strings.Builder
	logger := stageLog{e: e, env: e.Env, ctx: ctx, dir: e.Dir, state: filepath.Join(root, n), req: prompt.Request{Role: role, Issue: issue, PR: pr}}
	for _, item := range configured {
		entry, _ := item.(map[string]any)
		o := observerFor(entry, role)
		if o == nil {
			continue
		}
		var record struct {
			ID, Name, Role, Issue, PR, Worktree string
			Open                                bool
		}
		var trust struct {
			Baseline, Warnings []string
			RC                 *int `json:"baseline_rc"`
		}
		var baseline []string
		name := filepath.Join("observers", n, role, o.name)
		proof := filepath.Join("observer-trust", observerRootID(root), n, role, o.name+".json")
		safe := filepath.IsLocal(o.name) && o.name != "." && filepath.Base(o.name) == o.name && filepath.Base(role) == role && role != "." && role != ".."
		valid := safe && observerRecord(state, name+".json", false, &record) && record.Open && record.Name == o.name && record.Role == role && record.Issue == n &&
			(record.PR == "" || record.PR == p) && record.Worktree == e.Dir &&
			strings.HasPrefix(record.ID, n+"-"+role+"-"+o.name+"-") && !strings.ContainsAny(record.ID, "\x00\n\r/") &&
			observerRecord(home, proof, true, &trust) && trust.Baseline != nil && trust.Warnings != nil && len(trust.Warnings) == 0 &&
			trust.RC != nil && *trust.RC == 0 && observerRecord(state, name+".state/baseline.json", false, &baseline) &&
			baseline != nil && slices.Equal(baseline, trust.Baseline)
		var findings []observerFinding
		dropWarn := ""
		if valid {
			warnings, err := state.Lstat(name + ".state/warnings")
			valid = errors.Is(err, fs.ErrNotExist) || err == nil && warnings.Mode().IsRegular() && warnings.Size() == 0
		}
		if valid {
			dir := filepath.Join(root, n, role, o.name+".state")
			lane := "issue-" + n
			if envValue(e.Env, "TALOS_LANE_DIR") == e.Dir {
				lane = filepath.Base(e.Dir)
			}
			env := append(slices.Clip(e.Env), "TALOS_OBSERVER_NAME="+o.name, "TALOS_OBSERVER_ID="+record.ID,
				"TALOS_ISSUE_NUMBER="+n, "TALOS_PR_NUMBER="+p, "TALOS_ROLE="+role, "TALOS_WORKTREE_PATH="+e.Dir,
				"TALOS_BASE_BRANCH="+e.Base, "TALOS_LANE="+lane, "TALOS_OBSERVER_STATE_DIR="+dir)
			data, err := e.deliveryCommand(ctx, o.collect, env, o.timeout, nil)
			if err == nil {
				var dropped int
				findings, dropped, err = parseFindings(data)
				if dropWarn = droppedWarning(o.name, dropped); dropWarn != "" {
					report.Warnings = append(report.Warnings, dropWarn)
				}
			}
			valid = err == nil
			findings = slices.DeleteFunc(findings, func(f observerFinding) bool { return slices.Contains(baseline, f.ID) })
			if o.stop != "" {
				if _, err := e.deliveryCommand(ctx, o.stop, env, o.timeout, nil); err != nil {
					report.Warnings = append(report.Warnings, "observer "+o.name+" stop failed")
				}
			}
			if home.Remove(proof) != nil || state.Remove(name+".json") != nil {
				valid = false
			}
		}
		warning := ""
		fail := false
		switch {
		case !valid:
			warning, fail = "observer "+o.name+" collect failed", !o.warnOnError
		case len(findings) > 0 && o.policy != "attach":
			warning, fail = fmt.Sprintf("observer %s: %d new finding(s)", o.name, len(findings)), o.policy == "fail"
		}
		if fail {
			report.Reasons = append(report.Reasons, warning)
		} else if warning != "" {
			report.Warnings = append(report.Warnings, warning)
		}
		result := observerReport{Role: role, Observer: o.name, Findings: findings[:min(len(findings), 20)]}
		section.WriteString("<!-- talos:observer-findings -->\n")
		section.WriteString(logger.section(&result, len(findings)-len(result.Findings), joinWarnings(dropWarn, warning)))
		if valid {
			logger.report(filepath.Join(logger.state, role, "results", o.name+".json"), result)
			logger.report(filepath.Join(logger.state, "last.json"), result)
		}
	}
	report.Section = section.String()
	return report
}

func (e *Engine) postObservers(ctx context.Context, role string, issue, pr int, section string) {
	if e.checkRoute(ctx) != nil || envValue(e.Env, "TALOS_RESULT_READONLY") == "1" || decisionKey(e.Config, "comments.enabled") != "true" {
		return
	}
	if _, err := e.Gate.Do(ctx, "comment-issue", []string{strconv.Itoa(issue), "--body-file", "-"}, []byte(section+"\n<!-- talos:observer-findings -->\n")); err != nil {
		decisionWarning(e.Warn, "observer issue comment failed")
	}
	if pr != 0 && ctx.Err() == nil {
		marker := "observer-findings-" + role
		if _, err := e.Gate.Do(ctx, "upsert-pr-comment", []string{strconv.Itoa(pr), "--marker", marker, "--body-file", "-"}, []byte(section+"\n<!-- talos:"+marker+" -->\n")); err != nil {
			decisionWarning(e.Warn, "observer PR comment failed")
		}
	}
}
