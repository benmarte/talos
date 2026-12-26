package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
)

func TestUsageHookSelectsOneAndSharesDedup(t *testing.T) {
	dir := eventCheckout(t, `{"events":{"path":"custom/hook.jsonl"}}`)
	t.Setenv("TALOS_USAGE_HOOK", "1")
	promptFile(t, os.Getenv("TALOS_HOME"), "maps/index.json", fmt.Sprintf(`{"owner/project":{"root":%q}}`, dir))
	log := filepath.Join(dir, ".git/custom/hook.jsonl")
	transcript := `{"type":"user","message":{"role":"user","content":"You are the Developer for owner/project, closes #9"}}
{"message":{"id":"a","usage":{"input_tokens":1}}}
{"message":{"id":"a","usage":{"input_tokens":7,"cache_read_input_tokens":100}}}`
	for _, id := range []string{"a", "b"} {
		path := promptFile(t, dir, "s/subagents/agent-"+id+".jsonl", transcript)
		stamp := time.Unix(123456, 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	promptFile(t, dir, "s/subagents/agent-a.meta.json", `{"agentType":"talos:designer"}`)
	promptFile(t, dir, "s.jsonl", transcript)
	t.Setenv("PIPELINE_CONFIG", filepath.Join(dir, "not-the-target.json"))
	runHook := func(payload string) {
		t.Helper()
		var diag bytes.Buffer
		if code := runUsageHook(t.Context(), strings.NewReader(payload), &diag); code != 0 || diag.Len() != 0 {
			t.Fatalf("hook: exit %d: %s", code, &diag)
		}
	}
	for _, payload := range []string{`{`, `[]`, `{"agent_type":"other","transcript_path":"~/s.jsonl"}`, `{"agent_type":"qa","agent_transcript_path":"~/s.jsonl"}`} {
		runHook(payload)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("unexpected log: %v", err)
	}
	runHook(`{"agent_type":"talos:qa","agent_id":"a","transcript_path":"~/s.jsonl"}`)
	runHook(`{"agent_type":"qa","agent_transcript_path":"~/s/subagents/agent-a.jsonl"}`)
	var out bytes.Buffer
	if code := runEventLog(t.Context(), []string{"import-usage", "--transcript", filepath.Join(dir, "s/subagents/agent-a.jsonl")}, nil, &out, io.Discard); code != 0 || !strings.Contains(out.String(), "seen=1") {
		t.Fatalf("manual import: %d %s", code, &out)
	}
	runHook(`{"agent_type":"qa","agent_id":"missing","transcript_path":"~/s.jsonl"}`)
	rows, skipped, err := events.Read(log)
	if err != nil || skipped != 0 || len(rows) != 2 || rows[0]["agent_id"] != "a" || rows[0].Role() != "designer" || rows[1]["agent_id"] != "b" || rows[1].Role() != "developer" {
		t.Fatalf("attribution: %v %v", rows, err)
	}
	if n, _ := rows[0].Int("tokens"); n != 7 {
		t.Fatalf("streamed usage: %v", rows[0])
	}
}

func TestUsageHookDisabledAndCancelled(t *testing.T) {
	input := strings.NewReader("do not read")
	t.Setenv("TALOS_USAGE_HOOK", "0")
	if runUsageHook(t.Context(), input, io.Discard) != 0 || input.Len() != len("do not read") {
		t.Fatal("disabled hook consumed stdin")
	}
	t.Setenv("TALOS_USAGE_HOOK", "1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if runUsageHook(ctx, input, io.Discard) != 0 || input.Len() != len("do not read") {
		t.Fatal("cancelled hook consumed stdin")
	}
}

func TestHooksDispatchPayloadAndIndependentLog(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file"},"agents":{"model":"main-model"},"hooks":{"pre_dispatch":"printf '%s:%s:%s' \"$TALOS_ROLE\" \"$TALOS_ISSUE_NUMBER\" \"$TALOS_WORKTREE_PATH\"","post_stage":"cat > captured; exit 1"}}`)
	var out, diag bytes.Buffer
	if code := runHooks(t.Context(), []string{"pre_dispatch", "qa", "3", "", "work tree"}, nil, &out, &diag); code != 0 || out.String() != "## Context\nqa:3:work tree\n---\n" {
		t.Fatalf("pre: %d %q %s", code, &out, &diag)
	}
	out.Reset()
	diag.Reset()
	t.Setenv("PIPELINE_RUN_ID", "run:1")
	t.Setenv("TALOS_DISPATCH_ID", "2-3")
	args := []string{"post_stage", "stage_complete", "qa", "3", "--summary-file", "absent", "--summary", "-", "--attempt-index", "2", "--tokens", "bad", "--input-tokens", "0", "--runner", "codex", "--effort", "bad"}
	if code := runHooks(t.Context(), args, strings.NewReader("message\n"), &out, &diag); code != 0 || out.Len() != 0 || !strings.Contains(diag.String(), "hooks.post_stage") {
		t.Fatalf("post: %d %q %s", code, &out, &diag)
	}
	data, err := os.ReadFile(filepath.Join(dir, "captured"))
	if err != nil {
		t.Fatal(err)
	}
	row, ok := events.ParseRow(data)
	zero, recorded := row.Int("input_tokens")
	if _, supplied := row["effort"]; !ok || !supplied || row["effort"] != nil || row["tokens"] != nil || !recorded || zero != 0 || row["summary"] != "message" || row["model"] != nil || row["dispatch_id"] != "2-3" {
		t.Fatalf("payload: %s", data)
	}
	log, err := os.ReadFile(filepath.Join(dir, ".git", events.DefaultPath))
	if err != nil || string(log) != string(data)+"\n" {
		t.Fatalf("hook failure lost or altered log: %q %v", log, err)
	}
}

func TestHooksHandReceiptsAndHandoffProof(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file"}}`)
	log := filepath.Join(dir, ".git", events.DefaultPath)
	var out, diag bytes.Buffer
	invokeHook := func(want int, args ...string) string {
		t.Helper()
		out.Reset()
		diag.Reset()
		if code := runHooks(t.Context(), args, nil, &out, &diag); code != want {
			t.Fatalf("%v: exit %d %s", args, code, &diag)
		}
		return out.String()
	}
	invokeHook(2, "hand_event", "qa", "orchestrator", "5")
	invokeHook(2, "stage_effect", "reviewer", "5", "8", "approval", "applied")
	invokeHook(0, "stage_interrupted", "qa", "5", "--attempt-index", "1")
	invokeHook(2, "score_event", "5", "--pr", "8", "--scorer", "review", "--label", "ok", "--score", "NaN")
	for range 2 {
		invokeHook(0, "hand_event", "pr-opened", "orchestrator", "5", "--pr", "8", "--once")
	}
	state := promptFile(t, dir, "state.json", `{"prs":[{"n":8,"issue":5,"head":"abc","stage":"ready","open":["qa"]},{"n":9,"issue":6,"head":"def","stage":"merge"}]}`)
	if got := invokeHook(0, "handoffs", state, "--list", "--qa-after-ci", "--leased", "6"); got != "8 5 abc\n" {
		t.Fatalf("candidates: %q", got)
	}
	invokeHook(0, "handoffs", state, "--qa-after-ci", "--only", "8")
	if got := invokeHook(0, "handoffs", state, "--list", "--qa-after-ci"); got != "9 6 def\n" {
		t.Fatalf("head dedup: %q", got)
	}
	rows, _, err := events.Read(log)
	if err != nil || len(rows) != 2 || rows[0]["source"] != "hand" || rows[1].Kind() != "engineering_handoff" {
		t.Fatalf("receipts: %v %v", rows, err)
	}
}
