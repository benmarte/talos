#!/usr/bin/env bash
# test-pr-worktree-exclude.sh -- `pipeline-worktree.sh pr-worktree`'s
# info/exclude append (#1323): the append must terminate an unterminated last
# line, so /.talos/worktrees/ can never merge onto -- and silently break --
# the user's final ignore rule. AC ids are the spec's:
#   AC1  an exclude whose last line has no trailing newline keeps that rule as
#        its own line and gets /.talos/worktrees/ on a line of its own
#   AC2  after that same call the new worktree is ignored in the main
#        checkout: check-ignore exits 0, status is empty, add -A stages nothing
#   AC3  a terminated exclude gets exactly one /.talos/worktrees/ line, the
#        append adds no other line, and the worktree is ignored
# AC4 (the verb's contract: worktree on the PR's head branch under
# .talos/worktrees/, absolute path printed) is covered by
# tests/test-run-docs-worktree.sh AC8; the exit-code/path assertions here
# exercise it on the way.
# A real bare origin and a real pipeline-worktree.sh; pipeline-vcs.sh is a
# stub answering pr-head-ref (the pattern of tests/test-run-docs-worktree.sh).
# No GitHub call, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

# Physical paths: git prints them resolved, and on macOS $TMPDIR is a symlink.
PSB="$(cd "$SANDBOX" && pwd -P)"
ORIGIN="$PSB/origin.git"
DRV="$PSB/driver"
GS="$PSB/gs"
STUB_DIR="$PSB/stub"
export STUB_DIR
ERR="$PSB/stderr"
OUT="$PSB/out"
BR="fix/issue-9-pr"
WT="$DRV/.talos/worktrees/fix-issue-9-pr"
EXCL="$DRV/.git/info/exclude"

# The copied scripts dir with a stubbed provider: pr-head-ref answers with the
# fixture's head branch.
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cat > "$GS/pipeline-vcs.sh" <<'TALOS_pwVcsStub9Xq2Lm5Vt8'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf 'vcs %s\n' "$*" >> "$d/journal"
if [ "${1:-}" = pr-head-ref ]; then
  cat "$d/pr-head-ref.${2:-}" 2>/dev/null || exit 1
  exit 0
fi
exit 0
TALOS_pwVcsStub9Xq2Lm5Vt8

# A bare origin with main and the PR's head branch, and the driver's clone.
git init -q --bare "$ORIGIN"
git clone -q "$ORIGIN" "$PSB/seed" 2>/dev/null
(
  cd "$PSB/seed" || exit 1
  git config user.email t@talos.invalid; git config user.name t
  git checkout -q -b main
  printf 'hello\n' > README.md; git add README.md; git commit -q -m init
  git push -q origin main
  git checkout -q -b "$BR"
  printf 'change\n' > feature.txt; git add feature.txt; git commit -q -m feature
  git push -q origin "$BR"
)
git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main
git clone -q "$ORIGIN" "$DRV" 2>/dev/null
git -C "$DRV" config user.email t@talos.invalid
git -C "$DRV" config user.name t

run_pr_worktree() {  # the verb from the driver's checkout; sets RC, OUT, ERR
  printf '%s\n' "$BR" > "$STUB_DIR/pr-head-ref.12"
  ( cd "$DRV" && bash "$GS/pipeline-worktree.sh" pr-worktree 9 12 ) >"$OUT" 2>"$ERR"
  RC=$?
}
drop_worktree() {  # remove the worktree and its local branch so the verb recreates
  git -C "$DRV" worktree remove --force "$WT" 2>/dev/null
  git -C "$DRV" branch -q -D "$BR" 2>/dev/null
  git -C "$DRV" worktree prune
}

# ── AC1: an unterminated last line ───────────────────────────────────────────
printf 'build/\nsecret.txt' > "$EXCL"   # the user's last rule has NO final newline
run_pr_worktree
assert_eq "0" "$RC" "AC1 pr-worktree exits 0" "$(cat "$OUT") $(cat "$ERR")"
assert_eq "$WT" "$(cat "$OUT")" "AC1 the verb prints the worktree's absolute path"
assert_eq "0" "$(grep -qxF 'secret.txt' "$EXCL" 2>/dev/null; echo "$?")" \
  "AC1 the user's unterminated last rule survives as its own line"
assert_eq "0" "$(grep -qxF '/.talos/worktrees/' "$EXCL" 2>/dev/null; echo "$?")" \
  "AC1 /.talos/worktrees/ is found as its own line afterwards"
assert_eq "1" "$(grep -qxF 'secret.txt/.talos/worktrees/' "$EXCL" 2>/dev/null; echo "$?")" \
  "AC1 the file holds no merged line"
printf 'build/\nsecret.txt\n/.talos/worktrees/\n' > "$PSB/want-ac1"
assert_eq "0" "$(head -n 3 "$EXCL" | cmp -s - "$PSB/want-ac1"; echo "$?")" \
  "AC1 the append is byte-for-byte the pattern on its own line after the user's rules"

# ── AC2: the new worktree is ignored in the main checkout ────────────────────
assert_eq "0" "$(git -C "$DRV" check-ignore -q "$WT" 2>/dev/null; echo "$?")" \
  "AC2 check-ignore exits 0 for the new worktree"
assert_eq "" "$(git -C "$DRV" status --porcelain)" "AC2 the main checkout's status is empty"
git -C "$DRV" add -A 2>/dev/null
assert_eq "" "$(git -C "$DRV" status --porcelain)" "AC2 git add -A cannot stage the worktree"
assert_eq "1" "$(grep -cxF '/.talos/worktrees/' "$EXCL")" \
  "AC2 exactly one /.talos/worktrees/ line is in the exclude"
assert_eq "1" "$(grep -qxF '/.claude/worktrees/' "$EXCL" 2>/dev/null; echo "$?")" \
  "AC2 the legacy /.claude/worktrees/ root is not written"

git -C "$DRV" reset -q   # a pre-fix add -A stages the worktree; unstage it so
                        # AC3's check-ignore is not skewed by a tracked path

# ── AC3: a terminated exclude file (today's normal case) ─────────────────────
drop_worktree
printf 'build/\n' > "$EXCL"
run_pr_worktree
assert_eq "0" "$RC" "AC3 pr-worktree exits 0" "$(cat "$OUT") $(cat "$ERR")"
assert_eq "1" "$(grep -cxF '/.talos/worktrees/' "$EXCL")" \
  "AC3 exactly one /.talos/worktrees/ line is appended"
printf 'build/\n/.talos/worktrees/\n' > "$PSB/want-ac3"
assert_eq "0" "$(head -n 2 "$EXCL" | cmp -s - "$PSB/want-ac3"; echo "$?")" \
  "AC3 the append adds the one line and no other line"
assert_eq "0" "$(git -C "$DRV" check-ignore -q "$WT" 2>/dev/null; echo "$?")" \
  "AC3 the worktree is ignored"

finish
