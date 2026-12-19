#!/usr/bin/env bash
# talos-github-app.sh -- `talos.sh github-app <verb>` (#1591): a GitHub App the
# operator owns, installed on their repositories, as the agents' identity. Its
# agents act as `<app>[bot]` with installation tokens that expire after an hour.
#
#   create [--name <name>]   GitHub's app-manifest flow: a one-shot page on
#                            127.0.0.1 posts the manifest to GitHub, GitHub
#                            redirects back with a one-time code, exchanged for
#                            the app id and private key. The name defaults to
#                            `<login>-agents`. No webhook; contents, pull
#                            requests, issues, statuses, checks and workflows
#                            write, actions, administration and metadata read.
#                            Prints the app's install URL.
#   token [--repo owner/name]
#                            a 9-minute RS256 JWT signed with openssl, exchanged
#                            for an installation token scoped to that repository
#                            (default: the checkout's). Prints the token, then
#                            its expiry in epoch seconds: vcs.token_command's
#                            format (scripts/pipeline-token.sh).
#   protect [--repo owner/name | --all] [--yes]
#                            as the operator (their `gh` login, never the app):
#                            a ruleset on the default branch (pull requests only,
#                            the repo's merge.required_checks, no force-push, no
#                            deletion, no bypass actors), printed, then written
#                            only on a `y` answer on stdin or with --yes. --all:
#                            every repository the app is installed on.
#   doctor                   mints a token, prints the bot login and the
#                            installation's repository count, checks that a
#                            ruleset write as the app answers 403 (the probe body
#                            has an empty name and an invalid enforcement, so it
#                            can create nothing), and whether vcs.token_command,
#                            markers.trusted_authors and issues.assignee are set
#                            for the bot.
#
# github provider only: under another vcs.provider every verb exits 2 naming it.
#
# State: ${TALOS_HOME:-~/.talos}/github-app/ (directory 0700): app.json (app id,
# slug, where the key is) and, off macOS, <app id>.pem (mode 0600). On macOS the
# key is a Keychain generic password (service talos-github-app, account the app
# id), stored base64 through `security -i` so it is never on a command line. The
# key is never printed; the JWT, tokens and request URL reach curl in a -K
# file inside a private temp directory, never on argv. Only `token` prints a
# token.
#
# Test seam: TALOS_GITHUB_APP_FLOW, a shell command run instead of the local page
# with the manifest JSON on stdin; its last stdout line is GitHub's code.
#
# Exit: 0 ok, 1 a failure (a `github-app: ...` line on stderr; doctor: a check
# failed), 2 usage or a provider other than github. Bash 3.2 safe.
set -u
umask 077
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/pipeline-cfg-cache.sh"

API="https://api.github.com"
KEYCHAIN_SERVICE="talos-github-app"
RULESET_NAME="talos-default-branch"

_die() { printf 'github-app: %s\n' "$1" >&2; exit "${2:-1}"; }
_usage() {
  printf 'usage: talos.sh github-app create [--name <name>] | token [--repo owner/name] | protect [--repo owner/name | --all] [--yes] | doctor\n' >&2
  exit 2
}

_prov="$(cfg vcs.provider)"
[ "${_prov:-github}" = github ] || _die "vcs.provider is ${_prov}; github-app needs the github provider" 2

_GHA_TMP="$(mktemp -d "${TMPDIR:-/tmp}/talos-gha.XXXXXX" 2>/dev/null)" || _GHA_TMP=""
{ [ -n "$_GHA_TMP" ] && [ -d "$_GHA_TMP" ]; } || _die "no private temp directory"
chmod 700 "$_GHA_TMP"
_talos_on_exit 'rm -rf "${_GHA_TMP:?}"'

_gha_home() { printf '%s/github-app' "${TALOS_HOME:-${HOME:-/nonexistent}/.talos}"; }

# _jget <file> <key> -- a top-level JSON value of the file, empty when absent.
_jget() {
  python3 -I -c 'import json, sys
try:
    v = json.load(open(sys.argv[1])).get(sys.argv[2])
except Exception:
    v = None
print("" if v is None else v)' "$1" "$2" 2>/dev/null
}

# _gha_curl <method> <url> [<bearer>] [<body-file>] -- the answer's body in
# $_GHA_TMP/resp, its HTTP status on stdout (000 when curl itself failed).
# The URL (it can hold the one-time manifest code) and the bearer go in the -K
# file, never on curl's argv, which /proc shows to every local user.
_gha_curl() {
  local _k="$_GHA_TMP/curl.cfg" _c _u
  case "$2" in *$'\n'* | *$'\r'*) printf '000'; return 0 ;; esac
  _u="${2//\\/\\\\}"; _u="${_u//\"/\\\"}"
  { printf 'url = "%s"\n' "$_u"
    printf 'header = "Accept: application/vnd.github+json"\n'
    printf 'header = "X-GitHub-Api-Version: 2022-11-28"\n'
    [ -z "${3:-}" ] || printf 'header = "Authorization: Bearer %s"\n' "$3"
    [ -z "${4:-}" ] || printf 'header = "Content-Type: application/json"\n'
  } > "$_k"
  : > "$_GHA_TMP/resp"
  if [ -n "${4:-}" ]; then
    _c="$(curl -sS -X "$1" -K "$_k" -o "$_GHA_TMP/resp" -w '%{http_code}' --data-binary "@$4" 2>/dev/null)" || _c=000
  else
    _c="$(curl -sS -X "$1" -K "$_k" -o "$_GHA_TMP/resp" -w '%{http_code}' 2>/dev/null)" || _c=000
  fi
  rm -f "$_k"
  printf '%s' "${_c:-000}"
}

# _gha_repo_default -- the checkout's owner/name: vcs.repo, else a github.com
# origin remote; empty when neither gives one.
_gha_repo_default() {
  local _r _u
  _r="$(cfg vcs.repo)"
  if [ -z "$_r" ]; then
    _u="$(git remote get-url origin 2>/dev/null)" || _u=""
    case "$_u" in
      git@github.com:*) _r="${_u#git@github.com:}" ;;
      https://github.com/* | http://github.com/* | ssh://git@github.com/*) _r="${_u#*://*github.com/}" ;;
      https://*@github.com/*) _r="${_u#*@github.com/}" ;;
    esac
    _r="${_r%/}"; _r="${_r%.git}"
  fi
  printf '%s' "$_r"
}

# _gha_repo [<owner/name>] -- _REPO: the given repository or the checkout's.
_gha_repo() {
  _REPO="${1:-}"
  [ -n "$_REPO" ] || _REPO="$(_gha_repo_default)"
  [[ "$_REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || _die "no repository: pass --repo owner/name"
}

# _gha_state_read -- _APP_ID, _APP_SLUG and _APP_KEY (keychain|file) from app.json.
_gha_state_read() {
  local _f
  _f="$(_gha_home)/app.json"
  [ -f "$_f" ] || _die "no GitHub App yet: run talos.sh github-app create"
  _APP_ID="$(_jget "$_f" app_id)"
  _APP_SLUG="$(_jget "$_f" slug)"
  _APP_KEY="$(_jget "$_f" key)"
  case "$_APP_ID" in '' | *[!0-9]*) _die "$_f holds no app id: run talos.sh github-app create again" ;; esac
}

# _gha_load_key -- _KEYFILE: a path to the app's private key (from the Keychain,
# a mode-0600 copy in the private temp directory).
_gha_load_key() {
  if [ "$_APP_KEY" = keychain ]; then
    _KEYFILE="$_GHA_TMP/key.pem"
    security find-generic-password -s "$KEYCHAIN_SERVICE" -a "$_APP_ID" -w </dev/null 2>/dev/null \
      | tr -d '[:space:]' | openssl base64 -d -A > "$_KEYFILE" 2>/dev/null
    [ -s "$_KEYFILE" ] || _die "the Keychain holds no key for app $_APP_ID (service $KEYCHAIN_SERVICE)"
  else
    _KEYFILE="$(_gha_home)/$_APP_ID.pem"
    [ -f "$_KEYFILE" ] || _die "the app key $_KEYFILE is missing"
  fi
}

_b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }

# _gha_jwt -- _JWT: an RS256 JWT for the app, iat a minute back for clock drift,
# exp 8 minutes ahead (9 minutes in all; GitHub's ceiling is 10).
_gha_jwt() {
  local _now _h _p _s
  command -v openssl >/dev/null 2>&1 || _die "openssl is needed to sign the app's JWT"
  _now="$(date +%s)"
  _h="$(printf '{"alg":"RS256","typ":"JWT"}' | _b64url)"
  _p="$(printf '{"iat":%s,"exp":%s,"iss":"%s"}' "$((_now - 60))" "$((_now + 480))" "$_APP_ID" | _b64url)"
  _s="$(printf '%s.%s' "$_h" "$_p" | openssl dgst -sha256 -sign "$_KEYFILE" -binary 2>/dev/null | _b64url)"
  [ -n "$_s" ] || _die "openssl could not sign the JWT with the app key"
  _JWT="$_h.$_p.$_s"
}

# _gha_installation <owner/name> -- _INST: the installation covering that repo.
_gha_installation() {
  local _c
  _c="$(_gha_curl GET "$API/repos/$1/installation" "$_JWT")"
  case "$_c" in
    200) ;;
    404) _die "the app is not installed on $1: install it at https://github.com/apps/$_APP_SLUG/installations/new" ;;
    *) _die "reading the app's installation on $1 answered HTTP $_c" ;;
  esac
  _INST="$(_jget "$_GHA_TMP/resp" id)"
  case "$_INST" in '' | *[!0-9]*) _die "GitHub answered no installation id for $1" ;; esac
}

# _gha_mint <installation> [<repo name>] -- _TOKEN and _EXPIRES (epoch seconds,
# empty when GitHub sent none): an installation token, scoped to that one
# repository when a name is given.
_gha_mint() {
  local _c _b=""
  if [ -n "${2:-}" ]; then
    _b="$_GHA_TMP/mint.json"
    python3 -I -c 'import json, sys; print(json.dumps({"repositories": [sys.argv[1]]}))' "$2" > "$_b"
  fi
  _c="$(_gha_curl POST "$API/app/installations/$1/access_tokens" "$_JWT" "$_b")"
  [ "$_c" = 201 ] || _die "the installation token exchange answered HTTP $_c"
  python3 -I -c 'import datetime, json, sys
d = json.load(open(sys.argv[1]))
e = d.get("expires_at") or ""
try:
    e = str(int(datetime.datetime.fromisoformat(e.replace("Z", "+00:00")).timestamp()))
except Exception:
    e = ""
print(d.get("token") or "")
print(e)' "$_GHA_TMP/resp" > "$_GHA_TMP/mint.out" 2>/dev/null
  _TOKEN="" _EXPIRES=""
  { IFS= read -r _TOKEN; IFS= read -r _EXPIRES; } < "$_GHA_TMP/mint.out"
  rm -f "$_GHA_TMP/mint.out"
  case "$_TOKEN" in '' | *[!A-Za-z0-9_.-]*) _TOKEN=""; _die "GitHub answered no usable installation token" ;; esac
}

# The local page of `create`: serves an auto-submitting form that posts the
# manifest (stdin, plus redirect_url) to GitHub, takes GitHub's redirect back
# with the code (its state checked), prints the code. Ten minutes at most. The
# form sits under a random path and is served once, and any request whose Host
# is not 127.0.0.1:<port> is refused, so a DNS-rebinding page cannot read the
# state and send its own code. The browser is opened only on macOS, where the
# URL reaches osascript on stdin; elsewhere a launcher would carry it in argv,
# which /proc shows every local user, so the URL is only printed to stderr.
# Each connection is served on its own thread with a 5-second socket timeout,
# so an idle local client blocks neither the page nor the deadline; the flow
# waits (up to 5 s) for the "Done" answer to be written before it exits.
# argv[1] is `uname -s`.
_GHA_FLOW_PY='import html, http.server, json, secrets, sys, threading, time, urllib.parse, webbrowser
manifest = json.load(sys.stdin)
state = secrets.token_urlsafe(24)
start = "/" + secrets.token_urlsafe(16) + "/"
result = {}
page = []
answered = threading.Event()

class Handler(http.server.BaseHTTPRequestHandler):
    timeout = 5

    def log_message(self, *args):
        pass

    def send(self, code, body):
        data = body.encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        u = urllib.parse.urlsplit(self.path)
        if self.headers.get("Host") != "127.0.0.1:%d" % port:
            self.send(400, "")
        elif u.path == start:
            try:
                self.send(200, page.pop())
            except IndexError:
                self.send(410, "<p>This page was already opened.</p>")
        elif u.path == "/callback":
            q = urllib.parse.parse_qs(u.query)
            if q.get("state", [""])[0] != state or not q.get("code"):
                self.send(400, "<p>This answer does not match the page Talos opened.</p>")
                return
            result["code"] = q["code"][0]
            try:
                self.send(200, "<p>Done: go back to the terminal. This tab can be closed.</p>")
            finally:
                answered.set()
        else:
            self.send(404, "")

srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
srv.daemon_threads = True
port = srv.server_address[1]
manifest["redirect_url"] = "http://127.0.0.1:%d/callback" % port
action = "https://github.com/settings/apps/new?state=" + urllib.parse.quote(state)
page.append(
    "<!doctype html><meta charset=\"utf-8\"><title>Talos GitHub App</title>"
    "<form id=\"f\" method=\"post\" action=\"%s\"><input type=\"hidden\" name=\"manifest\" value=\"%s\">"
    "<button type=\"submit\">Create the GitHub App on GitHub</button></form>"
    "<script>document.getElementById(\"f\").submit()</script>"
    % (html.escape(action), html.escape(json.dumps(manifest))))
url = "http://127.0.0.1:%d%s" % (port, start)
sys.stderr.write("github-app: open %s in a browser signed in to GitHub (waiting up to 10 minutes)\n" % url)
if sys.platform == "darwin" and sys.argv[1:2] == ["Darwin"]:
    try:
        webbrowser.get("MacOSX").open(url)
    except Exception:
        pass
srv.timeout = 5
deadline = time.time() + 600
while "code" not in result and time.time() < deadline:
    srv.handle_request()
if "code" in result:
    answered.wait(5)
srv.server_close()
if "code" not in result:
    sys.exit(1)
print(result["code"])'

_gha_create() {
  local _name="" _login _url="https://github.com" _code _c _id _slug _home _store _old
  while [ $# -gt 0 ]; do
    case "$1" in
      --name) [ $# -ge 2 ] && [ -n "$2" ] || _usage; _name="$2"; shift 2 ;;
      *) _usage ;;
    esac
  done
  _login="$(gh api user --jq .login 2>/dev/null)" || _login=""
  case "$_login" in '' | *[!A-Za-z0-9-]*) _login="" ;; *) _url="https://github.com/$_login" ;; esac
  if [ -z "$_name" ]; then
    [ -n "$_login" ] || _die "could not read your GitHub login (gh api user): pass --name <name>"
    _name="$_login-agents"
  fi
  python3 -I -c 'import json, sys
w, r = "write", "read"
print(json.dumps({
    "name": sys.argv[1], "url": sys.argv[2], "public": False,
    "description": "Talos pipeline agents",
    "default_events": [],
    "default_permissions": {
        "contents": w, "pull_requests": w, "issues": w, "statuses": w, "checks": w, "workflows": w,
        "actions": r, "administration": r, "metadata": r}}))' "$_name" "$_url" > "$_GHA_TMP/manifest.json"
  if [ -n "${TALOS_GITHUB_APP_FLOW:-}" ]; then
    _code="$(bash -c "$TALOS_GITHUB_APP_FLOW" < "$_GHA_TMP/manifest.json" | tail -n 1)"
  else
    _code="$(python3 -I -c "$_GHA_FLOW_PY" "$(uname -s 2>/dev/null)" < "$_GHA_TMP/manifest.json" | tail -n 1)"
  fi
  _code="$(printf '%s' "$_code" | tr -d '[:space:]')"
  case "$_code" in '' | *[!A-Za-z0-9_-]*) _die "GitHub sent back no code: the app was not created" ;; esac
  _c="$(_gha_curl POST "$API/app-manifests/$_code/conversions")"
  [ "$_c" = 201 ] || _die "exchanging GitHub's code answered HTTP $_c"
  # The key goes from the answer to a mode-0600 file in the private temp
  # directory; only the id and slug come back to the shell.
  python3 -I -c 'import json, os, sys
d = json.load(open(sys.argv[1]))
fd = os.open(sys.argv[2], os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as f:
    f.write(d.get("pem") or "")
print(d.get("id") or "")
print(d.get("slug") or "")' "$_GHA_TMP/resp" "$_GHA_TMP/key.pem" > "$_GHA_TMP/app.out" 2>/dev/null
  : > "$_GHA_TMP/resp"
  _id="" _slug=""
  { IFS= read -r _id; IFS= read -r _slug; } < "$_GHA_TMP/app.out"
  case "$_id" in '' | *[!0-9]*) _die "GitHub's answer held no app id" ;; esac
  case "$_slug" in '' | *[!A-Za-z0-9_-]*) _die "GitHub's answer held no app slug" ;; esac
  grep -q 'PRIVATE KEY' "$_GHA_TMP/key.pem" 2>/dev/null || _die "GitHub's answer held no private key for app $_id"
  _home="$(_gha_home)"
  mkdir -p "$_home" 2>/dev/null && chmod 700 "$_home" || _die "cannot make $_home"
  if [ "$(uname -s 2>/dev/null)" = Darwin ] && command -v security >/dev/null 2>&1; then
    { printf 'add-generic-password -U -s %s -a %s -w ' "$KEYCHAIN_SERVICE" "$_id"
      openssl base64 -A < "$_GHA_TMP/key.pem"
      printf '\n'
    } | security -i >/dev/null 2>&1
    security find-generic-password -s "$KEYCHAIN_SERVICE" -a "$_id" </dev/null >/dev/null 2>&1 \
      || _die "the Keychain did not take the key of app $_id"
    _store=keychain
  else
    cat "$_GHA_TMP/key.pem" > "$_home/$_id.pem.tmp" && chmod 600 "$_home/$_id.pem.tmp" \
      && mv -f "$_home/$_id.pem.tmp" "$_home/$_id.pem" || _die "cannot write $_home/$_id.pem"
    _store=file
  fi
  rm -f "$_GHA_TMP/key.pem"
  _old="$(_jget "$_home/app.json" app_id)"
  [ -z "$_old" ] || [ "$_old" = "$_id" ] || printf 'github-app: replaces app %s in %s/app.json\n' "$_old" "$_home" >&2
  python3 -I -c 'import json, sys
print(json.dumps({"app_id": int(sys.argv[1]), "slug": sys.argv[2], "name": sys.argv[3], "key": sys.argv[4]}))' \
    "$_id" "$_slug" "$_name" "$_store" > "$_home/app.json" || _die "cannot write $_home/app.json"
  printf 'app_id=%s\napp=%s\nkey=%s\n' "$_id" "$_slug" "$_store"
  printf 'install=https://github.com/apps/%s/installations/new\n' "$_slug"
  printf 'github-app: install it (All repositories recommended), then set vcs.token_command to "talos.sh github-app token"\n' >&2
}

_gha_token() {
  local _r=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --repo) [ $# -ge 2 ] || _usage; _r="$2"; shift 2 ;;
      *) _usage ;;
    esac
  done
  _gha_repo "$_r"
  _gha_state_read; _gha_load_key; _gha_jwt
  _gha_installation "$_REPO"
  _gha_mint "$_INST" "${_REPO#*/}"
  printf '%s\n' "$_TOKEN"
  [ -z "$_EXPIRES" ] || printf '%s\n' "$_EXPIRES"
}

# _GHA_CHECKS_PY <file> -- the merge.required_checks of a talos.pipeline.json,
# one per line; exit 1 when the file is not JSON of the expected shape (an
# object whose merge is an object whose required_checks is a list or absent).
_GHA_CHECKS_PY='import json, sys
c = (json.load(open(sys.argv[1])).get("merge") or {}).get("required_checks") or []
if not isinstance(c, list):
    sys.exit(1)
for x in c:
    if isinstance(x, str) and x.strip() and "\n" not in x:
        print(x)'

# _gha_required_checks <owner/name> -- that repo's merge.required_checks, one per
# line: the checkout's config for the checkout's repo, else the repo's own
# talos.pipeline.json on its default branch. Only a 404 means none; any other
# failed or unreadable read, or a file of the wrong shape, returns 1, so protect
# never drops existing checks.
_gha_required_checks() {
  if [ "$1" = "$(_gha_repo_default)" ]; then
    # --has exits 3 when a config file could not be parsed, where cfg would
    # answer "no checks" and the ruleset would lose them.
    bash "$SCRIPT_DIR/pipeline-config.sh" --has merge.required_checks >/dev/null 2>&1
    if [ $? -eq 3 ]; then
      printf 'github-app: the Talos config of %s could not be parsed\n' "$1" >&2
      return 1
    fi
    # A project file that parses but has the wrong shape reads as "no checks"
    # through cfg; it is held to the same shape as another repo's file.
    bash "$SCRIPT_DIR/pipeline-config.sh" --project-layer > "$_GHA_TMP/cfg.json" 2>/dev/null
    if [ -s "$_GHA_TMP/cfg.json" ] && ! python3 -I -c "$_GHA_CHECKS_PY" "$_GHA_TMP/cfg.json" >/dev/null 2>&1; then
      printf 'github-app: the Talos config of %s does not hold merge.required_checks as a list\n' "$1" >&2
      return 1
    fi
    cfg merge.required_checks
    return 0
  fi
  if ! gh api "repos/$1/contents/talos.pipeline.json" -H "Accept: application/vnd.github.raw" \
      > "$_GHA_TMP/cfg.json" 2> "$_GHA_TMP/cfg.err"; then
    grep -q 'HTTP 404' "$_GHA_TMP/cfg.err" && return 0
    printf 'github-app: reading talos.pipeline.json of %s failed: %s\n' "$1" "$(head -n 1 "$_GHA_TMP/cfg.err")" >&2
    return 1
  fi
  python3 -I -c "$_GHA_CHECKS_PY" "$_GHA_TMP/cfg.json" 2>/dev/null \
    || { printf 'github-app: talos.pipeline.json of %s is not readable JSON\n' "$1" >&2; return 1; }
}

# _gha_all_repos -- every repository the app is installed on, one per line, in
# $_GHA_TMP/repos.
_gha_all_repos() {
  local _c _i _p _n
  _gha_state_read; _gha_load_key; _gha_jwt
  _c="$(_gha_curl GET "$API/app/installations?per_page=100" "$_JWT")"
  [ "$_c" = 200 ] || _die "listing the app's installations answered HTTP $_c"
  python3 -I -c 'import json, sys
for i in json.load(open(sys.argv[1])):
    print(i.get("id"))' "$_GHA_TMP/resp" > "$_GHA_TMP/insts" 2>/dev/null
  : > "$_GHA_TMP/repos"
  while IFS= read -r _i; do
    case "$_i" in '' | *[!0-9]*) continue ;; esac
    _gha_mint "$_i"
    _p=1
    while :; do
      _c="$(_gha_curl GET "$API/installation/repositories?per_page=100&page=$_p" "$_TOKEN")"
      [ "$_c" = 200 ] || _die "listing installation $_i's repositories answered HTTP $_c"
      _n="$(python3 -I -c 'import json, sys
r = json.load(open(sys.argv[1])).get("repositories") or []
with open(sys.argv[2], "a") as f:
    for x in r:
        f.write(x.get("full_name", "") + "\n")
print(len(r))' "$_GHA_TMP/resp" "$_GHA_TMP/repos" 2>/dev/null)"
      case "$_n" in 100) _p=$((_p + 1)) ;; *) break ;; esac
    done
  done < "$_GHA_TMP/insts"
}

# _gha_protect_one <owner/name> <yes> -- show the ruleset, ask, write it as the
# operator (an update of an earlier talos-default-branch ruleset, else a new one).
_gha_protect_one() {
  local _r="$1" _ans="" _id _out
  [[ "$_r" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { printf 'github-app: skipped %s: not owner/name\n' "$_r" >&2; return 1; }
  _gha_required_checks "$_r" > "$_GHA_TMP/checks" \
    || { printf 'github-app: skipped %s: its required checks are unknown\n' "$_r" >&2; return 1; }
  python3 -I -c 'import json, sys
checks = [c for c in open(sys.argv[2]).read().split("\n") if c.strip()]
rules = [
    {"type": "deletion"},
    {"type": "non_fast_forward"},
    {"type": "pull_request", "parameters": {
        "required_approving_review_count": 0, "dismiss_stale_reviews_on_push": False,
        "require_code_owner_review": False, "require_last_push_approval": False,
        "required_review_thread_resolution": False}},
]
if checks:
    rules.append({"type": "required_status_checks", "parameters": {
        "strict_required_status_checks_policy": False,
        "required_status_checks": [{"context": c} for c in checks]}})
print(json.dumps({
    "name": sys.argv[1], "target": "branch", "enforcement": "active", "bypass_actors": [],
    "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
    "rules": rules}, indent=2))' "$RULESET_NAME" "$_GHA_TMP/checks" > "$_GHA_TMP/ruleset.json"
  printf 'ruleset repo=%s\n' "$_r"
  cat "$_GHA_TMP/ruleset.json"
  if [ "$2" != yes ]; then
    printf 'github-app: write this ruleset to %s as your own login? [y/N] ' "$_r" >&2
    IFS= read -r _ans || _ans=""
    case "$_ans" in [yY] | [yY][eE][sS]) ;; *) printf 'skipped repo=%s\n' "$_r"; return 0 ;; esac
  fi
  _id="$(gh api "repos/$_r/rulesets" 2>/dev/null | python3 -I -c 'import json, sys
try:
    for r in json.load(sys.stdin):
        if r.get("name") == sys.argv[1]:
            print(r.get("id")); break
except Exception:
    pass' "$RULESET_NAME")"
  case "$_id" in *[!0-9]*) _id="" ;; esac
  if [ -n "$_id" ]; then
    _out="$(gh api --method PUT "repos/$_r/rulesets/$_id" --input - < "$_GHA_TMP/ruleset.json" 2>"$_GHA_TMP/gh.err")"
  else
    _out="$(gh api --method POST "repos/$_r/rulesets" --input - < "$_GHA_TMP/ruleset.json" 2>"$_GHA_TMP/gh.err")"
  fi || { printf 'github-app: writing the ruleset to %s failed: %s\n' "$_r" "$(head -n 1 "$_GHA_TMP/gh.err")" >&2; return 1; }
  printf 'protected repo=%s ruleset=%s\n' "$_r" "$(printf '%s' "$_out" | python3 -I -c 'import json, sys
try:
    print(json.load(sys.stdin).get("id", ""))
except Exception:
    print("")' 2>/dev/null)"
}

_gha_protect() {
  local _r="" _all="" _yes=no _rc=0 _x
  while [ $# -gt 0 ]; do
    case "$1" in
      --repo) [ $# -ge 2 ] || _usage; _r="$2"; shift 2 ;;
      --all) _all=1; shift ;;
      --yes) _yes=yes; shift ;;
      *) _usage ;;
    esac
  done
  [ -z "$_r" ] || [ -z "$_all" ] || _usage
  command -v gh >/dev/null 2>&1 || _die "protect writes as you through gh: install it and sign in"
  if [ -n "$_all" ]; then
    _gha_all_repos
  else
    _gha_repo "$_r"
    printf '%s\n' "$_REPO" > "$_GHA_TMP/repos"
  fi
  while IFS= read -r _x <&3; do
    [ -n "$_x" ] || continue
    _gha_protect_one "$_x" "$_yes" || _rc=1
  done 3< "$_GHA_TMP/repos"
  return "$_rc"
}

_gha_doctor() {
  local _c _bot _scoped _n _status=ok _v
  [ $# -eq 0 ] || _usage
  _gha_repo ""
  _gha_state_read; _gha_load_key; _gha_jwt
  _c="$(_gha_curl GET "$API/app" "$_JWT")"
  [ "$_c" = 200 ] || _die "reading the app as itself answered HTTP $_c (wrong key or app id?)"
  _v="$(_jget "$_GHA_TMP/resp" slug)"
  case "$_v" in '' | *[!A-Za-z0-9_-]*) _die "GitHub answered no app slug" ;; esac
  _bot="$_v[bot]"
  printf 'bot=%s\n' "$_bot"
  _gha_installation "$_REPO"
  _gha_mint "$_INST" "${_REPO#*/}"
  _scoped="$_TOKEN"
  printf 'token=minted repo=%s\n' "$_REPO"
  _gha_mint "$_INST"
  _c="$(_gha_curl GET "$API/installation/repositories?per_page=1" "$_TOKEN")"
  _n="$(_jget "$_GHA_TMP/resp" total_count)"
  [ "$_c" = 200 ] || _n="unknown"
  printf 'installation=%s repositories=%s\n' "$_INST" "${_n:-unknown}"
  # A body that can create nothing: an empty name and an enforcement GitHub has no
  # such value for. An app with administration read gets 403 before validation.
  printf '{"name":"","enforcement":"talos-doctor-probe","rules":[]}\n' > "$_GHA_TMP/probe.json"
  _c="$(_gha_curl POST "$API/repos/$_REPO/rulesets" "$_scoped" "$_GHA_TMP/probe.json")"
  case "$_c" in
    403) printf 'ruleset_write=refused\n' ;;
    200 | 201 | 422) printf 'ruleset_write=allowed\n'; _status=fail
      printf 'github-app: the app may write rulesets: set its administration permission to read\n' >&2 ;;
    *) printf 'ruleset_write=unknown http=%s\n' "$_c"; [ "$_status" = fail ] || _status=warn ;;
  esac
  _v="$(cfg vcs.token_command)"
  case "$_v" in
    '') printf 'vcs.token_command=unset\n'; [ "$_status" = fail ] || _status=warn ;;
    *"github-app token"*) printf 'vcs.token_command=set\n' ;;
    *) printf 'vcs.token_command=other\n'; [ "$_status" = fail ] || _status=warn ;;
  esac
  if cfg markers.trusted_authors | grep -Fxq "$_bot"; then
    printf 'markers.trusted_authors=has-bot\n'
  else
    printf 'markers.trusted_authors=missing-bot\n'; [ "$_status" = fail ] || _status=warn
  fi
  _v="$(cfg issues.assignee)"
  case "$_v" in
    '' | self) printf 'issues.assignee=self\n'; [ "$_status" = fail ] || _status=warn ;;
    *) printf 'issues.assignee=set\n' ;;
  esac
  printf 'doctor=%s\n' "$_status"
  [ "$_status" != fail ]
}

_verb="${1:-}"
[ "$#" -eq 0 ] || shift
case "$_verb" in
  create) _gha_create "$@" ;;
  token) _gha_token "$@" ;;
  protect) _gha_protect "$@" ;;
  doctor) _gha_doctor "$@" ;;
  *) _usage ;;
esac
