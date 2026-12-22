#!/usr/bin/env bash
# test-design-providers.sh -- design.approval: owner (#1660) on the providers
# other than the `gh` CLI: the read (`design-state`) and the write step
# (`design-sync`) against each provider's own stub.
#   AC72 gitlab   AC73 azure   AC74 github-api   AC75 file
# The stubs keep the comments a verb posts but not an issue's labels, so a case
# sets the labels the next read shows and reads the label writes from the log.
# The whole label flow on GitHub is tests/test-design-label.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
export PATH="$STUBS_DIR:$PATH"   # each provider's plain stub, not the fake GitHub
A="$(sha a)"
st() { state 22 | python3 -I -c 'import json, sys; s = json.load(sys.stdin); print(" ".join(str(s.get(k, "")) for k in sys.argv[1:]))' "$@"; }
sync() { before; OUT="$(bash "$VCS" design-sync 22 "$@" 2>"$ERR")"; RC=$?; }
# One provider's hooks: p_labels <label>... (what the next reads show), p_count
# <text> (comments on the issue that hold it; q_show prints a case's text on one
# line), p_writes (write calls since
# `before`), p_logged <text> (a write call that holds it), p_break
# read|login|write on|off.
p_logged() { grep -cF -- "$1" "$LOG" || true; }
q_show() { python3 -I -c 'import json, sys; print(json.dumps(sys.argv[1]))' "$1"; }

# flow <AC> <provider>: the same cases on that provider
flow() {
  local ac="$1" p="$2" h
  p_labels pipeline:dev
  bash "$VCS" comment-issue 22 "$(spec a)" > /dev/null 2>"$ERR"
  h="$(st hash)"
  assert_eq "design  comment x:64" "$(st state why where author):${#h}" "$ac $p: design-state reads the design from the spec comment"
  assert_eq "$h" "$(st hash)" "$ac $p: and gives the same hash on the next read"
  p_break write on
  sync
  assert_eq "1:verdict=wait detail=write-failed:0" "$RC:$OUT:$(p_count 'talos:design-review')" "$ac $p: a failed write is exit 1 and a wait, with no review posted"
  p_break write off
  sync
  assert_eq "0:verdict=wait detail=review:1" "$RC:$OUT:$(p_count "talos:design-review sha=$h")" "$ac $p: design-sync posts the review of that hash"
  assert_eq "yes" "$([ "$(p_logged design:review)" -ge 1 ] && echo yes || echo no)" "$ac $p: and adds design:review"
  p_labels pipeline:dev design:review
  sync
  assert_eq "0:verdict=wait detail=review:0:1" "$RC:$OUT:$(p_writes):$(p_count 'talos:design-review')" "$ac $p: a second design-sync writes nothing"
  p_break read on
  assert_eq "unreadable read-failed" "$(st state why)" "$ac $p: a failed read is unreadable"
  p_labels pipeline:dev design:review design:approved
  sync --stage developer
  assert_eq "0:verdict=wait detail=unread why=read-failed:0" "$RC:$OUT:$(p_writes)" "$ac $p: and design-sync then waits and writes nothing, design:approved or not"
  p_break read off
  p_break login on
  assert_eq "unreadable" "$(st state)" "$ac $p: a failed login lookup is unreadable"
  p_break login off
  p_labels pipeline:dev design:review Design:Approved
  sync --stage developer
  assert_eq "0:verdict=go:1" "$RC:$OUT:$(p_count "talos:design-approved sha=$h")" "$ac $p: design:approved on the reviewed design records the approval and is a go"
  assert_eq "yes" "$([ "$(p_writes)" -ge 2 ] && echo yes || echo no)" "$ac $p: and the labels come off"
  p_labels pipeline:dev
  sync --stage developer
  assert_eq "0:verdict=go:0:True" "$RC:$OUT:$(p_writes):$(st approved)" "$ac $p: the approval comment holds without the labels, and nothing more is written"
  printf '## Threat model\n- a bad code is refused\n' | bash "$VCS" post-threat-model 22 --body-file - > /dev/null 2>"$ERR"
  assert_eq "0:$h:True" "$?:$(st hash approved | tr ' ' ':')" "$ac $p: the spec the threat stage posts again reads back with the same hash, still approved"
  bash "$VCS" comment-issue 22 "Make the button blue." > /dev/null 2>"$ERR"
  p_labels pipeline:dev design:changes
  sync --stage designer --feedback-file "$SANDBOX/fb.$p"
  assert_eq "0:verdict=go:1" "$RC:$OUT:$(p_count "talos:design-dispatch sha=$h")" "$ac $p: design:changes with a comment is a go for the designer, recorded on the issue"
  assert_contains "$(cat "$SANDBOX/fb.$p" 2>/dev/null)" "Make the button blue." "$ac $p: and the comment is in the designer's prompt"
  before
  OUT="$(TALOS_ROLE=designer bash "$VCS" label-issue 22 --add design:approved 2>&1)"
  assert_eq "1:0" "$?:$(p_writes)" "$ac $p: inside a stage a design label is refused before any call"
  for l in ${4:-}; do
    before
    OUT="$(TALOS_ROLE=designer bash "$VCS" label-issue 22 --add "${l//_/ }" 2>&1)"
    assert_eq "1:0" "$?:$(p_writes)" "$ac $p: and so is \`${l//_/ }\`, which this provider splits into labels"
  done
  before
  OUT="$(TALOS_ROLE=designer bash "$VCS" label-issue 22 --add ui-design:reviewed 2>&1)"
  assert_eq "0" "$?" "$ac $p: a label that only contains such a name is not"
  before
  bash "$VCS" design-labels > /dev/null 2>"$ERR"
  assert_eq "0:$3" "$?:$(p_writes)" "$ac $p: design-labels makes $3 calls"
}

# ── AC72: gitlab ─────────────────────────────────────────────────────────────
PROVIDER_UNDER_TEST=gitlab cfg
export STUB_GITLAB_STATE_DIR="$SANDBOX/gl"
mkdir -p "$STUB_GITLAB_STATE_DIR"
: > "$STUB_GITLAB_STATE_DIR/issue_notes_22"
LOG="$GH_LOG"
p_labels() {
  STUB_GITLAB_ISSUE_VIEW="$(python3 -I -c 'import json, sys
print(json.dumps({"iid": 22, "title": "Login hardening", "description": "Plain body.", "state": "opened", "labels": sys.argv[1:], "web_url": "https://gitlab.com/acme/widget/-/issues/22"}))' "$@")"
  export STUB_GITLAB_ISSUE_VIEW
}
p_count() { grep -cF -- "$1" "$STUB_GITLAB_STATE_DIR/issue_notes_22" || true; }
before() { : > "$GH_LOG"; }
p_writes() { grep -cE '^GLAB (issue (update|note)|label create) ' "$GH_LOG" || true; }
p_break() {
  case "$1:$2" in
    read:on) export STUB_GITLAB_API_FAIL=1 ;; read:off) unset STUB_GITLAB_API_FAIL ;;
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
            '/remove_label ~"design:review"' '/unlabel' '/relabel ~bug' $'Done.\r\n  /LABEL ~design:approved' '/label ~1234'; do
  refused "$text" "a stage's comment with $(q_show "$text") is refused" comment-issue 22
done
refused '/label ~design:approved' "so is one on the merge request" comment-pr 3
refused '/label ~design:approved' "a close summary" close-issue 22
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
for text in '/label ~bug ~ui-design:reviewed' '/unlabel ~bug' 'Type /label ~design:approved to answer.' '/labelled the design:approved box'; do
  before
  OUT="$(TALOS_ROLE=developer bash "$VCS" comment-issue 22 "$text" 2>&1)"
  assert_eq "0:1" "$?:$(posts)" "AC72 gitlab: $(q_show "$text") goes through"
done
before
OUT="$(bash "$VCS" comment-issue 22 '/label ~design:approved' 2>&1)"
assert_eq "0:1" "$?:$(posts)" "AC72 gitlab: outside a stage the quick action is the owner's answer"

# ── AC73: azure ──────────────────────────────────────────────────────────────
printf '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}, "comments": {"enabled": false}, "design": {"approval": "owner"}, "roles": {"designer": true}}' > "$PIPELINE_CONFIG"
export STUB_AZURE_STATE_DIR="$SANDBOX/az" STUB_AZURE_POST_AUTHOR=x STUB_AZURE_WI_COMMENTS='{"comments":[]}'
mkdir -p "$STUB_AZURE_STATE_DIR"
: > "$STUB_AZURE_STATE_DIR/wi_posts"
p_labels() {
  STUB_AZURE_WORKITEM_TAGS="$(printf '%s\n' "$@" | paste -sd';' - | sed 's/;/; /g')"
  STUB_AZURE_WORKITEM_JSON="$(python3 -I -c 'import json, sys
print(json.dumps({"id": 22, "fields": {"System.Title": "Login hardening", "System.Description": "Plain body.", "System.State": "Active", "System.Tags": sys.argv[1]}}))' "$STUB_AZURE_WORKITEM_TAGS")"
  export STUB_AZURE_WORKITEM_TAGS STUB_AZURE_WORKITEM_JSON
}
p_count() { grep -cF -- "$1" "$STUB_AZURE_STATE_DIR/wi_posts" || true; }
p_writes() { grep -c '^AZ BODY: ' "$GH_LOG" || true; }
p_break() {
  case "$1:$2" in
    read:on) export STUB_AZURE_WI_COMMENTS_FAIL=1 ;; read:off) unset STUB_AZURE_WI_COMMENTS_FAIL ;;
    login:on) export STUB_AZURE_ACCOUNT_ERR="Please run 'az login' to setup account." ;; login:off) unset STUB_AZURE_ACCOUNT_ERR ;;
    write:on) export STUB_AZURE_WI_PATCH_FAIL=1 ;; write:off) unset STUB_AZURE_WI_PATCH_FAIL ;;
  esac
}
flow AC73 azure 0 "ui;Design:Approved ui_design:changes ui,design:review"
for ws in $'\v' $'\f' $'\r' $'\t' $'\n'; do
  for op in --add --remove; do
    before
    OUT="$(TALOS_ROLE=designer bash "$VCS" label-issue 22 "$op" "ui${ws}design:approved" 2>&1)"
    assert_eq "1:0" "$?:$(p_writes)" "AC73 azure: a label argument joined with $(q_show "$ws") is refused ($op)"
  done
done
before
OUT="$(TALOS_ROLE=developer bash "$VCS" comment-issue 22 '/label ~design:approved' 2>&1)"
assert_eq "0" "$?" "AC73 azure: a GitLab quick action is only text here"
# The labels are tags, and a tag write replaces the whole list: an owner's tag
# lost to another writer's rewrite is a missing answer, which only waits.
p_labels pipeline:dev design:review
bash "$VCS" comment-issue 22 "$(spec b)" > /dev/null 2>"$ERR"
sync
p_labels pipeline:dev design:review
sync --stage developer
assert_eq "0:verdict=wait detail=review:0" "$RC:$OUT:$(p_count "talos:design-approved sha=$(st hash)")" "AC73 azure: with the owner's tag lost to another tag write the design waits: nothing is built unapproved"
# The description is stored as HTML; the gate reads the markdown its owner wrote.
cp "$PIPELINE_CONFIG" "$SANDBOX/az.json"
az_body() { # <description JSON value>
  STUB_AZURE_WORKITEM_JSON="$(python3 -I -c 'import json, sys
print(json.dumps({"id": 22, "fields": {"System.Title": "Login hardening", "System.Description": json.loads(sys.argv[1]), "System.State": "Active", "System.Tags": sys.argv[2]}}))' "$1" "$STUB_AZURE_WORKITEM_TAGS")"
  export STUB_AZURE_WORKITEM_JSON
}
q() { python3 -I -c 'import json, sys; print(json.dumps(sys.argv[1]))' "$1"; }
hash_of() { printf '%s' "$1" | python3 -I -c 'import hashlib, sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())'; }
: > "$STUB_AZURE_STATE_DIR/wi_posts"
p_labels pipeline:dev
UI="$(hash_of $'## Design\nkind: ui')"
for d in '<div>Login page.</div><h2>Design</h2><p>kind: ui</p>' '<div>Login page.</div><div>## Design</div><div>kind: ui</div>' \
         '<p>Login page.</p><h2><b>Design</b></h2><p>kind:&nbsp;ui</p>' '<div>Login page.</div><div><b>## Design</b></div><div>kind: ui</div>' $'Login page.\n\n## Design\nkind: ui\n'; do
  az_body "$(q "$d")"
  assert_eq "design  body $UI" "$(st state why where hash)" "AC73 azure: the description $(q "$d") holds a design"
done
az_body "$(q '<div>Login page.</div><h2>Design</h2><p>kind: ui</p><pre><code>  a &lt;b&gt;
## not a heading
``` x
</code></pre><p>after</p>')"
assert_eq "design $(hash_of $'## Design\nkind: ui\n````\n  a <b>\n## not a heading\n``` x\n````\nafter')" "$(st state hash)" "AC73 azure: a code block in it stays a fence with its text as it is"
az_body "$(q '<div>Login page.</div><div>No drawing.</div>')"
assert_eq "no-design" "$(st state)" "AC73 azure: a description with no design has none"
az_body 7
assert_eq "unreadable" "$(st state)" "AC73 azure: a description that cannot be converted is unreadable, never no-design"
az_body "$(q '<div>Login page.</div><h2>Design</h2><p>kind: ui</p>')"
sed 's/"designer": true/"designer": false/' "$SANDBOX/az.json" > "$PIPELINE_CONFIG"
printf 'pipeline:dev\n' > "$FH/labels.22"
nx 22
assert_eq "0:$WAIT:1" "$RC:$OUT:$(p_count "talos:design-review sha=$UI")" "AC73 azure: \`next\` puts that design up and does not dispatch the developer"
D="$(bash "$VCS" view-issue 22 --spec | field body)"
assert_eq '<div>Login page.</div><h2>Design</h2><p>kind: ui</p>' "$D" "AC73 azure: \`view-issue --spec\`, which the stages read, is what it was"
# A spec comment is read the same way: a line of the design below a code block
# with a `## ` line in it is approved with the rest.
stored() { python3 -I -c 'import json, sys; print(json.dumps({"text": sys.argv[1]}))' "$1" >> "$STUB_AZURE_STATE_DIR/wi_posts"; }
html_spec() { printf '<p><strong>PM spec:</strong> login</p><p><strong>Tests:</strong> <code>t.sh</code></p><h2>Design</h2><p>kind: flow</p>%s<p>a %s button</p>' "$1" "$2"; }
cp "$SANDBOX/az.json" "$PIPELINE_CONFIG"
i=0
for block in $'<pre><code>a\n## x\n</code></pre>' $'<pre>~~~\n```\n## x</pre>' $'<p>see the heading\n## x in the page</p>' \
             '<p>an &lt;h2&gt; tag</p><blockquote><h2>x</h2></blockquote>' $'<p>one <!-- a note --> ## x</p>'; do
  i=$((i + 1))
  : > "$STUB_AZURE_STATE_DIR/wi_posts"
  stored "$(html_spec "$block" blue)"
  p_labels pipeline:dev; sync
  p_labels pipeline:dev design:review design:approved; sync --stage developer
  assert_eq "0:verdict=go" "$RC:$OUT" "AC73 azure: a design in a spec comment is approved ($i)"
  p_labels pipeline:dev
  printf '## Threat model\n- a bad code is refused\n' | bash "$VCS" post-threat-model 22 --body-file - > /dev/null 2>"$ERR"
  sync --stage developer
  assert_eq "0:verdict=go" "$RC:$OUT" "AC73 azure: and still is when the threat stage has posted that spec again ($i)"
  stored "$(html_spec "$block" red)"
  sync --stage developer
  assert_eq "0:verdict=wait detail=review:2" "$RC:$OUT:$(p_count 'talos:design-review')" "AC73 azure: an edit below its \`## x\` needs a new review ($i)"
done
# A fence typed as text around a code block: which lines it holds cannot be told.
: > "$STUB_AZURE_STATE_DIR/wi_posts"
stored "$(html_spec $'<p>```</p><pre>a\n## x\n</pre>' blue)"
sync
assert_eq "0:verdict=wait detail=unread why=design-unreadable" "$RC:${OUT%% hint=*}" "AC73 azure: a typed fence still open at a code block is unreadable, never a shorter design"
stored "$(html_spec $'<p>```</p><p>b</p><p>```</p><pre>a\n## x\n</pre>' blue)"
sync
assert_contains "$OUT" "detail=review" "AC73 azure: a closed one is read, and the unreadable spec before it no longer matters"
D="$(bash "$VCS" view-issue 22 --spec)"
cfg_none="$(sed 's/"owner"/"none"/' "$PIPELINE_CONFIG")"; printf '%s' "$cfg_none" > "$SANDBOX/az-none.json"
assert_eq "$D" "$(PIPELINE_CONFIG="$SANDBOX/az-none.json" bash "$VCS" view-issue 22 --spec)" "AC73 azure: \`view-issue --spec\` is the same with and without the gate"
assert_not_contains "$D" "gate_body" "AC73 azure: and carries nothing of the gate's"
# post-design: a plain and a nested code block are posted whole
: > "$STUB_AZURE_STATE_DIR/wi_posts"
bash "$VCS" comment-issue 22 "$SPEC" > /dev/null 2>"$ERR"
FENCED=$'## Design\nkind: flow\n```\n## x\n```\n````\n```\n## y\n```\n````\nthe end'
OUT="$(printf '%s' "$FENCED" | TALOS_ROLE=designer bash "$VCS" post-design 22 --body-file - 2>&1)"
assert_eq "0:$(hash_of "$FENCED")" "$?:$(st hash)" "AC73 azure: \`post-design\` posts code blocks without a language, and all of them are in the hash"
# with no PM spec comment the designer posts the spec: checked as it will read
mkdir -p "$SANDBOX/pandoc"
printf '#!/usr/bin/env bash\ncat > /dev/null\nprintf "<p><strong>PM spec:</strong></p><h2>Design</h2><p>kind: flow</p><h2>x</h2><p>a</p>"\n' > "$SANDBOX/pandoc/pandoc"
chmod +x "$SANDBOX/pandoc/pandoc"
: > "$STUB_AZURE_STATE_DIR/wi_posts"
OUT="$(spec a | PATH="$SANDBOX/pandoc:$PATH" TALOS_ROLE=designer bash "$VCS" comment-issue 22 --body-file - 2>&1)"
assert_eq "1:0" "$?:$(p_count 'PM spec')" "AC73 azure: a designer's whole spec that would be stored with a second heading is not posted"
sed 's/"designer": true/"designer": false/' "$SANDBOX/az.json" > "$PIPELINE_CONFIG"
# az names the account, the comments name their author: only case, then another login
printf '%s' "$(sed 's/}$/, "markers": {"verify_authors": false}}/' "$PIPELINE_CONFIG")" > "$PIPELINE_CONFIG"
export STUB_AZURE_POST_AUTHOR=X
p_labels pipeline:dev design:review
: > "$STUB_AZURE_STATE_DIR/wi_posts"
bash "$VCS" comment-issue 22 "$(spec b)" > /dev/null 2>"$ERR"
sync; sync
assert_eq "0:verdict=wait detail=review:1" "$RC:$OUT:$(p_count 'talos:design-review')" "AC73 azure: an author that differs from the login only in case is Talos's own: one review"
export STUB_AZURE_POST_AUTHOR=other@corp.com
: > "$STUB_AZURE_STATE_DIR/wi_posts"
bash "$VCS" comment-issue 22 "$(spec b)" > /dev/null 2>"$ERR"
sync; sync; sync
assert_eq "0:verdict=wait detail=unread why=untrusted-marker hint=set:markers.trusted_authors:1" "$RC:$OUT:$(p_count 'talos:design-review')" "AC73 azure: another login gets one review, then a wait that names markers.trusted_authors"
export STUB_AZURE_POST_AUTHOR=x

# ── AC74: github-api ─────────────────────────────────────────────────────────
PROVIDER_UNDER_TEST=github-api cfg
export GITHUB_TOKEN=stub-token STUB_COMMENT_STORE="$SANDBOX/api-comments.json"
printf '[]' > "$STUB_COMMENT_STORE"
LOG="$CURL_LOG"
API_ISSUE=""
# every call that pops the stub's queue gets the issue (the writes ignore it)
before() { : > "$CURL_LOG"; for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do printf '%s\n' "$API_ISSUE"; done > "$CURL_QUEUE"; }
p_labels() {
  API_ISSUE="$(python3 -I -c 'import json, sys
print(json.dumps({"number": 22, "title": "Login hardening", "body": "Plain body.", "state": "open", "user": {"login": "x"}, "labels": [{"name": l} for l in sys.argv[1:]]}))' "$@")"
  before
}
state() { before; bash "$VCS" design-state "$1" 2>>"$ERR"; }
p_count() { python3 -I -c 'import json, sys; print(sum(sys.argv[2] in c["body"] for c in json.load(open(sys.argv[1]))))' "$STUB_COMMENT_STORE" "$1"; }
p_writes() { awk -F'\t' '$4 != "GET"' "$CURL_LOG" | grep -c . || true; }
p_break() {
  case "$1:$2" in
    read:on) export STUB_COMMENT_READ_FAIL=1 ;; read:off) unset STUB_COMMENT_READ_FAIL ;;
    login:on) export STUB_CURRENT_USER_STATUS=401 ;; login:off) unset STUB_CURRENT_USER_STATUS ;;
    write:on) export STUB_COMMENT_WRITE_FAIL=1 ;; write:off) unset STUB_COMMENT_WRITE_FAIL ;;
  esac
}
flow AC74 github-api 3
assert_eq "$A" "$(st hash)" "AC74 github-api: the hash is the SHA-256 of the section, as with the gh CLI"

# ── AC75: file ───────────────────────────────────────────────────────────────
PROVIDER_UNDER_TEST=file cfg
for verb in design-state design-sync design-labels; do
  OUT="$(bash "$VCS" "$verb" 22 2>&1)"
  assert_eq "2:pipeline-vcs: $verb: not implemented for provider 'file'" "$?:$OUT" "AC75 file: $verb is exit 2 and says the provider has no such verb"
done

finish
