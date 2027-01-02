"""Run the release and native UIs on equivalent synthetic projects, never an installed home."""
import argparse
import base64
import contextlib
import difflib
import hashlib
import html
import http.cookiejar
import io
import json
import os
from pathlib import Path
import re
import selectors
import shutil
import signal
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from html.parser import HTMLParser

ROOT = Path(__file__).resolve().parents[1]
TAG = 'v0.29.0'
MISSION = 'tests/test-ui-mission-control.sh'
PAGES = {'fleet': '/', 'dashboard': '/map/acme-widget.html', 'idle': '/map/acme-idle.html',
         'global': '/global', 'project': '/project/acme/widget', 'agent': '/agent/qa?project=acme%2Fwidget',
         'raw': '/json?project=acme%2Fwidget', 'raw-global': '/json?file=global'}
SECRETS = ('user:secret@', 'user:hidden@', 'private-report-text')
MASK = '"<masked>"'
# The one deliberate difference between the servers. v0.29.0's raw editor sends
# a file as it is on disk, the password of these two fixture URLs included; the
# native one masks the value that holds it. Each raw page names its own URL.
RAW_VALUES = {'raw': '"--url https://user:hidden@args.test:81/v1"',
              'raw-global': '"https://user:secret@gateway.test:8080/v1"'}
# The other one, a privacy improvement: v0.29.0 prints where a checkout is in the
# run command of its saved and remote pages. Native saved pages name the project's
# folder instead, and native remote pages have no run command. take_path() asks
# for the exact text on both sides; nothing else about these pages is excused.
RUN_RELEASE = '<p>Runs start in a terminal:</p><code>cd %s &amp;&amp; bash ~/.talos/scripts/talos.sh run</code>'
RUN_SAVED = "<p>Runs start in a terminal, in the project's folder:</p><code>talos run</code>"
# The third, asked for: without dashboard.port, native opens on 7410 where v0.29.0
# took a free port, so the global form names that number where the release says
# "unset". take_port() asks for both rows whole; every other row is compared.
PORT_ROW = ('<tr data-key="dashboard.port"><th><code>dashboard.port</code></th><td>int</td><td><span class="value inherited">'
            '%s</span></td><td>default</td><td><span class="edit" data-file="global" data-path="dashboard.port" data-type="int">'
            '<input type="number" step="1" value="" placeholder="%s"><button type="button" class="clear" title="remove from this file">'
            '&times;</button></span></td></tr>')
PORT_RELEASE, PORT_NATIVE = PORT_ROW % ('unset', 'unset'), PORT_ROW % ('7410', '7410')
# The fourth, asked for: native draws the Lanes panel its own way. take_lanes()
# takes the release's panel apart, every character of it, writes the native one
# from the same facts and asks for that text whole. The style sheet is the
# release's with lanes.css and below.css put in. The rest of each page is compared as before.
LANES_CSS = ''.join((ROOT / 'internal/webui' / name).read_text().rstrip('\n') for name in ('lanes.css', 'below.css'))
LANES_PART = re.compile(r'(<section class="mc-part mc-sec-lanes mc-panel wide" data-part="lanes" id="part-lanes">)(.*?)(</section>)', re.S)
LANE_STAGES = ['Validate', 'Spec', 'Build', 'QA', 'Review']
LANE_ROLES = dict(validator=0, pm=1, developer=2, qa=3, reviewer=4)
_FOOT = 'Tokens count finished stages; the running stage reports when it ends.'
LANES_RELEASE = re.compile(
    r'<div class="mc-head"><h2>Lanes</h2><span class="mc-note">(\d+) of (\d+) slots held</span></div>'
    r'((?:<p class="mc-note"[^>]*>(?:(?!</p>).)*</p>)*)<div class="mc-lanes">((?:<article class="mc-lane c-(?:(?!</article>).)*</article>)*)'
    r'((?:<article class="mc-lane free" data-lane="free"><svg (?:(?!</svg>).)*</svg><div class="mc-lane-main"><h3><b>free</b>'
    r'<span>Waiting for the next issue</span></h3></div></article>)*)</div>(?:<p class="mc-foot">and (\d+) more free slots?</p>)?'
    r'<p class="mc-foot">' + _FOOT + '</p>', re.S)
LANE_RELEASE = re.compile(
    r'<article class="mc-lane c-[a-z]+" data-lane="(?P<at>\d+)" data-issue="(?P<issue>\d+)" data-progress="(?P<progress>\d+)">'
    r'(?P<ring><svg (?:(?!</svg>).)*</svg>)<div class="mc-lane-main"><h3>(?P<link>(?:(?!<span>).)*)<span>(?P<title>[^<]*)</span>'
    r'(?:<em class="mc-tag c-amber">fix round (?P<round>\d+)</em>)?</h3><p class="mc-pills"><span>lane \d+</span><span>(?P<slug>[^<]*)</span>'
    r'<span class="tone">(?P<role>[a-z]+)</span>(?:<span>[^<]*</span>)*</p>(?P<badge><span class="mc-obs-badge"(?:(?!<p |<div ).)*)?'
    r'(?:<p class="mc-note" data-state="(?P<state>[a-z]+)">(?P<words>[^<]*)</p>)?<div class="mc-track">(?P<track>(?:<i(?: class="(?:at|on)")?></i>)*)</div></div>'
    r'<dl><div><dt>In stage</dt><dd data-figure="stage">(?P<since>(?:(?!</dd>).)*)</dd></div><div><dt>Tokens</dt>'
    r'<dd data-figure="tokens" data-value="(?P<value>\d+)">(?P<tokens>[^<]*)</dd></div></dl></article>', re.S)
# The fifth, asked for: the editor's Fleet and Dashboard pages lead to native's Run
# history, with one tab and one box under Needs you. take_history() asks for both
# texts whole, takes them out and allows the history's address nowhere else: not on
# another page, a saved one or a remote one.
HISTORY_PAGES = {'fleet': '/history', 'fleet, list': '/history', 'dashboard': '/history?project=acme/widget', 'idle': '/history?project=acme/idle'}
HISTORY_TAB = '<a class="tab" data-tab="run" href="%s">Run history</a>'
HISTORY_SIDE = '<div class="mc-side" style="flex:1 1 340px;min-width:0;display:flex;flex-direction:column;gap:16px"><section class="mc-part mc-sec-needs '
HISTORY_BOX = ('<section class="mc-part mc-panel" style="flex:0 0 auto" data-part="finished" id="part-finished"><h2>Finished runs</h2><p class="mc-sub">'
               'Results and logs have their own page.</p><a href="%s" style="display:inline-flex;align-items:center">Open Run history \u203a</a></section></div>')
# The sixth, asked for: native's Live pipeline draws only the agents a project
# runs. v0.29.0 draws every stage of the flow, the ones its settings leave off
# too. idle and old declare nothing, so planner, designer and adversarial are off
# by default and threat has no pipeline.risk_areas. The widget's own flow is all
# on. take_pipeline() takes exactly those empty release nodes out of the pages
# that draw idle's or old's flow. Every other node, the facts and the rest of the
# page are compared as they came.
PIPELINE_OFF = ('planner', 'designer', 'threat', 'adversarial')
PIPELINE_PAGES = {'fleet', 'idle', 'acme-idle'}  # live, saved and remote names of those pages
PIPELINE_PART = re.compile(r'<section class="mc-part mc-sec-pipeline [^"]*" data-part="pipeline" id="part-pipeline">.*?</section>', re.S)
PIPELINE_EMPTY = ('<div class="mc-node c-cyan(?: fed)?" data-stage="%s"><div class="mc-orb"><b data-count="0">0</b></div>'
                  '<span class="mc-node-name">[^<]*</span><span class="mc-avg" data-avg="0">no runs yet</span></div>')
CHECKOUTS = {'fleet': ('widget', 'idle', 'old'), 'acme-widget': ('widget',), 'acme-idle': ('idle',)}
REMOTE = {'fleet': '/', 'acme-widget': '/map/acme-widget.html', 'acme-idle': '/map/acme-idle.html'}
# What native remote pages leave out besides, in page order: settings links and
# menus that are 404 or refused there and the local file's path. It
# is hardening that the Go tests require. A change to any of it is a mismatch.
_OFF = ("Settings Runs start in a terminal: cd $BOX/%s && talos run \u22ef Removes this project from this list only: "
        'no file and no config is deleted. Remove from list')
_LIST = "Settings \u22ef Removes this project from Talos's list only: no file and no config is deleted. Remove from list"
_FILE = '$BOX/talos-home/talos.pipeline.json'
_CARD, _ROW = ('a /project/acme/%s, summary, summary, button', 'a /project/acme/%s, summary, button')
REMOTE_HIDES = {
    'fleet': dict(
        pieces=['switcher'],
        controls=['summary', 'input pick-search, a /global, a /map/acme-widget.html, a /map/acme-idle.html, '
                  'a /map/acme-old.html, a /, a /#add, a /, a /global', 'a /#add, summary',
                  _CARD % 'widget', _CARD % 'idle', _CARD % 'old', _ROW % 'widget', _ROW % 'idle', _ROW % 'old'],
        words=[f'All projects {_FILE} All projects Global {_FILE} Recent \u00b7 3 of 3 acme/widget run going github '
               '\u00b7 14 keys set \u00b7 last active 2026-12-07 acme/idle github \u00b7 no file yet \u00b7 last active '
               '2026-12-02 acme/old github \u00b7 no file yet \u00b7 last active 2026-12-01 All projects (3) \u2192 '
               '+ Add a project\u2026', 'Global settings',
               "Add a project Run the queue Runs start in a terminal, in the project's folder: talos run",
               'local', _OFF % 'widget', 'claude', _OFF % 'idle', 'claude',
               _OFF % 'old', _LIST, _LIST, _LIST]),
    'acme-widget': dict(
        pieces=['profile'], controls=['a /global', 'a /project/acme/widget, summary', 'summary'],
        words=['Global', 'Settings Profile: local A run is in flight; switch when it ends',
               'Run the queue Runs start in a terminal: cd $BOX/widget && talos run']),
    'acme-idle': dict(
        pieces=['profile'], controls=['a /global', 'a /project/acme/idle, summary', 'summary'],
        words=['Global', 'Settings Profile: claude', 'Run the queue Runs start in a terminal: cd $BOX/idle && talos run'])}


def release(root):
    """Stage the oracle once inside this run's private temporary directory."""
    dest = root / 'release'
    dest.mkdir(mode=0o700)
    # Like internal/release029, ignore inherited repository and config overrides.
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull, GIT_TERMINAL_PROMPT='0',
               GIT_NO_REPLACE_OBJECTS='1', GIT_NO_LAZY_FETCH='1', GIT_CEILING_DIRECTORIES=str(ROOT.parent))
    result = subprocess.run(['git', 'archive', '--format=tar', 'refs/tags/' + TAG, '--', 'scripts', MISSION],
                            cwd=ROOT, env=env, capture_output=True, timeout=20)
    if result.returncode:
        raise SystemExit(f'Cannot read the {TAG} UI oracle: {result.stderr.decode(errors="replace").strip()}\n'
                         f'Fetch it with `git fetch origin tag {TAG} --no-tags`')
    with tarfile.open(fileobj=io.BytesIO(result.stdout), mode='r:') as archive:
        for member in archive:
            if member.isdir():
                continue
            path = Path(member.name)
            if not member.isfile() or '..' in path.parts or not (path.parent == Path('scripts') or member.name == MISSION):
                raise ValueError(f'Unexpected release archive entry: {member.name!r}')
            target = dest / path
            target.parent.mkdir(mode=0o700, exist_ok=True)
            with archive.extractfile(member) as source, target.open('xb') as output:
                shutil.copyfileobj(source, output)
            target.chmod(0o700 if member.mode & 0o111 else 0o600)
    return dest


def literal(cases, name):
    block = cases.split('cat > "' + name + '" <<\'JSON', 1)[1]
    delimiter, body = block.split("'\n", 1)
    return body.split('\nJSON' + delimiter + '\n', 1)[0] + '\n'


def put(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(data)


def seed(box, oracle):
    # Reuse data, not shell code, from the release acceptance test.
    cases = (oracle / MISSION).read_text()
    home, tool = box / 'home', box / 'talos-home'
    home.mkdir(parents=True)
    # The release refuses a profile whose runner is not on PATH. This stand-in
    # only has to be there: main() fails if anything ever runs it.
    probe = box / 'bin/claude'
    put(probe, '#!/bin/sh\n: > "' + str(box / 'claude-ran') + '"\nexit 97\n')
    probe.chmod(0o700)
    env = dict(HOME=str(home), TALOS_HOME=str(tool), XDG_RUNTIME_DIR=str(box / 'run'),
               PATH=str(probe.parent) + ':/usr/bin:/bin', TMPDIR=str(box), GIT_CONFIG_NOSYSTEM='1',
               GIT_ALLOW_PROTOCOL='file', GIT_TERMINAL_PROMPT='0', GIT_CEILING_DIRECTORIES=str(box),
               TALOS_NOW='1796644800', TALOS_FLEET_DIR=str(box / 'shared'),
               TALOS_SETTINGS_NO_OPEN='1', TALOS_STATUSLINE_LINKS='0', LC_ALL='C', TZ='UTC')
    put(tool / 'talos.pipeline.json', literal(cases, '$GFILE'))
    registry = {}
    for name, day in [('widget', '07'), ('old', '01'), ('idle', '02')]:
        dest = box / name
        dest.mkdir()
        for cmd in [['init', '-q'], ['remote', 'add', 'origin', 'git@github.com:acme/' + name + '.git']]:
            subprocess.run(['git', *cmd], cwd=dest, env=env, check=True)
        stamp = f'2026-12-{day}T10:00:00Z'
        registry['acme/' + name] = dict(root=str(dest), file=f'acme-{name}.html', provider='github',
                                         updated=stamp, state_read=stamp, line='x')
    registry['acme/widget']['run'] = dict(going=True, lanes=1)
    repo = box / 'widget'
    put(repo / 'talos.pipeline.json', literal(cases, '$PFILE'))
    state = repo / '.git/talos'
    for name in ['events.jsonl', 'state.json', 'lanes/2.json', 'quality/latest.json']:
        put(state / name, literal(cases, '$STATE/' + name))
    for index, issue, role, at, suffix in [(1, 103, 'reviewer', '11:00', ''), (3, 104, 'qa', '11:50', '-lane-7')]:
        put(state / f'lanes/{index}.json', json.dumps(dict(worktree=str(repo) + suffix, issue=issue, role=role,
            stage_start=f'2026-12-07T{at}:00Z', ts=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), pid=os.getpid())))
    for name, observer, role, ids in [('103/reviewer/results/lint', 'lint', 'reviewer', 'ab'),
                                       ('104/last', 'lint', 'developer', 'cde'), ('103/last', 'fmt', 'qa', '')]:
        put(state / f'observers/{name}.json', json.dumps(dict(observer=observer, role=role, findings=[dict(id=i) for i in ids])))
    for key in ('acme_widget', 'acme%2Fwidget'):  # the release layout and the full-slug key
        put(box / f'run/talos/meta/{key}.issue.103', 'Cache the widget list\n')
    for scope in (repo, tool):
        put(scope / 'skills/house-style/SKILL.md', 'x\n')
    put(tool / 'maps/index.json', json.dumps(registry, indent=1))
    return repo, env, registry


@contextlib.contextmanager
def serve(box, binary, oracle, remote=None):
    repo, env, registry = seed(box, oracle)
    if remote:
        settings = box / 'talos-home/talos.pipeline.json'
        data = json.loads(settings.read_text())
        assert 'dashboard' not in data
        put(settings, json.dumps(dict(data, dashboard=dict(remote=remote)), indent=2) + '\n')
    scripts = oracle / 'scripts'
    cmd = [binary, 'ui'] if binary else [sys.executable, '-I', '-B', str(scripts / 'talos-settings.py'), '--ui']
    # The release only serves registered pages which also exist on disk. Its own
    # `talos.sh ui` draws this checkout's map once more before it starts the
    # server, as the native command does, so the saved page's switcher knows it.
    for target in (box / 'idle', repo) if binary else (box / 'idle', repo, None):
        if target:
            put(box / 'talos-home/maps/index.json', json.dumps(registry, indent=1))
        target = target or repo
        publish = [binary, 'map'] if binary else [
            sys.executable, '-I', '-B', str(scripts / 'talos-map.py'),
            '--root', str(target), '--repo', 'acme/' + target.name, '--provider', 'github',
            '--events', str(target / '.git/talos/events.jsonl'), '--state', str(target / '.git/talos/state.json'),
            '--titles', str(box / 'run/talos/meta'), '--home', env['TALOS_HOME'], '--scripts', str(scripts),
            '--stage-timeouts', 'default=21600', '--profile', 'local' if target == repo else 'claude',
            '--profiles', 'claude,local,repo-prof' if target == repo else 'claude,local']
        subprocess.run(publish, cwd=target, env=env, check=True, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, timeout=20)
    cmd += ['--no-open', '--repo', str(repo), '--port', '0']
    with (box / 'diagnostic').open('w') as diag:
        proc = subprocess.Popen(cmd, cwd=repo, env=env, stdout=subprocess.PIPE, stderr=diag, stdin=subprocess.DEVNULL)
        try:
            with selectors.DefaultSelector() as sel:
                sel.register(proc.stdout, selectors.EVENT_READ)
                if not sel.select(15):
                    raise RuntimeError('fixture startup timed out')
            line = proc.stdout.readline().decode().strip()
            if not re.fullmatch(r'ui=http://127\.0\.0\.1:[0-9]+/[^?]*\?t=[a-f0-9]{64}', line):
                raise RuntimeError('fixture launch failed: ' + (box / 'diagnostic').read_text()[:500])
            url = line[3:]
            assert urllib.parse.urlsplit(url).port != 7410
            # Native launch refreshes its own metadata before printing its link.
            # Keep both inputs byte-equivalent apart from private temp paths.
            put(box / 'talos-home/maps/index.json', json.dumps(registry, indent=1))
            yield url
        finally:
            proc.terminate()
            try:
                proc.wait(5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            proc.stdout.close()


class Surface(HTMLParser):
    def __init__(self, body, box, page=''):
        super().__init__()
        self.parts, self.pieces, self.facts, self.controls, self.words = [], [], [], [], []
        self.page, self.tag, self.title, self.ids, self.links = page, '', '', set(), set()
        self.ignore = False
        # Normalize only sandbox paths and the changed executable spelling.
        body = body.replace(str(box), '$BOX')
        body = body.replace('bash ~/.talos/scripts/talos.sh', 'talos').replace('talos.sh ', 'talos ')
        body = body.replace('pipeline-config.sh --show', 'talos config show')
        body = body.replace('pipeline-agent.sh --resolve-roles', 'talos agents --resolve-roles')
        self.feed(body)
        self.close()

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        self.tag = tag
        self.ids.add(a.get('id'))
        # A served link is where the browser goes: x.html and /map/x.html are
        # one place on a map page. verify_links() opens every one of them.
        href = a.get('href', '')
        if tag == 'a' and self.page and href:
            href = urllib.parse.urljoin(self.page, href)
            if href.startswith('/') and not href.startswith('//'):
                self.links.add(href)
        if tag in ('style', 'script'):
            self.ignore = True
        for key, target in [('data-part', self.parts), ('data-piece', self.pieces)]:
            if key in a:
                target.append(a[key])
        for key in ('data-kpi', 'data-values', 'data-rate', 'data-state', 'data-cell', 'data-stage', 'data-issue',
                    'data-fact', 'data-key', 'data-role', 'data-profile', 'data-observer', 'data-panel', 'data-section'):
            if key in a:
                self.facts.append((key, a[key]))
        if tag in ('input', 'select', 'textarea', 'button', 'form', 'summary', 'a') and a.get('type') != 'hidden':
            self.controls.append((tag, a.get('id', ''), a.get('name', ''), a.get('type', ''), a.get('action', ''),
                                  href, 'disabled' in a, 'checked' in a))

    def handle_endtag(self, tag):
        if tag in ('style', 'script'):
            self.ignore = False

    def handle_data(self, text):
        if not self.ignore:
            self.words.extend(text.split())
            if self.tag == 'title':
                self.title += text


def take_path(box, name, markup, native, saved):
    """The accepted difference, exactly: each checkout's path once on the
    release's page, in its run command, and no path from the sandbox on ours.
    Returns the page to compare, everything else on it as it came."""
    roots = CHECKOUTS[name]
    if native:
        assert str(box) not in markup, (name, 'the page shows where the checkout is')
        assert markup.count(RUN_SAVED) == (len(roots) + (name == 'fleet') if saved else 0), (name, 'run command')
        return markup
    for root in roots:
        command = RUN_RELEASE % (box / root)
        assert markup.count(command) == 1, (name, root, 'the release no longer shows this checkout path')
        if saved:
            markup = markup.replace(command, RUN_SAVED)
    if saved:
        assert str(box) not in markup, (name, 'the release shows another private path')
    return markup


def lane_card(m, live):
    at = LANE_ROLES[m['role']]
    assert m['track'] == '<i class="on"></i>' * at + '<i class="at"></i>' + '<i></i>' * (len(LANE_STAGES) - at - 1), m['track']
    title = '' if m['title'] == 'in ' + LANE_STAGES[at] else f'<span>{m["title"]}</span>'
    figures = [] if m['since'] == '-' else [f'<span data-figure="stage" title="In this stage">{m["since"]}</span>']
    if m['value'] != '0':
        figures.append(f'<span data-figure="tokens" data-value="{m["value"]}">{m["tokens"]} tokens</span>')
    assert (m['state'], m['words']) in ([('working', 'Working'), ('held', 'Lane held: stage not confirmed')] if live else [(None, None)])
    held = '<p class="mc-lane-state">Lane held, stage not confirmed</p>' if m['state'] == 'held' else ''
    steps = ''.join('<li%s><i></i><span>%s</span></li>' % (' class="on"' if j < at else ' class="at" aria-current="step"' if j == at else '', one)
                    for j, one in enumerate(LANE_STAGES))
    return (f'<article class="mc-lane c-{"amber" if m["round"] else "cyan"} held" data-lane="{m["at"]}" data-issue="{m["issue"]}" '
            f'data-progress="{m["progress"]}"' + (f' data-state="{m["state"]}"' if live else '') + f'>{m["ring"]}<div class="mc-lane-main"><h3>{m["link"]}{title}</h3>'
            f'<p class="mc-lane-line"><span>{m["slug"]} · {LANE_STAGES[at]}</span>' + (f'<em class="mc-tag">Fix round {m["round"]}</em>' if m['round'] else '')
            + (m['badge'] or '') + f'</p>{held}</div><div class="mc-lane-side">' + (f'<p>{" · ".join(figures)}</p>' if figures else '')
            + f'</div><ol class="mc-stages">{steps}</ol></article>')


def take_lanes(name, markup, native, live=True):
    """The accepted Lanes panel, exactly. Returns the page to compare, with the
    panel that native must have in place of the release's, and that panel."""
    found = LANES_PART.findall(markup)
    assert len(found) == ('id="part-lanes"' in markup) and markup.count('data-part="lanes"') == len(found), (name, 'Lanes panels')
    if native or not found:
        return markup, found[0][1] if found else ''
    whole = LANES_RELEASE.fullmatch(found[0][1])
    assert whole, (name, 'the release draws its Lanes panel another way')
    held, slots, notes, cards, drawn, more = whole.groups()
    held, slots = int(held), int(slots)
    lanes = list(LANE_RELEASE.finditer(cards))
    assert ''.join(m[0] for m in lanes) == cards and len(lanes) == held, (name, 'a lane card')
    free = max(0, slots - held)
    assert drawn.count('<article ') + int(more or 0) == free, (name, 'free slots')
    # No run in this fixture goes without a lane, so live is what is held.
    panel = (f'<div class="mc-head"><h2>Lanes</h2><span class="mc-note">' + (f'{held} live · ' if live else '')
             + f'{held} of {slots} lanes held · {free} free</span></div>' + (f'<div class="mc-lane-notes">{notes}</div>' if notes else '')
             + '<div class="mc-lanes">' + ''.join(lane_card(m, live) for m in lanes)
             + (f'<p class="mc-lane-free" data-lane="free"><b>{free} lane{"s" * (free != 1)} free</b> <span>Waiting for the next issue.</span></p>' if free else '')
             + '</div>' + (f'<p class="mc-foot">{_FOOT}</p>' if any(m['value'] != '0' for m in lanes) else ''))
    return LANES_PART.sub(lambda m: m[1] + panel + m[3], markup), panel


def take_sheet(css, native):
    assert css.count(LANES_CSS) == int(native) and len(LANES_CSS) > 1000, 'the style of the Lanes panel'
    return css.replace(LANES_CSS, '')


def take_history(name, markup, native):
    """The accepted way to the finished runs, exactly, on the pages that have it."""
    href = HISTORY_PAGES.get(name) if native else None
    if href:
        for text, left in [(HISTORY_TAB % href, ''), (HISTORY_SIDE, HISTORY_SIDE.partition('>')[2]), (HISTORY_BOX % href, '')]:
            assert markup.count(text) == 1, (name, text[:60], markup.count(text))
            markup = markup.replace(text, left)
    assert '/history' not in markup and 'Run history' not in markup and 'Finished runs' not in markup, (name, 'the history is named elsewhere')
    return markup


def take_pipeline(name, markup, native):
    """The accepted Live pipeline difference, exactly: on the pages that draw a
    flow left at the defaults, each stage those defaults turn off is one empty
    node in the release and none in native. Returns the page to compare."""
    parts = PIPELINE_PART.findall(markup)
    assert len(parts) == markup.count('data-part="pipeline"') <= 1, (name, 'Live pipeline panels')
    if not parts:
        return markup
    part = parts[0]
    off = PIPELINE_OFF if name in PIPELINE_PAGES else ()
    if native:
        drawn = [s for s in PIPELINE_OFF if re.search(r'<div class="mc-node [^"]*" data-stage="%s">' % s, part)]
        assert not set(drawn) & set(off), (name, 'native draws an agent that is off', drawn)
        return markup
    taken = part
    for stage in off:
        taken, n = re.subn(PIPELINE_EMPTY % stage, '', taken)
        assert n == 1, (name, stage, 'the release no longer draws this stage as one empty node')
    return markup.replace(part, taken)


def take_port(name, markup, native):
    """The other accepted difference, exactly: one row of the global form."""
    ours, theirs = (PORT_NATIVE, PORT_RELEASE) if native else (PORT_RELEASE, PORT_NATIVE)
    expected = int(name == 'global')
    assert markup.count(ours) == expected and theirs not in markup, (name, 'the row of dashboard.port')
    assert markup.count('data-key="dashboard.port"') == expected and not re.search(r'\b7410\b', markup.replace(PORT_NATIVE, '')), (name, 'port')
    return markup.replace(PORT_NATIVE, PORT_RELEASE)


def verify_links(result, opener, origin, native):
    """Open every link a served page has into this server. A native link must
    open a page, whatever its spelling. compare() then holds the page and the
    place in it (a tile links #needs even when nothing needs you) to the release."""
    opened = {}
    for name in PAGES:
        found = result[name].destinations = []
        for href in sorted(result[name].links):
            path, _, fragment = href.partition('#')
            if path not in opened:
                try:
                    with opener.open(origin + path, timeout=20) as reply:
                        opened[path] = reply.status, Surface(reply.read().decode(), 'unused')
                except urllib.error.HTTPError as error:
                    with error:
                        opened[path] = error.code, None
            status, target = opened[path]
            if native:
                assert status == 200, (name, href, status, 'broken link')
            there = status == 200 and (not fragment or fragment in target.ids)
            found.append((href, status, target.title if target else '', there))


def press(opener, origin, page, action, holds):
    """Send a form of a served page the way a browser does: the fields it was
    served with, and the Origin header that the page's own Referrer-Policy
    leaves. Under no-referrer that is "null" (Fetch, "append a request Origin
    header"), which both servers refuse; a script's fetch() keeps the origin.
    Follows the redirect. Returns the status, the last address and the text."""
    with opener.open(origin + page, timeout=20) as reply:
        text, policy = reply.read().decode(), reply.headers.get('Referrer-Policy', '')
        allowed = reply.headers.get('Content-Security-Policy', '')
    assert 'form-action' not in allowed or "form-action 'self'" in allowed, (page, 'the browser would not send the form')
    forms = [body for to, body in re.findall(r'(?s)<form method="post" action="([^"]*)">(.*?)</form>', text)
             if to == action and holds in body]
    assert len(forms) == 1, (page, action, holds, len(forms))
    fields = [(name, html.unescape(value)) for name, value in
              re.findall(r'<input type="hidden" name="([^"]*)" value="([^"]*)">', forms[0])]
    request = urllib.request.Request(origin + action, data=urllib.parse.urlencode(fields).encode(), headers={
        'Origin': 'null' if policy == 'no-referrer' else origin, 'Content-Type': 'application/x-www-form-urlencoded',
        'Sec-Fetch-Site': 'same-origin', 'Sec-Fetch-Mode': 'navigate'})
    try:
        reply = opener.open(request, timeout=20)
    except urllib.error.HTTPError as error:
        reply = error
    with reply:
        assert (reply.headers.get('Content-Type') or '').startswith('text/'), (page, action, 'an answer nobody can read')
        return reply.status, urllib.parse.urlsplit(reply.url).path, reply.read().decode().replace('talos.sh ', 'talos ')


def verify_routes(box, url, opener, native, exercise_writes):
    origin = urllib.parse.urljoin(url, '/').rstrip('/')
    answers = []

    def answered(route, status, body):
        """Keep a JSON answer for compare(), as the page's script reads it."""
        answer = json.loads(body)
        kept = json.loads(json.dumps(answer).replace(str(box), '$BOX'))
        if route in ('/json/check', '/json/move'):
            # Whole files, so the release's hold the fixture's URL password.
            # Compared as there or not, which is what the script asks first.
            for one in kept['files']:
                one['text'] = one['text'] is not None
        answers.append((route, status, json.dumps(kept, sort_keys=True)))
        assert not any(value in answers[-1][2] for value in SECRETS), (route, 'secret in the answer')
        return answer

    def request(path, status=200, body=None, headers=None):
        req = urllib.request.Request(origin + path, data=body, headers=headers or {})
        try:
            reply = opener.open(req, timeout=15)
        except urllib.error.HTTPError as error:
            reply = error
        with reply:
            assert status is None or reply.status == status, (path, reply.status, status)
            answer = reply.read()
        if native:
            assert not any(value.encode() in answer for value in SECRETS), (path, 'secret in the answer')
        return answer

    for path in ['/', '/map/acme-widget.html']:
        escaped = urllib.parse.quote(path, safe='')
        assert json.loads(request('/changed?page=' + escaped))['stamp']
    request('/changed?page=%2Fglobal', 404)
    for href in sorted(set(HISTORY_PAGES.values())):
        request(href, 200 if native else 404 if '?' not in href else None)
    request('/map/unlisted.html', 404)
    request('/project/acme/missing', 404)
    rows = answered('/picker fleet', 200, request('/picker?q=wid&fleet=1'))['projects']
    assert [row['url'] for row in rows] == ['/map/acme-widget.html']
    rows = answered('/picker', 200, request('/picker?q=wid'))['projects']
    assert [row['url'] for row in rows] == ['/project/acme/widget']
    path = box / 'widget/talos.pipeline.json'
    before = path.read_bytes()
    body = json.dumps({'project': 'acme/widget', 'files': [
        {'file': 'project', 'path': str(path), 'sha256': hashlib.sha256(before).hexdigest(),
         'changes': [{'op': 'set', 'key': 'agents.effort', 'value': 'high'}]}]}).encode()
    headers = {'Origin': origin, 'Content-Type': 'application/json'}
    if native:
        request('/save', 403, body, headers)
        headers['X-CSRF-Token'] = json.loads(request('/api/session'))['csrf']
    request('/save', 403, body, {**headers, 'Origin': 'https://example.invalid'})
    refusal = answered('/save', 409, request('/save', 409, body, headers))
    assert refusal['reason'] == 'run-going', refusal['reason']
    assert path.read_bytes() == before
    form = {**headers, 'Content-Type': 'application/x-www-form-urlencoded'}
    request('/profile', 409, b'project=acme%2Fwidget&profile=claude', form)

    def pressed(page, action, holds, status, lands):
        """The same press on both servers: status, where it lands, and a refusal's words."""
        got, path, text = press(opener, origin, page, action, holds)
        assert (got, path) == (status, lands), (page, action, got, path)
        answers.append(('press ' + action + ' on ' + page, got, path + (' ' + text if got != 200 else '')))

    for page in ['/map/acme-widget.html', '/project/acme/widget']:
        pressed(page, '/profile', 'data-switch-profile="claude"', 409, '/profile')
    if not exercise_writes:
        return answers

    # End only the fixture's synthetic lanes. Leave the stale lane in place.
    for n in [1, 3]:
        (box / f'widget/.git/talos/lanes/{n}.json').unlink()

    def post(route, data, status=200):
        return answered(route, status, request(route, status, json.dumps(data).encode(), headers))

    def draft(file, target, *changes):
        return dict(file=file, path=str(target), sha256=hashlib.sha256(target.read_bytes()).hexdigest(),
                    changes=list(changes))

    tool = box / 'talos-home'
    global_path = tool / 'talos.pipeline.json'
    initial = global_path.read_bytes()
    slug = 'acme/idle'
    idle = box / 'idle/talos.pipeline.json'
    put(idle, '{"agents":{"model":"before"}}\n')
    initial_idle = idle.read_bytes()
    invalid = dict(project=slug, files=[draft('project', idle, dict(op='replace', text='{oops'))])
    result = post('/json/check', invalid)
    assert result['problems'] and idle.read_bytes() == initial_idle
    unmade = dict(project=slug, files=[draft('project', idle, dict(op='rename', key='agents.absent', to='agents.model'))])
    result = post('/json/check', unmade)
    assert result['files'][0]['text'] is None and idle.read_bytes() == initial_idle
    move = dict(project=slug, key='agents.profile', files=[draft('global', global_path)])
    moved = post('/json/move', move)
    assert moved['ok'] and {x['file'] for x in moved['files']} == {'project', 'global'}
    assert idle.read_bytes() == initial_idle and global_path.read_bytes() == initial
    change = dict(project=slug, files=[draft('project', idle, dict(op='set', key='agents.model', value='after'))])
    assert post('/save', change)['ok'] and json.loads(idle.read_text())['agents']['model'] == 'after'
    saved = idle.read_bytes()
    assert post('/save', change, 409)['reason'] == 'changed-on-disk'
    assert idle.read_bytes() == saved
    raw = dict(project=slug, files=[draft('project', idle, dict(op='replace', text='{"agents":{"model":"raw"}}'))])
    assert post('/save', raw)['ok'] and json.loads(idle.read_text())['agents']['model'] == 'raw'
    request('/profile', 200, b'project=acme%2Fidle&profile=local', form)
    changed = json.loads(global_path.read_bytes())
    assert changed['projects'][slug]['agents']['profile'] == 'local'
    assert changed['agents'] == json.loads(initial)['agents']
    # The header's own forms, from both kinds of page, and back to "local".
    for page, name in [('/map/acme-idle.html', 'claude'), ('/project/' + slug, 'local')]:
        pressed(page, '/profile', f'data-switch-profile="{name}"', 200, '/project/' + slug)
        assert json.loads(global_path.read_bytes())['projects'][slug]['agents']['profile'] == name, (page, name)
    linked = tool / 'alternate.pipeline.json'
    put(linked, '{"agents":{"model":"linked-model"}}\n')
    assert post('/link', dict(slug=slug, file=str(linked)))['url'] == '/project/' + slug
    assert b'linked-model' in request('/project/' + slug)
    registry = tool / 'maps/index.json'
    assert post('/forget', dict(slug='acme/old'))['ok']
    assert 'acme/old' not in json.loads(registry.read_bytes()) and (box / 'old/.git').is_dir()
    # What the page shows beside a path that is no project, word for word, and
    # the whole answer around it.
    known = registry.read_bytes()
    put(box / 'plain/file', 'x\n')
    (box / 'empty/.git').mkdir(parents=True)
    for path_, status, reason, message in [
            (str(box / 'nowhere'), 422, 'invalid', 'no such folder'),
            (str(box / 'plain'), 422, 'invalid', 'the folder holds no .git'),
            ('old', 422, 'invalid', 'not an absolute path'),
            ('../old', 422, 'invalid', 'not an absolute path'),
            ('', 422, 'invalid', 'give a folder path'),
            (str(box / 'plain/file'), 422, 'invalid', 'not a directory'),
            (str(box / 'empty'), 422, 'invalid', 'git does not read the folder as a checkout'),
            (None, 400, 'bad-request', 'the request needs path')]:
        refused = post('/add', dict(path=path_), status)
        assert refused == dict(ok=False, reason=reason, errors=[dict(key=None, message=message)], warnings=[]), (path_, refused)
        assert registry.read_bytes() == known, (path_, 'a refusal changed the list')
    # Off the list already, a project whose folder is gone, and a list that
    # cannot be read: what the page and the two buttons say.
    assert post('/forget', dict(slug='acme/old'), 422)['errors'][0]['message'] == 'that project is not in the list, reload'
    assert registry.read_bytes() == known
    put(registry, json.dumps(dict(json.loads(known), **{'acme/gone': dict(root=str(box / 'nowhere'), file='acme-gone.html')})))
    card = re.search(r'(?s)<article class="mc-project[^>]*data-project="acme/gone".*?</article>', request('/').decode())[0]
    answers.append(('card of a missing project', 200, card))
    assert post('/forget', dict(slug='acme/gone'))['ok'] and json.loads(registry.read_bytes()) == json.loads(known)
    for text, problem in [('{oops', 'unreadable (JSONDecodeError)'), ('', 'unreadable (JSONDecodeError)'), ('[]', 'not a JSON object')]:
        put(registry, text)
        problem = f'{registry}: {problem}'
        markup, lanes = take_lanes('fleet, list', take_history('fleet, list', request('/').decode(), native), native)
        page = Surface(markup, box)
        assert f'<p class="banner">{problem}</p>' in request('/').decode(), (text, 'the page does not name the problem')
        answers.append(('fleet, list ' + text, 200, json.dumps([page.words, page.facts, page.parts, page.pieces, lanes])))
        for route, data in [('/forget', dict(slug='acme/widget')), ('/add', dict(path=str(box / 'old')))]:
            assert post(route, data, 422)['errors'][0]['message'] == problem + ', fix it first', (route, text)
        assert registry.read_text() == text, 'a refusal changed the list'
    registry.write_bytes(known)
    added = post('/add', dict(path=str(box / 'old')))
    assert added['slug'] == 'acme/old' and 'acme/old' in json.loads(registry.read_bytes())

    # An edit elsewhere in a file keeps the URL password it holds, whether the
    # editor showed the value (the release) or only a mask (native).
    def typed(query):
        page = request('/json?' + query).decode()
        return html.unescape(re.search(r'<textarea id="raw-text"[^>]*>\n(.*?)</textarea>', page, re.S)[1])

    # The fixture's observer without a collect command makes every save of the
    # project file invalid. Refused first, then repaired on disk for the edits.
    held = path.read_text()
    edit = draft('project', path, dict(op='set', key='run.max_lanes', value=2))
    assert post('/save', dict(project='acme/widget', files=[edit]), 422)['reason'] == 'invalid'
    assert path.read_text() == held and held.count('"name": "broken", ') == 1
    put(path, held.replace('"name": "broken", ', '"name": "broken", "collect": "true", '))
    for name, query, slug_or_none, target, old, new, key in [
            ('raw', 'project=acme%2Fwidget', 'acme/widget', path, '"max_lanes": 3', '"max_lanes": 2', 'run.max_lanes'),
            ('raw-global', 'file=global', None, global_path, '"model": "sonnet"', '"model": "opus"', 'agents.profiles.claude.model')]:
        secret, held = RAW_VALUES[name], target.read_text()
        text = typed(query)
        assert held.count(secret) == 1 and text == (held.replace(secret, MASK) if native else held), name
        assert text.count(old) == 1, name
        scope = dict(project=slug_or_none) if slug_or_none else {}
        file = 'project' if slug_or_none else 'global'
        edit = draft(file, target, dict(op='replace', text=text.replace(old, new)))
        assert post('/save', dict(scope, files=[edit]))['ok']
        assert target.read_text() == held.replace(old, new), (name, 'raw edit changed another value')
        value = json.loads('{' + old + '}').popitem()[1]
        assert post('/save', dict(scope, files=[draft(file, target, dict(op='set', key=key, value=value))]))['ok']
        assert json.loads(target.read_text()) == json.loads(held), (name, 'form edit changed another value')
    assert b'Dashboard turned off.' in request('/shutdown', 200, b'', form)
    print(box.name, len(answers), 'answers: draft checks, move, form/raw saves, stale rejection, profile, the header\'s forms as a browser sends them, link, forget/add, '
          '8 refusals of add, a missing project, 3 broken lists, '
          'URL password kept through raw and form edits, shutdown passed')
    return answers


def capture(box, url, exercise_writes):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    with opener.open(url, timeout=20) as response:
        response.read()
    result = {}
    for name, path in {**PAGES, 'css': '/style.css', 'favicon': '/favicon.svg'}.items():
        with opener.open(urllib.parse.urljoin(url, path), timeout=20) as response:
            assert response.status == 200, (name, response.status)
            text = response.read().decode()
        if name not in PAGES:
            result[name] = take_sheet(text, box.name == 'native') if name == 'css' else text
            continue
        text = take_pipeline(name, take_history(name, text, box.name == 'native'), box.name == 'native')
        text, result['lanes panel of ' + name] = take_lanes(name, text, box.name == 'native')
        if name in RAW_VALUES:
            secret, mask = html.escape(RAW_VALUES[name]), html.escape(MASK)
            if box.name == 'native':
                assert text.count(mask) == 1, (name, 'the URL password is not masked')
            else:
                # Only this value, once, on this page. Everything else on it is
                # checked and compared as it came.
                assert text.count(secret) == 1 and mask not in text, name
                text = text.replace(secret, mask)
        assert all(value not in text for value in SECRETS), name
        result[name] = Surface(take_port(name, text, box.name == 'native'), box, path)
    for file in ['fleet', 'acme-widget']:
        markup = (box / f'talos-home/maps/{file}.html').read_text()
        assert '<script' not in markup and 'Content-Security-Policy' in markup and 'http-equiv="refresh"' in markup
        assert 'data-csrf' not in markup and 'data-stream' not in markup
        if file == 'fleet':
            assert '<form' not in markup
        assert all(value not in markup for value in SECRETS), file
        markup = take_pipeline(file, take_history('saved-' + file, markup, box.name == 'native'), box.name == 'native')
        markup, result['lanes panel of saved-' + file] = take_lanes(file, markup, box.name == 'native', live=False)
        result['saved-' + file] = Surface(take_path(box, file, markup, box.name == 'native', True), box)
    if box.name == 'native':
        for page in (box / 'talos-home/maps').glob('*.html'):
            assert str(box) not in page.read_text(), (page.name, 'saved page shows where the checkout is')
    verify_links(result, opener, urllib.parse.urljoin(url, '/').rstrip('/'), box.name == 'native')
    result['answers'] = verify_routes(box, url, opener, box.name == 'native', exercise_writes)
    return result


def access(root):
    """A throwaway Cloudflare Access key and one signed request for the remote
    listeners. The key set is a private file, so nothing asks the network."""
    def part(data):
        return base64.urlsafe_b64encode(data).rstrip(b'=').decode()

    def openssl(*args, data=None):
        return subprocess.run(['openssl', *args], input=data, check=True, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, timeout=20).stdout

    key, certs = root / 'access.pem', root / 'certs.json'
    openssl('genrsa', '-out', str(key), '2048')
    modulus = bytes.fromhex(openssl('rsa', '-in', str(key), '-noout', '-modulus').decode().strip().split('=')[1])
    put(certs, json.dumps(dict(keys=[dict(kid='fixture', kty='RSA', alg='RS256', n=part(modulus), e='AQAB')])))
    claims = dict(iss='https://fixture.cloudflareaccess.com', aud='fixture', email='owner@example.invalid',
                  exp=int(time.time()) + 600)
    signed = '.'.join(part(json.dumps(x).encode()) for x in (dict(alg='RS256', kid='fixture'), claims))
    token = signed + '.' + part(openssl('dgst', '-sha256', '-sign', str(key), data=signed.encode()))
    return dict(team='fixture', aud='fixture', emails=['owner@example.invalid'], certs_url=certs.as_uri()), token


def capture_remote(box, binary, oracle, settings, token):
    with socket.socket() as probe:
        probe.bind(('127.0.0.1', 0))
        port = probe.getsockname()[1]
    result = {}
    with serve(box, binary, oracle, dict(settings, port=port)) as url:
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

        def ask(path, status=200, signed=True, body=None):
            headers = {'Cf-Access-Jwt-Assertion': token} if signed else {}
            request = urllib.request.Request(f'http://127.0.0.1:{port}{path}', data=body, headers=headers)
            try:
                reply = opener.open(request, timeout=20)
            except urllib.error.HTTPError as error:
                reply = error
            with reply:
                text = reply.read().decode()
                assert reply.status == status, ('remote', path, reply.status, status)
            assert not any(value in text for value in SECRETS), ('remote', path, 'secret')
            return text

        for path in [*REMOTE.values(), '/ui.js']:
            ask(path, 403, signed=False)
        for path in ['/global', '/project/acme/widget', '/json', '/map/unlisted.html', '/history', '/history.js', '/api/history', '/api/history/log']:
            ask(path, 404)
        ask('/json?file=global', 403 if binary else 404)  # native refuses the query first
        for path in ['/save', '/shutdown', '/profile']:
            ask(path, 404, body=b'{}')
        for name, path in REMOTE.items():
            markup = take_history('remote ' + name, take_path(box, name, ask(path), bool(binary), False), bool(binary))
            markup = take_pipeline(name, markup, bool(binary))
            markup, result['lanes panel of ' + name] = take_lanes(name, markup, bool(binary))
            assert not re.search(r'<form\b[^>]*\bmethod="post"', markup, re.I), ('remote', name, 'a form that writes')
            result[name] = page = Surface(markup, box, path)
            if binary:
                assert 'Runs start in a terminal' not in markup, ('remote', name, 'run command')
                for link in page.links:
                    ask(link.partition('#')[0])
        result['assets'] = [take_sheet(ask('/style.css'), bool(binary)), ask('/ui.js')]
        # The editor beside it, turned off with its own button as a browser
        # presses it: the answer arrives, and then nothing listens any more.
        editor = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        editor.open(url, timeout=20).close()
        result['turned-off'] = press(editor, urllib.parse.urljoin(url, '/').rstrip('/'), '/', '/shutdown', '')
        assert result['turned-off'][:2] == (200, '/shutdown') and 'Dashboard turned off.' in result['turned-off'][2]
        until = time.monotonic() + 10
        for number in (urllib.parse.urlsplit(url).port, port):
            while True:
                with socket.socket() as probe:
                    if probe.connect_ex(('127.0.0.1', number)):
                        break
                assert time.monotonic() < until, 'a listener outlives Turn off'
                time.sleep(0.05)
    return result


def compare_remote(original, candidate):
    failures = int(original['assets'] != candidate['assets'])
    if original['turned-off'] != candidate['turned-off']:
        failures += 1
        print('Turn off answers differ', str(original['turned-off'])[:300], str(candidate['turned-off'])[:300])
    for name in REMOTE:
        if original['lanes panel of ' + name] != candidate['lanes panel of ' + name]:
            failures += 1
            print('remote', name, 'Lanes panel differs from what the release\'s facts make it')
        for field in ['parts', 'pieces', 'facts', 'controls', 'words']:
            left, right = getattr(original[name], field), getattr(candidate[name], field)
            edits = [op for op in difflib.SequenceMatcher(None, left, right, autojunk=False).get_opcodes() if op[0] != 'equal']
            added = [right[k:l] for _, _, _, k, l in edits if l > k]
            if field == 'controls':  # tag, id and link
                hidden = [', '.join(' '.join(filter(None, (x[0], x[1], x[5]))) for x in left[i:j]) for _, i, j, _, _ in edits]
            else:
                hidden = [' '.join(map(str, left[i:j])) for _, i, j, _, _ in edits]
            if added or hidden != REMOTE_HIDES[name].get(field, []):
                failures += 1
                print('remote', name, field, 'differs: added', str(added)[:300], 'left out', str(hidden)[:600])
        if name in PIPELINE_PAGES:
            print(f'accepted difference, asked for: remote {name}: the Live pipeline leaves out {", ".join(PIPELINE_OFF)}, '
                  'off by the defaults; the release draws each as one empty node')
        paths = ', '.join(CHECKOUTS[name])
        print(f'accepted privacy difference: remote {name}: the release shows the checkout path of {paths}, native shows none')
        print(f'  existing remote hardening, checked item by item: native also leaves out {REMOTE_HIDES[name]["words"]}')
    print(f'{len(REMOTE)} remote pages, {failures} mismatched groups', flush=True)
    return failures


def compare(original, candidate):
    failures = 0
    for name, expected in original.items():
        actual = candidate[name]
        if name == 'answers':
            assert len(expected) == len(actual)
            for left, right in zip(expected, actual):
                if left != right:
                    print('answer differs', str(left)[:300], str(right)[:300])
                    failures += 1
            continue
        if isinstance(expected, str):
            if expected != actual:
                print(name, 'asset differs', len(expected), len(actual))
                failures += 1
            continue
        for field in ['parts', 'pieces', 'facts', 'controls', 'words']:
            left, right = getattr(expected, field), getattr(actual, field)
            if left == right:
                continue
            failures += 1
            delta = difflib.SequenceMatcher(None, left, right, autojunk=False)
            edits = [(left[i:j][:3], right[k:l][:3]) for op, i, j, k, l in delta.get_opcodes() if op != 'equal']
            print(name, field, len(left), len(right), len(edits), 'differences', str(edits[:3])[:420])
        if name in PAGES:
            # A link the release leaves broken may work here, never the reverse.
            for left, right in zip(expected.destinations, actual.destinations):
                if left != right and left[1] == 200:
                    print(name, 'link opens another page', left, right)
                    failures += 1
                elif left != right:
                    print(name, left[0], 'is a broken link in the release and works here')
    for name in ['fleet', 'acme-widget']:
        for root in CHECKOUTS[name]:
            print(f'accepted privacy difference: saved-{name}: the release prints "cd <sandbox>/{root} && ... run" once, '
                  'native prints "talos run" in the project\'s folder and no path')
    print('accepted difference, asked for: global: without dashboard.port the release says "unset", native says "7410", its port; '
          'the rest of that row is the same')
    print('accepted difference, asked for: the Lanes panel, held whole to the text that the release\'s own panel makes of it, and lanes.css with below.css')
    print('accepted difference, asked for: the Run history tab and the Finished runs box on Fleet and on both Dashboard pages, each held whole; '
          'no other, saved or remote page names the history')
    print(f'accepted difference, asked for: the Live pipeline on fleet, idle and saved-fleet leaves out {", ".join(PIPELINE_OFF)}, '
          'which the defaults turn off; the release draws each as one empty node, and every other node is compared')
    print(f'{len(PAGES)} live pages, 2 saved pages, 2 assets, '
          f'{len(original["answers"])} answers, {failures} mismatched groups', flush=True)
    return failures


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('binary', type=Path)
    parser.add_argument('--inspect', type=Path, help='Stay up for private Chromium QA; create a private directory for bookmarks')
    args = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='talos-ui-diff-') as scratch:
        root = Path(scratch).resolve()
        binary = args.binary.resolve(strict=True)
        oracle = release(root)
        settings, token = access(root)
        problems = compare_remote(capture_remote(root / 'stable-remote', None, oracle, settings, token),
                                  capture_remote(root / 'native-remote', binary, oracle, settings, token))
        with serve(root / 'stable', None, oracle) as old, serve(root / 'native', binary, oracle) as new:
            problems += compare(capture(root / 'stable', old, not args.inspect),
                                capture(root / 'native', new, not args.inspect))
            for box in ('stable', 'native', 'stable-remote', 'native-remote'):
                assert not (root / box / 'claude-ran').exists(), box + ' ran the claude stand-in'
            if args.inspect:
                args.inspect.mkdir(mode=0o700)
                put(args.inspect / 'bookmarks', json.dumps(dict(stable=old, native=new, root=str(root))))
                print('Private fixtures ready', flush=True)
                signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
                try:
                    signal.pause()
                finally:
                    (args.inspect / 'bookmarks').unlink()
                    args.inspect.rmdir()
            return int(bool(problems))


if __name__ == '__main__':
    sys.exit(main())
