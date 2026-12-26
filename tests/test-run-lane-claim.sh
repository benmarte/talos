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
  # Rescue fixtures create origin/main regardless of the host's init.defaultBranch.
  cfg_json '{"vcs": {"provider": "github"}, "base_branch": "main", "issues": {"max_parallel": 1}, "run": {"lanes_dir": "'"$LANES"'"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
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
# its exit status in RC, and in REAP whether it ended by itself.
REAP="foreground run"
reap() {
  local _n=$(( $2 * 10 )) _st
  REAP="pid $1 ended by itself"
  while [ "$_n" -gt 0 ]; do
    _st="$(ps -o stat= -p "$1" 2>/dev/null)"
    case "$_st" in '' | Z*) break ;; esac
    sleep 0.1; _n=$((_n - 1))
  done
  [ "$_n" -gt 0 ] || { REAP="pid $1 KILLED BY THE FIXTURE after $2 s"; kill -KILL "$1" 2>/dev/null; }
  wait "$1" 2>/dev/null; RC=$?
}
# claim_gone <claim> <label> <stderr file>: the claim is absent. A failure says how
# the run ended (RC, REAP), and compares the claim with its process as it is now.
claim_gone() {
  local _p
  if [ ! -e "$1" ]; then pass "$2"; return 0; fi
  _p="$(sed -n 's/^pid=\([0-9]*\) .*/\1/p' "$1" 2>/dev/null)"
  fail "$2" "claim still there: $(cat "$1" 2>/dev/null)
rc=$RC end=$REAP
pid now: $(LC_ALL=C TZ=UTC0 ps -o pid=,pgid=,stat=,lstart=,command= -p "${_p:-0}" 2>/dev/null || echo none)
boot id: $(cat /proc/sys/kernel/random/boot_id 2>/dev/null || echo none)
stderr: $(tail -n 20 "$3" 2>/dev/null)"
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
assert_contains "$(cat "$ERR")" "reason=held pid=1 host=another-host.invalid" "AC20 a foreign claim is named even with a free sibling"
lanes_fixture 2
printf '\377' > "$LANES/lane1/.talos-lane-claim"
touch -t 200001010000 "$LANES/lane1/.talos-lane-claim"
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 2) " "AC20 unreadable ownership is not proof of death at any age"
assert_contains "$(cat "$ERR")" 'reason=held pid=unknown host=unknown' "AC20 an unreadable claim is identified"
lanes_fixture 1
printf 'pid=%s host=%s pgid=%s birth=20000101000000\n' "$$" "$HOST" "$$" > "$LANES/lane1/.talos-lane-claim"
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 1) " "AC22 an unrelated live process reusing the leader's PID does not own the lane"
assert_contains "$(journal)" " pgid=" "AC22 new claims record the process group"
assert_contains "$(journal)" " birth=" "AC22 new claims record the driver's process start"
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
REAP="foreground run"
rn --lane auto
assert_eq "0" "$RC" "AC4 the normal run exits successfully" "$(cat "$ERR")"
assert_contains "$(journal)" "next cwd=$(lane 1) claim=pid=" "AC4 the run held the claim while it worked"
claim_gone "$LANES/lane1/.talos-lane-claim" "AC4 the claim is gone after a normal exit" "$ERR"
# SIGTERM, during a wait-retry sleep (TALOS_RETRY_SLEEP_SCALE=1: real 1 s ticks).
lanes_fixture 1
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.t" 2> "$SANDBOX/err.t" & PT=$!
wait_for 15 grep -q 'wait-retry sleep=' "$SANDBOX/err.t"
assert_file_exists "$LANES/lane1/.talos-lane-claim" "AC4 the sleeping run holds its claim"
kill -TERM "$PT" 2>/dev/null
reap "$PT" 15
claim_gone "$LANES/lane1/.talos-lane-claim" "AC4 the claim is gone after SIGTERM" "$SANDBOX/err.t"
# run --stop, during the same sleep.
lanes_fixture 1
printf 'action=wait reason=cap\n' > "$STUB_DIR/next.seq"
TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --lane auto --wait-retry > "$SANDBOX/out.s" 2> "$SANDBOX/err.s" & PS=$!
wait_for 15 grep -q 'wait-retry sleep=' "$SANDBOX/err.s"
(cd "$LANES/lane1" && bash "$RUN" run --stop > /dev/null 2>&1)
reap "$PS" 15
assert_contains "$(cat "$SANDBOX/out.s")" "stop reason=stop-requested" "AC4 run --stop ends the lane run"
claim_gone "$LANES/lane1/.talos-lane-claim" "AC4 the claim is gone after run --stop" "$SANDBOX/err.s"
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
claim_gone "$LANES/lane1/.talos-lane-claim" "AC4 the claim is released when the continued run ends" "$SANDBOX/err.m"

# ── A clock that moves: ps gives one process another start time on every read ──
# On Linux ps derives lstart from the wall clock. This ps answers every lstart
# read with a new second and hands everything else to the real one.
DRIFT="$SANDBOX/drift"; mkdir -p "$DRIFT"
cat > "$DRIFT/ps" <<DRIFT_PS
#!/usr/bin/env bash
case " \$* " in
  *" lstart= "*)
    printf x >> "$DRIFT/reads"
    n="\$(wc -c < "$DRIFT/reads" | tr -d ' ')"
    printf 'Sat Jan  3 10:%02d:%02d 2026\n' "\$((n / 60 % 60))" "\$((n % 60))"
    exit 0 ;;
esac
exec "$(command -v ps)" "\$@"
DRIFT_PS
chmod +x "$DRIFT/ps"
BOOT="$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)"
CLAIM="$LANES/lane1/.talos-lane-claim"
# drift_end <stderr file> <label>: with /proc the claim is released. Without it the
# claim cannot be shown to be the run's own: it is kept, named, and freed later.
drift_end() {
  if [ -n "$BOOT" ]; then
    claim_gone "$CLAIM" "clock: $2: the claim is released" "$1"
  else
    assert_file_exists "$CLAIM" "clock: $2: with ps alone the unproven claim is kept"
    assert_contains "$(cat "$1")" "talos: lane claim kept why=birth-differs " "clock: $2: and stderr says so"
  fi
}

lanes_fixture 1
: > "$STUB_DIR/next.block"
PATH="$DRIFT:$PATH" bash "$RUN" run --lane auto > "$SANDBOX/out.d" 2> "$SANDBOX/err.d" & PD=$!
wait_for 15 next_count_is 1
_held="$(cat "$CLAIM" 2>/dev/null)"
[ -z "$BOOT" ] || assert_contains "$_held" " birth=$BOOT/" "clock: the claim records the boot id and the start ticks"
PATH="$DRIFT:$PATH" bash "$RUN" run --lane auto > "$SANDBOX/out.d2" 2> "$SANDBOX/err.d2" & PD2=$!
# A second run that took the home would block in its next: let both go.
wait_for 15 grep -q '^stop ' "$SANDBOX/out.d2"
assert_eq "stop action=wait reason=no-free-lane" "$(cat "$SANDBOX/out.d2")" "clock: a live run's home is not taken by a second run"
assert_eq "pid=$PD|$_held" "${_held%% *}|$(cat "$CLAIM" 2>/dev/null)" "clock: and its claim is unchanged"
: > "$STUB_DIR/release"
reap "$PD2" 30
reap "$PD" 30
assert_eq "0" "$RC" "clock: the run exits successfully ($REAP)"
drift_end "$SANDBOX/err.d" "normal exit"
: > "$STUB_DIR/journal"   # only the next run's lines count
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 1) claim=pid=" "clock: the home is free for the next run" "$(cat "$ERR")"

# Across the exec after a merge.
lanes_fixture 1
printf 'action=merge pr=12 issue=9\naction=wait reason=none\n' > "$STUB_DIR/next.seq"
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
PATH="$DRIFT:$PATH" bash "$RUN" run --lane auto --max-iterations 3 > "$SANDBOX/out.d" 2> "$SANDBOX/err.d" & PD=$!
reap "$PD" 60
assert_contains "$(cat "$SANDBOX/out.d")" "merged=pr=12" "clock: the run merged and went on ($REAP, rc=$RC)"
[ -z "$BOOT" ] || assert_eq "1" "$(journal | sed -n 's/^next .* claim=//p' | sort -u | wc -l | tr -d ' ')" \
  "clock: the image after the merge adopts the same claim"
drift_end "$SANDBOX/err.d" "end of the continued run"

# claim_line <pid> <birth>: a claim of that process, leader of its group.
claim_line() { printf 'pid=%s host=%s started=2026-01-01T00:00:00Z pgid=%s birth=%s\n' "$1" "$HOST" "$1" "$2" > "$CLAIM"; }

# A claim of an older Talos holds a ps time. Another time alone frees nothing
# while the process is a run; the process of AC22 above is none, and does.
lanes_fixture 1
set -m
bash -c 'sleep 60; :' talos.sh run >/dev/null 2>&1 & LIVE=$!
set +m
claim_line "$LIVE" 20000101000000
rn --lane auto
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "clock: an older claim of a live run holds its home when the ps time moved"
# A birth in no known form proves nothing, whatever the process is.
claim_line "$$" "not-a-birth"
rn --lane auto
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "clock: a live pid with a birth that cannot be read holds the home"
# The /proc form: other ticks are another process, and without /proc unknown.
claim_line "$$" "${BOOT:-00000000-0000-0000-0000-000000000000}/1"
rn --lane auto
if [ -n "$BOOT" ]; then
  assert_contains "$(journal)" "next cwd=$(lane 1) " "clock: other start ticks prove the pid was reused"
else
  assert_eq "stop action=wait reason=no-free-lane" "$OUT" "clock: a /proc birth holds the home where there is no /proc"
fi
kill -TERM -- "-$LIVE" 2>/dev/null; wait "$LIVE" 2>/dev/null

# The /proc form on any host: release with a fixed answer in place of /proc's,
# while ps drifts. Only the same boot and ticks release the claim.
lanes_fixture 1
_id=0f0e0d0c-1111-2222-3333-444455556666
# release_as <birth now>: this shell's release, as a process born then.
release_as() {
  ( . "$GS/pipeline-lanes.sh"
    PATH="$DRIFT:$PATH" python3 -I -c "$_TALOS_INUSE_PY
def stage_birth(p):
    return '$1' or ps_birth(p)
$_TALOS_LANE_PY" release "$$" "$LANES/lane1" ) 2> "$ERR"
}
for _now in "$_id/43" "1$_id/42" "1${_id#0}/42" ""; do
  claim_line "$$" "$_id/42"
  release_as "$_now"
  assert_file_exists "$CLAIM" "clock: a release as birth '$_now' leaves the claim of $_id/42"
  assert_contains "$(cat "$ERR")" "talos: lane claim kept why=birth-differs saved=$_id/42 " "clock: and '$_now' is reported"
done
RC=0 REAP="release only"
release_as "$_id/42"
claim_gone "$CLAIM" "clock: the same boot id and ticks release it" "$ERR"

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
# Root can write through mode 0555. Omit the permission-only candidate
# there, otherwise it would be free and the three recovery checks never run.
if [ "$(id -u)" -eq 0 ]; then
  rm "$LANES/lane4/.talos-lane-home"
else
  chmod 555 "$LANES/lane4"
fi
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

# ── #1687 AC11: in use is the run's whole process group, unknown is in use ────
# orphan_group: a process group whose leader, the driver, is dead and whose
# member, its agent, is alive. The group id is in GRP.
orphan_group() {
  set -m
  bash -c 'sleep 60 >/dev/null 2>&1 & exit 0' & GRP=$!
  set +m
  wait "$GRP" 2>/dev/null
}
record_of() {  # <checkout>: its run record
  printf '%s/.git/talos/runs/%s.pid' "$1" \
    "$(printf '%s' "$(cd "$1" && pwd -P)" | python3 -I -c 'import hashlib,sys; print(hashlib.sha1(sys.stdin.buffer.read()).hexdigest()[:12])')"
}
record() { mkdir -p "$1/.git/talos/runs"; printf '%s\n' "$2" > "$(record_of "$1")"; }

lanes_fixture 1
orphan_group
printf 'pid=%s host=%s pgid=%s birth=20000101000000\n' "$GRP" "$HOST" "$GRP" > "$LANES/lane1/.talos-lane-claim"
rn --lane "$LANES/lane1"
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC21 a surviving group holds the claim even without a run record"
kill -TERM -- "-$GRP" 2>/dev/null
group_gone() { ! kill -0 -- "-$GRP" 2>/dev/null; }
wait_for 5 group_gone
rn --lane "$LANES/lane1"
assert_contains "$(journal)" "next cwd=$(lane 1) " "AC21 the lane becomes available when the group exits"

lanes_fixture 3
# With no origin/main in the driver's repository, no lane can be created: the
# run has these homes or none.
_base="$(git -C "$SANDBOX" rev-parse refs/remotes/origin/main)"
git -C "$SANDBOX" update-ref -d refs/remotes/origin/main
git -C "$LANES/lane1" update-ref refs/remotes/origin/main HEAD
leave_dirty "$LANES/lane1" fix/issue-9-x
orphan_group
record "$LANES/lane1" "$GRP $GRP"
record "$LANES/lane2" "$GRP $GRP"                 # clean, its agent not yet writing
record "$LANES/lane3" "not a record"
printf 'pid=%s host=%s started=2026-01-01T00:00:00Z\n' "$(dead_pid)" "$HOST" > "$LANES/lane1/.talos-lane-claim"
rn --lane auto
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "AC11 a dead driver with a live agent holds its lane" "$(cat "$ERR")"
for _i in 1 2; do
  assert_contains "$(cat "$ERR")" "no-free-lane path=$(lane "$_i") reason=claimed pgid=$GRP free=inspect it first (it may not belong to Talos): pgrep -l -g $GRP" \
    "AC11 lane$_i: the live group is named, with how to look at it"
done
assert_contains "$(cat "$ERR")" "no-free-lane path=$(lane 3) reason=claimed: its run record cannot be read free=rm " \
  "AC11 a run record that cannot be read is in use"
assert_eq "|fix/issue-9-x" "$(saved "$LANES/lane1")|$(git -C "$LANES/lane1" symbolic-ref -q --short HEAD)" "AC11 its work stays where it is"
(cd "$LANES/lane1" && bash "$RUN" run --stop --now >/dev/null 2>&1)
assert_file_exists "$(record_of "$LANES/lane1")" "AC11 run --stop --now keeps the record while the group lives"

# The driver's own checkout: no run starts while another run or its agent uses
# it, however often one is started, so the record that says so stays.
reset_stubs; LEASE_RESET; base_cfg
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
git -C "$SANDBOX" update-ref refs/remotes/origin/main "$_base"
git -C "$SANDBOX" checkout -qf -B fix/issue-9-y refs/remotes/origin/main
git -C "$SANDBOX" update-ref -d refs/talos/wip/9/developer
printf 'unfinished\n' > "$SANDBOX/tracked.txt"
bash -c 'sleep 60; :' talos.sh run & LIVE=$!
for _case in "pid=$LIVE|$LIVE $LIVE" "pgid=$GRP|$GRP $GRP"; do
  IFS='|' read -r _who _rec <<<"$_case"
  record "$SANDBOX" "$_rec"
  for _n in second third; do
    rn --issue 7
    assert_eq "stop action=wait reason=checkout-in-use" "$OUT" "AC11 $_who: a $_n run does not start" "$(cat "$ERR")"
  done
  assert_contains "$(cat "$ERR")" "checkout-in-use path=$(cd "$SANDBOX" && pwd) reason=claimed $_who" "AC11 $_who: it names the holder"
  assert_eq "|unfinished|fix/issue-9-y|$_rec" \
    "$(saved "$SANDBOX")|$(cat "$SANDBOX/tracked.txt")|$(git -C "$SANDBOX" symbolic-ref -q --short HEAD)|$(cat "$(record_of "$SANDBOX")")" \
    "AC11 $_who: the edit, the branch and the first run's record are unchanged"
done
assert_eq "0" "$(journal | grep -c '^next ')" "AC11 no refused run asks next"
# --wait-retry waits and asks again, a clean checkout too.
git -C "$SANDBOX" checkout -q tracked.txt
record "$SANDBOX" "$LIVE $LIVE"
TALOS_RETRY_SLEEP_SCALE=0.05 bash "$RUN" run --issue 7 --wait-retry --max-iterations 1 > "$SANDBOX/out.u" 2> "$SANDBOX/err.u" & PU=$!
wait_for 15 grep -q 'wait-retry sleep=60 reason=checkout-in-use' "$SANDBOX/err.u"
assert_eq "0" "$(journal | grep -c '^next ')" "AC11 --wait-retry: a clean checkout in use is waited for" "$(cat "$SANDBOX/err.u")"
kill "$LIVE" 2>/dev/null; wait "$LIVE" 2>/dev/null
wait_for 30 grep -q '^next ' "$STUB_DIR/journal"
assert_eq "1" "$([ "$(next_count)" -ge 1 ] && echo 1)" "AC11 and the run starts once it is free" "$(cat "$SANDBOX/err.u")"
(cd "$SANDBOX" && bash "$RUN" run --stop >/dev/null 2>&1)
reap "$PU" 30
# A run that cannot place, lock or write its record has not taken the checkout.
_sd="$SANDBOX/.git/talos"
printf 'unfinished\n' > "$SANDBOX/tracked.txt"
for _case in place lock write; do
  [ "$_case" = place ] || [ "$(id -u)" -ne 0 ] || continue   # root ignores the modes
  : > "$STUB_DIR/journal"; rm -f "$(record_of "$SANDBOX")"
  case "$_case" in
    place) mv "$_sd" "$_sd.away"; : > "$_sd" ;;
    lock)  chmod 300 "$_sd/runs" ;;   # it could still write there
    write) chmod 500 "$_sd/runs" ;;
  esac
  rn --issue 7
  if [ "$_case" = place ]; then rm -f "$_sd"; mv "$_sd.away" "$_sd"; else chmod 700 "$_sd/runs"; fi
  assert_eq "stop action=wait reason=checkout-in-use|0||unfinished" \
    "$OUT|$(journal | grep -c '^next ')|$(saved "$SANDBOX")|$(cat "$SANDBOX/tracked.txt")" "AC11 no $_case for the run record: the run does not start" "$(cat "$ERR")"
  assert_contains "$(cat "$ERR")" "reason=unclaimed: " "AC11 no $_case: it says so"
done
# `run --stop --now` leaves the record of a run that took the checkout since.
_rec="$(record_of "$SANDBOX")"
(cd "$SANDBOX" && exec bash -c 'trap "echo \"$2\" > \"$3\"; exit 0" TERM; while :; do sleep 0.1; done' talos.sh run "$GRP $GRP" "$_rec") & LIVE=$!
wait_for 10 sh -c "ps -o command= -p $LIVE | grep -q 'talos.sh run'"
record "$SANDBOX" "$LIVE $GRP"
_card="$_sd/lanes/$(basename "$_rec" .pid).json"
mkdir -p "$_sd/lanes"
printf '{"pid":%s,"issue":8}\n' "$GRP" > "$_card"
(cd "$SANDBOX" && bash "$RUN" run --stop --now) > "$SANDBOX/out.n" 2>&1
assert_eq "{\"pid\":$GRP,\"issue\":8}" "$(cat "$_card" 2>/dev/null)" "AC11 stop leaves a successor's dashboard lane intact"
assert_eq "stop=aborted pid=$LIVE|$GRP $GRP" "$(grep '^stop=' "$SANDBOX/out.n")|$(cat "$_rec" 2>/dev/null)" "AC11 run --stop --now: the next run's record stays" "$(cat "$SANDBOX/out.n")"
wait "$LIVE" 2>/dev/null
kill -TERM -- "-$GRP" 2>/dev/null
git -C "$SANDBOX" checkout -qf -

# ── #1687 AC12: a submodule's edits are freed from inside the submodule ──────
lanes_fixture 1
git -C "$SANDBOX" update-ref -d refs/remotes/origin/main
git init -q "$SANDBOX/lib"
git -C "$SANDBOX/lib" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
printf 'lib\n' > "$SANDBOX/lib/a"
git -C "$SANDBOX/lib" add a && git -C "$SANDBOX/lib" -c user.name=t -c user.email=t@t commit -qm a
git -C "$LANES/lane1" -c protocol.file.allow=always submodule add -q "$SANDBOX/lib" vendor 2>/dev/null
git -C "$LANES/lane1" commit -qm vendor
git -C "$LANES/lane1" update-ref refs/remotes/origin/main HEAD
git -C "$LANES/lane1/vendor" config user.name t
git -C "$LANES/lane1/vendor" config user.email t@t
leave_dirty "$LANES/lane1" fix/issue-9-x
printf 'edited\n' > "$LANES/lane1/vendor/a"
rn --lane auto
_free="$(sed -n "s|^no-free-lane path=$(lane 1) reason=unsaved: submodule free=||p" "$ERR")"
assert_contains "$_free" "submodule foreach" "AC12 the command acts inside the submodule" "$(cat "$ERR")"
bash -c "$_free" >/dev/null 2>&1
assert_eq "0|" "$?|$(git -C "$LANES/lane1" status --porcelain --untracked-files=no)" "AC12 and it frees the lane"
assert_contains "$(git -C "$LANES/lane1/vendor" stash show -p 2>/dev/null)" "+edited" "AC12 the submodule's edit is stashed, not discarded"

# ── #1692: a stage's own group outlives its driver's ─────────────────────────
# stage_record <checkout> <birth>: the record of the stage group GRP, in STG.
stage_record() {
  STG="$(record_of "$1")"; STG="${STG%.pid}.stage.$GRP.1"
  mkdir -p "${STG%/*}"; printf '%s\n' "$2" > "$STG"
}
# The birth of an earlier process, in the form this host records.
if [ -r /proc/sys/kernel/random/boot_id ]; then OLD="$(cat /proc/sys/kernel/random/boot_id)/1"; else OLD=Sat_Jan_1_00:00:00_2000; fi

lanes_fixture 1
git -C "$LANES/lane1" update-ref refs/remotes/origin/main HEAD
leave_dirty "$LANES/lane1" fix/issue-9-x
_dead="$(dead_pid)"
record "$LANES/lane1" "$_dead $_dead"
printf 'pid=%s host=%s pgid=%s\n' "$_dead" "$HOST" "$_dead" > "$LANES/lane1/.talos-lane-claim"
orphan_group
stage_record "$LANES/lane1" "$OLD"
rn --lane auto
assert_eq "stop action=wait reason=no-free-lane" "$OUT" "a dead driver's live stage holds the lane" "$(cat "$ERR")"
assert_contains "$(cat "$ERR")" "no-free-lane path=$(lane 1) reason=claimed pgid=$GRP free=inspect it first (it may not belong to Talos): pgrep -l -g $GRP" "the stage's group is named"
assert_not_contains "$(cat "$ERR")" "kill -" "and no kill is suggested for a group that is not shown to be the stage's"
assert_eq "|fix/issue-9-x" "$(saved "$LANES/lane1")|$(git -C "$LANES/lane1" symbolic-ref -q --short HEAD)" "its dirty work is not rescued yet"
kill -TERM -- "-$GRP" 2>/dev/null
wait_for 5 group_gone
rn --lane auto --issue 7
assert_contains "$(journal)" "next cwd=$(lane 1) " "the lane is claimed once the group is gone" "$(cat "$ERR")"
assert_eq "unfinished" "$(saved "$LANES/lane1")" "and the work is rescued then"
assert_file_absent "$STG" "the ended stage's record is removed"

# The recorded number is a live process: held, unless its birth proves another.
lanes_fixture 1
set -m
sleep 60 >/dev/null 2>&1 & GRP=$!
set +m
for _case in "" "unreadable"; do
  stage_record "$LANES/lane1" "$_case"
  rn --lane auto
  assert_eq "stop action=wait reason=no-free-lane" "$OUT" "a live group of unknown birth '$_case' holds the lane"
done
# A record that is a FIFO or a link is not read: no wait, and a link's target,
# which would free the lane, proves nothing. In the background, so a read that
# waits fails the test instead of hanging it.
printf '%s\n' "$OLD" > "$SANDBOX/old-birth"
for _case in fifo link; do
  rm -f "$STG"
  if [ "$_case" = fifo ]; then mkfifo "$STG"; else ln -s "$SANDBOX/old-birth" "$STG"; fi
  bash "$RUN" run --lane auto > "$SANDBOX/out.s" 2> "$SANDBOX/err.s" & PS=$!
  reap "$PS" 30
  assert_eq "stop action=wait reason=no-free-lane" "$(cat "$SANDBOX/out.s")" "a stage record that is a $_case holds the lane" "$(cat "$SANDBOX/err.s")"
done
rm -f "$STG"
stage_record "$LANES/lane1" "$OLD"
rn --lane auto
assert_contains "$(journal)" "next cwd=$(lane 1) " "a reused pid does not hold the lane" "$(cat "$ERR")"
kill -0 "$GRP" 2>/dev/null
assert_eq "0" "$?" "and the process that has the number now is not signalled"
printf 'x\n' > "${STG%."$GRP".1}.junk"
rn --lane auto
assert_contains "$(cat "$ERR")" "reason=claimed: a stage record cannot be read free=rm " "a record that names no group is in use"

# The run's end leaves a lane its stage is still writing in as it is.
lanes_fixture 1
git -C "$LANES/lane1" checkout -q -b fix/h
git -C "$LANES/lane1" update-ref refs/remotes/origin/main HEAD
: > "$STUB_DIR/next.block"
bash "$RUN" run --lane auto > "$SANDBOX/out.w" 2> "$SANDBOX/err.w" & PW=$!
wait_for 15 next_count_is 1
stage_record "$LANES/lane1" ""
: > "$STUB_DIR/release"
reap "$PW" 30
assert_contains "$(cat "$SANDBOX/err.w")" "talos: lane kept why=in-use path=$(lane 1)" "the lane cleanup names a live stage"
assert_eq "fix/h" "$(git -C "$LANES/lane1" symbolic-ref -q --short HEAD)" "and does not move its checkout"

# The driver's own checkout, with no lane.
reset_stubs; LEASE_RESET; base_cfg
printf 'action=wait reason=none\n' > "$STUB_DIR/next.seq"
rm -f "$(record_of "$SANDBOX")"
stage_record "$SANDBOX" ""
rn --issue 7
assert_eq "stop action=wait reason=checkout-in-use|0" "$OUT|$(journal | grep -c '^next ')" "no run starts in a checkout a stage still writes in" "$(cat "$ERR")"
kill "$GRP" 2>/dev/null; wait "$GRP" 2>/dev/null
rn --issue 7
assert_contains "$(journal)" "next cwd=" "and one does once the stage is gone" "$(cat "$ERR")"

finish
