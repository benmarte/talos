#!/usr/bin/env bash
# Tests for `talos.sh settings` (#1146): the local, read-only settings page.
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
AGENT_SH="$TALOS_ROOT/scripts/pipeline-agent.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
mkdir -p "$GHOME" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

cat > "$GHOME/talos.pipeline.json" <<'JSON'
{"agents": {"profile": "p1", "model": "sonnet",
            "roles": {"security": {"model": "g-sec"}},
            "profiles": {"p1": {"runner": "claude",
                                "roles": {"pm": {"model": "opus"}, "security": {"model": "p1-sec"}}},
                         "p2": {"runner": "claude"}}},
 "limits": {"max_fix_attempts": 5}}
JSON
cat > "$REPO/talos.pipeline.json" <<'JSON'
{"agents": {"roles": {"security": {"model": "proj-sec"}}}, "merge": {"required_checks": ["ci"]}}
JSON

# q.py <html-file> <query> ...: read the page's markup, never its layout.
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

t = Tree()
with open(sys.argv[1], encoding="utf-8") as f:
    t.feed(f.read())
root, verb, args = t.root, sys.argv[2], sys.argv[3:]

def classes(n):
    return n.attrs.get("class", "").split()

if verb == "sections":        # "<section> <count>" per Advanced section (#1239)
    for n in root.find("section"):
        if "data-section" in n.attrs:
            print(n.attrs["data-section"], n.attrs.get("data-count", ""))
elif verb == "keys":          # every data-key on the page
    for k in sorted({n.attrs["data-key"] for n in root.walk() if "data-key" in n.attrs}):
        print(k)
elif verb == "roles":         # the Agents table's rows
    for n in root.find("tr"):
        if "data-role" in n.attrs:
            print(n.attrs["data-role"])
elif verb == "cell":          # <role> <column>: "<value>|<source>"
    for row in root.find("tr", data_role=args[0]):
        for c in row.find("td", data_col=args[1]):
            val = [n.text() for n in c.walk() if "value" in classes(n)]
            print("%s|%s" % (val[0] if val else "", c.attrs.get("data-source", "")))
elif verb == "layers":        # <key>: "<layer> <value>[,<value>]" per layer cell
    for row in root.find("tr", data_key=args[0]):
        for c in row.find("td"):
            if "data-layer" in c.attrs:
                print(c.attrs["data-layer"],
                      ",".join(n.text() for n in c.walk() if "value" in classes(n)))
elif verb == "effective":     # <key>: "<layer> <value>" of every outlined value
    for row in root.find("tr", data_key=args[0]):
        for c in row.find("td"):
            for n in c.walk():
                if "effective" in classes(n):
                    print(c.attrs.get("data-layer", ""), n.text())
elif verb == "row":           # <key>: "<value>|<source>" of a key table row
    for row in root.find("tr", data_key=args[0]):
        cells = row.find("td")
        val = [n.text() for n in cells[1].walk() if "value" in classes(n)]
        print("%s|%s" % (val[0] if val else "", cells[2].text()))
elif verb == "banners":       # the text of every banner
    for n in root.walk():
        if "banner" in classes(n):
            print(n.text())
elif verb == "text":          # <id>: the text of the element with that id
    for n in root.walk():
        if n.attrs.get("id") == args[0]:
            print(n.text())
PY
q() { python3 -I "$SANDBOX/q.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
# started: the server printed its line, or it is gone.
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
# start <name>: run the server in the fixture repo, wait for its first line.
# Sets SRV_PID, SRV_OUT, URL, BASE, PORT, TOKEN.
start() {
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 10 started
  URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
  # The launch line names a page (#1237), so the origin is what is left after
  # the query and the path are dropped -- not everything before "?t=".
  HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
  BASE="http://$HOSTPORT"
  PORT="${HOSTPORT##*:}"
  TOKEN="${URL##*\?t=}"
}
req() { curl -s --max-time 10 --noproxy '*' "$@"; }
code() { req -o /dev/null -w '%{http_code}' "$@"; }
# page <path> <file>: fetch with the cookie.
page() { req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; [ -f "$2" ] || : > "$2"; }

# ── AC1: the printed line and the token redirect ─────────────────────────────
start main
assert_eq "1" "$(grep -c . "$SRV_OUT")" "AC1 stdout is one line"
# The fixture repo is registered and its folder is there, so the line names its
# settings page (#1237); an unregistered checkout would print /global instead.
if grep -qE '^settings=http://127\.0\.0\.1:[0-9]+/project/acme/widget\?t=[0-9a-f]{64}$' "$SRV_OUT"; then
  pass "AC1 the line is settings=http://127.0.0.1:<port>/project/acme/widget?t=<64 hex>"
else
  fail "AC1 the line is settings=http://127.0.0.1:<port>/project/acme/widget?t=<64 hex>" "got: $(head -c 300 "$SRV_OUT")"
fi
H="$(req -D - -o /dev/null "${URL:-http://127.0.0.1:1/}" | tr -d '\r')"
assert_contains "$H" " 303 " "AC1 a GET of the printed URL returns 303"
COOKIE="$(grep -i '^set-cookie:' <<<"$H")"
assert_contains "$COOKIE" "talos_settings=$TOKEN" "AC1 the redirect sets the talos_settings cookie"
assert_contains "$COOKIE" "HttpOnly" "AC1 the cookie is HttpOnly"
assert_contains "$COOKIE" "SameSite=Strict" "AC1 the cookie is SameSite=Strict"

# ── AC2: access control ──────────────────────────────────────────────────────
BAD="$(printf '0%.0s' 1 2 3 4 5 6 7 8)"
assert_eq "403" "$(code "$BASE/")" "AC2 no token is 403"
assert_eq "403" "$(code "$BASE/?t=$BAD")" "AC2 a wrong token is 403"
assert_eq "403" "$(code -b "talos_settings=$BAD" "$BASE/")" "AC2 a wrong cookie is 403"
assert_eq "403" "$(code -H "Host: evil.example:$PORT" -b "talos_settings=$TOKEN" "$BASE/")" "AC2 a foreign Host with the cookie is 403"
assert_eq "403" "$(code -H "Host: evil.example:$PORT" "$BASE/?t=$TOKEN")" "AC2 a foreign Host with the token is 403"
H="$(req -D - -o /dev/null -b "talos_settings=$TOKEN" "$BASE/" | tr -d '\r')"
assert_contains "$H" " 200 " "AC2 a GET with the cookie returns 200"
assert_contains "$H" "Content-Security-Policy: default-src 'self'; frame-ancestors 'none'" "AC2 the 200 carries the Content-Security-Policy"
assert_contains "$H" "X-Content-Type-Options: nosniff" "AC2 the 200 carries nosniff"

# ── AC3: the global page lists the whole schema table ────────────────────────
G="$SANDBOX/global.html"
page /global "$G"
. "$TALOS_ROOT/scripts/pipeline-defaults.sh"
printf '%s' "$_TALOS_DEFAULTS_TSV" | grep . > "$SANDBOX/table.tsv"
# A structural row names a layer's shape, not a field: `projects.*` (#1209) and
# `dashboard.remote` (#1583) get no control, as talos-settings.py's STRUCTURAL_ROWS says.
WANT_SECTIONS="$(awk -F'\t' '$2 != "map" { print $1 }' "$SANDBOX/table.tsv" \
  | cut -d. -f1 | sort | uniq -c | awk '{print $2, $1}' | sort)"
assert_eq "$WANT_SECTIONS" "$(q "$G" sections | sort)" "AC3 Advanced lists every section with its key count"
q "$G" keys > "$SANDBOX/global.keys"
awk -F'\t' '$6 == "any" && $1 !~ /\*/ { print $1 }' "$SANDBOX/table.tsv" | sort > "$SANDBOX/want.any"
assert_eq "" "$(grep -Fxv -f "$SANDBOX/global.keys" "$SANDBOX/want.any")" "AC3 every non-wildcard any-scope key is on the global page"
awk -F'\t' '$6 == "repo" { print $1 }' "$SANDBOX/table.tsv" > "$SANDBOX/want.repo"
assert_eq "" "$(grep -Fx -f "$SANDBOX/want.repo" "$SANDBOX/global.keys")" "AC3 no repo-scope key is on the global page"
assert_eq "yes" "$([ -s "$SANDBOX/want.any" ] && [ -s "$SANDBOX/want.repo" ] && echo yes)" "AC3 the table yielded keys of both scopes"

# ── AC4: the Agents table ────────────────────────────────────────────────────
assert_eq "validator pm developer qa reviewer security adversarial docs planner designer" \
  "$(q "$G" roles | tr '\n' ' ' | sed 's/ $//')" "AC4 the Agents table has the 10 roles as rows"
# The source label names the layer that holds the value (#1238): a profile layer
# reads "global (profile p1)", a plain layer reads the file it lives in.
assert_eq "opus|global (profile p1)" "$(q "$G" cell pm model)" "AC4 the pm model cell shows opus from profile p1"
assert_eq "sonnet|global" "$(q "$G" cell qa model)" "AC4 another role's model cell shows the base value and its source"

# ── AC5: the agent page, one value per layer ─────────────────────────────────
A="$SANDBOX/agent.html"
page /agent/security "$A"
q "$A" keys > "$SANDBOX/agent.keys"
cut -f1 "$SANDBOX/table.tsv" | sed -n 's/^agents\.roles\.\*\./agents.roles.security./p' | sort > "$SANDBOX/want.agent"
assert_eq "yes" "$([ -s "$SANDBOX/want.agent" ] && echo yes)" "AC5 the table has agents.roles.* rows"
assert_eq "" "$(grep -Fxv -f "$SANDBOX/agent.keys" "$SANDBOX/want.agent")" "AC5 every agents.roles.* row is listed for security"
LAYERS="$(q "$A" layers agents.roles.security.model)"
assert_contains "$LAYERS" "default session default" "AC5 the model row shows the default layer"
assert_contains "$LAYERS" "global g-sec" "AC5 the model row shows the global layer"
assert_contains "$LAYERS" "profile:p1 p1-sec" "AC5 the model row shows the p1 layer"
assert_contains "$LAYERS" "project proj-sec" "AC5 the model row shows the project layer"

# resolved <role>: "<model> <origin>" as pipeline-agent.sh --resolve-all reports it.
resolved() {
  ( cd "$REPO" && bash "$AGENT_SH" --resolve-all 2>/dev/null ) \
    | sed -n "s/^role=$1 model=\([^ ]*\) restamp_model=[^ ]* origin=\([a-z]*\).*/\1 \2/p"
}
# marked: the outlined value as "<model> <global|project>" (a profile layer
# counts as the file that defines it).
marked() {
  q "$A" effective agents.roles.security.model \
    | sed -e 's/^profile:[^ ]* \(.*\)/\1 global/' -e 's/^global \(.*\)/\1 global/' \
          -e 's/^project-profile:[^ ]* \(.*\)/\1 project/' -e 's/^project \(.*\)/\1 project/'
}
assert_eq "p1-sec global" "$(resolved security)" "AC5 fixture: resolve-all reports the profile's model"
assert_eq "$(resolved security)" "$(marked)" "AC5 the value in effect is marked on the layer resolve-all reports (profile)"
printf '%s' '{"agents": {"profile": "p2", "roles": {"security": {"model": "proj-sec"}}}}' > "$REPO/talos.pipeline.json"
page /agent/security "$A"
assert_eq "proj-sec project" "$(resolved security)" "AC5 fixture: resolve-all reports the project's model"
assert_eq "$(resolved security)" "$(marked)" "AC5 the value in effect is marked on the layer resolve-all reports (project)"

# ── Review regressions: the value in effect is the loader's ──────────────────
R="$SANDBOX/regress.html"
# loaded <key>: what pipeline-config.sh resolves in the fixture repo.
loaded() { ( cd "$REPO" && bash "$TALOS_ROOT/scripts/pipeline-config.sh" "$1" 2>/dev/null ); }

# No profile anywhere: nothing is requested.
printf '%s' '{"agents": {"model": "sonnet", "effort": "low"}}' > "$GHOME/talos.pipeline.json"
printf '%s' '{"merge": {"required_checks": ["ci"]}, "issues": {"skip_labels": []}}' > "$REPO/talos.pipeline.json"
page /project/acme/widget "$R"
assert_eq "unset|default" "$(q "$R" row agents.profile)" "AC4 a config with no profile shows agents.profile unset"
assert_eq "" "$(q "$R" banners)" "AC4 a config with no profile shows no banner"

# An explicit empty value is a setting; only a fallback chain moves past it.
assert_eq "" "$(loaded issues.skip_labels)" "AC4 fixture: the loader keeps the empty skip_labels"
assert_eq "(empty)|project" "$(q "$R" row issues.skip_labels)" "AC4 an explicit empty list is shown with its layer"

# Derived keys.
assert_eq "ci" "$(loaded verify.qa_mode)" "AC4 fixture: required checks make the loader use qa_mode ci"
assert_eq "ci|derived from merge.required_checks" "$(q "$R" row verify.qa_mode)" "AC4 an unset verify.qa_mode shows the derived ci"
assert_eq "sonnet|global via agents.model" "$(q "$R" row agents.restamp_model)" "AC4 an unset agents.restamp_model shows agents.model"
assert_eq "low|global via agents.effort" "$(q "$R" row agents.restamp_effort)" "AC4 an unset agents.restamp_effort shows agents.effort"

printf '%s' '{"agents": {"roles": {"pm": {"model": ""}}}, "verify": {"qa_mode": "ci"}}' > "$REPO/talos.pipeline.json"
page /project/acme/widget "$R"
assert_eq "sonnet|global" "$(q "$R" cell pm model)" "AC4 an empty role model still falls through to agents.model"
assert_eq "local" "$(loaded verify.qa_mode)" "AC4 fixture: qa_mode ci with no required checks resolves local"
assert_eq "local|derived from merge.required_checks" "$(q "$R" row verify.qa_mode)" "AC4 qa_mode ci with no required checks shows local"

printf '%s' '{"agents": {"profiles": {"unset": {"runner": "claude", "model": "from-unset"}}}}' > "$GHOME/talos.pipeline.json"
printf '%s' '{}' > "$REPO/talos.pipeline.json"
page /project/acme/widget "$R"
assert_eq "session default|default" "$(q "$R" cell pm model)" "AC4 a profile named unset is not activated by an unset agents.profile"
kill "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null

# ── AC6: idle exit ───────────────────────────────────────────────────────────
export TALOS_SETTINGS_IDLE_S=2
start idle
if wait_until 5 exited; then
  rc=0; wait "$SRV_PID" || rc=$?
  assert_eq "0" "$rc" "AC6 the idle server exits 0 within 5 s"
else
  fail "AC6 the idle server exits within 5 s" "still running"
  kill "$SRV_PID" 2>/dev/null
  wait "$SRV_PID" 2>/dev/null
fi
assert_contains "$(cat "$SRV_OUT")" "settings: closed reason=idle" "AC6 it prints settings: closed reason=idle"
unset TALOS_SETTINGS_IDLE_S

# ── AC7: the PIPELINE_CONFIG pointer names the project file ──────────────────
mkdir -p "$SANDBOX/outside" || exit 1
printf '%s' '{"base_branch": "trunk"}' > "$SANDBOX/outside/pointed.json"
export PIPELINE_CONFIG="$SANDBOX/outside/pointed.json"
start pointer
P="$SANDBOX/project.html"
page /project/acme/widget "$P"
assert_eq "$PIPELINE_CONFIG" "$(q "$P" text project-file)" "AC7 the project page names the PIPELINE_CONFIG file"
kill "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null
unset PIPELINE_CONFIG

finish
