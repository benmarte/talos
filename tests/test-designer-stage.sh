#!/usr/bin/env bash
# test-designer-stage.sh -- the optional designer stage (roles.designer, #1658):
# after the PM and before the threat stage and the developer, a spec gets a
# `## Design` section.
#   AC1-AC4  `next`: when the designer is dispatched and when it is not
#   AC5      `post-design`
#   AC6      `done designer`: one run per spec
#   AC7      `install.sh --global` installs the role profile
# The real talos.sh and pipeline-vcs.sh run against the gh stub's stateful
# comment store: no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
export STUB_CURRENT_USER=x
export STUB_ISSUE_TITLE="Login hardening"
export STUB_ISSUE_BODY="Plain body."
export STUB_ISSUE_LABELS_JSON='[{"name": "pipeline:dev"}]'
export STUB_COMMENT_STORE="$SANDBOX/comments.json"
ERR="$SANDBOX/stderr"

# ── fixture: a copy of the install, only the provider-free scripts stubbed ───
GS="$SANDBOX/scripts"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates" "$SANDBOX/agents"
cp "$TALOS_ROOT"/scripts/* "$GS/" 2>/dev/null
cp -R "$TALOS_ROOT"/templates/. "$SANDBOX/templates/"
cp "$TALOS_ROOT"/agents/*.md "$SANDBOX/agents/"
TN="$GS/talos.sh"
VCS="$GS/pipeline-vcs.sh"
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusKd8rW2mZqe'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
exit 0
TALOS_stubstatusKd8rW2mZqe
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
# cfg <roles.designer true|false|-> [<pipeline object>] [<roles.pm>]
cfg() {
  local _d="" _p="${2:-}"
  [ -n "$_p" ] || _p='{}'
  [ "$1" = "-" ] || _d=", \"designer\": $1"
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "comments": {"enabled": false}, "issues": {"max_parallel": 4}, "roles": {"validator": true, "planner": false, "pm": %s, "pm_skip_when_spec_present": false%s}, "pipeline": %s}' \
    "${3:-true}" "$_d" "$_p" > "$PIPELINE_CONFIG"
}
RISK='{"risk_areas": ["auth/authz/MFA"]}'
# open_state <prs JSON>
open_state() {
  printf '{"prs": %s, "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [], "owners": [], "capped": []}' "$1" > "$STUB_DIR/collect.json"
}
open_state '[]'

SPEC="**PM spec:** login

**Acceptance criteria:**
- [ ] AC1 a login with a bad MFA code is refused (test)

**Goal:** harden the auth/authz/MFA path.

**Tests:** \`tests/test-login.sh\`"
DESIGN='## Design
kind: flow

```mermaid
flowchart LR
  login --> mfa{code ok?}
```

The MFA check moves before the session.'
SPEC_DESIGNED="$SPEC

$DESIGN"

# thread BODY...: the issue's comments, oldest first, by the account Talos runs as.
thread() {
  python3 -I -c '
import json, sys
json.dump([dict(id=i + 1, user=dict(login="x"), created_at="2026-01-%02dT00:00:00Z" % (i + 1), body=b)
           for i, b in enumerate(sys.argv[2:])], open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE" "$@"
}
comment_count() { python3 -I -c 'import json, sys; print(len(json.load(open(sys.argv[1]))))' "$STUB_COMMENT_STORE"; }
last_comment() { python3 -I -c 'import json, sys; sys.stdout.write(json.load(open(sys.argv[1]))[-1]["body"])' "$STUB_COMMENT_STORE"; }
nx() { reset_leases; OUT="$(bash "$TN" next --issue 22 2>"$ERR")"; RC=$?; }
# expect <answer> <label>
expect() { nx; assert_eq_ctx "$1" "$OUT" "$2" "$(cat "$ERR")"; }
DESIGNER="action=dispatch stage=designer issue=22"
DEVELOPER="action=dispatch stage=developer issue=22"
THREAT="action=dispatch stage=threat issue=22"

# ── AC1: off, routing is unchanged ───────────────────────────────────────────
thread "$SPEC"
cfg -
expect "$DEVELOPER" "AC1 with roles.designer unset a spec with no ## Design goes to the developer"
cfg false
expect "$DEVELOPER" "AC1 with roles.designer false a spec with no ## Design goes to the developer"

# ── AC2: on, the design comes before the developer ───────────────────────────
cfg true
expect "$DESIGNER" "AC2 a spec with no ## Design line is dispatched to the designer"
cfg true '{"stages": ["validator", "pm", "designer", "developer", "reviewer", "qa"]}'
expect "$DESIGNER" "AC2 pipeline.stages accepts designer in the issue-side order"
cfg true
OUT="$(bash "$TN" prompt designer --issue 22 2>"$ERR")"; RC=$?
PF="$(printf '%s\n' "$OUT" | sed -n 's/^prompt_file=//p')"
if [ "$RC" -eq 0 ] && [ -n "$PF" ] && [ -f "$PF" ]; then
  assert_contains "$(cat "$PF")" "post-design 22 --body-file -" "AC2 the designer prompt names post-design"
  rm -f "${PF:?}"
else
  fail "AC2 prompt designer renders" "rc=$RC $OUT $(cat "$ERR")"
fi
thread "$SPEC_DESIGNED"
expect "$DEVELOPER" "AC2 a spec with a ## Design line goes to the developer"

# ── AC3: designer, then threat ───────────────────────────────────────────────
cfg true "$RISK"
thread "$SPEC"
expect "$DESIGNER" "AC3 the designer is dispatched before threat"
thread "$SPEC_DESIGNED"
expect "$THREAT" "AC3 once the spec has its design, threat is dispatched"

# ── AC4: never in a fix round ────────────────────────────────────────────────
thread "$SPEC"
open_state '[{"n": 12, "issue": 22, "head": "a4f9", "owner": false, "stage": "qa"}]'
expect "$DEVELOPER" "AC4 an issue with an open PR gets the developer, not the designer"
open_state '[]'

# ── AC5: post-design ─────────────────────────────────────────────────────────
cfg true
thread "$SPEC"
printf '%s\n' "$DESIGN" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"; RC=$?
assert_eq_ctx "0" "$RC" "AC5 post-design exits 0" "$(cat "$ERR")"
assert_eq "2" "$(comment_count)" "AC5 post-design posts a new comment"
assert_eq "${SPEC_DESIGNED/kind: flow/$'kind: flow\n\nDesign v1'}" "$(last_comment)" "AC5 the first numbered proposal preserves the previous spec"
printf '%s\n' "$DESIGN" | bash "$VCS" post-design 22 --body-file - >/dev/null || exit 1
assert_eq "2" "$(comment_count)" "AC5 retrying a successful proposal does not consume a version"
thread "A note, not a spec."
printf '%s\n' "$DESIGN" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"; RC=$?
assert_eq "1:1" "$RC:$(comment_count)" "AC5 with no PM spec comment it exits non-zero and posts nothing"
thread "$SPEC"
printf 'no section\n' | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"; RC=$?
assert_eq "1:1" "$RC:$(comment_count)" "AC5 a body with no ## Design line posts nothing"
# A threat model in the section would make `next` skip the threat stage.
for _tm in '## Threat model' $'Threat model\n---' '## **Threat Model** ##' '<h2>Threats</h2>'; do
  printf '%s\n\n%s\nNone.\n' "$DESIGN" "$_tm" | bash "$VCS" post-design 22 --body-file - > /dev/null 2>"$ERR"; RC=$?
  assert_eq "1:1" "$RC:$(comment_count)" "AC5 a section with its own heading ($_tm) posts nothing"
done

# The LLM loop asks `next` after the PM, so it reaches the designer too.
assert_contains "$(cat "$TALOS_ROOT/skills/pipeline/refs/llm-loop-stages.md")" 'prompt designer|threat' \
  "AC2 the LLM loop's stage reference dispatches the designer"

# ── AC6: one run per spec ────────────────────────────────────────────────────
SUM="$SANDBOX/summary.txt"
printf 'design: done\n' > "$SUM"
done_designer() { OUT="$(bash "$TN" done designer --issue 22 --summary-file "$SUM" "$@" 2>"$ERR" < /dev/null)"; RC=$?; }
thread "$SPEC_DESIGNED"
done_designer --verdict CLEAR
assert_eq "2:stop reason=verdict-invalid" "$RC:$OUT" "AC6 done designer takes no verdict"
done_designer
assert_eq_ctx "0" "$(grep -c 'talos:attempt stage=designer' "$STUB_COMMENT_STORE")" "AC6 a run that added the design records no attempt" "$OUT"
thread "${SPEC/\*\*Tests:\*\* \`tests\/test-login.sh\`/no tests line}"
done_designer
assert_contains "$OUT" "spec_check=tests-line-missing" "AC6 done designer checks the Tests: line, as done pm does"
thread "$SPEC"
done_designer
assert_eq_ctx "0" "$RC" "AC6 done designer on a spec with no ## Design is accepted" "$(cat "$ERR")"
expect "stop reason=design-unresolved issue=22" "AC6 the designer is not dispatched on the same spec again"
python3 -I -c '
import json, sys
items = json.load(open(sys.argv[1]))
items.append(dict(id=9999, user=dict(login="x"), created_at="2026-12-01T00:00:00Z", body=sys.argv[2]))
json.dump(items, open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE" "$SPEC
Revised by the owner."
expect "$DESIGNER" "AC6 a changed PM spec comment dispatches the designer again"

# With no PM to send it back to (off, out of the flow, or its condition not met),
# a spec that was copied from the issue body is not spec-checked.
FLOW_NO_PM='{"stages": ["validator", "designer", "developer", "reviewer", "qa"]}'
for _off in "false|" "true|$FLOW_NO_PM" 'true|{"stage_when": {"pm": ["labels:needs-spec"]}}'; do
  cfg true "${_off#*|}" "${_off%%|*}"
  thread "**PM spec:**"$'\n\n'"Plain body."$'\n\n'"$DESIGN"
  done_designer
  assert_eq_ctx "0:0" "$RC:$(grep -cE 'spec_check=|talos:attempt stage=pm' <<<"$OUT$(cat "$STUB_COMMENT_STORE")")" \
    "AC6 done designer sends nothing back to an absent PM ($_off)" "$OUT"
done

# ── AC7: the role profile is installed ───────────────────────────────────────
H="$SANDBOX/home7"
mkdir -p "$H"
GOUT="$(HOME="$H" CLAUDE_CONFIG_DIR="$H/claude" bash "$TALOS_ROOT/install.sh" --global --no-agent-skills 2>&1)"; RC=$?
assert_eq_ctx "0" "$RC" "AC7 install.sh --global exits 0" "$GOUT"
if cmp -s "$TALOS_ROOT/agents/designer.md" "$H/.talos/agents/designer.md"; then
  pass "AC7 agents/designer.md is installed to ~/.talos/agents/designer.md"
else
  fail "AC7 agents/designer.md is installed to ~/.talos/agents/designer.md"
fi

# ── AC9: on Azure the posted comment is read back and compared ───────────────
# The built-in HTML converter is pinned (no pandoc, no markdown module), so the
# round trip is the same on every machine.
SHIM="$SANDBOX/shim"; mkdir -p "$SHIM"
printf '#!/bin/bash\nexit 127\n' > "$SHIM/pandoc"
cat > "$SHIM/python3" <<EOF
#!/bin/bash
if [ "\${1:-}" = "-I" ] && [ "\${2:-}" = "-" ]; then
  s="\$(cat)"; shift 2
  exec "$(command -v python3)" -I -c "import sys; sys.modules['markdown'] = None"\$'\n'"\$s" "\$@"
fi
exec "$(command -v python3)" "\$@"
EOF
chmod +x "$SHIM/pandoc" "$SHIM/python3"
printf '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}' > "$PIPELINE_CONFIG"
export STUB_AZURE_STATE_DIR="$SANDBOX/az-state" STUB_AZURE_POST_AUTHOR=x STUB_AZURE_WI_COMMENTS='{"comments":[]}'
mkdir -p "$STUB_AZURE_STATE_DIR"
az_posts() { grep -c . "$STUB_AZURE_STATE_DIR/wi_posts" || true; }
az_vcs() { ( PATH="$SHIM:$PATH"; bash "$VCS" "$@" ); }
az_design() { printf '%s\n' "$1" | az_vcs post-design 22 --body-file - > /dev/null 2>"$ERR"; RC=$?; }
AZ_DESIGN=$'## Design\nkind: flow\n```mermaid\nflowchart TD\n    a --> b\n```\nDrawn.'
az_vcs comment-issue 22 $'**PM spec:** s\n\n- [ ] AC1 x (test)\n\n**Tests:** `tests/a.sh`' > /dev/null 2>&1
az_design "$AZ_DESIGN"
assert_eq_ctx "0:2" "$RC:$(az_posts)" "AC9 a read-back identical to what was posted keeps the comment" "$(cat "$ERR")"
az_vcs comment-issue 22 $'**PM spec:** s <!-- open\n\n- [ ] AC1 x (test)\n\n**Tests:** `tests/a.sh`' > /dev/null 2>&1
az_design "$AZ_DESIGN"
assert_eq "1:3" "$RC:$(az_posts)" "AC9 a spec whose unclosed <!-- changes the read-back leaves no new comment"
assert_eq "1:true" "$(wc -l < "$ERR" | tr -d ' '):$(grep -qE 'line [0-9]+' "$ERR" && echo true)" "AC9 the refusal is one stderr line naming the first differing line"
az_vcs comment-issue 22 '**PM spec:** s' > /dev/null 2>&1
STUB_AZURE_WI_MANGLE_FROM="Drawn." STUB_AZURE_WI_MANGLE_TO="Drawn!" az_design "$AZ_DESIGN"
assert_eq "1:4" "$RC:$(az_posts)" "AC9 any read-back that differs is refused, whatever the difference"
assert_contains "$(cat "$ERR")" "posted \"Drawn.\", read back \"Drawn!\"" "AC9 the refusal names the line that differs"
assert_contains "$(cat "$ERR")" "design: refused, this provider's comment round-trip changed the spec" "AC9 the refusal says the round trip changed the spec"

# ── AC10: the design is a draft until it has been checked ────────────────────
# The draft's first line is not `**PM spec:**`, so `view-issue --spec` does not
# read it as the spec; only the edit after a clean read-back makes it one.
spec22() { az_vcs view-issue 22 --spec 2>/dev/null | python3 -I -c 'import json,sys; c=json.load(sys.stdin)["comments"]; print(c[-1]["body"] if c else "")'; }
drop_draft() { grep -v 'Design draft' "$STUB_AZURE_STATE_DIR/wi_posts" > "$STUB_AZURE_STATE_DIR/wi_posts.new"; mv "$STUB_AZURE_STATE_DIR/wi_posts.new" "$STUB_AZURE_STATE_DIR/wi_posts"; }
N0="$(az_posts)"
STUB_AZURE_WI_DELETE_FAIL=1 STUB_AZURE_WI_MANGLE_FROM="Drawn." STUB_AZURE_WI_MANGLE_TO="Drawn!" az_design "$AZ_DESIGN"
assert_eq "1:$((N0 + 1))" "$RC:$(az_posts)" "AC10 a read-back that differs and a delete that fails exit non-zero and leave the draft"
assert_contains "$(tail -n 1 "$STUB_AZURE_STATE_DIR/wi_posts")" '"text": "<p>Design draft' "AC10 the comment is posted as a draft, not as a PM spec"
assert_eq "**PM spec:** s" "$(spec22 | head -n 1)" "AC10 the previous spec is still the latest after a failed delete"
assert_not_contains "$(spec22)" "## Design" "AC10 the draft is not read as the spec after a failed delete"
assert_contains "$(cat "$ERR")" "delete it by hand" "AC10 a failed delete is named on stderr"
drop_draft
STUB_AZURE_WI_PATCH_FAIL=1 az_design "$AZ_DESIGN"
assert_eq "1:$N0" "$RC:$(az_posts)" "AC10 an edit that fails exits non-zero and deletes the draft"
assert_eq "**PM spec:** s" "$(spec22 | head -n 1)" "AC10 the previous spec is still the latest after a failed edit"
STUB_AZURE_WI_PATCH_FAIL=1 STUB_AZURE_WI_DELETE_FAIL=1 az_design "$AZ_DESIGN"
assert_eq "1:$((N0 + 1))" "$RC:$(az_posts)" "AC10 an edit and a delete that both fail exit non-zero"
assert_not_contains "$(spec22)" "## Design" "AC10 the draft is not read as the spec after both fail"
drop_draft
STUB_AZURE_WI_GET_FAIL=1 az_design "$AZ_DESIGN"
assert_eq "1:$N0" "$RC:$(az_posts)" "AC10 a read-back that fails exits non-zero and deletes the draft"
assert_eq "**PM spec:** s" "$(spec22 | head -n 1)" "AC10 the previous spec is still the latest after a failed read-back"
az_design "$AZ_DESIGN"
assert_eq_ctx "0:$((N0 + 1))" "$RC:$(az_posts)" "AC10 a clean read-back promotes the draft in place" "$(cat "$ERR")"
assert_eq "**PM spec:** s" "$(spec22 | head -n 1)" "AC10 the promoted comment starts with the PM spec line"
assert_contains "$(spec22)" "## Design" "AC10 the promoted comment holds the design"
assert_contains "$(spec22)" "Design v2" "AC10 only the successful AC9 proposal preceded this one, even after a new spec"

# The write journal: a comment may remain once the draft is posted, so a failover
# does not rerun the designer. Every path that posts it writes `comment-issue`.
export TALOS_WRITE_LOG="$SANDBOX/write.log"
: > "$TALOS_WRITE_LOG"
az_design "${AZ_DESIGN/Drawn./Third proposal.}"
assert_eq "comment-issue" "$(cat "$TALOS_WRITE_LOG")" "AC10 post-design on Azure journals comment-issue"
assert_contains "$(spec22)" "Design v3" "AC10 the next distinct proposal increments the work-item version"
: > "$TALOS_WRITE_LOG"
az_design "${AZ_DESIGN/Drawn./Third proposal.}"
assert_eq "0:" "$RC:$(cat "$TALOS_WRITE_LOG")" "AC10 Azure paragraph normalization does not turn a replay into another write"
: > "$TALOS_WRITE_LOG"
STUB_AZURE_WI_DELETE_FAIL=1 STUB_AZURE_WI_MANGLE_FROM="Drawn." STUB_AZURE_WI_MANGLE_TO="Drawn!" az_design "$AZ_DESIGN"
assert_eq "comment-issue" "$(cat "$TALOS_WRITE_LOG")" "AC10 a refusal whose draft could not be deleted is journalled too"
unset TALOS_WRITE_LOG

finish
