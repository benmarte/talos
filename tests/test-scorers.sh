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

finish
