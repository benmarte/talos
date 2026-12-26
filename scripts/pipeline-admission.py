"""Host-wide slots for verification and opt-in provider accounts.

    python3 -I pipeline-admission.py run --slots N -- CMD...
    python3 -I pipeline-admission.py status DIR
    python3 -I pipeline-admission.py availability FILE SETTINGS MODE KEY MODEL ...
    python3 -I pipeline-admission.py provider SETTINGS KEY MODE CMD...
    python3 -I pipeline-admission.py quota SETTINGS KEY MODE

Provider probes and claims use the same locked slot count. Unlike verify,
a provider claim never sleeps with a stale prompt: on contention the driver
starts again from routing. Each fallback claims its own account.

`run` holds one of the host's N verify slots while CMD runs. A slot is a kernel
lock on a file that CMD inherits. `run` unlocks it when CMD ends. If `run` is
killed first, the last inherited descriptor closes the lock. Waiters are served
in the order they queued. A wait looks at local files only: no model, no
provider. It ends with exit 76, nothing run, after TALOS_ADMISSION_WAIT_S seconds
(default: half of verify.timeout_ms as a claude stage caps it) or when `run
--stop` asked (TALOS_ADMISSION_STOP, `<since-ns> <stop file>`).

A place in the queue belongs to the run and issue (TALOS_RUN_PID, else
TALOS_LEASE_PID, and TALOS_ADMISSION_ISSUE), not to one claim: the next claim of
a waiter that gave up takes it again, and it ends with the run. While such a
waiter is away its turn is held for TALOS_ADMISSION_HOLD_S seconds (120).

A claim with a place may come from a stage's tool call, whose timeout the wait
must not use up: one that queued longer than TALOS_ADMISSION_HANDOVER_S seconds
(5) exits 76 when its turn comes, and the next call has the slot at once. The
driver's own verification has no such timeout (TALOS_ADMISSION_DIRECT).

A wait is not part of the work, so it is recorded for the code around it: with
TALOS_ADMISSION_WAIT_DIR set, each claim keeps a file `<seconds waited> <state>`
there (held, waiting, ready, timeout or stop). The stage supervisor adds the
seconds to the stage timeout; `run` reads `status DIR` (`<total seconds> <latest
state>`).

With admission.mode `adaptive` the limit may drop below N, never below one, while
the load stays high, and rises again only after sustained headroom.

State lives in $TALOS_ADMISSION_DIR, else ${TALOS_HOME:-~/.talos}/admission. An
unusable directory admits without a claim: slots pace work, they gate nothing.
"""
import datetime
import math
import re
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
HOLD_S, HANDOVER_S = 120, 5
HELD = "TALOS_ADMISSION_HELD"
HERE = os.path.dirname(os.path.abspath(__file__))


def config(key):
    out = subprocess.run(["bash", os.path.join(HERE, "pipeline-config.sh"), key],
                         stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, text=True)
    return out.stdout.strip()


def seconds(name, default):
    raw = os.environ.get(name, "")
    return int(raw) if raw.isdigit() else default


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
    last = limit
    one, five, fifteen = loads
    if one > HIGH_LOAD and five > HIGH_LOAD and limit > 1 and now - changed >= SUSTAIN_S:
        limit -= 1
    elif five < LOW_LOAD and fifteen < LOW_LOAD and limit < slots and now - changed >= 2 * SUSTAIN_S:
        limit += 1
    else:
        return limit
    try:
        with open(path + ".tmp", "w", encoding="utf-8") as f:
            json.dump({"limit": limit, "changed": now}, f)
        os.replace(path + ".tmp", path)
    except OSError:
        return last  # not recorded, so not applied: the slots still work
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


def owner():
    """The key of this run and issue's place, `<run pid or 0> <issue>...`, or ""
    with no issue: a place that ends with its claim."""
    issue = os.environ.get("TALOS_ADMISSION_ISSUE", "")
    if not issue.isdigit():
        return ""
    pid = os.environ.get("TALOS_RUN_PID") or os.environ.get("TALOS_LEASE_PID") or ""
    if pid.isdigit() and int(pid) > 0:
        return "%s %s" % (pid, issue)
    return "0 %s %s" % (issue, os.getcwd())  # no run to name: the checkout


def running(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except (OSError, OverflowError):
        return True
    return True


def tickets(root):
    return sorted(glob.glob(os.path.join(glob.escape(root), "ticket.*")))


def opened(path):
    """(fd, its key) of a ticket that is still there, else (None, ""). It is
    never created here: another process may remove one at any moment."""
    try:
        fd = os.open(path, os.O_RDWR)
    except FileNotFoundError:
        return None, ""
    return fd, os.read(fd, 8192).decode("utf-8", "surrogateescape")


def forget(path):
    try:
        os.unlink(path)
    except FileNotFoundError:
        pass


def is_head(root, ticket):
    """The turns held ahead of `ticket` by waiters that are away, or None while a
    waiter is queued ahead of it. A place whose run is gone is removed."""
    held = 0
    for other in tickets(root):
        if other >= ticket:
            break
        fd, key = opened(other)
        if fd is None:
            continue
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            away = time.time() - os.fstat(fd).st_mtime
            pid = key.partition(" ")[0]
            gone = not pid.isdigit() or (pid != "0" and not running(int(pid)))
            if not gone and away < seconds("TALOS_ADMISSION_HOLD_S", HOLD_S):
                held += 1
            elif gone or pid == "0":
                forget(other)
        except BlockingIOError:
            return None
        finally:
            os.close(fd)
    return held


def place(root, key):
    """(ticket, its locked fd): the place `key` already has, else a new one at
    the back. The caller holds the queue lock."""
    for path in tickets(root) if key else ():
        fd, found = opened(path)
        if fd is None:
            continue
        if found == key:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                return path, fd
            except BlockingIOError:
                pass  # another claim of this run and issue is waiting on it
        os.close(fd)
    seq_path = os.path.join(root, "seq")
    try:
        with open(seq_path, encoding="utf-8") as f:
            seq = int(f.read()) + 1
    except (OSError, ValueError):
        seq = 1
    # Renamed into place: a half-written number would restart the order.
    with open(seq_path + ".tmp", "w", encoding="utf-8") as f:
        f.write(str(seq))
    os.replace(seq_path + ".tmp", seq_path)
    path = os.path.join(root, "ticket.%015d" % seq)
    fd = lock(path)
    os.write(fd, key.encode("utf-8", "surrogateescape"))
    return path, fd


def stop_asked():
    if os.path.isfile(os.environ.get("TALOS_LANE_STOP", "")):
        return True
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

    def write(self, waited, state):
        if not self.path:
            return
        try:
            tmp = os.path.join(os.path.dirname(self.path), ".%d.tmp" % os.getpid())
            os.makedirs(os.path.dirname(self.path), exist_ok=True)
            with open(tmp, "w", encoding="utf-8") as f:
                f.write("%d %s\n" % (waited, state))
            os.replace(tmp, self.path)
        except OSError:
            pass


def claim(root, slots, mode, max_wait):
    """(fd, seconds waited, "held") or (None, seconds waited, why), why being
    "timeout", "stop" or "ready" (the turn came: the next call takes it)."""
    record, began = Record(), time.monotonic()
    queue = os.path.join(root, "queue.lock")
    key = owner()
    hand_over = bool(key) and not os.environ.get("TALOS_ADMISSION_DIRECT")
    guard = lock(queue)
    try:
        ticket, mine = place(root, key)
    finally:
        os.close(guard)
    waited, queued, keep = 0, False, False
    try:
        while True:
            guard = lock(queue)
            try:
                limit = adaptive(root, slots, load_averages(), time.time()) if mode == "adaptive" else slots
                ahead = is_head(root, ticket)
                fd = None if ahead is None else take(root, limit - ahead)
            finally:
                os.close(guard)
            elapsed = time.monotonic() - began
            if fd is not None:
                if hand_over and queued and elapsed > seconds("TALOS_ADMISSION_HANDOVER_S", HANDOVER_S):
                    os.close(fd)
                    keep = True
                    record.write(waited, "ready")
                    return None, waited, "ready"
                record.write(waited, "held")
                return fd, waited, "held"
            waited = int(elapsed) + 1
            why = "stop" if stop_asked() else "timeout" if elapsed >= max_wait else None
            if why:
                keep = bool(key)
                record.write(waited, why)
                return None, waited, why
            record.write(waited, "waiting")
            if not queued:
                queued = True
                print("talos:admission waiting for a verification slot", file=sys.stderr, flush=True)
            time.sleep(0.1 if elapsed < 2 else 0.5)
    finally:
        guard = lock(queue)
        try:
            if keep:
                os.utime(ticket)  # its turn is held from now
            else:
                forget(ticket)
        finally:
            os.close(guard)
            os.close(mine)


def max_wait_s():
    raw = os.environ.get("TALOS_ADMISSION_WAIT_S", "")
    if raw.isdigit():
        return int(raw)
    timeout = config("verify.timeout_ms")
    return min(int(timeout) if timeout.isdigit() else 600000, 600000) // 2000


NO_SLOT = "no verification slot after %ds: nothing ran, exit %d."
NOT_A_RESULT = " This is neither a test failure nor a timeout: post nothing and add no label. "
ENDINGS = {
    "stop": NO_SLOT + NOT_A_RESULT + "`run --stop` was asked: end your stage now with "
            "`BLOCKED: environment: stop-requested`.",
    "timeout": NO_SLOT + NOT_A_RESULT + "Run the same command once more; if that call gets no slot "
               "either, end with `BLOCKED: environment: verify-slot`.",
    "ready": "your turn for a verification slot came after %ds in the queue: nothing ran, exit %d, so "
             "the wait does not come out of this verification's timeout." + NOT_A_RESULT +
             "Run the same command again now.",
}


def run(slots, command):
    env = dict(os.environ)
    # The wait records too: a test could otherwise extend its stage's timeout.
    for name in ("TALOS_ADMISSION_DIRECT", "TALOS_ADMISSION_ISSUE", "TALOS_ADMISSION_WAIT_DIR"):
        env.pop(name, None)  # this claim's, not one the command makes
    fd = None
    # A nested claim would wait on its own parent.
    if "verify" not in env.get(HELD, "").split():
        try:
            fd, waited, state = claim(directory(), slots, config("admission.mode"), max_wait_s())
        except OSError as e:
            print("talos:admission unavailable, running unadmitted: %s" % e, file=sys.stderr)
        else:
            if fd is None:
                print("talos:admission " + ENDINGS[state] % (waited, GAVE_UP), file=sys.stderr)
                return GAVE_UP
        # Unadmitted too: CMD is the calling script, which would claim again.
        env[HELD] = "verify"
    return execute(command, env, fd)


def execute(command, env, fd):
    # The child shares the lock, so killing this process alone frees no slot
    # while the command still runs (#1741).
    child = subprocess.Popen(command, env=env, pass_fds=() if fd is None else (fd,))
    # Ctrl-C reaches the child through the process group: forwarding it too
    # would interrupt the child twice.
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    for number in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(number, lambda n, _frame: child.send_signal(n))
    code = child.wait()
    if fd is not None:
        # Unlocked, not only closed: a process the command left behind still has
        # the fd. Its later close releases nothing, whoever has the slot by then.
        fcntl.flock(fd, fcntl.LOCK_UN)
        os.close(fd)
    return 128 - code if code < 0 else code


def status(where):
    total, latest = 0, "none"
    for path in sorted(glob.glob(os.path.join(glob.escape(where), "*"))):
        try:
            with open(path, encoding="utf-8") as f:
                waited, latest = f.read().split()
            total += int(waited)
        except (OSError, ValueError):
            continue
    print(total, latest)


def provider_slots(settings, key):
    sizes = {}
    for item in settings.splitlines():
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_-]{0,31}=[1-9][0-9]?", item):
            raise ValueError("invalid admission.provider_slots entry")
        name, value = item.split("=")
        if int(value) > SLOT_MAX or name in sizes:
            raise ValueError("invalid admission.provider_slots limit")
        sizes[name] = int(value)
    if not re.fullmatch(r"(bare|profile:[A-Za-z0-9][A-Za-z0-9_-]{0,31}):[a-z]+", key):
        raise ValueError("invalid account")
    kind, _, runner = key.rpartition(":")
    return sizes.get(kind[8:], sizes.get(runner, 0))


def provider_slot(settings, key, mode, action, started=0, worked=0):
    """Probe or take the same account lock. Never queue behind it with a stale prompt.

    The adaptive limit rises on `active` seconds of admissions that ended well
    (action "worked"). One that began before `since` (the last quota, rise or
    counted end) adds nothing, so overlapping work is never counted twice."""
    slots = provider_slots(settings, key)
    if not slots:
        return -1
    root = os.path.join(directory(), key)
    os.makedirs(root, mode=0o700, exist_ok=True)
    guard = lock(os.path.join(root, "queue.lock"))
    try:
        limit = slots
        path = os.path.join(root, "adaptive.json")
        since = active = 0
        if mode == "adaptive":
            try:
                with open(path, encoding="utf-8") as stream:
                    state = json.load(stream)
                limit = min(slots, max(1, int(state["limit"])))
                since = float(state["since"])
                active = float(state.get("active", 0))
            except (FileNotFoundError, ValueError, TypeError, KeyError):
                pass
        fd = take(root, limit) if action in ("probe", "provider") else None
        if mode == "adaptive" and action != "probe":
            now = time.time()
            if action == "quota":
                limit, active = max(1, limit - 1), 0
            elif limit >= slots:
                return fd
            elif action == "worked" and started >= since:
                active += max(0, min(worked, now - started))
            elif fd is not None and active >= 2 * SUSTAIN_S:
                limit, active = limit + 1, 0
            else:
                return fd
            with open(path + ".tmp", "w", encoding="utf-8") as stream:
                json.dump({"limit": limit, "since": now, "active": active}, stream)
            os.replace(path + ".tmp", path)
        return fd
    finally:
        os.close(guard)


def live_rows(path):
    try:
        with open(path, encoding="utf-8") as stream:
            rows = json.load(stream)
        if not isinstance(rows, dict):
            rows = {}
    except (OSError, ValueError):
        rows = {}
    now = time.time()
    active = {}
    for name, row in rows.items():
        if not isinstance(row, dict):
            continue
        try:
            until = datetime.datetime.strptime(row["down_until"], "%Y-%m-%dT%H:%M:%SZ")
            left = math.ceil(until.replace(tzinfo=datetime.timezone.utc).timestamp() - now)
        except (KeyError, TypeError, ValueError):
            continue
        if left > 0:
            active[name] = (left, row)
    return active


def availability(path, settings, mode, candidates, startup=False):
    """Ordered startable connections or the first reset that can unblock one."""
    rows = live_rows(path)
    available, waits, cooldowns = [], [], []
    for key, model in zip(candidates[::2], candidates[1::2]):
        runner = key.rsplit(":", 1)[1]
        family = re.search(r"(?:^|[-_./:])(opus|sonnet|haiku|fable)(?=$|[^a-z])", model.lower())
        names = [runner] if key.startswith("bare:") else [runner, key]
        if family:
            names.append("model:%s:%s" % (key, family[1]))
        elif not startup:
            # The default could be any limited model of this connection: wait for
            # them all. At startup no role is known, and one may name another.
            names += [name for name in rows if name.startswith("model:%s:" % key)]
        blocked = []
        for name in names:
            if name not in rows:
                continue
            left, row = rows[name]
            if name == runner and key.startswith("profile:") and row.get("scope") == "bare":
                continue
            blocked.append((left, name, row.get("reason") == "provider-quota"))
        if blocked:
            left, name, _ = max(blocked)
            quota = any(b[2] for b in blocked)
            if startup:
                if quota:
                    print(left, name)
                return
            note = " model=" + name.rpartition(":")[2] if name.startswith("model:") else ""
            # A non-quota fallback may recover before the primary's reset.
            # Its ordinary failure alone must never create a quota wait.
            target = waits if quota else cooldowns
            target.append((left, "provider-quota", " account=%s until=%s%s" %
                           (name, rows[name][1]["down_until"], note)))
            continue
        if startup:
            return
        fd = provider_slot(settings, key, mode, "probe")
        if fd is None:
            waits.append((1, "provider-slot", " account=" + key))
        else:
            if fd >= 0:
                os.close(fd)
            available.append(key)
    if startup:
        return
    if available:
        print("ready", *available)
    elif waits:
        seconds_left, reason, note = min(waits + cooldowns)
        print("action=wait reason=%s retry_after_s=%d%s" % (reason, seconds_left, note))
    else:
        print("down")  # Ordinary failover errors keep their exit-69 contract.


def main(argv):
    if len(argv) == 3 and argv[0] == "default":
        availability(argv[1], "", "static", [argv[2], ""], startup=True)
        return 0
    if len(argv) == 3 and argv[0] == "watch":
        name = argv[2][5:] if argv[2].startswith("bare:") else argv[2]
        left, row = live_rows(argv[1]).get(name, (0, {}))
        if row.get("reason") == "provider-quota":
            print(left, name)
        return 0
    if argv and argv[0] == "availability":
        availability(argv[1], argv[2], argv[3], argv[4:])
        return 0
    if argv and argv[0] in ("provider", "quota"):
        fd = provider_slot(argv[1], argv[2], argv[3], argv[0])
        if argv[0] == "quota":
            return 0
        if fd is None:
            print("pipeline-agent: provider-slot-full", file=sys.stderr)
            return GAVE_UP
        if fd < 0:
            os.execvp(argv[4], argv[4:])
        # The monotonic clock leaves out the time a suspended host slept.
        started, clock = time.time(), time.monotonic()
        code = execute(argv[4:], None, fd)
        if code == 0 and argv[3] == "adaptive":
            try:
                provider_slot(argv[1], argv[2], argv[3], "worked", started, time.monotonic() - clock)
            except OSError:
                pass  # not counted: the finished work keeps its status
        return code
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
