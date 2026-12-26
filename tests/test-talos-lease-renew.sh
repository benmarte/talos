#!/usr/bin/env bash
# test-talos-lease-renew.sh -- a live run renews the lease of the issue its stage
# is working on, so a stage longer than the TTL no longer frees the issue for a
# second lane.
#
#   renew  `_talos_lease renew <issue> [ttl-s] [bound-s]` extends the caller's own
#          live lease under the ledger lock: E = max(old expires, now + ttl),
#          capped at held + bound-s + ttl when a bound is given, never shortened.
#          rc 1 (nothing written) for no line, an expired line, a foreign pid or
#          a dead holder.
#   wait   `_run_agent` waits on the stage in its own loop and renews while it
#          waits; the bound is the stage timeout as configured, role first.
#
# Every test runs in a make_sandbox git repo: no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
SCRIPTS="$TALOS_ROOT/scripts"
ERR="$SANDBOX/stderr"
LEASE="$SANDBOX/.git/talos-lease.ledger"
T0=1000000
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_LEASE_TTL_S TALOS_LEASE_RENEW_S TALOS_LEASE_RECLAIM_S TALOS_LEASE_LOCK_S TALOS_NOW
CONFIG='{"vcs": {"provider": "github"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
printf '%s' "$CONFIG" > "$SANDBOX/talos.pipeline.json"

# lease_call <fn> [args...]: run <fn> with the sandbox repo as cwd in a bash
# that has sourced talos.sh's functions. OUT = stdout, RC = rc, ERR = stderr.
lease_call() {
  local _fn="$1"; shift
  OUT="$(bash -c '
    set -u
    . "$1" help >/dev/null 2>&1
    SCRIPT_DIR="$2"
    _fn="$3"; shift 3
    "$_fn" "$@"
  ' "$TALOS" "$TALOS" "$SCRIPTS" "$_fn" "$@" 2>"$ERR")"
  RC=$?
}

# as <pid> <now> <fn> [args...]: lease_call as the holder <pid> at clock <now>.
as() {
  local _pid="$1" _now="$2"; shift 2
  export TALOS_RUN_PID="$_pid" TALOS_NOW="$_now"
  lease_call "$@"
  unset TALOS_RUN_PID TALOS_NOW
}

# live_pid: an orphaned sleeper, alive for the length of this file.
live_pid() { bash -c 'nohup sleep 60 >/dev/null 2>&1 & echo $!'; }
# dead_pid: a spawned-and-reaped child's pid.
dead_pid() {
  local _p
  ( sleep 30 ) & _p=$!
  kill "$_p" 2>/dev/null
  wait "$_p" 2>/dev/null
  printf '%s' "$_p"
}
line_of() { cat "$LEASE" 2>/dev/null; }
expires_of() { sed -n 's/^issue=42 .* expires=\([0-9]*\) .*$/\1/p' "$LEASE"; }

A="$(live_pid)"
B="$(live_pid)"
export TALOS_LEASE_TTL_S=60

# ── AC15: renewals keep the issue held past its first TTL ────────────────────
rm -f "$LEASE"
as "$A" "$T0" _talos_lease acquire 42
assert_exit_code "0" "$RC" "AC15 the first holder acquires"
_ok=""
for _d in 30 60 90 120; do
  as "$A" "$((T0 + _d))" _talos_lease renew 42
  _ok="$_ok $RC"
done
assert_eq " 0 0 0 0" "$_ok" "AC15 each renewal by the holder answers rc 0"
as "$B" "$((T0 + 130))" _talos_lease acquire 42
assert_exit_code "1" "$RC" "AC15 a second holder cannot acquire at t0+130"
assert_eq "issue=42 held=$T0 expires=$((T0 + 180)) pid=$A" "$OUT" "AC15 the answer is the first holder's line"
assert_eq "issue=42 held=$T0 expires=$((T0 + 180)) pid=$A" "$(line_of)" "AC15 the ledger holds exactly the one renewed line"
# A renewal never shortens a lease.
as "$A" "$((T0 + 130))" _talos_lease renew 42 1
assert_exit_code "0" "$RC" "AC15 a shorter renewal answers rc 0"
assert_eq "$((T0 + 180))" "$(expires_of)" "AC15 a shorter renewal leaves expires as it was"
# Not this caller's live lease: nothing is written, nothing is re-created.
_before="$(line_of)"
as "$B" "$((T0 + 131))" _talos_lease renew 42
assert_exit_code "1" "$RC" "AC15 a foreign pid cannot renew"
assert_eq "$_before" "$(line_of)" "AC15 a refused foreign renewal writes nothing"
as "$A" "$((T0 + 181))" _talos_lease renew 42
assert_exit_code "1" "$RC" "AC15 an expired line is not renewed"
assert_eq "$_before" "$(line_of)" "AC15 an expired line is left as it was"
rm -f "$LEASE"
as "$A" "$T0" _talos_lease renew 42
assert_exit_code "1" "$RC" "AC15 no line, no renewal"
assert_eq "" "$(line_of)" "AC15 a renewal never creates a line"

# ── AC16: the stage timeout bounds the renewals ──────────────────────────────
rm -f "$LEASE"
as "$A" "$T0" _talos_lease acquire 42
for _d in 30 60 90; do
  as "$A" "$((T0 + _d))" _talos_lease renew 42 "" 60
done
assert_exit_code "0" "$RC" "AC16 a renewal at the bound answers rc 0"
assert_eq "$((T0 + 120))" "$(expires_of)" "AC16 expires never passes held + bound + TTL"
as "$B" "$((T0 + 110))" _talos_lease acquire 42
assert_exit_code "1" "$RC" "AC16 the issue is still held at t0+110"
as "$B" "$((T0 + 121))" _talos_lease acquire 42
assert_exit_code "0" "$RC" "AC16 the issue is free at t0+121"
# The bound the wait passes, read role first (cfg is loaded by _talos_prepare).
bound_of() { _talos_prepare lease >/dev/null; _run_stage_bound "$1"; }
export -f bound_of
lease_call bound_of developer
assert_eq "21600" "$OUT" "AC16 renewal respects the developer default"
printf '%s' '{"vcs": {"provider": "github"}, "agents": {"stage_timeout_s": 0}}' > "$SANDBOX/talos.pipeline.json"
lease_call bound_of developer
assert_eq "" "$OUT" "AC16 zero disables the renewal bound"
printf '%s' '{"vcs": {"provider": "github"}, "agents": {"stage_timeout_s": 120}}' > "$SANDBOX/talos.pipeline.json"
lease_call bound_of developer
assert_eq "120" "$OUT" "AC16 agents.stage_timeout_s is the bound"
printf '%s' '{"vcs": {"provider": "github"}, "agents": {"stage_timeout_s": 120, "roles": {"developer": {"stage_timeout_s": 90}}}}' \
  > "$SANDBOX/talos.pipeline.json"
lease_call bound_of developer
assert_eq "90" "$OUT" "AC16 the role's stage_timeout_s wins"
printf '%s' "$CONFIG" > "$SANDBOX/talos.pipeline.json"
rm -f "$LEASE"
as "$A" "$T0" _talos_lease acquire 42
for _d in 50 100 150 200; do
  as "$A" "$((T0 + _d))" _talos_lease renew 42
done
assert_eq "$((T0 + 260))" "$(expires_of)" "AC16 unbounded: expires keeps advancing with now"

# ── AC17: renewal stops with its holder ──────────────────────────────────────
RA="$SANDBOX/ra"; mkdir -p "$RA/scripts" "$RA/cache"
cat > "$RA/scripts/pipeline-agent.sh" <<'TALOS_stubR7kQ2mXv9Lc4'
#!/usr/bin/env bash
cat >/dev/null
sleep 3
python3 -I -c 'import signal; print("int-ignored=%s" % (signal.getsignal(signal.SIGINT) == signal.SIG_IGN))'
exit 7
TALOS_stubR7kQ2mXv9Lc4
cp "$SCRIPTS/pipeline-lock.sh" "$RA/scripts/"
rm -f "$LEASE"
NOW="$(date +%s)"
printf 'issue=42 held=%s expires=%s pid=%s\n' "$NOW" "$((NOW + 10))" "$A" > "$LEASE"
: > "$RA/prompt"
# run_stage <renew-interval-s>: _run_agent on the stub as holder $A.
run_stage() {
  export TALOS_RUN_PID="$A" TALOS_LEASE_RENEW_S="$1"
  OUT="$(bash -c '
    set -u
    . "$1" help >/dev/null 2>&1
    . "$SCRIPT_DIR/pipeline-lanes.sh"
    _talos_prepare lease >/dev/null
    SCRIPT_DIR="$2"; _CFG_CACHE_DIR="$3"
    _talos_relay() { :; }
    _run_agent developer "$3/../prompt" "$3/../out" 42
    printf "rc=%s\n" "$_AG_RC"
    cp "$4" "$3/../after"
    sleep 2
  ' "$TALOS" "$TALOS" "$RA/scripts" "$RA/cache" "$LEASE" 2>"$ERR")"
  unset TALOS_RUN_PID TALOS_LEASE_RENEW_S
}
run_stage 1
assert_eq "rc=7" "$OUT" "AC17 _run_agent keeps the stage's exit status"
assert_eq "int-ignored=False" "$(cat "$RA/out")" "AC17 the waited-on stage still takes SIGINT"
_renewed="$(expires_of)"
if [ "${_renewed:-0}" -ge "$((NOW + 60))" ]; then
  pass "AC17 the lease is renewed to now + TTL during the stage"
else
  fail "AC17 the lease is renewed to now + TTL during the stage" "expires=$_renewed now=$NOW"
fi
assert_eq "$(cat "$RA/after")" "$(line_of)" "AC17 nothing renews after _run_agent returns"

# The lease was taken before the stage and expires before the first interval.
NOW="$(date +%s)"
printf 'issue=42 held=%s expires=%s pid=%s\n' "$NOW" "$((NOW + 10))" "$A" > "$LEASE"
run_stage 30
_renewed="$(expires_of)"
if [ "${_renewed:-0}" -ge "$((NOW + 60))" ]; then
  pass "AC15 a lease that expires sooner than one interval is renewed when the wait starts"
else
  fail "AC15 a lease that expires sooner than one interval is renewed when the wait starts" "expires=$_renewed now=$NOW"
fi

# A dead holder's line is never renewed, and `lease prune` treats it as before.
DPID="$(dead_pid)"
printf 'issue=42 held=999985 expires=1001800 pid=%s\n' "$DPID" > "$LEASE"
_before="$(line_of)"
as "$DPID" "$T0" _talos_lease renew 42
assert_exit_code "1" "$RC" "AC17 a dead holder's line is not renewed"
assert_eq "$_before" "$(line_of)" "AC17 the dead holder's line is byte-identical"
export TALOS_NOW="$T0"
OUT="$(bash "$TALOS" lease prune 2>"$ERR")"; RC=$?
unset TALOS_NOW
assert_eq "pruned issue=42" "$OUT" "AC17 lease prune still removes the dead holder's line"

kill "$A" "$B" 2>/dev/null
finish
