#!/usr/bin/env bash
# test-design-trust.sh -- design.approval: owner (#1660): what the design gate
# does when a read fails, and who it trusts.
#   AC60 a failed read   AC61 the login   AC67 markers   AC76 who may approve
# The label flow is tests/test-design-label.sh, the writes
# tests/test-design-writes.sh, what is read as a design
# tests/test-design-content.sh, the stage guard tests/test-design-guard.sh; the
# setup is tests/design-gate-lib.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
UNREAD="$WAIT detail=unread"
SET_TRUST="hint=set:markers.trusted_authors"
FIX_SPEC="hint=edit-spec:close-its-code-fences-and-keep-the-design-heading-outside-them"
# reauthor <n> <login>: what Talos posted on issue n shows as written by <login>
reauthor() { python3 -I -c 'import json, sys
c = json.load(open(sys.argv[1]))
for x in c:
    if "talos:design-" in x["body"] and x["user"]["login"] == "x": x["user"]["login"] = sys.argv[2]
json.dump(c, open(sys.argv[1], "w"))' "$FH/comments.$1.json" "$2"; }
# st: `design-state 22` as "state/why"; with a key, that key
st() { if [ -n "${1:-}" ]; then state 22 | field "$1"; else state 22 | python3 -I -c 'import json, sys; s = json.load(sys.stdin); print("%s/%s" % (s["state"], s["why"]))'; fi; }
# by <login> <n> <text>: how many of issue n's comments by that login hold the text
by() { python3 -I -c 'import json, sys; print(sum(c["user"]["login"] == sys.argv[2] and sys.argv[3] in c["body"] for c in json.load(open(sys.argv[1]))))' "$FH/comments.$2.json" "$1" "$3"; }
# sync [flags]: `design-sync 22`; OUT is its verdict, RC its exit, stderr in $ERR
sync() { rm -f "$FH"/count.*; : > "$FH/calls.log"; OUT="$(bash "$VCS" design-sync 22 "$@" 2>"$ERR")"; RC=$?; }

# ── AC60: a failed read makes that one issue wait, and decides nothing ───────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review design:approved
for k in issue.22 comments.22 user events.22; do
  outage "$k" 502
  case "$k" in user) why=login-failed ;; events.22) why=history-unread ;; *) why=read-failed ;; esac
  assert_eq "unreadable/$why" "$(st)" "AC60 a failed read of ${k%.22} is unreadable, never no-design"
  heal
done
outage issue.22 502 1 1   # the gate's own read of the issue fails; the router's passed
expect 22 "$UNREAD why=read-failed" "AC60 with design:approved on, a failed gate read makes the issue wait"
assert_eq "0:design:approved design:review pipeline:dev:0" "$(writes):$(L 22):$(matching 22 'talos:design-approved')" "AC60 nothing is written: the label stays and no approval is recorded"
heal
outage user 502 1 1
expect 22 "$UNREAD why=login-failed" "AC60 a failed lookup of Talos's own login makes the issue wait"
assert_eq "0:design:approved design:review pipeline:dev" "$(writes):$(L 22)" "AC60 and the owner's answer is not removed"
heal
thread 22 x "$(spec a)" x "$(review "$A")" owner "Blue."
labels 22 pipeline:dev design:review design:changes
outage comments.22 502 1 1
expect 22 "$UNREAD why=read-failed" "AC60 with design:changes on, a failed read of the comments does not dispatch the designer"
assert_eq "0" "$(writes)" "AC60 and writes nothing"
heal
python3 -I -c 'import json, sys
c = json.load(open(sys.argv[1])); c.append({"id": 9, "user": {"login": "x"}, "body": None}); json.dump(c, open(sys.argv[1], "w"))' "$FH/comments.22.json"
assert_eq "unreadable/read-failed" "$(st)" "AC60 a comment list that is not whole is unreadable"
thread 22 x "$(spec a)" x "$(review "$A")"
outage issue.22 403rl
assert_eq "unreadable/rate-limited" "$(st)" "AC60 a rate limit is unreadable"
heal
labels 22 pipeline:dev design:review design:approved
labels 23 pipeline:dev
thread 23 x "$SPEC"
cfg owner false
outage issue.22 502 1 1
expect "" "action=dispatch stage=developer issue=23" "AC60 the walk goes on to the next issue past one it could not read"
heal
labels 23
heal
# a spec whose only `## Design` line is inside a fence: unreadable on every read
thread 22 x "$SPEC"$'\n\nExample:\n\n```\n## Design\nkind: flow\n```'
use_agent_stub
run_talos --max-iterations 2
assert_eq "0:stop action=wait reason=design-review issue=22 detail=unread why=design-unreadable $FIX_SPEC" "$RC:$(printf '%s\n' "$OUT" | grep '^stop ')" "AC60 a run ends clean on that wait, which says what the owner must do: no stop reason, no block"
assert_eq "design:approved design:review pipeline:dev:" "$(L 22):$(journal)" "AC60 pipeline:blocked is not added and no stage runs"
cfg
thread 22 x "$(spec a)"
labels 22 pipeline:dev
outage comments.22 502
done_role designer 22
assert_eq "0:continue" "$RC:$(printf '%s\n' "$OUT" | sed -n 's/^next=//p')" "AC60 \`done designer\` with a failed read goes on: no block, no stop"
assert_eq "0:pipeline:dev" "$(writes):$(L 22)" "AC60 and writes nothing"
heal
expect 22 "$WAIT" "AC60 the next pass puts the design up"
assert_eq "1" "$(matching 22 'talos:design-review')" "AC60 once the read works"

# ── AC61: the login the gate trusts ──────────────────────────────────────────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review
outage user 401
assert_eq "unreadable/no-trusted-author" "$(st)" "AC61 a refused login lookup with no markers.trusted_authors is unreadable"
heal
outage user 401 1 1
expect 22 "$UNREAD why=no-trusted-author $SET_TRUST" "AC61 and the wait says why: nobody's comments can be trusted"
outage user 401
cfg owner true '[]' '"markers": {"trusted_authors": ["x"]}'
assert_eq "design/:$A" "$(st):$(st review)" "AC61 with the login in markers.trusted_authors the gate reads its comments"
heal
outage user 502
assert_eq "unreadable/login-failed" "$(st)" "AC61 a lookup that failed is unreadable even with markers.trusted_authors set"
heal
cfg
thread 22 x "$(spec a)" mallory "$(review "$A")" mallory "$(approval "$A")"
labels 22 pipeline:dev design:approved
assert_eq "false:" "$(st approved):$(st review)" "AC61 a review and an approval by another author do not count"
expect 22 "$WAIT" "AC61 so the forged approval builds nothing"
assert_eq "1:0" "$(by x 22 'talos:design-review'):$(by x 22 'talos:design-approved')" "AC61 Talos posts its own review and records no approval"
say 22 mallory "$(review "$A")"; say 22 mallory "$(approval "$A")"
labels 22 pipeline:dev design:review
expect 22 "$WAIT" "AC61 once Talos knows one comment of its own, a stranger's markers change nothing"
assert_eq "0" "$(writes)" "AC61 and cause no write"
labels 22 pipeline:dev design:review design:approved
expect 22 "$DEVELOPER" "AC61 nor do they keep the owner's answer from counting"
thread 22 x "$(spec a)" mallory "$(review "$A")" mallory "$(approval "$A")"
labels 22 pipeline:dev design:review design:approved
expect 22 "$UNREAD why=untrusted-marker $SET_TRUST" "AC61 with design:review on and only another author's gate comments, Talos cannot tell them from its own: it waits and builds nothing"
cfg owner true '[]' '"markers": {"verify_authors": false}'
thread 22 x "$(spec a)" mallory "$(review "$A")" mallory "$(approval "$A")"
labels 22 pipeline:dev
assert_eq "false:" "$(st approved):$(st review)" "AC61 markers.verify_authors: false does not make another author's markers count"
cfg owner true '[]' '"markers": {"trusted_authors": ["boss"]}'
thread 22 boss "$(spec a)"
labels 22 pipeline:dev
outage user 401
sync
assert_eq "1" "$(matching 22 'talos:design-review')" "AC61 with its own login unknown and not trusted, Talos posts one review"
assert_eq "unreadable/untrusted-marker" "$(st)" "AC61 then reads its own comment as one it cannot attribute"
sync
assert_eq "0:1" "$(writes):$(matching 22 'talos:design-review')" "AC61 and posts no second one"
heal
# The login lookup works, but Talos's comments carry another login (on Azure the
# account name against the comment's author): one review, then a wait that says so.
cfg owner true '[]' '"markers": {"verify_authors": false}'
for case in review changes; do
  thread 22 x "$(spec a)" owner "Make it blue."
  if [ "$case" = review ]; then labels 22 pipeline:dev; first="$WAIT"; else labels 22 pipeline:dev design:changes; first="$DESIGNER"; fi
  expect 22 "$first" "AC61 a gate comment under an unknown login ($case): the first pass"
  reauthor 22 bot
  N="$(comments 22)"
  expect 22 "$UNREAD why=untrusted-marker $SET_TRUST" "AC61 ($case) the next one waits and names the setting to change"
  reauthor 22 bot
  expect 22 "$UNREAD why=untrusted-marker $SET_TRUST" "AC61 ($case) and so does the one after"
  assert_eq "$N:0" "$(comments 22):$(writes)" "AC61 ($case) with nothing posted again"
done
thread 22 x "$(spec a)" bot "$(review "$A")"
labels 22 pipeline:dev design:review design:approved
cfg owner true '[]' '"markers": {"verify_authors": false, "trusted_authors": ["Bot"]}'
expect 22 "$DEVELOPER" "AC61 with that login in markers.trusted_authors, compared without case, the owner's answer counts"
thread 22 x "$(spec a)" X "$(review "$A")"
labels 22 pipeline:dev design:review design:approved
cfg
assert_eq "design/:$A" "$(st):$(st review)" "AC61 a login that differs only in letter case is Talos's own"

# ── AC67: no comment approves, and a marker counts only as a trusted comment's last line ──
for forged in "$(spec a)"$'\n\n'"<!-- talos:design-approved sha=$A -->" "<!-- talos:design-approved sha=$A -->"$'\n'"and more text" "$(approval "$A")"; do
  thread 22 x "$(spec a)" x "$(review "$A")" x "$forged"
  labels 22 pipeline:dev design:review
  expect 22 "$WAIT" "AC67 a comment by Talos's own account with an approval marker approves nothing (${forged%%$'\n'*})"
done
thread 22 x "$(spec a)" x "$(review "$A")"$'\n'"and more text"
assert_eq "" "$(st review)" "AC67 a review marker that is not the comment's last line is no review"
thread 22 x "$(spec a)" x "ok"$'\n\n'"<!-- talos:design-review sha=${A:0:40} -->"
assert_eq "" "$(st review)" "AC67 nor is one whose hash is not a whole hash"

# ── AC76: who may approve, by the issue's own label history (the gh CLI) ─────
h_case() { # <label> <answer line of `next`>
  expect 22 "$2" "AC76 gh: $1"
  assert_eq "0" "$(matching 22 'talos:design-approved')" "AC76 gh: and no approval is recorded ($1)"
}
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review; answer 22 x on design:approved
h_case "a label added by Talos's own account, as any stage has it, approves nothing" "$WAIT detail=not-approved"
assert_eq "design:review pipeline:dev:1" "$(L 22):$(matching 22 'kind=not-approved')" "AC76 gh: Talos takes it off and says once who may approve"
answer 22 mallory on design:approved
h_case "nor one by a person who is not in design.approvers" "$WAIT detail=not-approved"
assert_eq "1" "$(matching 22 'kind=not-approved')" "AC76 gh: the note is not repeated for the same design"
LABEL_APP=1 answer 22 owner on design:approved
h_case "nor one an app added in an approver's name" "$WAIT detail=not-approved"
LABEL_TYPE=Bot answer 22 owner on design:approved
h_case "nor one by a bot account" "$WAIT detail=not-approved"
answer 22 owner on design:approved; answer 22 mallory off design:approved
h_case "one an approver added and somebody took off is taken back" "$WAIT"
answer 22 owner on design:approved
expect 22 "$DEVELOPER" "AC76 gh: the approver's own label does"
answer 22 owner on design:changes; answer 22 owner off design:changes
expect 22 "$WAIT" "AC76 gh: a change request ends an approval already given, also when it is taken off again"
APPROVERS='["X"]' cfg
expect 22 "$UNREAD why=approver-is-talos hint=set:vcs.token_command" "AC76 gh: an approver who shares Talos's account cannot approve, and the wait says what to set up"
APPROVERS='[]' cfg
expect 22 "$UNREAD why=approver-unset hint=set:design.approvers" "AC76 gh: with no approver listed the issue waits and says so"
cfg
printf '%s\n' "$(spec b)" > "$FH/body.22"
thread 22
labels 22 pipeline:dev
expect 22 "$WAIT" "AC76 gh: a design in the description goes up for review"
labels 22 pipeline:dev design:review design:approved
"$STUBS_DIR/stub-clock" > "$FH/edited"
expect 22 "$WAIT" "AC76 gh: an edit of the description after the review voids the answer to it"
assert_eq "2:0" "$(matching 22 'talos:design-review'):$(matching 22 'talos:design-approved')" "AC76 gh: and it goes up again"
answer 22 owner on design:approved
expect 22 "$DEVELOPER" "AC76 gh: which the approver can approve"
outage graphql 502
expect 22 "$UNREAD why=history-unread" "AC76 gh: with the time of the last edit unreadable it waits"
heal; rm -f "$FH/body.22" "$FH/edited"

finish
