#!/usr/bin/env bash
# test-run-stop-waits-1134.sh -- a `run --stop` request is honoured during the run's
# CI read (#1134), not only at the top of a pass: the read answers pending and the
# run ends `stop reason=stop-requested`: no QA, the lease released, the request left.
# (The driver reads once and never blocks, #1728.)
# Control: a pending check with no request still ends `wait reason=ci-pending`.
# The fixture is tests/test-qa-ci-wait-driver.sh's (talos-run-sections.sh, part 0).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

CW_HEAD="$(printf '%040d' 12)"
CW_QA='{"prs": [{"n": 12, "issue": 9, "head": "'"$CW_HEAD"'", "owner": false, "stage": "qa"}], "pr_total": 1, "ignored": 0, "blocked": [], "queued": [], "held": [], "inflight": [], "owners": [], "capped": []}'
CW_DONE='{"prs": [{"n": 12, "issue": 9, "head": "'"$CW_HEAD"'", "owner": false, "stage": "human-merge"}], "pr_total": 1, "ignored": 0, "blocked": [], "queued": [], "held": [], "inflight": [], "owners": [], "capped": []}'

# cw_fixture <qa_mode> [<ci_wait_s>]: PR 12 (issue 9) at the QA stage, CI not in parallel.
cw_fixture() {
  reset_stubs; LEASE_RESET
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"qa": true}, "ci": {"parallel_with_qa": false}, "merge": {"required_checks": ["test (ubuntu-latest)"]}, "verify": {"qa_mode": "'"$1"'", "timeout_ms": 600000, "ci_wait_s": '"${2:-900}"'}}'
  printf '{"number": 9, "title": "t", "labels": [], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.9"
  printf '%s' "$CW_QA" > "$STUB_DIR/collect.json"
  printf '%s' "$CW_DONE" > "$STUB_DIR/collect.after"
  printf 'PASS: criteria met\n' > "$STUB_DIR/message"
  # A ready PR: the QA draft guard (#1002) asks pr-is-draft before it dispatches QA.
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  printf 'cp "$d/collect.after" "$d/collect.json"\n' > "$STUB_DIR/hook.qa.1"
}
cw_run() { TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 rn --issue 9 --max-iterations 3; }
cw_count() { journal | grep -c "$1"; }
cw_order() { grep -E '^vcs pr-checks-required 12|^ci-green$|^agent qa$' "$STUB_DIR/journal" | tr '\n' '>' | sed 's/>$//'; }

STOPF="$(cd "$(git rev-parse --git-common-dir)" && pwd -P)/talos/run.stop"

# ── AC1: the request arrives during the CI wait ──────────────────────────────
cw_fixture ci
# the stubbed CI read: the request appears during it; still pending (2)
printf '%s\n' 'bash "$d/../gs/talos.sh" run --stop > /dev/null 2>&1; exit 2' > "$STUB_DIR/hook.pr-checks-required"
cw_run
assert_eq "0" "$RC" "AC1 the run exits 0"
assert_contains "$OUT" "stop reason=stop-requested" "AC1 the run ends stop reason=stop-requested"
assert_not_contains "$OUT" "reason=ci-pending" "AC1 not a ci-pending wait"
assert_eq "0" "$(cw_count '^agent qa$')" "AC1 no QA is dispatched"
assert_file_exists "$STOPF" "AC1 the request is left for the other runs (#1696)"
assert_not_contains "$(cat "$LEASE" 2>/dev/null)" "issue=9 " "AC1 the lease is released"

# A request addressed to the run leaves the shared stop file alone.
cw_fixture ci
rm -f "$STOPF"
cat > "$STUB_DIR/hook.pr-checks-required" <<'HOOK'
folder="${TALOS_LANE_STOP%/stop}"
bash "$d/../gs/talos.sh" run --stop "${folder##*/}" >&2
exit 2
HOOK
cw_run
assert_contains "$OUT" "stop reason=stop-requested" "scoped stop interrupts a CI wait"
assert_eq "0" "$(cw_count '^agent qa$')" "a scoped stop dispatches no QA"
assert_file_absent "$STOPF" "a scoped stop does not affect siblings"

# ── control: pending at the budget with no request is still ci-pending ──────
cw_fixture ci
printf 2 > "$STUB_DIR/pr-checks-required.12.rc"
cw_run
assert_contains "$OUT" "wait reason=ci-pending pr=12 issue=9" "control: no request: wait reason=ci-pending as before"
assert_not_contains "$OUT" "stop-requested" "control: no stop-requested without a request"

finish
