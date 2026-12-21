#!/usr/bin/env bash
# test-shard-weights-new-file.sh -- a new test file without a tests/timings.txt
# line passes W1 of tests/test-shard-weights.sh at the default weight; a file the
# base ref already has still needs its line (#1679).
#
# The fixture is a tiny git repo holding the real test-shard-weights.sh, its
# helpers and update-timings.sh. Its `origin/main` ref is a local ref, so nothing
# touches the network. run-tests.sh is a stub that lists no shard members (W2 is
# not under test here).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

FX="$SANDBOX/fx"
mkdir -p "$FX/tests" "$FX/scripts"
cp "$TALOS_ROOT/tests/test-shard-weights.sh" "$TALOS_ROOT/tests/helpers.sh" "$TALOS_ROOT/tests/update-timings.sh" "$FX/tests/"
cp "$TALOS_ROOT/scripts/pipeline-paths.sh" "$FX/scripts/"
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/run-tests.sh"
cat > "$FX/talos.pipeline.json" <<'TALOS_Hx7Qm2Vc9RtLd'
{"verify": {"commands": ["bash tests/run-tests.sh --quiet --shard 1/2"]}}
TALOS_Hx7Qm2Vc9RtLd
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-old.sh"
printf '3 test-old.sh\n2 test-shard-weights.sh\n' > "$FX/tests/timings.txt"
# The real test's AC7 also wants the three routing legs listed; give them lines.
for p in github azure gitlab; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-routing-e2e-$p.sh"
  printf '1 test-routing-e2e-%s.sh\n' "$p" >> "$FX/tests/timings.txt"
done

gitfx() { git -C "$FX" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
gitfx init -q -b main
gitfx add -A
gitfx commit -q -m base
gitfx update-ref refs/remotes/origin/main HEAD    # the base ref: everything above

# run_w1: run the fixture's test-shard-weights.sh; sets OUT and RC.
run_w1() {
  OUT="$(cd "$FX" && env -u TALOS_ROOT -u GITHUB_BASE_REF -u GITHUB_EVENT_NAME bash tests/test-shard-weights.sh 2>&1)"
  RC=$?
}

# A new test file (not at the base ref) with no line.
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-new.sh"
gitfx add -A
gitfx commit -q -m 'add test-new.sh'

run_w1
assert_exit_code 0 "$RC" "AC1 a new test file without a line passes W1 ($OUT)"
assert_contains "$OUT" "W1 new test file(s) at default weight until the weekly refit: test-new.sh" "AC1 W1 names the new file and the weekly refit"

# A file the base ref already has, with no line, still fails W1.
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-lost.sh"
gitfx add -A
gitfx commit -q -m 'add test-lost.sh'
gitfx update-ref refs/remotes/origin/main HEAD    # test-lost.sh is now at the base ref
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-new2.sh"
gitfx add -A
gitfx commit -q -m 'add test-new2.sh'
run_w1
assert_exit_code 1 "$RC" "AC2 a file the base ref has and the table lacks fails W1"
assert_contains "$OUT" "test-lost.sh" "AC2 the failure names the file the base ref has"
assert_not_contains "$(printf '%s\n' "$OUT" | grep 'missing (run')" "test-new2" "AC2 a new file is not named among the missing ones"

# AC3: the base ref cannot be read -> a missing line fails as before.
gitfx update-ref -d refs/remotes/origin/main
run_w1
assert_exit_code 1 "$RC" "AC3 an unreadable base ref fails W1 for a missing line"
assert_contains "$OUT" "test-new.sh" "AC3 the failure names the new file when the base ref is unreadable"

# AC4: update-timings.sh writes a line for a test file the table lacks.
printf 'TIMINGS (seconds, slowest first):\n%6s  tests/test-new.sh\n' 5 > "$SANDBOX/log.txt"
OUT="$(cd "$FX" && bash tests/update-timings.sh "$SANDBOX/log.txt" 2>&1)"
RC=$?
assert_exit_code 0 "$RC" "AC4 update-timings.sh over a log exits 0 ($OUT)"
assert_contains "$(cat "$FX/tests/timings.txt")" "5 test-new.sh" "AC4 the table gets a measured line for the file it lacked"

finish
