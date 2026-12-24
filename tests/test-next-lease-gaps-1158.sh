#!/usr/bin/env bash
# test-next-lease-gaps-1158.sh -- three lease/cap gaps of untargeted
# `talos.sh next` (#1158): the ready walk passes over a ready issue another live
# run holds a lease on, a leased PR at stage `ready` answers `wait reason=lease`
# instead of the draft wait, and an unleased PR waits on the cap once other
# runs' leases fill issues.max_parallel.
#
# Stubs only (the fixture shape of test-next-pr-side-lease-1133.sh): no GitHub
# write, no LLM call. A "live other run" lease line is held at TALOS_NOW with
# this test shell's pid: live, and neither TALOS_RUN_PID nor the `next` shell.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_RESOURCE_SLOTS TALOS_RISK_ORDER
ERR="$SANDBOX/stderr"

GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusWm3cRt8Yb'
#!/usr/bin/env bash
# stub collect: one JSON file.
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatusWm3cRt8Yb

cat > "$GS/pipeline-vcs.sh" <<'TALOS_stubvcsPd6nHq1Zx'
#!/usr/bin/env bash
# Verb-level provider stub: $STUB_DIR/<verb>.<arg>.json, else no output (an
# issue always reads: a provider never answers view-issue with nothing).
FX="${STUB_DIR:?}"
if [ -f "$FX/$1.${2:-}.json" ]; then cat "$FX/$1.${2:-}.json"
elif [ "$1" = view-issue ]; then echo '{"body": ""}'; fi
exit 0
TALOS_stubvcsPd6nHq1Zx

cat > "$GS/pipeline-budget.sh" <<'TALOS_stubbudgetGs4kLv7Ej'
#!/usr/bin/env bash
exit 0
TALOS_stubbudgetGs4kLv7Ej

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
cfg() {  # $1 = issues.max_parallel
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": %s}, "roles": {"validator": true, "pm": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    "$1" > "$PIPELINE_CONFIG"
}
issue() {  # $1 = number, $2 = extra label (optional): a ready issue with an empty body
  local _extra=""
  [ -z "${2:-}" ] || _extra="$(printf ', {"name": "%s"}' "$2")"
  printf '{"number": %s, "title": "issue %s", "labels": [{"name": "pipeline:ready"}%s], "body": ""}' \
    "$1" "$1" "$_extra" > "$STUB_DIR/view-issue.$1.json"
}
pr() {  # $1 = PR, $2 = issue, $3 = stage
  printf '{"n": %s, "issue": %s, "head": "a4f9", "owner": false, "stage": "%s"}' "$1" "$2" "$3"
}
open_state() {  # $1 = prs (comma-joined), $2 = queued (comma-joined), $3 = priority object
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [%s], "held": [], "owners": [], "inflight": [], "capped": [], "priority": %s}' \
    "$1" "${2:-}" "${3:-"{}"}" > "$STUB_DIR/collect.json"
}
LEASE="$SANDBOX/.git/talos-lease.ledger"
NOW=1000000
lease() {  # $1 = issue, $2 = seconds until the lease expires
  printf 'issue=%s held=%s expires=%s pid=%s\n' "$1" "$NOW" "$((NOW + $2))" "$$" >> "$LEASE"
}
lines_for() {  # $1 = issue: how many ledger lines it has
  [ -f "$LEASE" ] || { printf '0'; return 0; }
  grep -c "^issue=$1 " "$LEASE"
}
reset() { rm -f "$STUB_DIR"/*.json "$LEASE"; }
nx() { OUT="$(TALOS_NOW=$NOW bash "$GS/talos.sh" next "$@" 2>"$ERR")"; }
# The action line alone: a dispatch may carry a `warn` line beside it.
action() { grep -E '^(action|stop)' <<<"$OUT"; }
check() { assert_eq_ctx "$1" "$(action)" "$2" "$(cat "$ERR")"; }

# AC1: the ready walk skips a leased ready issue.
reset; cfg 2
issue 5; issue 6
open_state "" "5, 6"
lease 5 900
nx
check "action=dispatch stage=validator issue=6" "AC1 a leased ready issue is passed over for the free one"

# AC2: priority does not let a leased issue win.
reset; cfg 2
issue 5 p0; issue 6
open_state "" "5, 6" '{"5": 0}'
lease 5 900
nx
check "action=dispatch stage=validator issue=6" "AC2 a leased p0 issue is passed over for an unlabelled free one"

# AC3: a leased ready issue is still the fallback.
reset; cfg 2
issue 5
open_state "" 5
lease 5 900
nx
check "action=wait reason=lease retry_after_s=900" "AC3 the only ready issue, leased, answers its lease wait"

# AC4: a leased draft PR with the cap full.
reset; cfg 1
open_state "$(pr 70 7 ready)"
lease 7 900
nx
check "action=wait reason=lease retry_after_s=900" "AC4 a leased draft PR at a full cap answers the lease wait, no draft-order ref"

# AC5: a leased draft PR as the passed-over fallback.
reset; cfg 2
open_state "$(pr 70 7 ready)"
lease 7 900
nx
check "action=wait reason=lease retry_after_s=900" "AC5 a passed-over leased draft PR answers the lease wait"

# AC6: an unleased draft PR keeps its draft wait and takes no lease.
reset; cfg 1
open_state "$(pr 70 7 ready)"
nx
check "action=wait reason=draft pr=70 issue=7 ref=draft-order" "AC6 an unleased draft PR keeps its draft wait"
assert_eq_ctx "0" "$(lines_for 7)" "AC6 the draft wait leaves no ledger line for its issue" "$(cat "$ERR")"

# AC7: cap full, the lowest PR's issue unleased.
reset; cfg 2
open_state "$(pr 70 7 qa)"
lease 8 900
lease 9 900
nx
check "action=wait reason=cap held=8,9" "AC7 an unleased PR waits on a cap other runs fill"
assert_eq_ctx "0" "$(lines_for 7)" "AC7 the cap wait leaves no ledger line for the PR's issue" "$(cat "$ERR")"

reset; cfg 2
open_state "$(pr 70 7 merge)"
lease 8 900
lease 9 900
nx
check "action=wait reason=cap held=8,9" "AC7 an unleased PR ready to merge waits on a full cap too"

# The draft order takes a lease of its own, so its wait is no exception.
reset; cfg 2
open_state "$(pr 70 7 ready)"
lease 8 900
lease 9 900
nx
check "action=wait reason=cap held=8,9" "AC7 an unleased draft PR waits on a full cap, no draft order"
assert_eq_ctx "0" "$(lines_for 7)" "AC7 the draft PR's cap wait leaves no ledger line for its issue" "$(cat "$ERR")"

# The draft wait's lease check only reads: it takes no lock, so it rewrites nothing.
reset; cfg 2
open_state "$(pr 70 7 ready)"
lease 7 -1
lease 9 900
before="$(cat "$LEASE")"
nx
check "action=wait reason=draft pr=70 issue=7 ref=draft-order" "AC6 an expired lease leaves the draft wait"
assert_eq_ctx "$before" "$(cat "$LEASE")" "AC6 the draft wait's lease check leaves the ledger as it was" "$(cat "$ERR")"

# AC8: cap full, the lowest PR's issue leased.
reset; cfg 1
open_state "$(pr 17 71 docs), $(pr 18 72 qa)"
lease 71 900
nx
check "action=wait reason=lease retry_after_s=900" "AC8 a leased lowest PR at a full cap answers its lease wait"

# AC9: a PR whose stage is a wait keeps it at a full cap.
reset; cfg 2
open_state "$(pr 70 7 human-merge)"
lease 8 900
lease 9 900
nx
check "action=wait reason=human-merge pr=70 issue=7" "AC9 a wait stage is kept at a full cap"

# Resource waits survive the shell action contract and acquire no lease,
# including named work and PR-side answers that can turn into a fix round.
reset; cfg 1
issue 5
open_state "" 5
lease 8 900
nx --issue 5
check "action=wait reason=cap held=8" "pinning a new issue cannot exceed admission capacity"
export TALOS_RESOURCE_SLOTS='{"inference":0}'
reset; cfg 2
issue 5
open_state "" 5
nx
check "action=wait reason=cap hint=resource:inference" "no fresh issue when inference is unavailable"
nx --issue 5
check "action=wait reason=cap hint=resource:inference" "a pin cannot bypass exhausted resources"
assert_eq "0" "$(lines_for 5)" "neither resource wait took a lease"
for stage in qa ready merge human-merge; do
  open_state "$(pr 70 7 "$stage")"
  nx
  check "action=wait reason=cap hint=resource:inference" "a $stage PR cannot start work without inference"
done
open_state "$(pr 70 7 qa)" 7
nx --issue 7
check "action=wait reason=cap hint=resource:inference" "named PR adoption is subject to admission"
assert_eq "0" "$(lines_for 7)" "no PR wait took a lease"
open_state "$(pr 70 7 ci)"
nx
check "action=wait reason=ci pr=70 issue=7" "existing passive waits are not work"
TALOS_RESOURCE_SLOTS='{"cpu":false}' nx
check "stop reason=state-unavailable" "invalid capacity is never treated as unrestricted"
export TALOS_RESOURCE_SLOTS='{"inference":1}'
open_state "$(pr 70 7 qa)"
nx
check "action=dispatch stage=qa pr=70 issue=7" "with restored capacity the same mandatory QA stage runs"

finish
