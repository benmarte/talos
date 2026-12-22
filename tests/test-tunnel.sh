#!/usr/bin/env bash
# talos.sh tunnel setup|verify|remove and talos.sh doctor: the Cloudflare Tunnel
# to dashboard.remote. Offline: cloudflared and curl are stubs first on PATH that
# only log and answer from env, HOME and TALOS_HOME are the sandbox's.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
STUB="$SANDBOX/stub"; NONE="$SANDBOX/no-cloudflared"
export TALOS_HOME="$SANDBOX/th" CF_LOG="$SANDBOX/cf.log" CF_LIST="$SANDBOX/cf-list.json"
UF="$TALOS_HOME/talos.pipeline.json"; CFD="$HOME/.cloudflared"; CFG="$CFD/config.yml"
mkdir -p "$STUB" "$NONE" "$TALOS_HOME" "$CFD" || exit 1
cat > "$STUB/cloudflared" <<'TALOS_cfStubR7kQ2mWx9v'
#!/bin/sh
echo "cloudflared $*" >> "$CF_LOG"
case "$1 $2" in
  "tunnel login") : > "$HOME/.cloudflared/cert.pem" ;;
  "tunnel list") cat "$CF_LIST" 2>/dev/null || echo '[]' ;;
  "tunnel delete") exit "${FAKE_DELETE:-0}" ;;
  "tunnel info") d='{"conns": [{"id": "c1"}]}'; printf '%s' "${FAKE_INFO-$d}"; exit "${FAKE_INFO_RC:-0}" ;;
  "tunnel create") printf '[{"id": "0f1e2d3c-aaaa-bbbb-cccc-111122223333", "name": "%s"}]\n' "$3" > "$CF_LIST" ;;
esac
TALOS_cfStubR7kQ2mWx9v
cat > "$STUB/curl" <<'TALOS_curlStubP4nZ8sLe3h'
#!/bin/sh
m=GET; u=""
for a; do case "$a" in POST) m=POST ;; http*) u="$a" ;; esac; done
case "$m $u" in
  "GET https://"*) printf '%s' "$FAKE_PUBLIC" ;;
  "GET http://127.0.0.1:7411/") printf '%s ' "$FAKE_JWT" ;;
  "POST http://127.0.0.1:7411/save") printf '%s ' "$FAKE_WRITE" ;;
  "GET http://127.0.0.1:7410/") printf '200 ' ;;
  "GET http://127.0.0.1:${REAL_PORT:-none}/") exec "$REAL_CURL" "$@" ;;
  *) printf '000 ' ;;
esac
TALOS_curlStubP4nZ8sLe3h
cat > "$STUB/uname" <<'TALOS_unameStubB6tY1cVn4q'
#!/bin/sh
[ -n "${FAKE_UNAME:-}" ] && { echo "$FAKE_UNAME"; exit 0; }
exec /usr/bin/uname "$@"
TALOS_unameStubB6tY1cVn4q
chmod +x "$STUB/cloudflared" "$STUB/curl" "$STUB/uname" || exit 1
IFS=: read -ra _dirs <<< "$PATH"
for d in "${_dirs[@]}"; do ln -s "$d"/* "$NONE"/ 2>/dev/null; done
rm -f "$NONE/cloudflared"; ln -sf "$STUB/curl" "$NONE/curl"
REAL_CURL="$(command -v curl)"
export REAL_CURL
export PATH="$STUB:$PATH" FAKE_JWT=403 FAKE_WRITE=404 FAKE_PUBLIC="302 https://acme.cloudflareaccess.com/cdn-cgi/access/login/dash.example.com"

# tun [VAR=value...] <talos.sh args...>: OUT and RC.
tun() {
  local e=()
  while [[ "${1:-}" == *=* ]]; do e+=("$1"); shift; done
  OUT="$(cd "$SANDBOX" && env ${e[@]+"${e[@]}"} bash "$TALOS" "$@" 2>&1 </dev/null)"; RC=$?
}
SETUP=(tunnel setup dash.example.com --team acme --email owner@example.com)
remote_of() { python3 -I -c 'import json, sys; d = json.load(open(sys.argv[1])).get("dashboard", {}); print(json.dumps([d.get("port"), d.get("remote")]))' "$UF" 2>&1; }

# ── AC2: no cloudflared exits 1 with an install line; no --aud exits 2 ───────
tun PATH="$NONE" "${SETUP[@]}" --aud AUD1
assert_eq_ctx 1 "$RC" "AC2 setup with no cloudflared on PATH exits 1" "$OUT"
assert_contains "$OUT" "brew install cloudflared" "AC2 it prints the Homebrew install line"
tun "${SETUP[@]}"
assert_eq_ctx 2 "$RC" "AC2 setup without --aud exits 2" "$OUT"
assert_eq "absent absent" "$( [ -e "$CFG" ] && echo there || echo absent) $( [ -e "$UF" ] && echo there || echo absent)" "AC2 without --aud it writes neither config.yml nor the user file"

# ── AC1: setup writes config.yml with a backup and dashboard.remote ──────────
printf 'old: true\n' > "$CFG"
tun "${SETUP[@]}" --aud AUD1
assert_eq_ctx 0 "$RC" "AC1 setup with a fake cloudflared exits 0" "$OUT"
C="$(cat "$CFG" 2>/dev/null)"
for want in "hostname: dash.example.com" "service: http://127.0.0.1:7411" "required: true" "teamName: acme" "- AUD1" \
            "credentials-file: $CFD/0f1e2d3c-aaaa-bbbb-cccc-111122223333.json"; do
  assert_contains "$C" "$want" "AC1 config.yml holds $want"
done
assert_eq "  - service: http_status:404" "$(tail -n 1 "$CFG")" "AC1 config.yml ends with the 404 catch-all rule"
assert_eq "old: true" "$(cat "$CFD"/config.yml.bak-* 2>/dev/null)" "AC1 the earlier config.yml is kept as config.yml.bak-<stamp>"
assert_eq '[7410, {"port": 7411, "team": "acme", "aud": "AUD1", "emails": ["owner@example.com"]}]' "$(remote_of)" \
  "AC1 the user file gets dashboard.remote and dashboard.port"
assert_contains "$(cat "$CF_LOG" 2>/dev/null)" "cloudflared tunnel route dns talos-dash dash.example.com" "AC1 it creates the tunnel talos-dash and routes the hostname"
assert_contains "$OUT" "cloudflared service install" "AC1 it ends with the service install command to run"

# ── AC3 / AC4: verify ────────────────────────────────────────────────────────
# the record of a running dashboard, for the page check (#1705)
( umask 077 && printf '{"pid": %d, "port": 7410, "token": "0123456789abcdef0123456789abcdef"}\n' "$$" > "$TALOS_HOME/ui.json" ) || exit 1
tun FAKE_PUBLIC="200 " tunnel verify
assert_eq_ctx 1 "$RC" "AC3 verify exits 1 when the public URL answers 200" "$OUT"
assert_contains "$OUT" "verify public FAIL public-without-login" "AC3 it prints verify public FAIL public-without-login"
tun tunnel verify
assert_eq_ctx 0 "$RC" "AC4 verify exits 0 when every check holds" "$OUT"
REST="verify public ok|verify remote-jwt ok|verify remote-write ok|verify page ok|verify ingress ok"
verify_lines() { printf '%s\n' "$OUT" | grep '^verify ' | paste -sd'|' -; }
assert_eq "$REST|verify connected ok" "$(verify_lines)" "AC3 verify prints ok for all six checks, connected last"
assert_contains "$(cat "$CF_LOG")" "cloudflared tunnel info --output json 0f1e2d3c-aaaa-bbbb-cccc-111122223333" \
  "AC3 it asks about the tunnel config.yml names"
tun FAKE_WRITE=403 tunnel verify
assert_contains "$OUT" "verify remote-write ok" "AC4 a 403 to the remote POST is ok too (the JWT gate answers first)"
tun FAKE_WRITE=200 tunnel verify
assert_contains "$OUT" "verify remote-write FAIL" "AC4 a 2xx to the remote POST fails"

# ── connected: the tunnel has a connection at Cloudflare's edge (#1698) ──────
for info in '{"conns": []}' '{"conns": null}' '{}'; do
  tun FAKE_INFO="$info" tunnel verify
  assert_eq_ctx "1 $REST|verify connected FAIL not-connected" "$RC $(verify_lines)" "AC3 $info is not-connected, the other five ok" "$OUT"
done
for bad in FAKE_INFO_RC=1 "FAKE_INFO=no active connection" FAKE_INFO=; do
  tun "$bad" tunnel verify
  assert_eq_ctx "1 $REST|verify connected FAIL unreadable" "$RC $(verify_lines)" "AC4 tunnel info with $bad is unreadable" "$OUT"
done
cp "$CFG" "$SANDBOX/cfg.keep"; grep -v '^tunnel:' "$SANDBOX/cfg.keep" > "$CFG"
tun tunnel verify
assert_contains "$OUT" "verify connected FAIL no-tunnel" "AC3 a config.yml with no tunnel is no-tunnel"
cp "$SANDBOX/cfg.keep" "$CFG"
tun FAKE_INFO='{"conns": []}' doctor
assert_eq_ctx "1 doctor: FAIL" "$RC $(printf '%s\n' "$OUT" | tail -n 1)" "AC5 doctor fails on a tunnel with no connection" "$OUT"
assert_contains "$OUT" "verify connected FAIL not-connected" "AC5 doctor prints the not-connected line"

# ── page: against real listeners (#1705 AC5) ─────────────────────────────────
PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || { kill $PIDS; wait $PIDS; } 2>/dev/null; }; _sandbox_cleanup' EXIT
port_of() { python3 -I -c 'import json, sys; print(json.load(open(sys.argv[1]))["port"])' "$1"; }
cp -p "$TALOS_HOME/ui.json" "$SANDBOX/ui.fake"

# A dashboard that serves: a real one, and its own record.
TALOS_HOME="$SANDBOX/th-live" TALOS_SETTINGS_NO_OPEN=1 bash "$TALOS" ui --no-open --port 0 > "$SANDBOX/ui.out" 2>&1 </dev/null &
PIDS=$!
wait_until 30 test -s "$SANDBOX/th-live/ui.json"
cp -p "$SANDBOX/th-live/ui.json" "$TALOS_HOME/ui.json"
tun REAL_PORT="$(port_of "$TALOS_HOME/ui.json")" tunnel verify
assert_contains "$OUT" "verify page ok" "AC5 (#1705) verify passes its page line when the dashboard serves a page"

# One that accepts a connection and never answers.
python3 -I -c 'import socket, sys
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(8)
with open(sys.argv[1], "w") as f:
    f.write("%d\n" % s.getsockname()[1])
held = []
while True:
    held.append(s.accept())' "$SANDBOX/hung.port" &
HUNG=$!
PIDS="$PIDS $HUNG"
wait_until 10 test -s "$SANDBOX/hung.port"
( umask 077 && printf '{"pid": %d, "port": %d, "token": "0123456789abcdef0123456789abcdef"}\n' \
    "$HUNG" "$(cat "$SANDBOX/hung.port")" > "$TALOS_HOME/ui.json" ) || exit 1
tun FAKE_UNAME=Linux REAL_PORT="$(cat "$SANDBOX/hung.port")" tunnel verify
assert_eq_ctx 1 "$RC" "AC5 (#1705) verify exits 1 when the dashboard accepts and sends no page" "$OUT"
assert_contains "$OUT" "verify page FAIL no-answer: restart the dashboard service (systemctl --user restart talos-ui.service)" \
  "AC5 (#1705) its page line gives the restart command"
cp -p "$SANDBOX/ui.fake" "$TALOS_HOME/ui.json"

# ── AC6: doctor reports the verify lines only when dashboard.remote is set ───
tun doctor
assert_contains "$OUT" "verify ingress ok" "AC6 doctor includes the verify lines when dashboard.remote is set"

# ── AC5: remove drops the rule and dashboard.remote and deletes the tunnel ───
tun FAKE_DELETE=1 tunnel remove
assert_eq_ctx 1 "$RC" "AC5 remove exits 1 when the tunnel delete fails" "$OUT"
: > "$CF_LOG"
tun tunnel remove
assert_eq_ctx 0 "$RC" "AC5 remove exits 0" "$OUT"
assert_eq "[7410, null]" "$(remote_of)" "AC5 remove drops dashboard.remote from the user file"
assert_not_contains "$(cat "$CFG" 2>/dev/null)" "dash.example.com" "AC5 remove drops the hostname rule from config.yml"
assert_eq "3" "$(ls "$CFD"/config.yml.bak-* 2>/dev/null | wc -l | tr -d ' ')" "AC5 remove keeps a backup of config.yml"
assert_contains "$(cat "$CF_LOG" 2>/dev/null)" "cloudflared tunnel delete talos-dash" "AC5 remove calls cloudflared tunnel delete"
tun doctor
assert_not_contains "$OUT" "verify " "AC6 doctor prints no verify line when dashboard.remote is unset"
tun "${SETUP[@]}" --aud AUD1
rm -f "$CF_LIST"
tun FAKE_DELETE=1 tunnel remove
assert_eq_ctx 0 "$RC" "AC5 remove exits 0 when the tunnel is already deleted" "$OUT"

# ── the service commands setup ends with, per OS (#1698) ────────────────────
service_lines() { printf '%s\n' "$OUT" | grep -E 'sudo cloudflared|cloudflared service|plutil|launchctl'; }
PLIST="~/Library/LaunchAgents/com.cloudflare.cloudflared.plist"
ARGS="[\"$STUB/cloudflared\", \"tunnel\", \"--no-autoupdate\", \"run\"]"
tun FAKE_UNAME=Darwin "${SETUP[@]}" --aud AUD1
assert_eq_ctx "  cloudflared service install
  plutil -replace ProgramArguments -json '$ARGS' $PLIST
  launchctl bootout gui/$(id -u)/com.cloudflare.cloudflared
  launchctl bootstrap gui/$(id -u) $PLIST" "$(service_lines)" "AC1 on macOS setup prints the four commands in order, no sudo line" "$OUT"
tun FAKE_UNAME=Linux "${SETUP[@]}" --aud AUD1
assert_eq_ctx "  sudo cloudflared service install" "$(service_lines)" "AC2 elsewhere setup prints only the sudo install line" "$OUT"

finish
