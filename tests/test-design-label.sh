#!/usr/bin/env bash
# test-design-label.sh -- design.approval: owner (#1660): the owner approves a
# design with a label, and Talos records the approval against the design's hash.
#   AC14-AC18 the record and the answers   AC19-AC20 the redesign limit
#   AC21-AC23 designer off, feedback, a failed read   AC24-AC31 the edges
# The real talos.sh and pipeline-vcs.sh run against the gh stub's comment store;
# the untargeted walk (AC19, AC23) runs the router over a stub vcs script.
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
VCS="$GS/pipeline-vcs.sh"
NEXT="$GS/pipeline-next.py"
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusLb4Tn8cWvx'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
exit 0
TALOS_stubstatusLb4Tn8cWvx
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
# collect [<PR entries JSON>]: the state `next` reads
collect() {
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [], "owners": [], "capped": []}' "${1:-}" > "$STUB_DIR/collect.json"
}
collect
PR30='{"n": 30, "issue": 22, "stage": "reviewer", "owner": false}'

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
# cfg [<limits.max_fix_attempts>] [<roles.designer>] [<risk areas JSON>]
cfg() {
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "comments": {"enabled": false}, "issues": {"max_parallel": 4}, "limits": {"max_fix_attempts": %s}, "design": {"approval": "owner"}, "roles": {"validator": true, "planner": false, "pm": true, "pm_skip_when_spec_present": false, "designer": %s}, "pipeline": {"risk_areas": %s}}' \
    "${1:-3}" "${2:-true}" "${3:-[]}" > "$PIPELINE_CONFIG"
}

SPEC="**PM spec:** login

**Acceptance criteria:**
- [ ] AC1 a login with a bad MFA code is refused (test)

**Tests:** \`tests/test-login.sh\`"
# section <word>: a design section; its fence holds a `## ` line that ends nothing
section() { printf '## Design\nkind: flow\n\n```mermaid\nflowchart LR\n## %s\n  login --> %s\n```\n\n### Notes\n- %s' "$1" "$1" "$1"; }
spec() { printf '%s\n\n%s\n' "$SPEC" "$(section "$1")"; }
# sha <word>: the hash of that section as the spec defines it, computed here
sha() { section "$1" | python3 -I -c 'import hashlib, sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())'; }
A="$(sha a)"; B="$(sha b)"; C="$(sha c)"
review() { printf 'Design review needed for #22.\n\n<!-- talos:design round=%s sha=%s -->' "$1" "$2"; }
approval() { printf 'Approved.\n\n<!-- talos:design-approved sha=%s -->' "$1"; }

# thread LOGIN BODY ...: the issue's comments, oldest first
thread() {
  python3 -I -c '
import json, sys
a = sys.argv[2:]
json.dump([dict(id=i + 1, user=dict(login=a[2 * i]), created_at="2026-01-01T%02d:00:00Z" % i, body=a[2 * i + 1])
           for i in range(len(a) // 2)], open(sys.argv[1], "w"))' "$STUB_COMMENT_STORE" "$@"
}
# matching <text>: how many comments hold it
matching() { python3 -I -c 'import json, sys; print(sum(sys.argv[2] in c["body"] for c in json.load(open(sys.argv[1]))))' "$STUB_COMMENT_STORE" "$1"; }
last_comment() { python3 -I -c 'import json, sys; sys.stdout.write(json.load(open(sys.argv[1]))[-1]["body"])' "$STUB_COMMENT_STORE"; }
# labels <label>...: the issue's labels, pipeline:dev and these
labels() { local o="[{\"name\": \"pipeline:dev\"}"; for l in "$@"; do o="$o, {\"name\": \"$l\"}"; done; export STUB_ISSUE_LABELS_JSON="$o]"; }
nx() { reset_leases; : > "$GH_LOG"; OUT="$(bash "$TN" next --issue 22 2>"$ERR")"; RC=$?; }
expect() { nx; assert_eq_ctx "0:$1" "$RC:$OUT" "$2" "$(cat "$ERR")"; }
SUM="$SANDBOX/summary.txt"
printf 'design: done\n' > "$SUM"
done_designer() { : > "$GH_LOG"; OUT="$(bash "$TN" done designer --issue 22 --summary-file "$SUM" 2>"$ERR" < /dev/null)"; RC=$?; }
# removed/added <label>: how many times the issue's label was deleted or added
removed() { grep -c -- "-X DELETE .*issues/22/labels/$(printf '%s' "$1" | sed 's/:/%3A/')\$" "$GH_LOG" || true; }
added() { grep -c "issues/22/labels payload={\"labels\": \[[^]]*\"$1\"" "$GH_LOG" || true; }
label_writes() { grep -c 'issues/22/labels' "$GH_LOG" || true; }
DEVELOPER="action=dispatch stage=developer issue=22"
DESIGNER="action=dispatch stage=designer issue=22"
WAIT="action=wait reason=design-review issue=22"
BLOCKED="action=wait reason=blocked"
cfg

# ── AC14: an approval is a record of the design's hash ───────────────────────
thread x "$(spec a)" x "$(review 1 "$A")"
labels design:review design:approved
expect "$DEVELOPER" "AC14 an approved design dispatches the developer"
assert_eq "1" "$(matching "<!-- talos:design-approved sha=$A -->")" "AC14 one approval comment carries the design's hash"
assert_eq "1:1" "$(removed design:review):$(removed design:approved)" "AC14 design:review and design:approved are removed"
labels
expect "$DEVELOPER" "AC14 the record stands without any label"
assert_eq "1:0" "$(matching talos:design-approved):$(label_writes)" "AC14 and nothing is written again"

# ── AC15: no answer is not approval ──────────────────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")"
labels
expect "$WAIT" "AC15 design:review removed with no answer keeps the issue waiting"
assert_eq "1:0" "$(added design:review):$(matching talos:design-approved)" "AC15 design:review is added back and nothing is approved"

# ── AC16: design:approved does not reach a later design ──────────────────────
thread x "$(spec a)" x "$(review 1 "$A")" x "$(spec b)"
labels design:review design:approved
expect "$WAIT" "AC16 design:approved on an older review does not build the new design"
assert_contains "$(last_comment)" "round=2 sha=$B" "AC16 a review of the new design is posted"
assert_eq "1:0" "$(removed design:approved):$(matching talos:design-approved)" "AC16 design:approved is removed and nothing is approved"

# ── AC17: design:changes wins and next never removes it ──────────────────────
thread x "$(spec a)" x "$(review 1 "$A")"
labels design:review design:changes design:approved
expect "$DESIGNER" "AC17 with both answers on the designer runs again"
assert_eq "0" "$(label_writes)" "AC17 and next writes no label"
expect "$DESIGNER" "AC17 a designer that posted nothing is dispatched again"

# ── AC18: done designer after a change request ───────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")" x "make the button blue" x "$(spec b)"
labels design:review design:changes design:approved
done_designer
assert_eq_ctx "0" "$RC" "AC18 done designer exits 0" "$(cat "$ERR")"
assert_contains "$(last_comment)" "<!-- talos:design round=2 sha=$B -->" "AC18 the new design goes up as round 2"
assert_eq_ctx "1:1:1" "$(removed design:changes):$(removed design:approved):$(added design:review)" "AC18 the answers come off and design:review goes on" "$(cat "$GH_LOG")"
thread x "$(spec a)" x "$(review 1 "$A")"
labels design:review design:changes
done_designer
assert_eq_ctx "1:1:0" "$(added pipeline:blocked):$(matching talos:design-blocked):$(removed design:changes)" "AC18 an unchanged design blocks the issue with one comment" "$(cat "$GH_LOG" "$ERR")"
assert_eq "1" "$(matching 'talos:design round=')" "AC18 and posts no review"

# ── AC19: N redesigns, then a per-issue block ────────────────────────────────
cfg 2
labels design:review design:changes
thread x "$(spec a)" x "$(review 1 "$A")"
expect "$DESIGNER" "AC19 the first redesign runs"
thread x "$(spec a)" x "$(review 1 "$A")" x "$(spec b)" x "$(review 2 "$B")"
expect "$DESIGNER" "AC19 the second redesign runs"
thread x "$(spec a)" x "$(review 1 "$A")" x "$(spec b)" x "$(review 2 "$B")" x "$(spec c)" x "$(review 3 "$C")"
expect "$BLOCKED" "AC19 a third change request blocks the issue"
assert_eq "1:1:0" "$(added pipeline:blocked):$(matching '<!-- talos:design-unapproved -->'):$(removed design:changes)" "AC19 with one design-unapproved comment"
expect "$DESIGNER" "AC19 with pipeline:blocked removed one more redesign runs"

# ── AC20: the count restarts after an approval ───────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")" x "$(spec b)" x "$(review 2 "$B")" x "$(spec c)" x "$(review 3 "$C")" x "$(approval "$C")"
labels design:changes
expect "$DESIGNER" "AC20 after an approval a new design:changes dispatches the designer"

# ── AC21: the gate does not depend on the designer ───────────────────────────
cfg 3 false
thread x "$(spec a)"
labels
expect "$WAIT" "AC21 with the designer off an unapproved design still waits"
labels design:review design:changes
expect "$BLOCKED" "AC21 design:changes with the designer off blocks the issue"
assert_eq "1:1" "$(added pipeline:blocked):$(matching roles.designer)" "AC21 with one comment naming roles.designer"
cfg

# ── AC22: feedback only on a change request ──────────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")" mallory "make the button blue" x $'**Spec check:** tests-line-refused: no file' \
  x $'**Agent:** developer (talos)\n\nstage note' x $'attempt\n\n<!-- talos:attempt stage=pm count=1 -->'
prompt_text() {
  OUT="$(bash "$TN" prompt designer --issue 22 2>"$ERR")"
  PF="$(printf '%s\n' "$OUT" | sed -n 's/^prompt_file=//p')"
  TEXT=""
  [ -n "$PF" ] && [ -f "$PF" ] && { TEXT="$(cat "$PF")"; rm -f "${PF:?}"; }
}
labels design:review design:changes
prompt_text
assert_contains "$TEXT" $'BEGIN_DATA_' "AC22 the designer prompt fences the feedback"
assert_contains "$TEXT" "make the button blue" "AC22 and carries an outsider's comment"
for _own in "Spec check:" "stage note" "talos:attempt" "Design review needed"; do
  assert_not_contains "$TEXT" "$_own" "AC22 and none of Talos's own comments ($_own)"
done
labels design:review
prompt_text
assert_contains "$TEXT" "post-design" "AC22 without design:changes the prompt renders"
assert_not_contains "$TEXT" "make the button blue" "AC22 and carries no comment after the review"

# ── AC24: one review comment per design ──────────────────────────────────────
thread x "$(spec a)"
labels
bash "$VCS" design-review 22 >"$ERR" 2>&1; bash "$VCS" design-review 22 >>"$ERR" 2>&1
assert_eq_ctx "1" "$(matching "round=1 sha=$A")" "AC24 design-review twice posts one review comment" "$(cat "$ERR")"

# ── AC25: labels without case ────────────────────────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")"
labels design:review Design:Approved
expect "$DEVELOPER" "AC25 Design:Approved is read as approval"
assert_eq "1:1" "$(matching "talos:design-approved sha=$A"):$(removed Design:Approved)" "AC25 and is recorded and removed"

# ── AC26: a refused design is not shown ──────────────────────────────────────
thread x "$(spec a | sed '/^\*\*Tests:\*\*/d')"
labels
done_designer
assert_eq_ctx "0:0:0" "$RC:$(matching 'talos:design round='):$(added design:review)" "AC26 a refused spec posts no review and gets no design:review" "$(cat "$ERR")"

# ── AC27: a redesign redoes the threat model ─────────────────────────────────
cfg 3 true '["login"]'
thread x "$(spec a)"$'\n\n## Threat model\n- a bad MFA code is refused' x "$(review 1 "$A")" x "$(approval "$A")"
labels design:changes
expect "$DESIGNER" "AC27 design:changes after an approval dispatches the designer"
section b | bash "$VCS" post-design 22 --body-file - >"$ERR" 2>&1
assert_eq_ctx "0" "$(last_comment | grep -c 'Threat model\|login --> a\|## a$' || true)" "AC27 post-design leaves no threat model and nothing of the old design" "$(last_comment)"
done_designer
labels design:review design:approved
expect "action=dispatch stage=threat issue=22" "AC27 next routes the threat stage before the developer"
cfg

# ── AC28: after the PR exists ────────────────────────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")" x "$(approval "$A")"
export STUB_ISSUE_LABELS_JSON='[{"name": "design:changes"}]'
collect "$PR30"
nx; nx
assert_eq_ctx "1" "$(matching 'design labels no longer apply')" "AC28 two passes post exactly one comment" "$OUT $(cat "$ERR")"
assert_eq "0:0" "$(label_writes):$(matching 'round=2')" "AC28 and change nothing else"

# ── AC30: a PR label has no effect ───────────────────────────────────────────
thread x "$(spec a)" x "$(review 1 "$A")"
labels design:review
export STUB_PR_LABELS_JSON='[{"name": "design:approved"}]'
expect "$WAIT" "AC30 design:approved on the PR leaves the issue waiting"
assert_eq "0" "$(matching talos:design-approved)" "AC30 and records nothing"
unset STUB_PR_LABELS_JSON
collect

# ── AC29: only trusted markers count ─────────────────────────────────────────
thread x "$(spec a)" mallory "$(review 1 "$A")" mallory "$(approval "$A")"
labels
expect "$WAIT" "AC29 markers of an outsider do not count"
assert_eq "2" "$(matching 'talos:design round=')" "AC29 Talos posts its own review"
thread x "$(spec a)" x "$(review 1 "$A")"
labels design:review design:approved
cp "$PIPELINE_CONFIG" "$SANDBOX/cfg.keep"
sed 's/"max_parallel": 4/"max_parallel": 4, "assignee": "none"/' "$SANDBOX/cfg.keep" > "$PIPELINE_CONFIG"
STUB_CURRENT_USER="" nx
assert_eq_ctx "0:$WAIT" "$RC:$OUT" "AC29 with nobody to trust an approved label waits" "$(cat "$ERR")"
assert_eq "0:0" "$(matching talos:design-approved):$(label_writes)" "AC29 and writes nothing"
cp "$SANDBOX/cfg.keep" "$PIPELINE_CONFIG"

# ── AC31: the hash ignores line endings, not content ─────────────────────────
crlf="$(spec a | python3 -I -c 'import sys; sys.stdout.write(sys.stdin.read().replace("\n", "  \r\n"))')"
thread x "$(spec a)" x "$(review 1 "$A")" x "$(approval "$A")" x "$crlf"
labels
expect "$DEVELOPER" "AC31 CRLF and trailing spaces keep the approval"
thread x "$(spec a)" x "$(review 1 "$A")" x "$(approval "$A")" x "$(spec a | sed 's/^- a$/- z/')"
expect "$WAIT" "AC31 an edit below a ### heading needs a new review"

# ── AC19, AC23: the walk goes on ─────────────────────────────────────────────
STUBVCS="$SANDBOX/vcs.sh"
cat > "$STUBVCS" <<'TALOS_stubvcsHn6Rq2yPdk'
#!/usr/bin/env bash
case "$1:${3:-}" in
  view-issue:--spec) cat "$STUB_DIR/spec.$2.json" ;;
  view-issue:) cat "$STUB_DIR/issue.$2.json" ;;
  design-feedback:) cat "$STUB_DIR/design.$2.json" 2>/dev/null ;;
  *) exit 0 ;;
esac
TALOS_stubvcsHn6Rq2yPdk
# issue <n> <changes> <approved>: a ready issue with a design in that state
issue() {
  python3 -I -c '
import json, sys
n, spec, d, changes, approved = sys.argv[1:6]
json.dump(dict(number=int(n), title="t", body="b", state="open", labels=[dict(name="pipeline:ready")] + ([dict(name="design:changes")] if changes == "1" else []), comments=[]), open("%s/issue.%s.json" % (d, n), "w"))
json.dump(dict(title="t", body="b", labels=[], comments=[dict(body=spec)]), open("%s/spec.%s.json" % (d, n), "w"))
json.dump(dict(trusted=True, hash="h", review="h", approved=approved == "1", redesigns=2, extra=0, next_round=3, noticed=False, changes=changes == "1", feedback=""), open("%s/design.%s.json" % (d, n), "w"))' "$1" "$(spec a)" "$STUB_DIR" "$2" "$3"
}
printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [22, 23], "held": [], "inflight": [], "owners": [], "capped": []}' > "$SANDBOX/state.json"
route() { # <--issue value>
  OUT="$(python3 -I "$NEXT" issue-side "$SANDBOX/state.json" --vcs "$STUBVCS" --issue "$1" --roles designer --label-filter pipeline:ready \
    --skip-labels '' --max-parallel 4 --pm-skip false --design-approval owner --max-rounds 2 --leased '' 2>"$ERR")"; RC=$?
}
issue 22 1 0
issue 23 0 1
route ""
assert_eq_ctx "0:action=dispatch stage=developer issue=23" "$RC:$OUT" "AC19 an issue at its limit does not end the untargeted walk" "$(cat "$ERR")"
issue 22 0 0
rm -f "${STUB_DIR:?}/design.22.json"
route ""
assert_eq_ctx "0:action=dispatch stage=developer issue=23" "$RC:$OUT" "AC23 a failed design read passes the issue over" "$(cat "$ERR")"
route 22
assert_eq_ctx "0:$WAIT" "$RC:$OUT" "AC23 and next --issue waits" "$(cat "$ERR")"

finish
