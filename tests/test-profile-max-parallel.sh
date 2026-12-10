#!/usr/bin/env bash
# tests/test-profile-max-parallel.sh -- #1316: a profile may cap concurrency.
#
# `agents.profiles.<name>.max_parallel` is a positive integer that caps the
# effective `issues.max_parallel` to min(resolved, cap) while that profile is
# active. The cap is applied inside the loader, so every consumer of
# issues.max_parallel sees it, and it never leaks out as an `agents.max_parallel`
# key. A value that is not a positive integer -- 0, a negative, a fraction, or
# any string, "2" included -- makes the config invalid: one reason line and
# exit 4, from whichever entry point reads config, and even when some other
# profile is the active one. `--show` credits the capped value to the profile
# that capped it, naming the layer that holds the key.
#
# Follows tests/test-profile-roles-merge.sh: stub runners and a copy of scripts/
# in a sandbox. Repo layer = talos.pipeline.json in the checkout, user layer =
# the talos.pipeline.json under TALOS_HOME. A profile carries `runner: claude`
# and `mode: native` so it is usable; with no harness detected no mode is
# refused.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

INST="$SANDBOX/inst"
mkdir -p "$INST"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"
cp -R "$TALOS_ROOT/agents" "$INST/agents"
CONFIG="$INST/scripts/pipeline-config.sh"
printf '#!/usr/bin/env bash\nexit 2\n' > "$INST/scripts/pipeline-worktree.sh"

USERHOME="$SANDBOX/userhome"
mkdir -p "$USERHOME"

reset() {
  rm -rf "${SANDBOX:?}/.talos" talos.pipeline.json "${USERHOME:?}/talos.pipeline.json"
  unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE
}
set_repo() { printf '%s\n' "$1" > talos.pipeline.json; }
set_user() { printf '%s\n' "$1" > "$USERHOME/talos.pipeline.json"; }
# read_key <key>: the single-key read, user layer from USERHOME.
read_key() { env TALOS_HOME="$USERHOME" bash "$CONFIG" "$1" 2>/dev/null; }
# read_err <key>: that read's stderr only.
read_err() { env TALOS_HOME="$USERHOME" bash "$CONFIG" "$1" 2>&1 >/dev/null; }
# dump_get <key>: the value of one pair of `--dump`.
dump_get() {
  env TALOS_HOME="$USERHOME" bash "$CONFIG" --dump 2>/dev/null | python3 -I -c '
import sys
parts = sys.stdin.buffer.read().split(b"\0")
want = sys.argv[1].encode()
for i in range(0, len(parts) - 1, 2):
    if parts[i] == want:
        sys.stdout.write(parts[i + 1].decode("utf-8", "replace"))
        break' "$1"
}
# dump_keys: every key `--dump` lists, one per line.
dump_keys() { env TALOS_HOME="$USERHOME" bash "$CONFIG" --dump 2>/dev/null | tr '\0' '\n'; }
# show_row <key> [prefix]: the one --show row of exactly that key (tab columns
# key/value/layer), "" when no such row is listed.
show_row() {
  env TALOS_HOME="$USERHOME" bash "$CONFIG" --show "${2:-$1}" 2>/dev/null \
    | awk -F'\t' -v k="$1" '$1 == k'
}

# ── AC1: the cap applies to the resolved value ───────────────────────────────
reset
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "local", "profiles": {"local": {"runner": "claude", "mode": "native", "max_parallel": 1}}}}'
assert_eq "" "$(read_err issues.max_parallel)" \
  "AC1 a profile max_parallel is a known key: the read warns on no stderr"
assert_eq "1" "$(read_key issues.max_parallel)" \
  "AC1 a profile cap of 1 caps a resolved issues.max_parallel of 4 to 1"

# The cap is min(), never a floor: above the resolved value it changes nothing.
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "local", "profiles": {"local": {"runner": "claude", "mode": "native", "max_parallel": 8}}}}'
assert_eq "4" "$(read_key issues.max_parallel)" \
  "AC1 a cap of 8 above the resolved 4 leaves 4"

# A whole-number float is the integer the validator accepted it as: 2.0 means a
# cap of 2, not no cap at all. The validator takes it, so the applier must
# honour it -- a raw float reaching the applier's int guard silently caps
# nothing and the single-connection backend runs at full concurrency.
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "local", "profiles": {"local": {"runner": "claude", "mode": "native", "max_parallel": 2.0}}}}'
assert_eq "2" "$(read_key issues.max_parallel)" \
  "AC1 a whole-number float cap of 2.0 caps a resolved 4 to 2"
assert_eq "$(printf 'issues.max_parallel\t2\tproject-profile:local')" "$(show_row issues.max_parallel)" \
  "AC1 and --show credits the float-capped value to the repo file's profile"

# A profile that does not name the key caps nothing, even when another one does.
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "plain", "profiles": {"plain": {"runner": "claude", "mode": "native"}, "local": {"runner": "claude", "mode": "native", "max_parallel": 1}}}}'
assert_eq "4" "$(read_key issues.max_parallel)" \
  "AC1 an active profile without max_parallel leaves the resolved 4"

# ── AC2: the cap reaches --dump, and never leaks as agents.max_parallel ──────
reset
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "local", "profiles": {"local": {"runner": "claude", "mode": "native", "max_parallel": 1}}}}'
assert_eq "1" "$(dump_get issues.max_parallel)" \
  "AC2 --dump carries the capped issues.max_parallel"
assert_eq "" "$(dump_keys | grep -x 'agents.max_parallel' || true)" \
  "AC2 --dump lists no agents.max_parallel key"
assert_eq "" "$(show_row agents.max_parallel agents.)" \
  "AC2 --show lists no agents.max_parallel row"
# The allowance is profile-only: the base key stays unknown and still warns.
set_repo '{"agents": {"max_parallel": 2}}'
assert_contains "$(read_err issues.max_parallel)" "unknown config key 'agents.max_parallel'" \
  "AC2 a base-level agents.max_parallel stays an unknown key and warns"

# ── AC3: a value that is not a positive integer is config-invalid ────────────
check_invalid() {  # <json value> <label>
  local v="$1" label="$2" err rc
  set_repo "{\"issues\": {\"max_parallel\": 4}, \"agents\": {\"profile\": \"local\", \"profiles\": {\"local\": {\"runner\": \"claude\", \"mode\": \"native\", \"max_parallel\": $v}}}}"
  # A config that does not parse is treated as absent, which would make every
  # check below pass for the wrong reason: name the fixture as the cause.
  python3 -I -c 'import json,sys; json.load(open(sys.argv[1]))' talos.pipeline.json \
    || fail "AC3 $label: the fixture parses" "not valid JSON: $(cat talos.pipeline.json)"
  err="$(env TALOS_HOME="$USERHOME" bash "$CONFIG" --dump 2>&1 >/dev/null)"; rc=$?
  assert_eq "4" "$rc" "AC3 $label: --dump exits 4"
  assert_eq "1" "$(printf '%s\n' "$err" | grep -c '^pipeline-config:')" \
    "AC3 $label: --dump prints exactly one pipeline-config: line"
  assert_contains "$err" "agents.profiles.local.max_parallel" \
    "AC3 $label: --dump names agents.profiles.local.max_parallel"
  err="$(env TALOS_HOME="$USERHOME" bash "$CONFIG" issues.max_parallel 2>&1 >/dev/null)"; rc=$?
  assert_eq "4" "$rc" "AC3 $label: a single-key read exits 4"
  assert_eq "1" "$(printf '%s\n' "$err" | grep -c '^pipeline-config:')" \
    "AC3 $label: the single-key read prints exactly one pipeline-config: line"
  assert_contains "$err" "agents.profiles.local.max_parallel" \
    "AC3 $label: the single-key read names agents.profiles.local.max_parallel"
}
reset
check_invalid '0' '0'
check_invalid '-1' 'a negative'
check_invalid '"2"' 'the string "2"'
check_invalid '1.5' 'a fraction'

# Reported whether or not the faulty profile is the one in use.
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "plain", "profiles": {"plain": {"runner": "claude", "mode": "native"}, "local": {"runner": "claude", "mode": "native", "max_parallel": 0}}}}'
err="$(env TALOS_HOME="$USERHOME" bash "$CONFIG" issues.max_parallel 2>&1 >/dev/null)"; rc=$?
assert_eq "4" "$rc" "AC3 an inactive profile's bad cap still exits 4"
assert_contains "$err" "agents.profiles.local.max_parallel" \
  "AC3 and names the profile that holds it, not the active one"

# ── AC4: --show credits the capped value to the profile that capped it ───────
reset
set_repo '{"issues": {"max_parallel": 4}}'
set_user '{"agents": {"profile": "local", "profiles": {"local": {"runner": "claude", "mode": "native", "max_parallel": 1}}}}'
assert_eq "$(printf 'issues.max_parallel\t1\tprofile:local')" "$(show_row issues.max_parallel)" \
  "AC4 a cap from a global-file profile shows layer profile:local"

set_user '{"agents": {}}'
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "local", "profiles": {"local": {"runner": "claude", "mode": "native", "max_parallel": 1}}}}'
assert_eq "$(printf 'issues.max_parallel\t1\tproject-profile:local')" "$(show_row issues.max_parallel)" \
  "AC4 a cap from the repo file's profile shows layer project-profile:local"

# With no cap in force the row keeps the layer of the file that set the value.
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "plain", "profiles": {"plain": {"runner": "claude", "mode": "native"}, "local": {"runner": "claude", "mode": "native", "max_parallel": 1}}}}'
assert_eq "$(printf 'issues.max_parallel\t4\trepo')" "$(show_row issues.max_parallel)" \
  "AC4 an active profile that caps nothing leaves the file's own layer"

# ── AC5: nothing changes without a cap ───────────────────────────────────────
reset
set_repo '{"issues": {"max_parallel": 4}}'
assert_eq "4" "$(read_key issues.max_parallel)" \
  "AC5 with no profile at all the resolved value is untouched"
assert_eq "$(printf 'issues.max_parallel\t4\trepo')" "$(show_row issues.max_parallel)" \
  "AC5 and --show keeps naming the file that set it"

set_repo '{}'
assert_eq "1" "$(read_key issues.max_parallel)" \
  "AC5 with no profile and no file value the table default still answers"
assert_eq "$(printf 'issues.max_parallel\t1\tdefault')" "$(show_row issues.max_parallel)" \
  "AC5 and its layer is still default"

reset
set_repo '{"issues": {"max_parallel": 4}, "agents": {"profile": "plain", "profiles": {"plain": {"runner": "claude", "mode": "native"}}}}'
assert_eq "4" "$(read_key issues.max_parallel)" \
  "AC5 an active profile without the key changes nothing"
assert_eq "$(printf 'issues.max_parallel\t4\trepo')" "$(show_row issues.max_parallel)" \
  "AC5 and its --show row is unchanged"

finish
