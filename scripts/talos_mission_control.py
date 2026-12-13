#!/usr/bin/env python3
"""talos_mission_control.py -- the Mission Control deck (#1359).

One renderer for the three pages the redesign covers: the Fleet view (`/`), a
project's Dashboard (its map page) and the Settings page. Every panel is a
`data-part` section so a test can find it, and every figure is a `data-*`
attribute with its value, so a test can compare it with a number worked out by
hand instead of scraping prose.

It only reads what Talos already writes:
  events.jsonl, state.json, the lane records, the map registry,
  pipeline-config.sh --show, the observer result files.

No new data is collected here: the helpers below sum, group and average the
records the run already produced. A panel tied to an unmerged feature (#1341,
#1352, #1354, #1355, #1356) reads that feature's data when it is present and
falls back as the design says when it is not.
"""

import html
import json
import os
import re
import subprocess
import sys
from datetime import datetime, timedelta, timezone

HERE = os.path.dirname(os.path.abspath(__file__))

# The built-in flow, used when a project declares none (pipeline-next.py's
# FLOW_DEFAULT, kept in step by the "no declaration draws the default" test).
DEFAULT_FLOW = ("validator", "planner", "pm", "threat", "developer",
                "qa", "docs", "reviewer", "security", "adversarial")
DASHBOARD_EXCLUDED = frozenset(("projects", "add-project", "config-files"))
PASS_VERDICTS = frozenset(("PASS", "APPROVED", "CLEAR", "CONFIRMED"))
FIX_VERDICTS = frozenset(("CHANGES", "FINDINGS"))
BLOCK_VERDICTS = frozenset(("BLOCKED", "FAIL"))
# The event kinds the ticker names, and the colour each one gets.
TICKER_KINDS = ("merged", "pr-opened", "blocked", "budget-blocked", "run_end", "scorer")
KIND_CLASS = {"merged": "mint", "pr-opened": "cyan", "blocked": "pink",
              "budget-blocked": "pink", "run_end": "violet", "scorer": "violet"}
RECENT_DAYS = 30
VERDICT_CELLS = 14
# agents.roles.<role>.effort is an enum, not a number: the meter lights 1-4 bars.
EFFORT_BARS = {"low": 1, "medium": 2, "high": 3, "max": 4}


def esc(value):
    return html.escape("" if value is None else str(value), quote=True)


def now_utc():
    """The clock the pages read. TALOS_NOW (unix seconds) pins it, as it does
    in talos.sh and talos-map.py: tests only."""
    pinned = os.environ.get("TALOS_NOW", "")
    if pinned.isdigit():
        return datetime.fromtimestamp(int(pinned), timezone.utc)
    return datetime.now(timezone.utc)


def mark(markup, name):
    """`markup`'s first tag carrying data-piece="name". Inserted after the
    attributes it already has, so a caller's literal class string still
    matches."""
    end = markup.find(">")
    if end < 0:
        return markup
    return markup[:end] + ' data-piece="%s"' % name + markup[end:]


def meta_piece(updated, reload_s=30):
    """The updated meta as the pages always wrote it (a literal
    `<span class="meta">updated`), inside its data-piece wrapper."""
    return ('<span data-piece="meta"><span class="meta">updated %s \u00b7 reloads every %d s</span></span>'
            % (esc(updated), reload_s))


def lanes_piece(lanes, max_lanes):
    return ('<span class="livepill" data-piece="lanes-live"><i></i>%d / %d lanes live</span>'
            % (lanes, max_lanes or 4))


def header_extras(deck, reload_s=30):
    """The header pieces the deck adds before the theme switch: the updated
    meta and the N / M lanes-live chip."""
    return (meta_piece(deck.now.strftime("%d %b %H:%M"), reload_s)
            + lanes_piece(len(deck.lanes()), deck.max_lanes()))


def mask_url(value):
    """A URL's user info removed, as the settings page shows an endpoint: the
    deck never prints a credential the loader holds."""
    return re.sub(r"(://)[^/?]*@", r"\1", str(value or ""))


def num(value):
    return isinstance(value, int) and not isinstance(value, bool)


def read_json(path, default):
    try:
        with open(path, encoding="utf-8") as f:
            found = json.load(f)
        return found
    except (OSError, ValueError):
        return default


def read_events(path):
    """The events log as dicts, oldest first. A line that is not an object is
    skipped, never fatal: a half-written line must not blank the page."""
    out = []
    try:
        with open(path, encoding="utf-8") as f:
            for line in f:
                line = line.strip()
                if not line:
                    continue
                try:
                    one = json.loads(line)
                except ValueError:
                    continue
                if isinstance(one, dict):
                    out.append(one)
    except OSError:
        pass
    return out


def parse_ts(value):
    if not isinstance(value, str):
        return None
    try:
        return datetime.strptime(value[:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)
    except ValueError:
        return None


def ago(when, now):
    if not when:
        return "never"
    seconds = max(0, int((now - when).total_seconds()))
    if seconds < 60:
        return "%ds" % seconds
    if seconds < 3600:
        return "%dm" % (seconds // 60)
    if seconds < 86400:
        return "%dh" % (seconds // 3600)
    return "%dd" % (seconds // 86400)


def short_count(value):
    value = value or 0
    if value < 1000:
        return str(value)
    for size, suffix in ((1000000000, "B"), (1000000, "M"), (1000, "K")):
        if value >= size:
            shown = value / float(size)
            return ("%d%s" if shown >= 10 or shown == int(shown) else "%.1f%s") % (shown, suffix)
    return str(value)


def git_state_dir(root):
    """<git common dir>/talos for a checkout: .git may be a directory, or a file
    naming a gitdir with a commondir (a linked worktree, a submodule)."""
    dotgit = os.path.join(root, ".git")
    if os.path.isfile(dotgit):
        try:
            with open(dotgit, encoding="utf-8") as f:
                found = re.match(r"gitdir:\s*(.+)", f.read().strip())
        except OSError:
            found = None
        if found:
            gitdir = found.group(1).strip()
            if not os.path.isabs(gitdir):
                gitdir = os.path.normpath(os.path.join(root, gitdir))
            commondir = os.path.join(gitdir, "commondir")
            if os.path.isfile(commondir):
                try:
                    with open(commondir, encoding="utf-8") as f:
                        common = f.read().strip()
                except OSError:
                    common = ""
                if common:
                    gitdir = common if os.path.isabs(common) else os.path.normpath(os.path.join(gitdir, common))
            return os.path.join(gitdir, "talos")
    return os.path.join(dotgit, "talos")


def registry(home):
    found = read_json(os.path.join(home, "maps", "index.json"), {})
    return {k: v for k, v in found.items() if isinstance(v, dict)} if isinstance(found, dict) else {}


def run_lines(argv, cwd, env=None):
    try:
        done = subprocess.run(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        return []
    if done.returncode:
        return []
    return done.stdout.decode("utf-8", "replace").splitlines()


def show_map(root, config_sh=None):
    """`pipeline-config.sh --show`'s every line as {key: (value, layer)}: the
    default layer kept, so a panel can show a default and name it."""
    config_sh = config_sh or os.path.join(HERE, "pipeline-config.sh")
    out = {}
    for line in run_lines(["bash", config_sh, "--show"], root):
        fields = line.split("\t")
        if len(fields) == 3:
            out[fields[0]] = (fields[1], fields[2])
    return out


def flow_of(root, next_py=None, show=None):
    """(stages, when) of the project's resolved flow (#1354). Falls back to the
    built-in default when the flow cannot be resolved (an old install, an
    invalid declaration): the page still draws a pipeline."""
    next_py = next_py or os.path.join(HERE, "pipeline-next.py")
    stages, when = [], {}
    for line in run_lines([sys.executable, "-I", next_py, "flow"], root):
        if line.startswith("stages="):
            stages = [s for s in line[len("stages="):].split(",") if s]
        elif line.startswith("when="):
            body = line[len("when="):]
            stage, _, cond = body.partition("=")
            if stage:
                when[stage] = [c for c in cond.split("+") if c]
    if not stages:
        stages = list(DEFAULT_FLOW)
        if show is not None:
            declared = (show.get("pipeline.stages") or ("", ""))[0]
            if declared:
                kept = [s for s in re.split(r"[\s,]+", declared) if s]
                if kept:
                    stages = kept
    return stages, when


def state_value(project, key, default=None):
    value = (project.show.get(key) or (None, "default"))[0]
    if value is None or value == "":
        return default
    return value


def as_int(value, default=0):
    try:
        return int(str(value).strip())
    except (TypeError, ValueError):
        return default


def state_dir_of(root):
    return git_state_dir(root)


# ── one project's records ────────────────────────────────────────────────────

# A run entry or lane record untouched for this long is an ended run: a live
# run writes at every pass and stage, and no stage takes this long.
RUN_STALE_AFTER = timedelta(hours=6)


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


def read_lanes(state, now):
    """(the live lane records under <state>/lanes, whether any record was
    readable). A record is live by talos-map.py's rule: its pid is alive and
    its timestamp is inside the stale window, so a crashed run's record is not
    a lane."""
    out, seen = [], False
    try:
        names = sorted(os.listdir(os.path.join(state, "lanes")))
    except OSError:
        return out, seen
    for name in names:
        if not name.endswith(".json"):
            continue
        rec = read_json(os.path.join(state, "lanes", name), None)
        if not isinstance(rec, dict) or not num(rec.get("issue")):
            continue
        seen = True
        ts = parse_ts(rec.get("ts"))
        if ts and now - ts <= RUN_STALE_AFTER and pid_alive(rec.get("pid")):
            out.append(rec)
    return out, seen


def observer_results(state):
    """{(issue, role, observer): (mtime, finding count)} under
    <state>/observers (#1341): <issue>/<role>/*.json, and <issue>/last.json,
    which is what a finished run leaves behind. The newer of the two wins."""
    out = {}
    root = os.path.join(state, "observers")

    def listing(path):
        try:
            return sorted(os.listdir(path))
        except OSError:
            return []

    def take(path, issue, role=None, name=None):
        data = read_json(path, None)
        if not isinstance(data, dict) or not isinstance(data.get("findings"), list):
            return
        key = (int(issue), role or str(data.get("role") or ""),
               str(data.get("observer") or name or ""))
        try:
            found = (os.path.getmtime(path), len(data["findings"]))
        except OSError:
            return
        if key not in out or found[0] >= out[key][0]:
            out[key] = found

    for issue in listing(root):
        if not issue.isdigit():
            continue
        for role in listing(os.path.join(root, issue)):
            folder = os.path.join(root, issue, role)
            if role == "last.json":
                take(folder, issue)
                continue
            for name in listing(folder):
                if name.endswith(".json"):
                    take(os.path.join(folder, name), issue, role, name[:-len(".json")])
    return out


def read_observers(state):
    """{issue: {role: [finding counts per observer]}}."""
    out = {}
    for (issue, role, _name), (_mtime, count) in observer_results(state).items():
        out.setdefault(issue, {}).setdefault(role, []).append(count)
    return out


def observer_last(state):
    """{observer: its newest result, as the Observers card words it}; an
    observer with no findings in it is left out (the card reads "clean")."""
    newest = {}
    for (issue, role, name), (mtime, count) in observer_results(state).items():
        if name not in newest or mtime >= newest[name][0]:
            newest[name] = (mtime, count, issue, role)
    return {name: "%d finding%s · #%d %s" % (count, "" if count == 1 else "s", issue, role)
            for name, (_mtime, count, issue, role) in newest.items() if count}


def records(root, events=None, state=None, now=None):
    """One checkout's records, read without asking the config loader: what the
    settings page needs for its panels, from files a run already wrote."""
    state_dir = state or git_state_dir(root)
    snap = read_json(os.path.join(state_dir, "state.json"), {}) or {}
    return {"state": state_dir,
            "events": read_events(events or os.path.join(state_dir, "events.jsonl")),
            "snap": snap if isinstance(snap, dict) else {},
            "lanes": read_lanes(state_dir, now or now_utc())[0],
            "observers": read_observers(state_dir),
            "observer_last": observer_last(state_dir)}


class Project:
    """One registered checkout's records. Nothing here writes: the constructor
    only reads the files a run already left behind."""

    def __init__(self, slug, root, now, config_sh=None, next_py=None, events=None, state=None):
        self.slug, self.root, self.now = slug, root, now
        self.state = state or state_dir_of(root)
        self.events_path = events or os.path.join(self.state, "events.jsonl")
        self.events = read_events(self.events_path)
        self.snap = read_json(os.path.join(self.state, "state.json"), {}) or {}
        self.show = show_map(root, config_sh) if config_sh or os.path.isdir(root) else {}
        self.stages, self.when = flow_of(root, next_py, self.show)
        self.lanes, self.lanes_seen = self._lanes()
        self.observers = self._observers()

    def _lanes(self):
        return read_lanes(self.state, self.now)

    def _observers(self):
        return read_observers(self.state)

    def cfg(self, key, default=""):
        return state_value(self, key, default)

    def max_lanes(self):
        return as_int(self.cfg("run.max_lanes", 4), 4)

    def running(self):
        # A lane record is the word of a run; with none at all the snapshot's
        # run entry decides, by the same pid/freshness rule as talos-map.py.
        return bool(self.lanes) or (not self.lanes_seen and run_going(
            self.snap.get("run") or {}, parse_ts(self.snap.get("ts")), self.now))

    def collect(self):
        found = self.snap.get("collect")
        return found if isinstance(found, dict) else {}

    def inflight(self):
        """{issue: stage}: a lane record's role, and each open PR's stage."""
        out = {}
        for rec in self.lanes:
            if isinstance(rec.get("role"), str) and rec["role"]:
                out[int(rec["issue"])] = rec["role"]
        for pr in self.collect().get("prs") or []:
            if isinstance(pr, dict) and num(pr.get("issue")) and isinstance(pr.get("stage"), str):
                out.setdefault(int(pr["issue"]), pr["stage"])
        for issue in self.collect().get("inflight") or []:
            if num(issue):
                out.setdefault(int(issue), "?")
        return out

    def observer_findings(self, issue=None, role=None):
        total = 0
        for n, roles in self.observers.items():
            if issue is not None and n != issue:
                continue
            for r, counts in roles.items():
                if role is not None and r != role:
                    continue
                total += sum(counts)
        return total


# ── the deck ────────────────────────────────────────────────────────────────

class Deck:
    """The Mission Control deck for one scope: the fleet (no `only`) or one
    project's Dashboard/Settings (`only` = slug)."""

    def __init__(self, home, now, only=None, config_sh=None, next_py=None,
                 roots=None, events=None, state=None):
        self.home, self.now, self.only = home, now, only
        entries = registry(home)
        if only:
            slugs = [only]
        else:
            slugs = sorted(entries, key=lambda s: str(entries[s].get("updated") or ""), reverse=True)
        self.projects = []
        for slug in slugs:
            entry = entries.get(slug) or {}
            root = str(entry.get("root") or "")
            if roots and slug in roots:
                root = roots[slug]
            if root and os.path.isdir(root):
                self.projects.append(Project(slug, root, now, config_sh, next_py,
                                             events=events if only else None,
                                             state=state if only else None))
        self.all_events = [(p, e) for p in self.projects for e in p.events]
        self.all_events.sort(key=lambda pe: str(pe[1].get("ts") or ""))

    # ── common facts ────────────────────────────────────────────────────────
    def lanes(self):
        return [(p, rec) for p in self.projects for rec in p.lanes]

    def max_lanes(self):
        return sum(p.max_lanes() for p in self.projects) if self.projects else 0

    def running(self):
        return any(p.running() for p in self.projects)

    def flow(self):
        """The resolved flow: the project's own order, or the fleet's union in
        the default order (then any stage a project added that the default
        does not name, in the order it was first seen)."""
        if self.only and self.projects:
            return list(self.projects[0].stages)
        seen, extra = set(), []
        for p in self.projects:
            for stage in p.stages:
                if stage not in seen:
                    seen.add(stage)
                    if stage not in DEFAULT_FLOW:
                        extra.append(stage)
        union = [s for s in DEFAULT_FLOW if s in seen]
        return union + extra

    def when(self):
        out = {}
        for p in self.projects:
            for stage, conds in p.when.items():
                out.setdefault(stage, conds)
        return out

    def inflight(self):
        """[(project, issue, stage)] across the scope, de-duplicated per issue."""
        out, seen = [], set()
        for p in self.projects:
            for issue, stage in sorted(p.inflight().items()):
                if (p.slug, issue) in seen:
                    continue
                seen.add((p.slug, issue))
                out.append((p, issue, stage))
        return out

    def blocked(self):
        """[(project, issue, since, why)] from the collect's blocked list, oldest
        first. The reason is the last blocked/budget-blocked event's summary."""
        out = []
        for p in self.projects:
            reasons = {}
            for e in p.events:
                if e.get("event") in ("blocked", "budget-blocked") and num(e.get("issue")):
                    reasons[int(e["issue"])] = (str(e.get("summary") or e.get("event") or ""),
                                                parse_ts(e.get("ts")))
            listed = p.collect().get("blocked")
            if listed is None:
                # No collect answer: the events log is all there is.
                for issue, (why, since) in reasons.items():
                    out.append((p, issue, since, why))
                continue
            # The collect's blocked list is the current state; an old blocked
            # event for an issue it no longer lists is history, not a row.
            for item in listed:
                if not (isinstance(item, list) and len(item) == 2 and num(item[1])):
                    continue
                issue = int(item[1])
                if item[0] == "PR":
                    # The collect lists a blocked PR by number; show the issue
                    # it belongs to, as talos-map.py does.
                    issue = next((pr.get("issue") for pr in p.collect().get("prs") or []
                                  if isinstance(pr, dict) and pr.get("n") == item[1]
                                  and num(pr.get("issue"))), issue)
                why, since = reasons.get(issue, ("", None))
                out.append((p, issue, since, why))
        out.sort(key=lambda row: (row[2] is None, row[2] or datetime.max.replace(tzinfo=timezone.utc)))
        return out

    def events(self, name=None, since=None):
        out = [e for _, e in self.all_events if (name is None or e.get("event") == name)]
        if since is not None:
            out = [e for e in out if (parse_ts(e.get("ts")) or datetime.min.replace(tzinfo=timezone.utc)) >= since]
        return out

    # ── aggregates (AC3) ────────────────────────────────────────────────────
    def days(self, count=RECENT_DAYS):
        today = self.now.replace(hour=0, minute=0, second=0, microsecond=0)
        return [(today - timedelta(days=count - 1 - i)).date().isoformat() for i in range(count)]

    def merged_by_day(self, count=RECENT_DAYS):
        found = {d: 0 for d in self.days(count)}
        for e in self.events("merged"):
            ts = parse_ts(e.get("ts"))
            if ts and ts.date().isoformat() in found:
                found[ts.date().isoformat()] += 1
        return found

    def tokens_by_day(self, count=RECENT_DAYS):
        found = {d: 0 for d in self.days(count)}
        for _, e in self.all_events:
            tokens = e.get("tokens")
            ts = parse_ts(e.get("ts"))
            if num(tokens) and ts and ts.date().isoformat() in found:
                found[ts.date().isoformat()] += tokens
        return found

    def since_7d(self):
        return self.now - timedelta(days=7)

    def tokens_by_role(self):
        found = {}
        for _, e in self.all_events:
            ts = parse_ts(e.get("ts"))
            if not ts or ts < self.since_7d() or not num(e.get("tokens")):
                continue
            role = str(e.get("role") or e.get("stage") or "?")
            found[role] = found.get(role, 0) + e["tokens"]
        return dict(sorted(found.items(), key=lambda kv: (-kv[1], kv[0])))

    def cache_share(self):
        """Cache reads as a share of every input token the week recorded: the
        stage tokens (fresh input + output + cache write) plus cache reads."""
        cached = served = 0
        for _, e in self.all_events:
            ts = parse_ts(e.get("ts"))
            if not ts or ts < self.since_7d():
                continue
            read = e.get("cache_read_tokens")
            if num(read):
                cached += read
            if num(e.get("tokens")):
                served += e["tokens"]
        total = served + cached
        return int(round(100.0 * cached / total)) if total else 0

    def avg_duration(self):
        sums = {}
        for _, e in self.all_events:
            ts = parse_ts(e.get("ts"))
            if not ts or ts < self.since_7d() or not num(e.get("duration_s")):
                continue
            role = str(e.get("role") or e.get("stage") or "?")
            count, total = sums.get(role, (0, 0))
            sums[role] = (count + 1, total + e["duration_s"])
        return {role: int(round(total / float(count))) for role, (count, total) in sorted(sums.items())}

    def merged_no_fix_share(self, project=None):
        """The share of merged issues that took no fix round, as a percent. A
        fix round is a CHANGES/FINDINGS verdict or a redo event on the issue.
        With `project`, that checkout's own events, for its card."""
        events = project.events if project is not None else [e for _, e in self.all_events]
        merged = sorted({int(e["issue"]) for e in events
                         if e.get("event") == "merged" and num(e.get("issue"))})
        if not merged:
            return 0
        fixed = set()
        for e in events:
            if not num(e.get("issue")):
                continue
            if str(e.get("verdict") or "") in FIX_VERDICTS or e.get("event") in ("fix_round", "redo"):
                fixed.add(int(e["issue"]))
        clean = sum(1 for n in merged if n not in fixed)
        return int(round(100.0 * clean / len(merged)))

    def verdicts(self, stage, limit=VERDICT_CELLS):
        out = []
        for _, e in self.all_events:
            if not e.get("verdict"):
                continue
            if stage in (e.get("role"), e.get("stage")):
                out.append(e)
        return out[-limit:]

    def scores(self):
        """[(stage, score)] from the sampled scorer events (#1352). `stage` is
        the event's stage when it records one, else its stage profile."""
        out = []
        for _, e in self.all_events:
            if e.get("event") != "scorer":
                continue
            score = e.get("score")
            if isinstance(score, (int, float)) and not isinstance(score, bool):
                out.append((str(e.get("stage") or e.get("stage_profile") or "?"), float(score)))
        return out

    # ── markup helpers ──────────────────────────────────────────────────────
    @staticmethod
    def part(name, inner, kind="panel"):
        # mc-sec-<name>, not mc-<name>: the inner element of a part often
        # carries the plain name (the ticker's <ul>, the lanes grid), and a
        # shared class made the section inherit its child's rule -- the
        # ticker lost its padding and the lanes grid swallowed its heading.
        return ('<section class="mc-part mc-sec-%s mc-%s" data-part="%s">%s</section>'
                % (name, kind, name, inner))

    @staticmethod
    def vc(n):
        """The CSP-safe stand-in for an inline custom property: class v-<n>
        (v-0..v-100 are defined in MC_CSS). The served pages allow no inline
        styles, so a bar or ring carries its value as a class."""
        return "v-%d" % max(0, min(100, int(n)))

    @staticmethod
    def spark(values, cls=""):
        if not values:
            values = [0]
        top = max(values) or 1
        step = 100.0 / max(1, len(values) - 1)
        points = " ".join("%.1f,%.1f" % (i * step, 28 - 24 * (v / float(top)))
                          for i, v in enumerate(values))
        return ('<svg class="mc-spark %s" viewBox="0 0 100 30" preserveAspectRatio="none" '
                'data-values="%s" role="img" aria-hidden="true"><polyline points="%s"/></svg>'
                % (cls, ",".join(str(v) for v in values), points))

    # ── the parts ──────────────────────────────────────────────────────────
    def ticker_html(self):
        events = [(p, e) for p, e in self.all_events][-16:]
        rows = []
        for p, e in reversed(events):
            kind = str(e.get("event") or "event")
            ts = parse_ts(e.get("ts"))
            line = str(e.get("summary") or e.get("details") or e.get("verdict") or "")
            line = " ".join(line.split())[:120]
            tag = kind
            if e.get("verdict") and kind not in ("merged", "blocked", "budget-blocked"):
                tag = "%s %s" % (e.get("role") or "", e["verdict"])
            rows.append('<li data-kind="%s" data-issue="%s"><time>%s</time><i class="mc-dot %s"></i>'
                        '<span class="mc-tag">%s</span><span class="mc-line">%s</span></li>'
                        % (esc(kind), esc(e.get("issue") or ""), ts.strftime("%H:%M") if ts else "--:--",
                           KIND_CLASS.get(kind, "cyan"), esc(tag), esc(line)))
        return self.part("ticker", '<h2>Events</h2><ul class="mc-ticker">%s</ul>' % "".join(rows),
                         kind="strip")

    def hero_html(self):
        last = max((parse_ts(e.get("ts")) for e in self.events("merged")), default=None)
        title = self.only.split("/")[-1] if self.only else "Fleet"
        # The Dashboard has no Add a project panel, so its hero carries no link
        # to one; there is no queue action on either page to run.
        add = ("" if self.only else
               '<a class="btn" href="#add" data-action="add-project">Add a project</a>')
        return self.part("hero",
                         '<p class="mc-eyebrow">Mission Control</p><h1>%s</h1>'
                         '<p class="mc-hero-line">%d project%s registered, newest first. Last merge %s ago</p>'
                         '<div class="mc-hero-actions">%s</div>'
                         % (esc(title), len(self.projects), "" if len(self.projects) == 1 else "s",
                            ago(last, self.now), add), kind="strip")

    def kpis_html(self):
        merged = sum(self.merged_by_day(7).values())
        tokens = sum(self.tokens_by_day(7).values())
        prev_merged = sum(self.merged_by_day(14).values()) - merged
        prev_tokens = sum(self.tokens_by_day(14).values()) - tokens
        blocked = self.blocked()
        oldest = blocked[0][2] if blocked else None
        held, maxl = len(self.lanes()), self.max_lanes() or 4
        queued = sum(len(p.collect().get("queued") or []) for p in self.projects)

        def tile(key, label, value, small, extra="", cls=""):
            return ('<div class="mc-kpi %s" data-kpi="%s"><span class="mc-kpi-label">%s</span>'
                    '<b>%s</b><small>%s</small>%s</div>'
                    % (cls, key, esc(label), esc(value), esc(small), extra))

        meter = ('<div class="mc-meter" role="img" aria-label="%d of %d lanes held">%s</div>'
                 % (held, maxl, "".join('<i class="%s"></i>' % ("on" if i < held else "")
                                        for i in range(maxl))))
        merged_spark = self.spark(list(self.merged_by_day(7).values()))
        token_spark = self.spark(list(self.tokens_by_day(7).values()))
        per_pr = (tokens // merged) if merged else 0
        return self.part("kpis", '<div class="mc-kpis">%s</div>' % "".join((
            tile("running", "Running now", "%d / %d" % (held, maxl), "lanes held", meter),
            tile("needs", "Needs you", str(len(blocked)),
                 ("oldest %s" % ago(oldest, self.now)) if oldest else "nothing blocked", "",
                 "amber" if blocked else ""),
            tile("queue", "Queue", str(queued), "waiting"),
            tile("merged", "Merged \u00b7 7d", str(merged), "%+d vs last week" % (merged - prev_merged),
                 merged_spark),
            tile("tokens", "Tokens \u00b7 7d", short_count(tokens),
                 "%+d vs last week \u00b7 %s per merged PR" % (tokens - prev_tokens, short_count(per_pr)),
                 token_spark))))

    def pipeline_html(self):
        flow = self.flow()
        when = self.when()
        inflight = self.inflight()
        durations = self.avg_duration()
        nodes = []
        for stage in flow:
            issues = [(p, n) for p, n, st in inflight if st == stage]
            obs = sum(p.observer_findings(role=stage) for p in self.projects)
            cond = (when.get(stage) or [])
            chips = "".join('<li class="mc-issue-chip" data-issue="%d" data-repo="%s">#%d</li>'
                            % (n, esc(p.slug), n) for p, n in issues)
            nodes.append('<div class="mc-node%s" data-stage="%s">'
                         '<span class="mc-node-name">%s</span><b data-count="%d">%d</b>'
                         '%s%s<ul class="mc-chips">%s</ul><small class="mc-avg" data-avg="%d">%s avg</small></div>'
                         % (" conditional" if cond else "", esc(stage), esc(stage),
                            len(issues), len(issues),
                            '<span class="mc-when">when %s</span>' % esc("+".join(cond)) if cond else "",
                            '<span class="mc-obs-badge" data-observer="%d">observer \u00b7 %d</span>' % (obs, obs) if obs else "",
                            chips, durations.get(stage, 0),
                            "%ds" % durations[stage] if stage in durations else "no"))
        nodes.append('<div class="mc-node merge" data-stage="merge"><span class="mc-node-name">Merge</span></div>')
        attempts = counts = 0
        for _, e in self.all_events:
            one = e.get("attempt")
            if isinstance(one, dict):
                counts += as_int(one.get("count"))
                attempts += as_int(one.get("total"))
            elif isinstance(one, str) and one.count(":") == 2:
                _, count, total = one.split(":")
                counts += as_int(count)
                attempts += as_int(total)
        merged = sorted({int(e["issue"]) for e in self.events("merged") if num(e.get("issue"))})
        fixed = 0
        for n in merged:
            if any(num(e.get("issue")) and int(e["issue"]) == n
                   and (str(e.get("verdict") or "") in FIX_VERDICTS or e.get("event") in ("fix_round", "redo"))
                   for _, e in self.all_events):
                fixed += 1
        rounds = (fixed / float(len(merged))) if merged else 0
        facts = ('<div class="mc-facts">'
                 '<span data-fact="oldest">oldest in flight: %s</span>'
                 '<span data-fact="attempts">attempts %d / %d</span>'
                 '<span data-fact="fix-rounds">%.1f fix rounds per merged PR \u00b7 7d</span>'
                 '<span data-fact="lanes">%d / %d lanes held</span>'
                 '<span data-fact="queue-lock">queue lock: %s</span>'
                 '<span data-fact="no-fix" data-value="%d">%d%% merged with no fix round</span></div>'
                 % (esc(ago(max((parse_ts(r.get("stage_start")) for _, r in self.lanes()
                                if parse_ts(r.get("stage_start"))), default=None), self.now)),
                    counts, attempts, rounds, len(self.lanes()), self.max_lanes() or 4,
                    esc(state_value(self.projects[0], "merge.queue_lock", "off") if self.projects else "off"),
                    self.merged_no_fix_share(), self.merged_no_fix_share()))
        return self.part("pipeline", '<div class="mc-flow">%s</div>%s' % ("".join(nodes), facts))

    def lane_rounds(self, project, issue):
        """The fix rounds an issue took: a CHANGES/FINDINGS verdict or a
        fix_round/redo event, the rule merged_no_fix_share counts."""
        return sum(1 for e in project.events
                   if num(e.get("issue")) and int(e["issue"]) == issue
                   and (str(e.get("verdict") or "") in FIX_VERDICTS
                        or e.get("event") in ("fix_round", "redo")))

    def lane_tokens(self, project, issue):
        """The tokens the issue's finished stages recorded. The stage running
        now has no event yet: it reports its tokens when it ends."""
        return sum(e["tokens"] for e in project.events
                   if num(e.get("issue")) and int(e["issue"]) == issue and num(e.get("tokens")))

    def lanes_html(self):
        cards = []
        for p, rec in self.lanes():
            role = str(rec.get("role") or "")
            issue = int(rec["issue"])
            model = p.cfg("agents.roles.%s.model" % role) or p.cfg("agents.model")
            runner = p.cfg("agents.roles.%s.runner" % role) or p.cfg("agents.runner")
            started = parse_ts(rec.get("stage_start"))
            obs = p.observer_findings(issue=issue)
            flow = list(p.stages) or list(DEFAULT_FLOW)
            at = flow.index(role) if role in flow else 0
            progress = int(round(100.0 * (at + 1) / len(flow)))
            rounds = self.lane_rounds(p, issue)
            tokens = self.lane_tokens(p, issue)
            cards.append('<article class="mc-lane" data-lane="%d" data-issue="%d">'
                         '<div class="mc-ring %s" data-progress="%d"></div>'
                         '<div class="mc-track">%s</div>'
                         '<div class="mc-pills"><span class="pill">lane %d</span><span class="pill">%s</span>'
                         '<span class="pill">%s</span><span class="pill">%s</span><span class="pill">%s</span></div>'
                         '%s%s<p class="mc-figures"><span data-figure="stage">%s in stage</span>'
                         '<span data-figure="tokens" data-value="%d">%s tokens</span></p>'
                         '<small class="mc-footnote">the running stage reports its tokens when it ends</small></article>'
                         % (num(rec.get("n")) and rec["n"] or len(cards) + 1, issue, self.vc(progress), progress,
                            "".join('<i class="%s"></i>' % ("on" if i <= at else "") for i in range(len(flow))),
                            len(cards) + 1, esc(p.slug), esc(role or "?"), esc(model or "?"), esc(runner or "?"),
                            '<span class="mc-tag fix">fix round %d</span>' % rounds if rounds else "",
                            '<span class="mc-obs-badge" data-observer="%d">observer \u00b7 %d</span>' % (obs, obs) if obs else "",
                            esc(ago(started, self.now)), tokens, esc(short_count(tokens))))
        free = max(0, (self.max_lanes() or 4) - len(cards))
        for i in range(free):
            cards.append('<article class="mc-lane free" data-lane="free"><span>free</span></article>')
        return self.part("lanes", '<h2>Lanes</h2><div class="mc-lanes">%s</div>' % "".join(cards))

    def needs_html(self):
        rows = self.blocked()
        items = "".join('<li data-issue="%d"><span class="mc-repo">%s</span><time>%s</time>'
                        '<span class="mc-title">#%d</span><span class="mc-why">%s</span></li>'
                        % (n, esc(p.slug), esc(ago(since, self.now)), n, esc(why or "blocked"))
                        for p, n, since, why in rows)
        return self.part("needs", '<h2>Needs you</h2><ul class="mc-needs">%s</ul>'
                         '<p class="mc-needs-all">All %d blocked issues</p>' % (items, len(rows)),
                         kind="amber")

    def throughput_html(self):
        by_day = self.merged_by_day()
        top = max(by_day.values()) or 1
        groups = []
        for label, days in (("7D", 7), ("14D", 14), ("30D", 30)):
            chunk = list(by_day.items())[-days:]
            bars = "".join('<li class="mc-bar" data-day="%s" data-count="%d"><i class="%s"></i>'
                           '<span>%s</span></li>'
                           % (d, c, self.vc(100.0 * c / top), d[5:]) for d, c in chunk)
            groups.append('<ol class="mc-bars%s" id="range-%s" data-range="%s">%s</ol>'
                          % ("" if label == "14D" else " alt", label.lower(), label, bars))
        chips = "".join('<a class="mc-chip%s" href="#range-%s" data-range-chip="%s">%s</a>'
                        % (" on" if label == "14D" else "", label.lower(), label, label)
                        for label in ("7D", "14D", "30D"))
        return self.part("throughput", '<h2>Throughput</h2><div class="mc-chips-row">%s</div>'
                         '<p class="mc-total" data-total="%d">%d merged</p>%s'
                         % (chips, sum(by_day.values()), sum(by_day.values()), "".join(groups)))

    def tokens_html(self):
        by_role = self.tokens_by_role()
        top = max(by_role.values()) if by_role else 1
        rows = "".join('<li data-role="%s" data-tokens="%d"><span>%s</span><i class="%s"></i>'
                       '<b>%s</b></li>' % (esc(r), t, esc(r), self.vc(100.0 * t / top), short_count(t))
                       for r, t in by_role.items())
        share = self.cache_share()
        return self.part("tokens", '<h2>Tokens by stage</h2><ul class="mc-token-rows">%s</ul>'
                         '<div class="mc-cache" data-cache-share="%d"><span class="mc-gauge %s"></span>'
                         '<span>%d%% served from cache</span></div>' % (rows, share, self.vc(share), share))

    def gates_html(self):
        rows = []
        for stage in self.flow():
            cells = []
            verdicts = self.verdicts(stage)
            for e in verdicts:
                verdict = str(e.get("verdict") or "")
                if verdict in PASS_VERDICTS:
                    state = "observer-failed" if e.get("observer_failed") else "pass"
                elif verdict in FIX_VERDICTS:
                    state = "fix-round"
                elif verdict in BLOCK_VERDICTS:
                    state = "blocked"
                else:
                    state = "no-run"
                cells.append('<i class="mc-cell %s" data-cell="%s" data-verdict="%s"></i>'
                             % (state, state, esc(verdict)))
            if not verdicts and (self.when().get(stage)):
                cells.append('<i class="mc-cell skipped" data-cell="skipped"></i>')
            while len(cells) < VERDICT_CELLS:
                cells.append('<i class="mc-cell no-run" data-cell="no-run"></i>')
            passed = sum(1 for c in cells if "pass" in c)
            rate = int(round(100.0 * passed / max(1, len(verdicts)))) if verdicts else 0
            rows.append('<tr data-stage="%s"><th>%s</th><td class="mc-cells">%s</td>'
                        '<td data-rate="%d">%d%%</td></tr>'
                        % (esc(stage), esc(stage), "".join(cells[-VERDICT_CELLS:]), rate, rate))
        return self.part("gates", '<h2>Gate verdicts</h2><table class="mc-gates"><tbody>%s</tbody></table>'
                         % "".join(rows))

    def quality_html(self):
        scores = self.scores()
        if not scores:
            return self.part("quality", '<h2>Quality</h2><p class="mc-empty" data-empty="scores">No scores yet</p>')
        by_stage = {}
        for stage, score in scores:
            by_stage.setdefault(stage, []).append(score)
        avg = sum(s for _, s in scores) / float(len(scores))
        pass_score = 0.7
        rows = "".join('<li data-stage="%s" data-score="%.3f">%s <b>%.0f%%</b></li>'
                       % (esc(stage), sum(v) / len(v), esc(stage), 100 * sum(v) / len(v))
                       for stage, v in sorted(by_stage.items()))
        chips = "".join('<span class="mc-chip%s" data-group="%s">%s</span>'
                        % (" on" if g == "stage" else "", g, g) for g in ("stage", "profile", "model"))
        sampled = len({stage for stage, _ in scores})
        return self.part("quality",
                         '<h2>Quality</h2><div class="mc-gauge-big %s" data-score="%.3f">'
                         '<b>%.0f%%</b><small>pass %.0f%%</small></div><div class="mc-chips-row">%s</div>'
                         '<ul class="mc-score-rows">%s</ul><p class="mc-note">%d%% of stages sampled \u00b7 advisory, never gates</p>'
                         % (self.vc(100 * avg), avg, 100 * avg, 100 * pass_score, chips, rows,
                            int(round(100.0 * sampled / max(1, len(self.flow()))))))

    def projects_html(self):
        cards = []
        for p in self.projects:
            entry = registry(self.home).get(p.slug, {})
            state = "Running" if p.running() else (
                "Stale" if (parse_ts(entry.get("state_read")) and
                            (self.now - parse_ts(entry.get("state_read"))).days > 7) else "Idle")
            merged = sum(1 for e in p.events if e.get("event") == "merged")
            flight = len(p.inflight())
            needs = len(p.collect().get("blocked") or [])
            tokens = sum(e["tokens"] for e in p.events if num(e.get("tokens")))
            provider = str(entry.get("provider") or "github")
            profile = p.cfg("agents.profile")
            fname = str(entry.get("file") or "")
            no_fix = self.merged_no_fix_share(p)
            cards.append('<article class="mc-project" data-project="%s" data-state="%s">'
                         '<h3>%s</h3><span class="mc-state %s">%s</span>'
                         '<dl><dt>merged</dt><dd>%d</dd><dt>in flight</dt><dd>%d</dd>'
                         '<dt>needs</dt><dd>%d</dd><dt>tokens</dt><dd>%s</dd></dl>'
                         '<div class="mc-clean"><i class="%s"></i><span>merged with no fix round</span></div>'
                         '<div class="mc-pills"><span class="pill">%s</span><span class="pill">%s</span></div>'
                         '<div class="mc-actions"><a href="/map/%s">Dashboard</a>'
                         '<a href="/project/%s">Settings</a>'
                         '<details><summary>\u22ef</summary><form method="post" action="/forget">'
                         '<input type="hidden" name="project" value="%s"><button class="btn mini">Remove from list</button>'
                         '</form></details></div></article>'
                         % (esc(p.slug), state.lower(), esc(p.slug), state.lower(), esc(state),
                            merged, flight, needs, short_count(tokens), self.vc(no_fix),
                            esc(provider), esc(profile or "no profile"), esc(fname), esc(p.slug), esc(p.slug)))
        return self.part("projects", '<h2>Projects</h2><div class="mc-projects">%s</div>' % "".join(cards))

    def add_project_html(self):
        import talos_settings_projects as projects
        global_path = os.path.join(self.home, "talos.pipeline.json")
        return self.part("add-project",
                         '<h2>Add a project</h2><form id="add" class="mc-add card">'
                         '<div class="addrow"><input name="path" placeholder="/absolute/path/to/a/checkout" '
                         'aria-label="Checkout path"><button type="button" class="btn" id="browse-btn" '
                         'aria-expanded="false" aria-controls="browse">Browse\u2026</button>'
                         '<button class="btn">Add</button></div>%s%s'
                         '<p class="error" role="alert"></p></form>'
                         % (projects.suggestions_html(global_path), projects.browser_html()))

    def config_files_html(self):
        import talos_settings_projects as projects
        global_path = os.path.join(self.home, "talos.pipeline.json")
        entries = registry(self.home)
        # Nothing on this page links a file, so each row only names it: a
        # select with no submit would be a control that does nothing.
        rows = "".join('<li data-file="%s"><code>%s</code></li>' % (esc(path), esc(path))
                       for path in projects.unlinked(global_path, entries))
        return self.part("config-files",
                         '<h2>Config files not linked</h2><ul class="mc-config-files">%s</ul>'
                         % (rows or "<li>None.</li>"))

    def fleet_parts(self):
        parts = [self.ticker_html(), self.hero_html(), self.kpis_html(), self.pipeline_html(),
                 self.lanes_html(), self.needs_html(), self.throughput_html(), self.tokens_html(),
                 self.gates_html(), self.quality_html(), self.projects_html(), self.add_project_html(),
                 self.config_files_html()]
        return "".join(parts)

    def dashboard_parts(self):
        """The same deck for one project, without the three fleet-only parts."""
        return "".join(p for p in [
            self.ticker_html(), self.hero_html(), self.kpis_html(), self.pipeline_html(),
            self.lanes_html(), self.needs_html(), self.throughput_html(), self.tokens_html(),
            self.gates_html(), self.quality_html()])


# ── the Settings panels ─────────────────────────────────────────────────────

def _json_value(value):
    if isinstance(value, (dict, list)):
        return value
    if isinstance(value, str):
        try:
            return json.loads(value)
        except ValueError:
            return None
    return None


def observer_entries(global_data, project_data):
    """The `observers` entries in effect: the project file's entry replaces a
    global one of the same name, project entries first."""
    def entries(data):
        found = _json_value((data or {}).get("observers"))
        return [one for one in found if isinstance(one, dict)] if isinstance(found, list) else []
    merged = {}
    for one in entries(global_data) + entries(project_data):
        merged[str(one.get("name") or "")] = one
    return [one for name, one in merged.items() if name]


def settings_panels(data):
    """The Mission Control Settings panels (AC11-AC16), from a dict:
    show (--show map), profiles, active, layers ({name: value}), flow, when,
    observers, observer_last ({name: text}), in_flight ([{issue, tokens}]),
    max_tokens, warn_at, sinks,
    events, skills, save_target, save_file, live, live_reason."""
    show = data.get("show") or {}
    profiles = data.get("profiles") or []
    active = data.get("active") or ""
    flow = data.get("flow") or list(DEFAULT_FLOW)
    when = data.get("when") or {}
    layers = data.get("layers") or {}
    out = []

    def layer(key):
        found = show.get(key)
        return (found[1] if found else "default"), (found[0] if found else "")

    # 3. What runs in this project: four fact cards with their layer badge.
    facts = []
    for key, label in (("agents.profile", "Active profile"), ("agents.model", "Model"),
                       ("run.max_lanes", "Max parallel"), ("agents.isolation", "Isolation")):
        name, value = layer(key)
        facts.append('<div class="mc-fact" data-fact="%s" data-layer="%s"><span>%s</span><b>%s</b>'
                     '<i class="mc-badge %s">%s</i></div>'
                     % (esc(key), esc(name), esc(label), esc(value or "-"), esc(name), esc(name)))
    out.append('<section class="mc-part mc-facts" data-part="facts"><h2>What runs in this project</h2>'
               '<div class="mc-facts-grid">%s</div></section>' % "".join(facts))

    # 4. Profiles: one card per merged profile name, the project layer included.
    cards = []
    for name in profiles:
        model_layer, model = layer("agents.profiles.%s.model" % name)
        runner_layer, runner = layer("agents.profiles.%s.runner" % name)
        stages = sorted({k.split(".")[4] for k in show
                         if k.startswith("agents.profiles.%s.roles." % name)
                         and len(k.split(".")) > 4})
        cards.append('<article class="mc-profile" data-profile="%s">'
                     '<div class="mc-core"><i></i><i></i><i></i></div>'
                     '<h3>%s</h3><div class="mc-pills">%s%s%s</div>'
                     '<p data-field="model">model <b>%s</b><i class="mc-badge %s">%s</i></p>'
                     '<p data-field="runner">runner <b>%s</b><i class="mc-badge %s">%s</i></p>'
                     '<p data-field="mode">mode <b>%s</b><i class="mc-badge %s">%s</i></p>'
                     '<p data-field="endpoint">endpoint <b>%s</b><i class="mc-badge %s">%s</i></p>'
                     '<p data-field="score">judge score <b>%s</b></p>'
                     '<div class="mc-chips-row">%s</div>'
                     '<button class="btn" data-choose-profile="%s">%s</button></article>'
                     % (esc(name), esc(name),
                        '<span class="pill">active here</span>' if name == active else "",
                        '<span class="pill">global default</span>' if name == profiles[0] else "",
                        '<span class="pill">max_parallel %s</span>' % esc(data.get("max_lanes", "4")),
                        esc(model or "-"), esc(model_layer), esc(model_layer),
                        esc(runner or "-"), esc(runner_layer), esc(runner_layer),
                        esc(layer("agents.profiles.%s.mode" % name)[1] or "-"), esc(layer("agents.profiles.%s.mode" % name)[0]),
                        esc(layer("agents.profiles.%s.mode" % name)[0]),
                        esc(mask_url(layer("agents.profiles.%s.base_url" % name)[1]) or "-"),
                        esc(layer("agents.profiles.%s.base_url" % name)[0]), esc(layer("agents.profiles.%s.base_url" % name)[0]),
                        esc(data.get("scores", {}).get(name, "-")),
                        "".join('<span class="mc-stage-chip">%s</span>' % esc(s) for s in stages),
                        esc(name), "\u2713 In use here" if name == active else "Use here"))
    cards.append('<article class="mc-profile new" data-profile="__new"><div class="mc-plus">+</div>'
                 '<h3>New profile</h3></article>')
    out.append('<section class="mc-part mc-profiles" data-part="profiles"><h2>Profiles</h2>'
               '<div class="mc-profile-cards">%s</div></section>' % "".join(cards))

    # 5. Cascade: one row per layer, the winner and RESOLVED highlighted.
    # --show names the user file's per-project layer `user-project`; on this
    # page that is the PROJECT row. Each row badges its own layer, not the
    # winner's.
    winner = show.get("agents.profile", ("", "default"))[1]
    row_layer = {"DEFAULT": "default", "GLOBAL": "global", "REPO": "repo",
                 "PROJECT": "user-project", "ENV": "env"}
    rows = []
    for name in ("DEFAULT", "GLOBAL", "REPO", "PROJECT", "ENV", "RESOLVED"):
        key = name.lower()
        value = layers.get(key, "")
        origin = row_layer.get(name, winner)
        if name == "RESOLVED":
            value = show.get("agents.profile", ("", ""))[0]
            origin = winner
        # `project` is an older spelling of the user-project layer.
        wins = origin == winner or (name == "PROJECT" and winner == "project")
        state = "win" if (name == "RESOLVED" or wins or (name == "DEFAULT" and winner == "default")) else (
            "set" if value else "dim")
        rows.append('<li class="mc-cascade-row %s" data-layer="%s" data-origin="%s" data-value="%s">'
                    '<span>%s</span><b>%s</b><i class="mc-badge">%s</i><span class="mc-spark-path"></span></li>'
                    % (state, name, esc(origin), esc(value), name, esc(value or "-"), esc(origin)))
    out.append('<section class="mc-part mc-cascade" data-part="cascade"><h2>Profile cascade</h2>'
               '<ol class="mc-cascade">%s</ol></section>' % "".join(rows))

    # 6. Stages: resolved flow order, a button switch, effort meter, runs when.
    stage_rows = []
    for stage in flow:
        conds = when.get(stage) or []
        if stage == "developer":
            on = '<span class="mc-always">always on</span>'
        elif stage == "threat":
            on = '<span class="mc-always">when %s</span>' % esc("+".join(conds) or "condition")
        else:
            # aria-pressed is the stage being on (a role the config disables
            # reads off); a condition is the separate "runs when" column. A
            # stage with no roles.<stage> key always runs and gets no switch.
            value = layer("roles.%s" % stage)[1]
            if not value:
                on = '<span class="mc-always">always on</span>'
            else:
                pressed = "false" if value in ("false", "0", "no") else "true"
                on = ('<button type="button" class="mc-switch" aria-pressed="%s" aria-label="Run the %s stage" '
                      'data-stage-switch="%s"><span>%s</span></button>'
                      % (pressed, esc(stage), esc(stage), "on" if pressed == "true" else "off"))
        effort_value = layer("agents.roles.%s.effort" % stage)[1] or ""
        effort = EFFORT_BARS.get(effort_value, 0)
        stage_rows.append('<tr data-stage="%s" data-saves-to="repo"><th>%s<span class="mc-drag">\u2237</span></th>'
                          '<td data-col="on">%s</td><td data-col="model">%s</td><td data-col="runner">%s</td>'
                          '<td data-col="effort"><span class="mc-effort" data-effort="%d">%s</span>%s</td>'
                          '<td data-col="when">%s</td><td data-col="timeout">%s</td></tr>'
                          % (esc(stage), esc(stage), on, esc(layer("agents.roles.%s.model" % stage)[1] or "-"),
                             esc(layer("agents.roles.%s.runner" % stage)[1] or "-"), effort,
                             "".join('<i class="%s"></i>' % ("on" if i < effort else "") for i in range(4)),
                             esc(effort_value or "default"),
                             esc("+".join(conds) if conds else "always"),
                             esc(layer("agents.roles.%s.stage_timeout_s" % stage)[1] or "-")))
    flow_chips = ('<div class="mc-flow-strip">%s</div>' % " \u2192 ".join(
        '<span class="mc-chip">%s</span>' % esc(s) for s in flow))
    out.append('<section class="mc-part mc-stages" data-part="stages"><h2>Stages</h2>%s'
               '<table class="mc-stages-table"><tr><th>Stage</th><th>On</th><th>Model</th><th>Runner</th>'
               '<th>Effort</th><th>Runs when</th><th>Timeout</th></tr>%s</table>'
               '<p class="mc-repo-keys" data-repo-keys="pipeline.stages pipeline.stage_when">'
               'pipeline.stages and pipeline.stage_when are repo keys: a change to them always saves to '
               'this project, committed.</p></section>' % (flow_chips, "".join(stage_rows)))

    # 7. Observers: one card per entry, or the empty state.
    observers = data.get("observers") or []
    results = data.get("observer_last") or {}
    if observers:
        obs_cards = "".join(
            '<article class="mc-observer" data-observer="%s"><h3>%s <small>timeout %ss</small></h3>'
            '<div class="mc-chips-row">%s</div><ul class="mc-rules">%s</ul><p>on_error %s</p>'
            '<p class="mc-last">%s</p></article>'
            % (esc(one.get("name")), esc(one.get("name")), esc(one.get("timeout_s", "-")),
               "".join('<span class="mc-stage-chip">%s</span>' % esc(s) for s in (one.get("stages") or [])),
               "".join('<li class="mc-rule %s" data-rule="%s">%s: %s</li>'
                       % (esc(v), esc(k), esc(k), esc(v))
                       for k, v in sorted((one.get("on_findings") or {}).items())),
               esc(one.get("on_error", "-")), esc(results.get(str(one.get("name")), "clean")))
            for one in observers)
    else:
        obs_cards = '<p class="mc-empty" data-empty="observers">No observers yet. Add one to watch a stage.</p>'
    out.append('<section class="mc-part mc-observers" data-part="observers"><h2>Observers</h2>%s'
               '</section>' % obs_cards)

    # 8. Limits & spend: a bar per in-flight issue against the cap.
    cap = as_int(data.get("max_tokens") or 0)
    warn = float(data.get("warn_at") or 0.8)
    bars = []
    for one in data.get("in_flight") or []:
        tokens = as_int(one.get("tokens"))
        pct = int(100.0 * tokens / cap) if cap else 0
        state = "budget-blocked" if cap and tokens >= cap else ("warn" if cap and tokens >= warn * cap else "")
        bars.append('<li data-issue="%d" data-tokens="%d" class="%s"><span>#%d</span>'
                    '<i class="%s"></i><b>%s / %s</b></li>'
                    % (one["issue"], tokens, state, one["issue"], Deck.vc(min(100, pct)),
                       short_count(tokens), short_count(cap)))
    out.append('<section class="mc-part mc-limits" data-part="limits"><h2>Limits &amp; spend</h2>'
               '<p>tokens per issue <b>%s</b> \u00b7 warn at <b>%d%%</b></p>'
               '<ul class="mc-spend %s" data-warn="%d">%s</ul></section>'
               % (short_count(cap) if cap else "unset", int(100 * warn), Deck.vc(int(100 * warn)),
                  int(100 * warn), "".join(bars)))

    # 9. Notifications: the sinks, lit when configured, and the event chips.
    sinks = data.get("sinks") or {}
    events = data.get("events") or []
    out.append('<section class="mc-part mc-notifications" data-part="notifications"><h2>Notifications</h2>'
               '<div class="mc-sinks">%s</div><div class="mc-chips-row">%s</div></section>'
               % ("".join('<span class="mc-sink %s" data-sink="%s">%s</span>'
                          % ("lit" if sinks.get(name) else "", esc(name), esc(name))
                          for name in ("slack", "discord", "teams", "buzz", "cmd")),
                  "".join('<span class="mc-chip%s" data-event="%s">%s</span>'
                          % (" on" if (not events or name in events) else "", esc(name), esc(name))
                          for name in dict.fromkeys(["merged", "blocked", "budget", "digest"] + events))))

    # 10. Resolved values: the key / value / layer list from --show.
    resolved = "".join('<tr data-resolved-key="%s" data-resolved-layer="%s"><th>%s</th><td>%s</td>'
                       '<td>%s</td></tr>'
                       % (esc(k), esc(v[1]), esc(k), esc(mask_url(v[0])), esc(v[1]))
                       for k, v in sorted(show.items()))
    out.append('<section class="mc-part mc-resolved" data-part="resolved"><h2>Resolved values</h2>'
               '<input type="search" aria-label="Filter keys" data-filter="resolved" '
               'aria-controls="resolved-values" placeholder="Filter keys">'
               '<table class="mc-resolved-table" id="resolved-values">%s</table></section>' % resolved)

    # 11. Skills: the winning skill per name and the ones it shadows.
    skills = data.get("skills") or []
    skill_rows = "".join('<li data-skill="%s" data-scope="%s"><b>%s</b><span>%s</span>%s</li>'
                         % (esc(one.get("name")), esc(one.get("scope")),
                            esc(one.get("name")), esc(one.get("scope")),
                            "".join('<s>%s</s>' % esc(s) for s in one.get("shadowed") or []))
                         for one in skills)
    out.append('<section class="mc-part mc-skills" data-part="skills"><h2>Skills</h2>'
               '<ul class="mc-skills">%s</ul></section>' % skill_rows)

    return "".join(out)


# ── the shared stylesheet ───────────────────────────────────────────────────

# The Mission Control tokens live in talos_ui (TOKENS_LIGHT/TOKENS_DARK), so the
# one token block stays one block; this is the deck's own rules.
MC_CSS = (
    # The deck's own surface: the dark background with its 56 px grid.
    ".mc-part,.mc-savebar{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:18px;"
    "padding:16px 18px;margin:0 0 16px;color:var(--mc-ink)}"
    ".mc-part{background-image:linear-gradient(var(--mc-grid) 1px,transparent 1px),"
    "linear-gradient(90deg,var(--mc-grid) 1px,transparent 1px);background-size:56px 56px}"
    ".mc-part h2{font:700 0.8125rem var(--mono);letter-spacing:.14em;text-transform:uppercase;"
    "color:var(--faint);margin:0 0 10px}"
    ".mc-part h1{font-size:1.5rem;margin:2px 0 4px}"
    ".mc-eyebrow{font:700 0.75rem var(--mono);letter-spacing:.18em;text-transform:uppercase;color:var(--mc-cyan);margin:0}"
    ".mc-hero-line{color:var(--muted);margin:0 0 10px}"
    ".mc-hero-actions{display:flex;flex-wrap:wrap;gap:8px}"
    # The header pieces
    ".mc-contents{display:contents}"
    "header.top [data-piece],header [data-piece]{display:inline-flex;align-items:center;gap:6px}"
    # Ticker
    ".mc-ticker{list-style:none;margin:0;padding:0;display:grid;gap:2px;max-height:220px;overflow:hidden}"
    ".mc-ticker li{display:grid;grid-template-columns:max-content max-content max-content minmax(0,1fr);"
    "gap:8px;align-items:center;font-size:0.8125rem;padding:3px 0;border-top:1px solid var(--mc-line)}"
    ".mc-ticker li:first-child{border-top:0}.mc-ticker time{font-family:var(--mono);color:var(--muted)}"
    ".mc-dot{width:8px;height:8px;border-radius:50%;background:var(--mc-cyan)}"
    ".mc-dot.mint{background:var(--mc-mint)}.mc-dot.pink{background:var(--mc-pink)}.mc-dot.violet{background:var(--mc-violet)}"
    ".mc-tag{font:700 0.75rem var(--mono);letter-spacing:.06em;text-transform:uppercase;color:var(--muted)}"
    ".mc-line{overflow-wrap:anywhere;color:var(--muted)}"
    # KPI tiles
    ".mc-kpis{display:grid;grid-template-columns:repeat(auto-fit,minmax(160px,1fr));gap:12px}"
    ".mc-kpi{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:16px;padding:14px 16px;"
    "display:flex;flex-direction:column;gap:4px;position:relative;overflow:hidden}"
    ".mc-kpi.amber{border-color:var(--mc-amber)}"
    ".mc-kpi-label{font:600 0.8125rem var(--sans);color:var(--muted)}"
    ".mc-kpi b{font:650 1.75rem/1.1 var(--mono);font-variant-numeric:tabular-nums}"
    ".mc-kpi small{font-size:0.8125rem;color:var(--muted)}"
    ".mc-meter{display:flex;gap:3px}.mc-meter i{flex:1;height:8px;border-radius:4px;background:var(--mc-line)}"
    ".mc-meter i.on{background:var(--mc-cyan)}"
    ".mc-spark{width:100%;height:32px}.mc-spark polyline{fill:none;stroke:var(--mc-cyan);stroke-width:2;"
    "stroke-dasharray:400;stroke-dashoffset:400;animation:mc-draw 1.2s ease forwards}"
    "@keyframes mc-draw{to{stroke-dashoffset:0}}"
    # Pipeline
    ".mc-flow{display:flex;flex-wrap:wrap;gap:10px;align-items:stretch;overflow-x:visible}"
    ".mc-node{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:14px;padding:10px 12px;"
    "min-width:120px;display:flex;flex-direction:column;gap:4px;position:relative}"
    ".mc-node.conditional{border-style:dashed;border-color:var(--mc-violet)}"
    ".mc-node.merge{border-color:var(--mc-mint)}"
    ".mc-node-name{font:700 0.8125rem var(--mono);text-transform:uppercase;letter-spacing:.06em}"
    ".mc-node b{font:650 1.5rem/1 var(--mono)}"
    ".mc-when{font-size:0.75rem;color:var(--mc-violet)}"
    ".mc-obs-badge{font-size:0.75rem;color:var(--mc-amber);border:1px solid var(--mc-amber);border-radius:999px;padding:1px 8px;align-self:flex-start}"
    ".mc-chips{list-style:none;margin:0;padding:0;display:flex;flex-wrap:wrap;gap:4px}"
    ".mc-issue-chip{font:650 0.75rem var(--mono);background:var(--accent-bg);color:var(--mc-cyan);border:1px solid var(--mc-cyan);border-radius:999px;padding:1px 8px}"
    ".mc-avg{font-size:0.75rem;color:var(--muted)}"
    ".mc-facts{display:flex;flex-wrap:wrap;gap:8px 18px;margin-top:12px;font-size:0.8125rem;color:var(--muted)}"
    ".mc-node::after{content:\"\";position:absolute;right:-10px;top:50%;width:10px;height:2px;background:var(--mc-line)}"
    ".mc-node:last-child::after{display:none}"
    ".mc-node.live::before{content:\"\";position:absolute;left:0;top:0;width:6px;height:6px;border-radius:50%;"
    "background:var(--mc-cyan);animation:mc-travel 1.6s linear infinite}"
    "@keyframes mc-travel{from{left:0}to{left:100%}}"
    # Lanes
    ".mc-lanes{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:12px}"
    ".mc-lane{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:14px;padding:12px;display:flex;flex-direction:column;gap:8px}"
    ".mc-lane.free{opacity:.4;align-items:center;justify-content:center;min-height:120px}"
    ".mc-ring{width:44px;height:44px;border-radius:50%;background:conic-gradient(var(--mc-cyan) calc(var(--v)*1%),var(--mc-line) 0)}"
    ".mc-track{display:flex;gap:3px}.mc-track i{flex:1;height:6px;border-radius:3px;background:var(--mc-line)}"
    ".mc-track i.on{background:var(--mc-mint)}"
    ".mc-pills{display:flex;flex-wrap:wrap;gap:4px}"
    ".mc-figures{display:flex;gap:12px;margin:0;font-size:0.8125rem;color:var(--muted)}"
    ".mc-footnote{font-size:0.75rem;color:var(--muted)}"
    ".mc-tag.fix{color:var(--mc-amber);border:1px solid var(--mc-amber);border-radius:999px;padding:1px 8px;align-self:flex-start}"
    # Needs you
    ".mc-needs{list-style:none;margin:0;padding:0;display:grid;gap:6px}"
    ".mc-needs li{display:grid;grid-template-columns:max-content max-content max-content minmax(0,1fr);gap:10px;"
    "font-size:0.8125rem;border-top:1px solid var(--mc-line);padding:5px 0}"
    ".mc-needs li:first-child{border-top:0}.mc-repo{font-family:var(--mono)}.mc-needs time,.mc-why{color:var(--muted)}"
    ".mc-needs-all{font-weight:650;color:var(--mc-amber);margin:10px 0 0}"
    # Throughput / tokens
    ".mc-chips-row{display:flex;flex-wrap:wrap;gap:6px;margin-bottom:8px}"
    ".mc-chip{border:1px solid var(--mc-line);border-radius:999px;padding:4px 12px;font:650 0.8125rem var(--sans);"
    "color:var(--muted);min-height:44px;display:inline-flex;align-items:center}"
    ".mc-chip.on{border-color:var(--mc-cyan);color:var(--mc-cyan)}"
    ".mc-bars{list-style:none;margin:0;padding:0;display:flex;align-items:flex-end;gap:3px;height:120px}"
    ".mc-bars.alt{display:none}"
    ".mc-bars:target{display:flex}.mc-bars:has(~ .mc-bars:target){display:none}.mc-bars:target ~ .mc-bars{display:none}"
    ".mc-bar{flex:1;display:flex;flex-direction:column;justify-content:flex-end;align-items:center;gap:4px;height:100%}"
    ".mc-bar i{display:block;width:100%;background:var(--mc-cyan);border-radius:4px 4px 0 0;height:calc(var(--v)*1%);animation:mc-grow .5s ease}"
    ".mc-bar:last-child i{background:var(--mc-mint)}.mc-bar span{font-size:0.75rem;color:var(--muted);writing-mode:vertical-rl}"
    "@keyframes mc-grow{from{height:0}}"
    ".mc-total{font:650 1rem var(--mono);margin:0 0 6px}"
    ".mc-token-rows{list-style:none;margin:0;padding:0;display:grid;gap:6px}"
    ".mc-token-rows li{display:grid;grid-template-columns:8em minmax(0,1fr) max-content;gap:8px;align-items:center;font-size:0.8125rem}"
    ".mc-token-rows i{display:block;height:8px;background:var(--mc-violet);border-radius:4px;width:calc(var(--v)*1%)}"
    ".mc-cache{display:flex;align-items:center;gap:10px;margin-top:12px;font-size:0.8125rem}"
    ".mc-gauge{width:44px;height:44px;border-radius:50%;background:conic-gradient(var(--mc-mint) calc(var(--v)*1%),var(--mc-line) 0)}"
    # Gates
    ".mc-gates{width:100%;border-collapse:collapse;font-size:0.8125rem}"
    ".mc-gates th{text-align:left;font-family:var(--mono);font-weight:650;padding:4px 8px 4px 0}"
    ".mc-cells{display:flex;gap:3px;flex-wrap:wrap}"
    ".mc-cell{width:12px;height:20px;border-radius:3px;background:var(--mc-line);display:inline-block}"
    ".mc-cell.pass{background:var(--mc-mint)}.mc-cell.fix-round{background:var(--mc-amber)}"
    ".mc-cell.blocked{background:var(--mc-pink)}.mc-cell.observer-failed{background:var(--mc-rose)}"
    ".mc-cell.skipped{border:1px dashed var(--mc-line);background:transparent}.mc-cell.no-run{background:var(--mc-line)}"
    # Quality
    ".mc-gauge-big{width:96px;height:96px;border-radius:50%;display:flex;flex-direction:column;align-items:center;"
    "justify-content:center;background:conic-gradient(var(--mc-mint) calc(var(--v)*1%),var(--mc-line) 0);margin-bottom:10px}"
    ".mc-gauge-big b{font:650 1.25rem var(--mono)}.mc-gauge-big small{font-size:0.75rem;color:var(--muted)}"
    ".mc-score-rows{list-style:none;margin:0;padding:0;display:grid;gap:4px;font-size:0.8125rem}"
    ".mc-note{font-size:0.8125rem;color:var(--muted)}"
    # Projects / add / config files
    ".mc-projects{display:grid;grid-template-columns:repeat(auto-fit,minmax(240px,1fr));gap:12px}"
    ".mc-project{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:14px;padding:14px;display:flex;flex-direction:column;gap:8px}"
    ".mc-project h3{margin:0;font:700 1rem var(--mono);overflow-wrap:anywhere}"
    ".mc-state{font-size:0.75rem;text-transform:uppercase;letter-spacing:.08em}"
    ".mc-state.running{color:var(--mc-mint)}.mc-state.stale{color:var(--mc-amber)}.mc-state.idle{color:var(--muted)}"
    ".mc-project dl{display:grid;grid-template-columns:repeat(4,max-content max-content);gap:2px 8px;margin:0;font-size:0.8125rem}"
    ".mc-project dt{color:var(--muted)}.mc-project dd{margin:0;font-family:var(--mono)}"
    ".mc-clean{display:flex;flex-direction:column;gap:2px;font-size:0.75rem;color:var(--muted)}"
    ".mc-clean i{display:block;height:6px;width:calc(var(--v)*1%);background:var(--mc-mint);border-radius:3px}"
    ".mc-actions{display:flex;gap:8px;flex-wrap:wrap;align-items:center}"
    ".mc-actions a,.mc-actions button{min-height:44px;display:inline-flex;align-items:center}"
    ".mc-add .addrow{display:flex;gap:8px;flex-wrap:wrap}"
    ".mc-add input{min-height:44px;flex:1;min-width:180px;background:var(--mc-panel);border:1px solid var(--mc-line);"
    "border-radius:10px;color:var(--mc-ink);padding:0 10px;font:400 1rem var(--sans)}"
    ".mc-config-files{list-style:none;margin:0;padding:0;display:grid;gap:8px;font-size:0.8125rem}"
    ".mc-config-files code{overflow-wrap:anywhere}"
    # Settings panels
    ".mc-facts-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:12px}"
    ".mc-fact{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:14px;padding:12px;display:flex;flex-direction:column;gap:4px}"
    ".mc-fact b{font:650 1.125rem var(--mono)}"
    ".mc-badge{font-style:normal;font-size:0.75rem;border:1px solid var(--mc-line);border-radius:999px;padding:1px 8px;align-self:flex-start;color:var(--muted)}"
    ".mc-badge.env{color:var(--mc-pink);border-color:var(--mc-pink)}.mc-badge.repo,.mc-badge.project{color:var(--mc-cyan);border-color:var(--mc-cyan)}"
    ".mc-badge.global{color:var(--mc-violet);border-color:var(--mc-violet)}.mc-badge.user-project{color:var(--mc-amber);border-color:var(--mc-amber)}"
    ".mc-profile-cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:12px}"
    ".mc-profile{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:16px;padding:14px;display:flex;flex-direction:column;gap:6px}"
    ".mc-profile.chosen{border-color:var(--mc-cyan);box-shadow:0 0 0 1px var(--mc-cyan) inset}"
    ".mc-profile.chosen .btn{color:var(--mc-cyan);border-color:var(--mc-cyan)}"
    ".mc-profile p{margin:0;font-size:0.8125rem;display:flex;gap:6px;align-items:center;flex-wrap:wrap}"
    ".mc-core{width:44px;height:44px;position:relative}.mc-core i{position:absolute;inset:0;border:2px solid var(--mc-violet);border-radius:50%;"
    "animation:mc-spin 8s linear infinite}.mc-core i:nth-child(2){inset:6px;animation-duration:6s}.mc-core i:nth-child(3){inset:12px;animation-duration:4s}"
    "@keyframes mc-spin{to{transform:rotate(360deg)}}"
    ".mc-profile.new{border-style:dashed;align-items:center;justify-content:center}"
    ".mc-plus{font-size:2rem;animation:mc-spin 6s linear infinite}"
    ".mc-stage-chip{font:650 0.75rem var(--mono);background:var(--mc-line);border-radius:999px;padding:1px 8px}"
    ".mc-cascade{list-style:none;margin:0;padding:0;display:grid;gap:2px;position:relative}"
    ".mc-cascade-row{display:grid;grid-template-columns:7em minmax(0,1fr) max-content;gap:10px;align-items:center;"
    "padding:6px 10px;border-left:2px solid var(--mc-line);font-size:0.8125rem}"
    ".mc-cascade-row.win{border-left-color:var(--mc-cyan);background:rgba(61,224,255,.06)}"
    ".mc-cascade-row.set{border-left-color:var(--mc-violet)}.mc-cascade-row.dim{opacity:.45}"
    ".mc-spark-path{height:2px;background:var(--mc-cyan);animation:mc-travel 2s linear infinite}"
    ".mc-stages-table{width:100%;border-collapse:collapse;font-size:0.8125rem}"
    ".mc-stages-table th,.mc-stages-table td{text-align:left;padding:6px 8px 6px 0;border-top:1px solid var(--mc-line)}"
    ".mc-switch{min-height:44px;min-width:44px;border:1px solid var(--mc-line);border-radius:999px;background:var(--mc-panel);color:var(--mc-ink);cursor:pointer}"
    ".mc-switch[aria-pressed=\"true\"]{background:var(--done-bg);color:var(--mc-mint);border-color:var(--mc-mint)}"
    ".mc-switch:disabled,.mc-switch[aria-disabled=\"true\"]{opacity:.5;cursor:not-allowed}"
    ".mc-always{color:var(--muted);font-size:0.8125rem}"
    ".mc-effort{display:inline-flex;gap:2px;margin-right:6px}.mc-effort i{width:6px;height:14px;border-radius:2px;background:var(--mc-line)}"
    ".mc-effort i.on{background:var(--mc-cyan)}"
    ".mc-drag{color:var(--muted);margin-left:6px}"
    ".mc-flow-strip{display:flex;flex-wrap:wrap;gap:6px;align-items:center;margin-bottom:10px;font-size:0.8125rem}"
    ".mc-repo-keys{font-size:0.8125rem;color:var(--muted)}"
    ".mc-observer,.mc-profile{min-width:0}"
    ".mc-observer{background:var(--mc-panel);border:1px solid var(--mc-line);border-radius:14px;padding:12px;margin-bottom:10px}"
    ".mc-rules{list-style:none;margin:6px 0;padding:0;display:flex;gap:6px;flex-wrap:wrap}"
    ".mc-rule{font-size:0.75rem;border-radius:999px;padding:1px 8px;border:1px solid var(--mc-line)}"
    ".mc-rule.fail{color:var(--mc-pink);border-color:var(--mc-pink)}.mc-rule.warn{color:var(--mc-amber);border-color:var(--mc-amber)}"
    ".mc-rule.attach{color:var(--mc-cyan);border-color:var(--mc-cyan)}"
    ".mc-spend{list-style:none;margin:8px 0 0;padding:0;display:grid;gap:6px;font-size:0.8125rem}"
    ".mc-spend li{display:grid;grid-template-columns:4em minmax(0,1fr) max-content;gap:8px;align-items:center;position:relative}"
    ".mc-spend i{display:block;height:10px;background:var(--mc-cyan);border-radius:5px;width:calc(var(--v)*1%)}"
    ".mc-spend li.warn i{background:var(--mc-amber)}.mc-spend li.budget-blocked i{background:var(--mc-pink)}"
    ".mc-spend li::after{content:\"\";position:absolute;left:calc(4em + 8px + calc(var(--v, 80) * 1%));top:0;height:100%;border-left:1px dashed var(--mc-amber)}"
    ".mc-sinks{display:flex;gap:8px;flex-wrap:wrap;margin-bottom:8px}"
    ".mc-sink{font-size:0.8125rem;border:1px solid var(--mc-line);border-radius:999px;padding:2px 10px;color:var(--muted)}"
    ".mc-sink.lit{border-color:var(--mc-mint);color:var(--mc-mint)}"
    ".mc-resolved input{min-height:44px;width:100%;margin-bottom:8px;background:var(--mc-panel);border:1px solid var(--mc-line);"
    "border-radius:10px;color:var(--mc-ink);padding:0 10px;font:400 1rem var(--sans)}"
    ".mc-resolved-table{width:100%;border-collapse:collapse;font-size:0.8125rem}"
    ".mc-resolved-table td,.mc-resolved-table th{text-align:left;padding:4px 8px 4px 0;border-top:1px solid var(--mc-line)}"
    ".mc-skills{list-style:none;margin:0;padding:0;display:grid;gap:4px;font-size:0.8125rem}"
    ".mc-skills s{color:var(--muted);margin-left:8px}"
    ".mc-savebar{position:sticky;bottom:0;display:flex;gap:10px;align-items:center;flex-wrap:wrap;z-index:20}"
    ".mc-savebar[hidden]{display:none}.mc-savebar button{min-height:44px;min-width:44px}"
    ".mc-live-reason{font-size:0.8125rem;color:var(--mc-amber)}"
    ".mc-empty{color:var(--muted);font-size:0.8125rem}"
    # The brand's dashed ring rotates.
    ".brand svg{animation:mc-spin 12s linear infinite}"
    # The primary button breathes.
    ".btn.primary{animation:mc-breathe 3s ease-in-out infinite}"
    "@keyframes mc-breathe{50%{box-shadow:0 0 0 6px rgba(61,224,255,.12)}}"
    # The live dot pulses.
    ".mc-dot,.livepill i,.mc-state.running{animation:mc-pulse 2s ease-in-out infinite}"
    "@keyframes mc-pulse{50%{opacity:.35}}"
    # Every control is at least 44 px.
    ".mc-part a,.mc-part button,.mc-part summary,.mc-part input,.mc-part select,.mc-savebar button{min-height:44px;min-width:44px}"
    # Responsive: the pipeline wraps, never scrolls sideways.
    "@media (max-width:1100px){.mc-kpis{grid-template-columns:repeat(3,minmax(0,1fr))}}"
    "@media (max-width:700px){.mc-kpis{grid-template-columns:1fr 1fr}.mc-node{min-width:0;flex:1 1 45%}"
    ".mc-stages-table .mc-switch{width:100%}}"
    # Motion is never required: everything above is off under reduce.
    "@media (prefers-reduced-motion:reduce){.mc-part *,.mc-savebar *,.brand svg,.btn.primary,.livepill i{animation:none!important;"
    "transition:none!important}.mc-ticker{max-height:none;overflow:visible}}"
    # The value classes behind the bars and rings (Deck.vc): the served pages
    # allow no inline styles, so a percentage travels as a class, not a
    # style="--v:N".
    + "".join(".v-%d{--v:%d}" % (i, i) for i in range(101))
)
