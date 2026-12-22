#!/usr/bin/env bash
# Exercise the CLI in a disposable checkout. No host timer or live providers.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
TALOS_HOME="$(safe_mktemp_dir "${TMPDIR:-/tmp}/quality.XXXXXXXX")" || exit 1
export TALOS_HOME PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
export RUNNER_LOG="$SANDBOX/runner.log" TZ=UTC
unset TALOS_ROLE TALOS_RUN_STARTED
mkdir -p .git/talos scorers/fit
log="$SANDBOX/.git/talos/events.jsonl"
latest="$SANDBOX/.git/talos/quality/latest.json"
script="$TALOS_ROOT/scripts/talos.sh"
quality() { out="$(bash "$script" quality "$@" 2>err)"; rc=$?; }
check() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); assert eval(sys.argv[1]),d' "$1" <<< "$out"; assert_eq_ctx 0 "$?" "$2" "$out $(cat err)"; }
printf '%s\n' '{"vcs":{"provider":"github","repo":"acme/widget"},"agents":{"profiles":{"judge-b":{"model":"judge-model-b"}}}}' > "$PIPELINE_CONFIG"
printf '%s\n' '{"roles":["developer"],"sample":100,"labels":{"good":0.75},"pass_score":0.7,"judge_profile":"judge-b"}' > scorers/fit/scorer.json
printf 'Assess correctness against the approved specification.\n' > scorers/fit/rubric.md
python3 -I - > "$log" <<'PY'
from datetime import datetime, timedelta
import json
for i, days in [(1, 16), (2, 9), (3, 4), (3, 3), (4, 2), (5, 1)]:
    print(json.dumps(dict(ts=(datetime.utcnow()-timedelta(days=days)).strftime('%Y-%m-%dT%H:%M:%SZ'),
         issue=i, pr=i+5, repo='acme/widget' if i!=5 else 'other/project', role='orchestrator', event='merged')))
PY
quality due
check 'd["status"]=="disabled"' 'never schedules itself on an existing project'
quality run --dry-run --role developer --scorer fit --limit 1
check 'd["preview"] and d["merged"]==2 and d["judging"]["selected"]==1' 'preview scopes the window, deduplicates merges and respects the cost cap'
assert_file_absent "$latest" 'preview publishes nothing'
quality run
check 'd["merged"]==2 and d["judging"]["selected"]==0' 'report-only is the default'
assert_file_exists "$latest" 'the dashboard receives a local report'
quality schedule
check 'd["schedule"]["days"]==7 and d["schedule"]["at"]=="17:00" and not d["installed"]' 'weekly schedule does not install a service implicitly'
quality due
check 'd["status"]=="not-due"' 'registration does not unexpectedly run the previous week'
anchor="$(python3 -I -c 'import datetime; print(datetime.date.today()-datetime.timedelta(days=28))')"
quality schedule --anchor "$anchor" --every-days 14 --at 00:00
quality due
check 'd["merged"]==3 and d["judging"]["selected"]==0' 'missed sprint boundaries produce one latest completed sprint'
quality due
check 'd["status"]=="not-due"' 'a second wakeup cannot publish the same sprint again'
quality disable
quality status
check 'not d["installed"] and d["schedule"] is None' 'disable removes authorization, not the report'
assert_file_exists "$latest" 'history survives disable'
for args in 'schedule --anchor 2025-01-01' 'schedule --every-days 14' 'schedule --at 25:03' 'schedule --weekday fri --anchor 2025-01-01' 'run --days 0' 'run --scorer fit' 'run --role developer --scorer ../fit' 'run --role developer --scorer fit --limit 21'; do
  quality $args
  assert_eq 2 "$rc" "reject ambiguous or unsafe input: $args"
done
assert_file_absent "$RUNNER_LOG" 'report-only and preview never launch a model'
assert_eq 0 "$(wc -c < "$GH_LOG" | tr -d ' ')" 'report-only and preview never call the provider'
export STUB_PR_LIST='[{"number":9,"state":"MERGED","title":"example","headRefName":"feat/issue-4-x","body":"Closes #4"}]'
export STUB_ISSUE_COMMENTS_JSON='[{"body":"**PM spec:**\n\nGrade the completed stage."}]'
export STUB_GH_PR_RAW=$'diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+new\n'
export STUB_CLAUDE_STDOUT='SCORE: good | handled the case' STUB_CLAUDE_EXIT=0
scheduled() { quality schedule --anchor "$anchor" --every-days 14 --at 00:00 --role developer --scorer fit --limit 1; }
scheduled
printf '\nChanged criteria\n' >> scorers/fit/rubric.md
quality due
assert_eq 1 "$rc" 'a changed rubric cannot silently spend money'
assert_file_absent "$RUNNER_LOG" 'no judge on configuration drift'
quality status
check '"completed" not in d["schedule"]' 'configuration drift does not consume the scheduled window'
scheduled
quality due
assert_eq_ctx 0 "$rc" 'real CLI scorer accepts the exact merged PR' "$out $(cat err)"
check 'd["judging"]["recorded"]==1 and d["judging"]["selected"]==1' 'a real score receipt, not just process success'
quality due
check 'd["status"]=="not-due"' 'no repeat judge after the scheduled report'
quality run --days 3 --scorer fit --role developer --dry-run
check 'd["judging"]["selected"]==0 and d["scores"]==1' 'a subsequent report counts the score without replaying it'
assert_eq 1 "$(grep -c '"event": "scorer"' "$log")" 'one advisory scorer event reaches Mission Control'
python3 -I - "$TALOS_ROOT/scripts" <<'PY'
import datetime,os,sys,time
sys.dont_write_bytecode=True
sys.path.insert(0,sys.argv[1])
from talos_quality import window
os.environ['TZ']='America/New_York'; time.tzset()
plan=dict(anchor='2026-03-06',days=7,at='17:00')
def period(now): return window(plan, datetime.datetime.fromisoformat(now).astimezone())
assert period('2026-03-06T16:59') is None
s,e=period('2026-03-13T17:00'); assert s.hour==e.hour==17 and e.timestamp()-s.timestamp()==167*3600
s,e=period('2026-11-06T17:00'); assert s.hour==e.hour==17 and e.timestamp()-s.timestamp()==169*3600
PY
assert_eq 0 "$?" 'weekly cutoffs keep the same local hour through both DST changes'
printf '{invalid JSON\\n' > "$PIPELINE_CONFIG"
quality disable
assert_eq 0 "$rc" 'project configuration errors cannot prevent a user stopping the timer'
quality status
check 'd["schedule"] is None' 'disable revokes scheduled judging even with a broken checkout'
rm -rf "$TALOS_HOME"
finish
