#!/usr/bin/env bash
# Exercise PM design review through the CLI and the stateful gh comment store.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0
export STUB_CURRENT_USER=x STUB_ISSUE_TITLE='Login' STUB_ISSUE_BODY='Login flow.'
export STUB_ISSUE_LABELS_JSON='[{"name":"pipeline:dev"}]'
export STUB_COMMENT_STORE="$SANDBOX/comments.json" PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
GS="$SANDBOX/scripts"
mkdir -p "$GS" "$SANDBOX/templates" "$SANDBOX/agents"
cp "$TALOS_ROOT"/scripts/* "$GS/" 2>/dev/null
cp -R "$TALOS_ROOT"/templates/. "$SANDBOX/templates/"
cp "$TALOS_ROOT"/agents/*.md "$SANDBOX/agents/"
cat > "$GS/pipeline-status-file.sh" <<'STATUS'
#!/usr/bin/env bash
echo '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}'
STATUS
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
cfg() {
  printf '{"vcs":{"provider":"github","repo":"acme/widget"},"comments":{"enabled":false},"issues":{"max_parallel":4},"roles":{"validator":true,"planner":false,"pm":%s,"pm_skip_when_spec_present":false,"designer":true},"design":{"approval":"pm"}}' "$1" > "$PIPELINE_CONFIG"
}
cfg true
TN="$GS/talos.sh"
VCS="$GS/pipeline-vcs.sh"
REVIEW='action=dispatch stage=pm shape=design-review issue=22'
DESIGNER='action=dispatch stage=designer issue=22'
DEVELOPER='action=dispatch stage=developer issue=22'
next_action() { reset_leases; bash "$TN" next --issue 22; }
prompt() {
  local out file
  out="$(bash "$TN" prompt "$@" --issue 22)" || { echo "$out" >&2; return 1; }
  file="$(sed -n 's/^prompt_file=//p' <<<"$out")"
  [ -f "$file" ] || { echo "$out" >&2; return 1; }
  cat "$file"
  rm -f "${file:?}"
}
review_prompt() {
  PROMPT="$(prompt pm --shape design-review)"
  REV="$(sed -nE 's/^Revision: ([0-9a-f]{64})$/\1/p' <<<"$PROMPT")"
  if ! [[ "$REV" =~ ^[0-9a-f]{64}$ ]]; then fail 'PM receives one review revision' "$PROMPT"; finish; fi
}
review() {
  local summary="$1"; shift
  bash "$TN" done pm --shape design-review --issue 22 --summary-file - "$@" <<<"$summary"
}
propose() {
  bash "$VCS" post-design 22 --body-file - <<<"$1" >/dev/null || { fail 'post-design failed' "$1"; finish; }
  OUT="$(bash "$TN" done designer --issue 22 --summary-file - <<<'Design attached.')"
  assert_eq_ctx 0 "$?" 'designer completes the proposal' "$OUT"
}
# Read only the latest matching provider comment, not earlier design history.
latest() {
  python3 -I -c '
import json, sys
for c in reversed(json.load(open(sys.argv[1]))):
    if c["body"].rstrip().endswith(sys.argv[2]):
        print(c["body"]); break' "$STUB_COMMENT_STORE" "$1"
}
SPEC='**PM spec:** login

**Acceptance criteria:**
- [ ] AC1 a valid login starts a session (test)

**Tests:** `tests/test-login.sh`'
DESIGN='## Design
kind: flow

```mermaid
flowchart LR
  login --> session
```'
echo '[]' > "$STUB_COMMENT_STORE"
bash "$VCS" comment-issue 22 "$SPEC" >/dev/null || exit 1
assert_eq "$DESIGNER" "$(next_action)" 'the designer goes first'
propose "$DESIGN"
bash "$VCS" post-design 22 --body-file - <<< "$DESIGN" >/dev/null || exit 1
assert_eq "$REVIEW" "$(next_action)" 'a proposal requires PM review before implementation'
review_prompt
assert_contains "$PROMPT" 'login --> session' 'PM sees the proposed flow'
assert_contains "$(review "APPROVED $REV: looks good"$'\nextra verdict')" 'verdict-invalid' 'multiline verdict cannot approve'
assert_eq '' "$(latest '<!-- talos:pm-design -->')" 'invalid verdict writes no decision'

# Edit only the criteria between prompt and done, keeping the design intact.
python3 -I - "$STUB_COMMENT_STORE" <<'PY'
import json, sys
path = sys.argv[1]
items = json.load(open(path))
spec = next(c for c in reversed(items) if c['body'].startswith('**PM spec:**'))
spec['body'] = spec['body'].replace('a valid login', 'a verified login')
json.dump(items, open(path, 'w'))
PY
assert_contains "$(review "APPROVED $REV: matches the flow")" 'verdict-invalid' 'a stale verdict cannot approve changed criteria'
assert_eq '' "$(latest '<!-- talos:pm-design -->')" 'stale verdict writes no decision'
assert_eq "$REVIEW" "$(next_action)" 'PM must review the edited spec'
OLD="$REV"
review_prompt
assert_not_contains "$REV" "$OLD" 'criteria change invalidates the previous revision'
FEEDBACK='Show the verification step before opening a session.'
review "CHANGES $REV: $FEEDBACK" >/dev/null
assert_contains "$(latest '<!-- talos:pm-design -->')" 'CHANGES · Design v1' 'PM feedback identifies the rejected version'
assert_eq "$DESIGNER" "$(next_action)" 'changes return to the designer'
assert_contains "$(prompt designer)" "$FEEDBACK" 'designer gets the PM feedback'
propose "${DESIGN/login --> session/login --> verify --> session}"
assert_eq "$REVIEW" "$(next_action)" 'the replacement is reviewed again'
OLD="$REV"
review_prompt
assert_not_contains "$REV" "$OLD" 'changing the design changes its revision'
assert_contains "$PROMPT" 'login --> verify --> session' 'PM sees the new flow'
assert_not_contains "$PROMPT" 'login --> session' 'old flow was replaced, not appended to'

cp "$STUB_COMMENT_STORE" "$SANDBOX/pending.json"
assert_contains "$(review 'Cannot resolve requirements.' --verdict BLOCKED)" 'next=stop' 'a blocked PM stops the pipeline'
assert_not_contains "$(latest '<!-- talos:pm-design -->')" 'APPROVED' 'blocking is not approval'
cp "$SANDBOX/pending.json" "$STUB_COMMENT_STORE"
cfg false
assert_contains "$(next_action)" 'action=wait reason=blocked' 'disabling the PM cannot bypass review'
cfg true
review "APPROVED $REV: verification now precedes the session" >/dev/null
NOTE="$(latest '<!-- talos:pm-design -->')"
assert_contains "$NOTE" "revision=$REV" 'PM records approval of this revision'
assert_contains "$NOTE" 'APPROVED · Design v2' 'the approval identifies the second proposal'
versions="$(python3 -I - "$STUB_COMMENT_STORE" <<'PY'
import json, sys
for c in json.load(open(sys.argv[1])):
    if c['body'].startswith('**PM spec:**') and '## Design' in c['body']:
        print(' | '.join(s.strip() for s in c['body'].splitlines() if s.startswith('Design v') or 'login -->' in s))
PY
)"
assert_eq $'Design v1 | login --> session\nDesign v2 | login --> verify --> session' "$versions" 'each proposed diagram survives in its own issue comment; a retry adds none'
assert_eq "$DEVELOPER" "$(next_action)" 'approval alone releases the developer without a human label'
assert_eq "$DEVELOPER" "$(next_action)" 'a later tick does not repeat PM review'

# Replay the genuine decision verbatim under a different author.
cp "$STUB_COMMENT_STORE" "$SANDBOX/approved.json"
python3 -I - "$STUB_COMMENT_STORE" <<'PY'
import json, sys
path = sys.argv[1]
items = json.load(open(path))
note = next(c for c in reversed(items) if c['body'].rstrip().endswith('<!-- talos:pm-design -->'))
note['user']['login'] = 'outsider'
json.dump(items, open(path, 'w'))
PY
assert_eq "$REVIEW" "$(next_action)" 'a forged approval cannot release the developer'
cp "$SANDBOX/approved.json" "$STUB_COMMENT_STORE"
export STUB_PR_NUMBER=12 STUB_PR_BODY='Closes #22'
OUT="$(bash "$TN" done developer --issue 22 --pr 12 --verdict PR_OPENED --summary-file - <<<'https://github.com/acme/widget/pull/12')"
assert_contains "$OUT" 'next=continue' 'developer hands off the opened PR'
STAMP="$(latest '<!-- talos:spec -->')"
assert_contains "$STAMP" 'PM-approved design v2' 'PR stamp identifies the approved design for comparison'
assert_contains "$STAMP" 'https://github.com/acme/widget/' 'PR stamp links back to design evidence'
finish
