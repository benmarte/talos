#!/usr/bin/env bash
# test-stage-timeout.sh -- agents.stage_timeout_s / agents.roles.<role>.stage_timeout_s
# (#540): pipeline-agent.sh bounds each runner attempt. On expiry the runner AND
# its children are killed (process group), the exit code is 124, one stderr line
# says why, the attempt is `task` (never a failover) and hooks.post_stage sees
# verdict FAIL. Nothing may outlive the call. Under run, retry once on saved work.
#
# The config floor is 60 s, too long to wait in a test, so the runs below use
# TALOS_STAGE_TIMEOUT_DIVISOR (a test seam in pipeline-agent.sh): the configured
# seconds are divided by it, so `60` with a divisor of 60 is a 1 s bound. The
# validator itself is exercised without the seam.
#
# Leaks are found with pgrep on a unique sentinel (the #314 pattern in
# tests/test-hooks-pre-dispatch.sh): each runner sleeps for 100000+RANDOM
# seconds, a duration no other process on the host shares.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
install_talos

AGENT="$HOME/.talos/scripts/pipeline-agent.sh"
CONFIG="$HOME/.talos/scripts/pipeline-config.sh"
ERR="$SANDBOX/agent.err"
CAPTURE="$SANDBOX/post-stage.json"
export TALOS_ISSUE=42

set_cfg() { printf '%s\n' "$1" > talos.pipeline.json; }

# run_stage <role> -- stdout in $OUT, stderr in $ERR, exit code in $RC, wall
# seconds in $SECS. TALOS_STAGE_TIMEOUT_DIVISOR comes from the caller's env.
# The agent runs in the background in its own process group (set -m) with a 25 s
# guard, so a regression (a timeout that never fires) fails the test instead of
# hanging it: the group is killed and RC is 137.
run_stage() {
  local t0 pid i=0
  t0="$(wall_s)"
  set -m
  bash "$AGENT" "${1:-developer}" "the task text" >"$SANDBOX/agent.out" 2>"$ERR" </dev/null &
  pid=$!
  set +m
  while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 250 ]; do sleep 0.1; i=$((i + 1)); done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL -- -"$pid" 2>/dev/null
    wait "$pid" 2>/dev/null
    RC=137
  else
    wait "$pid"; RC=$?
  fi
  OUT="$(cat "$SANDBOX/agent.out")"
  SECS="$(since_s "$t0")"
}

# A runner that spawns a child and a grandchild, all carrying the sentinel.
SENT=$((100000 + RANDOM))
HANG_CMD="sleep $SENT & sh -c 'sleep $SENT' & sleep $SENT"
leaked() { pgrep -f "sleep $SENT" 2>/dev/null || true; }
# gone -- the survivors of a killed runner, after giving the kernel up to 3 s to
# reap them. A real leak sleeps $SENT (100000+) seconds, so it stays visible; the
# poll replaces a fixed `sleep 1` before every check.
gone() {
  local p i=0
  p="$(leaked)"
  while [ -n "$p" ] && [ "$i" -lt 15 ]; do sleep 0.2; i=$((i + 1)); p="$(leaked)"; done
  printf '%s' "$p"
}
# shellcheck disable=SC2086  # several pids, word splitting intended
cleanup_leak() { local p; p="$(leaked)"; [ -z "$p" ] || kill -KILL $p 2>/dev/null; }
trap '_is_trap_owner && { cleanup_leak; rm -rf "$SANDBOX"; }' EXIT

# ── 1. Validation: 60-86400, rejected the way the other bounded ints are ─────
for bad in 59 86401 -1 '"abc"' 1.5 true; do
  set_cfg "{\"agents\": {\"stage_timeout_s\": $bad}}"
  assert_eq "" "$(bash "$CONFIG" agents.stage_timeout_s 2>/dev/null)" "config: stage_timeout_s $bad is rejected (reads as unset)"
  assert_contains "$(bash "$CONFIG" agents.stage_timeout_s 2>&1 >/dev/null)" "pipeline-config: agents.stage_timeout_s must be" "config: stage_timeout_s $bad warns and names the key"
  set_cfg "{\"agents\": {\"roles\": {\"qa\": {\"stage_timeout_s\": $bad}}}}"
  assert_eq "" "$(bash "$CONFIG" agents.roles.qa.stage_timeout_s 2>/dev/null)" "config: roles.qa.stage_timeout_s $bad is rejected"
done
for good in 0 60 86400; do
  set_cfg "{\"agents\": {\"stage_timeout_s\": $good}}"
  assert_eq "$good" "$(bash "$CONFIG" agents.stage_timeout_s 2>/dev/null)" "config: stage_timeout_s $good is accepted"
  set_cfg "{\"agents\": {\"roles\": {\"qa\": {\"stage_timeout_s\": $good}}}}"
  assert_eq "$good" "$(bash "$CONFIG" agents.roles.qa.stage_timeout_s 2>/dev/null)" "config: roles.qa.stage_timeout_s $good is accepted"
done
limit() {
  run_stage "$1"
  assert_eq 0 "$RC" "stage $1 exits normally" "$(cat "$ERR")"
  assert_contains "$(cat "$ERR")" "talos:runner role=$1 runner=custom timeout_s=$2" "$3"
}
set_cfg '{"agents":{"runner":"custom","runner_cmd":"cat >/dev/null"}}'
limit developer 21600 "developer gets six hours"
limit qa 7200 "QA gets two hours"
set_cfg '{"agents":{"runner":"custom","runner_cmd":"cat >/dev/null","stage_timeout_s":120,"roles":{"qa":{"stage_timeout_s":0}}}}'
limit developer 120 "global limit replaces the developer default"
limit qa 0 "zero per role disables a global timer"
set_cfg '{"agents":{"profile":"local","profiles":{"local":{"runner":"custom","runner_cmd":"cat >/dev/null","stage_timeout_s":0,"roles":{"qa":{"stage_timeout_s":90}}}}}}'
limit developer 0 "profile zero disables the default"
limit qa 90 "profile role overrides profile zero"
set_cfg '{"agents": {"stage_timeout_s": 600, "roles": {"qa": {"stage_timeout_s": 90}}}}'
assert_eq "" "$(bash "$CONFIG" --dump 2>&1 >/dev/null)" "config: both keys are known keys (no unknown-key warning)"
assert_eq "90" "$(bash "$CONFIG" agents.roles.qa.stage_timeout_s 2>/dev/null)" "config: the role value is read through the nested path"

# ── 2. Global key: a hung runner is killed, with its children ───────────────
# The baseline (#593): the same stage with a runner that returns at once, timed
# in this run. A hung runner that is not killed runs into run_stage's own 25 s
# cap, so "less than half of that over the baseline" holds under any load.
set_cfg '{"agents": {"runner": "custom", "runner_cmd": "cat >/dev/null; echo ok", "stage_timeout_s": 60}}'
TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
BASE="$SECS"
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"$HANG_CMD\", \"stage_timeout_s\": 60},
 \"hooks\": {\"post_stage\": \"cat > $CAPTURE\", \"timeout_s\": 5}}"
rm -f "$CAPTURE"
TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
assert_eq "124" "$RC" "global key: a hung runner exits 124"
assert_cut_short "global key: returned soon after the 1 s bound (took ${SECS}s, baseline ${BASE}s)" "$SECS" "$BASE" 25
assert_contains "$(cat "$ERR")" "pipeline-agent: reason=stage-timeout role=developer after_s=1" "global key: the reason line names the role and the bound"
assert_eq "1" "$(grep -c '^pipeline-agent: reason=stage-timeout ' "$ERR")" "global key: exactly one reason line"
assert_eq "" "$(gone)" "global key: no runner process (child or grandchild) survives"
assert_contains "$(cat "$CAPTURE" 2>/dev/null)" '"verdict": "FAIL"' "global key: hooks.post_stage gets verdict FAIL"

# ── 3. The role key beats the global one, in both directions ─────────────────
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"$HANG_CMD\", \"stage_timeout_s\": 600,
 \"roles\": {\"developer\": {\"stage_timeout_s\": 60}}}}"
TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
assert_eq "124" "$RC" "role key: a short role bound fires although the global one is long"
assert_contains "$(cat "$ERR")" "role=developer after_s=1" "role key: the role value (1 s after the seam) is the one applied"
assert_eq "" "$(gone)" "role key: no runner process survives"

set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"sleep 2; echo done-ok\", \"stage_timeout_s\": 60,
 \"roles\": {\"developer\": {\"stage_timeout_s\": 600}}}}"
TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
assert_eq "0" "$RC" "role key: a long role bound wins over a short global one (the 2 s runner is not killed)"
assert_contains "$OUT" "done-ok" "role key: the runner's output reaches the caller"

# A runner (and its children) that ignore TERM are still gone: KILL follows.
set_cfg "{\"agents\": {\"runner\": \"custom\", \"stage_timeout_s\": 60,
 \"runner_cmd\": \"trap '' TERM; sleep $SENT & sleep $SENT\"}}"
TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
assert_eq "124" "$RC" "TERM-proof runner: exits 124"
assert_cut_short "TERM-proof runner: returned soon after the bound and the KILL (took ${SECS}s, baseline ${BASE}s)" "$SECS" "$BASE" 25
assert_eq "" "$(gone)" "TERM-proof runner: nothing survives the KILL"

# ── 4. A fast runner under a timeout is unaffected ───────────────────────────
set_cfg '{"agents": {"runner": "custom", "runner_cmd": "cat >/dev/null; echo fast-out; echo fast-err >&2; exit 3", "stage_timeout_s": 600}}'
run_stage developer
assert_eq "3" "$RC" "fast runner: its own exit code passes through"
assert_eq "fast-out" "$OUT" "fast runner: stdout is untouched"
assert_contains "$(cat "$ERR")" "fast-err" "fast runner: stderr is untouched"
assert_not_contains "$(cat "$ERR")" "reason=stage-timeout" "fast runner: no timeout line"
# The supervisor itself adds nothing to stderr: perl's compile-time warning for
# a statement after exec() would land on every bounded stage (#540 review).
assert_not_contains "$(cat "$ERR")" "Statement unlikely to be reached" "fast runner: the supervisor prints no perl warning"

# stdin still reaches the runner (custom runners read the prompt on stdin)
RECEIVED="$SANDBOX/received.txt"
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"cat > $RECEIVED\", \"stage_timeout_s\": 600}}"
run_stage developer
assert_eq "0" "$RC" "stdin: the runner exits 0"
assert_contains "$(cat "$RECEIVED")" "the task text" "stdin: the prompt still reaches a runner under a timeout"

# ── 5. Runner exits under the default bound ─────────────────────────────────
set_cfg '{"agents": {"runner": "custom", "runner_cmd": "cat >/dev/null; echo plain-out; exit 7"}}'
run_stage developer
assert_eq "7" "$RC" "unset: the runner's exit code passes through"
assert_eq "plain-out" "$OUT" "unset: stdout is the runner's"
assert_not_contains "$(cat "$ERR")" "stage-timeout" "unset: no timeout line"
# a runner exiting 124 on its own is not a stage timeout
set_cfg '{"agents": {"runner": "custom", "runner_cmd": "cat >/dev/null; exit 124"}}'
run_stage developer
assert_eq "124" "$RC" "unset: a runner's own 124 passes through"
assert_not_contains "$(cat "$ERR")" "reason=stage-timeout" "unset: a runner's own 124 prints no timeout line"

# ── 6. A timeout never fails over ────────────────────────────────────────────
# The primary (claude) prints a rate-limit line, then hangs: that line alone is a
# provider error that would start the fallback, but the stage timed out, so the
# fallback runner must NOT be started.
FB_MARK="$SANDBOX/fallback-ran"
STUBBIN="$SANDBOX/fbbin"
mkdir -p "$STUBBIN"
printf '#!/bin/sh\necho ran > "%s"\nexit 0\n' "$FB_MARK" > "$STUBBIN/codex"
printf '#!/bin/sh\necho "API Error: 429 rate limited" >&2\nsleep %s &\nsh -c "sleep %s" &\nsleep %s\n' "$SENT" "$SENT" "$SENT" > "$STUBBIN/claude"
chmod +x "$STUBBIN/codex" "$STUBBIN/claude"
set_cfg '{"agents": {"runner": "claude", "fallback": ["codex"], "stage_timeout_s": 60}}'
rm -f "$FB_MARK"
PATH="$STUBBIN:$PATH" TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
assert_eq "124" "$RC" "failover chain: a timeout exits 124"
assert_file_absent "$FB_MARK" "failover chain: a timeout does not start the fallback runner"
assert_contains "$(cat "$ERR")" "pipeline-agent: reason=stage-timeout role=developer after_s=1" "failover chain: the reason line is replayed"
assert_eq "1" "$(grep -c '^pipeline-agent: reason=stage-timeout ' "$ERR")" "failover chain: exactly one reason line"
assert_not_contains "$(cat "$ERR")" "talos:failover" "failover chain: no failover marker"
assert_eq "" "$(gone)" "failover chain: no runner process survives"
# Control: the same rate-limit line WITHOUT a timeout does fail over, so the
# assertions above are not passing for an unrelated reason.
printf '#!/bin/sh\necho "API Error: 429 rate limited" >&2\nexit 1\n' > "$STUBBIN/claude"
rm -f "$FB_MARK"
PATH="$STUBBIN:$PATH" run_stage developer
assert_file_exists "$FB_MARK" "control: without a timeout the same line does fail over"

# --classify: the reason line wins over a quota-looking line
printf 'API Error: 429 rate limited\npipeline-agent: reason=stage-timeout role=developer after_s=1\n' > "$SANDBOX/cls.txt"
assert_eq "task" "$(bash "$AGENT" --classify claude 124 "$SANDBOX/cls.txt")" "classify: rc 124 with the reason line is task, not provider"
assert_eq "provider" "$(bash "$AGENT" --classify claude 1 "$SANDBOX/cls.txt")" "classify: the same text without rc 124 still classifies as before"

# ── 7. #1692: a stage that outlives its killed driver holds its checkout ─────
# The driver's whole group is killed, so no supervisor is left to stop the
# stage's group. It runs in a linked worktree: the main checkout stays free.
WTS="$HOME/.talos/scripts"
writer() { (cd "$1" && SCRIPT_DIR="$WTS" && . "$WTS/pipeline-paths.sh" && . "$WTS/pipeline-lanes.sh" && _talos_stage_writer "$1"); }
writer_is() { [ "$(writer "$W")" = "$1" ]; }
git commit -q --allow-empty -m base
git worktree add -q -b scratch-1692 "$SANDBOX/w1692"
W="$(cd "$SANDBOX/w1692" && pwd -P)"
printf 'ps -o pgid= -p "$$" | tr -d " " > "%s"\nsleep %s &\nsleep %s\n' "$SANDBOX/pgid.tmp" "$SENT" "$SENT" > "$SANDBOX/writer.sh"
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"sh '$SANDBOX/writer.sh'\", \"stage_timeout_s\": 600}}"
set -m
(cd "$W" && exec bash "$AGENT" developer "the task text") > /dev/null 2>"$ERR" </dev/null & DRV=$!
set +m
wait_until 20 test -s "$SANDBOX/pgid.tmp"
WG="$(cat "$SANDBOX/pgid.tmp")"
kill -KILL -- "-$DRV"; wait "$DRV" 2>/dev/null
kill -0 -- "-$WG" 2>/dev/null
assert_eq "0" "$?" "fixture: the stage's group survives a KILL of the driver's group" "$(cat "$ERR")"
assert_eq "claimed pgid=$WG" "$(writer "$W")" "a surviving stage holds its checkout"
assert_eq "" "$(writer "$SANDBOX")" "and no other checkout"
out="$(cd "$W" && bash "$WTS/pipeline-worktree.sh" save 9 developer 2>&1)"
assert_eq "1" "$?" "its unfinished work is not moved from under it"
assert_contains "$out" "a stage is still writing here (claimed pgid=$WG)" "the refusal names the group"
out="$(TALOS_SWEEP_ALL_LANES=1 bash "$WTS/pipeline-worktree.sh" sweep 2>&1)"
assert_contains "$out" "claimed pgid=$WG" "sweep names the group that holds the worktree"
assert_file_exists "$W/.git" "sweep keeps that worktree"
kill -KILL "$WG"
leader_gone() { ! kill -0 "$WG" 2>/dev/null; }
wait_until 5 leader_gone
assert_eq "claimed pgid=$WG" "$(writer "$W")" "a child that outlives the stage's leader still holds it"
kill -KILL -- "-$WG"
wait_until 5 writer_is ""
assert_eq "" "$(writer "$W")" "the checkout is free once the last child is gone"
TALOS_SWEEP_ALL_LANES=1 bash "$WTS/pipeline-worktree.sh" sweep >/dev/null 2>&1
assert_file_absent "$W" "and sweep then removes the worktree"
# A stage that ends, by itself or on its timeout, leaves nothing behind.
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"$HANG_CMD\", \"stage_timeout_s\": 60}}"
TALOS_STAGE_TIMEOUT_DIVISOR=60 run_stage developer
assert_eq "124||" "$RC|$(writer "$SANDBOX")|$(find .git/talos/runs -name '*.stage.*')" "a timed-out stage frees its checkout"
# A stage that cannot be recorded does not start.
mv .git/talos/runs .git/talos/runs.away; : > .git/talos/runs
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"touch '$SANDBOX/started'\", \"stage_timeout_s\": 600}}"
run_stage developer
rm -f .git/talos/runs; mv .git/talos/runs.away .git/talos/runs
assert_eq "1" "$RC" "an unrecorded stage fails"
assert_contains "$(cat "$ERR")" "reason=stage-unrecorded role=developer" "and says why"
assert_file_absent "$SANDBOX/started" "its runner never ran"
# Nor one whose record's name is taken: nothing is written through a link, and a
# FIFO is not waited on. Plant.pm fixes the name and takes it in the forked child.
mkdir -p "$SANDBOX/perl"
cat > "$SANDBOX/perl/Plant.pm" <<'PLANT'
package Plant;
if (defined $ENV{_STAGE_MARK}) {
  my ($mark, $owner) = @ENV{qw(_STAGE_MARK _STAGE_OWNER)};
  no warnings;
  *CORE::GLOBAL::time = sub () { 1 };
  *CORE::GLOBAL::fork = sub () {
    my $pid = CORE::fork();
    if (defined $pid && !$pid) {
      my $name = "$mark.$$.1.$owner";
      if ($ENV{PLANT} eq 'fifo') { system('mkfifo', $name); } else { symlink($ENV{PLANT}, $name); }
    }
    return $pid;
  };
}
1;
PLANT
printf 'keep\n' > "$SANDBOX/target"
for _plant in "$SANDBOX/target" "$SANDBOX/dangling" fifo; do
  PLANT="$_plant" PERL5LIB="$SANDBOX/perl" PERL5OPT=-MPlant run_stage developer
  assert_eq "1" "$RC" "a taken record name (${_plant##*/}) fails the stage" "$(cat "$ERR")"
  assert_contains "$(cat "$ERR")" "reason=stage-unrecorded role=developer" "a taken record name (${_plant##*/}): it says why"
  assert_file_absent "$SANDBOX/started" "a taken record name (${_plant##*/}): the runner never ran"
done
assert_eq "keep" "$(cat "$SANDBOX/target")" "the link's target is not written"
assert_file_absent "$SANDBOX/dangling" "nor is a missing one created"
# Under a run, a checkout git cannot name has no record either.
mkdir -p "$SANDBOX/norepo"
cd "$SANDBOX/norepo" || exit 1
# No issue: reach the supervisor without the issue observer rejecting the missing repo first.
GIT_CEILING_DIRECTORIES="$SANDBOX" PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json" TALOS_ISSUE= TALOS_RUN_SAVES=1 run_stage developer
cd "$SANDBOX" || exit 1
assert_contains "$(cat "$ERR")" "reason=stage-unrecorded role=developer" "a run's stage outside a readable checkout is refused"
assert_file_absent "$SANDBOX/started" "and its runner never ran"

# ── 7b. A runner that succeeds and leaves a process behind ───────────────────
# The stage passes and its supervisor ends, but its group is still alive: docs
# and lanes must wait for it, and go on with no cleanup once it has exited. The
# child ends when told to (or with the sandbox), never on a timer the checks race.
LEFT_GO="$SANDBOX/left.go"
git worktree add -q -b left-behind "$SANDBOX/left" || exit 1
L="$(cd "$SANDBOX/left" && pwd -P)"
cat > "$SANDBOX/left.sh" <<'LEFT'
cat > /dev/null
ps -o pgid= -p "$$" | tr -d ' ' > "$1/left.pgid"
( i=0
  while [ -d "$1" ] && [ ! -e "$1/left.go" ] && [ "$i" -lt 3000 ]; do sleep 0.1; i=$((i + 1)); done
) </dev/null >/dev/null 2>&1 &
echo left-ok
LEFT
set_cfg "{\"agents\": {\"runner\": \"custom\", \"runner_cmd\": \"sh '$SANDBOX/left.sh' '$SANDBOX'\", \"stage_timeout_s\": 600}}"
left_stage() { cd "$L" || exit 1; run_stage developer; cd "$SANDBOX" || exit 1; }
# The three checks a next step makes: a run's start, the docs worktree, a lane.
left_busy() { (SCRIPT_DIR="$WTS" && . "$WTS/pipeline-paths.sh" && . "$WTS/pipeline-lanes.sh" && _talos_run_busy "$LEFT_RUN"); }
left_docs() { bash "$GS/pipeline-worktree.sh" pr-worktree 9 12 2>&1; }
left_lane() {
  (SCRIPT_DIR="$WTS" && . "$WTS/pipeline-paths.sh" && . "$WTS/pipeline-lanes.sh" && _talos_lane_claim "$L" \
    && printf '%s\n' "$_TALOS_LANE_DIR" && _talos_lane_release) 2>&1
}
printf 'left-behind\n' > "$STUB_DIR/pr-head-ref"
left_stage
LG="$(cat "$SANDBOX/left.pgid")"
assert_eq "0|left-ok" "$RC|$OUT" "left behind: the stage itself succeeds" "$(cat "$ERR")"
kill -0 "$LG" 2>/dev/null
assert_eq "1" "$?" "left behind: the runner has exited"
kill -0 -- "-$LG" 2>/dev/null
assert_eq "0" "$?" "left behind: its child is still running, not killed"
LEFT_REC="$(find "$SANDBOX/.git/talos/runs" -name "*.stage.$LG.*")"
assert_file_exists "$LEFT_REC" "left behind: the stage's record stays"
LEFT_RUN="${LEFT_REC%%.stage.*}.pid"
assert_eq "claimed pgid=$LG" "$(left_busy)" "left behind: a run's start finds the checkout in use"
out="$(left_docs)"
assert_eq "1" "$?" "left behind: docs gets no worktree"
assert_contains "$out" "is in use (claimed pgid=$LG)" "left behind: the docs refusal names the group"
out="$(left_lane)"
assert_eq "1" "$?" "left behind: the lane is not claimed"
assert_contains "$out" "reason=claimed pgid=$LG free=inspect it first" "left behind: the lane refusal says to inspect the group"
kill -0 -- "-$LG" 2>/dev/null
assert_eq "0" "$?" "left behind: no check ended the child"
: > "$LEFT_GO"
left_ended() { ! kill -0 -- "-$LG" 2>/dev/null; }
wait_until 20 left_ended
assert_eq "" "$(left_busy)" "recovery: the checkout is free once the child has exited"
assert_file_absent "$LEFT_REC" "recovery: the check removed the ended stage's record"
assert_eq "$L" "$(left_docs)" "recovery: docs gets the same worktree"
assert_eq "$L" "$(left_lane)" "recovery: the lane can be claimed"
left_stage
assert_eq "0|left-ok|" "$RC|$OUT|$(left_busy)" "recovery: the next stage runs there and holds nothing after it" "$(cat "$ERR")"
git worktree remove --force "$L" && git branch -q -D left-behind
rm -f "$STUB_DIR/pr-head-ref"

# ── 8. #1692: no failover beside a live earlier attempt ──────────────────────
# The primary fails as a provider and leaves a child in its group. With no time
# limit (0) too, under a run.
printf '#!/bin/sh\nsleep %s >/dev/null 2>&1 &\necho "API Error: 429 rate limited" >&2\nexit 1\n' "$SENT" > "$STUBBIN/claude"
for _case in "|600" "1|0"; do
  IFS='|' read -r _saves _limit <<<"$_case"
  rm -rf "$FB_MARK" .talos/providers.json
  set_cfg "{\"agents\": {\"runner\": \"claude\", \"fallback\": [\"codex\"], \"stage_timeout_s\": $_limit}}"
  PATH="$STUBBIN:$PATH" TALOS_RUN_SAVES="$_saves" run_stage developer
  assert_eq "69" "$RC" "a surviving child (limit $_limit): the stage is refused" "$(cat "$ERR")"
  assert_file_absent "$FB_MARK" "a surviving child (limit $_limit): the fallback does not start"
  assert_contains "$(cat "$ERR")" "talos:failover-refused role=developer runner=claude reason=stage-writing" "a surviving child (limit $_limit): the refusal says why"
  assert_not_contains "$(cat "$ERR")" "kill -" "a surviving child (limit $_limit): no kill is suggested"
  cleanup_leak
  gone >/dev/null
done
# Another agent's live stage here is no earlier attempt of this one: a stage
# started from inside a stage still fails over. Only the checkpoint waits.
printf '#!/bin/sh\necho "API Error: 429 rate limited" >&2\nexit 1\n' > "$STUBBIN/claude"
rm -rf "$FB_MARK" .talos/providers.json
set -m
sleep "$SENT" >/dev/null 2>&1 & OTHER=$!
set +m
_key="$(printf '%s' "$(git rev-parse --show-toplevel)" | python3 -I -c 'import hashlib,sys; print(hashlib.sha1(sys.stdin.buffer.read()).hexdigest()[:12])')"
: > ".git/talos/runs/$_key.stage.$OTHER.1.1"
PATH="$STUBBIN:$PATH" run_stage developer
assert_file_exists "$FB_MARK" "another agent's stage does not stop this one's failover"
assert_contains "$(cat "$ERR")" "talos:failover checkpoint-skipped role=developer why=stage-writing" "but nothing is committed beside it"
kill -KILL "$OTHER" 2>/dev/null; wait "$OTHER" 2>/dev/null
rm -f ".git/talos/runs/$_key.stage.$OTHER.1.1"

# The real supervisor and worktree save/restore, with a local origin. The
# developer writes a tracked edit before hanging; only the retry can finish.
unset TALOS_ISSUE
cp "$AGENT" "$GS/pipeline-agent.sh"
{ printf '%s\n' '#!/usr/bin/env bash' "[ \"\$1\" != forbidden-files-judge ] || exec bash '$TALOS_ROOT/scripts/pipeline-vcs.sh' \"\$@\""; cat "$GS/pipeline-vcs.sh"; } > "$SANDBOX/vcs-stub"
mv "$SANDBOX/vcs-stub" "$GS/pipeline-vcs.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-criteria.sh"
git remote set-url origin "$SANDBOX_ORIGIN_REPO"
printf '/*\n' >> .git/info/exclude
printf 'start\n' > work.txt
git add -f work.txt && git commit -qm init && git branch -M main && git push -q origin main || exit 1
driver_case() {
  reset_stubs; LEASE_RESET
  cfg_json '{"vcs":{"provider":"github"},"roles":{"developer":true},"agents":{"runner":"custom","runner_cmd":"sh \"$STUB_DIR/develop\"","stage_timeout_s":60}}'
  printf '{"number":9,"title":"t","labels":[{"name":"pipeline:dev"}],"body":"body","state":"open"}' > "$STUB_DIR/view-issue.9"
  cat > "$STUB_DIR/develop" <<'RUNNER'
d="${STUB_DIR:?}"
cat > "$d/prompt"
tail -1 work.txt >> "$d/starts"
case "$(wc -l < "$d/starts" | tr -d ' ')" in
  1)
    [ ! -f "$d/wrote" ] || echo comment-issue >> "${TALOS_WRITE_LOG:?}"
    printf 'edit\n' >> work.txt
    sleep 8 ;;
  2) if [ -f "$d/twice" ]; then sleep 8; else echo https://github.com/acme/widget/pull/12; fi ;;
  *) exit 65 ;;
esac
RUNNER
  : > "$STUB_DIR/$1"
  TALOS_STAGE_TIMEOUT_DIVISOR=60 rn --issue 9 --max-iterations 1
  if [ "$1" = wrote ]; then
    assert_eq edit "$(cat "$STUB_DIR/starts")" "a journalled forge write vetoes a timeout retry on restored work"
    assert_contains "$OUT" "reason=provider-failed rc=69" "write guard remains terminal"
    return
  fi
  assert_eq "start edit" "$(paste -sd' ' "$STUB_DIR/starts")" "$1: exactly two starts, the second sees saved work" "$OUT $(cat "$ERR")"
  assert_contains "$(cat "$STUB_DIR/prompt")" "is back in this checkout" "$1: retry prompt explains the restore"
  assert_eq 1 "$(grep -c '^warn reason=stage-timeout-retry role=developer issue=9$' <<< "$OUT")" "$1: one retry notice"
  assert_not_contains "$(journal)" "record-attempt" "$1: no attempt charged"
}
driver_case once
assert_eq 0 "$RC" "one timeout: run goes on" "$OUT $(cat "$ERR")"
assert_contains "$(journal)" "hooks post_stage developer developer 9 --pr 12 --verdict PR_OPENED" "retry reports the PR"
git restore --source=HEAD --staged --worktree work.txt
driver_case twice
assert_eq 1 "$RC" "second timeout stops the run"
assert_contains "$(cat "$ERR")" "reason=agent-failed rc=124" "second timeout keeps the dispatch failure"
assert_eq edit "$(git show refs/talos/wip/9/developer:work.txt | tail -1)" "failed retry saves the edit again"
driver_case wrote

finish
