package board

import "testing"

func TestSkippedSaysWhyNoCardMoved(t *testing.T) {
	for text, want := range map[string]string{
		`{"board":{"enabled":false}}`: "board disabled; skipping status update for #3",
		`{}`:                          "pipeline-status: board.project_number not configured; skipping",
		`{"vcs":{"provider":"gitlab"},"board":{"project_number":17}}`:              "pipeline-status: board unsupported for gitlab; #3 → Done not applied",
		`{"vcs":{"provider":"file"},"board":{"project_number":17}}`:                "",
		`{"vcs":{"provider":"github","repo":"o/r"},"board":{"project_number":17}}`: "",
	} {
		if got := fixture(t, text).Skipped(3, "Done"); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}
