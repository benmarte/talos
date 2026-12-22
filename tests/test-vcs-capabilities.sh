#!/usr/bin/env bash
# Offline capability and fault traces. No request leaves the sandbox.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export TALOS_RETRY_SLEEP_SCALE=0
unset GITHUB_TOKEN GH_TOKEN TALOS_RESULT_READONLY
sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
other=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
cfg() { printf '%s\n' "$1" > talos.pipeline.json; }
call() { out="$(bash "$VCS" "$@" 2>err)"; rc=$?; err="$(cat err)"; }
field() { printf '%s' "$out" | python3 -I -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"; }
trace() { cat "$GH_LOG" "$CURL_LOG"; }
clear_trace() { : > "$GH_LOG"; : > "$CURL_LOG"; }

call capabilities
assert_eq '0 git github github github' "$rc $(field source) $(field tracker) $(field review) $(field ci)" 'no configuration keeps GitHub over Git'
cfg '{"vcs":{"provider":"file"}}'
call capabilities
assert_eq '0 none file False False' "$rc $(field review) $(field tracker) $(field hosted_review) $(field conditional_merge)" 'file mode advertises no hosted review or merge'
printf '%s\n' '- [ ] task' > plan.md
TALOS_RESULT_READONLY=1 call list-issues
assert_eq '2 - [ ] task' "$rc $(cat plan.md)" 'file issue enumeration may assign IDs so cannot run in read-only mode'

for entry in '"source":"svn"' '"source":["git"]' '"tracker":null' '"tracker":"gitlab"' '"review":"azure"' '"ci":"file"' '"ci":"secret-sentinel"' '"ci":"github\n"'; do
  cfg "{\"vcs\":{$entry,\"token_command\":\"touch token-called; echo secret-sentinel\"}}"
  call capabilities
  assert_eq '2 False' "$rc $(field compatible)" "invalid combination: $entry"
  assert_not_contains "$out$err" 'secret-sentinel' 'report excludes supplied values'
  call comment-issue 1 message
  assert_eq 2 "$rc" 'incompatible selection refuses a write to any adapter'
  assert_not_contains "$out$err" 'secret-sentinel' 'refusal excludes supplied values'
done
cfg '{broken'
call capabilities
assert_eq '2 config-unreadable' "$rc $(field reason)" 'unreadable config is not a compatible default'
call comment-pr 9 message
assert_eq 2 "$rc" 'malformed config cannot write using defaults'
cfg '{"agents":{"runner":"custom","runner_cmd":"secret-sentinel","model":"private-model"},"vcs":{"token_command":"touch token-called; echo secret-sentinel"}}'
call capabilities
assert_eq '0 custom configured' "$rc $(field runner) $(field model)" 'report distinguishes runner selection from model selection'
assert_not_contains "$out$err" 'private-model' 'model value is not printed'
assert_not_contains "$out$err" 'secret-sentinel' 'commands are not printed'
for verb in post-approval post-verdict comment-pr label-issue merge-pr unknown-verb list-needs-owner draft-append checkout-pr; do
  TALOS_RESULT_READONLY=1 call "$verb" 9 --clear-answered
  assert_eq '2' "$rc" "structured runner refuses $verb"
  assert_contains "$err" 'reason=result-readonly' 'denied before argument handling'
done
assert_file_absent token-called 'no credential command on a report or refusal'
assert_eq '' "$(trace)" 'no transport traffic on report or refusal'

cfg '{"vcs":{"provider":"github","tracker":"github-api","review":"github","ci":"github-api","repo":"acme/widget"}}'
STUB_PR_HEAD_SHA="$sha" TALOS_RESULT_READONLY=1 call pr-head 9
assert_eq "0 $sha" "$rc $out" 'read-only review can still resolve a head through gh'
clear_trace
call list-issues
assert_eq 1 "$rc" 'token-only tracker cannot fall back to the authenticated CLI'
assert_eq '' "$(trace)" 'missing tracker auth makes no request'
export GITHUB_TOKEN=test-fake-token
printf '%s\n' 'https://api.github.com/repos/acme/widget/issues?state=open&per_page=100&page=2' '' > "$CURL_LINK_QUEUE"
printf '%s\n' '[{"number":3,"title":"first","labels":[]}]' '[{"number":5,"title":"second","labels":[]}]' > "$CURL_QUEUE"
call list-issues
assert_eq 0 "$rc" 'tracker paginates with token transport'
assert_contains "$out" 'second' 'second page is included'
assert_eq '' "$(cat "$GH_LOG")" 'tracker does not invoke gh'
clear_trace
printf '%s\n' '{"state":"open"}' '403:{"message":"forbidden"}' > "$CURL_QUEUE"
call comment-issue 3 message
assert_eq 1 "$rc" 'interrupted tracker write is not reported as success'
assert_eq '' "$(cat "$GH_LOG")" 'no fallback write on review transport'
assert_not_contains "$err$out" "$GITHUB_TOKEN" 'failed write does not expose credentials'
assert_contains "$(trace)" '/issues/3/comments' 'fault injected at the write, not the state lookup'
clear_trace
printf '{"workflow_runs":[{"id":8,"head_sha":"%s","status":"queued"},{"id":9,"head_sha":"%s","status":"queued"}]}\n{}\n' "$sha" "$other" > "$CURL_QUEUE"
call cancel-ref-runs "$sha"
assert_eq_ctx 0 "$rc" 'supported mixed CI cancellation succeeds' "$err"
assert_contains "$(cat "$CURL_LOG")" '/runs/8/cancel' 'only the requested SHA is cancelled by the CI transport'
assert_not_contains "$(trace)" '/runs/9/cancel' 'another SHA is left running'
assert_eq '' "$(cat "$GH_LOG")" 'CI does not leak to the review transport'

cfg '{"vcs":{"provider":"github-api","ci":"file","repo":"acme/widget"},"merge":{"required_checks":["build"]}}'
call capabilities
assert_eq '0 file False' "$rc $(field ci) $(field cancel_runs)" 'hosted review with local evidence has no cancel support'
clear_trace
call cancel-pr-runs 9
assert_eq '2' "$rc" 'file CI never cancels hosted runs'
call rerun-ci --sha "$sha"
assert_eq '1' "$rc" 'unsupported rerun is not a running job for the queue to poll'
assert_eq '' "$(trace)" 'unsupported control does not even query the host'
mkdir -p .git/talos-checks
store=".git/talos-checks/$sha.tsv"
heads() { printf '{"head":{"sha":"%s"}}\n' "$sha" "$1" > "$CURL_QUEUE"; }
heads "$sha"; call pr-checks-required 9
assert_eq 2 "$rc" 'missing evidence stays pending'
printf 'build\tpass\t1s\t\n' > "$store"
heads "$other"; call pr-checks-required 9
assert_eq 2 "$rc" 'stale green evidence cannot approve a moved head'
heads "$sha"; call pr-checks-required 9
assert_eq_ctx 0 "$rc" 'green evidence for the same head passes' "$err"
heads "$sha"; call pr-checks 9
assert_eq "0 $(printf 'build\tpass\t1s\t')" "$rc $out" 'raw checks use the same table'
printf 'build\tcancel\t1s\t\n' > "$store"
heads "$sha"; call pr-checks-required 9
assert_eq 1 "$rc" 'cancel is failed evidence'
printf 'build\tpass\t1s\t\n' >> "$store"
heads "$sha"; call pr-checks-required 9
assert_eq 2 "$rc" 'conflicting rows do not pass'
rm "$store"; ln -s "$SANDBOX/talos.pipeline.json" "$store"
heads "$sha"; call pr-checks-required 9
assert_eq 2 "$rc" 'linked evidence cannot satisfy the gate'
rm "$store"; printf 'build\tpass\t1s\t\n' > "$store"
cfg '{"vcs":{"provider":"gitlab","repo":"acme/widget","ci":"file"},"merge":{"required_checks":["build"]}}'
STUB_GITLAB_MR_VIEW="{\"sha\":\"$sha\"}" call pr-checks-required 9
assert_eq_ctx 0 "$rc" 'GitLab MR head can use local SHA evidence' "$err"
clear_trace
call merge-pr 9 --sha "$sha"
assert_eq 0 "$rc" 'conditional write still belongs to the review host'
assert_contains "$(trace)" "mr merge 9 --sha $sha" 'merge retains the reviewed head condition'
finish
