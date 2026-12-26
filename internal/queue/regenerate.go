package queue

import (
	"context"
	"errors"
	"strings"
)

// RegenerateTree applies the same generator, allowlist and checks as a queue
// cut. The caller has already merged the two snapshots in a private index,
// taking the base's copy of each unresolved generated path. Never push here.
func (q *Queue) RegenerateTree(ctx context.Context, pr int, head, tree string, paths []string) (string, error) {
	if !isSHA(head) || !isSHA(tree) || pr <= 0 || len(paths) == 0 {
		return "", errNotMechanical
	}
	r := runner{session: q.session()}
	common, ok := r.git.commonDir(ctx)
	if !ok {
		return "", errors.New("cannot resolve generator worktree lock")
	}
	r.common = common
	rules, err := r.mergeRules(ctx)
	if err != nil {
		return "", err
	}
	if rules.code != 0 || len(rules.generated) == 0 {
		return "", errNotMechanical
	}
	for _, path := range paths {
		if !matchesAny(path, rules.generated) || matchesAny(strings.ToLower(path), rules.forbidden) {
			return "", errNotMechanical
		}
	}
	dir, ok := r.addWorktree(ctx, "talos-regenerate-", head)
	defer r.cleaning(ctx, func(cctx context.Context) { r.removeWorktree(cctx, dir) })
	if !ok {
		return "", errors.New("cannot create generator worktree")
	}
	wt := r.git.at(dir)
	if !wt.ok(ctx, "read-tree", "--reset", "-u", tree) {
		return "", errors.New("cannot prepare generator worktree")
	}
	if err := r.regenerate(ctx, dir, pr, false); err != nil {
		return "", err
	}
	final, code := wt.run(ctx, "write-tree")
	if code != 0 || !isSHA(final) {
		return "", errors.New("cannot pin generated tree")
	}
	return final, nil
}
