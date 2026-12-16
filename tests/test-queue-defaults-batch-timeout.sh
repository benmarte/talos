#!/usr/bin/env bash
# test-queue-defaults-batch-timeout.sh -- merge-queue defaults: a candidate holds
# one PR unless merge.queue_batch says more, and an unset merge.queue_timeout_s
# is the p90 of the logged candidate CI durations times
# merge.queue_timeout_factor (3600 with no measurement). One ref-checks-required
# call per 30 s, so calls = limit / 30. No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
# The queue fixture (origin, q_pr, q_cfg, q_reset, qr) is the #946 test's own.
eval "$(sed -n '/^export TALOS_RETRY_SLEEP_SCALE=0$/,/^# pending \[/p' "$TALOS_ROOT/tests/test-merge-queue-timeout-946.sh")"

EVENTS="$SANDBOX/.git/talos/events.jsonl"
# record <seconds>...: the log holds these queue candidate CI durations, written
# by the real hook; $RECORD_REPO moves them to another repo.
record() {
  local _d
  mkdir -p "${EVENTS%/*}"; : > "$EVENTS"
  for _d in "$@"; do
    (cd "$SANDBOX" && bash "$TALOS_ROOT/scripts/pipeline-hooks.sh" post_stage \
      queue_batch_pass orchestrator 41 --duration-s "$_d" </dev/null >/dev/null 2>&1)
  done
  [ -z "${RECORD_REPO:-}" ] || {
    sed 's|"repo": "[^"]*"|"repo": "'"$RECORD_REPO"'"|' "$EVENTS" > "$EVENTS.new"
    mv "$EVENTS.new" "$EVENTS"
  }
}
# waited <label> <calls> <extra merge members> [durations...]: checks stay pending.
waited() {
  local _label="$1" _calls="$2" _extra="$3"
  shift 3
  q_reset; q_pr 11 41 a11.txt x11; q_cfg talos "$_extra"; record "$@"
  printf 2 > "$STUB_DIR/ref-checks-required.rc"; qr
  assert_eq "$_calls|reason=candidate-timeout" "$(jc '^vcs ref-checks-required ')|$(grep -x 'reason=.*' <<< "$OUT")" "$_label"
}
# p90 is 900 s (nine of ten are at or under it; the slowest is not the p90).
P900="100 200 300 400 500 600 700 800 900 5000"

# ── AC1: one PR per candidate by default, three when set ─────────────────────
for c in '11|' '11,12,13|, "queue_batch": 3'; do
  q_reset; q_three; q_cfg talos "${c#*|}"; qr
  first="$(grep -m1 '^candidate=' <<< "$OUT")"
  assert_eq "prs=${c%%|*}" "${first##* }" "AC1 the first candidate holds prs=${c%%|*}"
done

# ── AC2: the limit is p90 x factor ───────────────────────────────────────────
waited "AC2 p90 900 s, default factor 2: 1800 s" 60 "" $P900
waited "AC2 factor 3: 2700 s" 90 ', "queue_timeout_factor": 3' $P900

# ── AC3: no measurement is 3600; an explicit value wins ──────────────────────
waited "AC3 no recorded durations: 3600 s" 120 ""
waited "AC3 only sub-poll durations are no measurement: 3600 s" 120 "" 0 2
waited "AC3 four durations are too few to measure: 3600 s" 120 "" 35 35 35 35
waited "AC2 five fast passes: the limit is floored at 900 s" 30 "" 35 35 35 35 35
RECORD_REPO=other/repo
waited "AC2 another repo's durations are not counted: 3600 s" 120 "" $P900
unset RECORD_REPO
waited "AC3 explicit queue_timeout_s 1200 wins over a measurement" 40 ', "queue_timeout_s": 1200' $P900

finish
