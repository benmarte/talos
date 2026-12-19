"""talos_ui_record.py -- <TALOS_HOME>/ui.json, the record of the one running
dashboard server (#1237).

`talos.sh ui` writes the record once it is listening and removes it when it
exits. Three readers share it: `talos.sh ui` and `talos.sh settings` consult it
before binding, so a second one prints the first server's URL instead of
starting another listener; talos-status.sh reads it to link `dashboard ↗` at the
live page, and starts `talos.sh ui` when it finds no live record there (#1287);
the server itself uses it to clean up after itself.

The record is a JSON object: {"pid": int, "port": int, "token": "<hex>"}, plus
"remote_port": int while a dashboard.remote socket is bound (#1583). It
carries the server's own token so a statusline link opens the page without
anyone typing anything: the file is private by construction, mode 0600, and
read() accepts nothing else.

Beside it lives the saved address, {"port": int, "token": "<hex>"} at
bind_path(): what the server bound and minted, kept so the next start answers
the URL the last one printed and so a bookmark or a statusline link survives a
restart (#1287) -- the token only for the port it was published with: a start
that lands elsewhere mints a fresh pair. It carries no pid because it outlives the server that wrote
it, and it holds a token, so it is guarded by the same rules as the record.

read() and read_bind() are that one gate, for every reader: a regular file, not
a symlink, mode exactly 0600, JSON that parses to an object, a port that is an
int and a token that is hex -- and for a record, a pid that is alive. Anything
else is nothing: a file a crashed server left behind, one made by hand, one
symlinked into another home -- and the next server replaces it. Talos stays
orchestrator-only: nothing here watches or restarts a server. start() is the one
way another script starts one, the status line when it draws a link for a repo
whose dashboard is down (#1287) and talos-buzz.sh when a link is clicked (#1391),
and it starts `talos.sh ui`, which stays up until it is stopped (#1585):
`talos.sh ui --stop`, the Fleet view's button, a signal, or the idle exit
TALOS_SETTINGS_IDLE_S asks for. stopped_path() is the marker such a stop leaves.
Stdlib only.
"""

import json
import os
import re
import socket
import stat
import subprocess
import time

START_LOCK = "ui.start.lock"    # beside ui.json: one start at a time (#1287)
START_STALE_S = 30              # older than this, the spawn that took it is gone
START_LOCK_ENV = "TALOS_UI_START_LOCK"  # the lock holder's pid, handed to its server

MAX_BYTES = 4096                                  # a record is ~120 bytes
TOKEN_RE = re.compile(r"\A[0-9a-f]{16,128}\Z")    # secrets.token_hex(32) is 64


def path(home):
    """The record's path under a Talos home."""
    return os.path.join(home, "ui.json")


def bind_path(home):
    """The saved address's path under a Talos home (#1287)."""
    return os.path.join(home, "ui.bind.json")


def configured_port(config):
    """`dashboard.port` of the user-level config mapping (#1296): None when
    unset, else the port. Raises ValueError on anything but an integer
    1024..65535 (read as pipeline-config.sh reads an int key), so no caller
    falls back to another port. Pass the global file's content only: one
    dashboard serves every project."""
    section = config.get("dashboard") if isinstance(config, dict) else None
    value = section.get("port") if isinstance(section, dict) else None
    if value is None:
        return None
    port = None
    if isinstance(value, int) and not isinstance(value, bool):
        port = value
    elif isinstance(value, float) and value.is_integer():
        port = int(value)
    elif isinstance(value, str) and re.match(r"\s*[0-9]{1,18}\s*\Z", value):
        port = int(value)
    if port is None or not 1024 <= port <= 65535:
        raise ValueError("dashboard.port must be an integer 1024-65535")
    return port


def port_free(port):
    """Whether the server could bind 127.0.0.1:<port> now: the same bind it
    makes (SO_REUSEADDR), let go at once and never listened on."""
    probe = socket.socket()
    try:
        probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        probe.bind(("127.0.0.1", port))
    except OSError:
        return False
    finally:
        probe.close()
    return True


def alive(pid):
    """Whether a process of that pid exists (a pid we may not signal does)."""
    if not isinstance(pid, int) or isinstance(pid, bool) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except OSError:
        return True
    return True


def _private_object(file_path):
    """The JSON object a private file holds, or None: a regular file, not a
    symlink, mode exactly 0600, no larger than MAX_BYTES, parsing to an object.
    The one reading gate; never raises -- no file, an unreadable file and an
    invalid one all return None."""
    try:
        fd = os.open(file_path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError:
        return None
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o600 \
                or info.st_size > MAX_BYTES:
            return None
        with os.fdopen(fd, "rb") as handle:
            fd = -1
            record = json.loads(handle.read().decode("utf-8", "replace"))
    except (OSError, ValueError, UnicodeDecodeError):
        return None
    finally:
        if fd >= 0:
            os.close(fd)
    return record if isinstance(record, dict) else None


def _address(record):
    """The {"port", "token"} a record or a saved address names, or None: the
    port an int in range, the token hex of the length a token ever has."""
    port, token = record.get("port"), record.get("token")
    if not isinstance(port, int) or isinstance(port, bool) or not 0 < port <= 65535:
        return None
    if not isinstance(token, str) or not TOKEN_RE.match(token):
        return None
    return {"port": port, "token": token}


def read(file_path):
    """The live server's record as {"pid", "port", "token"}, or None when no
    record passes the gate. Nothing has to be listening for the address alone
    to be worth reusing: that is read_bind()."""
    record = _private_object(file_path)
    if record is None or not alive(record.get("pid")):
        return None
    address = _address(record)
    if address is None:
        return None
    address["pid"] = record["pid"]
    return address


def read_bind(file_path):
    """The saved address as {"port", "token"}, or None when the file fails the
    gate (#1287). The same rules as read(), minus the pid: an address outlives
    the server that wrote it. An untrusted file is left where it is; the server
    that starts next overwrites it with the address it actually bound."""
    record = _private_object(file_path)
    return _address(record) if record else None


def _write_private(file_path, payload):
    """Write `payload` beside the target under a name of this process's own,
    then move it into place: a reader never sees a half-written file and a stale
    one is replaced in one step. Raises OSError when the home directory cannot
    be written; the caller decides whether that matters."""
    tmp = "%s.%d.tmp" % (file_path, os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        os.fchmod(fd, 0o600)  # the mode is the gate: never umask's to choose
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            fd = -1
            json.dump(payload, handle)
        os.replace(tmp, file_path)
    except BaseException:
        if fd >= 0:
            os.close(fd)
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def write(file_path, pid, port, token, remote_port=None):
    """Publish this server's record; `remote_port` names the dashboard.remote
    socket when one is bound (#1583)."""
    record = {"pid": pid, "port": port, "token": token}
    if remote_port:
        record["remote_port"] = remote_port
    _write_private(file_path, record)


def write_bind(file_path, port, token):
    """Save the address this server bound, for the next one to reuse (#1287)."""
    _write_private(file_path, {"port": port, "token": token})


def clear(file_path, pid):
    """Remove the record when it is still this server's own. A record that no
    longer passes the gate, or names another pid, is left alone: whoever wrote
    it is the one to remove it."""
    record = read(file_path)
    if record and record["pid"] == pid:
        try:
            os.unlink(file_path)
        except OSError:
            pass


def stopped_path(home):
    """<home>/ui.stopped (#1585): the user turned the dashboard off, with
    `talos.sh ui --stop` or the Fleet view's button. While it exists the status
    line autostart starts nothing and a `--service` start exits at once; a plain
    `talos.sh ui` removes it."""
    return os.path.join(home, "ui.stopped")


def stopped(home):
    """Whether the user turned the dashboard off (the marker exists)."""
    return os.path.lexists(stopped_path(home))


def mark_stopped(home):
    """Write the marker, mode 0600. Raises OSError when the home cannot be written."""
    _write_private(stopped_path(home), {"stopped": int(time.time())})


def take_lock(home):
    """Take <home>/ui.start.lock for this process: True when it is ours, False
    while another start holds it, None when the home cannot be written. A lock
    older than START_STALE_S is taken over, so a start killed before it
    listened cannot wedge the dashboard."""
    lock = os.path.join(home, START_LOCK)
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL
    try:
        fd = os.open(lock, flags, 0o600)
    except FileExistsError:
        try:
            if time.time() - os.stat(lock).st_mtime <= START_STALE_S:
                return False
            os.unlink(lock)
            fd = os.open(lock, flags, 0o600)
        except OSError:
            return False  # gone, or lost to another caller
    except OSError:
        return None
    try:
        with os.fdopen(fd, "w") as handle:
            handle.write("%d\n" % os.getpid())
    except OSError:
        pass  # the lock is taken either way; what it holds is the pid's company
    return True


def lock_holder(home):
    """The pid the start lock names, as text; "" with no lock."""
    try:
        with open(os.path.join(home, START_LOCK), encoding="ascii") as handle:
            return handle.read(32).strip()
    except (OSError, ValueError):
        return ""


def release_lock(home, pid):
    """Remove the start lock when it still names `pid`."""
    if pid and lock_holder(home) == str(pid):
        try:
            os.unlink(os.path.join(home, START_LOCK))
        except OSError:
            pass


def start(home, scripts, root):
    """Start the dashboard of checkout `root` and return True when one is on its
    way. Nothing here waits for the server: it is started detached, in its own
    session with its own stdio, and Popen closes the fds it inherits.

    The start lock is what makes "start it when it is down" mean one server and
    not one per caller: whoever takes it spawns, anyone who finds it held
    reports the start already in flight. The server spawned is told the lock is
    its own (START_LOCK_ENV) and releases it once it is recorded. False when the
    home cannot be written; OSError when the spawn itself fails, with the lock
    released so the next caller tries."""
    taken = take_lock(home)
    if not taken:
        return taken is False
    try:
        subprocess.Popen(["bash", os.path.join(scripts, "talos.sh"), "ui", "--no-open",
                          "--repo", root], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL, start_new_session=True,
                         env=dict(os.environ, **{START_LOCK_ENV: str(os.getpid())}))
    except OSError:
        release_lock(home, os.getpid())  # nothing is coming
        raise
    return True


def url(port, token, page):
    """A link to `page` on the server listening on `port`, carrying its token.
    The one place the shape of that URL is written."""
    return "http://127.0.0.1:%d%s?t=%s" % (port, page, token)
