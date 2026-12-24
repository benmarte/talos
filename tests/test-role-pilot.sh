#!/usr/bin/env bash
# Compare dispatch identities, never tokens or inferred approval outcomes.
set -u
. "$(dirname "$0")/helpers.sh"
report="$(python3 -IB "$TALOS_ROOT/tests/fixtures/role-pilot.py")" || exit 1
assert_contains "$report" 'baseline routine validator pm' 'the original checklist needs PM repair'
for reason in epic design area:auth risk usable; do
  assert_eq "$reason triage validator" "$(printf '%s\n' "$report" | grep "^$reason triage ")" \
    "$reason keeps specification separate even when nominated"
done
assert_eq 'restored validator' "$(printf '%s\n' "$report" | grep '^restored ')" 'removing nomination restores normal triage'
assert_contains "$report" 'pilot routine validator[pilot] developer[pilot]' 'one validator handoff supplies the usable PM spec'
assert_contains "$report" 'baseline routine-pr reason=no-docs-paths pending=qa,reviewer' 'the baseline retains QA and review'
assert_contains "$report" 'pilot routine-pr reason=no-docs-paths pending=qa,reviewer[pilot]' 'the unified reviewer is not QA'
for arm in baseline pilot; do
  reviewer=reviewer
  [ "$arm" != pilot ] || reviewer='reviewer[pilot]'
  assert_contains "$report" "$arm risk-pr reason=docs-paths pending=qa,docs,$reviewer,security,adversarial" 'a mandatory specialist is not absorbed by review'
  assert_contains "$report" "$arm unknown-pr reason=fetch-failed pending=qa,docs,$reviewer,security,adversarial" 'an unreadable diff retains docs and every specialist'
done
# First-pass schedules: <arm> <required_when> <PR files> <dispatches> <roles>.
while read -r arm rules files count roles; do
  assert_eq "schedule $arm $rules $files dispatches=$count roles=$roles" \
    "$(printf '%s\n' "$report" | grep "^schedule $arm $rules $files ")" \
    "$arm schedule, $rules reviews, $files PR: every mandatory role is dispatched"
done <<'CELLS'
baseline conditional code 5 validator,pm,developer,qa,reviewer
baseline conditional docs 6 validator,pm,developer,qa,docs,reviewer
baseline unconditional code 7 validator,pm,developer,qa,reviewer,security,adversarial
baseline unconditional docs 8 validator,pm,developer,qa,docs,reviewer,security,adversarial
pilot conditional code 4 validator[pilot],developer[pilot],qa,reviewer[pilot]
pilot conditional docs 5 validator[pilot],developer[pilot],qa,docs,reviewer[pilot]
pilot unconditional code 6 validator[pilot],developer[pilot],qa,reviewer[pilot],security,adversarial
pilot unconditional docs 7 validator[pilot],developer[pilot],qa,docs,reviewer[pilot],security,adversarial
CELLS
for rules in conditional unconditional; do
  for files in code docs; do
    assert_contains "$report" "delta $rules $files-to-$files pm=-1 docs=+0 net=-1" \
      "$rules reviews, same $files PR: only the PM handoff differs"
  done
  assert_contains "$report" "delta $rules code-to-docs pm=-1 docs=+1 net=+0" \
    "$rules reviews: a docs dispatch the pilot's edit adds offsets the PM handoff"
done
assert_eq 'reviewer judgment accepted as reviewer' "$(printf '%s\n' "$report" | grep '^reviewer judgment')" \
  'the same reviewer judgment is refused as any other role even with the same verdict vocabulary'
assert_contains "$report" 'changed-head pending=qa,docs,reviewer[pilot],security,adversarial' \
  'an old no-match cannot remove specialists on a different head'
assert_contains "$report" 'multiline developer[pilot] posted=True' 'a file list on the next line is still a complete spec'
for fault in missing incomplete unmapped empty-field; do
  assert_contains "$report" "$fault pm posted=False" "$fault combined specification falls back before posting"
done
assert_contains "$report" 'unusable pm posted=True' 'spec-usable still refuses a posted criterion about tests themselves'
assert_contains "$report" 'no-checklist pm' 'a pilot spec cannot replace the original has-spec prerequisite'
# The fixture's own checks before a post are not the router's gates after it.
assert_contains "$report" 'unusable production has-spec=0 spec-usable=4' 'spec-usable alone refuses what the fixture let through'
assert_contains "$report" 'no-checklist production has-spec=1 spec-usable=0' 'has-spec alone refuses the original body'
for verdict in ALREADY_FIXED DUPLICATE NEEDS_MORE_INFO SECURITY_THREAT; do
  assert_contains "$report" "$verdict next=stop spec=False" "$verdict stops without a PM spec"
done
assert_contains "$report" 'epic planner' 'an epic still needs planning'
assert_contains "$report" 'design designer' 'design is not absorbed by the validator'
assert_contains "$report" 'risk pm threat' 'a risky issue still needs PM and threat modeling'
assert_contains "$report" 'ambiguous pm' 'unspecified scope retains PM'
finish
