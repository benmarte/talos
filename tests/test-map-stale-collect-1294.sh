#!/usr/bin/env bash
# test-map-stale-collect-1294.sh -- the offline map draw never presents
# collect-derived work the local events log already records as merged, and
# caveats what it cannot know (#1294):
#   AC1 the next-step bar never names a PR whose issue the local events log
#       records as merged (the collect dump handed to pipeline-next.py drops
#       merged issues from prs, queued and inflight); the Merged section still
#       lists that PR
#   AC2 a stalled in-flight row carries a trailing staleness caveat naming
#       `--refresh`, and the row still carries no `running` text
# AC3 the stalled/running rendering is unchanged apart from the added note (the
#    stalled tag still leads the sub line, the caveat trails it, and a young
#    start still renders running with no stalled text); the no-provider-call
#    rule is pinned by tests/test-project-map-stalled.sh — use_stubs here makes
#    any gh/curl/glab/az call fail the whole file.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

TALOS="$TALOS_ROOT/scripts/talos.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "issues": {"max_parallel": 1}, "roles": {"validator": true}, "agents": {}}\n' > "$PIPELINE_CONFIG"
TH="$HOME/.talos"
MAP="$TH/maps/acme-widget.html"
STATE="$SANDBOX/.git/talos"
META="$HOME/.cache/talos/meta"
mkdir -p "$STATE" "$META"

ts_ago() {  # <seconds ago>: the UTC timestamp then
  python3 -I -c '
import datetime, sys
print((datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(seconds=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1"
}
ev_at() {  # <ts> <event> <role> <issue> <pr> <verdict> <summary> [<stage>]: an event at an absolute time
  python3 -I -c '
import json, sys
a = sys.argv
e = {"event": a[2], "role": a[3], "issue": int(a[4]), "pr": int(a[5]) if a[5] else None,
     "verdict": a[6] or None, "summary": a[7], "ts": a[1]}
if len(a) > 8:
    e["stage"] = a[8]
print(json.dumps(e))' "$@" >> "$STATE/events.jsonl"
}
ev() {  # <event> <role> <issue> <pr> <verdict> <summary> <seconds ago> [<stage>]
  ev_at "$(ts_ago "$7")" "$1" "$2" "$3" "$4" "$5" "$6" "${@:8}"
}
snap() {  # <run started seconds ago | none> <collect JSON | none>
  python3 -I -c '
import datetime, json, sys
now = datetime.datetime.now(datetime.timezone.utc)
f = lambda s: (now - datetime.timedelta(seconds=int(s))).strftime("%Y-%m-%dT%H:%M:%SZ")
run = {} if sys.argv[2] == "none" else {"active": True, "started": f(sys.argv[2]), "end": ""}
snap = {"ts": f(0), "priority": {}, "run": run, "collect": {}}
if sys.argv[3] != "none":
    snap["collect"], snap["collect_ts"] = json.loads(sys.argv[3]), f(600)
json.dump(snap, open(sys.argv[1], "w"))' "$STATE/state.json" "$1" "$2"
}
render() { bash "$TALOS" map >/dev/null 2>"$SANDBOX/err"; cat "$MAP" 2>/dev/null; }
next_bar() {  # <page>: the Next step bar element, or <none>
  python3 -I -c '
import re, sys
m = re.search(r"<div class=\"next\">.*?</div>", sys.argv[1])
print(m.group(0) if m else "<none>")' "$1"
}
merged_section() {  # <page>: the Merged section, or <none>
  python3 -I -c '
import re, sys
m = re.search(r"<section><h2>Merged.*?</section>", sys.argv[1], re.S)
print(m.group(0) if m else "<none>")' "$1"
}
flight_row() {  # <page> <issue>: the issue's row in the In flight section, or <none>
  python3 -I -c '
import re, sys
m = re.search(r"<section id=\"flight\">.*?</section>", sys.argv[1], re.S)
rows = re.split(r"(?=<div class=\"row\">)", m.group(0)) if m else []
row = next((r for r in rows if ">#%s</a>" % sys.argv[2] in r), None)
print(row if row else "<none>")' "$1" "$2"
}
H=3600

# ── AC1: the next-step bar never names a locally-merged PR ───────────────────
# The scoped snapshot keeps other issues' entries (#1038), so a collect written
# today can still name a PR whose merge the local events log already records:
# the bar must not name it, and the Merged section must still list it.
: > "$STATE/events.jsonl"
ev merged orchestrator 1189 1190 "" "merged" 600
snap none '{"prs": [{"n": 1190, "issue": 1189, "head": "a1", "owner": false, "stage": "merge"}], "queued": [], "inflight": [1189], "held": [], "blocked": []}'
PAGE="$(render)"
BAR="$(next_bar "$PAGE")"
assert_contains "$BAR" '<div class="next"><b>Next step</b> · ' "AC1 the next-step bar still renders" "$BAR"
assert_not_contains "$BAR" "1190" "AC1 the next-step bar never names a PR whose issue the events log records as merged" "$BAR"
assert_not_contains "$BAR" "1189" "AC1 and never names the merged issue either" "$BAR"
assert_contains "$(merged_section "$PAGE")" '/pull/1190' "AC1 the Merged section still lists the merged PR" "$(merged_section "$PAGE")"
# positive control: a PR whose issue the log does not record as merged is still named.
: > "$STATE/events.jsonl"
ev developer developer 1200 1201 PR_OPENED "" 600
snap none '{"prs": [{"n": 1201, "issue": 1200, "head": "a1", "owner": false, "stage": "merge"}], "queued": [], "inflight": [1200], "held": [], "blocked": []}'
BAR="$(next_bar "$(render)")"
assert_contains "$BAR" "1201" "AC1 control: an unmerged PR in the collect is still named by the bar" "$BAR"

# ── AC2: a stalled row caveats its staleness and points at --refresh ─────────
: > "$STATE/events.jsonl"
ev validator validator 1238 "" CONFIRMED "" $(( 7 * H + 100 ))
ev stage_start orchestrator 1238 "" "" "" $(( 7 * H )) developer
snap none none
PAGE="$(render)"
ROW="$(flight_row "$PAGE" 1238)"
assert_contains "$ROW" "stalled since" "AC2 the old open start still reads stalled since its date" "$ROW"
assert_contains "$ROW" "--refresh" "AC2 the stalled row carries a staleness caveat naming --refresh" "$ROW"
assert_not_contains "$ROW" "running" "AC2 the caveat adds no running text to the stalled row"
# ── AC3: the caveat is additive — the stalled tag still leads, the note trails ──
assert_eq "0" "$(python3 -I -c '
import sys
r = sys.argv[1]
print(0 if -1 < r.find("stalled since") < r.find("--refresh") else 1)' "$ROW")" \
  "AC3 the stalled since tag still leads the sub line and the caveat trails it"
# positive control: a young open start runs and carries no caveat.
: > "$STATE/events.jsonl"
ev validator validator 1239 "" CONFIRMED "" $(( 2 * H + 100 ))
ev stage_start orchestrator 1239 "" "" "" $(( 2 * H )) developer
ROW2="$(flight_row "$(render)" 1239)"
assert_contains "$ROW2" "running" "AC2 control: a young open start still reads running" "$ROW2"
assert_not_contains "$ROW2" "--refresh" "AC2 control: a running row carries no staleness caveat"
assert_not_contains "$ROW2" "stalled" "AC3 a young open start still renders running with no stalled text"

finish
