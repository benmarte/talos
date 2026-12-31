package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/router"
)

// The warning is synchronous: change the fixture exactly at a retry boundary,
// without a process, wall-clock delay or race with a polling goroutine.
type onCheckoutWait func(string)

func (f onCheckoutWait) Write(b []byte) (int, error) {
	if s := string(b); strings.HasPrefix(s, "wait-retry ") {
		f(s)
	}
	return len(b), nil
}

func TestInitialCheckoutRetry(t *testing.T) {
	for _, stop := range []bool{false, true} {
		dir, env, _ := processCheckout(t)
		ctx := t.Context()
		e, why := discoverRun(ctx, dir, append(env, "TALOS_RETRY_SLEEP_SCALE=0"), nil)
		if why != "" {
			t.Fatal(why)
		}
		other, err := e.Lanes.TakeCheckout(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Release(ctx)
		p := &runProcess{since: time.Now()}
		defer p.releaseCheckout(ctx)
		waited := false
		p.opt.Stderr = onCheckoutWait(func(line string) {
			if waited || !strings.Contains(line, "sleep=60 reason=checkout-in-use") || !other.Owns() {
				t.Fatalf("lost the writer or waited twice: %s", line)
			}
			waited = true
			if stop {
				err = e.Lanes.RequestStop(ctx)
			} else {
				err = other.Release(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
		})
		if r := p.takeCheckout(ctx, e, false); r.Line != "stop action=wait reason=checkout-in-use" || waited {
			t.Fatalf("opt-out: %+v", r)
		}
		r := p.takeCheckout(ctx, e, true)
		if !waited || stop && (r.Line != "stop reason=stop-requested" || !other.Owns()) ||
			!stop && (r.Line != "" || p.hold == nil || !p.hold.Owns()) {
			t.Fatalf("stop=%v: %+v", stop, r)
		}
	}
}

func parkedCheckout(t *testing.T) (context.Context, *runProcess, *Engine, func(...string) string) {
	t.Helper()
	root, env, git := processCheckout(t)
	dir := filepath.Join(filepath.Dir(root), "lane")
	git("worktree", "add", "-q", "-b", "fix/issue-9-work", dir, "HEAD")
	engineFile(t, dir, ".talos-lane-home", "")
	env = append(env, "TALOS_RETRY_SLEEP_SCALE=0")
	p := &runProcess{root: root, since: time.Now(), driver: &control.Driver{},
		opt: RunOptions{Issue: 9, Lane: "auto", WaitRetry: true, MaxIterations: 2, Stderr: io.Discard}}
	ctx := context.WithValue(t.Context(), checkpointKey{}, p)
	main, why := discoverRun(ctx, root, env, p.warn)
	if why != "" {
		t.Fatal(why)
	}
	p.origin = main.Lanes
	var err error
	p.lane, err = p.origin.ClaimLane(ctx, lanes.ClaimRequest{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.releaseCheckout(ctx) })
	initial, why := discoverRun(ctx, p.lane.Path, env, p.warn)
	if why != "" {
		t.Fatal(why)
	}
	if r := p.takeCheckout(ctx, initial, false); r.Line != "" {
		t.Fatal(r.Line)
	}
	state, err := initial.Lanes.StateDir(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e, remote, why := p.seal(ctx, initial, p.hold.Path, state)
	if why != "" {
		t.Fatal(why)
	}
	p.beginHandoff(p.controlOptions(e, p.hold.Path, state, remote))
	return ctx, p, e, func(args ...string) string { return git(append([]string{"-C", dir}, args...)...) }
}

func parkCI(t *testing.T, ctx context.Context, e *Engine) func(context.Context) error {
	t.Helper()
	resume, err := parkForRetry(ctx, e, router.Action{Kind: router.Wait, Reason: router.WaitCIPending, Issue: 9, PR: 12})
	if err != nil {
		t.Fatal(err)
	}
	return resume
}

func TestParkYieldsBothClaimsAndResumesSameLane(t *testing.T) {
	ctx, p, e, git := parkedCheckout(t)
	resume := parkCI(t, ctx, e)
	if resume == nil || git("branch", "--show-current") != "" || p.origin.InUse(ctx).Held() {
		t.Fatal("park kept a branch or occupied the launch checkout")
	}
	other, err := p.origin.ClaimLane(ctx, lanes.ClaimRequest{Dir: e.Dir, Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release(ctx)
	writer, err := e.Lanes.TakeCheckout(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release(ctx)
	waited := false
	p.opt.Stderr = onCheckoutWait(func(line string) {
		if waited || !strings.Contains(line, "reason=no-free-lane") || !writer.Owns() || !other.Owned(ctx) {
			t.Fatalf("intervening owner displaced: %s", line)
		}
		waited = true
		if err := errors.Join(writer.Release(ctx), other.Release(ctx)); err != nil {
			t.Fatal(err)
		}
	})
	if err := resume(ctx); err != nil || !waited || p.lane.Path != e.Dir || !p.lane.Owned(ctx) || !p.hold.Owns() {
		t.Fatalf("did not take the original checkout back: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(p.page.Dir, "runs", "*.*.pid"))
	if err != nil || len(files) != 0 {
		t.Fatalf("stale parked records: %v %v", files, err)
	}
	resume = parkCI(t, ctx, e)
	engineFile(t, filepath.Dir(p.root), "private/talos.pipeline.json", `{"hooks":{"post_stage":"changed"}}`)
	if resume == nil || !errors.Is(resume(ctx), errParkPolicy) {
		t.Fatal("resumed under a changed command instead of checking the original seal")
	}
}

func TestParkKeepsDirtyAndUnpublishedWork(t *testing.T) {
	ctx, p, e, git := parkedCheckout(t)
	engineFile(t, e.Dir, "mine", "unfinished")
	for _, state := range []string{"untracked", "unpushed"} {
		if state == "unpushed" {
			git("add", "mine")
			git("commit", "-qm", "local work")
		}
		if parkCI(t, ctx, e) != nil || !p.hold.Owns() || !p.lane.Owned(ctx) || git("branch", "--show-current") != "fix/issue-9-work" {
			t.Fatalf("gave away %s work", state)
		}
	}
}

func TestParkCancellationLeavesNextOwnersWorkAlone(t *testing.T) {
	ctx, p, e, git := parkedCheckout(t)
	resume := parkCI(t, ctx, e)
	if resume == nil {
		t.Fatal("clean lane retained")
	}
	git("checkout", "-qb", "fix/issue-17-other")
	engineFile(t, e.Dir, "theirs", "unfinished")
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	p.opt.Stderr = onCheckoutWait(func(string) { cancel() })
	if err := resume(wait); !errors.Is(err, context.Canceled) {
		t.Fatalf("did not wait for dirty lane: %v", err)
	}
	p.leaveLane(ctx, e)
	p.releaseCheckout(ctx)
	data, err := os.ReadFile(filepath.Join(e.Dir, "theirs"))
	if err != nil || string(data) != "unfinished" || git("branch", "--show-current") != "fix/issue-17-other" || git("for-each-ref", "refs/talos/wip") != "" {
		t.Fatal("rescued, detached or changed another issue's work")
	}
	if _, err := os.Lstat(filepath.Join(e.Dir, ".talos-lane-claim")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claimed dirty checkout: %v", err)
	}
}

func TestParkRefusesReplacementWorktreeOfSameRepository(t *testing.T) {
	ctx, p, e, git := parkedCheckout(t)
	resume := parkCI(t, ctx, e)
	if resume == nil {
		t.Fatal("clean lane retained")
	}
	git("-C", p.root, "worktree", "move", e.Dir, e.Dir+"-moved")
	// The lane directory no longer exists, so use the launch checkout.
	r := NewRepository(p.root, e.Env)
	if _, err := r.git(ctx, "worktree", "add", "-q", "-b", "fix/issue-18-new", e.Dir, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := resume(ctx); err == nil {
		t.Fatal("reused a path whose original worktree was retired")
	}
	p.leaveLane(ctx, e)
	p.releaseCheckout(ctx)
	if git("branch", "--show-current") != "fix/issue-18-new" {
		t.Fatal("cleanup detached the replacement checkout")
	}
}
