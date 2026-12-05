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
# Verb-level provider stub: $STUB_DIR/<verb>.<arg>.json, else no output.
FX="${STUB_DIR:?}"
[ -f "$FX/$1.${2:-}.json" ] && cat "$FX/$1.${2:-}.json"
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
check "action=wait reason=human-merge" "AC5 the lowest passed-over PR's wait is the answer"
reset; cfg 4
open_state "$(pr 12 9 blocked)" "" "$BLOCKED_12"
nx
check "action=wait reason=blocked" "AC5 a blocked PR alone answers wait reason=blocked"
reset; cfg 4
open_state "$(pr 14 11 qa true)" "" "" "$(owner_entry 11)"
nx
check "action=wait reason=owner" "AC5 an owner PR alone still answers wait reason=owner"

# AC6: a blocked issue with no open PR still holds the ready queue.
reset; cfg 4; issue 81
open_state "$(parked_queued)" 81 '["issue", 99]'
nx
# The passed-over PR's wait replaces the issue side's, as on main.
check "action=wait reason=human-merge" "AC6 a blocked issue without a PR holds the ready issue beside parked PRs"
reset; cfg 4; issue 81
open_state "" 81 '["issue", 99]'
nx
check "action=wait reason=owner" "AC6 a blocked issue without a PR holds the ready issue"
reset; cfg 4; issue 81
open_state "$(parked_blocked)" "81, 82" "$BLOCKED_12" "$(owner_entry 82)" 82
nx
check "action=ask-owner issue=82 question=which db?" "AC6 a held ready issue still answers ask-owner first"

# AC7: with the cap full nothing is passed over.
reset; cfg 2; issue 81
open_state "$(pr 20 18 human-merge)" 81
lease 3; lease 5
nx
check "action=wait reason=human-merge" "AC7 an unleased human-merge PR keeps its wait at a full cap"
reset; cfg 2; issue 81
open_state "$(pr 12 9 blocked)" 81 "$BLOCKED_12"
lease 3; lease 5
nx
check "action=wait reason=blocked" "AC7 an unleased blocked PR keeps its wait at a full cap"

# AC8: the pinned route is unchanged.
reset; cfg 4; issue 81; issue 9 pipeline:blocked; issue 11 pipeline:needs-owner
open_state "$(parked_blocked)" 81 "$BLOCKED_12" "$(owner_entry 14)"
nx --issue 9
check "action=wait reason=blocked" "AC8 next --issue on the blocked PR's issue waits"
nx --issue 11
check "action=wait reason=owner" "AC8 next --issue on the owner PR's issue waits for the owner"
open_state "$(parked_blocked)" 81 "$BLOCKED_12" "$(owner_entry 11)"
nx --issue 11
check "action=ask-owner issue=11 question=which db?" "AC8 a question on the issue itself is still asked"

# AC9: a PR at stage ready is not passed over.
reset; cfg 4; issue 81
open_state "$(pr 20 18 ready), $(pr 22 19 qa)" 81
nx
check "action=wait reason=draft pr=20 issue=18 ref=draft-order" "AC9 a draft-ready PR still answers the draft wait"

finish
