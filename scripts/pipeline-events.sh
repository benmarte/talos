#!/usr/bin/env bash
# pipeline-events.sh — reader for the local events.jsonl audit log at
# <git common dir>/talos/events.jsonl (#517: outside every git tree; the
# default events.path "talos/events.jsonl" resolves against the git common
# dir) that scripts/pipeline-hooks.sh's post_stage verb appends to (#183). See
# pipeline-hooks.sh for the payload schema and the events.enabled/events.path
# config keys.
#
# Usage: pipeline-events.sh path
#        pipeline-events.sh list [--issue N] [--role R] [--event E] [--last K] [--json]
#        pipeline-events.sh tail [--issue N]
#        pipeline-events.sh cost [--issue N] [--pr M] [--json]
#        pipeline-events.sh cost --issue N [--pr M] --line
#        pipeline-events.sh cost --issue N [--pr M] --markdown
#        pipeline-events.sh cost --summary --issue A [--issue B ...]
#        pipeline-events.sh note --issue N [--pr M] --kind K [--body-file F|-]
#        pipeline-events.sh scoreboard [--since YYYY-MM-DD] [--repo NAME] [--json]
#        pipeline-events.sh retro [--since YYYY-MM-DD] [--json]
#        pipeline-events.sh replay --file F (--run-id ID | --dispatch-id ID) [--json]
#        pipeline-events.sh effectiveness --file F [--commits F] [--regresses F] [--json]
#        pipeline-events.sh import-usage (--transcript F... | --session-dir D... | --projects-dir D...)
#                                        [--since DATE] [--repo owner/name] [--dry-run]
#
#   path Prints the resolved absolute path to the events log (does not
#          require the file to exist).
#   list   Prints matching events, oldest first. Default output is a compact
#          one-line-per-event table (ts, event, role, issue, pr, verdict,
#          summary truncated to 80 chars); --json prints one JSON object per
#          line instead (a filtered subset of the raw log, still one line
#          per event). --issue/--role/--event filter by exact match;
#          --last K keeps only the last K matching events.
#   tail   Shorthand for `list --last 20`, optionally scoped to --issue.
#   cost   Per-issue, per-role cost summary (#202): sums tokens, tool_uses
#          and duration_s, and counts events, grouped by (issue, role).
#          A row's tokens/tool_uses/duration_s are summed treating a null
#          value as 0; the `unrecorded` column instead counts how many of that
#          group's events had a null tokens field (e.g. adapter-path runs,
#          which record duration only, per #202's proposal), so a group
#          made entirely of untracked events is visible rather than
#          silently reading as a real zero. The `restamp` column (#258)
#          counts events with verdict RESTAMP_PASS or RESTAMP_FAIL -- a
#          cheap delta re-review of a PR the same role already approved,
#          separate from that group's full-stage events/tokens totals.
#          Ends with a TOTAL row. Default output is a compact table (issue,
#          role, events, tokens, tool_uses, duration_s, unrecorded, restamp);
#          --json prints the same data as one JSON object:
#          {"rows": [...], "total": {...}}. --issue filters to
#          one issue.
#          ci_runs (#332): when at least one matched event carries a ci_runs
#          value (post_stage --ci-runs, recorded on the merged event), the
#          table gains a trailing ci_runs column and every --json row and the
#          total gain a trailing ci_runs field, summing those values. With no
#          such event the output is exactly the shape described above.
#          The usage split (#604): after restamp (ci_runs, when present, stays
#          last) the table and every --json row and the total carry
#          input_tokens (fresh, uncached), output_tokens, cache_write_tokens,
#          cache_read_tokens and cache_unrecorded. Each of the four is the sum
#          over the group's events that carry it, or `unrecorded` (--json:
#          null) when none does, never 0; cache_unrecorded counts the events
#          with no valid cache_read_tokens (orchestrator rows are left out of
#          the total's count, like `unrecorded`). `tokens` is unchanged: fresh
#          input + output + cache write. Cache reads are never in it, nor in
#          the limits.tokens_per_issue budget, which reads `tokens` from --json.
#          Pools (#616): when at least one matched event carries `pool` `api`
#          or `plan` (agents.claude_api_credits: the plan's monthly API credits
#          or the plan login paid), the table and every --json row and the total
#          gain, after cache_unrecorded and before ci_runs: api_tokens,
#          api_cache_read_tokens, plan_tokens, plan_cache_read_tokens (plain sums
#          over the group's events of that pool, a missing figure counting 0)
#          and pool_unrecorded (events with no pool or any other value;
#          orchestrator rows are left out of the total's count). With no such
#          event the output is unchanged.
#          A `stage_start` event (#550, the dispatch marker the status line reads),
#          a `stage_interrupted` event (a launch killed before it finished), a
#          `run_end` event (a run's stop line), a `hand_note` event (a hand
#          intervention) and a `finding_outcome` event (how a review finding
#          ended) are not stage runs: every cost form skips them. list and tail show them.
#          --pr M keeps only events whose pr is M (an event with pr null never
#          matches), in the table, --json and --line alike.
#          --line (needs --issue; wins over --json) prints one summary line
#          for the issue (#380), from the newest non-orchestrator event in
#          scope (last in file order), identically on every runner path:
#            talos: #764 security done — 56k tokens, 14 tools, 2m05s · PR total 3.41M (dev 1.57M, adv 596k, ...)
#          The reference is #<pr> with --pr (label `PR total`), else
#          #<issue> (label `issue total`). Events with role orchestrator are
#          left out of the stage, the totals and the unrecorded count. A null
#          tokens/tool_uses/duration_s is never printed as 0: the newest
#          event reads `tokens unrecorded`, a null tool count or duration is
#          dropped, `(+K unrecorded)` follows the total, and a scope with no
#          recorded tokens prints `total unrecorded`. The breakdown is sorted
#          by tokens descending and cut with `…` so the line stays <= 200
#          characters. Missing log or no matching events prints nothing.
#          The cache segment (#604) follows the breakdown:
#            ... (dev 1.57M, ...) · cache read 48.20M (not in total), cache write 1.20M (in total)
#          `(not in total, +K unrecorded)` when K events in scope carry no
#          cache read, ` · cache reads unrecorded` when none carries one. It
#          counts toward the 200 characters and is never cut: the breakdown is.
#          With limits.tokens_per_issue set, ` · budget 82% of 4M` ends the line
#          at status warn or exceeded only (#383), read from `pipeline-budget.sh
#          check --issue N --json`; an empty, unparseable or `unknown` answer
#          adds nothing and never fails the line.
#   cost --issue N [--pr M] --markdown (#383) prints the body of the PR spend
#          comment: the comments.header value if set ({role} -> orchestrator),
#          `### Token spend — #N`, one table row per stage role (stage, model
#          family, then ` · <effort>` when the row's runs recorded one (#1132,
#          mixed ones summarised like mixed models), runs, tokens, cache write,
#          cache read, tool uses, duration, re-stamps, unrecorded) over every
#          event of the issue, a TOTAL row,
#          `This PR (#M): <T> (<n> tokens, cache reads not included) · cache
#          read <R>, cache write <W>` (events whose pr is M; `· cache reads
#          unrecorded` when none carries one). A cache cell is the compact sum,
#          `<sum> (+K unrecorded)` when K of the row's runs carry no cache read,
#          `unrecorded` when none does. Then, only when a stage run of the issue
#          carries a pool (#616), `Pools: API credits <T> (cache read <R>), plan
#          <T> (cache read <R>)`, with ` (+K unrecorded)` when K stage runs carry
#          none (after the TOTAL row when there is no `This PR` line). Then the
#          budget line when the guard is on
#          (`Budget: 82% of 4M (warn at 80%)`, a warning mark at warn, a pause
#          notice at exceeded), the harness note and an orchestrator footnote.
#          No marker: `pipeline-vcs.sh upsert-pr-comment` adds it. Tokens and
#          duration cells are compact (`1.57M`, `2m05s`, the same formatters as
#          --line) and come from the integers `cost --json` reports; runs, tool
#          uses, re-stamps and unrecorded are exact. TOTAL is the sum of the
#          non-orchestrator rows. Role and model text from the log is stripped
#          of control characters and shown as a code span (inert: no mention,
#          link, image or comment renders). No log, or no stage event for N:
#          prints nothing, exit 0.
#   cost --summary --issue A [--issue B ...] (#383) prints the end-of-run
#          report: one row per (issue, PR) and a `pre-PR` row per issue for
#          events with pr null (issue, PR, tokens, cache write, cache read,
#          unrecorded, stage models: each stage's model in one cell, `dev
#          sonnet · qa sonnet ×1, session default ×1 · sec opus`), `Top PRs:`
#          (up to 3), `Per issue:` totals, `Total: <T> (cache reads not
#          included) · cache read <R>, cache write <W>`, the same `Pools:` line
#          as --markdown when a stage run in scope carries a pool (#616), one
#          `Scores: <stage_profile> avg=<0.xx> n=<k>` line per stage profile of
#          the `scorer` events in scope (sorted by profile, mean to two
#          decimals; #1352, no scorer event adds none), and the
#          session line, at most 20 lines (the smallest rows fold into one `+K more rows`
#          line).
#          Orchestrator events are left out. No events: `no events recorded
#          for this run`, then the session line.
#          The session line (#604) is the orchestrating session's own usage,
#          read from the transcript TALOS_TRANSCRIPT_PATH names (an absolute
#          path ending .jsonl, a regular file, not a symlink; that file only,
#          no subagent transcripts; the last 64 MB of a larger one):
#            Orchestrator session: <C> calls, cache read <R>, cache write <W>, output <O>
#          <C> counts each message id once, with its last figures. Unset,
#          empty or anything else: `Orchestrator session: not available`.
#          --line, --markdown and --summary are exclusive (exit 2).
#          Both report forms need scripts/pipeline-spend-format.py; a missing
#          module prints one stderr note and nothing on stdout, exit 0.
#          Every embedded python3 here runs with -I, so a file planted in the
#          working directory (json.py) is never imported (#383). A sum that
#          overflows a float is clamped to the largest float, never Infinity.
#          A value-taking option with no value exits 2 with usage, and so
#          does an --issue or --pr value that is not digits only (#393).
#          The number, duration and role formatters --line uses live in
#          scripts/pipeline-spend-format.py, imported by explicit path; a
#          missing module prints one stderr note and an empty stdout, exit 0.
#          A token count that is not a finite non-negative number (a string,
#          boolean, negative, Infinity, NaN) is unrecorded in every cost form,
#          and --json is always strict JSON.
#
#   note   The one writing verb: appends a `hand_note` event for a hand
#          intervention, through `pipeline-hooks.sh hand_note` (which holds the
#          events.enabled / events.path / never-block contract). --kind is one of
#          spec-revised, approval-posted, unblocked, relabelled, code-pushed;
#          --issue (digits) is required, --pr (digits) optional; --body-file -
#          reads the body from stdin, --body-file F from the file F (the first
#          500 bytes are kept). An unknown kind, a missing --kind or --issue, a
#          non-digit number or an option with no value exits 2 with the usage and
#          appends nothing. Exit 0 otherwise, even when nothing could be written.
#   scoreboard (#799) summarises the log per repo and per ISO week (UTC), from the
#          log, no write: merged runs, hands-free ones (no hand_note for the issue),
#          fix rounds and tokens per merged PR, run_end events by reason and
#          finding_outcome events by stage and outcome. The two last columns
#          (#800), reverts and fix_forwards of Talos-merged PRs, read the provider
#          through pipeline-vcs.sh list-default-commits and list-regresses, once
#          each, only here and only when the log has a merged event; a failed read
#          prints one note on stderr and shows its column as ? (null with --json).
#          --since YYYY-MM-DD keeps merged / run_end / finding_outcome events and
#          reverts / fix-forwards on or after that date (the lookups are not
#          filtered); --repo keeps one repo's rows. Tab-separated table by default, one JSON object with --json. A
#          missing or empty log prints the header only (rows: [] with --json),
#          exit 0. A bad --since or an option with no value exits 2 with the usage.
#          The reading rules are in docs/reference.md ("The events log").
#
#   retro (#1403, `talos.sh retro`) reports where this repository's runs lose
#          time, from the log only: no write, no provider call. docs/reference.md
#          says what each figure means. Its `finding causes` section (#1555;
#          `finding_causes` with --json) counts blocking findings by the
#          `cause` field of their finding_outcome events.
#
#   replay Reads only an explicit JSONL snapshot, in file order. Supply both
#          selectors to disambiguate a dispatch ID reused across runs. A repeat
#          is another dispatch for the same issue and role in the selection,
#          not necessarily redundant work. Missing usage is never a known zero.
#          No match or ambiguous identity exits 1, bad arguments exit 2.
#
#   effectiveness Compares review gates on matched inputs in a single-repo
#          snapshot. Optional saved scoreboard exports supply PR-level escape
#          signals. No provider reads; outcomes without revision identity stay
#          separate. See effectiveness --help.
#
#   import-usage (#911) records the token usage of hand-driven stage subagents: a
#          repository driven from a Claude Code coordinator session dispatches
#          talos:developer, talos:qa and so on as subagents, which `talos.sh run`
#          never sees. Each subagent's transcript (agent-<id>.jsonl, with its
#          agent-<id>.meta.json) becomes one `usage` event in the events log of
#          the repository it worked on (scripts/talos-usage.py). --transcript
#          names files, --session-dir a session's subagents/agent-*.jsonl,
#          --projects-dir every session under a Claude config's projects/;
#          --since DATE skips a transcript whose last message is older. The
#          repository is the slug (a maps/index.json key of TALOS_HOME, or --repo,
#          which is rooted at the current checkout) the brief names, else the one
#          whose registry root holds the subagent's cwd (a linked worktree
#          included); none or several is `no-repo`. A transcript whose agent_id
#          already has a usage event in that log is `seen`, so a re-run and the
#          plugin's SubagentStop hook never double count. --dry-run prints the
#          same line and writes nothing. One stdout line:
#            imported=<n> skipped=<n> (no-repo=<n> no-issue=<n> seen=<n> not-subagent=<n>) tokens=<sum>
#          An unknown option, a missing value or no source exits 2, writing nothing.
#          The events.enabled / events.path rules are the other writers'.
#   usage-target (internal, for import-usage) prints the events log path this
#          checkout writes to, nothing when events.enabled is false or the path
#          cannot be used.
#
# A malformed line (not valid JSON, or not a JSON object) is skipped rather
# than aborting the read; the count of skipped lines is reported once on
# stderr, never on stdout.
#
# Never errors when the log is missing or empty -- prints nothing (list/tail)
# or an empty result, and always exits 0, except for the usage error below.
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

# Run before sourcing the config cache (which creates a temporary directory).
# No checkout, current policy, transcript, provider or hook participates.
if [ "${1:-}" = effectiveness ]; then
  shift
  exec python3 -I -B "$SCRIPT_DIR/talos_outcomes.py" "$@"
fi

if [ "${1:-}" = replay ]; then
  shift
  exec python3 -I -B -c '
import collections
import json
import os
import sys

sys.path.insert(0, sys.argv[1])
import talos_events
from talos_outcomes import DISPATCH, RUN, USAGE, VERDICTS, count, matches, record, total_usage


def usage(status=2):
    print("Usage: pipeline-events.sh replay --file F (--run-id ID | --dispatch-id ID) [--json]",
          file=sys.stderr if status else sys.stdout)
    if not status:
        print("Use both IDs to disambiguate a dispatch. Only records with both IDs join.")
        print("Order is the position among JSON objects. A repeat is another dispatch in this")
        print("selection for the same issue and role, not a measure of wasted work.")
        print("Tokens exclude cache reads. ? or null means unrecorded; skipped lines are file-wide.")
        print("Indexed retries appear under attempts. usage is final; total_usage includes retries.")
        print("Duration covers the dispatch once. Role sums include only known dispatch totals.")
        print("Only an applied receipt confirms a write. Failed or interrupted effects can be partial.")
    sys.exit(status)


def fail(message):
    sys.exit("pipeline-events: replay: " + message)


if sys.argv[2:] == ["--help"]:
    usage(0)
args = iter(sys.argv[2:])
opts = {}
for key in args:
    if key in opts or key not in ("--json", "--file", "--run-id", "--dispatch-id"):
        usage()
    opts[key] = True if key == "--json" else next(args, "")
    if not opts[key] or (key != "--json" and opts[key].startswith("--")):
        usage()
run, dispatch, path = (opts.get(k) for k in ("--run-id", "--dispatch-id", "--file"))
if (not path or not (run or dispatch) or (run and not matches(RUN, run))
        or (dispatch and (len(dispatch) > 80 or not matches(DISPATCH, dispatch)))):
    usage()
if not os.path.isfile(path):
    fail("a readable JSONL file is required")


def stop(rec):
    # The stop line and detail are arbitrary text. Only project known codes.
    reasons = ("ci-pending", "ci-failed", "rate-limited", "usage-limit", "queued", "human-merge",
               "none", "drained", "aborted", "iterations-exhausted", "stage-blocked", "qa-fail",
               "stale-approvals", "approvals-missing", "blocked-label", "budget-exceeded")
    verdicts = ("merged", "wait", "block", "redispatch", "handoff")
    reason, verdict = rec.get("reason"), rec.get("verdict")
    return {"reason": reason if reason in reasons + (None,) else "other",
            "verdict": verdict if verdict in verdicts + (None,) else "other",
            "issue": count(rec.get("issue")), "pr": count(rec.get("pr"))}


stats = {}
coverage = {"unjoined": 0, "unjoined_tokens": None, "invalid_dispatches": 0}
rows = {}
repo = selected_run = end = None
try:
    for pos, rec in enumerate(talos_events.read_events(path, stats=stats), 1):
        rid, did = rec.get("run_id"), rec.get("dispatch_id")
        if (run and run != rid) or (dispatch and dispatch != did) or not matches(RUN, rid):
            continue
        event = rec.get("event")
        if not isinstance(event, str):
            continue
        if event not in ("stage_start", "stage_complete", "stage_attempt", "stage_interrupted", "stage_effect",
                         "run_end") and event not in VERDICTS:
            continue
        if selected_run is not None and selected_run != rid:
            fail("ambiguous dispatch; specify --run-id as well")
        selected_run = rid
        if rec.get("repo"):
            if not isinstance(rec["repo"], str) or (repo and repo != rec["repo"].lower()):
                fail("ambiguous repository")
            repo = rec["repo"].lower()
        if event == "run_end":
            if end is not None or did is not None or rec.get("role") != "orchestrator":
                fail("ambiguous run end")
            end = stop(rec)
            continue
        interrupted = event == "stage_interrupted"
        if interrupted:
            # Join it as an unfinished launch, under the same identity and order
            # checks. It has no execution and no decision, and a record that
            # claims a verdict is refused.
            marker = rec.get("role") == "orchestrator" and "verdict" not in rec
            rec = dict(rec, role=rec.get("stage") if marker else None, verdict="FAIL")
            event = "stage_attempt"
        if (not matches(DISPATCH, did) or len(did) > 80
                or (event == "stage_attempt" and "attempt_index" not in rec)):
            coverage["unjoined"] += 1
            n = count(rec.get("tokens"))
            if n is not None:
                coverage["unjoined_tokens"] = (coverage["unjoined_tokens"] or 0) + n
            continue
        if did not in rows:
            rows[did] = {"dispatch_id": did, "order": {}, "usage": {}, "wait": None}
        if rows[did] is not None and not record(rows[did], rec, event, pos):
            rows[did] = None
            coverage["invalid_dispatches"] += 1
        elif interrupted and rows[did] is not None:
            rows[did]["attempts"][-1]["interrupted"] = True
except RecursionError:
    fail("excessive JSON nesting")

if selected_run is None:
    fail("no matching records")
coverage["skipped_lines"] = stats["skipped"]
coverage["missing_run_end"] = None if dispatch else end is None


def attempt_gaps(row, gaps):
    # Bound output by recorded rows, not by an untrusted attempt index.
    expected = 1
    for attempt in row.get("attempts", ()):
        index = attempt["attempt_index"]
        if index > expected:
            gaps.append(missing_slots(expected, index))
        if attempt["usage"].get("tokens") is None:
            gaps.append("attempt_%d_tokens" % index)
        expected = index + 1
    final = row.get("attempt_index")
    if final is not None and final > expected:
        gaps.append(missing_slots(expected, final))


def missing_slots(start, stop):
    return "attempt_%d" % start if stop == start+1 else "attempts_%d-%d" % (start, stop-1)


seen, roles, dispatches = set(), {}, []
for row in rows.values():
    if row is None:
        continue
    dispatches.append(row)
    role = row["role"]
    key = (row["issue"], role)
    row["repeat"] = key in seen
    seen.add(key)
    for field in ("pr", "input_sha", "execution", "decision"):
        row.setdefault(field, None)
    for field in USAGE:
        row["usage"].setdefault(field, None)
    gaps = row["gaps"] = [k for k in ("start", "execution", "decision") if k not in row["order"]]
    if role in ("qa", "reviewer", "security", "adversarial") and not row["input_sha"]:
        gaps.append("input_sha")
    attempt_gaps(row, gaps)
    row["total_usage"] = total_usage(row)
    if row["total_usage"]["tokens"] is None:
        gaps.append("tokens")
    # A legacy decision can name the planned effect without a write receipt.
    # Neither the decision nor a successful process proves that it was applied.
    if "effect" in row:
        state = row.setdefault("effect_state", None)
        row["effect_uncertain"] = state != "applied"
        if "effect_started" not in row["order"]:
            gaps.append("effect_started")
        if state not in ("failed", "applied"):
            gaps.append("effect_completion")
    if role not in roles:
        roles[role] = {"dispatches": 0, "repeat_dispatches": 0, "tokens": None, "repeat_tokens": None,
                       "unrecorded": 0, "waits": 0, "wait_tokens": None, "outcomes": collections.Counter()}
    group = roles[role]
    group["dispatches"] += 1
    group["repeat_dispatches"] += row["repeat"]
    group["waits"] += row["wait"] is not None
    tokens = row["total_usage"]["tokens"]
    if tokens is None:
        group["unrecorded"] += 1
    else:
        group["tokens"] = (group["tokens"] or 0) + tokens
        if row["repeat"]:
            group["repeat_tokens"] = (group["repeat_tokens"] or 0) + tokens
        if row["wait"]:
            group["wait_tokens"] = (group["wait_tokens"] or 0) + tokens
    outcome = row["wait"] or row["decision"] or ("missing" if "decision" in gaps else "no-verdict")
    group["outcomes"][outcome] += 1

if opts.get("--json"):
    print(json.dumps({"dispatches": dispatches, "roles": roles, "run_end": end, "coverage": coverage},
                     allow_nan=False))
    sys.exit(0)


def show(value):
    return "?" if value is None else value


for row in dispatches:
    effect = ""
    if "effect" in row:
        effect = " effect=%s state=%s uncertain=%s" % (
            row["effect"], show(row["effect_state"]), "yes" if row["effect_uncertain"] else "no")
    print("%s %s issue=%s pr=%s input_sha=%s execution=%s decision=%s tokens=%s duration_s=%s gaps=%s%s" % (
        row["dispatch_id"], row["role"], row["issue"], show(row["pr"]), show(row["input_sha"]),
        show(row["execution"]), row["wait"] or show(row["decision"]), show(row["total_usage"]["tokens"]),
        show(row["total_usage"]["duration_s"]), ",".join(row["gaps"]) or "-", effect))
    for attempt in row.get("attempts", ()):
        print("  attempt=%d %s tokens=%s" % (attempt["attempt_index"],
              "interrupted" if attempt.get("interrupted") else "retry=FAIL", show(attempt["usage"].get("tokens"))))
    if row.get("attempt_index") is not None:
        print("  attempt=%d final=%s tokens=%s" % (row["attempt_index"], row["execution"], show(row["usage"]["tokens"])))
for role, g in roles.items():
    print("%s dispatches=%d repeat_dispatches=%d tokens=%s repeat_tokens=%s unrecorded=%d waits=%d wait_tokens=%s outcomes=%s" % (
        role, g["dispatches"], g["repeat_dispatches"], show(g["tokens"]), show(g["repeat_tokens"]),
        g["unrecorded"], g["waits"], show(g["wait_tokens"]), json.dumps(g["outcomes"])))
if not dispatch:
    print("run_end: " + (json.dumps(end) if end else "missing"))
print("coverage: " + json.dumps(coverage))
' "$SCRIPT_DIR" "$@"
fi

if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
else
  echo "talos: pipeline-cfg-cache.sh missing; reinstall Talos" >&2
  exit 1
fi

# _talos_state_dir (#517): the one canonical resolver behind
# _events_log_path. Hard dependency, the same fail-closed pattern as
# pipeline-cfg-cache.sh above.
if [ -f "$SCRIPT_DIR/pipeline-paths.sh" ]; then
  . "$SCRIPT_DIR/pipeline-paths.sh"
else
  echo "talos: pipeline-paths.sh missing; reinstall Talos" >&2
  exit 1
fi

# _events_log_path, the resolver of events.path, is pipeline-paths.sh's
# (sourced above): the same one pipeline-hooks.sh writes through.

cmd_path() {
  local log_path
  log_path="$(_events_log_path)"
  if [ -z "$log_path" ]; then
    echo "pipeline-events: could not resolve the events log path (not a git repo?)" >&2
    return 1
  fi
  printf '%s\n' "$log_path"
}

# cmd_list ISSUE ROLE EVENT LAST JSON_MODE
cmd_list() {
  local issue="$1" role="$2" event="$3" last="$4" json_mode="$5"
  local log_path
  log_path="$(_events_log_path)" || {
    echo "pipeline-events: could not resolve the events log path (not a git repo?)" >&2
    return 1
  }
  if [ ! -f "$log_path" ]; then
    return 0
  fi

  python3 -I - "$log_path" "$issue" "$role" "$event" "$last" "$json_mode" "$SCRIPT_DIR" <<'PYEOF'
import json
import sys

log_path, issue, role, event, last, json_mode, scripts_dir = sys.argv[1:8]
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, scripts_dir)
import talos_events

stats = {}
records = [rec for rec in talos_events.read_events(
    log_path, issue=issue or None, kinds=(event,) if event else None, stats=stats)
    if not role or rec.get("role") == role]
skipped = stats["skipped"]

if last:
    try:
        n = int(last)
        if n > 0:
            records = records[-n:]
    except ValueError:
        pass

for rec in records:
    if json_mode == "1":
        print(json.dumps(rec))
    else:
        summary = (rec.get("summary") or "")[:80]

        def _s(v):
            return "" if v is None else str(v)

        print("\t".join(_s(x) for x in [
            rec.get("ts"),
            rec.get("event"),
            rec.get("role"),
            rec.get("issue"),
            rec.get("pr"),
            rec.get("verdict"),
            summary,
        ]))

if skipped:
    print(f"pipeline-events: skipped {skipped} malformed line(s)", file=sys.stderr)
PYEOF
}

# _budget_json ISSUE -- the `pipeline-budget.sh check --issue ISSUE --json`
# object, or nothing (#383). The guard being off, a missing script, a crash
# and the exit code (1 = exceeded) all read as "no answer": the caller shows
# no budget, and a budget problem never fails a spend report. The budget
# script reads `cost --json` and `list --json`, never --markdown or --line,
# so this cannot recurse.
_budget_json() {
  local out
  [ -f "$SCRIPT_DIR/pipeline-budget.sh" ] || return 0
  out="$(bash "$SCRIPT_DIR/pipeline-budget.sh" check --issue "$1" --json 2>/dev/null)" || true
  printf '%s' "$out"
}

# cmd_cost ISSUE JSON_MODE -- per-(issue, role) cost summary (#202, #258,
# #259): sums tokens, tool_uses, duration_s and counts events, treating a
# null numeric field as 0 for the sum but tallying it separately in the
# unrecorded column (a group where every event is unrecorded is still
# visible as "no data", not a real zero -- e.g. adapter-path runs that
# record duration only, per #202, or a non-worktree-spawned stage whose
# harness never reports usage, per #259). The "restamp" column (#258)
# separately counts events whose verdict is RESTAMP_PASS or RESTAMP_FAIL --
# a cheap delta re-review of a PR the same role already approved (see
# skills/pipeline/SKILL.md's re-stamp dispatch) -- so a group's re-stamp
# cost is visible next to its full-stage cost instead of being folded into
# the same "events"/"tokens" totals with no way to tell them apart.
# PR (#380) keeps only events whose pr matches; "" means every event.
# MODE (#383) is "" (table / --json), "markdown" (the PR spend comment body:
# the table covers every event of ISSUE, PR only scopes the `This PR` line) or
# "summary" (the multi-issue run report over the comma-separated ISSUES). Both
# render through scripts/pipeline-spend-format.py, imported lazily.
cmd_cost() {
  local issue="$1" json_mode="$2" pr="${3:-}" mode="${4:-}" issues="${5:-}"
  local log_path budget="" header="" warn_at="0.8"
  log_path="$(_events_log_path)" || {
    echo "pipeline-events: could not resolve the events log path (not a git repo?)" >&2
    return 1
  }
  # No log: nothing to print, except the run report, which still says so and
  # still ends with its session line (#604).
  if [ ! -f "$log_path" ] && [ "$mode" != "summary" ]; then
    return 0
  fi
  if [ "$mode" = "markdown" ]; then
    budget="$(_budget_json "$issue")"
    # The spend report adds a header line only when comments.header is set.
    # The table's default (the `**Agent:** {role} (talos)` stage-comment
    # template) is NOT wanted here, so the unset case passes its own empty
    # fallback on purpose: the one call that keeps an explicit default (#440).
    header="$(cfg comments.header "$header")"
    warn_at="$(cfg limits.warn_at)"
  fi

  # -I: no cwd, PYTHONPATH or user site on sys.path, so a file planted in the
  # target repo (json.py) is never imported. -B: the lazily imported format
  # module leaves no __pycache__ in the install.
  python3 -I -B - "$log_path" "$issue" "$json_mode" "$pr" "$mode" "$issues" "$budget" "$header" "$warn_at" "$SCRIPT_DIR" <<'PYEOF'
import json
import math
import os
import sys

log_path, issue, json_mode, pr, mode, issues, budget_json, header, warn_at, scripts_dir = sys.argv[1:11]
report = mode in ("markdown", "summary")
issue_set = set(issues.split(",")) if issues else set()

_MAX = sys.float_info.max

# A figure that is not a finite non-negative number (a string, bool, negative,
# Infinity or NaN) is unrecorded: it must neither crash the sums nor reach
# --json as a bare NaN/Infinity (#393). Values stay as recorded.
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, scripts_dir)
import talos_events
_number = talos_events.number

def _add(a, b):
    """a + b, clamped to the largest float when the sum overflows: two valid
    1e308 values must not make --json print Infinity, and an int too big for a
    float must not crash the sum with an OverflowError (#383)."""
    try:
        s = a + b
    except OverflowError:
        return _MAX
    if isinstance(s, float) and not math.isfinite(s):
        return _MAX
    return s

def matches(rec):
    if mode == "summary":
        return str(rec.get("issue")) in issue_set
    if issue and str(rec.get("issue")) != issue:
        return False
    # markdown scopes only its `This PR` line to --pr, never the table
    if pr and mode != "markdown" and (rec.get("pr") is None or str(rec.get("pr")) != pr):
        return False
    return True

# #604: the usage split. A sum starts as None and stays None until an event
# carries the field ("unrecorded", never 0); cache_unrecorded counts the events
# with no valid cache_read_tokens.
SPLIT = ("input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens")

def _add_some(a, b):
    """a + b where None is "nothing recorded yet": None only when both are."""
    if b is None:
        return a
    return _add(a or 0, b)

# #616: what paid for a stage, the plan's monthly API credits or the plan login.
# A pool's figures are plain sums over the group's events of that pool (a missing
# figure counts 0); pool_unrecorded counts the events with no valid pool. The
# five fields are reported only when an event in scope carries a pool.
POOLS = ("api", "plan")
POOL_FIELDS = ("api_tokens", "api_cache_read_tokens", "plan_tokens", "plan_cache_read_tokens", "pool_unrecorded")

def _new_group():
    g = {"events": 0, "tokens": 0, "tool_uses": 0, "duration_s": 0, "unrecorded": 0, "restamp": 0}
    g.update(dict.fromkeys(SPLIT), cache_unrecorded=0)
    g.update(dict.fromkeys(POOL_FIELDS, 0), ci_runs=0)
    return g

groups = {}
order = []
# #532: `done`'s usage-less verdict event is the same run as its stage_complete.
fold = talos_events.DoneFold()
events = []   # (issue, pr, role, tokens or None, model, cache write, cache read, pool or None, effort) -- report modes only
# #1352: the sampled scorer events, read apart from the cost rows: one
# (stage_profile, score) pair each, for the `Scores:` lines of --summary. They
# are not stage runs, so they never make a cost row.
scores = []
have_ci_runs = False
have_pool = False
stats = {}
# a missing log reads as an empty one (only --summary reaches here without a file:
# it reports no events)
for rec in talos_events.read_events(log_path, stats=stats):
    # not a finished stage; a scorer is read below.
    if rec.get("event") != "scorer" and rec.get("event") in talos_events.NOT_STAGE_RUNS:
        continue
    if not matches(rec):
        continue
    # A scorer (#1352) is an advisory judge of a stage, not a stage run: its
    # profile and score go to the Scores lines, never to the cost rows. It is
    # collected only in scope, so --issue A never averages B's scores.
    if rec.get("event") == "scorer":
        _sp = rec.get("stage_profile")
        _sc = talos_events.number(rec.get("score"))
        if _sc is not None and 0 <= _sc <= 1:
            scores.append((_sp if isinstance(_sp, str) and _sp else "none", _sc))
        continue
    key = (rec.get("issue"), rec.get("role"))
    if fold.folds(rec):
        # the run is already counted; only its verdict adds a re-stamp
        if rec.get("verdict") in ("RESTAMP_PASS", "RESTAMP_FAIL"):
            groups[key]["restamp"] += 1
        continue
    if key not in groups:
        groups[key] = _new_group()
        order.append(key)
    g = groups[key]
    g["events"] += 1
    tokens = _number(rec.get("tokens"))
    g["tokens"] = _add(g["tokens"], tokens or 0)
    g["tool_uses"] = _add(g["tool_uses"], _number(rec.get("tool_uses")) or 0)
    g["duration_s"] = _add(g["duration_s"], _number(rec.get("duration_s")) or 0)
    if tokens is None:
        g["unrecorded"] += 1
    if rec.get("verdict") in ("RESTAMP_PASS", "RESTAMP_FAIL"):
        g["restamp"] += 1
    split = [_number(rec.get(field)) for field in SPLIT]
    for field, n in zip(SPLIT, split):
        g[field] = _add_some(g[field], n)
    if split[3] is None:
        g["cache_unrecorded"] += 1
    pool = rec.get("pool")
    if isinstance(pool, str) and pool in POOLS:
        have_pool = True
        g[pool + "_tokens"] = _add(g[pool + "_tokens"], tokens or 0)
        g[pool + "_cache_read_tokens"] = _add(g[pool + "_cache_read_tokens"], split[3] or 0)
    else:
        pool = None
        g["pool_unrecorded"] += 1
    ci_runs = rec.get("ci_runs")
    if type(ci_runs) is int and ci_runs >= 0:
        have_ci_runs = True
        g["ci_runs"] += ci_runs
    if report:
        events.append((rec.get("issue"), rec.get("pr"), rec.get("role"), tokens, rec.get("model"), split[2], split[3], pool,
                       rec.get("effort")))
skipped = stats["skipped"]

order.sort(key=lambda k: (str(k[0]), str(k[1])))

def _drop_unused(g):
    """Leave out the fields no event in scope carried, so such a log prints as before."""
    if not have_ci_runs:
        g.pop("ci_runs")
    if not have_pool:
        for field in POOL_FIELDS:
            g.pop(field)

rows = []
total = _new_group()
for key in order:
    g = groups[key]
    _drop_unused(g)
    rows.append({"issue": key[0], "role": key[1], **g})
    for field in g:
        # orchestrator rows (spend-guard blocks, failovers) are not stage
        # runs, so they never count as unrecorded, like in --markdown (#450)
        if field in ("unrecorded", "cache_unrecorded", "pool_unrecorded") and key[1] == "orchestrator":
            continue
        total[field] = _add_some(total[field], g[field])

_drop_unused(total)

def load_format():
    """The shared formatter module, imported by explicit path; None (and one
    stderr note) when it is missing or broken: these verbs feed notifications
    and a PR comment, so they print nothing rather than fail."""
    import importlib
    sys.path.insert(0, scripts_dir)
    try:
        return importlib.import_module("pipeline-spend-format")
    except Exception as e:
        print("pipeline-events: pipeline-spend-format.py unavailable (%s); no spend report" % type(e).__name__, file=sys.stderr)
        return None

def cache_of(evs):
    """(cache read, cache write, cache-unrecorded count) over report events: a
    sum is None when no event carries the figure (#604)."""
    read = write = None
    for e in evs:
        write, read = _add_some(write, e[5]), _add_some(read, e[6])
    return read, write, sum(1 for e in evs if e[6] is None)

def pools_line(fmt, evs):
    """The `Pools:` line over report events (#616): each pool's tokens and
    cache reads, and how many runs carry no pool. None when none carries one."""
    if not any(e[7] for e in evs):
        return None
    figures = []
    for pool in POOLS:
        for i in (3, 6):
            n = 0
            for e in evs:
                if e[7] == pool:
                    n = _add(n, e[i] or 0)
            figures.append(n)
    return fmt.fmt_pools(*figures, sum(1 for e in evs if e[7] is None))

def render_markdown(fmt):
    stage_events = [e for e in events if e[2] != "orchestrator"]
    if not stage_events:
        return
    stage_rows = [r for r in rows if r["role"] != "orchestrator"]
    models, efforts = {}, {}
    for e in stage_events:
        models.setdefault(e[2], []).append(e[4])
        efforts.setdefault(e[2], []).append(e[8])
    tot = {"events": 0, "tokens": 0, "tool_uses": 0, "duration_s": 0, "unrecorded": 0, "restamp": 0,
           "cache_write_tokens": None, "cache_read_tokens": None, "cache_unrecorded": 0}
    for r in stage_rows:
        for field in tot:
            tot[field] = _add_some(tot[field], r[field])

    def cells(*c):
        return "| " + " | ".join(str(x) for x in c) + " |"

    out = []
    if header:
        out += [header.replace("{role}", "orchestrator"), ""]
    out += ["### Token spend — #%s" % issue, "",
            cells("stage", "model", "runs", "tokens", "cache write", "cache read", "tool uses", "duration",
                  "re-stamps", "unrecorded"),
            "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|"]
    def tokens(v):
        return fmt.fmt_num(fmt.as_count(v))

    def row_tokens(r):
        # a row of runs that all reported no usage is "unrecorded", not 0
        return "unrecorded" if r["unrecorded"] == r["events"] else tokens(r["tokens"])

    def cache(r):
        """The cache write and cache read cells of a row (#604)."""
        return [fmt.fmt_cache_cell(r[f], r["cache_unrecorded"], r["events"])
                for f in ("cache_write_tokens", "cache_read_tokens")]

    def duration(v):
        return fmt.fmt_dur(fmt.as_count(v))

    def model_cell(role):
        """The models of a row's runs, then the efforts they recorded (#1132)."""
        parts = [fmt.model_summary(models[role]), fmt.effort_summary(efforts[role])]
        return " · ".join(p for p in parts if p)

    # role and model come from the log: shown as code, never rendered.
    for r in stage_rows:
        out.append(cells(fmt.md_code(r["role"]), fmt.md_code(model_cell(r["role"])), r["events"],
                         row_tokens(r), *cache(r), r["tool_uses"], duration(r["duration_s"]), r["restamp"],
                         r["unrecorded"]))
    out.append(cells("TOTAL", "", tot["events"], tokens(tot["tokens"]), *cache(tot), tot["tool_uses"],
                     duration(tot["duration_s"]), tot["restamp"], tot["unrecorded"]))
    if pr:
        in_pr = [e for e in stage_events if e[1] is not None and str(e[1]) == pr]
        pr_tokens, pr_unrecorded = 0, 0
        for e in in_pr:
            if e[3] is None:
                pr_unrecorded += 1
            else:
                pr_tokens = _add(pr_tokens, e[3])
        if not in_pr:
            text = "no events recorded"
        elif pr_unrecorded == len(in_pr):
            text = "unrecorded"
        else:
            text = "%s (%d tokens, cache reads not included)" % (tokens(pr_tokens), fmt.as_count(pr_tokens))
            if pr_unrecorded:
                text += " (+%d unrecorded)" % pr_unrecorded
            text += " · " + fmt.fmt_cache(*cache_of(in_pr))
        out += ["", "This PR (#%s): %s" % (pr, text)]
    pools = pools_line(fmt, stage_events)
    if pools:
        out += ["", pools]
    budget_line = fmt.fmt_budget(fmt.parse_budget(budget_json), warn_at)
    if budget_line:
        out += ["", budget_line]
    out += ["", "Tokens as reported by the harness: `tokens` and TOTAL are fresh input + output + cache write, "
                "cache reads not included (they are the `cache read` column); no dollar cost; "
                "unrecorded = runs with no usage reported (adapter and pi paths)",
            "", "Orchestrator lifecycle rows (such as spend-guard blocks) are not counted in the rows or the total."]
    print("\n".join(out))

def render_summary(fmt):
    # #604: the report always ends with the orchestrating session's own usage,
    # read from the transcript TALOS_TRANSCRIPT_PATH names (or "not available").
    session = fmt.fmt_session(os.environ.get("TALOS_TRANSCRIPT_PATH"))
    stage_events = [e for e in events if e[2] != "orchestrator"]
    if not stage_events:
        print("no events recorded for this run\n" + session)
        return
    def safe(v):
        """A log value as one short token for a report line."""
        return fmt.strip_controls(str(v))[:20]

    # one row per (issue, PR), a pre-PR row per issue for the null-pr events
    rows_by = {}
    row_order = []
    for e in stage_events:
        iss, p, role, tokens, model = e[:5]
        k = (safe(iss), None if p is None else safe(p))
        if k not in rows_by:
            rows_by[k] = {"tokens": 0, "unrecorded": 0, "models": {}, "events": []}
            row_order.append(k)
        r = rows_by[k]
        r["events"].append(e)
        if tokens is None:
            r["unrecorded"] += 1
        else:
            r["tokens"] = _add(r["tokens"], tokens)
        # the role comes from the log: cut to 20 chars, then reduced to [A-Za-z0-9_-]
        r["models"].setdefault(fmt.role_abbrev(safe(role)), []).append(model)

    def num_key(s):
        return (0, int(s)) if (s or "").isdigit() else (1, 0)

    # issue ascending, its PR rows in PR order, its pre-PR row last
    row_order.sort(key=lambda k: (num_key(k[0]), k[0], k[1] is None, num_key(k[1]), k[1] or ""))

    def count_text(v):
        return fmt.fmt_num(fmt.as_count(v))

    per_issue = {}
    grand, grand_unrecorded = 0, 0
    for k in row_order:
        r = rows_by[k]
        per_issue[k[0]] = _add(per_issue.get(k[0], 0), r["tokens"])
        grand = _add(grand, r["tokens"])
        grand_unrecorded += r["unrecorded"]

    # 6 fixed lines (title, column header, Top PRs, Per issue, Total, the
    # session line) leave 14 for rows, 13 with a Pools line (#616); past that
    # the smallest rows fold into one.
    pools = pools_line(fmt, stage_events)
    cap = 13 if pools else 14
    shown = row_order
    folded = ""
    if len(row_order) > cap:
        by_size = sorted(row_order, key=lambda k: -rows_by[k]["tokens"])  # stable
        keep = set(by_size[:cap - 1])
        rest = [k for k in row_order if k not in keep]
        shown = [k for k in row_order if k in keep]
        rest_tokens, rest_unrecorded = 0, 0
        for k in rest:
            rest_tokens = _add(rest_tokens, rows_by[k]["tokens"])
            rest_unrecorded += rows_by[k]["unrecorded"]
        folded = "+%d more rows: %s" % (len(rest), count_text(rest_tokens))
        if rest_unrecorded:
            folded += " (+%d unrecorded)" % rest_unrecorded

    def stage_models(by_role):
        """One cell: each stage and the models it ran with, first-seen order;
        past 8 stages the rest fold into `+K more`."""
        parts = ["%s %s" % (role, fmt.model_summary(ms)) for role, ms in by_role.items()]
        if len(parts) > 8:
            parts = parts[:8] + ["+%d more" % (len(parts) - 8)]
        return " · ".join(parts)

    def cache_cells(evs):
        read, write, k = cache_of(evs)
        return fmt.fmt_cache_cell(write, k, len(evs)), fmt.fmt_cache_cell(read, k, len(evs))

    table = [("issue", "PR", "tokens", "cache write", "cache read", "unrecorded", "stage models")]
    for k in shown:
        r = rows_by[k]
        table.append(("#" + k[0], "pre-PR" if k[1] is None else "#" + k[1], count_text(r["tokens"]),
                      *cache_cells(r["events"]), str(r["unrecorded"]), stage_models(r["models"])))
    widths = [max(len(t[i]) for t in table) for i in range(6)]
    lines = ["Token spend — run summary"]
    for t in table:
        lines.append(("  ".join(t[i].ljust(widths[i]) for i in range(6)) + "  " + t[6]).rstrip())
    if folded:
        lines.append(folded)
    pr_rows = sorted((k for k in row_order if k[1] is not None), key=lambda k: -rows_by[k]["tokens"])
    lines.append("Top PRs: " + (", ".join("#%s %s" % (k[1], count_text(rows_by[k]["tokens"])) for k in pr_rows[:3]) or "none"))
    lines.append("Per issue: " + ", ".join("#%s %s" % (i, count_text(v)) for i, v in per_issue.items()))
    total_line = "Total: " + count_text(grand)
    if grand_unrecorded:
        total_line += " (+%d unrecorded)" % grand_unrecorded
    lines.append(total_line + " (cache reads not included) · " + fmt.fmt_cache(*cache_of(stage_events)))
    if pools:
        lines.append(pools)
    # #1352: the mean judge score per stage profile, after Total (and Pools)
    # and before the session line. No scorer event: no line, exactly as before.
    if scores:
        per = {}
        for _sp, _sc in scores:
            t, n = per.get(_sp, (0.0, 0))
            per[_sp] = (t + _sc, n + 1)
        for _sp in sorted(per):
            t, n = per[_sp]
            lines.append("Scores: %s avg=%.2f n=%d" % (_sp, t / n, n))
    lines.append(session)
    print("\n".join(lines))

if report:
    fmt = load_format()
    if fmt is not None:
        sys.stdout.reconfigure(encoding="utf-8")
        (render_markdown if mode == "markdown" else render_summary)(fmt)
elif json_mode == "1":
    print(json.dumps({"rows": rows, "total": total}))
else:
    def _s(v):
        return "" if v is None else str(v)

    def _split(row):
        """The #604 columns: a sum no event carries prints `unrecorded`."""
        return ["unrecorded" if row[f] is None else row[f] for f in SPLIT] + [row["cache_unrecorded"]]

    extra = (list(POOL_FIELDS) if have_pool else []) + (["ci_runs"] if have_ci_runs else [])
    print("	".join(["issue", "role", "events", "tokens", "tool_uses", "duration_s", "unrecorded", "restamp"]
                    + list(SPLIT) + ["cache_unrecorded"] + extra))
    for row in rows:
        print("	".join(_s(x) for x in [
            row["issue"], row["role"], row["events"], row["tokens"],
            row["tool_uses"], row["duration_s"], row["unrecorded"], row["restamp"],
        ] + _split(row) + [row[f] for f in extra]))
    print("	".join(_s(x) for x in [
        "TOTAL", "", total["events"], total["tokens"],
        total["tool_uses"], total["duration_s"], total["unrecorded"], total["restamp"],
    ] + _split(total) + [total[f] for f in extra]))

if skipped:
    print(f"pipeline-events: skipped {skipped} malformed line(s)", file=sys.stderr)
PYEOF
}

# cmd_cost_line ISSUE PR -- one summary line (#380): the newest
# non-orchestrator event in scope (last in file order, since ts has only
# second resolution) plus the scope's total and per-role breakdown. See the
# file header for the exact shape. Prints nothing when the log is missing or
# no event is in scope.
cmd_cost_line() {
  local issue="$1" pr="$2"
  local log_path
  log_path="$(_events_log_path)" || {
    echo "pipeline-events: could not resolve the events log path (not a git repo?)" >&2
    return 1
  }
  if [ ! -f "$log_path" ]; then
    return 0
  fi

  # The budget verdict (#383) adds ` · budget 82% of 4M` at warn / exceeded,
  # nothing otherwise; only called once the log exists.
  local budget
  budget="$(_budget_json "$issue")"

  local src
  IFS= read -r -d '' src <<'PYEOF' || true

log_path, issue, pr = sys.argv[1:4]
sys.stdout.reconfigure(encoding="utf-8")
suffix = fmt_budget_suffix(parse_budget(sys.argv[5]))

newest = None
recorded = {}
unrecorded = 0
total = 0
# #604: cache reads and writes over the same scope; None until an event has one
cache_read = cache_write = None
cache_unrecorded = 0
import talos_events  # sys.path already holds the scripts dir (above)
stats = {}
for rec in talos_events.read_events(log_path, issue=issue, stats=stats):
    if pr and (rec.get("pr") is None or str(rec.get("pr")) != pr):
        continue
    if rec.get("role") == "orchestrator":
        continue
    newest = rec
    tokens = as_count(rec.get("tokens"))
    if tokens is None:
        unrecorded += 1
    else:
        total += tokens
        label = role_label(rec.get("role"))
        recorded[label] = recorded.get(label, 0) + tokens
    read, write = as_count(rec.get("cache_read_tokens")), as_count(rec.get("cache_write_tokens"))
    if read is None:
        cache_unrecorded += 1
    else:
        cache_read = (cache_read or 0) + read
    if write is not None:
        cache_write = (cache_write or 0) + write

skipped = stats["skipped"]
if skipped:
    print(f"pipeline-events: skipped {skipped} malformed line(s)", file=sys.stderr)
if newest is None:
    sys.exit(0)

# The cache segment sits between the breakdown and the budget suffix; both
# count toward the 200 and neither is ever cut (the breakdown is).
suffix = " · " + fmt_cache(cache_read, cache_write, cache_unrecorded, totals=True) + suffix
MAX_LEN = 200 - len(suffix)

parts = []
tokens = as_count(newest.get("tokens"))
parts.append("tokens unrecorded" if tokens is None else "%s tokens" % fmt_num(tokens))
tools = as_count(newest.get("tool_uses"))
if tools is not None:
    parts.append("%d tools" % tools)
dur = as_count(newest.get("duration_s"))
if dur is not None:
    parts.append(fmt_dur(dur))

head = "talos: #%s %s done — %s · %s total" % (
    pr or issue, role_label(newest.get("role")), ", ".join(parts),
    "PR" if pr else "issue")

if not recorded:
    print(head + " unrecorded" + suffix)
    sys.exit(0)

head += " " + fmt_num(total)
if unrecorded:
    head += " (+%d unrecorded)" % unrecorded
ordered = sorted(recorded.items(), key=lambda kv: -kv[1])  # stable: ties keep first-seen order
entries = ["%s %s" % (role_abbrev(r), fmt_num(n)) for r, n in ordered]
out = head + " (" + ", ".join(entries) + ")"
if len(out) > MAX_LEN:
    keep = len(entries)
    while keep > 0 and len(head + " (" + ", ".join(entries[:keep]) + ", …)") > MAX_LEN:
        keep -= 1
    out = head + " (" + "".join(e + ", " for e in entries[:keep]) + "…)"
    if len(out) > MAX_LEN:  # only a pathological role name gets here
        out = out[:MAX_LEN - 1] + "…"
print(out + suffix)
PYEOF

  # The formatters live in pipeline-spend-format.py next to this script,
  # imported lazily by explicit path (-I ignores PYTHONPATH and the script
  # dir; -B writes no __pycache__ into the install). A missing or broken
  # module prints one note and exits 0 with nothing on stdout: this verb
  # feeds notifications and must never fail one.
  python3 -I -B -c "import importlib, json, sys
sys.path.insert(0, sys.argv[4])
try:
    _m = importlib.import_module('pipeline-spend-format')
    fmt_num, fmt_dur, role_label, role_abbrev, as_count, parse_budget, fmt_budget_suffix, fmt_cache = (
        _m.fmt_num, _m.fmt_dur, _m.role_label, _m.role_abbrev, _m.as_count,
        _m.parse_budget, _m.fmt_budget_suffix, _m.fmt_cache)
except Exception as e:
    print('pipeline-events: pipeline-spend-format.py unavailable (%s); no spend line' % type(e).__name__, file=sys.stderr)
    sys.exit(0)
$src" "$log_path" "$issue" "$pr" "$SCRIPT_DIR" "$budget"
}

# cmd_scoreboard REPO SINCE JSON_MODE -- the events log summarised per repo and
# per ISO week (#799): merged runs, how many were hands-free, fix rounds and
# tokens per merged PR, run ends by reason, finding outcomes per stage, and the
# reverts and fix-forwards of the merged PRs (#800: the only provider reads, made
# here and nowhere else). The reading rules are in docs/reference.md ("The events
# log").
cmd_scoreboard() {
  local repo="$1" since="$2" json_mode="$3"
  local log_path
  log_path="$(_events_log_path)" || {
    echo "pipeline-events: could not resolve the events log path (not a git repo?)" >&2
    return 1
  }

  python3 -I - "$log_path" "$repo" "$since" "$json_mode" "$SCRIPT_DIR/pipeline-vcs.sh" "$SCRIPT_DIR" <<'PYEOF'
import datetime
import json
import subprocess
import sys

log_path, repo_filter, since, json_mode, vcs_script, scripts_dir = sys.argv[1:7]
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, scripts_dir)
import talos_events
from talos_events import tokens_of  # the event's tokens as a finite non-negative number, or None

# a missing or unreadable log reads as an empty one
stats = {}
records = list(talos_events.read_events(log_path, stats=stats))
skipped = stats["skipped"]


key = talos_events.text_key
label = talos_events.label


def day_of(rec):
    ts = rec.get("ts")
    if not isinstance(ts, str):
        return None
    try:
        return datetime.date.fromisoformat(ts[:10])
    except ValueError:
        return None


def week_of(day):
    iso = day.isocalendar()
    return "%04d-W%02d" % (iso[0], iso[1])


# Lookups over the whole log, never filtered by --since or --repo.
issue_repo = {}       # issue -> repo of the first event of that issue that has one
hand_noted = set()    # issues with a hand_note anywhere
dev_events = talos_events.developer_runs(records)
pr_tokens = {}        # pr -> [sum, any recorded] over non-orchestrator events
for rec in records:
    issue, pr = key(rec.get("issue")), key(rec.get("pr"))
    r = rec.get("repo")
    if issue is not None and isinstance(r, str) and r and issue not in issue_repo:
        issue_repo[issue] = r
    if rec.get("event") == "hand_note" and issue is not None:
        hand_noted.add(issue)
    if pr is not None and rec.get("role") != "orchestrator":
        acc = pr_tokens.setdefault(pr, [0, False])
        t = tokens_of(rec)
        if t is not None:
            acc[0] += t
            acc[1] = True


def repo_of(rec):
    r = rec.get("repo")
    if isinstance(r, str) and r:
        return r
    return issue_repo.get(key(rec.get("issue")), "-")


since_day = datetime.date.fromisoformat(since) if since else None
rows = {}


def row_for(rec):
    """The (repo, week) row an event counts in, or None when the filters or its ts drop it."""
    day = day_of(rec)
    if day is None or (since_day is not None and day < since_day):
        return None
    repo = repo_of(rec)
    if repo_filter and repo != repo_filter:
        return None
    return row_at(repo, week_of(day))


def row_at(repo, week):
    return rows.setdefault((repo, week), {
        "merged": 0, "hands_free": 0, "fix_rounds": 0, "tokens": 0,
        "tokens_unrecorded": 0, "run_ends": {}, "finding_outcomes": {},
        "reverts": 0, "fix_forwards": 0,
    })


for rec, issue, pr in talos_events.merged_runs(records, lambda r: row_for(r) is not None):
    row = row_for(rec)
    row["merged"] += 1
    if issue not in hand_noted:
        row["hands_free"] += 1
    row["fix_rounds"] += talos_events.fix_rounds(dev_events, pr)
    total, recorded = pr_tokens.get(pr, [0, False])
    row["tokens"] += total
    if not recorded:
        row["tokens_unrecorded"] += 1

for rec in records:
    event = rec.get("event")
    if event == "run_end":
        row = row_for(rec)
        if row is not None:
            reason = label(rec.get("reason"))
            row["run_ends"][reason] = row["run_ends"].get(reason, 0) + 1

for rec in talos_events.finding_views(records):
    row = row_for(rec)
    if row is not None:
        by_stage = row["finding_outcomes"].setdefault(label(rec.get("stage")), {})
        outcome = label(talos_events.finding_state(rec))
        by_stage[outcome] = by_stage.get(outcome, 0) + 1

# Reverts and fix-forwards (#800): the one place a provider is read, and only here
# (never from a normal run). Both count Talos-merged PRs, so a log with no merged
# event reads nothing and both columns are 0.
merged_repo = {}   # pr -> repo of its first merged event
merged_days = []
for rec in records:
    pr = key(rec.get("pr"))
    if rec.get("event") == "merged" and rec.get("role") == "orchestrator" and pr is not None:
        merged_repo.setdefault(pr, repo_of(rec))
        if day_of(rec) is not None:
            merged_days.append(day_of(rec))


def read_vcs(verb, read_since):
    """The verb's JSON list, or None (after one note on stderr) when the read fails."""
    cmd = ["bash", vcs_script, verb] + (["--since", read_since] if read_since else [])
    try:
        p = subprocess.run(cmd, stdin=subprocess.DEVNULL, capture_output=True, text=True)
        if p.returncode != 0:
            raise ValueError("exit %d" % p.returncode)
        data = json.loads(p.stdout)
        if not isinstance(data, list) or not all(isinstance(e, dict) for e in data):
            raise ValueError("not a list of objects")
    except (OSError, ValueError) as e:
        print("pipeline-events: scoreboard: %s failed (%s); that column is unknown" % (verb, e),
              file=sys.stderr)
        return None
    return data


def count_into(first, column):
    for pr, day in first.items():
        repo = merged_repo[pr]
        if (repo_filter and repo != repo_filter) or (since_day is not None and day < since_day):
            continue
        row_at(repo, week_of(day))[column] += 1


unknown = set()
if merged_repo:
    read_since = since or (min(merged_days).isoformat() if merged_days else "")
    commits = read_vcs("list-default-commits", read_since)
    if commits is None:
        unknown.add("reverts")
    else:
        count_into(talos_events.reverted(commits, merged_repo), "reverts")
    regresses = read_vcs("list-regresses", read_since)
    if regresses is None:
        unknown.add("fix_forwards")
    else:
        count_into(talos_events.fixed_forward(regresses, merged_repo), "fix_forwards")


def shown(r, column):
    return None if column in unknown else r[column]


keys = sorted(rows)
if json_mode == "1":
    out = []
    for repo, week in keys:
        r = rows[(repo, week)]
        out.append({
            "repo": repo, "week": week, "merged": r["merged"],
            "hands_free": r["hands_free"], "fix_rounds": r["fix_rounds"],
            "tokens": r["tokens"], "tokens_unrecorded": r["tokens_unrecorded"],
            "run_ends": dict(sorted(r["run_ends"].items())),
            "finding_outcomes": {
                s: dict(sorted(o.items())) for s, o in sorted(r["finding_outcomes"].items())
            },
            "reverts": shown(r, "reverts"), "fix_forwards": shown(r, "fix_forwards"),
        })
    print(json.dumps({"rows": out}))
else:
    def cell(v):
        # a log value never breaks the table: control characters read as spaces
        return "".join(" " if ord(c) < 32 or ord(c) == 127 else c for c in str(v))

    print("\t".join(["repo", "week", "merged", "hands_free", "fix_rounds_per_pr",
                     "tokens_per_pr", "run_ends", "finding_outcomes", "reverts", "fix_forwards"]))
    for repo, week in keys:
        r = rows[(repo, week)]
        n = r["merged"]
        fix = "%.1f" % (r["fix_rounds"] / n) if n else "-"
        tok = "%d" % int(r["tokens"] / n + 0.5) if n else "-"
        run_ends = ",".join("%s:%d" % (k, v) for k, v in sorted(r["run_ends"].items())) or "-"
        findings = ",".join(
            "%s/%s:%d" % (s, o, c)
            for s, outs in sorted(r["finding_outcomes"].items())
            for o, c in sorted(outs.items())
        ) or "-"
        reverts, fix_forwards = ("?" if shown(r, c) is None else r[c] for c in ("reverts", "fix_forwards"))
        print("\t".join(cell(x) for x in [repo, week, n, r["hands_free"], fix, tok, run_ends, findings,
                                          reverts, fix_forwards]))

if skipped:
    print(f"pipeline-events: skipped {skipped} malformed line(s)", file=sys.stderr)
PYEOF
}

# cmd_retro SINCE JSON_MODE AFTER UNTIL MERGES -- where this repository's runs
# lose time (#1403). For pipeline-retro.sh's comparison (#1611): AFTER keeps only
# the events whose full `ts` is later than it, UNTIL those not later than it, and
# MERGES=1 prints this repository's merged runs, oldest first, as a JSON array of
# {"ts", "issue", "pr"} instead of the report.
# Reads the events log and nothing else: no write, no provider call. The counting
# is talos_events', shared with the scoreboard. Nothing from the log is printed
# but counts, issue numbers and names that pass a fixed list or shape.
cmd_retro() {
  local since="$1" json_mode="$2" after="$3" until_ts="$4" merges="$5"
  local log_path
  log_path="$(_events_log_path)" || {
    echo "pipeline-events: could not resolve the events log path (not a git repo?)" >&2
    return 1
  }

  python3 -I -B - "$log_path" "$since" "$json_mode" "$(_talos_repo)" "$SCRIPT_DIR" "$after" "$until_ts" "$merges" <<'PYEOF'
import json
import re
import sys

log_path, since, json_mode, this_repo, scripts_dir, after, until, merges = sys.argv[1:9]
sys.path.insert(0, scripts_dir)
import talos_events
from talos_events import number, text_key

GATES = ("reviewer", "security", "adversarial", "qa")
PASSES = ("APPROVED", "CLEAR", "PASS", "RESTAMP_PASS")
BLOCKS = ("CHANGES", "FINDINGS", "FAIL", "RESTAMP_FAIL")
STAGES = ("validator", "pm", "planner", "designer", "developer", "qa", "reviewer", "security", "docs", "adversarial")
REASON = re.compile(r"[a-z][a-z0-9-]{0,39}")
MODEL = re.compile(r"[A-Za-z0-9._:/\[\]-]{1,64}")
TOP = 5

stats = {}
records = list(talos_events.read_events(log_path, stats=stats))


def repo_name(rec):
    r = rec.get("repo")
    return r.lower() if isinstance(r, str) else ""


# Only this repository's events: a shared events.path can hold others'. An event
# with no repo takes its issue's first one, else counts as this repository's.
if this_repo:
    mine = this_repo.lower()
    issue_repo = {}
    for rec in records:
        if rec.get("issue") is not None and repo_name(rec):
            issue_repo.setdefault(text_key(rec.get("issue")), repo_name(rec))
    records = [r for r in records
               if (repo_name(r) or issue_repo.get(text_key(r.get("issue")), mine)) == mine]


def in_window(rec):
    ts = rec.get("ts")
    if not isinstance(ts, str):
        return not (since or after or until)
    return (not since or ts[:10] >= since) and (not after or ts > after) and (not until or ts <= until)


def issue_no(v):
    """An issue number from the log, or None: nothing else is ever listed."""
    if isinstance(v, int) and not isinstance(v, bool):
        return v
    return talos_events.digits(v)


def add(by_issue, issue, n):
    issue = issue_no(issue)
    if issue is not None:
        by_issue[issue] = by_issue.get(issue, 0) + n


def figure(value, by_issue=None):
    """A figure and the issues behind it, worst first."""
    by_issue = by_issue or {}
    return {"value": value, "issues": sorted(by_issue, key=lambda i: (-by_issue[i], i))[:TOP]}


if merges == "1":
    runs = [{"ts": rec["ts"], "issue": issue, "pr": pr}
            for rec, issue, pr in talos_events.merged_runs(
                records, lambda r: isinstance(r.get("ts"), str) and in_window(r))]
    print(json.dumps(sorted(runs, key=lambda m: m["ts"])))
    sys.exit(0)

window = [r for r in records if in_window(r)]

# Merged PRs and fix rounds. A PR's developer runs are counted over the whole
# log, as the scoreboard does; with no developer event on any merged PR, the fix
# rounds are unrecorded rather than 0.
dev_runs = talos_events.developer_runs(records)
merged, rounds, by_merged, by_rounds, any_dev = 0, 0, {}, {}, False
for rec, issue, pr in talos_events.merged_runs(records, in_window):
    n = talos_events.fix_rounds(dev_runs, pr)
    merged += 1
    rounds += n
    any_dev = any_dev or pr in dev_runs
    add(by_merged, issue, n)
    if n:
        add(by_rounds, issue, n)

# Gates: `done`'s <role> events that carry a pass or a block verdict. BLOCKED
# (the gate could not review) is neither. An issue's first verdict is read over
# the whole log, so a --since cut never turns a later pass into a first pass;
# the rate is over the issues whose first verdict is inside the window.
verdicts = {g: [] for g in GATES}
firsts = {g: {} for g in GATES}
for rec in records:
    role = rec.get("role")
    if role in GATES and rec.get("event") == role and rec.get("verdict") in PASSES + BLOCKS:
        # A wait has a real token cost, but is neither a review nor a defect.
        # Older events only carry the marker in the verdict line.
        if role == "qa" and rec["verdict"] == "FAIL":
            summary = rec.get("summary")
            if rec.get("reason") == "ci-pending" or (
                    isinstance(summary, str) and re.match(r"^\s*FAIL:\s+ci-pending(?:\s|$)", summary)):
                continue
        issue, blocked, inside = issue_no(rec.get("issue")), rec.get("verdict") in BLOCKS, in_window(rec)
        if issue is not None:
            firsts[role].setdefault(issue, (blocked, inside))
        if inside:
            verdicts[role].append((issue, blocked))


def gate(seen, first):
    if not seen:
        return {k: figure(None) for k in ("reviews", "blocks", "first_pass_rate")}
    reviews, blocks = {}, {}
    for issue, blocked in seen:
        add(reviews, issue, 1)
        if blocked:
            add(blocks, issue, 1)
    started = {i: blocked for i, (blocked, inside) in first.items() if inside}
    lost = {i: blocks[i] for i, blocked in started.items() if blocked}
    rate = round((len(started) - len(lost)) / len(started), 4) if started else None
    return {"reviews": figure(len(seen), reviews),
            "blocks": figure(sum(1 for _, b in seen if b), blocks),
            "first_pass_rate": figure(rate, lost)}


# Stop reasons, one per run_end.
reasons = {}
for rec in window:
    if rec.get("event") != "run_end":
        continue
    reason = talos_events.label(rec.get("reason"))
    reason = reason if REASON.fullmatch(reason) else "other"
    entry = reasons.setdefault(reason, [0, {}])
    entry[0] += 1
    add(entry[1], rec.get("issue"), 1)

# Tokens and duration per stage and model, over the stage runs.
fold = talos_events.DoneFold()
stages = {}
for rec in records:
    if rec.get("event") in talos_events.NOT_STAGE_RUNS or rec.get("role") == "orchestrator":
        continue
    # the fold sees every run, so a --since cut never splits a pair
    if fold.folds(rec) or not in_window(rec):
        continue
    role, model = rec.get("role"), rec.get("model")
    stage = role if role in STAGES else "other"
    if model == "":
        model = None
    elif model is not None and not (isinstance(model, str) and MODEL.fullmatch(model)):
        model = "other"
    group = stages.setdefault((stage, model), {"tokens": [None, {}], "duration_s": [None, {}]})
    for field, total in group.items():
        n = number(rec.get(field))
        if n is not None:
            total[0] = (total[0] or 0) + n
            add(total[1], rec.get("issue"), n)

# Blocking findings by cause (#1555): every finding_outcome inside the window whose
# cause is on the fixed list, talos_events.FINDING_CAUSES; any other cause (none,
# null, a hand edit) is skipped.
CAUSES = talos_events.FINDING_CAUSES
causes = {}
for rec in talos_events.finding_views(window):
    cause = rec.get("cause")
    if isinstance(cause, str) and cause in CAUSES:
        entry = causes.setdefault(cause, [0, {}])
        entry[0] += 1
        add(entry[1], rec.get("issue"), 1)

# most tokens first
order = sorted(stages, key=lambda k: (-(stages[k]["tokens"][0] or 0), k[0], k[1] or ""))
report = {
    "since": since or None,
    "events": len(window),
    "skipped_lines": stats["skipped"],
    "merged": figure(merged or None, by_merged),
    "fix_rounds_per_merged_pr": figure(round(rounds / merged, 4) if any_dev else None, by_rounds),
    "gates": {g: gate(verdicts[g], firsts[g]) for g in GATES},
    "stop_reasons": [{"reason": r, "count": c, "issues": figure(c, i)["issues"]}
                     for r, (c, i) in sorted(reasons.items(), key=lambda kv: (-kv[1][0], kv[0]))] or None,
    "stages": [{"stage": s, "model": m,
                **{field: figure(*total) for field, total in stages[(s, m)].items()}}
               for s, m in order] or None,
    "finding_causes": [{"cause": c, "count": n, "issues": figure(n, i)["issues"]}
                       for c, (n, i) in sorted(causes.items(), key=lambda kv: (-kv[1][0], kv[0]))] or None,
}

if json_mode == "1":
    print(json.dumps(report))
    sys.exit(0)


def shown(value, form="%d"):
    return "unrecorded" if value is None else form % value


def listed(numbers):
    return " ".join("#%d" % i for i in numbers)


def issues(numbers):
    return "  issues: " + listed(numbers) if numbers else ""


def behind(fig):
    return " (%s)" % listed(fig["issues"]) if fig["issues"] else ""


print("Talos retro: %s%s" % (this_repo or "this repository", " since " + since if since else ""))
if stats["skipped"]:
    print("skipped lines: %d" % stats["skipped"])
if not window:
    print("no events recorded" + (" since " + since if since else ""))
    sys.exit(0)
fig = report["merged"]
print("merged PRs: %s%s" % (shown(fig["value"]), issues(fig["issues"])))
fig = report["fix_rounds_per_merged_pr"]
print("fix rounds per merged PR: %s%s" % (shown(fig["value"], "%.1f"), issues(fig["issues"])))
print("gates:")
for name in GATES:
    g = report["gates"][name]
    rate = g["first_pass_rate"]["value"]
    print("  %-11s  reviews %s%s  blocks %s%s  first pass %s%s" % (
        name,
        shown(g["reviews"]["value"]), behind(g["reviews"]),
        shown(g["blocks"]["value"]), behind(g["blocks"]),
        shown(None if rate is None else rate * 100, "%.0f%%"), behind(g["first_pass_rate"])))
print("stop reasons:" if report["stop_reasons"] else "stop reasons: unrecorded")
for r in report["stop_reasons"] or ():
    print("  %s: %d%s" % (r["reason"], r["count"], issues(r["issues"])))
print("stages:" if report["stages"] else "stages: unrecorded")
for s in report["stages"] or ():
    tokens, duration = s["tokens"], s["duration_s"]
    print("  %s  model %s  tokens %s%s  duration %s%s" % (
        s["stage"], s["model"] or "unrecorded",
        shown(tokens["value"]), behind(tokens),
        shown(duration["value"], "%ds"), behind(duration)))
print("finding causes:" if report["finding_causes"] else "finding causes: unrecorded")
for c in report["finding_causes"] or ():
    print("  %s: %d%s" % (c["cause"], c["count"], issues(c["issues"])))
PYEOF
}

# _usage -- the usage text, shared by the unknown-verb and bad-option exits.
_usage() {
  echo "Usage: pipeline-events.sh path" >&2
  echo "       pipeline-events.sh list [--issue N] [--role R] [--event E] [--last K] [--json]" >&2
  echo "       pipeline-events.sh tail [--issue N]" >&2
  echo "       pipeline-events.sh cost [--issue N] [--pr M] [--json]" >&2
  echo "       pipeline-events.sh cost --issue N [--pr M] --line" >&2
  echo "       pipeline-events.sh cost --issue N [--pr M] --markdown" >&2
  echo "       pipeline-events.sh cost --summary --issue A [--issue B ...]" >&2
  echo "       pipeline-events.sh note --issue N [--pr M] --kind <spec-revised|approval-posted|unblocked|relabelled|code-pushed> [--body-file F|-]" >&2
  echo "       pipeline-events.sh scoreboard [--since YYYY-MM-DD] [--repo NAME] [--json]" >&2
  echo "       pipeline-events.sh retro [--since YYYY-MM-DD] [--json]" >&2
  echo "       pipeline-events.sh effectiveness --file F [--commits F] [--regresses F] [--json]" >&2
  echo "       pipeline-events.sh import-usage (--transcript F... | --session-dir D... | --projects-dir D...) [--since DATE] [--repo owner/name] [--dry-run]" >&2
}

# _need_value OPTION ARGC -- exit 2 with usage when a value-taking option is
# the last argument (`shift 2` with one argument left shifts nothing, which
# used to loop forever).
_need_value() {
  if [ "$2" -lt 2 ]; then
    echo "pipeline-events: $1 needs a value" >&2
    _usage
    exit 2
  fi
}

# _need_digits OPTION VALUE -- exit 2 with usage unless VALUE is one or more
# ASCII digits, so a hand-typed or hostile value never reaches a filter or a
# printed line (#393).
_need_digits() {
  case "$2" in
    ''|*[!0123456789]*)
      echo "pipeline-events: $1 must be digits only" >&2
      _usage
      exit 2
      ;;
  esac
}

# _need_date OPTION VALUE -- exit 2 with usage unless VALUE is a real
# YYYY-MM-DD date (#799).
_need_date() {
  case "$2" in
    [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9])
      python3 -I -c 'import datetime, sys; datetime.date.fromisoformat(sys.argv[1])' "$2" 2>/dev/null && return 0
      ;;
  esac
  echo "pipeline-events: $1 must be a YYYY-MM-DD date" >&2
  _usage
  exit 2
}

VERB="${1:-}"
case "$VERB" in
  path)
    cmd_path
    ;;
  list)
    shift
    issue="" role="" event="" last="" json_mode="0"
    while [ $# -gt 0 ]; do
      case "$1" in
        --issue) _need_value "$1" $#; issue="$2"; shift 2 ;;
        --role) _need_value "$1" $#; role="$2"; shift 2 ;;
        --event) _need_value "$1" $#; event="$2"; shift 2 ;;
        --last) _need_value "$1" $#; last="$2"; shift 2 ;;
        --json) json_mode="1"; shift ;;
        *) shift ;;
      esac
    done
    cmd_list "$issue" "$role" "$event" "$last" "$json_mode"
    ;;
  tail)
    shift
    issue=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --issue) _need_value "$1" $#; issue="$2"; shift 2 ;;
        *) shift ;;
      esac
    done
    cmd_list "$issue" "" "" "20" "0"
    ;;
  cost)
    shift
    issue="" pr="" json_mode="0" line_mode="0" md_mode="0" summary_mode="0" issues=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --issue) _need_value "$1" $#; _need_digits "$1" "$2"; issue="$2"; issues="${issues:+$issues,}$2"; shift 2 ;;
        --pr) _need_value "$1" $#; _need_digits "$1" "$2"; pr="$2"; shift 2 ;;
        --json) json_mode="1"; shift ;;
        --line) line_mode="1"; shift ;;
        --markdown) md_mode="1"; shift ;;
        --summary) summary_mode="1"; shift ;;
        *) shift ;;
      esac
    done
    if [ "$((line_mode + md_mode + summary_mode))" -gt 1 ]; then
      echo "pipeline-events: --line, --markdown and --summary are exclusive" >&2
      _usage
      exit 2
    fi
    if [ "$line_mode" = "1" ]; then
      if [ -z "$issue" ]; then
        echo "pipeline-events: --line needs --issue" >&2
        _usage
        exit 2
      fi
      cmd_cost_line "$issue" "$pr"
    elif [ "$md_mode" = "1" ]; then
      if [ -z "$issue" ]; then
        echo "pipeline-events: --markdown needs --issue" >&2
        _usage
        exit 2
      fi
      cmd_cost "$issue" "0" "$pr" markdown
    elif [ "$summary_mode" = "1" ]; then
      if [ -z "$issues" ]; then
        echo "pipeline-events: --summary needs at least one --issue" >&2
        _usage
        exit 2
      fi
      cmd_cost "" "0" "" summary "$issues"
    else
      cmd_cost "$issue" "$json_mode" "$pr"
    fi
    ;;
  note)
    shift
    issue="" pr="" kind="" body_file=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --issue) _need_value "$1" $#; _need_digits "$1" "$2"; issue="$2"; shift 2 ;;
        --pr) _need_value "$1" $#; _need_digits "$1" "$2"; pr="$2"; shift 2 ;;
        --kind) _need_value "$1" $#; kind="$2"; shift 2 ;;
        --body-file) _need_value "$1" $#; body_file="$2"; shift 2 ;;
        *) shift ;;
      esac
    done
    case "$kind" in
      spec-revised|approval-posted|unblocked|relabelled|code-pushed) ;;
      *) echo "pipeline-events: --kind must be one of spec-revised, approval-posted, unblocked, relabelled, code-pushed" >&2; _usage; exit 2 ;;
    esac
    if [ -z "$issue" ]; then
      echo "pipeline-events: note needs --issue" >&2
      _usage
      exit 2
    fi
    if [ "$body_file" != "-" ] && [ -n "$body_file" ] && { [ ! -f "$body_file" ] || [ ! -r "$body_file" ]; }; then
      echo "pipeline-events: --body-file '$body_file' is not readable" >&2
      _usage
      exit 2
    fi
    if [ ! -f "$SCRIPT_DIR/pipeline-hooks.sh" ]; then
      echo "pipeline-events: pipeline-hooks.sh missing; reinstall Talos" >&2
      exit 0
    fi
    # The body goes to the writer on stdin, never through argv or the environment.
    case "$body_file" in
      '') bash "$SCRIPT_DIR/pipeline-hooks.sh" hand_note "$kind" --issue "$issue" ${pr:+--pr "$pr"} </dev/null ;;
      -)  bash "$SCRIPT_DIR/pipeline-hooks.sh" hand_note "$kind" --issue "$issue" ${pr:+--pr "$pr"} ;;
      *)  bash "$SCRIPT_DIR/pipeline-hooks.sh" hand_note "$kind" --issue "$issue" ${pr:+--pr "$pr"} < "$body_file" ;;
    esac
    ;;
  scoreboard)
    shift
    repo="" since="" json_mode="0"
    while [ $# -gt 0 ]; do
      case "$1" in
        --repo) _need_value "$1" $#; repo="$2"; shift 2 ;;
        --since) _need_value "$1" $#; _need_date "$1" "$2"; since="$2"; shift 2 ;;
        --json) json_mode="1"; shift ;;
        *) shift ;;
      esac
    done
    cmd_scoreboard "$repo" "$since" "$json_mode"
    ;;
  retro)
    shift
    since="" json_mode="0" after="" until_ts="" merges="0"
    while [ $# -gt 0 ]; do
      case "$1" in
        --since) _need_value "$1" $#; _need_date "$1" "$2"; since="$2"; shift 2 ;;
        --json) json_mode="1"; shift ;;
        --after) _need_value "$1" $#; after="$2"; shift 2 ;;
        --until) _need_value "$1" $#; until_ts="$2"; shift 2 ;;
        --merges) merges="1"; shift ;;
        *) echo "pipeline-events: unknown option '$1'" >&2; _usage; exit 2 ;;
      esac
    done
    cmd_retro "$since" "$json_mode" "$after" "$until_ts" "$merges"
    ;;
  import-usage)
    shift
    have_src="0"
    iu_args=()
    while [ $# -gt 0 ]; do
      case "$1" in
        --transcript|--session-dir|--projects-dir) _need_value "$1" $#; have_src="1"; iu_args+=("$1" "$2"); shift 2 ;;
        --since|--repo) _need_value "$1" $#; iu_args+=("$1" "$2"); shift 2 ;;
        --dry-run) iu_args+=("$1"); shift ;;
        *) echo "pipeline-events: unknown option '$1'" >&2; _usage; exit 2 ;;
      esac
    done
    if [ "$have_src" != "1" ]; then
      echo "pipeline-events: import-usage needs --transcript, --session-dir or --projects-dir" >&2
      _usage
      exit 2
    fi
    if [ ! -f "$SCRIPT_DIR/talos-usage.py" ]; then
      echo "pipeline-events: talos-usage.py missing; reinstall Talos" >&2
      exit 0
    fi
    python3 -I -B "$SCRIPT_DIR/talos-usage.py" import-usage "${iu_args[@]}" || exit $?
    ;;
  usage-target)
    [ "$(cfg events.enabled)" = "false" ] && exit 0
    path_cfg="$(cfg events.path)"
    case "$path_cfg" in
      /*|'') : ;;
      *) if _events_path_leaves_common "$path_cfg"; then
           echo "pipeline-events: events.path '$path_cfg' leaves the git common dir -- skipped" >&2
           exit 0
         fi ;;
    esac
    log_path="$(_events_log_path)" || exit 0
    [ -z "$log_path" ] || printf '%s\n' "$log_path"
    ;;
  *)
    _usage
    exit 2
    ;;
esac
