#!/usr/bin/env bash
# test-design-built-providers.sh -- the `talos:design` comment's rules (#1661) on every
# provider, run with /bin/bash (3.2 on macOS). Offline: the gh, curl, glab and az stubs.
# Each provider's comment is read back with its own `read-comments`.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export TALOS_RETRY_SLEEP_SCALE=0 CLAUDE_CONFIG_DIR="$SANDBOX/cc" STUB_GH_FIXTURES=1
git config user.email "test@talos.invalid"
git config user.name "talos-test"

DD="$SANDBOX/.talos/design"
DS="$SANDBOX/.talos/design-shots"
QS="$SANDBOX/.talos/qa-shots"
STATE="$SANDBOX/state"
mkdir -p "$DD" "$DS" "$QS" "$STATE" || exit 1
mkpng() {  # <file> <width>: a PNG header with that pixel width
  python3 -I -c 'import struct, sys; open(sys.argv[1], "wb").write(b"\x89PNG\r\n\x1a\n" + struct.pack(">I", 13) + b"IHDR" + struct.pack(">II", int(sys.argv[2]), 800) + b"\x08\x06\0\0\0")' "$1" "$2"
}
for f in a c; do mkpng "$DS/$f-1280.png" 1280; mkpng "$DS/$f-390.png" 390; done
for f in b d; do mkpng "$QS/$f-1280.png" 1280; mkpng "$QS/$f-390.png" 390; done
mkpng "$DS/flow-1.png" 640
mkpng "$DS/shot-12.png" 1280
mkpng "$QS/page-99.png" 1280
printf '\377\330\377\340jpeg' > "$QS/x.jpg"
printf 'kind: flow\n\n```mermaid\nflowchart LR\n  a --> b\n```\n' > "$STATE/section.md"

PROV=""
use_prov() {  # <provider>: config, identity and an empty comment store
  PROV="$1"
  rm -rf "${STATE:?}/${PROV:?}" && mkdir -p "$STATE/$PROV/gl" || exit 1
  git remote set-url origin git@github.com:acme/widget.git
  case "$PROV" in
    github|github-api)
      if [ "$PROV" = github ]; then github_leg gh; else github_leg curl; fi
      mkdir -p "$STATE/$PROV/evid" || exit 1
      export STUB_CURRENT_USER=owner STUB_EVIDENCE_DIR="$STATE/$PROV/evid" ;;
    gitlab)
      git remote set-url origin git@gitlab.com:acme/widget.git
      printf '%s\n' '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}}' > talos.pipeline.json
      export STUB_CURRENT_USER=bot STUB_GITLAB_POST_AUTHOR=bot STUB_GITLAB_STATE_DIR="$STATE/$PROV/gl" ;;
    azure)
      printf '%s\n' '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}' > talos.pipeline.json
      export STUB_CURRENT_USER="bot@acme.com" STUB_AZURE_POST_AUTHOR="bot@acme.com" ;;
  esac
}
on_issue() {  # <n>: that issue's comments (the curl and az stubs keep one store each)
  case "$PROV" in
    github|github-api)
      export STUB_COMMENT_STORE="$STATE/$PROV/store-$1.json"
      [ -f "$STUB_COMMENT_STORE" ] || printf '[]' > "$STUB_COMMENT_STORE" ;;
    azure)
      export STUB_AZURE_STATE_DIR="$STATE/$PROV/wi-$1" STUB_AZURE_GIT_DIR="$STATE/$PROV/git"
      mkdir -p "$STUB_AZURE_STATE_DIR" "$STUB_AZURE_GIT_DIR" || exit 1 ;;
  esac
}
design() {  # <issue> <args...>: attach-design under /bin/bash; sets RC and OUT
  local _n="$1"; shift
  on_issue "$_n"
  OUT="$(/bin/bash "$VCS" attach-design "$_n" "$@" 2>&1)"; RC=$?
}
bodies() {  # <issue>: DESIGN = how many design comments it has, BODY = their markdown
  local _wi=""
  on_issue "$1"
  case "$PROV" in gitlab|azure) _wi=--work-item ;; esac
  BODY="$(/bin/bash "$VCS" read-comments "$1" $_wi 2>/dev/null | python3 -I -c '
import json, sys
found = [c["body"] for c in json.load(sys.stdin).get("comments", []) if c["body"].rstrip().endswith("<!-- talos:design -->")]
print(len(found))
print("\n".join(found))')"
  DESIGN="${BODY%%$'\n'*}"
  BODY="${BODY#*$'\n'}"
}
cell() {  # <width> <1 Proposed|2 Built>: that cell of BODY's table (with or without outer pipes)
  python3 -I -c '
import sys
for line in sys.argv[1].split("\n"):
    parts = [p.strip() for p in line.strip().strip("|").split("|")]
    if len(parts) == 3 and parts[0] == sys.argv[2] + " px":
        print(parts[int(sys.argv[3])])' "$BODY" "$1" "$2"
}

# ── AC5: every mode on every provider ────────────────────────────────────────
digest1280="$(python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$DS/a-1280.png")"
for P in github github-api gitlab azure; do
  use_prov "$P"
  design 7 "$DS/a-1280.png" "$DS/a-390.png"
  assert_eq_ctx "0" "$RC" "AC5 [$P] the plain call exits 0" "$OUT"
  design 7 --built "$QS/b-1280.png" "$QS/b-390.png"
  assert_eq_ctx "0" "$RC" "AC5 [$P] --built exits 0" "$OUT"
  bodies 7; seven="$BODY"
  proposed="$(cell 1280 1)"
  assert_contains "$proposed" "$digest1280-a-1280.png" "AC5 [$P] the table links the versioned proposal"
  design 8 --merged 5 01234567 --section-file "$STATE/section.md"
  assert_eq_ctx "0" "$RC" "AC5 [$P] --merged on an issue with no design comment exits 0" "$OUT"
  bodies 8
  assert_eq "1" "$DESIGN" "AC5 [$P] issue 8 has exactly one design comment"
  bodies 7
  assert_eq "$seven" "$BODY" "AC5 [$P] a call for issue 8 leaves issue 7's comment unchanged"
  design 7 --merged 5 01234567
  assert_eq_ctx "0" "$RC" "AC5 [$P] --merged on an existing comment exits 0" "$OUT"
  bodies 7
  assert_eq "1" "$DESIGN" "AC5 [$P] issue 7 has exactly one design comment"
  assert_contains "$BODY" "Built in PR " "AC5 [$P] the existing comment gained the Built in PR line"
  assert_eq "$proposed" "$(cell 1280 1)" "AC5 [$P] --merged preserves the proposal link"
  assert_contains "$(cell 1280 2)" "b-1280.png" "AC5 [$P] --merged kept the table"
done
printf '%s\n' '{"vcs": {"provider": "file"}}' > talos.pipeline.json
for args in "$DS/a-1280.png" "--built $QS/b-1280.png" "--merged 5 01234567"; do
  OUT="$(/bin/bash "$VCS" attach-design 7 $args 2>&1)"; RC=$?
  assert_eq_ctx "2" "$RC" "AC5 [file] attach-design ${args%% *} exits 2" "$OUT"
done

# ── AC6, AC17: a --built call replaces the Built column ──────────────────────
use_prov github-api
design 7 "$DS/a-1280.png" "$DS/a-390.png"
design 7 --built "$QS/b-1280.png" "$QS/b-390.png"
design 7 --built "$QS/d-1280.png" "$QS/d-390.png"
bodies 7
assert_contains "$(cell 1280 2)$(cell 390 2)" "d-1280.png" "AC6 the second call's images are in the Built cells"
assert_not_contains "$BODY" "b-1280.png" "AC6 the first call's 1280 image is gone"
assert_not_contains "$BODY" "b-390.png" "AC6 the first call's 390 image is gone"
assert_contains "$(cell 1280 1)" "$digest1280-a-1280.png" "AC6 the Proposed column is kept"
STUB_EVIDENCE_PUT_FAIL=b-1280 design 7 --built "$QS/b-1280.png" "$QS/b-390.png"
bodies 7
assert_contains "$(cell 1280 2)" "b-1280.png: not attached (" "AC17 a failed upload shows 'not attached' in the 1280 Built cell"
assert_not_contains "$(cell 1280 2)" "![" "AC17 no earlier image stays in that cell"

# ── AC8: azure, designer -> --built -> designer ──────────────────────────────
use_prov azure
design 7 "$DS/a-1280.png" "$DS/a-390.png"
design 7 --built --pr 5 "$QS/b-1280.png" "$QS/b-390.png"
design 7 "$DS/c-1280.png" "$DS/c-390.png"
assert_eq_ctx "0" "$RC" "AC8 the second designer call exits 0" "$OUT"
bodies 7
assert_contains "$(cell 1280 1)" "c-1280.png" "AC8 the 1280 row is still in the table"
assert_contains "$(cell 390 1)" "c-390.png" "AC8 the 390 row is still in the table"
assert_contains "$(cell 1280 2)" "b-1280.png" "AC8 the 1280 Built image is kept"
assert_contains "$(cell 390 2)" "b-390.png" "AC8 the 390 Built image is kept"
assert_not_contains "$BODY" "a-1280.png" "AC8 the designer call replaced the Proposed column"
assert_contains "$BODY" "Pull request: !5" "AC8 the Pull request line is kept"

# ── AC9: a designer call keeps the Built in PR line and the Mermaid section ──
for P in github-api azure; do
  use_prov "$P"
  design 7 --merged 5 01234567 --section-file "$STATE/section.md"
  design 7 "$DS/flow-1.png"
  bodies 7
  assert_eq "1" "$DESIGN" "AC9 [$P] still one design comment"
  assert_contains "$BODY" "Built in PR " "AC9 [$P] the Built in PR line is kept"
  assert_contains "$BODY" "flowchart LR" "AC9 [$P] the Mermaid section is kept"
  assert_contains "$BODY" "flow-1.png" "AC9 [$P] the designer's picture is listed"
done

# ── AC10: rows come from the PNG header ──────────────────────────────────────
use_prov github-api
design 7 "$DS/shot-12.png"
design 7 --built "$QS/page-99.png"
bodies 7
assert_contains "$(cell 1280 1)" "shot-12.png" "AC10 a 1280 px wide shot-12.png is in the 1280 row"
assert_contains "$(cell 1280 2)" "page-99.png" "AC10 page-99.png is in the same row"
assert_not_contains "$BODY" "| 12 px" "AC10 digits in a name make no row"
: > "$CURL_LOG"
design 7 --built "$QS/x.jpg"
assert_eq "1" "$RC" "AC10 a JPEG given to --built is refused"
assert_eq "0" "$(wc -c < "$CURL_LOG" | tr -d ' ')" "AC10 nothing is called for the JPEG"

# ── AC11: one folder list per mode ───────────────────────────────────────────
use_prov github-api
design 7 --built "$DS/a-1280.png"
assert_eq_ctx "1" "$RC" "AC11 --built refuses a file under .talos/design-shots" "$OUT"
design 7 --built "$QS/b-1280.png"
assert_eq_ctx "0" "$RC" "AC11 --built accepts a file under .talos/qa-shots" "$OUT"
design 7 "$QS/b-1280.png"
assert_eq_ctx "1" "$RC" "AC11 the plain mode refuses a file under .talos/qa-shots" "$OUT"

# ── AC12: native references ──────────────────────────────────────────────────
for P in github gitlab azure; do
  use_prov "$P"
  design 7 --built --pr 5 "$QS/b-1280.png"
  design 7 --merged 5 01234567
  bodies 7
  want='!5'; [ "$P" != github ] || want='#5'
  assert_contains "$BODY" "Pull request: $want" "AC12 [$P] the Pull request line names $want"
  assert_contains "$BODY" "Built in PR $want (01234567)" "AC12 [$P] the Built in PR line names $want"
done

# ── AC13: the size check is on the rendered body ─────────────────────────────
use_prov github-api
python3 -I -c 'print("x" * 65000)' > "$STATE/big.md"
design 7 --merged 5 01234567 --section-file "$STATE/big.md"
assert_eq "0" "$RC" "AC13 a comment just under the cap is posted"
bodies 7; before="$BODY"
design 7 "$DS/a-1280.png" "$DS/a-390.png" "$DS/c-1280.png" "$DS/c-390.png" "$DS/flow-1.png" "$DS/shot-12.png"
assert_eq "1" "$RC" "AC13 a call whose rendered body is over the cap exits 1"
assert_contains "${OUT:0:400}" "nothing posted" "AC13 it says nothing was posted"
bodies 7
[ "$before" = "$BODY" ] && same=yes || same=no
assert_eq "yes" "$same" "AC13 the comment is unchanged"

# ── AC14: the merge commit's sha, on every provider ──────────────────────────
HEAD_SHA=0123456789abcdef0123456789abcdef01234567
MERGE_SHA=fedcba9876543210fedcba9876543210fedcba98
GH_PR="{\"merged_at\": \"2026-12-01T00:00:00Z\", \"merge_commit_sha\": \"$MERGE_SHA\", \"head\": {\"sha\": \"$HEAD_SHA\"}}"
for P in github github-api gitlab azure; do
  use_prov "$P"
  out="$(STUB_GH_PR_RAW="$GH_PR" \
    STUB_GITLAB_MR_VIEW="{\"state\": \"merged\", \"sha\": \"$HEAD_SHA\", \"merge_commit_sha\": null, \"squash_commit_sha\": \"$MERGE_SHA\"}" \
    STUB_AZURE_PR_5="{\"status\": \"completed\", \"lastMergeSourceCommit\": {\"commitId\": \"$HEAD_SHA\"}, \"lastMergeCommit\": {\"commitId\": \"$MERGE_SHA\"}}" \
    /bin/bash "$VCS" pr-merge-commit 5 2>/dev/null)"
  assert_eq "$MERGE_SHA" "$out" "AC14 [$P] pr-merge-commit names the base branch's commit of a squash merge"
done

# post-merge, AC14 to AC16: a scripts copy whose pipeline-vcs.sh is the real one for
# the verbs the design step uses and a journaling stub for every other call.
GS="$SANDBOX/gs"; STUB_DIR="$SANDBOX/stub"; export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" || exit 1
cp "$TALOS_ROOT"/scripts/* "$GS/"
printf '%s\n' '#!/usr/bin/env bash' \
  'printf "%s\n" "$*" >> "${STUB_DIR:?}/journal"' \
  'case "${1:-}" in read-comments|attach-design|current-user|pr-merge-commit) exec bash "'"$VCS"'" "$@" ;; esac' \
  'case "${1:-}" in pr-closes-issue) echo closes ;; pr-head) echo '"$HEAD_SHA"' ;; list-prs|list-issues) echo "[]" ;; list-assignees) exit 2 ;; esac' \
  'exit 0' > "$GS/pipeline-vcs.sh"
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-mergebase.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
printf '#!/usr/bin/env bash\necho "talos:checkout state=kept"\nexit 0\n' > "$GS/pipeline-worktree.sh"

use_prov github-api
github_leg curl ', "roles": {"designer": true}'
merged_spec() {  # <kind line> [<marker comment>]: a fresh store holding one PM spec
  on_issue 9
  python3 -I -c '
import json, sys
spec = "**PM spec:**\n\nGoal.\n\n## Design\n\n%s\n\n```mermaid\nflowchart LR\n  a --> b\n```\n" % sys.argv[1]
rows = [spec] + [m for m in sys.argv[3:] if m]
json.dump([{"id": 11 + i, "user": {"login": "owner"}, "body": b, "created_at": "2026-12-20T00:00:0%dZ" % i,
            "html_url": "https://github.com/acme/widget/issues/9#issuecomment-%d" % (11 + i)} for i, b in enumerate(rows)],
          open(sys.argv[2], "w"))' "$1" "$STUB_COMMENT_STORE" "${2:-}"
}
pm() { : > "$STUB_DIR/journal"; STUB_GH_PR_RAW="$GH_PR" /bin/bash "$GS/talos.sh" post-merge 5 9 "$@" >"$SANDBOX/pm.out" 2>"$SANDBOX/pm.err"; }
design_calls() { grep -cE '^(attach-design|pr-merge-commit|view-issue 9 --spec)' "$STUB_DIR/journal" || true; }

merged_spec 'kind: flow'
pm
bodies 9
assert_contains "$BODY" "Built in PR #5 (fedcba98)" "AC14 post-merge names the merge commit of a squash merge"
assert_not_contains "$BODY" "01234567" "AC14 the PR head is not named"

for kind in 'kind: `flow`' '**kind:** flow'; do
  merged_spec "$kind"
  pm
  bodies 9
  assert_contains "$BODY" "Built in PR #5 (fedcba98)" "AC15 a spec saying '$kind' gets the line"
done

merged_spec 'kind: flow' $'closed\n<!-- talos:issue-closed pr=5 -->'
pm
assert_contains "$(cat "$SANDBOX/pm.out")" "recorded=yes" "AC16 the merge is already recorded"
assert_eq "0" "$(design_calls)" "AC16 a recorded merge makes no design-comment read or write"
merged_spec 'kind: flow'
pm --heal
assert_eq "0" "$(design_calls)" "AC16 a heal makes no design-comment read or write"

finish
