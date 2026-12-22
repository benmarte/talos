#!/usr/bin/env python3
"""talos_ui_answers.py -- the resolver answers the served dashboard keeps (#1414).

`pipeline-config.sh --show` and `pipeline-agent.sh --resolve-roles` cost most of a
page load, so the server keeps each answer in memory and gives it again while
everything it was read from is unchanged. A page never shows a setting a run would
not use: a failed or partial answer is not kept, and what cannot be told to be
unchanged is asked again.
"""

import concurrent.futures
import datetime
import hashlib
import json
import os
import re
import shutil
import tempfile
import threading

import talos_mission_control

CONFIG_NAMES = ("talos.pipeline.json", "talos.pipeline.yml", "talos.pipeline.yaml")
# pipeline-config.sh's _RUNNER_CLI: a CLI that appears or goes changes the profile a run takes.
RUNNER_CLIS = ("claude", "pi", "codex", "gemini", "agy")
# Variables that send git elsewhere than the files stamp() reads.
GIT_ELSEWHERE = ("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR")
# What a loader says when it went on without something it could not read.
SKIPPED = re.compile(r"unreadable|refusing|Traceback|reason=partial-read")


def stat_of(path):
    """What a change of the thing at path changes, None when nothing is there.
    Raises OSError when that cannot be told."""
    found = []
    for look in (os.lstat, os.stat):  # a link, then what it names
        try:
            one = look(path)
        except (FileNotFoundError, NotADirectoryError):
            break
        found.append((one.st_mode, one.st_uid, one.st_ino, one.st_size, one.st_mtime_ns, one.st_ctime_ns))
    return tuple(found) or None


def read(path):
    """The bytes of the file at path, None when there is no file."""
    if not os.path.isfile(path):
        return None
    with open(path, "rb") as f:
        return f.read()


def file_of(path):
    """stat_of plus the content: a coarse clock can give two writes one time."""
    data = read(path)
    return stat_of(path), None if data is None else hashlib.sha256(data).digest()


def projects_of(path, entries):
    """The map index's slugs and roots, all a resolver reads of it: a run rewrites
    the rest at every stage. A live poll already read the index to choose projects."""
    if entries is None:
        data = read(path)
        if data is None:
            return None
        try:
            entries = json.loads(data)
        except ValueError:
            return hashlib.sha256(data).digest()
        if not isinstance(entries, dict):
            return hashlib.sha256(data).digest()
    return tuple(sorted((slug, os.path.realpath(str(entry.get("root"))) if isinstance(entry, dict) else "")
                        for slug, entry in entries.items()))


def marks_of(path):
    """providers.json and the marks in it that still hold: one runs out with no write."""
    data = read(path)
    if data is None:
        return None
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    try:
        held = tuple(sorted(name for name, mark in json.loads(data).items()
                            if isinstance(mark, dict) and str(mark.get("down_until")) > now))
    except (ValueError, AttributeError):
        held = ()
    return hashlib.sha256(data).digest(), held


def checkout_of(folder):
    """(top, git dir, common git dir) of the checkout holding folder, None outside one."""
    top = os.path.realpath(folder)
    while not os.path.lexists(os.path.join(top, ".git")):
        if os.path.dirname(top) == top:
            return None
        top = os.path.dirname(top)
    gitdir = os.path.join(top, ".git")
    named = re.match(rb"gitdir:\s*(.+)", read(gitdir) or b"")
    if named:
        gitdir = os.path.join(top, os.fsdecode(named.group(1).strip()))
    return top, gitdir, os.path.dirname(talos_mission_control.git_state_dir(top))


def shared_stamp(env, scripts, entries=None):
    """Resolver inputs shared by all projects in a dashboard poll."""
    home = env.get("TALOS_HOME") or os.path.join(env.get("HOME", ""), ".talos")
    hermes = env.get("TALOS_HERMES_ENV", os.path.join(env.get("HOME", ""), ".hermes", ".env"))
    files = [os.path.join(home, name) for name in CONFIG_NAMES + (".env",)] + [hermes]
    try:
        return (tuple(shutil.which(name, path=env.get("PATH")) for name in RUNNER_CLIS),
                tuple((name, stat_of(os.path.join(scripts, name))) for name in sorted(os.listdir(scripts))),
                tuple("folder" if os.path.isdir(path) else file_of(path) for path in files),
                projects_of(os.path.join(home, "maps", "index.json"), entries))
    except (OSError, ValueError):
        return None


def project_stamp(root, env):
    """Only the inputs specific to this checkout and its config pointer."""
    if any(env.get(name) for name in GIT_ELSEWHERE):
        return None
    files = []
    try:
        repo = checkout_of(root) if root else None
        # The folder asked in and its checkout's top, one and the same for most.
        for folder in dict.fromkeys([root, repo[0] if repo else root] if root else []):
            files += [os.path.join(folder, name) for name in CONFIG_NAMES + (".env",)]
        if env.get("PIPELINE_CONFIG"):
            files.append(os.path.join(root, env["PIPELINE_CONFIG"]))
        marks = None
        if repo:
            top, gitdir, common = repo
            files += [os.path.join(top, ".git"), os.path.join(gitdir, "HEAD"), os.path.join(gitdir, "commondir")]
            marks = marks_of(os.path.join(os.path.dirname(common), ".talos", "providers.json"))
        # A directory's own times move at every git command: its content is named above.
        return tuple("folder" if os.path.isdir(path) else file_of(path) for path in files), marks
    except (OSError, ValueError):
        return None


def stamp(root, env, scripts):
    """A resolver answer is reusable only when both sets of inputs are known.
    Unlike one poll, each cache check needs a fresh read, even after a resolver ran."""
    project = project_stamp(root, env)
    if project is None:
        return None
    shared = shared_stamp(env, scripts)
    return None if shared is None else (shared, project)


def whole(argv, answer):
    """Whether answer is a resolver's success with nothing missing."""
    if answer is None or answer[0] != 0 or not answer[1] or SKIPPED.search(answer[2]):
        return False
    if "--resolve-roles" not in argv:
        return True
    roles = talos_mission_control.parse_roles(answer[1])
    # model=auto was asked of a gateway (#1216): nothing here says when that changes.
    return all(role in roles and not re.match(r"auto(\(|\Z)", roles[role]["model"])
               for role in argv[argv.index("--resolve-roles") + 1:])


class Answers:
    """The kept answers of one server. run(argv, cwd, env) asks a resolver and
    returns (rc, stdout, stderr), or None; scripts is the folder the resolvers
    are in."""

    def __init__(self, run, scripts):
        self.run, self.scripts = run, scripts
        self.lock = threading.Lock()
        self.kept = {}    # question: (stamp, answer)
        self.asking = {}  # question: (stamp, Future)

    def ask(self, argv, root, env):
        """run's answer in the checkout at root ("" for an empty directory outside
        any repository): the kept one while nothing it was read from changed. Loads
        that ask at once share one call."""
        question = (tuple(argv), root, tuple(sorted(env.items())))
        now = stamp(root, env, self.scripts)
        flight = mine = (now, concurrent.futures.Future())
        with self.lock:
            if now is not None:
                if question in self.kept and self.kept[question][0] == now:
                    return self.kept[question][1]
                if question in self.asking and self.asking[question][0] == now:
                    flight, mine = self.asking[question], None
                else:
                    self.asking[question] = mine
        if mine is None:
            try:  # another request's call may end after this one's limit (#1705)
                return flight[1].result(talos_mission_control.call_timeout())
            except concurrent.futures.TimeoutError:
                return None
        try:
            answer = self._run(argv, root, env)
            # Looked at again: a change made while the resolver ran is not kept.
            if now is not None and whole(argv, answer) and stamp(root, env, self.scripts) == now:
                with self.lock:
                    self.kept[question] = (now, answer)
            flight[1].set_result(answer)
            return answer
        except BaseException as error:
            flight[1].set_exception(error)
            raise
        finally:
            with self.lock:
                if self.asking.get(question) is mine:
                    del self.asking[question]

    def _run(self, argv, root, env):
        if root:
            return self.run(argv, root, env)
        try:
            empty = tempfile.mkdtemp(prefix="talos-settings-scope-")
        except OSError:
            return None
        try:  # and no parent repository stands in
            return self.run(argv, empty, dict(env, GIT_CEILING_DIRECTORIES=empty))
        finally:
            shutil.rmtree(empty, ignore_errors=True)
