package control

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Ported from tests/test-run-detached.sh: a run-control directory that others
// can read refuses a detached launch before any driver starts, and leaves the
// directory as it was.
func TestRetiredJ_DetachRefusesAnOpenControlDirectory(t *testing.T) {
	c := newClone(t, filepath.Join(t.TempDir(), "home"))
	if err := os.MkdirAll(c.store.base(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.store.base(), 0o755); err != nil {
		t.Fatal(err)
	}
	run, err := c.store.Detach(context.Background(), DetachOptions{Program: []string{c.talos, "run"}, Issue: 9,
		MaxIterations: 1, Dir: c.dir, Env: c.env("")})
	if err == nil {
		c.settle(t, run.ID)
		t.Fatalf("a detached run was admitted under an open control directory: %+v", run)
	}
	if run.ID != "" || exists(filepath.Join(c.marks, "started")) {
		t.Errorf("the refused launch left a run behind: %+v", run)
	}
	if info, err := os.Stat(c.store.base()); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the refusal changed the control directory: %v %v", info, err)
	}
}

// Ported from tests/test-run-detached.sh: two launches of one issue in one clone
// at the same moment admit exactly one run; the other is told the issue is
// already running. The same issue in another clone is a separate run.
func TestRetiredJ_ConcurrentDetachesOfOneIssueAdmitOne(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	first, second := newClone(t, home), newClone(t, home)

	launch := func(c clone) (Admission, error) {
		return c.store.Detach(context.Background(), DetachOptions{Program: []string{c.talos, "run"}, Issue: 9,
			MaxIterations: 1, Dir: c.dir, Env: c.env("")})
	}
	var wg sync.WaitGroup
	runs := make([]Admission, 2)
	errs := make([]error, 2)
	for i := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[i], errs[i] = launch(first)
		}()
	}
	wg.Wait()
	winners, refused := 0, 0
	for i := range runs {
		if errs[i] == nil {
			winners++
			first.settle(t, runs[i].ID)
			continue
		}
		if errs[i].Error() == "stop reason=issue-already-running" {
			refused++
		} else {
			t.Errorf("launch %d failed for another reason: %v", i, errs[i])
		}
	}
	if winners != 1 || refused != 1 {
		t.Fatalf("two launches of #9 in one clone: %d admitted, %d refused as already running", winners, refused)
	}

	other, err := launch(second)
	if err != nil {
		t.Fatalf("#9 in a second clone was refused: %v", err)
	}
	second.settle(t, other.ID)
	until(t, "both stages started", func() bool { return first.mark("started") != "" && second.mark("started") == other.ID })
	if first.mark("started") == other.ID {
		t.Error("the two clones' runs share one ID")
	}
}
