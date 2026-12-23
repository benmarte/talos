#!/usr/bin/env bash
# test-design-guard.sh -- design.approval: owner (#1660): what a stage may not
# write, the config and the cost.
#   AC66 stages cannot write the gate   AC69 the config   AC70 the cost
# The setup is tests/design-gate-lib.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
F='```'
# st: `design-state 22` as "state/why"; with a key, that key
st() { if [ -n "${1:-}" ]; then state 22 | field "$1"; else state 22 | python3 -I -c 'import json, sys; s = json.load(sys.stdin); print("%s/%s" % (s["state"], s["why"]))'; fi; }

# ── AC66: a stage cannot write the gate's state ──────────────────────────────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
stage() { : > "$FH/calls.log"; OUT="$(TALOS_ROLE=developer bash "$VCS" "$@" 2>&1)"; RC=$?; }
for l in design:approved Design:Changes design:review; do
  stage label-issue 22 --add "$l"
  assert_eq "1:0" "$RC:$(writes)" "AC66 inside a stage label-issue --add $l is refused before any call"
done
stage label-issue 22 --remove design:review
assert_eq "1:0" "$RC:$(writes)" "AC66 so is removing one"
stage label-pr 22 --add design:approved
assert_eq "1:0" "$RC:$(writes)" "AC66 and label-pr, which reaches an issue's labels too"
stage label-issue 22 --add pipeline:review
assert_eq "0:pipeline:dev design:review pipeline:review" "$RC:$(paste -sd' ' "$FH/labels.22")" "AC66 any other label still goes on"
i=0
for body in "ok"$'\n\n'"<!-- talos:design-approved sha=$A -->" "x <!--talos:design-review sha=$A --> y" "&lt;!-- talos:design-approved sha=$A --&gt;" "<!-- talos:design -->"; do
  i=$((i + 1))
  for verb in comment-issue comment-pr close-issue approve-pr mark-needs-owner; do
    stage "$verb" 22 "$body"
    assert_eq "1:0" "$RC:$(writes)" "AC66 inside a stage $verb with a design marker is refused (shape $i: last line, mid-line, entity-escaped, the picture marker)"
  done
done
printf 'ok\n\n<!-- talos:design-approved sha=%s -->\n' "$A" > "$SANDBOX/m.txt"
stage comment-issue 22 --body-file "$SANDBOX/m.txt"
assert_eq "1:0" "$RC:$(writes)" "AC66 a marker in a --body-file is refused"
: > "$FH/calls.log"
OUT="$(TALOS_ROLE=developer bash "$VCS" comment-issue 22 --body-file - < "$SANDBOX/m.txt" 2>&1)"
assert_eq "1:0" "$?:$(writes)" "AC66 and one on stdin"
stage comment-issue 22 "<!-<b></b>- talos:design-approved sha=$A -->"
assert_eq "1:0" "$RC:$(writes)" "AC66 and one that only reads as a marker once its tags are taken out"
stage upsert-pr-comment 22 --marker qa-evidence --body-file "$SANDBOX/m.txt"
assert_eq "1:0" "$RC:$(writes)" "AC66 upsert-pr-comment refuses a body with a design marker"
printf 'ok\n' > "$SANDBOX/b.txt"
stage upsert-pr-comment 22 --marker design --body-file "$SANDBOX/b.txt"
assert_eq "1:0" "$RC:$(writes)" "AC66 upsert-pr-comment cannot write the talos:design comment"
stage comment-issue 22 "A plain comment about design:approved."
assert_eq "0:1" "$RC:$(writes)" "AC66 a comment without a marker is posted"
stage design-sync 22
assert_eq "1:0" "$RC:$(writes)" "AC66 design-sync is refused inside a stage"
stage design-labels
assert_eq "1:0" "$RC:$(writes)" "AC66 and so is design-labels"
stage label-issue 22 --add ui-design:reviewed
assert_eq "0:1" "$RC:$(writes)" "AC66 a label that only contains a design label's name goes on"
cfg "" ; stage label-issue 22 --add design:approved
assert_eq "1:0" "$RC:$(writes)" "AC66 a design.approval value that is no word keeps the guard on"
cfg
OUT="$(PIPELINE_CONFIG="$SANDBOX/not-there.json" TALOS_ROLE=developer bash "$VCS" label-issue 22 --add design:approved 2>&1)"
assert_eq "2" "$?" "AC66 and with a config that is not there the call is refused altogether"
OUT="$(bash "$VCS" label-issue 22 --add design:approved 2>&1)"
assert_eq "0" "$?" "AC66 outside a stage the same label call works: a person's script may answer"
post() { : > "$FH/calls.log"; OUT="$(printf '%s' "$1" | TALOS_ROLE=designer bash "$VCS" post-design 22 --body-file - 2>&1)"; RC=$?; }
post $'## Design\nkind: ui\n\n<!-- talos:design-approved sha='"$A"' -->'
assert_eq "1:0" "$RC:$(writes)" "AC66 post-design refuses a section with a marker line"
post $'## Design\nkind: ui\n\n## Extra\nmore'
assert_eq "1:0" "$RC:$(writes)" "AC66 a second level-2 heading"
post $'## Design\nkind: ui\n\n'"$F"$'mermaid\nflowchart LR'
assert_eq "1:0" "$RC:$(writes)" "AC66 and a fence that is never closed"
post $'## Design\nkind: ui\n\n### Notes\n- fine\n\n'"$F"$'\n## in a fence\n'"$F"
assert_eq "0:1" "$RC:$(writes)" "AC66 a section with deeper headings and closed fences is posted"
# with no PM spec comment the designer posts the spec and its section itself
for bad in $'## Extra\nmore' "$F"$'mermaid\nflowchart LR'; do
  thread 22
  OUT="$(printf '%s\n\n%s\n' "$(spec a)" "$bad" | TALOS_ROLE=designer bash "$VCS" comment-issue 22 --body-file - 2>&1)"
  assert_eq "1:0" "$?:$(comments 22)" "AC66 a designer's whole spec is held to the same rules (${bad%%$'\n'*})"
done
OUT="$(printf '%s\n\n%s\n## Design\n%s\n' "$SPEC" "$F" "$F" | TALOS_ROLE=designer bash "$VCS" comment-issue 22 --body-file - 2>&1)"
assert_contains "$OUT" "inside a code fence" "AC66 a spec whose only \`## Design\` line is fenced is refused for that, not for a second heading"
OUT="$(spec a | TALOS_ROLE=designer bash "$VCS" comment-issue 22 --body-file - 2>&1)"
assert_eq "0:$A" "$?:$(st hash)" "AC66 and a good one is posted"

# ── AC69: the config ─────────────────────────────────────────────────────────
for v in "" Owner yes; do
  cfg "$v"
  nx 22
  assert_eq "1:stop reason=config-invalid detail=invalid-value:design.approval" "$RC:$OUT" "AC69 design.approval \"$v\" stops: it never reads as none"
done
cfg -
mkdir -p "$HOME/.talos"
printf '{"design": {"approval": "owner", "approvers": ["owner"]}}' > "$HOME/.talos/talos.pipeline.json"
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC69 the key set in the user file turns the gate on"
printf '{"design": {"approval": "always"}}' > "$HOME/.talos/talos.pipeline.json"
nx 22
assert_eq "1:stop reason=config-invalid detail=invalid-value:design.approval" "$RC:$OUT" "AC69 and a bad value there stops too"
rm -f "$HOME/.talos/talos.pipeline.json"
PROVIDER_UNDER_TEST=file cfg owner
nx 22
assert_eq "1:stop reason=config-invalid detail=unsupported-provider:design.approval" "$RC:$OUT" "AC69 owner on the file provider, which has no comments or labels, stops with a reason"
cfg
mv "$GS/pipeline-design.py" "$SANDBOX/away.py"
nx 22
assert_eq "1:stop reason=scripts-missing" "$RC:$OUT" "AC69 an install without the gate's own script stops, it does not go on without the gate"
mv "$SANDBOX/away.py" "$GS/pipeline-design.py"

# ── AC70: what a waiting issue costs ─────────────────────────────────────────
rm -f "$FH/events.22.json"   # the cases above filled more than one page
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC70 a design that waits for its answer"
# `next` itself reads the login, the issue and its comments once each; the gate
# adds one snapshot: one more of each and the label history, and nothing else.
assert_eq "0:7:1:2:2:2" "$(writes):$(reads):$(grep -c '/issues/22/events' "$FH/calls.log"):$(grep -c ' user$' "$FH/calls.log"):$(grep -c '/issues/22$' "$FH/calls.log"):$(grep -c '/issues/22/comments' "$FH/calls.log")" "AC70 costs a pass no write and four reads: the label history, the login, the issue and its comments"

finish
