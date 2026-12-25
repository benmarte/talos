#!/usr/bin/env bash
# Sourced by talos.sh run, including --stop --now.
# _TALOS_INUSE_PY (#1687): in_use(record, me), shared by the lane claim, a run's
# start and `run --stop --now`. <record> is a checkout's
# `<pid> <pgid>` run record (_talos_run_pidfile). None when it is free: no
# record, <me>'s own, or no member of that process group alive (a dead driver
# with a live agent is not free). Else (why, the command that frees it, or None
# for the live driver's own `run --stop --now`). What cannot be told is in use.
_TALOS_INUSE_PY='
import os, re, shlex, subprocess

def in_use(record, me):
    try:
        with open(record) as f:
            words = f.read(64).split()
    except FileNotFoundError:
        return None
    except (OSError, UnicodeError):
        words = []
    unread = "rm %s" % shlex.quote(record)
    if len(words) != 2 or not all(w.isdigit() and int(w) > 1 for w in words):
        return "claimed: its run record cannot be read", unread
    p, group = words
    if p == me:
        return None
    try:
        os.kill(int(p), 0)
        live = True
    except ProcessLookupError:
        live = False
    except OSError:
        live = True
    if live:
        try:
            r = subprocess.run(["ps", "-o", "stat=,command=", "-p", p], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        except OSError:
            return "claimed: pid %s cannot be checked" % p, unread
        out = r.stdout.split(None, 1)
        if r.returncode == 0 and len(out) == 2 and not out[0].startswith(b"Z"):
            if re.search(rb"talos.*\.sh.* run", out[1]):
                return "claimed pid=%s" % p, None
            if p == group:
                return None   # the number is another process now: the group ended
    try:
        os.killpg(int(group), 0)
    except ProcessLookupError:
        return None
    except OSError:
        pass
    return "claimed pgid=%s" % group, "kill -TERM -- -%s" % group
'

# _talos_run_busy <record>: why that checkout is in use (in_use), or nothing.
_talos_run_busy() {
  python3 -I -c "$_TALOS_INUSE_PY"'
import sys
r = in_use(sys.argv[1], sys.argv[2])
print(r[0] if r else "")' "$1" "$$" || echo "claimed: the check failed"
}

# _TALOS_LANE_PY <claim|release> <pid> ...: a lane home's claim file,
# <lane>/.talos-lane-claim, one line `pid=<pid> host=<host> started=<utc>`.
#   claim <pid> <dir> <root> <top>: the candidates are <dir> alone when it is
#     not empty, else every depth-1 directory under <root> holding
#     .talos-lane-home, and <top> when marked, in sorted-path order. A home that
#     is not a checkout of <top>'s repo (neither the same git common dir nor the
#     same origin URL) is skipped with one stderr line `lane skip <path>
#     reason=other-repo`, an explicit <dir> too. A claim
#     naming <pid> on this host is adopted (the run's own, across its re-execs);
#     one from another host, or naming a live or unreadable pid, holds its home;
#     one naming a dead pid on this host is stale and reclaimed. A home with
#     uncommitted tracked changes on an issue's branch is first saved under that
#     issue (#1687, `pipeline-worktree.sh save`, one stderr line `talos: lane
#     saved issue=<N> ref=<ref> path=<path>`); any other dirty home, or one whose
#     work cannot be saved, is skipped with one stderr line `lane skip <path>
#     reason=dirty`. A home whose run record has a live process group, claim or
#     not, clean or dirty, is in use (_TALOS_INUSE_PY), `reason=claimed`. The
#     claim is an O_EXCL create under an flock of the home directory, so two runs
#     never take one home. Prints the home, exit 0; exit 1 when none is free,
#     with one `no-free-lane path=<p> reason=<why> free=<command>` line per home
#     on stdout.
#   release <pid> <dir>: removes <dir>'s claim when it still names <pid> on this
#     host. Never fails.
_TALOS_LANE_PY='
import datetime, errno, fcntl, hashlib, os, re, shlex, socket, subprocess, sys
NAME = ".talos-lane-claim"
mode, pid = sys.argv[1], sys.argv[2]
host = socket.gethostname()

def read(path):
    try:
        with open(path) as f:
            line = f.read(512)
    except FileNotFoundError:
        return None
    except (OSError, UnicodeError):
        return {}
    d = {}
    for tok in line.split():
        k, _, v = tok.partition("=")
        d[k] = v
    return d

def birth(p):
    # Stable across exec. A missing process table or an unfamiliar ps format
    # cannot prove reuse; never compare a claim timestamp with a process start.
    try:
        raw = subprocess.check_output(["ps", "-p", p, "-o", "lstart="],
                                      env=dict(os.environ, LC_ALL="C", TZ="UTC0"),
                                      stderr=subprocess.DEVNULL)
        return datetime.datetime.strptime(raw.decode("ascii").strip(), "%a %b %d %H:%M:%S %Y").strftime("%Y%m%d%H%M%S")
    except (OSError, ValueError, subprocess.CalledProcessError):
        return ""

def own(c):
    if not c or c.get("pid") != pid or c.get("host") != host:
        return False
    return "birth" not in c or c["birth"] == birth(pid)

def held(c):
    if c is None:
        return False
    p, group = c.get("pid", ""), c.get("pgid", "")
    if c.get("host") != host or not re.fullmatch("[1-9][0-9]{0,8}", p):
        return True
    if "pgid" in c and (not re.fullmatch("[1-9][0-9]{0,8}", group) or int(group) <= 1):
        return True
    try:
        os.kill(int(p), 0)
    except ProcessLookupError:
        pass
    except OSError:
        return True
    else:
        saved = c.get("birth", "")
        if not re.fullmatch("[0-9]{14}", saved) or not group:
            return True
        current = birth(p)
        if not current or current == saved:
            return True
        if p == group:  # PID reuse proves the former group is gone.
            return False
    if not group:  # Legacy claims still have the separate run-record check.
        return False
    try:
        os.killpg(int(group), 0)
    except ProcessLookupError:
        return False
    except OSError:
        pass
    return True

def locked(lane, fn):
    fd = os.open(lane, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        return fn()
    finally:
        os.close(fd)

if mode == "release":
    lane = sys.argv[3]
    path = os.path.join(lane, NAME)
    def drop():
        c = read(path)
        if own(c):
            os.unlink(path)
        return True
    try:
        locked(lane, drop)
    except OSError:
        pass
    sys.exit(0)

explicit, root, top = sys.argv[3], sys.argv[4], sys.argv[5]
worktree, prefixes = (sys.argv[6:8] + ["", ""])[:2]
if explicit:
    lanes = [os.path.realpath(explicit)]
else:
    found = set()
    if root and os.path.isdir(root):
        for e in os.scandir(root):
            try:
                if e.is_dir() and os.path.isfile(os.path.join(e.path, ".talos-lane-home")):
                    found.add(os.path.realpath(e.path))
            except OSError:
                pass
    if top and os.path.isfile(os.path.join(top, ".talos-lane-home")):
        found.add(os.path.realpath(top))
    lanes = sorted(found)

# git reads only the directory it is pointed at: no inherited GIT_DIR and the like.
GITENV = {k: v for k, v in os.environ.items()
          if k not in ("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE")}

def git(d, *args):
    try:
        r = subprocess.run(["git", "-C", d] + list(args), stdout=subprocess.PIPE,
                           stderr=subprocess.DEVNULL, env=GITENV)
    except OSError:
        return None
    return r

def ident(d):
    # (git common dir, origin URL) of the checkout at <d>; None when it is none.
    if not d:
        return None
    r = git(d, "rev-parse", "--git-common-dir")
    if r is None or r.returncode != 0:
        return None
    cd = r.stdout.decode("utf-8", "replace").strip()
    if not cd:
        return None
    u = git(d, "config", "--get", "remote.origin.url")
    url = u.stdout.decode("utf-8", "replace").strip() if u is not None and u.returncode == 0 else ""
    return (os.path.realpath(os.path.join(d, cd)), url)

mine = ident(top)

def same_repo(lane):
    # A home of this repo shares its git common dir (a worktree) or its origin URL
    # (a clone). Unknown either side: not this repo, never claimed.
    t = ident(lane)
    if mine is None or t is None:
        return False
    return t[0] == mine[0] or (mine[1] != "" and t[1] == mine[1])

notes = []   # one line per home that is not free

def note(lane, why, free):
    notes.append("no-free-lane path=%s reason=%s free=%s\n" % (lane, why, free))

def stop_now(lane):
    talos = os.path.join(os.path.dirname(worktree), "talos.sh")
    return "(cd %s && bash %s run --stop --now)" % (shlex.quote(lane), shlex.quote(talos))

def note_claimed(lane, c):
    sys.stderr.write("lane skip %s reason=held pid=%s host=%s\n" %
                     (lane, c.get("pid") or "unknown", c.get("host") or "unknown"))
    if c.get("host") == host and c.get("pid", "").isdigit():
        note(lane, "claimed pid=%s" % c["pid"], stop_now(lane))
    else:
        note(lane, "claimed host=%s" % c.get("host", "unknown"), "rm %s" % shlex.quote(os.path.join(lane, NAME)))

def save(lane, issue):
    # "" when the work is under its ref and the home is clean, else why not.
    r = subprocess.run(["bash", worktree, "save", issue, "developer"], cwd=lane, env=GITENV,
                       stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if r.returncode == 0 and b"talos:saved-work state=saved " in r.stdout:
        sys.stderr.write("talos: lane saved issue=%s ref=refs/talos/wip/%s/developer path=%s\n" % (issue, issue, lane))
        return ""
    why = re.findall(r"pipeline-worktree: save: (.*) -- nothing moved", r.stderr.decode("utf-8", "replace"))
    return why[-1] if why else "submodule" if b"why=submodule" in r.stdout else "save failed"

def freeing(lane):
    # The git command that works on this dirty checkout: `stash push` fails on an
    # index lock and on unmerged files, so what is in progress is looked for first.
    def path_of(name):
        r = git(lane, "rev-parse", "--git-path", name)
        out = r.stdout.decode("utf-8", "replace").strip() if r is not None and r.returncode == 0 else ""
        return os.path.join(lane, out) if out else ""
    def there(name):
        p = path_of(name)
        return bool(p) and os.path.lexists(p)
    if there("index.lock"):
        return "rm %s" % shlex.quote(path_of("index.lock"))
    verb = "stash push"
    for name, op in (("rebase-merge", "rebase"), ("rebase-apply", "rebase"), ("CHERRY_PICK_HEAD", "cherry-pick"),
                     ("REVERT_HEAD", "revert"), ("sequencer", "cherry-pick"), ("MERGE_HEAD", "merge")):
        if there(name):
            verb = "%s --abort" % op
            break
    else:
        r = git(lane, "ls-files", "-u")
        if r is not None and r.returncode == 0 and r.stdout.strip():
            verb = "reset --merge"
    q = shlex.quote(lane)
    if verb == "stash push" and submodule_changed(lane):
        # `stash push` here leaves a submodule as it is: stash inside each one, on
        # a branch that keeps its commits, then put them back. Nothing is lost.
        inside = "git branch -f talos-kept-$(git rev-parse --short HEAD) && git stash push --include-untracked"
        return ("git -C %s submodule foreach --recursive %s && git -C %s stash push && git -C %s submodule update --recursive"
                % (q, shlex.quote(inside), q, q))
    return "git -C %s %s" % (q, verb)

def submodule_changed(lane):
    links = git(lane, "ls-files", "-s", "-z")
    changed = git(lane, "diff", "--ignore-submodules=none", "--name-only", "-z", "HEAD")
    if links is None or changed is None:
        return False
    links = {e.split(b"\t", 1)[1] for e in links.stdout.split(b"\0") if e.startswith(b"160000 ")}
    return bool(links & set(changed.stdout.split(b"\0")))

def busy(lane, common):
    # in_use of this home run record: a run with no claim, and the agent of a
    # run that was killed, both work here.
    r = git(lane, "rev-parse", "--show-toplevel")
    if r is None or r.returncode != 0:
        return "claimed: git cannot read it", "git -C %s status" % shlex.quote(lane)
    key = hashlib.sha1(r.stdout.rstrip(b"\n")).hexdigest()[:12]
    return in_use(os.path.join(common, "talos", "runs", key + ".pid"), pid)

def note_unclaimable(lane, e):
    sys.stderr.write("lane skip %s reason=unclaimable\n" % lane)
    fix = "chmod u+rwx" if e.errno in (errno.EACCES, errno.EPERM) else "df -h"
    note(lane, "unclaimable: %s" % (e.strerror or e), "%s %s" % (fix, shlex.quote(lane)))

for lane in lanes:
    if not same_repo(lane):
        sys.stderr.write("lane skip %s reason=other-repo\n" % lane)
        note(lane, "other-repo", "rm %s" % shlex.quote(os.path.join(lane, ".talos-lane-home")))
        continue
    path = os.path.join(lane, NAME)
    c = read(path)
    if own(c):
        print(lane)
        sys.exit(0)
    if held(c):
        note_claimed(lane, c)
        continue
    status = ["status", "--porcelain", "--untracked-files=no"]
    if sys.argv[8:] == ["clean"]:
        status = ["status", "--porcelain", "--untracked-files=normal", "--", ":/", ":(top,exclude).talos-lane-home",
                  ":(top,exclude).talos-lane-auto", ":(top,exclude).talos-lane-claim"]
    r = git(lane, *status)
    if r is None or r.returncode != 0:
        sys.stderr.write("lane skip %s reason=unreadable\n" % lane)
        note(lane, "unreadable", "git -C %s status" % shlex.quote(lane))
        continue
    issue, unsaved = "", []
    used = busy(lane, ident(lane)[0])
    if used:
        sys.stderr.write("lane skip %s reason=claimed\n" % lane)
        note(lane, used[0], used[1] or stop_now(lane))
        continue
    if r.stdout.strip():
        b = git(lane, "symbolic-ref", "-q", "--short", "HEAD")
        branch = b.stdout.decode("utf-8", "replace").strip() if b is not None and b.returncode == 0 else ""
        m = re.match("(?:%s)/issue-([0-9]+)(?:-|$)" % prefixes, branch) if worktree and prefixes else None
        if not m:
            sys.stderr.write("lane skip %s reason=dirty\n" % lane)
            note(lane, "dirty", freeing(lane))
            continue
        issue = m.group(1)
    def take():
        c = read(path)
        if own(c):
            return True
        if held(c):
            note_claimed(lane, c)
            return False
        if issue:
            why = save(lane, issue)
            if why:
                unsaved.append(why)
                return False
        if c is not None:
            os.unlink(path)
        group = os.getpgid(int(pid))
        start = birth(pid)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)
        now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        with os.fdopen(fd, "w") as f:
            f.write("pid=%s host=%s started=%s pgid=%s%s\n" %
                    (pid, host, now, group, " birth=" + start if start else ""))
        return True
    try:
        if locked(lane, take):
            print(lane)
            sys.exit(0)
    except OSError as e:
        note_unclaimable(lane, e)
        continue
    for why in unsaved:
        sys.stderr.write("lane skip %s reason=dirty\n" % lane)
        note(lane, "unsaved: %s" % why, freeing(lane))
sys.stdout.write("".join(notes))
sys.exit(1)
'

# _talos_lane_claim <auto|dir>: claim a lane home for this run (pid $$); the home
# in _TALOS_LANE_DIR, rc 1 when none is free. The search root of `auto` is
# run.lanes_dir (relative to the repo top-level), else the top-level's parent.
# Runs before the scratch dir exists, so the config is read straight from
# pipeline-config.sh; an unreadable config stops the run.
_TALOS_LANE_DIR=""
_talos_lane_claim() {
  local _dir="" _root="" _top _out
  # The branch prefixes a dirty home's issue is read from (#1687).
  [ ! -f "$SCRIPT_DIR/pipeline-contract.sh" ] || . "$SCRIPT_DIR/pipeline-contract.sh"
  _top="$(git rev-parse --show-toplevel 2>/dev/null)" || _top=""
  if [ "$1" = auto ]; then
    _root="$(bash "$SCRIPT_DIR/pipeline-config.sh" run.lanes_dir)" || _talos_stop config-unreadable
    if [ -z "$_root" ]; then
      [ -z "$_top" ] || _root="$(dirname "$_top")"
    else
      case "$_root" in /*) ;; *) _root="${_top:-$PWD}/$_root" ;; esac
    fi
    # A free marked home first (#1217); creating one is only the fallback (#1309).
    _out="$(python3 -I -c "$_TALOS_INUSE_PY$_TALOS_LANE_PY" claim "$$" "" "$_root" "$_top" \
        "$SCRIPT_DIR/pipeline-worktree.sh" "${TALOS_BRANCH_PREFIX_ALT:-}" "${2:-}")" \
      && [ -n "$_out" ] && [ -d "$_out" ] && { _TALOS_LANE_DIR="$_out"; return 0; }
    _talos_lane_create "$_root" "$_top" && return 0
  else
    _dir="$1"
    _out="$(python3 -I -c "$_TALOS_INUSE_PY$_TALOS_LANE_PY" claim "$$" "$_dir" "" "$_top" \
        "$SCRIPT_DIR/pipeline-worktree.sh" "${TALOS_BRANCH_PREFIX_ALT:-}" "${2:-}")" \
      && [ -n "$_out" ] && [ -d "$_out" ] && { _TALOS_LANE_DIR="$_out"; return 0; }
  fi
  # No free home: what holds each one, and the command that frees it (#1687).
  [ -z "$_out" ] || printf '%s\n' "$_out" >&2
  return 1
}

# _talos_lane_create <lanes-root> <top>: no marked home was free, so create one
# (#1309) -- a detached `git worktree add` at origin/<base_branch> under the lanes
# root, named <repo dir>-lane-<n> (the smallest free n), carrying the empty
# markers .talos-lane-home and .talos-lane-auto -- then claim it. Capped by
# run.max_lanes (default 4): when that many dirs under the root already carry
# .talos-lane-auto, create nothing and fail (rc 1), so the caller answers
# no-free-lane. One creator at a time per lanes root (#1643): two `git worktree
# add` on one path both fail, so a second driver waits, then counts the first
# one's lane. rc 0 with the new lane in _TALOS_LANE_DIR.
_talos_lane_create() {
  local _root="$1" _top="$2" _lock _rc
  [ -n "$_root" ] && [ -n "$_top" ] || return 1
  mkdir -p "$_root" 2>/dev/null && [ -w "$_root" ] || return 1
  _lock="$_root/.talos-lane-create"
  _lock_acquire "$_lock" 300 || return 1
  _talos_lane_add "$_root" "$_top"
  _rc=$?
  _lock_release "$_lock"
  return "$_rc"
}

# _talos_lane_add <lanes-root> <top>: the creation itself, under the lock. The
# fetch of the base branch is best effort; the worktree is made at the local
# origin/<base_branch>, and creation fails (never a detached HEAD at the driver's
# own commit) when that ref does not resolve.
_talos_lane_add() {
  local _root="$1" _top="$2" _max _n _c _d _repo _base _path _out=""
  _max="$(bash "$SCRIPT_DIR/pipeline-config.sh" run.max_lanes)" || _max=""
  case "$_max" in '' | *[!0-9]*) _max=4 ;; esac
  _repo="$(basename "$_top")"
  local _common _other
  _c=0
  for _d in "$_root"/*/; do
    [ -f "${_d}.talos-lane-auto" ] || continue
    _c=$((_c + 1))
    # A crashed creator can leave only the auto marker. Under the creator
    # lock, finish publication only for our own linked, detached worktree.
    [ ! -e "${_d}.talos-lane-home" ] && [ ! -L "${_d}.talos-lane-home" ] || continue
    _n="${_d#"$_root/$_repo-lane-"}"
    [[ "${_n%/}" =~ ^[1-9][0-9]*$ ]] || continue
    [ ! -L "${_d%/}" ] && [ -f "${_d}.git" ] && [ ! -L "${_d}.talos-lane-auto" ] || continue
    [ ! -s "${_d}.talos-lane-auto" ] || continue
    _other="$(git -C "$_d" ls-files -- .talos-lane-auto .talos-lane-home 2>/dev/null)" && [ -z "$_other" ] || continue
    _common="$(git -C "$_top" rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" || continue
    _other="$(git -C "$_d" rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" || continue
    [ "$_common" = "$_other" ] || continue
    git -C "$_d" symbolic-ref -q HEAD >/dev/null 2>&1 && continue
    git -C "$_d" rev-parse --verify -q HEAD >/dev/null || continue
    ( set -C; : > "${_d}.talos-lane-home" ) 2>/dev/null || continue
    _talos_lane_claim "${_d%/}" && return 0
  done
  [ "$_c" -lt "$_max" ] || return 1
  _base="$(bash "$SCRIPT_DIR/pipeline-config.sh" base_branch 2>/dev/null)" || return 1
  [ -n "$_base" ] || _base="$(git -C "$_top" symbolic-ref -q refs/remotes/origin/HEAD 2>/dev/null)"
  _base="${_base#refs/remotes/origin/}"; _base="${_base:-main}"
  git -C "$_top" fetch -q origin "$_base" 2>/dev/null || :
  git -C "$_top" rev-parse --verify -q "refs/remotes/origin/$_base" >/dev/null || return 1
  _n=1
  while [ -e "$_root/$_repo-lane-$_n" ]; do _n=$((_n + 1)); done
  _path="$_root/$_repo-lane-$_n"
  if ! git -C "$_top" worktree add --detach "$_path" "refs/remotes/origin/$_base" >/dev/null 2>&1; then
    _n=$((_n + 1)); _path="$_root/$_repo-lane-$_n"
    git -C "$_top" worktree add --detach "$_path" "refs/remotes/origin/$_base" >/dev/null 2>&1 || return 1
  fi
  # The auto marker, then the claim, then the home marker a scanner looks for:
  # a driver that finds this home sees an auto lane that is already claimed.
  # A failed claim leaves the directory: another driver may have taken it first.
  if : 2>/dev/null > "$_path/.talos-lane-auto"; then
    _out="$(python3 -I -c "$_TALOS_INUSE_PY$_TALOS_LANE_PY" claim "$$" "$_path" "" "$_top")" || _out=""
  fi
  if ! { [ -f "$_path/.talos-lane-auto" ] && : > "$_path/.talos-lane-home"; } 2>/dev/null; then
    git -C "$_top" worktree remove --force "$_path" >/dev/null 2>&1 || :
    return 1
  fi
  [ -n "$_out" ] && [ -d "$_out" ] || return 1
  _TALOS_LANE_DIR="$_out"
}

# _talos_lane_end: the lane's exit hook (#1309): retire the lane while the claim
# is still held, then release it. Nothing on the image that goes on by exec.
_talos_lane_end() {
  [ -z "${_TALOS_RUN_CONTINUES:-}" ] || return 0
  local _left="${_RUN_REFILL_NEW:-}${_RUN_REFILL:-}"
  _left="${_left#,}"
  [ -z "${_left%,}" ] || echo "talos: lane refill not-started=${_left%,}" >&2
  _talos_lane_cleanup
  _talos_lane_release
}

# _talos_lane_release: drop this run's claim (best effort, any number of times).
_talos_lane_release() {
  [ -n "${_TALOS_LANE_DIR:-}" ] || return 0
  python3 -I -c "$_TALOS_LANE_PY" release "$$" "$_TALOS_LANE_DIR" 2>/dev/null || :
}

# _talos_lane_refs <lane> [since]: the local branch refs this lane checked out, from its
# own HEAD reflog plus the branch it is on. refs/heads/ is shared by every
# worktree of the repo, so it never says which branches are the lane's; logs/HEAD
# is the lane's alone. With [since] (unix seconds), only checkouts from then on.
# rc 1 when the reflog cannot be read.
_talos_lane_refs() {
  local _log _b
  _log="$(git -C "$1" reflog show --date=unix --format='%gd %gs' HEAD 2>/dev/null)" || return 1
  {
    sed -n 's/^HEAD@{\([0-9]*\)} checkout: moving from [^ ]* to \(.*\)$/\1 \2/p' <<<"$_log" \
      | awk -v since="${2:-0}" '$1 + 0 >= since + 0 { print $2 }'
    git -C "$1" symbolic-ref -q HEAD | sed 's|^refs/heads/||'
  } | sort -u | while IFS= read -r _b; do
    ! git -C "$1" show-ref --verify -q "refs/heads/$_b" || printf 'refs/heads/%s\n' "$_b"
  done
}

# _talos_lane_left_pushed <lane> <refs> [since]: 0 when no commit made on a
# detached HEAD of this lane was left (since then) without being on a remote: no
# branch names such a commit, only the lane's own HEAD reflog does. <refs> is
# _talos_lane_refs's answer. Git names the full sha when a checkout leaves a
# detached HEAD. Not counted:
#   - a commit only visited (a fetched PR head), never made here;
#   - one made on, or taken onto, a branch in <refs>: that branch is checked by
#     itself, and a rebase of it leaves the old commit on no remote;
#   - one a remote-tracking ref held before (its reflog): pushed, then rebased.
# A fixed number of git calls, however many commits. 1 also when a read fails.
_talos_lane_left_pushed() {
  local _log _tips _o
  _log="$(git -C "$1" reflog show --date=unix --format='%H %gd %gs' HEAD 2>/dev/null)" || return 1
  # Newest first: the checkout read last says where the entries below it were made.
  _tips="$(awk -v since="${3:-0}" '
    /^refs\/heads\// { lane[$0] = 1; next }
    $3 == "checkout:" && $4 == "moving" {
      branch = (("refs/heads/" $6) in lane)
      if (length($6) < 40 || $6 ~ /[^0-9a-f]/) next
      t = $2; gsub(/[^0-9]/, "", t)
      if ($1 == $6 && (("refs/heads/" $8) in lane)) taken[$6] = 1
      else if (t + 0 >= since + 0) left[$6] = 1
      next
    }
    branch { next }
    {
      m = $0; sub(/^[^ ]* [^ ]* ?/, "", m)
      if (m ~ /^reset: / || m ~ /^[^:]*\((start|finish|abort)\):/) next
      if (m ~ /^(merge|pull|rebase)[^:]*: Fast-forward$/ || m == "cherry-pick: fast-forward") next
      made[$1] = 1
    }
    END {
      for (s in left) if ((s in made) && !(s in taken)) print s
      for (s in taken) print "^" s
    }' <<<"$2"$'\n'"$_log")" || return 1
  case "$_tips" in [0-9a-f]*) ;; *) return 0 ;; esac
  _o="$({
      printf '%s\n' "$_tips"
      git -C "$1" rev-list -g --remotes 2>/dev/null | sed 's/^/^/'
    } | git -C "$1" rev-list --max-count=1 --stdin --not --remotes 2>/dev/null)" && [ -z "$_o" ]
}

# _talos_lane_cleanup: at the run's final exit (never the image exec'd after a
# merge), retire the lane home this run used (#1309). An auto lane (carrying
# .talos-lane-auto) that is clean and fully pushed is removed -- the directory
# gone, no `git worktree list` record, the branches it checked out
# (_talos_lane_refs) deleted -- from the main worktree; a dirty or unpushed one is
# kept with its markers and exactly one stderr line. Dirty here also means a new,
# untracked, non-ignored file (Talos's own markers aside): unlike a claim, which
# ignores untracked files, removal would delete it. A git read that fails keeps
# the lane (unpushed): never delete what cannot be shown to be pushed. A hand home
# (no .talos-lane-auto) is never removed; on a clean, fully-pushed branch it is
# left detached at origin/<base_branch> so it can never hold a PR branch. Best
# effort; called while this run still holds the claim, so no other driver takes
# the lane while it goes.
_talos_lane_cleanup() {
  local lane="$_TALOS_LANE_DIR" _main _base _o _s _refs _r _why=""
  [ -n "$lane" ] && [ -d "$lane" ] || return 0
  _main="$(git -C "$lane" worktree list --porcelain 2>/dev/null | sed -n 's/^worktree //p' | sed -n '1p')"
  [ -n "$_main" ] && [ -d "$_main" ] || _main="$lane"
  _base="$(bash "$SCRIPT_DIR/pipeline-config.sh" base_branch 2>/dev/null)" || return 0
  [ -n "$_base" ] || _base="main"
  if [ -f "$lane/.talos-lane-auto" ]; then
    # Unlike a claim, removal destroys: a new, untracked file is unsaved work too.
    # Talos's own markers are named, since info/exclude may not list them yet.
    if ! _s="$(git -C "$lane" status --porcelain --untracked-files=normal -- . \
          ':(exclude).talos-lane-home' ':(exclude).talos-lane-auto' ':(exclude).talos-lane-claim' 2>/dev/null)"; then
      _why=unpushed
    elif [ -n "$_s" ]; then
      _why=dirty
    elif ! _refs="$(_talos_lane_refs "$lane")"; then
      _why=unpushed
    else
      # Ref names hold no space or glob character, so the list splits safely.
      for _r in HEAD $_refs; do
        _o="$(git -C "$lane" rev-list "$_r" --not --remotes 2>/dev/null)" && [ -z "$_o" ] \
          || { _why=unpushed; break; }
      done
      # A refill run also keeps a commit left on no branch, of any age: the reflog
      # that still names it goes with the worktree.
      [ -n "$_why" ] || [ -z "${_RUN_REFILL:-}" ] || _talos_lane_left_pushed "$lane" "$_refs" || _why=unpushed
    fi
    if [ -n "$_why" ]; then
      printf 'talos: lane kept why=%s path=%s\n' "$_why" "$lane" >&2
      return 0
    fi
    cd "$_main" 2>/dev/null || return 0
    if git -C "$_main" worktree remove --force "$lane" >/dev/null 2>&1; then
      git -C "$_main" worktree prune >/dev/null 2>&1 || :
      # Each was shown pushed above; git refuses one another worktree holds.
      for _r in $_refs; do
        [ "$_r" = "refs/heads/$_base" ] || git -C "$_main" branch -D "${_r#refs/heads/}" >/dev/null 2>&1 || :
      done
    else
      printf 'talos: lane kept why=remove-failed path=%s\n' "$lane" >&2
    fi
    return 0
  fi
  # A hand home: never removed. Detach it off a clean, fully-pushed branch.
  _s="$(git -C "$lane" status --porcelain --untracked-files=no 2>/dev/null)" && [ -z "$_s" ] || return 0
  _talos_lane_detach "$lane" || :
}

# _talos_lane_detach <lane>: leave <lane> with no PR branch in it (#1309, #1728):
# already detached, or detached here at origin/<base_branch>, its HEAD all on a
# remote. 1: it stays as it is.
_talos_lane_detach() {
  local _base _o
  _o="$(git -C "$1" rev-list HEAD --not --remotes 2>/dev/null)" && [ -z "$_o" ] || return 1
  git -C "$1" symbolic-ref -q HEAD >/dev/null 2>&1 || return 0
  _base="$(bash "$SCRIPT_DIR/pipeline-config.sh" base_branch 2>/dev/null)"
  git -C "$1" checkout --detach "refs/remotes/origin/${_base:-main}" >/dev/null 2>&1
}

# ── run --lane ... --refill <N,N,...> ────────────────────────────────────────
# One driver works the named issues in order, each as a `run --issue <N>`: `next`
# still decides eligibility, leases and caps. _RUN_REFILL holds the issues not
# started yet, with a leading comma; `,` alone is refill with none left, and
# empty is no refill. Each issue is started at most once per command.
# _RUN_REFILL_NEW is the issue this image was given, until its first pass: a run
# that ends before that (no lane, a failed start, a stop) names it as not started.

# _talos_lane_refill_start <list>: check the list and take its first issue. Sets
# the loop's _issue. A block found on an issue is never lifted for a fix round.
_talos_lane_refill_start() {
  local _re='^[1-9][0-9]{0,8}(,[1-9][0-9]{0,8})*$'
  [ -n "$_lane" ] && [ -z "$_issue$_detach$_RUN_ON_WAIT" ] && [[ "$1" =~ $_re ]] \
    && [ -z "$(tr ',' '\n' <<<"$1" | sort | uniq -d)" ] || _talos_stop usage 2
  _issue="${1%%,*}"
  _RUN_REFILL="${1#"$_issue"}"
  _RUN_REFILL="${_RUN_REFILL:-,}" _RUN_REFILL_NEW="$_issue"
  _RUN_BLOCKS=""
}

# _talos_lane_refill_resume: what the image before this one left of the list.
# Only an exec of the same process hands it over; no stage inherits it.
_talos_lane_refill_resume() {
  case "$_fresh:${TALOS_RUN_REFILL:-}" in
    "0:$$:,"*)
      _RUN_REFILL="${TALOS_RUN_REFILL#*:}"
      [ "${TALOS_RUN_REFILL_NEW:-}" != "$$:$_issue" ] || _RUN_REFILL_NEW="$_issue" ;;
  esac
  unset TALOS_RUN_REFILL TALOS_RUN_REFILL_NEW
}

# _talos_lane_refill_state <stop line>: _state and _why when that end is about the
# run's one issue. 1, with _state empty, for any other end (a cap, a stop request,
# a quota, a budget, a broken machine, a line not listed here): it ends the lane.
_talos_lane_refill_state() {
  local _s="$1" _k _r="" _merged='^merged pr=[0-9]+$' _closed='^reason=issue-closed issue=[0-9]+$'
  _state="" _why=""
  case " $_s" in *" reason="*) _r=" $_s"; _r="${_r#* reason=}"; _r="${_r%% *}" ;; esac
  if [[ "$_s" =~ $_merged ]]; then _state=finished _why=merged
  elif [[ "$_s" =~ $_closed ]]; then _state=finished _why=issue-closed
  else
    case "$_s" in
      "queue verdict=merged" | "queue verdict=merged "*)
        # Every batch of the drain merged, and the checkout came back.
        case "${_s//verdict=merged/}" in
          *verdict=* | *" stop "* | *" checkout=failed"*) ;;
          *) _state=queued _why=queue-merged ;;
        esac ;;
      "action=ask-owner" | "action=ask-owner "*) _state=parked _why=ask-owner ;;
      "verdict=handoff" | "verdict=handoff "*) [ -n "$_r" ] || _state=parked _why=handoff ;;
      *)
        _k="${_s%% *}"
        [ "$_k" != "reason=$_r" ] || _k=reason
        case "$_k:$_r" in
          action=wait:blocked | action=wait:owner | action=wait:unassigned | action=wait:theirs \
            | action=wait:dependency | action=wait:batched | action=wait:human-merge | action=wait:lease \
            | action=wait:ci | action=wait:ci-pending | action=wait:none | action=wait:base-synced \
            | verdict=wait:base-synced | verdict=wait:ci-rerun | reason:blocked | reason:stage-blocked | reason:spec-unusable | reason:qa-flaky | reason:duplicate-pr \
            | reason:fix-round-unchanged-head | reason:qa-fail-unchanged-head | reason:same-verdict-same-head \
            | verdict=wait:ci-pending | verdict=ask-owner:design-decision | verdict=ask-owner:ci-still-red \
            | verdict=block:forbidden-files | verdict=block:closing-keyword | verdict=block:pr-body-checklist \
            | verdict=block:siblings-capped | verdict=block:roles-decision-mismatch | verdict=block:queue-left-twice)
            _state=parked _why="$_r" ;;
        esac ;;
    esac
  fi
  [ -n "$_state" ]
}

# _TALOS_REFILL_PY <pairs>: take the stop lines out of the collected output, so a
# run prints one. Output only, it decides nothing. A new file is renamed over the
# old one: no name that a stage could have linked elsewhere is written through.
_TALOS_REFILL_PY='
import os, sys, tempfile
path = sys.argv[1]
with open(path, "rb") as f:
    parts = f.read().split(b"\0")
fd, new = tempfile.mkstemp(dir=os.path.dirname(path))
with os.fdopen(fd, "wb") as f:
    f.write(b"".join(k + b"\0" + v + b"\0" for k, v in zip(parts[0::2], parts[1::2]) if k != b"stop"))
os.replace(new, path)
'

# _talos_lane_refill_pushed: every local branch this run checked out in the lane,
# and every detached HEAD it committed on and left, has all of its commits on a
# remote. HEAD alone does not tell: a stage can leave it elsewhere. What was left
# before the run (a hand home's branches) does not count.
_talos_lane_refill_pushed() {
  local _refs _r _o _since="${_RUN_SINCE%?????????}"
  _refs="$(_talos_lane_refs "$_TALOS_LANE_DIR" "$_since")" || return 1
  for _r in $_refs; do
    _o="$(git -C "$_TALOS_LANE_DIR" rev-list "$_r" --not --remotes 2>/dev/null)" && [ -z "$_o" ] || return 1
  done
  _talos_lane_left_pushed "$_TALOS_LANE_DIR" "$_refs" "$_since"
}

# _talos_lane_refill: the run on one issue ended. Go on with the next one in this
# lane (never returns), or return and let the run end as it did. The lane is
# handed over only clean, with all of its commits on a remote, and at the base.
_talos_lane_refill() {
  local _rest="${_RUN_REFILL#,}" _next _state="" _why="" _end=""
  _next="${_rest%%,*}"
  [ -n "$_next" ] && [ "${_in_pass:-0}" = 1 ] && [ "${_RUN_TERM:-}" != 1 ] \
    && [ -z "${_RUN_BACK:-}" ] && [ -n "$_TALOS_LANE_DIR" ] || return 0
  _talos_lane_refill_state "${_TALOS_STOP_LINE:-}" || return 0
  # No pass left, or a stop request: the next issue is not started, and that is
  # the run's end.
  [ "$_iter" -lt "$_max" ] || _end="reason=iterations-exhausted max=$_max"
  ! _talos_stop_pending "$_stopf" "$_RUN_SINCE" || _end="reason=stop-requested"
  if [ -n "$_end" ]; then
    python3 -I -c "$_TALOS_REFILL_PY" "$_TALOS_OUT" || return 0
    echo "talos: lane refill issue=$_TALOS_RUN_ISSUE state=$_state why=$_why next=none" >&2
    _talos_emit stop "$_end"
    return 0
  fi
  if ! { _talos_ci_clean && _talos_lane_refill_pushed && _talos_lane_detach "$_TALOS_LANE_DIR" \
      && git -C "$_TALOS_LANE_DIR" checkout -q --detach "refs/remotes/origin/$(_talos_base_branch)" 2>/dev/null; }; then
    echo "talos: lane refill held issue=$_TALOS_RUN_ISSUE why=unfinished-work path=$_TALOS_LANE_DIR" >&2
    return 0
  fi
  python3 -I -c "$_TALOS_REFILL_PY" "$_TALOS_OUT" || return 0
  echo "talos: lane refill issue=$_TALOS_RUN_ISSUE state=$_state why=$_why next=$_next" >&2
  _rest="${_rest#"$_next"}"
  _RUN_REFILL="${_rest:-,}" _RUN_REFILL_NEW="$_next" _RUN_MISS=""
  export TALOS_RUN_REFILL_NEW="$$:$_next"
  _talos_lane clear
  # The pass is counted, so a list never outruns --max-iterations.
  _talos_run_continue "$_max" "$_iter" "$_next"
}

_talos_ci_cap() {
  local _st _TALOS_RL_MODE=""
  _CI_CAP=""
  compgen -G "${TALOS_CI_DIR:-/nonexistent}/*[0-9]" > /dev/null || return 0   # no record: no read
  if ! _st="$(_talos_collect_get "$1")"; then
    _talos_collect_live collect "$1"
    [ "$_RC" -eq 0 ] || return 0
    _st="$_OUT"
  fi
  _CI_CAP="$(_talos_ci_record sleep-cap "$1" <<< "$_st")" || _CI_CAP=""
}

# Only a clean checkout can be handed to another issue. Never clean or reset
# user work to make a slot available.
_talos_ci_status() {
  git --no-optional-locks status --porcelain --untracked-files=normal -- ':/' \
    ':(top,exclude).talos-lane-home' ':(top,exclude).talos-lane-auto' ':(top,exclude).talos-lane-claim'
}
_talos_ci_clean() { local _s; _s="$(_talos_ci_status)" && [ -z "$_s" ]; }

# A dirty checkout belongs to the issue whose stage left it dirty (#1728). The
# mark names that issue; it is in this worktree's own git directory, so other
# lanes are not affected. Files from before a stage make no mark.
_talos_ci_mark() { printf '%s/talos-ci-dirty' "$(git rev-parse --absolute-git-dir)"; }

# _talos_ci_free <issue>: 0 when a stage of <issue> may mark what it leaves: the
# checkout is clean, or already marked for it.
_talos_ci_free() {
  local _m=""
  _talos_ci_clean && return 0
  IFS= read -r _m 2>/dev/null < "$(_talos_ci_mark)" || :
  [ "$_m" = "$1" ]
}

# _talos_ci_mark_stage <issue> <free 1|0>: a dispatched stage has ended. The one
# place the mark is written.
_talos_ci_mark_stage() {
  if _talos_ci_clean; then rm -f "$(_talos_ci_mark)"; return 0; fi
  [ "$2" -eq 1 ] && _talos_isnum "$1" || return 0
  printf '%s\n' "$1" > "$(_talos_ci_mark)" || _talos_stop scratch-unavailable
}

# _talos_ci_pin: every pass starts here. A clean checkout drops the mark. In
# _RUN_PIN, for an untargeted run, the issue a dirty checkout is marked for while
# it is open with an open PR (a failed read keeps it); else the mark goes.
_talos_ci_pin() {
  local _TALOS_RL_MODE=""   # a rate limit is no reason to end the run here
  local _m _n="" _prs
  _RUN_PIN=""
  _m="$(_talos_ci_mark)"
  if _talos_ci_clean; then rm -f "$_m"; return 0; fi
  [ -z "$_issue" ] && [ -f "$_m" ] || return 0
  IFS= read -r _n < "$_m" || :
  if _talos_isnum "$_n"; then
    if ! _prs="$(_run_open_prs "$_n")"; then _RUN_PIN="$_n"; return 0; fi
    if [ -n "$_prs" ] && ! _talos_issue_closed "$_n"; then _RUN_PIN="$_n"; return 0; fi
  fi
  rm -f "$_m"
}

# _talos_ci_held <next's answer>: the marked issue needs a person, and no other
# issue starts among its files. In _act, the wait that names the issue and one
# dirty path.
_talos_ci_held() {
  local _on _p
  _on="$(sed -n 's/^action=wait reason=\([a-z-]*\).*/\1/p' <<<"$1")"
  _p="$(_talos_ci_status | sed -n '1s/^...//p')"
  _act="action=wait reason=checkout-held issue=$_RUN_PIN on=${_on:-ask-owner} path=$_p"
}

_talos_ci_retry() {
  local _wait="$1" _cap="${2:-}" _home="${_TALOS_LANE_DIR:-}"
  # A dirty lane keeps its files and its claim, and one on an unpushed branch its
  # claim; any other is left without a PR branch and released.
  [ -z "$_home" ] || { _talos_ci_clean && _talos_lane_detach "$_home"; } || _home=""
  if [ -n "$_home" ]; then
    _talos_lane clear
    _talos_run_pidfile clear
    _run_policy_publish --move-run "$_run_root"
    _talos_lane_release
    _TALOS_LANE_DIR=""
    cd "$_run_root" || _talos_stop state-unavailable
    _run_policy_check
    # Still stoppable by `run --stop --now`: a record of this run's own.
    _talos_run_pidfile park
    _RUN_YIELDED=1
  fi
  unset TALOS_CI_VISITED
  _talos_run_wait_retry "$_wait" "$_cap"
  _talos_run_stop_check
  if [ -n "$_home" ]; then
    # Another driver can be active here, or have retired an automatic home.
    # Never touch its checkout or exit hooks until our claim succeeds.
    [ "${TALOS_RUN_AUTO_PID:-}" != "$$" ] || _home=auto
    # `clean`: a home with untracked files is passed over too, and waited for.
    until _talos_lane_claim "$_home" clean; do
      [ "$_home" = auto ] || [ -d "$_home" ] || { _talos_emit stop "action=wait reason=no-free-lane"; _talos_end; }
      _talos_run_wait_retry "action=wait reason=no-free-lane"
    done
    _run_policy_publish --move-run "$_TALOS_LANE_DIR"
    cd "$_TALOS_LANE_DIR" || _talos_stop state-unavailable
    _run_policy_check
    _talos_run_take_checkout
    _talos_run_pidfile unpark
    _RUN_YIELDED=""
  fi
  TALOS_RUN_WR_N="$$:$_RUN_WR_N"; export TALOS_RUN_WR_N
  _talos_run_continue "$_max" "$((_iter - 1 + _RUN_STAGE_RAN))" "$_issue"
}

_talos_ci_park() {
  local _pr="$1" _n="$2" _head="$3" _gate="$4" _line="$5"
  _talos_lane_stop_check
  _talos_control_stage ci "$_n"
  _talos_ci_record park "$_pr" "$_n" "$_head" "$_gate" || _talos_stop scratch-unavailable
  _talos_lease_release "$_n"
  _talos_lane clear
  _talos_collect_drop
  _talos_run_stop_check
  if [ -z "$_issue" ]; then
    # Visit each parked PR at most once between working passes. Even if a
    # long collect outlasts its due time, a lagging conflict cannot spin.
    export TALOS_CI_VISITED="${TALOS_CI_VISITED:-},$_pr"
    # Re-enter the normal walk without carrying stage state; only a pass that
    # dispatched a stage counts toward --max-iterations.
    _talos_run_continue "$_max" "$((_iter - 1 + _RUN_STAGE_RAN))"
  fi
  if [ "${_RUN_ON_WAIT:-}" = retry ]; then
    _RUN_WR_N="$_RUN_WR_PREV"
    case "$_line" in action=wait*) ;; *) _line="action=wait reason=ci-pending" ;; esac
    _talos_ci_retry "$_line" 60
  fi
  _talos_emit stop "$_line"
  _talos_end
}

