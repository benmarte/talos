#!/usr/bin/env bash
# Exercise first-shape evidence against immutable, unreachable Git objects and a
# local provider fixture. No checkout, branch, credential or network is needed.
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
cp "$TALOS_ROOT/scripts/change_evidence.py" . || exit 1
cat > pipeline-vcs.sh <<'VCS'
[ -z "${TALOS_CHANGE_KEY:-}${TALOS_CHANGE_CACHE:-}" ] || exit 90
printf '%s\n' "$1" >> reads
case "$1" in
  view-pr) cat metadata; exit "${META_RC:-0}" ;;
  diff-pr) cat provider; printf 'provider diagnostic\n' >&2; exit "${DIFF_RC:-0}" ;;
  *) exit 91 ;;
esac
VCS

revision() {
  local blob tree
  blob="$(printf '%s\n' "$1" | git hash-object -w --stdin)" || return 1
  tree="$(printf '100644 blob %s\tREADME.md\n' "$blob" | git mktree)" || return 1
  git commit-tree "$tree" -m "$1" ${2:+-p "$2"}
}
base="$(revision before)" || exit 1
head="$(revision after "$base")" || exit 1
later="$(revision newest "$head")" || exit 1
policy="$(printf '%064d' 1)"
export TALOS_CHANGE_CACHE="$SANDBOX/cache" TALOS_CHANGE_KEY="$policy"
unset TALOS_PROMPT_CHANGE_MAX_BYTES META_RC DIFF_RC
pin() {
  export TALOS_RESULT_CONTEXT="$1:spec-1234567890abcdef:$policy:$policy" TALOS_DISPATCH_SHA="$2"
  git diff "$1...$2" -- > provider || exit 1
}
github() {
  printf '{"number":7,"baseRepo":"%s","baseRefName":"release","baseRefOid":"%s","headRefOid":"%s"}\n' \
    "${3:-acme/widget}" "$1" "$2" > metadata
}
read_diff() {
  rm -f result
  : > reads
  python3 -I change_evidence.py 7 "${review:-}" "${host:-github}" "${repo:-acme/widget}" "${paths:-}" result 2> diagnostics
  rc=$?
}
expect() {
  local wanted="$1" label="$2" outcome
  read_diff
  case "$rc" in
    0) if ! cmp -s provider result; then outcome=wrong-bytes
       elif grep -qx diff-pr reads; then outcome=live
       elif grep -qx view-pr reads; then outcome=reused
       else outcome=unverified; fi ;;
    1) outcome=failed ;;
    2) outcome=bypass ;;
    *) outcome="unexpected-exit-$rc" ;;
  esac
  assert_eq_ctx "$wanted" "$outcome" "$label" "$(cat diagnostics)"
}

pin "$base" "$head"
github "$base" "$head"
TALOS_RESULT_CONTEXT='' expect bypass 'docs or inline without immutable context reads live in caller'
TALOS_DISPATCH_SHA=branch expect bypass 'a branch is never a dispatch revision'
TALOS_CHANGE_KEY='' expect bypass 'no run key means no trusted evidence'
assert_eq '' "$(cat reads)" 'unavailable identity makes no metadata request'
expect live 'provider bytes, not a local substitute, seed first review'
assert_contains "$(cat diagnostics)" 'provider diagnostic' 'provider diagnostics survive a miss'
TALOS_RESULT_CONTEXT="$base:spec-1234567890abcdef:$(printf '%064d' 2):$policy" expect reused 'security with a different role profile shares only the diff'
assert_eq 'view-pr' "$(cat reads)" 'warm read fetches only the provider identity'

META_RC=1 expect bypass 'failed snapshot cannot authorize a hit'
printf '{"number":7}' > metadata
expect bypass 'missing provider revisions do not authorize reuse'
github "$base" "$later"
expect bypass 'provider head moved despite the same dispatch SHA'
github "$later" "$head"
expect bypass 'PR targets another base than the one captured at dispatch'
github "$base" "$head" other/widget
expect bypass 'configured repository must agree with the provider'
repo=other/widget expect live 'same SHAs in another repository are a miss'
github "$base" "$head"
review=github-api expect live 'different review transport has its own evidence'

pin "$base" "$later"
github "$base" "$later"
expect live 'changed head reads the new patch'
pin "$head" "$later"
github "$head" "$later"
expect live 'changed base reads the new patch'
size="$(wc -c < provider | tr -d ' ')"
export TALOS_PROMPT_CHANGE_MAX_BYTES="$size"
expect live 'a change to the diff budget invalidates the entry'
expect reused 'provider bytes exactly at the cap are reusable'
paths="$SANDBOX/docs paths"
printf 'README.md\n' > "$paths"
expect live 'docs path selection does not alias the whole review'
expect reused 'same path content is reusable'
printf 'other.md\n' > "$paths"
expect live 'editing the paths file invalidates evidence at the same pathname'
unset paths TALOS_PROMPT_CHANGE_MAX_BYTES

# A single slot is populated in this independent private cache. An altered
# payload or different run key must never serve a forged prompt.
export TALOS_CHANGE_CACHE="$SANDBOX/private"
expect live 'cold private run'
for file in "$TALOS_CHANGE_CACHE"/*; do printf 'forged' >> "$file"; done
expect live 'tampered cached bytes force a provider read'
TALOS_CHANGE_KEY="$(printf '%064d' 3)" expect live 'another run cannot authenticate the old entry'

export TALOS_CHANGE_CACHE="$SANDBOX/misses"
DIFF_RC=1 expect failed 'a failed provider read is not treated as a cache miss to retry'
assert_file_absent result 'no partial evidence published on provider failure'
assert_contains "$(cat diagnostics)" 'provider diagnostic' 'the failure retains the original diagnostic'
: > provider
expect live 'empty output is preserved for fetch-failed rendering'
expect live 'empty output is never reused'
git diff "$base...$later" -- > provider
expect live 'a moved-and-restored head cannot seed a different patch under valid metadata'
expect live 'mismatching bytes are returned unchanged but not shared'
missing="$(printf '%040d' 1)"
github "$head" "$missing"
TALOS_DISPATCH_SHA="$missing" expect live 'missing local object leaves the provider authoritative'
TALOS_DISPATCH_SHA="$missing" expect live 'missing object never seeds the cache'
big_blob="$(head -c 1200000 /dev/zero | tr '\000' x | git hash-object -w --stdin)" || exit 1
big_tree="$(printf '100644 blob %s\tREADME.md\n' "$big_blob" | git mktree)" || exit 1
big="$(git commit-tree "$big_tree" -p "$head" -m large)" || exit 1
pin "$head" "$big"
[ "$(wc -c < provider)" -gt 1048576 ] || exit 1
github "$head" "$big"
export TALOS_PROMPT_CHANGE_MAX_BYTES=2000000
expect live 'large provider bytes reach the original renderer intact'
expect live 'raising the prompt cap does not unbound the evidence cache'
if [ -e "$TALOS_CHANGE_CACHE" ]; then
  fail 'failed, unverified or oversized reads make no cache files'
else
  pass 'failed, unverified or oversized reads make no cache files'
fi

unset TALOS_PROMPT_CHANGE_MAX_BYTES
pin "$head" "$later"
printf '{"number":7,"target_branch":"main","web_url":"https://example.test/acme/widget/-/merge_requests/7","target_project_id":4,"diff_refs":{"base_sha":"%s","start_sha":"%s","head_sha":"%s"}}' "$base" "$head" "$later" > metadata
host=gitlab expect live 'GitLab uses target tip, not merge base'
host=gitlab expect reused 'GitLab rechecks the immutable patch identity'
printf '{"pullRequestId":7,"targetRefName":"refs/heads/main","repository":{"id":"repo-9","name":"widget"},"lastMergeSourceCommit":{"commitId":"%s"},"lastMergeTargetCommit":{"commitId":"%s"}}' "$later" "$head" > metadata
host=azure expect live 'Azure reads its own PR metadata and diff'
host=azure expect reused 'Azure confirms both merge inputs before reuse'
finish
