package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/prompt"
)

// The pilot's sequence: a validator and a developer, each fully metered, then
// the docs gate's automatic skip. The skip ran no stage, so it is no missing
// usage; a docs row without the marker, or one that tries to cover a docs
// dispatch, still is. A killed developer stays unknown, and an overlimit
// stays exceeded.
func TestBudgetAutomaticDocsSkipIsNoUnrecordedRun(t *testing.T) {
	const (
		valStart    = `{"issue":25,"event":"stage_start","role":"orchestrator","stage":"validator","dispatch_id":"v1"}` + "\n"
		valDone     = `{"issue":25,"event":"stage_complete","role":"validator","tokens":20650,"cache_read_tokens":201182,"dispatch_id":"v1"}` + "\n"
		valVerdict  = `{"issue":25,"event":"validator","role":"validator","verdict":"CONFIRMED","tokens":null,"dispatch_id":"v1"}` + "\n"
		devStart    = `{"issue":25,"event":"stage_start","role":"orchestrator","stage":"developer","dispatch_id":"d1"}` + "\n"
		devDone     = `{"issue":25,"event":"stage_complete","role":"developer","tokens":45067,"cache_read_tokens":1177119,"dispatch_id":"d1"}` + "\n"
		devVerdict  = `{"issue":25,"event":"developer","role":"developer","pr":34,"verdict":"PR_OPENED","tokens":null,"dispatch_id":"d1"}` + "\n"
		opened      = `{"issue":25,"event":"pr-opened","role":"orchestrator","pr":34,"tokens":null}` + "\n"
		docsSkip    = `{"issue":25,"event":"docs","role":"docs","pr":34,"automatic":true,"model":null,"runner":null,"tokens":null,"tool_uses":null,"duration_s":null}` + "\n"
		docsLegacy  = `{"issue":25,"event":"docs","role":"docs","pr":34,"model":"claude-haiku-5-5","runner":"claude","tokens":null}` + "\n"
		docsStart   = `{"issue":25,"event":"stage_start","role":"orchestrator","stage":"docs","dispatch_id":"x1"}` + "\n"
		docsStartNo = `{"issue":25,"event":"stage_start","role":"orchestrator","stage":"docs"}` + "\n"
		docsClaimed = `{"issue":25,"event":"docs","role":"docs","pr":34,"automatic":true,"tokens":null,"dispatch_id":"x1"}` + "\n"
		docsRunner  = `{"issue":25,"event":"docs","role":"docs","pr":34,"automatic":true,"tokens":null,"runner":"claude"}` + "\n"
		docsMetered = `{"issue":25,"event":"docs","role":"docs","pr":34,"automatic":true,"tokens":900}` + "\n"
		docsCached  = `{"issue":25,"event":"docs","role":"docs","pr":34,"automatic":true,"tokens":null,"cache_read_tokens":5000}` + "\n"
	)
	metered := valStart + valDone + valVerdict + devStart + devDone + devVerdict + opened
	for _, tc := range []struct {
		name, rows, limit, reason, line string
	}{
		{"metered stages and the automatic skip", metered + docsSkip, "300000", "",
			"talos:budget ok issue=25 used=65717 limit=300000 effective=300000 pct=21 unrecorded=0"},
		{"the same before the skip", metered, "300000", "",
			"talos:budget ok issue=25 used=65717 limit=300000 effective=300000 pct=21 unrecorded=0"},
		{"a docs row without the marker is a run with no usage", metered + docsLegacy, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=65717 limit=300000 effective=300000 pct=21 unrecorded=1"},
		// With a dispatch ID it is no automatic decision but the dispatch's own
		// usage-less row: one run, unrecorded.
		{"a marked row with a dispatch is that dispatch, unrecorded", metered + docsStart + docsClaimed, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=65717 limit=300000 effective=300000 pct=21 unrecorded=1"},
		{"a docs dispatch with no completion stays unknown beside a skip", metered + docsStart + docsSkip, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=65717 limit=300000 effective=300000 pct=21 unrecorded=1"},
		{"nor a legacy docs start without an ID", metered + docsStartNo + docsSkip, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=65717 limit=300000 effective=300000 pct=21 unrecorded=1"},
		{"a marked row that names a runner is a run", metered + docsRunner, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=65717 limit=300000 effective=300000 pct=21 unrecorded=1"},
		{"a marked row with a cache count is a run with no tokens", metered + docsCached, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=65717 limit=300000 effective=300000 pct=21 unrecorded=1"},
		{"a marked row with usage is counted", metered + docsMetered, "300000", "",
			"talos:budget ok issue=25 used=66617 limit=300000 effective=300000 pct=22 unrecorded=0"},
		{"a killed developer stays unknown", valStart + valDone + valVerdict + devStart + docsSkip, "300000", "budget-unknown",
			"talos:budget unknown issue=25 reason=usage-unrecorded used=20650 limit=300000 effective=300000 pct=6 unrecorded=1"},
		{"the skip hides no overlimit", metered + docsSkip, "60000", "budget-exceeded",
			"talos:budget exceeded issue=25 used=65717 limit=60000 effective=60000 pct=109 unrecorded=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			engineFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
			var diagnostic string
			e := openEngine(t, dir, `{"limits":{"tokens_per_issue":`+tc.limit+`},"events":{"path":"history/usage.jsonl"}}`, func(s string) { diagnostic = s }, "TALOS_BUDGET_STRICT=1")
			engineFile(t, dir, ".git/history/usage.jsonl", tc.rows)
			_, line, err := e.Budget(t.Context(), 25)
			if err != nil || line != tc.line {
				t.Fatalf("budget line %q %v, want %q", line, err, tc.line)
			}
			err = e.DispatchBudget(t.Context(), 25)
			var stop *prompt.Stop
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("refused a covered dispatch: %v %q", err, diagnostic)
				}
			} else if !errors.As(err, &stop) || stop.Reason != tc.reason || !strings.Contains(diagnostic, "issue=25") {
				t.Fatalf("got %v %q, want %s", err, diagnostic, tc.reason)
			}
		})
	}
}
