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
out=/dev/null k=/dev/null; printf '%s\n' "$*" >> "$SANDBOX/curl.argv"
while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift ;; -K) k="$2"; shift ;; -w | -X | --data-binary) shift ;; esac; shift; done
url="$(sed -n 's/^url = "\(.*\)"$/\1/p' "$k")"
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
# The driver owns `create`: its stderr is a pipe, so the page URL (or an early
# exit) wakes the driver at once. The 120 s deadline only bounds a hang; any
# failure ends and reaps the whole process group and reports the step and stderr.
FLOW="$(unset TALOS_GITHUB_APP_FLOW; export DISPLAY=:0 BROWSER="$B/xdg-open" TALOS_HOME="$SANDBOX/th-flow"
python3 -I -c '
import http.client, os, queue, re, signal, socket, subprocess, sys, threading, time
script, out, err = sys.argv[1:4]
end = time.monotonic() + 120
def left():
    remaining = end - time.monotonic()
    if remaining <= 0:
        raise TimeoutError("create deadline expired")
    return remaining
lines = queue.Queue(); p = idle = reader = None; ok = False; step = "start create"
def drain():
    try:
        with open(err, "w") as log:
            for line in p.stderr:
                log.write(line); log.flush(); lines.put(line)
    finally:
        lines.put(None)
def stop(num, frame):
    sys.exit(128 + num)
sigs = (signal.SIGHUP, signal.SIGINT, signal.SIGTERM)
for s in sigs: signal.signal(s, stop)
def get(path, host=None):
    c = http.client.HTTPConnection("127.0.0.1", port, timeout=left())
    try:
        c.putrequest("GET", path, skip_host=True); c.putheader("Host", host or "127.0.0.1:%d" % port); c.endheaders()
        r = c.getresponse(); return r.status, r.read().decode()
    finally:
        c.close()
try:
    with open(out, "w") as o:
        p = subprocess.Popen(["bash", script, "github-app", "create"], stdin=subprocess.DEVNULL, stdout=o,
                             stderr=subprocess.PIPE, encoding="utf-8", errors="replace", start_new_session=True)
    t = threading.Thread(target=drain, daemon=True); t.start(); reader = t
    step = "wait for the page URL"; m = None
    while not m:
        line = lines.get(timeout=left())
        if line is None: raise RuntimeError("stderr closed without it")
        m = re.search(r"open http://127\.0\.0\.1:(\d+)(/\S*)", line)
    port, start = int(m.group(1)), m.group(2)
    step = "HTTP exchange"; idle = socket.create_connection(("127.0.0.1", port), timeout=left())
    codes = [get(start, "evil.example")[0], get("/x")[0]]
    code, body = get(start); codes.append(code)
    cb = "/callback?code=abc123&state=" + re.search(r"state=([^\"&]+)", body).group(1)
    codes += [get(start)[0], get(cb, "evil.example")[0], get(cb)[0]]
    step = "wait for create to exit"; p.wait(left()); ok = True
except Exception as e:
    print("failed: %s: %r" % (step, e))
finally:
    for s in sigs: signal.signal(s, signal.SIG_IGN)
    if p and not ok:
        # TERM lets create remove its temp directory; stderr closing means its children are gone.
        for s in (signal.SIGTERM, signal.SIGKILL):
            try: os.killpg(p.pid, s)
            except OSError: pass
            if reader: reader.join(5)
            try: p.wait(5)
            except subprocess.TimeoutExpired: continue
            if not reader or not reader.is_alive(): break
    if idle: idle.close()
    if reader: reader.join(5)
if ok: print("%s|%d" % (" ".join(map(str, codes)), p.returncode))
if not ok or p.returncode:
    tail = open(err).read()[-2000:] if os.path.exists(err) else ""
    print("create rc=%s stderr: %s" % (p and p.returncode, re.sub(r"(127\.0\.0\.1:\d+)/\S*", r"\1/<path>", tail)))
' "$TALOS_ROOT/scripts/talos.sh" "$L/flow.out" "$L/flow.err" 2>&1)"
assert_eq "400 404 200 410 400 200|0" "$FLOW" "AC1 the create page refuses another Host and an unknown path and is served once with an idle peer connected"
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
