"""talos_settings_save.py -- POST /save of the settings page (#1147).

One request holds the page's whole draft: a save request, or {"saves": [...]}
with one per project the draft touches. A save request holds, per file
("global" or "project"), the "path" and "sha256" the page was built from and a
list of "changes":

    {"op": "set", "key": "<dot path>", "value": <JSON>}   "" or null clears
    {"op": "clear", "key": "<dot path>"}
    {"op": "rename", "key": "<dot path>", "to": "<dot path>"}
    {"op": "replace", "text": "<the whole file>"}    the raw JSON editor (#1150)
    {"op": "new_profile", "name": "<n>", "prefix": "<dot path>"}
    {"op": "duplicate_profile", "from": "<n>", "name": "<m>", "prefix": "<dot path>"}
    {"op": "delete_profile", "name": "<n>"}

A profile op's optional "prefix" is the section it writes under (the user
file's projects.<slug> for the header's "Saves to" target, #1339); empty or
absent, it writes agents.profiles.<n> at the top level. POST /profile switches
one project's profile through switch_profile, with the same checks as a save.

Nothing is written unless every changed file passes: it has the path the page
showed and still holds what the page read, no live run holds the repository (any registered one for the
global file), and the loader itself (pipeline-config.sh --dump --strict over
temp copies of both files) finishes and reports nothing but unknown keys. What
cannot be read (a config file, the map's index, a lane record) refuses the save.
A form change gives a secret-typed key an env:NAME reference or nothing; the
raw editor's "replace" writes the text as typed.

No message built here holds a submitted value. Stdlib only.
"""

import copy
import datetime
import functools
import hashlib
import importlib.util
import json
import os
import re
import shutil
import stat
import subprocess
import tempfile
import urllib.parse

import talos_ui_probe

HERE = os.path.dirname(os.path.abspath(__file__))
LOADER_TIMEOUT_S = 60
WARN = "pipeline-config: [warn] "
REF = re.compile(r"env:[A-Za-z_][A-Za-z0-9_]*\Z")  # pipeline-config.sh's _REF
MASKED = "<masked>"  # what pipeline-config.sh --show prints for a literal secret


@functools.lru_cache(maxsize=None)
def table_rows():
    """The schema table of pipeline-defaults.sh, one tuple of fields per key."""
    out = subprocess.run(
        ["bash", "-c", '. "$1" && printf %s "$_TALOS_DEFAULTS_TSV"', "talos-settings",
         os.path.join(HERE, "pipeline-defaults.sh")],
        stdout=subprocess.PIPE, stdin=subprocess.DEVNULL, check=True).stdout.decode("utf-8")
    return tuple(tuple(line.split("\t")) for line in out.split("\n") if line)


def is_reference(value):
    """Whether a secret-typed key may show, and a form save may write, value."""
    return isinstance(value, str) and bool(REF.match(value))


class Refused(Exception):
    checked = False  # True: refused by a loader run that checked to its end

    def __init__(self, status, reason, errors, warnings=()):
        super().__init__(reason)
        self.status = status
        self.body = {"ok": False, "reason": reason, "errors": errors, "warnings": list(warnings)}


def refuse(status, reason, message, key=None):
    raise Refused(status, reason, [{"key": key, "message": message}])


def bad(message, key=None):
    refuse(422, "invalid", message, key)


class Reply:
    """An answer that is not a change's JSON: a status, its text and headers.
    POST /profile answers 303 to the project page, or its refusal's status."""

    def __init__(self, status, text="", headers=()):
        self.status, self.text, self.headers = status, text, headers


def read_bytes(path):
    """The file's bytes, or None when there is no file."""
    if not os.path.exists(path):
        return None
    if not os.path.isfile(path):
        bad("%s: not a regular file" % path)
    try:
        with open(path, "rb") as handle:
            return handle.read()
    except OSError as error:
        bad("%s: unreadable (%s)" % (path, error.strerror))


def digest(payload):
    """The base a page and a save compare: "" for no file."""
    return "" if payload is None else hashlib.sha256(payload).hexdigest()


def read_layer(path, required=False):
    """(mapping, problem, base), for a page. An unreadable file is empty, with
    the problem named. base is the sha256 a save checks ("" for no file yet), or
    None when the file cannot be rewritten."""
    if not path:
        return {}, None, None
    if not os.path.exists(path):
        return {}, "%s: file not found" % path if required else None, ""
    if not os.path.isfile(path):
        return {}, "%s: not a regular file" % path, None
    try:
        with open(path, "rb") as handle:
            payload = handle.read()
        data = json.loads(payload.decode("utf-8"))
    except Exception as error:  # the type only: a message may echo file content
        return {}, "%s: unreadable (%s)" % (path, type(error).__name__), None
    base = digest(payload)
    if data is None:
        return {}, None, base
    if not isinstance(data, dict):
        return {}, "%s: not a JSON object" % path, None
    return data, None, base


def parse(path, payload):
    """A file about to be rewritten, as a mapping; one that cannot be is refused."""
    if payload is None:
        return {}
    try:
        data = json.loads(payload.decode("utf-8"))
    except (ValueError, RecursionError) as error:  # the type only: a message may echo content
        bad("%s: unreadable (%s), fix it by hand first" % (path, type(error).__name__))
    if data is None:
        return {}
    if not isinstance(data, dict):
        bad("%s: not a JSON object, fix it by hand first" % path)
    return data


def not_json(path, why, line=None):
    raise Refused(422, "invalid", [{"key": None, "kind": "json", "line": line,
                                    "message": "%s: not valid JSON: %s" % (path, why)}])


def parse_text(path, text):
    """The mapping of the raw editor's text, refused at the parser's line."""
    if not isinstance(text, str):
        refuse(400, "bad-request", "a replace needs the file's text")
    try:
        data = json.loads(text, parse_constant=no_constant)
    except json.JSONDecodeError as error:  # error.msg is the parser's own words, never content
        not_json(path, "%s at line %d column %d" % (error.msg, error.lineno, error.colno), error.lineno)
    except (ValueError, RecursionError) as error:
        not_json(path, type(error).__name__)
    if not isinstance(data, dict):
        not_json(path, "the file must be one JSON object", 1)
    return data


def typed(text):
    """What a save of the raw editor writes: the text, ending in a newline."""
    try:
        return (text if text.endswith("\n") else text + "\n").encode("utf-8")
    except UnicodeError:
        bad("the text cannot be written as UTF-8")


def encode(data):
    try:
        return (json.dumps(data, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
    except (ValueError, RecursionError):
        bad("a value cannot be written as UTF-8 JSON")


# ── changes ──────────────────────────────────────────────────────────────────
def split_key(key):
    parts = key.split(".") if isinstance(key, str) else [""]
    if not all(parts):
        refuse(400, "bad-request", "a change needs a dot-path key")
    # The chip's projects.<slug> path (#1209) carries the registry slug, and a
    # repo name may hold dots (acme/widget.io): the page escapes them as %2E
    # (a literal % as %25) so the slug survives this split as ONE segment.
    # No other path segment can hold a percent sign -- table keys and profile
    # names are narrower, a generated slug is [A-Za-z0-9._/-] -- so this
    # unescape cannot touch any other key. Decode %2E before %25, the reverse
    # of the page's encode order.
    return [p.replace("%2E", ".").replace("%25", "%") for p in parts]


def spelled(data, parts):
    """parts as this mapping writes them: the bare `verify` list is the alias of
    verify.commands."""
    if parts == ["verify"] and isinstance(data.get("verify"), dict):
        return ["verify", "commands"]
    if parts == ["verify", "commands"] and isinstance(data.get("verify"), list):
        return ["verify"]
    return parts


def set_key(data, parts, value):
    if parts == ["verify"]:
        parts = spelled(data, parts)
    elif parts[0] == "verify" and len(parts) > 1 and isinstance(data.get("verify"), list):
        data["verify"] = {"commands": data["verify"]}
    node = data
    for i, part in enumerate(parts[:-1]):
        if node.get(part) is None:
            node[part] = {}
        node = node[part]
        if not isinstance(node, dict):
            bad("%s is not a mapping in this file" % ".".join(parts[:i + 1]), ".".join(parts))
    node[parts[-1]] = value


def clear_key(data, parts):
    """Drop the key, and the mappings that dropping it emptied. A profile's own
    body stays: an empty profile is still a profile."""
    parts = spelled(data, parts)
    chain = [data]
    for part in parts[:-1]:
        chain.append(chain[-1].get(part))
        if not isinstance(chain[-1], dict):
            return
    if parts[-1] not in chain[-1]:
        return
    del chain[-1][parts[-1]]
    for i in range(len(parts) - 1, 0, -1):
        if chain[i] or (i == 3 and parts[:2] == ["agents", "profiles"]):
            return
        del chain[i - 1][parts[i - 1]]


def holds(data, parts):
    for part in parts:
        if not isinstance(data, dict) or part not in data:
            return False
        data = data[part]
    return True


def taken(data, parts):
    """Whether this file sets the key, under either spelling of verify.commands."""
    return holds(data, parts) or holds(data, spelled(data, parts))


def rename_key(data, parts, to):
    key = ".".join(parts)
    if not holds(data, parts):
        bad("this file does not set it", key)
    if "*" in to or taken(data, to):
        bad("cannot rename it to %s" % ".".join(to), key)
    if parts[:-1] != to[:-1]:
        node = data
        for part in parts:
            node = node[part]
        clear_key(data, parts)
        set_key(data, to, node)
        return
    node = data
    for part in parts[:-1]:
        node = node[part]
    items = list(node.items())  # in place: the key keeps its position
    node.clear()
    node.update((to[-1] if name == parts[-1] else name, value) for name, value in items)


def profiles_of(data):
    agents = data.get("agents")
    found = agents.get("profiles") if isinstance(agents, dict) else None
    return found if isinstance(found, dict) else {}


def under(data, parts):
    """The mapping at parts, or {} when it is not there."""
    for part in parts:
        data = data.get(part) if isinstance(data, dict) else None
    return data if isinstance(data, dict) else {}


def check_endpoint_userinfo(data, parts):
    """Refuse a profile endpoint URL that carries a user name or password
    (#1339): the card shows only the host, and the credentials would sit in a
    plain config file. Matches agents.profiles.<n>.base_url at any prefix."""
    if len(parts) < 4 or parts[-1] != "base_url" or parts[-4] != "agents" or parts[-3] != "profiles":
        return
    value = data
    for part in parts:
        value = value.get(part) if isinstance(value, dict) else None
    if not isinstance(value, str) or not value:
        return
    key = ".".join(parts)
    try:
        parsed = urllib.parse.urlsplit(value)
        host = parsed.hostname
    except ValueError:
        # Fail closed: a URL the parser refuses is never written. The same
        # error used to pass the value through, credentials included.
        bad("%s must be a valid URL" % key, key)
    if parsed.username is not None or parsed.password is not None:
        bad("%s must not carry a user name or password" % key, key)
    if parsed.scheme not in ("http", "https") or not host:
        bad("%s must be an http(s) URL" % key, key)


def profile_name(change, field="name"):
    name = change.get(field)
    if not isinstance(name, str) or not name:
        bad("a profile needs a name", "agents.profiles")
    return name


def check_secrets(data, parts):
    """Refuse a set of parts that leaves a secret-typed key it touches (the key,
    a mapping above it, a path below it) holding anything but a reference."""
    for key, kind in (row[:2] for row in table_rows()):
        secret = key.split(".")
        if kind != "secret" or any(a != b for a, b in zip(secret, parts)):
            continue
        value = data
        for part in secret:
            value = value.get(part) if isinstance(value, dict) else None
        if value not in (None, "") and not is_reference(value):
            bad("%s is a secret: the form saves only an env:NAME reference there" % key, key)


def merged_profiles(global_path, project, current):
    """Every profile a project page shows, by name, for a duplicate (#1339):
    the user file's top level, its projects.<slug> section over that, then the
    project file's own top level. The card shows this merge, so a copy must
    find its source here even when it writes into the other file."""
    found = {}
    data = parse(global_path, current.get("global", b""))
    found.update(profiles_of(data))
    if project:
        found.update(profiles_of(under(data, ["projects", project.slug])))
        found.update(profiles_of(parse(project.path, current.get("project", b""))))
    return found


def apply_change(data, change, deleted, merged=None):
    op = change.get("op") if isinstance(change, dict) else None
    if op in ("set", "clear"):
        parts = split_key(change.get("key"))
        value = change.get("value")
        if op == "clear" or value is None or value == "":
            clear_key(data, parts)
        else:
            set_key(data, parts, value)
            check_secrets(data, parts)
            check_endpoint_userinfo(data, parts)
        return
    if op == "rename":
        rename_key(data, split_key(change.get("key")), split_key(change.get("to")))
        return
    if op not in ("new_profile", "duplicate_profile", "delete_profile"):
        refuse(400, "bad-request", "unknown change")
    name = profile_name(change)
    prefix = change.get("prefix") or ""
    if not isinstance(prefix, str):
        bad("a profile prefix must be a dot path", "agents.profiles")
    lead = split_key(prefix) if prefix else []
    parts = lead + ["agents", "profiles", name]
    key = ".".join(parts)
    if op == "delete_profile":
        if name not in profiles_of(under(data, lead)):
            bad("this file has no profile of that name", key)
        clear_key(data, parts)
        deleted.append(name)
        return
    if name in profiles_of(under(data, lead)):
        bad("a profile of that name already exists", key)
    body = {}
    if op == "duplicate_profile":
        source = profiles_of(under(data, lead)).get(profile_name(change, "from"))
        if not isinstance(source, dict) and lead:
            # A section profile may be copied from the file's own top-level one
            # (#1339): the section holds the project's overrides, and the card
            # shows the merged profile.
            source = profiles_of(data).get(profile_name(change, "from"))
        if not isinstance(source, dict) and merged:
            source = merged.get(profile_name(change, "from"))
        if not isinstance(source, dict):
            bad("this file has no profile to copy", key)
        body = copy.deepcopy(source)
    set_key(data, parts, body)


def draft_of(path, current, changes, deleted, merged=None):
    """(mapping, payload) of one file under its draft's changes. payload is what
    a save writes: `current` itself when they change nothing, the typed text when
    the last change is a "replace", else the mapping encoded. A draft that starts
    with a "replace" never reads the old content, so the raw editor can repair a
    file that does not parse. `deleted` collects the profiles the changes drop."""
    raw = [isinstance(c, dict) and c.get("op") == "replace" for c in changes]
    data = {} if raw[:1] == [True] else parse(path, current)
    before = json.dumps(data)
    gone = []
    for change, replace in zip(changes, raw):
        if replace:
            data = parse_text(path, change.get("text"))
        else:
            apply_change(data, change, gone, merged)
    deleted += [n for n in gone if n not in profiles_of(data)]
    if raw[-1:] == [True]:
        payload = typed(changes[-1]["text"])
    elif any(raw) or json.dumps(data) != before:
        payload = encode(data)
    else:
        payload = current
    return data, payload


# ── the loader's checks ──────────────────────────────────────────────────────
def named_key(message):
    """The config key a loader line is about, or None."""
    if "reason=profile-" in message:
        return "agents.profile"
    found = re.search(r"ignoring profile name '([^']*)'", message)
    if found:
        return "agents.profiles." + found.group(1)
    found = (re.search(r"\bkey '([^']*)'", message) or re.search(r": (agents(?:\.[\w-]+)*) must be", message)
             or re.match(r"pipeline-config: (\w+(?:\.[\w-]+)+)(?: must be|=)", message))
    return re.sub(r"\[\d+\].*", "", found.group(1)) if found else None


def check(global_path, global_bytes, project_path, project_bytes):
    """Run the loader over temp copies of the two files: its warnings, or
    Refused with every other complaint it has."""
    with tempfile.TemporaryDirectory(prefix="talos-settings.") as tmp:
        home, work = os.path.join(tmp, "home"), os.path.join(tmp, "work")
        os.mkdir(home)
        os.mkdir(work)
        temp_global = os.path.join(home, "talos.pipeline.json")
        # The pointer keeps a legacy extension, so the loader refuses it as it would.
        extension = os.path.splitext(project_path or "")[1]
        temp_project = os.path.join(work, "project" + (extension if extension in (".yml", ".yaml") else ".json"))
        if global_bytes is not None:
            # With the real file's mode, so the loader's trust check judges it.
            mode = stat.S_IMODE(os.stat(global_path).st_mode) if os.path.isfile(global_path) else 0o600
            write_file(temp_global, global_bytes, mode)
        write_file(temp_project, b"{}\n" if project_bytes is None else project_bytes, 0o600)
        try:
            done = subprocess.run(["bash", os.path.join(HERE, "pipeline-config.sh"), "--dump", "--strict"], cwd=work,
                                  env=dict(os.environ, TALOS_HOME=home, PIPELINE_CONFIG=temp_project),
                                  stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                  stderr=subprocess.PIPE, timeout=LOADER_TIMEOUT_S)
        except (OSError, subprocess.TimeoutExpired) as error:
            bad("the loader could not check the files (%s)" % type(error).__name__)
        text = done.stderr.decode("utf-8", "replace")
    text = text.replace(temp_global, global_path).replace(temp_project, project_path or "(no project file)")
    warnings, errors = [], []
    # Many of the loader's rejections carry no [warn] tag (an integer out of
    # range, an unknown effort, ...): every line it prints refuses, bar an
    # unknown key and reason=partial-read, which is about the load and not the
    # files (a crashed loader still refuses, by its exit status).
    for line in dict.fromkeys(text.splitlines()):
        entry = {"key": named_key(line), "message": line}
        if line.startswith(WARN + "unknown config key "):
            warnings.append(entry)
        elif line.startswith("pipeline-config:") and not line.startswith(WARN + "reason=partial-read "):
            errors.append(entry)
    if done.returncode and not errors:  # it crashed or was killed: nothing was checked
        errors.append({"key": None, "message": "pipeline-config.sh --dump exited %d" % done.returncode})
    if errors:
        refused = Refused(422, "invalid", errors, warnings)
        refused.checked = not done.returncode  # else it stopped early or crashed
        raise refused
    return warnings


# ── live runs ────────────────────────────────────────────────────────────────
def load_map():
    """talos-map.py, for its registry reader and its lane liveness rule."""
    spec = importlib.util.spec_from_file_location("talos_map", os.path.join(HERE, "talos-map.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# "No file", "no directory" and "root gone" mean no run. Anything that is there
# and cannot be read holds the save: a run may be behind it.
def run_unknown(what, error=None):
    why = " (%s)" % type(error).__name__ if error else ""
    refuse(409, "run-unknown", "cannot tell whether a run is going: %s%s, fix it and save again" % (what, why))


def read_object(path, valid):
    """The JSON object in path, None when there is no file; run-unknown when it
    cannot be read or `valid` rejects it."""
    try:
        with open(path, "rb") as handle:
            data = json.loads(handle.read().decode("utf-8"))
    except FileNotFoundError:
        return None
    except (OSError, ValueError, RecursionError) as error:
        run_unknown("%s is unreadable" % path, error)
    if not isinstance(data, dict) or not valid(data):
        run_unknown("%s is not a record Talos writes" % path)
    return data


def in_repository(root):
    """Whether root or a directory above it holds a .git entry."""
    path = os.path.realpath(root)
    while True:
        try:
            os.lstat(os.path.join(path, ".git"))
            return True
        except FileNotFoundError:
            pass
        if path == os.path.dirname(path):
            return False
        path = os.path.dirname(path)


def lanes_of(slug, root):
    """The lanes directory of the repository at root, or None when root is gone
    or is in no repository."""
    try:
        if not stat.S_ISDIR(os.stat(root).st_mode) or not in_repository(root):
            return None
    except (FileNotFoundError, NotADirectoryError):
        return None
    except OSError as error:
        run_unknown("%s: %s cannot be read" % (slug, root), error)
    try:
        done = subprocess.run(["git", "-C", root, "rev-parse", "--git-common-dir"], stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    except OSError as error:
        run_unknown("%s: git did not run in %s" % (slug, root), error)
    common = done.stdout.decode("utf-8", "surrogateescape").rstrip("\n")
    if done.returncode or not common:
        run_unknown("%s: git cannot read the repository at %s" % (slug, root))
    return os.path.join(root, common, "talos", "lanes")


def live_run(talos_map, slug, root):
    """The issue number of a live lane of the repository at root, or None."""
    lanes_dir = lanes_of(slug, root)
    if lanes_dir is None:
        return None
    try:
        names = os.listdir(lanes_dir)
    except FileNotFoundError:
        return None
    except OSError as error:
        run_unknown("%s: %s cannot be listed" % (slug, lanes_dir), error)
    for name in names:  # read_lanes skips what it cannot read: look first
        if name.endswith(".json"):
            read_object(os.path.join(lanes_dir, name), lambda rec: (
                talos_map.num(rec.get("issue")) is not None and isinstance(rec.get("worktree"), str)
                and talos_map.parse_ts(rec.get("ts")) is not None))
    lanes = talos_map.read_lanes(lanes_dir, datetime.datetime.now(datetime.timezone.utc))[0]
    return lanes[0]["issue"] if lanes else None


def registered(global_path):
    """(slug, root) of every repository the map's index records a root for."""
    index = os.path.join(os.path.dirname(global_path), "maps", "index.json")
    registry = read_object(index, lambda reg: all(
        isinstance(entry, dict) and ("root" not in entry or (isinstance(entry["root"], str) and entry["root"]))
        for entry in reg.values())) or {}
    return [(slug, entry["root"]) for slug, entry in sorted(registry.items()) if "root" in entry]


def live_targets(global_path, project, everywhere=True):
    """[(slug, issue)] of the live lanes among the repositories a write
    touches: the project's own, and -- writing the user file, or for every
    repository when `everywhere` -- every registered one. Refuses (run-unknown)
    when one of them cannot be read."""
    repos = [(project.slug, project.root)] if project else []
    talos_map = load_map()
    if everywhere:
        repos += registered(global_path)
    found = []
    for slug, root in repos:
        if slug in talos_ui_probe.silent():
            run_unknown("%s: its files did not answer" % slug)
        issue = live_run(talos_map, slug, root)
        if issue is not None:
            found.append((slug, issue))
    return found


def check_no_run(targets, global_path, project):
    """A save under a running stage would trip the config guard (#754)."""
    for slug, issue in live_targets(global_path, project, "global" in targets):
        refuse(409, "run-going", "run going: %s issue #%s" % (slug, issue))


def switch_profile(global_path, project, name):
    """POST /profile (#1339): write projects.<slug>.agents.profile in the user
    file through the same checked path as a save -- no live run, the loader
    over both files, one atomic write keeping the mode. Nothing else changes."""
    if not isinstance(name, str) or not re.match(r"[A-Za-z0-9][A-Za-z0-9_-]{0,31}\Z", name):
        bad("a profile name is 1-32 of A-Z a-z 0-9 _ -, starting with a letter or digit", "agents.profile")
    check_no_run(["global"], global_path, project)
    current = read_bytes(global_path)
    data = parse(global_path, current)
    set_key(data, ["projects", project.slug, "agents", "profile"], name)
    payload = encode(data)
    check(global_path, payload, project.path or "", read_bytes(project.path or ""))
    if read_bytes(global_path) != current:  # the loader's run took a moment
        refuse(409, "changed-on-disk", "%s: changed on disk, reload" % global_path)
    write_all([("global", global_path, payload)], {"global": 0o600})


# ── writing ──────────────────────────────────────────────────────────────────
def write_file(path, payload, mode):
    with open(path, "wb") as handle:
        os.fchmod(handle.fileno(), mode)
        handle.write(payload)


def write_all(changed, default_modes):
    """Each file through a temp file beside it and os.replace. Every temp file
    is written before the first replace; a symlinked config keeps its link."""
    staged = []
    try:
        for name, path, payload in changed:
            real = os.path.realpath(path)
            os.makedirs(os.path.dirname(real), exist_ok=True)
            mode = stat.S_IMODE(os.stat(real).st_mode) if os.path.exists(real) else default_modes[name]
            handle, temp = tempfile.mkstemp(prefix=".talos-settings.", suffix=".tmp", dir=os.path.dirname(real))
            os.close(handle)
            staged.append((temp, real))
            write_file(temp, payload, mode)
        for temp, real in staged:
            os.replace(temp, real)
    except OSError as error:
        bad("could not write: %s" % error.strerror)
    finally:
        for temp, _ in staged:
            if os.path.exists(temp):
                os.unlink(temp)


# ── the request ──────────────────────────────────────────────────────────────
def no_constant(name):
    raise ValueError(name)  # NaN and Infinity are not JSON


def read_request(raw, paths):
    """{file: (shown path, base sha256, changes)} of a request body."""
    try:
        files = json.loads(raw.decode("utf-8"), parse_constant=no_constant)["files"]
        wanted = {f["file"]: (f["path"], f["sha256"], f["changes"]) for f in files}
        if len(wanted) != len(files) or not all(
                name in paths and isinstance(path, str) and isinstance(sha, str) and isinstance(changes, list)
                for name, (path, sha, changes) in wanted.items()):
            raise ValueError
    except (ValueError, KeyError, TypeError, RecursionError):
        refuse(400, "bad-request", "not a save request")
    return wanted


def paths_of(global_path, project):
    paths = {"global": global_path}
    if project:
        paths["project"] = project.path
    return paths


def same_files(wanted, paths):
    """A map render or a "Link to" may have repointed the project since the page:
    an equal sha256 (or two absent files) would not tell."""
    for name, (shown, _, _) in wanted.items():
        if shown != paths[name]:
            refuse(409, "other-file", "%s: not the file this page showed, reload" % paths[name])


def requests_of(raw):
    """The save requests of a /save body: its "saves", else the body itself."""
    try:
        saves = json.loads(raw.decode("utf-8")).get("saves")
    except (ValueError, AttributeError, RecursionError):
        return [raw]  # read_request refuses it
    if saves is None:
        return [raw]
    if not isinstance(saves, list) or not saves:
        refuse(400, "bad-request", "not a save request")
    return [json.dumps(one).encode("utf-8") for one in saves]


def checked_changes(raw, global_path, project):
    """Every check of one save request, writing nothing: its warnings, and per
    file it changes (name, path, new bytes, bytes on disk, number of changes).
    `project` has slug, path and root, or is None."""
    paths = paths_of(global_path, project)
    wanted = {name: value for name, value in read_request(raw, paths).items() if value[2]}
    current = {name: read_bytes(path) for name, path in paths.items()}
    same_files(wanted, paths)
    for name, (_, base, _) in wanted.items():
        if digest(current[name]) != base:
            refuse(409, "changed-on-disk", "%s: changed on disk, reload" % paths[name])
    if wanted:
        check_no_run(wanted, global_path, project)

    parsed, after, deleted, changed = {}, dict(current), [], []
    merged = {}
    if any(isinstance(c, dict) and c.get("op") == "duplicate_profile"
           for _, _, changes in wanted.values() for c in changes):
        merged = merged_profiles(global_path, project, current)
    # Both files, changed or not: the loader reads an unparseable project file
    # as absent without a word, and would then check without it.
    for name, path in paths.items() if wanted else ():
        changes = wanted[name][2] if name in wanted else []
        parsed[name], after[name] = draft_of(path, current[name], changes, deleted, merged)
        if after[name] != current[name]:
            changed.append((name, path, after[name], current[name], len(wanted[name][2])))

    if deleted:
        active = {(os.environ.get("TALOS_PROFILE") or "").strip()}
        for name in paths:
            agents = parsed[name].get("agents")
            if isinstance(agents, dict) and isinstance(agents.get("profile"), str):
                active.add(agents["profile"].strip())
        for name in deleted:
            if name in active:
                refuse(409, "active-profile", "cannot delete the active profile %s" % name,
                       "agents.profiles." + name)

    warnings = check(global_path, after["global"], paths.get("project"), after.get("project")) if changed else []
    return warnings, changed


def save(requests, global_path):
    """The response body of a successful save of [(request body, project)];
    Refused otherwise. Nothing is written unless every request passes, so a key
    moved out of the global file cannot be lost to a project that is refused."""
    files, warnings = {}, []
    for raw, project in requests:
        found, changed = checked_changes(raw, global_path, project)
        warnings += [w for w in found if w not in warnings]
        for entry in changed:  # the global file comes with every request: once
            if files.setdefault(os.path.realpath(entry[1]), entry)[2] != entry[2]:
                bad("%s: the draft changes it in two ways, Discard and redo" % entry[1])
    for _, path, _, current, _ in files.values():  # again: the loader's runs took a moment
        if read_bytes(path) != current:
            refuse(409, "changed-on-disk", "%s: changed on disk, reload" % path)
    write_all([entry[:3] for entry in files.values()], {"global": 0o600, "project": 0o644})
    return {"ok": True, "warnings": warnings,
            "saved": [{"file": path, "keys": keys, "sha256": digest(payload)}
                      for _, path, payload, _, keys in files.values()]}
