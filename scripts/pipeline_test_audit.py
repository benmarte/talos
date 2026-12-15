#!/usr/bin/env python3
"""pipeline_test_audit.py -- the existing test suite's bloat, audited (#1311).

Walks the git top level of the current directory and prints the fields
documented on the `test-audit` entry of `pipeline-criteria.sh --help`: the suite
totals, every ticket-named test file with the behaviour file it should fold
into, and every top-level test def named after a criterion id or an issue
number. Read-only -- it writes nothing, anywhere.

The classifier is the reviewer's: `is_test_path` and the top-level test-function
regexes come from `pipeline_footprint.py`, the one module both verbs read, so
the audit and `test-footprint` cannot disagree about what a test is.

`--groups` prints the same ticket-file data as fold groups, one per line --
`<target>\\t<count>\\t<file>...<file>`, ordered by count descending then target
path ascending -- for the `--file-issues` loop in `cmd_test_audit`, which takes
the first N and files one cleanup issue per group.
"""
import os
import re
import subprocess
import sys

# Never write a __pycache__ next to the installed scripts: this runs against
# other people's checkouts and against the install directory itself.
sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import pipeline_footprint  # noqa: E402  (the shared classifier, #1311)

# A candidate test file lives in none of these: a fixture tree's files are the
# audited project's inputs, not its suite, and neither vendored code nor
# bytecode belongs in anyone's count.
_EXCLUDED_DIRS = frozenset(("fixtures", "fixture", "stubs", "stub", "testdata",
                            "golden", "node_modules", "__pycache__"))
_SPLIT = re.compile(r"[^a-z0-9]+")      # the stem's token separator
_TICKET = re.compile(r"\d{3,}")         # a run of 3+ digits: a ticket reference
# A whole token `AC<n>` or of 3+ digits, between `_`, `-`, `.` or the name's
# ends: `sha256`, `http404`, `x509` are not ticket names (#1432).
_FLAG = re.compile(r"(^|[_.-])(AC\d+|\d{3,})(?=$|[_.-])")
_HEAD_BYTES = 8192                      # the NUL-byte sniff window
# Words that name a kind of test, not a behaviour: they never match two files.
_KIND_WORDS = frozenset(("test", "tests", "spec", "dbtest", "e2e", "live",
                         "integration", "unit", "issue", "ticket", "bug"))
# A ticket number standing alone between separators, with the one before it.
_LONE_TICKET = _FLAG
# The names go/build reads as a constraint at the end of a file name.
_GOOS = frozenset("aix android darwin dragonfly freebsd hurd illumos ios js linux "
                  "nacl netbsd openbsd plan9 solaris wasip1 windows zos".split())
_GOARCH = frozenset("386 amd64 amd64p32 arm arm64 arm64be armbe loong64 mips "
                    "mips64 mips64le mips64p32 mips64p32le mipsle ppc ppc64 "
                    "ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm".split())


def repo_root():
    """The git top level holding the current directory, or None outside a repo."""
    try:
        p = subprocess.run(["git", "rev-parse", "--show-toplevel"],
                           stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    except OSError:
        return None
    if p.returncode != 0:
        return None
    out = os.fsdecode(p.stdout).strip()
    return out or None


def tracked_files(root):
    """Every path in the index, repo-relative. NUL-separated, so no name is
    mis-read: a tracked path may contain a space, a quote or a newline."""
    p = subprocess.run(["git", "-C", root, "ls-files", "-z"],
                       stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    if p.returncode != 0:
        return []
    return [os.fsdecode(b) for b in p.stdout.split(b"\0") if b]


def read_file(root, rel):
    """The file's bytes, or None when it is unreadable (a tracked file deleted
    from the worktree, a broken symlink, a submodule's gitlink)."""
    try:
        with open(os.path.join(root, rel), "rb") as fh:
            return fh.read()
    except OSError:
        return None


def has_nul(data):
    """A NUL in the first 8 KiB makes it a binary file: skipped whole, in every
    count and every scan, so the report stays a text report."""
    return b"\0" in data[:_HEAD_BYTES]


def count_lines(data):
    """Newlines, plus one for a last line with no trailing newline."""
    if not data:
        return 0
    n = data.count(b"\n")
    return n + 1 if not data.endswith(b"\n") else n


def in_excluded_dir(rel):
    return any(part in _EXCLUDED_DIRS for part in rel.split("/")[:-1])


def stem(rel):
    """The behaviour tokens of a test file's name: the basename without its
    extension, lowercased, split on every run of non-alphanumeric characters,
    without the leading `test`/`tests` token and without any all-digit token
    (the issue number is not part of what a test covers)."""
    base = os.path.splitext(rel.rsplit("/", 1)[-1])[0].lower()
    toks = [t for t in _SPLIT.split(base) if t]
    while toks and toks[0] in ("test", "tests"):
        toks.pop(0)
    return [t for t in toks if not t.isdigit()]


def longest_run(a, b):
    """The length of the longest token run that appears contiguously in both."""
    best = 0
    for i in range(len(a)):
        for j in range(len(b)):
            k = 0
            while i + k < len(a) and j + k < len(b) and a[i + k] == b[j + k]:
                k += 1
                best = max(best, k)
    return best


def behaviour_words(tokens):
    """The stem tokens that say what a test covers. A ticket number glued to a
    kind word (`bug1801`) does not turn it into a behaviour."""
    bare = ((t, _TICKET.sub("", t)) for t in tokens)
    return [t for t, b in bare if b and b not in _KIND_WORDS]


def kind_words(tokens):
    """The stem tokens that name a kind of test."""
    return {t for t in (_TICKET.sub("", t) for t in tokens) if t in _KIND_WORDS}


def go_constraint(name):
    """The GOOS/GOARCH a Go file name (without `.go`) builds only for, as
    go/build reads it: the last one or two `_` words, after the first word and
    before a trailing `test`."""
    words = name.split(".")[0].split("_")[1:]
    if words[-1:] == ["test"]:
        words.pop()
    if len(words) > 1 and words[-2] in _GOOS and words[-1] in _GOARCH:
        return words[-2:]
    return [w for w in words[-1:] if w in _GOOS or w in _GOARCH]


def splice_constraint(name, drop=0, add=()):
    """A Go file name with `drop` words removed and `add` put in, at the place
    go/build reads a constraint: the end, before a trailing `test`."""
    head, dot, tail = name.partition(".")
    words = head.split("_")
    end = len(words) - (words[-1] == "test")
    words[end - drop:end] = add
    return "_".join(words) + dot + tail


def split_constraint(base):
    """A Go file name without its build constraint, and the constraint."""
    constraint = go_constraint(base)
    return splice_constraint(base, drop=len(constraint)), constraint


def is_ticket_named(rel):
    """Whether a file's name carries a ticket number. A Go file's GOOS/GOARCH
    constraint (`386`, `s390x`) is not one."""
    base, ext = os.path.splitext(os.path.basename(rel))
    if ext == ".go":
        base = split_constraint(base)[0]
    return bool(_FLAG.search(base))


def drop_ticket(base, word=""):
    """A file name without its ticket number, `word` taking its place."""
    name, lone = _LONE_TICKET.subn(r"\1" + word if word else "", base)
    if not lone:  # glued to a word: drop the digits themselves
        name = _TICKET.sub("_" + word if word else "", base)
    return name.strip("_.-")


def go_sibling(base):
    """A Go file's name without its ticket number, its build constraint kept.
    Where dropping the number would leave a constraint the file did not have,
    `cases` takes its place."""
    rest, constraint = split_constraint(base)
    name = splice_constraint(drop_ticket(rest), add=constraint)
    if go_constraint(name) != constraint:
        name = splice_constraint(drop_ticket(rest, "cases"), add=constraint)
    return name


def proposed_target(rel):
    """The `new:` sibling a ticket-named file with no fold target would become:
    its own name without the ticket number, so the project's test runner still
    collects it. dirname, not rsplit: a repo-root path has no "/", and its own
    name is not a directory."""
    d = os.path.dirname(rel)
    d = d + "/" if d else ""
    base, ext = os.path.splitext(os.path.basename(rel))
    if not behaviour_words(stem(rel)):
        name = "test-uncategorized"
    elif ext == ".go":
        name = go_sibling(base)
    else:
        name = drop_ticket(base)
    return "new:%s%s%s" % (d, name, ext)


def target_of(rel, candidates):
    """The non-ticket candidate in `rel`'s own directory sharing the longest
    contiguous run of behaviour words with it (at least one), else the proposed
    `new:` sibling. Ties go to the file naming the same kinds of test, so a unit
    case does not move behind a tag or into e2e, then to the alphabetically
    first path. Same directory only: a test cannot move into another package's
    file (#1390)."""
    s = stem(rel)
    words, kinds = behaviour_words(s), kind_words(s)
    here = os.path.dirname(rel)
    best_score, best = None, None
    for path in sorted(candidates):
        if os.path.dirname(path) != here:
            continue
        n = longest_run(words, behaviour_words(candidates[path]))
        score = (n, -len(kinds ^ kind_words(candidates[path])))
        if n and (best is None or score > best_score):
            best_score, best = score, path
    return best if best else proposed_target(rel)


def flagged_funcs(data):
    """The column-0 top-level test defs whose own name carries `AC`+a digit or a
    run of 3+ digits: a test named after the criterion or the ticket instead of
    the behaviour it checks."""
    out = []
    for line in data.decode("utf-8", "replace").split("\n"):
        for rx in pipeline_footprint._FUNCS:
            m = rx.match(line)
            if m:
                if _FLAG.search(m.group(1)):
                    out.append(m.group(1))
                break
    return out


def audit(root):
    """Walk the tree once. Returns (test_files, test_lines, prod_lines, ticket,
    candidates, funcs): `ticket` holds the ticket-named candidate paths,
    `candidates` the others as path -> stem (the fold targets), `funcs` the
    flagged defs as (path, name)."""
    test_files, test_lines, prod_lines, ticket, candidates, funcs = \
        [], 0, 0, [], {}, []
    for rel in tracked_files(root):
        data = read_file(root, rel)
        if data is None or has_nul(data):
            continue
        if pipeline_footprint.is_data_path(rel):
            continue
        if pipeline_footprint.is_test_path(rel) and not in_excluded_dir(rel):
            test_files.append(rel)
            test_lines += count_lines(data)
            funcs += [(rel, n) for n in flagged_funcs(data)]
            if is_ticket_named(rel):
                ticket.append(rel)
            else:
                candidates[rel] = stem(rel)
        else:
            prod_lines += count_lines(data)
    return test_files, test_lines, prod_lines, ticket, candidates, funcs


def main(argv):
    groups = False
    if argv[:1] == ["--groups"]:
        groups, argv = True, argv[1:]
    if argv:
        sys.stderr.write("test-audit: unexpected argument: %s\n" % argv[0])
        return 2
    root = repo_root()
    if root is None:
        sys.stderr.write("test-audit: not a git repository\n")
        return 1

    test_files, test_lines, prod_lines, ticket, candidates, funcs = audit(root)
    targets = {rel: target_of(rel, candidates) for rel in ticket}
    if not groups:
        out = ["test-files %d" % len(test_files),
               "test-lines %d" % test_lines,
               "prod-lines %d" % prod_lines,
               "ratio n/a" if prod_lines == 0
               else "ratio %.2f" % (test_lines / prod_lines)]
        out += ["ticket-file %s target=%s" % (rel, targets[rel])
                for rel in sorted(ticket, key=lambda p: (targets[p], p))]
        out += ["ticket-func %s %s" % fn for fn in sorted(funcs)]
        sys.stdout.write("\n".join(out) + "\n")
        return 0

    by_target = {}
    for rel in ticket:
        by_target.setdefault(targets[rel], []).append(rel)
    lines = ["\t".join([t, str(len(by_target[t]))] + sorted(by_target[t]))
             for t in sorted(by_target, key=lambda k: (-len(by_target[k]), k))]
    sys.stdout.write("".join(line + "\n" for line in lines))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
