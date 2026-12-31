package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInterruptedDashboardRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, crash string
		want        int
	}{
		{"after switch", stepSwitched, 1},
		{"after commit", stepCommitted, 1},
		{"same build", stepSwitched, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := transactionHome(t)
			if tc.want == 0 {
				if err := o.binary(); err != nil {
					t.Fatal(err)
				}
			} else {
				statusPut(t, o.Executable, "earlier build\n")
			}
			calls := 0
			o.refreshUI = func(_ context.Context, exe string) error {
				calls++
				if exe != o.Executable || digestOf(t, exe) != digestOf(t, mustExecutable(t)) {
					t.Fatal("recovery refreshed the wrong dashboard build")
				}
				return nil
			}
			upgradeCrash = func(step string) bool { return step == tc.crash }
			if err := o.upgrade(t.Context(), true); !errors.Is(err, errCrashed) || calls != 0 {
				t.Fatalf("interrupted finishing upgrade: %v, refreshes %d", err, calls)
			}
			upgradeCrash = nil
			o.DryRun = true
			if err := o.apply(t.Context()); err != nil || calls != 0 {
				t.Fatalf("recovery preview: %v, refreshes %d", err, calls)
			}
			o.DryRun = false
			if err := o.apply(t.Context()); err != nil || calls != tc.want {
				t.Fatalf("recovery: %v, refreshes %d, want %d", err, calls, tc.want)
			}
			if _, err := os.Lstat(filepath.Join(o.Home, journalName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery did not close its journal: %v", err)
			}
		})
	}
}
