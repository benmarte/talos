#!/usr/bin/env bash
# test-run-lane-claim.sh -- `talos.sh run --lane auto|<dir>` (#1217): a run claims a
# marked lane home (`.talos-lane-home`) with an atomic `.talos-lane-claim` file
# (`pid=<pid> host=<host> started=<utc>`), `cd`s into it and runs there; no free
# lane is `stop action=wait reason=no-free-lane` (exit 0) before any `next`.
#   AC1 concurrent starts take different homes; the fourth start finds none free
#   AC2 a dead pid on this host is reclaimed; another host's claim never is
#   AC3 a lane home with uncommitted tracked changes, or a checkout of another
#       repo (neither the same git common dir nor the same origin URL), is
#       skipped, named on stderr
#   AC4 the claim goes on a normal exit, on SIGTERM and on `run --stop`, and the
#       image the run execs after a merge still holds it
# The fixture is talos-run-sections.sh's part 0 (stubbed providers). `next` is
# stubbed too: $GS/talos.sh is a wrapper that answers `next` from
# $STUB_DIR/next.seq (one line per call, the last line repeats) and `gate` /
# `post-merge` from canned lines, and hands every other verb to the real script.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
# The stubbed hooks read stdin: a run here never inherits the caller's.
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_lanewrapK7qXv2Mn'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    printf 'next cwd=%s claim=%s\n' "$(pwd -P)" "$(cat .talos-lane-claim 2>/dev/null)" >> "$d/journal"
    if [ -f "$d/next.block" ]; then
      i=0
      while [ ! -e "$d/release" ] && [ "$i" -lt 600 ]; do sleep 0.1; i=$((i + 1)); done
    fi
    n="$(cat "$d/next.count" 2>/dev/null || echo 0)"; n=$((n + 1)); printf '%s' "$n" > "$d/next.count"
    line="$(sed -n "${n}p" "$d/next.seq")"
    [ -n "$line" ] || line="$(tail -n 1 "$d/next.seq")"
    printf '%s\n' "$line"
    exit 0 ;;
  gate)
    # The merge gate also hands the driver the PR and issue labels on fd 9.
    printf '%s\0%s\0' '' 'pipeline:ready' >&9 || exit 1
    printf 'verdict=merge\nci_runs=1\n'; exit 0 ;;
  post-merge) printf 'checkout=returned\n'; exit 0 ;;
  run)
    printf 'run pid=%s args=%s claim=%s\n' "$$" "$*" "$(cat .talos-lane-claim 2>/dev/null)" >> "$d/runs" ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_lanewrapK7qXv2Mn

HOST="$(python3 -I -c 'import socket; print(socket.gethostname())')"
LANES="$SANDBOX/lanes"

# lanes_fixture <n>: <n> marked lane homes lane1..lane<n>, each a clean checkout
# with one tracked file; run.lanes_dir points at their parent.
lanes_fixture() {
  local _i
  reset_stubs; LEASE_RESET
  rm -rf "${LANES:?}"; mkdir -p "$LANES"
  for _i in $(seq 1 "$1"); do
    mkdir -p "$LANES/lane$_i"
    git -C "$LANES/lane$_i" init -q
    git -C "$LANES/lane$_i" config user.name talos-test
    git -C "$LANES/lane$_i" config user.email test@talos.invalid
    # A clone of the sandbox repo: the same origin (helpers.sh make_sandbox).
    git -C "$LANES/lane$_i" remote add origin git@github.com:acme/widget.git
    printf 'x\n' > "$LANES/lane$_i/tracked.txt"
    git -C "$LANES/lane$_i" add tracked.txt
    git -C "$LANES/lane$_i" commit -q -m init
    : > "$LANES/lane$_i/.talos-lane-home"
  done
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "run": {"lanes_dir": "'"$LANES"'"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
  printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
}
lane() { (cd "$LANES/lane$1" && pwd -P); }
claims() { find "$LANES" -maxdepth 2 -name .talos-lane-claim 2>/dev/null | wc -l | tr -d ' '; }
next_count() { grep -c '^next ' "$STUB_DIR/journal" 2>/dev/null; }
# wait_for <seconds> <command...>: poll every 0.1 s until the command succeeds.
wait_for() {
  local _n=$(( $1 * 10 )); shift
  while [ "$_n" -gt 0 ]; do "$@" && return 0; sleep 0.1; _n=$((_n - 1)); done
  return 1
}
claims_are() { [ "$(claims)" = "$1" ]; }
# reap <pid> <seconds>: wait for a background run to end (KILL it past the bound),
# its exit status in RC.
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
dead_pid() { ( : ) & local _p=$!; wait "$_p" 2>/dev/null; printf '%s' "$_p"; }

# ── AC1: concurrent starts take different homes; a fourth finds none ─────────
lanes_fixture 3
: > "$STUB_DIR/next.block"
bash "$RUN" run --lane auto > "$SANDBOX/out.a" 2> "$SANDBOX/err.a" & PA=$!
bash "$RUN" run --lane auto > "$SANDBOX/out.b" 2> "$SANDBOX/err.b" & PB=$!
wait_for 15 claims_are 2
assert_eq "2" "$(claims)" "AC1 two concurrent --lane auto starts each hold a claim"
_pids="$(cat "$LANES"/lane*/.talos-lane-claim 2>/dev/null | sed -n 's/^pid=\([0-9]*\) .*/\1/p' | sort -u | tr '\n' ' ')"
assert_eq "2" "$(printf '%s' "$_pids" | wc -w | tr -d ' ')" "AC1 the two claims are in two different homes, one per run"
bash "$RUN" run --lane auto > "$SANDBOX/out.c" 2> "$SANDBOX/err.c" & PC=$!
wait_for 15 claims_are 3
assert_eq "3" "$(claims)" "AC1 a third start takes the remaining home"
# The three runs are all inside their (blocked) next before the fourth starts.
next_count_is() { [ "$(next_count)" = "$1" ]; }
wait_for 15 next_count_is 3
_nc="$(next_count)"
rn --lane auto
assert_eq "0" "$RC" "AC1 a fourth start exits 0"
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC1 a fourth start answers action=wait reason=no-free-lane"
assert_eq "$_nc" "$(next_count)" "AC1 the fourth start runs no next"
: > "$STUB_DIR/release"
reap "$PA" 30; reap "$PB" 30; reap "$PC" 30
assert_eq "0" "$(claims)" "AC1 every claim is released when the three runs end"
# --lane <dir> held by a live driver is no free lane either.
lanes_fixture 1
start_live_holder _hp
printf 'pid=%s host=%s started=2026-01-01T00:00:00Z\n' "$_hp" "$HOST" > "$LANES/lane1/.talos-lane-claim"
rn --lane "$LANES/lane1"
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC1 --lane <dir> held by a live driver answers no-free-lane"
stop_live_holder "$_hp"
rn --lane "$SANDBOX/no-such-dir"
assert_eq "2" "$RC" "AC1 a --lane value that is neither auto nor a directory is usage (exit 2)"

# ── AC2: a dead pid on this host is reclaimed; another host never is ─────────
lanes_fixture 2
printf 'pid=%s host=%s started=2026-01-01T00:00:00Z\n' "$(dead_pid)" "$HOST" > "$LANES/lane1/.talos-lane-claim"
rn --lane auto
assert_eq "0" "$RC" "AC2 the run over a stale claim exits 0"
assert_contains "$(journal)" "next cwd=$(lane 1) claim=pid=" "AC2 a claim whose pid is dead on this host is reclaimed: the run works in that home"
lanes_fixture 2
printf 'pid=1 host=another-host.invalid started=2026-01-01T00:00:00Z\n' > "$LANES/lane1/.talos-lane-claim"
_other="$(cat "$LANES/lane1/.talos-lane-claim")"
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 2) " "AC2 a claim from another host is skipped: the run takes the next home"
assert_eq "$_other" "$(cat "$LANES/lane1/.talos-lane-claim" 2>/dev/null)" "AC2 the other host's claim is never reclaimed or touched"
lanes_fixture 1
printf 'pid=%s host=another-host.invalid started=2026-01-01T00:00:00Z\n' "$(dead_pid)" > "$LANES/lane1/.talos-lane-claim"
rn --lane auto
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC2 another host's claim with a dead pid still holds its home"

# ── AC3: a dirty lane home is skipped, named on stderr ──────────────────────
lanes_fixture 2
printf 'changed\n' > "$LANES/lane1/tracked.txt"
rn --lane auto
assert_eq "1" "$(grep -c "lane skip $(lane 1) reason=dirty" "$ERR")" "AC3 one stderr line names the dirty lane home"
assert_contains "$(journal)" "next cwd=$(lane 2) " "AC3 a later candidate is claimed"
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC3 the dirty home gets no claim"
# An untracked file alone is not dirty.
lanes_fixture 1
printf 'u\n' > "$LANES/lane1/untracked.txt"
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 1) " "AC3 an untracked file alone does not skip a home"

# A home that is a checkout of another repo (another origin, or none, and its own
# git dir) is skipped with one stderr line, under auto and under --lane <dir>.
lanes_fixture 3
git -C "$LANES/lane1" remote set-url origin git@github.com:other/repo.git
git -C "$LANES/lane2" remote remove origin
rn --lane auto
assert_eq "1" "$(grep -c "lane skip $(lane 1) reason=other-repo" "$ERR")" "AC3 a home of another repo (other origin) is skipped, named on stderr"
assert_eq "1" "$(grep -c "lane skip $(lane 2) reason=other-repo" "$ERR")" "AC3 a home of another repo (no origin, own git dir) is skipped, named on stderr"
assert_contains "$(journal)" "next cwd=$(lane 3) " "AC3 the home of this repo after them is claimed"
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC3 the other-origin home gets no claim"
assert_file_absent "$LANES/lane2/.talos-lane-claim" "AC3 the no-origin home gets no claim"
lanes_fixture 1
git -C "$LANES/lane1" remote set-url origin git@github.com:other/repo.git
rn --lane "$LANES/lane1"
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC3 --lane <dir> of another repo answers no-free-lane"
assert_eq "1" "$(grep -c "lane skip $(lane 1) reason=other-repo" "$ERR")" "AC3 --lane <dir> of another repo is named on stderr"
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC3 --lane <dir> of another repo gets no claim"
assert_eq "0" "$(journal | grep -c '^next ')" "AC3 --lane <dir> of another repo runs no next"

# ── AC4: the claim's life ───────────────────────────────────────────────────
# A normal exit.
lanes_fixture 1
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 1) claim=pid=" "AC4 the run held the claim while it worked"
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC4 the claim is gone after a normal exit"
# SIGTERM, during a wait-retry sleep (TALOS_RETRY_SLEEP_SCALE=1: real 1 s ticks).
lanes_fixture 1
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.t" 2> "$SANDBOX/err.t" & PT=$!
wait_for 15 grep -q 'wait-retry sleep=' "$SANDBOX/err.t"
assert_file_exists "$LANES/lane1/.talos-lane-claim" "AC4 the sleeping run holds its claim"
kill -TERM "$PT" 2>/dev/null
reap "$PT" 15
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC4 the claim is gone after SIGTERM"
# run --stop, during the same sleep.
lanes_fixture 1
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.s" 2> "$SANDBOX/err.s" & PS=$!
wait_for 15 grep -q 'wait-retry sleep=' "$SANDBOX/err.s"
(cd "$LANES/lane1" && bash "$RUN" run --stop > /dev/null 2>&1)
reap "$PS" 15
assert_contains "$(cat "$SANDBOX/out.s")" "stop reason=stop-requested" "AC4 run --stop ends the lane run"
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC4 the claim is gone after run --stop"
# The exec after a merge keeps the claim: the untargeted run merges PR 12, execs
# $SCRIPT_DIR/talos.sh (the wrapper journals each `run` image) and goes on.
lanes_fixture 1
printf 'action=merge pr=12 issue=9\naction=wait reason=none\n' > "$STUB_DIR/next.seq"
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
bash "$RUN" run --lane auto --max-iterations 3 > "$SANDBOX/out.m" 2> "$SANDBOX/err.m" & PM=$!
reap "$PM" 60
assert_contains "$(cat "$SANDBOX/out.m")" "merged=pr=12" "AC4 the run merged and went on"
_cont="$(grep 'args=run --max-iterations 3 ' "$STUB_DIR/runs" 2>/dev/null | tail -n 1)"
assert_contains "$_cont" "run pid=$PM args=run --max-iterations 3 claim=pid=$PM host=$HOST " \
  "AC4 the image exec'd after the merge has the run's pid and still holds the same claim"
assert_contains "$(journal | grep '^next ' | tail -n 1)" "claim=pid=$PM host=$HOST " "AC4 the pass after the merge works under the same claim"
assert_file_absent "$LANES/lane1/.talos-lane-claim" "AC4 the claim is released when the continued run ends"

# ── #1687 AC11/AC12: a lane a dead run left dirty ────────────────────────────
# What may be saved is the PR gate's rule: the real script answers it.
{ printf '%s\n' '#!/usr/bin/env bash' "[ \"\$1\" != forbidden-files-judge ] || exec bash '$TALOS_ROOT/scripts/pipeline-vcs.sh' \"\$@\""; cat "$GS/pipeline-vcs.sh"; } > "$SANDBOX/vcs-stub"
mv "$SANDBOX/vcs-stub" "$GS/pipeline-vcs.sh"
# leave_dirty <checkout> [<branch>]: an uncommitted tracked change, on <branch>.
leave_dirty() {
  [ -z "${2:-}" ] || git -C "$1" checkout -q -b "$2"
  printf 'unfinished\n' > "$1/tracked.txt"
}
saved() { git -C "$1" show refs/talos/wip/9/developer:tracked.txt 2>/dev/null; }

lanes_fixture 1
git -C "$LANES/lane1" update-ref refs/remotes/origin/main HEAD
leave_dirty "$LANES/lane1" fix/issue-9-x
printf 'pid=%s host=%s started=2026-01-01T00:00:00Z\n' "$(dead_pid)" "$HOST" > "$LANES/lane1/.talos-lane-claim"
rn --lane auto --issue 7
assert_contains "$(journal)" "next cwd=$(lane 1) " "AC11 the dirty lane of a dead run is claimed for issue 7" "$(cat "$ERR")"
assert_eq "unfinished" "$(saved "$LANES/lane1")" "AC11 issue 9's work is under its ref"
assert_contains "$(cat "$ERR")" "issue=9 ref=refs/talos/wip/9/developer" "AC11 one stderr line names the issue and the ref"
assert_file_exists "$LANES/lane1/.talos-lane-home" "AC11 the lane keeps its marker"

# AC11 a live run with no claim (no --lane) keeps its home and its work.
lanes_fixture 1
git -C "$LANES/lane1" update-ref refs/remotes/origin/main HEAD
leave_dirty "$LANES/lane1" fix/issue-9-x
bash -c 'sleep 60; :' talos.sh run & LIVE=$!
mkdir -p "$LANES/lane1/.git/talos/runs"
_key="$(printf '%s' "$(lane 1)" | python3 -I -c 'import hashlib,sys; print(hashlib.sha1(sys.stdin.buffer.read()).hexdigest()[:12])')"
printf '%s %s\n' "$LIVE" "$LIVE" > "$LANES/lane1/.git/talos/runs/$_key.pid"
rn --lane auto
kill "$LIVE" 2>/dev/null; wait "$LIVE" 2>/dev/null
assert_contains "$(cat "$ERR")" "no-free-lane path=$(lane 1) reason=claimed pid=$LIVE " "AC11 a live run without a claim holds its lane"
assert_eq "|fix/issue-9-x" "$(saved "$LANES/lane1")|$(git -C "$LANES/lane1" symbolic-ref -q --short HEAD)" "AC11 its work stays where it is"

# AC12 nothing can be saved: one line per lane, then the stop.
lanes_fixture 4
leave_dirty "$LANES/lane1"
leave_dirty "$LANES/lane2" fix/issue-9-x          # no origin/main: nowhere to go
# A real conflicting rebase: HEAD is detached, and `stash push` refuses it.
git -C "$LANES/lane3" checkout -q -b other
printf 'theirs\n' > "$LANES/lane3/tracked.txt"; git -C "$LANES/lane3" commit -qam theirs
git -C "$LANES/lane3" checkout -q -b fix/issue-9-x HEAD~1
printf 'mine\n' > "$LANES/lane3/tracked.txt"; git -C "$LANES/lane3" commit -qam mine
git -C "$LANES/lane3" rebase -q other >/dev/null 2>&1
[ "$(id -u)" -eq 0 ] || chmod 555 "$LANES/lane4"   # the claim file cannot be made
rn --lane auto
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC12 the run stops no-free-lane" "$(cat "$ERR")"
for _case in "1|dirty|git -C $(lane 1) stash push" "2|unsaved: origin/main is unknown|git -C $(lane 2) stash push" \
  "3|dirty|git -C $(lane 3) rebase --abort" "4|unclaimable: Permission denied|chmod u+rwx $(lane 4)"; do
  IFS='|' read -r _i _why _free <<<"$_case"
  [ "$_i" != 4 ] || [ "$(id -u)" -ne 0 ] || continue
  assert_contains "$(cat "$ERR")" "no-free-lane path=$(lane "$_i") reason=$_why free=$_free" \
    "AC12 lane$_i: its path, why it is not free and the command that frees it"
done
chmod 755 "$LANES/lane4"

# AC11 the driver's own checkout, without --lane: saved before the first dispatch.
reset_stubs; LEASE_RESET; base_cfg
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
printf '/*\n' >> "$SANDBOX/.git/info/exclude"
printf 'x\n' > "$SANDBOX/tracked.txt"
git -C "$SANDBOX" add -f tracked.txt && git -C "$SANDBOX" commit -qm tracked
git -C "$SANDBOX" update-ref refs/remotes/origin/main HEAD
leave_dirty "$SANDBOX" fix/issue-9-x
rn --issue 7
assert_eq "unfinished" "$(saved "$SANDBOX")" "AC11 the driver's checkout: issue 9's work is under its ref" "$(cat "$ERR")"
assert_eq "" "$(git -C "$SANDBOX" status --porcelain --untracked-files=no)" "AC11 the driver's checkout is clean"

finish
