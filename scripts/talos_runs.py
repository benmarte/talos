"""Local run control. Only a child already in the driver's group can interrupt it.

The child sleeps in the kernel on parent exit and an interrupt FIFO. It cannot
start work, restart a process, or take a PID from a client or a saved record.
"""
import contextlib
import fcntl
import json
import os
from pathlib import Path
import pwd
import re
import select
import signal
import stat
import subprocess
import sys
import time

ID = re.compile('[a-f0-9]{32}')
LIVE = ('Running', 'Stop requested')


def private(path, create=False):
    if create:
        path.mkdir(mode=0o700, parents=True, exist_ok=True)
    info = path.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) != 0o700:
        raise PermissionError('run directory must be private (0700) and owned by you')
    return path


def root(create=False):
    home = Path(os.environ.get('TALOS_HOME') or Path.home() / '.talos').absolute()
    return private(home / 'run-control', create)


def file_text(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, 'rb') as stream:
        info = os.fstat(fd)
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1
                or info.st_mode & 0o077):
            raise PermissionError('unsafe run record')
        return stream.read(16384).decode()


def locked(path, create=True):
    flags = os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK
    fd = os.open(path, flags | (os.O_CREAT if create else 0), 0o600)
    try:
        info = os.fstat(fd)
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1
                or info.st_mode & 0o077):
            raise PermissionError('unsafe lock')
        mode = fcntl.LOCK_EX if create else fcntl.LOCK_SH
        fcntl.flock(fd, mode | fcntl.LOCK_NB)
        return fd
    except OSError:
        os.close(fd)
        raise


def issue_lock(issue):
    common = subprocess.check_output(['git', 'rev-parse', '--git-common-dir'], text=True).strip()
    return Path(common) / ('talos-detach-%d.lock' % int(issue))


def detach(script, issue, args):
    root(True)
    try:
        reservation = locked(issue_lock(issue))
    except BlockingIOError:
        sys.exit('stop reason=issue-already-running')
    # The lock crosses exec and remains held until the run and its children
    # leave. No shell command, credential, stdout or stderr is kept on disk.
    env = dict(os.environ, TALOS_DETACHED='1', GIT_TERMINAL_PROMPT='0', GH_PROMPT_DISABLED='1')
    start = time.monotonic()
    proc = subprocess.Popen(['bash', script, 'run', *args], start_new_session=True,
                            pass_fds=(reservation,), env=env, stdin=subprocess.DEVNULL,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    reason = 'admission-failed'
    for line in iter(lambda: proc.stdout.readline(4096), b''):
        match = re.fullmatch(rb'run_id=([a-f0-9]{32})\n', line)
        if match:
            key = match[1].decode()
            with contextlib.suppress(OSError, ValueError):
                rec = snapshot(lookup(key))
                if rec['pid'] == proc.pid and rec['detached']:
                    print('run_id=%s admission_ms=%d' % (key, (time.monotonic() - start) * 1000))
                    return
        if line.startswith(b'stop '):
            found = re.search(rb'\breason=([a-z][a-z0-9-]{0,63})\b', line)
            if found:
                reason = found[1].decode()
    proc.wait()
    if reason == 'control-unavailable':
        sys.exit('stop reason=control-unavailable: check private home permissions and pidfd/kqueue support')
    sys.exit('stop reason=' + reason + ': check noninteractive authentication, settings and checkout access')


def watch_parent(pid, channel):
    """Wait for the original parent, including across exec. No idle wakeups."""
    if hasattr(os, 'pidfd_open'):
        parent = os.pidfd_open(pid)

        def wait(interrupt=False, timeout=None):
            reads = [parent, channel] if interrupt else [parent]
            return parent in select.select(reads, [], [], timeout)[0]
    elif hasattr(select, 'kqueue'):
        queue = select.kqueue()
        queue.control([select.kevent(pid, filter=select.KQ_FILTER_PROC, flags=select.KQ_EV_ADD,
                                     fflags=select.KQ_NOTE_EXIT),
                       select.kevent(channel, filter=select.KQ_FILTER_READ,
                                     flags=select.KQ_EV_ADD | select.KQ_EV_ONESHOT)], 0)

        def wait(interrupt=False, timeout=None):
            events = queue.control([], 2, timeout)
            return any(e.filter == select.KQ_FILTER_PROC for e in events)
    else:
        raise OSError('independent process tracking requires pidfd or kqueue')
    return wait


def watch(pid, ready, issue, visible, provider):
    sys.dont_write_bytecode = True
    sys.path.insert(0, str(Path(__file__).parent))
    from talos_settings_save import load_map
    handoff = None
    with contextlib.suppress(Exception):   # never a condition for run control
        import talos_handoff as handoff
    status, since = os.environ.get('RUN_HANDOFF', ''), os.environ.get('RUN_SINCE', '')
    pid = int(pid)
    if os.getppid() != pid or os.getpgrp() != pid:
        raise OSError('driver needs an independent process group')
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    remote = subprocess.run(['git', 'remote', 'get-url', 'origin'], stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, text=True).stdout.strip()
    org = re.sub(r'^(https?://)[^/]*@', r'\1', os.environ['RUN_ORG'])
    slug = load_map().locate(provider, os.environ['RUN_REPO'], remote, org, os.environ['RUN_PROJECT'])[0]
    if not re.fullmatch(r'[\w.-]+(?:/[\w.-]+)+', slug):
        slug = Path.cwd().name
    folder = root(True) / os.urandom(16).hex()
    folder.mkdir(mode=0o700)
    os.mkfifo(folder / 'interrupt', 0o600)
    channel = os.open(folder / 'interrupt', os.O_RDWR | os.O_NONBLOCK)
    wait = watch_parent(pid, channel)
    if os.getppid() != pid:
        return
    # An interactive shell can make a pipeline leader share its group with
    # another job. Never enable group interruption in that case.
    if os.getsid(0) != pid:
        rows = subprocess.check_output(['ps', '-axo', 'pid=,pgid=,ppid='], text=True)
        owners = {member: owner for member, group, owner in
                  (map(int, line.split()) for line in rows.splitlines()) if group == pid}
        for member in owners:
            while member != pid:
                if member not in owners:
                    raise OSError('shared foreground group')
                member = owners[member]
    # A read-only liveness proof: a lock, not kill(pid, 0) on a recycled PID.
    life = locked(folder / 'live')
    info = dict(id=folder.name, slug=slug, worktree=os.getcwd(), pid=pid, watcher=os.getpid(), issue=int(issue or 0),
                owner=pwd.getpwuid(os.getuid()).pw_name, visible=visible == 'yes',
                detached=bool(os.environ.get('TALOS_DETACHED')), started=time.time_ns())
    (folder / 'info').write_text(json.dumps(info))
    (folder / 'log').write_text('admitted %d\n' % info['issue'])
    index(folder)
    Path(ready).write_text(str(folder) + '\n')
    # A lane home may be retired by its driver's exit hooks.
    os.chdir(folder)
    if not wait(interrupt=True):
        os.read(channel, 1)
        if os.getppid() != pid or Path('result').exists():
            wait()
        else:
            interrupt(wait)
    Path('ended').touch()
    os.close(life)
    index(folder, ended=True)
    # A driver that could not write its own end (kill -9) is ended here.
    with contextlib.suppress(Exception):
        handoff.close(status, pid, int(since), 'aborted' if Path('now').exists() else 'interrupted')


def interrupt(wait):
    # We are still a member of THIS group, so it cannot have been recycled.
    # TERM allows the driver's existing save/lease/exit hooks to finish.
    os.kill(0, signal.SIGTERM)
    deadline = time.monotonic() + 10
    if wait(timeout=10):
        # A stage child may have ignored TERM even though its parent exited.
        # Only on an interrupt, check for survivors while our membership
        # still pins the group. Never act on a numeric group from disk.
        while True:
            with subprocess.Popen(['ps', '-axo', 'pid=,pgid=,stat='], stdout=subprocess.PIPE, text=True) as ps:
                rows = ps.communicate()[0]
            if ps.returncode:
                Path('stop-failed').touch()
                return
            if not any(int(group) == os.getpgrp() and int(member) not in (os.getpid(), ps.pid)
                       and not state.startswith('Z') for member, group, state in
                       (line.split() for line in rows.splitlines())):
                return
            if time.monotonic() >= deadline:
                break
            time.sleep(0.2)
    Path('escalated').touch()
    os.kill(0, signal.SIGKILL)


def index(folder, ended=False):
    """Keep /changed proportional to live runs, not lifetime run count."""
    base = folder.parent
    live = private(base / 'active', True) / folder.name
    if not ended:
        live.touch()
        return
    with (base / 'history.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        history = base / 'recent'
        keys = []
        if history.exists():
            keys = file_text(history).splitlines()
        temp = base / ('.recent-' + folder.name)
        temp.write_text('\n'.join([folder.name] + keys[:11]))
        temp.replace(history)
        live.unlink()


def snapshot(folder):
    private(folder)
    rec = json.loads(file_text(folder / 'info'))
    if (not isinstance(rec, dict) or rec.get('id') != folder.name
            or type(rec.get('pid')) is not int or not 1 < rec['pid'] < 2**31
            or type(rec.get('started')) is not int or type(rec.get('issue')) is not int
            or type(rec.get('visible')) is not bool or type(rec.get('detached')) is not bool
            or not all(isinstance(rec.get(k), str) for k in ('slug', 'worktree', 'owner'))):
        raise ValueError('invalid run')
    rec.update(stage='admitted', status='Running', result='', log=str(folder / 'log'))
    with contextlib.suppress(FileNotFoundError):
        stage, issue = file_text(folder / 'stage').split()
        rec.update(stage=stage, issue=int(issue))
    if (folder / 'stop').exists():
        rec['status'] = 'Stop requested'
    with contextlib.suppress(FileNotFoundError):
        rec['result'] = file_text(folder / 'result').strip()
    if (folder / 'stop-failed').exists():
        rec['status'] = 'Stop failed'
    elif (folder / 'ended').exists():
        result = rec['result']
        rec['status'] = ('Stopped' if result in ('stop-requested', 'aborted') else
                         'Completed' if result.startswith('ok:') else 'Failed' if result else 'Interrupted')
    else:
        try:
            fd = locked(folder / 'live', create=False)
        except BlockingIOError:
            return rec
        os.close(fd)
        rec['status'] = 'Stale'
        if (folder / 'escalated').exists():
            rec['status'] = 'Stop failed'
            try:
                os.killpg(rec['pid'], 0)  # existence only, never signal a saved identity
            except ProcessLookupError:
                rec.update(status='Stopped', result='aborted')
    return rec


def records(only=None, dashboard=True):
    found = []
    try:
        base = root()
        keys = set(os.listdir(private(base / 'active')))
        with contextlib.suppress(FileNotFoundError):
            keys.update(file_text(base / 'recent').splitlines())
        for key in keys:
            if not ID.fullmatch(key):
                continue
            with contextlib.suppress(OSError, ValueError, TypeError, KeyError, RecursionError):
                rec = snapshot(base / key)
                if (not dashboard or rec['visible']) and (not only or rec['slug'] == only):
                    found.append(rec)
    except OSError:
        return []
    found.sort(key=lambda rec: rec['started'], reverse=True)
    return found


def lookup(key):
    if not isinstance(key, str) or not ID.fullmatch(key):
        raise ValueError('invalid run ID')
    return private(root() / key)


def stop(key, immediate=False, seen=None):
    folder = lookup(key)
    with contextlib.ExitStack() as stack:
        guard = os.open(folder, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        stack.callback(os.close, guard)
        fcntl.flock(guard, fcntl.LOCK_EX)
        rec = snapshot(folder)
        if seen is not None:
            if not rec['visible']:
                raise PermissionError('private run')
            if seen != '%d:%s' % (rec['issue'], rec['stage']):
                raise ValueError('stale card')
        if rec['status'] not in LIVE or rec['result']:
            raise ValueError('stale or finished run')
        if (folder / 'stop').exists() and (not immediate or (folder / 'now').exists()):
            return 'Stop requested'
        if immediate and not (folder / 'now').exists():
            fd = os.open(folder / 'interrupt', os.O_WRONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
            try:
                info = os.fstat(fd)
                if (not stat.S_ISFIFO(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1
                        or info.st_mode & 0o077):
                    raise PermissionError('unsafe channel')
                (folder / 'now').touch(mode=0o600, exist_ok=False)
                try:
                    os.write(fd, b'!')
                except OSError:
                    (folder / 'now').unlink()
                    raise
            finally:
                os.close(fd)
        (folder / 'stop').touch(mode=0o600)
    return 'Stop requested'


if __name__ == '__main__':
    os.umask(0o077)
    action, *args = sys.argv[1:]
    try:
        if action == 'detach':
            detach(args[0], args[1], args[2:])
        elif action == 'watch':
            watch(*args)
        elif action == 'list':
            print(json.dumps(records(dashboard=False)))
        elif action == 'status':
            print(json.dumps(snapshot(lookup(args[0]))))
        elif action == 'logs':
            print(file_text(lookup(args[0]) / 'log'), end='')
        elif action == 'stop':
            print(stop(args[0], args[1:] == ['--now']))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit('run control unavailable: %s' % error)
