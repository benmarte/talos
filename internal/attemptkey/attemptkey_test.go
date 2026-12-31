package attemptkey

import "testing"

func TestAttemptKeyFreshAndReplay(t *testing.T) {
	const base = "developer-abc"
	cases := []struct{ newest, fresh string }{
		{"", base},                   // first round on the head
		{"developer-old", base},      // a round on another head
		{base, base + ".2"},          // a new run on the same head is counted
		{base + ".2", base + ".3"},   // and again
		{base + ".x", base},          // not ours
		{base + ".1", base},          // .1 is never written
		{"developer-abcdef", base},   // a longer sha is another head
		{"merge-conflict-abc", base}, // a conflict round is another key
	}
	for _, c := range cases {
		if got := Fresh(c.newest, base); got != c.fresh {
			t.Errorf("Fresh(%q) = %q, want %q", c.newest, got, c.fresh)
		}
	}
	for _, k := range []string{base, base + ".2", base + ".17"} {
		if !Replay(k, base) {
			t.Errorf("Replay(%q) = false: a resumed round must not count again", k)
		}
	}
	for _, k := range []string{"", "developer-abcd", base + ".", base + ".1", base + ".2x"} {
		if Replay(k, base) {
			t.Errorf("Replay(%q) = true", k)
		}
	}
	if Replay(base, "") {
		t.Error("an empty base replays nothing")
	}
}
