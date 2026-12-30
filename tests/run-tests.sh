#!/usr/bin/env bash
# run-tests.sh -- run every tests/test-*.sh file and report a summary.
# Usage: bash tests/run-tests.sh [--base-ref <ref>] [-j N] [--quiet] [--timings] [--no-cache] [pattern]
#        bash tests/run-tests.sh --for <path> [<path> ...] [--for <path> ...] [--quiet] ...
#        bash tests/run-tests.sh --changed [<base-ref>] [--quiet] ...
#   (count check) a test file that exists on the base ref but not here fails the run
#               unless tests/retired-tests.txt names it (#550)
#   (stub-mode check) every run, --count-only included, first fails when a file
#               under tests/stubs/ is not committed 100755 (#821); it never chmods
#   --base-ref  override the auto-detected base ref for count comparison
#               (default: auto-detects origin/HEAD, falls back to origin/main)
#   -j N        run up to N test files concurrently (also: TALOS_TEST_JOBS)
#               default: CPU count (nproc, then sysctl -n hw.ncpu, then 4).
#               A work-queue pool: a finished slot takes the next file at once
#               (no waiting for a batch), slowest files first per
#               tests/timings.txt (#556).
#   --shard i/n run only shard i (1-based) of n. The partition covers every
#               tests/test-*.sh exactly once and is deterministic: files are
#               assigned longest-first to the least-loaded shard, weighted by
#               tests/timings.txt (`<secs> <basename>` per line, refreshed by
#               tests/update-timings.sh); a file missing from it gets a fixed
#               default weight. The partition is computed over the whole suite,
#               so a pattern / --for filter composes with it. A shard whose
#               slice is empty prints `no tests in this shard` and exits 0.
#               The base-ref count
#               check is skipped in a shard (run it once with --count-only).
#   --ci-plan N  emit one revision-bound JSON plan for N shards; no tests run.
#   --ci-slice VALUE  with --shard i/n, use that shard's value from the plan
#               instead of rediscovering changes. An absent plan is an error.
#   --count-only  run only the base-ref count check (missing test files vs
#               tests/retired-tests.txt) and exit; an unresolvable base ref is
#               an error here, not a skip (#556).
#   --budget-s N  bound the run: estimate the selection's wall time from
#               tests/timings.txt as max(ceil(sum of weights / jobs), heaviest
#               weight) seconds (after pattern / --for / --shard, before --list
#               prints or any file runs); if it is over N, print
#               `run-tests.sh: estimated <n> s over budget <N> s (<k> test
#               file(s)); not run` to stderr, run nothing and exit 6. N is a
#               positive integer, else exit 2. Opt-in: QA passes it so a
#               targeted run never starts if it cannot finish in its timeout.
#   --list      print the selected test file basenames, one per line (after
#               pattern / --for / --shard), and exit without running them.
#   --quiet     print one line per file (pass/fail/cached) plus full output
#               only for failing files (also: TALOS_TEST_QUIET=1)
#               Either mode ends a failing run with one "FAILED: tests/<name>"
#               line per failing file just before the RESULT line; --quiet
#               adds the first failing assertion under each (#448).
#   --timings   after the per-file report, print "TIMINGS (seconds, slowest
#               first)" with one "<secs>  tests/<name>" line per file (whole
#               seconds of that file's own wall time; a cached file shows
#               "cached"), so a slow suite can be traced to its files (#483;
#               also: TALOS_TEST_TIMINGS=1). Off by default: the output is
#               unchanged without it.
#   --no-cache  ignore and do not write the per-file result cache
#   --repeat N  run the selected files N times, stopping at the first
#               iteration that fails (its full log is printed; also implies
#               --no-cache, since a cache hit on iteration 2+ would silently
#               skip the re-run this flag exists for). N=1 (the default) is
#               a no-op: output is byte-for-byte identical to omitting the
#               flag. Intended for reproducing nondeterministic ("flaky")
#               failures locally, e.g.:
#                 bash tests/run-tests.sh -j 8 --repeat 20 test-foo.sh
#   pattern     optional substring filter, e.g. "notify" runs test-notify*.sh
#   --for <path> [<path> ...]   select tests by convention instead of running
#                       the whole suite; repeatable (--for a --for b), and a
#                       single --for also accepts multiple bare paths
#                       (--for a b c) -- both forms are equivalent. Convention
#                       (nothing else runs unless a rule below adds it):
#                         scripts/*.sh, scripts/*.py -> namesake tests (also
#                                                        without pipeline- or
#                                                        talos-), basename and
#                                                        Python module references,
#                                                        including direct importers
#                         tests/test-*.sh            -> itself, plus
#                                                        tests/test-shard-weights.sh
#                                                        when the file is new
#                                                        (absent at the base ref)
#                         tests/timings.txt          -> tests/test-shard-weights.sh
#                         internal/config/defaults.tsv
#                                                     -> the tests that name it
#                                                        (the config table, which
#                                                        scripts/pipeline-defaults.sh
#                                                        held up to v0.29.0)
#                         agents/*.md, skills/**, templates/**
#                                                     -> tests/test-agent-skill-refs.sh
#                                                        plus any test file
#                                                        whose contents
#                                                        reference the path's
#                                                        directory prefix
#                         *.md (any other Markdown path, docs/** and
#                                                        CHANGELOG.md included)
#                                                     -> the test files whose
#                                                        contents name the path
#                                                        (its repo-relative
#                                                        path, fixed string);
#                                                        none naming it selects
#                                                        nothing, no fallback
#                       Fail-safe (full suite, one-line stderr note):
#                         tests/stubs/*, tests/helpers.sh, tests/run-tests.sh,
#                         talos.pipeline.*, .github/**, hooks/**, install.sh,
#                         any path matching no
#                         rule above, or a script whose
#                         convention + referencing rules match zero files
#                         (e.g. no tests/test-<name>*.sh exists and no test
#                         file names the script). An empty selection is
#                         never allowed to silently "pass"; if the final
#                         selected list is still empty after all rules
#                         (e.g. every mapped file was deleted), the run
#                         exits non-zero with a clear message instead.
#                       Prints the selected file list before running.
#   --changed [<ref>]  derive --for's paths from
#                       `git diff --name-only <ref>...HEAD` plus uncommitted
#                       and untracked changes. <ref> defaults to origin/main;
#                       an unresolvable ref or failed discovery falls back to
#                       the full suite (under --strict, skip --changed instead).
#   --strict           modifies --for/--changed: a path that would otherwise
#                       fall back to the full suite (no convention mapping,
#                       or a script with zero matches) is
#                       instead skipped -- printed to stderr as
#                       `run-tests.sh: --for: no test mapping for '<p>'
#                       (skipped)` -- and the full suite never runs. Paths
#                       that DO map still run as usual. If every path is
#                       skipped (or --for/--changed produced none to begin
#                       with), the resulting selection is empty: print
#                       `run-tests.sh: no targeted tests selected` and exit 3
#                       -- a distinct code, never a silent pass (#220) and
#                       never the full suite. No effect without --for or
#                       --changed.
#
# A test file that cannot run concurrently with the others (shared fixtures,
# fixed ports) can opt out of the parallel pool with a full-line marker
# comment anywhere in the file:
#   # SERIAL
# Marked files run sequentially, after the parallel batch finishes.
#
# Result cache: passing files are cached under .talos/test-cache/<key>, keyed
# on the test file's own content plus a whole-set hash of every git-tracked
# file in the repo (`git ls-files`) EXCEPT a small, proven-unread exclusion
# list -- see the comment on compute_deps_hash() for the list and how it was
# proven safe. This includes tests/run-tests.sh itself and every
# tests/test-*.sh (whole-set hashing, not per-file dependency tracking -- any
# tracked change outside the exclusion list invalidates every cached test).
# Untracked files are not hashed and cannot invalidate the cache; a test that
# asserts against an untracked file is outside this cache's safety net. A
# cache hit prints "CACHED tests/<name>.sh", counts as passed, and is not
# re-executed. Failing files are never cached. --no-cache bypasses reads and
# writes; CI always runs with --no-cache. If neither sha256sum nor shasum is
# available, caching is disabled outright (a warning is printed) rather than
# risk a degraded key.
set -u

# Source guard (#121): sourcing this file would run test suites in the caller's
# shell, changing the caller's CWD to a temp sandbox that gets deleted on exit.
# Always invoke as: bash tests/run-tests.sh [pattern]
if [ "${BASH_SOURCE[0]:-$0}" != "$0" ]; then
  printf 'ERROR: do not source run-tests.sh; use: bash tests/run-tests.sh\n' >&2
  return 1
fi

TALOS_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export TALOS_ROOT
# No test writes bytecode into the checkout: scripts/__pycache__ is shared by
# every test running at once (#1328). `python3 -I` ignores this: it needs -B.
export PYTHONDONTWRITEBYTECODE=1

# Stub-mode check (#821): the stubs run from PATH, so each must be committed
# 100755. A run never chmods a tracked file (that left the checkout modified and
# stranded qa-run); a stub in the wrong mode is reported and fails the run.
# Outside git, or where tests/stubs is not tracked, the check is `[ -x ]`.
check_stub_modes() {
  local bad="" _mode _sha _stage _path _tracked
  _tracked="$(git -C "$TALOS_ROOT" ls-files -s tests/stubs 2>/dev/null)"
  if [ -n "$_tracked" ]; then
    while read -r _mode _sha _stage _path; do
      [ "$_mode" = "100755" ] || bad="${bad}stub not committed executable: ${_path}
"
    done <<EOF
$_tracked
EOF
  else
    for _path in "$TALOS_ROOT"/tests/stubs/*; do
      [ -f "$_path" ] && [ ! -x "$_path" ] && bad="${bad}stub not committed executable: tests/stubs/${_path##*/}
"
    done
  fi
  [ -z "$bad" ] && return 0
  printf '%s' "$bad" >&2
  echo "run-tests.sh: commit each tests/stubs file as 100755 (git update-index --chmod=+x <path>)" >&2
  return 1
}
check_stub_modes || exit 1

# ── Argument parsing ──────────────────────────────────────────────────────────
BASE_REF_OVERRIDE=""
PATTERN=""
JOBS_OVERRIDE=""
QUIET=0
TIMINGS=0
NO_CACHE=0
REPEAT=1
FOR_PATHS=()
TARGETED_ACTIVE=0
CHANGED_MODE=0
CHANGED_BASE_REF=""
STRICT=0
SHARD_I=""
SHARD_N=""
COUNT_ONLY=0
CI_PLAN=""
CI_SLICE=""
LIST_ONLY=0
BUDGET_S=""
while [ $# -gt 0 ]; do
  case "$1" in
    --base-ref)
      BASE_REF_OVERRIDE="$2"
      shift 2
      ;;
    -j)
      JOBS_OVERRIDE="$2"
      shift 2
      ;;
    --quiet)
      QUIET=1
      shift
      ;;
    --timings)
      TIMINGS=1
      shift
      ;;
    --no-cache)
      NO_CACHE=1
      shift
      ;;
    --repeat)
      REPEAT="$2"
      shift 2
      ;;
    --for)
      TARGETED_ACTIVE=1
      # Accepts both the documented repeated form (--for a --for b) and a
      # single --for followed by multiple bare paths (--for a b c) -- several
      # prompt templates elsewhere in this repo (skills/pipeline/SKILL.md's
      # targeted-test instructions) write the latter, so both must work the
      # same: consume every following token up to the next recognized flag.
      shift
      while [ $# -gt 0 ]; do
        case "$1" in
          -*) break ;;
          *) FOR_PATHS+=("$1"); shift ;;
        esac
      done
      ;;
    --strict)
      STRICT=1
      shift
      ;;
    --shard)
      case "${2:-}" in
        [1-9]*/[1-9]*) SHARD_I="${2%%/*}"; SHARD_N="${2##*/}" ;;
        *) echo "run-tests.sh: --shard needs i/n (e.g. 1/4), got '${2:-}'" >&2; exit 2 ;;
      esac
      case "$SHARD_I$SHARD_N" in
        *[!0-9]*) echo "run-tests.sh: --shard needs i/n (e.g. 1/4), got '$2'" >&2; exit 2 ;;
      esac
      if [ "$SHARD_I" -gt "$SHARD_N" ]; then
        echo "run-tests.sh: --shard i must be between 1 and n, got '$2'" >&2; exit 2
      fi
      shift 2
      ;;
    --ci-plan)
      case "${2:-}" in
        ''|*[!0-9]*|0*|????*) echo "run-tests.sh: --ci-plan needs a shard count (1-999)" >&2; exit 2 ;;
      esac
      CI_PLAN="$2"
      NO_CACHE=1
      shift 2
      ;;
    --ci-slice)
      [ -n "${2:-}" ] || { echo "run-tests.sh: missing CI slice" >&2; exit 2; }
      CI_SLICE="$2"
      NO_CACHE=1
      shift 2
      ;;
    --count-only)
      COUNT_ONLY=1
      shift
      ;;
    --budget-s)
      case "${2:-}" in
        ''|*[!0-9]*|0*) echo "run-tests.sh: --budget-s needs a positive integer (seconds), got '${2:-}'" >&2; exit 2 ;;
      esac
      BUDGET_S="$2"
      shift 2
      ;;
    --list)
      LIST_ONLY=1
      shift
      ;;
    --changed)
      TARGETED_ACTIVE=1
      CHANGED_MODE=1
      shift
      # Optional base-ref: consume the next token only if it isn't another
      # flag (a bare "--changed" with nothing after it keeps the default).
      if [ $# -gt 0 ]; then
        case "$1" in
          --*) ;;
          *) CHANGED_BASE_REF="$1"; shift ;;
        esac
      fi
      ;;
    *)
      PATTERN="$1"
      shift
      ;;
  esac
done
if [ -n "$CI_SLICE" ] && { [ -z "$SHARD_N" ] || [ "$TARGETED_ACTIVE" = 1 ] || [ -n "$PATTERN" ] || [ "$COUNT_ONLY" = 1 ]; }; then
  echo "run-tests.sh: --ci-slice requires --shard without other selectors" >&2
  exit 2
fi
if [ -n "$CI_PLAN" ]; then
  if [ -n "$SHARD_N$PATTERN$BUDGET_S" ] || [ "$COUNT_ONLY" = 1 ] || [ "$LIST_ONLY" = 1 ] || [ "$STRICT" = 1 ]; then
    echo "run-tests.sh: --ci-plan accepts --changed or --for, not other filters" >&2
    exit 2
  fi
  # Only plain test basenames may cross the job boundary. Check the entire
  # inventory before grep, sorting or the line-oriented shard partition.
  for t in "$TALOS_ROOT"/tests/test-*.sh; do
    case "${t##*/}" in
      *[!A-Za-z0-9_.-]*) echo "run-tests.sh: unsafe CI test basename" >&2; exit 1 ;;
    esac
    [ -f "$t" ] && [ ! -L "$t" ] || { echo "run-tests.sh: expected a regular CI test file" >&2; exit 1; }
  done
fi
if [ "${TALOS_TEST_QUIET:-0}" = "1" ]; then
  QUIET=1
fi
if [ "${TALOS_TEST_TIMINGS:-0}" = "1" ]; then
  TIMINGS=1
fi

# --repeat validation: fall back to 1 (a no-op) on anything non-numeric,
# same convention as the JOBS fallback below.
case "$REPEAT" in
  ''|*[!0-9]*) REPEAT=1 ;;
esac
[ "$REPEAT" -lt 1 ] && REPEAT=1
# Repeating with a warm cache would report CACHED (not re-run) from the
# second iteration on, defeating the flag's purpose of catching flakes.
[ "$REPEAT" -gt 1 ] && NO_CACHE=1

# ── Resolve worker count ──────────────────────────────────────────────────────
JOBS=""
if [ -n "$JOBS_OVERRIDE" ]; then
  JOBS="$JOBS_OVERRIDE"
elif [ -n "${TALOS_TEST_JOBS:-}" ]; then
  JOBS="$TALOS_TEST_JOBS"
elif command -v nproc >/dev/null 2>&1; then
  JOBS="$(nproc)"
elif command -v sysctl >/dev/null 2>&1; then
  JOBS="$(sysctl -n hw.ncpu 2>/dev/null)"
fi
case "$JOBS" in
  ''|*[!0-9]*) JOBS=4 ;;
esac
[ "$JOBS" -lt 1 ] && JOBS=1

# ── Result cache ───────────────────────────────────────────────────────────────
CACHE_ENABLED=1
[ "$NO_CACHE" -eq 1 ] && CACHE_ENABLED=0
# --list / --count-only run nothing, so they skip the (slow) whole-repo hash.
[ "$LIST_ONLY" -eq 1 ] || [ "$COUNT_ONLY" -eq 1 ] && CACHE_ENABLED=0
CACHE_DIR="$TALOS_ROOT/.talos/test-cache"

# _HASH_TOOL -- the hashing command to pipe stdin through, resolved once.
# Left empty (rather than defaulting to a missing binary) if neither tool
# exists, so callers can detect and disable caching instead of erroring out.
_HASH_TOOL=""
if command -v sha256sum >/dev/null 2>&1; then
  _HASH_TOOL="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  _HASH_TOOL="shasum -a 256"
fi
if [ -z "$_HASH_TOOL" ] && [ "$CACHE_ENABLED" -eq 1 ]; then
  echo "WARNING: neither sha256sum nor shasum found; disabling test result cache" >&2
  CACHE_ENABLED=0
fi

# _sha256 -- hash stdin, print the hex digest only.
_sha256() {
  $_HASH_TOOL | awk '{print $1}'
}

# _sha256_file PATH -- hash a file's content (empty hash if it does not exist
# or is not a regular file, e.g. a symlink to a directory).
_sha256_file() {
  if [ -f "$1" ]; then
    _sha256 < "$1"
  else
    printf '' | _sha256
  fi
}

# compute_deps_hash -- whole-set hash of every git-tracked file in the repo
# (`git ls-files -z`, NUL-delimited so filenames with spaces are safe) EXCEPT
# an explicit exclusion list, plus tests/run-tests.sh and every
# tests/test-*.sh (both already git-tracked, so no special-casing is needed).
# Sorted (LC_ALL=C) so the result is order-independent.
#
# Why "every tracked file minus an exclusion list" instead of an allow-list
# of directories: an allow-list silently rots -- #175's own review round
# found the original allow-list (scripts/*.sh, tests/helpers.sh,
# tests/stubs/*, templates/**) missing tests/run-tests.sh itself, and a
# follow-up security finding found it also missing agents/**, skills/**, and
# .claude-plugin/**, which several tests read directly (test-callsite-guard.sh,
# test-marker-contract.sh, test-global-install.sh, test-plugin-install.sh).
# An exclusion list only needs to be provably *safe to leave out*, not
# provably *complete* -- so it is far cheaper to keep correct.
#
# Exclusion list and how it was proven safe: for each candidate below,
# `grep -l '<pattern>' tests/*.sh` was run across every tests/test-*.sh (the
# full read-closure of the suite) and returned zero matches, i.e. no test
# reads or asserts against that path. Re-run that grep before adding
# anything here.
#   tasks/**             -- internal planning notes; zero references
#   .gitignore           -- tests that mention ".gitignore" (test-assert-sync*)
#                            write and check their OWN fixture .gitignore in
#                            a sandbox; none reads the repo's real .gitignore
compute_deps_hash() {
  [ -z "$_HASH_TOOL" ] && { printf '' | _sha256; return; }
  git -C "$TALOS_ROOT" ls-files -z 2>/dev/null | while IFS= read -r -d '' _dep; do
    case "$_dep" in
      tasks/*|.gitignore) continue ;;
    esac
    printf '%s %s\n' "$_dep" "$(_sha256_file "$TALOS_ROOT/$_dep")"
  done | LC_ALL=C sort | _sha256
}

# (#180) mkdir -p is idempotent and race-safe on its own -- POSIX mkdir(2)
# fails closed with EEXIST if another concurrent invocation (issues.
# max_parallel > 1, or two -j workers of the SAME invocation both starting
# cold) creates CACHE_DIR first; either way the directory ends up existing
# and neither caller needs to know which one actually created it. No lock
# needed here.
if [ "$CACHE_ENABLED" -eq 1 ]; then
  DEPS_HASH="$(compute_deps_hash)"
  mkdir -p "$CACHE_DIR" 2>/dev/null
fi

# cache_key_for TESTFILE -- deterministic key combining the test file's own
# content hash with the shared dependency-set hash.
cache_key_for() {
  printf '%s:%s' "$(_sha256_file "$1")" "$DEPS_HASH" | _sha256
}

# ── Resolve base ref (default-on) ────────────────────────────────────────────
# CI checks the base once, not again while planning and on each worker.
SKIP_COUNT_CHECK=1
EXPECTED_FILES=""
if [ "$COUNT_ONLY" = 1 ] || [ -z "$SHARD_N$CI_PLAN" ]; then
  if [ -n "$BASE_REF_OVERRIDE" ]; then
    RESOLVED_BASE="$BASE_REF_OVERRIDE"
  else
    _raw_base="$(git -C "$TALOS_ROOT" symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|.*/||')"
    RESOLVED_BASE="origin/${_raw_base:-main}"
  fi

  # Base currency is a warning, not a failure.
  _behind_count="$(git -C "$TALOS_ROOT" rev-list --count "HEAD..${RESOLVED_BASE}" 2>/dev/null || true)"
  if [ -n "$_behind_count" ] && [ "$_behind_count" -gt 0 ] 2>/dev/null; then
    echo "WARN: branch is $_behind_count commit(s) behind $RESOLVED_BASE; main may have advanced:" >&2
    git -C "$TALOS_ROOT" log --oneline "HEAD..${RESOLVED_BASE}" 2>/dev/null | sed 's/^/  /' >&2
  fi

  # A missing base skips the count check locally but fails --count-only below.
  if _raw="$(git -C "$TALOS_ROOT" ls-tree --name-only "$RESOLVED_BASE" tests/ 2>/dev/null)"; then
    EXPECTED_FILES="$(printf '%s\n' "$_raw" | grep 'test-.*\.sh$' || true)"
    SKIP_COUNT_CHECK=0
  else
    echo "WARNING: could not resolve $RESOLVED_BASE for expected count; skipping count check" >&2
  fi
fi

# count_check RAN -- the base-ref count check: a test file that exists on the
# base ref but not here fails the run, unless tests/retired-tests.txt names it
# (#550). Prints and exits 1 when files are missing; returns 0 otherwise.
count_check() {
  local ran="$1" _entry _fname MISSING_FILES="" EXPECTED_COUNT=0 retired=""
  if [ -f "$TALOS_ROOT/tests/retired-tests.txt" ]; then
    retired=$'\n'"$(< "$TALOS_ROOT/tests/retired-tests.txt")"$'\n'
  fi
  while IFS= read -r _entry; do
    [ -z "$_entry" ] && continue
    _fname="${_entry##*/}"
    EXPECTED_COUNT=$((EXPECTED_COUNT + 1))
    # tests/retired-tests.txt (#550): a file removed on purpose is named there,
    # one basename per line (# comments and blank lines ignored), so deleting
    # a test is a reviewable change instead of a silent shortfall.
    if [[ "$retired" == *$'\n'"$_fname"$'\n'* ]]; then
      EXPECTED_COUNT=$((EXPECTED_COUNT - 1))
      continue
    fi
    if [ ! -f "$TALOS_ROOT/tests/$_fname" ]; then
      MISSING_FILES="${MISSING_FILES}  $_fname
"
    fi
  done <<EOF
$EXPECTED_FILES
EOF
  if [ -n "$MISSING_FILES" ]; then
    echo "RESULT: test count SHORT -- ran $ran of $EXPECTED_COUNT file(s); missing:" >&2
    printf '%s' "$MISSING_FILES" >&2
    exit 1
  fi
}

# --count-only (#556): the sharded CI runs this once in its own job. An
# unresolvable base ref fails here (the check's whole job), unlike a normal run.
if [ "$COUNT_ONLY" -eq 1 ]; then
  if [ "$SKIP_COUNT_CHECK" -eq 1 ] || [ -z "$EXPECTED_FILES" ]; then
    echo "run-tests.sh: --count-only: no test files found on $RESOLVED_BASE" >&2
    exit 1
  fi
  _on_disk="$(ls "$TALOS_ROOT"/tests/test-*.sh 2>/dev/null | wc -l | tr -d ' ')"
  count_check "$_on_disk"
  echo "RESULT: test count OK -- $_on_disk file(s), none missing vs $RESOLVED_BASE"
  exit 0
fi

# ── Targeted test discovery (--for / --changed, #197) ────────────────────────
# Maps changed paths to the test files that cover them, by convention, so an
# agent iterating on one script does not have to pay for the whole suite on
# every loop. See the usage comment at the top of this file for the rule
# table. Composes with every other flag (--quiet, -j, --no-cache, --repeat)
# unchanged -- this section only decides which files land in ALL_FILES below.
FULL_SUITE=0
SELECTED_SET=()
# The base ref --changed diffs against; _map_changed_path also asks it whether
# a tests/test-*.sh is new (#860), for --for as well.
_changed_ref="${CHANGED_BASE_REF:-origin/main}"

if [ "$CHANGED_MODE" -eq 1 ]; then
  _change_error=""
  if [[ "$_changed_ref" == -* ]] || ! git -C "$TALOS_ROOT" rev-parse --verify -q "${_changed_ref}^{commit}" >/dev/null 2>&1; then
    _change_error="base ref '$_changed_ref' not found"
  elif ! _changed_raw="$(
    set -o pipefail
    {
      # A rename must select coverage for the removed path too.
      git -C "$TALOS_ROOT" diff --no-renames --name-only "${_changed_ref}...HEAD" -- &&
      git -C "$TALOS_ROOT" diff --no-renames --name-only HEAD -- &&
      git -C "$TALOS_ROOT" ls-files --others --exclude-standard
    } | LC_ALL=C sort -u
  )"; then
    _change_error="failed to discover changed paths against '$_changed_ref'"
  fi
  if [ -n "$_change_error" ]; then
    if [ "$STRICT" -eq 1 ]; then
      echo "run-tests.sh: --changed: $_change_error (skipped)" >&2
    else
      echo "run-tests.sh: --changed: $_change_error; falling back to full suite" >&2
      FULL_SUITE=1
    fi
  else
    while IFS= read -r _cp; do
      [ -z "$_cp" ] && continue
      FOR_PATHS+=("$_cp")
    done <<EOF
$_changed_raw
EOF
  fi
fi

# _add_selected NAME -- append a test file basename to SELECTED_SET, deduped.
# ("${arr[@]}" on an empty array errors under `set -u` in bash 3.2/macOS, so
# every array expansion here is guarded by a ${#arr[@]} count check first.)
_add_selected() {
  local f="$1" e
  # Coverage belongs to the current path, even if another path added f first.
  PATH_MATCHED=1
  if [ "${#SELECTED_SET[@]}" -gt 0 ]; then
    for e in "${SELECTED_SET[@]}"; do
      [ "$e" = "$f" ] && return 0
    done
  fi
  SELECTED_SET+=("$f")
}

# _add_referencing NEEDLE -- append every tests/test-*.sh whose contents
# mention NEEDLE as a fixed string (e.g. "agents/" or "pipeline-vcs.sh"),
# found via grep -lF over the whole suite.
_add_referencing() {
  local matches f
  matches="$(grep -lF -- "$1" "$TALOS_ROOT"/tests/test-*.sh)"
  if [ "$?" -gt 1 ]; then
    _fail_open "could not search tests for '$1'"
    return
  fi
  while IFS= read -r f; do
    [ -n "$f" ] && _add_selected "${f##*/}"
  done <<< "$matches"
}

_script_namesakes() {
  local name="${1//_/-}" f
  while :; do
    for f in "$TALOS_ROOT"/tests/test-"$name"*.sh; do
      [ -f "$f" ] && _add_selected "${f##*/}"
    done
    case "$name" in
      pipeline-*|talos-*) name="${name#*-}" ;;
      *) break ;;
    esac
  done
}

# A module can be tested through its consumer without any test naming the
# module. Search for imports as text, never by executing a changed script.
_script_tests() {
  local base="$1" stem="${1%.*}" f consumers needles="$1"
  _script_namesakes "$stem"
  if [[ "$base" == *.py && "$stem" != *-* ]]; then
    needles="$stem"
    local modules=()
    for f in "$TALOS_ROOT"/scripts/*.py; do
      [ -e "$f" ] || continue
      if [ -L "$f" ] || [ ! -f "$f" ]; then
        _fail_open "cannot safely search for importers of '$base'"
        return
      fi
      modules+=("$f")
    done
    if [ "${#modules[@]}" -gt 0 ]; then
      consumers="$(grep -lF -- "$stem" "${modules[@]}")"
      if [ "$?" -gt 1 ]; then
        _fail_open "could not search for importers of '$base'"
        return
      fi
      while IFS= read -r f; do
        [ -n "$f" ] && [ "${f##*/}" != "$base" ] || continue
        f="${f##*/}"
        _script_namesakes "${f%.py}"
        needles="$needles"$'\n'"${f%.py}"
      done <<< "$consumers"
    fi
  fi
  _add_referencing "$needles"
}
# _map_changed_path PATH -- the convention table from the usage comment.
# _fail_open LABEL -- shared by every branch below that would otherwise force
# the full suite: under --strict, skip the path (print a "(skipped)" note,
# select nothing, never touch FULL_SUITE) instead of falling back.
_fail_open() {  # $1=message (no trailing punctuation)
  if [ "$STRICT" -eq 1 ]; then
    echo "run-tests.sh: --for: $1 (skipped)" >&2
  else
    echo "run-tests.sh: --for: $1; running the full suite" >&2
    FULL_SUITE=1
  fi
}
_map_changed_path() {
  local p="$1" PATH_MATCHED=0
  case "$p" in
    tests/stubs/*|tests/helpers.sh|tests/run-tests.sh|talos.pipeline.*|.github/*|hooks/*|install.sh)
      _fail_open "no test mapping for '$p'"
      ;;
    tests/test-*.sh)
      _add_selected "${p##*/}"
      # A NEW test needs its tests/timings.txt line, which test-shard-weights.sh
      # (W1) checks (#860). Only a base ref that resolves can say a file is new:
      # CI's shard checkout has no origin/main, and there every --for path would
      # otherwise look new. (--changed with no base ref already runs everything.)
      if git -C "$TALOS_ROOT" rev-parse --verify -q "${_changed_ref}^{commit}" >/dev/null 2>&1 \
        && ! git -C "$TALOS_ROOT" cat-file -e "${_changed_ref}:$p" 2>/dev/null; then
        _add_selected "test-shard-weights.sh"
      fi
      ;;
    tests/timings.txt)
      _add_selected "test-shard-weights.sh"
      ;;
    internal/config/defaults.tsv)
      # The generated docs table and the JSON schema are checked against it.
      _add_referencing "$p"
      if [ "$PATH_MATCHED" -eq 0 ] && [ "$FULL_SUITE" -eq 0 ]; then
        _fail_open "no tests map to '$p'"
      fi
      ;;
    scripts/*/*)
      _fail_open "no test mapping for '$p'"
      ;;
    scripts/*.sh|scripts/*.py)
      _script_tests "${p##*/}"
      if [ "$PATH_MATCHED" -eq 0 ] && [ "$FULL_SUITE" -eq 0 ]; then
        _fail_open "no tests map to '$p'"
      fi
      ;;
    agents/*.md|skills/*|templates/*)
      _add_selected "test-agent-skill-refs.sh"
      _add_referencing "${p%%/*}/"
      ;;
    *.md)
      # Any other Markdown path (docs/**, CHANGELOG.md, README.md ...) selects
      # the tests whose contents name it. Naming none selects nothing: it is
      # not a fail-safe path, so it never forces the full suite (#972).
      _add_referencing "$p"
      ;;
    *)
      _fail_open "no test mapping for '$p'"
      ;;
  esac
}

if [ "$TARGETED_ACTIVE" -eq 1 ] && [ "$FULL_SUITE" -eq 0 ] && [ "${#FOR_PATHS[@]}" -gt 0 ]; then
  for _fp in "${FOR_PATHS[@]}"; do
    [ -z "$_fp" ] && continue
    _map_changed_path "$_fp"
    [ "$FULL_SUITE" -eq 0 ] || break
  done
fi

# A slice is data, never extra CLI arguments. Check the revision, shard,
# cardinality and each basename before constructing any executable path.
if [ -n "$CI_SLICE" ]; then
  _invalid_slice() { echo "run-tests.sh: invalid CI slice for this checkout and shard" >&2; exit 1; }
  [[ "$CI_SLICE" != *$'\n'* ]] || _invalid_slice
  read -r _head _shard _count _names <<< "$CI_SLICE"
  _here="$(git -C "$TALOS_ROOT" rev-parse --verify HEAD)" || _invalid_slice
  [ "$_head" = "$_here" ] && [ "$_shard" = "$SHARD_I/$SHARD_N" ] || _invalid_slice
  read -r -a SELECTED_SET <<< "$_names"
  [ "$_count" = "${#SELECTED_SET[@]}" ] || _invalid_slice
  if [ "$_count" != 0 ]; then
    _seen=$'\n'
    for name in "${SELECTED_SET[@]}"; do
      [[ "$_seen" != *$'\n'"$name"$'\n'* ]] || _invalid_slice
      _seen="$_seen$name"$'\n'
      case "$name" in
        *[!A-Za-z0-9_.-]*) _invalid_slice ;;
        test-*.sh) [ -f "$TALOS_ROOT/tests/$name" ] && [ ! -L "$TALOS_ROOT/tests/$name" ] || _invalid_slice ;;
        *) _invalid_slice ;;
      esac
    done
  fi
  TARGETED_ACTIVE=1
fi

if [ "$TARGETED_ACTIVE" -eq 1 ]; then
  if [ "$FULL_SUITE" -eq 1 ]; then
    echo "SELECTED: full suite" >&2
  elif [ "${#SELECTED_SET[@]}" -eq 0 ]; then
    echo "SELECTED: (none)" >&2
  else
    echo "SELECTED: ${SELECTED_SET[*]}" >&2
  fi
fi

# --strict never falls back to the full suite: if every path was skipped (or
# --for/--changed produced none to begin with), the selection is empty by
# design, not a bug -- a distinct exit code (3) so a caller (QA) can tell
# "nothing targeted maps to this change" apart from both a pass and the
# generic "selection came up empty" failure below (exit 1, which stays a bug
# signal for the non-strict, non-full-suite case).
if [ "$STRICT" -eq 1 ] && [ "$TARGETED_ACTIVE" -eq 1 ] && [ "$FULL_SUITE" -eq 0 ] \
   && [ "${#SELECTED_SET[@]}" -eq 0 ]; then
  echo "run-tests.sh: no targeted tests selected" >&2
  exit 3
fi

# ── Build the file list, then split into parallel/serial groups ──────────────
# A file opts out of the parallel pool with a full-line "# SERIAL" marker
# comment anywhere in its body; those run sequentially, after the parallel
# batch. Order within each group follows the original glob (alphabetical),
# and reporting order is always parallel-group-then-serial-group -- stable,
# and independent of actual completion order.
ALL_FILES=()
if [ "$TARGETED_ACTIVE" -eq 1 ] && [ "$FULL_SUITE" -eq 0 ]; then
  if [ "${#SELECTED_SET[@]}" -gt 0 ]; then
    for name in "${SELECTED_SET[@]}"; do
      t="$TALOS_ROOT/tests/$name"
      [ -f "$t" ] || continue
      [ -n "$PATTERN" ] && case "$name" in *"$PATTERN"*) ;; *) continue ;; esac
      ALL_FILES+=("$t")
    done
  fi
  # Stable, deterministic order regardless of mapping-rule visitation order.
  if [ "${#ALL_FILES[@]}" -gt 1 ] && [ -z "$CI_SLICE" ]; then
    _sorted="$(printf '%s\n' "${ALL_FILES[@]}" | LC_ALL=C sort)" || exit 1
    ALL_FILES=()
    while IFS= read -r t; do ALL_FILES+=("$t"); done <<< "$_sorted"
  fi
else
  for t in "$TALOS_ROOT"/tests/test-*.sh; do
    [ -f "$t" ] || continue
    name="${t##*/}"
    [ -n "$PATTERN" ] && case "$name" in *"$PATTERN"*) ;; *) continue ;; esac
    ALL_FILES+=("$t")
  done
fi

# A targeted (--for/--changed) run that isn't falling back to the full suite
# must never finish with an empty file list -- e.g. every name the mapping
# selected turned out not to exist under tests/ (deleted, renamed, or a
# mapping bug). "0 of 0 passed" is not a pass; it means the selection is
# broken, so fail loudly instead of reporting a silent green.
# An empty SELECTION under --shard is a legitimate empty slice (the sharding
# step below reports it and passes); a non-empty selection whose files do not
# exist is still the mapping bug this refuses.
if [ "$TARGETED_ACTIVE" -eq 1 ] && [ "$FULL_SUITE" -eq 0 ] && [ "${#ALL_FILES[@]}" -eq 0 ] \
   && { [ -z "$SHARD_N$CI_PLAN" ] || [ "${#SELECTED_SET[@]}" -gt 0 ]; }; then
  echo "run-tests.sh: --for/--changed selected 0 test file(s) to run -- refusing to report a pass; check the mapping in _map_changed_path (a selected name may not exist under tests/)" >&2
  exit 1
fi

# ── Sharding (--shard i/n, #556) ─────────────────────────────────────────────
# timings_weights -- "<weight> <basename>" for every tests/test-*.sh on disk,
# from tests/timings.txt (a file missing there, or with no usable number, gets
# DEFAULT_WEIGHT so a new test is placed deterministically; a missing timings
# file gives every file that weight). The weight floor of 1 keeps a "0 s" file
# from being free in the balance.
DEFAULT_WEIGHT=8
timings_weights() {
  local f
  for f in "$TALOS_ROOT"/tests/test-*.sh; do
    [ -f "$f" ] && printf '%s\n' "${f##*/}"
  done | LC_ALL=C sort | awk -v tf="$TALOS_ROOT/tests/timings.txt" -v dflt="$DEFAULT_WEIGHT" '
    BEGIN {
      while ((getline line < tf) > 0) {
        if (line ~ /^[[:space:]]*#/ || line ~ /^[[:space:]]*$/) continue
        split(line, p, " ")
        if (p[1] ~ /^[0-9]+$/) w[p[2]] = p[1] + 0
      }
    }
    { v = ($0 in w) ? w[$0] : dflt; if (v < 1) v = 1; print v, $0 }'
}

# shard_members I N -- the basenames in shard I of N, one per line. Greedy
# longest-processing-time: heaviest file first (ties by name) to the currently
# least-loaded shard (ties to the lowest index). Pure function of the file set
# and tests/timings.txt. I=0 emits every assignment for the shared plan.
shard_members() {
  timings_weights | LC_ALL=C sort -k1,1nr -k2,2 | awk -v n="$2" -v want="$1" '
    BEGIN { for (i = 1; i <= n; i++) load[i] = 0 }
    {
      best = 1
      for (i = 2; i <= n; i++) if (load[i] < load[best]) best = i
      load[best] += $1
      if (want == 0) print $2, best
      else if (best == want) print $2
    }' | LC_ALL=C sort
}

if [ -n "$CI_PLAN" ]; then
  # Partition the entire suite exactly as --shard does, then intersect it
  # with the selection. Empty slices have explicit headers, not blank values.
  set -o pipefail
  _head="$(git -C "$TALOS_ROOT" rev-parse --verify HEAD)" || exit 1
  _scope=full
  if [ "$TARGETED_ACTIVE" = 1 ]; then
    if [ "$FULL_SUITE" = 1 ]; then _scope="full (fallback)"; else _scope=changed; fi
  fi
  {
    if [ "${#ALL_FILES[@]}" -gt 0 ]; then printf '%s\n' "${ALL_FILES[@]##*/}"; fi
    shard_members 0 "$CI_PLAN"
  } | awk -v n="$CI_PLAN" -v sha="$_head" -v expected="${#ALL_FILES[@]}" -v scope="$_scope" '
    NF == 1 { selected[$1] = 1; next }
    {
      total++
      if ($1 in selected) {
        files[$2] = files[$2] " " $1
        count[$2]++
        found++
      }
    }
    END {
      if (!total || found + 0 != expected) exit 1
      printf "CI scope: %s, %d of %d test files across %d shards\n", scope, expected, total, n > "/dev/stderr"
      printf "{"
      for (i = 1; i <= n; i++)
        printf "%s\"%d/%d\":\"%s %d/%d %d%s\"", (i > 1 ? "," : ""), i, n, sha, i, n, count[i], files[i]
      print "}"
    }'
  exit $?
fi

if [ -n "$SHARD_N" ] && [ -z "$CI_SLICE" ]; then
  _shard_set="
$(shard_members "$SHARD_I" "$SHARD_N")
"
  _in_shard=()
  if [ "${#ALL_FILES[@]}" -gt 0 ]; then
    for t in "${ALL_FILES[@]}"; do
      _nm="
${t##*/}
"
      case "$_shard_set" in
        *"$_nm"*) _in_shard+=("$t") ;;
      esac
    done
  fi
  ALL_FILES=()
  [ "${#_in_shard[@]}" -gt 0 ] && ALL_FILES=("${_in_shard[@]}")
fi
if [ -n "$SHARD_N" ]; then
  echo "SHARD $SHARD_I/$SHARD_N: ${#ALL_FILES[@]} test file(s)" >&2
  # A slice with no file passes: a small selection spread over n shards leaves
  # some empty, and that must not be red (#972).
  if [ "${#ALL_FILES[@]}" -eq 0 ]; then
    echo "no tests in this shard"
    exit 0
  fi
fi

# --budget-s N (#806): refuse a selection whose estimated wall time is over N
# before anything is listed or run. Weights are timings_weights'; the estimate
# is the larger of the even split over $JOBS and the heaviest single file.
if [ -n "$BUDGET_S" ]; then
  _est=0
  if [ "${#ALL_FILES[@]}" -gt 0 ]; then
    _sel_names="$(printf '%s ' "${ALL_FILES[@]##*/}")"
    _est="$(timings_weights | awk -v jobs="$JOBS" -v sel="$_sel_names" '
      BEGIN { n = split(sel, a, " "); for (i = 1; i <= n; i++) want[a[i]] = 1 }
      ($2 in want) { sum += $1; if ($1 > max) max = $1 }
      END {
        e = int((sum + jobs - 1) / jobs)
        print (e > max) ? e : max + 0
      }')"
  fi
  if [ "$_est" -gt "$BUDGET_S" ]; then
    echo "run-tests.sh: estimated $_est s over budget $BUDGET_S s (${#ALL_FILES[@]} test file(s)); not run" >&2
    exit 6
  fi
fi

if [ "$LIST_ONLY" -eq 1 ]; then
  if [ "${#ALL_FILES[@]}" -gt 0 ]; then
    printf '%s\n' "${ALL_FILES[@]##*/}"
  fi
  exit 0
fi

PARALLEL_FILES=()
SERIAL_FILES=()
# Guarded on count first: "${ALL_FILES[@]}" on an empty array is itself an
# unbound-variable error under `set -u` in bash 3.2/macOS -- reachable
# whenever a selection (PATTERN, or now --for/--changed) legitimately
# matches zero files, not just via misuse.
if [ "${#ALL_FILES[@]}" -gt 0 ]; then
  _serial="$(grep -El '^# SERIAL[[:space:]]*$' "${ALL_FILES[@]}")"
  [ "$?" -le 1 ] || exit 1
  _serial=$'\n'"$_serial"$'\n'
  for t in "${ALL_FILES[@]}"; do
    if [[ "$_serial" == *$'\n'"$t"$'\n'* ]]; then
      SERIAL_FILES+=("$t")
    else
      PARALLEL_FILES+=("$t")
    fi
  done
fi
COMBINED=()
[ "${#PARALLEL_FILES[@]}" -gt 0 ] && COMBINED+=("${PARALLEL_FILES[@]}")
[ "${#SERIAL_FILES[@]}" -gt 0 ] && COMBINED+=("${SERIAL_FILES[@]}")
PARALLEL_COUNT=${#PARALLEL_FILES[@]}
TOTAL_COUNT=${#COMBINED[@]}

RUN_TMP=""
trap 'rm -rf "$RUN_TMP"' EXIT

# run_test_file TESTFILE LOGFILE EXITFILE STATUSFILE -- runs (or serves from
# cache) a single test file. Safe to background: writes results to files
# instead of returning them, since a backgrounded function's exit status and
# variables are invisible to the parent shell. The file's own wall time in
# whole seconds goes to <STATUSFILE minus .status>.secs for --timings.
run_test_file() {
  local t="$1" logfile="$2" exitfile="$3" statusfile="$4" key="" _t0="$SECONDS"
  if [ "$CACHE_ENABLED" -eq 1 ]; then
    key="$(cache_key_for "$t")"
    if [ -f "$CACHE_DIR/$key" ]; then
      : > "$logfile"
      printf '0' > "$exitfile"
      printf 'CACHED' > "$statusfile"
      return 0
    fi
  fi
  printf 'RAN' > "$statusfile"
  if bash "$t" > "$logfile" 2>&1; then
    printf '%s' "$((SECONDS - _t0))" > "${statusfile%.status}.secs"
    printf '0' > "$exitfile"
    if [ "$CACHE_ENABLED" -eq 1 ]; then
      # (#180) Write-then-rename instead of writing "$CACHE_DIR/$key"
      # directly: two -j workers racing to mark the SAME key done (e.g.
      # --repeat re-running one file, or two byte-identical test files)
      # would otherwise interleave two `>` truncate-opens of one path. A
      # temp file in the same directory + `mv` is atomic (rename(2) never
      # produces a partial/corrupt destination) and mv within one
      # filesystem never needs a lock.
      _cache_tmp="$(mktemp "$CACHE_DIR/.tmp.XXXXXX" 2>/dev/null)" || _cache_tmp=""
      if [ -n "$_cache_tmp" ]; then
        mv -f "$_cache_tmp" "$CACHE_DIR/$key" 2>/dev/null || rm -f "$_cache_tmp" 2>/dev/null
      fi
    fi
  else
    printf '%s' "$((SECONDS - _t0))" > "${statusfile%.status}.secs"
    printf '1' > "$exitfile"
  fi
}

# run_parallel_batch -- runs COMBINED[0..PARALLEL_COUNT) as a work-queue pool
# of $JOBS slots: a slot that finishes takes the next file at once, instead of
# idling until the slowest file of a fixed batch ends (#556: that wait made
# the wall time roughly twice sum/JOBS). Files start slowest-first, by
# tests/timings.txt, so the long ones overlap rather than trail. Slots are
# tokens in a FIFO held open on fd 9: a worker returns its token when done.
# No GNU parallel and no bash-4-only job control (`wait -n`), so this stays
# portable to bash 3.2 (macOS's default /bin/bash).
run_parallel_batch() {
  local k sched_file
  [ "$PARALLEL_COUNT" -gt 0 ] || return 0
  # Dispatch order: heaviest first, ties by position (stable, deterministic).
  # Reporting order is unaffected -- results land in per-index files.
  sched_file="$RUN_TMP/sched.txt"
  k=0
  while [ "$k" -lt "$PARALLEL_COUNT" ]; do
    printf '%s %s\n' "$k" "${COMBINED[$k]##*/}"
    k=$((k + 1))
  done | awk -v tf="$TALOS_ROOT/tests/timings.txt" '
    BEGIN {
      while ((getline line < tf) > 0) {
        split(line, p, " ")
        if (p[1] ~ /^[0-9]+$/) w[p[2]] = p[1] + 0
      }
    }
    { print (($2 in w) ? w[$2] : 8), $1 }' | sort -k1,1nr -k2,2n > "$sched_file"
  mkfifo "$RUN_TMP/slots" || { echo "run-tests: mkfifo failed" >&2; return 1; }
  exec 9<>"$RUN_TMP/slots"
  k=0
  while [ "$k" -lt "$JOBS" ]; do printf 'x\n' >&9; k=$((k + 1)); done
  while read -r _w k; do
    read -r -u 9 _tok
    (
      run_test_file "${COMBINED[$k]}" "$RUN_TMP/$k.log" "$RUN_TMP/$k.exit" "$RUN_TMP/$k.status"
      printf 'x\n' >&9
    ) </dev/null &
  done < "$sched_file"
  wait
  exec 9>&-
}

# A targeted (--for/--changed) run that did not fall back to the full suite
# is a subset by design, same as a PATTERN filter -- skip Part A below.
TARGETED_SUBSET=0
[ "$TARGETED_ACTIVE" -eq 1 ] && [ "$FULL_SUITE" -eq 0 ] && TARGETED_SUBSET=1

# ── Repeat loop ────────────────────────────────────────────────────────────────
# --repeat N re-runs the block below N times, stopping at the first iteration
# that fails. For the default N=1 this loop body runs exactly once and prints
# nothing but what it always printed -- no banner, no iteration count -- so
# output is unchanged from before --repeat existed.
_repeat_iter=1
while [ "$_repeat_iter" -le "$REPEAT" ]; do
  [ "$REPEAT" -gt 1 ] && echo "===== repeat $_repeat_iter/$REPEAT ====="

  RUN_TMP="$(mktemp -d "${TMPDIR:-/tmp}/talos-run-tests.XXXXXX")" || { RUN_TMP=""; echo "run-tests: mktemp -d failed" >&2; exit 1; }
  [ -n "$RUN_TMP" ] && [ -d "$RUN_TMP" ] || { echo "run-tests: mktemp -d returned no usable directory" >&2; exit 1; }

  run_parallel_batch

  # Serial files run after the entire parallel batch has finished, one at a time.
  i=$PARALLEL_COUNT
  while [ "$i" -lt "$TOTAL_COUNT" ]; do
    run_test_file "${COMBINED[$i]}" "$RUN_TMP/$i.log" "$RUN_TMP/$i.exit" "$RUN_TMP/$i.status"
    i=$((i + 1))
  done

  # ── Report, in stable (original file-list) order ──────────────────────────────
  total_files=0
  failed_files=0
  FAILED_SUMMARY=""   # one "FAILED: tests/<name>" per failing file (#448)
  TIMING_ROWS=""      # "<secs> tests/<name>" per file, for --timings (#483)
  i=0
  while [ "$i" -lt "$TOTAL_COUNT" ]; do
    t="${COMBINED[$i]}"
    name="${t##*/}"
    status="$(cat "$RUN_TMP/$i.status" 2>/dev/null || echo RAN)"
    rc="$(cat "$RUN_TMP/$i.exit" 2>/dev/null || echo 1)"
    log="$RUN_TMP/$i.log"
    total_files=$((total_files + 1))
    if [ "$rc" != "0" ]; then
      failed_files=$((failed_files + 1))
      FAILED_SUMMARY="${FAILED_SUMMARY}FAILED: tests/$name
"
      # Under --quiet the summary is all a `tail` shows, so carry the first
      # failing assertion (helpers.sh prints it as "FAIL  <label>"), or the
      # last log line when the file died before any assertion failed.
      if [ "$QUIET" -eq 1 ]; then
        _first="$(grep -m1 '^FAIL  ' "$log" 2>/dev/null)"
        [ -z "$_first" ] && _first="$(grep -v '^[[:space:]]*$' "$log" 2>/dev/null | tail -n 1)"
        [ -n "$_first" ] && FAILED_SUMMARY="${FAILED_SUMMARY}  first failure: $_first
"
      fi
    fi

    if [ "$QUIET" -eq 1 ]; then
      if [ "$status" = "CACHED" ]; then
        echo "CACHED tests/$name"
      elif [ "$rc" = "0" ]; then
        echo "PASS  tests/$name"
      else
        echo "FAIL  tests/$name"
        cat "$log"
      fi
    else
      echo "-- $name"
      if [ "$status" = "CACHED" ]; then
        echo "CACHED tests/$name"
      else
        cat "$log"
      fi
      echo ""
    fi
    if [ "$TIMINGS" -eq 1 ]; then
      if [ "$status" = "CACHED" ]; then
        TIMING_ROWS="${TIMING_ROWS}-1 tests/$name
"
      else
        TIMING_ROWS="${TIMING_ROWS}$(cat "$RUN_TMP/$i.secs" 2>/dev/null || echo 0) tests/$name
"
      fi
    fi
    i=$((i + 1))
  done

  # --timings: one line per file, slowest first (numeric descending on the
  # seconds; a cached file, -1, sorts last and prints as "cached").
  if [ "$TIMINGS" -eq 1 ]; then
    echo "TIMINGS (seconds, slowest first):"
    printf '%s' "$TIMING_ROWS" | sort -k1,1nr -k2,2 | while read -r _secs _file; do
      if [ "$_secs" = "-1" ]; then _secs="cached"; fi
      printf '%6s  %s\n' "$_secs" "$_file"
    done
  fi

  rm -rf "$RUN_TMP"

  # ── Part A: test-file count check ────────────────────────────────────────────
  # Only applies when no pattern filter, targeted subset or shard is active
  # (all run a subset of the suite by design; a sharded CI run does it once,
  # in its own --count-only job).
  if [ "$SKIP_COUNT_CHECK" -eq 0 ] && [ -z "$PATTERN" ] && [ "$TARGETED_SUBSET" -eq 0 ] \
     && [ -z "$SHARD_N" ] && [ -n "$EXPECTED_FILES" ]; then
    count_check "$total_files"
  fi

  if [ "$failed_files" -gt 0 ]; then
    printf '%s' "$FAILED_SUMMARY"
    if [ "$REPEAT" -gt 1 ]; then
      echo "RESULT: repeat $_repeat_iter/$REPEAT FAILED -- $failed_files of $total_files test file(s) FAILED"
    else
      echo "RESULT: $failed_files of $total_files test file(s) FAILED"
    fi
    exit 1
  fi

  if [ "$_repeat_iter" -eq "$REPEAT" ]; then
    if [ -n "$PATTERN" ]; then
      echo "RESULT: all $total_files test file(s) passed (FILTERED by '$PATTERN' -- count check skipped)"
    elif [ -n "$SHARD_N" ]; then
      echo "RESULT: all $total_files test file(s) passed (SHARD $SHARD_I/$SHARD_N -- count check runs once, via --count-only)"
    elif [ "$TARGETED_SUBSET" -eq 1 ]; then
      echo "RESULT: all $total_files test file(s) passed (TARGETED via --for/--changed -- count check skipped)"
    elif [ "$SKIP_COUNT_CHECK" -eq 1 ]; then
      echo "RESULT: all $total_files test file(s) passed (count check skipped -- base ref unresolvable)"
    else
      echo "RESULT: all $total_files test file(s) passed"
    fi
  fi

  _repeat_iter=$((_repeat_iter + 1))
done
