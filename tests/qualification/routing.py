"""Offline production routing for one trial arm. Self-test: python3 -IB routing.py

Call order inside `with Route(case, pilot) as route`:
  first() -> confirm() -> post('pm') if it answers pm -> post('threat') if it
  answers threat -> developer. Then reviews(files) for each submitted head,
  before the prompts of the roles it returns. prompt(role) comes after the
  answer that names the role; prompt('developer', fix=True) is a correction.
confirm and post answer 'stop' when production would not continue the issue.
Each arm owns a worker process, so the caller keeps its own cwd and environment.
"""
import fnmatch
import hashlib
import importlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
STUBS = ROOT / 'tests/stubs'
PR_ROLES = ('qa', 'docs', 'reviewer', 'security', 'adversarial')


class Route:
    def __init__(self, case, pilot):
        self.case, self.pilot = case, pilot

    def __enter__(self):
        self._tmp = tempfile.TemporaryDirectory(prefix='talos-route-')
        tmp = self._tmp.name
        repo = Path(tmp, 'repo')
        repo.mkdir()
        env = dict(PATH=str(STUBS) + os.pathsep + os.environ['PATH'], HOME=tmp, TMPDIR=tmp,
                   GIT_CONFIG_NOSYSTEM='1', GIT_ALLOW_PROTOCOL='file', TALOS_RETRY_SLEEP_SCALE='0',
                   STUB_ISSUE_TITLE=self.case['title'], STUB_ISSUE_BODY=self.case['body'],
                   STUB_ISSUE_ASSIGNEES_JSON='[{"login":"bot"}]', STUB_CURRENT_USER='bot',
                   STUB_PR_HEAD_SHA='a' * 40, STUB_PR_DRAFT='true',
                   STUB_COMMENT_STORE=tmp + '/comments.json', GH_LOG=tmp + '/gh.log')
        self._worker = subprocess.Popen([sys.executable, '-IB', str(Path(__file__).resolve()), '--worker'],
                                        cwd=str(repo), env=env, text=True,
                                        stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        try:
            self._call('setup', self.case, self.pilot)
        except BaseException:
            self.__exit__()
            raise
        return self

    def __exit__(self, *_):
        self._worker.kill()
        self._worker.communicate()
        self._tmp.cleanup()

    def _call(self, *request):
        try:
            self._worker.stdin.write(json.dumps(request) + '\n')
            self._worker.stdin.flush()
        except BrokenPipeError:
            pass
        line = self._worker.stdout.readline()
        reply = json.loads(line) if line else {'error': 'worker exited'}
        if 'error' in reply:
            raise RuntimeError('routing %s: %s' % (request[0], reply['error']))
        return reply['result']

    def first(self):
        """Did production offer this validator the combined specification?"""
        return self._call('first')

    def prompt(self, role, fix=False):
        return self._call('prompt', role, fix)

    def confirm(self, verdict, draft):
        """`verdict` is the validator's final message, `<WORD>: reason`. The
        draft counts only when first() was true: otherwise it is not a spec."""
        return self._call('confirm', verdict, draft)

    def post(self, role, text):
        return self._call('post', role, text)

    def reviews(self, files):
        """Roles for these full files. A path left out counts as unchanged."""
        return self._call('reviews', files)


class Arm:
    """The worker side: the fixture's helpers over one case and one policy."""

    def setup(self, case, pilot):
        spec = importlib.util.spec_from_file_location('role_pilot', ROOT / 'tests/fixtures/role-pilot.py')
        self.fx = fx = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fx)
        for tool in ('gh', 'curl'):
            if shutil.which(tool) != str(STUBS / tool):
                raise RuntimeError('missing offline transport: ' + tool)
        os.environ['TALOS_RUN_PID'] = str(os.getpid())
        self.base, self.combined = case['files'], False
        self.store = Path(os.environ['STUB_COMMENT_STORE'])
        self.store.write_text('[]')
        for name, text in self.base.items():
            path = Path(name)
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
        fx.run('git', 'init', '-q')
        fx.run('git', 'symbolic-ref', 'HEAD', 'refs/heads/main')
        fx.run('git', 'add', '--', *self.base)
        fx.run('git', '-c', 'user.name=fixture', '-c', 'user.email=fixture@example.invalid',
               'commit', '-qm', 'Original files')

        kind, roles = case['kind'], fx.POLICY['roles']
        skipped = {'docs': 'adversarial', 'bug': 'adversarial',
                   'refactor': 'security', 'ambiguous': 'security'}.get(kind)
        roles['required_when'] = {role: (['lib/auth/**', 'lib/migrations/**'] if role == skipped else ['lib/**'])
                                  for role in ('security', 'adversarial')}
        roles['pm_skip_when_spec_present'] = kind != 'ambiguous'
        if pilot:
            roles['independent_risk'] = True
            # This comparison measures explicit nominations, not automatic selection.
            fx.POLICY['pipeline']['consolidate_roles'] = False
            fx.POLICY['pipeline']['role_pilot_issues'] = [42]
        Path('talos.pipeline.json').write_text(json.dumps(fx.POLICY))
        Path('state.json').write_text('{"queued":[42],"prs":[]}')

        # The gate reads back labels, which only the unpinned PR fixture serves.
        script = fx.script

        def unpinned(name, *args, **kwargs):
            if args[:1] == ('docs-gate',):
                kwargs['env'] = {k: v for k, v in kwargs['env'].items() if k != 'STUB_GH_PR_RAW'}
            return script(name, *args, **kwargs)
        fx.script = unpinned

        sys.path.insert(0, str(fx.SCRIPTS))
        self.router = importlib.import_module('pipeline-next')
        self.router.opts = {'vcs': str(fx.SCRIPTS / 'pipeline-vcs.sh'), 'pr-draft': 'true',
                            'ready-gate': fx.POLICY['pr']['ready_gate']}
        self.router.listed_draft[9] = True

    def route(self, label):
        return self.fx.issue(label, render_identity=False)

    def done(self, role, text, *args):
        return self.fx.script('talos.sh', 'done', role, '--issue', '42', *args,
                              '--summary-file', '-', data=text).splitlines()[-1]

    def accepts(self, name, *args, data=''):
        return not self.fx.run('bash', self.fx.SCRIPTS / name, *args, data=data, check=False).returncode

    def first(self):
        if self.route('pipeline:ready') != 'validator':
            raise RuntimeError('unexpected first stage')
        self.validator = self.prompt('validator', False)
        self.combined = 'Role pilot:' in self.validator
        return self.combined

    def prompt(self, role, fix):
        if role == 'validator' and hasattr(self, 'validator'):
            return self.validator
        args = ['--draft']
        if role in PR_ROLES or fix:
            args += ['--pr', '9']
        if role == 'developer':
            args.append('--driver-checkout')
        if fix:
            prior = Path(os.environ['TMPDIR'], 'prior')
            prior.write_text('The findings to correct are in the INPUT section.\n')
            args += ['--shape', 'fix-round', '--prior-file', str(prior)]
        answer = self.fx.script('talos.sh', 'prompt', role, '--issue', '42', *args)
        path = Path(next(l.split('=', 1)[1] for l in answer.splitlines() if l.startswith('prompt_file=')))
        text = path.read_text()
        path.unlink()
        profile = self.fx.profile(role).read_text().split('---\n', 2)[-1]
        return (profile + '\n' + text).replace(str(ROOT), '/opt/talos').replace(str(Path.cwd()), '/trial')

    def confirm(self, verdict, draft):
        word = verdict.split(':', 1)[0].strip()
        # Only production's own checks judge a draft. A refused one, or one the
        # router cannot use after the post, is left to the PM.
        if (word == 'CONFIRMED' and self.combined and draft.strip()
                and self.accepts('pipeline-criteria.sh', 'spec-check', '-', data=draft)):
            self.fx.post_spec(draft)
        if self.done('validator', verdict, '--verdict', word) != 'next=continue':
            return 'stop'
        return self.route('pipeline:confirmed')

    def post(self, role, text):
        if role not in ('pm', 'threat'):
            raise ValueError('no issue post for ' + role)
        verb = 'comment-issue' if role == 'pm' else 'post-threat-model'
        if not self.accepts('pipeline-vcs.sh', verb, '42', '--body-file', '-', data=text):
            return 'stop'
        following = self.done(role, text)
        if following not in ('next=continue', 'next=fix-round stage=pm'):
            return 'stop'
        if following != 'next=continue' or not self.accepts('pipeline-criteria.sh', 'spec-usable', '42'):
            return 'pm'
        return self.route('pipeline:dev')

    def reviews(self, files):
        changed = sorted(p for p in files if files[p] != self.base.get(p))
        if not changed:
            raise ValueError('no changed files')
        head = hashlib.sha1(json.dumps(files, sort_keys=True).encode()).hexdigest()
        repo = {'full_name': 'acme/widget'}
        os.environ.update(
            STUB_PR_HEAD_SHA=head,
            STUB_GH_PR_RAW=json.dumps({
                'number': 9, 'state': 'open', 'merged_at': None, 'title': 'fix: issue 42', 'body': 'Closes #42',
                'html_url': 'https://github.com/acme/widget/pull/9', 'node_id': 'PR_node_9', 'draft': True,
                'labels': [], 'mergeable': True, 'changed_files': len(changed),
                'head': {'ref': 'fix/issue-42-task', 'sha': head, 'repo': repo},
                'base': {'ref': 'main', 'repo': repo}}),
            STUB_GH_PR_FILES_RAW=json.dumps([{'filename': p, 'status': 'modified', 'additions': 1, 'deletions': 1}
                                             for p in changed]))
        self.fx.HEAD = head
        globs = self.fx.script('pipeline-config.sh', 'docs.paths').splitlines()
        docs = any(fnmatch.fnmatchcase(p, g) for p in changed for g in globs)
        saved = self.store.read_text()  # fx.pr empties the thread that holds the spec
        try:
            answer = self.fx.pr(self.router, '\n'.join(changed), head,
                                after_labels=() if docs else ('docs:done',), reviewer='reviewer')
        finally:
            self.store.write_text(saved)
        return answer.split('pending=')[1].split(',')


def serve():
    arm = Arm()
    for line in sys.stdin:
        name, *args = json.loads(line)
        try:
            reply = {'result': getattr(arm, name)(*args)}
        except Exception as error:
            reply = {'error': '%s: %s' % (type(error).__name__, error)}
        print(json.dumps(reply), flush=True)


def self_test():
    files = {'lib/main.js': 'function solve(input) { return null; }\n',
             'test.js': 'assert.ok(true);\n', 'docs/guide.md': '# Guide\n'}
    body = '## Acceptance criteria\n- [ ] AC1 (test) An empty cart returns 0.\n'
    # Headings without colons: a genuine spec the fixture's pre-post check refuses.
    spec = ('**PM spec:** Empty cart count\n\n## Goal\nReturn zero.\n\n' + body +
            '\n**Tests:** `test.js`\n\n## Out of scope\nStorage.\n')
    code = dict(files, **{'lib/main.js': 'function solve(input) { return 0; }\n', 'test.js': 'assert.ok(1);\n'})
    guide = dict(code, **{'docs/guide.md': '# Guide\nEmpty is 0.\n'})
    both = ['security', 'adversarial']

    def check(what, got, want):
        if got != want:
            raise SystemExit('FAIL %s: got %r, want %r' % (what, got, want))

    for kind, pilot, combined, specialists in (
            ('bug', False, False, both), ('bug', True, True, ['security']),
            ('refactor', True, True, ['adversarial']), ('seed', True, True, both),
            ('ambiguous', True, False, ['adversarial']), ('security', True, False, both)):
        name = '%s pilot=%s' % (kind, pilot)
        title = 'Repair auth count' if kind == 'security' else 'Correct empty cart'
        case = dict(kind=kind, title=title, body=body, files=files)
        with Route(case, pilot) as route:
            check(name + ' combined', route.first(), combined)
            check(name + ' validator prompt', 'Role pilot:' in route.prompt('validator'), combined)
            following = route.confirm('CONFIRMED: solve returns null', spec)
            check(name + ' confirm', following, 'developer' if combined else 'pm')
            if following == 'pm':
                route.prompt('pm')
                following = route.post('pm', spec)
            check(name + ' threat', following == 'threat', kind == 'security')
            if following == 'threat':
                route.prompt('threat')
                following = route.post('threat', '## Threat model\nNo findings.\n')
            check(name + ' handoff', following, 'developer')
            check(name + ' developer prompt', 'Role pilot:' in route.prompt('developer'), pilot)
            pending = route.reviews(code)
            check(name + ' code reviews', pending, ['qa', 'reviewer'] + specialists)
            for role in pending:
                check(name + ' ' + role, 'Role pilot:' in route.prompt(role), pilot and role == 'reviewer')
            check(name + ' correction', 'PR #9 is already open' in route.prompt('developer', fix=True), True)
            check(name + ' docs reviews', route.reviews(guide), ['qa', 'docs', 'reviewer'] + specialists)
            route.prompt('docs')
        print('ok', name)

    case = dict(kind='bug', title='Correct empty cart', body=body, files=files)
    unmapped = spec.replace('**Tests:** `test.js`', '')
    with Route(case, True) as route:
        route.first()
        check('unmapped draft', route.confirm('CONFIRMED: real', unmapped), 'pm')
        check('unmapped PM spec', route.post('pm', unmapped), 'pm')
        check('corrected PM spec', route.post('pm', spec), 'developer')
    with Route(case, True) as route:
        route.first()
        check('unconfirmed', route.confirm('DUPLICATE: of #7', spec), 'stop')
    print('ok fallbacks')


if __name__ == '__main__':
    serve() if sys.argv[1:] == ['--worker'] else self_test()
