#!/usr/bin/env bash
# observer.sh -- the Sentry Local example observer for Talos (#1341).
#
#   observer.sh start   [--url URL] [--match key=value]...
#   observer.sh collect [--url URL] [--match key=value]...
#   observer.sh stop    [--url URL]
#
# It only talks HTTP to the `sentry local` server, so it works the same
# whether the server runs natively (`npx sentry local`) or in Docker (one
# shared container published on 127.0.0.1:8969). --url defaults to
# $SENTRY_LOCAL_URL, else http://127.0.0.1:8969.
#
# --match keeps only events whose tags match; the value `issue` stands for
# $TALOS_ISSUE_NUMBER and `lane` for $TALOS_LANE. It is repeatable.
#
# start answers the server's root so an unreachable server is an observer
# error (under on_error), never "no findings". collect reads <url>/stream for
# a few seconds: a new SSE reader of a `sentry local` server gets the server's
# buffered envelopes again (checked 2026-12-10 against sentry-cli:4.8.0). It
# keeps error/fatal events and error-or-above logs that match, and maps them
# to the Talos collect schema. stop has nothing to close on a shared server.
set -u

verb="${1:-}"
shift 2>/dev/null || true
url="${SENTRY_LOCAL_URL:-http://127.0.0.1:8969}"
matches=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --url) url="${2:-}"; shift 2 ;;
    --match) matches+=("${2:-}"); shift 2 ;;
    *) echo "usage: observer.sh start|collect|stop [--url URL] [--match key=value]..." >&2; exit 2 ;;
  esac
done
url="${url%/}"

# Resolve the placeholders and hand the tags to python as one line each.
_resolved=""
for _m in ${matches[@]+"${matches[@]}"}; do
  _k="${_m%%=*}"
  _v="${_m#*=}"
  [ "$_v" = "issue" ] && _v="${TALOS_ISSUE_NUMBER:-}"
  [ "$_v" = "lane" ] && _v="${TALOS_LANE:-}"
  _resolved="${_resolved}${_k}=${_v}"$'\n'
done
export SENTRY_LOCAL_MATCHES="$_resolved"
export SENTRY_LOCAL_URL="$url"

case "$verb" in
  start)
    if ! curl -sf -o /dev/null -- "$url/"; then
      echo "sentry-local: $url does not answer" >&2
      exit 1
    fi
    ;;
  collect)
    # A few seconds of the stream; the caller's timeout_s bounds it anyway.
    curl -sN -m "${SENTRY_LOCAL_COLLECT_S:-3}" -- "$url/stream" 2>/dev/null | python3 -c '
import json, os, sys

url = os.environ["SENTRY_LOCAL_URL"]
matches = dict(m.split("=", 1) for m in os.environ.get("SENTRY_LOCAL_MATCHES", "").splitlines() if "=" in m)
LEVELS = {"error": "error", "fatal": "error", "warning": "warning", "warn": "warning", "info": "info"}
out = []


def tags(item):
    t = item.get("tags")
    if isinstance(t, dict):
        return t
    if isinstance(t, list):
        return dict(x.split("=", 1) for x in t if isinstance(x, str) and "=" in x)
    return {}


def keep(item):
    t = tags(item)
    return all(t.get(k) == v for k, v in matches.items())


def event_finding(ev):
    level = str(ev.get("level") or "error").lower()
    if level not in ("error", "fatal"):
        return None
    exc = (ev.get("exception") or {}).get("values") or []
    if exc:
        title = str(exc[-1].get("value") or exc[-1].get("type") or "error")
        frames = (exc[-1].get("stacktrace") or {}).get("frames") or []
        detail = "\n".join("%s:%s %s" % (f.get("filename", "?"), f.get("lineno", "?"), f.get("function", ""))
                          for f in frames[-3:])
    else:
        title = str(ev.get("message") or "error")
        detail = ""
    return {"id": str(ev.get("event_id") or title)[:200], "severity": "error",
            "title": title[:300], "detail": detail, "first_seen": ev.get("timestamp"),
            "link": url}


for line in sys.stdin:
    line = line.strip()
    if not line.startswith("data:"):
        continue
    try:
        item = json.loads(line[5:].strip())
    except ValueError:
        continue
    items = item if isinstance(item, list) else [item]
    for it in items:
        if not isinstance(it, dict):
            continue
        # An envelope item, or a plain event.
        ev = it if "event_id" in it or "message" in it else it.get("payload")
        if isinstance(ev, dict) and keep(ev):
            f = event_finding(ev)
            if f:
                out.append(f)
        elif it.get("type") == "log":
            level = str(it.get("level") or "").lower()
            if level in ("error", "fatal") and keep(it):
                out.append({"id": str(it.get("id") or it.get("message"))[:200],
                            "severity": "error", "title": str(it.get("message") or "log")[:300],
                            "detail": str(it.get("body") or ""), "link": url})

print(json.dumps({"findings": out}))
'
    ;;
  stop) : ;;
  *) echo "usage: observer.sh start|collect|stop [--url URL] [--match key=value]..." >&2; exit 2 ;;
esac
