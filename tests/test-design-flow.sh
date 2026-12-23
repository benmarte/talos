#!/usr/bin/env bash
# test-design-flow.sh -- design.approval: owner (#1660), the second half of
# tests/test-design-label.sh, split so that a verify shard can carry each:
#   AC48-AC49 design:changes with nothing to do   AC50 no limit, no block
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
ALL="$SANDBOX/all-calls.log"   # every call of this file, for AC50
: > "$ALL"
keep() { cat "$FH/calls.log" >> "$ALL"; }
# designer_posts <word>: what the designer stage does, then `done designer`
designer_posts() { section "$1" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"; done_role designer 22; keep; }

# ── AC48: design:changes with no comment asks what to change ─────────────────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review design:changes
expect 22 "$WAIT detail=no-feedback" "AC48 design:changes with no comment does not dispatch the designer"; keep
assert_contains "$(last_comment 22)" "no comment says what to change" "AC48 one comment asks"
expect 22 "$WAIT detail=no-feedback" "AC48 the next pass waits"; keep
assert_eq "0:1" "$(writes):$(matching 22 'kind=ask')" "AC48 and asks once per design"
say 22 owner "Use the blue from the brand page."
expect 22 "$DESIGNER" "AC48 the owner's comment starts the designer"; keep

# ── AC49: the designer is off ────────────────────────────────────────────────
cfg owner false
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue."
labels 22 pipeline:dev design:review design:changes
expect 22 "$WAIT detail=designer-off" "AC49 design:changes with the designer off waits"; keep
assert_contains "$(last_comment 22)" "the designer stage is off" "AC49 one comment says why"
expect 22 "$WAIT detail=designer-off" "AC49 the next pass waits"; keep
assert_eq "0:1" "$(writes):$(matching 22 'kind=designer-off')" "AC49 and says it once per design"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC49 with the designer off a design still needs its approval"; keep
thread 22 x "$SPEC" owner "Where is the design?"
labels 22 pipeline:dev design:review design:changes
expect 22 "$WAIT detail=designer-off" "AC49 design:changes on a spec that has no design waits too, the designer being off"; keep
assert_eq "<!-- talos:design-note kind=designer-off sha=none -->" "$(last_comment 22 | tail -1)" "AC49 with the same comment"
cfg
expect 22 "$DESIGNER" "AC49 and with the designer on it is sent out"; keep
assert_eq "<!-- talos:design-dispatch sha=none -->" "$(last_comment 22 | tail -1)" "AC49 recorded as going out on no design"
designer_posts a
assert_eq "design:review pipeline:dev:<!-- talos:design-review sha=$A -->" "$(L 22):$(last_comment 22 | tail -1)" "AC49 the design it then posts is put up and design:changes comes off"
cfg owner false
thread 22 x "$SPEC"
labels 22 pipeline:dev
expect 22 "$DEVELOPER" "AC49 and a spec with no design goes to the developer, as without the gate"; keep
cfg
expect 22 "$DESIGNER" "AC49 with the designer on a spec with no design goes to the designer first"; keep
assert_eq "0" "$(writes)" "AC49 with nothing written: no design, nothing to review"
done_role designer 22; keep
nx 22; keep
assert_eq "1:stop reason=design-unresolved issue=22" "$RC:$OUT" "AC49 and a designer that leaves no design stops the issue, as without the gate"

# ── AC50: no redesign limit, and the gate never blocks ───────────────────────
thread 22 x "$(spec r0)"
labels 22 pipeline:dev
nx 22; keep
for i in 1 2 3 4 5 6; do
  say 22 owner "Round $i: change it."
  answer 22 owner on design:changes
  expect 22 "$DESIGNER" "AC50 redesign $i is dispatched when the owner asks for it"; keep
  designer_posts "r$i"
  expect 22 "$WAIT" "AC50 and design $i waits for the owner"; keep
done
assert_eq "0" "$(grep -cE 'pipeline(:|%3A)blocked' "$ALL" || true)" "AC50 no case in this file adds pipeline:blocked"
assert_eq "0:0" "$(matching 22 'talos:design-unapproved'):$(matching 22 'talos:design-blocked')" "AC50 and there is no limit comment"

finish
