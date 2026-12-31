package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/queue"
)

type queueLandStatus int

func (s queueLandStatus) Error() string { return "private provider diagnostic" }
func (s queueLandStatus) ExitCode() int { return int(s) }

// Only the provider and Git reads are synthetic. The lock, pending record,
// recovery and guarded request are the same ones a real queue run uses.
type queueJournal struct {
	landing.Git
	landing.Workspace
	t           *testing.T
	dir         string
	member      queue.LandRequest
	sends       int
	checks      int
	stale       bool
	unreadable  bool
	dirty       bool
	status      queueLandStatus
	refusal     string  // merge-pr's refusal line, sent with status
	tip         *string // origin's base tip, nil: the member's base
	mergeCommit string
}

// queueLandRefusal is a merge-pr refusal with its sanitized reason line.
type queueLandRefusal struct {
	queueLandStatus
	line string
}

func (s queueLandRefusal) Error() string { return s.line }

func (j *queueJournal) CommonDir(context.Context) (string, error) { return j.dir, nil }
func (j *queueJournal) OriginURL(context.Context) (string, error) {
	return "https://example.test/r.git", nil
}
func (j *queueJournal) RemoteTip(context.Context, string) (string, error) {
	if j.tip != nil {
		return *j.tip, nil
	}
	return j.member.BaseSHA, nil
}
func (j *queueJournal) FetchBase(context.Context, string) error { return nil }
func (j *queueJournal) OnBase(_ context.Context, commit, base string) (bool, error) {
	return commit == j.mergeCommit && base == j.member.Base, nil
}
func (j *queueJournal) Tree(context.Context, string) (string, error) { return j.member.Tree, nil }
func (j *queueJournal) ToBase(context.Context, int, string) landing.Checkout {
	if !j.dirty {
		j.t.Fatal("attempted checkout for a requeued issue")
	}
	return landing.Checkout{State: landing.CheckoutFailed, Reason: "dirty"}
}

func (j *queueJournal) Missing(_ context.Context, pr int, head string, labels, issue []string) ([]string, error) {
	if pr != j.member.PR || head != j.member.Head || !slices.Equal(labels, j.member.PRLabels) || issue == nil || len(issue) != 0 {
		j.t.Fatal("wrong approval snapshot")
	}
	j.checks++
	return nil, nil
}

func (j *queueJournal) Do(ctx context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	switch verb {
	case "check-approval-sha":
		if j.stale {
			return nil, queueLandStatus(1)
		}
		return nil, nil
	case "batch-members":
		if j.unreadable {
			return nil, errors.New("private batch failure")
		}
		return nil, nil
	case "view-issue":
		return []byte(`{"number":9,"state":"open","labels":[]}`), nil
	case "view-pr":
		return []byte(`{"number":12,"baseRefName":"main","labels":["qa:pass"]}`), nil
	case "pr-is-draft":
		return []byte("ready"), queueLandStatus(1)
	case "pr-head":
		return []byte(j.member.Head), nil
	case "pr-state":
		return []byte("open\nqa:pass"), nil
	case "merge-pr":
		j.sends++
		snap, ok := landing.SnapshotFrom(ctx)
		if !ok || snap.Issue != 9 || !slices.Equal(args, []string{"12", "--sha", j.member.Head}) ||
			snap.BaseSHA != j.member.BaseSHA || snap.Tree != j.member.Tree || !slices.Equal(snap.PRLabels, j.member.PRLabels) || snap.IssueLabels == nil || len(snap.IssueLabels) != 0 {
			j.t.Fatal("merge missing its tested snapshot")
		}
		if j.refusal != "" {
			return nil, queueLandRefusal{j.status, j.refusal}
		}
		if j.status != 0 {
			return nil, j.status
		}
		return nil, nil
	case "pr-merge-commit":
		return []byte(j.mergeCommit), nil
	case "list-issues":
		if j.dirty {
			return nil, queueLandStatus(1)
		}
		// Already requeued: bookkeeping must not close or remove this issue.
		return []byte(`[{"number":9,"labels":["pipeline:ready"]}]`), nil
	default:
		j.t.Fatalf("unexpected call: %s", verb)
		return nil, nil
	}
}

func newQueueJournal(t *testing.T) (*queueJournal, queueLanding, queue.LockRequest) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := &queueJournal{t: t, dir: dir, member: queue.LandRequest{
		PR: 12, Issue: 9, Base: "main", Head: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
		Candidate: "talos/queue/main-1", CandidateSHA: strings.Repeat("c", 40), Tree: strings.Repeat("d", 40),
		PRLabels: []string{"qa:pass"}, IssueLabels: []string{},
	}}
	cfg := map[string]any{"base_branch": "main", "merge.queue": "talos", "markers.verify_authors": false}
	s, err := landing.New(landing.Options{Client: j, Git: j, Approvals: j, Workspace: j,
		Config: func(key string) (any, bool) { v, ok := cfg[key]; return v, ok },
	})
	if err != nil {
		t.Fatal(err)
	}
	q := queueLanding{&Engine{Dir: dir, Base: "main", Landing: s}}
	req := queue.LockRequest{Base: "main", GitDir: dir, Path: filepath.Join(dir, "talos-queue-main.lock.d")}
	lock, ok, err := q.e.queueBase(t.Context(), req)
	if err != nil || !ok {
		t.Fatalf("lock: %v, %v", ok, err)
	}
	t.Cleanup(lock.Release)
	j.member.Lock = lock
	return j, q, req
}

func TestQueueLandingClaimAndSnapshot(t *testing.T) {
	j, q, req := newQueueJournal(t)
	ctx, m := t.Context(), j.member
	if got := q.Land(ctx, m); got.Outcome != queue.LandHeld {
		t.Fatalf("before recovery: %+v", got)
	}
	if _, err := q.Recover(ctx, m.Base, m.Lock); err != nil {
		t.Fatal(err)
	}
	_, other, _ := newQueueJournal(t)
	if got := other.Land(ctx, m); got.Outcome != queue.LandHeld {
		t.Fatalf("lock from another checkout: %+v", got)
	}
	for _, change := range []func(*queue.LandRequest){
		func(r *queue.LandRequest) { r.BaseSHA, r.Tree = "", "" },
		func(r *queue.LandRequest) { r.Tree = "" },
		func(r *queue.LandRequest) { r.IssueLabels = nil },
		func(r *queue.LandRequest) { r.PRLabels = []string{"pipeline:blocked"} },
		func(r *queue.LandRequest) { r.CandidateSHA = "" },
	} {
		bad := m
		change(&bad)
		if got := q.Land(ctx, bad); got.Outcome != queue.LandRefused {
			t.Fatalf("incomplete or blocked request: %+v", got)
		}
	}
	if err := os.WriteFile(filepath.Join(req.Path, "pid"), []byte("1:replacement\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := q.Land(ctx, m); got.Outcome != queue.LandHeld || j.sends != 0 || j.checks != 0 {
		t.Fatalf("unowned lock: %+v, sends=%d checks=%d", got, j.sends, j.checks)
	}
	m.Lock.Release()
	if _, err := os.Stat(req.Path); err != nil {
		t.Fatal("released a replacement lock")
	}
}

func TestQueueLandingLostAnswerRecoversWithoutResending(t *testing.T) {
	j, q, req := newQueueJournal(t)
	ctx, m := t.Context(), j.member
	if _, err := q.Recover(ctx, m.Base, m.Lock); err != nil {
		t.Fatal(err)
	}
	j.status = landing.ExitUnclear
	if got := q.Land(ctx, m); got.Outcome != queue.LandUnknown || j.sends != 1 {
		t.Fatalf("lost answer: %+v, sends=%d", got, j.sends)
	}
	m.Lock.Release()
	lock, ok, err := q.e.queueBase(ctx, req)
	if err != nil || !ok {
		t.Fatalf("reclaim for recovery: %v, %v", ok, err)
	}
	defer lock.Release()
	m.Lock = lock
	if _, err := q.Recover(ctx, m.Base, lock); err == nil {
		t.Fatal("open at the recorded head was treated as settled")
	}
	if got := q.Land(ctx, m); got.Outcome != queue.LandHeld || j.sends != 1 {
		t.Fatalf("pending landing: %+v, sends=%d", got, j.sends)
	}
	j.mergeCommit = strings.Repeat("e", 40)
	got, err := q.Recover(ctx, m.Base, lock)
	if err != nil || got.PR != 12 || got.Issue != 9 || j.sends != 1 {
		t.Fatalf("settled: %+v, %v, sends=%d", got, err, j.sends)
	}
}

func TestQueueLandingConfirmedButCheckoutFailed(t *testing.T) {
	j, q, _ := newQueueJournal(t)
	ctx, m := t.Context(), j.member
	j.dirty, j.mergeCommit = true, strings.Repeat("e", 40)
	if _, err := q.Recover(ctx, m.Base, m.Lock); err != nil {
		t.Fatal(err)
	}
	got := q.Land(ctx, m)
	if got.Outcome != queue.LandLanded || got.Commit != j.mergeCommit || !got.Unfinished || !got.CheckoutFailed ||
		!slices.Contains(got.Warnings, "reason=checkout-return-failed issue=9 reason=dirty") {
		t.Fatalf("lost confirmed merge or failed checkout: %+v", got)
	}
	if next := q.Land(ctx, m); next.Outcome != queue.LandHeld || j.sends != 1 {
		t.Fatalf("landed on unfinished bookkeeping: %+v", next)
	}
}

// TestQueueLandingBaseRefusals: a base that failed the final guard is refused
// with a reason that tells a moved base from one whose tip could not be read,
// and nothing is merged. Other refusals keep their reason.
func TestQueueLandingBaseRefusals(t *testing.T) {
	moved, empty := strings.Repeat("f", 40), ""
	for _, tc := range []struct {
		name    string
		tip     *string
		refusal string
		want    queue.LandOutcome
		reason  string
		sends   int
	}{
		{"origin moved", &moved, "", queue.LandRefused, "base-moved", 0},
		{"origin unreadable", &empty, "", queue.LandRefused, "base-unverified", 0},
		{"github moved", nil, "pipeline-vcs: merge-pr: refused reason=base-moved http=200", queue.LandRefused, "base-moved", 1},
		{"github unreadable", nil, "pipeline-vcs: merge-pr: refused reason=base-unverified http=404", queue.LandRefused, "base-unverified", 1},
		{"github base-modified", nil, "pipeline-vcs: merge-pr: refused reason=base-modified http=405", queue.LandRefused, "merge-refused", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, q, _ := newQueueJournal(t)
			j.tip, j.refusal = tc.tip, tc.refusal
			if tc.refusal != "" {
				j.status = landing.ExitRefused
			}
			if _, err := q.Recover(t.Context(), j.member.Base, j.member.Lock); err != nil {
				t.Fatal(err)
			}
			got := q.Land(t.Context(), j.member)
			if got.Outcome != tc.want || got.Reason != tc.reason || j.sends != tc.sends || got.Commit != "" || got.Unfinished {
				t.Fatalf("result %+v, sends=%d; want %v %s", got, j.sends, tc.want, tc.reason)
			}
		})
	}
}

func TestQueueLandingOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status queueLandStatus
		want   queue.LandOutcome
		sends  int
	}{
		{"stale", 0, queue.LandRefused, 0},
		{"batch", 0, queue.LandHeld, 0},
		{"refused", landing.ExitRefused, queue.LandRefused, 1},
		{"limited", landing.ExitRateLimited, queue.LandRateLimited, 1},
		{"verified", 0, queue.LandLanded, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, q, _ := newQueueJournal(t)
			j.status, j.stale, j.unreadable = tc.status, tc.name == "stale", tc.name == "batch"
			j.mergeCommit = strings.Repeat("e", 40)
			if _, err := q.Recover(t.Context(), j.member.Base, j.member.Lock); err != nil {
				t.Fatal(err)
			}
			got := q.Land(t.Context(), j.member)
			if got.Outcome != tc.want || j.sends != tc.sends || j.checks != 1 ||
				tc.want == queue.LandRateLimited && got.RetryAfter <= 0 ||
				tc.want == queue.LandLanded && (got.Commit != j.mergeCommit || got.Unfinished || got.CheckoutFailed) ||
				tc.want == queue.LandHeld && got.Reason != "batch-members-unreadable" {
				t.Fatalf("result %+v, sends=%d checks=%d", got, j.sends, j.checks)
			}
		})
	}
}
