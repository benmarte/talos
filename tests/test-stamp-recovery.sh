#!/usr/bin/env bash
# test-stamp-recovery.sh -- a lost approval stamp is recovered on evidence at the
# current head, never by hand and never across a head change (#521).
#   AC1 check-approval-sha --evidence-list: present / lost / missing per role
#   AC2 a marker that fails the inherited rules is never `lost`
#   AC3 post-approval --recover-only applies the label on evidence, posts nothing
#   AC4 gate merge: a lost role is recovered, a never-earned one waits and is named
#   AC5 gate merge: only lost roles missing -> recovered=, the gate goes on
#   AC6 the collect does not route a lost role as the PR's stage
#   NG  with no spec generation, a trusted QA FAIL spends the same-head PASS
#       before it for every reader, until QA passes again
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export PIPELINE_CONFIG="$SANDBOX/cfg.json" TALOS_RETRY_SLEEP_SCALE=0 CLAUDE_CONFIG_DIR="$SANDBOX/cc"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$PIPELINE_CONFIG"
HEAD_SHA="0123456789abcdef0123456789abcdef01234567"
OLD_SHA="fedcba9876543210fedcba9876543210fedcba98"
mk() {  # body-lines author -> one comment object
  python3 -I -c 'import json, sys; print(json.dumps({"body": sys.argv[1], "author": {"login": sys.argv[2]}}))' "$1" "$2"
}
marker() { printf '<!-- talos:approval sha=%s role=%s -->' "$1" "$2"; }

# ── AC1, AC2: the evidence verb ──────────────────────────────────────────────
ev() {  # labels-json comments-json -> OUT, RC
  OUT="$(STUB_CURRENT_USER=bot STUB_PR_HEAD_SHA="$HEAD_SHA" STUB_PR_LABELS_JSON="$1" STUB_PR_COMMENTS_JSON="$2" \
    bash "$VCS" check-approval-sha 9 --evidence-list 2>/dev/null)"; RC=$?
}
C1="$(mk "reviewed
$(marker "$HEAD_SHA" reviewer)" bot)"
ev '[{"name":"qa:pass"}]' "[$C1]"
assert_eq "0" "$RC" "AC1 --evidence-list exits 0"
assert_contains "$OUT" "evidence role=qa label=qa:pass state=present" "AC1 a label on the PR is present"
assert_contains "$OUT" "evidence role=reviewer label=review:approved state=lost" "AC1 an absent label whose trusted marker pins the head is lost"
assert_contains "$OUT" "evidence role=security label=security:approved state=missing" "AC1 an absent label with no marker is missing"
assert_eq "5" "$(printf '%s\n' "$OUT" | grep -c '^evidence ')" "AC1 one line per contract approval role"

NOT_LAST="$(mk "$(marker "$HEAD_SHA" reviewer)
quoted above" bot)"
UNTRUSTED="$(mk "ok
$(marker "$HEAD_SHA" security)" eve)"
ABBREV="$(mk "ok
$(marker 0123456 docs)" bot)"
WRONG_ROLE="$(mk "ok
$(marker "$HEAD_SHA" qa)" bot)"
OLD_HEAD="$(mk "ok
$(marker "$OLD_SHA" adversarial)" bot)"
ev '[]' "[$NOT_LAST, $UNTRUSTED, $ABBREV, $WRONG_ROLE, $OLD_HEAD]"
assert_contains "$OUT" "evidence role=reviewer label=review:approved state=missing" "AC2 a marker that is not its comment's last line is not evidence"
assert_contains "$OUT" "evidence role=security label=security:approved state=missing" "AC2 a marker from an untrusted author is not evidence"
assert_contains "$OUT" "evidence role=docs label=docs:done state=missing" "AC2 an abbreviated sha is not evidence"
assert_contains "$OUT" "evidence role=adversarial label=adversarial:approved state=missing" "AC2 a marker pinning an older head is not evidence"
assert_contains "$OUT" "evidence role=qa label=qa:pass state=lost" "AC2 control: the qa marker at the head is evidence for qa only"
# One rule for "a marker at the current head": the exact line post-approval
# writes. A hand-made marker --recover-only would refuse is not evidence either,
# or the role would be skipped by `next` and never recovered by the gate.
LOOSE="$(mk "ok
<!--  talos:approval sha=$HEAD_SHA role=reviewer --> signed by hand" bot)"
ev '[]' "[$LOOSE]"
assert_contains "$OUT" "evidence role=reviewer label=review:approved state=missing" "AC2 a marker that is not the exact line post-approval writes is not evidence"
: > "$GH_LOG"
OUT="$(STUB_CURRENT_USER=bot STUB_PR_HEAD_SHA="$HEAD_SHA" STUB_PR_COMMENTS_JSON="[$LOOSE]" bash "$VCS" post-approval 9 reviewer --recover-only 2>&1)"; RC=$?
assert_eq "3" "$RC" "AC2 control: --recover-only refuses that same marker"

# ── AC3: post-approval --recover-only ────────────────────────────────────────
: > "$GH_LOG"
OUT="$(STUB_CURRENT_USER=bot STUB_PR_HEAD_SHA="$HEAD_SHA" STUB_PR_LABELS_JSON='[{"name":"review:approved"}]' STUB_PR_COMMENTS_JSON="[$C1]" bash "$VCS" post-approval 9 reviewer --recover-only 2>&1)"; RC=$?
assert_eq "0" "$RC" "AC3 --recover-only with the marker at the head exits 0" "$OUT"
assert_contains "$(cat "$GH_LOG")" "review:approved" "AC3 the label is applied"
assert_not_contains "$(cat "$GH_LOG")" "issues/9/comments -X POST" "AC3 no comment is posted"
: > "$GH_LOG"
OUT="$(STUB_PR_HEAD_SHA="$HEAD_SHA" STUB_PR_COMMENTS_JSON="[$OLD_HEAD]" bash "$VCS" post-approval 9 adversarial --recover-only 2>&1)"; RC=$?
assert_eq "3" "$RC" "AC3 --recover-only with no marker at the head exits 3"
assert_not_contains "$(cat "$GH_LOG")" "-X POST" "AC3 no marker is posted without evidence"
assert_not_contains "$(cat "$GH_LOG")" "adversarial:approved" "AC3 no label is applied without evidence"

# ── NG: QA's verdicts on a PR with no spec generation ────────────────────────
NG="$SANDBOX/nogen.json"
NG_USER=bot
QA_ON='[{"name":"qa:pass"}]'
NGL="$QA_ON"
printf 'AC1 failed: expected 2, got 3\n' > "$SANDBOX/ng-fail.md"
ng() {  # verb args... -> OUT, RC, on the comments kept in $NG and the labels $NGL
  : > "$GH_LOG"
  OUT="$(STUB_CURRENT_USER="$NG_USER" STUB_COMMENT_STORE="$NG" STUB_PR_HEAD_SHA="$HEAD_SHA" STUB_PR_LABELS_JSON="$NGL" \
    bash "$VCS" "$@" 2>&1)"; RC=$?
}
ng_seed() {  # login body [login body]...: the whole thread, oldest first
  python3 -I -c 'import json, sys
a = sys.argv[2:]
json.dump([{"id": 100 + i, "user": {"login": a[i]}, "body": a[i + 1], "created_at": "2026-10-01T00:00:00Z"}
           for i in range(0, len(a), 2)], open(sys.argv[1], "w"))' "$NG" "$@"
}
ng_count() { python3 -I -c 'import json, sys; print(len(json.load(open(sys.argv[1]))))' "$NG"; }
ng_state() {  # labels-json -> the state --evidence-list gives QA
  local NGL="$1"
  ng check-approval-sha 9 --evidence-list
  sed -n 's/^evidence role=qa .*state=//p' <<< "$OUT"
}
ng_spent() {  # label: no reader accepts the PASS and nothing puts its label back
  assert_eq "missing" "$(ng_state '[]')" "NG $1: a PASS with its label gone is not recoverable evidence"
  assert_eq "missing" "$(ng_state "$QA_ON")" "NG $1: a leftover qa:pass is not evidence"
  ng check-approval-sha 9 --stale-list
  assert_eq "1" "$RC" "NG $1: check-approval-sha refuses the leftover label" "$OUT"
  assert_contains "$OUT" "stale role=qa " "NG $1: QA is named stale"
  ng check-approval-sha 9 --verdict-list
  assert_contains "$OUT" "verdict role=qa kind=none" "NG $1: QA has no current approval"
  ng post-approval 9 qa --recover-only
  assert_eq "3" "$RC" "NG $1: --recover-only refuses" "$OUT"
  assert_not_contains "$(cat "$GH_LOG")" "/labels payload=" "NG $1: --recover-only applies no label"
  ng label-pr 9 --add qa:pass --require-marker
  assert_eq "1" "$RC" "NG $1: label-pr --require-marker refuses" "$OUT"
  assert_not_contains "$(cat "$GH_LOG")" "/labels payload=" "NG $1: --require-marker applies no label"
  ng label-pr 9 --add qa:pass
  assert_contains "$OUT" "WARNING" "NG $1: a label put back by hand is warned about"
}
ng_valid() {  # label: the PASS counts and its label may be recovered
  assert_eq "lost" "$(ng_state '[]')" "NG $1: the PASS is recoverable"
  ng check-approval-sha 9 --stale-list
  assert_eq "0" "$RC" "NG $1: check-approval-sha accepts the PASS" "$OUT"
  ng post-approval 9 qa --recover-only
  assert_eq "0" "$RC" "NG $1: --recover-only accepts the PASS" "$OUT"
  ng label-pr 9 --add qa:pass --require-marker
  assert_eq "0" "$RC" "NG $1: label-pr --require-marker accepts the PASS" "$OUT"
}

# The real writers: PASS, FAIL, the same FAIL, PASS, the same PASS, the same FAIL.
ng_seed
ng post-approval 9 qa
assert_eq "0:1" "$RC:$(ng_count)" "NG the first PASS posts" "$OUT"
ng_valid "a lone PASS"
ng post-verdict 9 qa --fail --body-file "$SANDBOX/ng-fail.md"
assert_eq "0:2" "$RC:$(ng_count)" "NG a FAIL after the PASS posts" "$OUT"
ng_spent "PASS then FAIL"
ng post-verdict 9 qa --fail --body-file "$SANDBOX/ng-fail.md"
assert_eq "0:2" "$RC:$(ng_count)" "NG an identical FAIL retry posts nothing" "$OUT"
ng post-approval 9 qa
assert_eq "0:3" "$RC:$(ng_count)" "NG a fresh PASS after the FAIL posts" "$OUT"
ng_valid "a fresh PASS"
ng post-approval 9 qa
assert_eq "0:3" "$RC:$(ng_count)" "NG the fresh PASS is idempotent" "$OUT"
ng post-verdict 9 qa --fail --body-file "$SANDBOX/ng-fail.md"
assert_eq "0:4" "$RC:$(ng_count)" "NG the same FAIL after a new PASS is a new verdict" "$OUT"
ng_spent "the same FAIL again"

PASS="$(marker "$HEAD_SHA" qa)"
FAILED="AC1 failed

<!-- talos:qa-verdict sha=$HEAD_SHA digest=$(printf '%064d' 0) -->"
ng_seed bot "$PASS" bot "AC1 failed

<!-- talos:qa-verdict sha=$HEAD_SHA -->"
ng_spent "a FAIL from before digests"
ng_seed bot "$PASS" bot "$FAILED" eve "$PASS"
ng_spent "a stranger's PASS after the FAIL"
ng_seed bot "$PASS" bot "$PASS
$FAILED"
ng_spent "a FAIL quoting the PASS on its own line"
ng_seed bot "$PASS" bot "$FAILED" bot "$PASS
quoted above"
ng_spent "a PASS quoted after the FAIL"

# What is no trusted last-line FAIL revokes nothing.
ng_seed eve "$PASS"
ng post-approval 9 qa --recover-only
assert_eq 3 "$RC" "NG a stranger's marker cannot recover a label" "$OUT"
assert_not_contains "$(cat "$GH_LOG")" "/labels payload=" "NG no label written on a stranger's marker"
ng post-approval 9 qa
assert_eq "0:2" "$RC:$(ng_count)" "NG a stranger cannot suppress a genuine new approval"
ng_seed bot "$PASS" bot "$(marker "$OLD_SHA" qa)"
ng post-approval 9 qa --recover-only
assert_eq 3 "$RC" "NG returning to an old SHA cannot resurrect its superseded PASS"
assert_not_contains "$(cat "$GH_LOG")" "/labels payload=" "NG a superseded marker cannot grant a label"
ng post-approval 9 qa
assert_eq "0:3" "$RC:$(ng_count)" "NG a fresh PASS after A to B to A posts once"
ng_valid "the fresh PASS after returning to A"
ng_seed bot "$PASS" eve "$FAILED"
ng_valid "a stranger's FAIL"
ng_seed bot "$PASS" bot "$FAILED
quoted above"
ng_valid "a quoted FAIL"
ng_seed bot "$PASS" bot "> <!-- talos:qa-verdict sha=$HEAD_SHA -->"
ng_valid "a FAIL in a quote-reply"

# An empty GitHub login is a refused identity. No author is implicitly
# trusted: without an explicit list even a lone PASS cannot be recovered.
NG_USER=""
ng_seed eve "$PASS"
assert_eq missing "$(ng_state '[]')" "NG a refused identity cannot trust a stranger's PASS"
ng post-approval 9 qa --recover-only
assert_eq 1 "$RC" "NG recovery refuses an unverifiable author" "$OUT"
assert_not_contains "$(cat "$GH_LOG")" "/labels payload=" "NG no unverifiable approval applied"
ng_seed eve "$PASS" bot "$FAILED"
ng_spent "a refused identity, PASS then FAIL"
NG_CONFIG="$PIPELINE_CONFIG"
PIPELINE_CONFIG="$SANDBOX/trusted.json"
printf '{"vcs":{"provider":"github","repo":"acme/widget"},"markers":{"trusted_authors":["bot"]}}\n' > "$PIPELINE_CONFIG"
ng_seed bot "$PASS" eve "$FAILED"
ng_valid "a refused identity with an explicitly trusted PASS and a stranger's FAIL"
ng_seed bot "$PASS" bot "$FAILED"
ng_spent "a refused identity with an explicitly trusted PASS then FAIL"
# Unlike a refusal, a 503 might hide the login of the author who revoked
# the PASS. The configured list alone is not authoritative in that case.
export STUB_CURRENT_USER_STATUS=503
for change in "$FAILED" "spec: key=spec-0123456789abcdef
spec: generation=0123456789abcdef0123456789abcdef

<!-- talos:spec -->"; do
  ng_seed bot "$PASS" operator "$change"
  ng check-approval-sha 9 --stale-list
  assert_eq 1 "$RC" "NG failed login cannot hide a newer judgment"
  assert_contains "$OUT" "login lookup failed" "NG the failure names the unavailable read"
  ng post-approval 9 qa --recover-only
  assert_eq 1 "$RC" "NG failed login refuses recovery with partial trust"
  assert_not_contains "$(cat "$GH_LOG")" "/labels payload=" "NG transient identity failure grants no label"
done
unset STUB_CURRENT_USER_STATUS
PIPELINE_CONFIG="$NG_CONFIG"
NG_USER=bot

# QA's FAIL says nothing about another role's approval.
ng_seed bot "$(marker "$HEAD_SHA" reviewer)" bot "$FAILED"
NGL='[]'
ng check-approval-sha 9 --evidence-list
assert_contains "$OUT" "evidence role=reviewer label=review:approved state=lost" "NG a QA FAIL leaves the reviewer's approval recoverable"

# ── AC4, AC5: gate merge ─────────────────────────────────────────────────────
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cat > "$GS/pipeline-vcs.sh" <<'TALOS_srVcsQm7Wn3Kx'
#!/usr/bin/env bash
# Gate stub: the PR's labels live in $STUB_DIR/pr.labels (one per line); a
# successful post-approval --recover-only adds its role's label there.
# recover.rc and evidence.rc, when present, fail that call with the code inside.
d="${STUB_DIR:?}"
printf 'vcs %s\n' "$*" >> "$d/journal"
lj() { python3 -I -c 'import json, sys; print(json.dumps({"labels": [{"name": l} for l in sys.stdin.read().split()]}))'; }
case "$1" in
  view-pr) lj < "$d/pr.labels" ;;
  view-issue) echo '{"labels": [{"name": "pipeline:review"}]}' ;;
  check-approval-sha)
    case " $* " in
      *" --evidence-list "*) [ ! -f "$d/evidence.rc" ] || exit "$(cat "$d/evidence.rc")"; cat "$d/evidence" ;;
      *) echo "check-approval-sha: all approval labels are current" ;;
    esac ;;
  post-approval)
    [ ! -f "$d/recover.rc" ] || exit "$(cat "$d/recover.rc")"
    case "$3" in reviewer) l=review:approved ;; security) l=security:approved ;; docs) l=docs:done ;; *) l="$3:pass" ;; esac
    if grep -q "role=$3 .*state=lost" "$d/evidence"; then echo "$l" >> "$d/pr.labels"; echo "post-approval: PR #$2 $3 recovered; stamp ok"; exit 0; fi
    exit 3 ;;
  check-pr-files) exit 0 ;;
  pr-head) echo 0123456789abcdef0123456789abcdef01234567 ;;
  *) exit 0 ;;
esac
TALOS_srVcsQm7Wn3Kx
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-mergebase.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
printf '#!/usr/bin/env bash\necho false\n' > "$GS/pipeline-draft-check.sh"
printf '{"vcs": {"provider": "github"}, "comments": {"enabled": false}, "roles": {"docs": false}}\n' > "$PIPELINE_CONFIG"
gate() {  # labels-on-pr evidence-lines [post-approval rc] [evidence read rc] -> OUT
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  printf '%s\n' $1 > "$STUB_DIR/pr.labels"
  printf '%s\n' "$2" > "$STUB_DIR/evidence"
  [ -z "${3:-}" ] || echo "$3" > "$STUB_DIR/recover.rc"
  [ -z "${4:-}" ] || echo "$4" > "$STUB_DIR/evidence.rc"
  OUT="$(bash "$GS/talos.sh" gate merge 9 42 2>/dev/null)"
}
EVID="evidence role=qa label=qa:pass state=present
evidence role=reviewer label=review:approved state=lost
evidence role=security label=security:approved state=missing
evidence role=adversarial label=adversarial:approved state=missing
evidence role=docs label=docs:done state=missing"
gate "qa:pass pipeline:review" "$EVID"
assert_contains "$(cat "$STUB_DIR/journal")" "post-approval 9 reviewer --recover-only" "AC4 the lost reviewer stamp is recovered through post-approval --recover-only"
assert_not_contains "$(cat "$STUB_DIR/journal")" "post-approval 9 security" "AC4 the never-earned security stamp is never re-applied"
assert_contains "$OUT" "verdict=wait" "AC4 the gate waits on the never-earned role"
assert_contains "$OUT" "missing=security:approved" "AC4 missing= names only the never-earned label"
assert_contains "$OUT" "never_approved=security" "AC4 never_approved= names its role"
assert_not_contains "$(cat "$STUB_DIR/journal")" "recover-only --issue" "AC4 the recovery call carries no --issue, so it tags no worktree"

# never_approved= is for the roles with no evidence only. A lost stamp whose
# re-apply failed stays in missing=; so does a label the evidence shows as present.
gate "qa:pass pipeline:review" "$EVID" 1
assert_contains "$OUT" "verdict=wait" "AC4 a failed recovery waits"
assert_contains "$OUT" "missing=review:approved,security:approved" "AC4 a failed recovery leaves the lost label in missing="
assert_eq "never_approved=security" "$(grep '^never_approved=' <<<"$OUT")" "AC4 never_approved= does not name a lost role whose recovery failed"
assert_not_contains "$OUT" "recovered=" "AC4 a failed recovery is not reported as recovered"
gate "qa:pass pipeline:review" "$EVID" "" 1
assert_contains "$OUT" "verdict=wait" "AC4 a failed evidence read waits"
assert_contains "$OUT" "missing=review:approved,security:approved" "AC4 a failed evidence read leaves every missing label in missing="
assert_not_contains "$OUT" "never_approved=" "AC4 a failed evidence read names no role as never approved"
assert_not_contains "$(cat "$STUB_DIR/journal")" "post-approval" "AC4 a failed evidence read re-applies nothing"

EVID5="evidence role=qa label=qa:pass state=present
evidence role=reviewer label=review:approved state=lost
evidence role=security label=security:approved state=present
evidence role=adversarial label=adversarial:approved state=missing
evidence role=docs label=docs:done state=missing"
gate "qa:pass security:approved pipeline:review" "$EVID5"
assert_contains "$OUT" "recovered=reviewer" "AC5 a recovered stamp is named"
assert_not_contains "$OUT" "reason=approvals-missing" "AC5 with every stamp back, the gate goes on"
assert_contains "$(cat "$STUB_DIR/journal")" "check-approval-sha 9 --stale-list" "AC5 the gate goes on to its stale check"
# The security label is off the PR although the evidence read saw it (it landed
# between the two reads): the gate waits one more run, and blames no role.
gate "qa:pass pipeline:review" "$EVID5"
assert_contains "$OUT" "missing=security:approved" "AC4 a label the evidence shows as present but the PR read missed still waits"
assert_not_contains "$OUT" "never_approved=" "AC4 never_approved= does not name a role the evidence shows as present"

# ── AC6: the collect's routing ───────────────────────────────────────────────
SCR="$SANDBOX/cs"
FX="$SANDBOX/fx"
export SF_FX="$FX"
mkdir -p "$FX"
cp -R "$TALOS_ROOT/scripts" "$SCR"
cat > "$SCR/pipeline-vcs.sh" <<'TALOS_srCollectVcs5Rp'
#!/usr/bin/env bash
FX="${SF_FX:?}"
verb="${1:-}"; shift
printf '%s %s\n' "$verb" "$*" >> "$FX/calls.log"
case "$verb" in
  list-prs) cat "$FX/prs.json" ;;
  list-issues) echo '[{"number": 12, "title": "i", "labels": [{"name": "pipeline:review"}], "body": ""}]' ;;
  pr-head) echo 0123456789abcdef0123456789abcdef01234567 ;;
  check-approval-sha)
    case " $* " in
      *" --evidence-list "*) [ ! -f "$FX/evidence.rc" ] || exit "$(cat "$FX/evidence.rc")"; cat "$FX/evidence" ;;
      *) echo "check-approval-sha: all approval labels are current" ;;
    esac ;;
  pr-checks-required) exit 0 ;;
  pr-is-draft) [ ! -f "$FX/draft" ] || exit 0; echo ready; exit 1 ;;
  current-user) exit 1 ;;
  list-needs-owner) echo '[]' ;;
  *) exit 99 ;;
esac
TALOS_srCollectVcs5Rp
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "pr": {"draft": false}, "roles": {"docs": false}, "merge": {"auto": true}}\n' > "$PIPELINE_CONFIG"
printf '[{"number": 12, "title": "PR 12", "headRefName": "fix/issue-12-x", "baseRefName": "main", "isCrossRepository": false, "labels": [{"name": "pipeline:review"}, {"name": "qa:pass"}, {"name": "security:approved"}]}]' > "$FX/prs.json"
stage12() { bash "$SCR/pipeline-status-file.sh" collect 2>/dev/null | python3 -I -c 'import json, sys; print([p["stage"] for p in json.load(sys.stdin)["prs"] if p["n"] == 12][0])'; }
printf '%s\n' "$EVID5" > "$FX/evidence"
assert_eq "merge" "$(stage12)" "AC6 a PR whose only missing approval is lost is not routed to that role"
printf '%s\n' "$EVID5" | sed 's/role=reviewer label=review:approved state=lost/role=reviewer label=review:approved state=missing/' > "$FX/evidence"
assert_eq "reviewer" "$(stage12)" "AC6 control: with no evidence the missing role is the stage, as today"
echo 1 > "$FX/evidence.rc"
bash "$SCR/pipeline-status-file.sh" collect > /dev/null 2> "$SANDBOX/collect.err"; RC=$?
assert_eq "1" "$RC" "AC6 a failed evidence read ends the collect, it never routes on a guess"
assert_contains "$(cat "$SANDBOX/collect.err")" "check-approval-sha --evidence-list failed for PR #12" "AC6 the failed evidence read is named"
rm -f "${FX:?}/evidence.rc"

# A PR with no approval label left gets the same one read: every stamp lost at
# an unchanged head, and qa as the only approval role.
NOLABELS='[{"number": 12, "title": "PR 12", "headRefName": "fix/issue-12-x", "baseRefName": "main", "isCrossRepository": false, "labels": [{"name": "pipeline:review"}]}]'
printf '%s' "$NOLABELS" > "$FX/prs.json"
EVIDALL="evidence role=qa label=qa:pass state=lost
evidence role=reviewer label=review:approved state=lost
evidence role=security label=security:approved state=lost
evidence role=adversarial label=adversarial:approved state=missing
evidence role=docs label=docs:done state=missing"
printf '%s\n' "$EVIDALL" > "$FX/evidence"
: > "$FX/calls.log"
assert_eq "merge" "$(stage12)" "AC6 a PR whose every approval is lost is not routed to any of those roles"
assert_eq "1" "$(grep -c -e ' --evidence-list$' "$FX/calls.log")" "AC6 the evidence is read once for a PR with no approval label left"
printf '%s\n' "$EVIDALL" | sed 's/role=security label=security:approved state=lost/role=security label=security:approved state=missing/' > "$FX/evidence"
assert_eq "security" "$(stage12)" "AC6 control: among lost stamps the role with no evidence is the stage"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "pr": {"draft": false}, "roles": {"docs": false, "reviewer": false, "security": false}, "merge": {"auto": true}}\n' > "$PIPELINE_CONFIG"
printf '%s\n' "$EVIDALL" > "$FX/evidence"
assert_eq "merge" "$(stage12)" "AC6 a lost qa:pass is not routed to qa when qa is the only approval role"
printf '%s\n' "$EVIDALL" | sed 's/role=qa label=qa:pass state=lost/role=qa label=qa:pass state=missing/' > "$FX/evidence"
assert_eq "qa" "$(stage12)" "AC6 control: the only approval role with no evidence is the stage, as today"

# The draft window's QA pre-CI gate (pr.ready_gate qa-local) routes qa last, in
# its own branch: a lost qa:pass is not a reason to run QA again there either.
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "pr": {"draft": true, "ready_gate": "qa-local"}, "roles": {"docs": false}, "merge": {"auto": true}}\n' > "$PIPELINE_CONFIG"
printf '[{"number": 12, "title": "PR 12", "headRefName": "fix/issue-12-x", "baseRefName": "main", "isCrossRepository": false, "labels": [{"name": "pipeline:review"}, {"name": "review:approved"}, {"name": "security:approved"}]}]' > "$FX/prs.json"
: > "$FX/draft"
EVIDQ="evidence role=qa label=qa:pass state=lost
evidence role=reviewer label=review:approved state=present
evidence role=security label=security:approved state=present
evidence role=adversarial label=adversarial:approved state=missing
evidence role=docs label=docs:done state=missing"
printf '%s\n' "$EVIDQ" > "$FX/evidence"
assert_eq "ready" "$(stage12)" "AC6 a draft PR whose qa:pass is lost is not routed to qa again"
printf '%s\n' "$EVIDQ" | sed 's/role=qa label=qa:pass state=lost/role=qa label=qa:pass state=missing/' > "$FX/evidence"
assert_eq "qa" "$(stage12)" "AC6 control: a draft PR with no qa evidence routes qa, as today"
# The same with no approval label left on the draft PR: a lost reviewer or
# security stamp is not its stage, so qa (no evidence) is, and nothing is when
# qa:pass is lost too.
printf '%s' "$NOLABELS" > "$FX/prs.json"
printf '%s\n' "$EVIDALL" | sed 's/role=qa label=qa:pass state=lost/role=qa label=qa:pass state=missing/' > "$FX/evidence"
assert_eq "qa" "$(stage12)" "AC6 a draft PR whose other stamps are all lost routes qa, never a lost role"
printf '%s\n' "$EVIDALL" > "$FX/evidence"
assert_eq "ready" "$(stage12)" "AC6 a draft PR whose every approval is lost is ready, not a stage"

finish
