package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

// A failed required-check read can have the same exit status as pending CI.
// Only a readable result may let QA start, even after a transient failure.
func TestMigrationUnreadChecksBeforeQA(t *testing.T) {
	const policy = `{"vcs":{"provider":"github","repo":"example/project"},"verify":{"qa_mode":"ci"},"merge":{"required_checks":["unit"]}}`
	unread := &review.ExitError{Code: 2, Message: "pr-checks-required: unread: unit"}
	for _, tc := range []struct {
		name    string
		retry   bool
		answers []error
		reads   int
		green   bool
	}{
		{"no retry", false, []error{unread}, 1, false},
		{"recovers", true, []error{unread, nil}, 2, true},
		{"exhausted", true, []error{unread, unread, unread, unread, unread, unread}, 6, false},
		{"rate limited", true, []error{&review.ExitError{Code: 7, Message: "rate-limited reset=12007"}, nil}, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks := &jChecks{answers: tc.answers}
			f, _ := jCIForeground(t, policy, checks)
			f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0")
			var log bytes.Buffer
			f.opt.WaitRetry, f.opt.Stderr, f.opt.MaxIterations = tc.retry, &log, 1
			got := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
				if checks.count("pr-checks-required") >= tc.reads {
					t.Fatal("retried past the expected check budget")
				}
				req := prompt.Request{Role: "qa", PR: 12, Issue: 9}
				run := bookkeeping.StageRun{Role: "qa", PR: 12, Issue: 9, Head: strings.Repeat("a", 40)}
				s := f.beforeQA(ctx, Decisions{}, &req, &run)
				if s.Kind != "" {
					return s
				}
				if !tc.green || req.RequiredCIRed == nil || *req.RequiredCIRed {
					t.Fatalf("QA admitted without green CI: %+v", req)
				}
				return loopStop("qa-admitted")
			})
			if checks.count("pr-checks-required") != tc.reads || strings.Count(log.String(), "wait-retry ") != tc.reads-1 {
				t.Fatalf("unexpected checks or retries: %v %s", checks.calls, &log)
			}
			if tc.green {
				if got.Line != "stop qa-admitted" || got.Exit != 0 {
					t.Fatalf("green answer did not reach QA: %+v", got)
				}
			} else if got.Line != "stop reason=state-unavailable" || got.Exit != 1 {
				t.Fatalf("unread checks: %+v", got)
			}
			if tc.answers[0] != unread && !strings.Contains(log.String(), "sleep=7 reason=rate-limited") {
				t.Fatalf("did not honor reset: %s", &log)
			}
		})
	}
}

const migrationIssue = `{"number":7,"state":"open","labels":[],"body":"Greeting","comments":[{"body":"**PM spec:** greeting\n\n**Acceptance criteria**\n- [ ] AC1 greet prints hello (prose: manual check)\n"}]}`

func TestMigrationPreQARejectsAnotherHead(t *testing.T) {
	dir, env, git := processCheckout(t)
	e := sealedFixture(t, dir, env, git, `{"runner":"claude"}`, `,"verify":{"timeout_ms":900000}`)
	head := git("rev-parse", "HEAD")
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		switch verb {
		case "pr-mergeable":
			return []byte("MERGEABLE"), nil
		case "checkout-pr", "batch-members":
			return nil, nil
		case "view-issue":
			return []byte(migrationIssue), nil
		}
		return nil, fmt.Errorf("unexpected QA read %s %v", verb, args)
	}))
	path := filepath.Join(dir, ".talos", "qa-run-12.out")
	x := Execution{Request: prompt.Request{Role: "qa", Issue: 7, PR: 12, Dispatch: prompt.Dispatch{SHA: git("rev-parse", "HEAD^")}}}
	var stop *prompt.Stop
	if err := x.preQA(t.Context(), e); !errors.As(err, &stop) || stop.Reason != "head-moved" || x.Request.QARunStatus != nil {
		t.Fatalf("QA accepted results for a different commit: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("published transcript for a stale dispatch: %v", err)
	}
	x.Request.Dispatch.SHA = head
	if err := x.preQA(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || x.Request.QARunStatus == nil || *x.Request.QARunStatus != 0 || !bytes.Contains(data, []byte("qa-run: verdict PASS")) {
		t.Fatalf("missing pre-run outcome: %v %s", err, data)
	}
}

func TestMigrationQuotaRestoresAllowedTrackedEdit(t *testing.T) {
	dir, env, git := processCheckout(t)
	origin := t.TempDir()
	git("init", "-q", "--bare", "--template=", origin)
	git("remote", "add", "origin", origin)
	engineFile(t, dir, ".env.example", "E=1\n")
	git("add", ".env.example")
	e := sealedFixture(t, dir, env, git, `{"runner":"custom","runner_cmd":"/bin/cat"}`, `,"merge":{"forbidden_files_allow":[".env.example"]}`)
	git("push", "-q", "origin", "main")
	git("checkout", "-qb", "feat/issue-7-greeting")
	x := Execution{Request: prompt.Request{Role: "developer", Issue: 7}, Result: runner.Result{Quota: &runner.QuotaReset{Seconds: 100, Read: true}}}
	if err := x.restore(t.Context(), e, &runner.Runner{}, dir); err != nil {
		t.Fatal(err)
	}
	engineFile(t, dir, ".env.example", "E=2\n")
	if err := x.saveWork(t.Context()); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".env.example")); err != nil || string(data) != "E=1\n" {
		t.Fatalf("edit remained in the waiting checkout: %q %v", data, err)
	}
	next := Execution{Request: x.Request}
	if err := next.restore(t.Context(), e, &runner.Runner{}, dir); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".env.example")); err != nil || string(data) != "E=2\n" {
		t.Fatalf("allowed edit lost on replay: %q %v", data, err)
	}
}

func TestMigrationQuotaAfterPROpened(t *testing.T) {
	jRefuseNetwork(t)
	checked := false
	f, log := jReplayFixture(t, func(call string, n int) ([]byte, error) {
		switch call {
		case "view-issue 7", "view-issue 7 --spec":
			return []byte(migrationIssue), nil
		case "diff-pr 12 --git":
			return []byte(migrationReviewDiff), nil
		case "batch-members 7":
			checked = true
			return nil, nil
		case "upsert-pr-comment 12 --marker spec --body-file -":
			return []byte("comment=created"), nil
		case "find-pr 7 open":
			return []byte(`{"number":12}`), nil
		case "pr-head 12":
			return []byte(strings.Repeat("a", 40)), nil
		case "current-user ":
			return []byte("bot"), nil
		case "read-comments 12":
			return []byte(`{"comments":[]}`), nil
		}
		if strings.HasPrefix(call, "label-issue 7 ") || strings.HasPrefix(call, "label-pr 12 ") || strings.HasPrefix(call, "comment-pr 12 ") {
			return nil, nil
		}
		t.Errorf("unexpected reconciliation request %s", call)
		return nil, fmt.Errorf("unexpected %s", call)
	})
	var err error
	f.keeper, err = f.e.Bookkeeper(t.Context(), f.leases)
	if err != nil {
		t.Fatal(err)
	}
	run := bookkeeping.StageRun{Role: "developer", Issue: 7, OpenKnown: true, Targeted: true}
	x := Execution{Request: prompt.Request{Role: "developer", Issue: 7}, Result: runner.Result{
		Attempts: []runner.Attempt{{Account: "bare:claude"}}, Quota: &runner.QuotaReset{Seconds: 100, Read: true},
	}}
	s := f.resumeInterrupted(t.Context(), &run, &x, true)
	if s.Kind != bookkeeping.StepNext || !f.retry.ran || f.retry.again || !checked || strings.Contains(log.String(), "wait-retry") {
		t.Fatalf("developer replayed despite opening PR 12: %+v %s", s, log)
	}
	wantLease(t, f.leases, leases.StateFree)
	path, err := f.e.eventLogPath()
	if err != nil {
		t.Fatal(err)
	}
	rows, skipped, err := events.Read(path)
	if err != nil || skipped != 0 {
		t.Fatalf("unreadable event log: %v, skipped=%d", err, skipped)
	}
	var opened []int64
	for _, row := range rows {
		if row.Kind() == "developer" && row["verdict"] == "PR_OPENED" {
			pr, _ := row.Int("pr")
			opened = append(opened, pr)
		}
	}
	if !slices.Equal(opened, []int64{12}) {
		t.Fatalf("expected one PR_OPENED for 12, got %v", opened)
	}
}

func TestMigrationQuotaRechecksOpenPRs(t *testing.T) {
	for _, tc := range []struct {
		name, initial, after string
		want                 bookkeeping.Step
	}{
		{"still no PR", "", "", bookkeeping.Step{}},
		{"new PR during wait", "", `{"number":12}`, loopNext()},
		{"ambiguous before wait", "{\"number\":12}\n{\"number\":13}", "", loopError("state-unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, log := jReplayFixture(t, func(call string, n int) ([]byte, error) {
				switch call {
				case "view-issue 7":
					return []byte(`{"number":7,"state":"open","labels":[]}`), nil
				case "view-issue 7 --spec":
					return []byte(`{"number":7,"body":"pinned spec","comments":[]}`), nil
				case "find-pr 7 open":
					switch n {
					case 1:
						return nil, &review.ExitError{Code: 7, Message: "rate-limited reset=0"}
					case 2:
						return []byte(tc.initial), nil
					case 3:
						return []byte(tc.after), nil
					}
				}
				return nil, fmt.Errorf("unexpected request %s (%d)", call, n)
			})
			run := bookkeeping.StageRun{Role: "developer", Issue: 7, OpenKnown: true}
			x := Execution{Result: runner.Result{Attempts: []runner.Attempt{{Account: "bare:claude"}}, Quota: &runner.QuotaReset{Seconds: 100, Read: true}}}
			s := f.resumeInterrupted(t.Context(), &run, &x, true)
			if s.Kind != tc.want.Kind || s.Exit != tc.want.Exit || s.Line != tc.want.Line || f.retry.again != (tc.want.Kind == bookkeeping.StepNext) {
				t.Fatalf("replay step %+v, want %+v; retries: %s", s, tc.want, log)
			}
			if !strings.HasPrefix(log.String(), "wait-retry sleep=60 reason=quota-resume-unread") ||
				strings.Contains(log.String(), "sleep=40 reason=provider-quota") != (tc.initial == "") {
				t.Fatalf("PR-list reset not credited against quota: %s", log)
			}
			wantLease(t, f.leases, leases.StateOwn)
		})
	}
}

// The ready write is not proof of a transition. The independent guard must
// confirm it before another collect can start QA or read required checks.
func TestMigrationReadyReadback(t *testing.T) {
	e, _ := migrationReviewEngine(t, false)
	for _, tc := range []struct {
		name, answer, reason string
		err                  error
	}{
		{"still draft", "draft", "ready-pr-failed", nil},
		{"unreadable", "", "draft-unverified", &review.ExitError{Code: 2}},
		{"contradictory status", "ready", "draft-unverified", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			f := migrationReviewRun(t, e, func(verb string) ([]byte, error) {
				calls = append(calls, verb)
				if verb == "pr-is-draft" {
					return []byte(tc.answer), tc.err
				}
				return nil, nil
			})
			s := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
				return f.draft(ctx, router.Action{Kind: router.Wait, Reason: router.WaitDraft, PR: 12, Issue: 9})
			})
			if s.Exit != 1 || s.Line != "stop reason="+tc.reason || !slices.Equal(calls, []string{"ready-pr", "pr-is-draft"}) {
				t.Fatalf("ready readback: %+v, calls %v", s, calls)
			}
		})
	}
}

func TestMigrationFailedTopUpReview(t *testing.T) {
	e, home := migrationReviewEngine(t, true)
	f := migrationReviewRun(t, e, func(verb string) ([]byte, error) {
		t.Errorf("unexpected write or check during review: %s", verb)
		return nil, fmt.Errorf("unexpected %s", verb)
	})
	if s := f.acquire(t.Context(), 9); s.Kind != "" {
		t.Fatal(s)
	}
	r := &bookkeeping.Round{PR: 12, Issue: 9, Head: strings.Repeat("a", 40), Stage: "security", Batch: []string{"adversarial"}, Summary: []byte("security findings\n1. src/app.go:1 wrong")}
	got := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
		return f.advance(ctx, bookkeeping.Step{Kind: bookkeeping.StepReview, Round: r, Role: "adversarial"})
	})
	role, err := os.ReadFile(filepath.Join(home, "dispatched"))
	if err != nil || string(role) != "adversarial\n" || got.Exit != 1 || got.Failure != "agent-failed" || got.Line != "reason=dispatch-failed role=adversarial" {
		t.Fatalf("review failure: %+v, dispatched %q (%v)", got, role, err)
	}
	input, err := os.ReadFile(filepath.Join(home, "review-input"))
	if err != nil || !bytes.Contains(input, []byte(migrationReviewDiff)) {
		t.Fatalf("first review prompt lacks the PR diff: %v", err)
	}
}

const migrationReviewDiff = "diff --git a/src/app.go b/src/app.go\n--- a/src/app.go\n+++ b/src/app.go\n@@ -1 +1 @@\n-a\n+b\n"

func migrationReviewEngine(t *testing.T, reviewEnabled bool) (*Engine, string) {
	t.Helper()
	jRefuseNetwork(t)
	policy := fmt.Sprintf(`{"base_branch":"main","vcs":{"provider":"github","repo":"example/project"},
		"board":{"enabled":false},"pr":{"draft":true,"ready_gate":"off"},"verify":{"qa_mode":"ci"},
		"merge":{"required_checks":["unit"]},"spend":{"comment":false},"issues":{"claim":false},
		"agents":{"runner":"custom","runner_cmd":"/bin/sh ~/agent"},
		"roles":{"pm":false,"qa":true,"docs":false,"reviewer":false,"security":false,"adversarial":%t}}`, reviewEnabled)
	e, home := jSealedRun(t, policy, time.Now())
	engineFile(t, home, "agent", "echo \"$TALOS_ROLE\" >> \"$HOME/dispatched\"\ncat > \"$HOME/review-input\"\nexit 1\n")
	return e, home
}

func migrationReviewRun(t *testing.T, e *Engine, other func(string) ([]byte, error)) *foreground {
	t.Helper()
	head := strings.Repeat("a", 40)
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		switch verb {
		case "view-issue":
			return []byte(`{"number":9,"state":"open","labels":[{"name":"pipeline:review"}],"body":"body","comments":[]}`), nil
		case "pr-state":
			return []byte("open\n"), nil
		case "list-prs":
			return []byte(`[{"number":12,"headRefName":"fix/issue-9-x","headRefOid":"` + head + `","baseRefName":"main","isCrossRepository":false,"isDraft":true,"labels":[]}]`), nil
		case "list-issues", "list-needs-owner":
			return []byte("[]"), nil
		case "read-comments":
			return []byte(`{"comments":[]}`), nil
		case "pr-head":
			return []byte(head), nil
		case "current-user":
			return []byte("bot"), nil
		case "diff-pr":
			return []byte(migrationReviewDiff), nil
		case "view-pr":
			return []byte(`{"number":12,"baseRefName":"main","labels":[],"comments":[]}`), nil
		case "pr-mergeable":
			return []byte("MERGEABLE\n"), nil
		}
		return other(verb)
	}))
	store, err := e.LeaseStore()
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := e.Bookkeeper(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	return &foreground{e: e, leases: store, keeper: keeper, opt: RunOptions{Issue: 9, MaxIterations: 1, Stdout: io.Discard, Stderr: io.Discard}}
}

func TestMigrationClosedIssueReleasesLease(t *testing.T) {
	f, _, _ := prereadFixture(t, 7, true, func(verb string, args []string) ([]byte, error) {
		if verb != "view-issue" {
			t.Fatalf("unexpected request after issue closed: %s %v", verb, args)
		}
		return []byte(`{"number":7,"state":"closed"}`), nil
	})
	if _, err := f.leases.Acquire(t.Context(), 7, nil); err != nil {
		t.Fatal(err)
	}
	f.leased = 7
	result, dispatched := dispatchWalk(t, f, []int{7}, map[int]int{7: 12})
	if result.Line != "stop reason=issue-closed issue=7" || result.Exit != 0 || len(dispatched) != 0 {
		t.Fatalf("closed issue: %+v, dispatches %v", result, dispatched)
	}
	wantLease(t, f.leases, leases.StateFree)
}

func TestMigrationProviderQueueWaitEndsRun(t *testing.T) {
	f, log := retryFixture(9)
	got := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
		return f.gateEnd(ctx, mergeAction(12, 9), landing.GateResult{Verdict: landing.VerdictWait, Reason: "provider-queued", Queue: "provider"})
	})
	if got.Exit != 0 || got.Line != "stop verdict=wait reason=provider-queued" || log.Len() != 0 {
		t.Fatalf("provider handoff was retried: %+v %s", got, log)
	}
}

type migrationPull string

func (p migrationPull) PullFiles(context.Context, int) ([]review.ChangedFile, error) {
	return []review.ChangedFile{{Filename: "auth/login.go", Status: "modified"}}, nil
}

func (p migrationPull) PullDetail(context.Context, int) (review.PullDetail, error) {
	return review.PullDetail{Head: string(p), ChangedFiles: 1, LabelsRead: true}, nil
}

func TestMigrationReviewDecisionMismatch(t *testing.T) {
	for _, current := range []bool{true, false} {
		j, _, _ := newQueueJournal(t)
		head := j.member.Head
		recorded := head
		if !current {
			recorded = strings.Repeat("b", 40)
		}
		thread := ownerThread(t, "<!-- talos:review-roles head="+recorded+" required=reviewer skipped=security reason=no-match -->")
		var labels []string
		client := nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
			switch verb {
			case "current-user":
				return []byte("bot"), nil
			case "read-comments":
				return []byte(thread), nil
			case "comment-pr":
				return nil, nil
			case "label-pr":
				labels = append(labels, strings.Join(args, " "))
				return nil, nil
			case "check-approval-sha":
				return []byte("stale role=qa label=qa:pass"), queueLandStatus(1)
			}
			return j.Do(t.Context(), verb, args, body)
		})
		e, _ := leaseEngine(t, `{"base_branch":"main","vcs":{"provider":"github","repo":"example/project"},"roles":{"security":true,"required_when":{"security":["auth/**"]}}}`)
		var err error
		e.Gate, err = review.NewGate(review.Options{Client: client, Config: e.Config.Get, Pulls: migrationPull(head)})
		if err != nil {
			t.Fatal(err)
		}
		e.Landing, err = landing.New(landing.Options{Client: client, Git: j, Workspace: j, Approvals: j, Config: e.Config.Get})
		if err != nil {
			t.Fatal(err)
		}
		gate, err := e.MergeGate(t.Context(), 12, 9, head)
		if err != nil {
			t.Fatal(err)
		}
		if current {
			if gate.Verdict != landing.VerdictBlock || gate.Reason != "roles-decision-mismatch" || !slices.Equal(labels, []string{"12 --add pipeline:blocked"}) {
				t.Fatalf("mismatch did not replace the pending redispatch: %+v, labels %v", gate, labels)
			}
		} else if gate.Verdict != landing.VerdictRedispatch || gate.Reason != "stale-approvals" || !slices.Equal(labels, []string{"12 --remove qa:pass"}) {
			t.Fatalf("another head's decision interfered with re-review: %+v, labels %v", gate, labels)
		}
	}
}
