#!/usr/bin/env bash
# tests/test-github-app.sh -- talos.sh github-app create|token|protect|doctor.
# curl, gh, uname and security are stubs and the browser step of `create` is the
# TALOS_GITHUB_APP_FLOW seam, so nothing reaches GitHub or a real keychain.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
unset GH_TOKEN GITHUB_TOKEN
B="$SANDBOX/bin"; L="$SANDBOX/log"; mkdir -p "$B" "$L"
export SANDBOX TALOS_HOME="$SANDBOX/th" PATH="$B:$PATH" TALOS_GITHUB_APP_FLOW="bash $SANDBOX/flow.sh"
openssl genrsa -out "$SANDBOX/key.pem" 2048 2>/dev/null; openssl rsa -in "$SANDBOX/key.pem" -pubout -out "$SANDBOX/pub.pem" 2>/dev/null
KEYLINE="$(sed -n 3p "$SANDBOX/key.pem")"
python3 -I -c 'import json, sys; print(json.dumps({"id": 4242, "slug": "octo-agents", "html_url": "https://github.com/apps/octo-agents", "pem": open(sys.argv[1]).read()}))' "$SANDBOX/key.pem" > "$SANDBOX/conv.json"
printf 'cat > "$SANDBOX/manifest.json"; echo abc123\n' > "$SANDBOX/flow.sh"
cat > "$B/curl" <<'TALOS_curlstubQ7vN2mXk4'
#!/usr/bin/env bash
out=/dev/null k=/dev/null url=""; printf '%s\n' "$*" >> "$SANDBOX/curl.argv"
while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift ;; -K) k="$2"; shift ;; -w | -X | --data-binary) shift ;; http*) url="$1" ;; esac; shift; done
[ -n "$url" ] || url="$(sed -n 's/^url = "\(.*\)"$/\1/p' "$k")"
case "$url" in */installation) sed -n 's/^header = "Authorization: Bearer \(.*\)"$/\1/p' "$k" > "$SANDBOX/jwt" ;; esac
case "$url" in
  */app-manifests/abc123/conversions) c=201 b="$(cat "$SANDBOX/conv.json")" ;;
  */repos/acme/widget/installation) c=200 b='{"id": 77}' ;;
  */app/installations/77/access_tokens) c=201 b='{"token": "ghs_fakeTok", "expires_at": "2033-05-18T03:33:20Z"}' ;;
  */app) c=200 b='{"slug": "octo-agents"}' ;;
  */installation/repositories*) c=200 b='{"total_count": 3}' ;;
  */rulesets) c=403 b='{"message": "Resource not accessible by integration"}' ;;
  *) c=404 b='{}' ;;
esac
printf '%s' "$b" > "$out"; printf '%s' "$c"
TALOS_curlstubQ7vN2mXk4
cat > "$B/gh" <<'TALOS_ghstubR3pW8cLz5'
#!/usr/bin/env bash
case "$*" in
  "api user --jq .login") echo octo ;;
  *--method*) cat > "$SANDBOX/ruleset.json"; echo '{"id": 9}' ;;
  "api repos/acme/widget/rulesets"*) echo '[]' ;;
  "api repos/acme/other/rulesets"*) echo '[{"name": "talos-default-branch", "id": 5}]' ;;
  "api repos/acme/other/contents/"*) echo 'gh: Server Error (HTTP 502)' >&2; exit 1 ;;
esac
TALOS_ghstubR3pW8cLz5
printf '#!/bin/sh\necho "${UNAME_S:-Linux}"\n' > "$B/uname"
printf '#!/bin/sh\n{ echo "$*"; sed "s/ -w .*/ -w redacted/"; } >> "$SANDBOX/security.log"\n' > "$B/security"
chmod +x "$B"/*
cfg() { printf '{"vcs":{"provider":"%s"},"merge":{"required_checks":["test (ubuntu)","lint"]}}\n' "$1" > talos.pipeline.json; }
gha() { bash "$TALOS_ROOT/scripts/talos.sh" github-app "$@"; }

cfg github
gha create >"$L/create.out" 2>"$L/create.err"
assert_eq "octo-agents|absent|[]|false" "$(python3 -I -c 'import json, sys; m = json.load(open(sys.argv[1])); print("%s|%s|%s|%s" % (m["name"], "hook_attributes" in m and "present" or "absent", json.dumps(m["default_events"]), json.dumps(m["public"])))' "$SANDBOX/manifest.json")" \
  "AC1 the manifest is named <login>-agents with no webhook"
assert_eq '{"actions": "read", "administration": "read", "checks": "write", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "statuses": "write", "workflows": "write"}' \
  "$(python3 -I -c 'import json, sys; print(json.dumps(json.load(open(sys.argv[1]))["default_permissions"], sort_keys=True))' "$SANDBOX/manifest.json")" \
  "AC1 the manifest holds exactly the permission set with administration read"
assert_contains "$(cat "$L/create.out")" "https://github.com/apps/octo-agents/installations/new" "AC1 create prints the install URL"
assert_eq "-rw-------" "$(ls -l "$TALOS_HOME/github-app/4242.pem" 2>/dev/null | cut -c1-10)" "AC4 the file fallback holds the key at mode 0600"
UNAME_S=Darwin TALOS_HOME="$SANDBOX/th-mac" gha create >"$L/mac.out" 2>"$L/mac.err"
assert_eq "keychain|absent" "$(grep -qs '^add-generic-password' "$SANDBOX/security.log" && echo keychain)|$(ls "$SANDBOX/th-mac/github-app/4242.pem" 2>/dev/null || echo absent)" \
  "AC4 on macOS the key goes to the keychain through security -i and no key file is written"
printf '#!/bin/sh\necho "$0 $*" >> "$SANDBOX/launched"\n' > "$B/xdg-open"; chmod +x "$B/xdg-open"
( unset TALOS_GITHUB_APP_FLOW; export DISPLAY=:0 BROWSER="$B/xdg-open"; TALOS_HOME="$SANDBOX/th-flow" gha create ) </dev/null >"$L/flow.out" 2>"$L/flow.err" & FP=$!
FLOW="$(python3 -I -c '
import http.client, re, socket, sys, time
for _ in range(100):
    m = re.search(r"open http://127\.0\.0\.1:(\d+)(/\S*)", open(sys.argv[1]).read())
    if m: break
    time.sleep(0.1)
port, start = int(m.group(1)), m.group(2); idle = socket.create_connection(("127.0.0.1", port))
def get(path, host="127.0.0.1:%d" % port):
    c = http.client.HTTPConnection("127.0.0.1", port, timeout=10); c.putrequest("GET", path, skip_host=True); c.putheader("Host", host); c.endheaders()
    r = c.getresponse(); return r.status, r.read().decode()
evil, root = get(start, "evil.example")[0], get("/x")[0]
ok, body = get(start); cb = "/callback?code=abc123&state=" + re.search(r"state=([^\"&]+)", body).group(1)
print(evil, root, ok, get(start)[0], get(cb, "evil.example")[0], get(cb)[0])' "$L/flow.err" 2>&1)"
for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$FP" 2>/dev/null || break; sleep 1; done; kill "$FP" 2>/dev/null; wait "$FP"
assert_eq "400 404 200 410 400 200|0" "$FLOW|$?" "AC1 the create page refuses another Host and an unknown path and is served once with an idle peer connected"
assert_eq "none" "$(cat "$SANDBOX/launched" 2>/dev/null || echo none)" "AC1 off macOS create prints the page URL and starts no browser launcher even with DISPLAY set"

gha token >"$L/token.out" 2>"$L/token.err"
assert_eq "ghs_fakeTok|2000000000" "$(tr '\n' '|' < "$L/token.out" | sed 's/|$//')" "AC2 token prints the token line and the epoch expiry line"
CLAIMS="$(python3 -I -c '
import base64, json, sys
h, p, s = open(sys.argv[1]).read().strip().split(".")
d = lambda x: base64.urlsafe_b64decode(x + "=" * (-len(x) % 4))
open(sys.argv[2], "w").write(h + "." + p); open(sys.argv[3], "wb").write(d(s))
c = json.loads(d(p)); print("%s %s %s" % (c["iss"], c["exp"] - c["iat"] <= 600, json.loads(d(h))["alg"]))' "$SANDBOX/jwt" "$SANDBOX/signed" "$SANDBOX/sig" 2>&1)"
assert_eq "4242 True RS256" "$CLAIMS" "AC2 the JWT has iss the app id and exp at most 10 minutes after iat"
assert_contains "$(openssl dgst -sha256 -verify "$SANDBOX/pub.pem" -signature "$SANDBOX/sig" "$SANDBOX/signed" 2>&1)" "Verified OK" "AC2 the JWT verifies with the matching public key"

printf 'n\n' | gha protect --repo acme/widget >"$L/protect.out" 2>"$L/protect.err"
assert_file_absent "$SANDBOX/ruleset.json" "AC3 protect writes nothing when the answer is no"
printf 'y\n' | gha protect --repo acme/widget >>"$L/protect.out" 2>>"$L/protect.err"
assert_eq "deletion non_fast_forward pull_request required_status_checks|test (ubuntu) lint|[]" "$(python3 -I -c '
import json, sys; r = json.load(open(sys.argv[1])); rules = {x["type"]: x for x in r["rules"]}
print("%s|%s|%s" % (" ".join(sorted(rules)), " ".join(c["context"] for c in rules["required_status_checks"]["parameters"]["required_status_checks"]), json.dumps(r["bypass_actors"])))' "$SANDBOX/ruleset.json" 2>&1)" \
  "AC3 protect sends deletion non_fast_forward pull_request and the required checks with no bypass actors"
rm -f "$SANDBOX/ruleset.json"; gha protect --repo acme/other --yes </dev/null >"$L/p502.out" 2>"$L/p502.err"
assert_eq "1|absent|skipped" "$?|$([ -f "$SANDBOX/ruleset.json" ] && echo written || echo absent)|$(grep -o skipped "$L/p502.err" | head -n 1)" \
  "AC3 protect skips a repo whose talos.pipeline.json read fails and keeps its ruleset"
printf '{"vcs":{"provider":"github"},"merge":{"required_checks":["test"],}}\n' > talos.pipeline.json
gha protect --repo acme/widget --yes </dev/null >"$L/pbad.out" 2>"$L/pbad.err"
assert_eq "1|absent|skipped" "$?|$([ -f "$SANDBOX/ruleset.json" ] && echo written || echo absent)|$(grep -o skipped "$L/pbad.err" | head -n 1)" \
  "AC3 protect skips the checkout's repo when its config cannot be parsed"
_r=""; for _s in '[{"merge":{"required_checks":["t"]}}]' '{"merge":"t"}' '{"merge":{"required_checks":{"t":1}}}'; do
  rm -f "$SANDBOX/ruleset.json"; printf '%s\n' "$_s" > talos.pipeline.json; gha protect --repo acme/widget --yes </dev/null >/dev/null 2>"$L/pshape.err"
  _r="$_r $?$([ -f "$SANDBOX/ruleset.json" ] && echo written || echo absent)$(grep -c 'skipped acme/widget' "$L/pshape.err")"; done
assert_eq " 1absent1 1absent1 1absent1" "$_r" "AC3 protect skips the checkout's repo when its config parses but has the wrong shape"
cfg github

gha doctor >"$L/doctor.out" 2>"$L/doctor.err"
assert_contains "$(cat "$L/doctor.out")" "ruleset_write=refused" "AC4 doctor runs and reads the 403 ruleset probe"
assert_not_contains "$(cat "$L/create.out" "$L/create.err" "$L/mac.out" "$L/mac.err" "$L/token.out" "$L/token.err" "$L/doctor.out" "$L/doctor.err")" "$KEYLINE" \
  "AC4 the private key appears on no stdout or stderr of create or token or doctor"
assert_eq "ran|0|0" "$([ -s "$SANDBOX/curl.argv" ] && echo ran)|$(grep -c 'abc123' "$SANDBOX/curl.argv")|$(grep -c 'Bearer\|github.com' "$SANDBOX/curl.argv")" \
  "AC4 the one-time manifest code and the URL and bearer tokens never reach curl's argv"

cfg gitlab; _r=""
for _v in create token protect doctor; do gha "$_v" </dev/null >"$L/p.out" 2>&1; _r="$_r $_v=$?$(grep -q gitlab "$L/p.out" && echo +named)"; done
assert_eq " create=2+named token=2+named protect=2+named doctor=2+named" "$_r" "AC5 under gitlab every github-app verb exits 2 naming the provider"

finish
