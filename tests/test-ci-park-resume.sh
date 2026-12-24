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
  rm -rf "${SANDBOX:?}"/.git/talos/ci-* "${SANDBOX:?}"/.git/talos/run.stop "${SANDBOX:?}"/.git/talos-ci-dirty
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

# ── a dirty checkout stays with its issue ────────────────────────────────────
dirty() {  # A = PR 12 (issue 9), pending and sorting first; B = PR 13 (issue 10), ready
  routed "${1:-$NOQA}" "$NOQA"; pending 12
  printf 'edited\n' > "$SANDBOX/tracked.txt"
  printf '{"number":12,"state":"OPEN"}\n' > "$d/find-pr.9"
  printf 'printf 9000000000000000000 > "%s/.git/talos/run.stop"\n' "$SANDBOX" > "$d/hook.qa.1"
}
grun() { OUT="$(bash "$gc/talos.sh" run "$@" </dev/null 2>"$ERR")"; RC=$?; }
ran() { cat "$d/agent.env" 2>/dev/null | grep -c "^qa:$1\$"; }
export TALOS_NOW=7000
dirty
# A retry wait makes A's wait due; A's checks turn green at the third.
cat > "$d/sleep" <<TALOS_dirtysleepP3vKq9Wn
#!/bin/bash
[ "\$1" = 0 ] || exec /bin/sleep "\$@"
python3 -I -c 'import json, sys
for p in sys.argv[1:]:
    r = json.load(open(p)); r["due"] = 0; json.dump(r, open(p, "w"))' "$SANDBOX"/.git/talos/ci-*/12
n=\$(grep -c 'wait-retry sleep=' "$ERR")
[ "\$n" -lt 3 ] || { printf 0 > "$d/pr-checks-required.12.rc"; : > "$d/pr-checks-required.12.err"; }
[ "\$n" -lt 9 ] || printf 9000000000000000000 > "$SANDBOX/.git/talos/run.stop"
TALOS_dirtysleepP3vKq9Wn
chmod +x "$d/sleep"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 grun --wait-retry --max-iterations 1
assert_eq 0 "$(ran 10:13)" 'AC71 a dirty checkout is not handed to B once A is due, under --wait-retry' "$(cat "$ERR")"
assert_eq 1 "$(ran 9:12)" 'AC72 and A is what runs when its checks turn green' "$OUT $(cat "$ERR")"

dirty
grun --max-iterations 1
grun --max-iterations 1
TALOS_NOW=7100 grun --max-iterations 1
assert_eq 0 "$(ran 10:13)" 'AC71 a second plain run never dispatches B, before or after due' "$OUT $(cat "$ERR")"
assert_contains "$OUT" 'reason=ci-pending' 'AC73 it ends on the wait of A'
git checkout -q -- tracked.txt
TALOS_NOW=7100 grun --max-iterations 1
assert_eq 1 "$(ran 10:13)" 'AC71 a clean checkout hands over to B again' "$OUT $(cat "$ERR")"

for row in closed:1 no-pr:1 unread:0; do
  dirty
  grun --max-iterations 1
  LIST_PRS="[$(listed 13 fix/issue-10-y "$other" "$NOQA")]"
  case "${row%:*}" in
    closed) printf '{"number":9,"body":"","labels":[],"state":"closed"}' > "$d/view-issue.9" ;;
    no-pr) : > "$d/find-pr.9" ;;
    unread) printf 1 > "$d/find-pr.9.rc" ;;
  esac
  grun --max-iterations 1
  assert_eq "${row#*:}" "$(ran 10:13)" "AC71 the dirty-checkout mark, A ${row%:*}: B dispatched ${row#*:} time(s)" "$OUT $(cat "$ERR")"
  git checkout -q -- tracked.txt
  grun --max-iterations 1   # a clean checkout drops the mark
done

dirty
grun --max-iterations 1
pending 13
printf '{"number":10,"body":"","labels":[{"name":"pipeline:review"}],"state":"open"}' > "$d/view-issue.10"
grun --issue 10 --max-iterations 1   # the operator's own choice parks B
assert_contains "$OUT" 'reason=ci-pending pr=13' 'AC73 fixture: the targeted run of B parks it' "$(cat "$ERR")"
rm -f "$d/pr-checks-required.13.rc" "$d/pr-checks-required.13.err"
TALOS_NOW=7100 grun --max-iterations 1
assert_eq 0 "$(ran 10:13)" 'AC71 a targeted wait of B leaves the checkout with A' "$OUT $(cat "$ERR")"
git checkout -q -- tracked.txt
grun --max-iterations 1

two_prs
cfg_json '{"vcs":{"provider":"github"},"roles":{"qa":true},"ci":{"parallel_with_qa":true},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","timeout_ms":600000}}'
printf 'FAIL: ci-pending build\n' > "$d/message.qa"
printf 'edited\n' > "$SANDBOX/tracked.txt"
rn --issue 9 --max-iterations 1
assert_eq 9 "$(cat "$SANDBOX/.git/talos-ci-dirty" 2>/dev/null)" 'AC71 the second ci-pending QA wait holds a dirty checkout too' "$OUT $(cat "$ERR")"

sleeper() {  # sleeper <script>: the retry wait's `sleep`, stopping the run at the third
  { printf '#!/bin/bash\n[ "$1" = 0 ] || [ "$1" = 0.001 ] || exec /bin/sleep "$@"\n%s\n' "$1"
    printf '[ "$(grep -c "wait-retry sleep=" "%s")" -lt 3 ] || printf 9000000000000000000 > "%s/.git/talos/run.stop"\n' "$ERR" "$SANDBOX"
  } > "$d/sleep"
  chmod +x "$d/sleep"
}
git checkout -q -- tracked.txt
two_prs; pending 12
cfg_json '{"vcs":{"provider":"github"},"roles":{"qa":true},"ci":{"parallel_with_qa":true},"merge":{"required_checks":["build"]},"verify":{"qa_mode":"ci","timeout_ms":600000}}'
printf 'FAIL: ci-pending build\n' > "$d/message.qa"
printf '{"number":12,"state":"OPEN"}\n' > "$d/find-pr.9"
printf 'edited\n' > "$SANDBOX/tracked.txt"
sleeper ''
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_contains "$OUT" 'reason=iterations-exhausted' 'AC73 a dirty retry pass that ran QA counts too' "$(cat "$ERR")"
git checkout -q -- tracked.txt

# A merge wait that `next` records itself holds a dirty checkout too.
export TALOS_NOW=9000
dirty "$ALL"
grun --max-iterations 1
assert_eq 0 "$(ran 10:13)" 'AC71 a merge wait the collect records holds a dirty checkout' "$OUT $(cat "$ERR")"
assert_contains "$OUT" 'warn reason=checkout-held issue=9' 'AC74 and the run names the issue that holds it'
git checkout -q -- tracked.txt

dirty
grun --max-iterations 1
git checkout -q -- tracked.txt
pending 13   # B's run writes its own files before it parks
printf 'printf edited > "%s/tracked.txt"\n' "$SANDBOX" > "$d/hook.pr-checks-required"
printf '{"number":10,"body":"","labels":[{"name":"pipeline:review"}],"state":"open"}' > "$d/view-issue.10"
grun --issue 10 --max-iterations 1
assert_contains "$OUT" 'reason=ci-pending pr=13' 'AC71 fixture: the targeted run of B parks it' "$(cat "$ERR")"
assert_eq 10 "$(cat "$SANDBOX/.git/talos-ci-dirty" 2>/dev/null)" 'AC71 a mark left from a clean checkout does not give the files of B to A' "$OUT $(cat "$ERR")"
git checkout -q -- tracked.txt

dirty
grun --max-iterations 1
printf 7 > "$d/view-issue.9.rc"; printf 'rate-limited reset=9100\n' > "$d/view-issue.9.err"
sleeper ''
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 grun --wait-retry --max-iterations 1
assert_contains "$OUT" 'reason=stop-requested' 'AC73 a rate-limited read of the held issue does not end a retry run' "$(cat "$ERR")"
git checkout -q -- tracked.txt

# A person blocks A (which has a review finding) while the run sleeps on a quota mark.
dirty
grun --max-iterations 1
printf '{"number":9,"body":"- [ ] AC1 every row is kept (prose: fixture)","labels":[{"name":"pipeline:ready"}],"state":"open"}' > "$d/view-issue.9"
printf '{"comments":[{"body":"**Agent:** reviewer (talos)\\n\\n**Blocked** \342\200\224 1 blocking"}]}' > "$d/read-comments.12"
mkdir -p "$SANDBOX/.talos"
printf '{"claude":{"reason":"provider-quota","down_until":"%s"}}' \
  "$(python3 -I -c 'import datetime; print((datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=300)).strftime("%Y-%m-%dT%H:%M:%SZ"))')" > "$SANDBOX/.talos/providers.json"
blocked_list="[$(listed 12 fix/issue-9-x "$head_a" "$NOQA,{\"name\":\"pipeline:blocked\"}"),$(listed 13 fix/issue-10-y "$other" "$NOQA")]"
sleeper "rm -f '$SANDBOX/.talos/providers.json'; printf 'LIST_PRS=%q\n' '$blocked_list' > '$d/hook.list-prs'"
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0.001 grun --wait-retry --max-iterations 1
assert_not_contains "$(journal)" 'agent developer' 'AC72 a block added while a held run sleeps is not lifted' "$OUT $(cat "$ERR")"
assert_eq 1 "$(ran 10:13)" 'AC71 a held issue that waits on a person lets the checkout go' "$OUT $(cat "$ERR")"
git checkout -q -- tracked.txt

# A recorded CI wait speaks before a lower blocked PR and a walked in-flight wait.
routed "$ALL,{\"name\":\"pipeline:blocked\"}" "$ALL"; pending 13
LIST_ISSUES="${LIST_ISSUES%]},{\"number\":11,\"title\":\"v\",\"labels\":[{\"name\":\"pipeline:dev\"},{\"name\":\"pipeline:blocked\"}],\"body\":\"\"}]"
assert_contains "$(nxt 9000)" 'action=wait reason=ci' 'AC72 a CI wait speaks before a lower blocked PR' "$(cat "$ERR")"
sleeper ''
PATH="$d:$PATH" TALOS_RETRY_SLEEP_SCALE=0 grun --wait-retry --max-iterations 1
assert_contains "$(cat "$ERR")" 'wait-retry sleep=60 reason=ci ' 'AC72 a retry run sleeps to the CI wait' "$OUT"
assert_not_contains "$(cat "$ERR")" 'sleep=120' 'AC72 and never past its due time'
finish
