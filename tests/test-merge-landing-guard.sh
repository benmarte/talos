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

# Credential setup fails before any request, so a guarded merge is a known
# nonwrite (5). The same failure without the landing snapshot keeps exit 1.
vcs_cfg() { printf '{"vcs":{%s}}\n' "$1" > talos.pipeline.json; }
unguarded() {
  env -u TALOS_MERGE_ISSUE -u TALOS_MERGE_PR_LABELS -u TALOS_MERGE_ISSUE_LABELS -u TALOS_MERGE_BASE_SHA \
    -u TALOS_MERGE_TREE bash "$VCS" merge-pr 9 --sha "$head" >out 2>err
  rc=$?
}
preflight() {  # $1=label $2=diagnostic
  local run want
  for run in merge unguarded; do
    want=5; [ "$run" = merge ] || want=1
    reset_trace "$pr" "$issue" '{"merged":true}'
    "$run"
    assert_eq_ctx "$want 0" "$rc $(grep -c . "$CURL_LOG")" "$1: $run exits $want with no request" "$(cat err)"
    assert_contains "$(cat err)" "$2" "$1: $run keeps the diagnostic"
  done
}
# The stored gh login and GITHUB_TOKEN both work here: neither may be used.
# The command's own exit code decides nothing.
for command in 'exit 1' 'exit 5' 'exit 28' ':'; do
  vcs_cfg '"provider":"github","repo":"acme/widget","token_command":"'"$command"'"'
  preflight "token command '$command'" 'reason=token-command-failed'
done
bash "$VCS" pr-head 9 >out 2>err
assert_eq 1 "$?" 'another verb ignores the landing snapshot and keeps its exit code'
cp -R "$TALOS_ROOT/scripts" preflight-scripts && rm preflight-scripts/pipeline-token.sh || exit 1
VCS="$PWD/preflight-scripts/pipeline-vcs.sh" preflight 'missing token helper' 'pipeline-token.sh missing'
for provider in github github-api; do
  vcs_cfg '"provider":"'"$provider"'","repo":"acme/widget"'
  GITHUB_TOKEN='' GH_TOKEN='' STUB_GH_AUTH=0 preflight "$provider without credentials" 'GITHUB_TOKEN or GH_TOKEN required'
done
vcs_cfg '"provider":"github-api","repo":"acme/widget","token_env":"BAD-NAME"'
reset_trace "$pr" "$issue" '{"merged":true}'
GITHUB_TOKEN='' GH_TOKEN='' refused 'an unusable vcs.token_env name is a refusal before the write'
vcs_cfg '"provider":"github","tracker":"github-api","repo":"acme/widget"'
reset_trace "$pr" "$issue" '{"merged":true}'
GITHUB_TOKEN='' GH_TOKEN='' refused 'a tracker without credentials is a refusal before the write'
git remote remove origin
vcs_cfg '"provider":"github-api"'
preflight 'token transport without a repository' 'cannot determine the repository'
git remote add origin git@github.com:acme/widget.git

# Working credentials change nothing after the request: a lost or unclear
# answer keeps the landing pending, whatever number curl exits with.
vcs_cfg '"provider":"github-api","repo":"acme/widget","token_command":"echo offline-minted-token"'
for raw in 5 7 28; do
  reset_trace "$pr" "$issue"
  STUB_CURL_FAIL_METHOD=PUT STUB_CURL_FAIL_RC="$raw" merge
  assert_eq_ctx '1 1' "$rc $(grep -c '/pulls/9/merge' "$CURL_LOG")" "a lost GitHub reply (curl exit $raw) keeps the landing pending" "$(cat err)"
done
reset_trace "$pr" "$issue" '503:{"message":"HTTP 401 Bad credentials"}' '{"merged":true}'
merge
assert_eq_ctx '1 1' "$rc $(grep -c '/pulls/9/merge' "$CURL_LOG")" 'a server error is not a credential refusal and is not retried' "$(cat err)"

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
gl_writes() { grep -cE 'mr merge|merge_requests/9/merge' "$GH_LOG"; }
reset_trace
STUB_GITLAB_ISSUE_VIEW='{"iid":5,"state":"opened","labels":["bug"]}' merge
assert_eq '5 0' "$rc $(gl_writes)" 'GitLab issue-only edit prevents a merge'
export STUB_GITLAB_ISSUE_VIEW='{"iid":5,"state":"opened","labels":[]}'
STUB_GITLAB_MR_VIEW="${STUB_GITLAB_MR_VIEW%\}}"',"merge_when_pipeline_succeeds":true,"head_pipeline":{"status":"running"}}' merge
assert_eq '5 0' "$rc $(gl_writes)" 'GitLab refuses an armed auto-merge whose pipeline is unfinished'
merge
assert_eq_ctx '0 1 1' "$rc $(gl_writes) $(grep -c "api --include --method PUT projects/acme%2Fwidget/merge_requests/9/merge -f sha=$head -F auto_merge=false" "$GH_LOG")" \
  'GitLab must not defer a guarded write to a future pipeline' "$(cat err)"
reset_trace
STUB_GITLAB_MR_VIEW="${STUB_GITLAB_MR_VIEW%\}}"',"merge_when_pipeline_succeeds":true}' merge
assert_eq '5 0' "$rc $(gl_writes)" 'an unknown pipeline state does not disarm an existing auto-merge'
printf '%s\n' '{"vcs":{"provider":"gitlab","repo":"https://git.example.test:8443/acme/widget.git"}}' > talos.pipeline.json
merge
assert_eq_ctx '0 1' "$rc $(grep -c 'projects/acme%2Fwidget/merge_requests/9/merge .*-R https://git.example.test:8443/acme/widget.git' "$GH_LOG")" \
  'a guarded GitLab merge targets the configured host and port, not the checkout host' "$(cat err)"
printf '%s\n' '{"vcs":{"provider":"gitlab","repo":"acme/widget"}}' > talos.pipeline.json

# <exit>|<answer>: only the HTTP status of the merge request proves a refusal.
# The exit code and the error text of glab claim one in every row.
for row in '5|405:{"message":"405 Method Not Allowed"}' '5|422:{"message":"Branch cannot be merged"}' \
           '5|401:{}' '5|403:{}' '1|409:{"message":"409 Conflict: Resource lock"}' '1|408:{}' \
           '1|503:HTTP/2.0 405 Method Not Allowed' '1|none' \
           '6|200:{"iid":9,"state":"opened","merge_when_pipeline_succeeds":true}' '6|202:{}' \
           '6|200:{"iid":8,"state":"merged"}' '6|200:HTTP/2.0 405 Method Not Allowed'; do
  for raw in 5 7; do
    [ "$raw" = 5 ] || [ "${row#*|}" = none ] || continue
    reset_trace
    STUB_GITLAB_MERGE_RESPONSE="${row#*|}" STUB_GITLAB_MERGE_RC="$raw" \
      STUB_GITLAB_MERGE_ERR='glab: 405 Method Not Allowed (HTTP 405), HTTP 429 rate limited' merge
    assert_eq_ctx "${row%%|*} 1" "$rc $(gl_writes)" "GitLab answer ${row#*|} (glab exit $raw) exits ${row%%|*} after one write" "$(cat err)"
  done
done

printf '%s\n' '{"vcs":{"provider":"azure","repo":"acme/widget","azure":{"org_url":"https://dev.azure.com/acme","project":"demo"}}}' > talos.pipeline.json
export STUB_AZURE_PR_9='{"pullRequestId":9,"status":"active","lastMergeSourceCommit":{"commitId":"'"$head"'"},"targetRefName":"refs/heads/main"}'
export STUB_AZURE_PR_LABELS='{"value":[]}'
az_writes() { cat "$GH_LOG" "$CURL_LOG" | grep -cE $'\\[patch\\]|\tPATCH$'; }
reset_trace
STUB_AZURE_WORKITEM_JSON='{"id":5,"fields":{"System.State":"Active","System.Tags":"bug; pipeline:blocked"}}' merge
assert_eq '5 0' "$rc $(az_writes)" 'Azure work-item tags prevent a stale completion'
for fields in '{}' '{"System.State":null}' '{"System.State":1}' '{"System.State":" "}' \
              '{"System.State":"Closed"}' '{"System.State":"Done"}' '{"System.State":"Removed"}' \
              '{"System.State":" closed "}'; do
  reset_trace
  STUB_AZURE_WORKITEM_JSON="{\"id\":5,\"fields\":$fields}" merge
  assert_eq '5 0' "$rc $(az_writes)" "Azure refuses terminal or unreadable state: $fields"
done
STUB_AZURE_WORKITEM_SHOW_FAIL=1 merge
assert_eq '5 0' "$rc $(az_writes)" 'Azure refuses a failed work-item read'
reset_trace '{"pullRequestId":9,"status":"completed"}'
TALOS_MERGE_ISSUE_LABELS=$'bug\nui' merge
assert_eq_ctx '0 1' "$rc $(az_writes)" 'Azure New work item with matching tags can land' "$(cat err)"
export STUB_AZURE_WORKITEM_JSON='{"id":5,"fields":{"System.State":"In Progress","System.Title":"no tags"}}'
reset_trace '{"pullRequestId":9,"status":"active"}'
merge
assert_eq '6 1' "$rc $(az_writes)" 'an asynchronous Azure acknowledgement is not a confirmed landing'
reset_trace '{"pullRequestId":9,"status":"completed"}'
merge
assert_eq_ctx '0 1 1' "$rc $(az_writes) $(grep -c "/pullRequests/9?api-version=7.1.*lastMergeSourceCommit.*$head" "$CURL_LOG")" 'Azure completes a matching PR with its source commit condition' "$(cat err)"

# As for GitLab: the status, or the error type of a 409, and never the message.
for row in '5|400:{}' '5|401:{}' '5|403:{"message":"TF401027: You need permission"}' '5|404:{}' \
           '5|409:{"typeKey":"GitPullRequestStaleException"}' \
           '1|409:{"message":"HTTP 403 GitPullRequestStaleException","typeKey":"OtherException"}' '1|409:not json' \
           '1|302:{}' '1|503:{"message":"HTTP 403 Forbidden"}' '6|202:{}' '6|200:HTTP/1.1 403 Forbidden'; do
  reset_trace "${row#*|}"
  merge
  assert_eq_ctx "${row%%|*} 1" "$rc $(az_writes)" "Azure answer ${row#*|} exits ${row%%|*} after one write" "$(cat err)"
done
for raw in 5 7 28; do
  reset_trace
  STUB_CURL_FAIL_METHOD=PATCH STUB_CURL_FAIL_RC="$raw" merge
  assert_eq '1 1' "$rc $(az_writes)" "a lost Azure reply (curl exit $raw) keeps the landing pending"
done
reset_trace
STUB_AZURE_TOKEN_FAIL=1 merge
assert_eq '5 0' "$rc $(az_writes)" 'a missing Azure token is a refusal before the write'
AZ_STUB_NO_EXT=1 merge
assert_eq '5 0' "$rc $(az_writes)" 'a missing Azure extension is a refusal before the write'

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
reset_trace
STUB_AZURE_CONFIGURE_LIST='project = demo' merge
assert_eq '5 0' "$rc $(az_writes)" 'an unresolved Azure repository is a refusal before the write'

# The guard reads labels with az rest; the merge sends the same path to curl.
printf '%s\n' '{"vcs":{"provider":"azure","repo":"Team Project/Source Repo","azure":{"org_url":"https://dev.azure.com/acme","project":"Team Project"}}}' > talos.pipeline.json
reset_trace '{"pullRequestId":9,"status":"completed"}'
merge
target='https://dev.azure.com/acme/Team%20Project/_apis/git/repositories/Source%20Repo/pullRequests/9'
assert_eq_ctx '0 1' "$rc $(az_writes)" 'a spaced Azure repository can land once' "$(cat err)"
assert_contains "$(cat "$GH_LOG")" "$target/labels?" 'the final label check targets the encoded repository'
assert_contains "$(cat "$CURL_LOG")" "$target?api-version=7.1" 'the completion PATCH targets that same repository'

printf '%s\n' '{"vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/acme","project":"Team Project"}}}' > talos.pipeline.json
for origin in 'https://dev.azure.com/acme/Team%20Project/_git' 'git@ssh.dev.azure.com:v3/acme/Team%20Project'; do
  git config remote.origin.url "$origin/Source%20Repo"
  reset_trace '{"pullRequestId":9,"status":"completed"}'
  merge
  assert_eq_ctx '0 1' "$rc $(az_writes)" "$origin: one guarded completion" "$(cat err)"
  assert_contains "$(cat "$GH_LOG")" "$target/labels?" "$origin: guard the correct repository"
  assert_contains "$(cat "$CURL_LOG")" "$target?api-version=7.1" "$origin: complete in the same repository"
done
git config remote.origin.url "$origin/Other%2FRepo"
reset_trace
merge
assert_eq '5 0' "$rc $(az_writes)" 'an encoded path separator cannot change the target repository'
finish
