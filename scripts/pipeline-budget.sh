#!/usr/bin/env bash
# pipeline-budget.sh — the opt-in per-issue token guard (#382, part of #334).
# Answers "may Talos start another fix round on issue N?" from the local
# events log (<git common dir>/talos/events.jsonl by default, #517) and the
# limits.* config keys.
#
# Usage: pipeline-budget.sh check --issue N [--before-dispatch] [--json]
#
# With a positive limits.tokens_per_issue (up to 10^15), report the known
# issue total and unrecorded attempts across all roles, PRs and runners.
# Exit 1 at the effective limit (one additional limit per budget-blocked
# grant), 0 below it or for unknown usage, 2 on usage errors. No limit:
# silent exit 0 without opening the log.
#
# Set TALOS_BUDGET_STRICT=1 to also exit 1 on unknown/incomplete usage,
# including a disabled or unavailable log. --before-dispatch permits the
# first dispatch when there is no issue history; call BEFORE stage_start.
# A missing attempt total is not zero. A partial total is a lower bound;
# even without strict mode it still triggers warnings and the hard limit.
# The guard is read-only. Capture exit 1 explicitly in set -e callers.
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
else
  echo "talos: pipeline-cfg-cache.sh missing; reinstall Talos" >&2
  exit 1
fi

usage() {
  echo "Usage: pipeline-budget.sh check --issue N [--before-dispatch] [--json]" >&2
  exit 2
}

[ "${1:-}" = "check" ] || usage
shift
issue="" json_mode="0" have_issue=0 before_dispatch=0
while [ $# -gt 0 ]; do
  case "$1" in
    --issue)
      [ $# -ge 2 ] || usage
      issue="$2"; have_issue=1; shift 2 ;;
    --before-dispatch) before_dispatch=1; shift ;;
    --json) json_mode="1"; shift ;;
    *) usage ;;
  esac
done
[ "$have_issue" = 1 ] || usage
# Reject non-numeric issues, including a swallowed option.
case "$issue" in
  ''|*[!0-9]*) echo "pipeline-budget: --issue must be a number -- got: '$issue'" >&2; exit 2 ;;
esac
# pipeline-events.sh compares str(issue), so 007 must become 7.
issue="$(printf '%s' "$issue" | sed 's/^0*//')"
[ -n "$issue" ] || issue="0"

# ── Guard off? Decide from config alone, before reading any log ─────────────
limit="$(cfg limits.tokens_per_issue)"
case "$limit" in
  ''|*[!0-9]*) exit 0 ;;   # unset, 0 -> unset, or invalid (config already warned)
esac
limit="$(printf '%s' "$limit" | sed 's/^0*//')"
[ -n "$limit" ] || exit 0
# Cap at 10^15: 15 digits or fewer, or exactly 10^15.
if [ "${#limit}" -gt 16 ] || { [ "${#limit}" -eq 16 ] && [ "$limit" != "1000000000000000" ]; }; then
  echo "pipeline-budget: limits.tokens_per_issue is out of range (above 10^15 tokens) -- treating the guard as off" >&2
  exit 0
fi
warn_at="$(cfg limits.warn_at)"

# Resolve once, then stream one snapshot through the shared event reader.
# In strict mode require a target the hooks actually write to, not a stale
# log left over from before events were disabled.
strict=0 target=path
if [ "${TALOS_BUDGET_STRICT:-}" = 1 ]; then
  strict=1 target=usage-target
fi
log_path="$(bash "$SCRIPT_DIR/pipeline-events.sh" "$target" 2>/dev/null)" || log_path=""

# Exit 10 distinguishes a policy stop from an interpreter failure.
out="$(python3 -I -B - "$issue" "$limit" "$warn_at" "$json_mode" "$strict" "$before_dispatch" "$log_path" "$SCRIPT_DIR" <<'PYEOF'
import json
import os
import sys
from fractions import Fraction

issue, limit, warn_at, json_mode, strict, before, path, scripts_dir = sys.argv[1:]
sys.path.insert(0, scripts_dir)
import talos_events

strict = strict == "1"
issue = int(issue)
limit = int(limit)


def emit(status, fields, rc):
    if json_mode == "1":
        print(json.dumps(dict([("status", status), ("issue", issue)] + fields)))
    else:
        print("talos:budget %s issue=%d%s" % (
            status, issue, "".join(" %s=%s" % kv for kv in fields)))
    sys.exit(rc)


def unknown(reason, fields=(), *, first=False):
    emit("unknown", [("reason", reason), *fields], 10 if strict and not first else 0)


if not path:
    unknown("events-unavailable")
if os.path.lexists(path):
    access = os.R_OK | os.W_OK if strict else os.R_OK
    if not os.path.isfile(path) or not os.access(path, access):
        unknown("events-unavailable")
elif strict:
    # A new checkout need not have a talos/ directory yet.
    parent = os.path.dirname(os.path.abspath(path))
    while not os.path.lexists(parent):
        parent = os.path.dirname(parent)
    if not os.path.isdir(parent) or not os.access(parent, os.W_OK | os.X_OK):
        unknown("events-unavailable")

fold = talos_events.DoneFold()
stats = {}
used = None
grants = unrecorded = 0
pending = {}
for rec in talos_events.read_events(path, issue=issue, stats=stats):
    event = rec.get("event")
    role = rec.get("role")
    if event == "budget-blocked":
        grants += 1
        continue
    if strict and event == "stage_start":
        # Legacy starts have no dispatch ID; a later completion can cover
        # only one such start, even for two runs of the same role.
        key = (rec.get("stage"), rec.get("dispatch_id"))
        pending[key] = pending.get(key, 0) + 1
    if event in talos_events.NOT_STAGE_RUNS or role == "orchestrator":
        continue
    if strict and event != "stage_attempt":
        key = (role, rec.get("dispatch_id"))
        if pending.get(key):
            pending[key] -= 1
    if fold.folds(rec):
        continue
    # stage_attempt (failed retries) and stage_complete (final attempt)
    # each carry their own normalized total. Never add cache reads or infer
    # a missing total from a partial split or the runner/model name.
    tokens = talos_events.num(rec.get("tokens"))
    if tokens is None or tokens < 0:
        unrecorded += 1
    else:
        used = (used or 0) + tokens

unrecorded += sum(pending.values())
if strict and stats["skipped"]:
    unknown("events-unavailable")
if used is None:
    if unrecorded:
        unknown("usage-unrecorded", [("unrecorded", unrecorded)])
    unknown("no-events", first=before == "1" and not grants)

effective = limit * (1 + grants)
fields = [("used", used), ("limit", limit), ("effective", effective),
          ("pct", used * 100 // effective), ("unrecorded", unrecorded)]

try:
    threshold = float(warn_at)
    if not (0 < threshold <= 1):
        raise ValueError
except ValueError:
    threshold = 0.8
# Fraction(repr(float)) keeps an exact threshold exact (0.8 -> 4/5).
warn_line = Fraction(repr(threshold)) * effective

if used >= effective:
    status, rc = "exceeded", 10
elif strict and unrecorded:
    unknown("usage-unrecorded", fields)
elif used >= warn_line:
    status, rc = "warn", 0
else:
    status, rc = "ok", 0
emit(status, fields, rc)
PYEOF
)"
rc=$?
case "$rc" in
  0|10) printf '%s\n' "$out"; [ "$rc" -eq 10 ] && exit 1; exit 0 ;;
esac
# Anything else is a crash: report it without claiming a known overage.
if [ "$json_mode" = "1" ]; then
  printf '{"status": "unknown", "issue": %s, "reason": "error"}\n' "$issue"
else
  printf 'talos:budget unknown issue=%s reason=error\n' "$issue"
fi
exit "$strict"
