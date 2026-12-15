#!/usr/bin/env python3
"""pipeline_footprint.py -- Talos's one test classifier, and the PR diff parser.

Three verbs read the same definitions through this single module (#1311):

* `pipeline-criteria.sh test-footprint` runs this file on the PR diff and takes
  the four fields its output documents (it was an inline here-string before
  #1311; the classifier moved here verbatim so the audit cannot disagree with
  the reviewer about what a test file is).
* `pipeline_test_audit.py` imports `is_test_path` and `_FUNCS` and walks the
  whole checkout with them.
* `pipeline-criteria.sh test-budget` (#1374) runs `pipeline_test_budget.py`,
  which imports `parse` and judges the same PR diff against `tests.budget`.

A file is a test file on its path alone (a `tests/` or `test/` directory
component, or a `test_`/`test-`/`.test.`/`.spec.`/`_test.`/`.bats` basename); a
top-level test function is a column-0 `def test_`/`async def test_`/
`func Test`/`function test` def.

Usage: python3 -I pipeline_footprint.py < unified.diff
"""
import re
import sys

_TEST_DIR = re.compile(r"(^|/)tests?/")
_FUNCS = (re.compile(r"^(?:async\s+)?def\s+(test_\w+)"),
          re.compile(r"^func\s+(Test\w*)"),
          re.compile(r"^function\s+(test\w*)"))


def is_test_path(p):
    if _TEST_DIR.search(p):
        return True
    base = p.rsplit("/", 1)[-1]
    return (base.startswith(("test_", "test-")) or ".test." in base
            or ".spec." in base or "_test." in base or base.endswith(".bats"))


_DATA_DIRS = frozenset(("fixtures", "fixture", "testdata", "golden",
                        "snapshots", "__snapshots__"))
_DATA_EXTS = (".json", ".jsonl", ".yaml", ".yml", ".txt", ".csv", ".snap",
              ".golden", ".xml", ".md")


def is_data_path(p):
    """A test path's fixture, golden or snapshot data: it counts as neither a
    test line nor a production line (#1432)."""
    return is_test_path(p) and (
        any(d in _DATA_DIRS for d in p.split("/")[:-1]) or p.endswith(_DATA_EXTS))


def parse(stream):
    """Walk a unified diff once. An added line is a diff body `+` line (headers
    are read only before the first hunk, so an added line whose text starts
    `++ ` is still a line); a new file is a section carrying `new file mode`.
    `funcs` holds (path, name) per added top-level test function def and
    `removed_funcs` the names of the removed ones, both from any file."""
    d = {"test_lines": 0, "prod_lines": 0, "test_removed": 0, "new_files": [],
         "new_test_files": [], "funcs": [], "removed_funcs": set()}
    is_test = False
    is_data = False
    is_new = False
    in_hunk = False
    for ln in stream:
        ln = ln.rstrip("\n")
        if ln.startswith("diff --git "):
            is_new = False
            in_hunk = False
            continue
        if ln.startswith("@@"):
            in_hunk = True
            continue
        if not in_hunk:
            if ln.startswith("new file mode"):
                is_new = True
            # `--- ` names a deleted file; `+++ ` overrides it otherwise.
            elif ln.startswith(("--- ", "+++ ")) and ln[4:] != "/dev/null":
                p = ln[4:]
                if p.startswith(("a/", "b/")):
                    p = p[2:]
                is_test = is_test_path(p)
                is_data = is_data_path(p)
                if ln.startswith("+") and is_new:
                    d["new_files"].append(p)
                    if is_test and not is_data:
                        d["new_test_files"].append(p)
            continue
        if not ln.startswith(("+", "-")):
            continue
        if is_data:
            continue
        added = ln.startswith("+")
        if added:
            d["test_lines" if is_test else "prod_lines"] += 1
        elif is_test:
            d["test_removed"] += 1
        for rx in _FUNCS:
            m = rx.match(ln[1:])
            if m:
                if added:
                    d["funcs"].append((p, m.group(1)))
                else:
                    d["removed_funcs"].add(m.group(1))
                break
    return d


def main():
    """Read a unified diff on stdin, print the test-footprint fields."""
    d = parse(sys.stdin)
    sys.stdout.write("test-lines %d\nprod-lines %d\n" % (d["test_lines"], d["prod_lines"]))
    for p in d["new_test_files"]:
        sys.stdout.write("new-test-file %s\n" % p)
    for _, f in d["funcs"]:
        sys.stdout.write("new-test-func %s\n" % f)
    return 0


if __name__ == "__main__":
    sys.exit(main())
