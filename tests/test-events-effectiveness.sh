#!/usr/bin/env bash
# Compare only recorded inputs. The offline fixture has no provider, checkout or config.
set -u
. "$(dirname "$0")/helpers.sh"
SANDBOX="$(safe_mktemp_dir)" || exit 1
_SANDBOX_OWNER="${BASHPID:-$$}"
trap _sandbox_cleanup EXIT
cd "$SANDBOX" || exit 1
cp "$TALOS_ROOT/scripts/"{pipeline-events.sh,talos_events.py,talos_outcomes.py} . || exit 1
log='review events.jsonl'
python3 -I - > "$log" <<'PY'
import json


def emit(**fields):
    print(json.dumps(fields))


def gate(n, role, verdict, tokens, **changes):
    fields = dict(issue=10, pr=12, repo='PRIVATE', role=role, event=role,
                  input_sha='a'*40, result_version=1, base_sha='b'*40,
                  spec_key='spec-'+'c'*16, environment_digest='d'*64,
                  policy_digest=('e' if role == 'reviewer' else 'f')*64,
                  dispatch_id=str(n), run_id='r', verdict=verdict, tokens=tokens)
    fields.update(changes)
    emit(**fields)


gate(1, 'reviewer', 'PASS', 11, event='stage_complete', cache_read_tokens=900)
gate(2, 'security', 'CLEAR', 13)
gate(1, 'reviewer', 'CHANGES', 11)
gate(1, 'reviewer', 'CHANGES', 17, run_id='second')
gate(3, 'qa', 'FAIL', 23, reason='ci-pending')
gate(4, 'qa', 'FAIL', None, summary='FAIL: ci-pending PRIVATE')
gate(5, 'qa', 'PASS', 0)
gate(6, 'security', 'RESTAMP_FAIL', 100)
gate(7, 'security', 'FAIL', 19, event='stage_complete')
# A different head, environment, base, spec or PR must not change the matched sample.
gate(8, 'security', 'FINDINGS', 101, input_sha='1'*40)
gate(9, 'security', 'FINDINGS', 101, environment_digest='1'*64)
gate(10, 'security', 'FINDINGS', 101, base_sha='1'*40)
gate(11, 'security', 'FINDINGS', 101, spec_key='spec-'+'1'*16)
gate(12, 'security', 'FINDINGS', 101, pr=13)
gate(13, 'security', 'FINDINGS', 101, issue=11)
# Conflicting identities within a dispatch, and two valid policies for one role.
gate(14, 'security', 'PASS', 999, event='stage_complete')
gate(14, 'security', 'FINDINGS', None, environment_digest='2'*64)
gate(15, 'adversarial', 'CLEAR', 31)
gate(16, 'adversarial', 'FINDINGS', 37, policy_digest='2'*64)
emit(event='reviewer', role='reviewer', issue=10, pr=12, run_id='r', dispatch_id='17',
     input_sha='a'*40, verdict='APPROVED', tokens=43)
emit(event='stage_attempt', issue=10, role='qa', verdict='FAIL', tokens=7)
emit(event='stage_attempt', issue=10, role='qa', verdict='FAIL', tokens=None)
emit(event='usage', issue=10, role='qa', tokens=55)
for stage, pr, line, outcome, note, cause in [
    ('reviewer', 12, 1, 'fixed', 'PRIVATE', None),
    ('reviewer', 12, 1, 'fixed', 'PRIVATE', None),
    ('security', 12, 1, 'fixed', None, 'missed-case'),
    ('security', 12, 2, 'fixed', None, None),
    ('security', 12, 3, 'fixed', 'PRIVATE', 'false-alarm'),
    ('security', 12, 4, 'wrong', 'PRIVATE', 'test-gap'),
    ('reviewer', 13, 1, 'fixed', 'PRIVATE', None),
    ('PRIVATE', 12, 1, 'fixed', 'PRIVATE', None),
]:
    emit(event='finding_outcome', role='orchestrator', issue=10, pr=pr, stage=stage,
         finding='PRIVATE:%s' % line, outcome=outcome, note=note, cause=cause, text='PRIVATE')
for pr in (12, 12, 13):
    emit(event='merged', role='orchestrator', issue=10, pr=pr, repo='PRIVATE')
for n in range(2):
    emit(event='developer', role='developer', issue=10, pr=12, verdict='PR_OPENED')
print('{PRIVATE')
PY
printf '%s\n' '[{"subject":"Revert \"PRIVATE (#12)\" (#19)","date":"2026-11-02"}]' > commits
printf '%s\n' '[{"regresses":12,"date":"2026-11-03"},{"regresses":12,"date":"2026-11-04"},{"regresses":50,"date":"2026-11-05"}]' > regresses
cp "$log" before
report() { bash ./pipeline-events.sh effectiveness --file "$log" "$@"; }
out="$(report --commits commits --regresses regresses --json 2>&1)"
assert_eq_ctx 0 "$?" 'offline comparison with saved provider evidence' "$out"
assert_not_contains "$out" PRIVATE 'no finding, marker, summary, subject, repo or malformed text'
python3 -I - "$out" <<'PY'
import json, sys
r = json.loads(sys.argv[1])
pairs = r['matched_inputs']
assert set(pairs) == {'reviewer/security','qa/reviewer','qa/security'}
p = pairs['reviewer/security']
assert p['tasks'] == 1 and p['both_block'] == p['neither_block'] == 0
assert p['roles']['reviewer'] == dict(only_block=1, repeats=1, events=2, tokens=28, unrecorded=0)
assert p['roles']['security'] == dict(only_block=0, repeats=1, events=2, tokens=32, unrecorded=0)
assert pairs['qa/security']['neither_block'] == 1
assert pairs['qa/security']['roles']['qa']['unrecorded'] == 1
assert r['dispatches']['qa']['waits'] == dict(events=2, tokens=23, unrecorded=1)
assert r['dispatches']['qa']['full_blocks'] == 0 and r['dispatches']['qa']['full_passes'] == 1
assert r['retry_attempts']['qa'] == dict(events=2, tokens=7, unrecorded=1)
assert r['coverage'] == dict(invalid_dispatches=1, invalid_findings=1, mixed_policy_roles=1,
        missing_inputs=1, skipped_lines=1, unjoined=dict(events=3, tokens=55, unrecorded=2))
assert {(x['role'], x['blocks'], x['waits'], x['passes']) for x in r['repeated_signals']} == {
    ('reviewer', 2, 0, 0), ('qa', 0, 2, 1)}
f = r['pr_findings']
assert f['distinct_citations'] == 5 and f['shared_citations'] == 1 and f['marked_fixed'] == 2
assert f['roles']['reviewer']['exclusive_marked_fixed'] == 1
assert f['roles']['security']['marked_fixed'] == 1 and f['roles']['security']['exclusive_marked_fixed'] == 0
assert f['roles']['security']['outcomes'] == {'fixed':3, 'wrong':1} and f['confirmed_defects'] is None
assert r['merged'] == dict(prs=2, missing_developer=1, fix_rounds=1, reverted_prs=1,
                           regressed_prs=1, escape_signal_prs=1, escaped_defects=None)
PY
assert_eq 0 "$?" 'matched roles, overlaps, convergence, retry cost, missing data and deduplicated escape signals'
out="$(report 2>&1)"
assert_not_contains "$out" PRIVATE 'text view also redacts the snapshot'
assert_contains "$out" '"regressed_prs": null' 'no saved evidence means unknown, not zero'
assert_eq '' "$(cmp before "$log" 2>&1)" 'no change to snapshot'
assert_file_absent __pycache__ 'no bytecode written'
printf '%s\n' '[{"regresses":"PRIVATE"}]' > invalid
out="$(report --regresses invalid 2>&1)"
assert_eq 1 "$?" 'bad export cannot be mistaken for an empty period'
assert_not_contains "$out" PRIVATE 'no raw diagnostics from untrusted evidence'
report --file before >/dev/null 2>&1
assert_eq 2 "$?" 'duplicate file argument refused'
printf '%s\n' '{"event":"merged","repo":"other","pr":12,"role":"orchestrator"}' >> "$log"
report --json >/dev/null 2>&1
assert_eq 1 "$?" 'never joins ambiguous issue and PR identities across repositories'
finish
