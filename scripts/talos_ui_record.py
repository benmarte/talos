"""talos_ui_record.py -- <TALOS_HOME>/ui.json, the record of the one running
dashboard server (#1237).

`talos.sh ui` writes the record once it is listening and removes it when it
exits. Three readers share it: `talos.sh ui` and `talos.sh settings` consult it
before binding, so a second one prints the first server's URL instead of
starting another listener; talos-status.sh reads it to link `dashboard ↗` at the
live page; the server itself uses it to clean up after itself.

The record is a JSON object: {"pid": int, "port": int, "token": "<hex>"}. It
carries the server's own token so a statusline link opens the page without
anyone typing anything: the file is private by construction, mode 0600, and
read() accepts nothing else.

read() is the one validity gate, for every reader: a regular file, not a
symlink, mode exactly 0600, JSON that parses to an object, a pid that is alive,
a port that is an int and a token that is hex. Anything else is no record -- a
file a crashed server left behind, one made by hand, one symlinked into another
home -- and the next server replaces it. Talos stays orchestrator-only: nothing
here starts, watches or restarts a server; the file is a note a running server
leaves, not a service. Stdlib only.
"""

import json
import os
import re
import stat

MAX_BYTES = 4096                                  # a record is ~120 bytes
TOKEN_RE = re.compile(r"\A[0-9a-f]{16,128}\Z")    # secrets.token_hex(32) is 64


def path(home):
    """The record's path under a Talos home."""
    return os.path.join(home, "ui.json")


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


def read(file_path):
    """The live server's record as {"pid", "port", "token"}, or None when no
    record passes the gate. Never raises: no file, an unreadable file and an
    invalid one all mean "no server is known"."""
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
    if not isinstance(record, dict):
        return None
    pid, port, token = record.get("pid"), record.get("port"), record.get("token")
    if not alive(pid):
        return None
    if not isinstance(port, int) or isinstance(port, bool) or not 0 < port <= 65535:
        return None
    if not isinstance(token, str) or not TOKEN_RE.match(token):
        return None
    return {"pid": pid, "port": port, "token": token}


def write(file_path, pid, port, token):
    """Publish this server's record: written beside the target under a name of
    this pid's own, then moved into place, so a reader never sees a half-written
    file and a stale one is replaced in one step. Raises OSError when the home
    directory cannot be written; the caller decides whether that matters."""
    tmp = "%s.%d.tmp" % (file_path, pid)
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        os.fchmod(fd, 0o600)  # the mode is the gate: never umask's to choose
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            fd = -1
            json.dump({"pid": pid, "port": port, "token": token}, handle)
        os.replace(tmp, file_path)
    except BaseException:
        if fd >= 0:
            os.close(fd)
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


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


def url(port, token, page):
    """A link to `page` on the server listening on `port`, carrying its token.
    The one place the shape of that URL is written."""
    return "http://127.0.0.1:%d%s?t=%s" % (port, page, token)
