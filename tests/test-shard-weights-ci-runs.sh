#!/usr/bin/env bash
# test-shard-weights-ci-runs.sh -- W1 answers alike on a merge-queue candidate, the
# push to main and a local run, and the shard job fetches the history it reads (#1679).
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
printf '%s\n' '{"verify": {"commands": ["bash tests/run-tests.sh --quiet --shard 1/2"]}}' > "$FX/talos.pipeline.json"
printf '2 test-shard-weights.sh\n' > "$FX/tests/timings.txt"
for p in github azure gitlab; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/test-routing-e2e-$p.sh"
  printf '1 test-routing-e2e-%s.sh\n' "$p" >> "$FX/tests/timings.txt"
done
gitfx() { git -C "$FX" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
gitfx init -q -b main; gitfx add -A; gitfx commit -q -m 'refit timings.txt'
for f in test-a.sh test-b.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$FX/tests/$f"
  gitfx add -A; gitfx commit -q -m "add $f"
done
OUT="$(cd "$FX" && env -u TALOS_ROOT -u GITHUB_BASE_REF -u GITHUB_EVENT_NAME bash tests/test-shard-weights.sh 2>&1)"
RC=$?
assert_exit_code 0 "$RC" "AC6 two files added after the last timings.txt commit pass W1 ($OUT)"
assert_contains "$OUT" "W1 new test file(s) at default weight until the weekly refit: test-a.sh test-b.sh" "AC6 the note names both files"

# AC9: every shard running W1 checks out the full history.
for spec in tests.yml:shard canary.yml:macos; do
  wf="$TALOS_ROOT/.github/workflows/${spec%%:*}"; job="${spec##*:}:"
  checkout="$(awk -v want="$job" '
    /^  [a-z-]+:[[:space:]]*$/ { job = $1 }
    job == want && /uses: actions\/checkout/ { grab = 1 }
    job == want && grab && /^      - name:/ { exit }
    job == want && grab { print }
  ' "$wf")"
  if [ "$job" = shard: ]; then
    assert_contains "$checkout" "contains(env.SLICE, ' test-shard-weights.sh') && '0'" "AC9 the Linux shard running W1 gets full history"
  else
    assert_contains "$checkout" "fetch-depth: 0" "AC9 the canary macos checkout gets full history"
  fi
done

finish
