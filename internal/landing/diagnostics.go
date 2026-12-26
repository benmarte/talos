package landing

import (
	"context"
	"strings"
	"sync"
)

type noticeKey struct{}

type mergeNotice struct {
	pr string

	mu     sync.Mutex
	closed bool
	branch string
}

// ReportDiagnostic accepts the branch deletion warning for the current
// guarded merge-pr call. Never retain provider stderr, only the branch name.
func ReportDiagnostic(ctx context.Context, line string) bool {
	n, ok := ctx.Value(noticeKey{}).(*mergeNotice)
	if !ok || len(line) > 4096 {
		return false
	}
	ref, ok := strings.CutPrefix(line, "pipeline-vcs: merge-pr: PR #"+n.pr+" merged, but its branch '")
	if !ok {
		return false
	}
	ref, ok = strings.CutSuffix(ref, "' could not be deleted")
	if !ok || !validBranch(ref) {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed || n.branch != "" {
		return false
	}
	n.branch = strings.Clone(ref)
	return true
}

func (n *mergeNotice) finish() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	return n.branch
}
