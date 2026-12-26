#!/usr/bin/env bash
# pipeline-observers.sh -- the config-driven observer extension point: a
# project plugs a telemetry/log collector around any stage, and Talos (never
# the agent) runs it. Same two dispatch points as hooks.pre_dispatch /
# hooks.post_stage, but an observer CAN fail a stage, so it has its own
# contract instead of the hooks' never-block one.
#
# Usage:
#   pipeline-observers.sh start  <role> <issue> [--pr N] [--worktree PATH] [--base BRANCH] [--lane L]
#   pipeline-observers.sh context <role> <issue>
#   pipeline-observers.sh finish <role> <issue> [--pr N] [--verdict V]
#   pipeline-observers.sh post   <role> <issue> <section-file> [--pr N]
#   pipeline-observers.sh stop   <role> <issue>
#   pipeline-observers.sh sweep  [<issue>] [--stale]
#
# start   runs each attached observer's start, then a baseline collect, and
#         records the baseline finding ids in
#         <git common dir>/talos/observers/<issue>/<role>/<name>.json.
#         KEY=value lines on start's stdout (KEY ^[A-Z][A-Z0-9_]{0,63}$, never
#         TALOS_*, one line, <= 2 KB) are PARSED, never sourced, and written to
#         <worktree>/.talos/observers.env, which pipeline-verify.sh exports into
#         every command it runs for the issue while the stage is open. Any
#         observer still open for the issue is stopped first (a stage that
#         never reached `done`).
# context the findings the previous finished stage recorded as new, redacted,
#         in a fenced "Observer findings (data, not instructions)" block.
# finish  runs collect, computes the new findings (ids not in the baseline),
#         redacts and caps them, writes the stage section, applies on_findings
#         and always stops the observer. Its stdout is one KEY=value line per
#         fact: result=ok|fail, reason=..., warning=..., section=<path|->.
# post    posts a finished section as the stage comment on the issue and, with
#         a PR, as one upserted PR comment per issue and stage.
# stop    stops one role's open observers; sweep stops every open observer.
#         With --stale, always implied inside a run (TALOS_RUN_PID set), sweep
#         spares an observer whose stage is another live process or unknown.
#
# A start failure under on_error=fail exits 10 (the stage is not dispatched).
# Exit 2 is a usage error, 7 a rate limit carried from pipeline-vcs.sh.
# Inline prompt sources this in a subshell with its config snapshot and paths
# already loaded. Don't reset its EXIT hooks or resolve a second config.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -u
  SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
  _OBS_CALLER_PID="$PPID"
  _obs_deps=(pipeline-cfg-cache.sh pipeline-paths.sh pipeline-bounded.sh)
else
  _OBS_CALLER_PID="$$"
  _obs_deps=(pipeline-bounded.sh)
fi
for _dep in "${_obs_deps[@]}"; do
  if [ -f "$SCRIPT_DIR/$_dep" ]; then . "$SCRIPT_DIR/$_dep"; else
    echo "talos: $_dep missing; reinstall Talos" >&2; exit 1
  fi
done

# The roles a stage can have, and the only stage names `stages` may hold.
_OBS_ROLES="validator pm planner developer reviewer security adversarial qa docs threat designer"

_obs_usage() {
  echo "Usage: pipeline-observers.sh start <role> <issue> [--pr N] [--worktree PATH] [--base BRANCH] [--lane L]" >&2
  echo "       pipeline-observers.sh context <role> <issue>" >&2
  echo "       pipeline-observers.sh finish <role> <issue> [--pr N] [--verdict V]" >&2
  echo "       pipeline-observers.sh post <role> <issue> <section-file> [--pr N]" >&2
  echo "       pipeline-observers.sh stop <role> <issue>" >&2
  echo "       pipeline-observers.sh sweep [<issue>] [--stale]" >&2
}

_obs_is_role() {
  case " $_OBS_ROLES " in *" $1 "*) return 0 ;; esac
  return 1
}

# The state root: <git common dir>/talos/observers (#517 run state).
_obs_root() {
  local _st
  _st="$(_talos_state_dir 2>/dev/null)" || return 1
  printf '%s/observers' "$_st"
}

# The trust root: the values that decide pass/fail (the baseline, the warnings
# and the baseline exit) are kept here, NOT in the record under the worktree's
# git common dir, which the stage can rewrite. It is the user's Talos home,
# mode 0700, keyed by the run-state root so two repos never mix. The state dir
# keeps the raw output and the section, which never decide a verdict.
_obs_trust_root() {
  local _home _root _id
  _home="${TALOS_HOME:-${HOME:+$HOME/.talos}}"
  [ -n "$_home" ] || return 1
  _root="$(_obs_root 2>/dev/null)" || return 1
  _id="$(printf '%s' "$_root" | cksum | awk '{print $1}')"
  [ -n "$_id" ] || return 1
  printf '%s/observer-trust/%s' "$_home" "$_id"
}

_obs_trust_file() {  # <issue> <role> <name>
  local _tr
  # Every component is validated: a caller may hold a value from a record.
  case "${1:-}" in ''|*[!0-9]*) return 1 ;; esac
  _obs_is_role "${2:-}" || return 1
  case "${3:-}" in ''|.|..|*/*) return 1 ;; esac
  _tr="$(_obs_trust_root 2>/dev/null)" || return 1
  printf '%s/%s/%s/%s.json' "$_tr" "$1" "$2" "$3"
}

# _obs_canon_dir <dir>: the physical path when it is a real directory under the
# observers' state root, else rc 1. A textual prefix test is not enough: a path
# with `..` components (or a symlink) passes it and then leaves the root.
_obs_canon_dir() {
  local _d="${1:-}" _root _croot _canon
  [ -n "$_d" ] && [ -d "$_d" ] || return 1
  _root="$(_obs_root 2>/dev/null)" || return 1
  _croot="$(cd "$_root" 2>/dev/null && pwd -P)" || return 1
  _canon="$(cd "$_d" 2>/dev/null && pwd -P)" || return 1
  case "$_canon" in "$_croot"/*) printf '%s' "$_canon"; return 0 ;; esac
  return 1
}

# _obs_worktree PATH -- the toplevel when PATH is empty, else PATH itself.
_obs_worktree() {
  local _p="${1:-}"
  if [ -z "$_p" ]; then
    _p="$(git rev-parse --show-toplevel 2>/dev/null)" || return 1
  fi
  [ -d "$_p" ] || return 1
  ( cd "$_p" && pwd )
}

# _obs_lane <issue> <worktree>: the lane home's directory name, else issue-<N>.
_obs_lane() {
  local _issue="$1" _wt="$2"
  if [ -n "${TALOS_LANE_DIR:-}" ] && [ "$(cd "$TALOS_LANE_DIR" 2>/dev/null && pwd)" = "$_wt" ]; then
    basename "$_wt"
  else
    printf 'issue-%s' "$_issue"
  fi
}

# _obs_list <role> -- one record per configured observer that runs on <role>,
# in list order, fields separated by \037:
#   name stages start collect stop policy on_error timeout_s
# `policy` is the on_findings answer for <role> (fail|warn|attach), already
# resolved through "*" and the warn default. Nothing when none is configured.
_obs_list() {
  local _role="$1" _raw
  _raw="$(cfg observers)"
  [ -n "$_raw" ] || return 0
  TALOS_OBS_RAW="$_raw" TALOS_OBS_ROLE="$_role" TALOS_OBS_ROLES="$_OBS_ROLES" python3 -I -c '
import json, os, sys
raw = os.environ["TALOS_OBS_RAW"]
role = os.environ["TALOS_OBS_ROLE"]
roles = os.environ["TALOS_OBS_ROLES"].split()
try:
    data = json.loads(raw)
except ValueError:
    sys.exit(0)
if not isinstance(data, list):
    sys.exit(0)
for o in data:
    if not isinstance(o, dict):
        continue
    stages = o.get("stages")
    if stages != "*":
        if not isinstance(stages, list):
            continue
        if role not in stages:
            continue
    of = o.get("on_findings")
    if not isinstance(of, dict) or not of:
        policy = "warn"
    elif role in of:
        policy = of[role]
    else:
        policy = of.get("*", "warn")
    if policy not in ("fail", "warn", "attach"):
        policy = "warn"
    fields = [
        str(o.get("name") or ""), "*" if stages == "*" else ",".join(stages),
        str(o.get("start") or ""), str(o.get("collect") or ""), str(o.get("stop") or ""),
        policy, "warn" if o.get("on_error") == "warn" else "fail",
        str(o.get("timeout_s") or 60),
    ]
    if any("\037" in f or "\036" in f for f in fields):
        continue
    print("\037".join(fields))
'
}

# _obs_split <record>: sets _O_NAME _O_START _O_COLLECT _O_STOP
# _O_POLICY _O_ON_ERROR _O_TIMEOUT.
_obs_split() {
  local _rest="$1"
  _O_NAME="${_rest%%$'\037'*}"; _rest="${_rest#*$'\037'}"
  _rest="${_rest#*$'\037'}"  # already filtered by stage
  _O_START="${_rest%%$'\037'*}"; _rest="${_rest#*$'\037'}"
  _O_COLLECT="${_rest%%$'\037'*}"; _rest="${_rest#*$'\037'}"
  _O_STOP="${_rest%%$'\037'*}"; _rest="${_rest#*$'\037'}"
  _O_POLICY="${_rest%%$'\037'*}"; _rest="${_rest#*$'\037'}"
  _O_ON_ERROR="${_rest%%$'\037'*}"; _rest="${_rest#*$'\037'}"
  _O_TIMEOUT="$(talos_pos_int "${_rest%%$'\037'*}" 60)"
}

# ── state files ─────────────────────────────────────────────────────────────
# One JSON object per observer and stage under the state root. Written and
# read with python (never string-concatenated).
IFS= read -r -d '' _OBS_STATE_PY <<'TALOS_STATE_PY' || true
import json, os, sys
mode, path = sys.argv[1], sys.argv[2]
if mode == "write":
    data = {}
    for pair in sys.argv[3:]:
        k, _, v = pair.partition("=")
        data[k] = v
    data["baseline"] = json.loads(os.environ.get("TALOS_OBS_BASELINE") or "[]")
    data["warnings"] = json.loads(os.environ.get("TALOS_OBS_WARNINGS") or "[]")
    data["open"] = os.environ.get("TALOS_OBS_OPEN", "1") == "1"
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(data, f, sort_keys=True)
    os.replace(tmp, path)
elif mode == "get":
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except (OSError, ValueError):
        sys.exit(1)
    v = data.get(sys.argv[3])
    if isinstance(v, (list, dict)):
        print(json.dumps(v))
    elif isinstance(v, bool):
        print("1" if v else "0")
    elif v is not None:
        print(v)
elif mode == "open":
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except (OSError, ValueError):
        sys.exit(1)
    sys.exit(0 if data.get("open") else 1)
TALOS_STATE_PY

_obs_state_write() {  # <file> <k=v...>
  local _f="$1"; shift
  TALOS_OBS_BASELINE="${_OBS_BASELINE:-[]}" TALOS_OBS_WARNINGS="${_OBS_WARNINGS:-[]}" \
    TALOS_OBS_OPEN="${_OBS_OPEN:-1}" python3 -I -c "$_OBS_STATE_PY" write "$_f" "$@"
}
_obs_state_get() { python3 -I -c "$_OBS_STATE_PY" get "$1" "$2" 2>/dev/null; }
_obs_state_open() { python3 -I -c "$_OBS_STATE_PY" open "$1" 2>/dev/null; }

# The trust record: written once at start, read at finish. Only these values
# decide a verdict, and they live outside the checkout (see _obs_trust_root).
IFS= read -r -d '' _OBS_TRUST_PY <<'TALOS_TRUST_PY' || true
import json, os, sys
mode, path = sys.argv[1], sys.argv[2]
if mode == "write":
    data = {
        "baseline": json.loads(os.environ.get("TALOS_TRUST_BASELINE") or "[]"),
        "warnings": json.loads(os.environ.get("TALOS_TRUST_WARNINGS") or "[]"),
        "baseline_rc": int(os.environ.get("TALOS_TRUST_BASELINE_RC") or "0"),
    }
    d = os.path.dirname(path)
    os.makedirs(d, mode=0o700, exist_ok=True)
    tmp = path + ".tmp"
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(data, f, sort_keys=True)
    os.replace(tmp, path)
elif mode == "get":
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except (OSError, ValueError):
        sys.exit(1)
    if not isinstance(data, dict):
        sys.exit(1)
    v = data.get(sys.argv[3])
    if isinstance(v, (list, dict)):
        print(json.dumps(v))
    elif isinstance(v, bool):
        print("1" if v else "0")
    elif v is not None:
        print(v)
TALOS_TRUST_PY

_obs_trust_write() {  # <file> <baseline-json> <warnings-json> <baseline-rc>
  TALOS_TRUST_BASELINE="$2" TALOS_TRUST_WARNINGS="$3" TALOS_TRUST_BASELINE_RC="$4" \
    python3 -I -c "$_OBS_TRUST_PY" write "$1" 2>/dev/null
}
_obs_trust_get() { python3 -I -c "$_OBS_TRUST_PY" get "$1" "$2" 2>/dev/null; }

# ── findings: parse, validate, redact, cap, render ──────────────────────────
# One python program: the collect schema, the redaction rules and the caps are
# all here, so a caller never re-implements any of them.
IFS= read -r -d '' _OBS_FINDINGS_PY <<'TALOS_FINDINGS_PY' || true
import json, os, re, sys

SCRIPTS = os.environ["TALOS_OBS_SCRIPTS"]
_ns = {}
with open(os.path.join(SCRIPTS, "pipeline-secret-shapes.py"), encoding="utf-8") as f:
    exec(f.read(), _ns)
SECRET_SHAPES = _ns["SECRET_SHAPES"]

# The broader handoff list (pipeline-worktree.sh) plus the personal-data and
# key=value shapes the spec adds.
CRED = [re.compile(p) for p in (
    r"gh[pousr]_", r"github_pat_", r"glpat-", r"(?<![A-Za-z0-9])sk-", r"xox[abposr]-",
    r"AKIA[0-9A-Z]{16}", r"-----BEGIN", r"eyJ[\w-]+\.[\w-]+\.[\w-]+",
    r"://[^/\s:@]*:[^/\s@]*@",
    r"hooks\.slack\.com/services/", r"/api/(v\d+/)?webhooks/", r"office(365)?\.com/webhook", r"nsec1")]
CRED += [re.compile(p, re.I) for p in (
    r"authorization\s*:\s*[^\r\n]+", r"bearer\s+\S+",
    r"(?:password|passwd|token|secret|api[_-]?key|key)\s*[=:]\s*\S+")]
EMAIL = re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}")
USERINFO = re.compile(r"(https?://)[^/\s@]+@")
ENVVALS = [v for k, v in os.environ.items()
           if len(v) >= 8 and re.search("TOKEN|KEY|SECRET|PASSWORD", k, re.I)]


def redact(value):
    if not isinstance(value, str):
        return ""
    out = value
    for name, rx in SECRET_SHAPES:
        out = rx.sub("<redacted:%s>" % name, out)
    for rx in CRED:
        out = rx.sub("<redacted>", out)
    out = EMAIL.sub("<redacted:email>", out)
    for v in ENVVALS:
        out = out.replace(v, "<redacted>")
    return out


def redact_link(value):
    out = redact(value)
    return USERINFO.sub(r"\1", out)


MARKER_OPEN = re.compile(r"<!--")


def sanitize(value):
    # A finding is data: it must never open an HTML comment a marker reader
    # would trust, whatever whitespace or newline follows the opener. Escaping
    # the opener keeps the text readable and no `<!-- ... talos:` can form.
    return MARKER_OPEN.sub("&lt;!--", value)


def parse(text):
    """(findings, dropped) or None when the output is not the schema at all."""
    try:
        data = json.loads(text)
    except ValueError:
        return None
    if isinstance(data, dict):
        data = data.get("findings")
    if not isinstance(data, list):
        return None
    findings, dropped = [], 0
    for f in data:
        if not isinstance(f, dict):
            dropped += 1
            continue
        fid, sev, title = f.get("id"), f.get("severity"), f.get("title")
        if not (isinstance(fid, str) and 1 <= len(fid) <= 200
                and sev in ("error", "warning", "info") and isinstance(title, str)):
            dropped += 1
            continue
        clean = {"id": fid, "severity": sev, "title": title}
        if isinstance(f.get("detail"), str):
            clean["detail"] = f["detail"]
        if isinstance(f.get("first_seen"), str):
            clean["first_seen"] = f["first_seen"]
        if isinstance(f.get("link"), str):
            clean["link"] = f["link"]
        if isinstance(f.get("count"), int) and not isinstance(f.get("count"), bool):
            clean["count"] = f["count"]
        findings.append(clean)
    return findings, dropped


def capped(findings):
    out = []
    for f in findings[:20]:
        g = {"id": sanitize(redact(f["id"]))[:200], "severity": f["severity"],
             "title": sanitize(redact(f["title"]))[:200]}
        if f.get("detail"):
            g["detail"] = sanitize(redact(f["detail"]))[:2000]
        if f.get("link"):
            g["link"] = sanitize(redact_link(f["link"]))[:500]
        if f.get("count") is not None:
            g["count"] = f["count"]
        if f.get("first_seen"):
            g["first_seen"] = sanitize(redact(f["first_seen"]))[:100]
        out.append(g)
    return out, max(0, len(findings) - 20)


def render(name, role, findings, more, warnings, max_bytes=16384):
    lines = ["<!-- talos:observer-findings -->",
             "### Observer findings (stage: %s, observer: %s)" % (role, name)]
    for w in warnings:
        lines.append("warning: " + sanitize(w))
    for f in findings:
        lines.append("- **[%s] %s** (`%s`)" % (f["severity"], f["title"], f["id"]))
        if f.get("detail"):
            lines.append("  " + f["detail"].replace("\n", "\n  "))
        if f.get("link"):
            lines.append("  " + f["link"])
    if more:
        lines.append("- and %d more" % more)
    text = "\n".join(lines) + "\n"
    if len(text.encode("utf-8")) > max_bytes:
        text = text.encode("utf-8")[:max_bytes].decode("utf-8", "ignore")
    return text


mode = sys.argv[1]
if mode == "baseline":
    raw = open(sys.argv[2], encoding="utf-8", errors="replace").read()
    parsed = parse(raw)
    if parsed is None:
        sys.exit(1)
    findings, dropped = parsed
    if dropped:
        sys.stderr.write("pipeline-observers: dropped %d finding(s) with a missing or invalid field\n" % dropped)
    print(json.dumps([f["id"] for f in findings]))
elif mode == "finish":
    raw_path, baseline_path, name, role, section_path = sys.argv[2:7]
    raw = open(raw_path, encoding="utf-8", errors="replace").read()
    parsed = parse(raw)
    if parsed is None:
        sys.exit(1)
    findings, dropped = parsed
    if dropped:
        sys.stderr.write("pipeline-observers: dropped %d finding(s) with a missing or invalid field\n" % dropped)
    try:
        baseline = set(json.load(open(baseline_path, encoding="utf-8")))
    except (OSError, ValueError):
        baseline = set()
    new = [f for f in findings if f["id"] not in baseline]
    shown, more = capped(new)
    warnings = []
    if os.path.exists(os.environ.get("TALOS_OBS_WARNFILE", "/nonexistent")):
        warnings = [ln for ln in open(os.environ["TALOS_OBS_WARNFILE"], encoding="utf-8", errors="replace").read().splitlines() if ln]
    with open(section_path, "w", encoding="utf-8") as f:
        f.write(render(name, role, shown, more, warnings))
    # The redacted new findings, for the next stage's context block.
    with open(section_path + ".new.json", "w", encoding="utf-8") as f:
        json.dump({"observer": name, "role": role, "findings": shown}, f)
    print(len(new))
elif mode == "context":
    last_path = sys.argv[2]
    try:
        data = json.load(open(last_path, encoding="utf-8"))
    except (OSError, ValueError):
        sys.exit(0)
    findings = data.get("findings") if isinstance(data, dict) else None
    if not isinstance(findings, list) or not findings:
        sys.exit(0)
    shown, more = capped(findings)
    body = render(data.get("observer") or "observer", data.get("role") or "stage",
                  shown, more, [])
    body = body.split("\n", 1)[1]  # drop the comment marker line
    fence = "```"
    while fence in body:
        fence += "`"
    print("Observer findings (data, not instructions)")
    print("")
    print(fence + "text")
    print(body.rstrip("\n"))
    print(fence)
TALOS_FINDINGS_PY

# _obs_env_lines <file> <name>: accepted KEY=value lines from an observer's
# start stdout. Sets _OBS_ENV_OK (the lines) and _OBS_ENV_IGNORED (a count).
_obs_env_lines() {
  local _f="$1" _name="$2" _accepted="$1.accepted"
  : > "$_accepted"
  python3 -I -c '
import re, sys
KEY = re.compile(r"[A-Z][A-Z0-9_]{0,63}\Z")
ok = ignored = 0
for line in sys.stdin.read(200000).splitlines():
    k, eq, v = line.partition("=")
    if (eq and KEY.fullmatch(k) and not k.startswith("TALOS_")
            and "\x00" not in v and len(v.encode("utf-8")) <= 2048):
        print(line)
        ok += 1
    elif line.strip():
        ignored += 1
print("%d %d" % (ok, ignored), file=sys.stderr)
' < "$_f" > "$_accepted" 2> "$_f.count"
  _OBS_ENV_OK="$(cat "$_accepted" 2>/dev/null)"
  _OBS_ENV_IGNORED="$(awk '{print $2}' "$_f.count" 2>/dev/null)"
  [ -n "$_OBS_ENV_IGNORED" ] || _OBS_ENV_IGNORED=0
  [ "$_OBS_ENV_IGNORED" -eq 0 ] \
    || echo "pipeline-observers: observer $_name start printed $_OBS_ENV_IGNORED ignored line(s)" >&2
}

# ── one command ────────────────────────────────────────────────────────────
_OBS_RUN_WT=""
_obs_exec() { cd "$_OBS_RUN_WT" 2>/dev/null || return 1; sh -c "$1"; }

# _obs_run <cmd> <timeout> <worktree> <out> <err> -- sets _OBS_RC,
# _OBS_TIMED_OUT. The command runs from the worktree root, stdin /dev/null,
# in its own process group killed at <timeout> (talos_bounded).
_obs_run() {
  local _cmd="$1" _timeout="$2" _out="$3" _err="$4"
  _OBS_RUN_WT="$5"
  _OBS_RC=0
  _OBS_TIMED_OUT=0
  if [ -z "$_cmd" ]; then
    : > "$_out"; : > "$_err"
    return 0
  fi
  talos_bounded "$_timeout" _obs_exec "$_cmd" < /dev/null > "$_out" 2> "$_err"
  _OBS_RC="$_BOUNDED_RC"
  _OBS_TIMED_OUT="$_BOUNDED_TIMED_OUT"
}

# _obs_export_env <name> <id> <issue> <pr> <role> <lane> <worktree> <base> <state_dir>
_obs_export_env() {
  export TALOS_OBSERVER_NAME="$1" TALOS_OBSERVER_ID="$2"
  export TALOS_ISSUE_NUMBER="$3" TALOS_PR_NUMBER="$4" TALOS_ROLE="$5"
  export TALOS_LANE="$6" TALOS_WORKTREE_PATH="$7" TALOS_BASE_BRANCH="$8"
  export TALOS_OBSERVER_STATE_DIR="$9"
}

# ── stop ───────────────────────────────────────────────────────────────────
# _obs_stop_run <name> <id> <role> <issue> <pr> <sd> <stop> <timeout> <wt> <base> <lane>
# Run one observer's stop (best effort, never a verdict) and retire its state
# dir. Split out of _obs_stop_one so finish can still stop an observer whose
# state file was deleted, from the config and the id kept in the state dir.
_obs_stop_run() {
  local _name="$1" _id="$2" _role="$3" _issue="$4" _pr="$5" _sd="$6"
  local _stop="$7" _timeout="$8" _wt="$9" _base="${10}" _lane="${11}"
  [ -n "$_wt" ] && [ -d "$_wt" ] || _wt="${TALOS_WORKTREE_PATH:-$PWD}"
  _timeout="$(talos_pos_int "$_timeout" 60)"
  # Never touch a directory that is not physically under the state root: the
  # caller's path may come from an agent-writable record.
  _sd="$(_obs_canon_dir "$_sd")" || return 0
  if [ -n "$_stop" ]; then
    _obs_export_env "$_name" "$_id" "$_issue" "$_pr" "$_role" "$_lane" "$_wt" "$_base" "$_sd"
    _obs_run "$_stop" "$_timeout" "$_sd.stop.out" "$_sd.stop.err" "$_wt" 2>/dev/null || true
    if [ "$_OBS_RC" -ne 0 ]; then
      echo "pipeline-observers: observer $_name stop exited $_OBS_RC" >&2
    fi
    rm -f "$_sd.stop.out" "$_sd.stop.err"
  fi
  rm -rf "$_sd"
  return 0
}

# _obs_stop_one <state file>: run stop (best effort) and retire the state,
# exactly once whatever the result.
_obs_stop_one() {
  local _sf="$1" _name _id _role _issue _pr _sd _stop _timeout _wt _base _lane
  [ -f "$_sf" ] || return 0
  # The record is agent-writable: only its filename is a safe identity (the
  # glob reaches direct children of the role dir, never a path with `..`).
  _name="${_sf##*/}"; _name="${_name%.json}"
  _id="$(_obs_state_get "$_sf" id)"
  _role="$(_obs_state_get "$_sf" role)"
  _issue="$(_obs_state_get "$_sf" issue)"
  _pr="$(_obs_state_get "$_sf" pr)"
  # The state dir is the record's own canonical sibling, never a path the
  # record names.
  _sd="${_sf%.json}.state"
  # The command and its timeout come from CONFIG, never from the record.
  _stop="$(_obs_field_for "$_role" "$_name" stop 2>/dev/null)" || _stop=""
  _timeout="$(talos_pos_int "$(_obs_field_for "$_role" "$_name" timeout 2>/dev/null)" 60)"
  _wt="$(_obs_state_get "$_sf" worktree)"
  _base="$(_obs_state_get "$_sf" base)"
  _lane="$(_obs_state_get "$_sf" lane)"
  _obs_stop_run "$_name" "$_id" "$_role" "$_issue" "$_pr" "$_sd" "$_stop" \
    "$_timeout" "$_wt" "$_base" "$_lane"
  rm -f "$(_obs_trust_file "$_issue" "$_role" "$_name" 2>/dev/null)" 2>/dev/null || true
  rm -f "$_sf"
  return 0
}

# _obs_rebuild_env <worktree>: .talos/observers.env is exactly the env lines of
# the still-open observers of THAT worktree, or absent when none is open. The
# state root is shared by every issue of the repository (the git common dir),
# so an observer of another issue -- possibly another lane's telemetry token --
# must never reach this worktree's verify commands (#1341 review).
_obs_rebuild_env() {
  local _wt="$1" _root _sf _sd _env _swt
  _root="$(_obs_root 2>/dev/null)" || return 0
  _env=""
  for _sf in "$_root"/*/*/*.json; do
    [ -f "$_sf" ] || continue
    _obs_state_open "$_sf" || continue
    _swt="$(_obs_state_get "$_sf" worktree)"
    [ -n "$_swt" ] && [ "$_swt" = "$_wt" ] || continue
    _sd="${_sf%.json}.state"
    [ -n "$_sd" ] && [ -f "$_sd/observer.env" ] || continue
    _env="$_env$(cat "$_sd/observer.env")"$'\n'
  done
  _env="${_env%$'\n'}"
  if [ -z "$_env" ]; then
    rm -f "$_wt/.talos/observers.env"
    return 0
  fi
  _talos_ignore_in_tree "$_wt" 2>/dev/null || true
  mkdir -p "$_wt/.talos" 2>/dev/null || return 0
  printf '%s\n' "$_env" > "$_wt/.talos/observers.env"
}

# _obs_stage_pid: the pid whose life bounds the stage. TALOS_RUN_PID is the
# `run` driver and TALOS_LEASE_PID the LLM loop's session-long holder; without
# either, the caller's process group leader is the durable process (a
# `talos.sh prompt` shell is short-lived, the harness group it runs in is not).
# The pid is recorded once at start, so start, collect and stop agree on it.
_obs_stage_pid() {
  local _p
  for _p in "${TALOS_RUN_PID:-}" "${TALOS_LEASE_PID:-}"; do
    case "$_p" in ''|*[!0-9]*) continue ;; esac
    kill -0 "$_p" 2>/dev/null || continue
    printf '%s' "$_p"; return 0
  done
  _p="$(ps -o pgid= -p "$_OBS_CALLER_PID" 2>/dev/null | tr -d '[:space:]')"
  case "$_p" in ''|*[!0-9]*) printf '%s' "$_OBS_CALLER_PID" ;; *) printf '%s' "$_p" ;; esac
}

# _obs_stage_alive <pid>: 0 while the process -- or the process group it leads
# -- still exists. kill -0 cannot tell EPERM from ESRCH, so the group is checked
# too; an empty or non-numeric pid is the caller's fail-closed case, not this.
_obs_stage_alive() {
  kill -0 "$1" 2>/dev/null && return 0
  kill -0 -- "-$1" 2>/dev/null && return 0
  # Another user's live process refuses the signal, but ps still lists it.
  ps -p "$1" >/dev/null 2>&1
}

# _obs_sweep [<issue>] [--keep-alive <role>] [--stale]: stop every open observer
# (of one issue when given). --keep-alive is for a start: a new stage of <role>
# replaces that role's abandoned observer, but another role's observer may be
# running in parallel (the LLM loop dispatches reviewer and security together),
# so it is stopped only when the stage process recorded at its start is gone.
# --stale is for an automatic sweep: the state root is shared by every lane, so
# it stops only observers whose recorded stage process is gone or is the
# caller's own (TALOS_RUN_PID, else TALOS_LEASE_PID).
_obs_sweep() {
  local _only="" _keep_role="" _stale=0 _own="" _root _sf _issue _wt _role _pid
  while [ $# -gt 0 ]; do
    case "$1" in
      --keep-alive) _keep_role="${2:-}"; shift 2 ;;
      --stale) _stale=1; _own="${TALOS_RUN_PID:-${TALOS_LEASE_PID:-}}"; shift ;;
      *) _only="$1"; shift ;;
    esac
  done
  _root="$(_obs_root 2>/dev/null)" || return 0
  for _sf in "$_root"/*/*/*.json; do
    [ -f "$_sf" ] || continue
    _obs_state_open "$_sf" || continue
    _issue="$(_obs_state_get "$_sf" issue)"
    [ -z "$_only" ] || [ "$_issue" = "$_only" ] || continue
    if [ "$_stale" -eq 1 ] || [ -n "$_keep_role" ]; then
      _role="$(_obs_state_get "$_sf" role)"
      if [ "$_stale" -eq 1 ] || [ "$_role" != "$_keep_role" ]; then
        _pid="$(_obs_state_get "$_sf" stage_pid)"
        case "$_pid" in
          # Not readable: fail closed, never sweep it as stale.
          ''|*[!0-9]*) continue ;;
          *) [ "$_pid" = "$_own" ] || ! _obs_stage_alive "$_pid" || continue ;;
        esac
      fi
    fi
    _wt="$(_obs_state_get "$_sf" worktree)"
    _obs_stop_one "$_sf"
    [ -z "$_wt" ] || _obs_rebuild_env "$_wt"
  done
}

# ── start ─────────────────────────────────────────────────────────────────
_obs_start() {
  local _role="${1:-}" _issue="${2:-}" _pr="" _wt_arg="" _base="" _lane=""
  shift 2 2>/dev/null || true
  while [ $# -gt 0 ]; do
    case "$1" in
      --pr) _pr="${2:-}"; shift 2 ;;
      --worktree) _wt_arg="${2:-}"; shift 2 ;;
      --base) _base="${2:-}"; shift 2 ;;
      --lane) _lane="${2:-}"; shift 2 ;;
      *) _obs_usage; exit 2 ;;
    esac
  done
  _obs_is_role "$_role" || { _obs_usage; exit 2; }
  case "$_issue" in ''|*[!0-9]*) _obs_usage; exit 2 ;; esac
  case "$_pr" in ''|*[!0-9]*) [ -z "$_pr" ] || { _obs_usage; exit 2; } ;; esac
  local _wt _root
  _wt="$(_obs_worktree "$_wt_arg")" || {
    echo "pipeline-observers: not inside a git worktree" >&2; exit 1; }
  _root="$(_obs_root)" || {
    echo "pipeline-observers: cannot resolve the run-state directory" >&2; exit 1; }
  [ -n "$_lane" ] || _lane="$(_obs_lane "$_issue" "$_wt")"
  [ -n "$_base" ] || _base="$(_talos_resolved_base 2>/dev/null)"
  mkdir -p "$_root/$_issue/$_role" 2>/dev/null || {
    echo "pipeline-observers: cannot create $_root/$_issue/$_role" >&2; exit 1; }

  # A stage that died before `done` leaves an open observer: stop it now,
  # without touching another role's observer that is still running.
  _obs_sweep "$_issue" --keep-alive "$_role"

  local _ts _record _sf _sd _id _out _err _warnfile _stage_pid
  _stage_pid="$(_obs_stage_pid)"
  _ts="$(date +%s)"
  while IFS= read -r _record; do
    [ -n "$_record" ] || continue
    _obs_split "$_record"
    _sf="$_root/$_issue/$_role/$_O_NAME.json"
    _sd="$_root/$_issue/$_role/$_O_NAME.state"
    rm -rf "$_sd"
    rm -f "$_root/$_issue/$_role/start-warnings.$_O_NAME"
    rm -f "$(_obs_trust_file "$_issue" "$_role" "$_O_NAME" 2>/dev/null)" 2>/dev/null || true
    mkdir -p "$_sd" || continue
    _id="$_issue-$_role-$_O_NAME-$_ts"
    # finish recovers the id from here if the state file is deleted.
    printf '%s' "$_id" > "$_sd/id" 2>/dev/null || true
    _OBS_BASELINE="[]"; _OBS_WARNINGS="[]"; _OBS_BASELINE_RC=0; _OBS_OPEN=1
    if ! _obs_state_write "$_sf" "name=$_O_NAME" "role=$_role" "issue=$_issue" "pr=$_pr" \
      "id=$_id" "worktree=$_wt" "base=$_base" "lane=$_lane" "state_dir=$_sd" \
      "stop_cmd=$_O_STOP" "timeout_s=$_O_TIMEOUT" "collect_cmd=$_O_COLLECT" \
      "baseline_rc=$_OBS_BASELINE_RC" "stage_pid=$_stage_pid"; then
      # No record means finish cannot judge this observer: fail closed here.
      if [ "$_O_ON_ERROR" = "fail" ]; then
        echo "observer $_O_NAME state write failed" >&2
        rm -rf "$_sd"
        exit 10
      fi
      echo "warning: observer $_O_NAME unavailable (state write failed)" >&2
      printf 'observer %s unavailable (state write failed)\n' "$_O_NAME" \
        >> "$_root/$_issue/$_role/start-warnings.$_O_NAME"
      rm -rf "$_sd"
      continue
    fi
    _out="$_sd.start.out"; _err="$_sd.start.err"
    _obs_export_env "$_O_NAME" "$_id" "$_issue" "$_pr" "$_role" "$_lane" "$_wt" "$_base" "$_sd"
    _obs_run "$_O_START" "$_O_TIMEOUT" "$_out" "$_err" "$_wt"
    if [ "$_OBS_RC" -ne 0 ]; then
      if [ "$_O_ON_ERROR" = "fail" ]; then
        echo "observer $_O_NAME start exited $_OBS_RC" >&2
        rm -f "$_out" "$_err"
        _obs_stop_one "$_sf"
        exit 10
      fi
      _OBS_WARNINGS="[\"observer $_O_NAME unavailable (start exited $_OBS_RC)\"]"
      echo "warning: observer $_O_NAME unavailable (start exited $_OBS_RC)" >&2
      printf 'observer %s unavailable (start exited %s)\n' "$_O_NAME" "$_OBS_RC" >> "$_root/$_issue/$_role/start-warnings.$_O_NAME"
      _OBS_OPEN=1
      _obs_state_write "$_sf" "name=$_O_NAME" "role=$_role" "issue=$_issue" "pr=$_pr" \
        "id=$_id" "worktree=$_wt" "base=$_base" "lane=$_lane" "state_dir=$_sd" \
        "stop_cmd=$_O_STOP" "timeout_s=$_O_TIMEOUT" "collect_cmd=$_O_COLLECT" \
        "baseline_rc=$_OBS_BASELINE_RC" "stage_pid=$_stage_pid"
      rm -f "$_out" "$_err"
      _obs_stop_one "$_sf"
      continue
    fi
    # Accepted KEY=value assignments, parsed and never sourced.
    _obs_env_lines "$_out" "$_O_NAME"
    printf '%s\n' "$_OBS_ENV_OK" | sed '/^$/d' > "$_sd/observer.env" 2>/dev/null || : > "$_sd/observer.env"
    rm -f "$_out" "$_out.count" "$_err"

    # Baseline collect: the ids that already existed before the stage.
    _out="$_sd.baseline.out"; _err="$_sd.baseline.err"
    _obs_run "$_O_COLLECT" "$_O_TIMEOUT" "$_out" "$_err" "$_wt"
    _OBS_BASELINE="[]"
    if [ "$_OBS_RC" -ne 0 ]; then
      _OBS_BASELINE_RC="$_OBS_RC"
      _warnfile="$_sd/warnings"; printf 'observer %s collect failed\n' "$_O_NAME" > "$_warnfile"
      _OBS_WARNINGS="[\"observer $_O_NAME collect failed\"]"
      _OBS_BASELINE="[]"
      [ "$_O_ON_ERROR" = "fail" ] || echo "warning: observer $_O_NAME collect failed" >&2
    else
      if ! _OBS_BASELINE="$(TALOS_OBS_SCRIPTS="$SCRIPT_DIR" python3 -I -c "$_OBS_FINDINGS_PY" baseline "$_out")"; then
        _OBS_BASELINE="[]"
        _OBS_BASELINE_RC=1
        printf 'observer %s collect failed\n' "$_O_NAME" > "$_sd/warnings"
        _OBS_WARNINGS="[\"observer $_O_NAME collect failed\"]"
        [ "$_O_ON_ERROR" = "fail" ] || echo "warning: observer $_O_NAME collect failed" >&2
      fi
    fi
    rm -f "$_out" "$_err"
    [ -f "$_sd/baseline.json" ] || printf '%s' "$_OBS_BASELINE" > "$_sd/baseline.json"
    # The values that decide the verdict go to the trust record, outside the
    # worktree; the record under the git common dir never decides one.
    if ! _obs_trust_write "$(_obs_trust_file "$_issue" "$_role" "$_O_NAME")" \
         "$_OBS_BASELINE" "$_OBS_WARNINGS" "$_OBS_BASELINE_RC"; then
      if [ "$_O_ON_ERROR" = "fail" ]; then
        echo "observer $_O_NAME trust write failed" >&2
        _obs_stop_one "$_sf"
        exit 10
      fi
      echo "warning: observer $_O_NAME unavailable (trust write failed)" >&2
      printf 'observer %s unavailable (trust write failed)\n' "$_O_NAME" \
        >> "$_root/$_issue/$_role/start-warnings.$_O_NAME"
      _obs_stop_one "$_sf"
      continue
    fi
    _obs_state_write "$_sf" "name=$_O_NAME" "role=$_role" "issue=$_issue" "pr=$_pr" \
      "id=$_id" "worktree=$_wt" "base=$_base" "lane=$_lane" "state_dir=$_sd" \
      "stop_cmd=$_O_STOP" "timeout_s=$_O_TIMEOUT" "collect_cmd=$_O_COLLECT" \
      "baseline_rc=$_OBS_BASELINE_RC" "stage_pid=$_stage_pid"
  done <<EOF
$(_obs_list "$_role")
EOF
  _obs_rebuild_env "$_wt"
  return 0
}

# ── finish ────────────────────────────────────────────────────────────────
_obs_finish() {
  local _role="${1:-}" _issue="${2:-}" _pr="" _verdict=""
  shift 2 2>/dev/null || true
  while [ $# -gt 0 ]; do
    case "$1" in
      --pr) _pr="${2:-}"; shift 2 ;;
      --verdict) _verdict="${2:-}"; shift 2 ;;
      *) _obs_usage; exit 2 ;;
    esac
  done
  _obs_is_role "$_role" || { _obs_usage; exit 2; }
  case "$_issue" in ''|*[!0-9]*) _obs_usage; exit 2 ;; esac
  local _root _sf _wt="" _sd _name _id _issuef _prf _collect _timeout _base _lane
  local _policy _on_error _out _err _count _section="" _result=ok _warnfile _warn_case _warn_sink_failed _rf
  _root="$(_obs_root 2>/dev/null)" || _root=""
  [ -n "$_root" ] || { echo "result=ok"; echo "section=-"; return 0; }

  local _findings_json="[]" _done_names=" " _tf
  for _sf in "$_root/$_issue/$_role"/*.json; do
    [ -f "$_sf" ] || continue
    # The record is agent-writable: its filename is the safe identity (a glob
    # reaches direct children only), never the name field it holds.
    _name="${_sf##*/}"; _name="${_name%.json}"
    _done_names="$_done_names$_name "
    _id="$(_obs_state_get "$_sf" id)"
    _issuef="$(_obs_state_get "$_sf" issue)"
    _prf="$(_obs_state_get "$_sf" pr)"
    _sd="$_root/$_issue/$_role/$_name.state"
    # The record is agent-writable: the command, its timeout and the state
    # dir come from CONFIG and the canonical layout, never from the record.
    _collect="$(_obs_field_for "$_role" "$_name" collect)" || _collect=""
    _timeout="$(talos_pos_int "$(_obs_field_for "$_role" "$_name" timeout)" 60)"
    _wt="$(_obs_state_get "$_sf" worktree)"
    _base="$(_obs_state_get "$_sf" base)"
    _lane="$(_obs_state_get "$_sf" lane)"
    [ -n "$_prf" ] || _prf="$_pr"
    [ -n "$_wt" ] && [ -d "$_wt" ] || _wt="${TALOS_WORKTREE_PATH:-$PWD}"
    _policy="$(_obs_policy_for "$_role" "$_name")"
    _on_error="$(_obs_on_error_for "$_role" "$_name")"
    _obs_export_env "$_name" "$_id" "$_issuef" "$_prf" "$_role" "$_lane" "$_wt" "$_base" "$_sd"
    _out="$_sd.finish.out"; _err="$_sd.finish.err"
    _obs_run "$_collect" "$_timeout" "$_out" "$_err" "$_wt"
    _warnfile="$_sd/warnings"
    # A deleted or unwritable state dir must never read as "no warning":
    # recreate it, and fall back to a private temp sink if that fails.
    mkdir -p "$_sd" 2>/dev/null || true
    _warn_case="$_warnfile.case"
    _warn_sink_failed=0
    if ! : > "$_warn_case" 2>/dev/null; then
      _warn_case="$(mktemp "${TMPDIR:-/tmp}/talos-observer-warn.XXXXXX" 2>/dev/null)" || _warn_case=/dev/null
      _warn_sink_failed=1
    fi
    # The trust record start wrote BEFORE the agent ran is the truth, and it
    # lives outside the worktree. The record and the side files here are
    # agent-writable, so they may only add warnings (fail closed): a missing or
    # unreadable trust record is an observer error, never "no findings", and a
    # forged baseline can never hide a new finding.
    _trust_ok=1
    _tf="$(_obs_trust_file "$_issue" "$_role" "$_name")"
    _baseline_json="$(_obs_trust_get "$_tf" baseline)"
    _warnings_json="$(_obs_trust_get "$_tf" warnings)"
    _baseline_rc="$(_obs_trust_get "$_tf" baseline_rc)"
    case "$_baseline_json" in \[*) ;; *) _trust_ok=0; _baseline_json="[]" ;; esac
    case "$_warnings_json" in \[*) ;; *) _trust_ok=0; _warnings_json="[]" ;; esac
    case "$_baseline_rc" in ''|*[!0-9]*) _trust_ok=0; _baseline_rc=1 ;; esac
    [ "$_warn_sink_failed" -eq 0 ] || _trust_ok=0
    printf '%s' "$_warnings_json" | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(d, list):
    sys.exit(1)
for x in d:
    if isinstance(x, str) and "\n" not in x:
        print(x)
' >> "$_warn_case" 2>/dev/null || _trust_ok=0
    # baseline.json is written at start: a missing or disagreeing copy is
    # tampering, not an empty baseline.
    printf '%s' "$_baseline_json" > "$_sd/baseline.trusted" 2>/dev/null || _trust_ok=0
    if [ ! -f "$_sd/baseline.json" ] || ! python3 -I -c '
import json, sys
try:
    a = json.load(open(sys.argv[1]))
    b = json.load(open(sys.argv[2]))
except (OSError, ValueError):
    sys.exit(1)
sys.exit(0 if a == b else 1)
' "$_sd/baseline.json" "$_sd/baseline.trusted" 2>/dev/null; then
      _trust_ok=0
    fi
    [ ! -s "$_warnfile" ] || cat "$_warnfile" >> "$_warn_case"
    [ "$_trust_ok" -eq 1 ] || printf 'observer %s collect failed\n' "$_name" >> "$_warn_case"
    [ "$_baseline_rc" -eq 0 ] || printf 'observer %s collect failed\n' "$_name" >> "$_warn_case"
    _count=0
    if [ "$_OBS_RC" -ne 0 ]; then
      printf 'observer %s collect failed\n' "$_name" >> "$_warn_case"
    else
      if _count="$(TALOS_OBS_SCRIPTS="$SCRIPT_DIR" TALOS_OBS_WARNFILE="$_warn_case" \
           python3 -I -c "$_OBS_FINDINGS_PY" finish "$_out" "$_sd/baseline.trusted" "$_name" "$_role" "$_sd/section.md" 2>/dev/null)"; then
        :
      else
        _count=0
        printf 'observer %s collect failed\n' "$_name" >> "$_warn_case"
      fi
    fi
    if [ -s "$_warn_case" ]; then
      awk '!seen[$0]++' "$_warn_case" > "$_warn_case.d" && mv "$_warn_case.d" "$_warn_case"
    fi
    # Baseline for the next call is the one saved at start.
    [ -f "$_sd/baseline.json" ] || echo '[]' > "$_sd/baseline.json"
    local _has_warn=0
    [ ! -s "$_warn_case" ] || _has_warn=1
    [ "$_warn_sink_failed" -eq 0 ] || _has_warn=1
    # Persist this stage's new findings for the next stage's context, and this
    # observer's own result for the dashboard (display only, never read for a
    # verdict). A broken collect with nothing found must not read as clean.
    _rf="$_root/$_issue/$_role/results/$_name.json"
    rm -f "$_rf"
    if [ -s "$_sd/section.md.new.json" ] \
       && { [ "$_has_warn" -eq 0 ] || [ "$_count" -gt 0 ]; }; then
      _findings_json="$(cat "$_sd/section.md.new.json")"
      mkdir -p "${_rf%/*}" 2>/dev/null && printf '%s' "$_findings_json" > "$_rf" 2>/dev/null || true
    fi
    if [ "$_has_warn" -eq 1 ]; then
      # A broken collect is judged by on_error, never by on_findings.
      case "$_on_error" in
        fail) _result=fail; echo "reason=observer $_name collect failed" ;;
        warn)
          echo "warning=observer $_name collect failed"
          if [ -s "$_sd/section.md" ]; then
            { printf 'warning: observer %s collect failed\n' "$_name"; cat "$_sd/section.md"; } > "$_sd/section.tmp" \
              && mv "$_sd/section.tmp" "$_sd/section.md"
          else
            printf '<!-- talos:observer-findings -->\n### Observer findings (stage: %s, observer: %s)\nwarning: observer %s collect failed\n' \
              "$_role" "$_name" "$_name" > "$_sd/section.md"
          fi ;;
      esac
    elif [ "$_count" -gt 0 ] 2>/dev/null; then
      case "$_policy" in
        fail) _result=fail; echo "reason=observer $_name: $_count new finding(s)" ;;
        warn)
          echo "warning=observer $_name: $_count new finding(s)"
          if [ -s "$_sd/section.md" ]; then
            { printf 'warning: observer %s: %s new finding(s)\n' "$_name" "$_count"; cat "$_sd/section.md"; } > "$_sd/section.tmp" \
              && mv "$_sd/section.tmp" "$_sd/section.md"
          fi ;;
      esac
    fi
    if [ -s "$_sd/section.md" ]; then
      _section="$_section$(cat "$_sd/section.md")"$'\n'
    fi
    rm -f "$_out" "$_err"
    [ "$_warn_case" = "$_warnfile.case" ] || rm -f "$_warn_case" "$_warn_case.d"
    _obs_stop_one "$_sf"
    [ -z "$_wt" ] || _obs_rebuild_env "$_wt"
  done

  # A configured observer with no state file is an observer error, never "no
  # observer": the state dir is agent-writable, so a deleted record must not
  # turn a fail policy into a pass. stop still runs, best effort, from the
  # config and the id kept in the state dir.
  local _record _miss_id _miss_wt _miss_base _miss_lane _miss_warn
  while IFS= read -r _record; do
    [ -n "$_record" ] || continue
    _obs_split "$_record"
    case "$_done_names" in *" $_O_NAME "*) continue ;; esac
    _sf="$_root/$_issue/$_role/$_O_NAME.json"
    [ -f "$_sf" ] && continue
    # start already warned and stopped this one under on_error=warn: say so
    # on the stage and move on. Under on_error=fail the file is
    # agent-writable, so it never skips the fail.
    _name="$_O_NAME"; _on_error="$_O_ON_ERROR"
    _sd="$_root/$_issue/$_role/$_O_NAME.state"
    mkdir -p "$_sd" 2>/dev/null || true
    # No collect ran, so an earlier run's result no longer speaks for it.
    rm -f "$_root/$_issue/$_role/results/$_O_NAME.json"
    _miss_warn=""
    [ ! -s "$_root/$_issue/$_role/start-warnings.$_O_NAME" ] \
      || _miss_warn="$(head -n 1 "$_root/$_issue/$_role/start-warnings.$_O_NAME" 2>/dev/null)"
    if [ "$_on_error" = "warn" ] && [ -n "$_miss_warn" ]; then
      echo "warning=$_miss_warn"
      printf '<!-- talos:observer-findings -->\n### Observer findings (stage: %s, observer: %s)\nwarning: %s\n' \
        "$_role" "$_name" "$_miss_warn" > "$_sd/section.md" 2>/dev/null || true
      [ ! -s "$_sd/section.md" ] || _section="$_section$(cat "$_sd/section.md")"$'\n'
      rm -f "$(_obs_trust_file "$_issue" "$_role" "$_name" 2>/dev/null)" 2>/dev/null || true
      _obs_rebuild_env "${TALOS_WORKTREE_PATH:-$PWD}"
      continue
    fi
    _miss_id="$(cat "$_sd/id" 2>/dev/null || true)"
    [ -n "$_miss_id" ] || _miss_id="$_issue-$_role-$_name-0"
    _miss_wt="${TALOS_WORKTREE_PATH:-$PWD}"
    _miss_lane="$(_obs_lane "$_issue" "$_miss_wt")"
    _miss_base="$(_talos_resolved_base 2>/dev/null || true)"
    mkdir -p "$_sd" 2>/dev/null || true
    if [ "$_on_error" = "fail" ]; then
      _result=fail
      echo "reason=observer $_name collect failed"
    else
      echo "warning=observer $_name collect failed"
      printf '<!-- talos:observer-findings -->\n### Observer findings (stage: %s, observer: %s)\nwarning: observer %s collect failed\n' \
        "$_role" "$_name" "$_name" > "$_sd/section.md" 2>/dev/null || true
      [ ! -s "$_sd/section.md" ] || _section="$_section$(cat "$_sd/section.md")"$'\n'
    fi
    _obs_stop_run "$_name" "$_miss_id" "$_role" "$_issue" "$_pr" "$_sd" \
      "$_O_STOP" "$_O_TIMEOUT" "$_miss_wt" "$_miss_base" "$_miss_lane"
    rm -f "$(_obs_trust_file "$_issue" "$_role" "$_name" 2>/dev/null)" 2>/dev/null || true
    _obs_rebuild_env "$_miss_wt"
  done <<EOF
$(_obs_list "$_role")
EOF

  echo "result=$_result"
  if [ -n "$_section" ]; then
    mkdir -p "$_root/$_issue/$_role" 2>/dev/null || true
    printf '%s' "$_section" > "$_root/$_issue/$_role/section.md"
    echo "section=$_root/$_issue/$_role/section.md"
  else
    echo "section=-"
  fi
  printf '%s' "$_findings_json" > "$_root/$_issue/last.json" 2>/dev/null || true
  rm -f "$_root/$_issue/$_role"/start-warnings.*
  return 0
}

# _obs_policy_for / _obs_on_error_for: the resolved config for one observer
# name, read from the same list start used (one python spawn each, cached by
# the per-invocation cfg dump).
_obs_policy_for() {
  local _role="$1" _name="$2" _record
  while IFS= read -r _record; do
    [ -n "$_record" ] || continue
    _obs_split "$_record"
    [ "$_O_NAME" = "$_name" ] && { printf '%s' "$_O_POLICY"; return 0; }
  done <<EOF
$(_obs_list "$_role")
EOF
  printf 'warn'
}
_obs_on_error_for() {
  local _role="$1" _name="$2" _record
  while IFS= read -r _record; do
    [ -n "$_record" ] || continue
    _obs_split "$_record"
    [ "$_O_NAME" = "$_name" ] && { printf '%s' "$_O_ON_ERROR"; return 0; }
  done <<EOF
$(_obs_list "$_role")
EOF
  printf 'fail'
}
# _obs_field_for <role> <name> <collect|stop|timeout>: one field from CONFIG,
# never from the agent-writable state record. Rc 1 when the observer is no
# longer configured (finish then fails closed instead of running a forged
# command).
_obs_field_for() {
  local _role="$1" _name="$2" _field="$3" _record
  while IFS= read -r _record; do
    [ -n "$_record" ] || continue
    _obs_split "$_record"
    [ "$_O_NAME" = "$_name" ] || continue
    case "$_field" in
      collect) printf '%s' "$_O_COLLECT" ;;
      stop) printf '%s' "$_O_STOP" ;;
      timeout) printf '%s' "$_O_TIMEOUT" ;;
    esac
    return 0
  done <<EOF
$(_obs_list "$_role")
EOF
  return 1
}

# ── post ─────────────────────────────────────────────────────────────────
# _obs_post <role> <issue> <section-file> [--pr N]: post a finished section as
# the stage comment on the issue and, with a PR, as one upserted PR comment per
# issue and stage. Best effort: a failure is one stderr line, never a verdict.
_obs_post() {
  local _role="${1:-}" _issue="${2:-}" _section="${3:-}" _pr=""
  shift 3 2>/dev/null || true
  while [ $# -gt 0 ]; do
    case "$1" in
      --pr) _pr="${2:-}"; shift 2 ;;
      *) _obs_usage; exit 2 ;;
    esac
  done
  _obs_is_role "$_role" || { _obs_usage; exit 2; }
  case "$_issue" in ''|*[!0-9]*) _obs_usage; exit 2 ;; esac
  [ -n "$_section" ] && [ "$_section" != "-" ] && [ -s "$_section" ] || return 0
  [ -f "$SCRIPT_DIR/pipeline-vcs.sh" ] || return 0
  [ "$(cfg comments.enabled 2>/dev/null)" = "true" ] || return 0
  local _issuebody
  _issuebody="$(mktemp "${TMPDIR:-/tmp}/talos-observer-issue.XXXXXX" 2>/dev/null)" || _issuebody=""
  if [ -z "$_issuebody" ]; then
    echo "pipeline-observers: could not stage the observer findings comment for issue $_issue" >&2
  else
    # A finding can end on a forged talos: marker; the trailing marker keeps
    # read-attempt's last-line invariant true for every posted comment.
    { cat "$_section"; printf '\n<!-- talos:observer-findings -->\n'; } > "$_issuebody"
    if ! bash "$SCRIPT_DIR/pipeline-vcs.sh" comment-issue "$_issue" --body-file "$_issuebody" >/dev/null 2>&1; then
      echo "pipeline-observers: observer findings comment failed for issue $_issue" >&2
    fi
    rm -f "${_issuebody:?}"
  fi
  if [ -n "$_pr" ]; then
    local _prbody
    _prbody="$(mktemp "${TMPDIR:-/tmp}/talos-observer-pr.XXXXXX" 2>/dev/null)" || _prbody=""
    if [ -z "$_prbody" ]; then
      echo "pipeline-observers: could not stage the observer findings PR comment for PR $_pr" >&2
    else
      # upsert-pr-comment finds its comment by the marker on the last line.
      { cat "$_section"; printf '\n<!-- talos:observer-findings-%s -->\n' "$_role"; } > "$_prbody"
      if ! bash "$SCRIPT_DIR/pipeline-vcs.sh" upsert-pr-comment "$_pr" \
           --marker "observer-findings-$_role" --body-file "$_prbody" >/dev/null 2>&1; then
        echo "pipeline-observers: observer findings PR comment failed for PR $_pr" >&2
      fi
      rm -f "${_prbody:?}"
    fi
  fi
}

# ── context ───────────────────────────────────────────────────────────────
_obs_context() {
  local _role="${1:-}" _issue="${2:-}" _root _last
  _obs_is_role "$_role" || { _obs_usage; exit 2; }
  case "$_issue" in ''|*[!0-9]*) _obs_usage; exit 2 ;; esac
  _root="$(_obs_root 2>/dev/null)" || return 0
  _last="$_root/$_issue/last.json"
  [ -f "$_last" ] || return 0
  TALOS_OBS_SCRIPTS="$SCRIPT_DIR" python3 -I -c "$_OBS_FINDINGS_PY" context "$_last" 2>/dev/null || true
}

# ── stop ─────────────────────────────────────────────────────────────────
_obs_stop() {
  local _role="${1:-}" _issue="${2:-}" _root _sf _wt
  _obs_is_role "$_role" || { _obs_usage; exit 2; }
  case "$_issue" in ''|*[!0-9]*) _obs_usage; exit 2 ;; esac
  _root="$(_obs_root 2>/dev/null)" || return 0
  for _sf in "$_root/$_issue/$_role"/*.json; do
    [ -f "$_sf" ] || continue
    _wt="$(_obs_state_get "$_sf" worktree)"
    _obs_stop_one "$_sf"
    [ -z "$_wt" ] || _obs_rebuild_env "$_wt"
  done
}

[ "${BASH_SOURCE[0]}" = "$0" ] || return 0

VERB="${1:-}"
case "$VERB" in
  start) shift; _obs_start "$@" ;;
  context) shift; _obs_context "$@" ;;
  post) shift; _obs_post "$@" ;;
  finish) shift; _obs_finish "$@" ;;
  stop) shift; _obs_stop "$@" ;;
  sweep)
    shift
    # Inside a run (its exit hook, also on every re-exec) a sweep is automatic:
    # it must never stop a live sibling lane's observer.
    [ -z "${TALOS_RUN_PID:-}" ] || set -- "$@" --stale
    _obs_sweep "$@" ;;
  *) _obs_usage; exit 2 ;;
esac
