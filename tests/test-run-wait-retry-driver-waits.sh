#!/usr/bin/env bash
# test-run-wait-retry-driver-waits.sh -- `talos.sh run --wait-retry` also retries
# the driver's own base-synced and ci-pending waits (#1491). AC ids are the
# spec's. The fixture is talos-run-sections.sh's part 0, `next` and `gate`
# answered by a wrapper $GS/talos.sh (as in tests/test-run-wait-retry.sh).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_wrapH3nLq8TbY5wd'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    echo next >> "$d/journal"
    n="$(grep -c '^next$' "$d/journal")"
    line="$(sed -n "${n}p" "$d/next.seq")"
    printf '%s\n' "${line:-stop reason=end-of-script}"
    exit 0 ;;
  gate)
    if [ -f "$d/merge-after" ] && [ ! -f "$d/gate.out" ]; then
      printf '%s\0%s\0' '' 'pipeline:ready' >&9 || exit 1
      echo verdict=merge
    else
      cat "$d/gate.out"
      [ ! -f "$d/merge-after" ] || rm -f "$d/gate.out"
    fi
    exit 0 ;;
  post-merge) echo checkout=returned; exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_wrapH3nLq8TbY5wd
printf '%s' "$STUB_BODY" > "$GS/pipeline-mergebase.sh"

MERGE='action=merge pr=12 issue=9'
QA='action=dispatch stage=qa pr=12 issue=9'
VAL='action=dispatch stage=validator issue=9'
fx() {  # $@ = the next answers
  reset_stubs; LEASE_RESET
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "merge": {"required_checks": ["ci"]}, "pr": {"draft": false},"roles": {"validator": true, "qa": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900, "qa_mode": "ci"}}'
  printf '%s\n' "$@" > "$STUB_DIR/next.seq"
  printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
}
gate_says() { printf 'verdict=%s\nreason=%s\n' "$1" "$2" > "$STUB_DIR/gate.out"; }
run() { TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --max-iterations 1 "$@"; }
retried() {  # $1 = AC label, $2 = reason
  assert_contains "$(cat "$ERR")" "wait-retry sleep=60 reason=$2 attempt=1" "$1: a wait-retry line names $2"
  assert_contains "$(journal)" "agent validator" "$1: next is asked again and its action routes"
  assert_not_contains "$OUT" "reason=$2" "$1: the retried wait prints no stop line"
}

# The gate's own waits.
fx "$MERGE" "$VAL"; gate_says wait base-synced; run --wait-retry
retried "AC1 gate merge" base-synced
fx "$MERGE" "$VAL"; gate_says wait ci-pending; run --wait-retry
retried "AC2 gate merge" ci-pending

# The pre-QA sync and the driver's CI wait.
fx "$QA" "$VAL"
printf 1 > "$STUB_DIR/pr-mergeable.rc"; printf 'CHANGELOG.md\n' > "$STUB_DIR/conflict-files.out"
echo 'printf 0 > "$d/pr-mergeable.rc"' > "$STUB_DIR/hook.mergebase"
run --wait-retry
retried "AC1 pre-QA sync" base-synced
fx "$QA" "$VAL"; printf 2 > "$STUB_DIR/pr-checks-required.rc"; run --wait-retry
retried "AC2 CI wait" ci-pending

# AC24 (#1689): the driver's own CI wait counts a check with no run at all the same
# way, across the image each retry starts; one that is only pending is not counted.
no_run() {  # $1 = what the checks read says, $2 = next's answer after four of them
  fx "$QA" "$QA" "$QA" "$QA" "${2:-$QA}" "$QA" "$VAL"
  printf 2 > "$STUB_DIR/pr-checks-required.rc"; printf "$1" > "$STUB_DIR/pr-checks-required.err"
  run --wait-retry
}
PENDING='pr-checks-required: pending or missing: ci\n'
NORUN="${PENDING}pr-checks-required: missing: head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ci\\n"   # the stub's pr-head
no_run "$NORUN"
assert_eq "1" "$RC" "AC24 the CI wait on a check with no run ends with exit 1"
assert_contains "$OUT" "stop reason=required-check-missing pr=12 checks=ci" "AC24 the CI wait ends on required-check-missing"
assert_eq "4" "$(grep -c '^wait-retry .*reason=ci-pending .* pr=12 issue=9 checks=ci$' "$ERR")" "AC24 after four waits that name the check"
goes_on() {
  assert_not_contains "$OUT" "required-check-missing" "AC24 control: $1 is not counted"
  assert_contains "$(journal)" "agent validator" "AC24 control: and the run goes on ($1)"
}
no_run "$PENDING"
goes_on "a pending check"
no_run "${NORUN/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb}"
goes_on "a check missing on a commit that is not the known head"
assert_not_contains "$(cat "$ERR")" "checks=ci" "AC24 control: nor is it named missing on the wait line"
no_run "${PENDING}pr-checks-required: missing: ci\\n"
goes_on "a check missing on no named commit"
no_run "${PENDING}$NORUN"
goes_on "a check that was pending earlier in the same wait"
no_run "${NORUN}pr-checks-required: unread: could not read the checks of PR #12\\n$PENDING"
assert_contains "$OUT" "stop reason=state-unavailable" "AC24 an unread GitHub check is not pending CI"
assert_not_contains "$OUT" "required-check-missing" "AC24 an unread check cannot prove a missing run"
assert_eq "30 60 120 240 480" "$(sed -n 's/^wait-retry sleep=\([0-9]*\) reason=checks-unread .*/\1/p' "$ERR" | paste -sd' ' -)" "an unread check is read again five times"
assert_eq "6" "$(journal | grep -c '^vcs pr-checks-required 12$')" "and no more"
assert_not_contains "$(journal)" "agent qa" "an unread check never dispatches QA"
unread_once() {  # $@ = the next answers; the checks are green at their second read
  fx "$@"
  printf 'open\n' > "$STUB_DIR/pr-state.12"
  printf 2 > "$STUB_DIR/pr-checks-required.rc"
  printf 'pr-checks-required: unread: could not read the checks of PR #12\n' > "$STUB_DIR/pr-checks-required.err"
  printf '[ "$(grep -c "^vcs pr-checks-required 12$" "$d/journal")" -lt 2 ] || rm -f "$d/pr-checks-required.rc" "$d/pr-checks-required.err"\n' \
    > "$STUB_DIR/hook.pr-checks-required"
  printf 'PASS: criteria met\n' > "$STUB_DIR/message.qa"
}
unread_once "$QA" "$VAL"
run --wait-retry
assert_eq "2" "$(journal | grep -c '^vcs pr-checks-required 12$')" "a transient unread check is read again" "$OUT $(cat "$ERR")"
assert_contains "$(journal)" "agent qa" "and QA starts on the green answer"

# After that sleep nothing comes from a pass cache: here the cached PR has no block.
unread_once "$QA" "$VAL"
echo 'echo "${TALOS_PASS_CACHE:-live}" >> "$d/cache-seen"' >> "$STUB_DIR/hook.pr-checks-required"
echo '[ -n "${TALOS_PASS_CACHE:-}" ] || printf "open\npipeline:blocked\n" > "$d/pr-state.12"' > "$STUB_DIR/hook.pr-state"
TALOS_PASS_CACHE="$STUB_DIR/pass" run --wait-retry
assert_eq "live" "$(sort -u "$STUB_DIR/cache-seen")" "the checks are read past an inherited pass cache"
assert_not_contains "$(journal)" "agent qa" "a block added during the sleep is seen past the pass cache" "$OUT $(cat "$ERR")"
assert_contains "$(journal)" "agent validator" "and next is asked again"

# Another run takes the lease while the recheck reads: QA is not started beside it.
unread_once "$QA"
start_live_holder other
printf 'printf "issue=9 held=12000 expires=99999 pid=%s\\n" > "%s"\n' "$other" "$LEASE" > "$STUB_DIR/hook.pr-state"
TALOS_NOW=12000 run --wait-retry
assert_not_contains "$(journal)" "agent qa" "no QA on a lease lost during the recheck" "$OUT $(cat "$ERR")"
assert_contains "$OUT" "stop reason=end-of-script" "the run asks next again instead"
assert_contains "$(cat "$LEASE")" "pid=$other" "and the other run keeps its lease"
stop_live_holder "$other"

# The same bound on the ci wait that `next` answers when it could not read the checks.
UNREAD='action=wait reason=ci pr=12 issue=9 state=unread'
unread_sleeps() { sed -n 's/^wait-retry sleep=\([0-9]*\) reason=checks-unread .*/\1/p' "$ERR" | paste -sd' ' -; }
nexts() { journal | grep -c '^next$'; }
fx "$UNREAD" "$UNREAD" "$UNREAD" "$UNREAD" "$UNREAD" "$UNREAD" "$VAL"; run --wait-retry
assert_eq "stop reason=state-unavailable" "$OUT" "next's unread ci wait ends the run after five retries"
assert_eq "1" "$RC" "and that is no clean end"
assert_eq "30 60 120 240 480" "$(unread_sleeps)" "with the backoff of any failed read"
assert_eq "6" "$(nexts)" "and next is not asked a seventh time"
fx "$UNREAD" "$UNREAD" "$VAL"; run --wait-retry
assert_eq "30 60" "$(unread_sleeps)" "a transient unread wait backs off"
assert_contains "$(journal)" "agent validator" "and the run goes on with the next readable answer"
fx "$UNREAD" "$VAL"; run
assert_eq "stop reason=state-unavailable" "$OUT" "without --wait-retry the first unread wait ends the run"
assert_eq "1:" "$(nexts):$(unread_sleeps)" "with no second look and no sleep"
fx "action=wait reason=ci pr=12 issue=9 checks=ci" "$VAL"; run --wait-retry
assert_eq "" "$(unread_sleeps)" "a pending check is not an unread one"
assert_contains "$(cat "$ERR")" "wait-retry sleep=60 reason=ci attempt=1 pr=12 issue=9 checks=ci" "it keeps its ordinary wait"
no_run "$NORUN" "action=wait reason=cap"
goes_on "a row with another wait in between"

# Consecutive driver waits back off; an untargeted run keeps retrying too.
fx "$MERGE" "$MERGE" "$VAL"; gate_says wait base-synced
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_eq "60 120" "$(sed -n 's/^wait-retry sleep=\([0-9]*\) .*/\1/p' "$ERR" | paste -sd' ' -)" "AC1 consecutive driver waits back off 60 then 120"

# ci.parallel_with_qa: the ci-pending QA FAIL mark crosses the retry's exec.
par() {  # $1 = pr-checks-required rc
  fx "$QA" "$QA" "$VAL"
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "merge": {"required_checks": ["ci"]}, "pr": {"draft": true}, "roles": {"validator": true, "qa": true}, "ci": {"parallel_with_qa": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900, "qa_mode": "ci"}}'
  printf 'FAIL: ci-pending check ci was still pending\n' | tee "$STUB_DIR/message.qa.1" > "$STUB_DIR/message.qa.2"
  printf '%s' "$1" > "$STUB_DIR/pr-checks-required.rc"
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  run --wait-retry
}
qas() { journal | grep -c '^agent qa$'; }
par 2
assert_eq "1" "$(qas)" "AC2 CI still pending after a retry: QA is not dispatched again"
par 0
assert_eq "2" "$(qas)" "AC2 a second ci-pending QA FAIL: no third QA"
assert_contains "$OUT" "stop action=wait reason=ci-pending pr=12 issue=9" "AC2 the second ci-pending QA FAIL ends the run"

# Without the flag, and for the waits and verdicts that are not retried.
fx "$MERGE"; gate_says wait base-synced; run
assert_eq "stop verdict=wait reason=base-synced" "$OUT" "AC3 without --wait-retry a base-synced pass ends the run"
fx "$MERGE"; gate_says block forbidden-files; run --wait-retry
assert_eq "stop verdict=block reason=forbidden-files" "$OUT" "AC4 a block verdict still ends the driver"
fx "$MERGE"; gate_says wait approvals-missing; run
assert_eq "stop verdict=wait reason=approvals-missing" "$OUT" "without the flag a gate wait still ends the driver"
fx "$MERGE"; gate_says wait awaiting-human-merge; run --wait-retry
assert_eq "stop verdict=wait reason=awaiting-human-merge" "$OUT" "a human merge decision is never retried"

# AC10: use the verdict shape of the real gate (a draft is a redispatch).
for why in ci-rerun approvals-missing draft-pr conflict-check-unverified; do
  fx "$MERGE" "$MERGE"
  if [ "$why" = draft-pr ]; then gate_says redispatch "$why"; else gate_says wait "$why"; fi
  : > "$STUB_DIR/merge-after"
  run --wait-retry
  assert_eq 1 "$(grep -c "^wait-retry sleep=60 reason=$why attempt=1 pr=12 issue=9$" "$ERR")" "$why: names the wait once"
  assert_eq 1 "$(journal | grep -c '^vcs merge-pr 12 --sha ')" "$why: merges once on the next pass" "$OUT $(cat "$ERR")"
  assert_contains "$OUT" "stop merged pr=12" "$why: the same run completes"
done

fx "$MERGE" "action=dispatch stage=reviewer pr=12 issue=9"
gate_says redispatch stale-approvals
echo stale=reviewer >> "$STUB_DIR/gate.out"
printf 'APPROVED: fresh\n' > "$STUB_DIR/message"
printf '{"labels":[],"state":"open"}' > "$STUB_DIR/view-pr.12"
run --wait-retry
assert_contains "$(cat "$ERR")" "wait-retry sleep=0 reason=stale-approvals attempt=1 pr=12 issue=9" "AC11 stale approval costs no sleep"
assert_contains "$(journal)" "agent reviewer" "AC11 same run re-reviews" "$OUT $(cat "$ERR")"
fx "$MERGE" "$VAL"; gate_says redispatch stale-approvals; run
assert_eq "stop verdict=redispatch reason=stale-approvals" "$OUT" "no re-review without retry"

bad='stop reason=state-unavailable'
fx "$bad detail=list-prs:deadline" "$VAL"; run --wait-retry
assert_contains "$(cat "$ERR")" "wait-retry sleep=30 reason=state-unavailable attempt=1 issue=9" "AC12 one failed read"
assert_contains "$(journal)" "agent validator" "AC12 a transient read does not spend the pass"
fx "$bad" "$bad" "$bad" "$bad" "$bad" "$bad" "$VAL"; run --wait-retry
assert_eq "$bad" "$OUT" "AC12 after six failures the original stop stands"
assert_eq "30 60 120 240 480" "$(sed -n 's/^wait-retry sleep=\([0-9]*\) reason=state-unavailable .*/\1/p' "$ERR" | paste -sd' ' -)" "AC12 exactly five retries"
assert_not_contains "$(journal)" "agent validator" "AC12 no dispatch on missing state"
fx "$bad" "$VAL"; run
assert_eq "$bad" "$OUT" "a failed read ends a run without --wait-retry"

fx "$VAL"
echo 'rm -f "$d/hook.current-user"; exit 4' > "$STUB_DIR/hook.current-user"
printf alice > "$STUB_DIR/current-user"
run --wait-retry
assert_contains "$(cat "$ERR")" "wait-retry sleep=30 reason=identity-unavailable attempt=1 issue=9" "retry the failed identity lookup"
assert_contains "$(journal)" "agent validator" "a fresh identity lets the run continue"
fx "$VAL"
printf 4 > "$STUB_DIR/current-user.rc"
run --wait-retry
assert_eq 6 "$(journal | grep -c '^vcs current-user')" "five identity retries only"
assert_contains "$OUT" "reason=identity-unavailable" "identity still unavailable: original wait"
assert_not_contains "$(journal)" "agent validator" "never bypass an unreadable identity"

fx "$MERGE" "$VAL"
echo 'rm -f "$d/hook.pr-head"; echo "rate-limited reset=1007" >&2; exit 7' > "$STUB_DIR/hook.pr-head"
TALOS_NOW=1000 run --wait-retry
assert_contains "$(cat "$ERR")" "wait-retry sleep=7 reason=rate-limited attempt=1 pr=12 issue=9" "driver waits until the reset"
assert_contains "$(journal)" "agent validator" "run continues after a driver-side rate limit"
# (The provider-quota wait is retried too since #1681: tests/test-run-wait-retry-quota.sh.)

finish
