#!/usr/bin/env bash
# test-statusline-chain.sh -- covers #585: the chain wrapper that
# scripts/talos-statusline.sh writes (~/.talos/statusline-chain.sh) runs the
# original Claude Code statusLine command and `talos-status.sh --line` side by
# side, each with the same stdin, its own timeout and its own failure.
#   AC2 the original's line, then the Talos line on the next row (Claude Code
#       prints each output line as a row); both parts get the same stdin JSON
#   AC5 a failing original or a failing/empty Talos part still yields the other
#   AC6 a hanging original does not blank the Talos line
#   SEC1-SEC9 what counts as the Talos wrapper (fixed paths only: a command that
#       names <TALOS_HOME>/statusline-chain.sh; any other command naming that file
#       name is reserved), file ownership, backup guard, recursion guard
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
unset TALOS_STATUSLINE_LINKS   # links on: the plain dashboard tail is pinned literally (#1237)

INSTALL="$TALOS_ROOT/install.sh"
CHAIN="$TALOS_ROOT/scripts/talos-statusline.sh"
BASH_BIN="$(command -v bash)"
STUBBIN="$SANDBOX/stubbin"
mkdir -p "$STUBBIN"
printf '#!/bin/sh\nexit 0\n' > "$STUBBIN/claude"
chmod +x "$STUBBIN/claude"

NL=$'\n'
HOME="$SANDBOX/home"; export HOME
CC="$SANDBOX/cc"; TH="$SANDBOX/th"; SD="$SANDBOX/scripts"
mkdir -p "$HOME" "$SD"

# stub_talos BODY -- a fake talos-status.sh in $SD with the given shell body.
stub_talos() { printf '#!/bin/sh\n%s\n' "$1" > "$SD/talos-status.sh"; }
# stub_orig NAME BODY -- a fake original statusLine command $SANDBOX/NAME.
stub_orig() { printf '#!/bin/sh\n%s\n' "$2" > "$SANDBOX/$1"; chmod +x "$SANDBOX/$1"; }
# settings_cmd -- statusLine.command of $CC/settings.json.
settings_cmd() {
  python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["statusLine"]["command"])' "$CC/settings.json" 2>/dev/null
}
# chain_for ORIGINAL_COMMAND -- a clean settings file with that statusLine, then
# wire against the stub scripts dir; leaves the wrapper command in $CMD.
chain_for() {
  rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH"
  python3 -I -c 'import json,sys; json.dump({"statusLine": {"type": "command", "command": sys.argv[1]}}, open(sys.argv[2], "w"))' "$1" "$CC/settings.json"
  env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" >/dev/null 2>&1
  CMD="$(settings_cmd)"
}
# run_cmd [ENV=VAL ...] -- run $CMD as Claude Code does, JSON on stdin; GOT and RC.
run_cmd() {
  GOT="$(printf '{"session_id":"abc","transcript_path":"/x"}' | env "$@" sh -c "$CMD" 2>/dev/null)"
  RC=$?
}

# ── AC2 both parts, same stdin, original first ──────────────────────────────
stub_orig orig-ok.sh 'cat > "'"$SANDBOX"'/orig.stdin"; echo ORIG'
stub_talos 'cat > "'"$SANDBOX"'/talos.stdin"; echo TALOS'
chain_for "sh $SANDBOX/orig-ok.sh"
run_cmd
assert_eq "0" "$RC" "AC2 the chained command exits 0"
assert_eq "ORIG${NL}TALOS" "$GOT" "AC2 prints the original's line, then the Talos line on the next row"
assert_eq '{"session_id":"abc","transcript_path":"/x"}' "$(cat "$SANDBOX/orig.stdin" 2>/dev/null)" "AC2 the original got the stdin JSON"
assert_eq '{"session_id":"abc","transcript_path":"/x"}' "$(cat "$SANDBOX/talos.stdin" 2>/dev/null)" "AC2 the Talos part got the same stdin JSON"

# the real Talos line, as Claude Code runs it after an install
REPO="$SANDBOX/repo"
mkdir -p "$REPO"
git -C "$REPO" init -q -b main
mkdir -p "$REPO/.git/talos"
printf '{"event":"developer","role":"developer","issue":4,"pr":null,"verdict":"PR_OPENED","tokens":2000,"ts":"2026-10-09T00:00:00Z"}\n' > "$REPO/.git/talos/events.jsonl"
rm -rf "$CC" "$TH"; mkdir -p "$CC"
printf '%s\n' '{"statusLine": {"type": "command", "command": "echo ORIG"}}' > "$CC/settings.json"
env PATH="$STUBBIN:$PATH" CLAUDE_CONFIG_DIR="$CC" TALOS_HOME="$TH" TALOS_AGENTS_HOME="$HOME/.agents" \
  "$BASH_BIN" "$INSTALL" --global --harness claude >/dev/null 2>&1
CMD="$(settings_cmd)"
GOT="$(cd "$REPO" && printf '{"session_id":"x"}' | sh -c "$CMD" 2>/dev/null)"
assert_eq "ORIG${NL}talos #4 stage: reviewer ●○○○ 2k · dashboard: talos.sh ui" "$GOT" "AC2 after install.sh the chained command prints the original then the real Talos line"

# an original that prints several rows keeps them, the Talos line comes last
stub_orig orig-multi.sh 'cat >/dev/null; printf "one\ntwo\n\n"'
stub_talos 'cat >/dev/null; echo TALOS'
chain_for "sh $SANDBOX/orig-multi.sh"
run_cmd
assert_eq "one${NL}two${NL}TALOS" "$GOT" "AC2 a multi-row original keeps its rows, trailing blank lines stripped, Talos last"

# ── AC5 independent failures ────────────────────────────────────────────────
stub_orig orig-fail.sh 'cat >/dev/null; echo oops >&2; exit 3'
stub_talos 'cat >/dev/null; echo TALOS'
chain_for "sh $SANDBOX/orig-fail.sh"
run_cmd
assert_eq "0" "$RC" "AC5 a failing original: exit 0"
assert_eq "TALOS" "$GOT" "AC5 a failing original still yields the Talos line"

stub_orig orig-ok2.sh 'cat >/dev/null; echo ORIG'
stub_talos 'cat >/dev/null; exit 7'
chain_for "sh $SANDBOX/orig-ok2.sh"
run_cmd
assert_eq "0" "$RC" "AC5 a failing Talos part: exit 0"
assert_eq "ORIG" "$GOT" "AC5 a failing Talos part still yields the original line"

stub_talos 'cat >/dev/null'
chain_for "sh $SANDBOX/orig-ok2.sh"
run_cmd
assert_eq "0" "$RC" "AC5 an empty Talos part: exit 0"
assert_eq "ORIG" "$GOT" "AC5 an empty Talos part still yields the original line"

stub_talos 'cat >/dev/null'
chain_for "sh $SANDBOX/orig-fail.sh"
run_cmd
assert_eq "0" "$RC" "AC5 both parts empty: exit 0"
assert_eq "" "$GOT" "AC5 both parts empty prints nothing"

# ── AC6 a hanging original ──────────────────────────────────────────────────
stub_orig orig-hang.sh 'cat >/dev/null; sleep 30; echo LATE'
stub_orig orig-quick.sh 'cat >/dev/null; echo ORIG'
stub_talos 'cat >/dev/null; echo TALOS'
# The baseline (#593): the same wrapper over an original that answers at once.
chain_for "sh $SANDBOX/orig-quick.sh"
T0="$(wall_s)"
run_cmd TALOS_STATUSLINE_TIMEOUT_S=1
BASE="$(since_s "$T0")"
chain_for "sh $SANDBOX/orig-hang.sh"
T0="$(wall_s)"
run_cmd TALOS_STATUSLINE_TIMEOUT_S=1
ELAPSED="$(since_s "$T0")"
assert_eq "0" "$RC" "AC6 a hanging original: exit 0"
assert_eq "TALOS" "$GOT" "AC6 a hanging original does not blank the Talos line"
assert_cut_short "AC6 the wrapper returns within the timeout plus a margin (${ELAPSED}s, baseline ${BASE}s)" "$ELAPSED" "$BASE" 30

# ── AC6 timeout fallbacks: no timeout/gtimeout on PATH (the macOS default) ──
MINBIN="$SANDBOX/minbin"
mkdir -p "$MINBIN"
for t in bash sh cat mktemp rm python3 sleep; do
  ln -sf "$(command -v "$t")" "$MINBIN/$t"
done
assert_eq "" "$(env PATH="$MINBIN" sh -c 'command -v timeout; command -v gtimeout' 2>/dev/null)" "AC6 the minimal PATH has no timeout or gtimeout"
stub_orig orig-ok3.sh 'cat >/dev/null; echo ORIG'
stub_talos 'cat >/dev/null; echo TALOS'
chain_for "sh $SANDBOX/orig-ok3.sh"
T0="$(wall_s)"
run_cmd PATH="$MINBIN" TALOS_STATUSLINE_TIMEOUT_S=1
BASE="$(since_s "$T0")"
assert_eq "ORIG${NL}TALOS" "$GOT" "AC6 without timeout/gtimeout both lines still print"
chain_for "sh $SANDBOX/orig-hang.sh"
T0="$(wall_s)"
run_cmd PATH="$MINBIN" TALOS_STATUSLINE_TIMEOUT_S=1
ELAPSED="$(since_s "$T0")"
assert_eq "TALOS" "$GOT" "AC6 without timeout/gtimeout a slow original is cut off and the Talos line shows"
assert_cut_short "AC6 without timeout/gtimeout the wrapper returns in time (${ELAPSED}s, baseline ${BASE}s)" "$ELAPSED" "$BASE" 30

# ── a user's own script named statusline-chain.sh is never touched (security) ─
USER_DIR="$SANDBOX/userbin"
mkdir -p "$USER_DIR"
USER_SH="$USER_DIR/statusline-chain.sh"
printf '#!/bin/sh\ncat >/dev/null\necho MINE\n' > "$USER_SH"
chmod +x "$USER_SH"
USER_BEFORE="$(cat "$USER_SH")"
stub_talos 'cat >/dev/null; echo TALOS'

# Reserved (R2/R3/R5): a user's script of that name elsewhere is neither chained nor
# deleted nor overwritten; wire and undo leave settings.json and the state files alone.
rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH"
printf '{"statusLine": {"type": "command", "command": "bash %s"}}\n' "$USER_SH" > "$CC/settings.json"
SET_BEFORE="$(cat "$CC/settings.json")"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
assert_eq "$USER_BEFORE" "$(cat "$USER_SH" 2>/dev/null)" "SEC1 undo leaves a user's statusline-chain.sh in place"
assert_eq "$SET_BEFORE" "$(cat "$CC/settings.json")" "SEC1 undo leaves its statusLine alone"
assert_contains "$OUT" "not the Talos wrapper" "SEC1 undo says why it left it"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
assert_eq "$USER_BEFORE" "$(cat "$USER_SH" 2>/dev/null)" "SEC1 wire never overwrites a user's statusline-chain.sh"
assert_eq "$SET_BEFORE" "$(cat "$CC/settings.json")" "SEC1 wire does not chain a user's statusline-chain.sh"
assert_file_absent "$TH/statusline-chain.sh" "SEC1 wire writes no wrapper"
assert_file_absent "$TH/statusline-previous.json" "SEC1 wire saves no backup"
assert_contains "$OUT" "not the Talos wrapper" "SEC1 wire says it is not the Talos wrapper"

# a relative path is not the Talos wrapper either
rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH" "$SANDBOX/rel"
printf '#!/bin/sh\necho REL\n' > "$SANDBOX/rel/statusline-chain.sh"
printf '{"statusLine": {"type": "command", "command": "bash rel/statusline-chain.sh"}}\n' > "$CC/settings.json"
OUT="$(cd "$SANDBOX" && env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
assert_file_exists "$SANDBOX/rel/statusline-chain.sh" "SEC1 undo leaves a relative-path statusline-chain.sh in place"

# ── SEC2 the wrapper holds the original command, so it is 0700 like the backup ─
chain_for "sh $SANDBOX/orig-ok3.sh"
assert_eq "700" "$(python3 -I -c 'import os,sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o777)[2:])' "$TH/statusline-chain.sh")" "SEC2 the wrapper is mode 0700"
assert_eq "600" "$(python3 -I -c 'import os,sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o777)[2:])' "$TH/statusline-previous.json")" "SEC2 the backup is mode 0600"

# ── SEC3 a placeholder inside the user's command is data, not a template slot ─
SD_SAVE="$SD"; SD="$SANDBOX/my scripts"
mkdir -p "$SD"
stub_talos 'cat >/dev/null; echo TALOS'
chain_for "echo @STATUS@ @ORIG@"
run_cmd
assert_eq "@STATUS@ @ORIG@${NL}TALOS" "$GOT" "SEC3 @STATUS@ and @ORIG@ in the original command stay literal"
SD="$SD_SAVE"

# ── SEC4 any command that references the wrapper is "chained" (rule A/B) ────
# The wrapper lives under $HOME/.talos so the ~ and $HOME forms resolve to it.
stub_orig orig-ok4.sh 'cat >/dev/null; echo ORIG'
stub_talos 'cat >/dev/null; echo TALOS'
TH_SAVE="$TH"
for form in \
  "TALOS_STATUSLINE_TIMEOUT_S=5 bash @W@" \
  "bash ~/.talos/statusline-chain.sh" \
  'bash $HOME/.talos/statusline-chain.sh' \
  'bash ${HOME}/.talos/statusline-chain.sh' \
  'bash ${TALOS_HOME}/statusline-chain.sh' \
  'bash "$TALOS_HOME/statusline-chain.sh"' \
  "sh @W@"; do
  TH="$HOME/.talos"
  chain_for "sh $SANDBOX/orig-ok4.sh"
  CMD="${form//@W@/$TH/statusline-chain.sh}"
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d["statusLine"]["command"]=sys.argv[2]; json.dump(d, open(sys.argv[1],"w"))' "$CC/settings.json" "$CMD"
  B_BACKUP="$(cat "$TH/statusline-previous.json")"
  B_SET="$(cat "$CC/settings.json")"
  B_WRAP="$(cat "$TH/statusline-chain.sh")"
  OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
  assert_eq "$B_BACKUP" "$(cat "$TH/statusline-previous.json")" "SEC4 [$form] the backup is not overwritten"
  assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC4 [$form] statusLine.command is kept as written"
  assert_eq "$B_WRAP" "$(cat "$TH/statusline-chain.sh")" "SEC4 [$form] the wrapper is unchanged (no self-call)"
  assert_not_contains "$(cat "$TH/statusline-chain.sh")" "statusline-chain.sh" "SEC4 [$form] the wrapper never names itself"
  run_cmd TALOS_HOME="$TH"
  assert_eq "ORIG${NL}TALOS" "$GOT" "SEC4 [$form] the wrapper still runs the original once, then Talos"
  env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" >/dev/null 2>&1
  assert_eq "sh $SANDBOX/orig-ok4.sh" "$(settings_cmd)" "SEC4 [$form] undo restores the original from the backup"
  assert_file_absent "$TH/statusline-chain.sh" "SEC4 [$form] undo deletes the wrapper"
  assert_file_absent "$TH/statusline-previous.json" "SEC4 [$form] undo deletes the backup"
done
TH="$TH_SAVE"

# ── SEC5 a headerless file at the state path is the user's (rule C) ──────────
TH="$HOME/.talos"
rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH"
printf '#!/bin/sh\necho MINE\n' > "$TH/statusline-chain.sh"
printf '{"command": "other"}\n' > "$TH/statusline-previous.json"
printf '{"statusLine": {"type": "command", "command": "bash %s/statusline-chain.sh"}}\n' "$TH" > "$CC/settings.json"
B_FILE="$(cat "$TH/statusline-chain.sh")"
B_SET="$(cat "$CC/settings.json")"
B_BACKUP="$(cat "$TH/statusline-previous.json")"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
assert_eq "$B_FILE" "$(cat "$TH/statusline-chain.sh")" "SEC5 wire leaves a headerless file at the state path alone"
assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC5 wire leaves settings.json alone"
assert_eq "$B_BACKUP" "$(cat "$TH/statusline-previous.json")" "SEC5 wire leaves the backup alone"
assert_contains "$OUT" "$TH/statusline-chain.sh" "SEC5 wire names the file in a notice"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
assert_eq "$B_FILE" "$(cat "$TH/statusline-chain.sh" 2>/dev/null)" "SEC5 undo does not delete a headerless file at the state path"
assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC5 undo does not remove a statusLine that names it"
assert_eq "$B_BACKUP" "$(cat "$TH/statusline-previous.json" 2>/dev/null)" "SEC5 undo keeps the backup beside a user's file"
assert_not_contains "$OUT" "removed:" "SEC5 undo claims no deletion"
assert_not_contains "$OUT" "restored:" "SEC5 undo claims no restore"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c .)" "SEC5 undo prints one notice"

# the same file with a foreign statusLine: nothing is written
rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH"
printf '#!/bin/sh\necho MINE\n' > "$TH/statusline-chain.sh"
printf '{"statusLine": {"type": "command", "command": "echo foreign"}}\n' > "$CC/settings.json"
B_SET="$(cat "$CC/settings.json")"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
assert_eq "$B_FILE" "$(cat "$TH/statusline-chain.sh")" "SEC5 a foreign statusLine plus a headerless state file: the file is untouched"
assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC5 and settings.json is untouched"
assert_file_absent "$TH/statusline-previous.json" "SEC5 and no backup is written"
assert_contains "$OUT" "$TH/statusline-chain.sh" "SEC5 and the notice names the file"
TH="$TH_SAVE"

# ── SEC6 a backup that names the wrapper is never written or used (rule D) ───
TH="$HOME/.talos"
chain_for "sh $SANDBOX/orig-ok4.sh"
printf '{"type": "command", "command": "bash %s/statusline-chain.sh"}\n' "$TH" > "$TH/statusline-previous.json"
B_WRAP="$(cat "$TH/statusline-chain.sh")"
B_BACKUP="$(cat "$TH/statusline-previous.json")"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
assert_eq "$B_WRAP" "$(cat "$TH/statusline-chain.sh")" "SEC6 wire does not rewrite the wrapper from a self-referencing backup"
assert_contains "$OUT" "backup" "SEC6 wire says why"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
assert_not_contains "$(cat "$CC/settings.json")" "statusline-chain.sh" "SEC6 undo never restores a statusLine that names the wrapper"
TH="$TH_SAVE"

# ── SEC7 recursion guard: a wrapper started inside a wrapper skips the original ─
stub_talos 'cat >/dev/null; echo TALOS'
chain_for "sh $SANDBOX/orig-ok4.sh"
run_cmd TALOS_STATUSLINE_CHAIN=1
assert_eq "TALOS" "$GOT" "SEC7 with the marker set the wrapper prints the Talos line only"
run_cmd
assert_eq "ORIG${NL}TALOS" "$GOT" "SEC7 without the marker both rows print"

# ── SEC8 fixed paths only (R1): a Talos-header file elsewhere is an ordinary foreign command ─
PL="$SANDBOX/planted"
rm -rf "$CC" "$TH" "$PL"; mkdir -p "$CC" "$TH" "$PL"
printf '# Talos status line chain (#585)\necho DATA\n' > "$PL/status.sh"
printf '{"type": "command", "command": "touch %s/PLANTED"}\n' "$PL" > "$PL/statusline-previous.json"
printf '{"statusLine": {"type": "command", "command": "bash %s/status.sh"}}\n' "$PL" > "$CC/settings.json"
P_FILE="$(cat "$PL/status.sh")"; P_BACKUP="$(cat "$PL/statusline-previous.json")"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
assert_contains "$OUT" "chained" "SEC8 wire chains a header-carrying file elsewhere as a foreign command"
assert_eq "$P_FILE" "$(cat "$PL/status.sh")" "SEC8 wire never touches that file"
assert_eq "$P_BACKUP" "$(cat "$PL/statusline-previous.json")" "SEC8 wire never touches the planted backup"
assert_contains "$(cat "$TH/statusline-previous.json" 2>/dev/null)" "$PL/status.sh" "SEC8 the backup at the fixed path holds the foreign command"
assert_contains "$(settings_cmd)" "$TH/statusline-chain.sh" "SEC8 statusLine now runs the wrapper at the fixed path"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
assert_eq "bash $PL/status.sh" "$(settings_cmd)" "SEC8 undo restores the foreign command from the fixed-path backup"
assert_eq "$P_BACKUP" "$(cat "$PL/statusline-previous.json" 2>/dev/null)" "SEC8 undo never reads or deletes the planted backup"
assert_eq "$P_FILE" "$(cat "$PL/status.sh" 2>/dev/null)" "SEC8 undo never deletes that file"
assert_file_absent "$PL/PLANTED" "SEC8 the planted command never ran"

# undo of a statusLine naming a header file elsewhere, no state at the fixed paths
rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH"
printf '{"statusLine": {"type": "command", "command": "bash %s/status.sh"}}\n' "$PL" > "$CC/settings.json"
B_SET="$(cat "$CC/settings.json")"
OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC8 undo of a foreign statusLine leaves it alone"
assert_eq "$P_BACKUP" "$(cat "$PL/statusline-previous.json" 2>/dev/null)" "SEC8 undo of a foreign statusLine leaves the planted backup"
assert_contains "$OUT" "nothing to undo" "SEC8 undo of a foreign statusLine with no state says nothing to undo"

# ── SEC9 reserved forms (R2/R3/R5): they name statusline-chain.sh but are not the wrapper ─
stub_orig orig-ok4.sh 'cat >/dev/null; echo ORIG'
stub_talos 'cat >/dev/null; echo TALOS'
USER_ELSE="$SANDBOX/userbin/statusline-chain.sh"
TH9="$SANDBOX/th9"
for form in \
  "bash @W@; echo extra" \
  "bash -c 'bash @W@'" \
  "(bash @W@)" \
  "@W@|tail" \
  "@W@&&true" \
  "bash $USER_ELSE"; do
  TH="$TH9"
  # state absent: nothing is created
  rm -rf "$CC" "$TH"; mkdir -p "$CC" "$TH"
  CMD9="${form//@W@/$TH/statusline-chain.sh}"
  python3 -I -c 'import json,sys; json.dump({"statusLine": {"type": "command", "command": sys.argv[1]}}, open(sys.argv[2], "w"))' "$CMD9" "$CC/settings.json"
  B_SET="$(cat "$CC/settings.json")"
  OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" 2>&1)"
  assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC9 [$form] wire leaves settings.json byte-identical"
  assert_file_absent "$TH/statusline-chain.sh" "SEC9 [$form] wire writes no wrapper"
  assert_file_absent "$TH/statusline-previous.json" "SEC9 [$form] wire saves no backup"
  assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c .)" "SEC9 [$form] wire prints one notice"
  assert_contains "$OUT" "not the Talos wrapper" "SEC9 [$form] the notice says why"
  OUT="$(env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" 2>&1)"
  assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC9 [$form] undo leaves statusLine untouched"
  assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c .)" "SEC9 [$form] undo prints one notice"
  # state present (a real chain): wire and undo change and delete nothing
  chain_for "sh $SANDBOX/orig-ok4.sh"
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d["statusLine"]["command"]=sys.argv[2]; json.dump(d, open(sys.argv[1],"w"))' "$CC/settings.json" "$CMD9"
  B_SET="$(cat "$CC/settings.json")"; B_WRAP="$(cat "$TH/statusline-chain.sh")"; B_BACKUP="$(cat "$TH/statusline-previous.json")"
  env TALOS_HOME="$TH" bash "$CHAIN" wire "$CC/settings.json" "$SD" >/dev/null 2>&1
  assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC9 [$form] with state: wire leaves settings.json alone"
  assert_eq "$B_WRAP" "$(cat "$TH/statusline-chain.sh" 2>/dev/null)" "SEC9 [$form] with state: wire leaves the wrapper alone"
  assert_eq "$B_BACKUP" "$(cat "$TH/statusline-previous.json" 2>/dev/null)" "SEC9 [$form] with state: wire leaves the backup alone"
  env TALOS_HOME="$TH" bash "$CHAIN" undo "$CC/settings.json" >/dev/null 2>&1
  assert_eq "$B_SET" "$(cat "$CC/settings.json")" "SEC9 [$form] with state: undo leaves statusLine untouched"
  assert_eq "$B_WRAP" "$(cat "$TH/statusline-chain.sh" 2>/dev/null)" "SEC9 [$form] with state: undo deletes no wrapper"
  assert_eq "$B_BACKUP" "$(cat "$TH/statusline-previous.json" 2>/dev/null)" "SEC9 [$form] with state: undo deletes no backup"
done
TH="$TH_SAVE"

[ "$_FAIL" -eq 0 ] || { printf '%d failed\n' "$_FAIL" >&2; exit 1; }
printf 'test-statusline-chain: %d passed\n' "$_PASS"
