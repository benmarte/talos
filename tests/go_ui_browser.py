"""Private pages for tests/go_ui_browser.js: the release and native UIs side by side, plus the
read-only views. It imports go_ui_parity.py's fixture and changes nothing in it.

  python3 -I -B tests/go_ui_browser.py serve BINARY DIR     stays up; DIR must not exist yet
  python3 -I -B tests/go_ui_browser.py step DIR STEP        while it is up

STEP is one of
  pulse      from now on a new blocked issue appears every few seconds, on every side
  quiet      stop that
  end-runs   the synthetic run ends on the two sides that can write; their files become valid to save
  stop       take everything down

DIR/bookmarks is JSON: one link per side, and the sandbox. The links hold tokens, so read the file
from a program and do not print it. Everything is on 127.0.0.1, on ports the system picks, over a
temporary directory with its own HOME and TALOS_HOME; it goes when this command ends.
"""
import argparse
import contextlib
import fcntl
import hmac
import http.client
import http.server
import importlib.util
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse

_spec = importlib.util.spec_from_file_location('go_ui_parity', Path(__file__).resolve().with_name('go_ui_parity.py'))
parity = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(parity)

# side -> (native, may write, opens the remote listener)
SIDES = {'stable': (False, True, False), 'native': (True, True, False), 'readonly': (True, False, False),
         'stableRemote': (False, True, True), 'remote': (True, True, True)}
STEPS = ('pulse', 'quiet', 'end-runs', 'stop')
EVERY = 4  # seconds from one pulse to the next: longer than live.js's 2 s poll
RUN = 'a80' + 29 * '0'


def read_only(binary, box):
    """The real binary, with --edit=false on its `ui` command and nothing else changed."""
    path = box.parent / (box.name + '-talos')
    parity.put(path, '#!/bin/sh\n[ "$1" = ui ] && set -- "$@" --edit=false\nexec "%s" "$@"\n' % binary)
    path.chmod(0o700)
    return path


def add_run(box):
    """One live run of the fixture's own process, in the private format both versions read. It is what
    draws the stop buttons. Nothing signals its pid: a stop only leaves a mark in this directory."""
    base = box / 'talos-home/run-control'
    folder = base / RUN
    for path in (base, base / 'active', folder):
        path.mkdir(mode=0o700)
    (base / 'active' / RUN).touch(mode=0o600)
    parity.put(folder / 'info', json.dumps(dict(
        id=RUN, slug='acme/widget', worktree=str(box / 'widget'), pid=os.getpid(), watcher=os.getpid(), issue=103,
        owner='fixture', visible=True, detached=True, started=1796641200 * 10**9)))
    parity.put(folder / 'stage', 'reviewer 103')
    parity.put(folder / 'log', 'synthetic run\n')
    live = os.open(folder / 'live', os.O_RDWR | os.O_CREAT | os.O_EXCL, 0o600)
    fcntl.flock(live, fcntl.LOCK_EX | fcntl.LOCK_NB)  # both versions take this lock as the proof of life
    return live


def end_runs(box):
    """What verify_routes() does on disk before it tries its writes."""
    for lane in (1, 3):
        (box / f'widget/.git/talos/lanes/{lane}.json').unlink(missing_ok=True)
    folder = box / 'talos-home/run-control' / RUN
    parity.put(folder / 'result', 'ok:fixture')
    (folder / 'ended').touch(mode=0o600)
    idle, widget = box / 'idle/talos.pipeline.json', box / 'widget/talos.pipeline.json'
    if not idle.exists():
        parity.put(idle, '{"agents":{"model":"before"}}\n')
    held = widget.read_text()
    parity.put(widget, held.replace('"name": "broken", "stages"', '"name": "broken", "collect": "true", "stages"'))


def pulse(box, count):
    """A new blocked issue, the way a run records one: an event, then the collected state."""
    state = box / 'widget/.git/talos'
    issue = 900 + count
    event = dict(ts=time.strftime('2026-12-07T11:%M:%SZ', time.gmtime(count)), event='blocked', issue=issue,
                 summary=f'pulse {count}')
    with (state / 'events.jsonl').open('a') as log:
        log.write(json.dumps(event) + '\n')
    collected = json.loads((state / 'state.json').read_text())
    blocked = [row for row in collected['collect']['blocked'] if row[1] < 900 and row != ['issue', issue]]
    collected['collect']['blocked'] = blocked + [['issue', issue]]
    parity.put(state / 'state.json.new', json.dumps(collected))
    (state / 'state.json.new').replace(state / 'state.json')


class Signer:
    """parity.access() signs once, for ten minutes. This signs again with the same throwaway key."""

    def __init__(self, root):
        self.settings, self.token = parity.access(root)
        self.key, self.made, self.lock = root / 'access.pem', time.monotonic(), threading.Lock()

    def current(self):
        with self.lock:
            if time.monotonic() - self.made > 300:
                part = lambda data: parity.base64.urlsafe_b64encode(data).rstrip(b'=').decode()
                claims = dict(iss='https://fixture.cloudflareaccess.com', aud='fixture', email='owner@example.invalid',
                              exp=int(time.time()) + 600)
                text = '.'.join(part(json.dumps(x).encode()) for x in (dict(alg='RS256', kid='fixture'), claims))
                signature = subprocess.run(['openssl', 'dgst', '-sha256', '-sign', str(self.key)], input=text.encode(),
                                           check=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=20).stdout
                self.token, self.made = text + '.' + part(signature), time.monotonic()
            return self.token


@contextlib.contextmanager
def edge(side, port, signer):
    """What a signed-in edge does for a remote page: it adds the signed header, and nothing else. A
    browser has to open the printed link first, as on the local pages, and can only GET."""
    link, session, cookie = secrets.token_hex(32), secrets.token_hex(32), 'talos_edge_' + side.lower()

    class Edge(http.server.BaseHTTPRequestHandler):
        protocol_version = 'HTTP/1.1'

        def log_message(self, *_):
            pass

        def answer(self, status, body=b'', headers=()):
            self.send_response(status)
            for name, value in headers:
                self.send_header(name, value)
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.headers.get_all('Host') != ['127.0.0.1:%d' % self.server.server_port]:
                return self.answer(403)
            if hmac.compare_digest(self.path.encode(), ('/?t=' + link).encode()):
                return self.answer(303, headers=[('Location', '/'), ('Cache-Control', 'no-store'), (
                    'Set-Cookie', f'{cookie}={session}; Path=/; HttpOnly; SameSite=Strict')])
            held = [one.strip() for line in self.headers.get_all('Cookie') or [] for one in line.split(';')]
            if not any(hmac.compare_digest(one.encode(), f'{cookie}={session}'.encode()) for one in held):
                return self.answer(403)
            upstream = http.client.HTTPConnection('127.0.0.1', port, timeout=20)
            try:
                upstream.request('GET', self.path, headers={'Cf-Access-Jwt-Assertion': signer.current()})
                reply = upstream.getresponse()
                if (reply.getheader('Content-Type') or '').startswith('text/event-stream'):
                    return self.answer(502)  # no remote page opens one
                kept = [(name, value) for name, value in reply.getheaders()
                        if name.lower() not in ('connection', 'content-length', 'date', 'server', 'transfer-encoding')]
                return self.answer(reply.status, reply.read(), kept)
            except (OSError, http.client.HTTPException):
                return self.answer(502)
            finally:
                upstream.close()

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Edge)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        yield f'http://127.0.0.1:{server.server_port}/?t={link}'
    finally:
        server.shutdown()
        server.server_close()


@contextlib.contextmanager
def side(name, root, binary, oracle, signer):
    native, writes, remote = SIDES[name]
    box = root / name
    program = (binary if writes else read_only(binary, box)) if native else None
    settings = None
    if remote:
        with socket.socket() as probe:
            probe.bind(('127.0.0.1', 0))
            settings = dict(signer.settings, port=probe.getsockname()[1])
    with parity.serve(box, program, oracle, settings) as url:
        live = add_run(box)
        try:
            if remote:
                with edge(name, settings['port'], signer) as outside:
                    yield outside
            else:
                yield url
        finally:
            os.close(live)


def attend(folder, root):
    """Do the steps asked for, one file at a time, until `stop`."""
    request, pulsing, count, due = folder / 'step', False, 0, 0
    print('Private pages ready', flush=True)
    while True:
        word = request.read_text().strip() if request.exists() else ''
        if word == 'end-runs':
            for name in ('stable', 'native'):
                end_runs(root / name)
        elif word in ('pulse', 'quiet'):
            pulsing, due = word == 'pulse', 0
        if word:
            request.unlink()
        if word == 'stop':
            return
        if pulsing and time.monotonic() >= due:
            count, due = count + 1, time.monotonic() + EVERY
            for name in SIDES:
                pulse(root / name, count)
        time.sleep(0.2)


def serve(binary, folder):
    folder.mkdir(mode=0o700)  # refuses a directory that is already there
    try:
        with tempfile.TemporaryDirectory(prefix='talos-ui-view-') as scratch, contextlib.ExitStack() as stack:
            root = Path(scratch).resolve()
            oracle = parity.release(root)
            signer = Signer(root)
            links = {name: stack.enter_context(side(name, root, binary, oracle, signer)) for name in SIDES}
            parity.put(folder / 'bookmarks', json.dumps(dict(links, root=str(root))))
            attend(folder, root)
            for name in SIDES:
                assert not (root / name / 'claude-ran').exists(), name + ' ran the claude stand-in'
    finally:
        for name in ('bookmarks', 'step', 'step.new'):
            (folder / name).unlink(missing_ok=True)
        folder.rmdir()


def step(folder, word):
    if not (folder / 'bookmarks').exists():
        sys.exit('no pages are up for this directory')
    parity.put(folder / 'step.new', word)
    (folder / 'step.new').replace(folder / 'step')
    until = time.monotonic() + 15
    while (folder / 'step').exists():
        if time.monotonic() > until:
            sys.exit('no answer: ' + word)
        time.sleep(0.1)
    print('done:', word)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest='command', required=True)
    up = commands.add_parser('serve')
    up.add_argument('binary', type=Path)
    up.add_argument('folder', type=Path)
    ask = commands.add_parser('step')
    ask.add_argument('folder', type=Path)
    ask.add_argument('word', choices=STEPS)
    args = parser.parse_args()
    os.umask(0o077)
    if args.command == 'step':
        return step(args.folder, args.word)
    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(number, lambda *_: sys.exit(1))
    serve(args.binary.resolve(strict=True), args.folder.absolute())


if __name__ == '__main__':
    main()
