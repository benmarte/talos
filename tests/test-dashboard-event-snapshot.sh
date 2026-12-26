#!/usr/bin/env bash
# A dashboard and its map must describe the same log, even if it changes mid-draw.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
export TALOS_HOME="$HOME/.talos" TALOS_NOW=1797854400
if python3 -I -B - "$TALOS_ROOT/scripts" <<'PY'
import json, os, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import talos_events, talos_judge, talos_mission_control as mc, talos_settings_save, talos_ui_live

root, home = Path.cwd(), Path(os.environ['TALOS_HOME'])
state, slug = root / '.git/talos', 'acme/widget'
state.mkdir(exist_ok=True)
log, snap = state / 'events.jsonl', state / 'state.json'
entries = {slug: {'root': str(root)}}
(home / 'maps').mkdir(parents=True)
(home / 'maps/index.json').write_text(json.dumps(entries))
snap.write_text('{}')
first = '{"ts":"2026-12-21T01:00:00Z","event":"usage","role":"qa","tokens":11}\n'
later = '{"ts":"2026-12-21T02:00:00Z","event":"merged","issue":17,"summary":"new merge"}\n'
log.write_text(first)
page = talos_settings_save.load_map()
reads, parsed, asks = [], [], []
append_once = True
def audit(action, args):
    global append_once
    if action == 'open' and args[1] == 'r' and args[0] in (str(log), str(snap)):
        reads.append(args[0])
        if args[0] == str(snap) and append_once:
            append_once = False
            with log.open('a') as out:
                out.write(later)
def profile(frame, event, arg):
    if event == 'call' and frame.f_code == talos_events.parse_line.__code__:
        parsed.append(1)
def ask(argv, cwd, env):
    asks.append(argv)
    return 0, 'vcs.repo\tacme/widget\trepo\n', ''
sys.addaudithook(audit)
sys.setprofile(profile)
def draw(label, opens, rows):
    reads.clear(); parsed.clear(); asks.clear()
    html, projects = page.served_page(slug, str(root), str(home), {}, ask, 'sample')
    counts = reads.count(str(log)), reads.count(str(snap)), len(parsed), len(asks)
    print(label, 'log opens, state opens, lines parsed, config calls:', counts)
    assert counts == (opens, 1, rows, 1)
    assert 'data-role="qa" data-tokens="11"' in html
    return html, projects[0].judge.merged
html, merged = draw('cold', 1, 1)
assert 'new merge' not in html and not merged
html, merged = draw('append', 1, 1)
assert 'new merge' in html and merged == {17}
assert draw('warm', 0, 0) == (html, merged)
reads.clear()
talos_ui_live.stamp(str(home), entries, [(slug, str(root), {})], {}, sys.argv[1])
print('poll log opens:', reads.count(str(log)))
assert str(log) not in reads
sys.setprofile(None)

# Rotation, same-inode truncation/regrowth with an unchanged last record,
# partial UTF-8, and malformed fields must agree with a clean read.
def records():
    return [e.get('tokens') for e in talos_judge.read_events(log)]
replacement = log.with_suffix('.new')
replacement.write_text(first.replace('11', '22') + later)
replacement.replace(log)
assert records() == [22, None]
log.write_text(first + later + first)
assert records() == [11, None, 11]
log.write_bytes(b'{"tokens":3,"role":"\xc3')
assert not records()
with log.open('ab') as out:
    out.write(b'\xa9"}\nnot json\n{"tokens":[],"role":"qa"}\n{"tokens":5}')
assert records() == [3, None, 5]
assert talos_judge.read_events(log)[0]['role'] == '\xe9'
with log.open('ab') as out:
    out.write(b'junk\n')
assert records() == [3, None]
log.unlink()
assert not records()
PY
then
  pass "dashboard snapshots stay consistent and notice appends, rotation and truncation"
else
  fail "dashboard snapshots stay consistent and notice appends, rotation and truncation"
fi
finish
