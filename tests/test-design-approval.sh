#!/usr/bin/env bash
# test-design-approval.sh -- design.approval (#1660), the default: with `none` or
# unset there is no gate, and Talos answers as it did before the key existed.
#   AC1  unset or none: no gate    (the label flow of `owner` is tests/test-design-label.sh)
#   AC40 `next` answers as origin/main did, for a fixed list of specs
#   AC41 so do `post-design`, `done designer` and the designer's prompt
# The expected answers of AC40 and AC41 were recorded from origin/main at 64c0ac15
# with these same fixtures (4ea63d59, the base, changed none of the code that
# gives them); they are not computed by the code under test.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
A="$(sha a)"
F='```'
FENCED_ONLY="$SPEC

Example of a section a designer writes:

$F
## Design
kind: flow
$F"
UNMATCHED="**PM spec:** login

Sample output:

    $F
    \$ talos login

**Acceptance criteria:**
- [ ] AC1 a login with a bad MFA code is refused (test)

**Tests:** \`tests/test-login.sh\`

## Design
kind: ui

- a blue button"
lines() { last_comment 22 | grep -c "^## $1\$"; }

# ── AC1: no gate by default ──────────────────────────────────────────────────
for v in - none; do
  cfg "$v"
  thread 22 x "$(spec a)"
  labels 22 pipeline:dev
  expect 22 "$DEVELOPER" "AC1 with design.approval ${v/-/unset} a designed spec goes to the developer"
  assert_eq "0:pipeline:dev:1" "$(writes):$(L 22):$(comments 22)" "AC1 with design.approval ${v/-/unset} nothing is written: no label, no comment"
done

# ── AC40: `next` as on origin/main ───────────────────────────────────────────
for v in none; do
  t="design.approval $v"
  for designer in true false; do
    cfg "$v" "$designer"
    d="$t, designer $designer"
    thread 22 x "$SPEC"; labels 22 pipeline:dev
    expect 22 "action=dispatch stage=$([ "$designer" = true ] && echo designer || echo developer) issue=22" "AC40 $d: a spec with no design"
    thread 22 x "$FENCED_ONLY"; labels 22 pipeline:dev
    expect 22 "$DEVELOPER" "AC40 $d: a \`## Design\` line only inside a fenced example counts as a design, as on main"
    thread 22 x "$UNMATCHED"; labels 22 pipeline:dev
    expect 22 "$DEVELOPER" "AC40 $d: a design under an unmatched indented fence goes to the developer"
    thread 22 x "$(spec a)" x "$(review "$A")"; labels 22 pipeline:dev design:review design:changes
    expect 22 "$DEVELOPER" "AC40 $d: design labels left on the issue are ignored"
    assert_eq "0:design:changes design:review pipeline:dev" "$(writes):$(L 22)" "AC40 $d: and left alone"
    thread 22 x "$(spec a)"; labels 22 pipeline:dev pipeline:blocked
    expect 22 "action=wait reason=blocked" "AC40 $d: a blocked issue waits as blocked"
  done
  cfg "$v" true '["login"]'
  thread 22 x "$(spec a)"; labels 22 pipeline:dev
  expect 22 "action=dispatch stage=threat issue=22" "AC40 $t: a design in a risk area goes to the threat stage"
  thread 22 x "$(spec a)"$'\n\n## Threat model\n- [ ] AC2 a bad MFA code is refused (test)'; labels 22 pipeline:dev
  expect 22 "$DEVELOPER" "AC40 $t: with its threat model it goes to the developer"
  cfg "$v"
  thread 22 x "$SPEC"; labels 22 pipeline:dev
  labels 23 pipeline:ready; thread 23
  expect "" "$DESIGNER" "AC40 $t: the untargeted walk starts the designer on the in-flight issue"
  labels 23
done

# ── AC41: `post-design`, `done designer` and the prompt as on origin/main ────
for v in - none; do
  t="design.approval ${v/-/unset}"
  cfg "$v"
  thread 22 x "$SPEC"; labels 22 pipeline:dev
  nx 22
  printf '## Design\nkind: ui\n\n- a red button\n' | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"
  assert_eq "0:1:0" "$?:$(lines Design):$(lines 'Threat model')" "AC41 $t: post-design appends the section to the spec"
  done_role designer 22
  assert_eq "0:continue:0:pipeline:dev" "$RC:$(printf '%s\n' "$OUT" | sed -n 's/^next=//p'):$(matching 22 'talos:attempt stage=designer'):$(L 22)" "AC41 $t: done designer goes on and changes no label"
  assert_eq "0" "$(matching 22 'talos:design-')" "AC41 $t: and writes no gate comment"
  expect 22 "$DEVELOPER" "AC41 $t: the developer is next"
  thread 22 x "$(spec a)"$'\n\n## Threat model\n- [ ] AC2 a bad MFA code is refused (test)'; labels 22 pipeline:dev
  printf '## Design\nkind: ui\n\n- a red button\n' | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"
  assert_eq "0:2:1" "$?:$(lines Design):$(lines 'Threat model')" "AC41 $t: post-design on a spec with a design and a threat model keeps both and appends"
  printf '## Design\nkind: ui\n\n<!-- talos:design-approved sha=%s -->\n\n## More\n' "$A" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"
  assert_eq "0" "$?" "AC41 $t: and checks nothing in the section it is given"
  thread 22 x "$SPEC"; labels 22 pipeline:dev
  PF="$(bash "$TN" prompt designer --issue 22 2>"$ERR" | sed -n 's/^prompt_file=//p')"
  cp "$PF" "$SANDBOX/prompt.$v" 2>/dev/null
  assert_eq "0:0" "$(grep -c '{{' "$PF"):$(grep -c 'owner approves' "$PF")" "AC41 $t: the designer's prompt has no placeholder left and no gate text"
  assert_eq "1" "$(grep -c '^Prior stage summary: .*[^ ]$' "$PF")" "AC41 $t: and its summary line ends where main's does"
  thread 22 x "$SPEC"
  for args in "label-issue 22 --add design:approved" "label-issue 22 --remove design:approved" "comment-issue 22 <!--talos:design-->"; do
    : > "$FH/calls.log"
    TALOS_ROLE=pm bash "$VCS" $args > /dev/null 2>"$ERR"
    assert_eq "0:1" "$?:$(writes)" "AC41 $t: a stage's \`${args%% *}\` with a design label or marker goes through"
  done
done
assert_eq "" "$(diff "$SANDBOX/prompt.-" "$SANDBOX/prompt.none" 2>&1)" "AC41 the prompt is the same with the key unset and with none"

finish
