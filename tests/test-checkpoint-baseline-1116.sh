#!/usr/bin/env bash
# test-checkpoint-baseline-1116.sh -- the stage-start baseline: a checkpoint
# leaves the untracked files that predate the stage alone, and a provider
# failover checkpoints only the roles that edit files (#1116). AC ids are the
# spec's. Local bare origin, stub runners and gh; no real LLM, no network.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

WT="$TALOS_ROOT/scripts/pipeline-worktree.sh"
AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
ORIGIN="$SANDBOX/origin.git"
ERR="$SANDBOX/err.txt"
export RUNNER_LOG="$SANDBOX/runner.log"
export STUB_PROMPT_DIR="$SANDBOX/prompts"
mkdir -p "$STUB_PROMPT_DIR"
git init -q --bare "$ORIGIN"
git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main

mode() { python3 -I -c 'import os,sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o777)[2:])' "$1"; }
origin_ref() { git -C "$ORIGIN" rev-parse --verify --quiet "refs/heads/$1" 2>/dev/null || echo none; }
# records <baseline file>: its NUL-separated records, one per line.
records() { [ ! -f "$1" ] || tr '\0' '\n' < "$1"; }

# new_checkout <dir> <n> [<config json>]: a checkout of its own (the sandbox
# holds the stubs and their journals), on fix/issue-<n>-x, with a bare origin.
new_checkout() {
  mkdir -p "$1"
  git -C "$1" init -q
  git -C "$1" config user.email test@talos
  git -C "$1" config user.name "talos test"
  git -C "$1" symbolic-ref HEAD refs/heads/main
  git -C "$1" remote add origin "$ORIGIN"
  local _cfg="${3:-}"
  [ -n "$_cfg" ] || _cfg='{}'
  printf '%s\n' "$_cfg" > "$1/talos.pipeline.json"
  printf '.talos/\n' > "$1/.gitignore"
  printf 'one\n' > "$1/src.txt"
  git -C "$1" add .gitignore src.txt talos.pipeline.json
  git -C "$1" commit -q -m root
  git -C "$1" checkout -q -b "fix/issue-$2-x"
}
# start_stage <issue> <role>: pipeline-agent.sh in the current directory.
start_stage() { OUT="$(TALOS_ISSUE="$1" bash "$AGENT" "$2" "the task text" 2>"$ERR")"; RC=$?; }

# ── AC5: pipeline-agent.sh records the baseline at stage start ───────────────
# A path with a space, and a stage started from a subfolder.
CO="$SANDBOX/check out"
new_checkout "$CO" 7
mkdir -p "$CO/qa shots" "$CO/sub"
printf 'png\n' > "$CO/qa shots/home 375.png"
printf 'notes\n' > "$CO/NOTES-local.md"
TOP="$(git -C "$CO" rev-parse --show-toplevel)"
BASELINE="$CO/.git/talos/handoff/7.baseline"
cd "$CO/sub" || exit 1
export STUB_CLAUDE_HOOK="printf made > '$CO/test-new.sh'"
start_stage 7 developer
unset STUB_CLAUDE_HOOK
cd "$CO" || exit 1
assert_eq "0" "$RC" "AC5 the stage itself succeeds"
assert_file_exists "$BASELINE" "AC5 the stage start writes the baseline next to the handoff"
assert_eq "600" "$(mode "$BASELINE" 2>/dev/null)" "AC5 the baseline mode is 0600"
assert_eq "$TOP" "$(records "$BASELINE" | sed -n 1p)" "AC5 the baseline names its checkout's top-level path"
assert_contains "$(records "$BASELINE")" "NOTES-local.md" "AC5 it lists an untracked file that existed before the start"
assert_contains "$(records "$BASELINE")" "qa shots/home 375.png" "AC5 it lists a path with spaces, relative to the top level"
assert_not_contains "$(records "$BASELINE")" "test-new.sh" "AC5 it does not list a file the stub runner created"
assert_file_exists "$CO/test-new.sh" "AC5 control: the stub runner did create that file"

# A new stage start replaces the baseline.
start_stage 7 developer
assert_contains "$(records "$BASELINE")" "test-new.sh" "AC5 the next stage start replaces the baseline"
rm -f "${CO:?}/test-new.sh" "${BASELINE:?}"
printf 'notes\n' > "$CO/NOTES-local.md"

# ── AC1, AC2: the checkpoint leaves the baseline files alone ─────────────────
start_stage 7 developer
assert_file_exists "$BASELINE" "AC1 setup: the stage-start baseline lists the two untracked files"
printf 'two\n' >> "$CO/src.txt"
printf 'new\n' > "$CO/test-new.sh"
printf 'new\n' > "$CO/qa shots/new by stage.txt"
bash "$WT" checkpoint 7 </dev/null >/dev/null 2>"$ERR"; rc=$?
COMMITTED="$(git -C "$CO" show --name-only --format= HEAD)"
TREE="$(git -C "$CO" ls-tree -r --name-only HEAD)"
PUSHED="$(git -C "$ORIGIN" ls-tree -r --name-only refs/heads/fix/issue-7-x 2>/dev/null)"
assert_contains "$COMMITTED" "src.txt" "AC1 the tracked edit is committed"
assert_contains "$COMMITTED" "test-new.sh" "AC1 a new untracked file created after the baseline is committed"
assert_contains "$COMMITTED" "qa shots/new by stage.txt" "AC1 a new file beside a baseline file is committed"
assert_not_contains "$TREE" "NOTES-local.md" "AC1 the commit does not contain the first baseline file"
assert_not_contains "$TREE" "home 375.png" "AC1 the commit does not contain the second baseline file"
assert_eq "$(git -C "$CO" rev-parse HEAD)" "$(origin_ref fix/issue-7-x)" "AC1 the branch is pushed"
assert_contains "$PUSHED" "test-new.sh" "AC1 control: the pushed branch holds the stage's file"
assert_not_contains "$PUSHED" "NOTES-local.md" "AC1 the pushed branch does not contain the first baseline file"
assert_not_contains "$PUSHED" "home 375.png" "AC1 the pushed branch does not contain the second baseline file"
assert_file_exists "$CO/NOTES-local.md" "AC1 the baseline files stay on disk"
assert_eq "0" "$rc" "AC2 the checkpoint exits 0"
LEFT="$(grep 'predate the stage' "$ERR")"
assert_contains "$LEFT" "pipeline-worktree: checkpoint: left 2 untracked file(s) that predate the stage: " "AC2 one line says two files were left"
assert_contains "$LEFT" "NOTES-local.md" "AC2 it names the first path"
assert_contains "$LEFT" "qa shots/home 375.png" "AC2 it names the second path"
assert_eq "1" "$(printf '%s\n' "$LEFT" | wc -l | tr -d ' ')" "AC2 it is one line"

# A tracked deletion is a tracked change. More than 3 left files: 3 are named,
# and a control character in a name cannot forge a line.
rm -f "${CO:?}/test-new.sh"
printf 'x\n' > "$CO/$(printf 'a\nforged line')"
printf 'x\n' > "$CO/b.log"
printf 'x\n' > "$CO/c.log"
start_stage 7 developer
bash "$WT" checkpoint 7 </dev/null >/dev/null 2>"$ERR"
assert_not_contains "$(git -C "$CO" ls-tree -r --name-only HEAD)" "test-new.sh" "AC1 a tracked deletion is committed"
assert_contains "$(cat "$ERR")" "left 5 untracked file(s)" "AC2 the count is of all the left files"
assert_eq "3" "$(sed -n 's/.*predate the stage: //p' "$ERR" | awk -F', ' '{print NF}')" "AC2 at most three paths are named"
assert_eq "0" "$(grep -c '^forged line' "$ERR")" "AC2 a newline in a file name cannot forge a line"

# An unreadable baseline is not "no baseline": nothing is staged.
rm -f "${BASELINE:?}"
mkdir "$BASELINE"
HEAD7="$(git -C "$CO" rev-parse HEAD)"
bash "$WT" checkpoint 7 </dev/null >/dev/null 2>"$ERR"; rc=$?
assert_eq "1" "$rc" "AC1 an unreadable baseline: the checkpoint exits 1"
assert_eq "$HEAD7" "$(git -C "$CO" rev-parse HEAD)" "AC1 an unreadable baseline: nothing is committed"
rmdir "$BASELINE"

# ── AC3 (same): no baseline keeps today's behaviour ──────────────────────────
CO3="$SANDBOX/nobase"
new_checkout "$CO3" 9
printf 'notes\n' > "$CO3/NOTES-local.md"
mkdir -p "$CO3/qa shots"
printf 'png\n' > "$CO3/qa shots/home 375.png"
printf 'S=1\n' > "$CO3/.env"
(cd "$CO3" && bash "$WT" checkpoint 9 </dev/null >/dev/null 2>"$ERR"); rc=$?
COMMITTED="$(git -C "$CO3" show --name-only --format= HEAD)"
assert_eq "0" "$rc" "AC3 no baseline: the checkpoint exits 0"
assert_contains "$COMMITTED" "NOTES-local.md" "AC3 no baseline: an untracked file is committed"
assert_contains "$COMMITTED" "qa shots/home 375.png" "AC3 no baseline: every untracked file is committed"
assert_not_contains "$COMMITTED" ".env" "AC3 no baseline: a forbidden file is not committed"

# ── AC4: a baseline of another checkout is ignored ───────────────────────────
CO2="$SANDBOX/linked"
rm -f "${CO:?}/b.log" "${CO:?}/c.log"
git -C "$CO" checkout -q main
git -C "$CO" worktree add -q "$CO2" fix/issue-7-x
printf 'mine\n' > "$CO/NOTES-local.md"
start_stage 7 developer          # the baseline now belongs to $CO
assert_contains "$(records "$BASELINE")" "NOTES-local.md" "AC4 setup: the other checkout's baseline lists NOTES-local.md"
printf 'here\n' > "$CO2/NOTES-local.md"
(cd "$CO2" && bash "$WT" checkpoint 7 </dev/null >/dev/null 2>"$ERR"); rc=$?
assert_eq "0" "$rc" "AC4 the checkpoint exits 0"
assert_contains "$(git -C "$CO2" show --name-only --format= HEAD)" "NOTES-local.md" "AC4 the same path in this checkout is committed"
assert_not_contains "$(cat "$ERR")" "predate the stage" "AC4 nothing is reported as left"

# ── AC6: a failover checkpoints only the writing roles ───────────────────────
for role in validator pm reviewer security qa adversarial planner developer docs; do
  co="$SANDBOX/fo-$role"
  case "$role" in developer) n=81 ;; docs) n=82 ;; *) n=80 ;; esac
  new_checkout "$co" "$n" '{"agents": {"fallback": ["codex"]}}'
  cd "$co" || exit 1
  : > "$RUNNER_LOG"
  before="$(git rev-parse HEAD)"
  export STUB_CLAUDE_HOOK="printf shot > '$co/shot.png'"
  STUB_CLAUDE_EXIT=75 start_stage "$n" "$role"
  unset STUB_CLAUDE_HOOK
  assert_eq "0" "$RC" "AC6 $role: the failover goes on and the fallback runner succeeds"
  assert_eq "1" "$(grep -c '^CODEX ARGS' "$RUNNER_LOG")" "AC6 $role: the fallback runner ran"
  case "$role" in
    developer|docs)
      assert_eq "wip(#$n): checkpoint" "$(git log -1 --format=%s)" "AC6 $role still checkpoints"
      assert_file_exists "$co/.git/talos/handoff/$n.json" "AC6 $role: the handoff is written"
      assert_contains "$(git -C "$ORIGIN" ls-tree -r --name-only "refs/heads/fix/issue-$n-x")" "shot.png" "AC6 $role: the stage's file is pushed" ;;
    *)
      assert_eq "$before" "$(git rev-parse HEAD)" "AC6 $role makes no checkpoint commit"
      assert_file_absent "$co/.git/talos/handoff/$n.json" "AC6 $role writes no handoff"
      assert_not_contains "$(cat "$ERR")" "checkpoint-skipped" "AC6 $role: no checkpoint-skipped note" ;;
  esac
  git -C "$ORIGIN" update-ref -d "refs/heads/fix/issue-$n-x" 2>/dev/null || true
done

finish
