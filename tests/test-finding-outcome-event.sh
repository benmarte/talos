#!/usr/bin/env bash
# test-finding-outcome-event.sh -- the `finding_outcome` event: how each blocking
# review finding of reviewer, security and adversarial ended (#798).
#   AC1 a malformed argument exits 2 and appends nothing
#   AC2 only Important lines of the previous message are findings
#   AC3 fixed / unclassified from the now-file's cited paths
#   AC4 a developer FINDING marker sets wrong / intentional / not-worth-it
#   AC5 the event line: fields, order, 200-char cuts, at most 20 per call
#   AC6 events.enabled false and an unwritable events.path write nothing, exit 0
#   AC7 the verb makes no provider call
#   AC8 no cost view counts the event; list --event shows it
#   AC9 talos.sh run records the events across a review fix round
# AC10 and AC11 are prose (agent docs, docs/reference.md, headers).
# The marker's cause (#1555) is named by that spec: AC1 AC2 cause parsing and
# the fixed marker, AC3 the run path, AC5 old events still read.
# #1575 AC12: the accepted causes are talos_events.FINDING_CAUSES.
set -u
. "$(dirname "$0")/helpers.sh"
# The sandbox, the stubs and the `talos.sh run` fixtures of AC9; no part runs.
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

HOOKS="$TALOS_ROOT/scripts/pipeline-hooks.sh"
EVENTS="$TALOS_ROOT/scripts/pipeline-events.sh"
LOG="$SANDBOX/.git/talos/events.jsonl"
export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
HCFG='{"vcs": {"provider": "github", "repo": "acme/widget"}}'
printf '%s\n' "$HCFG" > "$PIPELINE_CONFIG"
unset TALOS_ROLE TALOS_RUN_STARTED

PREV="$SANDBOX/prev.txt"; NOW="$SANDBOX/now.txt"; REPLY="$SANDBOX/reply.txt"
lines() { [ -f "$LOG" ] && wc -l < "$LOG" | tr -d ' ' || echo 0; }
# field N KEY: key KEY of the Nth line of the log, as a JSON value (strings bare).
field() {
  python3 -I -c '
import json, sys
try:
    rows = open(sys.argv[1]).read().splitlines()
    v = json.loads(rows[int(sys.argv[2]) - 1]).get(sys.argv[3], "<absent>")
except (ValueError, IndexError, OSError):
    v = "<no event>"
print(json.dumps(v) if not isinstance(v, str) else v)' "$LOG" "$1" "$2"
}
# outcomes: every outcome of the log, in order, comma-joined.
outcomes() {
  python3 -I -c '
import json, sys
try:
    rows = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
except OSError:
    rows = []
print(",".join(r.get("outcome", "?") for r in rows if r.get("event") == "finding_outcome"))' "$LOG"
}
# causes: every event's cause, in order, as JSON, comma-joined.
causes() { python3 -I -c 'import json, sys; print(",".join(json.dumps(json.loads(l).get("cause", "<absent>")) for l in open(sys.argv[1]) if l.strip()))' "$LOG"; }
# fo ROLE [extra args...]: the verb for issue 9, PR 12, with the three files.
fo() { local r="$1"; shift; bash "$HOOKS" finding_outcome "$r" 9 --pr 12 --prev-file "$PREV" --now-file "$NOW" "$@" 2>"$SANDBOX/err"; }
fold() { printf '%s\n' "$@"; }

: > "$PREV"
printf '%s\n' '- [Important] private:1 — SECRET [cause=timer-expiry; fix=cancel; test=reload-once]' > "$NOW"
a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
TALOS_DISPATCH_SHA="$a" fo reviewer
TALOS_DISPATCH_SHA="$a" fo security
printf 'APPROVED: clean\n' > "$NOW"
TALOS_DISPATCH_SHA="$b" fo reviewer
assert_eq 'unresolved,duplicate,unknown' "$(outcomes)" 'AC34 restart joins reports but disappearance is not a fix'
assert_not_contains "$(cat "$LOG")" SECRET 'AC34 no report text in head history'
printf 'Resolved timer-expiry fixed %s timer:7 reload now cancels\n' "$a" > "$NOW"
TALOS_DISPATCH_SHA="$b" fo reviewer
assert_eq fixed "$(field 4 outcome)" 'AC34 explicit recheck resolves the original head'
rm -f "$LOG"

# rows EXPR: one Python expression over `rows`, the log's finding_outcome events.
rows() { python3 -I -c 'import json, sys; rows = [r for r in map(json.loads, open(sys.argv[1])) if r.get("event") == "finding_outcome"]; print(eval(sys.argv[2]))' "$LOG" "$1"; }
K='[cause=timer-expiry; fix=cancel; test=reload-once]'
judge() {  # <role> <head> <line...>: one judgment in run mode
  local r="$1" h="$2"; shift 2; printf '%s\n' "$@" > "$NOW"; TALOS_DISPATCH_SHA="$h" fo "$r" --reply-file "$REPLY"
}
: > "$REPLY"
# A false alarm is rejected with no code change; a fix needs a later head.
judge reviewer "$a" "- [Important] private:1 — race $K"
judge reviewer "$a" "Resolved timer-expiry fixed $a timer:7 cancels"
judge reviewer "$a" "Resolved timer-expiry rejected $a timer:7 the timer is cancelled"
assert_eq "['unresolved', 'unknown', 'rejected']" "$(rows '[r["outcome"] for r in rows]')" 'AC34 a finding is rejected at the head that raised it, never fixed there'
# A second site of one finding is no duplicate, and a restart keeps the discovery.
rm -f "$LOG"
judge reviewer "$a" "- [Important] private:1 — race $K" "- [Important] private:2 — race $K"
judge reviewer "$a" "- [Important] private:1 — race $K"
assert_eq "3 unresolved first" "$(rows '[len(rows), *sorted({r["outcome"] for r in rows} | {r["discovery"] for r in rows}, reverse=True)]' | tr -d "[],'")" 'AC34 a second site and a restart are not duplicates or repeats'
# The developer's word and cause survive a repeated and a carried finding.
printf 'FINDING private:2 wrong false-alarm: cancelled\n' > "$REPLY"
judge reviewer "$b" "- [Important] private:1 — race $K"
judge reviewer "$b" 'APPROVED: none left'
assert_eq "[('unresolved', 'repeat', 'wrong', 'false-alarm'), ('unknown', None, 'wrong', 'false-alarm')]" \
  "$(rows '[(r["outcome"], r.get("discovery"), r.get("reply"), r.get("cause")) for r in rows[-2:]]')" 'AC34 the developer reply and cause stay with the finding'
assert_not_contains "$(cat "$LOG")" cancelled 'AC34 the reply reason is not stored'
# Every reader counts each finding once, in its latest state, and no placeholder.
judge security "$b" 'CLEAR: nothing'
printf '{"event":"merged","role":"orchestrator","repo":"acme/widget","issue":9,"pr":12,"ts":"%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >> "$LOG"
read_json() {  # <events verb> <Python expression over d> [verb args]
  local verb="$1" expr="$2"; shift 2
  TALOS_PROFILE_RUNNER_OPTIONAL=1 bash "$EVENTS" "$verb" "$@" --json 2>/dev/null | python3 -I -c 'import json, sys; d = json.load(sys.stdin); print(json.dumps(eval(sys.argv[1])))' "$expr"
}
assert_eq '[0, {"wrong": 1}, null]' "$(read_json effectiveness '[d["coverage"]["invalid_findings"], d["pr_findings"]["roles"].get("reviewer", {}).get("outcomes"), d["pr_findings"]["roles"].get("security")]' --file "$LOG")" 'AC34 effectiveness reads head-bound rows'
assert_eq '{"reviewer": {"wrong": 1}}' "$(read_json scoreboard 'd["rows"][0]["finding_outcomes"]')" 'AC34 the scoreboard reads head-bound rows'
assert_eq '[["false-alarm", 1]]' "$(read_json retro '[[c["cause"], c["count"]] for c in d["finding_causes"] or []]')" 'AC34 the retro report counts a cause once per finding'
assert_eq "1 wrong repeat" "$(python3 -I -B -c 'import sys; sys.path.insert(0, sys.argv[1]); import talos_events as t; v = list(t.finding_views(t.read_events(sys.argv[2], kinds={"finding_outcome"}))); print(len(v), t.finding_state(v[0]), v[0].get("discovery") or "repeat")' "$TALOS_ROOT/scripts" "$LOG" 2>&1)" 'AC34 the retro-propose input holds one row per finding'
# A long or unreadable log never turns a repeat into a first-pass discovery.
rm -f "$LOG"; : > "$REPLY"
judge reviewer "$a" "- [Important] private:1 — race $K"
python3 -I -c 'import sys; open(sys.argv[1], "a").write(("{\"event\":\"usage\",\"pad\":\"%s\"}\n" % ("x" * 1000)) * 1200)' "$LOG"
judge reviewer "$b" "- [Important] private:1 — race $K"
last() { tail -n 1 "$LOG" | python3 -I -c 'import json, sys; r = json.loads(sys.stdin.read()); print(*[r.get(k) for k in sys.argv[1:]])' "$@"; }
assert_eq "repeat $a" "$(last discovery opened)" 'AC34 history survives over 1 MiB of other events'
chmod 0200 "$LOG"
judge reviewer "$b" "- [Important] private:3 — another $K"
chmod 0600 "$LOG"
assert_eq unknown "$(last discovery)" 'AC34 an unreadable history is unknown'
# A carried row is no report: it never makes another role's only report a duplicate.
rm -f "$LOG"; : > "$REPLY"
judge reviewer "$a" "- [Important] private:10 — race $K"
judge security "$a" "- [Important] private:10 — race $K"
judge reviewer "$b" 'APPROVED: clean'
judge security "$b" "- [Important] private:10 — race $K"
assert_eq "security unresolved" "$(last stage outcome)" 'AC34 a carried unknown row does not make the only report a duplicate'
# A reply answers a finding recorded before it: a new finding at that site has none.
rm -f "$LOG"
L='[cause=byte-limit; fix=count-bytes; test=long-name]'
judge reviewer "$a" "- [Important] private:10 — race $K"
printf 'FINDING private:10 wrong false-alarm: cancelled\n' > "$REPLY"
judge security "$a" "- [Important] private:10 — size $L"
assert_eq "security None None" "$(last stage reply cause)" 'AC34 another role has no reply on its new finding at the site'
judge reviewer "$b" "- [Important] private:10 — size $L"
judge reviewer "$b" "- [Important] private:10 — size $L"
assert_eq "[(None, None), ('wrong', 'false-alarm'), (None, None), ('wrong', 'false-alarm')]" \
  "$(rows '[(r.get("reply"), r.get("cause")) for r in rows[-4:]]')" 'AC34 the reply stays with its own finding, not the new one at that site'
rm -f "$LOG"; : > "$REPLY"

# ── AC1 ─────────────────────────────────────────────────────────────────────
fold 'CHANGES: 1 finding' '- [Important] scripts/a.sh:3 — a thing' > "$PREV"
fold 'APPROVED: fine' > "$NOW"
rm -f "$LOG"
bad() {  # <label> <args...>: exit 2 with the usage, nothing appended
  local label="$1"; shift
  OUT="$(bash "$HOOKS" finding_outcome "$@" 2>&1)"; RC=$?
  assert_eq "2" "$RC" "AC1 $label exits 2"
  assert_contains "$OUT" "pipeline-hooks.sh finding_outcome" "AC1 $label prints the usage"
  assert_eq "0" "$(lines)" "AC1 $label appends nothing"
}
bad "an unknown role" qa 9 --pr 12 --prev-file "$PREV" --now-file "$NOW"
bad "a missing role"
bad "a missing --pr" reviewer 9 --prev-file "$PREV" --now-file "$NOW"
bad "a non-digit issue" reviewer 9x --pr 12 --prev-file "$PREV" --now-file "$NOW"
bad "a missing issue" reviewer --pr 12 --prev-file "$PREV" --now-file "$NOW"
bad "a non-digit pr" reviewer 9 --pr x --prev-file "$PREV" --now-file "$NOW"
bad "a missing --prev-file" reviewer 9 --pr 12 --now-file "$NOW"
bad "a missing --now-file" reviewer 9 --pr 12 --prev-file "$PREV"
bad "--pr with no value" reviewer 9 --prev-file "$PREV" --now-file "$NOW" --pr
bad "an unknown option" reviewer 9 --pr 12 --prev-file "$PREV" --now-file "$NOW" --bogus x
for R in reviewer security adversarial; do
  rm -f "$LOG"
  fo "$R"; RC=$?
  assert_eq "0" "$RC" "AC1 $R is a known role: exit 0"
  assert_eq "1" "$(lines)" "AC1 $R appends its event"
  assert_eq "$R" "$(field 1 stage)" "AC1 $R is the event's stage"
done

# ── AC2 ─────────────────────────────────────────────────────────────────────
rm -f "$LOG"
fold 'CHANGES: 3 findings' \
  '- [Important] scripts/a.sh:3 — the real one' \
  '- [Nit] scripts/b.sh:4 — a nit' \
  '1. scripts/d.sh:6 a numbered line' > "$PREV"
fo reviewer
assert_eq "1" "$(lines)" "AC2 one Important, one Nit and one numbered line give exactly one event"
assert_eq "scripts/a.sh:3" "$(field 1 finding)" "AC2 the event is the Important line"
rm -f "$LOG"
fold 'APPROVED: nothing' '- [Nit] scripts/b.sh:4 — a nit' > "$PREV"
fo reviewer; RC=$?
assert_eq "0" "$RC" "AC2 a previous message with no Important line: exit 0"
assert_eq "0" "$(lines)" "AC2 a previous message with no Important line gives no event"

# ── AC3 ─────────────────────────────────────────────────────────────────────
fold 'CHANGES: 3 findings' \
  '- [Important] scripts/a.sh:12 — fixed one' \
  '- [Important] scripts/b.sh:7 — still there' \
  '- [Important] scripts/c.sh:3 — also fixed' > "$PREV"
fold 'CHANGES: 1 finding' \
  '- [Nit] scripts/a.sh:1 — a nit on the fixed path is no finding' \
  '- [Important] scripts/b.sh:20 — moved by the fix' > "$NOW"
rm -f "$LOG"; fo reviewer
assert_eq "fixed,unclassified,fixed" "$(outcomes)" "AC3 a path the now-file no longer cites is fixed, one it cites at another line is unclassified"
fold 'APPROVED: all good' > "$NOW"
rm -f "$LOG"; fo reviewer
assert_eq "fixed,fixed,fixed" "$(outcomes)" "AC3 an APPROVED now-file makes every unmarked finding fixed"
fold 'CLEAR: nothing exploitable' > "$NOW"
rm -f "$LOG"; fo security
assert_eq "fixed,fixed,fixed" "$(outcomes)" "AC3 a CLEAR now-file makes every unmarked finding fixed"

# ── AC4 ─────────────────────────────────────────────────────────────────────
fold 'CHANGES: 3 findings' \
  '- [Important] scripts/a.sh:12 — one' \
  '- [Important] scripts/b.sh:7 — two' \
  '- [Important] scripts/c.sh:3 — three' > "$PREV"
fold 'CHANGES: 1 finding' '- [Important] scripts/b.sh:7 — repeated' > "$NOW"
fold 'fixed the rest' \
  'FINDING scripts/a.sh:12 wrong: it is a test fixture' \
  'FINDING scripts/b.sh:7 not-worth-it: costs more than it saves' \
  'FINDING scripts/b.sh:7 intentional: a second marker for the same finding' > "$REPLY"
rm -f "$LOG"; fo reviewer --reply-file "$REPLY"
assert_eq "wrong,not-worth-it,fixed" "$(outcomes)" "AC4 a marker sets the outcome, repeated by the stage or not; the first marker wins"
assert_eq "it is a test fixture" "$(field 1 note)" "AC4 the marker's reason is the note"
assert_eq "costs more than it saves" "$(field 2 note)" "AC4 the first marker's reason is the note, not the second's"
assert_eq "null" "$(field 3 note)" "AC4 a finding with no marker has a null note"
fold 'x' \
  'FINDING scripts/a.sh:99 wrong: no previous finding has this line' \
  'FINDING scripts/b.sh:7 fixed: not an outcome a developer may claim' \
  'FINDING scripts/c.sh:3 bogus: an unknown word' \
  'see FINDING scripts/c.sh:3 wrong: not at line start' \
  '  FINDING scripts/a.sh:12 wrong: indented' > "$REPLY"
rm -f "$LOG"; fo reviewer --reply-file "$REPLY"
assert_eq "fixed,unclassified,fixed" "$(outcomes)" "AC4 a marker with an unknown path:line, an unknown outcome word or off the line start changes nothing"
fold 'x' 'FINDING scripts/c.sh:3 intentional: kept' > "$REPLY"
rm -f "$LOG"; fo reviewer --reply-file "$SANDBOX/no-such-reply"
assert_eq "fixed,unclassified,fixed" "$(outcomes)" "AC4 a missing reply file is no marker"
rm -f "$LOG"; fo reviewer
assert_eq "fixed,unclassified,fixed" "$(outcomes)" "AC4 no --reply-file is no marker"
rm -f "$LOG"; fo reviewer --reply-file "$REPLY"
assert_eq "fixed,unclassified,intentional" "$(outcomes)" "AC4 intentional is recorded"

# ── #1555 AC1 AC2: the cause ────────────────────────────────────────────────
fold 'CHANGES: 5 findings' '- [Important] scripts/a.sh:12 — one' '- [Important] scripts/b.sh:7 — two' \
  '- [Important] scripts/c.sh:3 — three' '- [Important] scripts/d.sh:5 — four' '- [Important] scripts/e.sh:1 — five' > "$PREV"
fold 'CHANGES: 2 findings' '- [Important] scripts/b.sh:7 — again' '- [Important] scripts/d.sh:5 — again' > "$NOW"
fold 'x' 'FINDING scripts/a.sh:12 wrong missed-case: a listed cause' \
  'FINDING scripts/b.sh:7 not-worth-it: no cause' 'FINDING scripts/c.sh:3 intentional bogus: an off-list cause' > "$REPLY"
rm -f "$LOG"; fo reviewer --reply-file "$REPLY"
assert_eq '"missed-case",null,null,null,null' "$(causes)" "AC1 a listed cause is recorded; no cause, an off-list cause, unmarked unclassified and fixed are null"
assert_eq "wrong,not-worth-it,intentional,unclassified,fixed|an off-list cause" "$(outcomes)|$(field 3 note)" "AC1 the off-list marker still sets its outcome and note"
fold 'x' 'FINDING scripts/a.sh:12 fixed test-gap: the test missed it' \
  'FINDING scripts/b.sh:7 fixed spec-gap: still cited' 'FINDING scripts/b.sh:7 wrong: a later marker loses' > "$REPLY"
rm -f "$LOG"; fo reviewer --reply-file "$REPLY"
assert_eq '"test-gap","spec-gap",null,null,null' "$(causes)" "AC2 a fixed marker records its cause"
assert_eq "the test missed it|still cited" "$(field 1 note)|$(field 2 note)" "AC2 a fixed marker records its note"
assert_eq "fixed,unclassified,fixed,unclassified,fixed" "$(outcomes)" "AC2 a fixed marker's outcome follows the next message: fixed when uncited, unclassified when cited"

# ── #1575 AC12: the cause list is talos_events.FINDING_CAUSES ───────────────
XS="$SANDBOX/xscripts"; rm -rf "$XS"; cp -R "$TALOS_ROOT/scripts" "$XS"
python3 -I -c '
import sys
p = sys.argv[1]; s = open(p).read()
open(p, "w").write(s.replace("\"false-alarm\")\n", "\"false-alarm\", \"extra-cause\")\n", 1))' "$XS/talos_events.py"
fold 'CHANGES: 1 finding' '- [Important] scripts/a.sh:12 — one' > "$PREV"
fold 'APPROVED: ok' > "$NOW"
fold 'x' 'FINDING scripts/a.sh:12 wrong extra-cause: only in talos_events' > "$REPLY"
rm -f "$LOG"; bash "$XS/pipeline-hooks.sh" finding_outcome reviewer 9 --pr 12 --prev-file "$PREV" --now-file "$NOW" --reply-file "$REPLY" 2>"$SANDBOX/err"
assert_eq '"extra-cause"' "$(causes)" "AC12 a cause added only to talos_events.FINDING_CAUSES is recorded"

# ── AC5 ─────────────────────────────────────────────────────────────────────
LONG="$(python3 -I -c 'import sys; sys.stdout.write("w" * 300)')"
fold 'CHANGES: 2 findings' \
  "- [Important] scripts/a.sh:1 — $LONG" \
  '- [Important] scripts/b.sh:2 — short text' > "$PREV"
fold 'CHANGES: 1' '- [Important] scripts/b.sh:9 — still' > "$NOW"
fold 'ok' "FINDING scripts/a.sh:1 wrong: $LONG" > "$REPLY"
rm -f "$LOG"; fo adversarial --reply-file "$REPLY"
assert_eq "2" "$(lines)" "AC5 one line per finding"
assert_eq "finding_outcome" "$(field 1 event)" "AC5 event"
assert_eq "acme/widget" "$(field 1 repo)" "AC5 a shared log identifies the project owning the finding"
assert_eq "orchestrator" "$(field 1 role)" "AC5 role is orchestrator"
assert_eq "adversarial" "$(field 1 stage)" "AC5 stage is the reviewing role"
assert_eq "9" "$(field 1 issue)" "AC5 issue"
assert_eq "12" "$(field 1 pr)" "AC5 pr"
assert_eq "scripts/a.sh:1" "$(field 1 finding)" "AC5 finding is path:line"
assert_eq "scripts/b.sh:2" "$(field 2 finding)" "AC5 the lines follow the stage's order"
assert_eq "200" "$(python3 -I -c 'import json, sys; print(len(json.loads(open(sys.argv[1]).readline())["text"]))' "$LOG")" "AC5 text is cut to 200 chars"
assert_eq "200" "$(python3 -I -c 'import json, sys; print(len(json.loads(open(sys.argv[1]).readline())["note"]))' "$LOG")" "AC5 note is cut to 200 chars"
assert_eq "short text" "$(field 2 text)" "AC5 text is the finding text after the dash"
assert_eq "wrong" "$(field 1 outcome)" "AC5 outcome"
assert_eq "null" "$(field 2 note)" "AC5 note is null without a marker"
case "$(field 1 ts)" in 20[0-9][0-9]-*T*Z) pass "AC5 ts is a UTC ISO-8601 stamp" ;; *) fail "AC5 ts is a UTC ISO-8601 stamp" "$(cat "$LOG")" ;; esac
python3 -I -c '
for i in range(1, 26):
    print("- [Important] scripts/f%02d.sh:%d — finding %d" % (i, i, i))' > "$SANDBOX/many.txt"
{ echo 'CHANGES: 25 findings'; cat "$SANDBOX/many.txt"; } > "$PREV"
fold 'APPROVED: ok' > "$NOW"
rm -f "$LOG"; fo reviewer
assert_eq "20" "$(lines)" "AC5 at most 20 events per call"
assert_eq "scripts/f20.sh:20" "$(field 20 finding)" "AC5 the first 20 findings are the ones kept"

# ── AC6 ─────────────────────────────────────────────────────────────────────
fold 'CHANGES: 1' '- [Important] scripts/a.sh:3 — x' > "$PREV"
fold 'APPROVED: ok' > "$NOW"
rm -f "$LOG"
printf '{"events": {"enabled": false}}' > "$PIPELINE_CONFIG"
fo reviewer; RC=$?
assert_eq "0" "$RC" "AC6 events.enabled false: exit 0"
assert_file_absent "$LOG" "AC6 events.enabled false: nothing written"
: > "$SANDBOX/afile"
printf '{"events": {"path": "%s/afile/x/events.jsonl"}}' "$SANDBOX" > "$PIPELINE_CONFIG"
fo reviewer; RC=$?
assert_eq "0" "$RC" "AC6 an unwritable events.path: exit 0"
printf '%s\n' "$HCFG" > "$PIPELINE_CONFIG"

# ── AC7 ─────────────────────────────────────────────────────────────────────
NOPROV="$SANDBOX/noprov"; CALLS="$SANDBOX/provider-calls"; mkdir -p "$NOPROV"; : > "$CALLS"
for P in gh glab az curl; do
  printf '#!/usr/bin/env bash\nprintf "%s %%s\\n" "$*" >> "%s"\nexit 1\n' "$P" "$CALLS" > "$NOPROV/$P"
  chmod +x "$NOPROV/$P"
done
rm -f "$LOG"
PATH="$NOPROV:$PATH" fo reviewer --reply-file "$REPLY"; RC=$?
assert_eq "0" "$RC" "AC7 the verb runs with provider stubs on PATH"
assert_eq "1" "$(lines)" "AC7 the verb still appended its event"
assert_eq "" "$(cat "$CALLS")" "AC7 no gh, glab, az or curl call"

# ── AC8 ─────────────────────────────────────────────────────────────────────
rm -f "$LOG"
printf '{"event":"developer","role":"developer","issue":9,"pr":12,"verdict":"PR_OPENED","tokens":1000,"tool_uses":3,"duration_s":9,"ts":"2026-10-01T00:00:00Z"}\n' > "$LOG"
cost_forms() {
  bash "$EVENTS" cost 2>&1
  bash "$EVENTS" cost --json 2>&1
  bash "$EVENTS" cost --issue 9 --line 2>&1
  bash "$EVENTS" cost --issue 9 --markdown 2>&1
}
BEFORE="$(cost_forms)"
fold 'CHANGES: 2' '- [Important] scripts/a.sh:3 — x' '- [Important] scripts/b.sh:4 — y' > "$PREV"
fo security
assert_eq "3" "$(lines)" "AC8 two finding_outcome events were appended"
assert_eq "$BEFORE" "$(cost_forms)" "AC8 no cost form (table, --json, --line, --markdown) changes after finding_outcome events"
assert_eq "2" "$(bash "$EVENTS" list --event finding_outcome 2>&1 | grep -c 'finding_outcome')" "AC8 list --event finding_outcome shows them"

# #1555 AC5: an event with no cause key and one with a cause read in list, cost, scoreboard
rm -f "$LOG"
printf '{"event":"developer","role":"developer","issue":9,"pr":12,"verdict":"PR_OPENED","tokens":1000,"tool_uses":3,"duration_s":9,"ts":"2026-10-01T00:00:00Z"}\n' > "$LOG"
BEFORE="$(cost_forms)"
FO='{"event":"finding_outcome","role":"orchestrator","stage":"reviewer","issue":9,"pr":12,"finding":"a.sh:1","text":"x","outcome":"fixed","note":null'
printf '%s\n' "$FO"',"ts":"2026-10-01T00:00:00Z"}' "$FO"',"cause":"test-gap","ts":"2026-10-01T00:00:00Z"}' >> "$LOG"
assert_eq "$BEFORE" "$(cost_forms)" "AC5 no cost form changes with old and new finding_outcome events"
assert_eq "2" "$(bash "$EVENTS" list --event finding_outcome 2>&1 | grep -c 'finding_outcome')" "AC5 list --event finding_outcome shows both"
assert_eq '{"reviewer": {"fixed": 2}}' "$(TALOS_PROFILE_RUNNER_OPTIONAL=1 bash "$EVENTS" scoreboard --json 2>/dev/null | python3 -I -c 'import json, sys; print(json.dumps(json.load(sys.stdin)["rows"][0]["finding_outcomes"]))')" "AC5 scoreboard --json counts both"

# ── AC9 ─────────────────────────────────────────────────────────────────────
# The run fixture of tests/talos-run-sections.sh section (l), with the real
# finding_outcome verb behind the journalling hooks stub.
cp "$TALOS_ROOT/scripts/pipeline-hooks.sh" "$GS/real-hooks.sh"
cat > "$GS/pipeline-hooks.sh" <<'TALOS_stubhooksK4nQ8vZt2w'
#!/usr/bin/env bash
printf 'hooks %s\n' "$*" >> "${STUB_DIR:?}/journal"
if [ "${1:-}" = finding_outcome ]; then exec bash "$(dirname "$0")/real-hooks.sh" "$@"; fi
cat > "${STUB_DIR:?}/hooks.stdin"
exit 0
TALOS_stubhooksK4nQ8vZt2w
fo_fixture() {  # $1 = the developer's final message line after the PR URL; $2 = the reviewer's second message
  reset_stubs
  LEASE_RESET
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true}, "pr": {"draft": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$SANDBOX/talos.pipeline.json"
  draft_collect reviewer
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'https://github.com/acme/widget/pull/12\n%s\n' "$1" > "$STUB_DIR/message.developer"
  cat > "$STUB_DIR/hook.developer.1" <<'HOOK'
printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"
HOOK
  printf 'CHANGES: 2 findings\n- [Important] scripts/a.sh:3 — the first %s\n- [Important] scripts/b.sh:9 — the second %s\n' \
    '[cause=timer-expiry; fix=cancel; test=reload-once]' '[cause=byte-limit; fix=count-bytes; test=long-name]' > "$STUB_DIR/message.reviewer.1"
  printf '%s\n' "$2" > "$STUB_DIR/message.reviewer.2"
  rm -f "$LOG"
}

fo_fixture 'FINDING scripts/a.sh:3 intentional: kept on purpose' 'APPROVED: the new head is fine'
TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 rn --max-iterations 2
assert_eq "0" "$RC" "AC9 the run exits 0"
assert_eq "1" "$(grep -c '^agent developer$' "$STUB_DIR/journal")" "AC9 the fixture ran one developer fix round"
assert_eq "unresolved,unresolved,unknown,unknown" "$(outcomes)" "AC9 neither developer claims nor silence resolve findings"
assert_eq "<absent>" "$(field 1 note)" "AC9 private explanations stay out of history"
assert_eq "reviewer" "$(field 1 stage)" "AC9 the stage is the reviewer"
assert_eq "9" "$(field 1 issue)" "AC9 the issue is the run's"
assert_eq "12" "$(field 1 pr)" "AC9 the pr is the run's"

fo_fixture 'fixed both' 'APPROVED: the new head is fine'
TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 rn --max-iterations 1
assert_eq "unresolved,unresolved" "$(outcomes)" "AC9 first-round findings survive restart"

fo_fixture 'FINDING scripts/a.sh:3 fixed environment: a flaky runner' 'APPROVED: the new head is fine'
TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 rn --max-iterations 2
assert_eq 'environment' "$(field 3 cause)" "AC3 talos.sh run records the developer marker's cause on the finding_outcome event"

for V in RESTAMP_PASS RESTAMP_FAIL; do
  fo_fixture 'fixed both' "$V: restamp"
  TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 rn --max-iterations 2
  assert_eq "unresolved,unresolved" "$(outcomes)" "AC9 a reviewer $V verdict after the first round adds no event"
done

finish
