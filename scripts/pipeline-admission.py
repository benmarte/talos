"""Host-wide admission slots shared by every driver of this machine (#1727).

    python3 -I pipeline-admission.py run --pool P --slots N [--mode M] -- CMD...
    python3 -I pipeline-admission.py try --pool P --slots N [--mode M]
    python3 -I pipeline-admission.py observe --pool P --slots N --sample S [--hard]

`run` holds one of the pool's N slots while CMD runs, waiting when all are
taken. A slot is a kernel lock (flock) on a file: a holder that dies frees it,
so there are no stale leases, and a waiter sleeps in the kernel, not in a poll
loop. Waiters queue at one turnstile, so a newcomer cannot overtake them.
`try` says whether a slot is free now (exit 0) and claims nothing.

With --mode adaptive the pool may use fewer than N slots, never fewer than one:
the limit drops by one after SUSTAIN_S of pressure and recovers by one after
twice as long with headroom. `verify` samples the load average per CPU at each
claim; a provider pool is told by `observe` (quota exhaustion is --hard: it
lowers at once, once per SUSTAIN_S). An unreadable signal changes nothing.

State lives in $TALOS_ADMISSION_DIR, else ${TALOS_HOME:-~/.talos}/admission.
An unusable directory admits without a claim: slots pace work, they gate none.
"""
import argparse
import fcntl
import json
import os
import queue
import re
import signal
import subprocess
import sys
import threading
import time

SUSTAIN_S = 120
STALE_S = 900  # samples further apart than this are not one sustained stretch
HIGH_LOAD, LOW_LOAD = 1.0, 0.75  # 1-minute load per CPU
HELD = "TALOS_ADMISSION_HELD"


def directory():
    path = os.environ.get("TALOS_ADMISSION_DIR") or os.path.join(
        os.environ.get("TALOS_HOME") or os.path.join(os.path.expanduser("~"), ".talos"), "admission")
    os.makedirs(path, mode=0o700, exist_ok=True)
    return path


def open_locked(path, wait=True):
    """An fd holding an exclusive lock on `path`, or None when `wait` is off and
    another holder has it. Closing the fd releases the lock."""
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX if wait else fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        os.close(fd)
        return None
    return fd


def load_sample():
    raw = os.environ.get("TALOS_ADMISSION_LOAD")
    try:
        load = float(raw) if raw else os.getloadavg()[0] / os.cpu_count()
    except (OSError, ValueError, TypeError):
        return "unknown"
    return "pressured" if load > HIGH_LOAD else "headroom" if load < LOW_LOAD else "neutral"


def observe(root, pool, slots, sample=None, now=None, hard=False):
    """The pool's adaptive limit, after `sample` if one is given."""
    base = os.path.join(root, pool)
    lock = open_locked(base + ".state.lock")
    try:
        try:
            with open(base + ".state.json", encoding="utf-8") as f:
                state = json.load(f)
            limit = min(slots, max(1, int(state["limit"])))
        except (OSError, ValueError, TypeError, KeyError):
            state, limit = {}, slots
        if sample is None:
            return limit
        now = time.time() if now is None else now
        kind = sample if sample in ("pressured", "headroom") else None
        since = state.get("since")
        if kind != state.get("kind") or since is None or now - state.get("seen", now) > STALE_S:
            since = now
        dropped = state.get("dropped")
        if hard:
            if dropped is None or now - dropped >= SUSTAIN_S:
                limit, dropped = max(1, limit - 1), now
            since = now
        elif kind == "pressured" and now - since >= SUSTAIN_S:
            limit, since = max(1, limit - 1), now
        elif kind == "headroom" and now - since >= 2 * SUSTAIN_S:
            limit, since = min(slots, limit + 1), now
        with open(base + ".state.json.tmp", "w", encoding="utf-8") as f:
            json.dump(dict(limit=limit, kind=kind, since=since, seen=now, dropped=dropped), f)
        os.replace(base + ".state.json.tmp", base + ".state.json")
        return limit
    finally:
        os.close(lock)


def slot(root, pool, i, wait=False):
    return open_locked(os.path.join(root, "%s.%d" % (pool, i)), wait)


def free_slot(root, pool, limit):
    for i in range(limit):
        fd = slot(root, pool, i)
        if fd is not None:
            return fd
    return None


def first_slot(root, pool, limit):
    """Wait for whichever of the slots frees first: one blocked thread each. The
    threads that win later give their slot straight back."""
    got, guard, taken = queue.Queue(), threading.Lock(), []

    def wait(i):
        fd = slot(root, pool, i, wait=True)
        with guard:
            if taken:
                os.close(fd)
                return
            taken.append(fd)
        got.put(fd)

    for i in range(limit):
        threading.Thread(target=wait, args=(i,), daemon=True).start()
    return got.get()


def claim(root, pool, slots, mode):
    """The fd of a held slot. A wait is recorded: it is the pressure the
    throughput report shows."""
    turn = open_locked(os.path.join(root, pool + ".turnstile"))
    try:
        limit = slots
        if mode == "adaptive":
            # A provider claim is a headroom sample: exhaustion arrives by --hard.
            limit = observe(root, pool, slots, load_sample() if pool == "verify" else "headroom")
        fd = free_slot(root, pool, limit)
        if fd is None:
            began = time.time()
            fd = first_slot(root, pool, limit)
            waited = int(time.time() - began)
            print("talos:admission pool=%s waited_s=%d" % (pool, waited), file=sys.stderr, flush=True)
            record = {"event": "admission_wait", "pool": pool, "waited_s": waited, "limit": limit,
                      "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}
            with open(os.path.join(root, "log.jsonl"), "a", encoding="utf-8") as f:
                f.write(json.dumps(record) + "\n")
        return fd
    finally:
        os.close(turn)


def run(args):
    env = dict(os.environ)
    held = env.get(HELD, "").split()
    fd = None
    # A nested claim of a pool already held would wait on its own parent.
    if args.pool not in held:
        try:
            fd = claim(directory(), args.pool, args.slots, args.mode)
            env[HELD] = " ".join(held + [args.pool])
        except OSError as e:
            print("talos:admission unavailable, running unadmitted: %s" % e, file=sys.stderr)
    child = subprocess.Popen(args.command, env=env)  # the lock fd is not inherited
    # Ctrl-C reaches the child through the process group: forwarding it too
    # would interrupt the child twice.
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    for number in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(number, lambda n, _frame: child.send_signal(n))
    code = child.wait()
    if fd is not None:
        os.close(fd)
    return 128 - code if code < 0 else code


def main(argv):
    command = []
    if "--" in argv:
        argv, command = argv[:argv.index("--")], argv[argv.index("--") + 1:]
    parser = argparse.ArgumentParser(prog="pipeline-admission.py")
    parser.add_argument("verb", choices=("run", "try", "observe"))
    parser.add_argument("--pool", required=True)
    parser.add_argument("--slots", type=int, required=True)
    parser.add_argument("--mode", default="static")
    parser.add_argument("--sample", default="unknown")
    parser.add_argument("--now", type=float)
    parser.add_argument("--hard", action="store_true")
    args = parser.parse_args(argv)
    if not re.fullmatch(r"[A-Za-z0-9_-]{1,80}", args.pool) or args.slots < 1 or (args.verb == "run") != bool(command):
        parser.error("need a plain --pool name, --slots above 0, and `-- CMD` with run only")
    args.command = command
    signal.signal(signal.SIGINT, signal.SIG_DFL)  # an interrupted waiter just dies
    if args.verb == "run":
        return run(args)
    try:
        root = directory()
        if args.verb == "observe":
            print(observe(root, args.pool, args.slots, args.sample, args.now, args.hard))
            return 0
        limit = observe(root, args.pool, args.slots) if args.mode == "adaptive" else args.slots
        fd = free_slot(root, args.pool, limit)
    except OSError:
        return 0
    if fd is None:
        return 1
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
