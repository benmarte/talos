#!/usr/bin/env bash
# A runner can only report its own judgment. The driver owns all writes and CI.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_STAGE_RESULTS=1 TALOS_VERIFY_ENV_ID=local-test
A=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
B=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
origin="$SANDBOX/base.git"
git init -q --bare "$origin" || exit 1
git remote set-url origin "$origin" || exit 1
git -c user.name=test -c user.email=test@example.invalid commit --allow-empty -qm base || exit 1
git push -q origin HEAD:refs/heads/main || exit 1
fixture() {
  reset_stubs; LEASE_RESET
  cfg_json '{"vcs":{"provider":"github"},"base_branch":"main","pr":{"draft":true},"merge":{"required_checks":["test"]},"ci":{"parallel_with_qa":true},"verify":{"qa_mode":"ci","ci_wait_s":900,"timeout_ms":600000}}'
  draft_collect "$1"; draft_ready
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
fixture qa PASS
printf 2 > "$STUB_DIR/pr-checks-required.12.rc"
run_one
assert_eq 'qa,pr-checks-required' "$(summary)" 'pending CI never triggers a second QA, block or approval'
assert_contains "$OUT" 'wait reason=ci-pending' 'driver reports the pending check'
assert_not_contains "$(journal)" 'record-attempt' 'waiting is not a defect'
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
