#!/usr/bin/env bash
# test-design-approval.sh -- design.approval (#1660): with `owner`, `next` stops
# for the owner's approval of a design before the threat stage or the developer.
#   AC1  unset: no gate    AC2  owner: the question and the stop
#   AC3  `approved` reply  AC4  any other reply: the designer runs again
#   AC5  an untrusted reply is ignored    AC6  max_fix_attempts rounds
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

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
# cfg <design.approval: none|owner|-> [<limits.max_fix_attempts>]
cfg() {
  local _a="" _l="${2:-3}"
  [ "$1" = "-" ] || _a=", \"design\": {\"approval\": \"$1\"}"
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "comments": {"enabled": false}, "issues": {"max_parallel": 4}, "limits": {"max_fix_attempts": %s}, "roles": {"validator": true, "planner": false, "pm": true, "pm_skip_when_spec_present": false, "designer": true}, "pipeline": {}%s}' \
    "$_l" "$_a" > "$PIPELINE_CONFIG"
}
# state <owners JSON>: the collect answer the stub serves (no PR, no hold)
state() {
  printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [], "owners": %s, "capped": []}' "$1" > "$STUB_DIR/collect.json"
}
ASKED='[{"n": 22, "status": "unanswered", "question": "Design approval needed for #22."}]'
state '[]'
export STUB_ISSUE_LABELS_JSON='[{"name": "pipeline:dev"}]'
LABELED='[{"name": "pipeline:dev"}, {"name": "pipeline:needs-owner"}]'

SPEC="**PM spec:** login

**Acceptance criteria:**
- [ ] AC1 a login with a bad MFA code is refused (test)

**Tests:** \`tests/test-login.sh\`"
design() { printf '%s\n\n## Design\nkind: flow\n\n```mermaid\nflowchart LR\n  login --> %s\n```\n' "$SPEC" "$1"; }

# thread LOGIN BODY ...: the issue's comments, oldest first
thread() {
  python3 -I -c '
import json, sys
a = sys.argv[2:]
json.dump([dict(id=i + 1, user=dict(login=a[2 * i]), created_at="2026-01-%02dT00:00:00Z" % (i + 1), body=a[2 * i + 1])
           for i in range(len(a) // 2)], open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE" "$@"
}
add() { # add LOGIN BODY: one more comment at the end
  python3 -I -c '
import json, sys
items = json.load(open(sys.argv[1]))
items.append(dict(id=len(items) + 100, user=dict(login=sys.argv[2]), created_at="2026-02-%02dT00:00:00Z" % (len(items) + 1), body=sys.argv[3]))
json.dump(items, open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE" "$@"
}
comment_count() { python3 -I -c 'import json, sys; print(len(json.load(open(sys.argv[1]))))' "$STUB_COMMENT_STORE"; }
last_comment() { python3 -I -c 'import json, sys; sys.stdout.write(json.load(open(sys.argv[1]))[-1]["body"])' "$STUB_COMMENT_STORE"; }
nx() { reset_leases; : > "$GH_LOG"; OUT="$(bash "$TN" next --issue 22 2>"$ERR")"; RC=$?; }
expect() { nx; assert_eq_ctx "$1" "$RC:$OUT" "$2" "$(cat "$ERR")"; }
marked() { grep -c 'issues/22/labels payload={"labels":\["pipeline:needs-owner"\]}' "$GH_LOG" || true; }
cleared() { grep -c -- '-X DELETE .*issues/22/labels/pipeline%3Aneeds-owner' "$GH_LOG" || true; }
DEVELOPER="0:action=dispatch stage=developer issue=22"
DESIGNER="0:action=dispatch stage=designer issue=22"
STOP="0:stop verdict=ask-owner reason=design-approval issue=22"

# ── AC1: no gate by default ──────────────────────────────────────────────────
thread x "$(design a)"
for v in - none; do
  cfg "$v"
  expect "$DEVELOPER" "AC1 with design.approval ${v/-/unset} a designed spec goes to the developer"
  assert_eq "0" "$(marked)" "AC1 with design.approval ${v/-/unset} no needs-owner label is added"
done

# ── AC2: owner, the question and the stop ────────────────────────────────────
cfg owner
expect "$STOP" "AC2 a designed spec stops for the owner"
assert_eq_ctx "1" "$(marked)" "AC2 the issue gets pipeline:needs-owner" "$(cat "$GH_LOG")"
assert_eq "2" "$(comment_count)" "AC2 one question is posted"
assert_contains "$(last_comment)" "Design approval needed" "AC2 the comment is the design question"
assert_contains "$(last_comment)" "approved" "AC2 it says to reply approved"
assert_contains "$(last_comment)" "<!-- talos:needs-owner -->" "AC2 it is an owner question"
export STUB_ISSUE_LABELS_JSON="$LABELED"
state "$ASKED"
expect "$STOP" "AC2 while the question is open next stops again"
assert_eq "2:0" "$(comment_count):$(marked)" "AC2 an open question is not asked twice"

# ── AC3: approved ────────────────────────────────────────────────────────────
add x "Approved, go ahead"
expect "$DEVELOPER" "AC3 a trusted Approved reply dispatches the developer"
assert_eq "1" "$(cleared)" "AC3 pipeline:needs-owner is removed"
add x "no wait"
add x "APPROVED"
expect "$DEVELOPER" "AC3 the newest reply decides, case-insensitively"

# ── AC4: any other reply is change feedback ──────────────────────────────────
add x "make the button blue"
expect "$DESIGNER" "AC4 a trusted change reply dispatches the designer"
assert_eq "1" "$(cleared)" "AC4 pipeline:needs-owner is removed"
OUT="$(bash "$TN" prompt designer --issue 22 2>"$ERR")"; RC=$?
PF="$(printf '%s\n' "$OUT" | sed -n 's/^prompt_file=//p')"
if [ "$RC" -eq 0 ] && [ -n "$PF" ] && [ -f "$PF" ]; then
  assert_contains "$(cat "$PF")" "make the button blue" "AC4 the designer prompt carries the reply"
  rm -f "${PF:?}"
else
  fail "AC4 prompt designer renders" "rc=$RC $OUT $(cat "$ERR")"
fi
cfg none
OUT="$(bash "$TN" prompt designer --issue 22 2>"$ERR")"; PF="$(printf '%s\n' "$OUT" | sed -n 's/^prompt_file=//p')"
assert_not_contains "$(cat "$PF")" "make the button blue" "AC4 with design.approval none the prompt carries no reply"
rm -f "${PF:?}"
cfg owner
add x "$(design b)"
expect "$STOP" "AC4 the new design asks the owner again"
assert_eq_ctx "1" "$(marked)" "AC4 and marks the issue again" "$(cat "$GH_LOG")"

# ── AC5: only trusted authors answer ─────────────────────────────────────────
thread x "$(design a)"
export STUB_ISSUE_LABELS_JSON='[{"name": "pipeline:dev"}]'
state '[]'
nx
add mallory "approved"
state "$ASKED"
expect "$STOP" "AC5 an approved reply from an untrusted author leaves the stop in place"
assert_eq "0" "$(cleared)" "AC5 the label stays"

# ── AC6: the rounds end ──────────────────────────────────────────────────────
cfg owner 2
thread x "$(design a)"
state '[]'
nx
add x "no"
add x "$(design b)"
nx
add x "still no"
expect "1:stop reason=design-unapproved issue=22" "AC6 after max_fix_attempts unapproved rounds next stops, exit 1"
cfg owner 3
expect "$DESIGNER" "AC6 below the ceiling the designer runs again"

# ── the approval is of the design, and of nobody unattributed ───────────────
cfg owner 2
thread x "$(design a)"
state '[]'
nx
add x "approved"
add x "$(design a)"$'\n\n## Threat model\nnone'
expect "$DEVELOPER" "AC3 a later spec that keeps the approved design does not ask again"
assert_eq "4" "$(comment_count)" "AC3 and posts no second question"
add x "$(design b)"
nx
add x "> approved"
expect "$DESIGNER" "AC4 a quoted approved is change feedback, and an approved round is no unapproved one"
cfg owner
# The author check on, no markers.trusted_authors and no identity that resolves:
# no reply can be attributed, so none approves.
# GitLab's `api user` answering an empty username is that case.
printf '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}, "comments": {"enabled": false}, "markers": {"verify_authors": true}, "roles": {"designer": true}, "design": {"approval": "owner"}}' > "$SANDBOX/noauth.json"
export STUB_GITLAB_ISSUE_NOTES='[]'
OUT="$(PIPELINE_CONFIG="$SANDBOX/noauth.json" STUB_CURRENT_USER="" bash "$GS/pipeline-vcs.sh" design-approval 22 2>&1)"; RC=$?
assert_eq_ctx "1" "$RC" "AC5 with no trust set and no identity design-approval exits 1" "$OUT"
assert_contains "$OUT" "no design is approved" "AC5 and says no reply can be trusted"
OUT="$(PIPELINE_CONFIG="$SANDBOX/noauth.json" bash "$GS/pipeline-vcs.sh" design-approval 22 2>&1)"; RC=$?
assert_eq_ctx "0" "$RC" "AC5 with a resolved identity the same read answers" "$OUT"

# ── the label is the design's: another owner question is not answered by it ──
thread x "$(design a)"
export STUB_ISSUE_LABELS_JSON='[{"name": "pipeline:dev"}]'
state '[]'
nx
add x "approved"
add x $'Should the old tokens be revoked too?\n\n<!-- talos:needs-owner -->'
export STUB_ISSUE_LABELS_JSON="$LABELED"
expect "$STOP" "AC3 an approved design with a newer open owner question is not released"
assert_eq "0" "$(cleared)" "AC3 the label of that question stays"
add x "make the button blue"
expect "$STOP" "AC4 a reply to the other question is not feedback on the design"
assert_eq "0" "$(cleared)" "AC4 and the label stays"

# ── a ready issue is not held while its design is asked about ───────────────
thread x "$(design a)"
cfg owner
sed -i.bak 's/"validator": true/"validator": false/; s/"pm": true/"pm": false/' "$PIPELINE_CONFIG"
READY='[{"name": "pipeline:ready"}]'
export STUB_ISSUE_LABELS_JSON="$READY"
printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [22], "held": [], "owners": [], "capped": []}' > "$STUB_DIR/collect.json"
nx
export STUB_ISSUE_LABELS_JSON='[{"name": "pipeline:ready"}, {"name": "pipeline:needs-owner"}]'
held_state() { printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [22], "held": [22], "owners": [{"n": 22, "status": "%s", "question": "Design approval needed for #22."}], "capped": []}' "$1" > "$STUB_DIR/collect.json"; }
held_state unanswered
expect "$STOP" "AC2 a ready issue whose design is asked about stops for the design"
OUT="$(bash "$TN" next 2>"$ERR")"; RC=$?
assert_not_contains "$OUT" "action=ask-owner" "AC2 the untargeted next does not ask the generic owner question"
add x "approved"
held_state answered
expect "$DEVELOPER" "AC3 the approved design of a ready issue dispatches the developer"
assert_eq "1" "$(cleared)" "AC3 and pipeline:needs-owner comes off"
state '[]'
cfg Owner
expect "1:stop reason=config-invalid detail=invalid-value:design.approval" "AC2 a design.approval value it cannot read stops"

# ── a provider whose needs-owner listing names no issue (GitLab, Azure DevOps) ──
CV="$SANDBOX/cv"; mkdir -p "$CV"
cat > "$CV/pipeline-vcs.sh" <<'TALOS_stubvcsRk4ZnW8pQe2'
#!/usr/bin/env bash
[ -f "${STUB_DIR:?}/cv.$1.${2:-}.json" ] && cat "$STUB_DIR/cv.$1.${2:-}.json"
exit 0
TALOS_stubvcsRk4ZnW8pQe2
printf '[{"number": 22, "labels": [{"name": "pipeline:dev"}, {"name": "pipeline:needs-owner"}]}]' > "$STUB_DIR/cv.list-issues..json"
echo '[]' > "$STUB_DIR/cv.list-prs..json"; echo '[]' > "$STUB_DIR/cv.list-needs-owner.--json.json"
inflight() { python3 -I "$GS/pipeline-next.py" collect --vcs "$CV/pipeline-vcs.sh" --talos-labels pipeline:dev,pipeline:needs-owner,pipeline:ready,pipeline:confirmed \
  --branch-prefixes fix --base-branch main --roles "" "$@" 2>"$ERR" | python3 -I -c 'import json, sys; print(json.load(sys.stdin)["inflight"])'; }
assert_eq_ctx "[22]" "$(inflight --design-approval owner)" "AC3 the label alone brings the issue back to the walk" "$(cat "$ERR")"
assert_eq "[]" "$(inflight)" "AC1 with design.approval unset the walk is as before"

finish
