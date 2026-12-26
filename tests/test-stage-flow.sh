#!/usr/bin/env bash
# test-stage-flow.sh -- the declared stage flow (#1354): pipeline.stages and
# pipeline.stage_when. A repo says which stages run, in what order and under
# which conditions; the driver routes by that declaration, and with no
# declaration it routes exactly as today.
#   AC1 no pipeline.stages: the default flow is today's order
#   AC2 a declared order is honored, and an omitted stage is never dispatched
#       nor required
#   AC3 a condition that does not match skips the stage and records nothing
#   AC4 an invalid declaration stops before any dispatch, one reason line
#   AC5 `talos.sh env` prints STAGES and STAGE_WHEN
# AC1's routing half is the golden in test-next-router-golden.sh: the flow line
# is checked here. Stubs only: no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
# The routing harness imports pipeline-next.py: no __pycache__ in the repo's scripts/.
export PYTHONDONTWRITEBYTECODE=1
NEXT="$TALOS_ROOT/scripts/pipeline-next.py"
TALOS="$TALOS_ROOT/scripts/talos.sh"
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
SHA="0123456789abcdef0123456789abcdef01234567"
DEFAULT_FLOW="stages=validator,planner,pm,designer,threat,developer,qa,docs,reviewer,security,adversarial
enabled=qa,docs,reviewer,security"

cfg() { printf '%s\n' "$1" > talos.pipeline.json; }
flow_out() { python3 -I "$NEXT" flow 2>&1; }

# The read-verb stub of the routing harness: pr-files answers STUB_FILES (one
# path per line, exit STUB_FILES_RC); list verbs supply one PR for collect.
# Each call is logged, so a test can show a skipped stage recorded nothing.
STUB="$SANDBOX/vcs-stub.sh"
export STUB_LOG="$SANDBOX/vcs.log"
cat > "$STUB" <<'TALOS_stubvcsQm7Vx2Kd9'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "${STUB_LOG:?}"
case "$1" in
  list-prs) printf '[{"number":7,"headRefOid":"%s","headRefName":"fix/issue-3","baseRefName":"main","isCrossRepository":false,"labels":%s}]\n' \
    '0123456789abcdef0123456789abcdef01234567' "$PR_LABELS" ;;
  list-issues|list-needs-owner) printf '[]\n' ;;
  pr-files) [ "${STUB_FILES_RC:-0}" = 0 ] || exit "${STUB_FILES_RC}"; printf '%s\n' "${STUB_FILES:-}" ;;
esac
exit 0
TALOS_stubvcsQm7Vx2Kd9
chmod +x "$STUB"

# next_stage <labels csv> <enabled csv> [draft] [ready-gate]: one PR-side
# routing answer through the real function, over the stub.
next_stage() {
  export STUB_FILES STUB_FILES_RC
  NEXT_PY="$NEXT" VCS_STUB="$STUB" L="${1:-}" E="${2:-}" DRAFT="${3:-false}" READY_GATE="${4:-}" python3 -I - <<'PY'
import importlib.util, os, sys
sys.dont_write_bytecode = True  # -I ignores PYTHONDONTWRITEBYTECODE: no __pycache__ in scripts/
spec = importlib.util.spec_from_file_location("pnext", os.environ["NEXT_PY"])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
m.opts = {"vcs": os.environ["VCS_STUB"], "pr-draft": os.environ.get("DRAFT") or "false", "merge-auto": "true"}
if os.environ.get("READY_GATE"):
    m.opts["ready-gate"] = os.environ["READY_GATE"]
if os.environ.get("FIX_ON_FIRST"):
    m.opts["fix-on-first-findings"] = "true"
m._start_read_phase()
labels = set(x for x in os.environ.get("L", "").split(",") if x)
enabled = set(x for x in os.environ.get("E", "").split(",") if x)
print(m.next_stage(7, labels, set(), enabled))
PY
}

# ── AC1: no declaration, today's order ──────────────────────────────────────
assert_eq "$DEFAULT_FLOW" "$(flow_out)" "a checkout without a config gets the table's approval roles"
cfg '{"vcs": {"provider": "github"}}'
assert_eq "$DEFAULT_FLOW" "$(flow_out)" "AC1 no pipeline.stages: the default flow is today's order"
assert_eq "qa" "$(next_stage '' 'qa,docs,reviewer,security,adversarial')" "AC1 no declaration: qa is routed first, as before"

# ── AC2: a declared order is honored, an omitted stage is never dispatched ──
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"]}}'
assert_eq $'stages=validator,pm,developer,docs,reviewer,qa\nenabled=docs,reviewer,qa' "$(flow_out)" "AC2 declared order also applies to approval roles"
assert_eq "docs" "$(next_stage '' 'qa,docs,reviewer')" "AC2 docs declared before reviewer is routed first"
# Positive control: the same labels under the default order answer qa, so the
# assertion above is not vacuous.
cfg '{"vcs": {"provider": "github"}}'
assert_eq "qa" "$(next_stage '' 'qa,docs,reviewer')" "AC2 control: the default order answers qa for the same labels"

cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "reviewer", "qa"]}}'
assert_eq "merge" \
  "$(next_stage 'qa:pass,review:approved,security:approved,adversarial:approved' 'qa,docs,reviewer,security,adversarial')" \
  "AC2 an omitted stage is not dispatched: docs missing its label routes on to the merge"
# ... and it is not required: required-roles never names it.
github_leg gh ',"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "adversarial", "qa"]}, "roles": {"adversarial": true}'
printf '%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"}}" '[]' > "$CURL_QUEUE"
: > "$CURL_LINK_QUEUE"
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=reviewer,adversarial" "AC2 an omitted stage is not required: security is not in roles="
github_leg gh ',"roles": {"adversarial": true}'
printf '%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"}}" '[]' > "$CURL_QUEUE"
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=reviewer,security,adversarial" "AC2 control: without the declaration security is required"

# ── AC3: a condition that does not match skips the stage, recording nothing ─
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"],
                   "stage_when": {"docs": ["diff_touches:docs/**"]}}}'
: > "$STUB_LOG"
assert_eq "reviewer" "$(STUB_FILES=src/app.ts next_stage '' 'qa,docs,reviewer')" \
  "AC3 diff_touches does not match: docs is skipped and reviewer is routed"
# The condition was read for docs, and the skipped stage left nothing behind: no
# write verb (an attempt marker, a label) was issued for it. The first assertion
# is the positive control: without the skip the read never happens.
assert_contains "$(cat "$STUB_LOG")" "pr-files 7" "AC3 the skipped stage's condition is read"
assert_not_contains "$(cat "$STUB_LOG")" "record-attempt" "AC3 a skipped stage records nothing (no attempt marker)"
assert_eq "docs" "$(STUB_FILES=docs/guide.md next_stage '' 'qa,docs,reviewer')" \
  "AC3 diff_touches matches: docs is routed"
assert_eq "docs" "$(STUB_FILES=src/app.ts STUB_FILES_RC=1 next_stage '' 'qa,docs,reviewer')" \
  "AC3 a failed pr-files read never skips the stage"
cfg '{"pipeline":{"stages":["docs","reviewer"],"stage_when":{"docs":["diff_touches:docs/**"],"reviewer":["diff_touches:src/**"]}}}'
: > "$STUB_LOG"
OUT="$(python3 -I -B - "$NEXT" "$STUB" <<'PY'
import importlib.util, os, sys
spec = importlib.util.spec_from_file_location("pnext", sys.argv[1])
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
m.opts = {"vcs": sys.argv[2]}
m._start_read_phase()
for path in ("docs/readme.md", "src/app.ts"):
    os.environ["STUB_FILES"] = path
    print(m.next_stage(7, set(), set(), {"docs", "reviewer"}))
PY
)"
assert_eq $'docs\nreviewer' "$OUT" "a new decision on the same PR sees its changed diff"
assert_eq '2' "$(grep -c '^pr-files 7$' "$STUB_LOG")" "the two conditions share one diff per decision"
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"],
                   "stage_when": {"reviewer": ["labels:needs-review"]}}}'
assert_eq "reviewer" "$(next_stage 'docs:done,needs-review' 'docs,reviewer')" \
  "AC3 control: with the label the condition matches and reviewer is routed"
assert_eq "docs" "$(next_stage '' 'docs,reviewer')" \
  "AC3 a labels condition that does not match skips reviewer"

# ── the draft window: qa stays the pre-CI gate, never a loop stage ──────────
# The qa move in the order in effect must not put qa back in the loop: a draft
# missing only qa:pass with pr.ready_gate off still waits to be ready.
DRAFT_LABELS='docs:done,review:approved,security:approved,adversarial:approved'
assert_eq "ready" "$(next_stage "$DRAFT_LABELS" 'qa,docs,reviewer,security,adversarial' true)" \
  "the draft window: a draft missing only qa:pass is ready, not routed to qa"
assert_eq "qa" "$(next_stage "$DRAFT_LABELS" 'qa,docs,reviewer,security,adversarial' true qa-local)" \
  "control: pr.ready_gate qa-local routes the same draft to qa"
# A qa condition applies to the pre-CI gate too: a qa the flow skips is not run.
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"],
                   "stage_when": {"qa": ["labels:needs-qa"]}}}'
assert_eq "ready" "$(next_stage "$DRAFT_LABELS" 'qa,docs,reviewer,security,adversarial' true qa-local)" \
  "AC3 a qa condition that does not match skips the qa pre-CI gate"
assert_eq "qa" "$(next_stage "needs-qa,$DRAFT_LABELS" 'qa,docs,reviewer,security,adversarial' true qa-local)" \
  "AC3 control: with the label the qa pre-CI gate routes to qa"
# ... and to the qa-last walk on a ready PR (roles.fix_on_first_findings).
assert_eq "merge" "$(FIX_ON_FIRST=1 next_stage "$DRAFT_LABELS" 'qa,docs,reviewer,security,adversarial')" \
  "AC3 a qa condition that does not match skips the qa-last walk"
assert_eq "qa" "$(FIX_ON_FIRST=1 next_stage "needs-qa,$DRAFT_LABELS" 'qa,docs,reviewer,security,adversarial')" \
  "AC3 control: with the label the qa-last walk routes to qa"

# ── a conditionally skipped stage is not required at the gate either ───────
# `next` routes past a skipped stage, so the approval verbs must not name it.
github_leg gh ',"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "adversarial", "qa"], "stage_when": {"reviewer": ["labels:needs-review"]}}, "roles": {"adversarial": true}'
printf '%s\n%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"}}" "{\"head\":{\"sha\":\"$SHA\"}}" '[]' > "$CURL_QUEUE"
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=adversarial" "a conditionally skipped stage is not required: reviewer is not in roles="
printf '%s\n%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"},\"labels\":[{\"name\":\"needs-review\"}]}" "{\"head\":{\"sha\":\"$SHA\"}}" '[]' > "$CURL_QUEUE"
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=reviewer,adversarial" "control: with the label the condition matches and reviewer is required"
github_leg gh ',"roles": {"adversarial": true}'

# ── flow --pr --vcs: its diff read has a read phase ─────────────────────────
# The gate and required-roles read `active=` from this mode. Without a read
# phase the diff read raises and the caller's fallback keeps the stage `next`
# skips, so the condition is never really evaluated.
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"],
                   "stage_when": {"docs": ["diff_touches:docs/**"]}}}'
flow_active() { STUB_FILES="$1" python3 -I "$NEXT" flow --vcs "$STUB" --pr 7 --labels '' 2>&1 | sed -n 's/^active=//p'; }
assert_eq "reviewer,qa" "$(flow_active src/app.ts)" "flow --pr: a diff_touches-skipped stage is not active"
assert_eq "docs,reviewer,qa" "$(flow_active docs/guide.md)" "flow --pr control: a matching diff keeps docs active"

cfg '{"pipeline":{"stages":["qa","docs","adversarial"],"stage_when":{"docs":["diff_touches:docs/**"],"adversarial":["labels:review"]}},"roles":{"qa":false,"docs":false,"adversarial":true}}'
: > "$STUB_LOG"
assert_eq "-" "$(flow_active docs/guide.md)" "known empty labels can leave no active approvals"
assert_eq "" "$(cat "$STUB_LOG")" "an off role never reads the diff"
assert_contains "$(python3 -I "$NEXT" flow --pr 7)" "active=adversarial" "unknown labels cannot skip a required review"
assert_contains "$(python3 -I "$NEXT" flow --pr 7 --labels review)" "active=adversarial" "an enabled opt-in role honors a matching condition"
cfg '{"pipeline":{"stages":["docs"],"stage_when":{"docs":["diff_touches:docs/**","labels:docs"]}}}'
assert_contains "$(python3 -I "$NEXT" flow --pr 7 --labels docs)" "active=docs" "without a diff source a matching labels predicate retains docs"
assert_eq "-" "$(flow_active docs/guide.md)" "a false label predicate skips even a matching diff"
assert_eq "" "$(cat "$STUB_LOG")" "a false label predicate avoids the diff read"
cfg '{"pipeline":{"stages":["reviewer"],"stage_when":{"reviewer":["labels:needs-review"]}},"roles":{"required_when":{"reviewer":["src/**"]}}}'
review_stage() {
  : > "$STUB_LOG"
  PR_LABELS="$1" python3 -I "$NEXT" collect --vcs "$STUB" --talos-labels pipeline:ready \
    --branch-prefixes fix --base-branch main --merge-auto true | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["prs"][0]["stage"])'
}
assert_eq merge "$(review_stage '[]')" "no applicable review needs a waiver"
assert_not_contains "$(cat "$STUB_LOG")" 'required-roles' "a label-excluded review needs no waiver read"
assert_eq reviewer "$(review_stage '["needs-review"]')" "a changed label makes review applicable on the same PR"
assert_contains "$(cat "$STUB_LOG")" 'required-roles 7' "an applicable review still checks for a waiver"
cfg '{"pipeline":{"stages":["developer","docs"]},"roles":{"docs":false}}'
assert_eq $'stages=developer,docs\nenabled=-' "$(flow_out)" "disabled and omitted roles leave an explicit empty set"
assert_eq "ready" "$(next_stage '' 'qa' true qa-local)" "omitted QA cannot return through the local draft gate"
assert_eq "merge" "$(FIX_ON_FIRST=1 next_stage '' 'qa')" "omitted QA cannot return through the QA-last walk"
: > "$STUB_LOG"
assert_eq "merge" "$(next_stage 'qa:pass,docs:done' '')" "old labels cannot reactivate omitted or disabled approvals"
assert_eq "" "$(cat "$STUB_LOG")" "inactive approvals require no marker reads"

# ── a labels condition is honoured on every provider ────────────────────────
# required-roles must skip the same stage `next` skips whatever the provider:
# an unreadable label read keeps every stage, a readable one applies the flow.
BIN="$SANDBOX/flowbin"; mkdir -p "$BIN"
cat > "$BIN/glab" <<'TALOS_glabstubK3n8Vq2'
#!/usr/bin/env bash
case "$*" in "mr view "*) printf '%s' "${GLAB_MR_JSON:-}"; exit 0 ;; esac
exit 1
TALOS_glabstubK3n8Vq2
cat > "$BIN/az" <<'TALOS_azstubP9w4Zx7'
#!/usr/bin/env bash
case "$*" in "rest --method get "*) printf '%s' "${AZ_LABELS_JSON:-}"; exit 0 ;; esac
exit 1
TALOS_azstubP9w4Zx7
chmod +x "$BIN/glab" "$BIN/az"
export PATH="$BIN:$PATH"
FLOW_WHEN='"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "adversarial", "qa"], "stage_when": {"reviewer": ["labels:needs-review"]}}'
cfg "{\"vcs\": {\"provider\": \"gitlab\", \"repo\": \"acme/widget\"}, $FLOW_WHEN, \"roles\": {\"adversarial\": true}}"
export GLAB_MR_JSON='{"labels":[]}'
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=adversarial" "gitlab: a labels-skipped stage is not required"
export GLAB_MR_JSON='{"labels":["needs-review"]}'
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=reviewer,adversarial" "gitlab control: with the label reviewer is required"
# bash 3.2: an empty array is unbound under set -u, so the label read must not
# depend on vcs.repo being set (it only adds glab's -R).
_origin="$(git remote get-url origin 2>/dev/null || true)"
git remote remove origin 2>/dev/null || true
export GH_FAIL_STDERR="no repo to detect"
cfg "{\"vcs\": {\"provider\": \"gitlab\"}, $FLOW_WHEN, \"roles\": {\"adversarial\": true}}"
export GLAB_MR_JSON='{"labels":[]}'
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=adversarial" "gitlab without vcs.repo: a labels-skipped stage is not required"
export GLAB_MR_JSON='{"labels":["needs-review"]}'
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=reviewer,adversarial" "gitlab without vcs.repo control: with the label reviewer is required"
unset GH_FAIL_STDERR
[ -n "$_origin" ] && git remote add origin "$_origin"
cfg "{\"vcs\": {\"provider\": \"azure\", \"repo\": \"acme/widget\", \"azure\": {\"org_url\": \"https://dev.azure.com/acme\", \"project\": \"proj\"}}, $FLOW_WHEN, \"roles\": {\"adversarial\": true}}"
export AZ_LABELS_JSON='{"value":[]}'
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=adversarial" "azure: a labels-skipped stage is not required"
export AZ_LABELS_JSON='{"value":[{"name":"needs-review"}]}'
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_contains "$OUT" "roles=reviewer,adversarial" "azure control: with the label reviewer is required"

# Exercise the actual issue-side walk, including read costs for skipped stages.
cat > "$SANDBOX/issue-vcs.sh" <<'TALOS_issueVcsXs8Rl9K'
printf '%s\n' "$*" >> "${STUB_LOG:?}"
case "$1" in
  view-issue)
    if [ "${3:-}" = --spec ]; then
      printf '{"comments":[{"body":"%s"}]}\n' "${SPEC:-auth}"
    else
      printf '{"labels":%s}\n' "$ISSUE_LABELS"
    fi ;;
  has-spec) if [ -n "${SLOW:-}" ]; then sleep 2; exit 1; fi ;;
  read-attempt) printf 'stage= count=0 total=0\n' ;;
  *) exit 2 ;;
esac
TALOS_issueVcsXs8Rl9K
printf 'exit 0\n' > "$SANDBOX/pipeline-criteria.sh"
issue_route() {  # <labels json> [target issue]
  : > "$STUB_LOG"
  OUT="$(ISSUE_LABELS="$1" python3 -I "$NEXT" issue-side "$SANDBOX/issues.json" \
    --vcs "$SANDBOX/issue-vcs.sh" --roles validator,planner,pm,designer --issue "${2:-}" \
    --pm-skip true --risk-areas auth)"
  RC=$?
}
printf '{"queued":[3],"prs":[]}\n' > "$SANDBOX/issues.json"
cfg '{"pipeline":{"stages":["pm","developer"],"stage_when":{"pm":["labels:epic"]}}}'
issue_route '["pipeline:confirmed"]' 3
assert_eq "action=dispatch stage=developer issue=3" "$OUT" "a condition that skips pm routes the developer"
assert_not_contains "$(cat "$STUB_LOG")" "has-spec" "a condition that skips pm avoids the spec check"
cfg '{"pipeline":{"stages":["pm","developer"]}}'
issue_route '["pipeline:confirmed"]' 3
assert_eq "action=dispatch stage=developer issue=3" "$OUT" "a usable spec skips pm"
assert_contains "$(cat "$STUB_LOG")" "has-spec 3" "control: pm checked for a spec"

cfg '{"pipeline":{"stage_when":{"validator":["labels:validate"]}}}'
issue_route '["pipeline:ready","epic"]'
assert_eq "action=dispatch stage=planner issue=3" "$OUT" "a skipped validator falls through to the planner"
assert_eq "view-issue 3" "$(cat "$STUB_LOG")" "planning an epic does not probe later spec stages"
issue_route '["pipeline:ready","epic","validate"]' 3
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "a matching validator still runs first"
issue_route '["pipeline:ready"]' 3
assert_eq "action=dispatch stage=designer issue=3" "$OUT" "a named ready issue falls through validator and PM skip"
printf '{"queued":[3,4],"prs":[{"issue":3,"n":19,"stage":"qa"}]}\n' > "$SANDBOX/issues.json"
issue_route '["pipeline:ready","epic"]'
assert_eq "action=dispatch stage=planner issue=4" "$OUT" "a ready issue with an open PR leaves the lane free"
printf '{"queued":[3],"prs":[]}\n' > "$SANDBOX/issues.json"
cfg '{"pipeline":{"stages":["threat","designer","developer"]}}'
issue_route '["pipeline:dev"]' 3
assert_eq "action=dispatch stage=threat issue=3" "$OUT" "a declared threat pass precedes design"
SPEC='## Threat model\n## Design' issue_route '["pipeline:dev"]' 3
assert_eq "action=dispatch stage=developer issue=3" "$OUT" "completed spec stages fall through"
assert_eq "1" "$(grep -c 'view-issue 3 --spec' "$STUB_LOG")" "designer and threat share the spec read"
cfg '{"pipeline":{"stages":["designer","pm"]}}'
issue_route '["pipeline:confirmed"]' 3
assert_eq "action=dispatch stage=designer issue=3" "$OUT" "designer can run independently of developer"
assert_not_contains "$(cat "$STUB_LOG")" "has-spec" "later PM checks are lazy"
cfg '{"pipeline":{"stages":["developer","pm","designer","threat"]}}'
issue_route '["pipeline:confirmed"]' 3
assert_eq "action=dispatch stage=developer issue=3" "$OUT" "developer follows its declared position"
assert_eq "view-issue 3" "$(cat "$STUB_LOG")" "a developer-first flow reads no later spec"
cfg '{"pipeline":{"stages":["pm","developer"]}}'
TALOS_STATUS_READ_DEADLINE=1 SLOW=1 issue_route '["pipeline:confirmed"]' 3
assert_eq "1:stop reason=state-unavailable" "$RC:$OUT" "a timed-out has-spec never reads as no spec"

cfg '{"pipeline":{"stages":["pm","developer"],"stage_when":{"pm":["labels:spec"]}}}'
python3 -I "$NEXT" flow --stage pm <<< '{"labels":["spec"]}'
assert_eq 0 "$?" "the issue stage probe accepts provider string labels"
python3 -I "$NEXT" flow --stage pm <<< '{"labels":[]}'
assert_eq 3 "$?" "the issue stage probe skips only a known label mismatch"
cfg '{"roles":{"pm":false}}'
python3 -I "$NEXT" flow --stage pm <<< '{"labels":[]}'
assert_eq 3 "$?" "an issue stage probe honors the PM toggle"
ISSUE_LABELS='["pipeline:confirmed"]' python3 -I "$NEXT" issue-side "$SANDBOX/issues.json" \
  --issue 3 --vcs "$SANDBOX/issue-vcs.sh" > "$SANDBOX/issue.out"
assert_eq "action=dispatch stage=developer issue=3" "$(cat "$SANDBOX/issue.out")" "issue routing honors the same PM toggle"
# For an epic with no existing spec, the first enabled role owns the next step.
for mask in {0..15}; do
  switches="" expected=developer bit=1
  for role in validator planner pm designer; do
    enabled=false
    if ((mask & bit)); then
      enabled=true
      [ "$expected" != developer ] || expected="$role"
    fi
    switches="${switches:+$switches,}\"$role\":$enabled"
    bit=$((bit * 2))
  done
  cfg "{\"roles\":{$switches}}"
  ISSUE_LABELS='["pipeline:ready","epic"]' python3 -I "$NEXT" issue-side "$SANDBOX/issues.json" \
    --issue 3 --vcs "$SANDBOX/issue-vcs.sh" --pm-skip false > "$SANDBOX/issue.out"
  assert_eq "action=dispatch stage=$expected issue=3" "$(cat "$SANDBOX/issue.out")" "ready epic: $switches"
done

# ── AC4: an invalid declaration stops with one reason line ─────────────────
bad() {  # <json> <expected flow-invalid line>
  cfg "$1"
  assert_eq "$2" "$(flow_out)" "AC4 $2"
}
bad '{"pipeline":{"stages":"qa"}}' "flow-invalid reason=unknown-stage stage=-"
bad '{"pipeline":{"stages":["qa","","docs"]}}' "flow-invalid reason=unknown-stage stage=-"
bad '{"pipeline":{"stages":["qa\nsecurity"]}}' "flow-invalid reason=unknown-stage stage=-"
bad '{"pipeline":{"stage_when":{"qa":"labels:x"}}}' "flow-invalid reason=bad-condition stage=qa"
bad '{"roles":{"qa":"unknown"}}' "flow-invalid reason=bad-condition stage=qa"
bad '{"pipeline":' "flow-invalid reason=bad-condition stage=-"
bad '{"pipeline": {"stages": ["validator", "merge"]}}' "flow-invalid reason=not-a-stage stage=merge"
bad '{"pipeline": {"stages": ["validator", "nope"]}}' "flow-invalid reason=unknown-stage stage=nope"
bad '{"pipeline": {"stages": ["validator", "qa", "qa"]}}' "flow-invalid reason=cycle stage=qa"
bad '{"pipeline": {"stage_when": {"pm": ["diff_touches:src/**"]}}}' "flow-invalid reason=bad-condition stage=pm"
bad '{"pipeline": {"stage_when": {"docs": ["nokind:x"]}}}' "flow-invalid reason=bad-condition stage=docs"
bad '{"pipeline": {"stages": ["validator", "qa"], "stage_when": {"docs": ["labels:x"]}}}' \
  "flow-invalid reason=unknown-stage stage=docs"
cfg '{"pipeline": {"stages": ["validator", "qw"]}}'
OUT="$(bash "$TALOS" next --issue 5 2>&1)"; RC=$?
assert_eq "stop reason=config-invalid detail=unknown-stage:qw" "$OUT" "AC4 next stops before any dispatch, one reason line"
assert_eq "1" "$RC" "AC4 the stop exits 1"

# ── AC5: env prints the effective flow and its conditions ──────────────────
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"],
                   "stage_when": {"docs": ["diff_touches:docs/**"], "reviewer": ["labels:x", "labels:y"]}}}'
ENV_OUT="$(bash "$TALOS" env 2>/dev/null)"
assert_contains "$ENV_OUT" "STAGES=validator,pm,developer,docs,reviewer,qa" "AC5 env prints STAGES"
assert_contains "$ENV_OUT" "STAGE_WHEN=docs=diff_touches:docs/**,reviewer=labels:x+labels:y" "AC5 env prints STAGE_WHEN"
cfg '{"vcs": {"provider": "github"}}'
ENV_OUT="$(bash "$TALOS" env 2>/dev/null)"
assert_contains "$ENV_OUT" "STAGE_WHEN=-" "AC5 env prints STAGE_WHEN=- without conditions"

# ── #1367: an invalid declaration stops every in-process consumer ──────────
# The `flow` mode already reports it (AC4 above); collect, pr-side and
# issue-side must stop on the same line instead of routing on the default flow.
cat > "$SANDBOX/state.json" <<'TALOS_state1367Vq7mK2p'
{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [],
 "inflight": [], "owners": [], "capped": []}
TALOS_state1367Vq7mK2p
cat > "$SANDBOX/pr-state.json" <<'TALOS_prstate1367Wn4xR8c'
{"prs": [{"n": 7, "issue": 3, "stage": "qa"}], "pr_total": 1, "ignored": 0, "blocked": [],
 "queued": [], "held": [], "inflight": [], "owners": [], "capped": []}
TALOS_prstate1367Wn4xR8c
in_process() {  # <mode> <state> <roles>: one in-process mode into OUT, ERR and RC
  OUT="$(python3 -I "$NEXT" "$1" "$2" --vcs "$STUB" --roles "$3" 2>"$SANDBOX/err")"
  RC=$?
  ERR="$(cat "$SANDBOX/err")"
}
cfg '{}'
in_process issue-side "$SANDBOX/state.json" pm,pm
assert_eq "1:flow-invalid reason=cycle stage=pm:" "$RC:$ERR:$OUT" "duplicate input roles cannot dispatch"
OUT="$(python3 -I "$NEXT" collect --vcs "$STUB" --roles unrecognized 2>"$SANDBOX/err")"; RC=$?
ERR="$(cat "$SANDBOX/err")"
assert_eq "1:flow-invalid reason=unknown-stage stage=unrecognized:" "$RC:$ERR:$OUT" "unknown input roles cannot read provider state"
cfg '{"roles":{"qa":false}}'
in_process pr-side "$SANDBOX/pr-state.json" qa
assert_eq "1:stop reason=state-unavailable" "$RC:$OUT" "a saved PR stage cannot dispatch after its role is turned off"
in_process next "$SANDBOX/pr-state.json" validator
assert_eq "1:stop reason=state-unavailable" "$RC:$OUT" "a combined walk rejects the stale role before falling through to issues"
cfg '{"pipeline":{"stages":["reviewer"]}}'
in_process pr-side "$SANDBOX/pr-state.json" qa
assert_eq "1:stop reason=state-unavailable" "$RC:$OUT" "a saved PR stage cannot dispatch after its omission"

cfg '{"pipeline": {"stages": ["validator", "merge"]}}'
in_process issue-side "$SANDBOX/state.json" pm,developer
assert_eq "1" "$RC" "AC1 issue-side exits 1 on an invalid declaration"
assert_eq "flow-invalid reason=not-a-stage stage=merge" "$ERR" "AC1 issue-side reports the flow-invalid line"
assert_not_contains "$OUT" "action=" "AC1 issue-side prints no action line"
# Positive control: the same command under a valid declaration does print one.
cfg '{"vcs": {"provider": "github"}}'
in_process issue-side "$SANDBOX/state.json" pm,developer
assert_eq "0" "$RC" "AC1 control: a valid declaration exits 0"
assert_eq "action=wait reason=none" "$OUT" "AC1 control: issue-side prints its action line"
cfg '{"pipeline": {"stage_when": {"pm": ["diff_touches:src/**"]}}}'
in_process pr-side "$SANDBOX/pr-state.json" qa
assert_eq "1" "$RC" "AC2 pr-side exits 1 on an invalid declaration"
assert_eq "flow-invalid reason=bad-condition stage=pm" "$ERR" "AC2 pr-side reports the flow-invalid line"
assert_not_contains "$OUT" "stage=" "AC2 pr-side prints no stage line"
# Positive control: the same PR under a valid declaration routes to its stage.
cfg '{"vcs": {"provider": "github"}}'
in_process pr-side "$SANDBOX/pr-state.json" qa
assert_eq "0" "$RC" "AC2 control: a valid declaration exits 0"
assert_eq "action=dispatch stage=qa pr=7 issue=3" "$OUT" "AC2 control: pr-side prints its stage line"
# AC3 is (same): the `flow` mode's answer and a valid declaration's order in
# every mode are unchanged.
cfg '{"pipeline": {"stages": ["validator", "merge"]}}'
assert_eq "flow-invalid reason=not-a-stage stage=merge" "$(flow_out)" "AC3 the flow mode reports the same declaration"
cfg '{"pipeline": {"stage_when": {"pm": ["diff_touches:src/**"]}}}'
assert_eq "flow-invalid reason=bad-condition stage=pm" "$(flow_out)" "AC3 the flow mode reports the same bad condition"
cfg '{"pipeline": {"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"]}}'
assert_eq $'stages=validator,pm,developer,docs,reviewer,qa\nenabled=docs,reviewer,qa' "$(flow_out)" "AC3 the flow mode still resolves a valid declaration"
in_process issue-side "$SANDBOX/state.json" pm,developer
assert_eq "0" "$RC" "AC3 issue-side still runs a valid declaration"
in_process pr-side "$SANDBOX/pr-state.json" qa
assert_eq "0" "$RC" "AC3 pr-side still runs a valid declaration"

finish
