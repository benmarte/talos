#!/usr/bin/env bash
# test-providers.sh — regression tests for the gitlab, azure, and teams adapters.
# Uses stub CLIs on PATH (glab, az, curl) so no real credentials are needed.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
NOTIFY="$TALOS_ROOT/scripts/pipeline-notify.sh"

# ── GitLab adapter ────────────────────────────────────────────────────────────
echo "  [gitlab]"

cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "gitlab"}}
EOF

# comment-issue → glab issue note
: > "$GH_LOG"
bash "$VCS" comment-issue 5 "findings body" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "issue note 5" "gitlab comment-issue invokes glab issue note"
assert_contains "$log" "--message findings body" "gitlab comment-issue passes body with --message"

# label-issue --add → glab issue update --label
: > "$GH_LOG"
bash "$VCS" label-issue 5 --add "pipeline:review" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "issue update 5" "gitlab label-issue --add invokes glab issue update"
assert_contains "$log" "--label pipeline:review" "gitlab label-issue --add maps to --label"

# label-issue --remove → glab issue update --unlabel
: > "$GH_LOG"
bash "$VCS" label-issue 5 --remove "pipeline:dev" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "issue update 5" "gitlab label-issue --remove invokes glab issue update"
assert_contains "$log" "--unlabel pipeline:dev" "gitlab label-issue --remove maps to --unlabel"

# close-issue → glab issue note + glab issue close
: > "$GH_LOG"
bash "$VCS" close-issue 5 "resolved" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "issue note 5" "gitlab close-issue posts a note before closing"
assert_contains "$log" "issue close 5" "gitlab close-issue closes the issue"
: > "$GH_LOG"
STUB_GITLAB_ISSUE_NOTE_FAIL=1 bash "$VCS" close-issue 5 "resolved" >/dev/null 2>&1; rc=$?
assert_eq 1 "$rc" "AC1 gitlab close-issue exits non-zero when the note is not posted"
assert_not_contains "$(cat "$GH_LOG")" "issue close 5" "AC1 gitlab close-issue leaves the issue open when the note fails"
# #1633: a retried close adds no second note; an issue's notes are readable.
: > "$GH_LOG"
bash "$VCS" close-issue 5 --no-comment >/dev/null 2>&1; rc=$?
log="$(cat "$GH_LOG")"
assert_eq 0 "$rc" "AC6 gitlab close-issue --no-comment exits 0"
assert_contains "$log" "issue close 5" "AC6 gitlab close-issue --no-comment closes the issue"
assert_not_contains "$log" "issue note" "AC6 gitlab close-issue --no-comment posts no note"
out="$(bash "$VCS" --dry-run read-comments 5 --work-item 2>&1)"
assert_contains "$out" "/issues/5/notes" "AC11 gitlab read-comments --work-item reads the issue's notes, where the marker is"

# create-pr → glab mr create --head ... --target-branch ...
: > "$GH_LOG"
printf 'test PR body' > "$SANDBOX/body.txt"
bash "$VCS" create-pr "fix/branch" "PR title" "$SANDBOX/body.txt" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "mr create" "gitlab create-pr invokes glab mr create"
assert_contains "$log" "--head fix/branch" "gitlab create-pr passes source branch"
assert_contains "$log" "--target-branch" "gitlab create-pr passes target-branch flag"

# merge-pr → glab mr merge
: > "$GH_LOG"
bash "$VCS" merge-pr 7 >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "mr merge 7" "gitlab merge-pr invokes glab mr merge"

# approve-pr with body → glab mr approve + glab mr note (note fallback)
: > "$GH_LOG"
bash "$VCS" approve-pr 7 "LGTM" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "mr approve 7" "gitlab approve-pr invokes glab mr approve"
assert_contains "$log" "mr note 7" "gitlab approve-pr posts body as a separate note"
assert_contains "$log" "--message LGTM" "gitlab approve-pr note includes the body"

# ── Issue #171: list-issues/list-prs stay capped on gitlab -- warn loudly ────
# glab has no "fetch every page" flag, so the cap stays; a result that lands
# exactly on it must warn on stderr naming the cap rather than pretending the
# list is complete.
: > "$GH_LOG"
_171_gl_issues="$(python3 -c "
import json
print(json.dumps([{'iid': i, 'title': 't'+str(i), 'state': 'opened'} for i in range(1, 101)]))
")"
err="$(STUB_GITLAB_ISSUE_LIST="$_171_gl_issues" bash "$VCS" list-issues 2>&1 >/dev/null)"
assert_contains "$err" "WARNING result capped at 100" "gitlab list-issues warns loudly when landing exactly on the --per-page cap"

: > "$GH_LOG"
_171_gl_issues_under="$(python3 -c "
import json
print(json.dumps([{'iid': i, 'title': 't'+str(i), 'state': 'opened'} for i in range(1, 6)]))
")"
out="$(STUB_GITLAB_ISSUE_LIST="$_171_gl_issues_under" bash "$VCS" list-issues 2>&1)"
assert_not_contains "$out" "WARNING result capped" "gitlab list-issues does not warn when under the cap"

: > "$GH_LOG"
_171_gl_mrs="$(python3 -c "
import json
print(json.dumps([{'iid': i, 'title': 't'+str(i), 'state': 'opened', 'sourceBranch': 'b'+str(i)} for i in range(1, 101)]))
")"
err="$(STUB_GITLAB_MR_LIST="$_171_gl_mrs" bash "$VCS" list-prs 2>&1 >/dev/null)"
assert_contains "$err" "WARNING result capped at 100" "gitlab list-prs warns loudly when landing exactly on the --per-page cap"

# ── Azure DevOps adapter ──────────────────────────────────────────────────────
echo "  [azure]"

cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "myrepo", "azure": {"org_url": "https://dev.azure.com/testorg", "project": "myproj"}}}
EOF

# comment-issue → az rest POST to the work-item comments endpoint
# (`az boards work-item comment add` does not exist in the azure-devops extension)
: > "$GH_LOG"
bash "$VCS" comment-issue 5 "azure comment" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[rest] [--method] [post]" "azure comment-issue posts via az rest"
assert_contains "$log" "workItems/5/comments" "azure comment-issue targets the work-item comments endpoint"
assert_contains "$log" "azure comment" "azure comment-issue includes the body text"

# view-issue → az boards work-item show
: > "$GH_LOG"
bash "$VCS" view-issue 5 >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[boards] [work-item] [show]" "azure view-issue invokes work-item show"
assert_contains "$log" "[--id] [5]" "azure view-issue passes correct id"

# list-issues → az boards query --wiql (there is no `az boards work-item list`)
: > "$GH_LOG"
bash "$VCS" list-issues >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[boards] [query]" "azure list-issues invokes az boards query"
assert_contains "$log" "[--wiql]" "azure list-issues passes a WIQL query"
assert_not_contains "$log" "[work-item] [list]" "azure list-issues does not call nonexistent work-item list"

# ── Issue #278: WIQL has no "SELECT TOP N" -- ADO rejects it (TF51006) ──────
# #171 capped azure list-issues with "SELECT TOP 1000 ..." in the WIQL text,
# which the real service refuses ("missing a FROM clause ... caused by «1000»"),
# so every azure run had an empty queue. The stub never validates WIQL, so pin
# the query text itself: it must start with "SELECT [System.Id]" and never
# carry a TOP clause.
: > "$GH_LOG"
bash "$VCS" list-issues >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_not_contains "$log" "SELECT TOP" "azure list-issues WIQL carries no TOP clause (#278: WIQL has none; ADO rejects it with TF51006)"
assert_contains "$log" "[SELECT [System.Id]," "azure list-issues WIQL starts with the select list, not a cap"

# ── Issue #171: list-issues/list-prs stay capped on azure -- warn loudly ────
# `az boards query` has no --top flag and WIQL has no TOP clause (#278), so the
# only ceiling is ADO's own 20000-item flat-query limit; a result landing
# exactly on it must warn.
# 20000 items is too big for an env var (ARG_MAX), so the stub reads a file.
_171_az_items_file="$SANDBOX/az-workitems-20000.json"
python3 -c "
import json
print(json.dumps([{'id': i, 'fields': {'System.Title': 't'+str(i), 'System.State': 'New'}} for i in range(1, 20001)]))
" > "$_171_az_items_file"
err="$(STUB_AZURE_WORKITEM_LIST_FILE="$_171_az_items_file" bash "$VCS" list-issues 2>&1 >/dev/null)"
assert_contains "$err" "WARNING result capped at 20000" "azure list-issues warns loudly when landing exactly on ADO's 20000-item WIQL ceiling"

_171_az_items_under="$(python3 -c "
import json
print(json.dumps([{'id': i, 'fields': {'System.Title': 't'+str(i), 'System.State': 'New'}} for i in range(1, 6)]))
")"
out="$(STUB_AZURE_WORKITEM_LIST="$_171_az_items_under" bash "$VCS" list-issues 2>&1)"
assert_not_contains "$out" "WARNING result capped" "azure list-issues does not warn when under the cap"

_171_az_prs="$(python3 -c "
import json
print(json.dumps([{'pullRequestId': i, 'title': 't'+str(i), 'status': 'active'} for i in range(1, 1001)]))
")"
err="$(STUB_AZURE_PR_LIST="$_171_az_prs" bash "$VCS" list-prs 2>&1 >/dev/null)"
assert_contains "$err" "WARNING result capped at 1000" "azure list-prs warns loudly when landing exactly on the --top ceiling"

# label-issue needs an org URL (az rest is absolute); set it for these tests.
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/testorg"}}}
EOF

# label-issue tag-merge: stub returns "bug; ui"; add "backend"
# → Python merges the set and PATCHes System.Tags via `az rest` (json-patch).
: > "$GH_LOG"
bash "$VCS" label-issue 5 --add "backend" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[rest] [--method] [patch]" "azure label-issue PATCHes via az rest"
assert_contains "$log" "workitems/5" "azure label-issue targets the correct work item URL"
assert_contains "$log" "https://dev.azure.com/testorg" "azure label-issue uses the configured org URL"
assert_contains "$log" "application/json-patch+json" "azure label-issue sends a json-patch media type"
# Body (echoed by the stub) carries the merged tag set:
assert_contains "$log" "backend" "azure label-issue adds new tag"
assert_contains "$log" "bug" "azure label-issue preserves existing tag: bug"
assert_contains "$log" "ui" "azure label-issue preserves existing tag: ui"
assert_contains "$log" "System.Tags" "azure label-issue patches the System.Tags field"

# label-issue remove: stub returns "bug; ui"; remove "ui" → only "bug" remains.
# This is the case the old --tags/--fields path could not do (append-only).
: > "$GH_LOG"
bash "$VCS" label-issue 5 --remove "ui" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
body_line="$(printf '%s' "$log" | grep '^AZ BODY:')"
assert_contains "$body_line" "bug" "azure label-issue remove keeps the surviving tag"
assert_not_contains "$body_line" "ui" "azure label-issue remove actually drops the removed tag"
assert_contains "$log" "[--method] [patch]" "azure label-issue remove issues a PATCH"

# #298: close-issue moves the item to the configured terminal state (not a
# hardcoded Done) and strips every pipeline:* tag with a json-patch replace.
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/testorg", "project": "proj"}}, "board": {"azure_states": {"done": "Closed"}}}
EOF
: > "$GH_LOG"
STUB_AZURE_WORKITEM_TAGS="pipeline:review; bug; pipeline:qa" bash "$VCS" close-issue 157 "merged" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[work-item] [update] [--id] [157] [--state] [Closed]" "#298 azure close-issue uses board.azure_states.done"
assert_not_contains "$log" "[--state] [Done]" "#298 azure close-issue no longer hardcodes Done"
patch_line="$(printf '%s\n' "$log" | grep '^AZ BODY:' | grep 'System.Tags')"
assert_contains "$patch_line" '"op": "replace"' "#298 azure close-issue replaces System.Tags (the --fields path only appends)"
assert_contains "$patch_line" '"value": "bug"' "#298 azure close-issue keeps non-pipeline tags and drops every pipeline:* tag"
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/testorg", "project": "proj"}}}
EOF
: > "$GH_LOG"
bash "$VCS" close-issue 5 "merged" >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[--state] [Done]" "#298 azure close-issue defaults the terminal state to Done"
assert_not_contains "$(printf '%s\n' "$log" | grep '^AZ BODY:')" "/fields/System.Tags" \
  "#298 azure close-issue skips the tag patch when no pipeline:* tag is set"

# #1633: the `az devops configure` project keeps its inner spaces (only the ends
# are trimmed) and is percent-encoded in URL paths.
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/testorg"}}}
EOF
export STUB_AZURE_CONFIGURE_LIST='project = My Project  ' STUB_CURRENT_USER=bot
export STUB_AZURE_WI_COMMENTS='{"comments":[]}'
_1633_url="https://dev.azure.com/testorg/My%20Project"
: > "$GH_LOG"
bash "$VCS" close-issue 5 "merged" >/dev/null 2>&1; rc=$?
log="$(cat "$GH_LOG")"
assert_eq 0 "$rc" "AC1 azure close-issue exits 0 with a spaced default project"
assert_contains "$log" "$_1633_url/_apis/wit/workItems/5/comments" "AC1 the comment URL encodes the project"
assert_not_contains "$log" "/MyProject/" "AC1 the space is not removed"
out="$(bash "$VCS" record-attempt 5 developer 2>/dev/null)"
assert_contains "$out" "$_1633_url/_workitems/edit/5" "AC1 record-attempt prints the encoded web URL"
: > "$GH_LOG"
bash "$VCS" read-comments 5 --work-item >/dev/null 2>&1
bash "$VCS" label-pr 7 --add qa:pass >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "$_1633_url/_apis/wit/workItems/5/comments" "AC2 the work-item comment read encodes the project"
assert_contains "$log" "$_1633_url/_apis/git/repositories/widget/pullRequests/7/labels" "AC2 a Git REST verb encodes the project"
: > "$GH_LOG"
STUB_AZURE_WORKITEM_TAGS="bug; pipeline:qa" bash "$VCS" close-issue 5 --no-comment >/dev/null 2>&1; rc=$?
log="$(cat "$GH_LOG")"
assert_eq 0 "$rc" "AC6 azure close-issue --no-comment exits 0"
assert_contains "$log" "[work-item] [update] [--id] [5] [--state] [Done]" "AC6 azure close-issue --no-comment sets the done State"
assert_contains "$(printf '%s\n' "$log" | grep '^AZ BODY:')" '"value": "bug"' "AC6 azure close-issue --no-comment strips the pipeline:* tags"
assert_not_contains "$log" "/comments" "AC6 azure close-issue --no-comment posts no comment"
unset STUB_AZURE_CONFIGURE_LIST STUB_CURRENT_USER STUB_AZURE_WI_COMMENTS

# Restore config without org_url for remaining tests
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure"}}
EOF

# merge-pr → az repos pr update --status completed
: > "$GH_LOG"
bash "$VCS" merge-pr 7 >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[repos] [pr] [update]" "azure merge-pr invokes repos pr update"
assert_contains "$log" "[--status] [completed]" "azure merge-pr sets status to completed"

# create-pr → az repos pr create must pass --repository (az requires it)
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "myrepo"}}
EOF
printf 'pr body' > body.txt
: > "$GH_LOG"
bash "$VCS" create-pr "feature/x" "PR title" body.txt >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[repos] [pr] [create]" "azure create-pr invokes repos pr create"
assert_contains "$log" "[--repository] [myrepo]" "azure create-pr passes --repository (required by az)"
assert_contains "$log" "[--source-branch] [feature/x]" "azure create-pr passes source branch"
assert_not_contains "$log" "--work-items" "azure create-pr links no work item when the branch has no issue-N"

# #298: a fix/issue-N-* branch links work item N and completes it on merge,
# so ADO closes the item natively even when a human completes the PR.
: > "$GH_LOG"
bash "$VCS" create-pr "fix/issue-157-guard" "PR title" body.txt >/dev/null 2>&1
log="$(cat "$GH_LOG")"
assert_contains "$log" "[--work-items] [157]" "#298 azure create-pr links the work item parsed from the branch"
assert_contains "$log" "[--transition-work-items] [true]" "#298 azure create-pr transitions linked work items on completion"
: > "$GH_LOG"
bash "$VCS" create-pr "feat/issue-1570" "PR title" body.txt >/dev/null 2>&1
assert_contains "$(cat "$GH_LOG")" "[--work-items] [1570]" "#298 azure create-pr accepts a trailing issue-N branch"
# Restore config without repo for remaining tests
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure"}}
EOF

# missing-extension error path: AZ_STUB_NO_EXT=1 → exit 1 with clear message
err="$(AZ_STUB_NO_EXT=1 bash "$VCS" comment-issue 5 "hi" 2>&1)"; rc=$?
assert_eq "1" "$rc" "azure adapter exits 1 when azure-devops extension is missing"
assert_contains "$err" "azure-devops extension missing" "azure adapter reports missing extension clearly"

# ── Azure: create-issue opens a work item (GitHub-Projects parity) ────────────
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "myrepo", "azure": {"org_url": "https://dev.azure.com/testorg", "project": "myproj", "work_item_type": "Product Backlog Item", "area_path": "TeamAreaPath"}}}
EOF
printf 'issue body' > "$SANDBOX/ci.txt"
out="$(bash "$VCS" --dry-run create-issue "New work item" "$SANDBOX/ci.txt" --label pipeline:ready 2>&1)"
assert_contains "$out" "boards work-item create" "azure create-issue invokes az boards work-item create"
assert_contains "$out" "--type Product Backlog Item" "azure create-issue uses the configured work-item type"
assert_contains "$out" "TeamAreaPath" "azure create-issue targets the configured area path"
assert_contains "$out" "System.Tags=pipeline:ready" "azure create-issue maps --label to a tag"

# ── Azure: markdown body → HTML (ADO Description/comment fields render HTML) ────
# GitHub-flavored markdown (e.g. planner sub-issues) must be converted or it
# shows raw '#'/'**'/'- [ ]' text on the board.
printf '# Heading\n\nSome **bold** and `code`.\n\n- [ ] T1 do a thing\n- [x] T2 done\n\n| ID | Task |\n| --- | --- |\n| T1 | seed |\n' > "$SANDBOX/md.txt"
md_asserts() {  # $1=converter -- the same HTML whichever converter the host has
  out="$(bash "$VCS" --dry-run create-issue "MD" "$SANDBOX/md.txt" --label pipeline:ready 2>&1)"
  assert_contains "$out" "<h1>Heading</h1>" "AC3 azure create-issue converts markdown headings to HTML ($1)"
  assert_contains "$out" "<strong>bold</strong>" "AC3 azure create-issue converts bold to HTML ($1)"
  assert_contains "$out" "<code>code</code>" "AC3 azure create-issue converts inline code to HTML ($1)"
  assert_contains "$out" "<table" "AC3 azure create-issue converts GFM tables to HTML ($1)"
  assert_contains "$out" "☐ T1" "AC3 azure create-issue renders unchecked task boxes ($1)"
  assert_contains "$out" "☑ T2" "AC3 azure create-issue renders checked task boxes ($1)"
}
# Pin the built-in fallback: a pandoc that exits 127 and no markdown module for
# the `python3 -I -` call (the shims of tests/test-azure-wi-line-breaks.sh).
MD_PIN="$SANDBOX/md-pin"; mkdir -p "$MD_PIN"; _real_py="$(command -v python3)"
printf '#!/bin/bash\nexit 127\n' > "$MD_PIN/pandoc"
cat > "$MD_PIN/python3" <<EOF
#!/bin/bash
if [ "\${1:-}" = "-I" ] && [ "\${2:-}" = "-" ]; then
  script="\$(cat)"; shift 2
  exec "$_real_py" -I -c "import sys; sys.modules['markdown'] = None"\$'\n'"\$script" "\$@"
fi
exec "$_real_py" "\$@"
EOF
chmod +x "$MD_PIN/pandoc" "$MD_PIN/python3"
_saved_path="$PATH"; PATH="$MD_PIN:$PATH"; md_asserts fallback; PATH="$_saved_path"
if command -v pandoc >/dev/null 2>&1; then md_asserts pandoc; fi

# Already-HTML bodies pass through untouched (not double-escaped).
printf '<h1>Already HTML</h1>\n<p>keep</p>' > "$SANDBOX/html.txt"
out="$(bash "$VCS" --dry-run create-issue "H" "$SANDBOX/html.txt" 2>&1)"
assert_contains "$out" "<h1>Already HTML</h1>" "azure create-issue passes through existing HTML"
case "$out" in *"&lt;h1"*) fail "HTML body was double-escaped" ;; *) pass "azure create-issue does not double-escape HTML" ;; esac

# Work-item comments are HTML fields too → markdown converted (PR threads are not).
out="$(bash "$VCS" --dry-run comment-issue 5 "**Agent:** validator — CONFIRMED" 2>&1)"
assert_contains "$out" "<strong>Agent:</strong>" "azure comment-issue converts markdown to HTML"

# ── Azure: PR-review verbs (label-pr / comment-pr / diff-pr / checkout-pr) ─────
out="$(bash "$VCS" --dry-run label-pr 7 --add qa:pass --remove pipeline:review 2>&1)"
assert_contains "$out" "pullRequests/7/labels" "azure label-pr targets the PR labels endpoint"
assert_contains "$out" "qa:pass" "azure label-pr add includes the label name"
assert_contains "$out" "resolve id" "azure label-pr remove resolves label id (ADO rejects ':' in URL path)"

out="$(bash "$VCS" --dry-run comment-pr 7 "looks good" 2>&1)"
assert_contains "$out" "pullRequests/7/threads" "azure comment-pr posts a PR comment thread"

out="$(bash "$VCS" --dry-run diff-pr 7 2>&1)"
assert_contains "$out" "git diff origin/main...origin/fix/issue-5-x" "azure diff-pr diffs source vs target via git (no checkout)"

out="$(bash "$VCS" --dry-run checkout-pr 7 2>&1)"
assert_contains "$out" "git checkout --detach FETCH_HEAD" "azure checkout-pr detaches to avoid worktree branch conflict"

# ── Azure: board status maps pipeline status → work-item State ────────────────
STATUS="$TALOS_ROOT/scripts/pipeline-status.sh"
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/testorg"}}, "board": {"enabled": true}}
EOF
out="$(bash "$STATUS" --dry-run 5 "In progress" 2>&1)"
assert_contains "$out" "work-item update --id 5 --state Committed" "azure board status maps 'In progress' → Committed"
out="$(bash "$STATUS" --dry-run 5 "Done" 2>&1)"
assert_contains "$out" "--state Done" "azure board status maps 'Done' → Done"
out="$(bash "$STATUS" --dry-run 5 "Blocked" 2>&1)"
assert_contains "$out" "unchanged" "azure board status leaves state unchanged for Blocked (no default mapping)"

# ── Teams notifications ───────────────────────────────────────────────────────
echo "  [teams]"

# Debug mode: TEAMS_WEBHOOK_URL set + PIPELINE_NOTIFY_DEBUG=1 → prints text, no curl
: > "$CURL_LOG"
out="$(TEAMS_WEBHOOK_URL="https://outlook.office.com/webhook/test" \
  PIPELINE_NOTIFY_DEBUG=1 \
  PIPELINE_ISSUE_TITLE="My Issue" \
  bash "$NOTIFY" info "#5" "teams debug message" 5 2>&1)"
assert_contains "$out" "[pipeline-notify DEBUG] TEAMS" "teams debug mode prints DEBUG line"
assert_contains "$out" "teams debug message" "teams debug mode output includes message text"
assert_not_contains "$(cat "$CURL_LOG")" "outlook.office.com" "teams debug mode does not call curl"

# Real post: TEAMS_WEBHOOK_URL set, no debug → curl log contains webhook URL + AdaptiveCard
: > "$CURL_LOG"
TEAMS_WEBHOOK_URL="https://outlook.office.com/webhook/test" \
  PIPELINE_ISSUE_TITLE="My Issue" \
  bash "$NOTIFY" info "#5" "teams real message" 5 >/dev/null 2>&1
log="$(cat "$CURL_LOG")"
assert_contains "$log" "outlook.office.com/webhook/test" "teams real post hits the webhook URL"
assert_contains "$log" "AdaptiveCard" "teams payload contains AdaptiveCard type"
assert_contains "$log" "teams real message" "teams payload contains the message text"

# No webhook: TEAMS_WEBHOOK_URL unset → no curl call at all
: > "$CURL_LOG"
PIPELINE_ISSUE_TITLE="My Issue" \
  bash "$NOTIFY" info "#5" "no teams" 5 >/dev/null 2>&1
assert_not_contains "$(cat "$CURL_LOG")" "outlook.office.com" "no TEAMS_WEBHOOK_URL means no curl call"

finish
