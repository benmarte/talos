#!/usr/bin/env python3
"""Check that the config defaults table is well formed.

  python3 -I tests/check-defaults-table.py [internal/config/defaults.tsv]

Exits 0 when every row has six fields, a unique key and a valid type, derived,
env-override, scope and default column; otherwise prints one line per problem,
naming the row's key, and exits 1. It never counts rows, so adding a key needs
no edit to any test (tests/test-config-defaults-table.sh calls it).
"""
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DEFAULT_FILE = os.path.join(ROOT, "internal", "config", "defaults.tsv")
# "map" is a structural row: its value is a mapping of ordinary config keys, so
# it has no default and no env override (#1209, the projects.* layer row).
TYPES = ("str", "path", "int", "float", "bool", "enum", "list", "map", "secret")


def problems(src):
    # One row per line, every line ended by a newline; no blank lines.
    if not src.endswith("\n") or src == "\n":
        return ["no defaults table found"]
    bad = []
    seen = set()
    for line in src[:-1].split("\n"):
        r = line.split("\t")
        key = r[0]
        if len(r) != 6:
            bad.append("%s: %d fields, want 6" % (key, len(r)))
            continue
        _, typ, default, derived, env, scope = r
        if scope not in ("any", "repo", "user"):
            bad.append("%s: scope column %r" % (key, scope))
        if key in seen:
            bad.append("%s: duplicate key" % key)
        seen.add(key)
        if typ not in TYPES:
            bad.append("%s: type %r" % (key, typ))
        if derived not in ("derived", "-"):
            bad.append("%s: derived column %r" % (key, derived))
        if env != "-" and not re.fullmatch(r"[A-Z][A-Z0-9_]*", env):
            bad.append("%s: env-override %r" % (key, env))
        if derived == "derived" and default != "":
            bad.append("%s: a derived key keeps an empty default" % key)
        if typ == "secret" and default != "":
            bad.append("%s: a secret key has no default (it holds an env:NAME reference)" % key)
        if typ == "bool" and default not in ("", "true", "false"):
            bad.append("%s: bool default %r" % (key, default))
        if typ == "int" and not re.fullmatch(r"[0-9]*", default):
            bad.append("%s: int default %r" % (key, default))
        if typ == "float" and not re.fullmatch(r"([0-9]+(\.[0-9]+)?)?", default):
            bad.append("%s: float default %r" % (key, default))
        if re.search(r"[^\x20-\x7e]", default):
            bad.append("%s: default has a control or non-ASCII character" % key)
    return bad


def main(argv):
    path = argv[1] if len(argv) > 1 else DEFAULT_FILE
    bad = problems(open(path).read())
    if bad:
        print("\n".join(bad))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
