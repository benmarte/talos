#!/usr/bin/env bash
# tests/test-role-profile-context-window.sh -- #1243: a role that borrows
# another profile's connection (agents.roles.<role>.profile, #1214) takes
# context_window from that profile's resolved view, not from the active
# profile's.
#
#   AC1  active profile `local` (context_window 131072), roles.adversarial
#        .profile "claude" where claude and the base agents.* set no window:
#        the adversarial claude child gets no CLAUDE_CODE_AUTO_COMPACT_WINDOW,
#        the developer claude child gets 131072
#   AC2  the borrowed profile's context_window 200000 reaches the borrowing
#        role's child; the borrowed profile's roles.adversarial.context_window
#        300000 wins over it
#   AC3  a context_window on the borrowing role's own entry (active view) wins
#        over the borrowed profile's
#   AC4  a role with no `profile` key resolves context_window as before, with
#        no active profile and under an active profile that sets one
#   AC5  an exported CLAUDE_CODE_AUTO_COMPACT_WINDOW still wins for a
#        borrowing role
#   AC6  a borrowed profile on runner custom with context_window 200000, under
#        an active profile with 131072, gives the custom runner
#        TALOS_CONTEXT_WINDOW=200000
#
# AC7 (docs, comments, CHANGELOG) is prose: no harness.
# AC3, AC4 and AC5 are guards: green before the fix and kept green.
# Stub CLIs only (tests/stubs/), in a sandbox HOME: no real runner, no network.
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

export RUNNER_LOG="$SANDBOX/runner.log"
export STUB_PROMPT_DIR="$SANDBOX/prompts"
mkdir -p "$STUB_PROMPT_DIR"
export ERR="$SANDBOX/agent.stderr"

# What a runner child saw: `set=<value>` or `unset`, one line per variable.
export CTX_FILE="$SANDBOX/ctx.state"
export STUB_CLAUDE_HOOK='printf "%s\n" "ccaw=${CLAUDE_CODE_AUTO_COMPACT_WINDOW+set=}${CLAUDE_CODE_AUTO_COMPACT_WINDOW-unset}" > "$CTX_FILE"'

cat > "$SANDBOX/custom-runner.sh" <<'TALOS_RPCWrunnerK7q2Vx9Lm4'
cat >/dev/null
printf '%s\n' "tcw=${TALOS_CONTEXT_WINDOW+set=}${TALOS_CONTEXT_WINDOW-unset}" \
              "ccaw=${CLAUDE_CODE_AUTO_COMPACT_WINDOW+set=}${CLAUDE_CODE_AUTO_COMPACT_WINDOW-unset}" > "$CTX_FILE"
echo custom-ok
TALOS_RPCWrunnerK7q2Vx9Lm4

set_cfg() { printf '%s\n' "$1" > talos.pipeline.json; }
# ctx_seen <role> [VAR=val ...] -- run one stage, print what its child saw.
ctx_seen() {
  local _role="$1"; shift
  rm -f "$CTX_FILE"
  : > "$RUNNER_LOG"
  if [ "$#" -gt 0 ]; then
    env "$@" bash "$AGENT" "$_role" "the task text" >/dev/null 2>"$ERR"
  else
    bash "$AGENT" "$_role" "the task text" >/dev/null 2>"$ERR"
  fi
  if [ -f "$CTX_FILE" ]; then cat "$CTX_FILE"; else printf 'runner-not-run\n'; fi
}

# cfg_borrow <claude-profile-extra> [<adversarial-entry-extra>] [<claude-runner>]
# -- active profile `local` (window 131072), adversarial borrowing `claude`.
# The extras are JSON members spliced into the claude profile and the base
# roles.adversarial entry (each empty or starting with ", "); <claude-runner>
# replaces the claude profile's `"runner": "claude"` member.
cfg_borrow() {
  set_cfg "{\"agents\": {\"profile\": \"local\",
  \"roles\": {\"adversarial\": {\"profile\": \"claude\"${2:-}}},
  \"profiles\": {
    \"local\": {\"mode\": \"native\", \"runner\": \"claude\", \"context_window\": 131072},
    \"claude\": {\"mode\": \"native\", ${3:-\"runner\": \"claude\"}${1:-}}}}}"
}

# ═══ AC1: the borrowed profile sets no window -> no cap ═════════════════════
cfg_borrow ''
assert_eq "ccaw=unset" "$(ctx_seen adversarial)" \
  "AC1 adversarial borrowing a profile with no window gets no CLAUDE_CODE_AUTO_COMPACT_WINDOW"
assert_eq "ccaw=set=131072" "$(ctx_seen developer)" \
  "AC1 developer (no borrow) still gets the active profile's 131072"

# ═══ AC2: the borrowed profile's window, role entry first ═══════════════════
cfg_borrow ', "context_window": 200000'
assert_eq "ccaw=set=200000" "$(ctx_seen adversarial)" \
  "AC2 adversarial gets the borrowed profile's context_window 200000"
assert_eq "ccaw=set=131072" "$(ctx_seen developer)" \
  "AC2 developer keeps the active profile's 131072"
cfg_borrow ', "context_window": 200000, "roles": {"adversarial": {"context_window": 300000}}'
assert_eq "ccaw=set=300000" "$(ctx_seen adversarial)" \
  "AC2 the borrowed profile's roles.adversarial.context_window 300000 wins over its profile-level value"

# ═══ AC3: the borrowing role's own key wins ═════════════════════════════════
cfg_borrow ', "context_window": 200000' ', "context_window": 262144'
assert_eq "ccaw=set=262144" "$(ctx_seen adversarial)" \
  "AC3 roles.adversarial.context_window on the borrowing entry wins over the borrowed profile's"

# ═══ AC4: roles without `profile` are unchanged ═════════════════════════════
set_cfg '{"agents": {"context_window": 131072, "roles": {"validator": {"context_window": 262144}}}}'
assert_eq "ccaw=set=262144" "$(ctx_seen validator)" \
  "AC4 no active profile: the role's own context_window wins"
assert_eq "ccaw=set=131072" "$(ctx_seen pm)" \
  "AC4 no active profile: a role without its own key takes agents.context_window"
set_cfg '{}'
assert_eq "ccaw=unset" "$(ctx_seen pm)" \
  "AC4 no active profile and no key: no CLAUDE_CODE_AUTO_COMPACT_WINDOW"
set_cfg '{"agents": {"profile": "local", "profiles": {
  "local": {"mode": "native", "runner": "claude", "context_window": 131072,
            "roles": {"qa": {"context_window": 65536}}}}}}'
assert_eq "ccaw=set=131072" "$(ctx_seen developer)" \
  "AC4 under an active profile a role without profile takes that profile's context_window"
assert_eq "ccaw=set=65536" "$(ctx_seen qa)" \
  "AC4 under an active profile the profile's own roles.qa.context_window wins"

# ═══ AC5: an exported variable still wins for a borrowing role ══════════════
cfg_borrow ', "context_window": 200000'
assert_eq "ccaw=set=99999" "$(ctx_seen adversarial CLAUDE_CODE_AUTO_COMPACT_WINDOW=99999)" \
  "AC5 an exported CLAUDE_CODE_AUTO_COMPACT_WINDOW wins over the borrowed profile's window"
cfg_borrow ''
assert_eq "ccaw=set=99999" "$(ctx_seen adversarial CLAUDE_CODE_AUTO_COMPACT_WINDOW=99999)" \
  "AC5 an exported CLAUDE_CODE_AUTO_COMPACT_WINDOW reaches a borrowing role whose profile sets no window"

# ═══ AC6: a borrowed custom runner gets the borrowed window ═════════════════
cfg_borrow ', "context_window": 200000' '' \
  "\"runner\": \"custom\", \"runner_cmd\": \"bash $SANDBOX/custom-runner.sh\""
assert_eq "$(printf 'tcw=set=200000\nccaw=unset')" "$(ctx_seen adversarial)" \
  "AC6 a borrowed custom runner gets TALOS_CONTEXT_WINDOW=200000, not the active profile's 131072"

finish
