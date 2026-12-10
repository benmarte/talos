#!/usr/bin/env bash
# test-spec-check-id-collision.sh -- `pipeline-criteria.sh spec-check` and the
# criterion ids a `Tests:` file already labels. The #975 pure-text refusal is gone
# (#1303): an id a file labelled before this branch is not a collision at all --
# red-check compares only the cases the branch adds or changes -- so spec-check
# prints ok and the other refusals are unchanged.
#   AC1  an existing Tests file that labels AC2 no longer refuses a (test) AC2
#   AC2  a Tests file that does not exist yet passes, whatever its ids
#   AC3  ids not labelled in the existing file pass
#   AC4  a (prose: ...) criterion whose id is labelled is no collision
#   AC5  `spec-check -` (stdin) applies the same rule
#   AC6  red-check's collision tests still pass
# No GitHub write, no LLM call, no network.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
trap '_is_trap_owner && _sandbox_cleanup' EXIT

CRIT="$TALOS_ROOT/scripts/pipeline-criteria.sh"
FIX="$SANDBOX/checkout"
mkdir -p "$FIX/tests" || exit 1
SPEC="$SANDBOX/spec.md"

# The existing Tests file: it labels AC2 (a quoted label) and AC10 (an ok line).
cat > "$FIX/tests/test-old.sh" <<'TALOS_OLDFILE_x7Qm2'
assert_eq "a" "a" "AC2 an earlier issue's criterion"
echo "  ok  AC10 another one"
TALOS_OLDFILE_x7Qm2

# spec TESTS_FILE: AC1 (test), AC2 (test), AC3 (prose) and the Tests: line
spec() {
  {
    printf '**PM spec:** x\n\n**Acceptance criteria**\n'
    printf -- '- [ ] AC1 greet prints hello (test)\n'
    printf -- '- [ ] AC2 greet is polite (test)\n'
    printf -- '- [ ] AC3 the README names it (prose: doc wording)\n\n'
    printf '**Tests:** `%s`\n' "$1"
  } > "$SPEC"
}
# run_spec: OUT and RC of spec-check from inside the fixture checkout
run_spec() { OUT="$(cd "$FIX" && bash "$CRIT" spec-check "$SPEC" 2>/dev/null)"; RC=$?; }

spec tests/test-old.sh
run_spec
assert_eq "0:spec-check: ok" "$RC:$OUT" "AC1 an id already labelled in an existing Tests file is no refusal (#1303)"
assert_not_contains "$OUT" "id-collision" "AC1 no id-collision line is printed"

spec tests/test-new.sh
run_spec
assert_eq "0:spec-check: ok" "$RC:$OUT" "AC2 a Tests file that does not exist yet passes"

# AC3: the existing file labels AC2 and AC10; AC1 is neither
{
  printf '**PM spec:** x\n\n**Acceptance criteria**\n'
  printf -- '- [ ] AC1 greet prints hello (test)\n\n'
  printf '**Tests:** `tests/test-old.sh`\n'
} > "$SPEC"
run_spec
assert_eq "0:spec-check: ok" "$RC:$OUT" "AC3 ids not labelled in the existing file pass (AC1 is not AC10)"

# AC4: a prose criterion whose id is labelled is no collision
{
  printf '**PM spec:** x\n\n**Acceptance criteria**\n'
  printf -- '- [ ] AC1 greet prints hello (test)\n'
  printf -- '- [ ] AC2 the README names it (prose: doc wording)\n\n'
  printf '**Tests:** `tests/test-old.sh`\n'
} > "$SPEC"
run_spec
assert_eq "0:spec-check: ok" "$RC:$OUT" "AC4 a prose criterion with a labelled id is not a collision"

# AC5: the same rule from stdin
spec tests/test-old.sh
OUT="$(cd "$FIX" && bash "$CRIT" spec-check - < "$SPEC" 2>/dev/null)"; RC=$?
assert_eq "0:spec-check: ok" "$RC:$OUT" "AC5 spec-check - passes a labelled id in an existing Tests file"
assert_not_contains "$OUT" "id-collision" "AC5 spec-check - prints no id-collision line"

finish
