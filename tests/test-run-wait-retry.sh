#!/usr/bin/env bash
# test-run-wait-retry.sh -- `talos.sh run --wait-retry` / `run.on_wait: retry`
# (#1217): a terminal `action=wait` of the pass loop is not the run's end. The run
# prints nothing for it, sleeps and asks `next` again; a retried pass does not
# count against --max-iterations. The sleep is `retry_after_s` when the wait line
# has one (at most 900 s), else 60 s doubling per consecutive wait up to 900 s,
# back to 60 after a pass that dispatches or merges. Before each sleep one stderr
# line `wait-retry sleep=<s> reason=<r> attempt=<n>`; the sleep runs in 1 s ticks
# (scaled by TALOS_RETRY_SLEEP_SCALE, the fake clock here) and a `run --stop`
# ends it within one tick.
#   AC5 waits then an action: the action routes; the sleeps follow the backoff
#   AC6 run --stop during a sleep ends the run stop reason=stop-requested
#   AC7 without --wait-retry and run.on_wait unset a terminal wait still ends the
#       run at once: no claim file, no wait-retry line
# The fixture is talos-run-sections.sh's part 0 with `next` stubbed by a wrapper
# $GS/talos.sh (as in tests/test-run-lane-claim.sh).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
# The stubbed hooks read stdin: a run here never inherits the caller's.
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_lanewrapK7qXv2Mn'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    printf 'next cwd=%s claim=%s\n' "$(pwd -P)" "$(cat .talos-lane-claim 2>/dev/null)" >> "$d/journal"
    if [ -f "$d/next.block" ]; then
      i=0
      while [ ! -e "$d/release" ] && [ "$i" -lt 600 ]; do sleep 0.1; i=$((i + 1)); done
    fi
    n="$(cat "$d/next.count" 2>/dev/null || echo 0)"; n=$((n + 1)); printf '%s' "$n" > "$d/next.count"
    line="$(sed -n "${n}p" "$d/next.seq")"
    [ -n "$line" ] || line="$(tail -n 1 "$d/next.seq")"
    printf '%s\n' "$line"
    exit 0 ;;
  gate) printf 'verdict=merge\nci_runs=1\n'; exit 0 ;;
  post-merge) printf 'checkout=returned\n'; exit 0 ;;
  run)
    printf 'run pid=%s args=%s claim=%s\n' "$$" "$*" "$(cat .talos-lane-claim 2>/dev/null)" >> "$d/runs" ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_lanewrapK7qXv2Mn

next_count() { grep -c '^next ' "$STUB_DIR/journal" 2>/dev/null; }
sleeps() { sed -n 's/^wait-retry sleep=\([0-9]*\) .*/\1/p' "$ERR" | tr '\n' ' ' | sed 's/ $//'; }
wr_fixture() {  # $1 = the next answers, one per line
  reset_stubs; LEASE_RESET
  printf '%s\n' "$1" > "$STUB_DIR/next.seq"
  printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
}
wait_for() {
  local _n=$(( $1 * 10 )); shift
  while [ "$_n" -gt 0 ]; do "$@" && return 0; sleep 0.1; _n=$((_n - 1)); done
  return 1
}
reap() {
  local _n=$(( $2 * 10 )) _st
  while [ "$_n" -gt 0 ]; do
    _st="$(ps -o stat= -p "$1" 2>/dev/null)"
    case "$_st" in '' | Z*) break ;; esac
    sleep 0.1; _n=$((_n - 1))
  done
  [ "$_n" -gt 0 ] || kill -KILL "$1" 2>/dev/null
  wait "$1" 2>/dev/null; RC=$?
}
DISPATCH='action=dispatch stage=validator issue=9'

# ── AC5: two cap waits, then an action routes on the third pass ─────────────
wr_fixture "action=wait reason=cap
action=wait reason=cap
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_eq "0" "$RC" "AC5 the retrying run exits 0"
assert_eq "3" "$(next_count)" "AC5 next was asked three times: two waits and the action"
assert_contains "$(journal)" "agent validator" "AC5 the action routes on the third pass"
assert_not_contains "$OUT" "action=wait" "AC5 a retried wait prints no stop line"
assert_eq "60 120" "$(sleeps)" "AC5 the sleeps follow the backoff: 60 then 120"
assert_contains "$(cat "$ERR")" "wait-retry sleep=60 reason=cap attempt=1" "AC5 each sleep is named on stderr with its reason and attempt"
assert_contains "$OUT" "stop reason=iterations-exhausted max=1" "AC5 retried passes do not count against --max-iterations"
# retry_after_s overrides the backoff (and is capped at 900).
wr_fixture "action=wait reason=rate-limited retry_after_s=5
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_eq "5" "$(sleeps)" "AC5 a wait carrying retry_after_s=5 sleeps 5"
assert_contains "$(journal)" "agent validator" "AC5 the rate-limited wait is retried, then the action routes"
wr_fixture "action=wait reason=lease retry_after_s=5000
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_eq "900" "$(sleeps)" "AC5 retry_after_s above 900 sleeps 900"
# The backoff doubles to its 900 s cap, and starts again at 60 after a dispatch.
wr_fixture "action=wait reason=cap
action=wait reason=cap
action=wait reason=cap
action=wait reason=cap
action=wait reason=cap
action=wait reason=cap
$DISPATCH
action=wait reason=cap
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 2
assert_eq "60 120 240 480 900 900 60" "$(sleeps)" "AC5 the backoff doubles, caps at 900 and resets to 60 after a dispatch"
# The config key turns it on without the flag.
wr_fixture "action=wait reason=cap
$DISPATCH"
base_cfg ', "run": {"on_wait": "retry"}'
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --max-iterations 1
assert_eq "60" "$(sleeps)" "AC5 run.on_wait: retry retries without the flag"
assert_contains "$(journal)" "agent validator" "AC5 run.on_wait: retry routes the action after the wait"

# ── AC6: run --stop during a sleep ends the run within one tick ─────────────
wr_fixture "action=wait reason=cap"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --wait-retry > "$SANDBOX/out.w" 2> "$SANDBOX/err.w" & PW=$!
wait_for 15 grep -q 'wait-retry sleep=60' "$SANDBOX/err.w"
_t0="$(date +%s)"
bash "$RUN" run --stop > /dev/null 2>&1
reap "$PW" 15
_t1="$(date +%s)"
assert_eq "0" "$RC" "AC6 the stopped run exits 0"
assert_contains "$(cat "$SANDBOX/out.w")" "stop reason=stop-requested" "AC6 run --stop during a wait-retry sleep ends stop reason=stop-requested"
if [ $((_t1 - _t0)) -le 5 ]; then pass "AC6 the run ends within a poll tick of the request, not after its 60 s sleep"
else fail "AC6 the run ends within a poll tick of the request, not after its 60 s sleep" "took $((_t1 - _t0)) s"; fi
assert_eq "1" "$(next_count)" "AC6 no further next after the stop"

# ── AC7: without the opt-ins, a terminal wait ends the run as today ─────────
wr_fixture "action=wait reason=cap
$DISPATCH"
rn --issue 9 --max-iterations 3
assert_eq "0" "$RC" "AC7 a terminal wait exits 0"
assert_eq "stop action=wait reason=cap" "$OUT" "AC7 a terminal wait still ends the run at once with its stop line"
assert_eq "1" "$(next_count)" "AC7 next is asked once"
assert_not_contains "$(cat "$ERR")" "wait-retry" "AC7 no wait-retry line"
assert_eq "" "$(find "$SANDBOX" -name .talos-lane-claim 2>/dev/null)" "AC7 no claim file appears"
wr_fixture "action=wait reason=rate-limited retry_after_s=5"
rn --max-iterations 3
assert_eq "stop action=wait reason=rate-limited retry_after_s=5" "$OUT" "AC7 a rate-limited wait still ends the run at once"
wr_fixture "action=wait reason=none"
base_cfg ', "run": {"on_wait": "exit"}'
rn --max-iterations 3
assert_eq "stop action=wait reason=none" "$OUT" "AC7 run.on_wait: exit keeps the terminal wait"

finish
