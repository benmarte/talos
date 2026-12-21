#!/usr/bin/env bash
# test-design-built.sh -- the issue shows what was proposed next to what was built
# (#1661, slice 4 of the designer stage). Offline: the curl stub's comment store.
#   AC1 `attach-design <n> --built <file>...` turns the one `talos:design` comment
#       into a Proposed / Built table, one row per width, built files kept under
#       issue-<n>/design/built/
#   AC2 `talos.sh post-merge` on a `kind: flow` spec leaves one `Built in PR #<pr>
#       (<sha8>)` line in the `talos:design` comment, also when it runs twice
#   AC3 an issue whose spec has no `## Design` section gets no design comment
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export TALOS_RETRY_SLEEP_SCALE=0
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
git config user.email "test@talos.invalid"
git config user.name "talos-test"

DD="$SANDBOX/.talos/design"
EV="$SANDBOX/.talos/design-shots"
mkdir -p "$DD" "$EV" || exit 1
for f in a-1280 a-390 b-1280 b-390; do printf '\211PNG\r\n\032\n\000\001%s' "$f" > "$EV/$f.png"; done
export STUB_GH_FIXTURES=1

github_leg curl ', "roles": {"designer": true}'
EVD="$SANDBOX/evid"; STORE="$SANDBOX/store.json"
mkdir -p "$EVD" || exit 1
export STUB_EVIDENCE_DIR="$EVD" STUB_COMMENT_STORE="$STORE" STUB_CURRENT_USER=owner
printf '[]' > "$STORE"; : > "$CURL_LOG"

store_bodies() {  # the comment store's bodies, one JSON string per line
  python3 -I -c '
import json, sys
for c in json.load(open(sys.argv[1])):
    print(json.dumps(c["body"]))' "$1"
}
design_bodies() {  # the bodies of the talos:design comments, raw
  python3 -I -c '
import json, sys
for c in json.load(open(sys.argv[1])):
    if c["body"].rstrip().endswith("<!-- talos:design -->"):
        print(c["body"])' "$1"
}

# ── AC1 ──────────────────────────────────────────────────────────────────────
bash "$VCS" attach-design 7 "$EV/a-1280.png" "$EV/a-390.png" >/dev/null 2>"$SANDBOX/err"
: > "$CURL_LOG"
bash "$VCS" attach-design 7 --built "$EV/b-1280.png" "$EV/b-390.png" >/dev/null 2>"$SANDBOX/err"; rc=$?
assert_eq "0" "$rc" "AC1 attach-design --built exits 0"
body="$(design_bodies "$STORE")"
assert_eq "1" "$(store_bodies "$STORE" | grep -c .)" "AC1 exactly one comment on the issue"
assert_contains "$body" "| Proposed | Built |" "AC1 the table has Proposed and Built columns"
row1280="$(printf '%s\n' "$body" | grep '^|' | grep '1280' || true)"
row390="$(printf '%s\n' "$body" | grep '^|' | grep '390' || true)"
assert_contains "$row1280" "![a-1280.png](" "AC1 the 1280 row holds the proposed image"
assert_contains "$row1280" "![b-1280.png](" "AC1 the 1280 row holds the built image"
assert_contains "$row390" "![a-390.png](" "AC1 the 390 row holds the proposed image"
assert_contains "$row390" "![b-390.png](" "AC1 the 390 row holds the built image"
assert_not_contains "$row1280" "390.png" "AC1 the 1280 row holds no 390 image"
assert_contains "$(cat "$CURL_LOG")" "issue-7/design/built/b-1280.png" "AC1 the built files go under issue-7/design/built/"
assert_not_contains "$(cat "$CURL_LOG")" "issue-7/design/b-1280.png" "AC1 no built file lands beside the comp"

#     A browser screenshot has no width in its name (`page-<time>Z.png`) and QA's land in
#     .talos/qa-shots: the PNG's own width pairs them, and two at one width share a cell.
QS="$SANDBOX/.talos/qa-shots"; mkdir -p "$QS" || exit 1
mkpng() {  # <file> <width>: a PNG header with that pixel width
  python3 -I -c 'import struct, sys; open(sys.argv[1], "wb").write(b"\x89PNG\r\n\x1a\n" + struct.pack(">I", 13) + b"IHDR" + struct.pack(">II", int(sys.argv[2]), 800) + b"\x08\x06\0\0\0")' "$1" "$2"
}
mkpng "$EV/page-2026-12-21T18-00-00-001Z.png" 1280; mkpng "$EV/page-2026-12-21T18-00-00-002Z.png" 390
mkpng "$QS/page-2026-12-21T18-05-00-001Z.png" 1280; mkpng "$QS/page-2026-12-21T18-05-00-002Z.png" 390
mkpng "$QS/page-2026-12-21T18-05-00-003Z.png" 1280
printf '[]' > "$STORE"
bash "$VCS" attach-design 8 "$EV"/page-*.png >/dev/null 2>&1
bash "$VCS" attach-design 8 --built "$QS"/page-*.png >/dev/null 2>"$SANDBOX/err"; rc=$?
assert_eq "0" "$rc" "AC1 --built takes screenshots from .talos/qa-shots"
body="$(design_bodies "$STORE")"
row1280="$(printf '%s\n' "$body" | grep '^| 1280 px' || true)"
assert_contains "$row1280" "18-00-00-001Z-1280.png" "AC1 an unnamed proposed screenshot is named after its width and sits in the 1280 row"
assert_eq "2" "$(printf '%s' "$row1280" | grep -o '!\[page-2026-12-21T18-05-00-00[0-9]Z-1280.png' | wc -l | tr -d ' ')" "AC1 two built screenshots at one width both show in the 1280 row"
assert_contains "$(printf '%s\n' "$body" | grep '^| 390 px')" "18-05-00-002Z-390.png" "AC1 the unnamed built 390 screenshot sits in the 390 row"

# ── AC2, AC3: post-merge ─────────────────────────────────────────────────────
# A scripts copy whose pipeline-vcs.sh is the real one for the three verbs the
# design step uses and a journaling stub for every other call; every other script
# a post-merge calls is a no-op stub.
GS="$SANDBOX/gs"; STUB_DIR="$SANDBOX/stub"; export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" || exit 1
cp "$TALOS_ROOT"/scripts/* "$GS/"
printf '%s\n' '#!/usr/bin/env bash' \
  'case "${1:-}" in view-issue|read-comments|attach-design|current-user) exec bash "'"$VCS"'" "$@" ;; esac' \
  'printf "%s\n" "$*" >> "${STUB_DIR:?}/journal"' \
  'case "${1:-}" in pr-closes-issue) echo closes ;; pr-head) echo 0123456789abcdef0123456789abcdef01234567 ;; list-prs|list-issues) echo "[]" ;; list-assignees) exit 2 ;; esac' \
  'exit 0' > "$GS/pipeline-vcs.sh"
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-mergebase.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
printf '#!/usr/bin/env bash\necho "talos:checkout state=kept"\nexit 0\n' > "$GS/pipeline-worktree.sh"

spec_comment() {  # <body>: the comment store holding one PM spec comment
  python3 -I -c '
import json, sys
json.dump([{"id": 11, "user": {"login": "owner"}, "body": sys.argv[1],
            "created_at": "2026-12-20T00:00:00Z", "html_url": "https://github.com/acme/widget/issues/9#issuecomment-11"}],
          open(sys.argv[2], "w"))' "$1" "$STORE"
}
FLOW_SPEC=$'**PM spec:**\n\nGoal.\n\n- [ ] AC1 (test) works\n\n**Tests:**\n- `tests/test-x.sh`\n\n## Design\n\nkind: flow\n\n```mermaid\nflowchart LR\n  a --> b\n```\n'
PLAIN_SPEC=$'**PM spec:**\n\nGoal.\n\n- [ ] AC1 (test) works\n\n**Tests:**\n- `tests/test-x.sh`\n'
pm() { bash "$GS/talos.sh" post-merge 5 9 >"$SANDBOX/pm.out" 2>"$SANDBOX/pm.err"; }

spec_comment "$FLOW_SPEC"
pm; pm
built="$(design_bodies "$STORE" | grep -c 'Built in PR #5 (01234567)' || true)"
assert_eq "1" "$(python3 -I -c 'import json,sys; print(sum(c["body"].rstrip().endswith("<!-- talos:design -->") for c in json.load(open(sys.argv[1]))))' "$STORE")" "AC2 one talos:design comment exists after two post-merge runs"
assert_eq "1" "$built" "AC2 the comment holds one 'Built in PR #5 (01234567)' line after two runs"
assert_contains "$(design_bodies "$STORE")" "flowchart LR" "AC2 a comment posted by post-merge carries the spec's Mermaid section"

spec_comment "$PLAIN_SPEC"
: > "$STUB_DIR/journal"
pm
assert_eq "1" "$(python3 -I -c 'import json,sys; print(len(json.load(open(sys.argv[1]))))' "$STORE")" "AC3 no comment is posted for a spec with no ## Design section"
assert_eq "" "$(design_bodies "$STORE")" "AC3 no talos:design comment exists"

finish
