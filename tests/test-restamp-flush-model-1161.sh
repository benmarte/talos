#!/usr/bin/env bash
# tests/test-restamp-flush-model-1161.sh -- a flushed failed attempt names its
# own model, and a re-stamp dispatch (TALOS_SHAPE=restamp) runs on the
# restamp_model chain (#1161). A stubbed claude binary records argv; the agent
# script runs from a copy of scripts/.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
mkdir -p "$SANDBOX/tmp"
export TMPDIR="$SANDBOX/tmp"
export TALOS_HOME="$SANDBOX/talos-home"   # an owner's user-level config cannot leak in
unset TALOS_SHAPE TALOS_PROFILE

INST="$SANDBOX/inst"
mkdir -p "$INST"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"
cp -R "$TALOS_ROOT/agents" "$INST/agents"
printf '#!/usr/bin/env bash\nexit 2\n' > "$INST/scripts/pipeline-worktree.sh"
AGENT="$INST/scripts/pipeline-agent.sh"
export RUNNER_LOG="$SANDBOX/runner.log"
EVLOG="$SANDBOX/.git/talos/events.jsonl"

# run <config-json> [role] [shape]: a clean stage; the first claude argv in $ARGV.
run() {
  rm -rf "${SANDBOX:?}/.talos" "${SANDBOX:?}/.git/talos"
  : > "$RUNNER_LOG"
  printf '%s\n' "$1" > talos.pipeline.json
  TALOS_SHAPE="${3:-}" TALOS_ISSUE=7 bash "$AGENT" "${2:-developer}" "the task text" \
    >"$SANDBOX/out.txt" 2>"$SANDBOX/err.txt"
  RC=$?
  ARGV="$(grep '^CLAUDE ARGS' "$RUNNER_LOG" | head -1)"
}
count_model() { printf '%s\n' "$ARGV" | grep -o '\[--model[^]]*\]' | wc -l | tr -d ' '; }
# model_before_prompt <model> <label>
model_before_prompt() {
  case "$ARGV" in
    *"[--model] [$1]"*"[--] ["*) pass "$2" ;;
    *) fail "$2" "${ARGV%%\[--allowedTools\]*}" ;;
  esac
}
# event_model <event>: the `model` of the last such event; None for null.
event_model() {
  python3 -I - "$EVLOG" "$1" <<'PYEOF'
import json, sys
val = "<no event>"
for l in open(sys.argv[1]).read().splitlines():
    e = json.loads(l)
    if e.get("event") == sys.argv[2]:
        val = e.get("model")
print(val)
PYEOF
}

# ── AC1-AC3: a flushed failed attempt names its own model ───────────────────
# The 429 result reports usage but no modelUsage, so no output-reported model
# can mask which config model the event names. Only the primary (opus) fails.
cat > "$SANDBOX/quota.json" <<'TALOS_quotajsonR4mWq8Zt2Lb'
{"type":"result","subtype":"success","is_error":true,"result":"API Error: 429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}","usage":{"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":7,"output_tokens":5}}
TALOS_quotajsonR4mWq8Zt2Lb
export STUB_CLAUDE_JSON_FILE="$SANDBOX/quota.json"
export STUB_CLAUDE_HOOK='case " $* " in *" --model opus "*) STUB_CLAUDE_EXIT=75 ;; *) STUB_CLAUDE_EXIT=0 ;; esac'
run '{"agents": {"runner": "claude", "model": "opus", "fallback": ["alt"],
  "profiles": {"alt": {"runner": "claude", "model": "sonnet"}}}}'
assert_eq "opus" "$(event_model stage_attempt)" "AC1 a flushed stage_attempt names the model its own attempt ran with"
assert_eq "sonnet" "$(event_model stage_complete)" "AC3 the stage_complete after the flush names the finishing attempt's model"
# A profile inherits the base agents keys, so "sets no model" takes a null.
run '{"agents": {"runner": "claude", "model": "opus", "fallback": ["alt"],
  "profiles": {"alt": {"runner": "claude", "model": null}}}}'
assert_eq "opus" "$(event_model stage_attempt)" "AC2 a flushed stage_attempt keeps its model when the next entry sets none"
assert_eq "None" "$(event_model stage_complete)" "AC2 the next entry really ran with no model"
unset STUB_CLAUDE_HOOK STUB_CLAUDE_JSON_FILE

# ── AC4-AC9: a re-stamp dispatch runs on restamp_model ──────────────────────
RS='{"agents": {"roles": {"docs": {"model": "opus", "restamp_model": "haiku"}}}}'
run "$RS" docs restamp
model_before_prompt haiku "AC4 TALOS_SHAPE=restamp passes --model haiku before --"
assert_eq "1" "$(count_model)" "AC4 exactly one --model on a re-stamp"
assert_eq "haiku" "$(event_model stage_complete)" "AC6 the re-stamp stage_complete event names the restamp model"

run '{"agents": {"restamp_model": "sonnet", "roles": {"docs": {"model": "opus"}}}}' docs restamp
model_before_prompt sonnet "AC5 the global restamp_model applies to a role without one"

run '{"agents": {"runner": "custom", "runner_cmd": "printf \"MODEL=%s\" \"$TALOS_MODEL\"", "roles": {"docs": {"model": "opus", "restamp_model": "haiku"}}}}' docs restamp
assert_contains "$(cat "$SANDBOX/out.txt")" "MODEL=haiku" "AC7 a custom runner on a re-stamp sees TALOS_MODEL set to the restamp model"

run "$RS" docs
model_before_prompt opus "AC8 without TALOS_SHAPE the role model is passed"

export STUB_CODEX_EXIT=75
# (The base model is global here: an inherited role model would outrank the
# profile's top-level one.)
run '{"agents": {"runner": "codex", "fallback": ["alt"], "model": "opus", "roles": {"docs": {"restamp_model": "haiku"}},
  "profiles": {"alt": {"runner": "claude", "model": "sonnet"}}}}' docs restamp
unset STUB_CODEX_EXIT
assert_eq "0" "$RC" "AC9 the re-stamp ends on the profile entry"
model_before_prompt sonnet "AC9 a failover profile entry keeps its own model on a re-stamp"
assert_eq "1" "$(count_model)" "AC9 exactly one --model on the profile entry"

finish
