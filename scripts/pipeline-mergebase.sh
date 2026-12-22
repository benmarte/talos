#!/usr/bin/env bash
# pipeline-mergebase.sh -- mechanical union merge for a CONFLICTING PR whose
# only conflicting paths are "safe to blindly union" (default: CHANGELOG.md).
#
# Lean mandate (#256): a PR conflicting only because two PRs each added a
# bullet under CHANGELOG.md's `## [Unreleased]` is a git operation, not a
# reasoning task -- it does not need a developer subagent dispatch. This
# script is the mechanical fallback the Step 3c mergeability gate reaches
# for BEFORE dispatching a developer merge-base task: `conflict-files`
# (pipeline-vcs.sh) lists what conflicts; if every path matches
# merge.union_paths, this script resolves and pushes; anything else exits 3
# and the caller falls back to the developer task as before.
#
# Besides merge.union_paths, two shared append-points are resolved by built-in
# resolvers (#853): tests/timings.txt (one line per test basename) and the
# generated config table of docs/reference.md (regenerated with the base
# branch's tests/gen-config-table.py). See docs/reference.md, Mechanically
# resolved conflicts.
#
# Generated files (#1083): with merge.generated_paths and merge.generate_command both
# set, a conflict in a generated file is resolved by keeping the base branch's side,
# merging the rest and running the command once on the merged tree; what it wrote goes
# into the merge commit. A failing command, a conflict marker or a change outside
# merge.generated_paths is exit 3, nothing pushed.
#
# Usage: pipeline-mergebase.sh <PR> [--union-paths <glob,glob,...>]
#        pipeline-mergebase.sh --union-list   (the validated union paths, as JSON)
#        pipeline-mergebase.sh --generated-list   (the validated generated paths, as
#                                                  JSON; [] unless both keys are set)
#        pipeline-mergebase.sh --regenerate <dir> <PR>   (the merge queue's candidate
#                              worktree: run the command, commit its output; 0 ok,
#                              3 failed or broke the rules, 1 not configured)
#
# Exit codes:
#   0  resolved and pushed -- caller should re-check pr-mergeable.
#   1  setup/config/git error (bad PR, fetch/push failure, invalid config,
#      or a union resolution that unexpectedly still has conflict markers).
#      Nothing pushed.
#   3  at least one conflicting path does NOT match merge.union_paths --
#      not mechanically resolvable. Nothing pushed. Caller dispatches the
#      developer merge-base task.
#
# Isolation: the merge attempt runs in a throwaway DETACHED worktree created
# under ${TMPDIR:-/tmp}, never in the caller's own checkout -- no branch of
# the caller's checkout is touched, and no branch name collides with a
# developer worktree that may still hold the PR branch checked out
# elsewhere (see checkout-pr's identical rationale in pipeline-vcs.sh). The
# resolved commit is pushed straight to the PR's remote branch with
# `git push origin <commit>:refs/heads/<branch>` from the detached worktree --
# no local branch named <branch> is ever created, so this never collides
# with a checked-out developer worktree. Removed on every exit path (trap).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
else
  echo "talos: pipeline-cfg-cache.sh missing; reinstall Talos" >&2
  exit 1
fi

if [ -f "$SCRIPT_DIR/pipeline-lock.sh" ]; then
  . "$SCRIPT_DIR/pipeline-lock.sh"
else
  echo "talos: pipeline-lock.sh missing; reinstall Talos" >&2
  exit 1
fi

# ── Args ─────────────────────────────────────────────────────────────────────
PR_N="${1:-}"
shift || true
# --union-list (#1042): print the validated merge.union_paths as one JSON array and
# leave; no PR is read and nothing is touched. The merge queue applies exactly these
# paths with a union merge inside its candidate.
UNION_LIST_ONLY=0
if [ "$PR_N" = "--union-list" ] && [ $# -eq 0 ]; then
  UNION_LIST_ONLY=1
  PR_N=0
fi
# --generated-list and --regenerate <dir> <pr> (#1083): the merge queue's two reads of
# merge.generated_paths / merge.generate_command. Neither reads a PR.
GEN_LIST_ONLY=0
REGEN_DIR=""
REGEN_PR=""
if [ "$PR_N" = "--generated-list" ] && [ $# -eq 0 ]; then
  GEN_LIST_ONLY=1
  PR_N=0
elif [ "$PR_N" = "--regenerate" ] && [ $# -eq 2 ]; then
  REGEN_DIR="$1"
  REGEN_PR="$2"
  shift 2
  PR_N=0
fi
UNION_PATHS_OVERRIDE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --union-paths)
      if [ $# -lt 2 ]; then
        echo "pipeline-mergebase: --union-paths needs a list" >&2
        exit 1
      fi
      UNION_PATHS_OVERRIDE="$2"
      shift 2
      ;;
    *)
      echo "pipeline-mergebase: unknown argument '$1'" >&2
      exit 1
      ;;
  esac
done

if [ -z "$PR_N" ]; then
  echo "usage: pipeline-mergebase.sh <PR> [--union-paths <glob,glob,...>]" >&2
  exit 1
fi
case "$REGEN_PR" in
  *[!0-9]*)
    echo "pipeline-mergebase: --regenerate needs a PR number, got '$REGEN_PR'" >&2
    exit 1
    ;;
esac
case "$PR_N" in
  ''|*[!0-9]*)
    echo "pipeline-mergebase: PR number must be an integer, got '$PR_N'" >&2
    exit 1
    ;;
esac

# ── Resolve union paths (#256) ───────────────────────────────────────────────
# Same shape as merge.approval_waiver_paths: JSON array from config, comma-
# separated CLI override takes precedence, default ["CHANGELOG.md"]. Every
# entry is validated against two disjoint deny sets BEFORE it is used -- a
# union merge blindly concatenates both sides of a conflict, which is a safe
# operation for an additive changelog but would silently corrupt a source
# file or push forbidden-shaped content unreviewed:
#   1. A hard-coded non-unionable set (scripts/**, tests/**, pipeline config
#      filenames) -- structural, can never be widened by ANY config. Exit 1
#      (setup/config error) when violated.
#   2. merge.forbidden_files (+ its _allow/_replace modifiers), fetched via
#      pipeline-vcs.sh's forbidden-files-patterns verb (#262 security-review
#      follow-up) rather than hand-duplicating the built-in default list --
#      the same deny list check-pr-files enforces before a merge to base.
#      This one is operator-configurable in principle, so a violation exits
#      3 (not mechanically resolvable this time), same code as any other
#      conflicting path merge.union_paths doesn't cover -- not exit 1, since
#      nothing about the SCRIPT's own config is structurally broken.
_MB_FORBIDDEN_PATTERNS="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" forbidden-files-patterns 2>/dev/null)"
if [ -z "$_MB_FORBIDDEN_PATTERNS" ]; then
  echo "pipeline-mergebase: could not resolve the effective merge.forbidden_files patterns" >&2
  exit 1
fi

# ── Generated files (#1083) ──────────────────────────────────────────────────
# merge.generated_paths (globs) and merge.generate_command (repo config only) together
# let a conflict that is only in generated files be resolved mechanically: the base's
# side of those files is kept, everything else merged, then the command is run and
# what it wrote committed. _MB_GEN_JSON is the validated glob list as a JSON array, `[]`
# unless both keys are set. An entry that is not a plain path glob, or that would cover
# forbidden-files-shaped content, is dropped with one stderr line.
_MB_GEN_CMD="$(cfg merge.generate_command 2>/dev/null)"
_MB_GEN_JSON="$(FORBIDDEN_PATTERNS="$_MB_FORBIDDEN_PATTERNS" python3 -I -c '
import fnmatch, json, os, re, sys

raw, cmd = sys.argv[1].strip(), sys.argv[2].strip()
entries = []
if raw:
    try:
        parsed = json.loads(raw)
        if not isinstance(parsed, list):
            raise ValueError("not a list")
        entries = [str(e).strip() for e in parsed if str(e).strip()]
    except ValueError:
        sep = "," if "," in raw else "\n"
        entries = [e.strip() for e in raw.split(sep) if e.strip()]
canaries = []
for pat in [p.strip() for p in os.environ.get("FORBIDDEN_PATTERNS", "").splitlines() if p.strip()]:
    lit = pat
    if any(c in pat for c in "*?[]"):
        lit = re.sub(r"\[[^\]]*\]", "x", pat).replace("*", "x").replace("?", "x")
    if lit:
        canaries += [lit, "sub/dir/" + lit, "config/" + lit]
ok = []
for e in entries:
    if not re.fullmatch(r"[A-Za-z0-9._*?@+][A-Za-z0-9._*?/@+-]*", e):
        print("pipeline-mergebase: merge.generated_paths entry %r is not a plain path glob -- ignored" % e, file=sys.stderr)
        continue
    hit = next((c for c in canaries
                if fnmatch.fnmatchcase(c.rsplit("/", 1)[-1].lower(), e.lower())
                or fnmatch.fnmatchcase(c.lower(), e.lower())), None)
    if hit:
        print("pipeline-mergebase: merge.generated_paths entry %r would cover forbidden-files-shaped content (%r) -- ignored" % (e, hit), file=sys.stderr)
        continue
    ok.append(e)
print(json.dumps(ok if cmd else []))
' "$(cfg merge.generated_paths 2>/dev/null)" "$_MB_GEN_CMD")"
[ -n "$_MB_GEN_JSON" ] || _MB_GEN_JSON="[]"

# Resolve one detached merge, or just regenerate the queue's candidate. Keep
# pathnames as data (including tabs and newlines), never as shell records.
_mb_resolve_tree() {
  local dir="$1" mode="$2" ms=0
  if [ "$_MB_GEN_JSON" != "[]" ]; then
    ms="$(cfg verify.timeout_ms 2>/dev/null)"
    case "$ms" in ''|*[!0-9]*) ms=600000 ;; esac
  fi
  python3 -I - "$dir" "$mode" "${_MB_BASE:-}" "${BASE_BRANCH:-}" "${TALOS_SYNC_TREE:-}" \
    "${_MB_UNION_PATHS:-[]}" "$_MB_GEN_JSON" "$_MB_GEN_CMD" "$ms" "$_MB_FORBIDDEN_PATTERNS" <<'TALOS_PYt5Rn2Hc8Wq'
import fnmatch
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile

directory, mode, base, branch, sync_tree, union_json, gen_json, cmd, ms, deny = sys.argv[1:]
directory = os.path.abspath(directory)
union = json.loads(union_json)
generated = json.loads(gen_json)
forbidden = [p.strip().lower() for p in deny.splitlines() if p.strip()]
docs = Path("docs/reference.md")
generator = Path("tests/gen-config-table.py")


def stop(message, code=1):
    print("pipeline-mergebase: " + message, file=sys.stderr)
    sys.exit(code)


def git(*args, **kwargs):
    return subprocess.check_output(["git", *args], **kwargs)


def matches(path, patterns):
    name = path.rsplit("/", 1)[-1]
    return any(fnmatch.fnmatchcase(name, p) or fnmatch.fnmatchcase(path, p) for p in patterns)


# Generated output rejects marker lines. Union and config-table merges
# additionally reject bare prefixes and remaining separators.
generated_marker = re.compile(r"(<<<<<<<|>>>>>>>)( |$)")
merge_marker = re.compile(r"<<<<<<<|=======|>>>>>>>")


def has_marker(path, pattern):
    with open(path, errors="replace") as f:
        return any(pattern.match(line) for line in f)


def regenerate():
    # The repo-configured command runs once, after staging the resolved paths.
    if not generated or not cmd:
        stop("merge.generated_paths and merge.generate_command are not both set")
    timeout = int(ms) // 1000
    p = subprocess.Popen(["bash", "-c", cmd], stdin=subprocess.DEVNULL,
                         stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True,
                         env=dict(os.environ, TALOS_WORKTREE_PATH=directory), text=True, errors="replace")
    try:
        out, _ = p.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        os.killpg(p.pid, signal.SIGKILL)
        p.communicate()
        stop(f"merge.generate_command timed out after {timeout} s", 3)
    if p.returncode:
        for line in out.strip().splitlines()[-10:]:
            print(line, file=sys.stderr)
        stop(f"merge.generate_command failed (exit {p.returncode}), not mechanically resolvable", 3)

    bad = []
    for raw in git("ls-files", "--modified", "--others", "--exclude-standard", "-z").split(b"\0"):
        if not raw:
            continue
        path = os.fsdecode(raw)
        if not matches(path, generated):
            bad.append(f"{path} is outside merge.generated_paths")
            continue
        try:
            if has_marker(path, generated_marker):
                bad.append(f"{path} holds a conflict marker")
        except FileNotFoundError:
            pass  # A generated file may be deleted.
    for message in bad:
        print("pipeline-mergebase: merge.generate_command: " + message, file=sys.stderr)
    if bad:
        sys.exit(3)
    git("add", "-A")


def generator_ok(require_marker=False):
    # Compare to the pinned base, never a remote-tracking ref another fetch
    # could have moved since the merge.
    if not all(p.is_file() for p in (generator, docs, Path("scripts/pipeline-defaults.sh"))):
        return False
    if require_marker:
        with docs.open("rb") as f:
            if not any(b"config-table:start" in line for line in f):
                return False
    result = subprocess.run(["git", "show", f"{base}:{generator}"], stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL)
    return result.returncode == 0 and result.stdout == generator.read_bytes()


def gen_table(option):
    return subprocess.call([sys.executable, "-I", str(generator), option, str(docs)],
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def resolve_timings(path, files):
    def load(file):
        comments, data = [], {}
        for line in file.read_text().split("\n"):
            if not line.strip():
                continue
            if line.startswith("#"):
                comments.append(line)
                continue
            m = re.fullmatch(r"(\d+) (\S+)", line)
            if not m:
                stop(f"{path} has a line that is not '<seconds> <test file>', not mechanically resolvable", 3)
            data[m.group(2)] = m.group(1)
        return comments, data

    (bc, b), (oc, o), (tc, t) = map(load, files)
    comments = tc if oc == bc else oc if tc == bc else oc + [c for c in tc if c not in oc]
    # A deletion wins. For competing updates keep the base branch's timing.
    with open(path, "w") as out:
        for comment in comments:
            print(comment, file=out)
        for n in sorted(o.keys() | t.keys()):
            if n in b and (n not in o or n not in t):
                continue
            value = o[n] if n in o and (n not in t or t[n] == b.get(n)) else t[n]
            print(value, n, file=out)


def resolve_table(files):
    if not generator_ok():
        stop(f"{docs}: the table generator differs from origin/{branch}'s, or the generator or scripts/pipeline-defaults.sh is missing: not regenerating", 3)
    # The surrounding prose must merge cleanly with the table stripped out.
    start = re.compile(r"<!-- config-table:start[^\n]*-->")
    end = "<!-- config-table:end -->"
    placeholder = "@@CONFIG_TABLE@@"
    conflict = f"{docs} conflicts outside the generated config table, not mechanically resolvable"
    ancestor, ours, theirs = files
    for file in files:
        text = file.read_text()
        markers = list(start.finditer(text))
        if len(markers) != 1 or text.count(end) != 1 or placeholder in text:
            stop(conflict, 3)
        i, j = markers[0].start(), text.index(end) + len(end)
        if j < markers[0].end():
            stop(conflict, 3)
        if file == ours:
            block = text[i:j]
        file.write_text(text[:i] + placeholder + text[j:])
    result = subprocess.run(["git", "merge-file", "-p", ours, ancestor, theirs], capture_output=True, text=True)
    if result.returncode:
        stop(conflict, 3)
    docs.write_text(result.stdout.replace(placeholder, block))
    if gen_table("--write"):
        stop(f"could not regenerate the config table of {docs}", 3)
    if has_marker(docs, merge_marker):
        stop(f"{docs} still has conflict markers after regeneration -- aborting")


def conflicts():
    # One unmerged-index snapshot identifies every side, including an
    # intentionally missing stage. A failed object read is NOT a deletion.
    stages = {}
    for record in git("ls-files", "--unmerged", "-z").split(b"\0"):
        if not record:
            continue
        meta, raw = record.split(b"\t", 1)
        perm, oid, stage = meta.split()
        path = os.fsdecode(raw)
        if not perm.startswith(b"100"):
            stop(f"{path} is not a regular file, not mechanically resolvable", 3)
        stages.setdefault(path, {})[int(stage)] = oid
    if not stages:
        stop("merge failed without unmerged index entries")

    rejected = []
    plan = {}
    for path, sides in stages.items():
        if matches(path.lower(), forbidden):
            rejected.append(path)
        elif matches(path, union):
            plan[path] = "union"
        elif 2 not in sides or 3 not in sides:
            stop(f"{path} deleted on one side, not mechanically resolvable", 3)
        elif matches(path, generated):
            plan[path] = "generated"
        elif path == "tests/timings.txt":
            plan[path] = "timings"
        elif path == str(docs):
            plan[path] = "table"
        else:
            rejected.append(path)
    if rejected:
        stop("conflicting path(s) not covered by merge.union_paths (or blocked by merge.forbidden_files), "
             "not mechanically resolvable:\n" + "\n".join(rejected), 3)
    return stages, plan


def read_blob(batch, oid, file):
    with open(file, "wb") as out:
        if oid is None:
            return  # add/add has no ancestor; union also accepts a missing side.
        batch.stdin.write(oid + b"\n")
        batch.stdin.flush()
        header = batch.stdout.readline().split()
        if len(header) != 3 or header[:2] != [oid, b"blob"]:
            stop(f"could not read merge stage {oid.decode()}")
        remaining = int(header[2])
        while remaining:
            chunk = batch.stdout.read(min(remaining, 65536))
            if not chunk:
                stop("truncated merge stage")
            out.write(chunk)
            remaining -= len(chunk)
        if batch.stdout.read(1) != b"\n":
            stop("invalid merge stage terminator")


def resolve_conflicts(notes):
    stages, plan = conflicts()
    # Reuse the same three scratch files and one Git process for all paths.
    with tempfile.TemporaryDirectory() as tmp, subprocess.Popen(
            ["git", "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as batch:
        files = [Path(tmp) / name for name in ("base", "ours", "theirs")]
        ancestor, ours, theirs = files
        # Standalone keeps the PR first. Queue cuts applied the PR to the
        # candidate, so they keep the new base first.
        first, second = (theirs, ours) if sync_tree else (ours, theirs)
        for path, kind in plan.items():
            sides = stages[path]
            if kind == "generated":
                read_blob(batch, sides[3], path)
                continue
            for i, file in enumerate(files, 1):
                read_blob(batch, sides.get(i), file)
            if kind == "timings":
                resolve_timings(path, files)
                notes.append(f"{path} by basename")
            elif kind == "table":
                resolve_table(files)
                notes.append(f"{path} config table regenerated")
            else:
                with open(path, "wb") as out:
                    rc = subprocess.call(["git", "merge-file", "--union", "-p", first, ancestor, second],
                                         stdout=out, stderr=subprocess.DEVNULL)
                if rc:
                    stop(f"git merge-file --union failed for {path}")
                if has_marker(path, merge_marker):
                    stop(f"{path} still has conflict markers after union resolution -- aborting")
    if batch.returncode:
        stop("failed to read merge stages")
    git("--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul",
        input=b"".join(os.fsencode(p) + b"\0" for p in plan))
    if "generated" in plan.values():
        regenerate()
        notes.append("generated files regenerated")
    if subprocess.call(["git", "diff", "--quiet", "--diff-filter=U"]):
        stop("unresolved conflicts remain after union resolution -- aborting")
    return "table" in plan.values() and "generated" not in plan.values()


def resolve_merge():
    notes = [", ".join(union)]
    current = mode == "1" and resolve_conflicts(notes)
    # A clean merge may still leave a stale config table. A table just
    # regenerated above needs no second lookup unless a generator ran since.
    if not current and generator_ok(require_marker=True) and not subprocess.call(
            ["git", "rev-parse", "-q", "--verify", "MERGE_HEAD"], stdout=subprocess.DEVNULL):
        if gen_table("--check") == 1 and gen_table("--write") == 0:
            git("add", "--", str(docs))
            notes.append(f"{docs} config table regenerated")
    print("; ".join(notes))


try:
    os.chdir(directory)
    if mode == "regenerate":
        regenerate()
    else:
        resolve_merge()
except (OSError, subprocess.CalledProcessError) as exc:
    stop(str(exc))
TALOS_PYt5Rn2Hc8Wq
}

if [ "$GEN_LIST_ONLY" = 1 ]; then
  printf '%s\n' "$_MB_GEN_JSON"
  exit 0
fi
if [ -n "$REGEN_DIR" ]; then
  # The merge queue's regeneration of a PR applied to its candidate (#1083): the
  # command, its checks, then what it wrote committed as the PR's part of the candidate.
  _mb_resolve_tree "$REGEN_DIR" regenerate || exit $?
  git -C "$REGEN_DIR" diff --cached --quiet && exit 0
  git -C "$REGEN_DIR" -c user.name=talos-queue -c user.email=talos@local -c commit.gpgsign=false \
    commit -q -m "queue: #$REGEN_PR regenerated" >/dev/null 2>&1 || exit 1
  exit 0
fi

_MB_UNION_PATHS_RAW="${UNION_PATHS_OVERRIDE:-$(cfg merge.union_paths 2>/dev/null)}"
_MB_UNION_PATHS="$(FORBIDDEN_PATTERNS="$_MB_FORBIDDEN_PATTERNS" python3 -I -c "
import fnmatch, json, os, sys

HARDCODED_NONUNIONABLE_PREFIXES = ('scripts/', 'tests/')
HARDCODED_NONUNIONABLE_EXACT = (
    'talos.pipeline.yml', 'talos.pipeline.yaml', 'talos.pipeline.json',
)
VALIDATION_CANARIES = [
    'scripts/core.sh', 'scripts/pipeline-vcs.sh', 'sub/dir/scripts/x.sh',
    'tests/test-vcs.sh', 'tests/run-tests.sh', 'sub/dir/tests/y.sh',
    'talos.pipeline.yml', 'talos.pipeline.yaml', 'talos.pipeline.json',
]

def is_hardcoded_nonunionable(path):
    for prefix in HARDCODED_NONUNIONABLE_PREFIXES:
        if path == prefix.rstrip('/') or path.startswith(prefix):
            return True
    return path in HARDCODED_NONUNIONABLE_EXACT

def pat_to_literal(pat):
    # Same canary technique check-pr-files's forbidden_files_allow validator
    # uses: turn a glob pattern into the plain literal filename it was
    # written to match, so it can be re-checked with fnmatch as a concrete
    # path -- bracket expressions then remaining glob chars become 'x'.
    import re
    s = re.sub(r'\\[[^\\]]*\\]', 'x', pat)
    return s.replace('*', 'x').replace('?', 'x')

forbidden_patterns = [p.strip() for p in os.environ.get('FORBIDDEN_PATTERNS', '').splitlines() if p.strip()]
forbidden_canaries = []  # three forms per pattern, same shape as check-pr-files
for pat in forbidden_patterns:
    lit = pat if not any(c in pat for c in '*?[]') else pat_to_literal(pat)
    if not lit:
        continue
    forbidden_canaries.append(lit)
    forbidden_canaries.append('sub/dir/' + lit)
    forbidden_canaries.append('config/' + lit)

def matches_forbidden(entry):
    # No exact-literal-override exception here (unlike forbidden_files_allow)
    # -- widening union_paths onto forbidden-shaped content is never a
    # legitimate operator override; it is always rejected.
    for canary in forbidden_canaries:
        base = canary.rsplit('/', 1)[-1]
        # Case-insensitive, like check-pr-files (#436).
        if fnmatch.fnmatchcase(base.lower(), entry.lower()) or fnmatch.fnmatchcase(canary.lower(), entry.lower()):
            return canary
    return None

raw = sys.argv[1].strip()
if raw:
    try:
        parsed = json.loads(raw)
        if not isinstance(parsed, list):
            raise ValueError('not a list')
        entries = [str(e).strip() for e in parsed if str(e).strip()]
    except Exception:
        # comma-separated CLI override, or a newline-delimited list
        sep = ',' if ',' in raw else '\n'
        entries = [e.strip() for e in raw.split(sep) if e.strip()]
else:
    entries = ['CHANGELOG.md']

hardcoded_errors = []
forbidden_errors = []
for entry in entries:
    if is_hardcoded_nonunionable(entry):
        hardcoded_errors.append(f\"merge.union_paths entry '{entry}' is a hard-coded non-unionable path\")
        continue
    canary_hit = None
    for canary in VALIDATION_CANARIES:
        base = canary.rsplit('/', 1)[-1]
        if fnmatch.fnmatch(base, entry) or fnmatch.fnmatch(canary, entry):
            canary_hit = canary
            break
    if canary_hit:
        hardcoded_errors.append(f\"merge.union_paths entry '{entry}' would union '{canary_hit}' -- rejected (catch-all or covers non-unionable paths)\")
        continue
    forbidden_hit = matches_forbidden(entry)
    if forbidden_hit:
        forbidden_errors.append(f\"merge.union_paths entry '{entry}' would union forbidden-files-shaped content ('{forbidden_hit}' matches merge.forbidden_files) -- rejected\")

if hardcoded_errors or forbidden_errors:
    for e in hardcoded_errors + forbidden_errors:
        print('pipeline-mergebase: ERROR: ' + e, file=sys.stderr)
    sys.exit(1 if hardcoded_errors else 3)

print(json.dumps(entries))
" "$_MB_UNION_PATHS_RAW")" || exit $?
if [ "$UNION_LIST_ONLY" = 1 ]; then
  printf '%s\n' "$_MB_UNION_PATHS"
  exit 0
fi

# ── Resolve base branch (same fallback chain as assert-sync) ────────────────
BASE_BRANCH="$(_talos_resolved_base)"

# ── Resolve the PR's head branch name ───────────────────────────────────────
# view-pr is provider-agnostic across github/github-api and returns
# headRefName in both shapes.
_MB_VIEW_JSON="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" view-pr "$PR_N" 2>/dev/null)"
if [ -z "$_MB_VIEW_JSON" ]; then
  echo "pipeline-mergebase: could not fetch PR #$PR_N" >&2
  exit 1
fi
HEAD_REF="$(printf '%s' "$_MB_VIEW_JSON" | python3 -I -c "
import json, sys
try:
    print(json.load(sys.stdin).get('headRefName', ''))
except Exception:
    print('')
" 2>/dev/null)"
if [ -z "$HEAD_REF" ]; then
  echo "pipeline-mergebase: could not resolve head branch for PR #$PR_N" >&2
  exit 1
fi

# ── Fetch both refs into THIS repo's remote-tracking refs ───────────────────
# A fetch never touches the working tree or HEAD -- safe from any checkout.
if ! git fetch -q origin "$HEAD_REF" "$BASE_BRANCH" 2>/dev/null; then
  echo "pipeline-mergebase: git fetch origin $HEAD_REF $BASE_BRANCH failed" >&2
  exit 1
fi
if ! _MB_REVS="$(git rev-parse --git-common-dir "refs/remotes/origin/$HEAD_REF" "refs/remotes/origin/$BASE_BRANCH" 2>/dev/null)"; then
  echo "pipeline-mergebase: origin/$HEAD_REF or origin/$BASE_BRANCH does not resolve after fetch" >&2
  exit 1
fi
_MB_BASE="${_MB_REVS##*$'\n'}"
_MB_REVS="${_MB_REVS%$'\n'*}"
_MB_HEAD="${_MB_REVS##*$'\n'}"
_MB_LOCK_RESOURCE="${_MB_REVS%$'\n'*}/talos-worktree"

# Queue sync must start at the tested revision, not a push that arrived
# between the provider read and fetch. Keep both object IDs fixed throughout.
if [ "${TALOS_SYNC_HEAD-$_MB_HEAD}" != "$_MB_HEAD" ] || [ "${TALOS_SYNC_BASE-$_MB_BASE}" != "$_MB_BASE" ]; then
  echo "pipeline-mergebase: queue head or base moved before sync" >&2
  exit 1
fi

# ── Disposable worktree (#256): created OUTSIDE any repo checkout, removed
# on every exit path via trap -- this is a standalone process (not a
# sourced function inside another script), so an EXIT trap is the right
# cleanup primitive here (contrast pipeline-vcs.sh's
# _vcs_shared_conflict_files, which falls through to a single explicit
# cleanup call instead, since it runs inside the caller's own process).
# Both `git worktree add` and the cleanup `git worktree remove` are
# serialized with `with_lock` on the same resource key pipeline-worktree.sh's
# create/remove/sweep use (#180/#262 review follow-up) -- they mutate the
# same shared git-common-dir metadata a concurrent stage may be touching.
_MB_TMPDIR=""
_mb_cleanup() {
  [ -n "$_MB_TMPDIR" ] || return 0
  with_lock "$_MB_LOCK_RESOURCE" 10 -- git worktree remove --force "$_MB_TMPDIR" >/dev/null 2>&1
  rm -rf "$_MB_TMPDIR" 2>/dev/null
}
_talos_on_exit _mb_cleanup
trap 'exit 1' INT TERM

_MB_TMPDIR="$(mktemp -d "${TMPDIR:-/tmp}/talos-mergebase.XXXXXX" 2>/dev/null)"
if [ -z "$_MB_TMPDIR" ]; then
  echo "pipeline-mergebase: mktemp failed" >&2
  exit 1
fi

if ! with_lock "$_MB_LOCK_RESOURCE" 10 -- \
    git worktree add -q --detach "$_MB_TMPDIR" "$_MB_HEAD" >/dev/null 2>&1; then
  echo "pipeline-mergebase: could not create temp worktree for origin/$HEAD_REF" >&2
  exit 1
fi

git -C "$_MB_TMPDIR" -c user.email=talos@local -c user.name=talos-mergebase \
  merge --no-commit --no-ff "$_MB_BASE" >/dev/null 2>&1
_MB_MERGE_RC=$?

if [ "$_MB_MERGE_RC" -gt 1 ]; then
  echo "pipeline-mergebase: merge attempt exited $_MB_MERGE_RC (unrelated histories or other error)" >&2
  exit 1
fi

_MB_MSG_PATHS="$(_mb_resolve_tree "$_MB_TMPDIR" "$_MB_MERGE_RC")" || exit $?
if ! git -C "$_MB_TMPDIR" -c user.email=talos@local -c user.name=talos-mergebase \
    commit -q -m "chore: merge $BASE_BRANCH into $HEAD_REF (mechanical union: $_MB_MSG_PATHS)"; then
  echo "pipeline-mergebase: commit failed" >&2
  exit 1
fi

# Compare the committed tree, not the index: a generator or commit hook can
# change it. Never push a resolution different from the one CI exercised.
_MB_RESULT="$(git -C "$_MB_TMPDIR" rev-parse HEAD 'HEAD^{tree}')" || exit 1
_MB_PUSHED="${_MB_RESULT%%$'\n'*}"
if ! [[ "$_MB_PUSHED" =~ ^[0-9a-f]{40}$ ]]; then
  echo "pipeline-mergebase: could not resolve the merge commit" >&2
  exit 1
fi
if [ -n "${TALOS_SYNC_TREE:-}" ] && [ "${_MB_RESULT#*$'\n'}" != "$TALOS_SYNC_TREE" ]; then
  echo "pipeline-mergebase: synced tree differs from the tested candidate prefix" >&2
  exit 1
fi
if ! git -C "$_MB_TMPDIR" merge-base --is-ancestor "$_MB_HEAD" "$_MB_PUSHED" ||
   ! git -C "$_MB_TMPDIR" push -q "--force-with-lease=refs/heads/$HEAD_REF:$_MB_HEAD" origin "$_MB_PUSHED:refs/heads/$HEAD_REF"; then
  echo "pipeline-mergebase: push to $HEAD_REF failed" >&2
  exit 1
fi
echo "pipeline-mergebase: merged $BASE_BRANCH into $HEAD_REF (mechanical union: $_MB_MSG_PATHS) and pushed"
# The commit this push produced, for a caller that must act on exactly it (#1314).
printf 'head=%s\n' "$_MB_PUSHED"
exit 0
