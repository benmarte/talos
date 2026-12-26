#!/usr/bin/env bash
# test-next-pr-side-lease-1133.sh -- untargeted `talos.sh next` passes over open
# PRs whose issue another live run holds a lease on (#1133): it takes the next
# PR or falls through to the issue side, and answers `wait reason=lease` only
# when every PR candidate is leased and the issue side has nothing to dispatch.
#
# Stubs only (the fixture shape of test-talos-next.sh): no GitHub write, no LLM
# call. A "live other run" lease line is held at TALOS_NOW with this test
# shell's pid: live, and neither TALOS_RUN_PID nor the `next` shell.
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

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusHn4cWq8Zd'
#!/usr/bin/env bash
# stub collect: one JSON file.
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatusHn4cWq8Zd

cat > "$GS/pipeline-vcs.sh" <<'TALOS_stubvcsLr7mXt2Bp'
#!/usr/bin/env bash
# Verb-level provider stub: $STUB_DIR/<verb>.<arg>.json, else no output (an
# issue always reads: a provider never answers view-issue with nothing).
FX="${STUB_DIR:?}"
if [ -f "$FX/$1.${2:-}.json" ]; then cat "$FX/$1.${2:-}.json"
elif [ "$1" = view-issue ]; then echo '{"body": ""}'; fi
exit 0
TALOS_stubvcsLr7mXt2Bp

cat > "$GS/pipeline-budget.sh" <<'TALOS_stubbudgetVk3pQz9Ns'
#!/usr/bin/env bash
exit 0
TALOS_stubbudgetVk3pQz9Ns

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
cfg() {  # $1 = issues.max_parallel
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": %s}, "roles": {"validator": true, "pm": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    "$1" > "$PIPELINE_CONFIG"
}
issue() {  # $1 = number, $2 = label (default pipeline:ready): an issue with an empty body
  printf '{"number": %s, "title": "issue %s", "labels": [{"name": "%s"}], "body": ""}' "$1" "$1" "${2:-pipeline:ready}" \
    > "$STUB_DIR/view-issue.$1.json"
}
pr() {  # $1 = PR, $2 = issue, $3 = stage, $4 = owner (default false)
  printf '{"n": %s, "issue": %s, "head": "a4f9", "owner": %s, "stage": "%s"}' "$1" "$2" "${4:-false}" "$3"
}
open_state() {  # $1 = prs (comma-joined), $2 = queued (comma-joined), $3 = owners, $4 = inflight
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [%s], "held": [], "owners": [%s], "inflight": [%s], "capped": []}' \
    "$1" "${2:-}" "${3:-}" "${4:-}" > "$STUB_DIR/collect.json"
}
LEASE="$SANDBOX/.git/talos-lease.ledger"
NOW=1000000
lease() {  # $1 = issue, $2 = seconds until the lease expires
  printf 'issue=%s held=%s expires=%s pid=%s\n' "$1" "$NOW" "$((NOW + $2))" "$$" >> "$LEASE"
}
reset() { rm -f "$STUB_DIR"/*.json "$LEASE"; }
nx() { OUT="$(TALOS_NOW=$NOW bash "$GS/talos.sh" next 2>"$ERR")"; }
# The action line alone: a dispatch may carry a `warn` line beside it.
action() { grep -E '^(action|stop)' <<<"$OUT"; }
check() { assert_eq_ctx "$1" "$(action)" "$2" "$(cat "$ERR")"; }

# AC1: the lower PR is leased -> the higher PR's stage action.
reset; cfg 2
open_state "$(pr 17 71 docs), $(pr 18 72 qa)"
lease 71 900
nx
check "action=dispatch stage=qa pr=18 issue=72" "AC1 a leased lower PR is passed over for the higher PR"

# AC2: the repro -- the only PR is leased, a ready issue without a PR waits.
reset; cfg 2
issue 81
open_state "$(pr 17 71 docs)" 81
lease 71 900
nx
check "action=dispatch stage=validator issue=81" "AC2 with the only PR leased the ready issue is dispatched"

# AC3: an answered owner PR is passed over the same way.
reset; cfg 2
open_state "$(pr 17 71 qa true), $(pr 18 72 qa)" "" '{"n": 17, "status": "answered", "question": "q"}'
lease 71 900
nx
check "action=dispatch stage=qa pr=18 issue=72" "AC3 a leased answered owner PR is passed over"

# AC4: every PR leased, room under the cap, nothing queued -> the issue side has
# nothing, so the lowest leased PR's lease wait.
reset; cfg 3
open_state "$(pr 17 71 docs), $(pr 18 72 qa)"
lease 71 900
lease 72 600
nx
check "action=wait reason=lease retry_after_s=900" "AC4 every PR leased waits on the lowest leased PR's lease"

# AC5: a leased PR still counts toward issues.max_parallel.
reset; cfg 1
issue 81
open_state "$(pr 17 71 docs)" 81
lease 71 900
nx
check "action=wait reason=lease retry_after_s=900" "AC5 a leased PR holds the last max_parallel slot"

reset; cfg 1
open_state "$(pr 17 71 docs), $(pr 18 72 qa)"
lease 71 900
nx
check "action=wait reason=lease retry_after_s=900" "AC5 a full cap never moves on from a leased PR to the next PR"

reset; cfg 1
issue 82 pipeline:dev
open_state "$(pr 17 71 docs)" "" "" 82
lease 71 900
nx
check "action=wait reason=lease retry_after_s=900" "AC5 a full cap never moves on from a leased PR to an issue in flight"

# AC6: no lease line -> the lowest open PR's action.
reset; cfg 2
open_state "$(pr 17 71 docs), $(pr 18 72 qa)"
nx
check "action=dispatch stage=docs pr=17 issue=71" "AC6 with no lease the lowest PR is answered"

finish
