#!/usr/bin/env bash
# A runner can only report its own judgment. The driver owns all writes and CI.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_STAGE_RESULTS=1 TALOS_VERIFY_ENV_ID=local-test TALOS_RETRY_SLEEP_SCALE=0
A=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
B=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
origin="$SANDBOX/base.git"
git init -q --bare "$origin" || exit 1
git remote set-url origin "$origin" || exit 1
git -c user.name=test -c user.email=test@example.invalid commit --allow-empty -qm base || exit 1
git push -q origin HEAD:refs/heads/main || exit 1
fixture() {
  reset_stubs; LEASE_RESET
  cfg_json '{"vcs":{"provider":"github"},"base_branch":"main","pr":{"draft":true},"merge":{"required_checks":["test"]},"ci":{"parallel_with_qa":true},"verify":{"qa_mode":"ci","ci_wait_s":'"${3:-900}"',"timeout_ms":600000}}'
  draft_collect "$1"; draft_ready
  printf 'open\n' > "$STUB_DIR/pr-state.12"
  printf '{"number":9,"body":"- [ ] AC1 the suite is green (prose: fixture)","labels":[{"name":"pipeline:ready"}],"state":"open"}' > "$STUB_DIR/view-issue.9"
  printf '%s' "$A" > "$STUB_DIR/pr-head.12"
  printf '{"labels":[],"state":"open"}' > "$STUB_DIR/view-pr.12"
  printf '{"comments":[]}' > "$STUB_DIR/read-comments.12"
  printf 'bot' > "$STUB_DIR/current-user"
  printf '%s' "$2" > "$STUB_DIR/answer"
  cat > "$STUB_DIR/hook.$1.1" <<'HOOK'
[ "${TALOS_RESULT_READONLY:-}" = 1 ] || exit 8
[ -z "${TALOS_CHANGE_KEY:-}" ] || exit 9
cp "$d/agent.stdin" "$d/request"
# Coverage is a review role's line; QA's evidence is its fingerprint, unfiltered.
cov=",\"Coverage $TALOS_DISPATCH_SHA | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload\""
[ "$role" != qa ] || cov=""
printf '{"version":1,"role":"%s","dispatch":"%s","head":"%s","verdict":"%s","summary":"checked the parser","evidence":["src/app:2 AC1 observed the expected status","- [Important] src/app:2 — wrong status [cause=status-code; fix=return-code; test=bad-status]"%s]}\n' "$role" "$TALOS_DISPATCH_ID" "$TALOS_DISPATCH_SHA" "$(cat "$d/answer")" "$cov"
HOOK
}
run_one() { TALOS_NOW=12000 TALOS_LEASE_TTL_S=1800 rn --issue 9 --max-iterations 1; }
summary() { grep -E '^(vcs (pr-checks-required 12$|post-approval|post-verdict)|agent )' "$STUB_DIR/journal" | awk '{print $2}' | paste -sd, -; }
fixture qa PASS
run_one
assert_eq 'qa,pr-checks-required,post-approval' "$(summary)" 'one local QA result survives a green CI wait' "$OUT $(cat "$ERR")"
assert_not_contains "$(cat "$STUB_DIR/request")" 'pr-checks-required 12 --wait' 'QA receives no polling task'
assert_contains "$(journal)" 'post_stage qa qa 9 --pr 12' 'driver records the accepted decision'
assert_eq 'started,write,applied' "$(journal | awk '/^hooks stage_effect qa 9 12 approval /{print $7} /^vcs post-approval /{print "write"}' | paste -sd, -)" 'receipt brackets the provider write'
fixture reviewer RESTAMP_PASS
run_one
assert_eq reviewer "$(summary)" 'a first pass cannot claim a delta approval'
assert_not_contains "$(journal)" 'hooks stage_effect' 'invalid verdict creates no write receipts'
fixture reviewer BLOCKED
run_one
assert_contains "$(journal)" 'stage_effect reviewer 9 12 blocked applied' 'accepted blocked judgment stops without approval'
assert_not_contains "$(journal)" 'vcs post-approval' 'blocked never stamps'
# Pending CI: the result is held in this run for up to verify.ci_wait_s.
held() {  # held <ci_wait_s> [<what happens at the second read of the checks>]
  fixture qa PASS "$1"
  printf 2 > "$STUB_DIR/pr-checks-required.12.rc"
  printf 'pr-checks-required: pending or missing: test\n' > "$STUB_DIR/pr-checks-required.12.err"
  printf 'if [ "$(grep -c "^vcs pr-checks-required 12$" "$d/journal")" -eq 2 ]; then\n%s\nfi\n' "${2:-:}" \
    > "$STUB_DIR/hook.pr-checks-required"
}
GREEN='printf 0 > "$d/pr-checks-required.12.rc"; : > "$d/pr-checks-required.12.err"'
held 45
run_one
assert_eq 'qa,pr-checks-required,pr-checks-required,pr-checks-required' "$(summary)" 'pending CI is read at 0, 30 and 45 s, with no second QA, block or approval' "$OUT $(cat "$ERR")"
assert_contains "$OUT" 'stop action=wait reason=ci-pending pr=12 issue=9' 'driver reports the check still pending at the limit'
assert_not_contains "$(journal)" 'record-attempt' 'waiting is not a defect'
assert_not_contains "$(cat "$LEASE" 2>/dev/null)" 'issue=9 ' 'the lease is free after the limit'

held 900 "$GREEN"
mkdir -p "$SANDBOX/ticks"
printf '#!/bin/bash\n[ "$1" = 0.001 ] || exec /bin/sleep "$@"\ngrep -q "^issue=9 " "%s" && echo leased >> "%s"\ngrep -q qa-pending "%s"/.git/talos/ci-*/12 || echo unrecorded >> "%s"\necho tick >> "%s"\n' \
  "$LEASE" "$STUB_DIR/ticks" "$SANDBOX" "$STUB_DIR/ticks" "$STUB_DIR/ticks" > "$SANDBOX/ticks/sleep"
chmod +x "$SANDBOX/ticks/sleep"
PATH="$SANDBOX/ticks:$PATH" TALOS_RETRY_SLEEP_SCALE=0.001 run_one
assert_eq 'qa,pr-checks-required,pr-checks-required,post-approval' "$(summary)" 'a held QA result is approved once CI turns green' "$OUT $(cat "$ERR")"
assert_eq tick "$(sort -u "$STUB_DIR/ticks" | paste -sd, -)" 'the wait sleeps without the lease, behind a wait record'

held 900 'printf 1 > "$d/pr-checks-required.12.rc"; printf "pr-checks-required: failed: test\n" > "$d/pr-checks-required.12.err"'
printf 'https://github.com/acme/widget/pull/12\n' > "$STUB_DIR/message.developer"
run_one
assert_not_contains "$(journal)" 'vcs post-approval' 'CI that turns red during the wait never approves'
assert_contains "$(journal)" 'vcs post-verdict 12 qa --fail' 'and the red check is the verdict' "$OUT $(cat "$ERR")"

# CI is green at the second read, but what the result stands on has changed.
while IFS='|' read -r what change <&3; do
  held 900 "$GREEN; $change"
  run_one
  assert_eq 'qa,pr-checks-required,pr-checks-required' "$(summary)" "a held result is dropped when $what" "$OUT $(cat "$ERR")"
done 3<<ROWS
the head moves|printf $B > "\$d/pr-head.12"
the PR is closed|echo closed > "\$d/pr-state.12"
the PR is blocked|printf 'open\npipeline:blocked\n' > "\$d/pr-state.12"
its state cannot be read|printf 1 > "\$d/pr-state.12.rc"
the spec changes|printf '{"number":9,"body":"a newer spec","labels":[],"state":"open"}' > "\$d/view-issue.9"
the policy changes|printf '{}' > "\$PIPELINE_CONFIG"
the stamp is replaced|echo replaced > .git/talos/stage-start/qa-pr12
a stop is requested|printf 9000000000000000000 > .git/talos/run.stop
ROWS
assert_contains "$OUT" 'stop reason=stop-requested' 'a stop request ends the wait'
rm -f "${SANDBOX:?}/.git/talos/run.stop"

# Another lane took the only slot during the wait: it keeps it.
held 45
start_live_holder other
printf '[ -f "$d/taken" ] || { echo "issue=10 held=12000 expires=99999 pid=%s" >> "%s"; : > "$d/taken"; }\n' "$other" "$LEASE" \
  > "$STUB_DIR/hook.pr-checks-required"
run_one
assert_eq 'qa,pr-checks-required' "$(summary)" 'no read and no approval while the cap is full' "$OUT $(cat "$ERR")"
assert_contains "$(cat "$LEASE")" 'issue=10 ' "the other lane's lease is left alone"
stop_live_holder "$other"

UNREAD='printf "pr-checks-required: unread: could not read the checks of PR #12\n" > "$d/pr-checks-required.12.err"'
held 900 "$UNREAD"
run_one
assert_eq 'qa,pr-checks-required,pr-checks-required' "$(summary)" 'an unread check approves nothing'
assert_contains "$OUT" 'stop reason=state-unavailable' 'and without --wait-retry ends the run'
held 900 "$UNREAD"
printf 'if [ "$(grep -c "^vcs pr-checks-required 12$" "$d/journal")" -eq 3 ]; then %s; fi\n' "$GREEN" >> "$STUB_DIR/hook.pr-checks-required"
TALOS_NOW=12000 TALOS_LEASE_TTL_S=1800 rn --issue 9 --max-iterations 1 --wait-retry
assert_eq 'qa,pr-checks-required,pr-checks-required,pr-checks-required,post-approval' "$(summary)" 'under --wait-retry a transient unread check does not cost the result' "$OUT $(cat "$ERR")"
assert_eq 1 "$(grep -c '^wait-retry sleep=30 reason=checks-unread attempt=1 pr=12 issue=9$' "$ERR")" 'the retry is named once'
held 45 "$UNREAD"
TALOS_NOW=12000 TALOS_LEASE_TTL_S=1800 rn --issue 9 --max-iterations 1 --wait-retry
assert_eq 'qa,pr-checks-required,pr-checks-required,pr-checks-required' "$(summary)" 'unread retries of a held result stay inside verify.ci_wait_s' "$OUT $(cat "$ERR")"
assert_contains "$OUT" 'stop reason=state-unavailable' 'an unread check at the limit is not a pending one'
fixture qa PASS
printf 1 > "$STUB_DIR/pr-checks-required.12.rc"
printf 'pr-checks-required: failed: test\n' > "$STUB_DIR/pr-checks-required.12.err"
printf 'https://github.com/acme/widget/pull/12\n' > "$STUB_DIR/message.developer"
run_one
# The fix prompt checks for failure logs; the unchanged head then requires a
# fresh red check before escalating to the owner.
assert_eq 'qa,pr-checks-required,post-verdict,pr-checks-required,developer,pr-checks-required' "$(summary)" 'red CI overrides a local pass, without another QA dispatch' "$OUT $(cat "$ERR")"
assert_contains "$OUT" 'verdict=ask-owner reason=ci-still-red pr=12 issue=9' 'the unchanged red head escalates after one fix round'
fixture qa PASS
printf 'printf %s > "$d/pr-head.12"\n' "$B" > "$STUB_DIR/hook.pr-checks-required"
run_one
assert_eq 'qa,pr-checks-required' "$(summary)" 'no write for a head changed during CI'
assert_contains "$(cat "$ERR")" 'head-moved' 'the earlier result is rejected'
fixture qa FAIL
cp "$STUB_DIR/hook.qa.1" "$STUB_DIR/hook.qa.2"
printf 'https://github.com/acme/widget/pull/12\nupdated the parser\n' > "$STUB_DIR/message.developer"
printf 'printf %s > "$d/pr-head.12"\n' "$B" > "$STUB_DIR/hook.developer.1"
TALOS_NOW=12000 TALOS_LEASE_TTL_S=1800 rn --issue 9 --max-iterations 3
assert_contains "$OUT" 'reason=non-converging role=qa' 'identical failure evidence across revisions stops another fix round'
assert_eq '1' "$(journal | grep -c '^agent developer$')" 'the duplicate finding costs no second developer dispatch'
fixture reviewer APPROVED
printf '%s\n' 'printf "{}" > "$PIPELINE_CONFIG"' >> "$STUB_DIR/hook.reviewer.1"
run_one
assert_eq reviewer "$(summary)" 'a changed policy invalidates the decision'
assert_contains "$OUT" 'stop reason=config-unreadable' 'the driver refuses a changed project before accepting a result'
assert_contains "$(cat "$ERR")" 'run-policy-input-changed' 'the policy guard explains why the run needs a restart'
fixture reviewer APPROVED
printf '%s\n' 'printf "{\"body\":\"a newer spec\"}" > "$d/view-issue.9"' >> "$STUB_DIR/hook.reviewer.1"
run_one
assert_eq reviewer "$(summary)" 'no write for a changed spec'
assert_contains "$(cat "$ERR")" 'result-inputs-changed' 'spec drift is explicit'
fixture security APPROVED
run_one
assert_contains "$(cat "$ERR")" 'invalid-result' 'an approval from the wrong verdict vocabulary is refused'
assert_eq security "$(summary)" 'no inference from prose after invalid JSON verdict'
fixture reviewer APPROVED
printf '%s\n' 'APPROVED: extra text' > "$STUB_DIR/message.reviewer"
run_one
assert_eq reviewer "$(summary)" 'prose cannot turn malformed JSON into an approval'
fixture reviewer CHANGES
printf 1 > "$STUB_DIR/label-pr.12.rc"
cat > "$STUB_DIR/hook.comment-pr" <<'HOOK'
cat > "$d/report"
HOOK
run_one
assert_contains "$(cat "$STUB_DIR/report")" "<!-- talos:reviewed sha=$A -->" 'driver signs the findings on the reviewed head'
assert_contains "$(cat "$ERR")" 'findings-write' 'partial write does not look successful'
assert_contains "$(journal)" 'stage_effect reviewer 9 12 findings failed' 'the interrupted label write cannot look applied'
assert_not_contains "$(journal)" 'stage_effect reviewer 9 12 findings applied' 'no success receipt for a partial write'
python3 -I -c 'import json,sys; print(json.dumps({"comments":[{"author":{"login":"bot"},"body":open(sys.argv[1]).read()}]}))' "$STUB_DIR/report" > "$STUB_DIR/read-comments.12"
LEASE_RESET
rm -f "$STUB_DIR/label-pr.12.rc"; : > "$STUB_DIR/journal"
run_one
assert_not_contains "$(journal)" 'vcs comment-pr 12' 'recovery does not post the same finding twice'
assert_contains "$(journal)" 'label-pr 12 --add pipeline:blocked' 'recovery repairs the missing block'
assert_contains "$(journal)" 'stage_effect reviewer 9 12 findings applied' 'a successful repair is independently recorded'

fixture reviewer CHANGES
printf 'printf %s > "$d/pr-head.12"\n' "$B" > "$STUB_DIR/hook.comment-pr"
run_one
assert_contains "$(journal)" 'stage_effect reviewer 9 12 findings failed' 'a push interrupts a multi-step write'
assert_not_contains "$(journal)" 'label-pr 12 --add pipeline:blocked' 'never apply stale findings to the new head'

# Use the real docs-gate over an actual local delta and isolate all provider writes.
printf '%s' "$STUB_BODY" > "$GS/pipeline-worktree.sh"
previous="$(git rev-parse HEAD)"
printf 'one changed flag\n' > README.md
git add README.md && git -c user.name=test -c user.email=test@example.invalid commit -qm 'update flag' || exit 1
current="$(git rev-parse HEAD)"
docs_judgment() {
  fixture docs "$1"
  printf 'README.md\n' > "$STUB_DIR/pr-files"
  printf '{"labels":[{"name":"docs:done"}],"state":"open"}' > "$STUB_DIR/view-pr.12"
  printf 'stale role=docs label=docs:done sha=%s\n' "$previous" > "$STUB_DIR/check-approval-sha"
  printf 1 > "$STUB_DIR/check-approval-sha.rc"
  printf '%s' "$current" > "$STUB_DIR/pr-head.12"
  printf '%s' "$SANDBOX" > "$STUB_DIR/worktree.9"
  case "$2" in
    drift) printf 'echo %s > "$d/pr-head.12"\n' "$B" >> "$STUB_DIR/hook.docs.1" ;;
    refused) printf 1 > "$STUB_DIR/label-pr.12.rc" ;;
  esac
  run_one
}
docs_judgment RESTAMP_PASS clean
assert_contains "$(journal)" 'post-approval 12 docs' 'a bound docs delta can be re-stamped' "$OUT $(cat "$ERR")"
assert_contains "$(journal)" 'stage_effect docs 9 12 restamp applied' 'the re-stamp has an effect receipt'
docs_judgment RESTAMP_FAIL clean
assert_contains "$(journal)" 'label-pr 12 --remove docs:done' 'a rejected delta strips the stale stamp'
assert_contains "$(journal)" 'stage_effect docs 9 12 restamp-failure applied' 'record the completed stale-label removal'
assert_not_contains "$(journal)" 'post-approval 12 docs' 'a rejected delta cannot stamp'
docs_judgment RESTAMP_FAIL refused
assert_contains "$(journal)" 'stage_effect docs 9 12 restamp-failure failed' 'a failed stale-label removal cannot look applied'
docs_judgment RESTAMP_PASS drift
assert_not_contains "$(journal)" 'post-approval 12 docs' 'a later push cannot inherit a docs judgment'
assert_contains "$(cat "$ERR")" 'head-moved' 'the delta is pinned through posting'
finish
