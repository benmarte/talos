#!/usr/bin/env bash
# test-merge-queue-ci-candidate-gates.sh -- under `merge.queue_ci: candidate` a PR
# enters the merge queue only after its own required checks pass: once every
# approval is current the draft is routed to `ready` (ready-pr starts its checks),
# `next` waits on them as `ci`, and `gate merge` enqueues on green. Tests are named
# by the spec's criterion id. The fixture is tests/test-merge-queue-ci-candidate.sh's
# (sourced with QC_FIXTURE_ONLY=1; it sources helpers.sh). No network, no LLM call.
set -u
QC_FIXTURE_ONLY=1 . "$(dirname "$0")/test-merge-queue-ci-candidate.sh"
enq() { jc "^hooks post_stage queue_enqueue orchestrator 42 --pr 12 --sha $HEAD12 --ci candidate"; }

gate_fix ready 2
gm
assert_eq "verdict=wait" "$(line1)" "AC1 candidate: a ready PR whose required checks are pending is not enqueued"
assert_line "AC1 candidate: the wait is ci-pending" "reason=ci-pending"
assert_eq "0|0" "$(jc '^vcs upsert-pr-comment ')|$(jc 'queue_enqueue')" "AC1 candidate: no queue marker and no queue_enqueue event"

gate_fix draft 2
gm
assert_eq "verdict=redispatch" "$(line1)" "AC2 candidate: a draft with every approval current is redispatched"
assert_line "AC2 candidate: the redispatch is draft-pr" "reason=draft-pr"
assert_eq "0" "$(jc '^vcs upsert-pr-comment ')" "AC2 candidate: a draft gets no queue marker"

ALL="docs:done,review:approved,security:approved,qa:pass"
assert_eq "ready" "$(nxt candidate "$ALL")" "AC3 candidate: a draft with every approval current, qa:pass too, is the ready stage"
assert_eq "ci" "$(nxt candidate "$ALL" ready 2)" "AC3 candidate: a ready PR whose required checks are pending is the ci wait"
assert_eq "merge" "$(nxt candidate "$ALL" ready 0)" "AC3 candidate: a ready PR whose required checks passed goes to the merge gate"

q_reset; q_pr 11 41 a11.txt x11; q_pr 12 42 a12.txt x12
printf 'ready' > "$STUB_DIR/pr-is-draft.11.out"; printf '1' > "$STUB_DIR/pr-is-draft.11.rc"
printf 'draft' > "$STUB_DIR/pr-is-draft.12.out"
qr
assert_eq "verdict=merged" "$(line1)" "AC4 candidate: the queue merges a ready member and a draft member"
assert_eq "merge-pr 11>ready-pr 12>merge-pr 12>cancel-pr-runs 12" "$(order 'ready-pr|merge-pr|cancel-pr-runs')" \
  "AC4 candidate: a ready member gets no ready-pr or cancel-pr-runs; a draft member gets ready-pr before merge-pr, cancel-pr-runs after"
q_reset; q_pr 11 41 a11.txt x11
printf 'draft' > "$STUB_DIR/pr-is-draft.11.out"; printf '1' > "$STUB_DIR/ready-pr.11.rc"
qr
assert_line "AC4 candidate: a failed ready-pr on a draft member blocks" "reason=ready-pr-failed"
assert_eq "0" "$(jc '^vcs merge-pr ')" "AC4 candidate: a failed ready-pr merges nothing"

gate_fix ready 0
gm
assert_eq "verdict=wait" "$(line1)" "AC5 candidate: a ready PR whose required checks passed answers wait"
assert_line "AC5 candidate: it is queued" "reason=queued"
assert_eq "1|1" "$(jc '^vcs upsert-pr-comment 12 ')|$(enq)" "AC5 candidate: the queue marker is written and queue_enqueue carries ci=candidate"

# A protected base reads candidate as pr: every gate merge under the Talos queue
# relays the resolver's note, whatever it ends in, and only once.
NOTE="note reason=queue-ci-protected base=main"
prot() { printf 'checks' > "$STUB_DIR/base-protection.out"; printf '1' > "$STUB_DIR/base-protection.rc"; }
notes() { printf '%s\n' "$OUT" | grep -cx -- "$NOTE"; }
gate_fix ready 2; prot
gm
assert_eq "verdict=wait" "$(line1)" "AC4 protected base: a ready PR whose required checks are pending waits"
assert_line "AC4 protected base: the wait is ci-pending" "reason=ci-pending"
assert_line "AC4 protected base: a ci-pending gate carries the note" "$NOTE"
gate_fix draft 2; prot
gm
assert_eq "verdict=redispatch" "$(line1)" "AC5 protected base: a draft is redispatched"
assert_line "AC5 protected base: the redispatch is draft-pr" "reason=draft-pr"
assert_line "AC5 protected base: a draft-pr gate carries the note" "$NOTE"
gate_fix ready 2
gm
assert_line "AC6 open base: the gate still ends ci-pending" "reason=ci-pending"
assert_eq "0" "$(notes)" "AC6 open base: no queue-ci-protected note"
gate_fix ready 0; prot
gm
assert_line "AC7 protected base: a green PR is queued" "reason=queued"
assert_eq "1" "$(notes)" "AC7 protected base: the note is printed exactly once"
assert_eq "1" "$(jc "^hooks post_stage queue_enqueue orchestrator 42 --pr 12 --sha $HEAD12 --ci pr")" "AC7 protected base: queue_enqueue carries ci=pr"

finish
