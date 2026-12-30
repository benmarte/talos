package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeRefusesUnreadableCheckout(t *testing.T) {
	o, _ := upgradeHome(t)
	root := filepath.Join(o.UserHome, "widget")
	putPrivate(t, filepath.Join(o.Home, "maps", "index.json"), `{"acme/widget":{"root":`+quoteJSON(t, root)+`}}`)
	if err := o.refuseBlocked(t.Context(), "upgrade", false); err != nil {
		t.Fatalf("missing checkout blocked upgrade: %v", err)
	}
	// A link loop makes Stat fail independently of the test user's privileges.
	if err := os.Symlink(root, root); err != nil {
		t.Fatal(err)
	}
	refused := func() {
		t.Helper()
		err := o.refuseBlocked(t.Context(), "upgrade", false)
		if err == nil || !strings.Contains(err.Error(), root) || !strings.Contains(err.Error(), "cannot be read") {
			t.Fatalf("expected refusal naming unreadable checkout %s, got %v", root, err)
		}
	}
	refused()
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	putPrivate(t, root, "not a checkout")
	refused()
}

func TestUpgradeRefusesUnreadableResume(t *testing.T) {
	o, _ := upgradeHome(t)
	dir := putRun(t, o.Home, map[string]string{"ended": "", "result": "failed:tests"})
	if err := o.refuseBlocked(t.Context(), "upgrade", false); err != nil {
		t.Fatalf("run without a resume policy blocked upgrade: %v", err)
	}
	policy := filepath.Join(dir, "resume")
	putPrivate(t, policy, "saved policy")
	if err := os.Chmod(policy, 0644); err != nil {
		t.Fatal(err)
	}
	err := o.refuseBlocked(t.Context(), "upgrade", false)
	if err == nil || !strings.Contains(err.Error(), runID) || !strings.Contains(err.Error(), "resume record") || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("expected refusal naming unreadable resume record for %s, got %v", runID, err)
	}
	if err := o.refuseBlocked(t.Context(), "roll back", true); err != nil {
		t.Fatalf("ended run blocked live-only rollback: %v", err)
	}
}
