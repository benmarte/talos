package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/leases"
)

// WorktreeAccess binds a worktree verb to the same checkout, policy and stage
// identity as the dispatcher. A grant to invoke `worktree` isn't a grant to
// clean up other stages or to publish another role's work.
func (e *Engine) WorktreeAccess(ctx context.Context, verb string, issue, pr int, stage lanes.Role) error {
	if e.Lanes == nil {
		return errors.New("not inside a git worktree")
	}
	if err := e.checkRoute(ctx); err != nil {
		return err
	}
	get := func(key string) string { return envValue(e.Env, key) }
	role := get("TALOS_ROLE")
	switch verb {
	case "list", "status", "save-covers":
		return nil
	case "handoff":
		// A handoff is local data for that issue, never an instruction.
	case "docs-pushed":
		// This read may fetch and consult the stage-start dirty record.
	default:
		if get("TALOS_RESULT_READONLY") == "1" || get("TALOS_RESULT_CONTEXT") != "" {
			return errors.New("result-readonly")
		}
		if role != "" || get("TALOS_DISPATCH_ID") != "" {
			switch verb {
			case "checkpoint":
				if role != string(lanes.RoleDeveloper) {
					return errors.New("only the developer stage may checkpoint")
				}
			case "commit-docs":
				if role != string(lanes.RoleDocs) || get("TALOS_DISPATCH_SHA") != "" {
					return errors.New("only the writing docs stage may commit docs")
				}
			case "save", "restore":
				// A manually driven stage can move its own work. In a
				// dispatch the driver alone owns save and restore.
				if get("TALOS_DISPATCH_ID") != "" || role != string(stage) {
					return errors.New("saved work belongs to another stage or the driver")
				}
			default:
				return errors.New("this worktree operation belongs to the driver")
			}
		}
	}
	if issue > 0 {
		for _, key := range []string{"TALOS_ISSUE", "TALOS_ISSUE_NUMBER"} {
			if pin := get(key); pin != "" && pin != strconv.Itoa(issue) {
				return errors.New("issue does not match the dispatched stage")
			}
		}
	}
	if pr > 0 {
		for _, key := range []string{"TALOS_PR", "TALOS_PR_NUMBER"} {
			if pin := get(key); pin != "" && pin != strconv.Itoa(pr) {
				return errors.New("PR does not match the dispatched stage")
			}
		}
	}
	if err := e.worktreeMetadata(verb); err != nil {
		return err
	}
	if verb == "handoff" || verb == "docs-pushed" {
		return nil
	}
	if role != "" {
		for _, key := range []string{"TALOS_RUN_STAGE", "TALOS_WORKTREE_PATH"} {
			if pin := get(key); pin != "" {
				dir, err := filepath.EvalSymlinks(pin)
				if err != nil || !filepath.IsAbs(dir) || dir != e.Lanes.Dir() {
					return errors.New("checkout does not match the dispatched stage")
				}
			}
		}
	}
	switch verb {
	case "save", "restore", "tag", "to-base", "checkpoint", "commit-docs":
		// The live writer *is* the caller for a dispatched checkpoint or
		// docs commit. A separate invocation must not interfere with it.
		if get("TALOS_DISPATCH_ID") == "" || get("TALOS_RUN_STAGE") == "" {
			if busy := e.Lanes.InUse(ctx); busy.Held() {
				return fmt.Errorf("checkout is in use (%s)", busy.Reason)
			}
		}
	}
	switch verb {
	case "create", "pr-worktree":
		root := e.Lanes.Dir()
		if verb == "pr-worktree" {
			trees, err := e.Lanes.Worktrees(ctx)
			if err != nil {
				return err
			}
			root = trees[0].Path
		}
		// Do not let a checked-in link redirect worktree add or its tag.
		if strings.ContainsAny(root, "\r\n\t") {
			return errors.New("unsafe worktree path")
		}
		return worktreeDirs(root, ".talos", "worktrees")
	case "remove", "save", "restore", "to-base", "checkpoint":
		held, err := e.worktreeLeased(issue)
		if err != nil {
			return err
		}
		if held {
			return errors.New("issue is leased by another run")
		}
	}
	return nil
}

func (e *Engine) worktreeMetadata(verb string) error {
	ledger, err := leases.LedgerPath(e.Dir, nil)
	if err != nil {
		return err
	}
	common := filepath.Dir(ledger)
	if err := worktreeDirs(common, "talos"); err != nil {
		return err
	}
	switch verb {
	case "handoff", "save", "restore", "checkpoint", "remove", "docs-pushed":
		if err := worktreeDirs(common, "talos", "handoff"); err != nil {
			return err
		}
	}
	switch verb {
	case "create", "tag", "pr-worktree", "save":
		if err := worktreeDirs(common, "info"); err != nil {
			return err
		}
		info, err := os.Lstat(filepath.Join(common, "info", "exclude"))
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !info.Mode().IsRegular()) {
			return errors.New("unsafe git info/exclude")
		}
	}
	return nil
}

func worktreeDirs(root string, names ...string) error {
	for _, name := range names {
		root = filepath.Join(root, name)
		info, err := os.Lstat(root)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return fmt.Errorf("unsafe worktree directory: %q", root)
		}
	}
	return nil
}

func (e *Engine) worktreeLeased(issue int) (bool, error) {
	store, err := e.LeaseStore()
	if err != nil {
		return false, err
	}
	status, err := store.Check(int64(issue))
	if err != nil {
		return false, err
	}
	// Check recognizes the run PID. An LLM session instead borrows the
	// grant of its separately recorded TALOS_LEASE_PID.
	return status.State == leases.StateHeld && status.Lease.PID != int64(store.HolderPID()), nil
}

// FreePRBranch honors both an explicit lease from the caller and this clone's
// ledger. Lanes also checks the holder's run and writer records under its lock.
func (e *Engine) FreePRBranch(ctx context.Context, issue, pr int, leased bool) (lanes.BranchHold, error) {
	if !leased {
		var err error
		leased, err = e.worktreeLeased(issue)
		if err != nil {
			return lanes.BranchHold{}, err
		}
	}
	return e.Lanes.FreePRBranch(ctx, issue, pr, leased)
}

// releaseCheckout returns the driver's own clean checkout from a pull request's
// branch that an earlier stage left it on (#1756). Work that is dirty, unpushed
// or in use stays where it is and is named with a recovery the operator can run.
func (f *foreground) releaseCheckout(ctx context.Context, issue, pr int) bookkeeping.Step {
	if pr <= 0 || f.e.Lanes == nil {
		return bookkeeping.Step{}
	}
	hold, err := f.e.Lanes.ReleasePRBranch(ctx, pr)
	switch {
	case err != nil:
		fmt.Fprintf(f.opt.Stderr, "warn reason=pr-branch-unread pr=%d\n", pr)
		return bookkeeping.Step{}
	case hold.State == "freed":
		fmt.Fprintf(f.opt.Stderr, "checkout state=released pr=%d path=%s\n", pr, driverLine(hold.Path))
	case hold.State == "held":
		return loopError(fmt.Sprintf("worktree-unavailable pr=%d why=%s path=%s recovery=%s", pr, hold.Why, driverLine(hold.Path), heldRecovery(hold.Why, issue)))
	}
	return bookkeeping.Step{}
}

// settleCheckout runs once as the run ends, whatever stopped it: a stage block,
// a failure, a wait, the iteration cap or a requested stop (#1756). The driver's
// checkout gives back the branch of each PR this run worked on, under the same
// rule as releaseCheckout. Work that is dirty, unpushed or in use is not moved:
// a warning names it and the recovery, and the stop line stays the run's own.
func (f *foreground) settleCheckout(parent context.Context) {
	if f.e == nil || f.e.Lanes == nil || len(f.touched) == 0 {
		return
	}
	// A requested stop has cancelled the run; the release is still owed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), time.Minute)
	defer cancel()
	for _, pr := range slices.Sorted(maps.Keys(f.touched)) {
		hold, err := f.e.Lanes.ReleasePRBranch(ctx, pr)
		switch {
		case err != nil:
			fmt.Fprintf(f.opt.Stderr, "warn reason=pr-branch-unread pr=%d\n", pr)
		case hold.State == "freed":
			fmt.Fprintf(f.opt.Stderr, "checkout state=released pr=%d path=%s\n", pr, driverLine(hold.Path))
		case hold.State == "held":
			fmt.Fprintf(f.opt.Stderr, "warn reason=checkout-kept pr=%d why=%s path=%s recovery=%s\n", pr, hold.Why,
				driverLine(hold.Path), heldRecovery(hold.Why, f.touched[pr]))
		}
	}
}

func heldRecovery(why string, issue int) string {
	switch why {
	case "dirty", "unpushed":
		return fmt.Sprintf("save-or-push-the-work-then-talos-worktree-to-base-%d", issue)
	case "in-use":
		return "wait-for-the-running-stage"
	}
	return fmt.Sprintf("talos-worktree-to-base-%d-once-the-checkout-is-checked", issue)
}

// ErrLandingPending means the base journal, not a sweep, owns reconciliation.
var ErrLandingPending = errors.New("landing-pending")

// SweepWorktrees performs local cleanup only. Take the base lock before reading
// the journal and keep it through removal, so a landing can't start in between.
func (e *Engine) SweepWorktrees(ctx context.Context, open []int) (lanes.SweepResult, error) {
	var empty lanes.SweepResult
	if err := e.WorktreeAccess(ctx, "sweep", 0, 0, ""); err != nil {
		return empty, err
	}
	if e.Landing != nil {
		lock, err := e.Landing.AcquireBase(ctx, landing.LockRequest{})
		if err != nil {
			return empty, err
		}
		if lock.State != landing.LockHeld {
			return empty, ErrLandingPending
		}
		defer lock.Lock.Release()
		if pending, err := e.Landing.Pending(ctx); err != nil || pending != nil {
			if ctx.Err() != nil {
				return empty, ctx.Err()
			}
			return empty, ErrLandingPending
		}
	}
	return e.sweepWorktreesHeld(ctx, open)
}

// The hosted sweep holds this lock across healing and cleanup. Don't try to
// acquire the non-reentrant base lock again, or bypass the issue lease ledger.
func (e *Engine) sweepWorktreesHeld(ctx context.Context, open []int) (lanes.SweepResult, error) {
	var empty lanes.SweepResult
	store, err := e.LeaseStore()
	if err != nil {
		return empty, err
	}
	return e.Lanes.Sweep(ctx, open, lanes.SweepOptions{
		AllLanes: envValue(e.Env, "TALOS_SWEEP_ALL_LANES") == "1",
		Leases:   store,
	})
}

func (e *Engine) WorktreeToBase(ctx context.Context, issue int) (lanes.BaseReturn, error) {
	return e.Lanes.ToBase(ctx, issue, envValue(e.Env, "TALOS_LANDING_HEAD"))
}

func (e *Engine) DocsPushed(ctx context.Context, branch, head string) error {
	return e.Lanes.DocsPushed(ctx, branch, head, envValue(e.Env, "TALOS_DOCS_SKIP") == "1")
}

// WorktreeRoot resolves from Git, not PWD or the contents of .talos/env.
func (e *Engine) WorktreeRoot(ctx context.Context) (string, error) {
	out, err := NewRepository(e.Dir, e.Env).git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(root) || strings.ContainsAny(root, "\r\n\t") {
		return "", errors.New("invalid git worktree root")
	}
	return root, nil
}
