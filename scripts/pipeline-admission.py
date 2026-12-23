"""The host-wide limit on concurrent verification (`admission.verify_slots`).

    python3 -I pipeline-admission.py run --slots N -- CMD...
    python3 -I pipeline-admission.py status DIR

`run` holds one of the host's N verify slots while CMD runs. A slot is a kernel
lock on a file, so a holder that exits or is killed frees it. Waiters are served
in the order they queued. A wait looks at local files only: no model, no
provider. It ends with exit 76, nothing run, after TALOS_ADMISSION_WAIT_S seconds
(default: half of verify.timeout_ms as a claude stage caps it) or when `run
--stop` asked (TALOS_ADMISSION_STOP, `<since-ns> <stop file>`).

A wait is not part of the work, so it is recorded for the code around it: with
TALOS_ADMISSION_WAIT_DIR set, each claim keeps a file `<seconds waited> <state>`
there (held, waiting, timeout or stop). The stage supervisor adds the seconds to
the stage timeout; `run` reads `status DIR` (`<total seconds> <latest state>`).

With admission.mode `adaptive` the limit may drop below N, never below one, while
the load stays high, and rises again only after sustained headroom.

State lives in $TALOS_ADMISSION_DIR, else ${TALOS_HOME:-~/.talos}/admission. An
unusable directory admits without a claim: slots pace work, they gate nothing.
"""
import fcntl
import glob
import json
import os
import signal
import subprocess
import sys
import time

GAVE_UP = 76
SLOT_MAX = 64  # the upper bound of admission.verify_slots
SUSTAIN_S = 120
HIGH_LOAD, LOW_LOAD = 1.0, 0.75  # load average per CPU
HELD = "TALOS_ADMISSION_HELD"
HERE = os.path.dirname(os.path.abspath(__file__))


def config(key):
    out = subprocess.run(["bash", os.path.join(HERE, "pipeline-config.sh"), key],
                         stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, text=True)
    return out.stdout.strip()


def directory():
    path = os.environ.get("TALOS_ADMISSION_DIR") or os.path.join(
        os.environ.get("TALOS_HOME") or os.path.join(os.path.expanduser("~"), ".talos"), "admission")
    os.makedirs(path, mode=0o700, exist_ok=True)
    return path


def lock(path, wait=True):
    """An fd holding an exclusive lock on `path`, or None when `wait` is off and
    another process has it. Closing the fd releases it."""
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX if wait else fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        os.close(fd)
        return None
    return fd


def load_averages():
    """The 1, 5 and 15 minute load per CPU, or None when it cannot be read."""
    raw = os.environ.get("TALOS_ADMISSION_LOAD")
    try:
        loads = [float(x) for x in raw.split()] if raw else [x / os.cpu_count() for x in os.getloadavg()]
    except (OSError, ValueError, TypeError):
        return None
    return tuple(loads) if len(loads) == 3 else None


def adaptive(root, slots, loads, now):
    """The adaptive limit after this reading. The 5 and 15 minute figures say
    that a level has lasted, however rarely anyone asks."""
    path = os.path.join(root, "adaptive.json")
    try:
        with open(path, encoding="utf-8") as f:
            state = json.load(f)
        limit, changed = min(slots, max(1, int(state["limit"]))), float(state["changed"])
    except (OSError, ValueError, TypeError, KeyError):
        limit, changed = slots, 0.0
    if loads is None:
        return limit
    one, five, fifteen = loads
    if one > HIGH_LOAD and five > HIGH_LOAD and limit > 1 and now - changed >= SUSTAIN_S:
        limit -= 1
    elif five < LOW_LOAD and fifteen < LOW_LOAD and limit < slots and now - changed >= 2 * SUSTAIN_S:
        limit += 1
    else:
        return limit
    with open(path, "w", encoding="utf-8") as f:
        json.dump({"limit": limit, "changed": now}, f)
    return limit


def take(root, limit):
    """A free slot's fd while fewer than `limit` are held, else None. The held
    ones are counted across every caller's N, so no caller's limit is passed."""
    free, held = [], 0
    for i in range(SLOT_MAX):
        fd = lock(os.path.join(root, "slot.%d" % i), wait=False)
        if fd is None:
            held += 1
        else:
            free.append(fd)
    keep = free.pop(0) if free and held < limit else None
    for fd in free:
        os.close(fd)
    return keep


def is_head(root, ticket):
    """Whether no live waiter queued before `ticket`. A dead one's is removed."""
    for other in sorted(glob.glob(os.path.join(glob.escape(root), "ticket.*"))):
        if other >= ticket:
            break
        fd = lock(other, wait=False)
        if fd is None:
            return False
        os.unlink(other)
        os.close(fd)
    return True


def stop_asked():
    since, _, path = os.environ.get("TALOS_ADMISSION_STOP", "").partition(" ")
    try:
        with open(path, encoding="utf-8") as f:
            return int(f.read().strip()) > int(since)
    except (OSError, ValueError):
        return False


class Record:
    """This claim's file in TALOS_ADMISSION_WAIT_DIR; best effort."""

    def __init__(self):
        where = os.environ.get("TALOS_ADMISSION_WAIT_DIR")
        self.path = where and os.path.join(where, "%020d-%d" % (time.time_ns(), os.getpid()))

    def write(self, seconds, state):
        if not self.path:
            return
        try:
            tmp = os.path.join(os.path.dirname(self.path), ".%d.tmp" % os.getpid())
            os.makedirs(os.path.dirname(self.path), exist_ok=True)
            with open(tmp, "w", encoding="utf-8") as f:
                f.write("%d %s\n" % (seconds, state))
            os.replace(tmp, self.path)
        except OSError:
            pass


def claim(root, slots, mode, max_wait):
    """(fd, seconds waited, "held") or (None, seconds waited, "timeout"|"stop")."""
    record, began = Record(), time.monotonic()
    queue = os.path.join(root, "queue.lock")
    guard = lock(queue)
    seq_path = os.path.join(root, "seq")
    try:
        with open(seq_path, encoding="utf-8") as f:
            seq = int(f.read()) + 1
    except (OSError, ValueError):
        seq = 1
    with open(seq_path, "w", encoding="utf-8") as f:
        f.write(str(seq))
    ticket = os.path.join(root, "ticket.%015d" % seq)
    mine = lock(ticket)
    os.close(guard)
    waited, queued = 0, False
    try:
        while True:
            guard = lock(queue)
            try:
                limit = adaptive(root, slots, load_averages(), time.time()) if mode == "adaptive" else slots
                if is_head(root, ticket):
                    fd = take(root, limit)
                    if fd is not None:
                        record.write(waited, "held")
                        return fd, waited, "held"
            finally:
                os.close(guard)
            elapsed = time.monotonic() - began
            waited = int(elapsed) + 1
            why = "stop" if stop_asked() else "timeout" if elapsed >= max_wait else None
            if why:
                record.write(waited, why)
                return None, waited, why
            record.write(waited, "waiting")
            if not queued:
                queued = True
                print("talos:admission waiting for a verification slot", file=sys.stderr, flush=True)
            time.sleep(0.1 if elapsed < 2 else 0.5)
    finally:
        os.unlink(ticket)
        os.close(mine)


def max_wait_s():
    raw = os.environ.get("TALOS_ADMISSION_WAIT_S", "")
    if raw.isdigit():
        return int(raw)
    timeout = config("verify.timeout_ms")
    return min(int(timeout) if timeout.isdigit() else 600000, 600000) // 2000


def run(slots, command):
    env = dict(os.environ)
    fd = None
    # A nested claim would wait on its own parent.
    if "verify" not in env.get(HELD, "").split():
        try:
            fd, waited, state = claim(directory(), slots, config("admission.mode"), max_wait_s())
        except OSError as e:
            print("talos:admission unavailable, running unadmitted: %s" % e, file=sys.stderr)
        else:
            if fd is None:
                end = ("`run --stop` was asked: end your stage now with `BLOCKED: environment: stop-requested`."
                       if state == "stop" else
                       "Run the same command once more; if it exits 76 again, end with "
                       "`BLOCKED: environment: verify-slot`.")
                print("talos:admission no verification slot after %ds: nothing ran, exit %d. This is neither "
                      "a test failure nor a timeout: post nothing and add no label. %s" % (waited, GAVE_UP, end),
                      file=sys.stderr)
                return GAVE_UP
            env[HELD] = "verify"
    child = subprocess.Popen(command, env=env)  # the lock fd is not inherited
    # Ctrl-C reaches the child through the process group: forwarding it too
    # would interrupt the child twice.
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    for number in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(number, lambda n, _frame: child.send_signal(n))
    code = child.wait()
    if fd is not None:
        os.close(fd)
    return 128 - code if code < 0 else code


def status(where):
    total, latest = 0, "none"
    for path in sorted(glob.glob(os.path.join(glob.escape(where), "*"))):
        try:
            with open(path, encoding="utf-8") as f:
                seconds, latest = f.read().split()
            total += int(seconds)
        except (OSError, ValueError):
            continue
    print(total, latest)


def main(argv):
    if len(argv) == 2 and argv[0] == "status":
        status(argv[1])
        return 0
    if len(argv) < 5 or argv[0] != "run" or argv[1] != "--slots" or argv[3] != "--" \
            or not argv[2].isdigit() or int(argv[2]) < 1:
        print("usage: pipeline-admission.py run --slots N -- CMD... | status DIR", file=sys.stderr)
        return 2
    signal.signal(signal.SIGINT, signal.SIG_DFL)  # an interrupted waiter just dies
    return run(min(int(argv[2]), SLOT_MAX), argv[4:])


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
