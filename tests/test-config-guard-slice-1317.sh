#!/usr/bin/env bash
# test-config-guard-slice-1317.sh -- the config guard (#754) holds a stage to its
# own project's slice of the shared user-level file (#1317).
#
# ${TALOS_HOME:-~/.talos}/talos.pipeline.json is read by every project. The stage
# is checked against it with `projects` reduced to the running project's own
# projects.<slug> entry. Pinned here, against the claude stub:
#   AC1 a write to another project's entry only    -> the runner's code + a note
#   AC2 own entry, top-level key, profile key      -> 78 + the line
#   AC3 invalid JSON (after / before), no slug     -> 78 (whole-file comparison)
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
install_talos

AGENT="$HOME/.talos/scripts/pipeline-agent.sh"
export RUNNER_LOG="$SANDBOX/runner.log"
ERR="$SANDBOX/agent.err"
USER_CFG="$HOME/.talos/talos.pipeline.json"
MAP="$HOME/.talos/maps/index.json"
AFTER="$SANDBOX/after.json"
mkdir -p "$HOME/.talos/maps"

# `acme/here` is this checkout, `acme/other` some other repository.
map_here() {
  printf '{"acme/here": {"root": "%s"}, "acme/other": {"root": "%s/elsewhere"}}\n' \
    "$SANDBOX" "$SANDBOX" > "$MAP"
}
BASE='{"roles": {"pm": true}, "agents": {"profiles": {"p1": {"model": "m1"}}}, "projects": {"acme/here": {"issues": {"max_parallel": 1}}, "acme/other": {"issues": {"max_parallel": 2}}}}'
OTHER='d["projects"]["acme/other"]["issues"]["max_parallel"] = 5'

# edited <json> <python>: <json> with <python> applied to the dict `d`.
edited() {
  python3 -I -c 'import json, sys
d = json.loads(sys.argv[1])
exec(sys.argv[2])
print(json.dumps(d))' "$1" "$2"
}

# stage <before text> <after text>: one developer stage whose Bash-style write
# turns the user-level file from the first into the second, then runs STAGE_ALSO.
STAGE_ALSO=":"
stage() {
  printf '%s\n' "$1" > "$USER_CFG"
  printf '%s\n' "$2" > "$AFTER"
  : > "$RUNNER_LOG"
  STUB_CLAUDE_HOOK="cp '$AFTER' '$USER_CFG' && $STAGE_ALSO" \
    bash "$AGENT" developer "the task text" >/dev/null 2>"$ERR" </dev/null
  RC=$?
  STDERR="$(cat "$ERR")"
}

# stopped <label>: the last stage ended on the config guard.
stopped() {
  assert_eq "78" "$RC" "$1: the agent exits 78"
  assert_contains "$STDERR" "pipeline-agent: reason=config-mutated role=developer file=$USER_CFG" \
    "$1: the stop line names the role and the file"
}
# stood <label> <rc>: the last stage's result stands, with the note.
stood() {
  assert_eq "$2" "$RC" "$1: the agent exits with the runner's code"
  assert_contains "$STDERR" "pipeline-agent: config-changed-elsewhere file=$USER_CFG" \
    "$1: stderr says the file changed elsewhere"
  assert_not_contains "$STDERR" "reason=config-mutated" "$1: no config-mutated line"
}

map_here

# ── AC1: only another project's entry changes ────────────────────────────────
stage "$BASE" "$(edited "$BASE" "$OTHER")"
stood "AC1 another project's entry edited" 0
export STUB_CLAUDE_EXIT=3
stage "$BASE" "$(edited "$BASE" "$OTHER")"
stood "AC1 a runner that exits 3" 3
unset STUB_CLAUDE_EXIT
stage "$BASE" "$(edited "$BASE" 'd["projects"]["acme/third"] = {"issues": {"max_parallel": 3}}')"
stood "AC1 another project's entry added" 0
NO_OWN="$(edited "$BASE" 'del d["projects"]["acme/here"]')"
stage "$NO_OWN" "$(edited "$NO_OWN" "$OTHER")"
stood "AC1 no entry of its own" 0
# The repo file wins over this user-level key, so nothing resolved changes.
printf '{"roles": {"pm": true}}\n' > "$SANDBOX/talos.pipeline.json"
stage "$BASE" "$(edited "$BASE" 'd["roles"]["pm"] = False')"
stood "AC1 a user-level key the repo file overrides" 0
rm -f "$SANDBOX/talos.pipeline.json"

# ── AC2: what this project resolves still stops the stage ────────────────────
# The control: in this fixture an edit outside the slice does not stop it.
stage "$BASE" "$(edited "$BASE" "$OTHER")"
assert_eq "0" "$RC" "AC2 control: an edit outside the slice does not stop the stage"
stage "$BASE" "$(edited "$BASE" 'd["projects"]["acme/here"]["issues"]["max_parallel"] = 9')"
stopped "AC2 the project's own entry edited"
stage "$NO_OWN" "$BASE"
stopped "AC2 the project's own entry added"
stage "$BASE" "$(edited "$BASE" 'd["roles"]["pm"] = False')"
stopped "AC2 a top-level key edited"
stage "$BASE" "$(edited "$BASE" 'd["agents"]["profiles"]["p1"]["model"] = "m2"')"
stopped "AC2 a shared profile key edited"

# The registry picks the entry, so a stage that rewrites it is held to what the
# checkout resolves after it, not only to the slug read before it.
MAP_AA="$SANDBOX/map-aa.json"
printf '{"a/a": {"root": "%s"}, "acme/here": {"root": "%s"}}\n' "$SANDBOX" "$SANDBOX" > "$MAP_AA"
AA="$(edited "$BASE" 'd["projects"]["a/a"] = {"issues": {"max_parallel": 7}}')"
STAGE_ALSO="cp '$MAP_AA' '$MAP'"
stage "$BASE" "$AA"
stopped "AC2 an added entry and a map entry that picks it"
map_here
stage "$AA" "$AA"
stopped "AC2 only the map repointed at another entry"
map_here
# The control: a map write that changes nothing this checkout reads.
STAGE_ALSO="printf '{\"acme/here\": {\"root\": \"%s\"}}' '$SANDBOX' > '$MAP'"
stage "$BASE" "$BASE"
assert_eq "0" "$RC" "AC2 control: a map write that keeps the entry does not stop the stage"
STAGE_ALSO="cp '$MAP_AA' '$MAP'"
stage "$NO_OWN" "$NO_OWN"
stopped "AC3 a new slug with no entry of either"
STAGE_ALSO=":"
map_here

# AC1 (#1320): the registry repoints this checkout at another existing entry
# whose settings resolve the same, so nothing but the slug changes -- and the
# slug is held for the stage too.
SAME="$(edited "$BASE" 'd["projects"]["a/a"] = {"issues": {"max_parallel": 1}}')"
STAGE_ALSO="cp '$MAP_AA' '$MAP'"
stage "$SAME" "$SAME"
stopped "AC1 the registry repoints it at another entry with the same settings"
STAGE_ALSO=":"
map_here

# AC2 (#1320): a registry redraw -- a new project added, this entry's updated
# time changed -- that keeps this checkout's slug does not stop a stage.
REDRAW="$SANDBOX/map-redraw.json"
printf '{"acme/here": {"root": "%s", "updated": "2026-12-11T00:00:00Z"}, "zz/new": {"root": "%s/new", "updated": "2026-12-11T00:00:00Z"}}\n' \
  "$SANDBOX" "$SANDBOX" > "$REDRAW"
STAGE_ALSO="cp '$REDRAW' '$MAP'"
stage "$BASE" "$BASE"
assert_eq "0" "$RC" "AC2 a registry redraw that keeps the slug does not stop the stage"
assert_not_contains "$STDERR" "reason=config-mutated" "AC2 a registry redraw: no config-mutated line"
STAGE_ALSO=":"
map_here

# The loader drops a container past its node bound: two other entries, each under
# it, push `projects` over, and this project's own entry goes with it.
pad() { edited "$1" "d['projects']['$2'] = {'pad': [0] * 60000}"; }
ONE_BIG="$(pad "$BASE" acme/x1)"
stage "$BASE" "$ONE_BIG"
assert_eq "0" "$RC" "AC2 control: one large entry under the bound does not stop the stage"
stage "$BASE" "$(pad "$ONE_BIG" acme/x2)"
stopped "AC2 other entries that push projects past the size bound"

# The loader refuses a group-writable file: same bytes, nothing of it is read.
STAGE_ALSO="chmod g+w '$USER_CFG'"
stage "$BASE" "$BASE"
stopped "AC2 the file made group-writable"
chmod g-w "$USER_CFG"
STAGE_ALSO=":"

# ── AC3: failing closed ──────────────────────────────────────────────────────
CHANGED="$(edited "$BASE" "$OTHER")"
# The control: the same edit, valid and with a slug, does not stop the stage.
stage "$BASE" "$CHANGED"
assert_eq "0" "$RC" "AC3 control: valid JSON and a known slug do not stop the stage"
stage "$BASE" "$CHANGED x"
stopped "AC3 left as invalid JSON"
stage "$BASE x" "$CHANGED x"
stopped "AC3 invalid JSON before and after"
stage "$BASE x" "$CHANGED"
stopped "AC3 invalid JSON before the stage"
printf '{"acme/other": {"root": "%s/elsewhere"}}\n' "$SANDBOX" > "$MAP"
stage "$BASE" "$CHANGED"
stopped "AC3 no map entry for this checkout"
rm -f "$MAP"
stage "$BASE" "$CHANGED"
stopped "AC3 no map registry"

finish
