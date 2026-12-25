#!/usr/bin/env bash
# test-agent-killed-checkpoint.sh -- a developer or docs stage that ends without
# a verdict saves its unfinished work to a local ref (#1682, #1687): never
# pushed, the checkout left clean. AC ids are #1687's. First pipeline-agent.sh
# alone (a killed agent), then `talos.sh run` with the real agent script on the
# claude stub (talos-run-sections.sh part 0). No real LLM, no network.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
export RUNNER_LOG="$SANDBOX/runner.log"

new_checkout() {  # <dir> <issue>: main and the issue branch, both on its own origin
  git init -q --bare "$1.origin.git"
  git init -q "$1"
  git -C "$1" config user.email test@talos
  git -C "$1" config user.name "talos test"
  git -C "$1" symbolic-ref HEAD refs/heads/main
  git -C "$1" remote add origin "$1.origin.git"
  printf '{}\n' > "$1/talos.pipeline.json"
  printf '.talos/\n' > "$1/.gitignore"
  printf 'one\n' > "$1/src.txt"
  git -C "$1" add .gitignore src.txt talos.pipeline.json
  git -C "$1" commit -q -m root
  git -C "$1" push -q origin main
  git -C "$1" checkout -q -b "fix/issue-$2-x"
  git -C "$1" push -q origin "fix/issue-$2-x"
}
# run_stage <issue> <role> <hook> [<exit>]: the stub edits a tracked file, then <hook>.
run_stage() {
  env -u PIPELINE_CONFIG STUB_CLAUDE_HOOK="printf 'edited\n' >> '$PWD/src.txt'; $3" STUB_CLAUDE_EXIT="${4:-0}" \
    TALOS_ISSUE="$1" bash "$AGENT" "$2" "the task" >/dev/null 2>"$ERR"
  RC=$?
}
dirty() { git status --porcelain --untracked-files=no; }

# ── AC10: developer and docs alone, killed by SIGTERM: saved, not pushed ─────
n=11
for role in developer docs; do
  n=$((n + 1))
  co="$SANDBOX/kill-$role"
  new_checkout "$co" "$n"
  cd "$co" || exit 1
  before="$(git rev-parse HEAD)"
  run_stage "$n" "$role" 'kill -TERM $$'
  assert_eq "143" "$RC" "AC10 $role: the stage exits with the runner's failure code"
  assert_contains "$(cat "$ERR")" "talos:killed saved role=$role rc=143 ref=refs/talos/wip/$n/$role " "AC10 $role: one line names the ref"
  assert_eq "edited" "$(git show "refs/talos/wip/$n/$role:src.txt" | tail -n 1)" "AC10 $role: the edit is under the ref"
  assert_eq "" "$(dirty)" "AC10 $role: the checkout is clean"
  assert_eq "$before" "$(git -C "$co.origin.git" rev-parse "refs/heads/fix/issue-$n-x")" "AC10 $role: the remote branch head is unchanged"
done

# ── AC10: another role, or a plain failure without a run, saves nothing ──────
for _case in "20:qa:143:kill -TERM \$\$:0" "30:developer:1::1"; do
  IFS=: read -r n role want hook code <<<"$_case"
  co="$SANDBOX/keep-$n"
  new_checkout "$co" "$n"
  cd "$co" || exit 1
  run_stage "$n" "$role" "${hook:-:}" "$code"
  assert_eq "$want" "$RC" "AC10 $role rc=$want: the runner's exit code"
  assert_eq "" "$(git for-each-ref refs/talos)" "AC10 $role rc=$want: nothing is saved"
  assert_contains "$(dirty)" "src.txt" "AC10 $role rc=$want: the change stays uncommitted"
done

# ── AC10: a save that refuses says so, the files stay ────────────────────────
co="$SANDBOX/nobase"
new_checkout "$co" 40
cd "$co" || exit 1
git update-ref -d refs/remotes/origin/main
run_stage 40 developer 'kill -TERM $$'
assert_eq "143" "$RC" "AC10 refused save: the exit code is unchanged"
assert_contains "$(cat "$ERR")" "talos:killed save-skipped role=developer" "AC10 refused save: the skipped line is printed"
assert_contains "$(dirty)" "src.txt" "AC10 refused save: the change stays"

# ── AC10: outside a run, the next developer gets the saved work back ─────────
co="$SANDBOX/back"
new_checkout "$co" 50
cd "$co" || exit 1
run_stage 50 developer 'kill -TERM $$'
: > "$RUNNER_LOG"
env -u PIPELINE_CONFIG STUB_CLAUDE_HOOK="cp '$co/src.txt' '$SANDBOX/seen'" TALOS_ISSUE=50 \
  bash "$AGENT" developer "the task" >/dev/null 2>"$ERR"
assert_eq "edited" "$(tail -n 1 "$SANDBOX/seen")" "AC10 the next stage starts with the edit" "$(cat "$ERR")"
assert_eq "fix/issue-50-x" "$(git symbolic-ref -q --short HEAD)" "AC10 and on the issue branch"
assert_contains "$(cat "$RUNNER_LOG")" "is back in this checkout" "AC10 and its prompt says so"

# ── AC10: restored work is marked while it is in the checkout ────────────────
# A failover checkpoint never commits or pushes it, in the dispatch that restored
# it or a later one (TALOS_RUN_SAVES=1: a run's environment retry).
printf '{"agents": {"fallback": ["pi"]}}\n' > "$SANDBOX/fallback.json"
for saves in "" 1; do
  co="$SANDBOX/mark$saves"
  new_checkout "$co" 55
  cd "$co" || exit 1
  run_stage 55 developer 'kill -TERM $$'
  before="$(git rev-parse HEAD)"
  [ -z "$saves" ] || bash "$TALOS_ROOT/scripts/pipeline-worktree.sh" restore 55 developer >/dev/null 2>&1
  env PIPELINE_CONFIG="$SANDBOX/fallback.json" STUB_CLAUDE_EXIT=75 STUB_PI_EXIT=75 TALOS_RUN_SAVES="$saves" \
    TALOS_ISSUE=55 bash "$AGENT" developer "the task" >/dev/null 2>"$ERR"
  assert_eq "$before $before M src.txt" "$(git -C "$co.origin.git" rev-parse refs/heads/fix/issue-55-x) $(git rev-parse HEAD) $(dirty | tr -s ' ' | sed 's/^ //')" \
    "AC10 restored work (run=${saves:-no}) is neither committed nor pushed by a failover" "$(cat "$ERR")"
done

# ── AC10: a checkout the save does not cover keeps a checkpoint, not pushed ──
for saves in "" 1; do
  co="$SANDBOX/nested$saves"
  new_checkout "$co" 60
  cd "$co" || exit 1
  git init -q vendor
  before="$(git rev-parse HEAD)"
  TALOS_RUN_SAVES="$saves" run_stage 60 developer 'kill -TERM $$'
  assert_eq "" "$(dirty)" "AC10 nested repository (run=${saves:-no}): the checkout is clean" "$(cat "$ERR")"
  assert_eq "1 $before" "$(git rev-list --count "$before..HEAD") $(git -C "$co.origin.git" rev-parse refs/heads/fix/issue-60-x)" \
    "AC10 nested repository (run=${saves:-no}): one local commit, the remote head unchanged"
done

# #1692: not while a child of the killed agent is still writing here.
co="$SANDBOX/nested-writer"
new_checkout "$co" 61
cd "$co" || exit 1
git init -q vendor
before="$(git rev-parse HEAD)"
run_stage 61 developer "sleep 300 >/dev/null 2>&1 & echo \$! > '$SANDBOX/left.pid'; kill -TERM \$\$"
kill -0 "$(cat "$SANDBOX/left.pid")" 2>/dev/null
assert_eq "0" "$?" "fixture: the killed agent's child is alive"
assert_eq "143 $before" "$RC $(git rev-parse HEAD)" "a live writer: the exit code is kept and no checkpoint is committed" "$(cat "$ERR")"
assert_contains "$(cat "$ERR")" "talos:killed checkpoint-skipped role=developer why=stage-writing" "a live writer: the skip says why"
assert_contains "$(dirty)" "src.txt" "a live writer: the change stays"
kill -KILL "$(cat "$SANDBOX/left.pid")" 2>/dev/null

# ── AC13: docs is not stamped while its change is not in the PR head ──────────
co="$SANDBOX/stamp"
new_checkout "$co" 70
cd "$co" || exit 1
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$SANDBOX/stamp.json"
stamp() {  # post-approval docs, at the head origin has
  : > "$GH_LOG"
  STUB_PR_HEAD_REF_NAME=fix/issue-70-x STUB_PR_HEAD_SHA="$(git -C "$co.origin.git" rev-parse fix/issue-70-x)" \
    PIPELINE_CONFIG="$SANDBOX/stamp.json" bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" post-approval 9 docs 2>&1
}
printf 'a\n' > README.md; git add README.md; git commit -qm 'docs: a'; git push -q origin HEAD
printf 'b\n' > README.md
assert_contains "$(stamp)" "docs refused" "AC13 an uncommitted documentation edit: no stamp"
git commit -qam 'docs: b'
assert_contains "$(stamp)" "docs refused" "AC13 a commit origin does not have: no stamp"
assert_not_contains "$(cat "$GH_LOG")" "comments payload=" "AC13 no marker is posted, so the next run dispatches docs"
git push -q origin HEAD
assert_not_contains "$(stamp)" "docs refused" "AC13 pushed: the stamp goes through"
assert_contains "$(cat "$GH_LOG")" "comments payload=" "AC13 and its marker is posted"
# A page never committed, and an edit outside *.md and docs/.
mkdir -p docs; printf 'page\n' > docs/new-page.md
assert_contains "$(stamp)" "docs refused" "AC13 a new page that was never committed: no stamp"
assert_not_contains "$(TALOS_DOCS_SKIP=1 stamp)" "docs refused" "AC13 the gate's skip stamp answers for no stage's untracked files"
bash -c '. "$1/scripts/pipeline-paths.sh" && _talos_write_baseline 70' _ "$TALOS_ROOT"
assert_not_contains "$(stamp)" "docs refused" "AC13 a file that predates the stage does not count"
printf 'edited\n' >> src.txt
assert_contains "$(stamp)" "docs refused" "AC13 any uncommitted tracked change in the docs checkout: no stamp"
git checkout -q src.txt; rm -r docs
# Only what changed since the docs stage started counts, by content.
baseline() { bash -c '. "$1/scripts/pipeline-paths.sh" && _talos_write_baseline "$2"' _ "$TALOS_ROOT" "$1"; }
printf 'built\n' >> src.txt; printf 'old\n' > notes.md
baseline 70
printf 'c\n' > README.md; git commit -qm 'docs: c' README.md; git push -q origin HEAD
assert_not_contains "$(stamp)" "docs refused" "AC13 files a test run changed before the stage do not count"
printf 'more\n' >> notes.md
assert_contains "$(stamp)" "notes.md" "AC13 an untracked page the stage edited is refused and named"
printf 'old\n' > notes.md; printf 'again\n' >> src.txt
assert_contains "$(stamp)" "src.txt" "AC13 a file the stage changed again is refused and named"
git checkout -q src.txt; rm notes.md
mkdir -p "$SANDBOX/norepo"; cd "$SANDBOX/norepo" || exit 1
assert_contains "$(GIT_CEILING_DIRECTORIES="$SANDBOX" stamp)" "docs refused" "AC13 a checkout git cannot read: no stamp"

# ── AC13: an interrupted docs stage's restored edit still counts ─────────────
co="$SANDBOX/redocs"
new_checkout "$co" 70
cd "$co" || exit 1
printf 'a\n' > README.md; git add README.md; git commit -qm 'docs: a'; git push -q origin HEAD
printf 'built\n' >> src.txt
env -u PIPELINE_CONFIG STUB_CLAUDE_HOOK="printf 'docs\n' >> '$co/README.md'; kill -TERM \$\$" TALOS_ISSUE=70 \
  bash "$AGENT" docs "the task" >/dev/null 2>"$ERR"
bash "$TALOS_ROOT/scripts/pipeline-worktree.sh" restore 70 docs >/dev/null 2>"$ERR"
assert_contains "$(stamp)" "README.md" "AC13 restored and not pushed: no stamp" "$(cat "$ERR")"
git commit -qm 'docs: restored' README.md; git push -q origin HEAD
assert_eq "M src.txt" "$(dirty | sed 's/^ *//')" "AC13 the file from before the stage is still changed"
assert_not_contains "$(stamp)" "docs refused" "AC13 and once pushed the stamp is accepted"

# ── AC10: a guarded config change does not come back in a commit either ───────
wt() { env -u PIPELINE_CONFIG bash "$TALOS_ROOT/scripts/pipeline-worktree.sh" "$@"; }
for merge in "" merge; do
  co="$SANDBOX/committed$merge"
  new_checkout "$co" 72
  cd "$co" || exit 1
  start="$(git rev-parse HEAD)"
  if [ -n "$merge" ]; then
    git checkout -q main; printf 'base\n' > src.txt; git commit -qam base; git push -q origin main
    git checkout -q fix/issue-72-x
  fi
  printf '{"x": 1}\n' > talos.pipeline.json; printf 'mine\n' > src.txt; git commit -qam 'stage config'
  [ -z "$merge" ] || git merge -q origin/main >/dev/null 2>&1
  wt save 72 developer >/dev/null 2>"$ERR"
  out="$(wt restore 72 developer 2>"$ERR")"
  kept="$(sed -n 's/.*state=held .* ref=\([^ ]*\).*/\1/p' <<<"$out")"
  from="$(sed -n 's/.*state=held .* base=\([0-9a-f]*\).*/\1/p' <<<"$out")"
  assert_eq "$start " "$from $(git diff "$start" HEAD -- talos.pipeline.json)$(dirty | grep talos)" \
    "AC10 ${merge:-no merge}: neither HEAD nor the checkout carries the change" "$out $(cat "$ERR")"
  assert_contains "$(git diff "${from:-HEAD}" "${kept:-HEAD}" -- talos.pipeline.json)" '"x": 1' \
    "AC10 ${merge:-no merge}: the printed base and ref show it"
done

# A newer base version the stage had merged is kept: going back to the version
# before the merge would make the PR undo the base branch's change.
for merge in done open; do
  co="$SANDBOX/newbase-$merge"
  new_checkout "$co" 74
  cd "$co" || exit 1
  git checkout -q main; printf '{"base": 1}\n' > talos.pipeline.json; git commit -qam 'base config'; git push -q origin main
  git checkout -q fix/issue-74-x
  if [ "$merge" = done ]; then git merge -q --no-edit --no-ff main; else git merge -q --no-commit --no-ff main; fi
  printf '{"x": 1}\n' > talos.pipeline.json; printf 'mine\n' > src.txt
  [ "$merge" = open ] || git commit -qam 'stage config'
  wt save 74 developer >/dev/null 2>"$ERR"
  out="$(wt restore 74 developer 2>"$ERR")"
  [ "$merge" = done ] || git commit -q --no-edit
  assert_eq '{"base": 1}|{"base": 1}|' \
    "$(git show HEAD:talos.pipeline.json)|$(cat talos.pipeline.json)|$(git diff origin/main...HEAD -- talos.pipeline.json)" \
    "AC10 merge $merge: the base branch's newer config stays" "$out $(cat "$ERR")"
  from="$(sed -n 's/.*state=held .* base=\([0-9a-f]*\).*/\1/p' <<<"$out")"
  assert_eq "$(git rev-parse origin/main)" "$from" "AC10 merge $merge: the printed base is that version"
done

# ── AC10: a guarded config file reached through a link is held too ───────────
co="$SANDBOX/linked"
new_checkout "$co" 73
cd "$co" || exit 1
git checkout -q main
printf '{}\n' > real.json; printf '{}\n' > personal.json
rm talos.pipeline.json; ln -s real.json talos.pipeline.json
git add real.json personal.json talos.pipeline.json; git commit -qm links; git push -q origin main
git checkout -q -B fix/issue-73-x; git push -qf origin fix/issue-73-x
mkdir -p "$co.home"; ln -s "$co/personal.json" "$co.home/talos.pipeline.json"
printf '{"a": 1}\n' > real.json; printf '{"b": 1}\n' > personal.json; printf 'work\n' >> src.txt
TALOS_HOME="$co.home" wt save 73 developer >/dev/null 2>"$ERR"
out="$(TALOS_HOME="$co.home" wt restore 73 developer 2>"$ERR")"
assert_contains "$out" "path=real.json " "AC10 the repo config's link target is named" "$(cat "$ERR")"
assert_contains "$out" "path=personal.json " "AC10 the personal config's target in the checkout is named"
assert_eq "M src.txt" "$(dirty | sed 's/^ *//')" "AC10 both targets are as before, the rest is back"
cd "$co" || exit 1

# ── the run fixture ──────────────────────────────────────────────────────────
cd "$SANDBOX" || exit 1
cp "$TALOS_ROOT/scripts/pipeline-agent.sh" "$GS/pipeline-agent.sh"
cp -R "$TALOS_ROOT/agents" "$SANDBOX/agents"   # the role profiles it reads
# What may be saved is the PR gate's rule: the real script answers it.
{ printf '%s\n' '#!/usr/bin/env bash' "[ \"\$1\" != forbidden-files-judge ] || exec bash '$TALOS_ROOT/scripts/pipeline-vcs.sh' \"\$@\""; cat "$GS/pipeline-vcs.sh"; } > "$SANDBOX/vcs-stub"
mv "$SANDBOX/vcs-stub" "$GS/pipeline-vcs.sh"
mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_wrapHs4qLm8Vt2Rc'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    echo "$*" >> "$d/journal"
    cat "$d/next.line"
    exit 0 ;;
  gate)
    printf '%s\0%s\0' '' 'pipeline:ready' >&9 || exit 1
    printf 'verdict=merge\nci_runs=1\n'; exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_wrapHs4qLm8Vt2Rc
printf '%s\n' '#!/usr/bin/env bash' 'echo "criteria $*" >> "${STUB_DIR:?}/journal"' > "$GS/pipeline-criteria.sh"

ORIGIN="$HOME/origin-1687.git"
git init -q --bare "$ORIGIN"
git remote set-url origin "$ORIGIN"
printf '/*\n' >> .git/info/exclude
printf 'one\n' > work.txt
# Landing removes worktrees only after the base has fast-forwarded successfully.
git add -f work.txt && git commit -qm init && git branch -qM main && git push -qu origin main
BR=fix/issue-9-x
REF=refs/talos/wip/9

fx() {  # <next line> [<extra config members>]
  git worktree prune; git for-each-ref --format='delete %(refname)' refs/talos | git update-ref --stdin
  git checkout -qf main
  git branch -qD "$BR" 2>/dev/null; git push -q origin ":$BR" 2>/dev/null
  rm -rf "${SANDBOX:?}/.git/talos" "${SANDBOX:?}/.talos"
  reset_stubs; LEASE_RESET
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "pm": false, "docs": true, "docs_mode": "always"}, "pr": {"draft": false}, "run": {"lanes_dir": "'"$SANDBOX"'/no-lanes"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}'"${2:-}"'}'
  printf '%s\n' "$1" > "$STUB_DIR/next.line"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
}


# ── AC10: however the developer's agent ends, the run saves its edit ─────────
WORK="git checkout -q -b $BR && printf 'pushed\n' >> work.txt && git commit -qam pushed && git push -q origin $BR; printf 'edit\n' >> work.txt"
for _case in \
  "exit 1|1|:|" \
  "a stage timeout|0|sleep 30|, \"agents\": {\"stage_timeout_s\": 60}" \
  "a signal to the agent|0|kill -TERM \$\$|" \
  "config-mutated|0|printf ' ' >> '$SANDBOX/talos.pipeline.json'|"; do
  IFS='|' read -r name code hook extra <<<"$_case"
  fx 'action=dispatch stage=developer issue=9' "$extra"
  # The timeout's floor is 60 s: the divisor (a test seam) makes it 3.
  STUB_CLAUDE_HOOK="$WORK; $hook" STUB_CLAUDE_EXIT="$code" TALOS_STAGE_TIMEOUT_DIVISOR=20 rn --issue 9 --max-iterations 1
  assert_eq "1" "$RC" "AC10 $name: the run stops as before" "$OUT $(cat "$ERR")"
  assert_eq "edit" "$(git show "$REF/developer:work.txt" 2>/dev/null | tail -n 1)" "AC10 $name: the edit is under the ref"
  assert_eq "9 saved to a local ref|edit" "$(handoff_wip)|$(git show "$REF/developer:work.txt" 2>/dev/null | tail -n 1)" "AC10 $name: the status record says saved, and the ref has it" "$(handoff_ended)"
  assert_contains "$(handoff_ended | grep 'Last seen')" "developer" "AC10 $name: the status record names the stage"
  assert_eq "" "$(dirty)" "AC10 $name: the checkout is clean"
  assert_eq "pushed" "$(git -C "$ORIGIN" log -1 --format=%s "$BR")" "AC10 $name: the remote branch head is unchanged"
done

# ── AC13: the run stops on a docs commit that never reached origin ───────────
docs_run() {  # <the docs stage's commands after its commit>
  rm -rf "${SANDBOX:?}/.talos"   # the last run's docs worktree; fx prunes it
  fx 'action=dispatch stage=docs pr=12 issue=9'
  git branch -q "$BR" main && git push -q origin "$BR" && git branch -qD "$BR"
  printf '%s\n' "$BR" > "$STUB_DIR/pr-head-ref.12"
  printf 'README.md\n' > "$STUB_DIR/pr-files.12"
  STUB_CLAUDE_HOOK="printf 'docs\n' >> work.txt; git commit -qam 'docs: x'$1" rn --issue 9 --max-iterations 1
}
docs_run ""
assert_contains "$OUT" "stop reason=docs-work-unpushed issue=9 pr=12 " "AC13 the run stops docs-work-unpushed" "$(cat "$ERR")"
assert_not_contains "$(journal)" "hooks post_stage docs" "AC13 docs is not recorded done"
assert_eq "docs" "$(git show "$REF/docs:work.txt" 2>/dev/null | tail -n 1)" "AC13 the commit is kept under the ref for the next run"
# A push that moves no tracking ref (a single-branch clone) is still a push.
docs_run "; git push -q '$ORIGIN' HEAD:$BR"
assert_not_contains "$OUT" "docs-work-unpushed" "AC13 a pushed commit with a stale tracking ref passes" "$(cat "$ERR")"
# A new page beside the pushed commit is docs work that is not in the PR head.
cp .git/info/exclude .git/info/exclude.saved
printf '!/new-page.md\n' >> .git/info/exclude   # the fixture ignores every new file
docs_run "; git push -q '$ORIGIN' HEAD:$BR; printf 'page\n' > new-page.md"
assert_contains "$OUT" "stop reason=docs-work-unpushed " "AC13 a page never committed stops the run" "$(cat "$ERR")"
assert_eq "page" "$(git show "$REF/docs:new-page.md" 2>/dev/null)" "AC13 and the page is under the ref"
mv .git/info/exclude.saved .git/info/exclude
# Restored work a later stage finished with a verdict is no longer marked: a
# stale mark would keep that checkout's later records from taking any new file.
docs_run "; exit 1"
STUB_CLAUDE_HOOK="git commit -qam 'docs: restored' && git push -q origin HEAD:$BR" rn --issue 9 --max-iterations 1
assert_eq "docs: restored" "$(git -C "$ORIGIN" log -1 --format=%s "$BR")" "AC13 the next docs stage gets the work back and pushes it" "$(cat "$ERR")"
assert_eq "" "$(find "$SANDBOX/.git" -name talos-restored)" "AC13 a stage that ended in a verdict leaves no restored mark"

# ── AC11: a person's edits outlive the merge of their issue ──────────────────
rm -rf "${SANDBOX:?}/.talos"   # the last docs run's worktree holds the branch
fx 'action=dispatch stage=reviewer pr=12 issue=9'
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
git checkout -q -b "$BR"
printf 'by hand\n' >> work.txt; printf 'notes\n' > notes.txt
cp .git/info/exclude .git/info/exclude.saved
printf '!/notes.txt\n' >> .git/info/exclude
rn --issue 9 --max-iterations 1
assert_eq "by hand" "$(git show "$REF/developer:work.txt" 2>/dev/null | tail -n 1)" "AC11 a run that needs only reviews saves the hand edits" "$(cat "$ERR")"
printf 'action=merge pr=12 issue=9\n' > "$STUB_DIR/next.line"
git rev-parse main > "$STUB_DIR/pr-merge-commit.12"
printf 'bot' > "$STUB_DIR/current-user"   # post-merge needs one trusted author
printf 'closes' > "$STUB_DIR/pr-closes-issue.12"
printf '{"comments":[]}' > "$STUB_DIR/read-comments.9"
rn --issue 9 --max-iterations 1
_kept="$(git for-each-ref --format='%(refname)' refs/talos/kept/9)"
assert_contains "$(cat "$ERR")" "saved_work=kept why=unrestored ref=$_kept " "AC11 the merge names the ref it keeps" "$OUT $(cat "$ERR")"
assert_contains "$(cat "$ERR")" "restore=git checkout -b talos-kept-9-" "AC11 and the command that brings the work back"
assert_eq "by hand notes" "$(git show "$_kept:work.txt" 2>/dev/null | tail -n 1) $(git show "$_kept:notes.txt" 2>/dev/null)" \
  "AC11 the edit and the untracked file are recoverable after the merge"
mv .git/info/exclude.saved .git/info/exclude

# ── AC10: a changed config is never put back by itself ───────────────────────
fx 'action=dispatch stage=developer issue=9'
git add -f talos.pipeline.json && git commit -qm config && git push -q origin main
committed="$(cat talos.pipeline.json)"
STUB_CLAUDE_HOOK="$WORK; printf ' ' >> '$SANDBOX/talos.pipeline.json'" rn --issue 9 --max-iterations 1
_stop="$(grep '^stop reason=config-mutated ' <<<"$OUT")"
_kept="$(sed -n 's/.* ref=\(refs\/talos\/kept\/9\/developer-[0-9a-f]*\)$/\1/p' <<<"$_stop")"
assert_contains "$_stop" "file=$SANDBOX/talos.pipeline.json ref=refs/talos/kept/9/developer-" "AC10 the stop names the file and the ref" "$OUT $(cat "$ERR")"
STUB_CLAUDE_HOOK="cp '$SANDBOX/talos.pipeline.json' '$SANDBOX/.git/seen-config'; cp work.txt '$SANDBOX/.git/seen-work'" rn --issue 9 --max-iterations 1
assert_eq "$committed|edit" "$(cat .git/seen-config)|$(tail -n 1 .git/seen-work)" "AC10 the second run gets the work back, not the changed config" "$(cat "$ERR")"
assert_eq "$committed " "$(git show "$_kept:talos.pipeline.json" 2>/dev/null)" "AC10 the changed config stays in the kept ref"

finish
