package landing

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the landing gate (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-batching-834.sh AC4 (#834): gate merge checks the closing keyword for the
// lead and every batch member. A member the body does not close blocks, and the
// comment names it; a members read that failed is not "no members" and waits
// before any later gate; a provider without the verb is the unbatched case.
func TestRetiredIGateChecksEveryBatchMember(t *testing.T) {
	gate := func(w *world) GateResult {
		t.Helper()
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	closes := func(w *world, open string) {
		w.hooks["pr-closes-issue"] = func(args []string, _ []byte) {
			if len(args) == 2 && args[1] == open {
				w.set("pr-closes-issue", "part-of")
			} else {
				w.set("pr-closes-issue", "closes")
			}
		}
	}

	w := newWorld(t)
	w.set("batch-members", "10\n11")
	closes(w, "")
	if res := gate(w); res.Verdict != VerdictMerge {
		t.Errorf("a body closing the lead and every member: %s %q", res.Verdict, res.Reason)
	}
	for _, want := range []string{"pr-closes-issue 12 10", "pr-closes-issue 12 11"} {
		if !slices.Contains(w.calls, want) {
			t.Errorf("no %q in %q", want, w.calls)
		}
	}

	w = newWorld(t)
	w.set("batch-members", "10\n11")
	closes(w, "11")
	res := gate(w)
	if res.Verdict != VerdictBlock || res.Reason != "closing-keyword" {
		t.Errorf("a member left open: %s %q", res.Verdict, res.Reason)
	}
	named := false
	for _, p := range res.Writes {
		named = named || p.Verb == "comment-pr" && strings.Contains(string(p.Stdin), "#11")
	}
	if !named || w.count("pr-checks-required") != 0 {
		t.Errorf("the block comment does not name #11 or a later gate ran: writes %+v, calls %q", res.Writes, w.calls)
	}

	w = newWorld(t)
	w.fail("batch-members", 3, "", "could not read the issue list")
	if res := gate(w); res.Verdict != VerdictWait || res.Reason != "closing-keyword-unverified" || w.count("pr-checks-required") != 0 {
		t.Errorf("an unreadable members list: %s %q, calls %q", res.Verdict, res.Reason, w.calls)
	}

	w = newWorld(t)
	w.fail("batch-members", 2, "", "not implemented")
	if res := gate(w); res.Verdict != VerdictMerge || w.count("pr-closes-issue") != 0 {
		t.Errorf("a provider without batch-members: %s %q, calls %q", res.Verdict, res.Reason, w.calls)
	}
}

// test-conflict-draft-no-qa-1258.sh AC1/AC2/AC5 (#1258): a conflicting draft
// whose only missing approval is qa:pass goes to the merge-conflict round,
// not to approvals-missing; a conflict the merge check alone sees (the union
// paths conflict-files leaves out) waits base-synced; with no conflict at all
// the draft waits on QA as before.
func TestRetiredIConflictingDraftWithoutQAIsSynced(t *testing.T) {
	gate := func(change func(w *world)) GateResult {
		t.Helper()
		w := newWorld(t)
		w.missing = []string{"qa:pass"}
		w.set("pr-is-draft", "draft")
		change(w)
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9, DraftFlow: true})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := gate(func(w *world) { w.set("conflict-files", "CHANGELOG.md") })
	if res.Verdict != VerdictRedispatch || res.Reason != "merge-conflict" || len(res.Writes) != 1 || res.Writes[0].Kind != WriteSync {
		t.Fatalf("AC1 a conflicting draft without qa:pass: %s %q, writes %+v", res.Verdict, res.Reason, res.Writes)
	}
	// The sync is the merge-base round: a conflict it cannot resolve stays the
	// developer's, and one the union merge resolves waits for CI at the new head.
	if v, why := res.After([]WriteResult{{Write: res.Writes[0], Err: errors.New("conflict in a.go")}}); v != VerdictRedispatch || why != "merge-conflict" {
		t.Errorf("AC1 a confirmed conflict: %s %q", v, why)
	}
	if v, why := res.After([]WriteResult{{Write: res.Writes[0]}}); v != VerdictWait || why != "base-synced" {
		t.Errorf("AC2 a union-path-only conflict: %s %q", v, why)
	}
	if res := gate(func(w *world) {}); res.Reason == "merge-conflict" || res.Reason == "base-synced" {
		t.Errorf("AC5 no conflict: %s %q", res.Verdict, res.Reason)
	}
}

// test-closing-keyword-unverified-wait.sh (#774): a closing-keyword check that
// could not look, for any reason, makes gate merge wait with
// closing-keyword-unverified: no later gate runs and nothing is written. A
// capped sibling list blocks instead, labelling the PR and posting the marker
// line; a PR the check passes still merges.
func TestRetiredIUnverifiedClosingKeywordWaits(t *testing.T) {
	gate := func(w *world) GateResult {
		t.Helper()
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for _, reason := range []string{"sibling-fetch-failed", "pr-fetch-failed", "repo-unresolved", "keyword-scan-failed"} {
		w := newWorld(t)
		w.set("check-closing-keyword", "talos:closing-keyword-unverified pr=12 issue=9 reason="+reason)
		res := gate(w)
		if res.Verdict != VerdictWait || res.Reason != "closing-keyword-unverified" || len(res.Writes) != 0 {
			t.Errorf("%s: %s %q, writes %+v", reason, res.Verdict, res.Reason, res.Writes)
		}
		if w.count("pr-checks-required") != 0 {
			t.Errorf("%s: a later gate ran: %q", reason, w.calls)
		}
	}

	w := newWorld(t)
	marker := "talos:closing-keyword-unverified pr=12 issue=9 reason=siblings-capped"
	w.set("check-closing-keyword", marker)
	res := gate(w)
	var verbs []string
	commented := false
	for _, write := range res.Writes {
		verbs = append(verbs, write.Verb+" "+strings.Join(write.Args, " "))
		commented = commented || write.Verb == "comment-pr" && strings.Contains(string(write.Stdin), marker)
	}
	if res.Verdict != VerdictBlock || res.Reason != "siblings-capped" || !slices.Contains(verbs, "label-pr 12 --add pipeline:blocked") || !commented {
		t.Errorf("siblings-capped: %s %q, writes %q", res.Verdict, res.Reason, verbs)
	}

	w = newWorld(t)
	w.set("check-closing-keyword", "")
	if res := gate(w); res.Verdict != VerdictMerge {
		t.Errorf("a passing check: %s %q", res.Verdict, res.Reason)
	}
}

// test-design-built.sh AC2/AC3 (#1661): with the designer on, the landing of a
// PR whose issue has a `kind: flow` spec asks the adapter once for the
// `Built in PR #<pr> (<sha8>)` line, from the merge commit, with the spec's
// Design section (its Mermaid) as the comment's section; a spec with no
// `## Design` section gets no design comment.
func TestRetiredILandingAddsTheBuiltLineToAFlowDesign(t *testing.T) {
	const flow = "**PM spec:**\n\nGoal.\n\n- [ ] AC1 (test) works\n\n**Tests:**\n- `tests/test-x.sh`\n\n## Design\n\nkind: flow\n\n```mermaid\nflowchart LR\n  a --> b\n```\n"
	const plain = "**PM spec:**\n\nGoal.\n\n- [ ] AC1 (test) works\n\n**Tests:**\n- `tests/test-x.sh`\n"
	for _, tc := range []struct {
		name, spec string
		designed   bool
	}{{"a flow design", flow, true}, {"no Design section", plain, false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.config["roles.designer"] = true
			comments, err := json.Marshal(map[string]any{"comments": []map[string]any{{"author": map[string]string{"login": "bot"}, "body": tc.spec}}})
			if err != nil {
				t.Fatal(err)
			}
			w.set("read-comments", string(comments))
			var sections []string
			w.hooks["attach-design"] = func(args []string, _ []byte) {
				if len(args) == 6 && args[4] == "--section-file" {
					data, err := os.ReadFile(args[5])
					if err != nil {
						t.Errorf("the section file: %v", err)
					}
					sections = append(sections, string(data))
				}
			}
			if res := land(t, w); res.Outcome != OutcomeLanded || !res.Post.Complete {
				t.Fatalf("result %+v", res)
			}
			var asked []string
			for _, c := range w.calls {
				if strings.HasPrefix(c, "attach-design") {
					asked = append(asked, c)
				}
			}
			if !tc.designed {
				if len(asked) != 0 {
					t.Errorf("a spec with no Design section: %q", asked)
				}
				return
			}
			if len(asked) != 1 || !strings.HasPrefix(asked[0], "attach-design 9 --merged 12 "+mergeSHA[:8]+" --section-file ") {
				t.Fatalf("attach-design calls %q", asked)
			}
			if len(sections) != 1 || !strings.Contains(sections[0], "flowchart LR") || !strings.Contains(sections[0], "kind: flow") {
				t.Errorf("the section %q", sections)
			}
		})
	}
}

// test-design-built-providers.sh AC15/AC16 (#1661): a spec that says its kind
// as "kind: `flow`" or "**kind:** flow" gets the Built in PR line like
// "kind: flow"; a merge already recorded by a trusted issue-closed marker,
// finished by recovery, makes no design-comment call.
func TestRetiredILandingBuiltLineKindSpellingsAndRecordedMerge(t *testing.T) {
	spec := func(kind string) string {
		return "**PM spec:**\n\nGoal.\n\n- [ ] AC1 (test) works\n\n**Tests:**\n- `tests/test-x.sh`\n\n## Design\n\n" + kind + "\n\n```mermaid\nflowchart LR\n  a --> b\n```\n"
	}
	comments := func(bodies ...string) string {
		var list []map[string]any
		for _, b := range bodies {
			list = append(list, map[string]any{"author": map[string]string{"login": "bot"}, "body": b})
		}
		data, err := json.Marshal(map[string]any{"comments": list})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	designCalls := func(w *world) []string {
		var asked []string
		for _, c := range w.calls {
			if strings.HasPrefix(c, "attach-design") {
				asked = append(asked, c)
			}
		}
		return asked
	}
	for _, kind := range []string{"kind: `flow`", "**kind:** flow"} {
		w := newWorld(t)
		w.config["roles.designer"] = true
		w.set("read-comments", comments(spec(kind)))
		if res := land(t, w); res.Outcome != OutcomeLanded || !res.Post.Complete {
			t.Fatalf("%s: result %+v", kind, res)
		}
		if asked := designCalls(w); len(asked) != 1 || !strings.HasPrefix(asked[0], "attach-design 9 --merged 12 "+mergeSHA[:8]+" --section-file ") {
			t.Errorf("AC15 %s: attach-design calls %q", kind, asked)
		}
	}

	// AC16 through post-merge (Manual): the issue already holds the trusted
	// issue-closed marker, so the merge is recorded; a heal is the same.
	for _, heal := range []bool{false, true} {
		w, s, lock, req := manualWorld(t)
		w.config["roles.designer"] = true
		w.set("view-issue 9", `{"state":"closed","labels":[]}`)
		w.set("read-comments", comments(spec("kind: flow"), "closed\n<!-- talos:issue-closed pr=12 -->"))
		w.set("read-comments 9", comments(spec("kind: flow"), "closed\n<!-- talos:issue-closed pr=12 -->"))
		req.Heal = heal
		got, err := s.Manual(t.Context(), lock, req)
		if err != nil || !got.Recorded {
			t.Fatalf("AC16 heal=%t: %+v, %v; calls %v", heal, got, err, w.calls)
		}
		// One pr-merge-commit read is the merge proof; the design step would
		// read it a second time.
		if asked := designCalls(w); len(asked) != 0 || w.count("pr-merge-commit") > 1 {
			t.Errorf("AC16 heal=%t: a recorded merge made design calls %q (pr-merge-commit %d)", heal, asked, w.count("pr-merge-commit"))
		}
	}
	// Control: the same post-merge on a merge not yet recorded adds the line.
	w2, s, lock, req := manualWorld(t)
	w2.config["roles.designer"] = true
	w2.set("read-comments", comments(spec("kind: flow")))
	w2.set("read-comments 9", comments(spec("kind: flow")))
	if got, err := s.Manual(t.Context(), lock, req); err != nil || got.Recorded || len(designCalls(w2)) != 1 {
		t.Errorf("AC16 control: %+v, %v; design calls %q", got, err, designCalls(w2))
	}
}

// test-dev-checklist-831.sh AC6/AC7 (#831): with developer.checklist set, gate
// merge runs check-pr-body on the PR once; a body that lacks a section blocks
// with pr-body-checklist before CI, labels the PR blocked and the comment names
// what is missing; any other exit stops the gate, never merges. With the key
// unset or empty check-pr-body is not called.
func TestRetiredIMergeGateChecksThePRBody(t *testing.T) {
	missing := "check-pr-body: missing positive-control list\ncheck-pr-body: missing AC to test map"
	gate := func(key any, set bool, code int) (*world, GateResult, error) {
		t.Helper()
		w := newWorld(t)
		if set {
			w.config["developer.checklist"] = key
		}
		if code == 0 {
			w.set("check-pr-body", "")
		} else {
			w.fail("check-pr-body", code, "", missing)
		}
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		return w, res, err
	}
	w, res, err := gate("tasks/DEV-BRIEF-CHECKLIST.md", true, 1)
	written := ""
	for _, p := range res.Writes {
		written += p.Verb + " " + strings.Join(p.Args, " ") + "\n" + string(p.Stdin) + "\n"
	}
	if err != nil || res.Verdict != VerdictBlock || res.Reason != "pr-body-checklist" || w.count("pr-checks-required") != 0 ||
		!strings.Contains(written, "label-pr 12 --add pipeline:blocked") || !strings.Contains(written, "missing positive-control list") ||
		!strings.Contains(written, "missing AC to test map") {
		t.Errorf("AC6 a body that lacks a section: %s %q %v, writes %q, calls %q", res.Verdict, res.Reason, err, written, w.calls)
	}
	w, res, err = gate("tasks/DEV-BRIEF-CHECKLIST.md", true, 0)
	if err != nil || res.Verdict != VerdictMerge || w.count("check-pr-body 12") != 1 {
		t.Errorf("AC6 a body with both sections: %s %q %v, calls %q", res.Verdict, res.Reason, err, w.calls)
	}
	if _, res, err = gate("tasks/DEV-BRIEF-CHECKLIST.md", true, 2); err == nil || !strings.Contains(err.Error(), "unsupported-verb:check-pr-body") || res.Verdict == VerdictMerge {
		t.Errorf("AC6 any other exit: %s %v", res.Verdict, err)
	}
	for name, set := range map[string]bool{"unset": false, "empty": true} {
		if w, res, err = gate("", set, 1); err != nil || res.Verdict != VerdictMerge || w.count("check-pr-body") != 0 {
			t.Errorf("AC7 key %s: %s %q %v, calls %q", name, res.Verdict, res.Reason, err, w.calls)
		}
	}
}

// test-draft-stage-order.sh (b) (#332): the merge gate merges only a ready PR,
// pr-is-draft exit 1 with stdout exactly "ready"; any other answer to an exit
// 1 is unverified and stops the gate, never merges.
func TestRetiredIMergeGateNeedsExactlyReady(t *testing.T) {
	for _, out := range []string{"Ready", "ready now", "", "draft"} {
		w := newWorld(t)
		w.fail("pr-is-draft", 1, out, "")
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		var stopped *StopError
		if !errors.As(err, &stopped) || stopped.Reason != "draft-unverified" || res.Verdict == VerdictMerge {
			t.Errorf("exit 1 with %q: %s %v", out, res.Verdict, err)
		}
	}
}

// test-landing-recovery.sh (close, notice and header steps): a failed close
// keeps the landing pending with close-failed, and neither the board nor a
// merged notice goes out before it succeeds. On the retry a failed notice is a
// warning only: the landing is recovered, the closing comment is not repeated
// and the issue-closed event goes out once. With comments.header empty no
// closing comment is needed at all, and the issue is closed once.
func TestRetiredILandingCloseNoticeAndHeader(t *testing.T) {
	w := newWorld(t)
	w.fail("close-issue", 1, "", "boom")
	res := land(t, w)
	if res.Outcome != OutcomeIncomplete || !hasReason(res.Post.Warnings, "close-failed") {
		t.Fatalf("failed close: %+v, post %+v", res, res.Post)
	}
	if len(w.board) != 0 || slices.ContainsFunc(w.due, func(d Due) bool { return d.Kind == DueMergedNotice }) {
		t.Fatalf("board %q or merged notice %+v before the close", w.board, w.due)
	}
	delete(w.answers, "close-issue")
	s := w.service()
	s.opt.OnDue = func(_ context.Context, d Due) error {
		w.due = append(w.due, d)
		return errors.New("notify down")
	}
	got, err := s.Recover(context.Background(), 9, false)
	if err != nil || got.State != RecoveryDone || got.Post == nil || !hasReason(got.Post.Warnings, "notify-failed") {
		t.Fatalf("retry with a failed notice: %+v %v", got, err)
	}
	if w.recordText() != "" || w.count("comment-issue 9") != 1 || w.count("merge-pr") != 1 {
		t.Fatalf("record %q, calls %q", w.recordText(), w.calls)
	}
	closed := 0
	for _, d := range w.due {
		if d.Kind == DueClosedEvent && d.Issue == 9 {
			closed++
		}
	}
	if closed != 1 {
		t.Errorf("issue-closed event went out %d times, want 1: %+v", closed, w.due)
	}

	w = newWorld(t)
	w.config["comments.header"] = ""
	if res := land(t, w); res.Outcome != OutcomeLanded {
		t.Fatalf("empty header: %+v, post %+v", res, res.Post)
	}
	if w.count("comment-issue") != 0 || w.count("close-issue 9") != 1 {
		t.Errorf("empty header calls %q", w.calls)
	}
}

// test-merge-gate-current-base.sh (#1060): with merge.queue off, a PR that is
// only behind its base is synced before any merge verdict and the gate waits
// (AC1), even with merge.auto_sync false (AC3), and a sync answers base-synced;
// merge.queue talos ignores the key (AC4); merge.require_current_base false
// merges a behind PR as before (AC5).
func TestRetiredIMergeGateSyncsABehindPR(t *testing.T) {
	gate := func(change func(w *world)) GateResult {
		t.Helper()
		w := newWorld(t)
		w.fail("pr-behind", 1, "behind", "")
		change(w)
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	synced := func(res GateResult) bool {
		return res.Verdict == VerdictWait && len(res.Writes) == 1 && res.Writes[0].Kind == WriteSync
	}
	res := gate(func(*world) {})
	if !synced(res) {
		t.Fatalf("AC1 a behind PR: %s %q, writes %+v", res.Verdict, res.Reason, res.Writes)
	}
	if v, why := res.After([]WriteResult{{Write: res.Writes[0]}}); v != VerdictWait || why != "base-synced" {
		t.Errorf("AC1 after the sync: %s %q", v, why)
	}
	if res := gate(func(w *world) { w.config["merge.auto_sync"] = false }); !synced(res) {
		t.Errorf("AC3 auto_sync false: %s %q, writes %+v", res.Verdict, res.Reason, res.Writes)
	}
	if res := gate(func(w *world) { w.config["merge.queue"] = "talos" }); res.Verdict != VerdictEnqueue {
		t.Errorf("AC4 merge.queue talos: %s %q", res.Verdict, res.Reason)
	}
	if res := gate(func(w *world) { w.config["merge.require_current_base"] = false }); res.Verdict != VerdictMerge {
		t.Errorf("AC5 require_current_base false: %s %q", res.Verdict, res.Reason)
	}
}

// test-merge-queue-932.sh AC1, AC10, AC11: under merge.queue github a passing PR
// is enqueued, never merged; unset or off merges; merge.auto false hands off
// before the queue step.
func TestRetiredIGitHubQueueGate(t *testing.T) {
	for _, c := range []struct {
		queue string
		auto  bool
		want  Verdict
	}{
		{"github", true, VerdictEnqueue}, {"", true, VerdictMerge}, {"off", true, VerdictMerge}, {"github", false, VerdictHandoff},
	} {
		w := newWorld(t)
		if c.queue != "" {
			w.config["merge.queue"] = c.queue
		}
		if !c.auto {
			w.config["merge.auto"] = false
		}
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if err != nil || res.Verdict != c.want || w.count("merge-pr") != 0 || w.count("enqueue-pr") != 0 {
			t.Errorf("queue %q auto %v: %s %q, %v", c.queue, c.auto, res.Verdict, res.Reason, err)
		}
	}
}

// test-merge-queue-approved-head.sh AC1, AC2: under merge.queue github or native
// the head enqueued is the one read before the approval check; a head read that
// fails or is not 40 hex stops with head-unresolved and queues nothing.
func TestRetiredIQueueEnqueuesTheApprovedHead(t *testing.T) {
	for _, mode := range [][2]string{{"github", "github"}, {"native", "gitlab"}} {
		w := newWorld(t)
		w.config["merge.queue"], w.config["vcs.provider"] = mode[0], mode[1]
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if err != nil || res.Verdict != VerdictEnqueue || res.Head != headSHA {
			t.Errorf("%s: %s %q head %q, %v", mode[0], res.Verdict, res.Reason, res.Head, err)
		}
		head, approval := -1, -1
		for i, c := range w.calls {
			if c == "pr-head 12" && head < 0 {
				head = i
			}
			if strings.HasPrefix(c, "check-approval-sha 12") && approval < 0 {
				approval = i
			}
		}
		if head < 0 || approval < 0 || head > approval {
			t.Errorf("%s: pr-head at %d, check-approval-sha at %d: %v", mode[0], head, approval, w.calls)
		}
	}
	for name, change := range map[string]func(*world){
		"read fails": func(w *world) { w.fail("pr-head", 1, "", "boom") },
		"not 40 hex": func(w *world) { w.set("pr-head", "abc123") },
	} {
		w := newWorld(t)
		w.config["merge.queue"] = "github"
		change(w)
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if (err == nil && res.Reason != "head-unresolved") || res.Verdict == VerdictEnqueue || res.Verdict == VerdictMerge ||
			w.count("enqueue-pr") != 0 || w.count("merge-pr") != 0 {
			t.Errorf("%s: %s %q, %v", name, res.Verdict, res.Reason, err)
		}
		if err != nil && !strings.Contains(err.Error(), "head-unresolved") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// test-merge-queue-930.sh AC1, AC2: post-merge syncs the sibling PRs without the
// queue, and under merge.queue talos it neither lists nor syncs them.
func TestRetiredIQueueSkipsTheSiblingSweep(t *testing.T) {
	const siblings = `[{"number":14,"headRefName":"feat/issue-4-x","baseRefName":"main","labels":[],"isCrossRepository":false},
		{"number":12,"headRefName":"fix/issue-9-y","baseRefName":"main","labels":[],"isCrossRepository":false}]`
	w := newWorld(t)
	w.set("list-prs", siblings)
	if res := land(t, w); len(res.Post.Siblings) != 1 || res.Post.Siblings[0].PR != 14 {
		t.Errorf("AC1 without the queue: siblings %v", res.Post.Siblings)
	}
	w = newWorld(t)
	w.config["merge.queue"] = "talos"
	w.set("list-prs", siblings)
	w.tree = treeSHA
	g := grant()
	g.BaseSHA, g.Tree = baseSHA, treeSHA
	res, err := w.service().Land(context.Background(), authorize(t, g), 0, false)
	if err != nil || res.Outcome != OutcomeLanded || res.Post == nil {
		t.Fatalf("a queued landing: %+v, %v", res, err)
	}
	if len(res.Post.Siblings) != 0 || len(w.synced) != 0 || w.count("list-prs") != 0 {
		t.Errorf("AC2 under the queue: siblings %v, synced %v, %d list-prs", res.Post.Siblings, w.synced, w.count("list-prs"))
	}
	// test-merge-queue-932.sh AC12: the same under merge.queue github.
	// Under merge.queue github the provider lands the PR and post-merge runs by
	// hand; it lists siblings without the queue and not with it.
	for queue, want := range map[string]int{"off": 1, "github": 0} {
		mw, s, lock, req := manualWorld(t)
		mw.config["merge.queue"] = queue
		mw.set("list-prs", siblings)
		got, err := s.Manual(t.Context(), lock, req)
		if err != nil || mw.count("list-prs") != want || len(mw.synced) != 0 && want == 0 {
			t.Errorf("932 AC12 post-merge under merge.queue %s: %d list-prs (want %d), synced %v, %+v, %v", queue, mw.count("list-prs"), want, mw.synced, got.Post, err)
		}
	}
}
