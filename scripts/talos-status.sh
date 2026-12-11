#!/usr/bin/env bash
# talos-status.sh -- the harness status line (#385, simplified by #550).
#
#   talos #7 stage: qa ●●●●◐○ 3.41M · cache read 48.20M · profile: local · dashboard ↗ · board ↗
#   talos idle · profile: claude · dashboard ↗ · board ↗
#
# Usage: talos-status.sh [--line]
#
# One offline command: it reads the local events log and, for a running stage,
# the harness transcript. No network or VCS call, no model tokens, no resident
# process. It prints ONE line and always exits 0 (a traceback never reaches
# stdout; stderr is silent unless TALOS_STATUS_DEBUG=1). With no active issue, no
# log, a merged issue or an unusable events.path it prints `talos idle` (#883) in
# a repo that has a Talos config (a talos.pipeline.json at the git toplevel or in
# ${TALOS_HOME:-$HOME/.talos}), and nothing without one; outside a git repo, or
# with no python3, always nothing.
#
# The dots: validator, pm, developer, review (reviewer + security + adversarial),
# qa, merge. ● done, ◐ running, ○ pending. A role switched off in the config
# (roles.<role>: false; adversarial is off by default) has no dot, and neither
# have validator or pm when they never ran and a later stage already has.
#   done     the role's last finishing event (event == role) has a passing
#            verdict; a review/qa verdict that is not passing sends the work back:
#            developer shows pending until it finishes again, and the gates after
#            a new developer finish are pending too. merge is the `merged` event.
#   running  a `stage_start` event (talos.sh prompt writes it, pipeline-hooks.sh
#            stage_start) newer than the role's last finishing event and not
#            older than 6 hours (a crashed run's marker must not stay running).
# The label is the newest running stage, else the first pending one, printed
# as `stage: <name>` on the issue line (`talos idle` keeps no stage).
#
# Tokens: the issue's non-orchestrator total from the events log (the figure
# `pipeline-events.sh cost` reports, formatted by pipeline-spend-format.py), plus,
# while a stage runs and the harness passed a transcript, the usage since that
# stage started (input + output + cache-creation tokens, the measure the events
# record; cache reads are not counted) from the transcript and from its
# subagent transcripts (<transcript minus .jsonl>/subagents/agent-*.jsonl), each
# message id counted once. Claude Code runs a statusLine command and passes it
# JSON on stdin with `transcript_path` (docs: code.claude.com/docs/en/statusline).
# A harness that passes nothing gets the recorded total, updated at each stage end.
#
# Cache reads (#604) are never part of that total (nor of the
# limits.tokens_per_issue budget). They follow it as ` · cache read <R>`: the sum
# of `cache_read_tokens` over the issue's non-orchestrator events that carry it
# plus, while a stage runs with a transcript, `cache_read_input_tokens` since that
# stage started (same messages, same dedupe, subagent transcripts included). With
# no event carrying the field and no transcript figure the segment is absent:
# an unknown figure is never printed as 0.
#
# Profile (#1337): after the issue fields and before the links, ` · profile:
# <name>` names the profile this checkout resolves, plain text (so it prints
# with TALOS_STATUSLINE_LINKS=0 too), through the same printable filter as the
# other fields. It is resolved in process from the files this draw already
# reads -- no talos.sh call -- with the precedence non-empty TALOS_PROFILE, then
# the user file's projects.<slug>.agents.profile, then the repo file's
# agents.profile, then the user file's agents.profile (each layer replaces the
# one below; a non-string or empty value means no profile). <slug> is the map
# registry entry whose root is this checkout, as pipeline-config.sh reads it.
# No profile resolved: no segment.
#
# Which issue: the current branch (^<prefix>/issue-<N>), else the newest event's.
# An issue with a `merged` event is no longer active: the idle line.
#
# Links (#883): the line ends with ` · dashboard ↗` and ` · board ↗`, OSC 8
# hyperlinks (ESC ] 8 ; ; URL ESC \ text ESC ] 8 ; ; ESC \), on the issue line
# and the idle line. The arrow tells the reader the word is a link.
#   dashboard (the served one, #1237)
#          http://127.0.0.1:<port>/map/<file>?t=<token>: <port> and <token> come
#          from <TALOS_HOME>/ui.json, the record `talos.sh ui` writes while it
#          listens (talos_ui_record.py reads it and decides what counts as a
#          live server), and <file> is the entry talos-map.py's locate() names
#          in <TALOS_HOME>/maps/index.json. The registry naming no page of this
#          repo's links the fleet view `/` instead. With no record that passes
#          the gate, in a checkout that carries its own talos.pipeline.json,
#          the status line starts one (#1287): `talos.sh ui --no-open
#          --repo <this checkout>` in its own session, and this draw says the
#          plain text `dashboard: starting`. When <TALOS_HOME>/ui.bind.json
#          passes the same gate, that draw already knows the address the
#          server will answer on and prints `dashboard ↗ starting` as a link
#          to it (#1338): the project's map page, or the fleet view when the
#          registry names no page. The next draw links the record. A lock
#          beside the record (<TALOS_HOME>/ui.start.lock, ignored once older
#          than 30 s) keeps a burst of draws from starting a server each, and
#          dashboard.autostart: false -- or TALOS_STATUSLINE_LINKS=0 -- leaves
#          the segment the plain `dashboard: talos.sh ui` and starts nothing.
#          With `dashboard.port` (#1296, global file) held by something else,
#          the segment is `dashboard: port <N> busy` and nothing is started.
#          It never links a page on disk: the link is only ever true because a
#          server wrote the record it points at.
#   board  board.url when it is an http(s) URL; else Azure DevOps
#          <vcs.azure.org_url>/<project>/_boards/board/t/<team>/<board> (the
#          board.azure_team and board.azure_board keys, each part percent-encoded)
#          and GitLab <repo web URL>/-/boards, built from the origin remote; a
#          GitHub repo needs board.url. None with board.enabled: false. Built from
#          config and the remote only: no network.
# iTerm2, Kitty, WezTerm and other OSC 8 terminals make them clickable;
# Terminal.app shows the text without a link; tmux strips OSC 8 unless hyperlinks
# are allowed. TALOS_STATUSLINE_LINKS=0 prints the line without the link parts
# (and so without any escape byte).
#
# Config (data only, JSON): roles.*, events.path, board.enabled, board.url,
# board.azure_team, board.azure_board, dashboard.autostart, dashboard.port
# (global file only), vcs.provider,
# vcs.repo (else repo) and vcs.azure.org_url / vcs.azure.project from the
# project's talos.pipeline.json (git toplevel) over
# ${TALOS_HOME:-$HOME/.talos}/talos.pipeline.json.
# Log: <git common dir>/<events.path>, default talos/events.jsonl (#517). A path
# that is absolute, leaves the common dir, or is a symlink means no log. The file
# is opened O_NOFOLLOW|O_NONBLOCK, must be regular, and only its last 16 MB is
# read; the whole run is cut off after 3 s (TALOS_STATUS_TIMEOUT_S, 1..10).
#
# Other harnesses: call `talos-status.sh --line` from their status or footer hook.
# install.sh wires Claude Code's statusLine; one that is already there is chained
# (scripts/talos-statusline.sh, #585), never replaced.

[ "${TALOS_STATUS_DEBUG:-}" = "1" ] || exec 2>/dev/null
command -v python3 >/dev/null 2>&1 || exit 0
case "${1:-}" in
  '' | --line) ;;
  -h | --help) sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
  *) exit 0 ;;
esac

# The scripts directory, through any symlink the script was linked onto PATH by.
_src="$0"
while [ -h "$_src" ]; do
  _dir="$(cd -P "$(dirname "$_src")" 2>/dev/null && pwd)"
  _src="$(readlink "$_src")"
  case "$_src" in /*) ;; *) _src="$_dir/$_src" ;; esac
done
SCRIPT_DIR="$(cd -P "$(dirname "$_src")" 2>/dev/null && pwd)"

_common="" _top="" _branch=""
_git="$(git rev-parse --git-common-dir --show-toplevel 2>/dev/null)" || _git=""
if [ -n "$_git" ]; then
  _common="${_git%%
*}"
  _top="${_git#*
}"
  case "$_common" in
    /*) ;;
    *) _common="$(cd "$(dirname "$_common")" 2>/dev/null && pwd)/$(basename "$_common")" ;;
  esac
  _branch="$(git symbolic-ref --short -q HEAD 2>/dev/null)" || _branch=""
fi
[ -n "$_common" ] || exit 0
# The origin URL for the map and GitLab board links. It may carry a credential,
# so everything between the scheme and the last @ of the authority is dropped here.
_remote=""
if [ "${TALOS_STATUSLINE_LINKS:-}" != 0 ]; then
  _remote="$(git remote get-url origin 2>/dev/null | head -n 1 | sed 's#^\([A-Za-z][A-Za-z0-9+.-]*://\)[^/]*@#\1#')" || _remote=""
fi

exec 3<&0 || exec 3</dev/null
# The branch prefixes of `<prefix>/issue-<N>`: the one shared list (pipeline-contract.sh).
TALOS_BRANCH_PREFIX_ALT=""
# shellcheck disable=SC1091
[ ! -f "$SCRIPT_DIR/pipeline-contract.sh" ] || . "$SCRIPT_DIR/pipeline-contract.sh" 2>/dev/null || :
export TALOS_BRANCH_PREFIX_ALT
python3 -I -B - "$SCRIPT_DIR" "$_common" "$_top" "$_branch" "$_remote" <<'PYEOF'
import calendar, glob, importlib, json, os, re, select, signal, stat, subprocess, sys, time, urllib.parse

scripts_dir, common, top, branch, remote = sys.argv[1:6]
DEBUG = os.environ.get("TALOS_STATUS_DEBUG") == "1"
LOG_TAIL = 16 * 1024 * 1024
LOG_MAX = 64 * 1024 * 1024
TRANSCRIPT_TAIL = 8 * 1024 * 1024
STALE_S = 6 * 3600
ORDER = ("validator", "pm", "developer", "review", "qa", "merge")
GROUPS = {"validator": ("validator",), "pm": ("pm",), "developer": ("developer",),
          "review": ("reviewer", "security", "adversarial"), "qa": ("qa",), "merge": ()}
DEFAULT_ON = {"validator": True, "pm": True, "developer": True, "reviewer": True, "security": True,
              "adversarial": False, "qa": True}
FAILING = re.compile(r"FAIL|CHANGES|FINDINGS|BLOCK|REJECT")
GATES = ("reviewer", "security", "adversarial", "qa")


def dbg(msg):
    if DEBUG:
        print("talos-status: " + msg, file=sys.stderr)


def bye(msg=""):
    dbg(msg or "nothing to print")
    sys.exit(0)


def on_alarm(*_):
    bye("time limit")


try:
    limit = int(os.environ.get("TALOS_STATUS_TIMEOUT_S", "3"))
except ValueError:
    limit = 3
signal.signal(signal.SIGALRM, on_alarm)
signal.alarm(limit if 1 <= limit <= 10 else 3)

try:
    sys.path.insert(0, scripts_dir)
    fmt = importlib.import_module("pipeline-spend-format")
except Exception as e:
    bye("pipeline-spend-format.py unavailable: %s" % type(e).__name__)


def read_json(path):
    try:
        st = os.stat(path)
        if not stat.S_ISREG(st.st_mode) or st.st_size > 256 * 1024:
            return {}
        with open(path, "rb") as f:
            d = json.loads(f.read().decode("utf-8", "replace"))
        return d if isinstance(d, dict) else {}
    except (OSError, ValueError):
        return {}


# ── config: the sections read, the project file over the global one ────────────
home = os.path.abspath(os.environ.get("TALOS_HOME") or os.path.expanduser("~/.talos"))
cfg, has_config = {}, False


def merge(dst, src):
    for k, v in src.items():
        if isinstance(v, dict):
            if not isinstance(dst.get(k), dict):
                dst[k] = {}
            merge(dst[k], v)
        else:
            dst[k] = v


# The checkout's own config file: what start_dashboard() requires before it
# adopts this repo into the fleet. A global config alone merges its sections but
# never starts a server for an unrelated checkout (#1290 review).
repo_config = os.path.join(top, "talos.pipeline.json") if top else ""

for path in (os.path.join(home, "talos.pipeline.json"), repo_config):
    if path and os.path.isfile(path):
        has_config = True
    d = read_json(path) if path else {}
    for key in ("roles", "events", "board", "dashboard", "vcs"):
        if isinstance(d.get(key), dict):
            merge(cfg.setdefault(key, {}), d[key])
    if isinstance(d.get("repo"), str):
        cfg["repo"] = d["repo"]


def role_on(role):
    v = cfg.get("roles", {}).get(role)
    return v if isinstance(v, bool) else DEFAULT_ON[role]


# ── the links (#883): ` · dashboard ↗` and ` · board ↗`, OSC 8, local records only ─
def osc(url, text):
    return "\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\" % (url, text)


def plain_url(u):
    return isinstance(u, str) and re.fullmatch(r"https?://[^\x00-\x20\x7f-\x9f]+", u) is not None


def section(name):
    v = cfg.get(name)
    return v if isinstance(v, dict) else {}


def text(v):
    return v if isinstance(v, str) else ""


def clean_label(s):
    """A name as one printable token: letters, digits, - and _ only."""
    return "".join(c for c in s if c.isalnum() or c in "-_")


# ── the profile (#1337): resolved here from the files this draw reads ─────────
def checkout_slug():
    """The map registry's slug for this checkout, "" when no entry names it.
    The same root-to-slug rule as pipeline-config.sh's _checkout_slug: a linked
    worktree counts as the checkout it was cut from."""
    if not top:
        return ""
    main = os.path.realpath(top)
    if not os.path.isdir(os.path.join(top, ".git")):
        common_real = os.path.realpath(common)
        if os.path.basename(common_real) == ".git":
            main = os.path.dirname(common_real)
    try:
        with open(os.path.join(home, "maps", "index.json")) as f:
            reg = json.load(f)
    except (OSError, ValueError):
        return ""
    if not isinstance(reg, dict):
        return ""
    for slug in sorted(reg):
        entry = reg[slug]
        root = entry.get("root") if isinstance(entry, dict) else None
        if isinstance(root, str) and root and os.path.realpath(root) == main:
            return slug
    return ""


def profile_name():
    """The profile this checkout resolves, already filtered; "" when none."""
    def agents_of(d):
        a = d.get("agents") if isinstance(d, dict) else None
        return a if isinstance(a, dict) else {}

    user = read_json(os.path.join(home, "talos.pipeline.json"))
    repo = read_json(repo_config) if repo_config else {}
    layers = [agents_of(user), agents_of(repo)]
    slug = checkout_slug()
    projects = user.get("projects") if isinstance(user.get("projects"), dict) else {}
    if slug and slug in projects:
        layers.append(agents_of(projects[slug]))
    name = ""
    for agents in layers:
        if "profile" in agents:
            v = agents["profile"]
            name = v if isinstance(v, str) else ""
    env_name = (os.environ.get("TALOS_PROFILE") or "").strip()
    name = env_name if env_name else (name.strip() if isinstance(name, str) else "")
    return clean_label(name)


def profile_part():
    name = profile_name()
    return " · profile: " + name if name else ""


def map_page(provider, repo, az):
    """The registry's map page name for this repository, "" when it names none
    that exists on disk."""
    slug = importlib.import_module("talos-map").locate(provider, repo, remote, text(az.get("org_url")), text(az.get("project")))[0]
    entry = read_json(os.path.join(home, "maps", "index.json")).get(slug)
    name = entry.get("file") if isinstance(entry, dict) else None
    if not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9._-]+\.html", name):
        return ""
    return name if os.path.isfile(os.path.join(home, "maps", name)) else ""


def dashboard_url(provider, repo, az):
    """This project's page on the one running dashboard server (#1237): its map
    page when the registry names one, else the fleet view. "" when no server
    recorded itself in <TALOS_HOME>/ui.json -- nothing is ever linked at a
    path on disk. Reading is all this does; the caller decides whether to
    start a server and say so (#1287). Imported the way talos-map is: a home
    without the module gets the plain hint."""
    ui = importlib.import_module("talos_ui_record")
    record = ui.read(ui.path(home))
    if not record:
        return ""
    name = map_page(provider, repo, az)
    return ui.url(record["port"], record["token"], "/map/" + name if name else "/")


def saved_address():
    """The address <TALOS_HOME>/ui.bind.json saves for the next start (#1338),
    or None when no saved address passes the same gate as the live record."""
    ui = importlib.import_module("talos_ui_record")
    return ui.read_bind(ui.bind_path(home))


START_LOCK = "ui.start.lock"    # beside ui.json: one start at a time (#1287)
START_STALE_S = 30              # older than this, the spawn that took it is gone


def start_dashboard():
    """Start this checkout's dashboard and return True when one is on its way
    (#1287). Returns False when nothing is to be started, so the draw says the
    command instead.

    The draw must return at once, so nothing here waits for the server: this
    draw says `dashboard: starting`, the next one links the record the server
    writes. It is started detached, in its own session with its own stdio -- the
    status line has no terminal of its own to leave a server attached to, and
    Popen closes the fds it inherits rather than passing the draw's fd 3 down.
    `talos.sh ui` keeps its own rule that a second one points at the server
    already listening, and exits idle when nobody looks at the page: Talos still
    runs no daemon.

    A lock taken with O_EXCL is what makes "start it when it is down" mean one
    server and not one per draw: whoever takes it spawns, anyone who finds it
    held reports the start already in flight. It is ignored once older than
    START_STALE_S, so a spawn killed before it listened cannot wedge the
    dashboard. Nothing is started outside a checkout with its own
    talos.pipeline.json -- a global config alone draws the hint and registers
    nothing, so an unrelated repo is never adopted into the fleet by a status
    line draw -- and dashboard.autostart: false in either config file restores
    the draw that only reports."""
    if not repo_config or not os.path.isfile(repo_config):
        return False
    if section("dashboard").get("autostart") is False:
        return False
    lock = os.path.join(home, START_LOCK)
    try:
        fd = os.open(lock, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    except FileExistsError:
        try:
            if time.time() - os.stat(lock).st_mtime <= START_STALE_S:
                return True  # a draw a moment ago already started one
            os.unlink(lock)
        except OSError:
            return True
        try:
            fd = os.open(lock, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        except OSError:
            return True  # lost the race to another draw: its server is coming
    except OSError:
        return False  # a home we cannot write starts nothing
    try:
        with os.fdopen(fd, "w") as handle:
            handle.write("%d\n" % os.getpid())
    except OSError:
        pass  # the lock is taken either way; what it holds is the pid's company
    try:
        subprocess.Popen(["bash", os.path.join(scripts_dir, "talos.sh"), "ui", "--no-open",
                          "--repo", top], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL, start_new_session=True)
    except OSError as e:
        dbg("dashboard start: %s" % type(e).__name__)
        try:
            os.unlink(lock)  # nothing is coming: let the next draw try
        except OSError:
            pass
        return False
    return True


def pinned_port_busy():
    """The `dashboard.port` (#1296) something else holds, else 0. Read from the
    global file alone, as the server reads it. A start a draw took a moment ago
    is that server binding it, not something else. Raises ValueError on a bad
    value: nothing is to be started, and the command says why."""
    ui = importlib.import_module("talos_ui_record")
    port = ui.configured_port(read_json(os.path.join(home, "talos.pipeline.json")))
    if not port or ui.port_free(port):
        return 0
    try:
        if time.time() - os.stat(os.path.join(home, START_LOCK)).st_mtime <= START_STALE_S:
            return 0
    except OSError:
        pass
    return port


def board_url(provider, repo, az):
    board = section("board")
    if board.get("enabled") is False:
        return ""
    if plain_url(board.get("url")):
        return board["url"]
    if provider == "azure":
        org, project = text(az.get("org_url")).rstrip("/"), text(az.get("project"))
        team, name = text(board.get("azure_team")), text(board.get("azure_board"))
        if org and project and team and name:
            url = "%s/%s/_boards/board/t/%s/%s" % (org, *(urllib.parse.quote(p, safe="") for p in (project, team, name)))
            return url if plain_url(url) else ""
    elif provider == "gitlab":
        base = importlib.import_module("talos-map").locate(provider, repo, remote, "", "")[2].issues
        url = base + "/-/boards" if base else ""
        return url if plain_url(url) else ""
    return ""


def link_parts():
    """The link suffix, "" when links are off. Never raises. The dashboard
    always has a segment: the link when a server recorded itself, a link to the
    saved address (or `starting`) when this draw started one, `port N busy`
    when the pinned port is taken (#1296), and the command that starts one
    where nothing is to be started (#1237, #1287, #1338)."""
    if os.environ.get("TALOS_STATUSLINE_LINKS") == "0":
        return ""
    vcs = section("vcs")
    provider, repo = text(vcs.get("provider")), text(vcs.get("repo")) or text(cfg.get("repo"))
    az = vcs.get("azure") if isinstance(vcs.get("azure"), dict) else {}
    try:
        url = dashboard_url(provider, repo, az)
    except Exception as e:
        dbg("dashboard link: %s" % type(e).__name__)
        url = ""
    state = "dashboard: talos.sh ui"
    label = "dashboard ↗"
    if not url:
        try:
            busy = pinned_port_busy()
            if busy:
                state = "dashboard: port %d busy" % busy
            elif start_dashboard():
                state = "dashboard: starting"
                saved = saved_address()
                if saved:
                    name = map_page(provider, repo, az)
                    url = importlib.import_module("talos_ui_record").url(
                        saved["port"], saved["token"], "/map/" + name if name else "/")
                    label = "dashboard ↗ starting"
        except Exception as e:
            dbg("dashboard start: %s" % type(e).__name__)
    out = " · " + (osc(url, label) if url else state)
    try:
        url = board_url(provider, repo, az)
    except Exception as e:
        dbg("board link: %s" % type(e).__name__)
        url = ""
    if url:
        out += " · " + osc(url, "board ↗")
    return out


def idle(msg):
    """No active issue: `talos idle` and the links in a repo with a Talos config, else nothing."""
    if not has_config:
        bye(msg)
    sys.stdout.reconfigure(encoding="utf-8")
    print("talos idle" + profile_part() + link_parts())
    bye(msg)


# ── the events log ────────────────────────────────────────────────────────
rel = cfg.get("events", {}).get("path")
rel = rel if isinstance(rel, str) and rel else "talos/events.jsonl"
if os.path.isabs(rel):
    idle("events.path must be relative to the git common dir")
log = os.path.normpath(os.path.join(common, rel))
if log != common and not log.startswith(common.rstrip("/") + "/"):
    idle("events.path leaves the git common dir")
if not os.path.realpath(os.path.dirname(log)).startswith(os.path.realpath(common)):
    idle("events.path resolves outside the git common dir")
try:
    fd = os.open(log, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
except OSError:
    idle("no log")
with os.fdopen(fd, "rb") as f:
    st = os.fstat(f.fileno())
    if not stat.S_ISREG(st.st_mode) or st.st_size > LOG_MAX:
        idle("log is not a regular file within the size cap")
    if st.st_size > LOG_TAIL:
        f.seek(st.st_size - LOG_TAIL)
        f.readline()
    raw = f.read()

recs = []
for line in raw.split(b"\n"):
    if line.startswith(b"{"):
        try:
            d = json.loads(line)
        except ValueError:
            continue
        if isinstance(d, dict):
            recs.append(d)


def issue_of(rec):
    n = rec.get("issue")
    return n if isinstance(n, int) and not isinstance(n, bool) and n > 0 else None


prefixes = os.environ.get("TALOS_BRANCH_PREFIX_ALT", "")  # the shared list, pipeline-contract.sh
m = re.match(r"(?:%s)/issue-([0-9]{1,9})(?:-|$)" % prefixes, branch) if re.fullmatch(r"[a-z]+(\|[a-z]+)*", prefixes) else None
issue = int(m.group(1)) if m else next((issue_of(r) for r in reversed(recs) if issue_of(r)), None)
if issue is None:
    idle("no active issue")
evs = [r for r in recs if issue_of(r) == issue]
if any(r.get("event") == "merged" for r in evs):
    idle("issue is merged")


# ── stage state ───────────────────────────────────────────────────────────
def ts_epoch(ts):
    try:
        return calendar.timegm(time.strptime(ts[:19], "%Y-%m-%dT%H:%M:%S"))
    except (TypeError, ValueError):
        return 0


last_done, starts = {}, []   # role -> (index, passing); (index, stage, ts) of fresh stage_starts
for i, r in enumerate(evs):
    ev, role = r.get("event"), r.get("role")
    if ev == "stage_start" and isinstance(r.get("stage"), str):
        if time.time() - ts_epoch(r.get("ts")) <= STALE_S:
            starts.append((i, r["stage"], r.get("ts")))
    elif ev == role and role != "orchestrator":
        verdict = r.get("verdict")
        last_done[role] = (i, not (isinstance(verdict, str) and FAILING.search(verdict.upper())))

dev_i = last_done.get("developer", (-1, False))[0]
running = {}   # stage -> (index, ts) of its newest start after its last finish
for i, stage, ts in starts:
    if i > last_done.get(stage, (-1, 0))[0]:
        running[stage] = (i, ts)


def finished(role):
    d = last_done.get(role)
    if not d or not d[1]:
        return False
    if role in GATES:
        return d[0] > dev_i
    if role == "developer":
        return not any(last_done[g][0] > d[0] and not last_done[g][1] for g in GATES if g in last_done)
    return True


touched = set(last_done) | set(running)


def state(name):
    """done, running or pending; None when the stage has no dot."""
    if name == "merge":
        return "pending"
    members = [r for r in GROUPS[name] if role_on(r)]
    if not members:
        return None
    if any(r in running for r in members):
        return "running"
    if all(finished(r) for r in members):
        return "done"
    later = [r for s in ORDER[ORDER.index(name) + 1:] for r in GROUPS[s]]
    if name in ("validator", "pm") and not touched & set(members) and touched & set(later):
        return None   # never ran, and a later stage has begun: skipped
    return "pending"


dots, first_pending = "", None
for name in ORDER:
    s = state(name)
    if s is None:
        continue
    dots += {"done": "●", "running": "◐", "pending": "○"}[s]
    if s == "pending" and first_pending is None:
        first_pending = next((r for r in GROUPS[name] if role_on(r) and not finished(r)), name)

label = clean_label(max(running, key=lambda k: running[k][0]) if running else first_pending or "done")

# ── tokens: recorded, plus the transcript usage while a stage runs ─────────────
total = 0
for r in evs:
    if r.get("role") != "orchestrator":
        total += fmt.as_count(r.get("tokens")) or 0


def read_stdin_json():
    # fd 3 is the harness's stdin (the bash above saved it; python's own stdin
    # is this program). A terminal or a pipe that stays silent gives {}.
    buf, end = b"", time.time() + 0.3
    try:
        if os.isatty(3):
            return {}
        while len(buf) < 1 << 20 and time.time() < end:
            if not select.select([3], [], [], max(end - time.time(), 0))[0]:
                break
            chunk = os.read(3, 65536)
            if not chunk:
                break
            buf += chunk
        d = json.loads(buf.decode("utf-8", "replace"))
    except (OSError, ValueError):
        return {}
    return d if isinstance(d, dict) else {}


def transcript_usage(path, since, seen):
    """Add the usage of the messages stamped at or after `since` to `seen`
    (message id -> its four figures; a repeated id keeps its last, complete,
    ones). The reader is pipeline-spend-format.py's, over the file's tail."""
    try:
        with open(path, "rb") as f:
            fmt.transcript_usage(f, seen, since, TRANSCRIPT_TAIL, path)
    except OSError:
        return


# Cache reads (#604) are never in the total: they are their own figure, shown
# only when an event or the transcript carries one (None = unknown, never 0).
cache_read = None
for r in evs:
    n = fmt.as_count(r.get("cache_read_tokens"))
    if r.get("role") != "orchestrator" and n is not None:
        cache_read = (cache_read or 0) + n

if running:
    tpath = read_stdin_json().get("transcript_path")
    since = min(ts for _, ts in running.values())
    if isinstance(tpath, str) and os.path.isabs(tpath) and tpath.endswith(".jsonl"):
        seen = {}
        transcript_usage(tpath, since, seen)
        floor = ts_epoch(since) - 1
        for sub in sorted(glob.glob(glob.escape(tpath[:-6]) + "/subagents/agent-*.jsonl"))[:64]:
            try:
                if os.path.getmtime(sub) >= floor:
                    transcript_usage(sub, since, seen)
            except OSError:
                continue
        for u in seen.values():
            total += (u["input"] or 0) + (u["output"] or 0) + (u["cache_write"] or 0)
            if u["cache_read"] is not None:
                cache_read = (cache_read or 0) + u["cache_read"]

line = "talos #%d stage: %s %s" % (issue, label, dots)
if total > 0:
    line += " " + fmt.fmt_num(total)
if cache_read is not None:
    line += " · cache read " + fmt.fmt_num(cache_read)
line += profile_part()
line += link_parts()
sys.stdout.reconfigure(encoding="utf-8")
print(line)
PYEOF
exit 0
