#!/usr/bin/env bash
# Local-only native chooser, suggestions and explicit checkout registration.
# No desktop is opened by these tests. Use a disposable home and loopback only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
BOX="$(cd "$SANDBOX" && pwd -P)" || exit 1
# The home where suggestions are found: make_sandbox's hermetic HOME,
# as a physical path so realpath() agrees with it on macOS ($TMPDIR is a symlink).
FH="$(cd "$HOME" && pwd -P)" || exit 1
GHOME="$BOX/talos-home"
mkdir -p "$GHOME/maps" || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

# home_repo <dir> <name>: a git checkout whose origin names it fixture/<name>.
home_repo() {
  mkdir -p "$1" || return 1
  git -C "$1" init -q || return 1
  git -C "$1" remote add origin "https://github.com/fixture/$2.git"
}

# The home's contents. code/ holds one checkout, one Talos folder, one plain
# folder, one hidden checkout and one file; a/b/c/d/deep is a checkout five
# levels down; registered is a checkout the registry already names; late is the
# one AC7 adds; escape is a symlink out of the home.
home_repo "$FH/code/app" app || exit 1
home_repo "$FH/code/.hidden" hidden || exit 1
home_repo "$FH/registered" registered || exit 1
home_repo "$FH/late" late || exit 1
mkdir -p "$FH/code/plain" "$FH/code/withtalos" "$FH/a/b/c/d/deep" "$BOX/outside-target" || exit 1
git -C "$FH/a/b/c/d/deep" init -q || exit 1
printf '%s\n' '{"base_branch": "main"}' > "$FH/code/withtalos/talos.pipeline.json"
printf 'not a folder\n' > "$FH/code/afile.txt"
ln -s "$BOX/outside-target" "$FH/escape" || exit 1

printf '%s\n' '{"agents": {"profile": "p1", "profiles": {"p1": {"runner": "claude"}}}}' > "$GHOME/talos.pipeline.json"

# The server runs in its own checkout, outside the home it browses and already
# registered, so starting it adds nothing and browses nothing of its own.
git init -q "$BOX/srv" && git -C "$BOX/srv" remote add origin https://github.com/fixture/srv.git || exit 1
python3 -I -c '
import json, sys
box, home, fh = sys.argv[1], sys.argv[2], sys.argv[3]
def entry(day, slug, root):
    return {"updated": "2026-12-0%dT10:00:00Z" % day, "provider": "github", "root": root,
            "line": "1 merged · 0 in flight · 0 stuck · 0 not started",
            "file": slug.replace("/", "-") + ".html"}
json.dump({"fixture/srv": entry(7, "fixture/srv", box + "/srv"),
           "fixture/registered": entry(6, "fixture/registered", fh + "/registered")},
          open(home + "/maps/index.json", "w"), indent=1)
' "$BOX" "$GHOME" "$FH" || exit 1
INDEX="$GHOME/maps/index.json"

# q.py <html-file> <query>: read the page's markup, never its layout.
cat > "$BOX/q.py" <<'PY'
import sys
from html.parser import HTMLParser

VOID = ("meta", "link", "br", "input", "hr", "img")

class Node:
    def __init__(self, tag, attrs, parent):
        self.tag, self.attrs, self.parent, self.kids = tag, attrs, parent, []
    def walk(self):
        yield self
        for k in self.kids:
            if isinstance(k, Node):
                yield from k.walk()
    def text(self):
        return " ".join("".join(k if isinstance(k, str) else " %s " % k.text() for k in self.kids).split())
    def find(self, tag=None, **attrs):
        want = {k.replace("_", "-"): v for k, v in attrs.items()}
        return [n for n in self.walk() if n is not self and (tag is None or n.tag == tag)
                and all(n.attrs.get(k) == v for k, v in want.items())]

class Tree(HTMLParser):
    def __init__(self):
        super().__init__()
        self.root = self.cur = Node("root", {}, None)
    def handle_starttag(self, tag, attrs):
        n = Node(tag, {k: v or "" for k, v in attrs}, self.cur)
        self.cur.kids.append(n)
        if tag not in VOID:
            self.cur = n
    def handle_endtag(self, tag):
        n = self.cur
        while n.parent and n.tag != tag:
            n = n.parent
        if n.parent:
            self.cur = n.parent
    def handle_data(self, data):
        self.cur.kids.append(data)

t = Tree()
with open(sys.argv[1], encoding="utf-8") as f:
    t.feed(f.read())
root, verb, args = t.root, sys.argv[2], sys.argv[3:]

def by_id(name):
    return [n for n in root.walk() if n.attrs.get("id") == name]

if verb == "suggest":          # "<path> <button>" per suggestion the card offers
    for ul in by_id("suggestions"):
        for li in ul.find("li"):
            buttons = li.find("button")
            print(li.attrs.get("data-path", "") + " " + (buttons[0].text() if buttons else ""))
elif verb == "addcontrols":    # what the add card holds: its buttons and inputs
    for form in by_id("add"):
        for n in form.walk():
            if n.tag == "button":
                print("button " + n.text())
            elif n.tag == "input":
                print("input " + n.attrs.get("name", n.attrs.get("type", "")))
elif verb == "cards":          # the slugs of the fleet cards, in order
    for n in root.walk():
        if n.tag == "button" and "data-forget" in n.attrs:
            print(n.attrs["data-forget"])
PY
q() { python3 -I "$BOX/q.py" "$@"; }
# registry <expression over r, the index>
registry() { python3 -I -c 'import json, sys; r = json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$INDEX" "$1" 2>&1; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
start() {
  SRV_OUT="$BOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$2" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$BOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 30 started
  URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
  _hostpart="${URL#*://}"
  BASE="http://${_hostpart%%/*}"
  PORT="${BASE##*:}"
  TOKEN="${URL##*\?t=}"
}
stop() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 60 --noproxy '*' "$@"; }
code() { req -o /dev/null -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE$1"; }
page() { : > "$2"; req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; }
RESP="$BOX/resp.json"
post() {
  : > "$RESP"
  printf '%s' "$2" | req -o "$RESP" -w '%{http_code}' -b "talos_settings=$TOKEN" \
    -H "Origin: http://127.0.0.1:$PORT" -H 'Content-Type: application/json' --data-binary @- "$BASE$1"
}
# add <path>: the body of an Add a project request.
add() { printf '{"path": "%s"}' "$1"; }

L="$BOX/fleet.html"
start main "$BOX/srv"

assert_eq "403" "$(req -o /dev/null -w '%{http_code}' -H "Origin: $BASE" -d '{}' "$BASE/choose-folder")" "no chooser without the cookie"
assert_eq "403" "$(req -o /dev/null -w '%{http_code}' -b "talos_settings=$TOKEN" -H 'Origin: https://other.invalid' -d '{}' "$BASE/choose-folder")" "no chooser for another origin"
assert_eq "404" "$(code /choose-folder)" "a link cannot open a dialog"
assert_eq "404" "$(code /folders)" "the dashboard no longer lists folder contents"
assert_eq "400" "$(post /choose-folder '{"path":"/tmp"}')" "a caller cannot supply a chooser path or command"

# Exercise native helper results without opening a real dialog in CI.
python3 -I - "$TALOS_ROOT/scripts" <<'PY'
import os, subprocess, sys
from unittest.mock import patch
sys.path.insert(0, sys.argv[1])
from talos_settings_projects import choose_folder
with patch.object(sys, 'platform', 'darwin'), patch('subprocess.run') as run:
    for output, expected in [('/A/François repo/\n', '/A/François repo'), ('/B/François repo/\n', '/B/François repo'), ('\n', None)]:
        run.return_value = subprocess.CompletedProcess([], 0, output.encode(), b'')
        assert choose_folder() == expected
    for output in (b'project\n', b'/first\n/second\n', b'/wrong\n\n'):
        run.return_value = subprocess.CompletedProcess([], 0, output, b'')
        try:
            choose_folder()
        except ValueError:
            continue
        raise AssertionError(output)
with patch.object(sys, 'platform', 'linux'), patch.dict(os.environ, {}, clear=True):
    try:
        choose_folder()
    except OSError:
        pass
    else:
        raise AssertionError('unavailable desktop looked like a selection')
# #1746: zenity exits 1 both when dismissed and when it could not open.
module = b'Gtk-Message: 10:00:00.000: Failed to load module "canberra-gtk-module"\n'
parent = b'(zenity:12): Gtk-WARNING **: 10:00:00.000: Theme parsing error: gtk.css:1:2\n'
with patch.object(sys, 'platform', 'linux'), patch.dict(os.environ, {'DISPLAY': ':0'}), \
        patch('os.access', return_value=True), patch('subprocess.run') as run:
    for stderr in (b'', module, parent, module + b'\n' + parent):
        run.return_value = subprocess.CompletedProcess([], 1, b'', stderr)
        assert choose_folder() is None, stderr
    run.return_value = subprocess.CompletedProcess([], 0, b'/A/repo\n', module)
    assert choose_folder() == '/A/repo', 'a warning hid the selection'
    for code, output, stderr in (
            (1, b'', b'(zenity:12): Gtk-WARNING **: 10:00:00.000: cannot open display: :9\n'),
            (1, b'', module + b'(zenity:12): Gtk-WARNING **: 10:00:00.000: Can\'t open portal file chooser: x\n'),
            (1, b'', module + b'Unable to init server: Could not connect\n'),
            (1, b'', b'\xff\n'), (1, b'/A/repo\n', b''), (255, b'', module), (-6, b'', b'')):
        run.return_value = subprocess.CompletedProcess([], code, output, stderr)
        try:
            choose_folder()
        except subprocess.CalledProcessError:
            continue
        raise AssertionError((code, stderr))
PY
assert_eq 0 "$?" "chooser preserves the exact path, cancel, malformed output and desktop-unavailable semantics"

# ── AC5: suggestions of checkouts under home ─────────────────────────────────
page / "$L"
assert_contains "$(q "$L" suggest)" "$FH/code/app" "AC5 the fleet view suggests the unregistered checkout under home"
assert_contains "$(q "$L" suggest)" "$FH/code/app Add" "AC5 each suggestion carries its own Add button"
assert_not_contains "$(q "$L" suggest)" "deep" "AC5 a checkout more than three levels down is not suggested"
assert_not_contains "$(q "$L" suggest)" "$FH/registered" "AC5 an already-registered checkout is not suggested"
assert_not_contains "$(q "$L" suggest)" "$FH/code/.hidden" "AC5 nothing under a hidden folder is suggested"

assert_contains "$(q "$L" addcontrols)" "button Choose folder…" "AC6 a native chooser beside the path"
assert_contains "$(q "$L" addcontrols)" "input path" "AC6 and keeps the typed-path input"

# ── AC7: /add is unchanged ───────────────────────────────────────────────────
BODY="$(add "$FH/late")"
assert_eq "200" "$(post /add "$BODY")" "AC7 posting a checkout path to /add still registers it"
assert_eq "$FH/late" "$(registry 'r.get("fixture/late", {}).get("root")')" "AC7 with the posted path as its root"
page / "$L"
assert_contains "$(q "$L" cards)" "fixture/late" "AC7 and it appears on the fleet view"
assert_eq "True" "$(registry '"fixture/srv" in r')" "AC7 control: the other entries stay"

stop

finish
