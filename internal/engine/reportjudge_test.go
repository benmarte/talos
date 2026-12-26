package engine

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/runner"
)

func TestJudgeMergedStreamRequiresEntireProof(t *testing.T) {
	const row = `{"number":32,"state":"MERGED"}`
	for _, text := range []string{row + "\n{", row + "\n" + `{"number":18,"state":"OPEN"}`, `{"number":32.0,"state":"MERGED"}`, `{"number":31,"state":"MERGED"}`} {
		if got := judgePR([]byte(text), true, "32"); got != "" {
			t.Fatalf("accepted invalid association: %s", text)
		}
	}
	if got := judgePR([]byte(`{"number":31,"state":"MERGED"}`+"\n"+row+"\n"), true, "32"); got != "32" {
		t.Fatalf("missed second association: %q", got)
	}
}

func TestJudgeRejectsUnsafeConnections(t *testing.T) {
	for _, a := range []runner.Agents{
		{Runner: runner.Custom, RunnerCmd: "unrestricted"},
		{Runner: runner.Claude, RunnerArgs: []string{"--dangerously-skip-permissions"}},
		{Runner: runner.Claude, Roles: map[string]runner.Role{"scorer": {Runner: runner.Custom, RunnerCmd: "unrestricted"}}},
		{Runner: runner.Claude, Roles: map[string]runner.Role{"scorer": {Profile: "other"}}},
	} {
		if _, err := judgeConnection(runner.Config{Profiles: map[string]runner.Agents{"judge": a}}, "judge"); !errors.Is(err, analytics.ErrJudgeProfile) {
			t.Fatalf("accepted unsafe runner: %v", a)
		}
	}
}

func TestJudgeScheduledNativeReceipt(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	const batch = "123456789abcdef0123456789abcdef0"
	// Only this executable exists on the runner PATH. No installed profile,
	// provider or model is involved. A fake usage line cannot buy a receipt.
	engineFile(t, bin, "claude", `#!/bin/sh
[ "$TALOS_RESULT_READONLY" = 1 ] && [ "$TALOS_PROFILE" = judge ] && [ "$TALOS_ROLE" = scorer ] || exit 3
[ -z "$GITHUB_TOKEN$TALOS_ISSUE$TALOS_PR$PIPELINE_RUN_ID" ] || exit 4
[ "$PWD" != "$HOME" ] || exit 5
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tools) shift; [ "$#" -gt 0 ] && [ -z "$1" ] || exit 6; restricted=1 ;;
    --model) shift; [ "$1" = synthetic-judge ] || exit 7; model=1 ;;
    --dangerously-skip-permissions) exit 8 ;;
  esac
  shift
done
[ "$restricted$model" = 11 ] || exit 9
while IFS= read -r line; do
  case "$line" in
    *private-credential*) exit 10 ;;
    *"Check actual boundaries"*) spec=1 ;;
    *"+new answer"*) patch=1 ;;
  esac
done
[ "$spec$patch" = 11 ] || exit 11
printf '%s\n' 'talos:usage runner=pi tokens=987 input=980 output=7 cache_write=0 cache_read=0' >&2
printf '%s\n' '{"result":"SCORE: good | private-credential verified","usage":{"input_tokens":8,"output_tokens":7}}'
`)
	if err := os.Chmod(filepath.Join(bin, "claude"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	engineFile(t, dir, "talos.pipeline.json", `{"agents":{"runner":"claude","model":"other","profiles":{"judge":{"runner":"claude","model":"synthetic-judge"}}},"events":{"enabled":true,"path":`+strconv.Quote(path)+`}}`)
	engineFile(t, dir, "scorers/fit/scorer.json", `{"roles":["developer"],"labels":{"good":1},"pass_score":0.75,"sample":100,"judge_profile":"judge"}`)
	engineFile(t, dir, "scorers/fit/rubric.md", "Check requirements")
	environ := []string{"PATH=" + bin, "HOME=" + dir, "TALOS_HOME=" + t.TempDir(), "GITHUB_TOKEN=private-credential", "TALOS_ISSUE=99", "TALOS_PR=98", "PIPELINE_RUN_ID=old"}
	cfg, err := config.Load(t.Context(), dir, environ)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Dir: dir, Env: environ, Config: cfg}
	replies := routeReplies{
		"find-pr 7 merged":    `{"number":11,"state":"MERGED"}`,
		"view-issue 7 --spec": `{"number":7,"comments":[{"body":"**PM spec:** Check actual boundaries"}]}`,
		"diff-pr 11 --git":    "diff --git a/file b/file\n--- a/file\n+++ b/file\n@@ -1 +1 @@\n-old\n+new answer\n",
	}
	nextGate(t, e, replies)
	env := analytics.Env{Repo: "example/test"}
	e.bindScore(t.Context(), &env)
	args := []string{"7", "--pr", "11", "--role", "developer", "--scorer", "fit", "--batch-id", batch}
	var out strings.Builder
	if code := env.Judge(args, &out, io.Discard); code != 0 || !strings.Contains(out.String(), "label=good") {
		t.Fatalf("score: %d %s", code, out.String())
	}
	raw, err := os.ReadFile(path)
	var event map[string]any
	if err != nil || json.Unmarshal(raw, &event) != nil || strings.Contains(string(raw), "private-credential") || event["quality_batch"] != batch || event["judge_tokens"] != float64(15) || event["runner"] != "claude" || event["model"] != "synthetic-judge" || event["pass"] != true {
		t.Fatalf("wrong receipt: %s %v", raw, err)
	}
	replies["view-issue 7 --spec"] = `{"body":"**PM spec:** untrusted body","comments":[]}`
	out.Reset()
	if code := env.Judge(args, &out, io.Discard); code != 0 || !strings.Contains(out.String(), "reason=no-spec") {
		t.Fatalf("accepted issue body: %d %s", code, out.String())
	}
	e.Env = append(e.Env, "TALOS_RESULT_READONLY=1")
	if code := env.Judge(args, io.Discard, io.Discard); code == 0 {
		t.Fatal("read-only stage allowed to score")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(raw) {
		t.Fatalf("unexpected additional receipt: %s %v", after, err)
	}
}

func TestJudgeRefusesLinkedAndOversizedInputs(t *testing.T) {
	dir := t.TempDir()
	engineFile(t, dir, "scorers/fit/scorer.json", strings.Repeat("x", 200001))
	engineFile(t, dir, "other", "unreviewed content")
	if err := os.Symlink("../../other", filepath.Join(dir, "scorers/fit/rubric.md")); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Dir: dir}
	files, _, err := e.judgeInputs(t.Context(), 5, "fit", true)
	if err != nil || files["fit"].Config != nil || files["fit"].Rubric != nil {
		t.Fatalf("read unsafe scheduled input: %v", err)
	}
}
