#!/usr/bin/env bash
# test-ui-remote.sh -- dashboard.remote: a second, read-only listener whose
# gate is a Cloudflare Access JWT, checked with the openssl CLI.
#   AC1 unset: one socket, the local pages as before.
#   AC2 no JWT, a bad signature, expired, wrong aud or iss, an unlisted email: 403.
#   AC3 a valid JWT: / and /map/<page>.html 200; the settings routes and writes 404.
#   AC4 a remote page holds no post form and no ?t= link.
#   AC5 a repo file's dashboard.remote is ignored with a note; a bad one stops the server.
#   AC6 no openssl on PATH: 503 and one `settings: remote: openssl not found` line.
# Offline: one RSA key made here, its JWKS served through certs_url (file://).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/repo"
GLOBAL="$GHOME/talos.pipeline.json"
mkdir -p "$GHOME/maps" "$REPO" || exit 1
git -c init.defaultBranch=main -C "$REPO" init -q || exit 1
git -C "$REPO" -c user.name=talos -c user.email=talos@example.com commit -q --allow-empty -m init || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$REPO/talos.pipeline.json"
printf '<html><body><form method="post" action="/profile"><button>x</button></form></body></html>\n' \
  > "$GHOME/maps/w.html"
export TALOS_HOME="$GHOME"
unset TALOS_PROFILE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN

openssl genrsa -out "$SANDBOX/k1.pem" 2048 2>/dev/null && openssl genrsa -out "$SANDBOX/k2.pem" 2048 2>/dev/null || exit 1
python3 -I - "$SANDBOX/k1.pem" "$SANDBOX/certs.json" <<'TALOS_jwksQ8vRt2LmZx4p' || exit 1
import base64, json, subprocess, sys
mod = subprocess.run(["openssl", "rsa", "-in", sys.argv[1], "-noout", "-modulus"], capture_output=True, text=True).stdout
n = bytes.fromhex(mod.strip().split("=", 1)[1])
key = {"kid": "k1", "kty": "RSA", "alg": "RS256", "e": "AQAB", "n": base64.urlsafe_b64encode(n).rstrip(b"=").decode()}
json.dump({"keys": [key]}, open(sys.argv[2], "w"))
TALOS_jwksQ8vRt2LmZx4p
# mint KEY CLAIMS-JSON -- a JWT under kid k1; "exp" in the claims is seconds from now.
mint() {
  python3 -I - "$1" "$2" <<'TALOS_mintW3kPz9Ns6Yd' || return 1
import base64, json, subprocess, sys, time
b64 = lambda raw: base64.urlsafe_b64encode(raw).rstrip(b"=").decode()
claims = {"aud": ["AUD1"], "iss": "https://acme.cloudflareaccess.com", "email": "owner@example.com", "exp": 600}
claims.update(json.loads(sys.argv[2]))
claims["exp"] = int(time.time()) + claims["exp"]
data = b64(json.dumps({"alg": "RS256", "kid": "k1"}).encode()) + "." + b64(json.dumps(claims).encode())
sig = subprocess.run(["openssl", "dgst", "-sha256", "-sign", sys.argv[1]], input=data.encode(), capture_output=True).stdout
print(data + "." + b64(sig))
TALOS_mintW3kPz9Ns6Yd
}
GOOD="$(mint "$SANDBOX/k1.pem" '{"email": "Owner@Example.COM"}')" || exit 1
free_port() { python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
remote_cfg() {  # PORT [EMAILS-JSON] -- a global file with dashboard.remote
  printf '{"dashboard": {"remote": {"port": %s, "team": "acme", "aud": "AUD1", "emails": %s, "certs_url": "file://%s"}}}\n' \
    "$1" "${2:-[\"owner@example.com\"]}" "$SANDBOX/certs.json" > "$GLOBAL"
  chmod 600 "$GLOBAL"
}

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT
started() { grep -q '^ui=' "$SANDBOX/ui.out" || ! kill -0 "$SRV_PID" 2>/dev/null; }
start_ui() {  # sets SRV_PID, PORT, TOKEN
  : > "$SANDBOX/ui.out"
  ( cd "$REPO" && exec bash "$TALOS" ui --no-open --repo "$REPO" ) > "$SANDBOX/ui.out" 2> "$SANDBOX/ui.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 30 started
  PORT="$(sed -n 's/^ui=http:\/\/127\.0\.0\.1:\([0-9]*\)\/.*/\1/p' "$SANDBOX/ui.out")"
  TOKEN="$(sed -n 's/^ui=.*?t=//p' "$SANDBOX/ui.out")"
}
stop_ui() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; rm -f "$GHOME/ui.json" "$GHOME/ui.bind.json"; }
listening() {
  if [ ! -d "/proc/$SRV_PID/net" ]; then
    lsof -nP -a -p "$SRV_PID" -iTCP -sTCP:LISTEN | grep -c LISTEN
    return
  fi
  # Minimal Linux images lack lsof. The TCP tables are namespace-wide;
  # count only listening sockets held by this server, not other test jobs.
  python3 -I - "$SRV_PID" <<'PY'
from pathlib import Path
import sys
proc = Path("/proc") / sys.argv[1]
sockets = {fd.stat().st_ino for fd in (proc / "fd").iterdir() if fd.is_socket()}
listeners = set()
for table in (proc / "net" / "tcp", proc / "net" / "tcp6"):
    if table.exists():
        for line in table.read_text().splitlines()[1:]:
            fields = line.split()
            if fields[3] == "0A":
                listeners.add(int(fields[9]))
print(len(sockets & listeners))
PY
}
code() { curl -s --max-time 60 --noproxy '*' -o "$SANDBOX/body" -w '%{http_code}' "$@"; }
remote() { code -H "Cf-Access-Jwt-Assertion: $1" "${@:3}" "http://127.0.0.1:$RPORT$2"; }

# ── AC1: no dashboard.remote, one socket ─────────────────────────────────────
printf '{}\n' > "$GLOBAL"; chmod 600 "$GLOBAL"
start_ui
assert_eq "1" "$(listening)" "AC1 without dashboard.remote the server listens on one socket"
assert_eq "303" "$(code "http://127.0.0.1:$PORT/?t=$TOKEN")" "AC1 the local token link still answers"
assert_eq "403" "$(code "http://127.0.0.1:$PORT/")" "AC1 and a local request with no token is still 403"
assert_not_contains "$(cat "$GHOME/ui.json")" "remote_port" "AC1 ui.json names no remote port"
stop_ui

# ── AC2 to AC4: the remote socket ────────────────────────────────────────────
RPORT="$(free_port)"
remote_cfg "$RPORT"
start_ui
assert_eq "2" "$(listening)" "AC3 with dashboard.remote the server listens on two sockets"
assert_contains "$(cat "$GHOME/ui.json")" "\"remote_port\": $RPORT" "AC3 ui.json records remote_port"
assert_eq "403" "$(code "http://127.0.0.1:$RPORT/")" "AC2 a remote request with no JWT is 403"
BAD="$(mint "$SANDBOX/k2.pem" '{}')"
assert_eq "403" "$(remote "$BAD" /)" "AC2 a JWT signed by another key is 403"
while IFS='|' read -r _claims _label; do
  assert_eq "403" "$(remote "$(mint "$SANDBOX/k1.pem" "$_claims")" /)" "AC2 $_label is 403"
done <<'TALOS_bad5Hc2Jq7Vw9Mn'
{"exp": -3600}|an expired JWT
{"aud": ["OTHER"]}|a wrong aud
{"iss": "https://evil.cloudflareaccess.com"}|a wrong iss
{"email": "someone@example.com"}|an email not in remote.emails
TALOS_bad5Hc2Jq7Vw9Mn
assert_eq "200" "$(remote "$GOOD" /)" "AC3 GET / with a valid JWT is 200"
FLEET="$(cat "$SANDBOX/body")"
assert_eq "200" "$(remote "$GOOD" /map/w.html)" "AC3 GET /map/<page>.html with a valid JWT is 200"
MAP="$(cat "$SANDBOX/body")"
for _path in /folders /project/acme%2Fwidget /global /json /picker /agent/developer /shutdown; do
  assert_eq "404" "$(remote "$GOOD" "$_path")" "AC3 GET $_path on the remote socket is 404"
done
for _path in /save /profile /add /choose-folder /shutdown; do
  assert_eq "404" "$(remote "$GOOD" "$_path" --data-binary '{}')" "AC3 POST $_path on the remote socket is 404"
done
for _page in "$FLEET" "$MAP"; do
  assert_contains "$_page" "<html" "AC4 a remote page is served"
  assert_not_contains "$(printf '%s' "$_page" | tr 'A-Z' 'a-z')" 'method="post"' "AC4 a remote page holds no post form"
  assert_not_contains "$_page" '?t=' "AC4 a remote page holds no ?t= link"
done
stop_ui

# ── AC5: scope and validation ────────────────────────────────────────────────
printf '{}\n' > "$GLOBAL"; chmod 600 "$GLOBAL"
printf '{"dashboard": {"remote": {"port": %s, "team": "acme", "aud": "A", "emails": ["a@b.c"]}}}\n' "$RPORT" \
  > "$REPO/talos.pipeline.json"
start_ui
assert_contains "$(cat "$SANDBOX/ui.err")" "dashboard.remote" "AC5 a repo file's dashboard.remote is noted"
assert_eq "1" "$(listening)" "AC5 and ignored: one socket"
stop_ui
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$REPO/talos.pipeline.json"
P="$(free_port)"
printf '{"dashboard": {"port": %s, "remote": {"port": %s, "team": "acme", "aud": "A", "emails": ["a@b.c"]}}}\n' "$P" "$P" > "$GLOBAL"
start_ui
assert_contains "$(cat "$SANDBOX/ui.err")" "settings: dashboard.remote" "AC5 a remote port equal to dashboard.port stops the server"
assert_eq "" "$PORT" "AC5 and nothing is served"
remote_cfg "$RPORT" '[]'
start_ui
assert_contains "$(cat "$SANDBOX/ui.err")" "settings: dashboard.remote" "AC5 an empty emails list stops the server"
assert_eq "" "$PORT" "AC5 and nothing is served for it"

# ── AC6: no openssl on PATH ──────────────────────────────────────────────────
NOSSL="$SANDBOX/no-openssl"
mkdir -p "$NOSSL"
IFS=: read -r -a _dirs <<<"$PATH"
for _d in "${_dirs[@]}"; do
  for _f in "$_d"/*; do
    [ -x "$_f" ] && [ "${_f##*/}" != openssl ] && [ ! -e "$NOSSL/${_f##*/}" ] && ln -s "$_f" "$NOSSL/${_f##*/}"
  done
done
remote_cfg "$RPORT"
PATH="$NOSSL" start_ui
assert_eq "503" "$(remote "$GOOD" /)" "AC6 with no openssl on PATH a remote request is 503"
assert_eq "1" "$(grep -c '^settings: remote: openssl not found$' "$SANDBOX/ui.err")" "AC6 stderr holds one openssl not found line"
stop_ui

finish
