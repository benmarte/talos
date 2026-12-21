#!/usr/bin/env bash
# test-design-approval.sh -- design.approval (#1660), the default: with `none` or
# unset there is no gate, so a designed spec goes straight to the developer.
#   AC1  unset or none: no gate    (the label flow of `owner` is tests/test-design-label.sh)
# The real talos.sh and pipeline-vcs.sh run against the gh stub's comment store.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
export STUB_CURRENT_USER=x
export STUB_ISSUE_TITLE="Login hardening"
export STUB_ISSUE_BODY="Plain body."
export STUB_COMMENT_STORE="$SANDBOX/comments.json"
export STUB_ISSUE_LABELS_JSON='[{"name": "pipeline:dev"}]'
ERR="$SANDBOX/stderr"

GS="$SANDBOX/scripts"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates" "$SANDBOX/agents"
cp "$TALOS_ROOT"/scripts/* "$GS/" 2>/dev/null
cp -R "$TALOS_ROOT"/templates/. "$SANDBOX/templates/"
cp "$TALOS_ROOT"/agents/*.md "$SANDBOX/agents/"
TN="$GS/talos.sh"
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusQw7Lp3nXke'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
exit 0
TALOS_stubstatusQw7Lp3nXke
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [], "owners": [], "capped": []}' > "$STUB_DIR/collect.json"

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
# cfg <design.approval: none|-> : the designer on, validator and PM on
cfg() {
  local _a=""
  [ "$1" = "-" ] || _a=", \"design\": {\"approval\": \"$1\"}"
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "comments": {"enabled": false}, "issues": {"max_parallel": 4}, "roles": {"validator": true, "planner": false, "pm": true, "pm_skip_when_spec_present": false, "designer": true}, "pipeline": {}%s}' \
    "$_a" > "$PIPELINE_CONFIG"
}
SPEC="**PM spec:** login

**Acceptance criteria:**
- [ ] AC1 a login with a bad MFA code is refused (test)

**Tests:** \`tests/test-login.sh\`"
python3 -I -c '
import json, sys
json.dump([dict(id=1, user=dict(login="x"), created_at="2026-01-01T00:00:00Z", body=sys.argv[2] + "\n\n## Design\nkind: flow\n")], open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE" "$SPEC"

# ── AC1: no gate by default ──────────────────────────────────────────────────
for v in - none; do
  cfg "$v"
  reset_leases; : > "$GH_LOG"
  OUT="$(bash "$TN" next --issue 22 2>"$ERR")"; RC=$?
  assert_eq_ctx "0:action=dispatch stage=developer issue=22" "$RC:$OUT" "AC1 with design.approval ${v/-/unset} a designed spec goes to the developer" "$(cat "$ERR")"
  assert_eq "0" "$(grep -c 'pipeline:needs-owner\|design:review' "$GH_LOG" || true)" "AC1 with design.approval ${v/-/unset} no owner label is added"
done

finish
