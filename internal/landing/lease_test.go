package landing

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecoveryReleasesOnlyFreshSessionLeases(t *testing.T) {
	w := newWorld(t)
	w.pending("9,10", "-")
	s := w.service()
	s.opt.LeasePID = os.Getppid()
	path := filepath.Join(w.common, "talos-lease.ledger")
	// Recovery takes 9 but must stop at the existing session lease on 10.
	now := time.Now().Unix()
	prior := fmt.Sprintf("issue=10 held=%d expires=%d pid=%d\n", now, now+1800, s.opt.LeasePID)
	if err := os.WriteFile(path, []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recover(t.Context(), 0, false)
	if err != nil || got.Reason != "lease-held" || hasReason(got.Warnings, "lease-release-failed") {
		t.Fatalf("partial recovery: %+v, %v", got, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != prior {
		t.Errorf("expected only the prior session lease, got %q, %v", b, err)
	}
}

func TestRecoveryPreservesReplacementWithSameSessionPID(t *testing.T) {
	w := newWorld(t)
	w.pending("9", "-")
	s := w.service()
	s.opt.LeasePID = os.Getppid()
	path := filepath.Join(w.common, "talos-lease.ledger")
	now := time.Now().Unix()
	replacement := fmt.Sprintf("issue=9 held=%d expires=%d pid=%d\n", now-60, now+3600, s.opt.LeasePID)
	w.hooks["pr-head"] = func([]string, []byte) {
		if err := os.WriteFile(path, []byte(replacement), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Recover(t.Context(), 0, false)
	if err != nil || !hasReason(got.Warnings, "lease-release-failed") {
		t.Fatalf("replacement not reported: %+v, %v", got, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != replacement {
		t.Errorf("replacement lease changed: %q, %v", b, err)
	}
}
