#!/usr/bin/env python3
"""talos-settings.py -- the one served dashboard: the fleet view, the map pages
and the settings pages (#1146, editing #1147, projects #1148, raw JSON #1150,
one dashboard #1237).

Run through `talos.sh ui` or `talos.sh settings [--repo DIR] [--port N]
[--no-open]` -- the same server either way, launched by the same code. `--ui`
only changes the link it prints: the project's dashboard page instead of its
settings page. Its routes are `/` the fleet view of every registered project,
`/map/<file>` a map page as talos-map.py wrote it, `/project/<slug>` and
`/global` the settings pages.
A server on 127.0.0.1 only. With `dashboard.remote` in the user-level file
(#1583) the same process binds a second, read-only socket for a Cloudflare
Tunnel: no token, no cookie and no Host rule there, a Cloudflare Access JWT
checked on every request instead (talos_ui_remote.py), GET only for the fleet
view, the /map/ pages, the live-update endpoints and their assets, every page
without a form that posts, and no idle exit. While it runs it records
itself in <TALOS_HOME>/ui.json (talos_ui_record.py) so that a second `talos.sh
ui` prints this server's URL instead of starting another listener, and the
status line can link the dashboard; it removes the record when it exits. It
saves the port and token it bound in <TALOS_HOME>/ui.bind.json and reuses them
when it starts again, so the URL a statusline link or a bookmark holds survives
a restart (#1287). The token belongs to the port it was published on: a server
that could not bind the saved port mints a fresh one for the port it took, so a
URL whose port someone else has taken never grants this server's write access.
The status line may be the one that starts this command. The server stays up
until it is stopped (#1585): `talos.sh ui --stop` (POST /shutdown with the
record's token in X-Talos-Token), the Fleet view's Turn off button (a form
POST /shutdown with the cookie and this server's Origin), or SIGINT/SIGTERM.
A stop writes <TALOS_HOME>/ui.stopped, which keeps the status line autostart
and a `--service` start from starting it again until a plain `talos.sh ui`.
A request that runs over its limit (60 s, a POST 120 s; #1705) ends the process
with exit 1, so that the service manager starts it again: a request can block
for good on a file, a lock or a child process.
The one request that writes a config file is POST /save
(talos_settings_save.py; the checks and moves of talos_settings_raw.py write
nothing); the project list is the map's registry, changed only through
`talos.sh map` (talos_settings_projects.py). It idle-exits only when
TALOS_SETTINGS_IDLE_S is a positive number: then it exits 0 once no request is
in flight and none has ended for that many seconds.

The pages share one header (#1239): the Talos mark, the project switcher (its
first entry "All projects"), two tabs -- Fleet and Global settings on `/` and
`/global`, Dashboard and Settings on a project's pages -- and, on a settings
page, the "Saves to" picker beside the theme switch. A project's settings page
opens with "What runs in this project", then its profiles, a Stages table (one
row per role), the agent-wide keys, and Advanced: every key of the schema table,
grouped as the side menu groups them. Edits go to the "Saves to" target through
the one draft and POST /save; a floating save bar shows while the draft holds a
change.

The form is generated from the schema table in pipeline-defaults.sh. What a page
shows as in effect is what a run uses, so the page asks the loaders instead of
working it out a second time, in the page's scope: `pipeline-config.sh --show`
(each key's value in effect and the layer that set it) and, on a page that shows
what roles run with, `pipeline-agent.sh --resolve-roles`. The server keeps those
answers until something they read changes (talos_ui_answers.py, #1414).
The two JSON files are still re-read on every page, for the per-layer columns and
the edit controls: they say which file holds a value, never which one wins.
"""

import argparse
import atexit
import collections
import copy
import functools
import hmac
import json
import os
import re
import secrets
import selectors
import shutil
import signal
import socketserver
import subprocess
import sys
import threading
import time
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.dont_write_bytecode = True  # no __pycache__ in the install
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import talos_settings_projects
import talos_settings_raw
import talos_settings_save
import talos_mission_control
from talos_judge import default_stage_timeout
from talos_settings_js import APP_JS
from talos_settings_projects import Project, esc, git
from talos_settings_save import read_layer
import talos_ui
import talos_ui_answers
import talos_ui_live
import talos_ui_record
import talos_ui_remote
import talos_fleet
import talos_runs

MAX_BODY = 1 << 20
POSTS = dict(talos_settings_projects.POSTS)  # every POST but /save
POSTS.update(talos_settings_raw.POSTS)
# The header's profile control (#1339): a form post that answers a redirect,
# not a change's JSON, so change() replies what post_profile returns.
POSTS["/profile"] = talos_settings_projects.post_profile
GATE_KEYS = ("merge.forbidden_files", "merge.required_checks", "merge.auto")
# Table rows that name a layer's shape, not a field: `projects.*` is the
# per-project user layer (#1209), written through the header's "Saves to" picker
# ("me, in this project", #1239) or by Raw JSON. A form control of its own would write
# a string over the mapping, so it gets no row and no section.
STRUCTURAL_ROWS = ("projects.*", "dashboard.remote")
ROLES = ("validator", "pm", "developer", "qa", "reviewer", "security",
         "adversarial", "docs", "planner", "designer")
# The Stages table's one-line description of each role (#1239).
ROLE_TEXT = {"validator": "Checks the issue is clear enough to build",
             "pm": "Writes the spec and its acceptance criteria",
             "developer": "Implements the spec and opens the PR",
             "qa": "Runs the acceptance tests on the PR",
             "reviewer": "Reviews the diff for correctness",
             "security": "Reviews the diff for security problems",
             "adversarial": "Tries to break the change",
             "docs": "Updates the docs the change touches",
             "planner": "Splits an epic into issues",
             "designer": "Draws what the issue will build"}
# The Stages columns after On: (column, heading, the role key's name). Model,
# runner and effort are what --resolve-roles answers; timeout follows the chain.
STAGE_COLUMNS = (("model", "Model", "model"), ("runner", "Runner", "runner"),
                 ("effort", "Effort", "effort"), ("timeout", "Timeout", "stage_timeout_s"))
# The side menu (#1239): every top-level section of the schema table in exactly
# one group, in this order; Advanced and Raw JSON follow them. A section the
# table gains later and no group names joins Pipeline, so no key is unreachable.
GROUPS = (("agents-models", "Agents & models", ("agents", "roles", "execution")),
          ("pipeline", "Pipeline", ("base_branch", "repo", "vcs", "pipeline", "identity", "comments",
                                    "markers", "hooks", "events", "map", "dashboard")),
          ("review-gates", "Review gates", ("review", "developer", "docs", "pr")),
          ("verify-tests", "Verify & tests", ("verify", "qa")),
          ("merge-ci", "Merge & CI", ("merge", "ci")),
          ("board-issues", "Board & issues", ("board", "issues")),
          ("notifications", "Notifications", ("notifications",)),
          ("limits-spend", "Limits & spend", ("limits", "spend")))
# The agent-wide keys shown as small cards, each with one line of explanation.
AGENT_WIDE = (("agents.context_window", "Context window",
               "Caps a stage's auto-compaction window, in tokens."),
              ("agents.provider_down_s", "Provider cooldown",
               "Seconds a provider that failed is passed over before it is tried again."))
# Where `--show` says the profile was chosen, in the summary's words.
CHOSEN_IN = {"user-project": "your user file for this project", "repo": "the repo file",
             "global": "the global file", "env": "the environment (TALOS_PROFILE)"}
# The Saves to targets of a project page (#1239), as the header lists them.
SAVES_TO = (("repo", "this project, committed"), ("me", "me, in this project"), ("all", "me, everywhere"))
# Besides whitespace, the characters that end a profile URL's token (#1251).
URL_STOP = frozenset('"<>\\`{}|^')
# The last link of a re-stamp chain, after agents.roles.<r>.<k> and agents.<k>.
EXTRA_LINK = {"restamp_model": "agents.model", "restamp_effort": "agents.effort"}
COOKIE = "talos_settings"
STOPPED_PAGE = ('<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Talos dashboard</title>'
                '</head><body><p>Dashboard turned off. Start it again with talos.sh ui.</p></body></html>')
MASKED = talos_settings_save.MASKED
CSP = "default-src 'self'; frame-ancestors 'none'"
# The remote socket's GET paths (#1583), besides /map/<name>.html: the fleet
# view, the live-update endpoints and the assets those pages load. Every other
# path and every method but GET is 404 there.
REMOTE_PATHS = frozenset(("/", "/live.js", "/changed", "/alive", "/style.css", "/favicon.svg",
                          "/menus.js", "/ui.js", "/app.js"))
# A form that posts, cut from every page the remote socket serves: a saved map
# page carries the profile forms, and nothing there can be written.
POST_FORM = re.compile(r"<form\b[^>]*\bmethod\s*=\s*[\"']?post\b.*?</form>", re.I | re.S)
# The map pages are written as self-contained files: all their styling is
# inline, and a header CSP ands with the page's own meta CSP -- a stricter
# header cannot be relaxed from inside the page. Only /map/ responses carry
# this one; the settings pages load nothing but /style.css.
MAP_CSP = "default-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'"
# The design system lives in talos_ui.SETTINGS_CSS (shared with the map page:
# one token block, no drift; system fonts, fully offline).
CSS = talos_ui.SETTINGS_CSS + talos_mission_control.MC_CSS + talos_mission_control.MC_SERVED_CSS

# ── the resolvers, asked at most once per page render (#1238) ────────────────
# The two helpers that decide what a run uses. A page shows their answer and
# never re-derives a precedence of its own, so a page and a run in the same
# checkout cannot disagree about the projects.<slug> layer (#1209), a profile's
# roles (#1215) or a role's own profile (#1214).
CONFIG_SH = os.path.join(HERE, "pipeline-config.sh")
AGENT_SH = os.path.join(HERE, "pipeline-agent.sh")
RESOLVER_TIMEOUT_S = 60
UNAVAILABLE = "-"  # an in-effect cell with no resolver answer to show
# `--show`'s layer names, renamed for the page: the repo file is the "project".
# An unknown layer name passes through as the loader wrote it.
LAYERS = {"env": "env", "user-project": "user-project", "repo": "project", "global": "global"}
# The label of a layer. `env` names the variable it read, so it is not here;
# "user file" is completed with the slug the layer belongs to.
LAYER_LABEL = {"user-project": "user file", "project": "project", "global": "global",
               "profile": "global", "project-profile": "project", "user-project-profile": "user file",
               "derived": "derived from merge.required_checks", "default": "default",
               "unavailable": "unavailable"}
# A table row that names a parent the loader does not list: `verify` is the
# file's `verify.commands`, so its in-effect value is read under that key.
KEY_ALIAS = {"verify": "verify.commands"}
# `--show` writes an env reference as `env:NAME (set)`; the page shows it as the
# file holds it (#1169), so the note is dropped when the map is built.
ENV_REF_NOTE = re.compile(r" \((?:set|unset|denied)\)\Z")
# The role cells only `--resolve-roles` can answer; the rest follow the keys.
RESOLVED_COLUMNS = talos_mission_control.RESOLVED_COLUMNS

Row = collections.namedtuple("Row", "key type default derived env scope")
Found = collections.namedtuple("Found", "value layer key")


def first_line(text):
    """The first non-empty line of a resolver's message, for one banner."""
    for line in (text or "").splitlines():
        if line.strip():
            return line.strip()
    return "no message"


def run_resolver(argv, cwd, env):
    """One resolver call: (rc, stdout, stderr), or None when it could not run.
    stdin is the null device and the clock is bounded: a page must never hang on
    a helper waiting for a terminal, or on a runner that never answers."""
    try:
        done = subprocess.run(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                              capture_output=True, text=True,
                              timeout=talos_mission_control.call_timeout(RESOLVER_TIMEOUT_S))
    except (OSError, subprocess.TimeoutExpired):
        return None
    return done.returncode, done.stdout, done.stderr


ANSWERS = talos_ui_answers.Answers(run_resolver, HERE)


def parse_show(text):
    """`pipeline-config.sh --show`'s `key<TAB>value<TAB>layer` lines into
    {key: (value, layer)}. The loader escapes the control characters of a value,
    so three fields per line is exact. A key left at its table default is not
    kept: the page shows the schema table's own default text for it, which says
    more than the loader's raw default line does."""
    out = {}
    for line in (text or "").splitlines():
        fields = line.split("\t")
        if len(fields) != 3:
            continue
        key, value, layer = fields
        if layer == "default":
            continue
        out[key] = (ENV_REF_NOTE.sub("", value), LAYERS.get(layer, layer))
    return out


def parse_show_profiles(shown):
    """`--show --profiles`'s `sources.profiles` row -- the loader's own profile
    names for this checkout -- from the parsed map. Absent when no profile is
    configured, which is the same empty list."""
    found = shown.get("sources.profiles")
    return [one for one in (found[0] if found else "").split(",") if one]


def parse_show_all(text):
    """Every `--show` line as {key: (value, layer)}, the default layer kept and
    the layer named as the loader names it: the summary card reports the
    profile and model exactly as the loader does, a default included (#1239)."""
    out = {}
    for line in (text or "").splitlines():
        fields = line.split("\t")
        if len(fields) == 3:
            out[fields[0]] = (ENV_REF_NOTE.sub("", fields[1]), fields[2])
    return out


def load_table():
    return [Row(*fields) for fields in talos_settings_save.table_rows()]


def dig(obj, parts):
    for part in parts:
        if not isinstance(obj, dict):
            return None
        obj = obj.get(part)
    return obj


def project_profile_parts(slug):
    """The user-file path of the per-project profile choice (#1209): the slug
    is ONE registry key even when it holds dots (a repo named widget.io), so
    the read digs with these parts, never with a split of the dot-path."""
    return ["projects", slug, "agents", "profile"]


def project_profile_key(slug):
    """The same path as a settings-page dot-path (what the Saves to picker's
    "me, in this project" target writes). A dot
    inside the slug is written %2E, and a % itself %25, so the save path's
    split_key recovers the slug as one segment: the dot-path is otherwise
    ambiguous for a dotted slug, and no other segment can hold a percent sign
    (table keys and profile names are narrower, a generated slug is
    [A-Za-z0-9._/-]), so the escape cannot collide with any other key."""
    return ".".join(p.replace("%", "%25").replace(".", "%2E")
                    for p in project_profile_parts(slug))


def project_prefix(slug):
    """The dot-path of the user file's projects.<slug> section, escaped as
    project_profile_key escapes it: the "me, in this project" target of the
    Saves to picker (#1239) writes under it."""
    return ".".join(p.replace("%", "%25").replace(".", "%2E") for p in ["projects", slug])


@functools.lru_cache(maxsize=None)
def runner_rows():
    """(id, display name) of every runner Talos supports, from TALOS_RUNNERS in
    pipeline-contract.sh: the one list the adapter's case arms and the docs
    table are checked against, so the New profile card offers no other."""
    out = subprocess.run(
        ["bash", "-c", '. "$1" && printf "%s\\n" "${TALOS_RUNNERS[@]}"', "talos-settings",
         os.path.join(HERE, "pipeline-contract.sh")],
        stdout=subprocess.PIPE, stdin=subprocess.DEVNULL, check=True).stdout.decode("utf-8")
    return tuple(tuple(line.split("|", 1)) for line in out.splitlines() if line)


def string_values(obj):
    """Every string value in obj, nested dicts and lists included, in order."""
    if isinstance(obj, str):
        yield obj
    elif isinstance(obj, dict):
        for value in obj.values():
            yield from string_values(value)
    elif isinstance(obj, list):
        for value in obj:
            yield from string_values(value)


def wrap_at_dashes(text):
    """Escaped text that a narrow card wraps after - . / _ rather than mid-word."""
    return re.sub(r"([-./_])", r"\1<wbr>", esc(text))


def endpoint(body):
    """A profile's Endpoint fact (#1251): host[:port] of the first URL in its
    string values, never anything from the user info. None when no value holds a
    URL at all: the profile names no endpoint, which the card reads `none`
    (#1288). "-" when the URL or its port does not parse, or an "@" still follows
    the parsed netloc before the next "/", "?" or "#": the token was cut inside
    the user info (a password holding a space, '"', '}' or '\\'), so fail
    closed."""
    for value in string_values(body):
        starts = [i for i in (value.find("http://"), value.find("https://")) if i >= 0]
        if starts:
            break
    else:
        return None
    start = end = min(starts)
    while end < len(value) and not value[end].isspace() and value[end] not in URL_STOP:
        end += 1
    token = value[start:end]
    try:
        parts = urllib.parse.urlsplit(token)
        port = parts.port
    except ValueError:
        return "-"
    rest = value[start + token.index("//") + 2 + len(parts.netloc):]
    stop = min((i for i in (rest.find(c) for c in "/?#") if i >= 0), default=len(rest))
    host = parts.hostname
    if not host or "@" in rest[:stop]:
        return "-"
    host = "[%s]" % host if ":" in host else host
    return host if port is None else "%s:%d" % (host, port)


def fmt(value):
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, list) and not any(isinstance(v, (dict, list)) for v in value):
        value = ", ".join(fmt(v) for v in value)
    elif isinstance(value, (dict, list)):
        return json.dumps(value, ensure_ascii=False)
    return str(value) if str(value) else "(empty)"


def global_config_path():
    home = os.environ.get("TALOS_HOME") or os.path.join(os.environ.get("HOME", ""), ".talos")
    return os.path.join(home, "talos.pipeline.json")


# A map page's file name, as the registry records it and as /map/ serves it:
# a plain html name, nothing that could climb out of the maps directory.
MAP_PAGE = re.compile(r"[A-Za-z0-9._-]+\.html")


def maps_dir():
    """The directory `talos.sh map` writes its pages to, beside the global file."""
    return os.path.join(os.path.dirname(global_config_path()), "maps")


def ui_path(project):
    """The path of the `ui=` start line (#1213): the dashboard page of the
    checkout the command ran in -- the registry entry's file, used only when it
    is a plain page name that exists under the maps directory -- else the fleet
    view, which is the dashboard's root."""
    if not project:
        return "/"
    entry = talos_settings_projects.registry(global_config_path())[0].get(project.slug)
    name = entry.get("file") if isinstance(entry, dict) else None
    if isinstance(name, str) and MAP_PAGE.fullmatch(name) \
            and os.path.isfile(os.path.join(maps_dir(), name)):
        return "/map/" + name
    return "/"


def settings_path(project):
    """The path of the `settings=` start line (#1237): the settings page of the
    checkout the command ran in, when the registry names it and its folder is
    still there -- the page the fleet view links -- else the global page."""
    if not project:
        return "/global"
    entry = talos_settings_projects.registry(global_config_path())[0].get(project.slug)
    if isinstance(entry, dict) and talos_settings_projects.present(entry):
        return talos_settings_projects.url_of(project.slug)
    return "/global"


def start_page(project, ui_mode):
    """The page the start line names: this checkout's dashboard in `ui` mode,
    its settings page in `settings` mode (#1237)."""
    return ui_path(project) if ui_mode else settings_path(project)


def open_url(url, no_open):
    """Hand the URL to the desktop's opener, unless told not to. Best effort: a
    machine with no opener still gets the line it can paste."""
    if no_open or os.environ.get("TALOS_SETTINGS_NO_OPEN") == "1":
        return
    opener = shutil.which("open" if sys.platform == "darwin" else "xdg-open")
    if opener:
        subprocess.Popen([opener, url], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL)


def find_project(repo):
    """--repo DIR, else the checkout the command runs in; None outside one."""
    start = os.path.abspath(repo) if repo else os.getcwd()
    root = git(start, "rev-parse", "--show-toplevel") or (start if repo else "")
    if not root:
        return None
    pointer = os.environ.get("PIPELINE_CONFIG") or ""
    path = pointer
    if not path:  # pipeline-config.sh's lookup: the directory's own file, else the root's
        path = os.path.join(start, "talos.pipeline.json")
        if not os.path.isfile(path):
            path = os.path.join(root, "talos.pipeline.json")
    remote = git(root, "remote", "get-url", "origin")
    parts = [p for p in re.split(r"[/:]", re.sub(r"(\.git)?/*$", "", remote)) if p]
    names = parts[-2:] or [os.path.basename(root)]
    slug = "/".join(re.sub(r"[^A-Za-z0-9._-]", "-", n) for n in names)
    return Project(slug, path, bool(pointer), root)


def field_html(kind, row_type, value, below):
    """The input of one key: value is what the file holds (None when unset),
    below what applies without it."""
    items = below if isinstance(below, list) else None
    hint = "\n".join(fmt(v) for v in items) if items else fmt(below)
    if kind == "bool":
        return '<input type="checkbox"%s><small>inherited: %s</small>' % (
            " checked" if value is not None and fmt(value).lower() == "true" else "", esc(hint))
    if value is None or value == "":
        text = ""
    elif kind == "json":
        text = json.dumps(value, indent=1)
    elif kind == "list" and isinstance(value, list):
        text = "\n".join(fmt(v) for v in value)
    else:
        text = fmt(value)
    if kind in ("int", "float"):
        return '<input type="number" step="%s" value="%s" placeholder="%s">' % (
            "1" if row_type == "int" else "any", esc(text), esc(hint))
    if kind in ("list", "json"):
        if kind == "list" and not items:
            hint = hint.replace(", ", "\n")  # the table's default is one joined string
        # The parser drops the newline after the tag, never one of the value's.
        return '<textarea rows="3" placeholder="%s">\n%s</textarea>' % (esc(hint), esc(text))
    return '<input type="text" value="%s" placeholder="%s">' % (esc(text), esc(hint))


# pipeline-notify.sh's lookups, answered by name: the repo .env's allowed names,
# then each secret by talos_secret_load, with the config values in SINK_<key>.
SINKS_SH = r'''
. "$1" || exit 1
cfg() { local v="SINK_${1//./_}"; printf '%s' "${!v:-}"; }
top="$(git rev-parse --show-toplevel 2>/dev/null)"
talos_dotenv_load "${top:-$PWD}/.env"
found() { [ -z "$2" ] || echo "$1"; }
load() { local said="$1"; shift; talos_secret_load "$@" && echo "$said"; }
load slack-hook SLACK_WEBHOOK_URL notifications.slack.webhook url
load discord-hook DISCORD_WEBHOOK_URL notifications.discord.webhook url
load teams-hook TEAMS_WEBHOOK_URL notifications.teams.webhook url
load slack-token SLACK_BOT_TOKEN notifications.slack.bot_token
load discord-token DISCORD_BOT_TOKEN notifications.discord.bot_token
load buzz-key BUZZ_BOT_PRIVATE_KEY notifications.buzz.bot_key
load buzz-relay BUZZ_RELAY_URL || found buzz-relay "${PIPELINE_BUZZ_RELAY:-$(cfg notifications.buzz_relay)}"
found slack-channel "${PIPELINE_SLACK_CHANNEL:-$(cfg notifications.slack_channel)}"
found discord-channel "${PIPELINE_DISCORD_CHANNEL:-$(cfg notifications.discord_channel)}"
found buzz-channel "${PIPELINE_BUZZ_CHANNEL:-$(cfg notifications.buzz_channel)}"
exit 0
'''


class Config:
    """One page's view: the schema table and the files of one scope."""

    def __init__(self, table, project):
        self.table = table
        self.rows = {row.key: row for row in table}
        self.project = project
        self.global_path = global_config_path()
        self.global_data, problem, base = read_layer(self.global_path)
        self.problems = [problem]
        self.files = {"global": (self.global_path, base)}
        self.project_data = {}
        if project:
            self.project_data, problem, base = read_layer(project.path, required=project.pointed)
            self.problems.append(problem)
            self.files["project"] = (project.path, base)
        # One source of truth for the names: the loader's merged answer, filled
        # in by snapshot() below. Never a second list worked out from the files
        # here -- it would miss the user file's projects.<slug> layer (#1339).
        self.profiles = []
        self.map, self.show_all, self._resolved = None, {}, None
        self._profile_views = {}  # one loader answer per inactive profile, per render (#1288)
        self.snapshot()
        requested = (os.environ.get("TALOS_PROFILE") or "").strip()
        if not requested and self.map is not None:
            # The profile a run here uses, as the loader reports it.
            configured = self.map.get("agents.profile")
            requested = configured[0].strip() if configured and isinstance(configured[0], str) else ""
        self.active = requested if requested in self.profiles else ""
        if requested and not self.active:
            self.problems.append("profile %s is not defined under agents.profiles" % requested)

    def _resolver_scope(self):
        """(root, env) the page asks the loaders in: a project page in the
        checkout itself, so the projects.<slug> layer (#1209), the active
        profile and the environment a run would see all apply, with
        PIPELINE_CONFIG naming the file this project was registered or started
        with; a global or fleet page with root "", an empty directory outside any
        repo."""
        root = self.project.root if self.project and os.path.isdir(self.project.root) else ""
        env = dict(os.environ)
        env.pop("PIPELINE_CONFIG", None)  # it names one checkout's file, maybe not this page's
        if root and self.project.pointed:
            env["PIPELINE_CONFIG"] = os.path.abspath(self.project.path)
        return root, env

    def snapshot(self):
        """`pipeline-config.sh --show` answers every key's value in effect and the
        layer that set it, in the page's scope (_resolver_scope).

        When the loader refuses the config the page still renders: one banner,
        `-` in every in-effect cell, and no role call to hang on (#1238)."""
        root, env = self._resolver_scope()
        shown = ANSWERS.ask(["bash", CONFIG_SH, "--show", "--profiles"], root, env)
        if shown is None or shown[0] != 0:
            self.problems.append("pipeline-config.sh --show failed (%s): %s" % (
                "could not run" if shown is None else "exit %d" % shown[0],
                first_line(shown[2] if shown else "")))
            return
        self.map = parse_show(shown[1])
        self.show_all = parse_show_all(shown[1])
        # The profiles the loader resolves for this checkout: the global
        # agents.profiles with projects.<slug> cascading on top, a project
        # entry overriding a global one by name. --profiles appends the
        # loader's own list to the same call -- a second --dump call would
        # break the one-resolver-call-per-render rule (#1238, #1339).
        self.profiles = parse_show_profiles(self.map)

    @property
    def resolved(self):
        """{role: {column: value}}: what `pipeline-agent.sh --resolve-roles` says
        each role runs with, asked only by a page that shows it (#1414). Read it
        before document(), which shows the banners."""
        if self._resolved is None:
            self._resolved = {}
            if self.map is not None:
                root, env = self._resolver_scope()
                roles = ANSWERS.ask(["bash", AGENT_SH, "--resolve-roles"] + list(ROLES), root, env)
                if roles is None or roles[0] != 0:
                    # The role cells keep the config chain, which is the same loader's
                    # answer for every key the resolver did not have to reach.
                    self.problems.append("pipeline-agent.sh --resolve-roles failed (%s)" % (
                        "could not run" if roles is None else "exit %d" % roles[0]))
                else:
                    self._resolved = talos_mission_control.parse_roles(roles[1])
        return self._resolved

    def profile_show(self, name):
        """`--show` with this profile chosen -- exactly what `TALOS_PROFILE=<name>`
        does for a run -- so a card answers with the value that profile would run
        with and never borrows the active profile's (#1288). Display-only, like
        `talos.sh map`: the loader's own runner-optional escape carries the call
        past a runner CLI this machine has not installed, because a card says
        what the profile runs ON, not whether a run can start here. None when the
        loader refuses the profile outright."""
        root, env = self._resolver_scope()
        env["TALOS_PROFILE"] = name
        env["TALOS_PROFILE_RUNNER_OPTIONAL"] = "1"
        shown = ANSWERS.ask(["bash", CONFIG_SH, "--show"], root, env)
        if shown is None or shown[0] != 0:
            return None
        return parse_show(shown[1])

    def profile_view(self, name):
        """This page as it would render with `name` selected: the same files, the
        same schema, and the map the loader reports for that profile -- one call
        per profile per render, never a second precedence rule here (#1288). The
        active profile's view is the page itself. A profile the loader refuses
        has no map, and its card falls back to the unavailable `-` like any other
        loader failure."""
        if name == self.active:
            return self
        if name not in self._profile_views:
            view = copy.copy(self)
            view.map = self.profile_show(name)
            view.active = name
            self._profile_views[name] = view
        return self._profile_views[name]

    def row(self, key):
        if key in self.rows:
            return self.rows[key]
        parts = key.split(".")
        for row in self.table:
            template = row.key.split(".")
            if "*" in template and len(template) == len(parts) \
                    and all(t in ("*", p) for t, p in zip(template, parts)):
                return row
        return Row(key, "str", "", "-", "-", "any")

    def layer_value(self, layer, key):
        """What one layer holds at key, or None. A layer is default, env, global,
        project, profile:<name> or project-profile:<name>."""
        row = self.row(key)
        if layer == "env":
            return (os.environ.get(row.env) or None) if row.env != "-" else None
        kind, _, profile = layer.partition(":")
        data = self.project_data if kind.startswith("project") else self.global_data
        if kind in ("global", "profile") and row.scope == "repo":
            return None  # the loader drops a repo-only key of the global file
        if kind.startswith("project") and row.scope == "user":
            return None  # and a user-only key of the project file
        parts = key.split(".")
        if profile:
            if parts[0] != "agents" or parts[1] in ("profile", "profiles"):
                return None
            parts = ["agents", "profiles", profile] + parts[1:]
        value = dig(data, parts)
        if key == "verify" and isinstance(value, dict):
            value = value.get("commands")
        return value

    def profile_decided(self, key):
        """Whether the active profile's own body holds this key. `--show` credits
        such a key to the file that defines the profile; knowing it lets the page
        name the profile that decided the value and outline the right column of
        an agent page. It changes no value: those are the loader's (#1238)."""
        parts = key.split(".")
        if not self.active or len(parts) < 2 or parts[0] != "agents" \
                or parts[1] in ("profile", "profiles"):
            return False
        for data in (self.project_data, self.global_data):
            body = dig(data, ["agents", "profiles", self.active])
            if isinstance(body, dict) and dig(body, parts[1:]) is not None:
                return True
        return False

    def profile_layer(self, key, layer):
        """The loader's layer for key, marked with the active profile when that
        profile's own body holds the key."""
        if not self.profile_decided(key):
            return layer
        prefix = {"global": "profile:", "project": "project-profile:",
                  "user-project": "user-project-profile:"}.get(layer)
        return prefix + self.active if prefix else layer

    def descendants(self, key):
        """The map keys --show reports under `key.`: a file holds a mapping at
        `key`, and the loader flattens it to its leaves."""
        if self.map is None:
            return []
        prefix = key + "."
        return sorted(name for name in self.map if name.startswith(prefix))

    def subtree(self, key):
        """(value, layer) rebuilt from the resolver's own leaves when a file holds
        a mapping at `key`, so `--show` has no row for the parent. The leaves are
        already the loader's answer -- this only reassembles their shape, and
        names the layer of the first of them (#1238)."""
        out = {}
        layer = None
        for name in self.descendants(key):
            value, hit_layer = self.map[name]
            if layer is None:
                layer = hit_layer
            node, parts = out, name[len(key) + 1:].split(".")
            for part in parts[:-1]:
                if not isinstance(node.get(part), dict):
                    node[part] = {}
                node = node[part]
            node[parts[-1]] = value
        return (out, layer) if layer is not None else (None, None)

    def lookup(self, key):
        """(value, layer) the loader reports for key, else None when nothing sets
        it. This one map read is the whole precedence rule of the page: the
        ordering, the profile overlay and the per-project layer are the loader's
        to work out and already worked out when --show answered (#1238)."""
        if self.map is None:
            return None
        hit = self.map.get(key) or (self.map.get(KEY_ALIAS[key]) if key in KEY_ALIAS else None)
        if hit is None:
            value, layer = self.subtree(key)
            return (value, self.profile_layer(key, layer)) if value is not None else None
        value, layer = hit
        if self.row(key).type == "list" and not value.startswith("{"):
            # --show joins a list with the two characters `\n`; a mapping of its
            # own (a list row the file holds as an object) is shown as written.
            value = value.split("\\n") if value else []
        return value, self.profile_layer(key, layer)

    def default_text(self, key):
        row = self.row(key)
        if row.default:
            return row.default.replace("\\n", ", ")
        if key.endswith("model"):
            return "session default"
        return "derived" if row.derived == "derived" else "unset"

    def find(self, keys):
        """The value in effect along a fallback chain of keys (role key first).
        A chain moves past an empty value, as the resolvers do; a key on its own
        keeps it as a setting. The chain is the page's own shape (a role key
        falling back to agents.<k>); every answer on it is the loader's."""
        if self.map is None:
            return Found(UNAVAILABLE, "unavailable", keys[-1])
        for key in keys:
            hit = self.lookup(key)
            if hit and (len(keys) == 1 or hit[0] not in ("", [])):
                return Found(hit[0], hit[1], key)
        return Found(self.default_text(keys[-1]), "default", keys[-1])

    def effective(self, key):
        """One key's value in effect, with the values the loader derives."""
        if key == "verify.qa_mode":
            return self.qa_mode(key)
        link = EXTRA_LINK.get(key[len("agents."):]) if key.startswith("agents.") else None
        return self.find([key, link] if link else [key])

    def qa_mode(self, key):
        """pipeline-config.sh's _qa_mode: ci needs merge.required_checks. The one
        key whose value --show does not carry, so the page carries the rule."""
        if self.map is None:
            return Found(UNAVAILABLE, "unavailable", key)
        checks = self.lookup("merge.required_checks")
        has_checks = bool(checks and isinstance(checks[0], list) and checks[0])
        hit = self.lookup(key)
        if hit is None:
            return Found("ci" if has_checks else "local", "derived" if has_checks else "default", key)
        if hit[0] == "ci" and not has_checks:
            return Found("local", "derived", key)
        return Found(hit[0], hit[1], key)

    def chain(self, role, name):
        keys = ["agents.roles.%s.%s" % (role, name), "agents.%s" % name]
        return keys + ([EXTRA_LINK[name]] if name in EXTRA_LINK else [])

    def role_names(self):
        return [r.key[len("agents.roles.*."):] for r in self.table if r.key.startswith("agents.roles.*.")]

    def source(self, found):
        """The label of the layer the loader credited, from one fixed mapping
        (#1238): the page renames what --show says, it never works out for itself
        where a value came from."""
        kind, _, profile = found.layer.partition(":")
        if kind == "env":
            return "env %s" % self.row(found.key).env
        label = LAYER_LABEL.get(kind, kind)
        if label == "user file":
            label = "user file projects.%s" % (self.project.slug if self.project else "-")
        return label + (" (profile %s)" % profile if profile else "")

    def layer_name(self, layer):
        """An agent page's layer column heading: which file holds the value, one
        of the layers the page lists, never which one wins."""
        kind, _, profile = layer.partition(":")
        if kind == "env":
            return "env"
        return {"default": "default", "global": "global", "project": "project",
                "profile": "profile", "project-profile": "project profile"}.get(kind, kind) \
            + (" " + profile if profile else "")

    def shown(self, key, value):
        """A file's value as the form pages may show it: of a secret-typed key,
        only an env:NAME reference."""
        if self.row(key).type != "secret" or talos_settings_save.is_reference(value):
            return value
        return MASKED

    def shown_found(self, found):
        """The same for a value in effect; the table's own default and the
        resolver-unavailable dash are not values a file holds."""
        return found.value if found.layer in ("default", "unavailable") else self.shown(found.key, found.value)

    def value_span(self, found, text=None):
        # Bold when set at the scope being viewed, grey italic when inherited.
        mine = ("project", "project-profile") if self.project else ("global", "profile")
        style = "set" if found.layer.partition(":")[0] in mine else "inherited"
        return '<span class="value %s">%s</span>' % (
            style, esc(fmt(self.shown_found(found)) if text is None else text))

    # ── edit controls (#1147) ────────────────────────────────────────────────
    def target_layer(self, file, profile):
        """The layer a control writing to `file`, under `profile`, fills."""
        if profile:
            return ("project-profile:" if file == "project" else "profile:") + profile
        return "project" if file == "project" else "global"

    def inherited(self, file, keys, profile=""):
        """What a field's placeholder shows: the value in effect once this
        control's own entry is gone. The in-effect value is the loader's map, so
        what is dropped is that map's entry for the layer this control writes --
        the entry above it stays exactly as the loader reported it (#1238)."""
        key, target = keys[0], self.target_layer(file, profile)
        saved = {}
        for name in [key] + self.descendants(key):
            hit = self.map.get(name) if self.map is not None else None
            if hit is not None and self.profile_layer(name, hit[1]) == target:
                saved[name] = self.map.pop(name)
        try:
            return self.find(keys) if len(keys) > 1 else self.effective(keys[0])
        finally:
            if saved and self.map is not None:
                self.map.update(saved)

    def target_attrs(self, file, parts, row):
        """What the user file holds for a project page's field, for the other
        two Saves to targets (#1239): data-old-me under projects.<slug>,
        data-old-all at its top level. data-repo marks a key the loader reads
        from the repo file only, which neither of them may take."""
        if file != "project" or not self.project:
            return ""
        out = ""
        if row.scope == "repo":
            out += " data-repo"
        for name, path in (("me", ["projects", self.project.slug] + list(parts)), ("all", list(parts))):
            value = dig(self.global_data, path)
            if path == ["verify"] and isinstance(value, dict):
                value = value.get("commands")
            if value is not None:
                out += ' data-old-%s="%s"' % (name, esc(json.dumps(self.shown(row.key, value))))
        return out

    def control(self, file, keys, profile=""):
        """The field that writes keys[0] (under the profile, when one is named)
        to a file. Its placeholder is the inherited value."""
        key = keys[0]
        row = self.row(key)
        parts = key.split(".")
        if file == "global" and row.scope == "repo":
            return "<small>read-only: set per project</small>"
        if profile:
            if parts[0] != "agents" or parts[1] in ("profile", "profiles"):
                return "<small>not a profile key</small>"
            parts = ["agents", "profiles", profile] + parts[1:]
        if self.files[file][1] is None:
            return "<small>read-only: the file cannot be read</small>"
        if "*" in parts:
            entry = '<textarea class="new" rows="2" placeholder="one item per line"></textarea>' \
                if row.type == "list" else '<input class="new" placeholder="value">'
            # data-repo: a key the loader reads from the repo file only, which
            # the two user-file "Saves to" targets refuse, as for any field.
            repo = " data-repo" if file == "project" and self.project and not profile \
                and row.scope == "repo" else ""
            return ('<span class="add" data-file="%s" data-prefix="%s" data-type="%s"%s>'
                    '<input class="name" placeholder="name">%s<button type="button">Add</button></span>'
                    % (file, esc(".".join(parts[:parts.index("*")]) + "."), esc(row.type), repo, entry))
        data = self.global_data if file == "global" else self.project_data
        value = dig(data, parts)
        if key == "verify" and isinstance(value, dict):
            value = value.get("commands")
        elif key == "verify.commands" and isinstance(data.get("verify"), list):
            value = data["verify"]
        kind = row.type if row.type in ("bool", "int", "float", "list") else "str"
        if key == "verify.targeted_commands" or isinstance(value, dict) \
                or (isinstance(value, list) and any(isinstance(v, (dict, list)) for v in value)):
            kind = "json"
        held = value  # what data-old says the file holds
        if row.type == "secret" and value is not None and not talos_settings_save.is_reference(value):
            # The mask stands for it and the field stays empty: untouched, no change.
            kind, held, value = "str", MASKED, None
        old = "" if held is None else ' data-old="%s"' % esc(json.dumps(held))
        below = self.shown_found(self.inherited(file, keys, profile))
        field = field_html(kind, row.type, value, below)
        extra = "" if profile else self.target_attrs(file, parts, row)
        return ('<span class="edit" data-file="%s" data-path="%s" data-type="%s"%s%s>%s'
                '<button type="button" class="clear" title="remove from this file">&times;</button></span>'
                % (file, esc(".".join(parts)), kind, old, extra, field))

    def side_by_side(self, key):
        out = []
        for layer in ("global", "project"):
            value = self.layer_value(layer, key)
            out.append("-" if value is None else fmt(self.shown(key, value)))
        return out

    # ── pages ────────────────────────────────────────────────────────────────
    def other_view(self, raw):
        """The raw JSON page's link back to its scope's form."""
        slug = self.project.slug if self.project else ""
        if raw:
            href, label = talos_settings_projects.url_of(slug) if slug else "/global", "Form"
        else:
            href = "/json?project=" + urllib.parse.quote(slug, safe="") if slug else "/json?file=global"
            label = "Raw JSON"
        return '<a class="btn mini" href="%s"%s>%s</a>' % (esc(href), talos_ui.link_attrs(href), label)

    def tabs(self, page):
        """The header's two tabs (#1239): Dashboard and Settings on a project's
        pages, Fleet and Global settings everywhere else."""
        if self.project:
            entry = talos_settings_projects.registry(self.global_path)[0].get(self.project.slug)
            name = entry.get("file") if isinstance(entry, dict) else None
            href = "/map/" + name if isinstance(name, str) and MAP_PAGE.fullmatch(name) else ""
            return talos_ui.tabs_html((
                ("dashboard", "Dashboard", href, False, ""),
                ("settings", "Settings", talos_settings_projects.url_of(self.project.slug), True,
                 talos_ui.GEAR_SVG)))
        return talos_ui.tabs_html((("fleet", "Fleet", "/", page == "fleet", ""),
                                   ("global", "Global settings", "/global", page != "fleet",
                                    talos_ui.GEAR_SVG)))

    def live_issue(self):
        """The issue of a live lane in this project (#1339): None when none
        runs, the issue number when one does, "unknown" when that cannot be
        told. Read once per page render; the switch endpoint checks every
        registered repository, this only the page's own."""
        if not hasattr(self, "_live"):
            self._live = None
            if self.project:
                try:
                    found = talos_settings_save.live_targets(self.global_path, self.project, False)
                    self._live = found[0][1] if found else None
                except talos_settings_save.Refused:
                    self._live = "unknown"
        return self._live

    def profile_control(self):
        """The header's profile control (#1339), right after the tabs on a
        project's page: a details dropdown naming the profile this project
        resolves, and one form per profile of its merged config. It is
        disabled, with the reason, while a run is live: the config guard would
        stop that run on the write (#1317). No script is needed."""
        if not self.project:
            return ""
        live = self.live_issue()
        off = live is not None
        reason = ("A run is in flight; switch when it ends" if live != "unknown"
                  else "Cannot tell whether a run is going; reload the page")
        forms = "".join(
            '<form method="post" action="/profile"><input type="hidden" name="project" value="%s">'
            '<input type="hidden" name="profile" value="%s"><button type="submit" class="item" '
            'data-switch-profile="%s" aria-current="%s"%s><span class="nm">%s</span>%s</button></form>'
            % (esc(self.project.slug), esc(name), esc(name),
               "true" if name == self.active else "false", " disabled" if off else "", esc(name),
               ' <span class="meta">in use</span>' if name == self.active else "")
            for name in self.profiles)
        return ('<details class="dd profile-dd%s"><summary class="dd-btn"%s>Profile: %s'
                '<span class="caret"></span></summary><div class="ddp">%s%s</div></details>' % (
                    " disabled" if off else "", ' aria-disabled="true"' if off else "",
                    esc(self.active or "none"),
                    '<div class="hint">%s</div>' % esc(reason) if off else "", forms))

    def saves_to(self):
        """The header's "Saves to" picker (#1239): where an edit of a project
        page lands -- the repo file (committed), the user file's
        projects.<slug> section (#1209, never committed) or the user file's top
        level. The global page has one place to save to, so it says so."""
        unreadable = self.files["global"][1] is None
        if not self.project:
            return ('<label class="saves-to">Saves to <select id="saves-to" disabled '
                    'aria-label="Where an edit is saved"><option value="all">me, everywhere</option>'
                    '</select></label>')
        mine = dig(self.global_data, ["projects", self.project.slug])
        chosen = "me" if isinstance(mine, dict) and not unreadable else "repo"
        options = "".join('<option value="%s"%s%s>%s</option>' % (
            value, " selected" if value == chosen else "",
            " disabled" if unreadable and value != "repo" else "", esc(label)) for value, label in SAVES_TO)
        return ('<label class="saves-to">Saves to <select id="saves-to" data-prefix="%s" '
                'aria-label="Where an edit is saved">%s</select></label>'
                % (esc(project_prefix(self.project.slug)), options))

    def document(self, title, scope, body, editable=True, raw=False, page="settings", extra_header="", stamp=None):
        banners = "".join('<p class="banner">%s</p>' % esc(p) for p in self.problems if p)
        files = {name: {"path": path, "sha256": base} for name, (path, base) in self.files.items()
                 if base is not None}
        # Every header piece is a data-piece span (#1359): the Mission Control
        # test checks the order #1339 shipped -- brand, switcher, tabs, profile,
        # then the updated meta, the lanes-live chip and the theme switch.
        # Each piece is marked in place, never wrapped: the tabs and the profile
        # control must stay adjacent (#1339).
        mark = talos_mission_control.mark
        header = (mark(talos_ui.brand_html(), "brand")
                  + mark(talos_settings_projects.picker_html(scope, self.global_path, self.project,
                                                             fleet=page == "fleet"), "switcher")
                  + mark(self.tabs(page), "tabs")
                  + mark(self.profile_control(), "profile")
                  + '<span id="status" role="status"></span>'
                  + (self.other_view(raw) if raw else "")
                  + (mark(self.saves_to(), "saves-to") if editable else "")
                  + extra_header
                  + mark(talos_ui.theme_toggle(), "theme"))
        live = self.live_issue() if editable and self.project else None
        bar = ('<div id="savebar" data-part="save-bar" data-live="%s" hidden>'
               '<span id="savebar-text"></span><span id="savebar-live">%s</span>'
               '<button type="button" id="show-pending" class="btn" aria-expanded="false" aria-controls="pending">'
               'Pending changes</button>'
               '<button type="button" id="discard" class="btn" disabled>Discard</button>'
               '<button type="button" id="save" class="btn primary" disabled>Save</button>'
               '<section id="pending" hidden><h2>Pending changes</h2><ul></ul></section></div>'
               % ("true" if live is not None else "false",
                  "A run is in flight; save when it ends" if live is not None else "")
               if editable else "")
        return ('<!doctype html><html lang="en" data-parts="mission-control"><head><meta charset="utf-8">'
                '<meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>%s'
                '<link rel="stylesheet" href="/style.css">%s<script src="/ui.js" defer></script>%s'
                '<script src="/app.js" defer></script></head>'
                '<body data-files="%s" data-gates="%s" data-project="%s"%s><header class="top" data-part="header">%s</header>'
                '%s<ul id="messages"></ul>'
                '%s%s<div id="toast" role="status"></div></body></html>'
                % (esc(title), talos_ui.ICON_LINK,
                   # first: it reads the page before another script changes it (#1415)
                   '<script src="/live.js" defer></script>' if stamp else "", talos_ui.MENU_SCRIPT,
                   esc(json.dumps(files)), esc(" ".join(GATE_KEYS)),
                   esc(self.project.slug if self.project else ""),
                   ' data-stamp="%s"' % stamp if stamp else "", header, banners, body, bar))

    def key_table(self, keys):
        head = ["Key", "Type", "In effect", "Source"] if self.project else ["Key", "Type", "Value", "Source"]
        if self.project:
            head += ["Global", "Project"]
        head.append("Edit")
        out = ["<table><tr>%s</tr>" % "".join("<th>%s</th>" % h for h in head)]
        for key in keys:
            found = self.effective(key)
            via = "" if found.key == key else " via %s" % found.key
            cells = [esc(self.row(key).type), self.value_span(found), esc(self.source(found) + via)]
            if self.project:
                cells += [esc(v) for v in self.side_by_side(key)]
            if key == "agents.profile":
                cells.append("<small>chosen under Profiles</small>")
            else:
                cells.append(self.control("project" if self.project else "global", [key]))
            out.append('<tr data-key="%s"><th><code>%s</code></th>%s</tr>'
                       % (esc(key), esc(key), "".join("<td>%s</td>" % c for c in cells)))
        return "".join(out) + "</table>"

    def section_keys(self, section):
        """The keys this scope shows for a section; a "*" row expands to the keys
        the files hold, followed by the row as written (it adds one)."""
        keys = []
        for row in self.table:
            if row.key.split(".")[0] != section or row.key.startswith("agents.roles.*."):
                continue
            if row.key in STRUCTURAL_ROWS:
                continue
            if row.scope == ("user" if self.project else "repo"):
                continue  # not settable from this page
            if "*" not in row.key:
                keys.append(row.key)
                continue
            parent = row.key[:-len(".*")]
            names = []
            for data in (self.global_data, self.project_data):
                found = dig(data, parent.split("."))
                if isinstance(found, dict) and (row.scope != "repo" or data is self.project_data):
                    names += [n for n in found if "%s.%s" % (parent, n) not in self.rows]
            keys += ["%s.%s" % (parent, n) for n in dict.fromkeys(names)] + [row.key]
        return keys

    def profile_choice(self):
        """The control of agents.profile: the global file's active profile, or
        the project's own choice. On a project page it writes where "Saves to"
        points, as every field does."""
        file = "project" if self.project else "global"
        value = dig(self.project_data if self.project else self.global_data, ["agents", "profile"])
        current = value if isinstance(value, str) else ""
        names = [""] + self.profiles + ([current] if current and current not in self.profiles else [])
        options = "".join('<option value="%s"%s>%s</option>' % (
            esc(n), " selected" if n == current else "",
            esc(n or ("Use global" if self.project else "(none)"))) for n in names)
        old = "" if value is None else ' data-old="%s"' % esc(json.dumps(value))
        off = " disabled" if self.files[file][1] is None else ""
        return ('<label>%s <span class="edit" data-file="%s" data-path="agents.profile" data-type="str"%s%s>'
                '<select%s>%s</select></span></label>'
                % ("Profile for this project" if self.project else "Active profile", file, old,
                   self.target_attrs(file, ["agents", "profile"], self.row("agents.profile")), off, options))

    def profile_actions(self, name):
        """The global page's buttons of one profile card."""
        busy = name in (self.active, dig(self.global_data, ["agents", "profile"]))
        return ('<p data-name="%s"><button type="button" class="btn mini" data-op="activate">Make active</button> '
                '<button type="button" class="btn mini" data-op="delete_profile"%s>Delete</button></p>'
                '<p data-name="%s"><input placeholder="copy name" maxlength="32"> '
                '<button type="button" class="btn mini" data-op="duplicate_profile">Duplicate</button></p>'
                % (esc(name), " disabled" if busy else "", esc(name)))

    def profiles_part(self):
        """One card per profile (#1239): what it runs on, and where it is used.
        A key the profile does not set shows the value in effect, muted and
        italic, with a chip naming its source; when both files define the same
        profile, a chip on each set key names the file that set it."""
        default = dig(self.global_data, ["agents", "profile"])
        cards = []
        for name in self.profiles:
            g_body = dig(self.global_data, ["agents", "profiles", name])
            p_body = dig(self.project_data, ["agents", "profiles", name])
            bodies = [b for b in (g_body, p_body) if isinstance(b, dict)]
            body = {k: v for b in bodies for k, v in b.items() if v is not None}
            merged = len(bodies) > 1
            # What a field the profile does not set would be UNDER THAT PROFILE:
            # the loader's answer with it chosen, not the active profile's (#1288).
            view = self.profile_view(name)

            def setter(key):
                """Which file's body set this key, when both define the profile."""
                if not merged:
                    return ""
                win = isinstance(p_body, dict) and p_body.get(key) is not None
                return ' <span class="chip %s">%s file</span>' % (
                    "project" if win else "global", "project" if win else "global")

            def fact(label, key):
                """One row of the card: the profile's own value, or the value in
                effect with a chip naming where it comes from."""
                if key in body:
                    return label, "%s%s" % (esc(fmt(body[key])), setter(key))
                found = view.effective("agents." + key)
                if found.layer == "unavailable":
                    return label, UNAVAILABLE
                return label, '<span class="value inherited">%s</span> %s' % (
                    esc(fmt(self.shown_found(found))), self.inherit_chip(found))
            # The two files' profiles merge, so the roles set is the union; a
            # role's own keys merge the same way (the project file wins).
            roles = {}
            for b in bodies:
                for r, v in (b.get("roles") or {}).items() if isinstance(b.get("roles"), dict) else ():
                    roles.setdefault(r, {}).update(v if isinstance(v, dict) else {})
            model = fmt(body["model"]) if "model" in body else ""
            # A role has a model of its own only when it names one, and that
            # name differs from the profile's. fmt("") is "(empty)", never "",
            # so the #1288 guard opened its branch for an entry without a
            # model and read a key that is not there (#1291).
            chips = ""
            for r, v in roles.items():
                own = v.get("model") not in (None, "") and fmt(v["model"]) != model
                chips += '<li class="rchip%s">%s%s</li>' % (
                    " own" if own else "", esc(r),
                    '<i>%s</i>' % wrap_at_dashes(fmt(v["model"])) if own else "")
            ep = endpoint(body)
            # A profile that names no URL runs on no endpoint of its own: the
            # harness default, shown as `none` and marked inherited (#1288).
            ep_html = ('<span class="value inherited">none</span> %s' % self.inherit_chip(
                Found("none", "default", "agents.profiles.%s" % name))) if ep is None else esc(ep)
            facts = [fact("Runner", "runner"), fact("Mode", "mode"), ("Endpoint", ep_html)]
            if model:
                model_html = wrap_at_dashes(model) + setter("model")
            else:
                found = view.effective("agents.model")
                model_html = '<span class="dim">-</span>' if found.layer == "unavailable" else (
                    '<span class="dim">%s</span> %s' % (
                        esc(fmt(self.shown_found(found))), self.inherit_chip(found)))
            pills = ""
            if name == self.active:
                pills += '<span class="pill green"><i></i>%s</span>' % ("active here" if self.project else "active")
            if name == default:
                pills += '<span class="pill soft">global default</span>'
            if self.project:
                if name == self.active:
                    action = ('<button type="button" class="btn mini inuse" data-choose-profile="%s" disabled>'
                              '✓ In use here</button>' % esc(name))
                else:
                    action = ('<button type="button" class="btn mini" data-choose-profile="%s">Use here</button>'
                              % esc(name))
                # Duplicate works here too (#1339): it copies into the file
                # "Saves to" names, as the Global page's control does.
                action += ('<p data-name="%s"><input placeholder="copy name" maxlength="32"> '
                           '<button type="button" class="btn mini" data-op="duplicate_profile">Duplicate</button></p>'
                           % esc(name))
            else:
                action = self.profile_actions(name)
            cards.append('<div class="pcard%s" data-profile="%s"><div class="phead"><h3>%s</h3>%s</div>'
                         '<div class="pmodel"><small>Model</small><b>%s</b></div>'
                         '<dl>%s</dl><div class="proles"><small>Stages it sets%s</small>%s</div>'
                         '<div class="pfoot">%s</div></div>' % (
                             " active" if name == self.active else "", esc(name), esc(name), pills,
                             model_html,
                             "".join("<dt>%s</dt><dd>%s</dd>" % (k, v) for k, v in facts),
                             " · %d" % len(roles) if roles else "",
                             '<ul>%s</ul>' % chips if chips else '<p class="dim">Uses the base stage settings</p>',
                             action))
        return ('<h3>Profiles</h3><p class="choice">%s<small>The profile requested: a run passes over one '
                'it cannot use.</small></p><div class="pcards">%s%s</div>'
                % (self.profile_choice(), "".join(cards) or "<p>No profiles.</p>", self.new_profile_card()))

    def new_profile_card(self):
        """The New profile card (#1339, folding #1297): the last card of the
        grid, on the Global page and on every project page. It creates a profile
        from its fields where "Saves to" points, and names that file first.
        Fields left empty are not written, so the profile inherits them."""
        file = "global"
        if self.project:
            mine = dig(self.global_data, ["projects", self.project.slug])
            file = "project" if self.files["global"][1] is None or not isinstance(mine, dict) else "global"
        runners = "".join('<option value="%s">%s</option>' % (esc(i), esc(n)) for i, n in runner_rows())
        return ('<div class="pcard newpcard" id="new-profile" data-new-profile data-prefix="%s">'
                '<div class="phead"><h3>New profile</h3></div>'
                '<label class="np">Name <input data-field="name" placeholder="profile name" maxlength="32"></label>'
                '<label class="np">Runner <select data-field="runner"><option value="">inherit</option>%s</select></label>'
                '<label class="np">Mode <select data-field="mode"><option value="">inherit</option>'
                '<option value="native">native</option><option value="adapter">adapter</option></select></label>'
                '<label class="np">Model <input data-field="model" placeholder="model"></label>'
                '<label class="np">Endpoint URL <input data-field="endpoint" placeholder="https://host:port/v1"></label>'
                '<p class="to">Saves to <code data-to-file>%s</code></p>'
                '<div class="pfoot"><button type="button" class="btn mini" data-op="create_profile">'
                'Create</button></div></div>' % (
                    esc(project_prefix(self.project.slug)) if self.project else "", runners,
                    esc(self.files[file][0])))

    # ── What runs in this project, and the Stages table (#1239) ─────────────
    def brief(self, found):
        """A source in a few words, for the one line under a Stages value."""
        kind, _, profile = found.layer.partition(":")
        if profile:
            return "profile " + profile
        if kind == "env":
            return "env %s" % self.row(found.key).env
        return {"user-project": "your user file", "project": "this project",
                "global": "global"}.get(kind, LAYER_LABEL.get(kind, kind))

    def inherit_chip(self, found):
        """The chip on an inherited profile-card value: the value and its layer
        are the loader's, the words are brief()'s, and the class picks one of
        the existing chip colours. Nothing here works out precedence (#1238)."""
        kind = found.layer.partition(":")[0]
        cls = {"project": "project", "user-project": "project", "profile": "profile",
               "project-profile": "profile", "default": "default", "env": "env"}.get(kind, "global")
        return '<span class="chip %s">inherited · %s</span>' % (cls, esc(self.brief(found)))

    def src_class(self, found):
        """Which words the CSS puts in front of a source line: a value the
        viewed scope, one of its profiles or the environment set was set;
        anything else was inherited from a layer above. The DOM text stays
        exactly brief()'s -- the phrasing is presentation."""
        kind = found.layer.partition(":")[0]
        if kind in ("profile", "project-profile", "env"):
            return "src-set"
        if kind == ("project" if self.project else "global"):
            return "src-set"
        return "src-inh"

    def role_on(self, role):
        """Whether a stage runs: developer always does; the rest follow roles.<r>."""
        key = "roles.%s" % role
        if key not in self.rows:
            return True
        return fmt(self.find([key]).value).lower() == "true"

    def summary_part(self):
        """"What runs in this project": the profile and model `--show` reports,
        the roles `--resolve-roles` puts elsewhere, and where the profile was
        chosen -- the loaders' answers, never worked out again here (#1238)."""
        if self.map is None:
            return ('<section class="card summary" id="summary"><small class="title">What runs in this '
                    'project</small><h2>Not known: the config loader did not answer</h2></section>')
        profile, layer = self.show_all.get("agents.profile", ("", "default"))
        model = self.show_all.get("agents.model", ("", ""))[0]
        runner = self.show_all.get("agents.runner", ("", ""))[0]
        profile = profile.strip()
        model_text = model or self.default_text("agents.model")
        heading = ("%s profile, on %s" % (profile, model_text)) if profile else "No profile, on %s" % model_text
        differs, unresolved = [], []
        for role in ROLES:
            got = self.resolved.get(role)
            if not got:
                # No answer for this role: it is named as not known, never
                # counted among the stages that run on the profile (#1238).
                unresolved.append('<span data-unresolved="%s">%s</span>' % (esc(role), esc(role)))
            elif got.get("model") != model or got.get("runner") != runner:
                differs.append('<span data-differs="%s">%s on %s with %s</span>'
                               % (esc(role), esc(role), esc(got.get("runner") or "-"),
                                  esc(got.get("model") or "the session default")))
        if len(unresolved) == len(ROLES):
            sentence = ("Which runner and model each stage uses is not known: the role resolver "
                        "did not answer.")
        else:
            sentence = "%s on %s with %s" % (
                "Every stage the role resolver answered for runs" if unresolved else "Every stage runs",
                esc(runner or "-"), esc(model_text))
            if differs:
                sentence += ", except " + ", ".join(differs)
            sentence += "."
            if unresolved:
                sentence += " Not known for %s: the role resolver could not resolve %s." % (
                    ", ".join(unresolved), "it" if len(unresolved) == 1 else "them")
        if profile and layer in CHOSEN_IN:
            sentence += ' The profile is chosen in <span class="where">%s</span>.' % esc(CHOSEN_IN[layer])
        on = sum(1 for role in ROLES if self.role_on(role))
        window = self.effective("agents.context_window")
        base = self.effective("base_branch")
        tiles = (("stages", "Stages on", "%d / %d" % (on, len(ROLES))),
                 ("context", "Context window", fmt(window.value) if window.layer != "default" else "default"),
                 ("base", "Base branch", fmt(base.value)))
        return ('<section class="card summary" id="summary"><small class="title">What runs in this project'
                '</small><h2>%s</h2><p>%s</p>%s<div class="minitiles">%s</div></section>'
                % (esc(heading), sentence, self.runs_part(runner, model), "".join(
                    '<div class="minitile" data-summary="%s"><small>%s</small><b>%s</b></div>'
                    % (name, label, esc(value)) for name, label, value in tiles)))

    def runs_part(self, runner, model):
        """The sentence as rows to scan: one row per runner and model the role
        resolver answered, the profile's own first, its stages as chips; a stage
        that is switched off is struck through. Display only: the sentence above
        stays the record."""
        groups = {}
        for role in ROLES:
            got = self.resolved.get(role)
            if not got:
                continue
            groups.setdefault((got.get("runner") or "-", got.get("model") or "session default"), []).append(role)
        if not groups:
            return ""
        main = (runner or "-", model or "session default")
        order = sorted(groups, key=lambda k: (k != main, -len(groups[k])))
        rows = []
        for key in order:
            chips = "".join('<li class="%s">%s</li>' % ("on" if self.role_on(r) else "off", esc(r))
                            for r in groups[key])
            rows.append('<div class="run%s"><span class="runon"><b>%s</b><em>%s</em></span>'
                        '<ul>%s</ul></div>' % (" main" if key == main else "", wrap_at_dashes(key[1]),
                                               esc(key[0]), chips))
        return '<div class="runs">%s</div>' % "".join(rows)

    def stage_layers(self, keys):
        """Every file's value along a cell's chain: hidden until Show sources."""
        lines = []
        layers = [("global", "global")] + ([("project", "this project")] if self.project else [])
        for layer, label in layers:
            for key in keys:
                value = self.layer_value(layer, key)
                if value is not None:
                    lines.append("<small>%s: %s%s</small>" % (
                        label, esc(fmt(self.shown(key, value))), "" if key == keys[0] else " (%s)" % esc(key)))
        if self.project:
            mine = dig(self.global_data, ["projects", self.project.slug] + keys[0].split("."))
            if mine is not None:
                lines.append("<small>your user file: %s</small>" % esc(fmt(mine)))
        return '<span class="layers" hidden>%s</span>' % ("".join(lines) or "<small>no file sets it</small>")

    def switch_cell(self, role):
        """The On cell: one switch. developer has no roles.<r> key: it always runs."""
        key = "roles.%s" % role
        if key not in self.rows:
            return ('<td data-col="on" data-source="default"><span class="switch">'
                    '<input type="checkbox" role="switch" checked disabled aria-label="%s always runs">'
                    '</span>%s</td>' % (role, self.stage_layers([key])))
        found = self.find([key])
        source = self.source(found)
        file = "project" if self.project else "global"
        held = dig(self.project_data if self.project else self.global_data, ["roles", role])
        old = "" if held is None else ' data-old="%s"' % esc(json.dumps(held))
        off = " disabled" if self.files[file][1] is None or self.map is None else ""
        src = "" if found.layer == "default" else '<small class="src %s">%s</small>' % (
            self.src_class(found), esc(self.brief(found)))
        return ('<td data-col="on" data-source="%s"><span class="edit switch" data-file="%s" data-path="%s" '
                'data-type="switch"%s%s><input type="checkbox" role="switch"%s%s aria-label="Run the %s stage">'
                '</span>%s%s</td>'
                % (esc(source), file, esc(key), old, self.target_attrs(file, ["roles", role], self.row(key)),
                   " checked" if self.role_on(role) else "", off, role, src, self.stage_layers([key])))

    def stage_cell(self, role, column, name):
        """One value cell. Model, runner and effort are what --resolve-roles
        answered; the rest follow the config chain. At rest it shows the value
        and, when a file set it, one short source line; a click opens the
        editor, which the page script builds from the cell's data (#1239)."""
        keys = self.chain(role, name)
        found = self.find(keys)
        text = self.resolved.get(role, {}).get(column) or None if column in RESOLVED_COLUMNS else None
        if column == "timeout" and found.layer == "default":
            text = str(default_stage_timeout(role))
        source = self.source(found)
        if text is None and found.layer == "default":
            shown = '<span class="value dim" title="%s">%s</span>' % (
                esc(self.default_text(keys[-1])), "session default" if column == "model" else "default")
        else:
            shown = '<span class="value pill">%s</span>' % esc(text or fmt(self.shown_found(found)))
        src = "" if found.layer == "default" else '<small class="src %s">%s</small>' % (
            self.src_class(found), esc(self.brief(found)))
        file = "project" if self.project else "global"
        row = self.row(keys[0])
        attrs = ""
        if self.files[file][1] is not None and self.map is not None:
            parts = keys[0].split(".")
            held = dig(self.project_data if self.project else self.global_data, parts)
            hint = fmt(self.shown_found(self.inherited(file, keys)))
            attrs = (' data-edit data-file="%s" data-path="%s" data-type="%s"%s%s data-hint="%s" data-label="%s %s"'
                     % (file, esc(keys[0]), "int" if row.type in ("int", "float") else "str",
                        "" if held is None else ' data-old="%s"' % esc(json.dumps(held)),
                        self.target_attrs(file, parts, row), esc(hint), role, column))
            shown = '<button type="button" class="cellv" aria-label="Edit %s %s">%s</button>' % (
                role, column, shown)
        return '<td data-col="%s" data-source="%s"%s>%s%s%s</td>' % (
            column, esc(source), attrs, shown, src, self.stage_layers(keys))

    def stages_part(self):
        query = "?project=" + urllib.parse.quote(self.project.slug, safe="") if self.project \
            else "?scope=global"
        out = ['<div class="bhead"><h3>Stages</h3><button type="button" class="btn mini" id="show-sources" '
               'aria-pressed="false">Show sources</button></div>'
               '<p class="sintro">What each stage runs on. A stage that sets nothing takes the value '
               'in effect above it. Timeouts are in seconds: 21600 for developer, 7200 for other roles. '
               'Set 0 to turn a timeout off. Slow local models may need a higher value.</p><div class="tablebox">'
               '<table class="stages" id="stages"><tr><th>Stage</th><th>On</th>%s</tr>'
               % "".join("<th>%s</th>" % label for _, label, _ in STAGE_COLUMNS)]
        for role in ROLES:
            cells = [self.switch_cell(role)]
            cells += [self.stage_cell(role, column, name) for column, _, name in STAGE_COLUMNS]
            out.append('<tr data-role="%s"><th scope="row"><a href="/agent/%s%s">%s</a><small class="desc">%s</small></th>%s</tr>'
                       % (role, role, query, role, esc(ROLE_TEXT.get(role, "")), "".join(cells)))
        return "".join(out) + "</table></div>"

    def agent_wide_part(self):
        """The agent-wide keys as small cards, each with one line of what it does."""
        file = "project" if self.project else "global"
        cards = []
        for key, label, text in AGENT_WIDE:
            if key not in self.rows:
                continue
            found = self.effective(key)
            src = "" if found.layer == "default" else '<small class="src %s">%s</small>' % (
            self.src_class(found), esc(self.brief(found)))
            cards.append('<div class="kv" data-kv="%s"><b>%s</b>%s%s<small>%s</small>%s</div>'
                         % (esc(key), esc(label), self.value_span(found), src, esc(text),
                            self.control(file, [key])))
        return '<div class="kvcards">%s</div>' % "".join(cards)

    def group_of(self, section):
        for gid, _, names in GROUPS:
            if section in names:
                return gid
        return "pipeline"

    def mc_settings_part(self):
        """The Mission Control Settings panels (#1359), from the same loader
        answers this page already holds: no extra resolver call."""
        slug = self.project.slug if self.project else None
        root = self.project.root if self.project else ""
        # No resolver call of its own: the flow and the run records are read from
        # the page's `--show` answer and from the files a run wrote (#1238).
        shown = self.show_all
        flow, when, problem = list(talos_mission_control.DEFAULT_FLOW), {}, ""
        if root and os.path.isdir(root):
            flow, when, problem = talos_mission_control.flow_of(shown)
        rec = talos_mission_control.records(root, shown) if root else {"events": [], "judge": None, "observer_last": {}}

        def value(key):
            found = shown.get(key)
            return found[0] if found else ""
        layers = {"global": str(dig(self.global_data, ["agents", "profile"]) or ""),
                  "env": os.environ.get("TALOS_PROFILE", "")}
        if self.project:
            layers["repo"] = str(dig(self.project_data, ["agents", "profile"]) or "")
            layers["project"] = str(dig(self.global_data, ["projects", slug, "agents", "profile"]) or "")
        # The budget guard (pipeline-budget.sh) grants an issue one more limit for
        # each block an owner lifted: one still waiting has not been granted yet.
        tokens, grants = {}, {}
        for e in rec["events"]:
            if isinstance(e.get("issue"), int) and isinstance(e.get("tokens"), int):
                tokens[e["issue"]] = tokens.get(e["issue"], 0) + e["tokens"]
            if e.get("event") == "budget-blocked" and isinstance(e.get("issue"), int):
                grants[e["issue"]] = grants.get(e["issue"], 0) + 1
        judge = rec["judge"]
        stopped = {n for n in judge.blocked if n in grants and next(
            e["event"] for e in reversed(judge.by_issue[n]) if e.get("event") in ("blocked", "budget-blocked")) == "budget-blocked"} if judge else set()
        staged = sorted(set(judge.by_state["In progress"]) | judge.live_issues | set(judge.pr_issues) - judge.merged | stopped) if judge else []
        sinks = self.sinks(value, root if root and os.path.isdir(root) else "")
        home = os.path.dirname(self.global_path)
        return talos_mission_control.settings_panels({
            "slug": slug or "", "show": shown, "profiles": self.profile_facts(rec["events"]), "active": self.active,
            "layers": layers, "files": {"global": self.global_path}, "flow": flow, "when": when, "flow_problem": problem,
            "reorder": bool(self.project and self.files["project"][1] is not None),
            "resolved": self.resolved,
            "texts": dict(ROLE_TEXT, threat="Threat-models a spec that names a risk area"),
            "sources": {role: {name: self.deck_layer(self.find(self.chain(role, name)))
                               for name in ("model", "runner", "effort")} for role in flow if role in ROLES},
            "observers": talos_mission_control.observer_entries(self.project_data),
            "observer_last": rec["observer_last"],
            "in_flight": [{"issue": n, "tokens": tokens.get(n, 0), "stopped": n in stopped,
                           "limits": grants.get(n, 0) + (n not in stopped)} for n in staged],
            "max_tokens": value("limits.tokens_per_issue"), "warn_at": value("limits.warn_at") or 0.8,
            "sinks": sinks, "events": [x for x in re.split(r"(?:\\n|[\s,])+", value("notifications.events")) if x],
            "skills": talos_mission_control.skill_rows(root, home, [r for r in flow if r in ROLES])
            if root and os.path.isdir(root) else [],
            "live": self.live_issue() is not None if self.project else False})

    def sinks(self, value, root):
        """{sink: "configured" | what is missing}. pipeline-secrets.sh itself
        looks each secret up, as it does for pipeline-notify.sh, in a child that
        answers with the names it found: no value comes back here."""
        refs = {key.replace(".", "_"): value(key).split(" ")[0] for key in self.rows if key.startswith("notifications.")}
        env = dict(os.environ, TALOS_HOME=os.path.dirname(self.global_path), **{"SINK_" + k: v for k, v in refs.items()})
        asked = run_resolver(["bash", "-c", SINKS_SH, "sinks", os.path.join(HERE, "pipeline-secrets.sh")], root or "/", env)
        if asked is None or asked[0] != 0:
            return dict.fromkeys(("slack", "discord", "teams", "buzz"), "could not be checked")
        there = set(asked[1].split())

        def sink(name):
            if name + "-hook" in there or {name + "-token", name + "-channel"} <= there:
                return "configured"
            if name + "-channel" in there:
                return "channel set, no key found"
            return "its secret was not found" if refs.get("notifications_%s_webhook" % name) or refs.get(
                "notifications_%s_bot_token" % name) else "not configured"
        lacks = [part for part in ("channel", "key", "relay") if "buzz-" + part not in there]
        return {"slack": sink("slack"), "discord": sink("discord"), "teams": sink("teams"),
                "buzz": "configured" if not lacks else "not configured" if len(lacks) == 3 else "no %s found" % " or ".join(lacks),
                "cmd": "configured" if value("notifications.cmd") else "not configured"}

    @staticmethod
    def deck_layer(found):
        """A Found's layer by the name the deck's legend gives it."""
        return talos_mission_control.layer_name(found.layer)

    def profile_facts(self, events):
        """[{name, runner, ...}] for the deck's profile cards (AC11): each value
        and its layer as the loader answers them with that profile chosen."""
        out = []
        default = str(dig(self.global_data, ["agents", "profile"]) or "")
        for name in self.profiles:
            view = self.profile_view(name)

            def says(key):
                found = view.effective(key)
                text = fmt(found.value) if found.value is not None else ""
                return ("" if text in (UNAVAILABLE, "(unset)", "(empty)") else text, self.deck_layer(found))
            layers = [(dig(data, ["agents", "profiles", name]), layer)
                      for data, layer in ((self.global_data, "global"), (self.project_data, "repo"))]
            bodies = [body for body, _ in layers if isinstance(body, dict)]
            url, origin = says("agents.base_url")
            if url not in ("", "unset"):
                where = (talos_mission_control.mask_url(url), origin)
            else:  # a URL only the runner's own arguments name (#1251)
                where = next(((found, layer) for found, layer in ((endpoint(body), layer) for body, layer in reversed(layers)
                                                                  if isinstance(body, dict)) if found), (url, origin))
            roles = {}
            for body in bodies:
                roles.update(body["roles"] if isinstance(body.get("roles"), dict) else {})
            scores = [e["score"] for e in events if e.get("stage_profile") == name
                      and talos_mission_control.judge_score(e) is not None]
            out.append({"name": name, "active": name == self.active, "default": name == default,
                        "refused": view.map is None,
                        "runner": says("agents.runner"), "mode": says("agents.mode"), "model": says("agents.model"),
                        "endpoint": where,
                        "max_parallel": next((body["max_parallel"] for body in reversed(bodies) if body.get("max_parallel")), ""),
                        "stages": ["%s · %s" % (role, found["model"]) for role, found in sorted(roles.items())
                                   if isinstance(found, dict) and found.get("model")],
                        "score": sum(scores) / len(scores) if scores else None})
        return out

    def scope_page(self, scope, path):
        sections = collections.OrderedDict()
        for row in self.table:
            if row.key in STRUCTURAL_ROWS:
                continue  # a layer's shape is not a section of the form (#1209)
            name = row.key.split(".")[0]
            sections[name] = sections.get(name, 0) + 1
        grouped = collections.OrderedDict((gid, []) for gid, _, _ in GROUPS)
        for name in sections:
            grouped[self.group_of(name)].append(name)
        raw = "/json?project=" + urllib.parse.quote(self.project.slug, safe="") if self.project \
            else "/json?file=global"
        nav = ['<a href="#part-facts" data-group="facts" aria-current="true"><span>What runs here</span></a>'
               '<a href="#part-profiles" data-group="profiles"><span>Profiles</span><span class="count">%d</span></a>'
               % len(self.profiles)]
        for gid, label, _ in GROUPS:
            nav.append('<a href="#grp-%s" data-group="%s"><span>%s</span><span class="count">%d</span></a>'
                       % (gid, gid, esc(label), sum(sections[n] for n in grouped[gid])))
        nav.append('<a href="#part-observers" data-group="observers"><span>Observers</span></a>'
                   '<a href="#part-skills" data-group="skills"><span>Skills</span></a>'
                   '<span class="rule"></span><a href="#advanced" data-group="advanced"><span>Advanced</span></a>'
                   '<a href="%s"%s data-group="raw"><span>Raw JSON</span></a>' % (esc(raw), talos_ui.link_attrs(raw)))
        # The deck shows what is in effect; the editors below it change it. They
        # are folded, and a rail link or a panel's button opens the one it names.
        fold = '<details class="mc-fold"><summary>%s<small>%s</small></summary>%s</details>'
        main = [self.mc_settings_part()]
        main.append(fold % ("Edit agents &amp; models", "profiles, stages, agent-wide keys",
                            (self.summary_part() if self.project else "")
                            + '<section class="card group" id="grp-agents-models"><h2>Agents &amp; models</h2>%s%s'
                            '<h3>Agent-wide</h3><p class="sintro">Keys every stage shares unless its profile '
                            'or role overrides them.</p>%s</section>'
                            % (self.profiles_part(), self.stages_part(), self.agent_wide_part())))
        adv = ['<h2>Advanced</h2><p>Every key, as the side menu groups them.</p>'
               '<p>Global file: <code>%s</code></p>' % esc(self.global_path)]
        if self.project:
            adv.append('<p>Project file: <code id="project-file">%s</code></p>' % esc(self.project.path))
        for gid, label, _ in GROUPS:
            adv.append('<h3%s>%s</h3>' % ("" if gid == "agents-models" else ' id="grp-%s"' % gid, esc(label)))
            for name in grouped[gid]:
                keys = self.section_keys(name)
                table = '<div class="tablebox">%s</div>' % self.key_table(keys) if keys else \
                    "<p>Every key here (%d) is set per project.</p>" % sections[name]
                adv.append('<section id="sec-%s" data-section="%s" data-count="%d"><h4>%s</h4>%s</section>'
                           % (name, name, sections[name], name, table))
        main.append(fold % ("Edit every key", "%d keys in %d groups" % (sum(sections.values()), len(GROUPS)),
                            '<section class="card group" id="advanced">%s</section>' % "".join(adv)))
        body = ('<div class="mc-deck"><aside class="mc-rail"><nav class="side" aria-label="Settings">%s</nav>%s</aside>'
                '<main class="mc-main">%s</main></div>'
                % ("".join(nav), talos_mission_control.layer_legend(), "".join(main)))
        return self.document("Talos settings", scope, body)

    def raw_page(self, scope):
        name = "project" if self.project else "global"
        path = self.files[name][0]
        text, base, problem = talos_settings_raw.read_text(path)
        self.files[name] = (path, base)  # the editor repairs a file the form cannot
        self.problems.append(problem)
        body = talos_settings_raw.body(scope, self.global_path, self.project, text, base is not None)
        return self.document("Talos settings: raw JSON", scope, body, raw=True)

    def targets(self):
        """(id, label, file, profile) of every place an agent page writes."""
        out = [("global", "Global agents.*", "global", "")]
        for name in self.profiles:
            here = isinstance(dig(self.global_data, ["agents", "profiles", name]), dict)
            out.append(("profile:" + name, "Profile " + name, "global" if here else "project", name))
        if self.project:
            out.append(("project", "Project", "project", ""))
        return out

    def target_picker(self, targets, chosen):
        buttons = "".join('<button type="button" data-pick="%s"%s>%s</button> '
                          % (esc(t), ' class="on"' if t == chosen else "", esc(label))
                          for t, label, _, _ in targets)
        writes = "".join(
            '<small data-target="%s"%s>Writes to <code>%s</code>%s</small>' % (
                esc(t), "" if t == chosen else " hidden", esc(self.files[file][0]),
                esc(", under agents.profiles.%s (its roles mapping merges role by role over the base agents.roles)"
                    % profile) if profile else "")
            for t, _, file, profile in targets)
        return '<p class="targets">%s</p>%s' % (buttons, writes)

    def agent_page(self, scope, role):
        layers = ["default", "global"] + ["profile:" + n for n in self.profiles
                                         if isinstance(dig(self.global_data, ["agents", "profiles", n]), dict)]
        if self.project:
            layers.append("project")
            layers += ["project-profile:" + n for n in self.profiles
                       if isinstance(dig(self.project_data, ["agents", "profiles", n]), dict)]
        layers.append("env")
        head = "".join("<th>%s</th>" % esc(self.layer_name(l)) for l in layers)
        chains = [self.chain(role, name) for name in self.role_names()]
        if "roles.%s" % role in self.rows:
            chains.append(["roles.%s" % role])
        if self.project:
            chains.append(["roles.required_when.%s" % role])
        targets = self.targets()
        chosen = "project" if self.project else "global"
        out = ["<main><h1>Agent %s</h1><p>The value in effect is outlined.</p>%s"
               "<table><tr><th>Key</th>%s<th>Edit</th></tr>"
               % (esc(role), self.target_picker(targets, chosen), head)]
        for keys in chains:
            found = self.find(keys)
            cells = []
            for layer in layers:
                if layer == "default":
                    values = [(keys[-1], self.default_text(keys[-1]))]
                else:
                    values = [(k, self.layer_value(layer, k)) for k in keys]
                spans = []
                for key, value in values:
                    if value is None:
                        continue
                    outlined = " effective" if (layer, key) == (found.layer, found.key) else ""
                    via = "<small>%s</small>" % esc(key) if key != keys[0] else ""
                    spans.append('<div><span class="value%s">%s</span>%s</div>' % (outlined, esc(fmt(value)), via))
                cells.append('<td data-layer="%s">%s</td>' % (esc(layer), "".join(spans) or "-"))
            cells.append("<td>%s</td>" % "".join(
                '<div data-target="%s"%s>%s</div>'
                % (esc(t), "" if t == chosen else " hidden", self.control(file, keys, profile))
                for t, _, file, profile in targets))
            out.append('<tr data-key="%s"><th><code>%s</code></th>%s</tr>'
                       % (esc(keys[0]), esc(keys[0]), "".join(cells)))
        return self.document("Talos settings: " + role, scope, "".join(out) + "</table></main>")


# links: {slug: file} of this session's "Link to..." choices.
Scope = collections.namedtuple("Scope", "table server_project links")


# The events log of every checkout a page was drawn from, by its root: where
# the change check (#1415) looks without asking the config again.
EVENTS_LOGS = {}


def environments(scope, entries):
    """env_of(slug): the environment a project's config is asked in."""
    # A variable of this process that names one checkout's file, repository,
    # board or label is the server's own project's: it says nothing about the others.
    theirs = {"PIPELINE_CONFIG"} | {row.env for row in scope.table if row.scope == "repo"}
    shared = {k: v for k, v in os.environ.items() if k not in theirs}

    def env_of(slug):
        project, own = talos_settings_projects.resolve(scope, entries, slug), scope.server_project
        env = dict(os.environ if own and own.slug == slug else shared)
        env.pop("PIPELINE_CONFIG", None)
        if project and project.pointed:
            env["PIPELINE_CONFIG"] = os.path.abspath(project.path)
        return env
    return env_of


def live_stamp(scope, page, remote=False, shared=None, controls=None):
    """The answer to "has anything changed?" for the served page at `page`
    (#1415): local files only, no process. None for a page that never updates."""
    entries = talos_settings_projects.registry(global_config_path())[0]
    if page == "/":
        slugs = sorted(entries)
    else:
        name = urllib.parse.unquote(page[len("/map/"):]) if page.startswith("/map/") else ""
        slugs = [slug for slug, entry in entries.items() if name and entry.get("file") == name]
        if not slugs:
            return None
    env_of = environments(scope, entries)
    # The same snapshot drives the page and its change token. Remote sockets
    # do not even poll the private directory (including on /changed).
    session = sorted(scope.links.items())
    if not remote:
        runs = talos_runs.records(None if page == "/" else slugs[0])
        if runs:
            session.append(runs)
            if controls is not None:
                for run in runs:
                    try:
                        log = talos_runs.file_text(talos_runs.lookup(run["id"]) / "log")
                    except (OSError, ValueError):
                        log = "Log unavailable"
                    controls.append(dict(run, log_text=log))
    if not remote and os.environ.get("TALOS_FLEET_DIR"):
        active = talos_fleet.active(talos_mission_control.now_utc(), None if page == "/" else slugs[0])
        if shared is not None:
            shared.update(active)
        if active:
            session.append(active)
    return talos_ui_live.stamp(os.path.dirname(global_config_path()), entries,
                               ((slug, str(entries[slug].get("root") or ""), env_of(slug)) for slug in slugs),
                               EVENTS_LOGS, HERE, session)


def dashboard_page(scope, name, remote=False):
    """The dashboard /map/<name> shows, built now (#1415), or None when its
    checkout is not here: the saved page is what there is to show then."""
    entries = talos_settings_projects.registry(global_config_path())[0]
    slug = next((slug for slug, entry in entries.items() if entry.get("file") == name), None)
    root = str(entries[slug].get("root") or "") if slug else ""
    if not root or not os.path.isdir(root):
        return None
    # Taken before the records are read: a change during the draw is asked for again.
    shared = {}
    controls = []
    stamp = live_stamp(scope, "/map/" + urllib.parse.quote(name), remote, shared, controls)
    env = environments(scope, entries)(slug)
    env["TALOS_PROFILE_RUNNER_OPTIONAL"] = "1"  # as `talos.sh map` draws it (#907)
    text, projects = talos_settings_save.load_map().served_page(
        slug, root, os.path.dirname(global_config_path()), env, ANSWERS.ask, stamp, shared.get(slug), controls)
    EVENTS_LOGS.update((one.root, one.log) for one in projects)
    return text


def fleet_page(scope, remote=False):
    """The dashboard's root: the Mission Control fleet deck (#1359) over the
    registry (#1237). The earlier layout's cards stay below it, folded: they
    carry the registry's own facts for a project this machine cannot read.
    On the remote socket (#1583) it is the deck as the saved page holds it, with
    no Add a project, config files or Turn off control."""
    shared = {}
    controls = []
    stamp = live_stamp(scope, "/", remote, shared, controls)  # before anything is read (#1415)
    config = Config(scope.table, None)
    body, problem = talos_settings_projects.fleet_body(scope, config.global_path, controls=False)
    config.problems.append(problem)
    talos_map = talos_settings_save.load_map()
    entries = talos_settings_projects.registry(config.global_path)[0]
    env_of = environments(scope, entries)
    deck = talos_mission_control.Deck(
        os.path.dirname(config.global_path), talos_mission_control.now_utc(), config_sh=CONFIG_SH,
        links=lambda p: talos_map.links_of(p.root, p.cfg), scope=scope,
        env_of=env_of, ask=ANSWERS.ask, shared=shared)
    deck.controls = controls
    EVENTS_LOGS.update((one.root, one.log) for one in deck.projects)
    legacy = '<details class="mc-legacy" data-piece="legacy"><summary>Earlier fleet layout</summary>' + body + '</details>'
    body = deck.saved_fleet_parts() + legacy if remote else deck.fleet_parts(legacy + deck.turn_off_html())
    return config.document("Talos projects", scope, body, editable=False, page="fleet",
                           extra_header=talos_mission_control.header_extras(deck), stamp=stamp)


def render(scope, path, query):
    """The page for a path, or None for an unknown one."""
    entries = talos_settings_projects.registry(global_config_path())[0]
    own = scope.server_project
    if own:
        own = talos_settings_projects.resolve(scope, entries, own.slug)
    if path == "/":
        return fleet_page(scope)
    if path == "/json":
        project = None if query.get("file") == ["global"] else own
        if "project" in query:
            project = talos_settings_projects.resolve(scope, entries, query["project"][0])
            if not project:
                return None
        return Config(scope.table, project).raw_page(scope)
    if path == "/global":
        return Config(scope.table, None).scope_page(scope, "/global")
    if path.startswith("/project/"):
        project = talos_settings_projects.resolve(scope, entries, urllib.parse.unquote(path[len("/project/"):]))
        if project:
            return Config(scope.table, project).scope_page(scope, "/project/" + urllib.parse.quote(project.slug))
    if path.startswith("/agent/") and path[len("/agent/"):] in ROLES:
        project = own
        if query.get("scope") == ["global"]:
            project = None
        elif "project" in query:
            project = talos_settings_projects.resolve(scope, entries, query["project"][0])
            if not project:
                return None
        return Config(scope.table, project).agent_page(scope, path[len("/agent/"):])
    return None


def stuck_at(thread):
    """The innermost line of Talos's own code on that thread, as file:line."""
    frame = sys._current_frames().get(thread)
    while frame and os.path.dirname(os.path.abspath(frame.f_code.co_filename)) != HERE:
        frame = frame.f_back
    return "%s:%d" % (os.path.basename(frame.f_code.co_filename), frame.f_lineno) if frame else "an unknown line"


def attempt(step, *args):
    """One step that may not decide what follows it (#1705), in a thread of its
    own with a short wait: a step that fails or never returns is left there."""
    thread = threading.Thread(target=step, args=args, daemon=True)
    thread.start()
    thread.join(1)


def leave(record_path, code, say):
    """The one way out (#1705), for a stuck request, a stop and a failed main
    loop: the line, the flush and the record are attempts, and os._exit follows
    whatever they do. A normal exit would wait for what a stuck thread holds."""
    try:
        attempt(say)
        attempt(sys.stderr.flush)
        attempt(talos_ui_record.clear, record_path, os.getpid())
    finally:
        os._exit(code)


def end_if_stuck(server, record_path):
    """A request over its limit ends the process (#1705), whatever it waits
    for: one line, then exit 1 with no wait for that thread or for a lock it
    holds. The service manager starts the server again."""
    now = time.monotonic()
    with server.flight_lock:
        late = [(began, thread, kind) for thread, (began, kind) in server.in_flight.items()
                if began is not None and now - began > server.limits[kind]]
    if not late:
        return
    _, thread, kind = min(late)

    def tell():  # no buffer and no lock a stuck thread could hold
        again = "the service manager starts it again" if server.service else "start it again with: talos.sh ui"
        os.write(2, ("settings: a %s request ran over %d s, stuck at %s: exiting, %s\n" % (
            kind, server.limits[kind], stuck_at(thread), again)).encode())

    leave(record_path, 1, tell)


def watch(server, record_path):
    """The limit has a thread of its own: nothing the main loop is held up by,
    at a stop or while it serves, keeps a stuck server alive."""
    while True:
        time.sleep(server.timeout)
        end_if_stuck(server, record_path)


class Server(ThreadingHTTPServer):
    daemon_threads = True
    block_on_close = False
    gate = None  # the remote socket's talos_ui_remote.Gate (#1583); None on the local one

    def server_bind(self):
        # HTTPServer's own bind resolves the host name, which can stall for seconds.
        socketserver.TCPServer.server_bind(self)
        self.server_name, self.server_port = self.server_address[:2]


class Handler(BaseHTTPRequestHandler):
    server_version = "talos-settings"
    sys_version = ""
    timeout = 30
    csp = CSP  # respond() resets it per request; serve_map() relaxes it for /map/

    def __getattr__(self, name):
        if name.startswith("do_"):  # every method passes the same access checks
            return self.respond
        raise AttributeError(name)

    def log_message(self, *args):
        pass  # a request line holds the token

    def end_headers(self):
        self.send_header("Content-Security-Policy", self.csp)
        self.send_header("X-Content-Type-Options", "nosniff")
        super().end_headers()

    def matches(self, value):
        return hmac.compare_digest(value.encode("utf-8", "replace"), self.server.token.encode("ascii"))

    def has_cookie(self):
        pairs = [p.strip().partition("=") for h in self.headers.get_all("Cookie") or []
                 for p in h.split(";")]
        return any(name == COOKIE and self.matches(value) for name, _, value in pairs)

    def body(self):
        """The request body, or None when its length is absent or too large."""
        length = self.headers.get("Content-Length", "")
        if not re.match(r"[0-9]{1,9}\Z", length) or int(length) > MAX_BODY:
            return None
        self.clock(False)  # a slow client is not a stuck server
        raw = self.rfile.read(int(length))
        self.clock()
        return raw

    def clock(self, running=True):
        """Notes when the server's own work on this request began (#1705);
        None while the client's bytes are awaited."""
        now, kind = time.monotonic(), "save" if self.command == "POST" else "page"
        # Helper calls end at three quarters of the limit: the rest draws the page.
        talos_mission_control.DUE.at = now + 0.75 * self.server.limits[kind]
        with self.server.flight_lock:
            self.server.in_flight[threading.get_ident()] = (now if running else None, kind)

    def turn_away(self, status, text, headers=()):
        self.body()  # read first: closing on unread bytes can reset the client
        return self.reply(status, text, headers=headers)

    def stop_lane(self):
        raw = self.body()
        try:
            data = json.loads(raw or b"")
            if (not isinstance(data, dict) or set(data) != {"id", "mode", "seen"}
                    or not isinstance(data["seen"], str) or data["mode"] not in ("graceful", "now")):
                return self.reply(400, "Invalid lane request")
            result = talos_runs.stop(data["id"], immediate=data["mode"] == "now", seen=data["seen"])
        except PermissionError:
            return self.reply(403, "Stop rejected")
        except (ValueError, FileNotFoundError, RecursionError):
            return self.reply(409, "Stale or finished run")
        except OSError:
            return self.reply(503, "Stop failed")
        return self.reply(202, result)

    def choose_folder(self):
        # A person choosing a directory is neither a hung save nor a writer.
        # Never hold the settings lock or let two tabs stack native dialogs.
        if self.body() != b"{}":
            return self.reply(400, "expected an empty JSON object\n")
        if not self.server.chooser_lock.acquire(blocking=False):
            return self.reply(409, json.dumps({"ok": False, "errors": [
                {"message": "A folder chooser is already open."}]}), "application/json")
        try:
            self.clock(False)
            path = talos_settings_projects.choose_folder()
            result = {"ok": True, "path": path}
        except (OSError, ValueError, subprocess.SubprocessError):
            result = {"ok": False, "errors": [{"message": "Folder chooser unavailable. Enter the absolute checkout path."}]}
        finally:
            self.clock()
            self.server.chooser_lock.release()
        return self.reply(200, json.dumps(result), "application/json")

    def change(self, path):
        """POST /save, a change of the Projects page or a raw-JSON request."""
        raw = self.body()
        if raw is None:
            return self.reply(413, "body too large\n")
        with self.server.save_lock:
            try:
                status = 200
                scope, global_path = self.server.scope, global_config_path()
                if path == "/save":
                    requests = [(one, talos_settings_projects.save_target(scope, global_path, one))
                                for one in talos_settings_save.requests_of(raw)]
                    result = talos_settings_save.save(requests, global_path)
                else:
                    result = POSTS[path](scope, global_path, raw)
            except talos_settings_save.Refused as refused:
                if path == "/profile":  # the switch answers plain text, as it posts a form
                    return self.reply(refused.status, "".join(
                        one["message"] + "\n" for one in refused.body["errors"]))
                status, result = refused.status, refused.body
            except Exception as error:  # the type only: a message may echo a value
                message = "the request failed (%s)" % type(error).__name__
                status, result = 500, {"ok": False, "reason": "failed", "warnings": [],
                                       "errors": [{"key": None, "message": message}]}
            if isinstance(result, talos_settings_save.Reply):  # /profile's 303
                return self.reply(result.status, result.text, headers=result.headers)
            for entry in result.get("saved", ()):  # a lost log line loses no answer
                attempt(lambda: print("settings: saved file=%s keys=%d" % (entry["file"], entry["keys"]), flush=True))
        return self.reply(status, json.dumps(result), "application/json")

    def serve_map(self, path):
        """GET /map/<file> (#1213): the dashboard of one of the map pages under
        the maps directory, built now from the project's records (#1415); the
        file as talos-map.py wrote it when that cannot be done. A name that is
        not a plain html page name, or a file that is not inside the maps
        directory, is 404 like any unknown path."""
        name = urllib.parse.unquote(path[len("/map/"):])
        if not MAP_PAGE.fullmatch(name):
            return self.reply(404, "not found\n")
        full = os.path.realpath(os.path.join(maps_dir(), name))
        if not full.startswith(os.path.realpath(maps_dir()) + os.sep) or not os.path.isfile(full):
            return self.reply(404, "not found\n")
        try:
            text = dashboard_page(self.server.scope, name, remote=bool(self.server.gate))
        except Exception as error:  # the type only: a message may echo a value
            attempt(sys.stderr.write, "settings: the dashboard could not be drawn (%s): the saved page is served\n"
                    % type(error).__name__)
            text = None
        if text is None:
            try:
                with open(full, encoding="utf-8") as f:
                    text = f.read()
            except OSError:
                return self.reply(404, "not found\n")
        self.csp = MAP_CSP
        return self.reply(200, text, "text/html")

    def shut_down(self, page):
        """POST /shutdown (#1585): write ui.stopped, answer, then have the main
        loop close the server (`settings: closed reason=stopped`). `page` is
        the button's form post, answered with a page; the CLI gets plain text."""
        def mark():
            try:
                talos_ui_record.mark_stopped(self.server.home)
            except OSError as error:
                sys.stderr.write("settings: no ui.stopped marker (%s)\n" % type(error).__name__)

        try:  # no step before the stop decides whether it happens (#1705)
            self.body()
            attempt(mark)
            if page:
                self.reply(200, STOPPED_PAGE, "text/html")
            else:
                self.reply(200, "stopped\n")
        finally:
            self.server.closing.append("stopped")

    def reply(self, status, text, kind="text/plain", headers=()):
        if self.server.gate and kind == "text/html":
            text = POST_FORM.sub("", text)  # a remote page writes nothing (#1583)
        body = text.encode("utf-8", "replace")
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Type", kind + "; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def respond(self):
        # A request is in flight from here until its reply is written (#1264):
        # a render costs the two resolver calls it makes (#1238) and can outlast
        # the idle window, and a server busy answering must not close as idle.
        # The finally counts an error or a dropped connection out too, and the
        # idle window runs from when the request ended.
        self.clock()
        try:
            return self.route()
        finally:
            with self.server.flight_lock:
                del self.server.in_flight[threading.get_ident()]
                self.server.last_request = time.monotonic()

    def remote_route(self):
        """A request on the remote socket (#1583): no Host rule, no token and no
        cookie -- the Access JWT is the gate -- and a few read-only GET paths."""
        status = self.server.gate.check(self.headers.get_all(talos_ui_remote.HEADER) or [])
        if status != 200:
            return self.turn_away(status, "unavailable\n" if status == 503 else "forbidden\n")
        path, _, raw = self.path.partition("?")
        if self.command != "GET" or not (path in REMOTE_PATHS or path.startswith("/map/")):
            return self.turn_away(404, "not found\n")
        if path == "/":
            return self.reply(200, fleet_page(self.server.scope, remote=True), "text/html")
        if path.startswith("/map/"):
            return self.serve_map(path)
        if path == "/changed":
            return self.changed(urllib.parse.parse_qs(raw))
        return self.static(path)

    def changed(self, query):
        """GET /changed (#1415): files only, so it may be asked every 2 s."""
        found = live_stamp(self.server.scope, query.get("page", [""])[0], remote=bool(self.server.gate))
        if found is None:
            return self.reply(404, "not found\n")
        return self.reply(200, json.dumps({"stamp": found}), "application/json")

    def static(self, path):
        """One of the assets or the keep-alive that both sockets serve."""
        if path == "/style.css":
            return self.reply(200, CSS, "text/css")
        if path == "/favicon.svg":
            return self.reply(200, talos_ui.FAVICON_SVG, "image/svg+xml")
        if path == "/menus.js":
            return self.reply(200, talos_ui.MENU_JS, "text/javascript")
        if path == "/ui.js":
            return self.reply(200, talos_ui.SHARED_JS, "text/javascript")
        if path == "/app.js":
            return self.reply(200, APP_JS, "text/javascript")
        if path == "/live.js":
            return self.reply(200, talos_ui_live.LIVE_JS, "text/javascript")
        if path == "/alive":  # a hidden page: keeps a server with an idle window up
            return self.reply(204, "")

    def route(self):
        self.csp = CSP  # keep-alive reuses this instance: no leakage between routes
        if self.server.gate:
            return self.remote_route()
        port = self.server.server_port
        hosts = self.headers.get_all("Host") or []
        if len(hosts) != 1 or hosts[0] not in ("127.0.0.1:%d" % port, "localhost:%d" % port):
            return self.reply(403, "forbidden\n")
        path, _, raw = self.path.partition("?")
        query = urllib.parse.parse_qs(raw, keep_blank_values=True)
        if self.command == "POST":
            # `talos.sh ui --stop` (#1585) sends no Origin and holds no cookie:
            # its X-Talos-Token header is checked here, constant-time, ahead of
            # the write gate. Without the header /shutdown is a write like any other.
            tokens = self.headers.get_all("X-Talos-Token")
            if path == "/shutdown" and tokens:
                if len(tokens) != 1 or not self.matches(tokens[0]) or raw:
                    return self.turn_away(403, "forbidden\n")
                return self.shut_down(page=False)
            # A write needs the cookie itself and this server's own Origin.
            if not self.has_cookie() or self.headers.get_all("Origin") != ["http://" + hosts[0]]:
                return self.turn_away(403, "forbidden\n")
            if path == "/shutdown" and not raw:
                return self.shut_down(page=True)
            if path == "/stop-lane" and not raw:
                return self.stop_lane()
            if path == "/choose-folder" and not raw:
                return self.choose_folder()
            if (path == "/save" or path in POSTS) and not raw:
                return self.change(path)
        if "t" in query:
            allowed = all(self.matches(v) for v in query["t"])
        else:
            allowed = self.has_cookie()
        if not allowed:
            return self.reply(403, "forbidden\n")
        if self.command not in ("GET", "HEAD"):
            return self.turn_away(405, "method not allowed\n", headers=[("Allow", "GET, HEAD")])
        if "t" in query:
            # One leading slash: "//host" would redirect off this server.
            cookie = "%s=%s; HttpOnly; SameSite=Strict; Path=/" % (COOKIE, self.server.token)
            return self.reply(303, "", headers=[("Location", "/" + path.lstrip("/\\")), ("Set-Cookie", cookie)])
        if path in REMOTE_PATHS and path not in ("/", "/changed"):
            return self.static(path)
        if path == "/changed":
            return self.changed(query)
        if path == "/picker":
            listed = talos_settings_projects.picker(self.server.scope, global_config_path(),
                                                    query.get("q", [""])[0],
                                                    query.get("fleet", [""])[0] == "1")
            return self.reply(200, json.dumps(listed), "application/json")
        if path.startswith("/map/"):
            return self.serve_map(path)
        page = render(self.server.scope, path, query)
        if page is None:
            return self.reply(404, "not found\n")
        return self.reply(200, page, "text/html")


def note_remote(project, user):
    """One note per place `dashboard.remote` is ignored (#1583): it is a machine
    choice, honoured from the user-level file's top level only."""
    places = []
    if project:
        mine = dig(user, ["projects", project.slug, "dashboard"])
        if isinstance(mine, dict) and "remote" in mine:
            places.append("projects.%s in %s" % (project.slug, global_config_path()))
        theirs = read_layer(project.path)[0].get("dashboard")
        if isinstance(theirs, dict) and "remote" in theirs:
            places.append(project.path)
    for place in places:
        sys.stderr.write("settings: ignoring dashboard.remote in %s (honoured from the user-level "
                         "file's top level only)\n" % place)


class Parser(argparse.ArgumentParser):
    def error(self, message):
        sys.stderr.write("settings: %s\n" % message)
        print("stop reason=usage")
        sys.exit(2)


def claim_start(home, record_path):
    """One start at a time (#1510), behind the lock the status line autostart
    takes. Returns (live record, None) when a server is already listening, else
    (None, the pid the lock names, released once this server is recorded)."""
    spawner = os.environ.pop(talos_ui_record.START_LOCK_ENV, "")
    waiting = False
    while True:
        live = talos_ui_record.read(record_path)
        if live:
            talos_ui_record.release_lock(home, spawner)
            return live, None
        if spawner and talos_ui_record.lock_holder(home) == spawner:
            return None, spawner  # whoever started us holds it for us
        taken = talos_ui_record.take_lock(home)
        if taken is not False:
            live = talos_ui_record.read(record_path)  # recorded since the read above
            if live:
                talos_ui_record.release_lock(home, os.getpid())
                return live, None
            return None, os.getpid() if taken else None
        if not waiting:
            waiting = True
            sys.stderr.write("settings: waiting for a start already in flight\n")
        time.sleep(0.2)


def stop_server(home):
    """`talos.sh ui --stop` (#1585): write ui.stopped, then ask the server the
    record names to exit -- POST /shutdown on 127.0.0.1 with the record's token
    in X-Talos-Token, never a signal to a pid -- and wait for it to drop the
    record. The token never reaches a message."""
    code = 0
    try:
        talos_ui_record.mark_stopped(home)
    except OSError as error:
        sys.stderr.write("ui: cannot write ui.stopped (%s)\n" % type(error).__name__)
        code = 1
    record_path = talos_ui_record.path(home)
    live = talos_ui_record.read(record_path)
    if not live:
        print("ui: not running", flush=True)
        return code
    request = urllib.request.Request("http://127.0.0.1:%d/shutdown" % live["port"], data=b"",
                                     method="POST", headers={"X-Talos-Token": live["token"]})
    try:  # never through a proxy: the server is on this machine
        urllib.request.build_opener(urllib.request.ProxyHandler({})).open(request, timeout=10).read()
    except (OSError, ValueError) as error:
        sys.stderr.write("ui: the server on 127.0.0.1:%d did not stop (%s)\n"
                         % (live["port"], type(error).__name__))
        return 1
    end = time.monotonic() + 10
    while time.monotonic() < end and (talos_ui_record.read(record_path) or {}).get("pid") == live["pid"]:
        time.sleep(0.1)
    print("ui: stopped", flush=True)
    return code


def main():
    parser = Parser(prog="talos.sh settings", add_help=False, allow_abbrev=False)
    parser.add_argument("--repo")
    parser.add_argument("--port", type=int, default=0)
    parser.add_argument("--no-open", action="store_true")
    # `talos.sh ui` (#1213): the same server, printing a link to the project's
    # dashboard page and serving /map/ pages; nothing else about it differs.
    parser.add_argument("--ui", action="store_true")
    # #1585: --stop asks the running server to exit; --service (the OS unit's
    # start) starts nothing while the user's stop marker stands.
    parser.add_argument("--stop", action="store_true")
    parser.add_argument("--service", action="store_true")
    args = parser.parse_args()
    if not 0 <= args.port <= 65535:
        parser.error("--port must be 0-65535")
    if args.repo is not None and not os.path.isdir(args.repo):
        parser.error("--repo is not a directory")
    home = os.path.dirname(global_config_path())
    if args.stop:
        sys.exit(stop_server(home))
    if args.service and talos_ui_record.stopped(home):
        print("ui: stopped by the user; run talos.sh ui to start it", flush=True)
        return
    if not args.service:  # a start by hand undoes the stop
        try:
            os.unlink(talos_ui_record.stopped_path(home))
        except FileNotFoundError:
            pass
        except OSError as error:
            sys.stderr.write("settings: cannot remove ui.stopped (%s)\n" % type(error).__name__)
    # Always on (#1585): an idle exit only when TALOS_SETTINGS_IDLE_S asks for one.
    idle = os.environ.get("TALOS_SETTINGS_IDLE_S", "")
    idle = int(idle) if re.match(r"[1-9][0-9]{0,8}\Z", idle) else None

    # `dashboard.port` (#1296) and `dashboard.remote` (#1583): read from the
    # global file alone, and checked before anything else -- a bad value is a
    # config error, never another port.
    user = read_layer(global_config_path())[0]
    try:
        pinned = talos_ui_record.configured_port(user)
        remote = talos_ui_remote.config(user, pinned)
    except ValueError as error:
        sys.exit("settings: %s (%s)" % (error, global_config_path()))
    project = find_project(args.repo)
    note_remote(project, user)
    if remote:  # a server a tunnel reaches stays up (#1583)
        idle = None
    # One dashboard at a time (#1237): a record that passes the gate names a
    # server already listening, so this command points at it and binds nothing
    # -- no adopt, no render, no port. The record's own token rides along, so
    # the page opens without a typed one.
    record_path = talos_ui_record.path(home)
    saved_path = talos_ui_record.bind_path(home)
    live, holder = claim_start(home, record_path)
    if live:
        url = talos_ui_record.url(live["port"], live["token"], start_page(project, args.ui))
        print(("ui=" if args.ui else "settings=") + url, flush=True)
        open_url(url, args.no_open)
        return
    atexit.register(talos_ui_record.release_lock, home, holder)  # a start that fails
    if project:  # before the URL is printed: the first page lists it
        project = talos_settings_projects.adopt(global_config_path(), project)
    scope = Scope(load_table(), project, {})
    # A URL that survives a restart (#1287): the address the last server bound
    # and the token it minted are saved in this same private home, so the next
    # one answers the link a statusline draw or a bookmark already holds. An
    # explicit --port outranks the saved port; a saved file that fails the gate
    # -- a symlink, a readable one, another home's -- is not read at all, and
    # the address actually bound below replaces it.
    saved = talos_ui_record.read_bind(saved_path) or {}
    port = args.port or pinned or saved.get("port") or 0
    if remote and port == remote["port"]:
        if args.port:
            sys.exit("settings: dashboard.remote.port must differ from --port")
        port = 0  # a saved port the remote socket now takes
    try:
        server = Server(("127.0.0.1", port), Handler)
    except OSError as error:
        if pinned and not args.port:  # the user pinned it: never another one
            sys.exit("settings: cannot listen on 127.0.0.1:%d (dashboard.port): %s"
                     % (port, error.strerror))
        if args.port or port == 0:
            # A port asked for by name is a request, not a hint: say so.
            sys.exit("settings: cannot listen on 127.0.0.1:%d: %s" % (port, error.strerror))
        # Someone else took the saved port since: any free one will do, and the
        # next start is told which one that was.
        try:
            server = Server(("127.0.0.1", 0), Handler)
        except OSError as free_error:
            sys.exit("settings: cannot listen on 127.0.0.1: %s" % free_error.strerror)
    server.scope = scope
    server.home = home
    outside = None
    if remote:
        try:
            outside = Server(("127.0.0.1", remote["port"]), Handler)
        except OSError as error:
            server.server_close()
            sys.exit("settings: cannot listen on 127.0.0.1:%d (dashboard.remote.port): %s"
                     % (remote["port"], error.strerror))
        outside.gate = talos_ui_remote.Gate(remote)
        if not outside.gate.openssl:
            sys.stderr.write("settings: remote: openssl not found\n")
        outside.scope, outside.home, outside.token, outside.timeout = scope, home, "", 0.2
    # A published URL carries port and token together, so the saved token rides
    # only with the port it was published on. If the saved port was taken and we
    # landed on a free one, whatever used to answer the old URL must not be able
    # to answer this one under the old token: mint fresh and save the new pair.
    server.token = saved.get("token") if saved.get("port") == server.server_port else None
    if not server.token:
        server.token = secrets.token_hex(32)
    server.save_lock = threading.Lock()
    server.chooser_lock = threading.Lock()
    server.flight_lock = threading.Lock()  # guards in_flight and last_request
    server.in_flight = {}  # thread -> (when its request began, "page" or "save")
    server.timeout = 0.2
    # A request's time limit (#1705); a save may run `talos.sh map` for 60 s.
    limit = os.environ.get("TALOS_SETTINGS_LIMIT_S", "")
    limit = int(limit) if re.match(r"[1-9][0-9]{0,8}\Z", limit) else 60
    server.limits = {"page": limit, "save": 2 * limit}
    server.service = args.service
    if outside:  # one table and one set of limits for both sockets
        outside.flight_lock, outside.in_flight, outside.limits = server.flight_lock, server.in_flight, server.limits
    # Bound and tokened: now the record can name this server. A home we cannot
    # write costs the reuse check and the status line link, not the dashboard.
    try:
        talos_ui_record.write(record_path, os.getpid(), server.server_port, server.token,
                              remote["port"] if remote else None)
    except OSError as error:
        sys.stderr.write("settings: no ui.json record (%s): a second `talos.sh ui` would start "
                         "another server, and the status line cannot link this one\n"
                         % type(error).__name__)
    # Save the address that was actually bound -- a saved port that was taken
    # left us on another one, and this is the only place that fact is written
    # down. Best effort like the record: without it the next start simply picks
    # a new port and prints that.
    try:
        talos_ui_record.write_bind(saved_path, server.server_port, server.token)
    except OSError as error:
        sys.stderr.write("settings: no saved address (%s): the next `talos.sh ui` will answer "
                         "a different URL (%s)\n" % (type(error).__name__, error.strerror))
    talos_ui_record.release_lock(home, holder)  # recorded: the next start finds it

    closing = server.closing = []  # a reason appended here ends the loop below
    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, lambda *_: closing.append("signal"))
    # In ui mode the printed link is the project's own dashboard page, when the
    # registry has one for this checkout; every other message keeps the
    # settings: prefix (#1213).
    url = talos_ui_record.url(server.server_port, server.token, start_page(project, args.ui))
    print(("ui=" if args.ui else "settings=") + url, flush=True)
    open_url(url, args.no_open)

    server.last_request = time.monotonic()
    threading.Thread(target=watch, args=(server, record_path), daemon=True).start()
    # One loop for both sockets (#1583): each request on whichever is ready.
    listening = selectors.DefaultSelector()
    for one in (server, outside) if outside else (server,):
        listening.register(one, selectors.EVENT_READ)
    try:
        while not closing:
            for key, _ in listening.select(server.timeout):
                key.fileobj.handle_request()
            with server.flight_lock:  # idle: nothing in flight, and none ended lately
                quiet = idle and not server.in_flight and time.monotonic() - server.last_request >= idle
            if quiet:
                closing.append("idle")
        listening.close()
        if outside:
            outside.server_close()
        server.server_close()
        # Stop naming this server now, not after a save: `ui --stop` waits for
        # it. Only if the record is still ours.
        attempt(talos_ui_record.clear, record_path, os.getpid())
        server.save_lock.acquire()  # a save in flight finishes first, or reaches its limit
    except BaseException as error:  # a normal exit joins the page pool's threads, and one may be stuck
        leave(record_path, 1, lambda: os.write(2, ("settings: the server failed (%s): exiting\n"
                                                   % type(error).__name__).encode()))
    leave(record_path, 0, lambda: print("settings: closed reason=%s" % closing[0], flush=True))


if __name__ == "__main__":
    main()
