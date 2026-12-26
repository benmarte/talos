"""User-local daily wakeups. `talos.sh quality due` owns all cadence decisions."""
import hashlib
import os
from pathlib import Path
import plistlib
import re
import subprocess
import sys
import tempfile


_SYSTEM_PATH = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"


def _absolute(value, name):
    if not isinstance(value, str) or not os.path.isabs(value) or re.search(r"[\x00-\x1f\x7f]", value):
        raise ValueError(f"{name} must be an absolute path without control characters")
    return value


def _units(key, home):
    if not isinstance(key, str) or not re.fullmatch(r"[0-9a-f]{16}", key):
        raise ValueError("invalid quality schedule key")
    _absolute(home, "TALOS_HOME")
    user = Path(_absolute(os.environ.get("HOME"), "HOME"))
    # The same checkout can be registered under independent Talos homes.
    scope = hashlib.sha256(home.encode()).hexdigest()[:16]
    if sys.platform == "darwin":
        return (user / "Library/LaunchAgents" / f"dev.talos.quality.{key}.{scope}.plist",)
    if sys.platform == "linux":
        config = os.environ.get("XDG_CONFIG_HOME") or str(user / ".config")
        directory = Path(_absolute(config, "XDG_CONFIG_HOME")) / "systemd/user"
        timer = directory / f"talos-quality-{key}-{scope}.timer"
        return timer, timer.with_suffix(".service")
    raise RuntimeError("quality wakeups require macOS launchd or Linux systemd --user")


def _word(value):
    # systemd double-quoted word: C escapes and specifiers, not shell quoting.
    return '"' + value.replace('\\', '\\\\').replace('"', '\\"').replace('%', '%%') + '"'


def _contents(unit, root, home, at):
    _absolute(root, "repository root")
    if not isinstance(at, str) or not re.fullmatch(r"(?:[01][0-9]|2[0-3]):[0-5][0-9]", at):
        raise ValueError("quality wakeup time must be HH:MM (local time)")
    script = _absolute(str(Path(__file__).resolve().with_name("talos.sh")), "talos.sh")
    # Keep the installer's PATH (including relative entries) and secrets out of the unit.
    local = str(Path.home() / ".local/bin")
    path = _SYSTEM_PATH if ':' in local else f"{_SYSTEM_PATH}:{local}"
    if unit.suffix == ".plist":
        hour, minute = map(int, at.split(':'))
        return (plistlib.dumps({
            "Label": unit.stem,
            "ProgramArguments": ["/bin/bash", script, "quality", "due"],
            "WorkingDirectory": root,
            "EnvironmentVariables": {"PATH": path, "TALOS_HOME": home},
            "StartCalendarInterval": {"Hour": hour, "Minute": minute},
            "Umask": 0o077,
        }),)

    # WorkingDirectory is a literal path, not a quoted word. A final backslash
    # would continue the line, and trailing whitespace would be stripped.
    cwd = root.replace('%', '%%')
    if cwd.endswith(('\\', ' ')):
        cwd += '/'
    # Unlike Environment=, ExecStart= also expands $ variables.
    command = _word(script.replace('$', '$$'))
    timer = f"""[Unit]
Description=Talos quality wakeup

[Timer]
OnCalendar=*-*-* {at}:00
Persistent=true
AccuracySec=1s

[Install]
WantedBy=timers.target
"""
    service = f"""[Unit]
Description=Talos quality due

[Service]
Type=oneshot
WorkingDirectory={cwd}
Environment={_word('PATH=' + path)}
Environment={_word('TALOS_HOME=' + home)}
ExecStart=/bin/bash {command} quality due
UMask=0077
"""
    return timer.encode(), service.encode()


def _replace(unit, data):
    if data is None:
        unit.unlink(missing_ok=True)
        return
    tmp = tempfile.NamedTemporaryFile(dir=unit.parent, delete=False)
    try:
        with tmp:
            tmp.write(data)
        os.replace(tmp.name, unit)
    finally:
        Path(tmp.name).unlink(missing_ok=True)


def _run(*args):
    try:
        result = subprocess.run(args, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                stderr=subprocess.PIPE, timeout=30)
    except subprocess.TimeoutExpired as exc:
        raise RuntimeError(f"{' '.join(args)} timed out") from exc
    # launchd may have already unloaded the job (ESRCH / service not found).
    if args[:2] == ("launchctl", "bootout") and result.returncode in (3, 113):
        return
    if result.returncode:
        detail = result.stderr.decode(errors="replace").strip() or f"exit {result.returncode}"
        raise RuntimeError(f"{' '.join(args)} failed: {detail}")


def _existing(units):
    previous = {}
    for unit in units:
        if unit.is_symlink() or (unit.exists() and not unit.is_file()):
            raise ValueError(f"refusing to manage a non-regular file: {unit}")
        try:
            data = unit.read_bytes()
        except FileNotFoundError:
            continue
        if unit.suffix == '.plist':
            owned = (f'<string>{unit.stem}</string>'.encode() in data
                     and b'<string>quality</string>' in data and b'<string>due</string>' in data)
        else:
            owned = data.startswith(b'[Unit]\nDescription=Talos quality ')
        if not owned:
            raise ValueError(f"refusing to change an unrelated unit: {unit}")
        previous[unit] = data
    return previous


def installed(key, home):
    """Check for the complete on-disk installation without starting a manager."""
    units = _units(key, home)
    return len(_existing(units)) == len(units)


def install(key, root, home, at):
    units = _units(key, home)
    unit = units[0]
    contents = _contents(unit, root, home, at)
    previous = _existing(units)
    unit.parent.mkdir(parents=True, exist_ok=True)
    gui = f"gui/{os.getuid()}"
    changed = []
    unloaded = reloaded = enabled = False
    try:
        for target, data in zip(units, contents):
            if previous.get(target) != data:
                _replace(target, data)
                changed.append(target)
        if unit.suffix == '.plist':
            if unit in previous:
                _run("launchctl", "bootout", f"{gui}/{unit.stem}")
                unloaded = True
            _run("launchctl", "bootstrap", gui, str(unit))
        else:
            _run("systemctl", "--user", "daemon-reload")
            reloaded = True
            # enable --now alone would not re-arm an already active timer.
            _run("systemctl", "--user", "enable", unit.name)
            enabled = True
            _run("systemctl", "--user", "restart", unit.name)
    except (OSError, RuntimeError):
        try:
            if enabled and unit not in previous:
                _run("systemctl", "--user", "disable", "--now", unit.name)
        finally:
            for target in changed:
                _replace(target, previous.get(target))
        if unloaded:
            _run("launchctl", "bootstrap", gui, str(unit))
        if reloaded:
            _run("systemctl", "--user", "daemon-reload")
            if enabled and unit in previous:
                _run("systemctl", "--user", "restart", unit.name)
        raise


def remove(key, home):
    units = _units(key, home)
    previous = _existing(units)
    if not previous:
        return
    unit = units[0]
    if unit.suffix == '.plist':
        _run("launchctl", "bootout", f"gui/{os.getuid()}/{unit.stem}")
    elif unit in previous:
        _run("systemctl", "--user", "disable", "--now", unit.name)
    for target in previous:
        target.unlink()
    if unit.suffix == '.timer':
        _run("systemctl", "--user", "daemon-reload")
