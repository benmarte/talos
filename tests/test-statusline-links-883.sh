#!/usr/bin/env bash
# test-statusline-links-883.sh -- covers #883 as reworked by #1237 (one served
# dashboard): scripts/talos-status.sh --line ends with clickable OSC 8 `dashboard`
# and `board` links, prints an idle line in a Talos repo with no active issue, and
# TALOS_STATUSLINE_LINKS=0 turns the link parts off. The dashboard link is now the
# served one: http://127.0.0.1:<port>/map/<file>?t=<token>, the port and token from
# <TALOS_HOME>/ui.json (the record `talos.sh ui` writes while it listens; the
# talos_ui_record.py gate decides what counts as live) and <file> the registry's
# name for this repo. Nothing is ever linked at a path on disk: no file:// URL.
# A draw with no live record starts a dashboard server (#1287); every config this
# file writes carries dashboard.autostart: false, so the hint stays the hint and
# no server overwrites ui.json between assertions. test-ui-autostart-status.sh
# pins the start itself.
#   AC1 dashboard link: a live record + a registry page -> the served map page;
#       the registry naming no page -> the fleet view /; a record failing the gate
#       (no file, dead pid, symlink, mode 0644, unparsable JSON) -> the plain hint
#       `dashboard: talos.sh ui` with no OSC 8; a TALOS_HOME containing a space
#       changes nothing (the URL carries no path), and a file name that would need
#       percent-encoding is never encoded into the URL -- it falls back to /
#   AC2 board.url (any provider), validated
#   AC3 Azure DevOps and GitLab derive the board URL; GitHub has none
#   AC4 board.enabled false: no board part
#   AC5 no network call (gh and curl shimmed to fail)
#   AC6 the idle line; nothing outside a Talos repo
#   AC7 TALOS_STATUSLINE_LINKS=0: no link parts at all, not even the plain hint
#   AC8 the chain wrapper passes the escapes through; failures stay silent, exit 0
#   AC9 an active issue with no map and no board.url: the hint line
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

STATUS="$TALOS_ROOT/scripts/talos-status.sh"
LOG="$SANDBOX/.git/talos/events.jsonl"
ERR="$SANDBOX/err.txt"
mkdir -p "$SANDBOX/.git/talos"
NOGIT="$(mktemp -d "${TMPDIR:-/tmp}/talos-nogit.XXXXXX")" || exit 1
[ -d "$NOGIT" ] || exit 1
trap '_is_trap_owner && { [ -n "${SANDBOX:-}" ] && rm -rf "$SANDBOX"; [ -n "${NOGIT:-}" ] && rm -rf "$NOGIT"; }' EXIT

export TALOS_HOME="$SANDBOX/.talos-home"
unset COLUMNS NO_COLOR TALOS_STATUS_DEBUG TALOS_STATUSLINE_LINKS

ESC=$'\033'
NL=$'\n'
BASE="talos #7 stage: reviewer ●○○○ 2k"

# osc URL TEXT -- the OSC 8 link, ST being ESC followed by a backslash.
osc() { printf '%s]8;;%s%s\\%s%s]8;;%s\\' "$ESC" "$1" "$ESC" "$2" "$ESC" "$ESC"; }
# The link texts (#883 labels, renamed: the map link reads as a dashboard, both carry an arrow).
DASH='dashboard ↗'
BOARD='board ↗'
# The served dashboard (#1237): the record's port and token, and the two URLs a
# live record can link -- this repo's map page, or the fleet view when the
# registry names no page.
PORT=1234
TOKEN="$(printf 'a%.0s' $(seq 64))"    # 64 hex digits, the length the gate wants
HINT='dashboard: talos.sh ui'
dash() { printf 'http://127.0.0.1:%s/map/%s?t=%s' "$PORT" "$1" "$TOKEN"; }
fleet() { printf 'http://127.0.0.1:%s/?t=%s' "$PORT" "$TOKEN"; }

sleep 0 & DEAD_PID=$!
wait "$DEAD_PID" 2>/dev/null                 # a pid this shell reaped: certainly dead

# ui_record [PID PORT TOKEN MODE] -- write <TALOS_HOME>/ui.json by hand. The
# defaults are a record that passes the gate: this shell's live pid, the port
# and token above, mode 0600.
ui_record() {
  mkdir -p "$TALOS_HOME"
  python3 -I -c 'import json,os,sys
path = os.path.join(sys.argv[1], "ui.json")
with open(path, "w") as handle:
    json.dump({"pid": int(sys.argv[2]), "port": int(sys.argv[3]), "token": sys.argv[4]}, handle)
os.chmod(path, int(sys.argv[5], 8))' "$TALOS_HOME" "${1:-$$}" "${2:-$PORT}" "${3:-$TOKEN}" "${4:-600}"
}

ts_ago() { python3 -I -c 'import datetime as d,sys; print((d.datetime.now(d.timezone.utc)-d.timedelta(seconds=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1"; }
active_issue() {
  printf '{"event":"developer","role":"developer","issue":7,"pr":null,"verdict":"PASS","tokens":2000,"ts":"%s"}\n' "$(ts_ago 100)" > "$LOG"
}
merged_issue() {
  active_issue
  printf '{"event":"merged","role":"orchestrator","issue":7,"pr":null,"verdict":null,"tokens":null,"ts":"%s"}\n' "$(ts_ago 10)" >> "$LOG"
}
run_status() {
  OUT="$(cd "${RUN_DIR:-$SANDBOX}" && printf '' | bash "$STATUS" "$@" 2>"$ERR")"
  RC=$?
}
# set_cfg JSON -- the project config, with the dashboard autostart switched off.
# A draw that finds no live record starts a dashboard server (#1287); a server
# started part-way through this file would write its own ui.json and change the
# port and token every later assertion reads. The hint these assertions pin is
# the draw the off switch restores; the start itself is pinned by
# test-ui-autostart-status.sh.
set_cfg() {
  printf '%s\n' "$1" > "$SANDBOX/talos.pipeline.json"
  python3 -I -c 'import json,sys
with open(sys.argv[1]) as handle:
    d = json.load(handle)
d.setdefault("dashboard", {})["autostart"] = False
with open(sys.argv[1], "w") as handle:
    json.dump(d, handle)' "$SANDBOX/talos.pipeline.json"
}
clear_cfg() { rm -f "$SANDBOX/talos.pipeline.json"; rm -rf "$TALOS_HOME"; }
# set_map SLUG FILE [create] -- the registry entry (and the page file).
set_map() {
  mkdir -p "$TALOS_HOME/maps"
  python3 -I -c 'import json,sys; json.dump({sys.argv[1]: {"file": sys.argv[2], "updated": "x", "line": "x"}}, open(sys.argv[3], "w"))' \
    "$1" "$2" "$TALOS_HOME/maps/index.json"
  [ "${3:-create}" = create ] && : > "$TALOS_HOME/maps/$2"
  return 0
}
set_remote() { git -C "$SANDBOX" remote remove origin 2>/dev/null; git -C "$SANDBOX" remote add origin "$1"; }
reset() { clear_cfg; active_issue; set_remote git@github.com:acme/widget.git; RUN_DIR="$SANDBOX"; }

# ── AC1 the dashboard link (#1237) ──────────────────────────────────────────
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}}'
set_map acme/widget acme-widget.html
ui_record
run_status --line
assert_eq "$BASE · $(osc "$(dash acme-widget.html)" "$DASH")" "$OUT" "AC1 a live record and a registry page: the line ends with the dashboard as an OSC 8 link to the served page"
assert_eq "0" "$RC" "AC1 exit 0"
assert_contains "$OUT" "${ESC}]8;;http://127.0.0.1:${PORT}/" "AC1 the link starts with ESC ] 8 ; ; http://127.0.0.1:<port>/"
assert_contains "$OUT" "?t=${TOKEN}" "AC1 the link carries the record's token"
assert_contains "$OUT" "${ESC}\\${DASH}${ESC}]8;;${ESC}\\" "AC1 the text is closed with ESC \\ (ST), not BEL"
assert_not_contains "$OUT" "file://" "AC1 the line carries no file:// text"

# the entry is found from the remote when the config names no repo
reset
set_cfg '{"vcs": {"provider": "github"}}'
set_map acme/widget acme-widget.html
ui_record
run_status --line
assert_eq "$BASE · $(osc "$(dash acme-widget.html)" "$DASH")" "$OUT" "AC1 the repo comes from the origin remote when the config has none"

# the registry naming no page links the fleet view, not nothing
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}}'
ui_record
FLEET_LINE="$BASE · $(osc "$(fleet)" "$DASH")"
run_status --line
assert_eq "$FLEET_LINE" "$OUT" "AC1 no index: the fleet view is linked"
set_map acme/widget acme-widget.html nofile
run_status --line
assert_eq "$FLEET_LINE" "$OUT" "AC1 an entry whose file does not exist: the fleet view is linked"
set_map acme/widget "evil name.html"
run_status --line
assert_eq "$FLEET_LINE" "$OUT" "AC1 a file name with a space: the fleet view is linked"
set_map acme/widget "page.txt"
run_status --line
assert_eq "$FLEET_LINE" "$OUT" "AC1 a file name not ending in .html: the fleet view is linked"
set_map acme/widget "../escape.html" nofile
: > "$TALOS_HOME/escape.html"
run_status --line
assert_eq "$FLEET_LINE" "$OUT" "AC1 a file name that climbs out of maps/: the fleet view is linked"
set_map other/repo other-repo.html
run_status --line
assert_eq "$FLEET_LINE" "$OUT" "AC1 an entry for another repo: the fleet view is linked"
assert_not_contains "$OUT" "/map/" "AC1 none of them names a map page in the URL"

# the record gate: anything but a regular, private, live, well-shaped record
# means no link at all -- the plain hint. The registry page is valid throughout,
# so only the record decides.
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}}'
set_map acme/widget acme-widget.html
HINT_LINE="$BASE · $HINT"
run_status --line
assert_eq "$HINT_LINE" "$OUT" "AC1 no ui.json: the plain hint"
ui_record "$DEAD_PID"
run_status --line
assert_eq "$HINT_LINE" "$OUT" "AC1 a dead pid: the plain hint"
ui_record
mv "$TALOS_HOME/ui.json" "$SANDBOX/real-ui.json" && ln -s "$SANDBOX/real-ui.json" "$TALOS_HOME/ui.json"
run_status --line
assert_eq "$HINT_LINE" "$OUT" "AC1 a symlink: the plain hint"
rm -f "$TALOS_HOME/ui.json"
ui_record
chmod 644 "$TALOS_HOME/ui.json"
run_status --line
assert_eq "$HINT_LINE" "$OUT" "AC1 mode 0644: the plain hint"
printf '%s\n' '{not json' > "$TALOS_HOME/ui.json"
chmod 600 "$TALOS_HOME/ui.json"
run_status --line
assert_eq "$HINT_LINE" "$OUT" "AC1 unparsable JSON: the plain hint"
assert_not_contains "$OUT" "$ESC" "AC1 the plain hint carries no OSC 8 escape"
assert_not_contains "$OUT" "file://" "AC1 the plain hint carries no file:// text"

# the URL carries no path, so a TALOS_HOME containing a space changes nothing;
# and a file name that would need percent-encoding is never encoded into the
# URL -- map_page rejects it and the fleet view is linked instead.
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}}'
SAVE_TH="$TALOS_HOME"
TALOS_HOME="$SANDBOX/th space"
export TALOS_HOME
ui_record
set_map acme/widget acme-widget.html
run_status --line
assert_eq "$BASE · $(osc "$(dash acme-widget.html)" "$DASH")" "$OUT" "AC1 a TALOS_HOME with a space: the same exact http link"
set_map acme/widget "evil name.html"
run_status --line
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$OUT" "AC1 a file name needing percent-encoding links the fleet view"
assert_not_contains "$OUT" "%20" "AC1 no percent-encoded name reaches the URL"
rm -rf "$TALOS_HOME"
TALOS_HOME="$SAVE_TH"
export TALOS_HOME

# ── AC2 board.url ───────────────────────────────────────────────────────────
for prov in github gitlab azure; do
  reset
  set_cfg '{"vcs": {"provider": "'"$prov"'"}, "board": {"url": "https://example.com/b/1"}}'
  run_status --line
  assert_eq "$BASE · $HINT · $(osc https://example.com/b/1 "$BOARD")" "$OUT" "AC2 board.url gives the board link ($prov)"
done

reset
mkdir -p "$TALOS_HOME"
printf '%s\n' '{"board": {"url": "http://example.com/global"}, "dashboard": {"autostart": false}}' > "$TALOS_HOME/talos.pipeline.json"
run_status --line
assert_eq "$BASE · $HINT · $(osc http://example.com/global "$BOARD")" "$OUT" "AC2 board.url from the global config"
set_cfg '{"board": {"url": "https://example.com/project"}}'
run_status --line
assert_eq "$BASE · $HINT · $(osc https://example.com/project "$BOARD")" "$OUT" "AC2 the project's board.url wins over the global one"

reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"url": "https://example.com/b/1"}}'
set_map acme/widget acme-widget.html
ui_record
run_status --line
assert_eq "$BASE · $(osc "$(dash acme-widget.html)" "$DASH") · $(osc https://example.com/b/1 "$BOARD")" "$OUT" "AC2 the dashboard link first, then the board link"

for bad in 'ftp://example.com/b' 'javascript:alert(1)' 'https://exa mple.com' 'example.com/board' 'https://example.com/\u001b[31m' 'https://example.com/\u0007x' 'https://example.com/\u009bx' ''; do
  reset
  set_cfg '{"board": {"url": "'"$bad"'"}}'
  run_status --line
  assert_eq "$BASE · $HINT" "$OUT" "AC2 board.url '$bad' is not used"
done
reset
set_cfg '{"board": {"url": 7}}'
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC2 a non-string board.url is not used"

# board.url overrides a derived URL
reset
set_remote https://gitlab.example.com/grp/proj.git
set_cfg '{"vcs": {"provider": "gitlab"}, "board": {"url": "https://example.com/mine"}}'
run_status --line
assert_eq "$BASE · $HINT · $(osc https://example.com/mine "$BOARD")" "$OUT" "AC2 board.url overrides the derived GitLab URL"

# ── AC3 derived board URLs ──────────────────────────────────────────────────
reset
set_cfg '{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/acme/", "project": "My Proj"}}, "board": {"azure_team": "My Team", "azure_board": "Stories/Epics"}}'
run_status --line
assert_eq "$BASE · $HINT · $(osc 'https://dev.azure.com/acme/My%20Proj/_boards/board/t/My%20Team/Stories%2FEpics' "$BOARD")" "$OUT" "AC3 Azure DevOps board URL, project, team and board percent-encoded"
for drop in team board; do
  reset
  if [ "$drop" = team ]; then
    set_cfg '{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/acme", "project": "P"}}, "board": {"azure_board": "B"}}'
  else
    set_cfg '{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/acme", "project": "P"}}, "board": {"azure_team": "T"}}'
  fi
  run_status --line
  assert_eq "$BASE · $HINT" "$OUT" "AC3 Azure without board.azure_$drop: no board part"
done
reset
set_cfg '{"vcs": {"provider": "azure", "azure": {"project": "P"}}, "board": {"azure_team": "T", "azure_board": "B"}}'
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC3 Azure without vcs.azure.org_url: no board part"
reset
set_cfg '{"vcs": {"provider": "azure", "azure": {"org_url": "https://dev.azure.com/acme"}}, "board": {"azure_team": "T", "azure_board": "B"}}'
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC3 Azure without vcs.azure.project: no board part"

reset
set_remote https://tok3n:s3cret@gitlab.example.com/grp/sub/proj.git
set_cfg '{"vcs": {"provider": "gitlab"}}'
run_status --line
assert_eq "$BASE · $HINT · $(osc https://gitlab.example.com/grp/sub/proj/-/boards "$BOARD")" "$OUT" "AC3 GitLab board URL from the origin: subgroups kept, credentials and .git dropped"
assert_not_contains "$OUT" "s3cret" "AC3 no credential reaches the line"
set_remote git@gitlab.example.com:grp/proj.git
run_status --line
assert_eq "$BASE · $HINT · $(osc https://gitlab.example.com/grp/proj/-/boards "$BOARD")" "$OUT" "AC3 GitLab board URL from an ssh remote"

reset
BELL=$'\007'
set_remote "https://gitlab.example.com/grp/pr${BELL}oj.git"
set_cfg '{"vcs": {"provider": "gitlab"}}'
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC3 GitLab board URL with a control character in the origin: no board part, no escape injected"

reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}}'
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC3 GitHub with no board.url: no board part"

# ── AC4 board.enabled false ─────────────────────────────────────────────────
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"enabled": false, "url": "https://example.com/b/1"}}'
set_map acme/widget acme-widget.html
ui_record
run_status --line
assert_eq "$BASE · $(osc "$(dash acme-widget.html)" "$DASH")" "$OUT" "AC4 board.enabled false: no board part, the dashboard stays"

# ── AC5 no network call ─────────────────────────────────────────────────────
reset
set_cfg '{"vcs": {"provider": "gitlab"}, "board": {"enabled": true}}'
set_remote https://gitlab.example.com/grp/proj.git
set_map grp/proj grp-proj.html
ui_record
run_status --line
PLAIN="$OUT"
SHIMS="$SANDBOX/shims"
mkdir -p "$SHIMS"
for t in gh curl; do
  printf '#!/bin/sh\necho ran >> "%s/%s.ran"\nexit 1\n' "$SANDBOX" "$t" > "$SHIMS/$t"
  chmod +x "$SHIMS/$t"
done
OUT="$(cd "$SANDBOX" && printf '' | env PATH="$SHIMS:$PATH" bash "$STATUS" --line 2>/dev/null)"
assert_contains "$PLAIN" "${ESC}]8;;http://127.0.0.1:" "AC5 the baseline run has links"
assert_eq "$PLAIN" "$OUT" "AC5 the output is the same with gh and curl shimmed to fail"
assert_file_absent "$SANDBOX/gh.ran" "AC5 gh did not run"
assert_file_absent "$SANDBOX/curl.ran" "AC5 curl did not run"
# the idle line too
rm -f "$LOG"
OUT="$(cd "$SANDBOX" && printf '' | env PATH="$SHIMS:$PATH" bash "$STATUS" --line 2>/dev/null)"
assert_file_absent "$SANDBOX/gh.ran" "AC5 gh did not run (idle line)"
assert_file_absent "$SANDBOX/curl.ran" "AC5 curl did not run (idle line)"

# ── AC6 the idle line ───────────────────────────────────────────────────────
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"url": "https://example.com/b/1"}}'
set_map acme/widget acme-widget.html
ui_record
IDLE="talos idle · $(osc "$(dash acme-widget.html)" "$DASH") · $(osc https://example.com/b/1 "$BOARD")"
rm -f "$LOG"
run_status --line
assert_eq "$IDLE" "$OUT" "AC6 no log: the idle line with the links"
assert_eq "0" "$RC" "AC6 exit 0"
: > "$LOG"
run_status --line
assert_eq "$IDLE" "$OUT" "AC6 an empty log: the idle line"
merged_issue
run_status --line
assert_eq "$IDLE" "$OUT" "AC6 only a merged issue: the idle line"
active_issue
set_cfg '{"events": {"path": "../outside.jsonl"}, "vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"url": "https://example.com/b/1"}}'
run_status --line
assert_eq "$IDLE" "$OUT" "AC6 an events.path that leaves the common dir: the idle line"
# a Talos config with no board and no record: the idle line carries the hint only
reset
set_cfg '{}'
rm -f "$LOG"
run_status --line
assert_eq "talos idle · $HINT" "$OUT" "AC6 a Talos config and nothing to link: talos idle and the hint"
# a global config alone counts
reset
mkdir -p "$TALOS_HOME"
printf '%s\n' '{"dashboard": {"autostart": false}}' > "$TALOS_HOME/talos.pipeline.json"
rm -f "$LOG"
run_status --line
assert_eq "talos idle · $HINT" "$OUT" "AC6 a config in TALOS_HOME is a Talos config"
# no Talos config: nothing
reset
rm -f "$LOG"
run_status --line
assert_eq "" "$OUT" "AC6 no Talos config, no log: nothing"
: > "$LOG"
run_status --line
assert_eq "" "$OUT" "AC6 no Talos config, empty log: nothing"
merged_issue
run_status --line
assert_eq "" "$OUT" "AC6 no Talos config, merged issue: nothing"
# not a git repo
mkdir -p "$TALOS_HOME"
printf '%s\n' '{"dashboard": {"autostart": false}}' > "$TALOS_HOME/talos.pipeline.json"
RUN_DIR="$NOGIT"
run_status --line
assert_eq "" "$OUT" "AC6 outside a git repo: nothing"
assert_eq "0" "$RC" "AC6 outside a git repo: exit 0"

# ── AC7 TALOS_STATUSLINE_LINKS=0 ────────────────────────────────────────────
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"url": "https://example.com/b/1"}}'
set_map acme/widget acme-widget.html
ui_record
TALOS_STATUSLINE_LINKS=0 run_status --line
assert_eq "$BASE" "$OUT" "AC7 links off: the issue line as before, no link parts"
assert_not_contains "$OUT" "$ESC" "AC7 links off: no ESC byte"
assert_not_contains "$OUT" "dashboard" "AC7 links off: not even the plain hint"
rm -f "$LOG"
TALOS_STATUSLINE_LINKS=0 run_status --line
assert_eq "talos idle" "$OUT" "AC7 links off: the idle line is just talos idle"
for v in 1 '' yes 00; do
  TALOS_STATUSLINE_LINKS="$v" run_status --line
  assert_eq "$IDLE" "$OUT" "AC7 TALOS_STATUSLINE_LINKS='$v' shows the links"
done

# ── AC8 the chain wrapper, and failures that stay silent ────────────────────
CHAIN="$TALOS_ROOT/scripts/talos-statusline.sh"
CC="$SANDBOX/cc"
TH="$SANDBOX/th-chain"
SD="$TALOS_ROOT/scripts"
mkdir -p "$CC" "$TH"
printf '%s\n' '{"statusLine": {"type": "command", "command": "echo ORIG"}}' > "$CC/settings.json"
env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" >/dev/null 2>&1
CMD="$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["statusLine"]["command"])' "$CC/settings.json" 2>/dev/null)"
assert_contains "$CMD" "statusline-chain.sh" "AC8 the wrapper is wired"

# chain_vs_direct LABEL -- the wrapper's last row is byte-identical to the script alone.
chain_vs_direct() {
  local direct chain rc
  direct="$(cd "$SANDBOX" && printf '{"session_id":"x"}' | env TALOS_HOME="$TH" bash "$STATUS" --line 2>/dev/null)"
  chain="$(cd "$SANDBOX" && printf '{"session_id":"x"}' | env TALOS_HOME="$TH" sh -c "$CMD" 2>/dev/null)"
  rc=$?
  assert_eq "0" "$rc" "AC8 $1: the chained command exits 0"
  assert_eq "ORIG${NL}${direct}" "$chain" "AC8 $1: the Talos row reaches stdout byte-identical to talos-status.sh --line"
  CHAIN_DIRECT="$direct"
}

reset
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"url": "https://example.com/b/1"}, "dashboard": {"autostart": false}}' > "$SANDBOX/talos.pipeline.json"
mkdir -p "$TH/maps"
printf '%s\n' '{"acme/widget": {"file": "acme-widget.html"}}' > "$TH/maps/index.json"
: > "$TH/maps/acme-widget.html"
( TALOS_HOME="$TH" ui_record )
chain_vs_direct "links"
assert_contains "$CHAIN_DIRECT" "${ESC}]8;;$(dash acme-widget.html)${ESC}\\${DASH}" "AC8 the line under test carries the dashboard link"
assert_contains "$CHAIN_DIRECT" "${ESC}]8;;https://example.com/b/1${ESC}\\board" "AC8 the line under test carries the board link"
assert_not_contains "$CHAIN_DIRECT" "file://" "AC8 the chained line carries no file:// text"

# a malformed index, a malformed config, an unreadable remote: the rest of the
# line prints, and the dashboard degrades -- no registry page means the fleet
# view, never a dropped segment or a crash.
printf '%s\n' '{not json' > "$TH/maps/index.json"
chain_vs_direct "malformed index"
assert_contains "$CHAIN_DIRECT" "$BASE" "AC8 a malformed index: the line still prints"
assert_contains "$CHAIN_DIRECT" "${ESC}]8;;$(fleet)${ESC}\\${DASH}" "AC8 a malformed index: the fleet view is linked"
assert_not_contains "$CHAIN_DIRECT" "/map/" "AC8 a malformed index: no map page in the URL"
printf '%s\n' '[1, 2' > "$SANDBOX/talos.pipeline.json"
chain_vs_direct "malformed config"
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$CHAIN_DIRECT" "AC8 a malformed config: the issue line, the fleet link"
printf '%s\n' '{"vcs": {"provider": "gitlab"}}' > "$SANDBOX/talos.pipeline.json"
git -C "$SANDBOX" remote remove origin
chain_vs_direct "no remote"
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$CHAIN_DIRECT" "AC8 no origin remote: the issue line, the fleet link"
set_remote 'not a url at all'
chain_vs_direct "garbage remote"
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$CHAIN_DIRECT" "AC8 a garbage remote: the issue line, the fleet link"
printf '%s\n' '{"vcs": {"provider": 5, "azure": 3}, "board": 4, "repo": []}' > "$SANDBOX/talos.pipeline.json"
chain_vs_direct "wrong-typed config"
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$CHAIN_DIRECT" "AC8 wrong-typed config values: the issue line, the fleet link"
mkdir -p "$TH/maps/index.json.d"
rm -f "$TH/maps/index.json"
ln -s "$TH/maps/index.json.d" "$TH/maps/index.json"
chain_vs_direct "index is a directory"
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$CHAIN_DIRECT" "AC8 an index that is a directory: the issue line, the fleet link"

# ── AC9 an active issue, no registry page, no board.url ─────────────────────
reset
set_cfg '{"vcs": {"provider": "github", "repo": "acme/widget"}}'
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC9 an active issue with no record and no board.url: the hint line"
assert_not_contains "$OUT" "$ESC" "AC9 no escape sequence in that line"
ui_record
run_status --line
assert_eq "$BASE · $(osc "$(fleet)" "$DASH")" "$OUT" "AC9 an active issue with a live record and no map: the fleet link"
clear_cfg
run_status --line
assert_eq "$BASE · $HINT" "$OUT" "AC9 an active issue with no Talos config at all: the hint line"

[ "$_FAIL" -eq 0 ] || { printf '%d failed\n' "$_FAIL" >&2; exit 1; }
printf 'test-statusline-links-883: %d passed\n' "$_PASS"
