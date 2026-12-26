"""Opt-in, same-user live lane snapshots (#1713). No checkout or config discovery.

A run owns one file for its lifetime (its pid survives a continuation by exec).
Only the local UI reads these; a worktree is display text, never a read target.
"""

import contextlib
import json
import os
import re
import stat
import sys
import time

if __name__ == "__main__":
    sys.dont_write_bytecode = True
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from talos_judge import RUN_STALE_AFTER, parse_ts, pid_alive


_LIMIT = 16 * 1024
_FILE = re.compile(r"lane-([1-9][0-9]{0,9})\.json")
_NAME = re.compile(r"[A-Za-z0-9_-]{1,100}")
_RUNNERS = ("claude", "pi", "codex", "gemini", "antigravity", "custom")


@contextlib.contextmanager
def _directory(create=False):
    path = os.environ.get("TALOS_FLEET_DIR", "").rstrip("/")
    if not os.path.isabs(path) or not path.isprintable() or {".", ".."}.intersection(path.split("/")):
        yield None
        return
    if create:
        with contextlib.suppress(FileExistsError):
            os.mkdir(path, 0o700)
    fd = os.open(path, os.O_DIRECTORY | os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        info = os.fstat(fd)
        yield fd if info.st_uid == os.getuid() and stat.S_IMODE(info.st_mode) == 0o700 else None
    finally:
        os.close(fd)


def _valid(rec):
    def positive(value):
        return type(value) is int and 0 < value < 2**63

    def text(key):
        value = rec.get(key)
        return value if isinstance(value, str) else ""

    slug, wt, ts = text("slug"), text("worktree"), text("ts")
    return (0 < len(slug) <= 512 and re.fullmatch(r"[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+", slug)
            and not {".", ".."}.intersection(slug.split("/"))
            and 1 < len(wt) <= 4096 and os.path.isabs(wt) and wt.isprintable()
            and os.path.normpath(wt) == wt and _NAME.fullmatch(text("role"))
            and positive(rec.get("issue")) and positive(rec.get("pid"))
            and ("pr" not in rec or positive(rec["pr"]))
            and ("profile" not in rec or _NAME.fullmatch(text("profile")))
            and ("runner" not in rec or text("runner") in _RUNNERS)
            and re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", ts)
            and parse_ts(ts) and rec.get("stage_start") == ts)


def _read(folder, name):
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=folder)
        try:
            info = os.fstat(fd)
            if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1
                    or stat.S_IMODE(info.st_mode) != 0o600 or not 0 < info.st_size <= _LIMIT):
                return None
            raw = os.read(fd, info.st_size + 1)
        finally:
            os.close(fd)
        rec = json.loads(raw.decode("utf-8"))
        if (isinstance(rec, dict) and _valid(rec) and name == "lane-%d.json" % rec["pid"]
                and rec.keys() <= {"pid", "worktree", "role", "issue", "pr", "stage_start", "ts", "slug", "profile", "runner"}):
            return rec
    except (OSError, ValueError, RecursionError):
        pass
    return None


def _replace(folder, name, rec):
    raw = json.dumps(rec).encode("ascii")
    if len(raw) > _LIMIT or not _valid(rec):
        return
    tmp = ".%s.%s" % (name, os.urandom(8).hex())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600, dir_fd=folder)
    try:
        with os.fdopen(fd, "wb") as out:
            out.write(raw)
        os.replace(tmp, name, src_dir_fd=folder, dst_dir_fd=folder)
    finally:
        with contextlib.suppress(FileNotFoundError):
            os.unlink(tmp, dir_fd=folder)


def publish(slug, lane):
    """Called once per dispatch, before the runner resolves its connection."""
    with _directory(create=True) as folder:
        if folder is None:
            return
        rec = {key: lane[key] for key in ("pid", "worktree", "role", "issue", "pr", "stage_start", "ts") if key in lane}
        rec["slug"] = slug
        if not _valid(rec):
            return
        _replace(folder, "lane-%d.json" % rec["pid"], rec)
        # A crashed process cannot clear its record. Reap old files only on
        # publication, never on a UI read, and never touch another live owner.
        cutoff = time.time() - RUN_STALE_AFTER.total_seconds()
        for name in os.listdir(folder):
            match = _FILE.fullmatch(name)
            if match and not pid_alive(int(match[1])):
                with contextlib.suppress(OSError):
                    if os.stat(name, dir_fd=folder, follow_symlinks=False).st_mtime < cutoff and _read(folder, name):
                        os.unlink(name, dir_fd=folder)


def clear(pid, worktree):
    with _directory() as folder:
        if folder is not None:
            name = "lane-%d.json" % pid
            rec = _read(folder, name)
            if rec and rec["worktree"] == worktree:
                os.unlink(name, dir_fd=folder)


def connection(pid, role, issue, key):
    """The actual selected connection, including a borrowed profile or failover."""
    with _directory() as folder:
        if folder is None:
            return
        name = "lane-%d.json" % pid
        rec = _read(folder, name)
        if not rec or rec["role"] != role or rec["issue"] != issue:
            return
        rec.pop("profile", None)
        profile, _, runner = key.rpartition(":")
        if profile.startswith("profile:") and _NAME.fullmatch(profile[8:]):
            rec["profile"] = profile[8:]
        if runner in _RUNNERS:
            rec["runner"] = runner
            _replace(folder, name, rec)


def _live_runs():
    """The runs whose driver holds its control lock now (talos_runs.snapshot)."""
    import talos_runs  # only a lane older than RUN_STALE_AFTER needs it
    return [run for run in talos_runs.records() if run["status"] in talos_runs.LIVE and not run["result"]]


def _driven(rec, ts, runs):
    """Whether a live run published this record. A pid alone may be reused: the
    run must own the pid and the issue, and have started before the record."""
    return any(run["pid"] == rec["pid"] and run["issue"] == rec["issue"] and run["slug"] == rec["slug"]
               and run["started"] // 10**9 <= int(ts.timestamp()) for run in runs)


def active(now, only=None):
    """Read once per local draw/poll; never follow any path in a record."""
    newest, runs = {}, None
    try:
        with _directory() as folder:
            if folder is None:
                return {}
            for name in os.listdir(folder):
                rec = _read(folder, name) if _FILE.fullmatch(name) else None
                if not rec or (only and rec["slug"] != only):
                    continue
                ts = parse_ts(rec["ts"])
                if ts > now or not pid_alive(rec["pid"]):
                    continue
                if now - ts > RUN_STALE_AFTER:
                    runs = _live_runs() if runs is None else runs
                    if not _driven(rec, ts, runs):
                        continue
                # A replacement may start while its predecessor is clearing.
                key = rec["slug"], rec["worktree"]
                other = newest.get(key)
                if not other or (rec["ts"], rec["pid"]) > (other["ts"], other["pid"]):
                    newest[key] = rec
    except OSError:
        return {}
    found = {}
    for key in sorted(newest):
        found.setdefault(key[0], []).append(newest[key])
    return found


if __name__ == "__main__":
    connection(int(os.environ["TALOS_RUN_PID"]), sys.argv[1], int(sys.argv[2]), sys.argv[3])
