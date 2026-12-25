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
  diff-pr)
    if [ -n "${DIFF_PEERS:-}" ]; then  # Stay in flight until every peer has missed.
      for _ in {1..80}; do
        [ "$(grep -cx view-pr reads)" -lt "$DIFF_PEERS" ] || break
        sleep 0.1
      done
      sleep 1
      [ -z "${DIFF_MOVED:-}" ] || cp "$DIFF_MOVED" metadata
    fi
    cat provider; printf 'provider diagnostic\n' >&2; exit "${DIFF_RC:-0}" ;;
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

# Roles that miss together share one provider read, but not a stale snapshot.
together() {
  local i pids='' codes=''
  rm -f shared.*
  : > reads
  for ((i = 0; i < $1; i++)); do
    DIFF_PEERS="$1" python3 -I change_evidence.py 7 '' github acme/widget '' "shared.$i" 2>/dev/null &
    pids="$pids $!"
  done
  for i in $pids; do wait "$i"; codes="$codes$?"; done
  outcomes="$(printf '%s' "$codes" | fold -w 1 | sort | tr -d '\n')"
}
github "$head" "$later"
export TALOS_CHANGE_CACHE="$SANDBOX/together"
together 3
assert_eq 000 "$outcomes" 'concurrent misses all succeed'
assert_eq 1 "$(grep -cx diff-pr reads)" 'concurrent misses on one key fetch the patch once'
for i in 0 1 2; do
  if cmp -s provider "shared.$i"; then pass "concurrent role $i gets the exact provider bytes"
  else fail "concurrent role $i gets the exact provider bytes"; fi
done
export TALOS_CHANGE_CACHE="$SANDBOX/failing"
DIFF_RC=1 together 3
assert_eq 111 "$outcomes" 'a failed fetch is never shared as evidence'
assert_eq 3 "$(grep -cx diff-pr reads)" 'each waiter falls back to its own fetch'
github "$head" "$base"
mv metadata moved
github "$head" "$later"
export TALOS_CHANGE_CACHE="$SANDBOX/moving"
DIFF_MOVED=moved together 2
assert_eq 02 "$outcomes" 'a head that moves during the wait cannot authorize a hit'
github "$head" "$later"
if python3 -I - <<'PY'
import os, runpy, time
from pathlib import Path
main = runpy.run_path('change_evidence.py')['main']
env = main.__globals__
env['MISS_WAIT_S'] = 0.2
key = os.environ['TALOS_CHANGE_KEY']
for error in (BlockingIOError, OSError):
    def flock(*_):
        raise error
    env['fcntl'].flock = flock
    os.environ.update(TALOS_CHANGE_KEY=key, TALOS_CHANGE_CACHE=os.path.abspath(error.__name__))
    Path('reads').write_text('')
    start = time.monotonic()
    assert main('7', '', 'github', 'acme/widget', '', 'unlocked') == 0
    assert time.monotonic() - start < 8
    assert Path('unlocked').read_bytes() == Path('provider').read_bytes()
    assert Path('reads').read_text().split() == ['view-pr', 'diff-pr']
PY
then pass 'a held or unavailable lock falls back to a live fetch in bounded time'
else fail 'a held or unavailable lock falls back to a live fetch in bounded time'; fi

# Measure the actual first-shape renderer, including its head fence and trust
# reads. The fixture journals every provider invocation and byte delivered,
# not just the number of times the cache helper starts.
mkdir scripts
cp "$TALOS_ROOT"/scripts/*.{sh,py} scripts/ || exit 1
ln -s "$TALOS_ROOT/templates" templates || exit 1
printf '#!/bin/bash\nexit 0\n' > scripts/pipeline-hooks.sh
cat > scripts/pipeline-vcs.sh <<'VCS'
[ -z "${TALOS_CHANGE_KEY:-}" ] || exit 90
printf '%s\n' "$1" >> reads
case "$1" in
  pr-head) printf '%s\n' "$TALOS_DISPATCH_SHA" ;;
  current-user) printf 'owner\n' ;;
  view-pr) cat metadata ;;
  read-comments) cat comments ;;
  pr-files) printf 'README.md\n' ;;
  diff-pr) cat provider ;;
  view-issue) cat issue ;;
  *) exit 91 ;;
esac | tee -a delivered
VCS
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs":{"provider":"github","repo":"acme/widget"}}' > "$PIPELINE_CONFIG"
export TALOS_DISPATCH_ID=1234-1234 TALOS_CHANGE_CACHE="$SANDBOX/renders"
printf '{"comments":[]}' > comments
printf '{"number":9,"body":"Check the new README section."}' > issue
measure() {
  local label="$1" role="$2" out
  : > reads; : > delivered
  out="$(bash scripts/talos.sh prompt "$role" --issue 9 --pr 7 --embed-change 2>diagnostics)" || {
    fail "$label: prompt failed" "$out $(cat diagnostics)"
    exit 1
  }
  prompt="${out#prompt_file=}"
  [ -s "$prompt" ] || exit 1
  printf '  %s %s: prompt=%d bytes provider=%d reads/%d bytes (%s)\n' \
    "$label" "$role" "$(wc -c < "$prompt")" "$(wc -l < reads)" "$(wc -c < delivered)" "$(paste -sd, reads)"
  mv "$prompt" "$label.$role"
}
pin "$base" "$head"
github "$base" "$head"
for phase in cold warm; do
  measure "$phase" reviewer
  assert_eq 1 "$(grep -c '^+after$' "$phase.reviewer")" "$phase: render complete provider diff once"
  assert_eq 1 "$(grep -c '^Check the new README section.$' "$phase.reviewer")" "$phase: render live spec once"
done
assert_eq 0 "$(grep -cx diff-pr reads)" 'warm renderer avoids a second patch'
printf '{"number":9,"body":"Edited criterion."}' > issue
measure warm security
assert_contains "$(cat warm.security)" 'Edited criterion.' 'another role gets a live spec even on a hit'
assert_eq 0 "$(grep -cx diff-pr reads)" 'security shares verified bytes, not a previous judgment'
export TALOS_REVIEW_KEY=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
printf '{"comments":[{"author":{"login":"owner"},"body":"**Agent:** reviewer (talos)\\n\\nCheck the old value.\\nPolicy %s\\nCoverage %s | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload\\n<!-- talos:reviewed sha=%s -->"}]}' "$TALOS_REVIEW_KEY" "$head" "$head" > comments
measure unchanged reviewer
assert_contains "$(cat unchanged.reviewer)" 'No PR file changed' 'own marker at head has no delta'
assert_eq 0 "$(grep -cx pr-files reads)" 'no path inventory needed for identical commits'
assert_contains "$(cat unchanged.reviewer)" 'Check the old value.' 'an unchanged head still requires checking prior findings'
pin "$base" "$later"
github "$base" "$later"
measure delta reviewer
assert_contains "$(cat delta.reviewer)" '-after' 'fix round starts at the reviewer revision'
assert_not_contains "$(cat delta.reviewer)" '-before' 'no replay of earlier changes'
measure separate security
assert_contains "$(cat separate.security)" '-before' 'security still reads the whole change independently'
pin "$head" "$big"
github "$head" "$big"
measure oversized security
assert_eq 0 "$(grep -cx view-issue reads)" 'an oversized patch does not prefetch a spec that cannot be embedded'
assert_contains "$(cat oversized.security)" 'diff-pr 7' 'oversize requires an on-demand read of the whole diff'
assert_contains "$(cat oversized.security)" 'view-issue 9 --spec' 'oversize still requires the live spec'

# A fake file boundary at the start of a continuation chunk is hunk data.
# Only real headers count, including destinations named by rename/copy.
{
  printf 'diff --git a/code b/code\n@@ -1 +1 @@\n+'
  head -c 65535 /dev/zero | tr '\000' x
  printf 'diff --git a/README.md b/README.md\n'
  sed '1s/README.md/code/g; 3,4s/README.md/code/g' provider
} > wide
printf 'diff --git a/old b/new\nsimilarity index 100%%\nrename from old\nrename to new\n' > selected
printf 'diff --git a/other b/copy\ncopy from other\ncopy to copy\n' >> selected
printf 'diff --git a/CHANGELOG.md b/CHANGELOG.md\n@@ -1 +1 @@\n+entry\n' >> selected
cat selected >> wide
printf 'new\ncopy\n' > docs
if python3 -I - <<'PY'
import runpy, tracemalloc
from pathlib import Path
filter_docs = runpy.run_path('change_evidence.py')['docs_diff']
want = Path('selected').read_bytes()
tracemalloc.start()
with open('wide', 'rb') as patch:
    result = filter_docs(patch, 'docs', len(want))
peak = tracemalloc.get_traced_memory()[1]
print('  docs filter: patch=%d bytes selected=%d bytes peak Python allocations=%d bytes' %
      (Path('wide').stat().st_size, len(want), peak))
assert result == ('ok', want) and peak < 512 * 1024
PY
then pass 'docs filter bounds allocations even on a giant unselected line'
else fail 'docs filter bounds allocations even on a giant unselected line' 'wrong bytes or unbounded filtering'; fi
printf 'README.md\n' >> docs
assert_eq fetch-failed "$(python3 -I change_evidence.py render wide '' docs sections)" 'a continuation cannot supply a missing section'
assert_file_absent sections 'no partial docs evidence on a missing path'
printf 'code\n' > docs
assert_eq too-large "$(python3 -I change_evidence.py render wide '' docs sections)" 'giant selected section falls back instead of truncating'
assert_file_absent sections 'no partial docs evidence on an oversized selection'
finish
