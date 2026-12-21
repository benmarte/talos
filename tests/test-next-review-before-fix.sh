#!/usr/bin/env bash
# test-next-review-before-fix.sh -- every needed review runs on the current head
# before a fix round starts (#1673).
#   AC1  blocked PR, security FINDINGS on head B, adversarial FINDINGS on an older head A:
#        `next --issue` dispatches adversarial and records no attempt
#   AC2  the same PR, adversarial has no verdict at all: the same answer
#   AC3  every needed role has a verdict on B, one FINDINGS: the fix round, as today
#   AC4  an adversarial `talos:reviewed sha=B` from an untrusted author is no verdict on B
#   AC5  pipeline:needs-owner on the PR: answered as today, no review dispatched
#   AC6  a review dispatch that exits agent-failed records no attempt
# AC7 is prose (docs/reference.md, CHANGELOG.md).
# The fixture is tests/talos-run-sections.sh: the real collect, `next` and `run` over
# stubbed vcs verbs and agent. `check-approval-sha` is the REAL reader (gh stub), so the
# verdict markers and the trusted-author rule are the shipped ones.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=1673 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

GC="$SANDBOX/gct/scripts"
mkdir -p "$GC"
ln -s "$SANDBOX/templates" "$SANDBOX/gct/templates"
cp "$GS"/* "$GC/"
cp "$TALOS_ROOT/scripts/pipeline-status-file.sh" "$GC/"

HEAD_A=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
HEAD_B=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
BLOCKED='{"name": "pipeline:blocked"}'
jc() { journal | grep -c -E "$1"; }

# The real reader: the stub's check-approval-sha runs pipeline-vcs.sh against the gh
# stub, in a repo dir that trusts the author `bot` only.
LEG="$SANDBOX/leg"; mkdir -p "$LEG"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "markers": {"trusted_authors": ["bot"]}}\n' > "$LEG/talos.pipeline.json"
cat > "$STUB_DIR/hook.check-approval-sha" <<TALOS_hookQ7xK2mWn9R
cd "$LEG" && PIPELINE_CONFIG="$LEG/talos.pipeline.json" PATH="$TALOS_ROOT/tests/stubs:\$PATH" STUB_PR_HEAD_SHA="\$(cat "\$STUB_DIR/pr-head.12")" STUB_PR_COMMENTS_JSON="\$(cat "$LEG/comments.json")" STUB_PR_LABELS_JSON='[]' bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" "\$@"
exit \$?
TALOS_hookQ7xK2mWn9R

# fixture <extra PR labels>: PR 12 of issue 9 at head B, labelled pipeline:blocked.
fixture() {
  local hook; hook="$(cat "$STUB_DIR/hook.check-approval-sha")"
  reset_stubs
  LEASE_RESET
  printf '%s\n' "$hook" > "$STUB_DIR/hook.check-approval-sha"
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "issues": {"max_parallel": 1}, "roles": {"qa": false, "docs": false, "reviewer": true, "security": true, "adversarial": true}, "comments": {"enabled": true, "header": "**Agent:** {role} (talos)"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$SANDBOX/talos.pipeline.json"
  export LIST_PRS="[{\"number\":12,\"title\":\"t\",\"headRefName\":\"fix/issue-9-x\",\"baseRefName\":\"main\",\"isCrossRepository\":false,\"isDraft\":false,\"headRefOid\":\"$HEAD_B\",\"labels\":[$BLOCKED$1]}]"
  export LIST_ISSUES="[{\"number\":9,\"title\":\"t\",\"labels\":[$BLOCKED],\"body\":\"\"}]"
  printf '%s' "$HEAD_B" > "$STUB_DIR/pr-head.12"
  printf '{"number": 9, "title": "t", "labels": [%s], "body": "body", "state": "open"}' "$BLOCKED" > "$STUB_DIR/view-issue.9"
  printf '{"number": 12, "headRefName": "fix/issue-9-x", "baseRefName": "main", "labels": [%s%s], "state": "open"}' "$BLOCKED" "$1" > "$STUB_DIR/view-pr.12"
  printf 'stage=security count=1 total=3 key=security-%s\n' "$HEAD_A" > "$STUB_DIR/read-attempt.9"
}
# cm <role> <ok|findings> <sha> [author]: one thread comment, as the stage posts it.
cm() {
  python3 -I -c 'import json, sys
r, k, s = sys.argv[1:4]
m = "<!-- talos:approval sha=%s role=%s -->" % (s, r) if k == "ok" else "<!-- talos:reviewed sha=%s -->" % s
v = "APPROVED" if k == "ok" else "FINDINGS — 1 blocking: x"
print(json.dumps({"author": {"login": sys.argv[4] if len(sys.argv) > 4 else "bot"}, "body": "**Agent:** %s (talos)\n\n**%s:** %s\n\n%s" % (r, r.title(), v, m)}))' "$@"
}
thread() {
  printf '[%s]' "$(paste -sd, -)" > "$LEG/comments.json"
  printf '{"comments": %s}' "$(cat "$LEG/comments.json")" > "$STUB_DIR/read-comments.12"
}
nx() { LEASE_RESET; OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" next --issue 9 </dev/null 2>"$ERR")"; grep -E '^(action|stop)' <<<"$OUT" | sed 's/ ref=.*//'; }
run_issue() { LEASE_RESET; OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" run --issue 9 --max-iterations 1 </dev/null 2>"$ERR")"; }
DISPATCH="action=dispatch stage=adversarial pr=12 issue=9"

# ── AC1: security FINDINGS on B, adversarial FINDINGS on the older head A ──────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial findings "$HEAD_A"; } | thread
assert_eq "$DISPATCH" "$(nx)" "AC1 adversarial's newest verdict is on an older head: next dispatches adversarial" "$(cat "$ERR")"
assert_eq "0" "$(jc 'record-attempt')" "AC1 next records no attempt"

# ── AC2: adversarial has no verdict at all ──────────────────────────────────────
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
assert_eq "$DISPATCH" "$(nx)" "AC2 no adversarial verdict: next dispatches adversarial" "$(cat "$ERR")"
assert_eq "0" "$(jc 'record-attempt')" "AC2 next records no attempt"

# ── AC3: every needed role has a verdict on B, one FINDINGS: the fix round ──────
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial ok "$HEAD_B"; } | thread
assert_eq "action=wait reason=blocked" "$(nx)" "AC3 every verdict is on the head: next answers the block, as before" "$(cat "$ERR")"
printf 'https://github.com/acme/widget/pull/12\nfixed it\n' > "$STUB_DIR/message.developer"
run_issue
assert_eq "1" "$(jc 'record-attempt 9 security --pr 12')" "AC3 the run takes the fix round: the attempt is recorded once" "$(cat "$ERR")"
assert_eq "1" "$(jc '^agent developer$')" "AC3 the developer is dispatched" "$(cat "$ERR")"

# ── AC4: a talos:reviewed marker from an author outside the trusted set ─────────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial ok "$HEAD_B" mallory; } | thread
assert_eq "$DISPATCH" "$(nx)" "AC4 an untrusted author's marker is no verdict: next dispatches adversarial" "$(cat "$ERR")"
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial findings "$HEAD_B" mallory; } | thread
assert_eq "$DISPATCH" "$(nx)" "AC4 nor is a talos:reviewed marker from that author" "$(cat "$ERR")"

# ── AC5: pipeline:needs-owner holds the PR as it does today ─────────────────────
fixture ', {"name": "pipeline:needs-owner"}'
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
assert_eq "0" "$(nx | grep -c 'action=dispatch')" "AC5 a PR waiting on the owner dispatches no review" "$(cat "$ERR")"
run_issue
assert_eq "0" "$(jc '^agent ')" "AC5 and no agent runs" "$(cat "$ERR")"

# ── AC6: a review dispatch that exits agent-failed records no attempt ───────────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
printf 1 > "$STUB_DIR/agrc"
run_issue
assert_eq "1" "$(jc '^agent adversarial$')" "AC6 the run dispatches the adversarial review once" "$(cat "$ERR")"
assert_contains "$OUT" "reason=dispatch-failed" "AC6 the failed dispatch stops the run dispatch-failed"
assert_eq "0" "$(jc 'record-attempt')" "AC6 the failed review dispatch records no attempt"

finish
