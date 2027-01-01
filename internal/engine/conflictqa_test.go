package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

// defaultConflictHead is the pr-head the fixture answers when the run recorded
// no head of its own.
const defaultConflictHead = "0123456789abcdef0123456789abcdef01234567"

// conflictWorld fakes the provider's answers and the mechanical base sync.
type conflictWorld struct {
	landing.Git
	landing.Workspace
	landing.Approvals
	dir      string
	files    string // conflict-files output
	unread   bool   // conflict-files cannot answer
	mergeOut string // pr-mergeable output when it does not answer CONFLICTING
	mergeErr error  // pr-mergeable failure status
	head     string // pr-head answer; empty answers defaultConflictHead
	syncErr  error
	syncs    int
}

func (w *conflictWorld) Do(_ context.Context, verb string, _ []string, _ []byte) ([]byte, error) {
	switch verb {
	case "pr-mergeable":
		if w.mergeErr != nil {
			return []byte(w.mergeOut), w.mergeErr
		}
		return []byte("CONFLICTING\n"), queueLandStatus(1)
	case "conflict-files":
		if w.unread {
			return nil, queueLandStatus(2)
		}
		return []byte(w.files), nil
	case "pr-head":
		head := w.head
		if head == "" {
			head = defaultConflictHead
		}
		return []byte(head + "\n"), nil
	}
	return nil, fmt.Errorf("unexpected verb %s", verb)
}

func (w *conflictWorld) CommonDir(context.Context) (string, error) { return w.dir, nil }

func (w *conflictWorld) SyncBase(context.Context, int) error { w.syncs++; return w.syncErr }

func conflictForeground(t *testing.T, w *conflictWorld, issue int) (*foreground, *bytes.Buffer) {
	t.Helper()
	w.dir = t.TempDir()
	cfg := func(key string) (any, bool) {
		if key == "base_branch" {
			return "main", true
		}
		return nil, false
	}
	gate, err := review.NewGate(review.Options{Client: w, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	s, err := landing.New(landing.Options{Client: w, Git: w, Approvals: w, Workspace: w, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	dir := t.TempDir()
	c, err := config.Load(t.Context(), dir, []string{
		"HOME=" + dir,
		"PATH=/usr/bin:/bin",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &foreground{e: &Engine{Dir: dir, Gate: gate, Landing: s, Config: c}, opt: RunOptions{Issue: issue, Stdout: out}}, out
}

// A downstream report: a GitHub PR with a real conflict ended every run
// conflict-check-unverified, so neither QA nor the developer's merge-base round
// ever ran. A proven conflict the mechanical sync cannot resolve goes to QA,
// which fails it and hands the developer the merge-base round.
func TestBeforeQAProvenConflictGoesToQA(t *testing.T) {
	t.Run("AC4 a proven conflict the sync cannot resolve goes to QA", func(t *testing.T) {
		for _, syncErr := range []error{
			fmt.Errorf("%w: src/app.go", landwork.ErrNotMechanical),
			errors.New("merge failed"),
		} {
			for _, issue := range []int{0, 7} {
				t.Run(fmt.Sprintf("%v issue=%d", syncErr, issue), func(t *testing.T) {
					w := &conflictWorld{files: "src/app.go\n", syncErr: syncErr}
					f, out := conflictForeground(t, w, issue)
					req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
					s := f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
					if s.Kind != "" {
						t.Errorf("step = %+v, want QA dispatched", s)
					}
					if w.syncs != 1 {
						t.Errorf("syncs = %d, want 1", w.syncs)
					}
					if strings.Contains(out.String(), "conflict-check-unverified") {
						t.Errorf("held: %q", out.String())
					}
				})
			}
		}
	})
}

// A conflict check that cannot answer still holds: nothing is dispatched on an
// unverified state, and the PR branch is never written on missing evidence.
func TestBeforeQAUnverifiedConflictStillHolds(t *testing.T) {
	t.Run("AC1 an unread conflict-files read holds without a base sync", func(t *testing.T) {
		for _, syncErr := range []error{fmt.Errorf("%w: x", landwork.ErrNotMechanical), errors.New("merge failed")} {
			t.Run(fmt.Sprint(syncErr), func(t *testing.T) {
				w := &conflictWorld{unread: true, syncErr: syncErr}
				f, out := conflictForeground(t, w, 0)
				req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
				s := f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
				if s.Kind != bookkeeping.StepNext {
					t.Errorf("untargeted step = %+v, want next", s)
				}
				if got, want := out.String(), "warn reason=issue-held issue=7 hold=transient detail=conflict-check-unverified\n"; got != want {
					t.Errorf("output = %q, want %q", got, want)
				}
				if w.syncs != 0 {
					t.Errorf("syncs = %d, want 0", w.syncs)
				}
				f, _ = conflictForeground(t, w, 7)
				s = f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
				if s.Kind != bookkeeping.StepStop || s.Line != "reason=conflict-check-unverified" || s.Exit != 1 {
					t.Errorf("targeted step = %+v", s)
				}
			})
		}
	})
}

// AC2: a pr-mergeable failure that is not a confirmed CONFLICTING answer is
// not a conflict: the issue holds and no base sync is issued.
func TestBeforeQANonConflictMergeableFailureHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		err  error
	}{
		{"unread", "UNKNOWN\n", queueLandStatus(2)},
		{"failure without the answer", "ERROR\n", queueLandStatus(1)},
	} {
		t.Run("AC2 "+tc.name, func(t *testing.T) {
			w := &conflictWorld{files: "src/app.go\n", mergeOut: tc.out, mergeErr: tc.err}
			f, out := conflictForeground(t, w, 0)
			req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
			s := f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
			if s.Kind != bookkeeping.StepNext {
				t.Errorf("step = %+v, want next", s)
			}
			if got, want := out.String(), "warn reason=issue-held issue=7 hold=transient detail=conflict-check-unverified\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			if w.syncs != 0 {
				t.Errorf("syncs = %d, want 0", w.syncs)
			}
		})
	}
}

// AC3: a conflict proven against a head that differs from the head the run
// recorded drives no base sync and stops the run; a run that recorded no head
// is treated as unchanged.
func TestBeforeQAConflictOnMovedHeadStops(t *testing.T) {
	t.Run("AC3 a head that moved since the run recorded it", func(t *testing.T) {
		w := &conflictWorld{files: "src/app.go\n"}
		f, _ := conflictForeground(t, w, 0)
		req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
		run := bookkeeping.StageRun{Head: "fedcba9876543210fedcba9876543210fedcba98"}
		s := f.beforeQA(t.Context(), Decisions{}, &req, &run)
		if s.Kind != bookkeeping.StepFail || s.Failure != "head-moved" {
			t.Errorf("step = %+v, want the head-moved dispatch failure", s)
		}
		if w.syncs != 0 {
			t.Errorf("syncs = %d, want 0", w.syncs)
		}
	})
	t.Run("AC3 a run that recorded no head is unchanged", func(t *testing.T) {
		w := &conflictWorld{files: "src/app.go\n", syncErr: fmt.Errorf("%w: src/app.go", landwork.ErrNotMechanical)}
		f, _ := conflictForeground(t, w, 0)
		req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
		s := f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
		if s.Kind != "" {
			t.Errorf("step = %+v, want QA dispatched", s)
		}
		if w.syncs != 1 {
			t.Errorf("syncs = %d, want 1", w.syncs)
		}
	})
}