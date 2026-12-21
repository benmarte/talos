#!/usr/bin/env bash
# W1 reads tests/timings.txt's whole history, merges included (#1679).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
FX="$SANDBOX/fx"
mkdir -p "$FX/tests" "$FX/scripts"
cp "$TALOS_ROOT/tests/test-shard-weights.sh" "$TALOS_ROOT/tests/helpers.sh" "$FX/tests/"
cp "$TALOS_ROOT/scripts/pipeline-paths.sh" "$FX/scripts/"
printf 'exit 0\n' > "$FX/tests/run-tests.sh"
printf '%s\n' '{"verify": {"commands": ["bash tests/run-tests.sh --shard 1/2"]}}' > "$FX/talos.pipeline.json"
printf '2 test-shard-weights.sh\n' > "$FX/tests/timings.txt"
for p in github azure gitlab; do
  printf 'exit 0\n' > "$FX/tests/test-routing-e2e-$p.sh"; printf '1 test-routing-e2e-%s.sh\n' "$p" >> "$FX/tests/timings.txt"
done
g() { git -C "$FX" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
g init -q -b main; g add -A; g commit -q -m base
g checkout -q -b side; printf '5 test-shard-weights.sh\n' >> "$FX/tests/timings.txt"; g commit -q -am 'side: edit the table'
cp "$FX/tests/timings.txt" "$SANDBOX/side.txt"
g checkout -q main; printf 'exit 0\n' > "$FX/tests/test-x.sh"; printf '4 test-x.sh\n' >> "$FX/tests/timings.txt"
g add -A; g commit -q -m 'main: add test-x.sh with its line'
g checkout -q side; g merge -q --no-ff --no-commit main >/dev/null 2>&1   # keep side's table: main's new line is dropped
cp "$SANDBOX/side.txt" "$FX/tests/timings.txt"; g add -A; g commit -q -m 'merge main, keep our table'
OUT="$(cd "$FX" && env -u TALOS_ROOT -u GITHUB_BASE_REF -u GITHUB_EVENT_NAME bash tests/test-shard-weights.sh 2>&1)"; RC=$?
assert_exit_code 1 "$RC" "AC10 a merge that dropped main's new line fails W1 ($OUT)"
assert_contains "$(printf '%s\n' "$OUT" | grep 'missing (run')" "test-x.sh" "AC10 the failure names the file the merge dropped"
finish
