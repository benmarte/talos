#!/usr/bin/env bash
# test-qa-verdict-digest-1109.sh -- post-verdict dedups on head SHA + verdict content (#1109).
#   AC1 the last line is `<!-- talos:qa-verdict sha=<head> digest=<64 hex> -->`, the digest the
#       SHA-256 of the comment text before that line
#   AC2 two FAILs at one head with different bodies post two comments, each with its own digest;
#       the second exits 0 and ensures the blocked labels
#   AC3 (same) two identical calls post one comment; the second exits 0, labels still applied
#   AC4 a thread with only a legacy sha-only marker at the head: a new FAIL posts a digest comment
#   AC5 a different --summary with the same body posts a second comment
#   AC6 (same) a QA PASS after a digest-marked FAIL removes pipeline:blocked (PR and issue)
# AC7-AC9 are prose. The real pipeline-vcs.sh runs on the stateful gh stub, as
# tests/test-qa-fail-verdict-814.sh does.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
OUTSIDE="$SANDBOX/outside"
mkdir -p "$OUTSIDE" || exit 1
SHA_A="aabb1122ccdd3344eeff556677889900aabb1122"
SHA_B="bbcc2233ddee4455ff00667788990011bbcc2233"
CSTORE="$SANDBOX/cs1109.json"
export PIPELINE_REPO=acme/widget
export STUB_COMMENT_STORE="$CSTORE" STUB_CURRENT_USER=bot STUB_PR_HEAD_SHA="$SHA_A"
export STUB_PR_LABELS_JSON='[{"name":"pipeline:blocked"},{"name":"pipeline:review"},{"name":"qa:pass"}]'
BODY_ENV=$'AC1 could not run: the browser failed to start\n\nNo code change needed.'
BODY_REAL=$'AC3 the layout overflows at 375 px\n\nFix: max-width: 100% on .card.'

fresh() { printf '[]' > "$CSTORE"; : > "$GH_LOG"; }
store_count() { python3 -I -c 'import json,sys; print(len(json.load(open(sys.argv[1]))))' "$CSTORE"; }
store_body() { python3 -I -c 'import json,sys; sys.stdout.write(json.load(open(sys.argv[1]))[int(sys.argv[2])]["body"])' "$CSTORE" "$1"; }
# last_line N / digest_ok N: the Nth comment's last line; "ok" when its digest is
# the SHA-256 of the text before that line (trailing whitespace dropped).
last_line() { store_body "$1" | python3 -I -c 'import sys; print(sys.stdin.read().rstrip().rsplit("\n", 1)[-1])'; }
digest_ok() {
  store_body "$1" | python3 -I -c '
import hashlib, re, sys
head, _, last = sys.stdin.read().rstrip().rpartition("\n")
m = re.fullmatch(r"<!-- talos:qa-verdict sha=[0-9a-f]{40} digest=([0-9a-f]{64}) -->", last)
print("ok" if m and m.group(1) == hashlib.sha256(head.rstrip().encode()).hexdigest() else "bad")'
}
# pv BODY [ARGS...]: post-verdict on PR 9 of issue 5, BODY on stdin.
pv() { local _b="$1"; shift; printf '%s\n' "$_b" | (cd "$OUTSIDE" && bash "$VCS" post-verdict 9 qa --fail --issue 5 "$@" --body-file - > /dev/null 2> "$SANDBOX/pv.err"); }
pr_blocked_adds() { grep -c 'issues/9/labels payload=.*pipeline:blocked' "$GH_LOG" || true; }
blocked_removed() { grep -c -- "-X DELETE .*issues/$1/labels/pipeline%3Ablocked" "$GH_LOG" || true; }

# ── AC1 ──────────────────────────────────────────────────────────────────────
fresh
pv "$BODY_ENV"; RC=$?
assert_eq "0" "$RC" "AC1 post-verdict exits 0" "$(cat "$SANDBOX/pv.err")"
assert_eq "1" "$(store_count)" "AC1 one comment posted"
L1="$(last_line 0)"
assert_contains "$L1" "<!-- talos:qa-verdict sha=$SHA_A digest=" "AC1 the last line is the digest marker at the PR head"
assert_eq "ok" "$(digest_ok 0)" "AC1 the digest is the SHA-256 of the comment text before the marker"

# ── AC2 ──────────────────────────────────────────────────────────────────────
: > "$GH_LOG"
pv "$BODY_REAL"; RC=$?
assert_eq "0" "$RC" "AC2 the second, different FAIL exits 0" "$(cat "$SANDBOX/pv.err")"
assert_eq "2" "$(store_count)" "AC2 a different body at the same head posts a second comment"
assert_contains "$(store_body 1 2>/dev/null)" "overflows at 375 px" "AC2 the second comment carries the new finding"
assert_eq "ok" "$(digest_ok 1 2>/dev/null)" "AC2 the second comment carries its own valid digest"
assert_not_contains "$L1" "$(last_line 1 2>/dev/null | sed 's/.*digest=//')" "AC2 the two digests differ"
assert_eq "1" "$(pr_blocked_adds)" "AC2 the second call ensures pipeline:blocked on the PR"

# ── AC3 ──────────────────────────────────────────────────────────────────────
fresh
pv "$BODY_REAL"
: > "$GH_LOG"
pv "$BODY_REAL"; RC=$?
assert_eq "0" "$RC" "AC3 an identical repeat exits 0"
assert_eq "1" "$(store_count)" "AC3 an identical repeat posts nothing"
assert_eq "1" "$(pr_blocked_adds)" "AC3 an identical repeat still applies the blocked labels"

# ── AC4 ──────────────────────────────────────────────────────────────────────
python3 -I -c '
import json, sys
body = "**Agent:** qa (talos)\n\n**QA:** FAIL — old\n\n<!-- talos:qa-verdict sha=%s -->" % sys.argv[2]
json.dump([{"id": 5001, "user": {"login": "bot"}, "body": body, "created_at": "2026-10-03T00:00:00Z",
            "html_url": "https://github.com/acme/widget/pull/9#issuecomment-5001"}], open(sys.argv[1], "w"))' "$CSTORE" "$SHA_A"
: > "$GH_LOG"
pv "$BODY_ENV"; RC=$?
assert_eq "0" "$RC" "AC4 a FAIL beside a legacy sha-only marker exits 0"
assert_eq "2" "$(store_count)" "AC4 a legacy sha-only marker is no duplicate: the FAIL is posted"
assert_eq "ok" "$(digest_ok 1 2>/dev/null)" "AC4 the new comment carries the digest marker"

# ── AC5 ──────────────────────────────────────────────────────────────────────
fresh
pv "$BODY_REAL" --summary "first summary"
pv "$BODY_REAL" --summary "second summary"; RC=$?
assert_eq "0" "$RC" "AC5 the second call exits 0"
assert_eq "2" "$(store_count)" "AC5 a different --summary with the same body posts a second comment"

# ── AC6 ──────────────────────────────────────────────────────────────────────
fresh
pv "$BODY_REAL"
assert_eq "ok" "$(digest_ok 0)" "AC6 the FAIL is digest-marked"
(cd "$OUTSIDE" && STUB_PR_HEAD_SHA="$SHA_B" bash "$VCS" post-approval 9 qa --issue 5 > /dev/null 2> "$SANDBOX/a.err" < /dev/null); RC=$?
assert_eq "0" "$RC" "AC6 the QA PASS exits 0" "$(cat "$SANDBOX/a.err")"
assert_eq "1" "$(blocked_removed 9)" "AC6 the PASS removes pipeline:blocked from the PR"
assert_eq "1" "$(blocked_removed 5)" "AC6 the PASS removes pipeline:blocked from the issue"

finish
