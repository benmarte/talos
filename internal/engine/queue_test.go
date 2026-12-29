package engine

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/queue"
)

func TestQueueReadOnlyInspectionExcludesUnconfirmedHeads(t *testing.T) {
	head := strings.Repeat("a", 40)
	comment := func(line string) string {
		return fmt.Sprintf(`{"comments":[{"author":{"login":"owner"},"body":%q}]}`, line+"\n<!-- talos:queue -->")
	}
	replies := routeReplies{
		"current-user":     "owner",
		"list-prs":         `[{"number":13,"baseRefName":"stable"},{"number":16,"baseRefName":"stable"}]`,
		"pr-head 13":       head,
		"pr-head 16":       head,
		"read-comments 13": comment("queue: unconfirmed base=stable head=" + head + " commit=-"),
		"read-comments 16": comment("queue: base=stable head=" + head + " eligible=2026-01-01T00:00:00Z\nState: building, position 1, in candidate `batch-1`."),
	}
	e := sweepEngine(t, `{"base_branch":"stable","merge":{"queue":"talos"}}`, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		if _, ok := replies[strings.TrimSpace(verb+" "+strings.Join(args, " "))]; !ok || len(body) != 0 {
			t.Fatalf("inspection attempted %s %v", verb, args)
		}
		return replies.Do(t.Context(), verb, args, body)
	}), "TALOS_RESULT_READONLY=1")
	const skipped = "skipped pr=13 reason=landing-unverified\n"
	for _, tc := range []struct {
		verb string
		code int
		want string
	}{
		{"list", 0, "queued pr=16 head=" + head + " eligible=2026-01-01T00:00:00Z\n" + skipped},
		{"status", 0, "position=1 pr=16 state=building candidate=batch-1\n" + skipped},
		{"run", 1, "stop reason=result-readonly\n"},
	} {
		var out strings.Builder
		if code := e.Queue(t.Context(), []string{tc.verb}, &out, io.Discard); code != tc.code || out.String() != tc.want {
			t.Fatalf("%s: exit=%d out=%q", tc.verb, code, out.String())
		}
	}
	var stop *landing.StopError
	if _, err := e.MergeGate(t.Context(), 16, 7, head); !errors.As(err, &stop) || stop.Reason != "result-readonly" {
		t.Fatalf("read-only gate: %v", err)
	}
}

func TestQueueBusyWithDirectLandingLock(t *testing.T) {
	e := sweepEngine(t, `{"base_branch":"main","merge":{"queue":"talos","queue_timeout_s":30}}`, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		t.Fatalf("provider call under another landing's lock: %s", verb)
		return nil, nil
	}))
	lock, err := e.Landing.TryBase(t.Context())
	if err != nil || lock == nil {
		t.Fatalf("acquiring landing lock: %v", err)
	}
	defer lock.Release()
	var out strings.Builder
	if code := e.Queue(t.Context(), []string{"run"}, &out, io.Discard); code != 0 || out.String() != "verdict=wait\nreason=queue-busy\n" {
		t.Fatalf("busy runner: exit=%d out=%q", code, out.String())
	}
}

func TestQueueProviderMissingAckAndPendingJournal(t *testing.T) {
	req := landing.GateRequest{PR: 13, Issue: 7, Head: strings.Repeat("a", 40)}
	approved := landing.GateResult{PR: req.PR, Issue: req.Issue, Head: req.Head, Base: "main", PRLabels: []string{"review:approved"}, IssueLabels: []string{},
		Queue: "provider", Verdict: landing.VerdictEnqueue}
	calls := 0
	e := sweepEngine(t, `{"base_branch":"main","merge":{"queue":"native"}}`, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		calls++
		if verb != "enqueue-pr" || strings.Join(args, " ") != "13 --sha "+req.Head || calls != 1 {
			t.Fatalf("unsafe call: %s %v", verb, args)
		}
		return []byte("Queued PR #99\n"), nil
	}))
	for _, invalidate := range []func(*landing.GateResult){
		func(r *landing.GateResult) { r.Stale = []string{"reviewer"} },
		func(r *landing.GateResult) { r.IssueLabels = nil },
		func(r *landing.GateResult) { r.IssueLabels = []string{bookkeeping.LabelNeedsOwner} },
		func(r *landing.GateResult) { r.Head = strings.Repeat("b", 40) },
	} {
		r := approved
		invalidate(&r)
		if e.enqueue(t.Context(), req, &r, "pr") == nil || calls != 0 {
			t.Fatalf("incomplete gate sent to provider: %+v", r)
		}
	}
	r := approved
	if err := e.enqueue(t.Context(), req, &r, "pr"); err != nil || calls != 1 || r.Verdict != landing.VerdictWait || r.Reason != "enqueue-failed" {
		t.Fatalf("unconfirmed enqueue: %+v %v", r, err)
	}
	engineFile(t, e.Dir, ".git/talos/landing-main", "interrupted intent\n")
	r = approved
	if err := e.enqueue(t.Context(), req, &r, "pr"); err != nil || calls != 1 || r.Verdict != landing.VerdictWait || r.Reason != "queue-state-unverified" {
		t.Fatalf("pending journal: %+v %v", r, err)
	}
}

func TestQueueDrainUsesFinalBatchAndCheckout(t *testing.T) {
	const warning = "warn reason=cleanup-failed branch=candidate-1"
	const merged = "queue verdict=ejected ejected=13 issue=7 verdict=merged merged=14 issue=8"
	for _, tc := range []struct {
		target int
		tail   string
		want   string
	}{
		{0, "", ""},
		{8, "", merged},
		{0, "stop reason=trust-unverified", merged + " stop reason=trust-unverified"},
		{0, "checkout=failed", merged + " checkout=failed reason=checkout-return-failed"},
		{0, "verdict=wait", merged + " verdict=wait reason=queue-state-unverified"},
	} {
		r := queue.Result{Verdict: "merged", Merged: []int{14}, Ejected: []int{13},
			Lines: []string{"verdict=ejected", "ejected=13 issue=7", warning, "verdict=merged", "merged=14 issue=8"}}
		if tc.tail != "" {
			r.Lines = append(r.Lines, tc.tail)
		}
		switch tc.tail {
		case "stop reason=trust-unverified":
			r.Stop, r.ExitCode = "trust-unverified", 1
		case "verdict=wait":
			r.Verdict, r.Reason = "wait", "queue-state-unverified"
			r.Lines = append(r.Lines, "reason="+r.Reason)
		}
		var out strings.Builder
		f := foreground{opt: RunOptions{Issue: tc.target, Stdout: &out}}
		s := f.queueStep(r)
		if tc.want == "" {
			if s.Kind != bookkeeping.StepNext || out.String() != warning+"\nstop "+merged+"\n" {
				t.Fatalf("drain did not advance: %+v %q", s, out.String())
			}
		} else if s.Kind != bookkeeping.StepStop || s.Exit != 0 || s.Line != tc.want || out.String() != warning+"\n" {
			t.Fatalf("target %d tail %q: %+v %q", tc.target, tc.tail, s, out.String())
		}
	}
}

// The repository's auto-merge setting is no veto of the Talos queue: only
// merge.auto decides whether the queue lands anything.
func TestQueueRunFollowsMergeAutoNotTheRepositorySetting(t *testing.T) {
	for _, tc := range []struct {
		auto string
		off  bool
	}{{"false", true}, {"true", false}} {
		e := sweepEngine(t, `{"base_branch":"main","merge":{"auto":`+tc.auto+`,"queue":"talos"}}`, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
			if verb == "auto-merge-allowed" {
				t.Fatalf("merge.auto %s: the repository setting was read", tc.auto)
			}
			switch verb {
			case "current-user":
				return []byte("owner"), nil
			case "list-prs":
				return []byte("[]"), nil
			}
			return nil, nil
		}))
		if out, err := exec.CommandContext(t.Context(), "git", "-C", e.Dir, "remote", "add", "origin", "https://example.test/r.git").CombinedOutput(); err != nil {
			t.Fatalf("git remote add: %v: %s", err, out)
		}
		var out strings.Builder
		var diag strings.Builder
		code := e.Queue(t.Context(), []string{"run"}, &out, &diag)
		if tc.off && (code != 0 || out.String() != "verdict=off\n") {
			t.Errorf("merge.auto %s: exit=%d out=%q", tc.auto, code, out.String())
		}
		if !tc.off && (code != 0 || !strings.HasPrefix(out.String(), "verdict=empty\n")) {
			t.Errorf("merge.auto %s: exit=%d out=%q", tc.auto, code, out.String())
		}
	}
}
