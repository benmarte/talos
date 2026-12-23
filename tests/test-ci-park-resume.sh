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
finish
