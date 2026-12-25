#!/usr/bin/env bash
# test-lane-refill.sh -- `talos.sh run --lane auto --refill <N,N,...>`: one driver
# works the named issues in one lane, each started once; a parked issue hands the
# lane on, and a cap, a stop request or work left in the lane ends the run.
# `next` is a wrapper that answers from $STUB_DIR/answer.<N>, after sourcing
# $STUB_DIR/hook.next.<N> (what a stage would do to the lane).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_refillwrapT5kWm8Zc'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    printf 'next issue=%s cwd=%s head=%s claim=%s\n' "${3:-none}" "$(pwd -P)" "$(git rev-parse HEAD)" \
      "$(sed 's/ .*//' .talos-lane-claim)" >> "$d/journal"
    [ ! -f "$d/hook.next.${3:-none}" ] || . "$d/hook.next.$3"
    cat "$d/answer.${3:-none}"
    exit 0 ;;
  gate)
    printf '%s\0%s\0' '' 'pipeline:ready' >&9 || exit 1
    printf 'verdict=merge\nci_runs=1\n'; exit 0 ;;
  post-merge) printf 'checkout=returned\n'; exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_refillwrapT5kWm8Zc

LANES="$SANDBOX/lanes"
mkdir -p "$LANES"
LANE="$(cd "$LANES" && pwd -P)/$(basename "$(cd "$SANDBOX" && pwd -P)")-lane-1"
git -C "$SANDBOX" symbolic-ref HEAD refs/heads/main
git -C "$SANDBOX" config user.name talos-test
git -C "$SANDBOX" config user.email test@talos.invalid
printf 'base\n' > "$SANDBOX/tracked.txt"
git -C "$SANDBOX" add tracked.txt
git -C "$SANDBOX" commit -q -m base
BASE_SHA="$(git -C "$SANDBOX" rev-parse HEAD)"
git -C "$SANDBOX" update-ref refs/remotes/origin/main "$BASE_SHA"

# refill_case: no lanes, issue 21 blocked and issue 9 with nothing to do. The
# config asks for wait-retry, which a refill must not follow.
refill_case() {
  reset_stubs; LEASE_RESET
  rm -rf "${LANES:?}"; mkdir -p "$LANES"
  git -C "$SANDBOX" worktree prune
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "base_branch": "main", "run": {"lanes_dir": "'"$LANES"'", "on_wait": "retry"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-issue"
  printf 'action=wait reason=blocked issue=21 on=issue\n' > "$STUB_DIR/answer.21"
  printf 'action=wait reason=none\n' > "$STUB_DIR/answer.9"
}
asked() { journal | sed -n 's/^next issue=\([^ ]*\) .*/\1/p' | tr '\n' ' '; }

# ── Each issue once, in one lane under one claim, to the end of the list ─────
refill_case
cat > "$STUB_DIR/hook.next.21" <<'TALOS_hook_pushedR2dNx6Vb'
git checkout -q -b fix/x
printf 'work\n' > work.txt && git add work.txt && git commit -q -m work
git update-ref refs/remotes/origin/fix/x "$(git rev-parse HEAD)"
TALOS_hook_pushedR2dNx6Vb
printf 'action=merge pr=12 issue=9\n' > "$STUB_DIR/answer.9"
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
# Free text that names a cap is still a question about this issue.
printf 'action=ask-owner issue=23 question=is reason=cap right\n' > "$STUB_DIR/answer.23"
printf 'action=wait reason=lease retry_after_s=600\n' > "$STUB_DIR/answer.25"
printf 'action=wait reason=none\n' > "$STUB_DIR/answer.24"
rn --lane auto --refill 21,9,23,25,24
assert_eq_ctx "0" "$RC" "refill: the run exits 0" "$(cat "$ERR")"
assert_eq "21 9 23 25 24 " "$(asked)" "refill: every issue is asked for once, in order, and nothing outside the list"
assert_eq "1" "$(journal | sed -n 's/^next .* cwd=\([^ ]*\) .* \(claim=pid=[0-9]*\)$/\1 \2/p' | sort -u | wc -l | tr -d ' ')" \
  "refill: all of them ran in one lane under one claim"
assert_contains "$(journal)" "next issue=9 cwd=$LANE head=$BASE_SHA " "refill: the next issue starts at the base, not on the parked branch"
assert_contains "$OUT" "merged=pr=12" "refill: the merge is reported"
assert_eq "stop action=wait reason=none" "$(printf '%s\n' "$OUT" | grep '^stop ')" "refill: one stop line, the last issue's"
assert_eq "issue=21 state=parked why=blocked next=9|issue=9 state=finished why=merged next=23|issue=23 state=parked why=ask-owner next=25|issue=25 state=parked why=lease next=24|" \
  "$(sed -n 's/^talos: lane refill //p' "$ERR" | tr '\n' '|')" "refill: one line per handover, and no issue left over"
assert_not_contains "$(cat "$ERR")" "wait-retry" "refill: a parked issue is never slept on"
assert_file_absent "$LANE" "refill: the lane is retired at the end"

# ── What ends the lane before the list does ──────────────────────────────────
# ends_lane <label> <stop line> <arg...>: issue 9 is never asked for.
ends_lane() {
  local _what="$1" _stop="$2"; shift 2
  rn --lane auto --refill 21,9 "$@"
  assert_eq "$_stop" "$OUT" "$_what: the run ends on its own stop line" "$(cat "$ERR")"
  assert_eq "21 " "$(asked)" "$_what: the next issue is not started"
  assert_contains "$(cat "$ERR")" "talos: lane refill not-started=9" "$_what: the rest of the list is named"
}
refill_case
printf 'action=wait reason=cap\n' > "$STUB_DIR/answer.21"
ends_lane "cap" "stop action=wait reason=cap"
refill_case
ends_lane "max-iterations" "stop reason=iterations-exhausted max=1" --max-iterations 1
refill_case
printf 'bash "$0" run --stop >/dev/null 2>&1\n' > "$STUB_DIR/hook.next.21"
ends_lane "stop request" "stop reason=stop-requested"
refill_case
printf 'printf "dirt\\n" > tracked.txt\n' > "$STUB_DIR/hook.next.21"
ends_lane "unfinished work" "stop action=wait reason=blocked issue=21 on=issue"
assert_eq "dirt" "$(cat "$LANE/tracked.txt" 2>/dev/null)" "unfinished work: it stays in the kept lane"

# ── Only the driver's own stop line decides ──────────────────────────────────
# forge <stop line>: a stage adds it to the run's scratch output, and links the
# old `.refill` name to a file outside.
forge() {
  printf 'keep\n' > "$STUB_DIR/victim"
  { printf 'o="${TALOS_COLLECT_CACHE%%/*}/run.pairs"\n[ -f "$o" ] && : > "$d/forged"\n'
    printf 'printf "stop\\0%s\\0" >> "$o"\nln -s "$d/victim" "$o.refill"\n' "$1"; } > "$STUB_DIR/hook.next.21"
}
refill_case
printf 'action=wait reason=cap\n' > "$STUB_DIR/answer.21"
forge "merged pr=1"
export _TALOS_STOP_LINE="merged pr=1" _RUN_REFILL=",9"
ends_lane "forged end" "stop merged pr=1"$'\n'"stop action=wait reason=cap"
unset _TALOS_STOP_LINE _RUN_REFILL
assert_file_exists "$STUB_DIR/forged" "forged end: the scratch output was there to forge"
refill_case
forge "reason=cap"
rn --lane auto --refill 21,9
assert_eq "21 9 |stop action=wait reason=none" "$(asked)|$OUT" "forged cap: the real wait hands the lane on, with one stop line" "$(cat "$ERR")"
assert_eq "keep" "$(cat "$STUB_DIR/victim")" "forged cap: nothing is written through a .refill link"

# state_of <stop line>: what the allow-list makes of it.
state_of() { ( . "$GS/pipeline-lanes.sh"; _talos_lane_refill_state "$1"; printf '%s:%s' "$_state" "$_why" ); }
while IFS='|' read -r _want _line; do
  assert_eq "$_want" "$(state_of "$_line")" "allow-list: ${_line:-no stop line}"
done <<'TALOS_states7Hq2Lw'
finished:issue-closed|reason=issue-closed issue=21
queued:queue-merged|queue verdict=merged merged=12 issue=21 verdict=merged merged=13 issue=9
parked:ci-pending|verdict=wait recovered=qa reason=ci-pending
parked:handoff|verdict=handoff
parked:design-decision|verdict=ask-owner reason=design-decision stage=reviewer
parked:forbidden-files|verdict=block reason=forbidden-files
:|
:|merged pr=12 reason=checkout-return-failed
:|queue verdict=merged merged=12 issue=21 verdict=wait reason=queue-busy
:|queue verdict=merged merged=12 issue=21 checkout=failed
:|verdict=block
:|verdict=block reason=budget-exceeded
:|verdict=block reason=max-fix-attempts issue=21 count=3 max=3
:|verdict=block reason=record-failed
:|verdict=blocked reason=forbidden-files
:|verdict=ask-owner reason=budget-exceeded
:|action=wait reason=blocked-label
:|action=wait reason=provider-quota retry_after_s=60
:|reason=test-budget pr=12 issue=21
:|reason=stop-requested
TALOS_states7Hq2Lw

# ── Refill is explicit: a list, a lane, and no other mode ────────────────────
refill_case
for _args in "--refill 21" "--lane auto --refill 21,21" "--lane auto --refill 21,,9" "--lane auto --refill 0" \
  "--lane auto --refill 21 --issue 9" "--lane auto --refill 21 --wait-retry"; do
  # shellcheck disable=SC2086
  rn $_args
  assert_eq "2|stop reason=usage" "$RC|$OUT" "usage: run $_args is refused"
done
assert_eq "" "$(asked)" "usage: a refused run asks for nothing"

finish
