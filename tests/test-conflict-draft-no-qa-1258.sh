#!/usr/bin/env bash
# test-conflict-draft-no-qa-1258.sh -- a conflicting draft whose only missing approval
# is qa:pass reaches the developer merge-base round instead of waiting at the merge
# gate's approvals step (#1258). Under pr.ready_gate off QA runs only once a PR is
# ready, so a draft that conflicts with its base usually has no qa:pass yet.
# Tests are named by the spec's criterion id.
#   AC1  gate merge, draft without qa:pass, confirmed conflict outside the union paths:
#        redispatch merge-conflict, never approvals-missing
#   AC2  gate merge, the same draft with a union-path-only conflict: wait base-synced
#   AC3  the repro: `run --issue` dispatches the developer merge-conflict round
#   AC4  a conflicting draft with every approval keeps #1235's answer
#   AC5  a draft without qa:pass and no confirmed conflict waits on QA as today
#   AC6  a ready PR, or a draft missing another approval too, waits as today
#   AC7  the collect routing (pipeline-next.py) is unchanged
# AC8-AC10 are prose (CHANGELOG.md, docs/reference.md, no new config key).
# The fixture is tests/talos-run-sections.sh, as tests/test-queue-conflict-route-1235.sh
# uses it: the real gate and run drive stubbed vcs verbs; pipeline-mergebase.sh is a
# stub. The run and `next` cases use the real pipeline-status-file.sh collect over the
# same verb-level stub. No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=1258 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

printf '%s' "$STUB_BODY" > "$GS/pipeline-mergebase.sh"
# The run and collect cases need the real collect. A tree of its own (scripts/ beside
# templates/): talos.sh env's isolation check reads the config resolver next to the
# scripts dir, and prompts render from ../templates.
GC="$SANDBOX/gct/scripts"
mkdir -p "$GC"
ln -s "$SANDBOX/templates" "$SANDBOX/gct/templates"
cp "$GS"/* "$GC/"
cp "$TALOS_ROOT/scripts/pipeline-status-file.sh" "$GC/"

HEAD12=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
NOQA='{"name": "docs:done"}, {"name": "review:approved"}, {"name": "security:approved"}'
ALL='{"name": "qa:pass"}, '"$NOQA"
jc() { journal | grep -c -E "$1"; }
has_line() { grep -qx -- "$1" <<< "$OUT"; }
flat() { printf '%s\n' "$OUT" | tr '\n' '|' | sed 's/|$//'; }
assert_line() { if has_line "$2"; then pass "$1"; else fail "$1" "no line '$2' in: $(flat)"; fi; }
assert_no_line() { if has_line "$2"; then fail "$1" "line '$2' in: $(flat)"; else pass "$1"; fi; }
gm() { rm -f "$STUB_DIR/journal"; OUT="$(bash "$RUN" gate merge 12 9 </dev/null 2>"$ERR")"; RC=$?; }

# gate_fx <draft|ready> <labels>: PR 12 of issue 9, github, pr.draft on,
# merge.queue_ci unset (resolves pr), merge.auto_sync false.
gate_fx() {
  merge_fixture "$2" ', "merge": {"auto_sync": false}'
  if [ "$1" = draft ]; then
    printf draft > "$STUB_DIR/pr-is-draft.12"; printf 0 > "$STUB_DIR/pr-is-draft.12.rc"
  else
    draft_ready
  fi
}
# conflict <path> <mergebase rc>: conflict-files lists the path; the sync exits rc.
conflict() { printf '%s\n' "$1" > "$STUB_DIR/conflict-files.out"; printf '%s' "$2" > "$STUB_DIR/mergebase.rc"; }

# ── AC1-AC2: gate merge, a conflicting draft without qa:pass ─────────────────
gate_fx draft "$NOQA"
conflict scripts/talos.sh 3
gm
assert_line "AC1 a conflicting draft without qa:pass (mergebase exit 3) answers verdict=redispatch" "verdict=redispatch"
assert_line "AC1 the reason is merge-conflict" "reason=merge-conflict"
assert_no_line "AC1 no reason=approvals-missing line" "reason=approvals-missing"
assert_eq "1" "$(jc '^mergebase 12$')" "AC1 pipeline-mergebase.sh ran once on PR 12"

gate_fx draft "$NOQA"
conflict CHANGELOG.md 0
gm
assert_line "AC2 a union-path-only conflict on a draft without qa:pass answers verdict=wait" "verdict=wait"
assert_line "AC2 the reason is base-synced" "reason=base-synced"
assert_no_line "AC2 never reason=approvals-missing" "reason=approvals-missing"

# ── AC4: a conflicting draft with every approval keeps #1235's answer ────────
gate_fx draft "$ALL"
conflict scripts/talos.sh 3
gm
assert_eq "verdict=redispatch|reason=merge-conflict" "$(flat)" "AC4 a conflicting draft with qa:pass answers redispatch reason=merge-conflict"
assert_eq "1" "$(jc '^vcs conflict-files 12$')" "AC4 conflict-files is read once"
assert_eq "1" "$(jc '^mergebase 12$')" "AC4 pipeline-mergebase.sh ran once"

# ── AC5: no confirmed conflict keeps the QA wait ─────────────────────────────
for cf in empty failed; do
  gate_fx draft "$NOQA"
  printf 3 > "$STUB_DIR/mergebase.rc"
  if [ "$cf" = empty ]; then : > "$STUB_DIR/conflict-files.out"; else
    printf 'scripts/talos.sh\n' > "$STUB_DIR/conflict-files.out"; printf 1 > "$STUB_DIR/conflict-files.rc"
  fi
  gm
  assert_eq "verdict=wait|reason=approvals-missing|missing=qa:pass" "$(flat)" \
    "AC5 a draft without qa:pass and conflict-files $cf answers wait approvals-missing"
  assert_eq "0" "$(jc '^mergebase ')" "AC5 conflict-files $cf: no pipeline-mergebase.sh run"
done

# ── AC6: only the draft-window qa wait yields to a conflict ──────────────────
gate_fx ready "$NOQA"
conflict scripts/talos.sh 3
gm
assert_line "AC6 a conflicting ready PR without qa:pass answers verdict=wait" "verdict=wait"
assert_line "AC6 the ready PR's reason is approvals-missing" "reason=approvals-missing"
assert_line "AC6 the ready PR misses qa:pass" "missing=qa:pass"
assert_eq "0" "$(jc '^mergebase ')" "AC6 the ready PR: no pipeline-mergebase.sh run"
gate_fx draft '{"name": "docs:done"}, {"name": "security:approved"}'
conflict scripts/talos.sh 3
gm
assert_line "AC6 a conflicting draft missing review:approved too answers verdict=wait" "verdict=wait"
assert_line "AC6 that draft's reason is approvals-missing" "reason=approvals-missing"
assert_line "AC6 that draft misses qa:pass and review:approved" "missing=qa:pass,review:approved"
assert_eq "0" "$(jc '^mergebase ')" "AC6 that draft: no pipeline-mergebase.sh run"

# ── AC3, AC7: the collect, next and run ──────────────────────────────────────
# col_fx: draft PR 12 of issue 9 without qa:pass, listed by list-prs; merge.auto on,
# pr.draft on, ready_gate and queue_ci unset; the collect is the real one.
col_fx() {
  reset_stubs
  LEASE_RESET
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "issues": {"max_parallel": 1}, "roles": {"qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "ci": {"parallel_with_qa": false}, "merge": {"auto": true, "auto_sync": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$SANDBOX/talos.pipeline.json"
  export LIST_PRS="[{\"number\":12,\"title\":\"t\",\"headRefName\":\"fix/issue-9-x\",\"baseRefName\":\"main\",\"isCrossRepository\":false,\"isDraft\":true,\"headRefOid\":\"$HEAD12\",\"labels\":[$NOQA]}]"
  export LIST_ISSUES='[{"number":9,"title":"t","labels":[{"name":"pipeline:review"}],"body":""}]'
  printf '%s' "$HEAD12" > "$STUB_DIR/pr-head.12"
  printf draft > "$STUB_DIR/pr-is-draft.12"; printf 0 > "$STUB_DIR/pr-is-draft.12.rc"
}
stage12() {
  rm -f "$STUB_DIR/journal"
  OUT="$(bash "$GC/pipeline-status-file.sh" collect </dev/null 2>"$ERR")"; RC=$?
  printf '%s' "$OUT" | python3 -I -c 'import json, sys
d = json.load(sys.stdin)
print(" ".join(p["stage"] for p in d.get("prs", []) if p.get("n") == 12))' 2>/dev/null
}
conflicting() { printf 'CONFLICTING' > "$STUB_DIR/pr-mergeable.out"; printf 1 > "$STUB_DIR/pr-mergeable.rc"; }

col_fx
conflicting
assert_eq "merge" "$(stage12)" "AC7 a CONFLICTING draft without qa:pass has stage merge"
NXT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" next --issue 9 </dev/null 2>/dev/null)"
assert_contains "$NXT" "action=merge pr=12 issue=9" "AC7 next answers action=merge pr=12 issue=9"
col_fx
printf 'MERGEABLE' > "$STUB_DIR/pr-mergeable.out"; printf 0 > "$STUB_DIR/pr-mergeable.rc"
assert_eq "ready" "$(stage12)" "AC7 a draft without qa:pass whose pr-mergeable exits 0 has stage ready"

# AC3: the repro end to end.
col_fx
conflicting
conflict scripts/talos.sh 3
printf '{"number": 12, "headRefName": "fix/issue-9-x", "baseRefName": "main", "labels": [%s], "state": "open"}' "$NOQA" > "$STUB_DIR/view-pr.12"
printf 'https://github.com/acme/widget/pull/12\nmerged the base\n' > "$STUB_DIR/message.developer"
printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' > "$STUB_DIR/pr-head.12.after"
printf 'cp "$d/pr-head.12.after" "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.1"
OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" run --issue 9 --max-iterations 1 </dev/null 2>"$ERR")"; RC=$?
assert_eq "1" "$(jc '^agent developer$')" "AC3 the run dispatches the developer once"
assert_eq "1" "$(jc 'record-attempt 9 developer --pr 12')" "AC3 the round goes through gate fix-round (the developer attempt is recorded)"
assert_contains "$(cat "$STUB_DIR/agent.stdin" 2>/dev/null)" "PR #12 conflicts with the base branch" "AC3 the developer prompt carries the merge-conflict summary"
assert_not_contains "$OUT" "reason=approvals-missing" "AC3 the run output never contains reason=approvals-missing"

finish
