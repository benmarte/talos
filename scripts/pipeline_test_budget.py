#!/usr/bin/env python3
"""pipeline_test_budget.py -- a PR diff judged against `tests.budget` (#1374).

The diff parser and the test classifier are pipeline_footprint.py's, the
ticket-name patterns and the fold target pipeline_test_audit.py's: this module
adds no classifier of its own beyond "which new file is a browser spec".

Usage: python3 -I pipeline_test_budget.py < unified.diff
The rules come from the environment, set by `pipeline-criteria.sh test-budget`:
TALOS_BUDGET_RATIO (a number; `0` turns the ratio rule off), _FREE (the number
of added test lines the ratio rule ignores before it judges anything, #1405),
_FILES, _FUNCS, _SPECS (empty or `true`), _JOURNEYS (one path per line). Prints
one `over <rule> ...` line per violation; exit 0 within budget, 1 over.
"""
import os
import re
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import pipeline_footprint  # noqa: E402
import pipeline_test_audit  # noqa: E402

_SCRIPT = re.compile(r"\.[cm]?[jt]sx?$")
_SPEC_NAME = re.compile(r"\.(spec|test|cy|e2e)\.")
_BROWSER_DIRS = frozenset(("e2e", "cypress", "playwright"))


def is_browser_spec(path, journeys):
    """A JS/TS spec that is Cypress or e2e by name, or lives in a browser-test
    directory or beside a declared journey. A unit `.spec.ts` elsewhere is not."""
    base = path.rsplit("/", 1)[-1]
    if not (_SCRIPT.search(base) and _SPEC_NAME.search(base)):
        return False
    if ".cy." in base or ".e2e." in base:
        return True
    if _BROWSER_DIRS.intersection(path.split("/")[:-1]):
        return True
    return any(os.path.dirname(j) and path.startswith(os.path.dirname(j) + "/")
               for j in journeys)


def ticket_files(new_files):
    """(path, fold target) per new ticket-named test file, as test-audit sees it."""
    named = [p for p in new_files
             if not pipeline_test_audit.in_excluded_dir(p)
             and pipeline_test_audit.is_ticket_named(p)]
    if not named:
        return []
    root = pipeline_test_audit.repo_root()
    candidates = pipeline_test_audit.audit(root)[4] if root else {}
    return [(p, pipeline_test_audit.target_of(p, candidates)) for p in named]


def judge(d, env):
    out = []
    ratio = env.get("TALOS_BUDGET_RATIO", "")
    if ratio:
        limit = float(ratio)
        free = float(env.get("TALOS_BUDGET_FREE", "") or 0)
        # A ratio of 0 turns the rule off (#1405). A PR that adds no production
        # line is never judged by it: adding missing tests is work of its own
        # (AC63). The first `free` added test lines are ignored, so a normal
        # change is not judged until it is big enough to ask about (AC61).
        if limit > 0 and d["prod_lines"] and d["test_lines"] > free and d["test_lines"] > limit * d["prod_lines"]:
            out.append("over ratio test-lines=%d prod-lines=%d max=%s"
                       % (d["test_lines"], d["prod_lines"], ratio))
    if env.get("TALOS_BUDGET_FILES") == "true":
        out += ["over ticket-file %s target=%s" % f for f in ticket_files(d["new_test_files"])]
    if env.get("TALOS_BUDGET_FUNCS") == "true":
        out += ["over ticket-func %s file=%s" % (name, path)
                for path, name in d["funcs"]
                if pipeline_footprint.is_test_path(path)
                and pipeline_test_audit._FLAG.search(name)
                # a moved or re-signed def is not a new function
                and name not in d["removed_funcs"]]
    journeys = [j for j in env.get("TALOS_BUDGET_JOURNEYS", "").split("\n") if j]
    if env.get("TALOS_BUDGET_SPECS") == "true" and journeys:
        out += ["over browser-spec %s" % p for p in d["new_files"]
                if p not in journeys and is_browser_spec(p, journeys)]
    return out


def main():
    out = judge(pipeline_footprint.parse(sys.stdin), os.environ)
    sys.stdout.write("".join(line + "\n" for line in out))
    return 1 if out else 0


if __name__ == "__main__":
    sys.exit(main())
