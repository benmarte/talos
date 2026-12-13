"""talos-map.py -- the project map (#614): one self-contained HTML page per
repository, rendered by code from Talos's local records, plus the registry that
the served fleet view reads.

    git remote get-url origin | python3 -I talos-map.py --events <events.jsonl>
        --state <state.json> --home <TALOS_HOME> --provider <vcs.provider>
        --repo <vcs.repo> --azure-org <vcs.azure.org_url>
        --azure-project <vcs.azure.project> --scripts <scripts dir> [--titles <dir>]
        [--root <main checkout>] [--config <PIPELINE_CONFIG>]

The origin URL is read from stdin, never argv: it may carry a credential.

    python3 -I talos-map.py --home <TALOS_HOME> --forget <slug>

removes one entry from the registry (same lock) and prints `forgot=<slug>`;
exit 2 for an unknown slug. It reads nothing else.

Reads only local files: the events log, the state snapshot `talos.sh run`
writes from the collect it already fetched, and the title cache
pipeline-meta.sh keeps. No network, no provider call, no LLM. Writes
<home>/maps/<owner>-<name>.html and <home>/maps/index.json (the registry the
served fleet view reads), and prints `map=<path>`. The registry's
read-modify-write runs under an exclusive flock on <home>/maps/index.json.lock.

Every value from a record is HTML-escaped; the page has no script and no
external asset, and reloads itself with a meta refresh (#877). Stdlib only.
"""

import argparse
import contextlib
import datetime
import fcntl
import hashlib
import html
import json
import os
import re
import subprocess
import sys
import time
import urllib.parse

sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from talos_events import num
import talos_mission_control
import talos_ui

STEPS = ("validator", "pm", "dev", "review", "qa", "docs", "merge")
STEP_OF = {"validator": "validator", "pm": "pm", "developer": "dev", "reviewer": "review", "security": "review",
           "adversarial": "review", "qa": "qa", "docs": "docs"}
# The stage bar's segment class per state, and its one-line colour key.
STEP_CLASS = {"done": " d", "running": " r", "failed": " f", "redone": " x", "notreached": ""}
KEY = (("done", "done"), ("run", "running now"), ("fail", "failed"), ("redo", "redone after a failure"), ("todo", "not reached"))
ISO_TS = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ")
FAILING = {"FAIL", "CHANGES", "FINDINGS", "BLOCKED", "RESTAMP_FAIL"}
PASSING = {"PASS", "APPROVED", "CLEAR", "CONFIRMED"}
# Why an issue waits on a person: the tag, a fallback reason and the one step to take.
STOP_TAG = {"owner": "owner question", "epic": "epic · split proposed", "merge": "merge failed", "blocked": "blocked"}
STOP_WHY = {"merge": "every stage passed, but the merge did not complete"}
STOP_DO = {"owner": "answer on the issue", "epic": "approve or edit the split",
           "merge": "rerun the issue. Talos merges main in a fix round.",
           "blocked": "read the issue's latest comment, resolve what it names, then run again."}
# A stalled tag is the absence of a lane record, not knowledge of the work: the
# offline draw cannot tell a dead stage from one another lane finished (#1294).
STALE_NOTE = "data may be stale — run `talos.sh map --refresh`"
RELOAD_S = 30
MERGED_SHOWN = 8
ACTIVITY_SHOWN = 7
ACTIVITY_MAX = 60
TOP_SPEND = 5
RECENT_DAYS = 7
# A run entry the snapshot has not touched for this long is an ended run: a live
# run writes the snapshot at every pass and stage, and no stage takes this long.
RUN_STALE_AFTER = datetime.timedelta(hours=6)
STAGE_TIMEOUT_S = 6 * 3600  # a stage's timeout when the config sets none
EARLIEST = datetime.datetime.min.replace(tzinfo=datetime.timezone.utc)
LOCK_WAIT_S = 10            # how long a render waits for the registry's lock
REG_TEXT_MAX = 200          # a registry text field (title, why, next) is cut here
REG_NEEDS = 3               # the registry keeps this many Needs you rows


def pid_alive(pid):
    """Whether a process of that pid exists (a pid we may not signal does)."""
    if not isinstance(pid, int) or isinstance(pid, bool) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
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
        rec = read_state(os.path.join(lanes_dir, name)) if name.endswith(".json") else None
        if not rec or not num(rec.get("issue")) or not isinstance(rec.get("worktree"), str):
            continue
        seen = True
        recorded.add(rec["issue"])
        ts = parse_ts(rec.get("ts"))
        if ts and now - ts <= RUN_STALE_AFTER and pid_alive(rec.get("pid")):
            live.append(rec)
    live.sort(key=lambda r: r["worktree"])
    for i, rec in enumerate(live, 1):
        digits = re.search(r"(\d+)$", os.path.basename(rec["worktree"].rstrip("/")))
        rec["n"] = int(digits.group(1)) if digits else i
    return live, seen, recorded


def esc(v):
    return html.escape("" if v is None else str(v), quote=True)


def read_events(path):
    # A run_end line may carry no issue: it is still the end of a run.
    return [d for d in talos_mission_control.read_events(path) if num(d.get("issue")) or d.get("event") == "run_end"]


def read_state(path):
    try:
        with open(path) as f:
            d = json.load(f)
        return d if isinstance(d, dict) else None
    except (OSError, ValueError):
        return None


def parse_ts(ts):
    try:
        return datetime.datetime.strptime(str(ts)[:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc)
    except ValueError:
        return None


class Links:
    """The provider's link shapes. `issues` and `prs` are web bases: one URL for
    GitHub and GitLab; Azure DevOps keeps work items at the project and pull
    requests at the repository."""

    def __init__(self, provider, issues, prs):
        self.p = provider
        self.issues, self.prs = (b.rstrip("/") if re.match(r"https://[^\s\"'<>]+$", b or "") else "" for b in (issues, prs))

    def issue(self, n):
        if not self.issues:
            return ""
        if self.p == "gitlab":
            return "%s/-/issues/%d" % (self.issues, n)
        if self.p == "azure":
            return "%s/_workitems/edit/%d" % (self.issues, n)
        return "%s/issues/%d" % (self.issues, n)

    def pr(self, n):
        if not self.prs:
            return ""
        if self.p == "gitlab":
            return "%s/-/merge_requests/%d" % (self.prs, n)
        if self.p == "azure":
            return "%s/pullrequest/%d" % (self.prs, n)
        return "%s/pull/%d" % (self.prs, n)


def remote_parts(url):
    """(web host, path segments) of a git remote, https or ssh, with the
    credentials and a trailing .git dropped. An https port is the web host's;
    an ssh port is not."""
    url = re.sub(r"(\.git)?/*$", "", (url or "").strip())
    m = re.match(r"([A-Za-z][A-Za-z0-9+.-]*)://(?:[^/]*@)?([^/:@]+)(:\d+)?/(.+)$", url)
    if m:
        port = (m.group(3) or "") if m.group(1).lower() in ("http", "https") else ""
        return m.group(2) + port, [s for s in m.group(4).split("/") if s]
    m = re.match(r"(?:[^/@]*@)?([^/:@]+):(.+)$", url)
    return (m.group(1), [s for s in m.group(2).split("/") if s]) if m else ("", [])


def enc(s):
    return urllib.parse.quote(urllib.parse.unquote(s), safe="")


def locate(provider, repo, remote, az_org, az_project):
    """(slug, title key, Links). The slug names the page and its index entry;
    the title key is owner/name, as pipeline-meta.sh keys its cache."""
    host, segs = remote_parts(remote)
    named = [s for s in (repo or "").split("/") if s]
    key = "/".join(named if len(named) == 2 else segs[-2:])
    if provider == "azure":
        # <org URL>/<project>/_git/<repository>: the configuration's keys, else
        # the remote (https://<host>/<org>/<project>/_git/<repository>, or
        # ssh's v3/<org>/<project>/<repository>).
        org = project = name = ""
        if segs[:1] == ["v3"] and len(segs) == 4:
            org, project, name = "https://dev.azure.com/" + segs[1], segs[2], segs[3]
        elif "_git" in segs[1:-1]:
            i = segs.index("_git", 1)
            org, project, name = "/".join(["https://" + host] + segs[:i - 1]), segs[i - 1], segs[i + 1]
        org, project, name = (az_org or org).rstrip("/"), az_project or project, named[-1] if named else name
        if org and project and name:
            root = "%s/%s" % (org, enc(project))
            slug = "/".join(re.sub(r"[^A-Za-z0-9._-]", "-", urllib.parse.unquote(s))
                            for s in (re.sub(r"^https?://(dev\.azure\.com/)?", "", org), project, name))
            return slug, key, Links(provider, root, "%s/_git/%s" % (root, enc(name)))
    if provider in ("github", "github-api"):
        # The remote's host (GitHub Enterprise), as pipeline-meta.sh repo-url.
        base = "https://%s/%s" % (host or "github.com", key) if key else ""
        return key, key, Links(provider, base, base)
    # GitLab and the rest: the remote's whole path, subgroups included. An Azure
    # remote in no known shape gets a page with no links, never a guessed one.
    base = "https://%s/%s" % (host, "/".join(segs)) if host and segs and provider != "azure" else ""
    return "/".join(named if len(named) > 1 else segs), key, Links(provider, base, base)


def links_of(root, cfg):
    """The Links of a checkout, from its config answers (`cfg(key)`) and its
    origin remote: what `talos.sh map` passes this script for its own page."""
    try:
        done = subprocess.run(["git", "-C", root, "config", "--get", "remote.origin.url"], stdin=subprocess.DEVNULL,
                              capture_output=True, text=True, timeout=10)
        remote = done.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        remote = ""
    return locate(cfg("vcs.provider") or "github", cfg("vcs.repo"), remote,
                  cfg("vcs.azure.org_url"), cfg("vcs.azure.project"))[2]


def link(url, text):
    return '<a href="%s">%s</a>' % (esc(url), esc(text)) if url else esc(text)


title_of = talos_mission_control.title_of


def fmt_ts(ts):
    return ts.strftime("%Y-%m-%d %H:%M UTC")


def ago(ts, now):
    s = int((now - ts).total_seconds())
    if s < 60:
        return "just now"
    return "%d min ago" % (s // 60) if s < 3600 else ("%d h ago" % (s // 3600) if s < 86400 else "%d d ago" % (s // 86400))


def dur(seconds):
    m = max(0, int(seconds)) // 60
    return "<1 min" if m < 1 else ("%d min" % m if m < 60 else "%d h %d min" % (m // 60, m % 60))


def when(ts, now):
    """A moment on the page: the one timestamp format, then its relative age."""
    return "%s (%s)" % (fmt_ts(ts), ago(ts, now))


def scrub(text):
    """Any ISO timestamp left in a record's own text (an end line, a summary)
    is shown in the page's one format."""
    return ISO_TS.sub(lambda m: fmt_ts(parse_ts(m.group(0))) if parse_ts(m.group(0)) else m.group(0), text)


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


def steps(evs, opens):
    """(step, state) for the seven stages, from the issue's finishing events in
    order. A stage is done unless its verdict is a failing one (pm finishes with
    none). A failing review or QA verdict sends the work back: developer and the
    gates after it are no longer done. States: running (an open start), failed
    (its latest finishing event fails), redone (done now, after an earlier
    failure of its own or a reset by a gate), done, notreached."""
    done, failed, had = (dict.fromkeys(STEPS, False) for _ in range(3))
    for e in evs:
        role, v, ev = e.get("role"), e.get("verdict"), e.get("event")
        if ev == "merged":
            done["merge"] = True
            continue
        stage = STEP_OF.get(role) if ev == role else None
        if not stage:
            continue
        if v not in FAILING:
            done[stage], failed[stage] = True, False
            continue
        failed[stage] = had[stage] = True
        if stage in ("review", "qa"):
            for s in ("dev", "review", "qa"):
                had[s] = had[s] or done[s]
                done[s] = False
    running = {STEP_OF[r] for r in opens if r in STEP_OF}
    out = []
    for s in STEPS:
        st = "running" if s in running else "failed" if failed[s] else (("redone" if had[s] else "done") if done[s] else "notreached")
        out.append((s, st))
    return out


def steps_html(evs, opens, merge_failed=False):
    """The stage bar: seven segments, each with its state class and its name. A
    merge that failed after every gate passed has no event of its own, so the
    caller says so."""
    sts = steps(evs, opens)
    if merge_failed:
        sts[-1] = ("merge", "failed")
    return '<ol class="steps">%s</ol>' % "".join('<li class="s%s">%s</li>' % (STEP_CLASS[st], s) for s, st in sts)


def bar(tok, widest, px):
    """A token count with a small bar scaled to the widest count shown."""
    if tok is None:
        return "—"
    return '<span class="tok"><i style="width:%dpx"></i>%s</span>' % (
        max(1 if tok else 0, int(px * tok / widest)) if widest else 0, esc(fmt_tok(tok)))


def fmt_tok(t):
    return "%.2fM" % (t / 1e6) if t >= 1_000_000 else ("%dk" % round(t / 1000) if t >= 1000 else str(t))


def parse_stage_timeouts(text):
    """agents.roles.<role>.stage_timeout_s and agents.stage_timeout_s, as
    `<role>=<s>,...,default=<s>` (talos.sh): a stage open longer than its
    timeout has been ended by the agent's own wrapper, so it is not running."""
    timeouts = {}
    for part in text.split(","):
        k, _, v = part.partition("=")
        if k and re.fullmatch(r"[0-9]+", v) and int(v) >= 1:
            timeouts[k] = int(v)
    return timeouts


def sub_line(tag, *bits):
    return '<div class="sub">%s%s</div>' % (tag, " · ".join(b for b in bits if b))


class MapPage:
    """One repository's map page. `__init__` reads the records (the events log, the
    state snapshot and its collect, the live lanes); `judge` decides the state of
    each issue once; then one method per section renders it, and `render` puts the
    sections in their order."""

    def __init__(self, a, slug, title_key, links, provider, now):
        self.a, self.slug, self.title_key, self.links, self.provider, self.now = a, slug, title_key, links, provider, now
        # The header's profile control (#1339): the profile this project
        # resolves and every profile its merged config defines, from
        # `talos.sh map` (the loader's own answer, never worked out here).
        self.profile = str(getattr(a, "profile", "") or "").strip()
        self.profiles = [one for one in str(getattr(a, "profiles", "") or "").split(",") if one]
        every = read_events(a.events)
        self.events = [e for e in every if num(e.get("issue"))]
        self.run_end = max((t for t in (parse_ts(e.get("ts")) for e in every if e.get("event") == "run_end") if t), default=None)
        self.snap = talos_mission_control.read_snapshot(a.state)
        # The queue view: the collect of the run's last state read. An empty one (no
        # snapshot, or a run that ended before it read the state) is no queue view,
        # never an empty queue.
        snap = self.snap
        self.col = snap.get("collect") if isinstance(snap.get("collect"), dict) else {}
        self.run = snap.get("run") if isinstance(snap.get("run"), dict) else {}
        self.col_ts = parse_ts(snap.get("collect_ts")) if self.col else None
        self.timeouts = parse_stage_timeouts(a.stage_timeouts)
        self.lanes, self.lanes_seen, self.lane_issues = read_lanes(os.path.join(os.path.dirname(a.state), "lanes"), now)
        self.live_issues = {ln["issue"] for ln in self.lanes}
        # Priority tiers, from the snapshot's own map. The collect's covers the
        # queued and in-flight issues only: a merged issue is no longer in it.
        self.prio = snap.get("priority") if isinstance(snap.get("priority"), dict) else {}

    def missing_titles(self):
        """`talos.sh map --refresh` asks which issues the collect lists have no cached
        title, to decide whether one title list is worth a call. No page is written."""
        col, a = self.col, self.a
        listed = {n for key in ("queued", "inflight", "held") for n in col.get(key) or [] if num(n)}
        listed |= {p["issue"] for p in col.get("prs") or [] if isinstance(p, dict) and num(p.get("issue"))}
        listed |= {i[1] for i in col.get("blocked") or [] if isinstance(i, list) and len(i) == 2 and i[0] == "issue" and num(i[1])}
        listed |= {o["n"] for o in col.get("owners") or [] if isinstance(o, dict) and num(o.get("n"))}
        return sorted(n for n in listed if not title_of(a.titles, self.title_key, n))

    # ── what happened: merges, the queue, the stage of each issue ────────────

    def read_merges(self):
        """by_issue, merged, elsewhere, orphans and pr_of. Merges the provider reported
        (`talos.sh map --refresh`, #889), for work that ran elsewhere: a merge with a
        local `merged` event keeps its local row; any other merge of the last
        RECENT_DAYS is a "merged elsewhere" row, keyed by its issue or, with none
        known, by its PR."""
        by_issue = self.by_issue = {}
        for e in self.events:
            by_issue.setdefault(e["issue"], []).append(e)
        merged = self.merged = {n for n, evs in by_issue.items() if any(e.get("event") == "merged" for e in evs)}
        local_prs = {e["pr"] for evs in by_issue.values() for e in evs if e.get("event") == "merged" and num(e.get("pr"))}
        elsewhere, orphans = self.elsewhere, self.orphans = {}, {}
        snap = self.snap
        for p in snap.get("merged_remote") if isinstance(snap.get("merged_remote"), list) else []:
            at = parse_ts(p.get("mergedAt")) if isinstance(p, dict) else None
            if not at or not num(p.get("number")) or (self.now - at).days >= RECENT_DAYS or p["number"] in local_prs:
                continue
            row = {"pr": p["number"], "title": str(p.get("title") or ""), "at": at}
            if num(p.get("issue")):
                if p["issue"] not in merged and (p["issue"] not in elsewhere or at > elsewhere[p["issue"]]["at"]):
                    elsewhere[p["issue"]] = row
            else:
                orphans[p["number"]] = row
        merged |= set(elsewhere)
        pr_of = self.pr_of = {}
        for n, evs in by_issue.items():
            for e in evs:
                if num(e.get("pr")):
                    pr_of[n] = e["pr"]
        for p in self.col.get("prs") or []:
            if isinstance(p, dict) and num(p.get("issue")) and num(p.get("n")):
                pr_of[p["issue"]] = p["n"]
        for n, row in elsewhere.items():
            pr_of.setdefault(n, row["pr"])

    def read_queue(self):
        """The collect's queued, in-flight and blocked issues, and those with an open PR."""
        col = self.col
        self.queued = [n for n in col.get("queued") or [] if num(n)]
        self.inflight = [n for n in col.get("inflight") or [] if num(n)]
        self.pr_issues = [p.get("issue") for p in col.get("prs") or [] if isinstance(p, dict) and num(p.get("issue"))]
        self.blocked = set()
        for item in col.get("blocked") or []:
            if isinstance(item, list) and len(item) == 2 and num(item[1]):
                self.blocked.add(item[1] if item[0] != "PR" else next(
                    (p.get("issue") for p in col.get("prs") or [] if isinstance(p, dict) and p.get("n") == item[1]), item[1]))
        self.held = {n for n in col.get("held") or [] if num(n)}
        self.pr_stage = {p["issue"]: p.get("stage") for p in col.get("prs") or []
                         if isinstance(p, dict) and num(p.get("issue")) and isinstance(p.get("stage"), str)}

    def open_stage(self, evs, past_blocked=False):
        """(stage, start ts) of the issue's latest `stage_start` while it is open
        (no `stage_complete` and no role event of its own for that stage after
        it, no `blocked` after it unless `past_blocked`), else None."""
        start = next((i for i in range(len(evs) - 1, -1, -1) if evs[i].get("event") == "stage_start"), -1)
        if start < 0:
            return None
        stage = evs[start].get("stage")
        if open_starts(evs).get(stage, (-1,))[0] != start:
            return None
        if any((e.get("event") == "blocked" and not past_blocked)
               or (e.get("event") == "stage_complete" and e.get("role") == stage)
               for e in evs[start + 1:]):
            return None
        return stage, parse_ts(evs[start].get("ts"))

    def stalled_since(self, n, evs):
        """(stage, start) of an open stage that no lane record vouches for and
        that is older than its stage timeout (the role's, else the global one,
        else 6 h), or None. A lane record is its own word: the agent's wrapper
        ends it. A `blocked` after the start does not close it here: a fix round
        records one and the start is still unfinished (display only; whether the
        issue is running is `stage_running`)."""
        op = self.open_stage(evs, past_blocked=True)
        if not op or n in self.lane_issues or not op[1]:
            return None
        limit = self.timeouts.get(op[0]) or self.timeouts.get("default") or STAGE_TIMEOUT_S
        return op if (self.now - op[1]).total_seconds() > limit else None

    def running_now(self, n, evs):
        """The one rule every row and stage bar reads for what is running now:
        the open starts, none of them once the latest start is stalled."""
        return {} if self.stalled_since(n, evs) else open_starts(evs)

    def stage_running(self, n, evs):
        """A stage is going only while its latest `stage_start` is open and
        something vouches for it: its lane record when it has one (live by the
        `run_going` rule), else a start younger than its stage timeout, newer
        than the collect and than the last run's end (no collect: the start
        counts)."""
        op = self.open_stage(evs)
        if not op:
            return False
        if n in self.lane_issues:
            return n in self.live_issues
        began = op[1]
        return not began or not (self.stalled_since(n, evs) or (self.col_ts and began < self.col_ts)
                                 or (self.run_end and began < self.run_end))

    def judge_events(self):
        """The collect is a read at col_ts and the log goes on after it (`done` writes
        a stage's events after the pass read the state): an issue is judged by its
        events since then, all of them when there is no collect. Stuck means
        waiting on a person: a stage that ended BLOCKED:, or what the collect says
        (a gate's block, the attempt ceiling), or an unanswered owner question.
        A failing review or QA verdict only sends the work back to the developer:
        that is a fix round, In progress, and so is a stage that started after the
        last failing verdict."""
        col, col_ts, blocked, merged = self.col, self.col_ts, self.blocked, self.merged
        moved, running, rounds = self.moved, self.running, self.rounds = set(), set(), {}
        for n, evs in self.by_issue.items():
            rounds[n] = sum(1 for e in evs if e.get("event") == e.get("role") and e.get("verdict") in FAILING
                            and e.get("verdict") != "BLOCKED")
            if n in merged:
                continue
            if self.stage_running(n, evs):
                running.add(n)
                blocked.discard(n)
            late = [e for e in evs if not col or (col_ts and (parse_ts(e.get("ts")) or col_ts) >= col_ts)]
            if not late:
                continue
            moved.add(n)
            said = [e for e in late if e.get("event") not in ("stage_start", "stage_complete", "run_end", "hand_note", "finding_outcome", "usage")]
            if n in running:
                continue
            if said and is_blocked(said[-1]):
                blocked.add(n)
            elif said:
                blocked.discard(n)
        self.asks = {o["n"]: str(o.get("question") or "(question not readable)") for o in col.get("owners") or []
                     if isinstance(o, dict) and num(o.get("n")) and o.get("status") == "unanswered"}
        blocked |= set(self.asks) - merged
        # With a collect, the log alone no longer keeps an issue in flight (#878): an
        # issue a run closed or abandoned has events after an old collect and no
        # live label. It stays only while the collect lists it (the lists that name
        # an issue: `capped` names verbs), a live lane works it, or a stage runs.
        if col:
            listed = set(self.queued) | set(self.inflight) | set(self.pr_issues) | blocked | set(self.asks) | self.held
            moved &= listed | running | self.live_issues

    def judge(self):
        """Read the records into the state of each issue, and the issues the page shows."""
        self.read_merges()
        self.read_queue()
        self.judge_events()
        self.recent = set()
        for n in self.merged:
            ts = self.merged_at(n)
            if ts and (self.now - ts).days < RECENT_DAYS:
                self.recent.add(n)
        self.shown = sorted(set(self.queued) | set(self.inflight) | set(self.pr_issues) | self.blocked
                            | self.recent | self.moved | self.running)
        # The run state: the pill and the page header.
        self.counts = {"Done": 0, "In progress": 0, "Stuck": 0, "Not started": 0}
        for n in self.shown:
            self.counts[self.state(n)] += 1
        self.counts["Done"] += len(self.orphans)
        self.by_state = {s: [n for n in self.shown if self.state(n) == s] for s in self.counts}
        self.waiting = []
        for n in self.queued:
            if self.state(n) == "Not started" and n not in self.waiting:
                self.waiting.append(n)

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

    def tokens(self, n):
        """The issue's recorded tokens, or None when no event carried a number.

        Two rules. An issue merged elsewhere (no local `merged` event) counts only
        its `usage` events: they are the recorded cost of work done on this machine
        (#911), while its stage events are partial, stale ones from a run finished
        elsewhere. Any other issue counts every non-orchestrator event."""
        evs = [e for e in self.by_issue.get(n, []) if e.get("role") != "orchestrator"]
        if n in self.elsewhere:
            evs = [e for e in evs if e.get("event") == "usage"]
        vals = [num(e.get("tokens")) for e in evs]
        vals = [v for v in vals if v is not None]
        return sum(vals) if vals else None

    def stuck_reason(self, n):
        if n in self.asks:
            return self.asks[n].strip().splitlines()[0][:200] if self.asks[n].strip() else ""
        for e in reversed(self.by_issue.get(n, [])):
            if e.get("event") == "blocked" or e.get("verdict") in FAILING or is_blocked(e):
                return str(e.get("summary") or e.get("verdict") or "").splitlines()[0][:200] if (e.get("summary") or e.get("verdict")) else ""
        return ""

    # ── the header and the tiles ─────────────────────────────────────────────

    def header_html(self):
        now, run, lanes = self.now, self.run, self.lanes
        # A lane record is the word of a `talos.sh run` (#878); with none at all (a
        # session driven by `talos.sh next` writes none) the snapshot's run entry decides.
        self.going = bool(lanes) if self.lanes_seen else run_going(run, parse_ts(self.snap.get("ts")), now)
        if self.going:
            began = parse_ts(run.get("started"))
            pill = '<span class="pill live"><span class="dot"></span>Run going%s%s</span>' % (
                " · %d lanes" % len(lanes) if len(lanes) >= 2 else "",
                " · started %s ago" % dur((now - began).total_seconds()) if began else "")
        else:
            if run.get("end"):
                why = "last run ended: <code>%s</code>" % esc(str(run.get("end"))[:300])
            elif run.get("active"):
                why = "last run ended (no end line: it stopped without one)"
            else:
                why = "no run recorded"
            pill = '<span class="pill idle"><span class="dot"></span>Idle · %s</span>' % why
        # Order (#1339): brand, project switcher, title, run pill, tabs and the
        # profile control on the left; the updated meta and the theme switch
        # (last) on the right, where .meta's auto margin pushes them.
        deck = getattr(self, "deck", None)
        mark = talos_mission_control.mark
        lanes_chip = talos_mission_control.lanes_piece(
            len(deck.lanes()) if deck else len(lanes), deck.max_lanes() if deck else 4)
        # The literal <header> stays: the page's tests read the header block by
        # it. The contents wrapper is display:contents, so the flex layout of
        # header{...} is unchanged.
        return ('<header><div class="mc-contents" data-part="header">%s%s<h1>%s</h1>%s%s%s%s%s%s</div></header>' % (
            mark(talos_ui.brand_html(), "brand"), mark(self.switcher_html(), "switcher"),
            esc(self.slug), pill, mark(self.tabs_html(), "tabs"), mark(self.profile_html(), "profile"),
            talos_mission_control.meta_piece(when(now, now), RELOAD_S), lanes_chip,
            mark(talos_ui.theme_links(), "theme")))

    def profile_html(self):
        """The header's profile control (#1339), right after the tabs: the
        profile this project resolves and one plain form per profile, which
        the dashboard's /profile answers. Disabled while a run is going: the
        config guard stops that run on a config write (#1317). A page opened
        straight from disk has no server to answer the forms."""
        going = getattr(self, "going", False)
        reason = "A run is in flight; switch when it ends" if going else ""
        forms = "".join(
            '<form method="post" action="/profile"><input type="hidden" name="project" value="%s">'
            '<input type="hidden" name="profile" value="%s"><button type="submit" class="item" '
            'data-switch-profile="%s" aria-current="%s"%s><span class="nm">%s</span>%s</button></form>'
            % (esc(self.slug), esc(one), esc(one), "true" if one == self.profile else "false",
               " disabled" if going else "", esc(one),
               ' <span class="meta">in use</span>' if one == self.profile else "")
            for one in self.profiles)
        return ('<details class="dd profile-dd%s"><summary class="dd-btn"%s>Profile: %s'
                '<span class="caret"></span></summary><div class="ddp">%s%s</div></details>' % (
                    " disabled" if going else "", ' aria-disabled="true"' if going else "",
                    esc(self.profile or "none"),
                    '<div class="hint">%s</div>' % esc(reason) if going else "", forms))

    def tabs_html(self):
        """The header's two tabs (#1239), as on every page of the served
        dashboard: Dashboard (this page, under /map/) and Settings (this
        project's settings page). The map page runs no script and starts no
        server, but the one server `talos.sh ui` runs serves this very page
        under /map/ and the settings under /project/, so both are plain links
        into it (#1237). A page opened straight from disk has no server to
        answer those paths: `talos.sh ui` is how a map is meant to be read."""
        return talos_ui.tabs_html([
            ("dashboard", "Dashboard", "/map/" + page_name(self.registry(), self.slug), True, ""),
            ("settings", "Settings", "/project/" + urllib.parse.quote(self.slug), False, talos_ui.GEAR_SVG)])

    def registry(self):
        """The map registry, for the header switcher. Best effort: no registry,
        or an unreadable one, just means a switcher with only this project."""
        try:
            with open(os.path.join(self.a.home, "maps", "index.json"), encoding="utf-8") as f:
                reg = json.load(f)
            return reg if isinstance(reg, dict) else {}
        except Exception:
            return {}

    def switcher_html(self):
        """Project switcher (console redesign): a script-free details dropdown
        linking the sibling map pages; the fleet view `/` is its footer item. The
        fragment-based theme and the meta refresh keep the open/closed state
        simple: navigation reloads the page, which starts closed."""
        reg = self.registry()
        items = []
        for k, v in sorted(reg.items()):
            if not isinstance(v, dict):
                continue
            f = v.get("file", "")
            if not re.fullmatch(r"[A-Za-z0-9._-]+\.html", f):
                continue
            needs = v.get("needs") or []
            state = ("%d need you" % len(needs)) if needs else ""
            # title carries the whole slug: a long one wraps in the panel
            # (#1213), and the tooltip names the project even when it does.
            items.append('<a class="item%s" href="%s" title="%s"><span class="nm">%s</span><span class="meta">%s %s</span></a>'
                         % (" cur" if k == self.slug else "", esc(f), esc(k), esc(k),
                            esc(state), esc(v.get("line", ""))))
        if not any('class="item cur"' in s for s in items):
            items.insert(0, '<a class="item cur" href="#" title="%s"><span class="nm">%s</span><span class="meta">this page</span></a>'
                         % (esc(self.slug), esc(self.slug)))
        # "All projects" is the first entry, as in the served pages' switcher
        # (#1239); the global settings page is the panel's foot link.
        return ('<details class="dd"><summary class="dd-btn"><span class="nm">%s</span><span class="caret"></span></summary>'
                '<div class="ddp"><div class="hint">Switch project</div><a class="item" href="/" title="All projects">'
                '<span class="nm" style="font-family:var(--sans)">All projects</span>'
                '<span class="meta">Fleet view →</span></a><div class="sep"></div>%s'
                '<div class="sep"></div><div class="foot"><a href="/global">Global</a></div></div></details>'
                % (esc(self.slug), "".join(items)))

    def note_html(self):
        return "" if self.col else ('<p class="note">No run state yet: the queue, the next step and the owner questions '
                                    'appear after a <code>talos.sh run</code>. This page shows what the events log knows.</p>')

    def track_html(self):
        prio = self.prio
        tiers = []
        for label, val in (("p0", 0), ("p1", 1), ("p2", 2), ("unlabelled", None)):
            ns = [n for n in self.shown if (prio.get(str(n)) == val if val is not None else str(n) not in prio)]
            tiers.append((label, sum(1 for n in ns if self.state(n) == "Done"), len(ns)))
        current = next((label for label, done, total in tiers if done < total), None)

        def tier_html(label, done, total):
            here = label == current
            return ('<div class="tier">%s<span class="muted">%d of %d merged</span></div><div class="meter"><i style="width:%d%%"></i></div>'
                    % ('<span><b>%s</b><span class="here">you are here</span></span>' % esc(label) if here else "<b>%s</b>" % esc(label),
                       done, total, done * 100 // total))
        return "".join(tier_html(*t) for t in tiers if t[2])

    def tiles_html(self):
        stuck, flight = self.by_state["Stuck"], self.by_state["In progress"]
        return '<div class="kpis">%s</div>' % "".join((
            '<a class="kpi%s" href="#needs"><b>%d</b><span>needs you</span></a>' % (" alert" if stuck else "", len(stuck)),
            '<a class="kpi" href="#flight"><b>%d</b><span>in flight</span></a>' % len(flight),
            '<a class="kpi" href="#queue"><b>%d</b><span>queued</span></a>' % len(self.waiting),
            '<div class="kpi"><b>%d</b><span>merged · %d days</span></div>' % (self.counts["Done"], RECENT_DAYS),
            '<div class="kpi"><b>%s</b><span>tokens · %d days%s</span></div>' % (
                esc(fmt_tok(self.total) if self.recorded else "—"), RECENT_DAYS, "" if self.recorded else " · not recorded")))

    # ── the rows ─────────────────────────────────────────────────────────────

    def title_text(self, n):
        return title_of(self.a.titles, self.title_key, n) or self.elsewhere.get(n, {}).get("title") or "(title not cached)"

    def title_html(self, n):
        return esc(self.title_text(n))

    def head(self, n):
        return '<div class="t">%s %s</div>' % (link(self.links.issue(n), "#%d" % n), self.title_html(n))

    def tok_text(self, n):
        t = self.tokens(n)
        return "tokens —" if t is None else "%s tokens" % fmt_tok(t)

    def pr_text(self, n):
        pr = self.pr_of.get(n)
        if not pr:
            return ""
        return "PR " + link(self.links.pr(pr), "#%d" % pr) + (" · stage " + esc(self.pr_stage[n]) if self.pr_stage.get(n) else "")

    def last_line(self, n):
        for e in reversed(self.by_issue.get(n, [])):
            s = str(e.get("summary") or "").strip()
            if s:
                s = s.splitlines()[0]
                return s if len(s) <= 120 else s[:119] + "…"
        return ""

    def stop_kind(self, n):
        """Why a stuck issue waits, from what the map already reads. First match wins."""
        evs = self.by_issue.get(n, [])
        if n in self.asks:
            return "owner"
        stop = next((e for e in reversed(evs) if e.get("event") == "blocked" or is_blocked(e)), None)
        if stop and stop.get("role") in ("pm", "planner"):
            return "epic"
        sts = dict(steps(evs, open_starts(evs)))
        if all(sts[s] in ("done", "redone") for s in STEPS[:-1]) and sts["merge"] == "notreached":
            return "merge"
        return "blocked"

    def stuck_at(self, n):
        """When the issue stopped: its latest event, else the state read."""
        evs = self.by_issue.get(n, [])
        return (parse_ts(evs[-1].get("ts")) if evs else None) or self.col_ts

    def needs_entry(self, n):
        """A Needs you row for the registry: the text the page shows, not HTML."""
        kind = self.stop_kind(n)
        at = self.stuck_at(n)
        why = " ".join(self.asks[n].split()) if kind == "owner" else self.stuck_reason(n) or STOP_WHY.get(kind) or "waiting on a person"
        step = STOP_DO[kind] + ("." if kind in ("owner", "epic") else "")
        return {"issue": n, "title": self.title_text(n)[:REG_TEXT_MAX], "kind": STOP_TAG[kind],
                "since": at.strftime("%Y-%m-%dT%H:%M:%SZ") if at else "", "why": why[:REG_TEXT_MAX],
                "next": step[:REG_TEXT_MAX], "url": self.links.issue(n)}

    def needs_row(self, n):
        evs = self.by_issue.get(n, [])
        kind = self.stop_kind(n)
        at = self.stuck_at(n)
        tag = '<span class="tag stuck">%s</span>' % esc(STOP_TAG[kind] + (" · " + ago(at, self.now) if at else ""))
        body = self.head(n) + sub_line(tag, self.pr_text(n), esc(self.tok_text(n)))
        if kind == "owner":
            body += '<div class="ask"><b>Question:</b> %s</div>' % esc(self.asks[n])
        else:
            body += '<div class="why">%s</div>' % esc(self.stuck_reason(n) or STOP_WHY.get(kind) or "waiting on a person")
        step = link(self.links.issue(n), STOP_DO[kind]) + "." if kind in ("owner", "epic") else STOP_DO[kind]
        return '<div class="row"><div>%s<div class="do">To continue: %s</div></div>%s</div>' % (
            body, step, steps_html(evs, self.running_now(n, evs), kind == "merge"))

    def flight_row(self, n):
        evs = self.by_issue.get(n, [])
        op = self.running_now(n, evs)
        tag = ""
        stale = ""
        stalled = self.stalled_since(n, evs)
        if stalled:
            stage, since_at = stalled
            tag = '<span class="tag stalled">%s</span>' % esc("%s · stalled since %s" % (
                "QA" if stage == "qa" else stage, since_at.strftime("%Y-%m-%d")))
            stale = esc(STALE_NOTE)  # the offline draw cannot know how it ended (#1294)
        if op:
            stage, (_, ts) = max(op.items(), key=lambda kv: kv[1][0])
            began = parse_ts(ts)
            tag = '<span class="tag run">%s</span>' % esc(("QA" if stage == "qa" else stage)
                                                          + (" · running " + dur((self.now - began).total_seconds()) if began else ""))
        last = self.last_line(n)
        return '<div class="row"><div>%s%s%s</div>%s</div>' % (
            self.head(n), sub_line(tag, "fix round %d" % self.rounds[n] if self.rounds.get(n) else "", self.pr_text(n), esc(self.tok_text(n)), stale),
            '<div class="why">Last: %s</div>' % esc(last) if last else "", steps_html(evs, op))

    def queue_row(self, i, n):
        p = self.prio.get(str(n))
        chip = '<span class="pri p%d">p%d</span>' % (p, p) if num(p) is not None and p >= 0 else '<span class="pri">—</span>'
        return ('<tr><td class="nw muted">%d</td><td class="nw">%s</td><td>%s</td><td class="nw">%s</td><td class="hide-sm muted">%s</td></tr>'
                % (i, link(self.links.issue(n), "#%d" % n), self.title_html(n), chip,
                   "waiting on you · pipeline:needs-owner" if n in self.held else "next free lane"))

    def merged_row(self, kind, n, widest):
        now = self.now
        elsewhere_cell = '<span class="muted">merged elsewhere</span>'
        if kind == "pr":
            o = self.orphans[n]
            return ('<tr><td class="nw">—</td><td>%s</td><td class="nw hide-sm">%s</td><td class="nw hide-sm muted">%s</td><td class="nw num">%s</td></tr>'
                    % (esc(o["title"]) or "(no title)", link(self.links.pr(n), "#%d" % n), esc(ago(o["at"], now)), elsewhere_cell))
        pr, t, m = self.pr_of.get(n), self.tokens(n), self.merged_at(n)
        return ('<tr><td class="nw">%s</td><td>%s</td><td class="nw hide-sm">%s</td><td class="nw hide-sm muted">%s</td><td class="nw num">%s</td></tr>'
                % (link(self.links.issue(n), "#%d" % n), self.title_html(n), link(self.links.pr(pr), "#%d" % pr) if pr else "—",
                   esc(ago(m, now)) if m else "—", elsewhere_cell if n in self.elsewhere else bar(t, widest, 60)))

    # ── the main column ──────────────────────────────────────────────────────

    def needs_section(self):
        stuck = self.by_state["Stuck"]
        if not stuck:
            return ""
        return ('<section class="needs" id="needs"><h2>Needs you <span class="n">%d</span></h2>%s</section>'
                % (len(stuck), "".join(self.needs_row(n) for n in stuck)))

    def flight_section(self):
        flight = self.by_state["In progress"]
        key = "".join('<span><i style="background:var(--%s)"></i>%s</span>' % (c, w) for c, w in KEY)
        return ('<section id="flight"><h2>In flight <span class="n">%d</span></h2><div class="key">%s</div>%s</section>'
                % (len(flight), key, "".join(self.flight_row(n) for n in flight) or '<p class="muted">nothing in flight</p>'))

    def queue_section(self):
        if not self.waiting:
            return ""
        return ('<section id="queue"><h2>Queued <span class="n">%d</span></h2><table><tr><th>#</th><th>issue</th><th>title</th>'
                '<th>priority</th><th class="hide-sm">why it waits</th></tr>%s</table></section>'
                % (len(self.waiting), "".join(self.queue_row(i, n) for i, n in enumerate(self.waiting, 1))))

    def merged_section(self):
        if not (self.by_state["Done"] or self.orphans):
            return ""
        orphans = self.orphans
        # One list of rows, newest merge first: an issue's, or a PR's that closes no known issue.
        done = sorted([("issue", n) for n in self.by_state["Done"]] + [("pr", n) for n in orphans],
                      key=lambda r: (orphans[r[1]]["at"] if r[0] == "pr" else self.merged_at(r[1])) or self.now, reverse=True)
        widest = max([self.tokens(n) or 0 for kind, n in done if kind == "issue"] + [1])
        rows = [self.merged_row(kind, n, widest) for kind, n in done]
        more = ('<details><summary>Show %d more</summary><table>%s</table></details>' % (len(rows) - MERGED_SHOWN, "".join(rows[MERGED_SHOWN:]))
                if len(rows) > MERGED_SHOWN else "")
        return ('<section><h2>Merged · last %d days <span class="n">%d</span></h2><table><tr><th>issue</th><th>title</th>'
                '<th class="hide-sm">PR</th><th class="hide-sm">merged</th><th class="num">tokens</th></tr>%s</table>%s</section>'
                % (RECENT_DAYS, len(rows), "".join(rows[:MERGED_SHOWN]), more))

    def next_bar(self):
        """The next step, as `pipeline-next.py where` answers it for the collect.

        A scoped snapshot keeps the other issues' entries (#1038), so the collect
        can still name work the local events log records as merged (#1294): the
        dump handed to pipeline-next.py drops every prs entry whose issue is
        merged and those issues from queued and inflight. The Merged section
        reads pr_of/self.merged, not this copy, so a locally-merged PR stays
        listed there."""
        col, a = self.col, self.a
        if not col:
            return ""
        if self.merged:
            merged = self.merged
            col = dict(col)
            if isinstance(col.get("prs"), list):
                col["prs"] = [p for p in col["prs"]
                              if not (isinstance(p, dict) and num(p.get("issue")) in merged)]
            for key in ("queued", "inflight"):
                if isinstance(col.get(key), list):
                    col[key] = [n for n in col[key] if num(n) not in merged]
        nxt = ""
        tmp = "%s.collect.%d.json" % (a.state, os.getpid())
        try:
            with open(tmp, "w") as f:
                json.dump(col, f)
            p = subprocess.run([sys.executable, "-I", os.path.join(a.scripts, "pipeline-next.py"), "where", tmp],
                               stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=20)
            for ln in p.stdout.decode("utf-8", "replace").splitlines():
                if ln.startswith("next: "):
                    nxt = ln[6:]
        except Exception:
            pass
        finally:
            try:
                os.unlink(tmp)
            except OSError:
                pass
        return '<div class="next"><b>Next step</b> · %s%s</div>' % (
            esc(nxt or "unknown"), ' <span class="muted">(queue as of %s)</span>' % esc(when(self.col_ts, self.now)) if self.col_ts else "")

    # ── the aside ────────────────────────────────────────────────────────────

    def lanes_html(self):
        if not self.lanes:
            return ""

        def lane_row(ln):
            began = parse_ts(ln.get("stage_start"))
            what = " · ".join(b for b in (esc(ln.get("role") or ""), dur((self.now - began).total_seconds()) if began else "") if b)
            return '<li><span>lane %d · %s</span><span class="muted">%s</span></li>' % (
                ln["n"], link(self.links.issue(ln["issue"]), "#%d" % ln["issue"]), what)
        return ('<section id="lanes"><h2>Lanes <span class="n">%d</span></h2><ul class="lanes">%s</ul></section>'
                % (len(self.lanes), "".join(lane_row(ln) for ln in self.lanes)))

    def feed_items(self, since):
        """The activity entries since the last run started, oldest first."""
        now, feed = self.now, []
        for e in self.events:
            ts = parse_ts(e.get("ts"))
            if since and (not ts or ts < since):
                continue
            ev, v = e.get("event"), e.get("verdict")
            if ev == "merged":
                what = esc("merged" + (" PR #%d" % e["pr"] if num(e.get("pr")) else ""))
            elif ev == "blocked":
                what = '<span class="v-bad">blocked</span>: ' + esc(str(e.get("summary") or "")[:160])
            elif ev == e.get("role") and v:
                what = "%s %s" % (esc(e.get("role")), '<span class="%s">%s</span>' % (
                    "v-bad" if v in FAILING else "v-ok", esc(v)) if v in FAILING or v in PASSING else esc(v))
            else:
                continue
            old = bool(ts and ts.date() < now.date())
            feed.append('<li><time>%s</time><span>%s %s</span></li>' % (
                (fmt_ts(ts) if old else ts.strftime("%H:%M")) if ts else "—",
                link(self.links.issue(e["issue"]), "#%d" % e["issue"]), what))
        return feed

    def activity_html(self):
        """What changed since the last run started, newest first."""
        since = parse_ts(self.run.get("started") or "")
        feed = self.feed_items(since)[-ACTIVITY_MAX:][::-1]
        if not feed:
            return ""
        later = ('<details><summary>Show %d earlier</summary><ul class="feed">%s</ul></details>'
                 % (len(feed) - ACTIVITY_SHOWN, "".join(feed[ACTIVITY_SHOWN:])) if len(feed) > ACTIVITY_SHOWN else "")
        return '<section><h2>Activity · %s</h2><ul class="feed">%s</ul>%s</section>' % (
            "this run" if since else "latest", "".join(feed[:ACTIVITY_SHOWN]), later)

    def spend_html(self):
        """Spend: every issue the page shows, the five with the most tokens listed."""
        spent = [(n, self.tokens(n)) for n in self.shown if self.tokens(n)]
        self.total = sum(t for _, t in spent)
        # An unknown figure is never 0: with no token number on any shown issue the
        # tile and the registry say so (`usage` events from hand-driven subagents,
        # #911, carry tokens like a stage event does).
        self.recorded = any(self.tokens(n) is not None for n in self.shown)
        top = sorted(spent, key=lambda r: (-r[1], r[0]))[:TOP_SPEND]
        if not top:
            return ""
        return ('<section><h2>Top spend · %d days</h2><table>%s<tr class="total"><td class="muted">total</td>'
                '<td class="num"><b>%s</b></td></tr></table></section>' % (
                    RECENT_DAYS, "".join('<tr><td>%s</td><td class="num">%s</td></tr>'
                                         % (link(self.links.issue(n), "#%d" % n), bar(t, top[0][1], 120)) for n, t in top),
                    esc(fmt_tok(self.total))))

    def aside_html(self):
        track = self.track_html()
        return "".join((self.lanes_html(), self.activity_html(),
                        '<section><h2>Priority track</h2>%s</section>' % track if track else "", self.spend_html()))

    # ── the page and the registry facts ──────────────────────────────────────

    def render(self):
        """The page body: header, the Mission Control deck (#1359), note, tiles,
        next step, the main column and the aside."""
        self.deck = talos_mission_control.Deck(
            self.a.home, self.now, only=self.slug,
            roots={self.slug: self.a.root or self.a.repo or os.getcwd()},
            events=self.a.events, state=os.path.dirname(self.a.state),
            config_sh=os.path.join(self.a.scripts, "pipeline-config.sh") if self.a.scripts else None,
            links=lambda p: self.links, titles=self.a.titles or "")
        header, note = self.header_html(), self.note_html()
        column = "".join((self.needs_section(), self.flight_section(), self.queue_section(), self.merged_section()))
        nxt_bar = self.next_bar()
        aside = self.aside_html()
        tiles = self.tiles_html()  # after the aside: it reads the spend the aside computed
        return "".join([header, self.deck.dashboard_parts(), '<div class="mc-below">', note, tiles, nxt_bar,
                        '<div class="grid"><main>', column, "</main><aside>", aside, "</aside></div></div>"])

    def facts(self):
        """What a card, or a redraw from outside the checkout, needs (#903): the
        page's own numbers and rows as data, the same facts the run pill and the
        Lanes panel read."""
        a, lanes = self.a, self.lanes
        newest = max(lanes, key=lambda ln: parse_ts(ln.get("stage_start")) or EARLIEST, default=None)
        facts = {"provider": "github" if self.provider == "github-api" else self.provider,
                 "tiles": {"needs": len(self.by_state["Stuck"]), "in_flight": len(self.by_state["In progress"]),
                           "queued": len(self.waiting), "merged_7d": self.counts["Done"],
                           "tokens_7d": self.total if self.recorded else None},
                 "needs": [self.needs_entry(n) for n in self.by_state["Stuck"][:REG_NEEDS]],
                 "run": {"going": bool(self.going), "lanes": len(lanes)},
                 "state_read": self.col_ts.strftime("%Y-%m-%dT%H:%M:%SZ") if self.col_ts else None}
        if newest:
            facts["run"].update({"issue": newest["issue"], "role": str(newest.get("role") or ""),
                                 "stage_since": newest.get("stage_start")})
        if a.root:
            facts["root"] = a.root
        if a.config and os.path.isfile(a.config):
            facts["config"] = a.config if os.path.isabs(a.config) else os.path.abspath(a.config)
        return facts


def page_name(reg, slug):
    """The file name of slug's map page under <home>/maps. A page keeps the name
    the registry gives it. A new one is named by the slug with "/" as "-", plus
    a hash of the slug when another repository already has that name (a-b/c and
    a/b-c). The header's Dashboard tab links the same name (#1239)."""
    fname = (reg.get(slug) or {}).get("file") if isinstance(reg.get(slug), dict) else None
    if not isinstance(fname, str) or not re.fullmatch(r"[A-Za-z0-9._-]+\.html", fname):
        fname = slug.replace("/", "-") + ".html"
        if any(isinstance(v, dict) and v.get("file") == fname for k, v in reg.items() if k != slug):
            fname = "%s-%s.html" % (fname[:-5], hashlib.sha1(slug.encode("utf-8")).hexdigest()[:8])
    return fname


def publish(page, body, facts):
    """Write the page and update the registry under <home>/maps. The registry is
    the list of every repository rendered under this home, and the served fleet
    view (`/` of `talos.sh ui`) renders it (#1237): no index page is written.
    Two renders, or a render and `map --forget`, each read it, change it and
    write it back: the lock makes that one step, so neither loses the other's
    entry."""
    a, slug, now, counts = page.a, page.slug, page.now, page.counts
    maps = os.path.join(a.home, "maps")
    os.makedirs(maps, exist_ok=True)
    reg_path = os.path.join(maps, "index.json")
    with registry_lock(os.path.join(maps, "index.json.lock")) as locked:
        reg = read_state(reg_path) or {}
        fname = page_name(reg, slug)
        path = os.path.join(maps, fname)
        write(path, doc("Talos map: " + slug, scrub(body), refresh=True))
        if locked:
            reg[slug] = dict(facts, file=fname, updated=now.strftime("%Y-%m-%dT%H:%M:%SZ"),
                             line="%d merged · %d in flight · %d stuck · %d not started"
                                  % (counts["Done"], counts["In progress"], counts["Stuck"], counts["Not started"]))
            write(reg_path, json.dumps(reg, indent=1, sort_keys=True))
        drop_legacy_index(maps)
    if not locked:
        sys.stderr.write("talos-map: registry busy, not updated (no lock within %d s)\n" % LOCK_WAIT_S)
    print("map=" + path)


def main(argv):
    ap = argparse.ArgumentParser()
    for k in ("events", "state", "home", "provider", "repo", "azure-org", "azure-project", "scripts", "titles", "stage-timeouts",
              "root", "config", "profile", "profiles"):
        ap.add_argument("--" + k, default="")
    ap.add_argument("--missing-titles", action="store_true")
    ap.add_argument("--forget", default=None)
    a = ap.parse_args(argv)
    if a.forget is not None:
        return forget(a.home, a.forget)
    remote = "" if sys.stdin.isatty() else sys.stdin.readline()
    provider = (a.provider or "github").lower()
    slug, title_key, links = locate(provider, a.repo, remote, a.azure_org, a.azure_project)
    if not re.fullmatch(r"[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+", slug):
        sys.stderr.write("talos-map: no repository slug\n")
        return 1
    # TALOS_NOW (unix seconds) pins the clock, as it does in talos.sh: tests only.
    pinned = os.environ.get("TALOS_NOW", "")
    now = (datetime.datetime.fromtimestamp(int(pinned), datetime.timezone.utc) if pinned.isdigit()
           else datetime.datetime.now(datetime.timezone.utc))
    page = MapPage(a, slug, title_key, links, provider, now)
    if a.missing_titles:
        for n in page.missing_titles():
            print(n)
        return 0
    page.judge()
    body = page.render()
    publish(page, body, page.facts())
    return 0


def drop_legacy_index(maps):
    """Remove <maps>/index.html, the fleet page Talos wrote until #1237. The
    fleet view is served from the registry instead, so a copy left by an older
    version would only go stale; nothing else writes or reads that name."""
    try:
        os.unlink(os.path.join(maps, "index.html"))
    except FileNotFoundError:
        pass
    except OSError as error:  # a home we may not clean: the page is still not used
        sys.stderr.write("talos-map: could not remove index.html (%s)\n" % type(error).__name__)


def forget(home, slug):
    """`map --forget <slug>` (#904): drop one entry from the registry, under the
    registry's lock. It deletes no page, no events and
    nothing in a repository, and needs only the home. An unknown slug is 2."""
    maps = os.path.join(home, "maps")
    if not os.path.isdir(maps):
        sys.stderr.write("talos-map: unknown project\n")
        return 2
    reg_path = os.path.join(maps, "index.json")
    with registry_lock(os.path.join(maps, "index.json.lock")) as locked:
        if not locked:
            sys.stderr.write("talos-map: registry busy, nothing forgotten (no lock within %d s)\n" % LOCK_WAIT_S)
            return 1
        reg = read_state(reg_path) or {}
        if slug not in reg:
            sys.stderr.write("talos-map: unknown project\n")
            return 2
        del reg[slug]
        write(reg_path, json.dumps(reg, indent=1, sort_keys=True))
        drop_legacy_index(maps)
    print("forgot=" + slug)
    return 0


def write(path, text):
    # A name of this render's own: two at once never share a half-written file.
    tmp = "%s.%d.tmp" % (path, os.getpid())
    with open(tmp, "w", encoding="utf-8") as f:
        f.write(text)
    os.replace(tmp, path)


@contextlib.contextmanager
def registry_lock(path, wait=LOCK_WAIT_S):
    """Hold an exclusive flock on `path` (created if need be) for the block;
    yields whether it was taken within `wait` seconds. A lock that cannot be
    taken or opened yields False: the caller skips what the lock protects."""
    try:
        fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
    except OSError:
        yield False
        return
    try:
        end = time.monotonic() + wait
        held = False
        while not held:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                held = True
            except OSError:
                if time.monotonic() >= end:
                    break
                time.sleep(0.05)
        yield held
    finally:
        os.close(fd)   # closing the descriptor releases the lock


# The design system lives in talos_ui.MAP_CSS (shared with the settings page,
# one token block, no drift). The dark theme applies under prefers-color-scheme
# unless the embedder pins data-theme="light", under data-theme="dark", and via
# the #ui-dark fragment (the map page has no scripts; the fragment survives the
# meta refresh).
CSS = talos_ui.MAP_CSS + talos_mission_control.MC_CSS


def doc(title, body, refresh=False):
    """One page. A map page reloads itself: a meta refresh is no script, so the
    policy below still holds."""
    return ('<!doctype html><html lang="en"><head><meta charset="utf-8">'
            '<meta name="viewport" content="width=device-width,initial-scale=1">'
            + ('<meta http-equiv="refresh" content="%d">' % RELOAD_S if refresh else "") +
            '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src \'unsafe-inline\'">'
            '<title>%s</title><style>%s</style></head><body><div class="wrap">%s</div></body></html>\n' % (esc(title), CSS, body))


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except Exception as e:  # never a traceback on the driver's output
        sys.stderr.write("talos-map: %s\n" % type(e).__name__)
        sys.exit(1)
