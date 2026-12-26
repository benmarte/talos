#!/usr/bin/env bash
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
s="$TALOS_ROOT/scripts"
profile="$(tr '\n' ' ' < "$TALOS_ROOT/agents/developer.md" | tr -s ' ')"
for risk in 'characters vs UTF-8 bytes' 'retry after a state change' 'test evidence or an explicit gap'; do
  assert_contains "$profile" "$risk" "AC31 developer risk check: $risk"
done
export TALOS_DISPATCH_ID=1 TALOS_DISPATCH_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa TALOS_RESULT_CONTEXT=policy
for role in reviewer security adversarial; do
  verdict=CLEAR; [ "$role" != reviewer ] || verdict=APPROVED
  judge() {
    printf '{"version":1,"role":"%s","dispatch":"1","head":"%s","verdict":"%s","summary":"ok","evidence":["%s"]}' "$role" "$TALOS_DISPATCH_SHA" "$verdict" "$1" > "$SANDBOX/result"
    python3 -I -B "$s/talos_result.py" validate "$role" "$verdict" "$SANDBOX/result" "$SANDBOX/body" header >/dev/null 2>&1
  }
  judge 'looks fine'
  assert_eq 1 "$?" "AC32 $role cannot approve without coverage"
  judge "Coverage $TALOS_DISPATCH_SHA | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload"
  assert_eq 0 "$?" "AC32 $role accepts head-bound evidence"
  judge "Coverage bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload"
  assert_eq 1 "$?" "AC32 $role coverage of another head is refused"
done

# A repeated finding after a new head is the same judgment: head-bound evidence
# lines are no part of its fingerprint, so the non-converging stop still fires.
B=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
fingerprint() {  # <head> <finding>
  local head="$1" finding="$2"
  printf '{"version":1,"role":"reviewer","dispatch":"1","head":"%s","verdict":"CHANGES","summary":"ok","evidence":["%s","Coverage %s | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload","Policy %s","Origin timer-expiry missed-earlier %s a:1 seen"]}' "$head" "$finding" "$head" "$head" "$head" > "$SANDBOX/result"
  TALOS_DISPATCH_SHA="$head" python3 -I -B "$s/talos_result.py" validate reviewer CHANGES "$SANDBOX/result" "$SANDBOX/body" header | awk '{print $3}'
}
K='[cause=timer-expiry; fix=cancel; test=reload-once]'
first="$(fingerprint "$TALOS_DISPATCH_SHA" "- [Important] a:1 — race $K")"
assert_eq 64 "${#first}" 'AC35 a finding has a fingerprint'
assert_eq "$first" "$(fingerprint "$B" "- [Important] a:1 — race $K")" 'AC35 the same finding at two heads has one fingerprint'
if [ "$first" != "$(fingerprint "$B" "- [Important] a:2 — other $K")" ]; then pass 'AC35 another finding has another fingerprint'; else fail 'AC35 another finding has another fingerprint'; fi

# QA evidence is never filtered: its lines all count in the fingerprint.
qa_print() {
  printf '{"version":1,"role":"qa","dispatch":"1","head":"%s","verdict":"FAIL","summary":"ok","evidence":["AC1 fails","%s"]}' "$TALOS_DISPATCH_SHA" "$1" > "$SANDBOX/result"
  python3 -I -B "$s/talos_result.py" validate qa FAIL "$SANDBOX/result" "$SANDBOX/body" header | awk '{print $3}'
}
if [ "$(qa_print 'Coverage of the retry path fails')" != "$(qa_print 'Coverage of the reload path fails')" ]; then pass 'AC35 QA evidence is never filtered'; else fail 'AC35 QA evidence is never filtered'; fi

# A refused approval says which line it needs: a repo's own role profile cannot know it.
format="Coverage $TALOS_DISPATCH_SHA | behavior=file:line result | callers=file:line result | boundary=file:line result | edges=file:line result"
printf '{"version":1,"role":"reviewer","dispatch":"1","head":"%s","verdict":"APPROVED","summary":"ok","evidence":["looks fine"]}' "$TALOS_DISPATCH_SHA" > "$SANDBOX/result"
assert_contains "$(python3 -I -B "$s/talos_result.py" validate reviewer APPROVED "$SANDBOX/result" "$SANDBOX/body" header 2>&1)" "$format" 'AC32 a refused structured approval states the format'
assert_contains "$(python3 -I -B "$s/talos_review.py" coverage "$SANDBOX/no-body" "$TALOS_DISPATCH_SHA" 2>&1)" "$format" 'AC32 a refused approval with no body states the format'

# A re-stamp posts an approval too, so its prompt must ask for the evidence.
assert_contains "$(cat "$TALOS_ROOT/templates/prompts/restamp.md")" 'add `--body-file -`; the body carries this head'\''s `Coverage` line' 'AC32 a re-stamp is told to send its coverage'

eval "$(sed -n "/^_TALOS_DATA_PY='/,/^'\$/p; /^_TALOS_PRIOR_PY=/,/^'\$/p" "$s/talos.sh")"
for role in reviewer security adversarial; do
  printf '%s findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\n- [Important] %s:1 — repro reload %s [cause=timer-expiry; fix=cancel; test=reload-once]\nEND_DATA_abcdefghijklmnopqrstuvwx\n\n' "$role" "$role" "$role"
done > "$SANDBOX/reports"
printf 'reviewer findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\n- [Important] reviewer:1 — unrelated [cause=unknown; fix=unknown; test=unknown]\n- [Important] reviewer:1 — conflict [cause=timer-expiry; fix=restart; test=reload-once]\nEND_DATA_abcdefghijklmnopqrstuvwx\n' >> "$SANDBOX/reports"
python3 -I -B -c "$_TALOS_PRIOR_PY" "$SANDBOX/reports" "$SANDBOX/brief" "$s" developer
assert_eq 3 "$(grep -c '^Task ' "$SANDBOX/brief")" 'AC33 three timer reports become one task; ambiguous and conflicting reports stay separate'
for role in reviewer security adversarial; do
  assert_contains "$(cat "$SANDBOX/brief")" "repro reload $role" "AC33 retains $role repro"
done
assert_contains "$(sed '/^Task /,$d' "$SANDBOX/brief")" 'Work each Task once, checking every original repro and regression expectation; split mismatches and still answer every citation.' \
  'AC33 the fix brief says how to work its tasks, above them'

# One finding shape, one reader: the same finding from every review role goes
# through validate, brief and record, and ends as one task.
ONE='- [Important] app.py:10-20 — the timer fires twice [cause=timer-expiry; fix=cancel; test=reload-once]'
SHAPE='- [Important] <path>:<line> — <text> [cause=<slug>; fix=<slug>; test=<slug>]'
frame() { printf '%s findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\n' "$1"; cat "$2"; printf 'END_DATA_abcdefghijklmnopqrstuvwx\n\n'; }
structured() {  # <role> <verdict> <evidence...>: validate a structured result into $SANDBOX/body
  local r="$1" v="$2"; shift 2
  python3 -I -c 'import json, sys; r, v, h, *e = sys.argv[1:]; print(json.dumps(dict(version=1, role=r, dispatch="1", head=h, verdict=v, summary="one finding", evidence=e)))' \
    "$r" "$v" "$TALOS_DISPATCH_SHA" "$@" > "$SANDBOX/result"
  python3 -I -B "$s/talos_result.py" validate "$r" "$v" "$SANDBOX/result" "$SANDBOX/body" '**Agent:** x (talos)' > /dev/null 2> "$SANDBOX/validate.err"
}
record_as() {  # <role> <message-file>: append the judgment's rows to $SANDBOX/history.jsonl
  python3 -I -B -c 'import json, sys
scripts, log, role, head, message = sys.argv[1:]
sys.path.insert(0, scripts)
from talos_review import record
with open(message, encoding="utf-8") as f:
    rows = list(record(log, "acme/widget", 9, 12, role, head, f.read().splitlines(), []))
with open(log, "a") as f:
    f.writelines(json.dumps(r) + "\n" for r in rows)' "$s" "$SANDBOX/history.jsonl" "$1" "$TALOS_DISPATCH_SHA" "$2"
}
history_is() {  # <Python expression over rows>
  python3 -I -c 'import json, sys; rows = [json.loads(l) for l in open(sys.argv[1])]; print(eval(sys.argv[2]))' "$SANDBOX/history.jsonl" "$1"
}
for mode in comment structured; do
  : > "$SANDBOX/history.jsonl"; : > "$SANDBOX/reports"
  for role in reviewer security adversarial; do
    verdict=FINDINGS; [ "$role" != reviewer ] || verdict=CHANGES
    if [ "$mode" = structured ]; then
      structured "$role" "$verdict" "$ONE" "Repro by $role: reload twice"
      assert_eq 0 "$?" "AC33 $mode $role: the finding is accepted"
      cp "$SANDBOX/body" "$SANDBOX/message"
    else
      printf '**Agent:** %s (talos)\n\n**Blocked** — 1 finding\n\n%s\n  Repro by %s: reload twice\n' "$role" "$ONE" "$role" > "$SANDBOX/body"
      printf '%s: 1 finding\n%s\n' "$verdict" "$ONE" > "$SANDBOX/message"
    fi
    frame "$role" "$SANDBOX/body" >> "$SANDBOX/reports"
    record_as "$role" "$SANDBOX/message"
  done
  python3 -I -B -c "$_TALOS_PRIOR_PY" "$SANDBOX/reports" "$SANDBOX/brief" "$s" developer
  assert_eq 'Task 1 timer-expiry/cancel/reload-once: reviewer app.py:10-20, security app.py:10-20, adversarial app.py:10-20' \
    "$(grep '^Task ' "$SANDBOX/brief")" "AC33 $mode: one task with three reporters"
  assert_eq '3 1 reviewer:unresolved,security:duplicate,adversarial:duplicate' \
    "$(history_is '"%d %d %s" % (len(rows), len({r["task"] for r in rows}), ",".join(r["stage"] + ":" + r["outcome"] for r in rows))')" \
    "AC34 $mode: history holds one task with three reporters"
done

# The slug suffix is optional and a path may hold spaces: every step takes both.
PLAIN='- [Important] app.py:3 — no slugs here'
SPACED='- [Important] docs/user guide.md:7 — a stale step'
for mode in comment structured; do
  : > "$SANDBOX/history.jsonl"
  if [ "$mode" = structured ]; then
    structured security FINDINGS "$PLAIN" "$SPACED"
    assert_eq 0 "$?" "AC33 $mode: findings with no slugs and a spaced path are accepted"
    cp "$SANDBOX/body" "$SANDBOX/message"
  else
    printf '**Blocked** — 2 findings\n\n%s\n%s\n' "$PLAIN" "$SPACED" > "$SANDBOX/body"
    printf 'FINDINGS: 2\n%s\n%s\n' "$PLAIN" "$SPACED" > "$SANDBOX/message"
  fi
  frame security "$SANDBOX/body" > "$SANDBOX/reports"
  record_as security "$SANDBOX/message"
  python3 -I -B -c "$_TALOS_PRIOR_PY" "$SANDBOX/reports" "$SANDBOX/brief" "$s" developer
  assert_eq 'Task 1 independent: security app.py:3|Task 2 independent: security docs/user guide.md:7|' \
    "$(grep '^Task ' "$SANDBOX/brief" | tr '\n' '|')" "AC33 $mode: each is its own task"
  assert_eq "['unresolved', 'unresolved']" "$(history_is '[r["outcome"] for r in rows]')" "AC34 $mode: each is recorded"
done

# A blocking verdict whose findings cannot be read is never silently skipped.
for bad in 'app.py:10 the timer fires twice [cause=timer-expiry; fix=cancel; test=reload-once]' \
           '- [Important] app.py — the timer fires twice' \
           '- [Important] app.py — see b.py:10 — the timer fires twice' \
           '- [Important] a.sh:10, b.sh:20 — the timer fires twice'; do
  structured reviewer CHANGES "$bad"
  assert_eq 1 "$?" "AC33 a structured finding that does not parse is refused: ${bad%% *}"
  assert_contains "$(cat "$SANDBOX/validate.err")" "$SHAPE" 'AC33 the refusal states the finding line'
done
structured security FINDINGS "$ONE" '- [Important] app.py — a second one with no line'
assert_eq 1 "$?" 'AC33 one unreadable finding beside a readable one is refused too'
# The body names a finding as what blocks, never an evidence line that cites files.
structured reviewer CHANGES "Coverage $TALOS_DISPATCH_SHA | behavior=src/main.py:10 saves" "$ONE"
assert_eq "Blocked by: $ONE" "$(grep '^Blocked by:' "$SANDBOX/body")" 'AC35 Blocked by names a finding'
reads_brief() { python3 -I -B -c 'import sys; sys.path.insert(0, sys.argv[1]); from talos_review import brief; sys.stdout.write(brief(open(sys.argv[2], encoding="utf-8").read(), *map(eval, sys.argv[3:])))' "$s" "$SANDBOX/reports" "$@" > "$SANDBOX/brief"; }
printf '**Blocked** — 1 finding\n\n%s\n' "$ONE" > "$SANDBOX/good"
printf '**Blocked** — 1 finding\n\n- [Important] app.py — the timer fires twice\n' > "$SANDBOX/bad"
{ frame reviewer "$SANDBOX/good"; frame security "$SANDBOX/bad"; } > "$SANDBOX/reports"
reads_brief
assert_eq "$(cat "$SANDBOX/reports")" "$(cat "$SANDBOX/brief")" 'AC33 an unreadable report passes on whole and ungrouped'
: > "$SANDBOX/history.jsonl"
printf 'FINDINGS: 1\n- [Important] app.py — the timer fires twice\n' > "$SANDBOX/message"
record_as security "$SANDBOX/message"
assert_eq "['unreadable']" "$(history_is '[r["outcome"] for r in rows]')" 'AC34 history says the findings could not be read, never reviewed'

# An owner reply ends the index's frames: a report after it is never left out.
{ frame reviewer "$SANDBOX/good"; printf 'The owner answered the design question:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\nUse one lock.\nEND_DATA_abcdefghijklmnopqrstuvwx\n'; } > "$SANDBOX/reports"
reads_brief
assert_eq 1 "$(grep -c '^Task ' "$SANDBOX/brief")" 'AC33 an owner reply alone keeps the index'
{ printf '\n'; frame security "$SANDBOX/good"; } >> "$SANDBOX/reports"
reads_brief
assert_eq "$(cat "$SANDBOX/reports")" "$(cat "$SANDBOX/brief")" 'AC33 a report after an owner reply passes the batch on whole'

# The brief stays on what is open: a closed finding is named once, never a task (#1714).
{ cat "$SANDBOX/good"; printf 'Resolved stale-cache fixed %s app.py:4 cleared on save\n' "$B"; } > "$SANDBOX/closed"
frame reviewer "$SANDBOX/closed" > "$SANDBOX/reports"
reads_brief
assert_eq 'Task 1 timer-expiry/cancel/reload-once: reviewer app.py:10-20|Closed by review, not to be reworked or broken again: stale-cache fixed|' \
  "$(sed '/^Original reports/,$d' "$SANDBOX/brief" | tr '\n' '|')" '#1714 the brief lists the open task, then what the review closed'
printf '%s\n' '- [Important] app.py:4 — the cache is stale [cause=stale-cache; fix=clear; test=save-twice]' > "$SANDBOX/open"
frame security "$SANDBOX/open" >> "$SANDBOX/reports"
reads_brief
assert_eq '2 0' "$(grep -c '^Task ' "$SANDBOX/brief") $(grep -c '^Closed by review' "$SANDBOX/brief")" '#1714 a finding another role still reports is a task, not closed'
printf '%s\n' '- [Important] app.py:4 — the cache is stale [cause=stale-cache; fix=unknown; test=unknown]' > "$SANDBOX/open"
{ frame reviewer "$SANDBOX/closed"; frame security "$SANDBOX/open"; } > "$SANDBOX/reports"
reads_brief
assert_eq '2 0' "$(grep -c '^Task ' "$SANDBOX/brief") $(grep -c '^Closed by review' "$SANDBOX/brief")" 'a partly tagged finding keeps its cause open too'

# Only one clear answer closes a cause, and never a fix at the head under review.
closes() {  # <report line>...: what the brief of one finding plus these lines calls closed
  { cat "$SANDBOX/good"; printf '%s\n' "$@"; } > "$SANDBOX/closed"
  frame reviewer "$SANDBOX/closed" > "$SANDBOX/reports"
  reads_brief
  sed -n 's/^Closed by review.*: //p' "$SANDBOX/brief"
}
A="$TALOS_DISPATCH_SHA"
AT_A="Coverage $A | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload"
FIXED_A="Resolved stale-cache fixed $A app.py:4 cleared"
FIXED_B="Resolved stale-cache fixed $B app.py:4 cleared"
assert_eq 'stale-cache fixed' "$(closes "$AT_A" "$FIXED_B")" 'a fix of an earlier head is closed'
assert_eq 'stale-cache rejected' "$(closes "$AT_A" "Resolved stale-cache rejected $A app.py:4 no defect")" 'a rejection needs no new head'
assert_eq '' "$(closes "$AT_A" "$FIXED_A")" 'a fix citing the covered head is not closed'
assert_eq '' "$(closes "$FIXED_A" "<!-- talos:reviewed sha=$A -->")" 'a fix citing the reviewed head is not closed'
assert_eq '' "$(closes "$FIXED_A" "$FIXED_B")" 'two fixes with different sources are not one answer'
assert_eq '' "$(closes "$FIXED_B" "$FIXED_B")" 'a cause answered twice in one report is not closed'
closes "$FIXED_B" > /dev/null; cp "$SANDBOX/reports" "$SANDBOX/first"
closes "$AT_A" "$FIXED_A" > /dev/null; sed 's/^reviewer findings/security findings/' "$SANDBOX/reports" >> "$SANDBOX/first"
cp "$SANDBOX/first" "$SANDBOX/reports"; reads_brief
assert_eq '1 0' "$(grep -c '^Task ' "$SANDBOX/brief") $(grep -c '^Closed by review' "$SANDBOX/brief")" 'one report'\''s unclear answer leaves the cause unclosed'

# The index never leaves out a line that may be a finding: the batch goes on whole.
for line in '### [Important] b.py:2 — lost' '> - [Important] b.py:2 — lost' '1) [Important] b.py:2 — lost' \
            '- [IMPORTANT] b.py:2 — lost' 'Blocked by: - [Important] b.py:2 — lost'; do
  closes "$line" > /dev/null
  assert_eq "$(cat "$SANDBOX/reports")" "$(cat "$SANDBOX/brief")" "passed on whole: $line"
done
closes "Blocked by: $ONE" "Policy cites [Important] lines" > /dev/null
assert_eq 1 "$(grep -c '^Task ' "$SANDBOX/brief")" 'a repeated finding and an evidence line keep the index'

# Consolidation: one inspection per exact site, with every role's own obligation.
batch() {  # <role|site|cause fix test>...: one frame each; no slugs, no suffix
  local r role site c f t
  : > "$SANDBOX/reports"
  for r in "$@"; do
    IFS='|' read -r role site t <<< "$r"
    read -r c f t <<< "$t"
    printf '%s\n' "- [Important] $site — repro by $role${c:+ [cause=$c; fix=$f; test=$t]}" > "$SANDBOX/one"
    frame "$role" "$SANDBOX/one" >> "$SANDBOX/reports"
  done
}
R='reviewer|app.py:10-20|timer-expiry cancel reload-once'
S='security|app.py:10-20|lock-leak release lock-freed'
batch "$R" "$S" 'adversarial|app.py:10-20|late-timer clear reload-twice' 'security|b.py:3|open-path deny path-denied'
for off in False '"true"' 1; do
  reads_brief "$off"
  assert_eq 4 "$(grep -c '^Task ' "$SANDBOX/brief")" "consolidate=$off keeps a task per tag"
done
reads_brief True
assert_eq 'Task 1 same-site app.py:10-20: reviewer timer-expiry/cancel/reload-once, security lock-leak/release/lock-freed, adversarial late-timer/clear/reload-twice|Task 2 open-path/deny/path-denied: security b.py:3|' \
  "$(grep '^Task ' "$SANDBOX/brief" | tr '\n' '|')" 'one site is one packet with every role and tag; another site is its own task'
assert_contains "$(cat "$SANDBOX/brief")" 'one inspection, not one cause: verify every listed obligation' 'a packet claims no common cause'
assert_eq "$(cat "$SANDBOX/reports")" "$(sed '1,/^Original reports/d' "$SANDBOX/brief")" 'a packet keeps the reports verbatim'

unchanged() {  # <label>: consolidation leaves the brief of $SANDBOX/reports as it was
  reads_brief; cp "$SANDBOX/brief" "$SANDBOX/default"
  reads_brief True
  assert_eq "$(cat "$SANDBOX/default")" "$(cat "$SANDBOX/brief")" "not consolidated: $1"
}
batch "$R" 'security|app.py:10|lock-leak release lock-freed'; unchanged 'an overlapping range'
batch "$R" "$S" 'security|app.py:10-20|open-path deny path-denied'; unchanged 'two findings of one role'
batch "$R" "$S" 'adversarial|app.py:10-20|'; unchanged 'an untagged finding at the site'
batch "$R" "$S" 'adversarial|app.py:10-20|unknown clear reload-twice'; unchanged 'an unsure cause at the site'
batch "$R" 'security|app.py:10-20|timer-expiry restart reload-once'; unchanged 'one cause with two fixes'
batch "$R" "$S" 'adversarial|b.py:3|timer-expiry cancel reload-once'; unchanged 'a cause at two sites'
assert_contains "$(cat "$SANDBOX/brief")" 'Task 1 timer-expiry/cancel/reload-once: reviewer app.py:10-20, adversarial b.py:3' 'exact tags still group across sites'
batch "$R" "$S" 'adversarial|b.py:3|timer-expiry unknown unknown'; unchanged 'a cause partly tagged at another site'
batch "$R" "$S"; frame adversarial "$SANDBOX/bad" >> "$SANDBOX/reports"; unchanged 'an unreadable report'
batch "$R" "$S"; printf 'adversarial findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\ncut off\n' >> "$SANDBOX/reports"; unchanged 'a frame with no end'
batch "$R" "$S"; { printf 'The owner answered:\nUse one lock.\n\n'; frame adversarial "$SANDBOX/good"; } >> "$SANDBOX/reports"; unchanged 'a report after an owner reply'

# A disabled role adds no requirement: only the enabled review is asked for.
use_stubs
approval() {  # <roles members>: the merge gate's missing roles with only a reviewer approval
  github_leg gh ",\"roles\": {\"qa\": false, \"docs\": false$1}"
  STUB_PR_HEAD_SHA="$TALOS_DISPATCH_SHA" STUB_PR_LABELS_JSON='[{"name":"review:approved"}]' \
    STUB_PR_COMMENTS_JSON="[{\"body\":\"<!-- talos:approval sha=$TALOS_DISPATCH_SHA role=reviewer -->\"}]" \
    bash "$s/pipeline-vcs.sh" check-approval-sha 9 --require-roles --stale-list 2>/dev/null | sed -n 's/^missing role=\([a-z]*\) .*/\1/p'
}
assert_eq security "$(approval '')" 'AC32 control: an enabled role without evidence is required'
assert_eq '' "$(approval ', "security": false')" 'AC32 a disabled role adds no requirement'

# A repo's own role profile cannot know the finding shape: the prompt states it.
mkdir -p "$SANDBOX/tmp"
for role in reviewer security adversarial; do
  out="$(TMPDIR="$SANDBOX/tmp" STUB_PR_HEAD_SHA="$TALOS_DISPATCH_SHA" bash "$s/talos.sh" prompt "$role" --issue 1722 --pr 9 2>/dev/null)"
  assert_contains "$(cat "${out#prompt_file=}" 2>/dev/null)" "$SHAPE" "AC33 the $role prompt states the one finding shape"
done
finish
