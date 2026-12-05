"""talos_settings_raw.py -- the raw JSON page of the settings page (#1150) and
its two requests.

Both take the files of a save request (talos_settings_save.py: one draft, as
the form and the editor post it) and write nothing:

    POST /json/check  each file's draft text, the problems #1147's own check
                      finds in the draft, and the checks list
    POST /json/move   {"project", "key", "files"}: the key leaves the global
                      draft and enters that project's

Stdlib only.
"""

import json
import re
import urllib.parse

import talos_settings_projects
import talos_settings_save as saving
from talos_settings_projects import esc
from talos_settings_save import Refused, bad

CHECKS = (("json", "valid JSON"), ("secret", "no secret-shaped values"),
          ("profile", "profile names valid and the active profile present"),
          ("repo-only", "no repo-only key in the global file"), ("unknown", "unknown keys"))


# ── problems ─────────────────────────────────────────────────────────────────
def kind_of(entry):
    """The line of the checks list a problem belongs to, or "other"."""
    message = entry["message"]
    if entry.get("kind"):
        return entry["kind"]
    if message.startswith(saving.WARN + "unknown config key "):
        return "unknown"
    if "ignoring repo-only key " in message:
        return "repo-only"
    if "; move the value to ~/.talos/.env" in message:
        return "secret"
    if "reason=profile-" in message or "profile name " in message or "agents.profile" in message:
        return "profile"
    return "other"


def line_of(text, key):
    """The line of the key's name: for each segment, the first "<segment>":
    after its parent's. None when the text does not spell it that way."""
    found, position = None, 0
    for part in key.split("."):
        name = re.escape(json.dumps(part, ensure_ascii=False))
        found = re.compile(name + r"\s*:").search(text, position)
        if not found:
            return None
        position = found.end()
    return text.count("\n", 0, found.start()) + 1


def locate(data, key):
    """The key as this file writes it, or None. The loader names a key of the
    active profile by the base agents.* key it overlays too."""
    candidates = [key]
    if key.startswith("agents."):
        candidates += ["agents.profiles.%s.%s" % (name, key[len("agents."):])
                       for name in saving.profiles_of(data)]
    return next((k for k in candidates if saving.holds(data, k.split("."))), None)


def suggestion_of(message, named, key):
    """The loader's suggestion as a key this file can be renamed to, or None."""
    found = re.search(r"\(did you mean '([^']*)'\?\)", message)
    if not found:
        return None
    suggestion = found.group(1)
    profile = re.match(r"agents\.profiles\.[^.]+\.", key)
    if profile:
        if key != named and suggestion.startswith("agents."):
            suggestion = profile.group(0) + suggestion[len("agents."):]
        if not suggestion.startswith(profile.group(0)):
            return None  # the rename would move the key out of its profile
    return None if "*" in suggestion else suggestion


def problem(entry, severity, paths, drafts):
    """One complaint as the page lists it. drafts: {file: (mapping, text)}, the
    request's own files first: a message that names no file is looked up there."""
    message, named = entry["message"], entry.get("key")
    kind = kind_of(entry)
    file, key, line = entry.get("file"), named, entry.get("line")
    if named:
        if "user-level config " in message or "global config " in message:
            names = ["global"]
        elif paths.get("project") and "config '%s'" % paths["project"] in message:
            names = ["project"]
        else:
            names = list(drafts)
        for name in names:
            actual = locate(drafts[name][0], named) if name in drafts else None
            if actual:
                file, key, line = name, actual, line_of(drafts[name][1], actual)
                break
    suggestion = suggestion_of(message, named, key) if kind == "unknown" and file in drafts else None
    if suggestion and saving.taken(drafts[file][0], suggestion.split(".")):
        suggestion = None  # the file sets that key already: nothing to rename onto
    return {"severity": severity, "kind": kind, "file": file, "path": paths.get(file),
            "key": key, "line": line, "message": message, "suggestion": suggestion}


def distinct(problems):
    """An unknown key of the active profile is reported twice: list it once."""
    found = {}
    for one in problems:
        ident = (one["file"], one["key"], "unknown") if one["kind"] == "unknown" else one["message"]
        kept = found.setdefault(ident, one)
        kept["suggestion"] = kept["suggestion"] or one["suggestion"]
    return list(found.values())


def checks_of(problems, parsed, checked):
    """The checks list. parsed: every file's draft parsed. checked: the loader
    checked them to its end. A check that did not run is never "ok"."""
    out = []
    for kind, name in CHECKS:
        found = [p["severity"] for p in problems if p["kind"] == kind]
        if "error" in found:
            state = "failed"
        elif found:
            state = "warning"
        else:
            state = "ok" if (parsed if kind == "json" else checked) else "not checked"
        out.append({"name": kind, "label": name, "state": state})
    return out


# ── the draft ────────────────────────────────────────────────────────────────
def leaves(node, prefix=""):
    if isinstance(node, dict) and node:
        out = {}
        for key, value in node.items():
            out.update(leaves(value, prefix + "." + key if prefix else key))
        return out
    return {prefix: json.dumps(node, ensure_ascii=False)} if prefix else {}


def shown(key, text):
    """A leaf's JSON text as the pending list may show it: at or below a
    secret-typed key, only an env:NAME reference."""
    secret = any((key + ".").startswith(row[0] + ".") for row in saving.table_rows() if row[1] == "secret")
    return saving.MASKED if secret and not saving.is_reference(json.loads(text)) else text


def diff(old, new):
    """The keys a draft changes, for the pending list of a raw edit."""
    before, after = leaves(old), leaves(new)
    return [{"key": k, "before": shown(k, before[k]) if k in before else "(unset)",
             "after": shown(k, after[k]) if k in after else "(removed)"}
            for k in dict.fromkeys(list(before) + list(after)) if before.get(k) != after.get(k)]


def text_of(payload):
    return "" if payload is None else payload.decode("utf-8", "replace")


def draft_to_check(path, current, changes):
    """saving.draft_of, but a file on disk that does not parse is refused at the
    parser's line, as typed text is: this is the page that repairs it."""
    try:
        return saving.draft_of(path, current, changes, [])
    except Refused:
        first = changes[0] if changes else None
        if current is not None and not (isinstance(first, dict) and first.get("op") == "replace"):
            saving.parse_text(path, text_of(current))
        raise


def request(scope, global_path, raw):
    """(project, paths, {file: (path, base, changes)}) of a request in the
    save's shape."""
    project = talos_settings_projects.save_target(scope, global_path, raw)
    paths = saving.paths_of(global_path, project)
    wanted = saving.read_request(raw, paths)
    saving.same_files(wanted, paths)
    return project, paths, wanted


def post_check(scope, global_path, raw):
    project, paths, wanted = request(scope, global_path, raw)
    found, files, drafts, payloads = [], [], {}, {}
    for name in list(wanted) + [n for n in paths if n not in wanted]:
        _, base, changes = wanted.get(name, (None, None, []))
        current = saving.read_bytes(paths[name])
        try:
            data, payload = draft_to_check(paths[name], current, changes)
        except Refused as refused:
            found += [(dict(entry, file=name), "error") for entry in refused.body["errors"]]
            last = changes[-1] if changes else None
            text = last.get("text") if isinstance(last, dict) else None
            data, changed = {}, []
        else:
            payloads[name], text = payload, text_of(payload)
            drafts[name] = (data, text)
            changed = diff(saving.read_layer(paths[name])[0], data)
        files.append({"file": name, "path": paths[name], "text": text, "diff": changed,
                      "sha256": saving.digest(current) if base is None else base})
    parsed, checked = len(payloads) == len(paths), False
    if parsed:  # #1147's check, over the drafts
        try:
            warnings = saving.check(global_path, payloads["global"], paths.get("project"), payloads.get("project"))
            errors, checked = [], True
        except Refused as refused:
            warnings, errors, checked = refused.body["warnings"], refused.body["errors"], refused.checked
        found += [(entry, "error") for entry in errors] + [(entry, "warning") for entry in warnings]
    problems = distinct([problem(entry, severity, paths, drafts) for entry, severity in found])
    return {"ok": True, "project": project.slug if project else "", "problems": problems,
            "checks": checks_of(problems, parsed, checked), "files": files}


def value_at(data, parts):
    for part in parts:
        data = data.get(part) if isinstance(data, dict) else None
    return data


def post_move(scope, global_path, raw):
    key = talos_settings_projects.request_field(raw, "key")
    talos_settings_projects.request_field(raw, "project")  # a project must be chosen
    project, paths, wanted = request(scope, global_path, raw)
    parts = saving.split_key(key)
    drafts = {}
    for name in ("global", "project"):
        _, base, changes = wanted.get(name, (None, None, []))
        current = saving.read_bytes(paths[name])
        data = saving.draft_of(paths[name], current, changes, [])[0]
        drafts[name] = (current, saving.digest(current) if base is None else base, changes, data)
    # Each file may spell `verify.commands` either way: look it up as it does.
    spelled = {name: saving.spelled(draft[3], parts) for name, draft in drafts.items()}
    value = value_at(drafts["global"][3], spelled["global"])
    if value is None:
        bad("the global draft does not set it", key)
    if value_at(drafts["project"][3], spelled["project"]) is not None:
        bad("%s already sets %s: remove one of the two" % (project.slug, key), key)
    added = {"global": {"op": "clear", "key": key},
             "project": {"op": "set", "key": ".".join(spelled["project"]), "value": value}}
    files = []
    for name, (current, base, changes, _) in drafts.items():
        changes = changes + [added[name]]
        payload = saving.draft_of(paths[name], current, changes, [])[1]
        files.append({"file": name, "path": paths[name], "sha256": base, "changes": changes,
                      "added": added[name], "text": text_of(payload)})
    return {"ok": True, "project": project.slug, "files": files}


POSTS = {"/json/check": post_check, "/json/move": post_move}


# ── the page ─────────────────────────────────────────────────────────────────
def read_text(path):
    """(text, base sha256, problem) of a file for the editor. base is "" for no
    file yet, None when the file cannot be edited."""
    try:
        payload = saving.read_bytes(path)
        return (payload or b"").decode("utf-8"), saving.digest(payload), None
    except Refused as refused:
        return "", None, refused.body["errors"][0]["message"]
    except UnicodeDecodeError:
        return "", None, "%s: not UTF-8 text" % path


def choices(scope, global_path, current):
    """The options of the file select: the global file, the page's project and
    every project the Projects page can open."""
    entries = talos_settings_projects.registry(global_path)[0]
    found = {}
    for slug in sorted(entries):
        project = talos_settings_projects.resolve(scope, entries, slug)
        if project:
            found[slug] = project
    if current:
        found[current.slug] = current
    out = ['<option value="/json?file=global"%s>Global · %s</option>'
           % ("" if current else " selected", esc(global_path))]
    for slug, project in found.items():
        out.append('<option value="/json?project=%s" data-project="%s"%s>%s · %s</option>' % (
            urllib.parse.quote(slug, safe=""), esc(slug),
            " selected" if current and slug == current.slug else "", esc(slug), esc(project.path)))
    return "".join(out)


def body(scope, global_path, project, text, editable):
    off = "" if editable else " readonly"
    numbers = "".join("%d\n" % n for n in range(1, text.count("\n") + 2))
    # The parser drops the newline after the tag, never one of the text's.
    return ('<main id="raw" data-file="%s"><h1>Raw JSON</h1><p><label>File <select id="raw-file">%s</select>'
            '</label> <button type="button" id="format"%s>Format</button></p>'
            '<div class="editor"><pre id="gutter" aria-hidden="true">%s</pre>'
            '<textarea id="raw-text" spellcheck="false" wrap="off" aria-label="file text"%s>\n%s</textarea></div>'
            '<h2>Problems</h2><ul id="problems"></ul><h2>Checks</h2><ul id="checks"></ul></main>'
            % ("project" if project else "global", choices(scope, global_path, project),
               "" if editable else " disabled", numbers, off, esc(text)))
