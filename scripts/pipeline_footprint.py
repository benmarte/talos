#!/usr/bin/env python3
"""pipeline_footprint.py -- Talos's one test classifier, and the PR diff parser.

Two verbs read the same definitions through this single module (#1311):

* `pipeline-criteria.sh test-footprint` runs this file on the PR diff and takes
  the four fields its output documents (it was an inline here-string before
  #1311; the classifier moved here verbatim so the audit cannot disagree with
  the reviewer about what a test file is).
* `pipeline_test_audit.py` imports `is_test_path` and `_FUNCS` and walks the
  whole checkout with them.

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


def main():
    """Read a unified diff on stdin, print the test-footprint fields.

    An added line is a diff body `+` line (headers are read only before the
    first hunk, so an added line whose text starts `++ ` is still a line); a
    new file is a section carrying `new file mode`.
    """
    test_lines = 0
    prod_lines = 0
    new_files = []
    funcs = []
    is_test = False
    is_new = False
    in_hunk = False
    for ln in sys.stdin:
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
            elif ln.startswith("+++ ") and ln[4:] != "/dev/null":
                p = ln[4:]
                if p.startswith("b/"):
                    p = p[2:]
                is_test = is_test_path(p)
                if is_new and is_test:
                    new_files.append(p)
            continue
        if ln.startswith("+"):
            body = ln[1:]
            if is_test:
                test_lines += 1
            else:
                prod_lines += 1
            for rx in _FUNCS:
                m = rx.match(body)
                if m:
                    funcs.append(m.group(1))
                    break
    sys.stdout.write("test-lines %d\nprod-lines %d\n" % (test_lines, prod_lines))
    for p in new_files:
        sys.stdout.write("new-test-file %s\n" % p)
    for f in funcs:
        sys.stdout.write("new-test-func %s\n" % f)
    return 0


if __name__ == "__main__":
    sys.exit(main())
