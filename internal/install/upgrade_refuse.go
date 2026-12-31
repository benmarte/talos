package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/projectmap"
)

// Only dormant project state can be left in place during a native update.
// Live runs and admission work always prevent a finishing upgrade.
type upgradeWork struct {
	reasons []string
	busy    bool
}

// blockers lists the work in progress that an upgrade or a rollback must not
// run under, using the readers the runs themselves use: v0.29.0 and native
// Talos keep runs, admission slots and the project map in the same files. An
// error is state that cannot be read, which refuses as well: what cannot be
// read cannot be shown to be finished. liveOnly checks running work only.
func blockers(ctx context.Context, home string, env []string, liveOnly bool) (upgradeWork, error) {
	var work upgradeWork
	// Scanning registered checkouts can be slow. Check live locks after
	// that scan, close to the decision to switch the program.
	if !liveOnly {
		lanes, err := laneBlockers(ctx, home, env)
		if err != nil {
			return work, err
		}
		work.reasons = lanes
	}
	if err := work.checkRuns(home, liveOnly); err != nil {
		return work, err
	}
	dir := (Options{Env: env}).env("TALOS_ADMISSION_DIR")
	if dir == "" {
		dir = filepath.Join(home, "admission")
	}
	held, err := admissionBlockers(dir, liveOnly)
	if err != nil {
		return work, err
	}
	work.busy = work.busy || len(held) != 0
	work.reasons = append(work.reasons, held...)
	return work, nil
}

// checkRuns reads every run the run-control index names: live ones, ones
// that never wrote their end, and ended ones that can still be resumed.
func (work *upgradeWork) checkRuns(home string, liveOnly bool) error {
	base := filepath.Join(home, "run-control")
	if _, err := os.Lstat(base); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("the run records in %s cannot be read (%v)", base, err)
	}
	ids := map[string]bool{} // id -> listed as active
	entries, err := os.ReadDir(filepath.Join(base, "active"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the live-run index in %s cannot be read (%v)", base, err)
	}
	for _, e := range entries {
		ids[e.Name()] = true
	}
	recent, err := os.ReadFile(filepath.Join(base, "recent"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the recent-run index in %s cannot be read (%v)", base, err)
	}
	for _, id := range strings.Fields(string(recent)) {
		if _, ok := ids[id]; !ok {
			ids[id] = false
		}
	}
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	store := control.Store{Home: home}
	for _, id := range keys {
		rec, err := store.Status(id)
		if err != nil {
			if !ids[id] && errors.Is(err, fs.ErrNotExist) {
				continue // an ended run whose record was pruned
			}
			return fmt.Errorf("the run record %s cannot be read (%v)", filepath.Join(base, id), err)
		}
		where := fmt.Sprintf("run %s (issue %d, stage %s, %s)", id, rec.Issue, rec.Stage, rec.Worktree)
		// A result can precede watcher shutdown, and terminal markers
		// can hide the lock in the displayed status. Wait for release.
		held := rec.Status == control.StatusRunning || rec.Status == control.StatusStopRequested
		if !held {
			held, err = lockHeld(filepath.Join(base, id, "live"))
			if err != nil {
				return fmt.Errorf("the watcher lock for %s cannot be read (%w)", where, err)
			}
		}
		switch {
		case held:
			work.busy = true
			work.reasons = append(work.reasons, "live "+where)
		case liveOnly:
		case rec.Status == control.StatusStale || rec.Status == control.StatusStopFailed || rec.Status == control.StatusInterrupted:
			work.reasons = append(work.reasons, fmt.Sprintf("unfinished %s: %s", where, rec.Status))
		default:
			if _, _, err := store.Resume(id); err == nil {
				work.reasons = append(work.reasons, "resumable "+where+": talos run --resume can still go on with it")
			} else if !errors.Is(err, control.ErrNotResumable) {
				return fmt.Errorf("the resume record for %s cannot be read (%w)", where, err)
			}
		}
	}
	return nil
}

// admissionBlockers finds verification commands that hold a slot or wait in
// the admission queue. A slot or ticket is held by a kernel lock while its
// command lives; a shared lock is only tried, never kept, and nothing is
// created.
func admissionBlockers(dir string, liveOnly bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the admission queue in %s cannot be read (%v)", dir, err)
	}
	var found []string
	for _, e := range entries {
		name := e.Name()
		slot, ticket := strings.HasPrefix(name, "slot."), strings.HasPrefix(name, "ticket.")
		if !slot && !ticket {
			continue
		}
		held, err := lockHeld(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("the admission file %s cannot be read (%v)", filepath.Join(dir, name), err)
		}
		switch {
		case held && slot:
			found = append(found, "a verification command holds the admission slot "+filepath.Join(dir, name))
		case held:
			found = append(found, "a verification command waits in the admission queue: "+filepath.Join(dir, name))
		case ticket && !liveOnly:
			found = append(found, "a pending admission queue item: "+filepath.Join(dir, name))
		}
	}
	return found, nil
}

func lockHeld(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // gone since the listing
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// A moved checkout or pruned worktree is harmless. Any other lookup
// failure leaves its work unaccounted for, including a non-directory.
func checkoutPresent(path string) (bool, error) {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.IsDir() {
		return false, syscall.ENOTDIR
	}
	return true, nil
}

// laneBlockers looks at every checkout of the project map: a worktree of the
// repository other than the main one (a lane home, an issue or agent branch)
// with changes, and an issue or agent branch worktree whose commits are not
// on the base branch, are work that is not merged yet.
func laneBlockers(ctx context.Context, home string, env []string) ([]string, error) {
	entries, err := projectmap.Entries(home)
	if err != nil {
		return nil, fmt.Errorf("the project map in %s cannot be read (%v)", filepath.Join(home, "maps"), err)
	}
	slugs := make([]string, 0, len(entries))
	for slug := range entries {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	var found []string
	for _, slug := range slugs {
		root := entries[slug].Root
		if root == "" {
			continue
		}
		if present, err := checkoutPresent(root); err != nil {
			return nil, fmt.Errorf("the checkout %s of %s cannot be read (%w)", root, slug, err)
		} else if !present {
			continue
		}
		opts := lanes.Options{Env: env}
		repo, err := lanes.Open(ctx, root, opts)
		if err != nil {
			return nil, fmt.Errorf("the checkout %s of %s cannot be read (%v)", root, slug, err)
		}
		trees, err := repo.Worktrees(ctx)
		if err != nil {
			return nil, fmt.Errorf("the worktrees of %s cannot be listed (%v)", root, err)
		}
		listing, err := repo.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("the worktrees of %s cannot be listed (%v)", root, err)
		}
		branchTree := map[string]bool{}
		for _, w := range listing.Worktrees {
			branchTree[w.Path] = true
		}
		for _, w := range trees {
			if w.Main {
				continue
			}
			if present, err := checkoutPresent(w.Path); err != nil {
				return nil, fmt.Errorf("the lane worktree %s cannot be read (%w)", w.Path, err)
			} else if !present {
				continue
			}
			lane, err := lanes.Open(ctx, w.Path, opts)
			if err != nil {
				return nil, fmt.Errorf("the lane worktree %s cannot be read (%v)", w.Path, err)
			}
			dirty, err := lane.Dirty(ctx)
			if err != nil {
				return nil, fmt.Errorf("the lane worktree %s cannot be read (%v)", w.Path, err)
			}
			if len(dirty) > 0 {
				found = append(found, fmt.Sprintf("the lane worktree %s has %d uncommitted change(s)", w.Path, len(dirty)))
				continue
			}
			if !branchTree[w.Path] || w.Head == "" {
				continue
			}
			merged, base, err := mergedInto(ctx, root, w.Head, env)
			if err != nil {
				return nil, fmt.Errorf("could not tell whether the lane worktree %s is merged (%v)", w.Path, err)
			}
			if !merged {
				found = append(found, fmt.Sprintf("the lane worktree %s (branch %s) has commits that are not on %s", w.Path, w.Branch, base))
			}
		}
	}
	return found, nil
}

// mergedInto reports whether head is on the base branch: origin's default
// branch, else a local main or master. No base found counts as not merged.
func mergedInto(ctx context.Context, root, head string, env []string) (bool, string, error) {
	git := func(args ...string) (string, int, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-C", root}, args...)...)
		cmd.Env = env
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", exit.ExitCode(), nil
		}
		return strings.TrimSpace(string(out)), 0, err
	}
	base, code, err := git("symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if err != nil {
		return false, "", err
	}
	if code != 0 || base == "" {
		base = ""
		for _, name := range []string{"refs/heads/main", "refs/heads/master"} {
			if _, code, err := git("rev-parse", "--verify", "-q", name); err != nil {
				return false, "", err
			} else if code == 0 {
				base = name
				break
			}
		}
	}
	if base == "" {
		return false, "a base branch (none was found)", nil
	}
	_, code, err = git("merge-base", "--is-ancestor", head, base)
	if err != nil {
		return false, base, err
	}
	switch code {
	case 0:
		return true, base, nil
	case 1:
		return false, base, nil
	}
	return false, base, fmt.Errorf("git merge-base exited %d", code)
}
