#!/usr/bin/env bash
# test-review-findings-one-issue.sh -- review findings: one issue per PR across
# roles (#1498), and a FOLLOW-UP: line is no channel at all (#1637).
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
  DOUT="$(bash "$GS/talos.sh" done "$r" --issue 42 --pr 57 --verdict "$v" --summary-file "$SANDBOX/summary.txt" 2> /dev/null)"
  DRC=$?
}
filed() { cat "$STUB_DIR/titles" 2> /dev/null; }
bullets() { cat "$STUB_DIR"/body "$STUB_DIR"/comment.* 2> /dev/null | grep '^- '; }
comments() { ls "$STUB_DIR" 2> /dev/null | grep -c '^comment\.'; }

reset
dn reviewer CHANGES 'PRE-EXISTING: a.sh:1 — old one'
# #1637 AC6 names these two in its (covered:) marker, so they sit in a Tests: file.
assert_eq "1" "$(filed | grep -c .)" "AC5 one issue is filed"
assert_eq "Review findings from PR #57" "$(filed)" "AC5 the title names the PR"
dn adversarial FINDINGS 'PRE-EXISTING: A.sh:1  —  Old one' 'PRE-EXISTING: b.sh:2 — old two'
assert_eq "Review findings from PR #57" "$(filed)" "AC1 two roles make one issue for the PR"
assert_eq "1" "$(comments)" "AC1 the second role's new bullets arrive as one comment"
assert_eq "1" "$(bullets | grep -ic 'old one')" "AC1 a bullet the issue holds is not repeated across roles"
assert_eq "- (reviewer, pre-existing) a.sh:1 — old one
- (adversarial, pre-existing) b.sh:2 — old two" "$(bullets)" "AC2 every bullet names its role and kind"

# #1637: a FOLLOW-UP: line is plain text, whatever the old key says.
for key in '' true; do
  for rv in reviewer:APPROVED reviewer:CHANGES security:CLEAR security:FINDINGS adversarial:CLEAR adversarial:FINDINGS; do
    reset $key
    dn "${rv%%:*}" "${rv#*:}" 'FOLLOW-UP: c.sh:3 — note'
    assert_eq "0 " "$DRC $(ls "$STUB_DIR")" "AC2 $rv key=${key:-unset}: no issue, issue comment or PR comment"
  done
done

reset
dn reviewer CHANGES '- [Important] c.sh:3 — an empty list returns the wrong value'
assert_contains "$DOUT" "next=fix-round stage=reviewer" "AC5 an Important finding goes back to the developer"
assert_eq "" "$(filed)" "AC5 no findings issue is filed for it"

# #1642: gitlab and azure number MRs/PRs apart, so the issue needs --work-item.
for p in gitlab azure github; do
  VCS_P="$p" reset
  dn reviewer CHANGES 'PRE-EXISTING: a.sh:1 — old one'
  dn security FINDINGS 'PRE-EXISTING: b.sh:2 — old two'
  want='read-comments 90 --work-item'; [ "$p" != github ] || want='read-comments 90'
  assert_eq "$want" "$(grep ' 90' "$STUB_DIR/reads" 2> /dev/null)" "AC1 $p: the findings issue's comments are read from the issue"
done

# #1501: the cut is on the text, so it does not depend on the role tag.
long="$(printf '0123456789%.0s' {1..29})"
cut="${long:0:269}"
reset
dn reviewer CHANGES "PRE-EXISTING: $long"
dn adversarial FINDINGS "PRE-EXISTING: $long"
assert_eq "1" "$(bullets | grep -c '0123456789')" "AC1 a long line two roles report is one bullet"
assert_eq "0" "$(comments)" "AC1 no comment is posted for it"

reset
dn security FINDINGS "PRE-EXISTING: a$long"
dn adversarial FINDINGS "PRE-EXISTING: b$long"
assert_eq "- (security, pre-existing) a$cut
- (adversarial, pre-existing) b$cut" "$(bullets)" "AC2 the text is cut to 270 bytes whatever the tag"
assert_eq "" "$(bullets | LC_ALL=C awk 'length > 300')" "AC2 no bullet is over 300 bytes"

reset
dn adversarial FINDINGS 'PRE-EXISTING: e.sh:5 — short'
assert_eq "- (adversarial, pre-existing) e.sh:5 — short" "$(bullets)" "AC3 a short line keeps its full text and tag"

tab="$(printf '\t')"
assert_eq "0" "$(grep -c "^roles\.followup_issues${tab}" "$TALOS_ROOT/scripts/pipeline-defaults.sh")" "AC4 roles.followup_issues has no table row"
reset true
warn="$(bash "$TALOS_ROOT/scripts/pipeline-config.sh" vcs.provider 2>&1 > /dev/null)"
assert_contains "$warn" "unknown config key 'roles.followup_issues'" "AC4 a config that still sets it is warned"

finish
