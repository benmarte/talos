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
python3 -I -B - "$GS" <<'PY' && pass 'the revision binds the attachments and the visible text' || fail 'the revision binds the attachments and the visible text'
import base64, json, sys, zlib
sys.path.insert(0, sys.argv[1])
from talos_design import _requested, _revision, _spec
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
THREAT = '\n\n## Threat model\nNone.'
def keeps(rev, body, picture, description=False):
    return _requested(body, picture, (rev['sha'], {'body': rev.get('snapshot', '')}), description) is not None
rev = _revision(spec(a), na)
assert keeps(rev, spec(a) + THREAT, na)
assert keeps(rev, '**Agent:** threat\n\n' + spec(a) + THREAT, na)
for more in ('\n\n## Notes\nx', '\n# Notes', '\n![b](https://x.test/b.png)', '\nkind: ui\nnew', THREAT):
    assert not keeps(rev, spec(a) + THREAT + more, na), more
assert not keeps(rev, spec(a) + '\nMore design.' + THREAT, na)

# A description: every word counts, whatever it quotes.
words = 'Intro.\n\n## Design\nkind: flow\n\nThe label says **PM spec:** here.'
seen = _revision(words, '', True)
assert seen['spec'] == words
assert seen['sha'] != _revision(words.replace('Intro', 'Other'), '', True)['sha']
assert seen['sha'] != _revision(words.replace('kind: flow', 'kind: flow\nmore'), '', True)['sha']
assert _spec('**PM spec:** x\n\n**PM spec:** y') == '**PM spec:** x\n\n**PM spec:** y'
assert _spec('Text.\n\n## Design\nkind: flow\nsay **PM spec:** z').startswith('Text.')
assert keeps(seen, words + THREAT, '', True)
assert keeps(seen, '**PM spec:** ' + words + THREAT, '')
assert not keeps(seen, '**PM spec:** ' + words + ' More.' + THREAT, '')
assert not keeps(seen, '**PM spec:** New scope. ' + words + THREAT, '')
assert not keeps(seen, '**PM spec:** ' + words + THREAT, na)      # a new attachment
assert _revision('An ordinary issue.\n\n```\nopen', '', True) is None

# An example that looks like a threat model hides nothing below it.
for example in ('<pre>\n## Threat model\n</pre>\nVisible %s.', '```\n## Threat model\n```\nVisible %s.'):
    for lead, described in (('', True), ('**PM spec:** ', False)):
        text = lead + 'Intro.\n\n## Design\nkind: flow\n' + example
        rev = _revision(text % 'one', '', described)
        assert 'Visible one.' in rev['design'] and 'Visible one.' in rev['spec']
        assert not keeps(rev, text % 'two', '', described)
        assert keeps(rev, text % 'one' + THREAT, '', described)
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

# ── `talos.sh run`: the first stamp names what the developer was given ───────
# The real driver, prompt, done and provider adapter; only the agent, the open-PR
# list and red-check's verdict are the test's. $HOOK runs while the developer does.
unset TALOS_LEASE_PID
export HOOK="$SANDBOX/agent.hook" D="$SANDBOX/drv" GS VCS STATE_PY OWNER
export STUB_PR_NUMBER=12 STUB_PR_BODY='Closes #22'
# PATCH /issues/comments/<id> carries no thread number. Only PR 12's
# stamp is updated; posts to the issue keep using its numbered store.
export STUB_COMMENT_STORE="$STUB_COMMENT_STORE_DIR/12.json"
mkdir -p "$D"
mv "$GS/pipeline-vcs.sh" "$GS/pipeline-vcs-real.sh"
cat > "$GS/pipeline-vcs.sh" <<'SH'
#!/usr/bin/env bash
if [ "$1" = find-pr ]; then cat "$D/open-prs"; exit 0; fi
exec bash "$(dirname "$0")/pipeline-vcs-real.sh" "$@"
SH
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'SH'
#!/usr/bin/env bash
if [ "$1" = red-check ]; then
  [ ! -f "$D/defer" ] || exit 76
  [ -f "$D/mismatch" ] || exit 0
  printf 'kind-mismatch AC1 want=same\nred-check: MISMATCH 1\n'
  exit 1
fi
exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
SH
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"
cat > "$GS/pipeline-agent.sh" <<'SH'
#!/usr/bin/env bash
case "$1" in --*) exit 0 ;; esac
cat > "$D/prompt"
env > "$D/env"
echo "$1" >> "$D/agents"
. "$HOOK" > "$D/hook.out" 2>&1
cat "$D/message"
SH

live_key() { bash "$VCS" view-issue 22 --spec 2>/dev/null | python3 -I "$GS/pipeline-next.py" spec-key; }
gate_now() { TALOS_DESIGN_REVIEW=owner bash "$VCS" view-issue 22 --spec 2>/dev/null | python3 -I "$GS/talos_design.py" owner-gate 22; }
# approved_issue: an approved design, no PR yet. KEY is its spec's key.
approved_issue() {
  rm -f "$STUB_COMMENT_STORE_DIR"/* "$D"/*
  fresh
  asked
  label "$OWNER" add design:approved
  KEY="$(live_key)"
  : > "$HOOK"
  : > "$D/open-prs"
  printf 'https://github.com/acme/widget/pull/12\nopened\n' > "$D/message"
}
run_dev() {
  reset_leases
  OUT="$(bash "$TN" run --issue 22 --max-iterations 1 2>"$ERR" </dev/null)"
  assert_eq_ctx developer "$(cat "$D/agents" 2>/dev/null)" "$1: the driver ran the developer once" "$OUT $(tail -n 5 "$ERR")"
}
# stamped <label>: PR 12 names the spec and the design of the prompt.
stamped() {
  assert_contains "$(bodies 12)" "spec: key=$KEY" "$1: the stamp has the key of the prompt's spec"
  assert_contains "$(bodies 12)" 'Owner-approved design v1' "$1: the stamp names the design of the prompt"
  assert_not_contains "$OUT" 'spec-stamp-failed' "$1: and nothing is warned"
}
# The owner approves a second revision while the first is being built.
cat > "$SANDBOX/revise.hook" <<'SH'
bash "$VCS" comment-issue 22 "$(cat "$D/newer")"
TALOS_DESIGN_REVIEW=owner bash "$VCS" view-issue 22 --spec > "$D/doc"
python3 -I "$GS/talos_design.py" owner-sync 22 "$D/note" - < "$D/doc"
TALOS_DESIGN_SYNC=1 bash "$VCS" comment-issue 22 --body-file "$D/note"
python3 -I "$STATE_PY" act 22 "$OWNER" remove design:approved
python3 -I "$STATE_PY" act 22 "$OWNER" add design:approved
SH
revised() {
  approved_issue
  printf '%s\n\n%s\n' "${SPEC/valid login/valid admin login}" "$(design admin)" > "$D/newer"
  cp "$SANDBOX/revise.hook" "$HOOK"
}

approved_issue
run_dev 'no race'
stamped 'no race'
assert_contains "$(cat "$D/prompt")" 'login --> session' 'no race: the developer got that design'

approved_issue
printf 'python3 -I "$STATE_PY" act 22 "$OWNER" remove design:approved\n' > "$HOOK"
run_dev 'withdrawn'
assert_not_contains "$(labels)" 'design:approved' 'withdrawn: control, the approval is gone'
stamped 'withdrawn'

revised
run_dev 'revised'
assert_contains "$(gate_now)" 'approved ' 'revised: control, the newer revision is approved'
assert_eq yes "$([ "$(live_key)" != "$KEY" ] && echo yes)" 'revised: control, the latest spec is another one'
stamped 'revised'
assert_not_contains "$(bodies 12)" "spec: key=$(live_key)" 'revised: the spec nobody built is not certified'
for _f in "$OUT" "$(cat "$ERR")" "$(cat "$D/env")" "$(cat "$D/prompt")"; do
  assert_not_contains "$_f" 'talos-stamp' 'revised: the record is in no output, log, prompt or agent environment'
done
collect '[{"n":12,"issue":22,"head":"a4f9","owner":false,"stage":"qa"}]'
expect 'action=dispatch stage=developer reason=spec-changed pr=12 issue=22' 'revised: next routes the newer spec to the developer'

# The report is lost to a rate limit, so the driver records the PR itself.
revised
printf 'printf %s > "$D/open-prs"\n' "'{\"number\": 12}\\n'" >> "$HOOK"
printf 'BLOCKED: rate-limited reset=1\n' > "$D/message"
run_dev 'rate limit'
assert_contains "$OUT" 'reason=rate-limited' 'rate limit: control, the run ends on the wait'
stamped 'rate limit'

# No record: the warning stands, and the approved revision of now is not used.
approved_issue
OUT="$(TALOS_STAMP_PIPE=1 bash "$TN" done developer --issue 22 --pr 12 --verdict PR_OPENED --summary-file - 8</dev/null 2>"$ERR" <<<'https://github.com/acme/widget/pull/12')"
assert_contains "$OUT" 'warn reason=spec-stamp-failed issue=22 pr=12' 'a lost record is warned about'
assert_not_contains "$(bodies 12)" 'spec: key=' 'and nothing is stamped'

# red-check re-posts the spec with a kind flipped: the stamp follows only its own spec.
approved_issue
: > "$D/mismatch"
run_dev 'red-check'
assert_contains "$(bodies)" 'revised by the driver after red-check' 'red-check: control, the spec was re-posted'
assert_contains "$(bodies 12)" "spec: key=$(live_key)" 'red-check: the stamp moves to the re-post of its spec'
assert_contains "$(bodies 12)" 'Owner-approved design v1' 'red-check: flipping a kind keeps the approved design'
revised
: > "$D/mismatch"
run_dev 'red-check on a newer spec'
assert_contains "$(bodies)" 'revised by the driver after red-check' 'red-check on a newer spec: control, it was re-posted'
stamped 'red-check on a newer spec'

# A later process has no dispatch record and the owner has withdrawn approval.
# The existing PR keeps its original provenance; no new decision is made.
CFG_MORE=',"admission":{"verify_slots":1}'
write_cfg
approved_issue
: > "$D/defer"
run_dev 'deferred red-check'
assert_contains "$OUT" 'reason=verify-slot' 'red-check: waits for a slot'
stamped 'before resume'
label "$OWNER" remove design:approved
# The developer hands the issue to the PR on open. A remaining dev label
# would request another developer round instead of resuming QA.
label "$AGENT" remove pipeline:dev
rm "$D/defer"
: > "$D/mismatch"
collect '[{"n":12,"issue":22,"head":"a4f9","owner":false,"stage":"qa"}]'
printf 'BLOCKED: fixture ends after red-check\n' > "$D/message"
reset_leases
OUT="$(bash "$TN" run --issue 22 --max-iterations 1 2>"$ERR" </dev/null)"
assert_eq_ctx yes "$([ "$(live_key)" != "$KEY" ] && echo yes)" 'deferred check re-posts the spec' "$OUT $(tail -n 5 "$ERR")"
assert_file_absent "$SANDBOX/.git/talos-red-owed.12" 'the resumed check is no longer owed'
assert_contains "$(bodies 12)" "spec: key=$(live_key)" 'deferred check stamps the revised spec'
assert_contains "$(bodies 12)" 'Owner-approved design v1' 'deferred check retains the original design after withdrawal'
unset STUB_PR_NUMBER STUB_PR_BODY STUB_COMMENT_STORE_DIR

finish
