"""talos_settings_projects.py -- the project picker and the Projects page of the
settings page (#1148).

The list of projects is the project map's registry, <TALOS_HOME>/maps/index.json:
there is no second list, and only `talos.sh map` (offline) and `map --forget`
write it. "Link to..." is a choice of this server's session and writes nothing.
Stdlib only.
"""

import collections
import html
import json
import os
import re
import subprocess
import sys
import urllib.parse

import talos_settings_save
from talos_settings_save import Refused, bad

HERE = os.path.dirname(os.path.abspath(__file__))
RECENT = 5
MAP_TIMEOUT_S = 60
PROVIDERS = (("github", "GitHub"), ("azure", "Azure"), ("gitlab", "GitLab"))
SORTS = (("active", "last active"), ("name", "name"), ("keys", "keys set"))

# root is the checkout; path its config file; pointed: that file was named, so
# its absence is a problem to show.
Project = collections.namedtuple("Project", "slug path pointed root")


def esc(value):
    return html.escape(str(value), quote=True)


def git(directory, *args):
    try:
        done = subprocess.run(["git", "-C", directory] + list(args), stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL)
    except OSError:
        return ""
    return done.stdout.decode("utf-8", "replace").strip() if done.returncode == 0 else ""


def url_of(slug):
    return "/project/" + urllib.parse.quote(slug)


# ── the registry ─────────────────────────────────────────────────────────────
def registry(global_path):
    """({slug: entry}, problem): the map's index, empty when it cannot be read."""
    path = os.path.join(os.path.dirname(global_path), "maps", "index.json")
    data, problem, _ = talos_settings_save.read_layer(path)
    return {slug: entry for slug, entry in data.items() if isinstance(entry, dict)}, problem


def text(entry, field):
    value = entry.get(field)
    return value if isinstance(value, str) else ""


def present(entry):
    """Whether the entry's root is still a checkout."""
    root = text(entry, "root")
    return os.path.isabs(root) and os.path.exists(os.path.join(root, ".git"))


def newest(entries):
    """The slugs, last active first."""
    return sorted(sorted(entries), key=lambda slug: text(entries[slug], "updated"), reverse=True)


def of_entry(slug, entry):
    config, root = text(entry, "config"), text(entry, "root")
    return Project(slug, config or os.path.join(root, "talos.pipeline.json"), bool(config), root)


def resolve(scope, entries, slug):
    """The project a page or a save of slug means in this session, or None: the
    server's own checkout or a registered one, with the file linked to it."""
    own, entry = scope.server_project, entries.get(slug)
    if own and slug == own.slug:
        found = own
    elif entry is not None and present(entry):
        found = of_entry(slug, entry)
    else:
        return None
    linked = scope.links.get(slug)
    return found._replace(path=linked, pointed=True) if linked else found


# ── one project's facts ──────────────────────────────────────────────────────
def count_keys(value):
    """How many keys a config file sets; "_" names are notes."""
    if isinstance(value, dict):
        return sum(count_keys(v) for k, v in value.items() if not k.startswith("_"))
    return 0 if value is None or value == "" else 1


def file_facts(path):
    """(keys set, the file's own agents.profile); (None, "") for no file."""
    if not os.path.isfile(path):
        return None, ""
    data = talos_settings_save.read_layer(path)[0]
    agents = data.get("agents")
    profile = agents.get("profile") if isinstance(agents, dict) else None
    return count_keys(data), profile.strip() if isinstance(profile, str) else ""


def keys_text(keys):
    return "no file yet" if keys is None else "%d key%s set" % (keys, "" if keys == 1 else "s")


def badge(talos_map, slug, entry):
    """"run going" for a live lane (#1147's rule), else the entry's stuck count."""
    try:
        if talos_settings_save.live_run(talos_map, slug, text(entry, "root")) is not None:
            return "run going"
    except Refused:  # unreadable: no claim either way, and a save still refuses
        pass
    found = re.search(r"\b([1-9][0-9]*) stuck\b", text(entry, "line"))
    return found.group(0) if found else ""


def facts(scope, entries, talos_map, slug):
    entry = entries[slug]
    gone = not present(entry)
    # The server's own pages honour its PIPELINE_CONFIG; the list shows the
    # registry's file, or the one linked in this session.
    path = scope.links.get(slug) or of_entry(slug, entry).path
    keys, profile = (None, "") if gone else file_facts(path)
    return {"slug": slug, "root": text(entry, "root"), "provider": text(entry, "provider"),
            "missing": gone, "path": path, "linked": slug in scope.links,
            "config": text(entry, "config"), "keys": keys, "profile": profile,
            "line": text(entry, "line"), "active": text(entry, "updated")[:10],
            "badge": "folder missing" if gone else badge(talos_map, slug, entry),
            "url": "" if gone else url_of(slug)}


# ── the picker ───────────────────────────────────────────────────────────────
def picker(scope, global_path, query):
    """What the dropdown lists: the newest RECENT projects, or every match."""
    entries = registry(global_path)[0]
    slugs = newest(entries)
    needle = query.strip().lower()
    if needle:
        found = [s for s in slugs if needle in s.lower() or needle in text(entries[s], "root").lower()]
    else:
        found = slugs[:RECENT]
    talos_map = talos_settings_save.load_map()
    rows = []
    for slug in found:
        one = facts(scope, entries, talos_map, slug)
        detail = [one["provider"] or "-", keys_text(one["keys"])]
        if one["profile"]:
            detail.append("profile " + one["profile"])
        detail.append("last active " + (one["active"] or "-"))
        rows.append({"slug": slug, "url": one["url"], "badge": one["badge"], "missing": one["missing"],
                     "detail": " · ".join(detail)})
    title = "%d matching" % len(rows) if needle else "Recent · %d of %d" % (len(rows), len(entries))
    return {"total": len(entries), "title": title, "projects": rows}


def badge_html(label):
    return ' <span class="badge">%s</span>' % esc(label) if label else ""


def picker_html(scope, global_path, current):
    """The header's "Settings for" button and its dropdown. current is the
    project of the page, None for the global scope."""
    listed = picker(scope, global_path, "")
    if current:
        name, path, keys = current.slug, current.path, keys_text(file_facts(current.path)[0])
    else:
        name, path, keys = "Global", global_path, ""
    rows = []
    for row in listed["projects"]:
        label = "<b>%s</b>" % esc(row["slug"])
        if row["url"]:
            label = '<a href="%s">%s</a>' % (esc(row["url"]), label)
        rows.append('<li data-slug="%s"%s>%s%s<small>%s</small></li>'
                    % (esc(row["slug"]), ' class="missing"' if row["missing"] else "", label,
                       badge_html(row["badge"]), esc(row["detail"])))
    own = scope.server_project
    unlisted = ""
    if own and own.slug not in registry(global_path)[0]:
        unlisted = '<p><a href="%s">%s</a><small>this checkout, not in the list</small></p>' % (
            esc(url_of(own.slug)), esc(own.slug))
    total = listed["total"]
    return ('<details class="picker"><summary>Settings for: <b>%s</b><small><code>%s</code>%s</small></summary>'
            '<div class="drop"><input type="search" id="pick-search" autocomplete="off" '
            'placeholder="Search %d projects by name or path…">'
            '<p><a href="/global">Global</a><small><code>%s</code></small></p>%s'
            '<small id="pick-title">%s</small><ul id="pick-list">%s</ul>'
            '<p class="foot"><a href="/projects">All projects (%d) →</a> '
            '<a href="/projects#add">+ Add a project…</a></p></div></details>'
            % (esc(name), esc(path), " · " + esc(keys) if keys else "", total, esc(global_path),
               unlisted, esc(listed["title"]), "".join(rows), total))


# ── the Projects page ────────────────────────────────────────────────────────
def options(choices, chosen):
    return "".join('<option value="%s"%s>%s</option>' % (
        esc(value), " selected" if value == chosen else "", esc(label)) for value, label in choices)


def row_html(one, global_active):
    if one["linked"]:
        config = "<code>%s</code><small>linked for this session</small>" % esc(one["path"])
    elif one["config"]:
        config = "<code>%s</code><small>PIPELINE_CONFIG of its last run</small>" % esc(one["config"])
    elif one["missing"]:
        config = "-"
    else:
        config = "none yet" if one["keys"] is None else "<code>%s</code>" % esc(one["path"])
    action = "" if one["missing"] else '<a href="%s">%s</a>' % (
        esc(one["url"]), "Set up" if one["keys"] is None else "Open")
    menu = ('<details class="menu"><summary title="more">⋯</summary><small>Removes this project from '
            "Talos's list only: no file and no config is deleted.</small>"
            '<button type="button" data-forget="%s">Remove from list</button></details>' % esc(one["slug"]))
    cells = (("project", "<b>%s</b><small><code>%s</code></small>" % (esc(one["slug"]), esc(one["root"] or "-"))),
             ("provider", esc(one["provider"] or "-")),
             ("config", config),
             ("keys", "-" if one["keys"] is None else str(one["keys"])),
             ("profile", esc(one["profile"] or "global (%s)" % (global_active or "none"))),
             ("activity", esc(one["line"] or "-") + badge_html(one["badge"])),
             ("active", esc(one["active"] or "-")),
             ("actions", action + menu))
    return '<tr data-slug="%s"%s>%s</tr>' % (
        esc(one["slug"]), ' class="missing"' if one["missing"] else "",
        "".join('<td data-col="%s">%s</td>' % cell for cell in cells))


def unlinked(global_path, entries):
    """The <TALOS_HOME>/*.pipeline.json files that are no entry's config."""
    home = os.path.dirname(global_path)
    taken = {os.path.realpath(text(e, "config")) for e in entries.values() if text(e, "config")}
    try:
        names = sorted(os.listdir(home))
    except OSError:
        return []
    paths = [os.path.join(home, n) for n in names if n.endswith(".pipeline.json")
             and not n.startswith(".") and n != os.path.basename(global_path)]
    return [p for p in paths if os.path.isfile(p) and os.path.realpath(p) not in taken]


def unlinked_html(scope, global_path, entries):
    targets = [(slug, slug) for slug in sorted(entries) if present(entries[slug])]
    items = []
    for path in unlinked(global_path, entries):
        linked = ", ".join(slug for slug, file in sorted(scope.links.items()) if file == path)
        items.append(
            '<li data-file="%s"><code>%s</code>%s<details class="menu"><summary>Link to…</summary>'
            '<select>%s</select> <button type="button" data-link="%s">Link</button></details></li>'
            % (esc(path), esc(path), "<small>linked to %s for this session</small>" % esc(linked) if linked else "",
               options(targets, ""), esc(path)))
    return ('<aside id="unlinked"><h2>Config files not linked to a project</h2><small>Linking opens the file '
            "as that project's for this session; the list is not changed.</small><ul>%s</ul></aside>"
            % ("".join(items) or "<li>None.</li>"))


def projects_body(scope, global_path, global_active, query):
    """(body, problem) of /projects, filtered and sorted by its query."""
    entries, problem = registry(global_path)
    needle, provider, order = (query.get(k, [""])[0] for k in ("q", "provider", "sort"))
    talos_map = talos_settings_save.load_map()
    rows = [facts(scope, entries, talos_map, slug) for slug in newest(entries)]
    low = needle.strip().lower()
    rows = [r for r in rows if low in r["slug"].lower() or low in r["root"].lower()]
    if provider in dict(PROVIDERS):
        rows = [r for r in rows if r["provider"] == provider]
    if order == "name":
        rows.sort(key=lambda r: r["slug"].lower())
    elif order == "keys":
        rows.sort(key=lambda r: -(r["keys"] or 0))  # stable: newest first among equals
    head = ("Project", "Provider", "Config file", "Keys set", "Profile", "Activity", "Last active", "")
    table = ("<table><tr>%s</tr>%s</table>" % ("".join("<th>%s</th>" % h for h in head),
                                               "".join(row_html(r, global_active) for r in rows)))
    body = ('<div class="layout"><main><h1>Projects</h1><form id="filters" method="get" action="/projects">'
            '<input type="search" name="q" value="%s" placeholder="Search by name or path"> '
            '<label>Provider <select name="provider">%s</select></label> '
            '<label>Sort by <select name="sort">%s</select></label> <button>Apply</button></form>%s%s'
            '<form id="add"><h2>Add a project…</h2><input name="path" size="60" '
            'placeholder="/absolute/path/to/a/checkout"> <button>Add</button>'
            "<small>A folder holding .git; <code>talos.sh map</code> runs there, offline.</small>"
            '<p class="error" role="alert"></p></form></main>%s</div>'
            % (esc(needle), options((("", "All"),) + PROVIDERS, provider), options(SORTS, order or "active"),
               table, "" if rows else "<p>No project matches.</p>",
               unlinked_html(scope, global_path, entries)))
    return body, problem


# ── changes ──────────────────────────────────────────────────────────────────
def run_map(args, cwd, env):
    """`talos.sh map <args>`, the registry's only writer: its stdout."""
    try:
        done = subprocess.run(["bash", os.path.join(HERE, "talos.sh"), "map"] + args, cwd=cwd, env=env,
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                              timeout=MAP_TIMEOUT_S)
    except (OSError, subprocess.TimeoutExpired) as error:
        bad("talos.sh map did not finish (%s)" % type(error).__name__)
    out = done.stdout.decode("utf-8", "replace")
    if done.returncode:
        found = re.search(r"^stop reason=\S+", out, re.M)
        bad("talos.sh map failed: %s" % (found.group(0) if found else "exit %d" % done.returncode))
    return out


def readable(global_path):
    """The registry's entries; refused when it cannot be read: a map run would
    then replace it with its own entry alone."""
    entries, problem = registry(global_path)
    if problem:
        bad(problem + ", fix it first")
    return entries


def add(global_path, path, env=None):
    """Register the checkout at path and return its slug. Without env, the
    server's own config pointers are dropped: they name another repository."""
    if not path:
        bad("give a folder path")
    if not os.path.isabs(path):
        bad("not an absolute path")
    if not os.path.exists(path):
        bad("no such folder")
    if not os.path.isdir(path):
        bad("not a directory")
    if not os.path.exists(os.path.join(path, ".git")):
        bad("the folder holds no .git")
    top = git(path, "rev-parse", "--show-toplevel")
    if not top or os.path.realpath(top) != os.path.realpath(path):  # else map would name a parent
        bad("git does not read the folder as a checkout")
    readable(global_path)
    if env is None:
        env = {k: v for k, v in os.environ.items() if k not in ("PIPELINE_CONFIG", "PIPELINE_REPO")}
    out = run_map([], path, env)
    page = re.search(r"^map=(.+)$", out, re.M)
    name = os.path.basename(page.group(1)) if page else None
    for slug, entry in registry(global_path)[0].items():
        if name and entry.get("file") == name:
            return slug
    bad("talos.sh map did not add the project, try again")


def adopt(global_path, project):
    """The server's own project under the registry's slug. A checkout no entry
    names is added; one that cannot be stays as it was, with a line on stderr."""
    root = os.path.realpath(project.root)
    top = git(root, "rev-parse", "--show-toplevel")
    if not top or os.path.realpath(top) != root:
        return project
    common = git(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
    # Only <checkout>/.git lies in its checkout: a submodule's git dir and a bare
    # repository sit in a directory their siblings share.
    main = os.path.realpath(os.path.dirname(common)) if os.path.basename(common) == ".git" else root
    env = dict(os.environ)
    if project.pointed:
        env["PIPELINE_CONFIG"] = os.path.abspath(project.path)
    try:
        entries = readable(global_path)
        slug = next((s for s in newest(entries) if text(entries[s], "root")
                     and os.path.realpath(text(entries[s], "root")) == main), None)
        slug = slug or add(global_path, project.root, env)
    except Refused as refused:
        sys.stderr.write("settings: this checkout was not added: %s\n" % refused.body["errors"][0]["message"])
        return project
    return project._replace(slug=slug)


# ── the requests ─────────────────────────────────────────────────────────────
def request_field(raw, name):
    try:
        value = json.loads(raw.decode("utf-8"))[name]
    except (ValueError, KeyError, TypeError, RecursionError):
        value = None
    if not isinstance(value, str):
        talos_settings_save.refuse(400, "bad-request", "the request needs %s" % name)
    return value


def save_target(scope, global_path, raw):
    """The project a save writes: the body's "project", else the server's own."""
    try:
        slug = json.loads(raw.decode("utf-8")).get("project")
    except (ValueError, AttributeError, RecursionError):
        slug = None  # the save itself refuses such a body
    if slug is None:
        if not scope.server_project:
            return None
        slug = scope.server_project.slug
    project = resolve(scope, registry(global_path)[0], slug) if isinstance(slug, str) else None
    if project is None:
        talos_settings_save.refuse(409, "unknown-project", "that project is not in the list, reload")
    return project


def post_add(scope, global_path, raw):
    slug = add(global_path, request_field(raw, "path"))
    return {"ok": True, "slug": slug, "url": url_of(slug)}


def post_forget(scope, global_path, raw):
    slug = request_field(raw, "slug")
    if slug not in readable(global_path):
        bad("that project is not in the list, reload")
    run_map(["--forget", slug], HERE, dict(os.environ))
    scope.links.pop(slug, None)
    return {"ok": True}


def post_link(scope, global_path, raw):
    slug, path = request_field(raw, "slug"), request_field(raw, "file")
    entries = readable(global_path)
    if path not in unlinked(global_path, entries):  # never an arbitrary path
        bad("not one of the files listed, reload")
    if slug not in entries or not present(entries[slug]):
        bad("that project cannot be opened, reload")
    scope.links[slug] = path
    return {"ok": True, "url": url_of(slug)}


POSTS = {"/projects/add": post_add, "/projects/forget": post_forget, "/projects/link": post_link}
