# design-provider-lib.sh -- the cases every provider's design gate must pass
# (#1660), for tests/test-design-providers*.sh; source it after design-gate-lib.sh.
# The stubs keep the comments a verb posts but not an issue's labels, so a case
# sets the labels the next read shows, and who set them, and reads the label
# writes from the log. The shape of each provider's history is the one its API
# documents; no case here has run against a live provider.
export PATH="$STUBS_DIR:$PATH"   # each provider's plain stub, not the fake GitHub
A="$(sha a)"
st() { state 22 | python3 -I -c 'import json, sys; s = json.load(sys.stdin); print(" ".join(str(s.get(k, "")) for k in sys.argv[1:]))' "$@"; }
sync() { before; OUT="$(bash "$VCS" design-sync 22 "$@" 2>"$ERR")"; RC=$?; }
# One provider's hooks: p_show <label>... (what the next reads show), p_count
# <text> (comments on the issue that hold it), p_text (all of them), p_writes
# (write calls since `before`), p_logged <text> (a write call that holds it),
# p_break read|login|write on|off, p_reset (no comments, a plain description),
# p_body <text>, p_edited <time>|fail|"" (the description's last edit), p_history,
# p_cfg, P_BAD (a history with an entry that has no time).
# p_labels <label>...: the issue's labels from here on, and the history of how they
# got there: the design labels that were on come off, then the new ones go on, each
# by the owner. P_BY=<login> names somebody else; P_KIND=bot is no person.
# act <login> on|off <label>: one more entry in that history, the labels unchanged.
HISTORY="$SANDBOX/history"   # <time> <login> <kind> on|off <label>
: > "$HISTORY"
export STUB_LABEL_EVENTS="$SANDBOX/events.json"
P_ON=""
act() {
  printf '%s %s %s %s %s\n' "$("$STUBS_DIR/stub-clock")" "$1" "${P_KIND:-user}" "$2" "$3" >> "$HISTORY"
  p_history
}
p_labels() {
  local l
  for l in $P_ON; do act "${P_BY:-owner}" off "$l"; done
  P_ON=""
  for l in "$@"; do case "$l" in [Dd]esign:*) P_ON="$P_ON $l"; act "${P_BY:-owner}" on "$l" ;; esac; done
  p_history
  p_show "$@"
}
# p_history: the provider's own answer for $HISTORY, in $STUB_LABEL_EVENTS (p_event <python>)
p_event() { python3 -I -c 'import json, sys
rows = [l.split(" ", 4) for l in open(sys.argv[1]).read().splitlines()]
exec(sys.argv[2])
json.dump(out, open(sys.argv[3], "w"))' "$HISTORY" "$1" "$STUB_LABEL_EVENTS"; }
LOG="$GH_LOG"
before() { : > "$LOG"; }
p_logged() { grep -cF -- "$1" "$LOG" || true; }
# q_show <text>: a case's text on one line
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
  P_BY=x p_labels pipeline:dev
  sync --stage developer
  assert_eq "0:verdict=go:0:True:owner" "$RC:$OUT:$(p_writes):$(st approved by | tr ' ' ':')" "$ac $p: the approval holds once Talos has taken the labels off, and nothing more is written"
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
  printf 'text\n' > "$SANDBOX/plain.md"
  for args in "create-issue title $SANDBOX/plain.md" "create-pr feat/x title $SANDBOX/plain.md"; do
    before
    # shellcheck disable=SC2086
    OUT="$(TALOS_ROLE=developer bash "$VCS" $args --label Design:Approved 2>&1)"
    assert_contains "1:$OUT" "$?:pipeline-vcs: ${args%% *}: refused inside a stage" "$ac $p: ${args%% *} --label with a design label is refused"
  done
  before
  bash "$VCS" design-labels > /dev/null 2>"$ERR"
  assert_eq "0:$3" "$?:$(p_writes)" "$ac $p: design-labels makes $3 calls"
}

# who <provider> <shape of the later page's failure>: AC76, who may approve
who() {
  local p="$1" h who_
  p_reset
  : > "$HISTORY"; P_ON=""
  p_labels pipeline:dev
  bash "$VCS" comment-issue 22 "$(spec a)" > /dev/null 2>"$ERR"
  h="$(st hash)"
  P_BY=owner p_labels pipeline:dev design:approved
  bash "$VCS" comment-issue 22 "$(review "$h")" > /dev/null 2>"$ERR"
  p_show pipeline:dev design:review design:approved
  sync --stage developer
  assert_eq "0:verdict=wait detail=not-approved:0" "$RC:$OUT:$(p_count "talos:design-approved sha=$h")" "AC76 $p: a \`design:approved\` older than the review of the design does not count"
  assert_contains "$(p_text)" "must be added by" "AC76 $p: and a note says who may approve"
  for who_ in "x:user:Talos's own account, as any stage has" "mallory:user:a person who is not in design.approvers" "owner:bot:an app that acts for an approver"; do
    P_KIND=user p_labels pipeline:dev design:review
    case "$p:$who_" in gitlab:owner:bot:*) continue ;; esac   # GitLab has no such entry: a token is an account of its own
    P_KIND="$(cut -d: -f2 <<< "$who_")" P_BY="${who_%%:*}" p_labels pipeline:dev design:review design:approved
    sync --stage developer
    assert_eq "0:verdict=wait detail=not-approved:0" "$RC:$OUT:$(p_count "talos:design-approved sha=$h")" "AC76 $p: nor does one by ${who_##*:}"
  done
  bash "$VCS" comment-issue 22 "$(approval "$h")" > /dev/null 2>"$ERR"
  P_BY=x p_labels pipeline:dev design:review
  assert_eq "False" "$(st approved)" "AC76 $p: nor a comment by Talos's account that carries the approval marker"
  p_labels pipeline:dev design:review design:approved
  assert_eq "True:owner" "$(st approved by | tr ' ' ':')" "AC76 $p: the approver's own label after the review does"
  cp "$HISTORY" "$SANDBOX/approved.history"
  act mallory off design:approved
  assert_eq "unreadable history-behind" "$(st state why)" "AC76 $p: a history that tells another story than the label on the issue is not believed"
  p_show pipeline:dev design:review
  assert_eq "False" "$(st approved)" "AC76 $p: and anybody may take an approval back"
  cp "$SANDBOX/approved.history" "$HISTORY"; act owner on design:changes; act owner off design:changes; p_show pipeline:dev design:review design:approved
  assert_eq "False" "$(st approved)" "AC76 $p: a change request after the approval ends it, also once it is taken off"
  # a long history: the approval is on the last page
  python3 -I -c 'import sys
for i in range(450): print("2026-01-01T00:00:01Z mallory user %s design:review" % ("on" if i % 2 else "off"))' > "$HISTORY"
  cat "$SANDBOX/approved.history" >> "$HISTORY"; p_history
  assert_eq "True:owner" "$(st approved by | tr ' ' ':')" "AC76 $p: an approval on a later page of the history counts"
  for who_ in $2; do
    export STUB_LABEL_EVENTS_FAIL="${who_%%:*}"; [ "${who_#*:}" = "$who_" ] || export STUB_LABEL_EVENTS_STATUS="${who_#*:}"
    assert_eq "unreadable history-unread" "$(st state why)" "AC76 $p: a page of the history that cannot be read (${who_}) makes the issue wait"
    sync --stage developer
    assert_eq "0:verdict=wait detail=unread why=history-unread:0" "$RC:$OUT:$(p_writes)" "AC76 $p: and nothing is built or written (${who_})"
    unset STUB_LABEL_EVENTS_FAIL STUB_LABEL_EVENTS_STATUS
  done
  printf '%s' "$P_BAD" > "$STUB_LABEL_EVENTS"
  assert_eq "unreadable history-unread" "$(st state why)" "AC76 $p: so does an entry with no time"
  p_history
  APPROVERS='["X"]' p_cfg
  assert_eq "unreadable approver-is-talos" "$(st state why)" "AC76 $p: with Talos's own login as the only approver nothing can be approved"
  APPROVERS='[]' p_cfg
  assert_eq "unreadable approver-unset" "$(st state why)" "AC76 $p: nor with no approver at all"
  p_cfg
  # a design in the description: an edit after the review needs a new one
  p_reset; : > "$HISTORY"; P_ON=""
  p_body "$(spec a)"
  p_labels pipeline:dev
  h="$(st hash)"
  sync
  p_labels pipeline:dev design:review design:approved
  sync --stage developer
  assert_eq "0:verdict=go:body" "$RC:$OUT:$(st where)" "AC76 $p: a design in the description is approved the same way"
  p_edited "$("$STUBS_DIR/stub-clock")"
  P_BY=x p_labels pipeline:dev
  sync --stage developer
  assert_eq "0:verdict=wait detail=review:2" "$RC:$OUT:$(p_count "talos:design-review sha=$h")" "AC76 $p: and an edit of the description after its review needs a new one, whatever the edit was"
  p_edited fail
  assert_eq "unreadable history-unread" "$(st state why)" "AC76 $p: an edit time that cannot be read makes the issue wait"
  p_edited ""
}
