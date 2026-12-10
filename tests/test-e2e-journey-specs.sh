#!/usr/bin/env bash
# test-e2e-journey-specs.sh -- with tests.e2e_journeys declared, a user-facing
# criterion that touches no journey is `(prose: browser walkthrough)` and needs
# no browser spec for `pipeline-criteria.sh placement` to pass. Each assertion
# label starts with its AC id.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

mkdir scripts tests e2e
cp "$TALOS_ROOT"/scripts/* scripts/
cat > scripts/pipeline-vcs.sh <<'TALOS_Gx9rT3bNw6fL'
#!/usr/bin/env bash
case "$1" in
  view-issue)
    python3 -I -c 'import json, sys
print(json.dumps({"title": "t", "body": "issue body", "labels": [],
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$SPEC_FILE" ;;
  batch-members) : ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_Gx9rT3bNw6fL
printf '{"tests": {"e2e_journeys": ["e2e/sign-in.spec.ts"]}}\n' > talos.pipeline.json
printf 'sign in\n' > e2e/sign-in.spec.ts
printf '#!/usr/bin/env bash\n' > tests/test-export.sh
git checkout -q -b main
git add -A
git commit -q -m "base"
git update-ref refs/remotes/origin/main HEAD
git checkout -q -b feat/issue-7-export
# The fixture's ids are built at run time so this file carries no label of its own.
fx=AC
printf 'echo "  ok  %s1 export writes a header row"\n' "$fx" >> tests/test-export.sh
git add tests
git commit -q -m "test(#7): export"

export SPEC_FILE="$SANDBOX/.git/spec.md"
placement() {  # $@ = the checklist lines
  printf '**PM spec:** export\n\n**Acceptance criteria**\n' > "$SPEC_FILE"
  printf '%s\n' "$@" '' '**Tests:** `tests/test-export.sh`' >> "$SPEC_FILE"
  OUT="$(bash scripts/pipeline-criteria.sh placement 7 2>&1)"; RC=$?
}

crit=('- [ ] AC1 export writes a header row (test)'
      '- [ ] AC2 the settings page shows an Export button (prose: browser walkthrough)')
placement "${crit[@]}"
assert_eq "placement: ok" "$OUT" "AC4 a walkthrough criterion outside the journeys needs no browser spec"
assert_eq "0" "$RC" "AC4 placement exits 0"
assert_eq "" "$(git diff --name-only origin/main..HEAD -- e2e)" "AC4 the branch adds no browser spec"

# Positive control: the same run does report a criterion that has no test.
placement "${crit[@]}" '- [ ] AC3 export quotes commas (test)'
assert_eq "${fx}3 not-in-tests-files
placement: GAP 1" "$OUT" "AC4 control: placement still reports an unplaced test criterion"

finish
