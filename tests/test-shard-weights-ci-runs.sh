#!/usr/bin/env bash
# test-shard-weights-ci-runs.sh -- W1 of tests/test-shard-weights.sh reads only
# the checkout's own history, so it answers the same on a merge-queue candidate
# that holds several PRs, on the push to main and on a local run; and the shard
# job fetches the full history that rule reads (#1679).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

# AC6: no origin, no GITHUB_BASE_REF; timings.txt commit, then two new files in
# two later commits (two squashed PRs on one candidate, or two merges on main).
FX="$SANDBOX/fx"
mkdir -p "$FX/tests" "$FX/scripts"
cp "$TALOS_ROOT/tests/test-shard-weights.sh" "$TALOS_ROOT/tests/helpers.sh" "$FX/tests/"
cp "$TALOS_ROOT/scripts/pipeline-paths.sh" "$FX/scripts/"
printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/run-tests.sh"
cat > "$FX/talos.pipeline.json" <<'TALOS_Qm4Zr8Wd1NxKe'
{"verify": {"commands": ["bash tests/run-tests.sh --quiet --shard 1/2"]}}
TALOS_Qm4Zr8Wd1NxKe
printf '2 test-shard-weights.sh\n' > "$FX/tests/timings.txt"
for p in github azure gitlab; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-routing-e2e-$p.sh"
  printf '1 test-routing-e2e-%s.sh\n' "$p" >> "$FX/tests/timings.txt"
done
gitfx() { git -C "$FX" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
gitfx init -q -b main
gitfx add -A
gitfx commit -q -m 'refit timings.txt'
for f in test-a.sh test-b.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/$f"
  gitfx add -A
  gitfx commit -q -m "add $f"
done
OUT="$(cd "$FX" && env -u TALOS_ROOT -u GITHUB_BASE_REF -u GITHUB_EVENT_NAME bash tests/test-shard-weights.sh 2>&1)"
RC=$?
assert_exit_code 0 "$RC" "AC6 two files added after the last timings.txt commit pass W1 ($OUT)"
assert_contains "$OUT" "W1 new test file(s) at default weight until the weekly refit: test-a.sh test-b.sh" "AC6 the note names both files"

# AC7: the shard job's checkout fetches the full history.
WF="$TALOS_ROOT/.github/workflows/tests.yml"
shard_checkout="$(awk '
  /^  [a-z-]+:[[:space:]]*$/ { job = $1 }
  job == "shard:" && /uses: actions\/checkout/ { grab = 1 }
  job == "shard:" && grab && /^      - name:/ { exit }
  job == "shard:" && grab { print }
' "$WF")"
assert_contains "$shard_checkout" "fetch-depth: 0" "AC7 the shard job's actions/checkout sets fetch-depth: 0"

finish
