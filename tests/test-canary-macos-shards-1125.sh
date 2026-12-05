#!/usr/bin/env bash
# test-canary-macos-shards-1125.sh -- the nightly canary runs the suite on macOS
# as 6 shards, so each one fits its 30-minute limit at the macOS runner's speed
# (#1125). Linux tests.yml keeps 4. Both workflows are read as text; no gh, no
# network.
set -u
. "$(dirname "$0")/helpers.sh"

CANARY="$TALOS_ROOT/.github/workflows/canary.yml"
TESTS_YML="$TALOS_ROOT/.github/workflows/tests.yml"

# job_block <file> <job> -- the non-comment lines of one job under `jobs:`.
job_block() {
  awk -v job="$2" '
    /^jobs:/ { injobs = 1; next }
    injobs && /^[^ #]/ { injobs = 0 }
    injobs && /^  [A-Za-z0-9_-]+:/ { cur = $1; sub(/:$/, "", cur); on = (cur == job) }
    injobs && on { print }
  ' "$1" | grep -v '^[[:space:]]*#'
}
# trimmed <block> <key> -- every `<key>: <value>` line of the block, indentation
# removed. A bare `<key>:` (tests.yml names a job `shard:`) does not match.
trimmed() { sed -n "s/^[[:space:]]*\($2: .*\)\$/\1/p" <<<"$1"; }

mac="$(job_block "$CANARY" macos)"

assert_eq "shard: ['1/6', '2/6', '3/6', '4/6', '5/6', '6/6']" "$(trimmed "$mac" shard)" \
  "AC1 the canary's macos matrix lists the 6 shards 1/6 to 6/6"
assert_contains "$mac" 'run: bash tests/run-tests.sh --no-cache --quiet --shard ${{ matrix.shard }}' \
  "AC1 the canary's test step passes the matrix value to run-tests.sh --shard"

assert_eq "timeout-minutes: 30" "$(trimmed "$mac" timeout-minutes)" \
  "AC2 the canary's macos job keeps timeout-minutes: 30"

assert_eq "shard: ['1/8', '2/8', '3/8', '4/8', '5/8', '6/8', '7/8', '8/8']" "$(trimmed "$(job_block "$TESTS_YML" shard)" shard)" \
  "AC3 tests.yml runs its 8 shards"

finish
