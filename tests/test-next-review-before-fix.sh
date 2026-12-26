#!/usr/bin/env bash
# test-next-review-before-fix.sh -- every needed review runs on the current head
# before a developer fix round starts (#1673). The check is in `gate fix-round`,
# the one place a fix round starts; `next` routes a blocked PR as it always did.
#   AC1  blocked PR, security FINDINGS on head B, adversarial FINDINGS on an older head A:
#        the run dispatches adversarial before any attempt is recorded, and the fix
#        round's briefing holds both roles' findings
#   AC2  the same PR, adversarial has no verdict at all: the same order
#   AC3  every needed role has a verdict on B, one FINDINGS: the fix round, no review
#   AC4  an adversarial `talos:reviewed sha=B` from an untrusted author is no verdict on B
#   AC5  a PR halted with a finding on an older head, or waiting on the owner: not restarted
#   AC6  a review dispatch that exits agent-failed records no attempt
# AC7 is prose (docs/reference.md, CHANGELOG.md).
# The fixture is tests/talos-run-sections.sh: the real collect, `next`, `gate` and `run`
# over stubbed vcs verbs and agent. `check-approval-sha` is the REAL reader (gh stub), so
# the verdict markers and the trusted-author rule are the shipped ones.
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
# stub in the driver's checkout, with the same trusted-author policy.
LEG="$SANDBOX/leg"; mkdir -p "$LEG"
cat > "$STUB_DIR/hook.check-approval-sha" <<TALOS_hookQ7xK2mWn9R
PATH="$TALOS_ROOT/tests/stubs:\$PATH" STUB_PR_HEAD_SHA="\$(cat "\$STUB_DIR/pr-head.12")" STUB_PR_COMMENTS_JSON="\$(cat "$LEG/comments.json")" STUB_PR_LABELS_JSON="\$(cat "$LEG/labels.json" 2>/dev/null || printf '[]')" bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" "\$@"
exit \$?
TALOS_hookQ7xK2mWn9R

# fixture <extra PR labels>: PR 12 of issue 9 at head B, labelled pipeline:blocked.
fixture() {
  local hook; hook="$(cat "$STUB_DIR/hook.check-approval-sha")"
  reset_stubs
  LEASE_RESET
  printf '%s\n' "$hook" > "$STUB_DIR/hook.check-approval-sha"
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "markers": {"trusted_authors": ["bot"]}, "limits": {"max_fix_attempts": 3, "max_total_dispatches": 10}, "base_branch": "main", "issues": {"max_parallel": 1}, "roles": {"qa": false, "docs": false, "reviewer": true, "security": true, "adversarial": true}, "comments": {"enabled": true, "header": "**Agent:** {role} (talos)"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$SANDBOX/talos.pipeline.json"
  export LIST_PRS="[{\"number\":12,\"title\":\"t\",\"headRefName\":\"fix/issue-9-x\",\"baseRefName\":\"main\",\"isCrossRepository\":false,\"isDraft\":false,\"headRefOid\":\"$HEAD_B\",\"labels\":[$BLOCKED$1]}]"
  export LIST_ISSUES="[{\"number\":9,\"title\":\"t\",\"labels\":[$BLOCKED],\"body\":\"\"}]"
  printf '%s' "$HEAD_B" > "$STUB_DIR/pr-head.12"
  printf '{"number": 9, "title": "t", "labels": [%s], "body": "body", "state": "open"}' "$BLOCKED" > "$STUB_DIR/view-issue.9"
  printf '{"number": 12, "headRefName": "fix/issue-9-x", "baseRefName": "main", "labels": [%s%s], "state": "open"}' "$BLOCKED" "$1" > "$STUB_DIR/view-pr.12"
  printf 'stage=security count=1 total=3 key=security-%s\n' "$HEAD_A" > "$STUB_DIR/read-attempt.9"
  printf 'https://github.com/acme/widget/pull/12\nfixed it\n' > "$STUB_DIR/message.developer"
  printf 'FINDINGS: 1 blocking (the-late-adversarial-finding)\n' > "$STUB_DIR/message.adversarial"
  printf 'cp "$d/agent.stdin" "$d/developer.prompt"\n' > "$STUB_DIR/hook.developer.1"
}
# cm <role> <ok|findings> <sha> [author] [finding]: one thread comment, as the stage posts it.
cm() {
  python3 -I -c 'import json, sys
r, k, s = sys.argv[1:4]
m = "<!-- talos:approval sha=%s role=%s -->" % (s, r) if k == "ok" else "<!-- talos:reviewed sha=%s -->" % s
v = "APPROVED" if k == "ok" else "FINDINGS — 1 blocking" + ("\n" + sys.argv[5] if len(sys.argv) > 5 else ": x")
print(json.dumps({"author": {"login": sys.argv[4] if len(sys.argv) > 4 else "bot"}, "body": "**Agent:** %s (talos)\n\n**%s:** %s\n\n%s" % (r, r.title(), v, m)}))' "$@"
}
# A stage comment that is not a review: it ends the findings before it.
other() { python3 -I -c 'import json, sys; print(json.dumps({"author": {"login": "bot"}, "body": "**Agent:** %s (talos)\n\n%s" % (sys.argv[1], sys.argv[2])}))' "$@"; }
thread() {
  printf '[%s]' "$(paste -sd, -)" > "$LEG/comments.json"
  printf '{"comments": %s}' "$(cat "$LEG/comments.json")" > "$STUB_DIR/read-comments.12"
}
nx() { LEASE_RESET; OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" next --issue 9 </dev/null 2>"$ERR")"; grep -E '^(action|stop)' <<<"$OUT" | sed 's/ ref=.*//'; }
run_issue() { LEASE_RESET; OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" run --issue 9 --max-iterations 1 </dev/null 2>"$ERR")"; }
order() { grep -oE '^agent [a-z]+$|record-attempt 9 [a-z]+ --pr 12' "$STUB_DIR/journal" | sed 's/^vcs //' | tr '\n' '>' | sed 's/>$//'; }
ADV_FIRST="agent adversarial>record-attempt 9 security --pr 12>agent developer"

# ── AC1: security FINDINGS on B, adversarial FINDINGS on the older head A ──────
fixture ""
{ cm adversarial findings "$HEAD_A"; other developer "fixed the first findings"; cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
run_issue
assert_eq "$ADV_FIRST" "$(order)" "AC1 adversarial reviews head B before the attempt is recorded and the developer runs" "$(cat "$ERR")"
assert_eq "1" "$(jc 'record-attempt')" "AC1 the review pass records no attempt: one is recorded, for the round" "$(cat "$ERR")"
PROMPT="$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)"
assert_contains "$PROMPT" "security findings:" "AC1 the fix round's briefing holds security's finding" "$(cat "$ERR")"
assert_contains "$PROMPT" "the-late-adversarial-finding" "AC1 and the finding of the review that ran late"
assert_eq "action=wait reason=blocked issue=9 pr=12 on=both" "$(nx)" "AC1 next routes the blocked PR as it always did"

# ── reviewer and security both blocked A, then B was pushed by hand: security's new
# verdict replaces its report on A in the developer's prompt; the reviewer's stays ──
old() { cm "$1" findings "$HEAD_A" bot "- [Important] $1.sh:1 — the-old-$1-finding"; }
frames() { grep -c "^$1 findings:\$" <<<"$PROMPT"; }
for CASE in findings clear unstamped; do
  fixture ""
  { old reviewer; old security; cm adversarial ok "$HEAD_B"; cm security ok "$HEAD_B"; } | thread
  cp "$LEG/comments.json" "$LEG/stamped.json"
  { old reviewer; old security; cm adversarial ok "$HEAD_B"; } | thread
  if [ "$CASE" = findings ]; then
    printf 'FINDINGS: 1\n- [Important] security.sh:2 — the-new-security-finding\n' > "$STUB_DIR/message.security"
  else
    printf 'CLEAR: nothing exploitable\n' > "$STUB_DIR/message.security"
    printf '[{"name": "security:approved"}]' > "$LEG/labels.json"
    sed 's/"labels": \[/&{"name": "security:approved"}, /' "$STUB_DIR/view-pr.12" > "$STUB_DIR/view-pr.new"
    printf 'cp "$d/view-pr.new" "$d/view-pr.12"\n' > "$STUB_DIR/hook.security.1"
    [ "$CASE" = unstamped ] || printf 'cp "%s" "%s"\n' "$LEG/stamped.json" "$LEG/comments.json" >> "$STUB_DIR/hook.security.1"
  fi
  run_issue
  rm -f "$LEG/labels.json"
  PROMPT="$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)"
  assert_eq "agent security>record-attempt 9 reviewer --pr 12>agent developer" "$(order)" "resume on B, $CASE: security reviews B, then one attempt and the developer" "$(cat "$ERR")"
  assert_contains "$PROMPT" "the-old-reviewer-finding" "resume on B, $CASE: the reviewer's finding stays"
  case "$CASE" in
    findings)
      assert_eq "1" "$(frames security)" "resume on B, findings: one security report"
      assert_not_contains "$PROMPT" "the-old-security-finding" "resume on B, findings: the report on A is gone"
      assert_contains "$PROMPT" "Task 2 independent: security security.sh:2" "resume on B, findings: the new finding is the second task"
      assert_not_contains "$PROMPT" "Task 3 " "resume on B, findings: and no task is listed twice" ;;
    clear)
      assert_eq "0" "$(frames security)" "resume on B, clear: no security report is left"
      assert_not_contains "$PROMPT" "the-old-security-finding" "resume on B, clear: the cleared finding is no task" ;;
    unstamped)
      assert_contains "$PROMPT" "the-old-security-finding" "resume on B, a CLEAR with no stamp at B: the finding stays" ;;
  esac
done
# What the replacement must not touch: quoted frames, the owner reply, a cut-off file.
python3 -I -B - "$TALOS_ROOT/scripts" "$LEG/frames" > "$LEG/frames.out" 2>&1 <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from talos_review import _supersede
path = Path(sys.argv[2])
def frame(role, body, token):
    return f'{role} findings:\nBEGIN_DATA_{token}\n{body}\nEND_DATA_{token}\n\n'
a, b = 'a' * 24, 'b' * 24
other = frame('reviewer', 'quotes\n' + frame('security', 'x', b), a)
stale = frame('security', 'old', a)
reply = 'The owner answered the design question:\n' + frame('security', 'quoted', b)
for text, want in ((other + stale + reply, other + reply), (stale + other, other), (other + stale[:-20], other + stale[:-20])):
    path.write_bytes(text.encode() + b'\xff')
    _supersede(path, 'security')
    assert path.read_bytes() == want.encode() + b'\xff', (text, path.read_bytes())
print('ok')
PY
assert_eq "ok" "$(cat "$LEG/frames.out")" "only the role's own outer reports are dropped"

# ── AC2: adversarial has no verdict at all ──────────────────────────────────────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
run_issue
assert_eq "$ADV_FIRST" "$(order)" "AC2 no adversarial verdict: the same order" "$(cat "$ERR")"

# ── AC3: every needed role has a verdict on B, one FINDINGS: the fix round ──────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial ok "$HEAD_B"; } | thread
run_issue
assert_eq "record-attempt 9 security --pr 12>agent developer" "$(order)" "AC3 no review runs: the attempt, then the developer" "$(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "security findings:" "AC3 the briefing holds the finding" "$(cat "$ERR")"

# ── AC4: a verdict from an author outside the trusted set is none ───────────────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial ok "$HEAD_B" mallory; } | thread
run_issue
assert_eq "$ADV_FIRST" "$(order)" "AC4 an untrusted author's approval marker is no verdict on B" "$(cat "$ERR")"
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; cm adversarial findings "$HEAD_B" mallory; } | thread
run_issue
assert_eq "$ADV_FIRST" "$(order)" "AC4 nor is a talos:reviewed marker from that author" "$(cat "$ERR")"

# ── AC5: a halted PR, a PR waiting on the owner: routed as on main, no review ───
fixture ""
{ cm reviewer ok "$HEAD_A"; cm security findings "$HEAD_A"; other qa "FAIL: the suite broke"; } | thread
assert_eq "action=wait reason=blocked issue=9 pr=12 on=both" "$(nx)" "AC5 a halted PR whose finding is on an older head: next answers the block" "$(cat "$ERR")"
run_issue
assert_eq "0" "$(jc '^agent |record-attempt')" "AC5 and the run dispatches no review and records no attempt" "$(cat "$ERR")"
fixture ', {"name": "pipeline:needs-owner"}'
{ cm reviewer ok "$HEAD_A"; cm security findings "$HEAD_A"; } | thread
assert_eq "action=wait reason=owner issue=9 pr=12 on=pr" "$(nx)" "AC5 a PR waiting on the owner: next answers as before" "$(cat "$ERR")"
run_issue
assert_eq "0" "$(jc '^agent |record-attempt')" "AC5 and the run dispatches no review" "$(cat "$ERR")"
# the same halted PR, its finding on the current head and a review still missing: the attempt
# limit is checked before any review runs, and the run blocks as record-attempt would
for LIMIT in max_fix_attempts max_total_dispatches; do
  fixture ""
  { cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
  printf 'pipeline-vcs: check-attempt: BLOCKED — %s reached\n' "$LIMIT" > "$STUB_DIR/check-attempt.err"
  printf 1 > "$STUB_DIR/check-attempt.rc"
  run_issue
  assert_eq "0" "$(jc '^agent |record-attempt')" "AC5 $LIMIT reached: no review runs and no attempt is recorded" "$(cat "$ERR")"
  assert_contains "$OUT" "reason=$(printf '%s' "$LIMIT" | tr _ -)" "AC5 $LIMIT reached: the run stops on that reason"
done

# ── AC6: a review dispatch that exits agent-failed records no attempt ───────────
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
printf 1 > "$STUB_DIR/agrc"
run_issue
assert_eq "1" "$(jc '^agent adversarial$')" "AC6 the run dispatches the adversarial review once" "$(cat "$ERR")"
assert_contains "$OUT" "reason=dispatch-failed" "AC6 the failed dispatch stops the run dispatch-failed"
assert_eq "0" "$(jc 'record-attempt')" "AC6 the failed review dispatch records no attempt"

# ── comments off or no header: no marker can exist, so the gate runs no review top-up ─
# The gate itself: a draft review batch reaches it with comments off.
gate() { (cd "$SANDBOX" && bash "$GC/talos.sh" gate fix-round 9 security --pr 12 </dev/null 2>"$ERR"); }
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
assert_contains "$(gate)" "verdict=review-first" "AC1 comments on: the gate sends the missing review first" "$(cat "$ERR")"
for CFGEDIT in 's/"enabled": true/"enabled": false/' 's/"header": "[^"]*"/"header": ""/'; do
  fixture ""
  { cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
  sed "$CFGEDIT" "$SANDBOX/talos.pipeline.json" > "$SANDBOX/talos.pipeline.json.new" && mv "$SANDBOX/talos.pipeline.json.new" "$SANDBOX/talos.pipeline.json"
  assert_not_contains "$(gate)" "review-first" "AC3 comments off or no header ($CFGEDIT): no review top-up" "$(cat "$ERR")"
done

# ── the attempt limit is the one record-attempt would judge, for the gate's stage ──
# A count at another stage resets to 1 on record-attempt, so it does not halt this one:
# QA at its cap, the owner fixed by hand, security now reports on the new head.
# attempts_at <stage>: check-attempt is the real verb, over one trusted marker at <stage>, count 3.
attempts_at() {
  printf '[{"id": 1, "user": {"login": "bot"}, "body": "x\\n<!-- talos:attempt stage=%s count=3 total=4 -->"}]' "$1" > "$LEG/attempts.json"
  cat > "$STUB_DIR/hook.check-attempt" <<TALOS_hookB4nT8vLq2Z
PATH="$TALOS_ROOT/tests/stubs:\$PATH" STUB_CURRENT_USER=bot STUB_PR_HEAD_SHA="$HEAD_B" STUB_GH_COMMENTS_RAW="\$(cat "$LEG/attempts.json")" bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" "\$@"
exit \$?
TALOS_hookB4nT8vLq2Z
}
fixture ""
{ cm reviewer ok "$HEAD_B"; cm security findings "$HEAD_B"; } | thread
attempts_at qa
assert_contains "$(gate)" "verdict=review-first" "AC5 the count is at another stage (qa at its cap): the review top-up runs" "$(cat "$ERR")"
attempts_at security
assert_contains "$(gate)" "reason=max-fix-attempts" "AC5 the count is at this stage (security at its cap): the gate blocks" "$(cat "$ERR")"
# One short of the cap: a cap of 3 allows 3 rounds (#1688), so the review top-up runs.
printf '[{"id": 1, "user": {"login": "bot"}, "body": "x\\n<!-- talos:attempt stage=security count=2 total=3 -->"}]' > "$LEG/attempts.json"
assert_contains "$(gate)" "verdict=review-first" "AC5 the next attempt at this stage is the last the cap allows: the review top-up runs" "$(cat "$ERR")"

finish
