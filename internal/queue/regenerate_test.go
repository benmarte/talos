package queue

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRegeneratedSyncStartsFromBaseAndKeepsDriverUntouched(t *testing.T) {
	f := newFixture(t)
	f.config["merge.generated_paths"], f.config["merge.generate_command"] = []string{"gen.txt"}, "make gen"
	f.mainCommit("gen.txt", "base\n")
	pr := f.pr(21, "gen.txt", "topic\n")
	gitIn(t, f.work, "fetch", "origin")
	tree := gitIn(t, f.work, "rev-parse", "origin/main^{tree}")
	old := gitIn(t, f.work, "rev-parse", "HEAD")
	calls := 0
	f.opt.Generate = func(_ context.Context, req GenerateRequest) error {
		calls++
		path := filepath.Join(req.Dir, "gen.txt")
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != "base\n" || req.Dir == f.work || req.PR != 21 {
			t.Fatalf("wrong generation input: %q %v", raw, err)
		}
		return os.WriteFile(path, []byte("regenerated\n"), 0644)
	}
	q := f.queue()
	head := f.head(pr)
	bad, err := q.RegenerateTree(t.Context(), 21, head, tree, []string{"gen.txt", "another.txt"})
	if err == nil || bad != "" || calls != 0 {
		t.Fatal("generator ran on a conflict outside its allowlist")
	}
	got, err := q.RegenerateTree(t.Context(), 21, head, tree, []string{"gen.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if gitIn(t, f.work, "show", got+":gen.txt") != "regenerated" || gitIn(t, f.work, "rev-parse", "HEAD") != old || f.head(pr) != head || calls != 1 {
		t.Fatal("wrong output or sync mutated existing checkout or branch")
	}
	f.clean()
}
