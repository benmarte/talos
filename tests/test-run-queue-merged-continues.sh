#!/usr/bin/env bash
# test-run-queue-merged-continues.sh -- under `merge.queue: talos` a run whose
# queue pass merged goes on to its next pass, as after a direct merge; every
# other queue answer ends it. `queue run` is canned ($STUB_DIR/queue.out); gate
# merge and the loop are the real ones. The fixture is talos-run-sections.sh.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=1493 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

mv "$GS/talos.sh" "$GS/talos.real"
cat > "$GS/talos.sh" <<'TALOS_stubqueueH5tRw9Kc'
#!/usr/bin/env bash
if [ "${1:-}" = queue ]; then
  printf 'queue run\n' >> "${STUB_DIR:?}/journal"
  cat "$STUB_DIR/queue.out"
  [ ! -f "$STUB_DIR/hook.queue" ] || . "$STUB_DIR/hook.queue"
  exit 0
fi
exec bash "$(dirname "$0")/talos.real" "$@"
TALOS_stubqueueH5tRw9Kc

STOPF="$SANDBOX/.git/talos/run.stop"
# qm <queue pass output> [run args...]: PR 12 passes every merge gate and is
# queued; after the pass the state holds no PR and no queued issue.
qm() {
  local _q="$1"; shift
  merge_fixture "$ALL_APPROVALS" ', "merge": {"queue": "talos"}'
  draft_ready
  rm -f "$STOPF"
  printf 'owner' > "$STUB_DIR/current-user"
  printf '{"comments":[]}' > "$STUB_DIR/read-comments.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'upserted pr=12 comment=created' > "$STUB_DIR/upsert-pr-comment.out"
  printf '%b\n' "$_q" > "$STUB_DIR/queue.out"
  printf '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"held":[],"inflight":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.drained"
  printf 'cp "$STUB_DIR/collect.drained" "$STUB_DIR/collect.json"\n' > "$STUB_DIR/hook.queue"
  export LIST_PRS="[]"
  TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 rn "$@"
}
stops() { printf '%s\n' "$OUT" | grep '^stop ' | tr '\n' '>' | sed 's/>$//'; }

MERGED='verdict=merged\nprs=12\nmerged=12 issue=9'
qm "$MERGED" --max-iterations 5
assert_eq "0" "$RC" "AC1 a run whose queue pass merged exits 0"
assert_eq "stop queue verdict=merged prs=12 merged=12 issue=9>stop action=wait reason=none" "$(stops)" \
  "AC1 the queue line is printed, then the next pass asks next and ends on its answer"

qm "$MERGED" --max-iterations 1
assert_eq "stop queue verdict=merged prs=12 merged=12 issue=9>stop reason=iterations-exhausted max=1" "$(stops)" \
  "AC1 the pass after a queue merge counts against --max-iterations"

qm "$MERGED" --issue 9 --max-iterations 5
assert_eq "stop queue verdict=merged prs=12 merged=12 issue=9" "$(stops)" \
  "AC1 a --issue run ends after its queue merge, as after a direct merge"

qm "$MERGED\ncheckout=failed" --max-iterations 5
assert_eq "stop queue verdict=merged prs=12 merged=12 issue=9 checkout=failed reason=checkout-return-failed" "$(stops)" \
  "AC1 a queue merge that left the checkout unreturned ends the run, as after a direct merge"

# A drain that merged a batch, then ended on a stop line, ends the run (its last
# verdict= line is still merged; the stub exits 0).
qm "$MERGED\nstop reason=trust-unverified" --max-iterations 5
assert_eq "0" "$RC" "AC1 a drain that merged then stopped exits 0"
assert_eq "stop queue verdict=merged prs=12 merged=12 issue=9 stop reason=trust-unverified" "$(stops)" \
  "AC1 a drain that merged then stopped prints one stop line and starts no next pass"

# AC2: the answer is the pass's last verdict= line (a drain prints one per batch).
for _q in 'verdict=wait\nreason=candidate-timeout' 'verdict=block\nreason=merge-failed' \
  'verdict=ejected\nejected=12' 'verdict=merged\nmerged=11 issue=8\nverdict=wait\nreason=head-moved'; do
  qm "$_q" --max-iterations 5
  assert_eq "stop queue $(printf '%b' "$_q" | tr '\n' ' ' | sed 's/ $//')" "$(stops)" \
    "AC2 '$_q' ends the run on its stop queue line"
done

qm 'verdict=wait\nreason=stop-requested' --max-iterations 5
assert_eq "stop reason=stop-requested" "$(stops)" "AC3 a stop request seen inside the queue pass ends the run"

finish
