#!/usr/bin/env python3
"""Generate and check talos.pipeline.schema.json from internal/config/defaults.tsv.

  python3 tests/gen-config-schema.py                  print the schema
  python3 tests/gen-config-schema.py --write FILE     write it to FILE
  python3 tests/gen-config-schema.py --check FILE     exit 1 when FILE differs
  python3 tests/gen-config-schema.py --validate FILE  validate a config file

The defaults table is the single source of truth for keys, types, defaults,
environment overrides and scopes, so the schema is generated, never hand-kept.
tests/test-config-schema.sh runs --check, so a table change fails the suite
until the schema is regenerated with --write.

--validate implements the draft-07 subset the schema uses (type, properties,
patternProperties, additionalProperties, items) with the standard library only.
"""
import json
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DEFAULTS = os.path.join(ROOT, "internal", "config", "defaults.tsv")

TYPE_MAP = {
    "str": "string",
    "path": "string",
    "secret": "string",
    "enum": "string",
    "int": "integer",
    "float": "number",
    "bool": "boolean",
    "list": "array",
    "map": "object",
}

SCOPE_TEXT = {
    "repo": "Repo-only: honoured only in the repo's talos.pipeline.json",
    "user": "One choice per machine: honoured only at the top level of the user-level file",
    "any": "May be set in the user-level file or the repo's talos.pipeline.json",
}

PROSE = "^_note($|_)"


def rows():
    src = open(DEFAULTS).read()
    # One row per line, every line ended by a newline; no blank lines.
    if not src.endswith("\n") or src == "\n":
        sys.exit("gen-config-schema: no defaults table in %s" % DEFAULTS)
    out = []
    for line in src[:-1].split("\n"):
        f = line.split("\t")
        if len(f) != 6:
            sys.exit("gen-config-schema: malformed row %r" % line)
        out.append(f)
    return out


def new_node():
    return {"row": None, "children": {}, "wildcard": None}


def build_tree():
    root = new_node()
    for key, typ, default, derived, env, scope in rows():
        node = root
        parts = key.split(".")
        for i, seg in enumerate(parts):
            last = i == len(parts) - 1
            if seg == "*":
                if node["wildcard"] is None:
                    node["wildcard"] = new_node()
                node = node["wildcard"]
            else:
                node = node["children"].setdefault(seg, new_node())
            if last:
                node["row"] = (key, typ, default, derived, env, scope)
    return root


def default_value(row):
    typ, default, derived = row[1], row[2], row[3]
    if derived == "derived" or default == "":
        return None
    if typ in ("str", "path", "secret", "enum"):
        return default.replace("\\n", "\n")
    if typ == "int":
        return int(default)
    if typ == "float":
        return float(default)
    if typ == "bool":
        return default == "true"
    if typ == "list":
        return default.split("\\n")
    return None


def description(row):
    text = SCOPE_TEXT.get(row[5], SCOPE_TEXT["any"]) + "."
    if row[4] != "-":
        text += " Environment override: %s." % row[4]
    if row[3] == "derived":
        text += " Derived at runtime; the table states no default."
    return text


def schema_for(node, path=()):
    row = node["row"]
    children = node["children"]
    wildcard = node["wildcard"]
    objectish = bool(children or wildcard or row is None)

    if row is not None and not objectish:
        schema = {"type": TYPE_MAP[row[1]]}
    elif row is not None and row[1] == "list":
        # `verify` is both a leaf list and a parent object; JSON Schema applies
        # items and properties per instance type.
        schema = {"type": ["array", "object"]}
    else:
        schema = {"type": "object"}

    if children:
        props = {name: schema_for(child, path + (name,)) for name, child in children.items()}
        if path == ("agents",):
            props["profiles"] = {
                "type": "object",
                "description": (
                    "A named profile section: any subset of the agents.* keys plus "
                    "agents.mode. Selected by agents.profile; its roles block merges "
                    "role by role over the base roles."
                ),
                "patternProperties": {PROSE: True},
                "additionalProperties": {"type": "object"},
            }
        schema["properties"] = props

    if objectish:
        patterns = {PROSE: True}
        if wildcard is not None:
            if path == ("projects",):
                # The user-project layer is a slug -> section map, not a
                # pattern-named config key.
                schema["additionalProperties"] = {"type": "object"}
                schema["description"] = (
                    "User-level only: a slug -> section map merged above the repo "
                    "file and below the environment. Repo-only and user-scope keys "
                    "are dropped from a section."
                )
            else:
                patterns["^[^.]+$"] = schema_for(wildcard, path + ("*",))
        schema["patternProperties"] = patterns
        if "additionalProperties" not in schema:
            schema["additionalProperties"] = False

    if row is not None:
        d = default_value(row)
        if d is not None:
            schema["default"] = d
        schema["description"] = description(row)

    return schema


def schema():
    body = schema_for(build_tree())
    return {
        "$schema": "http://json-schema.org/draft-07/schema#",
        "title": "Talos pipeline configuration",
        "type": body["type"],
        "properties": dict(
            [("$schema", {
                "type": "string",
                "description": (
                    "Opt-in: names this schema for editors and validation. "
                    "Not a config key."
                ),
            })]
            + list(body.get("properties", {}).items())
        ),
        "patternProperties": body["patternProperties"],
        "additionalProperties": body["additionalProperties"],
    }


def render():
    return json.dumps(schema(), indent=2) + "\n"


# ── --validate: the draft-07 subset the schema uses ──────────────────────────

def json_type(value):
    if isinstance(value, bool):
        return "boolean"
    if isinstance(value, int):
        return "integer"
    if isinstance(value, float):
        return "number"
    if isinstance(value, str):
        return "string"
    if isinstance(value, list):
        return "array"
    if isinstance(value, dict):
        return "object"
    return "null"


def type_ok(value, want):
    got = json_type(value)
    if want == "number":
        return got in ("integer", "number")
    if want == "integer":
        return got == "integer"
    return got == want


def join(path, key):
    return key if not path else path + "." + key


def validate(value, sch, path, problems):
    if sch is True:
        return
    if sch is False:
        problems.append((path or "$", "not allowed"))
        return
    want = sch.get("type")
    if want is not None:
        wants = want if isinstance(want, list) else [want]
        if not any(type_ok(value, w) for w in wants):
            problems.append((path or "$", "expected %s, got %s" % (
                "|".join(wants), json_type(value))))
            return

    if isinstance(value, dict):
        props = sch.get("properties", {})
        patterns = sch.get("patternProperties", {})
        extra = sch.get("additionalProperties", True)
        for key in value:
            matched = False
            if key in props:
                validate(value[key], props[key], join(path, key), problems)
                matched = True
            for pattern, sub in patterns.items():
                if re.search(pattern, key):
                    validate(value[key], sub, join(path, key), problems)
                    matched = True
            if matched:
                continue
            if extra is False:
                problems.append((join(path, key), "unknown property"))
            elif isinstance(extra, dict):
                validate(value[key], extra, join(path, key), problems)

    if isinstance(value, list) and "items" in sch:
        for i, item in enumerate(value):
            validate(item, sch["items"], "%s[%d]" % (path, i), problems)


def main(argv):
    if len(argv) == 1:
        sys.stdout.write(render())
        return 0
    if len(argv) == 3 and argv[1] in ("--write", "--check"):
        new = render()
        if argv[1] == "--write":
            with open(argv[2], "w") as f:
                f.write(new)
            return 0
        try:
            text = open(argv[2]).read()
        except OSError as e:
            sys.stderr.write("gen-config-schema: %s\n" % e)
            return 2
        return 0 if text == new else 1
    if len(argv) == 3 and argv[1] == "--validate":
        try:
            with open(argv[2]) as f:
                value = json.load(f)
        except OSError as e:
            sys.stderr.write("gen-config-schema: %s\n" % e)
            return 2
        except ValueError as e:
            sys.stderr.write("%s: invalid JSON: %s\n" % (argv[2], e))
            return 1
        problems = []
        validate(value, schema(), "", problems)
        for path, problem in problems:
            sys.stderr.write("%s: %s\n" % (path, problem))
        return 1 if problems else 0
    sys.stderr.write(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
