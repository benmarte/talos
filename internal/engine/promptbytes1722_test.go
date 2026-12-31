package engine

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

// #1722 AC37: every launch event carries the size its prompt had, a zero stays
// a zero, and a launch with no size stays unknown (no key), never zero.
func TestLaunchEventsCarryPromptBytes1722(t *testing.T) {
	path := filepath.Join(t.TempDir(), "attempts.jsonl")
	e := openEngine(t, t.TempDir(), `{"vcs":{"provider":"file"},"events":{"path":"`+path+`"}}`, nil)
	log := stageLog{ctx: t.Context(), e: e, env: []string{"PIPELINE_RUN_ID=unit"}, dir: e.Dir,
		req: prompt.Request{Role: "reviewer", Issue: 17, Dispatch: prompt.Dispatch{ID: "4-51"}}}
	size := func(n int64) *int64 { return &n }
	log.observe(runner.Event{Kind: runner.EventAttempt, Attempt: runner.Attempt{Index: 1, Launched: true, Runner: runner.Claude,
		ExitCode: runner.ExitProvider, PromptBytes: size(5120)}})
	log.observe(runner.Event{Kind: runner.EventLaunch, Attempt: runner.Attempt{Index: 2, Runner: runner.Claude}})
	log.observe(runner.Event{Kind: runner.EventAttempt, Attempt: runner.Attempt{Index: 2, Launched: true, Runner: runner.Claude,
		ExitCode: runner.ExitProvider, PromptBytes: size(0)}})
	log.observe(runner.Event{Kind: runner.EventLaunch, Attempt: runner.Attempt{Index: 3, Runner: runner.Claude}})
	log.observe(runner.Event{Kind: runner.EventAttempt, Attempt: runner.Attempt{Index: 3, Launched: true, Runner: runner.Claude}})
	log.complete(runner.Result{Elapsed: time.Second})
	rows, _, err := events.Read(path)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows: %+v / %v", rows, err)
	}
	if n, ok := rows[0].Int("prompt_bytes"); !ok || n != 5120 || rows[0].Kind() != "stage_attempt" {
		t.Errorf("first launch: %s prompt_bytes=%d,%v; want stage_attempt 5120", rows[0].Kind(), n, ok)
	}
	if n, ok := rows[1].Int("prompt_bytes"); !ok || n != 0 {
		t.Errorf("a zero-byte launch reads %d,%v; want a recorded 0", n, ok)
	}
	if _, ok := rows[2]["prompt_bytes"]; ok || rows[2].Kind() != "stage_complete" {
		t.Errorf("a launch with no size must leave prompt_bytes unknown: %v", rows[2])
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "prompt_sha") || strings.Contains(string(raw), "prompt\"") {
		t.Errorf("a launch event carries more than a prompt size: %s", raw)
	}

	// A launch cut short is still a launch whose prompt was sent.
	row, err := events.StageInterrupted(events.Interrupted{Role: "reviewer", Issue: 17, AttemptIndex: 1, Runner: "claude",
		PromptBytes: size(777)}, events.Identity{RunID: "unit", DispatchID: "4-51"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := row.Int("prompt_bytes"); !ok || n != 777 {
		t.Errorf("stage_interrupted prompt_bytes = %d,%v; want 777", n, ok)
	}
	row, _ = events.StageInterrupted(events.Interrupted{Role: "reviewer", Issue: 17, AttemptIndex: 1, Runner: "claude",
		PromptBytes: size(-1)}, events.Identity{RunID: "unit", DispatchID: "4-51"}, time.Now())
	if _, ok := row["prompt_bytes"]; ok {
		t.Errorf("a negative size was recorded: %v", row)
	}
}
