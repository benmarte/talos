package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

// docsApprovalFixture builds a checkout whose PR has had a docs approval at
// h1, and moves the head to a second commit that touches `touch`.
func docsApprovalFixture(t *testing.T, touch string) (e *Engine, h1, h2 string, reads routeReplies) {
	t.Helper()
	dir, _, git := processCheckout(t)
	engineFile(t, dir, "docs/a.md", "one\n")
	engineFile(t, dir, "src/file", "one\n")
	git("add", "docs", "src")
	git("commit", "-qm", "checked by docs")
	h1 = git("rev-parse", "HEAD")
	engineFile(t, dir, touch, "two\n")
	git("add", touch)
	git("commit", "-qm", "moved")
	h2 = git("rev-parse", "HEAD")
	e = openEngine(t, dir, `{"docs":{"paths":["docs/*.md"]},"markers":{"verify_authors":false}}`, nil, "TMPDIR="+t.TempDir())
	reads = routeReplies{
		"pr-head 11": h2, "pr-files 11": "docs/a.md\nsrc/file\n",
		"view-pr 11":       `{"labels":[{"name":"docs:done"}],"headRefOid":"` + h2 + `"}`,
		"read-comments 11": `{"comments":[{"body":"<!-- talos:approval sha=` + h1 + ` role=docs -->"}]}`,
	}
	return
}

// AC6: a docs approval stamped at h1 is not carried to h2 by the gate. It is
// carried only through a delta that docs itself computed, so a head docs did
// not check is either restamped with the delta or stamped as unchanged, and
// every unreadable or unbound input falls back to the full docs stage.
func TestWait1738DocsApprovalNeverCoversUncheckedHead(t *testing.T) {
	for _, tc := range []struct {
		name, touch, reason string
		skip, restamp       bool
		edit                func(r routeReplies, h1, h2 string)
	}{
		{name: "head moved, no docs path touched", touch: "src/file", reason: "no-docs-delta", skip: true},
		{name: "head moved, docs path touched", touch: "docs/a.md", reason: "docs-delta", restamp: true},
		{name: "head moved again after the read", touch: "src/file", reason: "docs-paths", edit: func(r routeReplies, h1, h2 string) {
			r["view-pr 11"] = `{"labels":[{"name":"docs:done"}],"headRefOid":"` + strings.Repeat("c", 40) + `"}`
		}},
		{name: "label no longer on the PR", touch: "src/file", reason: "docs-paths", edit: func(r routeReplies, h1, h2 string) {
			r["view-pr 11"] = `{"labels":[],"headRefOid":"` + h2 + `"}`
		}},
		{name: "approval is another role's", touch: "src/file", reason: "docs-paths", edit: func(r routeReplies, h1, h2 string) {
			r["read-comments 11"] = `{"comments":[{"body":"<!-- talos:approval sha=` + h1 + ` role=reviewer -->"}]}`
		}},
		{name: "approved commit is unknown here", touch: "src/file", reason: "docs-paths", edit: func(r routeReplies, h1, h2 string) {
			r["read-comments 11"] = `{"comments":[{"body":"<!-- talos:approval sha=` + strings.Repeat("d", 40) + ` role=docs -->"}]}`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, h1, h2, reads := docsApprovalFixture(t, tc.touch)
			if tc.edit != nil {
				tc.edit(reads, h1, h2)
			}
			nextGate(t, e, reads)
			req := &prompt.Request{PR: 11, Issue: 7, Role: "docs"}
			d := e.docsDecision(t.Context(), req, h2)
			if d.reason != tc.reason || d.stop != "" || (d.summary != "") != tc.skip || (req.Shape == prompt.Restamp) != tc.restamp {
				t.Fatalf("decision %+v shape=%q", d, req.Shape)
			}
			if tc.restamp && !strings.HasPrefix(string(req.RestampInputs), "approved_sha="+h1+"\nhead_sha="+h2+"\n") {
				t.Fatalf("restamp not bound to both heads: %q", req.RestampInputs)
			}
			if !tc.skip && !tc.restamp && len(req.DocsPaths) == 0 {
				t.Fatal("a full docs stage was not given its paths")
			}
		})
	}
}

// #1735: the refusal lives only in the PR thread, so a fresh engine (a restart)
// reads it again, and a later approval settles it for the next docs prompt.
func TestWait1738DocsRefusalSurvivesRestartUntilApproved(t *testing.T) {
	const refusal = "**Docs re-stamp refused**\n\n\"the table is wrong\"\n<!-- talos:docs-refusal -->"
	h := strings.Repeat("a", 40)
	stamp := "ok\n<!-- talos:approval sha=" + h + " role=docs -->"
	body := func(texts ...string) string {
		var rows []map[string]string
		for _, s := range texts {
			rows = append(rows, map[string]string{"body": s})
		}
		b, _ := json.Marshal(map[string]any{"comments": rows})
		return string(b)
	}
	for _, tc := range []struct {
		name, thread, reason string
	}{
		{"refused", body(refusal), "docs-refusal"},
		{"refused after an old stamp", body(stamp, refusal), "docs-refusal"},
		{"approved after the refusal", body(refusal, stamp), "fetch-failed"},
	} {
		for restart := 0; restart < 2; restart++ { // a new engine each time: nothing in memory
			e := sweepEngine(t, `{"markers":{"verify_authors":false}}`, routeReplies{"read-comments 11": tc.thread})
			if got := docsAnswer(t, e, 0); got != "docs=dispatch reason="+tc.reason+"\n" {
				t.Fatalf("%s restart=%d: %q", tc.name, restart, got)
			}
		}
	}
}

// AC5/AC6: a review batch cut short is written before the exit; after the
// wait it is read against the head, the issue and the labels as they are now.
// A moved head, a closed issue or a block noticed in the wait discards the
// record and routes again, without a dispatch; a stop keeps it.
func TestWait1738BatchIsKeptThroughStopAndRereadAfterWait(t *testing.T) {
	h1, h2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name  string
		state func(*waitState)
		stop  bool
	}{
		{name: "head moved", state: func(s *waitState) { s.head = h2 }},
		{name: "issue closed", state: func(s *waitState) { s.state = "closed" }},
		{name: "issue blocked", state: func(s *waitState) { s.labels = `"pipeline:blocked"` }},
		{name: "PR blocked", state: func(s *waitState) { s.prLabels = "pipeline:blocked\n" }},
		{name: "stop requested while queued", state: func(s *waitState) { s.head = h2 }, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := retryFixture(7)
			f.e = executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
			var err error
			if f.leases, err = f.e.LeaseStore(); err != nil {
				t.Fatal(err)
			}
			if _, err := f.leases.Acquire(t.Context(), 7, nil); err != nil {
				t.Fatal(err)
			}
			f.leased = 7
			s := &waitState{state: "open", labels: "", prLabels: "", head: h1}
			nextGate(t, f.e, s.client(t))
			run := bookkeeping.StageRun{Role: "security", Issue: 7, PR: 12, Head: h1}
			round := &bookkeeping.Round{Issue: 7, PR: 12, Stage: "reviewer", Head: h1,
				Batch: []string{"security", "adversarial"}, Summary: []byte("reviewer findings\n1. retained finding")}
			if st := f.saveBatch(t.Context(), &run, round); st.Kind != "" {
				t.Fatalf("batch not saved: %+v", st)
			}
			path := filepath.Join(filepath.Dir(f.leases.Path()), "talos", "provider-batch.7")
			data, err := os.ReadFile(path)
			var saved savedBatch
			if err != nil || json.Unmarshal(data, &saved) != nil || saved.Left != "security adversarial" || saved.First != "reviewer" ||
				saved.Head != h1 || !strings.Contains(saved.Summary, "retained finding") {
				t.Fatalf("saved record lost the batch: %s %v", data, err)
			}
			if _, err := saved.round(7); err != nil {
				t.Fatalf("saved record does not restore: %v", err)
			}
			tc.state(s) // the wait changes the world
			ctx := t.Context()
			if tc.stop {
				var cancel context.CancelCauseFunc
				ctx, cancel = context.WithCancelCause(ctx)
				cancel(context.Canceled)
			}
			w, st := f.resumeBatch(ctx, 7, path)
			_, statErr := os.Stat(path)
			if tc.stop {
				if st.Kind != bookkeeping.StepStop || statErr != nil {
					t.Fatalf("stop lost the batch or went on: %+v %v", st, statErr)
				}
				return
			}
			if w != nil || st.Kind != "" || !os.IsNotExist(statErr) || !f.retry.observed {
				t.Fatalf("stale batch was used or kept: wait=%v step=%+v stat=%v observed=%v", w, st, statErr, f.retry.observed)
			}
		})
	}
}

type waitState struct{ state, labels, prLabels, head string }

func (s *waitState) client(t *testing.T) review.Client {
	return nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb + " " + strings.Join(args, " ") {
		case "view-issue 7":
			return []byte(`{"number":7,"state":"` + s.state + `","labels":[` + s.labels + `]}`), nil
		case "view-issue 7 --spec":
			return []byte(`{"number":7,"body":"pinned spec","comments":[]}`), nil
		case "pr-state 12 --labels":
			return []byte("open\n" + s.prLabels), nil
		case "pr-head 12":
			return []byte(s.head), nil
		}
		t.Fatalf("unexpected read or write %s %q", verb, args)
		return nil, nil
	})
}

// #1691: after a stage hangs once, the retry happens only if the world the
// stage started in is still there. The second hang is not retried; that
// branch (executeStage's timedOut flag) needs a real runner and is not
// reachable with these fakes.
func TestWait1738HangRetryRereadsHeadIssueAndLabels(t *testing.T) {
	h1, h2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name  string
		state func(*waitState)
		kind  bookkeeping.Kind
		line  string
		again bool
	}{
		{name: "unchanged: retry once", state: func(*waitState) {}},
		{name: "head moved: route again", state: func(s *waitState) { s.head = h2 }, kind: bookkeeping.StepNext, again: true},
		{name: "issue closed", state: func(s *waitState) { s.state = "closed" }, kind: bookkeeping.StepStop, line: "reason=issue-closed issue=7"},
		{name: "issue blocked", state: func(s *waitState) { s.labels = `"pipeline:blocked"` }, kind: bookkeeping.StepStop, line: "reason=blocked issue=7 pr=12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := retryFixture(7)
			f.e = executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
			var err error
			if f.leases, err = f.e.LeaseStore(); err != nil {
				t.Fatal(err)
			}
			if _, err := f.leases.Acquire(t.Context(), 7, nil); err != nil {
				t.Fatal(err)
			}
			f.leased = 7
			s := &waitState{state: "open", head: h1}
			nextGate(t, f.e, s.client(t))
			tc.state(s)
			run := bookkeeping.StageRun{Role: "qa", Issue: 7, PR: 12, Head: h1}
			st := f.resumeInterrupted(t.Context(), &run, &Execution{}, false)
			if st.Kind != tc.kind || tc.line != "" && st.Line != tc.line || f.retry.again != tc.again {
				t.Fatalf("step %+v again=%v", st, f.retry.again)
			}
		})
	}
}

type docsBranch struct{ name string }

func (d docsBranch) PRHeadBranch(context.Context, int) (string, error) { return d.name, nil }
func (d docsBranch) OpenPRHeads(context.Context) ([]string, error)     { return []string{d.name}, nil }
func (d docsBranch) MergedPRs(context.Context, int) ([]lanes.PullRequest, error) {
	return nil, nil
}

// AC6: a docs restamp is allowed to follow only a worktree whose own HEAD is
// the head the decision was made for (docs.go "head-moved"). The PR branch
// is published to a local bare origin and carries commit hp; the stage is
// asked about hp (goes on, no step) and about another head (fails, and the
// worktree is not handed to the prompt).
func TestWait1738DocsRestampNeedsWorktreeAtTheDecidedHead(t *testing.T) {
	dir, env, git := processCheckout(t)
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", "../origin.git")
	git("remote", "add", "origin", filepath.Join(filepath.Dir(dir), "origin.git"))
	git("push", "-q", "origin", "main")
	git("checkout", "-q", "-b", "fix/issue-7-docs")
	engineFile(t, dir, "docs/a.md", "one\n")
	git("add", "docs")
	git("commit", "-qm", "branch work")
	hp := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "fix/issue-7-docs")
	git("checkout", "-q", "main")
	git("branch", "-D", "fix/issue-7-docs")
	e := sealedFixture(t, dir, env, git, `{"runner":"custom","runner_cmd":"/bin/cat"}`, `,"roles":{"docs_mode":"always"}`)
	var err error
	if e.Lanes, err = lanes.Open(t.Context(), e.Dir, lanes.Options{Env: e.Env, BaseBranch: e.Base, Provider: docsBranch{"fix/issue-7-docs"}}); err != nil {
		t.Fatal(err)
	}
	f, _ := retryFixture(7)
	f.e = e
	for _, tc := range []struct {
		name, head string
		fail       bool
	}{
		{"head the worktree is at", hp, false},
		{"another head", strings.Repeat("e", 40), true},
	} {
		req := &prompt.Request{PR: 11, Issue: 7, Role: "docs", Shape: prompt.Restamp}
		st := f.docs(t.Context(), req, tc.head)
		if tc.fail && (st.Kind != bookkeeping.StepFail || st.Failure != "head-moved" || req.Worktree != "") {
			t.Fatalf("%s: went on at a head the worktree is not at: %+v worktree=%q", tc.name, st, req.Worktree)
		}
		if !tc.fail && (st.Kind != "" || req.Worktree == "") {
			t.Fatalf("%s: %+v worktree=%q", tc.name, st, req.Worktree)
		}
	}
}

// AC6: the dispatch reads the PR head itself, after routing and after any
// wait, and hands that head to the docs gate. A stage that was routed when the
// PR was at h1 and dispatched when it is at h3 decides and stamps at h3: the
// pr-head read comes before the docs decision's reads, and the marker is at h3.
func TestWait1738DispatchReadsTheHeadAfterTheWaitForDocs(t *testing.T) {
	h1, h3 := strings.Repeat("a", 40), strings.Repeat("c", 40)
	f, calls := docsGateFixture(t, routeReplies{
		"view-issue 7": `{"number":7,"state":"open","labels":[]}`, "pr-state 11": "open\n",
		"pr-head 11": h3, "pr-head-ref 11": "main", "pr-files 11": "src/file\n", "read-comments 11": `{"comments":[]}`,
		"diff-pr 11 --git": "diff --git a/src/file b/src/file\n",
	})
	var err error
	if f.keeper, err = f.e.Bookkeeper(t.Context(), f.leases); err != nil {
		t.Fatal(err)
	}
	f.runStage(t.Context(), prompt.Request{Role: "docs", Issue: 7, PR: 11}, nil)
	head, files, marker := -1, -1, ""
	for i, c := range *calls {
		switch {
		case strings.HasPrefix(c, "pr-head 11") && head < 0:
			head = i
		case strings.HasPrefix(c, "pr-files 11") && files < 0:
			files = i
		case strings.HasPrefix(c, "comment-pr 11"):
			marker = c
		}
	}
	if head < 0 || files < 0 || head > files || !strings.Contains(marker, "sha="+h3) || strings.Contains(marker, h1) {
		t.Fatalf("head not read fresh before the docs decision: head=%d files=%d marker=%q calls=%q", head, files, marker, *calls)
	}
}

// docsGateFixture is a foreground with a lease on issue 7 and a gate whose
// reads come from `reads` (a miss is an exit-4 read) and whose every call is
// recorded in order.
func docsGateFixture(t *testing.T, reads routeReplies) (*foreground, *[]string) {
	t.Helper()
	f, _ := retryFixture(7)
	f.e = executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, `,"docs":{"paths":["docs/*.md"]},"markers":{"verify_authors":false}`)
	var err error
	if f.leases, err = f.e.LeaseStore(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.leases.Acquire(t.Context(), 7, nil); err != nil {
		t.Fatal(err)
	}
	f.leased = 7
	var calls []string
	gate, err := review.NewGate(review.Options{Config: f.e.Config.Get,
		DocsPushed: func(context.Context, string, string) error { return nil }, // the git side is not under test
		Client: nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
			calls = append(calls, strings.TrimSpace(verb+" "+strings.Join(args, " ")+" "+string(body)))
			return reads.Do(t.Context(), verb, args, body)
		})})
	if err != nil {
		t.Fatal(err)
	}
	f.e.Gate = gate
	return f, &calls
}

func docsWrites(calls []string) (writes []string) {
	for _, c := range calls {
		if strings.HasPrefix(c, "comment-pr") || strings.HasPrefix(c, "label-pr") {
			writes = append(writes, c)
		}
	}
	return
}

// AC6: the no-docs-paths skip is authorised for the head the caller supplied
// only. When the PR head is no longer that head at the moment of the stamp,
// the stamp is refused (stamp-failed) and neither a marker nor a label is
// written, so no approval is bound to a head docs did not check.
func TestWait1738DocsSkipStampRefusedWhenHeadMovesBeforeStamp(t *testing.T) {
	h2, h3 := strings.Repeat("b", 40), strings.Repeat("c", 40)
	f, calls := docsGateFixture(t, routeReplies{
		"pr-files 11": "src/file\n", "pr-head 11": h3, "pr-head-ref 11": "main", "read-comments 11": `{"comments":[]}`,
	})
	req := &prompt.Request{PR: 11, Issue: 7, Role: "docs"}
	st := f.docsGate(t.Context(), req, h2)
	if st.Kind != bookkeeping.StepStop || st.Line != "reason=stamp-failed" || len(docsWrites(*calls)) != 0 {
		t.Fatalf("moved head was stamped or not refused: %+v calls=%q", st, *calls)
	}
}

// With an unmoved head the no-docs-paths skip posts one marker naming exactly
// that head, even though an older docs approval at h1 exists on the PR.
func TestWait1738DocsSkipStampIsBoundToTheCurrentHead(t *testing.T) {
	h1, h2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f, calls := docsGateFixture(t, routeReplies{
		"pr-files 11": "src/file\n", "pr-head 11": h2, "pr-head-ref 11": "main",
		"read-comments 11": `{"comments":[{"body":"<!-- talos:approval sha=` + h1 + ` role=docs -->"}]}`,
	})
	req := &prompt.Request{PR: 11, Issue: 7, Role: "docs"}
	d := f.e.docsDecision(t.Context(), req, h2)
	if d.reason != "no-docs-paths" || d.summary == "" {
		t.Fatalf("decision %+v", d)
	}
	f.docsGate(t.Context(), req, h2) // later reads are unscripted; only the writes matter here
	var posted []string
	for _, c := range *calls {
		if strings.HasPrefix(c, "comment-pr") {
			posted = append(posted, c)
		}
	}
	if len(posted) != 1 || !strings.Contains(posted[0], h2) || strings.Contains(posted[0], h1) {
		t.Fatalf("want one marker comment at h2, calls=%q", *calls)
	}
}
