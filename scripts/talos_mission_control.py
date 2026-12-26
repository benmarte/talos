#!/usr/bin/env python3
"""talos_mission_control.py -- the Mission Control deck (#1359).

One renderer for the three pages the redesign covers: the Fleet view (`/`), a
project's Dashboard (its map page) and the Settings page. Every panel is a
`data-part` section so a test can find it, and every figure is a `data-*`
attribute with its value, so a test can compare it with a number worked out by
hand instead of scraping prose.

It only reads what Talos already writes:
  events.jsonl, state.json, the lane records, the map registry,
  pipeline-config.sh --show, the observer result files, quality/latest.json.

No new data is collected here: the helpers below sum, group and average the
records the run already produced. A panel tied to an unmerged feature (#1341,
#1352, #1354, #1355, #1356) reads that feature's data when it is present and
falls back as the design says when it is not.
"""

import html
import importlib.util
import json
import os
import re
import shlex
import stat
import subprocess
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
from urllib.parse import quote

import talos_events
import talos_ui
from talos_judge import (Judge, PASS_VERDICTS, PR_GATES, RUN_FAILURES, in_week, is_blocked, is_verdict, parse_stage_timeouts, parse_ts, read_events,
                         read_json, read_snapshot, default_stage_timeout)

HERE = os.path.dirname(os.path.abspath(__file__))

# The built-in flow, used when a project declares none (pipeline-next.py's
# FLOW_DEFAULT, kept in step by the "no declaration draws the default" test).
DEFAULT_FLOW = ("validator", "planner", "pm", "designer", "threat", "developer",
                "qa", "docs", "reviewer", "security", "adversarial")
FIX_VERDICTS = frozenset(("CHANGES", "FINDINGS", "RESTAMP_FAIL"))
BLOCK_VERDICTS = frozenset(("BLOCKED", "FAIL", "NEEDS_MORE_INFO", "SECURITY_THREAT"))
# The reason `talos.sh done` adds to the block when an observer failed a gate.
OBSERVER_REASON = re.compile(r"observer \S+(?:: \d+ new finding\(s\)| collect failed)")
# The events `notifications.events` can name that are no stage's own comment.
NOTIFY_EVENTS = ("merged", "blocked", "pr-opened", "issue-closed", "orchestrator", "info")
# The ticker's event kinds: (tag, tone). A gate's verdict is added by its word.
TICKER_KINDS = {"merged": ("MERGED", "mint"), "pr-opened": ("PR OPENED", "cyan"), "blocked": ("BLOCKED", "amber"),
                "budget-blocked": ("BUDGET", "rose"), "run_end": ("RUN END", "dim"), "scorer": ("SCORE", "violet")}
RECENT_DAYS = 30
VERDICT_CELLS = 14
# agents.roles.<role>.effort is an enum, not a number: the meter lights 1-4 bars.
EFFORT_BARS = {"low": 1, "medium": 2, "high": 3, "max": 4}


# When the helper calls of this thread's request must have ended (#1705): the
# server sets DUE.at; unset everywhere else.
DUE = threading.local()


def call_timeout(most=60):
    """The timeout of one helper call: `most`, cut to what is left before DUE.at.
    A page's calls together then end inside its limit, and one that hangs costs
    the page a few cells, not the server."""
    due = getattr(DUE, "at", None)
    return most if due is None else max(0, min(most, due - time.monotonic()))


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


def meta_piece(updated, reload_s=0):
    """The updated meta as the pages always wrote it (a literal
    `<span class="meta">updated`), inside its data-piece wrapper. `reload_s` is
    how often the page reloads itself, 0 for one that does not."""
    return ('<span data-piece="meta"><span class="meta">updated %s%s</span></span>'
            % (esc(updated), " \u00b7 reloads every %d s" % reload_s if reload_s else ""))


def lanes_piece(lanes, max_lanes):
    return ('<span class="livepill" data-piece="lanes-live"><i></i>%d / %d lanes live</span>'
            % (lanes, max_lanes or 4))


def header_extras(deck):
    """The header pieces the deck adds before the theme switch: the updated
    meta and the N / M lanes-live chip."""
    return (meta_piece(deck.now.strftime("%d %b %H:%M"))
            + lanes_piece(len(deck.lanes()), deck.max_lanes()))


def mask_url(value):
    """A URL's user info removed, as the settings page shows an endpoint: the
    deck never prints a credential the loader holds. An @ still there afterwards
    may end a password holding a / or ?, so the rest is withheld. A URL ends at
    the next :// or the `","` of a list."""
    def one(found):
        rest = found.group(1)
        return "://" + ("[withheld]" if "@" in rest else rest)
    return re.sub(r"""://(?:[^/?]*@)?((?:(?!://|["']\s*,\s*["']).)*)""", one, str(value or ""), flags=re.S)


def shown_value(key, value):
    """A resolved value as the settings page lists it. runner_args and
    notifications.cmd go to a command line and may hold a literal key, so the
    first is only counted and the second only said to be set."""
    if value and key.rsplit(".", 1)[-1] == "runner_args":
        return plural(len(value.split("\\n")), "argument")
    if value and key == "notifications.cmd":
        return "set"
    return mask_url(value)


def num(value):
    return isinstance(value, int) and not isinstance(value, bool)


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


def events_log(state, show):
    """The events log of a checkout, "" for none, by the writers' rule
    (pipeline-paths.sh): `events.path` as it is when absolute, else under the git
    common dir `state` sits in, which it may not leave. With no `--show` answer
    it is the default."""
    path = (show.get("events.path") or ("talos/events.jsonl",))[0]
    if not path or os.path.isabs(path):
        return path
    return "" if os.path.normpath(path).split(os.sep)[0] == os.pardir else os.path.join(os.path.dirname(state), path)


def titles_dir():
    """Where `talos.sh map` caches issue titles (pipeline-meta.sh)."""
    return os.path.join(os.environ.get("XDG_RUNTIME_DIR") or os.path.join(os.path.expanduser("~"), ".cache"),
                        "talos", "meta")


def title_of(titles, slug, n):
    """The cached title of an issue, "" when there is none."""
    if not titles:
        return ""
    key = re.sub(r"[^A-Za-z0-9_-]", "_", slug or "cwd")
    path = os.path.join(titles, "%s.issue.%d" % (key, n))
    try:
        if os.path.isfile(path) and not os.path.islink(path):
            with open(path, errors="replace") as f:
                first = f.read(300).splitlines()[0] if os.path.getsize(path) else ""
            # A GitHub error body that an older reader cached is not a title (#886).
            return "" if first.startswith("{") or '"documentation_url"' in first else first
    except (OSError, IndexError):
        pass
    return ""


def registry(home):
    found = read_json(os.path.join(home, "maps", "index.json"), {})
    return {k: v for k, v in found.items() if isinstance(v, dict)} if isinstance(found, dict) else {}


def run_lines(argv, cwd, env=None):
    try:
        done = subprocess.run(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=call_timeout())
    except (OSError, subprocess.TimeoutExpired):
        return []
    if done.returncode:
        return []
    return done.stdout.decode("utf-8", "replace").splitlines()


def show_map(root, config_sh=None, env=None, ask=None, profiles=False):
    """`pipeline-config.sh --show`'s every line as {key: (value, layer)}: the
    default layer kept, so a panel can show a default and name it. `ask(argv,
    root, env)` is the server's kept answer (talos_ui_answers.py)."""
    argv = ["bash", config_sh or os.path.join(HERE, "pipeline-config.sh"), "--show"]
    if profiles:
        argv.append("--profiles")
    if ask:
        done = ask(argv, root, dict(os.environ if env is None else env))
        lines = done[1].splitlines() if done and done[0] == 0 else []
    else:
        lines = run_lines(argv, root, env)
    out = {}
    for line in lines:
        fields = line.split("\t")
        if len(fields) == 3:
            out[fields[0]] = (fields[1], fields[2])
    return out


# The role cells `pipeline-agent.sh --resolve-roles` answers.
RESOLVED_COLUMNS = ("model", "runner", "effort")


def parse_roles(text):
    """`pipeline-agent.sh --resolve-roles`' records into {role: {column: value}}.
    Each role is five NUL-separated fields: the role, its `--resolve` exit code,
    the `runner=… model=… effort=…` line, its `--check-effort` exit code and a
    notice. A role the resolver could not resolve gets no entry, so its cells
    keep the config chain rather than going blank."""
    out = {}
    fields = (text or "").split("\0")
    for i in range(0, len(fields) - 4, 5):
        role, rc, line = fields[i], fields[i + 1], fields[i + 2]
        if role and rc == "0":
            hits = {name: re.search(r"(?:^| )%s=(\S*)" % name, line) for name in RESOLVED_COLUMNS}
            out[role] = {name: hit.group(1) if hit else "" for name, hit in hits.items()}
    return out


_NEXT = {}  # pipeline-next.py, loaded once per path: the flow's one validator


def flow_of(show, next_py=None):
    """(stages, when, problem) of a checkout's flow (#1354), from its `--show`
    answer: no second config read. pipeline-next.py's resolve_flow decides, so
    the page and a run accept the same flows. `problem` is its reason for
    refusing one; the page then draws the stages as they were declared."""
    def listed(key):
        return [s for s in re.split(r"\\n|\n", (show.get(key) or ("",))[0]) if s]

    def read(key):
        if key != "pipeline.stage_when":
            return "\n".join(listed(key))
        lead = key + "."
        # --show lists a mapping by its leaves; a value that is none is refused.
        leaves = {k[len(lead):]: listed(k) for k in show if k.startswith(lead)}
        return json.dumps(leaves) if leaves else (show.get(key) or ("",))[0]
    path = next_py or os.path.join(HERE, "pipeline-next.py")
    try:
        if path not in _NEXT:
            spec = importlib.util.spec_from_file_location("talos_pipeline_next", path)
            module = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(module)
            _NEXT[path] = module  # only once it is whole: projects are read side by side
        stages, when, error = _NEXT[path].resolve_flow(read)
    except (OSError, ImportError, SyntaxError, AttributeError, TypeError):  # an older install's router
        return listed("pipeline.stages") or list(DEFAULT_FLOW), {}, ""
    if error:
        return listed("pipeline.stages") or list(stages), {}, "flow-invalid reason=%s stage=%s" % error
    return list(stages), when, ""


def as_int(value, default=0):
    try:
        return int(str(value).strip())
    except (TypeError, ValueError):
        return default


# ── what the event log says ──────────────────────────────────────────────────

def observer_failures(events):
    """The indexes of the gate verdicts an observer turned from a pass into a
    fail. `talos.sh done` writes the failing verdict under the gate's own
    passing summary, then a block that names the observer."""
    out, last = set(), {}
    for i, e in enumerate(events):
        issue = e.get("issue")
        if not num(issue):
            continue
        if is_verdict(e):
            said = re.match(r"\W*([A-Z_]+)", str(e.get("summary") or ""))
            failed = str(e["verdict"]) in ("CHANGES", "FINDINGS", "FAIL")
            last[issue] = i if failed and not (said and said.group(1) in FIX_VERDICTS | BLOCK_VERDICTS) else None
        elif e.get("event") == "blocked" and last.get(issue) is not None:
            if OBSERVER_REASON.search(str(e.get("summary") or "")):
                out.add(last[issue])
            last[issue] = None
    return out


# ── one project's records ────────────────────────────────────────────────────

def observer_results(state):
    """{(issue, role, observer): (mtime, finding count)} under
    <state>/observers (#1341): <issue>/<role>/results/<name>.json, one per
    observer a finished stage ran, and <issue>/last.json. The newer wins."""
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
        if not re.fullmatch("[0-9]+", issue):
            continue
        for role in listing(os.path.join(root, issue)):
            folder = os.path.join(root, issue, role)
            if role == "last.json":
                take(folder, issue)
                continue
            folder = os.path.join(folder, "results")
            for name in listing(folder):
                if name.endswith(".json"):
                    take(os.path.join(folder, name), issue, role, name[:-len(".json")])
    return out


def observer_last(results):
    """{observer: (its newest result in words, the tone)} of observer_results().
    An observer no record names is absent: nothing is known about it, which is
    not the same as clean."""
    newest = {}
    for (issue, role, name), (mtime, count) in results.items():
        if name not in newest or mtime >= newest[name][0]:
            newest[name] = (mtime, count, issue, role)
    return {name: ("%s \u00b7 #%d %s" % ("%d finding%s" % (count, "" if count == 1 else "s") if count else "clean",
                                         issue, role), "amber" if count else "mint")
            for name, (_mtime, count, issue, role) in newest.items()}


def _quality_report(project):
    """Only the latest report's window and counts, never free text or paths."""
    try:
        folder = os.open(os.path.join(project.state, "quality"), os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            fd = os.open("latest.json", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=folder)
        finally:
            os.close(folder)
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or not 0 < info.st_size <= 64 * 1024:
                return ""
            raw = os.read(fd, info.st_size + 1)
        finally:
            os.close(fd)
        if len(raw) != info.st_size:
            return ""
        report = json.loads(raw.decode("utf-8"))
        if (not isinstance(report, dict) or not num(report.get("version")) or report["version"] != 1
                or report.get("repo") != project.slug):
            return ""
        end = report.get("period_end")
        if not isinstance(end, str):
            return ""
        when = datetime.fromisoformat(end)
        if when.tzinfo is None or when.isoformat() != end:
            return ""
    except (OSError, ValueError, RecursionError):
        return ""

    merged, scores = report.get("merged"), report.get("scores")
    judging = report.get("judging", {})
    if not isinstance(judging, dict):
        return ""
    recorded, skipped, failed = (judging.get(k, 0) for k in ("recorded", "skipped", "failed"))
    if not all(num(v) and 0 <= v <= 2**31 - 1 for v in (merged, scores, recorded, skipped, failed)):
        return ""
    results = ["%d %s" % (n, label) for n, label in
               ((recorded, "recorded"), (skipped, "skipped"), (failed, "failed")) if n]
    return ('<div class="mc-report" data-merged="%d" data-scores="%d"><b>Latest report</b>'
            '<p class="mc-note">Window ending <time datetime="%s">%s</time></p>'
            '<p>%d merged · %s</p>%s</div>'
            % (merged, scores, end, when.date().isoformat(), merged, plural(scores, "score"),
               '<p class="mc-note">Judging · %s</p>' % " · ".join(results) if results else ""))


def judge_score(event):
    """A scorer event's score, or None: anything but a number from 0 to 1 is no
    score."""
    score = talos_events.number(event.get("score")) if event.get("event") == "scorer" else None
    return score if score is not None and score <= 1 else None


def judged(state, events, show, now, shared=()):
    """The Judge of one checkout's records: the rules its page reads (#1359)."""
    def seconds(key):
        return (show.get(key) or ("",))[0]
    timeouts = ["default=%s" % seconds("agents.stage_timeout_s")] + [
        "%s=%s" % (role, seconds("agents.roles.%s.stage_timeout_s" % role)) for role in DEFAULT_FLOW]
    judge = Judge()
    judge.read_records(events, read_snapshot(os.path.join(state, "state.json")), os.path.join(state, "lanes"),
                       parse_stage_timeouts(",".join(timeouts)), now)
    if shared:
        judge.include_lanes(shared)
    judge.judge()
    return judge


def records(root, show):
    """One checkout's records, from files a run already wrote, read by the
    config answers (`show`) the settings page already holds."""
    state = git_state_dir(root)
    events = read_events(events_log(state, show))
    return {"events": events, "judge": judged(state, events, show, now_utc()),
            "observer_last": observer_last(observer_results(state))}


class Project:
    """One registered checkout's records. Nothing here writes: the constructor
    only reads the files a run already left behind. `links(project)` answers the
    provider's link shapes (talos-map.py's Links), or None. `events` is the log
    the caller resolved ("" for none), None to find it here; `env` is the
    environment the config is asked in, None for this process's own."""

    def __init__(self, slug, root, now, config_sh=None, next_py=None, events=None, state=None, links=None, titles=None, env=None,
                 ask=None, page=None, snapshots=None, shared=()):
        self.slug, self.root, self.now = slug, root, now
        self.state = state or git_state_dir(root)
        self.show = page.show if page is not None and page.show is not None else show_map(root, config_sh, env, ask)
        self.log = events_log(self.state, self.show) if events is None else events
        # Judge.events is issue-only. The deck also needs run_end, scores and
        # token usage with no issue, from the very same point in the log.
        self.events = page.log_events if page is not None else read_events(self.log, snapshots)
        self.observer_failed = {id(self.events[i]) for i in observer_failures(self.events)}
        self.stages, self.when, _ = flow_of(self.show, next_py)
        self.judge = page if page is not None else judged(self.state, self.events, self.show, now, shared)
        self.lanes, self.places = self.judge.lanes, self.judge.places()
        self.observers = observer_results(self.state)
        self.links = links(self) if links else None
        self.titles = titles_dir() if titles is None else titles

    def cfg(self, key, default=""):
        return (self.show.get(key) or ("",))[0] or default

    def max_lanes(self):
        return as_int(self.cfg("run.max_lanes", 4), 4)

    def title(self, issue):
        # The cache is keyed owner/name, the slug's last two parts.
        return title_of(self.titles, "/".join(self.slug.split("/")[-2:]), issue)

    def issue_url(self, issue):
        return self.links.issue(issue) if self.links else ""

    def resolved(self, role):
        """What a role runs with, by pipeline-agent.sh's _rp_val: its own key,
        else the profile it borrows, else the shared key. Read from the `--show`
        snapshot, which has the active profile folded in. A run redraws the map
        as each stage starts, so this never asks pipeline-agent.sh, which may
        call a model gateway."""
        own, other = "agents.roles.%s." % role, self.cfg("agents.roles.%s.profile" % role)
        lent = "agents.profiles.%s." % other
        return {name: self.cfg(own + name) or (
            self.cfg("%sroles.%s.%s" % (lent, role, name)) or self.cfg(lent + name) if other else self.cfg("agents." + name))
            for name in RESOLVED_COLUMNS}

    def running(self):
        return self.judge.run_is_going()

    def collect(self):
        return self.judge.col

    def in_flight(self):
        """The issues in progress: not stuck, not merged."""
        return self.judge.by_state["In progress"]

    def issue_tokens(self, issue):
        """The tokens the issue's finished stages recorded. The stage running
        now has no event yet: it reports its tokens when it ends."""
        return sum(e["tokens"] for e in self.judge.by_issue.get(issue, ()) if num(e.get("tokens")))

    def observer_pairs(self, issue=None, role=None):
        """[(observer, finding count)] of the results for an issue, or for the
        issues in flight at a stage: a merged issue's last result stays on disk."""
        return [(name, count) for (n, r, name), (_mtime, count) in sorted(self.observers.items())
                if (n in self.places if issue is None else n == issue) and (role is None or r == role)]


# ── the deck ────────────────────────────────────────────────────────────────

# The canvas's short stage names; a stage a project adds keeps its own name.
STAGE_NAMES = {"validator": "Validate", "planner": "Plan", "pm": "Spec", "designer": "Design", "threat": "Threat",
               "developer": "Build", "qa": "QA", "docs": "Docs", "reviewer": "Review",
               "security": "Security", "adversarial": "Adversarial"}
# The colour each stage's lane card wears (a c-<tone> class, see MC_CSS).
STAGE_TONES = {"validator": "mint", "planner": "blue", "pm": "violet", "designer": "cyan", "threat": "rose",
               "developer": "cyan", "qa": "blue", "docs": "mint", "reviewer": "violet",
               "security": "violet", "adversarial": "rose"}
GATE_LEGEND = (("pass", "PASS · APPROVED · CLEAR"), ("fix-round", "CHANGES · FINDINGS (fix round)"),
               ("blocked", "BLOCKED · FAIL"), ("observer-failed", "observer failed it"),
               ("skipped", "skipped: condition not met"), ("no-run", "no run"))
RANGES = (("7D", 7), ("14D", 14), ("30D", 30))
NODE_CHIPS = 4       # issue chips one pipeline node lists before "+N more"
NEEDS_SHOWN = 5      # blocked issues shown before the rest fold away
FREE_SHOWN = 4       # free-slot cards the fleet draws before one line counts the rest


def run_command(home):
    """The command that starts a run, with the scripts installed in `home`."""
    script = os.path.join(home, "scripts", "talos.sh")
    shown = home_path(script) if os.path.isfile(script) else "~/.talos/scripts/talos.sh"
    return "bash %s run" % (shown if re.fullmatch(r"~?[\w./-]+", shown, re.ASCII) else shlex.quote(script))


PLAY_SVG = ('<svg class="mc-ico" width="12" height="12" viewBox="0 0 12 12" aria-hidden="true">'
            '<path d="M3 1.5l7 4.5-7 4.5z" fill="currentColor"/></svg>')
EYE_SVG = ('<svg class="mc-ico" width="12" height="12" viewBox="0 0 10 10" aria-hidden="true">'
           '<circle cx="5" cy="5" r="4" fill="none" stroke="currentColor" stroke-width="1.4"/>'
           '<circle cx="5" cy="5" r="1.5" fill="currentColor"/></svg>')


def stage_name(stage):
    return STAGE_NAMES.get(stage) or stage.replace("_", " ").replace("-", " ").capitalize()


def plural(n, word):
    return "%d %s%s" % (n, word, "" if n == 1 else "s")


def duration(seconds):
    """Seconds as the deck words them: 45s, 22m, 1h 05m."""
    seconds = max(0, int(seconds))
    if seconds < 60:
        return "%ds" % seconds
    if seconds < 3600:
        return "%dm" % (seconds // 60)
    return "%dh %02dm" % (seconds // 3600, seconds % 3600 // 60)


def vc(n):
    """The CSP-safe stand-in for an inline custom property: class v-<n>
    (v-0..v-100 are defined in MC_CSS). The served pages allow no inline
    styles, so a bar or ring carries its value as a class."""
    return "v-%d" % int(max(0, min(100, n)))


def ring_svg(size, radius, width, percent, label, text="", cls=""):
    """A progress ring. Its length is an SVG attribute, which the pages'
    policy allows, not a style."""
    around = 2 * 3.14159265 * radius
    mid = size / 2.0
    return ('<svg class="mc-ringsvg %s" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">'
            '<circle class="track" cx="%g" cy="%g" r="%g" stroke-width="%g"/>'
            '<circle class="arc" cx="%g" cy="%g" r="%g" stroke-width="%g" stroke-dasharray="%.1f %.1f" '
            'transform="rotate(-90 %g %g)"/>%s</svg>'
            % (cls, size, size, size, size, esc(label), mid, mid, radius, width, mid, mid, radius, width,
               around * max(0, min(100, percent)) / 100.0, around + 1, mid, mid,
               '<text x="%g" y="%g" text-anchor="middle">%s</text>' % (mid, mid + 5, esc(text)) if text else ""))


def cell_state(verdict, observer_failed=False):
    """A verdict's Gate verdicts cell, or None for a word that is no verdict."""
    if observer_failed:
        return "observer-failed"
    if verdict in PASS_VERDICTS:
        return "pass"
    if verdict in FIX_VERDICTS:
        return "fix-round"
    if verdict in BLOCK_VERDICTS:
        return "blocked"
    return None


def run_state(run):
    """(key, words, next step) of a run-control record. Its status proves the
    driver is alive or not; its stage says what the driver last began. A wait is
    never work, and an ended run is never live."""
    stage, result = run["stage"], run["result"]
    if run["status"] in ("Running", "Stop requested") and not result:
        if stage in ("ci", "wait-ci", "wait-ci-pending"):
            return "waiting-ci", "Waiting for CI", ""
        if stage in ("wait-blocked", "wait-owner", "wait-human-merge"):
            return "blocked", "Blocked: waiting for a person", "See Needs you, or the pull request to merge."
        if stage == "wait-state-unavailable":
            return "state-unavailable", "State unavailable: retrying", RUN_FAILURES["state-unavailable"][1]
        if stage == "wait-none":
            return "idle", "Idle: no work found", ""
        if stage.startswith("wait-"):
            return "waiting", "Waiting", ""
        return ("starting", "Starting", "") if stage == "admitted" else ("active", "Driver active", "")
    reason = result.partition(":")[2]
    if reason in RUN_FAILURES:
        return (reason,) + RUN_FAILURES[reason]
    if run["status"] == "Failed":
        return "failed", "Failed startup" if stage == "admitted" else "Failed", "Read the private log, then run again."
    if run["status"] in ("Interrupted", "Stale", "Stop failed"):
        return "interrupted", "Not confirmed live", "Check the checkout for unfinished work before running again."
    return "ended", "", ""


class LiveProject:
    """Only the live facts. No root, settings, controls or checkout reads."""

    def __init__(self, slug, lanes):
        self.slug, self.lanes = slug, lanes
        self.places = {lane["issue"]: lane["role"] for lane in lanes}


class Deck:
    """The Mission Control deck for one scope: the fleet (no `only`) or one
    project's Dashboard (`only` = slug). `env_of(slug)` is the environment a
    fleet project's config is asked in."""

    def __init__(self, home, now, only=None, config_sh=None, next_py=None,
                 roots=None, events=None, state=None, links=None, titles=None, scope=None, env_of=None, ask=None,
                 live=True, saved=False, page=None, snapshots=None, shared=None):
        self.home, self.now, self.only, self.scope = home, now, only, scope
        self.saved = saved  # the page written to disk: no form, no control that needs the server (#1440)
        self.live = live  # a served page, whose times /live.js counts on (#1415)
        self.entries = entries = registry(home)
        shared = shared or {}
        if only:
            slugs = [only]
        else:
            slugs = sorted(entries, key=lambda s: str(entries[s].get("updated") or ""), reverse=True)
        self.slugs, found, self.gone = slugs, [], []
        for slug in slugs:
            root = str((entries.get(slug) or {}).get("root") or "")
            if roots and slug in roots:
                root = roots[slug]
            if root and os.path.isdir(root):
                found.append((slug, root))
            elif not only:
                self.gone.append(slug)

        if page is None and snapshots is None:
            snapshots = {}
        due = getattr(DUE, "at", None)

        def read(one):
            DUE.at = due  # the pool's thread works for this request
            return Project(one[0], one[1], now, config_sh, next_py, events=events if only else None,
                           state=state if only else None, links=links, titles=titles,
                           env=env_of(one[0]) if env_of else None, ask=ask, page=page, snapshots=snapshots,
                           shared=shared.get(one[0]))
        if len(found) < 2:
            self.projects = [read(one) for one in found]
        else:
            with ThreadPoolExecutor(max_workers=8) as pool:
                self.projects = list(pool.map(read, found))
        # Only registered projects participate in config, history and controls.
        self.visitors = []
        if shared and not only:
            known = {p.slug for p in self.projects}
            self.visitors = [LiveProject(slug, lanes) for slug, lanes in shared.items() if slug not in known]
        self.visible = self.projects + self.visitors if self.visitors else self.projects
        self.all_events = [(p, e) for p in self.projects for e in p.events]
        self.all_events.sort(key=lambda pe: str(pe[1].get("ts") or ""))
        self._totals()

    # ── common facts ────────────────────────────────────────────────────────
    def lanes(self):
        return [(p, rec) for p in self.visible for rec in p.lanes]

    def max_lanes(self):
        return sum(p.max_lanes() for p in self.projects) if self.projects else 0

    def running(self):
        return bool(self.visitors) or any(p.running() for p in self.projects)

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
        for p in self.visitors:
            seen.update(p.places.values())
        union = [s for s in DEFAULT_FLOW if s in seen]
        return union + extra

    def when(self):
        out = {}
        for p in self.projects:
            for stage, conds in p.when.items():
                out.setdefault(stage, conds)
        return out

    def places(self):
        """[(project, issue, stage)] of the issues in flight or stuck; the stage
        is one the flow draws, "merge", or "" for an issue no record places."""
        flow = set(self.flow())
        return [(p, issue, stage if stage in flow or stage == "merge" else "")
                for p in self.visible for issue, stage in sorted(p.places.items())]

    def blocked(self):
        """[(project, issue, since, why)] of the issues that wait on a person,
        oldest first, by the rules the project page reads (talos_judge.py)."""
        out = [(p, n, p.judge.stuck_at(n), p.judge.stuck_reason(n))
               for p in self.projects for n in p.judge.by_state["Stuck"]]
        out.sort(key=lambda row: (row[2] is None, row[2] or datetime.max.replace(tzinfo=timezone.utc)))
        return out

    def ci_waits(self):
        """[(project, issue)] of the PRs that wait for CI with no lane on them."""
        return [(p, n) for p in self.projects for n in sorted(p.judge.ci_waits)]

    def merges(self):
        """[(project, when, issue or None)] of every merge the records know."""
        return [(p, ts, n) for p in self.projects for ts, n in p.judge.merges()]

    # ── aggregates (AC3) ────────────────────────────────────────────────────
    def days(self, count=RECENT_DAYS):
        today = self.now.replace(hour=0, minute=0, second=0, microsecond=0)
        return [(today - timedelta(days=count - 1 - i)).date().isoformat() for i in range(count)]

    def merged_by_day(self, count=RECENT_DAYS):
        found = {d: 0 for d in self.days(count)}
        for _, ts, _ in self.merges():
            if ts.date().isoformat() in found:
                found[ts.date().isoformat()] += 1
        return found

    def _totals(self):
        """One pass for the charts and every project card, not one fleet scan
        per card. Recompute calendar windows even when the log hasn't changed."""
        self.daily, self.by_role, self.durations = {}, {}, {}
        self.cached = self.runs = 0
        for p in self.projects:
            p.last, p.week_tokens = None, 0
        for p, e in self.all_events:
            self.runs += e.get("event") == "stage_complete"
            ts = parse_ts(e.get("ts"))
            if not ts:
                continue
            if not p.last or ts > p.last:
                p.last = ts
            tokens = e.get("tokens")
            if num(tokens):
                day = ts.date().isoformat()
                self.daily[day] = self.daily.get(day, 0) + tokens
            if not in_week(ts, self.now):
                continue
            if num(e.get("cache_read_tokens")):
                self.cached += e["cache_read_tokens"]
            role = str(e.get("role") or e.get("stage") or "?")
            if num(tokens):
                p.week_tokens += tokens
                self.by_role[role] = self.by_role.get(role, 0) + tokens
            if num(e.get("duration_s")):
                count, total = self.durations.get(role, (0, 0))
                self.durations[role] = count + 1, total + e["duration_s"]

    def tokens_by_day(self, count=RECENT_DAYS):
        return {day: self.daily.get(day, 0) for day in self.days(count)}

    def tokens_by_role(self):
        return dict(sorted(self.by_role.items(), key=lambda kv: (-kv[1], kv[0])))

    def cache_share(self):
        """Cache reads as a share of the week's stage tokens plus cache reads."""
        total = sum(self.by_role.values()) + self.cached
        return int(round(100.0 * self.cached / total)) if total else 0

    def avg_duration(self):
        return {role: int(round(total / float(count))) for role, (count, total) in sorted(self.durations.items())}

    def merged_rounds(self, project=None):
        """{(slug, issue): its fix rounds} of the issues merged in the last
        seven days, counted per project: two may both have an issue 12. A merge
        another machine made has no rounds here to count."""
        return {(p.slug, n): p.judge.rounds[n] for p in ([project] if project is not None else self.projects)
                for n in p.judge.recent if n not in p.judge.elsewhere}

    def merged_no_fix_share(self, project=None):
        """The share of the week's merged issues that took no fix round, as a
        percent. With `project`, that checkout's own, for its card."""
        rounds = self.merged_rounds(project)
        return int(round(100.0 * sum(1 for n in rounds.values() if not n) / len(rounds))) if rounds else 0

    def verdicts(self, stage, limit=VERDICT_CELLS):
        """The stage's last cells, [(state, event)]. A run writes two records per
        stage: `stage_complete`, whose PASS only says the command ended, then the
        role's own event with the gate's verdict. The second is the verdict; docs
        and pm finish with none, which is a pass. The first counts only when the
        command failed and no own event followed, or that project's issue has no
        own event for the stage.
        An issue that merged without a conditional stage's verdict skipped it."""
        own, ended, merged = [], {}, []
        for at, (p, e) in enumerate(self.all_events):
            if e.get("event") == "merged" and num(e.get("issue")) and p.when.get(stage) and stage in p.stages:
                merged.append((at, p, e))
            if stage not in (e.get("role"), e.get("stage")) or e.get("event") in ("stage_start", "scorer"):
                continue
            said, key = str(e.get("verdict") or ""), (p.slug, e.get("issue"))
            if e.get("event") == "stage_complete":
                ended.setdefault(key, []).append((at, p, e, cell_state(said)))
                continue
            state = "blocked" if is_blocked(e) else cell_state(said, id(e) in p.observer_failed) or (
                "pass" if e.get("event") == stage and not said and stage not in PR_GATES else "")
            if state:
                own.append((at, p, e, state))
                if ended.get(key):
                    ended[key].pop()
        owned = {(p.slug, e.get("issue")) for _, p, e, _ in own}
        left = [one for key, rows in ended.items() for one in rows
                if one[3] and (one[3] != "pass" or key not in owned)]
        ran = own + left
        seen = {(p.slug, e.get("issue")) for _, p, e, _ in ran}
        ran += [(at, p, e, "skipped") for at, p, e in merged if (p.slug, e["issue"]) not in seen]
        return [(state, e) for _, _, e, state in sorted(ran, key=lambda one: one[0])][-limit:]

    def scorers(self):
        """{scorer slug: its scorer.json} of the scope's projects (#1352)."""
        out = {}
        for p in self.projects:
            folder = os.path.join(p.root, "scorers")
            try:
                names = sorted(os.listdir(folder))
            except OSError:
                continue
            for name in names:
                if not re.fullmatch("[a-z][a-z0-9-]*", name):
                    continue  # pipeline-score.sh runs no such folder
                found = read_json(os.path.join(folder, name, "scorer.json"), None)
                if isinstance(found, dict):
                    out.setdefault(name, found)
        return out

    def scores(self):
        """The sampled scorer events (#1352) as [{stage, profile, model, score}].
        The event names its stage, or its scorer grades one role only."""
        out, rubrics = [], self.scorers()
        for _, e in self.all_events:
            score = judge_score(e)
            if score is None:
                continue
            roles = (rubrics.get(str(e.get("scorer") or "")) or {}).get("roles")
            stage = e.get("stage") or (roles[0] if isinstance(roles, list) and len(roles) == 1 else "several stages")
            out.append({"stage": str(stage), "profile": str(e.get("stage_profile") or "none"),
                        "model": str(e.get("model") or "unknown"), "score": float(score)})
        return out

    # ── markup helpers ──────────────────────────────────────────────────────
    @staticmethod
    def part(name, inner, cls="mc-panel"):
        # mc-sec-<name>, not mc-<name>: the inner element of a part often
        # carries the plain name (the ticker's list, the lanes list), and a
        # shared class made the section inherit its child's rule.
        return '<section class="mc-part mc-sec-%s %s" data-part="%s" id="part-%s">%s</section>' % (
            name, cls, name, name, inner)

    @staticmethod
    def head(title, note=""):
        return '<div class="mc-head"><h2>%s</h2>%s</div>' % (
            esc(title), '<span class="mc-note">%s</span>' % esc(note) if note else "")

    @staticmethod
    def spark(values):
        """A filled sparkline that draws itself in, the canvas's 240 x 52."""
        values = values or [0]
        top, low = max(values), min(values)
        step = 240.0 / max(1, len(values) - 1)
        line = " ".join("%s%.1f %.1f" % ("L" if i else "M", i * step, 46 - (v - low) / float((top - low) or 1) * 38)
                        for i, v in enumerate(values))
        return ('<svg class="mc-spark" viewBox="0 0 240 52" preserveAspectRatio="none" data-values="%s" '
                'aria-hidden="true"><path class="area" d="%s L240 52 L0 52 Z"/><path class="line" d="%s"/></svg>'
                % (",".join(str(v) for v in values), line, line))

    def observer_badge(self, found):
        """The amber badge of [(observer, findings)]: whose, and how many."""
        found = [(name, n) for name, n in found if n]
        if not found:
            return ""
        total = sum(n for _, n in found)
        names = sorted({name or "observer" for name, _ in found})
        return ('<span class="mc-obs-badge" data-observer="%d" title="observer findings">%s%s · %d</span>'
                % (total, EYE_SVG, esc(names[0] if len(names) == 1 else plural(len(names), "observer")), total))

    @staticmethod
    def run_menu(label, root, cls, command):
        """The run control. Nothing on this server starts a run: the menu shows
        the command, and where to run it, instead of a button that cannot."""
        return ('<details class="mc-menu %s"><summary aria-label="%s">%s%s</summary><div class="mc-pop">'
                '<p>Runs start in a terminal%s</p><code>%s</code></div></details>'
                % (cls, esc(label), PLAY_SVG, "" if cls == "icon" else "<span>%s</span>" % esc(label),
                   ":" if root else ", in the project's folder:",
                   esc(("cd %s && " % shlex.quote(root) if root else "") + command)))

    # ── the parts ──────────────────────────────────────────────────────────
    def ticker_rows(self):
        """The last 16 events worth a line: a merge, a PR, a block, a run's
        end, a score, an observer, a gate's verdict. A stage's start and its
        `stage_complete` twin say nothing the verdict does not."""
        rows = []
        for p, e in reversed(self.all_events):
            kind, verdict = str(e.get("event") or ""), str(e.get("verdict") or "")
            if kind not in TICKER_KINDS and "observer" not in kind and (
                    kind == "stage_complete" or not cell_state(verdict)):
                continue
            if kind in TICKER_KINDS:
                tag, tone = TICKER_KINDS[kind]
            elif "observer" in kind:
                tag, tone = "OBSERVER", "amber"
            else:
                tone = {"pass": "mint", "fix-round": "amber"}.get(cell_state(verdict), "pink")
                tag = "%s %s" % (str(e.get("role") or e.get("stage") or "").upper(), verdict.replace("_", " "))
            line = " ".join(str(e.get("summary") or e.get("details") or "").split())
            line = re.sub(r"^%s[:,]?\s*" % re.escape(verdict), "", line) if verdict else line
            if kind == "run_end" and not line:
                line = verdict
            if kind == "scorer" and not line:
                line = "%s %s" % (e.get("scorer") or "", e.get("score"))
            where = " ".join(x for x in ("" if self.only else p.slug,
                                         "#%d" % e["issue"] if num(e.get("issue")) else "") if x)
            rows.append((e, kind, tag, tone, " · ".join(x for x in (where, line[:90]) if x)))
            if len(rows) == 16:
                break
        return rows

    def ticker_html(self):
        items = "".join(
            '<li data-kind="%s"><time>%s</time><i class="mc-dot c-%s"></i><b class="c-%s">%s</b><span>%s</span></li>'
            % (esc(kind), parse_ts(e.get("ts")).strftime("%H:%M") if parse_ts(e.get("ts")) else "--:--",
               tone, tone, esc(tag.strip()), esc(line))
            for e, kind, tag, tone, line in self.ticker_rows()) or "<li><span>No events recorded yet</span></li>"
        # The second copy makes the loop seamless; it says nothing new, so a
        # screen reader skips it and reduced motion drops it.
        return self.part("ticker", '<h2 class="mc-sr">Recent events</h2><div class="mc-marquee"><ul>%s</ul>'
                         '<ul aria-hidden="true">%s</ul></div>' % (items, items), cls="mc-strip")

    def hero_html(self):
        last = max((ts for _, ts, _ in self.merges()), default=None)
        merge = ('Last merge <b class="c-mint">%s ago</b>.'
                 % talos_ui.since(ago(last, self.now), last, "short", self.live)) if last else "Nothing merged yet."
        if self.only:
            # The page header holds this page's h1 (the slug, #1339).
            root = self.projects[0].root if self.projects else ""
            title = '<p class="mc-title">%s</p>' % esc(self.only.split("/")[-1])
            line = "What this project is doing now. " + merge
            add = ""
        else:
            root = ""
            title = '<h1 class="mc-title">Fleet</h1>'
            line = "%s registered, newest first. %s" % (plural(len(self.projects) + len(self.gone), "project"), merge)
            # The Dashboard has no Add a project panel, so its hero links none.
            add = "" if self.saved else '<a class="btn" href="#add" data-action="add-project">Add a project</a>'
        return self.part("hero", '<div><p class="mc-eyebrow">%s · MISSION CONTROL</p>%s<p class="mc-lead">%s</p></div>'
                         '<div class="mc-hero-actions">%s%s</div>'
                         % (esc((self.only or "Fleet").upper()), title, line, add,
                            self.run_menu("Run the queue", root, "wide", run_command(self.home))), cls="mc-hero")

    def kpis_html(self):
        merged_days, token_days = self.merged_by_day(14), self.tokens_by_day(14)
        week, before = list(merged_days.values())[7:], list(merged_days.values())[:7]
        tweek, tbefore = list(token_days.values())[7:], list(token_days.values())[:7]
        merged, tokens, here = sum(week), sum(tweek), len(self.merged_rounds())
        blocked = self.blocked()
        held, maxl = len(self.lanes()), self.max_lanes() or 4
        queues = [len(p.collect().get("queued") or []) for p in self.projects]
        queued = sum(queues)

        def delta(now, then):
            if not then:
                return "new this wk" if now else ""
            return "%+d%% wk" % round(100.0 * (now - then) / then)

        def cells(on, total):
            total = max(1, min(12, total))
            return '<span class="mc-slots">%s</span>' % "".join(
                '<i%s></i>' % (' class="on"' if i < on else "") for i in range(total))

        def tile(key, tone, label, value, unit, aside, note, foot):
            return ('<article class="mc-kpi c-%s" data-kpi="%s"><p class="mc-kpi-top"><span>%s</span><em>%s</em></p>'
                    '<p class="mc-kpi-value"><b>%s</b><span>%s</span></p><p class="mc-kpi-note">%s</p>%s</article>'
                    % (tone, key, esc(label), aside, esc(value), esc(unit), esc(note), foot))  # aside is markup

        roles = {}
        for _, rec in self.lanes():
            roles[str(rec.get("role") or "?")] = roles.get(str(rec.get("role") or "?"), 0) + 1
        doing = ", ".join("%d in %s" % (n, stage_name(r)) for r, n in sorted(roles.items(), key=lambda kv: -kv[1]))
        oldest = next((since for _, _, since, _ in blocked if since), None)
        shown = short_count(tokens)
        value, unit = (shown[:-1], shown[-1]) if shown[-1:] in ("K", "M", "B") else (shown, "tokens")
        waits = len(self.ci_waits())
        return self.part("kpis", '<h2 class="mc-sr">Now</h2>' + "".join((
            tile("running", "cyan", "Running now", str(held), "/ %d lanes" % maxl,
                 "live" if held else "waiting CI" if waits else "live" if self.running() else "idle",
                 doing or ("%s waiting for CI" % plural(waits, "issue") if waits else
                           "a run is going without a lane" if self.running() else "no lane is held"), cells(held, maxl)),
            tile("needs", "amber", "Needs you", str(len(blocked)), "blocked",
                 "oldest %s" % talos_ui.since(ago(oldest, self.now), oldest, "short", self.live) if oldest else "",
                 (blocked[0][3] or "blocked")[:60] if blocked else "nothing is blocked",
                 cells(len(blocked), max(4, len(blocked)))),
            tile("queue", "blue", "Queue", str(queued), "waiting",
                 "" if self.only else plural(sum(1 for n in queues if n), "project"),
                 "%s, not yet picked" % (", ".join(sorted({p.cfg("issues.label_filter") for p in self.projects} - {""})) or "ready"), cells(queued, max(4, queued))),
            tile("merged", "mint", "Merged · 7d", str(merged), "PRs", delta(merged, sum(before)),
                 "best day this week: %d" % max(week), self.spark(week)),
            tile("tokens", "violet", "Tokens · 7d", value, unit, delta(tokens, sum(tbefore)),
                 "%s per merged PR" % short_count(tokens // here) if here else "nothing merged this week",
                 self.spark(tweek)))), cls="mc-kpis")

    def issue_chip(self, p, issue, tone):
        text = p.slug if isinstance(p, LiveProject) else p.title(issue) or ("" if self.only else p.slug)
        inner = "<b>#%d</b>" % issue + ("<span>%s</span>" % esc(text) if text else "")
        url = "" if isinstance(p, LiveProject) else p.issue_url(issue)
        return '<li class="mc-issue-chip c-%s" data-issue="%d" data-repo="%s">%s</li>' % (
            tone, issue, esc(p.slug),
            '<a href="%s"%s>%s</a>' % (esc(url), talos_ui.link_attrs(url), inner) if url else "<span>%s</span>" % inner)

    def pipeline_html(self):
        flow, when, placed, averages = self.flow(), self.when(), self.places(), self.avg_duration()
        # An issue a lane holds is being worked on, whatever its label still says.
        held = {(p.slug, int(rec["issue"])) for p, rec in self.lanes()}
        stuck = {(p.slug, n) for p, n, _, _ in self.blocked()} - held
        on_ci = {(p.slug, n) for p, n in self.ci_waits()}

        def chips_of(issues, tone):
            chips = "".join(self.issue_chip(p, n, "amber" if (p.slug, n) in stuck else tone) for p, n in issues[:NODE_CHIPS])
            if len(issues) > NODE_CHIPS:
                chips += '<li class="mc-more">+%d more</li>' % (len(issues) - NODE_CHIPS)
            return "<ul>%s</ul>" % chips if chips else ""

        nodes, fed = [], False
        for stage in flow:
            issues = [(p, n) for p, n, st in placed if st == stage]
            waiting = [one for one in issues if (one[0].slug, one[1]) in stuck | on_ci]
            live = len(waiting) < len(issues)
            conds = when.get(stage) or []
            tone = "amber" if issues and not live else "cyan"
            chips = chips_of(issues, STAGE_TONES.get(stage, "cyan"))
            nodes.append(
                '<div class="mc-node c-%s%s%s%s%s" data-stage="%s"><div class="mc-orb"><b data-count="%d">%d</b></div>'
                '<span class="mc-node-name">%s</span><span class="mc-avg" data-avg="%d">%s</span>%s%s%s</div>'
                % (tone, " lit" if issues else "", " live" if live else "", " fed" if fed else "",
                   " conditional" if conds else "", esc(stage), len(issues), len(issues), esc(stage_name(stage)),
                   averages.get(stage, 0), "avg " + duration(averages[stage]) if stage in averages else "no runs yet",
                   '<span class="mc-when" title="pipeline.stage_when">when %s</span>' % esc("+".join(conds)) if conds else "",
                   self.observer_badge([pair for p in self.projects for pair in p.observer_pairs(role=stage)]),
                   chips))
            fed = live
        merged = sum(self.merged_by_day(7).values())
        at_merge = [(p, n) for p, n, st in placed if st == "merge"]
        ready = [(p, n) for p, n in at_merge if (p.slug, n) not in on_ci]
        parked = len(at_merge) - len(ready)
        nodes.append('<div class="mc-node c-mint lit merge%s" data-stage="merge"><div class="mc-orb"><b data-count="%d">%d</b></div>'
                     '<span class="mc-node-name">Merge</span><span class="mc-avg">this week</span>%s%s</div>'
                     % (" fed" if fed else "", merged, merged,
                        ('<span class="mc-avg" data-ready="%d">%d to merge</span>' % (len(ready), len(ready)) if ready else "")
                        + ('<span class="mc-avg" data-waiting-ci="%d">%d waiting CI</span>' % (parked, parked) if parked else ""),
                        chips_of(at_merge, "mint")))
        lost = [(p, n) for p, n, st in placed if not st and (p.slug, n) not in stuck]
        if lost:
            # In flight, but no record places it: shown, never dropped. (One that
            # is stuck without a stage is a Needs you row.)
            nodes.append('<div class="mc-node c-dim" data-stage=""><div class="mc-orb"><b data-count="%d">%d</b></div>'
                         '<span class="mc-node-name">Elsewhere</span><span class="mc-avg">stage not recorded</span>%s</div>'
                         % (len(lost), len(lost), chips_of(lost, "cyan")))
        key = "".join('<span><i class="mc-dot %s"></i>%s</span>' % (cls, word)
                      for cls, word in (("c-cyan", "working"), ("c-amber", "needs you"), ("hollow", "empty")))
        unread = ", ".join(p.slug for p in self.projects if not p.show)
        return self.part("pipeline", '<div class="mc-head"><div><h2>Live pipeline</h2><p class="mc-sub">%s '
                         'A dashed ring runs only when its condition matches.%s</p></div><p class="mc-key">%s</p></div><div class="mc-flow">%s</div>%s'
                         % ("The flow <code>pipeline.stages</code> declares, in its order." if self.only else
                            "Every stage the projects run, in the default order.",
                            ' <strong data-unread>The config of %s could not be read: the defaults are drawn.</strong>'
                            % esc(unread) if unread else "",
                            key, "".join(nodes), self.facts_strip()), cls="mc-panel deep")

    def facts_strip(self):
        started = [(parse_ts(r.get("stage_start")), p, r) for p, r in self.lanes() if parse_ts(r.get("stage_start"))]
        oldest = min(started, key=lambda one: one[0]) if started else None
        # As the `talos:attempt` marker counts them: the rounds running at the gate
        # that sent the PR back last, then every round the issue took.
        total, stage, count, worst = max((p.judge.attempts(n) + (n,) for p in self.projects for n in p.places),
                                         default=(0, "", 0, 0))
        rounds = self.merged_rounds()
        per_pr = sum(rounds.values()) / float(len(rounds)) if rounds else 0
        locks = sorted({str(p.cfg("merge.queue_lock", "off") or "off") for p in self.projects}) or ["off"]
        share = self.merged_no_fix_share()
        facts = (("oldest", "Oldest in flight", "#%d" % int(oldest[2]["issue"]) if oldest else "none",
                  "%s in %s" % (talos_ui.since(ago(oldest[0], self.now), oldest[0], "short", self.live),
                                esc(stage_name(str(oldest[2].get("role") or "?")))) if oldest else "", ""),
                 ("attempts", "Fix attempts", "%d / %d" % (count, total),
                  "#%d: at %s / in all" % (worst, esc(stage_name(stage))) if total else "on the issues in flight", ""),
                 ("fix-rounds", "Fix rounds · 7d", "%.1f" % per_pr if rounds else "—", "per merged PR", ""),
                 ("no-fix", "No fix round · 7d", "%d%%" % share if rounds else "—", "of merged PRs", ' data-value="%d"' % share),
                 ("lanes", "Lanes held", "%d / %d" % (len(self.lanes()), self.max_lanes() or 4), "run.max_lanes", ""),
                 ("queue-lock", "Merge lock", " / ".join(locks), "merge.queue_lock", ""))
        return '<dl class="mc-strip-facts">%s</dl>' % "".join(
            '<div data-fact="%s"%s><dt>%s</dt><dd><b>%s</b><span>%s</span></dd></div>'
            % (key, attrs, esc(label), esc(value), note) for key, label, value, note, attrs in facts)  # note is markup

    controls = ()  # Only the authenticated local server supplies run records.

    @staticmethod
    def lane_state(p, rec, driver):
        """(key, words, next step) of a lane record. Its pid only proves a driver:
        the stage is work when that driver, or the stage's open start, says so."""
        role, issue = str(rec.get("role") or ""), rec["issue"]
        if driver:
            if driver["stage"] != role or driver["result"]:
                return run_state(driver)
            return "working", "Working", ""
        if not isinstance(p, LiveProject) and not rec.get("participating") and issue in p.judge.running \
                and role in p.judge.running_now(issue, p.judge.by_issue.get(issue, ())):
            return "working", "Working", ""
        return "held", "Lane held: stage not confirmed", ""

    def failure(self, p):
        """The reason the project's last run failed, "" once another is under way."""
        live = any(r["slug"] == p.slug and r["status"] in ("Running", "Stop requested") and not r["result"]
                   for r in self.controls)
        return "" if live else p.judge.run_failure()

    def status_html(self):
        """What waits or failed with no lane to show it: fixed words, never a
        stop line's detail."""
        rows = []
        for p in self.projects:
            reason = self.failure(p)
            if reason and not any(r["slug"] == p.slug and r["result"].endswith(":" + reason) for r in self.controls):
                rows.append('<p class="mc-note" data-state="%s"><b>%s</b> · %s. %s</p>'
                            % ((reason, esc(p.slug)) + tuple(esc(one) for one in RUN_FAILURES[reason])))
        waits = self.ci_waits()
        rows += ['<p class="mc-note" data-state="waiting-ci"><b>#%d</b> · %s · Waiting for CI, no lane held</p>'
                 % (n, esc(p.slug)) for p, n in waits[:NEEDS_SHOWN]]
        if len(waits) > NEEDS_SHOWN:
            rows.append('<p class="mc-note">and %d more waiting for CI</p>' % (len(waits) - NEEDS_SHOWN))
        return "".join(rows)

    def _run_html(self, run, old=False):
        """`old`: a newer run took the same work, so this one asks for nothing."""
        key, words, step = run_state(run)
        state = '<span data-state="%s">%s</span>' % (key, esc(" ".join(
            one for one in (words + "." if words else "", "" if old else step) if one)))
        label = "%s #%s · %s · %s" % (run["slug"], run["issue"] or "queue", run["stage"], run["id"])
        buttons = ""
        if run["status"] == "Running" and not run["result"]:
            buttons = ('<button type="button" data-stop="graceful">Stop lane</button> '
                       '<button type="button" data-stop="now">Stop now</button>')
        elif run["status"] == "Stop requested" and not run["result"] \
                and not os.path.exists(os.path.join(os.path.dirname(run["log"]), "now")):
            # A graceful stop can still be hurried; an immediate one is under way.
            buttons = '<button type="button" data-stop="now">Stop now</button>'
        return ('<div class="mc-run" data-run="%s" data-seen="%d:%s" data-label="%s"><b>%s</b> · %s · '
                '<span role="status">%s</span> %s %s %s'
                '<details><summary>Private log</summary><small>%s</small><pre>%s</pre></details></div>'
                % (esc(run["id"]), run["issue"], esc(run["stage"]), esc(label), esc(label),
                   esc(run["owner"]), esc(run["status"]),
                   esc(run["result"]), state, buttons, esc(home_path(run["log"])), esc(run.get("log_text"))))

    def lanes_html(self):
        cards = []
        lanes = self.lanes()
        remaining = list(self.controls)
        drivers = {(r["slug"], r["pid"], r["worktree"]): r for r in remaining if r["status"] in ("Running", "Stop requested")}
        for at_card, (p, rec) in enumerate(lanes, 1):
            control = next((r for r in remaining if r["slug"] == p.slug and r["pid"] == rec.get("pid")
                            and r["worktree"] == rec.get("worktree") and r["issue"] == rec["issue"]
                            and r["status"] in ("Running", "Stop requested")), None)
            if control:
                remaining.remove(control)
            role, issue = str(rec.get("role") or ""), int(rec["issue"])
            visitor = isinstance(p, LiveProject)
            here = not visitor and not rec.get("visiting")
            flow = p.stages if not visitor and p.stages else DEFAULT_FLOW
            at = flow.index(role) if role in flow else 0
            progress = int(round(100.0 * (at + 0.5) / len(flow)))
            rounds = p.judge.rounds.get(issue, 0) if here else 0
            tokens = p.issue_tokens(issue) if here else 0
            details = ["lane %s" % (rec["n"] if self.only else at_card), p.slug, role or "?"]
            if visitor or rec.get("participating"):
                details.extend((home_path(rec["worktree"]), "PR #%d" % rec["pr"] if rec.get("pr") else "",
                                "profile " + rec["profile"] if rec.get("profile") else "", rec.get("runner")))
            else:
                got = p.resolved(role)
                details.extend((got.get("model") or "session default", got.get("runner")))
            pills = "".join('<span%s>%s</span>' % (' class="tone"' if one == role else "", esc(one)) for one in details if one)
            url = "" if visitor else p.issue_url(issue)
            number = "#%d" % issue
            started = parse_ts(rec.get("stage_start"))
            state = ""
            if self.live:  # a saved page cannot say what works now
                key, words, step = self.lane_state(p, rec, drivers.get((p.slug, rec.get("pid"), rec.get("worktree"))))
                state = '<p class="mc-note" data-state="%s">%s</p>' % (key, esc(words + (". " + step if step else "")))
            cards.append(
                '<article class="mc-lane c-%s" data-lane="%d" data-issue="%d" data-progress="%d">%s'
                '<div class="mc-lane-main"><h3>%s<span>%s</span>%s</h3><p class="mc-pills">%s</p>%s'
                '<div class="mc-track">%s</div></div><dl><div><dt>In stage</dt><dd data-figure="stage">%s</dd></div>'
                '<div><dt>Tokens</dt><dd data-figure="tokens" data-value="%d">%s</dd></div></dl></article>'
                % (STAGE_TONES.get(role, "cyan"), at_card, issue, progress,
                   ring_svg(64, 26, 5, progress, "%d percent through the stages" % progress, "%d%%" % progress),
                   '<a href="%s"%s>%s</a>' % (esc(url), talos_ui.link_attrs(url), number) if url else "<b>%s</b>" % number,
                   esc((not visitor and p.title(issue)) or "in %s" % stage_name(role or "?")),
                   '<em class="mc-tag c-amber">fix round %d</em>' % rounds if rounds else "", pills,
                   (self.observer_badge(p.observer_pairs(issue=issue)) if here else "") + state
                   + (self._run_html(control) if control else ""),
                   "".join('<i%s></i>' % (' class="at"' if i == at else ' class="on"' if i < at else "")
                           for i in range(len(flow))),
                   talos_ui.since(duration((self.now - started).total_seconds()), started, "long", self.live)
                   if started else "-", tokens,
                   esc(short_count(tokens) if tokens else "-")))
        maxl = self.max_lanes() or 4
        free = max(0, maxl - len(lanes))
        # A project draws every free slot (AC6); a fleet's sum can be dozens.
        drawn = free if self.only else min(free, max(1, FREE_SHOWN - len(lanes)))
        cards += ['<article class="mc-lane free" data-lane="free">%s<div class="mc-lane-main"><h3><b>free</b>'
                  '<span>Waiting for the next issue</span></h3></div></article>'
                  % ring_svg(64, 26, 5, 0, "Lane free", "—")] * drawn
        more = '<p class="mc-foot">and %s</p>' % plural(free - drawn, "more free slot") if free > drawn else ""
        # Waiting drivers have no stage record yet. Results outlive the card.
        old, seen = set(), set()
        for run in self.controls:  # newest first
            work = (run["slug"], run["issue"])
            if work in seen or (not run["issue"] and run["slug"] in seen):
                old.add(run["id"])
            seen.update((work, run["slug"]))
        cards.extend(self._run_html(run, run["id"] in old) for run in remaining)
        return self.part("lanes", self.head("Lanes", "%d of %d slots held" % (len(lanes), maxl))
                         + self.status_html() + '<div class="mc-lanes">%s</div>%s<p class="mc-foot">Tokens count finished stages; the '
                         'running stage reports when it ends.</p>' % ("".join(cards), more), cls="mc-panel wide")

    def needs_html(self):
        rows = self.blocked()
        items = []
        for p, n, since, why in rows:
            url = p.issue_url(n)
            inner = ('<span class="mc-needs-top"><b>#%d · %s</b><time>%s</time></span>%s<span class="mc-why">%s</span>'
                     % (n, esc(p.slug), talos_ui.since(ago(since, self.now), since, "short", self.live) if since else "",
                        "<strong>%s</strong>" % esc(p.title(n)) if p.title(n) else "", esc((why or "blocked")[:240])))
            items.append('<li data-issue="%d">%s</li>' % (
                n, '<a href="%s"%s>%s</a>' % (esc(url), talos_ui.link_attrs(url), inner) if url else "<div>%s</div>" % inner))
        total = "All %s" % plural(len(rows), "blocked issue")
        if len(items) > NEEDS_SHOWN:
            tail = ('<details class="mc-needs-all"><summary>%s</summary><ul>%s</ul></details>'
                    % (total, "".join(items[NEEDS_SHOWN:])))
        else:
            tail = '<p class="mc-needs-all">%s</p>' % total if items else ""
        return self.part("needs", '<div class="mc-head"><h2>Needs you</h2><b class="mc-count">%d</b></div>'
                         '<p class="mc-sub">%s</p><ul>%s</ul>%s'
                         % (len(rows), "Blocked issues, oldest first." if rows else "Nothing is blocked.",
                            "".join(items[:NEEDS_SHOWN]), tail), cls="mc-panel warm")

    def throughput_html(self):
        by_day = list(self.merged_by_day().items())
        groups = []
        for label, days in RANGES:
            chunk = by_day[-days:]
            top, total = max(c for _, c in chunk) or 1, sum(c for _, c in chunk)
            bars = []
            for i, (day, c) in enumerate(chunk):
                when = datetime.strptime(day, "%Y-%m-%d")
                tag = when.strftime("%a")[0] if days <= 14 else (str(when.day) if i % 5 == 4 else "")
                bars.append('<li data-day="%s" data-count="%d" title="%d merged on %s"><i class="%s"></i><span>%s</span></li>'
                            % (day, c, c, when.strftime("%d %b"), vc(100.0 * c / top), tag))
            groups.append('<div class="mc-range%s" id="range-%s" data-range="%s"><p class="mc-total" data-total="%d">'
                          '<b>%d</b><span>merged in %d days</span></p><ol class="mc-bars">%s</ol></div>'
                          % (" standing" if label == "14D" else "", label.lower(), label, total, total, days,
                             "".join(bars)))
        chips = "".join('<a class="mc-seg%s" href="#range-%s" data-range-chip="%s">%s</a>'
                        % (" standing" if label == "14D" else "", label.lower(), label, label) for label, _ in RANGES)
        return self.part("throughput", '<div class="mc-head"><h2>Throughput</h2><nav class="mc-segs" aria-label="Range">%s'
                         '</nav></div>%s' % (chips, "".join(groups)), cls="mc-panel half")

    def tokens_html(self):
        by_role = list(self.tokens_by_role().items())[:10]
        top = max([1] + [t for _, t in by_role])
        rows = "".join('<li data-role="%s" data-tokens="%d"><span>%s</span><i class="%s"></i><b>%s</b></li>'
                       % (esc(r), t, esc(r), vc(100.0 * t / top), short_count(t)) for r, t in by_role)
        share = self.cache_share()
        return self.part("tokens", '<div class="mc-head"><div><h2>Tokens by stage</h2><p class="mc-sub">Last 7 days%s.</p>'
                         '</div><div class="mc-cache c-violet" data-cache-share="%d">%s<p><b>%d%%</b><span>from cache</span></p>'
                         '</div></div><ul class="mc-token-rows">%s</ul>'
                         % ("" if self.only else ", all projects", share,
                            ring_svg(56, 22, 6, share, "%d percent of tokens served from cache" % share), share,
                            rows or '<li class="mc-empty">No stage has reported its tokens this week.</li>'),
                         cls="mc-panel half")

    def gates_html(self):
        rows = []
        for stage in self.flow():
            cells, passed, ran = [], 0, 0
            for state, e in self.verdicts(stage):
                verdict = "skipped" if state == "skipped" else str(e.get("verdict") or "finished")
                passed += state == "pass"
                ran += state != "skipped"
                cells.append('<i class="mc-cell %s" data-cell="%s" title="%s%s"></i>'
                             % (state, state, "#%d " % e["issue"] if num(e.get("issue")) else "", esc(verdict)))
            cells = ['<i class="mc-cell no-run" data-cell="no-run"></i>'] * (VERDICT_CELLS - len(cells)) + cells
            rate = int(round(100.0 * passed / ran)) if ran else ""
            rows.append('<tr data-stage="%s"><th scope="row">%s</th><td><div class="mc-cells">%s</div></td>'
                        '<td data-rate="%s">%s</td></tr>'
                        % (esc(stage), esc(stage), "".join(cells), rate, "%d%%" % rate if ran else "—"))
        legend = "".join('<span><i class="mc-cell %s"></i>%s</span>' % (cls, word) for cls, word in GATE_LEGEND)
        return self.part("gates", self.head("Gate verdicts", "last %d runs per stage · pass rate" % VERDICT_CELLS)
                         + '<table class="mc-gates"><tbody>%s</tbody></table><p class="mc-key">%s</p>'
                         % ("".join(rows), legend), cls="mc-panel wide")

    def quality_html(self):
        report = _quality_report(self.projects[0]) if self.only and self.projects else ""
        scores = self.scores()
        counts = ('<p class="mc-foot">Event log · %s · %s</p>'
                  % (plural(len(scores), "advisory score"), plural(self.runs, "stage run")))
        if not scores:
            if report:
                return self.part("quality", self.head("Quality") + report + counts, cls="mc-panel narrow")
            hint = ('Run <code>talos.sh quality run</code> for a report. Model scoring is optional.'
                    if self.only else 'No project has recorded an advisory score yet.')
            return self.part("quality", self.head("Quality") + '<p class="mc-empty" data-empty="scores">No scores yet</p>'
                             '<p class="mc-sub">%s</p>' % hint + counts, cls="mc-panel narrow hollow")
        groups = []
        for by in ("stage", "profile", "model"):
            found = {}
            for one in scores:
                found.setdefault(one[by], []).append(one["score"])
            rows = []
            for name, got in sorted(found.items()):
                avg = sum(got) / len(got)
                rows.append('<li class="c-%s" data-%s="%s" data-score="%.3f"><span>%s</span><i class="%s"></i><b>%.2f</b></li>'
                            % ("mint" if avg >= 0.8 else "cyan" if avg >= 0.7 else "amber", by, esc(name), avg,
                               esc(name), vc(100 * avg), avg))
            groups.append('<ul class="mc-scores%s" id="by-%s">%s</ul>' % (" standing" if by == "stage" else "", by, "".join(rows)))
        tabs = "".join('<a class="mc-seg%s" href="#by-%s" data-group-chip="%s"%s>%s</a>'
                       % (" standing" if by == "stage" else "", by, by,
                          ' title="the judge\'s model"' if by == "model" else "", by) for by in ("stage", "profile", "model"))
        avg = sum(one["score"] for one in scores) / len(scores)
        marks = sorted({float(one["pass_score"]) for one in self.scorers().values()
                        if isinstance(one.get("pass_score"), (int, float)) and not isinstance(one["pass_score"], bool)})
        passing = "of 1" if not marks else "pass " + " to ".join("%.2f" % m for m in dict.fromkeys((marks[0], marks[-1])))
        return self.part("quality", '<div class="mc-head"><h2>Quality</h2><nav class="mc-segs" aria-label="Group scores by">%s'
                         '</nav></div>%s<div class="mc-quality"><div class="mc-gauge-big" data-score="%.3f">%s'
                         '<p><b>%.2f</b><span>%s</span></p></div><div class="mc-score-groups">%s</div></div>%s'
                         % (tabs, report, avg, ring_svg(132, 56, 10, 100 * avg, "Average judge score %.2f of 1" % avg),
                            avg, esc(passing), "".join(groups), counts), cls="mc-panel narrow c-cyan")

    def projects_html(self):
        cards = {}
        for p in self.projects:
            entry = self.entries.get(p.slug, {})
            read = parse_ts(entry.get("state_read"))
            needs, waits = len(p.judge.by_state["Stuck"]), p.judge.ci_waits
            state, tone = (("Running", "cyan") if p.running() and (p.lanes or not waits) else
                           ("Failed", "pink") if self.failure(p) else
                           ("Stale", "amber") if read and self.now - read > timedelta(days=7) else
                           ("Waiting CI", "blue") if waits and (p.running() or not needs) else
                           ("Blocked", "amber") if needs else ("Idle", "dim"))
            owner, _, name = p.slug.rpartition("/")
            last = p.last
            figures = (("Merged", str(sum(1 for ts, _ in p.judge.merges() if in_week(ts, self.now))), ""),
                       ("Flight", str(len(p.in_flight())), ""), ("Needs", str(needs), ' class="c-amber"' if needs else ""),
                       ("Tokens", short_count(p.week_tokens), ""))
            share, merged = self.merged_no_fix_share(p), figures[0][1] != "0"
            fname = str(entry.get("file") or "")
            links = ('<a class="btn" href="/map/%s">Dashboard</a>' % esc(quote(fname, safe="")) if fname else "") + \
                '<a class="btn" href="/project/%s">Settings</a>' % esc(quote(p.slug))
            cards[p.slug] = (
                '<article class="mc-project c-%s" data-project="%s" data-state="%s"><header><div><small>%s</small><h3>%s</h3>'
                '<small>last event %s</small></div><span class="mc-state"><i></i>%s</span></header><dl>%s</dl>'
                '<div class="mc-clean"><div><i class="%s"></i></div><p><span>merged with no fix round</span><b>%s</b></p></div>'
                '<p class="mc-pills">%s</p><footer>%s%s%s</footer></article>'
                % (tone, esc(p.slug), state.lower().replace(" ", "-"), esc(owner), esc(name),
                   "%s ago" % talos_ui.since(ago(last, self.now), last, "short", self.live) if last else "never",
                   state, "".join("<div><dt>%s</dt><dd%s>%s</dd></div>" % (k, cls, esc(v)) for k, v, cls in figures),
                   vc(share), "%d%%" % share if merged else "—",
                   "".join("<span>%s</span>" % esc(one) for one in (p.cfg("vcs.provider") or entry.get("provider") or "", p.cfg("agents.profile")) if one),
                   links, self.run_menu("Run this project's queue", p.root, "icon", run_command(self.home)),
                   "" if self.saved else self.forget_menu(p.slug)))
        for slug in self.gone:
            owner, _, name = slug.rpartition("/")
            cards[slug] = ('<article class="mc-project c-pink" data-project="%s" data-state="missing"><header><div><small>%s</small>'
                           '<h3>%s</h3><small>its folder is gone</small></div><span class="mc-state"><i></i>Missing</span></header>'
                           '%s</article>' % (esc(slug), esc(owner), esc(name),
                                             "" if self.saved else "<footer>%s</footer>" % self.forget_menu(slug)))
        order = list(self.slugs) if self.visitors else self.slugs
        for p in self.visitors:
            if p.slug not in cards:
                order.append(p.slug)
            owner, _, name = p.slug.rpartition("/")
            cards[p.slug] = ('<article class="mc-project c-cyan" data-project="%s" data-state="running">'
                             '<header><div><small>%s</small><h3>%s</h3></div><span class="mc-state"><i></i>Running</span>'
                             '</header><p class="mc-note">%s · live only</p></article>'
                             % (esc(p.slug), esc(owner), esc(name), plural(len(p.lanes), "lane")))
        return self.part("projects", self.head("Projects", "newest first · figures are the last 7 days")
                         + '<div class="mc-projects">%s</div>' % (
                             "".join(cards[slug] for slug in order if slug in cards) or '<p class="mc-empty">No project is registered yet. Add one below.</p>'),
                         cls="mc-plain")

    @staticmethod
    def forget_menu(slug):
        """The card's menu: the button the page script answers (data-forget)."""
        return ('<details class="mc-menu icon"><summary aria-label="More: remove from list">⋯</summary>'
                '<div class="mc-pop"><p>Removes this project from this list only: no file and no config is deleted.</p>'
                '<button type="button" class="btn" data-forget="%s">Remove from list</button></div></details>' % esc(slug))

    def add_project_html(self):
        import talos_settings_projects as projects
        global_path = os.path.join(self.home, "talos.pipeline.json")
        return self.part("add-project", '<h2>Add a project</h2><p class="mc-sub">Choose a Git checkout '
                         'or enter its absolute path. Add runs <code>talos.sh map</code> offline.</p>'
                         '<form id="add" class="mc-add">%s<p class="error" role="alert"></p>%s</form>'
                         % (projects.add_row(), projects.suggestions_html(global_path)), cls="mc-panel wide")

    def config_files_html(self):
        import talos_settings_projects as projects
        return self.part("config-files", projects.unlinked_html(
            self.scope, os.path.join(self.home, "talos.pipeline.json"), self.entries), cls="mc-panel narrow")

    def shared_parts(self):
        return [self.kpis_html(), self.pipeline_html(), self.lanes_html(), self.needs_html(), self.throughput_html(),
                self.tokens_html(), self.gates_html(), self.quality_html()]

    def fleet_parts(self, below=""):
        """The fleet page's body; `below` is markup for the foot of its column."""
        return '%s<main class="mc-main">%s%s</main>' % (self.ticker_html(), "".join(
            [self.hero_html()] + self.shared_parts()
            + [self.projects_html(), self.add_project_html(), self.config_files_html()]), below)

    @staticmethod
    def turn_off_html():
        """The Fleet view's Turn off dashboard control (#1585): a menu whose
        Turn off button posts a form to /shutdown and whose Cancel closes it
        (menus.js), so the confirmation stays in the page. Served pages only:
        the saved copy has no server to stop."""
        return ('<div class="mc-off" data-piece="turn-off"><details class="mc-menu"><summary class="btn">'
                'Turn off dashboard</summary><div class="mc-pop" role="group" aria-label="Turn off the dashboard">'
                '<p>Stops this dashboard server. It stays off until you run talos.sh ui.</p>'
                '<form method="post" action="/shutdown"><button class="btn primary">Turn off</button> '
                '<button type="button" class="btn" data-menu-close>Cancel</button></form></div></details></div>')

    def saved_fleet_parts(self):
        """The fleet page as `talos-map.py` saves it (#1440): the parts of
        fleet_parts without the two that hold a form (Add a project, the config
        files), so the file needs no server."""
        return '%s<main class="mc-main">%s</main>' % (self.ticker_html(), "".join(
            [self.hero_html()] + self.shared_parts() + [self.projects_html()]))

    def dashboard_parts(self):
        """The same deck for one project, without the three fleet-only parts."""
        return '%s<div class="mc-main">%s</div>' % (
            self.ticker_html(), "".join([self.hero_html()] + self.shared_parts()))


# ── the Settings panels ─────────────────────────────────────────────────────

LAYER_NAMES = ("default", "global", "repo", "user-project", "env")
PROFILE_TONES = ("cyan", "violet", "mint", "blue", "amber", "rose")
RULE_TONES = {"fail": "pink", "warn": "amber", "attach": "blue"}
SCOPE_TONES = {"role": "mint", "repo": "violet", "global": "blue"}
SINKS = ("slack", "discord", "teams", "buzz", "cmd")


def _json_value(value):
    if isinstance(value, (dict, list)):
        return value
    if isinstance(value, str):
        try:
            return json.loads(value)
        except ValueError:
            return None
    return None


def observer_entries(project_data):
    """The project file's `observers` entries (a repo key), each with what is
    wrong with it: [(entry, reason or "")]."""
    found = _json_value((project_data or {}).get("observers"))
    out, seen = [], set()
    for one in found if isinstance(found, list) else []:
        if isinstance(one, dict):
            problem = observer_problem(one, seen)
            out.append((one, problem))
            if not problem:
                seen.add(one["name"])
    return out


def observer_problem(one, seen=()):
    """Why the loader drops an entry, or "": the rules of pipeline-config.sh's
    _validate_observers, in its order."""
    name, stages, rules = one.get("name"), one.get("stages"), one.get("on_findings")
    if not isinstance(name, str) or not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,39}", name):
        return "name is invalid"
    if name in seen:
        return "name is used twice"
    if stages != "*" and not (isinstance(stages, list) and stages
                              and all(isinstance(s, str) and s in DEFAULT_FLOW for s in stages)):
        return "stages names an unknown stage"
    if not isinstance(one.get("collect"), str) or not one["collect"].strip():
        return "collect is missing"
    if rules is not None and (not isinstance(rules, dict) or any(
            k not in DEFAULT_FLOW + ("*",) or v not in ("fail", "warn", "attach") for k, v in rules.items())):
        return "on_findings is invalid"
    return "" if one.get("on_error") in (None, "fail", "warn") else "on_error is not fail or warn"


def skill_rows(root, home, roles):
    """[{name, scope, role, shadowed}] of the skills a stage in `root` would get:
    pipeline-skills.sh names each winner (#1356); the scopes below it that hold
    the same name are what it shadows."""
    script, found = os.path.join(HERE, "pipeline-skills.sh"), {}
    env = dict(os.environ, TALOS_HOME=home, PWD=root)
    for role in roles:
        for line in run_lines(["bash", script, "list", role], root, env):
            hit = re.match(r"skill=(\S+) scope=(\S+) path=", line)
            if hit:
                found.setdefault((hit.group(1), hit.group(2)), []).append(role)
    out = []
    for (name, scope), names in sorted(found.items()):
        below = [other for other, path in (("repo", os.path.join(root, "skills")), ("global", os.path.join(home, "skills")))
                 if ("role", "repo", "global").index(other) > ("role", "repo", "global").index(scope)
                 and os.path.isfile(os.path.join(path, name, "SKILL.md"))
                 and not any(os.path.islink(os.path.join(path, *rest)) for rest in ((name,), (name, "SKILL.md")))]
        out.append({"name": name, "scope": scope, "shadowed": below,
                    "from": "role · " + ", ".join(names) if scope == "role" else scope + " skills/"})
    return out


def home_path(path):
    """A path as a person writes it: ~ for the home directory."""
    home = os.path.expanduser("~").rstrip("/")
    return "~" + path[len(home):] if home and path.startswith(home + "/") else path


def layer_name(layer):
    """A loader layer by the name the legend gives it: the file that holds the
    value, a profile body counted under the file it is in."""
    name = layer.partition(":")[0]
    return {"project": "repo", "project-profile": "repo", "profile": "global", "user-project-profile": "user-project",
            "derived": "default", "unavailable": "default"}.get(name, name)


def layer_badge(layer):
    """The badge naming the layer a value comes from (the rail's legend)."""
    return '<i class="mc-badge o-%s">%s</i>' % (esc(layer), esc(layer))


def layer_legend():
    return ('<div class="mc-legend"><h2>Where values come from</h2><p>Later layers win.</p><ul>%s</ul></div>'
            % "".join('<li data-legend="%s">%s</li>' % (name, layer_badge(name)) for name in LAYER_NAMES))


def profile_card(one, tone, live):
    """One profile (AC11): what it runs on, each value with its layer."""
    name = one["name"]
    badges = ('<span class="mc-live"><i></i>active here</span>' if one["active"] else "") + "".join(
        "<span>%s</span>" % esc(text) for text in (
            "global default" if one["default"] else "",
            "refused by the loader" if one["refused"] else "",
            "max_parallel %s" % one["max_parallel"] if one["max_parallel"] else "") if text)
    rows = "".join('<p data-field="%s"><span>%s</span><b>%s</b>%s</p>'
                   % (key, label, esc(one[key][0] or ("-" if one["refused"] else "none")), layer_badge(one[key][1]))
                   for key, label in (("runner", "Runner"), ("mode", "Mode"), ("endpoint", "Endpoint")))
    score = one.get("score")
    return ('<article class="mc-profile c-%s%s" data-profile="%s"><header><svg class="mc-core" width="84" height="84" '
            'viewBox="0 0 92 92" aria-hidden="true"><circle class="mc-spin a" cx="46" cy="46" r="42"/>'
            '<circle class="mc-spin b" cx="46" cy="46" r="33"/><circle class="c" cx="46" cy="46" r="20"/>'
            '<circle class="d" cx="46" cy="46" r="7"/></svg><div class="mc-pills">%s</div></header><h3>%s</h3>'
            '<div class="mc-model" data-field="model"><p><span>Model</span>%s</p><b>%s</b></div>'
            '<div class="mc-rows">%s</div><div class="mc-judge" data-field="score"><span>judge avg</span><i class="%s"></i>'
            '<b>%s</b></div><p class="mc-pills">%s</p><button type="button" class="btn" data-choose-profile="%s"%s>%s</button>'
            '</article>'
            % (tone, " chosen" if one["active"] else "", esc(name), badges, esc(name), layer_badge(one["model"][1]),
               esc(one["model"][0] or ("-" if one["refused"] else "session default")), rows, vc(100 * score if score else 0),
               "%.2f" % score if score is not None else "—",
               "".join("<span>%s</span>" % esc(s) for s in one["stages"]) or "<span>base stages</span>",
               esc(name), ' disabled title="A run is in flight; switch when it ends"' if live else "",
               "✓ In use here" if one["active"] else "Use here"))


def cascade_rows(data, show):
    """AC12: one row per layer of `agents.profile`, then what they resolve to.
    Each row badges its own layer; `--show` names the winner's."""
    layers = data.get("layers") or {}
    value, winner = show.get("agents.profile", ("", "default"))
    slug = data.get("slug") or ""
    files = {name: home_path(path) for name, path in (data.get("files") or {}).items()}

    def says(key, where, name):
        return "%s · %s" % ('%s = "%s"' % (name, layers[key]) if layers.get(key) else "no " + name, where)

    rows = (("DEFAULT", "default", "", "agents.profile unset: the base agents keys"),
            ("GLOBAL", "global", layers.get("global", ""), says("global", files.get("global", ""), "agents.profile")),
            ("REPO", "repo", layers.get("repo", ""),
             says("repo", "talos.pipeline.json", "agents.profile") if slug else "each project's own file"),
            ("PROJECT", "user-project", layers.get("project", ""),
             says("project", files.get("global", ""), 'projects["%s"].agents.profile' % slug) if slug
             else "your own choice per project"),
            ("ENV", "env", layers.get("env", ""),
             "TALOS_PROFILE = %s" % layers["env"] if layers.get("env") else "TALOS_PROFILE unset"),
            ("RESOLVED", winner, value, "profile=%s · runner=%s · model=%s" % (
                value or "none", (show.get("agents.runner") or ("-",))[0] or "-",
                (show.get("agents.model") or ("",))[0] or "session default")))
    out = []
    for name, layer, held, line in rows:
        # `project` is an older spelling of the user-project layer.
        wins = name == "RESOLVED" or layer == winner or (name == "PROJECT" and winner == "project")
        state = "win" if wins else "set" if held else "dim"
        tag = "in effect" if name == "RESOLVED" else "wins" if wins else "overridden" if held else "not set"
        out.append('<li class="mc-cascade-row %s o-%s" data-layer="%s" data-origin="%s" data-value="%s"><b>%s</b>'
                   '<span>%s</span><em>%s</em></li>'
                   % (state, "resolved" if name == "RESOLVED" else esc(layer), name, esc(layer), esc(held), name,
                      esc(line), tag))
    return "".join(out)


def stage_row(stage, data, show):
    """One Stages row (AC13, AC16): what the stage runs on and when it runs."""
    conds = (data.get("when") or {}).get(stage) or []
    got = (data.get("resolved") or {}).get(stage) or {}
    sources = (data.get("sources") or {}).get(stage) or {}
    switched = show.get("roles.%s" % stage, ("", "default"))[0]
    off = switched.lower() in ("false", "0", "no")
    if stage == "threat":
        on = '<span class="mc-always">%s</span>' % esc(
            "off: no risk areas" if not (show.get("pipeline.risk_areas") or ("",))[0].strip()
            else "when " + "+".join(conds) if conds else "risk areas")
    elif not switched:
        on = '<span class="mc-always">always on</span>'  # no roles.<stage> key: developer
    else:
        # aria-pressed is the stage being on; a condition is "runs when".
        on = ('<button type="button" class="mc-switch" aria-pressed="%s" aria-label="Run the %s stage" '
              'data-stage-switch="%s"><i></i><span>%s</span></button>'
              % ("false" if off else "true", esc(stage), esc(stage), "off" if off else "on"))

    def setting(name, shared):
        for key in ("agents.roles.%s.%s" % (stage, name), shared):
            if (show.get(key) or ("",))[0]:
                return show[key][0]
        return ""
    model = got.get("model") or setting("model", "agents.model")
    tone = {"opus": "violet", "sonnet": "cyan", "haiku": "blue"}.get(model, "mint" if model else "dim")
    effort = got.get("effort") or setting("effort", "agents.effort")
    lit = EFFORT_BARS.get(effort, 0)
    timeout = setting("stage_timeout_s", "agents.stage_timeout_s") or str(default_stage_timeout(stage))

    def src(name):
        return ' data-src="%s"' % esc(sources.get(name) or "default")
    handle = ('<button type="button" class="mc-drag" data-move-stage="%s" title="Drag, or use the arrow keys" '
              'aria-label="Move %s in the flow"><svg width="12" height="16" viewBox="0 0 12 16" aria-hidden="true">%s</svg>'
              '</button>' % (esc(stage), esc(stage), "".join(
                  '<circle cx="%d" cy="%d" r="1.4" fill="currentColor"/>' % (x, y) for y in (3, 8, 13) for x in (3, 9)))
              if data.get("reorder") else "")
    return ('<tr data-stage="%s" data-saves-to="repo"%s%s><td class="mc-move">%s</td><th scope="row"><b>%s</b><span>%s</span></th>'
            '<td data-col="on">%s</td><td data-col="model"%s><span class="mc-model-pill c-%s">%s</span></td>'
            '<td data-col="runner"%s>%s</td><td data-col="effort"%s><span class="mc-effort" data-effort="%d">%s</span>'
            '<span>%s</span></td><td data-col="when">%s</td><td data-col="timeout"%s>%s</td></tr>'
            % (esc(stage), ' class="off"' if off else "", ' draggable="true"' if handle else "", handle, esc(stage),
               esc((data.get("texts") or {}).get(stage, "")), on, src("model"), tone, esc(model or "session default"),
               src("runner"), esc(got.get("runner") or setting("runner", "agents.runner") or "default"),
               src("effort"), lit,
               "".join('<i%s></i>' % (' class="on"' if i < lit else "") for i in range(4)), esc(effort or "default"),
               "".join('<span class="mc-when">%s</span>' % esc(c) for c in conds) or '<span class="mc-always">always</span>',
               src("timeout"), esc(duration(as_int(timeout)) if as_int(timeout) else "off")))


def settings_panels(data):
    """The Mission Control Settings panels (AC11-AC16), from a dict of the
    loader's answers and the run records: see mc_settings_part()."""
    show = data.get("show") or {}
    flow = data.get("flow") or list(DEFAULT_FLOW)
    when = data.get("when") or {}
    slug = data.get("slug") or ""
    part, head = Deck.part, Deck.head
    out = [part("settings-hero", '<div><p class="mc-eyebrow">%s · CONTROL DECK</p><h1 class="mc-title">%s</h1>'
                '<p class="mc-lead">What runs where. Changes stay staged in the save bar until you save.</p></div>'
                % (esc((slug or "Global").upper()), "Settings" if slug else "Global settings"), cls="mc-hero")]

    # What runs: four fact cards, each with the layer its value comes from.
    facts = []
    for key, label, unset in (("agents.profile", "Active profile", "none"), ("agents.model", "Model", "session default"),
                              ("issues.max_parallel", "Max parallel", "-"), ("execution.isolation", "Isolation", "-")):
        value, layer = show.get(key, ("", "default"))
        layer = layer_name(layer)
        facts.append('<div class="mc-fact o-%s" data-fact="%s" data-layer="%s"><span>%s</span><b>%s</b>%s</div>'
                     % (esc(layer), key, esc(layer), label, esc(value or unset), layer_badge(layer)))
    out.append(part("facts", '<h2>What runs %s</h2><div class="mc-facts">%s</div>'
                    % ("in this project" if slug else "by default", "".join(facts)), cls="mc-plain"))

    cards = "".join(profile_card(one, PROFILE_TONES[i % len(PROFILE_TONES)], data.get("live"))
                    for i, one in enumerate(data.get("profiles") or []))
    out.append(part("profiles", head("Profiles", "global definitions + this project's layer, as the loader merges them"
                                     if slug else "global definitions") + '<div class="mc-profile-cards">%s'
                    '<a class="mc-profile new c-cyan" data-profile="__new" href="#new-profile"><svg width="64" height="64" '
                    'viewBox="0 0 64 64" aria-hidden="true"><circle class="mc-spin" cx="32" cy="32" r="28"/>'
                    '<path d="M32 22v20M22 32h20"/></svg><b>New profile</b><span>name, runner, mode, model, endpoint</span></a>'
                    '</div>' % cards, cls="mc-plain"))

    out.append(part("cascade", head("Cascade", "agents.profile · which layer wins")
                    + '<ol class="mc-cascade">%s</ol>' % cascade_rows(data, show)))

    # Stages: the flow as chips, then one row per stage in its order.
    problem = data.get("flow_problem") or ""
    chips = "".join('<li data-flow="%s" class="%s%s">%s</li>'
                    % (esc(s), "conditional" if when.get(s) else "", " off" if show.get("roles.%s" % s, ("",))[0].lower()
                       in ("false", "0", "no") else "", esc(s)) for s in flow)
    out.append(part("stages", '<div class="mc-head"><div><h2>Stages</h2><p class="mc-sub">%s A stage that sets nothing '
                    'takes the value above it.</p></div><button type="button" class="btn" data-show-sources '
                    'aria-pressed="false">Show sources</button></div><div class="mc-flow-strip%s"><b>FLOW %s</b><ol>%s</ol>'
                    '<p class="mc-flow-problem" role="status">%s</p><p class="mc-repo-keys" '
                    'data-repo-keys="pipeline.stages pipeline.stage_when">pipeline.stages and pipeline.stage_when are repo '
                    'keys: a change to them always saves to this project, committed.%s</p></div>'
                    '<table class="mc-stages-table"><thead><tr><th><span class="mc-sr">Order</span></th><th>Stage</th>'
                    '<th>On</th><th>Model</th><th>Runner</th><th>Effort</th><th>Runs when</th><th>Timeout</th></tr></thead>'
                    '<tbody>%s</tbody></table>'
                    % ("Resolved from %s." % esc(data["active"]) if data.get("active") else "What each stage runs on.",
                       " invalid" if problem else "", "✗" if problem else "✓", chips, esc(problem),
                       " Drag a row to reorder it." if data.get("reorder") else "",
                       "".join(stage_row(stage, data, show) for stage in flow))))

    # Observers: one card per entry, or the empty state.
    results, cards = data.get("observer_last") or {}, []
    for one, problem in data.get("observers") or []:
        name = str(one.get("name") or "unnamed")
        last, tone = ("ignored: " + problem, "pink") if problem else results.get(name, ("no result recorded", "dim"))
        on, stages = one.get("on_findings"), one.get("stages")
        rules = "".join('<li class="mc-rule c-%s" data-rule="%s">%s → %s</li>'
                        % (RULE_TONES.get(str(v), "dim"), esc(k), esc(k), esc(v))
                        for k, v in (sorted(on.items()) if isinstance(on, dict) else []))
        cards.append('<article class="mc-observer c-%s" data-observer="%s"><header><h3>%s%s</h3><span>timeout %s</span></header>'
                     '<p class="mc-pills"><em>stages</em>%s</p>%s<p class="mc-onerror">on_error %s</p><p class="mc-last">%s</p></article>'
                     % (tone, esc(name), EYE_SVG, esc(name),
                        "%ds" % one["timeout_s"] if num(one.get("timeout_s")) and one["timeout_s"] > 0 else "60s",
                        "".join('<span class="mc-stage-chip">%s</span>' % esc(s) for s in (stages if isinstance(stages, list) else [stages or "*"])),
                        '<ul class="mc-rules"><li>on_findings</li>%s</ul>' % rules if rules else "",
                        esc(one.get("on_error") or "default"), esc(last)))
    out.append(part("observers", '<div class="mc-head"><div><h2>Observers</h2><p class="mc-sub">Commands that watch a stage '
                    'and report findings. Repo key <code>observers</code>; off until a project adds one.</p></div>%s</div>%s'
                    % ('<a class="btn dashed" href="#sec-observers">+ Add observer</a>' if slug else "",
                       '<div class="mc-observers">%s</div>' % "".join(cards) if cards else
                       '<p class="mc-empty" data-empty="observers">No observers yet. Add one to watch a stage.</p>')))

    # Limits & spend: a bar per in-flight issue against the cap.
    cap, raw = as_int(data.get("max_tokens") or 0), data.get("warn_at") or 0.8
    try:
        warn = float(raw)
        warn = warn if 0 < warn <= 1 else None  # nan is neither
    except (TypeError, ValueError):
        warn = None
    top = max([1] + [one["tokens"] for one in data.get("in_flight") or []])
    bars = []
    for one in data.get("in_flight") or []:
        # Each block an owner lifted granted one more full limit.
        limit = cap * one["limits"]
        share = 100.0 * one["tokens"] / (limit or top)
        state, tone = ("budget-blocked", "pink") if cap and (one["stopped"] or share >= 100) else (
            ("warn", "amber") if cap and warn and share >= 100 * warn else ("", "cyan"))
        notes = [x for x in ("of %s: raised by an earlier block" % short_count(limit) if cap and one["limits"] > 1 else "",
                             "budget-blocked" if one["stopped"] else "over the limit" if cap and share >= 100 else "") if x]
        bars.append('<li data-issue="%d" data-tokens="%d" data-limit="%d" class="%s c-%s"><span>#%d</span><i class="%s"></i><b>%s</b>%s</li>'
                    % (one["issue"], one["tokens"], limit, state, tone, one["issue"], vc(share),
                       short_count(one["tokens"]), "<em>%s</em>" % " · ".join(notes) if notes else ""))
    out.append(part("limits", '<h2>Limits &amp; spend</h2><p class="mc-sub">limits.tokens_per_issue <b>%s</b> · warn_at '
                    '<b>%s</b>.%s</p><ul class="mc-spend %s" data-warn="%s"%s>%s</ul>%s'
                    % (short_count(cap) if cap else "unset", "%g" % warn if warn else "not a share from 0 to 1",
                       " An issue over the cap is budget-blocked." if cap else " With no cap, no issue is stopped for its tokens.",
                       vc(100 * (warn or 0)), int(100 * warn) if warn else "", "" if cap and warn else " data-uncapped",
                       "".join(bars) or '<li class="mc-empty">No issue is in flight.</li>',
                       '<p class="mc-warnkey">┆ warn at %d%%</p>' % int(100 * warn) if cap and warn and bars else ""),
                    cls="mc-panel half"))

    # Notifications: the sinks, lit when configured, and the event chips.
    sinks, events = data.get("sinks") or {}, data.get("events") or []
    out.append(part("notifications", '<h2>Notifications</h2><p class="mc-sub">Where messages go, and which events send one. '
                    'No event picked means all.</p><ul class="mc-sinks">%s</ul><h3>notifications.events</h3><div class="mc-events">%s</div>'
                    % ("".join('<li class="%s" data-sink="%s"><i></i>%s<span class="mc-sr">%s</span></li>'
                               % ("lit" if sinks.get(name) == "configured" else "", name, name,
                                  " " + sinks.get(name, "not configured")) for name in SINKS),
                       "".join('<button type="button" class="%s" data-event="%s" aria-pressed="%s">%s</button>'
                               % ("on" if name in events else "", esc(name), "true" if name in events else "false", esc(name))
                               for name in dict.fromkeys(NOTIFY_EVENTS + tuple(events)))),
                    cls="mc-panel half"))

    # Resolved values: the key / value / layer list from --show.
    out.append(part("resolved", head("Resolved values", "pipeline-config.sh --show") + '<input type="search" '
                    'aria-label="Filter keys" data-filter="resolved" aria-controls="resolved-values" placeholder="filter keys">'
                    '<div class="mc-scroll" tabindex="0" role="region" aria-label="Resolved values"><table id="resolved-values">%s</table></div>'
                    % "".join('<tr data-resolved-key="%s" data-resolved-layer="%s"><th scope="row">%s</th><td>%s</td>'
                              '<td class="o-%s">%s</td></tr>' % (esc(k), esc(layer), esc(k), esc(shown_value(k, value)), esc(layer), esc(layer))
                              for k, value, layer in ((k, v[0], layer_name(v[1])) for k, v in sorted(show.items()))),
                    cls="mc-panel half deep"))

    # Skills: the winning skill per name and the ones it shadows.
    out.append(part("skills", '<h2>Skills</h2><p class="mc-sub">One skill per name: role, then repo, then global wins.</p><ul>%s</ul>'
                    % ("".join('<li data-skill="%s" data-scope="%s"><b>%s</b><span class="c-%s">%s</span>%s</li>'
                               % (esc(one["name"]), esc(one["scope"]), esc(one["name"]), SCOPE_TONES.get(one["scope"], "dim"),
                                  esc(one["from"]), "<p>shadows %s</p>" % ", ".join("<s>%s</s>" % esc(s) for s in one["shadowed"])
                                  if one["shadowed"] else "") for one in data.get("skills") or [])
                       or '<li class="mc-empty">No skill is installed in any scope.</li>'), cls="mc-panel half"))
    return "".join(out)


# ── the shared stylesheet ───────────────────────────────────────────────────

# The Mission Control tokens live in talos_ui (TOKENS_LIGHT/TOKENS_DARK), so the
# one token block stays one block; these are the deck's own rules. A c-<tone> or
# o-<layer> class picks --c, the colour the element and its children draw in.
TONES = ("cyan", "violet", "mint", "amber", "pink", "rose", "blue")
LAYER_TONES = {"default": "--faint", "global": "--mc-blue", "repo": "--mc-violet", "project": "--mc-violet",
               "user-project": "--mc-mint", "env": "--mc-amber", "resolved": "--mc-cyan"}

MC_CSS = (
    "".join(".c-%s{--c:var(--mc-%s)}" % (t, t) for t in TONES) + ".c-dim{--c:var(--faint)}"
    + "".join(".o-%s{--c:var(%s)}" % one for one in LAYER_TONES.items()) +
    # The page: the 56 px grid, the full-width header and strip, the deck column.
    "body:has(.mc-main){padding:0;background-image:linear-gradient(var(--mc-grid) 1px,transparent 1px),"
    "linear-gradient(90deg,var(--mc-grid) 1px,transparent 1px);background-size:56px 56px}"
    ".wrap:has(>.mc-main){max-width:none;padding:0}"
    ".mc-main,main.mc-main{max-width:1440px;margin:0 auto;padding:32px 32px 64px;display:flex;flex-wrap:wrap;gap:24px 16px;"
    "align-items:stretch;overflow:visible}"
    "#messages:empty{display:none}header.top,.mc-strip{margin-bottom:0}"
    ".mc-sr,.mc-contents>h1{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}"
    # A part is a region of the deck; mc-panel gives it a surface.
    "section.mc-part{flex:1 1 100%;min-width:0;background:none;border:0;border-radius:0;padding:0;margin:0;color:var(--ink);scroll-margin-top:96px}"
    "section.mc-panel{padding:24px;border-radius:20px;background:var(--panel);border:1px solid var(--line)}"
    "section.mc-panel.deep{background:var(--mc-deep)}section.mc-panel.hollow{border-style:dashed}"
    "section.mc-panel.wide{flex:999 1 560px}section.mc-panel.half{flex:1 1 420px}section.mc-panel.narrow{flex:1 1 360px}"
    "section.mc-sec-lanes.wide{flex-basis:640px}section.mc-sec-throughput.half{flex-basis:520px}"
    "section.mc-sec-needs{flex:1 1 340px}"
    ".mc-part h2,.mc-config h2{margin:0;display:block;font:600 1.25rem/1.3 var(--disp);letter-spacing:-.01em;text-transform:none;color:inherit}"
    ".mc-part h3{margin:0}.mc-part p,.mc-part dl,.mc-part dd{margin:0}.mc-part ul,.mc-part ol{list-style:none;margin:0;padding:0}"
    ".mc-part code{font-size:.9375em;color:var(--ink)}.mc-part em{font-style:normal}"
    ".mc-head{display:flex;flex-wrap:wrap;justify-content:space-between;align-items:center;gap:8px 16px;margin-bottom:18px}"
    ".mc-part .mc-sub{margin-top:4px;font-size:0.8125rem;color:var(--muted);max-width:76ch}"
    ".mc-note,.mc-key,.mc-foot{font:400 0.75rem var(--mono);color:var(--muted)}.mc-part .mc-foot{margin-top:12px;color:var(--faint)}"
    ".mc-key{display:flex;flex-wrap:wrap;gap:6px 16px}.mc-key span{display:inline-flex;align-items:center;gap:6px}"
    ".mc-dot{flex:none;width:8px;height:8px;border-radius:50%;background:var(--c)}.mc-dot.hollow{background:none;border:1px solid var(--mc-dash)}"
    ".mc-ico{flex:none}.mc-empty{color:var(--muted);font-size:0.875rem}"
    ".mc-part b[class^=c-],.mc-part dd[class^=c-]{color:var(--c,inherit)}"
    # Controls: 44 px, one look.
    ".mc-part a,.mc-part button,.mc-part summary,.mc-part input,.mc-part select,#savebar button{min-height:44px;min-width:44px}"
    ".mc-part .btn,#savebar .btn{display:inline-flex;align-items:center;justify-content:center;gap:10px;padding:0 18px;border-radius:10px;"
    "border:1px solid var(--line-2);background:var(--raised);color:var(--ink);font:600 0.875rem var(--sans);text-decoration:none}"
    ".mc-part .btn:hover{border-color:var(--mc-cyan);box-shadow:none;text-decoration:none}"
    ".mc-part .btn.primary,#savebar .btn.primary{border-color:transparent;background:var(--mc-cyan);color:var(--bg);font-weight:700}"
    ".mc-part .btn.dashed{border-style:dashed}"
    ".mc-part input,.mc-part select{padding:0 14px;border-radius:10px;border:1px solid var(--line-2);background:var(--panel-2);color:var(--ink);font:400 0.875rem var(--mono)}"
    ".mc-segs{display:inline-flex;gap:4px;padding:3px;border:1px solid var(--line-2);border-radius:12px;background:var(--panel-2)}"
    ".mc-part .mc-seg{display:inline-grid;place-items:center;padding:0 12px;border-radius:9px;color:var(--muted);font:600 0.75rem var(--mono);text-decoration:none}"
    ".mc-part .mc-seg:hover{color:var(--ink)}"
    ".mc-menu{position:relative}.mc-part .mc-menu summary{list-style:none;margin:0;cursor:pointer;display:inline-flex;align-items:center;justify-content:center;gap:10px;"
    "border-radius:10px;border:1px solid var(--line-2);background:var(--raised);color:var(--muted);font:600 0.875rem var(--sans)}"
    ".mc-menu summary::-webkit-details-marker{display:none}"
    ".mc-part .mc-menu.wide summary{padding:0 20px;background:var(--mc-live);border-color:var(--mc-live-line);color:var(--mc-live-ink);animation:mc-breathe 3s ease-in-out infinite}"
    ".mc-menu .mc-pop{position:absolute;right:0;top:calc(100% + 8px);z-index:12;width:min(340px,84vw);display:grid;gap:10px;padding:14px;border-radius:12px;"
    "background:var(--panel-2);border:1px solid var(--line-2);box-shadow:var(--sh-2);font-size:0.8125rem;color:var(--muted)}"
    ".mc-pop code{display:block;padding:10px 12px;border-radius:8px;background:var(--bg);overflow-wrap:anywhere;font:400 0.8125rem/1.5 var(--mono);user-select:all}"
    # The header (#1339's pieces, in the canvas's look).
    "header.top,header:has(>.mc-contents){display:flex;flex-wrap:wrap;align-items:center;gap:12px 16px;margin:0;padding:14px 32px;border-bottom:1px solid var(--line);background:var(--mc-top)}"
    ".mc-contents{display:contents}header [data-piece]{flex:none}"
    ".brand{gap:10px;min-height:44px;font:700 1rem var(--disp);letter-spacing:.28em;text-transform:uppercase}.brand svg{width:36px;height:36px}"
    "header .dd-btn,header .picker summary,header .saves-to select{min-height:44px;border-radius:10px;border-color:var(--line-2);background:var(--panel-2);box-shadow:none;font:500 0.875rem var(--mono)}"
    "header .tabs{gap:4px;padding:3px;border-color:var(--line-2);border-radius:12px;background:var(--panel-2)}"
    "header .tabs .tab{min-height:44px;padding:0 16px;border-radius:9px}"
    "header .tabs .tab[aria-current=page]{box-shadow:inset 0 0 0 1px var(--mc-live-line)}"
    "header .themes{padding:3px;border-radius:12px;border-color:var(--line-2);background:var(--panel-2)}"
    "header .themes a,header .themes button{display:inline-grid;place-items:center;min-height:44px;min-width:44px;border-radius:9px;font:500 0.75rem var(--sans)}"
    "header [data-piece=meta]{margin-left:auto}header [data-piece=meta] .meta{margin:0;font:400 0.75rem var(--mono);color:var(--faint)}"
    # The map's header has more pieces: what wraps stays on the right, where it was.
    ".mc-contents>[data-piece=lanes-live]{margin-left:auto}"
    ".mc-below .kpi{border-radius:var(--r)}"
    "header .livepill{gap:10px;min-height:44px;padding:0 14px;background:var(--mc-live);border:1px solid var(--mc-live-line);color:var(--mc-live-ink);font:500 0.8125rem var(--mono)}"
    "header .livepill i{width:8px;height:8px;border-radius:50%;background:var(--mc-cyan);box-shadow:0 0 0 0 var(--mc-cyan)}"
    ".mc-contents>.pill{display:block;max-width:20rem;overflow:hidden;text-overflow:ellipsis;font-weight:500}"
    ".mc-contents>.pill .dot{display:inline-block;margin-right:6px}"
    # The event ticker: two copies side by side, so half the track is one loop.
    "section.mc-strip{overflow:hidden;border-bottom:1px solid var(--line);background:var(--mc-top)}"
    ".mc-marquee{display:flex;width:max-content;min-width:200%;animation:mc-marquee 60s linear infinite}"
    ".mc-strip:hover .mc-marquee,.mc-strip:focus-within .mc-marquee{animation-play-state:paused}"
    ".mc-marquee ul{flex:1 0 auto;display:flex}"
    ".mc-marquee li{display:flex;align-items:center;gap:8px;padding:10px 22px;border-right:1px solid var(--line);white-space:nowrap;font:400 0.8125rem var(--mono);color:var(--ink)}"
    ".mc-marquee time{color:var(--faint)}.mc-marquee .mc-dot{width:6px;height:6px;box-shadow:0 0 8px var(--c)}"
    # Hero
    ".mc-hero{display:flex;flex-wrap:wrap;align-items:flex-end;justify-content:space-between;gap:24px}"
    ".mc-part .mc-eyebrow{font:500 0.75rem var(--mono);letter-spacing:.3em;color:var(--mc-cyan);overflow-wrap:anywhere}"
    ".mc-part .mc-title{margin:10px 0 6px;font:700 clamp(2.5rem,6vw,4rem)/1 var(--disp);letter-spacing:-.03em;color:var(--ink);overflow-wrap:anywhere}"
    ".mc-lead{color:var(--muted)}.mc-lead b{font-family:var(--mono);font-weight:500}.mc-hero-actions{display:flex;flex-wrap:wrap;gap:12px}"
    # KPI tiles
    ".mc-part.mc-kpis{display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:16px}"
    ".mc-kpi{position:relative;display:flex;flex-direction:column;min-height:190px;padding:20px 20px 0;border-radius:16px;background:var(--panel);border:1px solid var(--line);overflow:hidden}"
    ".mc-kpi::before,.mc-fact::before{content:\"\";position:absolute;top:0;left:20px;right:20px;height:1px;background:var(--c)}"
    ".mc-kpi-top{display:flex;justify-content:space-between;gap:8px;font:500 0.75rem var(--mono);color:var(--muted)}"
    ".mc-kpi-top span{letter-spacing:.14em;text-transform:uppercase}.mc-kpi-top em{font-weight:600;color:var(--c,inherit);text-align:right}"
    ".mc-part .mc-kpi-value{display:flex;align-items:baseline;gap:8px;margin-top:10px;font:500 0.875rem var(--mono);color:var(--muted)}"
    ".mc-kpi b{font:700 2.75rem/1 var(--disp);letter-spacing:-.02em;color:var(--ink)}"
    ".mc-part .mc-kpi-note{margin:6px 0 auto;font-size:0.8125rem;color:var(--muted);overflow-wrap:anywhere}"
    ".mc-spark{display:block;width:calc(100% + 40px);height:52px;margin:10px -20px 0}"
    ".mc-spark .area{fill:var(--c);fill-opacity:.1}.mc-spark .line{fill:none;stroke:var(--c);stroke-width:2;stroke-linejoin:round;stroke-dasharray:700;animation:mc-draw 2.4s ease-out both}"
    ".mc-slots{display:flex;gap:6px;margin:14px 0 20px}.mc-slots i{flex:1;height:10px;border-radius:3px;background:var(--mc-off)}"
    ".mc-slots i.on{background:var(--c);box-shadow:0 0 10px color-mix(in srgb,var(--c) 50%,transparent)}"
    # Pipeline: each node draws its own half of the two connectors beside it,
    # so a wrapped row never reaches past its own edge.
    ".mc-flow{display:grid;grid-template-columns:repeat(auto-fit,minmax(104px,1fr));gap:24px 0}"
    ".mc-node{position:relative;min-width:0;display:flex;flex-direction:column;align-items:center;gap:8px;padding:0 4px;text-align:center}"
    ".mc-node::before,.mc-node::after{content:\"\";position:absolute;top:26px;height:12px;--rail:var(--mc-off);"
    "background:linear-gradient(var(--rail),var(--rail)) 0 50%/100% 2px no-repeat}"
    ".mc-node::before{left:0;right:calc(50% + 34px)}.mc-node::after{left:calc(50% + 34px);right:0}"
    ".mc-node:first-child::before,.mc-node:last-child::after{display:none}"
    ".mc-node.live::after,.mc-node.fed::before{--rail:color-mix(in srgb,var(--mc-cyan) 53%,transparent);"
    "background:radial-gradient(circle,var(--mc-cyan) 0 4px,transparent 6px) -14px 50%/14px 12px no-repeat,linear-gradient(var(--rail),var(--rail)) 0 50%/100% 2px no-repeat}"
    ".mc-node.live::after{animation:mc-out 2.4s linear infinite}.mc-node.fed::before{animation:mc-in 2.4s linear infinite}"
    ".mc-orb{position:relative;width:64px;height:64px;display:grid;place-items:center;border-radius:50%;background:var(--panel-2);border:2px solid var(--mc-off);color:var(--faint)}"
    ".mc-orb b{font:700 1.25rem var(--disp)}.mc-node.conditional .mc-orb{border-style:dashed;border-color:var(--mc-dash)}"
    ".mc-node.lit .mc-orb{border-color:var(--c);color:var(--ink);box-shadow:0 0 24px color-mix(in srgb,var(--c) 33%,transparent),inset 0 0 12px color-mix(in srgb,var(--c) 20%,transparent)}"
    ".mc-node.live .mc-orb::after{content:\"\";position:absolute;inset:-2px;border-radius:50%;border:2px solid var(--c);animation:mc-ping 2s ease-out infinite}"
    ".mc-node-name{font:600 0.875rem var(--disp);letter-spacing:.04em;overflow-wrap:anywhere}.mc-avg{font:400 0.75rem var(--mono);color:var(--faint)}"
    ".mc-when{display:inline-block;max-width:100%;padding:2px 4px;border-radius:5px;border:1px dashed var(--mc-dash);font:500 0.75rem var(--mono);color:var(--muted);overflow-wrap:anywhere}"
    ".mc-obs-badge{display:inline-flex;align-items:center;gap:6px;max-width:100%;padding:2px 8px;border-radius:6px;background:var(--mc-warm-2);border:1px solid var(--mc-warm-line);"
    "font:600 0.75rem var(--mono);color:var(--mc-warm-ink);overflow-wrap:anywhere}"
    ".mc-node ul{width:100%;display:grid;justify-items:center;gap:6px}.mc-node li{width:100%;max-width:150px}"
    ".mc-issue-chip>*{display:block;padding:8px 10px;border-radius:10px;background:var(--panel-2);border:1px solid color-mix(in srgb,var(--c) 33%,transparent);text-align:left;text-decoration:none;font-size:0.75rem;line-height:1.35;color:var(--ink)}"
    ".mc-issue-chip>a:hover{border-color:var(--c);text-decoration:none}.mc-issue-chip b{display:block;font:700 0.75rem var(--mono);color:var(--c,inherit)}"
    ".mc-issue-chip a>span,.mc-issue-chip span>span{display:block;margin-top:2px;overflow-wrap:anywhere}.mc-more{font:400 0.75rem var(--mono);color:var(--muted)}"
    ".mc-part .mc-strip-facts{display:grid;grid-template-columns:repeat(auto-fit,minmax(145px,1fr));gap:10px;margin-top:24px}"
    ".mc-strip-facts div{padding:12px 14px;border-radius:12px;background:var(--panel-2);border:1px solid var(--line)}"
    ".mc-strip-facts dt,.mc-lane dt,.mc-project dt{font:500 0.75rem var(--mono);letter-spacing:.08em;text-transform:uppercase;color:var(--faint)}"
    ".mc-strip-facts dd{display:flex;flex-wrap:wrap;align-items:baseline;gap:2px 8px;font:400 0.75rem var(--mono);color:var(--muted)}.mc-part .mc-strip-facts dd{margin-top:4px}"
    ".mc-strip-facts b{font:700 1.125rem var(--mono);color:var(--ink)}"
    # Lanes
    ".mc-ringsvg{flex:none;fill:none}.mc-ringsvg .track{stroke:var(--mc-track)}.mc-ringsvg .arc{stroke:var(--c,var(--mc-cyan));stroke-linecap:round}"
    ".mc-ringsvg text{fill:var(--ink);font:700 0.8125rem var(--mono)}"
    ".mc-lanes{display:grid;gap:12px}"
    ".mc-lane{display:flex;flex-wrap:wrap;align-items:center;gap:12px 18px;padding:16px;border-radius:14px;background:var(--panel-2);border:1px solid var(--line)}"
    ".mc-lane.free{border-style:dashed;background:none;color:var(--faint)}.mc-lane.free .track{stroke-dasharray:4 6}.mc-lane.free .arc{display:none}.mc-lane.free text{fill:var(--faint)}"
    ".mc-lane-main{flex:1 1 240px;min-width:0;display:grid;gap:8px;justify-items:start}"
    ".mc-lane h3{display:flex;flex-wrap:wrap;align-items:baseline;gap:4px 10px;font:600 1rem/1.35 var(--disp);letter-spacing:0}"
    ".mc-lane h3 a,.mc-lane h3 b{font:700 0.875rem var(--mono);color:var(--c,inherit)}.mc-lane h3 a{display:inline-flex;align-items:center}"
    ".mc-tag{padding:2px 8px;border-radius:6px;background:var(--mc-warm-2);border:1px solid var(--mc-warm-line);color:var(--mc-warm-ink);font:600 0.75rem var(--mono)}"
    ".mc-pills{display:flex;flex-wrap:wrap;align-items:center;gap:6px}"
    ".mc-pills>span:not(.mc-live){padding:3px 8px;border-radius:6px;background:var(--raised);border:1px solid var(--line-2);font:500 0.75rem var(--mono);color:var(--ink);overflow-wrap:anywhere}"
    ".mc-pills>span.tone{border-color:color-mix(in srgb,var(--c) 40%,transparent);color:var(--c,inherit)}.mc-pills>em{align-self:center;font:500 0.75rem var(--mono);color:var(--faint)}"
    ".mc-track{display:flex;gap:4px;width:100%}.mc-track i{flex:1;height:4px;border-radius:2px;background:var(--mc-off)}.mc-track i.on,.mc-track i.at{background:var(--c)}"
    ".mc-track i.at{box-shadow:0 0 10px var(--c)}"
    ".mc-lane dl{display:flex;gap:20px}.mc-lane dd{font:700 1.125rem var(--mono)}"
    # Needs you: the one warm panel.
    "section.mc-panel.warm{background:var(--mc-warm);border-color:var(--mc-warm-line);color:var(--mc-warm-ink)}"
    ".warm .mc-head{margin-bottom:0}.mc-part.warm .mc-sub{margin:2px 0 16px;color:var(--mc-warm-muted)}"
    ".mc-count{padding:2px 10px;border-radius:999px;background:var(--mc-amber);color:var(--bg);font:700 0.8125rem var(--mono)}"
    ".warm ul{display:grid;gap:10px}.warm li>*{display:grid;gap:4px;padding:14px;border-radius:12px;background:var(--mc-warm-2);border:1px solid var(--mc-warm-line);color:var(--mc-warm-ink);text-decoration:none}"
    ".warm li>a:hover{border-color:var(--mc-amber);text-decoration:none}.mc-needs-top{display:flex;justify-content:space-between;gap:8px;font:400 0.8125rem var(--mono);color:var(--mc-warm-muted)}"
    ".mc-needs-top b{color:var(--mc-amber);overflow-wrap:anywhere}.warm strong{font:600 0.9375rem var(--disp);overflow-wrap:anywhere}.mc-why{font-size:0.8125rem;color:var(--mc-warm-muted);overflow-wrap:anywhere}"
    ".mc-part .mc-needs-all{margin-top:14px;font-size:0.875rem;color:var(--mc-amber)}.mc-needs-all summary{display:flex;align-items:center;margin:0;cursor:pointer;color:var(--mc-amber)}"
    # Throughput and tokens
    ".mc-range,.mc-scores{scroll-margin-top:40vh}.mc-range:not(.standing),.mc-scores:not(.standing){display:none}"
    ".mc-part .mc-range:target{display:block}.mc-part .mc-scores:target{display:grid}"
    ".mc-part:has(.mc-range:target) .mc-range:not(:target),.mc-part:has(.mc-scores:target) .mc-scores:not(:target){display:none}"
    + ",".join([".mc-part:not(:has(.mc-range:target,.mc-scores:target)) .mc-seg.standing"]
               + ["#part-throughput:has(#range-%s:target) [href=\"#range-%s\"]" % (r, r) for r in ("7d", "14d", "30d")]
               + ["#part-quality:has(#by-%s:target) [href=\"#by-%s\"]" % (g, g) for g in ("stage", "profile", "model")])
    + "{background:var(--accent-bg);color:var(--ink);box-shadow:inset 0 0 0 1px var(--mc-live-line)}"
    ".mc-total{display:flex;align-items:baseline;gap:10px;font:500 0.8125rem var(--mono);color:var(--muted)}.mc-total b{font:700 2.25rem/1 var(--disp);color:var(--ink)}"
    ".mc-part .mc-bars{display:flex;gap:6px;height:230px;margin-top:18px;background:linear-gradient(var(--line),var(--line)) 0 calc(100% - 24px)/100% 1px no-repeat}"
    "[data-range=\"30D\"] .mc-bars{gap:3px}"
    ".mc-bars li{flex:1;min-width:0;display:flex;flex-direction:column;justify-content:flex-end}"
    ".mc-bars i{display:block;height:calc((100% - 30px)*var(--v)/100);border-radius:4px 4px 1px 1px;background:var(--mc-bar);transform-origin:bottom;animation:mc-rise .9s cubic-bezier(.2,.8,.2,1) both}"
    ".mc-bars li:last-child i{background:var(--mc-cyan);box-shadow:0 0 18px color-mix(in srgb,var(--mc-cyan) 53%,transparent)}"
    ".mc-bars span{flex:none;height:30px;padding-top:12px;text-align:center;font:400 0.75rem/1.5 var(--mono);color:var(--faint);white-space:nowrap;overflow:visible}"
    ".mc-cache{display:flex;align-items:center;gap:10px;font-family:var(--mono)}.mc-cache b{display:block;font-size:1rem}.mc-cache span{font-size:0.75rem;color:var(--muted)}"
    ".mc-token-rows{display:grid;gap:10px}.mc-token-rows li:not(.mc-empty){display:grid;grid-template-columns:92px minmax(0,1fr) 56px;align-items:center;gap:12px;font:500 0.8125rem var(--mono)}"
    ".mc-token-rows b{text-align:right}.mc-token-rows span{overflow-wrap:anywhere}"
    # One bar: the track is the element, the fill its ::before at --v percent.
    ".mc-token-rows i,.mc-scores i,.mc-spend i,.mc-judge i,.mc-clean div{display:block;height:10px;border-radius:5px;background:var(--mc-track);overflow:hidden}"
    ".mc-token-rows i::before,.mc-scores i::before,.mc-spend i::before,.mc-judge i::before{content:\"\";display:block;width:calc(var(--v)*1%);height:100%;border-radius:inherit;background:var(--c);transform-origin:left;animation:mc-grow 1.1s cubic-bezier(.2,.8,.2,1) both}"
    ".mc-token-rows i::before{background:linear-gradient(90deg,var(--mc-cyan),var(--mc-violet))}"
    # Gate verdicts
    ".mc-part table{width:100%;font-size:0.8125rem}.mc-part tbody tr:hover td{background:none}"
    ".mc-gates{table-layout:fixed}.mc-gates th,.mc-gates td{padding:3.5px 0;border:0;vertical-align:middle}"
    ".mc-gates th{width:106px;font:500 0.75rem var(--mono);letter-spacing:0;text-transform:none;color:var(--muted);overflow-wrap:anywhere}"
    ".mc-gates td:last-child{width:52px;text-align:right;font:700 0.8125rem var(--mono)}"
    ".mc-cells{display:grid;grid-template-columns:repeat(14,minmax(0,1fr));gap:3px}"
    ".mc-cell{display:block;height:20px;border-radius:4px;background:var(--mc-track)}.mc-cell.pass{background:var(--mc-pass)}.mc-cell.fix-round{background:var(--mc-rail)}"
    ".mc-cell.blocked{background:var(--mc-pink)}.mc-cell.observer-failed{background:var(--mc-failbg);border:1px solid var(--mc-pink)}.mc-cell.skipped{background:none;border:1px dashed var(--mc-dash)}"
    ".mc-key .mc-cell{width:10px;height:10px;border-radius:3px}.mc-sec-gates .mc-key{margin-top:14px}"
    # Quality
    ".mc-quality{display:flex;flex-wrap:wrap;align-items:center;gap:18px}.mc-gauge-big{position:relative;width:132px;height:132px;flex:none}"
    ".mc-gauge-big p{position:absolute;inset:0;display:grid;place-content:center;text-align:center;font:400 0.75rem var(--mono);color:var(--muted)}.mc-gauge-big b{font:700 1.75rem/1.2 var(--disp);color:var(--ink)}"
    ".mc-score-groups{flex:1;min-width:150px}.mc-scores{gap:8px}.mc-scores.standing{display:grid}"
    ".mc-scores li{display:grid;grid-template-columns:minmax(70px,1fr) 1.2fr 36px;align-items:center;gap:8px;font:500 0.75rem var(--mono)}.mc-scores i{height:6px}.mc-scores span{overflow-wrap:anywhere}"
    ".mc-scores b{text-align:right;color:var(--c,inherit)}"
    ".mc-report{display:grid;gap:6px;padding:14px 16px;border-radius:12px;background:var(--panel-2);font-size:0.9375rem;overflow-wrap:anywhere}"
    ".mc-report+.mc-quality{margin-top:16px}.mc-sec-quality.hollow .mc-empty{font:600 1rem var(--disp);color:var(--ink)}"
    # Projects
    ".mc-projects{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(300px,100%),1fr));gap:16px}"
    ".mc-project{display:flex;flex-direction:column;gap:16px;min-width:0;padding:20px;border-radius:18px;background:var(--panel);border:1px solid var(--line)}"
    ".mc-project header,.mc-profile header,.mc-observer header{display:flex;justify-content:space-between;align-items:flex-start;gap:8px;margin:0;padding:0;border:0;background:none}"
    ".mc-project header>div{min-width:0}.mc-project small{display:block;font:400 0.75rem var(--mono);color:var(--faint)}.mc-project h3{font:700 1.25rem var(--disp);overflow-wrap:anywhere}"
    ".mc-state{display:inline-flex;align-items:center;gap:6px;padding:4px 10px;border-radius:999px;border:1px solid color-mix(in srgb,var(--c) 40%,transparent);color:var(--c,inherit);font:500 0.75rem var(--mono)}"
    ".mc-state i,.mc-live i{width:6px;height:6px;border-radius:50%;background:var(--c)}"
    ".mc-project dl{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:8px}.mc-project dt{letter-spacing:0}.mc-project dd{font:700 1.125rem var(--mono)}"
    ".mc-clean div{height:6px}.mc-clean i{display:block;height:100%;width:calc(var(--v)*1%);border-radius:inherit;background:var(--c);transform-origin:left;animation:mc-grow 1.1s cubic-bezier(.2,.8,.2,1) both}"
    ".mc-part .mc-clean p{display:flex;justify-content:space-between;margin-top:8px;font:400 0.75rem var(--mono);color:var(--faint)}.mc-clean b{font-weight:400;color:var(--ink)}"
    ".mc-project footer{display:flex;flex-wrap:wrap;gap:8px;margin-top:auto}.mc-project footer .btn{flex:1;padding:0 8px}.mc-project footer .mc-menu:has(.mc-ico) summary{background:var(--mc-live);border-color:var(--mc-live-line);color:var(--mc-cyan)}"
    # Add a project, and the config files no project names
    "#add.mc-add{margin:14px 0 0;padding:0}#add.mc-add .addrow{display:flex;flex-wrap:wrap;gap:8px}#add.mc-add input{flex:1 1 280px;max-width:none;padding:0 14px;background:var(--panel-2)}"
    ".mc-add #suggest h3{font:500 0.75rem var(--mono);text-transform:uppercase;color:var(--faint)}"
    ".mc-add #suggestions li{border-color:var(--line)}"
    ".mc-part #unlinked{margin:0;padding:0;border:0;background:none}.mc-part #unlinked h2{font:600 1.25rem/1.3 var(--disp)}.mc-part #unlinked small{display:block;margin:4px 0 14px;font-size:0.8125rem}"
    ".mc-part #unlinked ul{display:grid;gap:8px}.mc-part #unlinked li{padding:12px;border-radius:12px;background:var(--panel-2);border:1px solid var(--line)}.mc-part #unlinked li code{font-size:0.8125rem}"
    ".mc-part #unlinked summary{display:inline-flex;align-items:center;cursor:pointer;color:var(--accent);font-size:0.875rem}.mc-part #unlinked .menu{margin:0}"
    ".mc-below{max-width:1440px;margin:0 auto;padding:0 32px 64px}"
    ".mc-legacy{flex:1 1 100%;min-width:0;border-top:1px solid var(--line)}.mc-legacy>summary,.mc-fold>summary{display:flex;align-items:center;gap:10px;min-height:44px;margin:0;cursor:pointer;color:var(--muted);font-size:0.875rem}"
    ".mc-legacy .layout{padding:0}"
    # Settings: the rail beside the deck
    ".mc-deck{display:flex;flex-wrap:wrap;align-items:flex-start;gap:28px;max-width:1440px;margin:0 auto;padding:32px}"
    ".mc-deck .mc-main{flex:999 1 640px;min-width:0;margin:0;padding:0 0 110px;gap:28px 16px}"
    ".mc-deck aside.mc-rail{flex:1 1 220px;max-width:260px;padding:0;display:grid;gap:20px}"
    ".mc-rail nav.side{width:auto;padding:8px;gap:2px;border-radius:16px;background:var(--panel);border:1px solid var(--line)}"
    ".mc-rail nav.side a{position:relative;align-items:center;min-height:44px;padding:0 14px;border-radius:10px;font:500 0.9375rem var(--sans);color:var(--muted)}"
    ".mc-rail nav.side a:hover{background:var(--raised);color:var(--ink)}.mc-rail nav.side a[aria-current=true]{background:var(--raised);color:var(--ink)}"
    ".mc-rail nav.side a[aria-current=true]::before{content:\"\";position:absolute;left:0;top:12px;bottom:12px;width:3px;border-radius:2px;background:var(--mc-cyan);box-shadow:0 0 10px var(--mc-cyan)}"
    ".mc-rail nav.side a span+span{font:400 0.75rem var(--mono)}"
    ".mc-legend{padding:18px;border-radius:16px;background:var(--panel);border:1px solid var(--line)}.mc-legend h2{font:500 0.75rem var(--mono);letter-spacing:.16em;text-transform:uppercase;color:var(--muted)}"
    ".mc-legend p{margin:8px 0 12px;font-size:0.8125rem}.mc-legend ul{list-style:none;margin:0;padding:0;display:grid;gap:6px}"
    ".mc-badge{display:inline-block;padding:2px 8px;border-radius:6px;border:1px solid var(--c,var(--faint));color:var(--c,inherit);font:600 0.75rem var(--mono);font-style:normal;white-space:nowrap}.mc-badge.o-default{border-style:dashed}"
    ".mc-plain>h2,.mc-plain>.mc-head{margin-bottom:14px}"
    ".mc-facts{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:12px}"
    ".mc-fact{position:relative;padding:16px;border-radius:14px;background:var(--panel);border:1px solid var(--line);overflow:hidden}"
    ".mc-fact>span{font:500 0.75rem var(--mono);letter-spacing:.12em;text-transform:uppercase;color:var(--faint)}.mc-fact>b{display:block;margin:6px 0 10px;font:700 1.375rem var(--mono);overflow-wrap:anywhere}"
    # Profiles
    ".mc-profile-cards{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(240px,100%),1fr));gap:16px}"
    ".mc-profile{display:flex;flex-direction:column;gap:14px;min-width:0;padding:20px;border-radius:20px;background:var(--panel);border:1px solid var(--line);transition:transform .3s ease,border-color .3s}"
    ".mc-profile:hover{transform:translateY(-4px)}.mc-profile.chosen{border-color:color-mix(in srgb,var(--c) 67%,transparent);box-shadow:0 0 0 1px color-mix(in srgb,var(--c) 33%,transparent),0 20px 60px -20px color-mix(in srgb,var(--c) 40%,transparent)}"
    ".mc-profile header .mc-pills{flex-direction:column;align-items:flex-end}.mc-profile h3{font:700 1.5rem var(--disp);overflow-wrap:anywhere}"
    ".mc-live{--c:var(--mc-mint);display:inline-flex;align-items:center;gap:6px;padding:4px 10px;border-radius:999px;border:1px solid color-mix(in srgb,var(--mc-mint) 45%,transparent);color:var(--mc-mint);font:600 0.75rem var(--mono)}"
    ".mc-core{flex:none;fill:none;stroke:var(--c)}.mc-core .a{stroke-opacity:.35;stroke-dasharray:1 5}.mc-core .b{stroke-opacity:.7;stroke-width:2;stroke-dasharray:40 18 6 18;animation-duration:7s;animation-direction:reverse}"
    ".mc-core .c{fill:var(--c);fill-opacity:.14;stroke-width:1.5}.mc-core .d{fill:var(--c);stroke:none}"
    ".mc-model{padding:12px 14px;border-radius:12px;background:var(--panel-2);border:1px solid var(--line)}.mc-model p{display:flex;justify-content:space-between;align-items:center;gap:8px;font:500 0.75rem var(--mono);letter-spacing:.12em;text-transform:uppercase;color:var(--faint)}"
    ".mc-model .mc-badge{letter-spacing:0;text-transform:none}.mc-model>b{display:block;margin-top:4px;font:700 1.125rem var(--mono);overflow-wrap:anywhere}"
    ".mc-rows{display:grid;gap:8px;font-size:0.875rem}.mc-rows p{display:grid;grid-template-columns:70px minmax(0,1fr) max-content;align-items:center;gap:10px}.mc-rows span{color:var(--muted)}.mc-rows b{font:400 0.875rem var(--mono);overflow-wrap:anywhere}"
    ".mc-judge{display:grid;grid-template-columns:max-content 1fr max-content;align-items:center;gap:10px;font:500 0.8125rem var(--mono)}.mc-judge span{color:var(--muted)}.mc-judge i{height:6px}"
    ".mc-profile>.btn{margin-top:auto}.mc-profile.chosen>.btn{border-color:color-mix(in srgb,var(--c) 53%,transparent);background:color-mix(in srgb,var(--c) 13%,transparent)}.mc-part .btn[disabled]{opacity:1;cursor:not-allowed;color:var(--muted)}"
    ".mc-part .mc-profile.new{align-items:center;justify-content:center;min-height:280px;border:1px dashed var(--mc-dash);background:var(--mc-deep);text-decoration:none;color:var(--muted)}.mc-profile.new b{font:600 1rem var(--disp);color:var(--ink)}.mc-profile.new span{font:400 0.75rem var(--mono);text-align:center}"
    ".mc-profile.new svg{fill:none;stroke:var(--c)}.mc-profile.new circle{stroke-opacity:.5;stroke-dasharray:3 6}.mc-profile.new path{stroke-width:2.5;stroke-linecap:round}"
    # Cascade
    ".mc-cascade{position:relative;display:grid;gap:10px}.mc-part .mc-cascade{padding-left:28px}"
    ".mc-cascade::before{content:\"\";position:absolute;left:8px;top:22px;bottom:22px;width:2px;background:linear-gradient(var(--mc-off),var(--mc-cyan))}"
    ".mc-cascade::after{content:\"\";position:absolute;left:4px;top:18px;width:10px;height:10px;border-radius:50%;background:var(--mc-cyan);box-shadow:0 0 14px 4px color-mix(in srgb,var(--mc-cyan) 60%,transparent);animation:mc-drop 2.6s linear infinite}"
    ".mc-cascade-row{position:relative;display:flex;flex-wrap:wrap;align-items:center;gap:4px 12px;padding:12px 14px;border-radius:12px;background:var(--panel-2);border:1px solid var(--line);font:400 0.8125rem var(--mono)}"
    ".mc-cascade-row::before{content:\"\";position:absolute;z-index:1;left:-25px;top:50%;margin-top:-6px;width:12px;height:12px;border-radius:50%;background:var(--bg);border:2px solid var(--c)}"
    ".mc-cascade-row b{width:110px;letter-spacing:.1em;color:var(--c,inherit)}.mc-cascade-row span{flex:1 1 280px;min-width:0;overflow-wrap:anywhere}.mc-cascade-row em{font-weight:600;font-size:0.75rem;color:var(--faint)}"
    ".mc-cascade-row.win{border-color:color-mix(in srgb,var(--c) 53%,transparent)}.mc-cascade-row.win em{color:var(--c,inherit)}.mc-cascade-row.o-resolved{background:var(--mc-live)}"
    ".mc-cascade-row.dim{background:none;border-style:dashed}.mc-cascade-row.dim b,.mc-cascade-row.dim span{color:var(--faint)}"
    # Stages
    ".mc-flow-strip{display:flex;flex-wrap:wrap;align-items:center;gap:6px;margin:0 0 8px;padding:12px 14px;border-radius:12px;background:var(--mc-live);border:1px solid var(--mc-live-line);font:500 0.75rem var(--mono)}"
    ".mc-flow-strip>b{margin-right:6px;letter-spacing:.12em;color:var(--mc-live-ink)}.mc-flow-strip ol{display:flex;flex-wrap:wrap;gap:6px 0}"
    ".mc-flow-strip li{padding:3px 8px;border-radius:6px;border:1px solid color-mix(in srgb,var(--mc-cyan) 40%,transparent)}.mc-flow-strip li.conditional{border:1px dashed var(--mc-dash)}.mc-flow-strip li.off{display:none}"
    ".mc-flow-strip li:not(:last-child){margin-right:24px;position:relative}.mc-flow-strip li:not(:last-child)::after{content:\"\\2192\";position:absolute;left:calc(100% + 7px);color:var(--faint)}"
    ".mc-flow-strip p{flex-basis:100%;font-weight:400;color:var(--muted)}.mc-flow-strip .mc-flow-problem{color:var(--mc-pink);font-weight:600}.mc-flow-problem:empty{display:none}.mc-flow-strip.invalid{border-color:var(--mc-pink)}"
    ".mc-stages-table{table-layout:fixed}.mc-stages-table th,.mc-stages-table td{padding:10px 6px;border:0;border-bottom:1px solid var(--line);vertical-align:middle;text-align:left;overflow-wrap:anywhere}"
    ".mc-stages-table thead th{font:500 0.75rem var(--mono);letter-spacing:.08em;text-transform:uppercase;color:var(--faint)}"
    ".mc-stages-table thead th:nth-child(1){width:48px}.mc-stages-table thead th:nth-child(2){width:24%}.mc-stages-table thead th:nth-child(3){width:96px}.mc-stages-table thead th:nth-child(6){width:11%}.mc-stages-table thead th:nth-child(7){width:17%}.mc-stages-table thead th:nth-child(8){width:80px}"
    ".mc-stages-table tbody th{letter-spacing:0;text-transform:none;font:400 0.8125rem/1.45 var(--sans);color:var(--muted)}.mc-stages-table tbody th b{display:block;font:600 0.9375rem var(--disp);color:var(--ink)}"
    ".mc-stages-table td{font:500 0.8125rem var(--mono)}.mc-stages-table tr.off th b,.mc-stages-table tr.off td{color:var(--faint)}.mc-stages-table tr.off th b{text-decoration:line-through}"
    ".mc-part .mc-stages-table tr.changed>*{background:var(--mc-warm-2)}.mc-stages-table tr.dragging{opacity:.5}.mc-stages-table tbody tr:last-child>*{border-bottom:0}"
    ".mc-part .mc-drag{display:grid;place-items:center;border:0;background:none;color:var(--faint);cursor:grab;padding:0}.mc-part .mc-move{padding:0}"
    ".mc-model-pill{display:inline-block;max-width:100%;padding:4px 10px;border-radius:8px;background:var(--raised);border:1px solid color-mix(in srgb,var(--c) 40%,transparent);color:var(--c,inherit);font-weight:600}"
    ".mc-part .mc-switch{display:inline-flex;align-items:center;min-width:56px;padding:0;border:0;background:none;cursor:pointer}.mc-switch>span{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%)}"
    ".mc-switch i{position:relative;width:48px;height:26px;border-radius:13px;background:var(--mc-off);transition:background .2s}.mc-switch i::after{content:\"\";position:absolute;top:3px;left:3px;width:20px;height:20px;border-radius:50%;background:var(--panel);transition:transform .25s cubic-bezier(.3,1.4,.5,1)}"
    ".mc-switch[aria-pressed=true] i{background:var(--mc-cyan);box-shadow:0 0 14px color-mix(in srgb,var(--mc-cyan) 40%,transparent)}.mc-switch[aria-pressed=true] i::after{transform:translateX(22px)}.mc-switch[aria-disabled=true]{cursor:not-allowed}.mc-switch[aria-disabled=true] i{outline:1px dashed var(--mc-dash)}"
    ".mc-always{font:400 0.75rem var(--mono);color:var(--faint)}.mc-effort{display:grid;grid-template-columns:repeat(4,1fr);gap:3px;max-width:110px;margin-bottom:4px}.mc-effort i{height:8px;border-radius:2px;background:var(--mc-off)}.mc-effort i.on{background:var(--mc-cyan)}.mc-effort i.on:nth-child(4){background:var(--mc-rose)}"
    ".mc-effort+span{font-size:0.75rem;font-weight:400;color:var(--faint)}.mc-stages-table td .mc-when{margin:2px 4px 2px 0}"
    ".mc-stages-table.sources td[data-src]::after{content:attr(data-src);display:block;margin-top:4px;font:400 0.75rem var(--mono);color:var(--faint)}"
    # Observers
    ".mc-observers{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(280px,100%),1fr));gap:12px}.mc-observer{display:grid;gap:10px;min-width:0;padding:16px;border-radius:14px;background:var(--panel-2);border:1px solid var(--line)}"
    ".mc-observer header span,.mc-onerror{font:400 0.75rem var(--mono);color:var(--faint)}.mc-observer h3{display:flex;align-items:center;gap:8px;font:700 1rem var(--mono);letter-spacing:0;overflow-wrap:anywhere}.mc-observer h3 svg{color:var(--c,inherit)}"
    ".mc-rules{display:flex;flex-wrap:wrap;gap:6px;font:500 0.75rem var(--mono);color:var(--faint)}.mc-rule{padding:2px 7px;border-radius:5px;border:1px solid color-mix(in srgb,var(--c) 53%,transparent);color:var(--c,inherit);font-weight:600}"
    ".mc-part .mc-last{padding-top:10px;border-top:1px solid var(--line);font:500 0.8125rem var(--mono);color:var(--c,inherit)}"
    # Limits, notifications, resolved values, skills
    ".mc-part .mc-spend{position:relative;display:grid;gap:12px;margin-top:16px}.mc-spend li:not(.mc-empty){display:grid;grid-template-columns:56px minmax(0,1fr) 60px;align-items:center;gap:12px;font:500 0.8125rem var(--mono)}"
    ".mc-spend i{height:12px;border-radius:6px}.mc-spend li span{font-weight:700;color:var(--c,inherit)}.mc-spend b{text-align:right;font-weight:500}.mc-spend em{grid-column:2/4;margin-top:-8px;font-size:0.75rem;color:var(--mc-pink)}"
    ".mc-spend:not([data-uncapped]):has(li[data-issue])::after{content:\"\";position:absolute;top:-6px;bottom:0;left:calc(68px + (100% - 140px)*var(--v)/100);border-left:1px dashed var(--mc-amber)}"
    ".mc-part .mc-warnkey{margin-top:10px;text-align:right;font:400 0.75rem var(--mono);color:var(--mc-amber)}"
    ".mc-part .mc-sinks{display:flex;flex-wrap:wrap;gap:8px;margin:14px 0 16px}.mc-sinks li{display:inline-flex;align-items:center;gap:6px;padding:6px 10px;border-radius:8px;background:var(--panel-2);border:1px solid var(--line);font:500 0.8125rem var(--mono);color:var(--faint)}"
    ".mc-sinks i{width:6px;height:6px;border-radius:50%;background:var(--mc-dash)}.mc-sinks .lit{border-color:color-mix(in srgb,var(--mc-mint) 45%,transparent);color:var(--ink)}.mc-sinks .lit i{background:var(--mc-mint)}"
    ".mc-sec-notifications h3{margin-bottom:8px;font:500 0.75rem var(--mono);letter-spacing:.12em;color:var(--faint)}.mc-events{display:flex;flex-wrap:wrap;gap:6px}"
    ".mc-events button{padding:0 14px;border-radius:999px;border:1px solid var(--line-2);background:none;color:var(--muted);font:500 0.8125rem var(--mono);cursor:pointer}.mc-events button.on{border-color:var(--mc-cyan);background:var(--mc-live);color:var(--ink)}"
    ".mc-sec-resolved .mc-head{margin-bottom:10px}.mc-sec-resolved input{width:100%;margin-bottom:12px}.mc-scroll{max-height:380px;overflow:auto}"
    "#resolved-values{table-layout:fixed;font-family:var(--mono)}#resolved-values th,#resolved-values td{padding:7px 8px 7px 0;border-bottom:1px solid var(--line);font:400 0.8125rem var(--mono);letter-spacing:0;text-transform:none;overflow-wrap:anywhere}"
    "#resolved-values th{color:var(--muted);width:46%}#resolved-values td:last-child{width:104px;padding-right:0;text-align:right;font-weight:600;font-size:0.75rem;color:var(--c,inherit)}"
    ".mc-part.mc-sec-skills ul{display:grid;gap:8px;margin-top:14px}.mc-sec-skills li:not(.mc-empty){display:flex;flex-wrap:wrap;justify-content:space-between;align-items:baseline;gap:4px 8px;padding:10px 12px;border-radius:10px;background:var(--panel-2);border:1px solid var(--line);font:600 0.875rem var(--mono)}"
    ".mc-sec-skills li span{font-size:0.75rem;color:var(--c,inherit)}.mc-sec-skills li p{flex-basis:100%;font:400 0.75rem var(--mono);color:var(--faint)}"
    # The editors: every key, folded under the deck until a rail link opens one.
    ".mc-fold{flex:1 1 100%;min-width:0;padding:4px 24px;border-radius:20px;background:var(--panel);border:1px solid var(--line)}.mc-fold>summary{font:600 1rem var(--disp);color:var(--ink);justify-content:space-between}"
    ".mc-fold>summary small{display:inline;font:400 0.75rem var(--mono);color:var(--muted);text-align:right}.mc-fold .group,.mc-fold .summary{margin:12px 0 20px;padding:0;border:0;background:none;box-shadow:none}"
    ".mc-fold [id]{scroll-margin-top:96px}"
    # The save bar
    "#savebar{background:color-mix(in srgb,var(--panel-2) 95%,transparent);border-color:var(--line-2);border-radius:16px;padding:14px 16px;box-shadow:0 24px 60px -16px var(--mc-shade)}"
    "#savebar-text{display:flex;align-items:center;gap:8px;margin-right:auto;font:600 0.875rem var(--mono)}#savebar-text::before{content:\"\";flex:none;width:8px;height:8px;border-radius:50%;background:var(--mc-amber);box-shadow:0 0 10px var(--mc-amber)}"
    "#savebar-live{font-size:0.8125rem;color:var(--mc-amber)}#savebar-live:empty{display:none}#savebar .btn.primary:not([disabled]){animation:mc-breathe 3s ease-in-out infinite}"
    "#savebar #pending{flex:1 1 100%;order:9;margin:0;max-height:40vh;overflow:auto;font:400 0.8125rem/1.8 var(--mono)}#savebar #pending h2{font:500 0.75rem var(--mono);color:var(--muted)}#savebar #pending ul{margin:6px 0 0;padding:0;list-style:none}"
    "#savebar #pending li{padding:4px 12px;border-top:1px solid var(--line);overflow-wrap:anywhere}"
    # Motion, every bit of it off under reduce (below).
    ".mc-spin{transform-box:fill-box;transform-origin:center;animation:mc-spin 18s linear infinite}"
    ".mc-dot.c-cyan,.mc-live i,.mc-project[data-state=running] .mc-state i,.livepill i{animation:mc-pulse 2s ease-in-out infinite}"
    "@keyframes mc-draw{from{stroke-dashoffset:700}to{stroke-dashoffset:0}}@keyframes mc-spin{to{transform:rotate(360deg)}}"
    "@keyframes mc-rise{from{transform:scaleY(0)}}@keyframes mc-grow{from{transform:scaleX(0)}}@keyframes mc-marquee{to{transform:translateX(-50%)}}"
    "@keyframes mc-ping{0%{opacity:.9;transform:scale(1)}100%{opacity:0;transform:scale(1.6)}}@keyframes mc-pulse{50%{opacity:.35}}"
    "@keyframes mc-out{from{background-position:-14px 50%,0 50%}50%,to{background-position:calc(100% + 14px) 50%,0 50%}}"
    "@keyframes mc-in{from,50%{background-position:-14px 50%,0 50%}to{background-position:calc(100% + 14px) 50%,0 50%}}"
    "@keyframes mc-drop{0%{top:18px;opacity:0}15%,85%{opacity:1}100%{top:calc(100% - 28px);opacity:0}}"
    "@keyframes mc-breathe{0%,100%{box-shadow:0 0 0 1px var(--mc-live-line),0 0 24px color-mix(in srgb,var(--mc-cyan) 13%,transparent)}50%{box-shadow:0 0 0 1px var(--mc-cyan),0 0 40px color-mix(in srgb,var(--mc-cyan) 27%,transparent)}}"
    # Narrow screens: one column, nothing sideways; a stage is a block.
    "@media (max-width:960px){.mc-deck aside.mc-rail{max-width:none;flex-basis:100%}.mc-rail nav.side{flex-direction:row;flex-wrap:wrap}.mc-legend ul{display:flex;flex-wrap:wrap}}"
    "@media (max-width:700px){header.top,header:has(>.mc-contents){padding:12px 16px}.mc-main,main.mc-main{padding:24px 16px 48px}.mc-deck{padding:24px 16px}.mc-below{padding:0 16px 48px}"
    "section.mc-panel{padding:18px 16px}.mc-fold{padding:4px 16px}header [data-piece=meta]{margin-left:0;flex:1 1 100%;order:9}header [data-piece=meta] .meta{white-space:normal}.mc-part.mc-kpis{grid-template-columns:1fr 1fr;gap:12px}.mc-kpi{min-height:164px;padding:16px 14px 0}.mc-kpi b{font-size:2rem}"
    ".mc-spark{width:calc(100% + 28px);margin:10px -14px 0}.mc-kpi-top{flex-wrap:wrap}.mc-kpi-top em{text-align:left}"
    ".mc-menu .mc-pop{position:static;width:auto;margin-top:8px}.mc-menu[open]{flex:1 1 100%}.mc-cells{gap:2px}.mc-gates th{width:88px}"
    ".mc-stages-table,.mc-stages-table tbody{display:block}.mc-stages-table thead{display:none}.mc-stages-table tr{display:grid;grid-template-columns:44px minmax(0,1fr) auto;align-items:center;padding:8px 0;border-bottom:1px solid var(--line)}"
    ".mc-stages-table tr>*{border:0}.mc-stages-table th{grid-column:2}.mc-stages-table td[data-col=on]{grid-column:3}.mc-stages-table td:not([data-col=on]):not(.mc-move){grid-column:1/-1;display:grid;grid-template-columns:88px minmax(0,1fr);gap:4px 8px;padding:4px 6px}"
    ".mc-stages-table td:not([data-col=on]):not(.mc-move)::before{content:attr(data-col);grid-row:1/3;font-weight:400;color:var(--faint)}.mc-stages-table td>*{justify-self:start}.mc-effort{width:110px}"
    "#savebar{left:8px;right:8px;bottom:8px;transform:none;max-width:none}}"
    # A dropdown never opens past the screen's edge.
    "@media (max-width:700px){header .picker,header .dd{position:static}header .drop,header .ddp{left:16px;right:16px;width:auto;max-width:none;min-width:0}}"
    # Motion is never required: everything above is off under reduce, and the
    # strip becomes the plain list its first copy already is.
    "@media (prefers-reduced-motion:reduce){.mc-part *,.mc-part *::before,.mc-part *::after,#savebar *,.brand svg *,.livepill i{animation:none!important;"
    "transition:none!important}.mc-marquee{width:auto;min-width:0}.mc-marquee ul{flex-wrap:wrap}.mc-marquee ul[aria-hidden]{display:none}}"
    # The value classes behind the bars and rings (vc): the served pages allow
    # no inline styles, so a percentage travels as a class.
    + "".join(".v-%d{--v:%d}" % (i, i) for i in range(101))
)

# The Fleet view's Turn off dashboard control (#1585) exists only on served
# pages, so its rules stay out of MC_CSS, which talos-map.py inlines into the
# saved copy: the saved page keeps no styling for a button it does not have.
MC_SERVED_CSS = (
    ".mc-run{overflow-wrap:anywhere;font:500 .8125rem/1.65 var(--mono)}.mc-run small{color:var(--faint)}"
    ".mc-run button{cursor:pointer;color:inherit;background:var(--panel-2);padding:5px 9px;border:1px solid var(--line);border-radius:7px}"
    ".mc-run button[data-stop=now]{color:var(--fail)}"
    ".mc-off{flex:1 1 100%;display:flex;justify-content:flex-end}.mc-off summary{list-style:none;margin:0}"
    ".mc-off .mc-pop{top:auto;bottom:calc(100% + 8px)}"
)
