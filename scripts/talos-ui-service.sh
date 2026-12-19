#!/usr/bin/env bash
# talos-ui-service.sh -- the opt-in OS unit that starts the dashboard at login
# (#1586). Talos keeps nothing running itself: this hands the dashboard to the
# operating system's own service manager, and only when the user asks for it.
# Nothing here runs from install or setup except `restart`, which only restarts
# a unit the user installed.
#
# Usage (talos.sh ui passes its arguments through):
#   talos-ui-service.sh --install-service     write the unit, load and start it
#   talos-ui-service.sh --uninstall-service   stop and unload it, delete the file
#   talos-ui-service.sh restart               install.sh --global: restart an
#                                             installed unit, unless ui.stopped
#
# The unit, by `uname -s`:
#   Darwin  ~/Library/LaunchAgents/dev.talos.ui.plist (launchctl, gui/<uid>)
#   else    ~/.config/systemd/user/talos-ui.service   (systemctl --user)
# Both run `<TALOS_HOME>/scripts/talos.sh ui --no-open --service` with PATH and
# TALOS_HOME set, stdout and stderr appended to <TALOS_HOME>/logs/ui.log (it
# holds the token URL: the directory is 700, the file 600, the job's umask 077), and
# restart it after a crash only: --service exits 0 while <TALOS_HOME>/ui.stopped
# exists (#1585), so a stop by the user sticks across logins.
#
# Exit: 0 done (also `ui: no service installed`); 1 no service manager, a write
# or a manager call failed; 2 usage.
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)" || exit 1
LABEL="dev.talos.ui"
SD_NAME="talos-ui.service"

_home="${TALOS_HOME:-$HOME/.talos}"
case "$_home" in /*) ;; *) _home="$PWD/$_home" ;; esac
case "$_home$HOME$PATH" in *$'\n'*) echo "ui: a path holds a newline; no unit written" >&2; exit 1 ;; esac
# The installed copy, which install.sh --global keeps current; a checkout that
# was never installed globally names itself.
_cmd="$_home/scripts/talos.sh"
[ -f "$_cmd" ] || _cmd="$SCRIPT_DIR/talos.sh"
_log="$_home/logs/ui.log"

if [ "$(uname -s 2>/dev/null)" = Darwin ]; then
  _mgr=launchctl
  _unit="$HOME/Library/LaunchAgents/$LABEL.plist"
else
  _mgr=systemctl
  _unit="$HOME/.config/systemd/user/$SD_NAME"
fi
_gui="gui/$(id -u)"
_has_mgr() { command -v "$_mgr" >/dev/null 2>&1; }

# _xml TEXT: TEXT escaped for a plist <string>.
_xml() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }
# _sdq TEXT [exec]: TEXT as one double-quoted systemd word, no specifier in it;
# with exec (an ExecStart word) no $VAR either.
_sdq() {
  local _s
  _s="$(printf '%s' "$1" | sed -e 's/[\\"]/\\&/g' -e 's/%/%%/g')"
  [ "${2:-}" = exec ] && _s="$(printf '%s' "$_s" | sed -e 's/\$/$$/g')"
  printf '"%s"' "$_s"
}
_sdpath() { printf '%s' "$1" | sed -e 's/%/%%/g'; }

_plist() {
  cat <<TALOS_plistQ7vM2xK9pLr4
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$(_xml "$_cmd")</string>
    <string>ui</string>
    <string>--no-open</string>
    <string>--service</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>$(_xml "$PATH")</string>
    <key>TALOS_HOME</key>
    <string>$(_xml "$_home")</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>Umask</key>
  <integer>63</integer>
  <key>StandardOutPath</key>
  <string>$(_xml "$_log")</string>
  <key>StandardErrorPath</key>
  <string>$(_xml "$_log")</string>
</dict>
</plist>
TALOS_plistQ7vM2xK9pLr4
}

_sdunit() {
  cat <<TALOS_sdunitW3nB8cJ5tHy6
[Unit]
Description=Talos dashboard (talos.sh ui)

[Service]
Type=simple
Environment=$(_sdq "PATH=$PATH")
Environment=$(_sdq "TALOS_HOME=$_home")
ExecStart=$(_sdq "$_cmd" exec) ui --no-open --service
Restart=on-failure
UMask=0077
StandardOutput=append:$(_sdpath "$_log")
StandardError=append:$(_sdpath "$_log")

[Install]
WantedBy=default.target
TALOS_sdunitW3nB8cJ5tHy6
}

# _run CMD...: a manager call; on failure says which and exits 1.
_run() { "$@" || { echo "ui: $* failed" >&2; exit 1; }; }

_install() {
  _has_mgr || { echo "ui: no service manager found (launchd or systemd --user)" >&2; exit 1; }
  local _had=0 _tmp
  [ -f "$_unit" ] && _had=1
  mkdir -p "$(dirname "$_unit")" || { echo "ui: cannot create $(dirname "$_unit")" >&2; exit 1; }
  # ui.log gets the token URL (--service prints it): owner-only, like ui.json.
  # The chmods also cover a log or directory left by an earlier install.
  (umask 077 && mkdir -p "$_home/logs" && : >> "$_log") \
    && { [ ! -O "$_home/logs" ] || chmod 700 "$_home/logs"; } && chmod 600 "$_log" \
    || { echo "ui: cannot create a private $_log" >&2; exit 1; }
  _tmp="$_unit.tmp.$$"
  if [ "$_mgr" = launchctl ]; then _plist; else _sdunit; fi > "$_tmp" \
    && mv -f "$_tmp" "$_unit" || { rm -f "$_tmp"; echo "ui: cannot write $_unit" >&2; exit 1; }
  if [ "$_mgr" = launchctl ]; then
    # A re-run replaces the loaded job: bootstrap refuses one already loaded.
    launchctl bootout "$_gui/$LABEL" >/dev/null 2>&1 || true
    _run launchctl bootstrap "$_gui" "$_unit"
  else
    _run systemctl --user daemon-reload
    if [ "$_had" = 1 ]; then
      # Replacing a unit: one start of the new one, running or stopped before.
      _run systemctl --user enable "$SD_NAME"
      _run systemctl --user restart "$SD_NAME"
    else
      _run systemctl --user enable --now "$SD_NAME"
    fi
  fi
  echo "ui: service installed ($_unit)"
  [ -e "$_home/ui.stopped" ] && echo "ui: the dashboard stays off while $_home/ui.stopped exists; run talos.sh ui to start it"
  exit 0
}

_uninstall() {
  [ -f "$_unit" ] || { echo "ui: no service installed"; exit 0; }
  if _has_mgr; then
    if [ "$_mgr" = launchctl ]; then
      launchctl bootout "$_gui/$LABEL" >/dev/null 2>&1 || true
    else
      systemctl --user disable --now "$SD_NAME" >/dev/null 2>&1 || true
    fi
  fi
  rm -f "$_unit" || { echo "ui: cannot delete $_unit" >&2; exit 1; }
  [ "$_mgr" = systemctl ] && _has_mgr && { systemctl --user daemon-reload >/dev/null 2>&1 || true; }
  echo "ui: service removed ($_unit)"
  exit 0
}

# _restart: install.sh --global, after copying the scripts. Never installs a
# unit, never fails the install.
_restart() {
  [ -f "$_unit" ] && _has_mgr || exit 0
  if [ -e "$_home/ui.stopped" ]; then
    echo "Dashboard service: not restarted while $_home/ui.stopped exists"
    exit 0
  fi
  if [ "$_mgr" = launchctl ]; then
    launchctl kickstart -k "$_gui/$LABEL" >/dev/null 2>&1
  else
    systemctl --user restart "$SD_NAME" >/dev/null 2>&1
  fi && echo "Dashboard service: restarted ($_unit)" \
    || echo "Dashboard service: restart failed ($_unit)"
  exit 0
}

case "${1:-} ${2:-}" in
  "--install-service ") _install ;;
  "--uninstall-service ") _uninstall ;;
  "restart ") _restart ;;
  *) echo "usage: talos.sh ui --install-service | ui --uninstall-service (no other argument)" >&2; exit 2 ;;
esac
