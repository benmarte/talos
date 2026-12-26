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
for fault in open refused multi-file; do
  assert_contains "$report" "$fault mapping validator[pilot]" "a $fault Tests: mapping is drafted before it costs a PM repair"
done
assert_eq 'suite mapping validator' "$(printf '%s\n' "$report" | grep '^suite mapping ')" 'a criterion fault is not a mapping fault'
assert_contains "$report" 'headed pm' 'a spec under the validator header is not a spec'
# The prompt section itself, over the re-review states the driver can prove.
pilot_text() (
  _issue=42 _role="$1" _shape="$2" _embed="$3" _RR="$4"
  . "$TALOS_ROOT/scripts/talos.sh" help >/dev/null
  cfg() { echo 42; }
  _talos_prompt_pilot
)
while read -r role shape embed rr narrowed; do
  text="$(pilot_text "$role" "$shape" "$embed" "$rr")"
  assert_contains "$text" 'Role pilot:' "$role $shape $rr keeps its full pilot duty"
  assert_eq "$narrowed" "$(printf '%s\n' "$text" | grep -Ec '^(Re-review|Fix round):')" "$role $shape embed=$embed $rr: narrowed only for proven repeat work"
done <<'CELLS'
reviewer first 1 delta 1
reviewer first 0 delta 0
reviewer first 1 too-large 0
reviewer first 1 full:evidence-changed 0
developer first 0 - 0
developer fix-round 0 - 1
CELLS
assert_contains "$(pilot_text reviewer first 1 delta)" 'validation, injection, authorization' 'a re-review keeps the security trace'
# Automatic selection names no issue; an unset or false key selects nothing.
auto_text() (
  _issue=42 _role="$1" _shape="$2" _embed=0 _RR='' _on="$3"
  . "$TALOS_ROOT/scripts/talos.sh" help >/dev/null
  cfg() { [ "$1" != pipeline.consolidate_roles ] || printf '%s' "$_on"; }
  _talos_prompt_pilot
)
for role in developer reviewer; do
  assert_eq '' "$(auto_text "$role" first false)$(auto_text "$role" first '')" "$role: automatic mode is off unless it is true"
done
for shape in first fix-round; do
  text="$(auto_text developer "$shape" true)"
  assert_contains "$text" 'update affected README, docs' "automatic developer $shape covers docs"
  assert_contains "$text" 'absent vs inherited fields, failures, equality and retries' "automatic developer $shape checks boundaries"
done
text="$(auto_text reviewer first true)"
assert_contains "$text" 'try to break the change' 'the automatic reviewer covers adversarial duties'
assert_contains "$text" 'validation, injection, authorization' 'the automatic reviewer covers security duties'
assert_contains "$text" 'Return only reviewer judgments, never security,' 'the automatic reviewer earns no other approval'
assert_not_contains "$(pilot_text developer first 0 -)$(pilot_text reviewer first 0 -)" 'break the change' 'a nomination keeps its own text'
assert_not_contains "$(pilot_text developer first 0 -)" 'absent vs inherited' 'a nominated developer keeps its own text'
while read -r line; do
  assert_eq "$line" "$(printf '%s\n' "$report" | grep -Fx -- "$line")" "automatic selection: $line"
done <<'CELLS'
auto off validator
auto string validator
auto brief off=False on=True
auto no-areas validator
auto blank-area validator
auto glob-area validator
auto null-area validator
auto mapped-areas validator
auto string-area validator
auto newline-area validator
auto handoff off Task 1 timer/cancel/once: reviewer app.py:3
auto handoff off Task 2 lock-leak/release/lock-freed: security app.py:3
auto handoff on Task 1 same-site app.py:3: reviewer timer/cancel/once, security lock-leak/release/lock-freed
auto routine validator[pilot]
auto inferred validator[pilot]
auto selects developer,reviewer
auto epic validator
auto design validator
auto area:auth validator
auto risky-path validator
auto migration validator
auto ambiguous validator
auto risk-pr reason=docs-paths pending=qa,docs,reviewer[pilot],security,adversarial
auto unknown-pr reason=fetch-failed pending=qa,docs,reviewer[pilot],security,adversarial
auto routine-pr reason=no-docs-paths pending=qa,reviewer[pilot]
auto schedule dispatches=4 roles=validator[pilot],developer[pilot],qa,reviewer[pilot]
auto decision routine-pr roles=reviewer skipped=security,adversarial reason=no-match
auto decision risk-pr roles=reviewer,security,adversarial skipped=- reason=unclassified
auto decision unknown-pr roles=reviewer,security,adversarial skipped=- reason=files-unreadable
CELLS
assert_eq 1 "$(printf '%s\n' "$report" | grep -c '^auto handoff on ')" 'one site is one inspection task in the real fix-round prompt'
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
# A group is an explicit list: exactly its numbers, with every exclusion kept.
while read -r line; do
  assert_eq "$line" "$(printf '%s\n' "$report" | grep -Fx -- "$line")" "group nomination: $line"
done <<'CELLS'
unlisted nominates - validator
malformed nominates - validator
group nominates 7,42 validator[pilot]
group epic validator
group design validator
group area:auth validator
group risk-pr reason=docs-paths pending=qa,docs,reviewer[pilot],security,adversarial
CELLS
# The list itself: typed, refused whole, repo-only and pinned for a run.
make_sandbox || exit 1
# How the prior reports ask for a brief: a stand-in shows the options it was given.
eval "$(sed -n "/^_TALOS_DATA_PY='/,/^'\$/p; /^_TALOS_PRIOR_PY=/,/^'\$/p" "$TALOS_ROOT/scripts/talos.sh")"
mkdir "$SANDBOX/stand-in" || exit 1
cat > "$SANDBOX/stand-in/talos_review.py" <<'PY'
def brief(data, **options):
    return data if 'plain' in data else 'options=%s\n%s' % (sorted(options.items()), data)
PY
prior() {  # <report> <role> [consolidate]
  printf '%s\n' "$1" > "$SANDBOX/prior.in"; shift
  python3 -I -B -c "$_TALOS_PRIOR_PY" "$SANDBOX/prior.in" "$SANDBOX/prior.out" "$SANDBOX/stand-in" "$@" && cat "$SANDBOX/prior.out"
}
text="$(prior 'original repro' developer true)"
assert_contains "$text" "options=[('consolidate', True)]" 'an automatic developer asks for a consolidated brief'
for duty in 'Inspect each shared site once' 'verify every independent requirement' 'identical cause only once' 'split distinct causes' 'original repro'; do
  assert_contains "$text" "$duty" "the automatic brief says: $duty"
done
for off in '' false; do
  text="$(prior 'original repro' developer "$off")"
  assert_contains "$text" 'options=[]' "consolidate='$off' asks for the legacy brief"
  assert_contains "$text" 'Work each Task once' "consolidate='$off' keeps the legacy instruction"
done
assert_not_contains "$(prior 'plain report' developer true)" 'Inspect each' 'reports with no index get no task instruction'
assert_not_contains "$(prior 'original repro' qa true)" 'options=' 'only the developer gets a brief'
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
export TALOS_HOME="$SANDBOX/user" PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
mkdir -p "$TALOS_HOME" || exit 1
group_cfg() { printf '{"pipeline": {"role_pilot_issue": 9, "role_pilot_issues": %s}}\n' "$1" > "$PIPELINE_CONFIG"; }
group() { bash "$CFG_SH" "${1:-pipeline.role_pilot_issues}" 2>"$SANDBOX/err"; }
dumped() { bash "$CFG_SH" --dump 2>"$SANDBOX/err" | tr '\0' '\n' | grep -c '^pipeline\.role_pilot_issues'; }
in_run() {
  env TALOS_RUN_PID="$$" TALOS_RUN_STARTED=2026-01-01T00:00:00Z PIPELINE_RUN_ID=fixture \
    TALOS_RUN_PROJECT="$PIPELINE_CONFIG" "$@"
}
for bad in '"*"' '42' '{"a": 42}' '["*"]' '[42, "43"]' '[42, true]' '[42, 0]' '[-1]' '[1.5]' '[[42]]' '[null]' '[42, 42]'; do
  group_cfg "$bad"
  assert_eq '' "$(group)" "malformed list $bad nominates nothing"
  assert_contains "$(cat "$SANDBOX/err")" 'pipeline.role_pilot_issues must be' "malformed list $bad is named"
  assert_eq 0 "$(dumped)" "malformed list $bad never reaches cfg()"
  assert_eq 9 "$(group pipeline.role_pilot_issue)" "malformed list $bad leaves the single nomination alone"
done
in_run bash "$CFG_SH" --pin-run main >/dev/null 2>&1
assert_eq 3 "$?" 'a run refuses to start on a malformed list'
group_cfg '[]'
assert_eq '' "$(group)$(cat "$SANDBOX/err")" 'an empty list is off, without a warning'
group_cfg '[7, 42]'
assert_eq "$(printf '7\n42')" "$(group)" 'a valid list prints one issue per line'
PIN="$(in_run bash "$CFG_SH" --pin-run main)"
pinned() { in_run env TALOS_RUN_SEAL="${PIN%% *}" TALOS_RUN_POLICY="${PIN#* }" bash "$CFG_SH" pipeline.role_pilot_issues 2>&1; }
assert_eq "$(printf '7\n42')" "$(pinned)" 'a run reads the list it was pinned with'
group_cfg '[7, 42, 43]'
assert_contains "$(pinned)" 'run-policy-input-changed' 'a list edited during a run is refused, not adopted'
rm -f "$PIPELINE_CONFIG"
unset PIPELINE_CONFIG
printf '%s\n' '{"pipeline": {"role_pilot_issues": [42]}}' > "$TALOS_HOME/talos.pipeline.json"
assert_eq '' "$(group)" 'the user-level file cannot nominate a group'
finish
