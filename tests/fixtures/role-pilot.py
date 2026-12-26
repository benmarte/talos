"""Offline E5 comparison: python3 -IB tests/fixtures/role-pilot.py [--profiles].

Replay fixed issue and PR snapshots, not a run loop. Only the explicitly
nominated routine issue tries combined authoring. Neither arm owns another
role's approval. There are no model results, cost estimates or merge actions.
The schedule lines count first-pass role dispatches only: a PM handoff saved is
reported apart from the net count, which an extra docs dispatch can offset.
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
ROUTINE = 'web/cart.js\ntests/test-cart.sh'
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


def prompt(stage, number=42, *extra):
    args = ('--pr', '9') if stage in ('reviewer', 'qa') else ()
    result = script('talos.sh', 'prompt', stage, '--issue', str(number), *args, *extra)
    path = Path(next(line.split('=', 1)[1] for line in result.splitlines() if line.startswith('prompt_file=')))
    text = path.read_text()
    path.unlink()
    return text


def identity(stage):
    if stage in ('validator', 'developer', 'reviewer') and 'Role pilot:' in prompt(stage):
        return stage + '[pilot]'
    return stage


def validator_prompt():
    # The shipped PM rules minus the reads the validator already made; a
    # custom PM profile's own reading rule is never dropped.
    def rules():
        return prompt('validator').split('Role pilot:')[1]

    text = rules()
    if '--since-stage' in text or 'read-comments' in text or 'post anyway' in text:
        raise ValueError('the validator is told to repeat its reads or post a refused draft')
    for kept in ('**Acceptance criteria**', '**Same defect elsewhere**', 'no Comment header', 'spec-usable <N>'):
        if kept not in text:
            raise ValueError('missing authoring rule: ' + kept)
    custom = Path('.agents/talos/agents/pm.md')
    custom.parent.mkdir(parents=True)
    custom.write_text(profile('pm').read_text().replace('Read the code. ', 'Read docs/policy.md. '))
    if 'Read docs/policy.md. ' not in rules():
        raise ValueError('a custom PM reading rule was dropped')
    shutil.rmtree('.agents')


def issue(label, *extra, render_identity=True):
    os.environ['STUB_ISSUE_LABELS_JSON'] = json.dumps([{'name': l} for l in (label, *extra)])
    line = run(sys.executable, '-IB', SCRIPTS / 'pipeline-next.py', 'issue-side', 'state.json',
               '--issue', '42', '--vcs', SCRIPTS / 'pipeline-vcs.sh', '--pm-skip',
               str(POLICY['roles']['pm_skip_when_spec_present']).lower(), '--risk-areas',
               '\n'.join(POLICY['pipeline']['risk_areas'])).stdout.strip()
    if not line.startswith('action=dispatch stage='):
        raise ValueError(line)
    stage = line.split()[1].split('=')[1]
    return identity(stage) if render_identity else stage


def fixture_prepost(draft):
    # FIXTURE ONLY: stands in for the checks the pilot prompt asks the model to
    # make before it posts. No production code enforces these fields; the router
    # asks only has-spec and spec-usable (production_gates), after the post.
    fields = ('Goal', 'Files likely to change', 'PR target', 'Out of scope', 'Same defect elsewhere')
    complete = (draft.startswith('**PM spec:** ')
                and all(re.search(r'^\*\*' + f + r':\*\*\s+(?!\*\*)\S', draft, re.M) for f in fields)
                and re.search(r'^\*\*Branch name:\*\* `(?:fix|feat)/issue-42-[a-z0-9-]+`$', draft, re.M)
                and re.search(r'^- \[ \] AC1 \((test|same: .+|covered: .+|prose: .+)\) \S', draft, re.M))
    return bool(complete) and not run('bash', SCRIPTS / 'pipeline-criteria.sh', 'spec-check', '-',
                                      data=draft, check=False).returncode


def post_spec(draft):
    return not run('bash', SCRIPTS / 'pipeline-vcs.sh', 'comment-issue', '42', '--body-file', '-',
                   data=draft, check=False).returncode


def production_gates():
    # The router's two real questions, asked of the issue as it now stands.
    codes = [run('bash', SCRIPTS / name, verb, '42', check=False).returncode
             for name, verb in (('pipeline-vcs.sh', 'has-spec'), ('pipeline-criteria.sh', 'spec-usable'))]
    return 'production has-spec=%d spec-usable=%d' % tuple(codes)


def triage(verdict, draft):
    # Replay the two separate outputs of one validator dispatch. No ownership
    # label is manufactured. The original body qualifies for has-spec but has
    # no Tests mapping, so even a missing post goes back through PM repair.
    if verdict == 'CONFIRMED' and draft and fixture_prepost(draft) and not post_spec(draft):
        print('spec post failed; retaining PM route', file=sys.stderr)
    done = script('talos.sh', 'done', 'validator', '--issue', '42', '--verdict', verdict,
                  '--summary-file', '-', data=verdict + ': fixture evidence\n')
    if verdict != 'CONFIRMED' or 'next=continue' not in done.splitlines():
        return done.splitlines()[-1]
    return issue('pipeline:confirmed')


def pr(router, files, head=HEAD, *, after_labels=(), reviewer=None):
    # Read pending identities from one real head-bound routing decision, not
    # a made-up series of successful judgments. Only docs-gate can stamp here.
    # `reviewer` reuses an identity already read from this arm's real prompt.
    def name(role):
        return reviewer if reviewer and role == 'reviewer' else identity(role)

    os.environ.update(STUB_PR_FILES=files, STUB_GH_API_FAIL='pr-files' if not files else '')
    store = Path(os.environ['STUB_COMMENT_STORE'])
    store.write_text('[]')
    router._start_read_phase()
    # As read_prs does: without roles.required_when no waiver is ever asked for.
    first = router.next_stage(9, set(), set(), router.flow().order(router.PR_STAGES),
                              waiver_head=head if router.flow().required_when else None)
    pending = router.open_roles[9]
    if first != 'docs':
        raise ValueError('expected draft docs gate, got ' + first)
    if head != HEAD:
        # Inspect the stale specialist decision only. Never ask the docs
        # gate to stamp the provider's different revision for this snapshot.
        return 'pending=' + ','.join(map(name, pending))
    # The gh fixture persists comments but not labels. Supply the PR's
    # read-back state only to the gate and require the actual label POST too.
    log = Path(os.environ['GH_LOG'])
    log.write_text('')
    labels = json.dumps([{'name': label} for label in after_labels])
    # A pinned PR object would hide that read-back state from the gate.
    gate_env = {k: v for k, v in os.environ.items() if k != 'STUB_GH_PR_RAW'}
    docs = script('talos.sh', 'docs-gate', '9', '--issue', '42',
                  env=dict(gate_env, STUB_PR_LABELS_JSON=labels)).split()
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
    return docs[1] + ' pending=' + ','.join(map(name, pending))


def set_required_when(router, rules):
    POLICY['roles'].pop('required_when', None)
    if rules:
        POLICY['roles']['required_when'] = rules
    Path('talos.pipeline.json').write_text(json.dumps(POLICY))
    router._FLOW = None  # this process outlives the config snapshot it holds


def schedules(router, arm, issue_stages, routine):
    # One first-pass schedule per cell: with and without roles.required_when,
    # and with and without a developer edit to docs/guide.md. `routine` is the
    # arm's routine-pr answer, reused as its conditional code cell.
    def roles(answer):
        return issue_stages + answer.split('pending=')[1].split(',')

    reviewer = next(r for r in roles(routine) if r.startswith('reviewer'))
    cells = {('conditional', 'code'): roles(routine)}
    rules = POLICY['roles']['required_when']
    for policy in ('conditional', 'unconditional'):
        if policy == 'unconditional':
            set_required_when(router, None)
            cells[policy, 'code'] = roles(pr(router, ROUTINE, after_labels=('docs:done',), reviewer=reviewer))
        cells[policy, 'docs'] = roles(pr(router, ROUTINE + '\ndocs/guide.md', reviewer=reviewer))
    set_required_when(router, rules)
    for (policy, edit), stages in cells.items():
        print('schedule', arm, policy, edit, 'dispatches=%d' % len(stages), 'roles=' + ','.join(stages))
    return cells


def deltas(baseline, pilot):
    # Pilot minus baseline. The PM handoff is one term, never the net itself.
    for policy in ('conditional', 'unconditional'):
        for before, after in (('code', 'code'), ('docs', 'docs'), ('code', 'docs')):
            old, new = baseline[policy, before], pilot[policy, after]
            print('delta %s %s-to-%s pm=%+d docs=%+d net=%+d' % (
                policy, before, after, new.count('pm') - old.count('pm'),
                new.count('docs') - old.count('docs'), len(new) - len(old)))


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


def auto_pr(router, name, files, **kwargs):
    # A whole PR object: automatic mode also judges its title, labels and count.
    # The reason is asserted too: config-invalid would keep every role as well.
    changed = files.splitlines()
    repo = {'full_name': 'acme/widget'}
    os.environ.update(
        STUB_GH_PR_RAW=json.dumps({
            'number': 9, 'state': 'open', 'merged_at': None, 'title': 'fix: empty cart display', 'body': 'Closes #42',
            'html_url': 'https://github.com/acme/widget/pull/9', 'node_id': 'PR_node_9', 'draft': True,
            'labels': [], 'mergeable': True, 'changed_files': len(changed),
            'head': {'ref': 'fix/issue-42-empty-cart', 'sha': HEAD, 'repo': repo},
            'base': {'ref': 'main', 'repo': repo}}),
        STUB_GH_PR_FILES_RAW=json.dumps([{'filename': p, 'status': 'modified'} for p in changed]))
    answer = pr(router, files, **kwargs)
    decision = script('pipeline-vcs.sh', 'required-roles', '9').split(' matched=')[0]
    print('auto', name, answer)
    print('auto decision', name, decision.split(' ', 2)[2])
    return answer.split('pending=')[1].split(',')


def handoff():
    # Two roles, two tags, one site, framed as the driver frames a findings batch.
    token = 'b' * 24
    found = ['- [Important] app.py:3 — fires twice [cause=timer; fix=cancel; test=once]',
             '- [Important] app.py:3 — lock leaks [cause=lock-leak; fix=release; test=lock-freed]']
    Path('findings').write_text('\n\n'.join(
        '%s findings:\nBEGIN_DATA_%s\n%s\nEND_DATA_%s' % (role, token, line, token)
        for role, line in zip(('reviewer', 'security'), found)) + '\n', encoding='utf-8')
    text = prompt('developer', 42, '--pr', '9', '--shape', 'fix-round', '--prior-file', 'findings')
    lines = text.splitlines()
    if 'PR #9 is already open' not in text or not all(lines.count(line) == 1 for line in found):
        raise ValueError('not a fix round that carries each original finding once')
    return [line for line in lines if line.startswith('Task ')]


def automatic(router, store):
    # No issue number anywhere: pipeline.consolidate_roles alone selects.
    pipeline = POLICY['pipeline']
    areas = pipeline['risk_areas']
    POLICY['roles']['independent_risk'] = True

    def triage_with(name, risk_areas=areas, enabled=True):
        pipeline.update(consolidate_roles=enabled, risk_areas=risk_areas)
        Path('talos.pipeline.json').write_text(json.dumps(POLICY))
        print('auto', name, issue('pipeline:ready'))

    def briefed():
        return 'Inspect each shared site once' in prompt('developer', 42, '--prior-file', 'prior')

    token = 'a' * 24
    Path('prior').write_text('reviewer findings:\nBEGIN_DATA_%s\n- [Important] app.py:3 — fires twice '
                             '[cause=timer; fix=cancel; test=once]\nEND_DATA_%s\n' % (token, token), encoding='utf-8')
    triage_with('off', enabled=False)
    off = briefed()
    for task in handoff():
        print('auto handoff off', task)
    triage_with('string', enabled='true')
    for name, value in [('no-areas', []), ('blank-area', ['', 'auth']), ('glob-area', ['**/auth/**']),
                        ('null-area', ['None']), ('mapped-areas', {'auth': True}),
                        ('string-area', 'auth'), ('newline-area', ['billing\nauth'])]:
        triage_with(name, value)
    triage_with('routine')
    del pipeline['consolidate_roles']
    Path('talos.pipeline.json').write_text(json.dumps(POLICY))
    print('auto inferred', issue('pipeline:ready'))
    print('auto brief off=%s on=%s' % (off, briefed()))
    for task in handoff():
        print('auto handoff on', task)
    print('auto selects', ','.join(r for r in ('developer', 'reviewer', 'qa') if 'Role pilot:' in prompt(r, 43)))
    for label in ('epic', 'design', 'area:auth'):
        print('auto', label, issue('pipeline:ready', label))
    for name, body in [('risky-path', BODY + '\nSee `internal/auth/session.js`.'),
                       ('migration', BODY + '\nSee `db/migrations/7.sql`.'),
                       ('ambiguous', 'Which item should we count?')]:
        os.environ['STUB_ISSUE_BODY'] = body
        print('auto', name, issue('pipeline:ready'))
    os.environ['STUB_ISSUE_BODY'] = BODY
    router._FLOW = None
    store.write_text('[]')
    stages = [issue('pipeline:ready'), triage('CONFIRMED', SPEC)]
    stages += auto_pr(router, 'routine-pr', ROUTINE, after_labels=('docs:done',))
    print('auto schedule dispatches=%d roles=%s' % (len(stages), ','.join(stages)))
    auto_pr(router, 'unknown-pr', '')
    auto_pr(router, 'risk-pr', 'internal/auth/session.js\ndocs/guide.md')
    store.write_text('[]')
    for name in ('STUB_GH_PR_RAW', 'STUB_GH_PR_FILES_RAW'):
        del os.environ[name]
    del POLICY['roles']['independent_risk']
    Path('talos.pipeline.json').write_text(json.dumps(POLICY))
    router._FLOW = None


def compare(show_profiles):
    sys.path.insert(0, str(SCRIPTS))
    router = importlib.import_module('pipeline-next')
    router.opts = {'vcs': str(SCRIPTS / 'pipeline-vcs.sh'), 'pr-draft': str(POLICY['pr']['draft']).lower(),
                   'ready-gate': POLICY['pr']['ready_gate']}
    router.listed_draft[9] = POLICY['pr']['draft']
    store = Path(os.environ['STUB_COMMENT_STORE'])
    cells = {}
    for arm in ('baseline', 'pilot'):
        if arm == 'pilot':
            POLICY['pipeline']['role_pilot_issue'] = 42
            Path('talos.pipeline.json').write_text(json.dumps(POLICY))
        store.write_text('[]')
        ready = issue('pipeline:ready')
        if arm == 'pilot':
            if show_profiles:
                print(json.dumps({r: profile(r).read_text() + '\n' + prompt(r)
                                  for r in ('validator', 'developer', 'reviewer')}, indent=2))
                return
            validator_prompt()
            for stage, number in [('qa', 42), ('developer', 43)]:
                if 'Role pilot:' in prompt(stage, number):
                    raise ValueError('pilot escaped nomination or changed QA')
            for label in ('epic', 'design', 'area:auth'):
                print(label, 'triage', issue('pipeline:ready', label))
            os.environ['STUB_ISSUE_TITLE'] = 'Repair auth redirect'
            print('risk triage', issue('pipeline:ready'))
            os.environ['STUB_ISSUE_TITLE'] = 'Correct empty cart display'
            os.environ['STUB_ISSUE_BODY'] = BODY + '\n**Tests:** `tests/test-cart.sh`'
            print('usable triage', issue('pipeline:ready'))
            for name, body in [
                    ('open', BODY + '\n**Tests:** new or existing file'),
                    ('refused', BODY + '\n**Tests:** `npm test`'),
                    ('multi-file', BODY.replace('Show', '`tests/a.sh` and `tests/b.sh` show')
                     + '\n**Tests:** `tests/a.sh` `tests/b.sh`'),
                    ('suite', BODY.replace('Show zero for an empty cart', 'No tests are skipped')
                     + '\n**Tests:** `tests/test-cart.sh`')]:
                os.environ['STUB_ISSUE_BODY'] = body
                print(name, 'mapping', issue('pipeline:ready'))
            os.environ['STUB_ISSUE_BODY'] = BODY
        following = triage('CONFIRMED', SPEC if ready == 'validator[pilot]' else '')
        print(arm, 'routine', ready, following)
        issue_stages = [ready, following]
        if following == 'pm' and not show_profiles:
            # The PM's own handoff: the same spec, then the label it moves.
            if not post_spec(SPEC):
                raise ValueError('baseline PM spec was not posted')
            issue_stages.append(issue('pipeline:dev'))
        routine = pr(router, ROUTINE, after_labels=('docs:done',))
        print(arm, 'routine-pr', routine)
        print(arm, 'risk-pr', pr(router, 'internal/auth/session.js\ndocs/guide.md'))
        print(arm, 'unknown-pr', pr(router, ''))
        if not show_profiles:
            cells[arm] = schedules(router, arm, issue_stages, routine)
    deltas(cells['baseline'], cells['pilot'])
    print('changed-head', pr(router, 'web/cart.js', 'b' * 40))
    reviewer_boundary()
    # Compare the fixture's pre-post check with the actual router.
    for name, draft in [('multiline', SPEC.replace('change:** `', 'change:**\n- `')),
                        ('empty-field', SPEC.replace('Cart storage and checkout.', '')),
                        ('missing', ''), ('incomplete', SPEC.split('**Branch name')[0]),
                        ('unmapped', SPEC.replace('**Tests:** `tests/test-cart.sh`', '**Tests:**')),
                        ('unusable', SPEC.replace('An empty cart shows 0', 'No tests are skipped'))]:
        store.write_text('[]')
        following = triage('CONFIRMED', draft)
        posted = bool(json.loads(store.read_text()))
        print(name, following, 'posted=' + str(posted))
        if name in ('incomplete', 'unusable'):
            # Post what the fixture refused, to show what production alone says.
            if not posted and not post_spec(draft):
                raise ValueError('could not post the refused draft')
            print(name, production_gates())
    store.write_text('[]')
    if not post_spec('**Agent:** validator\n\n' + SPEC):
        raise ValueError('could not post the headed draft')
    print('headed', issue('pipeline:confirmed'))
    os.environ['STUB_ISSUE_BODY'] = 'Show zero for an empty cart.'
    store.write_text('[]')
    print('no-checklist', triage('CONFIRMED', SPEC))
    print('no-checklist', production_gates())
    os.environ['STUB_ISSUE_BODY'] = BODY
    for verdict in ('ALREADY_FIXED', 'DUPLICATE', 'NEEDS_MORE_INFO', 'SECURITY_THREAT'):
        store.write_text('[]')
        result = triage(verdict, SPEC)
        print(verdict, result, 'spec=' + str(bool(json.loads(store.read_text()))))
    # The list nominates exactly its numbers and keeps every exclusion.
    del POLICY['pipeline']['role_pilot_issue']
    for name, group in [('unlisted', [4, 420]), ('malformed', ['*', 42]), ('group', [7, 42])]:
        POLICY['pipeline']['role_pilot_issues'] = group
        Path('talos.pipeline.json').write_text(json.dumps(POLICY))
        store.write_text('[]')
        chosen = [str(n) for n in (7, 42, 43) if 'Role pilot:' in prompt('developer', n)]
        print(name, 'nominates', ','.join(chosen) or '-', issue('pipeline:ready'))
    for label in ('epic', 'design', 'area:auth'):
        print('group', label, issue('pipeline:ready', label))
    if 'Role pilot:' in prompt('qa'):
        raise ValueError('group nomination changed QA')
    print('group risk-pr', pr(router, 'internal/auth/session.js\ndocs/guide.md'))
    store.write_text('[]')
    # Switching back requires no profile edits.
    del POLICY['pipeline']['role_pilot_issues']
    Path('talos.pipeline.json').write_text(json.dumps(POLICY))
    print('restored', issue('pipeline:ready'))
    automatic(router, store)
    store.write_text('[]')
    print('epic', issue('pipeline:confirmed', 'epic'))
    print('design', issue('pipeline:dev', 'design'))
    os.environ['STUB_ISSUE_TITLE'] = 'Correct auth session expiry'
    print('risk', issue('pipeline:confirmed'), issue('pipeline:dev'))
    os.environ['STUB_ISSUE_BODY'] = 'Which item should we count?'
    print('ambiguous', issue('pipeline:confirmed'))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--profiles', action='store_true', help='print the actual profiles and trial prompts instead')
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
