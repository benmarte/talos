"""Made-up finished runs behind the real binary, for the Run history page. It never reads an
installed Talos home: everything is in a temporary directory with its own HOME and TALOS_HOME, on
127.0.0.1 and a port the system picks, and it goes when this command ends.

  python3 -I -B tests/go_history_fixture.py check BINARY        no browser: answers, refusals, the CLI beside v0.29.0's
  python3 -I -B tests/go_history_fixture.py serve BINARY DIR    stays up for tests/go_history_browser.js; DIR must not exist

DIR/bookmarks is JSON with one link that holds a token: read it from a program and do not print it.
Remove DIR/up to end `serve`.
"""
import argparse
import contextlib
import http.cookiejar
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

_spec = importlib.util.spec_from_file_location('go_ui_parity', Path(__file__).resolve().with_name('go_ui_parity.py'))
parity = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(parity)

ORACLE = parity.ROOT / 'scripts/talos_runs.py'
NEVER = ('marker-', 'run-control', '"pid"', 'ok:', 'failed:', 'f' * 40)
TITLES = ['Cache product images', 'Split checkout form', 'Import old customers', 'Update setup guide', 'Export orders as CSV']


def run_id(n):
    return '%032x' % (0xa94 * 16 ** 20 + n)


def add_run(box, n, slug, issue, result, start, seconds=None, visible=True, events=(), log=None):
    """One run as a watcher leaves it, and the rows its driver wrote."""
    base = box / 'talos-home/run-control'
    folder = base / run_id(n)
    for path in (base, base / 'active', folder):
        path.mkdir(mode=0o700, exist_ok=True)
    pid = 300000 + n
    parity.put(folder / 'info', json.dumps(dict(id=run_id(n), slug=slug, worktree=str(box / slug.split('/')[1]), pid=pid,
        watcher=pid + 1, issue=issue, owner='marker-owner', visible=visible, detached=False, started=start * 10**9)))
    parity.put(folder / 'stage', f'reviewer {issue}\n')
    parity.put(folder / 'log', log or f'admitted {issue}\nplanner {issue}\ndeveloper {issue}\nqa {issue}\n{result}\n')
    parity.put(folder / 'live', '')
    os.utime(folder / 'live', (start, start))
    if result:
        parity.put(folder / 'result', result + '\n')
    if seconds is not None:
        parity.put(folder / 'ended', '')
        os.utime(folder / 'ended', (start + seconds, start + seconds))
    if events:
        name = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(start - 2))
        log = box / slug.split('/')[1] / '.git/talos/events.jsonl'
        log.parent.mkdir(parents=True, exist_ok=True)
        with log.open('a') as out:
            for after, row in events:
                out.write(json.dumps(dict(ts=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(start + after)), run_id=f'{pid}-{name}',
                                          sha='f' * 40, model='marker-model', profile='marker-profile', issue=issue, **row)) + '\n')


def stage(role, start, seconds, dispatch, pr=None, verdict=None):
    found = [(start, dict(event='stage_start', role='orchestrator', stage=role, dispatch_id=dispatch)),
             (start + seconds, dict(event='stage_complete', role=role, dispatch_id=dispatch, duration_s=seconds))]
    if verdict:
        found.append((start + seconds, dict(event=role, role=role, pr=pr, verdict=verdict, dispatch_id=dispatch)))
    return found


def fill(box, now):
    """64 runs that may be shown, one hidden and one of a project that is not in the list."""
    title = box / 'run/talos/meta'
    for i in range(64):
        issue, start, slug = 400 + i, now - 1800 * (i + 1) - 3600, 'acme/idle' if i % 4 == 1 else 'acme/widget'
        parity.put(title / f'{slug.replace("/", "_")}.issue.{issue}', TITLES[i % 5] + (' <img src=x onerror=alert(1)>' if i == 2 else '') + '\n')
        kind, pr, rows = i % 8, 500 + i, []
        rows += stage('planner', 5, 175, '1-1') + stage('developer', 200, 1020, '1-2', pr, 'PR_OPENED') + stage('qa', 1230, 360, '1-3', pr, 'FAIL')
        rows += stage('developer', 1600, 300, '1-4', pr, 'PASS') + stage('qa', 1910, 120, '1-5', pr, 'PASS') + stage('reviewer', 2040, 300, '1-6', pr, 'APPROVED')
        ends, seconds = 'ok:merged', 2520
        if kind == 0:
            rows.append((2500, dict(event='merged', role='orchestrator', pr=pr)))
        elif kind == 1:
            ends = 'ok:owner'
            rows = rows[:3] + [(400, dict(event='blocked', role='orchestrator', summary='one page or two? See /Users/marker-person/notes'))]
        elif kind == 2:
            ends, seconds = 'failed:marker-code', None
        elif kind == 3:
            ends, rows = 'ok:finished', []
        elif kind == 4:
            ends = 'ok:ci'
        elif kind == 5:
            ends = 'stop-requested'
        elif kind == 6:
            ends = ''
        add_run(box, i, slug, issue, ends, start, seconds, events=rows)
    add_run(box, 900, 'acme/widget', 990, 'ok:finished', now - 7200, 60, visible=False)
    add_run(box, 901, 'acme/elsewhere', 991, 'ok:finished', now - 7200, 60)


def check(binary):
    with tempfile.TemporaryDirectory(prefix='talos-history-') as scratch:
        box = Path(scratch).resolve() / 'native'
        with parity.serve(box, binary) as url:
            fill(box, int(time.time()))
            home, origin = box / 'talos-home', urllib.parse.urljoin(url, '/').rstrip('/')
            env = dict(HOME=str(box / 'home'), TALOS_HOME=str(home), PATH='/usr/bin:/bin', LC_ALL='C')
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
            opener.open(url, timeout=20).close()

            def ask(path, status=200, by=opener):
                try:
                    reply = by.open(origin + path, timeout=30)
                except urllib.error.HTTPError as error:
                    reply = error
                with reply:
                    text = reply.read().decode()
                    assert reply.status == status, (path, reply.status, status)
                assert not any(word in text for word in NEVER) and str(box) not in text, (path, 'something private')
                assert not any(run_id(n) in text for n in range(3)), (path, 'a run ID')
                return text

            def beside():
                """run --list, --status and --logs, byte for byte what v0.29.0 prints."""
                same = 0
                forms = [('--list', 'list', [])] + [(flag, word, [run_id(n)]) for n in (0, 1, 2, 6, 63, 900, 901, 9999)
                                                    for flag, word in (('--status', 'status'), ('--logs', 'logs'))]
                for flag, word, args in forms:
                    new = subprocess.run([str(binary), 'run', flag, *args], cwd=box / 'widget', env=env, capture_output=True, timeout=20)
                    old = subprocess.run([sys.executable, '-I', '-B', str(ORACLE), word, *args], cwd=box / 'widget', env=env, capture_output=True, timeout=20)
                    assert (new.returncode, new.stdout) == (old.returncode, old.stdout), (flag, args, new.stdout[:200], old.stdout[:200])
                    if args != [run_id(9999)]:
                        assert new.stderr == old.stderr, (flag, args, new.stderr, old.stderr)
                    same += 1
                return same

            compared = beside()
            first = json.loads(ask('/api/history'))
            assert first['total'] == 64 and first['pages'] == 3 and first['counts'] == dict(all=64, merged=8, completed=16, blocked=8, waiting=8, failed=8, stopped=8, interrupted=8), first['counts']
            rows = [row for page in (1, 2, 3) for row in json.loads(ask(f'/api/history?page={page}'))['rows']]
            assert [row['issue'] for row in rows] == list(range(400, 464)), 'newest first'
            by = {row['issue']: row for row in rows}
            assert by[400]['result'] == 'merged' and by[407]['result'] == 'completed', 'a merge without its record is not merged'
            assert by[401]['reason'].startswith('Needs an answer: one page or two? See [withheld]') and by[402]['seconds'] is None and by[403]['known'] is False
            assert json.loads(ask('/api/history?project=acme%2Fidle'))['counts']['all'] == 16
            assert json.loads(ask('/api/history?q=%23408'))['total'] == 1 and json.loads(ask('/api/history?q=export'))['total'] == 12
            detail = json.loads(ask('/api/history/run?run=' + rows[0]['run']))
            assert [step['name'] for step in detail['steps']] == ['Plan', 'Build', 'QA', 'Fix', 'QA', 'Review'], detail['steps']
            assert json.loads(ask('/api/history/log?run=' + rows[0]['run']))['lines'][0] == 'Run started, issue #400'
            for path in ('/api/history/run?run=' + run_id(0), '/api/history/log?run=' + run_id(900), '/api/history/log?run=..%2Factive', '/api/history?project=acme%2Felsewhere'):
                assert ask(path, 404) == '{"error":"That run or project is not available."}\n', path
            stranger = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            for path in ('/history', '/history.js', '/api/history', '/api/history/run?run=' + rows[0]['run'], '/api/history/log?run=' + rows[0]['run']):
                ask(path, 403, stranger)
            for path in ('/', '/map/acme-widget.html'):
                assert run_id(0) not in ask_page(opener, origin + path)
            assert beside() == compared
            print(f'{compared} forms of run --list, --status and --logs the same as v0.29.0 before and after, 64 runs on 3 pages, details, log and refusals passed')

            now = int(time.time())
            for n in range(1000, 5000):
                add_run(box, n, 'acme/widget', n, 'ok:finished', now - 400000 - n, 60)
            for name in ('first', 'next'):
                begun = time.monotonic()
                answer = json.loads(ask('/api/history?page=2'))
                print(f'{answer["total"]} runs, {name} answer: {time.monotonic() - begun:.2f} s')
                assert len(answer['rows']) == 25 and answer['total'] == 4064


def ask_page(opener, address):
    with opener.open(address, timeout=20) as reply:
        return reply.read().decode()


def attend(binary, folder):
    folder.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix='talos-history-') as scratch:
        box = Path(scratch).resolve() / 'native'
        with parity.serve(box, binary) as url:
            fill(box, int(time.time()))
            parity.put(folder / 'bookmarks', json.dumps(dict(native=url, root=str(box))))
            parity.put(folder / 'up', '')
            print('Private pages ready', flush=True)
            try:
                while (folder / 'up').exists():
                    if (folder / 'add').exists():
                        (folder / 'add').unlink()
                        add_run(box, 700, 'acme/widget', 700, 'ok:finished', int(time.time()) - 60, 30)
                    time.sleep(0.2)
            finally:
                for name in ('bookmarks', 'up', 'add'):
                    with contextlib.suppress(FileNotFoundError):
                        (folder / name).unlink()
                folder.rmdir()


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('mode', choices=['check', 'serve'])
    parser.add_argument('binary', type=Path)
    parser.add_argument('folder', type=Path, nargs='?')
    options = parser.parse_args()
    os.umask(0o077)
    program = options.binary.resolve(strict=True)
    if options.mode == 'check':
        check(program)
    else:
        attend(program, options.folder.absolute())
