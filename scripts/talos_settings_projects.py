"""talos_settings_projects.py -- the project picker and the fleet view of the
served dashboard (#1148, one dashboard #1237).

The list of projects is the project map's registry, <TALOS_HOME>/maps/index.json:
there is no second list, and only `talos.sh map` (offline) and `map --forget`
write it. "Link to..." is a choice of this server's session and writes nothing.
The fleet view is the dashboard's `/` (#1237, redesigned in #1239): four stat
tiles summed over the registry, one card per registered project -- its state,
what it is doing now, four numbers, its provider and profile, links to its map
page and its settings page -- and a Needs-you column of every project's blocked
issues, oldest first; it also holds the add, forget and link controls. It reads
only what `talos.sh map` wrote into maps/index.json, plus each project file's
agents.profile. The add card does not make anyone type a path to find a
checkout: `GET /folders` lists one directory's folders (#1298), and the card
suggests the checkouts a bounded scan finds under the home directory. Stdlib
only.
"""

import collections
import datetime
import html
import json
import os
import re
import subprocess
import sys
import time
import urllib.parse

import talos_settings_save
import talos_ui
import talos_ui_probe
from talos_settings_save import Refused, bad

HERE = os.path.dirname(os.path.abspath(__file__))
RECENT = 5
MAP_TIMEOUT_S = 60
GIT_TIMEOUT_S = 10  # a local git read: a POST holds the save lock while it runs (#1705)
# A card whose state was last read longer ago than this is Stale (#1239).
STALE_DAYS = 7
MONTHS = ("Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec")
# A needs row's link: only a web address, never a script or a local path.
WEB_URL = re.compile(r"https?://[^\s\x00-\x1f]+\Z")

# root is the checkout; path its config file; pointed: that file was named, so
# its absence is a problem to show.
Project = collections.namedtuple("Project", "slug path pointed root")


def esc(value):
    return html.escape(str(value), quote=True)


def git(directory, *args):
    try:
        done = subprocess.run(["git", "-C", directory] + list(args), stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL, timeout=GIT_TIMEOUT_S)
    except (OSError, subprocess.TimeoutExpired):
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
    server's own checkout or a registered one, with the file linked to it. None
    too for a project whose files did not answer: nothing may read them."""
    if slug in talos_ui_probe.silent():
        return None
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
    silent = slug in talos_ui_probe.silent()  # then the registry's facts alone
    gone = not silent and not present(entry)
    # The server's own pages honour its PIPELINE_CONFIG; the list shows the
    # registry's file, or the one linked in this session.
    path = scope.links.get(slug) or of_entry(slug, entry).path
    keys, profile = (None, "") if gone or silent else file_facts(path)
    return {"slug": slug, "root": text(entry, "root"), "provider": text(entry, "provider"),
            "missing": gone, "silent": silent, "path": path, "linked": slug in scope.links,
            "config": text(entry, "config"), "keys": keys, "profile": profile,
            "file": text(entry, "file"),
            "line": text(entry, "line"), "active": text(entry, "updated")[:10],
            "badge": "folder missing" if gone else "no answer" if silent else badge(talos_map, slug, entry),
            "url": "" if gone or silent else url_of(slug)}


def dashboard_url(one):
    """The project's dashboard page, or "": no map file, or no folder."""
    if one["file"] and not one["missing"]:
        return "/map/" + urllib.parse.quote(one["file"], safe="")
    return ""


# ── the picker ───────────────────────────────────────────────────────────────
def picker(scope, global_path, query, fleet=False):
    """What the dropdown lists: the newest RECENT projects, or every match.
    On the Fleet page (fleet) a row opens the project's dashboard, else its
    settings page."""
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
        detail = [one["provider"] or "-", "files did not answer" if one["silent"] else keys_text(one["keys"])]
        if one["profile"]:
            detail.append("profile " + one["profile"])
        detail.append("last active " + (one["active"] or "-"))
        url = (fleet and dashboard_url(one)) or one["url"]
        rows.append({"slug": slug, "url": url, "badge": one["badge"], "missing": one["missing"],
                     "detail": " · ".join(detail)})
    title = "%d matching" % len(rows) if needle else "Recent · %d of %d" % (len(rows), len(entries))
    return {"total": len(entries), "title": title, "projects": rows}


def badge_html(label):
    return ' <span class="badge">%s</span>' % esc(label) if label else ""


def picker_html(scope, global_path, current, fleet=False):
    """The header's project switcher (#1239): a button naming the page's scope
    and its dropdown, whose first entry is "All projects" (the fleet view `/`),
    then a search of the registry, the global page and the newest projects.
    current is the project of the page, None for the global scope and the
    fleet view."""
    listed = picker(scope, global_path, "", fleet)
    if current:
        name, path, keys = current.slug, current.path, keys_text(file_facts(current.path)[0])
    elif fleet:
        name, path, keys = "All projects", global_path, ""
    else:
        name, path, keys = "Global", global_path, ""
    rows = []
    for row in listed["projects"]:
        label = "<b>%s</b>" % esc(row["slug"])
        if row["url"]:
            label = '<a href="%s"%s>%s</a>' % (esc(row["url"]), talos_ui.link_attrs(row["url"]), label)
        rows.append('<li data-slug="%s"%s>%s%s<small>%s</small></li>'
                    % (esc(row["slug"]), ' class="missing"' if row["missing"] else "", label,
                       badge_html(row["badge"]), esc(row["detail"])))
    own = scope.server_project
    unlisted = ""
    if own and own.slug not in registry(global_path)[0]:
        unlisted = '<p><a href="%s"%s>%s</a><small>this checkout, not in the list</small></p>' % (
            esc(url_of(own.slug)), talos_ui.link_attrs(url_of(own.slug)), esc(own.slug))
    total = listed["total"]
    return ('<details class="picker"%s><summary aria-label="Switch project"><b>%s</b>'
            '<small><code>%s</code>%s</small><span class="caret"></span></summary>'
            '<div class="drop"><a class="all" href="/">All projects</a>'
            '<input type="search" id="pick-search" autocomplete="off" aria-label="Search projects" '
            'placeholder="Search %d projects by name or path…">'
            '<p><a href="/global">Global</a><small><code>%s</code></small></p>%s'
            '<small id="pick-title">%s</small><ul id="pick-list">%s</ul>'
            '<p class="foot"><a href="/">All projects (%d) →</a> '
            '<a href="/#add">+ Add a project…</a></p></div></details>'
            % (' data-fleet="1"' if fleet else "", esc(name), esc(path), " · " + esc(keys) if keys else "", total, esc(global_path),
               unlisted, esc(listed["title"]), "".join(rows), total))


# ── the fleet view ───────────────────────────────────────────────────────────
def options(choices, chosen):
    return "".join('<option value="%s"%s>%s</option>' % (
        esc(value), " selected" if value == chosen else "", esc(label)) for value, label in choices)


# ── the fleet's numbers (#1239) ──────────────────────────────────────────────
def now_utc():
    """"Now" as talos-map.py reads it: TALOS_NOW (unix seconds) pins the clock,
    for tests only."""
    pinned = os.environ.get("TALOS_NOW", "")
    if pinned.isdigit():
        return datetime.datetime.fromtimestamp(int(pinned), datetime.timezone.utc)
    return datetime.datetime.now(datetime.timezone.utc)


def parse_ts(value):
    """A registry time stamp (2026-12-07T10:00:00Z) as an aware datetime, or None."""
    if not isinstance(value, str) or not value:
        return None
    try:
        found = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    return found if found.tzinfo else found.replace(tzinfo=datetime.timezone.utc)


def day_month(when):
    """6 Dec: a date the way the fleet writes one, independent of the locale."""
    return "%d %s" % (when.day, MONTHS[when.month - 1])


def count(value):
    """A registry count: a non-negative int, else 0 (a null tokens_7d counts 0)."""
    return value if isinstance(value, int) and not isinstance(value, bool) and value >= 0 else 0


def short_count(n):
    """A count in short form: below 1000 as is, else K/M/B with one decimal only
    when the number is below 10 and not whole (330M, 1.5M, 12K)."""
    n = count(n)
    if n < 1000:
        return str(n)
    unit, mark = next((u, m) for u, m in ((10 ** 9, "B"), (10 ** 6, "M"), (10 ** 3, "K")) if n >= u)
    value = n / unit
    if value < 10:
        text = "%.1f" % value
        return (text[:-2] if text.endswith(".0") else text) + mark
    return "%d%s" % (round(value), mark)


def lanes_text(n):
    return "%d lane%s" % (n, "" if n == 1 else "s")


def mapping(entry, field):
    value = entry.get(field)
    return value if isinstance(value, dict) else {}


def card_state(entry, now):
    """(state, word, tone, now line) of one registry entry (#1239): Running when
    its run is going -- the role, issue and lanes of its newest lane --, else
    Stale when its state was read more than STALE_DAYS before now, else Idle
    with the day of its last map run. Running wins over Stale."""
    run = mapping(entry, "run")
    if run.get("going") is True:
        lanes, role, issue = count(run.get("lanes")), text(run, "role"), run.get("issue")
        doing = ("%s on #%d" % (role, issue)) if role and count(issue) else "Run going"
        return "running", "Running", "green", doing + (" · " + lanes_text(lanes) if lanes else "")
    read = parse_ts(entry.get("state_read"))
    if read and now - read > datetime.timedelta(days=STALE_DAYS):
        return "stale", "Stale", "amber", "No state read since " + day_month(read)
    last = parse_ts(entry.get("updated"))
    return "idle", "Idle", "grey", ("Last run " + day_month(last)) if last else "Never mapped"


def numbers_html(tiles):
    cells = [("merged", "Merged 7d", str(count(tiles.get("merged_7d"))), False),
             ("flight", "In flight", str(count(tiles.get("in_flight"))), False),
             ("needs", "Needs you", str(count(tiles.get("needs"))), count(tiles.get("needs")) > 0),
             ("tokens", "Tokens 7d", short_count(tiles["tokens_7d"]) if count(tiles.get("tokens_7d"))
              or tiles.get("tokens_7d") == 0 else "–", False)]
    return '<div class="nums">%s</div>' % "".join(
        '<div data-num="%s"%s><span>%s</span><b class="v">%s</b></div>'
        % (key, ' class="amber"' if amber else "", label, esc(value)) for key, label, value, amber in cells)


def card_html(one, entry, now):
    """One fleet card (#1239): the owner above the repo name, its state pill,
    what it is doing now, four numbers, its provider and profile pills, and its
    Dashboard and Settings links; the forget menu sits in the foot. A project
    whose folder is gone links neither: there is nothing to open, only the
    registry entry left to remove."""
    owner, _, repo = one["slug"].rpartition("/")
    state, word, tone, doing = card_state(entry, now)
    links = []
    name = esc(repo or one["slug"])
    dashboard = dashboard_url(one)
    if dashboard:
        name = '<a href="%s"%s>%s</a>' % (dashboard, talos_ui.link_attrs(dashboard), name)
        links.append('<a class="btn mini" href="%s"%s>Dashboard</a>' % (dashboard, talos_ui.link_attrs(dashboard)))
    if one["url"]:
        links.append('<a class="btn mini" href="%s"%s>Settings</a>' % (esc(one["url"]), talos_ui.link_attrs(one["url"])))
    pills = ['<span class="pill soft provider">%s</span>' % esc(one["provider"])] if one["provider"] else []
    if one["profile"]:
        pills.append('<span class="pill soft profile" title="agents.profile in the project file">%s</span>'
                     % esc(one["profile"]))
    if one["missing"] or one["silent"]:
        pills.append(badge_html(one["badge"]).strip())
    menu = ('<details class="menu"><summary title="more">⋯</summary><small>Removes this project from '
            "Talos's list only: no file and no config is deleted.</small>"
            '<button type="button" data-forget="%s">Remove from list</button></details>' % esc(one["slug"]))
    return ('<div class="card fcard%s" data-project="%s" data-state="%s"><div class="fhead"><div>'
            '<small class="owner">%s</small><h3 class="name">%s</h3></div>'
            '<span class="pill state %s"><i></i>%s</span></div><p class="now">%s</p>%s'
            '<p class="pills">%s</p><div class="foot"><span class="links">%s</span>%s</div></div>'
            % (" missing" if one["missing"] else "", esc(one["slug"]), state, esc(owner), name, tone, word,
               esc(doing), numbers_html(mapping(entry, "tiles")), "".join(pills), " ".join(links), menu))


def tiles_html(entries):
    """The fleet's four stat tiles, each a sum over the registry (#1239)."""
    going = [mapping(e, "run") for e in entries.values() if mapping(e, "run").get("going") is True]
    tiles = [mapping(e, "tiles") for e in entries.values()]
    needs = sum(count(t.get("needs")) for t in tiles)
    lanes = sum(count(r.get("lanes")) for r in going)
    cells = [("running", "", "Running now", str(len(going)), lanes_text(lanes)),
             ("needs", " amber" if needs else "", "Needs you", str(needs), "blocked issues"),
             ("merged", "", "Merged, last 7 days", str(sum(count(t.get("merged_7d")) for t in tiles)), ""),
             ("tokens", "", "Tokens, last 7 days", short_count(sum(count(t.get("tokens_7d")) for t in tiles)), "")]
    return '<div class="tiles">%s</div>' % "".join(
        '<div class="tile%s" data-tile="%s"><span>%s</span><b>%s</b>%s</div>'
        % (tone, key, label, esc(value), "<small>%s</small>" % esc(note) if note else "")
        for key, tone, label, value, note in cells), needs


def needs_html(entries, total):
    """The Needs-you column (#1239): every project's blocked issues as the
    registry lists them, oldest first (an undated one last), each linking its
    issue; then the count of every blocked issue, which the registry may list
    only in part."""
    rows = []
    for slug in sorted(entries):
        for need in entries[slug].get("needs") or []:
            if isinstance(need, dict) and count(need.get("issue")):
                rows.append((slug, need))
    rows.sort(key=lambda row: (text(row[1], "since") == "", text(row[1], "since")))
    items = []
    for slug, need in rows:
        since = parse_ts(need.get("since"))
        inner = ('<span class="head">%s · #%d</span><span class="date">%s</span><span class="title">%s</span>'
                 % (esc(slug), need["issue"], esc(day_month(since)) if since else "", esc(text(need, "title"))))
        url = text(need, "url")
        items.append("<li>%s</li>" % ('<a href="%s"%s>%s</a>' % (esc(url), talos_ui.link_attrs(url), inner) if WEB_URL.match(url) else inner))
    return ('<aside class="needs-col"><h2>Needs you</h2><ul id="needs-list">%s</ul>'
            '<p id="needs-all">All %d blocked issue%s</p></aside>'
            % ("".join(items) or "<li>Nothing is blocked.</li>", total, "" if total == 1 else "s"))


def unlinked(global_path, entries):
    """The <TALOS_HOME>/*.pipeline.json files that are no entry's config."""
    home = os.path.dirname(global_path)
    silent = talos_ui_probe.silent()
    # A silent project's file stays its own, by its name alone: nothing resolves it.
    taken = {os.path.abspath(text(e, "config")) if slug in silent else os.path.realpath(text(e, "config"))
             for slug, e in entries.items() if text(e, "config")}
    try:
        names = sorted(os.listdir(home))
    except OSError:
        return []
    paths = [os.path.join(home, n) for n in names if n.endswith(".pipeline.json")
             and not n.startswith(".") and n != os.path.basename(global_path)]
    return [p for p in paths if os.path.isfile(p) and not taken & {os.path.abspath(p), os.path.realpath(p)}]


def unlinked_html(scope, global_path, entries):
    targets = [(slug, slug) for slug in sorted(entries)
               if slug not in talos_ui_probe.silent() and present(entries[slug])]
    items = []
    for path in unlinked(global_path, entries):
        linked = ", ".join(slug for slug, file in sorted(scope.links.items()) if file == path)
        items.append(
            '<li data-file="%s"><code>%s</code>%s<details class="menu"><summary>Link to…</summary>'
            '<select>%s</select><button type="button" class="btn mini" data-link="%s">Link</button></details></li>'
            % (esc(path), esc(path), "<small>linked to %s for this session</small>" % esc(linked) if linked else "",
               options(targets, ""), esc(path)))
    return ('<section class="card" id="unlinked"><h2>Config files not linked to a project</h2><small>Linking opens '
            "the file as that project's for this session; the list is not changed.</small><ul>%s</ul></section>"
            % ("".join(items) or "<li>None.</li>"))


# ── the folder browser (#1298) ───────────────────────────────────────────────
# "Which checkout?" answered by pointing instead of typing. The dashboard
# already runs on 127.0.0.1 for this user alone, behind the cookie every other
# path needs, so a listing is only ever of this user's own folders -- and even
# that stays inside their home directory, folders only, never a file or its
# contents.

# The scan never enters these: a dependency tree, a build output or a cache
# holds no checkout anyone means to add and is far too large to walk. Names
# starting with "." are skipped as well, so nothing hidden is ever listed.
SCAN_SKIP = frozenset((
    "node_modules", "bower_components", "vendor", "dist", "build", "out", "target",
    "venv", ".venv", "env", "envs", "virtualenvs", "site-packages", "__pycache__",
    "Library", "AppData", "Downloads", "Pictures", "Music", "Movies", "Videos",
    ".cache", ".cargo", ".rustup", ".gradle", ".m2", ".npm", ".Trash", ".Trash-1000"))
SCAN_DEPTH = 3       # folder levels below home the checkout scan enters
SCAN_SECONDS = 2.0   # the whole scan's time limit: a first page load waits, then shows what it has
SCAN_LIMIT = 12      # suggestions the card lists


def home_dir():
    """The user's home directory, symlinks resolved: the browser's whole world."""
    return os.path.realpath(os.path.expanduser("~"))


def inside(path, home):
    """Whether an already-resolved path is home itself or below it."""
    return path == home or path.startswith(home + os.sep)


def folder_listing(raw_path):
    """(status, payload) of GET /folders?path=<dir>: the non-hidden folders one
    directory holds -- each with the .git and talos.pipeline.json it contains --
    and its parent while that is still inside home. A path that resolves outside
    home, through a symlink included, is refused 403; a path that is missing or
    unreadable answers a JSON error. Nothing here raises to the socket."""
    home = home_dir()
    target = raw_path.strip() if isinstance(raw_path, str) else ""
    if "\x00" in target:
        # No syscall takes a NUL: os.path.realpath would raise ValueError, which
        # is not an OSError and so slips past the guards below. Answer it here.
        return 400, {"ok": False, "error": "that path is not valid"}
    real = os.path.realpath(os.path.expanduser(target) if target else home)
    if not inside(real, home):
        return 403, {"ok": False, "error": "only folders inside %s can be listed" % home}
    try:
        names = sorted(os.listdir(real))
    except FileNotFoundError:
        return 404, {"ok": False, "error": "no such folder"}
    except NotADirectoryError:
        return 400, {"ok": False, "error": "that path is not a folder"}
    except PermissionError:
        return 400, {"ok": False, "error": "that folder cannot be read"}
    except OSError:
        return 400, {"ok": False, "error": "that folder cannot be listed"}
    folders = []
    for name in names:
        if name.startswith("."):
            continue
        full = os.path.join(real, name)
        try:
            # A folder whose own contents the guard above would still list: a
            # symlink out of home is never offered, only refused.
            if not os.path.isdir(full) or not inside(os.path.realpath(full), home):
                continue
        except OSError:
            continue
        folders.append({"name": name, "path": full,
                        "git": os.path.exists(os.path.join(full, ".git")),
                        "talos": os.path.isfile(os.path.join(full, "talos.pipeline.json"))})
    return 200, {"ok": True, "path": real,
                 "parent": None if real == home else os.path.dirname(real),
                 "folders": folders}


def find_checkouts(home, max_depth=SCAN_DEPTH, time_limit=SCAN_SECONDS):
    """Checkout roots under home, shallowest first: no deeper than max_depth
    folder levels, hidden folders and SCAN_SKIP never entered, symlinked folders
    never followed, and never walking for longer than time_limit seconds."""
    found, queue, deadline = [], [(home, 0)], time.monotonic() + time_limit
    while queue:
        if time.monotonic() > deadline:
            break
        folder, depth = queue.pop(0)
        if depth >= max_depth:
            continue
        try:
            names = sorted(os.listdir(folder))
        except OSError:
            continue
        for name in names:
            if name.startswith(".") or name in SCAN_SKIP:
                continue
            full = os.path.join(folder, name)
            try:
                if os.path.islink(full) or not os.path.isdir(full):
                    continue
            except OSError:
                continue
            if os.path.exists(os.path.join(full, ".git")):
                found.append(full)
            queue.append((full, depth + 1))
    return found


def suggestions(global_path, limit=SCAN_LIMIT):
    """Checkouts under home the registry does not already name, shallowest
    first: the card's one-click starting points."""
    known = {os.path.realpath(text(e, "root")) for e in registry(global_path)[0].values()
             if text(e, "root")}
    return [one for one in find_checkouts(home_dir()) if one not in known][:limit]


def suggestions_html(global_path):
    """suggestions_list(), or nothing when a folder under home did not answer."""
    answered, built = talos_ui_probe.call(("suggestions", global_path), lambda step: suggestions_list(global_path))
    return built if answered else ""


def suggestions_list(global_path):
    """The add card's suggestions list (#1298), each row with its own Add
    button. Nothing at all when the scan found none: Browse… and the typed path
    still work, and an empty list would only say "slow disk"."""
    hits = suggestions(global_path)
    if not hits:
        return ""
    return ('<div id="suggest"><h3>Checkouts under your home not yet added</h3><ul id="suggestions">%s</ul></div>'
            % "".join('<li data-path="%s"><code>%s</code>%s<button type="button" class="btn mini" '
                      'data-add="%s">Add</button></li>'
                      % (esc(one), esc(one), flags_html(one), esc(one)) for one in hits))


def flags_html(checkout):
    """The card's hint about what a folder already holds."""
    tags = [kind for kind, marked in (("git", os.path.exists(os.path.join(checkout, ".git"))),
                                      ("talos", os.path.isfile(os.path.join(checkout, "talos.pipeline.json"))))
            if marked]
    return '<span class="tags">%s</span>' % esc(" ".join(tags)) if tags else ""


def browser_html():
    """The browse panel, hidden until Browse… is clicked (#1298) and filled by
    app.js from /folders. Serving it empty keeps the card the shape it was."""
    return ('<div id="browse" hidden><div class="brow"><button type="button" class="btn mini" id="browse-up" '
            'disabled>Up</button><code id="browse-path">%s</code></div><ul id="folder-list"></ul>'
            '<p class="note" id="browse-note"></p></div>' % esc(home_dir()))


def fleet_body(scope, global_path, controls=True):
    """(body, problem) of the fleet view `/` (#1237, #1239): the four stat
    tiles, one card per registered project, newest first, the Needs-you
    column beside them, and the three controls that change the list. The
    header's switcher searches the same registry. With `controls` false the
    add card and its folder browser are left out: the Mission Control deck
    above renders them and the unlinked files, and an id must exist once on
    the page."""
    entries, problem = registry(global_path)
    talos_map = talos_settings_save.load_map()
    now = now_utc()
    cards = [card_html(facts(scope, entries, talos_map, slug), entries[slug], now) for slug in newest(entries)]
    tiles, total = tiles_html(entries)
    note = "" if cards else ("<p>No project is registered yet. Run <code>talos.sh map</code> in a "
                             "checkout, or add one below.</p>")
    controls_html = ""
    if controls:
        controls_html = (
            '<form id="add" class="card"><h2>Add a project…</h2><div class="addrow"><input name="path" '
            'placeholder="/absolute/path/to/a/checkout" aria-label="Checkout path">'
            '<button type="button" class="btn" id="browse-btn" aria-expanded="false" aria-controls="browse">'
            'Browse…</button><button class="btn">Add</button></div>%s'
            "<small>A folder holding .git; <code>talos.sh map</code> runs there, offline. Browse… lists the "
            "folders of your home directory and never leaves it.</small>%s"
            '<p class="error" role="alert"></p></form>'
            % (browser_html(), suggestions_html(global_path)))
    # Without its controls it is a section of another page, which has its own main.
    top, end = ("<main><h1>Fleet</h1>", "</main>") if controls else ("<div><h2>Fleet</h2>", "</div>")
    body = ('<div class="layout">%s<p class="meta">%s</p>%s'
            '<div class="fleet-wrap"><div><div class="fleet">%s</div>%s</div>%s</div>%s%s%s</div>'
            % (top, esc("%d project%s registered, newest first." % (len(cards), "" if len(cards) == 1 else "s")),
               tiles, "".join(cards), note, needs_html(entries, total), controls_html,
               unlinked_html(scope, global_path, entries) if controls else "", end))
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


def refuse_silent(slug):
    """A write to a project whose files did not answer says that, not "unknown"."""
    if slug in talos_ui_probe.silent():
        talos_settings_save.refuse(409, "no-answer", "%s: its files did not answer" % slug)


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
    if isinstance(slug, str):
        refuse_silent(slug)
    project = resolve(scope, registry(global_path)[0], slug) if isinstance(slug, str) else None
    if project is None:
        talos_settings_save.refuse(409, "unknown-project", "that project is not in the list, reload")
    return project


def post_add(scope, global_path, raw):
    path = request_field(raw, "path")
    # Asked before anything touches it: this request holds the save lock.
    if os.path.isabs(path) and talos_ui_probe.projects({path: (path, [])}):
        bad("that folder did not answer")
    slug = add(global_path, path)
    return {"ok": True, "slug": slug, "url": url_of(slug)}


def post_forget(scope, global_path, raw):
    slug = request_field(raw, "slug")
    if slug not in readable(global_path):
        bad("that project is not in the list, reload")
    run_map(["--forget", slug], HERE, dict(os.environ))
    scope.links.pop(slug, None)
    return {"ok": True}


def post_profile(scope, global_path, raw):
    """POST /profile (#1339): switch one project's profile from the header's
    profile control. Form-encoded (project, profile); answers 303 to the
    project page so it shows the new profile, or the refusal's status."""
    try:
        form = urllib.parse.parse_qs(raw.decode("utf-8"), keep_blank_values=True)
    except (UnicodeDecodeError, AttributeError):
        talos_settings_save.refuse(400, "bad-request", "not a form request")
    slug = (form.get("project") or [""])[0]
    name = (form.get("profile") or [""])[0].strip()
    refuse_silent(slug)
    project = resolve(scope, registry(global_path)[0], slug) if slug else None
    if project is None:
        talos_settings_save.refuse(409, "unknown-project", "that project is not in the list, reload")
    talos_settings_save.switch_profile(global_path, project, name)
    return talos_settings_save.Reply(303, "", (("Location", url_of(project.slug)),))


def post_link(scope, global_path, raw):
    slug, path = request_field(raw, "slug"), request_field(raw, "file")
    entries = readable(global_path)
    if path not in unlinked(global_path, entries):  # never an arbitrary path
        bad("not one of the files listed, reload")
    refuse_silent(slug)
    if slug not in entries or not present(entries[slug]):
        bad("that project cannot be opened, reload")
    scope.links[slug] = path
    return {"ok": True, "url": url_of(slug)}


# The three requests the fleet view makes, at the dashboard's own root (#1237).
POSTS = {"/add": post_add, "/forget": post_forget, "/link": post_link}
