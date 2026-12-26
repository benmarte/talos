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
TALOS_PROMPT_ONLY=1 rn --max-iterations 1
assert_contains "$(journal)" 'hooks stage_start reviewer 9 --pr 12' 'the driver ignores TALOS_PROMPT_ONLY: its dispatch is started'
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

# An adapter's render starts no stage but pins like any other: it replaces the
# older receipt, and only its own identity can approve.
unset TALOS_ROLE TALOS_DISPATCH_ID TALOS_DISPATCH_SHA
printf '%s' "$A" > "$STUB_DIR/pr-head.12"
: > "$STUB_DIR/journal"
render qa
older="$PIN"
assert_contains "$(journal)" 'hooks stage_start qa 9 --pr 12' 'an inline dispatch is started'
: > "$STUB_DIR/journal"
TALOS_PROMPT_ONLY=1 render qa
assert_eq 0 "$RC" 'an adapter render of QA succeeds'
assert_not_contains "$(journal)" 'hooks stage_start' 'an adapter render starts no stage'
STUB_PR_HEAD_SHA="$A" post post-approval 12 qa
refused 'an adapter render without its identity'
read -r role_arg id_arg sha_arg <<< "$older"
export "$role_arg" "$id_arg" "$sha_arg"
STUB_PR_HEAD_SHA="$A" post post-approval 12 qa
refused 'the receipt an adapter render replaced'
read -r role_arg id_arg sha_arg <<< "$PIN"
export "$role_arg" "$id_arg" "$sha_arg"
STUB_PR_HEAD_SHA="$A" post post-approval 12 qa
assert_eq 0 "$RC" 'the adapter render approves with its own fresh pin' "$OUT"
printf '[]' > "$STUB_COMMENT_STORE"
printf '%s' "$B" > "$STUB_DIR/pr-head.12"

# #1744: the upsert edited an old comment, so all obsolete markers appear
# *after* it. A crash can leave all their labels in place, or remove some.
unset TALOS_ROLE TALOS_DISPATCH_ID TALOS_DISPATCH_SHA
export STUB_PR_HEAD_SHA="$B"
printf 'bot\n' > "$STUB_DIR/current-user.out"
render qa
old="$PIN"
epoch=0123456789abcdef0123456789abcdef
python3 -I - "$STUB_COMMENT_STORE" "$STUB_DIR/read-comments.12" "$epoch" "$B" <<'TALOS_vc3TjNw1Qz'
import json, sys
store, thread, epoch, head = sys.argv[1:]
bodies = [f"spec: key=spec-0123456789abcdef\nspec: generation={epoch}\n\n<!-- talos:spec -->"]
bodies += [f"<!-- talos:approval sha={head} role={r} -->" for r in ("qa", "reviewer", "security", "adversarial", "docs")]
cs = [dict(id=i, user=dict(login="bot"), body=b, created_at="2026-02-10T12:00:00Z") for i, b in enumerate(bodies, 1)]
json.dump(cs, open(store, "w"))
json.dump(dict(comments=[dict(author=c["user"], body=c["body"]) for c in cs]), open(thread, "w"))
TALOS_vc3TjNw1Qz
export STUB_PR_LABELS_JSON='[{"name":"qa:pass"},{"name":"review:approved"},{"name":"security:approved"},{"name":"adversarial:approved"},{"name":"docs:done"}]'
out="$(bash "$VCS" check-approval-sha 12 --stale-list 2>"$ERR")"; rc=$?
assert_eq 1 "$rc" 'AC82 stale labels cannot satisfy merge after an interrupted cleanup' "$out $(cat "$ERR")"
assert_not_contains "$out" "stale role=docs " 'AC82 the independent docs judgment stays current'
for r in qa reviewer security adversarial; do
  assert_contains "$out" "stale role=$r " "AC82 invalidate $r despite the identical head"
done
out="$(bash "$VCS" check-approval-sha 12 --verdict-list 2>"$ERR")"
assert_contains "$out" 'verdict role=docs kind=approval' 'AC82 verdicts include docs'
for r in qa reviewer security adversarial; do
  assert_contains "$out" "verdict role=$r kind=none" "AC82 replay cannot count $r as approved"
done
export STUB_PR_LABELS_JSON='[]'
out="$(bash "$VCS" check-approval-sha 12 --evidence-list 2>"$ERR")"
assert_contains "$out" 'evidence role=docs label=docs:done state=lost' 'AC82 a lost docs label is still recoverable'
for r in qa reviewer security adversarial; do
  assert_contains "$(grep "role=$r " <<< "$out")" 'state=missing' "AC82 $r is missing, not lost"
  : > "$GH_LOG"
  bash "$VCS" post-approval 12 "$r" --recover-only > /dev/null 2>"$ERR"
  assert_eq 3 "$?" "AC82 cannot recover $r on stale evidence" "$(cat "$ERR")"
  assert_not_contains "$(cat "$GH_LOG")" '/labels payload=' "AC82 no $r label applied"
done
export STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]'
read -r role_arg id_arg sha_arg <<< "$old"
export "$role_arg" "$id_arg" "$sha_arg"
post post-approval 12 qa
assert_eq 1 "$RC" 'AC82 a delayed QA dispatch cannot borrow the new spec' "$OUT"
assert_not_contains "$(cat "$GH_LOG")" '/labels payload=' 'AC82 late PASS never labels'
unset TALOS_ROLE TALOS_DISPATCH_ID TALOS_DISPATCH_SHA
render qa
read -r role_arg id_arg sha_arg <<< "$PIN"
export "$role_arg" "$id_arg" "$sha_arg"
post post-approval 12 qa
assert_eq 0 "$RC" 'AC82 a fresh QA approval of the unchanged SHA posts' "$OUT"
assert_contains "$(<"$STUB_COMMENT_STORE")" "spec: judged=$epoch" 'AC82 the fresh receipt is tied to the new spec'
post post-approval 12 qa
assert_eq 0 "$RC" 'AC82 fresh QA replay is idempotent' "$OUT"
assert_not_contains "$(cat "$GH_LOG")" '/comments payload=' 'AC82 valid replay does not duplicate the verdict'

# A QA FAIL under a spec generation is a current verdict, in today's layout and
# in the one post-verdict wrote before (a blank line above the marker). The
# receipt of the render above is still this shell's identity.
spec_only() {  # the thread as the correction left it: the spec stamp alone
  python3 -I - "$STUB_COMMENT_STORE" <<'TALOS_mW4sYb8Lq'
import json, sys
kept = json.load(open(sys.argv[1]))[:1]
assert "<!-- talos:spec -->" in kept[0]["body"]
json.dump(kept, open(sys.argv[1], "w"))
TALOS_mW4sYb8Lq
}
recast() {  # $1 = gap | untrusted | generation: rewrite the newest comment
  python3 -I - "$STUB_COMMENT_STORE" "$epoch" "$1" <<'TALOS_kD9xRe2Vn'
import json, sys
store, epoch, how = sys.argv[1:]
cs = json.load(open(store))
c = cs[-1]
line = "spec: judged=" + epoch
assert c["body"].count(line + "\n<!-- talos:") == 1, c["body"]
if how == "gap":
    c["body"] = c["body"].replace(line + "\n", line + "\n\n")
elif how == "generation":
    c["body"] = c["body"].replace(line, "spec: judged=" + "f" * 32)
elif how == "untrusted":
    c["user"] = {"login": "mallory"}
else:
    sys.exit("unknown recast")
json.dump(cs, open(store, "w"))
TALOS_kD9xRe2Vn
  assert_eq 0 "$?" "fixture: $1"
}
qa_state() {  # $1 = PR labels: the state --evidence-list reports for QA
  STUB_PR_LABELS_JSON="$1" bash "$VCS" check-approval-sha 12 --evidence-list 2>"$ERR" \
    | sed -n 's/^evidence role=qa .*state=//p'
}
fails() { grep -o 'talos:qa-verdict sha=' "$STUB_COMMENT_STORE" | wc -l | tr -d ' '; }
unblocked() { grep -c -- "-X DELETE .*issues/$1/labels/pipeline%3Ablocked" "$GH_LOG"; }
qa_pass='[{"name":"qa:pass"}]'
for layout in current old; do
  # FAIL, the same FAIL again, then PASS.
  spec_only
  post post-verdict 12 qa --fail
  assert_eq 0 "$RC" "$layout: the FAIL posts" "$OUT"
  assert_contains "$(<"$STUB_COMMENT_STORE")" "spec: judged=$epoch\\n<!-- talos:qa-verdict sha=$B digest=" \
    "$layout: post-verdict writes the marker directly under the judged line"
  [ "$layout" = current ] || recast gap
  post post-verdict 12 qa --fail
  assert_eq 0 "$RC" "$layout: the repeated FAIL succeeds" "$OUT"
  assert_contains "$OUT" 'already present' "$layout: the repeat is recognised by its digest"
  assert_eq 1 "$(fails)" "$layout: the repeat posts no comment"
  assert_eq missing "$(qa_state '[]')" "$layout: a FAIL alone is no approval"
  post post-approval 12 qa
  assert_eq 0 "$RC" "$layout: FAIL then PASS succeeds" "$OUT"
  assert_eq 1 "$(unblocked 12)" "$layout: the PASS unblocks the PR"
  assert_eq 1 "$(unblocked 9)" "$layout: the PASS unblocks the issue"
  assert_eq lost "$(qa_state '[]')" "$layout: the newer PASS is recoverable"

  # The same FAIL after that PASS is a new verdict, not a duplicate.
  post post-verdict 12 qa --fail
  assert_eq 0 "$RC" "$layout: PASS then FAIL succeeds" "$OUT"
  assert_eq 2 "$(fails)" "$layout: a FAIL newer than the PASS is posted"
  [ "$layout" = current ] || recast gap
  assert_eq missing "$(qa_state '[]')" "$layout: the newer FAIL supersedes the PASS"
  assert_eq missing "$(qa_state "$qa_pass")" "$layout: a leftover qa:pass label does not revive the PASS"
  : > "$GH_LOG"
  bash "$VCS" post-approval 12 qa --recover-only > /dev/null 2>"$ERR"
  assert_eq 3 "$?" "$layout: the superseded PASS cannot be recovered" "$(cat "$ERR")"
  assert_not_contains "$(cat "$GH_LOG")" '/labels payload=' "$layout: recovery applies no label"

  # A FAIL from a stranger or another generation neither revokes nor unblocks.
  for how in untrusted generation; do
    spec_only
    post post-approval 12 qa
    assert_eq 0 "$RC" "$layout $how: the PASS posts" "$OUT"
    post post-verdict 12 qa --fail
    recast "$how"
    if [ "$layout" = old ]; then
      # recast looks for this generation's line, so the gap goes in by hand.
      python3 -I - "$STUB_COMMENT_STORE" <<'TALOS_zP3hGc7Wt'
import json, sys
cs = json.load(open(sys.argv[1]))
old = cs[-1]["body"]
cs[-1]["body"] = old.replace("\n<!-- talos:qa-verdict ", "\n\n<!-- talos:qa-verdict ")
assert cs[-1]["body"] != old
json.dump(cs, open(sys.argv[1], "w"))
TALOS_zP3hGc7Wt
      assert_eq 0 "$?" "fixture: old $how"
    fi
    assert_eq lost "$(qa_state '[]')" "$layout $how: that FAIL does not revoke the PASS"
    # Drop the PASS: the foreign FAIL alone must not let a PASS lift the block.
    python3 -I -c 'import json, sys
cs = json.load(open(sys.argv[1])); del cs[1]; json.dump(cs, open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE"
    post post-approval 12 qa
    assert_eq 0 "$RC" "$layout $how: a PASS after that FAIL posts" "$OUT"
    assert_eq 0 "$(unblocked 12)" "$layout $how: that FAIL is not QA's block to lift"
  done
done

# The old layout is read for a FAIL only: an approval needs direct adjacency,
# this generation and a trusted author.
for how in gap generation untrusted; do
  spec_only
  post post-approval 12 qa
  assert_eq lost "$(qa_state '[]')" "approval $how: valid as posted"
  recast "$how"
  assert_eq missing "$(qa_state '[]')" "approval $how: not evidence"
  assert_eq missing "$(qa_state "$qa_pass")" "approval $how: not evidence with the label on"
done
spec_only
post post-verdict 12 qa --fail
post post-approval 12 qa
recast gap
assert_eq missing "$(qa_state "$qa_pass")" 'a gapped approval does not supersede a FAIL'

# Preserve a *proven* independent review of B while rejecting either a stale
# Policy or a Coverage line about the wrong head at the same marker SHA.
unset TALOS_ROLE TALOS_DISPATCH_ID TALOS_DISPATCH_SHA
python3 -I -B - "$TALOS_ROOT/scripts" "$STUB_COMMENT_STORE" "$B" <<'TALOS_rT7K6pV'
import contextlib, io, json, sys
scripts, store, head = sys.argv[1:]
sys.path.insert(0, scripts)
from talos_spec import Judgments
policy = "c" * 64
def approval(role, key, sha):
    body = (f"Policy {key}\nCoverage {sha} | behavior=a:1 saves | callers=b:2 retries"
            f" | boundary=c:3 bytes | edges=d:4 reload\n<!-- talos:approval sha={head} role={role} -->")
    return dict(author=dict(login="bot"), body=body)
cs = [approval("reviewer", policy, head), approval("security", "a"*64, head),
      approval("adversarial", policy, "a"*40)]
gate = Judgments(cs, {"bot"}, str.splitlines)
gate.rotate(cs, head, "**Agent:** {role}", [policy]*3)
fields = io.StringIO()
with contextlib.redirect_stdout(fields):
    gate.fields()
bodies = [fields.getvalue() + "\n<!-- talos:spec -->"] + [c["body"] for c in cs]
json.dump([dict(id=i, user=dict(login="bot"), body=b) for i, b in enumerate(bodies, 1)], open(store, "w"))
TALOS_rT7K6pV
export STUB_PR_LABELS_JSON='[]'
out="$(bash "$VCS" check-approval-sha 12 --evidence-list 2>"$ERR")"
assert_contains "$out" 'role=reviewer label=review:approved state=lost' 'AC82 exact verified policy and coverage survive'
assert_contains "$out" 'role=security label=security:approved state=missing' 'AC82 stale policy does not survive'
assert_contains "$out" 'role=adversarial label=adversarial:approved state=missing' 'AC82 wrong coverage head does not survive'
finish
