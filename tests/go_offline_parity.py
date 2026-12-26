"""Compare the checkout's v0.29.0 scripts with an already-built native executable."""
from concurrent.futures import ThreadPoolExecutor
import difflib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile

SCRIPTS = Path(__file__).resolve().parents[1] / 'scripts'
ENTRY = {'config': 'pipeline-config.sh', 'vcs': 'pipeline-vcs.sh',
         'events': 'pipeline-events.sh', 'criteria': 'pipeline-criteria.sh',
         'status': 'talos-status.sh'}
PROJECT = {
    'vcs': {'provider': 'file', 'file': {'source': {'path': 'work plan.md'}}},
    'dashboard': {'autostart': False}, 'issues': {'claim': False}, 'base_branch': 'release',
    'agents': {'model': 'repo-model', 'roles': {'qa': {'model': 'qa-model'}}},
    'merge': {'auto': False, 'method': 'rebase'}, 'limits': {'max_fix_attempts': 4},
    'verify': {'qa_mode': 'local', 'commands': ['check unit', 'check lint']},
    'developer': {'checklist': ''}, 'comments': {'templates_dir': 'local-comments'},
}
GLOBAL = {
    'limits': {'max_fix_attempts': 5, 'warn_at': 0.6},
    'projects': {'offline/widget': {'agents': {'model': 'personal-model'},
                                    'limits': {'max_fix_attempts': 3}}},
}
SPEC = '''**PM spec:** Local output

**Acceptance criteria**
- [ ] AC1 (test) Shows a greeting, including the text `(same: example)`
- [ ] AC2 (same: refactor) Retains the newline
- [ ] AC3 (prose: copy) Documents the greeting

**Tests:** `tests/test-greet.sh`
'''
EVENTS = '''{"ts":"2020-01-01T01:00:00Z","event":"stage_start","role":"orchestrator","stage":"developer","issue":7,"run_id":"run-a","dispatch_id":"1-1"}
{"ts":"2020-01-01T01:02:00Z","event":"developer","issue":7,"pr":19,"role":"developer","run_id":"run-a","dispatch_id":"1-1","verdict":"PR_OPENED","tokens":12500,"input_tokens":12000,"output_tokens":450,"cache_write_tokens":50,"cache_read_tokens":5000,"tool_uses":12,"duration_s":120,"pool":"api","summary":"Café ready"}
{"ts":"2020-01-01T01:03:00Z","event":"reviewer","role":"reviewer","issue":7,"pr":19,"verdict":"RESTAMP_PASS","tokens":null,"summary":"Rechecked"}
{"ts":"2020-01-01T01:04:00Z","event":"hand_note","role":"orchestrator","issue":7,"pr":19,"kind":"unblocked","body":"Local note"}
{"ts":"2020-01-01T01:05:00Z","event":"qa","role":"qa","issue":7,"pr":19,"run_id":"run-a","dispatch_id":"1-2","verdict":"FAIL","tokens":500,"tool_uses":1,"duration_s":5,"pool":"plan","summary":"Missing output"}
{"ts":"2020-01-01T01:06:00Z","event":"merged","role":"orchestrator","issue":8,"pr":20,"ci_runs":2}
'''


def put(path, content):
    if not isinstance(content, str):
        content = json.dumps(content) + '\n'
    path.write_text(content, encoding='utf-8')


def tools(box):
    # Only local utilities. No installed agent, hosting CLI, credential helper,
    # browser or HTTP client is discoverable, even when inherited by a script.
    folder = box / 'bin'
    folder.mkdir()
    for name in '''awk basename bash cat chmod cksum cmp cp cut date diff dirname env expr file find
                   grep head id ln ls mkdir mktemp mv od paste perl ps pwd readlink realpath rm rmdir
                   sed sh sha256sum shasum sleep sort stat tail tee touch tr uname uniq wc xargs'''.split():
        target = shutil.which(name, path='/usr/bin:/bin')
        if target:
            (folder / name).symlink_to(target)
    # -I ignores PYTHONDONTWRITEBYTECODE; keep imports out of scripts/__pycache__.
    put(folder / 'python3', '#!/bin/sh\nexec /usr/bin/python3 -B "$@"\n')
    put(folder / 'git', '''#!/bin/sh
case " $* " in
  *' fetch '*|*' pull '*|*' push '*|*' clone '*|*' ls-remote '*|*' credential '*|*' remote update '*)
    printf '%s\\n' 'forbidden git operation' > "$HOME/refused"
    exit 97 ;;
esac
exec /usr/bin/git "$@"
''')
    for name in ('python3', 'git'):
        (folder / name).chmod(0o700)
    return str(folder)


class Fixture:
    patience = 15  # seconds a call may take

    def __init__(self, root, path, binary=None):
        self.root, self.binary = root, binary
        self.repo = root / 'widget'
        self.home = root / 'home'
        self.tool = self.home / '.talos'
        self.tmp = root / 'tmp'
        self.plan = self.repo / 'work plan.md'
        self.events = self.repo / '.git/talos/events.jsonl'
        self.config = self.repo / 'talos.pipeline.json'
        for folder in (self.repo / 'local-comments', self.tool / 'maps', self.tmp, root / 'run'):
            folder.mkdir(parents=True)
        self.env = dict(HOME=str(self.home), TALOS_HOME=str(self.tool), PATH=path,
                        XDG_RUNTIME_DIR=str(root / 'run'), TMPDIR=str(self.tmp), TZ='UTC', LC_ALL='C',
                        GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL='/dev/null', GIT_ALLOW_PROTOCOL='',
                        GIT_CEILING_DIRECTORIES=str(root), GIT_TERMINAL_PROMPT='0',
                        TALOS_FLEET_DIR=str(root / 'fleet'), TALOS_STATUSLINE_LINKS='0',
                        TALOS_SETTINGS_NO_OPEN='1', TALOS_PROMPT_ONLY='1', TALOS_NOW='1796644800')
        # Never discover a parent checkout, use templates/hooks or configure a remote.
        subprocess.run(['git', 'init', '-q', '--template=', '-b', 'feat/issue-7-greet'],
                       cwd=self.repo, env=self.env, check=True, stdin=subprocess.DEVNULL, timeout=5)
        self.events.parent.mkdir()
        put(self.config, PROJECT)
        put(self.tool / 'talos.pipeline.json', GLOBAL)
        put(self.tool / 'maps/index.json', {'offline/widget': {'root': str(self.repo)}})
        put(self.plan, '# Plan\n- [x] Earlier <!-- id: 6 -->\n- [ ] Greet Café\n- [ ] Next\n')
        put(self.repo / 'prior', 'Data {{ISSUE}} and `pipeline-verify.sh`\nSecond line\n')
        put(self.repo / 'spec.md', SPEC)
        put(self.repo / 'red', '  ok  AC1 first\nFAIL  AC1 second\n  ok  AC2 newline\n')
        put(self.repo / 'green', '  ok  AC1 greet\n    FAIL  AC1 quoted diagnostic\nok  AC2 newline\n')

    def run(self, args, stdin, env, output):
        cmd = [self.binary, *args] if self.binary else [
            'bash', str(SCRIPTS / ENTRY.get(args[0], 'talos.sh')),
            *(args[1:] if args[0] in ENTRY else args)]
        overrides = {k: v.replace('<fixture>', str(self.root)) for k, v in env.items()}
        result = subprocess.run(cmd, cwd=self.repo, env={**self.env, **overrides}, input=stdin.encode(),
                                capture_output=True, timeout=self.patience)
        if (self.home / 'refused').exists():
            raise RuntimeError('a command attempted a non-local git operation')
        if b'PRIVATE_FIXTURE_' in result.stdout or b'PRIVATE_FIXTURE_' in result.stderr:
            raise ValueError('synthetic secret disclosed (output withheld)')
        stdout, stderr = (data.decode().replace(str(self.root), '<fixture>')
                          for data in (result.stdout, result.stderr))
        if result.returncode == 0:
            if output == 'json':
                stdout = json.dumps(json.loads(stdout), indent=2, sort_keys=True)
            elif output == 'jsonl':
                stdout = ''.join(json.dumps(json.loads(row), sort_keys=True) + '\n'
                                 for row in stdout.splitlines())
            elif output == 'pairs':
                fields = stdout.split('\0')
                if fields[-1] or len(fields) % 2 != 1:
                    raise ValueError('broken NUL-delimited dump')
                # SOURCES is an ordered four-pair header; the rest is a flattened map.
                pairs = [repr(pair) for pair in zip(fields[::2], fields[1::2])]
                stdout = '\n'.join(pairs[:4] + sorted(pairs[4:]))
            elif output == 'prompt':
                stdout = self.prompt(result.stdout.decode())
        # The native command is a single executable, rather than a scripts/ installation.
        if args[0] == 'env':
            location = self.binary.parent if self.binary else SCRIPTS
            stdout = stdout.replace('SCRIPTS_DIR=' + str(location) + '\n', 'SCRIPTS_DIR=<install>\n')
        if args[0] == 'help' and not self.binary:
            stdout = (stdout.replace('usage: talos.sh ', 'usage: talos ')
                      .replace('pipeline-status-file.sh collect', 'talos state')
                      .replace('pipeline-agent.sh', 'talos agents').replace('pipeline-lock.sh', 'the lease lock'))
        return {'exit': str(result.returncode), 'stdout': stdout, 'stderr': stderr}

    def prompt(self, line):
        match = re.fullmatch(r'prompt_file=([^\n]+)\n', line)
        if not match:
            raise ValueError('invalid prompt_file response: ' + repr(line))
        path = Path(match[1])
        if path.parent != self.tmp or not path.name.startswith('talos-prompt.') or \
                path.lstat().st_mode != (stat.S_IFREG | 0o600):
            raise ValueError('prompt not a private regular scratch file')
        body = path.read_bytes().decode().replace(str(self.root), '<fixture>')
        if self.events.exists():
            raise ValueError('prompt-only render wrote a stage event')
        # Match only command positions, not arbitrary script names inside prior data.
        if self.binary:
            program = shlex.quote(str(self.binary))
            body = body.replace('Talos executable: ' + program + '\n', 'Talos executable: <bin>\n')
            body = body.replace(program + ' verify', '<bin> verify').replace(program + ' vcs', '<bin> vcs')
        else:
            body = body.replace('Talos scripts: ' + str(SCRIPTS) + '\n', 'Talos executable: <bin>\n')
            body = body.replace('`pipeline-verify.sh`, which exports', '`<bin> verify`, which exports')
            for verb in ('verify', 'vcs'):
                body = body.replace(f'bash {SCRIPTS}/pipeline-{verb}.sh', '<bin> ' + verb)
        # Require the same unpredictable token on the lead, opening and closing lines.
        for index, token in enumerate(dict.fromkeys(re.findall(r'(?m)^BEGIN_DATA_([A-Za-z0-9]{16,})$', body))):
            if body.count('END_DATA_' + token + '\n') != 1:
                raise ValueError('unpaired prompt data fence')
            body = body.replace('_DATA_' + token, f'_DATA_<token-{index}>')
        return body


# ---- One file plan per case: commands that act, bad arguments, config warnings ----

NOTICE = 'file mode: {} not applicable in file mode'
LABELS = 'file mode: label tracking not applicable (pipeline state = checkbox)\n'
SHA = '1' * 40


def commit(side, *steps):
    """Give the plan's checkout a commit, a base branch and the listed git steps."""
    who = {f'GIT_{role}_{key}': 'parity' for role in ('AUTHOR', 'COMMITTER') for key in ('NAME', 'EMAIL')}
    who.update(GIT_AUTHOR_DATE='1700000000 +0000', GIT_COMMITTER_DATE='1700000000 +0000')
    for step in ('add -A', 'commit -q -m base', 'branch release', *steps):
        subprocess.run(['git', *step.split()], cwd=side.repo, env={**side.env, **who}, check=True,
                       stdin=subprocess.DEVNULL, capture_output=True, timeout=5)


def policy(**changes):
    """A setup that writes PROJECT with the given sections merged in."""
    merged = dict(PROJECT)
    for key, value in changes.items():
        merged[key] = {**merged[key], **value} if isinstance(value, dict) and key in merged else value
    return lambda side: put(side.config, merged)


UNKNOWN = policy(surprise={'token': 'PRIVATE_FIXTURE_SECTION'}, merge={'bogus': 'PRIVATE_FIXTURE_KEY'},
                 verify={'qa_mode': 'ci'})
INVALID = policy(agents={'effort': 'zz'})
WARNED = ("unknown config key 'surprise.token'", "unknown config key 'merge.bogus'", 'verify.qa_mode=ci')

# (command, exit status, texts the scripts must print, options)
#   setup  prepares each side before the call
#   err    texts the scripts must print on stderr
#   usage  the scripts and the executable print their own usage text, from "usage:" on
PLANS = [
    *[(cmd, 1, 'stop reason=state-unavailable detail=list-prs:invalid', dict(err=err)) for cmd, err in (
        ('run --issue 7', 'warn reason=checkout-dirty files='), ('run', 'note gate=collect msg='),
        ('run --issue 7 --max-iterations 1', ''), ('state', 'note gate=state msg='), ('next', 'note gate=next msg='),
        ('map --refresh', 'note gate=map msg='))],
    # A plan without vcs.repo has no name for its page; with one the page is written.
    ('map', 1, 'stop reason=map-failed', {}),
    ('map', 0, 'map=', dict(setup=policy(vcs={'repo': 'offline/widget'}))),
    ('map --refresh', 1, 'list-prs:invalid', dict(setup=policy(vcs={'repo': 'offline/widget'}), err='note gate=map')),
    ('run --issue 7', 1, 'list-prs:invalid', dict(setup=policy(vcs={'repo': 'offline/widget'}))),
    ('claim 7', 0, 'claim=off', {}),
    ('claim 7', 0, '', dict(setup=policy(issues={'claim': True}))),
    *[(cmd, 0, ('sweep=done\nworktree_sweep=talos:worktree-sweep removed=0', 'warn reason=prs-unlisted',
                'warn reason=trust-unverified issue=\nblocked_issues=0\nblocked_prs=0\n'),
       dict(err='note sweep=list-prs msg=' + NOTICE.format('list-prs'), **setup)) for cmd, setup in (
           ('sweep', {}), ('sweep 7', {}), ('sweep', dict(setup=lambda side: put(side.plan, 'nothing here\n'))),
           ('sweep 7', dict(setup=lambda side: commit(side, 'checkout -q -b other'))),
           ('sweep', dict(setup=policy(issues={'claim': True}))))],
    ('sweep', 0, 'blocked_prs=0', dict(setup=policy(markers={'trusted_authors': ['someone']}))),
    ('sweep', 0, 'warn reason=issues-unlisted', dict(setup=lambda side: side.plan.unlink(), err='file not found')),
    ('post-merge 9 7', 0, ('post_merge=done\nwarn reason=siblings-unlisted issue=7\n',
                           'warn reason=closing-unverified issue=7 pr=9\nrecorded=no\n',
                           'warn reason=checkout-return-failed issue=7 reason=switch-failed'),
     dict(err=('note post-merge=pr-closes-issue msg=', 'could not switch from feat/issue-7-greet to release'))),
    ('post-merge 9 7 --ci-runs 2', 0, 'recorded=no', {}),
    ('post-merge 9 7 --heal', 0, 'warn reason=comments-unreadable issue=7', {}),
    ('post-merge 9 7', 0, 'checkout=kept', dict(setup=lambda side: commit(side, 'checkout -q -b other'))),
    ('post-merge 9 7 --heal', 0, 'checkout=kept', dict(setup=lambda side: commit(side, 'checkout -q -b other'))),
    ('post-merge 9 7', 0, 'reason=dirty', dict(
        setup=lambda side: (commit(side), put(side.repo / 'spec.md', 'changed\n')), err='changes to tracked files')),
    # An item's worktree with commits that are nowhere else stays, with its branch.
    ('post-merge 9 7', 0, 'checkout=kept', dict(setup=lambda side: commit(
        side, 'checkout -q -b other', 'worktree add -q -b fix/issue-7-two ../two'))),
    ('post-merge 9 7', 0, 'recorded=no', dict(setup=policy(merge={'queue': 'talos'}))),
    ('post-merge 9 7', 0, 'recorded=no', dict(setup=policy(merge={'auto_sync': False}))),
    ('post-merge 9 7', 0, 'recorded=no', dict(setup=policy(markers={'trusted_authors': ['someone']}))),
    *[(cmd, 1, 'stop reason=queue-state-unverified', dict(err='note gate=list-prs msg=' + NOTICE.format('list-prs')))
      for cmd in ('queue list', 'queue status')],
    ('queue run', 0, 'verdict=off', {}),
    *[('gate fix-round 7 ' + rest, 0, 'verdict=block\nreason=record-failed\n', dict(
        err='note gate=record-attempt msg=pipeline-vcs: unknown verb in file mode: record-attempt\n' + LABELS))
      for rest in ('developer', 'qa', 'reviewer', 'developer --pr 9')],
    ('gate merge 9 7', 1, 'stop reason=head-unresolved', dict(err='note gate=pr-head msg=')),
    ('gate merge 9 7 --head ' + SHA, 1, 'stop reason=labels-unreadable', dict(err='note gate=view-pr msg=')),
    ('prompt qa --issue 7 --pr 9', 1, 'stop reason=head-unresolved', dict(err='note gate=pr-head msg=')),
    *[(cmd, 0, 'summary=done\nwarn reason=prs-unlisted\n', dict(
        err='note summary=list-prs msg=' + NOTICE.format('list-prs'), **setup)) for cmd, setup in (
            ('summary 7', {}), ('summary', {}), ('summary 7 8', {}),
            ('summary 7', dict(setup=lambda side: put(side.events, EVENTS))),
            ('summary 7', dict(setup=lambda side: commit(side, 'checkout -q -b other'))))],

    # Refused arguments: nothing is read, and the answer is the scripts' own.
    *[(cmd, 2, 'stop reason=usage', {}) for cmd in (
        'state --bogus', 'next --issue -1', 'next extra', 'claim', 'claim x', 'claim 7 8', 'gate', 'gate bogus',
        'gate fix-round 7', 'gate fix-round 7 developer --pr', 'gate fix-round 7 developer --pr x',
        'gate fix-round 7 developer --conflict', 'gate merge 9', 'gate merge x 7', 'gate merge 9 7 --head',
        'map --bogus', 'map --forget', 'map --refresh x', 'sweep x', 'sweep 7 x', 'post-merge', 'post-merge 9',
        'post-merge 9 x', 'post-merge 9 7 --bogus', 'post-merge 9 7 --ci-runs', 'post-merge 9 7 --ci-runs x',
        'post-merge 9 7 --handoff --heal', 'post-merge 9 7 --handoff --details-file nope',
        'post-merge 9 7 --details-file spec.md', 'queue', 'queue bogus', 'queue list x', 'summary x', 'run --bogus',
        'run --issue', 'run --issue x', 'run --max-iterations 0', 'run --refill 7')],
    ('vcs merge-pr 9', 0, '', dict(err='file mode: no PR to merge')),
    ('vcs read-comments 7', 1, '', dict(err='unknown verb in file mode: read-comments')),
    ('vcs pr-closes-issue 9 7', 2, '', dict(err='not supported for provider file')),
    ('vcs bogus', 1, '', {}),
    ('config --show --bogus', 2, '', {}),
    *[(cmd, 2, '', dict(usage=True, err=err)) for cmd, err in (
        ('events', 'Usage:'), ('events bogus', 'Usage:'), ('events summary', 'Usage:'),
        ('events note', 'pipeline-events: --kind must be one of'),
        ('events note --kind unblocked', 'pipeline-events: note needs --issue'),
        ('events list --issue', 'pipeline-events: --issue needs a value'),
        ('events cost --line', 'pipeline-events: --line needs --issue'),
        ('events cost --issue x', 'pipeline-events: --issue must be digits only'),
        ('events import-usage', 'pipeline-events: import-usage needs --transcript'),
        ('events import-usage --bogus', "pipeline-events: unknown option '--bogus'"),
        ('retro --bogus', "pipeline-events: unknown option '--bogus'"))],

    # What the configuration load says: about which keys, and never their values.
    *[(cmd, code, out, dict(setup=UNKNOWN, err=WARNED)) for cmd, code, out in (
        ('state', 1, 'list-prs:invalid'), ('next', 1, ''), ('map', 1, ''), ('map --refresh', 1, ''),
        ('sweep', 0, 'sweep=done'), ('post-merge 9 7', 0, 'recorded=no'), ('queue list', 1, ''),
        ('gate fix-round 7 developer', 0, 'reason=record-failed'), ('gate merge 9 7', 1, ''), ('claim 7', 0, ''),
        ('summary 7', 0, 'prs-unlisted'), ('vcs list-prs', 0, ''), ('events cost --issue 7', 0, ''), ('retro', 0, ''), ('docs-gate 9 --issue 7', 0, ''))],
    ('config --dump --strict', 0, 'surprise.token', dict(setup=policy(surprise={'token': 'x'}), err=WARNED[0])),
    ('config merge.auto', 0, 'false', dict(setup=UNKNOWN, err=WARNED[:2])),
    *[(cmd, code, '', dict(setup=UNKNOWN, silent='pipeline-config: ')) for cmd, code in (
        ('config --show merge.auto', 0), ('config --has merge.auto', 0), ('criteria ids spec.md', 0),
        ('criteria placement 7', 4))],
    ('config verify.qa_mode', 0, 'local', dict(setup=UNKNOWN, err=WARNED[2])),
    *[(cmd, code, '', dict(setup=INVALID, err="agents.effort must be one of low, medium, high, max -- got: 'zz'"))
      for cmd, code in (('state', 1), ('sweep', 0), ('vcs list-prs', 0), ('queue status', 1), ('config agents.effort', 0))],
    ('state', 1, 'list-prs:invalid', dict(
        setup=lambda side: put(side.tool / 'talos.pipeline.json', dict(GLOBAL, oddity=1)), err="'oddity'")),
    ('config --has merge.auto', 3, '', dict(setup=lambda side: put(side.config, '{ broken'), err='cannot tell')),
]


def outcome(side, case):
    """One call on a new plan, with what it left behind."""
    command, _, _, options = case
    options.get('setup', lambda _: None)(side)
    side.patience = 60  # these run several at once, and a script verb starts hundreds of processes
    result = side.run(command.split(), '', {}, 'pairs' if '--dump' in command else '')
    text = result['stderr']
    if side.binary:
        # The executable reads the configuration once, so it says each thing once.
        told = [line for line in text.splitlines() if 'pipeline-config: ' in line]
        if len(told) != len(set(told)) or 'Traceback' in text:
            raise ValueError('repeated or raw diagnostics: ' + text[:400])
    else:
        # Each script a verb calls loads the configuration again and says it again,
        # alone or inside the verb's own note. Only the first of each is compared.
        # The scripts also hand an empty list-prs answer to a JSON parser: that one
        # traceback is an accident, and the `warn` line it leads to is compared.
        text = re.sub(r'Traceback \(most recent call last\):\n(?: .*\n)+json\.decoder\.JSONDecodeError: '
                      r'Expecting value: line 2 column 1 \(char 1\)\n', '', text)
        kept, told = [], set()
        for line in text.splitlines(keepends=True):
            warning = re.fullmatch(r'(?:note \S+ msg=)?(pipeline-config: .*\n)', line)
            if warning and warning[1] in told:
                continue
            if warning:
                told.add(warning[1])
            kept.append(line)
        text = ''.join(kept)
    if options.get('usage'):
        text = re.sub(r'(?s)(?<![^\n])Usage: .*', 'Usage: <own text>\n', text)
    result['stderr'] = text

    def git(*args):
        return subprocess.run(['git', *args], cwd=side.repo, env=side.env, stdin=subprocess.DEVNULL,
                              capture_output=True, timeout=5).stdout.decode().replace(str(side.root), '<fixture>')
    result['plan'] = side.plan.read_text(encoding='utf-8') if side.plan.exists() else '<none>'
    # The page and the log hold clock times; the log's rows are compared without.
    maps = side.tool / 'maps'
    result['page'] = '\n'.join(sorted(p.name for p in maps.glob('*.html'))) if maps.is_dir() else ''
    result['page'] = result['page'] or '<none>'
    result['events'] = re.sub(r'"(ts|run_id)": ?"[^"]*"', r'"\1":"<own>"', side.events.read_text(encoding='utf-8')
                              if side.events.exists() else '')
    result['events'] = ''.join(json.dumps(json.loads(row), sort_keys=True) + '\n' for row in result['events'].splitlines())
    result['checkout'] = ''.join((git('symbolic-ref', '-q', 'HEAD'), git('for-each-ref'), git('worktree', 'list'),
                                  git('status', '--porcelain')))
    return result


def plans(box, path, binary):
    """Compare every PLANS case on a pair of new fixtures, a few at a time."""
    def one(item):
        number, case = item
        command, code, texts, options = case
        results = []
        for name, program in (('release', None), ('native', binary)):
            try:
                results.append(outcome(Fixture(box / f'case-{number}' / name, path, program), case))
            except (RuntimeError, ValueError, OSError, subprocess.SubprocessError) as error:
                results.append({'error': str(error)})
        ref, go = results
        texts, errors = ((want,) if isinstance(want, str) else want for want in (texts, options.get('err', '')))
        valid = 'error' not in ref and ref['exit'] == str(code) and all(text in ref['stdout'] for text in texts) \
            and all(text in ref['stderr'] for text in errors) \
            and ref['page'] == options.get('page', ref['page']) \
            and ('silent' not in options or options['silent'] not in ref['stderr'])
        # A kept difference is spelled out: the scripts' text must be there, and
        # the native text must stand in its place.
        for key, pairs in options.get('kept', {}).items() if valid else ():
            for old, new in pairs:
                tip = re.search(r'([0-9a-f]{40}) commit\trefs/heads/feat/issue-7-greet\n', go.get('checkout', ''))
                new = new.replace('<tip>', tip[1] if tip else '<none>')
                ref[key], found = re.subn(old, lambda _: new, ref.get(key, ''), count=1)
                valid = valid and found == 1
        lines = [('  ok  ' if valid and ref == go else 'FAIL  ') + f'plan {number}: {command}']
        if not valid:
            lines.append('  reference precondition failed: ' + repr(ref)[:800])
        for key in sorted(ref.keys() | go.keys()):
            if ref.get(key) != go.get(key):
                lines += ['  ' + line for line in difflib.unified_diff(
                    ref.get(key, '').splitlines(), go.get(key, '').splitlines(),
                    'v0.29.0/' + key, 'native/' + key, n=2, lineterm='')]
        return valid and ref == go, '\n'.join(lines)

    with ThreadPoolExecutor(min(4, os.cpu_count() or 1)) as pool:
        results = list(pool.map(one, enumerate(PLANS, 1)))
    for _, text in results:
        print(text)
    return len(results), sum(not good for good, _ in results)


# ---- What a stage's end does ----

NAMED = {'vcs': {'repo': 'offline/widget'}}
PAGES = 'fleet.html\noffline-widget.html'


def broken_maps(side):
    policy(**NAMED)(side)
    shutil.rmtree(side.tool / 'maps')
    put(side.tool / 'maps', 'not a directory\n')


# Every role and verdict: with a page to draw, and without a name for one.
DONE = [
    *[(f'done {role} --issue 7 {rest} --summary-file spec.md', 0, 'next=', dict(setup=setup, **more))
      for role, rest in (
          ('pm', ''), ('validator', '--verdict CONFIRMED'), ('validator', '--verdict NEEDS_MORE_INFO'),
          ('validator', '--verdict DUPLICATE'), ('developer', '--verdict PR_OPENED --pr 9'),
          ('developer', '--verdict BLOCKED'), ('threat', ''), ('designer', ''), ('docs', ''),
          ('docs', '--verdict RESTAMP_PASS --pr 9'), ('qa', '--verdict PASS --pr 9'),
          ('qa', '--verdict FAIL --pr 9'),
          ('qa', '--verdict FAIL --pr 9 --ci-pending'), ('qa', '--verdict BLOCKED --pr 9'),
          ('reviewer', '--verdict APPROVED --pr 9'), ('reviewer', '--verdict CHANGES --pr 9'),
          ('reviewer', '--verdict CHANGES --pr 9 --draft'), ('security', '--verdict FINDINGS --pr 9'),
          ('adversarial', '--verdict FINDINGS --pr 9'), ('pm', '--verdict BLOCKED'),
          ('qa', '--verdict PASS --pr 9 --tokens 100 --tool-uses 3 --duration-s 9 --model x!y'),
          ('qa', '--verdict PASS --pr 9 --tokens 100 --tool-uses 3 --duration-s 9 --model m1'))
      for setup, more in ((policy(), dict(page='<none>')), (policy(**NAMED), dict(page=PAGES)))],
    # A stage that ends on a stop draws nothing.
    *[(f'done {rest} --issue 7 --summary-file spec.md', code, text, dict(setup=policy(**NAMED), page='<none>'))
      for rest, code, text in (
          ('qa --verdict FAIL --pr 9 --draft', 1, 'stop reason=draft-pr-failed'),
          ('pm --shape spec-repair --pr 9', 1, 'stop reason=state-unavailable'),
          ('pm --shape design-review', 2, 'stop reason=usage'))],
    ('done pm --issue 7 --summary-file spec.md', 0, 'warn reason=map-failed', dict(setup=policy())),
    ('done pm --issue 7 --summary-file spec.md', 0, 'warn reason=map-failed', dict(setup=broken_maps)),
    ('done pm --issue 7 --summary-file spec.md', 0, 'next=', dict(
        setup=policy(**NAMED, map={'enabled': False}), page='<none>')),
    # The executable's client fails a verb that a plan doesn't have. The text is
    # the scripts' own, told as a note, so that no raw line is mistaken for an answer.
    *[('done docs --issue 7 --verdict RESTAMP_FAIL --pr 9 --summary-file spec.md', 1, 'stop reason=', dict(
        setup=setup, kept={'stderr': (('(?m)^pipeline-vcs: unknown verb in file mode: comment-pr$',
                                       'note done=comment-pr msg=pipeline-vcs: unknown verb in file mode: comment-pr'),)}))
      for setup in (policy(), policy(**NAMED))],
]


# ---- A generated bare origin: queue, lane runs and what follows a merge ----

def seal(side):
    """Let this side reach one origin, a bare repository in its own directory.

    The other fixtures keep the wrapper that refuses every remote operation. This
    one accepts them only for that directory. Git itself has no protocol but
    `file`, no hooks (an empty template) and no configuration but the fixture's."""
    folder = side.root / 'bin'
    shutil.copytree(side.env['PATH'], folder, symlinks=True)
    put(folder / 'git', '''#!/bin/sh
urls=$(/usr/bin/git config --get-regexp '^(remote\\..*\\.(push)?url|url\\..*)$' 2>/dev/null | cut -d' ' -f2- | sort -u)
case "$urls" in ''|"%s") ;; *) printf '%%s\\n' 'another remote' > "$HOME/refused"; exit 97 ;; esac
for a; do case "$a" in *://*|*@*:*) printf '%%s\\n' 'an address' > "$HOME/refused"; exit 97 ;; esac; done
case " $* " in *' credential '*|*' clone '*) printf '%%s\\n' 'forbidden git operation' > "$HOME/refused"; exit 97 ;; esac
[ -z "${GIT_ALLOW_PROTOCOL-file}" ] || GIT_ALLOW_PROTOCOL=file
export GIT_ALLOW_PROTOCOL
exec /usr/bin/git "$@"
''' % (side.root / 'origin.git'))
    (folder / 'git').chmod(0o700)
    side.env.update(PATH=str(folder), GIT_ALLOW_PROTOCOL='file')


def origin(*steps, **changes):
    """A setup: the plan committed on release and pushed to the side's own origin."""
    def setup(side):
        policy(**changes)(side)
        seal(side)
        commit(side, 'init -q --bare --template= -b release ../origin.git',
               f'remote add origin {side.root}/origin.git', 'push -q origin release', 'fetch -q origin',
               'branch -q --set-upstream-to=origin/release release', *steps)
    return dict(setup=setup)


def queued(**changes):
    return dict(NAMED, merge=dict({'queue': 'talos', 'auto': True}, **changes))


WORK = 'commit -q --allow-empty -m work'
LAND = 'push -q origin HEAD:release'
NO_PRS = 'note gate=list-prs msg=' + NOTICE.format('list-prs')
UNREAD = 'stop reason=state-unavailable detail=list-prs:invalid'

SEALED = [
    # The queue is on. A plan has no pull requests to queue, which both sides find
    # out from the same read, after the same checks of the same settings.
    *[('queue run', 0, 'verdict=wait\nreason=queue-state-unverified\n', dict(origin(*steps, **queued(**more)), err=NO_PRS))
      for steps, more in (
          ((), {}), ((WORK,), {}), ((), {'queue_lock': 'remote'}), ((), {'queue_ci': 'candidate'}))],
    ('queue run', 0, 'verdict=wait\ncleanup=talos/queue/release-1\nreason=queue-state-unverified\n', dict(origin(
        'branch talos/queue/release-1 release', 'push -q origin talos/queue/release-1', **queued()), err=NO_PRS)),
    # With no remote there is no name for the lock of the base, so the native pass
    # takes none and reads nothing. The scripts go on, and fail to clean up.
    ('queue run', 0, 'verdict=wait', dict(
        setup=lambda side: (policy(**queued())(side), seal(side), commit(side)), err=NO_PRS, kept={
            'stdout': (('warn reason=cleanup-failed\nreason=queue-state-unverified\n', 'reason=queue-busy\n'),),
            'stderr': ((NO_PRS, 'note gate=lock msg=landing: queue lock or repository identity unavailable'),)})),
    *[('queue run', 1, 'stop reason=', origin(**queued(**more))) for more in (
        {'queue_lock': 'bogus'}, {'queue_retry': 9}, {'queue_timeout_s': 5}, {'queue_parallel': 11},
        {'queue_batch': 0}, {'queue_timeout_factor': 0}, {'queue_lock': 'remote', 'queue_lock_ttl_s': 5},
        {'queue_precheck': 'true', 'queue_precheck_timeout_s': 0})],
    *[(cmd, 1, 'stop reason=queue-state-unverified', dict(origin(**queued()), err=NO_PRS))
      for cmd in ('queue list', 'queue status')],
    ('queue run', 0, 'verdict=off', origin(**queued(queue='github'))),
    # Turned back to a person's merge, the native queue is off at once. The
    # scripts still read it, and answer that they could not.
    ('queue run', 0, 'verdict=wait\nreason=queue-state-unverified\n', dict(origin(**queued(auto=False)), kept={
        'stdout': (('verdict=wait\nreason=queue-state-unverified\n', 'verdict=off\n'),),
        'stderr': ((NO_PRS + '\n', ''),)})),

    *[('run --lane auto' + rest, 1, UNREAD, origin(*steps, **changes)) for rest, steps, changes in (
        ('', (), NAMED), ('', ('checkout -q release',), NAMED), ('', ('checkout -q release',), queued()),
        (' --issue 7', (), NAMED), (' --refill 7,8', ('checkout -q release',), NAMED))],
    ('run', 1, UNREAD, origin(**NAMED)),
    ('run --issue 7', 1, UNREAD, origin(WORK, **NAMED)),

    # What follows a merge: back on the base, its landed commits there, the
    # branch gone and named. Nothing says that a plan's item was closed.
    *[('post-merge 9 7' + rest, 0, ('post_merge=done', state), dict(origin(*steps, **changes), **more))
      for rest, state, steps, changes, more in (
          ('', 'checkout=returned', (), NAMED, dict(err='msg=Deleted branch feat/issue-7-greet (was ')),
          ('', 'checkout=synced', ('checkout -q release',), NAMED, {}),
          ('', 'checkout=returned', (WORK, LAND, 'fetch -q origin'), NAMED, dict(err='msg=Deleted branch feat/issue-7-greet (was ')),
          ('', 'checkout=returned', (WORK, LAND), NAMED, {}),
          (' --heal', 'checkout=returned', (WORK, LAND), NAMED, {}),
          ('', 'checkout=returned', (WORK, LAND), queued(), {}),
          ('', 'checkout=returned', (WORK, LAND, 'checkout -q --detach'), NAMED, {}),
          ('', 'checkout=returned', (WORK, LAND, 'worktree add -q -b fix/issue-7-two ../two release',
                                     'push -q origin fix/issue-7-two'), NAMED, {}))],
    # A branch whose commits are in no other place stays, and is named.
    ('post-merge 9 7', 0, 'checkout=returned', dict(origin(WORK, **NAMED), kept={
        'stdout': (('recorded=no\n', 'recorded=no\nwarn reason=branch-left issue=7\n'),),
        'stderr': ((r'msg=Deleted branch feat/issue-7-greet \(was [0-9a-f]{7}\)\.', 'msg=pipeline-worktree: to-base: kept '
                    'branch feat/issue-7-greet (busy or not merged into the base)'),),
        'checkout': (('refs/heads/release\n', 'refs/heads/release\n<tip> commit\trefs/heads/feat/issue-7-greet\n'),)})),
    # `sweep 7` is told that item 7 is still open, so its branch stays.
    ('sweep 7', 0, 'branches_deleted=1 branches=feat/issue-7-greet', dict(origin('checkout -q release', **NAMED), kept={
        'stdout': (('branches_deleted=1 branches=feat/issue-7-greet', 'branches_deleted=0'),),
        'checkout': (('refs/heads/release\n', 'refs/heads/release\n<tip> commit\trefs/heads/feat/issue-7-greet\n'),)})),
    ('sweep', 0, 'sweep=done', origin(**NAMED)),
    ('sweep', 0, 'sweep=done', origin(WORK, LAND, 'fetch -q origin', 'checkout -q release', **NAMED)),
    *[(cmd, 1, UNREAD, origin(**NAMED)) for cmd in ('state', 'next', 'map --refresh')],
    ('map', 0, 'map=', dict(origin(**NAMED), page=PAGES)),
    ('gate merge 9 7', 1, 'stop reason=head-unresolved', origin(**queued())),
    ('done developer --issue 7 --verdict PR_OPENED --pr 9 --summary-file spec.md', 0, 'next=',
     dict(origin(WORK, **NAMED), page=PAGES)),
]
PLANS += DONE + SEALED


def exercise(box, binary):
    path = tools(box)
    sides = [Fixture(box / 'release', path), Fixture(box / 'native', path, binary)]
    total = failed = 0

    def compare(command, code=0, *, stdin='', env=None, output='', contains='', label=''):
        nonlocal total, failed
        total += 1
        name = label or command
        results = []
        for side in sides:
            try:
                result = side.run(command.split(), stdin, env or {}, output)
                if command.startswith('vcs '):
                    result['plan'] = side.plan.read_bytes().decode()
                results.append(result)
            except (ValueError, OSError, subprocess.TimeoutExpired) as error:
                results.append({'error': str(error)})
        ref, go = results
        required = (contains,) if isinstance(contains, str) else contains
        valid = ref.get('exit') == str(code) and all(text in ref['stdout'] for text in required)
        if valid and ref == go:
            print('  ok  ' + name)
            return
        failed += 1
        print('FAIL  ' + name)
        if not valid:
            print('  reference precondition failed:', repr(ref)[:800])
        for key in sorted(ref.keys() | go.keys()):
            if ref.get(key) == go.get(key):
                continue
            diff = difflib.unified_diff(ref.get(key, '').splitlines(keepends=True),
                                        go.get(key, '').splitlines(keepends=True),
                                        'v0.29.0/' + key, 'native/' + key, n=2)
            for line in diff:
                print('  ' + line.rstrip('\n') + ('' if line.endswith('\n') else ' [no newline]'))

    compare('help', contains='verdict=ask-owner')
    compare('env', contains='ref=file-mode')
    compare('claim 7', contains='claim=off reason=disabled')
    for cmd in ('state', 'state --summary', 'next', 'next --issue 7'):
        # A plan has no hosted PR collection. An invented empty array would incorrectly dispatch.
        compare(cmd, 1, contains='stop reason=state-unavailable detail=list-prs:invalid')
    for cmd in ('unknown-verb', 'gate merge 8 7 --head BAD', 'state --issue 7', 'next --issue nope',
                'prompt unknown --issue 7', 'prompt qa --issue 7 --shape fix-round',
                'prompt developer --issue 7 --shape invalid'):
        compare(cmd, 2, contains='stop reason=')
    compare('prompt pm --issue 7 --body-file missing', 1, contains='stop reason=file-unreadable')
    compare('prompt validator --issue 7', output='prompt', contains='Issue #7')
    compare('prompt pm --issue 7', output='prompt', contains='PR target: release')
    compare('prompt developer --issue 7 --draft --spec-source issue-body --prior-file prior',
            output='prompt', contains='Data {{ISSUE}} and `pipeline-verify.sh`')

    compare('config --show', contains='agents.model\tpersonal-model\tuser-project')
    compare('config --show --origin-only limits.', env={'MAX_FIX_ATTEMPTS': '8'},
            contains='limits.max_fix_attempts\tenv')
    compare('config limits.max_fix_attempts', env={'MAX_FIX_ATTEMPTS': '8'}, contains='8')
    compare('config limits.max_fix_attempts', env={'MAX_FIX_ATTEMPTS': ''}, contains='3', label='empty override')
    compare('config merge.auto true', contains='false')
    compare('config unknown.key caller-default', contains='caller-default')
    compare('config --has merge.auto')
    compare('config --has board.project_number', 1, env={'PIPELINE_PROJECT_NUMBER': '91'})
    compare('config --stage-policy', output='json', contains='"roles"')
    compare('config --dump --strict', output='pairs', contains='personal-model')
    compare('config --show --bogus', 2)
    for side in sides:
        put(side.repo / '.env', 'PARITY_DOTENV=PRIVATE_FIXTURE_DOTENV\n')
        put(side.config, dict(PROJECT, notifications={
            'slack': {'webhook': 'PRIVATE_FIXTURE_LITERAL'}, 'discord': {'bot_token': 'env:PARITY_REF'},
            'teams': {'webhook': 'env:PARITY_ABSENT'}, 'buzz': {'bot_key': 'env:PARITY_DOTENV'},
            'slack_api_token': 'PRIVATE_FIXTURE_UNKNOWN'}))
    compare('config --show notifications.', env={'PARITY_REF': 'PRIVATE_FIXTURE_ENV'},
            contains=('slack.webhook\t<masked>', 'slack_api_token\t<masked>', 'env:PARITY_REF (set)',
                      'env:PARITY_ABSENT (unset)', 'env:PARITY_DOTENV (set)'))
    compare('config --show notifications. --origin-only', contains='notifications.slack.webhook\trepo')
    for side in sides:
        put(side.config, PROJECT)
        (side.repo / '.env').unlink()
        put(side.repo / 'talos.pipeline.yml', 'merge: {}\n')
    compare('config --has merge.auto', 3, label='shadowed config')
    compare('config merge.method', env={'PIPELINE_CONFIG': 'talos.pipeline.json'}, contains='rebase')
    for side in sides:
        (side.repo / 'talos.pipeline.yml').unlink()
    for cmd in ('config --show', 'config --has merge.auto'):
        compare(cmd, 3, env={'PIPELINE_CONFIG': '<fixture>/absent.json'}, label='missing pointer: ' + cmd)

    compare('vcs capabilities', output='json', contains='"hosted_review": false')
    compare('vcs list-issues', contains='Greet')
    compare('vcs comment-issue 7 --body-file -', stdin='Data:\n- [ ] untouched\r- [x] still text\n')
    compare('vcs view-issue 7', contains='untouched')
    compare('vcs close-issue 7 --no-comment')
    compare('vcs list-issues --no-body', contains='Next')
    compare('vcs pr-checks-required 19', 1)
    compare('vcs view-issue 99', 1)

    compare('criteria ids spec.md', contains='AC2 same')
    compare('criteria marker-rows -', stdin=SPEC, contains='AC1')
    compare('criteria spec-check -', stdin=SPEC, contains='spec-check: ok')
    compare('criteria spec-check --document', 1, stdin='{"body":"unstructured"}', contains='criteria-missing')
    compare('criteria map green --spec spec.md', contains='AC1 pass')
    compare('criteria map red', contains='AC1 fail')
    for red, head, code in [('red', 'green', 0), ('green', 'green', 1), ('red', 'red', 1)]:
        compare(f'criteria report --spec spec.md --red {red} --head {head} --red-sha abcdef12',
                code, contains='AC1 ')

    compare('status --line', stdin='not json', contains='talos idle')
    compare('status --bogus-option')
    compare('events path', contains='.git/talos/events.jsonl')
    for side in sides:
        put(side.events, EVENTS)
    compare('status --line', env={'TALOS_PROFILE': 'local'}, contains='talos #7 stage: developer')
    compare('events list --issue 7 --last 2 --json', output='jsonl', contains='hand_note')
    compare('events list --issue 7 --role qa --event qa', contains='Missing output')
    compare('events tail --issue 7', contains='Café ready')
    compare('events cost --json', output='json', contains='cache_read_tokens')
    compare('events cost --issue 7 --pr 19 --line', contains='PR total')
    compare('events cost --issue 7 --pr 19 --markdown', contains='Token spend')
    compare('events replay --file .git/talos/events.jsonl --run-id run-a --json', output='json', contains='1-2')
    for side in sides:
        put(side.events, EVENTS + 'not-json\n{"event":"merged","role":"orchestrator","issue":7}\n')
    compare('status', contains='talos idle')
    count, bad = plans(box, path, binary)
    total, failed = total + count, failed + bad
    print(f'{total - failed}/{total} offline comparisons passed')
    return int(failed != 0)


if __name__ == '__main__':
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='talos-offline-', dir='/tmp') as scratch:
        sys.exit(exercise(Path(scratch).resolve(), Path(sys.argv[1]).resolve(strict=True)))
