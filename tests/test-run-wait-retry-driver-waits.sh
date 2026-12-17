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
assert_contains "$OUT" "stop verdict=wait reason=ci-pending pr=12 issue=9" "AC2 the second ci-pending QA FAIL ends the run"

# Without the flag, and for the waits and verdicts that are not retried.
fx "$MERGE"; gate_says wait base-synced; run
assert_eq "stop verdict=wait reason=base-synced" "$OUT" "AC3 without --wait-retry a base-synced pass ends the run"
fx "$MERGE"; gate_says block forbidden-files; run --wait-retry
assert_eq "stop verdict=block reason=forbidden-files" "$OUT" "AC4 a block verdict still ends the driver"
fx "$MERGE"; gate_says wait approvals-missing; run --wait-retry
assert_eq "stop verdict=wait reason=approvals-missing" "$OUT" "AC4 another gate wait still ends the driver"
fx "$MERGE"; mkdir -p "$SANDBOX/.talos"
printf '{"a": {"reason": "provider-quota", "down_until": "2999-01-01T00:00:00Z"}}' > "$SANDBOX/.talos/providers.json"
run --wait-retry
assert_contains "$OUT" "stop action=wait reason=provider-quota" "AC4 the provider-quota wait still ends the driver"
assert_not_contains "$(cat "$ERR")" "wait-retry" "AC4 and is not retried"

finish
