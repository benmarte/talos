#!/usr/bin/env bash
# Tests for `talos.sh ui` (#1213): the settings server serving the project's
# dashboard page next to the settings pages, so the map's gear and the project
# links become real links when the page is served.
#   AC1 `ui --no-open --port 0` prints one `ui=http://127.0.0.1:<port>/map/<file>?t=<64 hex>`
#       line; GETting it is a 303 that sets the session cookie, and the followed
#       redirect answers 200 with that project's dashboard (its <h1> names the slug)
#   AC2 with the cookie, GET /map/<file> and GET /map/index.html answer 200;
#       the same GETs with neither token nor cookie answer 403
#   AC3 the served dashboard's header links /project/<slug> and /global; the
#       gear dropdown block and the markers are gone from the served copy
#   AC4 the dashboard file on disk names `talos.sh ui` and no longer names
#       `talos.sh settings --repo`
#   AC5 every switcher item carries a title with its full slug; the page's
#       `.ddp .nm` CSS rule has no text-overflow
#   AC6 /map/ traversal paths answer 404 `not found`; the real page answers 200
#   AC7 TALOS_SETTINGS_IDLE_S=3 with one request a second stays up past 6 s,
#       then exits 0 printing `settings: closed reason=idle`
#   AC8 `settings --no-open --port 0` still prints its one settings= line
#
# Sandboxed: TALOS_HOME and the fixture repos live inside $SANDBOX, so the real
# ~/.talos is never read. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
REPO2="$SANDBOX/fixture2"
# Outside the sandbox on purpose: make_sandbox git-inits $SANDBOX itself with an
# acme/widget origin, so a directory inside it is not "no checkout" -- the
# fallback path needs a directory with no git repo above it at all.
PLAIN="${SANDBOX}-plain"
mkdir -p "$GHOME" "$REPO" "$REPO2" "$PLAIN" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
git -C "$REPO2" init -q || exit 1
git -C "$REPO2" remote add origin git@github.com:acme/gadget.git || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

# The dashboards must exist before the server starts: `ui` prints a link to the
# server's own project's page, and that page is what the /map/ route serves.
# REPO2 renders first so REPO's page (the one under test) has both projects in
# its switcher: the switcher is built from the registry at render time.
( cd "$REPO2" && bash "$TALOS" map ) > "$SANDBOX/map2.out" 2> "$SANDBOX/map2.err" || exit 1
( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map1.out" 2> "$SANDBOX/map1.err" || exit 1
MAP_FILE="$(sed -n 's/^map=//p' "$SANDBOX/map1.out")"
NAME="$(basename "$MAP_FILE")"
[ -f "$MAP_FILE" ] || exit 1

# q.py <html-file> switcher: "<title>\t<href>\t<nm>" per switcher item link.
cat > "$SANDBOX/q.py" <<'PY'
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
        return "".join(k if isinstance(k, str) else k.text() for k in self.kids).strip()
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

def classes(n):
    return n.attrs.get("class", "").split()

t = Tree()
with open(sys.argv[1], encoding="utf-8") as f:
    t.feed(f.read())
root, verb = t.root, sys.argv[2]

if verb == "switcher":
    for d in root.find("details"):
        hints = [n.text() for n in d.find("div") if "hint" in classes(n)]
        if "Switch project" not in hints:
            continue
        for a in d.find("a"):
            if "item" not in classes(a):
                continue
            nm = [n.text() for n in a.find("span") if "nm" in classes(n)]
            print("%s\t%s\t%s" % (a.attrs.get("title", ""), a.attrs.get("href", ""),
                                  nm[0] if nm else ""))
PY
q() { python3 -I "$SANDBOX/q.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; rm -rf "${PLAIN:?}"; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
# start_ui <name> [<dir>]: run `talos.sh ui` (in <dir>, default the fixture),
# wait for its first line. Sets SRV_PID, SRV_OUT, URL, BASE, PORT, TOKEN.
start_ui() {
  local dir="${2:-$REPO}"
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$dir" && exec bash "$TALOS" ui --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 10 started_ui_line
  URL="$(sed -n 's/^ui=//p' "$SRV_OUT")"
  # Origin only: in ui mode the URL carries a path before the token query.
  _hostpart="${URL#*://}"
  BASE="http://${_hostpart%%/*}"
  PORT="${BASE##*:}"
  TOKEN="${URL##*\?t=}"
}
started_ui_line() { grep -q '^ui=' "$SRV_OUT" || exited; }
# start_settings <name>: the same for `talos.sh settings` (AC8).
start_settings() {
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 10 started_settings_line
  URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
  _hostpart="${URL#*://}"
  BASE="http://${_hostpart%%/*}"
  PORT="${BASE##*:}"
  TOKEN="${URL##*\?t=}"
}
started_settings_line() { grep -q '^settings=' "$SRV_OUT" || exited; }
stop_ui() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 10 --noproxy '*' "$@"; }
code() { req -o /dev/null -w '%{http_code}' "$@"; }
# page <path> <file>: fetch a served page with the session cookie.
page() { req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; [ -f "$2" ] || : > "$2"; }

# ── AC1: the printed line and the token redirect to the dashboard ────────────
start_ui main
assert_eq "1" "$(grep -c . "$SRV_OUT")" "AC1 ui stdout is one line"
NAME_RE="$(printf '%s' "$NAME" | sed 's/\./\\./g')"
if grep -qE "^ui=http://127\.0\.0\.1:[0-9]+/map/${NAME_RE}\?t=[0-9a-f]{64}$" "$SRV_OUT"; then
  pass "AC1 the line is ui=http://127.0.0.1:<port>/map/<file>?t=<64 hex>"
else
  fail "AC1 the line is ui=http://127.0.0.1:<port>/map/<file>?t=<64 hex>" "got: $(head -c 300 "$SRV_OUT")"
fi
H="$(req -D - -o /dev/null "${URL:-http://127.0.0.1:1/}" | tr -d '\r')"
assert_contains "$H" " 303 " "AC1 a GET of the printed URL returns 303"
COOKIE="$(grep -i '^set-cookie:' <<<"$H" | head -1)"
assert_contains "$COOKIE" "talos_settings=$TOKEN" "AC1 the redirect sets the talos_settings cookie"
assert_contains "$COOKIE" "HttpOnly" "AC1 the cookie is HttpOnly"
assert_contains "$COOKIE" "SameSite=Strict" "AC1 the cookie is SameSite=Strict"
assert_contains "$COOKIE" "Path=/" "AC1 the cookie is scoped to the whole server"
assert_contains "$H" "Location: /map/${NAME}" "AC1 the redirect targets the dashboard page"
SERVED="$SANDBOX/served.html"
LOC="$(sed -n 's/^Location: //p' <<<"$H" | head -1)"
assert_eq "200" "$(req -o "$SERVED" -w '%{http_code}' -b "talos_settings=$TOKEN" "${BASE}${LOC:-/}")" \
  "AC1 the followed redirect answers 200"
assert_contains "$(cat "$SERVED")" "<h1>acme/widget</h1>" "AC1 the served body is the project dashboard"

# ── AC2: the /map/ route answers to the session, 403 to strangers ────────────
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/map/$NAME")" "AC2 GET /map/<file> with the cookie is 200"
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/map/index.html")" "AC2 GET /map/index.html with the cookie is 200"
assert_eq "403" "$(code "$BASE/map/$NAME")" "AC2 GET /map/<file> with neither token nor cookie is 403"
assert_eq "403" "$(code "$BASE/map/index.html")" "AC2 GET /map/index.html with neither token nor cookie is 403"

# ── AC3: the served gear is a link, not a command ────────────────────────────
HEAD="$(sed -n '/<header>/,/<\/header>/p' "$SERVED")"
assert_contains "$HEAD" '<a class="dd-btn" href="/project/acme/widget"' "AC3 the served header links the project's settings page"
assert_contains "$HEAD" '<a class="dd-btn" href="/global"' "AC3 the served header links the global settings page"
assert_contains "$HEAD" '<svg' "AC3 the project settings link keeps the gear icon"
# The block, not the string: the shared stylesheet keeps its .gear-dd rules
# (dead on a served page, live when the file is opened directly).
assert_not_contains "$(cat "$SERVED")" '<details class="dd gear-dd">' "AC3 the served copy has no gear dropdown block"
assert_not_contains "$(cat "$SERVED")" 'talos:gear' "AC3 the served copy has no gear markers"
assert_not_contains "$(cat "$SERVED")" 'talos.sh ui --repo' "AC3 the served copy shows no command text"
# The Fleet index names no registry entry: served unmodified, and it has no
# gear block to replace in the first place.
IDX="$SANDBOX/served-index.html"
page /map/index.html "$IDX"
assert_contains "$(cat "$IDX")" "<h1>Talos projects</h1>" "AC3 the served index is the Fleet page"

# ── AC4: the dashboard on disk names the ui command ──────────────────────────
assert_contains "$(cat "$MAP_FILE")" 'talos.sh ui --repo' "AC4 the dashboard file names talos.sh ui"
assert_not_contains "$(cat "$MAP_FILE")" 'talos.sh settings --repo' "AC4 the dashboard file no longer names talos.sh settings"
assert_contains "$(cat "$MAP_FILE")" '<!--talos:gear-->' "AC4 the dashboard file carries the gear markers"
assert_contains "$(cat "$MAP_FILE")" '<details class="dd gear-dd">' "AC4 opened as a file the gear still shows its dropdown"

# ── AC5: switcher titles and the wrapping .nm rule ───────────────────────────
SW="$(q "$MAP_FILE" switcher)"
assert_eq "" "$(printf '%s\n' "$SW" | awk -F'\t' '$1 == ""')" "AC5 every switcher item carries a title"
assert_eq "" "$(printf '%s\n' "$SW" | awk -F'\t' '$1 != $3')" "AC5 every switcher title is the item's full slug"
assert_eq "3" "$(printf '%s\n' "$SW" | grep -c . )" "AC5 fixture: the switcher lists both projects and the Fleet item"
NM_RULE="$(grep -o '\.ddp \.nm{[^}]*}' "$MAP_FILE" | head -1)"
assert_contains "$NM_RULE" "overflow-wrap:anywhere" "AC5 the .nm rule wraps long slugs"
assert_not_contains "$NM_RULE" "text-overflow" "AC5 the .nm rule has no text-overflow"
assert_not_contains "$NM_RULE" "white-space:nowrap" "AC5 the .nm rule is not nowrap"

# ── AC6: traversal paths are 404, the real page is 200 ───────────────────────
for p in "/map/../talos.pipeline.json" "/map/%2e%2e/talos.pipeline.json" "/map/..%2f..%2fetc%2fpasswd"; do
  C="$(req --path-as-is -o "$SANDBOX/trav.out" -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE$p")"
  assert_eq "404" "$C" "AC6 $p is 404"
  assert_eq "not found" "$(cat "$SANDBOX/trav.out")" "AC6 $p answers the not found body"
done
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/map/$NAME")" "AC6 positive control: the real page answers 200"

# ── the fallback: no registry page for this checkout -> the settings root ────
start_ui fallback "$PLAIN"
if grep -qE '^ui=http://127\.0\.0\.1:[0-9]+/\?t=[0-9a-f]{64}$' "$SRV_OUT"; then
  pass "fallback ui prints ui=http://127.0.0.1:<port>/?t=<64 hex> when no page names the checkout"
else
  fail "fallback ui prints ui=http://127.0.0.1:<port>/?t=<64 hex> when no page names the checkout" "got: $(head -c 300 "$SRV_OUT")"
fi
stop_ui

# ── AC7: one request a second holds an idle=3 server past 6 s ────────────────
export TALOS_SETTINGS_IDLE_S=3
start_ui idle
for _ in 1 2 3 4 5 6; do
  sleep 1
  code -b "talos_settings=$TOKEN" "$BASE/" > /dev/null
done
if exited; then
  fail "AC7 one request a second keeps the server up past 6 s" "it exited: $(cat "$SRV_OUT")"
else
  pass "AC7 one request a second keeps the server up past 6 s"
fi
if wait_until 8 exited; then
  rc=0; wait "$SRV_PID" || rc=$?
  assert_eq "0" "$rc" "AC7 after the requests stop it exits 0 within ~5 s"
else
  fail "AC7 after the requests stop it exits within ~5 s" "still running"
  kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null
fi
assert_contains "$(cat "$SRV_OUT")" "settings: closed reason=idle" "AC7 it prints settings: closed reason=idle"
unset TALOS_SETTINGS_IDLE_S

# ── AC8: the settings verb is unchanged ──────────────────────────────────────
start_settings plain
assert_eq "1" "$(grep -c . "$SRV_OUT")" "AC8 settings stdout is one line"
if grep -qE '^settings=http://127\.0\.0\.1:[0-9]+/\?t=[0-9a-f]{64}$' "$SRV_OUT"; then
  pass "AC8 the line is still settings=http://127.0.0.1:<port>/?t=<64 hex>"
else
  fail "AC8 the line is still settings=http://127.0.0.1:<port>/?t=<64 hex>" "got: $(head -c 300 "$SRV_OUT")"
fi
stop_ui

finish
