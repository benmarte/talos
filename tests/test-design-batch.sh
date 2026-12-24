#!/usr/bin/env bash
# design.approval: owner -- a batch lead (#22) and the designs of its members
# (#23, #25): what holds the lead back from the developer, what does not, and
# that a read that failed is never taken for "no member" or "no design".
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
. "$TALOS_ROOT/tests/fixtures/design-owner.sh"
use_provider github
CFG_DESIGNER=false; write_cfg

# The real adapter behind a wrapper: it logs the batch reads, fails the read of
# issue FAIL_VIEW, and serves the list LIST_LATER from the second batch read on.
mv "$GS/pipeline-vcs.sh" "$GS/pipeline-vcs-real.sh"
cat > "$GS/pipeline-vcs.sh" <<'EOF'
#!/usr/bin/env bash
if [ "$1" = batch-members ]; then
  [ -z "${LIST_LATER:-}" ] || [ ! -s "$BATCH_LOG" ] || export STUB_ISSUE_LIST="$LIST_LATER"
  echo "$2" >> "$BATCH_LOG"
fi
if [ "$1" = view-issue ] && [ "$2" = "${FAIL_VIEW:-}" ]; then echo 'stub: unreadable' >&2; exit 1; fi
exec bash "$(dirname "$0")/pipeline-vcs-real.sh" "$@"
EOF
export BATCH_LOG="$SANDBOX/batch.log" STUB_COMMENT_STORE_DIR="$SANDBOX/threads"
mkdir -p "$STUB_COMMENT_STORE_DIR"

# list <member>...: the open issues, each one a member of the batch led by #22.
list() {
  python3 -I -c '
import json, sys
print(json.dumps([{"number": int(n), "title": "m", "labels": [{"name": "epic:7"}], "body": "Batched into: #22"}
                  for n in sys.argv[1:]]))' "$@"
}
# batch <member>...: lead 22 with a spec and no design, and these members.
batch() {
  local n
  fresh
  rm -f "$STUB_COMMENT_STORE_DIR"/*
  say_spec
  for n in "$@"; do state seed "$n" pipeline:dev; done
  STUB_ISSUE_LIST="$(list "$@")"
  export STUB_ISSUE_LIST
  : > "$BATCH_LOG"
}
spec_of() { bash "$VCS" comment-issue "$1" "$2" >/dev/null 2>"$ERR" || fail "the spec of #$1 could not be posted" "$(cat "$ERR")"; }
designed() { spec_of "$1" "$SPEC"$'\n\n'"$(design "$2")"; }
# reviewed <member>: its design was put up for review before it joined the batch.
reviewed() { designed "$1" "$2"; bash "$TN" next --issue "$1" >/dev/null 2>"$ERR"; : > "$BATCH_LOG"; }
walk() { reset_leases; OUT="$(bash "$TN" next 2>"$ERR")"; }
HELD='action=wait reason=owner issue=22 on=issue hint=design-member:23'

# ── members without a design, and an unapproved one ──────────────────────────
batch 23
spec_of 23 "$SPEC"
expect "$DEVELOPER" 'a member without a design does not hold the lead'
assert_not_contains "$(prompt developer)" 'Batch member #' 'and adds nothing to the prompt'

batch 23 25
spec_of 25 "$SPEC"
designed 23 session
reset_log
expect "$HELD" 'a member design nobody approved holds the lead, by name'
assert_eq '0' "$(writes)" 'and nothing is written on the member or the lead'
OUT="$(prompt developer)"
assert_contains "$OUT" 'reason=render-failed' 'the developer prompt refuses it too'
assert_not_contains "$OUT" 'login --> session' 'without showing the design'
assert_contains "$(cat "$ERR")" 'Move that design into the spec of #22' 'and says how to go on'
assert_contains "$(cat "$ERR")" 'remove the "Batched into: #22" line from #23' 'or how to unbatch'

# ── it holds only its lead ───────────────────────────────────────────────────
collect '[]' '[22]'
walk
assert_eq_ctx "$HELD" "$OUT" 'alone in the queue, the member is what is waited for' "$(cat "$ERR")"
state seed 24 pipeline:dev
spec_of 24 "$SPEC"
collect '[]' '[22,24]'
walk
assert_eq_ctx 'action=dispatch stage=developer issue=24' "$OUT" 'the walk goes on to the next issue' "$(cat "$ERR")"
collect

# ── both ways out ────────────────────────────────────────────────────────────
spec_of 23 "$SPEC"
expect "$DEVELOPER" 'a member whose design moved away releases the lead'
designed 23 session
expect "$HELD" 'setup: held again'
STUB_ISSUE_LIST="$(list 25)"
expect "$DEVELOPER" 'unbatching the member releases the lead'

# ── an approved member design ────────────────────────────────────────────────
batch 23
reviewed 23 session
expect "$HELD" 'a requested review is no approval'
state act 23 "$OWNER" add design:approved
expect "$DEVELOPER" 'an approved member design releases the lead'
P="$(prompt developer)"
assert_contains "$P" 'Batch member #23:' 'the developer is told whose design it is'
assert_contains "$P" 'login --> session' 'and gets it'
designed 23 admin
expect "$HELD" 'an edited member design is not approved any more'

# ── reads that fail hold the lead ────────────────────────────────────────────
batch 23
spec_of 23 "$SPEC"
STUB_GH_API_FAIL=issues expect 'action=wait reason=owner issue=22 hint=design-members-unread' 'an unreadable membership is not "no members"'
OUT="$(STUB_GH_API_FAIL=issues prompt developer)"
assert_contains "$OUT" 'reason=render-failed' 'nor is it for the prompt'
assert_contains "$(cat "$ERR")" 'the batch members of #22 could not be read' 'which says so'
export FAIL_VIEW=23
expect 'action=wait reason=owner issue=22 hint=design-member-unread:23' 'an unreadable member is not "no design"'
OUT="$(prompt developer)"
assert_contains "$OUT" 'reason=render-failed' 'nor is it for the prompt'
collect '[]' '[22]'
walk
assert_eq_ctx 'action=wait reason=owner issue=22 hint=design-member-unread:23' "$OUT" 'the walk names it when nothing else can start' "$(cat "$ERR")"
state seed 24 pipeline:dev
spec_of 24 "$SPEC"
collect '[]' '[22,24]'
walk
assert_eq_ctx 'action=dispatch stage=developer issue=24' "$OUT" 'and goes on past it' "$(cat "$ERR")"
unset FAIL_VIEW
collect

# ── changes between the decision and the lease ───────────────────────────────
batch 23
reviewed 23 session
state act 23 "$OWNER" add design:approved
printf '23 %s remove design:approved\n' "$OWNER" > "$SANDBOX/race"
STUB_DESIGN_RACE="$SANDBOX/race" waits design-changed 'an approval taken back before the dispatch stops it'
state act 23 "$OWNER" add design:approved
OUT="$(bash "$TN" next --issue 22 2>"$ERR")"
assert_eq_ctx "$DEVELOPER" "$OUT" 'and leaves no lease behind' "$(cat "$ERR")"

batch 25
spec_of 25 "$SPEC"
state seed 23 pipeline:dev
designed 23 session
LIST_LATER="$(list 23 25)"
export LIST_LATER
waits design-changed 'a member that joins before the dispatch stops it'
expect "$HELD" 'and the next pass names it'
unset LIST_LATER

# ── where the gate is off ────────────────────────────────────────────────────
batch 23
designed 23 session
collect '[{"n":12,"issue":22,"head":"a4f9","owner":false,"stage":"qa"}]'
expect "$DEVELOPER" 'a fix round is not held by a member design'
assert_eq '' "$(cat "$BATCH_LOG")" 'and does not read the members'
collect
CFG_APPROVAL=none; write_cfg
expect "$DEVELOPER" 'without the owner gate a member design holds nothing'
prompt developer >/dev/null || fail 'the prompt renders without the owner gate' "$(cat "$ERR")"
assert_eq '' "$(cat "$BATCH_LOG")" 'and the members are not read'

finish
