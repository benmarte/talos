#!/usr/bin/env bash
# test-scorers.sh -- sampled LLM-as-judge scorers (#1352): one rubric + config
# per scorer, an independent judge profile, one advisory `scorer` event.
#   AC1 a scorer run records one event with slug/label/score; a malformed judge
#       answer records nothing and does not fail the issue
#   AC2 sampling: sample 0 skips, sample 100 runs, merged_only runs only after a merge
#   AC3 the judge profile resolves independently of the stage's profile
#   AC4 `cost --summary` appends one Scores line per stage profile, after Total
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

SCORE="$TALOS_ROOT/scripts/pipeline-score.sh"
EVENTS="$TALOS_ROOT/scripts/pipeline-events.sh"
HOOKS="$TALOS_ROOT/scripts/pipeline-hooks.sh"
LOG="$SANDBOX/.git/talos/events.jsonl"
export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
export RUNNER_LOG="$SANDBOX/runner.log"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "agents": {"profiles": {"judge-b": {"model": "judge-model-b"}}}}\n' > "$PIPELINE_CONFIG"
unset TALOS_ROLE TALOS_RUN_STARTED TALOS_PROFILE

# The fixture GitHub: one PR closing the issue, and a PM spec comment.
export STUB_PR_LIST='[{"number":9,"state":"OPEN","title":"feat: scorers","headRefName":"feat/issue-1352-x","body":"Closes #1352"}]'
export STUB_ISSUE_TITLE='feat: scorers'
export STUB_ISSUE_BODY='the issue body'
export STUB_ISSUE_COMMENTS_JSON='[{"body":"**PM spec:**\n\nGrade the completed stage."}]'

scorer() {  # <slug> <config-json> [<rubric>]
  mkdir -p "$SANDBOX/scorers/$1"
  printf '%s\n' "$2" > "$SANDBOX/scorers/$1/scorer.json"
  printf '%s\n' "${3:-Judge the stage against the rubric.}" > "$SANDBOX/scorers/$1/rubric.md"
}
judge() {  # <final message> [<exit code>]
  export STUB_CLAUDE_STDOUT="$1" STUB_CLAUDE_EXIT="${2:-0}"
}
run_score() {  # <args...>: sets out / err / rc
  : > "$RUNNER_LOG"
  out="$(bash "$SCORE" "$@" 2>"$SANDBOX/err")"; rc=$?
  err="$(cat "$SANDBOX/err")"
}
field() {  # <JSON line> <key>
  python3 -I -c '
import json, sys
try:
    v = json.loads(sys.argv[1]).get(sys.argv[2], "<absent>")
except ValueError:
    v = "<no event>"
print(json.dumps(v) if not isinstance(v, str) else v)' "$1" "$2"
}
scorer_events() {
  if [ -f "$LOG" ]; then grep -c '"event": "scorer"' "$LOG" || true; else echo 0; fi
}
last_scorer() { [ -f "$LOG" ] && grep '"event": "scorer"' "$LOG" | tail -n 1; }

scorer_json() {  # <slug> <sample> <merged_only>
  scorer "$1" "{\"roles\":[\"developer\"],\"labels\":{\"excellent\":1,\"good\":0.75,\"weak\":0.25,\"bad\":0},\"pass_score\":0.7,\"sample\":$2,\"merged_only\":$3,\"judge_profile\":\"judge-b\"}"
}

# ── AC1 ─────────────────────────────────────────────────────────────────────
scorer_json judge-basic 100 false
judge 'SCORE: good | solid work, one nit'
rm -f "$LOG"
run_score 1352 --role developer --scorer judge-basic
assert_eq "0" "$rc" "AC1 a scored run exits 0"
assert_eq "1" "$(scorer_events)" "AC1 a scored run appends exactly one scorer event"
L="$(last_scorer)"
assert_eq "scorer" "$(field "$L" event)" "AC1 the event is named scorer"
assert_eq "judge-basic" "$(field "$L" scorer)" "AC1 scorer is the slug"
assert_eq "good" "$(field "$L" verdict)" "AC1 verdict is the judge's label"
assert_eq "0.75" "$(field "$L" score)" "AC1 score is that label's configured score"
assert_eq "true" "$(field "$L" pass)" "AC1 pass is score >= pass_score"
assert_eq "judge-model-b" "$(field "$L" model)" "AC1 model is the judge model"
assert_eq "solid work, one nit" "$(field "$L" summary)" "AC1 summary is the one-line rationale"

judge 'no verdict line at all'
rm -f "$LOG"
run_score 1352 --role developer --scorer judge-basic
assert_eq "0" "$rc" "AC1 a judge answer with no SCORE line still exits 0"
assert_eq "0" "$(scorer_events)" "AC1 a judge answer with no SCORE line appends nothing"
assert_contains "$out" "score: skipped reason=judge-answer-malformed" "AC1 a judge answer with no SCORE line prints one skip line"

judge 'SCORE: bogus | not a configured label'
rm -f "$LOG"
run_score 1352 --role developer --scorer judge-basic
assert_eq "0" "$rc" "AC1 an unknown label exits 0"
assert_eq "0" "$(scorer_events)" "AC1 an unknown label appends nothing"
assert_contains "$out" "score: skipped reason=judge-answer-malformed" "AC1 an unknown label prints one skip line"

judge '' 1
rm -f "$LOG"
run_score 1352 --role developer --scorer judge-basic
assert_eq "0" "$rc" "AC1 a failed judge process exits 0"
assert_eq "0" "$(scorer_events)" "AC1 a failed judge process appends nothing"
assert_contains "$out" "score: skipped reason=judge-failed" "AC1 a failed judge process prints one skip line"
unset STUB_CLAUDE_EXIT

# ── AC2 ─────────────────────────────────────────────────────────────────────
judge 'SCORE: excellent | sampled out'
scorer_json sample-zero 0 false
rm -f "$LOG"
run_score 1352 --role developer --scorer sample-zero
assert_eq "0" "$rc" "AC2 sample 0 exits 0"
assert_eq "0" "$(scorer_events)" "AC2 sample 0 skips"
assert_contains "$out" "score: skipped reason=sample" "AC2 sample 0 says why"

scorer_json sample-full 100 false
rm -f "$LOG"
run_score 1352 --role developer --scorer sample-full
assert_eq "1" "$(scorer_events)" "AC2 sample 100 always runs"

judge 'SCORE: excellent | merged only'
scorer_json merged-only 100 true
rm -f "$LOG"
run_score 1352 --role developer --scorer merged-only
assert_eq "0" "$(scorer_events)" "AC2 merged_only with no merged PR skips"
assert_contains "$out" "score: skipped reason=not-merged" "AC2 merged_only with no merged PR says why"

export STUB_PR_LIST='[{"number":9,"state":"MERGED","title":"feat: scorers","headRefName":"feat/issue-1352-x","body":"Closes #1352"}]'
rm -f "$LOG"
run_score 1352 --role developer --scorer merged-only
assert_eq "1" "$(scorer_events)" "AC2 merged_only runs once a merged PR exists"
export STUB_PR_LIST='[{"number":9,"state":"OPEN","title":"feat: scorers","headRefName":"feat/issue-1352-x","body":"Closes #1352"}]'

# ── AC3 ─────────────────────────────────────────────────────────────────────
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "agents": {"profiles": {"stage-a": {"model": "stage-a-model"}, "judge-b": {"model": "judge-model-b"}}}}\n' > "$PIPELINE_CONFIG"
export TALOS_PROFILE=stage-a
export STUB_CLAUDE_HOOK="printf %s \"\${TALOS_PROFILE:-}\" > \"$SANDBOX/judge.profile\""
judge 'SCORE: excellent | independent judge'
scorer_json judge-independent 100 false
rm -f "$LOG" "$SANDBOX/judge.profile"
run_score 1352 --role developer --scorer judge-independent
assert_eq "judge-b" "$(cat "$SANDBOX/judge.profile" 2>/dev/null)" "AC3 the judge process sees TALOS_PROFILE=judge-b"
L="$(last_scorer)"
assert_eq "judge-model-b" "$(field "$L" model)" "AC3 the event model is judge-b's model"
assert_eq "stage-a" "$(field "$L" stage_profile)" "AC3 the event stage_profile is the stage's profile"
unset STUB_CLAUDE_HOOK TALOS_PROFILE
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "agents": {"profiles": {"judge-b": {"model": "judge-model-b"}}}}\n' > "$PIPELINE_CONFIG"

# ── AC4 ─────────────────────────────────────────────────────────────────────
rm -f "$LOG"
bash "$HOOKS" post_stage developer developer 7 --verdict PASS --tokens 100 --summary ok 2>/dev/null
bash "$HOOKS" score_event 7 --pr 9 --scorer s1 --label good --score 0.5 --model m --stage-profile stage-a --rationale r1 2>/dev/null
bash "$HOOKS" score_event 7 --pr 9 --scorer s1 --label excellent --score 1 --model m --stage-profile stage-a --rationale r2 2>/dev/null
bash "$HOOKS" score_event 7 --pr 9 --scorer s2 --label weak --score 0.25 --model m --stage-profile judge-b --rationale r3 2>/dev/null
bash "$HOOKS" score_event 8 --pr 10 --scorer s1 --label bad --score 0 --model m --stage-profile stage-a --rationale r4 2>/dev/null
OUT="$(bash "$EVENTS" cost --summary --issue 7 2>/dev/null)"
assert_contains "$OUT" "Scores: judge-b avg=0.25 n=1" "AC4 one line per stage profile, mean to two decimals"
assert_contains "$OUT" "Scores: stage-a avg=0.75 n=2" "AC4 a profile with two scorer events averages their scores"
assert_eq "ok" "$(printf '%s\n' "$OUT" | awk '/^Total:/{t=NR} /^Scores: stage-a/{s=NR} /^Orchestrator session:/{o=NR} END{print (t && s && o && t<s && s<o) ? "ok" : "bad:" t "," s "," o}')" \
  "AC4 Scores comes after Total and before the session line"

rm -f "$LOG"
bash "$HOOKS" post_stage developer developer 7 --verdict PASS --tokens 100 --summary ok 2>/dev/null
OUT="$(bash "$EVENTS" cost --summary --issue 7 2>/dev/null)"
assert_not_contains "$OUT" "Scores:" "AC4 no scorer event adds no Scores line"

# Scheduled scoring: an open PR, a different merge of this issue, and a
# merge that only mentions the issue must never substitute for PR 12.
batch=0123456789abcdef0123456789abcdef
export STUB_PR_LIST='[
  {"number":9,"state":"OPEN","headRefName":"feat/issue-1352-open","body":"Closes #1352"},
  {"number":10,"state":"MERGED","headRefName":"feat/issue-1352-other","body":"Closes #1352"},
  {"number":11,"state":"MERGED","headRefName":"feat/unrelated","body":"Depends on #1352"},
  {"number":12,"state":"MERGED","headRefName":"feat/target","body":"Fixes #1352"}]'
export STUB_GH_PR_RAW=$'diff --git a/example b/example\n--- a/example\n+++ b/example\n@@ -1 +1 @@\n-before\n+after'
cat > "$PIPELINE_CONFIG" <<'JSON'
{"vcs":{"provider":"github","repo":"acme/widget"},
 "agents":{"profiles":{"stage-a":{"model":"stage-model"},"judge-b":{"model":"judge-model-b"}}},
 "hooks":{"pre_dispatch":"echo pre >> hook.log","post_stage":"echo post >> hook.log"}}
JSON
scheduled() { run_score 1352 --pr "${1:-12}" --role "${2:-developer}" --scorer "${3:-judge-basic}" --batch-id "$batch"; }
no_judge() {
  assert_eq "0" "$rc" "$2 is an advisory skip"
  assert_eq "score: skipped reason=$1" "$out" "$2 prints only a reason"
  assert_eq "" "$(cat "$RUNNER_LOG")" "$2 makes no judge call"
  assert_eq "0" "$(scorer_events)" "$2 has no receipt"
}
rm -f "$LOG"
run_score 1352 --role developer --pr 12 --scorer judge-basic
assert_eq "2" "$rc" "a PR requires a batch id"
run_score 1352 --role developer --batch-id "$batch" --scorer judge-basic
assert_eq "2" "$rc" "a batch requires a PR"
run_score 1352 --pr 12 --batch-id "$batch" --scorer judge-basic
assert_eq "2" "$rc" "a batch requires an explicit role"
run_score 1352 --pr 12 --batch-id "$batch" --role developer
assert_eq "2" "$rc" "a batch cannot expand to every scorer"
run_score 1352 --pr 12 --batch-id short --role developer --scorer judge-basic
assert_eq "2" "$rc" "a malformed batch id is rejected"
scheduled '12x'
assert_eq "2" "$rc" "a nonnumeric PR is rejected"
scheduled 0
assert_eq "2" "$rc" "a nonpositive PR is rejected"
run_score 0 --pr 12 --batch-id "$batch" --role developer --scorer judge-basic
assert_eq "2" "$rc" "a nonpositive issue is rejected"
scheduled 12 qa
no_judge role-mismatch "an explicit scorer for the wrong role"
scheduled 12 developer sample-zero
no_judge sample "a sampled-out scheduled judge"
scorer invalid '{"roles":["qa,developer"],"labels":{"good":1},"pass_score":1,"sample":100,"judge_profile":"judge-b"}'
scheduled 12 developer invalid
no_judge scorer-invalid "a malformed role list"
scheduled 9
no_judge not-merged "an open PR when another PR merged"
scheduled 11
no_judge not-merged "a mere issue mention"
STUB_ISSUE_COMMENTS_JSON='[]' scheduled
no_judge no-spec "an issue body without a PM spec"
STUB_ISSUE_COMMENTS_JSON='[{"body":"**PM spec:**\n "}]' scheduled
no_judge no-spec "an empty PM spec"
STUB_GH_PR_RAW='' scheduled
no_judge no-diff "an absent diff"
STUB_GH_PR_RAW=$'diff --git a/example b/example\n--- a/example\n+++ b/example\n@@ -1 +1 @@\n-before' scheduled
no_judge no-diff "a malformed diff"

# A valid issue handoff for a *different* branch still cannot identify PR 12.
mkdir -p .git/talos/handoff
head="$(git commit-tree "$(git mktree </dev/null)" -m fixture)"
git update-ref refs/heads/feat/issue-1352-open "$head"
printf '{"v":1,"issue":1352,"branch":"feat/issue-1352-open","head":"%s","stage":"developer","criteria_done":[],"criteria_remaining":[],"decisions":[],"next_step":"OTHER-HANDOFF","ts":"2026-01-01T00:00:00Z"}\n' "$head" > .git/talos/handoff/1352.json
assert_contains "$(bash "$TALOS_ROOT/scripts/pipeline-worktree.sh" handoff 1352)" "OTHER-HANDOFF" "fixture handoff is valid"
export STUB_CLAUDE_HOOK='printf "%s:%s:%s:%s:%s" "${TALOS_RESULT_READONLY:-}" "${TALOS_ISSUE:-}" "${TALOS_PR:-}" "${TALOS_RUN_STARTED:-}" "${TALOS_ISSUE_NUMBER:-}" > judge.env'
export STUB_CLAUDE_JSON_FILE="$SANDBOX/answer.json"
printf '%s\n' '{"result":"SCORE: good | private rationale","usage":{"input_tokens":12,"output_tokens":3,"cache_creation_input_tokens":4,"cache_read_input_tokens":76}}' > "$STUB_CLAUDE_JSON_FILE"
: > "$GH_LOG"
TALOS_ISSUE=999 TALOS_PR=999 TALOS_RUN_STARTED=yes TALOS_PROFILE=stage-a scheduled
assert_eq "0" "$rc" "scheduled scoring exits successfully"
assert_eq "score: judge-basic label=good score=0.75 pass=true" "$out" "only the score protocol is printed"
assert_eq "1::::" "$(cat judge.env)" "the scheduled judge is read-only and detached from the live stage"
assert_contains "$(cat "$GH_LOG")" "/pulls/12" "the selected PR supplies the diff"
assert_contains "$(cat "$RUNNER_LOG")" "+after" "the judge receives the patch"
assert_not_contains "$(cat "$RUNNER_LOG")" "OTHER-HANDOFF" "no unrelated issue handoff is graded"
assert_file_absent "$SANDBOX/hook.log" "scheduled scoring runs neither stage hook"
assert_eq "1" "$(grep -c . "$LOG")" "no stage event charges the judge a second time"
L="$(last_scorer)"
assert_eq "12" "$(field "$L" pr)" "the receipt binds the requested PR, not the first merge"
assert_eq "1352" "$(field "$L" issue)" "the receipt binds the requested issue"
assert_eq "developer" "$(field "$L" stage)" "the receipt binds the graded role"
assert_eq "orchestrator" "$(field "$L" role)" "the receipt is not a stage run"
assert_eq "$batch" "$(field "$L" quality_batch)" "the batch id survives unchanged"
assert_eq "unknown" "$(field "$L" stage_profile)" "an inherited profile cannot describe historical work"
assert_eq "null" "$(field "$L" tokens)" "judge usage is not charged to a stage"
assert_eq "19" "$(field "$L" judge_tokens)" "non-cache-read judge tokens"
assert_eq "12" "$(field "$L" judge_input_tokens)" "judge input"
assert_eq "3" "$(field "$L" judge_output_tokens)" "judge output"
assert_eq "4" "$(field "$L" judge_cache_write_tokens)" "judge cache writes"
assert_eq "76" "$(field "$L" judge_cache_read_tokens)" "judge cache reads"
unset STUB_CLAUDE_JSON_FILE STUB_CLAUDE_HOOK
rm -f "$LOG"
judge 'SCORE: weak | private rationale'
scheduled
assert_eq "score: judge-basic label=weak score=0.25 pass=false" "$out" "an unmetered judge can still score"
assert_eq "<absent>" "$(field "$(last_scorer)" judge_tokens)" "an unmetered judge is not a zero-token judge"
rm -f "$LOG"
judge $'SCORE: weak | first\nSCORE: excellent | second'
scheduled
assert_eq "score: skipped reason=judge-answer-malformed" "$out" "contradictory verdicts are rejected"
assert_eq "0" "$(scorer_events)" "ambiguous judge answers have no receipt"

finish
