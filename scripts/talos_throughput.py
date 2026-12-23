"""Completed engineering per wall-clock hour (#1727).

An issue is counted at its first `engineering_handoff`: the driver writes one
when a PR's current head needs nothing more than CI, CI-dependent QA or the
merge. Nothing else (a PR, a ready flag, a stage exit) is proof.

    python3 -I talos_throughput.py handoffs STATE --log LOG --repo R
        [--leased 1,2] [--qa-after-ci]
    python3 -I talos_throughput.py report --since TS --until TS [--as-of TS]
        --log LOG [--log LOG2 ...]

`handoffs` prints the new records for a collect state (pipeline-hooks.sh appends
them); `report` prints one JSON object and writes nothing. Beside the events
log, `report` reads the admission log (`admission_wait`) and two kinds of record
an operator may supply: `ci_timing` (queued_at, started_at, completed_at) and
`trial_backlog` (eligible_since), both with `repo` and `issue`.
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

EVIDENCE = ("ready", "ci", "human-merge", "merge")
DEFECT_VERDICTS = {"qa": "FAIL", "reviewer": "CHANGES", "security": "FINDINGS", "adversarial": "FINDINGS"}
THROTTLE = frozenset(("provider-quota", "rate-limited", "provider-failed"))
INFRA = THROTTLE | {"ci-pending", "environment", "verify-timeout", "qa-flaky", "config-mutated"}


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
    return (event in DEFECT_VERDICTS and rec.get("verdict") == DEFECT_VERDICTS[event]
            and rec.get("reason") != "ci-pending")


def infrastructure(rec):
    if rec.get("event") == "run_end":
        return rec.get("reason") in INFRA
    return rec.get("event") == "qa" and rec.get("verdict") == "FAIL" and rec.get("reason") == "ci-pending"


# ── handoffs: the evidence a routed state gives ──────────────────────────────

def handoffs(state, log, repo, leased=(), qa_after_ci=False):
    """A new record per PR whose routed stage proves no work is left on it. A PR
    of a leased issue (work in flight), an owner-held one and one whose red CI
    or conflict sends it back (`unsettled`) prove nothing, nor does one with a
    role still `open` on its head, except QA that waits on CI. A QA FAIL stands
    for its head until QA is no longer open. One record per head, until a later
    defect asks for new evidence."""
    last = {}  # issue -> (pr, sha) of a handoff still standing
    failed = {}  # issue -> the head a QA FAIL stands against
    for rec in talos_events.read_events(log):
        issue = str(rec.get("issue"))
        if rec.get("repo") not in (None, "", repo):
            continue
        if rec.get("event") == "engineering_handoff":
            last[issue] = (rec.get("pr"), rec.get("sha"))
        elif defect(rec):
            if rec.get("event") == "qa":
                failed[issue] = rec.get("sha") or last.get(issue, (None, None))[1] or failed.get(issue)
            last.pop(issue, None)
        elif rec.get("event") == "qa" and rec.get("verdict") == "PASS":
            failed.pop(issue, None)
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    for pr in state.get("prs") or []:
        issue, number, sha = pr.get("issue"), pr.get("n"), pr.get("head")
        still = pr.get("open") or (["qa"] if pr.get("stage") == "qa" else [])
        if (pr.get("stage") not in EVIDENCE + ("qa",) or pr.get("owner") or pr.get("unsettled")
                or str(issue) in leased or last.get(str(issue)) == (number, sha)):
            continue
        if still and (not qa_after_ci or still != ["qa"] or failed.get(str(issue)) == sha):
            continue
        yield {"event": "engineering_handoff", "role": "orchestrator", "repo": repo, "issue": issue,
               "pr": number, "sha": sha, "stage": pr["stage"], "ts": now}


# ── report ───────────────────────────────────────────────────────────────────

def load(paths, as_of):
    """(issues, loose): the records of each (repo, issue) in time order, and the
    ones about no issue. A record with no repo takes its log's."""
    rows = []
    for path in paths:
        if not Path(path).is_file():
            sys.exit("talos-throughput: no such log: %s" % path)
        records = list(talos_events.read_events(path))
        own = next((r["repo"] for r in records if r.get("repo")), "")
        for rec in records:
            at = stamp(rec.get("ts"))
            if at is not None and at <= as_of:
                rows.append((at, rec.get("repo") or own, rec))
    rows.sort(key=lambda row: row[0])
    issues, loose = collections.defaultdict(list), []
    for at, repo, rec in rows:
        if rec.get("issue"):
            issues[repo, rec["issue"]].append((at, rec))
        else:
            loose.append((at, rec))
    return issues, loose


def follow(records):
    """One issue's history, folded. A failure counts once: when it takes the
    standing handoff away, not again for the re-run that repairs it."""
    row = dict(start=None, handoff=None, valid=False, failed=False, merged=None, qa_pass=None,
               developer_starts=0, product=0, infra=0, ci=None, backlog=None,
               starts=0, completions=0, tokens=0, unmetered=False)
    for at, rec in records:
        event = rec.get("event")
        if event == "stage_start":
            row["start"] = row["start"] or at
            row["starts"] += 1
            row["developer_starts"] += rec.get("stage") == "developer"
        elif event in ("stage_complete", "stage_attempt"):
            tokens = talos_events.num(rec.get("tokens"))
            row["completions"] += event == "stage_complete"
            row["unmetered"] = row["unmetered"] or tokens is None
            row["tokens"] += tokens or 0
        elif event == "engineering_handoff":
            row["handoff"] = row["handoff"] or at
            row["valid"] = True
        elif event == "merged" and rec.get("role") == "orchestrator":
            row["merged"] = row["merged"] or at
        elif event == "ci_timing":
            row["ci"] = tuple(stamp(rec.get(k)) for k in ("queued_at", "started_at", "completed_at"))
        elif event == "trial_backlog":
            row["backlog"] = stamp(rec.get("eligible_since"))
        elif event == "qa" and rec.get("verdict") == "PASS" and row["handoff"]:
            row["qa_pass"] = at
        if row["handoff"] and defect(rec):
            row["product"] += row["valid"]
            row["valid"], row["failed"] = False, True
        elif row["handoff"] and infrastructure(rec):
            row["infra"] += 1
    return row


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
    cohort = {k: r for k, r in rows.items() if r["handoff"] is not None and since <= r["handoff"] < until}
    done = {k: r for k, r in cohort.items() if r["valid"]}
    delivered = sum(r["merged"] is not None for r in cohort.values())
    queued, running, after, qa, merge = [], [], [], [], []
    for row in cohort.values():
        if not row["ci"] or None in row["ci"]:
            continue  # without CI's end, its time cannot be told from the merge wait
        enqueued, started, completed = row["ci"]
        queued.append(span(enqueued, started))
        running.append(span(started, completed))
        after.append(span(latest(row["handoff"], enqueued), completed))
        green = latest(row["handoff"], completed)
        qa.append(span(green, row["qa_pass"]))
        merge.append(span(latest(green, row["qa_pass"]), row["merged"]))
    waits = [r for r in rows.values() if r["backlog"] is not None and r["handoff"] is None]
    seen = any(r["backlog"] is not None for r in rows.values())
    pressure = [rec for at, rec in loose if rec.get("event") == "admission_wait" and since <= at < until]
    # A run that ends on a quota writes `run_end`; one that sleeps it out writes
    # `throttle_wait`. Only those of the window are its throttling.
    throttled = sum(rec.get("event") in ("run_end", "throttle_wait") and rec.get("reason") in THROTTLE
                    for records in list(issues.values()) + [loose] for at, rec in records if since <= at < until)
    metered = done and all(not r["unmetered"] and r["completions"] and r["completions"] >= r["starts"]
                           for r in done.values())
    iso = lambda t: datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    return {
        "window": {"since": iso(since), "until": iso(until), "as_of": iso(as_of), "hours": hours},
        "engineering": {
            "completed": len(done), "per_hour": len(done) / hours, "issues": sorted(done),
            "first_handoffs": len(cohort), "invalidated": len(cohort) - len(done),
            "first_pass_yield": sum(not r["failed"] for r in cohort.values()) / len(cohort) if cohort else None,
        },
        "delivered": {"count": delivered, "per_hour": delivered / hours},
        "pending": sorted(k for k, r in rows.items() if r["starts"] and not r["handoff"] and not r["merged"]),
        "unknown": sorted(k for k, r in rows.items() if r["merged"] and not r["handoff"]),
        "cycle_time_s_p50": median(span(r["start"], r["handoff"]) for r in cohort.values()),
        "ci": {"queue_s_p50": median(queued), "execution_s_p50": median(running),
               "wait_after_handoff_s_p50": median(after)},
        "waits": {"post_ci_qa_s_p50": median(qa), "merge_s_p50": median(merge)},
        "failures": {"product_failures": sum(r["product"] for r in cohort.values()),
                     "infrastructure_failures": sum(r["infra"] for r in cohort.values())},
        "rework": {"developer_reruns": sum(max(0, r["developer_starts"] - 1) for r in cohort.values())},
        "backlog": {"eligible": len(waits),
                    "oldest_age_s": int(max((until - r["backlog"] for r in waits), default=0))} if seen else None,
        "provider_throttling": throttled,
        "resource_pressure": {"admission_waits": len(pressure),
                              "waited_s": sum(talos_events.num(r.get("waited_s")) or 0 for r in pressure)},
        "tokens_per_completed_issue": sum(r["tokens"] for r in done.values()) / len(done) if metered else None,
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
            print(json.dumps(rec))
        return 0
    since, until = stamp(args.since), stamp(args.until)
    as_of = stamp(args.as_of) if args.as_of else until
    if since is None or until is None or as_of is None or not since < until <= as_of:
        parser.error("need --since < --until <= --as-of as ISO-8601 times")
    print(json.dumps(report(args.log, since, until, as_of), indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
