#!/usr/bin/env bash
# test-review-findings-one-issue.sh -- review findings: one issue per PR across
# roles, and FOLLOW-UP notes stay on the PR unless roles.followup_issues (#1498).
# Stubs only: no GitHub read, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
export TMPDIR="$SANDBOX/tmp"
mkdir -p "$TMPDIR"

# A stubbed pipeline-vcs.sh that keeps one issue (#90), its comments and one
# upserted PR comment per marker between `done` runs.
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2> /dev/null
cat > "$SANDBOX/stub.sh" <<'EOF'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > /dev/null; fi
[ "$n" = "vcs" ] || exit 0
case "$1" in
  current-user) echo owner1 ;;
  list-issues) python3 -I "$d/../list.py" "$d" issues ;;
  read-comments)
    printf '%s\n' "$*" >> "$d/reads"
    python3 -I "$d/../list.py" "$d" comments ;;
  create-issue)
    printf '%s\n' "$2" >> "$d/titles"
    printf '%s' "$2" > "$d/title"
    cat "$3" > "$d/body" ;;
  comment-issue) cat "$4" > "$d/comment.$(ls "$d" | grep -c '^comment\.')" ;;
  upsert-pr-comment)
    printf '%s %s\n' "$2" "$4" >> "$d/upserts"
    cat "$6" > "$d/pr.$4" ;;
esac
exit 0
EOF
cat > "$SANDBOX/list.py" <<'EOF'
import glob, json, os, sys
d, what = sys.argv[1:3]
me = {"login": "owner1"}
read = lambda f: open(f, encoding="utf-8").read()
if what == "issues":
    t = os.path.join(d, "title")
    print(json.dumps([{"number": 90, "title": read(t), "body": read(os.path.join(d, "body")), "author": me}]
                     if os.path.exists(t) else []))
else:
    print(json.dumps({"comments": [{"author": me, "body": read(f)} for f in sorted(glob.glob(d + "/comment.*"))]}))
EOF
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  cp "$SANDBOX/stub.sh" "$GS/$s"
done
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"

# reset [<followup_issues>]
reset() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  local roles=''
  [ -z "${1:-}" ] || roles=", \"roles\": {\"followup_issues\": $1}"
  printf '{"vcs": {"provider": "%s"}, "comments": {"enabled": false}%s}' "${VCS_P:-github}" "$roles" > "$PIPELINE_CONFIG"
}
# dn ROLE VERDICT LINE...: run `done` for issue 42 / PR 57 on those summary lines.
dn() {
  local r="$1" v="$2"; shift 2
  printf '%s\n' "$v: 1" '' "$@" > "$SANDBOX/summary.txt"
  bash "$GS/talos.sh" done "$r" --issue 42 --pr 57 --verdict "$v" --summary-file "$SANDBOX/summary.txt" > /dev/null 2>&1
}
filed() { cat "$STUB_DIR/titles" 2> /dev/null; }
bullets() { cat "$STUB_DIR"/body "$STUB_DIR"/comment.* 2> /dev/null | grep '^- '; }
comments() { ls "$STUB_DIR" 2> /dev/null | grep -c '^comment\.'; }

reset
dn reviewer CHANGES 'PRE-EXISTING: a.sh:1 — old one'
dn adversarial FINDINGS 'PRE-EXISTING: A.sh:1  —  Old one' 'PRE-EXISTING: b.sh:2 — old two'
assert_eq "Review findings from PR #57" "$(filed)" "AC1 two roles make one issue for the PR"
assert_eq "1" "$(comments)" "AC1 the second role's new bullets arrive as one comment"
assert_eq "1" "$(bullets | grep -ic 'old one')" "AC1 a bullet the issue holds is not repeated across roles"
assert_eq "- (reviewer, pre-existing) a.sh:1 — old one
- (adversarial, pre-existing) b.sh:2 — old two" "$(bullets)" "AC2 every bullet names its role and kind"

reset
dn security FINDINGS 'FOLLOW-UP: c.sh:3 — note'
assert_eq "" "$(filed)" "AC3 unset: FOLLOW-UP lines file no issue"
assert_eq "57 followups-security" "$(cat "$STUB_DIR/upserts" 2> /dev/null)" "AC3 one PR comment is upserted"
assert_contains "$(cat "$STUB_DIR/pr.followups-security" 2> /dev/null)" "- (security, follow-up) c.sh:3 — note" "AC3 the comment holds the note"

# The verb is stubbed above, so ask the real one whether it takes each marker.
for r in reviewer security adversarial; do
  printf 'note\n' | bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" --dry-run \
    upsert-pr-comment 57 --marker "followups-$r" --body-file - > /dev/null 2>&1
  assert_eq "0" "$?" "AC3 pipeline-vcs.sh accepts marker followups-$r"
done

# #1642: gitlab and azure number MRs/PRs apart, so the issue needs --work-item.
for p in gitlab azure github; do
  VCS_P="$p" reset
  dn reviewer CHANGES 'PRE-EXISTING: a.sh:1 — old one'
  dn security FINDINGS 'PRE-EXISTING: b.sh:2 — old two'
  want='read-comments 90 --work-item'; [ "$p" != github ] || want='read-comments 90'
  assert_eq "$want" "$(grep ' 90' "$STUB_DIR/reads" 2> /dev/null)" "AC1 $p: the findings issue's comments are read from the issue"
done

reset true
dn reviewer CHANGES 'PRE-EXISTING: a.sh:1 — old one' 'FOLLOW-UP: c.sh:3 — note'
dn security FINDINGS 'FOLLOW-UP: d.sh:4 — other note'
assert_eq "Review findings from PR #57" "$(filed)" "AC4 true: no separate Follow-up issue"
assert_eq "- (reviewer, pre-existing) a.sh:1 — old one
- (reviewer, follow-up) c.sh:3 — note
- (security, follow-up) d.sh:4 — other note" "$(bullets)" "AC4 FOLLOW-UP lines go into the findings issue tagged follow-up"
assert_eq "" "$(cat "$STUB_DIR/upserts" 2> /dev/null)" "AC4 no PR comment"

# #1501: the cut is on the text, so it does not depend on the role tag.
long="$(printf '0123456789%.0s' {1..29})"
cut="${long:0:269}"
reset true
dn reviewer CHANGES "PRE-EXISTING: $long"
dn adversarial FINDINGS "PRE-EXISTING: $long"
assert_eq "1" "$(bullets | grep -c '0123456789')" "AC1 a long line two roles report is one bullet"
assert_eq "0" "$(comments)" "AC1 no comment is posted for it"

reset true
dn security FINDINGS "FOLLOW-UP: a$long"
dn adversarial FINDINGS "PRE-EXISTING: b$long"
assert_eq "- (security, follow-up) a$cut
- (adversarial, pre-existing) b$cut" "$(bullets)" "AC2 the text is cut to 270 bytes whatever the tag"
assert_eq "" "$(bullets | LC_ALL=C awk 'length > 300')" "AC2 no bullet is over 300 bytes"

reset true
dn adversarial FINDINGS 'PRE-EXISTING: e.sh:5 — short'
assert_eq "- (adversarial, pre-existing) e.sh:5 — short" "$(bullets)" "AC3 a short line keeps its full text and tag"

tab="$(printf '\t')"
assert_eq "1" "$(grep -c "^roles\.followup_issues${tab}bool${tab}false${tab}" "$TALOS_ROOT/scripts/pipeline-defaults.sh")" "AC5 roles.followup_issues is a bool defaulting to false"

finish
