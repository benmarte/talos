package landing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func manualWorld(t *testing.T) (*world, *Service, *BaseLock, ManualRequest) {
	t.Helper()
	w := newWorld(t)
	w.set("pr-state", "merged")
	w.set("view-pr", `{"number":12,"headRefName":"fix/issue-9-bug","baseRefName":"main","headRefOid":"`+headSHA+`","labels":["qa:pass"]}`)
	w.set("issue-assignees", "BOT")
	w.hooks["close-issue"] = func(args []string, _ []byte) {
		w.set("view-issue "+args[0], `{"state":"closed","labels":[]}`)
	}
	w.hooks["comment-issue"] = func(args []string, body []byte) {
		data, err := json.Marshal(string(body))
		if err != nil {
			t.Fatal(err)
		}
		w.set("read-comments "+args[0], `{"comments":[{"author":{"login":"bot"},"body":`+string(data)+`}]}`)
	}
	s := w.service()
	lock, err := s.TryBase(t.Context())
	if err != nil || lock == nil {
		t.Fatalf("base lock: %v", err)
	}
	t.Cleanup(lock.Release)
	return w, s, lock, ManualRequest{PR: 12, Issue: 9, Operator: "bot", Check: context.Context.Err}
}

func TestManualNeverAdoptsLanding(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	if other, err := s.TryBase(t.Context()); other != nil || err != nil {
		t.Fatalf("contended base: %v, %v", other, err)
	}
	text := w.pending("9,10", "-,9.closes,9.siblings")
	if _, err := s.Manual(t.Context(), lock, req); err == nil {
		t.Fatal("reconciled an existing journal under a borrowed lock")
	}
	lock.Release()
	if other, err := s.TryBase(t.Context()); other != nil || err != nil {
		t.Fatalf("accepted a pending journal: %v, %v", other, err)
	}
	if w.recordText() != text || len(w.calls) != 0 {
		t.Fatalf("changed another landing: %q; %v", w.recordText(), w.calls)
	}
}

func TestManualProvesMergeAndDeliversOnce(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	req.CIRuns = "3"
	w.set("batch-members", "10\n11")
	got, err := s.Manual(t.Context(), lock, req)
	if err != nil || !got.Closed || got.Recorded || !slices.Equal(got.Members, []int{10, 11}) ||
		!slices.Equal(w.board, []string{"9 Done"}) || !slices.Equal(w.removed, []int{9}) {
		t.Fatalf("result=%+v err=%v calls=%v board=%v removed=%v", got, err, w.calls, w.board, w.removed)
	}
	if len(w.due) != 6 || w.due[3].Kind != DueMergedEvent || w.due[3].CIRuns != "3" || w.due[4].Kind != DueClosedEvent {
		t.Fatalf("merge reporting: %+v", w.due)
	}
	req.Heal, req.CIRuns = true, ""
	got, err = s.Manual(t.Context(), lock, req)
	if err != nil || !got.Recorded || !got.Closed || w.count("merge-pr") != 0 || w.count("close-issue") != 1 ||
		w.count("list-prs") != 1 || w.count("comment-issue") != 1 || w.count("label-issue") != 0 ||
		len(w.due) != 6 || len(w.board) != 1 || len(w.removed) != 1 || !absent(w.record()) {
		t.Fatalf("replayed or lost work: %+v, %v; %v", got, err, w.calls)
	}
}

func TestManualRejectsUnverifiedEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*world)
	}{
		{"open", func(w *world) { w.set("pr-state", "open") }},
		{"wrong target", func(w *world) { w.set("view-pr", `{"number":12,"headRefName":"fix/issue-9-x","baseRefName":"other"}`) }},
		{"wrong issue", func(w *world) { w.set("view-pr", `{"number":12,"headRefName":"fix/issue-99-x","baseRefName":"main"}`) }},
		{"other head", func(w *world) { w.set("pr-head", movedSHA) }},
		{"wrong tree", func(w *world) { w.tree = movedSHA }},
		{"unreachable", func(w *world) { w.onBase = false }},
		{"unknown issue", func(w *world) { w.set("view-issue", `{"labels":[]}`) }},
		{"queued again", func(w *world) { w.set("view-issue", `{"state":"open","labels":["pipeline:ready"]}`) }},
		{"owner changed", func(w *world) {
			w.hooks["read-comments"] = func([]string, []byte) { w.set("issue-assignees", "alice") }
		}},
		{"not claimed", func(w *world) { w.set("issue-assignees", "") }},
		{"no trusted author", func(w *world) { w.fail("current-user", 3, "", "") }},
		{"bad thread", func(w *world) { w.set("read-comments", `{}`) }},
		{"closing uncertain", func(w *world) { w.fail("pr-closes-issue", 2, "closes", "") }},
		{"closed but unlinked", func(w *world) {
			w.set("view-issue", `{"state":"closed","labels":[]}`)
			w.set("pr-closes-issue", "part-of")
		}},
		{"invalid batch", func(w *world) { w.set("batch-members", "10\n10") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, s, lock, req := manualWorld(t)
			tc.change(w)
			got, err := s.Manual(t.Context(), lock, req)
			if err == nil || got.Closed || w.count("merge-pr") != 0 || w.count("to-base") != 0 || w.count("comment-issue") != 0 ||
				w.count("close-issue") != 0 || len(w.due)+len(w.board)+len(w.removed) != 0 || !absent(w.record()) {
				t.Fatalf("unsafe reconciliation: %+v, %v, %v", got, err, w.calls)
			}
		})
	}
}

func TestManualUnacknowledgedWritesAreReadOnlyOnRetry(t *testing.T) {
	for _, verb := range []string{"comment-issue", "close-issue"} {
		t.Run(verb, func(t *testing.T) {
			w, s, lock, req := manualWorld(t)
			req.Heal = true
			delete(w.hooks, verb)
			w.fail(verb, 1, "", "lost reply")
			for range 2 {
				if got, err := s.Manual(t.Context(), lock, req); err == nil || got.Closed || got.Post.Complete {
					t.Fatalf("ambiguous answer became success: %+v %v", got, err)
				}
			}
			if w.count(verb) != 1 || w.count("list-prs") != 0 || len(w.board)+len(w.removed)+len(w.due) != 0 {
				t.Fatalf("ambiguous write replayed or reported: %v", w.calls)
			}
			if verb == "close-issue" {
				w.set("view-issue", `{"state":"closed","labels":[]}`)
				if got, err := s.Manual(t.Context(), lock, req); err != nil || !got.Closed || w.count("close-issue") != 1 || len(w.board) != 1 {
					t.Fatalf("did not reconcile a proven closure: %+v %v %v", got, err, w.calls)
				}
			}
		})
	}
}

func TestManualHealMemberIsOnlyOneIssue(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	req.Issue, req.Member, req.Heal = 10, true, true
	w.set("view-issue 10", `{"state":"open","number":10,"body":"Batched into: #9","labels":["epic:1"]}`)
	w.set("batch-members", "10\n11")
	w.set("issue-assignees 9", "alice")
	w.set("issue-assignees 11", "alice")
	w.set("issue-assignees 10", "alice")
	if _, err := s.Manual(t.Context(), lock, req); err == nil || w.count("comment-issue") != 0 {
		t.Fatal("healed another operator's member")
	}
	w.set("issue-assignees 10", "bot")
	w.set("pr-closes-issue", "part-of")
	if _, err := s.Manual(t.Context(), lock, req); err == nil || w.count("comment-issue") != 0 {
		t.Fatal("adopted a member the PR does not close")
	}
	w.set("pr-closes-issue", "closes")
	got, err := s.Manual(t.Context(), lock, req)
	if err != nil || !got.Closed || len(got.Members) != 0 || w.count("list-prs") != 0 ||
		w.count("close-issue 10 --no-comment") != 1 || w.count("close-issue") != 1 || !slices.Equal(w.removed, []int{10}) {
		t.Fatalf("member healing escaped its scope: %+v %v %v", got, err, w.calls)
	}
	for _, d := range w.due {
		if d.Kind == DueSpend || d.Issue != 10 {
			t.Fatalf("member healing wrote outside its scope: %+v", d)
		}
	}
}

func TestManualTrustedMarkerAvoidsDuplicateReports(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	w.set("read-comments", `{"comments":[{"author":{"login":"bot"},"body":"<!-- talos:issue-closed pr=12 -->"}]}`)
	req.Heal = true
	got, err := s.Manual(t.Context(), lock, req)
	if err != nil || !got.Recorded || !got.Closed || w.count("comment-issue") != 0 || len(w.due) != 0 ||
		w.count("close-issue 9 --no-comment") != 1 || w.count("label-issue 9 --remove pipeline:merged") != 1 {
		t.Fatalf("trusted close marker: %+v %v %v", got, err, w.calls)
	}
}

func TestManualRequiresClosureReadback(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	delete(w.hooks, "close-issue")
	result, err := s.Manual(t.Context(), lock, req)
	if err == nil || result.Closed || w.count("close-issue") != 1 || len(w.board)+len(w.due)+len(w.removed) != 0 {
		t.Fatalf("unverified close reported as settled: %+v %v %v", result, err, w.calls)
	}
}

func TestManualPartOfLeavesIssueOpen(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	req.Heal = true
	w.set("pr-closes-issue", "part-of")
	got, err := s.Manual(t.Context(), lock, req)
	if err != nil || got.Closed || !got.PartOf || !slices.Equal(w.board, []string{"9 In progress"}) ||
		w.count("close-issue") != 0 || w.count("list-prs") != 0 || len(w.bodies) != 1 || !strings.Contains(w.bodies[0], "talos:part-of pr=12") {
		t.Fatalf("part-of: %+v %v; %v", got, err, w.calls)
	}
	for _, d := range w.due {
		if d.Event == "issue-closed" || d.CIRuns != "" {
			t.Fatalf("false close or CI count: %+v", d)
		}
	}
}

func TestManualHandoffNeedsCurrentGateAndNeverMerges(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	w.config["merge.auto"] = false
	w.set("pr-state", "open")
	req.Handoff, req.Details = true, "- Evidence: https://example.test/e"
	w.fail("pr-checks-required", 2, "", "pending")
	if _, err := s.Manual(t.Context(), lock, req); err == nil || w.count("comment-pr") != 0 {
		t.Fatal("handed off a pending check")
	}
	w.set("pr-checks-required", "")
	if _, err := s.Manual(t.Context(), lock, req); err != nil {
		t.Fatal(err)
	}
	if w.count("comment-pr") != 1 || len(w.due) != 1 || !strings.Contains(w.bodies[0], req.Details) || !strings.Contains(w.bodies[0], "APPROVED") {
		t.Fatalf("handoff: %v %v %v", w.calls, w.due, w.bodies)
	}
	if _, err := s.Manual(t.Context(), lock, req); err == nil || w.count("comment-pr") != 1 || len(w.due) != 1 {
		t.Fatal("re-sent a handoff with an unobserved receipt")
	}
	if w.count("merge-pr")+w.count("label-pr")+w.count("close-issue")+w.count("to-base")+len(w.removed)+len(w.board) != 0 {
		t.Fatalf("handoff performed merge work: %v", w.calls)
	}
}

func TestManualHonorsLeaseAndRateLimit(t *testing.T) {
	w, s, lock, req := manualWorld(t)
	path := filepath.Join(w.common, "talos-lease.ledger")
	line := fmt.Sprintf("issue=9 held=1 expires=9999999999 pid=%d\n", os.Getppid())
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Manual(t.Context(), lock, req); err == nil || w.count("comment-issue") != 0 {
		t.Fatal("ignored another run's lease")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != line {
		t.Fatalf("altered foreign lease: %q, %v", data, err)
	}
	s.opt.RunPID = os.Getppid()
	req.Heal = true
	w.fail("pr-state", ExitRateLimited, "", "rate-limited reset=1")
	_, err := s.Manual(t.Context(), lock, req)
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != ExitRateLimited || w.count("pr-state") != 1 {
		t.Fatalf("lost provider throttle: %v, %v", err, w.calls)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != line {
		t.Fatalf("heal dropped an existing lease: %q, %v", data, err)
	}
}
