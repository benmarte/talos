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

func TestAttemptEventsRecordOnlyClosedRouteWords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "attempts.jsonl")
	e := openEngine(t, t.TempDir(), `{"vcs":{"provider":"file"},"events":{"path":"`+path+`"}}`, nil)
	log := stageLog{ctx: t.Context(), e: e, env: []string{"PIPELINE_RUN_ID=unit"}, dir: e.Dir,
		req: prompt.Request{Role: "developer", Issue: 17, Dispatch: prompt.Dispatch{ID: "4-51"}}}
	log.observe(runner.Event{Kind: runner.EventAttempt, Attempt: runner.Attempt{Index: 1, Launched: true, Runner: runner.Claude,
		Model: "opus", Provider: "gateway", RouteSource: "env", ModelSource: "configured", ReportedModel: "claude-opus-x", ReportedModels: 2,
		ExitCode: runner.ExitProvider}})
	log.observe(runner.Event{Kind: runner.EventLaunch, Attempt: runner.Attempt{Index: 2, Runner: runner.Codex}})
	log.observe(runner.Event{Kind: runner.EventAttempt, Attempt: runner.Attempt{Index: 2, Launched: true, Runner: runner.Codex,
		Model: "gpt-fixture", Provider: "https://gw.secret-host.example:9443", RouteSource: "eu-secret-1", ModelSource: "ANTHROPIC_API_KEY=sk",
		ReportedModel: "arn:aws:bedrock eu-secret-1/acct", ReportedModels: 1}})
	log.complete(runner.Result{Elapsed: time.Second})
	rows, _, err := events.Read(path)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows: %+v / %v", rows, err)
	}
	if n, _ := rows[0].Int("reported_models"); n != 2 {
		t.Errorf("reported_models = %d, want 2", n)
	}
	for key, want := range map[string]string{"provider": "gateway", "route_source": "env", "model_source": "configured", "reported_model": "claude-opus-x"} {
		if got, _ := rows[0].Text(key); got != want {
			t.Errorf("first attempt %s = %q, want %q", key, got, want)
		}
	}
	raw, _ := json.Marshal(rows)
	for _, leak := range []string{"secret-host", "https://", "eu-secret-1", "ANTHROPIC_API_KEY"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("the event carries %q: %s", leak, raw)
		}
	}
	for _, key := range []string{"provider", "route_source", "model_source", "reported_model", "reported_models"} {
		if v, ok := rows[1][key]; ok {
			t.Errorf("a value outside the closed words was recorded as %s=%v", key, v)
		}
	}
}
