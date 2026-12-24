#!/usr/bin/env bash
# design.approval: owner -- when the gate holds an issue and when it lets it go:
# off by default, before threat and developer, after a PR exists, with the
# designer off, in a queue with other work, and across a race with the owner.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
. "$TALOS_ROOT/tests/fixtures/design-owner.sh"
use_provider github

# ── off: nothing is read, written or said about the owner ────────────────────
fresh
say_spec
propose session
CFG_APPROVAL=none; write_cfg
reset_log
expect "$DEVELOPER" 'none: a design does not hold the developer'
cut -f1,4 "$CALLS" > "$SANDBOX/none.calls"
assert_eq '0:0' "$(history_reads):$(writes)" 'none: no label history is read and nothing is written'
printf '{"vcs":%s,"comments":{"enabled":false},"issues":{"max_parallel":4},"roles":{"validator":true,"planner":false,"pm":true,"pm_skip_when_spec_present":false,"designer":true},"pipeline":{}}' "$VCS_CFG" > "$PIPELINE_CONFIG"
reset_log
expect "$DEVELOPER" 'unset: a design does not hold the developer'
assert_eq "$(cat "$SANDBOX/none.calls")" "$(cut -f1,4 "$CALLS")" 'unset and none make the same provider calls'
assert_not_contains "$(prompt developer)" 'approved design' 'unset: the developer prompt does not mention an approval'
assert_eq 'pipeline:dev' "$(labels)" 'unset: no design label appears'

# ── config that cannot hold is refused before anything is dispatched ─────────
CFG_APPROVAL=boss; write_cfg
nx
assert_contains "$OUT" 'reason=config-invalid' 'an unknown value stops'
CFG_APPROVAL=owner; VCS_CFG='{"provider":"file","file":{"path":"plan.md"}}'; write_cfg
printf '# Plan\n' > "$SANDBOX/plan.md"
nx
assert_contains "$OUT" 'reason=config-invalid' 'the file provider has no accounts, so owner stops'
use_provider github

# ── the whole way, once ──────────────────────────────────────────────────────
CFG_PIPELINE='{"risk_areas":["login"]}'; write_cfg
fresh
say_spec
expect "$DESIGNER" 'the design comes first'
assert_contains "$(prompt designer)" 'Owner approval required' 'the designer is told who decides'
propose session
finish_designer
assert_eq_ctx '0' "$RC" 'done designer succeeds' "$OUT $(cat "$ERR")"
assert_eq '1:design:review' "$(requests):$(gate_labels)" 'done designer asks for the review and sets design:review'
reset_log
waits design-review 'an undecided design waits for its owner'
waits design-review 'and still waits on the next pass'
assert_eq '0:0' "$(history_reads):$(writes)" 'waiting writes nothing and needs no label history'
OUT="$(prompt developer)"
assert_not_contains "$OUT" 'login --> session' 'an undecided design renders no developer prompt'
label "$OWNER" add design:approved
reset_log
expect "$THREAT" 'approval releases the threat stage'
assert_eq '2:0' "$(history_reads):$(writes)" 'the history is read for the decision and again under the lease'
printf '## Threat model\nNone beyond the session.\n' | bash "$VCS" post-threat-model 22 --body-file - >/dev/null 2>"$ERR" \
  || fail 'post-threat-model' "$(cat "$ERR")"
expect "$DEVELOPER" 'the threat model does not undo the approval'
assert_eq '1' "$(requests)" 'and asks for no second review'
P="$(prompt developer)"
assert_contains "$P" 'Owner-approved design v1' 'the developer is told what was approved'
assert_contains "$P" 'login --> session' 'and gets that design'
export STUB_PR_NUMBER=12 STUB_PR_BODY='Closes #22'
OUT="$(bash "$TN" done developer --issue 22 --pr 12 --verdict PR_OPENED --summary-file - <<<'https://github.com/acme/widget/pull/12' 2>"$ERR")"
unset STUB_PR_NUMBER STUB_PR_BODY
assert_contains "$OUT" 'next=continue' 'the developer hands off its PR'
assert_contains "$(bodies)" 'Owner-approved design v1' 'the PR names the approved design'

# ── a PR that exists is past the gate ────────────────────────────────────────
use_provider github
fresh
asked
collect '[{"n":12,"issue":22,"head":"a4f9","owner":false,"stage":"qa"}]'
reset_log
expect "$DEVELOPER" 'a fix round is not held by an undecided design'
assert_eq '0' "$(history_reads)" 'and does not look at the decision'
collect

# ── what an edit does to an approval ─────────────────────────────────────────
fresh
asked
label "$OWNER" add design:approved
expect "$DEVELOPER" 'setup: approved'
python3 -I - "$STUB_COMMENT_STORE" <<'PY'
import json, sys
items = json.load(open(sys.argv[1]))
spec = [c for c in items if '## Design' in c['body']][-1]
spec['body'] = spec['body'].replace('login --> session', 'login --> admin')
json.dump(items, open(sys.argv[1], 'w'))
PY
waits design-review 'an edited design needs a new approval'
assert_eq '2:design:review' "$(requests):$(gate_labels)" 'it is asked for once more and the old label is gone'

# An attached file is part of the revision, by the hash of its content.
python3 -I -B - "$GS" <<'PY' && pass 'a changed attachment is a changed revision; blank lines are not' || fail 'the revision binds the attachments and the visible text'
import base64, json, sys, zlib
sys.path.insert(0, sys.argv[1])
from talos_design import _revision
def upload(sha):
    f = {'n': sha * 64 + '-a.png', 'u': 'https://x.test/%s-a.png' % (sha * 64), 'i': True, 'w': 1280, 'x': ''}
    return f, '<!-- talos:design-state %s -->' % base64.b64encode(zlib.compress(json.dumps({'p': [f]}).encode())).decode()
def spec(f):
    return '**PM spec:** x\n\n## Design\nkind: ui\n\nDesign v1\n\n![a.png](%s)' % f['u']
(a, na), (b, nb) = upload('a'), upload('b')
one = _revision(spec(a), na)['sha']
assert one != _revision(spec(a).replace('\n\n', '\n'), na)['sha']
assert one != _revision(spec(b), nb)['sha']
assert one != _revision(spec(a).replace('**PM spec:** x', '**PM spec:** y'), na)['sha']
assert one == _revision(spec(a) + '\n\n## Threat model\nNone.', na)['sha']
try:
    _revision(spec(a), nb)
except ValueError:
    pass
else:
    raise AssertionError('an upload the design does not show')
for broken in (spec(a) + '\n\n## Design\nkind: flow\nsecond', spec(a) + '\n\n```\nopen'):
    try:
        _revision(broken, na)
    except ValueError:
        continue
    raise AssertionError('ambiguous boundary accepted')
PY

fresh
say_spec "$SPEC

## Design
kind: flow
one

## Design
kind: flow
two"
expect 'action=wait reason=blocked issue=22 on=issue hint=design' 'two Design sections are nobody'"'"'s consent'
assert_eq '0' "$(requests)" 'and are not put up for review'

# ── designs from elsewhere ───────────────────────────────────────────────────
CFG_DESIGNER=false; write_cfg
fresh
say_spec
expect "$DEVELOPER" 'with the designer off an issue without a design is not held'
fresh
say_spec "$SPEC

$(design session)"
waits design-review 'with the designer off a design in the spec still needs its owner'
label "$OWNER" add design:changes
says "$OWNER" 'Ask for a second factor.'
waits design-disabled 'changes with nobody to make them say so'
CFG_DESIGNER=true; write_cfg
fresh
STUB_ISSUE_BODY="Login flow.

$(design session)"
waits design-review 'a description design requires a review snapshot'
assert_contains "$(bodies)" 'login --> session' 'the owner sees the description being approved'
label "$OWNER" add design:approved
expect "$DEVELOPER" 'the current snapshot can be approved'
STUB_ISSUE_BODY="Login flow.

$(design admin)"
waits design-review 'editing the description requires fresh approval'
assert_eq 2 "$(requests)" 'a second revision has a second request'
STUB_ISSUE_BODY='Login flow.'

# ── holds of other kinds stay what they are ──────────────────────────────────
fresh pipeline:dev pipeline:needs-owner
say_spec
propose session
reset_log
expect 'action=wait reason=owner issue=22 on=issue' 'an open question to the owner answers first'
assert_eq '0:0' "$(requests):$(writes)" 'and the design gate adds nothing to it'

# ── the owner acts between the decision and the lease ────────────────────────
fresh
asked
label "$OWNER" add design:approved
printf '22 %s remove design:approved\n' "$OWNER" > "$SANDBOX/race"
export STUB_DESIGN_RACE="$SANDBOX/race"
waits design-changed 'an approval taken back before the dispatch stops it'
unset STUB_DESIGN_RACE
waits design-review 'the next pass waits for the owner'
label "$OWNER" add design:approved
printf '22 %s remove design:approved\n' "$OWNER" > "$SANDBOX/race"
reset_leases
OUT="$(STUB_DESIGN_RACE="$SANDBOX/race" bash "$TN" next --issue 22 2>"$ERR")"
label "$OWNER" add design:approved
OUT="$OUT|$(bash "$TN" next --issue 22 2>"$ERR")"
assert_eq "action=wait reason=owner issue=22 hint=design-changed|$DEVELOPER" "$OUT" 'the stopped dispatch leaves no lease behind'

# ── one waiting issue does not stop the others ───────────────────────────────
export STUB_COMMENT_STORE_DIR="$SANDBOX/threads"
mkdir -p "$STUB_COMMENT_STORE_DIR"
fresh
rm -f "$STUB_COMMENT_STORE_DIR"/*
state seed 23 pipeline:dev
say_spec
propose session
collect '[]' '[22]'
reset_leases
OUT="$(bash "$TN" next 2>"$ERR")"
assert_eq_ctx 'action=wait reason=owner issue=22 on=issue hint=design-review' "$OUT" 'alone in the queue, the design is what is waited for' "$(cat "$ERR")"
bash "$VCS" comment-issue 23 "$SPEC" >/dev/null 2>&1
collect '[]' '[22,23]'
reset_leases
reset_log
OUT="$(bash "$TN" next 2>"$ERR")"
assert_eq_ctx 'action=dispatch stage=designer issue=23' "$OUT" 'a later issue is worked on while the first waits' "$(cat "$ERR")"
assert_eq '0' "$(writes)" 'and the waiting issue is left alone'
unset STUB_COMMENT_STORE_DIR

finish
