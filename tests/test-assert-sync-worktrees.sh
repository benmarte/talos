#!/usr/bin/env bash
# test-assert-sync-worktrees.sh — regression test for issue #119.
#
# assert-sync aborted on the orchestrator's own checkout whenever Talos had
# created worktrees, because .talos/worktrees/ was not in .gitignore.
# git status --porcelain reported it as untracked and the dirty-tree guard
# fired, blocking every pipeline run.
#
# Cases tested:
#   1. (REGRESSION) .talos/worktrees/ present and listed in .gitignore
#      — assert-sync exits 0. MUST fail on the old code (without .gitignore
#      entry) to serve as the RED proof.
#   2. Genuinely dirty tree (edited tracked file + unrelated untracked file)
#      — assert-sync exits 1 and names BOTH files. Proves the guard was not
#      weakened by the gitignore fix.
#   3. Clean checkout with no worktrees — exits 0, no output.
#
# MEASUREMENT DISCIPLINE: `out=$(cmd 2>&1); rc=$?` throughout — never pipe.
#
# Fixtures are self-asserting: each case verifies the fixture is in the
# state it claims before running assert-sync, so a broken fixture fails loudly
# here rather than silently masking what is being measured.
set -u
. "$(dirname "$0")/helpers.sh"

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"

# ── Shared fixture ────────────────────────────────────────────────────────────
# Build a minimal local git repo with a bare "origin" so assert-sync can fetch.
make_sandbox

git config user.email "test@talos.invalid"
git config user.name  "talos-test"

# Exercise the real worktree ignore rule, adding only sandbox infrastructure.
cp "$TALOS_ROOT/.gitignore" .gitignore
printf '\norigin.git/\n.home/\n' >> .gitignore

# Write a placeholder config file so the initial commit has a tracked file;
# we rewrite it with the real base branch once we know it.
printf '{"base_branch":"placeholder","vcs":{"provider":"github"}}' > talos.pipeline.json

git add .gitignore talos.pipeline.json
git commit -q -m "root: add gitignore and config"

# Create a bare "origin" and wire it up.
ORIGIN_DIR="$SANDBOX/origin.git"
git clone -q --bare . "$ORIGIN_DIR"
git remote remove origin 2>/dev/null || true
git remote add origin "$ORIGIN_DIR"
git fetch -q origin

# Detect the actual default branch from the bare clone so the fixture is
# platform-independent regardless of init.defaultBranch (main vs master).
BASE="$(git -C "$ORIGIN_DIR" symbolic-ref HEAD 2>/dev/null | sed 's|.*/||')"
[ -z "$BASE" ] && BASE="main"

# Rewrite the config with the detected branch name — JSON, no PyYAML needed.
printf '{"base_branch":"%s","vcs":{"provider":"github"}}' "$BASE" > talos.pipeline.json
git add talos.pipeline.json
git commit -q -m "update config: base_branch=$BASE"

# Push so local and origin are level.
git branch -u "origin/$BASE" "$BASE" 2>/dev/null || true
git push -q origin "$BASE"

# Self-assertion: local must be level with origin/<BASE> before any test runs,
# so a broken fixture fails loudly here rather than silently skewing results.
_setup_ahead="$(git rev-list --count "origin/$BASE..HEAD" 2>/dev/null || echo "?")"
assert_eq "0" "$_setup_ahead" "fixture: local is level with origin/$BASE (0 commits ahead)"

# ── Test 1 (REGRESSION): .talos/worktrees/ present — exits 0 ────────────────
# Mutation that makes this test fail: remove .talos/ from .gitignore.
#
# Simulate Talos having created a worktree directory.  The content does not
# matter; the path's presence and its gitignore treatment do.
mkdir -p ".talos/worktrees/agent-deadbeef"
touch ".talos/worktrees/agent-deadbeef/talos.pipeline.json"

# git status can collapse an ignored parent to .talos/; check the path directly.
git check-ignore -q .talos/worktrees/
assert_exit_code 0 "$?" "T1 fixture: .talos/worktrees/ is ignored by git"

out="$(bash "$VCS" assert-sync 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "T1: assert-sync exits 0 when only .talos/worktrees/ present"
assert_eq "" "$out" "T1: assert-sync produces no output when only .talos/worktrees/ present"

# Clean up worktrees directory for subsequent tests.
rm -rf ".talos/worktrees"

# ── Test 2: Genuinely dirty tree — exits 1, names BOTH files ─────────────────
# Mutation that makes this test fail: weakening assert-sync to skip untracked
# files or to filter by path pattern.
#
# Create two distinct dirty conditions:
#   (a) an edited tracked file
#   (b) an unrelated untracked file
# Config validation precedes assert-sync: change the file without breaking JSON.
printf '\n' >> talos.pipeline.json           # (a) tracked, modified
echo "scratch"  >  untracked-scratch.txt      # (b) untracked

# Fixture assertion: git status must show both files.
_dirty="$(git status --porcelain 2>/dev/null)"
assert_contains "$_dirty" "talos.pipeline.json" "T2 fixture: tracked modified file visible"
assert_contains "$_dirty" "untracked-scratch.txt" "T2 fixture: untracked file visible"

out="$(bash "$VCS" assert-sync 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "T2: dirty tree exits 1"
assert_contains "$out" "dirty" "T2: output mentions dirty"
assert_contains "$out" "talos.pipeline.json" "T2: output names modified tracked file"
assert_contains "$out" "untracked-scratch.txt" "T2: output names untracked file"
assert_contains "$out" "commit or stash" "T2: output instructs commit or stash"

# Clean up dirty state.
git checkout -q -- talos.pipeline.json
rm -f untracked-scratch.txt

# ── Test 3: Clean checkout, no worktrees — exits 0, no output ────────────────
# Fixture assertion: tree must be clean.
_clean="$(git status --porcelain 2>/dev/null)"
assert_eq "" "$_clean" "T3 fixture: working tree is clean"

out="$(bash "$VCS" assert-sync 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "T3: clean checkout, no worktrees — exits 0"
assert_eq "" "$out" "T3: clean checkout produces no output"

finish
