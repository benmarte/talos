#!/usr/bin/env bash
# `pipeline-criteria.sh map` reads only the test helpers' result lines, never a
# result-looking line that a failing assertion echoed inside its own diagnostic
# (#1283).
#
# `cmd_map` accepted a result at any indentation, and `fail()` indented only the
# FIRST line of its message, so a multi-line `expected:` / `actual:` value — a CI
# log, say, holding a line that reads `FAIL  AC2 rest drops a stale lease` —
# printed that line at column 0 and `map` counted it as a real AC2 failure. On PR
# #1265 this reported AC2 and AC3 as failed although every real assertion for
# them printed `ok`, and no fix round could clear it.
#
# AC1 drives the real tests/helpers.sh, so it is red until BOTH halves are fixed:
# the helpers indent every line of a diagnostic, and `map` reads only the helpers'
# exact result format (FAIL at column 0; ok at column 0 or after exactly two
# spaces). AC3 is the (same) guard: the accepted shapes must keep parsing.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

CRIT="$TALOS_ROOT/scripts/pipeline-criteria.sh"
trap '_is_trap_owner && _sandbox_cleanup' EXIT

# ── AC1: a FAIL line inside a failed assertion's diagnostic is not a result ──
# The fixture is a helpers.sh test: AC9's own assertion passes, and a DIFFERENT
# assertion fails with a multi-line actual that echoes a line reading
# `FAIL  AC9 ...`. Only the `  ok  AC9 ...` line is a real AC9 result.
cat > "$SANDBOX/fixture.sh" <<'TALOS_c1fixQp8Zk3Vw'
#!/usr/bin/env bash
. "$TALOS_ROOT/tests/helpers.sh"
pass "AC9 rest keeps a live lease"
_actual="$(printf 'ci log line one\nFAIL  AC9 rest drops a stale lease\nci log line three')"
assert_eq 'the whole log' "$_actual" 'a fixture assertion whose actual spans lines'
finish
TALOS_c1fixQp8Zk3Vw

bash "$SANDBOX/fixture.sh" > "$SANDBOX/run.out" 2>&1
assert_eq "1" "$?" "AC1 the fixture run is red (its assertion really fails)"
assert_contains "$(cat "$SANDBOX/run.out")" '  ok  AC9 rest keeps a live lease' \
  "AC1 the fixture's real AC9 assertion printed ok"
assert_eq "AC9 pass" "$(bash "$CRIT" map "$SANDBOX/run.out")" \
  "AC1 map ignores a FAIL line echoed inside a failed assertion's diagnostics"

# ── AC2: an over-indented result-looking line is not a result line at all ─────
printf '%s\n' \
  '      FAIL  AC9 six spaces before FAIL' \
  '    ok  AC9 four spaces before ok' > "$SANDBOX/indented.out"
assert_eq "" "$(bash "$CRIT" map "$SANDBOX/indented.out")" \
  "AC2 a result-looking line indented past the helpers' own shapes gives AC9 nothing"

# ── AC3 (same): the helpers' real result lines keep parsing exactly as today ──
printf '%s\n' 'FAIL  AC9 a real failure' > "$SANDBOX/real-fail.out"
assert_eq "AC9 fail" "$(bash "$CRIT" map "$SANDBOX/real-fail.out")" \
  "AC3 a real FAIL at column 0 is still AC9 fail"
printf '%s\n' '  ok  AC9 a real pass' > "$SANDBOX/real-ok2.out"
assert_eq "AC9 pass" "$(bash "$CRIT" map "$SANDBOX/real-ok2.out")" \
  "AC3 a real ok after two spaces is still AC9 pass"
printf '%s\n' 'ok  AC1 greets' > "$SANDBOX/real-ok0.out"
assert_eq "AC1 pass" "$(bash "$CRIT" map "$SANDBOX/real-ok0.out")" \
  "AC3 a real ok at column 0 is still AC1 pass"
printf '%s\n' '  ok  AC9 both a pass' 'FAIL  AC9 and a fail line' > "$SANDBOX/real-both.out"
assert_eq "AC9 fail" "$(bash "$CRIT" map "$SANDBOX/real-both.out")" \
  "AC3 an id with both a pass and a fail line is still fail"

finish
