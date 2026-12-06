#!/usr/bin/env bash
# tests/test-sandbox-operator-env.sh -- #1211: make_sandbox clears the
# operator/run environment that selects a profile or a harness
# (TALOS_PROFILE, TALOS_HARNESS, TALOS_PROFILE_RUNNER_OPTIONAL), next to the
# variables it already unsets (#554, #560, #604). Left set, an operator who
# exports a profile changes the suite's results: with TALOS_PROFILE=local
# every sandboxed config load stops reason=profile-unknown on a sandbox
# config that defines no `local` profile.
#
# Each case runs in its own subprocess: the variable under test is exported
# BEFORE that subprocess calls make_sandbox, and the check runs inside the
# sandbox afterwards -- exactly the inheritance a stage test sees. A test
# that wants a profile sets it after make_sandbox (AC5), which must keep
# working.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

# The subprocess fixture: its own sandbox, a copy of scripts/ (worktree verb
# stubbed, like tests/test-llm-profiles.sh) and a config that declares one
# profile ("sushi") and no "local" profile. Prints machine-readable results.
SUB="$SANDBOX/case.sh"
cat > "$SUB" <<'SUBEOF'
#!/usr/bin/env bash
set -u
. "$TALOS_ROOT/tests/helpers.sh"
make_sandbox || exit 91
use_stubs
INST="$SANDBOX/inst"
mkdir -p "$INST"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"
cp -R "$TALOS_ROOT/agents" "$INST/agents"
printf '#!/usr/bin/env bash\nexit 2\n' > "$INST/scripts/pipeline-worktree.sh"
CONFIG="$INST/scripts/pipeline-config.sh"
TALOS="$INST/scripts/talos.sh"
cat > talos.pipeline.json <<'CFG'
{"agents": {"profiles": {"sushi": {"mode": "inline", "subagents": false, "model": "m1"}}}}
CFG
case "$CASE" in
  ac1)
    bash "$CONFIG" --dump >/dev/null 2>&1
    printf 'rc=%s\n' "$?"
    ;;
  ac2)
    out="$(bash "$TALOS" env 2>/dev/null)"; rc=$?
    printf 'rc=%s\n' "$rc"
    printf 'empty_profile_lines=%s\n' "$(printf '%s\n' "$out" | grep -c '^PROFILE=$')"
    ;;
  ac3)
    out="$(bash "$TALOS" env 2>/dev/null)"; rc=$?
    printf 'rc=%s\n' "$rc"
    printf 'env_origin_lines=%s\n' "$(printf '%s\n' "$out" | grep -c '^HARNESS_ORIGIN=env$')"
    ;;
  ac4)
    printf 'opt=[%s]\n' "${TALOS_PROFILE_RUNNER_OPTIONAL:-}"
    ;;
  ac5)
    TALOS_PROFILE=sushi bash "$TALOS" env 2>/dev/null \
      | grep '^PROFILE_ORIGIN=' | sed 's/^/line=/'
    ;;
esac
SUBEOF

run_case() {  # <case> [VAR=val ...] -- the VARs are exported before make_sandbox
  local _case="$1"; shift
  env -u TALOS_PROFILE -u TALOS_HARNESS -u TALOS_PROFILE_RUNNER_OPTIONAL \
      TALOS_ROOT="$TALOS_ROOT" CASE="$_case" "$@" bash "$SUB"
}
field() { printf '%s\n' "$1" | sed -n "s/^$2=//p" | head -n 1; }

# AC1: an operator-exported unknown profile must not fail-closed the sandbox.
out="$(run_case ac1 TALOS_PROFILE=local)"
assert_eq "0" "$(field "$out" rc)" "AC1 TALOS_PROFILE=local before make_sandbox: pipeline-config.sh --dump exits 0 inside the sandbox"

# AC2: the exported profile must not reach `talos.sh env` either.
out="$(run_case ac2 TALOS_PROFILE=local)"
assert_eq "0" "$(field "$out" rc)" "AC2 TALOS_PROFILE=local before make_sandbox: talos.sh env exits 0"
assert_eq "1" "$(field "$out" empty_profile_lines)" "AC2 TALOS_PROFILE=local before make_sandbox: talos.sh env prints an empty PROFILE= line"

# AC3: an operator-exported harness must not report origin=env inside the sandbox.
out="$(run_case ac3 TALOS_HARNESS=pi)"
assert_eq "0" "$(field "$out" rc)" "AC3 TALOS_HARNESS=pi before make_sandbox: talos.sh env exits 0"
assert_eq "0" "$(field "$out" env_origin_lines)" "AC3 TALOS_HARNESS=pi before make_sandbox: talos.sh env prints no HARNESS_ORIGIN=env line"

# AC4: the map-only opt-out flag is operator/run state too.
out="$(run_case ac4 TALOS_PROFILE_RUNNER_OPTIONAL=1)"
assert_eq "[]" "$(field "$out" opt)" "AC4 TALOS_PROFILE_RUNNER_OPTIONAL=1 before make_sandbox: unset inside the sandbox"

# AC5: the unset runs once at sandbox creation -- a profile the test exports
# on purpose afterwards is still selected (green on base by construction).
out="$(run_case ac5)"
assert_eq "line=PROFILE_ORIGIN=env" "$(printf '%s\n' "$out" | head -n 1)" "AC5 TALOS_PROFILE=sushi exported after make_sandbox: talos.sh env prints PROFILE_ORIGIN=env"

finish
