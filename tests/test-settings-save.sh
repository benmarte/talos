#!/usr/bin/env bash
# Tests for saving from `talos.sh settings` (#1147): POST /save, the loader's
# own checks, the changed-on-disk and live-run refusals, and the profile edits.
#
# Sandboxed: TALOS_HOME and the fixture repos live inside $SANDBOX, so the real
# ~/.talos is never read or written. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
AGENT_SH="$TALOS_ROOT/scripts/pipeline-agent.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
OTHER="$SANDBOX/other"
mkdir -p "$GHOME/maps" "$REPO" "$OTHER" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
git -C "$OTHER" init -q || exit 1
REPO="$(cd "$REPO" && pwd -P)"

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

GFILE="$GHOME/talos.pipeline.json"
PFILE="$REPO/talos.pipeline.json"
cat > "$GFILE" <<'JSON'
{"_note": "kept", "limits": {"max_fix_attempts": 5},
 "agents": {"profile": "p1", "model": "sonnet", "_note_model": "kept too",
            "profiles": {"p1": {"runner": "claude"}}}}
JSON
printf '%s\n' '{"merge": {"required_checks": ["ci"]}, "_note": "project"}' > "$PFILE"

# j.py <verb> <file> ...: read and compare the JSON the tests care about.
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
    print("yes" if json.dumps(before) == json.dumps(after) else "no: " + json.dumps(after))
elif verb == "format":    # <file>: 2-space indent and one trailing newline
    with open(args[0], encoding="utf-8") as handle:
        text = handle.read()
    print("yes" if text == json.dumps(json.loads(text), indent=2, ensure_ascii=False) + "\n" else "no")
elif verb == "blanks":    # <file>: how many "" or null values it holds
    def count(node):
        if isinstance(node, dict):
            return sum(count(v) for v in node.values())
        if isinstance(node, list):
            return sum(count(v) for v in node)
        return 1 if node is None or node == "" else 0
    print(count(load(args[0])))
elif verb == "lane":      # <file> <worktree> <issue> <pid> <age in seconds>
    ts = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(seconds=int(args[4]))
    with open(args[0], "w") as handle:
        json.dump({"worktree": args[1], "issue": int(args[2]), "role": "qa",
                   "pid": int(args[3]), "ts": ts.strftime("%Y-%m-%dT%H:%M:%SZ")}, handle)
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
RESP="$SANDBOX/resp.json"
# send <body>: POST it as the page does; prints the status, the body is in $RESP.
send() {
  : > "$RESP"
  printf '%s' "$1" | req -o "$RESP" -w '%{http_code}' -b "talos_settings=$TOKEN" \
    -H "Origin: http://127.0.0.1:$PORT" -H 'Content-Type: application/json' --data-binary @- "$BASE/save"
}
# save <global|project> <changes json>: a save based on the file as it is now.
save() {
  local _f="$GFILE"
  [ "$1" = project ] && _f="$PFILE"
  send "$(j body "$1" "$_f" "$2")"
}
resp() { cat "$RESP"; }
snap() { cp "$1" "$SANDBOX/snap.json"; }
unchanged() { if cmp -s "$SANDBOX/snap.json" "$1"; then echo yes; else echo no; fi; }

# ── AC1: a global write the loader reads back ────────────────────────────────
snap "$GFILE"
assert_eq "200" "$(save global '[{"op": "set", "key": "agents.roles.qa.stage_timeout_s", "value": 1800}]')" "AC1 the save returns 200"
assert_eq "1800" "$(cd "$REPO" && bash "$CFG_SH" agents.roles.qa.stage_timeout_s 2>/dev/null)" "AC1 pipeline-config.sh prints the saved value"
assert_eq "yes" "$(j same_but "$SANDBOX/snap.json" "$GFILE" agents.roles.qa.stage_timeout_s 2>&1)" "AC1 every other key is unchanged and keeps its order"
assert_eq "yes" "$(j format "$GFILE" 2>&1)" "AC1 the file is JSON with 2-space indent and a trailing newline"
assert_contains "$(cat "$SRV_OUT")" "settings: saved file=$GFILE keys=1" "AC1 the server prints the saved line"

# ── AC2: a write under a profile ─────────────────────────────────────────────
assert_eq "200" "$(save global '[{"op": "set", "key": "agents.profiles.p1.roles.security.model", "value": "opus"}]')" "AC2 the save returns 200"
assert_eq '"opus"' "$(j get "$GFILE" agents.profiles.p1.roles.security.model)" "AC2 the value is written under the profile"
assert_contains "$(cd "$REPO" && bash "$AGENT_SH" --resolve-all 2>/dev/null)" "role=security model=opus" "AC2 pipeline-agent.sh resolves security to opus"

# ── AC3: a repo-only key in the global file ──────────────────────────────────
snap "$GFILE"
assert_eq "422" "$(save global '[{"op": "set", "key": "verify.qa_mode", "value": "local"}]')" "AC3 the save is refused"
assert_contains "$(resp)" "ignoring repo-only key 'verify.qa_mode'" "AC3 the response carries the loader's repo-only message"
assert_eq "yes" "$(unchanged "$GFILE")" "AC3 the global file is unchanged"

# ── AC4: secret-shaped values ────────────────────────────────────────────────
SECRET="$(bash "$TALOS_ROOT/tests/test-config-secret-shapes.sh" --print-fixtures | sed -n '1s/^[^	]*	//p')"
assert_eq "yes" "$([ -n "$SECRET" ] && echo yes)" "AC4 fixture: a secret-shaped value"
CHANGE="$(printf '[{"op": "set", "key": "agents.runner_args", "value": "%s"}]' "$SECRET")"
snap "$GFILE"
assert_eq "422" "$(save global "$CHANGE")" "AC4 a secret-shaped value is refused in the global file"
assert_contains "$(resp)" "agents.runner_args" "AC4 the refusal names the key"
assert_not_contains "$(resp)" "$SECRET" "AC4 the refusal never echoes the value"
assert_eq "yes" "$(unchanged "$GFILE")" "AC4 the global file is unchanged"
snap "$PFILE"
CHANGE="$(printf '[{"op": "set", "key": "merge.required_checks", "value": ["ci", "%s"]}]' "$SECRET")"
assert_eq "422" "$(save project "$CHANGE")" "AC4 a secret-shaped list item is refused in the project file"
assert_eq "yes" "$(unchanged "$PFILE")" "AC4 the project file is unchanged"
assert_eq "200" "$(save global '[{"op": "set", "key": "notifications.slack.webhook", "value": "env:SLACK_HOOK"}]')" "AC4 an env:NAME value is accepted"
assert_eq '"env:SLACK_HOOK"' "$(j get "$GFILE" notifications.slack.webhook)" "AC4 the env:NAME value is written"

# ── AC5: an unknown key saves with the loader's warning ──────────────────────
# AC2's profile roles replace the base agents.roles whole, so the loader would
# never read the key below: drop them first.
save global '[{"op": "clear", "key": "agents.profiles.p1.roles.security.model"}]' > /dev/null
assert_eq "200" "$(save global '[{"op": "set", "key": "agents.roles.qa.stage_timout_s", "value": 90}]')" "AC5 the unknown key saves"
assert_contains "$(resp)" "did you mean 'agents.roles.qa.stage_timeout_s'" "AC5 the response lists the loader's suggestion"
assert_eq "90" "$(j get "$GFILE" agents.roles.qa.stage_timout_s)" "AC5 the key is in the file"
save global '[{"op": "clear", "key": "agents.roles.qa.stage_timout_s"}]' > /dev/null

# ── AC6: the file changed since the page loaded ──────────────────────────────
snap "$GFILE"
STALE="$(printf '0%.0s' 1 2 3 4 5 6 7 8)"
BODY="$(j body global "$GFILE" '[{"op": "set", "key": "agents.model", "value": "opus"}]' "$STALE")"
assert_eq "409" "$(send "$BODY")" "AC6 a stale base sha256 is refused"
assert_contains "$(resp)" '"changed-on-disk"' "AC6 the reason is changed-on-disk"
assert_eq "yes" "$(unchanged "$GFILE")" "AC6 the file is unchanged"
BODY="$(j body global "$GFILE" '[{"op": "set", "key": "agents.model", "value": "opus"}]' "")"
assert_eq "409" "$(send "$BODY")" "AC6 a page that saw no file does not overwrite one"
assert_eq "yes" "$(unchanged "$GFILE")" "AC6 the file is still unchanged"

# ── AC7: no save while a run holds the repository ────────────────────────────
mkdir -p "$REPO/.git/talos/lanes" "$OTHER/.git/talos/lanes" || exit 1
printf '{"acme/widget": {"root": "%s"}, "acme/other": {"root": "%s"}}\n' "$REPO" "$OTHER" > "$GHOME/maps/index.json"
LANE="$REPO/.git/talos/lanes/aaaaaaaaaaaa.json"
j lane "$LANE" "$REPO" 42 "$$" 0
CHANGE='[{"op": "set", "key": "agents.effort", "value": "low"}]'
snap "$PFILE"
assert_eq "409" "$(save project "$CHANGE")" "AC7 a project save is refused during a run"
assert_contains "$(resp)" '"run-going"' "AC7 the project refusal is run-going"
assert_contains "$(resp)" "run going: acme/widget issue #42" "AC7 the refusal names the repository and issue"
assert_eq "yes" "$(unchanged "$PFILE")" "AC7 the project file is unchanged"
snap "$GFILE"
assert_eq "409" "$(save global "$CHANGE")" "AC7 a global save is refused during a run"
assert_contains "$(resp)" '"run-going"' "AC7 the global refusal is run-going"
assert_eq "yes" "$(unchanged "$GFILE")" "AC7 the global file is unchanged"
sh -c 'exit 0' &
DEAD=$!
wait "$DEAD"
j lane "$LANE" "$REPO" 42 "$DEAD" 0
assert_eq "200" "$(save project "$CHANGE")" "AC7 with a dead pid the project save succeeds"
assert_eq "200" "$(save global "$CHANGE")" "AC7 with a dead pid the global save succeeds"
j lane "$LANE" "$REPO" 42 "$$" 25000
assert_eq "200" "$(save global '[{"op": "clear", "key": "agents.effort"}]')" "AC7 a record older than 6 hours does not hold the save"
j lane "$OTHER/.git/talos/lanes/bbbbbbbbbbbb.json" "$OTHER" 7 "$$" 0
assert_eq "409" "$(save global "$CHANGE")" "AC7 a run in any registered repository holds a global save"
assert_contains "$(resp)" "run going: acme/other issue #7" "AC7 it names that repository"
assert_eq "200" "$(save project '[{"op": "clear", "key": "agents.effort"}]')" "AC7 a run elsewhere does not hold a project save"
rm -f "${OTHER:?}/.git/talos/lanes/bbbbbbbbbbbb.json" "${LANE:?}"

# ── AC8: clearing, and a project file that does not exist yet ────────────────
save project '[{"op": "set", "key": "agents.roles.qa.model", "value": "haiku"}]' > /dev/null
assert_eq '"haiku"' "$(j get "$PFILE" agents.roles.qa.model)" "AC8 fixture: the key is set"
assert_eq "200" "$(save project '[{"op": "clear", "key": "agents.roles.qa.model"}]')" "AC8 clearing saves"
assert_eq "MISSING" "$(j get "$PFILE" agents)" "AC8 the cleared key and the mappings it emptied are gone"
assert_eq "200" "$(save project '[{"op": "set", "key": "merge.method", "value": "rebase"}, {"op": "set", "key": "merge.method", "value": ""}, {"op": "set", "key": "merge.auto", "value": null}]')" "AC8 an empty or null value saves as a clear"
assert_eq "MISSING" "$(j get "$PFILE" merge.method)" "AC8 an empty value removes the key"
assert_eq "0" "$(j blanks "$PFILE")" "AC8 the file holds no empty string and no null"
assert_eq '"project"' "$(j get "$PFILE" _note)" "AC8 the _note key is kept"
rm -f "${PFILE:?}"
assert_eq "200" "$(save project '[{"op": "set", "key": "base_branch", "value": "trunk"}]')" "AC8 saving a project with no file succeeds"
assert_eq '"trunk"' "$(j get "$PFILE" base_branch 2>&1)" "AC8 the save creates <root>/talos.pipeline.json"

# ── AC9: profiles ────────────────────────────────────────────────────────────
snap "$GFILE"
assert_eq "409" "$(save global '[{"op": "delete_profile", "name": "p1"}]')" "AC9 deleting the active profile is refused"
assert_contains "$(resp)" '"active-profile"' "AC9 the reason is active-profile"
assert_eq "yes" "$(unchanged "$GFILE")" "AC9 the file is unchanged"
assert_eq "200" "$(save global '[{"op": "new_profile", "name": "p2"}, {"op": "set", "key": "agents.profile", "value": "p2"}, {"op": "delete_profile", "name": "p1"}]')" "AC9 create, make active and delete save"
assert_eq "{}" "$(j get "$GFILE" agents.profiles.p2)" "AC9 agents.profiles.p2 is written"
assert_eq '"p2"' "$(j get "$GFILE" agents.profile)" "AC9 agents.profile is p2"
assert_eq "MISSING" "$(j get "$GFILE" agents.profiles.p1)" "AC9 agents.profiles.p1 is removed"
assert_eq "200" "$(save global '[{"op": "set", "key": "agents.profiles.p2.model", "value": "opus"}, {"op": "duplicate_profile", "from": "p2", "name": "p3"}]')" "AC9 duplicating saves"
assert_eq '{"model": "opus"}' "$(j get "$GFILE" agents.profiles.p3)" "AC9 the copy holds the source's keys"
snap "$GFILE"
assert_eq "422" "$(save global '[{"op": "new_profile", "name": "bad name"}]')" "AC9 a name outside the loader's rule is refused"
assert_contains "$(resp)" "ignoring profile name" "AC9 the refusal is the loader's message"
assert_eq "422" "$(save global '[{"op": "new_profile", "name": "p3"}]')" "AC9 a new profile never overwrites one"
assert_eq "yes" "$(unchanged "$GFILE")" "AC9 the file is unchanged"

# ── AC3: every loader rejection refuses, with or without a [warn] tag ────────
# refused <global|project> <key> <JSON value> <label>
refused() {
  local _f="$GFILE"
  [ "$1" = project ] && _f="$PFILE"
  snap "$_f"
  assert_eq "422" "$(save "$1" "$(printf '[{"op": "set", "key": "%s", "value": %s}]' "$2" "$3")")" "AC3 $4 is refused"
  assert_contains "$(resp)" "\"key\": \"$2\"" "AC3 $4: the error names the key"
  assert_eq "yes" "$(unchanged "$_f")" "AC3 $4: the file is unchanged"
}
refused global limits.max_fix_attempts 0 "an integer out of range"
refused global limits.tokens_per_issue -5 "a negative spend limit"
refused global agents.effort '"banana"' "an unknown effort"
refused global agents.fallback '["nope"]' "an unknown fallback runner"
refused project verify.dev_tests '[" ", "x"]' "a blank dev test command"
refused project verify.qa_mode '"ci"' "qa_mode ci with no required checks"
snap "$GFILE"
CHANGE="$(printf '[{"op": "set", "key": "agents.x unknown config key", "value": "%s"}]' "$SECRET")"
assert_eq "422" "$(save global "$CHANGE")" "AC4 a key that spells the unknown-key warning does not hide a secret"
assert_eq "yes" "$(unchanged "$GFILE")" "AC4 the global file is unchanged"

# ── AC3: a loader that did not finish checked nothing ────────────────────────
CHANGE='[{"op": "set", "key": "agents.model", "value": "haiku"}]'
cp "$PFILE" "$SANDBOX/project.keep"
# A lone surrogate crashes the loader's dump partway through its output.
printf '%s\n' '{"base_branch": "trunk", "_note": "\ud800"}' > "$PFILE"
snap "$GFILE"
assert_eq "422" "$(save global "$CHANGE")" "AC3 a crashed loader refuses the save"
assert_contains "$(resp)" "pipeline-config.sh --dump exited" "AC3 the refusal says the loader failed"
assert_eq "yes" "$(unchanged "$GFILE")" "AC3 the global file is unchanged after the crash"
printf '%s\n' '{not json' > "$PFILE"
assert_eq "422" "$(save global "$CHANGE")" "AC3 an unparseable project file refuses a global save"
assert_eq "yes" "$(unchanged "$GFILE")" "AC3 the global file is unchanged with it"
cp "$SANDBOX/project.keep" "$PFILE"

# ── AC7: a run state that cannot be read holds the save ──────────────────────
INDEX="$GHOME/maps/index.json"
cp "$INDEX" "$SANDBOX/index.keep"
# held <global|project> <label>
held() {
  local _f="$GFILE"
  [ "$1" = project ] && _f="$PFILE"
  snap "$_f"
  assert_eq "409" "$(save "$1" "$CHANGE")" "AC7 $2 refuses the save"
  assert_contains "$(resp)" '"run-unknown"' "AC7 $2: the reason is run-unknown"
  assert_eq "yes" "$(unchanged "$_f")" "AC7 $2: the file is unchanged"
}
printf '%s\n' '{not json' > "$INDEX"
held global "a corrupt map index"
assert_eq "200" "$(save project '[{"op": "set", "key": "agents.model", "value": "sonnet"}]')" "AC7 a project save does not read the index"
printf '%s\n' '{"acme/odd": {"root": 7}}' > "$INDEX"
held global "an index entry with a root that is no path"
mkdir -p "$SANDBOX/broken" || exit 1
printf '%s\n' 'gitdir: /nonexistent/talos' > "$SANDBOX/broken/.git"
printf '{"acme/broken": {"root": "%s"}}\n' "$SANDBOX/broken" > "$INDEX"
held global "a repository git cannot read"
assert_contains "$(resp)" "acme/broken" "AC7 it names that repository"
cp "$SANDBOX/index.keep" "$INDEX"
rm -rf "${OTHER:?}/.git/talos/lanes"
: > "$OTHER/.git/talos/lanes"
held global "a lanes directory that cannot be listed"
rm -f "${OTHER:?}/.git/talos/lanes"
printf '%s\n' '{' > "$REPO/.git/talos/lanes/cccccccccccc.json"
held project "a corrupt lane record"
rm -f "${REPO:?}/.git/talos/lanes/cccccccccccc.json"
mkdir -p "$SANDBOX/plain" || exit 1
printf '{"acme/gone": {"root": "%s"}, "acme/plain": {"root": "%s"}, "acme/old": {}}\n' \
  "$SANDBOX/gone" "$SANDBOX/plain" > "$INDEX"
assert_eq "200" "$(save global "$CHANGE")" "AC7 control: a gone root, a plain directory and an entry with no root hold nothing"
cp "$SANDBOX/index.keep" "$INDEX"

# ── AC10: access control on POST ─────────────────────────────────────────────
snap "$GFILE"
BODY="$(j body global "$GFILE" '[{"op": "set", "key": "agents.model", "value": "haiku"}]')"
# post <curl args...>: the status of a POST of $BODY.
post() { printf '%s' "$BODY" | req -o "$RESP" -w '%{http_code}' -H 'Content-Type: application/json' --data-binary @- "$@"; }
ORIGIN="Origin: http://127.0.0.1:$PORT"
assert_eq "403" "$(post -H "$ORIGIN" "$BASE/save")" "AC10 a POST without the cookie is 403"
assert_eq "403" "$(post -H "$ORIGIN" "$BASE/save?t=$TOKEN")" "AC10 the token in the URL does not replace the cookie"
assert_eq "403" "$(post -b "talos_settings=$TOKEN" -H "Origin: http://evil.example" "$BASE/save")" "AC10 a foreign Origin is 403"
assert_eq "403" "$(post -b "talos_settings=$TOKEN" -H "Origin: http://127.0.0.1:1" "$BASE/save")" "AC10 another port's Origin is 403"
assert_eq "403" "$(post -b "talos_settings=$TOKEN" "$BASE/save")" "AC10 a POST with no Origin is 403"
assert_eq "yes" "$(unchanged "$GFILE")" "AC10 the file is unchanged"
assert_eq "200" "$(post -b "talos_settings=$TOKEN" -H "$ORIGIN" "$BASE/save")" "AC10 control: the same POST with the cookie and Origin saves"

kill "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null

finish
