#!/usr/bin/env bash
# Tests for #1239: the served dashboard's redesign -- the fleet view at `/`, a
# project's settings page at `/project/<slug>` and the header every served page
# shares. Each test is named by the spec's AC id.
#
#   AC1 the fleet's four stat tiles are sums over a fixture maps/index.json; one
#       card per project (owner, name, state, now line, four numbers, provider
#       and profile pills, Dashboard and Settings links); the Needs-you list,
#       oldest first, and its "All N blocked issues" line
#   AC2 a card's state: Running (wins), else Stale (state_read > 7 days old,
#       TALOS_NOW pins the clock), else Idle
#   AC3 the project page opens with "What runs in this project": its heading is
#       the profile and model `pipeline-config.sh --show` reports, its sentence
#       names exactly the roles whose model or runner differ, and where the
#       profile was chosen
#   AC4 the Stages table: one row per role the render passes to
#       `--resolve-roles`, its columns, no resting editor, at most one source
#       line, the full layer list hidden behind "Show sources"
#   AC5 the floating save bar, driven under node through the served /app.js
#   AC6 the side menu's eight groups, Advanced and Raw JSON; Advanced keeps
#       every key; the menu is never sticky and stacks on narrow screens
#   AC7 the shared header: mark and name, the project switcher ("All projects"
#       first), the two tabs, the "Saves to" picker; the map page's tabs
#   AC8 every text colour token is 4.5:1 or better on its surfaces in both
#       themes; at a 390 px viewport no element outside a table scroller is
#       wider than the screen (read from markup and stylesheet); screenshots
#       stay prose
#
# Sandboxed: TALOS_HOME and every fixture repo live inside $SANDBOX, so the
# real ~/.talos is never read. Every request goes to 127.0.0.1 only. Markup is
# read with an HTML parser; no browser renders it (AC8's 390 px check reads
# widths from the markup and the stylesheet).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
AGENT_SH="$TALOS_ROOT/scripts/pipeline-agent.sh"
MAPPY="$TALOS_ROOT/scripts/talos-map.py"
BOX="$(cd "$SANDBOX" && pwd -P)" || exit 1
GHOME="$BOX/talos-home"
REPO="$BOX/widget"
mkdir -p "$GHOME/maps" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
# The other registered projects: real checkouts, so their cards link Settings.
for name in old idle both; do
  mkdir -p "$BOX/$name" && git -C "$BOX/$name" init -q || exit 1
done

export TALOS_HOME="$GHOME"
# 2026-12-07T12:00:00Z: the fleet reads "now" the way talos-map.py does.
export TALOS_NOW=1796644800
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD MAX_FIX_ATTEMPTS
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY TALOS_CONFIG_STRICT_KEYS

GFILE="$GHOME/talos.pipeline.json"
PFILE="$REPO/talos.pipeline.json"
# The user file: profile "claude" is the global default, the user file's
# projects.acme/widget section picks "local" for this checkout (#1209), and
# local's roles mapping gives ONE role (adversarial) another runner and model.
cat > "$GFILE" <<'JSON'
{"agents": {"profile": "claude",
            "profiles": {"local": {"runner": "custom", "runner_cmd": "/bin/true", "model": "qwen3.8",
                                   "runner_args": "--settings {\"env\":{\"ANTHROPIC_BASE_URL\":\"http://127.0.0.1:8080\"}}",
                                   "roles": {"adversarial": {"runner": "claude", "model": "opus"}}},
                         "claude": {"runner": "claude", "model": "sonnet"}}},
 "projects": {"acme/widget": {"agents": {"profile": "local"}}}}
JSON
cat > "$PFILE" <<'JSON'
{"base_branch": "trunk", "roles": {"adversarial": true}, "agents": {"context_window": 200000}}
JSON
printf '%s\n' '{"agents": {"profile": "claude"}}' > "$BOX/idle/talos.pipeline.json"

# q.py <html-file> <verb> ...: read the page's markup, never its layout.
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
        return " ".join("".join(k if isinstance(k, str) else " " + k.text() + " "
                                for k in self.kids).split())
    def find(self, tag=None, **attrs):
        want = {k.replace("_", "-"): v for k, v in attrs.items()}
        return [n for n in self.walk() if n is not self and (tag is None or n.tag == tag)
                and all(n.attrs.get(k) == v for k, v in want.items())]
    def classes(self):
        return self.attrs.get("class", "").split()
    def has(self, name):
        return [n for n in self.walk() if n is not self and name in n.classes()]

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
    found = [n for n in root.walk() if n.attrs.get("id") == name]
    return found[0] if found else None

def first(node, cls):
    found = node.has(cls) if node else []
    return found[0].text() if found else ""

if verb == "tile":            # <name>: "<value>|<small>|<classes>" of one stat tile
    for n in root.find(data_tile=args[0]):
        small = [s.text() for s in n.find("small")]
        print("%s|%s|%s" % (" ".join(b.text() for b in n.find("b")), " ".join(small), " ".join(n.classes())))
elif verb == "cards":         # the fleet cards' slugs, in order
    for n in root.walk():
        if "data-project" in n.attrs and "card" in n.classes():
            print(n.attrs["data-project"])
elif verb == "card":          # <slug> <field>: one fact of a fleet card
    for n in root.walk():
        if n.attrs.get("data-project") != args[0] or "card" not in n.classes():
            continue
        what = args[1]
        if what == "state":
            print(n.attrs.get("data-state", ""))
        elif what in ("owner", "name", "now"):
            print(first(n, what))
        elif what == "pill":   # the state pill's word and classes
            pills = [p for p in n.has("state")]
            print("%s|%s" % (pills[0].text(), " ".join(pills[0].classes())) if pills else "")
        elif what == "nums":   # "<name>=<value>[!]" per number, ! when amber
            print(" ".join("%s=%s%s" % (x.attrs["data-num"], first(x, "v") or x.text(),
                                        "!" if "amber" in x.classes() else "")
                           for x in n.walk() if "data-num" in x.attrs))
        elif what == "provider":
            print(first(n, "provider"))
        elif what == "profile":
            print(first(n, "profile"))
        elif what == "links":  # "<text> <href>" of every link
            for a in n.find("a"):
                print("%s %s" % (a.text(), a.attrs.get("href", "")))
elif verb == "needs":         # every Needs-you row: "<head>|<date>|<title>|<href>"
    box = by_id("needs-list")
    for li in (box.find("li") if box else []):
        links = li.find("a")
        print("%s|%s|%s|%s" % (first(li, "head"), first(li, "date"), first(li, "title"),
                               links[0].attrs.get("href", "") if links else ""))
elif verb == "needs-all":     # the "All N blocked issues" line
    box = by_id("needs-all")
    print(box.text() if box else "")
elif verb == "summary":       # <field>: title, heading, where, differs, tile <name>, first
    box = by_id("summary")
    what = args[0]
    if what == "first":       # the ids of the first two sections of the main column
        mains = root.find("main")
        cards = [n for n in mains[0].walk() if n.tag in ("section", "div", "article")
                 and ("card" in n.classes() or n.attrs.get("id"))] if mains else []
        print(" ".join([n.attrs.get("id", "") for n in cards if n.tag == "section"][:2]))
    elif box is None:
        print("")
    elif what == "title":
        print(first(box, "title"))
    elif what == "heading":
        print(" ".join(h.text() for h in box.find("h2")))
    elif what == "where":
        print(first(box, "where"))
    elif what == "differs":
        print(" ".join(n.attrs["data-differs"] for n in box.walk() if "data-differs" in n.attrs))
    elif what == "unresolved":  # the roles the sentence names as not resolved
        print(" ".join(n.attrs["data-unresolved"] for n in box.walk() if "data-unresolved" in n.attrs))
    elif what == "sentence":
        print(" ".join(p.text() for p in box.find("p")))
    elif what == "tile":
        for n in box.find(data_summary=args[1]):
            print(" ".join(b.text() for b in n.find("b")))
elif verb == "stages":        # <field>: the Stages table
    table = by_id("stages")
    rows = [n for n in table.walk() if n.tag == "tr" and "data-role" in n.attrs] if table else []
    what = args[0]
    if what == "roles":
        print(" ".join(r.attrs["data-role"] for r in rows))
    elif what == "head":
        print("|".join(th.text() for th in table.find("th") if th.parent.tag == "tr"
                       and not th.parent.attrs.get("data-role")) if table else "")
    elif what == "switches":  # role=switch checkboxes per row
        for r in rows:
            sw = [i for i in r.find("input") if i.attrs.get("type") == "checkbox"
                  and i.attrs.get("role") == "switch"]
            print("%s %d" % (r.attrs["data-role"], len(sw)))
    elif what == "resting":   # every editor control a resting cell holds
        for r in rows:
            for c in r.find("td"):
                for n in c.walk():
                    if n is c:
                        continue
                    if "clear" in n.classes() or n.tag == "select" or n.tag == "textarea" \
                            or (n.tag == "button" and n.text() in ("×", "✕")) \
                            or (n.tag == "input" and n.attrs.get("role") != "switch"):
                        print("%s %s %s" % (r.attrs["data-role"], c.attrs.get("data-col", ""), n.tag))
    elif what == "cells":     # "<role>\t<col>\t<source>\t<visible src count>\t<src text>\t<dim text>\t<value text>"
        for r in rows:
            for c in r.find("td"):
                if "data-col" not in c.attrs:
                    continue
                srcs = [n for n in c.walk() if "src" in n.classes()]
                dim = [n.text() for n in c.walk() if "dim" in n.classes()]
                value = [n.text() for n in c.walk() if "value" in n.classes()]
                print("%s\t%s\t%s\t%d\t%s\t%s\t%s" % (r.attrs["data-role"], c.attrs["data-col"],
                                                      c.attrs.get("data-source", ""), len(srcs),
                                                      srcs[0].text() if srcs else "", "|".join(dim),
                                                      "|".join(value)))
    elif what == "layers":    # "<count of layer lists> <count hidden>"
        lists = [n for n in table.walk() if "layers" in n.classes()] if table else []
        print("%d %d" % (len(lists), sum(1 for n in lists if "hidden" in n.attrs)))
    elif what == "toggle":
        n = by_id("show-sources")
        print(n.text() if n else "")
elif verb == "groups":        # the side menu's groups, in order: "<data-group>|<text>|<href>"
    for n in root.walk():
        if "data-group" in n.attrs:
            print("%s|%s|%s" % (n.attrs["data-group"], n.text(), n.attrs.get("href", "")))
elif verb == "side":          # the text of every link in the side menu, in order
    for nav in root.find("nav"):
        if "side" in nav.classes():
            for a in nav.find("a"):
                print(a.text())
elif verb == "advanced":      # every key-table row inside #advanced
    box = by_id("advanced")
    for n in (box.walk() if box else []):
        if n.tag == "tr" and "data-key" in n.attrs:
            print(n.attrs["data-key"])
elif verb == "brand":         # the header's mark and name
    for n in root.walk():
        if "brand" in n.classes():
            print("%s|%d" % (n.text(), len(n.find("svg"))))
elif verb == "switcher":      # the project switcher's first entry: "<text>|<href>"
    for d in root.find("details"):
        if "picker" in d.classes():
            links = [a for a in d.find("a")]
            print("%s|%s" % (links[0].text(), links[0].attrs.get("href", "")) if links else "")
            print("button=%d" % len(d.find("summary")))
elif verb == "tabs":          # "<data-tab>|<href>|<aria-current>" per header tab
    for header in root.find("header"):
        for a in header.find("a"):
            if "data-tab" in a.attrs:
                print("%s|%s|%s" % (a.attrs["data-tab"], a.attrs.get("href", ""), a.attrs.get("aria-current", "")))
elif verb == "savesto":       # "<option text>" per option of #saves-to, then its neighbour
    box = by_id("saves-to")
    if box is not None:
        for o in box.find("option"):
            print("%s|%s" % (o.attrs.get("value", ""), o.text()))
        header = box
        while header.parent and header.tag != "header":
            header = header.parent
        print("in-header=%s themes=%d" % (header.tag == "header", len(header.find(id="ui-themes"))))
elif verb == "savebar":       # "<hidden?>|<save classes>|<discard?>"
    bar = by_id("savebar")
    if bar is None:
        print("absent")
    else:
        save = [n for n in bar.walk() if n.attrs.get("id") == "save"]
        discard = [n for n in bar.walk() if n.attrs.get("id") == "discard"]
        print("%s|%s|%d" % ("hidden" if "hidden" in bar.attrs else "shown",
                            " ".join(save[0].classes()) if save else "-", len(discard)))
elif verb == "attr":          # <id> <attr>
    n = by_id(args[0])
    print(n.attrs.get(args[1], "") if n else "")
PY
q() { python3 -I "$BOX/q.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
# start <name> [talos-script]: run the server in the widget checkout, wait for
# its first line. Sets SRV_PID, SRV_OUT, BASE, PORT, TOKEN.
start() {
  local script="${2:-$TALOS}"
  SRV_OUT="$BOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$script" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$BOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 20 started
  local url hostport
  url="$(sed -n 's/^settings=//p' "$SRV_OUT")"
  hostport="${url#*://}"; hostport="${hostport%%/*}"
  BASE="http://$hostport"
  PORT="${hostport##*:}"
  TOKEN="${url##*\?t=}"
}
stop() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 30 --noproxy '*' "$@"; }
page() { : > "$2"; req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; }

# A copied scripts tree whose pipeline-agent.sh records the roles each call
# asks about, then execs the ORIGINAL script: the Stages rows must be exactly
# the roles the render passed (AC4).
COPY="$BOX/scripts-copy"
cp -R "$TALOS_ROOT/scripts" "$COPY" || exit 1
# $BOX/resolve.mode makes --resolve-roles fail ("fail") or leave one role
# unresolved ("drop <role>": that role's record gets exit code 1), for AC3's
# "the resolver did not answer" cases.
cat > "$COPY/pipeline-agent.sh" <<WRAP || exit 1
#!/usr/bin/env bash
if [ "\${1:-}" = "--resolve-roles" ]; then
  shift; printf '%s\n' "\$*" > "$BOX/resolve-roles.args"; set -- --resolve-roles "\$@"
  read -r mode drop 2>/dev/null < "$BOX/resolve.mode" || mode=""
  case "\$mode" in
    fail) exit 3 ;;
    drop) bash "$AGENT_SH" "\$@" | python3 -I "$BOX/drop.py" "\$drop"; exit "\${PIPESTATUS[0]}" ;;
  esac
fi
exec bash "$AGENT_SH" "\$@"
WRAP
cat > "$BOX/drop.py" <<'PY'
import sys
recs = sys.stdin.buffer.read().split(b"\0")
for i in range(0, len(recs) - 4, 5):
    if recs[i] == sys.argv[1].encode():
        recs[i + 1] = b"1"
sys.stdout.buffer.write(b"\0".join(recs))
PY

# The registry the fleet reads: four projects. Written once the server is up:
# the launcher re-renders this checkout's map (and its registry entry) before
# it starts the server, and the fleet re-reads index.json on every request:
# widget is running and has two
# blocked issues; old's state is 10 days old (Stale); idle last ran on 6 Dec
# and has a blocked issue with no date; both is running AND stale (Running wins).
write_registry() {
python3 -I - "$GHOME/maps/index.json" "$BOX" <<'PY' || exit 1
import json, sys
path, box = sys.argv[1], sys.argv[2]
def entry(name, going, lanes, tiles, needs, state_read, updated, provider="github", **run):
    return {"root": "%s/%s" % (box, name), "file": "acme-%s.html" % name, "provider": provider,
            "tiles": dict(tiles, queued=0), "needs": needs, "state_read": state_read,
            "updated": updated, "line": "x", "run": dict({"going": going, "lanes": lanes}, **run)}
def need(issue, since, title):
    return {"issue": issue, "title": title, "since": since, "kind": "blocked", "why": "w", "next": "n",
            "url": "https://github.com/acme/x/issues/%d" % issue}
reg = {
    "acme/widget": entry("widget", True, 3, {"needs": 2, "in_flight": 3, "merged_7d": 4, "tokens_7d": 1500000},
                         [need(12, "2026-12-01T09:00:00Z", "Widget twelve"), need(14, "2026-12-05T09:00:00Z", "Widget fourteen")],
                         "2026-12-07T10:00:00Z", "2026-12-07T10:00:00Z", role="developer", issue=12),
    "acme/old": entry("old", False, 0, {"needs": 0, "in_flight": 0, "merged_7d": 1, "tokens_7d": None}, [],
                      "2026-11-27T08:00:00Z", "2026-11-27T08:00:00Z", provider="gitlab"),
    "acme/idle": entry("idle", False, 0, {"needs": 1, "in_flight": 0, "merged_7d": 2, "tokens_7d": 330000000},
                       [need(3, "", "Idle three")], "2026-12-06T18:00:00Z", "2026-12-06T18:00:00Z"),
    "acme/both": entry("both", True, 2, {"needs": 1, "in_flight": 1, "merged_7d": 0, "tokens_7d": 12000},
                       [need(7, "2026-11-20T09:00:00Z", "Both seven")], "2026-11-20T09:00:00Z",
                       "2026-12-07T11:00:00Z", role="qa", issue=9),
}
json.dump(reg, open(path, "w"), indent=1)
PY
}

start main "$COPY/talos.sh"
write_registry
FLEET="$BOX/fleet.html"
PROJ="$BOX/project.html"
GLOB="$BOX/global.html"
page / "$FLEET"
page /global "$GLOB"
: > "$BOX/resolve-roles.args"
page /project/acme/widget "$PROJ"
PASSED_ROLES="$(cat "$BOX/resolve-roles.args")"
page /style.css "$BOX/style.css"

# ── AC1: the fleet's tiles, cards and Needs-you list ─────────────────────────
assert_eq "2" "$(q "$FLEET" tile running | cut -d'|' -f1)" "AC1 Running now counts the entries with run.going"
assert_eq "5 lanes" "$(q "$FLEET" tile running | cut -d'|' -f2)" "AC1 Running now shows their lane total (3 + 2)"
assert_eq "4" "$(q "$FLEET" tile needs | cut -d'|' -f1)" "AC1 Needs you is the sum of tiles.needs"
assert_contains "$(q "$FLEET" tile needs | cut -d'|' -f3)" "amber" "AC1 the Needs-you tile is amber above 0"
assert_eq "7" "$(q "$FLEET" tile merged | cut -d'|' -f1)" "AC1 Merged, last 7 days is the sum of tiles.merged_7d"
assert_eq "332M" "$(q "$FLEET" tile tokens | cut -d'|' -f1)" \
  "AC1 Tokens, last 7 days sums tiles.tokens_7d (null counts 0) in short form"
SHORT="$(python3 -I -B -c 'import sys; sys.path.insert(0, sys.argv[1]); import talos_settings_projects as p
print(" ".join(p.short_count(n) for n in (999, 1000, 1500000, 12000, 330000000, 2000000, 9990, 2500000000)))' \
  "$TALOS_ROOT/scripts" 2>&1)"
assert_eq "999 1K 1.5M 12K 330M 2M 10K 2.5B" "$SHORT" \
  "AC1 the short form: as is below 1000, else K/M/B with one decimal only below 10 and not whole"
assert_eq "acme/both acme/widget acme/idle acme/old" "$(q "$FLEET" cards | tr '\n' ' ' | sed 's/ $//')" \
  "AC1 one card per index.json project, newest first"
assert_eq "acme" "$(q "$FLEET" card acme/widget owner)" "AC1 the card shows the owner"
assert_eq "widget" "$(q "$FLEET" card acme/widget name)" "AC1 the card shows the repo name"
assert_eq "merged=4 flight=3 needs=2! tokens=1.5M" "$(q "$FLEET" card acme/widget nums)" \
  "AC1 the card's four numbers, Needs you amber above 0"
assert_eq "merged=1 flight=0 needs=0 tokens=–" "$(q "$FLEET" card acme/old nums)" \
  "AC1 no amber at 0, and no tokens recorded reads a dash"
assert_eq "github" "$(q "$FLEET" card acme/widget provider)" "AC1 the provider pill"
assert_eq "gitlab" "$(q "$FLEET" card acme/old provider)" "AC1 the provider pill follows the entry"
assert_eq "claude" "$(q "$FLEET" card acme/idle profile)" "AC1 the profile pill is the project file's agents.profile"
assert_eq "" "$(q "$FLEET" card acme/widget profile)" "AC1 no profile pill when the project file names none"
LINKS="$(q "$FLEET" card acme/widget links)"
assert_contains "$LINKS" "Dashboard /map/acme-widget.html" "AC1 the card links the project's dashboard"
assert_contains "$LINKS" "Settings /project/acme/widget" "AC1 the card links the project's settings"
assert_eq "acme/both · #7|20 Nov|Both seven|https://github.com/acme/x/issues/7
acme/widget · #12|1 Dec|Widget twelve|https://github.com/acme/x/issues/12
acme/widget · #14|5 Dec|Widget fourteen|https://github.com/acme/x/issues/14
acme/idle · #3||Idle three|https://github.com/acme/x/issues/3" "$(q "$FLEET" needs)" \
  "AC1 the Needs-you list holds every needs row, oldest first, an empty since last"
assert_eq "All 4 blocked issues" "$(q "$FLEET" needs-all)" "AC1 the list ends with All N blocked issues, N the tile total"

# ── AC2: Running wins, else Stale, else Idle ─────────────────────────────────
assert_eq "running" "$(q "$FLEET" card acme/widget state)" "AC2 a live run is Running"
assert_eq "developer on #12 · 3 lanes" "$(q "$FLEET" card acme/widget now)" \
  "AC2 a running card's now line is its role, issue and lane count"
assert_contains "$(q "$FLEET" card acme/widget pill)" "Running|" "AC2 the Running pill"
assert_contains "$(q "$FLEET" card acme/widget pill)" "green" "AC2 the Running pill is green"
assert_eq "stale" "$(q "$FLEET" card acme/old state)" "AC2 a state read more than 7 days before now is Stale"
assert_eq "No state read since 27 Nov" "$(q "$FLEET" card acme/old now)" "AC2 the Stale now line names the date"
assert_contains "$(q "$FLEET" card acme/old pill)" "amber" "AC2 the Stale pill is amber"
assert_eq "idle" "$(q "$FLEET" card acme/idle state)" "AC2 otherwise the card is Idle"
assert_eq "Last run 6 Dec" "$(q "$FLEET" card acme/idle now)" "AC2 the Idle now line is the entry's updated date"
assert_contains "$(q "$FLEET" card acme/idle pill)" "grey" "AC2 the Idle pill is grey"
assert_eq "running" "$(q "$FLEET" card acme/both state)" "AC2 Running wins over Stale"
assert_eq "qa on #9 · 2 lanes" "$(q "$FLEET" card acme/both now)" "AC2 the winner's now line is the run's"

# ── AC3: What runs in this project ───────────────────────────────────────────
show_exact() { ( cd "$REPO" && bash "$CFG_SH" --show "$1" 2>/dev/null ) | awk -F'\t' -v k="$1" -v n="$2" '$1==k{print $n}'; }
PROFILE="$(show_exact agents.profile 2)"
MODEL="$(show_exact agents.model 2)"
RUNNER="$(show_exact agents.runner 2)"
assert_eq "local|qwen3.8|user-project" "$PROFILE|$MODEL|$(show_exact agents.profile 3)" \
  "AC3 fixture: --show reports profile local, model qwen3.8, chosen in the user file's projects layer"
assert_eq "part-settings-hero part-facts" "$(q "$PROJ" summary first)" \
  "AC3 the page opens with its title and What runs in this project (#1359: the deck's fact cards)"
assert_eq "What runs in this project" "$(q "$PROJ" summary title)" "AC3 the summary's title"
assert_eq "$PROFILE profile, on $MODEL" "$(q "$PROJ" summary heading)" \
  "AC3 the heading names the profile and model --show reports"
# The roles whose resolved model or runner differ from agents.model / agents.runner.
( cd "$REPO" && bash "$AGENT_SH" --resolve-roles validator pm developer qa reviewer security adversarial docs planner designer ) \
  > "$BOX/roles.bin" 2>/dev/null
WANT_DIFF="$(python3 -I - "$BOX/roles.bin" "$MODEL" "$RUNNER" <<'PY'
import re, sys
recs = open(sys.argv[1], "rb").read().decode("utf-8", "replace").split("\0")
field = lambda line, n: (re.search(r"(?:^| )%s=(\S*)" % n, line) or [None, ""])[1]
out = []
for i in range(0, len(recs) - 4, 5):
    role, rc, line = recs[i:i + 3]
    if role and rc == "0" and (field(line, "model") != sys.argv[2] or field(line, "runner") != sys.argv[3]):
        out.append(role)
print(" ".join(out))
PY
)"
assert_eq "adversarial" "$WANT_DIFF" "AC3 fixture: --resolve-roles has exactly one role off the profile"
assert_eq "$WANT_DIFF" "$(q "$PROJ" summary differs)" "AC3 the sentence names every role that differs and no other"
assert_contains "$(q "$PROJ" summary where)" "your user file for this project" \
  "AC3 the sentence says where the profile was chosen"
assert_eq "8 / 10" "$(q "$PROJ" summary tile stages)" "AC3 the stages-on tile"
assert_eq "200000" "$(q "$PROJ" summary tile context)" "AC3 the context window tile"
assert_eq "trunk" "$(q "$PROJ" summary tile base)" "AC3 the base branch tile"
cp "$PFILE" "$BOX/pfile.keep"
cp "$GFILE" "$BOX/gfile.keep"
printf '%s\n' '{"agents": {"model": "haiku"}}' > "$GFILE"
page /project/acme/widget "$BOX/noprofile.html"
assert_eq "No profile, on haiku" "$(q "$BOX/noprofile.html" summary heading)" "AC3 with no profile in effect: No profile, on <model>"
cp "$BOX/gfile.keep" "$GFILE"
assert_contains "$(q "$PROJ" summary sentence)" "Every stage runs on $RUNNER with $MODEL, except adversarial on " \
  "AC3 every role resolved: the sentence states the profile's runner and model, with its exceptions"
# A role the resolver could not resolve is named as not known, never folded
# into "every stage runs on ..." (#1238: a failed resolver is not an answer).
echo "drop adversarial" > "$BOX/resolve.mode"
page /project/acme/widget "$BOX/dropped.html"
assert_eq "" "$(q "$BOX/dropped.html" summary differs)" "AC3 fixture: the unresolved role is not counted as differing"
assert_eq "adversarial" "$(q "$BOX/dropped.html" summary unresolved)" "AC3 the sentence names the role the resolver could not resolve"
assert_not_contains "$(q "$BOX/dropped.html" summary sentence)" "Every stage runs on" \
  "AC3 with a role unresolved the sentence does not claim every stage runs on the profile"
echo "fail" > "$BOX/resolve.mode"
page /project/acme/widget "$BOX/unresolved.html"
assert_contains "$(q "$BOX/unresolved.html" summary sentence)" "not known" \
  "AC3 with the role resolver failed the sentence says the stages are not known"
assert_not_contains "$(q "$BOX/unresolved.html" summary sentence)" "runs on" \
  "AC3 with the role resolver failed the sentence states no runner"
rm -f "$BOX/resolve.mode"

# ── AC4: the Stages table ────────────────────────────────────────────────────
assert_eq "validator pm developer qa reviewer security adversarial docs planner designer" "$PASSED_ROLES" \
  "AC4 fixture: the render passed the ten roles to --resolve-roles"
assert_eq "$PASSED_ROLES" "$(q "$PROJ" stages roles)" "AC4 one Stages row per role the render passes to --resolve-roles"
assert_eq "Stage|On|Model|Runner|Effort|Timeout" "$(q "$PROJ" stages head)" "AC4 the Stages columns"
assert_eq "" "$(q "$PROJ" stages switches | awk '$2 != 1')" "AC4 every row's On cell is one role=switch checkbox"
assert_eq "" "$(q "$PROJ" stages resting)" "AC4 no resting cell holds a clear button, a select or another input"
q "$PROJ" stages cells > "$BOX/cells.tsv"
assert_eq "yes" "$([ "$(grep -c . "$BOX/cells.tsv")" -ge 45 ] && echo yes)" "AC4 fixture: the table has its cells"
assert_eq "" "$(awk -F'\t' '$3 == "default" && $4 != 0' "$BOX/cells.tsv")" "AC4 a value at its default shows no source line"
assert_eq "" "$(awk -F'\t' '$3 != "default" && $4 != 1' "$BOX/cells.tsv")" "AC4 a value set elsewhere shows exactly one"
assert_eq "profile local" "$(awk -F'\t' '$1 == "adversarial" && $2 == "model" {print $5}' "$BOX/cells.tsv")" \
  "AC4 the one source line names the layer briefly (profile local)"
assert_eq "default" "$(awk -F'\t' '$1 == "qa" && $2 == "effort" {print $6}' "$BOX/cells.tsv")" "AC4 an unset Effort reads a dimmed default"
# An unset timeout is still a limit: the page shows the seconds the stage
# wrapper applies (_talos_stage_timeout), undimmed, credited to the default.
for role in qa developer; do
  limit="$(SCRIPT_DIR="$TALOS_ROOT/scripts"; . "$SCRIPT_DIR/pipeline-cfg-cache.sh"; _talos_stage_timeout "$role")" || exit 1
  assert_eq "default|0||$limit" \
    "$(awk -F'\t' -v r="$role" '$1 == r && $2 == "timeout" {print $3 "|" $4 "|" $6 "|" $7}' "$BOX/cells.tsv")" \
    "AC4 an unset Timeout reads the limit in effect, not dimmed, with no source line ($role)"
done
LAYERS="$(q "$PROJ" stages layers)"
assert_eq "yes" "$([ "${LAYERS% *}" -gt 0 ] && [ "${LAYERS% *}" = "${LAYERS#* }" ] && echo yes)" \
  "AC4 every full layer list is hidden at rest ($LAYERS)"
assert_eq "Show sources" "$(q "$PROJ" stages toggle)" "AC4 a Show sources toggle reveals them"

# ── AC6: the side menu ───────────────────────────────────────────────────────
WANT_GROUPS="What runs here
Profiles
Agents & models
Pipeline
Review gates
Verify & tests
Merge & CI
Board & issues
Notifications
Limits & spend
Observers
Skills
Advanced
Raw JSON"
for P in "$PROJ" "$GLOB"; do
  assert_eq "$WANT_GROUPS" "$(q "$P" groups | cut -d'|' -f2 | sed 's/ [0-9]*$//')" \
    "AC6 the side menu's groups, Advanced and Raw JSON last ($(basename "$P"))"
  # Only those (#1359 adds the deck's four parts): no per-section sub-links (the raw keys with their counts).
  assert_eq "$WANT_GROUPS" "$(q "$P" side | sed 's/ [0-9]*$//')" \
    "AC6 the side menu holds exactly the deck's parts, the eight group links, Advanced and Raw JSON ($(basename "$P"))"
done
. "$TALOS_ROOT/scripts/pipeline-defaults.sh"
printf '%s' "$_TALOS_DEFAULTS_TSV" | grep . > "$BOX/table.tsv"
# A user-scoped key (#1296) is one choice per machine: the global page only. A
# map row (projects.*, dashboard.remote #1583) is structural: no control.
awk -F'\t' '$2 != "map" && $1 !~ /^agents\.roles\.\*\./ && $6 != "user" {print $1}' "$BOX/table.tsv" | sort -u > "$BOX/want.keys"
q "$PROJ" advanced | sort -u > "$BOX/adv.keys"
assert_eq "" "$(comm -23 "$BOX/want.keys" "$BOX/adv.keys")" "AC6 Advanced lists every key the old tables listed (project page)"
assert_eq "" "$(grep -E '^(projects\.|agents\.roles\.)' "$BOX/adv.keys")" "AC6 Advanced leaves out projects.* and the per-role rows"
awk -F'\t' '$2 != "map" && $1 !~ /^agents\.roles\.\*\./ && $6 != "repo" {print $1}' "$BOX/table.tsv" | sort -u > "$BOX/want.gkeys"
assert_eq "" "$(comm -23 "$BOX/want.gkeys" <(q "$GLOB" advanced | sort -u))" "AC6 Advanced lists every key on the global page too"
python3 -I - "$BOX/style.css" > "$BOX/sticky.txt" <<'PY'
import re, sys
css = open(sys.argv[1], encoding="utf-8").read()
for sel, body in re.findall(r"([^{}]+)\{([^{}]*)\}", css):
    if re.search(r"(^|[\s,>])(nav|\.side)\b", sel) and "sticky" in body:
        print(sel.strip())
PY
assert_eq "" "$(cat "$BOX/sticky.txt")" "AC6 the stylesheet gives the side menu no position: sticky"
assert_contains "$(cat "$BOX/style.css")" ".layout{flex-direction:column" "AC6 the side menu stacks on narrow screens"

# ── AC7: the shared header ───────────────────────────────────────────────────
for P in "$FLEET" "$GLOB" "$PROJ"; do
  assert_eq "Talos|1" "$(q "$P" brand)" "AC7 the header has the Talos mark and name ($(basename "$P"))"
  assert_eq "All projects|/
button=1" "$(q "$P" switcher)" "AC7 the project switcher's first entry is All projects, linking / ($(basename "$P"))"
done
assert_eq "fleet|/|page
global|/global|" "$(q "$FLEET" tabs)" "AC7 the fleet page's tabs: Fleet (current) and Global settings"
assert_eq "fleet|/|
global|/global|page" "$(q "$GLOB" tabs)" "AC7 the global page's tabs: Global settings current"
assert_eq "dashboard|/map/acme-widget.html|
settings|/project/acme/widget|page" "$(q "$PROJ" tabs)" "AC7 a project page's tabs: Dashboard and Settings (current)"
assert_eq "repo|this project, committed
me|me, in this project
all|me, everywhere
in-header=True themes=1" "$(q "$PROJ" savesto)" "AC7 the project page's Saves to picker, beside the theme switch"
assert_eq "" "$(q "$FLEET" savesto)" "AC7 the fleet page has no Saves to picker"
# A map page written by talos-map.py: the same tabs, no gear, no Global settings link.
MH="$BOX/map-home"; SD="$BOX/state"
mkdir -p "$MH" "$SD" || exit 1
printf '%s\n' '{"event":"merged","role":"orchestrator","issue":5,"pr":50,"ts":"2026-01-01T00:00:00Z"}' > "$SD/events.jsonl"
printf '%s\n' '{"ts":"2026-01-01T00:00:00Z","run":{},"collect":{}}' > "$SD/state.json"
echo "git@github.com:acme/widget.git" | python3 -I "$MAPPY" --events "$SD/events.jsonl" --state "$SD/state.json" \
  --home "$MH" --provider github --repo acme/widget > "$BOX/map.out" 2> "$BOX/map.err"
MAP="$MH/maps/acme-widget.html"
assert_eq "dashboard|/map/acme-widget.html|page
settings|/project/acme/widget|" "$(q "$MAP" tabs)" "AC7 the map page carries the Dashboard (current) and Settings tabs"
assert_not_contains "$(cat "$MAP")" 'class="dd-btn gear"' "AC7 the map page's gear button is gone"
assert_not_contains "$(cat "$MAP")" '>Global settings</a>' "AC7 the map page's Global settings button is gone"

# ── AC8: every text colour keeps 4.5:1 in both themes ────────────────────────
# Computed from the token blocks the pages ship, not from screenshots: every
# token a stylesheet uses as a text colour (color:var(--x)) against every
# surface it can sit on (the page and panel tokens, its own --x-bg pill
# background where one exists, composited when translucent), in the light
# block and the dark block. Every rule that sets a text colour together with
# its own background is checked as that pair too, literal colours included
# (`color:#fff` on `background:var(--fail)`, `.btn.primary`), and a literal
# text colour with no background of its own against every surface. The
# screenshots at 1440 and 390 px stay prose.
cat > "$BOX/contrast.py" <<'TALOS_PY_c7RnW2xQ9dJe'
import re, sys

def tokens(block):
    return dict(re.findall(r"--([\w-]+):([^;{}]+)", block))

def rgba(v):
    v = v.strip()
    if re.fullmatch(r"#[0-9a-fA-F]{3}", v):
        v = "#" + "".join(c * 2 for c in v[1:])
    m = re.fullmatch(r"#([0-9a-fA-F]{6})", v)
    if m:
        h = m.group(1)
        return tuple(int(h[i:i + 2], 16) / 255 for i in (0, 2, 4)) + (1.0,)
    m = re.fullmatch(r"rgba\(([\d.]+),([\d.]+),([\d.]+),([\d.]+)\)", v.replace(" ", ""))
    if m:
        r, g, b, a = (float(x) for x in m.groups())
        return (r / 255, g / 255, b / 255, a)
    return None

def over(top, base):
    a = top[3]
    return tuple(top[i] * a + base[i] * (1 - a) for i in range(3)) + (1.0,)

def lum(c):
    f = lambda x: x / 12.92 if x <= 0.03928 else ((x + 0.055) / 1.055) ** 2.4
    return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2])

def ratio(a, b):
    la, lb = lum(a), lum(b)
    return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)

SURFACES = ("bg", "bg-2", "panel", "panel-2", "raised", "todo-bg")
css = "".join(open(p, encoding="utf-8").read() for p in sys.argv[1:])
light = tokens(re.search(r":root\{([^{}]*)\}", css).group(1))
dark = tokens(re.search(r':root\[data-theme="dark"\]\{([^{}]*)\}', css).group(1))
text = sorted(set(re.findall(r"(?<![-\w])color:var\(--([\w-]+)\)", css)))
if not text:
    print("no text tokens found")
for theme, t in (("light", light), ("dark", dark)):
    for fg in text:
        if fg not in t:  # a colour no theme defines: the browser drops the rule
            print("%s --%s is used as a text colour but not defined" % (theme, fg))
            continue
        if fg == "bg":  # the toast: --bg text on an --ink pill
            pairs = [("ink", rgba(t["ink"]))]
        else:
            pairs = [(s, rgba(t[s])) for s in SURFACES]
            own = fg[:-4] if fg.endswith("-ink") else fg
            if own + "-bg" in t:
                pairs += [(own + "-bg/" + s, over(rgba(t[own + "-bg"]), rgba(t[s]))) for s in ("panel", "bg")]
        col = rgba(t[fg])
        for name, bg in pairs:
            r = ratio(col, bg)
            if r < 4.5:
                print("%s --%s %s on --%s: %.2f:1" % (theme, fg, t[fg], name, r))

# Rule pairs: a rule's own text colour on its own background, literal or token.
def value(v, t):
    v = v.strip()
    m = re.fullmatch(r"var\(--([\w-]+)\)", v)
    if m:
        return rgba(t.get(m.group(1), "")) if m.group(1) in t else None
    return rgba(v)

def decl(body, prop):
    m = re.search(r"(?<![-\w])%s:([^;]+)" % prop, body)
    return m.group(1).strip() if m else None

for sel, body in re.findall(r"([^{}]+)\{([^{}]*)\}", css):
    sel = sel.strip()
    if sel.startswith(":root"):
        continue
    fg_v = decl(body, "color")
    if not fg_v:
        continue
    bg_v = decl(body, "background-color") or decl(body, "background")
    if fg_v.startswith("var(") and not bg_v:
        continue  # a token on the page's surfaces: the token check above
    for theme, t in (("light", light), ("dark", dark)):
        col = value(fg_v, t)
        if col is None:
            continue
        if bg_v and value(bg_v, t) is not None:
            bg = value(bg_v, t)
            pairs = [(bg_v, bg)] if bg[3] == 1.0 else \
                [("%s/--%s" % (bg_v, s), over(bg, rgba(t[s]))) for s in ("panel", "bg")]
        elif bg_v:
            continue  # a gradient or image: no single colour to judge
        else:
            pairs = [("--" + s, rgba(t[s])) for s in SURFACES]
        for name, bg in pairs:
            r = ratio(col, bg)
            if r < 4.5:
                print("%s %s %s on %s: %.2f:1" % (theme, sel, fg_v, name, r))
TALOS_PY_c7RnW2xQ9dJe
python3 -I "$BOX/contrast.py" "$BOX/style.css" "$MAP" > "$BOX/contrast.txt" 2>&1
assert_eq "" "$(cat "$BOX/contrast.txt")" "AC8 every text colour token is at least 4.5:1 on its surfaces, light and dark"
# Positive control: the check fails on the --faint the PR shipped at first.
sed 's/--faint:#[0-9a-fA-F]\{6\}/--faint:#9aa0b0/' "$BOX/style.css" > "$BOX/style.mutated.css"
assert_contains "$(python3 -I "$BOX/contrast.py" "$BOX/style.mutated.css" 2>&1)" "light --faint #9aa0b0 on --panel: 2.62:1" "AC8 the contrast check catches a --faint under 4.5:1"
# Positive control: the check fails on the white-on---fail .gate badge this PR
# shipped at first (a literal text colour on a token background).
sed 's/\.gate{background:var(--fail-bg);color:var(--fail)/.gate{background:var(--fail);color:#fff/' "$BOX/style.css" > "$BOX/style.gate.css"
assert_contains "$(python3 -I "$BOX/contrast.py" "$BOX/style.gate.css" 2>&1)" "dark .gate #fff on var(--fail): 2.72:1" "AC8 the contrast check catches a literal #fff on a --fail background"
# Positive control: a text token no theme defines is a finding, not a crash
# that hides every later one.
sed 's/\.error{color:var(--fail)}/.error{color:var(--nope)}/' "$BOX/style.css" > "$BOX/style.undefined.css"
assert_contains "$(python3 -I "$BOX/contrast.py" "$BOX/style.undefined.css" 2>&1)" "light --nope is used as a text colour but not defined" "AC8 the contrast check catches a text token no theme defines"
# The unlinked header tab is shown in a text token, not dimmed by opacity
# (opacity would bring --muted under 4.5:1, where the token check cannot see it).
assert_not_contains "$(grep -o '\.tabs span\.tab{[^}]*}' "$BOX/style.css")" "opacity" "AC8 the unlinked header tab keeps a 4.5:1 text colour, no opacity"
assert_contains "$(cat "$BOX/style.css")" ".tabs span.tab{color:var(--faint)" "AC8 the unlinked header tab uses the --faint text token"

# ── AC8: no element outside a table scroller is wider than a 390 px viewport ─
# No browser here, so the width each element needs is read from the served
# markup and stylesheet as a 390 px viewport applies them (rules under a
# max-width media query of 390 px or more included): a form control's
# intrinsic width (an input's size, a select's longest option), a fixed or
# minimum width in px/vw, a grid's fixed tracks and gaps. That need is held
# against the viewport less every ancestor's horizontal padding. Only a box
# that scrolls a table in its own box (overflow-x auto/scroll holding a
# <table>) excuses what it holds; `main` never does, so its overflow-x:auto
# cannot hide a page that is wider than the screen.
cat > "$BOX/layout.py" <<'TALOS_PY_k3Vq8LrTz5Wn'
import re, sys
from html.parser import HTMLParser

VW = 390.0
CHAR = 7.0  # px per character of a form control's default 13.33px font
VOID = ("meta", "link", "br", "input", "hr", "img", "source", "wbr", "col")

class Node:
    def __init__(self, tag, attrs, parent):
        self.tag, self.attrs, self.parent, self.kids = tag, attrs, parent, []
    def walk(self):
        yield self
        for k in self.kids:
            if isinstance(k, Node):
                yield from k.walk()
    def text(self):
        return " ".join("".join(k if isinstance(k, str) else " " + k.text() + " "
                                for k in self.kids).split())
    def classes(self):
        return self.attrs.get("class", "").split()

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

def media_applies(prelude):
    if re.search(r"\bprint\b", prelude):
        return False
    for kind, n in re.findall(r"\((max|min)-width:\s*([\d.]+)px\)", prelude):
        if (kind == "max" and VW > float(n)) or (kind == "min" and VW < float(n)):
            return False
    return True

def rules(css):
    """(selector, body) of every rule a 390 px viewport applies, in order."""
    css = re.sub(r"/\*.*?\*/", "", css, flags=re.S)
    out = []
    def scan(text, on):
        pos = 0
        while True:
            brace = text.find("{", pos)
            if brace < 0:
                return
            prelude = text[pos:brace].strip()
            if prelude.startswith("@"):
                depth, end = 1, brace + 1
                while depth and end < len(text):
                    depth += {"{": 1, "}": -1}.get(text[end], 0)
                    end += 1
                if prelude.startswith("@media"):
                    scan(text[brace + 1:end - 1], on and media_applies(prelude))
                pos = end
                continue
            end = text.find("}", brace)
            if on:
                for sel in prelude.split(","):
                    out.append((sel.strip(), text[brace + 1:end]))
            pos = end + 1
    scan(css, True)
    return out

def compile_sel(sel):
    """[(compound, combinator)] right-most last, or None when unsupported
    (a pseudo-class or a sibling combinator: not the resting layout)."""
    if ":" in sel or not sel:
        return None
    parts, comb = [], " "
    for tok in re.findall(r"[>+~]|[^\s>+~]+", sel):
        if tok in "+~":
            return None
        if tok == ">":
            comb = ">"
            continue
        m = re.fullmatch(r"(\*|[a-zA-Z][\w-]*)?((?:[#.][\w-]+|\[[^\]]+\])*)", tok)
        if not m:
            return None
        tests = []
        for piece in re.findall(r"[#.][\w-]+|\[[^\]]+\]", m.group(2)):
            if piece[0] == "[":
                a = re.fullmatch(r"\[([\w-]+)(?:=\"?([^\"\]]*)\"?)?\]", piece)
                if not a:
                    return None
                tests.append(("attr", a.group(1), a.group(2)))
            else:
                tests.append((piece[0], piece[1:], None))
        parts.append(((m.group(1) or "*").lower(), tests, comb))
        comb = " "
    return parts or None

def spec(parts):
    ids = sum(1 for _, t, _ in parts for k, _, _ in t if k == "#")
    cls = sum(1 for _, t, _ in parts for k, _, _ in t if k != "#")
    return (ids, cls, sum(1 for tag, _, _ in parts if tag != "*"))

def one(node, compound):
    tag, tests, _ = compound
    if node.tag == "root" or (tag != "*" and node.tag != tag):
        return False
    for kind, name, value in tests:
        if kind == "#" and node.attrs.get("id") != name:
            return False
        if kind == "." and name not in node.classes():
            return False
        if kind == "attr" and (name not in node.attrs or (value is not None and node.attrs[name] != value)):
            return False
    return True

def matches(node, parts, i):
    if not one(node, parts[i]):
        return False
    if i == 0:
        return True
    up = node.parent
    if parts[i][2] == ">":
        return up is not None and matches(up, parts, i - 1)
    while up is not None:
        if matches(up, parts, i - 1):
            return True
        up = up.parent
    return False

def px(v):
    """A length in px at a 390 px viewport, or None when it depends on the
    parent (%, auto, calc) and so cannot by itself overflow."""
    v = re.sub(r"env\([^,()]*,\s*([^()]*)\)", r"\1", (v or "").replace("!important", "").strip())
    if v == "0":
        return 0.0
    m = re.fullmatch(r"(-?[\d.]+)(px|vw|em|rem)", v)
    if m:
        n = float(m.group(1))
        return {"px": n, "vw": n * VW / 100, "em": n * 13.5, "rem": n * 13.5}[m.group(2)]
    m = re.fullmatch(r"(min|max)\((.*)\)", v)
    if m:
        vals = [px(a) for a in split_top(m.group(2))]
        if None in vals:
            return None
        return min(vals) if m.group(1) == "min" else max(vals)
    return None

def split_top(text, sep=","):
    out, depth, cur = [], 0, ""
    for ch in text:
        depth += {"(": 1, ")": -1}.get(ch, 0)
        if ch == sep and depth == 0:
            out.append(cur)
            cur = ""
        else:
            cur += ch
    return out + [cur]

def tracks(value, gap):
    """The least width a grid-template-columns can take: its fixed tracks and gaps."""
    total, count = 0.0, 0
    for tok in re.findall(r"repeat\([^()]*(?:\([^()]*\)[^()]*)*\)|minmax\([^()]*\)|\S+", value):
        m = re.fullmatch(r"repeat\((\w[\w-]*),(.*)\)", tok.replace(" ", ""))
        n, track = (1, tok) if not m else ((int(m.group(1)) if m.group(1).isdigit() else 1), m.group(2))
        mm = re.fullmatch(r"minmax\(([^,]*),(.*)\)", track.replace(" ", ""))
        least = px(mm.group(1)) if mm else px(track)
        total += n * (least or 0.0)
        count += n
    return total + max(count - 1, 0) * gap

def main():
    css = open(sys.argv[1], encoding="utf-8").read()
    tree = Tree()
    tree.feed(open(sys.argv[2], encoding="utf-8").read())
    compiled = [(p, body, order) for order, (sel, body) in enumerate(rules(css))
                for p in [compile_sel(sel)] if p]
    cache = {}
    def style(node):
        if id(node) not in cache:
            got = {}
            for parts, body, order in compiled:
                if not matches(node, parts, len(parts) - 1):
                    continue
                key0 = spec(parts)
                for decl in body.split(";"):
                    prop, _, value = decl.partition(":")
                    prop, value = prop.strip(), value.strip()
                    if not prop or prop.startswith("--"):
                        continue
                    key = ("!important" in value, key0, order)
                    if prop not in got or key >= got[prop][0]:
                        got[prop] = (key, value.replace("!important", "").strip())
            cache[id(node)] = got
        return cache[id(node)]
    def get(node, prop):
        found = style(node).get(prop)
        return found[1] if found else None
    def side_pad(node):
        got = style(node)
        total = 0.0
        for side in ("left", "right"):
            short, long = got.get("padding"), got.get("padding-" + side)
            pick = None
            if short:  # 1 value: all sides; 2 or 3: [1] is left and right; 4: right [1], left [3]
                vals = [x for x in split_top(short[1], " ") if x] or ["0"]
                at = 3 if side == "left" and len(vals) == 4 else min(1, len(vals) - 1)
                pick = (short[0], vals[at])
            if long and (pick is None or long[0] >= pick[0]):
                pick = (long[0], long[1])
            total += (px(pick[1]) or 0.0) if pick else 0.0
        return total
    def overflow_x(node):
        return get(node, "overflow-x") or (get(node, "overflow") or "").split(" ")[0] or "visible"
    def scroller(node):
        return node.tag not in ("main", "body", "html") and overflow_x(node) in ("auto", "scroll") \
            and any(n.tag == "table" for n in node.walk())
    def control(node):
        if node.tag == "input" and node.attrs.get("type", "text") in ("text", "search", "url", "email", "number", "tel", "password"):
            size = node.attrs.get("size", "20")
            return (int(size) if size.isdigit() else 20) * CHAR + 16
        if node.tag == "select":
            opts = [n.text() for n in node.walk() if n.tag == "option"] or [""]
            return max(len(o) for o in opts) * CHAR + 36
        if node.tag == "textarea":
            cols = node.attrs.get("cols", "20")
            return (int(cols) if cols.isdigit() else 20) * CHAR + 16
        return None
    def need(node):
        width, least, most = get(node, "width"), get(node, "min-width"), get(node, "max-width")
        base = control(node) if width in (None, "auto") else px(width)
        if base is not None and most and most != "none":
            cap = px(most)
            base = None if cap is None else min(base, cap)
        if least and px(least):
            base = max(base or 0.0, px(least))
        return base
    def name(node):
        out = node.tag + "".join("#" + node.attrs["id"] for _ in [0] if node.attrs.get("id"))
        out += "".join("." + c for c in node.classes())
        return out + ("[name=%s]" % node.attrs["name"] if node.attrs.get("name") else "")
    bad = []
    def visit(node, room):
        if node.tag in ("head", "script", "style", "template", "option") or "hidden" in node.attrs \
                or get(node, "display") == "none":
            return
        wanted = need(node)
        if wanted is not None and wanted > room + 0.5:
            bad.append("%s needs %dpx, has %dpx" % (name(node), wanted, room))
        inner = room - side_pad(node)
        cols = get(node, "grid-template-columns")
        if get(node, "display") in ("grid", "inline-grid") and cols:
            gap = get(node, "column-gap") or (split_top(get(node, "gap") or "0", " ") + [""])[1] \
                or (get(node, "gap") or "0")
            grid = tracks(cols, px(gap.split(" ")[0]) or 0.0)
            if grid > inner + 0.5:
                bad.append("%s grid needs %dpx, has %dpx" % (name(node), grid, inner))
        if scroller(node):
            return  # a table scrolls in its own box
        for kid in node.kids:
            if not isinstance(kid, Node):
                continue
            if node.tag == "details" and "open" not in node.attrs and kid.tag != "summary":
                continue  # a closed menu shows only its summary
            visit(kid, inner)
    visit(tree.root, VW)
    for line in bad:
        print(line)

main()
TALOS_PY_k3Vq8LrTz5Wn
for P in "$FLEET" "$PROJ" "$GLOB"; do
  assert_eq "" "$(python3 -I "$BOX/layout.py" "$BOX/style.css" "$P" 2>&1)" \
    "AC8 at 390 px no element outside a table scroller is wider than the viewport ($(basename "$P"))"
done
# Positive control: an over-wide control inside `main` is caught though main
# scrolls sideways, and a wide table inside a .tablebox scroller is not.
printf '%s' '<!doctype html><html><body><div class="layout"><main><form id="x"><input name="p" size="60"></form><div class="tablebox"><table><tr><td>x</td></tr></table></div></main></div></body></html>' > "$BOX/wide.html"
WIDE="$(python3 -I "$BOX/layout.py" "$BOX/style.css" "$BOX/wide.html" 2>&1)"
assert_contains "$WIDE" "input[name=p] needs" "AC8 the 390 px check catches a control wider than the viewport inside main"
assert_not_contains "$WIDE" "table" "AC8 the 390 px check lets a table scroll in its own box"
stop

# ── AC5: the save bar, under node through the served /app.js ────────────────
cp "$BOX/pfile.keep" "$PFILE"
start savebar
page /project/acme/widget "$PROJ"
assert_eq "hidden|btn primary|1" "$(q "$PROJ" savebar)" \
  "AC5 the save bar is served hidden, with Discard and a primary Save"
PREFIX="$(q "$PROJ" attr saves-to data-prefix)"
cat > "$BOX/savebar.mjs" <<'TALOS_SAVEBAR_HARNESS_Q4ZRW8'
import vm from "node:vm";
const [BASE, TOKEN, GFILE, PFILE, PREFIX, MODE] = process.argv.slice(2);
const cookie = { Cookie: "talos_settings=" + TOKEN };
const get = async (path) => (await fetch(BASE + path, { headers: cookie })).text();
const APP = await get("/app.js");
const plain = (s) => s.replace(/&quot;/g, '"').replace(/&#x27;/g, "'").replace(/&lt;/g, "<")
  .replace(/&gt;/g, ">").replace(/&amp;/g, "&");

// Only what the page script touches, as tests/test-settings-json.sh stands it in.
function element(props = {}) {
  const classes = new Set();
  const node = { dataset: {}, children: [], options: [], listeners: {}, textContent: "", value: "",
    defaultValue: "", readOnly: false, disabled: false, hidden: false, classes,
    classList: { add: (c) => classes.add(c), toggle: (c, on) => on ? classes.add(c) : classes.delete(c) },
    append(...nodes) { this.children.push(...nodes); },
    replaceChildren(...nodes) { this.children = nodes; },
    add(option) { this.options.push(option); },
    addEventListener(type, run) { this.listeners[type] = run; },
    after() {}, remove() {}, querySelector() { return null; }, querySelectorAll() { return []; } };
  return Object.assign(node, props);
}
function field(file, path) {
  const span = element({ dataset: { file, path, type: "str" } });
  const input = element({ type: "text", tagName: "INPUT", parentElement: span });
  span.querySelector = () => input;
  span.querySelectorAll = () => [input];
  return { span, input };
}
async function page(path, to, draft = [], live = "false") {
  const html = await get(path);
  const attr = (name) => plain(html.match(new RegExp(' data-' + name + '="([^"]*)"'))[1]);
  const ids = {};
  for (const id of ["#status", "#save", "#discard", "#pending", "#pending ul", "#messages", "#pick-search",
    "#savebar-text"]) ids[id] = element();
  ids["#savebar"] = element({ hidden: true, dataset: { live } });
  ids["#saves-to"] = element({ value: to, dataset: { prefix: PREFIX } });
  if (MODE) {
    ids["#saves-to"].options = Array.from(html.matchAll(/<option value="(repo|me|all)"[^>]*>([^<]*)</g),
      ([, value, text]) => ({ value, textContent: plain(text) }));
  }
  // The Stages table: its rows as served, and the handle the arrow keys move.
  const order = [];
  const tbody = { append(row) { order.splice(order.indexOf(row), 1); order.push(row); } };
  for (const [, name] of html.matchAll(/<tr data-stage="([^"]*)" data-saves-to/g)) {
    order.push(element({ dataset: { stage: name }, parentElement: tbody }));
  }
  const table = element();
  const { span, input } = field("project", "agents.effort");
  // The deck's event chips as served, over the list the project file holds (none).
  const events = field("project", "notifications.events");
  Object.assign(events.span.dataset, { type: "list", oldMe: JSON.stringify(["merged", "blocked"]) });
  const stages = field("project", "pipeline.stages");
  Object.assign(stages.span.dataset, { type: "list", repo: "" });
  const chips = Array.from(html.matchAll(/<button type="button" class="([^"]*)" data-event="([^"]*)"/g), ([, cls, name]) => {
    const attrs = { "aria-pressed": String(cls === "on") };
    return element({ dataset: { event: name }, attrs, getAttribute: (k) => attrs[k], setAttribute: (k, v) => { attrs[k] = v; },
      matches: (s) => s === "button[data-event]" });
  });
  // One of the Stages table's switches as served, and the deck's button that drives it.
  const box = element({ type: "checkbox", tagName: "INPUT", defaultChecked: true, indeterminate: false });
  const flip = element({ dataset: { file: "project", path: "roles.qa", type: "switch" }, querySelector: () => box,
    querySelectorAll: () => [box] });
  Object.assign(box, { parentElement: flip, dispatchEvent: (event) => box.listeners[event.type](event) });
  const switchAttrs = {};
  const qaSwitch = element({ dataset: { stageSwitch: "qa" }, attrs: switchAttrs, matches: (s) => s === "button[data-stage-switch]",
    setAttribute: (k, v) => { switchAttrs[k] = v; }, removeAttribute: (k) => { delete switchAttrs[k]; } });
  const store = new Map([["talos-draft", JSON.stringify(draft)]]);
  const clicks = [];
  const context = vm.createContext({
    document: {
      body: { dataset: { files: attr("files"), gates: attr("gates"), project: attr("project") } },
      querySelector: (s) => ids[s] || (MODE && [events.span, stages.span]
        .find((one) => s.includes('[data-path="' + one.dataset.path + '"]')))
        || (MODE && s === ".mc-stages-table" ? table : null)
        || (MODE && s.includes('[data-path="roles.qa"] input') ? box : null),
      querySelectorAll: (s) => s === ".edit" ? (MODE ? [span, events.span, stages.span, flip] : [span])
        : MODE && s === "button[data-stage-switch]" ? [qaSwitch] : MODE && s === "button[data-event]" ? chips : MODE && s.includes("tr[data-stage]") ? order.slice() : [],
      createElement: () => element(),
      addEventListener(type, run) { if (type === "click") clicks.push(run); },
    },
    sessionStorage: { getItem: (k) => store.has(k) ? store.get(k) : null,
      setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k) },
    location: { assign() {}, reload() {} },
    Option: function (label, value) { return { textContent: label, value }; },
    fetch: async () => ({ json: async () => ({ ok: false, errors: [] }) }),
    Event: function (type) { return { type }; },
    setTimeout, clearTimeout, console,
  });
  vm.runInContext(APP, context);
  const flipQa = () => { for (const run of clicks) run({ target: qaSwitch }); };
  // Press an Advanced table's Add (a `*` row): the served holder's data-*,
  // a name and a value, the click going through the page's own listener.
  const add = (data, name, text) => {
    const holder = element({ dataset: data });
    const parts = { ".name": element({ value: name }), ".new": element({ value: text }) };
    holder.querySelector = (s) => parts[s] || null;
    holder.matches = () => false;
    const button = element({ parentElement: holder, matches: (s) => s === ".add button" });
    for (const run of clicks) run({ target: button });
  };
  const press = (name) => {
    const chip = chips.find((one) => one.dataset.event === name);
    for (const run of clicks) run({ target: chip });
  };
  const lit = () => chips.filter((one) => one.attrs["aria-pressed"] === "true").map((one) => one.dataset.event);
  const move = (stage, key) => {
    const handle = { dataset: { moveStage: stage }, matches: (s) => s === "button[data-move-stage]" };
    table.listeners.keydown({ target: handle, key, preventDefault() {} });
  };
  return { ids, span, input, store, add, html, press, lit, stages, move, box, flipQa, switchAttrs, rows: () => order.map((row) => row.dataset.stage) };
}
// The served Add holder of a `*` row whose data-prefix is `prefix`, as a dataset.
function holderOf(html, prefix) {
  const tag = html.match(new RegExp('<span class="add"[^>]* data-prefix="' + prefix.replace(/\./g, "\\.") + '"[^>]*>'));
  if (!tag) throw new Error("no Add control for " + prefix + "* on the page");
  const data = {};
  for (const [, name, value] of tag[0].matchAll(/ data-([a-z-]+)(?:="([^"]*)")?/g)) {
    data[name.replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = plain(value || "");
  }
  return data;
}
const same = (want, got) => {
  if (JSON.stringify(want) !== JSON.stringify(got)) throw new Error("want " + JSON.stringify(want) + " got " + JSON.stringify(got));
};
async function check(label, fn) {
  try {
    await fn();
    console.log("ok\t" + label);
  } catch (error) {
    console.log("FAIL\t" + label + "\t" + String(error && error.message || error).replace(/\s+/g, " ").slice(0, 400));
  }
}
const keys = (store) => JSON.parse(store.get("talos-draft") || "[]").map(([, e]) => e.path + " " + e.change.key);
const drafted = (store) => JSON.parse(store.get("talos-draft") || "[]").map(([, e]) => [e.path, e.change.key, e.change.value]);
if (MODE) {
  const list = PREFIX + ".notifications.events";
  await check("AC5 an event chip adds to the list in effect, wherever it is set", async () => {
    const shown = await page("/project/acme/widget", "me");
    same(["merged", "blocked"], shown.lit());
    shown.press("info");
    same([[GFILE, list, ["merged", "blocked", "info"]]], drafted(shown.store));
    same(["merged", "blocked", "info"], shown.lit());
    same("1 unsaved change · saving to me, in this project · " + GFILE, shown.ids["#savebar-text"].textContent);
  });
  await check("AC5 an arrow key moves a stage, and the new order is the pending change", async () => {
    const shown = await page("/project/acme/widget", "me");
    const before = shown.rows();
    const after = [before[1], before[0], ...before.slice(2)];
    shown.move(before[0], "ArrowDown");
    same(after, shown.rows());
    same([[PFILE, "pipeline.stages", after]], drafted(shown.store));
    shown.move(before[1], "ArrowUp");
    same(after, shown.rows());
  });
  await check("AC5 a stage switch's button flips the Stages table's switch, and that is the pending change", async () => {
    const shown = await page("/project/acme/widget", "repo");
    same("true", shown.switchAttrs["aria-pressed"]);
    shown.flipQa();
    same(false, shown.box.checked);
    same("false", shown.switchAttrs["aria-pressed"]);
    same([[PFILE, "roles.qa", false]], drafted(shown.store));
  });
  await check("AC5 a stage switch that cannot be changed says so and changes nothing", async () => {
    const shown = await page("/project/acme/widget", "repo");
    shown.box.disabled = true;
    shown.flipQa();
    same(true, shown.box.checked);
    same([], drafted(shown.store));
    same("the qa stage cannot be changed on this page", shown.ids["#status"].textContent);
  });
  await check("AC5 a live run keeps Save disabled with a change pending", async () => {
    for (const [live, off] of [["true", true], ["false", false]]) {
      const shown = await page("/project/acme/widget", "repo", [], live);
      shown.flipQa();
      same(1, drafted(shown.store).length);
      same(off, shown.ids["#save"].disabled);
    }
  });
  await check("AC5 a lit event chip removes only its own event", async () => {
    const shown = await page("/project/acme/widget", "me");
    shown.press("merged");
    same([[GFILE, list, ["blocked"]]], drafted(shown.store));
    same(["blocked"], shown.lit());
  });
  await check("AC5 two chips in a row keep both changes", async () => {
    const shown = await page("/project/acme/widget", "me");
    shown.press("info");
    shown.press("merged");
    same([[GFILE, list, ["blocked", "info"]]], drafted(shown.store));
  });
  // A draft is one per tab: it can hold another project's change, or one made here before a reload.
  const held = (path, key, value) => [[path + "\n" + key, { file: "global", path, sha256: "", project: "", key,
    change: { op: "set", key, value }, before: "(unset)", after: JSON.stringify(value) }]];
  await check("AC5 a draft of another project says so, not everywhere", async () => {
    const shown = await page("/project/acme/widget", "me", held(GFILE, "projects.acme/other.notifications.events", ["info"]));
    same("1 unsaved change · saving to me, in another project · " + GFILE, shown.ids["#savebar-text"].textContent);
  });
  await check("AC5 another project's pending events are not this project's", async () => {
    const shown = await page("/project/acme/widget", "me", held(GFILE, "projects.acme/other.notifications.events", ["info"]));
    same(["merged", "blocked"], shown.lit());
    shown.press("info");
    same([GFILE, list, ["merged", "blocked", "info"]], drafted(shown.store).pop());
  });
  await check("AC5 a pending list for every project is read back after a reload", async () => {
    const shown = await page("/project/acme/widget", "all", held(GFILE, "notifications.events", ["merged", "blocked", "info"]));
    same(["merged", "blocked", "info"], shown.lit());
    shown.press("merged");
    same([[GFILE, "notifications.events", ["blocked", "info"]]], drafted(shown.store));
  });
  await check("AC5 a new stage order is saved to the project file though Saves to is me", async () => {
    const shown = await page("/project/acme/widget", "me");
    shown.stages.input.value = "validator\npm\ndeveloper";
    shown.stages.input.listeners.input();
    same([PFILE + " pipeline.stages"], keys(shown.store));
  });
  process.exit(0);
}
for (const [to, file, key] of [["repo", PFILE, "agents.effort"], ["me", GFILE, PREFIX + ".agents.effort"],
  ["all", GFILE, "agents.effort"]]) {
  await check("AC5 no pending change: the save bar stays hidden (" + to + ")", async () => {
    const shown = await page("/project/acme/widget", to);
    same(true, shown.ids["#savebar"].hidden);
  });
  await check("AC5 one edit shows the bar: 1 unsaved change · saving to the Saves to target (" + to + ")", async () => {
    const shown = await page("/project/acme/widget", to);
    shown.input.value = "high";
    shown.input.listeners.input();
    same(false, shown.ids["#savebar"].hidden);
    same("1 unsaved change · saving to " + file, shown.ids["#savebar-text"].textContent);
    same("Save", shown.ids["#save"].textContent);
    same(false, shown.ids["#save"].disabled);
    same([file + " " + key], keys(shown.store));
  });
  // The Advanced tables' Add follows Saves to like every other edit: a key the
  // user file may hold lands at the target; a repo-only key is refused for
  // the two user-file targets rather than written to the committed file.
  const added = { repo: [PFILE, "agents.roles.qa.model"], me: [GFILE, PREFIX + ".agents.roles.qa.model"],
    all: [GFILE, "agents.roles.qa.model"] }[to];
  await check("AC5 an Advanced Add lands at the Saves to target (" + to + ")", async () => {
    const shown = await page("/project/acme/widget", to);
    shown.add({ file: "project", prefix: "agents.roles.qa.", type: "str" }, "model", "opus");
    same([added.join(" ")], keys(shown.store));
    same("1 unsaved change · saving to " + added[0], shown.ids["#savebar-text"].textContent);
  });
  await check("AC5 an Advanced Add of a repo-only key never leaves the repo file (" + to + ")", async () => {
    const shown = await page("/project/acme/widget", to);
    const data = holderOf(shown.html, "board.statuses.");
    same("project", data.file);
    shown.add(data, "todo", "Todo");
    if (to === "repo") {
      same([PFILE + " board.statuses.todo"], keys(shown.store));
    } else {
      same([], keys(shown.store));
      same(true, shown.ids["#savebar"].hidden);
      if (!/repo file only/.test(shown.ids["#status"].textContent)) {
        throw new Error("no refusal shown: " + JSON.stringify(shown.ids["#status"].textContent));
      }
    }
  });
}
process.exit(0);
TALOS_SAVEBAR_HARNESS_Q4ZRW8
if ! command -v node >/dev/null 2>&1 || [ "$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)" -lt 18 ]; then
  echo "  skip  AC5 page script: node >= 18 is not on PATH"
else
  OUT="$(node "$BOX/savebar.mjs" "$BASE" "$TOKEN" "$GFILE" "$PFILE" "$PREFIX" 2>&1)"; RC=$?
  [ "$RC" -eq 0 ] || fail "AC5 the page harness did not run (exit $RC)" "$(printf '%s' "$OUT" | head -5)"
  while IFS=$'\t' read -r verdict label detail; do
    case "$verdict" in
      ok) pass "$label" ;;
      FAIL) fail "$label" "$detail" ;;
    esac
  done <<<"$OUT"
  assert_eq "12" "$(grep -E -c $'^(ok|FAIL)\t' <<<"$OUT")" "AC5 every page-script case reported"
  # The event list is the user file's for this project; the project sets none.
  cp "$GFILE" "$BOX/gfile.keep"
  python3 - "$GFILE" "$PFILE" <<'PY'
import json, sys
g, p = (json.load(open(path)) for path in sys.argv[1:3])
g.setdefault("projects", {}).setdefault("acme/widget", {})["notifications"] = {"events": ["merged", "blocked"]}
p.pop("notifications", None)
for path, data in zip(sys.argv[1:3], (g, p)):
    json.dump(data, open(path, "w"))
PY
  OUT="$(node "$BOX/savebar.mjs" "$BASE" "$TOKEN" "$GFILE" "$PFILE" "$PREFIX" chips 2>&1)"
  while IFS=$'\t' read -r verdict label detail; do
    case "$verdict" in
      ok) pass "$label" ;;
      FAIL) fail "$label" "$detail" ;;
    esac
  done <<<"$OUT"
  assert_eq "11" "$(grep -E -c $'^(ok|FAIL)\t' <<<"$OUT")" "AC5 every deck-control case reported"
  cp "$BOX/gfile.keep" "$GFILE"
fi
stop

finish
