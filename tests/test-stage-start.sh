#!/usr/bin/env bash
# test-stage-start.sh -- covers #550: the `stage_start` event that makes the
# harness status line show a running stage.
#   (a) pipeline-hooks.sh stage_start <role> <issue> [--pr N]: one event line in
#       the events log (role orchestrator, so no cost/spend report counts it),
#       never the hooks.post_stage command, nothing when events.enabled is false
#   (b) talos.sh prompt <role> ... writes it once the prompt is rendered, except an
#       adapter's TALOS_PROMPT_ONLY=1 render outside a driver
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export STUB_PR_HEAD_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

HOOKS="$TALOS_ROOT/scripts/pipeline-hooks.sh"
EVENTS="$TALOS_ROOT/scripts/pipeline-events.sh"
TALOS="$TALOS_ROOT/scripts/talos.sh"
LOG="$SANDBOX/.git/talos/events.jsonl"
export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"

# field FILE-LINE KEY: one key from a JSON line (python3 -I).
field() { python3 -I -c 'import json,sys; v=json.loads(sys.argv[1]).get(sys.argv[2], "<absent>"); print(json.dumps(v) if not isinstance(v, str) else v)' "$1" "$2"; }
lines() { [ -f "$LOG" ] && wc -l < "$LOG" | tr -d ' ' || echo 0; }

# ── (a) the writer ──────────────────────────────────────────────────────────
rm -f "$LOG"
OUT="$(bash "$HOOKS" stage_start developer 5 --pr 7 2>"$SANDBOX/err")"; RC=$?
assert_eq "0" "$RC" "stage_start exits 0"
assert_eq "" "$OUT" "stage_start prints nothing on stdout"
assert_eq "1" "$(lines)" "one line appended"
L="$(tail -n 1 "$LOG")"
assert_eq "stage_start" "$(field "$L" event)" "event is stage_start"
assert_eq "orchestrator" "$(field "$L" role)" "role is orchestrator (never a stage row in cost reports)"
assert_eq "developer" "$(field "$L" stage)" "the dispatched stage is recorded"
assert_eq "5" "$(field "$L" issue)" "issue"
assert_eq "7" "$(field "$L" pr)" "pr"
case "$(field "$L" ts)" in 20[0-9][0-9]-*T*Z) pass "ts is a UTC ISO-8601 stamp" ;; *) fail "ts is a UTC ISO-8601 stamp" "$L" ;; esac

bash "$HOOKS" stage_start validator 5 2>/dev/null
L="$(tail -n 1 "$LOG")"
assert_eq "null" "$(field "$L" pr)" "no --pr: pr is null"

# Never the hooks.post_stage command: that one is for finished stages.
printf '%s' "{\"hooks\": {\"post_stage\": \"touch $SANDBOX/hook-ran\"}}" > "$SANDBOX/talos.pipeline.json"
bash "$HOOKS" stage_start qa 5 --pr 7 2>/dev/null
assert_file_absent "$SANDBOX/hook-ran" "hooks.post_stage is not run for stage_start"
assert_eq "3" "$(lines)" "the event is still logged with a hook configured"

printf '%s' '{"events": {"enabled": false}}' > "$SANDBOX/talos.pipeline.json"
bash "$HOOKS" stage_start qa 5 2>/dev/null; RC=$?
assert_eq "0" "$RC" "events.enabled false: still exit 0"
assert_eq "3" "$(lines)" "events.enabled false: nothing appended"
rm -f "$SANDBOX/talos.pipeline.json"

bash "$HOOKS" stage_start developer abc >/dev/null 2>&1; RC=$?
assert_eq "2" "$RC" "a non-numeric issue is a usage error"
bash "$HOOKS" stage_start >/dev/null 2>&1; RC=$?
assert_eq "2" "$RC" "no arguments is a usage error"
bash "$HOOKS" stage_start 'dev;rm' 5 >/dev/null 2>&1; RC=$?
assert_eq "2" "$RC" "a role that is not [a-z-] is a usage error"
assert_eq "3" "$(lines)" "usage errors append nothing"

# A wait and a later decision on the same PR can be attributed without
# relying on adjacent lines, even if another attempt finishes in between.
rm -f "$LOG"
(
  export PIPELINE_RUN_ID=run-21 TALOS_DISPATCH_ID=21-1 TALOS_DISPATCH_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  bash "$HOOKS" stage_start qa 5 --pr 7
  TALOS_DISPATCH_ID=21-2 bash "$HOOKS" post_stage stage_complete qa 5 --pr 7 --verdict PASS --tokens 42
  bash "$HOOKS" post_stage stage_complete qa 5 --pr 7 --verdict PASS --tokens 17
  TALOS_QA_CI_PENDING=1 bash "$HOOKS" post_stage qa qa 5 --pr 7 --verdict FAIL
  bash "$HOOKS" run_end 'action=wait reason=ci-pending issue=5 pr=7'
)
joined="$(python3 -I -c '
import json,sys
events = [json.loads(line) for line in open(sys.argv[1])]
assert all(e["run_id"] == "run-21" for e in events)
start, other, complete, verdict, end = events
assert start["input_sha"] == complete["sha"] == verdict["input_sha"] == "a"*40
assert other["dispatch_id"] != start["dispatch_id"] == verdict["dispatch_id"]
print(sum(e["tokens"] for e in events if e["event"] == "stage_complete" and e["dispatch_id"] == verdict["dispatch_id"]), verdict["reason"], end["reason"])' "$LOG")"
assert_eq "17 ci-pending ci-pending" "$joined" "a wait is joined only to the matching runner attempt"

rm -f "$LOG"
(
  export PIPELINE_RUN_ID=run-21 TALOS_DISPATCH_ID=21-3 TALOS_DISPATCH_SHA="$STUB_PR_HEAD_SHA"
  digest="$(printf '%064d' 1)"
  export TALOS_RESULT_CONTEXT="$STUB_PR_HEAD_SHA:spec-1234567890abcdef:$digest:$digest"
  bash "$HOOKS" stage_start reviewer 5 --pr 7
  bash "$HOOKS" post_stage stage_attempt reviewer 5 --pr 7 --verdict FAIL --attempt-index 1 --attempt reviewer:2:3
  bash "$HOOKS" post_stage stage_complete reviewer 5 --pr 7 --verdict PASS --tokens 42 --attempt-index 2
  TALOS_RESULT_DIGEST="$digest" TALOS_RESULT_EFFECT=findings bash "$HOOKS" post_stage reviewer reviewer 5 --pr 7 --verdict CHANGES
  TALOS_RESULT_CONTEXT=private-text bash "$HOOKS" stage_start reviewer 5 --pr 7
)
python3 -I - "$LOG" <<'PY'
import json, sys
a, retry, b, c, d = map(json.loads, open(sys.argv[1]))
for key in ('base_sha','spec_key','policy_digest','environment_digest'):
    assert a[key] == retry[key] == b[key] == c[key] and key not in d
assert retry['sha'] == retry['input_sha'] == b['sha'] == a['input_sha']
assert retry['attempt_index'] == 1 and b['attempt_index'] == 2
assert retry['attempt'] == {'stage': 'reviewer', 'count': 2, 'total': 3}
assert 'attempt_index' not in c and 'effect' not in retry
assert b['verdict'] == 'PASS' and 'effect' not in b
assert c['verdict'] == 'CHANGES' and c['effect'] == 'findings' and len(c['result_digest']) == 64
assert 'private-text' not in str(d)
PY
assert_eq "0" "$?" "immutable inputs join across stages; process success is not a passing decision"

rm -f "$LOG"
(
  export PIPELINE_RUN_ID=run-21 TALOS_DISPATCH_ID=21-3
  bash "$HOOKS" post_stage stage_attempt qa 5 --verdict FAIL --attempt qa:1:3
  bash "$HOOKS" post_stage stage_attempt qa 5 --verdict FAIL --attempt-index 0
  PIPELINE_RUN_ID='' bash "$HOOKS" post_stage stage_attempt qa 5 --verdict FAIL --attempt-index 1
  TALOS_DISPATCH_ID=invalid bash "$HOOKS" post_stage stage_attempt qa 5 --verdict FAIL --attempt-index 1
)
python3 -I - "$LOG" <<'PY'
import json, sys
events = list(map(json.loads, open(sys.argv[1])))
assert len(events) == 4
assert all('attempt_index' not in e and 'dispatch_id' not in e for e in events)
PY
assert_eq 0 "$?" "legacy rounds, invalid slots and incomplete identities cannot identify a retry"

# An interrupted launch needs a whole identity, and evidence that cannot be read
# as a plain file is unknown (null), not an observation that nothing was written.
rm -f "$LOG"
printf 'post-approval\n' > journal; ln -s journal journal-link; : > journal-empty
(
  export PIPELINE_RUN_ID=run-21 TALOS_DISPATCH_ID=21-3
  bash "$HOOKS" stage_interrupted qa 5 --attempt-index 1 --writes journal-link --qa-results absent
  bash "$HOOKS" stage_interrupted qa 5 --attempt-index 1 --writes journal-empty
  bash "$HOOKS" stage_interrupted qa 5 --attempt-index 0 --writes journal
  TALOS_DISPATCH_ID='' bash "$HOOKS" stage_interrupted qa 5 --attempt-index 1
  PIPELINE_RUN_ID='' bash "$HOOKS" stage_interrupted qa 5 --attempt-index 1
) 2>/dev/null
rm -f journal journal-link journal-empty
python3 -I - "$LOG" <<'PY'
import json, sys
linked, empty = map(json.loads, open(sys.argv[1]))
assert linked['observed_writes'] is linked['observed_criteria'] is None
assert empty['observed_writes'] == [] and empty['verified'] is False
PY
assert_eq 0 "$?" "an interruption is identified, and unreadable evidence stays unknown"

# Effect attempts are local, body-free receipts, not extra stage runs. Simulate
# the docs re-stamp failure path: done removes the stale label after its decision.
rm -f "$LOG"
(
  export PIPELINE_RUN_ID=run-21 TALOS_DISPATCH_ID=21-4 TALOS_DISPATCH_SHA="$STUB_PR_HEAD_SHA"
  export TALOS_RESULT_CONTEXT="$(printf '%040d' 2):spec-1234567890abcdef:$(printf '%064d' 3):$(printf '%064d' 4)"
  export TALOS_RESULT_DIGEST="$(printf '%064d' 5)" TALOS_RESULT_EFFECT=approval
  export TALOS_HOOK_SUMMARY=PRIVATE TALOS_HOOK_DETAILS=PRIVATE
  bash "$HOOKS" stage_start docs 5 --pr 7
  bash "$HOOKS" post_stage stage_complete docs 5 --pr 7 --verdict PASS --tokens 42
  printf '%s' "{\"hooks\":{\"post_stage\":\"touch $SANDBOX/effect-hook\"}}" > talos.pipeline.json
  bash "$HOOKS" stage_effect docs 5 7 restamp-failure started <<< PRIVATE
  rm -f talos.pipeline.json
  TALOS_RESULT_EFFECT=restamp-failure bash "$HOOKS" post_stage docs docs 5 --pr 7 --verdict RESTAMP_FAIL
  printf '%s' "{\"hooks\":{\"post_stage\":\"touch $SANDBOX/effect-hook\"}}" > talos.pipeline.json
  bash "$HOOKS" stage_effect docs 5 7 restamp-failure applied
  bash "$HOOKS" stage_effect docs 5 7 PRIVATE started
  bash "$HOOKS" stage_effect docs 5 7 blocked PRIVATE
  TALOS_RESULT_DIGEST=PRIVATE bash "$HOOKS" stage_effect docs 5 7 blocked failed
  TALOS_RESULT_CONTEXT=PRIVATE bash "$HOOKS" stage_effect docs 5 7 restamp applied
  TALOS_DISPATCH_ID='' bash "$HOOKS" stage_effect docs 5 7 blocked failed
  printf '%s' '{"events":{"enabled":false}}' > talos.pipeline.json
  bash "$HOOKS" stage_effect docs 5 7 restamp applied
  rm -f talos.pipeline.json
) > effect-out 2> effect-err
assert_eq '' "$(cat effect-out)" "stage_effect is silent on stdout"
assert_not_contains "$(cat effect-err "$LOG")" PRIVATE "bad receipts, stdin and hook environment stay private"
assert_file_absent "$SANDBOX/effect-hook" "write receipts do not invoke post_stage"
python3 -I - "$LOG" <<'PY'
import json, sys
start, run, attempted, decision, completed = map(json.loads, open(sys.argv[1]))
for receipt, state in ((attempted, 'started'), (completed, 'applied')):
    assert receipt['event'] == 'stage_effect' and receipt['state'] == state
    assert receipt['role'] == 'orchestrator' and receipt['stage'] == 'docs'
    assert receipt['effect'] == decision['effect'] == 'restamp-failure'
    assert receipt['result_digest'] == decision['result_digest'] == '5'.zfill(64)
    for key in ('run_id','dispatch_id','issue','pr','input_sha','result_version','base_sha',
                'spec_key','policy_digest','environment_digest'):
        assert receipt[key] == start[key] == run[key] == decision[key]
    assert not {'summary','details','body','tokens','verdict'} & receipt.keys()
PY
assert_eq 0 "$?" "only complete, enabled receipts join the decision; argv takes precedence over stale effect"
out="$(bash "$EVENTS" replay --file "$LOG" --run-id run-21 --json)"
python3 -I -c '
import json,sys
row, = json.loads(sys.argv[1])["dispatches"]
assert row["execution"] == "PASS" and row["decision"] == "RESTAMP_FAIL" and row["usage"]["tokens"] == 42
assert row["effect_state"] == "applied" and not row["effect_uncertain"] and not row["gaps"]
assert row["order"]["effect_started"] < row["order"]["decision"] < row["order"]["effect_applied"]
' "$out"
assert_eq 0 "$?" "replay joins a completed label removal after the docs decision"

# Reports ignore it: the cost figures do not change.
rm -f "$LOG"
printf '{"event":"developer","role":"developer","issue":5,"pr":7,"verdict":"PR_OPENED","tokens":1000,"tool_uses":3,"duration_s":9,"ts":"2026-10-01T00:00:00Z"}\n' > "$LOG"
BEFORE="$(bash "$EVENTS" cost --issue 5 --json)"
LINE_BEFORE="$(bash "$EVENTS" cost --issue 5 --line)"
bash "$HOOKS" stage_start developer 5 --pr 7 2>/dev/null
assert_eq "$BEFORE" "$(bash "$EVENTS" cost --issue 5 --json)" "cost --json is unchanged by a stage_start"
assert_eq "$LINE_BEFORE" "$(bash "$EVENTS" cost --issue 5 --line)" "cost --line is unchanged by a stage_start"

# ── (b) talos.sh prompt writes it ───────────────────────────────────────────
rm -f "$LOG"
bash "$TALOS" prompt developer --issue 5 > "$SANDBOX/out" 2>"$SANDBOX/err"; RC=$?
PF="$(sed -n 's/^prompt_file=//p' "$SANDBOX/out")"; [ -z "$PF" ] || rm -f "${PF:?}"
assert_eq "0" "$RC" "prompt developer renders"
assert_eq "prompt_file=$PF" "$(cat "$SANDBOX/out")" "prompt's stdout is still only the prompt_file line"
assert_eq "" "$(cat "$SANDBOX/err")" "and its stderr stays empty"
assert_eq "1" "$(lines)" "prompt wrote one event"
L="$(tail -n 1 "$LOG")"
assert_eq "stage_start" "$(field "$L" event)" "prompt developer: stage_start"
assert_eq "orchestrator" "$(field "$L" role)" "prompt developer: role orchestrator"
assert_eq "developer" "$(field "$L" stage)" "prompt developer: stage developer"
assert_eq "5" "$(field "$L" issue)" "prompt developer: issue"

bash "$TALOS" prompt qa --issue 5 --pr 9 > "$SANDBOX/out" 2>/dev/null
PF="$(sed -n 's/^prompt_file=//p' "$SANDBOX/out")"; [ -z "$PF" ] || rm -f "${PF:?}"
L="$(tail -n 1 "$LOG")"
assert_eq "qa" "$(field "$L" stage)" "prompt qa: stage qa"
assert_eq "9" "$(field "$L" pr)" "prompt qa --pr 9: pr recorded"
assert_eq "stage_start" "$(field "$L" event)" "prompt qa inline: stage_start"

# An adapter's render starts nothing: pipeline-agent.sh writes the launch. A judge's
# prompt still pins its head. Only the value 1 counts, and a driver's dispatch ignores it.
rm -f "$LOG"
preview() {  # <prompt args...>: one TALOS_PROMPT_ONLY=1 render, its text in $TEXT
  TALOS_PROMPT_ONLY="${ONLY-1}" bash "$TALOS" prompt "$@" > "$SANDBOX/out" 2>/dev/null; RC=$?
  PF="$(sed -n 's/^prompt_file=//p' "$SANDBOX/out")"; TEXT=""
  [ -z "$PF" ] || { TEXT="$(cat "$PF")"; rm -f "${PF:?}"; }
}
preview developer --issue 5
assert_eq "0" "$RC" "prompt only: developer renders"
RECEIPT="$SANDBOX/.git/talos/stage-start/qa-pr9"; rm -f "$RECEIPT"
preview qa --issue 5 --pr 9
assert_eq "0" "$RC" "prompt only: qa renders"
assert_eq "0" "$(lines)" "prompt only: no event of any kind"
read -r _at SHA ID _rest < "$RECEIPT"
assert_eq "$STUB_PR_HEAD_SHA" "$SHA" "prompt only: the fresh head is pinned"
assert_contains "$TEXT" "TALOS_DISPATCH_ID=$ID TALOS_DISPATCH_SHA=$SHA" "prompt only: the prompt carries that pin"
ONLY=0 preview developer --issue 5
assert_eq "1" "$(lines)" "TALOS_PROMPT_ONLY=0 is an ordinary dispatch"
export PIPELINE_RUN_ID=run-22 TALOS_DISPATCH_ID=22-1 TALOS_DISPATCH_SHA="$STUB_PR_HEAD_SHA"
preview qa --issue 5 --pr 9
unset PIPELINE_RUN_ID TALOS_DISPATCH_ID TALOS_DISPATCH_SHA
L="$(tail -n 1 "$LOG")"
assert_eq "2 stage_start qa run-22 22-1" "$(lines) $(field "$L" event) $(field "$L" stage) $(field "$L" run_id) $(field "$L" dispatch_id)" "a driver's dispatch ignores TALOS_PROMPT_ONLY"

N="$(lines)"
bash "$TALOS" prompt nonsense --issue 5 >/dev/null 2>&1; RC=$?
assert_eq "2" "$RC" "an unknown role is still a usage stop"
bash "$TALOS" prompt developer >/dev/null 2>&1
assert_eq "$N" "$(lines)" "a prompt that does not render writes no event"

# A scripts dir without the hooks script still renders (an old partial install).
mkdir -p "$SANDBOX/t-nohooks"
cp -R "$TALOS_ROOT/scripts" "$SANDBOX/t-nohooks/scripts"
cp -R "$TALOS_ROOT/templates" "$SANDBOX/t-nohooks/templates"
rm -f "$SANDBOX/t-nohooks/scripts/pipeline-hooks.sh"
bash "$SANDBOX/t-nohooks/scripts/talos.sh" prompt developer --issue 5 > "$SANDBOX/out" 2>"$SANDBOX/err"; RC=$?
PF="$(sed -n 's/^prompt_file=//p' "$SANDBOX/out")"; [ -z "$PF" ] || rm -f "${PF:?}"
assert_eq "0" "$RC" "no pipeline-hooks.sh: prompt still renders"
assert_eq "" "$(cat "$SANDBOX/err")" "no pipeline-hooks.sh: silently"

[ "$_FAIL" -eq 0 ] || { printf '%d failed\n' "$_FAIL" >&2; exit 1; }
printf 'test-stage-start: %d passed\n' "$_PASS"
