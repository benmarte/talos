"""Render --show rows with the shared configuration loader and origin rules."""
import os
import re
import sys
exec(sys.argv[4])
_prefix = sys.argv[5]
_origin_only = sys.argv[6] == "1"
_with_profiles = sys.argv[7] == "1"

# The table rows: key, type, default, derived, env, scope.
_rows = [f for f in (ln.split("\t") for ln in sys.argv[3].split("\n"))
         if len(f) == 6 and f[0]]
_project, _user, _merged = load_layers(sys.argv[1], sys.argv[2])
_env_keys = set(k for k, _scope, var in _CFG_TABLE
                if var != "-" and "*" not in k and os.environ.get(var))

# Every leaf the merged config holds. A mapping with no leaf (an `{}` left by
# the repo-only drop, or written empty) has nothing in it, so it is not "set".
_present = {}
def _leaves(obj, path):
    if isinstance(obj, dict):
        for k, v in obj.items():
            _leaves(v, path + (k,))
    elif obj is not None:
        _present[".".join(str(p) for p in path)] = (path, obj)
_leaves(_merged, ())
_parents = set()
for _d in _present:
    _parts = _d.split(".")
    for _i in range(1, len(_parts)):
        _parents.add(".".join(_parts[:_i]))

def _matches(tmpl, parts):
    return len(tmpl) == len(parts) and all(t == "*" or t == p for t, p in zip(tmpl, parts))

# Listing order: the table's, a "*" row expanded to the present keys under it,
# then the unknown keys. A key that is the parent of a present key (the bare
# `verify` row of a verify: mapping) is not listed as a value of its own.
_order = []   # (dotted key, table row or None)
_seen = set()
for _row in _rows:
    _key = _row[0]
    if "*" in _key:
        for _d in sorted(_present):
            if _d not in _seen and _matches(_key.split("."), _d.split(".")):
                _seen.add(_d)
                _order.append((_d, _row))
    elif _key not in _seen and _key not in _parents:
        _seen.add(_key)
        _order.append((_key, _row))
for _d in sorted(_present):
    if _d not in _seen and not _is_note(_d.split(".")[-1]):
        _order.append((_d, None))

def _walk(obj, path):
    for p in path:
        if isinstance(obj, dict) and p in obj:
            obj = obj[p]
        else:
            return None
    return obj

def _layer(dotted, path):
    if dotted in _env_keys:
        return "env"
    # An issues.max_parallel the active profile lowered (#1316) is credited to
    # that profile, in the layer that holds its cap key. The settings page reads
    # these three names and labels them "global / project / user file (profile
    # <name>)"; the key has no env override, so env can never compete with it.
    if dotted == "issues.max_parallel" and _PROFILE.get("max_parallel_capped"):
        _cappath = ("agents", "profiles", _PROFILE["active"], "max_parallel")
        if _walk(_USER_PROJECT, _cappath) is not None:
            return "user-project-profile:%s" % _PROFILE["active"]
        if _walk(_project, _cappath) is not None:
            return "project-profile:%s" % _PROFILE["active"]
        if _walk(_user, _cappath) is not None:
            return "profile:%s" % _PROFILE["active"]
    # A key decided by the active profile (#539) is in the layer that defines
    # the profile (the per-project section over project over user-level), ahead
    # of the base key it replaced.
    if _PROFILE.get("active") and path[:1] == ("agents",) and dotted != "agents.profile":
        _ppath = ("agents", "profiles", _PROFILE["active"]) + tuple(path[1:])
        if _walk(_USER_PROJECT, _ppath) is not None:
            return "user-project"
        if _walk(_project, _ppath) is not None:
            return "repo"
        if _walk(_user, _ppath) is not None:
            return "global"
    # The user file's section for this checkout (#1209) sits above the repo
    # file, so it is asked before it.
    if _walk(_USER_PROJECT, path) is not None:
        return "user-project"
    if _walk(_project, path) is not None:
        return "repo"
    if _walk(_user, path) is not None:
        return "global"
    return "default"

_CTRL = re.compile("[\x00-\x1f\x7f-\x9f\u202a-\u202e\u2066-\u2069]")
_ESC = {"\t": "\\t", "\n": "\\n", "\r": "\\r"}
def _esc(text):
    # Config text is untrusted: a control character cannot forge a row or drive
    # the terminal, and a Unicode bidi override (U+202A-202E, U+2066-2069) cannot
    # reorder what a person reads. (A backslash is left alone, so a list's `\n`
    # joiner and a newline inside an item read the same; the output is for people.)
    return _CTRL.sub(lambda m: _ESC.get(m.group(0), ("\\x%02x" if ord(m.group(0)) < 256 else "\\u%04x") % ord(m.group(0))), text)

def _scalar(v):
    return ("true" if v else "false") if isinstance(v, bool) else str(v)

_REF = re.compile(r"env:[A-Za-z_][A-Za-z0-9_]*\Z")
_SECRETISH = re.compile(r"token|secret|passw|webhook|api_?key|bot_?key|credential|private", re.I)
def _nested_secretish(x):
    if isinstance(x, dict):
        return any(_SECRETISH.search(str(k)) or _nested_secretish(v) for k, v in x.items())
    if isinstance(x, list):
        return any(_nested_secretish(v) for v in x)
    return False

def _shown(typ, dotted, value):
    # The one place a value becomes text. A secret-typed key, an unknown key whose
    # name reads like a secret, and anything starting `env:` never print a value:
    # a well-formed reference prints as itself (the shell adds set|unset),
    # everything else as <masked>. A literal pasted in place of a reference lands
    # here, which is why the check is on the key's type, not on the value's shape.
    items = value if isinstance(value, list) else [value]
    texts = [_scalar(x) for x in items]
    secret = typ == "secret" or (typ is None and _SECRETISH.search(dotted))
    # A mapping inside a list is printed by str(): its own keys decide, so a
    # `token:` item under a harmless-sounding key cannot print in full.
    secret = secret or any(_nested_secretish(x) for x in items)
    if secret or any(t.startswith("env:") for t in texts):
        if isinstance(value, str) and _REF.match(value):
            return value
        return "<masked>"
    return "\\n".join(_esc(t) for t in texts)

out = sys.stdout.buffer
for _dotted, _row in _order:
    if not _dotted.startswith(_prefix):
        continue
    if _dotted in _present:
        _path, _value = _present[_dotted]
        _lay = _layer(_dotted, _path)
        _text = _shown(_row[1] if _row else None, _dotted, _value)
    else:
        _lay = "default"
        _text = _esc(_row[2])
    _line = _esc(_dotted) + "\t" + (_lay if _origin_only else _text + "\t" + _lay) + "\n"
    out.write(_line.encode("utf-8", "replace"))
# --profiles: the loader's own merged profile names, as one sources.* row, so a
# caller that needs both the map and the names makes one call, not two (#1339).
# Only the unfiltered call carries it, and an empty list prints no row.
if _with_profiles and not _prefix and _PROFILE.get("names"):
    _names = _esc(",".join(_PROFILE["names"]))
    _line = "sources.profiles\t" + ("profile" if _origin_only else _names + "\tprofile") + "\n"
    out.write(_line.encode("utf-8", "replace"))
