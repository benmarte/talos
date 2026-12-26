#!/usr/bin/env bash
# tests/test-install-plugin-self-update.sh -- after a successful
# `claude plugin install talos@talos`, install.sh --global runs
# `claude plugin update talos@talos` (#1295): some Claude Code versions load a
# versioned copy of the plugin, which stays old without that update; others
# (seen on 2.1.358) read a directory marketplace's folder, and the update exits
# 0 with nothing to do. The update is never fatal, is skipped when the install
# failed, and the output claims neither a refresh nor one fixed source.
#
# Every case runs the installer with CLAUDE_CONFIG_DIR, TALOS_HOME and
# TALOS_AGENTS_HOME inside the sandbox and with the plugin stub
# (tests/stubs/plugin-claude/claude, put first on PATH by make_sandbox): the
# real `claude`, the real Claude config and the network are never touched.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

INSTALL="$TALOS_ROOT/install.sh"
BASH_BIN="$(command -v bash)"

# newcase <name> -- a fresh Claude config dir, talos home and stub log.
newcase() {
  CASE="$SANDBOX/case-$1"
  case "$CASE" in "$SANDBOX"/case-*) ;; *) echo "refusing: $CASE" >&2; exit 1 ;; esac
  rm -rf "${CASE:?}"
  mkdir -p "$CASE/claude"
  export CLAUDE_STUB_STATE="$CASE/stub-state"
  export CLAUDE_PLUGIN_LOG="$CASE/plugin.log"
  : > "$CLAUDE_PLUGIN_LOG"
  unset CLAUDE_STUB_INSTALL_FAIL CLAUDE_STUB_UPDATE_RC CLAUDE_STUB_UPDATE_RAW
}

# inst [args...] -- install.sh --global with the Claude adapter. $OUT, $RC.
inst() {
  OUT="$(env CLAUDE_CONFIG_DIR="$CASE/claude" TALOS_HOME="$CASE/talos" TALOS_AGENTS_HOME="$CASE/agents" \
    "$BASH_BIN" "$INSTALL" --global --harness claude --no-statusline "$@" 2>&1)"; RC=$?
}

# calls <pattern> -- how many logged stub calls match.
calls() { grep -c -- "$1" "$CLAUDE_PLUGIN_LOG" || true; }
# line_of <pattern> -- the log line number of the first matching stub call.
line_of() { grep -n -- "$1" "$CLAUDE_PLUGIN_LOG" | head -1 | cut -d: -f1; }

# ── AC1: a successful install updates the talos plugin once, after install ───
newcase ok
inst
assert_eq "0" "$RC" "AC1 install.sh --global exits 0"
assert_eq "1" "$(calls '\[plugin\] \[update\] \[talos@talos\] \[--json\]')" "AC1 calls claude plugin update talos@talos once"
_in="$(line_of '\[plugin\] \[install\] \[talos@talos\]')"
_up="$(line_of '\[plugin\] \[update\] \[talos@talos\]')"
assert_eq "1" "$([ -n "$_in" ] && [ -n "$_up" ] && [ "$_in" -lt "$_up" ] && echo 1 || echo 0)" "AC1 the update runs after claude plugin install talos@talos"

# ── AC2: a failed update is one notice naming the manual command, exit 0 ─────
newcase update-fails
export CLAUDE_STUB_UPDATE_RC=1
inst --no-agent-skills
assert_eq "0" "$RC" "AC2 a failed plugin update: the install still exits 0"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep 'notice:' | grep -c 'claude plugin update talos@talos')" "AC2 a failed plugin update: one notice line names claude plugin update talos@talos"
assert_contains "$(printf '%s\n' "$OUT" | grep 'notice:' | grep 'update talos@talos')" "to update it yourself: claude plugin update talos@talos" "AC2 a failed plugin update: the notice gives the command to run by hand"
assert_contains "$OUT" "Done. Global Talos install" "AC2 a failed plugin update: the install runs to Done."
assert_contains "$OUT" "claude plugin list --json" "AC2 a failed plugin update: the output still says how to check the plugin source"
assert_not_contains "$OUT" "update check finished" "AC2 a failed plugin update: no success line"
unset CLAUDE_STUB_UPDATE_RC

# ── AC3: a failed install skips every later plugin step, update included ─────
newcase install-fails
export CLAUDE_STUB_INSTALL_FAIL=1
inst --no-agent-skills
assert_eq "1" "$(calls '\[plugin\] \[install\] \[talos@talos\]')" "AC3 a failed install is still attempted"
assert_eq "0" "$(calls '\[plugin\] \[update\] \[talos@talos\]')" "AC3 a failed install: no claude plugin update talos@talos call"
unset CLAUDE_STUB_INSTALL_FAIL

# ── the update exits 0 with nothing to do: no claim that anything changed ────
# On a fresh registration and on a kept GitHub marketplace alike.
for _src in local github; do
  newcase "up-to-date-$_src"
  if [ "$_src" = github ]; then
    mkdir -p "$CLAUDE_STUB_STATE"
    printf 'github\tbenmarte/talos\n' > "$CLAUDE_STUB_STATE/marketplace"
  fi
  export CLAUDE_STUB_UPDATE_RAW='{"command":"update","outcome":"ok","updateOutcome":"up_to_date"}'
  inst --no-agent-skills
  assert_eq "0" "$RC" "already current ($_src): the install exits 0"
  assert_eq "1" "$(calls '\[plugin\] \[update\] \[talos@talos\] \[--json\]')" "already current ($_src): the update is still requested once"
  assert_eq "0" "$(printf '%s\n' "$OUT" | grep 'talos@talos' | grep -ciE 'updated|refreshed|now updates')" "already current ($_src): no plugin line claims an update"
  assert_not_contains "$OUT" "'claude plugin update talos@talos' failed" "already current ($_src): not reported as a failure"
  assert_contains "$OUT" "claude plugin list --json" "already current ($_src): the output says how to check the plugin source"
  assert_contains "$OUT" "readFromFolder" "already current ($_src): and which field tells a folder read from a copy"
done
unset CLAUDE_STUB_UPDATE_RAW

# ── AC4: the note allows for either source and asks for a restart ────────────
newcase note
inst --no-agent-skills
assert_eq "0" "$RC" "AC4 install.sh --global exits 0"
assert_not_contains "$OUT" "reads the plugin from that checkout" "AC4 the output no longer claims Claude Code reads the plugin from the checkout"
assert_contains "$(printf '%s\n' "$OUT" | grep 'registered: talos@talos')" "restart" "AC4 the registered-plugin line tells the user to restart Claude Code sessions"
assert_contains "$OUT" "versioned copy" "AC4 the note says the plugin may be loaded from a versioned copy"

finish
