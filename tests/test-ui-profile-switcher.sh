#!/usr/bin/env bash
# test-ui-profile-switcher.sh -- the profile switcher in the shared header and
# the New profile card (#1339, folding #1297).
#   AC1 the Dashboard page's header orders brand, project switcher, title, run
#       pill, Dashboard and Settings tabs, the profile control, the updated meta
#       and the theme switch, which is last
#   AC2 the Settings page's header puts the profile control right after the
#       Settings tab, before the Saves to picker, and the theme switch last
#   AC3 with two profiles the control names the resolved one and lists both,
#       marking only it; a switch writes projects.<slug>.agents.profile in the
#       user file, leaves every other value alone, and `talos.sh env` prints it
#   AC4 with a live lane the control is disabled with the reason, the switch
#       answers 409, and the user file is byte-identical
#   AC5 the Global and a project page each end .pcards with a New profile card
#       holding the five fields, a Create button and the file it saves to
#   AC6 a create for beta/pi/adapter/m1 from the Global page writes exactly
#       those three keys and leaves every other value alone
#   AC7 the same create posted for a project page with Saves to the project file
#       writes into its talos.pipeline.json and leaves the user file untouched
#   AC8 a create whose name already exists is refused with the existing message
#   AC9 a create whose endpoint carries a user name or password is refused
#   AC10 a project page renders Duplicate on each card; a duplicate writes into
#       the file Saves to names
#   AC11 a new_profile save with only a name still writes {}
#   AC12 and AC13 are prose.
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read or written. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
mkdir -p "$GHOME/maps" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
REPO="$(cd "$REPO" && pwd -P)"

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

GFILE="$GHOME/talos.pipeline.json"
PFILE="$REPO/talos.pipeline.json"
# The fixture's p2 runs pi, and CI has no real pi CLI (#1339): expose only the
# pi stub, so the test's own requests still reach the local server through the
# real curl.
BIN="$SANDBOX/bin"
mkdir -p "$BIN" && ln -sf "$STUBS_DIR/pi" "$BIN/pi" || exit 1
cat > "$GFILE" <<'JSON'
{"_note": "kept", "limits": {"max_fix_attempts": 5},
 "agents": {"profile": "p1", "model": "sonnet", "_note_model": "kept too",
            "profiles": {"p1": {"runner": "claude", "model": "m-p1"},
                         "p2": {"runner": "pi", "model": "m-p2"}}}}
JSON
printf '%s\n' '{"merge": {"required_checks": ["ci"]}, "_note": "project"}' > "$PFILE"

# j.py <verb> <file> ...: the JSON the tests read and build.
cat > "$SANDBOX/j.py" <<'PY'
import datetime, hashlib, json, os, sys

verb, args = sys.argv[1], sys.argv[2:]

def load(path):
    with open(path, encoding="utf-8") as handle:
        return json.load(handle)

def sha(path):
    if not os.path.exists(path):
        return ""
    with open(path, "rb") as handle:
        return hashlib.sha256(handle.read()).hexdigest()

if verb == "body":        # <target> <path> <changes json> [sha]
    base = args[3] if len(args) > 3 else sha(args[1])
    print(json.dumps({"files": [{"file": args[0], "path": args[1], "sha256": base,
                                 "changes": json.loads(args[2])}]}))
elif verb == "get":       # <file> <dotted key>: the JSON value, or MISSING
    node = load(args[0])
    for part in args[1].split("."):
        if not isinstance(node, dict) or part not in node:
            print("MISSING")
            sys.exit(0)
        node = node[part]
    print(json.dumps(node, sort_keys=True))
elif verb == "same_but":  # <before> <after> <dotted key>: equal once the key is dropped
    before, after = load(args[0]), load(args[1])
    parts = args[2].split(".")
    chain = [after]
    for part in parts[:-1]:
        chain.append(chain[-1][part])
    del chain[-1][parts[-1]]
    for i in range(len(parts) - 1, 0, -1):  # a mapping the key's write created
        node = before
        for part in parts[:i]:
            node = node.get(part) if isinstance(node, dict) else None
        if node is None and chain[i] == {}:
            del chain[i - 1][parts[i - 1]]
    try:
        print("yes" if json.dumps(before) == json.dumps(after) else "no: " + json.dumps(after))
    except (KeyError, TypeError) as error:
        print("no: the key is not there (%s)" % type(error).__name__)
elif verb == "lane":      # <file> <worktree> <issue> <pid> <age in seconds>
    ts = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(seconds=int(args[4]))
    with open(args[0], "w") as handle:
        json.dump({"worktree": args[1], "issue": int(args[2]), "role": "qa",
                   "pid": int(args[3]), "ts": ts.strftime("%Y-%m-%dT%H:%M:%SZ")}, handle)
PY
j() { python3 -I "$SANDBOX/j.py" "$@"; }

# q.py <verb> <page> ...: the pieces of a rendered page.
cat > "$SANDBOX/q.py" <<'PY'
import re, sys

def read(path):
    with open(path, encoding="utf-8") as handle:
        return handle.read()

def header(html):
    found = re.search(r"<header[^>]*>(.*?)</header>", html, re.S)
    return found.group(1) if found else ""

def block(html, marker, tag="div"):
    """The whole outermost <tag> holding marker, by tag depth."""
    hit = html.find(marker)
    if hit < 0:
        return ""
    start = html.rfind("<" + tag, 0, hit + 1)
    if start < 0:
        return ""
    depth, end = 0, start
    for found in re.finditer(r"<(/?)%s\b" % tag, html[start:]):
        depth += -1 if found.group(1) else 1
        end = start + found.end()
        if depth == 0:
            return html[start:html.find(">", end) + 1]
    return ""

verb, html = sys.argv[1], read(sys.argv[2])
if verb == "order":      # <marker>...: ok, or the first marker out of place
    text, prev, verdict = header(html), -1, "ok"
    if not text:
        verdict = "no-header"
    for marker in sys.argv[3:]:
        at = text.find(marker)
        if at < 0:
            verdict = "MISSING " + marker
            break
        if at <= prev:
            verdict = "OUT-OF-ORDER " + marker
            break
        prev = at
    print(verdict)
elif verb == "gap":      # <after marker> <before marker>: the text between them
    text = header(html)
    left = text.find(sys.argv[3])
    right = text.find(sys.argv[4], left + 1)
    print(text[left + len(sys.argv[3]):right].strip() if 0 <= left < right else "NO-GAP")
elif verb == "control":  # the profile dropdown: its label, items and disabled mark
    ctl = block(html, "profile-dd", "details")
    label = re.search(r'<summary class="dd-btn"[^>]*>(.*?)<span class="caret">', ctl, re.S)
    label = re.sub(r"<[^>]*>", "", label.group(1)).strip() if label else ""
    items = re.findall(r'data-switch-profile="([^"]*)"[^>]*?aria-current="([^"]*)"', ctl)
    print("label=" + label)
    print("items=" + ",".join(name + ":" + cur for name, cur in items))
    print("disabled=" + ("yes" if "profile-dd disabled" in ctl else "no"))
elif verb == "newcard":  # the New profile card: its fields, button and file line
    cards = block(html, 'class="pcards"')
    card = block(html, "data-new-profile")
    fields = re.findall(r'data-field="([^"]*)"', card)
    to = re.search(r"data-to-file[^>]*>(.*?)<", card, re.S)
    tail = cards[cards.find(card) + len(card):] if card and card in cards else "NO-CARD"
    picker = re.search(r'<select id="saves-to"[^>]*>(.*?)</select>', html, re.S)
    chosen = re.search(r'<option value="([^"]*)" selected', picker.group(1)) if picker else None
    print("in-pcards=" + ("yes" if card and card in cards else "no"))
    print("last=" + ("yes" if card and "pcard" not in tail else "no"))
    print("fields=" + ",".join(fields))
    print("create=" + ("yes" if 'data-op="create_profile"' in card else "no"))
    print("to=" + (to.group(1).strip() if to else "NO-FILE"))
    pre = re.search(r'data-prefix="([^"]*)"', card)
    print("prefix=" + (pre.group(1) if pre else ""))
    print("picker=" + (chosen.group(1) if chosen else "NO-PICKER"))
elif verb == "dups":     # cards and duplicate controls in the profile grid
    cards = block(html, 'class="pcards"')
    import re as _re
    numbered = cards.count('data-profile="')
    print("cards=%d dups=%d every=%s" % (numbered, cards.count('data-op="duplicate_profile"'),
                                        "yes" if numbered and cards.count('data-op="duplicate_profile"') == numbered else "no"))
PY
q() { python3 -I "$SANDBOX/q.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

snap() { cp "$1" "$SANDBOX/snap.json"; }
unchanged() { if cmp -s "$SANDBOX/snap.json" "$1"; then echo yes; else echo no; fi; }

# ── AC1: the Dashboard page's header order ──────────────────────────────────
( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map.out" 2> "$SANDBOX/map.err"
RC=$?
assert_eq "0" "$RC" "AC1 the map renders" "$(cat "$SANDBOX/map.err")"
MAP="$GHOME/maps/acme-widget.html"
assert_file_exists "$MAP" "AC1 the map page is written"
assert_eq "ok" "$(q order "$MAP" 'class="brand"' 'class="dd"' '<h1>' 'class="pill' 'class="tabs"' \
  'profile-dd' '<span class="meta">updated' 'class="themes"')" \
  "AC1 the Dashboard header orders brand, switcher, title, pill, tabs, profile control, updated meta, theme (theme last)"

# ── the server every page below comes from ─────────────────────────────────
exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
SRV_OUT="$SANDBOX/server.out"
: > "$SRV_OUT"
( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/server.err" &
SRV_PID=$!
PIDS="$SRV_PID"
wait_until 10 started
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
PORT="${HOSTPORT##*:}"
TOKEN="${URL##*\?t=}"
COOKIE="talos_settings=$TOKEN"
ORIGIN="http://127.0.0.1:$PORT"
req() { curl -s --max-time 30 --noproxy '*' "$@"; }
RESP="$SANDBOX/resp.txt"
HDR="$SANDBOX/resp.hdr"
page() { req -b "$COOKIE" "$BASE$1"; }
# switch <profile>: post the switch form as the page would; prints the status.
switch() {
  : > "$RESP"; : > "$HDR"
  req -o "$RESP" -D "$HDR" -w '%{http_code}' -b "$COOKIE" -H "Origin: $ORIGIN" \
    --data-urlencode "project=acme/widget" --data-urlencode "profile=$1" "$BASE/profile"
}
# save <project|global|""> <file> <changes json>: a save based on the file now.
save() {
  local _body
  _body="$(j body "$2" "$3" "$4")"
  if [ -n "$1" ]; then
    _body="$(python3 -I -c 'import json,sys; b=json.loads(sys.argv[1]); b["project"]=sys.argv[2]; print(json.dumps(b))' "$_body" "$1")"
  fi
  : > "$RESP"
  printf '%s' "$_body" | req -o "$RESP" -w '%{http_code}' -b "$COOKIE" -H "Origin: $ORIGIN" \
    -H 'Content-Type: application/json' --data-binary @- "$BASE/save"
}
resp() { cat "$RESP"; }

assert_eq "yes" "$([ -n "$TOKEN" ] && [ -n "$PORT" ] && echo yes)" "fixture: the launch line carries the port and token"

# ── AC2: the Settings page's header order ───────────────────────────────────
PAGE="$SANDBOX/project.html"
page "/project/acme/widget" > "$PAGE"
assert_eq "ok" "$(q order "$PAGE" 'class="brand"' 'class="picker"' 'class="tabs"' 'profile-dd' \
  'saves-to' 'class="themes"')" \
  "AC2 the Settings header orders brand, switcher, tabs, profile control, Saves to, theme (theme last)"
assert_eq "" "$(q gap "$PAGE" '</nav>' '<details class="dd profile-dd')" \
  "AC2 the profile control follows the Settings tab with nothing between"

# ── AC5: the New profile card on both pages ────────────────────────────────
GLOBAL="$SANDBOX/global.html"
page "/global" > "$GLOBAL"
OUT="$(q newcard "$GLOBAL")"
assert_contains "$OUT" "in-pcards=yes" "AC5 the Global page's New profile card is inside .pcards"
assert_contains "$OUT" "last=yes" "AC5 it is the last card of the grid"
assert_contains "$OUT" "fields=name,runner,mode,model,endpoint" "AC5 it holds name, runner, mode, model and endpoint"
assert_contains "$OUT" "create=yes" "AC5 it has a Create button"
assert_contains "$OUT" "to=$GFILE" "AC5 the Global card names the file it saves to"
page "/project/acme/widget" > "$PAGE"
OUT="$(q newcard "$PAGE")"
assert_contains "$OUT" "in-pcards=yes" "AC5 the project page's New profile card is inside .pcards"
assert_contains "$OUT" "last=yes" "AC5 it is the last card of the grid"
assert_contains "$OUT" "fields=name,runner,mode,model,endpoint" "AC5 it holds the five fields"
assert_contains "$OUT" "create=yes" "AC5 it has a Create button"
assert_eq "to=$PFILE" "$(printf '%s\n' "$OUT" | grep '^to=')" \
  "AC5 the project card names the file Saves to names (the project file by default)"

# ── AC3: the control, and a switch that writes the user file ────────────────
OUT="$(q control "$PAGE")"
assert_contains "$OUT" "label=Profile: p1" "AC3 the control names the resolved profile"
assert_contains "$OUT" "p1:true" "AC3 it marks p1 as resolved"
assert_contains "$OUT" "p2:false" "AC3 it lists p2 unmarked"
snap "$GFILE"
assert_eq "303" "$(switch p2)" "AC3 the switch answers 303"
assert_contains "$(cat "$HDR")" "Location: /project/acme/widget" "AC3 it redirects to the project page"
assert_eq '"p2"' "$(j get "$GFILE" 'projects.acme/widget.agents.profile')" \
  "AC3 it writes projects.<slug>.agents.profile"
assert_eq "yes" "$(j same_but "$SANDBOX/snap.json" "$GFILE" 'projects.acme/widget.agents.profile')" \
  "AC3 every other key's value is unchanged"
assert_contains "$( cd "$REPO" && PATH="$BIN:$PATH" bash "$TALOS" env 2>/dev/null )" "PROFILE=p2" \
  "AC3 talos.sh env prints the switched profile"
PAGE="$SANDBOX/project2.html"
page "/project/acme/widget" > "$PAGE"
assert_contains "$(q control "$PAGE")" "label=Profile: p2" "AC3 the page then shows the new profile"

# ── AC3: the control lists the loader's merged profiles ────────────────────
# A profile defined in the user file's projects.<slug> section (what the New
# profile card writes for "me, in this project") is part of the merged config:
# the control must list it and mark it when the project resolves it, never
# keep a second list built from the files' top-level agents.profiles.
snap "$GFILE"
python3 -I - "$GFILE" <<'PY'
import json, sys
path = sys.argv[1]
with open(path, encoding="utf-8") as handle:
    data = json.load(handle)
agents = data.setdefault("projects", {}).setdefault("acme/widget", {}).setdefault("agents", {})
agents.setdefault("profiles", {})["p3"] = {"runner": "claude", "model": "m-p3"}
agents["profile"] = "p3"
with open(path, "w", encoding="utf-8") as handle:
    json.dump(data, handle)
PY
page "/project/acme/widget" > "$PAGE"
OUT="$(q control "$PAGE")"
assert_contains "$OUT" "label=Profile: p3" "AC3 the control names a project-section profile the loader resolves"
assert_contains "$OUT" "p3:true" "AC3 it marks that profile resolved"
assert_contains "$OUT" "p1:false" "AC3 it lists the global profile unmarked"
assert_contains "$OUT" "p2:false" "AC3 it lists the other global profile unmarked"
cp "$SANDBOX/snap.json" "$GFILE"

# ── AC4: refused while a run is live ────────────────────────────────────────
mkdir -p "$REPO/.git/talos/lanes" "$GHOME/maps" || exit 1
if [ ! -f "$GHOME/maps/index.json" ]; then
  printf '{"acme/widget": {"file": "acme-widget.html", "root": "%s"}}\n' "$REPO" > "$GHOME/maps/index.json"
fi
LANE="$REPO/.git/talos/lanes/aaaaaaaaaaaa.json"
j lane "$LANE" "$REPO" 42 "$$" 0
page "/project/acme/widget" > "$PAGE"
OUT="$(q control "$PAGE")"
assert_contains "$OUT" "disabled=yes" "AC4 the control is disabled during a run"
assert_contains "$(cat "$PAGE")" "A run is in flight; switch when it ends" "AC4 it gives the reason"
snap "$GFILE"
assert_eq "409" "$(switch p1)" "AC4 the switch answers 409"
assert_contains "$(cat "$RESP")" "run going: acme/widget issue #42" "AC4 the refusal names the run"
assert_eq "yes" "$(unchanged "$GFILE")" "AC4 the user file is byte-identical afterwards"
rm -f "${LANE:?}"

# ── AC11: a name-only create still writes {} (must not change) ─────────────
assert_eq "200" "$(save "" global "$GFILE" '[{"op": "new_profile", "name": "delta"}]')" \
  "AC11 a name-only new_profile saves"
assert_eq "{}" "$(j get "$GFILE" agents.profiles.delta)" "AC11 it writes an empty profile"

# ── AC8: a duplicate name is refused (must not change) ─────────────────────
snap "$GFILE"
assert_eq "422" "$(save "" global "$GFILE" '[{"op": "new_profile", "name": "p1"}]')" \
  "AC8 a create for an existing name is refused"
assert_contains "$(resp)" "a profile of that name already exists" "AC8 with the existing message"
assert_eq "yes" "$(unchanged "$GFILE")" "AC8 the file is unchanged"

# ── AC6: a create from the Global page ─────────────────────────────────────
assert_contains "$(q newcard "$GLOBAL")" "fields=name,runner,mode,model,endpoint" \
  "AC6 the Global page's New profile card offers every field a create saves"
snap "$GFILE"
CREATE='[{"op": "new_profile", "name": "beta", "prefix": ""},
         {"op": "set", "key": "agents.profiles.beta.runner", "value": "pi"},
         {"op": "set", "key": "agents.profiles.beta.mode", "value": "adapter"},
         {"op": "set", "key": "agents.profiles.beta.model", "value": "m1"}]'
assert_eq "200" "$(save "" global "$GFILE" "$CREATE")" "AC6 the create saves"
assert_eq '{"mode": "adapter", "model": "m1", "runner": "pi"}' "$(j get "$GFILE" agents.profiles.beta)" \
  "AC6 the profile holds exactly the three keys"
assert_eq "MISSING" "$(j get "$GFILE" agents.profiles.beta.base_url)" "AC6 the empty endpoint writes no key"
assert_eq "yes" "$(j same_but "$SANDBOX/snap.json" "$GFILE" agents.profiles.beta)" \
  "AC6 every other key's value is unchanged"

# ── AC7: the same create on a project page, Saves to the project file ──────
assert_contains "$(q newcard "$PAGE")" "fields=name,runner,mode,model,endpoint" \
  "AC7 the project page's New profile card offers every field a create saves"
snap "$GFILE"
assert_eq "200" "$(save acme/widget project "$PFILE" "$CREATE")" "AC7 the project create saves"
assert_eq '{"mode": "adapter", "model": "m1", "runner": "pi"}' "$(j get "$PFILE" agents.profiles.beta)" \
  "AC7 the profile is in the project's talos.pipeline.json"
assert_eq "yes" "$(unchanged "$GFILE")" "AC7 the user file is byte-identical"

# ── AC9: an endpoint carrying credentials is refused ───────────────────────
snap "$GFILE"
BAD='[{"op": "new_profile", "name": "gamma", "prefix": ""},
      {"op": "set", "key": "agents.profiles.gamma.base_url", "value": "http://user:pass@host"}]'
assert_eq "422" "$(save "" global "$GFILE" "$BAD")" "AC9 a credentialed endpoint is refused"
assert_contains "$(resp)" "agents.profiles.gamma.base_url must not carry a user name or password" \
  "AC9 the refusal names the key and the reason"
assert_eq "yes" "$(unchanged "$GFILE")" "AC9 nothing is written"

# A plain endpoint keeps working, and every URL the parser refuses or that
# carries user info is refused too (fail closed, never a silent write).
snap "$GFILE"
OK='[{"op": "new_profile", "name": "okep", "prefix": ""},
      {"op": "set", "key": "agents.profiles.okep.base_url", "value": "http://127.0.0.1:9000/v1"}]'
assert_eq "200" "$(save "" global "$GFILE" "$OK")" "AC9 a plain endpoint URL is written"
assert_eq '"http://127.0.0.1:9000/v1"' "$(j get "$GFILE" agents.profiles.okep.base_url)" \
  "AC9 the plain endpoint keeps its value"
for row in "ipv6|http://user:pass@[::1" "multi_at|http://user@pass@host" "garbage|not a url"; do
  label="${row%%|*}"; value="${row#*|}"
  BAD="$(printf '[{"op": "new_profile", "name": "bad-%s", "prefix": ""},{"op": "set", "key": "agents.profiles.bad-%s.base_url", "value": %s}]' \
    "$label" "$label" "$(python3 -I -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$value")")"
  snap "$GFILE"
  assert_eq "422" "$(save "" global "$GFILE" "$BAD")" "AC9 $label is refused"
  assert_contains "$(resp)" "agents.profiles.bad-$label.base_url" "AC9 $label names the key"
  assert_eq "yes" "$(unchanged "$GFILE")" "AC9 $label writes nothing"
done

# ── AC10: Duplicate on a project page, into the file Saves to names ────────
page "/project/acme/widget" > "$PAGE"
assert_contains "$(q dups "$PAGE")" "every=yes" "AC10 every profile card carries a Duplicate control"
PREFIX="$(q newcard "$PAGE" | sed -n 's/^prefix=//p')"
assert_eq "projects.acme/widget" "$PREFIX" "AC10 the card names the section Saves to writes under"
snap "$GFILE"
DUP="$(printf '[{"op": "duplicate_profile", "from": "p1", "name": "copy1", "prefix": "%s"}]' "$PREFIX")"
assert_eq "200" "$(save acme/widget global "$GFILE" "$DUP")" "AC10 the duplicate saves"
assert_eq '{"model": "m-p1", "runner": "claude"}' \
  "$(j get "$GFILE" 'projects.acme/widget.agents.profiles.copy1')" \
  "AC10 the copy lands in the file Saves to names (the user file's project section)"
assert_eq "MISSING" "$(j get "$GFILE" agents.profiles.copy1)" "AC10 it does not land at the user file's top level"
assert_eq "yes" "$(j same_but "$SANDBOX/snap.json" "$GFILE" 'projects.acme/widget.agents.profiles.copy1')" \
  "AC10 every other key's value is unchanged"

# A duplicate from a project page whose Saves to is the project file still
# finds a profile the user file holds: the card shows the merged profile.
snap "$GFILE"
DUP='[{"op": "duplicate_profile", "from": "p1", "name": "copy2"}]'
assert_eq "200" "$(save acme/widget project "$PFILE" "$DUP")" \
  "AC10 a user-file profile duplicates into the project file"
assert_eq '{"model": "m-p1", "runner": "claude"}' "$(j get "$PFILE" agents.profiles.copy2)" \
  "AC10 the copy of the merged profile lands in the project file"
assert_eq "yes" "$(unchanged "$GFILE")" "AC10 the user file is unchanged"

kill "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null

finish
