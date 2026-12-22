#!/usr/bin/env bash
# test-design-providers.sh -- design.approval: owner (#1660) on GitLab, and on the file
# provider, which has no gate:
# the read (`design-state`) and the write step (`design-sync`) against its stub.
#   AC72 the flow and the stage guard   AC75 file   AC76 who may approve
# The cases common to all providers are tests/design-provider-lib.sh; the whole
# label flow on GitHub is tests/test-design-label.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
. "$TALOS_ROOT/tests/design-provider-lib.sh"

# ── AC72: gitlab ─────────────────────────────────────────────────────────────
p_cfg() { PROVIDER_UNDER_TEST=gitlab cfg; }
p_cfg
export STUB_GITLAB_STATE_DIR="$SANDBOX/gl"
mkdir -p "$STUB_GITLAB_STATE_DIR"
: > "$STUB_GITLAB_STATE_DIR/issue_notes_22"
P_BODY="Plain body."
p_show() {
  STUB_GITLAB_ISSUE_VIEW="$(python3 -I -c 'import json, sys
print(json.dumps({"iid": 22, "title": "Login hardening", "description": sys.argv[1], "state": "opened", "labels": sys.argv[2:], "web_url": "https://gitlab.com/acme/widget/-/issues/22"}))' "$P_BODY" "$@")"
  export STUB_GITLAB_ISSUE_VIEW
}
p_history() { p_event 'out = [{"id": i + 1, "user": {"id": 7, "username": who, "name": who}, "created_at": at, "resource_type": "Issue", "resource_id": 1,
        "label": {"id": 3, "name": name}, "action": "add" if on == "on" else "remove"} for i, (at, who, kind, on, name) in enumerate(rows)]'; }
p_reset() { : > "$STUB_GITLAB_STATE_DIR/issue_notes_22"; P_BODY="Plain body."; }
p_body() { P_BODY="$1"; }
p_text() { cat "$STUB_GITLAB_STATE_DIR/issue_notes_22"; }
# the notes also tell when the description was edited; the note after it is no edit
p_edited() {
  case "$1" in
    "") unset STUB_GITLAB_ISSUE_NOTES ;;
    fail) export STUB_GITLAB_ISSUE_NOTES='[{"id": 1, "body": "changed the description", "system": true, "author": {"username": "owner"}}]' ;;
    *) export STUB_GITLAB_ISSUE_NOTES='[{"id": 1, "body": "changed the description", "system": true, "author": {"username": "owner"}, "created_at": "'"$1"'"},
         {"id": 2, "body": "added ~3 label", "system": true, "author": {"username": "owner"}, "created_at": "2027-01-01T00:00:00Z"}]' ;;
  esac
}
P_BAD='[{"id": 1, "user": {"username": "owner"}, "label": {"name": "design:approved"}, "action": "add"}]'
p_count() { grep -cF -- "$1" "$STUB_GITLAB_STATE_DIR/issue_notes_22" || true; }
p_writes() { grep -cE '^GLAB (issue (update|note)|label create) ' "$GH_LOG" || true; }
p_break() {
  case "$1:$2" in
    read:on) export STUB_GITLAB_ISSUE_VIEW_FAIL=1 ;; read:off) unset STUB_GITLAB_ISSUE_VIEW_FAIL ;;
    login:on) export STUB_GITLAB_USER_FAIL=1 ;; login:off) unset STUB_GITLAB_USER_FAIL ;;
    write:on) export STUB_GITLAB_ISSUE_NOTE_FAIL=1 ;; write:off) unset STUB_GITLAB_ISSUE_NOTE_FAIL ;;
  esac
}
flow AC72 gitlab 3 "ui,Design:Approved ui,\"design:approved\" \"Design:Changes\",ui"
assert_eq "$A" "$(st hash)" "AC72 gitlab: the hash is the SHA-256 of the section, as on GitHub"
# only the 409 status is a label that exists, not the number in an address
for c in "1:409/labels: 403 {message: 403 Forbidden}" "0:1/labels: 409 {message: Conflict}"; do
  OUT="$(STUB_GITLAB_LABEL_CREATE_ERR="POST https://gitlab.com/api/v4/projects/${c#*:}" bash "$VCS" design-labels 2>&1)"
  assert_eq "${c%%:*}" "$?" "AC72 gitlab: design-labels on \`${c#*:}\`"
done
# GitLab runs a quick action in a posted text, so one that sets or removes a
# design label is a stage's label write
posts() { grep -cE '^GLAB (issue|mr) (note|create|update) ' "$GH_LOG" || true; }
refused() { # <text> <label> <verb and its arguments before the text...>
  local text="$1" label="$2"
  shift 2
  before
  OUT="$(TALOS_ROLE=developer bash "$VCS" "$@" "$text" 2>&1)"
  assert_eq "1:0" "$?:$(posts)" "AC72 gitlab: $label"
}
for text in '/label ~design:approved' $'Done.\n/labels ~bug ~"Design:Approved"' '/label design:changes' '/unlabel ~design:review' \
            '/remove_label ~"design:review"' '/unlabel' '/relabel ~bug' '/copy_metadata #5' $'Done.\n\n/copy_metadata !3' \
            '/copy_metadata https://gitlab.com/acme/widget/-/issues/5' '/board_move ~"design:approved"' $'Done.\r\n  /LABEL ~design:approved' '/label ~1234'; do
  refused "$text" "a stage's comment with $(q_show "$text") is refused" comment-issue 22
done
refused '/label ~design:approved' "so is one on the merge request" comment-pr 3
refused '/label ~design:approved' "a close summary" close-issue 22
for verb in comment-pr close-issue approve-pr mark-needs-owner; do refused '/copy_metadata #5' "\`/copy_metadata\` in $verb" "$verb" 22; done
printf 'ok\n\n/copy_metadata #5\n' > "$SANDBOX/copy.md"
before
OUT="$(TALOS_ROLE=developer bash "$VCS" upsert-pr-comment 3 --marker qa-evidence --body-file "$SANDBOX/copy.md" 2>&1)"
assert_eq "1:0" "$?:$(posts)" "AC72 gitlab: and in upsert-pr-comment"
refused "$SANDBOX/copy.md" "a new issue's body with it" create-issue "title"
refused "$SANDBOX/copy.md" "a new PR's body with it" create-pr feat/x "title"
printf 'Closes #22\n\n/label ~design:approved\n' > "$SANDBOX/body.md"
refused "$SANDBOX/body.md" "a new PR's body" create-pr feat/x "title"
refused "$SANDBOX/body.md" "a new issue's body" create-issue "title"
before
OUT="$(TALOS_ROLE=developer bash "$VCS" edit-pr-body 3 --body-file "$SANDBOX/body.md" 2>&1)"
assert_eq "1:0" "$?:$(posts)" "AC72 gitlab: a PR body set again"
bash "$VCS" comment-issue 22 "$SPEC"$'\n\n/label ~design:approved' > /dev/null 2>"$ERR"
before
OUT="$(section a | TALOS_ROLE=designer bash "$VCS" post-design 22 --body-file - 2>&1)"
assert_eq "1:0" "$?:$(posts)" "AC72 gitlab: a spec posted again with the quick action in it"
for text in '/label ~bug ~ui-design:reviewed' '/unlabel ~bug' 'Use /copy_metadata #5 for that.' $'/assign @me\n/board_move ~doing' 'Type /label ~design:approved to answer.' '/labelled the design:approved box'; do
  before
  OUT="$(TALOS_ROLE=developer bash "$VCS" comment-issue 22 "$text" 2>&1)"
  assert_eq "0:1" "$?:$(posts)" "AC72 gitlab: $(q_show "$text") goes through"
done
before
OUT="$(bash "$VCS" comment-issue 22 '/label ~design:approved' 2>&1)"
assert_eq "0:1" "$?:$(posts)" "AC72 gitlab: outside a stage the quick action is the owner's answer"
who gitlab "1"

# ── AC75: file ───────────────────────────────────────────────────────────────
PROVIDER_UNDER_TEST=file cfg
for verb in design-state design-sync design-labels design-history; do
  OUT="$(bash "$VCS" "$verb" 22 2>&1)"
  assert_eq "2:pipeline-vcs: $verb: not implemented for provider 'file'" "$?:$OUT" "AC75 file: $verb is exit 2 and says the provider has no such verb"
done

finish
