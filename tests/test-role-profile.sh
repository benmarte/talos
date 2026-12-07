#!/usr/bin/env bash
# tests/test-role-profile.sh -- agents.roles.<role>.profile (#1214): a role may
# borrow ANOTHER profile's CONNECTION -- runner, runner_cmd, model, effort,
# runner_args and claude_api_credits (and context_window since #1243, covered by
# tests/test-role-profile-context-window.sh) resolve from the named profile's
# resolved view, as if that profile were active for this one role -- while
# everything else (mode and harness, prompts, gates, claude_allowed_tools,
# timeouts, restamp, the fallback chain) keeps the ACTIVE profile's values.
# A non-empty key on the referring role entry itself wins. One hop only. An
# unknown name or a cycle fails at config load (exit 4, even with no profile
# selected); an unusable referenced profile refuses the dispatch before any
# runner starts, never a silent fallback.
#
#   AC1  --resolve names the referenced profile's connection and the new
#        profile=/origin= columns; the second hop is never followed; talos.sh
#        env emits agent.<role>.profile
#   AC2  a dispatched role builds the referenced profile's argv and env: no
#        gateway --settings, its model, its claude_api_credits -- and still the
#        ACTIVE profile's allowed tools
#   AC3  every other role's resolve row is byte-identical with and without the key
#   AC4  a non-empty model on the referring entry wins over the referenced profile
#   AC5  the base agents.roles.<role>.profile is honoured with no active profile
#   AC6  unknown -> reason=role-profile-unknown, self-reference/cycle ->
#        reason=role-profile-cycle, both exit 4 at config load
#   AC7  a referenced profile whose runner CLI is off PATH: dispatch exits 4 with
#        reason=role-profile-unusable and the stub is never invoked
#   AC8  a config without the key keeps the old resolve shape and adds no dump key
#
# AC3, AC8 and AC4's first check are guards: they pass before the feature and
# must keep passing. Everything else, including AC4's control (which shows the
# role really does take the referenced profile's model when its own is absent),
# is red until #1214 lands.
#
# Stub CLIs only (tests/stubs/), following tests/test-api-credits.sh: the
# user-level .env is refused inside a git work tree, so the sandbox repo is
# dropped and the project gets a repo of its own with TALOS_HOME outside it.
# The credits key is assembled at run time and never printed: every check on it
# prints a fixed label.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
CONFIG="$TALOS_ROOT/scripts/pipeline-config.sh"
TALOS="$TALOS_ROOT/scripts/talos.sh"

rm -rf "${SANDBOX:?}/.git"
PROJ="$SANDBOX/proj"
TH="$SANDBOX/th"
mkdir -p "$PROJ" "$TH" || exit 1
git -C "$PROJ" init -q
git -C "$PROJ" remote add origin git@github.com:acme/widget.git
cd "$PROJ" || exit 1
export TALOS_HOME="$TH"

# A real stage runs this suite with some of these set: none may answer for Talos.
# The gateway variables matter here: AC2 asserts that no gateway endpoint ever
# reaches the child environment, which an inherited one would break.
unset ANTHROPIC_API_KEY ANTHROPIC_BASE_URL ANTHROPIC_AUTH_TOKEN CLAUDE_API_CREDITS_KEY \
      PIPELINE_CONFIG TALOS_WRITE_LOG TALOS_STAGE_TIMEOUT_DIVISOR TALOS_PR TALOS_STAGE_DURATION_S

ROLES="validator pm developer qa reviewer security adversarial docs planner"
ERR="$SANDBOX/err.txt"
OUT_F="$SANDBOX/stage.out"
ERR_F="$SANDBOX/stage.err"
export RUNNER_LOG="$SANDBOX/runner.log"
export STUB_PROMPT_DIR="$SANDBOX/prompts"
mkdir -p "$STUB_PROMPT_DIR"

# The credits key: fragments, so no secret-shaped literal is in this file.
KEYV="rpk$RANDOM$RANDOM$RANDOM-$RANDOM"
export CR_KEY_COPY="$SANDBOX/key.copy"
printf '%s' "$KEYV" > "$CR_KEY_COPY"

# Every claude start keeps its environment in $CR_ENVS/<n>.env.
export CR_ENVS="$SANDBOX/claude-envs"
cat > "$SANDBOX/claude-hook.sh" <<'TALOS_RPHOOKq4Wn8Zt2Lx6B'
_cr_n=$(( $(ls "$CR_ENVS" | grep -c '\.env$') + 1 ))
env > "$CR_ENVS/$_cr_n.env"
TALOS_RPHOOKq4Wn8Zt2Lx6B
export STUB_CLAUDE_HOOK=". '$SANDBOX/claude-hook.sh'"

set_cfg() { printf '%s\n' "$1" > talos.pipeline.json; }
reset() {
  rm -rf "${PROJ:?}/.talos" "${PROJ:?}/.git/talos" "${CR_ENVS:?}"
  rm -f "$TH/.env" talos.pipeline.json
  mkdir -p "$CR_ENVS"
  : > "$RUNNER_LOG"
  unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE STUB_CLAUDE_EXIT STUB_CLAUDE_STDERR \
        STUB_CLAUDE_STDOUT TALOS_ISSUE TALOS_ISSUE_NUMBER
}
# good_key -- the user-level .env with the credits key, mode 0600.
good_key() { printf 'CLAUDE_API_CREDITS_KEY=%s\n' "$KEYV" > "$TH/.env"; chmod 600 "$TH/.env"; }

# resolve_line <role>: the resolved line for one role, as --resolve prints it.
# Empty when the resolve fails.
resolve_line() { bash "$AGENT" --resolve "$1" 2>"$ERR"; }
# resolve_table: "<role>\t<line>" for every role, in one process.
resolve_table() {
  bash "$AGENT" --resolve-roles $ROLES 2>"$ERR" | python3 -I -c '
import sys
f = sys.stdin.buffer.read().split(b"\0")
for i in range(0, len(f) - 4, 5):
    if f[i]:
        sys.stdout.write("%s\t%s\n" % (f[i].decode(), f[i + 2].decode("utf-8", "replace")))'
}
# field_of <line> <name>: the value of one key=<value> column of a resolve line.
field_of() { printf '%s' "$1" | sed -n "s/.*$2=\([^ ]*\).*/\1/p"; }
# dump_keys: every key of `pipeline-config.sh --dump`, one per line.
dump_keys() {
  bash "$CONFIG" --dump 2>/dev/null | python3 -I -c '
import sys
p = sys.stdin.buffer.read().split(b"\0")
sys.stdout.write("\n".join(x.decode("utf-8", "replace") for x in p[0::2]))'
}
# stage <role>: dispatch one stage; stdout $OUT_F, stderr $ERR_F, status $RC.
stage() {
  : > "$RUNNER_LOG"; rm -rf "${CR_ENVS:?}"; mkdir -p "$CR_ENVS"
  bash "$AGENT" "$1" "the task text" > "$OUT_F" 2> "$ERR_F"; RC=$?
}
claude_args() { grep '^CLAUDE ARGS:' "$RUNNER_LOG"; }
runner_calls() { grep -c '^CLAUDE ARGS' "$RUNNER_LOG"; }
# key_state <n>: what claude start <n> had as ANTHROPIC_API_KEY -- file (the
# user-level file's value), other, unset, not-started. Never the value.
key_state() {
  local _f="$CR_ENVS/$1.env"
  [ -f "$_f" ] || { printf 'not-started'; return; }
  if grep -qxF -- "ANTHROPIC_API_KEY=$KEYV" "$_f"; then printf 'file'
  elif grep -q '^ANTHROPIC_API_KEY=' "$_f"; then printf 'other'
  else printf 'unset'; fi
}
env_has() { [ -f "$CR_ENVS/1.env" ] && grep -q "^$1=" "$CR_ENVS/1.env"; }

# The two-config pair AC3 compares: the same profiles, one role redirected.
# `local` is the active profile and runs Claude through a local gateway: its
# runner_args carry the --settings env block a borrowed connection must drop,
# and its claude_api_credits is false where claude's is true. Both profiles are
# mode native, so the only difference a redirect can show is the connection.
CFG_BASE='{"agents": {"profile": "local", "profiles": {
  "claude": {"mode": "native", "runner": "claude", "model": "opus", "claude_api_credits": true,
             "claude_allowed_tools": ["Bash(neverusedrule:*)"]},
  "local": {"mode": "native", "runner": "claude", "model": "glm-local", "claude_api_credits": false,
            "claude_allowed_tools": ["Bash(localonlyrule:*)"],
            "runner_args": ["--settings", "{\"env\":{\"ANTHROPIC_BASE_URL\":\"http://127.0.0.1:9/\",\"ANTHROPIC_AUTH_TOKEN\":\"gateway-token\"}}"]}
}}}'
CFG_REDIRECT='{"agents": {"profile": "local", "roles": {"adversarial": {"profile": "claude"}}, "profiles": {
  "claude": {"mode": "native", "runner": "claude", "model": "opus", "claude_api_credits": true,
             "claude_allowed_tools": ["Bash(neverusedrule:*)"]},
  "local": {"mode": "native", "runner": "claude", "model": "glm-local", "claude_api_credits": false,
            "claude_allowed_tools": ["Bash(localonlyrule:*)"],
            "runner_args": ["--settings", "{\"env\":{\"ANTHROPIC_BASE_URL\":\"http://127.0.0.1:9/\",\"ANTHROPIC_AUTH_TOKEN\":\"gateway-token\"}}"]}
}}}'

# ── AC1: the resolve line names the borrowed connection ──────────────────────
reset
set_cfg "$CFG_REDIRECT"
line="$(resolve_line adversarial)"
assert_eq "runner=claude runner_cmd= model=opus effort= profile=claude origin=role-profile" "$line" \
  "AC1 adversarial borrows claude's connection: runner, model and the new columns"
assert_eq "glm-local" "$(field_of "$(resolve_line developer)" model)" \
  "AC1 and an unredirected role still shows the active profile's model"
assert_eq "" "$(printf '%s' "$line" | grep -o 'runner_args')" \
  "AC1 the resolve line carries no runner_args column"

# talos.sh env: the new optional trailing columns parse, and only the
# redirected role gains agent.<role>.profile.
env_out="$(bash "$TALOS" env 2>"$ERR")"; rc=$?
assert_eq "0" "$rc" "AC1 talos.sh env exits 0 with a redirected role"
assert_eq "claude" "$(printf '%s\n' "$env_out" | sed -n 's/^agent\.adversarial\.profile=//p' | head -n 1)" \
  "AC1 talos.sh env emits agent.adversarial.profile"
assert_eq "opus" "$(printf '%s\n' "$env_out" | sed -n 's/^agent\.adversarial\.model=//p' | head -n 1)" \
  "AC1 talos.sh env emits the borrowed model for the role"
assert_eq "glm-local" "$(printf '%s\n' "$env_out" | sed -n 's/^agent\.developer\.model=//p' | head -n 1)" \
  "AC1 talos.sh env keeps the active profile's model for every other role"
assert_eq "0" "$(printf '%s\n' "$env_out" | grep -c '^agent\.developer\.profile=')" \
  "AC1 and no agent.<role>.profile line for a role without the key"

# One hop only: claude's OWN roles.adversarial entry redirects on to "third";
# that second hop is never followed -- adversarial gets claude's view.
reset
set_cfg '{"agents": {"profile": "local", "roles": {"adversarial": {"profile": "claude"}}, "profiles": {
  "local": {"mode": "native", "runner": "claude", "model": "glm-local"},
  "claude": {"mode": "native", "runner": "claude", "model": "sonnet",
             "roles": {"adversarial": {"model": "sonnet", "profile": "third"}}},
  "third": {"mode": "native", "runner": "claude", "model": "third-model"}}}}'
line="$(resolve_line adversarial)"
assert_eq "sonnet" "$(field_of "$line" model)" \
  "AC1 one hop: the referenced profile's own redirect is not followed"
assert_eq "claude" "$(field_of "$line" profile)" \
  "AC1 one hop: the column names the referenced profile, not the second hop"

# ── AC2: the dispatched stage borrows the connection ─────────────────────────
reset
set_cfg "$CFG_REDIRECT"
good_key
stage adversarial
assert_eq "0" "$RC" "AC2 the redirected stage exits 0"
assert_eq "1" "$(runner_calls)" "AC2 exactly one claude start"
args="$(claude_args)"
assert_contains "$args" "[--model] [opus]" \
  "AC2 claude starts with the referenced profile's model"
case "$args" in
  *--settings* | *gateway-token*) fail "AC2 the borrowed connection drops the active profile's gateway runner_args" "$args" ;;
  *) pass "AC2 the borrowed connection drops the active profile's gateway runner_args" ;;
esac
if env_has ANTHROPIC_BASE_URL || env_has ANTHROPIC_AUTH_TOKEN; then
  fail "AC2 no gateway variable reaches the child environment"
else
  pass "AC2 no gateway variable reaches the child environment"
fi
assert_eq "file" "$(key_state 1)" \
  "AC2 claude_api_credits follows the referenced profile (true there, false in the active one)"
# Everything else keeps the active profile: the permission rules come from
# local's claude_allowed_tools, never from claude's.
assert_contains "$(claude_args)" "localonlyrule" \
  "AC2 and the active profile's claude_allowed_tools still apply"
assert_not_contains "$(claude_args)" "neverusedrule" \
  "AC2 the referenced profile's claude_allowed_tools do not"

# Positive control: without the key the same stage runs the gateway profile,
# with no credits key -- the behaviour the redirect changes.
reset
set_cfg "$CFG_BASE"
good_key
stage adversarial
assert_eq "0" "$RC" "AC2 control: the unredirected stage exits 0"
assert_contains "$(claude_args)" "[--settings]" \
  "AC2 control: without the key the active profile's gateway args are passed"
assert_eq "unset" "$(key_state 1)" \
  "AC2 control: and the active profile's claude_api_credits=false means no key"

# ── AC3 (guard, green on base): every OTHER role is untouched ────────────────
reset
set_cfg "$CFG_BASE"
t_base="$(resolve_table | awk -F'\t' '$1 != "adversarial"')"
set_cfg "$CFG_REDIRECT"
t_red="$(resolve_table | awk -F'\t' '$1 != "adversarial"')"
assert_eq "$t_base" "$t_red" \
  "AC3 every role but the redirected one resolves byte-identically with and without the key"
assert_eq "8" "$(printf '%s\n' "$t_red" | grep -c .)" \
  "AC3 and the table still holds a row for every other role"

# ── AC4 (guard, green on base): the entry's own key wins ─────────────────────
reset
set_cfg '{"agents": {"profile": "local", "roles": {"adversarial": {"profile": "claude", "model": "opus"}}, "profiles": {
  "local": {"mode": "native", "runner": "claude", "model": "glm-local"},
  "claude": {"mode": "native", "runner": "claude", "model": "sonnet"}}}}'
assert_eq "opus" "$(field_of "$(resolve_line adversarial)" model)" \
  "AC4 a non-empty model on the referring entry wins over the referenced profile's"
# The same entry with the own model removed resolves to the profile's sonnet,
# so the value above really came from the entry and not from the profile.
set_cfg '{"agents": {"profile": "local", "roles": {"adversarial": {"profile": "claude"}}, "profiles": {
  "local": {"mode": "native", "runner": "claude", "model": "glm-local"},
  "claude": {"mode": "native", "runner": "claude", "model": "sonnet"}}}}'
assert_eq "sonnet" "$(field_of "$(resolve_line adversarial)" model)" \
  "AC4 control: without its own model the role takes the referenced profile's"

# ── AC5: the base key with no active profile ─────────────────────────────────
reset
set_cfg '{"agents": {"profiles": {"claude": {"mode": "native", "runner": "claude", "model": "opus"}},
  "roles": {"adversarial": {"profile": "claude"}}}}'
line="$(resolve_line adversarial)"
assert_eq "runner=claude runner_cmd= model=opus effort= profile=claude origin=role-profile" "$line" \
  "AC5 with no profile selected the base agents.roles.<role>.profile is honoured"
assert_eq "runner=claude runner_cmd= model= effort=" "$(resolve_line developer)" \
  "AC5 and an unredirected role keeps the no-profile resolution"

# ── AC6: unknown names and cycles fail at config load ────────────────────────
# No profile is selected in any of these: the check runs anyway.
reset
set_cfg '{"agents": {"profiles": {"claude": {"mode": "native", "runner": "claude"}},
  "roles": {"adversarial": {"profile": "nope"}}}}'
bash "$CONFIG" --dump >/dev/null 2>"$ERR"; rc=$?
assert_eq "4" "$rc" "AC6 an unknown referenced profile name: --dump exits 4"
assert_contains "$(cat "$ERR")" "reason=role-profile-unknown role=adversarial" \
  "AC6 and the reason line names the reason and the role"
assert_contains "$(cat "$ERR")" "nope" "AC6 and the unknown name"

reset
set_cfg '{"agents": {"roles": {"adversarial": {"profile": "nope"}}}}'
bash "$CONFIG" --dump >/dev/null 2>"$ERR"; rc=$?
assert_eq "4" "$rc" "AC6 with no profiles at all an unknown name still exits 4"
assert_contains "$(cat "$ERR")" "reason=role-profile-unknown role=adversarial" \
  "AC6 and the same reason line"

reset
set_cfg '{"agents": {"profile": "claude", "profiles": {"claude": {"mode": "native", "runner": "claude"}},
  "roles": {"adversarial": {"profile": "claude"}}}}'
bash "$CONFIG" --dump >/dev/null 2>"$ERR"; rc=$?
assert_eq "4" "$rc" "AC6 a role of the active profile naming that profile: exit 4"
assert_contains "$(cat "$ERR")" "reason=role-profile-cycle role=adversarial" \
  "AC6 and the reason is role-profile-cycle"

reset
set_cfg '{"agents": {"profile": "a", "profiles": {
  "a": {"mode": "native", "runner": "claude", "roles": {"adversarial": {"profile": "b"}}},
  "b": {"mode": "native", "runner": "claude", "roles": {"adversarial": {"profile": "a"}}}}}}'
bash "$CONFIG" --dump >/dev/null 2>"$ERR"; rc=$?
assert_eq "4" "$rc" "AC6 a two-profile cycle through the referenced profile: exit 4"
assert_contains "$(cat "$ERR")" "reason=role-profile-cycle role=adversarial" \
  "AC6 and the reason is role-profile-cycle"

# Positive control: the same profiles with no role redirect load fine.
reset
set_cfg '{"agents": {"profile": "claude", "profiles": {"claude": {"mode": "native", "runner": "claude"}}}}'
bash "$CONFIG" --dump >/dev/null 2>"$ERR"; rc=$?
assert_eq "0" "$rc" "AC6 control: a config with no role redirect loads"

# ── AC7: an unusable referenced profile refuses the dispatch ─────────────────
mkdir -p "$SANDBOX/bin-claude-only"
ln -s "$STUBS_DIR/claude" "$SANDBOX/bin-claude-only/claude"
NOPI="$SANDBOX/bin-claude-only:/usr/bin:/bin"

reset
set_cfg '{"agents": {"profiles": {"ghost": {"runner": "pi"}}, "roles": {"adversarial": {"profile": "ghost"}}}}'
PATH="$NOPI" bash "$AGENT" adversarial "the task text" >"$OUT_F" 2>"$ERR_F"; rc=$?
assert_eq "4" "$rc" "AC7 a referenced profile whose CLI is off PATH: dispatch exits 4"
assert_contains "$(cat "$ERR_F")" "pipeline-agent: reason=role-profile-unusable role=adversarial profile=ghost" \
  "AC7 and the reason line names the role and the profile"
assert_contains "$(cat "$ERR_F")" "detail=runner-pi-not-on-path" \
  "AC7 and the detail carries the profile's own unusable reason"
assert_eq "0" "$(runner_calls)" "AC7 and no runner was ever started"

# Positive control: the same ghost profile, unreferenced, dispatches normally
# under the same stripped PATH.
reset
set_cfg '{"agents": {"profiles": {"ghost": {"runner": "pi"}}}}'
PATH="$NOPI" bash "$AGENT" adversarial "the task text" >"$OUT_F" 2>"$ERR_F"; rc=$?
assert_eq "0" "$rc" "AC7 control: an unreferenced unusable profile does not stop the dispatch"
assert_eq "1" "$(runner_calls)" "AC7 control: and the stage really ran"

# ── AC8 (guard, green on base): a config without the key is untouched ────────
reset
set_cfg '{"agents": {"profile": "local", "roles": {"qa": {"model": "glm-qa"}}, "profiles": {
  "claude": {"mode": "native", "runner": "claude", "model": "opus"},
  "local": {"mode": "native", "runner": "claude", "model": "glm-local"}}}}'
_lf=$'\n'
_want=""
for _r in $ROLES; do
  _m="glm-local"
  [ "$_r" = "qa" ] && _m="glm-qa"
  _want="$_want$_r"$'\t'"runner=claude runner_cmd= model=$_m effort=$_lf"
done
assert_eq "$(printf '%s' "$_want")" "$(resolve_table)" \
  "AC8 with no role profile key the resolve table keeps its exact old shape"
assert_eq "0" "$(resolve_table | grep -c 'profile=')" \
  "AC8 and no resolve line carries a profile column"
assert_eq "0" "$(dump_keys | grep -Ec '^profile\.[A-Za-z0-9_-]+\.roles\.[A-Za-z0-9_.-]*\.profile$|^agents\.roles\.[A-Za-z0-9_.-]*\.profile$')" \
  "AC8 the dump gains no role profile key when no config sets one"
assert_eq "0" "$(dump_keys | grep -c 'role-profile')" \
  "AC8 and nothing in the dump mentions role-profile"

finish
