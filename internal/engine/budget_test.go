package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/prompt"
)

func TestBudgetDispatchCoverage(t *testing.T) {
	dir := t.TempDir()
	engineFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	var diagnostic string
	e := openEngine(t, dir, `{"limits":{"tokens_per_issue":100},"events":{"path":"history/usage.jsonl"}}`, func(s string) { diagnostic = s }, "TALOS_BUDGET_STRICT=1")
	ctx := t.Context()
	if err := e.DispatchBudget(ctx, 7); err != nil {
		t.Fatalf("refused first dispatch: %v", err)
	}
	if code, line, err := e.Budget(ctx, 7); err != nil || code != 1 || line != "talos:budget unknown issue=7 reason=no-events" {
		t.Fatalf("allowed fix round without evidence: %d %q %v", code, line, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git/history")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("budget check created state: %v", err)
	}
	const start = `{"issue":7,"event":"stage_start","role":"orchestrator","stage":"developer","dispatch_id":"1"}` + "\n"
	const attempt = `{"issue":"7","event":"stage_attempt","role":"developer","tokens":20,"dispatch_id":"1"}` + "\n"
	const complete = `{"issue":7,"event":"stage_complete","role":"developer","tokens":60,"cache_read_tokens":700,"dispatch_id":"1"}` + "\n"
	const verdict = `{"issue":7,"event":"developer","role":"developer","pr":9,"tokens":null,"dispatch_id":"1"}` + "\n"
	const grant = `{"issue":7,"event":"budget-blocked","role":"orchestrator"}` + "\n"
	for _, tc := range []struct{ rows, reason, detail string }{
		{start + attempt, "budget-unknown", "usage-unrecorded used=20"},
		{start + attempt + complete + verdict, "", ""},
		{start + start + complete, "budget-unknown", "unrecorded=1"},
		{complete + start, "budget-unknown", "unrecorded=1"},
		{grant, "budget-unknown", "reason=no-events"},
		{complete + complete + start, "budget-exceeded", "used=120 limit=100 effective=100 pct=120 unrecorded=1"},
		{complete + complete + grant, "", ""},
		{complete + "{", "budget-unknown", "events-unavailable"},
		{`{"issue":7,"event":"qa","role":"qa","tokens":0}`, "", ""},
		{`{"issue":8,"event":"qa","role":"qa","tokens":null}`, "", ""},
	} {
		engineFile(t, dir, ".git/history/usage.jsonl", tc.rows)
		diagnostic = ""
		err := e.DispatchBudget(ctx, 7)
		var stop *prompt.Stop
		if tc.reason == "" {
			if err != nil || diagnostic != "" {
				t.Errorf("wrong refusal for %s: %v %q", tc.rows, err, diagnostic)
			}
		} else if !errors.As(err, &stop) || stop.Reason != tc.reason || !strings.Contains(diagnostic, tc.detail) {
			t.Errorf("rows=%s got %v %q, want %s %s", tc.rows, err, diagnostic, tc.reason, tc.detail)
		}
	}
	e = openEngine(t, dir, `{"limits":{"tokens_per_issue":100},"events":{"enabled":false}}`, nil, "TALOS_BUDGET_STRICT=1")
	var stop *prompt.Stop
	if err := e.DispatchBudget(ctx, 7); !errors.As(err, &stop) || stop.Reason != "budget-unknown" {
		t.Fatalf("disabled log was treated as fresh: %v", err)
	}
}

func TestBudgetWarnGrantsAndLargeCounts(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"limits":{"tokens_per_issue":100,"warn_at":0.29}}`, nil)
	const path = ".git/talos/events.jsonl"
	const history = `{"event":"budget-blocked","issue":1,"role":"orchestrator"}
{"event":"qa","issue":1,"role":"qa","tokens":58}
{"event":"qa","issue":1,"role":"qa","tokens":0.25}
{"event":"qa","issue":1,"role":"qa","tokens":-500}
{"event":"qa","issue":2,"role":"qa","tokens":999}
`
	engineFile(t, dir, path, history)
	code, line, err := e.Budget(t.Context(), 1)
	if err != nil || code != 0 || line != "talos:budget warn issue=1 used=58 limit=100 effective=200 pct=29 unrecorded=2" {
		t.Fatalf("threshold, grant or lower bound lost: %d %q %v", code, line, err)
	}
	engineFile(t, dir, path, history+`{"event":"qa","issue":1,"role":"qa","tokens":18446744073709551616}`)
	code, line, err = e.Budget(t.Context(), 1)
	if err != nil || code != 1 || !strings.HasPrefix(line, "talos:budget exceeded issue=1 used=18446744073709551674 ") {
		t.Fatalf("large integer bypassed the limit: %d %q %v", code, line, err)
	}
}
