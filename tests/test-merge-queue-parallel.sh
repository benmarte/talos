#!/usr/bin/env bash
# test-merge-queue-parallel.sh -- merge.queue_parallel (#1467): `talos.sh queue
# run` builds up to N speculative candidates at once, each on top of the ones
# ahead of it. Tests are named by the spec's criterion id.
#
# The fixture is tests/test-merge-queue-retry-950.sh's: tests/talos-run-sections.sh
# sourced with TALOS_RUN_PART=930 TALOS_RUN_EMBED=1, a local bare `origin`,
# journaling stubs and TALOS_RETRY_SLEEP_SCALE=0. No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
MARK='<!-- talos:queue -->'

# ── fixtures ─────────────────────────────────────────────────────────────────
ORIGIN="$SANDBOX/origin.git"
SEED="$SANDBOX/seed"
export Q_ORIGIN="$ORIGIN" Q_SEED="$SEED"
git remote set-url origin "$ORIGIN"

GQ="$SANDBOX/gq"
mkdir -p "$GQ"
cp "$GS"/* "$GQ/"
for s in pipeline-mergebase.sh pipeline-worktree.sh pipeline-status.sh; do
  printf '%s' "$STUB_BODY" > "$GQ/$s"
done

sg() { git -C "$SEED" "$@"; }
og() { git --git-dir="$ORIGIN" "$@"; }
origin_reset() {
  rm -rf "${ORIGIN:?}" "${SEED:?}"
  git init -q --bare "$ORIGIN"
  og symbolic-ref HEAD refs/heads/main
  og config core.logAllRefUpdates false
  git init -q "$SEED"
  sg symbolic-ref HEAD refs/heads/main
  sg config user.name talos-test
  sg config user.email test@talos.invalid
  sg config commit.gpgsign false
  printf 'base\n' > "$SEED/base.txt"
  sg add -A
  sg commit -q -m base
  sg remote add origin "$ORIGIN"
  sg push -q origin main
}
comments_json() {
  python3 -I -c '
import json, sys
out = []
for a in sys.argv[1:]:
    login, body = a.split("|", 1)
    out.append({"author": {"login": login}, "body": body.replace("\\n", "\n")})
print(json.dumps({"comments": out}))' "$@"
}
qbody() { printf '**Merge queue:**\\n\\nqueue: base=%s head=%s eligible=%s\\n\\n%s' "$1" "$2" "$3" "$MARK"; }
Q_LIST=""
Q_SEQ=0
q_pr() {  # <pr> <issue> <file>: one queued PR on feat/issue-<issue>-q
  local _pr="$1" _br="feat/issue-$2-q" _h
  sg checkout -q -B "$_br" main
  printf 'x\n' >> "$SEED/$3"
  sg add -A
  sg commit -q -m "pr$_pr: $3"
  sg push -q -f origin "$_br"
  _h="$(sg rev-parse HEAD)"
  sg checkout -q main
  Q_SEQ=$((Q_SEQ + 1))
  printf '%s' "$_h" > "$STUB_DIR/pr-head.$_pr"
  comments_json "owner|$(qbody main "$_h" "$(printf '2026-11-01T00:00:%02dZ' "$Q_SEQ")")" > "$STUB_DIR/read-comments.$_pr"
  printf '{"number": %s, "headRefName": "%s", "baseRefName": "main", "labels": [], "state": "open"}' "$_pr" "$_br" > "$STUB_DIR/view-pr.$_pr"
  Q_LIST="$Q_LIST${Q_LIST:+,}{\"number\":$_pr,\"baseRefName\":\"main\",\"headRefName\":\"$_br\",\"isCrossRepository\":false}"
  export LIST_PRS="[$Q_LIST]"
}
q_cfg() {  # [extra merge members]
  printf '{"vcs": {"provider": "github"}, "base_branch": "main", "merge": {"queue": "talos", "queue_batch": 1, "queue_retry": 0, "method": "squash"%s}}' \
    "${1:-}" > "$SANDBOX/talos.pipeline.json"
}
# merge-pr squash-merges the head into origin's main, as the provider would.
merge_hook() {
  cat > "$STUB_DIR/hook.merge-pr" <<'TALOS_mergehk1467Wq8ZpR4'
git -C "$Q_SEED" checkout -q main
git -C "$Q_SEED" merge -q --squash "$4" >/dev/null 2>&1
git -C "$Q_SEED" commit -q -m "merged #$2"
git -C "$Q_SEED" push -q origin main
TALOS_mergehk1467Wq8ZpR4
}
# The first check read records the candidate branches origin holds at that moment.
# red_file <file>: a candidate whose tree holds <file> is red.
checks_hook() {  # [red file]
  cat > "$STUB_DIR/hook.ref-checks-required" <<'TALOS_checkhk1467Nd5VtK2'
[ -f "$d/snap" ] || git --git-dir="$Q_ORIGIN" for-each-ref --sort=refname --format='%(objectname)' refs/heads/talos/queue/ > "$d/snap"
TALOS_checkhk1467Nd5VtK2
  [ -z "${1:-}" ] || cat >> "$STUB_DIR/hook.ref-checks-required" <<TALOS_redhk1467Bm3XsL7
if git --git-dir="\$Q_ORIGIN" cat-file -e "\$2:$1" 2>/dev/null; then
  printf 'unit\tfail\t1m\thttps://ci.example/run/77\n'; exit 1
fi
TALOS_redhk1467Bm3XsL7
}
q_reset() {
  reset_stubs
  LEASE_RESET
  Q_LIST=""; Q_SEQ=0
  export LIST_PRS="[]" LIST_ISSUES="[]"
  printf 'owner' > "$STUB_DIR/current-user"
  printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
  rm -f "$STUB_DIR/snap"
  origin_reset
  merge_hook
}
q_three() { q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; q_pr 13 43 a13.txt; }
qr() { OUT="$(bash "$GQ/talos.sh" queue run </dev/null 2>"$ERR")"; RC=$?; }
jc() { journal | grep -c -E "$1"; }
snap() { sed -n "$1p" "$STUB_DIR/snap"; }
files_of() { og ls-tree --name-only "$1" | grep '^a' | tr '\n' ' '; }
check_shas() { journal | grep '^vcs ref-checks-required ' | sed 's/.* //'; }
all_check_files() { local s; for s in $(check_shas); do printf '%s|' "$(files_of "$s")"; done; }
left_branches() { og for-each-ref --format='%(refname)' refs/heads/talos/queue/ | grep -c .; }
merged_files() { files_of main; }

# ── AC1: parallel 2, three queued PRs: two candidates at once, stacked ────────
q_reset; q_cfg ', "queue_parallel": 2'; q_three; checks_hook
qr
assert_eq "2" "$(grep -c . "$STUB_DIR/snap")" "AC1 two candidates are on origin before the first check read"
assert_eq "a11.txt |a11.txt a12.txt " "$(files_of "$(snap 1)")|$(files_of "$(snap 2)")" \
  "AC1 the first holds PR 11, the second PR 11 and PR 12"
if og merge-base --is-ancestor "$(snap 1)" "$(snap 2)" 2>/dev/null; then
  pass "AC1 the second candidate is built on top of the first"
else
  fail "AC1 the second candidate is built on top of the first" "$(snap 1) is not an ancestor of $(snap 2)"
fi
assert_eq "verdict=merged|a11.txt a12.txt a13.txt " "$(printf '%s\n' "$OUT" | grep '^verdict=' | tail -n 1)|$(merged_files)" \
  "AC1 all three PRs merge"
assert_eq "$(snap 2)" "$(check_shas | sed -n 2p)" "AC1 the speculative candidate's own run gates PR 12: no new push for it"
assert_eq "0" "$(left_branches)" "AC1 no candidate branch is left on origin"

# ── AC2: the first of two fails: the second is rebuilt without it ─────────────
q_reset; q_cfg ', "queue_parallel": 2'; q_three; checks_hook a11.txt
qr
OLD2="$(snap 2)"
assert_eq "a11.txt a12.txt " "$(files_of "$OLD2")" "AC2 the second candidate held the failing PR"
assert_eq "1" "$(jc '^hooks post_stage queue_eject ')" "AC2 the failing PR is ejected"
assert_contains "$OUT" "ejected=11 issue=41" "AC2 ejected=11 by the existing bisect path"
assert_eq "1" "$(jc "^vcs cancel-ref-runs $OLD2\$")" "AC2 the dropped second candidate's runs are cancelled"
assert_eq "a11.txt |a12.txt |a12.txt a13.txt |" "$(all_check_files)" \
  "AC2 the candidates checked after the failure are rebuilt without PR 11"
assert_eq "a12.txt a13.txt |0" "$(merged_files)|$(left_branches)" "AC2 PRs 12 and 13 merge; no branch is left"

# AC2 with a batch of 2: the bisection ejects the culprit and both candidates are rebuilt.
q_reset; q_cfg ', "queue_parallel": 2, "queue_batch": 2'; q_three; checks_hook a11.txt
qr
assert_eq "a11.txt a12.txt a13.txt " "$(files_of "$(snap 2)")" "AC2 batch 2: the second candidate is on top of the first"
assert_contains "$OUT" "ejected=11 issue=41" "AC2 batch 2: the culprit is ejected"
assert_eq "a12.txt a13.txt |0" "$(merged_files)|$(left_branches)" "AC2 batch 2: the others merge; no branch is left"

# ── AC4: the eject comment of the culprit links the failing CI run ────────────
assert_contains "$(cat "$STUB_DIR/bodies")" "https://ci.example/run/77" "AC4 the eject comment links the failing run"

# A speculative cut whose precheck cannot finish ends the chain, not the pass:
# the candidate ahead of it still merges.
q_reset; q_cfg ', "queue_parallel": 2, "queue_precheck": "test ! -f a12.txt || sleep 9", "queue_precheck_timeout_s": 1'
q_three; checks_hook
qr
assert_eq "a11.txt " "$(merged_files)" "AC2 a speculative precheck timeout leaves the PR ahead to merge"
assert_contains "$OUT" "reason=precheck-timeout" "AC2 the PR that times out at the front is still reported"

# ── AC5: a stop during the chain build deletes the candidates already pushed ──
STOPF="$(git rev-parse --git-common-dir)/talos/run.stop"
rm -f "$STOPF"
q_reset; q_cfg ', "queue_parallel": 3, "queue_precheck": "test ! -f a13.txt || { d=$(git rev-parse --git-common-dir)/talos; mkdir -p $d; echo 9000000000000000000 > $d/run.stop; }"'
q_three; checks_hook
qr
rm -f "$STOPF"
S1="$(printf '%s\n' "$OUT" | sed -n 's/^speculative=.* sha=\([0-9a-f]*\) prs=12$/\1/p')"
assert_eq "1|0" "$(printf '%s\n' "$OUT" | grep -c 'reason=stop-requested')|$(left_branches)" \
  "AC5 the stop ends the pass with no talos/queue/ branch left"
assert_eq "1" "$(jc "^vcs cancel-ref-runs ${S1:-none}\$")" "AC5 the pushed candidate of PRs 11+12 has its runs cancelled"

# ── AC6: a rate-limited read while building the chain ends only the chain ─────
# PR 12's head is read once by the queue load (a rate limit there is the queue's
# own wait), then by the chain build: that first speculative read answers exit 7.
q_reset; q_cfg ', "queue_parallel": 2'; q_three; checks_hook
cat > "$STUB_DIR/hook.pr-head" <<'TALOS_rlhk1507Qe7HwT3c'
rm -f "$d/pr-head.12.rc"
[ "$2" != 12 ] || [ "$(grep -c '^vcs pr-head 12$' "$d/journal")" != 2 ] || printf 7 > "$d/pr-head.12.rc"
TALOS_rlhk1507Qe7HwT3c
qr
assert_eq "1|0" "$(jc '^vcs merge-pr 11 ')|$(printf '%s\n' "$OUT" | grep -c 'reason=rate-limited')" \
  "AC6 the front candidate merges PR 11 and nothing reports reason=rate-limited"
assert_eq "a11.txt a12.txt a13.txt |0" "$(merged_files)|$(left_branches)" "AC6 all three PRs merge; no branch is left"

# ── AC7: parallel 5 builds five candidates and drains five PRs ────────────────
q_reset; q_cfg ', "queue_parallel": 5'
q_three; q_pr 14 44 a14.txt; q_pr 15 45 a15.txt; q_pr 16 46 a16.txt; checks_hook
qr
assert_eq "5" "$(grep -c . "$STUB_DIR/snap")" "AC7 five candidates are on origin at the first check read"
assert_eq "a11.txt a12.txt a13.txt a14.txt a15.txt |0|0" "$(merged_files)|$(jc '^vcs merge-pr 16 ')|$(left_branches)" \
  "AC7 PRs 11-15 merge, PR 16 stays queued, no branch is left"

# ── #1521: queue_batch_pass times each candidate from its own push ───────────
# Host load must not move these numbers, so talos.sh runs on a controlled clock:
# once unset, SECONDS is an ordinary variable (bash 3.2 too), and only these events
# in talos.sh's own shell advance it. The real git and sleep still run.
#   a candidate push +5 (before it lands), a poll nap +30 (its sleep is scaled
#   to 0), a candidate delete +200
# talos.sh is sourced with its own path as $0; its child processes are unaffected.
QCLOCK='
unset SECONDS
SECONDS=0
git() {
  case "$*" in
    *"push -q origin --delete talos/queue/"*) SECONDS=$((SECONDS + 200)) ;;
    *"push -q origin "*":refs/heads/talos/queue/"*) SECONDS=$((SECONDS + 5)) ;;
  esac
  command git "$@"
}
sleep() {
  [ "$1" != 0 ] || SECONDS=$((SECONDS + 30))
  command sleep "$@"
}
. "$0"
'
qr_clock() { OUT="$(bash -c "$QCLOCK" "$GQ/talos.sh" queue run </dev/null 2>"$ERR")"; RC=$?; }
# pending_first: the first check read is pending (exit 2), so the pass naps once;
# every later read is green.
pending_first() { rm -f "$STUB_DIR/pend1"; checks_hook; printf '[ -f "$d/pend1" ] || { : > "$d/pend1"; exit 2; }\n' >> "$STUB_DIR/hook.ref-checks-required"; }
pass_dur() { journal | sed -n "s/^hooks post_stage queue_batch_pass orchestrator $1 .*--duration-s \([0-9]*\).*/\1/p"; }
# PR 11's candidate is pushed at 5 and PR 12's at 10; one nap (40), PR 11 merges
# and its candidate is deleted (240), then PR 12's is adopted and is green. From
# its own push: 230. From process start: 240; from PR 11's push: 235; from the
# adoption: 0.
q_reset; q_cfg ', "queue_parallel": 2, "queue_precheck": "true"'
q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; pending_first
qr_clock
assert_eq "230" "$(pass_dur 42)" "AC1 the adopted speculative candidate's duration_s counts from its own push"
# Pushed at 5, one nap, green at 35. From the push: 30; from process start: 35.
q_reset; q_cfg ', "queue_precheck": "true"'; q_pr 11 41 a11.txt; pending_first
qr_clock
assert_eq "30" "$(pass_dur 41)" "AC2 unset: a candidate the pass pushed is timed from that push, not from process start"

# ── AC3: unset: one candidate at a time ──────────────────────────────────────
q_reset; q_cfg; q_three; checks_hook
qr
assert_eq "1|a11.txt " "$(grep -c . "$STUB_DIR/snap")|$(files_of "$(snap 1)")" "AC3 unset: one candidate at a time"
assert_eq "a11.txt |a11.txt a12.txt |a11.txt a12.txt a13.txt |" "$(all_check_files)" "AC3 unset: each is cut after the one ahead merged"

# A value outside 1-10 is config-unreadable; nothing is pushed.
for v in 0 11 1.5 '"abc"'; do
  q_reset; q_cfg ", \"queue_parallel\": $v"; q_three
  qr
  assert_eq "stop reason=config-unreadable|0" "$(printf '%s\n' "$OUT" | sed -n 1p)|$(left_branches)" \
    "AC3 queue_parallel=$v is refused"
done

finish
