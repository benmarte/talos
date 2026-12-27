"""Compare `talos eval`, `talos throughput` and `talos gates` with the v0.29.0 scripts
on file plans: the harness of go_offline_parity.py, with cases of its own.

    python3 -I -B tests/go_tools_parity.py /absolute/path/to/talos
"""
import importlib.util
import os
from pathlib import Path
import re
import sys
import tempfile

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('go_offline_parity', HERE / 'go_offline_parity.py')
base = importlib.util.module_from_spec(spec)
spec.loader.exec_module(base)
put, SHA = base.put, base.SHA

base.ENTRY.update(eval='pipeline-eval.sh', gates='pipeline-gates.sh')
SCRIPTS = base.SCRIPTS

# The timing records are what an operator would write by hand; the rest is a run.
TIMED = """{"ts":"2020-01-02T00:00:00Z","event":"trial_backlog","issue":7,"eligible_since":"2020-01-01T23:00:00Z"}
{"ts":"2020-01-02T00:00:00Z","event":"stage_start","role":"orchestrator","stage":"developer","issue":7,"run_id":"a","dispatch_id":"1-1"}
{"ts":"2020-01-02T00:10:00Z","event":"developer","role":"developer","issue":7,"pr":19,"run_id":"a","dispatch_id":"1-1","verdict":"PR_OPENED","tokens":1200,"duration_s":600}
{"ts":"2020-01-02T00:20:00Z","event":"ci_timing","issue":7,"pr":19,"queued_at":"2020-01-02T00:11:00Z","started_at":"2020-01-02T00:12:00Z","completed_at":"2020-01-02T00:20:00Z"}
{"ts":"2020-01-02T00:30:00Z","event":"merged","role":"orchestrator","issue":7,"pr":19}
"""
CLEAN = {'id': 'reviewer-pr9', 'role': 'reviewer', 'kind': 'clean', 'pr': 9, 'issue': 7, 'confirmed_by': 'Ann',
         'spec': 'the spec', 'diff': 'diff --git a/a b/a\n'}


def log(text):
    return dict(setup=lambda side: put(side.repo / 'log', text))


def events(text):
    return dict(setup=lambda side: put(side.events, text))


def saved(kind, *items):
    """A setup that puts files in the eval set's folder of cases or of runs."""
    def setup(side):
        folder = side.events.parent / 'eval' / kind
        folder.mkdir(parents=True)
        for name, content in items:
            put(folder / name, content)
    return dict(setup=setup)


def run_file(role, score, alarms):
    return {'role': role, 'cases': 4, 'bugs': 2, 'clean': 2, 'found': score // 50, 'false_alarms': alarms,
            'errors': 0, 'score': score, 'tolerance': 3, 'results': []}


ONE = ('20200101T000000Z-qa.json', run_file('qa', 50, 1))
TWO = ('20200102T000000Z-qa.json', run_file('qa', 100, 0))
DAY = ' --since 2020-01-02T00:00:00Z --until 2020-01-03T00:00:00Z'
BEFORE = ' --baseline-log log --baseline-since 2020-01-01T00:00:00Z --baseline-until 2020-01-02T00:00:00Z'

# (command, exit status, texts the scripts must print, options), as in go_offline_parity.py.
CASES = [
    # A plan has no pull requests, so no gate can be read and none may pass.
    *[(cmd, 1, 'talos-gates: fail unreadable', dict(err='pipeline-gates: ')) for cmd in (
        'gates', 'gates x', 'gates -1', 'gates 9', 'gates 9 --head', 'gates 9 --head abc', 'gates 9 --bogus ' + SHA,
        'gates 9 --head ' + SHA, 'gates 9 --head ' + SHA + ' extra', 'gates --head ' + SHA)],

    *[('eval ' + cmd, 2, '', dict(err=err)) for cmd, err in (
        ('', 'usage: '), ('bogus', 'usage: '), ('candidates x', 'candidates takes no argument'), ('list x', 'list takes no argument'),
        ('add', 'pipeline-eval: '), ('add --pr', '--pr needs a value'), ('add --pr x --issue 7', 'must be a number'),
        ('add --pr 9 --issue 7 --role pm --clean --confirmed-by Ann', 'unknown role pm'),
        ('add --pr 9 --issue 7 --role qa --clean --bug a:1 --confirmed-by Ann', 'pipeline-eval: '),
        ('add --pr 9 --issue 7 --role qa --bug a --confirmed-by Ann', 'pipeline-eval: '),
        ('add --pr 9 --issue 7 --role qa --clean', 'pipeline-eval: '),
        ('run --role pm', 'unknown role pm'), ('run --max-cases', 'needs a value'), ('run --max-cases x', 'must be a number'),
        ('run --bogus', 'unknown argument --bogus'), ('compare a', 'pipeline-eval: '), ('compare', 'pipeline-eval: '),
        ('compare --role qa', 'pipeline-eval: '), ('compare --role pm', 'unknown role pm'))],
    ('eval list', 0, '', {}),
    ('eval run', 0, 'case\tkind\tresult', {}),
    ('eval list', 0, 'reviewer-pr9', saved('cases', ('reviewer-pr9.json', CLEAN))),
    # Both skip a case file that doesn't parse.
    ('eval list', 0, 'confirmed_by', saved('cases', ('reviewer-pr9.json', '{ broken'))),
    ('eval run', 0, 'case\tkind\tresult', saved('cases', ('reviewer-pr9.json', '{ broken'))),
    ('eval run --max-cases 0', 2, '', dict(saved('cases', ('reviewer-pr9.json', CLEAN)), err='pipeline-eval: ')),
    ('eval run --role qa', 0, 'case\tkind\tresult', saved('cases', ('reviewer-pr9.json', CLEAN))),
    ('eval add --pr 9 --issue 7 --role qa --clean --confirmed-by Ann', 1, '', dict(err='pipeline-eval: ')),
    ('eval candidates', 0, '', {}),
    ('eval candidates', 1, '', dict(events(base.EVENTS), err='pipeline-eval: ')),
    ('eval compare', 0, 'score', saved('runs', ONE, TWO)),
    ('eval compare --role qa', 0, 'score', saved('runs', ONE, TWO)),
    ('eval compare', 1, 'score', saved('runs', (ONE[0], TWO[1]), (TWO[0], ONE[1]))),
    ('eval compare', 2, '', dict(saved('runs', ONE), err='pipeline-eval: ')),
    ('eval compare --role reviewer', 2, '', dict(saved('runs', ONE, TWO), err='pipeline-eval: ')),
    ('eval compare', 2, '', dict(saved('runs', ONE, (TWO[0], '{ broken')), err='is not a saved run')),

    *[('throughput report --log log' + rest, 0, '"', log(text)) for text in (TIMED, base.EVENTS, '', 'not-json\n' + TIMED)
      for rest in (DAY, DAY + ' --as-of 2020-01-03T00:15:00Z')],
    ('throughput report --log log' + DAY + ' --as-of 2020-01-02T00:15:00Z', 2, '', dict(log(TIMED), err='need --since')),
    ('throughput report --log log --log log' + DAY, 0, '"', log(TIMED)),
    ('throughput compare --log log' + DAY + BEFORE, 0, '"', log(TIMED)),
    ('throughput compare --log log' + DAY + ' --baseline-since 2020-01-02T12:00:00Z --baseline-until 2020-01-02T13:00:00Z',
     2, '', dict(log(TIMED), err='windows of one log overlap')),
    ('throughput compare --log log' + DAY, 2, '', dict(log(TIMED), err='usage: ')),
    ('throughput compare --log log' + DAY + BEFORE + ' --review nope', 1, '', dict(log(TIMED), err='cannot read the review: nope')),
    *[('throughput ' + cmd, 2, '', dict(log(TIMED), err='usage: ')) for cmd in (
        '', 'bogus', 'report', 'report --log log', 'report --log', 'report --log log' + DAY + ' --bogus',
        'report --log log' + DAY + ' extra')],
    ('throughput report --log nope' + DAY, 1, '', dict(err='no such log: ')),
    ('throughput report --log log --since x --until 2020-01-03T00:00:00Z', 2, '', log(TIMED)),
    ('throughput report --log log --since 2020-01-03T00:00:00Z --until 2020-01-02T00:00:00Z', 2, '', log(TIMED)),
]
shared = base.outcome

# Wording that differs on purpose, whole lines only: a program's own name, its
# usage, and why a plan's pull request couldn't be read. The answers must agree.
OWN = [(re.compile(pattern, re.M), text) for pattern, text in (
    (r'^(?:talos_throughput\.py(?: \w+)?|talos-throughput): error: ', 'throughput: error: '),
    (r"^(throughput: error: )(?:argument verb: )?(invalid choice: 'bogus' ).*$", r'\1\2(<own list>)'),
    (r'^(pipeline-eval: )\S*/eval/runs/(\S+ is not a saved run)$', r'\1\2'),
    (r'^pipeline-gates: usage: .*$', 'pipeline-gates: <own usage>'),
    (r'^pipeline-vcs: unknown verb in file mode: check-approval-sha$', '<unread>'),
    (r'^unreadable answer: unexpected end of JSON input\n'
     r'pipeline-vcs: check-approval-sha: could not fetch PR #9 data$', '<unread>'))]


def outcome(side, case):
    """The shared outcome, plus the eval set's files; both programs' usage texts are their own."""
    result = shared(side, case)
    result['stderr'] = re.sub(r'(?s)(?<![^\n])[Uu]sage: .*?(?=^talos\S* ?\S*: error: |\Z)', 'usage: <own text>\n',
                              result['stderr'], flags=re.M)
    for pattern, text in OWN:
        result['stderr'] = pattern.sub(text, result['stderr'])
    folder = side.events.parent / 'eval'
    result['eval'] = '\n'.join(f'{p.relative_to(folder)}\n{p.read_text()}' for p in sorted(folder.rglob('*.json')))
    return result


def main(binary):
    with tempfile.TemporaryDirectory(prefix='talos-tools-', dir='/tmp') as scratch:
        box = Path(scratch).resolve()
        path = base.tools(box)
        # The report is a Python program with no shell script in front of it.
        shim = box / 'throughput.sh'
        put(shim, f'exec python3 -I "{SCRIPTS}/talos_throughput.py" "$@"\n')
        base.ENTRY['throughput'] = str(shim)
        base.PLANS, base.outcome = CASES, outcome
        count, bad = base.plans(box, path, binary)
    print(f'{count - bad}/{count} comparisons of eval, throughput and gates passed')
    return int(bad != 0)


if __name__ == '__main__':
    os.umask(0o077)
    sys.exit(main(Path(sys.argv[1]).resolve(strict=True)))
