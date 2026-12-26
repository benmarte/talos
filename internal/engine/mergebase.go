package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/lanes"
)

// mergebaseAccess is the operator's grant for a standalone merge of the base.
// It is asked again before a generator runs and before the push, so a stage
// identity, a changed policy or another run's lease stops either one.
func (e *Engine) mergebaseAccess(ctx context.Context, pr int, branch string) error {
	if e.mergeReadOnly() {
		return errors.New("result-readonly")
	}
	if err := e.WorktreeAccess(ctx, "mergebase", 0, pr, ""); err != nil {
		return err
	}
	m := rescueBranch.FindStringSubmatch(branch)
	if m == nil {
		return nil
	}
	issue, err := strconv.Atoi(m[1])
	if err != nil {
		return errors.New("unreadable issue branch")
	}
	if err := e.WorktreeAccess(ctx, "mergebase", issue, pr, ""); err != nil {
		return err
	}
	held, err := e.worktreeLeased(issue)
	if err != nil {
		return err
	}
	if held {
		return errors.New("issue is leased by another run")
	}
	return nil
}

// Mergebase merges the base into one pull request's branch when every conflict
// has a mechanical resolution, and returns the exact commit that it pushed.
func (e *Engine) Mergebase(ctx context.Context, pr int, policy landwork.Policy) (landwork.Receipt, error) {
	check := func(ctx context.Context, branch string) error { return e.mergebaseAccess(ctx, pr, branch) }
	if err := check(ctx, ""); err != nil {
		return landwork.Receipt{}, err
	}
	w := landwork.New(e.Lanes, e.Config, e.Provider, e.Board, e.Env)
	if decisionKey(e.Config, "merge.generate_command") != "" {
		w.Regenerate = e.regenerateTree
	}
	return w.Sync(ctx, pr, policy, check)
}

// RegenerateCandidate commits what merge.generate_command writes for a merge
// queue's candidate. The command runs in a separate worktree on a copy of the
// candidate's index, so a failed or refused generation leaves dir as it was.
func (e *Engine) RegenerateCandidate(ctx context.Context, dir string, pr int, policy landwork.Policy) error {
	if err := e.mergebaseAccess(ctx, pr, ""); err != nil {
		return err
	}
	dir, err := e.candidateDir(ctx, dir)
	if err != nil {
		return err
	}
	wt := candidate{dir, append(lanes.GitEnv(e.Env), "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1")}
	dirty, err := nulPaths(wt.git(ctx, "ls-files", "--modified", "--others", "--exclude-standard", "-z"))
	if err != nil {
		return err
	}
	if len(dirty) != 0 {
		return fmt.Errorf("%w: candidate has uncommitted changes, first %q", landwork.ErrNotMechanical, dirty[0])
	}
	// The index, not HEAD, is the merged tree: it may already hold resolved
	// paths. write-tree also refuses an index with unresolved conflicts.
	head, before, err := wt.pin(ctx)
	if err != nil {
		return err
	}
	// Name the whole allowlist: the queue checks each entry against the policy
	// it reads for itself, before it runs anything.
	after, err := e.regenerateTree(ctx, pr, head, before, policy.Paths())
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", landwork.ErrNotMechanical, err)
	}
	if err := e.mergebaseAccess(ctx, pr, ""); err != nil {
		return err
	}
	if h, tree, err := wt.pin(ctx); err != nil || h != head || tree != before {
		return errors.New("candidate changed during generation")
	}
	if tree, err := wt.oid(ctx, "rev-parse", "--verify", head+"^{tree}"); err != nil || tree == after {
		return err
	}
	// Two-tree read: refuses to replace a file that was edited meanwhile.
	if _, err := wt.git(ctx, "read-tree", "-m", "-u", before, after); err != nil {
		return err
	}
	_, err = wt.git(ctx, "-c", "user.name=talos-queue", "-c", "user.email=talos@local", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "queue: #"+strconv.Itoa(pr)+" regenerated")
	if err != nil {
		undo := context.WithoutCancel(ctx)
		if h, tree, pinErr := wt.pin(undo); pinErr == nil && h == head && tree == after {
			_, undoErr := wt.git(undo, "read-tree", "-m", "-u", after, before)
			err = errors.Join(err, undoErr)
		}
		return err
	}
	if tree, err := wt.oid(ctx, "rev-parse", "--verify", "HEAD^{tree}"); err != nil || tree != after {
		return errors.New("committed candidate differs from the generated tree")
	}
	return nil
}

// candidateDir accepts only a detached linked worktree of this repository that
// belongs to no issue. The operator's checkout and a stage's worktree hold
// somebody's work, and a path outside the repository is not a candidate.
func (e *Engine) candidateDir(ctx context.Context, dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(e.Dir, dir)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errors.New("candidate worktree not found")
	}
	trees, err := e.Lanes.Worktrees(ctx)
	if err != nil {
		return "", err
	}
	for _, tree := range trees {
		path, err := filepath.EvalSymlinks(tree.Path)
		if err != nil || path != dir {
			continue
		}
		if tree.Main || tree.Branch != "" || tree.Issue != 0 || dir == e.Lanes.Dir() {
			return "", errors.New("not a detached candidate worktree")
		}
		return dir, nil
	}
	return "", errors.New("not a worktree of this repository")
}

type candidate struct {
	dir string
	env []string
}

func (c candidate) git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = c.dir, c.env
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("candidate: git failed: %w", err)
	}
	return out, nil
}

func (c candidate) oid(ctx context.Context, args ...string) (string, error) {
	out, err := c.git(ctx, args...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSuffix(string(out), "\n")
	if !objectID.MatchString(id) {
		return "", errors.New("candidate: invalid object ID")
	}
	return id, nil
}

func (c candidate) pin(ctx context.Context) (head, tree string, err error) {
	if head, err = c.oid(ctx, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return "", "", err
	}
	tree, err = c.oid(ctx, "write-tree")
	return head, tree, err
}
