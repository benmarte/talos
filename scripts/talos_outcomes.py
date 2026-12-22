"""Offline dispatch joins for replay and matched review diagnostics."""
import collections
import datetime
import itertools
import json
from pathlib import Path
import re
import sys

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))
import talos_events

RUN = re.compile(r"[a-zA-Z0-9._:-]{1,100}")
DISPATCH = re.compile(r"[0-9]+(?:-[0-9]+)*")
SHA = re.compile(r"[a-f0-9]{40}")
RESTAMP = ("RESTAMP_PASS", "RESTAMP_FAIL")
VERDICTS = {
    "validator": ("CONFIRMED", "ALREADY_FIXED", "DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT"),
    "developer": ("PR_OPENED",), "qa": ("PASS", "FAIL") + RESTAMP,
    "reviewer": ("APPROVED", "CHANGES") + RESTAMP,
    "security": ("CLEAR", "FINDINGS") + RESTAMP, "adversarial": ("CLEAR", "FINDINGS") + RESTAMP,
    "docs": (None,) + RESTAMP, "pm": (None,), "planner": (None,), "designer": (None,), "threat": (None,),
}
USAGE = ("tokens", "duration_s", "tool_uses", "input_tokens", "output_tokens",
         "cache_write_tokens", "cache_read_tokens")


def matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value)


def count(value):
    n = talos_events.num(value)
    return n if n is not None and 0 <= n < 2**63 else None


def record(row, rec, event, position):
    # A developer may only learn the PR number at done. Two different
    # non-null values, or a second record of one phase, make the join unsafe.
    start = event == "stage_start"
    role = rec.get("stage" if start else "role")
    if not isinstance(role, str) or role not in VERDICTS:
        return False
    phase = "start" if start else "execution" if event == "stage_complete" else "decision"
    if phase in row["order"] or (start and rec.get("role") != "orchestrator"):
        return False
    issue, pr, sha = rec.get("issue"), rec.get("pr"), rec.get("input_sha")
    if not count(issue) or (pr is not None and not count(pr)) or (sha is not None and not matches(SHA, sha)):
        return False
    for field, value in (("role", role), ("issue", issue), ("pr", pr), ("input_sha", sha)):
        if value is not None and row.setdefault(field, value) != value:
            return False
    verdict = rec.get("verdict")
    if phase == "execution":
        if verdict not in ("PASS", "FAIL"):
            return False
        row[phase] = verdict
    elif phase == "decision":
        if event != role or verdict not in VERDICTS[role] + ("BLOCKED",):
            return False
        row[phase] = verdict
        summary = rec.get("summary")
        if role == "qa" and verdict == "FAIL" and (rec.get("reason") == "ci-pending"
                or (isinstance(summary, str) and re.match(r"^\s*FAIL:\s+ci-pending(?:\s|$)", summary))):
            row["wait"] = "ci-pending"
    if not start:
        for field in USAGE:
            value = count(rec.get(field))
            if value is not None and row["usage"].setdefault(field, value) != value:
                return False
    row["order"][phase] = position
    return True


REVIEWS = ("reviewer", "security", "adversarial")
GATES = REVIEWS + ("qa",)
BLOCKS = ("CHANGES", "FINDINGS", "FAIL")
OUTCOMES = ("fixed", "wrong", "intentional", "not-worth-it", "unclassified")
DIGEST = re.compile(r"[a-f0-9]{64}")
CONTEXT = {"base_sha": SHA, "spec_key": re.compile(r"spec-[a-f0-9]{16}"),
           "environment_digest": DIGEST, "policy_digest": DIGEST}


def context_matches(row, rec):
    if "result_version" not in rec and not any(k in rec for k in CONTEXT):
        return True
    if count(rec.get("result_version")) != 1 or not matches(SHA, rec.get("input_sha")):
        return False
    for field, pattern in CONTEXT.items():
        value = rec.get(field)
        if not matches(pattern, value) or row.setdefault(field, value) != value:
            return False
    return True


def spend():
    return {"events": 0, "tokens": None, "unrecorded": 0}


def charge(bucket, tokens):
    bucket["events"] += 1
    if tokens is None:
        bucket["unrecorded"] += 1
    else:
        bucket["tokens"] = (bucket["tokens"] or 0) + tokens


def findings(citations, outcomes):
    # The producer records no run, dispatch or revision. These are overlapping
    # PR citations, NOT matched defects. A bare fixed can just mean the next
    # review stopped mentioning that path; note/cause requires a developer marker.
    roles = {}
    for role, counts in outcomes.items():
        seen = [stages for stages in citations.values() if role in stages]
        roles[role] = {"outcomes": counts, "distinct_citations": len(seen),
                       "shared_citations": sum(len(s) > 1 for s in seen),
                       "marked_fixed": sum(s[role] for s in seen),
                       "exclusive_marked_fixed": sum(len(s) == 1 and s[role] for s in seen),
                       "confirmed_defects": None}
    return {"roles": roles, "confirmed_defects": None, "distinct_citations": len(citations),
            "shared_citations": sum(len(s) > 1 for s in citations.values()),
            "marked_fixed": sum(any(s.values()) for s in citations.values())}


def sidecar(path, field):
    with snapshot(path) as f:
        entries = json.load(f)
    if not isinstance(entries, list):
        raise ValueError
    for entry in entries:
        if not isinstance(entry, dict) or not isinstance(entry.get("date"), str):
            raise ValueError
        datetime.date.fromisoformat(entry["date"][:10])
        if field == "subject":
            if not isinstance(entry.get(field), str):
                raise ValueError
        elif not count(entry.get(field)):
            raise ValueError
    return entries


def merged_report(records, opts):
    merged = {pr for _, _, pr in talos_events.merged_runs(records, lambda r: True)}
    dev = talos_events.developer_runs(records)
    observed = merged.intersection(dev)
    # Work only from saved scoreboard inputs, never from a provider or a guess
    # based on review blocks. An absent export is not an empty export.
    reverts = forwards = None
    if "--commits" in opts:
        reverts = talos_events.reverted(sidecar(opts["--commits"], "subject"), merged)
    if "--regresses" in opts:
        forwards = talos_events.fixed_forward(sidecar(opts["--regresses"], "regresses"), merged)
    signals = None if reverts is None or forwards is None else len(reverts.keys() | forwards.keys())
    return {"prs": len(merged), "missing_developer": len(merged) - len(observed),
            "fix_rounds": sum(talos_events.fix_rounds(dev, p) for p in observed) if observed else None,
            "reverted_prs": len(reverts) if reverts is not None else None,
            "regressed_prs": len(forwards) if forwards is not None else None,
            "escape_signal_prs": signals,
            "escaped_defects": None}


def compare(tasks, coverage):
    # policy_digest includes the pinned role profile, so compare it *within*
    # each role, not across roles. Never pick one of several policies for a role.
    pairs, repeated = {}, []
    for task, roles in tasks.items():
        comparable = {}
        for role, policies in roles.items():
            if len(policies) > 1:
                coverage["mixed_policy_roles"] += 1
            for group in policies.values():
                group.pop("first_position", None)
                if group["blocks"] > 1 or group["waits"] > 1:
                    repeated.append(dict(issue=task[0], pr=task[1], role=role, **group))
                if len(policies) == 1 and group["first_block"] is not None:
                    comparable[role] = group
        for a, b in itertools.combinations(sorted(comparable), 2):
            key = a + "/" + b
            if key not in pairs:
                pairs[key] = {"tasks": 0, "both_block": 0, "neither_block": 0,
                              "roles": {r: dict(only_block=0, repeats=0, **spend()) for r in (a, b)}}
            pair = pairs[key]
            pair["tasks"] += 1
            blocks = sum(comparable[r]["first_block"] for r in (a, b))
            pair["both_block"] += blocks == 2
            pair["neither_block"] += blocks == 0
            for role in (a, b):
                group = comparable[role]
                target = pair["roles"][role]
                target["only_block"] += blocks == 1 and group["first_block"]
                target["repeats"] += group["events"] - 1
                for field in ("events", "unrecorded"):
                    target[field] += group[field]
                if group["tokens"] is not None:
                    target["tokens"] = (target["tokens"] or 0) + group["tokens"]
    return pairs, repeated


def summarize(rows, coverage):
    tasks, roles = {}, {}
    for row in rows.values():
        if row is None:
            continue
        role, decision = row["role"], row.get("decision")
        if role not in roles:
            roles[role] = dict(missing_decisions=0, runner_failures=0, waits=spend(), restamps=0, **spend())
        total = roles[role]
        tokens = row["usage"].get("tokens")
        charge(total, tokens)
        total["missing_decisions"] += "decision" not in row["order"]
        total["runner_failures"] += row.get("execution") == "FAIL"
        if row["wait"]:
            charge(total["waits"], tokens)
        total["restamps"] += decision in RESTAMP
        if role not in GATES or decision in RESTAMP:
            continue
        reviewed = not row["wait"] and decision not in (None, "BLOCKED") and row.get("execution") != "FAIL"
        blocked = decision in BLOCKS
        total["full_blocks"] = total.get("full_blocks", 0) + (reviewed and blocked)
        total["full_passes"] = total.get("full_passes", 0) + (reviewed and not blocked)
        if not row.get("pr") or "policy_digest" not in row:
            coverage["missing_inputs"] += 1
            continue
        task = tuple(row[k] for k in ("issue", "pr", "input_sha", "base_sha", "spec_key", "environment_digest"))
        policies = tasks.setdefault(task, {}).setdefault(role, {})
        policy = row["policy_digest"]
        if policy not in policies:
            policies[policy] = dict(first_block=None, blocks=0, passes=0, waits=0, **spend())
        group = policies[policy]
        charge(group, tokens)
        if row["wait"]:
            group["waits"] += 1
        elif reviewed:
            position = row["order"]["decision"]
            if group["first_block"] is None or position < group["first_position"]:
                group["first_block"] = blocked
                group["first_position"] = position
            group["blocks" if blocked else "passes"] += 1
    pairs, repeated = compare(tasks, coverage)
    return roles, pairs, repeated


def report(events, opts):
    rows, pr_events = {}, []
    retries = collections.defaultdict(spend)
    citations = collections.defaultdict(dict)
    outcomes = collections.defaultdict(collections.Counter)
    coverage = dict(invalid_dispatches=0, invalid_findings=0, missing_inputs=0,
                    mixed_policy_roles=0, unjoined=spend())
    repo = None
    for pos, rec in enumerate(events, 1):
        name = rec.get("repo")
        if name not in (None, ""):
            if not isinstance(name, str) or (repo and name.lower() != repo):
                sys.exit("pipeline-events: effectiveness: ambiguous repository")
            repo = name.lower()
        event, role = rec.get("event"), rec.get("role")
        if not isinstance(event, str):
            continue
        issue, pr = count(rec.get("issue")), count(rec.get("pr"))
        if event == "finding_outcome":
            stage, citation, outcome = rec.get("stage"), rec.get("finding"), rec.get("outcome")
            if (role != "orchestrator" or stage not in REVIEWS or outcome not in OUTCOMES
                    or not issue or not pr or not isinstance(citation, str) or not re.fullmatch(r"\S+:[0-9]+", citation)):
                coverage["invalid_findings"] += 1
                continue
            outcomes[stage][outcome] += 1
            cause, note = rec.get("cause"), rec.get("note")
            marked = (outcome == "fixed" and cause != "false-alarm" and
                      (cause in talos_events.FINDING_CAUSES or (isinstance(note, str) and bool(note.strip()))))
            stages = citations[issue, pr, citation]
            stages[stage] = stages.get(stage, False) or marked
            continue
        if pr and (event, role) in (("merged", "orchestrator"), ("developer", "developer")):
            pr_events.append({"event": event, "role": role, "issue": issue, "pr": pr})
        if event == "stage_attempt" and isinstance(role, str) and role in VERDICTS and rec.get("verdict") == "FAIL":
            charge(retries[role], count(rec.get("tokens")))
            continue
        if event not in ("stage_start", "stage_complete", "stage_attempt", "usage") and event not in VERDICTS:
            continue
        run, did = rec.get("run_id"), rec.get("dispatch_id")
        if (event in ("stage_attempt", "usage") or not matches(RUN, run)
                or not matches(DISPATCH, did) or len(did) > 80):
            charge(coverage["unjoined"], count(rec.get("tokens")))
            continue
        key = run, did
        if key not in rows:
            rows[key] = {"order": {}, "usage": {}, "wait": None}
        row = rows[key]
        if row is not None and not (record(row, rec, event, pos) and context_matches(row, rec)):
            rows[key] = None
            coverage["invalid_dispatches"] += 1
    roles, matched, repeated = summarize(rows, coverage)
    return {"dispatches": roles, "retry_attempts": retries, "matched_inputs": matched,
            "repeated_signals": repeated, "pr_findings": findings(citations, outcomes),
            "merged": merged_report(pr_events, opts), "coverage": coverage}


def snapshot(path):
    file = Path(path)
    if not file.is_file():
        raise ValueError
    return file.open(encoding="utf-8", errors="replace")


def main(args):
    usage = "Usage: pipeline-events.sh effectiveness --file F [--commits F] [--regresses F] [--json]"
    if args == ["--help"]:
        print(usage)
        print("One repository only: events JSONL and optional saved list-default-commits and list-regresses arrays.")
        print("Pairs compare first full decisions on identical issue/PR/head/base/spec/environment, one policy per role.")
        print("Costs include repeats and waits, exclude cache reads. Retry attempts have no dispatch identity.")
        print("PR citations and escape signals are not matched defects. null means unknown.")
        return
    def invalid():
        print(usage, file=sys.stderr)
        sys.exit(2)

    opts = {}
    args = iter(args)
    for key in args:
        if key in opts or key not in ("--file", "--commits", "--regresses", "--json"):
            invalid()
        opts[key] = True if key == "--json" else next(args, "")
        if not opts[key] or (key != "--json" and opts[key].startswith("--")):
            invalid()
    if "--file" not in opts:
        invalid()
    stats = {}
    try:
        with snapshot(opts["--file"]) as f:
            data = report(talos_events.iter_events(f, stats=stats), opts)
    except (OSError, ValueError, RecursionError):
        sys.exit("pipeline-events: effectiveness: unreadable snapshot or invalid evidence")
    data["coverage"]["skipped_lines"] = stats["skipped"]
    if opts.get("--json"):
        print(json.dumps(data, allow_nan=False))
    else:
        print("Matched inputs: first full verdicts; tokens include repeats and waits, not cache reads.")
        print("PR-level marked fixes and escape signals are proxies, not confirmed defects. null = unknown.")
        for key, value in data.items():
            if key in ("dispatches", "matched_inputs", "retry_attempts") and value:
                for name, row in sorted(value.items()):
                    print("%s %s: %s" % (key, name, json.dumps(row, sort_keys=True)))
            else:
                print(key + ": " + json.dumps(value, sort_keys=True))


if __name__ == "__main__":
    main(sys.argv[1:])
