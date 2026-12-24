"""Offline E5 comparison: python3 -IB tests/fixtures/role-pilot.py [--profiles].

Replay fixed issue and PR snapshots, not a run loop. Only the explicitly
nominated routine issue tries combined authoring. Neither arm owns another
role's approval. There are no model results, cost estimates or merge actions.
"""
import argparse
import importlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
SCRIPTS = ROOT / 'scripts'
STUBS = ROOT / 'tests/stubs'
HEAD = 'a' * 40
BODY = '## Acceptance criteria\n- [ ] AC1 (test) Show zero for an empty cart.'
SPEC = '''**PM spec:** Empty cart count
**Goal:** Show zero instead of a blank count.
## Acceptance criteria
- [ ] AC1 (test) An empty cart shows 0 in `tests/test-cart.sh`.
**Tests:** `tests/test-cart.sh`
**Files likely to change:** `web/cart.js`, `tests/test-cart.sh`
**Branch name:** `fix/issue-42-empty-cart`
**PR target:** main
**Out of scope:** Cart storage and checkout.
**Same defect elsewhere:** none'''
# Identical policy in both arms. Only the existing resolver can decide that
# the head needs no specialist; a routine issue is not a waiver on its PR.
POLICY = {
    'vcs': {'provider': 'github', 'repo': 'acme/widget'}, 'base_branch': 'main',
    'pr': {'draft': True, 'ready_gate': 'qa-local'},
    'pipeline': {'risk_areas': ['auth'], 'stage_when': {'designer': ['labels:design']}},
    'roles': {'planner': True, 'designer': True, 'adversarial': True,
              'pm_skip_when_spec_present': True, 'docs_mode': 'auto',
              'required_when': {'security': ['internal/auth/**'], 'adversarial': ['**/migrations/**']}},
}


def run(*args, data='', check=True, env=None):
    return subprocess.run(args, input=data, text=True, stdout=subprocess.PIPE, check=check, env=env)


def script(name, *args, **kwargs):
    return run('bash', SCRIPTS / name, *args, **kwargs).stdout.strip()


def profile(role):
    return Path(script('pipeline-agent.sh', '--resolve-profile', role)).resolve(strict=True)


def overrides():
    # Keep the shipped procedures, NOT PM's label transition, design review
    # authority or final answer. Refuse to compose if those boundaries change.
    pm = profile('pm').read_text()
    requirements = pm[pm.index('**Skill:**'):pm.index('If refused too, post anyway:')]
    validator = profile('validator').read_text()
    before, final = validator.split('Final message:', 1)
    return {
        'validator': before + '''
Only after CONFIRMED and a successful verdict post on this nominated routine
issue, draft a separate PM spec comment using the rules below. Do not combine
it with the verdict. For uncertainty, an epic, batch, design, risk, missing
information or any check failure, leave specification to PM. Never create
spec:ready or pipeline:dev. Keep the validator verdict and confirmed state.
''' + requirements + '''
Only on success, post the checked draft with comment-issue <N> --body-file -
using a fresh quoted heredoc. Report failed writes. The router must still
check has-spec and spec-usable; only it may skip PM. Never approve a design.

Final message:''' + final,
        'developer': profile('developer').read_text() + '''
Before verification, update README, user docs, configuration examples and
CHANGELOG for affected behavior in this PR, or explain why no docs change is
needed. Never stamp docs:done. The docs gate and any docs review still run.
''',
        'reviewer': profile('reviewer').read_text() + '''
In the same review also trace input validation, injection, authorization and
tenant boundaries, secret handling, deserialization, traversal, SSRF and
dependency risk. Report concrete security defects as Important under your
reviewer verdict. Give quality and security evidence on this head. Return
only reviewer judgments; never submit security, adversarial, docs or QA
answers or approvals, even when the specialist is not required.
''',
    }


def identity(stage):
    path = profile(stage)
    if path.parent == Path.cwd() / '.agents/talos/agents':
        return stage + '[pilot]'
    if path.parent != ROOT / 'agents':
        raise ValueError('unexpected profile source: ' + str(path))
    return stage


def issue(label, *extra):
    os.environ['STUB_ISSUE_LABELS_JSON'] = json.dumps([{'name': l} for l in (label, *extra)])
    line = run(sys.executable, '-IB', SCRIPTS / 'pipeline-next.py', 'issue-side', 'state.json',
               '--issue', '42', '--vcs', SCRIPTS / 'pipeline-vcs.sh', '--pm-skip',
               str(POLICY['roles']['pm_skip_when_spec_present']).lower(), '--risk-areas',
               '\n'.join(POLICY['pipeline']['risk_areas'])).stdout.strip()
    if not line.startswith('action=dispatch stage='):
        raise ValueError(line)
    return identity(line.split()[1].split('=')[1])


def triage(verdict, draft):
    # Replay the two separate outputs of one validator dispatch. No ownership
    # label is manufactured. The original body qualifies for has-spec but has
    # no Tests mapping, so even a missing post goes back through PM repair.
    if verdict == 'CONFIRMED' and draft:
        fields = ('Goal', 'Files likely to change', 'PR target', 'Out of scope', 'Same defect elsewhere')
        complete = (draft.startswith('**PM spec:** ')
                    and all(re.search(r'^\*\*' + f + r':\*\* +\S', draft, re.M) for f in fields)
                    and re.search(r'^\*\*Branch name:\*\* `(?:fix|feat)/issue-42-[a-z0-9-]+`$', draft, re.M)
                    and re.search(r'^- \[ \] AC1 \((test|same: .+|covered: .+|prose: .+)\) \S', draft, re.M))
        if complete and not run('bash', SCRIPTS / 'pipeline-criteria.sh', 'spec-check', '-',
                                data=draft, check=False).returncode:
            posted = run('bash', SCRIPTS / 'pipeline-vcs.sh', 'comment-issue', '42', '--body-file', '-',
                         data=draft, check=False)
            if posted.returncode:
                print('spec post failed; retaining PM route', file=sys.stderr)
    done = script('talos.sh', 'done', 'validator', '--issue', '42', '--verdict', verdict,
                  '--summary-file', '-', data=verdict + ': fixture evidence\n')
    if verdict != 'CONFIRMED' or 'next=continue' not in done.splitlines():
        return done.splitlines()[-1]
    return issue('pipeline:confirmed')


def pr(router, files, head=HEAD, *, after_labels=()):
    # Read pending identities from one real head-bound routing decision, not
    # a made-up series of successful judgments. Only docs-gate can stamp here.
    os.environ.update(STUB_PR_FILES=files, STUB_GH_API_FAIL='pr-files' if not files else '')
    store = Path(os.environ['STUB_COMMENT_STORE'])
    store.write_text('[]')
    router._start_read_phase()
    first = router.next_stage(9, set(), set(), router.flow().order(router.PR_STAGES), waiver_head=head)
    pending = router.open_roles[9]
    if first != 'docs':
        raise ValueError('expected draft docs gate, got ' + first)
    if head != HEAD:
        # Inspect the stale specialist decision only. Never ask the docs
        # gate to stamp the provider's different revision for this snapshot.
        return 'pending=' + ','.join(map(identity, pending))
    # The gh fixture persists comments but not labels. Supply the PR's
    # read-back state only to the gate and require the actual label POST too.
    log = Path(os.environ['GH_LOG'])
    log.write_text('')
    labels = json.dumps([{'name': label} for label in after_labels])
    docs = script('talos.sh', 'docs-gate', '9', '--issue', '42',
                  env=dict(os.environ, STUB_PR_LABELS_JSON=labels)).split()
    if docs[:2] == ['docs=skip', 'reason=no-docs-paths']:
        if not any(' -X POST ' in line and '/issues/9/labels payload=' in line
                   and 'docs:done' in json.loads(line.split(' payload=', 1)[1])['labels']
                   for line in log.read_text().splitlines()):
            raise ValueError('docs skip without applying docs:done')
        if not any('sha=' + HEAD + ' role=docs -->' in c['body'] for c in json.loads(store.read_text())):
            raise ValueError('docs skip without a current stamp')
        pending = [r for r in pending if r != 'docs']
    elif docs[0] != 'docs=dispatch':
        raise ValueError(docs)
    return docs[1] + ' pending=' + ','.join(map(identity, pending))


def reviewer_boundary():
    # A valid reviewer judgment cannot also count as an independent judgment.
    dispatch = 'reviewer-9'
    result = dict(version=1, role='reviewer', dispatch=dispatch, head=HEAD, verdict='APPROVED',
                  summary='Count and input boundaries checked', evidence=[
                      f'Coverage {HEAD} | behavior=cart.js:3 zero | callers=app.js:5 renders'
                      ' | boundary=cart.js:2 integers | edges=cart.js:4 empty'])
    Path('review.json').write_text(json.dumps(result))
    for role in ('reviewer', 'security', 'adversarial', 'qa', 'docs'):
        proc = subprocess.run([sys.executable, '-IB', SCRIPTS / 'talos_result.py', 'validate',
                               role, 'APPROVED', 'review.json', 'verdict', 'Reviewer'],
                              env=dict(os.environ, TALOS_DISPATCH_ID=dispatch, TALOS_DISPATCH_SHA=HEAD,
                                       TALOS_RESULT_CONTEXT='fixture'), capture_output=True)
        if not proc.returncode:
            print('reviewer judgment accepted as', role)


def compare(show_profiles):
    sys.path.insert(0, str(SCRIPTS))
    router = importlib.import_module('pipeline-next')
    router.opts = {'vcs': str(SCRIPTS / 'pipeline-vcs.sh'), 'pr-draft': str(POLICY['pr']['draft']).lower(),
                   'ready-gate': POLICY['pr']['ready_gate']}
    router.listed_draft[9] = POLICY['pr']['draft']
    path = Path('.agents/talos/agents')
    path.mkdir(parents=True)
    profiles = overrides()
    if show_profiles:
        print(json.dumps(profiles, indent=2))
        return
    store = Path(os.environ['STUB_COMMENT_STORE'])
    for arm in ('baseline', 'pilot'):
        if arm == 'pilot':
            for role, body in profiles.items():
                (path / (role + '.md')).write_text(body)
        store.write_text('[]')
        ready = issue('pipeline:ready')
        following = triage('CONFIRMED', SPEC if ready == 'validator[pilot]' else '')
        print(arm, 'routine', ready, following)
        print(arm, 'routine-pr', pr(router, 'web/cart.js\ntests/test-cart.sh', after_labels=('docs:done',)))
        print(arm, 'risk-pr', pr(router, 'internal/auth/session.js\ndocs/guide.md'))
        print(arm, 'unknown-pr', pr(router, ''))
    print('changed-head', pr(router, 'web/cart.js', 'b' * 40))
    reviewer_boundary()
    # The combined contract must fail closed both before and after posting.
    for name, draft in [('missing', ''), ('incomplete', SPEC.split('**Branch name')[0]),
                        ('unmapped', SPEC.replace('**Tests:** `tests/test-cart.sh`', '**Tests:**')),
                        ('unusable', SPEC.replace('An empty cart shows 0', 'No tests are skipped'))]:
        store.write_text('[]')
        print(name, triage('CONFIRMED', draft), 'posted=' + str(bool(json.loads(store.read_text()))))
    os.environ['STUB_ISSUE_BODY'] = 'Show zero for an empty cart.'
    store.write_text('[]')
    print('no-checklist', triage('CONFIRMED', SPEC))
    os.environ['STUB_ISSUE_BODY'] = BODY
    for verdict in ('ALREADY_FIXED', 'DUPLICATE', 'NEEDS_MORE_INFO', 'SECURITY_THREAT'):
        store.write_text('[]')
        result = triage(verdict, SPEC)
        print(verdict, result, 'spec=' + str(bool(json.loads(store.read_text()))))
    # The issue-side override is only for the nominated input. Other work
    # keeps the ordinary flow; no changed-file prediction authorizes a skip.
    for role in profiles:
        (path / (role + '.md')).unlink()
    print('epic', issue('pipeline:confirmed', 'epic'))
    print('design', issue('pipeline:dev', 'design'))
    os.environ['STUB_ISSUE_TITLE'] = 'Correct auth session expiry'
    print('risk', issue('pipeline:confirmed'), issue('pipeline:dev'))
    os.environ['STUB_ISSUE_BODY'] = 'Which item should we count?'
    print('ambiguous', issue('pipeline:confirmed'))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--profiles', action='store_true', help='print the fixture overrides instead')
    args = parser.parse_args()
    sys.dont_write_bytecode = True
    with tempfile.TemporaryDirectory(prefix='talos-e5-') as tmp:
        os.chdir(tmp)
        env_path = str(STUBS) + os.pathsep + os.environ['PATH']
        os.environ.clear()
        os.environ.update(PATH=env_path, HOME=tmp, TMPDIR=tmp, GIT_CONFIG_NOSYSTEM='1',
                          GIT_ALLOW_PROTOCOL='file', TALOS_RUN_PID=str(os.getpid()), TALOS_RETRY_SLEEP_SCALE='0',
                          STUB_ISSUE_TITLE='Correct empty cart display', STUB_ISSUE_BODY=BODY,
                          STUB_ISSUE_ASSIGNEES_JSON='[{"login":"bot"}]',
                          STUB_PR_HEAD_SHA=HEAD, STUB_PR_DRAFT='true', STUB_CURRENT_USER='bot',
                          STUB_COMMENT_STORE=tmp + '/comments.json', GH_LOG=tmp + '/gh.log')
        for tool in ('gh', 'curl'):
            if shutil.which(tool) != str(STUBS / tool):
                raise SystemExit('missing offline transport: ' + tool)
        run('git', 'init', '-q')
        Path('talos.pipeline.json').write_text(json.dumps(POLICY))
        Path('state.json').write_text('{"queued":[42],"prs":[]}')
        compare(args.profiles)


if __name__ == '__main__':
    main()
