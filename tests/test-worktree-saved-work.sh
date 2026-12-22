#!/usr/bin/env bash
# test-worktree-saved-work.sh -- `pipeline-worktree.sh save` and `restore` (#1681):
# the unfinished work of a developer or docs stage goes to a private local ref,
# refs/talos/wip/<N>/<role>, and comes back in any worktree of the clone.
# Local bare origins, a stub provider; no real LLM, no network.
#   AC25: a merge in progress comes back with its merge parent.
#   AC26: a save runs no hook, and a second save keeps the first.
#   AC27: post-merge removes the refs and names their commits.
#   Also: nothing is moved unless all of it can be saved, and what cannot be
#   put back stays under its ref.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

SCRIPTS="$SANDBOX/scripts"; WT="$SCRIPTS/pipeline-worktree.sh"
cp -R "$TALOS_ROOT/scripts" "$SCRIPTS" || exit 1
# The provider: only the forbidden-files list is asked of it here.
cat > "$SCRIPTS/pipeline-vcs.sh" <<'STUB'
#!/usr/bin/env bash
case "$1" in
  forbidden-files-patterns) [ ! -e "$SANDBOX/no-patterns" ] || exit 1; printf '.env\nid_rsa\n' ;;
  read-comments) echo '{"comments":[]}' ;;
  *) echo '{}' ;;
esac
STUB
export SANDBOX GIT_CONFIG_NOSYSTEM=1
git config --global user.name t; git config --global user.email t@example.com
BR=fix/issue-9-x

# new <name>: a clone $P/m with branch $BR pushed, and two detached worktrees.
new() {
  P="$SANDBOX/$1"; mkdir -p "$P"
  git init -q --bare "$P/o.git"; git -C "$P/o.git" symbolic-ref HEAD refs/heads/main
  git clone -q "$P/o.git" "$P/m" 2>/dev/null; cd "$P/m" || exit 1
  git symbolic-ref HEAD refs/heads/main
  printf '{"base_branch":"main"}\n' > talos.pipeline.json
  printf 'a\nb\nc\n' > f; echo keep > del; echo S=1 > .env; echo readme > README.md
  git add -A; git commit -qm base; git push -q origin main
  git checkout -q -b "$BR"; echo pr >> f; git commit -qam pr; git push -q -u origin "$BR"
  git checkout -q main
  git worktree add -q --detach "$P/l1" origin/main; git worktree add -q --detach "$P/l2" origin/main
  cd "$P/l1" || exit 1
}
# save|restore <role>: the verb's answer in OUT, its status in RC.
save() { OUT="$(bash "$WT" save 9 "$1" 2>"$SANDBOX/err")"; RC=$?; }
restore() { OUT="$(bash "$WT" restore 9 "$1" 2>"$SANDBOX/err")"; RC=$?; }
refs() { git for-each-ref --format='%(refname)' refs/talos | wc -l | tr -d ' '; }
tracked() { git status --porcelain --untracked-files=no; }
where() { git symbolic-ref -q --short HEAD || echo detached; }

# ── A round trip into another worktree ───────────────────────────────────────
new trip; git checkout -q "$BR"
echo red > t; git add t; git commit -qm 'test: red'; HEAD0="$(git rev-parse HEAD)"
echo edit >> f; mkdir d; echo x > d/run.sh; chmod +x d/run.sh; rm del; echo staged > s; git add s
save developer
assert_eq_ctx "0" "$RC" "save: exit 0" "$(cat "$SANDBOX/err")"
assert_contains "$OUT" "talos:saved-work state=saved ref=refs/talos/wip/9/developer commit=" "save: says where the work is"
assert_eq "detached||$(git rev-parse origin/main)" "$(where)|$(git status --porcelain)|$(git rev-parse HEAD)" "save: the checkout is clean, at the base, on no branch"
assert_eq "" "$(git for-each-ref "refs/heads/$BR")" "save: the local issue branch is gone"
assert_eq "pr" "$(git -C "$P/o.git" log -1 --format=%s "$BR")" "save: the remote branch has not moved"
cd "$P/m" || exit 1; git worktree remove "$P/l1"; git reflog expire --expire=now --all; git gc -q --prune=now
cd "$P/l2" || exit 1; restore developer
assert_eq_ctx "0" "$RC" "restore: exit 0" "$(cat "$SANDBOX/err")"
assert_contains "$OUT" "talos:saved-work state=restored commit=" "restore: says the work is back"
assert_eq "$BR|$HEAD0" "$(where)|$(git rev-parse HEAD)" "restore: the same branch and local commit"
assert_eq "A d/run.sh,D del,M f,A s" "$(git diff --name-status --no-renames | sort -k2 | tr '\t\n' ' ,' | sed 's/,$//')" "restore: edits, new files and deletions are uncommitted changes in git diff"
assert_eq "x|exec" "$(cat d/run.sh)|$([ -x d/run.sh ] && echo exec)" "restore: contents and modes"
assert_eq "|0" "$(git diff --cached --name-only --diff-filter=ad)|$(refs)" "restore: the index is clean and the ref is gone"
assert_eq "origin/$BR" "$(git rev-parse --abbrev-ref '@{u}')" "restore: the branch tracks origin again"

# ── AC25: a merge with conflicts in progress ─────────────────────────────────
new merge; cd "$P/m" || exit 1; printf 'a\nMAIN\nc\n' > f; echo n > mainonly; git add -A; git commit -qm m2; git push -q origin main; M2="$(git rev-parse HEAD)"
cd "$P/l1" || exit 1; git checkout -q "$BR"; printf 'a\nPR\nc\npr\n' > f; git commit -qam pr2; git push -q origin "$BR"
git merge origin/main >/dev/null 2>&1
assert_contains "$(tracked)" "UU f" "AC25 setup: the merge stopped on a conflict"
save developer
assert_eq "0||" "$RC|$(git rev-parse -q --verify MERGE_HEAD)|$(tracked)" "AC25 the merge is saved and none is left in the checkout"
cd "$P/l2" || exit 1; restore developer
assert_eq "$M2" "$(git rev-parse -q --verify MERGE_HEAD)" "AC25 the merge parent is back in the other worktree"
assert_contains "$OUT" " merge=$M2" "AC25 the answer names the merge"
assert_contains "$(git diff --check)" "f:2: leftover conflict marker" "AC25 git diff --check finds the conflict"
printf 'a\nBOTH\nc\npr\n' > f; git add -A; git commit -q --no-edit 2>/dev/null
assert_eq "2" "$(git log -1 --format=%P | wc -w | tr -d ' ')" "AC25 finishing it gives a commit with two parents"

# ── AC26: no hook, no signature; a second save keeps the first ───────────────
new hooks
for h in pre-commit post-checkout reference-transaction; do printf '#!/bin/sh\nexit 1\n' > "$P/m/.git/hooks/$h"; chmod +x "$P/m/.git/hooks/$h"; done
git config commit.gpgsign true; git config user.signingkey nope
git -c core.hooksPath=/dev/null checkout -q "$BR"; echo one >> f
save developer; ONE="$(git rev-parse -q --verify refs/talos/wip/9/developer)"
assert_eq_ctx "0||detached" "$RC|$(tracked)|$(where)" "AC26 the save succeeds although every hook fails" "$(cat "$SANDBOX/err")"
git -c core.hooksPath=/dev/null checkout -q "$BR"; echo two >> f
save developer
assert_eq "0" "$RC" "AC26 a second save over an unrestored one succeeds"
all="$(git for-each-ref --format='%(objectname)' refs/talos/wip/9)"
assert_contains "$all" "$ONE" "AC26 the first saved commit is still under a ref"
assert_eq "2 two" "$(refs) $(git show refs/talos/wip/9/developer:f | tail -n 1)" "AC26 the second one is the current one"
restore developer
assert_contains "$OUT" "state=kept why=older ref=refs/talos/wip/9/developer-" "AC26 a restore names the older work too"

# ── AC27: post-merge removes the refs ────────────────────────────────────────
new merged; git checkout -q "$BR"; echo one >> f; save developer; SHA="$(git rev-parse refs/talos/wip/9/developer)"
git update-ref refs/talos/wip/90/developer HEAD
out="$(cd "$P/m" && TALOS_HOME="$SANDBOX/th" bash "$SCRIPTS/talos.sh" post-merge 12 9 2>"$SANDBOX/err")"
assert_eq_ctx "refs/talos/wip/90/developer" "$(git for-each-ref --format='%(refname)' refs/talos)" "AC27 post-merge removes the issue's refs, no other issue's" "$out $(cat "$SANDBOX/err")"
assert_eq "1" "$(printf '%s\n' "$out" | grep -c "$SHA")" "AC27 one line of its output names the commit"

# ── Nothing is moved unless all of it can be saved ───────────────────────────
# refused <label>: the save exits 1 and leaves the checkout as it was, no ref.
refused() {
  local before after
  before="$(where) $(git rev-parse HEAD) $(git status --porcelain) $(git rev-parse -q --verify MERGE_HEAD)"
  save developer
  after="$(where) $(git rev-parse HEAD) $(git status --porcelain) $(git rev-parse -q --verify MERGE_HEAD)"
  assert_eq "1 $before 0" "$RC $after $(refs)" "$1: refused, nothing moved, no ref"
}
new env; git checkout -q "$BR"; echo e >> f; echo S=2 > .env; refused "a tracked secret file was edited"
git checkout -q .env; : > "$SANDBOX/no-patterns"; refused "the forbidden-files list cannot be read"; rm "$SANDBOX/no-patterns"
new nopat; cd "$P/m" || exit 1; echo M > f; git commit -qam m2; git push -q origin main; cd "$P/l1" || exit 1; git checkout -q "$BR"; git merge origin/main >/dev/null 2>&1
: > "$SANDBOX/no-patterns"; refused "the same with a merge in progress"; rm "$SANDBOX/no-patterns"
new rebase; cd "$P/m" || exit 1; echo M > f; git commit -qam m2; git push -q origin main; cd "$P/l1" || exit 1; git checkout -q "$BR"; git rebase origin/main >/dev/null 2>&1
refused "a rebase is in progress"
new other; echo e >> f; refused "a tracked edit on no issue branch"
new detached; echo e >> f; git commit -qam lost; refused "a commit on no branch at all"
new lock; git checkout -q "$BR"; echo e >> f; : > "$(git rev-parse --git-path index.lock)"; refused "another git holds the index"
# The base brings a file that an unsaved one on disk would be overwritten by.
new collide; cd "$P/m" || exit 1; echo theirs > id_rsa; git add id_rsa; git commit -qm k; git push -q origin main
cd "$P/l1" || exit 1; git checkout -q "$BR"; echo mine > id_rsa; echo e >> f; echo n > new
save developer
assert_eq "1 $BR mine e 0" "$RC $(where) $(cat id_rsa) $(tail -n 1 f) $(refs)" "a checkout git refuses to leave: the work is put back, no ref"
assert_eq "new" "$(git diff --name-only --diff-filter=A)" "a checkout git refuses to leave: new files are there too"

# ── What is not saved stays on disk ──────────────────────────────────────────
new disk; git checkout -q "$BR"; echo old > predates
( . "$SCRIPTS/pipeline-paths.sh"; _talos_write_baseline 9 )
echo e >> f; echo k > id_rsa; echo n > new; git add id_rsa
save developer
assert_eq "0 old k" "$RC $(cat predates) $(cat id_rsa)" "a predating file and an untracked secret stay on disk"
assert_eq "new" "$(git diff --name-only --diff-filter=A "origin/$BR" refs/talos/wip/9/developer)" "only the stage's own new file is in the saved commit"
new nothing; git checkout -q "$BR"; save developer
assert_eq "0 talos:saved-work state=nothing $BR 0" "$RC $OUT $(where) $(refs)" "nothing to save: nothing is done"

# ── First round, never pushed; docs in its own worktree ──────────────────────
new first; git checkout -q -b fix/issue-9-new; echo e >> f; git commit -qam c1; echo g >> f; save developer; cd "$P/l2" || exit 1; restore developer
assert_eq "fix/issue-9-new c1 f" "$(where) $(git log -1 --format=%s) $(git diff --name-only)" "a branch that was never pushed comes back with its commit"
new docs; git worktree add -q "$P/d" "$BR" 2>/dev/null; cd "$P/d" || exit 1; echo doc >> README.md; echo n > NEW.md; git add README.md; git commit -qm 'docs: not pushed'
save docs
assert_eq "0 $BR $(git rev-parse "origin/$BR") " "$RC $(where) $(git rev-parse HEAD) $(git status --porcelain)" "docs: its worktree stays on the branch, clean, at the PR head"
restore docs
assert_eq "$(git rev-parse "origin/$BR") NEW.md README.md " "$(git rev-parse HEAD) $(git diff --name-only | sort | tr '\n' ' ')" "docs: an unpushed commit comes back as an uncommitted change, so the push is not skipped"
git diff --cached --quiet; assert_eq "0" "$?" "docs: the index is clean, as commit-docs needs"

# ── What cannot be put back stays under its ref ──────────────────────────────
# kept <why> <label>: the restore changes nothing and the ref stays.
kept() {
  local before; before="$(where) $(git rev-parse HEAD) $(git status --porcelain)"
  restore developer
  assert_eq "0 $before 1" "$RC $(where) $(git rev-parse HEAD) $(git status --porcelain) $(refs)" "$2: the checkout is untouched, the ref stays"
  assert_contains "$OUT" "talos:saved-work state=kept why=$1 ref=refs/talos/wip/9/developer commit=" "$2: the answer names the ref"
}
new moved; git checkout -q "$BR"; echo e >> f; save developer
git clone -q -b "$BR" "$P/o.git" "$P/c"; (cd "$P/c" || exit 1; echo o > other; git add other; git commit -qm other; git push -q)
cd "$P/l2" || exit 1; kept head-moved "the PR head moved"
new dirty; git checkout -q "$BR"; echo e >> f; save developer; cd "$P/l2" || exit 1; echo mine >> README.md; kept checkout-dirty "the checkout has edits"
new held; git checkout -q "$BR"; echo e >> f; save developer; git -C "$P/m" checkout -q "$BR"; kept branch-held "another worktree holds the branch"
new ahead; git checkout -q "$BR"; echo e >> f; save developer; git -C "$P/m" checkout -q "$BR"; (cd "$P/m" || exit 1; echo l > l; git add l; git commit -qm local; git checkout -q main); kept branch-ahead "the local branch has a commit of its own"
new overwrite; git checkout -q "$BR"; echo n > new; save developer; echo mine > new; kept checkout-refused "an untracked file is in the way"
assert_eq "mine" "$(cat new)" "an untracked file is in the way: it is not overwritten"
new none; restore developer; assert_eq "0 talos:saved-work state=none" "$RC $OUT" "nothing saved: nothing is done"

for a in "save" "save x developer" "save 9 qa" "restore 9" "restore 9 developer extra"; do
  bash "$WT" $a >/dev/null 2>&1; assert_eq "2" "$?" "usage: $a"
done

finish
