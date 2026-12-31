package queue

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// syncedTable syncs p and returns the reference document it pushed.
func syncedTable(t *testing.T, f *fixture, p *fakePR) string {
	t.Helper()
	pushed, err := syncRunner(t, f).syncBranch(t.Context(), p.number, nil)
	if err != nil || f.head(p) != pushed {
		t.Fatalf("sync: %s, %v", pushed, err)
	}
	text := gitIn(t, f.origin, "show", pushed+":"+tableDocument)
	f.clean()
	return text
}

// syncRefused requires the sync of p to stop as not mechanical, pushing nothing.
func syncRefused(t *testing.T, f *fixture, p *fakePR) {
	t.Helper()
	head := f.head(p)
	pushed, err := syncRunner(t, f).syncBranch(t.Context(), p.number, nil)
	if !errors.Is(err, errNotMechanical) || pushed != "" || f.head(p) != head {
		t.Fatalf("sync went through: %s, %v", pushed, err)
	}
	f.clean()
}

func wantTable(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("missing %q from merged reference:\n%s", w, text)
		}
	}
}

func (f *fixture) remove(name string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.seed, name)); err != nil {
		f.t.Fatal(err)
	}
}

// TestSyncReadsTheTableOfALegacyTree: a base that still carries the table in
// scripts/pipeline-defaults.sh, as a release branch from v0.29.0 does, is
// merged as before, from the script's heredoc.
func TestSyncReadsTheTableOfALegacyTree(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		f := tableFixtureWith(t, legacyDefaults, legacySource)
		p := f.pr(21, legacyDefaults, strings.Replace(legacySource, "alpha.key", "alpha.pr", 1))
		f.mainCommit("base.txt", "new base\n")
		wantTable(t, syncedTable(t, f, p), "`alpha.pr`")
	})
	t.Run("conflicted", func(t *testing.T) {
		f := tableFixtureWith(t, legacyDefaults, legacySource)
		f.write(legacyDefaults, strings.Replace(legacySource, "alpha.key", "alpha.pr", 1))
		p := f.pr(21, tableDocument, strings.NewReplacer("intro", "PR intro", "old", "ours").Replace(tableText))
		f.write(legacyDefaults, strings.Replace(legacySource, "zeta.key", "zeta.base", 1))
		f.mainCommit(tableDocument, strings.NewReplacer("outro", "base outro", "old", "theirs").Replace(tableText))
		wantTable(t, syncedTable(t, f, p), "PR intro", "`alpha.pr`", "`zeta.base`", "base outro")
	})
}

// TestSyncOldPullRequestAfterTheTableMoved: a pull request based on a commit
// from before the table left the script, which did not touch the table, merges
// onto a base that carries internal/config/defaults.tsv. The merged tree has
// only the new file, and the table is regenerated from it.
func TestSyncOldPullRequestAfterTheTableMoved(t *testing.T) {
	moved := strings.Replace(tableSource, "zeta.key", "zeta.base", 1)
	t.Run("clean", func(t *testing.T) {
		f := tableFixtureWith(t, legacyDefaults, legacySource)
		p := f.pr(21, "topic.txt", "topic\n")
		f.remove(legacyDefaults)
		f.mainCommit(tableDefaults, moved)
		wantTable(t, syncedTable(t, f, p), "`zeta.base`", "`mid.key`")
	})
	t.Run("conflicted", func(t *testing.T) {
		f := tableFixtureWith(t, legacyDefaults, legacySource)
		p := f.pr(21, tableDocument, strings.NewReplacer("intro", "PR intro", "old", "ours").Replace(tableText))
		f.remove(legacyDefaults)
		f.write(tableDefaults, moved)
		f.mainCommit(tableDocument, strings.NewReplacer("outro", "base outro", "old", "theirs").Replace(tableText))
		wantTable(t, syncedTable(t, f, p), "PR intro", "`zeta.base`", "base outro")
	})
}

// TestSyncRefusesAnOldEditOfTheMovedTable: an old pull request that changed
// the script's table while the base moved the table cannot be merged
// mechanically; its row must be written into the new file by a person.
func TestSyncRefusesAnOldEditOfTheMovedTable(t *testing.T) {
	f := tableFixtureWith(t, legacyDefaults, legacySource)
	p := f.pr(21, legacyDefaults, strings.Replace(legacySource, "alpha.key", "alpha.pr", 1))
	f.remove(legacyDefaults)
	f.mainCommit(tableDefaults, tableSource)
	syncRefused(t, f, p)
}

// TestSyncRefusesTwoTablesOrNone: a merged tree that carries both table files
// or neither has no one table to regenerate from.
func TestSyncRefusesTwoTablesOrNone(t *testing.T) {
	t.Run("both", func(t *testing.T) {
		f := tableFixture(t)
		p := f.pr(21, legacyDefaults, strings.Replace(legacySource, "alpha.key", "alpha.pr", 1))
		f.mainCommit("base.txt", "new base\n")
		syncRefused(t, f, p)
	})
	t.Run("neither", func(t *testing.T) {
		f := tableFixture(t)
		f.remove(tableDefaults)
		p := f.pr(21, "topic.txt", "topic\n")
		f.mainCommit("base.txt", "new base\n")
		syncRefused(t, f, p)
	})
}

// TestSyncRefusesAConflictedTable: even where merge.union_paths unions the
// table file, a conflict in it is never resolved into the reference table.
// The table conflict alone is resolved first and the stale table refreshed
// after, from a merged index that by then has no conflict left to see.
func TestSyncRefusesAConflictedTable(t *testing.T) {
	f := tableFixture(t)
	f.config["merge.union_paths"] = []string{"CHANGELOG.md", tableDefaults}
	p := f.pr(21, tableDefaults, strings.Replace(tableSource, "alpha.key", "alpha.pr", 1))
	f.mainCommit(tableDefaults, strings.Replace(tableSource, "alpha.key", "alpha.base", 1))
	syncRefused(t, f, p)
}

// TestSyncRefusesAMalformedTable: a truncated table file (no final newline)
// or a short row stops the sync rather than half regenerating the table.
func TestSyncRefusesAMalformedTable(t *testing.T) {
	for name, text := range map[string]string{
		"truncated": strings.TrimSuffix(strings.Replace(tableSource, "alpha.key", "alpha.pr", 1), "\n"),
		"short row": strings.Replace(tableSource, "\tm\t-\t", "\tm\t", 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := tableFixture(t)
			p := f.pr(21, tableDefaults, text)
			f.mainCommit("base.txt", "new base\n")
			syncRefused(t, f, p)
		})
	}
}
