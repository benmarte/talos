#!/usr/bin/env bash
# test-shard-weights.sh -- tests/timings.txt keeps the verify shards balanced by
# real durations (#690).
#
# `run-tests.sh --shard i/n` splits the suite on tests/timings.txt weights. A
# test file with no entry there falls back to DEFAULT_WEIGHT, so the partition
# can look balanced while one shard runs for minutes longer than its siblings
# (and passes the 600 s foreground cap on verify.timeout_ms). Two guards:
#   W1 every tests/test-*.sh has a numeric entry in tests/timings.txt, unless the
#       file never had one: a file missing from the table passes with a note when
#       no committed version of tests/timings.txt held its line (`git log -S`). It
#       runs at the default weight until the weekly `timings` workflow adds its
#       line (#1679). A file whose line was lost still fails, as does history that
#       cannot be read (no git checkout, a shallow clone, no commit for the
#       table). No base ref or commit tree is read, so a PR, a merge-queue
#       candidate, the push to main, a local run and a table squash made while
#       another PR's test file landed all answer alike;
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
# that headroom, so any new test file trips W2. Refit to about 10% over the
# heaviest shard (3725) once tests/test-design-copy.sh (#1659) was listed;
# the four tests/test-design-{approval,label,trust,providers}.sh files (#1660)
# fit under the same bound.
SHARD_WEIGHT_BOUND=4100

TIMINGS="$TALOS_ROOT/tests/timings.txt"
REAL_RUN_TESTS="$TALOS_ROOT/tests/run-tests.sh"

# ── W1: every test file has a numeric entry, unless it never had one ─────────
# HISTORY_OK: a non-shallow git checkout with a commit for the table; without it
# no file counts as new.
HISTORY_OK=0
if [ -e "$TALOS_ROOT/.git" ] \
   && [ "$(git -C "$TALOS_ROOT" rev-parse --is-shallow-repository 2>/dev/null)" = false ] \
   && [ -n "$(git -C "$TALOS_ROOT" log -1 --format=%H -- tests/timings.txt 2>/dev/null)" ]; then
  HISTORY_OK=1
fi
# had_line NAME: some committed tests/timings.txt added or removed NAME's line
# (a fixed string, not a regex). The whole history counts: no history
# simplification and merge diffs searched, so a line a merge dropped is "had".
had_line() {
  [ -n "$(git -C "$TALOS_ROOT" log -1 --format=%H --full-history --diff-merges=separate -S" $1" -- tests/timings.txt 2>/dev/null)" ]
}

missing=""
new_files=""
count=0
for f in "$TALOS_ROOT"/tests/test-*.sh; do
  [ -f "$f" ] || continue
  name="$(basename "$f")"
  count=$((count + 1))
  if ! awk -v n="$name" '$1 ~ /^[0-9]+$/ && $2 == n { found = 1 } END { exit !found }' "$TIMINGS"; then
    if [ "$HISTORY_OK" = 1 ] && ! had_line "$name"; then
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
