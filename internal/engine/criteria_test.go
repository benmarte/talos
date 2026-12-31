package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func TestCriteriaRefusalKeepsCheckedProjection(t *testing.T) {
	ctx := t.Context()
	e, store := leaseEngine(t, `{"roles":{"pm":true,"qa":true},"pipeline":{"stages":["pm","developer","qa","security"],"stage_when":{"security":["labels:backend"]}}}`)
	const doc = `{"number":7,"body":"- [ ] AC1 (prose: older)","comments":[{"body":"**PM spec:**\n- [ ] AC1 (test) handles a missing file"}]}`
	replies := routeReplies{"view-issue 7 --spec": doc, "check-attempt 7": "", "batch-members 7": ""}
	nextGate(t, e, replies)
	var env bookkeeping.Env
	if err := e.BindCriteria(ctx, &env, store); err != nil {
		t.Fatal(err)
	}
	var handoff mappingRepair
	ok, err := env.Mapping(context.WithValue(ctx, mappingKey{}, &handoff), 9, 7)
	a := handoff.result.Action
	if err != nil || ok || a.Stage != router.StagePM || a.Reason != "spec-repair" || a.PR != 9 || string(handoff.result.Evidence.Specs[7]) != doc {
		t.Fatalf("lost refusal before PM handoff: %t %v %+v", ok, err, handoff.result)
	}
	old, err := router.SpecKey([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	changed, err := router.SpecKey([]byte(strings.Replace(doc, "a missing file", "a renamed file", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if handoff.canRetry(changed, 7) {
		t.Fatal("allowed a retry outside a counted round")
	}
	handoff.next = "fix-round stage=pm"
	if handoff.canRetry(old, 7) || !handoff.canRetry(changed, 7) {
		t.Fatal("repeated a rejected PM dispatch or suppressed a new one")
	}
	check, err := env.SpecCheck(ctx, []byte(doc), true)
	if err != nil || check.Code != 1 || !strings.HasPrefix(check.Out, "spec-check: refused tests-line-missing:") {
		t.Fatalf("ignored latest PM comment: %+v %v", check, err)
	}
	for _, known := range []bool{false, true} {
		flow, err := env.Flow(ctx, 9, nil, known)
		if err != nil || !slices.Contains(flow.Conditional, "security") || slices.Contains(flow.Active, "security") == known {
			t.Fatalf("label certainty lost: known=%v, %+v %v", known, flow, err)
		}
	}
	delete(replies, "view-issue 7 --spec") // the router supplied the projection already
	for _, noMapping := range []bool{false, true} {
		code, out, err := e.RouteCriteria().SpecUsable(ctx, 7, []byte(doc), noMapping)
		if err != nil || (code == 0) != noMapping || !noMapping && !strings.Contains(out, "no Tests: line") {
			t.Fatalf("wrong mapping scope: %d %s %v", code, out, err)
		}
	}
	const prefix = "- [ ] AC2 café 水 "
	rows, err := env.MarkerRows(ctx, "intro\r\n"+prefix+"(test)")
	at := utf8.RuneCountInString(prefix)
	if err != nil || len(rows) != 1 || rows[0].Line != 1 || rows[0].Start != at || rows[0].End != at+6 {
		t.Fatalf("marker span is not in characters: %+v %v", rows, err)
	}
}

func TestCriteriaNoSlotDoesNotJudgeOrStealLease(t *testing.T) {
	ctx := t.Context()
	e, store := leaseEngine(t, `{"admission":{"verify_slots":1}}`, "TALOS_ADMISSION_DIR="+t.TempDir(), "TALOS_ADMISSION_WAIT_S=0")
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		t.Fatalf("read or wrote before a slot: %s %v", verb, args)
		return nil, nil
	}))
	var env bookkeeping.Env
	if err := e.BindCriteria(ctx, &env, store); err != nil {
		t.Fatal(err)
	}
	other, err := e.VerifySlot(ctx, "8", 1)
	if err != nil || other == nil {
		t.Fatalf("fixture slot: %v", err)
	}
	defer other.Release()
	for _, state := range []leases.State{leases.StateFree, leases.StateOwn} {
		if state == leases.StateOwn {
			if _, err := store.Acquire(ctx, 7, nil); err != nil {
				t.Fatal(err)
			}
		}
		result, err := env.RedCheck(ctx, 7, strings.Repeat("a", 40))
		if err != nil || result.Code != criteria.ExitNoSlot || result.Out != "" {
			t.Fatalf("unadmitted run became a judgment: %+v %v", result, err)
		}
		wantLease(t, store, state)
	}
}

func TestCriteriaRedProofUsesIsolatedCheckoutAndExplicitEvidence(t *testing.T) {
	ctx := t.Context()
	dir, _, git := processCheckout(t)
	engineFile(t, dir, "tests/test-greet.sh", `test "$TALOS_ISSUE_NUMBER" = 7 && test "$TALOS_BASE_BRANCH" = main &&
 test "$TALOS_WORKTREE_PATH" = "$PWD" && test ! -e feature &&
 test -z "$GH_TOKEN$GIT_DIR$TALOS_QA_RESULTS" && printf '  ok  AC1 greet prints hello\n'`)
	git("add", "tests/test-greet.sh")
	git("commit", "-qm", "test")
	engineFile(t, dir, "feature", "implemented")
	git("add", "feature")
	git("commit", "-qm", "feature")
	head := git("rev-parse", "HEAD")
	before := git("worktree", "list", "--porcelain")
	e := openEngine(t, dir, `{"base_branch":"main","verify":{"commands":["env CHECK=test bash --noprofile --norc -e"]}}`, nil)
	// Pass the path as an argument to the project's test runner, not as shell text.
	e.Env = append(e.Env, "GH_TOKEN=synthetic", "TALOS_QA_RESULTS=wrong", "GIT_DIR=/nonexistent", "GIT_INDEX_FILE=/nonexistent", "GIT_CONFIG_PARAMETERS=invalid", "TMPDIR="+t.TempDir())
	const doc = "{\"body\":\"- [ ] AC1 (test) greet prints hello\\n**Tests:** `tests/test-greet.sh`\"}"
	nextGate(t, e, routeReplies{"view-issue 7 --spec": doc, "batch-members 7": ""})
	var env bookkeeping.Env
	if err := e.BindCriteria(ctx, &env, nil); err != nil {
		t.Fatal(err)
	}
	result, err := env.RedCheck(ctx, 7, head)
	if err != nil || result.Code != 1 || result.Out != "kind-mismatch AC1 want=same\nred-check: MISMATCH 1\n" {
		t.Fatalf("lost positive evidence from red checkout: %+v err=%v", result, err)
	}
	revised, err := env.ReviseSpec(ctx, 7, []byte(result.Out))
	if err != nil || revised.Code != 0 || !strings.Contains(revised.Out, "AC1 (same:") || !strings.Contains(revised.Out, "`tests/test-greet.sh`") {
		t.Fatalf("unexpected revision: %+v %v", revised, err)
	}
	if after := git("worktree", "list", "--porcelain"); after != before || git("rev-parse", "HEAD") != head {
		t.Fatalf("proof changed an unrelated checkout: %s", after)
	}
}

func TestCriteriaOnlyRemovesOwnCheckout(t *testing.T) {
	ctx := t.Context()
	dir, _, git := processCheckout(t)
	e := openEngine(t, dir, `{}`, nil)
	other := filepath.Join(t.TempDir(), "talos-red-check.other", "wt")
	git("worktree", "add", "-q", "--detach", other, "HEAD")
	engineFile(t, other, "untracked", "preserve")
	before := git("worktree", "list", "--porcelain")
	c := e.Criteria()
	for _, args := range [][]string{{"worktree", "remove", "--force", other}, {"worktree", "prune"}, {"fetch", "-q", "origin", "+bad:main"}} {
		if _, err := c.Git(ctx, dir, args); err == nil {
			t.Fatalf("permitted %q", args)
		}
	}
	if data, err := os.ReadFile(filepath.Join(other, "untracked")); err != nil || string(data) != "preserve" ||
		git("worktree", "list", "--porcelain") != before {
		t.Fatal("removed an unrelated checkout")
	}
}

func TestCriteriaVerificationDataBoundaries(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"vcs":{"token_env":"CUSTOM_LOGIN"}}`, nil)
	e.Env = append(e.Env, "CUSTOM_LOGIN=synthetic", "BASH_ENV=/bad", "GH_TOKEN=synthetic", "TALOS_RUN_SEAL=private")
	engineFile(t, dir, ".talos/observers.env", "PORT=1234\nPATH=/wrong\nLD_PRELOAD=bad\nTALOS_ROLE=qa\nTRACE=$(exit 1)\nGIT_DIR=/wrong\n")
	env := e.VerifyEnv(dir, "7", "main")
	if envValue(env, "PORT") != "1234" || envValue(env, "TRACE") != "$(exit 1)" || envValue(env, "PATH") != "/usr/bin:/bin" {
		t.Fatal("observer data was interpreted or replaced the search path")
	}
	for _, key := range []string{"CUSTOM_LOGIN", "GH_TOKEN", "BASH_ENV", "GIT_DIR", "TALOS_ROLE", "TALOS_RUN_SEAL", "LD_PRELOAD"} {
		if envValue(env, key) != "" {
			t.Errorf("leaked %s", key)
		}
	}
	other := t.TempDir()
	engineFile(t, other, ".talos/observers.env", "PORT=wrong\n")
	var rejected []string
	cwd := filepath.Join(dir, ".talos")
	env = e.verifyEnv(cwd, dir, other, "7", "main", func(key string) { rejected = append(rejected, key) })
	if envValue(env, "PWD") != cwd || envValue(env, "TALOS_WORKTREE_PATH") != other || envValue(env, "PORT") != "1234" ||
		!slices.Equal(rejected, []string{"PATH", "LD_PRELOAD", "GIT_DIR"}) {
		t.Fatalf("worktree changed observer source or diagnostics: %v", rejected)
	}
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, ".talos"), filepath.Join(link, ".talos")); err != nil {
		t.Fatal(err)
	}
	if envValue(e.VerifyEnv(link, "7", "main"), "PORT") != "" {
		t.Fatal("read observer assignments outside checkout")
	}
}

func TestCriteriaOverflowAndTimeoutDiscardPartialPass(t *testing.T) {
	cmd := runner.Command{Dir: t.TempDir(), Env: []string{"PATH=/usr/bin:/bin"}, Argv: []string{"/bin/sh", "-c", "echo 'ok  AC1'; echo 'FAIL  AC1' >&2"}}
	out, err := boundedCheck(t.Context(), cmd, time.Second, true, 8)
	if err == nil || len(out.Stdout) != 0 {
		t.Fatalf("accepted incomplete evidence: %+v %v", out, err)
	}
	cmd.Argv[2] = "echo 'ok  AC1'; exec sleep 20"
	out, err = runCheck(t.Context(), cmd, 50*time.Millisecond, true)
	if !errors.Is(err, context.DeadlineExceeded) || out.ExitCode != runner.ExitTimeout || len(out.Stdout) != 0 {
		t.Fatalf("accepted timed-out evidence: %+v, %v", out, err)
	}
}

func TestCriteriaRejectsStaleEvidenceAndUnreadBudget(t *testing.T) {
	e, store := leaseEngine(t, `{}`)
	nextGate(t, e, nextClient(func(verb string, _ []string, _ []byte) ([]byte, error) {
		switch verb {
		case "pr-head":
			return []byte(strings.Repeat("c", 40)), nil
		case "diff-pr":
			return nil, &review.ExitError{Code: 7}
		default:
			t.Fatalf("unexpected provider write: %s", verb)
			return nil, nil
		}
	}))
	if err := e.Criteria().Attach(t.Context(), "9", strings.Repeat("a", 40), []string{"capture.png"}); err == nil {
		t.Fatal("permitted evidence for a superseded head")
	}
	var env bookkeeping.Env
	if err := e.BindCriteria(t.Context(), &env, store); err != nil {
		t.Fatal(err)
	}
	check, err := env.TestBudget(t.Context(), 9)
	if err != nil || check.Code != 7 || check.Out != "" {
		t.Fatalf("provider failure treated as an inspected diff: %+v %v", check, err)
	}
}
