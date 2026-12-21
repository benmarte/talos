#!/usr/bin/env bash
# test-agent-killed-checkpoint.sh -- a developer or docs stage whose agent is
# killed by a signal checkpoints its work before the failure is reported, so
# the lane is clean and the issue's next run can claim it. AC ids are the
# spec's. Local bare origin and a stub runner; no real LLM, no network.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
ORIGIN="$SANDBOX/origin.git"
ERR="$SANDBOX/err.txt"
export RUNNER_LOG="$SANDBOX/runner.log"
git init -q --bare "$ORIGIN"
git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main

new_checkout() {  # <dir> <issue>
  mkdir -p "$1"
  git -C "$1" init -q
  git -C "$1" config user.email test@talos
  git -C "$1" config user.name "talos test"
  git -C "$1" symbolic-ref HEAD refs/heads/main
  git -C "$1" remote add origin "$ORIGIN"
  printf '{}\n' > "$1/talos.pipeline.json"
  printf '.talos/\n' > "$1/.gitignore"
  printf 'one\n' > "$1/src.txt"
  git -C "$1" add .gitignore src.txt talos.pipeline.json
  git -C "$1" commit -q -m root
  git -C "$1" checkout -q -b "fix/issue-$2-x"
}
origin_has() { git -C "$ORIGIN" show "refs/heads/$1:src.txt" 2>/dev/null; }
# run_stage <issue> <role> <hook> [<exit>]: the stub edits a tracked file, then <hook>.
run_stage() {
  STUB_CLAUDE_HOOK="printf 'edited\n' >> '$PWD/src.txt'; $3" STUB_CLAUDE_EXIT="${4:-0}" \
    TALOS_ISSUE="$1" bash "$AGENT" "$2" "the task" >/dev/null 2>"$ERR"
  RC=$?
}

# ── AC1: developer and docs, killed by SIGTERM ───────────────────────────────
n=11
for role in developer docs; do
  n=$((n + 1))
  co="$SANDBOX/kill-$role"
  new_checkout "$co" "$n"
  cd "$co" || exit 1
  before="$(git rev-parse HEAD)"
  run_stage "$n" "$role" 'kill -TERM $$'
  assert_eq "143" "$RC" "AC1 $role: the stage exits with the runner's failure code"
  assert_contains "$(cat "$ERR")" "talos:killed checkpoint role=$role rc=143" "AC1 $role: the checkpoint line is printed"
  assert_eq "1" "$(git rev-list --count "$before..HEAD")" "AC1 $role: one new commit"
  assert_contains "$(origin_has "fix/issue-$n-x")" "edited" "AC1 $role: the commit is on the issue branch of the remote"
  assert_file_exists "$co/.git/talos/handoff/$n.json" "AC1 $role: the handoff is written"
  assert_eq "" "$(git status --porcelain --untracked-files=no)" "AC1 $role: no uncommitted tracked change is left"
done

# ── AC2: another role is not checkpointed ────────────────────────────────────
co="$SANDBOX/kill-qa"
new_checkout "$co" 20
cd "$co" || exit 1
before="$(git rev-parse HEAD)"
run_stage 20 qa 'kill -TERM $$'
assert_eq "143" "$RC" "AC2 qa: the stage exits with the runner's failure code"
assert_eq "$before" "$(git rev-parse HEAD)" "AC2 qa: no commit"
assert_file_absent "$co/.git/talos/handoff/20.json" "AC2 qa: no handoff"
assert_not_contains "$(cat "$ERR")" "talos:killed" "AC2 qa: no talos:killed line"

# ── AC3: a plain failure is not checkpointed ─────────────────────────────────
co="$SANDBOX/fail-dev"
new_checkout "$co" 30
cd "$co" || exit 1
before="$(git rev-parse HEAD)"
run_stage 30 developer ':' 1
assert_eq "1" "$RC" "AC3 the stage exits 1"
assert_eq "$before" "$(git rev-parse HEAD)" "AC3 no commit"
assert_file_absent "$co/.git/talos/handoff/30.json" "AC3 no handoff"
assert_contains "$(git status --porcelain --untracked-files=no)" "src.txt" "AC3 the change stays uncommitted"
assert_not_contains "$(cat "$ERR")" "talos:killed" "AC3 no talos:killed line"

# ── AC4: a checkpoint that cannot push is skipped, the exit code is unchanged ─
co="$SANDBOX/nopush"
new_checkout "$co" 40
cd "$co" || exit 1
rm -rf "${ORIGIN:?}"
run_stage 40 developer 'kill -TERM $$'
assert_eq "143" "$RC" "AC4 the stage still exits with the runner's failure code"
assert_contains "$(cat "$ERR")" "talos:killed checkpoint-skipped role=developer" "AC4 the skipped line is printed"

finish
