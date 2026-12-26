"""talos_events.py -- the one reader of Talos's events log (#1019).

The events log (`<git common dir>/talos/events.jsonl`) is one JSON object per
line. Every program that scans it -- pipeline-events.sh, pipeline-hooks.sh,
pipeline-eval.sh, talos-map.py, talos-usage.py and the transcript reader in
pipeline-spend-format.py -- reads it through this module, so a malformed line
means the same thing everywhere: it is skipped, never an abort.

A consumer puts this directory on sys.path first (`python3 -I` ignores the
script's own directory, so it is explicit):

    sys.path.insert(0, scripts_dir)
    import talos_events

Stdlib only. Nothing here writes, runs a command or touches the network.
"""

import datetime
import json
import math
import re


def parse_line(line):
    """The JSON object on one line (str or bytes), or None when the line is
    blank, not valid JSON, truncated, or JSON that is not an object."""
    try:
        rec = json.loads(line)
    except (ValueError, TypeError):
        return None
    return rec if isinstance(rec, dict) else None


def read_events(path, *, since=None, issue=None, kinds=None, stats=None):
    """Yield the records of the log at `path`, oldest first (file order).

    A missing or unreadable log yields nothing. A blank line is ignored; any
    other line that is not a JSON object is skipped and counted in
    stats["skipped"] when a `stats` dict is passed (read it once the iteration
    has finished). Lines decode as UTF-8, an undecodable byte replaced.

    Filters, all optional and applied after a line parses:
      since  keep records whose `ts` is a string at or after this ISO prefix
             (`2026-06-01` or a full timestamp);
      issue  keep records whose `issue`, as text, equals str(issue);
      kinds  keep records whose `event` is one of these names.
    """
    if stats is not None:
        stats.setdefault("skipped", 0)
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as f:
            yield from iter_events(f, since=since, issue=issue, kinds=kinds, stats=stats)
    except OSError:
        return


def iter_events(lines, *, since=None, issue=None, kinds=None, stats=None):
    """The same reader for an already open text stream or snapshot."""
    for line in lines:
        if not line.strip():
            continue
        rec = parse_line(line)
        if rec is None:
            if stats is not None:
                stats["skipped"] = stats.get("skipped", 0) + 1
            continue
        if since is not None:
            ts = rec.get("ts")
            if not isinstance(ts, str) or ts < since:
                continue
        if issue is not None and str(rec.get("issue")) != str(issue):
            continue
        if kinds is not None and rec.get("event") not in kinds:
            continue
        yield rec


# Dispatch and write markers, run stops, hand interventions, finding outcomes,
# scorer grades and engineering handoffs are not additional stage runs.
NOT_STAGE_RUNS = ("stage_start", "stage_effect", "run_end", "hand_note", "finding_outcome", "scorer",
                  "engineering_handoff", "stage_interrupted")


def text_key(v):
    """An issue or PR value as the text it is matched by, None when absent."""
    return None if v is None else str(v)


def label(v):
    """A logged field as counted: absent is "none"."""
    return "none" if v is None else str(v)


# The fixed list of causes a blocking finding may carry (#1555), as
# `retro --propose` (#1556) checks a proposal's cause against it.
FINDING_CAUSES = ("spec-gap", "missed-case", "two-sources-of-truth", "test-gap", "environment", "false-alarm")


# The counting the scoreboard and `retro` (#1403) share, so they cannot disagree.

def developer_runs(records):
    """{pr: developer events that name it}, the basis of a PR's fix rounds."""
    runs = {}
    for rec in records:
        pr = text_key(rec.get("pr"))
        if pr is not None and rec.get("event") == "developer":
            runs[pr] = runs.get(pr, 0) + 1
    return runs


def fix_rounds(runs, pr):
    """The developer runs on `pr` after its first one."""
    return max(runs.get(pr, 0) - 1, 0)


# A judgment's marker rows: nothing to report, or findings that could not be read.
NOT_FINDINGS = ("reviewed", "unreadable")


def finding_views(records):
    """The finding_outcome records as readers count them. A record naming a
    `finding` is itself an outcome. A head-bound one (#1722) is one state of a
    `task`: the latest per stage counts, and a marker row is no finding."""
    latest = {}
    for rec in records:
        if rec.get("event") != "finding_outcome":
            continue
        if "task" not in rec:
            yield rec
        elif rec.get("outcome") not in NOT_FINDINGS:
            latest[tuple(text_key(rec.get(k)) for k in ("repo", "issue", "pr", "stage", "task"))] = rec
    yield from latest.values()


def finding_state(rec):
    """The reviewer's verified outcome wins; until then the developer's word."""
    outcome, reply = rec.get("outcome"), rec.get("reply")
    if outcome not in ("fixed", "rejected") and reply in ("wrong", "intentional", "not-worth-it"):
        return reply
    return outcome


def merged_runs(records, keep):
    """Yield (record, issue, pr) for each merged run `keep(record)` accepts, an
    (issue, pr) once."""
    seen = set()
    for rec in records:
        if (rec.get("event") != "merged" or rec.get("role") != "orchestrator"
                or rec.get("pr") is None or not keep(rec)):
            continue
        run = (text_key(rec.get("issue")), text_key(rec.get("pr")))
        if run not in seen:
            seen.add(run)
            yield (rec,) + run


def _earliest_days(entries, pr_of, known):
    """{pr: earliest day} over the provider entries whose pr_of(entry) is in
    `known`; an entry with no readable `date` is skipped."""
    first = {}
    for e in entries:
        pr = pr_of(e)
        try:
            day = datetime.date.fromisoformat(str(e.get("date"))[:10])
        except ValueError:
            continue
        if pr is not None and pr in known and (pr not in first or day < first[pr]):
            first[pr] = day
    return first


def reverts(commits):
    """Yield (commit, pr) for each `Revert "<title>"` commit in the list (newest
    first). The PR is that of the listed `<title> (#<pr>)` subject nearest after
    the revert, else nearest before it; with none listed, the last #<n> inside
    the quotes, or None. What follows the closing quote (a squash-merged
    revert's own `(#<pr>)`) is never read."""
    subjects = [(c, c["subject"]) for c in commits
                if isinstance(c, dict) and isinstance(c.get("subject"), str)]
    titled = {}  # title -> [(position, pr)], in list order
    for i, (_, subject) in enumerate(subjects):
        m = re.fullmatch(r"(.*) \(#(\d+)\)", subject)
        if m:
            titled.setdefault(m.group(1), []).append((i, m.group(2)))
    for i, (commit, subject) in enumerate(subjects):
        if not subject.startswith('Revert "'):
            continue
        quoted = subject[len('Revert "'):]
        end = quoted.rfind('"')
        if end >= 0:
            quoted = quoted[:end]
        found = titled.get(quoted)
        if found:
            pr = next((n for j, n in found if j > i), found[-1][1])
        else:
            nums = re.findall(r"#(\d+)", quoted)
            pr = nums[-1] if nums else None
        yield commit, pr


def reverted(commits, known):
    """{pr: day first reverted} for the PRs in `known`, from the default
    branch's commits ({"subject", "date"})."""
    return _earliest_days([dict(c, pr=pr) for c, pr in reverts(commits)],
                          lambda e: e["pr"], known)


def fixed_forward(regresses, known):
    """{pr: day first fixed forward} for the PRs in `known`, from the
    **Regresses:** entries ({"regresses", "date"})."""
    return _earliest_days(regresses, lambda e: text_key(e.get("regresses")), known)


def report_figures(report):
    """The `retro --json` report as {figure name: {"value", "issues"}}: the names
    a retro proposal cites. A figure with no value is left out."""
    figures = {}

    def put(name, value, issues):
        if isinstance(value, (int, float)) and not isinstance(value, bool):
            figures[name] = {"value": value,
                             "issues": [i for i in issues or () if num(i) is not None]}

    for key in ("merged", "fix_rounds_per_merged_pr"):
        fig = report.get(key) or {}
        put(key, fig.get("value"), fig.get("issues"))
    for gate, figs in sorted((report.get("gates") or {}).items()):
        for key, fig in sorted(figs.items()):
            put("gates.%s.%s" % (gate, key), fig.get("value"), fig.get("issues"))
    for row in report.get("stop_reasons") or ():
        put("stop_reasons." + row["reason"], row["count"], row["issues"])
    for row in report.get("stages") or ():
        for key in ("tokens", "duration_s"):
            put("stages.%s.%s.%s" % (row["stage"], row["model"] or "unrecorded", key),
                row[key].get("value"), row[key].get("issues"))
    for row in report.get("finding_causes") or ():
        put("finding_causes." + row["cause"], row["count"], row["issues"])
    return figures


class DoneFold:
    """The code driver records a stage twice (#532): the runner's stage_complete
    (the usage) and then `done`'s own <role> event (the verdict, no usage). Feed
    every stage run in file order: true for that second, usage-less record, which
    is the same run. A stage_complete stays open per (issue, role) until the
    role's next event; its PR is null on the developer's first run, whose
    `done --pr` names the PR it opened."""

    def __init__(self):
        self.pending = {}

    def folds(self, rec):
        key = (rec.get("issue"), rec.get("role"))
        if rec.get("event") == "stage_complete":
            self.pending[key] = rec.get("pr")
            return False
        if key not in self.pending:
            return False
        open_pr = self.pending.pop(key)
        return (rec.get("event") == rec.get("role") and open_pr in (None, rec.get("pr"))
                and all(number(rec.get(k)) is None for k in ("tokens", "tool_uses", "duration_s")))


def num(v):
    """v when it is an int that is not a bool, else None."""
    return v if isinstance(v, int) and not isinstance(v, bool) else None


def digits(v):
    """The int a string of ASCII digits spells, else None."""
    return int(v) if v and isinstance(v, str) and v.isascii() and v.isdigit() else None


def number(v):
    """v when it is a finite non-negative number, else None (unrecorded): a
    string, bool, negative, Infinity or NaN is not a recorded figure. The value
    stays as recorded, an int an int and a float a float."""
    if isinstance(v, bool) or not isinstance(v, (int, float)) or v < 0:
        return None
    if isinstance(v, float) and not math.isfinite(v):
        return None
    return v


def as_count(v):
    """A recorded non-negative finite number as an int, or None."""
    v = number(v)
    return None if v is None else int(v)


def tokens_of(rec):
    """The record's `tokens` as a recorded number, or None."""
    return number(rec.get("tokens"))
