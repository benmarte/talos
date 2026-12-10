#!/usr/bin/env bash
# Tests for the folder browser of the fleet view's "Add a project…" card (#1298).
#
# The browser is served by the dashboard itself: a GET /folders route that lists
# one directory's non-hidden subfolders (flagged git / talos) and its parent,
# refusing any path that does not resolve inside the user's home directory, and
# the fleet view's own list of suggestions -- git checkouts found under home, at
# most three levels down, that the registry does not name yet. The card keeps its
# typed-path input and posts to the unchanged /add.
#
# Sandboxed: TALOS_HOME and the fixture checkouts live inside $SANDBOX, and the
# home the browser may look inside is the hermetic $HOME make_sandbox exports, so
# the real ~/.talos and the real home directory are never read or written. Every
# request goes to 127.0.0.1 only, and `talos.sh map` runs without --refresh: no
# provider call. One short-lived server for the whole file.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
BOX="$(cd "$SANDBOX" && pwd -P)" || exit 1
# The home the browser is allowed to look inside: make_sandbox's hermetic HOME,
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
# j <expression over d, the last /folders answer>; says so when that answer is no JSON.
j() { python3 -I -c 'import json, sys
try:
    d = json.load(open(sys.argv[1]))
except ValueError:
    sys.exit("not JSON: " + repr(open(sys.argv[1]).read()[:80]))
print(eval(sys.argv[2]))' "$FJ" "$1" 2>&1; }
lines() { printf '%s\n' "$@"; }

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

FJ="$BOX/folders.json"
L="$BOX/fleet.html"
start main "$BOX/srv"

# ── AC1: the route is behind the dashboard's own token ───────────────────────
assert_eq "403" "$(req -o /dev/null -w '%{http_code}' "$BASE/folders")" "AC1 GET /folders without the token cookie is refused"
assert_eq "403" "$(req -o /dev/null -w '%{http_code}' "$BASE/folders?path=$FH/code")" "AC1 so is one that names a path"

# ── AC2: one directory, folders only ─────────────────────────────────────────
page "/folders?path=$FH/code" "$FJ"
assert_eq "200" "$(code "/folders?path=$FH/code")" "AC2 GET /folders?path=<home>/code answers 200"
assert_contains "$(req -o /dev/null -w '%{content_type}' -b "talos_settings=$TOKEN" "$BASE/folders?path=$FH/code")" \
  "application/json" "AC2 the answer is JSON"
assert_eq "app,plain,withtalos" "$(j '",".join(sorted(f["name"] for f in d["folders"]))')" \
  "AC2 it lists that folder's non-hidden subfolders"
assert_eq "False" "$(j 'any(f["name"] == "afile.txt" for f in d["folders"])')" "AC2 and never a file"
assert_eq "False" "$(j 'any(f["name"].startswith(".") for f in d["folders"])')" "AC2 nor a hidden folder"
assert_eq "True" "$(j '[f["git"] for f in d["folders"] if f["name"] == "app"][0]')" "AC2 a folder holding .git is flagged git"
assert_eq "True" "$(j '[f["talos"] for f in d["folders"] if f["name"] == "withtalos"][0]')" "AC2 a folder holding talos.pipeline.json is flagged talos"
assert_eq "False" "$(j 'any(f["git"] or f["talos"] for f in d["folders"] if f["name"] == "plain")')" \
  "AC2 control: a plain folder is flagged neither"
assert_eq "$FH/code/app" "$(j '[f["path"] for f in d["folders"] if f["name"] == "app"][0]')" \
  "AC2 each folder carries the path an Add would post"
assert_eq "$FH" "$(j 'd["parent"]')" "AC2 and the answer names the parent folder"

# ── AC3: nothing outside the home directory ──────────────────────────────────
assert_eq "403" "$(code "/folders?path=/etc")" "AC3 a path outside the home is refused"
assert_eq "403" "$(code "/folders?path=$FH/escape")" "AC3 a symlink inside home that resolves outside is refused"
assert_eq "403" "$(code "/folders?path=$FH/code/%2e%2e/%2e%2e/etc")" "AC3 a .. walk out of the home is refused"
assert_eq "200" "$(code "/folders?path=$FH/code/app")" "AC3 control: a folder inside the home is listed"
page "/folders?path=$FH" "$FJ"
assert_eq "None" "$(j 'd["parent"]')" "AC3 the home itself has no parent above it"

# ── AC4: a bad path is an answer, not a crash ────────────────────────────────
STATUS="$(code "/folders?path=$FH/no-such-folder")"
assert_eq "4" "${STATUS:0:1}" "AC4 a nonexistent path answers 4xx"
page "/folders?path=$FH/no-such-folder" "$FJ"
assert_eq "True" "$(j 'bool(d.get("error"))')" "AC4 with a JSON reason"
assert_not_contains "$(cat "$FJ")" "Traceback" "AC4 and no stack trace"
STATUS="$(code "/folders?path=$FH/code/afile.txt")"
assert_eq "4" "${STATUS:0:1}" "AC4 a path that is no folder answers 4xx too"
assert_eq "200" "$(code /)" "AC4 the server still answers afterwards"
# The reviewer's %00: a NUL in the path makes os.lstat raise ValueError, which is
# not an OSError, so nothing on the GET path caught it and the connection dropped
# with a traceback. It must answer JSON like every other bad path, not crash.
STATUS="$(code "/folders?path=%00")"
assert_eq "4" "${STATUS:0:1}" "AC4 a path holding a NUL answers 4xx, not a dropped connection"
page "/folders?path=%00" "$FJ"
assert_eq "True" "$(j 'bool(d.get("error"))')" "AC4 the NUL answer is a JSON error"
assert_not_contains "$(cat "$FJ")" "Traceback" "AC4 and the NUL path leaves no stack trace"
assert_eq "200" "$(code /)" "AC4 the server still answers after a NUL path"

# ── AC5: suggestions of checkouts under home ─────────────────────────────────
page / "$L"
assert_contains "$(q "$L" suggest)" "$FH/code/app" "AC5 the fleet view suggests the unregistered checkout under home"
assert_contains "$(q "$L" suggest)" "$FH/code/app Add" "AC5 each suggestion carries its own Add button"
assert_not_contains "$(q "$L" suggest)" "deep" "AC5 a checkout more than three levels down is not suggested"
assert_not_contains "$(q "$L" suggest)" "$FH/registered" "AC5 an already-registered checkout is not suggested"
assert_not_contains "$(q "$L" suggest)" "$FH/code/.hidden" "AC5 nothing under a hidden folder is suggested"

# ── AC6: the card's Browse control, next to the typed path ───────────────────
assert_contains "$(q "$L" addcontrols)" "button Browse…" "AC6 the add card holds a Browse… control"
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
