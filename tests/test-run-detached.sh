#!/usr/bin/env bash
# Real driver, terminal, UI and control channel; local provider and agent fixtures only.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_HOME="$HOME/dashboard"
reset_stubs; LEASE_RESET
printf 'CONFIRMED: local\n' > "$STUB_DIR/message"
cat > "$STUB_DIR/hook.validator.1" <<'HOOK'
echo 'secret-fixture-never-log' >&2
: > "$d/started"
for i in $(seq 1 600); do [ ! -f "$d/release" ] || break; sleep 0.1; done
HOOK
if python3 -I -B - "$RUN" "$TALOS" <<'PY'
import contextlib, http.client, json, os, pty, re, select, signal, subprocess, sys, time, urllib.parse
from pathlib import Path

run, talos = sys.argv[1:]
home = Path(os.environ['TALOS_HOME'])
repo = Path.cwd()
d = Path(os.environ['STUB_DIR'])
launch = ['bash', run, 'run', '--detach', '--issue', '9', '--max-iterations', '1']
clean = {k: os.environ[k] for k in ('HOME', 'PATH', 'TALOS_HOME')}

def until(read, wanted, seconds=25):
    deadline = time.monotonic() + seconds
    while True:
        actual = read()
        if wanted(actual):
            return actual
        assert time.monotonic() < deadline, actual
        time.sleep(.1)

def cmd(*args, ok=True):
    return subprocess.run(['bash', run, 'run', *args], env=clean, capture_output=True,
                          text=True, timeout=12, check=ok)

def status(key):
    return json.loads(cmd('--status', key).stdout)

def terminal(key, expected):
    answer = until(lambda: status(key), lambda r: r['status'] not in ('Running', 'Stop requested'))
    assert answer['status'] == expected, answer
    assert not cmd('--stop', key, '--now', ok=False).returncode == 0

# The driver launches from a real controlling PTY. Keep the harness alive
# after admission, then remove its entire process group and close the PTY.
home.mkdir()
control = home / 'run-control'
control.mkdir(mode=0o755)
control.chmod(0o755)
refused = subprocess.run(launch, capture_output=True, timeout=10)
assert refused.returncode and b'run_id=' not in refused.stdout and not (d / 'started').exists()
control.chmod(0o700)
keys = []
try:
    harness, master = pty.fork()
    if not harness:
        os.execvp('bash', ['bash', '-c', '"$@" && exec sleep 60', 'harness', *launch])
    try:
        assert select.select([master], [], [], 25)[0]
        line = os.read(master, 4096).decode()
        match = re.search(r'run_id=([a-f0-9]{32}) admission_ms=(\d+)', line)
        assert match, line
        print('detached admission_ms=' + match[2])
        key = match[1]
        keys.append(key)
        until(lambda: (d / 'started').exists(), bool)
        admitted = status(key)
        assert os.getsid(admitted['pid']) != harness
        def idle_sample():
            return subprocess.check_output(['ps', '-p', str(admitted['watcher']), '-o', 'rss=,time='],
                                           text=True).strip()
        before = idle_sample()
        duplicate = subprocess.run(launch, capture_output=True, timeout=10)
        assert duplicate.returncode and b'issue-already-running' in duplicate.stderr
        print('idle watcher RSS KiB / cumulative CPU before and after duplicate:', before, idle_sample())
    finally:
        with contextlib.suppress(ProcessLookupError):
            os.killpg(harness, signal.SIGTERM)
        os.close(master)
        os.waitpid(harness, 0)
    assert status(key)['status'] == 'Running'
    assert key in [row['id'] for row in json.loads(cmd('--list').stdout)]
    (d / 'release').touch()
    terminal(key, 'Completed')
    assert (d / 'journal').read_text().count('agent validator\n') == 1
    log = cmd('--logs', key).stdout
    assert 'validator 9' in log and 'secret-fixture' not in log, log
    assert Path(status(key)['log']).stat().st_mode & 0o777 == 0o600

    # Same issue, two projects. The stale run cannot touch its replacement.
    def sibling(name):
        folder = repo / name
        folder.mkdir()
        subprocess.run(['git', 'init', '-q'], cwd=folder, check=True)
        subprocess.run(['git', 'remote', 'add', 'origin', 'git@github.com:acme/' + name + '.git'], cwd=folder, check=True)
        stub = folder / 'stub'
        stub.mkdir()
        for filename in ('message', 'hook.validator.1', 'collect.json', 'view-issue.9', 'pr-head'):
            (stub / filename).write_bytes((d / filename).read_bytes())
        config = folder / 'talos.pipeline.json'
        data = json.loads(Path(os.environ['PIPELINE_CONFIG']).read_text())
        data['vcs']['repo'] = 'acme/' + name
        config.write_text(json.dumps(data))
        env = dict(os.environ, STUB_DIR=str(stub), PIPELINE_CONFIG=str(config))
        launches = [subprocess.Popen(launch, cwd=folder, env=env, stdout=subprocess.PIPE,
                                     stderr=subprocess.PIPE, text=True)
                    for _ in range(2 if name == 'first' else 1)]
        return launches, stub

    a, b = sibling('first'), sibling('second')
    for launches, stub in (a, b):
        replies = [proc.communicate(timeout=25) for proc in launches]
        winners = [line for line, err in replies if line.startswith('run_id=')]
        assert len(winners) == 1, replies
        assert sum('issue-already-running' in err for line, err in replies) == len(launches) - 1
        keys.append(winners[0].split()[0].split('=')[1])
    one, two = keys[-2:]
    for _, stub in (a, b):
        until(lambda: (stub / 'started').exists(), bool)
    assert cmd('--stop', key, ok=False).returncode
    assert cmd('--stop', '../' + one, ok=False).returncode
    assert status(one)['status'] == status(two)['status'] == 'Running'
    server = subprocess.Popen(['bash', talos, 'ui', '--no-open', '--port', '0'], env=clean,
                              stdout=subprocess.PIPE, text=True)
    try:
        assert select.select([server.stdout], [], [], 15)[0]
        url = urllib.parse.urlsplit(server.stdout.readline().strip().split('ui=', 1)[1])
        token = urllib.parse.parse_qs(url.query)['t'][0]
        base = 'http://' + url.netloc
        def request(path, data=None, origin=base, auth=True):
            connection = http.client.HTTPConnection(url.netloc, timeout=15)
            headers = {'Origin': origin, 'Content-Type': 'application/json'}
            if auth:
                headers['Cookie'] = 'talos_settings=' + token
            connection.request('GET' if data is None else 'POST', path,
                               None if data is None else json.dumps(data), headers)
            response = connection.getresponse()
            body = response.read().decode()
            connection.close()
            return response.status, body
        board = '/map/' + json.loads((home / 'maps/index.json').read_text())['acme/first']['file']
        fleet = request('/')[1]
        project = request(board)[1]
        assert one in fleet and two in fleet and one in project and two not in project
        assert 'Stop lane' in project and 'Stop now' in fleet
        body = {'id': one, 'mode': 'graceful', 'seen': '9:validator'}
        assert request('/stop-lane', dict(body, seen='8:developer'))[0] == 409
        assert request('/stop-lane', body, auth=False)[0] == 403
        assert request('/stop-lane', body, origin='https://example.invalid')[0] == 403
        assert request('/stop-lane', dict(body, pid=1))[0] == 400
        assert request('/stop-lane', dict(body, id=key))[0] == 409
        assert status(one)['status'] == 'Running'
        if os.environ.get('TALOS_TEST_BROWSER') == '1':
            from playwright.sync_api import expect, sync_playwright
            with sync_playwright() as pw:
                browser = pw.chromium.launch()
                page = browser.new_page()
                page.goto(base + '/?t=' + token)
                dialogs = []
                def cancel(dialog):
                    dialogs.append(dialog.message)
                    dialog.dismiss()
                page.once('dialog', cancel)
                button = page.locator('[data-run="%s"] [data-stop="graceful"]' % one)
                button.press('Enter')
                assert all(word in dialogs[0] for word in (one, 'validator', '#9', 'acme/first'))
                assert status(one)['status'] == 'Running'
                page.goto(base + board)
                page.once('dialog', lambda dialog: dialog.accept())
                button.press('Enter')
                expect(page.locator('[data-run="%s"] [role=status]' % one)).to_have_text('Stop requested')
                page.goto(base + '/')
                def interrupt(dialog):
                    assert 'Interrupt' in dialog.message and two in dialog.message
                    dialog.accept()
                page.once('dialog', interrupt)
                page.locator('[data-run="%s"] [data-stop="now"]' % two).press('Enter')
                expect(page.locator('[data-run="%s"] [role=status]' % two)).to_have_text('Stopped', timeout=20000)
                browser.close()
        else:
            assert request('/stop-lane', body)[0] == 202
            assert request('/stop-lane', dict(body, id=two, mode='now'))[0] == 202
        assert request('/stop-lane', body)[0] == 202
        terminal(two, 'Stopped')
        assert status(one)['status'] == 'Stop requested'
        assert 'Stop requested' in request(board)[1]
        (a[1] / 'release').touch()
        terminal(one, 'Stopped')
        assert 'hooks post_stage validator' in (a[1] / 'journal').read_text()
        assert 'hooks post_stage validator' not in (b[1] / 'journal').read_text()
        assert 'Stopped' in request(board)[1] and 'Stopped' in request('/')[1]
    finally:
        server.terminate()
        server.wait(timeout=10)
finally:
    for key in keys:
        cmd('--stop', key, '--now', ok=False)
PY
then pass 'detached terminal exit, scoped stops, authenticated Fleet and board'
else fail 'detached terminal exit, scoped stops, authenticated Fleet and board'; fi
finish
