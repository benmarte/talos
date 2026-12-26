#!/usr/bin/env bash
# tests/test-adversarial-stage.sh -- optional adversarial pre-merge stage (#237).
#
# (a) Contract/known-keys/bootstrap parity: adversarial rides the same
#     generic machinery every other role/label already uses (TALOS_ROLES,
#     TALOS_APPROVAL_ROLES/LABELS, _KNOWN_CONFIG_KEYS_JSON,
#     bootstrap-labels.sh's generic array iteration). test-contract.sh,
#     test-config-known-keys-guard.sh and test-status-labels.sh exercise that
#     machinery end-to-end as their own files; they are not nested here.
# (b) e2e stub, tests/test-e2e-pipeline.sh style: disabled (absent) -> zero
#     adversarial dispatches, merge gate never looks at the label; enabled +
#     agents.roles.adversarial.runner: custom with a stub runner_cmd ->
#     exactly one dispatch through pipeline-agent.sh adversarial, after
#     security, and the prompt the stub receives carries the profile's
#     embedded checklist + the #237 skill list; post-approval applies
#     adversarial:approved; check-approval-sha validates it like the other
#     roles, including staleness on a scripts/ change.
set -u
. "$(dirname "$0")/helpers.sh"

make_sandbox
use_stubs
install_talos

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
AGENT="$HOME/.talos/scripts/pipeline-agent.sh"
CFG="$TALOS_ROOT/scripts/pipeline-config.sh"

git config user.email "test@talos.invalid"
git config user.name "talos-test"

# ═══════════════════════════════════════════════════════════════════════════
# (b) dispatch decision: roles.adversarial gates Step 3e Phase 3
# ═══════════════════════════════════════════════════════════════════════════
DISPATCH_LOG="$SANDBOX/dispatch.log"

# Mirrors skills/pipeline/SKILL.md Step 3e Phase 2/3: security always
# dispatches, then adversarial dispatches only when roles.adversarial =
# true (default false) -- same simulate_* pattern
# tests/test-e2e-pipeline.sh already uses for the parts of the orchestrator
# playbook that are prose, not executable code.
ADV_PROMPT=""
simulate_phase2_and_3() {
  echo "dispatch:security" >> "$DISPATCH_LOG"
  local enabled
  enabled="$(bash "$CFG" roles.adversarial false)"
  if [ "$enabled" = "true" ]; then
    echo "dispatch:adversarial" >> "$DISPATCH_LOG"
    ADV_PROMPT="$(bash "$AGENT" adversarial - <<'PROMPT'
You are the Adversarial Reviewer. Independently review PR #9 for issue #7.
PROMPT
)"
  fi
}

# ── Disabled (absent): zero adversarial dispatches ──────────────────────────
: > "$DISPATCH_LOG"
simulate_phase2_and_3
assert_eq "1" "$(grep -c '^dispatch:security$' "$DISPATCH_LOG")" \
  "roles.adversarial absent: security still dispatches"
assert_eq "0" "$(grep -c '^dispatch:adversarial$' "$DISPATCH_LOG")" \
  "roles.adversarial absent: zero adversarial dispatches"

# Merge gate ignores the label when disabled: check-approval-sha exits 0
# with only the always-on qa:pass label present -- adversarial:approved is
# never in the labels set, so it is simply never evaluated.
_deadbeef_sha="deadbeef00000000000000000000000000000000"
out="$(STUB_PR_HEAD_SHA="$_deadbeef_sha" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="[{\"body\":\"<!-- talos:approval sha=${_deadbeef_sha} role=qa -->\"}]" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "roles.adversarial absent: merge gate ignores adversarial:approved entirely"
assert_not_contains "$out" "adversarial" \
  "roles.adversarial absent: check-approval-sha output never mentions adversarial"

# ── Enabled + custom runner: exactly one dispatch, after security ──────────
cat > talos.pipeline.json <<'EOF'
{"roles": {"adversarial": true},
 "agents": {"roles": {"adversarial": {"runner": "custom", "runner_cmd": "cat"}}}}
EOF
: > "$DISPATCH_LOG"
simulate_phase2_and_3
assert_eq "1" "$(grep -c '^dispatch:adversarial$' "$DISPATCH_LOG")" \
  "roles.adversarial=true: adversarial dispatched exactly once"
assert_eq "dispatch:security
dispatch:adversarial" "$(cat "$DISPATCH_LOG")" \
  "roles.adversarial=true: adversarial dispatched after security"

# The stub runner_cmd receives the profile body + task prompt combined
# (pipeline-agent.sh's own contract) -- assert the profile's embedded
# checklist and skill list actually reached it, not just that a dispatch
# happened. Flattened (newline-collapsed) first, since markdown wrapping puts
# some phrases across a line break.
ADV_PROMPT_FLAT="$(printf '%s' "$ADV_PROMPT" | tr '\n' ' ' | tr -s ' ')"
while IFS='|' read -r what text; do
  assert_contains "$ADV_PROMPT_FLAT" "$text" "adversarial dispatch prompt: $what"
done <<'EOF'
every test is judged with the change reverted in mind|For every new or changed test, state what would make it pass vacuously
a test that survives the revert is flagged|Flag it if it would still pass with the code change reverted
patterns get inputs that should match|3 inputs that should match (or be allowed/blocked) and 3 that should not
those inputs are checked against the code|check all 6 against the actual code, not the PR body
every added line is scanned for secret shapes|Scan every added line for secret shapes (API keys, tokens, private key headers, connection strings with embedded credentials)
plaintext credential handling is checked|logs, echoes or persists a secret in plaintext
PR body claims are checked|Check every claim the PR body makes
nothing is cleared on another role's word|clear nothing on its word
an embedded change is not fetched again|is the whole diff and the spec: refetch neither
a re-review rechecks its own findings|you recheck each previous finding
EOF
assert_not_contains "$ADV_PROMPT_FLAT" "have already passed" \
  "adversarial dispatch prompt: no claim that review and security passed"
assert_contains "$ADV_PROMPT_FLAT" "load \`code-review-and-quality\` (agent-skills)" \
  "adversarial dispatch prompt carries its one required skill (#548)"
assert_contains "$ADV_PROMPT_FLAT" "Independently review PR #9 for issue #7." \
  "adversarial dispatch prompt carries the task prompt appended after the profile"

# ═══════════════════════════════════════════════════════════════════════════
# post-approval applies adversarial:approved; check-approval-sha validates it
# ═══════════════════════════════════════════════════════════════════════════
_adv_sha="cafebabe00000000000000000000000000000001"

: > "$GH_LOG"
# post-approval verifies its own stamp (#549): it reads back the PR with the label
# applied and the posted marker, kept by the stub's comment store.
printf '[]' > "$SANDBOX/adv-comments.json"
out="$(STUB_CURRENT_USER=bot STUB_COMMENT_STORE="$SANDBOX/adv-comments.json" STUB_PR_LABELS_JSON='[{"name":"adversarial:approved"}]' \
  STUB_PR_HEAD_SHA="$_adv_sha" bash "$VCS" post-approval 9 adversarial 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "post-approval 9 adversarial: exits 0"
assert_contains "$(cat "$GH_LOG")" "issues/9/labels payload={\"labels\": [\"adversarial:approved\"]}" \
  "post-approval 9 adversarial: applies the adversarial:approved label"
assert_contains "$(cat "$GH_LOG")" "sha=${_adv_sha} role=adversarial" \
  "post-approval 9 adversarial: marker carries role=adversarial"

# Once applied, check-approval-sha treats adversarial:approved like every
# other role's label -- current SHA passes.
_c_adv="[{\"body\":\"<!-- talos:approval sha=${_adv_sha} role=adversarial -->\"}]"
out="$(STUB_PR_HEAD_SHA="$_adv_sha" \
       STUB_PR_LABELS_JSON='[{"name":"adversarial:approved"}]' \
       STUB_PR_COMMENTS_JSON="$_c_adv" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "adversarial:approved at current head: check-approval-sha exits 0"
assert_contains "$out" "all approval labels are current" \
  "adversarial:approved at current head: reports current"

# Invalid role list now names adversarial too (post-approval's role guard is
# derived from the contract, same as every other role).
out_bad="$(STUB_PR_HEAD_SHA="$_adv_sha" bash "$VCS" post-approval 9 badrole 2>&1)"
assert_contains "$out_bad" "adversarial" \
  "post-approval invalid-role message names adversarial as a valid role"

# ── Staleness: a scripts/ change since the adversarial approval SHA blocks
#    the merge (hard-coded non-waivable prefix), exactly like qa/reviewer/
#    security/docs. ────────────────────────────────────────────────────────
printf 'initial\n' > feature.txt
git add feature.txt
git commit -q -m "initial"
BASE_SHA="$(git rev-parse HEAD)"
mkdir -p scripts
printf '#!/bin/bash\n# stub\n' > scripts/fake.sh
git add scripts/fake.sh
git commit -q -m "scripts: add fake helper"
HEAD_SHA="$(git rev-parse HEAD)"

_c_stale="[{\"body\":\"<!-- talos:approval sha=${BASE_SHA} role=adversarial -->\"}]"
out="$(STUB_PR_HEAD_SHA="$HEAD_SHA" \
       STUB_PR_LABELS_JSON='[{"name":"adversarial:approved"}]' \
       STUB_PR_COMMENTS_JSON="$_c_stale" \
       bash "$VCS" check-approval-sha 9 --stale-list 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "adversarial:approved stale after scripts/ change: exits 1"
assert_contains "$out" "STALE adversarial:approved" \
  "adversarial:approved stale after scripts/ change: names the stale label"
assert_contains "$out" "stale role=adversarial label=adversarial:approved" \
  "adversarial:approved stale after scripts/ change: --stale-list greppable line"

finish
