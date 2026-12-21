#!/usr/bin/env bash
# test-shard-weights-squash-race.sh -- W1 of tests/test-shard-weights.sh does not
# fail a test file merged while a change to tests/timings.txt was open: the
# squash commit's tree holds the file, but the table never had its line (#1679).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

FX="$SANDBOX/fx"
mkdir -p "$FX/tests" "$FX/scripts"
cp "$TALOS_ROOT/tests/test-shard-weights.sh" "$TALOS_ROOT/tests/helpers.sh" "$FX/tests/"
cp "$TALOS_ROOT/scripts/pipeline-paths.sh" "$FX/scripts/"
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/run-tests.sh"
cat > "$FX/talos.pipeline.json" <<'TALOS_Vn3Kp7Ys2BwXc'
{"verify": {"commands": ["bash tests/run-tests.sh --quiet --shard 1/2"]}}
TALOS_Vn3Kp7Ys2BwXc
printf '2 test-shard-weights.sh\n' > "$FX/tests/timings.txt"
for p in github azure gitlab; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-routing-e2e-$p.sh"
  printf '1 test-routing-e2e-%s.sh\n' "$p" >> "$FX/tests/timings.txt"
done
gitfx() { git -C "$FX" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
gitfx init -q -b main
gitfx add -A
gitfx commit -q -m 'R: refit timings.txt'
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-b.sh"
gitfx add -A
gitfx commit -q -m 'B: add test-b.sh without a line'
sed 's/^2 test-shard-weights.sh$/3 test-shard-weights.sh/' "$FX/tests/timings.txt" > "$SANDBOX/timings.new"
cp "$SANDBOX/timings.new" "$FX/tests/timings.txt"
gitfx add -A
gitfx commit -q -m 'M: a table edit squashed after B merged'

OUT="$(cd "$FX" && env -u TALOS_ROOT -u GITHUB_BASE_REF -u GITHUB_EVENT_NAME bash tests/test-shard-weights.sh 2>&1)"
RC=$?
assert_exit_code 0 "$RC" "AC8 a test file in the last timings.txt commit's tree, never in the table, passes W1 ($OUT)"
assert_contains "$OUT" "W1 new test file(s) at default weight until the weekly refit: test-b.sh" "AC8 the note names test-b.sh"

finish
