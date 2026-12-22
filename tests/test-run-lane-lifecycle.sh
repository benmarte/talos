#!/usr/bin/env bash
# test-run-lane-lifecycle.sh -- lanes are created on demand and removed when the
# run is done (#1309). `run --lane auto` first claims a free marked home (#1217);
# when none is free it creates one -- a `git worktree add --detach` at
# origin/<base_branch> under run.lanes_dir named <repo dir>-lane-<n>, carrying the
# empty markers .talos-lane-home and .talos-lane-auto -- capped by the new
# run.max_lanes (default 4): once that many dirs under run.lanes_dir carry
# .talos-lane-auto, --lane auto answers `stop action=wait reason=no-free-lane`
# (exit 0) and creates nothing. At the run's final exit -- normal end, a stop,
# SIGTERM or `run --stop`, never the image exec'd after a merge -- an auto lane
# that is clean and fully pushed is removed (directory gone, no `git worktree
# list` record, its fully-pushed local branches deleted); a dirty or unpushed one
# is kept with its markers and exactly one stderr line. A home without
# .talos-lane-auto is never removed; at final exit, on a clean fully-pushed
# branch, it is left detached at origin/<base_branch> so it can never hold a PR
# branch.
#   AC5 no free home and under the cap: --lane auto creates the detached worktree,
#       writes both markers, claims it, and the run works there
#   AC6 run.max_lanes (int, default 4) caps creation; at the cap --lane auto
#       answers no-free-lane and creates nothing; a non-integer or below-1 value
#       behaves as 4
#   AC7 a free hand-marked home is claimed before any auto lane is created
#   AC8 a clean, fully-pushed auto lane is removed at the final exit (normal end,
#       SIGTERM, `run --stop`), its fully-pushed branches with it
#   AC9 the exec after a merge keeps the lane; it is removed only at the final exit
#   AC10 a dirty or unpushed auto lane is kept with its markers and exactly one
#        `talos: lane kept why=... path=...` stderr line; a later --lane auto
#        claims it again once it is free
#   AC11 a home without .talos-lane-auto is never removed; on a clean
#        fully-pushed branch it is left detached at origin/<base_branch>, and
#        free-pr-branch then answers state=free for the branch it held
# The fixture is talos-run-sections.sh's part 0 (stubbed providers); `next` is a
# wrapper over the real script that journals the lane it ran in, captures the
# lane's shape on the first pass, and sources $STUB_DIR/next.hook once (the stage
# work that would change the lane's end state). AC12 is documentation (prose).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
# The stubbed hooks read stdin: a run here never inherits the caller's.
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_lanelifewrapQ9tRv4Xm'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    printf 'next cwd=%s claim=%s\n' "$(pwd -P)" "$(cat .talos-lane-claim 2>/dev/null)" >> "$d/journal"
    # Capture the lane's shape on the first pass, before any hook moves it.
    if [ ! -e "$d/captured" ]; then
      : > "$d/captured"
      printf '%s' "$(pwd -P)" > "$d/lane.path"
      git rev-parse HEAD > "$d/lane.head" 2>/dev/null
      if git symbolic-ref -q HEAD >/dev/null 2>&1; then printf 'no' > "$d/lane.detached"; else printf 'yes' > "$d/lane.detached"; fi
      if [ -f .git ]; then printf 'yes' > "$d/lane.worktree"; else printf 'no' > "$d/lane.worktree"; fi
      if [ -f .talos-lane-home ]; then printf 'yes' > "$d/lane.home"; else printf 'no' > "$d/lane.home"; fi
      if [ -f .talos-lane-auto ]; then printf 'yes' > "$d/lane.auto"; else printf 'no' > "$d/lane.auto"; fi
    fi
    # One-shot hook: the stage work that sets the lane's end state (a committed,
    # pushed branch; a dirty tree; an unpushed commit).
    if [ -f "$d/next.hook" ] && [ ! -e "$d/next.hook.done" ]; then
      : > "$d/next.hook.done"; . "$d/next.hook"
    fi
    if [ -f "$d/next.block" ]; then
      i=0
      while [ ! -e "$d/release" ] && [ "$i" -lt 600 ]; do sleep 0.1; i=$((i + 1)); done
    fi
    n="$(cat "$d/next.count" 2>/dev/null || echo 0)"; n=$((n + 1)); printf '%s' "$n" > "$d/next.count"
    line="$(sed -n "${n}p" "$d/next.seq")"
    [ -n "$line" ] || line="$(tail -n 1 "$d/next.seq")"
    printf '%s\n' "$line"
    exit 0 ;;
  gate) printf 'verdict=merge\nci_runs=1\n'; exit 0 ;;
  # The merge path's post-merge is stubbed unless real-post-merge exists; a
  # leftover record's is the real one.
  post-merge) printf '%s' "$$" > "$d/post-merge.pid"
    case "$*" in *--record*) ;; *) [ -e "$d/real-post-merge" ] || {
      rm -f "$(git rev-parse --git-common-dir)/talos/merging/pr-$2"
      printf 'checkout=returned\n'; exit 0; } ;; esac ;;
  run)
    printf 'run pid=%s args=%s claim=%s\n' "$$" "$*" "$(cat .talos-lane-claim 2>/dev/null)" >> "$d/runs"
    if [ -f "$d/hook.run" ]; then . "$d/hook.run"; fi ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_lanelifewrapQ9tRv4Xm

HOST="$(python3 -I -c 'import socket; print(socket.gethostname())')"
LANES="$SANDBOX/lanes"
mkdir -p "$LANES"
# The journal records `pwd -P`, so expected lane paths are the resolved form.
LANES_R="$(cd "$LANES" && pwd -P)"
REPO="$(basename "$(cd "$SANDBOX" && pwd -P)")"
BASE_SHA=""

# The driver repo gets one commit on main and a matching origin/main, so a lane
# can be a detached worktree at origin/main whose HEAD is fully pushed.
git -C "$SANDBOX" symbolic-ref HEAD refs/heads/main
printf 'base\n' > "$SANDBOX/tracked.txt"
git -C "$SANDBOX" add tracked.txt
git -C "$SANDBOX" commit -q -m base
BASE_SHA="$(git -C "$SANDBOX" rev-parse HEAD)"
git -C "$SANDBOX" update-ref refs/remotes/origin/main "$BASE_SHA"

# lane_cfg <max_lanes-json>: base_branch main, lanes_dir under the sandbox.
lane_cfg() {
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "base_branch": "main", "run": {"lanes_dir": "'"$LANES"'", "max_lanes": '"$1"'}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
}
# reset_lanes: no lane dirs, no stale worktree records, no branches but main.
reset_lanes() {
  rm -rf "${LANES:?}"
  mkdir -p "$LANES"
  git -C "$SANDBOX" worktree prune 2>/dev/null
  local _b
  for _b in $(git -C "$SANDBOX" for-each-ref --format='%(refname:strip=2)' refs/heads/ 2>/dev/null); do
    [ "$_b" = main ] || git -C "$SANDBOX" branch -D "$_b" >/dev/null 2>&1
  done
  rm -f "$STUB_DIR/captured" "$STUB_DIR/lane.path" "$STUB_DIR/lane.head" \
    "$STUB_DIR/lane.detached" "$STUB_DIR/lane.worktree" "$STUB_DIR/lane.home" \
    "$STUB_DIR/lane.auto" "$STUB_DIR/next.hook" "$STUB_DIR/next.hook.done" \
    "$STUB_DIR/next.count" "$STUB_DIR/next.seq" "$STUB_DIR/journal" "$STUB_DIR/runs"
}
# add_lane <n> <auto|hand> [dirty]: a detached worktree at origin/main, marked,
# optionally dirty. Prints its realpath.
add_lane() {
  local _n="$1" _kind="$2" _state="${3:-clean}" _p
  _p="$LANES/$REPO-lane-$_n"
  git -C "$SANDBOX" worktree add --detach "$_p" refs/remotes/origin/main >/dev/null 2>&1 || return 1
  : > "$_p/.talos-lane-home"
  [ "$_kind" = auto ] && : > "$_p/.talos-lane-auto"
  [ "$_state" = dirty ] && printf 'dirty\n' > "$_p/tracked.txt"
  (cd "$_p" && pwd -P)
}
# add_hand <n>: a hand-marked home, not named <repo>-lane-*.
add_hand() {
  local _p="$LANES/hand$1"
  git -C "$SANDBOX" worktree add --detach "$_p" refs/remotes/origin/main >/dev/null 2>&1 || return 1
  : > "$_p/.talos-lane-home"
  (cd "$_p" && pwd -P)
}
auto_count() { find "$LANES" -maxdepth 2 -name .talos-lane-auto 2>/dev/null | wc -l | tr -d ' '; }
wait_for() {
  local _n=$(( $1 * 10 )); shift
  while [ "$_n" -gt 0 ]; do "$@" && return 0; sleep 0.1; _n=$((_n - 1)); done
  return 1
}
reap() {
  local _n=$(( $2 * 10 )) _st
  while [ "$_n" -gt 0 ]; do
    _st="$(ps -o stat= -p "$1" 2>/dev/null)"
    case "$_st" in '' | Z*) break ;; esac
    sleep 0.1; _n=$((_n - 1))
  done
  [ "$_n" -gt 0 ] || kill -KILL "$1" 2>/dev/null
  wait "$1" 2>/dev/null; RC=$?
}

# ── AC5: no free home, under the cap -> create a detached worktree and run there ─
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
_lane="$LANES_R/$REPO-lane-1"
assert_eq "0" "$RC" "AC5 --lane auto with no free home exits 0"
assert_contains "$(journal)" "next cwd=$_lane claim=pid=" "AC5 the run works in the created lane <repo dir>-lane-1"
assert_eq "yes" "$(cat "$STUB_DIR/lane.worktree" 2>/dev/null)" "AC5 the lane is a git worktree (.git is a file)"
assert_eq "yes" "$(cat "$STUB_DIR/lane.detached" 2>/dev/null)" "AC5 the lane is detached (git worktree add --detach)"
assert_eq "$BASE_SHA" "$(cat "$STUB_DIR/lane.head" 2>/dev/null)" "AC5 the lane is at origin/<base_branch>"
assert_eq "yes" "$(cat "$STUB_DIR/lane.home" 2>/dev/null)" "AC5 the lane carries .talos-lane-home"
assert_eq "yes" "$(cat "$STUB_DIR/lane.auto" 2>/dev/null)" "AC5 the lane carries .talos-lane-auto"

# Another driver claims the new lane before its creator does (a post-checkout
# hook writes a live claim): the creator leaves the directory alone.
reset_lanes; lane_cfg 4
mkdir -p "$SANDBOX/.git/hooks"
printf '#!/bin/sh\nprintf "pid=%s host=%s\\n" > .talos-lane-claim\n' "$$" "$HOST" > "$SANDBOX/.git/hooks/post-checkout"
chmod +x "$SANDBOX/.git/hooks/post-checkout"
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
rm -f "$SANDBOX/.git/hooks/post-checkout"
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC5 a lane claimed first by another driver is not this run's"
assert_file_exists "$LANES/$REPO-lane-1/.talos-lane-claim" "AC5 the lane another driver claimed is not removed"

# ── AC6: run.max_lanes caps creation; an invalid value behaves as 4 ──────────
reset_lanes; lane_cfg 2
add_lane 1 auto dirty > /dev/null; add_lane 2 auto dirty > /dev/null
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
assert_eq "0" "$RC" "AC6 at the cap --lane auto exits 0"
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC6 at run.max_lanes auto lanes --lane auto answers no-free-lane"
assert_eq "2" "$(auto_count)" "AC6 the cap creates nothing: still exactly 2 auto lanes"
assert_file_absent "$LANES/$REPO-lane-3/.talos-lane-auto" "AC6 no <repo dir>-lane-3 is created at the cap"
# A non-integer value behaves as the default 4: 3 dirty auto lanes, the 4th is created.
reset_lanes; lane_cfg '"abc"'
add_lane 1 auto dirty > /dev/null; add_lane 2 auto dirty > /dev/null; add_lane 3 auto dirty > /dev/null
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
assert_contains "$(journal)" "next cwd=$LANES_R/$REPO-lane-4 claim=pid=" "AC6 run.max_lanes=abc behaves as 4: the fourth auto lane is created"
# A below-1 value behaves as 4 too.
reset_lanes; lane_cfg 0
add_lane 1 auto dirty > /dev/null; add_lane 2 auto dirty > /dev/null; add_lane 3 auto dirty > /dev/null
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
assert_contains "$(journal)" "next cwd=$LANES_R/$REPO-lane-4 claim=pid=" "AC6 run.max_lanes=0 behaves as 4: the fourth auto lane is created"

# ── Two drivers started together create lanes one at a time (#1643) ──────────
# The git shim holds each `worktree add` for 2 s; two that overlap both fail, as
# real ones on one path do. Both runs then stay in `next` until released, so no
# lane is retired while the other driver is still counting.
mkdir -p "$SANDBOX/shim"
cat > "$SANDBOX/shim/git" <<'TALOS_gitshimV6nRk2Wq'
#!/usr/bin/env bash
case " $* " in
  *' worktree add '*)
    : > "${STUB_DIR:?}/adding.$$"
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
      if [ "$(ls "$STUB_DIR" | grep -c '^adding\.')" -gt 1 ]; then
        sleep 0.5; rm -f "$STUB_DIR/adding.$$"; exit 128
      fi
      sleep 0.1
    done
    "$REAL_GIT" "$@"; rc=$?; rm -f "$STUB_DIR/adding.$$"; exit "$rc" ;;
esac
exec "$REAL_GIT" "$@"
TALOS_gitshimV6nRk2Wq
chmod +x "$SANDBOX/shim/git"
# both_settled: each driver is either in `next` in its lane or has ended.
both_settled() {
  [ "$(( $(journal | grep -c '^next ') + $(cat "$SANDBOX"/out.[ab] | grep -c 'no-free-lane') ))" -ge 2 ]
}
# two_drivers: start both, wait until both settled, note the lanes, release them.
two_drivers() {
  local _real _a _b
  _real="$(command -v git)"
  : > "$STUB_DIR/next.block"; rm -f "$STUB_DIR/release"
  printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
  REAL_GIT="$_real" PATH="$SANDBOX/shim:$PATH" bash "$RUN" run --lane auto > "$SANDBOX/out.a" 2>/dev/null & _a=$!
  REAL_GIT="$_real" PATH="$SANDBOX/shim:$PATH" bash "$RUN" run --lane auto > "$SANDBOX/out.b" 2>/dev/null & _b=$!
  wait_for 40 both_settled
  MARKED="$(cd "$LANES" && for _d in "$REPO"-lane-*; do
    [ -f "$_d/.git" ] && [ -f "$_d/.talos-lane-home" ] && [ -f "$_d/.talos-lane-auto" ] && printf '%s ' "$_d"
  done)"
  WORKED="$(journal | sed -n 's|^next cwd=.*/\([^/ ]*\) claim=pid=.*|\1|p' | sort | tr '\n' ' ')"
  : > "$STUB_DIR/release"
  reap "$_a" 30; reap "$_b" 30
  rm -f "$STUB_DIR/next.block" "$STUB_DIR/release"
  OUTS="$(cat "$SANDBOX/out.a" "$SANDBOX/out.b")"
}
reset_lanes; lane_cfg 4
two_drivers
assert_eq "$REPO-lane-1 $REPO-lane-2 " "$MARKED" "AC1 two drivers started together leave two marked lane worktrees"
assert_eq "$REPO-lane-1 $REPO-lane-2 " "$WORKED" "AC1 each driver claims and works in its own lane"
assert_eq "0" "$(printf '%s\n' "$OUTS" | grep -c 'no-free-lane')" "AC1 neither driver prints no-free-lane"
# One slot left under the cap: one driver gets it, the other waits.
reset_lanes; lane_cfg 2
add_lane 1 auto dirty > /dev/null
two_drivers
assert_eq "$REPO-lane-2 " "$WORKED" "AC2 with one slot left exactly one driver gets a lane"
assert_eq "1" "$(printf '%s\n' "$OUTS" | grep -c '^stop action=wait reason=no-free-lane$')" "AC2 the other driver prints no-free-lane"
assert_eq "$REPO-lane-1 $REPO-lane-2 " "$MARKED" "AC2 no third worktree is created"

# ── AC7: a free hand-marked home is claimed before any auto lane is created ──
reset_lanes; lane_cfg 4
_hand="$(add_hand 1)"
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
assert_contains "$(journal)" "next cwd=$_hand claim=pid=" "AC7 the free hand-marked home is claimed"
assert_file_absent "$LANES/$REPO-lane-1/.talos-lane-auto" "AC7 no auto lane is created when a marked home is free"

# ── AC8: a clean, fully-pushed auto lane is removed at the final exit ────────
# Normal end: the lane is removed, its fully-pushed branch deleted, no record left.
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
cat > "$STUB_DIR/next.hook" <<'TALOS_hook_pushedB3nWz8Kd'
git checkout -q -b fix/x
printf 'work\n' > work.txt && git add work.txt && git commit -q -m work
git update-ref refs/remotes/origin/fix/x "$(git rev-parse HEAD)"
git checkout -q --detach refs/remotes/origin/main
TALOS_hook_pushedB3nWz8Kd
# The driver checkout's own branches, one pushed and one not: not the lane's.
git -C "$SANDBOX" branch develop "$BASE_SHA"
git -C "$SANDBOX" branch wip "$(git -C "$SANDBOX" commit-tree -m wip -p "$BASE_SHA" "$BASE_SHA^{tree}")"
cat > "$STUB_DIR/hook.hooks" <<'TALOS_hook_atendW4cRn9Tb'
if [ "$1" = run_end ]; then
  if [ -f .talos-lane-claim ]; then echo held; else echo free; fi > "$d/claim.at.end"
fi
TALOS_hook_atendW4cRn9Tb
rn --lane auto
rm -f "$STUB_DIR/hook.hooks"
_lane="$LANES_R/$REPO-lane-1"
assert_eq "0" "$RC" "AC8 a clean pushed auto lane run exits 0"
assert_contains "$(journal)" "next cwd=$_lane " "AC8 the run worked in the created auto lane"
assert_file_absent "$_lane" "AC8 the clean pushed auto lane directory is gone at the final exit"
assert_eq "0" "$(git -C "$SANDBOX" worktree list --porcelain | grep -c -- "-lane-1\$")" "AC8 no git worktree list record of the removed lane"
assert_eq "0" "$(git -C "$SANDBOX" for-each-ref --format='%(refname:strip=2)' refs/heads/ | grep -c '^fix/x$')" "AC8 the lane's fully-pushed branch is deleted"
assert_eq "develop wip " "$(git -C "$SANDBOX" for-each-ref --format='%(refname:strip=2)' refs/heads/develop refs/heads/wip | tr '\n' ' ')" \
  "AC8 branches the lane never checked out survive"
assert_eq "held" "$(cat "$STUB_DIR/claim.at.end" 2>/dev/null)" "AC8 the claim is still held at run_end, so no driver takes a lane being retired"
# SIGTERM removes it too.
reset_lanes; lane_cfg 4
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.term" 2> "$SANDBOX/err.term" & PT=$!
wait_for 15 grep -q 'wait-retry sleep=' "$SANDBOX/err.term"
assert_eq "0" "$?" "AC8 the SIGTERM run reached the wait"
assert_file_exists "$LANES/$REPO-lane-1/.talos-lane-auto" "AC8 the lane exists before SIGTERM"
kill -TERM "$PT" 2>/dev/null
reap "$PT" 15
assert_file_absent "$LANES/$REPO-lane-1" "AC8 SIGTERM removes the clean pushed auto lane"
# So does a SIGTERM that lands before the run's exit hooks exist: while the lane
# is still being created (a post-checkout hook holds `git worktree add` open) ...
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
mkdir -p "$SANDBOX/.git/hooks"
cat > "$SANDBOX/.git/hooks/post-checkout" <<'TALOS_hook_holdaddK3pXv7Ln'
#!/bin/sh
: > "$STUB_DIR/in-add"
i=0
while [ ! -e "$STUB_DIR/release.add" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
TALOS_hook_holdaddK3pXv7Ln
chmod +x "$SANDBOX/.git/hooks/post-checkout"
bash "$RUN" run --lane auto > "$SANDBOX/out.add" 2> "$SANDBOX/err.add" & PA=$!
wait_for 15 test -e "$STUB_DIR/in-add"
assert_eq "0" "$?" "AC8 the run is inside the lane creation"
kill -TERM "$PA" 2>/dev/null
: > "$STUB_DIR/release.add"
reap "$PA" 15
rm -f "$SANDBOX/.git/hooks/post-checkout" "$STUB_DIR/in-add" "$STUB_DIR/release.add"
assert_eq "143" "$RC" "AC8 SIGTERM during the creation ends the run"
assert_file_absent "$LANES/$REPO-lane-1" "AC8 SIGTERM during the creation leaves no lane"
# ... and right after the claim, as the run reads its config.
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
mv "$GS/pipeline-config.sh" "$GS/pipeline-config-real.sh"
cat > "$GS/pipeline-config.sh" <<'TALOS_cfgtermwrapH8sQm2Zt'
#!/usr/bin/env bash
if [ "${1:-}" = --dump ] && [ -e "$STUB_DIR/term.on-dump" ] && [ -f .talos-lane-claim ]; then
  rm -f "${STUB_DIR:?}/term.on-dump"
  kill -TERM "$PPID"
fi
[ "${1:-}" = --dump ] && [ -e "$STUB_DIR/fail.on-dump" ] && [ -f .talos-lane-claim ] && exit 1
exec bash "$(dirname "$0")/pipeline-config-real.sh" "$@"
TALOS_cfgtermwrapH8sQm2Zt
chmod +x "$GS/pipeline-config.sh"
: > "$STUB_DIR/term.on-dump"
rn --lane auto
assert_file_absent "$STUB_DIR/term.on-dump" "AC8 the SIGTERM was sent after the claim"
assert_eq "143" "$RC" "AC8 SIGTERM right after the claim ends the run"
assert_file_absent "$LANES/$REPO-lane-1" "AC8 SIGTERM right after the claim removes the lane"
# A stop at that point removes it too.
reset_lanes; lane_cfg 4
: > "$STUB_DIR/fail.on-dump"
rn --lane auto
rm -f "$STUB_DIR/fail.on-dump"
mv -f "$GS/pipeline-config-real.sh" "$GS/pipeline-config.sh"
assert_contains "$OUT" "stop reason=config-unreadable" "AC8 an unreadable config right after the claim stops the run"
assert_file_absent "$LANES/$REPO-lane-1" "AC8 that stop removes the clean pushed auto lane"
# run --stop removes it too.
reset_lanes; lane_cfg 4
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.stop" 2> "$SANDBOX/err.stop" & PS=$!
wait_for 15 grep -q 'wait-retry sleep=' "$SANDBOX/err.stop"
assert_file_exists "$LANES/$REPO-lane-1/.talos-lane-auto" "AC8 the lane exists before run --stop"
(cd "$LANES/$REPO-lane-1" && bash "$RUN" run --stop > /dev/null 2>&1)
reap "$PS" 15
assert_contains "$(cat "$SANDBOX/out.stop")" "stop reason=stop-requested" "AC8 run --stop ends the lane run"
assert_file_absent "$LANES/$REPO-lane-1" "AC8 run --stop removes the clean pushed auto lane"

# A stop before the pass loop removes it too (the base config cannot be read).
# No info/exclude yet at that point: Talos's own markers are not unsaved work.
reset_lanes; lane_cfg 4
rm -f "$SANDBOX/.git/info/exclude"
_url="$(git -C "$SANDBOX" config remote.origin.url)"
git -C "$SANDBOX" config remote.origin.url "$SANDBOX/no-such-origin"
OUT="$(env -u PIPELINE_CONFIG bash "$RUN" run --lane auto 2>"$ERR")"
git -C "$SANDBOX" config remote.origin.url "$_url"
assert_contains "$OUT" "stop reason=config-base-unfetchable" "AC8 the run stops before the loop"
assert_file_absent "$LANES/$REPO-lane-1" "AC8 a stop before the loop removes the clean pushed auto lane"

# ── AC9: the exec after a merge keeps the lane; removed only at the final exit ─
reset_lanes; lane_cfg 4
_lane="$(add_lane 1 auto)"
printf 'action=merge pr=12 issue=9\naction=wait reason=none\n' > "$STUB_DIR/next.seq"
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
bash "$RUN" run --lane auto --max-iterations 3 > "$SANDBOX/out.m" 2> "$SANDBOX/err.m" & PM=$!
reap "$PM" 60
assert_contains "$(cat "$SANDBOX/out.m")" "merged=pr=12" "AC9 the run merged and went on"
assert_eq "2" "$(journal | grep -c "^next cwd=$_lane ")" "AC9 the run works in the same lane home across the merge exec"
assert_file_absent "$_lane" "AC9 the lane is removed at the final exit, after the exec"

# ── AC10: a dirty or unpushed auto lane is kept with one stderr line ─────────
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
cat > "$STUB_DIR/next.hook" <<'TALOS_hook_dirtyH5pYt2Rc'
printf 'dirt\n' > tracked.txt
TALOS_hook_dirtyH5pYt2Rc
rn --lane auto
_lane="$LANES_R/$REPO-lane-1"
assert_file_exists "$_lane/.talos-lane-home" "AC10 a dirty auto lane keeps .talos-lane-home"
assert_file_exists "$_lane/.talos-lane-auto" "AC10 a dirty auto lane keeps .talos-lane-auto"
assert_eq "1" "$(grep -c '^talos: lane kept why=dirty path='"$_lane"'$' "$ERR")" "AC10 exactly one stderr line names the kept dirty lane"
assert_file_absent "$_lane/.talos-lane-claim" "AC10 the kept lane's claim is released so it can be claimed again"
# Once it is free (cleaned), a later --lane auto claims it again.
git -C "$_lane" checkout -- tracked.txt
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rm -f "$STUB_DIR/next.count"
rn --lane auto
assert_eq "2" "$(journal | grep -c "^next cwd=$_lane ")" "AC10 a later --lane auto claims the freed kept lane again"

# One new, untracked file is unsaved work too: the lane and the file survive.
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
cat > "$STUB_DIR/next.hook" <<'TALOS_hook_untrackedD6rGq2Zf'
git checkout -q -b fix/n
printf 'new\n' > new-module.txt
TALOS_hook_untrackedD6rGq2Zf
rn --lane auto
_lane="$LANES_R/$REPO-lane-1"
assert_file_exists "$_lane/new-module.txt" "AC10 a lane holding only a new untracked file is kept with the file"
assert_eq "1" "$(grep -c '^talos: lane kept why=dirty path='"$_lane"'$' "$ERR")" "AC10 a new untracked file is reported as dirty"

# Unpushed: a committed branch with no remote counterpart.
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
cat > "$STUB_DIR/next.hook" <<'TALOS_hook_unpushedJ7vLm3Qs'
git checkout -q -b fix/u
printf 'u\n' > unpushed.txt && git add unpushed.txt && git commit -q -m unpushed
TALOS_hook_unpushedJ7vLm3Qs
rn --lane auto
_lane="$LANES_R/$REPO-lane-1"
assert_file_exists "$_lane/.talos-lane-auto" "AC10 an unpushed auto lane is kept"
assert_eq "1" "$(grep -c '^talos: lane kept why=unpushed path='"$_lane"'$' "$ERR")" "AC10 exactly one stderr line names the kept unpushed lane"

# A failing git check keeps the lane: nothing is shown to be clean or pushed.
reset_lanes; lane_cfg 4
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
cat > "$STUB_DIR/next.hook" <<'TALOS_hook_badindexQ8sFv1Mp'
printf 'dirt\n' > tracked.txt
printf 'junk' > "$(git rev-parse --git-path index)"
TALOS_hook_badindexQ8sFv1Mp
rn --lane auto
_lane="$LANES_R/$REPO-lane-1"
assert_file_exists "$_lane/tracked.txt" "AC10 a lane whose git status fails is kept"
assert_eq "1" "$(grep -c '^talos: lane kept why=unpushed path='"$_lane"'$' "$ERR")" "AC10 a failing git check is reported as unpushed"

# ── AC11: a hand home is never removed; on a clean pushed branch it is detached ─
reset_lanes; lane_cfg 4
_hand="$(add_hand 1)"
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
cat > "$STUB_DIR/next.hook" <<'TALOS_hook_handbranchN2xKd6Wt'
git checkout -q -b fix/h
printf 'h\n' > hand.txt && git add hand.txt && git commit -q -m hand
git update-ref refs/remotes/origin/fix/h "$(git rev-parse HEAD)"
TALOS_hook_handbranchN2xKd6Wt
rn --lane auto
assert_file_exists "$_hand/.talos-lane-home" "AC11 a home without .talos-lane-auto is never removed"
assert_file_absent "$_hand/.talos-lane-auto" "AC11 the hand home never gains .talos-lane-auto"
if git -C "$_hand" symbolic-ref -q HEAD >/dev/null 2>&1; then _det=no; else _det=yes; fi
assert_eq "yes" "$_det" "AC11 the hand home is left detached at final exit"
assert_eq "$BASE_SHA" "$(git -C "$_hand" rev-parse HEAD)" "AC11 the hand home is detached at origin/<base_branch>"
printf 'fix/h\n' > "$STUB_DIR/pr-head-ref.7"
_free="$(cd "$SANDBOX" && bash "$GS/pipeline-worktree.sh" free-pr-branch 9 7 2>/dev/null)"
assert_contains "$_free" "state=free" "AC11 free-pr-branch answers state=free for the branch the detached hand home held"

# ── #1696: one `run --stop` reaches every live run; a later run goes on ──────
# live_run <name>: a lane run sleeping on a wait; its pid in PID.
live_run() {
  TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.$1" 2> "$SANDBOX/err.$1" & PID=$!
  wait_for 40 grep -q 'wait-retry sleep=' "$SANDBOX/err.$1"
}
reset_lanes; lane_cfg 4
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
live_run one; _one=$PID
live_run two; _two=$PID
rn --stop
reap "$_one" 15; reap "$_two" 15
assert_eq "stop reason=stop-requested|stop reason=stop-requested" \
  "$(tail -n 1 "$SANDBOX/out.one")|$(tail -n 1 "$SANDBOX/out.two")" "AC20 one run --stop ends both live runs"
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rn --lane auto
assert_eq "stop action=wait reason=none" "$OUT" "AC20 a run started after the request goes on"

# `run --stop --now` where no run is: the live lane is listed, nothing signalled.
reset_lanes; lane_cfg 4
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
live_run three; _three=$PID
rn --stop --now
assert_contains "$OUT" "live pid=$_three path=$LANES_R/$REPO-lane-1" "AC21 run --stop --now names the live lane"
assert_eq "0||yes" "$RC|$(cat "$ERR")|$(kill -0 "$_three" 2>/dev/null && echo yes)" "AC21 no shell error, and the lane runs on"
rn --stop
reap "$_three" 15
rn --stop --now
assert_eq "1|stop=none|" "$RC|$OUT|$(cat "$ERR")" "AC21 with no live run: stop=none, exit 1"

# ── #1696: a merge that never got its post-merge is finished from its record ──
reset_lanes; reset_stubs
# The marker authors are known: who wrote a comment decides whether it counts.
trusted_cfg() {
  cfg_json '{"vcs": {"provider": "github"}, "markers": {"trusted_authors": ["bot"]}, "issues": {"max_parallel": 1}, "base_branch": "main", "run": {"lanes_dir": "'"$LANES"'"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
}
trusted_cfg
printf '%s' "$STUB_BODY" > "$GS/pipeline-status.sh"   # board moves are journalled
git -C "$SANDBOX" config branch.main.remote .
git -C "$SANDBOX" config branch.main.merge refs/heads/main
REC="$SANDBOX/.git/talos/merging/pr-12"
SHA="$(cat "$STUB_DIR/pr-head")"
sleep 0 & DEAD=$!; wait "$DEAD"
record_file() { mkdir -p "${REC%/*}"; printf '12 9 %s %s %s\n' "$SHA" "${1:-$DEAD}" "${2:-}" > "$REC"; }
rec_state() { [ -f "$REC" ] && echo kept || echo gone; }
# issue9 <label>: issue 9 is open with that label.
issue9() {
  export LIST_ISSUES='[{"number": 9, "labels": [{"name": "'"$1"'"}], "body": "b"}]'
  printf '{"number": 9, "labels": [{"name": "%s"}], "body": "b", "state": "open"}' "$1" > "$STUB_DIR/view-issue.9"
}
no_comments() { printf '{"comments": []}' > "$STUB_DIR/read-comments"; }
heal_run() { LEASE_RESET; rm -f "$STUB_DIR/journal"; rn "$@"; }
# What a run did to issue 9: its heal= line, a comment, a close, a board move.
healed() { printf '%s\n' "$OUT" "$(journal)" | grep -oE '^heal=9|comment-issue 9|close-issue 9|^status 9 [A-Za-z ]+' | tr '\n' ' '; }
FINISHED="heal=9 comment-issue 9 close-issue 9 status 9 Done "
issue9 pipeline:review; no_comments
printf 'merged\n' > "$STUB_DIR/pr-state.12"
printf 'closes' > "$STUB_DIR/pr-closes-issue"

# AC22: the run is killed inside merge-pr; its record is all it leaves.
printf 'action=merge pr=12 issue=9\n' > "$STUB_DIR/next.seq"
printf 'read -r _ _ _ _p _ < "$(git rev-parse --git-common-dir)/talos/merging/pr-12" && kill -9 "$_p"\n' > "$STUB_DIR/hook.merge-pr"
git -C "$SANDBOX" checkout -q -b fix/issue-9-a
git -C "$SANDBOX" update-ref refs/remotes/origin/fix/issue-9-a HEAD
heal_run
assert_eq "137|12 9 $SHA|" "$RC|$(cut -d' ' -f1-3 "$REC" 2>/dev/null)|$(healed)" "AC22 a run killed after merge-pr leaves its record"
rm -f "$STUB_DIR/hook.merge-pr" "$STUB_DIR/next.count"
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
heal_run
assert_eq "$FINISHED|gone" "$(healed)|$(rec_state)" "AC22 the next run finishes the issue and removes the record"
assert_eq "main|" "$(git -C "$SANDBOX" symbolic-ref -q --short HEAD)|$(git -C "$SANDBOX" for-each-ref refs/heads/fix/issue-9-a)" \
  "AC22 the checkout is back on the base, the pushed branch gone"
heal_run
assert_eq "" "$(healed)" "AC22 the run after it does nothing"
record_file; export LIST_ISSUES="[]"; heal_run
assert_eq "heal=9 comment-issue 9 status 9 Done |gone" "$(healed)|$(rec_state)" "AC22 the provider had already closed the issue"
# A batch: --issue picks the records that name it, the member is finished too.
issue9 pipeline:review; record_file "$DEAD" 10
printf '{"number": 10, "labels": [], "body": "b", "state": "open"}' > "$STUB_DIR/view-issue.10"
heal_run --issue 5
assert_eq "|kept" "$(healed)|$(rec_state)" "AC22 run --issue leaves the records that do not name it"
heal_run --issue 10
assert_eq "heal=9 pr=12|heal=10 pr=12|gone" "$(grep '^heal=' <<< "$OUT" | tr '\n' '|')$(rec_state)" "AC22 run --issue <member> finishes the batch"

# AC24: without a record nothing is inferred from the issue.
printf '{"number": 12}\n' > "$STUB_DIR/find-pr.9"
for _label in pipeline:review pipeline:ready pipeline:merged; do
  issue9 "$_label"
  for _com in none issue-closed; do
    no_comments
    [ "$_com" = none ] || printf '{"comments": [{"author": {"login": "bot"}, "body": "<!-- talos:issue-closed pr=12 -->"}]}' > "$STUB_DIR/read-comments"
    heal_run
    assert_eq "" "$(healed)" "AC24 no record ($_label, comment: $_com): not closed, commented on or moved"
  done
done
no_comments

# AC25: with a record.
issue9 pipeline:ready; record_file; heal_run
assert_eq "|gone" "$(healed)|$(rec_state)" "AC25 pipeline:ready: not closed, commented on or moved; the record goes"
issue9 pipeline:review
# unread <stub> <warn reason> <what>: nothing changes, one warning, the record stays.
unread() {
  printf '1' > "$STUB_DIR/$1.rc"; record_file; heal_run
  assert_eq "|kept|1" "$(healed)|$(rec_state)|$(grep -c "reason=$2 issue=9" <<< "$OUT")" "AC25 $3 that cannot be read changes nothing"
  rm -f "$STUB_DIR/$1.rc"
}
unread pr-state pr-unread "a PR"
unread view-issue issue-unread "an issue"
unread read-comments comments-unreadable "a comment list"
printf 'part-of' > "$STUB_DIR/pr-closes-issue"
printf 'exit 1\n' > "$STUB_DIR/hook.list-issues"
record_file; heal_run
assert_eq "|kept" "$(healed)|$(rec_state)" "AC25 an issue state that cannot be read never closes a Part-of issue"
rm -f "$STUB_DIR/hook.list-issues"
printf 'closes' > "$STUB_DIR/pr-closes-issue"
lane_cfg 4; record_file; heal_run
assert_eq "|kept|1" "$(healed)|$(rec_state)|$(grep -c 'reason=trust-unverified issue=9' <<< "$OUT")" "AC25 no known marker author: nothing changes"
trusted_cfg
# The PR's state and head decide.
while read -r _state _head _want; do
  printf '%s\n' "$_state" > "$STUB_DIR/pr-state.12"
  printf '%s' "$_head" > "$STUB_DIR/pr-head.12"
  record_file; heal_run
  assert_eq "|$_want" "$(healed)|$(rec_state)" "AC25 PR $_state at $_head: record $_want, the issue untouched"
done <<TALOS_recstates7Hq2Lp9Xv4
open $SHA kept
closed $SHA gone
merged bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb gone
TALOS_recstates7Hq2Lp9Xv4
printf 'merged\n' > "$STUB_DIR/pr-state.12"
rm -f "$STUB_DIR/pr-head.12"
# Another run holds the lease: left to it.
record_file; LEASE_RESET; rm -f "$STUB_DIR/journal"
printf 'issue=9 held=%s expires=%s pid=%s\n' "$(date +%s)" "$(($(date +%s) + 600))" "$$" > "$LEASE"
rn
assert_eq "|kept" "$(healed)|$(rec_state)" "AC25 a record of a leased issue is left alone"
# A record of a live run is its own to finish.
rm -f "$REC" "$STUB_DIR/next.count"; lane_cfg 4
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
live_run four; _four=$PID
trusted_cfg; printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
record_file "$_four"; heal_run
assert_eq "|kept" "$(healed)|$(rec_state)" "AC25 a record of a live run is left alone"
# The record changes hands after its first read (`ps`, asked whether the first pid
# is a run, gives it to the live one): it is read again under the lease.
sleep 300 & _idle=$!
mkdir -p "$SANDBOX/psbin"
printf '#!/bin/sh\ncase "$*" in *" %s") printf "12 9 %s %s\\n" > "%s" ;; esac\nexec "%s" "$@"\n' \
  "$_idle" "$SHA" "$_four" "$REC" "$(command -v ps)" > "$SANDBOX/psbin/ps"
chmod +x "$SANDBOX/psbin/ps"
record_file "$_idle"
_path="$PATH"; PATH="$SANDBOX/psbin:$PATH"; heal_run; PATH="$_path"
assert_eq "|kept|$_four" "$(healed)|$(rec_state)|$(cut -d' ' -f4 "$REC")" "AC25 a record a live run took over meanwhile is left alone"
kill "$_idle"; wait "$_idle" 2>/dev/null
rn --stop
reap "$_four" 15

# Its own pid (a container gives every run the same one): a leftover.
printf 'mkdir -p "%s"; printf "12 9 %s %%s\\n" "$$" > "%s"\n' "${REC%/*}" "$SHA" "$REC" > "$STUB_DIR/hook.run"
heal_run
assert_eq "$FINISHED|gone" "$(healed)|$(rec_state)" "AC25 a record with the run's own pid is finished"
rm -f "$STUB_DIR/hook.run"

# AC26: a branch with an unpushed commit is kept.
git -C "$SANDBOX" checkout -q -b fix/issue-9-b
git -C "$SANDBOX" commit -q --allow-empty -m "unpushed second round"
record_file; heal_run
assert_eq "main|kept" \
  "$(git -C "$SANDBOX" symbolic-ref -q --short HEAD)|$(git -C "$SANDBOX" rev-parse -q --verify fix/issue-9-b >/dev/null && echo kept)" \
  "AC26 the checkout returns to the base, the unpushed branch stays"

# AC28, AC29: the real post-merge. The stubs keep state (a comment, a close and a
# label stay) and write what went through to `sent`. fail.<call> is the exit code
# of that call after merge-pr: once, or each time while `always` exists.
git -C "$SANDBOX" checkout -q main
cat > "$SANDBOX/stateful" <<'TALOS_stateful4Kd8Wn'
if [ -e "$d/merged" ] && [ -f "$d/fail.$key" ]; then
  _frc="$(cat "$d/fail.$key")"; [ -e "$d/always" ] || rm -f "$d/fail.$key"; exit "$_frc"
fi
case "$key" in
  merge-pr) : > "$d/merged" ;;
  list-issues) _c='['
    while read -r _i; do printf '%s' "$_c"; cat "$d/view-issue.$_i"; _c=,; done < "$d/open"
    [ "$_c" = , ] || printf '['
    printf ']'; exit 0 ;;
  comment-issue) printf 'comment %s\n' "$2" >> "$d/sent"
    python3 -I -c 'import json, sys; print(json.dumps({"comments": [{"author": {"login": "bot"}, "body": open(sys.argv[1]).read()}]}))' "$4" > "$d/read-comments.$2" ;;
  close-issue) printf 'close %s\n' "$2" >> "$d/sent"
    grep -vx "$2" "$d/open" > "$d/open.new"; mv "$d/open.new" "$d/open" ;;
  label-issue) case "$3" in --add) _l=review/pipeline:merged ;; *) _l=merged/pipeline:review ;; esac
    sed "s/pipeline:$_l/" "$d/view-issue.$2" > "$d/vi.new"; mv "$d/vi.new" "$d/view-issue.$2" ;;
  status) printf 'board %s %s\n' "$1" "$2" >> "$d/sent" ;;
  notify) printf 'notice %s %s\n' "$1" "$2" >> "$d/sent" ;;
  hooks) case "$2" in merged | issue-closed) printf 'event %s %s\n' "$2" "$4" >> "$d/sent" ;; esac ;;
esac
TALOS_stateful4Kd8Wn
CALLS="list-issues read-comments pr-closes-issue comment-issue close-issue status"
# pm_case <call>...: the next run merges PR 12 (issue 9, batch member 10), and
# after the merge those calls fail.
pm_case() {
  local _c
  reset_stubs; trusted_cfg; rm -f "$REC"
  for _c in $CALLS merge-pr label-issue notify hooks pr-state view-issue; do cp "$SANDBOX/stateful" "$STUB_DIR/hook.$_c"; done
  for _c in "$@"; do printf '7' > "$STUB_DIR/fail.$_c"; done
  : > "$STUB_DIR/real-post-merge"; : > "$STUB_DIR/sent"
  printf '9\n10\n' > "$STUB_DIR/open"; printf '10\n' > "$STUB_DIR/batch-members"
  issue9 pipeline:review; no_comments
  printf '{"number": 10, "labels": [{"name": "pipeline:review"}, {"name": "epic:7"}], "body": "Batched into: #9", "state": "open"}' > "$STUB_DIR/view-issue.10"
  printf 'merged\n' > "$STUB_DIR/pr-state.12"; printf 'closes' > "$STUB_DIR/pr-closes-issue"
  printf 'action=merge pr=12 issue=9\naction=wait reason=none\n' > "$STUB_DIR/next.seq"
}
sent() { sort "$STUB_DIR/sent"; }
each_once() {  # every comment, close, board move, notice and event of both issues
  local _i
  for _i in 9 10; do
    printf '%s\n' "comment $_i" "close $_i" "board $_i Done" "notice orchestrator #$_i" "notice merged #$_i" \
      "notice issue-closed #$_i" "event merged $_i" "event issue-closed $_i"
  done | sort
}
# after_merge: the post-merge of a merge that went through, without the run around
# it; next_run: what a later run does with the record it left.
after_merge() { record_file "$DEAD" 10; : > "$STUB_DIR/merged"; rm -f "$STUB_DIR/journal"; OUT="$(bash "$RUN" post-merge 12 9 2>"$ERR")"; }
next_run() { LEASE_RESET; rm -f "$STUB_DIR/journal"; OUT="$(bash "$RUN" post-merge 12 9 --record 2>"$ERR")"; }
# finish_runs: later runs until the record goes; _runs counts the post-merge too.
finish_runs() { _runs=1; while [ -f "$REC" ] && [ "$_runs" -lt 15 ]; do next_run; _runs=$((_runs + 1)); done; }
pm_case; heal_run
assert_eq "gone|$(each_once)" "$(rec_state)|$(sent)" "AC28 nothing fails: the record goes at once"
pm_case list-issues comment-issue; heal_run
assert_eq "kept|stop action=wait reason=none" "$(rec_state)|$(tail -n 1 <<< "$OUT")" "AC28 calls fail once after the merge: the record stays, the run goes on"
heal_run; heal_run
assert_eq "gone|$(each_once)" "$(rec_state)|$(sent)" "AC28 the next runs finish both issues, everything exactly once"
for _call in $CALLS; do
  pm_case "$_call"; after_merge
  assert_eq "kept|1" "$(rec_state)|$(grep -E '^checkout=' <<< "$OUT" | sort -u | grep -cE '=(kept|synced|returned)$')" "AC28 $_call fails once: the record stays, the checkout is returned"
  next_run
  assert_eq "gone|$(each_once)" "$(rec_state)|$(sent)" "AC28 $_call: the next run finishes both issues, everything exactly once"
  assert_not_contains "$(cat "$STUB_DIR/view-issue.9")" "pipeline:merged" "AC28 $_call: no label of a failed close is left"
done
pm_case $CALLS pr-state view-issue label-issue; after_merge; finish_runs
assert_eq "gone|$(each_once)" "$(rec_state)|$(sent)" "AC28 every call fails once: finished in the end, everything exactly once"
assert_eq "" "$(find "$STUB_DIR" -name 'fail.*')" "AC28 control: each of those calls did fail"
pm_case
printf 'if [ ! -e "$d/killed" ]; then : > "$d/killed"; kill -9 "$(cat "$d/post-merge.pid")"; exit 1; fi\n' > "$STUB_DIR/hook.close-issue"
cat "$SANDBOX/stateful" >> "$STUB_DIR/hook.close-issue"
heal_run
assert_eq "kept" "$(rec_state)" "AC28 a post-merge killed in its close leaves the record"
heal_run
assert_eq "gone|$(each_once)" "$(rec_state)|$(sent)" "AC28 a killed post-merge: the next run finishes, everything exactly once"
# Steps that do not apply: "Part of" closes nothing, no comments.header no comment.
pm_case; printf 'part-of' > "$STUB_DIR/pr-closes-issue"; after_merge
assert_eq "gone|2|0" "$(rec_state)|$(grep -c '^comment ' "$STUB_DIR/sent")|$(grep -c 'close' "$STUB_DIR/sent")" "AC28 a Part-of merge is finished with its comment, nothing closed"
pm_case; sed 's/"vcs"/"comments": {"header": ""}, "vcs"/' "$SANDBOX/talos.pipeline.json" > "$SANDBOX/cfg.new"; mv "$SANDBOX/cfg.new" "$SANDBOX/talos.pipeline.json"; after_merge
assert_eq "gone|$(each_once | grep -v '^comment')" "$(rec_state)|$(sent)" "AC28 with no comments.header the rest is done, the record goes"
# The status script says a move it could not make on stdout, with exit 0.
pm_case; printf 'talos:board-unverified project=1\n' > "$STUB_DIR/status"; after_merge
assert_eq "kept|1" "$(rec_state)|$(grep -c '^warn reason=board-failed issue=9' <<< "$OUT")" "AC28 an unverified board move keeps the record"
# Closed by the first try, reopened by a person before the next run.
pm_case status; after_merge
printf '9\n' >> "$STUB_DIR/open"; next_run
assert_eq "gone|1|0" "$(rec_state)|$(grep -c '^close 9$' "$STUB_DIR/sent")|$(grep -c '^board 9 ' "$STUB_DIR/sent")" \
  "AC28 an issue reopened meanwhile is not closed or moved again"

# AC29: a call that never works. A required one keeps the record, the board is
# given up after three runs, a notice is tried once.
pm_case comment-issue; : > "$STUB_DIR/always"; after_merge; next_run; next_run; next_run
assert_eq "kept|" "$(rec_state)|$(sent)" "AC29 the comment never goes out: the record stays, nothing is closed, moved or sent"
pm_case status; : > "$STUB_DIR/always"; after_merge; finish_runs
assert_eq "3|$(each_once | grep -v '^board')" "$_runs|$(sent)" "AC29 the board never works: given up after three runs, the rest exactly once"
pm_case notify; : > "$STUB_DIR/always"; after_merge
assert_eq "gone|6" "$(rec_state)|$(journal | grep -c '^notify ')" "AC29 the notices never work: each is tried once and the record goes"
reset_stubs; trusted_cfg; issue9 pipeline:review; no_comments

# AC27: the record cannot be written: no merge-pr, in `run` and in `queue run`.
# unwritable <on|off>: a file where the records' directory goes.
unwritable() {
  rm -rf "${SANDBOX:?}/.git/talos/merging"
  [ "$1" = off ] || : > "$SANDBOX/.git/talos/merging"
}
unwritable on
printf 'action=merge pr=12 issue=9\n' > "$STUB_DIR/next.seq"
heal_run
assert_eq "1|stop reason=merge-record-failed|0" "$RC|$OUT|$(journal | grep -c '^vcs merge-pr ')" "AC27 run: no record, no merge"
unwritable off
printf '4' > "$STUB_DIR/batch-members.rc"; rm -f "$STUB_DIR/next.count"
heal_run
assert_eq "1|stop reason=merge-record-failed|0" "$RC|$OUT|$(journal | grep -c '^vcs merge-pr ')" "AC27 run: batch members that cannot be read, no merge"
rm -f "$STUB_DIR/batch-members.rc"
unwritable on
# One queued PR for `queue run`, on a bare origin.
git init -q --bare "$SANDBOX/origin.git"
git -C "$SANDBOX" remote set-url origin "$SANDBOX/origin.git"
git -C "$SANDBOX" checkout -q -b feat/issue-9-q main
git -C "$SANDBOX" commit -q --allow-empty -m queued
QHEAD="$(git -C "$SANDBOX" rev-parse HEAD)"
git -C "$SANDBOX" push -q origin main feat/issue-9-q
git -C "$SANDBOX" checkout -q main
printf '%s' "$QHEAD" > "$STUB_DIR/pr-head.12"
printf '{"comments": [{"author": {"login": "bot"}, "body": "queue: base=main head=%s eligible=2026-11-01T00:00:01Z\\n\\n<!-- talos:queue -->"}]}' \
  "$QHEAD" > "$STUB_DIR/read-comments.12"
printf '{"number": 12, "headRefName": "feat/issue-9-q", "baseRefName": "main", "labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
export LIST_PRS='[{"number": 12, "baseRefName": "main", "headRefName": "feat/issue-9-q", "isCrossRepository": false}]'
cfg_json '{"vcs": {"provider": "github"}, "markers": {"trusted_authors": ["bot"]}, "base_branch": "main", "merge": {"queue": "talos", "queue_batch": 1, "queue_retry": 0, "queue_timeout_s": 30, "method": "squash"}}'
queue_run() { rm -f "$STUB_DIR/journal"; OUT="$(TALOS_RETRY_SLEEP_SCALE=0 bash "$RUN" queue run < /dev/null 2>"$ERR")"; }
queue_run
assert_eq "verdict=block|1|0" "$(head -n 1 <<< "$OUT")|$(grep -c '^reason=merge-record-failed' <<< "$OUT")|$(journal | grep -c '^vcs merge-pr ')" \
  "AC27 queue run: no record, no merge"
unwritable off
printf 'cp "$(git rev-parse --git-common-dir)/talos/merging/pr-12" "$d/record.seen"\n' > "$STUB_DIR/hook.merge-pr"
queue_run
assert_eq "1|12 9 $QHEAD" "$(journal | grep -c '^vcs merge-pr ')|$(cut -d' ' -f1-3 "$STUB_DIR/record.seen" 2>/dev/null)" \
  "AC27 control: the same queue pass writes the record and merges"
unset LIST_ISSUES LIST_PRS

finish
