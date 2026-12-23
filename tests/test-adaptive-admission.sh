#!/usr/bin/env bash
# test-adaptive-admission.sh -- opt-in host-wide slots (pipeline-admission.py):
# resource-heavy verification and one pool per provider, shared by every driver
# of the host. Off unless configured.
set -u
. "$(dirname "$0")/helpers.sh"
# The `run` harness (its sandbox, stubs and fixtures), none of its own cases.
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null
# This suite may itself run under an admitted verify.
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_RESOURCE_SLOTS TALOS_ADMISSION_HELD TALOS_ADMISSION_DOWN TALOS_FULL_ROLES

RUN_GS="$GS" RUN_STUB_DIR="$STUB_DIR"
GS="$SANDBOX/gsa"
mkdir -p "$GS"
cp -R "$TALOS_ROOT"/scripts/. "$GS/"
ADM="$GS/pipeline-admission.py"
export TALOS_ADMISSION_DIR="$SANDBOX/admission"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
adm() { python3 -I "$ADM" "$@"; }
free() { adm try --pool "$1" --slots "${2:-1}" >/dev/null 2>&1 && printf free || printf full; }
# hold <pool> <tag> [<slots>]: a holder that keeps a slot until `release <tag>`.
hold() {
  mkfifo "$SANDBOX/$2.in" "$SANDBOX/$2.go"
  # python3 itself, not the adm function: $! must be the process that holds.
  python3 -I "$ADM" run --pool "$1" --slots "${3:-1}" -- bash -c 'echo > "$1.in"; read -r _ < "$1.go"' _ "$SANDBOX/$2" >/dev/null 2>&1 &
  HOLDER=$!
  read -r _ < "$SANDBOX/$2.in"
}
release() { echo > "$SANDBOX/$1.go"; wait "$2"; rm -f "$SANDBOX/$1.in" "$SANDBOX/$1.go"; }
# queue <fd> <pool> <cmd...>: a claimant, returned once it says it is queued
# (LINE); <fd> stays open on its stderr.
queue() {
  local _fd="$1"
  mkfifo "$SANDBOX/q$_fd"
  python3 -I "$ADM" run --pool "$2" --slots 1 -- "${@:3}" 2> "$SANDBOX/q$_fd" &
  WAITER=$!
  eval "exec $_fd< \"$SANDBOX/q$_fd\""
  LINE=""; read -r -t 30 LINE <&"$_fd"
  rm -f "$SANDBOX/q$_fd"
}

# ── AC63: shared, independent pools ──────────────────────────────────────────
hold verify h1 2; h1=$HOLDER
hold verify h2 2; h2=$HOLDER
assert_eq "full" "$(free verify 2)" "AC63 two claims fill a cap of two"
mkfifo "$SANDBOX/third.err"
python3 -I "$ADM" run --pool verify --slots 2 -- bash -c 'exit 3' 2> "$SANDBOX/third.err" &
third=$!
exec 8< "$SANDBOX/third.err"; LINE=""; read -r -t 30 LINE <&8
assert_contains "$LINE" "waiting" "AC63 a claim past the shared cap queues"
release h1 "$h1"; wait "$third"
assert_eq "3" "$?" "AC63 the waiter runs once a slot frees and keeps its exit status"
exec 8<&-
release h2 "$h2"

hold provider-codex a
assert_eq "full free free" "$(free provider-codex) $(free provider-claude) $(free verify 2)" \
  "AC63 a full provider pool leaves the other pools free"
release a "$HOLDER"
assert_eq "free" "$(free provider-codex)" "AC63 the slot is free as soon as the command ends"

# ── AC64: stale holders, cancellation, starvation ────────────────────────────
hold verify b
kill -9 "$HOLDER" 2>/dev/null; wait "$HOLDER" 2>/dev/null
assert_eq "free" "$(free verify)" "AC64 a killed holder leaves no stale lease"
echo > "$SANDBOX/b.go"   # its orphaned command ends too

rm -f "$TALOS_ADMISSION_DIR/log.jsonl"
hold verify c
queue 8 verify touch "$SANDBOX/cancelled.ran"
kill "$WAITER"; wait "$WAITER" 2>/dev/null; exec 8<&-
queue 8 verify touch "$SANDBOX/next.ran"; first=$WAITER
assert_contains "$LINE" "waiting" "AC64 a waiter does not run while the slot is held"
queue 9 verify true
assert_contains "$LINE" "waiting" "AC64 a waiter behind a waiter says so too"
release c "$HOLDER"; wait "$first" "$WAITER"; exec 8<&- 9<&-
assert_file_exists "$SANDBOX/next.ran" "AC64 the next waiter is not starved"
assert_file_absent "$SANDBOX/cancelled.ran" "AC64 a cancelled waiter never runs"
assert_eq "2" "$(grep -c '"event": "admission_wait"' "$TALOS_ADMISSION_DIR/log.jsonl" 2>/dev/null)" \
  "AC62 every queued claim records its wait, the turnstile's included"

# ── AC64: the adaptive limit ─────────────────────────────────────────────────
obs() { adm observe --pool "${POOL:-p}" --slots 4 --sample "$1" --now "$2" "${@:3}"; }
assert_eq "4 4 3" "$(obs pressured 1000) $(obs pressured 1060) $(obs pressured 1120)" \
  "AC64 only sustained pressure lowers the limit"
assert_eq "3 3 4" "$(obs headroom 1200) $(obs headroom 1320) $(obs headroom 1440)" \
  "AC64 recovery needs headroom for twice as long"
assert_eq "4 4 4" "$(obs pressured 1500) $(obs unknown 1620) $(obs pressured 1740)" \
  "AC64 an unavailable signal changes nothing and restarts the clock"
assert_eq "4 4" "$(obs pressured 5000) $(obs pressured 9000)" "AC64 samples far apart are not sustained"
POOL=r
assert_eq "3 4 4" "$(obs pressured 100 --hard) $(obs headroom 1300) $(obs headroom 2500)" \
  "AC64 a lowered provider limit recovers from samples far apart"
POOL=q
assert_eq "3 3 2 1 1" "$(obs pressured 100 --hard) $(obs pressured 110 --hard) $(obs pressured 300 --hard) $(obs pressured 500 --hard) $(obs pressured 700 --hard)" \
  "AC64 quota exhaustion lowers at once, once per window, never below one"
hold q d
assert_eq "full free" "$(adm try --pool q --slots 4 --mode adaptive >/dev/null 2>&1 && printf free || printf full) $(free q 4)" \
  "AC64 the adaptive limit caps claims; static mode keeps the configured slots"
release d "$HOLDER"
obs pressured 2000 --hard --down-s 600 >/dev/null
assert_eq "600 " "$(adm down --pool q --slots 4 --now 2000) $(adm down --pool q --slots 4 --now 2600)" \
  "AC64 an exhausted quota marks its pool down until the reset"
TALOS_ADMISSION_LOAD=unavailable adm run --pool verify --slots 2 --mode adaptive -- true
assert_eq "0" "$?" "AC64 adaptive runs without a load signal"

# ── Static default and the verify runner ─────────────────────────────────────
export TALOS_ADMISSION_DIR="$SANDBOX/adm2"
printf '{}' > "$PIPELINE_CONFIG"
bash "$GS/pipeline-verify.sh" -- true >/dev/null 2>&1
assert_file_absent "$TALOS_ADMISSION_DIR" "AC64 with no admission key nothing is claimed"
printf '{"admission": {"verify_slots": 1}}' > "$PIPELINE_CONFIG"
out="$(bash "$GS/pipeline-verify.sh" -- bash -c '
  python3 -I "$1" try --pool verify --slots 1 || echo held
  bash "$2" -- echo nested
  exit 5' _ "$ADM" "$GS/pipeline-verify.sh" 2>/dev/null)"
assert_eq "5 held nested" "$? $(printf '%s' "$out" | tr '\n' ' ')" \
  "AC63 verification holds one slot, nested verify does not deadlock"
assert_eq "free" "$(free verify)" "AC64 the verify slot is not held after verification (CI waits)"

# ── AC64: a throttled provider never blocks an eligible sibling ──────────────
export STUB_DIR="$SANDBOX/stub" TALOS_ADMISSION_DIR="$SANDBOX/adm3"
mkdir -p "$STUB_DIR"
printf '#!/usr/bin/env bash\ncat "${STUB_DIR:?}/collect.json"\n' > "$GS/pipeline-status-file.sh"
{ printf '%s\n' '#!/usr/bin/env bash' 'echo "$*" >> "${STUB_DIR:?}/reads"'
  printf '%s\n' '[ "$1" != view-issue ] || echo '\''{"number": 11, "labels": [{"name": "pipeline:confirmed"}], "body": "", "state": "open"}'\'''; } > "$GS/pipeline-vcs.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"
cfg() {  # <issues.max_parallel> [<admission JSON>]
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": %s}, "agents": {"roles": {"reviewer": {"runner": "codex"}, "docs": {"profile": "local"}}, "profiles": {"local": {"runner": "claude"}}}%s}' \
    "$1" "${2:+,\"admission\": $2}" > "$PIPELINE_CONFIG"
}
pr() { printf '{"n": %s, "issue": %s, "head": "a1", "owner": false, "stage": "%s"}' "$1" "$2" "$3"; }
printf '{"prs":[%s,%s],"pr_total":2,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"inflight":[],"capped":[]}' \
  "$(pr 1 11 reviewer)" "$(pr 2 12 security)" > "$STUB_DIR/collect.json"
nx() {
  rm -f "$LEASE"; : > "$STUB_DIR/reads"
  bash "$GS/talos.sh" next "$@" 2>"$SANDBOX/err" | grep -E '^(action|stop)'
}
slots='{"provider_slots": ["codex=1", "claude=1"]}'
cfg 4 "$slots"
assert_eq_ctx "action=dispatch stage=reviewer pr=1 issue=11" "$(nx)" \
  "AC64 a free pool routes as before" "$(cat "$SANDBOX/err")"
reads="$(grep -c . "$STUB_DIR/reads")"
hold provider-codex e
assert_eq_ctx "action=dispatch stage=security pr=2 issue=12" "$(nx)" \
  "AC64 a full provider pool is routed around" "$(cat "$SANDBOX/err")"
assert_eq "$reads" "$(grep -c . "$STUB_DIR/reads")" "AC64 routing around a full pool costs no extra provider read"
assert_eq "action=dispatch stage=reviewer pr=1 issue=11" "$(nx --issue 11)" \
  "AC63 a pinned issue keeps its stage and its PR when its pool is full"
cp "$STUB_DIR/collect.json" "$STUB_DIR/collect.keep"
printf '{"prs":[%s,%s],"pr_total":2,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"inflight":[],"capped":[]}' \
  "$(pr 1 11 reviewer)" "$(pr 2 12 ready)" > "$STUB_DIR/collect.json"
assert_contains "$(nx)" "action=wait reason=draft pr=2 issue=12" "AC64 a full pool does not hold up a sibling's ready step"
mv "$STUB_DIR/collect.keep" "$STUB_DIR/collect.json"
cfg 4
assert_eq "action=dispatch stage=reviewer pr=1 issue=11" "$(nx)" "AC64 static mode ignores the pools"
release e "$HOLDER"
hold provider-codex f
hold_codex=$HOLDER
hold provider-claude g
hold_claude=$HOLDER
cfg 4 "$slots"
assert_eq "action=dispatch stage=reviewer pr=1 issue=11" "$(nx)" \
  "AC64 with every pool full the first answer stands and waits its turn"
cfg 1 "$slots"
rm -f "$LEASE"
printf 'issue=99 held=%s expires=%s pid=%s\n' "$(date +%s)" "$(($(date +%s) + 900))" "$$" > "$LEASE"
out="$(bash "$GS/talos.sh" next 2>/dev/null)"
assert_contains "$out" "action=wait reason=cap" "AC63 admission never raises the issue ceiling"
release f "$hold_codex"
printf '{"prs":[%s,%s],"pr_total":2,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"inflight":[],"capped":[]}' \
  "$(pr 3 13 docs)" "$(pr 4 14 security)" > "$STUB_DIR/collect.json"
cfg 4 "$slots"
assert_eq "action=dispatch stage=docs pr=3 issue=13" "$(nx)" \
  "AC63 another profile behind the same runner has its own pool"
release g "$hold_claude"

# ── AC63/AC64 in `run`: the slot is held by the stage, the wait is checked ────
GS="$RUN_GS" STUB_DIR="$RUN_STUB_DIR" PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
export TALOS_ADMISSION_DIR="$SANDBOX/adm4"
mv "$GS/pipeline-agent.sh" "$GS/agent-stub.sh"
{ printf '%s\n' '#!/usr/bin/env bash' "case \"\$1\" in --resolve*) exec bash '$TALOS_ROOT/scripts/pipeline-agent.sh' \"\$@\" ;; esac" \
  'exec bash "$(dirname "$0")/agent-stub.sh" "$@"'; } > "$GS/pipeline-agent.sh"
mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_wrapVm3kQzr81Hd'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    echo "next down=${TALOS_ADMISSION_DOWN:-}" >> "$d/journal"
    line="$(sed -n "$(grep -c '^next' "$d/journal")p" "$d/next.seq")"
    printf '%s\n' "${line:-stop reason=end-of-script}"   # a retried wait would never end
    exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_wrapVm3kQzr81Hd
printf '%s\n' '#!/usr/bin/env bash' > "$GS/pipeline-criteria.sh"

REV='action=dispatch stage=reviewer pr=12 issue=9'
SEC='action=dispatch stage=security pr=12 issue=9'
QA='action=dispatch stage=qa pr=12 issue=9'
fx() {  # <extra config members> <next answers...>
  reset_stubs; LEASE_RESET; rm -rf "${SANDBOX:?}/.git/talos" "${SANDBOX:?}/.talos" "${TALOS_ADMISSION_DIR:?}"
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"qa": true, "reviewer": true, "security": true}, "run": {"lanes_dir": "'"$SANDBOX"'/no-lanes"}, "verify": {"timeout_ms": 3000}, '"$1"'}'
  shift; printf '%s\n' "$@" > "$STUB_DIR/next.seq"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'open\n' > "$STUB_DIR/pr-state.12"
}
agents() { journal | sed -n 's/^agent //p' | tr '\n' ' ' | sed 's/ $//'; }
one='"admission": {"provider_slots": ["claude=1"]}'
quota='printf "%s\n" "pipeline-agent: note reason=quota-limit runner=claude reset=read" "pipeline-agent: provider-quota-exhausted retry_after_s=60" > "$d/agerr"; printf 75 > "$d/agrc"'
ok='rm -f "$d/agerr" "$d/agrc"'

two='"admission": {"provider_slots": ["claude=1", "codex=1"]}, "agents": {"roles": {"security": {"runner": "codex"}}}'
fx "$two" "$REV" "$SEC" "$REV"
printf '%s\n' "python3 -I '$ADM' try --pool provider-claude --slots 1 || echo held > \"\$d/slot\"" "$quota" > "$STUB_DIR/hook.reviewer.1"
printf '%s\n' "$ok" > "$STUB_DIR/hook.security.1"
printf 'APPROVED: ok\n' > "$STUB_DIR/message.reviewer"; printf 'CLEAR: ok\n' > "$STUB_DIR/message.security"
rn
assert_eq "held" "$(cat "$STUB_DIR/slot" 2>/dev/null)" "AC63 the stage agent runs under its provider slot"
assert_eq "reviewer security" "$(agents)" "AC64 an exhausted provider does not end the run, its sibling runs" "$(cat "$ERR")"
assert_contains "$(journal)" "next down=reviewer=" "AC64 the next route is told which role is out of quota"
assert_contains "$OUT" "stop action=wait reason=provider-quota" "AC64 with no sibling left the run ends on the quota wait, no new call"

fx "$one" "$REV" "$REV" 'stop reason=end-of-script'
printf '%s\n' "$quota" > "$STUB_DIR/hook.reviewer.1"
printf '%s\n' "$ok" > "$STUB_DIR/hook.reviewer.2"
printf 'APPROVED: ok\n' > "$STUB_DIR/message.reviewer"
TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --wait-retry --max-iterations 1
assert_contains "$(journal)" "hooks throttle_wait provider-quota" "AC62 a slept-out quota wait is recorded" "$(cat "$ERR")"

# A wait for a slot is followed by the checks `next` made before it.
waiting() {  # <answer> <tag>: `run` started and queued for the held slot; fd 8 = its stderr
  fx "$one" "$1"; hold provider-claude "$2"
  rm -f "$SANDBOX/run.err"; mkfifo "$SANDBOX/run.err"
  bash "$GS/talos.sh" run --issue 9 > "$SANDBOX/run.out" 2> "$SANDBOX/run.err" &
  RUNPID=$!
  exec 8< "$SANDBOX/run.err"
  while read -r -t 60 LINE <&8; do case "$LINE" in *"waiting for a provider slot"*) return 0 ;; esac; done
  return 1
}
drain() { while read -r -t 30 LINE <&8; do :; done; }  # until the run ends
waiting "$REV" w1; assert_eq "0" "$?" "AC64 run says it waits for a slot"
printf 'open\npipeline:blocked\n' > "$STUB_DIR/pr-state.12"
release w1 "$HOLDER"; drain; wait "$RUNPID"; exec 8<&-
assert_eq "" "$(agents)" "AC64 an issue blocked during the wait is not dispatched" "$(cat "$SANDBOX/run.out")"
waiting "$REV" w3; printf 'closed\n' > "$STUB_DIR/pr-state.12"
release w3 "$HOLDER"; drain; wait "$RUNPID"; exec 8<&-
assert_eq "" "$(agents)" "AC64 a PR closed during the wait is not dispatched" "$(cat "$SANDBOX/run.out")"
waiting "$REV" w2
bash "$GS/talos.sh" run --stop >/dev/null 2>&1
drain
assert_eq " stop reason=stop-requested" "$(agents) $(grep -o 'stop reason=stop-requested' "$SANDBOX/run.out")" \
  "AC64 run --stop ends a queued run while the slot is still held"
release w2 "$HOLDER"; wait "$RUNPID"; exec 8<&-

fx '"admission": {"verify_slots": 1}' "$QA"
sed 's/"timeout_ms": 3000}/"timeout_ms": 3000, "teardown": ["touch torn.down"]}/' "$PIPELINE_CONFIG" > "$SANDBOX/cfg.new"
cp "$SANDBOX/cfg.new" "$PIPELINE_CONFIG"
printf 'BLOCKED: verify: timed out after 3s\n' > "$STUB_DIR/message.qa"
rm -f torn.down; hold verify t
rn --issue 9 --max-iterations 1
assert_file_exists "torn.down" "AC64 teardown does not queue for a verify slot" "$(cat "$ERR")"
release t "$HOLDER"

finish
