#!/usr/bin/env bash
# Synthetic evidence only: no repository, provider, config or runner.
set -u
. "$(dirname "$0")/helpers.sh"
SANDBOX="$(safe_mktemp_dir)" || exit 1
_SANDBOX_OWNER="${BASHPID:-$$}"
trap _sandbox_cleanup EXIT
cd "$SANDBOX" || exit 1

out="$(python3 -I -B - "$TALOS_ROOT/scripts" 2>&1 <<'PY'
from datetime import datetime
import json
from pathlib import Path
import sys

sys.path.insert(0, sys.argv[1])
from talos_quality_report import collect

path = Path('review events.jsonl')
start = datetime.fromisoformat('2026-12-01T00:00:00-05:00')
end = datetime.fromisoformat('2026-12-08T00:00:00-05:00')
args = str(path), 'private/project', start, end
empty, pairs = collect(*args)
assert not pairs and empty['scores'] == empty['merged'] == 0
assert empty['judge_spend']['tokens']['tokens'] is None and empty['recommendations']
path.touch()
assert collect(*args) == (empty, [])

start_ts = '2026-12-01T05:00:00Z'
with path.open('w') as f:
    def emit(event, role='orchestrator', **fields):
        row = dict(ts=start_ts, event=event, role=role, repo='PRIVATE/Project', issue=7, pr=8)
        row.update(fields)
        print(json.dumps(row), file=f)

    print('{PRIVATE\nnull\n' + '[' * 5000 + ']' * 5000, file=f)
    print('x' * 1100000, file=f)
    emit('merged', issue=4, pr=5, ts='2026-12-01T04:59:59.999999Z')
    emit('merged', issue=1, ts=end.isoformat())
    emit('merged', issue=2, ts='2026-12-03T12:00:00')
    emit('merged', issue=3, ts='broken')
    emit('merged', issue=4, repo='private/other')
    emit('merged', issue=5, repo=None)
    emit('merged', 'developer', issue=6)
    for invalid in [True, 1.5, '9', [], 0, -1, 2**64]:
        emit('merged', pr=invalid)
    emit('merged', issue=7, pr=9)
    emit('merged', issue=10, pr=11, ts='2026-12-07T23:59:59.999999-05:00')
    emit('merged', ts='2026-12-08T03:00:00Z')
    emit('merged')  # older duplicate cannot change order
    emit('merged', issue=7, pr=9, ts='2026-12-08T04:00:00Z')
    emit('merged', issue=12, pr=13)

    def grade(**changes):
        fields = dict(scorer='private-rubric', score=0.75, verdict='PRIVATE', summary='PRIVATE',
                      stage='qa', stage_profile='PRIVATE', model='PRIVATE', tokens=999)
        fields['pass'] = True
        fields.update(changes)
        emit('scorer', **fields)

    grade(quality_batch='PRIVATE', judge_tokens=10, judge_input_tokens=5, judge_output_tokens=3,
          judge_cache_write_tokens=2, judge_cache_read_tokens=300)
    grade(score=0.25, judge_tokens=0, **{'pass': False})
    grade(stage=None, pr=9, judge_tokens=True)
    grade(stage='private-custom', issue=88, judge_tokens=-1)
    grade(issue=22, repo='private/other')
    grade(issue=33, repo=None)
    grade(issue=44, ts=end.isoformat())
    for bad in [True, None, -1, 1.01, '0', float('nan'), float('inf')]:
        grade(issue=55, score=bad)
    grade(issue=66, **{'pass': 1})
    grade(issue=77, scorer={})
    grade(issue=99, stage=[])
    emit('stage_complete', 'qa', verdict='PASS', tokens=4)
    emit('qa', 'qa', verdict='FAIL', reason='ci-pending')
    emit('qa', 'qa', verdict='FAIL', summary='FAIL: ci-pending PRIVATE', tokens=0)
    emit('qa', 'qa', verdict='FAIL', summary='FAIL: test failed; PRIVATE ci-pending', tokens=None)
    emit('qa', 'qa', verdict='PASS', source='hand')
    emit('qa', 'qa', verdict='RESTAMP_FAIL', tokens=2)
    emit('hand_note', kind='approval-posted', stage='qa', body='PRIVATE')
    emit('finding_outcome', stage='reviewer', outcome='fixed', cause='spec-gap', finding='PRIVATE:1')
    emit('finding_outcome', stage='reviewer', outcome='wrong', cause='PRIVATE', finding='PRIVATE:2')
    emit('finding_outcome', stage='PRIVATE', outcome='fixed', cause='test-gap')
    emit('finding_outcome', stage={}, outcome='fixed', cause=[])
    emit('finding_outcome', stage='reviewer', outcome=[], cause={})
    emit('finding_outcome', stage='security', outcome='unclassified', cause={})
    emit('qa', 'qa', verdict=[], source='hand')
    emit('stage_complete', ['PRIVATE'], tokens=900)
    dispatch = dict(run_id='PRIVATE', dispatch_id='1')
    for stage in ('reviewer', 'security'):
        emit('finding_outcome', stage=stage, outcome='unresolved', discovery='first',
             head='a'*40, task='b'*64)
    emit('stage_attempt', 'reviewer', **dispatch, verdict='FAIL', attempt_index=1, tokens=11)
    emit('stage_complete', 'reviewer', **dispatch, verdict='PASS', attempt_index=3, tokens=13)
    emit('reviewer', 'reviewer', **dispatch, verdict='CHANGES', tokens=13)
    emit('stage_attempt', 'reviewer', verdict='FAIL', tokens=None)
    emit('stage_complete', 'security', verdict='FAIL', tokens=-3, attempt_index=1)

exclude = set()
r, pairs = collect(*args, exclude=exclude)
assert 'private' not in json.dumps(r, allow_nan=False).lower()
assert pairs == [(10, 11), (7, 9), (7, 8), (12, 13)] and r['merged'] == 4
assert exclude == {(7, 8, 'qa', 'private-rubric'), (88, 8, 'private-custom', 'private-rubric')}
c = r['coverage']
assert (c['skipped_lines'], c['invalid_timestamps'], c['unscoped_events']) == (4, 2, 2)
assert (c['duplicate_merges'], c['invalid_merges']) == (2, 8)
assert (c['scored_merges'], c['unscored_merges'], c['invalid_scores'], c['scores_without_stage']) == (2, 2, 10, 1)
assert r['scores'] == 4 and r['stages']['unattributed']['scores'] == 2
assert r['judge_spend']['tokens'] == dict(events=4, tokens=10, unrecorded=2)
assert r['judge_spend']['cache_read_tokens'] == dict(events=4, tokens=300, unrecorded=3)
qa = r['stages']['qa']
assert (qa['scores'], qa['passed'], qa['mean_score'], qa['pass_rate']) == (2, 1, 0.5, 0.5)
assert (qa['reviews'], qa['blocks'], qa['manual_approvals'], qa['ci_waits']) == (2, 1, 1, 2)
assert qa['spend'] == dict(events=4, tokens=6, unrecorded=1) and qa['unknown_retry_counts'] == 4
reviewer = r['stages']['reviewer']
assert reviewer['spend'] == dict(events=1, tokens=13, unrecorded=0)
assert reviewer['retry_spend'] == dict(events=2, tokens=11, unrecorded=1)
assert reviewer['missing_retry_events'] == 1 and c['unlinked_retries'] == 1
assert r['stages']['security']['spend']['tokens'] is None
s = r['signals']
assert s['confirmed_defects'] is None and s['escaped_defects'] is None
assert (s['review_blocks'], s['runner_failures'], s['hand_notes']) == (2, 1, 1)
assert s['finding_causes'] == {'spec-gap': 1}
assert s['finding_outcomes'] == {'fixed': 1, 'wrong': 1, 'unclassified': 1, 'unresolved': 2}
assert any('pending CI' in tip for tip in r['recommendations'])
assert any('spec-gap' in tip for tip in r['recommendations'])
PY
)"
assert_eq_ctx 0 "$?" 'quality evidence isolates scoped merges, grades, launch gaps and manual signals' "$out"
metrics="$(python3 -I -B -c '
import sys, datetime
sys.path.insert(0,sys.argv[1])
from talos_quality_report import collect
r,_=collect("review events.jsonl","private/project",*[datetime.datetime.fromisoformat(d+"T00:00:00-05:00") for d in ("2026-12-01","2026-12-08")])
c=r.get("convergence",{})
print(c.get("first"),c.get("duplicates"),c.get("successful_issues"),c.get("roles",{}).get("reviewer",{}).get("recorded_tokens"))
' "$TALOS_ROOT/scripts")"
assert_eq '1 1 3 24' "$metrics" 'AC36 deduplicate roles and merges; charge failed launches'
# A PR crosses the window edge: its rounds are the runs after its first one. A
# finding that survives a fix round is a repeat, and a cause on a still-open
# finding is counted once.
window="$(python3 -I -B - "$TALOS_ROOT/scripts" 2>&1 <<'PY'
from datetime import datetime
import json
import sys

sys.path.insert(0, sys.argv[1])
from talos_quality_report import collect

with open('window.jsonl', 'w') as f:
    def emit(event, ts, role='orchestrator', **fields):
        print(json.dumps(dict(ts=ts, event=event, role=role, repo='a/b', issue=1, pr=2, **fields)), file=f)

    def developer(ts, tokens, seconds):
        emit('developer', ts, 'developer', verdict='PR_OPENED', tokens=tokens, duration_s=seconds)

    def finding(ts, head, discovery, outcome='unresolved', **fields):
        emit('finding_outcome', ts, stage='reviewer', head=head * 40, task='c' * 64,
             outcome=outcome, discovery=discovery, **fields)

    developer('2026-11-26T00:00:00Z', 1, 1)
    developer('2026-12-02T00:00:00Z', 8, 5)
    finding('2026-12-02T01:00:00Z', 'a', 'first')
    developer('2026-12-03T00:00:00Z', 2, 7)
    finding('2026-12-03T01:00:00Z', 'b', 'repeat', cause='test-gap', reply='wrong')
    finding('2026-12-03T02:00:00Z', 'b', None, 'unknown', cause='test-gap', reply='wrong')
    finding('2026-12-03T03:00:00Z', 'b', None, 'unreadable')
    emit('merged', '2026-12-04T00:00:00Z')

r, _ = collect('window.jsonl', 'a/b', *[datetime.fromisoformat(d + 'T00:00:00+00:00') for d in ('2026-12-01', '2026-12-08')])
c = r['convergence']
print(c['developer_rounds'], c['developer_rounds_per_success'], c['seconds'], c['seconds_per_success'],
      c['recorded_tokens_per_success'], c['first'], c['repeat'], c['tasks'],
      c['roles']['reviewer']['repeat'], r['signals']['finding_outcomes'], r['signals']['finding_causes'],
      c.get('unreadable_reports'), c['roles']['reviewer'].get('unreadable_reports'))
PY
)"
assert_eq "2 2.0 12 12.0 10.0 1 1 1 1 {'wrong': 1} {'test-gap': 1} 1 1" "$window" 'AC36 rounds across windows, repeats, per-success costs, one cause per finding and unreadable reports'
finish
