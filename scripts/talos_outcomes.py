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
ADDITIVE = tuple(field for field in USAGE if field != "duration_s")
EFFECTS = {"approval": ("PASS", "APPROVED", "CLEAR"), "qa-failure": ("FAIL",),
           "findings": ("CHANGES", "FINDINGS"), "blocked": ("BLOCKED",),
           "restamp": ("RESTAMP_PASS",), "restamp-failure": ("RESTAMP_FAIL",)}


def matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value)


def count(value):
    n = talos_events.num(value)
    return n if n is not None and 0 <= n < 2**63 else None


def record(row, rec, event, position):
    """Join one identified dispatch event. A conflict quarantines the entire dispatch."""
    marker = event in ("stage_start", "stage_effect")
    role = rec.get("stage" if marker else "role")
    if (not isinstance(role, str) or role not in VERDICTS or not context_matches(row, rec)
            or (marker and rec.get("role") != "orchestrator")):
        return False
    # A developer may only learn the PR number at done.
    issue, pr, sha = rec.get("issue"), rec.get("pr"), rec.get("input_sha")
    if not count(issue) or (pr is not None and not count(pr)) or (sha is not None and not matches(SHA, sha)):
        return False
    for field, value in (("role", role), ("issue", issue), ("pr", pr), ("input_sha", sha)):
        if value is not None and row.setdefault(field, value) != value:
            return False
    order = row["order"]
    verdict = rec.get("verdict")
    if event == "stage_start":
        if "start" in order or "attempts" in row or "attempt_index" in row:
            return False
        order["start"] = position
        return True
    if event in ("stage_attempt", "stage_complete"):
        retry = event == "stage_attempt"
        if "execution" in order or verdict not in ("PASS", "FAIL"):
            return False
        if retry or "attempt_index" in rec or "attempts" in row:
            index = count(rec.get("attempt_index"))
            attempts = row.get("attempts")
            if (not index or "decision" in order or "effect_state" in row
                    or (attempts and index <= attempts[-1]["attempt_index"])):
                return False
            if retry:
                if verdict != "FAIL":
                    return False
                usage = {field: count(rec.get(field)) for field in ADDITIVE}
                row.setdefault("attempts", []).append(dict(attempt_index=index, order=position, usage=usage))
                return True
            row["attempt_index"] = index
        phase = "execution"
    elif event == "stage_effect":
        state = rec.get("state")
        # One write per dispatch. Retain a lone terminal receipt for replay,
        # but never accept duplicate, reversed or conflicting transitions.
        if (role not in GATES + ("docs",) or not pr or state not in ("started", "applied", "failed")
                or ("effect_state" in row and (row["effect_state"] != "started" or state == "started"))):
            return False
        row["effect_state"] = state
        order["effect_" + state] = position
    else:
        if event != role or "decision" in order or verdict not in VERDICTS[role] + ("BLOCKED",):
            return False
        phase = "decision"
        summary = rec.get("summary")
        if role == "qa" and verdict == "FAIL" and (rec.get("reason") == "ci-pending"
                or (isinstance(summary, str) and re.match(r"^\s*FAIL:\s+ci-pending(?:\s|$)", summary))):
            row["wait"] = "ci-pending"
    if not marker:
        row[phase] = verdict
        order[phase] = position
        # A decision may repeat final usage. It cannot fill a missing indexed
        # measurement or introduce another charge for the same launch.
        usage = row["usage"]
        for field in USAGE:
            value = count(rec.get(field))
            if value is None:
                continue
            if field in usage and usage[field] != value:
                return False
            if phase == "execution" or "attempt_index" not in row:
                usage[field] = value
    if event == "stage_effect" or (event == role and ("effect" in rec or "result_digest" in rec)):
        effect, digest = rec.get("effect"), rec.get("result_digest")
        if ("result_version" not in rec or not isinstance(effect, str) or effect not in EFFECTS
                or not matches(DIGEST, digest) or row.setdefault("effect", effect) != effect
                or row.setdefault("result_digest", digest) != digest):
            return False
    return "effect" not in row or "decision" not in row or row["decision"] in EFFECTS[row["effect"]]


def total_usage(row):
    """Final duration spans the dispatch; other metrics require every launch."""
    final = row.get("attempt_index")
    attempts = row.get("attempts", ())
    totals = {field: row["usage"].get(field) for field in USAGE}
    totals["retries"] = final - 1 if final else None
    if final == 1 or (not attempts and final is None):
        return totals
    # Strictly increasing indices make length sufficient; never iterate up
    # to an untrusted final index. A missing slot has no additive measurements.
    if final != len(attempts) + 1:
        for field in ADDITIVE:
            totals[field] = None
        return totals
    for attempt in attempts:
        for field, value in attempt["usage"].items():
            if totals[field] is not None:
                totals[field] = None if value is None else totals[field] + value
    return totals


REVIEWS = ("reviewer", "security", "adversarial")
GATES = REVIEWS + ("qa",)
BLOCKS = ("CHANGES", "FINDINGS", "FAIL")
OUTCOMES = ("fixed", "wrong", "intentional", "not-worth-it", "unclassified",
            "rejected", "unresolved", "duplicate", "unknown")
DIGEST = re.compile(r"[a-f0-9]{64}")
CONTEXT = {"base_sha": SHA, "spec_key": re.compile(r"spec-[a-f0-9]{16}"),
           "environment_digest": DIGEST, "policy_digest": DIGEST}


def context_matches(row, rec):
    if "result_version" not in rec and not any(k in rec for k in CONTEXT):
        return True
    if count(rec.get("result_version")) != 1 or not matches(SHA, rec.get("input_sha")):
        return False
    row["result_version"] = 1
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


def _effect_complete(row):
    # Historical decisions without any effect fields remain comparable.
    # A declared write requires both receipts, bound to the same judgment.
    order = row["order"]
    return ("effect" not in row or
            order.get("execution", 0) < order.get("effect_started", 0)
            < order.get("effect_applied", 0) < order.get("decision", 0))


def summarize(rows, coverage, retries, samples):
    tasks, roles = {}, {}
    for identity, row in rows.items():
        if row is None:
            continue
        role, decision = row["role"], row.get("decision")
        if role not in roles:
            roles[role] = dict(missing_decisions=0, runner_failures=0, waits=spend(), restamps=0, **spend())
        total = roles[role]
        # Whole-log buckets remain disjoint: final launches in dispatches,
        # failed retry launches (including historical unlinked ones) separately.
        tokens = row["usage"].get("tokens")
        charge(total, tokens)
        for attempt in row.get("attempts", ()):
            charge(retries[role], attempt["usage"]["tokens"])
        total["missing_decisions"] += "decision" not in row["order"]
        total["runner_failures"] += row.get("execution") == "FAIL"
        if row["wait"]:
            charge(total["waits"], tokens)
        total["restamps"] += decision in RESTAMP
        if role not in GATES:
            continue
        reviewed = (not row["wait"] and decision not in (None, "BLOCKED") + RESTAMP
                    and row.get("execution") != "FAIL" and _effect_complete(row))
        metrics = total_usage(row)
        if samples is not None and row.get("pr") and row.get("repo") and "policy_digest" in row:
            key = tuple(row[k] for k in ("repo", "role", "issue", "pr", "input_sha", *CONTEXT))
            # A real negative decision is completed work; runner success alone is not.
            order = row["order"]
            full = (reviewed and row.get("execution") == "PASS"
                    and order.get("start", 0) < order["execution"] < order["decision"])
            _save(samples["gates"], key, identity, metrics if full else None)
        if decision in RESTAMP:
            continue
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
        charge(group, metrics["tokens"])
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


def report(events, opts, samples=None):
    rows, pr_events = {}, []
    retries = collections.defaultdict(spend)
    citations = collections.defaultdict(dict)
    outcomes = collections.defaultdict(collections.Counter)
    coverage = dict(invalid_dispatches=0, invalid_findings=0, missing_inputs=0,
                    mixed_policy_roles=0, unjoined=spend())
    repo = None
    finding_records = []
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
        if event == "workload_complete" and samples is not None:
            _workload(samples["workloads"], rec)
            continue
        if event == "finding_outcome":
            finding_records.append(rec)
            continue
        if pr and (event, role) in (("merged", "orchestrator"), ("developer", "developer")):
            pr_events.append({"event": event, "role": role, "issue": issue, "pr": pr})
        if event not in ("stage_start", "stage_complete", "stage_attempt", "stage_effect", "usage") and event not in VERDICTS:
            continue
        run, did = rec.get("run_id"), rec.get("dispatch_id")
        if (event == "usage" or not matches(RUN, run) or not matches(DISPATCH, did) or len(did) > 80
                or (event == "stage_attempt" and "attempt_index" not in rec)):
            if event == "stage_attempt" and isinstance(role, str) and role in VERDICTS and rec.get("verdict") == "FAIL":
                charge(retries[role], count(rec.get("tokens")))
            elif event != "stage_effect":
                charge(coverage["unjoined"], count(rec.get("tokens")))
            continue
        key = run, did
        if key not in rows:
            rows[key] = {"order": {}, "usage": {}, "wait": None}
        row = rows[key]
        if row is not None and not record(row, rec, event, pos):
            rows[key] = None
            coverage["invalid_dispatches"] += 1
        elif samples is not None and row is not None and name and name.strip():
            row["repo"] = repo
    for rec in talos_events.finding_views(finding_records):
        stage, outcome = rec.get("stage"), talos_events.finding_state(rec)
        issue, pr = count(rec.get("issue")), count(rec.get("pr"))
        # A head-bound record cites a digest of its site, never the path.
        citation = rec.get("site" if "task" in rec else "finding")
        shape = DIGEST if "task" in rec else re.compile(r"\S+:[0-9]+")
        if (rec.get("role") != "orchestrator" or stage not in REVIEWS or outcome not in OUTCOMES
                or not issue or not pr or not matches(shape, citation)):
            coverage["invalid_findings"] += 1
            continue
        outcomes[stage][outcome] += 1
        cause, note = rec.get("cause"), rec.get("note")
        marked = (outcome == "fixed" and cause != "false-alarm" and
                  (cause in talos_events.FINDING_CAUSES or (isinstance(note, str) and bool(note.strip()))))
        stages = citations[issue, pr, citation]
        stages[stage] = stages.get(stage, False) or marked
    roles, matched, repeated = summarize(rows, coverage, retries, samples)
    return {"dispatches": roles, "retry_attempts": retries, "matched_inputs": matched,
            "repeated_signals": repeated, "pr_findings": findings(citations, outcomes),
            "merged": merged_report(pr_events, opts), "coverage": coverage}


def _save(group, key, run, metrics):
    # Repeated inputs are ambiguous, not independent completions. Never take
    # the fastest, first or last attempt. Explicit trial slots belong in the digest.
    group[key] = (run, metrics) if key not in group and metrics is not None else None


def _workload(group, rec):
    # One saved end-to-end measurement, including retries. Never combine these
    # with per-gate usage or infer them from unlinked attempts/PR citations.
    fields = ("workload_digest", "environment_digest", "policy_digest")
    repo, run, verdict = rec.get("repo"), rec.get("run_id"), rec.get("verdict")
    if (not isinstance(repo, str) or not repo.strip() or not matches(RUN, run)
            or verdict not in ("PASS", "FAIL") or not all(matches(DIGEST, rec.get(k)) for k in fields)):
        raise ValueError
    key = (repo.lower(), *(rec[k] for k in fields))
    _save(group, key, run, rec)


def _ids(values):
    if not isinstance(values, list) or not all(matches(RUN, v) for v in values):
        raise ValueError
    return set(values)


def _quality(rows):
    quality = dict(confirmed_defects=None, by_role=None, exclusive_by_role=None,
                   escaped_defects=None, regressions=None)
    if not rows:
        return quality
    for field in ("escaped_defects", "regressions"):
        if all(r.get(field) is not None for r in rows):
            quality[field] = len(set().union(*(_ids(r[field]) for r in rows)))
    if not all(r.get("confirmed_defects") is not None for r in rows):
        return quality
    roles = collections.defaultdict(set)
    for row in rows:
        evidence = row["confirmed_defects"]
        if not isinstance(evidence, dict) or any(role not in GATES for role in evidence):
            raise ValueError
        for role, ids in evidence.items():
            roles[role].update(_ids(ids))
    if not roles or any(roles.keys() != r["confirmed_defects"].keys() for r in rows):
        return quality
    owners = collections.Counter(v for ids in roles.values() for v in ids)
    quality["confirmed_defects"] = len(owners)
    quality["by_role"] = {role: len(ids) for role, ids in roles.items()}
    quality["exclusive_by_role"] = {role: sum(owners[v] == 1 for v in ids) for role, ids in roles.items()}
    return quality


def _efficiency(rows):
    # No partial sums divided by a full denominator. Scalar counts are
    # nonnegative integers; fractional seconds are allowed for test timings.
    result = dict(completions=len(rows), duration_s_p50=None, duration_s_p95=None, **_quality(rows))
    for field in (*USAGE, "retries", "api_calls", "test_cpu_s", "test_elapsed_s", "subprocesses"):
        values = []
        for row in rows:
            value = talos_events.number(row.get(field)) if field.endswith("_s") else count(row.get(field))
            if value is None or value >= 2**63:
                break
            values.append(value)
        total = sum(values) if rows and len(values) == len(rows) else None
        result[field] = total
        if field == "duration_s" and total is not None:
            values.sort()
            n = len(values)
            result["duration_s_p50"] = (values[(n-1)//2] + values[n//2]) / 2
            result["duration_s_p95"] = values[(95*n-1)//100]
    result["tokens_per_completion"] = result["tokens"] / len(rows) if result["tokens"] is not None else None
    return result


def _trial_summary():
    return dict(attempted=0, failed=0, tokens=None, unmetered=0, tokens_per_success=None)


def _trial_cost(summary, row):
    # Losing an expensive task must not look like an efficiency improvement.
    summary["attempted"] += 1
    summary["failed"] += row["verdict"] == "FAIL"
    tokens = count(row.get("tokens"))
    if tokens is None or tokens >= 2**63:
        summary["unmetered"] += 1
        summary["tokens"] = None
    elif not summary["unmetered"]:
        summary["tokens"] = (summary["tokens"] or 0) + tokens


def _comparison(before, after, *, workloads=False):
    left, right = [], []
    if workloads:
        trials = {"baseline": _trial_summary(), "candidate": _trial_summary()}
    for key, base in before.items():
        candidate = after.get(key)
        if not base or not candidate or base[0] == candidate[0]:
            continue
        if workloads:
            _trial_cost(trials["baseline"], base[1])
            _trial_cost(trials["candidate"], candidate[1])
            if base[1]["verdict"] != "PASS" or candidate[1]["verdict"] != "PASS":
                continue
        left.append(base[1])
        right.append(candidate[1])
    result = {"baseline": _efficiency(left), "candidate": _efficiency(right),
              "baseline_unmatched_inputs": len(before) - len(left),
              "candidate_unmatched_inputs": len(after) - len(right)}
    if workloads:
        for summary in trials.values():
            successes = summary["attempted"] - summary["failed"]
            if successes and summary["tokens"] is not None:
                summary["tokens_per_success"] = summary["tokens"] / successes
        result["trials"] = trials
    return result


def snapshot(path):
    file = Path(path)
    if not file.is_file():
        raise ValueError
    return file.open(encoding="utf-8", errors="replace")


def main(args):
    usage = "Usage: pipeline-events.sh effectiveness --file F [--baseline F] [--commits F] [--regresses F] [--json]"
    if args == ["--help"]:
        print(usage)
        print("One repository only: events JSONL and optional saved list-default-commits and list-regresses arrays.")
        print("Pairs compare first full decisions on identical issue/PR/head/base/spec/environment, one policy per role.")
        print("Matched costs include repeats, waits and indexed retries; token totals exclude cache reads.")
        print("Whole-log dispatches show final usage; retry_attempts counts retries separately, including unlinked ones.")
        print("PR citations and escape signals are not matched defects. null means unknown.")
        print("""--baseline compares two saved JSONL files (--file is candidate). Gate pairs require
one successful execution and full decision per repo/role/input/policy on both sides.
A judgment declaring an effect needs matching started and applied receipts before its decision.
Join failed stage_attempt launches to stage_complete by run_id, dispatch_id and positive
attempt_index (from 1). Missing launch slots make additive costs unknown. Duration is
the final cumulative duration_s, never summed over launches. Historical decisions
without effect fields remain comparable; unindexed retries stay outside gate costs.
For whole trials, save one workload_complete event per input per side:
  repo, run_id (different per side), verdict PASS or FAIL, workload_digest
  (inputs + trial slot), environment_digest, policy_digest (required verification).
Digests are lowercase SHA-256 hex. PASS must mean equivalent work completed.
Optional totals including retries: duration_s, tokens (excluding cache reads),
input_tokens, output_tokens, cache_write_tokens, cache_read_tokens, retries,
tool_uses, api_calls, subprocesses, test_cpu_s, test_elapsed_s.
Only supply adjudicated, complete inventories: confirmed_defects is an object
mapping the same gate roles in every trial to stable ID arrays; escaped_defects and regressions
are ID arrays. Use [] for known none, omit unknown evidence. IDs: [A-Za-z0-9._:-]{1,100}.
Reports show matched totals, median and nearest-rank p95. Incomplete metrics are null.
workloads.trials also counts independent pairs with FAIL results. tokens_per_success
includes failed attempts in the numerator; missing usage or no successes gives null.
Gates and whole workloads are separate samples; never add their costs.""")
        return
    def invalid():
        print(usage, file=sys.stderr)
        sys.exit(2)

    opts = {}
    args = iter(args)
    for key in args:
        if key in opts or key not in ("--file", "--baseline", "--commits", "--regresses", "--json"):
            invalid()
        opts[key] = True if key == "--json" else next(args, "")
        if not opts[key] or (key != "--json" and opts[key].startswith("--")):
            invalid()
    if "--file" not in opts:
        invalid()
    stats = {"skipped": 0}
    after = {"gates": {}, "workloads": {}} if "--baseline" in opts else None
    try:
        with snapshot(opts["--file"]) as f:
            data = report(talos_events.iter_events(f, stats=stats), opts, after)
        if after is not None:
            before = {"gates": {}, "workloads": {}}
            baseline_stats = {"skipped": 0}
            with snapshot(opts["--baseline"]) as f:
                baseline = report(talos_events.iter_events(f, stats=baseline_stats), {}, before)
            data["baseline_coverage"] = dict(baseline["coverage"], skipped_lines=baseline_stats["skipped"])
            data["comparison"] = {key: _comparison(before[key], after[key], workloads=key == "workloads")
                                  for key in before}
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
