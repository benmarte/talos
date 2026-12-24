#!/usr/bin/env bash
# tests/test-claude-runner-effort.sh -- the built-in claude runner passes the
# attempt's resolved effort as `--effort <level>` (#1132). A stubbed claude
# binary records argv; the agent script runs from a copy of scripts/.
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
FIX="$TALOS_ROOT/tests/fixtures/runner-usage"
EVLOG="$SANDBOX/.git/talos/events.jsonl"
ERR="$SANDBOX/err.txt"

clean() { rm -rf "${SANDBOX:?}/.talos" "${SANDBOX:?}/.git/talos"; : > "$RUNNER_LOG"; }
# stage [role]: one stage with the config in place; the first claude argv in $ARGV.
stage() {
  TALOS_ISSUE=7 bash "$AGENT" "${1:-developer}" "the task text" >"$SANDBOX/out.txt" 2>"$ERR"
  RC=$?
  ARGV="$(grep '^CLAUDE ARGS' "$RUNNER_LOG" | head -1)"
}
# run <config-json> [role]: a clean stage under that config.
run() { clean; printf '%s\n' "$1" > talos.pipeline.json; stage "${2:-developer}"; }
# count_effort: how many --effort / --effort=<x> flags $ARGV carries.
count_effort() { printf '%s\n' "$ARGV" | grep -o '\[--effort[^]]*\]' | wc -l | tr -d ' '; }
# effort_before_prompt <level> <label>
effort_before_prompt() {
  case "$ARGV" in
    *"[--effort] [$1]"*"[--]") pass "$2" ;;
    *) fail "$2" "$ARGV" ;;
  esac
}
# event_effort [event]: the `effort` of the last such event; <absent> when the
# event has no such key, None for null.
event_effort() {
  python3 -I - "$EVLOG" "${1:-stage_complete}" <<'PYEOF'
import json, sys
val = "<no event>"
for l in open(sys.argv[1]).read().splitlines():
    e = json.loads(l)
    if e.get("event") == sys.argv[2]:
        val = e["effort"] if "effort" in e else "<absent>"
print(val)
PYEOF
}

# ── AC1 / AC2: role and global effort, JSON and plain mode ──────────────────
for _mode in json plain; do
  if [ "$_mode" = json ]; then
    export STUB_CLAUDE_JSON_FILE="$FIX/claude-ok.json" STUB_CLAUDE_TEXT_FILE="$FIX/claude-ok.txt"
    _cap=true
  else
    unset STUB_CLAUDE_JSON_FILE STUB_CLAUDE_TEXT_FILE
    _cap=false
  fi
  run '{"agents": {"capture_usage": '"$_cap"', "roles": {"developer": {"effort": "high"}}}}'
  effort_before_prompt high "AC1 the role effort is passed before -- ($_mode)"
  run '{"agents": {"capture_usage": '"$_cap"', "effort": "low"}}'
  effort_before_prompt low "AC2 the global effort is passed when the role has none ($_mode)"
done
unset STUB_CLAUDE_JSON_FILE STUB_CLAUDE_TEXT_FILE
run '{"agents": {"effort": "low", "roles": {"developer": {"effort": "max"}}}}'
effort_before_prompt max "AC2 the role key wins over the global key"
assert_eq "1" "$(count_effort)" "AC2 exactly one --effort when both are set"
run '{"agents": {"effort": "medium"}}'
effort_before_prompt medium "AC2 medium passes through unchanged"

# ── AC3: nothing configured, nothing passed (guard) ─────────────────────────
run '{"agents": {}}'
assert_eq "0" "$(count_effort)" "AC3 no effort configured means no --effort"
assert_eq "None" "$(event_effort)" "AC9 with no effort the stage_complete event has effort null"

# ── AC4: an explicit --effort in runner_args wins ───────────────────────────
run '{"agents": {"effort": "low", "runner_args": ["--effort", "max"]}}'
assert_eq "1" "$(count_effort)" "AC4 one --effort with --effort <x> in runner_args"
assert_contains "$ARGV" "[--effort] [max]" "AC4 the user's --effort wins"
assert_eq "max" "$(event_effort)" "AC9 the event names the runner_args effort when it wins"
run '{"agents": {"effort": "low", "runner_args": ["--effort=high"]}}'
assert_eq "1" "$(count_effort)" "AC4 one --effort with --effort=<x> in runner_args"
assert_contains "$ARGV" "[--effort=high]" "AC4 the user's --effort=<x> is kept"
assert_eq "high" "$(event_effort)" "AC9 the event names the --effort=<x> effort"
run '{"agents": {"effort": "low", "runner_args": ["--effort", "xhigh"]}}'
assert_eq "1" "$(count_effort)" "AC4 a runner_args --effort outside the config enum is still not duplicated"
assert_eq "None" "$(event_effort)" "AC9 an event effort outside low|medium|high|max is dropped"
assert_contains "$(cat "$ERR")" "pipeline-hooks: --effort" "AC9 the dropped event effort prints one pipeline-hooks line"

# ── AC5: a re-stamp dispatch gets the re-stamp effort ───────────────────────
RS='{"agents": {"roles": {"docs": {"effort": "high", "restamp_effort": "low"}}}}'
clean; printf '%s\n' "$RS" > talos.pipeline.json
TALOS_SHAPE=restamp stage docs
effort_before_prompt low "AC5 TALOS_SHAPE=restamp passes the role's restamp_effort"
assert_eq "1" "$(count_effort)" "AC5 exactly one --effort on a re-stamp"
assert_eq "low" "$(event_effort)" "AC5 the re-stamp event names the re-stamp effort"
run "$RS" docs
effort_before_prompt high "AC5 without TALOS_SHAPE the role effort is passed"
clean; printf '%s\n' '{"agents": {"restamp_effort": "medium", "roles": {"docs": {"model": "opus"}}}}' > talos.pipeline.json
TALOS_SHAPE=restamp stage docs
effort_before_prompt medium "AC5 the global restamp_effort applies to a role without one"
clean; printf '%s\n' '{"agents": {"restamp_effort": "medium"}}' > talos.pipeline.json
TALOS_SHAPE=restamp stage docs
effort_before_prompt medium "AC5 the global restamp_effort applies with no roles section"
clean; printf '%s\n' '{"agents": {"roles": {"docs": {"effort": "high"}}}}' > talos.pipeline.json
TALOS_SHAPE=restamp stage docs
effort_before_prompt high "AC5 with no re-stamp key and no global effort the role effort is passed"
clean; printf '%s\n' "$RS" > talos.pipeline.json
export STUB_CLAUDE_HOOK='printf "SHAPE=%s\n" "${TALOS_SHAPE-<unset>}" >> "$RUNNER_LOG"'
TALOS_SHAPE=restamp stage docs
unset STUB_CLAUDE_HOOK
assert_contains "$(cat "$RUNNER_LOG")" "SHAPE=<unset>" "AC5 TALOS_SHAPE does not reach the runner's own environment"

# AC5, the driver half: `talos.sh run`'s _run_agent hands the shape over.
RA="$SANDBOX/ra"; mkdir -p "$RA/scripts" "$RA/cache"
cat > "$RA/scripts/pipeline-agent.sh" <<'TALOS_agentstubW4nQz8Lm2Rt'
#!/usr/bin/env bash
cat >/dev/null
printf '%s:%s\n' "$1" "${TALOS_SHAPE-<unset>}"
TALOS_agentstubW4nQz8Lm2Rt
{ printf '_talos_relay() { :; }\n_talos_run_slot_begin() { :; }\n_talos_run_renew_while() { :; }\n'
  sed -n "/^_TALOS_SIGDFL_PY='\$/,/^os\\.execvp.*'\$/p" "$TALOS_ROOT/scripts/talos.sh"
  sed -n '/^_run_agent() {$/,/^}$/p' "$TALOS_ROOT/scripts/talos.sh"
} > "$RA/fn.sh"
shape_seen() {  # <shape>
  ( SCRIPT_DIR="$RA/scripts" _CFG_CACHE_DIR="$RA/cache"
    . "$RA/fn.sh"
    : > "$RA/prompt"
    _run_agent docs "$RA/prompt" "$RA/out" 9 12 "" "" "$1"
    cat "$RA/out" )
}
assert_eq "docs:restamp" "$(shape_seen restamp)" "AC5 _run_agent hands the restamp shape to pipeline-agent.sh"
assert_eq "docs:" "$(TALOS_SHAPE=restamp shape_seen "")" "AC5 a first-shape dispatch never inherits a stale TALOS_SHAPE"
assert_eq "1" "$(grep -c '_run_agent "\$_role" .*"\$_shape" "\$_qprof"$' "$TALOS_ROOT/scripts/talos.sh")" \
  "AC5 the run dispatch passes its shape to _run_agent"
# The LLM loop's adapter re-stamp is a command in the ref, not talos.sh's.
assert_eq "1" "$(grep -c 'TALOS_SHAPE=restamp bash scripts/pipeline-agent\.sh <role> -' \
  "$TALOS_ROOT/skills/pipeline/refs/restamp.md")" \
  "AC5 the LLM loop's adapter re-stamp command sets TALOS_SHAPE=restamp"

# ── AC6: failover entries bring their own effort ────────────────────────────
clean
printf '%s\n' '{"agents": {"runner": "codex", "effort": "low", "fallback": ["alt"],
  "profiles": {"alt": {"runner": "claude", "effort": "max"}}}}' > talos.pipeline.json
export STUB_CODEX_EXIT=75
stage
assert_eq "0" "$RC" "AC6 the stage ends on the profile entry"
effort_before_prompt max "AC6 a profile entry's own effort applies to its claude attempt"
assert_eq "max" "$(event_effort)" "AC6 the stage_complete event names the profile's effort"
clean
TALOS_SHAPE=restamp stage
effort_before_prompt max "AC6 a profile entry keeps its own effort on a re-stamp dispatch"
clean
printf '%s\n' '{"agents": {"runner": "codex", "effort": "low", "fallback": ["alt", "claude"],
  "profiles": {"alt": {"runner": "gemini", "effort": "max"}}}}' > talos.pipeline.json
export STUB_GEMINI_EXIT=75
stage
effort_before_prompt low "AC6 a bare-runner entry gets the plain run's effort, not the previous profile's"
assert_eq "1" "$(count_effort)" "AC6 exactly one --effort on the bare-runner entry"
unset STUB_CODEX_EXIT STUB_GEMINI_EXIT
# a failed claude attempt that reported usage: its stage_attempt names its own effort
clean
printf '%s\n' '{"agents": {"runner": "claude", "effort": "high", "fallback": ["alt"],
  "profiles": {"alt": {"runner": "claude", "effort": "low"}}}}' > talos.pipeline.json
cat > "$SANDBOX/quota.json" <<'TALOS_quotajsonP7cKd3Vn9Hs'
{"type":"result","subtype":"success","is_error":true,"result":"API Error: 429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\"}}","usage":{"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":7,"output_tokens":5}}
TALOS_quotajsonP7cKd3Vn9Hs
export STUB_CLAUDE_JSON_FILE="$SANDBOX/quota.json"
export STUB_CLAUDE_HOOK='case " $* " in *" --effort high "*) STUB_CLAUDE_EXIT=75 ;; *) STUB_CLAUDE_EXIT=0 ;; esac'
stage
unset STUB_CLAUDE_HOOK STUB_CLAUDE_JSON_FILE
assert_eq "high" "$(event_effort stage_attempt)" "AC9 a flushed stage_attempt names the effort its own attempt ran with"
assert_eq "low" "$(event_effort stage_complete)" "AC9 the stage_complete after it names the next attempt's effort"

# ── AC7: an invalid effort that reaches the runner is never passed ──────────
clean
printf '%s\n' '{"agents": {"runner": "codex", "fallback": ["alt"],
  "profiles": {"alt": {"runner": "claude"}}}}' > talos.pipeline.json
# pipeline-config.sh drops a bad profile effort itself, so to reach the runner's
# own check the value is put where the runner reads it: a pipeline-cfg-cache
# stand-in answering for `alt`.
cp "$INST/scripts/pipeline-cfg-cache.sh" "$SANDBOX/cfg-cache.orig"
cat >> "$INST/scripts/pipeline-cfg-cache.sh" <<'TALOS_cachestubB6yTm1Xq4Jf'

eval "$(declare -f cfg_prof | sed '1s/^cfg_prof/_cfg_prof_real/')"
cfg_prof() {
  case "$1:$2" in alt:effort) printf 'turbo'; return 0 ;; esac
  _cfg_prof_real "$@"
}
TALOS_cachestubB6yTm1Xq4Jf
export STUB_CODEX_EXIT=75
stage
unset STUB_CODEX_EXIT
cp "$SANDBOX/cfg-cache.orig" "$INST/scripts/pipeline-cfg-cache.sh"
assert_eq "0" "$RC" "AC7 the stage still runs"
assert_eq "1" "$(grep -c '^CLAUDE ARGS' "$RUNNER_LOG")" "AC7 claude was started"
assert_eq "0" "$(count_effort)" "AC7 an effort outside the enum is never passed"
assert_eq "1" "$(grep -Ec "^pipeline-agent: .*effort.*turbo.*must be one of low, medium, high, max|^pipeline-agent: .*effort.*must be one of low, medium, high, max.*turbo" "$ERR")" \
  "AC7 one stderr line names the refused effort"
assert_eq "None" "$(event_effort)" "AC7 the event records no effort"

# ── AC8: the config reader already refuses a bad value (guard) ──────────────
run '{"agents": {"effort": "turbo"}}'
assert_contains "$ARGV" "CLAUDE ARGS" "AC8 claude was started with an invalid agents.effort"
assert_eq "0" "$(count_effort)" "AC8 an invalid agents.effort is not passed"
run '{"agents": {"roles": {"developer": {"effort": "xhigh"}}}}'
assert_contains "$ARGV" "CLAUDE ARGS" "AC8 claude was started with an invalid role effort"
assert_eq "0" "$(count_effort)" "AC8 an invalid role effort is not passed"

# ── AC9: the stage event and post_stage --effort ────────────────────────────
run '{"agents": {"roles": {"developer": {"effort": "high"}}}}'
assert_eq "high" "$(event_effort)" "AC9 stage_complete names the effort that was passed"
run '{"agents": {"runner": "codex", "effort": "high"}}'
assert_eq "None" "$(event_effort)" "AC9 a runner that was passed no effort records null"
HOOKS="$INST/scripts/pipeline-hooks.sh"
clean; printf '%s\n' '{}' > talos.pipeline.json
bash "$HOOKS" post_stage stage_complete developer 7 --verdict PASS --effort medium 2>"$ERR"
assert_eq "medium" "$(event_effort)" "AC9 post_stage --effort records the level"
bash "$HOOKS" post_stage stage_complete developer 7 --verdict PASS --effort 'turbo mode' 2>"$ERR"
assert_eq "None" "$(event_effort)" "AC9 post_stage drops a value outside the enum"
assert_eq "1" "$(grep -c '^pipeline-hooks: --effort' "$ERR")" "AC9 the dropped value prints one stderr line"
bash "$HOOKS" post_stage stage_complete developer 7 --verdict PASS 2>"$ERR"
assert_eq "<absent>" "$(event_effort)" "AC9 without --effort the payload is unchanged"

# ── AC10 / AC11: the token-spend comment ────────────────────────────────────
EVENTS_SH="$INST/scripts/pipeline-events.sh"
ev() {  # <role> <model> [effort-json]
  local _e=""
  [ -z "${3:-}" ] || _e="\"effort\":$3,"
  printf '{"event":"stage_complete","role":"%s","issue":7,"pr":9,"verdict":"PASS","model":"%s",%s"tokens":10,"tool_uses":1,"duration_s":1,"ts":"2026-10-03T00:00:00Z"}\n' \
    "$1" "$2" "$_e" >> "$EVLOG"
}
clean; mkdir -p "$SANDBOX/.git/talos"
ev developer claude-opus-4-1 '"high"'
ev reviewer sonnet '"high"'
ev reviewer sonnet '"high"'
ev reviewer sonnet '"low"'
ev qa sonnet
ev docs haiku null
ev pm sonnet '"@octocat"'
ev security sonnet '"max"'
ev security sonnet
MD="$(bash "$EVENTS_SH" cost --issue 7 --markdown 2>"$ERR")"
cell() { printf '%s\n' "$MD" | grep "^| \`$1\` " | awk -F' [|] ' '{print $2}'; }
assert_eq '`opus · high`' "$(cell developer)" "AC10 effort is shown beside the model"
assert_eq '`sonnet · high ×2, low ×1`' "$(cell reviewer)" "AC10 mixed efforts are summarised like mixed models"
assert_eq '`sonnet · max`' "$(cell security)" "AC10 runs without an effort do not hide a recorded one"
assert_eq '`sonnet`' "$(cell qa)" "AC11 an old event without an effort key renders as before"
assert_eq '`haiku`' "$(cell docs)" "AC11 a null effort keeps today's model cell"
assert_eq '`sonnet`' "$(cell pm)" "AC11 a value outside the enum is not shown"

# ── AC12 / AC13: other runners and --resolve are unchanged (guards) ─────────
for _r in codex gemini pi antigravity; do
  run '{"agents": {"runner": "'"$_r"'", "effort": "high"}}'
  assert_contains "$(cat "$RUNNER_LOG")" " ARGS:" "AC12 $_r was started"
  assert_not_contains "$(cat "$RUNNER_LOG")" "--effort" "AC12 $_r gets no --effort from the config"
done
run '{"agents": {"runner": "custom", "effort": "high", "runner_cmd": "printf \"EFFORT=%s\" \"$TALOS_EFFORT\""}}'
assert_contains "$(cat "$SANDBOX/out.txt")" "EFFORT=high" "AC12 a custom runner still reads TALOS_EFFORT"
printf '%s\n' '{"agents": {"effort": "low", "roles": {"developer": {"effort": "high"}}}}' > talos.pipeline.json
assert_eq "runner=claude runner_cmd= model= effort=high" "$(bash "$AGENT" --resolve developer 2>/dev/null)" \
  "AC13 --resolve prints the role-first effort, as the claude runner passes it"

finish
