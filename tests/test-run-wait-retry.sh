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
# and what no sleep can change (#1689):
#   AC20 a run on one issue ends on a wait only a person can clear
#   AC21 a run on one issue ends when that issue is closed
#   AC23 an untargeted run sends one notice per block and takes the issue again
#   AC24 a required check with no run at all ends a run on one issue after four waits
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
    # next.real: the shipped `next` over collect.json (a run that never ends is cut
    # off at the ninth call); next.hook.<n> moves the state right before call n (the
    # run's own read of it, made earlier in that pass, still has the old one).
    if [ -f "$d/next.hook.$n" ]; then . "$d/next.hook.$n"; [ -z "${TALOS_COLLECT_CACHE:-}" ] || : > "$TALOS_COLLECT_CACHE"; fi
    if [ -f "$d/next.real" ]; then
      [ "$n" -le 8 ] || { echo "stop reason=state-unavailable"; exit 1; }
      exec bash "$(dirname "$0")/talos-real.sh" "$@"
    fi
    # Like real next, publish the collection this scripted action used.
    if [ -n "${TALOS_COLLECT_CACHE:-}" ]; then cp "$d/collect.json" "$TALOS_COLLECT_CACHE"; fi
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
wait_for 15 grep -q 'wait-retry sleep=60' "$SANDBOX/err.w" || fail "AC6 the run reached its retry sleep"
# The driver can only observe a stop after publication. Don't time startup
# of the separate CLI that writes it as part of the polling interval.
assert_eq "stop=requested" "$(bash "$RUN" run --stop 2>/dev/null)" "AC6 the stop request was published"
_t0="$(date +%s)"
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

# ── #1689: a wait that no sleep can end ─────────────────────────────────────
# real_fixture <prs> <blocked> <queued>: the real `next` over this state.
state_json() {
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [%s], "queued": [%s], "held": [], "owners": [], "inflight": [], "capped": []}' "$1" "$2" "$3"
}
real_fixture() {
  wr_fixture "action=wait reason=none"
  : > "$STUB_DIR/next.real"
  state_json "$1" "$2" "$3" > "$STUB_DIR/collect.json"
  printf '{"comments": []}' > "$STUB_DIR/read-comments.12"
}
view9() { printf '{"number": 9, "title": "t", "labels": [%s], "body": "body", "state": "%s"}' "$1" "$2" > "$STUB_DIR/view-issue.9"; }
notices() { journal | grep -c '^notify blocked '; }
PR12='{"n": 12, "issue": 9, "head": "a4f9", "owner": false, "stage": "blocked"}'

for flag in --wait-retry ""; do
  real_fixture "$PR12" '["PR", 12]' ""; view9 "" open
  TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --max-iterations 3 ${flag:+"$flag"}
  assert_eq "0" "$RC" "AC20 ${flag:-no flag}: the run exits 0" "$(cat "$ERR")"
  assert_contains "$OUT" "stop action=wait reason=blocked issue=9 pr=12 on=pr" "AC20 ${flag:-no flag}: the run ends and names issue, PR and where the label is"
  assert_eq "" "$(sleeps)" "AC20 ${flag:-no flag}: without a sleep"
  assert_contains "$(cat "$ERR")" "pipeline:blocked on PR 12" "AC20 ${flag:-no flag}: stderr names the label and the PR"
  assert_contains "$(cat "$ERR")" "talos.sh run --issue 9" "AC20 ${flag:-no flag}: and the command to run then"
done
real_fixture "$PR12" '["PR", 12]' ""; view9 "" closed
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_contains "$OUT" "stop reason=issue-closed issue=9" "closure takes precedence over a blocked fix"
assert_not_contains "$(journal)" "vcs read-comments 12" "a closed issue does not enter blocked-finding recovery"
assert_not_contains "$(journal)" "vcs label-pr 12" "recovery does not relabel a closed issue's PR"
# Controls: a wait that is not known to need a person is still slept on.
wr_fixture "action=wait reason=blocked issue=9 pr=12 hint=draft-unread
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_contains "$(cat "$ERR")" "wait-retry sleep=60 reason=blocked attempt=1 issue=9 pr=12 hint=draft-unread" "AC20 control: an unreadable draft state is retried, and the line repeats its keys"
assert_contains "$(journal)" "agent validator" "AC20 control: and the next answer routes"

real_fixture "" "" ""; view9 "" closed
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 3
assert_eq "0" "$RC" "AC21 the run on a closed issue exits 0" "$(cat "$ERR")"
assert_contains "$OUT" "stop reason=issue-closed issue=9" "AC21 the run on a closed issue ends on issue-closed"
assert_eq "" "$(sleeps)" "AC21 without a sleep"
real_fixture "" "" ""; view9 "" open
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 3
assert_contains "$OUT" "stop action=wait reason=none hint=add-label:pipeline:ready" "AC21 an open issue without its label ends on the hint next gives"
assert_eq "" "$(sleeps)" "AC21 and it does not sleep either"

# Issue 5 is blocked for three waits; the label is gone before the fourth `next`.
real_fixture "" '["issue", 5]' ""
printf '{"number": 5, "title": "t", "labels": [{"name": "pipeline:ready"}], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.5"
state_json "" "" 5 > "$STUB_DIR/cleared.json"
printf 'cp "$d/cleared.json" "$d/collect.json"\n' > "$STUB_DIR/next.hook.4"
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_eq "60 120 240" "$(sleeps)" "AC23 the untargeted run sleeps while only a blocked issue is left" "$(cat "$ERR")"
assert_contains "$(cat "$ERR")" "reason=owner attempt=3 issue=5 on=issue" "AC23 each wait names the issue"
assert_eq "1" "$(notices)" "AC23 three waits send one notice" "$(journal)"
assert_contains "$(journal)" "notify blocked #5 " "AC23 the notice names the issue"
assert_contains "$(journal)" "agent validator" "AC23 the issue is dispatched once the label is gone"

# Two blocks are two notices. Issue 5 is unblocked while the run works on issue 9 and
# is blocked again before the next idle wait: that is a new block, told again.
both='["issue", 5], ["issue", 8]'
wr_fixture "action=wait reason=owner issue=5 on=issue also=8
action=wait reason=owner issue=5 on=issue also=8
$DISPATCH
action=wait reason=owner issue=5 on=issue also=8
$DISPATCH"
state_json "" "$both" 9 > "$STUB_DIR/collect.json"
state_json "" "$both" 9 > "$STUB_DIR/both.json"
state_json "" '["issue", 8]' 9 > "$STUB_DIR/one.json"
printf 'cp "$d/one.json" "$d/collect.json"\n' > "$STUB_DIR/next.hook.3"
printf 'cp "$d/both.json" "$d/collect.json"\n' > "$STUB_DIR/next.hook.4"
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 2
assert_eq "2" "$(journal | grep -c '^notify blocked #5 .* 5$')" "AC23 issue 5 is told on its own, and again after it was unblocked in between" "$(journal)"
assert_eq "1" "$(journal | grep -c '^notify blocked #8 .* 8$')" "AC23 issue 8, blocked all along, is told once, on its own"
# A design that cannot go on is not in the state: work on another issue does not end it.
DESIGN='action=wait reason=blocked issue=5 on=issue hint=design'
wr_fixture "$DESIGN
$DESIGN
$DISPATCH
$DESIGN
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 2
assert_eq "1" "$(notices)" "AC23 a blocked design is told once" "$(journal)"

MISSING='action=wait reason=ci pr=12 issue=9 state=missing head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa checks=build, test (ubuntu-latest)'
wr_fixture "$MISSING"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_eq "1" "$RC" "AC24 a check that never appears ends the run with exit 1"
assert_eq "60 120 240 480" "$(sleeps)" "AC24 after four waits"
assert_eq "4" "$(grep -c '^wait-retry .* checks=build, test (ubuntu-latest)$' "$ERR")" "AC24 each wait line names the checks"
assert_contains "$OUT" "stop reason=required-check-missing pr=12 checks=build, test (ubuntu-latest)" "AC24 the end names the PR and the checks"
# Controls: a new head starts the count again; pending and unread never count.
wr_fixture "$MISSING
$MISSING
$MISSING
$MISSING
${MISSING/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb}
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_not_contains "$OUT" "required-check-missing" "AC24 control: a new head starts the count again"
assert_contains "$(journal)" "agent validator" "AC24 control: and the run goes on"
wr_fixture "action=wait reason=ci pr=12 issue=9 checks=build
action=wait reason=ci pr=12 issue=9 checks=build
action=wait reason=ci pr=12 issue=9 state=unread
action=wait reason=ci pr=12 issue=9 state=unread
action=wait reason=ci pr=12 issue=9 checks=build
$DISPATCH"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_not_contains "$OUT" "required-check-missing" "AC24 control: a pending or unreadable check is never called missing"
assert_contains "$(journal)" "agent validator" "AC24 control: and its run goes on"
# Only waits in a row count: anything seen in between starts again.
for between in "action=wait reason=ci pr=12 issue=9 checks=build" "action=wait reason=ci pr=12 issue=9 state=unread" \
  "action=wait reason=rate-limited retry_after_s=5" "action=wait reason=cap"; do
  wr_fixture "$MISSING
$MISSING
$MISSING
$MISSING
$between
$MISSING
$DISPATCH"
  TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
  assert_not_contains "$OUT" "required-check-missing" "AC24 control: \"$between\" in between starts the count again"
  assert_contains "$(journal)" "agent validator" "AC24 control: and the run goes on"
done

finish
