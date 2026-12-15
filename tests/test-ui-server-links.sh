#!/usr/bin/env bash
# Tests for the one served dashboard (#1237, building on #1213): `talos.sh ui`
# serves the fleet view at `/`, each project's dashboard page under /map/, built
# on request (#1415), and the settings pages under /project/ and /global. The
# old GEAR marker rewrite in serve_map() is gone: the page is built with real
# links.
#   AC1 `ui --no-open --port 0` prints one `ui=http://127.0.0.1:<port>/map/<file>?t=<64 hex>`
#       line; GETting it is a 303 that sets the session cookie, and the followed
#       redirect answers 200 with that project's dashboard (its <h1> names the slug)
#   AC2 with the cookie, GET /map/<file> answers 200 for each registered project's
#       page; the same GETs with neither token nor cookie answer 403;
#       /map/index.html answers 404 -- no index page is written any more
#   AC3 the served map page is the live one; its header links /project/<slug>
#       and /global for real, and it carries no command text and no file://
#       link; the second project's page is the live one too
#   AC4 the dashboard file on disk carries the real settings links: no command
#       text, no gear markers and no gear dropdown block
#   AC5 every switcher item carries a title with its full slug; the page's
#       `.ddp .nm` CSS rule has no text-overflow
#   AC6 /map/ traversal paths answer 404 `not found`; the real page answers 200
#   AC7 TALOS_SETTINGS_IDLE_S=3 with one request a second stays up past 6 s,
#       then exits 0 printing `settings: closed reason=idle`
#   AC8 `settings --no-open --port 0` still prints its one settings= line, now
#       naming this checkout's settings page
#   F1  the served /map/ response carries style-src 'unsafe-inline' and keeps
#       default-src 'self' + frame-ancestors 'none'; the settings pages (the
#       fleet view at / among them) keep the strict header (they load only
#       /style.css)
#   F2  the render `ui` makes before the server starts runs with the project's
#       config: a rendered events row survives it, and a GitLab subgroup
#       checkout gains no GitHub-shaped entry
#
# One server at a time (#1237): while a live ui.json record names a server, a
# second `talos.sh ui` points at it and binds nothing, so every section stops
# its server before starting the next.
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
MAP2_FILE="$(sed -n 's/^map=//p' "$SANDBOX/map2.out")"
NAME="$(basename "$MAP_FILE")"
NAME2="$(basename "$MAP2_FILE")"
[ -f "$MAP_FILE" ] || exit 1
[ -f "$MAP2_FILE" ] || exit 1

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
  wait_until 15 started_ui_line
  URL="$(sed -n 's/^ui=//p' "$SRV_OUT" | head -1)"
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
  wait_until 15 started_settings_line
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
# assert_served_live <served-file> <label>: the /map/ route answers a dashboard
# built on request (#1415) -- the live script, not the saved file's reload.
assert_served_live() {
  if grep -qF '<script src="/live.js" defer></script>' "$1" \
     && grep -qF '<noscript><meta http-equiv="refresh" content="30"></noscript>' "$1" \
     && ! grep -qF "default-src 'none'" "$1"; then
    pass "$2"
  else
    fail "$2" "$(head -c 300 "$1")"
  fi
}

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
# The second served page is the other registered project's dashboard: there is
# no /map/index.html any more (#1237 -- `talos.sh map` writes no index page and
# removes a legacy one), so the old second-page checks run against a real page.
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/map/$NAME")" "AC2 GET /map/<file> with the cookie is 200"
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/map/$NAME2")" "AC2 GET the second project's /map/<file> with the cookie is 200"
assert_eq "403" "$(code "$BASE/map/$NAME")" "AC2 GET /map/<file> with neither token nor cookie is 403"
assert_eq "403" "$(code "$BASE/map/$NAME2")" "AC2 GET the second project's /map/<file> with neither token nor cookie is 403"
assert_eq "404" "$(code -b "talos_settings=$TOKEN" "$BASE/map/index.html")" "AC2 /map/index.html is 404: no index page is written any more"

# ── AC3: the served gear is a link and the page is built on request ──────────
HEAD="$(sed -n '/<header>/,/<\/header>/p' "$SERVED")"
# The header's Settings tab (#1239) and the switcher's Global entry.
assert_contains "$HEAD" '<a class="tab" data-tab="settings" href="/project/acme/widget"' "AC3 the served header links the project's settings page"
assert_contains "$HEAD" '<a href="/global"' "AC3 the served header links the global settings page"
assert_contains "$HEAD" '<svg' "AC3 the project settings link keeps the gear icon"
# The block, not the string: the shared stylesheet keeps its .gear-dd rules for
# any page still built with one; the map page is not.
assert_not_contains "$(cat "$SERVED")" '<details class="dd gear-dd">' "AC3 the served copy has no gear dropdown block"
assert_not_contains "$(cat "$SERVED")" 'talos:gear' "AC3 the served copy has no gear markers"
# serve_map() builds the dashboard from the records (#1415); the file on disk
# stays the script-free page AC4 reads.
assert_served_live "$SERVED" "AC3 the served page is the live one"
assert_not_contains "$(cat "$SERVED")" 'talos.sh ui --repo' "AC3 the served copy shows no command text"
assert_not_contains "$(cat "$SERVED")" 'file://' "AC3 the served copy carries no file:// link"
# The second served page: the other project's page, built on request too.
SEC="$SANDBOX/served-2.html"
page "/map/$NAME2" "$SEC"
assert_served_live "$SEC" "AC3 the second project's page is the live one too"
assert_not_contains "$(cat "$SEC")" '<details class="dd gear-dd">' "AC3 the second served page has no gear dropdown block"

# ── AC4: the dashboard on disk carries the real settings links ───────────────
# The opposite of the old pin: the page is written with the links, not with a
# marker the server would rewrite into them, and it names no command.
assert_contains "$(cat "$MAP_FILE")" '<a class="tab" data-tab="settings" href="/project/acme/widget"' "AC4 the dashboard file links the project's settings page"
assert_contains "$(cat "$MAP_FILE")" '<a href="/global"' "AC4 the dashboard file links the global settings page"
assert_not_contains "$(cat "$MAP_FILE")" 'talos.sh ui --repo' "AC4 the dashboard file shows no command text"
assert_not_contains "$(cat "$MAP_FILE")" 'talos.sh settings --repo' "AC4 the dashboard file no longer names talos.sh settings"
assert_not_contains "$(cat "$MAP_FILE")" '<!--talos:gear-->' "AC4 the dashboard file carries no gear markers"
assert_not_contains "$(cat "$MAP_FILE")" '<details class="dd gear-dd">' "AC4 the dashboard file has no gear dropdown block"
assert_not_contains "$(cat "$MAP_FILE")" 'file://' "AC4 the dashboard file carries no file:// link"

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
# One dashboard at a time (#1237): the next server binds only once this one is
# gone -- a live ui.json record would make the next `ui` point at this port.
stop_ui

# ── the fallback: no registry page for this checkout -> the fleet view ────────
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

# ── AC8: the settings verb still prints one line, naming the settings page ───
start_settings plain
assert_eq "1" "$(grep -c . "$SRV_OUT")" "AC8 settings stdout is one line"
if grep -qE '^settings=http://127\.0\.0\.1:[0-9]+/project/acme/widget\?t=[0-9a-f]{64}$' "$SRV_OUT"; then
  pass "AC8 the line is settings=http://127.0.0.1:<port>/project/<slug>?t=<64 hex>"
else
  fail "AC8 the line is settings=http://127.0.0.1:<port>/project/<slug>?t=<64 hex>" "got: $(head -c 300 "$SRV_OUT")"
fi
stop_ui

# ── F1: the served map page keeps its styling ────────────────────────────────
# The page is all inline <style> and style= attributes; a header CSP of
# default-src 'self' blocks them and the page's own meta CSP cannot relax a
# stricter header. The settings pages -- the fleet view at / is one -- load
# only /style.css and keep the strict header: that is the scope pin on the
# last line.
start_ui csp
MCSP="$(req -D - -o /dev/null -b "talos_settings=$TOKEN" "$BASE/map/$NAME" | tr -d '\r' | grep -im1 '^content-security-policy:')"
assert_contains "$MCSP" "style-src 'unsafe-inline'" "F1 the served map response allows the page's inline styles"
assert_contains "$MCSP" "default-src 'self'" "F1 the map CSP keeps default-src 'self'"
assert_contains "$MCSP" "frame-ancestors 'none'" "F1 the map CSP keeps frame-ancestors 'none'"
SCSP="$(req -D - -o /dev/null -b "talos_settings=$TOKEN" "$BASE/" | tr -d '\r' | grep -im1 '^content-security-policy:')"
assert_not_contains "$SCSP" "style-src" "F1 the settings pages keep the strict CSP"

# ── F1b: the tab shows the Talos mark ────────────────────────────────────────
# One icon at /favicon.svg, linked from every served page. Served from 'self',
# so neither CSP changes; the static map file keeps its exact meta CSP.
FH="$(req -D - -o "$SANDBOX/favicon.svg" -b "talos_settings=$TOKEN" "$BASE/favicon.svg" | tr -d '\r')"
assert_contains "$FH" " 200 " "F1b /favicon.svg answers 200"
assert_contains "$FH" "Content-Type: image/svg+xml" "F1b /favicon.svg is served as SVG"
assert_contains "$(head -c 5 "$SANDBOX/favicon.svg")" "<svg " "F1b /favicon.svg is an SVG document"
ICON='<link rel="icon" type="image/svg+xml" href="/favicon.svg">'
assert_contains "$(req -b "talos_settings=$TOKEN" "$BASE/")" "$ICON" "F1b the settings pages link the icon"
assert_contains "$(req -b "talos_settings=$TOKEN" "$BASE/map/$NAME")" "$ICON" "F1b the served map page links the icon"
# F1c: /menus.js closes an open dropdown on an outside click (its behaviour: test-ui-dropdowns-close.sh)
MH="$(req -D - -o "$SANDBOX/menus.js" -b "talos_settings=$TOKEN" "$BASE/menus.js" | tr -d '\r')"
assert_contains "$MH" " 200 " "F1c /menus.js answers 200"
assert_contains "$MH" "Content-Type: text/javascript" "F1c /menus.js is served as a script"
MENUS='<script src="/menus.js" defer></script>'
assert_contains "$(req -b "talos_settings=$TOKEN" "$BASE/")" "$MENUS" "F1c the settings pages load /menus.js"
assert_contains "$(req -b "talos_settings=$TOKEN" "$BASE/map/$NAME")" "$MENUS" "F1c the served map page loads /menus.js"
stop_ui

# ── F2: the render `ui` makes runs with the project's config ─────────────────
# a) A merged event `talos.sh map` rendered stays in the page. The no-config
#    render passes --events "" and rewrites the file with an empty feed.
mkdir -p "$REPO/.git/talos" || exit 1
printf '{"event": "merged", "role": "merge", "issue": 77, "pr": 88, "ts": "2026-12-01T09:00:00Z"}\n' >> "$REPO/.git/talos/events.jsonl" || exit 1
( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map3.out" 2> "$SANDBOX/map3.err" || exit 1
assert_contains "$(cat "$MAP_FILE")" "merged PR #88" "F2 fixture: talos.sh map renders the merged event row"
start_ui events
stop_ui
assert_contains "$(cat "$MAP_FILE")" "merged PR #88" "F2 talos.sh ui re-renders with the events path from the config"

# b) A GitLab subgroup checkout: the registry keeps only its full-path entry.
#    The no-config render falls back to GitHub, whose slug is the last two
#    segments, and registers a bogus `sub/proj` beside `grp/sub/proj`.
REPO3="$SANDBOX/fixture3"
mkdir -p "$REPO3" || exit 1
git -C "$REPO3" init -q || exit 1
git -C "$REPO3" remote add origin https://gitlab.example.com/grp/sub/proj.git || exit 1
printf '{"vcs": {"provider": "gitlab"}}\n' > "$REPO3/talos.pipeline.json" || exit 1
( cd "$REPO3" && bash "$TALOS" map ) > "$SANDBOX/map4.out" 2> "$SANDBOX/map4.err" || exit 1
REG="$GHOME/maps/index.json"
assert_contains "$(cat "$REG")" '"grp/sub/proj"' "F2 fixture: the GitLab render registers the full subgroup slug"
start_ui gitlab "$REPO3"
stop_ui
assert_not_contains "$(cat "$REG")" '"sub/proj"' "F2 talos.sh ui does not add a GitHub-shaped registry entry"

finish
