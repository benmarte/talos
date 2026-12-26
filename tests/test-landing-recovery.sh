#!/usr/bin/env bash
# A provider can accept a merge even if its response never reaches the driver.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000
for name in worktree status mergebase; do printf '%s' "$STUB_BODY" > "$GS/pipeline-$name.sh"; done
origin="$SANDBOX/origin.git"
git init -q --bare "$origin" && git remote set-url origin "$origin" || exit 1
printf 'tested\n' > version
git add version && git commit -qm tested && git push -q origin HEAD:main || exit 1
receipt="$(git rev-parse HEAD)"
tree="$(git rev-parse 'HEAD^{tree}')"
merge_fixture "$ALL_APPROVALS"
draft_ready
export LIST_ISSUES='[{"number":9,"state":"open","labels":[]}]'
printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
printf 'bot' > "$STUB_DIR/current-user"
printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
printf 'closes' > "$STUB_DIR/pr-closes-issue.12"
printf '{"comments":[]}' > "$STUB_DIR/read-comments.9"
cat > "$STUB_DIR/hook.merge-pr" <<'HOOK'
# The forge made the commit reachable from the base. Lose its success response.
printf '%s\n' "$TALOS_MERGE_ISSUE" "$TALOS_MERGE_ISSUE_LABELS" "$TALOS_MERGE_PR_LABELS" > "$d/guard"
cp "$d/pr-head.12" "$d/pr-merge-commit.12"
exit 1
HOOK
run_merge() { rn --issue 9 --max-iterations 1; }
run_merge
assert_contains "$OUT" 'reason=merge-failed' 'lost response does not report success' "$(cat "$ERR")"
assert_not_contains "$OUT" 'merged=pr=12' 'no false acknowledgement'
assert_contains "$(cat "$STUB_DIR/guard")" $'9\npipeline:ready\nqa:pass' 'passes both gate label sets to conditional write'
assert_not_contains "$(journal)" 'vcs close-issue' 'no bookkeeping without confirmation'
printf '%040d' 0 > "$STUB_DIR/pr-head.12"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'refuse a different PR head'
printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
printf 1 > "$STUB_DIR/read-comments.9.rc"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'unreadable comments cannot authorize a duplicate'
assert_not_contains "$(journal)" 'vcs comment-issue' 'no repeat on unreadable marker state'
assert_contains "$OUT" 'warn reason=comments-unreadable issue=9' 'recovery forwards the comment read warning'
assert_contains "$(journal)" 'worktree to-base 9' 'failed recovery returns the checkout'
rm "$STUB_DIR/read-comments.9.rc"
for failed in 'exit 1' 'echo "{}"; exit 0' 'echo "[{}]"; exit 0'; do
  printf '%s\n' "$failed" > "$STUB_DIR/hook.list-issues"
  run_merge
  assert_contains "$OUT" 'recovery=unverified' 'unreadable issue list cannot prove closure'
done
rm "$STUB_DIR/hook.list-issues"
printf 1 > "$STUB_DIR/pr-closes-issue.12.rc"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'unknown closing relationship leaves the intent pending'
assert_not_contains "$(journal)" 'vcs comment-issue' 'no premature comment while closure is uncertain'
assert_not_contains "$(journal)" 'status 9 Done' 'no premature Done transition'
assert_not_contains "$(journal)" 'worktree remove 9' 'uncertain recovery preserves the worktree'
assert_not_contains "$(journal)" 'hooks post_stage issue-closed' 'no false closure event'
rm "$STUB_DIR/pr-closes-issue.12.rc"
printf '{"comments":[{"author":{"login":"bot"},"body":"<!-- talos:issue-closed pr=12 -->"}]}' > "$STUB_DIR/read-comments.9"
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'confirmed landing resumes post-merge' "$(cat "$ERR")"
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'only one attempt to merge'
assert_eq 1 "$(journal | grep -c '^vcs close-issue 9 --no-comment')" 'close repaired without a duplicate comment'
assert_not_contains "$(journal)" 'vcs comment-issue' 'author marker suppresses a second comment'
printf '{"prs":[],"pr_total":0,"ignored":[],"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
export LIST_ISSUES='[]'
printf '{"state":"closed","labels":[],"number":9}' > "$STUB_DIR/view-issue.9"
run_merge
assert_eq 1 "$(journal | grep -c '^vcs close-issue 9 ')" 'completed journal cannot run twice'
# The initial merge can get a valid acknowledgement but fail later. A
# following invocation must finish cleanup, not try to merge the same PR.
merge_fixture "$ALL_APPROVALS"
draft_ready
export LIST_ISSUES='[{"number":9,"labels":[]}]'
printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
printf '%s' "$receipt" > "$STUB_DIR/pr-merge-commit.12"
printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
printf 1 > "$STUB_DIR/status.rc"
run_merge
assert_contains "$OUT" 'recovery=unverified' 'board failure keeps the acknowledged landing pending'
rm "$STUB_DIR/status.rc"
printf '{"comments":[{"author":{"login":"bot"},"body":"<!-- talos:issue-closed pr=12 -->"}]}' > "$STUB_DIR/read-comments.9"
export LIST_ISSUES='[]'
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'next invocation retries incomplete cleanup'
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'a bookkeeping failure never repeats the merge'
assert_eq 1 "$(journal | grep -c '^vcs comment-issue ')" 'a bookkeeping failure does not duplicate the comment'
assert_eq 2 "$(journal | grep -c '^status 9 Done')" 'the failed board transition is retried'
assert_eq 1 "$(journal | grep -c '^hooks post_stage merged orchestrator 9 ')" 'the board retry does not repeat the merge event'
assert_eq 1 "$(journal | grep -c '^notify merged #9 ')" 'the board retry does not repeat the notice'

landing_fixture() {
  merge_fixture "$ALL_APPROVALS" "${1:-}"
  draft_ready
  export LIST_ISSUES='[{"number":9,"labels":[]}]'
  printf '%s' "$receipt" > "$STUB_DIR/pr-head.12"
  printf '%s' "$receipt" > "$STUB_DIR/pr-merge-commit.12"
  printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
}
record="$SANDBOX/.git/talos/landing-main"
landing_fixture
printf 1 > "$STUB_DIR/batch-members.9.rc"
run_merge
assert_not_contains "$(journal)" 'vcs merge-pr ' 'an unreadable membership snapshot prevents the merge'
landing_fixture
printf '10\n' > "$STUB_DIR/batch-members.9"
printf '{"comments":[]}' > "$STUB_DIR/read-comments.10"
printf 1 > "$STUB_DIR/comment-issue.10.rc"
printf 'rm -f "$d/batch-members.9"\n' > "$STUB_DIR/hook.merge-pr"
run_merge
assert_contains "$OUT" 'warn reason=comment-failed issue=10' 'batch comment failure reaches run'
assert_contains "$(journal)" 'worktree to-base 9' 'checkout returned even before the comment barrier'
assert_not_contains "$(journal)" 'vcs close-issue ' 'a missing member comment holds even the lead close'
assert_not_contains "$(journal)" 'status 9 Done' 'a missing member comment holds the board'
assert_not_contains "$(journal)" 'notify merged ' 'nothing sent before the last required comment'
assert_not_contains "$(journal)" 'hooks post_stage merged ' 'no early merge event'
assert_not_contains "$(journal)" 'agent ' 'no dispatch while the journal is pending'
sweep="$(bash "$GS/talos.sh" sweep 9)"
assert_contains "$sweep" 'warn reason=landing-pending' 'sweep defers to the interrupted batch'
assert_not_contains "$(journal)" 'worktree sweep' 'sweep cannot remove an interrupted batch worktree'
assert_not_contains "$(journal)" 'vcs close-issue' 'sweep cannot bypass the comment barrier'
# The member was already closed by the forge and is no longer discoverable.
printf '{}' > "$STUB_DIR/read-comments.10"
rm "$STUB_DIR/comment-issue.10.rc"
run_merge
assert_contains "$OUT" 'warn reason=comments-unreadable issue=10' 'an object without a comment list is not an empty thread'
printf '{"comments":[]}' > "$STUB_DIR/read-comments.10"
# status takes the issue as its first argument, not as a provider verb.
printf '[ "$1" != 10 ] || exit 1\n' > "$STUB_DIR/hook.status"
rn --issue 10 --max-iterations 1
assert_contains "$OUT" 'warn reason=board-failed issue=10' 'a targeted member can resume the recorded batch'
rm "$STUB_DIR/hook.status"
export LIST_ISSUES='[]'
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'the whole recorded batch completes'
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'batch recovery never merges again'
assert_eq 1 "$(journal | grep -c '^vcs comment-issue 9 ')" 'lead comment is not repeated while a member waits'
assert_eq 2 "$(journal | grep -c '^vcs comment-issue 10 ')" 'only the failed member comment is retried'
assert_eq 1 "$(journal | grep -c '^status 9 Done')" 'a successful lead board move is not replayed'
assert_eq 2 "$(journal | grep -c '^status 10 Done')" 'the provider-closed member gets its board retry'
assert_eq 1 "$(journal | grep -c '^hooks post_stage merged orchestrator 10 ')" 'member merge event happens once'
assert_not_contains "$(journal)" 'vcs close-issue 10' 'provider closure needs no second close'

landing_fixture
printf 1 > "$STUB_DIR/comment-issue.9.rc"
run_merge
assert_contains "$OUT" 'warn reason=comment-failed issue=9' 'direct merge prints its warning'
export LIST_ISSUES='[{"number":9,"labels":[{"name":"pipeline:ready"}]}]'
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'verified requeue retires the old landing'
assert_eq 1 "$(journal | grep -c '^vcs comment-issue 9 ')" 'no comment retry on a requeued issue'
assert_not_contains "$(journal)" 'vcs close-issue' 'no close after requeue'
assert_not_contains "$(journal)" 'status 9 Done' 'no move after requeue'
landing_fixture
printf ': > "$d/requeued"\n' > "$STUB_DIR/hook.comment-issue"
cat > "$STUB_DIR/hook.list-issues" <<'HOOK'
if [ -f "$d/requeued" ]; then echo '[{"number":9,"labels":["pipeline:ready"]}]'; exit 0; fi
HOOK
run_merge
assert_file_exists "$STUB_DIR/requeued" 'owner requeues after the initial issue read'
assert_not_contains "$(journal)" 'vcs close-issue' 'post-comment requeue prevents an obsolete close'
assert_not_contains "$(journal)" 'status 9 Done' 'post-comment requeue prevents the board move'

landing_fixture
printf 1 > "$STUB_DIR/close-issue.9.rc"
run_merge
assert_contains "$OUT" 'warn reason=close-failed issue=9' 'a failed close remains pending'
assert_not_contains "$(journal)" 'status 9 Done' 'the board waits for a successful close'
assert_not_contains "$(journal)" 'notify merged ' 'a failed close is not announced as done'
rm "$STUB_DIR/close-issue.9.rc"
printf 1 > "$STUB_DIR/notify.rc"
run_merge
assert_contains "$OUT" 'warn reason=notify-failed issue=9' 'a non-blocking warning is not lost on success'
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'failed notices do not keep the landing open'
assert_eq 1 "$(journal | grep -c '^vcs comment-issue 9 ')" 'a close retry never repeats the comment'
assert_eq 1 "$(journal | grep -c '^hooks post_stage issue-closed orchestrator 9 ')" 'issue-closed is delivered after the retry'

landing_fixture ', "comments":{"header":""}'
printf 1 > "$STUB_DIR/status.rc"
run_merge
rm "$STUB_DIR/status.rc"
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'open after a recorded close is a reopen'
assert_not_contains "$(journal)" 'vcs comment-issue' 'empty header requires no comment'
assert_eq 1 "$(journal | grep -c '^vcs close-issue 9 ')" 'a reopened issue stays open'
assert_eq 1 "$(journal | grep -c '^status 9 Done')" 'a reopen cancels the pending board move'

# The real GitHub board adapter can return success with an unverified sentinel.
landing_fixture
printf 'talos:board-unverified project=4\n' > "$STUB_DIR/status.out"
run_merge
assert_contains "$OUT" 'warn reason=board-failed issue=9' 'an unverified board response is not a completed move'
export LIST_ISSUES='[]'
run_merge
assert_file_exists "$record" 'second unverified board move remains pending'
run_merge
assert_eq 3 "$(journal | grep -c '^status 9 Done')" 'the last board attempt is the third'
assert_contains "$OUT" 'warn reason=landing-retries-exhausted issue=9 step=board' 'last failed move requests manual reconciliation'
assert_file_absent "$record" 'a permanently unavailable board does not block future landings'
assert_eq 1 "$(journal | grep -c '^notify merged #9 ')" 'board retries do not repeat notices'

landing_fixture
printf 1 > "$STUB_DIR/merge-pr.rc"
run_merge
printf 'issue=9 held=12000 expires=13800 pid=%s\n' "$$" > "$LEASE"
run_merge
assert_not_contains "$(journal)" 'vcs comment-issue' 'a live issue lease prevents recovery'
LEASE_RESET
# A pre-snapshot record cannot prove that a vanished member never existed.
legacy="$(cut -d' ' -f1-6 "$record")"
printf '%s\n' "$legacy" > "$record"
run_merge
assert_contains "$OUT" 'warn reason=landing-members-unknown' 'old-format landing requests manual reconciliation'
assert_eq "$legacy" "$(cat "$record")" 'old-format landing is preserved intact'
assert_not_contains "$(journal)" 'vcs comment-issue' 'old-format landing never guesses the batch'
rn --issue 20 --max-iterations 1
assert_contains "$OUT" 'recovery=unverified' 'an unknown batch may hold any issue, so no target is unrelated'

# A merge request without an answer (#1707). $1 is the reviewed head.
pending() {
  landing_fixture
  printf '%s' "$1" > "$STUB_DIR/pr-head.12"
  rm "$STUB_DIR/pr-merge-commit.12"
  printf 1 > "$STUB_DIR/merge-pr.rc"
  run_merge
  rm "$STUB_DIR/merge-pr.rc"
  saved="$(cat "$record")"
}
idle='{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}'
moved="$(printf '%040d' 1)"
# want | pr-state | its status | live head | status of the head read | recorded steps
for row in "retired|closed|0|$receipt|0|-" "retired|open|0|$moved|0|-" \
  "kept|open|0|$receipt|0|-" "kept|closed|1|$receipt|0|-" "kept|open|1|$moved|0|-" "kept||0|$moved|0|-" \
  "kept|closed|0|$receipt|1|-" "kept|open|0|garbage|0|-" "kept|merged|0|$receipt|0|-" "kept|merged|0|$moved|0|-" \
  "kept|closed|0|$receipt|0|-,9.closes"; do
  IFS='|' read -r want state src live hrc steps <<< "$row"
  pending "$receipt"
  saved="${saved%-}$steps"
  printf '%s\n' "$saved" > "$record"
  printf '%s' "$state" > "$STUB_DIR/pr-state.12"
  printf '%s' "$src" > "$STUB_DIR/pr-state.12.rc"
  printf '%s' "$live" > "$STUB_DIR/pr-head.12"
  printf '%s' "$hrc" > "$STUB_DIR/pr-head.12.rc"
  printf '%s' "$idle" > "$STUB_DIR/collect.json"
  printf '{"state":"closed","labels":[],"number":9}' > "$STUB_DIR/view-issue.9"
  run_merge
  if [ "$want" = retired ]; then
    assert_file_absent "$record" "retired: $row"
    assert_contains "$(cat "$ERR")" 'landing retired pr=12 issue=9' "the retirement is reported: $row"
    assert_not_contains "$OUT" 'recovery=' "the run goes on: $row"
  else
    assert_eq "$saved" "$(cat "$record" 2>/dev/null)" "kept: $row"
    assert_contains "$OUT" 'recovery=unverified' "the run stops: $row"
  fi
  assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" "no second merge: $row"
  assert_not_contains "$(journal)" 'vcs close-issue' "no close: $row"
done

# The merge landed and the head moved afterwards. Only a commit with the tree
# the reviewed head merges to is that landing.
blob="$(printf 'reviewed\n' | git hash-object -w --stdin)"
changed="$(printf '100644 blob %s\tversion\n' "$blob" | git mktree)"
reviewed="$(git commit-tree -m reviewed -p "$receipt" "$changed")"
squash="$(git commit-tree -m squash -p "$receipt" "$changed")"
different="$(git commit-tree -m different -p "$squash" "$tree")"
git push -q origin "$different:refs/heads/main" || exit 1
pending "$reviewed"
printf '%s' "$moved" > "$STUB_DIR/pr-head.12"
printf merged > "$STUB_DIR/pr-state.12"
printf '%s' "$different" > "$STUB_DIR/pr-merge-commit.12"
run_merge
assert_eq "$saved" "$(cat "$record" 2>/dev/null)" 'a merge of other content is neither healed nor dropped'
assert_not_contains "$(journal)" 'vcs close-issue' 'a merge of other content closes nothing'
printf '%s' "$squash" > "$STUB_DIR/pr-merge-commit.12"
run_merge
assert_contains "$OUT" 'recovered=pr=12 issue=9' 'a completed merge survives a moved head' "$(cat "$ERR")"
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'a moved head never repeats a completed merge'
git push -q -f origin "$receipt:refs/heads/main" || exit 1

# Another issue can be worked on beside an unresolved landing, but not merged.
pending "$receipt"
printf open > "$STUB_DIR/pr-state.12"
base_cfg
printf '%s' "$idle" | sed 's/"queued":\[\]/"queued":[20]/' > "$STUB_DIR/collect.json"
printf '{"comments":[]}' > "$STUB_DIR/read-comments.20"
printf '{"number":20,"title":"t","labels":[{"name":"pipeline:ready"}],"body":"body","state":"open"}' > "$STUB_DIR/view-issue.20"
printf 'CONFIRMED: ok\n' > "$STUB_DIR/message"
rn --issue 20 --max-iterations 1
assert_contains "$(journal)" 'agent validator' 'an unrelated target is dispatched' "$OUT $(cat "$ERR")"
assert_contains "$(cat "$ERR")" 'landing pending pr=12 issue=9' 'the unresolved landing is named'
assert_eq "$saved" "$(cat "$record")" 'the unrelated run leaves the record alone'
rn --max-iterations 1
assert_contains "$OUT" 'recovery=unverified' 'an untargeted run still stops'
queue_lock="$SANDBOX/.git/talos-queue-main.lock.d"
mkdir "$queue_lock" && printf '%s:held\n' "$$" > "$queue_lock/pid"
rn --issue 20 --max-iterations 1
assert_eq 2 "$(journal | grep -c '^agent validator')" 'an unrelated target does not wait for a live landing'
run_merge
assert_contains "$OUT" 'recovery=busy' 'the landing issue itself waits for the lock'
assert_eq "$$:held" "$(cat "$queue_lock/pid")" 'the live lock is not taken'
rm -rf "${queue_lock:?}"

# Another lane is landing. An untargeted run sent nothing itself: it waits, a
# bounded time, and its end is never reported as an unclear merge.
hold() { mkdir -p "$queue_lock" && printf '%s:held\n' "$$" > "$queue_lock/pid"; }
busy_sleeps() { sed -n 's/^wait-retry sleep=\([0-9]*\) reason=landing-busy .*/\1/p' "$ERR" | paste -sd' ' -; }
# release_after_wait [record]: the holder is done once the run is seen waiting.
release_after_wait() {
  : > "$ERR"
  (
    wait_until 60 grep -q 'reason=landing-busy attempt=1 ' "$ERR"
    [ "${1:-}" != record ] || rm -f "${record:?}"
    rm -rf "${queue_lock:?}"
  ) &
  releaser=$!
}
run_gone() { case "$(ps -o stat= -p "$1" 2>/dev/null)" in '' | Z*) return 0 ;; esac; return 1; }
pending "$receipt"
printf open > "$STUB_DIR/pr-state.12"
printf '%s' "$idle" > "$STUB_DIR/collect.json"
hold
rn --max-iterations 1
assert_eq '0 stop action=wait reason=landing-busy' "$RC $OUT" 'a live landing is a wait for an untargeted run' "$(cat "$ERR")"
assert_eq '' "$(busy_sleeps)" 'without --wait-retry it does not sleep'
assert_contains "$(handoff_ended)" 'reason landing-busy' 'the handoff names the wait'
assert_not_contains "$(handoff_ended)" 'Merge not confirmed' 'the handoff claims no unclear merge'
assert_contains "$(handoff_ended)" '- Resume' 'the handoff offers the resume command'
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_eq '0 stop action=wait reason=landing-busy' "$RC $OUT" 'a landing that never ends does not hold the run for ever' "$(cat "$ERR")"
assert_eq '30 60 120 240 480' "$(busy_sleeps)" 'five bounded sleeps, then the end'
assert_eq "$$:held" "$(cat "$queue_lock/pid")" 'waiting leaves the live lock alone'
assert_eq "$saved" "$(cat "$record")" 'waiting leaves the record alone'

# A stop request and a signal both end the sleep.
for how in stop term; do
  TALOS_RETRY_SLEEP_SCALE=1 bash "$RUN" run --wait-retry > "$SANDBOX/busy.out" 2> "$SANDBOX/busy.err" & waiter=$!
  wait_until 30 grep -q 'reason=landing-busy attempt=1 ' "$SANDBOX/busy.err"
  assert_eq 0 "$?" "$how: the run reached its wait"
  if [ "$how" = stop ]; then bash "$RUN" run --stop > /dev/null 2>&1; else kill -TERM "$waiter"; fi
  wait_until 20 run_gone "$waiter"
  assert_eq 0 "$?" "$how: the sleep is cut short"
  run_gone "$waiter" || kill -KILL "$waiter" 2>/dev/null
  wait "$waiter" 2>/dev/null
  assert_eq 1 "$(grep -c '^wait-retry ' "$SANDBOX/busy.err")" "$how: no second sleep"
  assert_not_contains "$(handoff_ended)" 'Merge not confirmed' "$how: no unclear merge"
  [ "$how" != stop ] || assert_contains "$(cat "$SANDBOX/busy.out")" 'stop reason=stop-requested' 'stop: the end names the request'
done
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'no wait sent a second merge'

# The holder went away and left the landing unresolved: still the hard stop.
release_after_wait
TALOS_RETRY_SLEEP_SCALE=0.05 rn --wait-retry --max-iterations 1
wait "$releaser"
assert_eq 30 "$(busy_sleeps)" 'the run waited for the holder once'
assert_contains "$OUT" 'recovery=unverified' 'an unresolved landing stops the run after the wait'
assert_eq "1 $saved" "$RC $(cat "$record")" 'and stays on record'

# Neither an unreadable record nor a lock without a proven holder is waited for.
hold
printf 'garbage\n' > "$record"
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_eq '1 stop reason=merge-failed recovery=busy' "$RC $OUT" 'an unreadable record under a live lock is a hard stop'
assert_eq '' "$(busy_sleeps)" 'an unreadable record is not slept on'
printf '%s\n' "$saved" > "$record"
rm "$queue_lock/pid"
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_eq '1 stop reason=merge-failed recovery=busy' "$RC $OUT" 'a lock without a holder is a hard stop'
assert_eq '' "$(busy_sleeps)" 'a lock without a holder is not slept on'

# The other lane finishes its landing: the run goes on and merges its own PR.
landing_fixture
printf '%s 22 20 %s - - 20 %s -\n' "$receipt" "$receipt" "$$" > "$record"
hold
release_after_wait record
TALOS_RETRY_SLEEP_SCALE=0.05 rn --wait-retry --max-iterations 1
wait "$releaser"
assert_eq 30 "$(busy_sleeps)" 'the run waited for the other landing once'
assert_contains "$OUT" 'merged=pr=12' 'the run goes on once the landing is settled' "$(cat "$ERR")"
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'and merges once'

# The lock is taken when this run comes to merge: nothing was sent, so it waits.
landing_fixture
hold
rn --max-iterations 1
assert_eq 0 "$RC" 'a lock held at the merge is a clean end' "$(cat "$ERR")"
assert_contains "$OUT" 'stop action=wait reason=landing-busy pr=12 issue=9' 'the wait names the PR that was not merged'
assert_not_contains "$OUT" 'merge-failed' 'no merge failed'
assert_not_contains "$(handoff_ended)" 'Merge not confirmed' 'an unsent merge is not unclear'
TALOS_RETRY_SLEEP_SCALE=0 rn --wait-retry --max-iterations 1
assert_eq '30 60 120 240 480' "$(busy_sleeps)" 'the wait before a merge is bounded too'
assert_contains "$OUT" 'stop action=wait reason=landing-busy pr=12 issue=9' 'and ends as a wait'
run_merge
assert_eq '1 stop reason=merge-failed recovery=busy' "$RC $OUT" 'a targeted merge stops as before'
assert_not_contains "$(journal)" 'vcs merge-pr ' 'nothing merges beside a live landing'
assert_file_absent "$record" 'and no intent is recorded'
release_after_wait
TALOS_RETRY_SLEEP_SCALE=0.05 rn --wait-retry --max-iterations 2
wait "$releaser"
assert_contains "$OUT" 'merged=pr=12' 'the merge is made after the wait' "$(cat "$ERR")"
assert_eq 1 "$(journal | grep -c '^vcs merge-pr ')" 'the waiting merge is sent once'
rm -rf "${queue_lock:?}"

pending "$receipt"
printf open > "$STUB_DIR/pr-state.12"
for stub in view-pr.12 pr-head.12 pr-is-draft.12 pr-is-draft.12.rc pr-closes-issue.12; do
  cp "$STUB_DIR/$stub" "$STUB_DIR/${stub/12/22}"
done
cp "$STUB_DIR/read-comments.9" "$STUB_DIR/read-comments.20"
sed 's/"number": 9/"number": 20/' "$STUB_DIR/view-issue.9" > "$STUB_DIR/view-issue.20"
sed 's/"n":12,"issue":9/"n":22,"issue":20/' "$STUB_DIR/collect.json" > "$STUB_DIR/collect.new"
mv "$STUB_DIR/collect.new" "$STUB_DIR/collect.json"
rn --issue 20 --max-iterations 1
assert_contains "$OUT" 'recovery=busy' 'an unrelated merge stops at the single writer' "$(cat "$ERR")"
assert_not_contains "$(journal)" 'vcs merge-pr 22' 'nothing merges beside an unresolved landing'
assert_eq "$saved" "$(cat "$record")" 'the unresolved landing is not overwritten'
# Once the provider says it never landed, the same target can merge.
printf closed > "$STUB_DIR/pr-state.12"
printf 1 > "$STUB_DIR/merge-pr.rc"
rn --issue 20 --max-iterations 1
assert_contains "$(journal)" 'vcs merge-pr 22' 'an unrelated target retires a dead landing and merges'
assert_contains "$(cat "$record")" ' 22 20 ' 'the new merge has its own record'

# Leases: one this run already had outlives the recovery, one it took does not.
leases() (
  _LAND_FILE="$SANDBOX/lease-record"
  printf '%s 12 9 %s - - 9,10 1 -\n' "$receipt" "$receipt" > "$_LAND_FILE"
  . "$GS/pipeline-landing.sh"
  _talos_lease_pid_live() { return 1; }
  _landing_resume() { return 0; }
  _talos_lease() {
    case "$1:$2" in
      acquire:9) return 1 ;;
      check:9) _LS_BEST=own ;;
      release-own:*) echo "$2" >> "$SANDBOX/released" ;;
    esac
  }
  _landing_recover 9
)
leases
assert_eq '0 10' "$? $(cat "$SANDBOX/released")" 'only the lease taken for the recovery is released'

landing_fixture
printf 1 > "$STUB_DIR/merge-pr.rc"
run_merge
git branch -M main && git branch --set-upstream-to=origin/main main >/dev/null || exit 1
git checkout -qb feat/issue-9-extra
printf 'private\n' > version
git commit -qam private
private="$(git rev-parse HEAD)"
cp "$TALOS_ROOT/scripts/pipeline-worktree.sh" "$GS/pipeline-worktree.sh"
run_merge
assert_contains "$OUT" 'warn reason=branch-left issue=9' 'recovery warns about an unexpected local tip'
assert_eq main "$(git symbolic-ref --short HEAD)" 'recovery switches back to the base'
assert_eq "$private" "$(git rev-parse --verify refs/heads/feat/issue-9-extra)" 'recovery preserves an unpushed branch'
verify() { bash "$GS/pipeline-landing.sh" verify 12 "$1" 2>"$ERR"; }
verify "$tree"; assert_eq 0 "$?" 'landed tree matches tested prefix' "$(cat "$ERR")"
printf 'moved\n' > version; git commit -qam moved
later="$(git rev-parse HEAD)"
verify "$(git rev-parse 'HEAD^{tree}')"; assert_eq 1 "$?" 'different tree cannot pass'
printf '%s' "$later" > "$STUB_DIR/pr-merge-commit.12"
verify "$(git rev-parse 'HEAD^{tree}')"; assert_eq 1 "$?" 'matching tree on unlanded commit cannot pass'
git push -q origin HEAD:main
printf '%s' "$receipt" > "$STUB_DIR/pr-merge-commit.12"
verify "$tree"; assert_eq 0 "$?" 'later unrelated advance does not falsify the receipt'
finish
