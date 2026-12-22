#!/usr/bin/env bash
# test-design-writes.sh -- design.approval: owner (#1660): the gate's writes.
#   AC62 a failed write   AC68 the lease and the second read
# The setup is tests/design-gate-lib.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
cfg
A="$(sha a)"; B="$(sha b)"
UNREAD="$WAIT detail=unread"
# sync [flags]: `design-sync 22`; OUT is its verdict, RC its exit, stderr in $ERR
sync() { rm -f "$FH"/count.*; : > "$FH/calls.log"; OUT="$(bash "$VCS" design-sync 22 "$@" 2>"$ERR")"; RC=$?; }

# ── AC62: a failed write changes nothing else and is tried again ─────────────
thread 22 x "$(spec a)"
labels 22 pipeline:dev
outage label-add.22 502
sync
assert_eq "1:verdict=wait detail=write-failed:1" "$RC:$OUT:$(comments 22)" "AC62 when design:review cannot be added no review is posted"
assert_contains "$(cat "$ERR")" "design-sync: a write (labels) on #22 failed" "AC62 and stderr says a write failed"
heal
outage labels-create 403; outage labels-read 404
sync
assert_eq "1:verdict=wait detail=write-failed:1:pipeline:dev" "$RC:$OUT:$(comments 22):$(L 22)" "AC62 when the design labels are missing and cannot be created nothing else is written"
heal
outage labels-create 403
outage post-comment.22 502
sync
assert_eq "1:verdict=wait detail=write-failed:1:design:review pipeline:dev" "$RC:$OUT:$(comments 22):$(L 22)" "AC62 labels that exist but cannot be created by this token are used; a review that cannot be posted is exit 1 and a wait"
heal
expect 22 "$WAIT" "AC62 the issue keeps waiting"
assert_eq "1:design:review pipeline:dev" "$(matching 22 'talos:design-review'):$(L 22)" "AC62 and the next pass posts the review"
labels 22 pipeline:dev design:review design:approved
outage post-comment.22 502
WARNED="warn reason=design-sync-failed issue=22"$'\n'"$WAIT detail=write-failed"
expect 22 "$WARNED" "AC62 an approval that cannot be recorded dispatches nothing, with a warning"
assert_eq "design:approved design:review pipeline:dev:0" "$(L 22):$(matching 22 'talos:design-approved')" "AC62 and the labels stay as the owner left them"
heal
outage label-del.22 502
expect 22 "$WARNED" "AC62 an approval whose labels cannot be removed waits too"
heal
expect 22 "$DEVELOPER" "AC62 the next pass finishes it"
assert_eq "pipeline:dev:1" "$(L 22):$(matching 22 'talos:design-approved')" "AC62 with one approval comment and the labels off"
thread 22 x "$(spec a)"
labels 22 pipeline:dev
outage post-comment.22 502
done_role designer 22
assert_eq "0:continue" "$RC:$(printf '%s\n' "$OUT" | sed -n 's/^next=//p')" "AC62 \`done designer\` with a failed write goes on"
assert_contains "$OUT" "warn reason=design-sync-failed issue=22" "AC62 and warns"
assert_eq "0" "$(grep -c 'pipeline:blocked' "$FH/calls.log" || true)" "AC62 without blocking the issue"
heal
# One issue's failed write, or its second read, holds up no other issue (G8).
cfg owner false
READY23="action=dispatch stage=developer issue=23"
two() { thread 22 x "$(spec a)" x "$(review "$A")"; labels 22 pipeline:dev design:review design:approved; thread 23 x "$SPEC"; labels 23 pipeline:dev; }
for k in post-comment.22 label-del.22; do
  two; outage "$k" 502
  expect "" "warn reason=design-sync-failed issue=22"$'\n'"$READY23" "AC62 (${k%.22}) an approval that cannot be recorded does not hold up the next issue"
  labels 23
  expect "" "$WARNED" "AC62 (${k%.22}) and alone it is the wait: the walk ends"
  heal
done
two
during issue.22 3 'label 22 owner off design:approved'
expect "" "$READY23" "AC62 nor does an answer taken back before the lease"
heal
two
outage issue.22 502 1 2
expect "" "$READY23" "AC62 nor a read that fails under the lease"
heal
two; labels 23
outage user 502 1 2
nx ""
assert_eq "0:$UNREAD why=login-failed" "$RC:$OUT" "AC62 and that wait says why"
heal
two; thread 22 x "$(spec a)"; labels 22 pipeline:dev; outage post-comment.22 502
use_agent_stub
printf 'BLOCKED: x\n' > "$FH/agent/message.developer"
W22="warn reason=design-sync-failed issue=22"
run_talos --max-iterations 1
assert_eq "agent developer issue=23:1" "$(journal):$(grep -c "^$W22\$" <<< "$OUT")" "AC62 a run works the next issue past a review that could not be posted, and passes the warning on"
rm -f "$FH/agent/journal"
two; thread 22 x "$(spec a)"; labels 22 pipeline:dev
run_talos --issue 22 --max-iterations 2
assert_eq "0:$W22;stop $WAIT detail=write-failed:" "$RC:$(grep '^warn\|^stop' <<< "$OUT" | paste -sd';' -):$(journal)" "AC62 a run on that issue alone ends clean on its wait"
heal
labels 22; labels 23; labels 24 pipeline:dev; thread 24 x "$(spec a)"
outage post-comment.24 502
run_talos --max-iterations 2
assert_eq "0:stop action=wait reason=design-review issue=24 detail=write-failed" "$RC:$(grep '^stop' <<< "$OUT")" "AC62 and so does one whose in-flight read of the issue warns"
heal
printf '[{"n": 30, "issue": 24, "stage": "reviewer", "owner": false}]' > "$FH/collect-prs.json"
labels 24 pipeline:review design:review; labels 23 pipeline:dev
outage post-comment.24 502
run_talos --issue 23 --max-iterations 1
assert_eq "agent developer issue=23" "$(journal)" "AC62 nor does a notice on an issue in review that could not be posted"
rm -f "$FH/collect-prs.json" "$FH/agent/journal" "$FH/labels.24"
heal
# A stop of one issue leaves the writes of the others made.
cfg owner true
thread 21 x "$(spec a)"; labels 21 pipeline:dev
thread 22 x "$SPEC"; labels 22 pipeline:dev; labels 23
nx 22; done_role designer 22
nx ""
assert_eq "1:stop reason=design-unresolved issue=22:1" "$RC:$OUT:$(matching 21 'talos:design-review')" "AC62 an issue that stops the pass does not keep another's review from being posted"
rm -f "$FH/labels.21" "$FH/labels.23"
cfg

# ── AC68: writes are made under the lease, after a second read ───────────────
thread 22 x "$(spec a)" x "$(review "$A")"
labels 22 pipeline:dev design:review design:approved
during events.22 2 'label 22 owner off design:approved'
expect 22 "$WAIT detail=changed" "AC68 an answer taken back between the pass's read and the lease is not recorded"
assert_eq "0:0" "$(writes):$(matching 22 'talos:design-approved')" "AC68 no approval, no dispatch"
heal
labels 22 pipeline:dev design:review design:approved
during issue.22 3 'label 22 owner off design:approved'
expect 22 "$UNREAD why=history-behind hint=add-again:design:approved" "AC68 one taken back between the two reads of the same snapshot is a wait too: the history and the labels disagree"
assert_eq "0:0" "$(writes):$(matching 22 'talos:design-approved')" "AC68 with nothing written"
heal
labels 22 pipeline:dev design:review design:approved
during issue.22 3 'python3 -I -c "import json, sys
c = json.load(open(sys.argv[1])); c.append(dict(id=99, created_at=sys.argv[3], user=dict(login=\"x\"), body=open(sys.argv[2]).read())); json.dump(c, open(sys.argv[1], \"w\"))" "$FH/comments.22.json" "$FH/spec-b" "$("${REAL%/*}/stub-clock")"'
spec b > "$FH/spec-b"
expect 22 "$WAIT detail=changed" "AC68 a design replaced between the read and the lease is not built on the old approval"
assert_eq "0" "$(matching 22 'talos:design-approved')" "AC68 and the old label approves nothing"
heal
thread 22 x "$(spec a)"
labels 22 pipeline:dev
LEDGER="$(git -C "$SANDBOX" rev-parse --absolute-git-dir)/talos-lease.ledger"
rm -f "$FH"/count.*; : > "$FH/calls.log"; reset_leases
# the holder is this test's own process: alive for as long as the pass runs
printf 'issue=22 held=%s expires=%s pid=%s\n' "$(date +%s)" "$(( $(date +%s) + 600 ))" "$$" > "$LEDGER"
OUT="$(bash "$TN" next --issue 22 2>"$ERR")"
assert_eq "$WAIT:0:1" "$OUT:$(writes):$(comments 22)" "AC68 while another run holds the issue's lease this pass writes nothing"
thread 22 x "$(spec a)"
labels 22 pipeline:dev
reset_leases; : > "$FH/calls.log"
(bash "$TN" next --issue 22 > "$SANDBOX/lane1.out" 2>&1) &
(bash "$TN" next --issue 22 > "$SANDBOX/lane2.out" 2>&1) &
wait
assert_eq "1" "$(matching 22 'talos:design-review')" "AC68 two lanes at once post one review"
sync; sync
assert_eq "0" "$(writes)" "AC68 and a rerun of the write step does nothing"

finish
