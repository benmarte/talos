#!/usr/bin/env bash
# A stage that saw A cannot sign off on B. The dispatch fixture supplies the
# diff and the runner; posts use the real verbs against the stateful gh stub.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
A=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
B=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export STUB_CURRENT_USER=bot STUB_COMMENT_STORE="$SANDBOX/comments.json"
export STUB_PR_LABELS_JSON='[{"name":"review:approved"}]'
printf '[]' > "$STUB_COMMENT_STORE"
printf 'diff --git a/file b/file\n+reviewed-A\n' > "$STUB_DIR/diff-pr.12"
printf '{"comments":[]}' > "$STUB_DIR/read-comments.12"

# A push during diff-pr must not become the snapshot for the returned bytes.
printf 'printf %s > "$d/pr-head.12"\n' "$B" > "$STUB_DIR/hook.diff-pr"
render() {
  local role="$1"; shift
  OUT="$(bash "$RUN" prompt "$role" --issue 9 --pr 12 "$@" 2>"$ERR")"; RC=$?
  case "$OUT" in
    prompt_file=*)
      PIN="$(sed -n 's/^Prefix every post-approval and post-verdict command with: //p' "${OUT#prompt_file=}")"
      rm -f "${OUT#prompt_file=}" ;;
  esac
}
render reviewer --embed-change
assert_eq '1:stop reason=head-moved' "$RC:$OUT" 'a change while reading the diff cancels dispatch'
rm -f "$STUB_DIR/hook.diff-pr"
printf bad > "$STUB_DIR/pr-head.12"
render security
assert_eq '1:stop reason=head-unresolved' "$RC:$OUT" 'malformed head: no dispatch'

# Exercise the real run -> prompt -> runner boundary, including the env a
# delayed runner keeps even after an overlapping dispatch replaces its receipt.
printf '%s' "$A" > "$STUB_DIR/pr-head.12"
draft_collect reviewer
draft_cfg '"timeout_ms":600000'
printf '{"labels":[],"state":"open"}' > "$STUB_DIR/view-pr.12"
printf 'APPROVED: reviewed A\n' > "$STUB_DIR/message.reviewer"
cat > "$STUB_DIR/hook.reviewer.1" <<'HOOK'
printf '%s %s\n' "${TALOS_DISPATCH_ID:-}" "${TALOS_DISPATCH_SHA:-}" > "$d/receipt"
cp "$d/agent.stdin" "$d/review"
HOOK
rn --max-iterations 1
assert_contains "$(cat "$STUB_DIR/review" 2>/dev/null)" '+reviewed-A' 'the reviewer was actually given diff A' "$OUT $(cat "$ERR")"
read -r id sha < "$STUB_DIR/receipt" || exit 1
post() {
  : > "$GH_LOG"
  OUT="$(bash "$VCS" "$@" --issue 9 --body-file - 2>&1 <<< "AC1 failed: expected 2, got 3
Coverage $A | behavior=a:1 ok | callers=b:2 ok | boundary=c:3 ok | edges=d:4 ok")"; RC=$?
}
refused() {
  assert_eq 1 "$RC" "$1: rejected" "$OUT"
  assert_eq '[]' "$(cat "$STUB_COMMENT_STORE")" "$1: no comment"
  assert_not_contains "$(cat "$GH_LOG")" '/labels' "$1: no labels"
}
export TALOS_DISPATCH_ID="$id" TALOS_DISPATCH_SHA="$sha" TALOS_ROLE=reviewer TALOS_PR=12
STUB_PR_HEAD_SHA="$B" post post-approval 12 reviewer
refused 'reviewed A, pushed B'
assert_contains "$OUT" 'head moved' 'the old dispatch is stale, not a new approval'
STUB_PR_HEAD_SHA="$A" post post-approval 12 reviewer
assert_eq 0 "$RC" 'unchanged dispatch succeeds' "$OUT"
assert_contains "$(cat "$STUB_COMMENT_STORE")" "talos:approval sha=$A role=reviewer" 'only A is stamped'
printf '[]' > "$STUB_COMMENT_STORE"
printf '%s' "$B" > "$STUB_DIR/pr-head.12"
TALOS_DISPATCH_ID=222 TALOS_DISPATCH_SHA="$B" render reviewer
assert_eq 0 "$RC" 'second dispatch at B renders'
STUB_PR_HEAD_SHA="$B" post post-approval 12 reviewer
refused 'an older runner cannot borrow the new receipt'
unset TALOS_DISPATCH_ID TALOS_DISPATCH_SHA TALOS_ROLE TALOS_PR
STUB_PR_HEAD_SHA="$B" post post-approval 12 reviewer
refused 'stripping runner identity does not turn a dispatch into a manual post'

# A read-only docs re-stamp has no reason to sign a different head.
export TALOS_ROLE=docs TALOS_RESULT_CONTEXT=structured TALOS_DISPATCH_ID=321 TALOS_DISPATCH_SHA="$A"
printf '1 %s 321\n' "$A" > "$SANDBOX/.git/talos/stage-start/docs-pr12"
STUB_PR_HEAD_SHA="$B" post post-approval 12 docs
refused 'docs delta at A, pushed B'
assert_contains "$OUT" 'head moved' 'the delta judgment uses the original docs head'
unset TALOS_ROLE TALOS_RESULT_CONTEXT TALOS_DISPATCH_ID TALOS_DISPATCH_SHA

# Inline QA carries its own receipt in the rendered command. Both outcomes are
# tied to the same input, and failures must not block a newer PR or issue.
printf '%s' "$A" > "$STUB_DIR/pr-head.12"
render qa
assert_eq 0 "$RC" 'inline QA renders without a driver'
assert_contains "$PIN" "TALOS_DISPATCH_SHA=$A" 'inline QA gets the revision it saw'
first="$PIN"
STUB_PR_HEAD_SHA="$A" post post-approval 12 qa
refused 'missing inline identity at the current revision'
read -r role_arg id_arg sha_arg <<< "$PIN"
export "$role_arg" "$id_arg" "$sha_arg"
STUB_PR_HEAD_SHA="$B" post post-verdict 12 qa --fail
refused 'stale QA failure'
STUB_PR_HEAD_SHA="$B" post post-approval 12 qa
refused 'stale QA approval'
TALOS_ROLE=qa STUB_PR_HEAD_SHA="$B" post post-verdict 13 qa --fail
refused 'known stage missing a receipt'
STUB_PR_HEAD_SHA="$A" post post-verdict 12 qa --fail
assert_eq 0 "$RC" 'unchanged inline QA verdict succeeds' "$OUT"
assert_contains "$(cat "$STUB_COMMENT_STORE")" "talos:qa-verdict sha=$A digest=" 'verdict digest belongs to A'
unset TALOS_ROLE TALOS_DISPATCH_ID TALOS_DISPATCH_SHA
printf '[]' > "$STUB_COMMENT_STORE"
printf '%s' "$B" > "$STUB_DIR/pr-head.12"
render qa
read -r role_arg id_arg sha_arg <<< "$PIN"
export "$role_arg" "$id_arg" "$sha_arg"
STUB_PR_HEAD_SHA="$B" post post-approval 12 qa
assert_eq 0 "$RC" 'newer inline QA can finish first' "$OUT"
assert_contains "$(cat "$STUB_COMMENT_STORE")" "talos:approval sha=$B role=qa" 'newer QA stamps only B'
printf '[]' > "$STUB_COMMENT_STORE"
read -r role_arg id_arg sha_arg <<< "$first"
export "$role_arg" "$id_arg" "$sha_arg"
STUB_PR_HEAD_SHA="$B" post post-verdict 12 qa --fail
refused 'late inline QA failure cannot replace newer approval'
STUB_PR_HEAD_SHA="$A" post post-approval 12 qa
refused 'superseded inline receipt stays stale even when the branch returns to A'
finish
