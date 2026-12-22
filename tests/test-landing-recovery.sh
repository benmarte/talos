#!/usr/bin/env bash
# A provider can accept a merge even if its response never reaches the driver.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000
for name in worktree status mergebase; do printf '%s' "$STUB_BODY" > "$GS/pipeline-$name.sh"; done
origin="$SANDBOX/origin.git"
git init -q --bare "$origin" && git remote set-url origin "$origin" || exit 1
printf 'tested\n' > version
git add version && git commit -qm tested && git push -q origin HEAD:main || exit 1
receipt="$(git rev-parse HEAD)"
tree="$(git rev-parse 'HEAD^{tree}')"
merge_fixture "$ALL_APPROVALS"
draft_ready
export LIST_ISSUES='[{"number":9,"state":"open","labels":[]}]'
printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
printf 'bot' > "$STUB_DIR/current-user"
printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
printf 'closes' > "$STUB_DIR/pr-closes-issue.12"
printf '{"comments":[]}' > "$STUB_DIR/read-comments.9"
cat > "$STUB_DIR/hook.merge-pr" <<'HOOK'
# The forge made the commit reachable from the base. Lose its success response.
printf '%s\n' "$TALOS_MERGE_ISSUE" "$TALOS_MERGE_ISSUE_LABELS" "$TALOS_MERGE_PR_LABELS" > "$d/guard"
cp "$d/pr-head.12" "$d/pr-merge-commit.12"
exit 1
HOOK
run_merge() { rn --issue 9 --max-iterations 1; }
run_merge
assert_contains "$OUT" 'reason=merge-failed' 'lost response does not report success' "$(cat "$ERR")"
assert_not_contains "$OUT" 'merged=pr=12' 'no false acknowledgement'
assert_contains "$(cat "$STUB_DIR/guard")" $'9\npipeline:ready\nqa:pass' 'passes both gate label sets to conditional write'
assert_not_contains "$(journal)" 'vcs close-issue' 'no bookkeeping without confirmation'
printf '%040d' 0 > "$STUB_DIR/pr-head.12"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'refuse a different PR head'
printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
printf 1 > "$STUB_DIR/read-comments.9.rc"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'unreadable comments cannot authorize a duplicate'
assert_not_contains "$(journal)" 'vcs comment-issue' 'no repeat on unreadable marker state'
rm "$STUB_DIR/read-comments.9.rc"
for failed in 'exit 1' 'echo "{}"; exit 0' 'echo "[{}]"; exit 0'; do
  printf '%s\n' "$failed" > "$STUB_DIR/hook.list-issues"
  run_merge
  assert_contains "$OUT" 'recovery=unverified' 'unreadable issue list cannot prove closure'
done
rm "$STUB_DIR/hook.list-issues"
printf 1 > "$STUB_DIR/pr-closes-issue.12.rc"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'unknown closing relationship leaves the intent pending'
assert_not_contains "$(journal)" 'vcs comment-issue' 'no premature comment while closure is uncertain'
assert_not_contains "$(journal)" 'status 9 Done' 'no premature Done transition'
assert_not_contains "$(journal)" 'worktree remove 9' 'uncertain recovery preserves the worktree'
assert_not_contains "$(journal)" 'hooks post_stage issue-closed' 'no false closure event'
rm "$STUB_DIR/pr-closes-issue.12.rc"
printf '{"comments":[{"author":{"login":"bot"},"body":"<!-- talos:issue-closed pr=12 -->"}]}' > "$STUB_DIR/read-comments.9"
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'confirmed landing resumes post-merge' "$(cat "$ERR")"
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'only one attempt to merge'
assert_eq 1 "$(journal | grep -c '^vcs close-issue 9 --no-comment')" 'close repaired without a duplicate comment'
assert_not_contains "$(journal)" 'vcs comment-issue' 'author marker suppresses a second comment'
printf '{"prs":[],"pr_total":0,"ignored":[],"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
export LIST_ISSUES='[]'
printf '{"state":"closed","labels":[],"number":9}' > "$STUB_DIR/view-issue.9"
run_merge
assert_eq 1 "$(journal | grep -c '^vcs close-issue 9 ')" 'completed journal cannot run twice'
# The initial merge can get a valid acknowledgement but fail later. A
# following invocation must finish cleanup, not try to merge the same PR.
merge_fixture "$ALL_APPROVALS"
draft_ready
export LIST_ISSUES='[{"number":9}]'
printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
printf '%s' "$receipt" > "$STUB_DIR/pr-merge-commit.12"
printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
printf 1 > "$STUB_DIR/status.rc"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'board failure keeps the acknowledged landing pending'
rm "$STUB_DIR/status.rc"
printf '{"comments":[{"author":{"login":"bot"},"body":"<!-- talos:issue-closed pr=12 -->"}]}' > "$STUB_DIR/read-comments.9"
export LIST_ISSUES='[]'
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'next invocation retries incomplete cleanup'
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'a bookkeeping failure never repeats the merge'
assert_eq 1 "$(journal | grep -c '^vcs comment-issue ')" 'a bookkeeping failure does not duplicate the comment'
assert_eq 2 "$(journal | grep -c '^status 9 Done')" 'the failed board transition is retried'
verify() { bash "$GS/pipeline-landing.sh" verify 12 "$1" 2>"$ERR"; }
verify "$tree"; assert_eq 0 "$?" 'landed tree matches tested prefix' "$(cat "$ERR")"
printf 'moved\n' > version; git commit -qam moved
later="$(git rev-parse HEAD)"
verify "$(git rev-parse 'HEAD^{tree}')"; assert_eq 1 "$?" 'different tree cannot pass'
printf '%s' "$later" > "$STUB_DIR/pr-merge-commit.12"
verify "$(git rev-parse 'HEAD^{tree}')"; assert_eq 1 "$?" 'matching tree on unlanded commit cannot pass'
git push -q origin HEAD:main
printf '%s' "$receipt" > "$STUB_DIR/pr-merge-commit.12"
verify "$tree"; assert_eq 0 "$?" 'later unrelated advance does not falsify the receipt'
finish
