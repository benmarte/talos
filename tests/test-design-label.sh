#!/usr/bin/env bash
# test-design-label.sh -- design.approval: owner (#1660): the owner approves a
# design with a label, and Talos records the approval against the design's hash.
#   AC42 the review   AC43 no answer   AC44 the approval   AC45 bound to the hash
#   AC46-AC49 design:changes   AC50 no limit, no block   AC51 the PR is open
#   AC52 the queue   AC53 the threat stage and a refused spec   AC54 the pictures
# The failure cases are tests/test-design-trust.sh, the other providers
# tests/test-design-providers.sh; the setup is tests/design-gate-lib.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
ALL="$SANDBOX/all-calls.log"   # every call of the whole suite, for AC50
: > "$ALL"
keep() { cat "$FH/calls.log" >> "$ALL"; }
# designer_posts <word>: what the designer stage does, then `done designer`
designer_posts() { section "$1" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"; done_role designer 22; keep; }

# ── AC42: a new design is put up for the owner, once ─────────────────────────
labels 22 pipeline:dev design:approved
thread 22 x "$(spec a)"
expect 22 "$WAIT" "AC42 a design with no review waits for the owner"; keep
assert_eq "design:review pipeline:dev" "$(L 22)" "AC42 design:review goes on, and an answer given before the review comes off"
assert_eq "2" "$(grep -c -- '-X DELETE .*issues/22/labels/design%3Aapproved$' "$FH/calls.log")" "AC42 the answer label is removed before and after the review is posted"
assert_eq "3" "$(grep -c -- '-X POST .* repos/acme/widget/labels$' "$FH/calls.log")" "AC42 the three design labels are created"
assert_eq "<!-- talos:design-review sha=$A -->" "$(last_comment 22 | tail -1)" "AC42 the review comment ends in the hash of the design"
assert_contains "$(last_comment 22)" "the spec comment by \`x\` (https://github.com/acme/widget/issues/1#issuecomment-1)" "AC42 the review says which comment holds the design"
expect 22 "$WAIT" "AC42 the next pass still waits"; keep
assert_eq "0:2" "$(writes):$(comments 22)" "AC42 and writes nothing: one review per design"

# ── AC43: no answer is not an approval ───────────────────────────────────────
labels 22 pipeline:dev
expect 22 "$WAIT" "AC43 with design:review taken off and no answer the issue still waits"; keep
assert_eq "design:review pipeline:dev:2" "$(L 22):$(comments 22)" "AC43 design:review is put back, with no second comment"
thread 22 x "$(spec a)" x "$(review "$A")" y "looks good to me, approved"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC43 a comment that says approved is not an approval"; keep
assert_eq "0" "$(writes)" "AC43 and nothing is written"

# ── AC44: design:approved records the approval of this hash ──────────────────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review Design:Approved
expect 22 "$DEVELOPER" "AC44 design:approved (compared without case) on the reviewed design goes to the developer"; keep
assert_eq "<!-- talos:design-approved sha=$A -->" "$(last_comment 22 | tail -1)" "AC44 the approval is a comment bound to the hash"
assert_eq "pipeline:dev" "$(L 22)" "AC44 design:review and design:approved come off"
expect 22 "$DEVELOPER" "AC44 with the labels gone the approval comment still holds"; keep
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-approved')" "AC44 and it is written once"

# ── AC45: the approval is of one hash ────────────────────────────────────────
thread 22 x "$(spec a)" x "$(review "$A")" x "$(approval "$A")" x "$(spec b)"
labels 22 pipeline:dev
expect 22 "$WAIT" "AC45 a design that changed after its approval waits again"; keep
assert_eq "<!-- talos:design-review sha=$B -->" "$(last_comment 22 | tail -1)" "AC45 and the new design is put up"
thread 22 x "$(spec a)" x "$(review "$A")" x "$(spec b)"
labels 22 pipeline:dev design:review design:approved
expect 22 "$WAIT" "AC45 design:approved given to an older design does not approve the new one"; keep
assert_eq "design:review pipeline:dev:0" "$(L 22):$(matching 22 'talos:design-approved')" "AC45 the stale label comes off and no approval is recorded"
thread 22 x "$(spec a)" x "$(review "$A")" x "$(approval "$A")" x "$(spec b)" x "$(review "$B")" x "$(spec a)"
labels 22 pipeline:dev
expect 22 "$WAIT" "AC45 going back to a design approved before a later review needs a new approval"; keep

# ── AC46: design:changes sends the designer out with the comments ────────────
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue."
labels 22 pipeline:dev design:review design:approved design:changes
expect 22 "$DESIGNER" "AC46 design:changes with a comment dispatches the designer (it wins over design:approved)"; keep
assert_eq "<!-- talos:design-dispatch sha=$A -->" "$(last_comment 22 | tail -1)" "AC46 the hash the designer goes out on is recorded on the issue"
assert_eq "0" "$(matching 22 'talos:design-approved')" "AC46 and no approval is recorded"
PROMPT="$(bash "$TN" prompt designer --issue 22 2>"$ERR" | sed -n 's/^prompt_file=//p')"
assert_contains "$(cat "$PROMPT")" "Comment 1 of 1, by \`owner\` (not an author Talos trusts):" "AC46 the prompt names the author of each comment and whether Talos trusts them"
assert_contains "$(cat "$PROMPT")" "Make the button blue." "AC46 and carries the comment"
expect 22 "$DESIGNER" "AC46 a second pass dispatches again"; keep
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-dispatch')" "AC46 and records nothing twice"

# ── AC47: only `done designer` clears design:changes, on a new design ────────
designer_posts b
assert_eq "design:review pipeline:dev" "$(L 22)" "AC47 after a new design design:changes and design:approved come off and design:review is on"
assert_eq "<!-- talos:design-review sha=$B -->" "$(last_comment 22 | tail -1)" "AC47 and the new design is put up"
expect 22 "$WAIT" "AC47 which waits for the owner"; keep
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue." x "$(dispatched "$A")"
labels 22 pipeline:dev design:review design:changes
done_role designer 22; keep
assert_eq "0:continue:design:changes design:review pipeline:dev" "$RC:$(printf '%s\n' "$OUT" | sed -n 's/^next=//p'):$(L 22)" "AC47 a designer that changed nothing leaves design:changes on, and the run goes on"
assert_contains "$(last_comment 22)" "changed nothing" "AC47 and one comment says so"
expect 22 "$WAIT detail=unchanged" "AC47 the issue then waits, the designer is not sent again"; keep
assert_eq "0" "$(writes)" "AC47 and nothing more is written"
say 22 owner "Blue, as in #0000ff."
expect 22 "$DESIGNER" "AC47 a new comment sends the designer out again"; keep
thread 22 x "$(spec a)" owner "Make the button blue."
labels 22 pipeline:dev design:changes
expect 22 "$DESIGNER" "AC47 a change request on a design with no review yet dispatches the designer"; keep
done_role designer 22; keep
assert_eq "design:changes design:review pipeline:dev:0" "$(L 22):$(matching 22 'talos:design-review')" "AC47 and an unchanged design then keeps the request, with no review (design:review went on with the gate's first comment)"
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue." x "$(dispatched "$A")" x "$(spec b)"
labels 22 pipeline:dev design:review design:changes
expect 22 "$DESIGNER" "AC47 a new spec that \`done designer\` never saw does not clear the request: the designer goes again"; keep
assert_eq "design:changes design:review pipeline:dev" "$(L 22)" "AC47 and design:changes stays on"
# prompt_of: the designer's prompt the last pass left
prompt_of() { local p; p="$(bash "$TN" prompt designer --issue 22 2>"$ERR" | sed -n 's/^prompt_file=//p')"; cat "$p" 2>/dev/null; }
assert_contains "$(prompt_of)" "Make the button blue." "AC47 with the request it was sent out on in its prompt, though a new design was posted since"
forget
thread 22 x "$(spec a)" x "$(review "$A")" owner "Make the button blue."
labels 22 pipeline:dev design:review design:changes
nx 22; keep
section b | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"
outage comments.22 502
done_role designer 22; keep
heal
say 22 owner "And round the corners."
expect 22 "$DESIGNER" "AC47 a \`done designer\` that could not read leaves the request open: the designer goes again"; keep
P="$(prompt_of)"
assert_eq "1:1" "$(grep -c '^Make the button blue.$' <<< "$P"):$(grep -c '^And round the corners.$' <<< "$P")" "AC47 with the request it was sent out on and what was said since"
done_role designer 22; keep
assert_eq "design:review pipeline:dev:<!-- talos:design-review sha=$B -->" "$(L 22):$(last_comment 22 | tail -1)" "AC47 and when \`done designer\` can read, the new design is put up"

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
  printf 'design:changes\n' >> "$FH/labels.22"
  expect 22 "$DESIGNER" "AC50 redesign $i is dispatched when the owner asks for it"; keep
  designer_posts "r$i"
  expect 22 "$WAIT" "AC50 and design $i waits for the owner"; keep
done
assert_eq "0" "$(grep -cE 'pipeline(:|%3A)blocked' "$ALL" || true)" "AC50 no case in this file adds pipeline:blocked"
assert_eq "0:0" "$(matching 22 'talos:design-unapproved'):$(matching 22 'talos:design-blocked')" "AC50 and there is no limit comment"

# ── AC51: with the PR open the gate is off ───────────────────────────────────
printf '[{"n": 30, "issue": 22, "stage": "reviewer", "owner": false}]' > "$FH/collect-prs.json"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review design:changes
forget
expect 22 "$DEVELOPER" "AC51 a pipeline:dev issue whose PR is open goes to the developer, unapproved design or not"; keep
assert_eq "design:changes design:review pipeline:dev" "$(L 22)" "AC51 the design labels are left alone"
assert_contains "$(last_comment 22)" "design labels no longer apply" "AC51 one comment says the labels no longer apply"
assert_eq "<!-- talos:design-pr -->" "$(last_comment 22 | tail -1)" "AC51 under its own marker"
expect 22 "$DEVELOPER" "AC51 the next pass answers the same"; keep
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-pr')" "AC51 and the notice is posted once per issue"
CALLS="$(wc -l < "$FH/calls.log" | tr -d ' ')"
cfg none
nx 22
assert_eq "$(wc -l < "$FH/calls.log" | tr -d ' ')" "$CALLS" "AC51 a pass after the notice makes the calls a pass without the gate makes"
cfg
forget
expect 22 "$DEVELOPER" "AC51 another checkout answers the same"; keep
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-pr')" "AC51 and finds the notice there"
thread 22 x "$(spec a)"
labels 22 pipeline:dev
forget
expect 22 "$DEVELOPER" "AC51 without design labels the issue goes on"; keep
assert_eq "0:1" "$(writes):$(comments 22)" "AC51 and gets no notice"
labels 22
thread 22 x "$(spec a)" x "$(review "$A")"
printf 'design:changes\n' > "$FH/labels.22"
forget
nx ""; keep
assert_eq "1" "$(matching 22 'talos:design-pr')" "AC51 the untargeted pass gives the notice to an issue in review too"
rm -f "$FH/collect-prs.json"
# the real collect gives `next` those issues, and only under `owner`
collected() { bash "$TALOS_ROOT/scripts/pipeline-status-file.sh" collect 2>"$ERR" | python3 -I -c 'import json, sys; print(json.load(sys.stdin).get("design"))'; }
labels 23 pipeline:dev; labels 24 pipeline:dev Design:Review
assert_eq "[22, 24]" "$(collected)" "AC51 the state read lists the issues with a design label"
cfg none
assert_eq "None" "$(collected)" "AC51 and with \`none\` it lists none, as before the key"
cfg
rm -f "$FH/labels.23" "$FH/labels.24"

# ── AC52: a waiting design holds up nothing else ─────────────────────────────
forget
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
thread 23 x "$SPEC"
labels 23 pipeline:dev
cfg owner false
expect "" "action=dispatch stage=developer issue=23" "AC52 the walk passes the waiting issue over and dispatches the next one"; keep
labels 23
expect "" "$WAIT" "AC52 with nothing else to start the answer names the waiting issue"; keep
thread 21 x "$(spec b)" x "$(review "$B")"
labels 21 pipeline:dev design:review
expect "" "action=wait reason=design-review issue=21" "AC52 of two waiting issues the lower one is named"; keep
cfg
use_agent_stub
labels 23
run_talos --max-iterations 2; keep
assert_eq "0:stop action=wait reason=design-review issue=21" "$RC:$(printf '%s\n' "$OUT" | grep '^stop ')" "AC52 and a run ends on that one too"
labels 21
labels 23 pipeline:ready
thread 23
printf 'NEEDS_MORE_INFO: which login?\n' > "$FH/agent/message.validator"
run_talos --max-iterations 2; keep
assert_eq "agent validator issue=23" "$(journal)" "AC52 a run works the ready issue while the design waits"
labels 23
run_talos --max-iterations 2; keep
assert_eq "0:stop action=wait reason=design-review issue=22" "$RC:$(printf '%s\n' "$OUT" | grep '^stop ')" "AC52 with only the design wait left the run ends clean"
# another issue's draft PR is ready for its next step: the in-flight walk meets
# the design wait after the draft wait, and the draft step is still done
printf '[{"n": 30, "issue": 24, "stage": "ready"}]' > "$FH/collect-prs.json"
run_talos --max-iterations 1
assert_eq_ctx "1" "$(grep -c '^agent qa issue=24$' "$FH/agent/journal")" "AC52 a design wait does not replace another PR's draft wait: the run does the draft step" "$OUT$(cat "$ERR")"
# the PR waits that name no PR survive the walk too
for st in ci blocked; do
  printf '[{"n": 30, "issue": 24, "stage": "%s"}]' "$st" > "$FH/collect-prs.json"
  run_talos --max-iterations 1
  assert_eq_ctx "stop action=wait reason=$st" "$(printf '%s\n' "$OUT" | grep '^stop ')" "AC52 nor another PR's $st wait" "$OUT$(cat "$ERR")"
done
rm -f "$FH/collect-prs.json"
labels 23

# ── AC53: the threat stage, and a spec the check refuses ─────────────────────
cfg owner true '["login"]'
thread 22 x "$(spec a)" x "$(review "$A")" x "$(approval "$A")"
labels 22 pipeline:dev
expect 22 "action=dispatch stage=threat issue=22" "AC53 an approved design in a risk area goes to the threat stage"; keep
printf '## Threat model\n- a bad code is refused\n' | bash "$VCS" post-threat-model 22 --body-file - > /dev/null 2>>"$ERR"
expect 22 "$DEVELOPER" "AC53 the spec the threat stage posts again keeps the approval"; keep
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC53 an unapproved design does not reach the threat stage"; keep
thread 22 x "$(spec a)"$'\n\n## Threat model\n- old' x "$(review "$A")" owner "Blue."
labels 22 pipeline:dev design:review design:changes
nx 22; keep
section b | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"
assert_eq "1:0" "$(last_comment 22 | grep -c '^## Design$'):$(last_comment 22 | grep -c '^## Threat model$')" "AC53 a new design replaces the old one and the threat model written for it"
cfg
thread 22 x "$SPEC"
labels 22 pipeline:dev
printf '**PM spec:** login\n\nno criteria here\n\n%s\n' "$(section a)" | bash "$VCS" comment-issue 22 --body-file - > /dev/null 2>>"$ERR"
done_role designer 22; keep
assert_contains "$OUT" "spec_check=" "AC53 a designer's spec the check refuses goes back to the PM"
assert_eq "0" "$(matching 22 'talos:design-review')" "AC53 and is not shown to the owner"

# ── AC54: the hash covers the pictures ───────────────────────────────────────
thread 22 x "$(spec a)"
labels 22 pipeline:dev
mkdir -p "$SANDBOX/.talos/design"
printf 'one' > "$SANDBOX/.talos/design/mock.png"
OUT="$(cd "$SANDBOX" && TALOS_ROLE=designer bash "$VCS" attach-design 22 .talos/design/mock.png 2>"$ERR")"
D1="$(printf '%s\n' "$OUT" | sed -n 's/^Design files: sha256://p')"
assert_eq "64" "${#D1}" "AC54 attach-design, run by the designer stage, prints the digest of the files"
assert_contains "$(last_comment 22)" "Design files: sha256:$D1" "AC54 and the picture comment carries it"
assert_eq "$(sha a "$D1")" "$(state 22 | field hash)" "AC54 the design's hash covers the text and that digest"
section a | TALOS_ROLE=designer bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"
assert_eq "Design files: sha256:$D1" "$(last_comment 22 | tail -1)" "AC54 the section post-design posts carries the digest"
thread 22 x "$(spec a)" x "$(sed -n '1,$p' <<< "### Design for #22"$'\n\n'"![mock.png](https://x/mock.png)"$'\n\n'"Design files: sha256:$D1"$'\n\n'"<!-- talos:design -->")" x "$(review "$(sha a "$D1")")" x "$(approval "$(sha a "$D1")")"
expect 22 "$DEVELOPER" "AC54 a design approved with its pictures is built"; keep
printf 'two' > "$SANDBOX/.talos/design/mock.png"
(cd "$SANDBOX" && TALOS_ROLE=designer bash "$VCS" attach-design 22 .talos/design/mock.png > /dev/null 2>>"$ERR")
expect 22 "$WAIT" "AC54 new pictures under the same text need a new approval"; keep
assert_contains "$(last_comment 22)" "with the files attached to it" "AC54 and the new review says the files are part of it"
cfg none
OUT="$(cd "$SANDBOX" && bash "$VCS" attach-design 22 .talos/design/mock.png 2>"$ERR")"
assert_not_contains "$OUT" "Design files:" "AC54 without the gate attach-design prints no digest"
cfg

finish
