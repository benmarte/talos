#!/usr/bin/env bash
# tests/test-context-window.sh -- #1225: agents.context_window caps the
# auto-compact window for gateway-routed stages.
#
#   AC1  with agents.context_window set and runner claude, the claude child's
#        environment holds CLAUDE_CODE_AUTO_COMPACT_WINDOW=<n>, on both the
#        usage-capture (--output-format json) and the plain arm
#   AC2  agents.roles.<role>.context_window overrides the global for that role
#        only; an active profile's context_window applies when selected
#   AC3  with the key unset, Talos adds no CLAUDE_CODE_AUTO_COMPACT_WINDOW to
#        the claude child's environment
#   AC4  an operator's already-exported CLAUDE_CODE_AUTO_COMPACT_WINDOW wins
#        over the key
#   AC5  the config loader accepts 131072 and refuses "abc" and 512 with one
#        stderr warning naming agents.context_window (the key then reads absent)
#   AC6  a custom runner gets TALOS_CONTEXT_WINDOW=<n> when the key resolves
#        (and nothing when it does not); a pi runner gets neither variable
#   AC7  runner claude + a non-Anthropic ANTHROPIC_BASE_URL (process env or the
#        env of a --settings JSON in runner_args) + no resolved window: exactly
#        one stderr notice naming agents.context_window, and the stage still
#        runs; no notice for api.anthropic.com, with the key set, with the
#        operator's own variable, without a gateway, or on a non-claude runner
#   AC8  make_sandbox unsets CLAUDE_CODE_AUTO_COMPACT_WINDOW and
#        TALOS_CONTEXT_WINDOW
#
# AC9 (defaults table, docs, CHANGELOG) is prose: docs only, no harness.
# Everything runs against the stub CLIs in tests/stubs/ in a sandbox HOME: no
# real runner, no network.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
# Hermetic: an operator's own gateway/profile state must not answer for Talos.
unset ANTHROPIC_BASE_URL CLAUDE_CODE_AUTO_COMPACT_WINDOW TALOS_CONTEXT_WINDOW \
      TALOS_PROFILE TALOS_HARNESS CLAUDECODE

INST="$SANDBOX/inst"
mkdir -p "$INST"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"
cp -R "$TALOS_ROOT/agents" "$INST/agents"
printf '#!/usr/bin/env bash\nexit 2\n' > "$INST/scripts/pipeline-worktree.sh"
AGENT="$INST/scripts/pipeline-agent.sh"
CONFIG="$INST/scripts/pipeline-config.sh"

export RUNNER_LOG="$SANDBOX/runner.log"
export STUB_PROMPT_DIR="$SANDBOX/prompts"
mkdir -p "$STUB_PROMPT_DIR"
export ERR="$SANDBOX/agent.stderr"

# What a runner child saw of the two variables, one line each: `set=<value>`
# or `unset`. The claude stub evals the hook; the custom/pi scripts dump the
# same shape.
export CTX_FILE="$SANDBOX/ctx.state"
export STUB_CLAUDE_HOOK='printf "%s\n" "ccaw=${CLAUDE_CODE_AUTO_COMPACT_WINDOW+set=}${CLAUDE_CODE_AUTO_COMPACT_WINDOW-unset}" > "$CTX_FILE"'

cat > "$SANDBOX/custom-runner.sh" <<'RUNNER'
cat >/dev/null
printf '%s\n' "tcw=${TALOS_CONTEXT_WINDOW+set=}${TALOS_CONTEXT_WINDOW-unset}" \
              "ccaw=${CLAUDE_CODE_AUTO_COMPACT_WINDOW+set=}${CLAUDE_CODE_AUTO_COMPACT_WINDOW-unset}" > "$CTX_FILE"
echo custom-ok
RUNNER

# The pi stub has no env hook: shadow `pi` earlier on PATH with a dumper.
mkdir -p "$SANDBOX/bin"
cat > "$SANDBOX/bin/pi" <<'PISTUB'
#!/usr/bin/env bash
printf '%s\n' "tcw=${TALOS_CONTEXT_WINDOW+set=}${TALOS_CONTEXT_WINDOW-unset}" \
              "ccaw=${CLAUDE_CODE_AUTO_COMPACT_WINDOW+set=}${CLAUDE_CODE_AUTO_COMPACT_WINDOW-unset}" > "$CTX_FILE"
echo "pi-stub-ok"
PISTUB
chmod +x "$SANDBOX/bin/pi"
export PATH="$SANDBOX/bin:$PATH"

set_cfg() { printf '%s\n' "$1" > talos.pipeline.json; }
# stage <role> [VAR=val ...] -- one stage run, optionally under extra env.
# rc in STAGE_RC, agent stderr in $ERR, runner argv in $RUNNER_LOG.
stage() {
  local _role="$1"; shift
  rm -f "$CTX_FILE"
  : > "$RUNNER_LOG"
  if [ "$#" -gt 0 ]; then
    env "$@" bash "$AGENT" "$_role" "the task text" >/dev/null 2>"$ERR"
  else
    bash "$AGENT" "$_role" "the task text" >/dev/null 2>"$ERR"
  fi
  STAGE_RC=$?
}
# ctx_seen <role> [VAR=val ...] -- run one stage, print what its child saw.
ctx_seen() {
  stage "$@"
  if [ -f "$CTX_FILE" ]; then cat "$CTX_FILE"; else printf 'runner-not-run\n'; fi
}
notice_lines() { grep -c 'agents\.context_window' "$ERR"; }

# ═══ AC1: the claude child gets the window, both arms ═══════════════════════
set_cfg '{"agents": {"context_window": 131072}}'
assert_eq "ccaw=set=131072" "$(ctx_seen validator)" \
  "AC1 a claude stage with agents.context_window=131072 starts claude with CLAUDE_CODE_AUTO_COMPACT_WINDOW=131072"
assert_contains "$(cat "$RUNNER_LOG")" "[--output-format] [json]" "AC1 that run took the usage-capture arm"
set_cfg '{"agents": {"context_window": 131072, "capture_usage": false}}'
assert_eq "ccaw=set=131072" "$(ctx_seen validator)" \
  "AC1 a claude stage with agents.capture_usage false also gets CLAUDE_CODE_AUTO_COMPACT_WINDOW=131072"
assert_not_contains "$(cat "$RUNNER_LOG")" "[--output-format]" "AC1 that run took the plain arm"

# ═══ AC2: role override, profile layer ══════════════════════════════════════
set_cfg '{"agents": {"context_window": 131072, "roles": {"validator": {"context_window": 262144}}}}'
assert_eq "ccaw=set=262144" "$(ctx_seen validator)" \
  "AC2 agents.roles.validator.context_window overrides the global for validator"
assert_eq "ccaw=set=131072" "$(ctx_seen pm)" \
  "AC2 pm still sees the global agents.context_window"
set_cfg '{"agents": {"context_window": 131072, "profiles": {"gw": {"context_window": 262144}}}}'
assert_eq "ccaw=set=262144" "$(ctx_seen validator TALOS_PROFILE=gw)" \
  "AC2 an active profile's context_window applies when TALOS_PROFILE selects it"
assert_eq "ccaw=set=131072" "$(ctx_seen validator)" \
  "AC2 with no profile selected the global agents.context_window applies"

# ═══ AC3: unset key adds nothing ════════════════════════════════════════════
set_cfg '{}'
assert_eq "ccaw=unset" "$(ctx_seen validator)" \
  "AC3 with agents.context_window unset the claude child gets no CLAUDE_CODE_AUTO_COMPACT_WINDOW"

# ═══ AC4: the operator's exported value wins ═════════════════════════════════
set_cfg '{"agents": {"context_window": 131072}}'
assert_eq "ccaw=set=99999" "$(ctx_seen validator CLAUDE_CODE_AUTO_COMPACT_WINDOW=99999)" \
  "AC4 an operator-exported CLAUDE_CODE_AUTO_COMPACT_WINDOW wins over agents.context_window"

# ═══ AC5: the config loader validates the key ═══════════════════════════════
set_cfg '{"agents": {"context_window": 131072}}'
assert_eq "131072" "$(bash "$CONFIG" agents.context_window 2>/dev/null)" \
  "AC5 agents.context_window 131072 is accepted and reads back"
for bad in '"abc"' '512'; do
  set_cfg "{\"agents\": {\"context_window\": $bad}}"
  _out="$(bash "$CONFIG" agents.context_window 2>"$SANDBOX/cfgerr")"
  assert_eq "" "$_out" "AC5 agents.context_window $bad reads as absent"
  assert_contains "$(cat "$SANDBOX/cfgerr")" "pipeline-config: agents.context_window must be" \
    "AC5 agents.context_window $bad warns on stderr naming the key"
done

# ═══ AC6: custom gets TALOS_CONTEXT_WINDOW, pi gets neither ═════════════════
set_cfg "{\"agents\": {\"context_window\": 131072, \"runner\": \"custom\", \"runner_cmd\": \"bash $SANDBOX/custom-runner.sh\"}}"
assert_eq "$(printf 'tcw=set=131072\nccaw=unset')" "$(ctx_seen validator)" \
  "AC6 a custom runner child gets TALOS_CONTEXT_WINDOW=131072 and no CLAUDE_CODE_AUTO_COMPACT_WINDOW"
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"bash $SANDBOX/custom-runner.sh\"}}"
assert_eq "$(printf 'tcw=unset\nccaw=unset')" "$(ctx_seen validator)" \
  "AC6 a custom runner child gets no TALOS_CONTEXT_WINDOW when the key is unset"
set_cfg '{"agents": {"context_window": 131072, "runner": "pi"}}'
assert_eq "$(printf 'tcw=unset\nccaw=unset')" "$(ctx_seen validator)" \
  "AC6 a pi runner child gets neither TALOS_CONTEXT_WINDOW nor CLAUDE_CODE_AUTO_COMPACT_WINDOW"

# ═══ AC7: the gateway notice ════════════════════════════════════════════════
GW_URL="http://127.0.0.1:9000"

set_cfg '{}'
stage validator
assert_eq "0" "$(notice_lines)" "AC7 no notice without a gateway"

set_cfg '{}'
stage validator ANTHROPIC_BASE_URL="$GW_URL"
assert_eq "1" "$(notice_lines)" \
  "AC7 a claude stage with ANTHROPIC_BASE_URL on a gateway and no window prints exactly one notice"
assert_contains "$(cat "$ERR")" "agents.context_window" "AC7 the notice names agents.context_window"
assert_eq "0" "$STAGE_RC" "AC7 the stage still runs (exit 0)"
assert_contains "$(cat "$RUNNER_LOG")" "CLAUDE ARGS" "AC7 the claude runner was still started"

printf '{"env": {"ANTHROPIC_BASE_URL": "%s"}}\n' "$GW_URL" > "$SANDBOX/settings.json"
set_cfg "{\"agents\": {\"runner_args\": [\"--settings\", \"{\\\"env\\\": {\\\"ANTHROPIC_BASE_URL\\\": \\\"$GW_URL\\\"}}\"]}}"
stage validator
assert_eq "1" "$(notice_lines)" \
  "AC7 a gateway in the env of an inline --settings JSON in runner_args prints exactly one notice"
set_cfg "{\"agents\": {\"runner_args\": [\"--settings\", \"$SANDBOX/settings.json\"]}}"
stage validator
assert_eq "1" "$(notice_lines)" \
  "AC7 a gateway in the env of a --settings file in runner_args prints exactly one notice"
set_cfg "{\"agents\": {\"runner_args\": [\"--settings={\\\"env\\\": {\\\"ANTHROPIC_BASE_URL\\\": \\\"$GW_URL\\\"}}\"]}}"
stage validator
assert_eq "1" "$(notice_lines)" \
  "AC7 the --settings=<v> shape is detected too"

set_cfg '{"agents": {"runner_args": ["--settings", "{\"env\": {\"ANTHROPIC_BASE_URL\": \"https://api.anthropic.com\"}}"]}}'
stage validator
assert_eq "0" "$(notice_lines)" "AC7 no notice when the --settings JSON names api.anthropic.com"
set_cfg '{}'
stage validator ANTHROPIC_BASE_URL="https://api.anthropic.com"
assert_eq "0" "$(notice_lines)" "AC7 no notice when ANTHROPIC_BASE_URL is api.anthropic.com"

set_cfg '{"agents": {"context_window": 131072}}'
stage validator ANTHROPIC_BASE_URL="$GW_URL"
assert_eq "0" "$(notice_lines)" "AC7 no notice when agents.context_window resolves"
assert_eq "ccaw=set=131072" "$(cat "$CTX_FILE")" "AC7 that stage still got the window"
set_cfg '{}'
stage validator ANTHROPIC_BASE_URL="$GW_URL" CLAUDE_CODE_AUTO_COMPACT_WINDOW=99999
assert_eq "0" "$(notice_lines)" "AC7 no notice when the operator exported CLAUDE_CODE_AUTO_COMPACT_WINDOW"

set_cfg '{"agents": {"runner_args": ["--settings", "not-a-file-and-not-json"]}}'
stage validator
assert_eq "0" "$(notice_lines)" "AC7 a --settings value that is neither JSON nor a readable file is not a gateway"
set_cfg '{"agents": {"runner": "pi"}}'
stage validator ANTHROPIC_BASE_URL="$GW_URL"
assert_eq "0" "$(notice_lines)" "AC7 no notice on a non-claude runner"

# ═══ AC8: make_sandbox clears the two variables ═════════════════════════════
SUB="$SANDBOX/ac8.sh"
cat > "$SUB" <<'SUBEOF'
#!/usr/bin/env bash
set -u
. "$TALOS_ROOT/tests/helpers.sh"
export CLAUDE_CODE_AUTO_COMPACT_WINDOW=131072 TALOS_CONTEXT_WINDOW=131072
make_sandbox || exit 91
printf 'ccaw=[%s]\n' "${CLAUDE_CODE_AUTO_COMPACT_WINDOW-}"
printf 'tcw=[%s]\n' "${TALOS_CONTEXT_WINDOW-}"
SUBEOF
out="$(env TALOS_ROOT="$TALOS_ROOT" bash "$SUB")"
assert_eq "ccaw=[]" "$(printf '%s\n' "$out" | sed -n '1p')" \
  "AC8 make_sandbox unsets an exported CLAUDE_CODE_AUTO_COMPACT_WINDOW"
assert_eq "tcw=[]" "$(printf '%s\n' "$out" | sed -n '2p')" \
  "AC8 make_sandbox unsets an exported TALOS_CONTEXT_WINDOW"

finish
