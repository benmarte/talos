#!/usr/bin/env bash
# test-fd3-isolation-bound.sh -- #1118: the per-call bound in
# test-check-table-fd3-isolation.sh comes from one named variable that is large
# enough for a loaded machine, and a verb that blocks on fd 3 is still reported
# as a hang. The proof runs that file with a short bound against a stub verb.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

NAME="test-check-table-fd3-isolation.sh"
TARGET="$TALOS_ROOT/tests/$NAME"

# ── AC1: one named, overridable bound of at least 60 s ───────────────────────
DEFAULT="$(sed -n 's/^FD3_CALL_BOUND="\${FD3_CALL_BOUND:-\([0-9][0-9]*\)}"$/\1/p' "$TARGET")"
if [ "$(printf '%s\n' "$DEFAULT" | grep -c .)" -eq 1 ] && [ "$DEFAULT" -ge 60 ]; then
  pass "AC1 FD3_CALL_BOUND is set once, overridable, with a default of at least 60"
else
  fail "AC1 FD3_CALL_BOUND is set once, overridable, with a default of at least 60" "default read: '$DEFAULT'"
fi
USES="$(grep -o 'run_bounded "\$FD3_CALL_BOUND"' "$TARGET" | grep -c . || true)"
if [ "$USES" -ge 4 ]; then
  pass "AC1 the bounded calls use \"\$FD3_CALL_BOUND\""
else
  fail "AC1 the bounded calls use \"\$FD3_CALL_BOUND\"" "expected at least 4 uses, found $USES"
fi
assert_eq "" "$(grep -nE 'run_bounded[[:space:]]+[0-9]' "$TARGET" || true)" "AC1 no bounded call has a literal number of seconds"

# ── AC2: a verb that blocks on fd 3 is still reported as a hang ──────────────
# A copy of the repo layout made of links, except pipeline-vcs.sh: a stub that
# reads fd 3 to EOF. A closed fd 3 or the junk file returns at once; the
# never-closing fifo blocks.
FAKE="$SANDBOX/fake-root"
mkdir -p "$FAKE/tests" "$FAKE/scripts"
for f in helpers.sh stubs "$NAME"; do ln -s "$TALOS_ROOT/tests/$f" "$FAKE/tests/$f"; done
for f in "$TALOS_ROOT"/scripts/*; do
  [ "$(basename "$f")" = pipeline-vcs.sh ] || ln -s "$f" "$FAKE/scripts/$(basename "$f")"
done
printf 'cat <&3 >/dev/null 2>&1\nexit 0\n' > "$FAKE/scripts/pipeline-vcs.sh"

OUT="$SANDBOX/fd3-run.txt"
TALOS_ROOT="$FAKE" FD3_CALL_BOUND=2 run_bounded 30 bash "$FAKE/tests/$NAME" >"$OUT" 2>&1
RC=$?
if [ "$RC" -ne 0 ] && [ "$RC" -ne 124 ]; then
  pass "AC2 with FD3_CALL_BOUND=2 a blocking verb fails the file within 30 s"
else
  fail "AC2 with FD3_CALL_BOUND=2 a blocking verb fails the file within 30 s" "exit $RC (124: the 30 s outer bound fired)"
fi
# The line after a failed AC1 label carries that assertion's values.
HANG="$(awk '/^FAIL  AC1 / { label = $0; getline; if ($0 ~ /actual: 124$/) print label }' "$OUT")"
assert_contains "$HANG" "FAIL  AC1 " "AC2 a failed AC1 assertion reports the blocked call as actual: 124"

finish
