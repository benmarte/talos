#!/usr/bin/env bash
# Exercise real adapter writes and authenticated post-merge reads against the
# offline transports. The label gate happened earlier than any request below.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh" TALOS_RETRY_SLEEP_SCALE=0 GITHUB_TOKEN=offline-guard-token
unset TALOS_MERGE_TREE TALOS_MERGE_BASE_SHA TALOS_PASS_CACHE
export TALOS_MERGE_ISSUE=5 TALOS_MERGE_PR_LABELS='' TALOS_MERGE_ISSUE_LABELS=''
export head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
base=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
pr='{"number":9,"state":"open","labels":[],"head":{"sha":"'"$head"'"},"base":{"ref":"main","sha":"'"$base"'"}}'
issue='{"number":5,"state":"open","labels":[]}'
reset_trace() { : > "$CURL_LOG"; : > "$GH_LOG"; printf '%s\n' "$@" > "$CURL_QUEUE"; }
merge() { bash "$VCS" merge-pr 9 --sha "$head" >out 2>err; rc=$?; }
refused() {
  merge
  assert_eq_ctx '5 0' "$rc $(grep -Ec $'\t(PUT|POST|PATCH|DELETE)$' "$CURL_LOG")" "$1" "$(cat err) $(cat "$CURL_LOG")"
}

github_leg gh
for stale in '{"number":5,"state":"open","labels":[{"name":"pipeline:blocked"}]}' \
             '{"number":5,"state":"open","labels":[{"name":"bug"}]}' \
             '{"number":5,"state":"open"}' '{"number":5,"state":"open","labels":{}}' \
             '{"number":5,"state":"open","labels":[{"name":"a\nb"}]}' \
             '{"number":6,"state":"open","labels":[]}' '403:{"message":"denied"}'; do
  reset_trace "$pr" "$stale" '{"merged":true}'
  refused "changed or unreadable issue alone invalidates the gate: $stale"
done
reset_trace "${pr/main/other}" "$issue"
refused 'a retargeted pull does not land on another branch'
reset_trace "${pr/$head/$base}" "$issue"
refused 'a moved head invalidates the gate before the write'
reset_trace "$pr" "$issue"
TALOS_MERGE_BASE_SHA="$head" TALOS_MERGE_TREE="$base" refused 'changed queue base fails before the write'
reset_trace "$pr" "$issue"
TALOS_MERGE_BASE_SHA="$base" refused 'a queue snapshot without the tested tree is not a direct merge'
reset_trace "$pr" "$issue"
TALOS_MERGE_PR_LABELS=skip-qa refused 'removing a PR label invalidates the gate'
reset_trace "$pr" '{"number":5,"state":"open","labels":[{"name":"skip-qa"}]}'
TALOS_MERGE_PR_LABELS=skip-qa refused 'moving a label between authorities changes the snapshot'
reset_trace "$pr" "$issue" '409:{"message":"head changed"}'
merge
assert_eq '5 1' "$rc $(grep -c '/pulls/9/merge' "$CURL_LOG")" 'provider CAS refuses a move after the last read'
assert_contains "$(cat "$CURL_LOG")" "\"sha\": \"$head\"" 'write retains the full approved head condition'
reset_trace "$pr" "$issue" '429:{}' '{"merged":true}'
merge
assert_eq '5 1' "$rc $(grep -c '/pulls/9/merge' "$CURL_LOG")" 'a throttled write cannot retry the stale gate'
reset_trace "$pr" "$issue" '{"merged":false}'
merge
assert_eq 5 "$rc" 'declined merge in a success envelope is not a landing'
reset_trace "$pr" "$issue" '{}'
merge
assert_eq 1 "$rc" 'an unreadable merge response is not a known refusal'

# The issue read must not borrow an authenticated review session. Also check
# that ordering is immaterial and that punctuation is part of a label name.
printf '%s\n' '{"vcs":{"provider":"github","tracker":"github-api","repo":"acme/widget"}}' > talos.pipeline.json
reset_trace "$pr" '{"number":5,"state":"open","labels":[{"name":"bug"},{"name":"one, two"}]}' '{"merged":true}'
TALOS_MERGE_BASE_SHA='' TALOS_MERGE_TREE='' TALOS_MERGE_ISSUE_LABELS=$'one, two\nbug' merge
assert_eq_ctx 0 "$rc" 'matching independent sets can land through mixed transports' "$(cat err)"
assert_contains "$(grep '/issues/5' "$CURL_LOG")" 'Authorization: Bearer' 'tracker read uses token transport'
assert_not_contains "$(grep '/pulls/9' "$CURL_LOG")" 'Authorization: Bearer' 'review transport still makes the conditional write'

# A competing landing while a label writer is inside the provider call must
# time out, not proceed unlocked. Elide only the sleeps in this nested request.
github_leg curl
mkdir -p bin
export stub_curl="$STUBS_DIR/curl"
cat > bin/curl <<'SH'
#!/usr/bin/env bash
case "$*" in
  */issues/5/labels*)
    bash "$VCS" merge-pr 9 --sha "$head" >nested.out 2>nested.err
    echo "$?" > nested.rc ;;
esac
exec "$stub_curl" "$@"
SH
printf '#!/bin/sh\nexec /bin/sleep 0\n' > bin/sleep
chmod +x bin/curl bin/sleep
reset_trace "$pr" "$issue" '{"merged":true}'
PATH="$PWD/bin:$PATH" bash "$VCS" label-issue 5 --add pipeline:blocked >out 2>err
assert_eq_ctx '0 5 0' "$? $(cat nested.rc) $(grep -c '/pulls/9' "$CURL_LOG")" 'an in-flight issue label write excludes the final landing reads and write' "$(cat err nested.err)"

# The authenticated receipt names the landed commit, never a guessed branch
# tip. Use a real object and a local-only origin for the shared verifier.
printf 'tested\n' > version
git add version && git commit -qm tested && git push -q "$SANDBOX_ORIGIN_REPO" HEAD:main || exit 1
receipt="$(git rev-parse HEAD)"
tree="$(git rev-parse 'HEAD^{tree}')"
landed='{"merged_at":"2026-12-01T00:00:00Z","merge_commit_sha":"'"$receipt"'"}'
for expected in "$tree" "$base"; do
  reset_trace "$pr" "$issue" '{"merged":true}' "$landed"
  : > journal
  TALOS_WRITE_LOG="$PWD/journal" TALOS_MERGE_BASE_SHA="$base" TALOS_MERGE_TREE="$expected" merge
  want=0; [ "$expected" = "$tree" ] || want=6
  assert_eq_ctx "$want merge-pr 1" "$rc $(cat journal) $(grep -c '/pulls/9/merge' "$CURL_LOG")" 'tree result never loses or repeats the provider write' "$(cat err)"
done

printf '%s\n' '{"vcs":{"provider":"gitlab","repo":"acme/widget"}}' > talos.pipeline.json
export STUB_GITLAB_MR_VIEW='{"iid":9,"state":"opened","sha":"'"$head"'","target_branch":"main","labels":[]}'
reset_trace
STUB_GITLAB_ISSUE_VIEW='{"iid":5,"state":"opened","labels":["bug"]}' merge
assert_eq '5 0' "$rc $(grep -c 'mr merge' "$GH_LOG")" 'GitLab issue-only edit prevents a merge'
STUB_GITLAB_ISSUE_VIEW='{"iid":5,"state":"opened","labels":[]}' merge
assert_eq_ctx '0 1' "$rc $(grep -c "mr merge 9 --sha $head --auto-merge=false" "$GH_LOG")" 'GitLab must not defer a guarded write to a future pipeline' "$(cat err)"

printf '%s\n' '{"vcs":{"provider":"azure","repo":"acme/widget","azure":{"org_url":"https://dev.azure.com/acme","project":"demo"}}}' > talos.pipeline.json
export STUB_AZURE_PR_9='{"pullRequestId":9,"status":"active","lastMergeSourceCommit":{"commitId":"'"$head"'"},"targetRefName":"refs/heads/main"}'
export STUB_AZURE_PR_LABELS='{"value":[]}'
reset_trace
STUB_AZURE_WORKITEM_JSON='{"id":5,"fields":{"System.State":"Active","System.Tags":"bug; pipeline:blocked"}}' merge
assert_eq '5 0' "$rc $(grep -c '\[patch\]' "$GH_LOG")" 'Azure work-item tags prevent a stale completion'
for fields in '{}' '{"System.State":null}' '{"System.State":1}' '{"System.State":" "}' \
              '{"System.State":"Closed"}' '{"System.State":"Done"}' '{"System.State":"Removed"}' \
              '{"System.State":" closed "}'; do
  reset_trace
  STUB_AZURE_WORKITEM_JSON="{\"id\":5,\"fields\":$fields}" merge
  assert_eq '5 0' "$rc $(grep -c '\[patch\]' "$GH_LOG")" "Azure refuses terminal or unreadable state: $fields"
done
STUB_AZURE_WORKITEM_SHOW_FAIL=1 merge
assert_eq '5 0' "$rc $(grep -c '\[patch\]' "$GH_LOG")" 'Azure refuses a failed work-item read'
reset_trace
TALOS_MERGE_ISSUE_LABELS=$'bug\nui' STUB_AZURE_PR_PATCH_RESPONSE='{"pullRequestId":9,"status":"completed"}' merge
assert_eq_ctx '0 1' "$rc $(grep -c '\[patch\]' "$GH_LOG")" 'Azure New work item with matching tags can land' "$(cat err)"
reset_trace
export STUB_AZURE_WORKITEM_JSON='{"id":5,"fields":{"System.State":"In Progress","System.Title":"no tags"}}'
STUB_AZURE_PR_PATCH_RESPONSE='{"pullRequestId":9,"status":"active"}' merge
assert_eq '6 1' "$rc $(grep -c '\[patch\]' "$GH_LOG")" 'an asynchronous Azure acknowledgement is not a confirmed landing'
reset_trace
STUB_AZURE_PR_PATCH_RESPONSE='{"pullRequestId":9,"status":"completed"}' merge
assert_eq_ctx '0 1' "$rc $(grep -c "^AZ BODY: .*lastMergeSourceCommit.*$head" "$GH_LOG")" 'Azure completes a matching PR with its source commit condition' "$(cat err)"

# A different Azure target must not inherit a pending landing for the same PR.
scope() {
  local SCRIPT_DIR="$TALOS_ROOT/scripts"
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
  . "$SCRIPT_DIR/pipeline-landing.sh"
  _talos_base_branch() { printf 'main\n'; }
  _landing_scope
}
original="$(scope)" || exit 1
printf '%s\n' '{"vcs":{"provider":"azure","repo":"acme/widget"}}' > talos.pipeline.json
export STUB_AZURE_CONFIGURE_LIST=$'organization = https://dev.azure.com/acme/\nproject = demo'
assert_eq "$original" "$(scope)" 'equivalent CLI defaults resolve to the same Azure target'
for defaults in "${STUB_AZURE_CONFIGURE_LIST/acme/other}" "${STUB_AZURE_CONFIGURE_LIST/demo/demo two}"; do
  changed="$(STUB_AZURE_CONFIGURE_LIST="$defaults" scope)" || exit 1
  assert_not_contains "$changed" "$original" "changing Azure target invalidates recovery: $defaults"
done
(STUB_AZURE_CONFIGURE_LIST='project = demo' scope >/dev/null)
assert_eq 1 "$?" 'missing Azure organization prevents recovery'
finish
