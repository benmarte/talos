#!/usr/bin/env bash
# test-design-label.sh -- design.approval: owner (#1660): the owner approves a
# design with a label, and Talos builds it once the provider's label history shows
# that the owner added the label after the design was put up.
#   AC42 the review   AC43 no answer   AC44 the approval   AC45 bound to the hash
#   AC46-AC47 design:changes
# The rest of the flow is tests/test-design-flow.sh, who may approve and the
# failure cases tests/test-design-trust.sh, the other providers
# tests/test-design-providers.sh; the setup is tests/design-gate-lib.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
# designer_posts <word>: what the designer stage does, then `done designer`
designer_posts() { section "$1" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"; done_role designer 22; }

# ── AC42: a new design is put up for the owner, once ─────────────────────────
labels 22 pipeline:dev design:approved
thread 22 x "$(spec a)"
expect 22 "$WAIT" "AC42 a design with no review waits for the owner"
assert_eq "design:review pipeline:dev" "$(L 22)" "AC42 design:review goes on, and an answer given before the review comes off"
assert_eq "1" "$(grep -c -- '-X DELETE .*issues/22/labels/design%3Aapproved$' "$FH/calls.log")" "AC42 the answer label is removed once, before the review is posted"
assert_eq "3" "$(grep -c -- '-X POST .* repos/acme/widget/labels$' "$FH/calls.log")" "AC42 the three design labels are created"
assert_eq "<!-- talos:design-review sha=$A -->" "$(last_comment 22 | tail -1)" "AC42 the review comment ends in the hash of the design"
assert_contains "$(last_comment 22)" "the spec comment by \`x\` (https://github.com/acme/widget/issues/1#issuecomment-1)" "AC42 the review says which comment holds the design"
expect 22 "$WAIT" "AC42 the next pass still waits"
assert_eq "0:2" "$(writes):$(comments 22)" "AC42 and writes nothing: one review per design"

# ── AC43: no answer is not an approval ───────────────────────────────────────
labels 22 pipeline:dev
expect 22 "$WAIT" "AC43 with design:review taken off and no answer the issue still waits"
assert_eq "design:review pipeline:dev:2" "$(L 22):$(comments 22)" "AC43 design:review is put back, with no second comment"
thread 22 x "$(spec a)" x "$(review "$A")" y "looks good to me, approved"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC43 a comment that says approved is not an approval"
assert_eq "0" "$(writes)" "AC43 and nothing is written"

# ── AC44: design:approved records the approval of this hash ──────────────────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review Design:Approved
expect 22 "$DEVELOPER" "AC44 design:approved (compared without case) on the reviewed design goes to the developer"
assert_eq "<!-- talos:design-approved sha=$A -->" "$(last_comment 22 | tail -1)" "AC44 a comment bound to the hash says so"
assert_eq "pipeline:dev" "$(L 22)" "AC44 design:review and design:approved come off"
expect 22 "$DEVELOPER" "AC44 with the labels gone the approval still holds"
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-approved')" "AC44 and it is written once"

# ── AC45: the approval is of one hash ────────────────────────────────────────
thread 22 x "$(spec a)" x "$(review "$A")"
approved 22; say 22 x "$(approval "$A")"
labels 22 pipeline:dev
expect 22 "$DEVELOPER" "AC45 the approved design is built"
say 22 x "$(spec b)"
expect 22 "$WAIT" "AC45 a design that changed after its approval waits again"
assert_eq "<!-- talos:design-review sha=$B -->" "$(last_comment 22 | tail -1)" "AC45 and the new design is put up"
thread 22 x "$(spec a)" x "$(review "$A")" x "$(spec b)"
labels 22 pipeline:dev design:review design:approved
expect 22 "$WAIT" "AC45 design:approved given to an older design does not approve the new one"
assert_eq "design:review pipeline:dev:0" "$(L 22):$(matching 22 'talos:design-approved')" "AC45 the stale label comes off and no approval is recorded"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev; approved 22
say 22 x "$(approval "$A")"; say 22 x "$(spec b)"; say 22 x "$(review "$B")"; say 22 x "$(spec a)"
expect 22 "$WAIT" "AC45 going back to a design approved before a later review needs a new approval"

# ── AC46: design:changes sends the designer out with the comments ────────────
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue."
labels 22 pipeline:dev design:review design:approved design:changes
expect 22 "$DESIGNER" "AC46 design:changes with a comment dispatches the designer (it wins over design:approved)"
assert_eq "<!-- talos:design-dispatch sha=$A -->" "$(last_comment 22 | tail -1)" "AC46 the hash the designer goes out on is recorded on the issue"
assert_eq "0" "$(matching 22 'talos:design-approved')" "AC46 and no approval is recorded"
PROMPT="$(bash "$TN" prompt designer --issue 22 2>"$ERR" | sed -n 's/^prompt_file=//p')"
assert_contains "$(cat "$PROMPT")" "Comment 1 of 1, by \`owner\` (an author Talos trusts):" "AC46 the prompt names the author of each comment and whether Talos trusts them"
assert_contains "$(cat "$PROMPT")" "Make the button blue." "AC46 and carries the comment"
expect 22 "$DESIGNER" "AC46 a second pass dispatches again"
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-dispatch')" "AC46 and records nothing twice"

# ── AC47: only `done designer` clears design:changes, on a new design ────────
designer_posts b
assert_eq "design:review pipeline:dev" "$(L 22)" "AC47 after a new design design:changes and design:approved come off and design:review is on"
assert_eq "<!-- talos:design-review sha=$B -->" "$(last_comment 22 | tail -1)" "AC47 and the new design is put up"
expect 22 "$WAIT" "AC47 which waits for the owner"
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue." x "$(dispatched "$A")"
labels 22 pipeline:dev design:review design:changes
done_role designer 22
assert_eq "0:continue:design:changes design:review pipeline:dev" "$RC:$(printf '%s\n' "$OUT" | sed -n 's/^next=//p'):$(L 22)" "AC47 a designer that changed nothing leaves design:changes on, and the run goes on"
assert_contains "$(last_comment 22)" "changed nothing" "AC47 and one comment says so"
expect 22 "$WAIT detail=unchanged" "AC47 the issue then waits, the designer is not sent again"
assert_eq "0" "$(writes)" "AC47 and nothing more is written"
say 22 owner "Blue, as in #0000ff."
expect 22 "$DESIGNER" "AC47 a new comment sends the designer out again"
thread 22 x "$(spec a)" owner "Make the button blue."
labels 22 pipeline:dev design:changes
expect 22 "$DESIGNER" "AC47 a change request on a design with no review yet dispatches the designer"
done_role designer 22
assert_eq "design:changes design:review pipeline:dev:0" "$(L 22):$(matching 22 'talos:design-review')" "AC47 and an unchanged design then keeps the request, with no review (design:review went on with the gate's first comment)"
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue." x "$(dispatched "$A")" x "$(spec b)"
labels 22 pipeline:dev design:review design:changes
expect 22 "$DESIGNER" "AC47 a new spec that \`done designer\` never saw does not clear the request: the designer goes again"
assert_eq "design:changes design:review pipeline:dev" "$(L 22)" "AC47 and design:changes stays on"
# prompt_of: the designer's prompt the last pass left
prompt_of() { local p; p="$(bash "$TN" prompt designer --issue 22 2>"$ERR" | sed -n 's/^prompt_file=//p')"; cat "$p" 2>/dev/null; }
assert_contains "$(prompt_of)" "Make the button blue." "AC47 with the request it was sent out on in its prompt, though a new design was posted since"
forget
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue."
labels 22 pipeline:dev design:review design:changes
nx 22
section b | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"
outage comments.22 502
done_role designer 22
heal
say 22 owner "And round the corners."
expect 22 "$DESIGNER" "AC47 a \`done designer\` that could not read leaves the request open: the designer goes again"
P="$(prompt_of)"
assert_eq "1:1" "$(grep -c '^Make the button blue.$' <<< "$P"):$(grep -c '^And round the corners.$' <<< "$P")" "AC47 with the request it was sent out on and what was said since"
done_role designer 22
assert_eq "design:review pipeline:dev:<!-- talos:design-review sha=$B -->" "$(L 22):$(last_comment 22 | tail -1)" "AC47 and when \`done designer\` can read, the new design is put up"

finish
