package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/benmarte/talos/internal/lanes"
)

// CommitDocs is the explicit, hook-respecting write of a docs stage. Keep
// ordinary worktree operations on the hook-free repository. The provider,
// forbidden-files policy and base are the ones resolved for this invocation.
func (e *Engine) CommitDocs(ctx context.Context, pr int, message string, files []string) (head string, changed bool, err error) {
	top, err := e.WorktreeRoot(ctx)
	if err != nil {
		return "", false, err
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return "", false, err
	}
	defer root.Close()
	repo := NewRepository(top, e.Env)
	opts := laneOptions(e, lanes.CommitEnv(e.Env))
	for _, name := range files {
		if name == "" || strings.HasSuffix(name, "/") || strings.Contains("/"+name+"/", "/../") {
			return "", false, fmt.Errorf("unsafe file path: %q", name)
		}
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(e.Lanes.Dir(), path)
		}
		rel, err := filepath.Rel(top, path)
		if err != nil || !gitPath(rel) || !docsEntry(ctx, root, repo, rel) {
			return "", false, fmt.Errorf("not a file of this checkout: %q", name)
		}
		for _, file := range opts.GuardedFiles {
			if !filepath.IsAbs(file) {
				file = filepath.Join(top, file)
			}
			if filepath.Clean(path) == filepath.Clean(file) {
				return "", false, errors.New("cannot commit guarded configuration")
			}
		}
	}
	before, err := repo.Commit(ctx, "HEAD")
	if err != nil {
		return "", false, err
	}
	work, err := lanes.Open(ctx, e.Dir, opts)
	if err != nil {
		return "", false, err
	}
	if err := e.checkRoute(ctx); err != nil {
		return "", false, err
	}
	head, err = work.CommitDocs(ctx, pr, message, files...)
	return head, head != "" && head != before, err
}

// An absent path is allowed only for a deletion of one regular file. A
// deleted directory also matches git ls-files --error-unmatch; treating it as
// a file would stage every deletion below it. Never traverse a linked parent.
func docsEntry(ctx context.Context, root *os.Root, repo *Repository, rel string) bool {
	if strings.HasPrefix(rel, ".talos/") || strings.HasPrefix(rel, ".claude/worktrees/") || strings.HasPrefix(rel, ".git/") {
		return false
	}
	present := false
	for path := rel; path != "."; path = filepath.Dir(path) {
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if path == rel {
			if !info.Mode().IsRegular() {
				return false
			}
			present = true
		}
	}
	if present {
		return true
	}
	entries, err := nulPaths(repo.git(ctx, "ls-files", "--stage", "-z", "--", rel))
	if err != nil || len(entries) != 1 {
		return false
	}
	meta, path, ok := strings.Cut(entries[0], "\t")
	return ok && path == rel && (strings.HasPrefix(meta, "100644 ") || strings.HasPrefix(meta, "100755 "))
}
