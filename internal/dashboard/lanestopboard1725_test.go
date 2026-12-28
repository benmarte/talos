package dashboard

import (
	"strings"
	"testing"
)

// boardCard is the served card of one run on any page, "" when there is none.
func boardCard(page, id string) string {
	for _, c := range servedCard.FindAllString(page, -1) {
		if strings.Contains(c, ` data-run="`+id+`"`) {
			return c
		}
	}
	return ""
}

// TestLaneStopBoardParity1725 pins that the project board page (/maps/<project>) offers the same
// Stop lane / Stop now card as Fleet for a controllable live lane: the same confirmation label
// (repository, issue, stage, run identity), the same stale guard and run id, and that one request
// made from the board's own page (its own CSRF token) is shown as Stop requested on both pages.
// The checker's 'board' phase (tests/go_lanes_stop_browser.js) covers the same in a real browser.
func TestLaneStopBoardParity1725(t *testing.T) {
	f := newLiveFixture(t)
	lane := startSyntheticLane(t, f.home, f.root, 31)
	origin, client := f.serve(true)
	s := &stopTrial{t: t, f: f, origin: origin, client: client}

	fleet, _ := s.page("/")
	board, csrf := s.page("/maps/acme/widget")
	fc, bc := boardCard(fleet, lane.id), boardCard(board, lane.id)
	if !bothButtons(fc) || !bothButtons(bc) {
		t.Fatalf("both pages must offer both buttons\nfleet:\n%s\nboard:\n%s", fc, bc)
	}
	for _, m := range [][]string{servedStop.FindStringSubmatch(fc), servedStop.FindStringSubmatch(bc)} {
		if m == nil {
			t.Fatalf("a card has no run, seen and label attributes\n%s\n%s", fc, bc)
		}
	}
	fm, bm := servedStop.FindStringSubmatch(fc), servedStop.FindStringSubmatch(bc)
	if fm[3] != bm[3] || !strings.Contains(bm[3], "acme/widget #31 · ") || !strings.HasSuffix(bm[3], " · run "+lane.id[:8]) {
		t.Errorf("the board's confirmation label differs from Fleet's or lacks repository, issue, stage, run: %q vs %q", bm[3], fm[3])
	}
	script, _ := s.page("/live.js")
	if !strings.Contains(board, `src="/live.js"`) || !strings.Contains(script, `fetch("/stop-lane"`) {
		t.Error("the board page does not load the script that sends the Stop request to /stop-lane")
	}
	if csrf == "" {
		t.Fatal("the board page carries no CSRF token for its Stop request")
	}
	s.press(lane.id, seenOf(t, bc), "graceful", csrf, 202)
	for name, path := range map[string]string{"fleet": "/", "board": "/maps/acme/widget"} {
		page, _ := s.page(path)
		c := boardCard(page, lane.id)
		if !strings.Contains(c, "Stop requested") || strings.Contains(c, `data-stop="graceful"`) || !strings.Contains(c, `data-stop="now"`) {
			t.Errorf("%s does not show the request made from the board (Stop requested, no second Stop lane, Stop now kept)\n%s", name, c)
		}
	}
}
