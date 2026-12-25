#!/usr/bin/env python3
"""Decide whether the pilot arm qualifies: report.py DIR | report.py --self-test.

Exit status: 0 qualified, 1 not qualified, 2 unusable input.
"""
import argparse
import json
import pathlib
import sys
import tempfile

ARMS = ("standard", "pilot")
TOKENS = ("input", "output", "read", "write")
CALL = dict({name: int for name in TOKENS + ("ms",)}, role=str, ok=bool)
OUTCOME = dict(passed=bool, escaped=bool, fixes=int, wall_ms=int, grade=int,
               seeded=bool, detected=bool, gates=bool)


def load(path, schema, ids):
    """Read validated rows. An absent file is an empty (partial) run."""
    rows = []
    if not path.exists():
        return rows
    for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        if not line.strip():
            continue
        where = "%s:%d" % (path.name, number)
        try:
            row = json.loads(line)
        except ValueError as error:
            raise ValueError("%s: %s" % (where, error))
        if not isinstance(row, dict):
            raise ValueError("%s: not an object" % where)
        if row.get("case") not in ids or row.get("arm") not in ARMS:
            raise ValueError("%s: unknown case or arm" % where)
        for key, kind in schema.items():
            value = row.get(key)
            # Exact type: bool is an int subclass and must not pass as a count.
            if type(value) is not kind or (kind is int and value < 0):
                raise ValueError("%s: invalid %s" % (where, key))
        rows.append(row)
    return rows


def spent(calls):
    return sum(call[name] for call in calls for name in TOKENS)


def overhead(role):
    return "grade" if role == "grade" else "seed" if role.startswith("seed-") else "work"


def verified(row):
    return row["passed"] and row["gates"] and not row["escaped"]


def reduction(before, after):
    return round(100 * (1 - after / before), 2) if before and after is not None else None


def summarize(directory, cases=None):
    if cases is None:
        from cases import CASES as cases
    directory = pathlib.Path(directory)
    kinds = {case["id"]: case["kind"] for case in cases}
    calls = load(directory / "calls.jsonl", CALL, list(kinds))
    results = {}
    for row in load(directory / "outcomes.jsonl", OUTCOME, list(kinds)):
        key = (row["case"], row["arm"])
        if key in results:
            raise ValueError("duplicate outcome: %s/%s" % key)
        if row["grade"] > 100 or not row["wall_ms"]:
            raise ValueError("invalid grade or wall_ms: %s/%s" % key)
        results[key] = row

    reasons = []
    for case, kind in kinds.items():
        for arm in ARMS:
            name = "%s/%s" % (case, arm)
            row = results.get((case, arm))
            if row is None:
                reasons.append("missing outcome: " + name)
                continue
            if kind == "seed" and not row["seeded"]:
                reasons.append("seed probe not run: " + name)
            own = [call for call in calls if (call["case"], call["arm"]) == (case, arm)]
            for group in ("work", "grade") + (("seed",) if row["seeded"] else ()):
                if not any(call["ok"] and overhead(call["role"]) == group for call in own):
                    reasons.append("missing %s receipt: %s" % (group, name))
        old, new = results.get((case, "standard")), results.get((case, "pilot"))
        if new:
            if new["escaped"]:
                reasons.append("escaped defect: " + case)
            if new["seeded"] and not new["detected"]:
                reasons.append("seeded defect missed: " + case)
            if not new["gates"]:
                reasons.append("gates not satisfied: " + case)
        if old and new:
            if verified(old) and not verified(new):
                reasons.append("completion regression: " + case)
            if new["grade"] < old["grade"]:
                reasons.append("quality regression: %s (%d -> %d)"
                               % (case, old["grade"], new["grade"]))
    for call in calls:
        # Failed calls cost tokens too, so an unmeasured one hides spend.
        if not call["output"] or not spent([call]) - call["output"]:
            reasons.append("missing usage receipt: %(case)s/%(arm)s/%(role)s" % call)

    arms = {}
    for arm in ARMS:
        rows = [row for (_, owner), row in results.items() if owner == arm]
        groups = {group: spent(call for call in calls if call["arm"] == arm
                               and overhead(call["role"]) == group)
                  for group in ("work", "grade", "seed")}
        done = sum(verified(row) for row in rows)
        arms[arm] = {
            "trials": len(rows), "completions": done, "tokens": groups["work"],
            "tokens_per_completion": groups["work"] / done if done else None,
            "grade_tokens": groups["grade"], "seed_tokens": groups["seed"],
            "wall_ms": sum(row["wall_ms"] for row in rows),
            "fixes": sum(row["fixes"] for row in rows),
            "mean_grade": sum(row["grade"] for row in rows) / len(rows) if rows else None,
        }
    old, new = arms["standard"], arms["pilot"]
    savings = reduction(old["tokens_per_completion"], new["tokens_per_completion"])
    elapsed = reduction(old["wall_ms"], new["wall_ms"])
    # Integer cross-multiplication keeps rounding away from the thresholds.
    if savings is None or (100 * new["tokens"] * old["completions"]
                           > 85 * old["tokens"] * new["completions"]):
        reasons.append("token savings below 15%% per verified completion: %s" % savings)
    if elapsed is None or 100 * new["wall_ms"] > 90 * old["wall_ms"]:
        reasons.append("elapsed reduction below 10%%: %s" % elapsed)
    if new["fixes"] > old["fixes"]:
        reasons.append("more corrections: %d -> %d" % (old["fixes"], new["fixes"]))
    return {"qualified": not reasons, "reasons": reasons, "token_savings_pct": savings,
            "elapsed_reduction_pct": elapsed, "arms": arms}


def self_test():
    cases = [{"id": "plain", "kind": "bug"}, {"id": "probe", "kind": "seed"}]

    def run(change=None):
        calls, outcomes = [], []
        for case in cases:
            for arm in ARMS:
                pilot, seeded = arm == "pilot", case["kind"] == "seed"
                base = {"case": case["id"], "arm": arm}
                roles = ["developer", "grade"] + (["seed-reviewer"] if seeded else [])
                for role in roles:
                    # Pilot overhead is large: it must not count against savings.
                    size = (750 if pilot else 900) if role == "developer" else 5000 * pilot + 1
                    calls.append(dict(base, role=role, input=size, output=100, read=0,
                                      write=0, ms=1, ok=True))
                outcomes.append(dict(base, passed=True, escaped=False, fixes=0,
                                     wall_ms=900 if pilot else 1000, grade=90,
                                     seeded=seeded, detected=seeded, gates=True))
        if change:
            change(calls, outcomes)
        with tempfile.TemporaryDirectory() as temporary:
            for name, rows in (("calls", calls), ("outcomes", outcomes)):
                (pathlib.Path(temporary) / (name + ".jsonl")).write_text(
                    "".join(json.dumps(row) + "\n" for row in rows), encoding="utf-8")
            try:
                return summarize(temporary, cases)["reasons"]
            except ValueError as error:
                return ["rejected: %s" % error]

    # Rows: outcomes[1] is plain/pilot, outcomes[3] is probe/pilot; calls[2] is
    # plain/pilot developer, calls[-1] is the probe/pilot seed call.
    checks = [
        ("", None),  # Exactly 15% and 10% qualifies.
        ("token savings", lambda c, o: c.append(dict(c[2], input=1, output=1, ok=False))),
        ("elapsed", lambda c, o: o[1].update(wall_ms=901)),
        ("missing outcome", lambda c, o: o.pop()),
        ("rejected: duplicate", lambda c, o: o.append(o[0])),
        ("rejected: calls.jsonl", lambda c, o: c[0].update(input=True)),
        ("completion regression", lambda c, o: o[1].update(passed=False)),
        # A better grade elsewhere must not hide a pairwise loss.
        ("quality regression", lambda c, o: (o[1].update(grade=89), o[3].update(grade=100))),
        ("escaped", lambda c, o: o[1].update(escaped=True)),
        ("seeded defect", lambda c, o: o[3].update(detected=False)),
        ("seed probe", lambda c, o: o[3].update(seeded=False)),
        ("gates", lambda c, o: o[1].update(gates=False)),
        ("more corrections", lambda c, o: o[1].update(fixes=1)),
        ("missing seed receipt", lambda c, o: c.pop()),
        ("missing usage", lambda c, o: c.append(dict(c[2], input=0, output=0, ok=False))),
        ("token savings", lambda c, o: [row.update(passed=False) for row in o]),
    ]
    failures = 0
    for expected, change in checks:
        reasons = run(change)
        if not (any(reason.startswith(expected) for reason in reasons)
                if expected else not reasons):
            failures += 1
            print("FAIL %s: %s" % (expected or "qualifies", reasons), file=sys.stderr)
    print("self-test: %d/%d passed" % (len(checks) - failures, len(checks)))
    return 1 if failures else 0


def main():
    parser = argparse.ArgumentParser(description="Summarize a qualification run.")
    parser.add_argument("directory", nargs="?", type=pathlib.Path, metavar="DIR")
    parser.add_argument("--self-test", action="store_true")
    options = parser.parse_args()
    if options.self_test:
        return self_test()
    if options.directory is None:
        parser.error("DIR is required")
    sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
    try:
        result = summarize(options.directory)
    except (OSError, ValueError) as error:
        print("report: %s" % error, file=sys.stderr)
        return 2
    print(json.dumps(result, indent=2))
    return 0 if result["qualified"] else 1


if __name__ == "__main__":
    sys.exit(main())
