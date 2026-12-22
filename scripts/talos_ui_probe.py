"""talos_ui_probe.py -- no file that never answers may hang the dashboard (#1705).

open() can block for good: macOS holding a privacy prompt, a network volume
that went away, a named pipe. So before a request reads a project, the files it
reads are opened here on a daemon thread; a project with one that does not answer
within LIMIT_S is left out of that request and named on the page. A blocked read
keeps its one thread: later requests start no other while it is still blocked.
A path the config names (events.path) is asked where it is resolved, answers().
Stdlib only, and nothing of Talos at import: the modules that read ask it.
"""

import os
import stat
import threading
import time

LIMIT_S = 3.0  # how long one file or folder may take to answer
MAX_BLOCKED = 4  # threads one question may leave blocked, its path replaced each time

_lock = threading.Lock()
_jobs = {}  # key: the job still going
_replaced = {}  # key: older jobs, blocked on what is no longer at their path
_request = threading.local()
_serving = False  # begin() was called: this process is the server


class Silent(OSError):
    """A file a project's page needs did not answer."""


def _identity(path):
    try:
        found = os.stat(path)
    except OSError:
        return None
    return found.st_dev, found.st_ino, found.st_mode


class _Job:
    """fn(step) on its own thread; step(path) opens path first, so a block is
    timed, and known, by the path it is on."""

    def __init__(self, key, fn):
        self.done = threading.Event()
        self.path, self.opened, self.since = None, None, time.monotonic()
        self.value, self.error = None, None
        threading.Thread(target=self._run, args=(key, fn), daemon=True).start()

    def _run(self, key, fn):
        try:
            self.value = fn(self.step)
        except Exception as error:  # an error is an answer
            self.error = error
        finally:
            with _lock:
                if _jobs.get(key) is self:
                    del _jobs[key]
            self.done.set()

    def step(self, path):
        """Open the file or folder at path, as its reader will; True for a folder."""
        self.path, self.opened, self.since = path, None, time.monotonic()
        self.opened = _identity(path)
        mode = self.opened[2] if self.opened else 0
        try:
            if stat.S_ISDIR(mode):
                with os.scandir(path) as entries:
                    next(entries, None)
            elif stat.S_ISREG(mode) or stat.S_ISFIFO(mode):
                with open(path, "rb") as handle:
                    handle.read(1)
        except OSError:
            pass
        return stat.S_ISDIR(mode)

    def blocked(self):
        return not self.done.is_set() and time.monotonic() - self.since >= LIMIT_S

    def answered(self):
        while not self.done.wait(max(self.since + LIMIT_S - time.monotonic(), 0)):
            if self.blocked():
                return False
        return True


def _going(key, fn):
    """The job still going for key, else a new one."""
    with _lock:
        job = _jobs.get(key)
        if job is None:
            job = _jobs[key] = _Job(key, fn)
        return job


def _start(asked):
    """The job that answers each (key, fn) of asked."""
    jobs = [_going(key, fn) for key, fn in asked]
    # Another file at a blocked path, or none, is worth asking again. Asked on
    # threads too (the stat of a volume that went away blocks like its open), and
    # all before the first is waited for: together they cost one LIMIT_S.
    looks = [(n, job, _going(("stat", job.path), lambda step, path=job.path: _identity(path)))
             for n, job in enumerate(jobs) if job.blocked() and job.path is not None]
    for n, job, look in looks:
        if not look.answered() or look.value == job.opened:
            continue
        key, fn = asked[n]
        with _lock:
            if _jobs.get(key) is job:
                held = [one for one in _replaced.get(key, ()) if not one.done.is_set()]
                if len(held) < MAX_BLOCKED - 1:
                    _replaced[key] = held + [job]
                    _jobs[key] = _Job(key, fn)
            jobs[n] = _jobs.get(key, job)
    return jobs


def call(key, fn):
    """(True, fn(step)), or (False, None) when it did not answer in LIMIT_S.
    Callers that ask the same key at once share one thread."""
    job = _start([(key, fn)])[0]
    if not job.answered():
        return False, None
    if job.error:
        raise job.error
    return True, job.value


def _tree(step, folder):
    """Every file and folder under folder, linked folders not followed."""
    if not step(folder):
        return
    try:
        names = os.listdir(folder)
    except OSError:
        return
    for name in names:
        path = os.path.join(folder, name)
        if os.path.islink(path):
            step(path)
        else:
            _tree(step, path)


def _checkout(step, root, files):
    """What a page reads of the checkout at root, besides files."""
    # imported here: both of these read files, and so ask this module
    import talos_mission_control
    import talos_ui_answers

    dotgit = os.path.join(root, ".git")
    for path in [root, dotgit, *files, *(os.path.join(root, name)
                                          for name in talos_ui_answers.CONFIG_NAMES + (".env",))]:
        step(path)
    if not os.path.isdir(root):
        return
    gitdir = dotgit
    if os.path.isfile(dotgit):  # a linked worktree or a submodule
        with open(dotgit, "rb") as handle:
            named = handle.read().partition(b"gitdir:")[2].strip()
        gitdir = os.path.join(root, os.fsdecode(named))
    step(os.path.join(gitdir, "commondir"))
    step(os.path.join(gitdir, "HEAD"))
    state = talos_mission_control.git_state_dir(root)
    for path in (os.path.join(os.path.dirname(os.path.dirname(state)), ".talos", "providers.json"),
                 os.path.join(state, "events.jsonl"), os.path.join(state, "state.json"),
                 os.path.join(os.path.dirname(state), "config")):
        step(path)
    for folder in (os.path.join(state, "lanes"), os.path.join(state, "observers"), os.path.join(root, "scorers")):
        _tree(step, folder)


def projects(wanted):
    """The keys of wanted, {key: (root, [files])}, whose files did not answer.
    Asked side by side: several of them cost one LIMIT_S, not one each."""
    keys = [key for key, (root, _) in wanted.items() if root]
    jobs = _start([(("checkout", root, tuple(files)),
                    lambda step, root=root, files=files: _checkout(step, root, files))
                   for root, files in (wanted[key] for key in keys)])
    return frozenset(key for key, job in zip(keys, jobs) if not job.answered())


def answers(path):
    """Whether the file or folder at path answers within LIMIT_S; always True
    outside the server."""
    return not _serving or call(("file", path), lambda step: step(path))[0]


def files(paths):
    """The first of paths that did not answer, None when all of them did."""
    def walk(step):
        for path in paths:
            step(path)
    job = _start([(("files",) + tuple(paths), walk)])[0]
    return None if job.answered() else job.path


def begin(find):
    """This thread's next request: find() answers silent() once, when asked."""
    global _serving
    _serving = True
    _request.find, _request.found = find, None


def mark(slug):
    """A read of this request found slug silent after silent() was asked."""
    _request.found = silent() | {slug}


def silent():
    """The slugs whose files did not answer, for the request this thread serves;
    none outside the server."""
    if getattr(_request, "find", None) is None:
        return frozenset()
    if _request.found is None:
        _request.found = _request.find()
    return _request.found
