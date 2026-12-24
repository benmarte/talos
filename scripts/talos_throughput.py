"""Completed engineering per wall-clock hour (#1727).

An issue is counted at its first `engineering_handoff`: the driver writes one
when a PR's current head needs nothing more than CI, CI-dependent QA or the
merge. Nothing else (a PR, a ready flag, a stage exit) is proof.

    python3 -I talos_throughput.py handoffs STATE --log LOG --repo R
        [--leased 1,2] [--qa-after-ci] [--list | --only PR,PR]
    python3 -I talos_throughput.py report --since TS --until TS [--as-of TS]
        --log LOG [--log LOG2 ...]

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
LAUNCH = ("stage_start", "stage_attempt", "stage_complete")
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
    """The records of each dispatch, retries included, over (repo, issue) histories.
    An identity is joined across its repo's issues, so one reused by two issues
    is a conflict in `spent`, not two charges. A record without one belongs to
    the last unfinished start of its issue and role. A verdict that names usage
    but no launch is kept, for `spent` to call unknown."""
    groups = {}
    for (repo, issue), records in histories:
        current = {}  # role: its latest group with no identity, and whether it completed
        for at, rec in records:
            event = rec.get("event")
            verdict = event in VERDICTS
            if not verdict and event not in LAUNCH and event != "stage_effect":
                continue
            key = identity(rec)
            if key:
                groups.setdefault((repo,) + key, []).append((at, rec))
            elif verdict or event in LAUNCH:
                role = str(rec.get("stage" if event == "stage_start" else "role"))
                group, ended = current.pop(role, (None, False))
                if group is None or event == "stage_start" or (ended and not verdict):
                    group = groups[repo, issue, role, len(groups)] = []
                group.append((at, rec))
                if not verdict:
                    current[role] = group, event == "stage_complete"
    return (group for group in groups.values()
            if any(rec["event"] in LAUNCH or count(rec.get("tokens")) is not None for _, rec in group))


def median(values):
    values = [v for v in values if v is not None]
    return int(statistics.median(values)) if values else None


def span(start, end):
    return None if start is None or end is None else max(0, end - start)


def latest(*times):
    return max(t for t in times if t is not None)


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
    costs = [spent(records) for key, records in issues.items() if "%s#%s" % key in done]
    # Every dispatch that began in the window, whatever became of its issue. The
    # time up to as_of only completes those; one that began later is not charged.
    attempts = [spent(group) for group in dispatches(histories) if within(min(at for at, _ in group))]
    total = sum(attempts) if attempts and None not in attempts else None
    iso = lambda t: datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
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
    read = verbs.add_parser("report")
    read.add_argument("--log", action="append", required=True)
    read.add_argument("--since", required=True)
    read.add_argument("--until", required=True)
    read.add_argument("--as-of")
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
    since, until = stamp(args.since), stamp(args.until)
    as_of = stamp(args.as_of) if args.as_of else until
    if since is None or until is None or as_of is None or not since < until <= as_of:
        parser.error("need --since < --until <= --as-of as ISO-8601 times")
    print(json.dumps(report(args.log, since, until, as_of), indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
