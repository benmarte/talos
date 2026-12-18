#!/usr/bin/env bash
# test-base-protection-rulesets.sh -- `pipeline-vcs.sh base-protection` on a branch
# that a ruleset protects with no classic protection: GitHub's 404 "Branch not
# protected" on the classic required-checks read is no classic protection, and the
# verb goes on to the rules read. Every other failure stays unreadable (exit 2,
# nothing on stdout). Both GitHub transports (gh and curl legs), stubbed.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export TALOS_RETRY_SLEEP_SCALE=0
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
ERR="$SANDBOX/bp.err"

bp() {  # <leg> <canned answers, one per line>
  github_leg "$1"
  printf '%s\n' "$2" > "$CURL_QUEUE"
  : > "$CURL_LOG"
  OUT="$(bash "$VCS" base-protection main 2>"$ERR" </dev/null)"; RC=$?
}
BR='{"name":"main","protected":true}'
BNP='404:{"message":"Branch not protected","documentation_url":"https://docs.github.com/rest/branches/branch-protection#get-status-checks-protection","status":"404"}'
RULES='[{"type":"required_status_checks","ruleset_id":7,"parameters":{"required_status_checks":[{"context":"ci"}]}}]'
CLASSIC='{"strict":true,"contexts":["ci"],"checks":[{"context":"ci"}]}'
for leg in gh curl; do
  bp "$leg" "$BR
$BNP
$RULES
{\"permissions\":{\"admin\":false}}"
  assert_eq "checks|1" "$OUT|$RC" "AC9 $leg: a ruleset-only branch requiring checks, not an admin: checks"
  assert_not_contains "$(cat "$ERR")" "HTTP 404" "AC9 $leg: the Branch not protected 404 leaves no HTTP 404 line"

  bp "$leg" "$BR
$BNP
[{\"type\":\"pull_request\",\"ruleset_id\":7,\"parameters\":{}}]"
  assert_eq "open|0" "$OUT|$RC" "AC10 $leg: a ruleset with no required_status_checks rule: open"

  bp "$leg" "$BR
$BNP
$RULES
{\"permissions\":{\"admin\":true}}
{\"bypass_actors\":[{\"actor_id\":5,\"actor_type\":\"RepositoryRole\",\"bypass_mode\":\"always\"}]}"
  assert_eq "checks-bypass|1" "$OUT|$RC" "AC11 $leg: the admin role bypasses the ruleset, an admin user: checks-bypass"

  bp "$leg" "$BR
500:{\"message\":\"Server Error\"}"
  assert_eq "|2" "$OUT|$RC" "AC12 $leg: a 500 on the classic read exits 2 with nothing on stdout"
  assert_not_contains "$(cat "$CURL_LOG")" "rules/branches" "AC12 $leg: the rules endpoint is never read after a 500"

  bp "$leg" "$BR
403:{\"message\":\"Resource not accessible by integration\"}"
  assert_eq "|2" "$OUT|$RC" "AC13 $leg: a 403 refusal on the classic read exits 2"

  bp "$leg" "$BR
404:{\"message\":\"Not Found\"}"
  assert_eq "|2" "$OUT|$RC" "AC14 $leg: a 404 Not Found on the classic read exits 2"
  bp "$leg" "$BR
404:not json"
  assert_eq "|2" "$OUT|$RC" "AC14 $leg: a 404 whose body is not JSON exits 2"

  bp "$leg" "$BR
$BNP
500:{\"message\":\"Server Error\"}"
  assert_eq "|2" "$OUT|$RC" "AC15 $leg: an unreadable rules read after Branch not protected exits 2"

  bp "$leg" "$BR
$CLASSIC
{\"permissions\":{\"admin\":true}}
$BNP"
  assert_eq "checks|1" "$OUT|$RC" "AC16 $leg: enforce_admins answering Branch not protected reads checks"

  bp "$leg" "$BR
$CLASSIC
{\"permissions\":{\"admin\":false}}"
  assert_eq "checks|1" "$OUT|$RC" "AC17 $leg: classic protection requiring a check, not an admin: checks"
done

finish
