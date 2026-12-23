#!/usr/bin/env bash
# test-run-fix-round-worktree-1220.sh -- a developer fix round whose PR branch is
# checked out in another worktree (#1220). AC ids are the spec's:
#   AC1-AC6  `pipeline-worktree.sh free-pr-branch <issue> <pr> [--leased]`: free,
#            freed, held (dirty, unpushed, lane-home, main-worktree, leased) and a
#            holder record whose directory is gone
#   AC7-AC10 `talos.sh run`: a clean stale holder is freed and the developer
#            pushes from the driver's checkout; a dirty or leased holder stops
#            `worktree-unavailable role=developer` before the gate; an unreadable
#            head branch is a warning and the round goes on
# A real bare origin and a real pipeline-worktree.sh; the provider, the agent and
# the collect are the journaling stubs of tests/talos-run-sections.sh (sourced
# with TALOS_RUN_EMBED=1, as tests/test-gate-fix-round.sh does). No GitHub call,
# no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=1220 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

# Physical paths: git prints them resolved, and on macOS $TMPDIR is a symlink.
PSB="$(cd "$SANDBOX" && pwd -P)"
ORIGIN="$PSB/origin.git"
DRV="$PSB/driver"
BR="fix/issue-9-held"
HOLDER="$PSB/lane-4/.talos/worktrees/fix-issue-9"
LANE2="$PSB/lane-2"

git init -q --bare "$ORIGIN"
git clone -q "$ORIGIN" "$PSB/seed" 2>/dev/null
(
  cd "$PSB/seed" || exit 1
  git config user.email t@talos.invalid; git config user.name t
  git checkout -q -b main
  printf 'hello\n' > README.md; git add README.md; git commit -q -m init
  git push -q origin main
  git checkout -q -b "$BR"
  printf 'one\n' > feature.txt; git add feature.txt; git commit -q -m feature
  git push -q origin "$BR"
)
git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main
git clone -q "$ORIGIN" "$DRV" 2>/dev/null
git -C "$DRV" config user.email t@talos.invalid
git -C "$DRV" config user.name t

# origin_push: a new commit on origin's PR branch (another machine's push).
origin_push() {
  ( cd "$PSB/seed" && printf 'more %s\n' "$RANDOM" >> feature.txt && git commit -q -am more && git push -q origin "$BR" )
}
origin_tip() { git -C "$ORIGIN" rev-parse "refs/heads/$BR"; }
# unhold: no worktree but the driver's, the driver on main, no local PR branch.
unhold() {
  local _p
  for _p in $(git -C "$DRV" worktree list --porcelain | sed -n 's/^worktree //p' | tail -n +2); do
    git -C "$DRV" worktree remove --force "$_p" 2>/dev/null
  done
  rm -rf "${PSB:?}/lane-4" "${PSB:?}/lane-2"
  git -C "$DRV" worktree prune
  git -C "$DRV" checkout -q main 2>/dev/null
  git -C "$DRV" branch -q -D "$BR" 2>/dev/null
  git -C "$DRV" fetch -q origin
  rm -f "$DRV/.git/talos/runs/"*.pid 2>/dev/null
}
# hold: a worktree of another lane holds the PR branch, clean and pushed.
hold() {
  unhold
  mkdir -p "${HOLDER%/*}"
  git -C "$DRV" worktree add -q --track -b "$BR" "$HOLDER" "origin/$BR" 2>/dev/null
}
listed() { git -C "$DRV" worktree list --porcelain | grep -c "^worktree $1\$"; }
# verb [--in <dir>] [args...]: free-pr-branch 9 12 from <dir> (default the driver).
verb() {
  local _in="$DRV"
  if [ "${1:-}" = --in ]; then _in="$2"; shift 2; fi
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  printf '%s\n' "$BR" > "$STUB_DIR/pr-head-ref.12"
  VOUT="$(cd "$_in" && bash "$GS/pipeline-worktree.sh" free-pr-branch 9 12 "$@" 2>"$ERR")"; VRC=$?
}
held() {  # held <id> <why> <label>: exit 3, the one line, the holder untouched
  assert_eq "3" "$VRC" "$1 $3: exit 3" "$VOUT $(cat "$ERR")"
  assert_eq "talos:pr-branch state=held why=$2 path=$HOLDER" "$VOUT" "$1 $3: the one held line names why and the path"
  assert_eq "1" "$(listed "$HOLDER")" "$1 $3: the holder is still a worktree"
  assert_eq "$BR" "$(git -C "$HOLDER" symbolic-ref -q --short HEAD 2>/dev/null)" "$1 $3: the holder still holds the branch"
}

# ── AC1: free ────────────────────────────────────────────────────────────────
unhold
BEFORE="$(git -C "$DRV" worktree list --porcelain)"
verb
assert_eq "0" "$VRC" "AC1 no holder: exit 0" "$VOUT $(cat "$ERR")"
assert_eq "talos:pr-branch state=free" "$VOUT" "AC1 no holder: state=free"
assert_eq "$BEFORE" "$(git -C "$DRV" worktree list --porcelain)" "AC1 no holder: no worktree changed"
git -C "$DRV" checkout -q "$BR"
BEFORE="$(git -C "$DRV" worktree list --porcelain)"
verb
assert_eq "0" "$VRC" "AC1 the current checkout holds it: exit 0" "$VOUT $(cat "$ERR")"
assert_eq "talos:pr-branch state=free" "$VOUT" "AC1 the current checkout holds it: state=free"
assert_eq "$BEFORE" "$(git -C "$DRV" worktree list --porcelain)" "AC1 the current checkout holds it: no worktree changed"
assert_eq "$BR" "$(git -C "$DRV" symbolic-ref -q --short HEAD)" "AC1 the current checkout stays on the branch"

# A separate Git directory is not another checkout holding our branch.
SEP="$PSB/separate"
git init -q --separate-git-dir="$PSB/metadata" "$SEP" || exit 1
git -C "$SEP" fetch -q "$ORIGIN" "refs/heads/$BR" || exit 1
git -C "$SEP" checkout -q -b "$BR" FETCH_HEAD || exit 1
verb --in "$SEP"
assert_eq "0:talos:pr-branch state=free" "$VRC:$VOUT" "AC1 separate git dir: the driver already owns its PR branch"
assert_eq "$BR" "$(git -C "$SEP" symbolic-ref -q --short HEAD)" "AC1 separate git dir: keep the checkout attached"

# ── AC2: a clean, pushed holder is freed ─────────────────────────────────────
hold
origin_push
verb
assert_eq "0" "$VRC" "AC2 a clean, pushed holder: exit 0" "$VOUT $(cat "$ERR")"
assert_eq "talos:pr-branch state=freed path=$HOLDER" "$VOUT" "AC2 the one freed line names the path"
assert_eq "0" "$(listed "$HOLDER")" "AC2 the holder is no longer a worktree"
assert_file_absent "$HOLDER" "AC2 the holder's directory is gone"
assert_eq "" "$(git -C "$DRV" branch --list "$BR")" "AC2 its local branch is deleted"
git -C "$DRV" checkout -q "$BR" 2>"$ERR"
assert_eq "0" "$?" "AC2 git checkout of the branch then succeeds in the current checkout" "$(cat "$ERR")"
assert_eq "$(origin_tip)" "$(git -C "$DRV" rev-parse HEAD)" "AC2 ...at origin's tip"

# ── AC3: a dirty holder ──────────────────────────────────────────────────────
hold
printf 'scratch\n' > "$HOLDER/notes.txt"
verb
held AC3 dirty "an untracked file"
assert_eq "scratch" "$(cat "$HOLDER/notes.txt" 2>/dev/null)" "AC3 an untracked file: the file is untouched"
hold
printf 'edited\n' > "$HOLDER/feature.txt"
verb
held AC3 dirty "a modified file"
assert_eq "edited" "$(cat "$HOLDER/feature.txt" 2>/dev/null)" "AC3 a modified file: the edit is untouched"

# A clean holder with a dirty worktree nested under it (the issue's layout:
# .talos/worktrees/lane-4/.talos/worktrees/fix-1563). Talos's own exclude
# hides the nested worktree from the holder's `git status`; removing the holder
# would delete its uncommitted work, so the holder is held, why=nested.
hold
grep -qxF '/.talos/worktrees/' "$DRV/.git/info/exclude" 2>/dev/null \
  || printf '/.talos/worktrees/\n' >> "$DRV/.git/info/exclude"
NESTED="$HOLDER/.talos/worktrees/fix-7"
mkdir -p "${NESTED%/*}"
git -C "$DRV" worktree add -q -b fix/issue-7-nested "$NESTED" origin/main 2>/dev/null
printf 'unsaved\n' > "$NESTED/work.txt"
verb
held AC3 nested "a clean holder with a dirty nested worktree"
assert_eq "unsaved" "$(cat "$NESTED/work.txt" 2>/dev/null)" "AC3 a nested worktree: its uncommitted file is untouched"
assert_eq "1" "$(listed "$NESTED")" "AC3 a nested worktree: its record is kept"
git -C "$DRV" worktree remove --force "$NESTED" 2>/dev/null
git -C "$DRV" branch -q -D fix/issue-7-nested 2>/dev/null

# ── AC4: an unpushed holder ──────────────────────────────────────────────────
hold
( cd "$HOLDER" && printf 'local\n' > local.txt && git add local.txt && git commit -q -m local )
LOCAL="$(git -C "$HOLDER" rev-parse HEAD)"
verb
held AC4 unpushed "a local commit origin lacks"
assert_eq "$LOCAL" "$(git -C "$DRV" rev-parse "refs/heads/$BR")" "AC4 the local commit is kept"

# ── AC5: lane-home, main-worktree, leased ────────────────────────────────────
hold
: > "$HOLDER/.talos-lane-home"
verb
held AC5 lane-home "a lane home"
assert_file_exists "$HOLDER/.talos-lane-home" "AC5 the lane home marker is untouched"

hold
verb --leased
held AC5 leased "--leased"

# The holder is the checkout of a live `talos.sh run` (runs/<key>.pid, #1134).
hold
start_live_holder LIVE_PID
KEY="$(printf '%s' "$HOLDER" | python3 -I -c 'import hashlib,sys; print(hashlib.sha1(sys.stdin.buffer.read()).hexdigest()[:12])')"
mkdir -p "$DRV/.git/talos/runs"
printf '%s %s\n' "$LIVE_PID" "$LIVE_PID" > "$DRV/.git/talos/runs/$KEY.pid"
verb
held AC5 leased "the checkout of a live run"
stop_live_holder "$LIVE_PID"
verb
assert_eq "talos:pr-branch state=freed path=$HOLDER" "$VOUT" "AC5 a dead run's pid file is no lease"

# The main worktree holds the branch; the verb runs from a linked checkout.
unhold
git -C "$DRV" checkout -q "$BR"
git -C "$DRV" worktree add -q --detach "$LANE2" main 2>/dev/null
verb --in "$LANE2"
assert_eq "3" "$VRC" "AC5 the main worktree as holder: exit 3" "$VOUT $(cat "$ERR")"
assert_eq "talos:pr-branch state=held why=main-worktree path=$DRV" "$VOUT" "AC5 the main worktree as holder: why=main-worktree"
assert_eq "$BR" "$(git -C "$DRV" symbolic-ref -q --short HEAD)" "AC5 the main worktree stays on the branch"

# ── AC6: a holder record whose directory is gone ─────────────────────────────
hold
rm -rf "${PSB:?}/lane-4"
verb
assert_eq "0" "$VRC" "AC6 a holder record with no directory: exit 0" "$VOUT $(cat "$ERR")"
assert_eq "talos:pr-branch state=freed path=$HOLDER" "$VOUT" "AC6 the record is pruned: state=freed"
assert_eq "0" "$(listed "$HOLDER")" "AC6 the record is no longer listed"
git -C "$DRV" checkout -q "$BR" 2>"$ERR"
assert_eq "0" "$?" "AC6 the branch is free: git checkout succeeds" "$(cat "$ERR")"

# ── the run driver: a QA FAIL after the driver's CI wait answered red ────────
# The developer stub's hook does the round's real work in its own working
# directory: it checks the PR branch out, commits, pushes and moves the head.
cd "$DRV" || exit 1
qa_red() {
  reset_stubs
  rm -rf "${DRV:?}/.git/talos-lease.ledger" "${DRV:?}/.git/talos-lease.ledger.lock.d"
  draft_cfg '"qa_mode": "ci", "timeout_ms": 600000, "ci_wait_s": 900' ', "merge": {"required_checks": ["ci-complete"]}'
  draft_collect ready
  draft_ready
  git -C "$DRV" rev-parse "origin/$BR" > "$STUB_DIR/pr-head.12"
  printf '%s\n' "$BR" > "$STUB_DIR/pr-head-ref.12"
  printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:ready"}], "body": "- [ ] AC1 the suite is green (prose: fixture)", "state": "open"}' > "$STUB_DIR/view-issue.9"
  printf 1 > "$STUB_DIR/pr-checks-required.12.rc"
  printf 'pr-checks-required: failed: ci-complete\n' > "$STUB_DIR/pr-checks-required.12.err"
  printf 'FAIL: ci-complete is red\n' > "$STUB_DIR/message.qa"
  printf 'https://github.com/acme/widget/pull/12\nfixed the build\n' > "$STUB_DIR/message.developer"
  cat > "$STUB_DIR/hook.developer.1" <<TALOS_hookDv3Kq8Lz2Wm7
pwd -P > "\$d/developer.cwd"
{ git checkout -q "$BR" && printf 'fix\n' >> fix.txt && git add fix.txt && git commit -q -m fix \
  && git push -q origin "$BR" && git rev-parse HEAD > "\$d/pr-head.12"; } 2> "\$d/developer.git.err"
TALOS_hookDv3Kq8Lz2Wm7
}
run1() { TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 rn --max-iterations 1; }
devs() { journal | grep -c '^agent developer$'; }
stop_line() { printf '%s\n' "$OUT" | grep '^stop '; }

# ── AC7: a clean, pushed stale holder ────────────────────────────────────────
hold
qa_red
run1
assert_eq "1" "$(devs)" "AC7 the developer is dispatched" "$OUT $(cat "$ERR")"
assert_eq "0" "$(listed "$HOLDER")" "AC7 the stale worktree is gone"
assert_file_absent "$HOLDER" "AC7 ...and its directory"
assert_eq "$DRV" "$(cat "$STUB_DIR/developer.cwd" 2>/dev/null)" "AC7 the developer runs in the driver's checkout"
assert_eq "$BR" "$(git -C "$DRV" symbolic-ref -q --short HEAD)" "AC7 its hook checked the branch out there" "$(cat "$STUB_DIR/developer.git.err" 2>/dev/null)"
assert_eq "$(git -C "$DRV" rev-parse HEAD)" "$(origin_tip)" "AC7 ...and pushed its commit to origin"
assert_not_contains "$OUT" "worktree-unavailable" "AC7 the run does not end worktree-unavailable"
assert_not_contains "$OUT" "ci-still-red" "AC7 the pushed round is not ci-still-red"

# ── AC8: the same round with a dirty holder ──────────────────────────────────
hold
printf 'scratch\n' > "$HOLDER/notes.txt"
qa_red
run1
assert_eq "1" "$RC" "AC8 a dirty holder: exit 1" "$OUT $(cat "$ERR")"
assert_eq "stop reason=worktree-unavailable role=developer pr=12 why=dirty path=$HOLDER" "$(stop_line)" \
  "AC8 the one stop line is worktree-unavailable, naming why and the path"
assert_eq "0" "$(devs)" "AC8 no developer dispatch"
assert_not_contains "$(journal)" "record-attempt" "AC8 no record-attempt"
assert_not_contains "$OUT" "ci-still-red" "AC8 no ci-still-red line"
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC8 no pipeline:blocked label call"
assert_eq "1" "$(listed "$HOLDER")" "AC8 the dirty holder is still a worktree"
assert_eq "scratch" "$(cat "$HOLDER/notes.txt" 2>/dev/null)" "AC8 ...with its file"

# The merge-queue eject round (#931), red-CI-started too, with the same holder.
qa_red
merge_fixture "$ALL_APPROVALS" ', "base_branch": "main", "merge": {"queue": "talos", "required_checks": ["ci-complete"]}'
draft_ready
printf '%s\n' "$BR" > "$STUB_DIR/pr-head-ref.12"
printf 'owner' > "$STUB_DIR/current-user"
python3 -I -c '
import json
body = ("**Merge queue:** ejected\n\nqueue: ejected base=main head=%s\n"
        "Failing check: ci-complete (fail) on candidate talos/queue/main-1 at %s: https://ci.example/runs/1\n\n<!-- talos:queue -->") % ("a" * 40, "c" * 40)
print(json.dumps({"comments": [{"author": {"login": "owner"}, "body": body}]}))' > "$STUB_DIR/read-comments.12"
TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 rn --issue 9 --max-iterations 5
assert_eq "1" "$RC" "AC8 queue-ejected, a dirty holder: exit 1" "$OUT $(cat "$ERR")"
assert_eq "stop reason=worktree-unavailable role=developer pr=12 why=dirty path=$HOLDER" "$(stop_line)" \
  "AC8 queue-ejected: the one stop line is worktree-unavailable"
assert_eq "0" "$(devs)" "AC8 queue-ejected: no developer dispatch"
assert_not_contains "$(journal)" "record-attempt" "AC8 queue-ejected: no record-attempt"
assert_not_contains "$OUT" "ci-still-red" "AC8 queue-ejected: no ci-still-red line"
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC8 queue-ejected: no pipeline:blocked label call"

# ── AC9: issue 9's lease held by another live run ────────────────────────────
hold
qa_red
start_live_holder FOREIGN_PID
# Once QA's `done` freed the run's lease, another run takes it.
cat > "$STUB_DIR/hook.pr-head" <<TALOS_hookLs7Wn2Qp5Xk9
if grep -q 'post_stage qa' "\$d/journal"; then printf 'issue=9 held=11000 expires=16800 pid=$FOREIGN_PID\n' > "$DRV/.git/talos-lease.ledger"; fi
TALOS_hookLs7Wn2Qp5Xk9
run1
assert_contains "$(stop_line)" "stop reason=worktree-unavailable role=developer pr=12 why=leased path=$HOLDER" \
  "AC9 another live holder of the lease: why=leased" "$OUT $(cat "$ERR")"
assert_eq "0" "$(devs)" "AC9 no developer dispatch"
assert_eq "1" "$(listed "$HOLDER")" "AC9 the clean holder is untouched"
assert_eq "$BR" "$(git -C "$HOLDER" symbolic-ref -q --short HEAD 2>/dev/null)" "AC9 ...still on the branch"
stop_live_holder "$FOREIGN_PID"

# ── AC10: an unreadable head branch ──────────────────────────────────────────
unhold
qa_red
rm -f "$STUB_DIR/pr-head-ref.12"
printf 1 > "$STUB_DIR/pr-head-ref.12.rc"
run1
assert_contains "$(cat "$ERR")" "warn reason=pr-branch-unread pr=12" "AC10 pr-head-ref exit 1: one warn line on stderr" "$OUT"
assert_not_contains "$OUT" "pr-branch-unread" "AC10 the warning is not on stdout"
assert_eq "1" "$(devs)" "AC10 the developer is still dispatched"
assert_not_contains "$OUT" "worktree-unavailable" "AC10 no worktree-unavailable stop"

# ── AC11: no other worktree holds the branch ─────────────────────────────────
unhold
qa_red
run1
assert_eq "1" "$(devs)" "AC11 the developer is dispatched as on main" "$OUT $(cat "$ERR")"
assert_eq "$DRV" "$(cat "$STUB_DIR/developer.cwd" 2>/dev/null)" "AC11 ...in the driver's checkout"
assert_eq "$DRV" "$(git -C "$DRV" worktree list --porcelain | sed -n 's/^worktree //p')" \
  "AC11 no worktree is added or removed: the driver's checkout is the only one"
assert_not_contains "$OUT$(cat "$ERR")" "pr-branch" "AC11 no pr-branch line, stop or warning"

finish
