#!/usr/bin/env bash
# Tests for the raw JSON editor of `talos.sh settings` (#1150): POST /json/check,
# POST /json/move and a raw-text save through POST /save.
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
REPO="$BOX/fixture"
OTHER="$BOX/other"
mkdir -p "$GHOME/maps" "$REPO" "$OTHER" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
git -C "$OTHER" init -q || exit 1
git -C "$OTHER" remote add origin git@github.com:acme/other.git || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY MAX_FIX_ATTEMPTS

GFILE="$GHOME/talos.pipeline.json"
PFILE="$REPO/talos.pipeline.json"
OFILE="$OTHER/talos.pipeline.json"
printf '%s\n' '{"agents": {"model": "sonnet"}}' > "$GFILE"
printf '%s\n' '{"base_branch": "main"}' > "$PFILE"
printf '{"acme/other": {"root": "%s", "file": "acme-other.html"}}\n' "$OTHER" > "$GHOME/maps/index.json"

# j.py <verb> ...: build the page's requests and read its answers.
cat > "$BOX/j.py" <<'PY'
import hashlib, json, os, sys

verb, args = sys.argv[1], sys.argv[2:]

def load(path):
    with open(path, encoding="utf-8") as handle:
        return json.load(handle)

def read(path):
    with open(path, encoding="utf-8", newline="") as handle:
        return handle.read()

def sha(path):
    if not os.path.exists(path):
        return ""
    with open(path, "rb") as handle:
        return hashlib.sha256(handle.read()).hexdigest()

def dig(node, key):
    for part in key.split("."):
        if not isinstance(node, dict) or part not in node:
            return "MISSING"
        node = node[part]
    return json.dumps(node, sort_keys=True)

def entry(target, path, changes):
    return {"file": target, "path": path, "sha256": sha(path), "changes": changes}

if verb == "raw":           # <target> <path> <text file>: a raw-JSON draft
    print(json.dumps({"files": [entry(args[0], args[1], [{"op": "replace", "text": read(args[2])}])]}))
elif verb == "form":        # <target> <path> <changes json>
    print(json.dumps({"files": [entry(args[0], args[1], json.loads(args[2]))]}))
elif verb == "raw_then":    # <target> <path> <text file> <changes json>: raw edit, then the form
    print(json.dumps({"files": [entry(args[0], args[1],
                                      [{"op": "replace", "text": read(args[2])}] + json.loads(args[3]))]}))
elif verb == "problems":    # <resp>: "<severity> <file> <line> <key> <suggestion>" per problem
    for p in load(args[0])["problems"]:
        print(p["severity"], p["file"], p.get("line"), p.get("key"), p.get("suggestion"))
elif verb == "message":     # <resp>: every problem's message
    for p in load(args[0])["problems"]:
        print(p["message"])
elif verb == "check":       # <resp> <name>: the state of one line of the checks list
    print(" ".join(c["state"] for c in load(args[0])["checks"] if c["name"] == args[1]))
elif verb == "text":        # <resp> <target> <out file>: a file's draft text
    for f in load(args[0])["files"]:
        if f["file"] == args[1]:
            with open(args[2], "w", encoding="utf-8", newline="") as handle:
                handle.write(f["text"])
elif verb == "draft_key":   # <resp> <target> <dotted key>: the key in a file's draft text
    for f in load(args[0])["files"]:
        if f["file"] == args[1]:
            print(dig(json.loads(f["text"]), args[2]))
elif verb == "drafts":      # <resp> <project>: the returned drafts as a save request
    data = load(args[0])
    print(json.dumps({"project": args[1], "files": [
        {k: f[k] for k in ("file", "path", "sha256", "changes")} for f in data["files"]]}))
elif verb == "saved":       # <resp>: the files a save wrote
    print(" ".join(sorted(s["file"] for s in load(args[0])["saved"])))
elif verb == "get":         # <file> <dotted key>
    print(dig(load(args[0]), args[1]))
elif verb == "edit":        # <text file> <key> <value json>: add a top-level key to the text
    data = json.loads(read(args[0]))
    data[args[1]] = json.loads(args[2])
    with open(args[0], "w", encoding="utf-8") as handle:
        handle.write(json.dumps(data, indent=2) + "\n")
PY
j() { python3 -I "$BOX/j.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
SRV_OUT="$BOX/server.out"
: > "$SRV_OUT"
( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$BOX/server.err" &
SRV_PID=$!
PIDS="$SRV_PID"
wait_until 20 started
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
# The launch line names a page (#1237), so the origin is what is left after the
# query and the path are dropped -- not everything before "?t=".
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
PORT="${HOSTPORT##*:}"
TOKEN="${URL##*\?t=}"
req() { curl -s --max-time 30 --noproxy '*' "$@"; }
RESP="$BOX/resp.json"
# post <path> <body>: as the page does; prints the status, the body is in $RESP.
post() {
  : > "$RESP"
  printf '%s' "$2" | req -o "$RESP" -w '%{http_code}' -b "talos_settings=$TOKEN" \
    -H "Origin: http://127.0.0.1:$PORT" -H 'Content-Type: application/json' --data-binary @- "$BASE$1"
}
resp() { cat "$RESP"; }
snap() { cp "$1" "$BOX/snap.json"; }
unchanged() { if cmp -s "$BOX/snap.json" "$1"; then echo yes; else echo no; fi; }
saves() { grep -c '^settings: saved ' "$SRV_OUT"; }

# ── AC1: a repo-only key in the global file ──────────────────────────────────
TEXT="$BOX/text.json"
cat > "$TEXT" <<'JSON'
{
  "_note": "fixture",
  "agents": {
    "model": "sonnet"
  },
  "limits": {
    "max_fix_attempts": 3,
    "max_total_dispatches": 8
  },
  "hooks": {
    "timeout_s": 30
  },
  "pr": {
    "draft": true
  },
  "execution": {
    "orchestrator": "code"
  },


  "verify": {
    "qa_mode": "local"
  }
}
JSON
assert_eq "22:    \"qa_mode\": \"local\"" "$(grep -n qa_mode "$TEXT")" "AC1 fixture: the key is on line 22"
snap "$GFILE"
assert_eq "200" "$(post /json/check "$(j raw global "$GFILE" "$TEXT")")" "AC1 the check answers 200"
assert_eq "error global 22 verify.qa_mode None" "$(j problems "$RESP" 2>&1)" "AC1 one error at line 22 naming the key"
assert_contains "$(j message "$RESP" 2>&1)" "ignoring repo-only key 'verify.qa_mode'" "AC1 the message is the loader's"
assert_eq "failed" "$(j check "$RESP" repo-only 2>&1)" "AC1 the repo-only check of the list fails"
assert_eq "yes" "$(unchanged "$GFILE")" "AC1 a check writes nothing"

# ── AC2: a misspelled key is a warning with a suggestion ─────────────────────
cat > "$TEXT" <<'JSON'
{
  "agents": {
    "model": "sonnet",
    "roles": {
      "reviewer": {
        "model": "opus"
      },
      "qa": {
        "model": "sonnet",

        "stage_timout_s": 900
      }
    }
  }
}
JSON
assert_eq "11:        \"stage_timout_s\": 900" "$(grep -n stage_timout_s "$TEXT")" "AC2 fixture: the key is on line 11"
assert_eq "200" "$(post /json/check "$(j raw global "$GFILE" "$TEXT")")" "AC2 the check answers 200"
assert_eq "warning global 11 agents.roles.qa.stage_timout_s agents.roles.qa.stage_timeout_s" \
  "$(j problems "$RESP" 2>&1)" "AC2 one warning at line 11 with the suggestion"
assert_eq "warning" "$(j check "$RESP" unknown 2>&1)" "AC2 the unknown-keys check warns"
FIX='[{"op": "rename", "key": "agents.roles.qa.stage_timout_s", "to": "agents.roles.qa.stage_timeout_s"}]'
assert_eq "200" "$(post /json/check "$(j raw_then global "$GFILE" "$TEXT" "$FIX")")" "AC2 the Fix it rename checks"
assert_eq "900" "$(j draft_key "$RESP" global agents.roles.qa.stage_timeout_s 2>&1)" "AC2 Fix it renames the key to the suggestion"
assert_eq "" "$(j problems "$RESP" 2>&1)" "AC2 the renamed draft has no problem"
assert_eq "200" "$(post /save "$(j raw global "$GFILE" "$TEXT")")" "AC2 a save with only that warning succeeds"
assert_eq "yes" "$(cmp -s "$TEXT" "$GFILE" && echo yes)" "AC2 the file holds the text as typed"
printf '%s\n' '{"agents": {"model": "sonnet"}}' > "$GFILE"
printf '%s\n' '{"verify": ["npm test"], "verify_commands": ["old"]}' > "$PFILE"
snap "$PFILE"
assert_eq "200" "$(post /json/check "$(j form project "$PFILE" '[]')")" "AC2 a misspelling beside a bare verify list is checked"
assert_eq "warning project 1 verify_commands None" "$(j problems "$RESP" 2>&1)" "AC2 no Fix it onto the bare list's own commands"
FIX='[{"op": "rename", "key": "verify_commands", "to": "verify.commands"}]'
assert_eq "422" "$(post /save "$(j form project "$PFILE" "$FIX")")" "AC2 a rename onto the bare verify list is refused"
assert_contains "$(resp)" "cannot rename it to verify.commands" "AC2 the refusal names the target"
assert_eq "yes" "$(unchanged "$PFILE")" "AC2 and the verify commands are kept"
printf '%s\n' '{"base_branch": "main"}' > "$PFILE"

# ── AC3: text that does not parse ────────────────────────────────────────────
printf '{\n  "agents": {\n    "model": "opus"\n    "effort": "low"\n  }\n}\n' > "$TEXT"
snap "$GFILE"
assert_eq "200" "$(post /json/check "$(j raw global "$GFILE" "$TEXT")")" "AC3 the check answers 200"
assert_eq "error global 4 None None" "$(j problems "$RESP" 2>&1)" "AC3 one error at the parser's line"
assert_eq "failed" "$(j check "$RESP" json 2>&1)" "AC3 the valid-JSON check fails"
assert_eq "422" "$(post /save "$(j raw global "$GFILE" "$TEXT")")" "AC3 the save is refused"
assert_contains "$(resp)" "line 4" "AC3 the refusal names the line"
assert_eq "yes" "$(unchanged "$GFILE")" "AC3 the file is unchanged"

# ── AC4: one draft for the form and the editor ───────────────────────────────
printf '%s\n' '{"agents": {"model": "sonnet"}}' > "$GFILE"
EDITOR="$(req -b "talos_settings=$TOKEN" "$BASE/json?file=global")"
assert_contains "$EDITOR" '&quot;agents&quot;: {&quot;model&quot;: &quot;sonnet&quot;}' "AC4 the editor page shows the file's text"
assert_contains "$EDITOR" 'data-project="acme/other"' "AC4 and lists the other project's file"
FORM='[{"op": "set", "key": "agents.effort", "value": "low"}]'
assert_eq "200" "$(post /json/check "$(j form global "$GFILE" "$FORM")")" "AC4 the editor asks for the form's draft"
assert_eq '"low"' "$(j draft_key "$RESP" global agents.effort 2>&1)" "AC4 the form change shows in the editor's text"
j text "$RESP" global "$TEXT" 2>/dev/null
j edit "$TEXT" _note '"typed in the editor"' 2>/dev/null
BEFORE="$(saves)"
assert_eq "200" "$(post /save "$(j raw global "$GFILE" "$TEXT")")" "AC4 the raw-JSON save of the draft succeeds"
assert_eq '"low"' "$(j get "$GFILE" agents.effort)" "AC4 the save wrote the form change"
assert_eq '"typed in the editor"' "$(j get "$GFILE" _note)" "AC4 the save wrote the editor change"
assert_eq "$((BEFORE + 1))" "$(saves)" "AC4 both went in one save"
printf '%s\n' '{"agents": {"model": "haiku"}}' > "$TEXT"
THEN='[{"op": "set", "key": "agents.effort", "value": "high"}]'
assert_eq "200" "$(post /save "$(j raw_then global "$GFILE" "$TEXT" "$THEN")")" "AC4 a form change on top of a raw edit saves"
assert_eq '"haiku" "high"' "$(j get "$GFILE" agents.model) $(j get "$GFILE" agents.effort)" "AC4 and writes both"

# ── AC5: move a repo-only key to a project ───────────────────────────────────
printf '%s\n' '{"agents": {"model": "sonnet"}, "verify": {"qa_mode": "local"}}' > "$GFILE"
rm -f "${OFILE:?}"
DRAFT="$(j form global "$GFILE" '[]')"
MOVE="$(printf '%s' "$DRAFT" | python3 -I -c 'import json, sys
d = json.load(sys.stdin)
d.update(project="acme/other", key="verify.qa_mode")
print(json.dumps(d))')"
snap "$GFILE"
assert_eq "200" "$(post /json/move "$MOVE")" "AC5 Move to project answers 200"
assert_eq "MISSING" "$(j draft_key "$RESP" global verify.qa_mode 2>&1)" "AC5 the key is absent from the global draft"
assert_eq '"local"' "$(j draft_key "$RESP" project verify.qa_mode 2>&1)" "AC5 the key is in the chosen project's draft"
assert_eq "yes" "$(unchanged "$GFILE")" "AC5 the move itself writes nothing"
assert_file_absent "$OFILE" "AC5 and creates no project file"
assert_eq "200" "$(post /save "$(j drafts "$RESP" acme/other 2>/dev/null)")" "AC5 saving the drafts succeeds"
assert_eq "$OFILE $GFILE" "$(j saved "$RESP" 2>&1)" "AC5 saving writes both files"
assert_eq "MISSING" "$(j get "$GFILE" verify.qa_mode)" "AC5 the global file no longer holds the key"
assert_eq '"local"' "$(j get "$OFILE" verify.qa_mode 2>&1)" "AC5 the project file holds it"

# ── AC5: the move reads `verify` and `verify.commands` as one key ────────────
# movereq <key>: Move to acme/other, over the files on disk.
movereq() {
  j form global "$GFILE" '[]' | python3 -I -c 'import json, sys
d = json.load(sys.stdin)
d.update(project="acme/other", key=sys.argv[1])
print(json.dumps(d))' "$1"
}
printf '%s\n' '{"verify": {"commands": ["true"]}}' > "$GFILE"
printf '%s\n' '{"verify": ["npm test"]}' > "$OFILE"
snap "$OFILE"
assert_eq "422" "$(post /json/move "$(movereq verify.commands)")" "AC5 a move onto a project's bare verify list is refused"
assert_contains "$(resp)" "already sets" "AC5 the refusal says the project sets it"
assert_eq "yes" "$(unchanged "$OFILE")" "AC5 the project's commands are kept"
printf '%s\n' '{"verify": ["true"]}' > "$GFILE"
printf '%s\n' '{"verify": {"qa_mode": "local"}}' > "$OFILE"
assert_eq "200" "$(post /json/move "$(movereq verify)")" "AC5 a bare list moves into a project that sets only verify.qa_mode"
assert_eq '["true"] "local"' \
  "$(j draft_key "$RESP" project verify.commands 2>&1) $(j draft_key "$RESP" project verify.qa_mode 2>&1)" \
  "AC5 the project's draft holds both"

# ── AC5: a draft over several projects is written whole or not at all ────────
printf '%s\n' '{"agents": {"model": "sonnet"}, "verify": {"qa_mode": "local"}}' > "$GFILE"
printf '%s\n' '{"base_branch": "main"}' > "$PFILE"
rm -f "${OFILE:?}"
# both: the page's two requests, the global change in each.
both() {
  python3 -I -c 'import hashlib, json, os, sys
def entry(target, path, changes):
    sha = hashlib.sha256(open(path, "rb").read()).hexdigest() if os.path.exists(path) else ""
    return {"file": target, "path": path, "sha256": sha, "changes": changes}
gfile, pfile, ofile = sys.argv[1:]
shared = entry("global", gfile, [{"op": "clear", "key": "verify.qa_mode"}])
print(json.dumps({"saves": [
    {"project": "acme/widget", "files": [shared, entry("project", pfile, [{"op": "set", "key": "base_branch", "value": "trunk"}])]},
    {"project": "acme/other", "files": [shared, entry("project", ofile, [{"op": "set", "key": "verify.qa_mode", "value": "local"}])]}]}))' \
    "$GFILE" "$PFILE" "$OFILE"
}
BODY="$(both)"
printf '%s\n' '{"base_branch": "other"}' > "$OFILE"
snap "$GFILE"
assert_eq "409" "$(post /save "$BODY")" "AC5 the move's destination changed on disk: the draft is refused"
assert_eq "yes" "$(unchanged "$GFILE")" "AC5 and the global file keeps the key"
assert_eq '"main"' "$(j get "$PFILE" base_branch)" "AC5 and the other project is not written"
rm -f "${OFILE:?}"
assert_eq "200" "$(post /save "$(both)")" "AC5 a draft over two projects saves in one request"
assert_eq "$PFILE $OFILE $GFILE" "$(j saved "$RESP" 2>&1)" "AC5 each file is written once"
assert_eq 'MISSING "trunk" "local"' \
  "$(j get "$GFILE" verify.qa_mode) $(j get "$PFILE" base_branch) $(j get "$OFILE" verify.qa_mode 2>&1)" \
  "AC5 the three files hold the draft"

# ── AC3: a check that did not run is never "ok" ──────────────────────────────
printf '{\n  "agents": {\n    "model": "opus"\n    "effort": "low"\n  }\n}\n' > "$GFILE"
assert_eq "200" "$(post /json/check "$(j form global "$GFILE" '[]')")" "AC3 an unparseable file on disk is checked"
assert_eq "error global 4 None None" "$(j problems "$RESP" 2>&1)" "AC3 it opens with the parser's line"
assert_eq "failed not checked not checked" \
  "$(j check "$RESP" json) $(j check "$RESP" secret) $(j check "$RESP" unknown)" \
  "AC3 its other checks are not reported ok"
printf '%s\n' '{"agents": {"model": "sonnet"}}' > "$GFILE"
printf '%s\n' '{"agents": {"profile": "nope", "modle": "x"}}' > "$TEXT"
assert_eq "200" "$(post /json/check "$(j raw global "$GFILE" "$TEXT")")" "AC3 a draft the loader stops on is checked"
assert_eq "ok failed not checked" \
  "$(j check "$RESP" json) $(j check "$RESP" profile) $(j check "$RESP" unknown)" \
  "AC3 the checks the loader never reached are not reported ok"
GONE='[{"op": "rename", "key": "agents.nothing", "to": "agents.effort"}]'
assert_eq "200" "$(post /json/check "$(j form global "$GFILE" "$GONE")")" "AC3 a draft that cannot apply is checked"
assert_eq "not checked not checked" "$(j check "$RESP" json) $(j check "$RESP" unknown)" \
  "AC3 and no check of it is reported ok"

# ── AC4, AC5: the page script itself, under node on a stand-in DOM ───────────
cat > "$BOX/page.mjs" <<'TALOS_PAGE_HARNESS_K7Q'
import { createHash } from "node:crypto";
import fs from "node:fs";
import vm from "node:vm";
const [BASE, TOKEN, GFILE, PFILE, OFILE] = process.argv.slice(2);
const cookie = { Cookie: "talos_settings=" + TOKEN };
const get = async (path) => (await fetch(BASE + path, { headers: cookie })).text();
const APP = await get("/app.js");
const plain = (s) => s.replace(/&quot;/g, '"').replace(/&#x27;/g, "'").replace(/&lt;/g, "<")
  .replace(/&gt;/g, ">").replace(/&amp;/g, "&");
const json = (path) => JSON.parse(fs.readFileSync(path, "utf8"));

// Only what the page script touches.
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

// A text field of a form page for a key the file does not set.
function field(file, path) {
  const span = element({ dataset: { file, path, type: "str" } });
  const input = element({ type: "text", tagName: "INPUT", parentElement: span });
  span.querySelector = () => input;
  span.querySelectorAll = () => [input];
  return { span, input };
}

// Loads the served page and runs /app.js on it; `refuse` answers every POST.
async function page(path, store, { spans = [], refuse } = {}) {
  const html = await get(path);
  const attr = (name) => plain(html.match(new RegExp(' data-' + name + '="([^"]*)"'))[1]);
  const ids = {};
  for (const id of ["#status", "#save", "#discard", "#pending", "#pending ul", "#messages", "#pick-search"]) {
    ids[id] = element();
  }
  const area = html.match(/<textarea id="raw-text"[^>]*>\n([\s\S]*?)<\/textarea>/);
  if (area) {
    for (const id of ["#gutter", "#format", "#raw-file", "#problems", "#checks"]) ids[id] = element();
    ids["#raw"] = element({ dataset: { file: html.match(/<main id="raw" data-file="(\w+)"/)[1] } });
    ids["#raw-text"] = element({ defaultValue: plain(area[1]) });
  }
  const slugs = Array.from(html.matchAll(/data-project="([^"]+)"[^>]*>/g), (m) => element({ dataset: { project: m[1] } }));
  const main = element();
  const listeners = {};
  const posts = [];
  const context = vm.createContext({
    document: {
      body: { dataset: { files: attr("files"), gates: attr("gates"), project: attr("project") } },
      querySelector: (s) => ids[s] || null,
      querySelectorAll: (s) => s === ".edit" ? spans : s === "#raw-file option[data-project]" ? slugs
        : s.split(", ").includes("main") ? [main] : [],
      createElement: () => element(),
      addEventListener: (type, run) => { listeners[type] = run; },
    },
    sessionStorage: { getItem: (k) => store.has(k) ? store.get(k) : null,
      setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k) },
    location: { assign() {}, reload() {} },
    Option: function (label, value) { return { textContent: label, value }; },
    fetch: async (to, init = {}) => {
      posts.push(to);
      if (refuse) return { json: async () => refuse };
      return fetch(BASE + to, { ...init, headers: { ...init.headers, ...cookie, Origin: BASE } });
    },
    setTimeout, clearTimeout, console,
  });
  vm.runInContext(APP, context);
  const click = (target) => listeners.click({ target });
  return { context, ids, posts, click, main };
}

async function until(done, what) {
  for (let i = 0; i < 600; i += 1) {
    if (done()) return;
    await new Promise((next) => setTimeout(next, 50));
  }
  throw new Error("timed out: " + what);
}

const draft = (store) => JSON.parse(store.get("talos-draft") || "[]").map(([, entry]) => entry);
const ops = (store, path) => draft(store).filter((e) => e.path === path).map((e) => e.change.op + " " + (e.change.key || ""));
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
const formDraft = async () => {
  const probe = await page("/json?file=global", new Map(), { refuse: { ok: false, errors: [] } });
  const sha256 = JSON.parse(probe.context.document.body.dataset.files).global.sha256;
  return new Map([["talos-draft", JSON.stringify([[GFILE + "\nagents.effort", { file: "global", path: GFILE,
    sha256, project: "", key: "agents.effort", change: { op: "set", key: "agents.effort", value: "low" },
    before: "(unset)", after: '"low"' }]])]]);
};

fs.writeFileSync(GFILE, '{"agents": {"model": "sonnet"}}\n');
await check("AC4 Format leaves a held editor and its pending changes alone", async () => {
  const store = await formDraft();
  const shown = await page("/json?file=global", store);
  same(true, shown.ids["#raw-text"].readOnly);
  shown.ids["#format"].listeners.click();
  same(["set agents.effort"], ops(store, GFILE));
});
await check("AC4 a refused check releases the editor, keeps the draft and reports nothing ok", async () => {
  const store = await formDraft();
  const shown = await page("/json?file=global", store, { refuse: { ok: false, errors: [{ message: "refused here" }] } });
  await until(() => !shown.ids["#raw-text"].readOnly, "the editor stays held");
  shown.ids["#format"].listeners.click();
  same(["set agents.effort"], ops(store, GFILE));
  same(["not checked"], shown.ids["#checks"].children.map((c) => c.textContent.split(":")[0]));
  if (!shown.ids["#status"].textContent) throw new Error("no status line");
});

await check("A save locks the draft through redraws; a refusal restores editing without losing the change", async () => {
  const store = await formDraft();
  const shown = await page("/global", store, { refuse: { ok: false, reason: "changed-on-disk", errors: [] } });
  const saving = shown.context.save();
  shown.context.render();  // a check can finish while /save is pending
  same(true, shown.main.inert);
  same(true, shown.ids["#save"].disabled);
  same(true, shown.ids["#discard"].disabled);
  const duplicate = shown.context.save();
  await Promise.all([saving, duplicate]);
  same(["/save"], shown.posts);
  same(false, shown.main.inert);
  same(false, shown.ids["#save"].disabled);
  same(false, shown.ids["#discard"].disabled);
  same(["set agents.effort"], ops(store, GFILE));
});

// A global repo-only key, moved to acme/other from the raw page.
async function moved(store) {
  fs.writeFileSync(GFILE, '{"verify": {"qa_mode": "local"}}\n');
  fs.rmSync(OFILE, { force: true });
  const shown = await page("/json?file=global", store);
  await until(() => shown.ids["#problems"].children.length, "no check answered");
  await shown.context.move("verify.qa_mode", "acme/other");
  same(["set verify.qa_mode"], ops(store, OFILE));
  return shown;
}

await check("AC5 clearing a moved value on the project form drops its write", async () => {
  const store = new Map();
  await moved(store);
  const { span, input } = field("project", "verify.qa_mode");
  const form = await page("/project/acme/other", store, { spans: [span] });
  same("local", input.value);
  form.click({ matches: (s) => s === ".edit .clear", parentElement: span, dataset: {} });
  same("", input.value);
  same([], ops(store, OFILE));
  const listed = form.ids["#pending ul"].children.map((li) => li.children.map((c) => c.textContent).join(" "));
  same(1, listed.filter((line) => line.includes("(removed)")).length);
});

await check("AC5 a refused save over two projects leaves the moved key where it was", async () => {
  fs.writeFileSync(PFILE, '{"base_branch": "main"}\n');
  const store = new Map();
  const sha256 = createHash("sha256").update(fs.readFileSync(PFILE)).digest("hex");
  const earlier = [PFILE + "\nbase_branch", { file: "project", path: PFILE, sha256, project: "acme/widget",
    key: "base_branch", change: { op: "set", key: "base_branch", value: "trunk" }, before: '"main"', after: '"trunk"' }];
  store.set("talos-draft", JSON.stringify([earlier]));
  const shown = await moved(store);
  fs.writeFileSync(OFILE, '{"base_branch": "other"}\n');
  shown.posts.length = 0;
  await shown.context.save();
  same(["/save"], shown.posts.filter((p) => p === "/save"));
  same("local", json(GFILE).verify.qa_mode);
  same("main", json(PFILE).base_branch);
  fs.rmSync(OFILE);
  await shown.context.save();
  same([undefined, "trunk", "local"], [json(GFILE).verify, json(PFILE).base_branch, json(OFILE).verify.qa_mode]);
  same([], draft(store));
});
process.exit(0);
TALOS_PAGE_HARNESS_K7Q
if ! command -v node >/dev/null 2>&1 || [ "$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)" -lt 18 ]; then
  echo "  skip  AC4/AC5 page script: node >= 18 is not on PATH"
else
  OUT="$(node "$BOX/page.mjs" "http://127.0.0.1:$PORT" "$TOKEN" "$GFILE" "$PFILE" "$OFILE" 2>&1)"; RC=$?
  [ "$RC" -eq 0 ] || fail "AC4/AC5 the page harness did not run (exit $RC)" "$(printf '%s' "$OUT" | head -5)"
  while IFS=$'\t' read -r verdict label detail; do
    case "$verdict" in
      ok) pass "$label" ;;
      FAIL) fail "$label" "$detail" ;;
    esac
  done <<<"$OUT"
  assert_eq "5" "$(grep -E -c $'^(ok|FAIL)\t' <<<"$OUT")" "AC4/AC5 every page-script case reported"
fi

kill "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null

finish
