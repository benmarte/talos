package runner

import (
	"os"
	"path/filepath"
	"testing"
)

// #1736: Watch tells a gone mark (0) from a file it cannot read (-1). A file
// that a writer is replacing in place is empty or cut off for a moment.
func TestWatchUnreadableIsNotGone1736(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".talos", "providers.json")
	marks := DownMarks{Path: path}
	if got := marks.Watch("claude"); got != 0 {
		t.Fatalf("no file: %d, want 0", got)
	}
	if err := marks.Mark("claude", "provider-quota", 600); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := marks.Watch("claude"); got <= 0 {
		t.Fatalf("a live mark: %d", got)
	}
	for _, tc := range []struct{ name, text string }{
		{"empty", ""},
		{"cut off", string(whole[:len(whole)/2])},
		{"not a mapping", "[]"},
	} {
		if err := os.WriteFile(path, []byte(tc.text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := marks.Watch("claude"); got != -1 {
			t.Errorf("%s: %d, want -1", tc.name, got)
		}
	}
	if err := os.WriteFile(path, []byte(`{"codex":{"down_until":"2999-01-01T00:00:00Z","reason":"provider-quota"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := marks.Watch("claude"); got != 0 {
		t.Fatalf("a readable file without the row: %d, want 0", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := marks.Watch("claude"); got != 0 {
		t.Fatalf("a removed file: %d, want 0", got)
	}
}
