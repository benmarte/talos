package lanes

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Unlike an unavailable open-PR list, a failed merged-PR read protects
// only the branch being checked. A tip on origin/main needs no such read.
type jTailMerges struct {
	*fakeProvider
	lookups []int
}

func (p *jTailMerges) MergedPRs(_ context.Context, issue int) ([]PullRequest, error) {
	p.lookups = append(p.lookups, issue)
	switch issue {
	case 6:
		return nil, errors.New("merged PRs unavailable")
	case 7:
		return []PullRequest{{Branch: "feat/issue-7-no-head"}}, nil
	default:
		return nil, nil
	}
}

func TestRetiredJTailSweepKeepsUnprovenBranches(t *testing.T) {
	f := newFixture(t)
	f.provider.open = []string{issueBranch}
	provider := &jTailMerges{fakeProvider: &f.provider}
	r := f.open(f.main)
	r.opts.Provider = provider
	f.git(f.main, "branch", "fix/issue-5-landed", "origin/main")
	f.git(f.main, "checkout", "-qb", "chore/local")
	write(t, f.main+"/new", "unpublished")
	tip := f.commit(f.main, "local change")
	for _, name := range []string{"feat/issue-6-offline", "feat/issue-7-no-head", "feat/issue-8-open"} {
		f.git(f.main, "branch", name, tip)
	}
	f.git(f.main, "checkout", "-q", "main")
	result, err := r.Sweep(t.Context(), nil, SweepOptions{})
	check(t, err)
	if !slices.Equal(result.Branches, []string{"fix/issue-5-landed"}) || !slices.Equal(provider.lookups, []int{6, 7, 8}) {
		t.Fatalf("removed=%v merged lookups=%v", result.Branches, provider.lookups)
	}
	if _, err := f.tryGit(f.main, "show-ref", "--verify", "refs/heads/fix/issue-5-landed"); err == nil {
		t.Fatal("branch reachable from origin/main still exists")
	}
	for _, name := range []string{"chore/local", "feat/issue-6-offline", "feat/issue-7-no-head", "feat/issue-8-open"} {
		equal(t, name, f.git(f.main, "rev-parse", "refs/heads/"+name), tip)
	}
}
