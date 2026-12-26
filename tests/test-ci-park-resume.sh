#!/usr/bin/env bash
# One shared checkout, real driver/next/lease, isolated provider and agents.
set -u
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=init.defaultBranch GIT_CONFIG_VALUE_0=main
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec </dev/null
d=$STUB_DIR
printf '/*\n' >> .git/info/exclude
printf 'kept\n' > tracked.txt
git add -f tracked.txt && git -c user.name=t -c user.email=t@example.invalid commit -qm tracked
git update-ref refs/remotes/origin/main HEAD   # a lane is given up only when pushed
head_a=$(cat "$d/pr-head")
state() {
  printf '{"prs":[%s],"blocked":[],"held":[],"owners":[],"queued":[],"inflight":[],"capped":[]}' "$1" > "$d/collect.json"
}
a='{"n":12,"issue":9,"stage":"qa","head":"'$head_a'","owner":false}'
b='{"n":13,"issue":10,"stage":"qa","head":"'$head_a'","owner":false}'
two_prs() {  # Independent scenarios only; restarts retain their pending fixes.
  reset_stubs; LEASE_RESET
  rm -f "${SANDBOX:?}"/.git/talos/run.stop "${SANDBOX:?}"/.git/talos-ci-dirty "${SANDBOX:?}"/.git/talos-fix-resume.*
  cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1},"roles":{"qa":true},"ci":{"parallel_with_qa":false},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","ci_wait_s":900,"timeout_ms":600000}}'
  state "$a,$b"
  printf '{"number":10,"body":"","labels":[{"name":"pipeline:review"}],"state":"open"}' > "$d/view-issue.10"
  printf ready > "$d/pr-is-draft"; printf 1 > "$d/pr-is-draft.rc"
  printf 'PASS: checks green\n' > "$d/message.qa"
}
two_prs
printf 2 > "$d/pr-checks-required.12.rc"
printf 'pr-checks-required: pending or missing: build\n' > "$d/pr-checks-required.12.err"
export TALOS_NOW=1000
rn --max-iterations 1 --lane "$SANDBOX"
assert_eq 'qa:10:13' "$(cat "$d/agent.env" 2>/dev/null)" 'AC71 B uses the only slot without spending an iteration on A'
assert_not_contains "$(journal)" '--wait 900' 'AC71 no blocking provider poll'
assert_not_contains "$(journal)" 'record-attempt' 'AC71 no attempt on pending CI'
summary="$(TALOS_NOW=1030 bash "$RUN" state --summary 2>"$ERR")"
assert_contains "$summary" 'CI PR #12 (#9) 30s' 'AC74 status measures elapsed external wait'
assert_not_contains "$summary" 'PR #12 (#9) at qa' 'AC74 a wait is not active QA'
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
printf 2 > "$d/pr-checks-required.12.rc"
printf 'pr-checks-required: unread: could not read the checks of PR #12\npr-checks-required: pending or missing: build\n' > "$d/pr-checks-required.12.err"
rn --issue 9 --max-iterations 1
assert_contains "$OUT" 'stop reason=state-unavailable' 'AC73 GitHub unread is not pending despite exit 2'
assert_eq '' "$(ls "$SANDBOX"/.git/talos/ci-*/12 2>/dev/null)" 'AC73 an unread targeted check creates no wait'
printf 'pr-checks-required: pending or missing: build\n' > "$d/pr-checks-required.12.err"
# A retrying targeted driver must yield its claim even when no sibling is local.
printf 2 > "$d/pr-checks-required.12.rc"
printf '#!/bin/bash\nif [ "$1" = 0 ]; then\n  test -e .talos-lane-claim || touch "$STUB_DIR/yielded"\n  printf "9000000000000000000\\n" > .git/talos/run.stop\nelse exec /bin/sleep "$@"; fi\n' > "$d/sleep"
chmod +x "$d/sleep"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --lane "$SANDBOX" --wait-retry --max-iterations 1
assert_file_exists "$d/yielded" 'AC73 targeted retry sleeps without the lane'
assert_contains "$OUT" 'reason=stop-requested' 'AC73 stop while parked wins over retry'

# ── stop, dirty lanes, yielded drivers, the pass cap ────────────────────────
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
mkfifo "$d/parked.fifo"; exec 7<> "$d/parked.fifo"   # the driver's sleep signals here
printf '#!/bin/bash\n[ "$1" = 7 ] || exec /bin/sleep "$@"\necho parked > "%s"\nexec /bin/sleep 60\n' "$d/parked.fifo" > "$d/sleep"
chmod +x "$d/sleep"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=7 bash "$RUN" run --issue 9 --lane "$lane" --wait-retry \
  > "$SANDBOX/parked.out" 2> "$SANDBOX/parked.err" 7>&- &
parked=$!
read -r -t 60 _ <&7
exec 7>&-
OUT="$(TALOS_STOP_GRACE_S=2 bash "$RUN" run --stop --now 2>"$ERR")"
assert_contains "$OUT" 'stop=aborted pid=' 'AC73 run --stop --now ends a driver that yielded its lane' "$(cat "$SANDBOX/parked.err")"
kill -KILL "$parked" 2>/dev/null
wait "$parked" 2>/dev/null
assert_eq '' "$(ls "$SANDBOX"/.git/talos/runs/*.pid 2>/dev/null)" 'AC73 the stopped parked driver leaves no pid record'
git worktree remove --force "$lane"

# ── a lane is given up without a PR branch in it ────────────────────────────
lanes="$SANDBOX/lanes"
laned() {  # PR 12 pending; home a on A's pushed branch, home b free
  two_prs; pending 12; state "$a"
  git worktree add -q -B fix/issue-9-x "$lanes/a" HEAD
  git worktree add -q --detach "$lanes/b" HEAD
  touch "$lanes/a/.talos-lane-home" "$lanes/b/.talos-lane-home"
  git update-ref refs/remotes/origin/fix/issue-9-x HEAD
  cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1},"roles":{"qa":true},"ci":{"parallel_with_qa":false},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","timeout_ms":600000},"run":{"lanes_dir":"'"$lanes"'"}}'
}
unlane() { git worktree remove --force "$lanes/a"; git worktree remove --force "$lanes/b"; }

# While it sleeps another driver dirties home a, the check turns red and a user
# setting changes: a benign one stays as pinned, a command ends the run.
user="$HOME/.talos/talos.pipeline.json"
mkdir -p "$HOME/.talos"
for edit in s/rebase/squash/ s/original/replaced/; do
  laned
  printf '{"map":{"enabled":false},"merge":{"method":"rebase"},"hooks":{"post_stage":"true original"}}' > "$user"
  printf '{"number":9,"body":"- [ ] AC1 every row is kept (prose: fixture)","labels":[{"name":"pipeline:ready"}],"state":"open"}' > "$d/view-issue.9"
  printf '{"comments":[]}' > "$d/read-comments"
  printf 'FAIL: the parser drops a row\n' > "$d/message.qa"
  printf 'https://github.com/acme/widget/pull/12\nkept the row\n' > "$d/message.developer"
  printf 'fix/issue-9-x\n' > "$d/pr-head-ref.out"
  cat > "$d/hook.developer.1" <<TALOS_movedpolicyK4vRt9Bz
printf '%s %s' "\$(basename "\$PWD")" "\$(bash "$GS/pipeline-config.sh" merge.method)" > "$d/moved"
( cd "$lanes/a" && bash "$GS/pipeline-config.sh" merge.method ) > "$d/old-home" 2>&1
printf '%s' "$new" > "$d/pr-head.12"
printf 9000000000000000000 > "$SANDBOX/.git/talos/run.stop"
TALOS_movedpolicyK4vRt9Bz
  cat > "$d/sleep" <<TALOS_swapsleepW7nQx2Lr
#!/bin/bash
[ "\$1" = 0 ] || exec /bin/sleep "\$@"
printf 'theirs\n' > "$lanes/a/tracked.txt"
printf 1 > "$d/pr-checks-required.12.rc"; printf 'pr-checks-required: failed: build\n' > "$d/pr-checks-required.12.err"
rm -f "$SANDBOX"/.git/talos/ci-*/12
sed '$edit' "$user" > "$user.new" && mv "$user.new" "$user"
TALOS_swapsleepW7nQx2Lr
  chmod +x "$d/sleep"
  PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --lane auto --wait-retry --max-iterations 2
  if [ "$edit" = s/rebase/squash/ ]; then
    assert_contains "$(journal)" 'agent developer' 'AC72 a driver back in another home still gets its fix round' "$OUT $(cat "$ERR")"
    assert_contains "$OUT" 'stop reason=stop-requested' 'AC72 and the fix round is recorded, not a failed dispatch'
    assert_eq 'b rebase' "$(cat "$d/moved" 2>/dev/null)" 'AC72 the pinned setting moves to the new home'
    assert_contains "$(cat "$d/old-home" 2>/dev/null)" 'reason=project-binding-lost' 'AC72 the moved policy is refused in the old home'
    assert_eq '' "$(git -C "$lanes/a" symbolic-ref -q HEAD)" 'AC71 the home it gave up holds no PR branch'
  else
    assert_contains "$OUT" 'stop reason=config-unreadable' 'AC72 a command changed during the sleep ends the run'
    assert_contains "$(cat "$ERR")" 'reason=run-policy-input-changed' 'AC72 and the policy guard says why'
    assert_eq 0 "$(journal | grep -c '^agent ')" 'AC72 and no stage is dispatched under it'
  fi
  unlane
done
rm -f "${user:?}"

laned
git -C "$lanes/a" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m unpushed
printf '#!/bin/bash\n[ "$1" = 0 ] || exec /bin/sleep "$@"\ntest ! -e "%s" || touch "%s"\nprintf 9000000000000000000 > "%s"\n' \
  "$lanes/a/.talos-lane-claim" "$d/kept" "$SANDBOX/.git/talos/run.stop" > "$d/sleep"
chmod +x "$d/sleep"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --lane "$lanes/a" --wait-retry --max-iterations 1
assert_file_exists "$d/kept" 'AC71 a home on an unpushed branch is kept for the wait' "$OUT $(cat "$ERR")"
unlane

# An unread check after a ci-pending QA FAIL is read again before QA.
two_prs; state "$a"
cfg_json '{"vcs":{"provider":"github"},"roles":{"qa":true},"pr":{"draft":true},"ci":{"parallel_with_qa":true},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","timeout_ms":600000}}'
printf 'FAIL: ci-pending build\n' > "$d/message.qa"
printf 1 > "$d/pr-checks-required.12.rc"; printf 'unsupported provider\n' > "$d/pr-checks-required.12.err"
rn --max-iterations 1
assert_contains "$(cat "$SANDBOX"/.git/talos/ci-*/12 2>/dev/null)" '"gate": "qa-pending"' 'AC73 an unread check after ci-pending QA parks as qa-pending' "$OUT"

# A second ci-pending QA FAIL in an untargeted run (#1693): the sibling goes on, and
# A gets no third QA on that head, though its wait is due. A push is a new head, with
# a count of its own. Under --wait-retry (`retry`) the run ends the same way.
repeats() {  # repeats <next record of A>: A's QA ends ci-pending twice, then B's QA runs
  two_prs
  cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":1},"roles":{"qa":true},"pr":{"draft":true},"ci":{"parallel_with_qa":true},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","timeout_ms":600000}}'
  rm -f "${d:?}/message.qa"
  printf 'FAIL: ci-pending build\n' | tee "$d/message.qa.1" > "$d/message.qa.2"
  printf 'PASS: checks green\n' | tee "$d/message.qa.3" "$d/message.qa.4" > "$d/message.qa.5"
  state "$1"; mv "$d/collect.json" "$d/collect.next"; state "$a,$b"
}
DUE='for r in "'"$SANDBOX"'"/.git/talos/ci-*/1[23]; do [ ! -f "$r" ] || { sed '\''s/"due": [0-9]*/"due": 1/'\'' "$r" > "$r.new" && mv "$r.new" "$r"; }; done'
napping() {  # napping [<script>]: each sleep of the run runs <script>; the third wait stops the run
  { printf '#!/bin/bash\n[ "$1" = 0 ] || exec /bin/sleep "$@"\nd="%s"\n%s\n' "$d" "${1:-}"
    printf '[ "$(grep -c "wait-retry sleep=" "%s")" -lt 3 ] || printf 9000000000000000000 > "%s/.git/talos/run.stop"\n' "$ERR" "$SANDBOX"
  } > "$d/sleep"
  chmod +x "$d/sleep"
}
for row in due:2 retry:2 pushed:3 repushed:4; do
  next_a="$a" flag=""
  case "$row" in pushed:* | repushed:*) next_a="${a/$head_a/$new}" ;; retry:*) flag=--wait-retry ;; esac
  repeats "$next_a"
  [ "$row" != repushed:4 ] || cp "$d/message.qa.1" "$d/message.qa.4"
  {
    printf 'cp "$d/collect.next" "$d/collect.json"\n%s\n' "$DUE"
    [ "$next_a" = "$a" ] || printf 'printf %s > "$d/pr-head.12"\n' "$new"
  } > "$d/hook.qa.3"
  napping
  max=3; [ -z "$flag" ] || max=4
  PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --max-iterations "$max" ${flag:+"$flag"}
  assert_eq 1 "$(grep -c '^qa:10:13$' "$d/agent.env")" "a repeated ci-pending lets the sibling run (${row%:*})" "$OUT $(cat "$ERR")"
  assert_eq "${row#*:}" "$(grep -c '^qa:9:12$' "$d/agent.env")" "QA runs of A in all (${row%:*})" "$OUT $(cat "$ERR")"
  assert_not_contains "$(journal)" 'record-attempt' "a repeated wait is no attempt (${row%:*})"
  assert_eq 0 "$(grep -c '^wait-retry sleep=' "$ERR")" "and nothing is slept on (${row%:*})"
  [ "${row#*:}" != 2 ] || assert_contains "$OUT" 'stop action=wait reason=ci-pending pr=12 issue=9' "the run ends on the wait once nothing else is left (${row%:*})"
done

# B waits for its CI beside the repeated A: a retry run sleeps for B, tests it, then ends.
repeats "$a"; pending 13
cp "$d/message.qa.1" "$d/message.qa.3"
printf 'cp "$d/collect.next" "$d/collect.json"\n' > "$d/hook.qa.4"
napping "rm -f \"\$d/pr-checks-required.13.rc\" \"\$d/pr-checks-required.13.err\"; $DUE"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 5
assert_contains "$(cat "$ERR")" 'reason=ci-pending attempt=1 pr=13 issue=10' 'a retry run sleeps on the wait that can still end, not on the repeated one' "$OUT"
assert_eq 2 "$(grep -c '^qa:10:13$' "$d/agent.env")" 'B is tested again once its checks are done' "$OUT $(cat "$ERR")"
assert_eq 2 "$(grep -c '^qa:9:12$' "$d/agent.env")" 'A gets no third QA after the sleep' "$OUT $(cat "$ERR")"
assert_contains "$OUT" 'stop action=wait reason=ci-pending pr=12 issue=9' 'and with B done the run ends on A' "$(cat "$ERR")"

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
assert_eq '' "$(ls "$SANDBOX"/.git/talos/ci-*/12 2>/dev/null)" 'AC72 the collect writes no wait for a conflicting pending PR'

routed "$ALL" "$ALL"; pending 12
nxt 1000 >/dev/null
printf 1 > "$d/pr-mergeable.12.rc"; : > "$d/journal"
assert_contains "$(nxt 1001)" 'action=merge pr=13' 'AC72 a wait that is not due is kept when its PR starts to conflict' "$(cat "$ERR")"
assert_eq 0 "$(journal | grep -c -E '^vcs (pr-mergeable|pr-checks-required) 12')" 'AC72 and reads neither checks nor mergeability'
assert_contains "$(nxt 2000)" 'action=merge pr=12' 'AC72 the conflict is seen when the wait falls due' "$(cat "$ERR")"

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

# The repeat is matched on the PR, head and gate of the record, however it is laid out.
twice="TALOS_CI_REPEAT=12:$head_a 12:$head_a"
recorded() {  # recorded <gate>: a due wait of PR 12, keys in another order, over several lines
  routed "$NOQA" "$NOQA"
  nxt 1000 >/dev/null   # makes the scope directory
  python3 -I -c 'import json, sys
with open(sys.argv[1], "w") as f:
    json.dump({"due": 1, "gate": sys.argv[2], "start": 1, "head": sys.argv[3], "issue": 9, "pr": 12}, f, indent=2)' \
    "$(echo "$SANDBOX"/.git/talos/ci-*)/12" "$1" "$head_a"
  : > "$d/journal"
}
recorded qa-pending
assert_contains "$(nxt 1000 "$twice")" 'stage=qa pr=13' 'a repeated head is passed over' "$(cat "$ERR")"
assert_eq 0 "$(journal | grep -c '^vcs pr-checks-required 12')" 'and its checks are not read'
start_live_holder _holder
capped() {  # the answer beside a repeated A while another run holds the only slot
  LEASE_RESET
  printf 'issue=99 held=1000 expires=9999 pid=%s\n' "$_holder" > "$LEASE"
  env TALOS_NOW=1000 "$twice" bash "$gc/talos.sh" next </dev/null 2>"$ERR"
}
assert_contains "$(capped)" 'action=wait reason=cap' 'a full cap is named ahead of the repeated head: B can still run' "$(cat "$ERR")"
LIST_PRS="[$(listed 12 fix/issue-9-x "$head_a" "$NOQA")]"
LIST_ISSUES='[{"number":9,"title":"t","labels":[{"name":"pipeline:review"}],"body":""},{"number":10,"title":"u","labels":[{"name":"pipeline:ready"}],"body":""}]'
assert_contains "$(capped)" 'action=wait reason=cap' 'and so it is with only a queued issue left to start' "$(cat "$ERR")"
stop_live_holder "$_holder"
LIST_ISSUES='[{"number":9,"title":"t","labels":[{"name":"pipeline:review"}],"body":""}]'
assert_contains "$(nxt 1000 "$twice")" 'action=wait reason=ci-pending pr=12 issue=9 hint=ci-repeat' 'with nothing else left the repeated wait is the answer' "$(cat "$ERR")"
for row in "qa-pending|12:$head_a|one ci-pending QA" "qa-pending|12:$other 12:$other|a repeat on another head" \
  "qa-pending|13:$head_a 13:$head_a|a repeat of another PR" "qa|12:$head_a 12:$head_a|a wait of another gate"; do
  recorded "${row%%|*}"; row="${row#*|}"
  assert_contains "$(nxt 1000 "TALOS_CI_REPEAT=${row%%|*}")" 'stage=qa pr=12' "control: ${row#*|} leaves A routable" "$(cat "$ERR")"
done

# A read of a whole queue may itself outlast a poll interval. Simulate that
# boundary by moving the due time back while the next PR is being checked.
routed "$NOQA" "$NOQA"; pending 12; pending 13
LIST_PRS="${LIST_PRS%]},$(listed 14 fix/issue-11-z "$other" "$NOQA")]"
LIST_ISSUES="${LIST_ISSUES%]},"'{"number":11,"title":"v","labels":[{"name":"pipeline:review"}],"body":""}]'
printf '{"number":11,"body":"","labels":[{"name":"pipeline:review"}],"state":"open"}' > "$d/view-issue.11"
printf '%s' "$other" > "$d/pr-head.14"
for p in 12 13; do
  printf 1 > "$d/pr-mergeable.$p.rc"; printf 1 > "$d/conflict-files.$p.rc"
done
printf '%s' "$STUB_BODY" > "$gc/pipeline-mergebase.sh"; printf 1 > "$d/mergebase.rc"
cat > "$d/hook.pr-checks-required" <<'HOOK'
for rec in .git/talos/ci-*/1[23]; do
  [ ! -f "$rec" ] || { sed 's/"due": [0-9]*/"due": 1/' "$rec" > "$rec.tmp" && mv "$rec.tmp" "$rec"; }
done
[ "$(grep -c '^vcs pr-checks-required' "$d/journal")" -lt 8 ] || printf 9000000000000000000 > .git/talos/run.stop
HOOK
OUT="$(bash "$gc/talos.sh" run --max-iterations 1 </dev/null 2>"$ERR")"
assert_contains "$(cat "$d/agent.env" 2>/dev/null)" 'qa:11:14' 'AC72 repeated conflicts cannot starve the next ready PR' "$OUT"
cp "$GS/pipeline-mergebase.sh" "$gc/"

# A conflict the gate does not confirm: the gate parks it, and the park holds.
merge_two() {  # both PRs ready to merge; 12 reads CONFLICTING with pending checks
  routed "$ALL" "$ALL"; pending 12
  printf 1 > "$d/pr-mergeable.12.rc"
  printf bot > "$d/current-user"; printf '{"9":["bot"],"10":["bot"]}' > "$d/list-assignees"
  local p
  for p in 12:9 13:10; do
    printf '{"labels":[%s],"state":"open"}' "$ALL" > "$d/view-pr.${p%:*}"
    printf closes > "$d/pr-closes-issue.${p%:*}"
    printf '{"comments":[]}' > "$d/read-comments.${p#*:}"
    printf '{"number":%s,"labels":[],"state":"open","body":""}' "${p#*:}" > "$d/view-issue.${p#*:}"
  done
  printf ': > "$d/merged13"\n' > "$d/hook.merge-pr"
  # PR 13 leaves the list once merged.
  printf '[ ! -f "$d/merged13" ] || LIST_PRS='\''[%s]'\''\n' "$(listed 12 fix/issue-9-x "$head_a" "$ALL")" > "$d/hook.list-prs"
  # A spinning run is cut at its sixth gate pass over PR 12.
  printf '[ "$(grep -c "^vcs conflict-files 12" "$d/journal")" -lt 6 ] || printf 9000000000000000000 > "%s/.git/talos/run.stop"\n' \
    "$SANDBOX" > "$d/hook.conflict-files"
}
for cf in 0 1; do
  merge_two; printf '%s' "$cf" > "$d/conflict-files.12.rc"
  OUT="$(TALOS_NOW=1000 bash "$gc/talos.sh" run </dev/null 2>"$ERR")"
  assert_eq 1 "$(journal | grep -c '^vcs conflict-files 12')" "AC72 one gate pass for a parked conflicting PR (conflict-files rc $cf)" "$OUT $(cat "$ERR")"
  assert_contains "$(journal)" 'vcs merge-pr 13' "AC71 the sibling merges past it (conflict-files rc $cf)" "$OUT"
  assert_not_contains "$OUT" 'stop-requested' "AC72 and the run ends by itself (conflict-files rc $cf)" "$OUT"
done
merge_two; printf 'src/a.py\n' > "$d/conflict-files.12.out"
OUT="$(TALOS_NOW=1000 bash "$gc/talos.sh" run --max-iterations 1 </dev/null 2>"$ERR")"
assert_contains "$(journal)" 'agent developer' 'AC73 a confirmed conflict still reaches the merge-base round' "$OUT $(cat "$ERR")"

# A clamped driver runs verification before starting the QA agent. Its
# output must belong to A even if the agent itself makes no edits.
routed "$NOQA" "$NOQA"
sed 's/600000/900000/' "$PIPELINE_CONFIG" > "$d/clamped"
mv "$d/clamped" "$PIPELINE_CONFIG"
mv "$gc/pipeline-criteria.sh" "$gc/real-criteria.sh"
cat > "$gc/pipeline-criteria.sh" <<'HOOK'
#!/usr/bin/env bash
[ "$1" = qa-run ] || exec bash "$(dirname "$0")/real-criteria.sh" "$@"
printf generated > tracked.txt
HOOK
bash "$gc/talos.sh" run --max-iterations 1 </dev/null > /dev/null 2>"$ERR"
assert_eq generated "$(cat tracked.txt)" 'AC71 driver verification output is preserved'
assert_eq 9 "$(cat .git/talos-ci-dirty 2>/dev/null)" 'AC71 pre-agent verification output belongs to A'
mv "$gc/real-criteria.sh" "$gc/pipeline-criteria.sh"

# ── a dirty checkout belongs to the issue whose stage left it dirty ─────────
MARK="$SANDBOX/.git/talos-ci-dirty"
grun() { OUT="$(bash "$gc/talos.sh" run "$@" </dev/null 2>"$ERR")"; RC=$?; }
ran() { cat "$d/agent.env" 2>/dev/null | grep -c "^qa:$1\$"; }
left() {  # A = PR 12 (issue 9): its QA leaves a file. B = PR 13 (issue 10) is ready.
  git checkout -q -- tracked.txt
  routed "$NOQA" "$NOQA"
  printf '{"number":12,"state":"OPEN"}\n' > "$d/find-pr.9"
  printf 'printf edited > "%s/tracked.txt"\n' "$SANDBOX" > "$d/hook.qa.1"
  grun --max-iterations 1
}
relist() {  # relist <labels of 12>
  LIST_PRS="[$(listed 12 fix/issue-9-x "$head_a" "$1"),$(listed 13 fix/issue-10-y "$other" "$NOQA")]"
}
retried() {  # retried [<script> [<scale>]]: a retry run whose sleep runs <script> and stops it at the third
  { printf '#!/bin/bash\n[ "$1" = 0 ] || [ "$1" = 0.001 ] || exec /bin/sleep "$@"\n%s\n' "${1:-}"
    printf '[ "$(grep -c "wait-retry sleep=" "%s")" -lt 3 ] || printf 9000000000000000000 > "%s/.git/talos/run.stop"\n' "$ERR" "$SANDBOX"
  } > "$d/sleep"
  chmod +x "$d/sleep"
  PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE="${2:-0}" grun --wait-retry --max-iterations 1
}
export TALOS_NOW=7000

left
assert_eq 9 "$(cat "$MARK" 2>/dev/null)" 'AC71 the mark names the issue whose stage left the checkout dirty'
relist "$NOQA,{\"name\":\"pipeline:blocked\"}"
mkdir -p "$SANDBOX/sub"; cd "$SANDBOX/sub" || exit 1
grun
cd "$SANDBOX" || exit 1
assert_contains "$OUT" 'stop action=wait reason=checkout-held issue=9 on=blocked path=tracked.txt' 'AC73 a held issue that is blocked ends the run on a line naming it and a path' "$(cat "$ERR")"
relist "$NOQA,{\"name\":\"pipeline:needs-owner\"}"; grun
assert_contains "$OUT" 'reason=checkout-held issue=9 on=' 'AC73 and so does one that asks the owner' "$(cat "$ERR")"
relist "$NOQA,{\"name\":\"pipeline:blocked\"}"; retried
assert_contains "$(cat "$ERR")" 'wait-retry sleep=60 reason=checkout-held ' 'AC73 a retry run sleeps on that line' "$OUT"
assert_eq 0 "$(ran 10:13)" 'AC71 no other issue starts among the files of A' "$OUT $(cat "$ERR")"

for row in closed:1 no-pr:1 unread:0; do
  left
  LIST_PRS="[$(listed 13 fix/issue-10-y "$other" "$NOQA")]"
  case "${row%:*}" in
    closed) printf '{"number":9,"body":"","labels":[],"state":"closed"}' > "$d/view-issue.9" ;;
    no-pr) : > "$d/find-pr.9" ;;
    unread) printf 1 > "$d/find-pr.9.rc" ;;
  esac
  grun --max-iterations 1
  assert_eq "${row#*:}" "$(ran 10:13)" "AC71 the dirty-checkout mark, A ${row%:*}: B dispatched ${row#*:} time(s)" "$OUT $(cat "$ERR")"
done

git checkout -q -- tracked.txt
routed "$NOQA" "$NOQA"; pending 12
printf 'edited\n' > "$SANDBOX/tracked.txt"
printf '!before.txt\n' >> .git/info/exclude; : > "$SANDBOX/before.txt"
grun --max-iterations 1
assert_eq 1 "$(ran 10:13)" 'AC71 files from before the run hold nothing: other issues go on' "$OUT $(cat "$ERR")"
assert_file_absent "$MARK" 'AC71 and make no mark'
rm -f "${SANDBOX:?}/before.txt"

left
git checkout -q -- tracked.txt
printf 'printf edited > "%s/tracked.txt"\n' "$SANDBOX" > "$d/hook.qa.2"
grun --issue 10 --max-iterations 1
assert_eq 10 "$(cat "$MARK" 2>/dev/null)" 'AC71 a stale mark does not give the files of B to A' "$OUT $(cat "$ERR")"

left
printf 7 > "$d/view-issue.9.rc"; printf 'rate-limited reset=9100\n' > "$d/view-issue.9.err"
retried
assert_contains "$OUT" 'reason=stop-requested' 'AC73 a rate-limited read of the held issue does not end a retry run' "$(cat "$ERR")"

# A person blocks A (which has a review finding) while the run sleeps on a quota mark.
left
printf '{"number":9,"body":"- [ ] AC1 every row is kept (prose: fixture)","labels":[{"name":"pipeline:ready"}],"state":"open"}' > "$d/view-issue.9"
printf '{"comments":[{"body":"**Agent:** reviewer (talos)\\n\\n**Blocked** \342\200\224 1 blocking"}]}' > "$d/read-comments.12"
mkdir -p "$SANDBOX/.talos"
printf '{"claude":{"reason":"provider-quota","down_until":"%s"}}' \
  "$(python3 -I -c 'import datetime; print((datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=300)).strftime("%Y-%m-%dT%H:%M:%SZ"))')" > "$SANDBOX/.talos/providers.json"
relist "$NOQA,{\"name\":\"pipeline:blocked\"}"; blocked_list="$LIST_PRS"; relist "$NOQA"
retried "rm -f '$SANDBOX/.talos/providers.json'; printf 'LIST_PRS=%q\n' '$blocked_list' > '$d/hook.list-prs'" 0.001
assert_not_contains "$(journal)" 'agent developer' 'AC72 a block added while a held run sleeps is not lifted' "$OUT $(cat "$ERR")"
git checkout -q -- tracked.txt

# ── `next` answers as before; only the sleep looks at the recorded waits ────
routed "$ALL,{\"name\":\"pipeline:blocked\"}" "$ALL"; pending 13
assert_contains "$(nxt 9000)" 'action=wait reason=blocked' 'AC72 a parked CI wait does not reorder the answers of next' "$(cat "$ERR")"
rec13="$(echo "$SANDBOX"/.git/talos/ci-*/13)"; rec12="${rec13%/13}/12"
printf '{"pr":12,"issue":9,"head":"%040d","gate":"qa","start":9000,"due":9040}' 42 > "$rec12"
TALOS_NOW=9030 retried
assert_contains "$(cat "$ERR")" 'wait-retry sleep=30 reason=blocked ' 'AC72 a retry run sleeps no longer than a recorded CI wait' "$OUT"
assert_file_absent "$rec12" 'AC72 a record for an older head is deleted'

routed "$ALL" "$ALL"; pending 13
nxt 9000 >/dev/null
start_live_holder _holder
printf 'issue=9 held=9030 expires=10800 pid=%s\n' "$_holder" > "$LEASE"
TALOS_NOW=9030 retried
assert_contains "$(cat "$ERR")" 'wait-retry sleep=30 reason=lease ' 'AC72 a leased PR beside a CI wait: the sleep ends at due' "$OUT"
stop_live_holder "$_holder"
finish
