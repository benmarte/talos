#!/usr/bin/env bash
# Local only: disposable homes, checkout records, live processes waiting on
# pipes. No UI server, provider or runner needed.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
export TALOS_HOME="$HOME/dashboard" TALOS_NOW=1797854400
unset PIPELINE_CONFIG TALOS_PROFILE TALOS_RUN_PID
if python3 -I -B - "$TALOS_ROOT/scripts" <<'PY'
import contextlib, importlib.util, json, os, re, stat, subprocess, sys
from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
from pathlib import Path

scripts = Path(sys.argv[1])
sys.path.insert(0, str(scripts))
import talos_fleet as fleet, talos_mission_control as mc, talos_settings_save
spec = importlib.util.spec_from_file_location('settings', scripts / 'talos-settings.py')
settings = importlib.util.module_from_spec(spec)
spec.loader.exec_module(settings)
page = talos_settings_save.load_map()
now = mc.now_utc()
slug, other = 'acme/widget', 'other/project'
home, root = Path(os.environ['TALOS_HOME']), Path.cwd()
share = home.parent / 'lanes'
index = home / 'maps/index.json'
index.parent.mkdir(parents=True)
index.write_text(json.dumps({slug: {'root': str(root), 'file': 'widget.html'}}))
registered = index.read_bytes()
state = root / '.git/talos'
(state / 'lanes').mkdir(parents=True, exist_ok=True)
scope = settings.Scope([], None, {})

def lane(owner, name, issue, age=125):
    ts = (now - timedelta(seconds=age)).strftime('%Y-%m-%dT%H:%M:%SZ')
    return dict(pid=owner, worktree=str(root / name), issue=issue, pr=issue + 100,
                role='qa', ts=ts, stage_start=ts)

def ask(argv, cwd, env):
    assert Path(cwd) == root, 'must not resolve another checkout or profile'
    return 0, 'vcs.repo\tacme/widget\trepo\nagents.runner\tcustom\tuser\n', ''

def poll(path='/', remote=False):
    shared = {}
    stamp = settings.live_stamp(scope, path, remote, shared)
    return stamp, shared

def stage(record, repo, talos_home):
    # The dispatch render sees only its own git common directory. The fixture
    # remote deliberately has credentials, which must never reach shared data.
    checkout = Path(record['worktree'])
    lanes = checkout / '.git/talos/lanes'
    lanes.mkdir(parents=True)
    (lanes / 'one.json').write_text(json.dumps(record))
    subprocess.run([sys.executable, '-I', '-B', str(scripts / 'talos-map.py'), '--publish-lane',
                    '--home', str(talos_home), '--root', str(checkout), '--state', str(lanes.parent / 'state.json'),
                    '--scripts', str(scripts), '--provider', 'github'], check=True, cwd=checkout,
                   input=('https://name:secret@example.test/' + repo + '.git\n').encode(),
                   env=dict(os.environ, TALOS_HOME=str(talos_home), TALOS_RUN_PID=str(record['pid'])))

with contextlib.ExitStack() as stack:
    def owner():
        return stack.enter_context(subprocess.Popen([sys.executable, '-I', '-c', 'import sys; sys.stdin.read()'],
                                                    stdin=subprocess.PIPE))
    linked, clone, visitor = owner(), owner(), owner()
    a, b, c = lane(linked.pid, 'linked-1', 7), lane(clone.pid, 'copy <2>', 9), lane(visitor.pid, 'remote-3', 9)
    (state / 'lanes/linked.json').write_text(json.dumps(a))
    fleet.publish(slug, a)
    assert not share.exists() and not fleet.active(now)
    os.environ['TALOS_FLEET_DIR'] = str(share)
    before = poll()[0]
    with ThreadPoolExecutor(3) as pool:
        jobs = [pool.submit(fleet.publish, slug, dict(a, summary='never share', token='secret')),
                pool.submit(stage, b, slug, home), pool.submit(stage, c, other, home.parent / 'other-home')]
        for job in jobs:
            job.result()
    assert index.read_bytes() == registered and not (index.parent / 'widget.html').exists()
    assert stat.S_IMODE(share.stat().st_mode) == 0o700
    for item in share.iterdir():
        assert stat.S_IMODE(item.stat().st_mode) == 0o600
        assert 'secret' not in item.read_text() and 'never share' not in item.read_text()
    first, shared = poll()
    assert first != before and first == poll()[0] and set(shared) == {slug, other}
    assert set(poll('/map/widget.html')[1]) == {slug}
    assert poll(remote=True) == (before, {}) and not poll('/map/widget.html', True)[1]
    fleet.connection(clone.pid, 'qa', 9, 'profile:borrowed:codex')
    revised, shared = poll()
    assert revised != first
    deck = mc.Deck(str(home), now, ask=ask, shared=shared)
    assert len(deck.projects) == 1 and deck.projects[0].root == str(root)
    assert len(deck.lanes()) == 3 and sorted(p.slug for p, _ in deck.lanes()) == [slug, slug, other]
    cards = deck.lanes_html()
    assert cards.count('data-issue="7"') == 1 and cards.count('data-issue="9"') == 2
    for value in ('copy &lt;2&gt;', 'PR #109', 'profile borrowed', 'codex', '2m', other):
        assert value in cards, value
    assert 'copy <2>' not in cards and 'custom' not in cards
    assert 'data-repo="other/project"' in deck.pipeline_html()
    read_only = re.search(r'<article [^>]*data-project="other/project".*?</article>', deck.projects_html()).group()
    assert 'Running' in read_only and not any(s in read_only for s in ('href=', '<form', 'mc-menu'))
    html, projects = page.served_page(slug, str(root), str(home), {}, ask, revised, shared[slug])
    assert 'Run going · 2 lanes' in html and 'copy &lt;2&gt;' in html and other not in html
    assert set(projects[0].in_flight()) == {7, 9} and 'QA · running' in html and 'PR #109' in html
    # The shared metadata must not affect save guards or a remote/saved render.
    assert len(mc.records(str(root), {})['judge'].lanes) == 1
    isolated, _ = page.served_page(slug, str(root), str(home), {}, ask, 'private')
    assert 'borrowed' not in isolated and 'copy &lt;2&gt;' not in isolated
    assert index.read_bytes() == registered
    os.environ['TALOS_FLEET_DIR'] = str(home.parent / 'separate')
    assert not poll()[1]
    os.environ['TALOS_FLEET_DIR'] = str(share)
    fleet.connection(clone.pid, 'qa', 9, 'bare:claude')
    current = next(rec for rec in fleet.active(now)[slug] if rec['pid'] == clone.pid)
    assert current['runner'] == 'claude' and 'profile' not in current
    visitor.communicate()
    assert other not in fleet.active(now) and poll()[0] != revised
    assert not fleet.active(now + timedelta(hours=6))
    # Clearing an old owner cannot erase a replacement in the same checkout.
    successor = lane(os.getpid(), 'copy <2>', 11, 20)
    fleet.publish(slug, successor)
    assert {r['issue'] for r in fleet.active(now)[slug]} == {7, 11}
    with ThreadPoolExecutor(2) as pool:
        old = pool.submit(fleet.clear, clone.pid, b['worktree'])
        new = pool.submit(fleet.publish, slug, successor)
        old.result(); new.result()
    assert {r['issue'] for r in fleet.active(now)[slug]} == {7, 11}
    fleet.clear(linked.pid, a['worktree'])
    fleet.clear(os.getpid(), successor['worktree'])
    assert not fleet.active(now)

# Invalid or unsafe records and directories must not suppress a valid sibling,
# block on a FIFO, accept injected markup, follow links or change permissions.
rec = lane(os.getpid(), 'mine', 22)
fleet.publish(slug, rec)
path = share / ('lane-%d.json' % os.getpid())
valid = path.read_bytes()

# #1713: past six hours a live pid is not enough. The run-control lock must be
# held by a run that owns the pid and the issue and predates the record.
import talos_runs
late = now + timedelta(hours=7)
published = int(now.timestamp()) - 125
umask = os.umask(0o077)
talos_runs.root(True)
control = home / 'run-control' / ('a' * 32)
control.mkdir()
talos_runs.index(control)

def admit(**fields):
    (control / 'info').write_text(json.dumps(dict(dict(
        id=control.name, slug=slug, worktree=rec['worktree'], pid=os.getpid(), issue=22, owner='me',
        visible=True, detached=False, started=(published - 1) * 10**9), **fields)))

assert fleet.active(now) and not fleet.active(late), 'a live pid alone kept a stale lane'
admit()
assert not fleet.active(late), 'a run whose lock is free kept a stale lane'
life = talos_runs.locked(control / 'live')
assert [r['issue'] for r in fleet.active(late)[slug]] == [22]
for fields in ({'started': (published + 1) * 10**9}, {'pid': os.getpid() + 1}, {'issue': 23}, {'slug': other}, {'visible': False}):
    admit(**fields)
    assert not fleet.active(late), fields
    assert fleet.active(now), 'the fresh-record rule changed'
admit()

# The served page draws that lane with this checkout's own figures. #1725: a
# graceful stop leaves Stop now, an immediate one leaves nothing to press.
(state / 'lanes/mine.json').write_text(json.dumps(rec))
pinned, os.environ['TALOS_NOW'] = os.environ['TALOS_NOW'], str(int(late.timestamp()))
def buttons():
    shared, controls = {}, []
    settings.live_stamp(scope, '/', False, shared, controls)
    deck = mc.Deck(str(home), late, ask=ask, shared=shared)
    deck.controls = controls
    assert [(r['issue'], r['visiting']) for _, r in deck.lanes()] == [(22, False)]
    return re.findall('data-stop="([a-z]+)"', deck.lanes_html())
assert buttons() == ['graceful', 'now']
(control / 'stop').touch()
assert buttons() == ['now']
(control / 'now').touch()
assert buttons() == []
os.environ['TALOS_NOW'] = pinned
(control / 'result').write_text('stop-requested')
assert not fleet.active(late), 'a finished run kept a stale lane'
(control / 'result').unlink()
assert fleet.active(late)
os.close(life)
assert not fleet.active(late), 'a dead driver kept a stale lane'
os.umask(umask)

for fields in ({'issue': True}, {'pid': -1}, {'pr': '1'}, {'slug': 'https://user:pw@host/path'},
               {'worktree': '../outside'}, {'role': []}, {'profile': '<script>'}, {'runner': 'secret'},
               {'token': 'secret'}, {'ts': '9999-12-31T23:59:59Z', 'stage_start': '9999-12-31T23:59:59Z'}):
    path.write_text(json.dumps(dict(json.loads(valid), **fields)))
    assert not fleet.active(now), fields
for raw in (b'{', b'\xff', b'[' * 16000, b' ' * 17000 + valid):
    path.write_bytes(raw)
    assert not fleet.active(now)
path.write_bytes(valid)
path.chmod(0o644)
assert not fleet.active(now)
path.chmod(0o600)
original = home.parent / 'outside'
path.rename(original)
path.symlink_to(original)
assert not fleet.active(now)
path.unlink()
os.mkfifo(path, 0o600)
assert not fleet.active(now)
path.unlink()
original.rename(path)
(share / 'lane-2147483647.json').write_text('not json')
assert fleet.active(now)[slug][0]['issue'] == 22
share.chmod(0o755)
fleet.publish(other, rec)
assert not fleet.active(now) and path.read_bytes() == valid
share.chmod(0o700)
link = home.parent / 'shortcut'
link.symlink_to(share)
os.environ['TALOS_FLEET_DIR'] = str(link)
assert not fleet.active(now)
PY
then
  pass 'Fleet and project boards share only opted-in live lanes across homes and clones'
else
  fail 'Fleet and project boards share only opted-in live lanes across homes and clones'
fi
finish
