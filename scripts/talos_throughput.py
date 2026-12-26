"""Completed engineering per wall-clock hour (#1727).

An issue is counted at its first `engineering_handoff`: the driver writes one
when a PR's current head needs nothing more than CI, CI-dependent QA or the
merge. Nothing else (a PR, a ready flag, a stage exit) is proof.

    python3 -I talos_throughput.py handoffs STATE --log LOG --repo R
        [--leased 1,2] [--qa-after-ci] [--list | --only PR,PR]
    python3 -I talos_throughput.py report --since TS --until TS [--as-of TS]
        --log LOG [--log LOG2 ...]
    python3 -I talos_throughput.py compare --log PILOT --since TS --until TS [--as-of TS]
        [--baseline-log OLD ...] --baseline-since TS --baseline-until TS [--baseline-as-of TS]
        [--review REVIEWS ...]

`compare` sets a pilot window beside a historical one (the same logs unless
`--baseline-log` is given) and judges the targets on work that started in each
window. Its quality floor is met only by `--review`, a JSONL file apart from the
events logs, of the `trial_quality` records an independent reviewer supplies:
`repo`, `issue`, `pr`, `verdict` (PASS or FAIL) and `by`, with a `ts` no later
than `--as-of`. Such a record in an events log can only fail the floor. A null is
unknown, never a saving, and any of a side's `blockers` rules a saving out. The
decision is advice: it approves nothing.

`handoffs` prints the new records for a collect state (pipeline-hooks.sh appends
them), with `--list` only each candidate's `<pr> <issue> <head>`, so the driver
can prove it and name the proven ones with `--only`; `report` prints one JSON
object and writes nothing. Beside the events log's own records, `report` reads two kinds an operator may supply: `ci_timing`
(queued_at, started_at, completed_at) and `trial_backlog` (eligible_since), both
with `repo` and `issue`.
"""
import argparse
import collections
import datetime
import json
import statistics
import sys
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import talos_events  # noqa: E402
from talos_outcomes import DISPATCH, RUN, VERDICTS, count, matches, record, total_usage  # noqa: E402

EVIDENCE = ("ready", "ci", "human-merge", "merge")
# By verdict event: the verdicts that say the work failed, and those that pass it
# again. The full docs stage takes no verdict.
FAILING = {"qa": ("FAIL", "RESTAMP_FAIL"), "reviewer": ("CHANGES", "RESTAMP_FAIL"),
           "security": ("FINDINGS", "RESTAMP_FAIL"), "adversarial": ("FINDINGS", "RESTAMP_FAIL"),
           "docs": ("RESTAMP_FAIL",)}
PASSING = {"qa": ("PASS", "RESTAMP_PASS"), "reviewer": ("APPROVED", "RESTAMP_PASS"),
           "security": ("CLEAR", "RESTAMP_PASS"), "adversarial": ("CLEAR", "RESTAMP_PASS"),
           "docs": (None, "RESTAMP_PASS")}
REJECTED = ("ALREADY_FIXED", "DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT")  # validator: no work to do
THROTTLE = frozenset(("provider-quota", "rate-limited", "provider-failed"))
# An interrupted launch reports no usage: `spent` calls its dispatch unknown.
LAUNCH = ("stage_start", "stage_attempt", "stage_complete", "stage_interrupted")
MARKERS = ("stage_start", "stage_interrupted")  # written by the orchestrator, the role in `stage`
# compare: the reduction per completed issue each target asks for, in percent.
TARGETS = {"tokens": 30, "dispatches": 25, "duration_s": 25}
MIN_SAMPLE = 10  # new issues a side needs before the targets decide anything
QA_NOISE = ("environment", "qa-flaky")  # a QA FAIL the run stopped on: the code was not judged
INFRA = THROTTLE | {"verify-timeout", "config-mutated", *QA_NOISE}  # slow CI is no failure


def stamp(value):
    try:
        t = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except (AttributeError, ValueError):
        return None
    return (t if t.tzinfo else t.replace(tzinfo=datetime.timezone.utc)).timestamp()


def defect(rec):
    """A record that says handed-off work needed more work."""
    event = rec.get("event")
    if event == "stage_start":
        return rec.get("stage") == "developer"
    if event == "queue_eject":
        return True
    return rec.get("verdict") in FAILING.get(event, ()) and rec.get("reason") != "ci-pending"


# ── handoffs: the evidence a routed state gives ──────────────────────────────

def standing(log, repo):
    """(last, failed) per issue: the (pr, head) of its handoff still standing,
    and the (head, causes) a failure stands against. A failed head is evidence
    again only when every gate that failed it passes it; a developer round with
    no such cause (a conflict, red CI, a new spec) needs a new head."""
    last, failed = {}, {}
    for rec in talos_events.read_events(log):
        if rec.get("repo") not in (None, "", repo):
            continue
        issue, event = str(rec.get("issue")), rec.get("event")
        if event == "engineering_handoff":
            last[issue] = (rec.get("pr"), rec.get("sha"))
            failed.pop(issue, None)
        elif defect(rec):
            head, causes = failed.get(issue, (None, set()))
            new = rec.get("sha") or rec.get("input_sha") or head or last.get(issue, (None, None))[1]
            causes = causes if new == head else set()
            if event != "stage_start":
                causes.add(event)
            elif not causes:
                causes.add("developer")
            failed[issue] = (new, causes)
            last.pop(issue, None)
        elif issue in failed and rec.get("verdict") in PASSING.get(event, ()):
            failed[issue][1].discard(event)
            if not failed[issue][1]:
                del failed[issue]
    return last, failed


def handoffs(state, log, repo, leased=(), qa_after_ci=False):
    """A candidate record per PR the router nominates: a stage with no work left
    in it, not owner-held or failed, of an issue no run has leased (work in
    flight), with no role still `open` except QA that waits on CI. One record per
    head. The router reads no proof; the driver proves each candidate before it
    appends one (talos.sh `_talos_handoff_proven`)."""
    last, failed = standing(log, repo)
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    for pr in state.get("prs") or []:
        issue, number, sha = pr.get("issue"), pr.get("n"), pr.get("head")
        still = pr.get("open") or (["qa"] if pr.get("stage") == "qa" else [])
        if (pr.get("stage") not in EVIDENCE + ("qa",) or pr.get("owner") or str(issue) in leased
                or last.get(str(issue)) == (number, sha) or failed.get(str(issue), (None,))[0] == sha):
            continue
        if still and (not qa_after_ci or still != ["qa"]):
            continue
        yield {"event": "engineering_handoff", "role": "orchestrator", "repo": repo, "issue": issue,
               "pr": number, "sha": sha, "stage": pr["stage"], "ts": now}


# ── report ───────────────────────────────────────────────────────────────────

def load(paths, as_of):
    """(issues, loose): the records of each (repo, issue) in time order, and each
    repo's about no issue, under (repo, None). A record with no repo takes its
    log's. A log given twice (lane worktrees share one) is read once."""
    rows = []
    for path in dict.fromkeys(str(Path(p).resolve()) for p in paths):
        if not Path(path).is_file():
            sys.exit("talos-throughput: no such log: %s" % path)
        records = list(talos_events.read_events(path))
        own = next((r["repo"] for r in records if r.get("repo")), "")
        for rec in records:
            at = stamp(rec.get("ts"))
            if at is not None and at <= as_of:
                rows.append((at, rec.get("repo") or own, rec))
    rows.sort(key=lambda row: row[0])
    issues, loose = collections.defaultdict(list), collections.defaultdict(list)
    for at, repo, rec in rows:
        if rec.get("issue"):
            issues[repo, str(rec["issue"])].append((at, rec))
        else:
            loose[repo, None].append((at, rec))
    return issues, loose


def noise(records, i):
    """Whether record `i` is a QA FAIL the run stopped on as flaky or environment:
    the issue's next record, past the card's `blocked`, is that `run_end`."""
    if records[i][1].get("event") != "qa":
        return False
    after = next((r for _, r in records[i + 1:] if r.get("event") != "blocked"), {})
    return after.get("event") == "run_end" and after.get("reason") in QA_NOISE


def follow(records):
    """One issue's history, folded. `handoff` is its first handoff, `standing`
    the one that began the valid period it is in (None while invalidated). A
    failure counts once: when it takes the standing handoff away, not again for
    the re-run that repairs it. A `noise` QA FAIL is no product failure: it only
    holds the handoff until QA passes (or a new handoff is recorded)."""
    row = dict(start=None, handoff=None, standing=None, failed=False, merged=None, qa_pass=None,
               developer_starts=0, product=0, ci=None, backlog=None, rejected=False, worked=[])
    held = None
    for i, (at, rec) in enumerate(records):
        event = rec.get("event")
        if event == "stage_start":
            row["start"] = row["start"] or at
            row["worked"].append(at)
            row["developer_starts"] += rec.get("stage") == "developer"
        elif event == "engineering_handoff":
            row["handoff"] = row["handoff"] or at
            row["standing"] = row["standing"] or at
        elif event == "validator":
            row["rejected"] = rec.get("verdict") in REJECTED
        elif event == "merged" and rec.get("role") == "orchestrator":
            row["merged"] = row["merged"] or at
        elif event == "ci_timing":
            row["ci"] = tuple(stamp(rec.get(k)) for k in ("queued_at", "started_at", "completed_at"))
        elif event == "trial_backlog":
            row["backlog"] = stamp(rec.get("eligible_since"))
        elif event == "qa" and rec.get("verdict") in PASSING["qa"] and row["handoff"]:
            row["standing"], held = row["standing"] or held, None
            row["qa_pass"] = at if rec.get("verdict") == "PASS" else row["qa_pass"]
        if not row["handoff"] or not defect(rec):
            continue
        if noise(records, i):
            held = row["standing"] or held
        else:
            row["product"] += (row["standing"] or held) is not None
            row["failed"], held = True, None
        row["standing"], row["qa_pass"] = None, None
    return row


def identity(rec):
    """The (run, dispatch) a record names, or None when it has no valid join key."""
    run, did = rec.get("run_id"), rec.get("dispatch_id")
    return (run, did) if matches(RUN, run) and matches(DISPATCH, did) and len(did) <= 80 else None


def spent(records):
    """One issue's tokens over every launch, failed retries included, or None
    when any launch's cost is unknown. Records that name their run and dispatch
    are joined as `effectiveness` joins them (talos_outcomes): a missing
    attempt_index, an unmeasured launch, a conflict or a dispatch with no
    recorded completion makes the total unknown. Older records without that
    identity are charged as they stand; they never fill a dispatch's gap, and can
    only be checked by count. A verdict alone is no launch."""
    rows, tokens, starts, completions = {}, 0, 0, 0
    for position, (_, rec) in enumerate(records, 1):
        event = rec.get("event")
        if event not in LAUNCH and event != "stage_effect" and event not in VERDICTS:
            continue
        key = identity(rec)
        if key:
            row = rows.setdefault(key, {"order": {}, "usage": {}, "wait": None})
            if not record(row, rec, event, position):
                return None
        elif "attempt_index" in rec:
            # An indexed launch with no valid join key is not legacy evidence.
            return None
        elif event == "stage_start":
            starts += 1
        elif event in ("stage_complete", "stage_attempt"):
            completions += event == "stage_complete"
            usage = count(rec.get("tokens"))
            if usage is None:
                return None
            tokens += usage
    if completions < starts:
        return None
    for row in rows.values():
        if "execution" in row["order"]:
            usage = total_usage(row)["tokens"]
            if usage is None:
                return None
            tokens += usage
            completions += 1
        elif "start" in row["order"] or "attempts" in row or row["usage"]:
            return None
    return tokens if completions else None


def dispatches(histories):
    """(key, records) of each dispatch, retries included, over (repo, issue) histories.
    A key starts with the repo, and is (repo, run, dispatch) for a full identity.
    An identity is joined across its repo's issues, so one reused by two issues
    is a conflict in `spent`, not two charges. A record without one belongs to
    the last unfinished start of its issue and role, and the same completion
    logged twice is one. A verdict that names usage but no launch is kept, for
    `spent` to call unknown."""
    groups = {}
    for (repo, issue), records in histories:
        current = {}  # role: its latest group with no identity, and whether it completed
        ended_by = set()  # the completions with no identity already charged
        for at, rec in records:
            event = rec.get("event")
            verdict = event in VERDICTS
            if not verdict and event not in LAUNCH and event != "stage_effect":
                continue
            key = identity(rec)
            if key:
                groups.setdefault((repo,) + key, []).append((at, rec))
            elif verdict or event in LAUNCH:
                if event == "stage_complete":
                    same = json.dumps(rec, sort_keys=True)
                    if same in ended_by:
                        continue
                    ended_by.add(same)
                role = str(rec.get("stage" if event in MARKERS else "role"))
                group, ended = current.pop(role, (None, False))
                if group is None or event == "stage_start" or (ended and not verdict):
                    group = groups[repo, issue, role, len(groups)] = []
                group.append((at, rec))
                if not verdict:
                    current[role] = group, event == "stage_complete"
    return ((key, group) for key, group in groups.items()
            if any(rec["event"] in LAUNCH or count(rec.get("tokens")) is not None for _, rec in group))


def conflicting(key, group):
    """Whether the records of one full identity cannot be one dispatch: the
    identity is reused or repeated, or names no valid role or issue."""
    row = {"order": {}, "usage": {}, "wait": None}
    return len(key) == 3 and not all(record(row, rec, rec["event"], n) for n, (_, rec) in enumerate(group, 1)
                                     if rec["event"] != "stage_interrupted")


def entry(key, group):
    """One dispatch, folded. `tokens` is its whole cost or None; `recorded` is
    what its launches did report, a lower bound (one figure per launch index, so
    a conflicting repeat is not added), or None when they reported nothing."""
    row = dict(repo=key[0], id="/".join(key[1:]) if len(key) == 3 else None, issues=set(), pr=None,
               at=min(at for at, _ in group), last=max(at for at, _ in group),
               ambiguous=conflicting(key, group), start=None, launches=[], completed=False,
               interrupted=False, verdict=None, tokens=spent(group), unit=None, origin="no_issue")
    first, approved, clean, best, ends = group[0][1], False, False, {}, []
    row["role"] = str(first.get("stage" if first["event"] in MARKERS + ("stage_effect",) else "role"))
    for _, rec in group:
        event = rec["event"]
        if rec.get("issue"):
            row["issues"].add(str(rec["issue"]))
        row["pr"] = row["pr"] or count(rec.get("pr")) or None
        if event == "stage_start":
            row["start"] = row["start"] or rec
        elif event in LAUNCH:
            failed = event == "stage_attempt" or rec.get("verdict") == "FAIL"
            index, tokens = count(rec.get("attempt_index")), count(rec.get("tokens"))
            launch = {"attempt_index": index, "tokens": tokens,
                      "outcome": "interrupted" if event == "stage_interrupted" else "failed" if failed else "completed",
                      "duration_s": talos_events.number(rec.get("duration_s"))}
            row["launches"].append(launch)
            if tokens is not None:
                best[index] = max(best.get(index, 0), tokens)
            if event != "stage_attempt":
                ends.append(launch["duration_s"])
            row["completed"] |= event == "stage_complete"
            row["interrupted"] |= event == "stage_interrupted"
            clean |= event == "stage_complete" and not failed
        elif event in VERDICTS:
            row["verdict"] = rec.get("verdict")
            approved |= rec.get("source") != "hand" and rec.get("verdict") in PASSING.get(event, ())
    row["recorded"] = row["tokens"] if row["tokens"] is not None else sum(best.values()) if best else None
    row["duration_s"] = ends[0] if len(ends) == 1 else None  # already spans the dispatch's retries
    row["passed"] = clean and approved
    known = {launch["attempt_index"] for launch in row["launches"]} - {None}
    row["missing_launches"] = max(known) - len(known) if known else 0
    row["retries"] = max(0, max(known | {len(row["launches"])}) - 1)
    return row


def ledger(issues, loose):
    """(every dispatch in time order, the usage records that fit none).

    A transcript's `usage` record counts once per agent. It names no dispatch, so
    it is matched only when an issue and role have as many of them as dispatches
    and no figure or time disagrees: it then fills a missing figure (never that of
    a conflicting identity or another PR) or repeats a known one. Without any it
    is the stage_complete's own tokens that count. Usage of a role with no
    dispatch is a launch of its own, unless only one of the two names an issue:
    they may be the same launch. Any other usage may or may not
    be charged already, so it makes the totals it belongs to unknown."""
    histories = list(issues.items()) + list(loose.items())
    found = [entry(key, group) for key, group in dispatches(histories)]
    agents, roles, stray = {}, collections.defaultdict(list), []
    by_role = collections.defaultdict(list)
    for d in found:
        for issue in d["issues"] or (None,):
            by_role[d["repo"], issue, d["role"]].append(d)
    for (repo, issue), records in histories:
        for at, rec in records:
            if rec.get("event") != "usage":
                continue
            agent = rec.get("agent_id")
            key = repo, agent if agent and isinstance(agent, str) else json.dumps(rec, sort_keys=True)
            tokens = count(rec.get("tokens"))
            if key not in agents:
                agents[key] = dict(repo=repo, issue=issue, role=str(rec.get("role")), at=at, tokens=tokens, rec=rec)
            elif agents[key]["tokens"] != tokens:
                agents[key]["tokens"] = None  # one agent, two figures
    for use in agents.values():
        roles[use["repo"], use["issue"], use["role"]].append(use)
    own, held = [], {(d["repo"], d["role"], bool(d["issues"])) for d in found}
    for (repo, issue, role), uses in roles.items():
        mine = by_role[repo, issue, role]
        mine.sort(key=lambda d: d["at"])
        uses.sort(key=lambda u: u["at"])
        if not mine and (repo, role, issue is None) in held:
            stray += uses
        elif not mine:
            for use in uses:
                duration = talos_events.number(use["rec"].get("duration_s"))
                own.append(dict(
                    repo=repo, id=None, issues={issue} if issue else set(), pr=count(use["rec"].get("pr")) or None,
                    at=use["at"], last=use["at"], ambiguous=False, start=None, completed=False, interrupted=False, verdict=None, unit=None,
                    origin="no_issue", role=role, tokens=use["tokens"], recorded=use["tokens"], duration_s=duration,
                    passed=False, missing_launches=0, retries=0,
                    launches=[{"attempt_index": None, "tokens": use["tokens"], "outcome": "unrecorded",
                               "duration_s": duration}]))
        elif len(mine) == len(uses) and all((None in (d["tokens"], u["tokens"]) or d["tokens"] == u["tokens"])
                                            and (not d["start"] or d["at"] <= u["at"])
                                            for d, u in zip(mine, uses)):
            for d, use in zip(mine, uses):
                # Only a sole first launch: usage cannot say which retry it was.
                if (d["tokens"] is None and use["tokens"] is not None and d["recorded"] in (None, use["tokens"])
                        and len(mine) == 1 and not d["ambiguous"] and not d["interrupted"] and not d["retries"]
                        and (None in (d["pr"], use["rec"].get("pr")) or d["pr"] == use["rec"]["pr"])
                        and len(d["launches"]) < 2 and not d["missing_launches"]):
                    d["tokens"] = d["recorded"] = use["tokens"]
                    for launch in d["launches"]:
                        launch["tokens"] = use["tokens"]
                    if d["duration_s"] is None:
                        d["duration_s"] = talos_events.number(use["rec"].get("duration_s"))
        else:
            stray += uses
    return sorted(found + own, key=lambda d: d["at"]), stray


def total_of(values):
    """The sum, or None when there is nothing to add or a part is unknown."""
    values = list(values)
    return sum(values) if values and None not in values else None


def median(values):
    values = [v for v in values if v is not None]
    return int(statistics.median(values)) if values else None


def span(start, end):
    return None if start is None or end is None else max(0, end - start)


def latest(*times):
    return max(t for t in times if t is not None)


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def report(paths, since, until, as_of):
    issues, loose = load(paths, as_of)
    rows = {"%s#%s" % key: follow(records) for key, records in issues.items()}
    hours = (until - since) / 3600
    before = lambda t: t is not None and t < until
    within = lambda t: before(t) and t >= since
    cohort = {k: r for k, r in rows.items() if within(r["handoff"])}
    done = {k: r for k, r in cohort.items() if r["standing"] is not None}
    delivered = sum(r["merged"] is not None for r in cohort.values())
    queued, running, after, qa, merge = [], [], [], [], []
    for row in cohort.values():
        if not row["ci"] or None in row["ci"]:
            continue  # without CI's end, its time cannot be told from the merge wait
        enqueued, started, completed = row["ci"]
        queued.append(span(enqueued, started))
        running.append(span(started, completed))
        if row["standing"] is None:
            continue  # invalidated: it is still engineering work, not a wait
        after.append(span(latest(row["standing"], enqueued), completed))
        green = latest(row["standing"], completed)
        qa.append(span(green, row["qa_pass"]))
        merge.append(span(latest(green, row["qa_pass"]), row["merged"]))
    # Unfinished at the window's end, a handoff that failed and was not repaired
    # included; what happens after it changes neither list.
    at_end = {"%s#%s" % key: follow([row for row in records if row[0] < until]) for key, records in issues.items()}
    unfinished = {k: r for k, r in at_end.items()
                  if not (r["standing"] is not None or r["merged"] is not None or r["rejected"])}
    waits = [r for k, r in rows.items() if k in unfinished and before(r["backlog"])]
    seen = any(r["backlog"] is not None for r in rows.values())
    # Only a run that ends records its stop; a slept-out wait leaves nothing, so
    # no record is unknown (null), not zero. An untargeted run names no issue.
    histories = list(issues.items()) + list(loose.items())
    stops = [rec for _, records in histories for at, rec in records
             if within(at) and rec.get("event") == "run_end"]
    throttled = sum(rec.get("reason") in THROTTLE for rec in stops) or None
    infra = sum(rec.get("reason") in INFRA for rec in stops) or None
    pressure = sum("hint=resource:" in str(rec.get("line")) for rec in stops) or None
    slots = sum(rec.get("reason") == "provider-slot" for rec in stops) or None
    found, stray = ledger(issues, loose)
    unsure = {(use["repo"], use["issue"]) for use in stray}
    by_issue = collections.defaultdict(list)
    for d in found:
        for issue in d["issues"]:
            by_issue[d["repo"], issue].append(d["tokens"])
    costs = [None if key in unsure else total_of(by_issue[key])
             for key in issues if "%s#%s" % key in done]
    # Every dispatch that began in the window, whatever became of its issue. The
    # time up to as_of only completes those; one that began later is not charged.
    attempts = [d["tokens"] for d in found if within(d["at"])]
    total = None if any(within(use["at"]) for use in stray) else total_of(attempts)
    return {
        "window": {"since": iso(since), "until": iso(until), "as_of": iso(as_of), "hours": hours},
        "engineering": {
            "completed": len(done), "per_hour": len(done) / hours, "issues": sorted(done),
            "first_handoffs": len(cohort), "invalidated": len(cohort) - len(done),
            "first_pass_yield": sum(not r["failed"] for r in cohort.values()) / len(cohort) if cohort else None,
        },
        "delivered": {"count": delivered, "per_hour": delivered / hours},
        "pending": sorted(k for k, r in unfinished.items() if any(within(t) for t in r["worked"])),
        "unknown": sorted(k for k, r in rows.items() if within(r["merged"]) and not r["handoff"]),
        "cycle_time_s_p50": median(span(r["start"], r["handoff"]) for r in cohort.values()),
        "ci": {"queue_s_p50": median(queued), "execution_s_p50": median(running),
               "wait_after_handoff_s_p50": median(after)},
        "waits": {"post_ci_qa_s_p50": median(qa), "merge_s_p50": median(merge)},
        "failures": {"product_failures": sum(r["product"] for r in cohort.values()),
                     "infrastructure_failures": infra},
        "rework": {"developer_reruns": sum(max(0, r["developer_starts"] - 1) for r in cohort.values())},
        "backlog": {"eligible": len(waits),
                    "oldest_age_s": int(max((until - r["backlog"] for r in waits), default=0))} if seen else None,
        "provider_throttling": throttled,
        "resource_pressure": pressure,
        "provider_slot_waits": slots,
        "tokens_per_completed_issue": sum(costs) / len(costs) if costs and None not in costs else None,
        "all_attempts": {"dispatches": len(attempts), "unmeasured": attempts.count(None), "tokens": total,
                         "tokens_per_completed_issue": total / len(done) if done and total is not None else None},
    }


# ── compare: a pilot window beside a historical one ──────────────────────────

def reviewed(paths, logs):
    """The (time, failed, (repo, issue, pr), verdict) of each supplied review, in
    time order, a FAIL last. A file that is an events log, or holds anything but
    whole reviews by someone who is no pipeline role, is refused."""
    out = []
    for path in map(Path, paths):
        try:
            if any(path.samefile(log) for log in logs if Path(log).is_file()):
                sys.exit("talos-throughput: --review needs a file apart from the events logs: %s" % path)
            lines = path.read_text(encoding="utf-8").split("\n")
        except (OSError, ValueError):
            sys.exit("talos-throughput: cannot read the review: %s" % path)
        for line in filter(str.strip, lines):
            rec = talos_events.parse_line(line) or {}
            at, repo, by, verdict = stamp(rec.get("ts")), rec.get("repo"), rec.get("by"), rec.get("verdict")
            if (rec.get("event") != "trial_quality" or at is None or not isinstance(repo, str) or not repo
                    or not count(rec.get("issue")) or not count(rec.get("pr")) or verdict not in ("PASS", "FAIL")
                    or not isinstance(by, str) or by.strip().lower() in ("", "orchestrator", *VERDICTS)):
                sys.exit("talos-throughput: not an independent trial_quality review: %s" % path)
            out.append((at, verdict == "FAIL", (repo, str(rec["issue"]), rec["pr"]), verdict))
    return sorted(out)


def units(issues, found, since, until, reviews):
    """Each (issue, PR) as one piece of work, so an old PR of an issue and a new
    one are apart. A dispatch that names no PR belongs to the next PR its issue
    worked on, else to its only PR not merged by then, else to none.

    `origin` is `carryover` when the work or its PR is seen before the window or
    its first launch already names the PR, `new` when its first launch began in
    the window with no PR, and `unknown` when no recorded start says."""
    mine, out = collections.defaultdict(list), []
    for d in found:
        for issue in d["issues"]:
            mine[d["repo"], issue].append(d)
    for key, records in issues.items():
        seen, merged, grouped = {}, {}, collections.defaultdict(list)
        for at, rec in records:
            pr = count(rec.get("pr")) or None
            if pr:
                seen.setdefault(pr, at)
            if rec.get("event") == "merged" and rec.get("role") == "orchestrator":
                merged.setdefault(pr, at)
        if None in merged and len(seen) == 1:
            merged.setdefault(next(iter(seen)), merged.pop(None))
        following = None
        for d in reversed(mine[key]):
            following = d["pr"] or following
            pr = following
            if pr is None:
                unmerged = [p for p in seen if merged.get(p, d["at"]) >= d["at"]]
                pr = unmerged[0] if len(unmerged) == 1 else None
            grouped[pr].append(d)
        for pr in dict.fromkeys(list(reversed(grouped)) + list(merged)):
            work = grouped.get(pr, [])
            work.reverse()
            if any(d["at"] < since for d in work) or seen.get(pr, since) < since:
                origin = "carryover"
            elif not work or not work[0]["start"] or work[0]["at"] >= until:
                origin = "unknown"
            else:
                origin = "carryover" if work[0]["start"].get("pr") else "new"
            passes = any(rec.get("event") == "qa" and rec.get("verdict") in PASSING["qa"]
                         and rec.get("pr") in (None, pr) for _, rec in records)
            local = any(d["role"] == "qa" and d["passed"] for d in work)
            # The log's own word is no proof of quality: it can only fail the work.
            failed = any(rec.get("event") == "trial_quality" and pr and rec.get("pr") == pr
                         and rec.get("verdict") == "FAIL" for _, rec in records)
            review = reviews.get(key + (pr,))
            quality = review[1] if review and pr in merged and review[0] >= merged[pr] else None
            name = "%s#%s" % key + (" pr=%s" % pr if pr else "")
            for d in work:
                d["unit"], d["origin"] = name, origin
            out.append(dict(name=name, key=key, pr=pr, work=work, origin=origin, merged=merged.get(pr),
                            rejected=pr is None and follow(records)["rejected"],
                            qa="local" if local else "remote_or_unproven" if passes else "missing",
                            quality="FAIL" if failed else quality))
    return out


def charge(work):
    """What a set of dispatches cost; `tokens_recorded` is only a lower bound."""
    return {"dispatches": len(work), "unmeasured": sum(d["tokens"] is None for d in work),
            "tokens": total_of(d["tokens"] for d in work),
            "tokens_recorded": total_of(d["recorded"] for d in work if d["recorded"] is not None)}


def hotspots(work):
    """Per role, the dispatches after the first on the same piece of work."""
    roles, out = collections.defaultdict(lambda: collections.defaultdict(list)), []
    for d in work:
        if d["unit"]:
            roles[d["role"]][d["unit"]].append(d)
    for role, by in roles.items():
        again = [d for ds in by.values() for d in ds[1:]]
        out.append({"role": role, "units": len(by), "dispatches": sum(map(len, by.values())),
                    "repeat_dispatches": len(again), "retries": sum(d["retries"] for ds in by.values() for d in ds),
                    "repeat_tokens": total_of(d["tokens"] for d in again) if again else 0,
                    "most_repeated": max(by, key=lambda name: len(by[name])) if again else None})
    return sorted(out, key=lambda r: (-r["repeat_dispatches"], -r["retries"], r["role"]))


def side(paths, since, until, as_of, reviews=()):
    """One window of `compare`. `spend` is every dispatch begun in the window by
    origin. `cohort` is only the work that started in it, followed to as_of and
    with its failures charged: a carryover's earlier cost is outside the window,
    so it is in neither the cost nor the completions. `blockers` counts the
    evidence that leaves the window's costs open to doubt."""
    issues, loose = load(paths, as_of)
    found, stray = ledger(issues, loose)
    within = lambda t: t is not None and since <= t < until
    begun = [d for d in found if within(d["at"])]
    every = units(issues, found, since, until, {key: (at, verdict) for at, _, key, verdict in reviews if at <= as_of})
    rows = [u for u in every if within(u["merged"]) or any(within(d["at"]) for d in u["work"])]
    new = [u for u in rows if u["origin"] == "new"]
    work = list({id(d): d for u in new for d in u["work"]}.values())
    merged = [u for u in new if u["merged"] is not None]
    done, keys = {u["key"] for u in merged}, {u["key"] for u in new}
    started = keys - {u["key"] for u in new if u["rejected"]} | done
    # Work done elsewhere (remote QA) or usage that fits no dispatch is a cost
    # this log does not hold, so no total stands, only what was recorded.
    gaps = {"qa_not_local": [u["name"] for u in merged if u["qa"] != "local"],
            "unmatched_usage": sum((u["repo"], u["issue"]) in keys for u in stray)}
    whole = not gaps["qa_not_local"] and not gaps["unmatched_usage"]
    scope = {id(d): d for d in begun + work}.values()
    orphans = [d for d in begun if d["completed"] and not d["start"]]
    open_ = [d for d in begun if (d["start"] or d["interrupted"]) and not d["completed"]]
    blockers = {
        "unmatched_usage": sum(within(u["at"]) or (u["repo"], u["issue"]) in keys for u in stray),
        "unkeyed_dispatches": sum(d["id"] is None for d in scope),
        "ambiguous_identities": sum(d["ambiguous"] and d["at"] < until and d["last"] >= since for d in found),
        "completions_without_start": sum(d["completed"] and not d["start"] for d in scope),
        "no_issue_dispatches": sum(not d["issues"] for d in scope),
        "unknown_origins": sum(u["origin"] == "unknown" for u in rows),
    }

    def cost(values, recorded):
        total = total_of(values) if whole else None
        low = total_of(v for v in recorded if v is not None)
        return {"total": total, "recorded": low,
                "per_completed_issue": total / len(done) if done and total is not None else None,
                "recorded_per_completed_issue": low / len(done) if done and low is not None else None}

    prs = collections.defaultdict(list)
    visible = {r["key"] for r in rows}
    for u in every:
        if u["pr"] and u["key"] in visible:
            prs["%s#%s" % u["key"]].append(u["pr"])
    seconds = [d["duration_s"] for d in work]
    launches = [launch for d in begun for launch in d["launches"]]
    names = lambda group: [u["name"] for u in group]
    return {
        "window": {"since": iso(since), "until": iso(until), "as_of": iso(as_of)},
        "dispatches": {
            "starts": sum(d["start"] is not None for d in begun),
            "identified_starts": sum(d["start"] is not None and d["id"] is not None for d in begun),
            "unkeyed_starts": sum(d["start"] is not None and d["id"] is None for d in begun),
            "completions": sum(d["completed"] for d in begun),
            "completions_without_start": len(orphans),
            "tokens_without_start": total_of(d["recorded"] for d in orphans if d["recorded"] is not None),
            "interrupted": sum(d["interrupted"] for d in open_),
            "outstanding": sum(not d["interrupted"] for d in open_),
            "failed_launches": sum(launch["outcome"] == "failed" for launch in launches),
            "interrupted_launches": sum(launch["outcome"] == "interrupted" for launch in launches),
            "retries": sum(d["retries"] for d in begun),
            "missing_launches": sum(d["missing_launches"] for d in begun),
            "missing_completions": [
                {"unit": d["unit"], "role": d["role"], "at": iso(d["at"]), "interrupted": d["interrupted"],
                 "verdict": d["verdict"]} for d in open_],
        } if begun else None,
        "blockers": blockers,
        "spend": {origin: charge([d for d in begun if d["origin"] == origin])
                  for origin in ("new", "carryover", "unknown", "no_issue")} if begun else None,
        "unmatched_usage": sum(within(u["at"]) for u in stray),
        "merges": {origin: names(u for u in rows if u["origin"] == origin and within(u["merged"]))
                   for origin in ("new", "carryover", "unknown")} if rows else None,
        "issues_with_several_prs": {k: sorted(v) for k, v in prs.items() if len(v) > 1},
        "cohort": {
            "started_issues": len(started) if rows else None, "completed_issues": len(done) if rows else None,
            "completion_rate": len(done) / len(started) if started else None,
            "not_merged": names(u for u in new if u["merged"] is None and not u["rejected"]),
            "rejected": names(u for u in new if u["rejected"]),
            "tokens": cost([d["tokens"] for d in work], [d["recorded"] for d in work]),
            "dispatches": cost([1] * len(work), [1] * len(work)),
            "duration_s": cost(seconds, seconds),
            "cycle_time_s_p50": median(span(u["work"][0]["at"], u["merged"]) for u in merged),
            "evidence_gaps": gaps,
            "quality": {"passed": sum(u["quality"] == "PASS" for u in merged),
                        "failed": names(u for u in merged if u["quality"] == "FAIL"),
                        "unreviewed": names(u for u in merged if u["quality"] is None)} if merged else None,
        },
        "qa": {state: names(u for u in rows if u["merged"] is not None and u["qa"] == state)
               for state in ("local", "remote_or_unproven", "missing")},
        "hotspots": hotspots(begun),
        "attempts": [dict({"unit": d["unit"], "origin": d["origin"], "role": d["role"], "dispatch": d["id"],
                           "at": iso(d["at"])}, **launch)
                     for d in begun
                     for launch in d["launches"] + ([] if d["completed"] or d["interrupted"] or not d["start"] else [
                         {"attempt_index": None, "tokens": None if d["launches"] else d["tokens"],
                          "outcome": "missing_completion", "duration_s": None}])],
    }


def judge(base, pilot, percent):
    """Whether the pilot is `percent` below the baseline: met only when both
    totals are whole and not zero. What was recorded is a lower bound, so a pilot
    with a gap may still be not_met."""
    total, low = "per_completed_issue", "recorded_per_completed_issue"
    known = base[total] and pilot[total]
    status = "unknown"
    if known and pilot[total] * 100 <= base[total] * (100 - percent):
        status = "met"
    elif base[total] is not None and pilot[low] is not None and pilot[low] * 100 > base[total] * (100 - percent):
        status = "not_met"
    return {"target_percent": percent, "status": status,
            "reduction_percent": round(100 * (1 - pilot[total] / base[total]), 1) if known else None}


def compare(baseline, pilot):
    old, new = baseline["cohort"], pilot["cohort"]
    checks = {name: judge(old[name], new[name], percent) for name, percent in TARGETS.items()}
    if any(baseline["blockers"].values()) or any(pilot["blockers"].values()):
        for check in checks.values():
            check["reduction_percent"] = None
            check["status"] = "unknown" if check["status"] == "met" else check["status"]
    # The floor is absolute: every pilot completion passes a review from outside
    # the pipeline, and no smaller share of the started issues completes.
    review, rates = new["quality"], (old["completion_rate"], new["completion_rate"])
    checks["quality"] = {"status": "unknown" if not review else "not_met" if review["failed"]
                         else "unknown" if review["unreviewed"] else "met"}
    checks["completion_rate"] = {"status": "unknown" if None in rates else "met" if rates[1] >= rates[0] else "not_met"}
    enough = all((s["started_issues"] or 0) >= MIN_SAMPLE for s in (old, new))
    states = [check["status"] for check in checks.values()]
    decision = "unknown" if not enough else next((s for s in ("not_met", "unknown") if s in states), "met")
    return {"decision": decision, "advisory": True, "sample": {"minimum": MIN_SAMPLE, "sufficient": enough},
            "checks": checks, "baseline": baseline, "pilot": pilot}


def main(argv):
    parser = argparse.ArgumentParser(prog="talos_throughput.py")
    verbs = parser.add_subparsers(dest="verb", required=True)
    emit = verbs.add_parser("handoffs")
    emit.add_argument("state")
    emit.add_argument("--log", required=True)
    emit.add_argument("--repo", required=True)
    emit.add_argument("--leased", default="")
    emit.add_argument("--qa-after-ci", action="store_true")
    emit.add_argument("--list", action="store_true")
    emit.add_argument("--only", help="record these PRs alone (the proven ones)")
    for verb in ("report", "compare"):
        read = verbs.add_parser(verb)
        read.add_argument("--log", action="append", required=True)
        read.add_argument("--since", required=True)
        read.add_argument("--until", required=True)
        read.add_argument("--as-of")
    read.add_argument("--baseline-log", action="append")
    read.add_argument("--baseline-since", required=True)
    read.add_argument("--baseline-until", required=True)
    read.add_argument("--baseline-as-of")
    read.add_argument("--review", action="append", default=[], help="independent trial_quality records, not an events log")
    args = parser.parse_args(argv)
    if args.verb == "handoffs":
        try:
            state = json.loads(Path(args.state).read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return 1
        for rec in handoffs(state, args.log, args.repo, set(args.leased.split(",")), args.qa_after_ci):
            if args.only is None or str(rec["pr"]) in args.only.split(","):
                print("%s %s %s" % (rec["pr"], rec["issue"], rec["sha"]) if args.list else json.dumps(rec))
        return 0

    def window(since, until, as_of):
        since, until, as_of = stamp(since), stamp(until), stamp(as_of or until)
        if since is None or until is None or as_of is None or not since < until <= as_of:
            parser.error("need --since < --until <= --as-of as ISO-8601 times")
        return since, until, as_of

    times = window(args.since, args.until, args.as_of)
    if args.verb == "report":
        result = report(args.log, *times)
    else:
        before = window(args.baseline_since, args.baseline_until, args.baseline_as_of)
        logs = args.baseline_log or args.log
        shared = {Path(p).resolve() for p in logs} & {Path(p).resolve() for p in args.log}
        if shared and before[0] < times[1] and times[0] < before[1]:
            parser.error("the two windows of one log overlap")
        reviews = reviewed(args.review, logs + args.log)
        result = compare(side(logs, *before, reviews), side(args.log, *times, reviews))
    print(json.dumps(result, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
