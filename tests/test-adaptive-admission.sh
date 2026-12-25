#!/usr/bin/env bash
# test-adaptive-admission.sh -- opt-in host-wide limit on concurrent
# verification (admission.verify_slots, pipeline-admission.py): a slot wait is
# never part of the work. Off unless configured.
set -u
. "$(dirname "$0")/helpers.sh"
# The `run` harness (its sandbox, stubs and fixtures), none of its own cases.
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null
# This suite may itself run under an admitted verify.
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_ADMISSION_HELD TALOS_ADMISSION_STOP \
  TALOS_ADMISSION_WAIT_DIR TALOS_ADMISSION_WAIT_S TALOS_ADMISSION_LOAD TALOS_QA_TORN_DOWN \
  TALOS_ADMISSION_ISSUE TALOS_ADMISSION_DIRECT TALOS_ADMISSION_HOLD_S TALOS_ADMISSION_HANDOVER_S TALOS_ISSUE_NUMBER

ADM="$GS/pipeline-admission.py"
export TALOS_ADMISSION_DIR="$SANDBOX/admission"
H="$SANDBOX/hold"
mkdir -p "$H"

# wait_for <cmd...>: polls until it succeeds, for up to 60 s.
wait_for() {
  local _i=0
  [ -f "$ADM" ] || return 1
  until "$@" >/dev/null 2>&1; do
    _i=$((_i + 1)); [ "$_i" -lt 600 ] || return 1
    sleep 0.1
  done
}
# free [<slots>]: whether a slot can be had now, without waiting.
free() { TALOS_ADMISSION_WAIT_S=0 python3 -I "$ADM" run --slots "${1:-1}" -- true >/dev/null 2>&1 && echo free || echo full; }
# hold <tag> [<slots>]: a holder that keeps a slot until `release <tag>`. HOLDER is
# the wrapper; the command under it writes its own pid to <tag>.in.
LOOP='echo "$$" > "$1.in"; i=0; while [ ! -f "$1.go" ] && [ "$i" -lt 1200 ]; do sleep 0.1; i=$((i + 1)); done'
hold() {
  rm -f "$H/$1.in" "$H/$1.go"
  python3 -I "$ADM" run --slots "${2:-1}" -- bash -c "$LOOP" _ "$H/$1" >/dev/null 2>&1 &
  HOLDER=$!
  wait_for test -s "$H/$1.in"
}
# alive <tag>: whether that command still runs (a zombie does not).
alive() { case "$(ps -o stat= -p "$(cat "$H/$1.in")" 2>/dev/null)" in '' | *Z*) return 1 ;; esac; }
ended() { ! alive "$1"; }
release() { : > "$H/$1.go"; wait "$2" 2>/dev/null; }
# queued <file>: the waiter whose stderr is <file> is waiting. waiting: a claim
# of anyone is queued (its ticket).
queued() { wait_for grep -q 'waiting for a verification slot' "$1"; }
waiting() { ls "$TALOS_ADMISSION_DIR"/ticket.*; }

slots1() { printf '{"admission": {"verify_slots": 1}}' > "$SANDBOX/talos.pipeline.json"; }

# ── AC1: at most N at once, across checkouts and repositories ────────────────
printf '{"admission": {"verify_slots": 2}}' > "$SANDBOX/talos.pipeline.json"
R2="$SANDBOX/other-repo"
git init -q "$R2"
mkdir -p "$SANDBOX/peak"
work='mkdir "$1/run.$$"; ls -d "$1"/run.* | wc -l >> "$1/seen"; sleep 1; rmdir "$1/run.$$"'
pids=""
for i in 1 2 3 4 5; do
  if [ "$i" -le 2 ]; then d="$R2"; else d="$SANDBOX"; fi
  ( cd "$d" && bash "$GS/pipeline-verify.sh" -- bash -c "$work" _ "$SANDBOX/peak" >/dev/null 2>&1 ) &
  pids="$pids $!"
done
for p in $pids; do wait "$p"; done
assert_eq "5 2" "$(wc -l < "$SANDBOX/peak/seen" 2>/dev/null | tr -d ' ') $(sort -n "$SANDBOX/peak/seen" 2>/dev/null | tail -n 1 | tr -d ' ')" \
  "AC1 five verifications from two repositories: all run, the peak is two"

printf '{}' > "$SANDBOX/talos.pipeline.json"
rm -rf "${TALOS_ADMISSION_DIR:?}"
out="$(bash "$GS/pipeline-verify.sh" -- bash -c 'echo ran; exit 4' 2>/dev/null)"
assert_eq "4 ran no" "$? $out $([ -e "$TALOS_ADMISSION_DIR" ] && echo yes || echo no)" \
  "AC1 with no admission key nothing is claimed"

slots1
out="$(bash "$GS/pipeline-verify.sh" -- bash "$GS/pipeline-verify.sh" -- echo nested 2>/dev/null)"
assert_eq "0 nested free" "$? $out $(free)" "AC1 a nested verify does not wait on its own parent, the slot is free after"

# AC1: an unusable directory runs the command, once, without a slot. Bounded: a
# wrapper that claims again would fail again and start itself without end.
: > "$SANDBOX/not-a-dir"
rm -f "$SANDBOX/once"
TALOS_ADMISSION_DIR="$SANDBOX/not-a-dir/x" perl -e 'setpgrp; my $p = fork // die; if (!$p) { exec @ARGV }
  $SIG{ALRM} = sub { kill "KILL", 0 }; alarm 20; waitpid $p, 0; exit $? >> 8' \
  bash "$GS/pipeline-verify.sh" -- bash -c 'echo ran >> "$1"' _ "$SANDBOX/once" >/dev/null 2>"$SANDBOX/once.err"
assert_eq "0 1 1" "$? $(grep -c ran "$SANDBOX/once" 2>/dev/null) $(grep -c 'admission unavailable' "$SANDBOX/once.err")" \
  "AC1 with an unusable directory the command runs exactly once"

# ── AC2: freed on exit, failure and kill; waiters in order ───────────────────
bash "$GS/pipeline-verify.sh" -- bash -c 'exit 3' >/dev/null 2>&1
assert_eq "3 free" "$? $(free)" "AC2 a failing holder keeps its status and frees the slot"
hold k
assert_eq "full" "$(free)" "AC2 the slot is taken while its holder runs"
# #1741: the slot lives as long as the command, not as the wrapper around it.
kill -9 "$HOLDER" 2>/dev/null; wait "$HOLDER" 2>/dev/null
got="$(free) $(free 2)"
assert_eq "full free alive" "$got $(alive k && echo alive || echo ended)" \
  "AC2 a killed wrapper's slot stays taken, as one slot, while its command runs"
: > "$H/k.go"
wait_for ended k
assert_eq "0 free" "$? $(free)" "AC2 and is free once that command has ended"

# #1741: a process the command left behind keeps no slot, and its end does not
# release the slot of whoever has it by then.
python3 -I "$ADM" run --slots 1 -- bash -c 'bash -c "$2" _ "$1" >/dev/null 2>&1 &' _ "$H/left" "$LOOP"
wait_for test -s "$H/left.in"
got="$(free)"
assert_eq "free alive" "$got $(alive left && echo alive || echo ended)" "AC2 a command that ended frees the slot although a process it left still runs"
hold n
: > "$H/left.go"
wait_for ended left
assert_eq "0 full" "$? $(free)" "AC2 the end of that process does not release the next holder's slot"
release n "$HOLDER"

hold f
: > "$SANDBOX/order"
pids=""
for w in a b c d; do
  python3 -I "$ADM" run --slots 1 -- bash -c 'echo "$1" >> "$2"' _ "$w" "$SANDBOX/order" 2> "$SANDBOX/w.$w" &
  pids="$pids $!"
  queued "$SANDBOX/w.$w"
done
release f "$HOLDER"
for p in $pids; do wait "$p"; done
assert_eq "a b c d" "$(tr '\n' ' ' < "$SANDBOX/order" | sed 's/ $//')" "AC2 waiters are served in the order they queued"

hold g
python3 -I "$ADM" run --slots 1 -- true 2> "$SANDBOX/w.x" &
x=$!; queued "$SANDBOX/w.x"; kill -9 "$x" 2>/dev/null; wait "$x" 2>/dev/null
python3 -I "$ADM" run --slots 1 -- touch "$SANDBOX/y.ran" 2> "$SANDBOX/w.y" &
y=$!; queued "$SANDBOX/w.y"; release g "$HOLDER"; wait_for test -f "$SANDBOX/y.ran"
assert_file_exists "$SANDBOX/y.ran" "AC2 a killed waiter does not block the queue"
kill "$y" 2>/dev/null; wait "$y" 2>/dev/null

# ── AC4: a wait that is too long has its own status ──────────────────────────
slots1
hold t
out="$(TALOS_ADMISSION_WAIT_S=1 bash "$GS/pipeline-verify.sh" -- touch "$SANDBOX/never.ran" 2>&1)"
assert_eq "76" "$?" "AC4 a verification that waited too long exits 76"
assert_file_absent "$SANDBOX/never.ran" "AC4 nothing ran"
assert_contains "$out" "BLOCKED: environment: verify-slot" "AC4 the message says how the stage ends"
release t "$HOLDER"

# AC2: a place belongs to the run and issue. as <issue> <cmd...>: a claim of it.
as() { local _i="$1"; shift; TALOS_RUN_PID="$$" TALOS_ADMISSION_ISSUE="$_i" TALOS_ADMISSION_DIRECT=1 python3 -I "$ADM" run --slots 1 -- "$@"; }
hold p
TALOS_ADMISSION_WAIT_S=1 as 1 true 2>/dev/null
: > "$SANDBOX/order"
as 2 bash -c 'echo later >> "$1"' _ "$SANDBOX/order" 2> "$SANDBOX/w.l" &
l=$!; queued "$SANDBOX/w.l"
as 1 bash -c 'echo first >> "$1"; sleep 1' _ "$SANDBOX/order" 2> "$SANDBOX/w.f" &
f=$!; queued "$SANDBOX/w.f"
release p "$HOLDER"; wait "$f" "$l"
assert_eq "first later" "$(tr '\n' ' ' < "$SANDBOX/order" | sed 's/ $//')" "AC2 a waiter that gave up and tries again keeps its place"
hold q1; TALOS_ADMISSION_WAIT_S=1 as 1 true 2>/dev/null; release q1 "$HOLDER"
TALOS_ADMISSION_WAIT_S=1 as 2 true 2>/dev/null
assert_eq "76" "$?" "AC2 a later claim does not overtake a place that has just given up"
TALOS_ADMISSION_HOLD_S=0 TALOS_ADMISSION_WAIT_S=1 as 2 true 2>/dev/null
assert_eq "0" "$?" "AC2 an absent place stops holding the slot after a while"
rm -rf "${TALOS_ADMISSION_DIR:?}"
hold q2
bash -c 'TALOS_RUN_PID=$$ TALOS_ADMISSION_ISSUE=1 TALOS_ADMISSION_WAIT_S=1 python3 -I "$1" run --slots 1 -- true; :' _ "$ADM" 2>/dev/null
release q2 "$HOLDER"
TALOS_ADMISSION_WAIT_S=1 as 2 true 2>/dev/null
assert_eq "0" "$?" "AC2 the place ends when its run is gone"

# AC4: a wait inside a stage's tool call never comes out of the verify's timeout:
# the call that queued runs nothing, and the next one has the slot at once.
rm -rf "${TALOS_ADMISSION_DIR:?}"; rm -f "$SANDBOX/turn.ran"
hold h1
TALOS_RUN_PID="$$" TALOS_ADMISSION_HANDOVER_S=0 bash "$GS/pipeline-verify.sh" --issue 1 -- touch "$SANDBOX/turn.ran" 2> "$SANDBOX/w.h" &
h=$!; queued "$SANDBOX/w.h"; release h1 "$HOLDER"; wait "$h"
assert_eq "76 absent" "$? $([ -e "$SANDBOX/turn.ran" ] && echo ran || echo absent)" "AC4 a stage call that queued runs nothing"
assert_contains "$(cat "$SANDBOX/w.h")" "Run the same command again now" "AC4 and says to run it again"
TALOS_RUN_PID="$$" TALOS_ADMISSION_HANDOVER_S=0 TALOS_ADMISSION_WAIT_S=1 bash "$GS/pipeline-verify.sh" --issue 1 -- touch "$SANDBOX/turn.ran" >/dev/null 2>&1
assert_eq "0 ran" "$? $([ -e "$SANDBOX/turn.ran" ] && echo ran || echo absent)" "AC4 the next call takes its turn at once"

# AC1: a ticket its owner removes under our feet is not an unusable directory.
cat > "$SANDBOX/race.py" <<'TALOS_raceHn5Tq8Wb3Kd'
import importlib.util, os, sys
spec = importlib.util.spec_from_file_location("adm", sys.argv[1])
adm = importlib.util.module_from_spec(spec)
spec.loader.exec_module(adm)
root = sys.argv[2]
open(os.path.join(root, "ticket.000000000000001"), "w").close()
real = os.unlink
def gone(path, *a, **k):
    real(path, *a, **k)
    raise FileNotFoundError(path)
adm.os.unlink = gone
adm.is_head(root, os.path.join(root, "ticket.000000000000002"))
print("ok")
TALOS_raceHn5Tq8Wb3Kd
mkdir -p "$SANDBOX/race"
assert_eq "ok" "$(python3 -I "$SANDBOX/race.py" "$ADM" "$SANDBOX/race" 2>&1 | tail -n 1)" "AC1 a ticket removed by its owner does not end the claim"

# A stage's timeout does not count the wait: the supervisor adds it back.
TMO="$(sed -n "/read -r -d '' _TMO_PL <<'PLEOF'/,/^PLEOF\$/p" "$TALOS_ROOT/scripts/pipeline-agent.sh" | sed '1d;$d')"
mkdir -p "$SANDBOX/waited"
TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" perl -e "$TMO" 1 developer sleep 3 >/dev/null 2>&1
assert_eq "124" "$?" "AC4 a stage with no wait times out as before"
# 3 s, so a child that is slow to start on a loaded runner still records in time.
TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" perl -e "$TMO" 3 developer bash -c \
  'printf "5 held\n" > "$TALOS_ADMISSION_WAIT_DIR/00000000000000000001-1"; sleep 5' >/dev/null 2>&1
assert_eq "0" "$?" "AC4 a slot wait is added to the stage timeout"
TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" perl -e "$TMO" 1 developer sleep 3 >/dev/null 2>&1
assert_eq "124" "$?" "AC4 an earlier attempt's wait is not credited again"
# The supervisor held back after its fork: the child records its wait first.
LATE="$(printf '%s\n' "$TMO" | sed 's/^setpgrp(\$pid, \$pid);$/& select(undef, undef, undef, 0.5);/')"
rm -rf "${SANDBOX:?}/waited"; mkdir -p "$SANDBOX/waited"
TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" perl -e "$LATE" 1 developer bash -c \
  'printf "5 held\n" > "$TALOS_ADMISSION_WAIT_DIR/00000000000000000001-1"; sleep 3' >/dev/null 2>&1
assert_eq "0 1" "$? $(printf '%s\n' "$LATE" | grep -c 'select(undef, undef, undef, 0.5)')" \
  "AC4 a wait recorded before the supervisor first looks is still added"
assert_eq "unset" "$(TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" python3 -I "$ADM" run --slots 1 -- bash -c 'echo "${TALOS_ADMISSION_WAIT_DIR-unset}"')" \
  "AC4 the test command cannot write a wait record"

# ── AC6: teardown never waits ────────────────────────────────────────────────
printf '{"admission": {"verify_slots": 1}, "verify": {"teardown": ["touch torn.qa-run"]}}' > "$SANDBOX/talos.pipeline.json"
hold u
rm -f torn.qa-run
TALOS_ADMISSION_WAIT_S=1 bash "$GS/pipeline-criteria.sh" qa-run 9 12 >"$SANDBOX/qa.out" 2>&1
assert_eq "76" "$?" "AC4 qa-run that gets no slot exits 76" "$(cat "$SANDBOX/qa.out")"
assert_file_exists "torn.qa-run" "AC6 qa-run tears down without waiting for a slot" "$(cat "$SANDBOX/qa.out")"
assert_not_contains "$(cat "$SANDBOX/qa.out")" "qa-run: verdict" "AC4 qa-run that gets no slot judges nothing"
release u "$HOLDER"

# ── AC7: the adaptive limit ──────────────────────────────────────────────────
cat > "$SANDBOX/adaptive.py" <<'TALOS_adaptiveQm4Wz7Lp2Xc'
import importlib.util, sys
spec = importlib.util.spec_from_file_location("adm", sys.argv[1])
adm = importlib.util.module_from_spec(spec)
spec.loader.exec_module(adm)
root, slots = sys.argv[2], int(sys.argv[3])
out = []
for step in sys.argv[4:]:
    load, now = step.split("@")
    loads = None if load == "?" else {"high": (2, 2, 2), "low": (.1, .1, .1), "spike": (3, .9, .9), "mid": (.9, .9, .9)}[load]
    out.append(str(adm.adaptive(root, slots, loads, float(now))))
print(" ".join(out))
TALOS_adaptiveQm4Wz7Lp2Xc
steps() { mkdir -p "$SANDBOX/ad.$1"; python3 -I "$SANDBOX/adaptive.py" "$ADM" "$SANDBOX/ad.$1" "${@:2}" 2>&1; }
assert_eq "4 3 3 2 1 1" "$(steps a 4 spike@1000 high@1000 high@1060 high@1120 high@1240 high@9000)" \
  "AC7 sustained load lowers the limit one step at a time, never below one; a spike changes nothing"
assert_eq "3 3 3 3 4" "$(steps b 4 high@1000 low@1100 mid@2000 '?@3000' low@4000)" \
  "AC7 the limit rises only after sustained headroom"
mkdir -p "$SANDBOX/ad.d/adaptive.json.tmp"
echo '{"limit": 3, "changed": 0}' > "$SANDBOX/ad.d/adaptive.json"
assert_eq "3" "$(steps d 4 high@1000 | tail -n 1)" "AC7 a limit that cannot be written stays the last one"
assert_eq "3 3 3" "$(steps c 4 high@1000 '?@9000' '?@99000')" "AC7 an unreadable load changes nothing"

printf '{"admission": {"verify_slots": 2, "mode": "adaptive"}}' > "$SANDBOX/talos.pipeline.json"
rm -rf "${TALOS_ADMISSION_DIR:?}"
hold v 2
out="$(TALOS_ADMISSION_LOAD="2 2 2" TALOS_ADMISSION_WAIT_S=1 bash "$GS/pipeline-verify.sh" -- true 2>&1)"
assert_eq "76" "$?" "AC7 under load the second slot of two is not given out" "$out"
release v "$HOLDER"
TALOS_ADMISSION_LOAD="unreadable" bash "$GS/pipeline-verify.sh" -- true >/dev/null 2>&1
assert_eq "0" "$?" "AC7 adaptive runs without a load reading"

# Provider slots: exercise the real agent's row writer and chain, not a
# synthetic runner-name map. The ready validator borrows a second profile.
provider_cases() {
  local -x TALOS_ADMISSION_DIR="$SANDBOX/provider-limits" RUNNER_LOG="$SANDBOX/provider.log"
  local source opt ref held
  mkdir -p "$SANDBOX/agents"
  cp -R "$TALOS_ROOT/agents/." "$SANDBOX/agents/"
  cp "$GS/pipeline-agent.sh" "$GS/provider-stub.sh"
  cp "$TALOS_ROOT/scripts/pipeline-agent.sh" "$GS/pipeline-agent.sh"
  provider_fixture() {
    reset_stubs; LEASE_RESET
    rm -rf "${SANDBOX:?}/.talos" "${SANDBOX:?}/.git/talos" "${TALOS_ADMISSION_DIR:?}"
    cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1,"claim":false},
      "admission":{"mode":"adaptive","provider_slots":['"$1"']},
      "roles":{"validator":true,"reviewer":true,"adversarial":true},
      "agents":{"model":"sonnet","capture_usage":false,
        "profiles":{"first":{"runner":"claude","mode":"native"},"second":{"runner":"claude","mode":"native"}},
        "roles":{"validator":{"profile":"second"},"adversarial":{"model":"opus"'"$2"'}}}}'
    printf '%s' '{"prs":[{"n":12,"issue":8,"head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","owner":false,"stage":"adversarial"}],"pr_total":1,"queued":[9],"held":[],"blocked":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
    printf '%s' '{"number":8,"title":"review","body":"body","labels":[],"state":"open"}' > "$STUB_DIR/view-issue.8"
    printf 'open\n' > "$STUB_DIR/pr-state.12"
    printf '%s' '{"labels":[],"state":"open"}' > "$STUB_DIR/view-pr.12"
    : > "$RUNNER_LOG"
  }
  exhaust() {
    STUB_CLAUDE_STDERR="You have hit your ${1:-}limit" STUB_CLAUDE_EXIT=1 \
      bash "$GS/pipeline-agent.sh" adversarial test >/dev/null 2>&1
  }
  for source in bare first; do
    for opt in '' --wait-retry; do
      ref=""; [ "$source" = bare ] || ref=',"profile":"first"'
      provider_fixture '"claude=2"' "$ref"
      exhaust
      STUB_CLAUDE_HOOK='echo "$TALOS_ROLE" >> "$STUB_DIR/started"' STUB_CLAUDE_STDOUT='CONFIRMED: ok' \
        rn --max-iterations 1 $opt
      assert_eq validator "$(cat "$STUB_DIR/started" 2>/dev/null)" \
        "AC1 $source $opt: only the other account starts" "$OUT $(cat "$ERR")"
      assert_not_contains "$(cat "$ERR")" 'wait-retry sleep=' "AC1 no startup or pass wait on $source"
    done
  done
  provider_fixture '"second=1"' ''
  exhaust
  rn --issue 8 --max-iterations 1
  assert_contains "$OUT" 'reason=provider-quota' "AC3 the unpooled role still waits" "$(cat "$ERR")"
  rm -f .talos/providers.json
  assert_contains "$(bash "$GS/talos.sh" next --issue 8)" 'stage=adversarial' "AC4 a reset restores the role"
  LEASE_RESET
  exhaust
  assert_contains "$(bash "$GS/talos.sh" next --issue 8)" 'reason=provider-quota' "AC4 a second exhaustion parks it again"

  provider_fixture '"claude=2"' ''
  exhaust 'Opus '
  assert_file_absent "$TALOS_ADMISSION_DIR/bare:claude/adaptive.json" "AC8 no account pressure for Opus"
  assert_contains "$(bash "$GS/pipeline-agent.sh" --availability developer)" 'ready bare:claude' "AC8 Sonnet is still usable"
  assert_contains "$(bash "$GS/pipeline-agent.sh" --availability adversarial)" 'model=opus' "AC8 Opus is not"

  provider_fixture '"claude=1"' ',"fallback":["second"]'
  python3 -I "$ADM" provider claude=1 bare:claude static bash -c "$LOOP" _ "$H/account" &
  held=$!
  wait_for test -s "$H/account.in"
  python3 -I "$ADM" provider claude=1 bare:claude static touch "$H/over" 2>/dev/null
  assert_eq 76 "$?" "another dispatch cannot race through a full account"
  assert_file_absent "$H/over" "no child started above the limit"
  TALOS_RUN_SAVES=1 bash "$GS/pipeline-agent.sh" adversarial test 2>"$ERR" >/dev/null
  assert_contains "$(cat "$ERR")" 'from=claude to=second' "AC2 a full primary uses its healthy fallback"
  release account "$held"
  STUB_CLAUDE_EXIT=1 STUB_CLAUDE_STDERR="You have hit your limit" \
    STUB_CLAUDE_HOOK='if [ "$TALOS_MODEL" != opus ]; then exit 0; fi' \
    bash "$GS/pipeline-agent.sh" adversarial test >/dev/null 2>&1
  # Lift only the fallback's own row if its inherited role also used Opus.
  python3 -I -c 'import json
p=".talos/providers.json"
rows=json.load(open(p)); rows.pop("profile:second:claude",None); json.dump(rows,open(p,"w"))'
  TALOS_RUN_SAVES=1 bash "$GS/pipeline-agent.sh" adversarial test 2>"$ERR" >/dev/null
  assert_contains "$(cat "$ERR")" 'from=claude to=second' "AC2 a down primary uses the profile fallback"

  # Keep the same issue head while a batch crosses a quota exit and restart.
  # The real reviewer and security dispatches pin profiles from the base.
  git commit -qm base --allow-empty && git push -q "$SANDBOX_ORIGIN_REPO" HEAD:refs/heads/main || exit 1
  provider_fixture '"claude=1"' ''
  draft_cfg '"timeout_ms":600000' ', "agents":{"capture_usage":false,"profiles":{"second":{"runner":"claude","mode":"native"}},"roles":{"developer":{"profile":"second"}}},"admission":{"provider_slots":["claude=1"]}'
  printf '%s' '{"number":9,"title":"review","body":"- [ ] AC1 regression (prose: fixture)","labels":[],"state":"open"}' > "$STUB_DIR/view-issue.9"
  draft_collect reviewer
  printf 'open\n' > "$STUB_DIR/pr-state.12"
  printf '%s' '{"labels":[],"state":"open"}' > "$STUB_DIR/view-pr.12"
  printf '%s' aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa > "$STUB_DIR/pr-head.12"
  STUB_CLAUDE_HOOK='case "$TALOS_ROLE" in
    reviewer) echo "CHANGES: 1 findings"; echo "1. file:1 retained-finding"; exit 0 ;;
    security) echo "You have hit your limit" >&2; exit 1 ;;
  esac' rn --issue 9 --max-iterations 1
  assert_contains "$OUT" 'reason=provider-quota' "AC5 interrupted batch exits on quota" "$(cat "$ERR")"
  rm -f .talos/providers.json
  # Stop another run when it queues for the remaining review. Neither
  # interruption is allowed to lose the findings or rerun the reviewer.
  python3 -I "$ADM" provider claude=1 bare:claude static bash -c "$LOOP" _ "$H/review" &
  held=$!
  wait_for test -s "$H/review.in"
  mkdir -p "$SANDBOX/wake"
  cat > "$SANDBOX/wake/sleep" <<'SLEEP'
#!/bin/sh
if grep -q 'wait-retry .*reason=provider-slot ' "$WAIT_LOG"; then
  bash "$STOP_RUN" run --stop >/dev/null
fi
exec /bin/sleep "$@"
SLEEP
  chmod +x "$SANDBOX/wake/sleep"
  PATH="$SANDBOX/wake:$PATH" WAIT_LOG="$ERR" STOP_RUN="$RUN" TALOS_RETRY_SLEEP_SCALE=0.1 \
    rn --issue 9 --max-iterations 1
  release review "$held"
  assert_contains "$OUT" 'reason=stop-requested' "AC5 a queued batch can be stopped" "$(cat "$ERR")"
  # Now allow the last review but stop in its developer fix round.
  python3 -I "$ADM" provider claude=1 profile:second:claude static bash -c "$LOOP" _ "$H/fix" &
  held=$!
  wait_for test -s "$H/fix.in"
  PATH="$SANDBOX/wake:$PATH" WAIT_LOG="$ERR" STOP_RUN="$RUN" TALOS_RETRY_SLEEP_SCALE=0.1 \
    STUB_CLAUDE_HOOK='echo "$TALOS_ROLE" >> "$STUB_DIR/after"; echo "CLEAR: ok"' \
    rn --issue 9 --max-iterations 1
  release fix "$held"
  assert_contains "$OUT" 'reason=stop-requested' "AC5 a queued fix can be stopped" "$(cat "$ERR")"
  : > "$RUNNER_LOG"
  STUB_CLAUDE_HOOK='echo "$TALOS_ROLE" >> "$STUB_DIR/after"
    printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$STUB_DIR/pr-head.12"; echo "pushed"' \
    rn --issue 9 --max-iterations 1
  assert_eq "security developer " "$(tr '\n' ' ' < "$STUB_DIR/after")" "AC5 resume the batch, not the completed reviewer" "$OUT $(cat "$ERR")"
  assert_contains "$(cat "$RUNNER_LOG")" 'retained-finding' "AC5 the fix brief keeps the review finding"

  # Only the provider-slot tick releases this holder. A new pass must see
  # the closure that arrived while it was queued, not dispatch the old answer.
  provider_fixture '"claude=1"' ''
  python3 -I "$ADM" provider claude=1 bare:claude static bash -c "$LOOP" _ "$H/blocked" &
  held=$!
  wait_for test -s "$H/blocked.in"
  cat > "$SANDBOX/wake/sleep" <<'SLEEP'
#!/bin/sh
if grep -q 'wait-retry .*reason=provider-slot ' "$WAIT_LOG"; then
  printf '%s' '{"number":8,"state":"closed","labels":[],"body":"body"}' > "$STUB_DIR/view-issue.8"
  touch "$SLOT_GO"
fi
exec /bin/sleep "$@"
SLEEP
  chmod +x "$SANDBOX/wake/sleep"
  PATH="$SANDBOX/wake:$PATH" WAIT_LOG="$ERR" SLOT_GO="$H/blocked.go" TALOS_RETRY_SLEEP_SCALE=0.1 \
    rn --issue 8 --max-iterations 1
  release blocked "$held"
  assert_contains "$OUT" "reason=issue-closed" "AC6 a closed issue is noticed after the slot wait"
  assert_eq "" "$(cat "$RUNNER_LOG")" "AC6 no stale prompt reaches the provider"

  mv "$GS/provider-stub.sh" "$GS/pipeline-agent.sh"
}
provider_cases

# #1738: the account limit rises on active admissions only. Time is driven
# locally, through the real claim and its end; only the child is replaced.
cat > "$SANDBOX/active.py" <<'TALOS_activeTz5Rb9Kc3Wn'
import importlib.util, os, sys
s = importlib.util.spec_from_file_location("adm", sys.argv[1])
a = importlib.util.module_from_spec(s)
s.loader.exec_module(a)
wall, mono = [1.0], [1.0]
a.time.time = lambda: wall[0]
a.time.monotonic = lambda: mono[0]
key, out = "", []

def tick(span, awake=None):
    wall[0] += span
    mono[0] += span if awake is None else awake

def quota():
    tick(1)
    a.main(["quota", "claude=3", key, "adaptive"])

def work(span, code=0, awake=None, during=None):
    """One admission; `during` happens halfway through it."""
    def execute(command, env, fd):
        tick(span / 2, awake)
        if during:
            during()
        tick(span / 2, awake)
        os.close(fd)
        return code
    a.execute = execute
    assert a.main(["provider", "claude=3", key, "adaptive", "child"]) == code

def limit():
    held = []
    while True:
        fd = a.provider_slot("claude=3", key, "adaptive", "probe")
        if fd is None:
            break
        held.append(fd)
    for fd in held:
        os.close(fd)
    out.append(len(held))

def after(*steps):
    """The limit at the next claim after these steps."""
    for step in steps:
        step()
    work(0)
    limit()

case = sys.argv[2]
key = "profile:%s:claude" % case
quota()
if case == "idle":
    after(lambda: tick(90000))
    after(lambda: work(239), lambda: tick(90000))
    after(lambda: work(1))
elif case == "steps":
    after(quota)
    after(lambda: work(9000))
    after()
    after(lambda: work(240))
    after(lambda: work(9000))
elif case == "interrupted":
    after(lambda: work(9000, code=143), lambda: work(9000, code=1))
    after(lambda: work(9000, during=quota))
    after(lambda: work(240))
elif case == "overlap":
    after(lambda: work(200, during=lambda: work(200)))
    after(lambda: work(40))
elif case == "suspended":
    after(lambda: work(9000, awake=1))
    after(lambda: work(240))
elif case == "old":
    with open(os.path.join(a.directory(), key, "adaptive.json"), "w") as f:
        f.write('{"limit": 1, "since": 5}')
    after(lambda: tick(90000))
    after(lambda: work(240))
print(*out)
TALOS_activeTz5Rb9Kc3Wn
while IFS='|' read -r case want why; do
  assert_eq "$want" "$(python3 -I "$SANDBOX/active.py" "$ADM" "$case" 2>&1)" "AC7 $why"
done <<'TALOS_activeCasesHd2Vx6Mq'
idle|2 2 3|idle time after a quota or between admissions is not headroom, active time adds up
steps|1 2 2 3 3|each step needs its own active time, up to the configured slots
interrupted|2 1 2|failed work and a sibling a quota interrupted raise nothing, new work does
overlap|2 3|admissions that overlap are not counted twice
suspended|2 3|the time a host was suspended is not active
old|1 2|a state file from before the active time keeps its limit
TALOS_activeCasesHd2Vx6Mq

# ── `run`: the wait is a wait to the code around it ──────────────────────────
export TALOS_ADMISSION_DIR="$SANDBOX/adm-run"
mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_wrapVm3kQzr81Hd'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
if [ "${1:-}" = next ]; then
  echo next >> "$d/journal"
  line="$(sed -n "$(grep -c '^next' "$d/journal")p" "$d/next.seq")"
  printf '%s\n' "${line:-stop reason=end-of-script}"   # a retried wait would never end
  exit 0
fi
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_wrapVm3kQzr81Hd

QA='action=dispatch stage=qa pr=12 issue=9'
# fx <verify.timeout_ms> <extra config members> <next answers...>
fx() {
  reset_stubs; LEASE_RESET; rm -rf "${SANDBOX:?}/.git/talos" "${SANDBOX:?}/.talos" "${TALOS_ADMISSION_DIR:?}"
  rm -f "${SANDBOX:?}/.git/talos-fix-resume.12"  # independent scenario, same fixture PR
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"qa": true}, "run": {"lanes_dir": "'"$SANDBOX"'/no-lanes"}, "admission": {"verify_slots": 1}, "verify": {"timeout_ms": '"$1$2"'}}'
  shift 2; printf '%s\n' "$@" > "$STUB_DIR/next.seq"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'open\n' > "$STUB_DIR/pr-state.12"
}
labelled() { journal | grep -E '^vcs (label-pr|label-issue|comment-issue|comment-pr|record-attempt)' || :; }

# AC4: QA behind a held slot: no label, no attempt, no verdict.
hook="cd '$SANDBOX' && TALOS_ADMISSION_WAIT_S=1 bash '$GS/pipeline-verify.sh' -- true; echo \$? > \"\$d/vrc\""
fx 600000 '' "$QA"
printf '%s\n' "$hook" > "$STUB_DIR/hook.qa.1"
printf 'BLOCKED: environment: verify-slot\n' > "$STUB_DIR/message.qa"
hold q
rn --issue 9 --max-iterations 3
release q "$HOLDER"
assert_eq "76" "$(cat "$STUB_DIR/vrc" 2>/dev/null)" "AC4 QA's verification behind a held slot exits 76" "$(cat "$ERR")"
assert_contains "$OUT" "stop action=wait reason=verify-slot" "AC4 the run ends on a retryable wait" "$(cat "$ERR")"
assert_eq "" "$(labelled)" "AC4 no label, no attempt, no BLOCKED verdict"

# The ending decides, not the record: <record>|<final message>|<stop line>.
while IFS='|' read -r rec msg want; do
  fx 600000 '' "$QA"
  printf 'printf "%%s\\n" "%s" > "${TALOS_ADMISSION_WAIT_DIR:?}/00000000000000000001-1"\n' "$rec" > "$STUB_DIR/hook.qa.1"
  printf '%s\n' "$msg" > "$STUB_DIR/message.qa"
  rn --issue 9 --max-iterations 1
  assert_contains "$OUT" "$want" "AC4 record '$rec', ending '$msg'" "$(cat "$ERR")"
done <<'TALOS_endingsRk4Pz9Vd2Ma'
3 waiting|BLOCKED: verify: timed out after 600000 ms|stop action=wait reason=verify-slot
3 held|BLOCKED: verify: timed out after 600000 ms|stop reason=verify-timeout
3 timeout|BLOCKED: the suite needs a secret|stop reason=stage-blocked
TALOS_endingsRk4Pz9Vd2Ma
fx 600000 '' "$QA"
printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:ready"}], "body": "- [ ] AC1 the suite is green (prose: fixture)", "state": "open"}' > "$STUB_DIR/view-issue.9"
printf '%s\n' 'printf "3 timeout\n" > "${TALOS_ADMISSION_WAIT_DIR:?}/00000000000000000001-1"' > "$STUB_DIR/hook.qa.1"
printf 'FAIL: AC1 broke\n' > "$STUB_DIR/message.qa"
rn --issue 9 --max-iterations 1
assert_contains "$(journal)" "agent developer" "AC4 a QA FAIL after a slot timeout still gets its fix round" "$(cat "$ERR")"

# The driver retries a verify-slot wait soon, never further and further apart.
fx 600000 '' "$QA" "$QA"
printf 'BLOCKED: environment: verify-slot\n' > "$STUB_DIR/message.qa"
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --issue 9 --max-iterations 3
assert_contains "$(cat "$ERR")" "wait-retry sleep=60 reason=verify-slot attempt=2" "AC2 the retried wait does not back off past its place"

# `done`, for the LLM loop: the ending is a wait, nothing is recorded.
while IFS='|' read -r msg want; do
  fx 600000 '' "$QA"; : > "$STUB_DIR/journal"
  out="$(printf '%s\n' "$msg" | bash "$GS/talos.sh" done developer --issue 9 --verdict BLOCKED --summary-file - 2>"$ERR")"
  assert_contains "$out" "next=$want" "AC4 done answers $want to '$msg'" "$(cat "$ERR")"
  assert_eq "" "$(labelled)$(journal | grep '^hooks post_stage' || :)" "AC4 done records nothing for '$msg'"
done <<'TALOS_doneQx7Lm3Ns8Jw'
BLOCKED: environment: verify-slot|redispatch
BLOCKED: environment: stop-requested|stop
TALOS_doneQx7Lm3Ns8Jw

# AC6: the driver's teardown after a timed-out verify never waits.
fx 600000 ', "teardown": ["touch torn.driver"]' "$QA"
printf 'BLOCKED: verify: timed out after 600000 ms\n' > "$STUB_DIR/message.qa"
rm -f torn.driver; hold w
TALOS_ADMISSION_WAIT_S=60 rn --issue 9 --max-iterations 1
assert_file_exists "torn.driver" "AC6 the driver's teardown does not queue for a slot" "$(cat "$ERR")"
release w "$HOLDER"

# AC6: the run's wait for remote CI holds no slot.
fx 600000 '' "$QA"
cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"qa": true}, "run": {"lanes_dir": "'"$SANDBOX"'/no-lanes"}, "admission": {"verify_slots": 1}, "ci": {"parallel_with_qa": false}, "merge": {"required_checks": ["ci"]}, "verify": {"qa_mode": "ci", "timeout_ms": 600000}}'
printf 'env -u TALOS_ADMISSION_HELD TALOS_ADMISSION_WAIT_S=0 python3 -I "%s" run --slots 1 -- true >/dev/null 2>&1; echo $? >> "$d/ci.slot"\n' "$ADM" > "$STUB_DIR/hook.pr-checks-required"
draft_ready
rn --issue 9 --max-iterations 1
assert_eq "0" "$(head -n 1 "$STUB_DIR/ci.slot" 2>/dev/null)" "AC6 no slot is held while the run waits for remote CI" "$(cat "$ERR")"

# AC3, AC5: the driver's own qa-run (a clamped QA) waits for a slot.
# start <tag>: `run` in the background, returned once it is queued.
start() {
  fx 700000 '' "$QA"; hold "$1"
  : > "$SANDBOX/run.err"
  TALOS_LEASE_TTL_S=3 TALOS_LEASE_RENEW_S=1 bash "$GS/talos.sh" run --issue 9 > "$SANDBOX/run.out" 2> "$SANDBOX/run.err" &
  RUNPID=$!
  wait_for waiting
}
expires() { sed -n 's/^issue=9 .*expires=\([0-9]*\).*/\1/p' "$LEASE" 2>/dev/null | head -n 1; }
later() { [ "$(expires)" -gt "$(($1 + 3))" ]; }
start r1; assert_eq "0" "$?" "AC3 the driver's qa-run waits for the held slot" "$(cat "$SANDBOX/run.err")"
e="$(expires)"
assert_eq "0" "$(wait_for later "${e:-0}"; echo $?)" "AC3 the lease is renewed past its TTL while the run waits"
bash "$GS/talos.sh" run --stop >/dev/null 2>&1
wait_for grep -q 'stop reason=stop-requested' "$SANDBOX/run.out"
assert_eq "0 full" "$? $(free)" "AC5 run --stop ends the waiting run while the slot is still held" "$(cat "$SANDBOX/run.out" "$SANDBOX/run.err")"
release r1 "$HOLDER"; wait "$RUNPID"

# AC5: a developer fix round that was waiting is kept for the next run.
FIX='action=dispatch stage=qa pr=12 issue=9'
fx 600000 '' "$FIX" "$FIX"
printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:ready"}], "body": "- [ ] AC1 the suite is green (prose: fixture)", "state": "open"}' > "$STUB_DIR/view-issue.9"
printf 'FAIL: the suite broke\n' > "$STUB_DIR/message.qa.1"
printf '%s\n' "cd '$SANDBOX' && bash '$GS/pipeline-verify.sh' -- true; echo \$? > \"\$d/vrc\"" > "$STUB_DIR/hook.developer.1"
printf 'BLOCKED: environment: stop-requested\n' > "$STUB_DIR/message.developer"
hold s
: > "$SANDBOX/run.err"
bash "$GS/talos.sh" run --issue 9 > "$SANDBOX/run.out" 2> "$SANDBOX/run.err" &
RUNPID=$!
wait_for waiting
assert_eq "0" "$?" "AC5 the fix round's verification waits for the held slot" "$(cat "$SANDBOX/run.err")"
bash "$GS/talos.sh" run --stop >/dev/null 2>&1
wait "$RUNPID"
assert_eq "76 full" "$(cat "$STUB_DIR/vrc" 2>/dev/null) $(free)" "AC5 the waiting verify ends on the stop request, the slot still held"
assert_contains "$(cat "$SANDBOX/run.out")" "stop reason=stop-requested" "AC5 the run ends stop-requested" "$(cat "$SANDBOX/run.err")"
assert_contains "$(head -n 2 "$SANDBOX/.git/talos-fix-resume.12" 2>/dev/null | tr '\n' ' ')" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa qa" \
  "AC5 the fix round is kept for the next run" "$(cat "$SANDBOX/run.out" "$SANDBOX/run.err")"
release s "$HOLDER"

# A red check that got no slot is still owed, and after any wait it looks again.
mv "$GS/pipeline-criteria.sh" "$GS/criteria-real.sh"
printf '%s\n' '#!/usr/bin/env bash' 'd="${STUB_DIR:?}"; echo "criteria $*" >> "$d/journal"' \
  '[ "$1" != red-check ] || [ ! -f "$d/hook.red" ] || . "$d/hook.red"' > "$GS/pipeline-criteria.sh"
DEV='action=dispatch stage=developer issue=9'
owed="$SANDBOX/.git/talos-red-owed.12"
devfx() {
  rm -f "${SANDBOX:?}/.git"/talos-red-owed.*
  fx 600000 '' "$DEV"
  printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:dev"}], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.9"
  printf 'https://github.com/acme/widget/pull/12\nimplemented\n' > "$STUB_DIR/message.developer"
}
devfx
# No slot three times over, so a driver that only loops on it still ends.
echo 'echo x >> "$d/red.n"; [ "$(grep -c . "$d/red.n")" -gt 3 ] || exit 76' > "$STUB_DIR/hook.red"
rn --issue 9 --max-iterations 1
assert_contains "$OUT" "stop action=wait reason=verify-slot" "AC4 a red check with no slot ends the run on the wait" "$(cat "$ERR")"
assert_file_exists "$owed" "AC4 and the check is still owed"
rm -f "$STUB_DIR/hook.red"; : > "$STUB_DIR/journal"
printf '%s\n' 'action=dispatch stage=reviewer pr=12 issue=9' > "$STUB_DIR/next.seq"
printf 'APPROVED: ok\n' > "$STUB_DIR/message.reviewer"
rn --issue 9 --max-iterations 1
assert_eq "criteria red-check agent reviewer" \
  "$(journal | grep -oE '^(criteria red-check|agent reviewer)' | tr '\n' ' ' | sed 's/ $//')" \
  "AC4 the next run does it before the review" "$(cat "$ERR")"
assert_file_absent "$owed" "AC4 once done it is no longer owed"
printf 'printf "closed\\n" > "$d/pr-state.12"\n' > "$SANDBOX/gone.closed"
printf 'printf "open\\npipeline:blocked\\n" > "$d/pr-state.12"\n' > "$SANDBOX/gone.blocked"
for gone in closed blocked; do
  devfx
  { printf '%s\n' 'printf "3 held\n" > "${TALOS_ADMISSION_WAIT_DIR:?}/00000000000000000001-1"'
    cat "$SANDBOX/gone.$gone"
    printf '%s\n' 'echo "red-check: MISMATCH AC1"; exit 1'; } > "$STUB_DIR/hook.red"
  rn --issue 9 --max-iterations 1
  assert_eq "1 0" "$(journal | grep -c '^criteria red-check') $(journal | grep -cE '^(criteria revise-spec|vcs comment-issue 9|vcs label-pr 12 --add pipeline:blocked)')" \
    "AC4 after a wait a $gone PR gets no write" "$(cat "$ERR")"
done
# An owed check that cannot run lets nothing go on: <fault>|<stop line>.
while IFS='|' read -r fault want; do
  for act in 'merge pr=12 issue=9' 'dispatch stage=reviewer pr=12 issue=9'; do
    merge_fixture "$ALL_APPROVALS" ', "admission": {"verify_slots": 1}'
    draft_ready
    printf 'action=%s\n' "$act" > "$STUB_DIR/next.seq"
    : > "$owed"
    case "$fault" in
      head) echo '[ -f "$d/failed" ] || { : > "$d/failed"; exit 1; }' > "$STUB_DIR/hook.pr-head" ;;
      held) printf 'issue=9 held=%s expires=%s pid=%s\n' "$(date +%s)" "$(($(date +%s) + 600))" "$$" > "$LEASE" ;;
      ledger) echo 'issue=9 held=1 expires=x pid=1' > "$LEASE" ;;
    esac
    rn --issue 9 --max-iterations 1 < /dev/null   # stdin is the case list
    assert_contains "$OUT" "$want" "AC4 owed check, $fault, ${act%% *}: the run stops" "$(cat "$ERR")"
    assert_eq "0 kept" "$(journal | grep -cE '^(agent reviewer|vcs merge-pr)') $([ -f "$owed" ] && echo kept || echo gone)" \
      "AC4 owed check, $fault, ${act%% *}: nothing goes on and it stays owed" "$(cat "$ERR")"
  done
done <<'TALOS_owedWc6Hy3Tb8Ne'
head|stop reason=head-unresolved
held|stop action=wait reason=lease
ledger|stop reason=state-unavailable
TALOS_owedWc6Hy3Tb8Ne
devfx; mkdir "$owed"
rn --issue 9 --max-iterations 1
assert_contains "$OUT" "stop reason=state-unavailable" "AC4 a check that cannot be recorded as owed stops the run" "$(cat "$ERR")"
assert_not_contains "$(journal)" "criteria red-check" "AC4 before it starts"
rmdir "${owed:?}"
mv "$GS/criteria-real.sh" "$GS/pipeline-criteria.sh"

# AC5: the unfinished work of a developer that got no slot leaves the checkout.
# What may be saved is the PR gate's rule: the real script answers it.
{ printf '%s\n' '#!/usr/bin/env bash' "[ \"\$1\" != forbidden-files-judge ] || exec bash '$TALOS_ROOT/scripts/pipeline-vcs.sh' \"\$@\""
  cat "$GS/pipeline-vcs.sh"; } > "$SANDBOX/vcs-stub"
mv "$SANDBOX/vcs-stub" "$GS/pipeline-vcs.sh"
git init -q --bare "$HOME/origin-1737.git"
git remote set-url origin "$HOME/origin-1737.git" 2>/dev/null || git remote add origin "$HOME/origin-1737.git"
printf '/*\n!/work.txt\n' >> .git/info/exclude
printf 'one\n' > work.txt
git add -f work.txt && git commit -qm work && git branch -qM main && git push -q origin main
fx 600000 '' 'action=dispatch stage=qa pr=12 issue=9'
printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:ready"}], "body": "- [ ] AC1 the suite is green (prose: fixture)", "state": "open"}' > "$STUB_DIR/view-issue.9"
printf 'FAIL: the suite broke\n' > "$STUB_DIR/message.qa.1"
printf '%s\n' "cd '$SANDBOX' && git checkout -qb fix/issue-9-x && git push -q origin fix/issue-9-x 2>/dev/null && printf 'unfinished\n' >> work.txt" > "$STUB_DIR/hook.developer.1"
printf 'BLOCKED: environment: verify-slot\n' > "$STUB_DIR/message.developer"
rn --issue 9 --max-iterations 1
assert_contains "$OUT" "stop action=wait reason=verify-slot" "AC5 the developer's slot wait ends the run" "$(cat "$ERR")"
assert_eq "one refs/talos/wip/9/developer" "$(tail -n 1 work.txt) $(git for-each-ref --format='%(refname)' refs/talos/wip)" \
  "AC5 its uncommitted work is saved and out of the checkout" "$(cat "$ERR")"

finish
