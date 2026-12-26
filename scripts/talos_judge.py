"""talos_judge.py -- what state each issue of one checkout is in.

The one set of rules the project page (talos-map.py) and the Mission Control
deck (talos_mission_control.py, #1359) both read, so the two halves of one page
cannot disagree about what is blocked, running, merged or on its third round.

A `Judge` reads the records a run already left behind: the events log, the
state snapshot with its collect, and the lane records. Nothing here writes,
runs a command or touches the network. Stdlib only.
"""

import functools
import hashlib
import io
import json
import os
import re
import threading
from collections import OrderedDict, namedtuple
from datetime import datetime, timedelta, timezone

import talos_events
from talos_events import num

FAILING = {"FAIL", "CHANGES", "FINDINGS", "BLOCKED", "RESTAMP_FAIL"}
# A verdict's meaning at its gate. A re-stamp repeats the gate on a new head, a
# developer's pass is its PR, and a validator that closes an issue did its job.
PASS_VERDICTS = frozenset(("PASS", "APPROVED", "CLEAR", "CONFIRMED", "RESTAMP_PASS", "PR_OPENED",
                           "ALREADY_FIXED", "DUPLICATE"))
# The gates whose failing verdict sends a PR back to the developer.
PR_GATES = frozenset(("qa", "reviewer", "security", "adversarial"))
WEEK = 7  # the days every "7 days" figure covers: today and the six before it
# Discard older snapshot entries unless live run control corroborates the lane.
RUN_STALE_AFTER = timedelta(hours=6)
CI_REASONS = frozenset(("ci", "ci-pending"))
# The stops that mean a run could not start or a guard could not read the state:
# {reason: (what happened, what to do)}. Fixed words only: a stop line's detail
# may name a path or a provider's answer. Any other reason is not judged here.
RUN_FAILURES = {
    "state-unavailable": ("Guard stopped: state unavailable", "Check provider access with talos.sh doctor, then run again."),
    "config-unreadable": ("Failed startup: settings unreadable", "Fix the project's settings file, then run again."),
    "config-invalid": ("Failed startup: settings invalid", "Fix the project's settings, then run again."),
    "scratch-unavailable": ("Guard stopped: no scratch space", "Check the temporary folder's space and permissions, then run again."),
    "scripts-missing": ("Failed startup: Talos scripts missing", "Install Talos again, then run again."),
    "python-missing": ("Failed startup: python3 missing", "Install python3, then run again."),
    "control-unavailable": ("Failed startup: run control unavailable", "Check the Talos home folder's permissions, then run again."),
    "identity-unavailable": ("Guard stopped: identity unavailable", "Check the configured bot identity, then run again."),
}
_RUN_STOP = re.compile(r"stop (?:action=wait )?reason=([a-z][a-z0-9-]*)(?: |$)")


def read_json(path, default):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError):
        return default


# A served dashboard outlives any checkout. Bound retention by both log bytes
# and row count (many tiny objects can occupy far more than their source).
_LOG_BYTES = 64 * 1024 * 1024
_Log = namedtuple("_Log", "stamp digest events")
_logs = OrderedDict()
_logs_lock = threading.Lock()
_read_locks = [threading.Lock() for _ in range(32)]


def _stamp(st):
    return st.st_dev, st.st_ino, st.st_size, st.st_mtime_ns, st.st_ctime_ns


def _page_events(lines):
    # The pages read scalar fields only. A malformed list or mapping reads as
    # absent rather than breaking a lookup or a whole page.
    return tuple({k: v for k, v in one.items() if not isinstance(v, (dict, list))}
                 for one in talos_events.iter_events(lines))


def _load_events(path):
    stamp = _stamp(os.stat(path))
    with _logs_lock:
        old = _logs.get(path)
        if old and stamp == old.stamp:
            _logs.move_to_end(path)
            return old.events
    with open(path, "rb") as f:
        # Anchor the read to the opened inode and its current EOF. An append
        # after this point belongs to the next render, not half of this one.
        st = os.fstat(f.fileno())
        if st.st_size > _LOG_BYTES:
            return _page_events(io.TextIOWrapper(f, encoding="utf-8", errors="replace"))
        data = f.read(st.st_size)
    stamp = _stamp(st)
    offset, prefix = 0, ()
    # Growth alone is not evidence of append: copytruncate can regrow beyond
    # the old EOF between polls. Verify the entire prefix before reusing it.
    # A final line lacking a newline can still change meaning, so reparse it.
    if old and old.digest and stamp[:2] == old.stamp[:2] and len(data) > old.stamp[2]:
        size = old.stamp[2]
        digest = hashlib.sha256(memoryview(data)[:size])
        if digest.digest() == old.digest:
            offset, prefix = size, old.events
            digest.update(memoryview(data)[size:])
    if not offset:
        digest = hashlib.sha256(data)
    with io.TextIOWrapper(io.BytesIO(data), encoding="utf-8", errors="replace") as lines:
        lines.seek(offset)
        events = prefix + _page_events(lines)
    if len(data) == st.st_size:
        with _logs_lock:
            _logs[path] = _Log(stamp, digest.digest() if data.endswith(b"\n") else None, events)
            _logs.move_to_end(path)
            while len(_logs) > 32 or sum(max(log.stamp[2], len(log.events) * 512)
                                         for log in _logs.values()) > _LOG_BYTES:
                _logs.popitem(last=False)
    return events


def read_events(path, snapshots=None):
    """One read-only sequence per log per draw, including projects sharing a
    log. Separate draws may reuse parsed records but never the clock or Judge."""
    if not path:
        return ()
    path = os.fspath(path)
    if not os.path.isabs(path):
        path = os.path.join(os.getcwd(), path)
    # Serialize simultaneous reads of the same log, not the whole fleet.
    with _read_locks[hash(path) % len(_read_locks)]:
        if snapshots is not None and path in snapshots:
            return snapshots[path]
        try:
            events = _load_events(path)
        except OSError:
            with _logs_lock:
                _logs.pop(path, None)
            events = ()
        if snapshots is not None:
            snapshots[path] = events
        return events


def read_snapshot(path):
    """The state.json snapshot, with the shapes the pages iterate: `run` a
    mapping, `collect` a mapping of lists. Anything else reads as not there."""
    snap = read_json(path, {})
    if not isinstance(snap, dict):
        return {}
    if not isinstance(snap.get("run"), dict):
        snap.pop("run", None)
    if "collect" in snap:
        found = snap["collect"] if isinstance(snap["collect"], dict) else {}
        snap["collect"] = {k: v for k, v in found.items()
                           if isinstance(v, list) or k not in ("blocked", "queued", "prs", "inflight", "held", "owners")}
    return snap


def parse_ts(value):
    """A record's time, or None. A page reads each one many times: cached."""
    return _parse_ts(value) if isinstance(value, str) else None


@functools.lru_cache(maxsize=65536)
def _parse_ts(value):
    try:
        return datetime.strptime(value[:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)
    except ValueError:
        return None


def in_week(ts, now):
    """Whether a moment is inside the last seven calendar days (UTC), today
    included: the window of every 7-day figure and of its daily bars."""
    return bool(ts) and (now.date() - ts.date()).days < WEEK


def pid_alive(pid):
    """Whether a process of that pid exists (a pid we may not signal does)."""
    if not isinstance(pid, int) or isinstance(pid, bool) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except (ProcessLookupError, OverflowError):
        return False
    except OSError:
        return True
    return True


def run_going(run, snap_ts, now):
    """A run entry says `active`; it is going only while its pid is alive (when
    the snapshot recorded one) and the snapshot is fresh."""
    if not run.get("active"):
        return False
    if "pid" in run and run["pid"] is not None and not pid_alive(run["pid"]):
        return False
    return not (snap_ts and now - snap_ts > RUN_STALE_AFTER)


def read_lanes(lanes_dir, now):
    """(live lanes, whether any record was readable, the issues with a record of
    any kind, live or not). Each `talos.sh run` keeps
    one record in <state dir>/lanes/, keyed by its worktree (#878). A lane is
    live by the `run_going` rule: its pid is alive and the record is fresh. An
    unreadable record is ignored. Each live lane gains `n`: the digits ending
    its worktree's directory name, else its 1-based place by worktree path."""
    try:
        names = sorted(os.listdir(lanes_dir))
    except OSError:
        return [], False, set()
    live, seen, recorded = [], False, set()
    for name in names:
        rec = read_json(os.path.join(lanes_dir, name), None) if name.endswith(".json") else None
        if not isinstance(rec, dict) or not num(rec.get("issue")) or not isinstance(rec.get("worktree"), str):
            continue
        seen = True
        recorded.add(rec["issue"])
        ts = parse_ts(rec.get("ts"))
        if ts and now - ts <= RUN_STALE_AFTER and pid_alive(rec.get("pid")):
            # These presentation flags come only from the explicit local
            # overlay, never from an ordinary lane (including on remote pages).
            rec.pop("participating", None)
            rec.pop("visiting", None)
            live.append(rec)
    _number_lanes(live)
    return live, seen, recorded


def _number_lanes(live):
    live.sort(key=lambda r: r["worktree"])
    for i, rec in enumerate(live, 1):
        digits = re.search(r"(\d+)$", os.path.basename(rec["worktree"].rstrip("/")))
        rec["n"] = int(digits.group(1)) if digits and len(digits.group(1)) <= 9 else i


def open_starts(evs):
    """stage -> (index, ts) of the stage's latest `stage_start` that has no later
    event of its own with `event` equal to that stage: the stage running now.
    The rule talos-status.sh uses for its running stage."""
    start, fin = {}, {}
    for i, e in enumerate(evs):
        ev, role = e.get("event"), e.get("role")
        if ev == "stage_start" and isinstance(e.get("stage"), str):
            start[e["stage"]] = (i, e.get("ts"))
        elif ev and ev == role and role != "orchestrator":
            fin[role] = i
    return {s: v for s, v in start.items() if v[0] > fin.get(s, -1)}


def is_blocked(e):
    """A BLOCKED verdict, or a role's own event whose summary opens with
    `BLOCKED:` or `**BLOCKED:` (the PM stage of an epic says so only there)."""
    if e.get("verdict") == "BLOCKED":
        return True
    s = str(e.get("summary") or "").lstrip()
    return bool(e.get("event") and e.get("event") == e.get("role") and s.startswith(("BLOCKED:", "**BLOCKED:")))


def default_stage_timeout(role):
    return 21600 if role == "developer" else 7200


def parse_stage_timeouts(text):
    """agents.roles.<role>.stage_timeout_s and agents.stage_timeout_s, as
    `<role>=<s>,...,default=<s>` (talos.sh): a stage open longer than its
    timeout has been ended by the agent's own wrapper, so it is not running."""
    timeouts = {}
    for part in text.split(","):
        k, _, v = part.partition("=")
        if k and re.fullmatch(r"[0-9]+", v):
            timeouts[k] = int(v)
    return timeouts


def is_verdict(event, roles=PR_GATES):
    """A role's own verdict event, not the `stage_complete` beside it, whose
    PASS only says the command ended."""
    return event.get("role") in roles and event.get("event") != "stage_complete" and bool(event.get("verdict"))


def fix_attempts(events, building=False):
    """(total, stage, count) of one issue: how often its PR went back to the
    developer, the gate that sent it back last, and the rounds running at that
    gate, as the `talos:attempt` marker counts them. Gates that fail the same
    head are one round; a gate that fails again read a new head, whoever pushed
    it. A QA FAIL is a round once the developer or a review gate followed it: one
    that waits for CI is followed by another QA run instead. `building` says the developer is
    at work now, on a round no event records yet."""
    total, last, count, failed, qa = 0, "", 0, set(), False

    def sent_back(stage):
        nonlocal total, last, count
        total, count, last = total + 1, count + 1 if stage == last else 1, stage

    for e in events:
        verdict = str(e.get("verdict") or "")
        if is_verdict(e, ("developer",)):
            if qa and not failed:
                sent_back("qa")
            failed, qa = set(), False
        elif is_verdict(e, ("qa",)):
            qa = verdict == "FAIL"
        elif is_verdict(e) and verdict in ("CHANGES", "FINDINGS"):
            if qa and not failed:
                sent_back("qa")
            qa = False
            if not failed or e["role"] in failed:
                sent_back(e["role"])
                failed = set()
            failed.add(e["role"])
    if building and qa and not failed:
        sent_back("qa")
    return total, last, count


def open_blocks(events, listed=None, since=None):
    """{issue: (why, when, hard, stage)} of the issues that wait on a person. With a
    collect, `listed` is its blocked issues and `since` its time: the log goes
    on from there. The other gates go on after one blocks, so a later stage
    alone lifts nothing: a merge or a close does, and so does the developer, or
    the stage that blocked, starting or passing again. A block no stage's verdict
    led to (a failed merge) is the run's own: any stage it starts next ends it. `hard` is False for a
    failing review or QA verdict, which a run still going answers by itself."""
    out, said, failed, by = {}, {}, {}, {}

    def read_state():
        for issue in [n for n in out if n not in listed]:
            del out[issue]
        for issue in listed:
            why, when, _, stage = said.get(issue, ("", None, True, ""))
            out[issue] = (why, when, True, stage)

    # Lanes write the log side by side: what came before the state read is told
    # by its time, not by its place in the file.
    def in_order():
        late = []
        for e in events:
            if since and (parse_ts(e.get("ts")) or since) >= since:
                late.append(e)
            else:
                yield e
        if listed is not None:
            read_state()
        yield from late

    for e in in_order():
        issue, kind = e.get("issue"), e.get("event")
        if not num(issue):
            continue
        if kind in ("blocked", "budget-blocked"):
            if failed.get(issue) != "closed":
                held, stage = out.get(issue), failed.pop(issue, None)
                hard = kind != "blocked" or stage is None or bool(held and held[2])
                by[issue] = stage or (by.get(issue) if held else None)
                said[issue] = out[issue] = (str(e.get("summary") or kind), parse_ts(e.get("ts")), hard, by[issue] or "")
        elif kind in ("merged", "issue-closed"):
            out.pop(issue, None)
        elif is_blocked(e):
            said[issue] = out[issue] = (str(e.get("summary") or e.get("verdict")), parse_ts(e.get("ts")), True, e.get("role"))
            failed[issue] = by[issue] = e.get("role")
        elif kind == "stage_start" or (kind != "stage_complete" and kind == e.get("role")):
            stage, verdict = e.get("stage") if kind == "stage_start" else kind, str(e.get("verdict") or "")
            if failed.get(issue) == "closed":
                del failed[issue]  # reopened
            if kind != "stage_start" and verdict and verdict not in PASS_VERDICTS:
                failed[issue] = stage
            elif verdict in ("ALREADY_FIXED", "DUPLICATE"):
                failed[issue] = "closed"  # by the validator; its block event asks for nothing
                out.pop(issue, None)
            elif stage == "developer" or by.get(issue) in (None, stage):
                out.pop(issue, None)
    return out


_Activity = namedtuple("_Activity", "starts stalled running")


class Judge:
    """One checkout's issues, judged once: `read_records`, then `judge`."""

    def read_records(self, events, snap, lanes_dir, timeouts, now):
        """`events` is the whole log (read_events), `snap` the snapshot
        (read_snapshot), `timeouts` the stage timeouts in seconds, by role."""
        self.now, self.snap, self.timeouts = now, snap, timeouts
        self.events = [e for e in events if num(e.get("issue"))]
        # A run_end line may carry no issue: it is still the end of a run.
        self.run_end = max((t for t in (parse_ts(e.get("ts")) for e in events if e.get("event") == "run_end") if t), default=None)
        # The queue view: the collect of the run's last state read. An empty one (no
        # snapshot, or a run that ended before it read the state) is no queue view,
        # never an empty queue.
        self.col = snap.get("collect") if isinstance(snap.get("collect"), dict) else {}
        self.run = snap.get("run") if isinstance(snap.get("run"), dict) else {}
        self.col_ts = parse_ts(snap.get("collect_ts")) if self.col else None
        self.lanes, self.lanes_seen, self.lane_issues = read_lanes(lanes_dir, now)
        self.live_issues = {ln["issue"] for ln in self.lanes}
        self.participating = {}
        self._activity = {}
        self._attempts = {}

    def include_lanes(self, shared):
        """Local dashboards only, before judge(). A linked worktree already
        read through the common dir is the same lane, not another dispatch."""
        local = {rec["worktree"]: rec for rec in self.lanes}
        extra = {}
        for rec in shared:
            here = local.get(rec["worktree"])
            if here is not None:
                if all(here.get(k) == rec[k] for k in ("pid", "ts", "issue", "role")):
                    here.update((k, rec[k]) for k in ("profile", "runner", "pr") if k in rec)
                    here["participating"] = True
                    self.participating[rec["issue"]] = rec
                continue
            # A lane past RUN_STALE_AFTER left self.lanes, but its local record
            # still says the issue's figures are this checkout's.
            aged = self.now - parse_ts(rec["ts"]) > RUN_STALE_AFTER
            extra[rec["worktree"]] = dict(rec, visiting=not (aged and rec["issue"] in self.lane_issues), participating=True)
            self.participating[rec["issue"]] = rec
        if extra:
            self.lanes.extend(extra.values())
            _number_lanes(self.lanes)
            self.lanes_seen = True
            self.live_issues.update(r["issue"] for r in extra.values())
            self.lane_issues.update(self.live_issues)

    def read_merges(self):
        """by_issue, merged, elsewhere, orphans and pr_of. Merges the provider reported
        (`talos.sh map --refresh`, #889), for work that ran elsewhere: a merge with a
        local `merged` event keeps its local row; any other merge of the last
        WEEK days is a "merged elsewhere" row, keyed by its issue or, with none
        known, by its PR."""
        by_issue = self.by_issue = {}
        pr_of = self.pr_of = {}
        merged = self.merged = set()
        local_prs = set()
        for e in self.events:
            n = e["issue"]
            if n not in by_issue:
                by_issue[n] = []
            by_issue[n].append(e)
            pr = num(e.get("pr"))
            if pr:
                pr_of[n] = pr
            if e.get("event") == "merged":
                merged.add(n)
                if pr:
                    local_prs.add(pr)
        elsewhere, orphans = self.elsewhere, self.orphans = {}, {}
        snap = self.snap
        for p in snap.get("merged_remote") if isinstance(snap.get("merged_remote"), list) else []:
            at = parse_ts(p.get("mergedAt")) if isinstance(p, dict) else None
            if not at or not num(p.get("number")) or not in_week(at, self.now) or p["number"] in local_prs:
                continue
            row = {"pr": p["number"], "title": str(p.get("title") or ""), "at": at}
            if num(p.get("issue")):
                if p["issue"] not in merged and (p["issue"] not in elsewhere or at > elsewhere[p["issue"]]["at"]):
                    elsewhere[p["issue"]] = row
            else:
                orphans[p["number"]] = row
        merged |= set(elsewhere)
        for p in self.col.get("prs") or []:
            if isinstance(p, dict) and num(p.get("issue")) and num(p.get("n")):
                pr_of[p["issue"]] = p["n"]
        for n, row in elsewhere.items():
            pr_of.setdefault(n, row["pr"])
        for issue, lane in self.participating.items():
            if lane.get("pr"):
                pr_of[issue] = lane["pr"]

    def read_queue(self):
        """The collect's queued, in-flight and blocked issues, and those with an open PR."""
        col = self.col
        self.queued = [n for n in col.get("queued") or [] if num(n)]
        self.inflight = {n for n in col.get("inflight") or [] if num(n)}
        self.pr_issues = {p["issue"] for p in col.get("prs") or [] if isinstance(p, dict) and num(p.get("issue"))}
        self.blocked = set()
        for item in col.get("blocked") or []:
            if isinstance(item, list) and len(item) == 2 and num(item[1]):
                self.blocked.add(item[1] if item[0] != "PR" else next(
                    (p.get("issue") for p in col.get("prs") or [] if isinstance(p, dict) and p.get("n") == item[1] and num(p.get("issue"))), item[1]))
        self.held = {n for n in col.get("held") or [] if num(n)}
        self.pr_stage = {p["issue"]: p.get("stage") for p in col.get("prs") or []
                         if isinstance(p, dict) and num(p.get("issue")) and isinstance(p.get("stage"), str)}

    def _stage_activity(self, n, evs):
        if n not in self._activity:
            self._activity[n] = self._read_activity(n, evs)
        return self._activity[n]

    def _read_activity(self, n, evs):
        """Stage bars show every open start; only the latest can keep an issue
        in flight. A block stops the latter but does not hide a stalled fix
        round. A lane vouches for its own pid."""
        starts = open_starts(evs)
        lane = self.participating.get(n)
        if lane:
            starts[lane["role"]] = (len(evs), lane["stage_start"])
            return _Activity(starts, None, True)
        if not starts:
            return _Activity(starts, None, False)
        i = next(i for i in range(len(evs) - 1, -1, -1) if evs[i].get("event") == "stage_start")
        stage = evs[i].get("stage")
        if starts.get(stage, (-1,))[0] != i:
            return _Activity(starts, None, False)
        blocked = False
        for j in range(i + 1, len(evs)):
            event = evs[j]
            if event.get("event") == "stage_complete" and event.get("role") == stage:
                return _Activity(starts, None, False)
            if event.get("event") == "blocked":
                blocked = True
        if n in self.lane_issues:
            return _Activity(starts, None, not blocked and n in self.live_issues)
        began = parse_ts(evs[i].get("ts"))
        if began:
            limit = self.timeouts.get(stage, self.timeouts.get("default", default_stage_timeout(stage)))
            if limit and (self.now - began).total_seconds() > limit:
                return _Activity({}, (stage, began), False)
            if (self.col_ts and began < self.col_ts) or (self.run_end and began < self.run_end):
                return _Activity(starts, None, False)
        return _Activity(starts, None, not blocked)

    def stalled_since(self, n, evs):
        return self._stage_activity(n, evs).stalled

    def running_now(self, n, evs):
        return self._stage_activity(n, evs).starts

    def judge_events(self):
        """The collect is a read at col_ts and the log goes on after it (`done` writes
        a stage's events after the pass read the state): an issue is judged by its
        events since then, all of them when there is no collect. Stuck means
        waiting on a person: what `open_blocks` leaves open, or an unanswered
        owner question. A failing review or QA verdict only sends the work back to
        the developer while a run is there to take it: that is a fix round, In
        progress, and so is a stage that is running now."""
        col, col_ts, merged = self.col, self.col_ts, self.merged
        moved, running, rounds = self.moved, self.running, self.rounds = set(), set(), {}
        self.blocks = open_blocks(self.events, self.blocked if col else None, col_ts)
        for n, evs in self.by_issue.items():
            rounds[n] = self.attempts(n)[0]
            if n in merged:
                continue
            if self._stage_activity(n, evs).running:
                running.add(n)
            if any(not col or (col_ts and (parse_ts(e.get("ts")) or col_ts) >= col_ts) for e in evs):
                moved.add(n)
        running.update(n for n in self.participating if n not in merged)
        going = self.run_is_going()
        blocked = self.blocked = {n for n, (_, _, hard, _) in self.blocks.items() if n not in running and n not in merged
                                  and (hard or not (n in self.live_issues if self.lanes_seen else going))}
        self.asks = {o["n"]: str(o.get("question") or "(question not readable)") for o in col.get("owners") or []
                     if isinstance(o, dict) and num(o.get("n")) and o.get("status") == "unanswered"}
        blocked |= set(self.asks) - merged
        # With a collect, the log alone no longer keeps an issue in flight (#878): an
        # issue a run closed or abandoned has events after an old collect and no
        # live label. It stays only while the collect lists it (the lists that name
        # an issue: `capped` names verbs), a live lane works it, or a stage runs.
        if col:
            listed = set(self.queued) | self.inflight | self.pr_issues | blocked | self.held
            moved &= listed | running | self.live_issues

    def merges(self):
        """[(when, issue or None)] of every merge the records know: an issue
        once, at its newest, and a PR no issue is known for."""
        found = [(self.merged_at(n), n) for n in sorted(self.merged)] + [(row["at"], None) for row in self.orphans.values()]
        return [one for one in found if one[0]]

    def places(self):
        """{issue: stage} of the issues in flight or stuck: its live lane's role,
        else the stage running now, else the stage that blocked it, else what the
        collect says of its PR, else the last stage it reached. "merge" is a PR
        whose gates are done; "" is an issue no record places."""
        out = {ln["issue"]: str(ln.get("role") or "") for ln in self.lanes}
        for n in self.by_state["In progress"] + self.by_state["Stuck"]:
            evs = self.by_issue.get(n, [])
            running = self.running_now(n, evs) if n in self.running else {}
            stage = self.pr_stage.get(n, "")
            if stage in ("merge", "ready", "ci", "human-merge"):
                stage = "merge"
            elif stage in ("", "blocked", "unverified"):
                stage = next((e["role"] for e in reversed(evs) if e.get("role") and e.get("event") == e["role"]), "")
            if n in self.blocked and self.blocks.get(n, ("",) * 4)[3]:
                stage = self.blocks[n][3]
            if running:
                stage = max(running.items(), key=lambda kv: kv[1][0])[0]
            out[n] = out.get(n) or stage
        return out

    def run_is_going(self):
        """A lane record is the word of a `talos.sh run` (#878); with none at all (a
        session driven by `talos.sh next` writes none) the snapshot's run entry decides."""
        return bool(self.lanes) if self.lanes_seen else run_going(self.run, parse_ts(self.snap.get("ts")), self.now)

    def attempts(self, n):
        """fix_attempts() of an issue, the round its developer is in included."""
        if n not in self._attempts:
            evs = self.by_issue.get(n, ())
            building = any(ln["issue"] == n and ln.get("role") == "developer" for ln in self.lanes)
            self._attempts[n] = fix_attempts(evs, building or "developer" in self.running_now(n, evs))
        return self._attempts[n]

    def judge(self):
        """Read the records into the state of each issue, and the issues the page shows."""
        self.read_merges()
        self.read_queue()
        self.judge_events()
        self.recent = set()
        for n in self.merged:
            if in_week(self.merged_at(n), self.now):
                self.recent.add(n)
        self.shown = sorted(set(self.queued) | self.inflight | self.pr_issues | self.blocked
                            | self.recent | self.moved | self.running)
        # The run state: the pill and the page header.
        self.by_state = {"Done": [], "In progress": [], "Stuck": [], "Not started": []}
        for n in self.shown:
            self.by_state[self.state(n)].append(n)
        self.counts = {s: len(issues) for s, issues in self.by_state.items()}
        self.counts["Done"] += len(self.orphans)
        waiting = set(self.by_state["Not started"])
        self.waiting = list(dict.fromkeys(n for n in self.queued if n in waiting))
        self.ci_waits = {n for n in self.by_state["In progress"] if self._waits_for_ci(n)}

    def _waits_for_ci(self, n):
        """Whether the newest record of an issue nobody works on says its PR waits
        for CI: its own event after the state read, else the state read. An old
        record says nothing about CI now."""
        if n in self.live_issues or n in self.running:
            return False
        waits, at = self.pr_stage.get(n) == "ci", self.col_ts
        for e in reversed(self.by_issue.get(n, ())):
            kind, ci = e.get("event"), e.get("reason") in CI_REASONS
            if kind == "stage_start" or (kind and kind != "orchestrator" and kind == e.get("role")) or (kind == "run_end" and ci):
                ts = parse_ts(e.get("ts"))
                if ts and (not at or ts > at):
                    waits, at = ci, ts
                break
        return bool(waits and at and self.now - at <= RUN_STALE_AFTER)

    def run_failure(self):
        """The RUN_FAILURES reason the last run ended with, "" for none: not while a
        run is going, nor once the state was read again after that run ended."""
        end = self.run.get("end")
        found = _RUN_STOP.match(end) if isinstance(end, str) and not self.run.get("active") else None
        if not found or found.group(1) not in RUN_FAILURES or self.run_is_going():
            return ""
        began = parse_ts(self.run.get("started"))
        if began and self.run_end and self.col_ts and began <= self.run_end < self.col_ts:
            return ""
        return found.group(1)

    def state(self, n):
        if n in self.merged:
            return "Done"
        if n in self.blocked:
            return "Stuck"
        if n in self.inflight or n in self.pr_issues or n in self.moved or n in self.running:
            return "In progress"
        return "Not started"

    def merged_at(self, n):
        """When the issue merged: its local `merged` event, else the provider's time."""
        local = parse_ts(next((e.get("ts") for e in reversed(self.by_issue.get(n, [])) if e.get("event") == "merged"), ""))
        return local or (self.elsewhere[n]["at"] if n in self.elsewhere else None)

    def stuck_reason(self, n):
        if n in self.asks:
            return self.asks[n].strip().splitlines()[0][:200] if self.asks[n].strip() else ""
        for e in reversed(self.by_issue.get(n, [])):
            if e.get("event") == "blocked" or e.get("verdict") in FAILING or is_blocked(e):
                return str(e.get("summary") or e.get("verdict") or "").splitlines()[0][:200] if (e.get("summary") or e.get("verdict")) else ""
        return ""

    def stuck_at(self, n):
        """When the issue stopped: its block, else its latest event, else the state read."""
        if self.blocks.get(n, ("", None))[1] and n not in self.asks:
            return self.blocks[n][1]
        evs = self.by_issue.get(n, [])
        return (parse_ts(evs[-1].get("ts")) if evs else None) or self.col_ts
