package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func TestParityLandingPauseHonorsStopBeforeLockNotAfterSend(t *testing.T) {
	f, log := retryFixture(0)
	state := t.TempDir()
	// No watcher: a foreground driver still observes the repo-wide request.
	d, err := (control.Store{Home: t.TempDir()}).Start(t.Context(), control.StartOptions{StateDir: state, Since: 1})
	if !errors.Is(err, control.ErrUnavailable) || d == nil {
		t.Fatalf("foreground stop listener: %v", err)
	}
	f.driver = d
	ctx := context.WithValue(t.Context(), landingDriverKey{}, f)
	p := landing.Pause{Duration: 30 * time.Second, Attempt: 1, Reason: "landing-busy", Issue: 9}
	if err := landingPause(ctx, p); err != nil || log.String() != "wait-retry sleep=30 reason=landing-busy attempt=1 issue=9\n" {
		t.Fatalf("busy wait: %v %q", err, log.String())
	}
	if err := control.RequestStop(state); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	p.Duration, p.Attempt, p.Issue = time.Minute, 2, 0
	if err := landingPause(ctx, p); !errors.Is(err, context.Canceled) || log.String() != "wait-retry sleep=60 reason=landing-busy attempt=2 issue=queue\n" {
		t.Fatalf("ignored graceful stop: %v %q", err, log.String())
	}
	log.Reset()
	if err := landingPause(ctx, landing.Pause{Reason: "merge-confirm"}); err != nil || log.Len() != 0 {
		t.Fatalf("graceful stop interrupted confirmation: %v %q", err, log.String())
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := landingPause(cancelled, landing.Pause{Reason: "merge-confirm", Duration: time.Minute}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored immediate cancellation: %v", err)
	}
}

func TestParityGateWaitOnlyReroutesKnownDecisions(t *testing.T) {
	a := router.Action{Kind: router.Merge, Issue: 9, PR: 12}
	for _, tc := range []struct {
		gate    landing.GateResult
		seconds int
	}{
		{landing.GateResult{Verdict: landing.VerdictRedispatch, Reason: "stale-approvals"}, 0},
		{landing.GateResult{Verdict: landing.VerdictRedispatch, Reason: "draft-pr"}, 60},
		{landing.GateResult{Verdict: landing.VerdictWait, Reason: "approvals-missing"}, 60},
		{landing.GateResult{Verdict: landing.VerdictWait, Reason: "awaiting-human-merge"}, -1},
		{landing.GateResult{Verdict: landing.VerdictBlock, Reason: "stale-approvals"}, -1},
		{landing.GateResult{Verdict: landing.VerdictWait, Reason: "rate-limited", Queue: "provider"}, -1},
		{landing.GateResult{Verdict: landing.VerdictWait, Reason: "approvals-missing", Warnings: []landing.Warning{{Reason: "label-failed"}}}, -1},
		{landing.GateResult{Verdict: landing.VerdictWait, Reason: "base-synced", Writes: []landing.PlannedWrite{{Kind: landing.WriteSync}}}, -1},
	} {
		f, log := retryFixture(9)
		s := f.gateEnd(t.Context(), a, tc.gate)
		if tc.seconds < 0 {
			if s.Kind != bookkeeping.StepStop || log.Len() != 0 || f.retry.again {
				t.Fatalf("replayed uncertain or terminal decision %+v: %+v %s", tc.gate, s, log)
			}
			continue
		}
		want := fmt.Sprintf("wait-retry sleep=%d reason=%s attempt=1 pr=12 issue=9\n", tc.seconds, tc.gate.Reason)
		if s.Kind != bookkeeping.StepNext || !f.retry.again || log.String() != want {
			t.Fatalf("gate %s: %+v log=%q", tc.gate.Reason, s, log)
		}
	}
}

func TestParityRunCannotDropInheritedStageIdentity(t *testing.T) {
	t.Setenv(control.EnvDetached, "")
	dir := t.TempDir()
	for _, key := range []string{"TALOS_ROLE=developer", "TALOS_DISPATCH_ID=123-45", "TALOS_RESULT_CONTEXT=judge", "TALOS_RESULT_READONLY=1"} {
		r := Run(t.Context(), dir, []string{"HOME=" + dir, key}, RunOptions{})
		if r.Exit != 1 || r.Line != "stop reason=result-readonly" {
			t.Fatalf("nested stage bypassed denial (%s): %+v", key, r)
		}
	}
	env, ok := runEnvironment(dir, []string{"TALOS_ADMISSION_HELD=1", "TALOS_ADMISSION_WAIT_DIR=/other", "TALOS_CI_VISITED=55", "TALOS_PROVIDER_DEFERRED=9"})
	if !ok || envValue(env, "TALOS_ADMISSION_HELD") != "" || envValue(env, "TALOS_ADMISSION_WAIT_DIR") != "" || envValue(env, "TALOS_CI_VISITED") != "" || envValue(env, "TALOS_PROVIDER_DEFERRED") != "" {
		t.Fatalf("stale verification or queue authority: %q", env)
	}
}

func TestParitySupervisorRetryRequiresProvenNonWrite(t *testing.T) {
	x := Execution{Request: prompt.Request{Issue: 9, Role: "developer"}, Result: runner.Result{ExitCode: runner.ExitTimeout, Attempts: []runner.Attempt{{Launched: true, TimedOut: true, ExitCode: runner.ExitTimeout}}}}
	if !supervisorTimeout(&x.Result) {
		t.Fatal("supervised timeout cannot be retried")
	}
	for _, change := range []func(*runner.Result){
		func(r *runner.Result) { r.Attempts[0].TimedOut = false },
		func(r *runner.Result) { r.Attempts[0].GroupAlive = true },
		func(r *runner.Result) { r.Attempts[0].Launched = false },
		func(r *runner.Result) { r.Mutated = "policy" },
		func(r *runner.Result) { r.Refused = "write-log-unreadable" },
		func(r *runner.Result) { r.Wrote = "wrote:comment-pr" },
		func(r *runner.Result) { r.Attempts = append(r.Attempts, runner.Attempt{ExitCode: 124}) },
	} {
		r := x.Result
		r.Attempts = []runner.Attempt{r.Attempts[0]}
		change(&r)
		if supervisorTimeout(&r) {
			t.Fatalf("unsafe retry: %+v", r)
		}
	}
	x.Result = runner.Result{ExitCode: runner.ExitUnavailable, Refused: "wrote:comment-pr", Quota: &runner.QuotaReset{Seconds: 42}}
	if s := executionStop(x, nil); s.Line != "reason=provider-failed rc=69 role=developer" || s.Exit != 1 {
		t.Fatalf("retry refusal became a wait: %+v", s)
	}
	x.unsaved = true
	if s := executionStop(x, nil); s.Line != "reason=work-unsaved issue=9" || s.Exit != 1 {
		t.Fatalf("failed preservation hidden under retry refusal: %+v", s)
	}
}

func TestParityReplayRequiresReadableOwnerDecision(t *testing.T) {
	for _, raw := range []string{`{"state":"open"}`, `{"state":"open","labels":[null]}`, `{"state":"open","labels":[{}]}`, `{"state":"open","number":10,"labels":[]}`} {
		if _, err := replayIssue([]byte(raw), 9); err == nil {
			t.Fatalf("accepted unknown admission state %s", raw)
		}
	}
	for _, raw := range []string{`{"state":"Open","labels":[{"name":"pipeline:needs-owner"}]}`, `{"state":"open","labels":["pipeline:blocked"]}`} {
		if s, err := replayIssue([]byte(raw), 9); err != nil || !s.open || !s.blocked {
			t.Fatalf("missed owner hold %s: %+v %v", raw, s, err)
		}
	}
	if s, err := replayIssue([]byte(`{"state":"MERGED","labels":[]}`), 9); err != nil || s.open {
		t.Fatalf("merged issue eligible for redispatch: %+v %v", s, err)
	}
}

func TestParityVerificationTimeoutCannotReplayAWrite(t *testing.T) {
	run := bookkeeping.StageRun{Issue: 9, PR: 12}
	bindExecution(&run, Execution{slotState: "waiting"})
	o := bookkeeping.Outcome{Verdict: "BLOCKED", Message: []byte("BLOCKED: verify: timed out after 600s")}
	s := loopStop("action=wait reason=verify-slot retry_after_s=60")
	if a, ok := stageWait(&run, &o, &runner.Result{}, s); !ok || a.RetryAfter != 60 || a.PR != 12 || a.Reason != "verify-slot" {
		t.Fatalf("verification queue delay became a verdict: %+v", a)
	}
	if _, ok := stageWait(&run, &o, &runner.Result{Wrote: "wrote:comment-pr"}, s); ok {
		t.Fatal("replayed a writing stage")
	}
	bindExecution(&run, Execution{slotState: "held"})
	if _, ok := stageWait(&run, &o, &runner.Result{}, s); ok {
		t.Fatal("verification timed out doing work, not waiting")
	}
}

func TestParityInterruptedBatchRestoresOnlyRemainingReviews(t *testing.T) {
	const checkpoint = `{"role":"security","issue":"9","pr":"12","line":"dispatch stage=security pr=12 issue=9","shape":"","batch_first":"reviewer","batch_left":"security adversarial","fix_stage":"","fix_head":"","ci_sha":"","red":"","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","issue_labels":"","pr_labels":"pipeline:blocked","spec_key":"spec-1111111111111111","prior":"","batch_sum":"reviewer findings\n1. retained finding"}`
	var b savedBatch
	if err := json.Unmarshal([]byte(checkpoint), &b); err != nil {
		t.Fatal(err)
	}
	r, err := b.round(9)
	if err != nil || r.Stage != "reviewer" || r.PR != 12 || strings.Join(r.Batch, " ") != "security adversarial" || !strings.Contains(string(r.Summary), "retained finding") {
		t.Fatalf("lost interrupted review: %+v %v", r, err)
	}
	for _, change := range []func(*savedBatch){
		func(b *savedBatch) { b.Issue = "10" },
		func(b *savedBatch) { b.Left = "reviewer security" },
		func(b *savedBatch) { b.Left = "security developer" },
		func(b *savedBatch) { b.Left = "security security" },
		func(b *savedBatch) { b.FixHead = strings.Repeat("b", 40) },
		func(b *savedBatch) { b.PRLabels = "pipeline:needs-owner" },
		func(b *savedBatch) { b.Summary = "" },
	} {
		bad := b
		change(&bad)
		if _, err := bad.round(9); err == nil {
			t.Fatalf("accepted unbound review batch: %+v", bad)
		}
	}
}

func TestParityBatchCannotEscapePrivateState(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(t.TempDir(), "stage")
	if err := os.WriteFile(other, []byte("untrusted"), 0600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "provider-batch.9")
	if err := os.Link(other, name); err != nil {
		t.Fatal(err)
	}
	f, _ := retryFixture(9)
	if _, s := f.resumeBatch(t.Context(), 9, name); s.Exit != 1 || s.Line != "reason=quota-resume-unread issue=9" {
		t.Fatalf("linked resume record reached dispatch: %+v", s)
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "untrusted" {
		t.Fatalf("linked evidence overwritten: %s %v", data, err)
	}
}

func TestParityProviderSlotIsNotAQuotaOptIn(t *testing.T) {
	f, log := retryFixture(9)
	f.opt.WaitRetry = false
	slot := router.Action{Kind: router.Wait, Reason: "provider-slot", RetryAfter: 1}
	if s := f.awaitProvider(t.Context(), slot); s.Kind != bookkeeping.StepNext || !f.retry.again || log.String() != "wait-retry sleep=1 reason=provider-slot attempt=1\n" {
		t.Fatalf("slot did not queue: %+v %q", s, log.String())
	}
	log.Reset()
	quota := router.Action{Kind: router.Wait, Reason: "provider-quota", RetryAfter: 60}
	if s := f.awaitProvider(t.Context(), quota); s.Kind != bookkeeping.StepStop || s.Exit != 0 || log.Len() != 0 {
		t.Fatalf("slot wait enabled quota sleep: %+v %q", s, log.String())
	}
}

func TestParityQuotaReplayKeepsLeaseAndRejectsHeadMovement(t *testing.T) {
	f, log := retryFixture(7)
	f.e = executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
	f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0")
	var err error
	if f.leases, err = f.e.LeaseStore(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.leases.Acquire(t.Context(), 7, nil); err != nil {
		t.Fatal(err)
	}
	f.leased = 7
	head := strings.Repeat("a", 40)
	heads, reads := 0, 0
	nextGate(t, f.e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb + " " + strings.Join(args, " ") {
		case "view-issue 7":
			return []byte(`{"number":7,"state":"open","labels":[]}`), nil
		case "view-issue 7 --spec":
			return []byte(`{"number":7,"body":"pinned spec","comments":[]}`), nil
		case "pr-state 12 --labels":
			reads++
			if reads == 1 {
				return nil, errors.New("unreadable labels")
			}
			return []byte("open\n"), nil
		case "pr-head 12":
			heads++
			if heads == 1 {
				return []byte(head), nil
			}
			return []byte(strings.Repeat("b", 40)), nil
		default:
			t.Fatalf("replay attempted a write or fresh dispatch: %s %q", verb, args)
			return nil, nil
		}
	}))
	run := bookkeeping.StageRun{Role: "developer", Issue: 7, PR: 12, Head: head}
	x := Execution{Result: runner.Result{Attempts: []runner.Attempt{{Account: "bare:claude"}}, Quota: &runner.QuotaReset{Seconds: 100, Read: true}}}
	s := f.resumeInterrupted(t.Context(), &run, &x, true)
	if s.Kind != bookkeeping.StepNext || !f.retry.again || heads != 2 || !strings.Contains(log.String(), "sleep=30 reason=quota-resume-unread") || !strings.Contains(log.String(), "sleep=70 reason=provider-quota") {
		t.Fatalf("moved head was replayed or reset time not credited: %+v heads=%d log=%q", s, heads, log.String())
	}
	wantLease(t, f.leases, leases.StateOwn)
}

func TestParityQuotaPreservesDeveloperWorkAcrossWait(t *testing.T) {
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner-hold=%t", hold), func(t *testing.T) {
			ctx := t.Context()
			f, _ := retryFixture(7)
			// Restore reads origin itself: a tracking ref alone is no proof of
			// where the branch is. Use a real one, and prove nothing is pushed.
			origin := t.TempDir()
			dir, env, seed := processCheckout(t)
			seed("init", "-q", "--bare", "--template=", origin)
			seed("remote", "add", "origin", origin)
			e := sealedFixture(t, dir, env, seed, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
			f.e = e
			e.Env = append(e.Env, "TALOS_RETRY_SLEEP_SCALE=0")
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(ctx, "git", args...)
				cmd.Dir, cmd.Env = e.Dir, e.Env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %q: %s: %v", args, out, err)
				}
				return strings.TrimSpace(string(out))
			}
			var err error
			if f.leases, err = e.LeaseStore(); err != nil {
				t.Fatal(err)
			}
			if _, err := f.leases.Acquire(ctx, 7, nil); err != nil {
				t.Fatal(err)
			}
			f.leased = 7
			const branch = "feat/issue-7-greet"
			git("push", "-q", "origin", "HEAD:refs/heads/main")
			git("checkout", "-qb", branch)
			engineFile(t, e.Dir, "notes", "shared")
			git("add", "notes")
			git("commit", "-qm", "shared")
			pushed := git("rev-parse", "HEAD")
			git("push", "-q", "origin", branch)
			git("commit", "--allow-empty", "-qm", "not published")
			head := git("rev-parse", "HEAD")
			x := Execution{Request: prompt.Request{Issue: 7, Role: "developer"}, Result: runner.Result{Quota: &runner.QuotaReset{Seconds: 2, Read: true}, Attempts: []runner.Attempt{{Account: "bare:claude"}}}}
			if err := x.restore(ctx, e, &runner.Runner{}, e.Dir); err != nil {
				t.Fatal(err)
			}
			engineFile(t, e.Dir, "notes", "edit")
			engineFile(t, e.Dir, "untracked", "new")
			if err := x.saveWork(ctx); err != nil {
				t.Fatal(err)
			}
			reads := 0
			nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
				switch verb + " " + strings.Join(args, " ") {
				case "view-issue 7":
					reads++
					if git("branch", "--show-current") == branch || git("status", "--porcelain") != "" {
						t.Fatal("work leaked into wait checkout")
					}
					if hold && reads == 2 {
						return []byte(`{"state":"open","labels":["pipeline:needs-owner"]}`), nil
					}
					return []byte(`{"state":"open","labels":[]}`), nil
				case "view-issue 7 --spec":
					return []byte(`{"number":7,"body":"spec","comments":[]}`), nil
				case "find-pr 7 open":
					return nil, nil
				default:
					t.Fatalf("unexpected replay %s %v", verb, args)
					return nil, nil
				}
			}))
			run := bookkeeping.StageRun{Issue: 7, Role: "developer", OpenKnown: true}
			step := f.resumeInterrupted(ctx, &run, &x, true)
			if reads != 2 || git("rev-parse", "refs/remotes/origin/"+branch) != pushed || git("--git-dir", origin, "rev-parse", branch) != pushed {
				t.Fatal("remote or wait checks changed", reads, step)
			}
			if hold {
				if step.Kind != bookkeeping.StepNext || !f.retry.again || git("rev-parse", "refs/talos/wip/7/developer^1") != head {
					t.Fatal("owner hold lost saved work", step)
				}
				return
			}
			next := Execution{Request: x.Request}
			if step.Kind != "" {
				t.Fatal(step)
			}
			if err := next.restore(ctx, e, &runner.Runner{}, e.Dir); err != nil {
				t.Fatal(err)
			}
			if git("branch", "--show-current") != branch || git("rev-parse", "HEAD") != head || !strings.Contains(string(next.Request.SavedWork), "is back in this checkout") || git("for-each-ref", "refs/talos/wip/7") != "" {
				t.Fatal("incorrect restored checkout", string(next.Request.SavedWork))
			}
			for name, want := range map[string]string{"notes": "edit", "untracked": "new"} {
				b, err := os.ReadFile(filepath.Join(e.Dir, name))
				if err != nil || string(b) != want {
					t.Fatal(name, string(b), err)
				}
			}
			wantLease(t, f.leases, leases.StateOwn)
		})
	}
}

func TestParityPartialQuotaPushMustBeLocalAndDescendFromReviewedCommit(t *testing.T) {
	dir, env, git := processCheckout(t)
	ctx := t.Context()
	run := bookkeeping.StageRun{Issue: 7, PR: 12, Role: "developer", Head: git("rev-parse", "HEAD")}
	git("commit", "-qm", "partially pushed", "--allow-empty")
	tip := git("rev-parse", "HEAD")
	x := Execution{interruptedHead: tip, Request: prompt.Request{Issue: 7, Role: "developer", PR: 12, Shape: prompt.FixRound}}
	f := foreground{e: &Engine{Dir: dir, Env: env}}
	if !f.partialFix(ctx, &run, &x, tip) || f.partialFix(ctx, &run, &x, strings.Repeat("b", 40)) {
		t.Fatal("did not distinguish interrupted fix from another writer")
	}
	run.Head, x.interruptedHead = tip, run.Head
	if f.partialFix(ctx, &run, &x, x.interruptedHead) {
		t.Fatal("rewind granted a second attempt")
	}
}

func TestParityStartupQuotaScope(t *testing.T) {
	home := t.TempDir()
	store, err := leases.Open(leases.Options{Path: filepath.Join(home, ".git", "ledger"), RunPID: os.Getpid(), Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := retryFixture(9)
	f.opt.WaitRetry, f.leases = false, store
	f.e = openEngine(t, home, `{"vcs":{"provider":"file"},"agents":{"runner":"claude"}}`, nil)
	marks := f.providerMarks()
	for _, other := range []string{"model:bare:claude:opus", "profile:other:claude"} {
		if err := marks.Mark(other, "provider-quota", 3600); err != nil {
			t.Fatal(err)
		}
		if s := f.startupQuota(t.Context()); s.Kind != "" {
			t.Fatalf("sibling %q prevented routing: %+v", other, s)
		}
	}
	if err := marks.Mark("bare:claude", "provider-quota", 3600); err != nil {
		t.Fatal(err)
	}
	if s := f.startupQuota(t.Context()); s.Kind != bookkeeping.StepStop || s.Exit != 0 || !strings.HasPrefix(s.Line, "action=wait reason=provider-quota retry_after_s=") {
		t.Fatalf("whole-account quota did not prevent routing: %+v", s)
	}
}
