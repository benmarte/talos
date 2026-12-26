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
                hurry = page.locator('[data-run="%s"] [data-stop="now"]' % one)
                state = page.locator('[data-run="%s"] [role=status]' % one)
                # An open log keeps the card from being redrawn: its controls
                # must follow each answer by themselves.
                page.locator('[data-run="%s"] summary' % one).click()
                page.route('**/stop-lane', lambda route: route.fulfill(status=503, body='Stop failed'))
                page.once('dialog', lambda dialog: dialog.accept())
                button.press('Enter')
                expect(state).to_have_text('Stop failed')
                expect(button).to_be_enabled()
                expect(hurry).to_be_enabled()
                page.unroute('**/stop-lane')
                assert status(one)['status'] == 'Running'
                page.once('dialog', lambda dialog: dialog.accept())
                button.press('Enter')
                expect(state).to_have_text('Stop requested')
                expect(button).to_be_disabled()
                expect(hurry).to_be_enabled()
                page.goto(base + '/')
                expect(hurry).to_be_enabled()
                expect(button).to_have_count(0)
                # Hurry a graceful stop from the Fleet.
                page.once('dialog', lambda dialog: dialog.accept())
                page.locator('[data-run="%s"] [data-stop="graceful"]' % two).press('Enter')
                expect(page.locator('[data-run="%s"] [role=status]' % two)).to_have_text('Stop requested')
                expect(page.locator('[data-run="%s"] [data-stop="now"]' % two)).to_be_enabled()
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
        for path in ('/', board):
            card = request(path)[1].split('data-run="%s"' % one)[1].split('</details>')[0]
            assert 'Stop requested' in card and re.findall('data-stop="([a-z]+)"', card) == ['now'], card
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

# ── talos-status.md: how a detached run ended, with the map and events off ───
HAND="$SANDBOX/.git/talos/talos-status.md"
# hand_start: a detached run on issue 9 whose validator waits for $STUB_DIR/release.
hand_start() {
  reset_stubs; LEASE_RESET; rm -f "$HAND"
  base_cfg ', "map": {"enabled": false}, "events": {"enabled": false}'
  printf 'CONFIRMED: local\n' > "$STUB_DIR/message"
  printf '%s\n' ': > "$d/started"' 'for i in $(seq 1 600); do [ ! -f "$d/release" ] || break; sleep 0.1; done' ': > "$d/ended"' > "$STUB_DIR/hook.validator.1"
  # The last run holds the issue until its processes have ended.
  wait_until 20 hand_admit
  wait_until 25 test -f "$STUB_DIR/started"
}
hand_admit() { ID="$(bash "$RUN" run --detach --issue 9 --max-iterations 3 2>"$ERR" | sed -n 's/^run_id=\([0-9a-f]*\) .*/\1/p')"; [ -n "$ID" ]; }
# hand_pid [<field>]: the driver's pid, or its watcher's.
hand_pid() { bash "$RUN" run --status "$ID" | python3 -I -c 'import json, sys; print(json.load(sys.stdin)[sys.argv[1]])' "${1:-pid}"; }
hand_read() { bash "$RUN" run --handoff > "$SANDBOX/hand.read" 2>&1; grep -q 'Stopped: interrupted' "$SANDBOX/hand.read"; }
RESUME="run --detach --issue 9 --max-iterations 3"
hand_start
assert_contains "$(cat "$HAND")" "Run: $ID" "handoff: a live run is listed by its ID" "$(cat "$ERR")"
assert_contains "$(cat "$HAND")" "Last seen: stage validator" "handoff: its stage was written before the dispatch"
assert_not_contains "$(cat "$HAND")" "$RESUME" "handoff: no resume command for a live run"
kill -9 "$(hand_pid)"
wait_until 15 grep -q 'Stopped: interrupted' "$HAND"
assert_eq "0" "$?" "handoff: the watcher records kill -9"
assert_contains "$(cat "$HAND")" "$RESUME" "handoff: the resume command keeps the scope"
assert_eq "Before any restart|Resume, only after that check|" \
  "$(sed -n -e 's/^- \(Before any restart\):.*/\1/p' -e 's/^- \(Resume.*\):$/\1/p' "$HAND" | tr '\n' '|')" \
  "handoff: a stage was cut, so the checkout and its writers come before the restart"
: > "$STUB_DIR/release"   # the stage outlived its driver
wait_until 15 test -f "$STUB_DIR/ended"
# The watcher dies first, then the driver: no process is left to write the end.
hand_start
_watcher="$(hand_pid watcher)" _driver="$(hand_pid)"
kill -9 "$_watcher"; kill -9 "$_driver"
assert_not_contains "$(cat "$HAND")" "Stopped:" "handoff: a detached run that lost its watcher is stale"
wait_until 15 hand_read
assert_eq "0" "$?" "handoff: the next read ends it" "$(cat "$SANDBOX/hand.read")"
: > "$STUB_DIR/release"
wait_until 15 test -f "$STUB_DIR/ended"
hand_start
bash "$RUN" run --stop "$ID" >/dev/null
: > "$STUB_DIR/release"
wait_until 20 grep -q 'Stopped: stop-requested' "$HAND"
assert_eq "0" "$?" "handoff: a graceful stop"
hand_start
bash "$RUN" run --stop "$ID" --now >/dev/null
wait_until 20 grep -q 'Stopped: aborted' "$HAND"
assert_eq "0" "$?" "handoff: a stop now"
: > "$STUB_DIR/release"

# The file itself: many writers, a bound, and records nobody should trust.
if python3 -I -B - "$GS/talos_handoff.py" "$SANDBOX/status" <<'PY'
import errno, importlib.util, json, os, shlex, stat, subprocess, sys
from pathlib import Path

script, folder = sys.argv[1], Path(sys.argv[2])
folder.mkdir(mode=0o700)
page = folder / 'talos-status.md'
mark = '<!-- talos-status-data '

def put(since, *words, pid=os.getpid()):
    return subprocess.Popen([sys.executable, '-I', script, 'put', folder, str(pid), str(since), 'mode=issue',
                             'stage=qa', *words], stderr=subprocess.PIPE, text=True)

def done(*procs):
    for proc in procs:
        assert proc.communicate()[1] == '' and proc.returncode == 0

def records():
    return json.loads(page.read_text().splitlines()[-1][len(mark):-4])

def show():
    return subprocess.run([sys.executable, '-I', script, 'show', folder], capture_output=True, text=True)

# 20 live runs and one that needs a look, then a churn of quiet ends.
done(*[put(n, 'issue=%d' % n) for n in range(1, 21)])
done(put(50, 'issue=50', 'wip=unsaved', 'result=failed:agent-failed'))
for start in range(100, 140, 10):
    done(*[put(n, 'issue=%d' % n, 'result=ok:none') for n in range(start, start + 10)])
kept = {r['since'] for r in records()}
assert set(range(1, 21)) | {50} <= kept and len(kept) == 33, sorted(kept)

# No watcher: a killed process is found out by the next run and by a read.
for finder in (lambda: done(put(300, 'issue=1')), show):
    victim = subprocess.Popen(['sleep', '60'])
    done(put(200, 'issue=77', pid=victim.pid))
    victim.kill()
    finder()   # still a zombie here, which is dead too
    victim.wait()
    assert [r['result'] for r in records() if r['pid'] == victim.pid] == ['interrupted']

# A record that was tampered with is dropped, not shown; the others stay.
lines = page.read_text().splitlines()
rows = records()
rows[0]['root'] = '/x\n# forged'
rows[1]['stage'] = 'qa; rm -rf /'
page.write_text('\n'.join(lines[:-1] + [mark + json.dumps(rows) + ' -->']) + '\n')
answer = show()
assert 'unusable records dropped' in answer.stderr and 'forged' not in answer.stdout + page.read_text()
assert 'rm -rf' not in page.read_text() and len(records()) == len(rows) - 2

# Free text never becomes a field, and a refused write changes nothing.
before = page.read_text()
for word in ('result=ok:some text', 'stage=$(id)', 'run=token', 'issue=-1'):
    proc = put(400, word)
    proc.communicate()
    assert proc.returncode and page.read_text() == before, word

def section(issue):
    return show().stdout.split('### Issue #%d\n' % issue)[1].split('\n##')[0]

# Cut mid-stage: its own lane is looked at first, and is the only one offered.
lane = folder.parent / "lane d'or $(x) `y` *z*"
lane.mkdir()
quoted = shlex.quote(str(lane))
done(put(500, 'mode=refill', 'home=auto', 'max=3', 'issue=61', 'refill=,62,63', 'lane=%s' % lane,
         'wip=unknown', 'result=interrupted'))
text = section(61)
assert '\n      git -C %s status\n' % quoted in text and "'$2 == %d'" % os.getpid() in text, text
assert 'pgid=,comm= ' in text and 'command=' not in text, text   # arguments can hold secrets
assert text.index('- Before any restart') < text.index('- Resume, only after that check'), text
assert 'run --lane %s --refill 61,62,63 ' % quoted in text and '--lane auto' not in text, text
# The lane is gone: what it held is not sent elsewhere, the untouched rest can go on.
lane.rmdir()
text = section(61)
assert 'not here now' in text and '--lane auto --refill 62,63 ' in text and 'refill 61' not in text, text

# A merge that may have happened is looked up, never repeated.
for n, words in enumerate((('stage=merge', 'result=interrupted'), ('stage=merge', 'result=failed:state-unavailable'),
                           ('result=ok:merge-failed',)), 64):
    done(put(500 + n, 'issue=%d' % n, 'pr=9%d' % n, 'wip=clean', *words))
    text = section(n)
    assert 'PR #9%d may have been merged' % n in text and 'Resume' not in text, text

for n, reason in enumerate(('max-total-dispatches', 'max-conflict-rounds', 'max-fix-attempts', 'budget-exceeded',
                            'awaiting-human-merge'), 70):
    done(put(500 + n, 'mode=refill', 'issue=%d' % n, 'refill=,99', 'wip=clean', 'result=failed:' + reason))
    text = section(n)
    assert 'has to settle #%d' % n in text and '--refill 99\n' in text and 'refill %d' % n not in text, text

# Saved work is kept when the run moves on, and at an end that finds local commits.
def saved(*words):
    done(put(700, *words))
    return next(r for r in records() if r['since'] == 700)
saved('issue=81', 'stage=developer', 'wip=unknown')
saved('stage=wait-provider-quota', 'wip=saved')
assert saved('issue=82', 'stage=developer', 'wip=unknown')['parked'] == [[81, 'set-aside', True]]
saved('stage=ci', 'wip=saved')
assert saved('wip=clean')['wip'] == 'saved'
assert saved('wip=unknown', 'result=interrupted')['wip'] == 'mixed'
assert 'Parked earlier: #81, reason set-aside' in section(82)

# Age says nothing about a run of another machine: it stays, bounded, as not verified.
# Which two of the first 20 were dropped above depends on who wrote first.
rows = records()
far = sorted((r for r in rows if r['since'] <= 20), key=lambda r: r['since'])[-14:]
for row in far:
    row.update(where='elsewhere pid:[1]', time=row['since'])
page.write_text('\n'.join(page.read_text().splitlines()[:-1] + [mark + json.dumps(rows) + ' -->']) + '\n')
assert '## Not verified' in show().stdout
text = section(far[-1]['issue'])
assert '(elsewhere)' in text and 'Resume' not in text, text
away = [r for r in records() if r['where'].startswith('elsewhere')]
assert len(away) == 12 and not any(r['result'] for r in away), away

# The rename is synced too, and a file system that cannot do that is no failure.
spec = importlib.util.spec_from_file_location('handoff', script)
handoff = importlib.util.module_from_spec(spec)
spec.loader.exec_module(handoff)
real, synced = os.fsync, []
def fsync(fd):
    if stat.S_ISDIR(os.fstat(fd).st_mode):
        synced.append(fd)
        raise OSError(errno.EINVAL, 'unsupported')
    real(fd)
os.fsync = fsync
handoff.put(str(folder), os.getpid(), 800, {'mode': 'issue', 'issue': '88', 'stage': 'qa'})
assert synced and any(r['since'] == 800 for r in records())

# Two Macs share no process numbers.
from types import SimpleNamespace
from unittest import mock
with mock.patch.object(handoff.sys, 'platform', 'darwin'):
    macs = []
    for name in ('mac-a.local', 'mac-b.local'):
        with mock.patch.object(handoff.os, 'uname', lambda: SimpleNamespace(nodename=name)):
            macs.append(handoff.where())
assert macs[0] != macs[1] and macs[0].startswith('mac-a.local '), macs
PY
then pass 'handoff: concurrent writers, churn, stale and tampered records'
else fail 'handoff: concurrent writers, churn, stale and tampered records'; fi
finish
