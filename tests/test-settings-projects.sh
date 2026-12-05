#!/usr/bin/env bash
# Tests for the project picker and the Projects page of `talos.sh settings`
# (#1148). Tests are named by the spec's id.
#
# Sandboxed: TALOS_HOME and the fixture repos live inside $SANDBOX, so the real
# ~/.talos is never read or written. Every request goes to 127.0.0.1 only, and
# `talos.sh map` runs without --refresh: no provider call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
BOX="$(cd "$SANDBOX" && pwd -P)" || exit 1
GHOME="$BOX/talos-home"
mkdir -p "$GHOME/maps" || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

# repo <name>: a real checkout whose origin names it fixture/<name>.
repo() {
  mkdir -p "$BOX/$1" || return 1
  git -C "$BOX/$1" init -q || return 1
  git -C "$BOX/$1" remote add origin "https://github.com/fixture/$1.git"
}
repo alpha && repo beta && repo gamma && repo newrepo && repo fresh || exit 1
mkdir -p "$BOX/epsilon" "$BOX/plain" || exit 1   # directories without .git

printf '%s\n' '{"agents": {"profile": "p1", "profiles": {"p1": {"runner": "claude"}}}}' > "$GHOME/talos.pipeline.json"
printf '%s\n' '{"base_branch": "trunk", "merge": {"method": "rebase"}}' > "$BOX/alpha/talos.pipeline.json"
printf '%s\n' '{"base_branch": "dev"}' > "$GHOME/a-lane.pipeline.json"
printf '%s\n' '{"base_branch": "side"}' > "$GHOME/b-lane.pipeline.json"

# Seven entries, written out of order; alpha is the newest, zeta the oldest.
python3 -I -c '
import json, sys
box, home = sys.argv[1], sys.argv[2]
def entry(day, provider, root, line="1 merged · 0 in flight · 0 stuck · 0 not started"):
    return {"updated": "2026-11-%02dT10:00:00Z" % day, "provider": provider, "root": root, "line": line}
reg = {
    "fixture/zeta": entry(1, "github", box + "/gone/zeta"),
    "fixture/gamma": dict(entry(5, "gitlab", box + "/gamma"), config=home + "/a-lane.pipeline.json"),
    "fixture/lidar-one": entry(4, "azure", box + "/gone/one"),
    "fixture/alpha": entry(7, "github", box + "/alpha"),
    "fixture/epsilon": entry(2, "github", box + "/epsilon"),
    "fixture/beta": entry(6, "azure", box + "/beta", "0 merged · 1 in flight · 2 stuck · 0 not started"),
    "fixture/delta": entry(3, "github", box + "/gone/My-LIDAR-repo"),
}
for slug, e in reg.items():
    e["file"] = slug.replace("/", "-") + ".html"
json.dump(reg, open(home + "/maps/index.json", "w"), indent=1)
' "$BOX" "$GHOME" || exit 1
INDEX="$GHOME/maps/index.json"

# q.py <html-file> <query> ...: read the page's markup, never its layout.
cat > "$BOX/q.py" <<'PY'
import json, sys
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
    return root.find(id=name)

if verb == "picked":          # the slugs of the picker's list, in order
    for ul in by_id("pick-list"):
        for li in ul.find("li"):
            print(li.attrs.get("data-slug", ""))
elif verb == "scope":         # the scope the picker's button names
    for d in root.find("details"):
        if "picker" in d.attrs.get("class", "").split():
            for s in d.find("summary"):
                print(" ".join(b.text() for b in s.find("b")))
elif verb == "links":         # "<href> <text>" of every link
    for a in root.find("a"):
        print(a.attrs.get("href", ""), a.text())
elif verb == "rows":          # the slugs of the Projects table
    for tr in root.find("tr"):
        if "data-slug" in tr.attrs:
            print(tr.attrs["data-slug"])
elif verb in ("row", "cell", "offers"):
    for tr in root.find("tr", data_slug=args[0]):
        if verb == "row":     # the row's text
            print(tr.text())
        elif verb == "cell":  # <slug> <column>
            for td in tr.find("td", data_col=args[1]):
                print(td.text())
        else:                 # what the row offers: its links and buttons
            for n in tr.walk():
                if n.tag in ("a", "button"):
                    print(n.text())
elif verb == "unlinked":      # the files of the unlinked panel
    for panel in by_id("unlinked"):
        for li in panel.find("li"):
            print(li.attrs.get("data-file", ""))
elif verb == "text":          # <id>
    for n in by_id(args[0]):
        print(n.text())
elif verb == "shown":         # <file> <field>: what the page says it showed
    for b in root.find("body"):
        print(json.loads(b.attrs["data-files"])[args[0]][args[1]])
elif verb == "save":          # the body that saves one key to the page's project file
    for b in root.find("body"):
        one = json.loads(b.attrs["data-files"])["project"]
        change = {"op": "set", "key": "base_branch", "value": args[0]}
        print(json.dumps({"project": b.attrs["data-project"], "files": [dict(one, file="project", changes=[change])]}))
PY
q() { python3 -I "$BOX/q.py" "$@"; }
# slugs: the slugs of a picker response, one per line.
slugs() { python3 -I -c 'import json, sys; [print(p["slug"]) for p in json.load(open(sys.argv[1]))["projects"]]' "$1" 2>&1; }
count() { python3 -I -c 'import json, sys; print(len(json.load(open(sys.argv[1]))["projects"]))' "$1" 2>&1; }
# registry <expression over r, the index>
registry() { python3 -I -c 'import json, sys; r = json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$INDEX" "$1" 2>&1; }
lines() { printf '%s\n' "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
# start <name> <dir>: run the server in dir, wait for its first line.
start() {
  SRV_OUT="$BOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$2" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$BOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 30 started
  URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
  BASE="${URL%%/\?t=*}"
  PORT="${BASE##*:}"
  TOKEN="${URL##*\?t=}"
}
stop() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 60 --noproxy '*' "$@"; }
code() { req -o /dev/null -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE$1"; }
page() { : > "$2"; req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; }
RESP="$BOX/resp.json"
# post <path> <body>: POST it as the page does; prints the status, the body is in $RESP.
post() {
  : > "$RESP"
  printf '%s' "$2" | req -o "$RESP" -w '%{http_code}' -b "talos_settings=$TOKEN" \
    -H "Origin: http://127.0.0.1:$PORT" -H 'Content-Type: application/json' --data-binary @- "$BASE$1"
}

# The server starts inside a registered checkout, so nothing is added yet.
cp "$INDEX" "$BOX/index.fixture"
start main "$BOX/alpha"

# ── AC1: the picker's recent list ────────────────────────────────────────────
NEWEST="$(lines fixture/alpha fixture/beta fixture/gamma fixture/lidar-one fixture/delta)"
H="$BOX/global.html"
page /global "$H"
assert_eq "$NEWEST" "$(q "$H" picked)" "AC1 the picker's empty-search list is the 5 newest slugs, newest first"
assert_contains "$(q "$H" links)" "/projects All projects (7)" "AC1 the footer says All projects (7)"
P="$BOX/picker.json"
page "/picker?q=" "$P"
assert_eq "$NEWEST" "$(slugs "$P")" "AC1 the search endpoint with no query answers the same 5"

# ── AC2: the picker search ───────────────────────────────────────────────────
page "/picker?q=lidar" "$P"
assert_eq "$(lines fixture/lidar-one fixture/delta)" "$(slugs "$P")" "AC2 q=lidar matches slug or root, case-insensitive"
page "/picker?q=LiDaR" "$P"
assert_eq "$(lines fixture/lidar-one fixture/delta)" "$(slugs "$P")" "AC2 the query's case does not matter"
page "/picker?q=nothing-matches-this" "$P"
assert_eq "0" "$(count "$P")" "AC2 a query with no match returns an empty list"

# ── AC3: the Projects page ───────────────────────────────────────────────────
L="$BOX/projects.html"
page /projects "$L"
ALL="$(lines fixture/alpha fixture/beta fixture/gamma fixture/lidar-one fixture/delta fixture/epsilon fixture/zeta)"
assert_eq "$ALL" "$(q "$L" rows)" "AC3 /projects lists all 7 entries, last active first"
page "/projects?provider=azure" "$L"
assert_eq "$(lines fixture/beta fixture/lidar-one)" "$(q "$L" rows)" "AC3 the azure filter shows only azure entries"
page /projects "$L"
assert_contains "$(q "$L" cell fixture/gamma config)" "$GHOME/a-lane.pipeline.json" "AC3 an entry with config shows that path"
assert_contains "$(q "$L" cell fixture/gamma config)" "PIPELINE_CONFIG of its last run" "AC3 the config path is labelled"
assert_eq "none yet" "$(q "$L" cell fixture/beta config)" "AC3 a repo with no talos.pipeline.json shows none yet"
assert_contains "$(q "$L" offers fixture/beta)" "Set up" "AC3 and offers Set up"
assert_contains "$(q "$L" offers fixture/alpha)" "Open" "AC3 control: a project with a file offers Open"

# ── AC4: a root that is gone ─────────────────────────────────────────────────
assert_contains "$(q "$L" row fixture/lidar-one)" "folder missing" "AC4 a missing root is shown with folder missing"
assert_eq "Remove from list" "$(q "$L" offers fixture/lidar-one)" "AC4 it offers only Remove from list"
assert_contains "$(q "$L" row fixture/epsilon)" "folder missing" "AC4 a directory with no .git is missing too"
assert_eq "Remove from list" "$(q "$L" offers fixture/epsilon)" "AC4 and offers only Remove from list"
assert_eq "404" "$(code /project/fixture/lidar-one)" "AC4 a missing project has no settings page"

# ── AC7: config files no project is linked to ────────────────────────────────
assert_eq "$GHOME/b-lane.pipeline.json" "$(q "$L" unlinked)" "AC7 the unlinked panel lists only b-lane.pipeline.json"
cp "$INDEX" "$BOX/index.before"
# Bodies go through variables: bash 3.2 brace-expands escaped JSON inside "$( )".
# link <file>: the body that links a file to fixture/beta.
link() { printf '{"slug": "fixture/beta", "file": "%s"}' "$1"; }
BODY="$(link "$GHOME/b-lane.pipeline.json")"
assert_eq "200" "$(post /projects/link "$BODY")" "AC7 Link to opens the file as a project's"
S="$BOX/beta.html"
page /project/fixture/beta "$S"
assert_eq "$GHOME/b-lane.pipeline.json" "$(q "$S" text project-file)" "AC7 the project page names the linked file"
BODY="$(q "$S" save linked)"
assert_eq "200" "$(post /save "$BODY")" "AC7 a save on that page is accepted"
assert_contains "$(cat "$GHOME/b-lane.pipeline.json")" '"linked"' "AC7 it writes the linked file"
assert_file_absent "$BOX/beta/talos.pipeline.json" "AC7 and no file in the repository"
BODY="$(link "$BOX/alpha/talos.pipeline.json")"
assert_eq "422" "$(post /projects/link "$BODY")" "AC7 a file outside the panel cannot be linked"
assert_eq "yes" "$(cmp -s "$BOX/index.before" "$INDEX" && echo yes)" "AC7 linking leaves the registry unchanged"

# ── AC7: a save writes only the file its page showed ─────────────────────────
# repoint <slug> <field> <value>: what another lane's or clone's map render does.
repoint() {
  python3 -I -c 'import json, sys; r = json.load(open(sys.argv[1])); r[sys.argv[2]][sys.argv[3]] = sys.argv[4]; json.dump(r, open(sys.argv[1], "w"))' "$INDEX" "$@"
}
G="$BOX/gamma.html"
page /project/fixture/gamma "$G"
assert_eq "$GHOME/a-lane.pipeline.json" "$(q "$G" shown project path)" "AC7 fixture: the page shows gamma's config"
cp "$GHOME/a-lane.pipeline.json" "$BOX/twin.json"      # byte-identical: the sha256 matches
cp "$GHOME/a-lane.pipeline.json" "$BOX/a-lane.before"
repoint fixture/gamma config "$BOX/twin.json"
BODY="$(q "$G" save moved)"
assert_eq "409" "$(post /save "$BODY")" "AC7 a save is refused when the project's file was repointed since the page"
assert_contains "$(cat "$RESP")" '"other-file"' "AC7 the refusal is other-file"
assert_eq "yes" "$(cmp -s "$BOX/a-lane.before" "$BOX/twin.json" && echo yes)" "AC7 the file never shown is not written"
assert_eq "yes" "$(cmp -s "$BOX/a-lane.before" "$GHOME/a-lane.pipeline.json" && echo yes)" "AC7 nor is the shown one"
# Neither file exists: both sha256 are "".
repoint fixture/gamma config "$BOX/absent-one.json"
page /project/fixture/gamma "$G"
repoint fixture/gamma config "$BOX/absent-two.json"
BODY="$(q "$G" save moved)"
assert_eq "409" "$(post /save "$BODY")" "AC7 a save is refused between two absent files too"
assert_file_absent "$BOX/absent-two.json" "AC7 and creates no file"
BODY='{"project": "fixture/gamma", "files": [{"file": "project", "sha256": "", "changes": [{"op": "set", "key": "base_branch", "value": "x"}]}]}'
assert_eq "400" "$(post /save "$BODY")" "AC7 a save that names no shown path is refused"
assert_file_absent "$BOX/absent-two.json" "AC7 and creates no file either"
assert_contains "$(req -b "talos_settings=$TOKEN" "$BASE/app.js")" "path: files[file].path" "AC7 the page script posts the path it showed"
cp "$BOX/index.before" "$INDEX"

# ── AC5: add a project ───────────────────────────────────────────────────────
# add <path>: the body of an Add a project request.
add() { printf '{"path": "%s"}' "$1"; }
BODY="$(add "$BOX/newrepo")"
assert_eq "200" "$(post /projects/add "$BODY")" "AC5 adding a repo path succeeds"
assert_eq "True" "$(registry '"fixture/newrepo" in r')" "AC5 its slug is in maps/index.json"
assert_eq "$BOX/newrepo" "$(registry 'r.get("fixture/newrepo", {}).get("root")')" "AC5 with its root"
page /projects "$L"
assert_contains "$(q "$L" rows)" "fixture/newrepo" "AC5 it appears on /projects"
cp "$INDEX" "$BOX/index.before"
# refused <path> <reason> <label>
refused() {
  BODY="$(add "$1")"
  assert_eq "422" "$(post /projects/add "$BODY")" "AC5 $3 is refused"
  assert_contains "$(cat "$RESP")" "$2" "AC5 $3: the reason is shown"
  assert_eq "yes" "$(cmp -s "$BOX/index.before" "$INDEX" && echo yes)" "AC5 $3 leaves the registry unchanged"
}
refused "$BOX/plain" "no .git" "a path with no .git"
refused "../newrepo" "not an absolute path" "a relative path"
refused "$BOX/nowhere" "no such folder" "a missing path"

# ── AC6: remove from list ────────────────────────────────────────────────────
printf '%s\n' '{"base_branch": "kept"}' > "$BOX/newrepo/talos.pipeline.json"
MAPFILE_PAGE="$GHOME/maps/$(registry 'r.get("fixture/newrepo", {}).get("file")')"
assert_file_exists "$MAPFILE_PAGE" "AC6 fixture: the entry has a map page"
assert_eq "200" "$(post /projects/forget '{"slug": "fixture/newrepo"}')" "AC6 remove from list succeeds"
assert_eq "False" "$(registry '"fixture/newrepo" in r')" "AC6 the key is gone from maps/index.json"
assert_eq "True" "$(registry '"fixture/alpha" in r')" "AC6 control: the other entries stay"
assert_file_exists "$MAPFILE_PAGE" "AC6 the map page file still exists"
assert_file_exists "$BOX/newrepo/talos.pipeline.json" "AC6 the repo's talos.pipeline.json still exists"
stop

# ── AC8: started in a checkout that is not in the registry ───────────────────
cp "$BOX/index.fixture" "$INDEX"
assert_eq "False" "$(registry '"fixture/fresh" in r')" "AC8 fixture: the repo is not registered"
start fresh "$BOX/fresh"
assert_eq "1" "$(grep -c . "$SRV_OUT")" "AC8 stdout is still one line"
assert_eq "True" "$(registry '"fixture/fresh" in r')" "AC8 starting settings adds the repo"
F="$BOX/fresh.html"
page / "$F"
assert_eq "fixture/fresh" "$(q "$F" scope)" "AC8 the first page names that repo as the scope"
stop

# Two checkouts whose git dirs sit side by side, as two submodules' do: the
# directory above them is no checkout of either.
git -C "$BOX" init -q sup && mkdir -p "$BOX/sup/.git/modules" || exit 1
for name in suba subb; do
  git init -q --separate-git-dir="$BOX/sup/.git/modules/$name" "$BOX/sup/$name" || exit 1
  git -C "$BOX/sup/$name" remote add origin "https://github.com/fixture/$name.git" || exit 1
done
start suba "$BOX/sup/suba"
stop
assert_eq "True" "$(registry '"fixture/suba" in r')" "AC8 fixture: the first submodule is registered"
start subb "$BOX/sup/subb"
page / "$F"
assert_eq "fixture/subb" "$(q "$F" scope)" "AC8 a sibling submodule opens under its own name"
assert_eq "$BOX/sup/subb/talos.pipeline.json" "$(q "$F" shown project path)" "AC8 on its own file"
assert_eq "True" "$(registry '"fixture/subb" in r')" "AC8 and is added"
stop

# Control: a linked worktree is its main checkout, which is already listed.
git -C "$BOX/alpha" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m x || exit 1
git -C "$BOX/alpha" worktree add -q --detach "$BOX/alpha-wt" || exit 1
cp "$INDEX" "$BOX/index.before"
start wt "$BOX/alpha-wt"
page / "$F"
assert_eq "fixture/alpha" "$(q "$F" scope)" "AC8 control: a worktree opens as its listed main checkout"
assert_eq "yes" "$(cmp -s "$BOX/index.before" "$INDEX" && echo yes)" "AC8 control: and adds nothing"
stop

finish
