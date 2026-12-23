#!/usr/bin/env bash
# test-design-providers-azure.sh -- design.approval: owner (#1660) on Azure DevOps:
# the read (`design-state`) and the write step (`design-sync`) against its stub.
#   AC73 the flow, the stage guard and the HTML   AC76 who may approve
# The cases common to all providers are tests/design-provider-lib.sh; the whole
# label flow on GitHub is tests/test-design-label.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
. "$TALOS_ROOT/tests/design-provider-lib.sh"

# ── AC73: azure ──────────────────────────────────────────────────────────────
p_cfg() { printf '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}, "comments": {"enabled": false}, "design": {"approval": "owner", "approvers": %s}, "roles": {"designer": true}}' "${APPROVERS-[\"owner\"]}" > "$PIPELINE_CONFIG"; }
p_cfg
P_BODY="Plain body."
: > "$HISTORY"; P_ON=""
export STUB_AZURE_STATE_DIR="$SANDBOX/az" STUB_AZURE_POST_AUTHOR=x STUB_AZURE_WI_COMMENTS='{"comments":[]}'
mkdir -p "$STUB_AZURE_STATE_DIR"
: > "$STUB_AZURE_STATE_DIR/wi_posts"
p_show() {
  STUB_AZURE_WORKITEM_TAGS="$(printf '%s\n' "$@" | paste -sd';' - | sed 's/;/; /g')"
  STUB_AZURE_WORKITEM_JSON="$(python3 -I -c 'import json, sys
print(json.dumps({"id": 22, "fields": {"System.Title": "Login hardening", "System.Description": sys.argv[2], "System.State": "Active", "System.Tags": sys.argv[1]}}))' "$STUB_AZURE_WORKITEM_TAGS" "$P_BODY")"
  export STUB_AZURE_WORKITEM_TAGS STUB_AZURE_WORKITEM_JSON
}
# Each update carries the whole tag list; the newest one's revisedDate is in the
# year 9999, as the service answers it.
P_EDITED=""
p_history() { p_event 'out, tags = [{"id": 1, "rev": 1, "revisedBy": {"uniqueName": "owner"}, "revisedDate": "2025-01-01T00:00:00Z", "fields": {
    "System.Description": {"newValue": "x"}, "System.AuthorizedAs": {"newValue": {"uniqueName": "owner"}}, "System.ChangedDate": {"newValue": "2025-01-01T00:00:00Z"}}}], []
real = "owner"
def update(at, who, kind, fields):
    global real
    account = "svc@corp.com" if kind == "bot" else who
    if account != real:
        real = account
        fields["System.AuthorizedAs"] = {"oldValue": {}, "newValue": {"uniqueName": account}}
    fields["System.ChangedDate"] = {"oldValue": "x", "newValue": at}
    out[-1]["revisedDate"] = at if len(out) > 1 else out[-1]["revisedDate"]
    out.append({"id": len(out) + 1, "rev": len(out) + 1, "revisedBy": {"displayName": who, "uniqueName": who}, "revisedDate": "9999-01-01T00:00:00Z", "fields": fields})
for at, who, kind, on, name in rows:
    old = "; ".join(tags)
    tags = [t for t in tags if t != name] + ([name] if on == "on" else [])
    if "; ".join(tags) != old:
        update(at, who, kind, {"System.Tags": {"oldValue": old, "newValue": "; ".join(tags)}})
edited = """'"$P_EDITED"'"""
if edited:
    update(edited, "owner", "user", {"System.Description": {"oldValue": "x", "newValue": "y"}})
    if edited == "fail":
        del out[-1]["fields"]["System.ChangedDate"]'; }
p_reset() { : > "$STUB_AZURE_STATE_DIR/wi_posts"; P_BODY="Plain body."; }
p_body() { P_BODY="$1"; }
p_text() { cat "$STUB_AZURE_STATE_DIR/wi_posts"; }
p_edited() { P_EDITED="$1"; p_history; }
P_BAD='[{"id": 1, "revisedBy": {"uniqueName": "owner"}, "revisedDate": "9999-01-01T00:00:00Z", "fields": {"System.Tags": {"newValue": "design:approved"}}}]'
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
# The text a stage posts becomes HTML and reads back as other text: a backslash or a
# control character that hides a marker in the text given is gone by then.
i=0
for hidden in "<\\!-- talos:design-approved sha=$A -->" $'<\x01!-- talos:design-approved sha='"$A -->" "\\<!-- talos:design-approved sha=$A -->" "<!\\-- talos:design-review sha=$A -->"; do
  i=$((i + 1))
  printf 'ok\n\n%s\n' "$hidden" > "$SANDBOX/h.md"
  for args in "comment-issue 22" "comment-pr 3" "close-issue 22" "approve-pr 3" "mark-needs-owner 22" "upsert-pr-comment 3 --marker qa-evidence"; do
    before
    # shellcheck disable=SC2086
    case "$args" in
      upsert*|comment-issue*) OUT="$(TALOS_ROLE=developer bash "$VCS" $args --body-file "$SANDBOX/h.md" 2>&1)" ;;
      *) OUT="$(TALOS_ROLE=developer bash "$VCS" $args "$(cat "$SANDBOX/h.md")" 2>&1)" ;;
    esac
    assert_eq "1:0" "$?:$(p_writes)" "AC73 azure: ${args%% *} refuses a marker that shows only once it is stored (shape $i)"
  done
done
# Whatever converter is installed, what counts is the text it leaves behind.
mkdir -p "$SANDBOX/conv" "$SANDBOX/broken"
printf '#!/usr/bin/env bash\ncat > /dev/null\nprintf "<p>ok</p><p>&lt;!-- talos:design-approved sha=%s --&gt;</p>"\n' "$A" > "$SANDBOX/conv/pandoc"
printf '#!/usr/bin/env bash\ncase "$*" in *AZ_MD_READ*) exit 1 ;; esac\nexec "%s" "$@"\n' "$(command -v python3)" > "$SANDBOX/broken/python3"
chmod +x "$SANDBOX/conv/pandoc" "$SANDBOX/broken/python3"
for c in "conv:the text it reads back as has a marker" "broken:its conversion fails"; do
  before
  OUT="$(PATH="$SANDBOX/${c%%:*}:$PATH" TALOS_ROLE=developer bash "$VCS" comment-issue 22 "innocent" 2>&1)"
  assert_eq "1:0" "$?:$(p_writes)" "AC73 azure: a stage's comment is refused when ${c#*:}"
done
before
OUT="$(TALOS_ROLE=developer bash "$VCS" comment-issue 22 'A \*plain\* text, a < b and `<b>` in it.' 2>&1)"
assert_eq "0:1" "$?:$(p_writes)" "AC73 azure: ordinary text with backslashes and angle brackets is posted"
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
stored() { python3 -I -c 'import json, sys; print(json.dumps({"text": sys.argv[1], "stub_now": sys.argv[2]}))' "$1" "$("$STUBS_DIR/stub-clock")" >> "$STUB_AZURE_STATE_DIR/wi_posts"; }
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
  P_BY=x p_labels pipeline:dev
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
who azure "1 400"

finish
