package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

// conflictWorld fakes the provider's answers and the mechanical base sync.
type conflictWorld struct {
	landing.Git
	landing.Workspace
	landing.Approvals
	dir     string
	files   string // conflict-files output
	unread  bool   // conflict-files cannot answer
	syncErr error
	syncs   int
}

func (w *conflictWorld) Do(_ context.Context, verb string, _ []string, _ []byte) ([]byte, error) {
	switch verb {
	case "pr-mergeable":
		return []byte("CONFLICTING\n"), queueLandStatus(1)
	case "conflict-files":
		if w.unread {
			return nil, queueLandStatus(2)
		}
		return []byte(w.files), nil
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
	return &foreground{e: &Engine{Dir: t.TempDir(), Gate: gate, Landing: s}, opt: RunOptions{Issue: issue, Stdout: out}}, out
}

// A downstream report: a GitHub PR with a real conflict ended every run
// conflict-check-unverified, so neither QA nor the developer's merge-base round
// ever ran. A proven conflict the mechanical sync cannot resolve goes to QA,
// which fails it and hands the developer the merge-base round.
func TestBeforeQAProvenConflictGoesToQA(t *testing.T) {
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
}

// A conflict check that cannot answer still holds: nothing is dispatched on an
// unverified state.
func TestBeforeQAUnverifiedConflictStillHolds(t *testing.T) {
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
			f, _ = conflictForeground(t, w, 7)
			s = f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
			if s.Kind != bookkeeping.StepStop || s.Line != "reason=conflict-check-unverified" || s.Exit != 1 {
				t.Errorf("targeted step = %+v", s)
			}
		})
	}
}
