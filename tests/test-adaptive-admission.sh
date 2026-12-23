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
  TALOS_ADMISSION_WAIT_DIR TALOS_ADMISSION_WAIT_S TALOS_ADMISSION_LOAD TALOS_QA_TORN_DOWN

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
# hold <tag> [<slots>]: a holder that keeps a slot until `release <tag>`.
hold() {
  rm -f "$H/$1.in" "$H/$1.go"
  python3 -I "$ADM" run --slots "${2:-1}" -- bash -c '
    : > "$1.in"; i=0; while [ ! -f "$1.go" ] && [ "$i" -lt 1200 ]; do sleep 0.1; i=$((i + 1)); done' \
    _ "$H/$1" >/dev/null 2>&1 &
  HOLDER=$!
  wait_for test -f "$H/$1.in"
}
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

# ── AC2: freed on exit, failure and kill; waiters in order ───────────────────
bash "$GS/pipeline-verify.sh" -- bash -c 'exit 3' >/dev/null 2>&1
assert_eq "3 free" "$? $(free)" "AC2 a failing holder keeps its status and frees the slot"
hold k
assert_eq "full" "$(free)" "AC2 the slot is taken while its holder runs"
kill -9 "$HOLDER" 2>/dev/null; wait "$HOLDER" 2>/dev/null
assert_eq "free" "$(free)" "AC2 a killed holder frees the slot"
: > "$H/k.go"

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

# A stage's timeout does not count the wait: the supervisor adds it back.
TMO="$(sed -n "/read -r -d '' _TMO_PL <<'PLEOF'/,/^PLEOF\$/p" "$TALOS_ROOT/scripts/pipeline-agent.sh" | sed '1d;$d')"
mkdir -p "$SANDBOX/waited"
TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" perl -e "$TMO" 1 developer sleep 3 >/dev/null 2>&1
assert_eq "124" "$?" "AC4 a stage with no wait times out as before"
printf '5 held\n' > "$SANDBOX/waited/00000000000000000001-1"
TALOS_ADMISSION_WAIT_DIR="$SANDBOX/waited" perl -e "$TMO" 1 developer sleep 3 >/dev/null 2>&1
assert_eq "0" "$?" "AC4 a slot wait is added to the stage timeout"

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
assert_eq "3 3 3" "$(steps c 4 high@1000 '?@9000' '?@99000')" "AC7 an unreadable load changes nothing"

printf '{"admission": {"verify_slots": 2, "mode": "adaptive"}}' > "$SANDBOX/talos.pipeline.json"
rm -rf "${TALOS_ADMISSION_DIR:?}"
hold v 2
out="$(TALOS_ADMISSION_LOAD="2 2 2" TALOS_ADMISSION_WAIT_S=1 bash "$GS/pipeline-verify.sh" -- true 2>&1)"
assert_eq "76" "$?" "AC7 under load the second slot of two is not given out" "$out"
release v "$HOLDER"
TALOS_ADMISSION_LOAD="unreadable" bash "$GS/pipeline-verify.sh" -- true >/dev/null 2>&1
assert_eq "0" "$?" "AC7 adaptive runs without a load reading"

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

# A verify timeout after a wait is the wait's fault, not the PR's.
fx 600000 '' "$QA"
printf '%s\n' 'printf "3 held\n" > "${TALOS_ADMISSION_WAIT_DIR:?}/00000000000000000001-1"' > "$STUB_DIR/hook.qa.1"
printf 'BLOCKED: verify: timed out after 600000 ms\n' > "$STUB_DIR/message.qa"
rn --issue 9 --max-iterations 3
assert_contains "$OUT" "stop action=wait reason=verify-slot" "AC4 a timeout after a slot wait is a wait, not a block" "$(cat "$ERR")"
assert_eq "" "$(labelled)" "AC4 and writes no label"

# AC6: the driver's teardown after a timed-out verify never waits.
fx 600000 ', "teardown": ["touch torn.driver"]' "$QA"
printf 'BLOCKED: verify: timed out after 600000 ms\n' > "$STUB_DIR/message.qa"
rm -f torn.driver; hold w
TALOS_ADMISSION_WAIT_S=60 rn --issue 9 --max-iterations 1
assert_file_exists "torn.driver" "AC6 the driver's teardown does not queue for a slot" "$(cat "$ERR")"
release w "$HOLDER"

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

finish
