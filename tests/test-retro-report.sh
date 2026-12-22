#!/usr/bin/env bash
# test-retro-report.sh -- `talos.sh retro`: where this repository's runs lose
# time, read from the events log only. Tests are named by the spec's id:
#   AC1 merged PRs, fix rounds and each gate's reviews, blocks and first-pass rate
#   AC2 stop reasons, and tokens and duration per stage and model
#   AC3 --since, a malformed line, an empty or missing log
#   AC4 no file written, no provider call, no runner CLI on PATH
# AC5 is prose (docs/reference.md, README.md, CHANGELOG.md).
# #1555 AC4: blocking findings counted by their fixed-list cause.
# #1575 AC13: the counted causes are talos_events.FINDING_CAUSES.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
unset PIPELINE_CONFIG TALOS_ROLE TALOS_RUN_STARTED TALOS_RUN_PID TALOS_PROFILE TALOS_HARNESS \
      TALOS_PROFILE_RUNNER_OPTIONAL

TALOS="$TALOS_ROOT/scripts/talos.sh"
EVENTS="$TALOS_ROOT/scripts/pipeline-events.sh"
LOG="$SANDBOX/.git/talos/events.jsonl"
export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR" "$SANDBOX/out" "$(dirname "$LOG")"

# A PATH with the gh stub and the system directories only: no `claude`, while the
# config's profile names it as the runner.
BIN="$SANDBOX/bin"; mkdir -p "$BIN"
cp "$STUBS_DIR/gh" "$BIN/gh"; chmod +x "$BIN/gh"
export GH_LOG="$SANDBOX/gh.log"; : > "$GH_LOG"
export PATH="$BIN:/usr/bin:/bin"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}, "agents": {"profile": "claude", "profiles": {"claude": {"runner": "claude"}}}}' > "$PIPELINE_CONFIG"

OLD="2026-09-01T10:00:00Z"
NEW="2026-10-14T10:00:00Z"

# ev TS EVENT ROLE ISSUE PR [EXTRA-JSON-MEMBERS]: append one event line.
ev() {
  python3 -I -c '
import json, sys
ts, event, role, issue, pr = sys.argv[1:6]
rec = {"ts": ts, "event": event, "role": role, "repo": "acme/widget",
       "issue": int(issue) if issue else None, "pr": int(pr) if pr else None}
if len(sys.argv) > 6:
    rec.update(json.loads(sys.argv[6]))
print(json.dumps(rec))' "$@" >> "$LOG"
}
fresh() { : > "$LOG"; }
retro() { OUT="$(bash "$TALOS" retro "$@" 2>"$SANDBOX/out/err" </dev/null)"; RC=$?; ERR="$(cat "$SANDBOX/out/err")"; }
# jget PYEXPR: the value of the python expression on `d`, the last --json report.
jget() { python3 -I -c 'import json, sys; d = json.loads(sys.argv[1]); print(json.dumps(eval(sys.argv[2])))' "$OUT" "$1" 2>&1; }
line() { printf '%s\n' "$OUT" | grep -- "$1" | head -1; }

# run STAGE MODEL ISSUE PR TOKENS DURATION VERDICT: what the code driver records,
# the runner's stage_complete (usage) and then `done`'s usage-less verdict event.
run() {
  ev "$NEW" stage_complete "$1" "$3" "$4" "{\"model\": \"$2\", \"tokens\": $5, \"duration_s\": $6, \"summary\": \"SECRET-SUMMARY\"}"
  ev "$NEW" "$1" "$1" "$3" "$4" "{\"verdict\": \"$7\", \"tokens\": null, \"summary\": \"SECRET-SUMMARY\"}"
}

fixture() {
  fresh
  run developer sonnet 1 "" 100 10 PR_OPENED
  ev "$NEW" developer developer 1 10
  ev "$NEW" developer developer 2 11
  ev "$NEW" developer developer 2 11
  run developer sonnet 2 11 300 30 PR_OPENED
  run reviewer opus 1 10 500 null APPROVED
  run reviewer opus 2 11 200 null CHANGES
  ev "$NEW" reviewer reviewer 2 11 '{"verdict": "RESTAMP_FAIL"}'
  ev "$NEW" reviewer reviewer 2 11 '{"verdict": "APPROVED"}'
  ev "$NEW" reviewer reviewer 3 12 '{"verdict": "APPROVED"}'
  ev "$NEW" security security 1 10 '{"verdict": "FINDINGS"}'
  ev "$NEW" security security 1 10 '{"verdict": "CLEAR"}'
  ev "$NEW" security security 2 11 '{"verdict": "CLEAR"}'
  ev "$NEW" qa qa 1 10 '{"verdict":"FAIL", "reason":"ci-pending"}'
  ev "$NEW" qa qa 1 10 '{"verdict":"FAIL", "summary":"FAIL: ci-pending build 11"}'
  ev "$NEW" qa qa 1 10 '{"verdict": "PASS"}'
  # a BLOCKED gate gave no review
  ev "$NEW" qa qa 2 11 '{"verdict": "BLOCKED"}'
  ev "$NEW" docs docs 1 10
  ev "$NEW" merged orchestrator 1 10
  ev "$NEW" merged orchestrator 2 11
  ev "$NEW" merged orchestrator 2 11
  ev "$NEW" run_end orchestrator 3 "" '{"reason": "budget-exceeded"}'
  ev "$NEW" run_end orchestrator 1 "" '{"reason": "budget-exceeded"}'
  ev "$NEW" run_end orchestrator 3 "" '{"reason": "budget-exceeded"}'
  ev "$NEW" run_end orchestrator 2 "" '{"reason": "stage-failed", "detail": "SECRET-DETAIL"}'
}

# ── AC1 ──────────────────────────────────────────────────────────────────────
fixture
retro --json
assert_eq "0" "$RC" "AC1 retro --json exits 0 ($ERR)"
assert_eq '{"value": 2, "issues": [2, 1]}' "$(jget 'd["merged"]')" "AC1 merged count and its issues, worst first"
assert_eq '{"value": 1.0, "issues": [2]}' "$(jget 'd["fix_rounds_per_merged_pr"]')" "AC1 fix rounds per merged PR"
assert_eq '{"value": 5, "issues": [2, 1, 3]}' "$(jget 'd["gates"]["reviewer"]["reviews"]')" "AC1 reviewer reviews"
assert_eq '{"value": 2, "issues": [2]}' "$(jget 'd["gates"]["reviewer"]["blocks"]')" "AC1 reviewer blocks"
assert_eq '{"value": 0.6667, "issues": [2]}' "$(jget 'd["gates"]["reviewer"]["first_pass_rate"]')" "AC1 reviewer first-pass rate"
assert_eq '[3, 1, 0.5, [1]]' "$(jget '[d["gates"]["security"][k]["value"] for k in ("reviews", "blocks", "first_pass_rate")] + [d["gates"]["security"]["first_pass_rate"]["issues"]]')" "AC1 security figures"
assert_eq '[1, 0, 1.0]' "$(jget '[d["gates"]["qa"][k]["value"] for k in ("reviews", "blocks", "first_pass_rate")]')" "AC1 qa: BLOCKED is no review, no block is a real 0"
assert_eq '[null, null, null]' "$(jget '[d["gates"]["adversarial"][k]["value"] for k in ("reviews", "blocks", "first_pass_rate")]')" "AC1 a gate with no verdict is null"
ev "$NEW" qa qa 3 12 '{"verdict":"FAIL", "summary":"FAIL: ci-pending-logic is broken"}'
retro --json
assert_eq '[2, 1, 0.5]' "$(jget '[d["gates"]["qa"][k]["value"] for k in ("reviews", "blocks", "first_pass_rate")]')" "a defect mentioning ci-pending is still a block"
fixture
# the same log, the same counts as the scoreboard
SB="$(TALOS_PROFILE_RUNNER_OPTIONAL=1 bash "$EVENTS" scoreboard --json 2>/dev/null)"
assert_eq "2 2" "$(python3 -I -c 'import json, sys; r = json.loads(sys.argv[1])["rows"][0]; print(r["merged"], r["fix_rounds"])' "$SB")" "AC1 the scoreboard agrees"
retro
assert_contains "$(line '^merged PRs')" "merged PRs: 2  issues: #2 #1" "AC1 text merged line"
assert_contains "$(line 'reviewer ')" "first pass 67%" "AC1 text reviewer line"
# five issues at most
fresh
for n in 1 2 3 4 5 6 7; do ev "$NEW" merged orchestrator "$n" "$((n + 20))"; done
retro --json
assert_eq '[1, 2, 3, 4, 5]' "$(jget 'd["merged"]["issues"]')" "AC1 at most five issues"
assert_eq '{"value": null, "issues": []}' "$(jget 'd["fix_rounds_per_merged_pr"]')" "AC1 no developer event: fix rounds are unrecorded"

# ── AC2 ──────────────────────────────────────────────────────────────────────
fixture
retro --json
assert_eq '[["budget-exceeded", 3, [3, 1]], ["stage-failed", 1, [2]]]' \
  "$(jget '[[r["reason"], r["count"], r["issues"]] for r in d["stop_reasons"]]')" "AC2 stop reasons by count"
stage() { jget "[[r['tokens'], r['duration_s']] for r in d['stages'] if (r['stage'], r['model']) == ($1)]"; }
assert_eq '[[{"value": 400, "issues": [2, 1]}, {"value": 40, "issues": [2, 1]}]]' "$(stage "'developer', 'sonnet'")" "AC2 developer on sonnet"
assert_eq '[[{"value": 700, "issues": [1, 2]}, {"value": null, "issues": []}]]' "$(stage "'reviewer', 'opus'")" "AC2 a duration no event recorded is null"
assert_eq '[[{"value": null, "issues": []}, {"value": null, "issues": []}]]' "$(stage "'docs', None")" "AC2 tokens and duration no event recorded are null"
retro
assert_contains "$(line 'budget-exceeded')" "budget-exceeded: 3  issues: #3 #1" "AC2 text stop reason"
assert_contains "$(line 'docs ')" "tokens unrecorded  duration unrecorded" "AC2 text says unrecorded, never 0"
assert_not_contains "$OUT$ERR" "SECRET" "AC2 no summary or detail text is printed"
# text from the log that is not a name is never printed
fresh
ev "$NEW" run_end orchestrator 1 "" '{"reason": "@octocat HOSTILE text"}'
ev "$NEW" 'HOSTILE role' 'HOSTILE role' 1 10 '{"tokens": 5, "model": "HOSTILE model"}'
retro
assert_not_contains "$OUT$ERR" "HOSTILE" "AC2 a reason, stage or model that is not a name is not printed"
assert_contains "$OUT" "other" "AC2 it is counted as other"

# ── AC3 ──────────────────────────────────────────────────────────────────────
fixture
ev "$OLD" merged orchestrator 8 80
ev "$OLD" reviewer reviewer 8 80 '{"verdict": "CHANGES"}'
ev "$OLD" run_end orchestrator 8 "" '{"reason": "old-reason"}'
ev "$OLD" developer developer 8 80 '{"tokens": 999, "model": "old-model"}'
printf 'not json HOSTILE\n' >> "$LOG"
retro --since 2026-10-01 --json
assert_eq "0" "$RC" "AC3 --since exits 0 ($ERR)"
assert_eq '[2, 5, 2, 1]' "$(jget '[d["merged"]["value"], d["gates"]["reviewer"]["reviews"]["value"], len(d["stop_reasons"]) , d["skipped_lines"]]')" "AC3 older events are left out, the bad line is counted"
assert_not_contains "$OUT" "old-" "AC3 nothing older is reported"
retro --since 2026-10-01
assert_contains "$OUT" "skipped lines: 1" "AC3 text counts the skipped line"
assert_not_contains "$OUT$ERR" "HOSTILE" "AC3 the skipped line is not printed"
retro --since 2026-13-01
assert_eq "2" "$RC" "AC3 a bad --since exits 2"
# the first verdict is the issue's first, not the first one inside the window
fresh
ev "$OLD" reviewer reviewer 1 10 '{"verdict": "CHANGES"}'
ev "$NEW" reviewer reviewer 1 10 '{"verdict": "APPROVED"}'
ev "$NEW" reviewer reviewer 2 11 '{"verdict": "CHANGES"}'
ev "$OLD" security security 1 10 '{"verdict": "FINDINGS"}'
ev "$NEW" security security 1 10 '{"verdict": "CLEAR"}'
retro --since 2026-10-01 --json
assert_eq '[2, 1, {"value": 0.0, "issues": [2]}]' \
  "$(jget '[d["gates"]["reviewer"]["reviews"]["value"], d["gates"]["reviewer"]["blocks"]["value"], d["gates"]["reviewer"]["first_pass_rate"]]')" \
  "AC3 a block before --since is no first-pass success after it"
assert_eq '[1, 0, {"value": null, "issues": []}]' \
  "$(jget '[d["gates"]["security"]["reviews"]["value"], d["gates"]["security"]["blocks"]["value"], d["gates"]["security"]["first_pass_rate"]]')" \
  "AC3 no first verdict inside --since: the rate is unrecorded"
fresh
retro
assert_eq "0" "$RC" "AC3 an empty log exits 0"
assert_contains "$OUT" "no events recorded" "AC3 an empty log says so"
rm -f "$LOG"
retro
assert_eq "0" "$RC" "AC3 a missing log exits 0"
assert_contains "$OUT" "no events recorded" "AC3 a missing log says so"
retro --json
assert_eq '[0, null, null, null]' "$(jget '[d["events"], d["merged"]["value"], d["stop_reasons"], d["stages"]]')" "AC3 --json on a missing log"

# ── #1555 AC4: finding causes ────────────────────────────────────────────────
fo() { ev "$1" finding_outcome orchestrator "$2" 10 "{\"stage\": \"reviewer\", \"outcome\": \"$3\"$4}"; }
fresh
fo "$NEW" 1 fixed ', "cause": "test-gap"'; fo "$NEW" 2 wrong ', "cause": "test-gap"'; fo "$NEW" 2 fixed ', "cause": "test-gap"'
fo "$NEW" 3 unclassified ', "cause": "missed-case"'; fo "$NEW" 4 fixed ', "cause": "environment"'; fo "$OLD" 5 fixed ', "cause": "spec-gap"'
fo "$NEW" 6 fixed ''; fo "$NEW" 6 fixed ', "cause": null'; fo "$NEW" 6 fixed ', "cause": "HOSTILE cause"'
retro --since 2026-10-01 --json
assert_eq '[["test-gap", 3, [2, 1]], ["environment", 1, [4]], ["missed-case", 1, [3]]]' \
  "$(jget '[[c["cause"], c["count"], c["issues"]] for c in d["finding_causes"]]')" "AC4 finding_causes per cause, worst first, inside --since, listed causes only"
retro --since 2026-10-01
assert_contains "$OUT" $'finding causes:\n  test-gap: 3  issues: #2 #1\n  environment: 1  issues: #4' "AC4 text prints the finding causes lines"
assert_not_contains "$OUT$ERR" "HOSTILE" "AC4 an off-list cause is never printed"
fresh; fo "$NEW" 6 fixed ''; fo "$NEW" 6 fixed ', "cause": null'; fo "$NEW" 6 fixed ', "cause": "bogus"'
retro --json
assert_eq "null" "$(jget 'd["finding_causes"]')" "AC4 no listed cause gives finding_causes null"
retro
assert_contains "$OUT" "finding causes: unrecorded" "AC4 text says unrecorded"

# #1575 AC13: the counted causes are talos_events.FINDING_CAUSES
XS="$SANDBOX/out/xscripts"; rm -rf "$XS"; cp -R "$TALOS_ROOT/scripts" "$XS"
python3 -I -c '
import sys
p = sys.argv[1]; s = open(p).read()
open(p, "w").write(s.replace("\"false-alarm\")\n", "\"false-alarm\", \"extra-cause\")\n", 1))' "$XS/talos_events.py"
fresh; fo "$NEW" 7 wrong ', "cause": "extra-cause"'
OUT="$(bash "$XS/talos.sh" retro --json 2>"$SANDBOX/out/err" </dev/null)"
assert_eq '[["extra-cause", 1, [7]]]' "$(jget '[[c["cause"], c["count"], c["issues"]] for c in d["finding_causes"] or []]')" "AC13 a cause added only to talos_events.FINDING_CAUSES is counted"

# ── AC4 ──────────────────────────────────────────────────────────────────────
# every path under the sandbox (the repo, its git dir, HOME, TMPDIR), a file with
# its content and mtime. A directory's own mtime is left out: a shell heredoc's
# temporary file changes it and leaves nothing behind.
snapshot() {
  python3 -I -c '
import hashlib, os, sys
for root, dirs, files in os.walk(sys.argv[1]):
    if root == sys.argv[1]:
        dirs[:] = [d for d in dirs if d != "out"]
    for name in sorted(dirs + files):
        p = os.path.join(root, name)
        if os.path.isfile(p):
            print(p, hashlib.sha256(open(p, "rb").read()).hexdigest(), os.lstat(p).st_mtime_ns)
        else:
            print(p)' "$SANDBOX" | sort
}
fixture
: > "$GH_LOG"
BEFORE="$(snapshot)"
retro
assert_eq "0" "$RC" "AC4 retro runs with no runner CLI on PATH ($ERR)"
assert_contains "$OUT" "merged PRs: 2" "AC4 retro printed the report"
retro --json
assert_eq "0" "$RC" "AC4 retro --json exits 0 ($ERR)"
assert_eq "$BEFORE" "$(snapshot)" "AC4 retro writes no file"
assert_eq "" "$(cat "$GH_LOG")" "AC4 retro calls no provider"
# #1611 AC8: with no retro-proposals.jsonl ledger there is no comparison.
retro
assert_not_contains "$OUT$ERR" "retro-compare" "AC8 no ledger: the same report, no comparison line"

finish
