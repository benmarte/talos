#!/usr/bin/env bash
# pipeline-paths.sh -- canonical probe for the Talos scripts directory.
#
# Source this file to import _resolve_talos_dir().
#
# _talos_provider_key <variable> <profile> <runner>: shared by failover and
# quota waits. The writer stores bare:<runner> as <runner> with scope=bare.
_talos_provider_key() {
  printf -v "$1" '%s:%s' "${2:+profile:}${2:-bare}" "$3"
}

# _resolve_talos_dir [probe_file]
#   Prints the resolved Talos scripts directory to stdout.
#   Probe order (first directory containing probe_file wins):
#     1. $TALOS_HOME/scripts        -- explicit override (skipped when unset)
#     2. ~/.talos/scripts           -- global install
#     3. $CLAUDE_PLUGIN_ROOT/scripts -- Claude Code plugin
#     4. .claude/talos/scripts      -- legacy vendored, back-compat
#     5. scripts                    -- Talos source repo
#   Returns 0 on success, 1 if nothing resolves.
#   probe_file defaults to pipeline-vcs.sh.
_resolve_talos_dir() {
  local _probe="${1:-pipeline-vcs.sh}"
  local _d
  for _d in \
    "${TALOS_HOME:+$TALOS_HOME/scripts}" \
    "$HOME/.talos/scripts" \
    "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" \
    ".claude/talos/scripts" \
    "scripts"; do
    [ -n "$_d" ] || continue
    [ -f "$_d/$_probe" ] || continue
    printf '%s\n' "$_d"
    return 0
  done
  return 1
}

# _talos_remote_slug <remote-url> -> prints the repository path of a git remote
# URL ("owner/name"; a GitLab subgroup keeps its whole path), returns 1 with
# nothing printed for a value that is not a URL. Forms: https://host/o/n(.git),
# http://, ssh://git@host[:port]/o/n(.git), scp-style git@host:o/n(.git), and
# any enterprise host; credentials and a port before the path are dropped. The
# one place a remote URL is split (#1014): the callers that want exactly two
# segments cut them from this.
_talos_remote_slug() {
  local _u="${1%.git}"
  _u="${_u%/}"
  case "$_u" in
    *://*) _u="${_u#*://}"; case "$_u" in */*) _u="${_u#*/}" ;; *) return 1 ;; esac ;;
    *@*:*) _u="${_u#*:}" ;;
    *) return 1 ;;
  esac
  printf '%s' "$_u"
}

# printable <text> -- <text> with every control character replaced by `?`, for
# a path or argument echoed to the terminal: a path from the environment, an
# argument, a marketplace JSON entry or `claude` output must not be able to
# inject an escape sequence into a log. That is C0 + DEL and the UTF-8 C1
# controls (U+0080-U+009F, bytes c2 80..c2 9f; U+009B is a one-character CSI),
# the same set pipeline-agent.sh strips in _plain. Controls are replaced, never
# deleted: deleting can join the bytes either side into a new control
# (c2 c2 9b 9b -> c2 9b, c2 1b 9b -> c2 9b), a `?` cannot. tr takes the
# single-byte ones, sed the two-byte ones (no python3 needed). Other UTF-8 text
# passes through.
_P_C2=$'\xc2'; _P_LO=$'\x80'; _P_HI=$'\x9f'
printable() {
  printf '%s' "$1" | LC_ALL=C tr '\000-\037\177' '?' \
    | LC_ALL=C sed "s/${_P_C2}[${_P_LO}-${_P_HI}]/?/g"
}

# _talos_state_dir -> prints the absolute path of the Talos run-state
# directory, <git-common-dir>/talos, creating it mode 0700 if absent, or
# nothing (rc 1) outside a git repository (#517).
#
# This is where every piece of per-repo run state that must never be
# committable lives: the events log (<state>/events.jsonl, default
# events.path "talos/events.jsonl" resolved against the common dir) and the
# compact stage handoff (<state>/handoff/<N>.json). The git common dir is
# shared by every linked worktree of a repo (git-common-dir(5)) and is never
# inside any worktree checkout -- unlike <repo-root>/.talos/, which IS inside
# the tree in a normal clone (that was the #517 / dogfood-finding-#4 bug: an
# agent's `git add -A` committed the run's own state). Same convention as the
# lease/done ledgers (<common>/talos-lease.ledger, talos.sh).
#
# --git-common-dir can print a path relative to the caller's cwd (e.g. ".git"
# from the main repo, "../../.git" from a linked worktree two levels down),
# so it is resolved to an absolute physical path here (pwd -P, like
# _wt_main_worktree_path_for: on macOS $TMPDIR -- test sandboxes -- is itself
# a symlink, and git's own output is always fully resolved).
_talos_state_dir() {
  local common state
  common="$(git rev-parse --git-common-dir 2>/dev/null)" || return 1
  [ -n "$common" ] || return 1
  case "$common" in
    /*) : ;;
    *) common="$(cd "$(dirname "$common")" 2>/dev/null && pwd -P)/$(basename "$common")" ;;
  esac
  [ -n "$common" ] && [ -d "$common" ] || return 1
  state="$common/talos"
  if [ ! -d "$state" ]; then
    mkdir -m 700 -p "$state" 2>/dev/null || return 1
  fi
  printf '%s' "$state"
}

# _talos_saved_work_note <developer|docs> (#1681, #1687): `pipeline-worktree.sh
# restore`'s state lines on stdin; what the stage's prompt says about them on
# stdout (nothing when nothing was saved). Those lines are repeated on stderr.
_talos_saved_work_note() {
  local _l _c
  while IFS= read -r _l; do
    _c="$(sed -n 's/.* commit=\([0-9a-f]*\).*/\1/p' <<<"$_l")"
    case "$_l" in
      "talos:saved-work state=restored "*)
        printf 'The unfinished work of an earlier %s stage, which did not finish, is back in this checkout: its branch, local commits and uncommitted changes (`git status`, `git diff`). Continue from it; do not reset it or start over.' "$1"
        case "$_l" in *" branch=none"*) printf ' It was on no issue branch yet, and HEAD is detached: make or check out the branch before you commit.' ;; esac
        case "$_l" in *" merge="*) printf ' A merge is in progress: `git status` lists the files still in conflict.' ;; esac
        printf '\n' ;;
      "talos:saved-work state=kept "*)
        printf 'Unfinished work of an earlier %s stage is not in this checkout (%s). It is in the local commit %s (%s): `git diff %s^1 %s` shows its uncommitted part, `git log %s^1` its commits. Take what is still useful.\n' \
          "$1" "$(sed -n 's/.* why=\([a-z-]*\).*/\1/p' <<<"$_l")" "$_c" "$(sed -n 's/.* ref=\([^ ]*\).*/\1/p' <<<"$_l")" "$_c" "$_c" "$_c" ;;
      # A config file `restore` left out: for the operator, not the agent.
      "talos:saved-work state=held "*) : ;;
      *) continue ;;
    esac
    printf '%s\n' "$_l" >&2
  done
}

# _TALOS_DIRTY_PY (#1687): the files of a checkout that differ from HEAD or are
# untracked, with what each holds, and the stage-start record of them,
# <state>/handoff/<issue>.dirty: the checkout's top-level path, then path and
# hash pairs, NUL-terminated. `docs-pushed` counts only what that record does not
# hold with the same content.
_TALOS_DIRTY_PY='
import hashlib, os, subprocess

def digest(f):
    # "-": no file there. None: not a file that can be compared, so it counts.
    try:
        if os.path.islink(f):
            return b"l" + hashlib.sha1(os.readlink(f)).hexdigest().encode()
        if not os.path.lexists(f):
            return b"-"
        h = hashlib.sha1()
        with open(f, "rb") as fh:
            for chunk in iter(lambda: fh.read(1 << 20), b""):
                h.update(chunk)
        return h.hexdigest().encode()
    except OSError:
        return None

def changed(top):
    out = subprocess.run(["git", "--no-optional-locks", "-C", top, "status", "--porcelain", "-z", "--no-renames",
                          "--untracked-files=all"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, check=True).stdout
    return [(e[:2], e[3:], digest(os.path.join(os.fsencode(top), e[3:]))) for e in out.split(b"\0") if e]

def load(record, top):
    # Empty for no record, one of another checkout, or one that cannot be read.
    try:
        with open(record, "rb") as fh:
            words = fh.read().split(b"\0")
    except OSError:
        return {}
    if len(words) % 2 or words[-1] or os.path.realpath(words[0]) != os.path.realpath(os.fsencode(top)):
        return {}
    return dict(zip(words[1:-1:2], words[2:-1:2]))
'

# _talos_write_baseline <issue> (#1116) -- the stage-start baseline: the
# untracked, non-ignored paths of the current checkout, which
# `pipeline-worktree.sh checkpoint <issue>` then leaves unstaged in that
# checkout. <state>/handoff/<issue>.baseline, mode 0600, NUL-terminated records:
# the checkout's top-level path, then one path (relative to it) each. Replaces
# the issue's earlier baseline, and its <issue>.dirty record (_TALOS_DIRTY_PY);
# while the checkout holds restored work (`talos-restored`) the new record only
# keeps what the earlier one has, so restored work still counts (#1687). Rc 0 and
# nothing written outside a git work tree; rc 1 when it could not be written (an
# earlier baseline is kept, the record is not).
_talos_write_baseline() {
  local top state
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || return 0
  [ -n "$top" ] || return 0
  state="$(_talos_state_dir)" || return 1
  python3 -I -c "$_TALOS_DIRTY_PY"'
import sys
hdir, issue, top = sys.argv[1:4]
target = os.path.join(hdir, issue + ".baseline")
record = os.path.join(hdir, issue + ".dirty")
tmp = os.path.join(hdir, ".%s.baseline.%d.tmp" % (issue, os.getpid()))

def write(to, data):
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "wb") as fh:
        fh.write(data)
    os.replace(tmp, to)

try:
    if any(os.path.islink(p) for p in (os.path.dirname(hdir), hdir, target, record)):
        sys.exit(1)
    earlier = load(record, top)
    if os.path.lexists(record):
        os.unlink(record)
    paths = subprocess.run(["git", "-C", top, "ls-files", "--others", "--exclude-standard", "-z"],
                           stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, check=True).stdout
    now = {p: h for _, p, h in changed(top) if h is not None}
    mark = subprocess.run(["git", "-C", top, "rev-parse", "--git-path", "talos-restored"],
                          stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, check=True).stdout.rstrip(b"\n")
    if os.path.lexists(os.path.join(os.fsencode(top), mark)):
        now = {p: h for p, h in earlier.items() if now.get(p) == h}
    os.umask(0o077)
    os.makedirs(hdir, mode=0o700, exist_ok=True)
    os.chmod(hdir, 0o700)
    write(target, os.fsencode(top) + b"\0" + paths)
    write(record, b"".join(w + b"\0" for w in [os.fsencode(top)] + [w for kv in now.items() for w in kv]))
except (OSError, subprocess.SubprocessError):
    sys.exit(1)
finally:
    if os.path.lexists(tmp):
        os.unlink(tmp)
' "$state/handoff" "$1" "$top"
}

# _events_log_path -> prints the absolute path to the events.jsonl log, or
# nothing (rc 1) if it can't be resolved (not a git repo, etc). The one
# resolver of events.path for every bash caller (pipeline-hooks.sh,
# pipeline-events.sh, talos.sh's map); it reads the key with the caller's
# `cfg`. talos-status.sh's status line mirrors it in Python.
#
# Relative events.path values (the default "talos/events.jsonl") resolve
# against the GIT COMMON dir (#517): the log lives at
# <git-common-dir>/talos/events.jsonl, shared by every linked worktree of the
# repo and OUTSIDE every git tree -- a stage's `git add -A` can never commit
# it (the pre-#517 <repo-root>/.talos/ default was inside the tree in a
# normal clone). An absolute events.path is used as-is and needs no repository.
_events_log_path() {
  local path_cfg state
  path_cfg="$(cfg events.path)"
  case "$path_cfg" in
    /*) printf '%s' "$path_cfg"; return 0 ;;
    '') return 1 ;;
  esac
  state="$(_talos_state_dir)" || return 1
  printf '%s/%s' "$(dirname "$state")" "$path_cfg"
}

# _events_path_leaves_common <relative_path> -> rc 0 when the normalized form
# of a RELATIVE events.path climbs out of its base: "." and empty segments
# collapse away, each ".." pops one segment, and a ".." with nothing left to
# pop is the escape. Pure string walk, no subprocess. This is the bash
# equivalent of talos-status.sh's events_log_path refusal (os.path.normpath
# + the ".."-prefix check), mirrored at the WRITER (fix round of #517, PR
# #527 review): an escaping relative events.path used to be appended as-is,
# putting the log back inside a git tree (untracked, un-ignored -- exactly
# the #517 bug class) or outside every worktree's shared reach.
_events_path_leaves_common() {
  local rest="$1/" seg depth=0
  while [ -n "$rest" ]; do
    seg="${rest%%/*}"
    rest="${rest#*/}"
    case "$seg" in
      ''|.) ;;
      ..)
        if [ "$depth" -gt 0 ]; then
          depth=$((depth - 1))
        else
          return 0
        fi
        ;;
      *) depth=$((depth + 1)) ;;
    esac
  done
  return 1
}

# _talos_ignore_in_tree [where] -- the guard the #517 dogfood run lacked:
# before ANY creation of the deliberately in-tree .talos/ files (the
# per-worktree .talos/env, providers.json), make sure the
# git ignore file EXCLUDES .talos/ -- by appending a `.talos/` line to
# <git-common-dir>/info/exclude when absent. The lane markers
# `.talos-lane-home` and `.talos-lane-auto` get one line each in the same call
# (#1318): a committed marker turns every checkout of the repo into a lane
# home. Never a tracked file: the repo's .gitignore is the user's, Talos does
# not edit it (and never commits a .gitignore change to a PR branch).
#
# <where> is a path inside the repository that is about to receive a
# .talos/ entry (a worktree toplevel; default: the caller's cwd). Idempotent
# -- a second call adds nothing; a duplicate line would be harmless per
# gitignore(5), so no lock around the append is needed.
#
# Tracked .talos/ content (a repo that committed it before #517): warn at
# most once per process invocation -- the per-VERB-process analogue of the
# warn-once stamp pattern -- and touch nothing else: tracked files stay
# tracked, nothing is unstaged or rewritten, the exit code is unaffected.
#
# Never fails: outside a git repo, or when info/exclude cannot be written,
# this is a no-op (the in-tree writes degrade to exactly their pre-#517
# committable behaviour; the relocated run state stays safe regardless).
#
# An optional second argument is the one pattern to add instead of those three
# (#1217: `talos.sh run --lane` adds `.talos-lane-claim` for the lane home it
# claims).
_TALOS_IGNORE_WARNED=""
_talos_ignore_in_tree() {
  local where="${1:-.}" common excl p
  if [ -n "${2:-}" ]; then set -- "$2"; else set -- .talos/ .talos-lane-home .talos-lane-auto; fi
  common="$(git -C "$where" rev-parse --git-common-dir 2>/dev/null)" || return 0
  [ -n "$common" ] || return 0
  case "$common" in
    /*) : ;;
    *) common="$(cd "$where" 2>/dev/null && cd "$(dirname "$common")" 2>/dev/null && pwd -P)/$(basename "$common")" ;;
  esac
  [ -n "$common" ] && [ -d "$common" ] || return 0
  if [ -z "$_TALOS_IGNORE_WARNED" ]; then
    _TALOS_IGNORE_WARNED=1
    if [ -n "$(git -C "$where" ls-files -- .talos 2>/dev/null)" ]; then
      echo "talos: .talos/ has tracked content in this repository; Talos keeps run state under the git common dir, never writes the tracked .talos/, and leaves it alone" >&2
    fi
  fi
  excl="$common/info/exclude"
  mkdir -p "$common/info" 2>/dev/null || return 0
  for p in "$@"; do
    if [ -f "$excl" ] && grep -qxF "$p" "$excl" 2>/dev/null; then
      continue
    fi
    # No final newline: end the last rule first, or the pattern merges onto it.
    if [ -s "$excl" ] && [ -n "$(tail -c1 "$excl" 2>/dev/null)" ]; then
      printf '\n' >> "$excl" 2>/dev/null || return 0
    fi
    printf '%s\n' "$p" >> "$excl" 2>/dev/null || return 0
  done
  return 0
}

# ── Config guard (#754) ───────────────────────────────────────────────────────
# pipeline-agent.sh holds it around every stage; `talos.sh run` around the qa-run
# it runs itself before a clamped QA (#1131).
# _GUARD_FILES: the resolved config files, existing or not, deduplicated; the
# checksum of each at _guard_record is in _GUARD_BEFORE (same index).
# _GUARD_REPO: the entry that is the repo's own config, <_GUARD_TOP>/talos.pipeline.json
# (empty outside a git checkout, when it is the user-level file, or under a run's
# base copy, #1219, where that file is not guarded); _GUARD_HEAD:
# that repo's HEAD at _guard_record; _GUARD_OLD: the commit ids known then, one a
# line (#1128).
# _GUARD_USER: the user-level file when it is that layer only (empty when it is
# also the project or repo file). Every project reads it, so the guard compares
# what this checkout resolves from it (#1317): _GUARD_VIEW is that at
# _guard_record, _GUARD_NOW that now (_guard_view), both over the project layer's
# text as it stood at _guard_record, _GUARD_PROJECT. A digest holds the map
# registry's slug for this checkout as well as the config it resolves (#1320):
# a registry write that repoints it at another entry stops the stage too.
# _GUARD_DIGESTS is the shortened pair `<before>-><after>` for the stop line and
# the note; _GUARD_UNRESOLVED is the user-level file when a read that was
# readable before cannot be taken now -- reported, never a stop (#1348).
_GUARD_FILES=() _GUARD_BEFORE=() _GUARD_AT="" _GUARD_TOP="" _GUARD_REPO="" _GUARD_HEAD="" _GUARD_OLD=""
_GUARD_USER="" _GUARD_PROJECT="" _GUARD_VIEW="" _GUARD_NOW="" _GUARD_MUTATED="" _GUARD_ELSEWHERE=""
_GUARD_DIGESTS="" _GUARD_UNRESOLVED=""
# _guard_add <path>: sets _GUARD_AT to the entry that stands for <path>.
_guard_add() {
  local _f
  for _f in ${_GUARD_FILES[@]+"${_GUARD_FILES[@]}"}; do
    if [ "$_f" = "$1" ] || [ "$_f" -ef "$1" ]; then _GUARD_AT="$_f"; return 0; fi
  done
  _GUARD_FILES+=("$1")
  _GUARD_AT="$1"
}
# _guard_base_copy (#1219): the base branch's Git object inside a run, or an
# explicitly supplied base copy for a standalone invocation. The
# checkout's own talos.pipeline.json is then not a resolved config file: a PR's
# change to it applies after merge (merge.forbidden_files holds it there).
_guard_base_copy() {
  [ -n "${TALOS_RUN_BASE_BLOB:-}" ] || { [ -n "${PIPELINE_CONFIG:-}" ] && [ "$PIPELINE_CONFIG" = "${TALOS_RUN_BASE_CONFIG:-}" ]; }
}
_guard_collect() {
  local _p _top _user=""
  _GUARD_FILES=() _GUARD_TOP="" _GUARD_REPO=""
  [ -z "${TALOS_HOME:-${HOME:+$HOME/.talos}}" ] || _user="${TALOS_HOME:-$HOME/.talos}/talos.pipeline.json"
  [ -z "$_user" ] || _guard_add "$_user"
  _GUARD_USER="$_user"
  if [ -n "${TALOS_RUN_BASE_BLOB:-}" ]; then
    _GUARD_TOP="$(git rev-parse --show-toplevel 2>/dev/null)" || _GUARD_TOP=""
    return 0
  fi
  _p="${TALOS_RUN_PROJECT:-${PIPELINE_CONFIG:-talos.pipeline.json}}"
  case "$_p" in /*) ;; *) _p="$PWD/$_p" ;; esac
  _guard_add "$_p"
  [ "$_GUARD_AT" != "$_user" ] || _GUARD_USER=""
  if _top="$(git rev-parse --show-toplevel 2>/dev/null)" && [ -n "$_top" ]; then
    [ "$(pwd -P)" != "$_top" ] || _top="$PWD"
    _GUARD_TOP="$_top"
    # Under the run's base copy the personal layer and that copy are the set.
    _guard_base_copy && return 0
    _guard_add "$_top/talos.pipeline.json"
    if [ "$_GUARD_AT" = "$_user" ]; then _GUARD_USER=""; else _GUARD_REPO="$_GUARD_AT"; fi
  fi
}
_guard_sum() { if [ -f "$1" ]; then cksum < "$1"; else echo -; fi; }
# _guard_config <args>: pipeline-config.sh's guard reads.
_guard_config() { bash "$(dirname "${BASH_SOURCE[0]}")/pipeline-config.sh" "$@" 2>/dev/null; }
# _guard_view (#1317, #1348): _GUARD_NOW is `<ok|untrusted|noslug>:<digest>` of
# the configuration this checkout resolves from the user-level file now, its
# registry slug included (#1320, --guard-digest); empty when there is no such
# file or the read cannot be taken. A failed read or a `noslug` answer is tried
# again (3 attempts, 0.2 s then 0.4 s apart): the map redraw rewrites the
# registry at every stage end, and one torn read is not a change. `ok` and
# `untrusted` are final.
_guard_view() {
  local _try=0 _wait=0.2
  _GUARD_NOW=""
  [ -n "$_GUARD_USER" ] && [ -f "$_GUARD_USER" ] || return 0
  while :; do
    _GUARD_NOW="$(printf '%s' "$_GUARD_PROJECT" | _guard_config --guard-digest "$_GUARD_USER")" || _GUARD_NOW=""
    case "$_GUARD_NOW" in ok:* | untrusted:*) return 0 ;; esac
    [ "$_try" -lt 2 ] || return 0
    _try=$((_try + 1))
    sleep "$_wait"
    _wait=0.4
  done
}
# _guard_short <view>: `<state>:<first 8 hex>` of a view, `none` when empty.
_guard_short() {
  [ -n "$1" ] || { printf 'none'; return 0; }
  printf '%s:%.8s' "${1%%:*}" "${1#*:}"
}
# _guard_git: git on the guarded repo, reading commits and blobs as stored: no
# replace ref, graft file or commit-graph a stage can write.
_guard_git() { GIT_NO_REPLACE_OBJECTS=1 GIT_GRAFT_FILE=/dev/null git -C "$_GUARD_TOP" -c core.commitGraph=false "$@"; }
# _guard_head: the repo's HEAD commit; nothing outside a git checkout.
_guard_head() { [ -z "$_GUARD_TOP" ] || _guard_git rev-parse -q --verify HEAD 2>/dev/null || :; }
# _guard_record [<pr>]: <pr> is a PR the stage may check out; its head as the
# provider answers now, before the stage, counts as an existing commit even when
# it is not fetched yet.
_guard_record() {
  local _f _pr="${1:-}" _sha=""
  _GUARD_BEFORE=() _GUARD_OLD=""
  _GUARD_HEAD="$(_guard_head)"
  if [ -n "$_GUARD_HEAD" ]; then
    _GUARD_OLD="$_GUARD_HEAD"$'\n'"$(_guard_git for-each-ref --format='%(objectname)' 2>/dev/null)"
    if [ -n "$_pr" ]; then
      _sha="$(bash "$(dirname "${BASH_SOURCE[0]}")/pipeline-vcs.sh" pr-head "$_pr" 2>/dev/null </dev/null | head -n 1)" || _sha=""
    fi
    # A full commit id only: a name such as HEAD would be read after the stage.
    [[ ! "$_sha" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || _GUARD_OLD+=$'\n'"$_sha"
  fi
  for _f in ${_GUARD_FILES[@]+"${_GUARD_FILES[@]}"}; do _GUARD_BEFORE+=("$(_guard_sum "$_f")"); done
  [ -z "${TALOS_RUN_POLICY:-}" ] || return 0
  _GUARD_PROJECT="$(_guard_config --project-layer </dev/null)" || _GUARD_PROJECT=""
  _guard_view
  _GUARD_VIEW="$_GUARD_NOW"
}
# _guard_existed <commit>: rc 0 when <commit> is reachable from a _GUARD_OLD one,
# so the stage did not make it. A commit the stage adds never is.
_guard_existed() {
  local _new
  _new="$(printf '%s\n' "$_GUARD_OLD" \
    | _guard_git cat-file --batch-check='%(objectname) %(objecttype)' 2>/dev/null \
    | awk '$2 == "commit" || $2 == "tag" { print "^" $1 }' \
    | _guard_git rev-list -n 1 "$1" --stdin 2>/dev/null)" || return 1
  [ -z "$_new" ]
}
# _guard_at_head <file> (#1128): rc 0 when <file> is the repo's own config, HEAD
# moved since _guard_record to a commit that existed before it, and the file is
# what that commit holds: a regular file matching its tracked copy, or nothing
# when it tracks none. A checkout, not an edit or a commit. Any doubt is rc 1.
_guard_at_head() {
  local _repo="$_GUARD_TOP/talos.pipeline.json" _head _tracked
  [ "$1" = "$_GUARD_REPO" ] && [ -n "$_GUARD_HEAD" ] || return 1
  _head="$(_guard_head)"
  [ -n "$_head" ] && [ "$_head" != "$_GUARD_HEAD" ] && _guard_existed "$_head" || return 1
  if [ ! -e "$_repo" ] && [ ! -L "$_repo" ]; then
    [ ! -e "$1" ] && [ ! -L "$1" ] || return 1
    _tracked="$(_guard_git ls-tree "$_head" -- talos.pipeline.json 2>/dev/null)" || return 1
    [ -z "$_tracked" ]
  else
    # <file> may be another path to the repo's config: it must still lead there.
    [ -f "$_repo" ] && [ ! -L "$_repo" ] && [ "$1" -ef "$_repo" ] || return 1
    _tracked="$(_guard_git rev-parse -q --verify "$_head:talos.pipeline.json" 2>/dev/null)" || return 1
    [ "$(_guard_git hash-object --no-filters talos.pipeline.json 2>/dev/null)" = "$_tracked" ]
  fi
}
# _guard_changed: rc 0 with _GUARD_MUTATED the first file that differs from
# _guard_record and is not a checkout's (_guard_at_head), or the user-level file
# when only what it resolves to here differs (a repointed map registry, a mode
# the trust check refuses); 1 when none. _GUARD_ELSEWHERE is the user-level file
# when its bytes differ and what this checkout resolves from it does not (#1317).
# _GUARD_DIGESTS is the shortened before/after pair; _GUARD_UNRESOLVED is the
# user-level file when it read before and cannot now -- a registry redraw or a
# failed read is not a mutation (#1348). Call it directly: a $(...) would lose
# all of them.
_guard_changed() {
  local _f _i=0
  _GUARD_MUTATED="" _GUARD_ELSEWHERE="" _GUARD_UNRESOLVED=""
  if [ -n "${TALOS_RUN_POLICY:-}" ]; then
    # The loader checks the exact bound input and the commands still in use.
    # Only personal settings replaced by the pin can safely change in place.
    if ! _guard_config --run-check </dev/null; then
      _GUARD_MUTATED=run-policy
      for _f in ${_GUARD_FILES[@]+"${_GUARD_FILES[@]}"}; do
        if [ "$(_guard_sum "$_f")" != "${_GUARD_BEFORE[$_i]}" ]; then
          _GUARD_MUTATED="$_f"
          break
        fi
        _i=$((_i + 1))
      done
      return 0
    fi
  else
    _guard_view
  fi
  _GUARD_DIGESTS="$(_guard_short "$_GUARD_VIEW")->$(_guard_short "$_GUARD_NOW")"
  for _f in ${_GUARD_FILES[@]+"${_GUARD_FILES[@]}"}; do
    if [ "$(_guard_sum "$_f")" != "${_GUARD_BEFORE[$_i]}" ]; then
      if [ "$_f" = "$_GUARD_USER" ] && [ -n "${TALOS_RUN_POLICY:-}" ]; then
        :
      elif [ "$_f" = "$_GUARD_USER" ] && [[ "$_GUARD_VIEW" == ok:* ]] && [ "$_GUARD_NOW" = "$_GUARD_VIEW" ]; then
        _GUARD_ELSEWHERE="$_f"
      elif ! _guard_at_head "$_f"; then
        _GUARD_MUTATED="$_f"; return 0
      fi
    fi
    _i=$((_i + 1))
  done
  case "$_GUARD_NOW" in
    untrusted:*)
      # Refused by the trust check now: a change to what every project reads.
      [ -z "$_GUARD_VIEW" ] || { _GUARD_MUTATED="$_GUARD_USER"; return 0; } ;;
    ok:*)
      # Both readable: only a different resolution is a change (#1320).
      if [[ "$_GUARD_VIEW" == ok:* ]] && [ "${_GUARD_NOW#*:}" != "${_GUARD_VIEW#*:}" ]; then
        _GUARD_MUTATED="$_GUARD_USER"; return 0
      fi ;;
    *)
      # `noslug` or a failed read: not a mutation by itself. From a readable
      # one it is a change the guard could not take, to report not to stop.
      [[ "$_GUARD_VIEW" != ok:* ]] || _GUARD_UNRESOLVED="$_GUARD_USER" ;;
  esac
  return 1
}
