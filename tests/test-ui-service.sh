#!/usr/bin/env bash
# talos.sh ui --install-service / --uninstall-service (#1586): the opt-in
# launchd agent or systemd --user unit that starts the dashboard at login, and
# install.sh --global's restart of an installed one. Offline: launchctl,
# systemctl and uname are stubs first on PATH that only log, HOME and
# TALOS_HOME are the sandbox's, so no real agent or unit is ever touched.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
U="$SANDBOX/stub-uname"; M="$SANDBOX/stub-managers"; NONE="$SANDBOX/no-managers"
export SVC_LOG="$SANDBOX/svc.log" TALOS_HOME="$SANDBOX/talos home"
PLIST="$HOME/Library/LaunchAgents/dev.talos.ui.plist"
UNIT="$HOME/.config/systemd/user/talos-ui.service"
CMD="$TALOS_HOME/scripts/talos.sh"
mkdir -p "$U" "$M" "$NONE" "$TALOS_HOME/scripts" || exit 1
: > "$CMD"
for c in launchctl systemctl; do printf '#!/bin/sh\necho "%s $*" >> "$SVC_LOG"\n' "$c" > "$M/$c"; done
printf '#!/bin/sh\necho "${FAKE_UNAME:-Linux}"\n' > "$U/uname"
chmod +x "$U/uname" "$M/launchctl" "$M/systemctl" || exit 1
# A PATH with every tool but the two service managers (CI images ship systemctl).
IFS=: read -ra _dirs <<< "$PATH"
for d in "${_dirs[@]}"; do ln -s "$d"/* "$NONE"/ 2>/dev/null; done
rm -f "$NONE/launchctl" "$NONE/systemctl"
export PATH="$U:$M:$PATH"
GUI="gui/$(id -u)"

# svc [VAR=value...] <talos.sh args...>: OUT RC and LOG (the managers' calls).
svc() {
  local e=()
  while [[ "${1:-}" == *=* ]]; do e+=("$1"); shift; done
  : > "$SVC_LOG"; OUT="$(cd "$SANDBOX" && env ${e[@]+"${e[@]}"} bash "$TALOS" "$@" 2>&1 </dev/null)"; RC=$?; LOG="$(cat "$SVC_LOG")"
}
flat() { tr -d ' \n\t'; }
mode() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1" 2>/dev/null; }
umask 022
# A world-readable log left by an earlier install: ui.log carries the token URL.
mkdir -p "$TALOS_HOME/logs" && : > "$TALOS_HOME/logs/ui.log" && chmod 755 "$TALOS_HOME/logs" && chmod 644 "$TALOS_HOME/logs/ui.log"

# ── AC1: macOS writes the LaunchAgent plist and bootstraps it ────────────────
svc FAKE_UNAME=Darwin ui --install-service
assert_eq_ctx 0 "$RC" "AC1 install-service on a faked macOS exits 0" "$OUT"
assert_contains "$OUT" "$PLIST" "AC1 it prints the plist path"
P="$(flat < "$PLIST" 2>/dev/null)"
assert_contains "$P" "<key>RunAtLoad</key><true/>" "AC1 the plist sets RunAtLoad true"
assert_contains "$P" "<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>" "AC1 the plist sets KeepAlive SuccessfulExit false"
assert_contains "$P" "$(printf '<string>%s</string><string>ui</string><string>--no-open</string><string>--service</string>' "$CMD" | flat)" \
  "AC1 the plist runs the absolute talos.sh ui --no-open --service"
assert_contains "$LOG" "launchctl bootstrap $GUI $PLIST" "AC1 it calls launchctl bootstrap on the plist"
assert_eq "700 600" "$(mode "$TALOS_HOME/logs") $(mode "$TALOS_HOME/logs/ui.log")" "AC1 an earlier log and its directory are made private (700 and 600)"
assert_contains "$P" "<key>Umask</key><integer>63</integer>" "AC1 the plist sets Umask 63 so a re-created log stays private"
rm -rf "${TALOS_HOME:?}/logs"

# ── AC2: Linux writes the user unit and enables it ───────────────────────────
svc FAKE_UNAME=Linux ui --install-service
assert_eq_ctx 0 "$RC" "AC2 install-service on a faked Linux exits 0" "$OUT"
assert_contains "$OUT" "$UNIT" "AC2 it prints the unit path"
assert_contains "$(cat "$UNIT" 2>/dev/null)" "Restart=on-failure" "AC2 the unit sets Restart=on-failure"
assert_contains "$(cat "$UNIT" 2>/dev/null)" "ExecStart=\"$CMD\" ui --no-open --service" "AC2 the unit runs the same command"
assert_contains "$LOG" "systemctl --user enable --now talos-ui.service" "AC2 it calls systemctl --user enable --now"
assert_eq "700 600" "$(mode "$TALOS_HOME/logs") $(mode "$TALOS_HOME/logs/ui.log")" "AC2 a fresh log and its directory are private under umask 022 (700 and 600)"
assert_contains "$(cat "$UNIT" 2>/dev/null)" "UMask=0077" "AC2 the unit sets UMask=0077"
svc FAKE_UNAME=Linux ui --install-service
assert_eq "systemctl --user daemon-reload|systemctl --user enable talos-ui.service|systemctl --user restart talos-ui.service" "$(printf '%s' "$LOG" | paste -sd'|' -)" "AC2 a re-install enables and restarts once"

# ── AC4: uninstall unloads and deletes the unit; with none it says so ────────
svc FAKE_UNAME=Darwin ui --uninstall-service
assert_eq_ctx 0 "$RC" "AC4 uninstall-service on macOS exits 0" "$OUT"
assert_contains "$LOG" "launchctl bootout $GUI" "AC4 it calls launchctl bootout"
assert_file_absent "$PLIST" "AC4 it deletes the plist"

# ── AC5: install.sh --global restarts an installed unit unless ui.stopped ────
inst() {
  : > "$SVC_LOG"
  env -u PIPELINE_CONFIG FAKE_UNAME=Linux CLAUDE_CONFIG_DIR="$HOME/.claude" \
    bash "$TALOS_ROOT/install.sh" --global --no-agent-skills --no-statusline </dev/null >/dev/null 2>&1
  LOG="$(cat "$SVC_LOG")"
}
inst
assert_contains "$LOG" "systemctl --user restart talos-ui.service" "AC5 install.sh --global restarts an installed unit"
touch "$TALOS_HOME/ui.stopped"
inst
assert_eq "" "$LOG" "AC5 install.sh --global skips the restart while ui.stopped exists"
rm -f "$TALOS_HOME/ui.stopped"

svc FAKE_UNAME=Linux ui --uninstall-service
assert_contains "$LOG" "systemctl --user disable --now talos-ui.service" "AC4 it calls systemctl --user disable --now"
assert_file_absent "$UNIT" "AC4 it deletes the user unit"
svc FAKE_UNAME=Linux ui --uninstall-service
assert_contains "$OUT" "ui: no service installed" "AC4 with no unit it prints ui: no service installed"

inst
assert_eq "" "$LOG" "AC5 install.sh --global with no unit calls no service manager"
assert_file_absent "$UNIT" "AC5 install.sh --global with no unit installs none"

# ── AC3: no service manager on PATH ──────────────────────────────────────────
for os in Linux Darwin; do
  svc PATH="$U:$NONE" FAKE_UNAME=$os ui --install-service
  assert_eq 1 "$RC" "AC3 with no service manager on $os install-service exits 1"
  assert_contains "$OUT" "ui: no service manager found (launchd or systemd --user)" "AC3 it says no service manager found on $os"
done
assert_file_absent "$UNIT" "AC3 it writes no unit"
assert_file_absent "$PLIST" "AC3 it writes no plist"

finish
