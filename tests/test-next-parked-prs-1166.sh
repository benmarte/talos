#!/usr/bin/env bash
# test-next-parked-prs-1166.sh -- a parked PR (blocked, needs-owner, `ci`,
# `human-merge`) holds no lane of untargeted `talos.sh next` (#1166): the ready
# issue is started while other runs' leases are below issues.max_parallel, and
# a full cap names the issues that hold it.
#
# Stubs only (the fixture shape of test-next-lease-gaps-1158.sh): no GitHub
# write, no LLM call. A "live other run" lease line is held at TALOS_NOW with
# this test shell's pid: live, and neither TALOS_RUN_PID nor the `next` shell.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
unset TALOS_RUN_PID TALOS_LEASE_PID
ERR="$SANDBOX/stderr"

GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusQh5vNc2Lp8'
#!/usr/bin/env bash
# stub collect: one JSON file.
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatusQh5vNc2Lp8

cat > "$GS/pipeline-vcs.sh" <<'TALOS_stubvcsJt3xBw9Kd6'
#!/usr/bin/env bash
# Verb-level provider stub: $STUB_DIR/<verb>.<arg>.json, else no output (an
# issue always reads: a provider never answers view-issue with nothing).
FX="${STUB_DIR:?}"
if [ -f "$FX/$1.${2:-}.json" ]; then cat "$FX/$1.${2:-}.json"
elif [ "$1" = view-issue ]; then echo '{"body": ""}'; fi
exit 0
TALOS_stubvcsJt3xBw9Kd6

printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
cfg() {  # $1 = issues.max_parallel
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": %s}, "roles": {"validator": true, "pm": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    "$1" > "$PIPELINE_CONFIG"
}
issue() {  # $1 = number, $2 = label (default pipeline:ready)
  printf '{"number": %s, "title": "issue %s", "labels": [{"name": "%s"}], "body": ""}' \
    "$1" "$1" "${2:-pipeline:ready}" > "$STUB_DIR/view-issue.$1.json"
}
pr() {  # $1 = PR, $2 = issue, $3 = stage, $4 = owner flag (default false)
  printf '{"n": %s, "issue": %s, "head": "a4f9", "owner": %s, "stage": "%s"}' "$1" "$2" "${4:-false}" "$3"
}
owner_entry() {  # $1 = number: an unanswered needs-owner question
  printf '{"n": %s, "status": "unanswered", "question": "which db?"}' "$1"
}
# open_state <prs> <queued> [<blocked>] [<owners>] [<held>]: lists comma-joined.
open_state() {
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [%s], "queued": [%s], "held": [%s], "owners": [%s], "inflight": [], "capped": []}' \
    "$1" "${3:-}" "${2:-}" "${5:-}" "${4:-}" > "$STUB_DIR/collect.json"
}
BLOCKED_12='["PR", 12], ["issue", 9]'
parked_blocked() {  # AC1's two PRs
  printf '%s, %s' "$(pr 12 9 blocked)" "$(pr 14 11 qa true)"
}
parked_queued() {  # AC2's two PRs
  printf '%s, %s' "$(pr 20 18 human-merge)" "$(pr 22 19 ci)"
}
LEASE="$SANDBOX/.git/talos-lease.ledger"
NOW=1000000
lease() {  # $1 = issue: a live lease of another run
  printf 'issue=%s held=%s expires=%s pid=%s\n' "$1" "$NOW" "$((NOW + 900))" "$$" >> "$LEASE"
}
reset() { rm -f "$STUB_DIR"/*.json "$LEASE"; rm -rf "${LEASE:?}.lock.d"; }
nx() { OUT="$(TALOS_NOW=$NOW bash "$GS/talos.sh" next "$@" 2>"$ERR")"; }
# The action line alone: a dispatch may carry a `warn` line beside it.
action() { grep -E '^(action|stop)' <<<"$OUT"; }
check() { assert_eq_ctx "$1" "$(action)" "$2" "$(cat "$ERR")"; }
START_81="action=dispatch stage=validator issue=81"

# AC1: blocked and needs-owner PRs hold no lane.
reset; cfg 4; issue 81
open_state "$(parked_blocked)" 81 "$BLOCKED_12" "$(owner_entry 11)"
nx
check "$START_81" "AC1 a blocked PR and an owner PR do not hold the ready issue"

# AC2: PRs waiting on CI or a human merge hold no lane.
reset; cfg 4; issue 81
open_state "$(parked_queued)" 81
nx
check "$START_81" "AC2 a human-merge PR and a ci PR do not hold the ready issue"

# A ready label left on a parked PR's issue does not start that issue again.
reset; cfg 4; issue 18; issue 81
open_state "$(parked_queued)" "18, 81"
nx
check "$START_81" "AC2 the issue of a parked PR is not started again"

# AC3: the issue's fixture, four parked PRs.
reset; cfg 4; issue 81
open_state "$(parked_blocked), $(parked_queued)" 81 "$BLOCKED_12" "$(owner_entry 11)"
nx
check "$START_81" "AC3 four parked PRs and one ready issue at max_parallel 4"

# AC4: a full cap names its holders, ascending, on both sides.
reset; cfg 2; issue 81
open_state "" 81
lease 5; lease 3
nx
check "action=wait reason=cap held=3,5" "AC4 the ready walk's cap wait names the leased issues"
reset; cfg 2
open_state "$(pr 70 7 qa)" ""
lease 5; lease 3
nx
check "action=wait reason=cap held=3,5" "AC4 the PR side's cap wait names the leased issues"

# AC5: with nothing else to take, the parked PR's wait is the answer.
reset; cfg 4
open_state "$(parked_queued)" ""
nx
check "action=wait reason=human-merge pr=20 issue=18" "AC5 the lowest passed-over PR's wait is the answer"
reset; cfg 4
open_state "$(pr 12 9 blocked)" "" "$BLOCKED_12"
nx
check "action=wait reason=blocked issue=9 pr=12 on=both" "AC5 a blocked PR alone answers wait reason=blocked"
reset; cfg 4
open_state "$(pr 14 11 qa true)" "" "" "$(owner_entry 11)"
nx
check "action=wait reason=owner issue=11 pr=14" "AC5 an owner PR alone still answers wait reason=owner"

# AC22 (#1689): a blocked issue with no open PR holds only itself. It is named
# when nothing else is left.
reset; cfg 4; issue 7
open_state "" 7 '["issue", 5]'
nx
check "action=dispatch stage=validator issue=7" "AC22 a blocked issue without a PR does not hold the ready issue"
reset; cfg 4
open_state "" "" '["issue", 5]'
nx
check "action=wait reason=owner issue=5 on=issue" "AC22 with only the blocked issue left the answer names it"
reset; cfg 4
open_state "$(pr 12 9 blocked)" "" "$BLOCKED_12, [\"issue\", 5]" "$(owner_entry 3)"
nx
check "action=wait reason=blocked issue=9 pr=12 on=both also=3,5" "AC22 every issue that waits for a person is on the line"
# PRs past the line cap of the collect are not in the state: a block that may be
# on one of them still holds, so that its issue is never started a second time.
reset; cfg 4; issue 7
open_state "" 7 '["PR", 50]'
python3 -I -c 'import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["pr_total"] = 41
json.dump(d, open(p, "w"))' "$STUB_DIR/collect.json"
nx
check "action=wait reason=owner pr=50 on=pr" "AC22 a block on a PR the state does not list still holds the ready issue"

# On GitLab and Azure DevOps an issue and a PR may have the same number: a block
# or question holds the object it is on, and no other.
kind_entry() { printf '{"n": %s, "kind": "%s", "status": "%s", "question": "which db?"}' "$1" "$2" "${3:-unanswered}"; }
for flag in "" "--issue 9"; do
  reset; cfg 4; issue 9
  open_state "$(pr 9 4 blocked)" 9 '["PR", 9]' "$(kind_entry 9 pr)"
  # shellcheck disable=SC2086
  nx $flag
  check "action=dispatch stage=validator issue=9" "AC22 next $flag: PR 9, blocked and asked about, does not hold issue 9"
done
reset; cfg 4
open_state "$(pr 9 4 qa true)" "" "" "$(kind_entry 9 issue answered)"
nx
check "action=wait reason=owner issue=4 pr=9 also=9" "AC22 a reply on issue 9 does not answer the question on PR 9"

# An open question holds its issue also when the issue list did not show the label.
reset; cfg 4; issue 7; issue 9
open_state "" "9, 7" "" "$(kind_entry 9 issue)"
nx
check "action=dispatch stage=validator issue=7" "AC22 an unanswered question holds its own issue and no other"
open_state "" 9 "" "$(kind_entry 9 issue)"
nx
check "action=wait reason=owner issue=9 on=issue" "AC22 with only that issue left the answer names it"

# A label set after the collect: that candidate is skipped, the walk goes on.
for label in pipeline:blocked pipeline:needs-owner; do
  reset; cfg 4; issue 8 "$label"; issue 9
  open_state "" "8, 9"
  nx
  check "action=dispatch stage=validator issue=9" "AC22 a candidate found with $label is skipped, not the whole walk"
done
reset; cfg 4; issue 8 pipeline:needs-owner
open_state "" 8
nx
check "action=wait reason=owner issue=8 on=issue" "AC22 with nothing else left the answer names the candidate a person took"
open_state "" ""
nx --issue 8
check "action=wait reason=owner issue=8 on=issue" "an issue question absent from the PR-only list still protects a named issue"

# An answered question on a spec-parked issue (#1726) waits for the block only.
reset; cfg 4; issue 11 pipeline:blocked
open_state "$(pr 14 11 qa true)" "" '["issue", 11]' '{"n": 14, "status": "answered", "question": "which db?"}'
python3 -I -c 'import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["spec_parked"] = [11]
json.dump(d, open(p, "w"))' "$STUB_DIR/collect.json"
nx --issue 11
check "action=wait reason=owner issue=11 pr=14 on=issue hint=spec-unusable" "AC22 an answered question on a spec-parked issue names the block on the issue"

# AC6: beside parked PRs too.
reset; cfg 4; issue 81
open_state "$(parked_queued)" 81 '["issue", 99]'
nx
check "$START_81" "AC6 a blocked issue without a PR does not hold the ready issue beside parked PRs"
reset; cfg 4; issue 81
open_state "" 81 '["issue", 99]'
nx
check "$START_81" "AC6 a blocked issue without a PR does not hold the ready issue"
reset; cfg 4; issue 81
open_state "$(parked_blocked)" "81, 82" "$BLOCKED_12" "$(owner_entry 82)" 82
nx
check "action=ask-owner issue=82 question=which db?" "AC6 a held ready issue still answers ask-owner first"

# AC7: with the cap full nothing is passed over.
reset; cfg 2; issue 81
open_state "$(pr 20 18 human-merge)" 81
lease 3; lease 5
nx
check "action=wait reason=human-merge pr=20 issue=18" "AC7 an unleased human-merge PR keeps its wait at a full cap"
reset; cfg 2; issue 81
open_state "$(pr 12 9 blocked)" 81 "$BLOCKED_12"
lease 3; lease 5
nx
check "action=wait reason=blocked issue=9 pr=12 on=both" "AC7 an unleased blocked PR keeps its wait at a full cap"

# AC8: the pinned route is unchanged.
reset; cfg 4; issue 81; issue 9 pipeline:blocked; issue 11 pipeline:needs-owner
open_state "$(parked_blocked)" 81 "$BLOCKED_12" "$(owner_entry 14)"
nx --issue 9
check "action=wait reason=blocked issue=9 pr=12 on=both" "AC8 next --issue on the blocked PR's issue waits"
nx --issue 11
check "action=wait reason=owner issue=11 pr=14" "AC8 next --issue on the owner PR's issue waits for the owner"
open_state "$(parked_blocked)" 81 "$BLOCKED_12" "$(owner_entry 11)"
nx --issue 11
check "action=ask-owner issue=11 question=which db?" "AC8 a question on the issue itself is still asked"

# AC9: a PR at stage ready is not passed over.
reset; cfg 4; issue 81
open_state "$(pr 20 18 ready), $(pr 22 19 qa)" 81
nx
check "action=wait reason=draft pr=20 issue=18 ref=draft-order" "AC9 a draft-ready PR still answers the draft wait"

# AC2, AC5 (review of #1191): with merge.auto off, `wait reason=human-merge` is
# what runs the hand-off (refs/human-merge.md), so a PR whose hand-off is still
# due (`handoff_due`: no pipeline:approved yet) is not parked. The human-merge
# PRs above are handed off.
due() {  # $1 = PR, $2 = issue: a human-merge PR not yet handed off
  printf '{"n": %s, "issue": %s, "head": "a4f9", "owner": false, "stage": "human-merge", "handoff_due": true}' "$1" "$2"
}
where() { WHERE="$(TALOS_NOW=$NOW bash "$GS/talos.sh" state --summary 2>"$ERR" | grep '^where=next:')"; }
reset; cfg 4
open_state "$(pr 12 9 blocked), $(due 20 18)" "" "$BLOCKED_12"
nx
check "action=wait reason=human-merge pr=20 issue=18" "AC5 a lower blocked PR does not hide a due hand-off"
where
assert_eq_ctx "where=next: wait (human-merge) on PR #20 (#18)" "$WHERE" "AC5 state --summary names the PR whose hand-off is due" "$(cat "$ERR")"
reset; cfg 4
open_state "$(pr 20 18 human-merge), $(due 24 21)" ""
where
assert_eq_ctx "where=next: wait (human-merge) on PR #24 (#21)" "$WHERE" "AC5 a handed-off PR does not hide a higher due hand-off" "$(cat "$ERR")"
reset; cfg 4; issue 81
open_state "$(due 20 18)" 81
nx
check "action=wait reason=human-merge pr=20 issue=18" "AC2 ready work does not postpone a due hand-off"

# AC2: the real collect marks the hand-off due until pipeline:approved is set.
item() {  # $1 = PR, $2 = issue, $3 = a further label (default none)
  printf '{"number": %s, "headRefName": "fix/issue-%s-x", "baseRefName": "main", "isCrossRepository": false, "headRefOid": "%040d", "labels": [{"name": "pipeline:review"}, {"name": "%s"}]}' \
    "$1" "$2" "$1" "${3:-p2}"
}
reset
printf '[%s, %s]' "$(item 20 18 pipeline:approved)" "$(item 24 21)" > "$STUB_DIR/list-prs..json"
echo '[]' > "$STUB_DIR/list-issues..json"
echo '[]' > "$STUB_DIR/list-needs-owner.--json.json"
OUT="$(python3 -I "$GS/pipeline-next.py" collect --vcs "$GS/pipeline-vcs.sh" \
  --talos-labels pipeline:review,pipeline:approved --branch-prefixes fix \
  --base-branch main --roles "" --merge-auto false 2>"$ERR")"
GOT="$(python3 -I -c 'import json,sys; print(" ".join("%d:%s:%s" % (p["n"], p["stage"], p.get("handoff_due", False)) for p in json.load(sys.stdin)["prs"]))' <<<"$OUT")"
assert_eq_ctx "20:human-merge:False 24:human-merge:True" "$GOT" "AC2 collect marks only the PR without pipeline:approved as due" "$(cat "$ERR")"

finish
