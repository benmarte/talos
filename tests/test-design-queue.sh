#!/usr/bin/env bash
# test-design-queue.sh -- design.approval: owner (#1660): the design gate beside
# the rest of the pipeline.
#   AC51 the PR is open   AC52 the queue   AC53 the threat stage and a refused spec
#   AC54 the pictures   AC77 the declared stage flow
# The setup is tests/design-gate-lib.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
export STUB_PR_HEAD_SHA=0123456789abcdef0123456789abcdef01234567

# ── AC51: with the PR open the gate is off ───────────────────────────────────
printf '[{"n": 30, "issue": 22, "stage": "reviewer", "owner": false}]' > "$FH/collect-prs.json"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review design:changes
forget
expect 22 "$DEVELOPER" "AC51 a pipeline:dev issue whose PR is open goes to the developer, unapproved design or not"
assert_eq "design:changes design:review pipeline:dev" "$(L 22)" "AC51 the design labels are left alone"
assert_contains "$(last_comment 22)" "design labels no longer apply" "AC51 one comment says the labels no longer apply"
assert_eq "<!-- talos:design-pr -->" "$(last_comment 22 | tail -1)" "AC51 under its own marker"
expect 22 "$DEVELOPER" "AC51 the next pass answers the same"
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-pr')" "AC51 and the notice is posted once per issue"
CALLS="$(wc -l < "$FH/calls.log" | tr -d ' ')"
cfg none
nx 22
assert_eq "$(wc -l < "$FH/calls.log" | tr -d ' ')" "$CALLS" "AC51 a pass after the notice makes the calls a pass without the gate makes"
cfg
forget
expect 22 "$DEVELOPER" "AC51 another checkout answers the same"
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-pr')" "AC51 and finds the notice there"
thread 22 x "$(spec a)"
labels 22 pipeline:dev
forget
expect 22 "$DEVELOPER" "AC51 without design labels the issue goes on"
assert_eq "0:1" "$(writes):$(comments 22)" "AC51 and gets no notice"
labels 22
thread 22 x "$(spec a)" x "$(review "$A")"
answer 22 owner on design:changes
forget
nx ""
assert_eq "1" "$(matching 22 'talos:design-pr')" "AC51 the untargeted pass gives the notice to an issue in review too"
rm -f "$FH/collect-prs.json"
# the real collect gives `next` those issues, and only under `owner`
collected() { bash "$TALOS_ROOT/scripts/pipeline-status-file.sh" collect 2>"$ERR" | python3 -I -c 'import json, sys; print(json.load(sys.stdin).get("design"))'; }
labels 23 pipeline:review; labels 24 pipeline:review Design:Review; labels 25 pipeline:dev design:review
python3 -I -c 'import json
print(json.dumps([{"number": 10 + n, "title": "t", "state": "OPEN", "isDraft": True, "headRefName": "feat/issue-%d-x" % n, "labels": [], "body": "Closes #%d" % n,
                   "author": {"login": "x"}, "assignees": [], "headRefOid": "%040x" % n} for n in (22, 23, 24)]))' > "$FH/prs.json"
assert_eq "[22, 24]" "$(collected)" "AC51 the state read lists the issues in review that carry a design label"
cfg none
assert_eq "None" "$(collected)" "AC51 and with \`none\` it lists none, as before the key"
cfg
rm -f "$FH/labels.23" "$FH/labels.24" "$FH/labels.25" "$FH/prs.json"

# ── AC52: a waiting design holds up nothing else ─────────────────────────────
forget
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
thread 23 x "$SPEC"
labels 23 pipeline:dev
cfg owner false
expect "" "action=dispatch stage=developer issue=23" "AC52 the walk passes the waiting issue over and dispatches the next one"
labels 23
expect "" "$WAIT" "AC52 with nothing else to start the answer names the waiting issue"
thread 21 x "$(spec b)" x "$(review "$B")"
labels 21 pipeline:dev design:review
expect "" "action=wait reason=design-review issue=21" "AC52 of two waiting issues the lower one is named"
cfg
use_agent_stub
labels 23
run_talos --max-iterations 2
assert_eq "0:stop action=wait reason=design-review issue=21" "$RC:$(printf '%s\n' "$OUT" | grep '^stop ')" "AC52 and a run ends on that one too"
labels 21
labels 23 pipeline:ready
thread 23
printf 'NEEDS_MORE_INFO: which login?\n' > "$FH/agent/message.validator"
run_talos --max-iterations 2
assert_eq "agent validator issue=23" "$(journal)" "AC52 a run works the ready issue while the design waits"
labels 23
run_talos --max-iterations 2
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

# ── AC77: the declared stage flow, targeted and untargeted alike ─────────────
# flow <pipeline members JSON>: the config with that `pipeline` object
flow() { cfg owner true "[\"login\"], $1"; }
both() { expect 22 "$1" "AC77 $2 (next --issue)"; expect "" "$1" "AC77 $2 (next)"; }
rm -f "$FH"/labels.*
ORDER='"stages": ["validator", "pm", "threat", "designer", "developer", "qa"]'
NO_DESIGNER='"stages": ["validator", "pm", "threat", "developer", "qa"]'
UI_ONLY='"stage_when": {"designer": ["labels:ui"]}'
flow "$ORDER"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
both "$WAIT" "a flow that declares the threat stage first does not run it on an unapproved design"
labels 22 pipeline:dev design:review design:changes; say 22 owner "Blue."
both "$DESIGNER" "nor on one with changes requested: the designer goes first"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev; approved 22; say 22 x "$(approval "$A")"
both "action=dispatch stage=threat issue=22" "an approved one goes on in the declared order"
thread 22 x "$SPEC"; labels 22 pipeline:dev
both "$DESIGNER" "a spec with no design is designed before its threat model"
for f in "$NO_DESIGNER" "$UI_ONLY"; do
  flow "$f"
  thread 22 x "$SPEC"; labels 22 pipeline:dev
  both "action=dispatch stage=threat issue=22" "where the flow leaves the designer out (${f%%:*}) a spec with no design goes on"
  thread 22 x "$(spec a)" x "$(review "$A")" owner "Blue."
  labels 22 pipeline:dev design:review
  both "$WAIT" "but a design still needs its approval (${f%%:*})"
  labels 22 pipeline:dev design:review design:changes; say 22 owner "Blue."
  both "$WAIT detail=designer-off" "and a change request says the designer is off (${f%%:*})"
done
labels 22 pipeline:dev design:review design:changes ui; say 22 owner "Blue."
both "$DESIGNER" "with the stage's condition met the designer is sent out"
cfg

# ── AC53: the threat stage, and a spec the check refuses ─────────────────────
cfg owner true '["login"]'
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev; approved 22; say 22 x "$(approval "$A")"
expect 22 "action=dispatch stage=threat issue=22" "AC53 an approved design in a risk area goes to the threat stage"
printf '## Threat model\n- a bad code is refused\n' | bash "$VCS" post-threat-model 22 --body-file - > /dev/null 2>>"$ERR"
expect 22 "$DEVELOPER" "AC53 the spec the threat stage posts again keeps the approval"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC53 an unapproved design does not reach the threat stage"
thread 22 x "$(spec a)"$'\n\n## Threat model\n- old' x "$(review "$A")" owner "Blue."
labels 22 pipeline:dev design:review design:changes
nx 22
section b | bash "$VCS" post-design 22 --body-file - > /dev/null 2>>"$ERR"
assert_eq "1:0" "$(last_comment 22 | grep -c '^## Design$'):$(last_comment 22 | grep -c '^## Threat model$')" "AC53 a new design replaces the old one and the threat model written for it"
cfg
thread 22 x "$SPEC"
labels 22 pipeline:dev
printf '**PM spec:** login\n\nno criteria here\n\n%s\n' "$(section a)" | bash "$VCS" comment-issue 22 --body-file - > /dev/null 2>>"$ERR"
done_role designer 22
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
thread 22 x "$(spec a)" x "$(sed -n '1,$p' <<< "### Design for #22"$'\n\n'"![mock.png](https://x/mock.png)"$'\n\n'"Design files: sha256:$D1"$'\n\n'"<!-- talos:design -->")" x "$(review "$(sha a "$D1")")"
approved 22; say 22 x "$(approval "$(sha a "$D1")")"
expect 22 "$DEVELOPER" "AC54 a design approved with its pictures is built"
printf 'two' > "$SANDBOX/.talos/design/mock.png"
(cd "$SANDBOX" && TALOS_ROLE=designer bash "$VCS" attach-design 22 .talos/design/mock.png > /dev/null 2>>"$ERR")
expect 22 "$WAIT" "AC54 new pictures under the same text need a new approval"
assert_contains "$(last_comment 22)" "with the files attached to it" "AC54 and the new review says the files are part of it"
cfg none
OUT="$(cd "$SANDBOX" && bash "$VCS" attach-design 22 .talos/design/mock.png 2>"$ERR")"
assert_not_contains "$OUT" "Design files:" "AC54 without the gate attach-design prints no digest"
cfg

finish
