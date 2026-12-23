#!/usr/bin/env bash
# test-adaptive-admission.sh -- opt-in host-wide slots (pipeline-admission.py):
# resource-heavy verification and one pool per provider, shared by every driver
# of the host. Off unless configured.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
# This suite may itself run under an admitted verify.
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_RESOURCE_SLOTS TALOS_ADMISSION_HELD TALOS_THROTTLED_ISSUES

GS="$SANDBOX/gs"
mkdir -p "$GS"
cp -R "$TALOS_ROOT"/scripts/. "$GS/"
ADM="$GS/pipeline-admission.py"
export TALOS_ADMISSION_DIR="$SANDBOX/admission"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
adm() { python3 -I "$ADM" "$@"; }
free() { adm try --pool "$1" --slots "${2:-1}" >/dev/null 2>&1 && printf free || printf full; }
until_file() { local _i=0; while [ ! -e "$1" ] && [ "$_i" -lt 100 ]; do sleep 0.1; _i=$((_i + 1)); done; }
# hold <pool> <tag>: a background holder that keeps the slot until $SANDBOX/<tag>.go.
hold() {
  # python3 itself, not the adm function: $! must be the process that holds.
  python3 -I "$ADM" run --pool "$1" --slots 1 -- bash -c ': > "$1.in"; while [ ! -e "$1.go" ]; do sleep 0.1; done' _ "$SANDBOX/$2" 2>/dev/null &
  HOLDER=$!
  until_file "$SANDBOX/$2.in"
}

# ── AC63: shared, independent pools ──────────────────────────────────────────
TRACE="$SANDBOX/trace"
job() { adm run --pool verify --slots 2 -- bash -c 'echo in >> "$1"; sleep 0.3; echo out >> "$1"; exit 3' _ "$TRACE" 2>/dev/null; }
pids=""
for i in 1 2 3 4 5 6; do job & pids="$pids $!"; done
rcs=""
for p in $pids; do wait "$p"; rcs="$rcs$?"; done
peak="$(awk '/in/ { n++; if (n > m) m = n } /out/ { n-- } END { print m + 0 }' "$TRACE")"
assert_eq "2" "$peak" "AC63 simultaneous claims never pass the shared cap"
assert_eq "6 333333" "$(grep -c in "$TRACE") $rcs" "AC63 every waiter runs once and keeps its exit status"

hold provider-codex a
assert_eq "full free free" "$(free provider-codex) $(free provider-claude) $(free verify 2)" \
  "AC63 a full provider pool leaves the other pools free"
touch "$SANDBOX/a.go"; wait "$HOLDER"
assert_eq "free" "$(free provider-codex)" "AC63 the slot is free as soon as the command ends"

# ── AC64: stale holders, cancellation, starvation ────────────────────────────
hold verify b
kill -9 "$HOLDER" 2>/dev/null; wait "$HOLDER" 2>/dev/null
assert_eq "free" "$(free verify)" "AC64 a killed holder leaves no stale lease"
touch "$SANDBOX/b.go"

hold verify c
python3 -I "$ADM" run --pool verify --slots 1 -- touch "$SANDBOX/cancelled.ran" 2>/dev/null &
waiter=$!
sleep 0.5; kill "$waiter"; wait "$waiter" 2>/dev/null
adm run --pool verify --slots 1 -- touch "$SANDBOX/next.ran" 2>/dev/null &
waiter=$!
sleep 0.3
assert_file_absent "$SANDBOX/next.ran" "AC64 a waiter does not run while the slot is held"
touch "$SANDBOX/c.go"; wait "$HOLDER"; wait "$waiter"
assert_file_exists "$SANDBOX/next.ran" "AC64 the next waiter is not starved"
assert_file_absent "$SANDBOX/cancelled.ran" "AC64 a cancelled waiter never runs"
assert_contains "$(cat "$TALOS_ADMISSION_DIR/log.jsonl" 2>/dev/null)" '"event": "admission_wait"' \
  "AC64 a wait is recorded as resource pressure"

# ── AC64: the adaptive limit ─────────────────────────────────────────────────
obs() { adm observe --pool "${POOL:-p}" --slots 4 --sample "$1" --now "$2" "${@:3}"; }
assert_eq "4 4 3" "$(obs pressured 1000) $(obs pressured 1060) $(obs pressured 1120)" \
  "AC64 only sustained pressure lowers the limit"
assert_eq "3 3 4" "$(obs headroom 1200) $(obs headroom 1320) $(obs headroom 1440)" \
  "AC64 recovery needs headroom for twice as long"
assert_eq "4 4 4" "$(obs pressured 1500) $(obs unknown 1620) $(obs pressured 1740)" \
  "AC64 an unavailable signal changes nothing and restarts the clock"
assert_eq "4 4" "$(obs pressured 5000) $(obs pressured 9000)" "AC64 samples far apart are not sustained"
POOL=q
assert_eq "3 3 2 1 1" "$(obs pressured 100 --hard) $(obs pressured 110 --hard) $(obs pressured 300 --hard) $(obs pressured 500 --hard) $(obs pressured 700 --hard)" \
  "AC64 quota exhaustion lowers at once, once per window, never below one"
hold q d
assert_eq "full free" "$(adm try --pool q --slots 4 --mode adaptive >/dev/null 2>&1 && printf free || printf full) $(free q 4)" \
  "AC64 the adaptive limit caps claims; static mode keeps the configured slots"
touch "$SANDBOX/d.go"; wait "$HOLDER"
TALOS_ADMISSION_LOAD=unavailable adm run --pool verify --slots 2 --mode adaptive -- true
assert_eq "0" "$?" "AC64 adaptive runs without a load signal"

# ── Static default and the verify runner ─────────────────────────────────────
export TALOS_ADMISSION_DIR="$SANDBOX/adm2"
printf '{}' > "$PIPELINE_CONFIG"
bash "$GS/pipeline-verify.sh" -- true >/dev/null 2>&1
assert_file_absent "$TALOS_ADMISSION_DIR" "AC64 with no admission key nothing is claimed"
printf '{"admission": {"verify_slots": 1}}' > "$PIPELINE_CONFIG"
out="$(bash "$GS/pipeline-verify.sh" -- bash -c '
  python3 -I "$1" try --pool verify --slots 1 || echo held
  bash "$2" -- echo nested
  exit 5' _ "$ADM" "$GS/pipeline-verify.sh" 2>/dev/null)"
assert_eq "5 held nested" "$? $(printf '%s' "$out" | tr '\n' ' ')" \
  "AC63 verification holds one slot, nested verify does not deadlock"
assert_eq "free" "$(free verify)" "AC64 the verify slot is not held after verification (CI waits)"

# ── AC64: a throttled provider never blocks an eligible sibling ──────────────
export STUB_DIR="$SANDBOX/stub" TALOS_ADMISSION_DIR="$SANDBOX/adm3"
mkdir -p "$STUB_DIR"
printf '#!/usr/bin/env bash\ncat "${STUB_DIR:?}/collect.json"\n' > "$GS/pipeline-status-file.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-vcs.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"
LEASE="$SANDBOX/.git/talos-lease.ledger"
cfg() {  # <issues.max_parallel> [<admission JSON>]
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": %s}, "agents": {"roles": {"reviewer": {"runner": "codex"}}}%s}' \
    "$1" "${2:+,\"admission\": $2}" > "$PIPELINE_CONFIG"
}
pr() { printf '{"n": %s, "issue": %s, "head": "a1", "owner": false, "stage": "%s"}' "$1" "$2" "$3"; }
printf '{"prs":[%s,%s],"pr_total":2,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"inflight":[],"capped":[]}' \
  "$(pr 1 11 reviewer)" "$(pr 2 12 security)" > "$STUB_DIR/collect.json"
nx() {
  rm -f "$LEASE"
  bash "$GS/talos.sh" next 2>"$SANDBOX/err" | grep -E '^(action|stop)'
}
slots='{"provider_slots": ["codex=1", "claude=1"]}'
cfg 4 "$slots"
assert_eq_ctx "action=dispatch stage=reviewer pr=1 issue=11" "$(nx)" \
  "AC64 a free pool routes as before" "$(cat "$SANDBOX/err")"
hold provider-codex e
assert_eq_ctx "action=dispatch stage=security pr=2 issue=12" "$(nx)" \
  "AC64 a full provider pool is routed around" "$(cat "$SANDBOX/err")"
cfg 4
assert_eq "action=dispatch stage=reviewer pr=1 issue=11" "$(nx)" "AC64 static mode ignores the pools"
touch "$SANDBOX/e.go"; wait "$HOLDER"
hold provider-codex f
hold_codex=$HOLDER
hold provider-claude g
cfg 4 "$slots"
assert_eq "action=dispatch stage=reviewer pr=1 issue=11" "$(nx)" \
  "AC64 with every pool full the first answer stands and waits its turn"
cfg 1 "$slots"
rm -f "$LEASE"
printf 'issue=99 held=%s expires=%s pid=%s\n' "$(date +%s)" "$(($(date +%s) + 900))" "$$" > "$LEASE"
out="$(bash "$GS/talos.sh" next 2>/dev/null)"
assert_contains "$out" "action=wait reason=cap" "AC63 admission never raises the issue ceiling"
touch "$SANDBOX/f.go" "$SANDBOX/g.go"; wait "$hold_codex" "$HOLDER"

finish
