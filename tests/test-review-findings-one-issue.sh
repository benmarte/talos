#!/usr/bin/env bash
# test-review-findings-one-issue.sh -- `done` files no findings issue: neither a
# PRE-EXISTING: nor a FOLLOW-UP: line (#1637) in a review summary is a channel.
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
  read-comments) python3 -I "$d/../list.py" "$d" comments ;;
  create-issue)
    printf '%s\n' "$2" >> "$d/titles" ;;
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
  printf '{"vcs": {"provider": "github"}, "comments": {"enabled": false}%s}' "$roles" > "$PIPELINE_CONFIG"
}
# seed: a findings issue an earlier version filed for this PR is open.
seed() {
  printf 'Review findings from PR #57' > "$STUB_DIR/title"
  printf -- '- (reviewer, pre-existing) old.sh:1\n' > "$STUB_DIR/body"
}
# dn ROLE VERDICT LINE...: run `done` for issue 42 / PR 57 on those summary lines.
dn() {
  local r="$1" v="$2"; shift 2
  printf '%s\n' "$v: 1" '' "$@" > "$SANDBOX/summary.txt"
  DOUT="$(bash "$GS/talos.sh" done "$r" --issue 42 --pr 57 --verdict "$v" --summary-file "$SANDBOX/summary.txt" 2> /dev/null)"
  DRC=$?
}
filed() { cat "$STUB_DIR/titles" 2> /dev/null; }
outcome() { printf '%s %s' "$DRC" "$(printf '%s\n' "$DOUT" | grep '^next=')"; }

for state in none seed; do
  for rv in reviewer:APPROVED reviewer:CHANGES security:CLEAR security:FINDINGS adversarial:CLEAR adversarial:FINDINGS; do
    reset; [ "$state" = none ] || seed
    dn "${rv%%:*}" "${rv#*:}" 'no such line'
    want="$(outcome)"
    reset; [ "$state" = none ] || seed
    dn "${rv%%:*}" "${rv#*:}" 'PRE-EXISTING: a.sh:1 — old one'
    assert_eq "" "$(ls "$STUB_DIR" | grep -e '^titles$' -e '^comment\.')" "AC4 $rv issue=$state: no create-issue and no issue comment"
    assert_eq "$want" "$(outcome)" "AC4 $rv issue=$state: exit status and next= are unchanged"
    assert_not_contains "$DOUT" "followup" "AC4 $rv issue=$state: no follow-up warning"
  done
done

# #1637: a FOLLOW-UP: line is plain text, whatever the old key says.
for key in '' true; do
  for rv in reviewer:APPROVED reviewer:CHANGES security:CLEAR security:FINDINGS adversarial:CLEAR adversarial:FINDINGS; do
    reset $key
    dn "${rv%%:*}" "${rv#*:}" 'FOLLOW-UP: c.sh:3 — note'
    assert_eq "0 " "$DRC $(ls "$STUB_DIR")" "AC2 $rv key=${key:-unset}: no issue, issue comment or PR comment"
  done
done

reset
dn reviewer CHANGES '- [Important] c.sh:3 — pre-existing: an empty list returns the wrong value'
assert_contains "$DOUT" "next=fix-round stage=reviewer" "AC4 a pre-existing: Important finding goes back to the developer"
assert_eq "" "$(filed)" "AC4 no findings issue is filed for it"

tab="$(printf '\t')"
assert_eq "0" "$(grep -c "^roles\.followup_issues${tab}" "$TALOS_ROOT/scripts/pipeline-defaults.sh")" "AC4 roles.followup_issues has no table row"
reset true
warn="$(bash "$TALOS_ROOT/scripts/pipeline-config.sh" vcs.provider 2>&1 > /dev/null)"
assert_contains "$warn" "unknown config key 'roles.followup_issues'" "AC4 a config that still sets it is warned"

finish
