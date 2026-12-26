#!/usr/bin/env bash
# Sourced by talos.sh run, including --stop --now, and by pipeline-worktree.sh.
# _TALOS_INUSE_PY (#1687): in_use(record, me), shared by the lane claim, a run's
# start and `run --stop --now`. <record> is a checkout's
# `<pid> <pgid>` run record (_talos_run_pidfile). None when it is free: no
# record, <me>'s own, or no member of that process group alive (a dead driver
# with a live agent is not free), and no stage of any run alive. Else (why, the
# command that frees it, or None for the live driver's own `run --stop --now`).
# What cannot be told is in use. A live group is never shown to be Talos's own
# (its number may be another's by now), so INSPECT, not a kill, is printed for it.
# stage_writer(record, owner) (#1692) is the stage half: a stage has a process
# group of its own, which outlives a KILL of its driver's. It is recorded beside
# the run record as <key>.stage.<pgid>.<time>.<agent pid>, holding its leader's
# birth (_TMO_PL in pipeline-agent.sh). The group holds the checkout until its
# last member is gone. Only a live process with the leader's pid and another birth
# proves the number was reused; age never does. The name is one stage's alone, so
# a record found free is removed. <owner>, `.<agent pid>`, reads that agent's only.
_TALOS_INUSE_PY='
import os, re, shlex, stat, subprocess, sys

INSPECT = "inspect it first (it may not belong to Talos): pgrep -l -g %s"
RUN = re.compile(rb"talos.*\.sh.* run")   # the command of a driver
BIRTHS = ("[0-9a-f-]{36}/[0-9]+", "[A-Z][a-z]{2}_[A-Z][a-z]{2}_[0-9]+_[0-9:]{8}_[0-9]{4}")

def stage_birth(p):
    try:
        with open("/proc/%s/stat" % p, encoding="latin-1") as f:
            tick = f.read().rsplit(")", 1)[1].split()[19]
        with open("/proc/sys/kernel/random/boot_id") as f:
            return "%s/%s" % (f.read().strip(), tick)
    except (OSError, IndexError, UnicodeError):
        return ps_birth(p)

def ps_birth(p):
    try:
        r = subprocess.run(["ps", "-p", p, "-o", "lstart="], env=dict(os.environ, LC_ALL="C", TZ="UTC0"),
                           stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    except OSError:
        return ""
    return "_".join(r.stdout.decode("latin-1").split())

def stage_alive(group, path):
    try:
        os.killpg(int(group), 0)
    except ProcessLookupError:
        return False
    except OSError:
        pass
    try:
        # Never through a link, and never waiting on a FIFO.
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)) as f:
            if not stat.S_ISREG(os.fstat(f.fileno()).st_mode):
                return True
            saved = f.read(128).strip()
    except (OSError, UnicodeError):
        return True
    now = stage_birth(group)
    # On Linux the ps time of one process moves with the clock: it proves no reuse.
    proof = BIRTHS[:1] if sys.platform.startswith("linux") else BIRTHS
    return now == saved or not any(re.fullmatch(b, now) and re.fullmatch(b, saved) for b in proof)

def stage_writer(record, owner=""):
    runs, base = os.path.dirname(record), os.path.basename(record)[:-len(".pid")] + ".stage."
    try:
        names = sorted(n for n in os.listdir(runs) if n.startswith(base) and n.endswith(owner))
    except FileNotFoundError:
        return None
    except OSError:
        return "claimed: its stage records cannot be read", "chmod u+rwx %s" % shlex.quote(runs)
    for name in names:
        path, group = os.path.join(runs, name), name[len(base):].split(".")[0]
        if not re.fullmatch("[1-9][0-9]{0,8}", group) or group == "1":
            return "claimed: a stage record cannot be read", "rm %s" % shlex.quote(path)
        if stage_alive(group, path):
            return "claimed pgid=%s" % group, INSPECT % group
        try:
            os.unlink(path)
        except OSError:
            pass
    return None

def in_use(record, me):
    return run_in_use(record, me) or stage_writer(record)

def run_in_use(record, me):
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
            # -ww: a command cut to a terminal width would not look like a run.
            r = subprocess.run(["ps", "-ww", "-o", "stat=,command=", "-p", p], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        except OSError:
            return "claimed: pid %s cannot be checked" % p, unread
        out = r.stdout.split(None, 1)
        if r.returncode == 0 and len(out) == 2 and not out[0].startswith(b"Z"):
            if RUN.search(out[1]):
                return "claimed pid=%s" % p, None
            if p == group:
                return None   # the number is another process now: the group ended
    try:
        os.killpg(int(group), 0)
    except ProcessLookupError:
        return None
    except OSError:
        pass
    return "claimed pgid=%s" % group, INSPECT % group
'

# _talos_run_busy <record>: why that checkout is in use (in_use), or nothing.
_talos_run_busy() {
  python3 -I -c "$_TALOS_INUSE_PY"'
import sys
r = in_use(sys.argv[1], sys.argv[2])
print(r[0] if r else "")' "$1" "$$" || echo "claimed: the check failed"
}

# _talos_stage_writer <checkout> [<agent pid>] (#1692): why a stage may still be
# writing there (stage_writer), or nothing; with a pid, only a stage that agent
# started. The run that has the checkout does not count.
_talos_stage_writer() {
  local _sd
  # A checkout git cannot read is one of this repository's.
  _sd="$(cd "$1" 2>/dev/null && _talos_state_dir)" || _sd="$(_talos_state_dir)" \
    || { echo "claimed: its stage records cannot be found"; return 0; }
  python3 -I -c "$_TALOS_INUSE_PY"'
import hashlib, sys
runs, path, owner = sys.argv[1:4]
top = os.fsencode(os.path.realpath(path))
r = subprocess.run(["git", "-C", path, "rev-parse", "--show-toplevel"], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
if r.returncode == 0 and os.path.samefile(r.stdout.rstrip(b"\n"), path):
    top = r.stdout.rstrip(b"\n")
r = stage_writer(os.path.join(runs, hashlib.sha1(top).hexdigest()[:12] + ".pid"), owner)
print(r[0] if r else "")' "$_sd/runs" "$1" "${2:+.$2}" || echo "claimed: the check failed"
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
#     host, with this process's birth. Never fails; a claim of <pid> it leaves is
#     one stderr line `talos: lane claim kept why=<why> path=<claim>`.
# The line also has pgid=<pgid> and birth=<birth(pid)>. An older Talos cannot
# read the /proc form of birth, and leaves a live claim that has it alone.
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

PS_BIRTH = "[0-9]{14}"

def ps_digits(raw):
    try:
        return datetime.datetime.strptime(raw, "%a_%b_%d_%H:%M:%S_%Y").strftime("%Y%m%d%H%M%S")
    except ValueError:
        return ""

def birth(p):
    # Stable across exec: <boot id>/<start ticks> where /proc has them, else the
    # start time ps prints. On Linux ps derives that time from the wall clock, so
    # it moves when the clock is set. "" when neither can be read; never compare
    # a claim timestamp with a process start.
    now = stage_birth(p)
    return now if re.fullmatch(BIRTHS[0], now) else ps_digits(now)

def same(saved, p):
    # Is <p> the process whose birth was saved? None when that cannot be told: a
    # form this host cannot read now, or an unknown one. A claim written before
    # the /proc form is compared in its own form, by ps.
    if re.fullmatch(BIRTHS[0], saved):
        now = birth(p)
        return now == saved if re.fullmatch(BIRTHS[0], now) else None
    if re.fullmatch(PS_BIRTH, saved):
        now = ps_digits(ps_birth(p))
        return now == saved if now else None
    return None

def maybe_run(p):
    # False only when ps shows a live process that is no `talos.sh run`.
    try:
        r = subprocess.run(["ps", "-ww", "-o", "stat=,command=", "-p", p], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    except OSError:
        return True
    out = r.stdout.split(None, 1)
    return r.returncode != 0 or len(out) != 2 or out[0].startswith(b"Z") or bool(RUN.search(out[1]))

def own(c):
    if not c or c.get("pid") != pid or c.get("host") != host:
        return False
    return "birth" not in c or same(c["birth"], pid) is True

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
        if not group or same(saved, p) is not False:
            return True
        # Two ps times of one process can differ, so they alone do not prove
        # reuse: the process must not be a run either. Our own pid is no other run.
        if re.fullmatch(PS_BIRTH, saved) and p != pid and maybe_run(p):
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
    def kept(why):
        sys.stderr.write("talos: lane claim kept why=%s path=%s\n" % (why, path))
    def drop():
        c = read(path)
        if own(c):
            os.unlink(path)
        elif c is not None and not c:
            kept("unreadable")
        elif c and c.get("pid") == pid and c.get("host") == host:
            kept("birth-differs saved=%s now=%s" % (c.get("birth") or "none", birth(pid) or "unknown"))
        return True
    try:
        locked(lane, drop)
    except FileNotFoundError:
        pass   # the lane was removed, and its claim with it
    except OSError as e:
        kept("cannot-remove (%s)" % e.strerror)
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
        try:
            with os.fdopen(fd, "w") as f:
                f.write("pid=%s host=%s started=%s pgid=%s%s\n" %
                        (pid, host, now, group, " birth=" + start if start else ""))
        except OSError:   # a full disk: an empty claim would hold the home for good
            os.unlink(path)
            raise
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

# ── run: the handoff file ────────────────────────────────────────────────────
# talos-status.md in the run-state directory says what each run last did
# (talos_handoff.py). Written at checkpoints only; nothing here reads it, and a
# failed write is one warning, never the run's end. Globals, not the loop's
# locals: the exit hook needs them.
_HAND_MODE="" _HAND_SCOPE=() _HAND_ISSUE=0 _HAND_DIR="" _HAND_WARNED=""
_HAND_SAVED=""    # _RUN_SAVED when the last stage started: a save of older work
_HAND_TOOK=""     # set once this run has its checkout, so what is in it is its own
_HAND_PARK=""     # `<issue>:<reason>:<_talos_hand_kept>`: a refill leaves it parked
_HAND_TREE=""     # the docs stage's own worktree, when it is not this checkout
_RUN_SETTLED=""   # set when a refill ends between two issues: the last one is done with

# _talos_hand_begin: every image of a run, before it claims a lane. Reads the
# loop's locals. What the user asked for is kept from the first image's record.
_talos_hand_begin() {
  local _home="${_TALOS_LANE_DIR:-$_lane}"
  _HAND_MODE=queue _HAND_ISSUE="${_issue:-0}"
  [ -z "$_issue" ] || _HAND_MODE=issue
  [ -z "${_RUN_REFILL:-}" ] || _HAND_MODE=refill
  _HAND_DIR="$(_talos_state_dir 2>/dev/null)" || _HAND_DIR=""   # a watcher of any image needs it
  [ "${TALOS_RUN_AUTO_PID:-}" != "$$" ] || _home=auto
  case "$_home" in '' | auto | /*) ;; *) _home="$(cd -- "$_home" >/dev/null 2>&1 && pwd -P)" ;; esac
  _HAND_SCOPE=("mode=$_HAND_MODE" "root=$_run_root" "home=$_home" "max=$_max"
    "retry=$([ "${_RUN_ON_WAIT:-}" != retry ] || echo 1)" "detach=${TALOS_DETACHED:+1}")
  trap '_talos_lane_end' EXIT
  if [ "$_fresh" -eq 0 ]; then _HAND_TOOK=1; else _talos_hand starting; fi
}

# _talos_hand_kept <issue>: 1 when a ref holds saved work of that issue, 0 when
# none does, nothing when that cannot be told from here (a lane can be a clone).
_talos_hand_kept() {
  local _r
  _r="$(git for-each-ref --format='%(refname)' "refs/talos/wip/$1/developer" "refs/talos/wip/$1/docs" 2>/dev/null)" || return 0
  if [ -n "$_r" ]; then echo 1
  elif [ -n "$_HAND_TOOK" ] && [ -z "${_RUN_YIELDED:-}" ]; then echo 0; fi
}

# _talos_hand <stage, or empty: as it was> [<issue>] [<pr>] [<wip>] [<result>] [<kept>]
_talos_hand() {
  local _k="${6:-}" _e
  [ -n "$_HAND_MODE" ] || return 0
  case "${2:-0}" in 0) ;; *) _HAND_ISSUE="$2" ;; esac
  # These two stages get saved work back, and after the other two it is not this
  # issue's: only a save after them counts.
  case "$1" in developer | docs | refill | merged) _HAND_SAVED="${_RUN_SAVED:-}" ;; esac
  case "$1" in '' | docs) ;; *) _HAND_TREE="" ;; esac
  if [ -z "$_k" ] && [ -n "${_RUN_SAVED:-}" ] && [ "$_RUN_SAVED" != "$_HAND_SAVED" ] \
    && [ "${_RUN_SAVED_ISSUE:-}" = "$_HAND_ISSUE" ]; then _k=1; fi
  _e="$(python3 -I "$SCRIPT_DIR/talos_handoff.py" put "$_HAND_DIR" "$$" "${_RUN_SINCE:-0}" \
    ${_HAND_SCOPE[@]+"${_HAND_SCOPE[@]}"} "run=${_RUN_CONTROL##*/}" "stage=$1" "issue=$_HAND_ISSUE" "pr=${3:-}" \
    "lane=${_TALOS_LANE_DIR:-}" "refill=${_RUN_REFILL:-}" "settled=${_RUN_SETTLED:-}" "parked=$_HAND_PARK" \
    "wip=${4:-}" "kept=$_k" "tree=$_HAND_TREE" "result=${5:-}" \
    2>&1 >/dev/null </dev/null)" && return 0
  [ -n "$_HAND_WARNED" ] || echo "talos.sh run: handoff-unwritten ${_e##*$'\n'}" >&2
  _HAND_WARNED=1
  return 0
}

# _talos_hand_ids <text>: the first issue=<N> and pr=<N> in it, in _HI and _HP.
_talos_hand_ids() {
  local _i='(^| )issue=([0-9]+)' _p='(^| )pr=([0-9]+)'
  _HI="" _HP=""
  if [[ "$1" =~ $_i ]]; then _HI="${BASH_REMATCH[2]}"; fi
  if [[ "$1" =~ $_p ]]; then _HP="${BASH_REMATCH[2]}"; fi
}

# _talos_hand_wip: what the checkout holds after the hooks saved what they could
# (_talos_hand_kept tells what was saved). A lane is only given up clean and
# pushed. A failed save counts first: it can be of the docs worktree.
_talos_hand_wip() {
  local _s
  if [ -n "${_RUN_UNSUPPORTED:-}${_RUN_SAVE_FAILED:-}" ] \
    || [[ "${_TALOS_STOP_LINE:-}" = "reason=work-unsaved "* ]]; then echo unsaved
  elif [ -n "${_RUN_YIELDED:-}" ]; then echo clean
  elif [ -z "$_HAND_TOOK" ] || ! _s="$(_talos_ci_status 2>/dev/null)"; then echo unknown
  elif [ -n "$_s" ]; then echo unsaved
  elif _s="$(git rev-list --max-count=1 HEAD --not --remotes 2>/dev/null)" && [ -z "$_s" ]; then echo clean
  else echo unknown; fi
}

# _talos_hand_last: the issue and PR the run ended on, in _HI and _HP.
_talos_hand_last() {
  _talos_hand_ids "${_TALOS_STOP_LINE:-}"
  if [ "$_HAND_MODE" != queue ]; then _HI="$_HAND_ISSUE"
  elif [ -z "$_HI" ]; then _HI="$_HAND_ISSUE" _HP=""; fi   # a PR of no known issue is not the last issue's
}

# _talos_hand_end <wip> <kept>: the run's end, from the driver's own stop line.
# Only its reason word is kept: the rest can hold text from the provider. Reads
# the caller's _HI and _HP.
_talos_hand_end() {
  local _s="${_TALOS_STOP_LINE:-}" _r=finished _c=failed _re=' reason=([a-z][a-z0-9-]*) '
  if [[ " $_s " =~ $_re ]]; then _r="${BASH_REMATCH[1]}"; fi
  case "$_s" in
    action=ask-owner* | verdict=ask-owner*) _r=ask-owner ;;
    verdict=handoff*) _r=handoff ;;
    "merged pr="* | "queue verdict=merged"*) [ "$_r" != finished ] || _r=merged ;;
    verdict=block*) [ "$_r" != finished ] || _r=blocked ;;
  esac
  [ "${_TALOS_EXIT_STATUS:-1}" != 0 ] || _c=ok
  if [ -n "${_RUN_CONTROL:-}" ] && [ -f "$_RUN_CONTROL/now" ]; then _r=aborted
  elif [ -n "$_s" ]; then case "$_r" in stop-requested | aborted) ;; *) _r="$_c:$_r" ;; esac
  elif [ -n "${_RUN_FAILURE:-}" ]; then _r="failed:$_RUN_FAILURE"
  else _r=interrupted; fi
  _talos_hand "" "$_HI" "$_HP" "$1" "$_r" "$2"
}

# Private control for this driver only. No group lookup from a stale record:
# the watcher is a child of this shell and already in its process group.
_talos_control_start() {
  local _ready="$_CFG_CACHE_DIR/control" _visible=no _watch _i=0
  _HAND_TOOK=1
  _talos_run_map_on && _visible=yes
  RUN_REPO="$(cfg vcs.repo)" RUN_ORG="$(cfg vcs.azure.org_url)" RUN_PROJECT="$(cfg vcs.azure.project)" \
    RUN_HANDOFF="$_HAND_DIR" RUN_SINCE="${_RUN_SINCE:-0}" \
    python3 -I "$SCRIPT_DIR/talos_runs.py" watch "$$" "$_ready" "$_issue" "$_visible" "$(cfg vcs.provider)" \
    </dev/null > /dev/null 2>"$_ready.err" &
  _watch=$!
  while [ ! -s "$_ready" ] && kill -0 "$_watch" 2>/dev/null && [ "$_i" -lt 500 ]; do
    sleep 0.02
    _i=$((_i + 1))
  done
  if [ ! -s "$_ready" ] || ! IFS= read -r _RUN_CONTROL < "$_ready"; then
    _RUN_CONTROL=""
    if [ -n "${TALOS_DETACHED:-}" ]; then
      _talos_stop "control-unavailable check=private-home-and-pidfd-or-kqueue"
    fi
    _talos_hand admitted
    return 0
  fi
  export TALOS_LANE_STOP="$_RUN_CONTROL/stop"
  _talos_hand admitted
  if [ -n "${TALOS_DETACHED:-}" ]; then
    printf 'run_id=%s\n' "${_RUN_CONTROL##*/}"
    exec >/dev/null 2>&1
  fi
}

# _talos_control_stage <stage> <issue> [<text>] [<docs worktree>]: a checkpoint,
# before a stage, a wait or a merge. <text> holds pr=<N>, and issue=<N> when
# <issue> is 0.
_talos_control_stage() {
  local _w="" _HI _HP
  _HAND_TREE="${4:-}"
  [ -z "$_HAND_TREE" ] || [ ! "$_HAND_TREE" -ef "$(git rev-parse --show-toplevel 2>/dev/null)" ] || _HAND_TREE=""
  _talos_hand_ids "${3:-}"
  # A lane given up for the wait was clean, and can be another run's now.
  case "$1" in wait-* | ci | merge) [ -z "${_RUN_YIELDED:-}" ] || _w=clean ;; *) _w=unknown ;; esac
  case "${2:-0}" in 0) ;; *) _HI="$2" ;; esac
  [ -n "$_HI" ] || _HP=""
  _talos_hand "$1" "${_HI:-0}" "$_HP" "$_w"
  [ -n "${_RUN_CONTROL:-}" ] || return 0
  (umask 077; printf '%s %s\n' "$1" "${2:-0}" > "$_RUN_CONTROL/stage.tmp" &&
    mv -f "$_RUN_CONTROL/stage.tmp" "$_RUN_CONTROL/stage" &&
    printf '%s %s\n' "$1" "${2:-0}" >> "$_RUN_CONTROL/log") || :
}

# _talos_lane_end: the run's last exit hook, with a lane or without (#1309):
# retire the lane while the claim is still held, release it, then write the end
# to the handoff file. The image that goes on by exec only notes what it, or the
# hook before this one, saved or could not save: the next image cannot know.
_talos_lane_end() {
  : "${_TALOS_EXIT_STATUS:=$?}"   # its own trap, before the exit hooks exist
  if [ -n "${_TALOS_RUN_CONTINUES:-}" ]; then
    if [ -n "${_RUN_UNSUPPORTED:-}${_RUN_SAVE_FAILED:-}" ]; then _talos_hand "" "" "" unsaved
    elif [ "${_RUN_SAVED:-}" != "$_HAND_SAVED" ]; then _talos_hand ""; fi
    return 0
  fi
  local _left="${_RUN_REFILL_NEW:-}${_RUN_REFILL:-}" _wip _kept _HI _HP
  _left="${_left#,}"
  [ -z "${_left%,}" ] || echo "talos: lane refill not-started=${_left%,}" >&2
  _wip="$(_talos_hand_wip)"
  _talos_hand_last
  _kept="$(_talos_hand_kept "$_HI")"   # read here: the lane can be gone below
  _talos_lane_cleanup
  _talos_lane_release
  # An automatic lane that is still there was kept for what is in it.
  [ "$_wip" != clean ] || [ ! -f "${_TALOS_LANE_DIR:-}/.talos-lane-auto" ] || _wip=unknown
  _talos_hand_end "$_wip" "$_kept"
}

# _talos_lane_release: drop this run's claim (best effort, any number of times).
# A claim with this pid that it has to leave is named on stderr.
_talos_lane_release() {
  [ -n "${_TALOS_LANE_DIR:-}" ] || return 0
  python3 -I -c "$_TALOS_INUSE_PY$_TALOS_LANE_PY" release "$$" "$_TALOS_LANE_DIR" || :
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
# the lane while it goes. A lane, of either kind, that a stage is still writing in
# is left as it is (#1692).
_talos_lane_cleanup() {
  local lane="$_TALOS_LANE_DIR" _main _base _o _s _refs _r _why=""
  [ -n "$lane" ] && [ -d "$lane" ] || return 0
  if [ -n "$(_talos_stage_writer "$lane")" ]; then
    printf 'talos: lane kept why=in-use path=%s\n' "$lane" >&2
    return 0
  fi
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
  [ "$_state" != parked ] \
    || _HAND_PARK="$_TALOS_RUN_ISSUE:$_why:$(_talos_hand_kept "$_TALOS_RUN_ISSUE")"
  if [ -n "$_end" ]; then
    _RUN_SETTLED=1
    python3 -I -c "$_TALOS_REFILL_PY" "$_TALOS_OUT" || return 0
    echo "talos: lane refill issue=$_TALOS_RUN_ISSUE state=$_state why=$_why next=none" >&2
    _talos_emit stop "$_end"
    return 0
  fi
  if ! { _talos_ci_clean && _talos_lane_refill_pushed && _talos_lane_detach "$_TALOS_LANE_DIR" \
      && git -C "$_TALOS_LANE_DIR" checkout -q --detach "refs/remotes/origin/$(_talos_base_branch)" 2>/dev/null; }; then
    echo "talos: lane refill held issue=$_TALOS_RUN_ISSUE why=unfinished-work path=$_TALOS_LANE_DIR" >&2
    _HAND_PARK=""   # not left: the run ends on it
    return 0
  fi
  python3 -I -c "$_TALOS_REFILL_PY" "$_TALOS_OUT" || return 0
  echo "talos: lane refill issue=$_TALOS_RUN_ISSUE state=$_state why=$_why next=$_next" >&2
  _rest="${_rest#"$_next"}"
  _RUN_REFILL="${_rest:-,}" _RUN_REFILL_NEW="$_next" _RUN_MISS=""
  export TALOS_RUN_REFILL_NEW="$$:$_next"
  _talos_hand refill "$_next" "" clean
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
  _talos_control_stage ci "$_n" "pr=$_pr"
  _talos_ci_record park "$_pr" "$_n" "$_head" "$_gate" || _talos_stop scratch-unavailable
  # Own lease only: a held result can end here without it (_talos_ci_pause).
  _talos_lease release-own "$_n" >/dev/null 2>&1 || _talos_warn lease-release-failed "issue=$_n"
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

# The helpers below, up to _talos_run_ci_wait_now, read and set that function's
# locals: _pr _n _known _hold _t0 _slept _left.

# _talos_ci_left: in _left, the seconds of verify.ci_wait_s not used yet. The
# larger of the clock and the nominal sleeps counts, as in pr-checks-required --wait.
_talos_ci_left() {
  local _el=$((SECONDS - _t0))
  [ "$_slept" -le "$_el" ] || _el="$_slept"
  _left=$(($(cfg verify.ci_wait_s) - _el))
}

# _talos_ci_shield: with a result held, keep the PR's wait record from falling
# due, so no other run starts a second QA. It lapses by itself if this run dies.
_talos_ci_shield() {
  [ -z "$_hold" ] || _talos_ci_record park "$_pr" "$_n" "$_known" qa-pending || _talos_stop scratch-unavailable
}

# _talos_ci_slot: other runs' leases leave room under issues.max_parallel.
_talos_ci_slot() {
  local _leases
  _leases="$(_talos_lease_live_issues)"
  set -- ${_leases//,/ }
  [ "$#" -lt "$(cfg issues.max_parallel)" ]
}

# _talos_ci_reroute: what the wait was for has changed. Drop it, a held result
# included, and ask `next` again.
_talos_ci_reroute() {
  _talos_run_continue "$_max" "$((_iter - 1 + _RUN_STAGE_RAN))" "$_issue"
}

# _talos_ci_pause <seconds>: sleep without the lease, so that another lane can use
# the slot, then take the lease again under the cap. 1, without the lease: no slot
# came free in time. A stop request ends the run within a tick.
_talos_ci_pause() {
  local _s="$1" _w
  _talos_control_stage ci "$_n" "pr=$_pr"
  _talos_lane clear
  while :; do
    _talos_ci_shield
    _talos_lease release-own "$_n" >/dev/null 2>&1 || _talos_warn lease-release-failed "issue=$_n"
    while [ "$_s" -gt 0 ]; do
      _w="$_s"
      [ "$_w" -le 30 ] || _w=30   # a record is due after 60 s
      _talos_run_ticks "$_w" "" "" "" ci
      _slept=$((_slept + _w)) _s=$((_s - _w))
      _talos_ci_shield
    done
    if ! _talos_lease acquire "$_n" >/dev/null 2>&1; then
      [ -n "$_issue" ] || _talos_ci_reroute
      [ "${_RUN_ON_WAIT:-}" != retry ] || _talos_ci_retry "action=wait reason=lease" 60
      _talos_run_lease "$_n"   # names the wait and ends the run
    fi
    ! _talos_ci_slot || return 0
    _talos_lease release-own "$_n" >/dev/null 2>&1 || _talos_warn lease-release-failed "issue=$_n"
    [ -n "$_hold" ] || _talos_ci_retry "action=wait reason=cap" 60
    _talos_ci_left
    [ "$_left" -gt 0 ] || return 1
    _s="$_left"
    [ "$_s" -le 30 ] || _s=30
  done
}

# _talos_ci_recheck: after a sleep, the issue and the PR are still open and nobody
# blocked them, under the pinned policy. The head, the spec and the stamp are the
# callers' to check. The lease is confirmed after the reads, which take time: with
# it lost, what was read says nothing about what its new holder did.
_talos_ci_recheck() {
  local _state=0
  _run_policy_check
  _talos_run_quota_state "$_n" "$_pr" || _state=$?
  [ "$_state" -ne 2 ] || _talos_stop state-unavailable
  [ "$_state" -eq 0 ] && [ -z "$_QS_ILABELS$_QS_PLABELS" ] || _talos_ci_reroute
  _talos_lease renew "$_n" >/dev/null 2>&1 || _talos_ci_reroute
}

# _talos_run_ci_wait_now <pr> <issue> [<gate> [hold]]: read the checks under the
# lease; green or red returns, pending parks the PR. With `hold` the caller has a
# validated QA result in memory: pending is polled here for up to verify.ci_wait_s
# first (#1728). Never treat a transport failure as red CI or as evidence of a
# missing check, even on providers that return 2 for both: a run on one issue
# under --wait-retry reads again, five times in a row at most, then stops.
_talos_run_ci_wait_now() {
  local _pr="$1" _n="$2" _gate="${3:-qa}" _hold="${4:-}" _l _checks="" _known _sha _rc
  local _t0=$SECONDS _slept=0 _left=0 _polls=0 _unread=0 _said="" _step
  local -x TALOS_PASS_CACHE=""   # every read here is live, the recheck's too
  while :; do
    _talos_run_stop_check
    _talos_pr_head "$_pr" sha
    _known="$_OUT"
    if [ -n "$_hold" ] && [ "$_known" != "$TALOS_DISPATCH_SHA" ]; then
      [ "$_slept" -eq 0 ] || _talos_ci_reroute
      _run_fail head-moved
    fi
    [ -n "$_said" ] || _talos_emit wait "reason=ci pr=$_pr issue=$_n"
    _said=1
    _talos_cap _vcs pr-checks-required "$_pr"
    _rc="$_RC"
    _talos_run_stop_check
    case "$_rc:$_ERR" in
      0:* | 1:*"pr-checks-required: failed:"*)
        _RUN_MISS=""
        [ "$_slept" -eq 0 ] || _talos_ci_recheck
        _talos_pr_head "$_pr" sha
        if [ "$_OUT" != "$_known" ]; then
          [ "$_slept" -eq 0 ] || _talos_ci_reroute
          [ "${TALOS_STAGE_RESULTS:-}" != 1 ] || [ -z "${TALOS_DISPATCH_SHA:-}" ] || _run_fail head-moved
          _talos_stop head-unresolved
        fi
        if [ -f "$TALOS_CI_DIR/$_pr" ]; then
          _talos_ci_record clear "$_pr" "$_n" "$_known" || _talos_stop state-unavailable
        fi
        export TALOS_QA_CI_RC="$_rc"
        return 0 ;;
    esac
    _talos_ci_left
    if [ "$_rc" -ne 2 ] || [[ "$_ERR" = *"pr-checks-required: unread:"* ]]; then
      _RUN_MISS=""
      if [ -n "$_issue" ]; then
        _step=$((30 << _unread))
        [ -z "$_hold" ] || [ "$_step" -le "$_left" ] || _step="$_left"
        if [ "${_RUN_ON_WAIT:-}" = retry ] && [ "$_unread" -lt 5 ] && [ "$_step" -gt 0 ]; then
          _unread=$((_unread + 1))
          echo "wait-retry sleep=$_step reason=checks-unread attempt=$_unread pr=$_pr issue=$_n" >&2
          ! _talos_ci_pause "$_step" || continue
        fi
        _talos_stop state-unavailable
      fi
      _talos_emit warn "reason=checks-unread pr=$_pr issue=$_n"
    else
      _unread=0
      if [ -n "$_hold" ] && [ "$_left" -gt 0 ]; then
        # The steps of pr-checks-required --wait (#554).
        case "$_polls" in 0) _step=30 ;; 1) _step=60 ;; *) _step=120 ;; esac
        [ "$_step" -le "$_left" ] || _step="$_left"
        _polls=$((_polls + 1))
        ! _talos_ci_pause "$_step" || continue
      fi
      # The last read's last line names a check with no run at all, and the commit it
      # was looked for on (#1689). A read of this same wait that said otherwise
      # (pending, unread, another commit) starts the count again.
      _l="$(grep '^pr-checks-required: ' <<<"$_ERR" | tail -n 1)"
      case "$_l" in
        "pr-checks-required: missing: head="*" "?*)
          [ "$(grep -c '^pr-checks-required: pending or missing: ' <<<"$_ERR")" = "$(grep -cxF -- "$_l" <<<"$_ERR")" ] || _RUN_MISS=""
          _l="${_l#pr-checks-required: missing: head=}"
          _sha="${_l%% *}" _checks="${_l#* }"
          if [ "$_sha" = "$_known" ]; then _talos_run_missing "$_pr" "$_sha" "$_checks"; else _RUN_MISS=""; fi
          [ -z "$_known" ] || [ "$_sha" = "$_known" ] || _checks="" ;;
        *) _RUN_MISS="" ;;
      esac
    fi
    _talos_ci_park "$_pr" "$_n" "$_known" "$_gate" "action=wait reason=ci-pending pr=$_pr issue=$_n${_checks:+ checks=$_checks}"
  done
}

# _talos_run_qa_ci_pending <pr> <issue> (#1028): QA ended `FAIL: ci-pending`, a
# wait and not a defect, so no developer round and no attempt. The checks are
# read once: pending parks the PR (#1728), done dispatches QA again on the same
# head. A second ci-pending QA FAIL for the PR in this run records the wait, so a
# restarting CI cannot loop: a run on one issue ends, under --wait-retry too. Any
# other counts per head, goes on with the siblings (#1693), and ends on the wait
# once nothing else is left (pipeline-next.py ci_repeated).
_talos_run_qa_ci_pending() {
  local _pr="$1" _n="$2" _f="$_CFG_CACHE_DIR/qa-ci-pending.$1" _ended _key
  _talos_run_lease "$_n"
  if [ -z "$_issue" ]; then
    # The head QA judged: a later push is not a repeat.
    _ended="${TALOS_CI_REPEAT:-}" _key=" $_pr:$TALOS_DISPATCH_SHA"
    export TALOS_CI_REPEAT="$_ended$_key"
    case "$_ended " in
      *"$_key "*) _talos_ci_park "$_pr" "$_n" "$TALOS_DISPATCH_SHA" qa-pending "action=wait reason=ci-pending pr=$_pr issue=$_n" ;;
    esac
  elif [ -f "$_f" ]; then
    _talos_pr_head "$_pr" sha
    _talos_ci_record park "$_pr" "$_n" "$_OUT" qa-pending || _talos_stop scratch-unavailable
    _talos_lease_release "$_n"
    _talos_emit stop "action=wait reason=ci-pending pr=$_pr issue=$_n"
    _talos_end
  fi
  : > "$_f" || _talos_stop scratch-unavailable
  _talos_run_ci_wait_now "$_pr" "$_n" qa-pending
  _talos_run_dispatch "dispatch stage=qa pr=$_pr issue=$_n"
  _talos_lease_release "$_n"
}

# _run_qa_ci_pending <file>: 0 when QA's verdict line (the first line that opens
# with a verdict word) is `FAIL: ci-pending`, the fixed marker for a required
# check still pending at QA's wait budget (#1028). Prose elsewhere never counts.
_run_qa_ci_pending() {
  local _l
  _l="$(grep -m 1 -E '^[[:space:]]*(PASS|FAIL|RESTAMP_PASS|RESTAMP_FAIL):' "$1" 2>/dev/null)" || return 1
  [[ "$_l" =~ ^[[:space:]]*FAIL:[[:space:]]+ci-pending([[:space:]]|$) ]]
}
