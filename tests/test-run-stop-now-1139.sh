#!/usr/bin/env bash
# test-run-stop-now-1139.sh -- `talos.sh run --stop --now` (#1134, merged from
# #1139): a scoped hard stop of this checkout's run. Each run leads its own process
# group; --now signals that group only (driver, stage, the stage's children), never
# another repo's run, then releases the run's leases, logs run_end reason=aborted
# and leaves the checkout's files as they are. Tests are named by #1139's criteria.
# The fixture is tests/talos-run-sections.sh (part 0); repo B is a fake run in a
# second git repo. No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_STOP_GRACE_S=2
alive() { kill -0 "$1" 2>/dev/null && echo yes || echo no; }
pidfile() { ls "$SANDBOX"/.git/talos/runs/*.pid 2>/dev/null | head -n 1; }
waitfor() { local _i; for _i in $(seq 1 150); do eval "$1" && return 0; sleep 0.1; done; return 1; }
B_PID=""; R_PID=""
cleanup() { for p in $B_PID $R_PID; do [ -z "$p" ] || kill -KILL "-$p" "$p" 2>/dev/null; done; }
trap cleanup EXIT

# ── repo B: another repo's run (a fake talos.sh run in its own process group) ─
RB="$SANDBOX/repoB"; mkdir -p "$RB/bin"; git -C "$RB" init -q
printf '#!/usr/bin/env bash\nsleep 300 & wait\n' > "$RB/bin/talos.sh"
( cd "$RB" && exec python3 -I -c 'import os,sys; os.setpgid(0,0); os.execvp("bash", ["bash", sys.argv[1], "run"])' "$RB/bin/talos.sh" ) &
B_PID=$!
waitfor '[ "$(alive "$B_PID")" = yes ]'

# ── repo A: a real run whose validator stage starts a grandchild and blocks ──
reset_stubs; LEASE_RESET
printf 'CONFIRMED: ok\n' > "$STUB_DIR/message"
printf '%s\n' 'sleep 300 & printf "%s\n" "$!" > "$d/gc.pid"; printf "%s\n" "$$" > "$d/agent.pid"; wait' > "$STUB_DIR/hook.validator.1"
printf 'keep me\n' > "$SANDBOX/untracked-1139.txt"
( exec bash "$RUN" run --issue 9 --max-iterations 1 > "$SANDBOX/runA.out" 2> "$SANDBOX/runA.err" ) &
waitfor '[ -s "$STUB_DIR/gc.pid" ] && [ -n "$(pidfile)" ]' || fail "fixture: the run reached its stage" "$(cat "$SANDBOX/runA.err" | tail -5)"
read -r R_PID R_PGID < "$(pidfile)"
GC="$(cat "$STUB_DIR/gc.pid")"; AG="$(cat "$STUB_DIR/agent.pid")"
assert_eq "$R_PID" "$R_PGID" "AC4 the run leads its own process group (pidfile: pid = pgid)"
assert_eq "$R_PGID" "$(ps -o pgid= -p "$GC" | tr -d ' ')" "AC4 the stage's grandchild is in the run's process group"
assert_contains "$(cat "$LEASE" 2>/dev/null)" "issue=9 " "fixture: the run holds the issue's lease"

# ── AC2: not-this-repo -- a pidfile naming another repo's run signals nothing ─
cp "$(pidfile)" "$SANDBOX/pidfile.A"
printf '%s %s\n' "$B_PID" "$B_PID" > "$(pidfile)"
OUT="$(bash "$RUN" run --stop --now 2>"$ERR")"
assert_eq "stop reason=not-this-repo pid=$B_PID" "$OUT" "AC2 another repo's run: stop reason=not-this-repo"
assert_eq "B=yes A=yes" "B=$(alive "$B_PID") A=$(alive "$R_PID")" "AC2 nothing is signalled"
cp "$SANDBOX/pidfile.A" "$(pidfile)"

# ── AC1/AC3/AC4: --now ends A's run, stage and grandchild; B keeps running ───
OUT="$(bash "$RUN" run --stop --now 2>"$ERR")"
assert_eq "stop=aborted pid=$R_PID" "$OUT" "AC1 run --stop --now: stop=aborted"
waitfor '[ "$(alive "$R_PID")" = no ] && [ "$(alive "$GC")" = no ] && [ "$(alive "$AG")" = no ]'
assert_eq "run=no stage=no grandchild=no" "run=$(alive "$R_PID") stage=$(alive "$AG") grandchild=$(alive "$GC")" "AC1/AC4 the driver, the stage and its grandchild are gone"
assert_eq "yes" "$(alive "$B_PID")" "AC1 repo B's run keeps running"
assert_contains "$(journal)" "hooks run_end stop reason=aborted --issue 9" "AC3 run_end is logged with reason=aborted and the issue"
assert_not_contains "$(cat "$LEASE" 2>/dev/null)" "issue=9 " "AC3 the run's lease is released"
assert_eq "keep me" "$(cat "$SANDBOX/untracked-1139.txt" 2>/dev/null)" "AC3 the checkout's files are left as they were"
assert_eq "" "$(pidfile)" "AC3 the run's pidfile is removed"
R_PID=""

# ── AC2: no live run -> stop=none ────────────────────────────────────────────
OUT="$(bash "$RUN" run --stop --now 2>"$ERR")"
assert_eq "stop=none" "$OUT" "AC2 no live run: stop=none"
OUT="$(bash "$RUN" run --stop --now --bogus 2>"$ERR")"; RC=$?
assert_eq "2" "$RC" "usage: run --stop --now takes no other argument"

# ── AC5: the playbook's hard rule and the help text ──────────────────────────
SK="$(cat "$TALOS_ROOT/skills/pipeline/SKILL.md")"
assert_contains "$SK" 'never `kill`, `pkill` or `killall` Talos, claude or pi processes' "AC5 SKILL.md: no host-wide kills"
assert_contains "$SK" 'A named issue is `run --issue <N>`' "AC5 SKILL.md: a named issue is run --issue <N>"
assert_contains "$SK" 'Never `to-base` a branch with unpushed commits' "AC5 SKILL.md: no to-base of unpushed commits"
assert_contains "$(bash "$RUN" help 2>&1)" "run --stop --now" "AC5 talos.sh help documents run --stop --now"
assert_contains "$(cat "$TALOS_ROOT/skills/pipeline/refs/harness.md")" "PreToolUse" "AC6 refs/harness.md documents the Claude Code guard"

finish
