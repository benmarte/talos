#!/usr/bin/env bash
# test-merge-queue-known-flakes.sh -- `talos.sh queue run` honours ci.known_flakes:
# a red candidate whose every failed required check is in the list gets ONE re-run
# of its CI before any retry, bisection or eject, apart from merge.queue_retry, and
# the pass prints `flake_rerun=<sha> checks=<names>`. A red with any other failed
# check behaves as before. Tests are named by the spec's criterion id.
#
# The fixture is a trimmed copy of tests/test-merge-queue-retry-950.sh's:
# tests/talos-run-sections.sh sourced with TALOS_RUN_PART=930 TALOS_RUN_EMBED=1,
# a local bare `origin`, journaling stubs and TALOS_RETRY_SLEEP_SCALE=0.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
ORIGIN="$SANDBOX/origin.git"
SEED="$SANDBOX/seed"
export Q_ORIGIN="$ORIGIN" Q_SEED="$SEED"
git remote set-url origin "$ORIGIN"
GQ="$SANDBOX/gq"
mkdir -p "$GQ"
cp "$GS"/* "$GQ/"
for s in pipeline-mergebase.sh pipeline-worktree.sh pipeline-status.sh; do printf '%s' "$STUB_BODY" > "$GQ/$s"; done

sg() { git -C "$SEED" "$@"; }
q_reset() {  # <merge members> <ci.known_flakes JSON list>
  reset_stubs; LEASE_RESET
  export LIST_PRS="[]" LIST_ISSUES="[]"
  printf 'owner' > "$STUB_DIR/current-user"
  printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
  printf '{"vcs": {"provider": "github"}, "base_branch": "main", "ci": {"known_flakes": %s}, "merge": {"queue": "talos", "queue_batch": 3, "method": "squash"%s}}' \
    "$2" "$1" > "$SANDBOX/talos.pipeline.json"
  rm -rf "${ORIGIN:?}" "${SEED:?}"
  git init -q --bare "$ORIGIN" && git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main
  git init -q "$SEED" && sg symbolic-ref HEAD refs/heads/main
  sg config user.name talos-test; sg config user.email test@talos.invalid; sg config commit.gpgsign false
  printf 'base\n' > "$SEED/base.txt"
  printf '# Changelog\n\n## [Unreleased]\n\n' > "$SEED/CHANGELOG.md"
  sg add -A && sg commit -q -m base && sg remote add origin "$ORIGIN" && sg push -q origin main
  q_pr
}
q_pr() {  # PR 11 of issue 41, queued on feat/issue-41-q
  local _br="feat/issue-41-q" _h _b
  sg checkout -q -B "$_br" main
  printf 'x11\n' >> "$SEED/a11.txt"
  sg add -A && sg commit -q -m pr11 && sg push -q -f origin "$_br"
  _h="$(sg rev-parse HEAD)"
  sg checkout -q main
  printf '%s' "$_h" > "$STUB_DIR/pr-head.11"
  _b="**Merge queue:**\n\nqueue: base=main head=$_h eligible=2026-11-01T00:00:01Z\n\n<!-- talos:queue -->"
  printf '{"comments": [{"author": {"login": "owner"}, "body": "%s"}]}' "$_b" > "$STUB_DIR/read-comments.11"
  printf '{"number": 11, "headRefName": "%s", "baseRefName": "main", "labels": [], "state": "open"}' "$_br" > "$STUB_DIR/view-pr.11"
  export LIST_PRS="[{\"number\":11,\"baseRefName\":\"main\",\"headRefName\":\"$_br\",\"isCrossRepository\":false}]"
}
# red <n> <failed check...>: ref-checks-required answers red (the named checks
# failed, `unit` passed) for its first <n> calls, then green.
red() {
  local _n="$1" _c _rows='unit\tpass\t1m\thttps://ci.example/0\n'
  shift
  for _c in "$@"; do _rows="$_rows$_c"'\tfail\t1m\thttps://ci.example/1\n'; done
  printf '[ "$(grep -c "^vcs ref-checks-required " "$d/journal")" -gt %s ] && exit 0\nprintf "%s"; exit 1\n' \
    "$_n" "$_rows" > "$STUB_DIR/hook.ref-checks-required"
}
qr() { OUT="$(bash "$GQ/talos.sh" queue run </dev/null 2>"$ERR")"; RC=$?; }
jc() { journal | grep -c -E "$1"; }
oc() { printf '%s\n' "$OUT" | grep -c -E "$1"; }
line1() { printf '%s\n' "$OUT" | sed -n 1p; }
cand_sha() { printf '%s\n' "$OUT" | sed -n 's/^candidate=[^ ]* sha=\([0-9a-f]*\) .*/\1/p' | head -n 1; }

# ── AC1: only a known flake failed -> one flake re-run, green -> merged ───────
# merge.queue_retry 0 shows the flake re-run is not a merge.queue_retry re-run.
q_reset ', "queue_retry": 0' '["e2e / flaky", "lint"]'; red 1 'e2e / flaky'
qr
assert_eq "verdict=merged" "$(line1)" "AC1 only a known flake failed, green on its re-run: verdict=merged"
assert_eq "1|1|2" "$(jc '^vcs rerun-ci ')|$(jc '^vcs merge-pr ')|$(jc '^vcs ref-checks-required ')" \
  "AC1 one re-run, the PR merges, two check reads"
assert_eq "vcs rerun-ci --sha $(cand_sha)" "$(journal | grep '^vcs rerun-ci ')" "AC1 the re-run is of the candidate sha"
assert_eq "flake_rerun=$(cand_sha) checks=e2e / flaky" "$(printf '%s\n' "$OUT" | grep '^flake_rerun=')" \
  "AC1 the flake re-run is logged with the candidate and the check"
assert_eq "0|0" "$(oc '^rerun=')|$(jc '^hooks post_stage queue_eject ')" "AC1 no merge.queue_retry re-run, nothing ejected"

# ── AC2: the known flake fails again -> the normal retry, then the eject ─────
q_reset '' '["e2e / flaky"]'; red 99 'e2e / flaky'
qr
assert_eq "verdict=ejected" "$(line1)" "AC2 the flake fails again: verdict=ejected"
assert_eq "2|1|1|3" "$(jc '^vcs rerun-ci ')|$(oc '^flake_rerun=')|$(oc '^rerun=1 ')|$(jc '^vcs ref-checks-required ')" \
  "AC2 the flake re-run, then merge.queue_retry's one re-run, then the eject"
assert_eq "1|0" "$(jc '^hooks post_stage queue_eject ')|$(jc '^vcs merge-pr ')" "AC2 the PR is ejected, nothing merged"
q_reset ', "queue_retry": 0' '["e2e / flaky"]'; red 99 'e2e / flaky'
qr
assert_eq "verdict=ejected|1|1" "$(line1)|$(jc '^vcs rerun-ci ')|$(oc '^flake_rerun=')" \
  "AC2 queue_retry 0: the one flake re-run, then ejected"

# ── AC3: a known flake and another check failed -> no flake re-run ───────────
q_reset ', "queue_retry": 0' '["e2e / flaky"]'; red 1 'e2e / flaky' 'build'
qr
assert_eq "verdict=ejected" "$(line1)" "AC3 a known flake and another failure: verdict=ejected as before"
assert_eq "0|0|1" "$(jc '^vcs rerun-ci ')|$(oc '^flake_rerun=')|$(jc '^hooks post_stage queue_eject ')" \
  "AC3 no flake re-run, the PR ejected"
q_reset '' '["e2e / flaky"]'; red 1 'build' 'e2e / flaky'
qr
assert_eq "verdict=merged|1|0|1" "$(line1)|$(jc '^vcs rerun-ci ')|$(oc '^flake_rerun=')|$(oc '^rerun=1 ')" \
  "AC3 the default retry still re-runs it once, as merge.queue_retry, not as a flake"

finish
