#!/usr/bin/env bash
# test-queue-conflict-route-1235.sh -- a PR that conflicts with its base reaches the
# developer merge-base round instead of parking on `draft-pr` or a CI wait (#1235).
# Tests are named by the spec's criterion id.
#   AC1  gate merge, draft PR, confirmed conflict outside the union paths: merge-conflict
#   AC2  gate merge, draft PR, union-path-only conflict: wait base-synced
#   AC3  gate merge, ready PR with pending checks, confirmed conflict: merge-conflict
#   AC4  gate merge with no confirmed conflict keeps draft-pr / ci-pending, and the
#        clean-head branch of step 7 still runs only after step 6
#   AC5  next: a CONFLICTING ready PR with pending checks is routed to merge
#   AC6  next: a CONFLICTING draft PR with every approval is routed to merge
#   AC7  next keeps ci / ready when the PR is not CONFLICTING, or merge.auto is false;
#        green and red checks go to merge with no pr-mergeable read
#   AC8  merge.queue_ci is resolved once per run: one base-protection read, candidate
#        everywhere, the draft is queued; queue-ci inside a run answers the run's value
#   AC9  the repro: `run --issue` dispatches the developer merge-conflict round
#   AC10 outside a run queue-ci and `talos.sh env` resolve as today
# AC11 is prose (docs/reference.md and the CHANGELOG).
# The fixture is tests/talos-run-sections.sh (as tests/test-merge-conflict-local-check.sh):
# the real gate and run drive stubbed vcs verbs; pipeline-mergebase.sh is a stub. The
# `next` cases (and the run cases) use the real pipeline-status-file.sh collect over the
# same verb-level stub. No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=1235 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

printf '%s' "$STUB_BODY" > "$GS/pipeline-mergebase.sh"
# The run and collect cases need the real collect (the routing under test).
# A tree of its own (scripts/ beside templates/): talos.sh env's isolation check reads
# the config resolver next to the scripts dir, and prompts render from ../templates.
GC="$SANDBOX/gct/scripts"
mkdir -p "$GC"
ln -s "$SANDBOX/templates" "$SANDBOX/gct/templates"
cp "$GS"/* "$GC/"
cp "$TALOS_ROOT/scripts/pipeline-status-file.sh" "$GC/"

HEAD12=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
APPROVED='{"name": "qa:pass"}, {"name": "docs:done"}, {"name": "review:approved"}, {"name": "security:approved"}'
jc() { journal | grep -c -E "$1"; }
has_line() { grep -qx -- "$1" <<< "$OUT"; }
assert_line() { if has_line "$2"; then pass "$1"; else fail "$1" "no line '$2' in: $(printf '%s' "$OUT" | tr '\n' '|')"; fi; }
assert_no_line() { if has_line "$2"; then fail "$1" "line '$2' in: $(printf '%s' "$OUT" | tr '\n' '|')"; else pass "$1"; fi; }
gm() { rm -f "$STUB_DIR/journal"; OUT="$(bash "$RUN" gate merge 12 9 </dev/null 2>"$ERR")"; RC=$?; }

# gate_fx <draft|ready> [<extra merge members>]: PR 12 of issue 9 with every approval
# current, github, pr.draft on, merge.queue_ci unset (resolves pr), auto_sync false.
gate_fx() {
  merge_fixture "$APPROVED" ", \"merge\": {\"auto_sync\": false${2:+, $2}}"
  if [ "$1" = draft ]; then
    printf draft > "$STUB_DIR/pr-is-draft.12"; printf 0 > "$STUB_DIR/pr-is-draft.12.rc"
  else
    draft_ready
  fi
}

# ── AC1-AC4: gate merge ──────────────────────────────────────────────────────
gate_fx draft
printf 'scripts/talos.sh\n' > "$STUB_DIR/conflict-files.out"
printf 3 > "$STUB_DIR/mergebase.rc"
gm
assert_line "AC1 a conflicting draft (mergebase exit 3) answers verdict=redispatch" "verdict=redispatch"
assert_line "AC1 the reason is merge-conflict" "reason=merge-conflict"
assert_no_line "AC1 not reason=draft-pr" "reason=draft-pr"
assert_eq "1" "$(jc '^mergebase 12$')" "AC1 pipeline-mergebase.sh ran once on PR 12"
assert_eq "1" "$(jc '^vcs conflict-files 12$')" "AC1 conflict-files is read once"

gate_fx draft
printf 'CHANGELOG.md\n' > "$STUB_DIR/conflict-files.out"
printf 0 > "$STUB_DIR/mergebase.rc"
gm
assert_line "AC2 a union-path-only conflict on a draft answers verdict=wait" "verdict=wait"
assert_line "AC2 the reason is base-synced" "reason=base-synced"
assert_no_line "AC2 not reason=draft-pr" "reason=draft-pr"

gate_fx ready '"required_checks": ["build"]'
printf 2 > "$STUB_DIR/pr-checks-required.rc"
printf 'scripts/talos.sh\n' > "$STUB_DIR/conflict-files.out"
printf 3 > "$STUB_DIR/mergebase.rc"
gm
assert_line "AC3 a conflicting ready PR with pending checks answers verdict=redispatch" "verdict=redispatch"
assert_line "AC3 the reason is merge-conflict" "reason=merge-conflict"
assert_no_line "AC3 not reason=ci-pending" "reason=ci-pending"

# AC4: no confirmed conflict keeps today's answers.
for cf in empty failed; do
  gate_fx draft
  if [ "$cf" = empty ]; then : > "$STUB_DIR/conflict-files.out"; else printf 1 > "$STUB_DIR/conflict-files.rc"; fi
  gm
  assert_eq "verdict=redispatch|reason=draft-pr" "$(printf '%s\n' "$OUT" | tr '\n' '|' | sed 's/|$//')" \
    "AC4 a draft with conflict-files $cf answers redispatch reason=draft-pr"
  gate_fx ready '"required_checks": ["build"]'
  printf 2 > "$STUB_DIR/pr-checks-required.rc"
  if [ "$cf" = empty ]; then : > "$STUB_DIR/conflict-files.out"; else printf 1 > "$STUB_DIR/conflict-files.rc"; fi
  gm
  assert_eq "verdict=wait|reason=ci-pending" "$(printf '%s\n' "$OUT" | tr '\n' '|' | sed 's/|$//')" \
    "AC4 a pending-check ready PR with conflict-files $cf answers wait reason=ci-pending"
done
# The clean-head branch (provider lag) still runs only after step 6.
gate_fx ready '"required_checks": ["build"]'
printf 2 > "$STUB_DIR/pr-checks-required.rc"
: > "$STUB_DIR/conflict-files.out"
printf 'CONFLICTING' > "$STUB_DIR/pr-mergeable.out"; printf 1 > "$STUB_DIR/pr-mergeable.rc"
gm
assert_line "AC4 a lagging CONFLICTING read with pending checks still waits on CI first" "reason=ci-pending"
assert_eq "0" "$(jc '^vcs pr-mergeable ')" "AC4 the provider-lag read is not made ahead of step 6"
gate_fx ready '"required_checks": ["build"]'
: > "$STUB_DIR/conflict-files.out"
printf 'CONFLICTING' > "$STUB_DIR/pr-mergeable.out"; printf 1 > "$STUB_DIR/pr-mergeable.rc"
gm
assert_line "AC4 green checks and a lagging CONFLICTING read: wait reason=base-synced as today" "reason=base-synced"
assert_eq "1" "$(jc '^vcs conflict-files 12$')" "AC4 step 7 reuses the early conflict-files read (one call)"

# ── AC5-AC7: next (the collect stage) ────────────────────────────────────────
# col_fx <draft|ready> <merge.auto> <required checks: yes|no>: PR 12 of issue 9, every
# approval label, listed by list-prs; the collect is the real one.
col_fx() {
  reset_stubs
  LEASE_RESET
  local _rc=""
  [ "$3" = no ] || _rc=', "required_checks": ["build"]'
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "issues": {"max_parallel": 1}, "roles": {"qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "ci": {"parallel_with_qa": false}, "merge": {"auto": %s, "auto_sync": false%s}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    "$2" "$_rc" > "$SANDBOX/talos.pipeline.json"
  local _d=false
  [ "$1" = ready ] || _d=true
  export LIST_PRS="[{\"number\":12,\"title\":\"t\",\"headRefName\":\"fix/issue-9-x\",\"baseRefName\":\"main\",\"isCrossRepository\":false,\"isDraft\":$_d,\"headRefOid\":\"$HEAD12\",\"labels\":[$APPROVED]}]"
  export LIST_ISSUES='[{"number":9,"title":"t","labels":[{"name":"pipeline:review"}],"body":""}]'
  printf '%s' "$HEAD12" > "$STUB_DIR/pr-head.12"
  if [ "$1" = draft ]; then
    printf draft > "$STUB_DIR/pr-is-draft.12"; printf 0 > "$STUB_DIR/pr-is-draft.12.rc"
  else
    draft_ready
  fi
}
stage12() {
  rm -f "$STUB_DIR/journal"
  OUT="$(bash "$GC/pipeline-status-file.sh" collect </dev/null 2>"$ERR")"; RC=$?
  printf '%s' "$OUT" | python3 -I -c 'import json, sys
d = json.load(sys.stdin)
print(" ".join(p["stage"] for p in d.get("prs", []) if p.get("n") == 12))' 2>/dev/null
}
conflicting() { printf 'CONFLICTING' > "$STUB_DIR/pr-mergeable.out"; printf 1 > "$STUB_DIR/pr-mergeable.rc"; }

col_fx ready true yes
printf 2 > "$STUB_DIR/pr-checks-required.rc"; conflicting
assert_eq "merge" "$(stage12)" "AC5 a CONFLICTING ready PR with pending checks is routed to merge, not ci"
assert_eq "1" "$(jc '^vcs pr-mergeable 12$')" "AC5 one pr-mergeable read"
NXT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" next --issue 9 </dev/null 2>/dev/null)"
assert_contains "$NXT" "action=merge pr=12 issue=9" "AC5 next answers action=merge pr=12 issue=9"
assert_not_contains "$NXT" "reason=ci" "AC5 next does not answer wait reason=ci"

col_fx draft true no
conflicting
assert_eq "merge" "$(stage12)" "AC6 a CONFLICTING draft with every approval is routed to merge, not ready"
assert_eq "1" "$(jc '^vcs pr-mergeable 12$')" "AC6 one pr-mergeable read"

# AC7: not CONFLICTING, or merge.auto false, keeps today's stage.
for m in 0 2 3; do
  col_fx ready true yes
  printf 2 > "$STUB_DIR/pr-checks-required.rc"
  printf 'X' > "$STUB_DIR/pr-mergeable.out"; printf '%s' "$m" > "$STUB_DIR/pr-mergeable.rc"
  assert_eq "ci" "$(stage12)" "AC7 pending checks with pr-mergeable exit $m stays ci"
  col_fx draft true no
  printf 'X' > "$STUB_DIR/pr-mergeable.out"; printf '%s' "$m" > "$STUB_DIR/pr-mergeable.rc"
  assert_eq "ready" "$(stage12)" "AC7 a draft with pr-mergeable exit $m stays ready"
done
col_fx ready false yes
printf 2 > "$STUB_DIR/pr-checks-required.rc"; conflicting
assert_eq "ci" "$(stage12)" "AC7 merge.auto false: a CONFLICTING pending-check PR stays ci"
assert_eq "0" "$(jc '^vcs pr-mergeable ')" "AC7 merge.auto false: no pr-mergeable read"
col_fx draft false no
conflicting
assert_eq "ready" "$(stage12)" "AC7 merge.auto false: a CONFLICTING draft stays ready"
assert_eq "0" "$(jc '^vcs pr-mergeable ')" "AC7 merge.auto false (draft): no pr-mergeable read"
col_fx ready true yes
printf 0 > "$STUB_DIR/pr-checks-required.rc"; conflicting
assert_eq "merge" "$(stage12)" "AC7 green checks go to merge"
assert_eq "0" "$(jc '^vcs pr-mergeable ')" "AC7 green checks: no pr-mergeable read"
col_fx ready true yes
printf 1 > "$STUB_DIR/pr-checks-required.rc"; printf 'pr-checks-required: failed: build\n' > "$STUB_DIR/pr-checks-required.err"; conflicting
assert_eq "merge" "$(stage12)" "AC7 red checks go to merge"
assert_eq "0" "$(jc '^vcs pr-mergeable ')" "AC7 red checks: no pr-mergeable read"

# qc10: a queue_ci=candidate config whose base-protection answers checks (pr today).
qc10() {
  reset_stubs
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "issues": {"max_parallel": 1}, "execution": {"isolation": "branch"}, "roles": {"qa": true}, "pr": {"draft": true}, "merge": {"queue": "talos", "queue_ci": "candidate"}}' \
    > "$SANDBOX/talos.pipeline.json"
  printf 'checks' > "$STUB_DIR/base-protection.out"; printf 1 > "$STUB_DIR/base-protection.rc"
}

# ── AC8: merge.queue_ci resolved once per run ────────────────────────────────
# base-protection answers checks-bypass on its first call and fails on every later one.
col_fx draft true no
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "issues": {"max_parallel": 1}, "roles": {"qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "ci": {"parallel_with_qa": false}, "merge": {"queue": "talos", "queue_ci": "candidate", "auto_sync": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
  > "$SANDBOX/talos.pipeline.json"
printf 'checks-bypass' > "$STUB_DIR/base-protection.out"; printf 1 > "$STUB_DIR/base-protection.rc"
cat > "$STUB_DIR/hook.base-protection" <<'TALOS_bphookQ7wLx2Pd'
if [ "$(grep -c '^vcs base-protection' "$d/journal")" -gt 1 ]; then
  : > "$d/base-protection.out"; printf 2 > "$d/base-protection.rc"
fi
TALOS_bphookQ7wLx2Pd
: > "$STUB_DIR/conflict-files.out"
printf 'MERGEABLE' > "$STUB_DIR/pr-mergeable.out"
printf '{"comments": []}' > "$STUB_DIR/read-comments.12"
printf '{"number": 12, "headRefName": "fix/issue-9-x", "baseRefName": "main", "labels": [%s], "state": "open"}' "$APPROVED" > "$STUB_DIR/view-pr.12"
OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" run --issue 9 --max-iterations 1 </dev/null 2>"$ERR")"; RC=$?
assert_eq "1" "$(jc '^vcs base-protection ')" "AC8 the run reads base-protection once"
# The gate's reason=queued writes the talos:queue marker; the run then hands the queue to
# its runner, whose stub comment read finds no marker, so the run's own end line is the runner's.
assert_eq "1" "$(jc '^vcs upsert-pr-comment 12 --marker queue ')" "AC8 the draft with every approval is enqueued (the gate's reason=queued writes the queue marker)"
assert_not_contains "$OUT" "draft-pr" "AC8 never redispatch reason=draft-pr"
assert_not_contains "$OUT" "reason=draft" "AC8 collect did not route the draft to the ready wait"
assert_eq "0" "$(jc '^vcs ready-pr ')" "AC8 the draft is not marked ready"
# The run hands its value to every child: queue-ci inside a run answers it with no read.
qc10
OUT="$(cd "$SANDBOX" && env "TALOS_RUN_QUEUE_CI=candidate" bash "$GC/pipeline-draft-check.sh" queue-ci 2>/dev/null)"
assert_eq "candidate|0" "$OUT|$(jc '^vcs base-protection ')" "AC8 inside a run (the run's value set) queue-ci answers it with no read"

# ── AC9: the repro end to end ────────────────────────────────────────────────
col_fx ready true yes
printf 2 > "$STUB_DIR/pr-checks-required.rc"; conflicting
printf 'scripts/talos.sh\n' > "$STUB_DIR/conflict-files.out"
printf 3 > "$STUB_DIR/mergebase.rc"
printf '{"number": 12, "headRefName": "fix/issue-9-x", "baseRefName": "main", "labels": [%s], "state": "open"}' "$APPROVED" > "$STUB_DIR/view-pr.12"
printf 'https://github.com/acme/widget/pull/12\nmerged the base\n' > "$STUB_DIR/message.developer"
printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' > "$STUB_DIR/pr-head.12.after"
printf 'cp "$d/pr-head.12.after" "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.1"
OUT="$(cd "$SANDBOX" && TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GC/talos.sh" run --issue 9 --max-iterations 1 </dev/null 2>"$ERR")"; RC=$?
assert_eq "1" "$(jc '^agent developer$')" "AC9 the run dispatches the developer once"
assert_eq "1" "$(jc 'record-attempt 9 developer --pr 12')" "AC9 the round goes through gate fix-round (the developer attempt is recorded)"
assert_contains "$(cat "$STUB_DIR/agent.stdin" 2>/dev/null)" "PR #12 conflicts with the base branch" "AC9 the developer prompt carries the merge-conflict summary"
assert_not_contains "$OUT" "stop action=wait reason=ci" "AC9 never stop action=wait reason=ci"
assert_not_contains "$OUT" "reason=draft-pr" "AC9 never redispatch reason=draft-pr"

# ── AC10: outside a run, queue-ci and talos.sh env resolve as today ──────────
qc10
OUT="$(cd "$SANDBOX" && bash "$GC/pipeline-draft-check.sh" queue-ci 2>"$ERR")"
assert_eq "pr|note reason=queue-ci-protected base=main" "$OUT|$(cat "$ERR")" "AC10 standalone queue-ci: checks reads pr with the protected note"
assert_eq "1" "$(jc '^vcs base-protection ')" "AC10 standalone queue-ci reads base-protection"
# A value that is not pr or candidate (never one a run sets) is ignored: resolved as today.
qc10
OUT="$(cd "$SANDBOX" && env "TALOS_RUN_QUEUE_CI=bogus" bash "$GC/pipeline-draft-check.sh" queue-ci 2>/dev/null)"
assert_eq "pr|1" "$OUT|$(jc '^vcs base-protection ')" "AC10 a value that is not pr or candidate is ignored and resolved as today"
# After a run that resolved candidate, a standalone call never reuses that value.
qc10
OUT="$(cd "$SANDBOX" && bash "$GC/pipeline-draft-check.sh" queue-ci 2>/dev/null)"
assert_eq "pr|1" "$OUT|$(jc '^vcs base-protection ')" "AC10 after the AC8 run a standalone call reads base-protection again (no reuse)"
qc10
mkdir -p "$SANDBOX/envproj" && ln -sfn "$GC" "$SANDBOX/envproj/scripts"
OUT="$(cd "$SANDBOX/envproj" && bash "$GC/talos.sh" env </dev/null 2>"$ERR")"
assert_contains "$OUT" "QUEUE_CI=pr" "AC10 talos.sh env prints QUEUE_CI=pr for a protected base"
assert_contains "$(cat "$ERR")" "note reason=queue-ci-protected base=main" "AC10 talos.sh env passes the protected note through"
assert_eq "1" "$(jc '^vcs base-protection ')" "AC10 talos.sh env reads base-protection"

finish
