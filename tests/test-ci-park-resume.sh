#!/usr/bin/env bash
# One shared checkout, real driver/next/lease, isolated provider and agents.
set -u
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=init.defaultBranch GIT_CONFIG_VALUE_0=main
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec </dev/null
d=$STUB_DIR
printf '/*\n' >> .git/info/exclude
cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1},"roles":{"qa":true},"ci":{"parallel_with_qa":false},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","ci_wait_s":900,"timeout_ms":600000}}'
head_a=$(cat "$d/pr-head")
state() {
  printf '{"prs":[%s],"blocked":[],"held":[],"owners":[],"queued":[],"inflight":[],"capped":[]}' "$1" > "$d/collect.json"
}
a='{"n":12,"issue":9,"stage":"qa","head":"'$head_a'","owner":false}'
b='{"n":13,"issue":10,"stage":"qa","head":"'$head_a'","owner":false}'
state "$a,$b"
printf ready > "$d/pr-is-draft"; printf 1 > "$d/pr-is-draft.rc"
printf 'PASS: checks green\n' > "$d/message.qa"
printf 2 > "$d/pr-checks-required.12.rc"
printf 'pr-checks-required: pending or missing: build\n' > "$d/pr-checks-required.12.err"
export TALOS_NOW=1000
rn --max-iterations 1 --lane "$SANDBOX"
assert_eq 'qa:10:13' "$(cat "$d/agent.env" 2>/dev/null)" 'AC71 B uses the only slot without spending an iteration on A'
assert_not_contains "$(journal)" '--wait 900' 'AC71 no blocking provider poll'
assert_not_contains "$(journal)" 'record-attempt' 'AC71 no attempt on pending CI'
assert_file_absent .talos-lane-claim 'AC71 releases the lane'
assert_not_contains "$(cat "$LEASE" 2>/dev/null)" 'issue=9 ' 'AC71 releases A lease'
checks() { journal | grep -c '^vcs pr-checks-required 12'; }
before=$(journal | grep -c '^agent qa')
rn --issue 9 --max-iterations 1
assert_eq 1 "$(checks)" 'AC72 restart before due does not poll missing checks again'
assert_contains "$OUT" 'reason=ci-pending' 'AC73 targeted nonretry exits pending'
assert_eq 0 "$RC" 'AC73 pending is a clean stop'
assert_eq "$before" "$(journal | grep -c '^agent qa')" 'AC73 targeted wait never works B'
assert_eq 0 "$(journal | grep -c '^vcs pr-checks-required 12 --wait')" 'AC73 targeted restart never holds the slot for a provider wait'
state "$a"
export TALOS_NOW=1100
printf 0 > "$d/pr-checks-required.12.rc"; : > "$d/pr-checks-required.12.err"
printf 'printf '\''{"prs":[],"queued":[],"held":[],"owners":[],"blocked":[]}'\'' > "$d/collect.json"\n' > "$d/hook.qa.2"
cp "$d/hook.qa.2" "$d/hook.qa.1"
python3 -I - "$RUN" <<'TALOS_KDBs3kvWn2Yac'
import subprocess, sys
workers = [subprocess.Popen(['bash', sys.argv[1], 'run', '--max-iterations', '1'], stdout=subprocess.PIPE) for _ in range(2)]
for worker in workers:
    worker.communicate(timeout=40)
TALOS_KDBs3kvWn2Yac
assert_eq 1 "$(grep -c '^qa:9:12' "$d/agent.env")" 'AC72 simultaneous workers resume green A once'
state ''
rn --max-iterations 1
assert_eq 2 "$(checks)" 'AC72 closure does not poll or revive A'
state "$a"
printf 2 > "$d/pr-checks-required.12.rc"
rn --issue 9 --max-iterations 1
new=$(printf '%040d' 42); state "${a/$head_a/$new}"; printf '%s' "$new" > "$d/pr-head.12"
printf 1 > "$d/pr-checks-required.12.rc"
printf 'pr-checks-required: failed: build\n' > "$d/pr-checks-required.12.err"
rn --issue 9 --max-iterations 1
assert_eq 4 "$(checks)" 'AC72 force push invalidates a not-yet-due wait'
assert_eq 2 "$(grep -c '^qa:9:12' "$d/agent.env")" 'AC72 confirmed red reaches QA, not a generic fix'
state "${a/$head_a/$new}"
printf 'unsupported provider\n' > "$d/pr-checks-required.12.err"
rn --issue 9 --max-iterations 1
assert_eq 2 "$(grep -c '^qa:9:12' "$d/agent.env")" 'AC73 ambiguous check failure never authorizes QA'
# A retrying targeted driver must yield its claim even when no sibling is local.
printf 2 > "$d/pr-checks-required.12.rc"
printf '#!/bin/bash\nif [ "$1" = 0 ]; then\n  test -e .talos-lane-claim || touch "$STUB_DIR/yielded"\n  printf "9000000000000000000\\n" > .git/talos/run.stop\nelse exec /bin/sleep "$@"; fi\n' > "$d/sleep"
chmod +x "$d/sleep"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --lane "$SANDBOX" --wait-retry --max-iterations 1
assert_file_exists "$d/yielded" 'AC73 targeted retry sleeps without the lane'
assert_contains "$OUT" 'reason=stop-requested' 'AC73 stop while parked wins over retry'

# ── stop, dirty checkouts, yielded drivers, the pass cap ─────────────────────
two_prs() {  # PR 12 (issue 9) and its sibling 13, with fresh stubs, waits and leases
  reset_stubs; LEASE_RESET
  rm -rf "${SANDBOX:?}"/.git/talos/ci-* "${SANDBOX:?}"/.git/talos/run.stop
  cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1},"roles":{"qa":true},"ci":{"parallel_with_qa":false},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","ci_wait_s":900,"timeout_ms":600000}}'
  state "$a,$b"
  printf ready > "$d/pr-is-draft"; printf 1 > "$d/pr-is-draft.rc"
  printf 'PASS: checks green\n' > "$d/message.qa"
}
pending() {  # pending <pr>
  printf 2 > "$d/pr-checks-required.$1.rc"
  printf 'pr-checks-required: pending or missing: build\n' > "$d/pr-checks-required.$1.err"
}
export TALOS_NOW=5000

two_prs
# the fix gate wants a usable spec before it sends a developer
printf '{"number":9,"body":"- [ ] AC1 every row is kept (prose: fixture)","labels":[{"name":"pipeline:ready"}],"state":"open"}' > "$d/view-issue.9"
printf 'bash "%s" run --stop >/dev/null 2>&1\n' "$RUN" > "$d/hook.qa.1"
printf 'FAIL: the parser drops a row\n' > "$d/message.qa"
rn --issue 9 --max-iterations 1
assert_contains "$(journal)" 'agent developer' 'AC73 a stop during QA does not drop the gated fix round' "$OUT"

two_prs; pending 12
mkdir -p "$SANDBOX/sub"; printf 'kept\n' > "$SANDBOX/tracked.txt"
git add -f tracked.txt && git -c user.name=t -c user.email=t@example.invalid commit -qm tracked
printf 'edited\n' > "$SANDBOX/tracked.txt"
cd "$SANDBOX/sub" || exit 1
rn --max-iterations 1
cd "$SANDBOX" || exit 1
assert_not_contains "$(journal)" 'agent qa' 'AC71 dirty work above the start folder is never handed to another issue' "$OUT"
git checkout -q -- tracked.txt

two_prs; pending 12
cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1},"roles":{"qa":true},"pr":{"draft":true},"ci":{"parallel_with_qa":true},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","ci_wait_s":900,"timeout_ms":600000}}'
printf 'FAIL: ci-pending build\n' > "$d/message.qa"
rn --max-iterations 1
assert_eq 1 "$(journal | grep -c '^agent qa')" 'AC73 a pass that ran a stage counts toward --max-iterations' "$OUT"

# A retry run whose lane holds an untracked file when it comes back keeps waiting.
two_prs; pending 12
lane="$SANDBOX/lane-x"
git worktree add -q --detach "$lane" HEAD
cat > "$d/sleep" <<TALOS_sleepstubQ4mZt8Lc
#!/bin/bash
[ "\$1" = 0 ] || exec /bin/sleep "\$@"
if [ ! -e "$d/dirtied" ]; then
  : > "$d/dirtied"; printf '!dirty.txt\n' > "$lane/.gitignore"; : > "$lane/dirty.txt"
elif grep -q no-free-lane "$ERR"; then
  printf '9000000000000000000\n' > "$SANDBOX/.git/talos/run.stop"
fi
TALOS_sleepstubQ4mZt8Lc
chmod +x "$d/sleep"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --lane "$lane" --wait-retry --max-iterations 1
assert_contains "$(cat "$ERR")" 'reason=no-free-lane' 'AC73 a retry run keeps waiting when its lane came back dirty' "$OUT"
assert_contains "$OUT" 'reason=stop-requested' 'AC73 and it still ends on a stop request'
rm -f "${lane:?}/.gitignore" "${lane:?}/dirty.txt"

two_prs; pending 12
bash "$RUN" run --issue 9 --lane "$lane" --wait-retry > "$SANDBOX/parked.out" 2> "$SANDBOX/parked.err" &
parked=$!
for _ in $(seq 1 200); do
  grep -q 'wait-retry sleep=' "$SANDBOX/parked.err" 2>/dev/null && break
  /bin/sleep 0.1
done
OUT="$(TALOS_STOP_GRACE_S=2 bash "$RUN" run --stop --now 2>"$ERR")"
assert_contains "$OUT" 'stop=aborted pid=' 'AC73 run --stop --now ends a driver that yielded its lane' "$(cat "$SANDBOX/parked.err")"
kill -KILL "$parked" 2>/dev/null
wait "$parked" 2>/dev/null
assert_eq '' "$(ls "$SANDBOX"/.git/talos/runs/*.pid 2>/dev/null)" 'AC73 the stopped parked driver leaves no pid record'
git worktree remove --force "$lane"

# ── the real router (collect and next) ───────────────────────────────────────
gc="$SANDBOX/gct/scripts"
mkdir -p "$gc"
ln -s "$SANDBOX/templates" "$SANDBOX/gct/templates"
cp "$GS"/* "$gc/"
cp "$TALOS_ROOT/scripts/pipeline-status-file.sh" "$gc/"
other=$(printf '%040d' 7)
ALL='{"name":"qa:pass"},{"name":"docs:done"},{"name":"review:approved"},{"name":"security:approved"}'
NOQA='{"name":"docs:done"},{"name":"review:approved"},{"name":"security:approved"}'
listed() {  # listed <number> <branch> <head> <labels>
  printf '{"number":%s,"title":"t","headRefName":"%s","baseRefName":"main","isCrossRepository":false,"isDraft":false,"headRefOid":"%s","labels":[%s]}' "$@"
}
routed() {  # routed <labels of 12> <labels of 13>
  two_prs
  cfg_json '{"vcs":{"provider":"github","repo":"acme/widget"},"base_branch":"main","issues":{"max_parallel":1},"roles":{"qa":true,"docs":true,"reviewer":true,"security":true},"ci":{"parallel_with_qa":false},"merge":{"auto":true,"auto_sync":false,"required_checks":["build"]},"verify":{"qa_mode":"ci","timeout_ms":600000}}'
  LIST_PRS="[$(listed 12 fix/issue-9-x "$head_a" "$1"),$(listed 13 fix/issue-10-y "$other" "$2")]"
  LIST_ISSUES='[{"number":9,"title":"t","labels":[{"name":"pipeline:review"}],"body":""},{"number":10,"title":"u","labels":[{"name":"pipeline:review"}],"body":""}]'
  export LIST_PRS LIST_ISSUES
  printf '%s' "$other" > "$d/pr-head.13"
}
nxt() {  # nxt <now> [VAR=value...]: one `next`, with a free lease
  local now="$1"; shift
  LEASE_RESET
  env TALOS_NOW="$now" "$@" bash "$gc/talos.sh" next </dev/null 2>"$ERR"
}

routed "$ALL" "$ALL"; pending 12
printf 1 > "$d/pr-mergeable.12.rc"
assert_contains "$(nxt 1000)" 'action=merge pr=12' 'AC73 a conflicting PR with pending checks reaches the merge gate, not a CI wait'
assert_contains "$(nxt 1001 TALOS_RUN_PID=$$)" 'action=merge pr=12' 'AC73 and no wait record holds it on the next pass'

routed "$ALL" "$ALL"
printf 1 > "$d/pr-checks-required.12.rc"; printf 'could not read the jobs of pipeline\n' > "$d/pr-checks-required.12.err"
assert_contains "$(nxt 1000)" 'action=merge pr=13' 'AC73 one unreadable check read holds only its own PR' "$(cat "$ERR")"

routed "$ALL" "$ALL"; pending 12
nxt 1000 >/dev/null
assert_contains "$(nxt 2000 TALOS_RUN_PID=$$)" 'action=merge pr=13' 'AC72 a due merge wait still pending never runs ahead of runnable work' "$(cat "$ERR")"

routed "$NOQA" "$NOQA"; pending 12
TALOS_NOW=1000 bash "$gc/talos.sh" run --max-iterations 1 </dev/null >/dev/null 2>&1
assert_contains "$(journal)" 'agent qa' 'AC72 fixture: A parks and B is tested'
assert_contains "$(nxt 2000)" 'stage=qa pr=13' 'AC72 a due QA wait still pending never runs ahead of runnable work' "$(cat "$ERR")"
printf 1 > "$d/pr-mergeable.12.rc"
assert_contains "$(nxt 3000)" 'stage=qa pr=12' 'AC72 a parked PR that now conflicts is picked up for its base sync' "$(cat "$ERR")"
finish
