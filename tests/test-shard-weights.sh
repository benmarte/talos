#!/usr/bin/env bash
# test-shard-weights.sh -- tests/timings.txt keeps the verify shards balanced by
# real durations (#690).
#
# `run-tests.sh --shard i/n` splits the suite on tests/timings.txt weights. A
# test file with no entry there falls back to DEFAULT_WEIGHT, so the partition
# can look balanced while one shard runs for minutes longer than its siblings
# (and passes the 600 s foreground cap on verify.timeout_ms). Two guards:
#   W1 every tests/test-*.sh has a numeric entry in tests/timings.txt, unless the
#       file is new: absent at the base ref (origin/main, or origin/$GITHUB_BASE_REF
#       on a pull request; a CI pull request checkout without that ref uses HEAD^1,
#       the merge commit's base parent). A new file passes with a note and runs at
#       the default weight until the weekly `timings` workflow refits the table and
#       opens its PR (#1679). A file the base ref has, or a base ref that cannot be
#       read, still fails;
#   W2 the heaviest shard, by summed weight, stays under SHARD_WEIGHT_BOUND for
#       the shard count that talos.pipeline.json verify.commands uses.
# Refresh the table with `bash tests/update-timings.sh`; then set the bound to
# the new heaviest shard rounded up by about 10%.
#
# It reads the table and the file list; it does not run the suite.
set -u
. "$(dirname "$0")/helpers.sh"

# Summed table seconds (per-file times, not shard wall time). About 10% over the
# heaviest shard (3376) of the table with both tests/test-role-profile.sh
# (#1214) and tests/test-one-dashboard-ui-link.sh (#1237) listed; the refit of
# CI run 46533454052 (#1125) weighed 3059 and the files added since had used up
# that headroom, so any new test file trips W2.
SHARD_WEIGHT_BOUND=3720

TIMINGS="$TALOS_ROOT/tests/timings.txt"
REAL_RUN_TESTS="$TALOS_ROOT/tests/run-tests.sh"

# ── W1: every test file has a numeric entry, unless it is new at the base ref ─
# BASE_FILES lists the base ref's tests/ files; empty when the base ref cannot be
# read, and then no file counts as new.
BASE_REF="origin/${GITHUB_BASE_REF:-main}"
if ! git -C "$TALOS_ROOT" rev-parse --verify -q "${BASE_REF}^{commit}" >/dev/null 2>&1 \
  && [ -n "${GITHUB_BASE_REF:-}" ] \
  && git -C "$TALOS_ROOT" rev-parse --verify -q "HEAD^1^{commit}" >/dev/null 2>&1; then
  BASE_REF="HEAD^1"   # a CI pull request checkout: the merge commit's base parent
fi
BASE_FILES=""
if git -C "$TALOS_ROOT" rev-parse --verify -q "${BASE_REF}^{commit}" >/dev/null 2>&1; then
  BASE_FILES="$(git -C "$TALOS_ROOT" ls-tree --name-only "$BASE_REF" tests/ 2>/dev/null | sed 's|^tests/||')"
fi
base_has() { grep -qxF -- "$1" <<<"$BASE_FILES"; }

missing=""
new_files=""
count=0
for f in "$TALOS_ROOT"/tests/test-*.sh; do
  [ -f "$f" ] || continue
  name="$(basename "$f")"
  count=$((count + 1))
  if ! awk -v n="$name" '$1 ~ /^[0-9]+$/ && $2 == n { found = 1 } END { exit !found }' "$TIMINGS"; then
    if [ -n "$BASE_FILES" ] && ! base_has "$name"; then
      new_files="$new_files $name"
    else
      missing="$missing $name"
    fi
  fi
done
if [ -n "$missing" ]; then
  fail "W1 every tests/test-*.sh has a numeric entry in tests/timings.txt" \
    "missing (run bash tests/update-timings.sh):$(printf '%s' "$missing" | cut -c1-400)"
elif [ -n "$new_files" ]; then
  pass "W1 new test file(s) at default weight until the weekly refit:$new_files"
else
  pass "W1 every one of the $count tests/test-*.sh has a numeric entry in tests/timings.txt"
fi

# ── AC7 (#738): the three routing e2e legs are in the table ──────────────────
missing=""
for name in test-routing-e2e-github.sh test-routing-e2e-azure.sh test-routing-e2e-gitlab.sh; do
  if ! awk -v n="$name" '$1 ~ /^[0-9]+$/ && $2 == n { found = 1 } END { exit !found }' "$TIMINGS"; then
    missing="$missing $name"
  fi
done
if [ -z "$missing" ]; then
  pass "AC7 each tests/test-routing-e2e-<provider>.sh has a numeric entry in tests/timings.txt"
else
  fail "AC7 each tests/test-routing-e2e-<provider>.sh has a numeric entry in tests/timings.txt" \
    "missing (run bash tests/update-timings.sh):$missing"
fi

# ── W2: the heaviest shard stays under the bound ─────────────────────────────
n="$(grep -o -e '--shard [0-9]*/[0-9]*' "$TALOS_ROOT/talos.pipeline.json" | sed 's|.*/||' | sort -u)"
case "$n" in
  ''|*[!0-9]*) fail "W2 talos.pipeline.json verify.commands names one shard count" "got: '$n'" ;;
  *)
    max=0
    i=1
    while [ "$i" -le "$n" ]; do
      sum=0
      list="$(bash "$REAL_RUN_TESTS" --shard "$i/$n" --list 2>/dev/null)"
      for f in $list; do
        w="$(awk -v f="$f" '$1 ~ /^[0-9]+$/ && $2 == f { print $1; exit }' "$TIMINGS")"
        w="${w:-8}"            # DEFAULT_WEIGHT of run-tests.sh
        [ "$w" -lt 1 ] && w=1  # its weight floor
        sum=$((sum + w))
      done
      [ "$sum" -gt "$max" ] && max="$sum"
      i=$((i + 1))
    done
    if [ "$max" -lt "$SHARD_WEIGHT_BOUND" ]; then
      pass "W2 the heaviest of $n shards weighs ${max}s, under the ${SHARD_WEIGHT_BOUND}s bound"
    else
      fail "W2 the heaviest of $n shards stays under ${SHARD_WEIGHT_BOUND}s" \
        "heaviest shard weighs ${max}s; refresh tests/timings.txt (bash tests/update-timings.sh) or raise the bound with the new table"
    fi
    ;;
esac

finish
