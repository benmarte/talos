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
    printf '%s\n' "${line:-action=wait reason=none}"
    exit 0 ;;
  gate) cat "$d/gate.out"; exit 0 ;;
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
goes_on "a wait whose last read failed"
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
fx "$MERGE"; gate_says wait approvals-missing; run --wait-retry
assert_eq "stop verdict=wait reason=approvals-missing" "$OUT" "AC4 another gate wait still ends the driver"
# (The provider-quota wait is retried too since #1681: tests/test-run-wait-retry-quota.sh.)

finish
