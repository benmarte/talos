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
BASE="${URL%%/\?t=*}"
PORT="${BASE##*:}"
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

kill "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null

finish
