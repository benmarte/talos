#!/usr/bin/env bash
# Tests for #1238: every in-effect value and source label on the settings pages
# comes from ONE resolver call per render — `pipeline-config.sh --show` plus
# `pipeline-agent.sh --resolve-roles`, run in the page's scope — and not from
# the second precedence resolver talos-settings.py used to carry (which had no
# `projects.<slug>` layer and no profile merge of its own).
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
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

# The fixture, one layer per thing the page used to re-derive:
#   - the user file's projects.acme/widget layer selects profile p1, which
#     outranks the same file's own agents.profile ("global-choice");
#   - p1's roles mapping merges role by role over the base agents.roles (#1215),
#     so pm's model is p1's "opus" and security keeps the repo file's "proj-sec";
#   - MAX_FIX_ATTEMPTS puts one key on the env layer.
cat > "$GHOME/talos.pipeline.json" <<'JSON'
{"agents": {"profile": "global-choice", "model": "g-model", "effort": "low",
            "roles": {"pm": {"model": "base-pm"}},
            "profiles": {"p1": {"runner": "custom", "runner_cmd": "/bin/true",
                                "model": "team-model",
                                "roles": {"pm": {"model": "opus"}}}}},
 "projects": {"acme/widget": {"agents": {"profile": "p1"}}}}
JSON
cat > "$REPO/talos.pipeline.json" <<'JSON'
{"agents": {"roles": {"security": {"model": "proj-sec"}}},
 "merge": {"required_checks": ["ci"]},
 "limits": {"max_fix_attempts": 4}}
JSON
export MAX_FIX_ATTEMPTS=9

# The map registry is the only source of a checkout's slug (#1209), so the user
# file's projects layer applies only when an entry names this root.
mkdir -p "$GHOME/maps" || exit 1
printf '%s' "{\"acme/widget\": {\"root\": \"$REPO\"}}" > "$GHOME/maps/index.json"

# q.py <html-file> <query> ...: read the page's markup, never its layout. The
# parser is the one test-settings-read.sh uses, plus `rows` (every key-table
# row as "<key>\t<value>\t<source>") and `cells` (every Agents cell as
# "<role>\t<column>\t<value>\t<source>").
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

def value_of(cell):
    vals = [n.text() for n in cell.walk() if "value" in classes(n)]
    return vals[0] if vals else ""

if verb == "row":             # <key>: "<value>|<source>" of one key table row
    for row in root.find("tr", data_key=args[0]):
        cells = row.find("td")
        print("%s|%s" % (value_of(cells[1]), cells[2].text()))
elif verb == "rows":          # every key table row: "<key>\t<value>\t<source>"
    for n in root.walk():
        if n.tag == "tr" and "data-key" in n.attrs:
            cells = n.find("td")
            if len(cells) >= 3:
                print("%s\t%s\t%s" % (n.attrs["data-key"], value_of(cells[1]), cells[2].text()))
elif verb == "cells":         # every Agents cell: "<role>\t<col>\t<value>\t<source>"
    for n in root.walk():
        if n.tag == "tr" and "data-role" in n.attrs:
            for c in n.find("td"):
                if "data-col" in c.attrs:
                    print("%s\t%s\t%s\t%s" % (n.attrs["data-role"], c.attrs["data-col"],
                                              value_of(c), c.attrs.get("data-source", "")))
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

# compare_rows.py <page-rows> <show-file> <table.tsv> <user-file> <repo-file> <slug>:
# for every key-table row whose --show layer is not `default`, the page must show
# the --show value (a list's `\n` join read as the page's ", " join, an empty
# value read as "(empty)") and the label of the fixed layer mapping. Prints one
# line per divergence.
cat > "$SANDBOX/compare_rows.py" <<'PY'
import json, sys

page_path, show_path, table_path, user_path, repo_path, slug = sys.argv[1:7]

def dig(obj, parts):
    for part in parts:
        if not isinstance(obj, dict) or part not in obj:
            return None
        obj = obj[part]
    return obj

rows = {}
with open(table_path, encoding="utf-8") as f:
    for line in f:
        if not line.strip():
            continue
        fields = line.rstrip("\n").split("\t")
        rows[fields[0]] = fields            # key type default derived env scope
show = {}
with open(show_path, encoding="utf-8") as f:
    for line in f:
        if not line.strip():
            continue
        key, value, layer = line.rstrip("\n").split("\t")
        show[key] = (value, layer)
user = json.load(open(user_path, encoding="utf-8"))
repo = json.load(open(repo_path, encoding="utf-8"))
active = show.get("agents.profile", ("", ""))[0]

def profile_decided(key):
    """Whether the active profile's body holds the key: --show then attributes
    the value to the file that defines the profile, and the label says so."""
    if not active or not key.startswith("agents."):
        return False
    parts = key.split(".")
    if parts[1] in ("profile", "profiles"):
        return False
    for data in (repo, user):
        body = dig(data, ["agents", "profiles", active])
        if isinstance(body, dict) and dig(body, parts[1:]) is not None:
            return True
    return False

LABELS = {"env": None, "user-project": "user file projects.%s" % slug,
          "repo": "project", "global": "global"}

bad = []
with open(page_path, encoding="utf-8") as f:
    for line in f:
        if not line.strip():
            continue
        key, value, source = line.rstrip("\n").split("\t")
        if key not in show:
            continue                        # not a --show key (a via-row, a shape row)
        shown, layer = show[key]
        if layer == "default":
            continue                        # the table's own default: not a value set anywhere
        row = rows.get(key)
        if row and row[1] == "list":
            shown = shown.replace("\\n", ", ")
        want_value = shown if shown != "" else "(empty)"
        if layer == "env":
            want_source = "env %s" % (row[4] if row and row[4] != "-" else "")
        else:
            want_source = LABELS[layer]
            if profile_decided(key):
                want_source += " (profile %s)" % active
        if value != want_value:
            bad.append("%s: page value %r, --show %r" % (key, value, want_value))
        if source != want_source:
            bad.append("%s: page source %r, --show layer %r labels %r"
                       % (key, source, layer, want_source))
print("\n".join(bad))
PY

# roles_ref.py <resolve-roles-output>: "<role>\t<model>\t<runner>\t<effort>" per
# role, from the NUL-separated 5-field records of pipeline-agent.sh --resolve-roles.
cat > "$SANDBOX/roles_ref.py" <<'PY'
import re, sys

def field(line, name):
    m = re.search(r"(?:^| )" + re.escape(name) + r"=(\S*)", line)
    return m.group(1) if m else ""

with open(sys.argv[1], "rb") as f:
    records = f.read().decode("utf-8", "replace").split("\0")
i = 0
while i + 4 < len(records):
    role, rc, line, _crc, _notice = records[i:i + 5]
    i += 5
    if not role:
        continue
    if rc != "0":
        print("%s\t\t\t" % role)
    else:
        print("%s\t%s\t%s\t%s" % (role, field(line, "model"), field(line, "runner"),
                                  field(line, "effort")))
PY

# compare_roles.py <ref.tsv> <page-cells>: every role row's model, runner and
# effort cell must equal what --resolve-roles reported for that role.
cat > "$SANDBOX/compare_roles.py" <<'PY'
import sys

ref, page = {}, {}
with open(sys.argv[1], encoding="utf-8") as f:
    for line in f:
        if not line.strip():
            continue
        role, model, runner, effort = line.rstrip("\n").split("\t")
        ref[role] = {"model": model, "runner": runner, "effort": effort}
with open(sys.argv[2], encoding="utf-8") as f:
    for line in f:
        if not line.strip():
            continue
        role, column, value, _source = line.rstrip("\n").split("\t")
        page[(role, column)] = value

bad = []
for role in sorted(ref):
    for column in ("model", "runner", "effort"):
        want = ref[role][column]
        if not want:
            continue                        # nothing resolved: the row shows the table default
        got = page.get((role, column))
        if got is None:
            bad.append("%s.%s: no cell on the page" % (role, column))
        elif got != want:
            bad.append("%s.%s: page %r, --resolve-roles %r" % (role, column, got, want))
print("\n".join(bad))
PY

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
# start <name> [talos-script]: run the server in the fixture repo, wait for its
# first line. Sets SRV_PID, SRV_OUT, URL, BASE, PORT, TOKEN.
start() {
  local script="${2:-$TALOS}"
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$script" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 10 started
  URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
  HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
  BASE="http://$HOSTPORT"
  PORT="${HOSTPORT##*:}"
  TOKEN="${URL##*\?t=}"
}
stop() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 10 --noproxy '*' "$@"; }
code() { req -o /dev/null -w '%{http_code}' "$@"; }
page() { req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; [ -f "$2" ] || : > "$2"; }

# What the resolvers say, run in the fixture repo: the reference the page must
# match, computed here from the same two calls the page is required to make.
show_ref() { ( cd "$REPO" && bash "$CFG_SH" --show "$@" 2>/dev/null ); }
# --show matches a key PREFIX, so "agents.profile" also lists every
# agents.profiles.* row. show_exact prints field N of the row whose key is KEY.
show_exact() { show_ref "$1" | awk -F'\t' -v k="$1" -v n="$2" '$1==k{print $n}'; }
. "$TALOS_ROOT/scripts/pipeline-defaults.sh"
printf '%s' "$_TALOS_DEFAULTS_TSV" | grep . > "$SANDBOX/table.tsv"

# ── AC1: agents.profile as the loader resolves it ────────────────────────────
start main
P="$SANDBOX/project.html"
page /project/acme/widget "$P"
assert_eq "p1" "$(show_exact agents.profile 2)" \
  "AC1 fixture: --show reports the profile the user file's projects layer selects"
assert_eq "user-project" "$(show_exact agents.profile 3)" \
  "AC1 fixture: --show labels that value user-project"
assert_eq "p1|user file projects.acme/widget" "$(q "$P" row agents.profile)" \
  "AC1 the agents.profile row shows the --show value with the --show layer's label"
# The summary card's heading (#1239) names the profile in effect.
assert_eq "p1" "$(q "$P" text summary | sed -n 's/^.*What runs in this project *\([^ ]*\) profile, on .*$/\1/p')" \
  "AC1 the summary names the profile --show reports active"
if grep -q '<div class="pcard active" data-profile="p1">' "$P"; then
  pass "AC1 the active profile card is the profile --show reports active"
else
  fail "AC1 the active profile card is the profile --show reports active" \
    "no active card for p1 on the page"
fi

# ── AC2: every role cell as pipeline-agent.sh resolves it ────────────────────
( cd "$REPO" && bash "$AGENT_SH" --resolve-roles validator pm developer qa reviewer \
    security adversarial docs planner ) > "$SANDBOX/roles.bin" 2>/dev/null
python3 -I "$SANDBOX/roles_ref.py" "$SANDBOX/roles.bin" > "$SANDBOX/roles.tsv"
q "$P" cells > "$SANDBOX/page.cells"
assert_eq "opus" "$(awk -F'\t' '$1=="pm" && $2=="model" {print $3}' "$SANDBOX/page.cells")" \
  "AC2 fixture: the pm model cell shows the model the active profile merges over the base roles"
assert_eq "" "$(python3 -I "$SANDBOX/compare_roles.py" "$SANDBOX/roles.tsv" "$SANDBOX/page.cells")" \
  "AC2 every role row's model, runner and effort cell equals --resolve-roles"
stop

# ── AC3: the guard — no row may disagree with --show ─────────────────────────
start guard
page /project/acme/widget "$P"
show_ref > "$SANDBOX/show.tsv"
q "$P" rows > "$SANDBOX/page.rows"
assert_eq "" "$(python3 -I "$SANDBOX/compare_rows.py" "$SANDBOX/page.rows" "$SANDBOX/show.tsv" \
    "$SANDBOX/table.tsv" "$GHOME/talos.pipeline.json" "$REPO/talos.pipeline.json" acme/widget)" \
  "AC3 every key-table row whose --show layer is not default shows the --show value and label"
assert_eq "yes" "$([ "$(cut -f3 "$SANDBOX/show.tsv" | grep -cv '^default$')" -gt 3 ] && echo yes)" \
  "AC3 fixture: --show reports several non-default layers for this page to match"
assert_eq "yes" "$(cut -f3 "$SANDBOX/show.tsv" | grep -qx 'user-project' && echo yes)" \
  "AC3 fixture: the --show map holds a user-project layer"
assert_eq "yes" "$(cut -f3 "$SANDBOX/show.tsv" | grep -qx 'env' && echo yes)" \
  "AC3 fixture: the --show map holds an env layer"
stop

# ── AC4: one resolver call per render ────────────────────────────────────────
# A copied scripts tree whose pipeline-config.sh / pipeline-agent.sh count every
# call and then exec the ORIGINAL script, so nothing the resolvers do internally
# is counted: one GET of the project page must move each counter by exactly 1.
COPY="$SANDBOX/scripts-copy"
COUNT="$SANDBOX/count"
mkdir -p "$COUNT" || exit 1
cp -R "$TALOS_ROOT/scripts" "$COPY" || exit 1
for s in pipeline-config.sh pipeline-agent.sh; do
  cat > "$COPY/$s" <<WRAP || exit 1
#!/usr/bin/env bash
n=0
[ -f "$COUNT/$s" ] && n="\$(cat "$COUNT/$s")"
printf '%s' "\$((n + 1))" > "$COUNT/$s"
exec bash "$TALOS_ROOT/scripts/$s" "\$@"
WRAP
  chmod +x "$COPY/$s" || exit 1
done
start counter "$COPY/talos.sh"
# One GET, counted: the status line and the page come from the same request, so
# the counters say what one render costs.
: > "$COUNT/pipeline-config.sh"
: > "$COUNT/pipeline-agent.sh"
CODE="$(req -o "$P" -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE/project/acme/widget")"
assert_eq "200" "$CODE" "AC4 the counted GET returns 200"
assert_eq "1" "$(cat "$COUNT/pipeline-config.sh")" \
  "AC4 one GET of the project page calls pipeline-config.sh exactly once"
assert_eq "1" "$(cat "$COUNT/pipeline-agent.sh")" \
  "AC4 one GET of the project page calls pipeline-agent.sh exactly once"
stop

# ── AC5: a config the resolver refuses still renders ─────────────────────────
printf '%s' '{"agents": {"profile": "ghost", "model": "g-model"}}' > "$GHOME/talos.pipeline.json"
start ghost
page /project/acme/widget "$P"
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/project/acme/widget")" \
  "AC5 an undefined profile still renders 200"
q "$P" banners > "$SANDBOX/banners.txt"
if grep -q "ghost" "$SANDBOX/banners.txt"; then
  pass "AC5 a banner names the undefined profile"
else
  fail "AC5 a banner names the undefined profile" "banners: $(q "$P" banners | tr '\n' ' ')"
fi
if grep -q "Traceback" "$P"; then
  fail "AC5 the page carries no traceback" "Traceback in the served HTML"
else
  pass "AC5 the page carries no traceback"
fi
assert_eq "-" "$(q "$P" row agents.model | cut -d'|' -f1)" \
  "AC5 with the resolver failed the in-effect cells show a dash"
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/global")" \
  "AC5 the server still answers the global page after the failed render"
stop

# ── a page asks for what it shows, and answers are kept while they hold ─────
# The same copied tree, its two resolvers logging each call's first argument.
# A flag file makes a resolver slow, failing or partial.
ASKED="$SANDBOX/asked"
FLAGS="$SANDBOX/flags"
mkdir -p "$FLAGS" || exit 1
for s in pipeline-config.sh pipeline-agent.sh; do
  cat > "$COPY/$s" <<WRAP || exit 1
#!/usr/bin/env bash
printf '%s\n' "\$1" >> "$ASKED"
[ ! -e "$FLAGS/slow" ] || sleep 1
case "\$1" in
  --show) [ ! -e "$FLAGS/fail" ] || { echo "injected failure" >&2; exit 1; } ;;
  --resolve-roles) [ ! -e "$FLAGS/partial" ] || { printf 'pm\0001\000\000\000\000'; exit 0; } ;;
esac
exec bash "$TALOS_ROOT/scripts/$s" "\$@"
WRAP
done
asked() { grep -c -x -e "$1" "$ASKED" || :; }
forget() { : > "$ASKED"; }
both() { echo "$(asked --show)/$(asked --resolve-roles)"; }
cell() { q "$1" cells | awk -F'\t' -v r="$2" '$1==r && $2=="model" {print $3}'; }
lanes_total() { sed -n 's/.*[^0-9]0 \/ \([0-9][0-9]*\) lanes live.*/\1/p' "$1" | head -n 1; }
user_file() {  # <pm model under p1> <agents.model>
  cat > "$GHOME/talos.pipeline.json" <<JSON
{"agents": {"model": "$2", "profiles": {
   "p1": {"runner": "custom", "runner_cmd": "/bin/true", "roles": {"pm": {"model": "$1"}}},
   "p2": {"runner": "custom", "runner_cmd": "/bin/true", "model": "two-model"}}},
 "projects": {"acme/widget": {"agents": {"profile": "p1"}}}}
JSON
}
repo_file() {  # <security model> <run.max_lanes>
  printf '{"agents": {"roles": {"security": {"model": "%s"}}}, "run": {"max_lanes": %s}}\n' "$1" "$2" \
    > "$REPO/talos.pipeline.json"
}
unset MAX_FIX_ATTEMPTS
user_file opus g-model
repo_file proj-sec 7
G="$SANDBOX/global.html"
F="$SANDBOX/fleet.html"

start asks "$COPY/talos.sh"
forget
page / "$F"
assert_eq "7" "$(lanes_total "$F")" "AC4 fixture: the fleet page shows the project's lane count"
assert_eq "0" "$(asked --resolve-roles)" "AC4 the first load of the fleet page makes no --resolve-roles call"
page /global "$G"
page /project/acme/widget "$P"
forget
page / "$F"
page /global "$G"
page /project/acme/widget "$P"
assert_eq "0/0" "$(both)" \
  "AC1 a second load of the fleet, /global and a project page makes no --show and no --resolve-roles call"

# Edits by hand, a removed file, a switched branch, a new skill, a page's own write.
user_file opus-edited g-edited
page /project/acme/widget "$P"
assert_eq "opus-edited" "$(cell "$P" pm)" "AC2 a hand edit of the user file shows on the project page"
page /global "$G"
assert_eq "g-edited" "$(q "$G" row agents.model | cut -d'|' -f1)" "AC2 and on /global"
repo_file sec-edited 5
page /project/acme/widget "$P"
assert_eq "sec-edited" "$(cell "$P" security)" "AC2 a hand edit of the project file shows on the project page"
page / "$F"
assert_eq "5" "$(lanes_total "$F")" "AC2 and on the fleet page"
rm "$REPO/talos.pipeline.json"
page / "$F"
assert_eq "4" "$(lanes_total "$F")" "AC2 a removed project file shows on the next load"
git -C "$REPO" config user.name t && git -C "$REPO" config user.email t@example.invalid || exit 1
git -C "$REPO" checkout -q -b base || exit 1
repo_file sec-base 3
git -C "$REPO" add talos.pipeline.json && git -C "$REPO" commit -q -m base || exit 1
git -C "$REPO" checkout -q -b other || exit 1
repo_file sec-other 6
git -C "$REPO" commit -q -a -m other || exit 1
page /project/acme/widget "$P"
assert_eq "sec-other" "$(cell "$P" security)" "AC2 fixture: the page shows the branch's config"
git -C "$REPO" checkout -q base || exit 1
page /project/acme/widget "$P"
assert_eq "sec-base" "$(cell "$P" security)" "AC2 a switched branch shows on the next load"
mkdir -p "$REPO/skills/added-skill" && : > "$REPO/skills/added-skill/SKILL.md" || exit 1
page /project/acme/widget "$P"
if grep -q "added-skill" "$P"; then
  pass "AC2 a new skill folder shows on the next load"
else
  fail "AC2 a new skill folder shows on the next load" "added-skill is not on the page"
fi
req -o /dev/null -b "talos_settings=$TOKEN" -H "Origin: $BASE" \
  --data 'project=acme/widget&profile=p2' "$BASE/profile"
page /project/acme/widget "$P"
assert_eq "two-model" "$(cell "$P" pm)" "AC2 a profile switched by the page shows on the next load"
forget
page /project/acme/widget "$P"
assert_eq "0/0" "$(both)" "AC2 the renewed answers are then kept"
stop

# A failed or partial answer is never kept.
user_file opus g-model
start kept "$COPY/talos.sh"
: > "$FLAGS/fail"
page /project/acme/widget "$P"
assert_eq "-" "$(q "$P" row agents.model | cut -d'|' -f1)" "AC3 fixture: the failed --show leaves the cells empty"
rm "$FLAGS/fail"
: > "$FLAGS/partial"
forget
page /project/acme/widget "$P"
assert_eq "g-model" "$(q "$P" row agents.model | cut -d'|' -f1)" "AC3 a failed answer is asked for again"
rm "$FLAGS/partial"
forget
page /project/acme/widget "$P"
assert_eq "1" "$(asked --resolve-roles)" "AC3 a partial role answer is asked for again"
forget
page /project/acme/widget "$P"
assert_eq "0/0" "$(both)" "AC3 the whole answers that followed are kept"
stop

# A resolver that goes on without part of what it reads still exits 0, so it has
# to say so. Each part is broken for real and the answer is judged as the server
# judges it.
BROKEN="$SANDBOX/scripts-broken"
cp -R "$TALOS_ROOT/scripts" "$BROKEN" || exit 1
printf '#!/usr/bin/env bash\nkill -9 $$\n' > "$BROKEN/pipeline-agent.sh" || exit 1
shim() {  # <dir> <tool> <test that makes it die, over $a> [how]: else the real tool
  local how="${4:-kill -9 \$\$}"
  mkdir -p "$SANDBOX/$1" || exit 1
  printf '#!/usr/bin/env bash\nfor a in "$@"; do\n  case "$a" in %s) %s ;; esac\ndone\nexec "%s" "$@"\n' \
    "$3" "$how" "$(command -v "$2")" > "$SANDBOX/$1/$2" && chmod +x "$SANDBOX/$1/$2" || exit 1
}
shim no-git git '--show-toplevel'
shim no-mktemp mktemp '*talos-cfg-cache*'
shim no-dump python3 'dump'
judged() {  # <extra PATH dir or -> <script> <args...>: "kept" or "asked-again"
  local dir="$1" path="$PATH"
  shift
  [ "$dir" = "-" ] || path="$dir:$PATH"
  python3 -I -B -c 'import subprocess, sys
sys.path.insert(0, sys.argv[1])
import talos_ui_answers
argv = sys.argv[4:]
done = subprocess.run(["bash"] + argv, cwd=sys.argv[2], env=dict(__import__("os").environ, PATH=sys.argv[3]),
                      capture_output=True, text=True)
answer = (done.returncode, done.stdout, done.stderr)
print("kept" if talos_ui_answers.whole(argv, answer) else "asked-again")' \
    "$TALOS_ROOT/scripts" "$REPO" "$path" "$@"
}
assert_eq "kept/kept" "$(judged - "$CFG_SH" --show)/$(judged - "$AGENT_SH" --resolve-roles pm)" \
  "AC3 fixture: both resolvers' whole answers are kept"
assert_eq "asked-again" "$(judged "$SANDBOX/no-git" "$CFG_SH" --show)" \
  "AC3 an answer read without git's word on the checkout is not kept"
cat > "$GHOME/talos.pipeline.json" <<'JSON'
{"agents": {"profile": "p1", "profiles": {
   "p1": {"runner": "custom", "runner_cmd": "/bin/true", "fallback": ["p2"]},
   "p2": {"runner": "custom", "runner_cmd": "/bin/true"}}}}
JSON
assert_eq "asked-again" "$(judged - "$BROKEN/pipeline-config.sh" --show)" \
  "AC3 an answer read without the provider-down marks is not kept"
# The reader of the marks must not exit 0 when it could not read them.
shim no-common git '--git-common-dir'
# A killed one would have bash echo its source, which already reads as partial.
shim no-marks python3 '*providers.json' 'exit 1'
mkdir -p "$REPO/.talos" "$SANDBOX/outside" || exit 1
printf '{}\n' > "$REPO/.talos/providers.json" || exit 1
assert_eq "kept/kept" "$(judged - "$CFG_SH" --show)/$(REPO="$SANDBOX/outside" judged - "$CFG_SH" --show)" \
  "AC3 fixture: marks that were read, and no checkout to hold any, are whole answers"
assert_eq "asked-again" "$(judged "$SANDBOX/no-common" "$CFG_SH" --show)" \
  "AC3 marks a git that gave no answer could not find are not kept"
assert_eq "asked-again" "$(judged "$SANDBOX/no-marks" "$CFG_SH" --show)" \
  "AC3 marks a reader that died did not give are not kept"
rm "$REPO/.talos/providers.json" || exit 1
user_file opus g-model
assert_eq "asked-again" "$(judged "$SANDBOX/no-mktemp" "$AGENT_SH" --resolve-roles pm)" \
  "AC3 roles resolved without the config cache are not kept"
assert_eq "asked-again" "$(judged "$SANDBOX/no-dump" "$AGENT_SH" --resolve-roles pm)" \
  "AC3 roles resolved without the config dump are not kept"

# Two loads at once: one question, one answer.
start twice "$COPY/talos.sh"
: > "$FLAGS/slow"
forget
page /project/acme/widget "$SANDBOX/one.html" &
ONE=$!
page /project/acme/widget "$SANDBOX/two.html" &
TWO=$!
wait "$ONE" "$TWO"
rm "$FLAGS/slow"
assert_eq "opus/opus" "$(cell "$SANDBOX/one.html" pm)/$(cell "$SANDBOX/two.html" pm)" \
  "AC3 two loads at once show the same answer"
assert_eq "1" "$(asked --resolve-roles)" "AC3 two loads at once ask the role resolver once"
stop

# ── AC7: the two suites that read these pages keep passing ───────────────────
# AC7 names them as the regression check for this change: the source labels they
# assert are exactly the ones #1238 updates in place. Run each with this suite's
# sandbox env removed so it makes its own, as CI would.
for SUITE in test-settings-read.sh test-config-user-project-layer.sh; do
  OUT="$( ( cd "$TALOS_ROOT" && env -u TALOS_HOME -u MAX_FIX_ATTEMPTS \
              bash "$TALOS_ROOT/tests/$SUITE" 2>&1 ) )"
  RC=$?
  if [ "$RC" -eq 0 ]; then
    pass "AC7 tests/$SUITE still passes against the resolver-backed page"
  else
    fail "AC7 tests/$SUITE still passes against the resolver-backed page" \
      "$(printf '%s\n' "$OUT" | grep -E '^FAIL' -A2 | head -n 12)"
  fi
done

finish
