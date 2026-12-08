#!/usr/bin/env bash
# test-settings-endpoint-userinfo.sh -- a profile card's Endpoint fact on the
# settings pages shows only the host and optional port of the profile's URL,
# never a user:password@ part (#1251).
#   AC1  http://user:key@host.example:8080/v1 shows host.example:8080, and the
#        page holds neither user:key nor key@
#        an apostrophe in the password, http://apuser:zqxpart'wvkpart@host:8080/v1,
#        shows host:8080, and the page holds neither the user name nor any
#        part of the password; a query or fragment ends the host, so
#        http://host:8080?x=a@qtail and https://host:8080?api_key=QSECRET both
#        show host:8080, and so does http://host:8080?email=a@b.com; a password
#        holding }, ", a space or \ cuts the URL inside the user info, so the
#        fact fails closed to - and the page holds no part of the user info,
#        both when the cut port part does not parse and, with a numeric
#        password prefix or a user name holding a space, only via the "@"
#        check on the parsed netloc
#   AC2  http://127.0.0.1:9000/v1 shows 127.0.0.1:9000, as before, and so does
#        a URL inside a runner_args --settings JSON string
# AC3 is prose.
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read or written. Every request goes to 127.0.0.1 only; no
# provider is called.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
mkdir -p "$GHOME" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
REPO="$(cd "$REPO" && pwd -P)"

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

cat > "$GHOME/talos.pipeline.json" <<'JSON'
{"agents": {"profile": "plain", "profiles": {
  "secret": {"runner": "claude", "base_url": "http://user:key@host.example:8080/v1"},
  "apos": {"runner": "claude", "base_url": "http://apuser:zqxpart'wvkpart@host:8080/v1"},
  "query": {"runner": "claude", "base_url": "http://host:8080?x=a@qtail"},
  "apikey": {"runner": "claude", "base_url": "https://host:8080?api_key=QSECRET"},
  "email": {"runner": "claude", "base_url": "http://host:8080?email=a@b.com"},
  "brace": {"runner": "claude", "base_url": "http://bruser:brpart}brtail@host:8080/v1"},
  "dquote": {"runner": "claude", "base_url": "http://dquser:dqpart\"dqtail@host:8080/v1"},
  "space": {"runner": "claude", "base_url": "http://spuser:sppart sptail@host:8080/v1"},
  "bslash": {"runner": "claude", "base_url": "http://bsuser:bspart\\bstail@host:8080/v1"},
  "brace_num": {"runner": "claude", "base_url": "http://bnuser:17771}bntail@host:8080/v1"},
  "dquote_num": {"runner": "claude", "base_url": "http://dnuser:17772\"dntail@host:8080/v1"},
  "space_num": {"runner": "claude", "base_url": "http://snuser:17773 sntail@host:8080/v1"},
  "bslash_num": {"runner": "claude", "base_url": "http://xnuser:17774\\xntail@host:8080/v1"},
  "user_space": {"runner": "claude", "base_url": "http://wsuser wstail:wspass@host:8080/v1"},
  "args": {"runner": "claude", "runner_args": ["--settings", "{\"env\":{\"ANTHROPIC_BASE_URL\":\"http://127.0.0.1:9000\"}}"]},
  "plain": {"runner": "claude", "base_url": "http://127.0.0.1:9000/v1"}}}}
JSON

# endpoint <html-file> <profile>: the Endpoint fact of that profile's card.
cat > "$SANDBOX/q.py" <<'PY'
import re, sys

with open(sys.argv[1], encoding="utf-8") as f:
    html = f.read()
card = re.search(r'<div class="pcard[^"]*" data-profile="%s">(.*?)</dl>' % re.escape(sys.argv[2]), html, re.S)
fact = card and re.search(r"<dt>Endpoint</dt><dd>(.*?)</dd>", card.group(1), re.S)
print(fact.group(1) if fact else "NO-ENDPOINT-FACT")
PY
endpoint() { python3 -I "$SANDBOX/q.py" "$@"; }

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
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
TOKEN="${URL##*\?t=}"
P="$SANDBOX/project.html"
curl -s --max-time 30 --noproxy '*' -b "talos_settings=$TOKEN" "$BASE/project/acme/widget" > "$P"

# ── AC1: user info before @ is never shown ───────────────────────────────────
assert_eq "host.example:8080" "$(endpoint "$P" secret)" "AC1 the Endpoint fact is the host and port only"
assert_not_contains "$(cat "$P")" "user:key" "AC1 the page HTML holds no user:key"
assert_not_contains "$(cat "$P")" "key@" "AC1 the page HTML holds no key@"
assert_eq "host:8080" "$(endpoint "$P" apos)" "AC1 an apostrophe in the password: the Endpoint fact is the host and port only"
for part in apuser zqxpart wvkpart; do
  assert_not_contains "$(cat "$P")" "$part" "AC1 an apostrophe in the password: the page HTML holds no $part"
done
assert_eq "host:8080" "$(endpoint "$P" query)" "AC1 a query ends the host: http://host:8080?x=a@qtail shows host:8080"
assert_eq "host:8080" "$(endpoint "$P" apikey)" "AC1 a query ends the host: https://host:8080?api_key=QSECRET shows host:8080"
assert_eq "host:8080" "$(endpoint "$P" email)" "AC1 an @ in the query: http://host:8080?email=a@b.com shows host:8080"
for p in brace dquote space bslash; do
  assert_eq "-" "$(endpoint "$P" "$p")" "AC1 a password holding the $p character fails closed: the Endpoint fact is -"
done
for part in bruser brpart brtail dquser dqpart dqtail spuser sppart sptail bsuser bspart bstail; do
  assert_not_contains "$(cat "$P")" "$part" "AC1 user info cut by }, \", a space or \\: the page HTML holds no $part"
done
# The four above all have a non-numeric password prefix, so the cut token's
# port part raises before the "@" check is reached. These five leave a cut
# token whose port parses (numeric password prefix) or has no port at all
# (user name holding a space): only the "@" check on the parsed netloc fails
# them closed, so they are the check's positive control.
for p in brace_num dquote_num space_num bslash_num user_space; do
  assert_eq "-" "$(endpoint "$P" "$p")" "AC1 a cut leaving a parseable port fails closed on the @ check: the Endpoint fact for $p is -"
done
for part in bnuser 17771 bntail dnuser 17772 dntail snuser 17773 sntail xnuser 17774 xntail wsuser wstail wspass; do
  assert_not_contains "$(cat "$P")" "$part" "AC1 a cut leaving a parseable port: the page HTML holds no $part"
done

# ── AC2: a URL without user info shows as before ─────────────────────────────
assert_eq "127.0.0.1:9000" "$(endpoint "$P" plain)" "AC2 the Endpoint fact without user info is unchanged"
assert_eq "127.0.0.1:9000" "$(endpoint "$P" args)" "AC2 a URL inside a runner_args --settings string shows 127.0.0.1:9000"

finish
