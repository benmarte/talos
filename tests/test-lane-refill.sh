#!/usr/bin/env bash
# test-lane-refill.sh -- `talos.sh run --lane auto --refill <N,N,...>`: one driver
# works the named issues in one lane, each started once; a parked issue hands the
# lane on, and a cap, a stop request or work left in the lane ends the run.
# `next` is a wrapper that answers from $STUB_DIR/answer.<N>, after sourcing
# $STUB_DIR/hook.next.<N> (what a stage would do to the lane).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_refillwrapT5kWm8Zc'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    printf 'next issue=%s cwd=%s head=%s claim=%s\n' "${3:-none}" "$(pwd -P)" "$(git rev-parse HEAD)" \
      "$(sed 's/ .*//' .talos-lane-claim)" >> "$d/journal"
    [ ! -f "$d/hook.next.${3:-none}" ] || . "$d/hook.next.$3"
    cat "$d/answer.${3:-none}"
    exit 0 ;;
  gate)
    [ ! -f "$d/gate.$3" ] || { cat "$d/gate.$3"; exit 0; }
    printf '%s\0%s\0' '' 'pipeline:ready' >&9 || exit 1
    printf 'verdict=merge\nci_runs=1\n'; exit 0 ;;
  post-merge)
    if [ -f "$d/post-merge.fail" ]; then printf 'checkout=failed\n'; else printf 'checkout=returned\n'; fi
    exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_refillwrapT5kWm8Zc

LANES="$SANDBOX/lanes"
mkdir -p "$LANES"
LANE="$(cd "$LANES" && pwd -P)/$(basename "$(cd "$SANDBOX" && pwd -P)")-lane-1"
git -C "$SANDBOX" symbolic-ref HEAD refs/heads/main
git -C "$SANDBOX" config user.name talos-test
git -C "$SANDBOX" config user.email test@talos.invalid
printf 'base\n' > "$SANDBOX/tracked.txt"
git -C "$SANDBOX" add tracked.txt
git -C "$SANDBOX" commit -q -m base
BASE_SHA="$(git -C "$SANDBOX" rev-parse HEAD)"
git -C "$SANDBOX" update-ref refs/remotes/origin/main "$BASE_SHA"

# refill_case: no lanes, issue 21 blocked and issue 9 with nothing to do. The
# config asks for wait-retry, which a refill must not follow.
refill_case() {
  reset_stubs; LEASE_RESET
  rm -rf "${LANES:?}"; mkdir -p "$LANES"
  git -C "$SANDBOX" worktree prune
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "base_branch": "main", "run": {"lanes_dir": "'"$LANES"'", "on_wait": "retry"}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-issue"
  printf 'action=wait reason=blocked issue=21 on=issue\n' > "$STUB_DIR/answer.21"
  printf 'action=wait reason=none\n' > "$STUB_DIR/answer.9"
}
asked() { journal | sed -n 's/^next issue=\([^ ]*\) .*/\1/p' | tr '\n' ' '; }

# ── Each issue once, in one lane under one claim, to the end of the list ─────
refill_case
cat > "$STUB_DIR/hook.next.21" <<'TALOS_hook_pushedR2dNx6Vb'
git checkout -q -b fix/x
printf 'work\n' > work.txt && git add work.txt && git commit -q -m work
git update-ref refs/remotes/origin/fix/x "$(git rev-parse HEAD)"
TALOS_hook_pushedR2dNx6Vb
printf 'action=merge pr=12 issue=9\n' > "$STUB_DIR/answer.9"
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
# Free text that names a cap is still a question about this issue.
printf 'action=ask-owner issue=23 question=is reason=cap right\n' > "$STUB_DIR/answer.23"
printf 'action=wait reason=lease retry_after_s=600\n' > "$STUB_DIR/answer.25"
printf 'action=wait reason=none\n' > "$STUB_DIR/answer.24"
rn --lane auto --refill 21,9,23,25,24
assert_eq_ctx "0" "$RC" "refill: the run exits 0" "$(cat "$ERR")"
assert_eq "21 9 23 25 24 " "$(asked)" "refill: every issue is asked for once, in order, and nothing outside the list"
assert_eq "1" "$(journal | sed -n 's/^next .* cwd=\([^ ]*\) .* \(claim=pid=[0-9]*\)$/\1 \2/p' | sort -u | wc -l | tr -d ' ')" \
  "refill: all of them ran in one lane under one claim"
assert_contains "$(journal)" "next issue=9 cwd=$LANE head=$BASE_SHA " "refill: the next issue starts at the base, not on the parked branch"
assert_contains "$OUT" "merged=pr=12" "refill: the merge is reported"
assert_eq "stop action=wait reason=none" "$(printf '%s\n' "$OUT" | grep '^stop ')" "refill: one stop line, the last issue's"
assert_eq "issue=21 state=parked why=blocked next=9|issue=9 state=finished why=merged next=23|issue=23 state=parked why=ask-owner next=25|issue=25 state=parked why=lease next=24|" \
  "$(sed -n 's/^talos: lane refill //p' "$ERR" | tr '\n' '|')" "refill: one line per handover, and no issue left over"
assert_not_contains "$(cat "$ERR")" "wait-retry" "refill: a parked issue is never slept on"
assert_file_absent "$LANE" "refill: the lane is retired at the end"

# ── Parked CI: the wait stays recorded, the lease does not cross ─────────────
refill_case
printf 'action=merge pr=11 issue=21\n' > "$STUB_DIR/answer.21"
printf 'action=merge pr=13 issue=23\n' > "$STUB_DIR/answer.23"
printf 'action=wait reason=none\n' > "$STUB_DIR/answer.24"
printf 'verdict=wait\nreason=ci-pending\n' > "$STUB_DIR/gate.11"
printf 'verdict=wait\nreason=ci-rerun\n' > "$STUB_DIR/gate.13"
cat > "$STUB_DIR/hook.next.23" <<'TALOS_hook_leaseV4nJq9Ys'
printf 'issue=23 held=%s expires=%s pid=%s\n' "$(date +%s)" "$(($(date +%s) + 900))" "$TALOS_RUN_PID" \
  | tee -a "$(git rev-parse --git-common-dir)/talos-lease.ledger" > "$d/lease.23"
TALOS_hook_leaseV4nJq9Ys
printf 'cat "$(git rev-parse --git-common-dir)/talos-lease.ledger" > "$d/lease.24" 2>/dev/null\n' > "$STUB_DIR/hook.next.24"
rn --lane auto --refill 21,23,24
assert_eq "0|21 23 24 " "$RC|$(asked)" "parked CI: the lane goes on" "$(cat "$ERR")"
assert_eq "issue=21 state=parked why=ci-pending next=23|issue=23 state=parked why=ci-rerun next=24|" \
  "$(sed -n 's/^talos: lane refill //p' "$ERR" | tr '\n' '|')" "parked CI: both waits hand the lane on"
assert_eq "1" "$(ls "$SANDBOX"/.git/talos/ci-*/11 2>/dev/null | wc -l | tr -d ' ')" "parked CI: the wait is recorded for a later run"
assert_contains "$(cat "$STUB_DIR/lease.23")" "issue=23 " "parked CI: issue 23 was leased"
assert_not_contains "$(cat "$STUB_DIR/lease.24")" "issue=23 " "parked CI: its lease is gone before the next issue"

# ── A landing finished at startup is this issue's end, not the list's ────────
refill_case
printf 'action=merge pr=12 issue=9\n' > "$STUB_DIR/answer.9"
printf 'action=wait reason=none\n' > "$STUB_DIR/answer.24"
printf '%040d\n' 12 > "$STUB_DIR/pr-head.12"
: > "$STUB_DIR/post-merge.fail"
rn --lane auto --refill 9,24
assert_contains "$OUT" "stop merged pr=12 reason=checkout-return-failed" "recovered landing: the first run ends on it"
assert_contains "$(cat "$ERR")" "talos: lane refill not-started=24" "recovered landing: the first run names the rest"
rm -f "$STUB_DIR/post-merge.fail"
cp "$GS/pipeline-landing.sh" "$SANDBOX/landing.orig"
printf '_landing_verify() { return 0; }\n' >> "$GS/pipeline-landing.sh"   # the fixture has no real origin
rn --lane auto --refill 9,24
cp "$SANDBOX/landing.orig" "$GS/pipeline-landing.sh"
assert_contains "$OUT" "recovered=pr=12 issue=9" "recovered landing: the second run finishes it"
assert_eq "9 24 " "$(asked)" "recovered landing: the list goes on, issue 9 is not asked for again" "$(cat "$ERR")"
assert_eq "issue=9 state=finished why=merged next=24" "$(sed -n 's/^talos: lane refill //p' "$ERR")" "recovered landing: one handover"

# ── What ends the lane before the list does ──────────────────────────────────
# ends_lane <label> <stop line> <arg...>: issue 9 is never asked for.
ends_lane() {
  local _what="$1" _stop="$2"; shift 2
  rn --lane auto --refill 21,9 "$@"
  assert_eq "$_stop" "$OUT" "$_what: the run ends on its own stop line" "$(cat "$ERR")"
  assert_eq "21 " "$(asked)" "$_what: the next issue is not started"
  assert_contains "$(cat "$ERR")" "talos: lane refill not-started=9" "$_what: the rest of the list is named"
}
refill_case
printf 'action=wait reason=cap\n' > "$STUB_DIR/answer.21"
ends_lane "cap" "stop action=wait reason=cap"
refill_case
ends_lane "max-iterations" "stop reason=iterations-exhausted max=1" --max-iterations 1
refill_case
printf 'bash "$0" run --stop >/dev/null 2>&1\n' > "$STUB_DIR/hook.next.21"
ends_lane "stop request" "stop reason=stop-requested"
refill_case
printf 'printf "dirt\\n" > tracked.txt\n' > "$STUB_DIR/hook.next.21"
ends_lane "unfinished work" "stop action=wait reason=blocked issue=21 on=issue"
assert_eq "dirt" "$(cat "$LANE/tracked.txt" 2>/dev/null)" "unfinished work: it stays in the kept lane"
# Commits on no remote: on a detached HEAD, and on a branch the stage has left.
_commit='printf "work\n" > work.txt && git add work.txt && git commit -q -m work'
for _case in "detached|$_commit" \
  "left branch|git checkout -q -b fix/left && $_commit && git checkout -q --detach refs/remotes/origin/main"; do
  refill_case
  printf '%s\n' "${_case#*|}" > "$STUB_DIR/hook.next.21"
  ends_lane "unpushed, ${_case%%|*}" "stop action=wait reason=blocked issue=21 on=issue"
  assert_contains "$(cat "$ERR")" "talos: lane refill held issue=21 why=unfinished-work path=$LANE" "unpushed, ${_case%%|*}: the hold is named"
  assert_file_exists "$LANE/.talos-lane-home" "unpushed, ${_case%%|*}: the lane is kept"
done
# A commit made on a detached HEAD the stage has left: only the lane's own HEAD
# reflog names it. Each commit has a message of its own, so no two cases (and no
# remote ref of another case) can share a sha.
# left_kept <label>: the lane and its commit are still there, even after a gc.
left_kept() {
  local _sha; _sha="$(cat "$STUB_DIR/left.sha" 2>/dev/null)"
  assert_contains "$(cat "$ERR")" "talos: lane kept why=unpushed path=$LANE" "$1: the final cleanup keeps the lane"
  assert_file_exists "$LANE/.talos-lane-home" "$1: the worktree is there"
  assert_eq "$BASE_SHA" "$(git -C "$LANE" rev-parse HEAD 2>/dev/null)" "$1: HEAD itself is at the base"
  assert_eq "" "$(git -C "$SANDBOX" for-each-ref --contains "$_sha" 2>&1)" "$1: no ref holds the commit"
  assert_contains "$(git -C "$LANE" reflog show --format=%H HEAD 2>/dev/null)" "${_sha:-no-sha}" "$1: the lane's reflog names it"
  git -C "$SANDBOX" gc -q --prune=now 2>/dev/null
  assert_eq "left $1" "$(git -C "$SANDBOX" log -1 --format=%s "${_sha:-no-sha}" 2>/dev/null)" "$1: the original sha is recoverable after a gc"
}
# left_hook <label>: the stage of issue 21 that leaves such a commit.
left_hook() {
  printf '%s\n' 'printf "left\n" > left.txt && git add left.txt' "git commit -q -m 'left $1'" \
    'git rev-parse HEAD > "$d/left.sha"' 'git checkout -q --detach refs/remotes/origin/main' > "$STUB_DIR/hook.next.21"
}
refill_case
left_hook "at handover"
ends_lane "at handover" "stop action=wait reason=blocked issue=21 on=issue"
assert_contains "$(cat "$ERR")" "talos: lane refill held issue=21 why=unfinished-work path=$LANE" "at handover: the hold is named"
left_kept "at handover"
# On the last issue there is no handover: the cleanup alone must see it.
refill_case
left_hook "on the last issue"
rn --lane auto --refill 21
assert_eq "21 |stop action=wait reason=blocked issue=21 on=issue" "$(asked)|$OUT" "on the last issue: the run ends as usual" "$(cat "$ERR")"
left_kept "on the last issue"
# Pushed work is not held for a sha that a rebase replaced, nor a head only visited.
_side='s="$(git commit-tree -m "side $$" -p refs/remotes/origin/main "refs/remotes/origin/main^{tree}")"'
_rebase="$_side"' && git rebase -q --onto "$s" refs/remotes/origin/main && [ "$(git rev-parse HEAD)" != "$(cat "$d/old.sha")" ]'
_done='git checkout -q --detach refs/remotes/origin/main && : > "$d/hook.ok"'
for _case in \
  "pushed, then rebased|git update-ref refs/remotes/origin/fix/p HEAD && git checkout -q --detach refs/remotes/origin/main && git checkout -q --no-track -b fix/p refs/remotes/origin/fix/p && $_rebase && git update-ref refs/remotes/origin/fix/p HEAD" \
  "taken onto a branch, then rebased|git checkout -q -b fix/t && $_rebase && git update-ref refs/remotes/origin/fix/t HEAD" \
  "only visited|git update-ref refs/remotes/origin/fix/v HEAD && $_side"' && git checkout -q --detach "$s"'; do
  refill_case
  rm -f "$STUB_DIR/hook.ok"
  printf '%s\n' 'printf "moved\n" > moved.txt && git add moved.txt' "git commit -q -m 'moved ${_case%%|*}'" \
    'git rev-parse HEAD > "$d/old.sha"' "${_case#*|} && $_done" > "$STUB_DIR/hook.next.21"
  rn --lane auto --refill 21,9
  assert_file_exists "$STUB_DIR/hook.ok" "${_case%%|*}: the stage did all of its git steps" "$(cat "$ERR")"
  assert_eq "21 9 " "$(asked)" "${_case%%|*}: the lane goes on" "$(cat "$ERR")"
  assert_file_absent "$LANE" "${_case%%|*}: the lane is retired at the end"
done
# The image that should start issue 9 cannot start: 9 is still named.
refill_case
printf 'mv "$(dirname "$0")/pipeline-budget.sh" "$d/"\n' > "$STUB_DIR/hook.next.21"
ends_lane "failed start" "stop reason=scripts-missing"
mv "$STUB_DIR/pipeline-budget.sh" "$GS/"
# No lane at all (its root cannot be made): the first issue is not lost either.
refill_case
sed "s|\"lanes_dir\": \"[^\"]*\"|\"lanes_dir\": \"$SANDBOX/tracked.txt/lanes\"|" "$SANDBOX/talos.pipeline.json" > "$SANDBOX/cfg.new"
mv "$SANDBOX/cfg.new" "$SANDBOX/talos.pipeline.json"
rn --lane auto --refill 21,9
assert_eq "stop action=wait reason=no-free-lane|" "$OUT|$(asked)" "no lane: nothing is started"
assert_contains "$(cat "$ERR")" "talos: lane refill not-started=21,9" "no lane: the whole list is named"

# ── Only the driver's own stop line decides ──────────────────────────────────
# forge <stop line>: a stage adds it to the run's scratch output, and links the
# old `.refill` name to a file outside.
forge() {
  printf 'keep\n' > "$STUB_DIR/victim"
  { printf 'o="${TALOS_COLLECT_CACHE%%/*}/run.pairs"\n[ -f "$o" ] && : > "$d/forged"\n'
    printf 'printf "stop\\0%s\\0" >> "$o"\nln -s "$d/victim" "$o.refill"\n' "$1"; } > "$STUB_DIR/hook.next.21"
}
refill_case
printf 'action=wait reason=cap\n' > "$STUB_DIR/answer.21"
forge "merged pr=1"
export _TALOS_STOP_LINE="merged pr=1" _RUN_REFILL=",9"
ends_lane "forged end" "stop merged pr=1"$'\n'"stop action=wait reason=cap"
unset _TALOS_STOP_LINE _RUN_REFILL
assert_file_exists "$STUB_DIR/forged" "forged end: the scratch output was there to forge"
refill_case
forge "reason=cap"
rn --lane auto --refill 21,9
assert_eq "21 9 |stop action=wait reason=none" "$(asked)|$OUT" "forged cap: the real wait hands the lane on, with one stop line" "$(cat "$ERR")"
assert_eq "keep" "$(cat "$STUB_DIR/victim")" "forged cap: nothing is written through a .refill link"

# state_of <stop line>: what the allow-list makes of it.
state_of() { ( . "$GS/pipeline-lanes.sh"; _talos_lane_refill_state "$1"; printf '%s:%s' "$_state" "$_why" ); }
while IFS='|' read -r _want _line; do
  assert_eq "$_want" "$(state_of "$_line")" "allow-list: ${_line:-no stop line}"
done <<'TALOS_states7Hq2Lw'
finished:issue-closed|reason=issue-closed issue=21
queued:queue-merged|queue verdict=merged merged=12 issue=21 verdict=merged merged=13 issue=9
parked:ci-pending|verdict=wait recovered=qa reason=ci-pending
parked:base-synced|action=wait reason=base-synced pr=12 issue=21
parked:base-synced|verdict=wait reason=base-synced
parked:blocked|reason=blocked issue=21 pr=12
parked:handoff|verdict=handoff
parked:design-decision|verdict=ask-owner reason=design-decision stage=reviewer
parked:forbidden-files|verdict=block reason=forbidden-files
:|
:|merged pr=12 reason=checkout-return-failed
:|queue verdict=merged merged=12 issue=21 verdict=wait reason=queue-busy
:|queue verdict=merged merged=12 issue=21 checkout=failed
:|verdict=block
:|verdict=block reason=budget-exceeded
:|verdict=block reason=max-fix-attempts issue=21 count=3 max=3
:|verdict=block reason=record-failed
:|verdict=blocked reason=forbidden-files
:|verdict=ask-owner reason=budget-exceeded
:|action=wait reason=blocked-label
:|action=wait reason=provider-quota retry_after_s=60
:|reason=test-budget pr=12 issue=21
:|reason=stop-requested
TALOS_states7Hq2Lw

# ── The handoff file: what is left of the list, and how to go on ─────────────
HAND="$SANDBOX/.git/talos/talos-status.md"
handoff() { bash "$RUN" run --handoff 2>&1; }
refill_case; rm -f "$HAND"
rn --lane auto --refill 21,9,23 --max-iterations 1
assert_contains "$(cat "$HAND")" "run --lane auto --refill 9,23 --max-iterations 1" "handoff: the settled issue is left out, the rest and the options stay"
assert_contains "$(cat "$HAND")" "$LANE" "handoff: the lane that is gone is still named"
assert_contains "$(cat "$HAND")" "Parked earlier: #21, reason blocked, a person" "handoff: a stop between issues keeps why the last one was parked"
# Two parked issues, one on CI and one held, each left behind by an exec.
refill_case; rm -f "$HAND"
printf 'action=merge pr=11 issue=21\n' > "$STUB_DIR/answer.21"
printf 'verdict=wait\nreason=ci-pending\n' > "$STUB_DIR/gate.11"
printf 'action=wait reason=blocked issue=9 on=issue\n' > "$STUB_DIR/answer.9"
printf 'action=wait reason=cap\n' > "$STUB_DIR/answer.23"
rn --lane auto --refill 21,9,23,24
assert_contains "$(cat "$HAND")" "Parked earlier: #21, reason ci-pending, a later run" "handoff: an issue parked on CI is kept across two moves"
assert_contains "$(cat "$HAND")" "Parked earlier: #9, reason blocked, a person" "handoff: so is a held one"
assert_contains "$(cat "$HAND")" "run --lane auto --refill 23,24 " "handoff: neither is in the command, and the order stays"
# A cap on this issue is a person's to lift: only the untouched rest is offered.
refill_case; rm -f "$HAND"
printf 'stop reason=max-total-dispatches\n' > "$STUB_DIR/answer.21"
rn --lane auto --refill 21,9,23
assert_contains "$(cat "$HAND")" "On hold: a person has to settle #21" "handoff: max-total-dispatches is a hold"
assert_contains "$(cat "$HAND")" "run --lane auto --refill 9,23 " "handoff: and the rest can go on"
assert_eq "600" "$(python3 -I -c 'import os, sys; print("%o" % (os.stat(sys.argv[1]).st_mode & 0o777))' "$HAND")" "handoff: the file is the owner's alone"
refill_case; rm -f "$HAND"
rn --lane auto --refill 21
assert_contains "$(cat "$HAND")" "On hold: a person has to settle #21" "handoff: a blocked issue is on hold"
assert_not_contains "$(cat "$HAND")" "--refill 21" "handoff: no command is offered for it"
# A hold met before any dispatch: only this issue's own ref says its work is saved.
refill_case; rm -f "$HAND"
git -C "$SANDBOX" update-ref refs/talos/wip/210/developer "$BASE_SHA"
rn --lane auto --refill 21
assert_not_contains "$(cat "$HAND")" "saved to a local ref" "handoff: another issue's saved work is not this one's"
git -C "$SANDBOX" update-ref -d refs/talos/wip/210/developer
git -C "$SANDBOX" update-ref refs/talos/wip/21/developer "$BASE_SHA"
refill_case; rm -f "$HAND"
rn --lane auto --refill 21
assert_contains "$(cat "$HAND")" "Unfinished work: saved to a local ref" "handoff: a held restart finds the saved work"
assert_contains "$(cat "$HAND")" "On hold: a person has to settle #21" "handoff: and it stays on hold"
refill_case; rm -f "$HAND"
rn --lane auto --refill 21,9
assert_contains "$(cat "$HAND")" "Parked earlier: #21, reason blocked, a person has to settle it first; unfinished work saved to a local ref" "handoff: a parked issue keeps its saved work"
assert_not_contains "$(cat "$HAND")" "Unfinished work: saved" "handoff: the issue after it has none"
git -C "$SANDBOX" update-ref -d refs/talos/wip/21/developer
# Work left in the lane by the issue that ended the run: the rest does not go there.
refill_case; rm -f "$HAND"
printf 'printf "dirt\\n" > tracked.txt\n' > "$STUB_DIR/hook.next.21"
rn --lane auto --refill 21,9
assert_contains "$(cat "$HAND")" "NOT saved" "handoff: unsaved work is named"
assert_contains "$(cat "$HAND")" "git -C $LANE status" "handoff: and the lane that holds it is the one to look at"
assert_contains "$(cat "$HAND")" "run --lane auto --refill 9 " "handoff: the issues that are not on hold can go on"
# A lane that is not there: the run never started, and nothing of the list is lost.
refill_case; rm -f "$HAND"
sed "s|\"lanes_dir\": \"[^\"]*\"|\"lanes_dir\": \"$SANDBOX/tracked.txt/lanes\"|" "$SANDBOX/talos.pipeline.json" > "$SANDBOX/cfg.new"
mv "$SANDBOX/cfg.new" "$SANDBOX/talos.pipeline.json"
rn --lane auto --refill 21,9
assert_contains "$(cat "$HAND")" "reason no-free-lane" "handoff: an end before the lane is recorded"
assert_contains "$(cat "$HAND")" "--refill 21,9 " "handoff: with the whole list"
# kill -9 after a handover, so in an image reached by exec. The watcher ends the
# record; nothing else runs here before the file is read.
refill_case; rm -f "$HAND"
printf 'kill -9 "$TALOS_RUN_PID"\n' > "$STUB_DIR/hook.next.9"
rn --lane auto --refill 21,9,23
wait_until 15 grep -q 'Stopped: interrupted' "$HAND"
assert_eq "0" "$?" "handoff: the watcher records a foreground run's abrupt death" "$(cat "$HAND")"
assert_contains "$(cat "$HAND")" "run --lane auto --refill 9,23 " "handoff: the issue it died on comes first, then the rest"
# The driver and its watcher at once: the next read finds out.
refill_case; rm -f "$HAND"
printf 'kill -9 $(ps -axo pid=,ppid=,command= | awk -v p="$TALOS_RUN_PID" '"'"'$2 == p && /talos_runs.py watch/ { print $1 }'"'"') "$TALOS_RUN_PID"\n' > "$STUB_DIR/hook.next.9"
rn --lane auto --refill 21,9
assert_contains "$(cat "$HAND")" "Refill issues not started: none" "handoff: the handover was written before the death"
assert_not_contains "$(cat "$HAND")" "Stopped:" "handoff: with no watcher the record is stale"
assert_contains "$(handoff)" "Stopped: interrupted" "handoff: a read ends the stale record"
assert_contains "$(cat "$HAND")" "run --lane auto --refill 9 " "handoff: and refreshes the file"
# The file is no input and its failure no stop.
refill_case; rm -f "$HAND"
printf 'keep\n' > "$STUB_DIR/victim"
ln -s "$STUB_DIR/victim" "$HAND"
rn --lane auto --refill 21,9
assert_eq "0|21 9 |keep" "$RC|$(asked)|$(cat "$STUB_DIR/victim")" "handoff: a link in its place is not written through, and the run goes on"
assert_contains "$(cat "$ERR")" "talos.sh run: handoff-unwritten" "handoff: the failed write is said"
rm -f "$HAND"
# hand_unit <code>: the hooks of a run on issue 9 that is no refill, under set -u
# with _RUN_SINCE and _RUN_REFILL unset; <code> runs before its exit hook.
UNIT="$SANDBOX/hand-unit"
hand_unit() {
  rm -rf "${UNIT:?}"; mkdir -p "$UNIT"
  ( set -u
    SCRIPT_DIR="$GS"; . "$GS/pipeline-lanes.sh"
    _talos_state_dir() { printf '%s' "$UNIT"; }
    unset _RUN_SINCE _RUN_REFILL
    _RUN_CONTROL="" _lane="" _issue=9 _run_root="$PWD" _max=1 _fresh=1
    _talos_hand_begin
    eval "$1" ) 2>&1
}
assert_eq "" "$(hand_unit ':')" "handoff unit: nothing is unbound on an ordinary run"
assert_contains "$(cat "$UNIT/talos-status.md")" "Stopped: interrupted" "handoff unit: and its end is written"
assert_eq "" "$(hand_unit '_RUN_SAVED=abc _RUN_SAVED_ISSUE=9 _TALOS_RUN_CONTINUES=1')" "handoff unit: an image that goes on by exec"
assert_contains "$(cat "$UNIT/talos-status.md")" "saved to a local ref" "handoff unit: records the work its hooks saved"
assert_not_contains "$(cat "$UNIT/talos-status.md")" "Stopped:" "handoff unit: and no end"
for _code in '_TALOS_RUN_CONTINUES=1' ':'; do
  assert_eq "" "$(hand_unit "_RUN_SAVED=abc _RUN_SAVED_ISSUE=7; $_code")" "handoff unit: another issue was rescued ($_code)"
  assert_not_contains "$(cat "$UNIT/talos-status.md")" "saved to a local ref" "handoff unit: that is not this issue's work ($_code)"
done
# A save that failed stays NOT saved, whatever an older ref holds.
git -C "$SANDBOX" update-ref refs/talos/wip/9/docs "$BASE_SHA"
for _code in '_RUN_SAVE_FAILED=1' '_RUN_UNSUPPORTED=1' '_TALOS_STOP_LINE="reason=work-unsaved issue=9 path=/x"'; do
  assert_eq "" "$(hand_unit "$_code")" "handoff unit: a failed save ($_code)"
  assert_contains "$(cat "$UNIT/talos-status.md")" "Unfinished work: NOT saved; other work of this issue is saved to a local ref" "handoff unit: both are said ($_code)"
done
git -C "$SANDBOX" update-ref -d refs/talos/wip/9/docs
# The docs stage's worktree is one to look at, never the lane, and no other stage's.
assert_eq "" "$(hand_unit '_talos_control_stage docs 9 pr=4 "$UNIT"; _RUN_SAVE_FAILED=1')" "handoff unit: a docs stage that could not be saved"
assert_contains "$(cat "$UNIT/talos-status.md")" "git -C $UNIT status" "handoff unit: its worktree is named"
assert_not_contains "$(cat "$UNIT/talos-status.md")" "--lane $UNIT" "handoff unit: and not offered as the lane"
assert_eq "" "$(hand_unit '_talos_control_stage docs 9 pr=4 "$(git rev-parse --show-toplevel)"')" "handoff unit: docs in the driver's checkout"
assert_not_contains "$(cat "$UNIT/talos-status.md")" "Docs worktree" "handoff unit: that is no worktree of its own"
assert_eq "" "$(hand_unit '_talos_control_stage docs 9 pr=4 "$UNIT"; _talos_control_stage qa 9 pr=4 ""')" "handoff unit: the stage after docs"
assert_not_contains "$(cat "$UNIT/talos-status.md")" "Docs worktree" "handoff unit: does not keep the docs worktree"
# ticks <fifth argument>: the handoff writes of one wait.
ticks() {
  ( . "$GS/pipeline-replay.sh"
    _talos_hand() { printf '%s ' "$1"; }
    _talos_run_stop_check() { :; }
    TALOS_RETRY_SLEEP_SCALE=0 TALOS_LEASE_RENEW_S=1
    _talos_run_ticks 3 "" "" "" "$1" )
}
assert_eq "wait-x " "$(ticks wait-x)" "handoff: a wait is written once, not on every tick"
assert_eq "" "$(ticks ci)" "handoff: a CI chunk writes nothing"

# ── Refill is explicit: a list, a lane, and no other mode ────────────────────
refill_case
for _args in "--refill 21" "--lane auto --refill 21,21" "--lane auto --refill 21,,9" "--lane auto --refill 0" \
  "--lane auto --refill 21 --issue 9" "--lane auto --refill 21 --wait-retry"; do
  # shellcheck disable=SC2086
  rn $_args
  assert_eq "2|stop reason=usage" "$RC|$OUT" "usage: run $_args is refused"
done
assert_eq "" "$(asked)" "usage: a refused run asks for nothing"

finish
