#!/usr/bin/env bash
# Offline on both hosts: only the sandbox managers and a recording talos.sh
# fixture can run. Neither the user's service directories nor bus are used.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

for platform in darwin linux; do
  out="$(python3 -I -B - "$TALOS_ROOT/scripts" "$platform" 2>&1 <<'PY'
import os
from pathlib import Path
import plistlib
import shlex
import shutil
import subprocess
import sys
import unittest

base = Path.cwd() / sys.argv[2]
bin_dir = base / 'managers'
bin_dir.mkdir(parents=True)
log = base / 'calls'
log.touch()
for manager in ('launchctl', 'systemctl'):
    stub = bin_dir / manager
    stub.write_text('''#!/bin/sh
printf '%s %s\\n' "${0##*/}" "$*" >> "$CALLS"
if [ "${FAIL_CALL:-}" = "${1#--user}${2:-}" ]; then
    echo "manager refused" >&2
    exit 1
fi
''')
    stub.chmod(0o700)

special = ' &<"quoted"> \\ %h ${HOME} $(exit 9)'
scripts = base / ('scripts' + special)
scripts.mkdir()
shutil.copyfile(Path(sys.argv[1]) / 'talos_quality_service.py', scripts / 'talos_quality_service.py')
script = scripts / 'talos.sh'
script.write_text('''printf '%s\\n' "$PWD" "$TALOS_HOME" "$@"''')
sys.path.insert(0, str(scripts))
import talos_quality_service as wakeup

sys.platform = sys.argv[2]
mac = sys.platform == 'darwin'
os.environ.clear()
os.environ.update(HOME=str(base / 'user home'), PATH=str(bin_dir), CALLS=str(log),
                  TEST_SECRET='do-not-persist-this')
user = Path.home()
directory = user / ('Library/LaunchAgents' if mac else '.config/systemd/user')
root = str(base / ('checkout' + special))
Path(root).mkdir()
home = str(base / ('talos' + special))
key = '0123456789abcdef'
check = unittest.TestCase()


def calls():
    lines = log.read_text().splitlines()
    log.write_text('')
    return lines


def check_job(at):
    if mac:
        job = plistlib.loads(unit.read_bytes())
        assert job['Label'] == unit.stem
        assert job['StartCalendarInterval'] == dict(Hour=int(at[:2]), Minute=int(at[3:]))
        assert not job.get('KeepAlive') and job['Umask'] == 0o077
        argv, cwd, env = job['ProgramArguments'], job['WorkingDirectory'], job['EnvironmentVariables']
    else:
        timer = unit.read_text().splitlines()
        assert f'OnCalendar=*-*-* {at}:00' in timer and 'Persistent=true' in timer
        assert 'WantedBy=timers.target' in timer
        service = unit.with_suffix('.service').read_text()
        assert 'Type=oneshot' in service and 'UMask=0077' in service
        # Decode the quoted words and check for accidental manager expansion
        # before exercising the resulting argv in the fixture checkout.
        assert '%%h' in service and '$${HOME}' in service
        env = {}
        for line in service.splitlines():
            field, _, value = line.partition('=')
            assert '%h' not in value.replace('%%', '')
            value = value.replace('%%', '%')
            if field == 'WorkingDirectory':
                cwd = value
            elif field == 'Environment':
                word, = shlex.split(value)
                name, content = word.split('=', 1)
                env[name] = content
            elif field == 'ExecStart':
                argv = shlex.split(value.replace('$$', '$'))
    assert set(env) == {'TALOS_HOME', 'PATH'} and env['TALOS_HOME'] == home
    paths = env['PATH'].split(':')
    assert '/usr/bin' in paths and '/bin' in paths and str(bin_dir) not in paths
    assert all(os.path.isabs(path) for path in paths)
    assert argv == ['/bin/bash', str(script), 'quality', 'due'] and cwd == root
    result = subprocess.check_output(argv, cwd=cwd, env=env, text=True)
    assert result.splitlines() == [root, home, 'quality', 'due']
    for file in directory.iterdir():
        assert b'do-not-persist-this' not in file.read_bytes()
        assert not file.stat().st_mode & 0o077


for args in [('bad/key', root, home, '08:15'), (key, '.', home, '08:15'),
             (key, root, 'relative', '08:15'), (key, root + '\n[Service]', home, '08:15'),
             (key, root, home, '24:00'), (key, root, home, '00:60'), (key, root, home, '1:00')]:
    with check.assertRaises(ValueError):
        wakeup.install(*args)
assert not directory.exists() and not calls()
assert not wakeup.installed(key, home)

# A failed enable must not leave a job that could run at next login.
os.environ['FAIL_CALL'] = f'bootstrapgui/{os.getuid()}' if mac else 'restart'
with check.assertRaisesRegex(RuntimeError, 'manager refused'):
    wakeup.install(key, root, home, '01:02')
del os.environ['FAIL_CALL']
assert not wakeup.installed(key, home) and not list(directory.iterdir())
calls()

wakeup.install(key, root, home, '08:15')
assert wakeup.installed(key, home)
unit, = directory.glob('*.plist' if mac else '*.timer')
check_job('08:15')
gui = f'gui/{os.getuid()}'
bootstrap = f'launchctl bootstrap {gui} {unit}'
bootout = f'launchctl bootout {gui}/{unit.stem}'
reload = 'systemctl --user daemon-reload'
arm = [reload, f'systemctl --user enable {unit.name}', f'systemctl --user restart {unit.name}']
assert calls() == ([bootstrap] if mac else arm)

wakeup.install(key, root, home, '00:59')
check_job('00:59')
assert calls() == ([bootout, bootstrap] if mac else arm)
other = 'fedcba9876543210'
wakeup.install(other, root, home, '12:30')
wakeup.install(key, root, home + ' two', '23:59')
calls()

# A failed stop must be retryable, not reported as a successful uninstall.
os.environ['FAIL_CALL'] = f'bootout{gui}/{unit.stem}' if mac else 'disable'
with check.assertRaisesRegex(RuntimeError, 'manager refused'):
    wakeup.remove(key, home)
del os.environ['FAIL_CALL']
assert wakeup.installed(key, home)
calls()
wakeup.remove(key, home)
assert calls() == ([bootout] if mac else [f'systemctl --user disable --now {unit.name}', reload])
assert not wakeup.installed(key, home) and not unit.exists()
assert not unit.with_suffix('.service').exists()
assert wakeup.installed(other, home) and wakeup.installed(key, home + ' two')
wakeup.remove(key, home)
assert not calls()

unit.write_text('unrelated job')
with check.assertRaises(ValueError):
    wakeup.install(key, root, home, '16:00')
with check.assertRaises(ValueError):
    wakeup.remove(key, home)
assert unit.read_text() == 'unrelated job' and not calls()
PY
)"
  assert_eq_ctx 0 "$?" "$platform quality wakeup: safe argv, reschedule, failure handling and scoped removal" "$out"
done
finish
