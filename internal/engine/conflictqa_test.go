package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

// conflictWorld fakes the provider's answers and the mechanical base sync. A
// Git runner is optional: the trusted-inputs proof reads a real checkout, so a
// world without one has no tree proof and can never reuse a verdict.
type conflictWorld struct {
	landing.Git
	landing.Workspace
	landing.Approvals
	git     review.GitRunner // real checkout, nil when the world has no repository
	dir     string
	files   string // conflict-files output
	unread  bool   // conflict-files cannot answer
	syncErr error
	syncs   int

	// The provider's answers for the proof reads: the pull request's head, base
	// and labels, the comment markers that pin each approval, and the checks
	// state. prReadErr fails the read that the trusted-inputs proof relies on.
	head        string
	base        string
	labels      []string
	comments    []string
	checks      []byte
	checksErr   error
	prReadErr   error
	waits       int // pr-checks-required --wait calls

	// Moved by the sync: comments that appear and a checks answer that turns.
	syncComments  []string
	syncChecksErr error
}

func (w *conflictWorld) Do(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	switch verb {
	case "pr-mergeable":
		return []byte("CONFLICTING\n"), queueLandStatus(1)
	case "conflict-files":
		if w.unread {
			return nil, queueLandStatus(2)
		}
		return []byte(w.files), nil
	case "current-user":
		return []byte("talos-bot\n"), nil
	case "view-pr":
		labels := []map[string]string{}
		for _, name := range w.labels {
			labels = append(labels, map[string]string{"name": name})
		}
		out, err := json.Marshal(map[string]any{"headRefOid": w.head, "baseRefName": w.base, "labels": labels})
		return out, err
	case "pr-head":
		return []byte(w.head + "\n"), nil
	case "read-comments":
		if w.prReadErr != nil {
			return nil, w.prReadErr
		}
		rows := []map[string]any{}
		for _, body := range w.comments {
			rows = append(rows, map[string]any{"author": map[string]string{"login": "talos-bot"}, "body": body})
		}
		out, err := json.Marshal(map[string]any{"comments": rows})
		return out, err
	case "pr-checks-required":
		if slices.Contains(args, "--wait") {
			w.waits++
		}
		if w.checksErr != nil {
			return nil, w.checksErr
		}
		if w.checks != nil {
			return w.checks, nil
		}
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected verb %s", verb)
}

func (w *conflictWorld) CommonDir(context.Context) (string, error) { return w.dir, nil }

// SyncBase applies what moves while the sync runs: inputs changed after the
// verdict but before the proof is read again.
func (w *conflictWorld) SyncBase(context.Context, int) error {
	w.syncs++
	w.comments = append(w.comments, w.syncComments...)
	if w.syncChecksErr != nil {
		w.checksErr = w.syncChecksErr
	}
	return w.syncErr
}

func conflictForeground(t *testing.T, w *conflictWorld, issue int) (*foreground, *bytes.Buffer) {
	t.Helper()
	w.dir = t.TempDir()
	cfg := func(key string) (any, bool) {
		if key == "base_branch" {
			return "main", true
		}
		return nil, false
	}
	gate, err := review.NewGate(review.Options{Client: w, Config: cfg, Git: w.git})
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

// qaWorld builds a conflict world whose mechanical base sync succeeds and whose
// provider answers let the trusted-inputs proof run. The pull request owns
// own.go; the QA verdict was earned at the verdict head.
func qaWorld(t *testing.T) (*conflictWorld, string, string, func(...string) string) {
	t.Helper()
	dir, env, git := processCheckout(t)
	commit := func(file, text string) string {
		t.Helper()
		full := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", file)
		return git("rev-parse", "HEAD")
	}
	commit("other.go", "x\n")
	commit("own.go", "l1\nl2\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "-b", "feature")
	verdictHead := commit("own.go", "n1\nl2\n") // the pull request changes own.go

	runner, err := review.OpenGit(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	w := &conflictWorld{
		git: runner, dir: dir, files: "src/app.go\n",
		head: git("rev-parse", "HEAD"), base: "main",
		labels:   []string{"qa:pass"},
		comments: []string{"**Agent:** qa (talos)\n\nPASS\n\n<!-- talos:approval sha=" + verdictHead + " role=qa -->"},
	}
	return w, dir, verdictHead, git
}

// AC2: a base sync that resolves a proven conflict reuses the QA verdict without
// a second QA stage dispatch, because the trusted-inputs proof -- the merged
// tree, spec generation, policy, evidence and required checks -- is unchanged
// for the current revision, and records a concise reuse reason.
func TestBeforeQAReusesVerdictWhenProofHolds(t *testing.T) {
	t.Run("AC2 a synced head whose proof holds reuses the verdict and records why", func(t *testing.T) { beforeQAReusesVerdict(t) })
}

func beforeQAReusesVerdict(t *testing.T) {
	w, _, _, git := qaWorld(t)
	// A base sync that spares the owned file leaves its merged content alone, and
	// moves the head: the verdict head is no longer the current head.
	git("checkout", "-q", "main")
	git("commit", "-q", "--allow-empty", "-m", "base tip moves")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "feature")
	git("merge", "-q", "--no-edit", "main")
	w.head = git("rev-parse", "HEAD")

	f, out := conflictForeground(t, w, 7)
	req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
	s := f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
	if s.Kind != bookkeeping.StepNext {
		t.Errorf("step = %+v, want the verdict reused (next, not dispatched)", s)
	}
	if w.syncs != 1 {
		t.Errorf("syncs = %d, want 1", w.syncs)
	}
	if got := out.String(); !strings.Contains(got, "reason=qa-reused") || !strings.Contains(got, "pr=12") {
		t.Errorf("no concise reuse reason recorded: %q", got)
	}
}

// AC3: a QA verdict is never reused -- and the QA stage is re-dispatched with a
// concise reported reason -- when any trusted input changes or cannot be proven.
// The run fails closed rather than carrying a stale verdict forward.
func TestBeforeQANeverReusesWhenProofBroken(t *testing.T) {
	t.Run("AC3 a broken or unprovable proof revalidates QA with a reason", beforeQANeverReuses)
	t.Run("AC3 no QA verdict revalidates without waiting on CI", func(t *testing.T) {
		w, _, _, _ := qaWorld(t)
		w.comments, w.labels = nil, nil
		f, out := conflictForeground(t, w, 7)
		req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
		f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
		if w.waits != 0 || !strings.Contains(out.String(), "reason=qa-revalidate") {
			t.Errorf("waits = %d, out = %q; want no CI wait and a revalidate", w.waits, out.String())
		}
	})
	t.Run("AC3 an eligible verdict with pending checks yields the lane without waiting", func(t *testing.T) {
		w, _, _, _ := qaWorld(t)
		w.checksErr = queueLandStatus(2)
		f, out := conflictForeground(t, w, 7)
		req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
		f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
		if got := out.String(); w.waits != 0 || strings.Contains(got, "qa-reused") || !strings.Contains(got, "reason=qa-reuse-pending") {
			t.Errorf("waits = %d, out = %q; want a nonblocking pending yield, no reuse", w.waits, got)
		}
	})
	t.Run("AC3 a spent verdict with pending checks revalidates without waiting", func(t *testing.T) {
		w, _, _, _ := qaWorld(t)
		w.checksErr, w.labels = queueLandStatus(2), nil
		f, out := conflictForeground(t, w, 7)
		req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
		f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
		if got := out.String(); w.waits != 0 || !strings.Contains(got, "reason=qa-revalidate") || !strings.Contains(got, "detail=evidence") {
			t.Errorf("waits = %d, out = %q; want an evidence revalidate with no CI wait", w.waits, got)
		}
	})
}

func beforeQANeverReuses(t *testing.T) {
	cases := []struct {
		name  string
		want  string
		apply func(t *testing.T, w *conflictWorld, git func(...string) string)
	}{
		{
			name: "a base dependency changes the merged tree",
			want: "tree",
			apply: func(t *testing.T, w *conflictWorld, git func(...string) string) {
				git("checkout", "-q", "main")
				gitCommit(t, git, "own.go", "l1\nl2\nn3\n")
				git("update-ref", "refs/remotes/origin/main", "HEAD")
				git("checkout", "-q", "feature")
				git("merge", "-q", "--no-edit", "main")
				w.head = git("rev-parse", "HEAD")
			},
		},
		{
			name: "a force-push changes the owned content",
			want: "tree",
			apply: func(t *testing.T, w *conflictWorld, git func(...string) string) {
				git("checkout", "-q", "-B", "pushed", "HEAD")
				gitCommit(t, git, "own.go", "force\n")
				w.head = git("rev-parse", "HEAD")
			},
		},
		{
			name: "a changed policy file brought in by the base",
			want: "policy",
			apply: func(t *testing.T, w *conflictWorld, git func(...string) string) {
				git("checkout", "-q", "main")
				gitCommit(t, git, "talos.pipeline.json", "{\"merge\":{}}\n")
				git("update-ref", "refs/remotes/origin/main", "HEAD")
				git("checkout", "-q", "feature")
				git("merge", "-q", "--no-edit", "main")
				w.head = git("rev-parse", "HEAD")
			},
		},
		{
			name: "a changed spec generation",
			want: "verdict-head", // the new generation no longer judges the old marker
			apply: func(t *testing.T, w *conflictWorld, _ func(...string) string) {
				w.syncComments = []string{"spec: generation=0123456789abcdef0123456789abcdef\n<!-- talos:spec -->"}
			},
		},
		{
			name: "required checks that went red on the synced head",
			want: "required-checks",
			apply: func(t *testing.T, w *conflictWorld, _ func(...string) string) {
				w.syncChecksErr = errors.New("pr-checks-required: failed: test")
			},
		},
		{
			name: "missing evidence",
			want: "evidence",
			apply: func(t *testing.T, w *conflictWorld, _ func(...string) string) {
				w.labels = nil
			},
		},
		{
			name: "an unreadable proof fails closed",
			want: "proof-unreadable",
			apply: func(t *testing.T, w *conflictWorld, _ func(...string) string) {
				w.prReadErr = queueLandStatus(2)
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, _, _, git := qaWorld(t)
			c.apply(t, w, git)
			f, out := conflictForeground(t, w, 7)
			req := prompt.Request{Role: "qa", PR: 12, Issue: 7}
			s := f.beforeQA(t.Context(), Decisions{}, &req, &bookkeeping.StageRun{})
			if s.Kind == "" || s.Kind == bookkeeping.StepNext && strings.Contains(out.String(), "qa-reused") {
				t.Errorf("step = %+v, want the synced head held for CI so QA runs again", s)
			}
			if w.syncs != 1 {
				t.Errorf("syncs = %d, want 1", w.syncs)
			}
			if got := out.String(); !strings.Contains(got, "reason=qa-revalidate") || !strings.Contains(got, "detail="+c.want) {
				t.Errorf("no concise reported reason for %q: %q", c.want, got)
			}
		})
	}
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

func gitCommit(t *testing.T, git func(...string) string, file, text string) {
	t.Helper()
	// The checkout's working directory is the git command's directory, so write
	// the file there and commit it.
	dir := git("rev-parse", "--show-toplevel")
	full := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", file)
}
