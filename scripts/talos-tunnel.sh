#!/usr/bin/env bash
# talos-tunnel.sh -- `talos.sh tunnel`: the Cloudflare Tunnel in front of
# dashboard.remote (#1583), set up, checked and removed in one command each.
# It dispatches no stage, so it needs no runner CLI. It calls only cloudflared
# and curl, and writes only under ~/.cloudflared/ and the user-level Talos file
# (<TALOS_HOME>/talos.pipeline.json), the latter through the settings page's
# own checked, atomic write (talos_settings_save.py). Talos never runs sudo:
# installing cloudflared and its service is printed for the user to run.
#
# Usage (talos.sh tunnel passes its arguments through):
#   setup <hostname> --team <T> --aud <A> --email <E> [--email ...] [--port N]
#       exit 1 without cloudflared (install lines printed); exit 2 without
#       --aud (the Zero Trust steps printed, nothing written). Otherwise: login
#       when there is no ~/.cloudflared/cert.pem, create the tunnel
#       talos-<first hostname label> unless `tunnel list` holds it, route the
#       hostname to it, write ~/.cloudflared/config.yml (an earlier one kept as
#       config.yml.bak-<UTC stamp>), set dashboard.remote (port default 7411)
#       and, when unset, dashboard.port (7410) in the user file.
#   verify    one `verify <public|remote-jwt|remote-write|page|ingress|connected>
#             ok|FAIL <reason>` line per check; exit 1 on any FAIL. page asks the
#             local dashboard for its start page within 20 s. remote-write
#             passes on any non-2xx answer: the remote socket checks the Access
#             JWT before the method and path, so an unauthenticated POST is 403.
#             connected asks Cloudflare for the tunnel's connections: the edge
#             serves the Access login whether or not the tunnel is up.
#   remove    drop the hostname's rule from config.yml (with a backup) and
#             dashboard.remote from the user file, delete the tunnel setup
#             created, print what is left to delete by hand.
#   configured  exit 0 when dashboard.remote is set, 3 when unset, 1 when it
#             is invalid (talos.sh doctor's question).
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)" || exit 1
TALOS_HOME_DIR="${TALOS_HOME:-$HOME/.talos}"
USER_FILE="$TALOS_HOME_DIR/talos.pipeline.json"
CFD="$HOME/.cloudflared"
CFG="$CFD/config.yml"

_say() { printf 'tunnel: %s\n' "$*"; }
_usage() {
  printf 'usage: talos.sh tunnel setup <hostname> --team <T> --aud <A> --email <E> [--email ...] [--port N]\n' >&2
  printf '       talos.sh tunnel verify | remove\n' >&2
  exit 2
}

# _py <mode> [args...]: the Python half (stdlib, the settings modules).
_py() {
  python3 -I - "$SCRIPT_DIR" "$@" <<'TALOS_tunnelPyK3x9Lm2QvRw'
import json, os, re, shlex, subprocess, sys
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, sys.argv[1])
import talos_settings_save as save
import talos_ui_record
import talos_ui_remote

mode, args = sys.argv[2], sys.argv[3:]
HOST_RE = re.compile(r"(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}\Z")
HEADER = re.compile(r"# talos\.sh tunnel setup: (\S+) (\S+)\s*\Z")


def remote_of(data):
    return talos_ui_remote.config(data, talos_ui_record.configured_port(data))


def spans(lines):
    """The ingress list items of config.yml's lines, each a list of line numbers."""
    rules, ind, on = [], None, False
    for i, line in enumerate(lines):
        s = line.lstrip()
        n = len(line) - len(s)
        if not on:
            on = line.rstrip() == "ingress:"
            continue
        if s.startswith("- ") and (ind is None or n == ind):
            ind = n
            rules.append([i])
        elif s and not s.startswith("#") and n <= (ind or 0):
            break
        elif rules:
            rules[-1].append(i)
    return rules


def rules_of(text):
    lines = text.splitlines()
    return [[lines[i] for i in rule] for rule in spans(lines)]


def fields(rule):
    out = {}
    for line in rule:
        s = line.strip()
        s = s[2:] if s.startswith("- ") else s
        if ":" in s and not s.startswith("#"):
            key, value = s.split(":", 1)
            out.setdefault(key.strip(), value.strip().strip("'\""))
    return out


def read(path):
    data = save.read_bytes(path)
    return "" if data is None else data.decode("utf-8", "replace")


def ident(text, port):
    """(tunnel name, hostname) setup wrote, or of the rule serving the remote port."""
    for line in text.splitlines():
        found = HEADER.match(line)
        if found:
            return found.group(1), found.group(2)
    targets = {"http://127.0.0.1:%s" % port, "http://localhost:%s" % port}
    for rule in rules_of(text):
        f = fields(rule)
        if f.get("hostname") and f.get("service") in targets:
            return "talos-" + f["hostname"].split(".")[0], f["hostname"]
    return None, None


def write_user(path, change, live):
    current = save.read_bytes(path)
    data = save.parse(path, current)
    before = json.dumps(data)
    change(data)
    if json.dumps(data) == before:
        return 4  # nothing to write
    remote_of(data)
    payload = save.encode(data)
    save.check(path, payload, "", None)
    if live:
        save.check_no_run(["global"], path, None)
        if save.read_bytes(path) != current:
            save.refuse(409, "changed-on-disk", "%s: changed on disk, try again" % path)
        save.write_all([("global", path, payload)], {"global": 0o600})
    return 0


def main():
    if mode in ("check", "set"):
        path, host, port, team, aud, emails = args[0], args[1], args[2], args[3], args[4], args[5:]
        if not HOST_RE.match(host):
            raise ValueError("%s is not a hostname" % host)
        if not re.match(r"[A-Za-z0-9_-]+\Z", aud):
            raise ValueError("--aud must be the Access application's AUD tag")
        if not re.match(r"[0-9]{1,5}\Z", port):
            raise ValueError("--port must be an integer 1024-65535")

        def change(data):
            save.set_key(data, ["dashboard", "remote"], {"port": int(port), "team": team, "aud": aud, "emails": emails})
            if talos_ui_record.configured_port(data) is None:
                save.set_key(data, ["dashboard", "port"], 7410)
        write_user(path, change, mode == "set")
    elif mode == "unset":
        return write_user(args[0], lambda data: save.clear_key(data, ["dashboard", "remote"]), True)
    elif mode == "remote":
        remote = remote_of(save.parse(args[0], save.read_bytes(args[0])))
        if remote is None:
            return 3
        print(remote["port"], remote["team"], remote["aud"])
    elif mode == "tunnel-id":
        done = subprocess.run(["cloudflared", "tunnel", "list", "--output", "json"], stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, timeout=120)
        tunnels = json.loads(done.stdout.decode("utf-8") or "[]") if done.returncode == 0 else None
        if not isinstance(tunnels, list):
            raise ValueError("cloudflared tunnel list failed")
        for t in tunnels:
            if isinstance(t, dict) and t.get("name") == args[0] and t.get("id"):
                print(t["id"])
    elif mode == "connected":
        found = re.search(r"^tunnel:[ \t]*([^#\n]*)", read(args[0]), re.M)
        tunnel = found.group(1).strip().strip("'\"") if found else ""
        if not tunnel:
            print("no-tunnel")
            return 0
        try:
            done = subprocess.run(["cloudflared", "tunnel", "info", "--output", "json", tunnel],
                                  stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                  timeout=30)
            info = json.loads(done.stdout.decode("utf-8")) if done.returncode == 0 else None
        except (OSError, ValueError, subprocess.SubprocessError):
            info = None
        conns = (info.get("conns") or []) if isinstance(info, dict) else None
        print("unreadable" if not isinstance(conns, list) else "ok" if conns else "not-connected")
    elif mode == "record":
        live = talos_ui_record.read(talos_ui_record.path(args[0]))
        if live:
            print(live["port"], live["token"])
    elif mode == "launchd":
        # `cloudflared service install` leaves only the binary in ProgramArguments
        plist = "~/Library/LaunchAgents/com.cloudflare.cloudflared.plist"
        argv = json.dumps([args[0], "tunnel", "--no-autoupdate", "run"])
        print("  cloudflared service install\n"
              "  plutil -replace ProgramArguments -json %s %s\n"
              "  launchctl bootout gui/%d/com.cloudflare.cloudflared\n"
              "  launchctl bootstrap gui/%d %s" % (shlex.quote(argv), plist, os.getuid(), os.getuid(), plist))
    elif mode == "config":
        path, tid, name, host, port, team, aud = args
        creds = os.path.join(os.path.dirname(path), tid + ".json")
        if not re.match(r"[A-Za-z0-9._/-]+\Z", creds):
            creds = json.dumps(creds)
        text = ("# talos.sh tunnel setup: %s %s\ntunnel: %s\ncredentials-file: %s\ningress:\n"
                "  - hostname: %s\n    service: http://127.0.0.1:%s\n    originRequest:\n      access:\n"
                "        required: true\n        teamName: %s\n        audTag:\n          - %s\n"
                "  - service: http_status:404\n") % (name, host, tid, creds, host, port, team, aud)
        save.write_all([("config", path, text.encode("utf-8"))], {"config": 0o644})
    elif mode == "ident":
        name, host = ident(read(args[0]), args[1])
        if host:
            print(name, host)
    elif mode == "ingress":
        path, host, port, team, aud = args
        if not os.path.isfile(path):
            print("no-config")
            return 0
        rules = rules_of(read(path))
        mine = [r for r in rules if fields(r).get("hostname") == host]
        f = fields(mine[0]) if mine else {}
        last = fields(rules[-1]) if rules else {}
        reason = ("no-rule" if not mine else "access-not-required" if f.get("required") != "true"
                  else "team-mismatch" if f.get("teamName") != team
                  else "aud-mismatch" if aud not in re.findall(r"[A-Za-z0-9_-]+", " ".join(mine[0]))
                  else "service-not-remote-port" if f.get("service") not in (
                      "http://127.0.0.1:%s" % port, "http://localhost:%s" % port)
                  else "no-catch-all" if "hostname" in last or last.get("service") != "http_status:404" else "ok")
        print(reason)
    elif mode in ("drop", "forget"):
        # drop takes the hostname's rule out but keeps the header, the only
        # record of the tunnel left, until forget: a remove that fails after
        # drop can then be run again.
        path, name, host = args
        lines = read(path).splitlines()
        gone = {i for rule in spans(lines) if fields([lines[j] for j in rule]).get("hostname") == host
                for i in rule} if mode == "drop" else set()
        keep = [l for i, l in enumerate(lines) if i not in gone and not HEADER.match(l)]
        if mode == "drop":
            keep.insert(0, "# talos.sh tunnel setup: %s %s" % (name, host))
        save.write_all([("config", path, ("\n".join(keep) + "\n").encode("utf-8"))], {"config": 0o644})
    return 0


try:
    sys.exit(main())
except save.Refused as refused:
    for error in refused.body["errors"]:
        print("tunnel: %s" % error["message"], file=sys.stderr)
except (ValueError, OSError, subprocess.SubprocessError) as error:
    print("tunnel: %s" % error, file=sys.stderr)
sys.exit(1)
TALOS_tunnelPyK3x9Lm2QvRw
}

# _backup FILE: copy FILE to FILE.bak-<UTC stamp> (a .<n> suffix on a clash).
_backup() {
  [ -f "$1" ] || return 0
  local _b _t _n=1
  _b="$1.bak-$(date -u +%Y%m%dT%H%M%SZ)"
  _t="$_b"
  while [ -e "$_t" ]; do _t="$_b.$_n"; _n=$((_n + 1)); done
  cp -p "$1" "$_t" || { _say "could not back up $1"; return 1; }
  _say "kept the earlier $(basename "$1") as $_t"
}

_setup() {
  local _host="" _team="" _aud="" _port=7411 _emails="" _ne=0 _name _id _bin
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --team) [ "$#" -ge 2 ] || _usage; _team="$2"; shift 2 ;;
      --aud) [ "$#" -ge 2 ] || _usage; _aud="$2"; shift 2 ;;
      --email) [ "$#" -ge 2 ] || _usage; _emails="$_emails $2"; _ne=$((_ne + 1)); shift 2 ;;
      --port) [ "$#" -ge 2 ] || _usage; _port="$2"; shift 2 ;;
      -*) _usage ;;
      *) [ -z "$_host" ] || _usage; _host="$1"; shift ;;
    esac
  done
  { [ -n "$_host" ] && [ -n "$_team" ] && [ "$_ne" -gt 0 ]; } || _usage
  case "$_emails" in *[$'\t\n']*) _usage ;; esac
  if ! command -v cloudflared >/dev/null 2>&1; then
    _say "cloudflared is not on PATH; install it, then run setup again:"
    printf '  brew install cloudflared            (macOS, Homebrew)\n'
    printf '  sudo apt-get install cloudflared    (Debian/Ubuntu, after adding https://pkg.cloudflare.com)\n'
    exit 1
  fi
  if [ -z "$_aud" ]; then
    _say "no --aud: create the Access application first, then run setup again with its AUD tag. Nothing was written."
    printf '  1. Cloudflare dashboard: Zero Trust > Access > Applications > Add an application > Self-hosted.\n'
    printf '  2. Application domain: %s. Add an Allow policy for:%s\n' "$_host" "$_emails"
    printf '  3. Save, then copy the Application Audience (AUD) Tag from its Overview tab.\n'
    printf '  4. talos.sh tunnel setup %s --team %s --aud <AUD tag>' "$_host" "$_team"
    printf ' --email %s' $_emails
    printf '\n  (%s is your team: <team>.cloudflareaccess.com under Zero Trust > Settings.)\n' "$_team"
    exit 2
  fi
  command -v python3 >/dev/null 2>&1 || { _say "python3 not found"; exit 1; }
  # shellcheck disable=SC2086 # one word per address, checked above
  _py check "$USER_FILE" "$_host" "$_port" "$_team" "$_aud" $_emails || exit 1
  _name="talos-${_host%%.*}"
  if [ ! -f "$CFD/cert.pem" ]; then
    cloudflared tunnel login </dev/null || { _say "cloudflared tunnel login failed"; exit 1; }
    [ -f "$CFD/cert.pem" ] || { _say "no $CFD/cert.pem after login"; exit 1; }
  fi
  _id="$(_py tunnel-id "$_name")" || exit 1
  if [ -z "$_id" ]; then
    cloudflared tunnel create "$_name" </dev/null || { _say "cloudflared tunnel create $_name failed"; exit 1; }
    _id="$(_py tunnel-id "$_name")" || exit 1
    [ -n "$_id" ] || { _say "tunnel $_name not listed after create"; exit 1; }
  fi
  cloudflared tunnel route dns "$_name" "$_host" </dev/null || { _say "cloudflared tunnel route dns failed"; exit 1; }
  _backup "$CFG" || exit 1
  _py config "$CFG" "$_id" "$_name" "$_host" "$_port" "$_team" "$_aud" || exit 1
  # shellcheck disable=SC2086
  _py set "$USER_FILE" "$_host" "$_port" "$_team" "$_aud" $_emails || exit 1
  _say "wrote $CFG (tunnel $_name, $_host to 127.0.0.1:$_port behind Access) and dashboard.remote in $USER_FILE"
  printf 'Next, run these yourself (Talos never runs sudo):\n'
  if [ "$(uname -s)" = Darwin ]; then
    _bin="$(command -v cloudflared)"
    case "$_bin" in /*) ;; *) _bin="$PWD/$_bin" ;; esac
    _py launchd "$_bin" || exit 1
  else
    printf '  sudo cloudflared service install\n'
  fi
  printf '  talos.sh ui --stop, then talos.sh ui (or restart its service) so the dashboard opens port %s\n' "$_port"
  printf '  talos.sh tunnel verify\n'
}

# _code ARGS...: "<http code> <redirect url>" of one curl request, never retried.
_code() { curl -s -o /dev/null --max-time 20 -w '%{http_code} %{redirect_url}' "$@" 2>/dev/null; }

_verify() {
  local _r _port _team _aud _host="" _c _u _rc=0 _line
  [ "$#" -eq 0 ] || _usage
  command -v python3 >/dev/null 2>&1 || { _say "python3 not found"; exit 1; }
  _r="$(_py remote "$USER_FILE")"
  case $? in
    0) ;;
    3) _say "dashboard.remote is not set in $USER_FILE (talos.sh tunnel setup sets it)"; exit 1 ;;
    *) exit 1 ;;
  esac
  read -r _port _team _aud <<< "$_r"
  _r="$(_py ident "$CFG" "$_port" 2>/dev/null)" && _host="${_r#* }"
  # public: an unauthenticated request must meet Access, never the page.
  if [ -z "$_host" ]; then _line="FAIL no-hostname"
  else
    read -r _c _u <<< "$(_code "https://$_host/")"
    _u="${_u#https://}"; _u="${_u%%/*}"
    case "$_c:$_u" in
      200:*) _line="FAIL public-without-login" ;;
      403:*|30[1278]:*.cloudflareaccess.com) _line=ok ;;
      30?:*) _line="FAIL redirect-not-access" ;;
      000:*|:*) _line="FAIL unreachable" ;;
      *) _line="FAIL unexpected-$_c" ;;
    esac
  fi
  printf 'verify public %s\n' "$_line"; [ "$_line" = ok ] || _rc=1
  # remote-jwt: the remote socket answers 403 to a request with no JWT.
  read -r _c _u <<< "$(_code --noproxy '*' "http://127.0.0.1:$_port/")"
  case "$_c" in
    403) _line=ok ;; 000|"") _line="FAIL not-listening" ;; 2??) _line="FAIL served-without-jwt" ;;
    *) _line="FAIL unexpected-$_c" ;;
  esac
  printf 'verify remote-jwt %s\n' "$_line"; [ "$_line" = ok ] || _rc=1
  # remote-write: no write is ever accepted (403 from the gate or 404 past it).
  read -r _c _u <<< "$(_code --noproxy '*' -X POST --data '' "http://127.0.0.1:$_port/save")"
  case "$_c" in
    000|"") _line="FAIL not-listening" ;; 2??) _line="FAIL write-accepted" ;; *) _line=ok ;;
  esac
  printf 'verify remote-write %s\n' "$_line"; [ "$_line" = ok ] || _rc=1
  # page: the dashboard serves one in time. A request refused at the gate reads
  # no file, so the checks above pass while every page hangs (#1705). The token
  # goes to curl on stdin, never in an argument.
  _r="$(_py record "$TALOS_HOME_DIR")"
  if [ -z "$_r" ]; then _line="FAIL not-running"
  else
    read -r _c _u <<< "$(printf 'header = "Cookie: talos_settings=%s"\n' "${_r#* }" \
      | _code --noproxy '*' -K - "http://127.0.0.1:${_r%% *}/")"
    case "$_c" in 200) _line=ok ;; 000|"") _line="FAIL no-answer" ;; *) _line="FAIL unexpected-$_c" ;; esac
  fi
  if [ "$_line" != ok ]; then
    if [ "$(uname -s)" = Darwin ]; then _u="launchctl kickstart -k gui/$(id -u)/dev.talos.ui"
    else _u="systemctl --user restart talos-ui.service"; fi
    _line="$_line: restart the dashboard service ($_u)"
    _rc=1
  fi
  printf 'verify page %s\n' "$_line"
  # ingress: access.required for the hostname, then the 404 catch-all.
  _line="$(_py ingress "$CFG" "${_host:-none}" "$_port" "$_team" "$_aud")" || _line=unreadable
  [ "$_line" = ok ] || _line="FAIL $_line"
  printf 'verify ingress %s\n' "$_line"; [ "$_line" = ok ] || _rc=1
  # connected: at least one connection from this tunnel to Cloudflare.
  _line="$(_py connected "$CFG")" || _line=unreadable
  [ "$_line" = ok ] || _line="FAIL $_line"
  printf 'verify connected %s\n' "$_line"; [ "$_line" = ok ] || _rc=1
  return "$_rc"
}

_remove() {
  local _r _port="" _name="" _host="" _rc=0 _id _gone=0
  [ "$#" -eq 0 ] || _usage
  command -v python3 >/dev/null 2>&1 || { _say "python3 not found"; exit 1; }
  _r="$(_py remote "$USER_FILE" 2>/dev/null)" && _port="${_r%% *}"
  _r="$(_py ident "$CFG" "${_port:-0}" 2>/dev/null)" && { _name="${_r%% *}"; _host="${_r#* }"; }
  if [ -n "$_host" ]; then
    _backup "$CFG" || exit 1
    _py drop "$CFG" "$_name" "$_host" || exit 1
    _say "$CFG no longer holds the $_host rule"
  else
    _say "no rule of talos.sh tunnel setup in $CFG"
  fi
  _py unset "$USER_FILE"
  case $? in
    0) _say "removed dashboard.remote from $USER_FILE" ;;
    4) _say "dashboard.remote is not set in $USER_FILE" ;;
    *) exit 1 ;;
  esac
  if [ -n "$_name" ] && command -v cloudflared >/dev/null 2>&1; then
    if cloudflared tunnel delete "$_name" </dev/null; then _gone=1; _say "deleted tunnel $_name"
    elif _id="$(_py tunnel-id "$_name")" && [ -z "$_id" ]; then _gone=1; _say "tunnel $_name is already deleted"
    else
      _rc=1
      _say "cloudflared tunnel delete $_name failed: stop the cloudflared service, then run talos.sh tunnel remove again"
    fi
  elif [ -n "$_name" ]; then
    _rc=1; _say "cloudflared is not on PATH: install it, then run talos.sh tunnel remove again"
  fi
  if [ "$_gone" -eq 1 ]; then _py forget "$CFG" "$_name" "$_host" || _rc=1; fi
  printf 'Left to delete by hand:\n'
  printf '  the DNS record %s (Cloudflare dashboard > DNS)\n' "${_host:-of the tunnel}"
  printf '  the Access application (Zero Trust > Access > Applications)\n'
  printf '  the cloudflared service: sudo cloudflared service uninstall (macOS: cloudflared service uninstall)\n'
  printf '  then restart talos.sh ui so the remote port closes\n'
  return "$_rc"
}

_configured() {
  command -v python3 >/dev/null 2>&1 || { _say "python3 not found"; exit 1; }
  _py remote "$USER_FILE" >/dev/null
}

case "${1:-}" in
  setup) shift; _setup "$@" ;;
  verify) shift; _verify "$@" ;;
  remove) shift; _remove "$@" ;;
  configured) _configured ;;
  *) _usage ;;
esac
