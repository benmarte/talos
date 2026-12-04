#!/usr/bin/env python3
"""talos-settings.py -- the local, read-only settings page (#1146).

Run through `talos.sh settings [--repo DIR] [--port N] [--no-open]`, which
starts it as `python3 -I`. A foreground server on 127.0.0.1 only: no daemon, no
pid file, and no request writes a file. It exits 0 after
TALOS_SETTINGS_IDLE_S (600) seconds without a request, or on SIGINT/SIGTERM.

The form is generated from the schema table in pipeline-defaults.sh. The two
JSON files are re-read on every page, with the loader's layering
(pipeline-config.sh): env -> active profile -> project -> global -> default.
"""

import argparse
import collections
import hmac
import html
import json
import os
import re
import secrets
import shutil
import signal
import socketserver
import subprocess
import sys
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
ROLES = ("validator", "pm", "developer", "qa", "reviewer", "security",
         "adversarial", "docs", "planner")
COLUMNS = (("model", "model"), ("restamp_model", "restamp model"), ("effort", "effort"),
           ("runner", "runner"), ("stage_timeout_s", "stage timeout"), ("fallback", "fallback"))
# The last link of a re-stamp chain, after agents.roles.<r>.<k> and agents.<k>.
EXTRA_LINK = {"restamp_model": "agents.model", "restamp_effort": "agents.effort"}
PROFILE_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,31}\Z")
COOKIE = "talos_settings"
CSP = "default-src 'self'; frame-ancestors 'none'"
CSS = """
body { font: 14px/1.4 system-ui, sans-serif; margin: 0; color: #1b1f24; }
header { padding: 10px 16px; border-bottom: 1px solid #d0d7de; }
.picker summary { cursor: pointer; display: inline-block; border: 1px solid #d0d7de;
  border-radius: 6px; padding: 4px 10px; }
.picker a { display: block; padding: 4px 10px; }
.layout { display: flex; align-items: flex-start; }
nav { padding: 12px 16px; min-width: 170px; }
nav a { display: flex; justify-content: space-between; gap: 12px; }
main { padding: 0 16px 40px; flex: 1; overflow-x: auto; }
table { border-collapse: collapse; margin: 8px 0 16px; }
th, td { border: 1px solid #d0d7de; padding: 4px 8px; text-align: left; vertical-align: top; }
small { display: block; color: #6e7781; }
code { overflow-wrap: anywhere; }
.set { font-weight: 700; }
.inherited { font-style: italic; color: #6e7781; }
.value { display: inline-block; overflow-wrap: anywhere; }
.effective { outline: 2px solid #0969da; padding: 0 3px; font-weight: 700; }
.cards { display: flex; flex-wrap: wrap; gap: 10px; }
.card { border: 1px solid #d0d7de; border-radius: 6px; padding: 8px 12px; min-width: 180px; }
.card.active { border-color: #0969da; }
.banner { background: #fff8c5; border: 1px solid #d4a72c; padding: 6px 10px; }
.switch a { margin-right: 10px; }
.switch a.on { font-weight: 700; }
"""

Row = collections.namedtuple("Row", "key type default derived env scope")
Project = collections.namedtuple("Project", "slug path pointed")
Found = collections.namedtuple("Found", "value layer key")


def esc(text):
    return html.escape(str(text), quote=True)


def load_table():
    out = subprocess.run(
        ["bash", "-c", '. "$1" && printf %s "$_TALOS_DEFAULTS_TSV"', "talos-settings",
         os.path.join(HERE, "pipeline-defaults.sh")],
        stdout=subprocess.PIPE, stdin=subprocess.DEVNULL, check=True).stdout.decode("utf-8")
    return [Row(*line.split("\t")) for line in out.split("\n") if line]


def dig(obj, parts):
    for part in parts:
        if not isinstance(obj, dict):
            return None
        obj = obj.get(part)
    return obj


def read_layer(path, required=False):
    """(mapping, problem). An unreadable file is empty, with the problem named."""
    if not path:
        return {}, None
    if not os.path.exists(path):
        return {}, "%s: file not found" % path if required else None
    if not os.path.isfile(path):
        return {}, "%s: not a regular file" % path
    try:
        with open(path, encoding="utf-8") as handle:
            data = json.load(handle)
    except Exception as error:  # the type only: a message may echo file content
        return {}, "%s: unreadable (%s)" % (path, type(error).__name__)
    if data is None:
        return {}, None
    if not isinstance(data, dict):
        return {}, "%s: not a JSON object" % path
    return data, None


def fmt(value):
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, list) and not any(isinstance(v, (dict, list)) for v in value):
        value = ", ".join(fmt(v) for v in value)
    elif isinstance(value, (dict, list)):
        return json.dumps(value, ensure_ascii=False)
    return str(value) if str(value) else "(empty)"


def git(directory, *args):
    try:
        done = subprocess.run(["git", "-C", directory] + list(args), stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL)
    except OSError:
        return ""
    return done.stdout.decode("utf-8", "replace").strip() if done.returncode == 0 else ""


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
    return Project(slug, path, bool(pointer))


class Config:
    """One page's view: the schema table and the files of one scope."""

    def __init__(self, table, project):
        self.table = table
        self.rows = {row.key: row for row in table}
        self.project = project
        home = os.environ.get("TALOS_HOME") or os.path.join(os.environ.get("HOME", ""), ".talos")
        self.global_path = os.path.join(home, "talos.pipeline.json")
        self.global_data, problem = read_layer(self.global_path)
        self.problems = [problem]
        self.project_data = {}
        if project:
            self.project_data, problem = read_layer(project.path, required=project.pointed)
            self.problems.append(problem)
        self.profiles = []
        for data in (self.global_data, self.project_data):
            found = dig(data, ["agents", "profiles"])
            for name, body in (found.items() if isinstance(found, dict) else ()):
                if PROFILE_NAME.match(name) and isinstance(body, dict) and name not in self.profiles:
                    self.profiles.append(name)
        requested = (os.environ.get("TALOS_PROFILE") or "").strip()
        if not requested:
            # lookup, not find: find's display default ("unset") is not a name.
            configured = self.lookup("agents.profile", "")
            requested = configured[0].strip() if configured and isinstance(configured[0], str) else ""
        self.active = requested if requested in self.profiles else ""
        if requested and not self.active:
            self.problems.append("profile %s is not defined under agents.profiles" % requested)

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
        parts = key.split(".")
        if profile:
            if parts[0] != "agents" or parts[1] in ("profile", "profiles"):
                return None
            parts = ["agents", "profiles", profile] + parts[1:]
        value = dig(data, parts)
        if key == "verify" and isinstance(value, dict):
            value = value.get("commands")
        return value

    def lookup(self, key, profile):
        """(value, layer) of the highest layer that sets key, else None."""
        parts = key.split(".")
        order = ["env", "project", "global"]
        if profile and parts[0] == "agents" and parts[1] not in ("profile", "profiles"):
            bodies = [dig(d, ["agents", "profiles", profile])
                      for d in (self.project_data, self.global_data)]
            # A key the profile holds replaces the base one whole (`roles` too).
            if any(isinstance(b, dict) and parts[1] in b for b in bodies):
                order = ["env", "project-profile:" + profile, "profile:" + profile]
        for layer in order:
            value = self.layer_value(layer, key)
            if value is not None:
                return value, layer
        return None

    def default_text(self, key):
        row = self.row(key)
        if row.default:
            return row.default.replace("\\n", ", ")
        if key.endswith("model"):
            return "session default"
        return "derived" if row.derived == "derived" else "unset"

    def find(self, keys, profile):
        """The value in effect along a fallback chain of keys (role key first).
        A chain moves past an empty value, as the resolvers do; a key on its own
        keeps it as a setting."""
        for key in keys:
            hit = self.lookup(key, profile)
            if hit and (len(keys) == 1 or hit[0] not in ("", [])):
                return Found(hit[0], hit[1], key)
        return Found(self.default_text(keys[-1]), "default", keys[-1])

    def effective(self, key, profile):
        """One key's value in effect, with the values the loader derives."""
        if key == "verify.qa_mode":
            return self.qa_mode(key)
        link = EXTRA_LINK.get(key[len("agents."):]) if key.startswith("agents.") else None
        return self.find([key, link] if link else [key], profile)

    def qa_mode(self, key):
        """pipeline-config.sh's _qa_mode: ci needs merge.required_checks."""
        checks = self.lookup("merge.required_checks", "")
        has_checks = bool(checks and isinstance(checks[0], list) and checks[0])
        hit = self.lookup(key, "")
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
        kind, _, profile = found.layer.partition(":")
        if kind == "env":
            return "env %s" % self.row(found.key).env
        if kind == "global":
            return "global agents.*" if found.key.startswith("agents.") else "global"
        if kind == "profile":
            return "profile %s" % profile
        if kind == "project-profile":
            return "project profile %s" % profile
        if kind == "derived":  # only qa_mode derives across keys without a chain
            return "derived from merge.required_checks"
        return kind

    def value_span(self, found, text=None):
        # Bold when set at the scope being viewed, grey italic when inherited.
        mine = ("project", "project-profile") if self.project else ("global", "profile")
        style = "set" if found.layer.partition(":")[0] in mine else "inherited"
        return '<span class="value %s">%s</span>' % (style, esc(fmt(found.value) if text is None else text))

    def side_by_side(self, key):
        out = []
        for layer in ("global", "project"):
            value = self.layer_value(layer, key)
            out.append("-" if value is None else fmt(value))
        return out

    # ── pages ────────────────────────────────────────────────────────────────
    def document(self, title, scope, body):
        links = '<a href="/global">Global</a>'
        if scope.server_project:
            slug = scope.server_project.slug
            links += '<a href="/project/%s">%s</a>' % (urllib.parse.quote(slug), esc(slug))
        banners = "".join('<p class="banner">%s</p>' % esc(p) for p in self.problems if p)
        return ('<!doctype html><html lang="en"><head><meta charset="utf-8"><title>%s</title>'
                '<link rel="stylesheet" href="/style.css"></head><body><header>'
                '<details class="picker"><summary>Settings for: <b>%s</b></summary>%s</details>'
                '</header>%s%s</body></html>'
                % (esc(title), esc(self.project.slug if self.project else "Global"), links, banners, body))

    def key_table(self, keys, profile):
        head = ["Key", "Type", "In effect", "Source"] if self.project else ["Key", "Type", "Value", "Source"]
        if self.project:
            head += ["Global", "Project"]
        out = ["<table><tr>%s</tr>" % "".join("<th>%s</th>" % h for h in head)]
        for key in keys:
            found = self.effective(key, profile)
            via = "" if found.key == key else " via %s" % found.key
            cells = [esc(self.row(key).type), self.value_span(found), esc(self.source(found) + via)]
            if self.project:
                cells += [esc(v) for v in self.side_by_side(key)]
            out.append('<tr data-key="%s"><th><code>%s</code></th>%s</tr>'
                       % (esc(key), esc(key), "".join("<td>%s</td>" % c for c in cells)))
        return "".join(out) + "</table>"

    def section_keys(self, section):
        """The keys this scope shows for a section; a "*" row expands to the keys
        the files hold, and stays as written when they hold none."""
        keys = []
        for row in self.table:
            if row.key.split(".")[0] != section or row.key.startswith("agents.roles.*."):
                continue
            if row.scope == "repo" and not self.project:
                continue
            if "*" not in row.key:
                keys.append(row.key)
                continue
            parent = row.key[:-len(".*")]
            names = []
            for data in (self.global_data, self.project_data):
                found = dig(data, parent.split("."))
                if isinstance(found, dict) and (row.scope != "repo" or data is self.project_data):
                    names += [n for n in found if "%s.%s" % (parent, n) not in self.rows]
            keys += ["%s.%s" % (parent, n) for n in dict.fromkeys(names)] or [row.key]
        return keys

    def profiles_part(self):
        options = "".join("<option%s>%s</option>" % (" selected" if n == self.active else "", esc(n or "(none)"))
                          for n in [""] + self.profiles)
        cards = []
        for name in self.profiles:
            bodies = [dig(d, ["agents", "profiles", name]) for d in (self.global_data, self.project_data)]
            bodies = [b for b in bodies if isinstance(b, dict)]
            body = {k: v for b in bodies for k, v in b.items() if v is not None}
            # The two files' profiles merge, so the roles set is the union.
            roles = dict.fromkeys(r for b in bodies if isinstance(b.get("roles"), dict) for r in b["roles"])
            facts = [(k, fmt(body[k]) if k in body else "-") for k in ("mode", "runner", "model")]
            facts.append(("roles", ", ".join(roles) or "-"))
            cards.append('<div class="card%s" data-profile="%s"><b>%s</b>%s</div>' % (
                " active" if name == self.active else "", esc(name), esc(name),
                "".join("<small>%s: %s</small>" % (k, esc(v)) for k, v in facts)))
        return ('<h2>Profiles</h2><p><label>Active profile <select disabled>%s</select></label>'
                '<small>The profile requested: a run passes over one it cannot use.</small></p>'
                '<div class="cards">%s</div>%s'
                % (options, "".join(cards) or "<p>No profiles.</p>",
                   self.key_table(["agents.profile", "agents.provider_down_s"], self.active)))

    def agents_part(self, path, view):
        profile = "" if view == "base" else self.active
        switch = '<a href="%s?view=base"%s>base agents.*</a>' % (path, "" if profile else ' class="on"')
        if self.active:
            switch += '<a href="%s?view=profile"%s>active profile %s</a>' % (
                path, ' class="on"' if profile else "", esc(self.active))
        else:
            switch += "<span>no active profile</span>"
        note = ""
        if self.active and any(isinstance(dig(d, ["agents", "profiles", self.active, "roles"]), dict)
                               for d in (self.global_data, self.project_data)):
            note = ('<p class="banner">Profile %s has its own roles mapping: it replaces the base '
                    'agents.roles whole.</p>' % esc(self.active))
        out = ['<h2>Agents</h2><p class="switch">%s</p>%s<table><tr><th>Role</th><th>on/off</th>%s</tr>'
               % (switch, note, "".join("<th>%s</th>" % label for _, label in COLUMNS))]
        query = "" if self.project else "?scope=global"
        for role in ROLES:
            cells = []
            switch_key = "roles.%s" % role
            if switch_key in self.rows:
                cells.append(self.agent_cell("on", [switch_key], profile))
            else:
                cells.append('<td data-col="on" data-source="">-</td>')
            cells += [self.agent_cell(name, self.chain(role, name), profile) for name, _ in COLUMNS]
            out.append('<tr data-role="%s"><th><a href="/agent/%s%s">%s</a></th>%s</tr>'
                       % (role, role, query, role, "".join(cells)))
        general = [k for k in self.section_keys("agents")
                   if k not in ("agents.profile", "agents.provider_down_s")]
        return "".join(out) + "</table><h3>General agents.* keys</h3>" + self.key_table(general, profile)

    def agent_cell(self, column, keys, profile):
        found = self.find(keys, profile)
        text = None
        if column == "on":
            text = {"true": "on", "false": "off"}.get(fmt(found.value).lower())
        source = self.source(found)
        extra = ""
        if self.project:
            extra = "".join("<small>%s: %s</small>" % (layer, esc(v))
                            for layer, v in zip(("global", "project"), self.side_by_side(keys[0])))
        return '<td data-col="%s" data-source="%s">%s<small>%s</small>%s</td>' % (
            column, esc(source), self.value_span(found, text), esc(source), extra)

    def scope_page(self, scope, path, view):
        sections = collections.OrderedDict()
        for row in self.table:
            name = row.key.split(".")[0]
            sections[name] = sections.get(name, 0) + 1
        nav = "".join('<a href="#sec-%s" data-section="%s" data-count="%d"><span>%s</span><span>%d</span></a>'
                      % (s, s, n, s, n) for s, n in sections.items())
        main = ["<p>Global file: <code>%s</code></p>" % esc(self.global_path)]
        if self.project:
            main.append('<p>Project file: <code id="project-file">%s</code></p>' % esc(self.project.path))
        main.append('<section id="sec-agents">%s%s</section>'
                    % (self.profiles_part(), self.agents_part(path, view)))
        for name, count in sections.items():
            if name == "agents":
                continue
            keys = self.section_keys(name)
            table = self.key_table(keys, "") if keys else \
                "<p>Every key here (%d) is set per project.</p>" % count
            main.append('<section id="sec-%s"><h2>%s</h2>%s</section>' % (name, name, table))
        body = '<div class="layout"><nav>%s</nav><main>%s</main></div>' % (nav, "".join(main))
        return self.document("Talos settings", scope, body)

    def agent_page(self, scope, role):
        layers = ["default", "global"] + ["profile:" + n for n in self.profiles
                                         if isinstance(dig(self.global_data, ["agents", "profiles", n]), dict)]
        if self.project:
            layers.append("project")
            layers += ["project-profile:" + n for n in self.profiles
                       if isinstance(dig(self.project_data, ["agents", "profiles", n]), dict)]
        layers.append("env")
        head = "".join("<th>%s</th>" % esc("env" if l == "env" else self.source(Found(None, l, "agents.")))
                       for l in layers)
        chains = [self.chain(role, name) for name in self.role_names()]
        if "roles.%s" % role in self.rows:
            chains.append(["roles.%s" % role])
        if self.project:
            chains.append(["roles.required_when.%s" % role])
        out = ["<main><h1>Agent %s</h1><p>The value in effect is outlined.</p>"
               "<table><tr><th>Key</th>%s</tr>" % (esc(role), head)]
        for keys in chains:
            found = self.find(keys, self.active)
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
            out.append('<tr data-key="%s"><th><code>%s</code></th>%s</tr>'
                       % (esc(keys[0]), esc(keys[0]), "".join(cells)))
        return self.document("Talos settings: " + role, scope, "".join(out) + "</table></main>")


Scope = collections.namedtuple("Scope", "table server_project")


def render(scope, path, query):
    """The page for a path, or None for an unknown one."""
    project = scope.server_project
    if path == "/" and project:
        return Config(scope.table, project).scope_page(scope, path, query.get("view", [""])[0])
    if path in ("/", "/global"):
        return Config(scope.table, None).scope_page(scope, "/global", query.get("view", [""])[0])
    if path.startswith("/project/") and project and urllib.parse.unquote(path[len("/project/"):]) == project.slug:
        return Config(scope.table, project).scope_page(
            scope, "/project/" + urllib.parse.quote(project.slug), query.get("view", [""])[0])
    if path.startswith("/agent/") and path[len("/agent/"):] in ROLES:
        if query.get("scope") == ["global"]:
            project = None
        return Config(scope.table, project).agent_page(scope, path[len("/agent/"):])
    return None


class Server(ThreadingHTTPServer):
    daemon_threads = True
    block_on_close = False

    def server_bind(self):
        # HTTPServer's own bind resolves the host name, which can stall for seconds.
        socketserver.TCPServer.server_bind(self)
        self.server_name, self.server_port = self.server_address[:2]


class Handler(BaseHTTPRequestHandler):
    server_version = "talos-settings"
    sys_version = ""
    timeout = 30

    def __getattr__(self, name):
        if name.startswith("do_"):  # every method passes the same access checks
            return self.respond
        raise AttributeError(name)

    def log_message(self, *args):
        pass  # a request line holds the token

    def end_headers(self):
        self.send_header("Content-Security-Policy", CSP)
        self.send_header("X-Content-Type-Options", "nosniff")
        super().end_headers()

    def matches(self, value):
        return hmac.compare_digest(value.encode("utf-8", "replace"), self.server.token.encode("ascii"))

    def reply(self, status, text, kind="text/plain", headers=()):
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
        self.server.last_request = time.monotonic()
        port = self.server.server_port
        hosts = self.headers.get_all("Host") or []
        if len(hosts) != 1 or hosts[0] not in ("127.0.0.1:%d" % port, "localhost:%d" % port):
            return self.reply(403, "forbidden\n")
        path, _, raw = self.path.partition("?")
        query = urllib.parse.parse_qs(raw, keep_blank_values=True)
        if "t" in query:
            allowed = all(self.matches(v) for v in query["t"])
        else:
            pairs = [p.strip().partition("=") for h in self.headers.get_all("Cookie") or []
                     for p in h.split(";")]
            allowed = any(name == COOKIE and self.matches(value) for name, _, value in pairs)
        if not allowed:
            return self.reply(403, "forbidden\n")
        if self.command not in ("GET", "HEAD"):
            return self.reply(405, "read-only\n", headers=[("Allow", "GET, HEAD")])
        if "t" in query:
            # One leading slash: "//host" would redirect off this server.
            cookie = "%s=%s; HttpOnly; SameSite=Strict; Path=/" % (COOKIE, self.server.token)
            return self.reply(303, "", headers=[("Location", "/" + path.lstrip("/\\")), ("Set-Cookie", cookie)])
        if path == "/style.css":
            return self.reply(200, CSS, "text/css")
        page = render(self.server.scope, path, query)
        if page is None:
            return self.reply(404, "not found\n")
        return self.reply(200, page, "text/html")


class Parser(argparse.ArgumentParser):
    def error(self, message):
        sys.stderr.write("settings: %s\n" % message)
        print("stop reason=usage")
        sys.exit(2)


def main():
    parser = Parser(prog="talos.sh settings", add_help=False, allow_abbrev=False)
    parser.add_argument("--repo")
    parser.add_argument("--port", type=int, default=0)
    parser.add_argument("--no-open", action="store_true")
    args = parser.parse_args()
    if not 0 <= args.port <= 65535:
        parser.error("--port must be 0-65535")
    if args.repo is not None and not os.path.isdir(args.repo):
        parser.error("--repo is not a directory")
    idle = os.environ.get("TALOS_SETTINGS_IDLE_S", "")
    idle = int(idle) if re.match(r"[1-9][0-9]{0,8}\Z", idle) else 600

    scope = Scope(load_table(), find_project(args.repo))
    try:
        server = Server(("127.0.0.1", args.port), Handler)
    except OSError as error:
        sys.exit("settings: cannot listen on 127.0.0.1:%d: %s" % (args.port, error.strerror))
    server.scope = scope
    server.token = secrets.token_hex(32)
    server.timeout = 0.2

    closing = []
    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, lambda *_: closing.append("signal"))
    url = "http://127.0.0.1:%d/?t=%s" % (server.server_port, server.token)
    print("settings=" + url, flush=True)
    opener = shutil.which("open" if sys.platform == "darwin" else "xdg-open")
    if opener and not args.no_open and os.environ.get("TALOS_SETTINGS_NO_OPEN") != "1":
        subprocess.Popen([opener, url], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL)

    server.last_request = time.monotonic()
    while not closing:
        server.handle_request()
        if time.monotonic() - server.last_request >= idle:
            closing.append("idle")
    server.server_close()
    print("settings: closed reason=%s" % closing[0], flush=True)


if __name__ == "__main__":
    main()
