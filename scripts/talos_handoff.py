"""talos-status.md: what each `talos.sh run` of this repository last did.

One private file in <git common dir>/talos, shared by every linked worktree. It
is written for a person. The records in its last line let the next writer keep
the other runs' entries; every field is validated, and no run reads them to
decide anything. Commands are built from validated fields, never stored.
"""
import contextlib
import errno
import fcntl
import json
import os
import re
import shlex
import signal
import stat
import subprocess
import sys
import time

NAME, LOCK, TEMP = 'talos-status.md', '.talos-status.lock', '.talos-status.tmp'
MARK = '<!-- talos-status-data '
KEEP = 12              # runs kept, of each of the three kinds in prune()
FOREIGN_S = 7 * 86400  # after this, prune() may drop a run that cannot be checked from here
LIMIT = 8 << 20
DONE = ('merged', 'issue-closed')
# Ends that only a person can change: no command is offered for the held issue.
HOLDS = set('''ask-owner awaiting-human-merge blocked blocked-label budget-exceeded budget-unknown checkout-held
ci-still-red closing-keyword config-mutated design-decision design-unresolved duplicate-pr fix-round-unchanged-head
forbidden-files handoff human-merge max-conflict-rounds max-fix-attempts max-total-dispatches merge-queue-disabled
merge-queue-unsupported non-converging owner pr-body-checklist qa-fail-unchanged-head qa-flaky queue-left-twice
record-failed required-check-missing roles-decision-mismatch same-verdict-same-head siblings-capped spec-unusable
stage-blocked test-budget theirs threat-unresolved unassigned work-unsaved'''.split())
SAVED = 'saved to a local ref (refs/talos/wip/)'
WORK = {
    'clean': 'nothing uncommitted or unpushed in the checkout',
    'saved': SAVED + '; the stage that owns it gets it back',
    'mixed': 'some of it ' + SAVED + ', the rest NOT known to be saved',
    'unsaved': 'NOT saved',
    'split': 'NOT saved; other work of this issue is ' + SAVED,
    'unknown': 'unknown: a stage was running, or there are local commits',
}
KEPT = ('saved', 'mixed', 'split')
UNSURE = ('mixed', 'split', 'unsaved', 'unknown')   # the checkout may hold the only copy


def whole(value, low=0, high=10**9):
    return type(value) is int and low <= value < high


def path_ok(value):
    return isinstance(value, str) and len(value) <= 4096 and value.isprintable() and (not value or value[0] == '/')


def like(pattern):
    return lambda value: isinstance(value, str) and re.fullmatch(pattern, value) is not None


WORD = like('[a-z][a-z0-9-]{0,79}')


def parked_ok(value):
    """[[issue, reason, whether its unfinished work was saved], ...]"""
    return isinstance(value, list) and all(isinstance(p, list) and len(p) == 3 and whole(p[0], 1) and WORD(p[1])
                                           and type(p[2]) is bool for p in value)


FIELDS = {
    'pid': lambda v: whole(v, 2, 2**31), 'since': lambda v: whole(v, 0, 2**63),
    'birth': like('[0-9A-Za-z-]{0,120}'), 'where': lambda v: isinstance(v, str) and len(v) <= 300 and v.isprintable(),
    'mode': like('issue|refill|queue'), 'root': path_ok, 'home': lambda v: v == 'auto' or path_ok(v),
    'max': lambda v: whole(v, 0, 10**18), 'retry': lambda v: type(v) is bool, 'detach': lambda v: type(v) is bool,
    'run': like('([0-9a-f]{32})?'), 'issue': whole, 'pr': whole, 'stage': WORD,
    'parked': parked_ok, 'lane': path_ok, 'tree': path_ok, 'refill': lambda v: isinstance(v, list) and all(whole(n, 1) for n in v),
    'settled': lambda v: type(v) is bool, 'wip': lambda v: isinstance(v, str) and v in WORK,
    'time': lambda v: whole(v, 0, 10**11),
    'result': like('((ok|failed):[a-z][a-z0-9-]{0,79}|stop-requested|aborted|interrupted)?'),
}


def bad(rec):
    if not isinstance(rec, dict) or set(rec) != set(FIELDS):
        return 'record'
    return next((name for name, check in FIELDS.items() if not check(rec[name])), '')


def owned(fd):
    info = os.fstat(fd)
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1
            or info.st_mode & 0o022):
        raise PermissionError('unsafe %s or lock' % NAME)
    return info


def load(base):
    """(records, whether everything in the file was usable)."""
    try:
        fd = os.open(NAME, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=base)
    except FileNotFoundError:
        return [], True
    with os.fdopen(fd, 'rb') as stream:
        if owned(fd).st_size > LIMIT:
            return [], False
        lines = stream.read(LIMIT).decode('utf-8', 'replace').rstrip('\n').split('\n')
    if not lines[-1].startswith(MARK) or not lines[-1].endswith(' -->'):
        return [], False
    try:
        found = json.loads(lines[-1][len(MARK):-4])
    except (ValueError, RecursionError):
        return [], False
    if not isinstance(found, list):
        return [], False
    good = [rec for rec in found if not bad(rec)]
    return good, len(good) == len(found)


def save(base, recs, path):
    data = json.dumps(recs).replace('<', '\\u003c').replace('>', '\\u003e')
    with contextlib.suppress(FileNotFoundError):
        os.unlink(TEMP, dir_fd=base)
    fd = os.open(TEMP, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=base)
    with os.fdopen(fd, 'w', encoding='utf-8') as stream:
        stream.write(render(recs, path) + '\n' + MARK + data + ' -->\n')
        stream.flush()
        os.fsync(fd)
    os.replace(TEMP, NAME, src_dir_fd=base, dst_dir_fd=base)
    try:
        os.fsync(base)   # the rename itself
    except OSError as error:
        if error.errno not in (errno.EINVAL, errno.ENOTSUP):   # no such call on this file system
            raise


def take(lock):
    def late(*_):
        raise TimeoutError('%s stayed locked' % NAME)
    old = signal.signal(signal.SIGALRM, late)
    signal.alarm(5)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX)
    finally:
        signal.alarm(0)
        signal.signal(signal.SIGALRM, old)


@contextlib.contextmanager
def opened(path):
    """The records under the lock; written back when the body changed them."""
    base = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        if os.fstat(base).st_uid != os.getuid():
            raise PermissionError('the run-state directory is not yours')
        lock = os.open(LOCK, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600, dir_fd=base)
        try:
            owned(lock)
            take(lock)
            recs, usable = load(base)
            if not usable:
                print('%s: unusable records dropped' % NAME, file=sys.stderr)
            before = json.dumps(recs)
            yield recs
            prune(recs)
            if not usable or json.dumps(recs) != before:
                save(base, recs, path)
        finally:
            os.close(lock)
    finally:
        os.close(base)


def prune(recs):
    """Live runs always stay. Quiet ends never push out one that needs a look. Of
    the runs that cannot be checked from here only the long silent ones are bounded;
    one that is alive after all writes itself back at its next checkpoint."""
    here, old = where(), time.time() - FOREIGN_S
    last = sorted(recs, key=lambda r: (r['time'], r['since']), reverse=True)
    ended = [r for r in last if r['result']]
    quiet = [r for r in ended if r['result'].startswith('ok:') and r['wip'] not in ('unsaved', 'mixed', 'split')
             and not r['refill'] and not r['parked']]
    other = [r for r in ended if r not in quiet]
    silent = [r for r in last if not r['result'] and r['where'] != here and r['time'] < old]
    gone = quiet[KEEP:] + other[KEEP:] + silent[KEEP:]
    recs[:] = [r for r in recs if r not in gone]


def where():
    """Whose process numbers a record holds: a host, and a container has its own."""
    space = sys.platform
    if space.startswith('linux'):
        try:
            space = os.readlink('/proc/self/ns/pid')
        except OSError:
            space = ''
    return '%s %s' % (os.uname().nodename, space)


def starts(pids):
    """{pid: when it started} of the live ones, '' when that cannot be told."""
    found = {}
    if os.path.exists('/proc/self/stat'):
        with open('/proc/sys/kernel/random/boot_id') as stream:
            boot = stream.read().strip()
        for pid in pids:
            with contextlib.suppress(OSError):
                with open('/proc/%d/stat' % pid, 'rb') as stream:
                    words = stream.read().rpartition(b')')[2].split()
                if words[0] not in (b'Z', b'X'):
                    found[pid] = '%s-%s' % (boot, words[19].decode())
        return found
    if not pids:
        return found
    try:
        ps = subprocess.run(['ps', '-o', 'pid=,stat=,lstart=', '-p', ','.join(map(str, pids))],
                            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, universal_newlines=True,
                            env=dict(os.environ, LC_ALL='C', TZ='UTC0'))
        usable, rows = ps.returncode in (0, 1), ps.stdout.splitlines()
    except OSError:
        usable, rows = False, []
    for row in rows:
        words = row.split(None, 2)
        if len(words) == 3 and words[0].isdigit() and words[1][0] != 'Z':
            found[int(words[0])] = re.sub('[^0-9A-Za-z]+', '-', words[2].strip())
    for pid in [] if usable else pids:
        try:
            os.kill(pid, 0)  # existence only
        except ProcessLookupError:
            continue
        except OSError:
            pass
        found.setdefault(pid, '')
    return found


def reap(recs, extra=()):
    """Runs that died with their watcher (a reboot, kill -9 of both) are ended. One
    of another machine or container is left as it is: its age proves nothing."""
    here = where()
    active = [r for r in recs if not r['result'] and r['where'] == here]
    alive = starts([r['pid'] for r in active] + list(extra))
    for rec in active:
        birth = alive.get(rec['pid'])
        if birth is None or (birth and rec['birth'] and birth != rec['birth']):
            rec['result'] = 'interrupted'
    return alive


def park(rec, issue, reason, saved):
    rec['parked'] = [p for p in rec['parked'] if p[0] != issue] + [[issue, reason, saved]]


def put(path, pid, since, given):
    """One checkpoint. The first of a run keeps its scope and checks the others."""
    def number(name):
        return int(given.get(name) or 0)

    def place(name):
        value = given.get(name, '')
        return value if path_ok(value) else ''

    with opened(path) as recs:
        rec = next((r for r in recs if (r['pid'], r['since']) == (pid, since)), None)
        if rec is None:
            alive = reap(recs, [pid])
            rec = dict(pid=pid, since=since, birth=alive.get(pid, ''), where=where(), mode=given.get('mode', 'queue'),
                       root=place('root'), home='auto' if given.get('home') == 'auto' else place('home'),
                       max=number('max'), retry=given.get('retry') == '1', detach=given.get('detach') == '1',
                       run='', issue=0, pr=0, stage='starting', lane='', tree='', wip='unknown', parked=[])
            recs.append(rec)
        issue, result, wip = number('issue') or rec['issue'], given.get('result', ''), given.get('wip', '')
        stage = given.get('stage', '')
        if given.get('parked'):
            left, reason, saved = given['parked'].split(':')
            park(rec, int(left), reason, saved == '1' or (not saved and rec['issue'] == int(left) and rec['wip'] in KEPT))
        if issue != rec['issue']:
            if rec['issue'] and rec['wip'] in KEPT and stage != 'refill':
                park(rec, rec['issue'], 'set-aside', True)
            rec['parked'] = [p for p in rec['parked'] if p[0] != issue]
            rec.update(issue=issue, pr=0, wip='unknown')
        if number('issue') and number('pr'):
            rec['pr'] = number('pr')
        # `kept` says whether this issue has saved work. When that is not told, saved
        # work stays saved, whatever the checkout holds now, until a stage that gets
        # it back starts or its issue is done with.
        kept = given.get('kept') or ('1' if wip and rec['wip'] in KEPT
                                     and stage not in ('developer', 'docs', 'refill', 'merged') else '')
        if kept == '1':
            wip = 'saved' if wip in ('', 'clean', 'saved') else 'split' if wip == 'unsaved' else 'mixed'
        rec.update(stage=stage or rec['stage'], wip=wip or rec['wip'], lane=place('lane') or rec['lane'],
                   tree=place('tree') if stage else rec['tree'],
                   run=given.get('run') or rec['run'], settled=given.get('settled') == '1', time=int(time.time()),
                   refill=[int(n) for n in given.get('refill', '').split(',') if n], result=result)
        wrong = bad(rec)
        if wrong:
            raise ValueError('unusable field ' + wrong)


def close(path, pid, since, result):
    """The watcher saw the driver exit: end its record, unless the driver did."""
    with opened(path) as recs:
        for rec in recs:
            if (rec['pid'], rec['since']) == (pid, since) and not rec['result']:
                rec.update(result=result, time=int(time.time()))


def killed(path, pid):
    """`run --stop --now` has just ended <pid>."""
    with opened(path) as recs:
        mine = [r for r in recs if r['pid'] == pid and r['where'] == where()]
        last = max(mine, key=lambda r: r['since'], default=None)
        if last and last['result'] in ('', 'interrupted', 'stop-requested'):
            last.update(result='aborted', time=int(time.time()))


def why(rec):
    return rec['result'].partition(':')[2] or rec['result']


def on_hold(rec):
    # A run cut short while it waited for a person leaves that wait as it was.
    cut = rec['result'] in ('interrupted', 'aborted', 'stop-requested')
    return why(rec) in HOLDS or (cut and rec['stage'].partition('wait-')[2] in HOLDS)


def merge_unclear(rec):
    """The merge may have reached the provider: only the PR itself can tell."""
    return why(rec) == 'merge-failed' or (rec['stage'] == 'merge' and (
        rec['result'] in ('interrupted', 'aborted') or rec['result'].startswith('failed:')))


def lane_lost(rec):
    """Its lane may have held the only copy of the work, and is not there."""
    return rec['wip'] in UNSURE and bool(rec['lane']) and not os.path.isdir(rec['lane'])


def resume(rec, path):
    """The command that goes on with what this run had left, or ''."""
    held = on_hold(rec) or merge_unclear(rec) or lane_lost(rec)
    own = bool(rec['issue']) and not (held or rec['settled'] or why(rec) in DONE)
    todo = ([rec['issue']] if own else []) + (rec['refill'] if rec['mode'] == 'refill' else [])
    if held if rec['mode'] == 'queue' else not todo:
        return ''
    lane = rec['home'] or ('auto' if rec['mode'] == 'refill' else '')
    if (own or rec['mode'] == 'queue') and rec['wip'] in UNSURE and rec['lane']:
        lane = rec['lane']   # never another one: the work may be only there
    elif lane not in ('', 'auto') and not os.path.isdir(lane):
        lane = 'auto'
    args = ['--lane', lane] if lane else []
    if rec['mode'] == 'refill':
        args += ['--refill', ','.join(map(str, todo))]
    elif rec['mode'] == 'issue':
        args += (['--detach'] if rec['detach'] else []) + ['--issue', str(rec['issue'])]
    if rec['max']:
        args += ['--max-iterations', str(rec['max'])]
    if rec['retry'] and not rec['detach'] and rec['mode'] != 'refill':
        args.append('--wait-retry')
    top, common = rec['root'], os.path.dirname(path)
    if not os.path.isdir(top):
        top = os.path.dirname(common) if os.path.basename(common) == '.git' else ''
    return ('cd %s && ' % shlex.quote(top) if top else '') + command(args)


def command(args):
    script = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'talos.sh')
    return ' '.join(map(shlex.quote, ['bash', script, 'run'] + args))


def clock(seconds):
    return time.strftime('%Y-%m-%d %H:%M:%S UTC', time.gmtime(seconds))


def inspect(rec):
    """What to look at before a restart. Every command only reads."""
    # The run leads its process group; a runner can have a group of its own, so
    # what works in the directory is listed too. Names only: arguments can hold secrets.
    lines = ["ps -axo pid=,pgid=,comm= | awk '$2 == %d'" % rec['pid']]
    cwd = 'ls -l /proc/[0-9]*/cwd' if sys.platform.startswith('linux') else 'lsof -d cwd'
    for folder in filter(None, (rec['lane'] or rec['root'], rec['tree'])):
        lines.append('%s 2>/dev/null | grep -F -- %s' % (cwd, shlex.quote(os.path.realpath(folder))))
        if os.path.isdir(folder):
            git = 'git -C %s ' % shlex.quote(folder)
            lines += [git + 'status', git + 'log --oneline HEAD --not --remotes']
    out = ['- Before any restart: end or wait for any process of this run that still writes, then check the work'
           ' in this %s%s:' % ('lane' if rec['lane'] else 'checkout', ' and the docs worktree' if rec['tree'] else ''), '']
    out += ['      ' + line for line in lines] + ['']
    if rec['tree']:
        out += ['- Docs worktree (never a lane):', '', '      ' + rec['tree'], '']
    if lane_lost(rec):
        out.append('- That lane is not here now: it was removed, or it is on another machine. Find its work first.')
    return out


def entry(rec, path):
    # Paths and commands are indented code: nothing in them is read as markup.
    out = ['', '### ' + ('Issue #%d' % rec['issue'] if rec['issue'] else 'No issue yet'), '']
    out.append('- Run: %s, started %s' % (rec['run'] or 'pid %d' % rec['pid'], clock(rec['since'] // 10**9)))
    out.append('- Last seen: stage %s%s, %s' % (rec['stage'], ', PR #%d' % rec['pr'] if rec['pr'] else '',
                                                clock(rec['time'])))
    if rec['result']:
        out.append('- Stopped: ' + rec['result'].replace(':', ', reason ').replace('ok,', 'normally,'))
    out.append('- Unfinished work: ' + WORK[rec['wip']])
    if rec['mode'] == 'refill':
        out.append('- Refill issues not started: ' + (', '.join('#%d' % n for n in rec['refill']) or 'none'))
    for issue, reason, saved in rec['parked']:
        out.append('- Parked earlier: #%d, reason %s, %s%s' % (
            issue, reason, 'a person has to settle it first' if reason in HOLDS else 'a later run can take it up',
            '; unfinished work ' + SAVED if saved else ''))
    out += ['- Lane:' if rec['lane'] else '- Checkout:', '', '      ' + (rec['lane'] or rec['root'] or 'unknown'), '']
    if not rec['result']:
        if rec['where'] != where():
            host = re.match('[0-9A-Za-z.-]{1,64}(?= |$)', rec['where'])
            out.append('- Not verified: it ran on another machine or container%s, and only there can you tell'
                       ' whether it is still alive.' % (' (%s)' % host.group() if host else ''))
        return out
    name = '#%d' % rec['issue'] if rec['issue'] else 'it'
    unsure = rec['wip'] in UNSURE
    if unsure:
        out += inspect(rec)
    if merge_unclear(rec):
        out.append('- Merge not confirmed: %s may have been merged. Look at it at the provider first; do not repeat'
                   ' the merge.' % ('PR #%d' % rec['pr'] if rec['pr'] else 'the PR of ' + name))
    if on_hold(rec):
        out.append('- On hold: a person has to settle %s first; see the issue and its PR.' % name)
    line, held = resume(rec, path), on_hold(rec) or merge_unclear(rec) or lane_lost(rec)
    if line:
        out += ['- Resume%s%s:' % (' the other issues' if held else '', ', only after that check' if unsure else ''),
                '', '      ' + line, '']
    elif not held:
        out.append('- Nothing left to resume.')
    return out


def render(recs, path):
    recs = sorted(recs, key=lambda r: (r['time'], r['since']), reverse=True)
    out = ['# Talos run status', '',
           'What each `talos.sh run` of this repository last did, as of %s.' % clock(time.time()),
           'It approves nothing: a resumed run reads the real state again. To check which runs are still alive:', '',
           '    ' + command(['--handoff'])]
    here = where()
    active = [r for r in recs if not r['result']]
    away = [r for r in active if r['where'] != here]
    for title, some in (('Running', [r for r in active if r['where'] == here]), ('Not verified', away),
                        ('Ended', [r for r in recs if r['result']])):
        if some is away and not away:
            continue
        out += ['', '## ' + title]
        for rec in some:
            out += entry(rec, path)
        if not some:
            out += ['', 'None.']
    return '\n'.join(out) + '\n'


def show(path):
    with opened(path) as recs:
        reap(recs)
        prune(recs)
        sys.stdout.buffer.write(render(recs, path).encode())


if __name__ == '__main__':
    os.umask(0o077)
    action, folder, *rest = sys.argv[1:]
    try:
        if action == 'show':
            show(folder)
        elif action == 'killed':
            killed(folder, int(rest[0]))
        elif action == 'put':
            put(folder, int(rest[0]), int(rest[1]), dict(word.split('=', 1) for word in rest[2:]))
    except (OSError, ValueError) as error:
        sys.exit('%s: %s' % (NAME, error))
