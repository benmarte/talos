#!/usr/bin/env bash
# test-settings-secret-mask-1169.sh -- the settings page never puts a literal
# secret into its form pages and never writes one, or the mask, back (#1169).
#   AC1  a literal in a secret-typed key shows as <masked> on the form pages
#   AC2  an env:NAME reference there shows as written, never resolved
#   AC3  POST /save refuses a set of a secret-typed key that is not env:NAME
#   AC4  the Raw JSON page still shows the file as written
# AC5 is prose.
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read or written. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
mkdir -p "$GHOME" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
REPO="$(cd "$REPO" && pwd -P)"

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY
export DISCORD_HOOK_1169="resolved-value-1169"

GFILE="$GHOME/talos.pipeline.json"
PFILE="$REPO/talos.pipeline.json"
cat > "$GFILE" <<'JSON'
{"notifications": {"slack": {"webhook": "plain-literal-1169"}, "discord": {"webhook": "env:DISCORD_HOOK_1169"}}}
JSON
printf '%s\n' '{"notifications": {"teams": {"webhook": "project-literal-1169"}}}' > "$PFILE"

# q.py <html-file> <verb> <key>: read the page's markup, never its layout.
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
verb, key = sys.argv[2], sys.argv[3]

for row in t.root.walk():
    if row.tag != "tr" or row.attrs.get("data-key") != key:
        continue
    cells = [c for c in row.kids if isinstance(c, Node) and c.tag == "td"]
    if verb == "value":       # the Value / In effect cell
        print(cells[1].text())
    elif verb == "columns":   # a project page's "<global>|<project>"
        print("%s|%s" % (cells[3].text(), cells[4].text()))
    elif verb == "edit":      # "<data-old or -> value=<field value> placeholder=<p>"
        for span in cells[-1].walk():
            if "data-path" in span.attrs:
                field = [n for n in span.walk() if n.tag in ("input", "textarea")][0]
                value = field.attrs.get("value", "") if field.tag == "input" else field.text()
                print("%s value=%s placeholder=%s" % (span.attrs.get("data-old", "-"), value,
                                                      field.attrs.get("placeholder", "")))

PY
q() { python3 -I "$SANDBOX/q.py" "$@"; }

# j.py <verb> <file> ...
cat > "$SANDBOX/j.py" <<'PY'
import hashlib, json, sys

verb, args = sys.argv[1], sys.argv[2:]
if verb == "body":        # <target> <path> <changes json>
    with open(args[1], "rb") as handle:
        sha = hashlib.sha256(handle.read()).hexdigest()
    print(json.dumps({"files": [{"file": args[0], "path": args[1], "sha256": sha,
                                 "changes": json.loads(args[2])}]}))
elif verb == "get":       # <file> <dotted key>: the JSON value, or MISSING
    with open(args[0], encoding="utf-8") as handle:
        node = json.load(handle)
    for part in args[1].split("."):
        if not isinstance(node, dict) or part not in node:
            print("MISSING")
            sys.exit(0)
        node = node[part]
    print(json.dumps(node))
PY
j() { python3 -I "$SANDBOX/j.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
SRV_OUT="$SANDBOX/server.out"
: > "$SRV_OUT"
( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/server.err" &
SRV_PID=$!
PIDS="$SRV_PID"
wait_until 10 started
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
# The launch line names a page (#1237), so the origin is what is left after the
# query and the path are dropped -- not everything before "?t=".
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
PORT="${HOSTPORT##*:}"
TOKEN="${URL##*\?t=}"
req() { curl -s --max-time 30 --noproxy '*' "$@"; }
# page <name> <path>: the page, as the cookie's holder gets it.
page() { req -b "talos_settings=$TOKEN" "$BASE$2" > "$SANDBOX/$1.html"; }
RESP="$SANDBOX/resp.json"
# save <global|project> <changes json>: POST /save on the file as it is now.
save() {
  local _f="$GFILE"
  [ "$1" = project ] && _f="$PFILE"
  : > "$RESP"
  j body "$1" "$_f" "$2" | req -o "$RESP" -w '%{http_code}' -b "talos_settings=$TOKEN" \
    -H "Origin: http://127.0.0.1:$PORT" -H 'Content-Type: application/json' --data-binary @- "$BASE/save"
}
resp() { cat "$RESP"; }
snap() { cp "$1" "$SANDBOX/snap.json"; }
unchanged() { if cmp -s "$SANDBOX/snap.json" "$1"; then echo yes; else echo no; fi; }

page global /global
page project /project/acme/widget
G="$SANDBOX/global.html"
P="$SANDBOX/project.html"
SLACK=notifications.slack.webhook
DISCORD=notifications.discord.webhook
TEAMS=notifications.teams.webhook
MASKED_OLD='"<masked>"'

# ── AC1: a literal in a secret-typed key ─────────────────────────────────────
assert_eq "<masked>" "$(q "$G" value $SLACK)" "AC1 the Global page's value cell shows <masked>"
assert_eq "$MASKED_OLD value= placeholder=unset" "$(q "$G" edit $SLACK)" "AC1 its edit control holds the mask in data-old and an empty field"
assert_not_contains "$(cat "$G")" "plain-literal-1169" "AC1 the literal is nowhere in the Global page"
assert_eq "<masked>" "$(q "$P" value $SLACK)" "AC1 a project page's In effect cell masks the global literal"
assert_eq "<masked>|-" "$(q "$P" columns $SLACK)" "AC1 ... and so does the Global column"
assert_eq "- value= placeholder=<masked>" "$(q "$P" edit $SLACK)" "AC1 ... and the project field's inherited hint"
assert_eq "<masked>" "$(q "$P" value $TEAMS)" "AC1 a project literal shows <masked> in effect"
assert_eq "-|<masked>" "$(q "$P" columns $TEAMS)" "AC1 ... and in the Project column"
assert_eq "$MASKED_OLD value= placeholder=unset" "$(q "$P" edit $TEAMS)" "AC1 ... with the mask in data-old and an empty field"
assert_not_contains "$(cat "$P")" "plain-literal-1169" "AC1 the global literal is nowhere in the project page"
assert_not_contains "$(cat "$P")" "project-literal-1169" "AC1 the project literal is nowhere in the project page"

# ── AC2: an env: reference ───────────────────────────────────────────────────
REF='env:DISCORD_HOOK_1169'
assert_eq "$REF" "$(q "$G" value $DISCORD)" "AC2 the Global page's value cell shows the reference as written"
assert_eq "\"$REF\" value=$REF placeholder=unset" "$(q "$G" edit $DISCORD)" "AC2 ... and so do data-old and the field"
assert_eq "$REF" "$(q "$P" value $DISCORD)" "AC2 a project page's In effect cell shows it as written"
assert_eq "$REF|-" "$(q "$P" columns $DISCORD)" "AC2 ... and so does the Global column"
assert_not_contains "$(cat "$G" "$P")" "resolved-value-1169" "AC2 the reference is never resolved"
assert_eq "unset" "$(q "$G" value notifications.buzz.bot_key)" "AC2 a key no file sets still reads unset"

# ── AC4: Raw JSON shows the file as written ──────────────────────────────────
page rawg "/json?file=global"
page rawp "/json?project=acme%2Fwidget"
assert_contains "$(cat "$SANDBOX/rawg.html")" "plain-literal-1169" "AC4 the Raw JSON page shows the global literal"
assert_contains "$(cat "$SANDBOX/rawp.html")" "project-literal-1169" "AC4 ... and the project one"
assert_not_contains "$(cat "$SANDBOX/rawg.html")" "&lt;masked&gt;" "AC4 ... with no mask to be saved over it"

# ── AC3: what a save may write to a secret-typed key ─────────────────────────
refused() {  # <label> <global|project> <key the message names> <changes json>
  local _f="$GFILE"
  [ "$2" = project ] && _f="$PFILE"
  snap "$_f"
  assert_eq "422" "$(save "$2" "$4")" "AC3 $1 is refused"
  assert_contains "$(resp)" "$3" "AC3 $1: the refusal names the key"
  assert_not_contains "$(resp)" "typed-1169" "AC3 $1: the refusal never echoes the value"
  assert_eq "yes" "$(unchanged "$_f")" "AC3 $1: the file is byte-identical"
}
refused "a literal" global $SLACK '[{"op": "set", "key": "notifications.slack.webhook", "value": "typed-1169"}]'
refused "the string <masked>" global $SLACK '[{"op": "set", "key": "notifications.slack.webhook", "value": "<masked>"}]'
refused "a malformed reference" global $DISCORD '[{"op": "set", "key": "notifications.discord.webhook", "value": "env:typed-1169"}]'
refused "a literal in the project file" project $TEAMS '[{"op": "set", "key": "notifications.teams.webhook", "value": "typed-1169"}]'
refused "a list" global $SLACK '[{"op": "set", "key": "notifications.slack.webhook", "value": ["typed-1169"]}]'
refused "a literal inside a parent mapping" global $SLACK '[{"op": "set", "key": "notifications.slack", "value": {"webhook": "typed-1169"}}]'
refused "a key under a secret key" project notifications.buzz.bot_key '[{"op": "set", "key": "notifications.buzz.bot_key.x", "value": "typed-1169"}]'

assert_eq "200" "$(save global '[{"op": "set", "key": "notifications.slack.webhook", "value": "env:SLACK_HOOK_1169"}]')" "AC3 a well-formed reference is saved"
assert_eq '"env:SLACK_HOOK_1169"' "$(j get "$GFILE" $SLACK)" "AC3 ... and written as typed"
assert_eq "200" "$(save project '[{"op": "clear", "key": "notifications.teams.webhook"}]')" "AC3 a clear of a secret-typed key is accepted"
assert_eq "MISSING" "$(j get "$PFILE" $TEAMS)" "AC3 ... and the key is gone"

# ── AC1: every other value that is not env:NAME ──────────────────────────────
cat > "$PFILE" <<'JSON'
{"notifications": {"slack": {"bot_token": "env:bad ref-1169"}, "discord": {"bot_token": ["list-literal-1169"]},
                   "buzz": {"bot_key": {"k": "map-literal-1169"}}, "teams": {"webhook": 116911691169}}}
JSON
page odd /project/acme/widget
O="$SANDBOX/odd.html"
for key in notifications.slack.bot_token notifications.discord.bot_token notifications.buzz.bot_key $TEAMS; do
  assert_eq "<masked>" "$(q "$O" value "$key")" "AC1 $key: a value that is not env:NAME shows <masked>"
  assert_eq "$MASKED_OLD value= placeholder=unset" "$(q "$O" edit "$key")" "AC1 $key: and its control holds only the mask"
done
for text in "bad ref-1169" list-literal-1169 map-literal-1169 116911691169; do
  assert_not_contains "$(cat "$O")" "$text" "AC1 '$text' is nowhere in the page"
done

finish
