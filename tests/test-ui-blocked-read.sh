#!/usr/bin/env bash
# A file that never answers must not hang the dashboard (#1705). A named pipe
# with no writer stands in for any open() that never returns (a pending macOS
# privacy prompt, a network volume that went away).
#   AC1 with a pipe as one project's config, `/` answers 200 within 10 s, lists
#       the other project and names the one that did not answer
#   AC2 20 more requests add no blocked threads, and a page that does not need
#       the path answers
#   AC3 with a normal file in the pipe's place, the next request shows the project
#   AC5 `tunnel verify` fails with the restart line when the dashboard accepts a
#       connection and sends no page, and passes when it serves one
#
# Sandboxed: TALOS_HOME and the fixture repos live inside $SANDBOX; cloudflared
# is a stub, and the curl stub lets only the local page request through.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
REPO2="$SANDBOX/fixture2"
mkdir -p "$GHOME" "$REPO" "$REPO2" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
git -C "$REPO2" init -q || exit 1
git -C "$REPO2" remote add origin git@github.com:acme/gadget.git || exit 1
printf '{}\n' > "$REPO/talos.pipeline.json" || exit 1

export TALOS_HOME="$GHOME" TALOS_SETTINGS_NO_OPEN=1
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

( cd "$REPO2" && bash "$TALOS" map ) > "$SANDBOX/map2.out" 2> "$SANDBOX/map2.err" || exit 1
( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map1.out" 2> "$SANDBOX/map1.err" || exit 1

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

SRV_OUT="$SANDBOX/ui.out"
: > "$SRV_OUT"
( cd "$REPO" && exec bash "$TALOS" ui --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/ui.err" &
SRV_PID=$!
PIDS="$SRV_PID"
started() { grep -q '^ui=' "$SRV_OUT" || ! kill -0 "$SRV_PID" 2>/dev/null; }
wait_until 20 started
URL="$(sed -n 's/^ui=//p' "$SRV_OUT" | head -1)"
_hostpart="${URL#*://}"
BASE="http://${_hostpart%%/*}"
TOKEN="${URL##*\?t=}"
# get <path> <file>: the status of a page fetched with the session cookie, 000
# when none came within 10 s.
get() { curl -s --max-time 10 --noproxy '*' -o "$2" -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE$1"; }
# threads: how many threads the server process holds.
threads() {
  if [ -d "/proc/$SRV_PID/task" ]; then
    ls "/proc/$SRV_PID/task" | wc -l | tr -d ' '
  else
    ps -M "$SRV_PID" | tail -n +2 | wc -l | tr -d ' '
  fi
}
SILENT="its files did not answer"
PAGE="$SANDBOX/page.html"

assert_eq "200" "$(get / "$PAGE")" "setup: the start page answers before anything is blocked"
assert_not_contains "$(cat "$PAGE")" "$SILENT" "setup: no project is named as unanswered"

rm "$REPO/talos.pipeline.json" && mkfifo "$REPO/talos.pipeline.json" || exit 1

: > "$PAGE"
assert_eq "200" "$(get / "$PAGE")" "AC1 the start page answers 200 within 10 s with a pipe as one config file"
assert_contains "$(cat "$PAGE")" 'href="/project/acme/gadget"' "AC1 it lists the other project"
assert_contains "$(cat "$PAGE")" "acme/widget: $SILENT" "AC1 it names the project that did not answer"

codes=""
n=0
while [ "$n" -lt 20 ]; do
  codes="$codes $(get / /dev/null)"
  n=$((n + 1))
  case "$codes" in *000*) break ;; esac
done
assert_eq "$(printf ' 200%.0s' 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20)" "$codes" \
  "AC2 20 requests against the blocked path all answer 200"
settled() { [ "$(threads)" -le 4 ]; }
if wait_until 5 settled; then
  pass "AC2 the server holds no more than 4 threads afterwards"
else
  fail "AC2 the server holds no more than 4 threads afterwards" "threads: $(threads)"
fi
assert_eq "200" "$(get /project/acme/gadget "$PAGE")" "AC2 a page that does not need the path answers"
assert_contains "$(cat "$PAGE")" "<h2" "AC2 and it is the settings page"

rm "$REPO/talos.pipeline.json" && printf '{}\n' > "$REPO/talos.pipeline.json" || exit 1
: > "$PAGE"
assert_eq "200" "$(get / "$PAGE")" "AC3 the start page answers once the file is a normal one"
assert_contains "$(cat "$PAGE")" 'href="/project/acme/widget"' "AC3 the next request shows the project, with no restart"
assert_not_contains "$(cat "$PAGE")" "$SILENT" "AC3 and no longer names it as unanswered"

# The events log is opened without asking what it is: this one hung the page.
mkdir -p "$REPO/.git/talos" && rm -f "$REPO/.git/talos/events.jsonl" && mkfifo "$REPO/.git/talos/events.jsonl" || exit 1
: > "$PAGE"
assert_eq "200" "$(get / "$PAGE")" "AC1 the start page answers 200 within 10 s with a pipe as the events log"
assert_contains "$(cat "$PAGE")" "acme/widget: $SILENT" "AC1 and names that project"
for route in /project/acme/widget "/map/$(basename "$(sed -n 's/^map=//p' "$SANDBOX/map1.out")")"; do
  : > "$PAGE"
  assert_eq "200" "$(get "$route" "$PAGE")" "AC1 $route of that project is still served"
  assert_contains "$(cat "$PAGE")" "acme/widget: $SILENT" "AC1 $route names it"
done
rm "$REPO/.git/talos/events.jsonl" || exit 1

# Talos's own project list: no page can be built, and the answer says which file.
INDEX="$GHOME/maps/index.json"
mv "$INDEX" "$INDEX.kept" && mkfifo "$INDEX" || exit 1
: > "$PAGE"
assert_eq "200" "$(get / "$PAGE")" "AC1 the start page answers 200 with a pipe as the project list"
assert_contains "$(cat "$PAGE")" "index.json</code> did not answer" "AC1 and names the file"
rm "$INDEX" && mv "$INDEX.kept" "$INDEX" || exit 1

# ── AC5: tunnel verify asks the dashboard for a page ─────────────────────────
STUB="$SANDBOX/stub"; TH2="$SANDBOX/th2"; CFD="$HOME/.cloudflared"
mkdir -p "$STUB" "$TH2" "$CFD" || exit 1
cat > "$STUB/cloudflared" <<'TALOS_cfStubQw8nR2mXk4v'
#!/bin/sh
case "$1 $2" in
  "tunnel login") : > "$HOME/.cloudflared/cert.pem" ;;
  "tunnel list") cat "$HOME/cf-list.json" 2>/dev/null || echo '[]' ;;
  "tunnel info") printf '{"conns": [{"id": "c1"}]}' ;;
  "tunnel create") printf '[{"id": "0f1e2d3c-aaaa-bbbb-cccc-111122223333", "name": "%s"}]\n' "$3" > "$HOME/cf-list.json" ;;
esac
TALOS_cfStubQw8nR2mXk4v
cat > "$STUB/curl" <<'TALOS_curlStubJ6tB9sLp3x'
#!/bin/sh
m=GET; u=""
for a; do case "$a" in POST) m=POST ;; http*) u="$a" ;; esac; done
case "$m $u" in
  "GET https://"*) printf '302 https://acme.cloudflareaccess.com/login' ;;
  "GET http://127.0.0.1:7411/") printf '403 ' ;;
  "POST http://127.0.0.1:7411/save") printf '404 ' ;;
  *) exec "$REAL_CURL" "$@" ;;
esac
TALOS_curlStubJ6tB9sLp3x
chmod +x "$STUB/cloudflared" "$STUB/curl" || exit 1
REAL_CURL="$(command -v curl)"
export REAL_CURL
tun() {
  OUT="$(cd "$SANDBOX" && TALOS_HOME="$TH2" PATH="$STUB:$PATH" bash "$TALOS" tunnel "$@" 2>&1 </dev/null)"; RC=$?
}
tun setup dash.example.com --team acme --email owner@example.com --aud AUD1
assert_eq_ctx 0 "$RC" "setup: tunnel setup with the stubs" "$OUT"

# A dashboard that serves: the running one's own record.
cp -p "$GHOME/ui.json" "$TH2/ui.json" || exit 1
tun verify
assert_contains "$OUT" "verify page ok" "AC5 verify passes the page check when the dashboard serves a page"
assert_eq_ctx 0 "$RC" "AC5 and exits 0" "$OUT"

# A dashboard that accepts and never answers.
PORT_FILE="$SANDBOX/hung.port"
python3 -I -c '
import socket, sys
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(8)
with open(sys.argv[1], "w") as f:
    f.write("%d\n" % s.getsockname()[1])
held = []
while True:
    held.append(s.accept())
' "$PORT_FILE" &
HUNG_PID=$!
PIDS="$PIDS $HUNG_PID"
wait_until 10 test -s "$PORT_FILE"
( umask 077 && printf '{"pid": %d, "port": %d, "token": "%s"}\n' "$HUNG_PID" "$(cat "$PORT_FILE")" \
    0123456789abcdef0123456789abcdef > "$TH2/ui.json" ) || exit 1
chmod 600 "$TH2/ui.json" || exit 1
tun verify
assert_eq_ctx 1 "$RC" "AC5 verify exits 1 when the dashboard accepts and sends no page" "$OUT"
assert_contains "$OUT" "verify page FAIL no-answer: restart the dashboard service" "AC5 it says to restart the service"

finish
