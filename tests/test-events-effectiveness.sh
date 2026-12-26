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
python3 -I - <<'PY'
import json
for run in ('base', 'candidate'):
    before = run == 'base'
    with open(run, 'w') as f:
        def save(**row):
            print(json.dumps(dict(repo='PRIVATE', run_id=run, **row)), file=f)
        for i in range(1, 7):
            gate = dict(role='qa', issue=i, pr=9, input_sha='a'*40, base_sha='b'*40,
                        dispatch_id=str(i), result_version=1, spec_key='spec-'+'c'*16,
                        environment_digest='d'*64, policy_digest='e'*64)
            if not before and i == 5:
                gate['policy_digest'] = 'f'*64
            save(**gate, event='stage_complete', verdict='FAIL' if i == 2 else 'PASS',
                 tokens=3, duration_s=i)
            if i != 3:
                save(**gate, event='qa', verdict='RESTAMP_PASS' if i == 6 else 'FAIL',
                     reason='ci-pending' if i == 4 else None, tokens=3)
        for i in range(1, 26):
            trial = dict(event='workload_complete', workload_digest='%064x' % i,
                         policy_digest='c'*64, environment_digest='a'*64,
                         verdict='PASS', tokens=10, input_tokens=2, output_tokens=3,
                         cache_write_tokens=5, cache_read_tokens=0, retries=1,
                         subprocesses=4, test_cpu_s=0.25, test_elapsed_s=0.5, api_calls=0,
                         duration_s=i if before else i*2,
                         confirmed_defects={'qa':['PRIVATE','PRIVATE'], 'reviewer':['PRIVATE','other']},
                         regressions=['PRIVATE'], escaped_defects=[])
            if not before:
                if i == 1:
                    trial.update(cache_read_tokens=None, tokens=None, regressions=None, api_calls=False)
                if i == 21:
                    trial['verdict'] = 'FAIL'
                if i == 22:
                    save(**trial)
                if i == 23:
                    trial['policy_digest'] = 'f'*64
                if i == 24:
                    trial['environment_digest'] = 'f'*64
                if i == 25:
                    continue
            save(**trial)
PY
out="$(bash ./pipeline-events.sh effectiveness --file candidate --baseline base --json 2>&1)"
assert_eq_ctx 0 "$?" 'compare valid snapshots with no skipped lines' "$out"
assert_not_contains "$out" PRIVATE 'never disclose inventory IDs or repository'
python3 -I - "$out" <<'PY'
import json, sys
r = json.loads(sys.argv[1])
assert r['coverage']['skipped_lines'] == r['baseline_coverage']['skipped_lines'] == 0
g = r['comparison']['gates']['candidate']
assert g['completions'] == 1 and g['tokens'] == 3 and g['duration_s_p95'] == 1
assert g['confirmed_defects'] is None and g['retries'] is None
w = r['comparison']['workloads']
assert (w['baseline_unmatched_inputs'], w['candidate_unmatched_inputs']) == (5,4)
assert w['trials']['baseline'] == dict(attempted=21, failed=0, tokens=210, unmetered=0, tokens_per_success=10)
assert w['trials']['candidate'] == dict(attempted=21, failed=1, tokens=None, unmetered=1, tokens_per_success=None)
a, b = w['baseline'], w['candidate']
assert a['completions'] == b['completions'] == 20
assert (a['duration_s_p50'], b['duration_s_p95']) == (10.5,38)
assert (a['tokens_per_completion'], a['input_tokens'], a['output_tokens']) == (10,40,60)
assert a['cache_read_tokens'] == 0 and b['cache_write_tokens'] == 100
assert all(b[k] is None for k in ('tokens_per_completion','tokens','cache_read_tokens','regressions','api_calls'))
assert (a['test_cpu_s'],a['test_elapsed_s'],a['subprocesses'],a['retries'],a['api_calls']) == (5,10,80,20,0)
assert (a['confirmed_defects'],a['regressions'],a['escaped_defects']) == (2,1,0)
assert a['by_role'] == {'qa':1,'reviewer':2} and a['exclusive_by_role'] == {'qa':0,'reviewer':1}
PY
assert_eq 0 "$?" 'compare only independent completed pairs and deduplicate adjudicated evidence'
out="$(bash ./pipeline-events.sh effectiveness --file base --baseline base --json)"
python3 -I - "$out" <<'PY'
import json, sys
for group in json.loads(sys.argv[1])['comparison'].values():
    assert group['baseline']['completions'] == 0 and group['baseline']['tokens'] is None
PY
assert_eq 0 "$?" 'identical observations cannot count as independent measurements'

# A candidate that burns most of its tokens failing one input isn't cheaper.
python3 -I - <<'PY'
import json
for name in ('old', 'new', 'all-fail'):
    with open(name, 'w') as f:
        for i in (1,2):
            passed = name == 'old' or (name == 'new' and i == 1)
            print(json.dumps(dict(event='workload_complete', repo='acme/widget', run_id=name,
                                  workload_digest=str(i)*64, environment_digest='b'*64, policy_digest='c'*64,
                                  verdict='PASS' if passed else 'FAIL', tokens=5 if passed else 95)), file=f)
PY
for side in new all-fail; do
  out="$(bash ./pipeline-events.sh effectiveness --file "$side" --baseline old --json)"
  python3 -I - "$out" "$side" <<'PY'
import json, sys
w = json.loads(sys.argv[1])['comparison']['workloads']
b = w['trials']['candidate']
assert b['attempted'] == 2 and w['trials']['baseline']['tokens_per_success'] == 5
if sys.argv[2] == 'new':
    assert b['failed'] == 1 and b['tokens_per_success'] == 100 and w['candidate']['tokens_per_completion'] == 5
else:
    assert b['failed'] == 2 and b['tokens'] == 190 and b['tokens_per_success'] is None
PY
  assert_eq 0 "$?" "$side: failed work counts against cost per success without becoming a completion"
done

# Same input and policy on both sides. The first trial is complete; no
# contradictory, interrupted or repeated evidence can become a cheap success.
python3 -I - <<'PY'
import json

for run in ('reference', 'indexed', 'unknown', 'gap'):
    with open(run, 'w') as f:
        for i in range(1, 9) if run in ('reference', 'indexed') else (1,):
            def emit(event, **fields):
                row = dict(repo='PRIVATE', run_id=run, dispatch_id=str(i), issue=i, pr=9,
                           role='qa', input_sha='a'*40, result_version=1, base_sha='b'*40,
                           spec_key='spec-'+'c'*16, environment_digest='d'*64, policy_digest='e'*64)
                row.update(event=event, **fields)
                print(json.dumps(row), file=f)

            def receipt(state, **changes):
                fields = dict(role='orchestrator', stage='qa', state=state, **judgment)
                fields.update(changes)
                emit('stage_effect', **fields)

            judgment = dict(effect='approval', result_digest='f'*64)
            final = dict(tokens=7, input_tokens=2, output_tokens=3, cache_write_tokens=2,
                         cache_read_tokens=11, tool_uses=1, duration_s=9)
            if run == 'reference' or i != 1:
                final['attempt_index'] = 1
            else:
                # Even a legacy retry with the same run+dispatch is unlinked.
                emit('stage_attempt', attempt=1, verdict='FAIL', tokens=999)
                emit('stage_attempt', attempt=1, attempt_index=1, verdict='FAIL',
                     tokens=None if run == 'unknown' else 6, input_tokens=3, output_tokens=2,
                     cache_write_tokens=1, cache_read_tokens=4, tool_uses=2, duration_s=80)
                final['attempt_index'] = 3 if run == 'gap' else 2
                emit('security', role='security', dispatch_id='100', verdict='CLEAR', tokens=8)
            if run == 'indexed' and i == 2:
                for _ in range(2):
                    emit('stage_attempt', attempt_index=1, verdict='FAIL', tokens=99)
                final['attempt_index'] = 2
            emit('stage_complete', verdict='PASS', **final)
            if run != 'indexed' or i not in (5, 6):
                receipt('started')
            if run != 'indexed' or i not in (4, 5, 8):
                if run == 'indexed' and i == 7:
                    receipt('applied', result_digest='0'*64)
                else:
                    receipt('failed' if run == 'indexed' and i == 3 else 'applied')
            emit('qa', verdict='PASS', tokens=7, **judgment)
            if run == 'indexed' and i == 8:
                receipt('applied')
PY
for trial in indexed unknown gap; do
  out="$(bash ./pipeline-events.sh effectiveness --file "$trial" --baseline reference --json 2>&1)"
  assert_eq_ctx 0 "$?" "$trial comparison remains offline" "$out"
  python3 -I - "$trial" "$out" <<'PY'
import json, sys
trial, r = sys.argv[1], json.loads(sys.argv[2])
gates = r['comparison']['gates']
a, b = gates['baseline'], gates['candidate']
assert a['completions'] == b['completions'] == 1
assert a['tokens'] == 7 and a['retries'] == 0 and a['duration_s'] == 9
assert b['duration_s'] == b['duration_s_p95'] == 9
assert r['dispatches']['qa']['full_passes'] == 1
assert r['retry_attempts']['qa']['events'] == 2
assert r['coverage']['unjoined']['events'] == 0
paired = r['matched_inputs']['qa/security']['roles']['qa']
if trial == 'indexed':
    assert r['coverage']['invalid_dispatches'] == 2
    assert r['dispatches']['qa']['tokens'] == 42 and r['retry_attempts']['qa']['tokens'] == 1005
    assert b['tokens'] == b['tokens_per_completion'] == paired['tokens'] == 13
    assert (b['input_tokens'], b['output_tokens'], b['tool_uses'], b['retries']) == (5, 5, 3, 1)
    assert (b['cache_write_tokens'], b['cache_read_tokens']) == (3, 15)
else:
    assert b['tokens'] is b['tokens_per_completion'] is paired['tokens'] is None
    assert paired['unrecorded'] == 1
    if trial == 'unknown':
        assert b['input_tokens'] == 5 and b['tool_uses'] == 3 and b['retries'] == 1
        assert r['retry_attempts']['qa']['unrecorded'] == 1
    else:
        assert b['input_tokens'] is b['tool_uses'] is b['cache_read_tokens'] is None
PY
  assert_eq 0 "$?" "$trial: join each launch once and require completed effects"
done
finish
