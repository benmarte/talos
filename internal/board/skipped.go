package board

import "fmt"

// Skipped is why a successful Move changed no card, or "" when there is a board
// to change. A checkout without one is a setting, not a failure.
func (b *Board) Skipped(issue int, status string) string {
	if b.active {
		return ""
	}
	if enabled, _ := flag(b.cfg, "board.enabled"); !enabled {
		return fmt.Sprintf("board disabled; skipping status update for #%d", issue)
	}
	if b.host == "gitlab" {
		return fmt.Sprintf("pipeline-status: board unsupported for %s; #%d → %s not applied", b.host, issue, status)
	}
	if project, _ := b.cfg.Text("board.project_number"); project != "" {
		return "" // a file plan has no board, whatever its number
	}
	return "pipeline-status: board.project_number not configured; skipping"
}
