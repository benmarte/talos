package install

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeConfiguredAdmissionDir(t *testing.T) {
	o, _ := upgradeHome(t)
	queue := filepath.Join(o.UserHome, "verification")
	o.Env = append(o.Env, "TALOS_ADMISSION_DIR="+queue)
	// Only the configured queue has authority over this install.
	holdLock(t, filepath.Join(o.Home, "admission", "slot.0"))
	if err := o.refuseBlocked(t.Context(), "upgrade", false); err != nil {
		t.Fatalf("unexpected refusal for the default directory: %v", err)
	}
	ticket := filepath.Join(queue, "ticket.00000000000000000001-42")
	putPrivate(t, ticket, "4242 7")
	if err := o.refuseBlocked(t.Context(), "upgrade", false); err == nil || !strings.Contains(err.Error(), ticket) {
		t.Fatalf("expected refusal naming pending ticket %s, got %v", ticket, err)
	}
	if err := o.refuseBlocked(t.Context(), "roll back", true); err != nil {
		t.Fatalf("unlocked ticket blocked rollback: %v", err)
	}
	slot := filepath.Join(queue, "slot.0")
	holdLock(t, slot)
	for _, liveOnly := range []bool{false, true} {
		if err := o.refuseBlocked(t.Context(), "install", liveOnly); err == nil || !strings.Contains(err.Error(), slot) {
			t.Errorf("liveOnly=%v: expected refusal naming held slot %s, got %v", liveOnly, slot, err)
		}
	}
}
