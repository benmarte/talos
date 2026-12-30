package landing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	headSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	movedSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mergeSHA = "cccccccccccccccccccccccccccccccccccccccc"
	treeSHA  = "dddddddddddddddddddddddddddddddddddddddd"
	baseSHA  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	// deadPID is above every pid Linux and macOS give out.
	deadPID = 2147483646
)

type exitError struct {
	code int
	text string
}

func (e *exitError) Error() string { return e.text }
func (e *exitError) ExitCode() int { return e.code }

type answer struct {
	out  string
	code int
	text string
}

// world is one provider, clone and checkout in memory. Answers are looked up as
// "<verb> <first argument>", then "<verb>"; hooks run before the lookup.
type world struct {
	t       *testing.T
	common  string
	config  map[string]any
	answers map[string]answer
	hooks   map[string]func(args []string, stdin []byte)
	calls   []string
	bodies  []string
	sleeps  []time.Duration
	onSleep func(Pause)
	due     []Due

	origin    string
	onBase    bool
	tree      string
	mergeTree string
	tip       string

	missing  []string
	board    []string
	boardErr error
	rmErr    error
	removed  []int
	checkout CheckoutState
	synced   []int
	syncErr  error
	snapshot Snapshot
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t: t, common: t.TempDir(), config: map[string]any{"base_branch": "main"},
		answers: map[string]answer{}, hooks: map[string]func([]string, []byte){},
		origin: "https://example.test/acme/widget.git", onBase: true, tree: treeSHA, mergeTree: treeSHA, tip: baseSHA,
		checkout: CheckoutKept,
	}
	w.set("view-pr", `{"number":12,"baseRefName":"main","headRefOid":"`+headSHA+`","labels":[{"name":"qa:pass"}]}`)
	w.set("view-issue", `{"state":"open","labels":[{"name":"pipeline:review"}]}`)
	w.set("pr-state", "open\nqa:pass")
	w.set("pr-head", headSHA)
	w.fail("pr-is-draft", 1, "ready", "")
	w.set("list-issues", `[{"number":9,"labels":[]},{"number":10,"labels":[]}]`)
	w.set("pr-closes-issue", "closes")
	w.set("read-comments", `{"comments":[]}`)
	w.set("current-user", "bot")
	w.set("list-prs", "[]")
	w.set("pr-merge-commit", mergeSHA)
	w.hooks["merge-pr"] = func([]string, []byte) { w.set("pr-state", "merged") }
	return w
}

func (w *world) set(key, out string) { w.answers[key] = answer{out: out} }

func (w *world) fail(key string, code int, out, text string) {
	w.answers[key] = answer{out: out, code: code, text: text}
}

func (w *world) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if verb == "auto-merge-allowed" {
		w.t.Errorf("the repository's auto-merge setting is no veto, yet %s was called", verb)
	}
	w.calls = append(w.calls, strings.TrimSpace(verb+" "+strings.Join(args, " ")))
	if len(stdin) > 0 {
		w.bodies = append(w.bodies, string(stdin))
	}
	if s, ok := SnapshotFrom(ctx); ok {
		w.snapshot = s
	}
	if hook := w.hooks[verb]; hook != nil {
		hook(args, stdin)
	}
	a, ok := w.answers[verb]
	if len(args) > 0 {
		if own, found := w.answers[verb+" "+args[0]]; found {
			a, ok = own, true
		}
	}
	if !ok || a.code == 0 {
		return []byte(a.out + "\n"), nil
	}
	return []byte(a.out + "\n"), &exitError{a.code, a.text}
}

func (w *world) CommonDir(context.Context) (string, error)         { return w.common, nil }
func (w *world) OriginURL(context.Context) (string, error)         { return w.origin, nil }
func (w *world) OriginHead(context.Context) (string, error)        { return "", nil }
func (w *world) RemoteTip(context.Context, string) (string, error) { return w.tip, nil }
func (w *world) FetchBase(context.Context, string) error           { return nil }
func (w *world) Tree(context.Context, string) (string, error)      { return w.tree, nil }

func (w *world) OnBase(context.Context, string, string) (bool, error) { return w.onBase, nil }

func (w *world) MergeTree(_ context.Context, _, head string) (string, error) {
	if head != headSHA {
		w.t.Errorf("merge tree asked for %s, not the recorded head", head)
	}
	return w.mergeTree, nil
}

func (w *world) Missing(context.Context, int, string, []string, []string) ([]string, error) {
	return w.missing, nil
}

func (w *world) ToBase(_ context.Context, issue int, head string) Checkout {
	w.calls = append(w.calls, fmt.Sprintf("to-base %d %s", issue, head[:4]))
	return Checkout{State: w.checkout}
}

func (w *world) RemoveWorktrees(_ context.Context, issue int) ([]string, error) {
	w.removed = append(w.removed, issue)
	return nil, w.rmErr
}

func (w *world) MoveBoard(_ context.Context, issue int, status string) error {
	w.board = append(w.board, strconv.Itoa(issue)+" "+status)
	if hook := w.hooks["move-board"]; hook != nil {
		hook([]string{strconv.Itoa(issue), status}, nil)
	}
	return w.boardErr
}

func (w *world) SyncBase(_ context.Context, pr int) error {
	w.synced = append(w.synced, pr)
	return w.syncErr
}

func (w *world) service() *Service {
	w.t.Helper()
	s, err := New(Options{
		Client: w, Git: w, Workspace: w, Approvals: w, Root: w.common,
		Config: func(key string) (any, bool) { v, ok := w.config[key]; return v, ok },
		Sleep: func(ctx context.Context, p Pause) error {
			w.sleeps = append(w.sleeps, p.Duration)
			if w.onSleep != nil {
				w.onSleep(p)
			}
			return ctx.Err()
		},
		OnDue: func(_ context.Context, d Due) error { w.due = append(w.due, d); return nil },
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

func (w *world) count(prefix string) int {
	n := 0
	for _, c := range w.calls {
		if c == prefix || strings.HasPrefix(c, prefix+" ") {
			n++
		}
	}
	return n
}

func (w *world) at(call string) int {
	for i, c := range w.calls {
		if c == call || strings.HasPrefix(c, call+" ") {
			return i
		}
	}
	w.t.Fatalf("no call %q in %q", call, w.calls)
	return -1
}

func (w *world) record() string { return filepath.Join(w.common, "talos", "landing-main") }

func (w *world) recordText() string {
	b, err := os.ReadFile(w.record())
	if err != nil {
		return ""
	}
	return string(b)
}

func (w *world) lockDir() string { return filepath.Join(w.common, "talos-queue-main.lock.d") }

func (w *world) hold(token string) {
	w.t.Helper()
	if err := os.MkdirAll(w.lockDir(), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if token != "" {
		if err := os.WriteFile(filepath.Join(w.lockDir(), "pid"), []byte(token+"\n"), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
}

// pending writes a record as the shell version does, for this world's scope.
func (w *world) pending(issues, steps string) string {
	w.t.Helper()
	scope, err := w.service().scope(context.Background(), "main")
	if err != nil {
		w.t.Fatal(err)
	}
	line := fmt.Sprintf("%s 12 9 %s - - %s %d %s\n", scope, headSHA, issues, deadPID, steps)
	if err := os.MkdirAll(filepath.Dir(w.record()), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(w.record(), []byte(line), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return line
}

func grant() Grant {
	return Grant{
		Verdict: VerdictMerge, PR: 12, Issue: 9, Head: headSHA, Base: "main",
		PRLabels: []string{"qa:pass"}, IssueLabels: []string{"pipeline:review"}, CIRuns: "3",
	}
}

func authorize(t *testing.T, g Grant) Authorization {
	t.Helper()
	a, err := Authorize(g)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func land(t *testing.T, w *world) Result {
	t.Helper()
	res, err := w.service().Land(context.Background(), authorize(t, grant()), 0, false)
	if err != nil {
		t.Fatalf("land: %v", err)
	}
	return res
}

func recoverLanding(t *testing.T, w *world, target int) Recovery {
	t.Helper()
	res, err := w.service().Recover(context.Background(), target, false)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	return res
}

func hasReason(ws []Warning, reason string) bool {
	for _, w := range ws {
		if w.Reason == reason {
			return true
		}
	}
	return false
}

func TestLandMergesOnceAndFinishes(t *testing.T) {
	w := newWorld(t)
	var during string
	merge := w.hooks["merge-pr"]
	w.hooks["merge-pr"] = func(a []string, b []byte) { during = w.recordText(); merge(a, b) }
	res := land(t, w)
	if res.Outcome != OutcomeLanded || !res.Merged || res.Pending || !res.Post.Complete {
		t.Fatalf("result %+v, post %+v", res, res.Post)
	}
	if n := w.count("merge-pr"); n != 1 || w.count("merge-pr 12 --sha "+headSHA) != 1 {
		t.Fatalf("merge-pr was sent %d times: %q", n, w.calls)
	}
	want := fmt.Sprintf(" 12 9 %s - 3 9 %d -\n", headSHA, os.Getpid())
	if len(during) != 40+len(want) || !strings.HasSuffix(during, want) {
		t.Fatalf("the record during the merge was %q", during)
	}
	if w.recordText() != "" || !absent(w.lockDir()) {
		t.Fatal("the record or the base lock was left behind")
	}
	if w.at("comment-issue 9 --body-file - --allow-closed") > w.at("close-issue 9 --no-comment") {
		t.Fatal("the issue was closed before its comment")
	}
	if len(w.bodies) != 1 || !strings.HasSuffix(w.bodies[0], "CLOSED - all stages passed\n<!-- talos:issue-closed pr=12 -->\n") {
		t.Fatalf("comment %q", w.bodies)
	}
	if !reflect.DeepEqual(w.board, []string{"9 Done"}) || !reflect.DeepEqual(w.removed, []int{9}) {
		t.Fatalf("board %q, removed %v", w.board, w.removed)
	}
	var kinds []DueKind
	for _, d := range w.due {
		kinds = append(kinds, d.Kind)
		if d.UserHook != (d.Kind == DueMergedEvent || d.Kind == DueClosedEvent) {
			t.Errorf("%s: UserHook is %v", d.Kind, d.UserHook)
		}
	}
	if !reflect.DeepEqual(kinds, []DueKind{DueNotice, DueMergedNotice, DueClosedNotice, DueMergedEvent, DueClosedEvent, DueSpend}) {
		t.Fatalf("due %v", kinds)
	}
	if env := strings.Join(w.snapshot.Environ(), "|"); env != "TALOS_MERGE_ISSUE=9|TALOS_MERGE_PR_LABELS=qa:pass|"+
		"TALOS_MERGE_ISSUE_LABELS=pipeline:review|TALOS_MERGE_BASE_SHA=|TALOS_MERGE_TREE=" {
		t.Fatalf("snapshot %q", env)
	}
}

func TestNothingIsSentWithoutAuthorization(t *testing.T) {
	w := newWorld(t)
	res, err := w.service().Land(context.Background(), Authorization{}, 0, false)
	if !errors.Is(err, ErrUnauthorized) || res.Outcome != OutcomeRefused || len(w.calls) != 0 {
		t.Fatalf("zero authorization: %+v, %v, calls %q", res, err, w.calls)
	}
	for name, change := range map[string]func(*Grant){
		"zero verdict":  func(g *Grant) { g.Verdict = VerdictNone },
		"wait":          func(g *Grant) { g.Verdict = VerdictWait },
		"handoff":       func(g *Grant) { g.Verdict = VerdictHandoff },
		"short head":    func(g *Grant) { g.Head = headSHA[:39] },
		"no base":       func(g *Grant) { g.Base = "" },
		"unread labels": func(g *Grant) { g.IssueLabels = nil },
		"blocked":       func(g *Grant) { g.IssueLabels = []string{labelBlocked} },
		"needs owner":   func(g *Grant) { g.PRLabels = []string{labelNeedsOwner} },
		"broken label":  func(g *Grant) { g.PRLabels = []string{"a\nb"} },
		"base, no tree": func(g *Grant) { g.BaseSHA = baseSHA },
		"no issue":      func(g *Grant) { g.Issue = 0 },
	} {
		g := grant()
		change(&g)
		if a, err := Authorize(g); !errors.Is(err, ErrUnauthorized) || a.granted {
			t.Errorf("%s was authorized", name)
		}
	}
	empty := grant()
	empty.PRLabels, empty.IssueLabels = []string{}, []string{}
	authorize(t, empty)
}

func TestGuardReadsEverythingAgain(t *testing.T) {
	for name, change := range map[string]func(*world){
		"head moved":        func(w *world) { w.set("pr-head", movedSHA) },
		"head unreadable":   func(w *world) { w.fail("pr-head", 1, headSHA, "") },
		"retargeted":        func(w *world) { w.set("view-pr", `{"number":12,"baseRefName":"other","labels":[]}`) },
		"auto-merge armed":  func(w *world) { w.set("view-pr", `{"baseRefName":"main","merge_when_pipeline_succeeds":true}`) },
		"became a draft":    func(w *world) { w.set("pr-is-draft", "draft") },
		"draft unreadable":  func(w *world) { w.fail("pr-is-draft", 2, "", "") },
		"closed":            func(w *world) { w.set("pr-state", "closed\nqa:pass") },
		"PR label gone":     func(w *world) { w.set("pr-state", "open") },
		"PR label added":    func(w *world) { w.set("pr-state", "open\nqa:pass\nbug") },
		"issue label added": func(w *world) { w.set("view-issue", `{"state":"open","labels":["pipeline:review","bug"]}`) },
		"no issue labels":   func(w *world) { w.set("view-issue", `{"state":"open"}`) },
		"labels no list":    func(w *world) { w.set("view-issue", `{"state":"open","labels":{}}`) },
		"issue closed":      func(w *world) { w.set("view-issue", `{"state":"closed","labels":["pipeline:review"]}`) },
		"another issue":     func(w *world) { w.set("view-issue", `{"number":6,"state":"open","labels":["pipeline:review"]}`) },
		"issue unreadable":  func(w *world) { w.fail("view-issue", 1, "", "denied") },
	} {
		w := newWorld(t)
		change(w)
		if err := w.service().guard(context.Background(), grant()); err == nil {
			t.Errorf("%s passed the guard", name)
		}
	}
	w := newWorld(t)
	if err := w.service().guard(context.Background(), grant()); err != nil {
		t.Errorf("the unchanged pull request was refused: %v", err)
	}
	queued := grant()
	queued.BaseSHA, queued.Tree = baseSHA, treeSHA
	w.tip = movedSHA
	if err := w.service().guard(context.Background(), queued); err == nil {
		t.Error("a moved queue base passed the guard")
	}
}

func TestChangeAfterTheGateIsRefused(t *testing.T) {
	w := newWorld(t)
	reads := 0
	w.hooks["batch-members"] = func([]string, []byte) {
		// The first read is the gate's, the second the snapshot after it.
		if reads++; reads == 2 {
			w.set("view-issue", `{"state":"open","labels":["pipeline:review","pipeline:blocked"]}`)
		}
	}
	res := land(t, w)
	if res.Outcome != OutcomeRefused || res.Reason != "stale-snapshot" || res.Sent || res.Pending {
		t.Fatalf("result %+v", res)
	}
	if w.count("merge-pr") != 0 || w.recordText() != "" {
		t.Fatalf("calls %q, record %q", w.calls, w.recordText())
	}
}

func TestMergeAnswers(t *testing.T) {
	for _, c := range []struct {
		name    string
		code    int
		state   string
		commit  bool
		head    string
		outcome Outcome
		kept    bool
	}{
		{"refused", 5, "open", false, headSHA, OutcomeRefused, false},
		{"rate limited", 7, "open", false, headSHA, OutcomeRateLimited, false},
		{"lost, still open", 1, "open", false, headSHA, OutcomeUnverified, true},
		{"lost, landed", 1, "merged", true, headSHA, OutcomeLanded, false},
		{"lost, closed unmerged", 1, "closed", false, headSHA, OutcomeNotMerged, false},
		{"lost, head moved", 28, "open", false, movedSHA, OutcomeNotMerged, false},
		{"completion queued", 6, "open", false, headSHA, OutcomeUnverified, true},
		{"acknowledged, not merged", 0, "open", false, headSHA, OutcomeUnverified, true},
	} {
		w := newWorld(t)
		w.fail("merge-pr", c.code, "", "rate-limited reset="+strconv.FormatInt(time.Now().Unix()+500, 10))
		w.hooks["merge-pr"] = func([]string, []byte) {
			w.set("pr-state", c.state)
			w.set("pr-head", c.head)
			if !c.commit {
				w.fail("pr-merge-commit", 1, "", "not merged")
			}
		}
		res := land(t, w)
		if res.Outcome != c.outcome || !res.Sent || res.Pending != c.kept || (w.recordText() != "") != c.kept {
			t.Errorf("%s: %+v, record %q", c.name, res, w.recordText())
		}
		if c.code == 7 && (res.RetryAfter < 490*time.Second || res.RetryAfter > 501*time.Second) {
			t.Errorf("%s: retry after %v", c.name, res.RetryAfter)
		}
		if c.kept {
			if again := land(t, w); again.Outcome != OutcomeBusy || again.Sent {
				t.Errorf("%s: a second landing began: %+v", c.name, again)
			}
		}
		if w.count("merge-pr") != 1 {
			t.Errorf("%s: merge-pr was sent %d times", c.name, w.count("merge-pr"))
		}
	}
}

func TestErrorWithoutStatusKeepsTheRecord(t *testing.T) {
	w := newWorld(t)
	s := w.service()
	s.opt.Client = lostClient{w}
	res, err := s.Land(context.Background(), authorize(t, grant()), 9, false)
	if err != nil || res.Outcome != OutcomeUnverified || res.ExitCode != -1 || w.recordText() == "" {
		t.Fatalf("result %+v, %v, record %q", res, err, w.recordText())
	}
	// The merge had landed all along. Recovery finishes it, without a new merge.
	w.set("pr-merge-commit", mergeSHA)
	w.set("pr-state", "merged")
	if got := recoverLanding(t, w, 0); got.State != RecoveryDone || got.Record.PR != 12 || !got.Post.Complete {
		t.Fatalf("recovery %+v", got)
	}
	if w.count("merge-pr") != 1 || w.count("close-issue") != 1 || w.recordText() != "" {
		t.Fatalf("calls %q", w.calls)
	}
}

// lostClient loses the answer of a merge, with an error that has no status.
type lostClient struct{ w *world }

func (c lostClient) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	out, err := c.w.Do(ctx, verb, args, stdin)
	if verb == "merge-pr" {
		c.w.set("pr-state", "open")
		c.w.fail("pr-merge-commit", 1, "", "")
		return nil, errors.New("connection reset")
	}
	return out, err
}

func TestRecoverySettlesByReading(t *testing.T) {
	for _, c := range []struct {
		name     string
		state    string
		stateRC  int
		head     string
		headRC   int
		steps    string
		commit   bool
		tree     string
		want     RecoveryState
		finished bool
	}{
		{"closed", "closed", 0, headSHA, 0, "-", false, treeSHA, RecoveryRetired, true},
		{"open at another head", "open", 0, movedSHA, 0, "-", false, treeSHA, RecoveryRetired, true},
		{"open at the head", "open", 0, headSHA, 0, "-", false, treeSHA, RecoveryUnverified, false},
		{"state unreadable", "closed", 1, headSHA, 0, "-", false, treeSHA, RecoveryUnverified, false},
		{"moved, state unreadable", "open", 1, movedSHA, 0, "-", false, treeSHA, RecoveryUnverified, false},
		{"empty state", "", 0, movedSHA, 0, "-", false, treeSHA, RecoveryUnverified, false},
		{"head unreadable", "closed", 0, headSHA, 1, "-", false, treeSHA, RecoveryUnverified, false},
		{"head garbage", "open", 0, "garbage", 0, "-", false, treeSHA, RecoveryUnverified, false},
		{"merged, no commit", "merged", 0, headSHA, 0, "-", false, treeSHA, RecoveryUnverified, false},
		{"closed after bookkeeping", "closed", 0, headSHA, 0, "-,9.closes", false, treeSHA, RecoveryUnverified, false},
		{"merged", "merged", 0, headSHA, 0, "-", true, treeSHA, RecoveryDone, true},
		{"merged, head moved", "merged", 0, movedSHA, 0, "-", true, treeSHA, RecoveryDone, true},
		{"other content landed", "merged", 0, movedSHA, 0, "-", true, baseSHA, RecoveryUnverified, false},
	} {
		w := newWorld(t)
		saved := w.pending("9", c.steps)
		w.answers["pr-state"] = answer{out: c.state, code: c.stateRC}
		w.answers["pr-head"] = answer{out: c.head, code: c.headRC}
		w.tree = c.tree
		if !c.commit {
			w.fail("pr-merge-commit", 1, "", "")
		}
		got := recoverLanding(t, w, 0)
		if got.State != c.want {
			t.Errorf("%s: state %d (%s), want %d", c.name, got.State, got.Reason, c.want)
		}
		if c.finished != (w.recordText() == "") || !c.finished && w.recordText() != saved {
			t.Errorf("%s: record %q", c.name, w.recordText())
		}
		if w.count("merge-pr") != 0 {
			t.Errorf("%s: recovery sent a merge", c.name)
		}
		if c.want != RecoveryDone && w.count("close-issue") != 0 {
			t.Errorf("%s: recovery closed the issue", c.name)
		}
	}
}

func TestRecoveryKeepsToItsRepositoryAndOwner(t *testing.T) {
	w := newWorld(t)
	w.set("pr-state", "merged")
	saved := w.pending("9", "-")
	w.origin = "https://example.test/acme/other.git"
	if got := recoverLanding(t, w, 0); got.State != RecoveryUnverified || got.Reason != "landing-scope-changed" {
		t.Errorf("another repository: %+v", got)
	}
	w.origin = "https://example.test/acme/widget.git"
	// A live writer other than this process still owns the record.
	owned := strings.Replace(saved, strconv.Itoa(deadPID), strconv.Itoa(os.Getppid()), 1)
	if err := os.WriteFile(w.record(), []byte(owned), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := recoverLanding(t, w, 0); got.State != RecoveryUnverified || got.Reason != "landing-owned" {
		t.Errorf("a live owner: %+v", got)
	}
	if err := os.WriteFile(w.record(), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	lease := fmt.Sprintf("issue=9 held=%d expires=%d pid=%d\n", now, now+1800, os.Getppid())
	ledger := filepath.Join(w.common, "talos-lease.ledger")
	if err := os.WriteFile(ledger, []byte(lease), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := recoverLanding(t, w, 0); got.Reason != "lease-held" || w.count("comment-issue") != 0 {
		t.Errorf("a live lease: %+v", got)
	}
	// Its holder died a while ago, so the lease can be taken, and is given back.
	lease = fmt.Sprintf("issue=9 held=%d expires=%d pid=%d\nissue=7 held=1 expires=2 pid=3\n", now-60, now+1800, deadPID)
	if err := os.WriteFile(ledger, []byte(lease), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := recoverLanding(t, w, 0); got.State != RecoveryDone {
		t.Errorf("a dead lease: %+v", got)
	}
	if b, _ := os.ReadFile(ledger); string(b) != "issue=7 held=1 expires=2 pid=3\n" {
		t.Errorf("ledger %q", b)
	}
}

func TestUnrelatedTarget(t *testing.T) {
	w := newWorld(t)
	saved := w.pending("9,10", "-")
	w.fail("pr-merge-commit", 1, "", "")
	if got := recoverLanding(t, w, 20); got.State != RecoveryUnrelated || w.recordText() != saved {
		t.Errorf("unrelated: %+v", got)
	}
	if got := recoverLanding(t, w, 10); got.State != RecoveryUnverified {
		t.Errorf("a member is not unrelated: %+v", got)
	}
	// It may retire a dead record, but never do the bookkeeping of a landed one.
	w.set("pr-state", "merged")
	w.set("pr-merge-commit", mergeSHA)
	if got := recoverLanding(t, w, 20); got.State != RecoveryUnrelated || w.count("close-issue") != 0 {
		t.Errorf("landed, unrelated: %+v", got)
	}
	w.set("pr-state", "closed")
	w.fail("pr-merge-commit", 1, "", "")
	if got := recoverLanding(t, w, 20); got.State != RecoveryRetired || w.recordText() != "" {
		t.Errorf("dead, unrelated: %+v", got)
	}
}

func TestBatchCommentsAreABarrier(t *testing.T) {
	w := newWorld(t)
	w.set("batch-members", "10")
	w.fail("comment-issue 10", 1, "", "boom")
	res := land(t, w)
	if res.Outcome != OutcomeIncomplete || !res.Merged || !hasReason(res.Post.Warnings, "comment-failed") {
		t.Fatalf("result %+v, post %+v", res, res.Post)
	}
	if w.count("close-issue") != 0 || len(w.board) != 0 || len(w.due) != 0 || len(w.removed) != 0 {
		t.Fatalf("something ran before the barrier: %q", w.calls)
	}
	if w.count("to-base 9") != 1 || w.count("to-base 10") != 1 {
		t.Fatalf("the checkout was not returned: %q", w.calls)
	}
	// The provider closed the member meanwhile, and no batch list names it now.
	delete(w.answers, "comment-issue 10")
	w.fail("batch-members", 3, "", "")
	w.set("list-issues", `[{"number":9,"labels":[]}]`)
	if got := recoverLanding(t, w, 10); got.State != RecoveryDone {
		t.Fatalf("recovery %+v", got)
	}
	if w.count("merge-pr") != 1 || w.count("comment-issue 9") != 1 || w.count("comment-issue 10") != 2 {
		t.Fatalf("calls %q", w.calls)
	}
	if w.count("close-issue 9") != 1 || w.count("close-issue 10") != 0 {
		t.Fatalf("closes %q", w.calls)
	}
	if !reflect.DeepEqual(w.board, []string{"9 Done", "10 Done"}) {
		t.Fatalf("board %q", w.board)
	}
}

func TestUnreadableAnswersHoldTheLanding(t *testing.T) {
	for reason, change := range map[string]func(*world){
		"comments-unreadable":    func(w *world) { w.set("read-comments", `{}`) },
		"issue-state-unverified": func(w *world) { w.set("list-issues", `[{}]`) },
		"closing-unverified":     func(w *world) { w.fail("pr-closes-issue", 2, "", "") },
		"trust-unverified":       func(w *world) { w.fail("current-user", 3, "", "") },
	} {
		w := newWorld(t)
		w.pending("9", "-")
		w.set("pr-state", "merged")
		change(w)
		got := recoverLanding(t, w, 0)
		if got.State != RecoveryUnverified || got.Post == nil || !hasReason(got.Post.Warnings, reason) {
			t.Errorf("%s: %+v", reason, got)
		}
		if w.recordText() == "" || w.count("comment-issue")+w.count("close-issue") != 0 {
			t.Errorf("%s: record %q, calls %q", reason, w.recordText(), w.calls)
		}
	}
}

func TestTrustedMarkerSuppressesTheComment(t *testing.T) {
	for login, comments := range map[string]int{"bot": 0, "mallory": 1} {
		w := newWorld(t)
		w.pending("9", "-")
		w.set("pr-state", "merged")
		w.set("read-comments", `{"comments":[{"author":{"login":"`+login+`"},"body":"x\n<!-- talos:issue-closed pr=12 -->"}]}`)
		if got := recoverLanding(t, w, 0); got.State != RecoveryDone {
			t.Fatalf("%s: %+v", login, got)
		}
		if w.count("comment-issue") != comments || w.count("close-issue 9 --no-comment") != 1 {
			t.Errorf("%s: calls %q", login, w.calls)
		}
		// Notices may have gone out with the first comment, so they are skipped.
		if (len(w.due) == 0) != (comments == 0) {
			t.Errorf("%s: due %v", login, w.due)
		}
	}
}

func TestRequeuedAndReopenedIssuesAreLeftAlone(t *testing.T) {
	for name, c := range map[string]struct{ list, steps string }{
		"queued again": {`[{"number":9,"labels":[{"name":"pipeline:ready"}]}]`, "-"},
		"reopened":     {`[{"number":9,"labels":[]}]`, "-,9.closes,9.closed"},
	} {
		w := newWorld(t)
		w.pending("9", c.steps)
		w.set("pr-state", "merged")
		w.set("list-issues", c.list)
		got := recoverLanding(t, w, 0)
		if got.State != RecoveryDone || !reflect.DeepEqual(got.Post.Requeued, []int{9}) {
			t.Errorf("%s: %+v", name, got)
		}
		if w.count("comment-issue")+w.count("close-issue")+len(w.board) != 0 {
			t.Errorf("%s: calls %q, board %q", name, w.calls, w.board)
		}
	}
	// Queued between the comment and the close.
	w := newWorld(t)
	w.hooks["comment-issue"] = func([]string, []byte) {
		w.set("list-issues", `[{"number":9,"labels":["pipeline:ready"]}]`)
	}
	if res := land(t, w); res.Outcome != OutcomeLanded || w.count("close-issue") != 0 || len(w.board) != 0 {
		t.Errorf("queued late: %+v, calls %q", res, w.calls)
	}
}

// #1755: a board move that fails after a confirmed merge does not keep the
// receipt: the base is free for the next landing at once, the move is kept
// outside the receipt and housekeeping retries it a bounded number of times.
// The board is never reported as moved before it is.
func TestBoardFailureDoesNotHoldTheBase(t *testing.T) {
	w := newWorld(t)
	w.boardErr = errors.New("board unverified")
	res := land(t, w)
	if res.Outcome != OutcomeLanded || !res.Merged || res.Pending || !hasReason(res.Post.Warnings, "board-deferred") || hasReason(res.Post.Warnings, "landing-retry") {
		t.Fatalf("landing: %+v, warnings %+v", res, res.Post.Warnings)
	}
	if w.recordText() != "" || len(w.removed) != 1 {
		t.Fatalf("the receipt %q is kept or later work skipped (removed %v)", w.recordText(), w.removed)
	}
	if got := recoverLanding(t, w, 0); got.State != RecoveryNone {
		t.Fatalf("the next landing would be held: %+v", got)
	}
	w.set("list-issues", `[]`) // close-issue succeeded
	s := w.service()
	for try := 1; try <= 2; try++ {
		got, err := s.RepairBoards(context.Background())
		if err != nil || len(got) != 1 || got[0].State != BoardPending || got[0].Tries != try || got[0].Issue != 9 {
			t.Fatalf("try %d: %+v %v", try, got, err)
		}
	}
	w.boardErr = nil
	got, err := s.RepairBoards(context.Background())
	if err != nil || len(got) != 1 || got[0].State != BoardMoved {
		t.Fatalf("repair: %+v %v", got, err)
	}
	if again, _ := s.RepairBoards(context.Background()); len(again) != 0 || len(w.board) != 4 {
		t.Fatalf("repaired more than once: %+v, board %q", again, w.board)
	}
}

// Run a second lane at the precise point where the first lane has read
// the old destination but has not yet acted on its provider observation.
func TestBoardRepairSupersededDuringIssueRead(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old, later string
		deferLater bool
	}{
		{"reopen replaces a stale Done", "closes", "part-of", true},
		{"closure supersedes a stale move", "part-of", "closes", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.set("pr-closes-issue", tc.old)
			w.boardErr = errors.New("board down")
			if got := land(t, w); got.Outcome != OutcomeLanded || !hasReason(got.Post.Warnings, "board-deferred") {
				t.Fatalf("initial landing %+v", got)
			}
			later := newWorld(t)
			later.common = w.common
			later.set("pr-closes-issue", tc.later)
			if tc.deferLater {
				later.boardErr = w.boardErr
			}
			w.boardErr = nil
			w.hooks["list-issues"] = func([]string, []byte) {
				delete(w.hooks, "list-issues")
				if got := land(t, later); got.Outcome != OutcomeLanded || hasReason(got.Post.Warnings, "board-deferred") != tc.deferLater {
					t.Fatalf("overlapping landing %+v", got)
				}
			}
			s := w.service()
			if got, err := s.RepairBoards(t.Context()); err != nil || len(got) != 0 || len(w.board) != 1 || len(later.board) != 1 {
				t.Fatalf("stale repair %+v, %v; moves %q, %q", got, err, w.board, later.board)
			}
			if tc.deferLater {
				got, err := s.RepairBoards(t.Context())
				if err != nil || len(got) != 1 || got[0].State != BoardMoved || got[0].Status != "In progress" ||
					!reflect.DeepEqual(w.board, []string{"9 Done", "9 In progress"}) {
					t.Fatalf("replacement lost: %+v, %v; moves %q", got, err, w.board)
				}
			}
			if again, err := s.RepairBoards(t.Context()); err != nil || len(again) != 0 {
				t.Fatalf("repeated move %+v, %v", again, err)
			}
		})
	}
}

func TestBoardRepairSupersededDuringSend(t *testing.T) {
	for _, tc := range []struct {
		name string
		same bool
		last bool
	}{
		{"success", false, false},
		{"exhausted", false, true},
		{"same destination succeeds", true, false},
		{"same destination exhausted", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.set("pr-closes-issue", "part-of")
			w.boardErr = errors.New("board down")
			if got := land(t, w); got.Outcome != OutcomeLanded || !hasReason(got.Post.Warnings, "board-deferred") {
				t.Fatalf("initial landing %+v", got)
			}
			s := w.service()
			if tc.last {
				for i := 1; i < BoardRepairTries; i++ {
					if got, err := s.RepairBoards(t.Context()); err != nil || len(got) != 1 || got[0].State != BoardPending {
						t.Fatalf("initial repair %+v, %v", got, err)
					}
				}
			} else {
				w.boardErr = nil
			}
			// An old In progress write has not returned yet. The second
			// lane must hand off its move without racing that write.
			later := newWorld(t)
			later.common = w.common
			if tc.same {
				later.set("pr-closes-issue", "part-of")
				later.rmErr = errors.New("worktree busy")
			}
			w.hooks["move-board"] = func([]string, []byte) {
				delete(w.hooks, "move-board")
				got := land(t, later)
				want := OutcomeLanded
				if tc.same {
					want = OutcomeIncomplete
				}
				if got.Outcome != want || !hasReason(got.Post.Warnings, "board-deferred") || len(later.board) != 0 {
					t.Fatalf("overlapping landing %+v, moves %q", got, later.board)
				}
			}
			got, err := s.RepairBoards(t.Context())
			if tc.same {
				want, tries := BoardMoved, 1
				if tc.last {
					want, tries = BoardExhausted, BoardRepairTries
				}
				if err != nil || len(got) != 1 || got[0].State != want || got[0].Tries != tries {
					t.Fatalf("shared send %+v, %v", got, err)
				}
				later.rmErr = nil
				if res := recoverLanding(t, later, 9); res.State != RecoveryDone || len(later.board) != 0 {
					t.Fatalf("receipt replayed shared move: %+v, board %q", res, later.board)
				}
				if again, err := s.RepairBoards(t.Context()); err != nil || len(again) != 0 || len(w.board) != 1+tries {
					t.Fatalf("shared move repeated: %+v, %v; moves %q", again, err, w.board)
				}
				return
			}
			if err != nil || len(got) != 0 {
				t.Fatalf("stale completion %+v, %v", got, err)
			}
			w.set("list-issues", `[]`)
			w.boardErr = nil
			got, err = s.RepairBoards(t.Context())
			if err != nil || len(got) != 1 || got[0].State != BoardMoved || got[0].Status != "Done" || got[0].Tries != 1 ||
				w.board[len(w.board)-1] != "9 Done" {
				t.Fatalf("new repair %+v, %v; moves %q", got, err, w.board)
			}
			if again, err := s.RepairBoards(t.Context()); err != nil || len(again) != 0 {
				t.Fatalf("repeated move %+v, %v", again, err)
			}
		})
	}
}

func TestBoardRepairFinalReservationSurvivesInterruption(t *testing.T) {
	w := newWorld(t)
	s := w.service()
	p, err := s.paths(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	// The previous process charged the final attempt and never returned.
	path := p.boardRepair(9)
	if err := writeBoardRepair(path, "In progress", BoardRepairTries); err != nil {
		t.Fatal(err)
	}
	got, err := s.RepairBoards(t.Context())
	if err != nil || len(got) != 1 || got[0].State != BoardExhausted || got[0].Tries != BoardRepairTries {
		t.Fatalf("interrupted repair %+v, %v", got, err)
	}
	if _, err := os.Stat(path + ".exhausted"); err != nil {
		t.Fatal(err)
	}
	if again, err := s.RepairBoards(t.Context()); err != nil || len(again) != 0 || len(w.board) != 0 {
		t.Fatalf("sent past final reservation: %+v, %v; moves %q", again, err, w.board)
	}
}

func TestBoardRepairIsBounded(t *testing.T) {
	w := newWorld(t)
	w.boardErr = errors.New("board unverified")
	land(t, w)
	w.set("list-issues", `[]`) // close-issue succeeded
	s := w.service()
	var last []BoardRepair
	for range BoardRepairTries {
		last, _ = s.RepairBoards(context.Background())
	}
	if len(last) != 1 || last[0].State != BoardExhausted || last[0].Tries != BoardRepairTries {
		t.Fatalf("last try: %+v", last)
	}
	if again, err := s.RepairBoards(context.Background()); err != nil || len(again) != 0 || len(w.board) != 1+BoardRepairTries {
		t.Fatalf("tried past the bound: %+v %v, board %q", again, err, w.board)
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(w.record()), "board-*.exhausted"))
	if len(matches) != 1 {
		t.Fatalf("the exhausted repair is not kept: %v", matches)
	}
}

// An unverified merge keeps its receipt whatever the board does.
func TestUnverifiedMergeStillHoldsWithBoardDown(t *testing.T) {
	w := newWorld(t)
	w.boardErr = errors.New("board unverified")
	w.checkout = CheckoutFailed
	if res := land(t, w); res.Outcome != OutcomeIncomplete || w.recordText() == "" {
		t.Fatalf("a held checkout let the receipt go: %+v", res)
	}
}

func TestFailedCloseIsRetried(t *testing.T) {
	w := newWorld(t)
	w.fail("close-issue", 1, "", "boom")
	res := land(t, w)
	if res.Outcome != OutcomeIncomplete || !hasReason(res.Post.Warnings, "close-failed") || len(w.board) != 0 {
		t.Fatalf("result %+v, board %q", res.Post, w.board)
	}
	if w.count("label-issue 9 --add pipeline:merged") != 1 {
		t.Fatalf("calls %q", w.calls)
	}
	delete(w.answers, "close-issue")
	if got := recoverLanding(t, w, 9); got.State != RecoveryDone {
		t.Fatalf("recovery %+v", got)
	}
	if w.count("comment-issue") != 1 || w.count("label-issue 9 --remove pipeline:merged") != 1 || w.count("merge-pr") != 1 {
		t.Fatalf("calls %q", w.calls)
	}
}

func TestFailedCheckoutKeepsTheRecord(t *testing.T) {
	w := newWorld(t)
	w.checkout = CheckoutFailed
	res := land(t, w)
	if res.Outcome != OutcomeIncomplete || res.Post.Checkouts[0].Reason != "no-state-line" || w.count("close-issue") != 0 {
		t.Fatalf("result %+v, post %+v", res, res.Post)
	}
	if rec, err := w.service().Pending(context.Background()); err != nil || rec == nil || !rec.Has(9, StepCloses) {
		t.Fatalf("pending %+v, %v", rec, err)
	}
}

func TestPartOfLeavesTheIssueOpen(t *testing.T) {
	w := newWorld(t)
	w.set("pr-closes-issue", "part-of")
	res := land(t, w)
	if res.Outcome != OutcomeLanded || w.count("close-issue") != 0 || !reflect.DeepEqual(w.board, []string{"9 In progress"}) {
		t.Fatalf("result %+v, board %q", res, w.board)
	}
	if w.bodies[0] != "PR #12 merged (part of #9)\n<!-- talos:part-of pr=12 -->\n" || len(w.due) != 4 {
		t.Fatalf("comment %q, due %v", w.bodies, w.due)
	}
}

func TestRecoveryKeepsPartOfWhenIssueClosedAfterComment(t *testing.T) {
	w := newWorld(t)
	w.set("pr-closes-issue", "part-of")
	w.checkout = CheckoutFailed
	if res := land(t, w); res.Outcome != OutcomeIncomplete || len(w.bodies) != 1 ||
		!strings.Contains(w.bodies[0], "<!-- talos:part-of pr=12 -->") {
		t.Fatalf("interrupted landing %+v, comments %q", res, w.bodies)
	}

	w.checkout = CheckoutKept
	w.set("list-issues", `[]`)
	if got := recoverLanding(t, w, 9); got.State != RecoveryDone || w.recordText() != "" {
		t.Fatalf("recovery %+v, pending %q", got, w.recordText())
	}
	if w.count("merge-pr") != 1 || w.count("pr-closes-issue") != 1 || w.count("comment-issue") != 1 ||
		w.count("close-issue") != 0 || !reflect.DeepEqual(w.board, []string{"9 Done"}) {
		t.Fatalf("calls %q, board %q", w.calls, w.board)
	}
	if len(w.due) != 4 || !strings.Contains(w.due[0].Message, "part of #9") {
		t.Fatalf("missing part-of reports: %+v", w.due)
	}
	for _, d := range w.due {
		if d.Event == "issue-closed" || strings.Contains(d.Message, "stays open") {
			t.Errorf("incorrect closure report: %+v", d)
		}
	}
}

func TestPartOfClosureBeforeBoardMove(t *testing.T) {
	w := newWorld(t)
	w.set("pr-closes-issue", "part-of")
	w.hooks["comment-issue"] = func([]string, []byte) { w.set("list-issues", `[]`) }
	if res := land(t, w); res.Outcome != OutcomeLanded || w.count("close-issue") != 0 ||
		!reflect.DeepEqual(w.board, []string{"9 Done"}) {
		t.Fatalf("landing %+v, calls %q, board %q", res, w.calls, w.board)
	}
}

func TestPartOfClosureAfterBoardMove(t *testing.T) {
	for _, tc := range []struct {
		name               string
		firstErr, retryErr error
	}{
		{"acknowledged", nil, nil},
		{"deferred", errors.New("board down"), nil},
		{"still deferred", errors.New("board down"), errors.New("still down")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.set("pr-closes-issue", "part-of")
			w.rmErr, w.boardErr = errors.New("worktree busy"), tc.firstErr
			if res := land(t, w); res.Outcome != OutcomeIncomplete || !hasReason(res.Post.Warnings, "worktree-remove-failed") {
				t.Fatalf("interrupted landing %+v", res)
			}
			w.set("list-issues", `[]`)
			w.boardErr = tc.retryErr
			s := w.service()
			if got, err := s.RepairBoards(t.Context()); err != nil || len(got) != 0 {
				t.Fatalf("housekeeping raced recovery: %+v, %v", got, err)
			}
			if got := recoverLanding(t, w, 9); got.State != RecoveryUnverified || !hasReason(got.Post.Warnings, "worktree-remove-failed") {
				t.Fatalf("retry while worktree busy: %+v", got)
			}
			w.rmErr, w.boardErr = nil, nil
			if got := recoverLanding(t, w, 9); got.State != RecoveryDone || w.recordText() != "" {
				t.Fatalf("recovery %+v, pending %q", got, w.recordText())
			}
			want := []string{"9 In progress", "9 Done"}
			if tc.retryErr != nil {
				want = append(want, "9 Done")
			}
			if _, err := s.RepairBoards(t.Context()); err != nil {
				t.Fatal(err)
			}
			if again, err := s.RepairBoards(t.Context()); err != nil || len(again) != 0 ||
				!reflect.DeepEqual(w.board, want) || w.count("comment-issue") != 1 || w.count("close-issue") != 0 {
				t.Fatalf("repairs %+v, %v; board %q, calls %q", again, err, w.board, w.calls)
			}
		})
	}
}

func TestPartOfDeferredMoveAfterReceiptSettles(t *testing.T) {
	w := newWorld(t)
	w.set("pr-closes-issue", "part-of")
	w.boardErr = errors.New("board down")
	if res := land(t, w); res.Outcome != OutcomeLanded || !hasReason(res.Post.Warnings, "board-deferred") {
		t.Fatalf("landing %+v", res)
	}
	s := w.service()
	w.boardErr = nil
	w.fail("list-issues", 2, `[]`, "unavailable")
	if got, err := s.RepairBoards(t.Context()); err != nil || len(got) != 1 || got[0].State != BoardUnreadable || len(w.board) != 1 {
		t.Fatalf("unverified repair %+v, %v; board %q", got, err, w.board)
	}
	w.set("list-issues", `[]`)
	got, err := s.RepairBoards(t.Context())
	if err != nil || len(got) != 1 || got[0].Status != "Done" || got[0].State != BoardMoved ||
		!reflect.DeepEqual(w.board, []string{"9 In progress", "9 Done"}) {
		t.Fatalf("repair %+v, %v; board %q", got, err, w.board)
	}
}

func TestDeferredPartOfMoveRetiredOnReopen(t *testing.T) {
	w := newWorld(t)
	w.set("pr-closes-issue", "part-of")
	w.rmErr, w.boardErr = errors.New("worktree busy"), errors.New("board down")
	if res := land(t, w); res.Outcome != OutcomeIncomplete || !hasReason(res.Post.Warnings, "board-deferred") {
		t.Fatalf("interrupted landing %+v", res)
	}
	w.set("list-issues", `[]`)
	w.hooks["read-comments"] = func([]string, []byte) {
		w.set("list-issues", `[{"number":9,"labels":[]}]`)
	}
	if got := recoverLanding(t, w, 9); got.State != RecoveryDone || !reflect.DeepEqual(got.Post.Requeued, []int{9}) {
		t.Fatalf("recovery %+v", got)
	}
	if got, err := w.service().RepairBoards(t.Context()); err != nil || len(got) != 0 || len(w.board) != 1 {
		t.Fatalf("moved reopened issue: %+v, %v; board %q", got, err, w.board)
	}
}

func TestRecoveryLeavesReopenedPartOfIssueAlone(t *testing.T) {
	w := newWorld(t)
	w.pending("9", "-,9.part-of,9.closed")
	w.set("pr-state", "merged")
	w.set("list-issues", `[]`)
	w.hooks["read-comments"] = func([]string, []byte) {
		w.set("list-issues", `[{"number":9,"labels":[]}]`)
	}
	got := recoverLanding(t, w, 9)
	if got.State != RecoveryDone || !reflect.DeepEqual(got.Post.Requeued, []int{9}) ||
		w.count("comment-issue")+w.count("close-issue")+len(w.board)+len(w.due)+len(w.removed) != 0 {
		t.Fatalf("recovery %+v, calls %q, board %q", got, w.calls, w.board)
	}
}

func TestQueuedMergeChecksTheTestedTree(t *testing.T) {
	for tree, want := range map[string]Outcome{treeSHA: OutcomeLanded, baseSHA: OutcomeUnverified} {
		w := newWorld(t)
		w.tree = tree
		g := grant()
		g.BaseSHA, g.Tree = baseSHA, treeSHA
		res, err := w.service().Land(context.Background(), authorize(t, g), 0, false)
		if err != nil || res.Outcome != want || w.count("merge-pr") != 1 {
			t.Errorf("landed tree %s: %+v, %v", tree[:4], res, err)
		}
	}
	w := newWorld(t)
	w.fail("check-approval-sha", 1, "stale role=qa label=qa:pass", "stale")
	g := grant()
	g.BaseSHA, g.Tree = baseSHA, treeSHA
	res, err := w.service().Land(context.Background(), authorize(t, g), 0, false)
	if err != nil || res.Reason != "approvals-stale" || w.count("merge-pr") != 0 {
		t.Errorf("stale approvals: %+v, %v", res, err)
	}
	w = newWorld(t)
	w.missing = []string{"qa:pass"}
	res, err = w.service().Land(context.Background(), authorize(t, g), 0, false)
	if err != nil || res.Reason != "approvals-missing" || w.count("merge-pr") != 0 {
		t.Errorf("missing approvals: %+v, %v", res, err)
	}
}

func TestSiblingsAreSynced(t *testing.T) {
	w := newWorld(t)
	w.set("list-prs", `[
		{"number":14,"headRefName":"feat/issue-4-x","baseRefName":"main","labels":[],"isCrossRepository":false},
		{"number":13,"headRefName":"fix/issue-3","baseRefName":"main","labels":[{"name":"qa:pass"}],"isCrossRepository":true},
		{"number":12,"headRefName":"fix/issue-9-y","baseRefName":"main","labels":[],"isCrossRepository":false},
		{"number":15,"headRefName":"fix/issue-5-z","baseRefName":"dev","labels":[],"isCrossRepository":false},
		{"number":16,"headRefName":"fix/issue-6-z","baseRefName":"main","labels":[],"isCrossRepository":true},
		{"number":17,"headRefName":"topic","baseRefName":"main","labels":[],"isCrossRepository":false}]`)
	w.set("conflict-files 14", "CHANGELOG.md")
	res := land(t, w)
	if !reflect.DeepEqual(res.Post.Siblings, []Sibling{{13, "clean"}, {14, "mergebase"}}) || !reflect.DeepEqual(w.synced, []int{14}) {
		t.Fatalf("siblings %v, synced %v", res.Post.Siblings, w.synced)
	}
}

func TestRecordFormat(t *testing.T) {
	good := baseSHA + " 12 9 " + headSHA + " - 3 9,10 77 -,9.closes,10.board-first\n"
	r, err := ParseRecord([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if r.PR != 12 || r.Lead != 9 || r.Tree != "" || r.CIRuns != "3" || !reflect.DeepEqual(r.Issues, []int{9, 10}) || r.PID != 77 {
		t.Fatalf("record %+v", r)
	}
	if !r.Has(9, StepCloses) || r.Has(10, StepCloses) || r.Has(10, StepBoard) || r.Has(1, StepCloses) {
		t.Fatalf("steps of %+v", r)
	}
	if got := fmt.Sprintf("%s %d %s\n", r.key(), r.PID, r.Steps); got != good {
		t.Fatalf("written back as %q", got)
	}
	var unknown *MembersUnknownError
	if _, err := ParseRecord([]byte(baseSHA + " 12 9 " + headSHA + " - -\n")); !errors.As(err, &unknown) || unknown.Lead != 9 {
		t.Fatalf("a six-field record: %v", err)
	}
	for name, text := range map[string]string{
		"empty":           "",
		"no newline":      strings.TrimSuffix(good, "\n"),
		"two lines":       good + "x\n",
		"extra field":     strings.TrimSuffix(good, "\n") + " x\n",
		"zero PR":         strings.Replace(good, " 12 ", " 0 ", 1),
		"short head":      strings.Replace(good, headSHA, headSHA[1:], 1),
		"other lead":      strings.Replace(good, " 9,10 ", " 10,9 ", 1),
		"twice":           strings.Replace(good, " 9,10 ", " 9,10,9 ", 1),
		"unknown step":    strings.Replace(good, "9.closes", "9.closing", 1),
		"stranger's step": strings.Replace(good, "9.closes", "8.closes", 1),
		"tries of a step": strings.Replace(good, "10.board-first", "10.closed-first", 1),
	} {
		if _, err := ParseRecord([]byte(text)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
	if got := scopeHash(nil); got != "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391" {
		t.Errorf("the empty blob is %s", got)
	}
	if got := fileSafe("release/1.x é"); got != "release_1.x__" {
		t.Errorf("file name %q", got)
	}
}

func TestDamagedRecordIsNeverDropped(t *testing.T) {
	w := newWorld(t)
	w.pending("9", "-")
	for _, text := range []string{"garbage\n", baseSHA + " 12 9 " + headSHA + " - -\n"} {
		if err := os.WriteFile(w.record(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := recoverLanding(t, w, 20); got.State != RecoveryUnverified || got.Record != nil || w.recordText() != text {
			t.Errorf("%q: %+v", text, got)
		}
		if _, err := w.service().Pending(context.Background()); err == nil {
			t.Errorf("%q reads as no landing", text)
		}
		if res := land(t, w); res.Outcome != OutcomeBusy || w.count("merge-pr") != 0 {
			t.Errorf("%q: a landing began: %+v", text, res)
		}
	}
}

func TestLockReclaim(t *testing.T) {
	ctx := context.Background()
	old := time.Now().Add(-2 * time.Minute)
	for _, c := range []struct {
		name, token string
		old         bool
		taken       bool
	}{
		{"live holder", strconv.Itoa(os.Getppid()) + ":1-1", true, false},
		{"dead holder", strconv.Itoa(deadPID) + ":1-1", false, true},
		{"no pid file, fresh", "", false, false},
		{"no pid file, old", "", true, true},
	} {
		w := newWorld(t)
		w.hold(c.token)
		if c.old {
			if err := os.Chtimes(w.lockDir(), old, old); err != nil {
				t.Fatal(err)
			}
		}
		l, err := acquireLock(ctx, strings.TrimSuffix(w.lockDir(), lockDirSuffix), 0)
		if (err == nil) != c.taken || c.taken && !l.held() {
			t.Errorf("%s: %v", c.name, err)
		}
		if !c.taken && c.token != "" && readToken(filepath.Join(w.lockDir(), "pid")) != c.token {
			t.Errorf("%s: the lock was touched", c.name)
		}
		if !absent(w.lockDir() + gateSuffix) {
			t.Errorf("%s: a reclaim gate was left", c.name)
		}
	}
	// A stale gate is cleared; a release never removes another holder's lock.
	w := newWorld(t)
	w.hold(strconv.Itoa(deadPID) + ":1-1")
	gate := w.lockDir() + gateSuffix
	if err := os.WriteFile(gate, []byte("5:5-5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(gate, old, old); err != nil {
		t.Fatal(err)
	}
	l, err := acquireLock(ctx, strings.TrimSuffix(w.lockDir(), lockDirSuffix), 0)
	if err != nil {
		t.Fatalf("behind a stale gate: %v", err)
	}
	other := strconv.Itoa(os.Getppid()) + ":2-2"
	w.hold(other)
	l.release()
	if readToken(filepath.Join(w.lockDir(), "pid")) != other {
		t.Error("the release removed another holder's lock")
	}
}

func TestBusyLock(t *testing.T) {
	ctx := context.Background()
	live := strconv.Itoa(os.Getppid()) + ":held"
	merging := LockRequest{PR: 12, Issue: 9}
	acquire := func(w *world, req LockRequest) LockState {
		t.Helper()
		res, err := w.service().AcquireBase(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		res.Lock.Release()
		return res.State
	}

	w := newWorld(t)
	w.hold(live)
	if got := acquire(w, LockRequest{}); got != LockNotNeeded {
		t.Errorf("no record: %d", got)
	}
	if got := acquire(w, merging); got != LockWait || len(w.sleeps) != 0 {
		t.Errorf("before a merge: %d, sleeps %v", got, w.sleeps)
	}
	if got := acquire(w, LockRequest{Target: 9, PR: 12, Issue: 9}); got != LockBusy {
		t.Errorf("a targeted merge: %d", got)
	}
	retry := merging
	retry.Retry = true
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	if got := acquire(w, retry); got != LockWait || !reflect.DeepEqual(w.sleeps, want) {
		t.Errorf("bounded wait: %d, sleeps %v", got, w.sleeps)
	}
	// The holder finishes during the first sleep: the gate must judge again.
	w.sleeps, w.onSleep = nil, func(Pause) { _ = os.RemoveAll(w.lockDir()) }
	if got := acquire(w, retry); got != LockRegate || len(w.sleeps) != 1 || !absent(w.lockDir()) {
		t.Errorf("after the wait: %d, sleeps %v", got, w.sleeps)
	}

	w.pending("9", "-")
	w.hold(live)
	if got := acquire(w, LockRequest{}); got != LockWait {
		t.Errorf("a live landing: %d", got)
	}
	if got := acquire(w, LockRequest{Target: 20}); got != LockNotNeeded {
		t.Errorf("an unrelated target: %d", got)
	}
	if got := acquire(w, LockRequest{Target: 9}); got != LockBusy {
		t.Errorf("the landing's own issue: %d", got)
	}
	if err := os.WriteFile(w.record(), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := acquire(w, LockRequest{Retry: true}); got != LockBusy {
		t.Errorf("an unreadable record: %d", got)
	}
}

func TestGateVerdicts(t *testing.T) {
	approvedPR := `{"number":12,"baseRefName":"main","headRefOid":"` + headSHA + `","labels":[{"name":"qa:pass"},{"name":"pipeline:approved"}]}`
	failed := "pr-checks-required: failed: test"
	rerun := `{"author":{"login":"bot"},"body":"<!-- talos:ci-rerun ` + headSHA + ` -->"}`
	for _, c := range []struct {
		name    string
		change  func(*world)
		draft   bool
		verdict Verdict
		reason  string
		writes  []string
	}{
		{"passes", func(*world) {}, false, VerdictMerge, "", nil},
		{"blocked", func(w *world) { w.set("view-issue", `{"labels":["pipeline:blocked"]}`) }, false, VerdictWait, "blocked-label", nil},
		{"approval missing", func(w *world) { w.missing = []string{"review:approved"} }, false, VerdictWait, "approvals-missing", nil},
		{"approval lost", func(w *world) {
			w.missing = []string{"qa:pass"}
			w.set("check-approval-sha", "evidence role=qa label=qa:pass state=lost")
		}, false, VerdictWait, "approvals-missing", []string{"post-approval 12 qa --recover-only"}},
		{"approvals stale", func(w *world) {
			w.fail("check-approval-sha", 1, "stale role=reviewer label=review:approved sha=1\nstale role=qa label=qa:pass", "STALE")
		}, false, VerdictRedispatch, "stale-approvals", []string{
			"label-pr 12 --remove qa:pass", "label-pr 12 --remove review:approved", "comment-pr 12 --body-file -"}},
		{"forbidden files", func(w *world) { w.fail("check-pr-files", 1, ".env", "") }, false, VerdictBlock, "forbidden-files",
			[]string{"label-pr 12 --add pipeline:blocked", "comment-pr 12 --body-file -"}},
		{"member not closed", func(w *world) {
			w.set("batch-members", "10")
			w.set("pr-closes-issue", "part-of")
		}, false, VerdictBlock, "closing-keyword", []string{"label-pr 12 --add pipeline:blocked", "comment-pr 12 --body-file -"}},
		{"keyword unverified", func(w *world) { w.set("check-closing-keyword", "talos:closing-keyword-unverified x") }, false,
			VerdictWait, "closing-keyword-unverified", nil},
		{"conflict", func(w *world) { w.set("conflict-files", "a.go") }, false, VerdictRedispatch, "merge-conflict", []string{"sync"}},
		{"conflict before QA", func(w *world) {
			w.missing = []string{"qa:pass"}
			w.set("pr-is-draft", "draft")
			w.set("conflict-files", "a.go")
		}, true, VerdictRedispatch, "merge-conflict", []string{"sync"}},
		{"draft", func(w *world) { w.set("pr-is-draft", "draft") }, false, VerdictRedispatch, "draft-pr", nil},
		{"CI pending", func(w *world) { w.fail("pr-checks-required", 2, "", "") }, false, VerdictWait, "ci-pending", nil},
		{"CI red", func(w *world) { w.fail("pr-checks-required", 1, "", failed) }, false, VerdictWait, "ci-rerun",
			[]string{"rerun-ci 12", "comment-pr 12 --body-file -"}},
		{"CI red after two re-runs", func(w *world) {
			w.fail("pr-checks-required", 1, "", failed)
			w.set("read-comments", `{"comments":[`+rerun+`,`+rerun+`]}`)
		}, true, VerdictRedispatch, "ci-failed", []string{"comment-pr 12 --body-file -"}},
		{"conflict check fails", func(w *world) { w.fail("conflict-files", 2, "", "") }, false, VerdictWait, "conflict-check-unverified", nil},
		{"behind its base", func(w *world) { w.fail("pr-behind", 1, "behind", "") }, false, VerdictWait, "base-behind", []string{"sync"}},
		{"base unreadable", func(w *world) { w.fail("pr-behind", 2, "", "") }, false, VerdictWait, "base-check-unverified", nil},
		{"human merge", func(w *world) { w.config["merge.auto"] = false }, false, VerdictHandoff, "",
			[]string{"label-pr 12 --add pipeline:approved"}},
		{"human merge, already handed off", func(w *world) {
			w.config["merge.auto"] = false
			w.set("view-pr", approvedPR)
		}, false, VerdictWait, "awaiting-human-merge", nil},
		{"merge.auto on, handed off by an older version", func(w *world) { w.set("view-pr", approvedPR) }, false, VerdictMerge, "", nil},
		{"queue", func(w *world) { w.config["merge.queue"] = "talos" }, false, VerdictEnqueue, "", nil},
		{"queue, handed off by an older version", func(w *world) {
			w.config["merge.queue"] = "talos"
			w.set("view-pr", approvedPR)
		}, false, VerdictEnqueue, "", nil},
		{"rate limited", func(w *world) { w.fail("pr-mergeable", 7, "", "rate-limited reset=1") }, false, VerdictWait, "rate-limited", nil},
	} {
		w := newWorld(t)
		c.change(w)
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9, DraftFlow: c.draft})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var writes []string
		for _, p := range res.Writes {
			if p.Kind == WriteSync {
				writes = append(writes, "sync")
			} else {
				writes = append(writes, p.Verb+" "+strings.Join(p.Args, " "))
			}
		}
		if res.Verdict != c.verdict || res.Reason != c.reason || !reflect.DeepEqual(writes, c.writes) {
			t.Errorf("%s: %s %q, writes %q", c.name, res.Verdict, res.Reason, writes)
		}
		if len(w.synced)+w.count("label-pr")+w.count("comment-pr")+w.count("rerun-ci")+w.count("merge-pr") != 0 {
			t.Errorf("%s: the gate wrote: %q", c.name, w.calls)
		}
		if _, err := res.Grant(); (err == nil) != (c.verdict == VerdictMerge) {
			t.Errorf("%s: grant error %v", c.name, err)
		}
	}
	for reason, change := range map[string]func(*world){
		"head-unresolved":                 func(w *world) { w.set("pr-head", "main") },
		"view-failed":                     func(w *world) { w.fail("view-pr", 1, "", "") },
		"approval-sha-failed":             func(w *world) { w.fail("check-approval-sha", 1, "", "") },
		"draft-unverified":                func(w *world) { w.fail("pr-is-draft", 2, "", "") },
		"ci-unverified":                   func(w *world) { w.fail("pr-checks-required", 2, "", "pr-checks-required: unread: x") },
		"comments-unreadable":             func(w *world) { w.fail("pr-checks-required", 1, "", failed); w.set("read-comments", "{}") },
		"unsupported-verb:check-pr-files": func(w *world) { w.fail("check-pr-files", 2, "", "") },
	} {
		w := newWorld(t)
		change(w)
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		var stopped *StopError
		if !errors.As(err, &stopped) || stopped.Reason != reason || res.Verdict != VerdictNone {
			t.Errorf("%s: %+v, %v", reason, res, err)
		}
	}
}

// Only GitHub's explicit refusal to arm hands a head over to a person, once
// per head. The repository's own setting is never read for it.
func TestGateHandsOverOnlyAnExplicitRefusal(t *testing.T) {
	human := func(w *world) string { return filepath.Join(w.common, "talos", "human-merge-main-12") }
	for _, queue := range []string{"", "talos"} {
		for name, c := range map[string]struct {
			head    string
			verdict Verdict
			reason  string
		}{
			"the current head": {headSHA, VerdictHandoff, ""},
			"an older head":    {baseSHA, map[bool]Verdict{true: VerdictEnqueue, false: VerdictMerge}[queue != ""], ""},
		} {
			w := newWorld(t)
			if queue != "" {
				w.config["merge.queue"] = queue
			}
			if err := os.MkdirAll(filepath.Dir(human(w)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(human(w), []byte(c.head+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
			if err != nil || res.Verdict != c.verdict || res.Reason != c.reason {
				t.Errorf("queue %q, %s: %s %q, %v", queue, name, res.Verdict, res.Reason, err)
			}
			if c.verdict == VerdictHandoff && res.HumanMerge != HumanMergeRefused {
				t.Errorf("queue %q, %s: handed over for %q", queue, name, res.HumanMerge)
			}
		}
	}
}

func TestExplicitRefusalToArmIsKeptForTheNextGate(t *testing.T) {
	w := newWorld(t)
	w.fail("merge-pr", ExitHumanMerge, "", "auto-merge is not allowed")
	res, err := w.service().Land(context.Background(), authorize(t, grant()), 0, false)
	if err != nil || res.Outcome != OutcomeHumanMerge || res.Reason != HumanMergeRefused {
		t.Fatalf("land: %+v, %v", res, err)
	}
	gate, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
	if err != nil || gate.Verdict != VerdictHandoff || gate.HumanMerge != HumanMergeRefused {
		t.Fatalf("gate: %+v, %v", gate, err)
	}
}

func TestApplyPlannedWrites(t *testing.T) {
	w := newWorld(t)
	w.fail("rerun-ci", 1, "", "unsupported")
	s := w.service()
	res, err := s.Apply(context.Background(), []PlannedWrite{
		{Verb: "rerun-ci", Args: []string{"12"}},
		{Verb: "comment-pr", Args: []string{"12"}, AfterPrevious: true},
		{Verb: "merge-pr", Args: []string{"12"}},
	})
	if err != nil || len(res) != 3 || res[0].Err == nil || !res[1].Skipped || res[2].Err == nil {
		t.Fatalf("results %+v, %v", res, err)
	}
	if w.count("comment-pr")+w.count("merge-pr") != 0 {
		t.Fatalf("calls %q", w.calls)
	}
	gate := GateResult{Verdict: VerdictWait, Reason: "ci-rerun"}
	if v, why := gate.After(res); v != VerdictWait || why != "rerun-unsupported" {
		t.Errorf("after a failed re-run: %s %s", v, why)
	}
	w.syncErr = errors.New("not mechanical")
	res, err = s.Apply(context.Background(), []PlannedWrite{{Kind: WriteSync, PR: 12, Fallback: true}})
	if err != nil || res[0].Via != "update-branch" || w.count("update-branch 12") != 1 {
		t.Fatalf("sync %+v, %v", res, err)
	}
	gate = GateResult{Verdict: VerdictRedispatch, Reason: "merge-conflict"}
	if v, why := gate.After(res); v != VerdictWait || why != "base-synced" {
		t.Errorf("after a sync: %s %s", v, why)
	}
}

func TestGatePreservesRateLimitAfterBranchUpdate(t *testing.T) {
	for _, verb := range []string{"pr-mergeable", "conflict-files"} {
		t.Run(verb, func(t *testing.T) {
			w := newWorld(t)
			w.config["merge.auto_sync"] = true
			w.syncErr = errors.New("not mechanical")
			w.set("conflict-files", "src/app.go")
			w.hooks["update-branch"] = func([]string, []byte) {
				w.fail("pr-mergeable", 1, "CONFLICTING", "")
				w.fail(verb, ExitRateLimited, "", "rate-limited reset="+strconv.FormatInt(time.Now().Unix()+500, 10))
			}
			s := w.service()
			gate, err := s.Gate(t.Context(), GateRequest{PR: 12, Issue: 9})
			if err != nil {
				t.Fatal(err)
			}
			results, err := s.Apply(t.Context(), gate.Writes)
			if err != nil {
				t.Fatal(err)
			}
			gate.Verdict, gate.Reason = gate.After(results)
			if gate.Verdict != VerdictWait || gate.Reason != "rate-limited" ||
				gate.RetryAfter < 490*time.Second || gate.RetryAfter > 500*time.Second {
				t.Fatalf("post-update gate %+v, calls %q", gate, w.calls)
			}
		})
	}
}

func TestTemplate(t *testing.T) {
	vars := map[string]string{"PR": "PR #1", "DETAILS": ""}
	for in, want := range map[string]string{"by ${PR}, $PR $$5 ${DETAILS}.": "by PR #1, PR #1 $5 ."} {
		if got, ok := substitute(in, vars); !ok || got != want {
			t.Errorf("%q gives %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"$HOME", "costs $", "${PR"} {
		if _, ok := substitute(in, vars); ok {
			t.Errorf("%q rendered", in)
		}
	}
}

func TestValidBranch(t *testing.T) {
	for _, b := range []string{"main", "release/1.x", "a-b_c"} {
		if !validBranch(b) {
			t.Errorf("%q was refused", b)
		}
	}
	for _, b := range []string{"", "a..b", "a b", "/a", "a/", "a//b", ".a", "a/.b", "a.lock", "a.", "a@{b", "a:b", "a~1", "a\n"} {
		if validBranch(b) {
			t.Errorf("%q was accepted", b)
		}
	}
}

// TestGitCLI checks the git calls on a local repository with a local origin.
func TestGitCLI(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	origin, clone := filepath.Join(dir, "origin.git"), filepath.Join(dir, "clone")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(name, text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(clone, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("-C", clone, "add", name)
		git("-C", clone, "commit", "-qm", name)
		return git("-C", clone, "rev-parse", "HEAD")
	}
	git("init", "-q", "--bare", origin)
	git("init", "-q", clone)
	git("-C", clone, "remote", "add", "origin", origin)
	first := commit("a", "1\n")
	git("-C", clone, "branch", "-M", "main")
	git("-C", clone, "push", "-q", "origin", "main")
	git("-C", clone, "checkout", "-qb", "topic")
	head := commit("b", "2\n")
	git("-C", clone, "checkout", "-q", "main")
	git("-C", clone, "merge", "-q", "--squash", "topic")
	git("-C", clone, "commit", "-qm", "squash")
	landed := git("-C", clone, "rev-parse", "HEAD")
	git("-C", clone, "push", "-q", "origin", "main")
	later := commit("c", "3\n")

	ctx, g := context.Background(), GitCLI{Dir: clone}
	if common, err := g.CommonDir(ctx); err != nil || filepath.Base(common) != ".git" || !filepath.IsAbs(common) {
		t.Errorf("common directory %q, %v", common, err)
	}
	if url, err := g.OriginURL(ctx); err != nil || url != origin {
		t.Errorf("origin %q, %v", url, err)
	}
	if name, err := g.OriginHead(ctx); err != nil || name != "" {
		t.Errorf("origin head %q, %v", name, err)
	}
	if tip, err := g.RemoteTip(ctx, "main"); err != nil || tip != landed {
		t.Errorf("tip %q, %v", tip, err)
	}
	if err := g.FetchBase(ctx, "main"); err != nil {
		t.Error(err)
	}
	for sha, want := range map[string]bool{first: true, landed: true, later: false, head: false} {
		if on, err := g.OnBase(ctx, sha, "main"); err != nil || on != want {
			t.Errorf("%s on base: %v, %v", sha, on, err)
		}
	}
	tree, err := g.Tree(ctx, landed)
	if err != nil || !shaRE.MatchString(tree) {
		t.Errorf("tree %q, %v", tree, err)
	}
	if merged, err := g.MergeTree(ctx, landed, head); err != nil || merged != tree {
		t.Errorf("merge tree %q, want %q, %v", merged, tree, err)
	}
}

// An Azure landing is scoped only by the configured organization and project:
// `az devops configure` defaults are never read, so the error names both keys.
func TestAzureScopeNeedsBothConfiguredKeys(t *testing.T) {
	for name, azure := range map[string]map[string]any{
		"neither":    {},
		"no project": {"vcs.azure.org_url": "https://dev.azure.com/acme"},
		"no org":     {"vcs.azure.project": "Web Shop"},
		"slash only": {"vcs.azure.org_url": "/", "vcs.azure.project": "Web Shop"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.config["vcs.provider"] = "azure"
			for k, v := range azure {
				w.config[k] = v
			}
			_, err := w.service().scope(context.Background(), "main")
			if err == nil {
				t.Fatal("scope without both Azure keys succeeded")
			}
			msg := err.Error()
			if !strings.Contains(msg, "vcs.azure.org_url") || !strings.Contains(msg, "vcs.azure.project") {
				t.Errorf("error does not name both keys: %s", msg)
			}
			if strings.Contains(msg, "az devops") || strings.Contains(msg, "configure") {
				t.Errorf("error suggests az devops configure: %s", msg)
			}
		})
	}
	w := newWorld(t)
	w.config["vcs.provider"] = "azure"
	w.config["vcs.azure.org_url"] = "https://dev.azure.com/acme/"
	w.config["vcs.azure.project"] = "Web Shop"
	first, err := w.service().scope(context.Background(), "main")
	if err != nil {
		t.Fatalf("scope with both keys: %v", err)
	}
	w.config["vcs.azure.org_url"] = "https://dev.azure.com/acme"
	if second, err := w.service().scope(context.Background(), "main"); err != nil || second != first {
		t.Errorf("a trailing slash changed the scope: %q vs %q (%v)", first, second, err)
	}
}
