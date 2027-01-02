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
                found = dict(ts=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(start + after)), run_id=f'{pid}-{name}',
                             sha='f' * 40, profile='marker-profile', issue=issue)
                if row.get('event') not in ('stage_attempt', 'stage_complete'):
                    found['model'] = 'marker-model'  # a launch's own model is shown on the page; any other row's is not
                out.write(json.dumps(dict(found, **row)) + '\n')


def stage(role, start, seconds, dispatch, pr=None, verdict=None):
    found = [(start, dict(event='stage_start', role='orchestrator', stage=role, dispatch_id=dispatch)),
             (start + seconds, dict(event='stage_complete', role=role, dispatch_id=dispatch, duration_s=seconds))]
    if verdict:
        found.append((start + seconds, dict(event=role, role=role, pr=pr, verdict=verdict, dispatch_id=dispatch)))
    return found


def launch(role, at, dispatch, verdict, **figures):
    """The runner's own row for one launch, as the engine writes it: the figures it recorded and no others."""
    return (at, dict(event='stage_complete', role=role, dispatch_id=dispatch, attempt_index=figures.pop('index', None), verdict=verdict, **figures))


def agents(pr):
    """Run 0's rows, for Agent activity: a retried build that changed runner, a recorded 0, a fix round that recorded
    no usage, and a model that only some launches name. Seven launches, six of which recorded tokens (5200 in all)."""
    use = dict(runner='claude', model='claude-sonnet-fixture', effort='high', pool='plan')

    def route(provider, source, model):
        """What a launch records of its route: a closed provider word, where it was chosen, where the model name came from."""
        return dict(provider=provider, route_source=source, model_source=model)

    again = launch('developer', 1200, '1-2', 'PASS', index=2, runner='codex', model='gpt-fixture', tokens=2000, tool_uses=11,
                   input_tokens=300, output_tokens=900, cache_write_tokens=800, cache_read_tokens=0, duration_s=1000,
                   **route('openai', 'default', 'reported'))  # the retry went to another runner, so to another provider
    rows = [(5, dict(event='stage_start', role='orchestrator', stage='planner', dispatch_id='1-1')),
            launch('planner', 180, '1-1', 'PASS', tokens=1200, tool_uses=7, input_tokens=200, output_tokens=400, cache_write_tokens=600,
                   cache_read_tokens=5000, duration_s=175, **route('claude-login', 'default', 'configured'), **use),
            (200, dict(event='stage_start', role='orchestrator', stage='developer', dispatch_id='1-2')),
            (700, dict(event='stage_attempt', role='developer', dispatch_id='1-2', attempt_index=1, verdict='FAIL', tokens=900, tool_uses=4,
                       input_tokens=100, output_tokens=300, cache_write_tokens=500, cache_read_tokens=2000,
                       reported_model='claude-haiku-fixture', reported_models=2,  # the usage named two models, haiku the busiest
                       **route('gateway', 'env', 'configured'), **use)),
            again, (1220, dict(event='developer', role='developer', pr=pr, verdict='PR_OPENED', dispatch_id='1-2')),
            (1230, dict(event='stage_start', role='orchestrator', stage='qa', pr=pr, dispatch_id='1-3')),
            launch('qa', 1590, '1-3', 'PASS', pr=pr, tokens=0, input_tokens=0, runner='claude', duration_s=360,
                   provider='bedrock', route_source='profile'),
            (1590, dict(event='qa', role='qa', pr=pr, verdict='FAIL', dispatch_id='1-3')),
            (1600, dict(event='stage_start', role='orchestrator', stage='developer', pr=pr, dispatch_id='1-4')),
            launch('developer', 1900, '1-4', 'PASS', pr=pr, runner='codex', duration_s=300),
            (1900, dict(event='developer', role='developer', pr=pr, verdict='PR_OPENED', dispatch_id='1-4')),
            (1910, dict(event='stage_start', role='orchestrator', stage='qa', pr=pr, dispatch_id='1-5')),
            launch('qa', 2030, '1-5', 'PASS', pr=pr, tokens=300, input_tokens=100, output_tokens=200, duration_s=120, **route('claude-plan', 'default', 'configured'), **use),
            (2030, dict(event='qa', role='qa', pr=pr, verdict='PASS', dispatch_id='1-5')),
            (2040, dict(event='stage_start', role='orchestrator', stage='reviewer', pr=pr, dispatch_id='1-6')),
            launch('reviewer', 2340, '1-6', 'PASS', pr=pr, tokens=800, tool_uses=2, duration_s=300, **route('unknown', 'default', 'reported'), **use),
            (2340, dict(event='reviewer', role='reviewer', pr=pr, verdict='APPROVED', dispatch_id='1-6')),
            (2500, dict(event='merged', role='orchestrator', pr=pr))]
    # A launch without an attempt index is not one of a retried dispatch.
    return [(at, {key: value for key, value in row.items() if value is not None}) for at, row in rows]


def fill(box, now):
    """64 runs that may be shown, one hidden and one of a project that is not in the list."""
    title = box / 'run/talos/meta'
    for i in range(64):
        issue, start, slug = 400 + i, now - 1800 * (i + 1) - 3600, 'acme/idle' if i % 4 == 1 else 'acme/widget'
        for key in (slug.replace('/', '_'), slug.replace('/', '%2F')):  # the release layout and the full-slug key
            parity.put(title / f'{key}.issue.{issue}', TITLES[i % 5] + (' <img src=x onerror=alert(1)>' if i == 2 else '') + '\n')
        kind, pr, rows = i % 8, 500 + i, []
        rows += stage('planner', 5, 175, '1-1') + stage('developer', 200, 1020, '1-2', pr, 'PR_OPENED') + stage('qa', 1230, 360, '1-3', pr, 'FAIL')
        rows += stage('developer', 1600, 300, '1-4', pr, 'PASS') + stage('qa', 1910, 120, '1-5', pr, 'PASS') + stage('reviewer', 2040, 300, '1-6', pr, 'APPROVED')
        ends, seconds = 'ok:merged', 2520
        if kind == 0:
            rows.append((2500, dict(event='merged', role='orchestrator', pr=pr)))
            if i == 0:
                rows = agents(pr)  # run #400: the one that the browser opens, with retries, two runners and gaps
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
        root = Path(scratch).resolve()
        box = root / 'native'
        oracle = parity.release(root)
        with parity.serve(box, binary, oracle) as url:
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
                    old = subprocess.run([sys.executable, '-I', '-B', str(oracle / 'scripts/talos_runs.py'), word, *args],
                                         cwd=box / 'widget', env=env, capture_output=True, timeout=20)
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
            activity = detail['activity']
            assert [(a['step'], a.get('launch', 0), a['runner'], a['model'], a['tokens']) for a in activity['attempts']] == [
                ('Plan', 0, 'claude', 'claude-sonnet-fixture', 1200), ('Build', 1, 'claude', 'claude-sonnet-fixture', 900),
                ('Build', 2, 'codex', 'gpt-fixture', 2000), ('QA', 0, 'claude', None, 0), ('Fix', 0, 'codex', None, None),
                ('QA', 0, 'claude', 'claude-sonnet-fixture', 300), ('Review', 0, 'claude', 'claude-sonnet-fixture', 800)], activity['attempts']
            assert activity['totals'] == dict(tokens=5200, recorded=6, attempts=7, partial=True), activity['totals']
            assert [(a['provider'], a['route_source'], a['model_source']) for a in activity['attempts']] == [
                ('claude-login', 'default', 'configured'), ('gateway', 'env', 'configured'), ('openai', 'default', 'reported'),
                ('bedrock', 'profile', None), (None, None, None), ('claude-plan', 'default', 'configured'),
                ('unknown', 'default', 'reported')], 'one provider per launch, none for the legacy launch'
            assert [a['role'] for a in activity['attempts']] == ['planner', 'developer', 'developer', 'qa', 'developer', 'qa', 'reviewer'], 'the recorded role of each launch'
            assert [(a['reported_model'], a['reported_models']) for a in activity['attempts']][:3] == [
                (None, None), ('claude-haiku-fixture', 2), (None, None)], 'the reported model only where it differs'
            assert activity['attempts'][3]['tool_uses'] is None
            assert activity['attempts'][3]['input_tokens'] == 0 and activity['attempts'][2]['cache_read_tokens'] == 0, 'a recorded 0 stays 0'
            assert all(len(a['label']) == 8 and a['dispatch'] for a in activity['attempts']), 'a short label, never the dispatch ID'
            assert json.loads(ask('/api/history/run?run=' + rows[1]['run']))['activity']['attempts'][0]['tokens'] is None, 'no usage is not 0'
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
        root = Path(scratch).resolve()
        box = root / 'native'
        oracle = parity.release(root)
        with parity.serve(box, binary, oracle) as url:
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
