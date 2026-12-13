#!/usr/bin/env bash
# test-planner-driver-1127.sh -- the code driver runs the planner stage (#1127).
#   AC1  roles.planner on github/gitlab/azure is ORCHESTRATOR=code, no stderr line
#   AC3  `pipeline-next.py plan-parse` turns a valid plan into one JSON object
#   AC4  it refuses every unusable plan with one `plan-invalid reason=<word>` line
#   AC5  one epic in, its sub-issues out (labels, bodies, epic label, comment)
#   AC6  `done planner` is accepted and the stage reaches the events log
#   AC7  an unparseable plan creates nothing and blocks with an owner question
#   AC8  a failed create-issue closes what the pass made and blocks
#   AC9  open `epic:<N>` issues (or an unreadable list) block before any dispatch
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

TALOS="$TALOS_ROOT/scripts/talos.sh"
NEXT_PY="$TALOS_ROOT/scripts/pipeline-next.py"
ERR="$SANDBOX/stderr"
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LOG="$SANDBOX/.git/talos/events.jsonl"

# ── AC1: env ─────────────────────────────────────────────────────────────────
for provider in github gitlab azure; do
  printf '{"vcs": {"provider": "%s", "repo": "acme/widget"}, "roles": {"planner": true}}' "$provider" > "$PIPELINE_CONFIG"
  OUT="$(bash "$TALOS" env 2>"$ERR")"
  assert_eq "ORCHESTRATOR=code" "$(printf '%s\n' "$OUT" | grep '^ORCHESTRATOR=')" "AC1 $provider with roles.planner prints ORCHESTRATOR=code"
  assert_eq "0" "$(grep -c 'roles\.planner' "$ERR")" "AC1 $provider with roles.planner has no stderr line naming it"
done

# ── AC2, AC10: what must not change ──────────────────────────────────────────
printf '{"vcs": {"provider": "file"}, "roles": {"planner": true}}' > "$PIPELINE_CONFIG"
OUT="$(bash "$TALOS" env 2>"$ERR")"
assert_eq "ORCHESTRATOR=llm" "$(printf '%s\n' "$OUT" | grep '^ORCHESTRATOR=')" "AC2 vcs.provider file with roles.planner prints ORCHESTRATOR=llm"
assert_eq "1" "$(grep -c 'execution\.orchestrator.*vcs\.provider' "$ERR")" "AC2 one stderr line names vcs.provider"
printf '{"vcs": {"provider": "github"}, "roles": {"planner": true}, "execution": {"orchestrator": "llm"}}' > "$PIPELINE_CONFIG"
OUT="$(bash "$TALOS" env 2>"$ERR")"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c '^ref=planner$')" "AC10 under the LLM loop env still prints ref=planner"
act="$(sed -n '/^## Act path$/,$p' "$TALOS_ROOT/skills/pipeline/refs/planner.md")"
for want in 'prompt planner --issue <N>' 'do not call it for this stage' \
  'cat > .talos/planner-sub-issue.body' '--add pipeline:epic-decomposed --remove pipeline:confirmed --remove pipeline:ready' \
  'epic decomposed into K sub-issues'; do
  assert_contains "$act" "$want" "AC10 the Act path of refs/planner.md still says: $want"
done

# ── AC3: the parser ──────────────────────────────────────────────────────────
parse() {  # $1 = the planner's final message
  OUT="$(printf '%s\n' "$1" | python3 -I "$NEXT_PY" plan-parse 2>"$ERR")"
  RC=$?
}
canon() { python3 -I -c 'import json, sys; print(json.dumps(json.loads(sys.argv[1]), sort_keys=True))' "$1" 2>/dev/null; }

GOOD='Some notes before the plan.
  PLAN:
1. Add the parser
   Context: Parse the plan
   of the planner.

2. Add the act path
   Context: Create the sub-issues.
   Depends on: 1

3. Add the docs note
   Context: Document it.
   Batch into: 1

4. Add the wiring
   Context: Wire it.
   Depends on: 1, 2'
parse "$GOOD"
assert_eq "0" "$RC" "AC3 a valid plan exits 0"
WANT='{"tasks": [
 {"i": 1, "title": "Add the parser", "context": "Parse the plan of the planner.", "depends_on": [], "batch_into": null},
 {"i": 2, "title": "Add the act path", "context": "Create the sub-issues.", "depends_on": [1], "batch_into": null},
 {"i": 3, "title": "Add the docs note", "context": "Document it.", "depends_on": [], "batch_into": 1},
 {"i": 4, "title": "Add the wiring", "context": "Wire it.", "depends_on": [1, 2], "batch_into": null}]}'
assert_eq "$(canon "$WANT")" "$(canon "$OUT")" "AC3 a valid plan prints the tasks as one JSON object in plan order"
assert_eq "1" "$(printf '%s\n' "$OUT" | wc -l | tr -d ' ')" "AC3 the object is one line"

# ── AC4: refusals ────────────────────────────────────────────────────────────
task() {  # <i> [<extra field line>]
  printf '%s. Add part %s\n   Context: Part %s.\n' "$1" "$1" "$1"
  [ -z "${2:-}" ] || printf '   %s\n' "$2"
}
plan() { printf 'PLAN:\n'; printf '%s\n' "$@"; }
refused() {  # $1 = label, $2 = the message
  parse "$2"
  [ "$RC" -ne 0 ]; assert_eq "0" "$?" "AC4 $1: non-zero exit"
  assert_eq "" "$OUT" "AC4 $1: nothing on stdout"
  assert_eq "1" "$(wc -l < "$ERR" | tr -d ' ')" "AC4 $1: one stderr line"
  assert_eq "1" "$(grep -cE '^plan-invalid reason=[a-z-]+$' "$ERR")" "AC4 $1: the line is plan-invalid reason=<word>"
}
eleven="$(printf 'PLAN:\n'; for i in 1 2 3 4 5 6 7 8 9 10 11; do task "$i"; done)"
ten="$(printf 'PLAN:\n'; for i in 1 2 3 4 5 6 7 8 9 10; do task "$i"; done)"
parse "$ten"
assert_eq "0" "$RC" "AC4 control: 10 tasks are accepted"
refused "no PLAN: line" "$(task 1)"
refused "zero tasks" "PLAN:"
refused "more than 10 tasks" "$eleven"
refused "numbering starts at 2" "$(plan "$(task 2)")"
refused "numbering has a gap" "$(plan "$(task 1)" "$(task 3)")"
refused "numbering repeats" "$(plan "$(task 1)" "$(task 1)")"
refused "an empty title" "$(plan "1." "   Context: x.")"
refused "Depends on a missing index" "$(plan "$(task 1)" "$(task 2 'Depends on: 7')")"
refused "Depends on itself" "$(plan "$(task 1)" "$(task 2 'Depends on: 2')")"
refused "Depends on a later index" "$(plan "$(task 1 'Depends on: 2')" "$(task 2)")"
refused "Depends on that is no index" "$(plan "$(task 1)" "$(task 2 'Depends on: the first one')")"
refused "Batch into a missing index" "$(plan "$(task 1)" "$(task 2 'Batch into: 0')")"
refused "Batch into a later index" "$(plan "$(task 1 'Batch into: 2')" "$(task 2)")"
refused "a lead that is a member" "$(plan "$(task 1)" "$(task 2 'Batch into: 1')" "$(task 3 'Batch into: 2')")"
refused "a member with Depends on" "$(plan "$(task 1)" "$(task 2)" "$(printf '%s\n   Depends on: 2\n' "$(task 3 'Batch into: 1')")")"
refused "5 members on one lead" "$(plan "$(task 1)" "$(for i in 2 3 4 5 6; do task "$i" 'Batch into: 1'; done)")"
parse "$(plan "$(task 1)" "$(for i in 2 3 4 5; do task "$i" 'Batch into: 1'; done)")"
assert_eq "0" "$RC" "AC4 control: 4 members on one lead are accepted"
refused "a task in another shape after the plan" "$(plan "$(task 1)" "**2. Add part 2**")"
refused "a title that is a provider flag" "$(plan "1. --dry-run")"
# The Azure CLI reads a file for an argument `@<file>` or `<key>=@<file>`.
refused "a title that is an Azure CLI file reference" "$(plan "1. @/etc/hosts")"
assert_eq "plan-invalid reason=title-at-file" "$(cat "$ERR")" "AC4 a title that is @<file>: the reason is title-at-file"
refused "a title with a key=@file reference" "$(plan "1. note=@/etc/hosts")"
assert_eq "plan-invalid reason=title-at-file" "$(cat "$ERR")" "AC4 a title that is <key>=@<file>: the reason is title-at-file"
parse "$(plan "1. Bump @types/node, notes @ docs")"
assert_eq "0" "$RC" "AC4 control: a title with an @ elsewhere is accepted"

# ── the run fixture ──────────────────────────────────────────────────────────
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "roles": {"planner": true}, "issues": {"max_parallel": 1, "claim": false}}' > "$PIPELINE_CONFIG"
export STUB_PR_LIST='[]'
export STUB_CURRENT_USER=talos-test-bot
export STUB_ISSUE_TITLE='Epic: the planner'
export STUB_ISSUE_BODY='Split this epic.'
export STUB_ISSUE_LABELS_JSON='[{"name":"pipeline:confirmed"},{"name":"epic"}]'
EPIC_ITEM='{"number":5,"title":"Epic: the planner","labels":[{"name":"pipeline:confirmed"},{"name":"epic"}],"body":"Split this epic.","user":{"login":"talos-test-bot"}}'
export STUB_ISSUE_LIST="[$EPIC_ITEM]"
export RUNNER_LOG="$SANDBOX/runner.log"
export STUB_CLAUDE_TEXT_FILE="$SANDBOX/planner.msg"
export STUB_PROMPT_DIR="$SANDBOX/prompts"; mkdir -p "$STUB_PROMPT_DIR"
export STUB_ISSUE_COUNTER_FILE="$SANDBOX/issue.counter"

PLAN_MSG='PLAN:
1. Add the parser
   Context: Parse the plan.

2. Add the act path
   Context: Create the sub-issues.
   Depends on: 1

3. Add the docs note
   Context: Document it.
   Batch into: 1'

fresh() {  # $1 = the planner's final message
  : > "$GH_LOG"; : > "$RUNNER_LOG"; rm -f "$LOG"
  rm -f "$STUB_PROMPT_DIR/claude.prompt"
  reset_leases
  printf '101\n' > "$STUB_ISSUE_COUNTER_FILE"
  printf '%s\n' "$1" > "$STUB_CLAUDE_TEXT_FILE"
}
run_epic() {  # extra `run` arguments
  OUT="$(bash "$TALOS" run --issue 5 "$@" 2>"$ERR")"
  RC=$?
}
agents() { grep -c '^CLAUDE ARGS' "$RUNNER_LOG"; }

# gh_writes <what> [<n>]: read the gh log.
#   creates      one JSON line per create-issue payload, in order
#   added <n>    labels added to issue n     removed <n>  labels removed from it
#   comments <n> one JSON string per comment posted on issue n
#   closed       the numbers of the issues PATCHed to closed (attempts)
gh_writes() {
  python3 -I -c '
import json, re, sys
from urllib.parse import unquote
what, n = sys.argv[2], (sys.argv[3] if len(sys.argv) > 3 else "")
for line in open(sys.argv[1], encoding="utf-8", errors="replace"):
    m = re.match(r"api -i -X (\w+) .*?repos/[^/ ]+/[^/ ]+/(\S+?)(?: <payload>)?(?: payload=(.*))?$", line.rstrip("\n"))
    if not m:
        m = re.match(r"api -i -X (\w+) .*--input <payload> \S*?repos/[^/ ]+/[^/ ]+/(\S+) payload=(.*)$", line.rstrip("\n"))
    if not m:
        continue
    method, path, raw = m.group(1), m.group(2), m.group(3)
    body = json.loads(raw) if raw else {}
    if what == "creates" and method == "POST" and path == "issues":
        print(json.dumps(body))
    elif what == "added" and method == "POST" and path == "issues/%s/labels" % n:
        print("\n".join(body.get("labels", [])))
    elif what == "removed" and method == "DELETE" and path.startswith("issues/%s/labels/" % n):
        print(unquote(path.rsplit("/", 1)[1]))
    elif what == "comments" and method == "POST" and path == "issues/%s/comments" % n:
        print(json.dumps(body.get("body", "")))
    elif what == "closed" and method == "PATCH" and re.fullmatch(r"issues/[0-9]+", path) and body.get("state") == "closed":
        print(path.split("/")[1])
' "$GH_LOG" "$@"
}
create_count() { gh_writes creates | grep -c .; }
create_field() {  # <k> title|body|labels
  gh_writes creates | python3 -I -c '
import json, sys
c = [json.loads(l) for l in sys.stdin if l.strip()]
k, f = int(sys.argv[1]), sys.argv[2]
if k <= len(c):
    v = c[k - 1].get(f)
    print(",".join(v) if isinstance(v, list) else v.rstrip("\n"))' "$1" "$2"
}
events() {  # <event> -> how many events of role planner on issue 5
  python3 -I -c '
import json, sys
try:
    recs = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
except OSError:
    recs = []
print(sum(1 for r in recs if r.get("event") == sys.argv[2] and r.get("role") == "planner" and r.get("issue") == 5))' "$LOG" "$1"
}
question() { gh_writes comments 5 | grep 'talos:needs-owner'; }
assert_blocked() {  # <ac>: the AC7 end state of epic #5
  assert_contains "$(gh_writes added 5)" "pipeline:blocked" "$1 the epic gets pipeline:blocked"
  assert_not_contains "$(gh_writes added 5)" "pipeline:epic-decomposed" "$1 the epic gets no pipeline:epic-decomposed"
  assert_not_contains "$(gh_writes removed 5)" "pipeline:confirmed" "$1 the epic keeps pipeline:confirmed"
  assert_contains "$(gh_writes added 5)" "pipeline:needs-owner" "$1 the question is parked with mark-needs-owner"
  assert_contains "$(question)" "pipeline:blocked and pipeline:needs-owner" "$1 the question names both labels to remove"
  assert_contains "$OUT" "stop reason=stage-blocked role=planner" "$1 the run ends on the blocked planner"
}

# ── AC5, AC6: one epic in, three sub-issues out ──────────────────────────────
fresh "$PLAN_MSG"
run_epic --max-iterations 1
assert_eq_ctx "0" "$RC" "AC5 the run exits 0" "$(cat "$ERR")"
assert_eq "1" "$(agents)" "AC5 the planner agent is dispatched once"
assert_contains "$(cat "$STUB_PROMPT_DIR/claude.prompt" 2>/dev/null; cat "$RUNNER_LOG")" "Split this epic." "AC5 the planner prompt carries the epic body"
assert_eq "3" "$(create_count)" "AC5 exactly 3 create-issue calls"
assert_eq "Add the parser" "$(create_field 1 title)" "AC5 create 1 is sub-task 1"
assert_eq "Add the act path" "$(create_field 2 title)" "AC5 create 2 is sub-task 2"
assert_eq "Add the docs note" "$(create_field 3 title)" "AC5 create 3 is sub-task 3"
assert_eq "$(printf 'Parse the plan.\n\nPart of #5')" "$(create_field 1 body)" "AC5 sub-task 1: the Context, then Part of #5"
assert_eq "$(printf 'Create the sub-issues.\n\nPart of #5\nDepends on: #101')" "$(create_field 2 body)" "AC5 sub-task 2 depends on the number of sub-task 1"
assert_eq "$(printf 'Document it.\n\nBatched into: #101\nPart of #5')" "$(create_field 3 body)" "AC5 sub-task 3 is batched into the number of sub-task 1"
assert_eq "pipeline:ready,epic:5" "$(create_field 1 labels)" "AC5 sub-task 1 gets pipeline:ready and epic:5"
assert_eq "epic:5" "$(create_field 2 labels)" "AC5 the dependent sub-task gets epic:5 only"
assert_eq "epic:5" "$(create_field 3 labels)" "AC5 the batch member gets epic:5 only"
assert_contains "$(gh_writes added 5)" "pipeline:epic-decomposed" "AC5 the epic gets pipeline:epic-decomposed"
assert_contains "$(gh_writes removed 5)" "pipeline:confirmed" "AC5 the epic loses pipeline:confirmed"
assert_contains "$(gh_writes removed 5)" "pipeline:ready" "AC5 the epic loses pipeline:ready too, so a ready epic is not routed again"
assert_eq '"**Planner:** decomposed into sub-issues: #101, #102, #103"' "$(gh_writes comments 5)" "AC5 one comment on the epic lists the sub-issues"
assert_eq "1" "$(events stage_complete)" "AC6 the events log has a stage_complete for role planner on issue 5"
assert_eq "1" "$(events planner)" "AC6 the run records the stage with done planner"
assert_not_contains "$OUT$(cat "$ERR")" "unknown-role" "AC6 done planner is not refused"
OUT="$(printf 'PLAN:\n' | bash "$TALOS" done planner --issue 5 --summary-file - 2>"$ERR")"; RC=$?
assert_eq "0" "$RC" "AC6 talos.sh done planner exits 0"
assert_contains "$OUT" "done=ok" "AC6 talos.sh done planner prints done=ok"

# ── AC7: a plan the parser refuses ───────────────────────────────────────────
fresh 'I would split it in three.'
run_epic
assert_eq "1" "$(agents)" "AC7 the run dispatches nothing more on the epic"
assert_eq "0" "$(create_count)" "AC7 zero create-issue calls"
assert_blocked AC7
assert_contains "$(question)" "plan-invalid reason=no-plan" "AC7 the owner question names the parse reason"
assert_contains "$(question)" "add pipeline:epic-decomposed and remove pipeline:confirmed, pipeline:ready, pipeline:blocked and pipeline:needs-owner" "AC7 splitting by hand names every label to change"
assert_eq "1" "$(events planner)" "AC7 the block is recorded with done planner"

# ── AC8: create-issue fails on sub-task 2 ────────────────────────────────────
fresh "$PLAN_MSG"
export STUB_CREATE_ISSUE_FAIL_AT=102
run_epic
assert_eq "2" "$(create_count)" "AC8 no create after the failed one"
assert_eq "101" "$(gh_writes closed)" "AC8 the sub-issue made in this pass is closed"
assert_contains "$(gh_writes comments 101)" "#5" "AC8 the close comment names the epic"
assert_blocked AC8
assert_contains "$(question)" "sub-task 2" "AC8 the owner question names the failed sub-task"
assert_not_contains "$(question)" "could not be closed" "AC8 no close failure is claimed when the close worked"
fresh "$PLAN_MSG"
export STUB_CREATE_ISSUE_FAIL_AT=103 STUB_CLOSE_ISSUE_FAIL=102
run_epic
assert_eq "101 102" "$(gh_writes closed | tr '\n' ' ' | sed 's/ $//')" "AC8 every sub-issue of the pass is tried"
assert_contains "$(question)" "could not be closed: #102" "AC8 a close that fails is named in the question"
unset STUB_CREATE_ISSUE_FAIL_AT STUB_CLOSE_ISSUE_FAIL

# ── AC9: re-run idempotency ──────────────────────────────────────────────────
fresh "$PLAN_MSG"
export STUB_ISSUE_LIST="[$EPIC_ITEM,{\"number\":101,\"title\":\"Add the parser\",\"labels\":[{\"name\":\"epic:5\"}],\"body\":\"Part of #5\"},{\"number\":88,\"title\":\"Other epic\",\"labels\":[{\"name\":\"epic:50\"}],\"body\":\"x\"}]"
run_epic
assert_eq "0" "$(agents)" "AC9 open epic:5 issues: no agent is dispatched"
assert_eq "0" "$(create_count)" "AC9 open epic:5 issues: nothing is created"
assert_blocked AC9
assert_contains "$(question)" "#101" "AC9 the owner question lists the open sub-issue"
assert_not_contains "$(question)" "#88" "AC9 another epic's sub-issue is not listed"
assert_contains "$(question)" "add pipeline:epic-decomposed and remove pipeline:confirmed, pipeline:ready, pipeline:blocked and pipeline:needs-owner" "AC9 keeping the sub-issues names every label to change"
export STUB_ISSUE_LIST="[$EPIC_ITEM]"

# An unreadable list at the pre-dispatch read: a scripts copy whose
# `list-issues` fails once the issue has been read twice (the router's read and
# the pre-dispatch one), which is after the collect.
GS="$SANDBOX/gs"
mkdir -p "$GS"
cp -R "$TALOS_ROOT/scripts" "$TALOS_ROOT/templates" "$TALOS_ROOT/agents" "$GS/"
mv "$GS/scripts/pipeline-vcs.sh" "$GS/scripts/pipeline-vcs-real.sh"
cat > "$GS/scripts/pipeline-vcs.sh" <<'TALOS_Vn7qLd2HkR9sWf4c'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "$1:${2:-}" in view-issue:5) echo x >> "$d/views" ;; esac
if [ -n "${STUB_EPIC_LABEL_FAIL:-}" ]; then
  case "$*" in "label-issue 5 --add pipeline:epic-decomposed"*) exit 1 ;; esac
elif [ "$1" = list-issues ] && [ "$(grep -c x "$d/views" 2>/dev/null)" -ge 2 ]; then
  echo failed >> "$d/list-failed"
  exit 1
fi
exec bash "$(dirname "$0")/pipeline-vcs-real.sh" "$@"
TALOS_Vn7qLd2HkR9sWf4c
export STUB_DIR="$SANDBOX/stubdir"; mkdir -p "$STUB_DIR"
fresh "$PLAN_MSG"
OUT="$(bash "$GS/scripts/talos.sh" run --issue 5 2>"$ERR")"
assert_eq "1" "$(grep -c failed "$STUB_DIR/list-failed" 2>/dev/null)" "AC9 control: the pre-dispatch list read failed"
assert_eq "0" "$(agents)" "AC9 an unreadable issue list: no agent is dispatched"
assert_eq "0" "$(create_count)" "AC9 an unreadable issue list: nothing is created"
assert_blocked AC9
assert_contains "$(question)" "could not be read" "AC9 the owner question says the list could not be read"

# The sub-issues exist but the epic cannot be labelled.
fresh "$PLAN_MSG"
OUT="$(STUB_EPIC_LABEL_FAIL=1 bash "$GS/scripts/talos.sh" run --issue 5 2>"$ERR")"
assert_eq "3" "$(create_count)" "AC7 control: an unlabelled epic: the sub-issues were created"
assert_blocked "AC7 an unlabelled epic:"
assert_contains "$(question)" "dd pipeline:epic-decomposed and remove pipeline:confirmed, pipeline:ready, pipeline:blocked and pipeline:needs-owner" "AC7 an unlabelled epic: the question names every label to change"

finish
