#!/usr/bin/env bash
# test-required-when-835.sh -- `roles.required_when` (#835, part 4 of #826):
# risk-based review. A repo names the paths that make reviewer, security and
# adversarial mandatory; a diff that touches none of them skips the roles that
# have an entry. Every gate stays; anything unclear requires every role.
#   AC1  required-roles: no match -> the roles with an entry are skipped
#   AC2  required-roles: any match (root-level cases included) -> every role
#   AC3  required-roles: every fail-closed input names its reason
#   AC4  no key: `next` makes no required-roles call
#   AC5  pipeline-next.py routes by the decision
#   AC6  gate merge waits only on the roles the decision requires
#   AC7  the decision is recorded once per head and decision
#   AC8  gate merge refuses a recorded decision that skips a role it requires
#   AC9  check-approval-sha is unchanged by the key
#   AC10 the defaults row and docs/reference.md name the key
#   AC11 roles.independent_risk: security and adversarial each follow their own
#        paths (resolver, next, gate merge); anything unclear requires every role
#   AC12 pipeline.consolidate_roles: a skip also needs a complete policy and no
#        risk area in any path, title or label
#   AC13 automatic mode is on by itself with a complete risk policy, the same for
#        every reader; an incomplete one skips nothing; only false opts out
#   AC14 automatic mode: findings on two earlier heads keep every review
# Every test runs on stubs under make_sandbox: no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
SHA="0123456789abcdef0123456789abcdef01234567"
OTHER="fedcba9876543210fedcba9876543210fedcba98"

# ── AC1-AC3: the verb, over the github transport stub ────────────────────────
# One request for the head, one for the changed files (one canned response each).
GLOBS='"internal/auth/**","**/migrations/**","**/*secret*"'
RT_BOTH="\"required_when\": {\"security\": [$GLOBS], \"adversarial\": [$GLOBS]}"
rr() {  # <roles members> <files json> [provider leg]: run required-roles 9; OUT, RC
  github_leg "${3:-gh}" ",\"roles\": {\"adversarial\": true${1:+, $1}}"
  printf '%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"}}" "$2" > "$CURL_QUEUE"
  : > "$CURL_LINK_QUEUE"
  OUT="$(bash "$VCS" required-roles 9 2>"$SANDBOX/rr.err")"; RC=$?
}
field() { printf '%s\n' "$OUT" | tr ' ' '\n' | sed -n "s/^$1=//p" | head -n 1; }
fj() {  # paths... -> a files array of {"filename": path}
  local out="" p
  for p in "$@"; do out="${out:+$out,}{\"filename\":\"$p\",\"status\":\"modified\"}"; done
  printf '[%s]' "$out"
}

rr "$RT_BOTH" "$(fj docs/guide.md web/app.tsx)"
assert_eq "0" "$RC" "AC1 a non-matching diff: exit 0"
assert_eq "reviewer" "$(field roles)" "AC1 no match: roles= keeps reviewer"
assert_eq "security,adversarial" "$(field skipped)" "AC1 no match: skipped= names security and adversarial"
assert_eq "no-match" "$(field reason)" "AC1 no match: reason=no-match"
assert_eq "$SHA" "$(field head)" "AC1 the line carries the PR head"
rr "\"required_when\": {\"security\": [$GLOBS]}" "$(fj docs/guide.md)"
assert_eq "reviewer,adversarial" "$(field roles)" "AC1 a role with no required_when entry stays in roles="
assert_eq "security" "$(field skipped)" "AC1 only the role with an entry is skipped"

for _c in "migrations/001.sql" "secret.go" "Internal/Auth/x.go" "db/migrations/002.sql" "web/app.tsx|cmd/Crypto/Secret_Key.go"; do
  _paths=(${_c//|/ })
  rr "$RT_BOTH" "$(fj docs/guide.md "${_paths[@]}")"
  assert_eq "reviewer,security,adversarial" "$(field roles)" "AC2 $_c: every enabled review role"
  assert_eq "-" "$(field skipped)" "AC2 $_c: skipped=-"
  assert_eq "matched" "$(field reason)" "AC2 $_c: reason=matched"
  assert_contains "$(field matched)" "${_paths[${#_paths[@]}-1]}" "AC2 $_c: matched= lists the path"
done
rr "$RT_BOTH" "$(fj migrations/001.sql secret.go)"
assert_eq "2" "$(field matched_count)" "AC2 matched_count counts the matching paths"
# A disabled role stays off, matched or not.
github_leg gh ',"roles": {"adversarial": false, "required_when": {"security": ["internal/auth/**"]}}'
printf '%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"}}" "$(fj internal/auth/x.go)" > "$CURL_QUEUE"
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_eq "reviewer,security" "$(field roles)" "AC2 roles.adversarial false: it is not required"

# AC3: each of these requires every enabled review role and names its reason.
ALL3="reviewer,security,adversarial"
fail_case() {  # <label> <expected reason> <roles members> <files json> [leg]
  rr "$3" "$4" "${5:-gh}"
  assert_eq "$ALL3" "$(field roles)" "AC3 $1: every enabled review role"
  assert_eq "-" "$(field skipped)" "AC3 $1: skipped=-"
  assert_eq "$2" "$(field reason)" "AC3 $1: reason=$2"
  assert_eq "0" "$RC" "AC3 $1: still exit 0 (it decided)"
}
fail_case "empty file list" files-unreadable "$RT_BOTH" '[]'
github_leg gh ",\"roles\": {\"adversarial\": true, $RT_BOTH}"
printf '%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"}}" "500" > "$CURL_QUEUE"
OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
assert_eq "$ALL3" "$(field roles)" "AC3 unreadable file list: every enabled review role"
assert_eq "files-unreadable" "$(field reason)" "AC3 unreadable file list: reason=files-unreadable"
assert_eq "-" "$(field head)" "AC3 a failed read cannot supersede a recorded decision for this commit"
fail_case "absolute path" unclassified "$RT_BOTH" "$(fj docs/a.md /etc/passwd)"
fail_case "dot-dot segment" unclassified "$RT_BOTH" "$(fj docs/../internal/x.go)"
fail_case "backslash" unclassified "$RT_BOTH" '[{"filename":"docs\\a.md","status":"modified"}]'
fail_case "control character" unclassified "$RT_BOTH" '[{"filename":"docs/a\u0001.md","status":"modified"}]'
fail_case "rename from a matching path" unclassified "$RT_BOTH" \
  '[{"filename":"web/new.ts","status":"renamed","previous_filename":"internal/auth/old.go"}]'
fail_case "rename with no previous name" unclassified "$RT_BOTH" '[{"filename":"web/new.ts","status":"renamed"}]'
fail_case "non-list value" config-invalid '"required_when": {"security": "internal/auth/**"}' "$(fj docs/a.md)"
fail_case "empty glob" config-invalid '"required_when": {"security": [""]}' "$(fj docs/a.md)"
fail_case "role qa" config-invalid '"required_when": {"qa": ["internal/auth/**"]}' "$(fj docs/a.md)"
for _p in gitlab azure; do
  printf '{"vcs": {"provider": "%s"}, "roles": {"adversarial": true, %s}}\n' "$_p" "$RT_BOTH" > talos.pipeline.json
  OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"; RC=$?
  assert_eq "unsupported-provider" "$(field reason)" "AC3 provider $_p: reason=unsupported-provider"
  assert_eq "$ALL3" "$(field roles)" "AC3 provider $_p: every enabled review role"
  assert_eq "0" "$RC" "AC3 provider $_p: exit 0"
done
# The same PR with a rename that matches neither side stays a no-match.
rr "$RT_BOTH" '[{"filename":"web/new.ts","status":"renamed","previous_filename":"web/old.ts"}]'
assert_eq "no-match" "$(field reason)" "AC1 a rename between non-matching paths is a no-match"

# ── AC11: the verb with roles.independent_risk ──────────────────────────────
# The PR read carries changed_files, and is queued again after the files for the
# head re-read. consolidate_roles false: the routing without automatic mode.
OWN='"required_when": {"security": ["internal/auth/**"], "adversarial": ["**/migrations/**"]}'
IND="\"adversarial\": true, \"independent_risk\": true, $OWN"
ri() {  # <label> <roles members> <files json> <roles> <skipped> [changed_files] [re-read head]
  local n
  n="$(printf '%s' "$3" | grep -o '"filename"' | wc -l | tr -d ' ')"; n="${6:-$n}"
  github_leg gh ",\"roles\": {$2}, \"pipeline\": {\"consolidate_roles\": false}"
  printf '%s\n%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"},\"changed_files\":$n}" "$3" \
    "{\"head\":{\"sha\":\"${7:-$SHA}\"},\"changed_files\":$n}" > "$CURL_QUEUE"
  : > "$CURL_LINK_QUEUE"
  OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
  assert_eq "$4|$5" "$(field roles)|$(field skipped)" "AC11 $1"
}
SEC_F="$(fj docs/a.md internal/auth/x.go)"
ri "only the security paths hit" "$IND" "$SEC_F" reviewer,security adversarial
PART="required-roles head=$SHA roles=reviewer,security skipped=adversarial reason=partial matched=internal/auth/x.go matched_count=1"
assert_eq "$PART" "$OUT" "AC11 the whole partial line"
ri "only the adversarial paths hit" "$IND" "$(fj migrations/1.sql)" reviewer,adversarial security
assert_eq "partial" "$(field reason)" "AC11 the inverse is partial too"
ri "both hit" "$IND" "$(fj internal/auth/x.go migrations/1.sql)" "$ALL3" -
assert_eq "matched" "$(field reason)" "AC11 both hit: reason=matched"
ri "neither hit" "$IND" "$(fj docs/a.md)" reviewer security,adversarial
assert_eq "no-match|-|0" "$(field reason)|$(field matched)|$(field matched_count)" "AC11 neither hit: still no-match"
ri "false keeps the union rule" "\"adversarial\": true, \"independent_risk\": false, $OWN" "$SEC_F" "$ALL3" -
ri "a non-boolean value skips nothing on a hit" "\"adversarial\": true, \"independent_risk\": \"maybe\", $OWN" "$SEC_F" "$ALL3" -
ON='"adversarial": true, "independent_risk": true, "required_when"'
ri "a role with no entry is unconditional" "$ON: {\"security\": [\"internal/auth/**\"]}" "$(fj docs/a.md)" reviewer,adversarial security
ri "a disabled role stays off" "\"adversarial\": false, \"independent_risk\": true, $OWN" "$SEC_F" reviewer,security -
ri "a configured reviewer is kept" \
  "$ON: {\"reviewer\": [\"src/**\"], \"security\": [\"internal/auth/**\"], \"adversarial\": [\"**/migrations/**\"]}" "$SEC_F" reviewer,security adversarial
# Fail closed: each of these would skip adversarial if it were trusted.
ri "a rename out of the other role's paths" "$IND" \
  '[{"filename":"internal/auth/x.go","status":"renamed","previous_filename":"db/migrations/1.sql"}]' "$ALL3" -
ri "an unclassified path beside a hit" "$IND" "$(fj internal/auth/x.go docs/../x.go)" "$ALL3" -
ri "an invalid config" "$ON: {\"security\": [\"internal/auth/**\"], \"adversarial\": [\"\"]}" "$SEC_F" "$ALL3" -
ri "unreadable files" "$IND" 500 "$ALL3" - 1
ri "a file list shorter than changed_files" "$IND" "$SEC_F" "$ALL3" - 3
ri "no changed_files count" "$IND" "$SEC_F" "$ALL3" - null
ri "a head that moved during the read" "$IND" "$SEC_F" "$ALL3" - 2 "$OTHER"
ri "a string changed_files" "$IND" "$SEC_F" "$ALL3" - '"2"'
ri "a boolean changed_files" "$IND" "$(fj internal/auth/x.go)" "$ALL3" - true
ri "a dot segment" "$IND" "$(fj internal/auth/x.go db/./x.go)" "$ALL3" -
ri "an empty segment" "$IND" "$(fj internal/auth/x.go db//x.go)" "$ALL3" -
ri "an empty segment in a previous name" "$IND" \
  '[{"filename":"internal/auth/x.go","status":"renamed","previous_filename":"db//x.go"}]' "$ALL3" - 1
ri "a path listed twice" "$IND" "$(fj internal/auth/x.go internal/auth/x.go)" "$ALL3" -
ri "an unknown status" "$IND" '[{"filename":"internal/auth/x.go","status":"moved"}]' "$ALL3" -
ri "a glob that can never match" "$ON: {\"security\": [\"internal/auth/**\"], \"adversarial\": [\"db//**\"]}" "$SEC_F" "$ALL3" -
ri "the string true, no path hit" "\"adversarial\": true, \"independent_risk\": \"true\", $OWN" "$(fj docs/a.md)" "$ALL3" -
ri "a disabled reviewer is not required" "\"reviewer\": false, $IND" "$SEC_F" security adversarial
# ── AC12: the verb with pipeline.consolidate_roles ──────────────────────────
# Only the re-read PR carries the title and labels: they must come from there.
AUTO='"consolidate_roles": true, "risk_areas": ["Billing", "tenant data"]'
META='"title": "Fix a typo", "labels": [{"name": "docs"}]'
ra() {  # <label> <pipeline members> <re-read PR members> <files json> <roles> <skipped> <reason> [roles members]
  local n
  n="$(printf '%s' "$4" | grep -o '"filename"' | wc -l | tr -d ' ')"
  github_leg "${LEG:-gh}" ",\"roles\": {${8:-$IND}}, \"pipeline\": {$2}"
  # HIST: the PR's comments, read last and only when a skip is possible.
  printf '%s\n%s\n%s\n%s\n' "{\"head\":{\"sha\":\"$SHA\"},\"changed_files\":$n}" "$4" \
    "{\"head\":{\"sha\":\"$SHA\"},\"changed_files\":$n${3:+, $3}}" "${HIST:-[]}" > "$CURL_QUEUE"
  printf '%s' "${LINKS:-}" > "$CURL_LINK_QUEUE"; : > "$CURL_LOG"
  OUT="$(bash "$VCS" required-roles 9 2>/dev/null)"
  assert_eq "$5|$6|$7" "$(field roles)|$(field skipped)|$(field reason)" "${AC:-AC12} $1"
}
comment_reads() { grep -c '/issues/9/comments' "$CURL_LOG"; }
DOC_F="$(fj docs/a.md)"
ra "no risk anywhere: the conditional roles are skipped" "$AUTO" "$META" "$DOC_F" reviewer security,adversarial no-match
assert_eq "4|1" "$(grep -vc '/user' "$CURL_LOG")|$(comment_reads)" "AC12 a possible skip reads the PR's comments once, and nothing else more"
LEG=curl ra "github-api answers the same" "$AUTO" "$META" "$DOC_F" reviewer security,adversarial no-match
ra "one role's paths hit: partial" "$AUTO" "$META" "$SEC_F" reviewer,security adversarial partial
ra "an empty label list is valid" "$AUTO" '"title": "Fix a typo", "labels": []' "$DOC_F" reviewer security,adversarial no-match
ra "a role with no entry is unconditional" "$AUTO" "$META" "$DOC_F" reviewer,adversarial security no-match \
  "$ON: {\"security\": [\"internal/auth/**\"]}"
# Risk in any one input keeps every role.
ra "an area in a path" "$AUTO" "$META" "$(fj docs/a.md src/BILLING/x.ts)" "$ALL3" - unclassified
ra "an area in a previous path" "$AUTO" "$META" \
  '[{"filename":"web/new.ts","status":"renamed","previous_filename":"web/billing.ts"}]' "$ALL3" - unclassified
ra "an area in the title" "$AUTO" '"title": "Move Tenant Data", "labels": []' "$DOC_F" "$ALL3" - unclassified
ra "an area in a label" "$AUTO" '"title": "Fix", "labels": [{"name": "docs"}, {"name": "area:billing"}]' "$DOC_F" "$ALL3" - unclassified
ra "a migration path" "$AUTO" "$META" "$(fj db/Migrate/1.rb)" "$ALL3" - unclassified
ra "a migration previous path" "$AUTO" "$META" \
  '[{"filename":"web/1.sql","status":"renamed","previous_filename":"db/migrate/1.sql"}]' "$ALL3" - unclassified
ra "an area is literal, not a pattern" '"consolidate_roles": true, "risk_areas": ["d.cs"]' "$META" "$DOC_F" reviewer security,adversarial no-match
# Talos's own labels are no risk, by exact name only: not a prefix, a user's
# label or the same words in the title.
OWN_AREAS='"consolidate_roles": true, "risk_areas": ["security", "pipeline"]'
ra "Talos's own labels" "$OWN_AREAS" '"title": "Fix", "labels": [{"name": "security:approved"}, {"name": "pipeline:review"}]' \
  "$DOC_F" reviewer security,adversarial no-match
for _c in area:security security security:approved-later pipeline:custom; do
  ra "the user label $_c" "$OWN_AREAS" "\"title\": \"Fix\", \"labels\": [{\"name\": \"$_c\"}]" "$DOC_F" "$ALL3" - unclassified
done
ra "a Talos label name as the title" "$OWN_AREAS" '"title": "security:approved", "labels": []' "$DOC_F" "$ALL3" - unclassified
# A caller could still drop a conditional reviewer, so nothing is skipped for it.
for _c in '|reviewer|security,adversarial|no-match' ", \"stage_when\": {\"reviewer\": [\"diff_touches:docs/*\"]}|$ALL3|-|config-invalid"; do
  github_leg gh ",\"roles\": {$IND}, \"pipeline\": {$AUTO${_c%%|*}}"
  : > "$CURL_QUEUE"; : > "$CURL_LINK_QUEUE"
  OUT="$(STUB_GH_PR_RAW="{\"head\":{\"sha\":\"$SHA\"},\"changed_files\":1,$META}" STUB_GH_PR_FILES_RAW="$DOC_F" \
    bash "$VCS" required-roles 9 2>/dev/null)"
  assert_eq "${_c#*|}" "$(field roles)|$(field skipped)|$(field reason)" "AC12 reviewer condition {${_c%%|*}}"
done
# Missing or malformed metadata is not evidence of no risk.
for _c in '' '"title": "Fix"' '"labels": []' '"title": " ", "labels": []' '"title": 7, "labels": []' '"title": "Fix", "labels": "docs"' \
  '"title": "Fix", "labels": ["docs"]' '"title": "Fix", "labels": [{"name": null}]' '"title": "Fix", "labels": [{"name": ""}]'; do
  ra "metadata {$_c}" "$AUTO" "$_c" "$DOC_F" "$ALL3" - unclassified
done
# Nor is a policy that is incomplete.
for _c in '' ', "risk_areas": null' ', "risk_areas": []' ', "risk_areas": "billing"' ', "risk_areas": ["billing", " "]' ', "risk_areas": ["billing", 7]' \
  ', "risk_areas": {"billing": true}' ', "risk_areas": ["billing", "*"]' ', "risk_areas": ["**/auth/**"]' \
  ', "risk_areas": ["billing\nauth"]' ', "risk_areas": ["billing", "Null"]' ', "risk_areas": ["42"]'; do
  ra "policy {$_c}" "\"consolidate_roles\": true$_c" "$META" "$DOC_F" "$ALL3" - config-invalid
done
ra "independent_risk false" "$AUTO" "$META" "$DOC_F" "$ALL3" - config-invalid "\"adversarial\": true, \"independent_risk\": false, $OWN"
ra "independent_risk unset" "$AUTO" "$META" "$DOC_F" "$ALL3" - config-invalid "\"adversarial\": true, $OWN"
ra "a disabled reviewer" "$AUTO" "$META" "$DOC_F" security,adversarial - config-invalid "\"reviewer\": false, $IND"
# The boolean false leaves the policy as it was, risk or not; a value that is no
# boolean is neither an opt-out nor a usable policy.
ra "consolidate_roles false is off" '"consolidate_roles": false, "risk_areas": ["docs"]' "" "$DOC_F" reviewer security,adversarial no-match
assert_eq "0" "$(comment_reads)" "AC12 an opted-out repo reads no comments"
for _c in 1 '"true"' '"false"' '[true]'; do
  ra "consolidate_roles $_c skips nothing" "\"consolidate_roles\": $_c, \"risk_areas\": [\"Billing\"]" "$META" "$DOC_F" "$ALL3" - config-invalid
done

# ── AC13: the default, with no consolidate_roles key ────────────────────────
AC=AC13
AREAS='"risk_areas": ["Billing"]'
ra "a complete policy is automatic" "$AREAS" "$META" "$DOC_F" reviewer security,adversarial no-match
ra "null is not set" "\"consolidate_roles\": null, $AREAS" "$META" "$DOC_F" reviewer security,adversarial no-match
LEG=curl ra "github-api answers the same" "$AREAS" "$META" "$DOC_F" reviewer security,adversarial no-match
ra "risk from round one keeps every role" "$AREAS" "$META" "$(fj src/billing/x.ts)" "$ALL3" - unclassified
assert_eq "0" "$(comment_reads)" "AC13 no skip is possible: no comment read"
ra "no independent_risk: the union rule, no risk judged" '"risk_areas": ["docs"]' "" "$DOC_F" reviewer security,adversarial no-match "\"adversarial\": true, $OWN"
for _c in '' '"risk_areas": ["*"]' "$AREAS, \"stages\": [\"developer\", \"reviewer\", \"security\", \"adversarial\"]"; do
  ra "incomplete policy {$_c}" "$_c" "$META" "$DOC_F" "$ALL3" - config-invalid
done
ra "QA disabled" "$AREAS" "$META" "$DOC_F" "$ALL3" - config-invalid "\"qa\": false, $IND"
ra "explicit true cannot waive with QA disabled" "$AUTO" "$META" "$DOC_F" "$ALL3" - config-invalid "\"qa\": false, $IND"
ra "conditional QA cannot imply independent QA" "$AUTO, \"stage_when\": {\"qa\": [\"labels:test\"]}" "$META" "$DOC_F" "$ALL3" - config-invalid
ra "a disabled reviewer" "$AREAS" "$META" "$DOC_F" security,adversarial - config-invalid "\"reviewer\": false, $IND"
# The direct read, the dump behind cfg() and the stage policy give one answer.
surfaces() {  # <vcs provider> <roles members> <pipeline members>: direct|dump|auto_areas
  local cfg="$TALOS_ROOT/scripts/pipeline-config.sh"
  printf '{"vcs": {"provider": "%s", "repo": "acme/widget"}, "roles": {%s}, "pipeline": {%s}}\n' "$1" "$2" "$3" > talos.pipeline.json
  printf '%s|%s|%s' "$(bash "$cfg" pipeline.consolidate_roles 2>/dev/null)" \
    "$(bash "$cfg" --dump 2>/dev/null | tr '\0' '\n' | grep -A1 '^pipeline\.consolidate_roles$' | sed -n 2p)" \
    "$(bash "$cfg" --stage-policy 2>/dev/null | python3 -I -c 'import json, sys; print(json.dumps(json.load(sys.stdin)["auto_areas"]))')"
}
assert_eq 'true|true|["billing"]' "$(surfaces github "$IND" "$AREAS")" "AC13 complete: every reader says true"
assert_eq 'false|false|null' "$(surfaces github "$IND" "\"consolidate_roles\": false, $AREAS")" "AC13 false: every reader says false"
assert_eq 'false||null' "$(surfaces github "$OWN" "$AREAS")" "AC13 no independent_risk: off"
assert_eq 'false||[]' "$(surfaces gitlab "$IND" "$AREAS")" "AC13 an unsupported provider is no complete policy"
assert_eq 'false||[]' "$(surfaces github "$IND" "$AREAS, \"stage_when\": {\"reviewer\": [\"labels:x\"]}")" "AC13 nor is a conditional reviewer"
for _c in '{}' '{"qa": ["a/**"]}' '{"security": []}' '{"security": ["a//b"]}' '{"security": ["../a"]}' '{"security": "a"}'; do
  assert_eq 'false||[]' "$(surfaces github "\"independent_risk\": true, \"required_when\": $_c" "$AREAS")" "AC13 nor is required_when $_c"
done

# ── AC14: the PR's review history, in automatic mode ────────────────────────
AC=AC14
H1="${SHA//?/1}"; H2="${SHA//?/2}"
fc() {  # <role> <sha> [login] [verdict] [marker]: one PR comment, findings by default
  printf '{"user":{"login":"%s"},"body":"**Agent:** %s (talos)\\n\\n%s\\n\\n<!-- talos:%s -->"}' \
    "${3:-talos-test-bot}" "$1" "${4:-**Blocked** — x}" "${5:-reviewed sha=$2}"
}
rh() {  # <label> <comments, comma-joined> <skip|repeat-findings|history-unreadable>
  if [ "$3" = skip ]; then HIST="[$2]" ra "$1" "$AREAS" "$META" "$DOC_F" reviewer security,adversarial no-match
  else HIST="[$2]" ra "$1" "$AREAS" "$META" "$DOC_F" "$ALL3" - "$3"; fi
}
F1="$(fc reviewer "$H1")"; F2="$(fc security "$H2")"
rh "one earlier head, two roles" "$F1,$(fc security "$H1")" skip
rh "the same head repeated" "$F1,$F1,$F1" skip
rh "the current head does not count" "$F1,$(fc reviewer "$SHA")" skip
rh "two earlier heads" "$F1,$F2" repeat-findings
assert_eq "$SHA" "$(field head)" "AC14 the escalation is a decision about this head"
OK1="$(fc reviewer "$H2" "" 'APPROVED: x' "approval sha=$H2 role=reviewer")"
rh "later approvals do not undo it" "$F1,$F2,$OK1,$(fc security "$SHA" "" 'CLEAR: x' "approval sha=$SHA role=security")" repeat-findings
rh "an approval is no finding" "$F1,$OK1" skip
rh "a re-stamp is no finding" "$F1,${OK1/(talos)/(talos) — re-stamp}" skip
rh "an untrusted author" "$F1,$(fc security "$H2" mallory)" skip
rh "another stage, or a person quoting the marker" "$F1,$(fc qa "$H2"),${F2/\*\*Agent:\*\*/See}" skip
rh "findings no marker ties to a head" "$F1,${F2/ -->/ --> more}" history-unreadable
assert_eq "-" "$(field head)" "AC14 an unreadable history cannot supersede a recorded decision"
rh "a comment with no body" '{"user":{"login":"talos-test-bot"},"body":null}' history-unreadable
STUB_CURRENT_USER_STATUS=500 rh "an unresolved login" "$F1" history-unreadable
HIST='{"message":"x"}' ra "unreadable comments" "$AREAS" "$META" "$DOC_F" "$ALL3" - history-unreadable
LINKS=$'\n\n\nhttps://api.github.com/repos/acme/widget/issues/9/comments?per_page=100&page=2\n' HIST="[$F1]"$'\n'"[$F2]" \
  ra "the second page counts" "$AREAS" "$META" "$DOC_F" "$ALL3" - repeat-findings
HIST="[$F1,$F2]" ra "a disabled role stays off, its findings count" "$AREAS" "$META" "$DOC_F" reviewer,security - repeat-findings \
  "\"adversarial\": false, \"independent_risk\": true, $OWN"
HIST="[$F1,$F2]" ra "explicit true escalates too" "$AUTO" "$META" "$DOC_F" "$ALL3" - repeat-findings
unset AC
# Answers no consumer may take a skip from: another head, cut short, no matched
# path, a zero, padded or too large count, a skipped reviewer, a role both
# required and skipped, an enabled reviewer that is not named.
BAD_PART=("${PART/count=1/count=01}" "${PART/roles=reviewer,/roles=}"
  "${PART%internal*}a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q,r,s,t matched_count=3000"
  "${PART/$SHA/$OTHER}" "${PART% matched_count=1}" "${PART/matched=internal*/matched=- matched_count=1}"
  "${PART/count=1/count=0}" "${PART/roles=reviewer,security skipped=/roles=security skipped=reviewer,}"
  "${PART/roles=reviewer,security/roles=reviewer,security,adversarial}")

# ── AC4, AC5: next, through the real collect over a stub pipeline-vcs.sh ─────
PARENT="$SANDBOX/collect"
FX="$PARENT/fx"
SCR="$PARENT/scripts"
mkdir -p "$FX" || exit 1
export SF_FX="$FX"
cp -R "$TALOS_ROOT/scripts" "$SCR"
cat > "$SCR/pipeline-vcs.sh" <<'TALOS_stubvcs835Wq4NzRb'
#!/usr/bin/env bash
# Verb-level stub: a read verb answers from $SF_FX, any other verb is a WRITE.
FX="${SF_FX:?}"
verb="${1:-}"; shift
rc_of() { if [ -f "$FX/$1" ]; then cat "$FX/$1"; else echo "${2:-0}"; fi; }
case "$verb" in
  list-prs) cat "$FX/prs.json"; exit 0 ;;
  list-issues) cat "$FX/issues.json"; exit 0 ;;
  list-needs-owner) echo '[]'; exit 0 ;;
  pr-head) cat "$FX/head.$1"; exit 0 ;;
  check-approval-sha) exit 0 ;;
  pr-checks-required) exit 0 ;;
  pr-is-draft) echo ready; exit 1 ;;
  current-user) exit 1 ;;
  required-roles)
    printf 'required-roles %s\n' "$1" >> "$FX/rr.log"
    [ -f "$FX/rr.out" ] && cat "$FX/rr.out"
    exit "$(rc_of rr.rc 0)" ;;
  *) printf 'WRITE %s\n' "$verb" >> "$FX/writes.log"; exit 99 ;;
esac
TALOS_stubvcs835Wq4NzRb
stage_of() {  # <labels comma list>: the stage of PR 10 through collect
  local l out="" IFS=,
  for l in $1; do out="${out:+$out,}{\"name\":\"$l\"}"; done
  printf '[{"number":10,"title":"PR 10","headRefName":"fix/issue-10-x","baseRefName":"main","isCrossRepository":false,"labels":[%s]}]' "$out" > "$FX/prs.json"
  printf '[{"number":10,"title":"Issue 10","labels":[],"body":""}]' > "$FX/issues.json"
  printf '%s\n' "$SHA" > "$FX/head.10"
  rm -f "$FX/rr.log"
  bash "$SCR/pipeline-status-file.sh" collect 2>"$PARENT/err" | python3 -I -c '
import json, sys
print(" ".join("%d=%s" % (p["n"], p["stage"]) for p in json.load(sys.stdin)["prs"]))'
}
set_cfg() {  # <roles members>
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "roles": {"adversarial": true%s}, "pr": {"draft": false}}\n' \
    "${1:+, $1}" > "$SANDBOX/talos.pipeline.json"
}
APPROVED="qa:pass,docs:done,review:approved"
NOMATCH_LINE="required-roles head=$SHA roles=reviewer skipped=security,adversarial reason=no-match matched=- matched_count=0"
MATCH_LINE="required-roles head=$SHA roles=reviewer,security,adversarial skipped=- reason=matched matched=internal/auth/x.go matched_count=1"

# AC4: no key set. No required-roles call, and every enabled role routes as before.
set_cfg ""
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC4 no key: a PR without security:approved routes to security"
assert_eq "" "$(cat "$FX/rr.log" 2>/dev/null)" "AC4 no key: next makes no required-roles call"
assert_eq "10=merge" "$(stage_of "$APPROVED,security:approved,adversarial:approved")" "AC4 no key: every approval present -> merge"
assert_eq "" "$(cat "$FX/rr.log" 2>/dev/null)" "AC4 no key, all approved: still no required-roles call"
set_cfg '"security":false'
assert_eq "10=adversarial" "$(stage_of "$APPROVED")" "AC4 an opt-in role still runs after a disabled review"
assert_eq "10=qa" "$(stage_of 'docs:done,review:approved')" "AC4 QA remains required"
assert_eq "10=docs" "$(stage_of 'qa:pass,review:approved')" "AC4 docs remains required"

# AC5: the key set; the PR carries qa:pass, review:approved, docs:done, no security label.
set_cfg "\"required_when\": {\"security\": [\"internal/auth/**\"], \"adversarial\": [\"internal/auth/**\"]}"
printf '%s\n' "$NOMATCH_LINE" > "$FX/rr.out"; echo 0 > "$FX/rr.rc"
assert_eq "10=merge" "$(stage_of "$APPROVED")" "AC5 non-matching diff: security and adversarial are not routed (merge)"
assert_contains "$(cat "$FX/rr.log")" "required-roles 10" "AC5 the verb is asked for the PR"
printf '%s\n' "$MATCH_LINE" > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 matching diff: the same PR routes to security"
echo 1 > "$FX/rr.rc"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 the verb fails: every enabled role is required (security)"
echo 0 > "$FX/rr.rc"; printf 'not a decision\n' > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 an unparsable line: every enabled role is required (security)"
printf '%s\n' "${NOMATCH_LINE/$SHA/$OTHER}" > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 a decision for another head cannot waive a review"
printf '%s\n' "${NOMATCH_LINE/skipped=security/skipped=unknown,security}" > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 a malformed role list cannot waive a review"
printf '%s\n' "${NOMATCH_LINE/reason=no-match/reason=files-unreadable}" > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 an unreadable diff cannot authorize skips"
printf '%s\n' "${NOMATCH_LINE/skipped=security/skipped=security,security}" > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC5 a duplicate decision role cannot waive a review"
printf '%s\n' "$NOMATCH_LINE" > "$FX/rr.out"
assert_eq "10=reviewer" "$(stage_of "qa:pass,docs:done")" "AC5 non-matching diff: a role with no entry (reviewer) is still routed"
# AC11: next takes a partial decision, and nothing from a bad one.
set_cfg "\"independent_risk\": true, $OWN"
printf '%s\n' "$PART" > "$FX/rr.out"
assert_eq "10=security" "$(stage_of "$APPROVED")" "AC11 next: the role whose paths hit is routed"
assert_eq "10=merge" "$(stage_of "$APPROVED,security:approved")" "AC11 next: the skipped role is not"
printf '%s\n' "${PART/security skipped=adversarial/adversarial skipped=security}" > "$FX/rr.out"
assert_eq "10=adversarial" "$(stage_of "$APPROVED")" "AC11 next: the inverse routes adversarial only"
for _c in "${BAD_PART[@]}"; do
  printf '%s\n' "$_c" > "$FX/rr.out"
  assert_eq "10=adversarial" "$(stage_of "$APPROVED,security:approved")" "AC11 next: no skip from: $_c"
done
printf '%s\n' "$PART" > "$FX/rr.out"
for _c in '"true"' false; do
  set_cfg "\"independent_risk\": $_c, $OWN"
  assert_eq "10=adversarial" "$(stage_of "$APPROVED,security:approved")" "AC11 next: independent_risk $_c takes no partial skip"
done
printf '%s\n' "${PART/roles=reviewer,/roles=}" > "$FX/rr.out"
set_cfg "\"reviewer\": false, \"independent_risk\": true, $OWN"
assert_eq "10=merge" "$(stage_of "$APPROVED,security:approved")" "AC11 next: a disabled reviewer need not be named"
assert_eq "" "$(cat "$FX/writes.log" 2>/dev/null)" "AC5 collect made no write"

# ── AC6-AC8: gate merge, over the journaling stubs of test-talos-gate.sh ─────
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="${1:-}"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
prev=""
for a in "$@"; do
  if [ "$prev" = "--body-file" ]; then { printf "[%s]\n" "$*"; cat "$a"; } >> "$d/bodies"; fi
  prev="$a"
done
if [ -f "$d/$key.err" ]; then cat "$d/$key.err" >&2; fi
if [ -f "$d/$key.out" ]; then cat "$d/$key.out"; fi
rc=0
if [ -f "$d/$key.rc" ]; then rc="$(cat "$d/$key.rc")"; fi
exit "$rc"
'
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-mergebase.sh pipeline-draft-check.sh pipeline-status.sh; do
  printf '%s' "$STUB_BODY" > "$GS/$s"
done
GATE="$GS/talos.sh"
set_stub() { printf '%s\n' "$2" > "$STUB_DIR/$1.rc"; printf '%s' "${3:-}" > "$STUB_DIR/$1.out"; printf '%s' "${4:-}" > "$STUB_DIR/$1.err"; }
labels_json() { local out="" n; for n in "$@"; do out="${out:+$out,}{\"name\":\"$n\"}"; done; printf '{"labels":[%s]}' "$out"; }
gate_reset() {  # PR without the security and adversarial labels, the key set
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  set_stub view-pr 0 "$(labels_json qa:pass review:approved docs:done pipeline:review)"
  set_stub view-issue 0 "$(labels_json pipeline:review)"
  set_stub pr-head 0 "$SHA"
  set_stub read-comments 0 '{"comments":[]}'
  set_stub draft-check 0 "false"
  set_stub current-user 0 "talos-bot"
  printf '{"roles": {"adversarial": true, "required_when": {"security": ["internal/auth/**"], "adversarial": ["internal/auth/**"]}}}' > "$SANDBOX/talos.pipeline.json"
}
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
called() { journal | grep -c "^vcs $1 "; }
gm() { OUT="$(bash "$GATE" gate merge 9 42 2>"$SANDBOX/gate.err")"; RC=$?; }
gline() { printf '%s\n' "$OUT" | sed -n "s/^$1=//p" | head -n 1; }
DEC_NO="required-roles head=$SHA roles=reviewer skipped=security,adversarial reason=no-match matched=- matched_count=0"
DEC_YES="required-roles head=$SHA roles=reviewer,security,adversarial skipped=- reason=matched matched=internal/auth/x.go matched_count=1"
rec_comment() {  # <head> <required> <skipped> <reason>: a read-comments object holding that record
  printf '{"comments":[{"author":{"login":"talos-bot"},"body":"**Review roles:** x\\n<!-- talos:review-roles head=%s required=%s skipped=%s reason=%s -->"}]}' "$1" "$2" "$3" "$4"
}

# AC6: the decision narrows what the gate waits for.
gate_reset; set_stub required-roles 0 "$DEC_NO"
gm
assert_eq "merge" "$(gline verdict)" "AC6 non-matching diff: the missing security and adversarial labels do not wait"
assert_eq "" "$(gline reason)" "AC6 non-matching diff: no approvals-missing reason"
gate_reset; set_stub required-roles 0 "$DEC_YES"
gm
assert_eq "wait" "$(gline verdict)" "AC6 matching diff: wait"
assert_eq "approvals-missing" "$(gline reason)" "AC6 matching diff: approvals-missing"
assert_eq "security:approved,adversarial:approved" "$(gline missing)" "AC6 matching diff: missing names the security label"
gate_reset; set_stub required-roles 1 "" "boom"
gm
assert_eq "wait" "$(gline verdict)" "AC6 the verb fails: wait, every enabled role is required"
assert_contains "$(gline missing)" "security:approved" "AC6 the verb fails: missing names the security label"
gate_reset; set_stub required-roles 0 "garbage"
gm
assert_contains "$(gline missing)" "security:approved" "AC6 an unparsable answer: missing names the security label"
gate_reset; set_stub required-roles 0 "required-roles head=- roles=reviewer skipped=security,adversarial reason=no-match matched=- matched_count=0"
gm
assert_eq "wait" "$(gline verdict)" "AC6 an unreadable head (head=-): wait, every enabled role is required"
assert_contains "$(gline missing)" "security:approved" "AC6 an unreadable head (head=-): missing names the security label"
for malformed in "${DEC_NO/$SHA/$OTHER}" "${DEC_NO/no-match/files-unreadable}" "${DEC_NO/skipped=security/skipped=reviewer,security}" "${DEC_NO/skipped=security/skipped=security,security}" "${DEC_NO/skipped=security/skipped=unknown,security}"; do
  gate_reset; set_stub required-roles 0 "$malformed"
  gm
  assert_eq "wait|security:approved,adversarial:approved" "$(gline verdict)|$(gline missing)" "invalid or stale waiver cannot narrow the gate: $malformed"
  assert_eq "0" "$(called comment-pr)" "invalid waiver is not posted"
done
# AC4 on the gate: without the key nothing is called or posted.
gate_reset; printf '{"roles": {"adversarial": true}}' > "$SANDBOX/talos.pipeline.json"
gm
assert_eq "wait" "$(gline verdict)" "AC4 gate, no key: the missing labels wait as today"
assert_eq "0" "$(called required-roles)" "AC4 gate, no key: no required-roles call"
assert_eq "0" "$(called comment-pr)" "AC4 gate, no key: no Review roles comment"
assert_eq "0" "$(called read-comments)" "AC4 gate, no key: no comment read"

# AC7: recorded once per head and decision.
gate_reset; set_stub required-roles 0 "$DEC_NO"
gm
assert_eq "1" "$(called comment-pr)" "AC7 one comment is posted"
_b="$(cat "$STUB_DIR/bodies")"
assert_contains "$_b" "**Reviews this PR needs:** reviewer." "AC7 the comment opens with its plain message"
assert_contains "$_b" "<!-- talos:review-roles head=$SHA required=reviewer skipped=security,adversarial reason=no-match -->" "AC7 the machine line carries head, required, skipped and reason"
gate_reset; set_stub required-roles 0 "$DEC_YES"
gm
_b="$(cat "$STUB_DIR/bodies")"
assert_contains "$_b" "required=reviewer,security,adversarial skipped=- reason=matched" "AC7 a matching decision is recorded as such"
assert_contains "$_b" "internal/auth/x.go" "AC7 the matched paths are in the comment"
gate_reset; set_stub required-roles 0 "$DEC_NO"; set_stub read-comments 0 "$(rec_comment "$SHA" reviewer security,adversarial no-match)"
gm
assert_eq "0" "$(called comment-pr)" "AC7 the same head and decision again: nothing is posted"
gate_reset; set_stub required-roles 0 "required-roles head=$OTHER roles=reviewer skipped=security,adversarial reason=no-match matched=- matched_count=0"
set_stub pr-head 0 "$OTHER"
set_stub read-comments 0 "$(rec_comment "$SHA" reviewer security,adversarial no-match)"
gm
assert_eq "1" "$(called comment-pr)" "AC7 a new head posts a new comment"
gate_reset; set_stub required-roles 0 "$DEC_NO"; set_stub read-comments 0 "$(rec_comment "$SHA" reviewer,security,adversarial - matched)"
gm
assert_eq "1" "$(called comment-pr)" "AC7 a changed decision at the same head posts a new comment"
assert_contains "$(cat "$STUB_DIR/bodies")" "reason=no-match -->" "AC7 the new comment carries the new decision"

# AC8: the recorded decision skips a role the gate's own recomputation requires.
gate_reset; set_stub required-roles 0 "$DEC_YES"
set_stub view-pr 0 "$(labels_json qa:pass review:approved docs:done security:approved adversarial:approved pipeline:review)"
set_stub read-comments 0 "$(rec_comment "$SHA" reviewer security,adversarial no-match)"
gm
assert_eq "block" "$(gline verdict)" "AC8 a record that skips a required role: block"
assert_eq "roles-decision-mismatch" "$(gline reason)" "AC8 reason=roles-decision-mismatch"
assert_contains "$(journal)" "vcs label-pr 9 --add pipeline:blocked" "AC8 the PR gets pipeline:blocked"
assert_eq "0" "$(called merge-pr)" "AC8 no merge"
set_stub read-comments 0 "$(rec_comment "$OTHER" reviewer security,adversarial no-match)"
rm -f "$STUB_DIR/journal"
gm
assert_eq "merge" "$(gline verdict)" "AC8 a record of another head is not the current decision: no refusal"
set_stub read-comments 0 "$(rec_comment "$SHA" reviewer,security,adversarial - matched)"
gm
assert_eq "merge" "$(gline verdict)" "AC8 a record that agrees with the recomputation: no refusal"

# AC11: the gate over a partial decision; security is approved, adversarial is not.
gate_part() {  # <required-roles answer> [read-comments object] [independent_risk value, more members]
  gate_reset; set_stub required-roles 0 "$1"
  set_stub view-pr 0 "$(labels_json qa:pass review:approved docs:done security:approved pipeline:review)"
  [ -z "${2:-}" ] || set_stub read-comments 0 "$2"
  printf '{"roles": {"adversarial": true, "independent_risk": %s, %s}}' "${3:-true}" "$OWN" > "$SANDBOX/talos.pipeline.json"
  gm
}
gate_part "$PART"
assert_eq "merge" "$(gline verdict)" "AC11 gate: the skipped role does not wait"
assert_contains "$(cat "$STUB_DIR/bodies")" "<!-- talos:review-roles head=$SHA required=reviewer,security skipped=adversarial reason=partial -->" "AC11 gate: the partial decision is recorded"
gate_part "${PART/security skipped=adversarial/adversarial skipped=security}"
assert_eq "wait|adversarial:approved" "$(gline verdict)|$(gline missing)" "AC11 gate: a security approval does not stand in for adversarial"
gate_part "$PART" "$(rec_comment "$SHA" reviewer,adversarial security partial)"
assert_eq "block|roles-decision-mismatch" "$(gline verdict)|$(gline reason)" "AC11 gate: a partial record that skips a required role blocks"
for _c in "${BAD_PART[@]}"; do
  gate_part "$_c"
  assert_eq "wait|adversarial:approved|0" "$(gline verdict)|$(gline missing)|$(called comment-pr)" "AC11 gate: no skip or record from: $_c"
done
for _c in '"true"' false; do
  gate_part "$PART" "" "$_c"
  assert_eq "wait|adversarial:approved|0" "$(gline verdict)|$(gline missing)|$(called comment-pr)" "AC11 gate: independent_risk $_c takes no partial skip"
done
gate_part "${PART/roles=reviewer,/roles=}" "" 'true, "reviewer": false'
assert_eq "merge" "$(gline verdict)" "AC11 gate: a disabled reviewer need not be named"

# ── AC9: check-approval-sha is unchanged by the key ─────────────────────────
STALE_C="[{\"body\":\"ok\\n<!-- talos:approval sha=$OTHER role=security -->\"},{\"body\":\"ok\\n<!-- talos:approval sha=$SHA role=reviewer -->\"}]"
cas() {  # <flag> : stdout, stderr and exit of check-approval-sha with the current config
  OUT="$(PIPELINE_CONFIG="$CAS_CFG" STUB_PR_HEAD_SHA="$SHA" STUB_PR_LABELS_JSON='[{"name":"security:approved"},{"name":"review:approved"}]' \
    STUB_PR_COMMENTS_JSON="$STALE_C" bash "$VCS" check-approval-sha 9 $1 2>"$SANDBOX/cas.err")"; RC=$?
  printf '%s|%s|%s' "$RC" "$OUT" "$(cat "$SANDBOX/cas.err")"
}
unset GH_QUEUE GH_LINK_QUEUE GH_REST_LOG
CAS_CFG="$SANDBOX/cas-cfg.json"
printf '{"roles": {"adversarial": true}}\n' > "$CAS_CFG"
_off_s="$(cas --stale-list)"; _off_e="$(cas --evidence-list)"
printf '{"roles": {"adversarial": true, "required_when": {"security": ["internal/auth/**"]}}}\n' > "$CAS_CFG"
_on_s="$(cas --stale-list)"; _on_e="$(cas --evidence-list)"
assert_eq "$_off_s" "$_on_s" "AC9 --stale-list prints the same with the key set"
assert_eq "$_off_e" "$_on_e" "AC9 --evidence-list prints the same with the key set"
assert_contains "$_on_s" "stale role=security label=security:approved" "AC9 an approval of a skipped role is still checked against the head SHA"

# ── AC10: the defaults row and the docs ─────────────────────────────────────
assert_contains "$(cat "$TALOS_ROOT/scripts/pipeline-defaults.sh")" "$(printf 'roles.required_when.*\tlist\t\t-\t-\trepo')" "AC10 the defaults table has the repo-only row"
assert_contains "$(cat "$TALOS_ROOT/docs/reference.md")" '| `roles.required_when.*` | list | - | - | repo |' "AC10 the docs config table row is generated from the defaults row"
assert_contains "$(cat "$TALOS_ROOT/scripts/pipeline-defaults.sh")" "$(printf 'roles.independent_risk\tbool\tfalse\t-\t-\trepo')" "AC11 independent_risk is repo-only and off by default"
_docs="$(cat "$TALOS_ROOT/docs/reference.md")"
for _w in "roles.required_when.<role>" "talos:review-roles" "roles-decision-mismatch" "required-roles"; do
  assert_contains "$_docs" "$_w" "AC10 docs/reference.md names $_w"
done

finish
