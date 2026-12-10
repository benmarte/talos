#!/usr/bin/env bash
# test-bytecode-isolation.sh -- Python bytecode cannot fail one test from another
# (#1328):
#   AC3 the spend tests pass with a __pycache__ already in scripts/ (run on a copy
#       of the checkout; the real scripts/ is never written to)
#   AC4 tests/run-tests.sh exports PYTHONDONTWRITEBYTECODE=1 to every test
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

# ── AC3: a __pycache__ in scripts/ does not fail the spend tests ───────────
COPY="$SANDBOX/checkout"
mkdir -p "$COPY"
cp -R "$TALOS_ROOT/scripts" "$TALOS_ROOT/tests" "$TALOS_ROOT/templates" "$COPY/"
mkdir -p "$COPY/scripts/__pycache__"
for t in test-spend-format.sh test-events-spend-report.sh; do
  out="$(TALOS_ROOT="$COPY" bash "$COPY/tests/$t" 2>&1)"; rc=$?
  if [ "$rc" -eq 0 ]; then
    pass "AC3 $t passes with a __pycache__ in scripts/"
  else
    fail "AC3 $t passes with a __pycache__ in scripts/" "$(printf '%s\n' "$out" | grep -A1 '^FAIL' | head -20)"
  fi
done

# ── AC4: the runner stops Python writing bytecode ──────────────────────────
FIX="$SANDBOX/runner"
mkdir -p "$FIX/tests/stubs"
cp "$TALOS_ROOT/tests/run-tests.sh" "$FIX/tests/run-tests.sh"
printf '#!/usr/bin/env bash\n[ "${PYTHONDONTWRITEBYTECODE:-}" = "1" ]\n' > "$FIX/tests/test-env.sh"
out="$(env -u PYTHONDONTWRITEBYTECODE bash "$FIX/tests/run-tests.sh" --no-cache 2>&1)"; rc=$?
if [ "$rc" -eq 0 ]; then
  pass "AC4 a test run by run-tests.sh sees PYTHONDONTWRITEBYTECODE=1"
else
  fail "AC4 a test run by run-tests.sh sees PYTHONDONTWRITEBYTECODE=1" "$(printf '%s\n' "$out" | tail -8)"
fi

finish
