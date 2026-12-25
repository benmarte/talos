#!/usr/bin/env python3
"""Did this checkout push, or did a sibling only fetch (#1691)?

Worktrees share refs/remotes, so another lane's fetch moves the refs that the
write guard of pipeline-agent.sh (_fo_wrote) compares.

  snapshot   the time, then "<sha> <ref>" per remote-tracking ref, on stdout
  check      that snapshot on stdin; exit 0 only when no ref moved since, or
             every move is proven to be a fetch of work that is not this
             checkout's. Anything else, an error too, is non-zero: a push.

A fetch is proven by the ref's own reflog: git writes "update by push" there for
a push. A deleted ref has no reflog left, so it is never proven. The branch
checked out here, and commits made here that reached a remote some other way (a
push to a URL moves no ref until the next fetch), are never a sibling's.
"""
import re
import subprocess
import sys
import time

# A symbolic ref (origin/HEAD) moves with its target, which is listed itself.
FORMAT = "--format=%(if)%(symref)%(then)%(else)%(objectname) %(refname)%(end)"
ENTRY = re.compile(rb"([0-9a-f]+) \S*?@\{(\d+)\} (.*)")
FETCHED = re.compile(rb"(?:fetch|pull)(?: .*)?: (?:storing (?:head|ref)|fast-forward|forced-update)")


def git(*args, lines=()):
    done = subprocess.run(("git",) + args, input=b"".join(line + b"\n" for line in lines),
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    return done.returncode, [line for line in done.stdout.split(b"\n") if line]


def by_ref(lines):
    return {ref: sha for sha, ref in (line.split(b" ", 1) for line in lines)}


def fetched(ref, old, new, since):
    """Every reflog entry of <ref> after the snapshot is a fetch."""
    rc, lines = git("reflog", "show", "--date=unix", "--format=%H %gd %gs", ref, "--")
    entries = [ENTRY.fullmatch(line) for line in lines]
    if rc or not entries or None in entries or entries[0].group(1) != new:
        return False
    for entry in entries:   # newest first
        if entry.group(1) == old and int(entry.group(2)) <= since:
            return True
        if not FETCHED.fullmatch(entry.group(3)):
            return False
    return old is None


def head_branch():
    """The branch checked out here, b"" on a detached HEAD, None when git cannot say."""
    rc, name = git("symbolic-ref", "-q", "HEAD")
    if rc == 0 and len(name) == 1 and name[0].startswith(b"refs/heads/"):
        return name[0][len(b"refs/heads/"):]
    # Exit 1 is "not a symbolic ref"; a second read has to agree that it is none.
    if rc == 1 and git("rev-parse", "--symbolic-full-name", "HEAD") == (0, [b"HEAD"]):
        return b""
    return None


def check(snapshot):
    since, old = int(snapshot[0]), by_ref(line for line in snapshot[1:] if line)
    rc, listing = git("for-each-ref", FORMAT, "refs/remotes")
    if rc:
        return False
    new = by_ref(listing)
    moved = [ref for ref in set(old) | set(new) if old.get(ref) != new.get(ref)]
    if not moved:
        return True
    branch = head_branch()
    if branch is None:
        return False
    for ref in moved:
        if ref not in new or (branch and ref.endswith(b"/" + branch)):
            return False
        if not fetched(ref, old.get(ref), new[ref], since):
            return False
    known = [b"^" + sha for sha in set(old.values())]
    rc, here = git("log", "-g", "--format=%H", "HEAD", "--")
    if rc or not here:
        return False
    rc_local, local = git("rev-list", "--stdin", lines=here + known)
    rc_arrived, arrived = git("rev-list", "--stdin", lines=[new[ref] for ref in moved] + known)
    return not rc_local and not rc_arrived and not set(local) & set(arrived)


if __name__ == "__main__":
    if sys.argv[1:] == ["snapshot"]:
        now = b"%d" % time.time()
        status, listing = git("for-each-ref", FORMAT, "refs/remotes")
        sys.stdout.buffer.write(b"\n".join([now] + listing) + b"\n")
        sys.exit(status)
    if sys.argv[1:] == ["check"]:
        sys.exit(0 if check(sys.stdin.buffer.read().split(b"\n")) else 1)
    sys.exit("usage: pipeline-push-proof.py <snapshot|check>")
