package analytics

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the harness status line (tests/retired-audit.tsv names each one), with the
// same inputs and expected outcomes. The trailing dashboard or profile segment
// is drawn by cmd/talos and is not part of StatusLine.

// statusLog builds the events of test-talos-status-line.sh: done(role, verdict,
// tokens, ago) is a finished stage, start(stage, ago) a stage_start.
type statusLog struct {
	now  time.Time
	rows []Event
}

func (l *statusLog) add(t *testing.T, format string, args ...any) {
	t.Helper()
	var row Event
	if err := json.Unmarshal([]byte(fmt.Sprintf(format, args...)), &row); err != nil {
		t.Fatal(err)
	}
	l.rows = append(l.rows, row)
}

func (l *statusLog) ts(ago int) string {
	return l.now.Add(-time.Duration(ago) * time.Second).UTC().Format("2006-01-02T15:04:05Z")
}

func (l *statusLog) done(t *testing.T, role, verdict, tokens string, ago int) {
	l.add(t, `{"event":%q,"role":%q,"issue":7,"pr":null,"verdict":%q,"tokens":%s,"ts":%q}`, role, role, verdict, tokens, l.ts(ago))
}

func (l *statusLog) start(t *testing.T, stage string, ago int) {
	l.add(t, `{"event":"stage_start","role":"orchestrator","stage":%q,"issue":7,"pr":null,"ts":%q}`, stage, l.ts(ago))
}

func (l *statusLog) line(roles map[string]bool) string {
	if roles == nil {
		roles = map[string]bool{"adversarial": false} // the config default
	}
	enabled := func(role string) bool {
		on, set := roles[role]
		return !set || on
	}
	return StatusLine(l.rows, 0, l.now, enabled, nil)
}

// test-talos-status-line.sh (b): the dots run validator, pm, developer, review
// group, qa, merge; ● done, ◐ running, ○ pending. The label is the newest
// running stage, else the next pending one; a failed verdict sends the work
// back to the developer; docs is no dot but can be the running stage; a pm
// nobody ran is left out once a later stage began.
func TestRetiredN_StatusLineDots(t *testing.T) {
	now := time.Now()
	l := &statusLog{now: now}
	l.start(t, "validator", 30)
	if got, want := l.line(nil), "talos #7 stage: validator ◐○○○○○"; got != want {
		t.Errorf("validator running: %q, want %q", got, want)
	}

	l = &statusLog{now: now}
	l.done(t, "validator", "CONFIRMED", "30000", 300)
	l.start(t, "pm", 30)
	if got, want := l.line(nil), "talos #7 stage: pm ●◐○○○○ 30k"; got != want {
		t.Errorf("pm running: %q, want %q", got, want)
	}

	l = &statusLog{now: now}
	l.done(t, "validator", "CONFIRMED", "30000", 400)
	l.done(t, "pm", "", "20000", 300)
	l.done(t, "developer", "PR_OPENED", "500000", 200)
	if got, want := l.line(nil), "talos #7 stage: reviewer ●●●○○○ 550k"; got != want {
		t.Errorf("nothing running: %q, want %q", got, want)
	}
	l.done(t, "qa", "PASS", "100000", 100)
	l.start(t, "reviewer", 20)
	l.start(t, "security", 20)
	if got, want := l.line(nil), "talos #7 stage: security ●●●◐●○ 650k"; got != want {
		t.Errorf("two running: %q, want %q", got, want)
	}
	l.done(t, "reviewer", "APPROVED", "40000", 15)
	if got, want := l.line(nil), "talos #7 stage: security ●●●◐●○ 690k"; got != want {
		t.Errorf("security still running: %q, want %q", got, want)
	}
	l.done(t, "security", "CLEAR", "30000", 10)
	if got, want := l.line(nil), "talos #7 stage: merge ●●●●●○ 720k"; got != want {
		t.Errorf("all done: %q, want %q", got, want)
	}

	l = &statusLog{now: now}
	l.done(t, "validator", "CONFIRMED", "100", 900)
	l.done(t, "pm", "", "100", 800)
	l.done(t, "developer", "PR_OPENED", "100", 700)
	l.done(t, "qa", "FAIL", "100", 600)
	if got, want := l.line(nil), "talos #7 stage: developer ●●○○○○ 400"; got != want {
		t.Errorf("after a FAIL: %q, want %q", got, want)
	}
	l.start(t, "developer", 400)
	if got, want := l.line(nil), "talos #7 stage: developer ●●◐○○○ 400"; got != want {
		t.Errorf("fix round: %q, want %q", got, want)
	}
	l.start(t, "docs", 300)
	if got := l.line(nil); !strings.HasPrefix(got, "talos #7 stage: docs ") {
		t.Errorf("docs running: %q", got)
	}

	l = &statusLog{now: now}
	l.done(t, "validator", "CONFIRMED", "100", 500)
	l.start(t, "developer", 30)
	if got, want := l.line(nil), "talos #7 stage: developer ●◐○○○ 100"; got != want {
		t.Errorf("pm never ran: %q, want %q", got, want)
	}
}

// test-talos-status-line.sh (c): a role switched off has no dot; the review
// dot stays while any of reviewer, security or adversarial is on.
func TestRetiredN_StatusLineRolesOff(t *testing.T) {
	l := &statusLog{now: time.Now()}
	l.done(t, "validator", "CONFIRMED", "1000", 300)
	l.done(t, "pm", "", "0", 200)
	l.start(t, "developer", 30)
	off := func(roles ...string) map[string]bool {
		m := map[string]bool{"adversarial": false}
		for _, r := range roles {
			m[r] = false
		}
		return m
	}
	for _, c := range []struct {
		name  string
		roles map[string]bool
		want  string
	}{
		{"defaults", off(), "talos #7 stage: developer ●●◐○○○ 1k"},
		{"pm off", off("pm"), "talos #7 stage: developer ●◐○○○ 1k"},
		{"most off", off("validator", "pm", "qa", "reviewer", "security"), "talos #7 stage: developer ◐○ 1k"},
		{"reviewer off, security on", off("reviewer"), "talos #7 stage: developer ●●◐○○○ 1k"},
		{"adversarial alone", map[string]bool{"adversarial": true, "security": false, "reviewer": false}, "talos #7 stage: developer ●●◐○○○ 1k"},
	} {
		if got := l.line(c.roles); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
