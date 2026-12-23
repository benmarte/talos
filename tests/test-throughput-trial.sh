#!/usr/bin/env bash
# test-throughput-trial.sh -- the throughput trial measure: an issue counts at
# its first evidenced engineering handoff, not at its merge. The driver writes
# the evidence (`engineering_handoff`), talos_throughput.py reports on it.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_RESOURCE_SLOTS

GS="$SANDBOX/gs"
mkdir -p "$GS"
cp -R "$TALOS_ROOT"/scripts/. "$GS/"
TP="$GS/talos_throughput.py"
LOG="$SANDBOX/trial.jsonl"

# ev <HH:MM> <event> <issue> [extra JSON members]: one events-log line.
ev() {
  printf '{"ts":"2026-01-01T%s:00Z","event":"%s","repo":"o/r","issue":%s%s}\n' \
    "$1" "$2" "$3" "${4:+,$4}" >> "$LOG"
}
start() { ev "$1" stage_start "$2" "\"role\":\"orchestrator\",\"stage\":\"${3:-developer}\""; }
done_() { ev "$1" stage_complete "$2" "\"role\":\"developer\",\"tokens\":$3"; }
hand() { ev "$1" engineering_handoff "$2" "\"role\":\"orchestrator\",\"pr\":$2,\"sha\":\"${3:-a1}\""; }
merged() { ev "$1" merged "$2" '"role":"orchestrator"'; }
report() { python3 -I "$TP" report --since 2026-01-01T10:00:00Z --until 2026-01-01T12:00:00Z --log "$LOG" "$@"; }
# get <report> <dotted path>: the value as compact JSON.
get() {
  printf '%s' "$1" | python3 -I -c 'import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1].split("."):
    v = v[k]
print(json.dumps(v, separators=(",", ":")))' "$2" 2>/dev/null
}

# ── AC61: the primary metric ─────────────────────────────────────────────────
for n in 1 2 3 4; do start 10:00 "$n"; done_ 10:20 "$n" 100; hand 10:30 "$n"; done
start 10:00 5                                  # local work still pending
start 10:00 6 reviewer
ev 10:10 qa 6 '"role":"qa","verdict":"PASS"'   # verdicts and a ready flag only
ev 10:11 pr-opened 6 '"role":"orchestrator"'
R="$(report)"
assert_eq "4" "$(get "$R" engineering.completed)" "AC61 four issues waiting on CI count with zero merges"
assert_eq "2.0" "$(get "$R" engineering.per_hour)" "AC61 the rate is per wall-clock hour of the window"
assert_eq "0" "$(get "$R" delivered.count)" "AC61 nothing is delivered before a merge"
assert_eq '["o/r#5","o/r#6"]' "$(get "$R" pending)" "AC61 pending work, a PR and a verdict are not proof"

hand 10:40 1 a2; hand 10:50 1 a3; merged 11:00 1; hand 11:10 1 a4   # repeats and a later merge
merged 11:00 7                                 # merged, never evidenced
R="$(report)"
assert_eq "4" "$(get "$R" engineering.completed)" "AC61 repeated handoffs, new heads and the merge count once"
assert_eq '["o/r#7"]' "$(get "$R" unknown)" "AC61 a merge with no handoff evidence is unknown"

# The emitter: which routed PR states are candidates.
pr() {  # <n> <stage> [extra JSON members]
  printf '{"n":%s,"issue":%s,"head":"a%s","owner":false,"stage":"%s"%s}' "$1" "$1" "$1" "$2" "${3:+,$3}"
}
STATE="$SANDBOX/state.json"
printf '{"prs":[%s,%s,%s,%s,%s,%s,%s]}' "$(pr 8 ready)" "$(pr 9 ci)" "$(pr 10 reviewer)" \
  "$(pr 11 blocked)" "$(pr 12 ci '"owner":true')" "$(pr 13 human-merge)" "$(pr 14 qa)" > "$STATE"
EMITTED="$SANDBOX/emitted.jsonl"
: > "$EMITTED"
emit() { python3 -I "$TP" handoffs "$STATE" --log "$EMITTED" --repo o/r --leased 13 "$@"; }
issues() { python3 -I -c 'import json, sys; print(" ".join(str(json.loads(l)["issue"]) for l in sys.stdin))'; }
assert_eq "8 9" "$(emit | issues)" \
  "AC61 stale approvals, blocked, owner-held and leased PRs are not handed off"
assert_eq "8 9 14" "$(emit --qa-after-ci | issues)" "AC61 QA that waits on CI is a handoff"
emit >> "$EMITTED"
assert_eq "" "$(emit)" "AC61 the same head is handed off once"
# A failed head is not evidence again until it moves or the failed gate passes.
# rec <event> <issue> [extra JSON members]: one later record in the emitter's log.
rec() { printf '{"ts":"2099-01-01T00:00:00Z","event":"%s","repo":"o/r","issue":%s%s}\n' "$1" "$2" "${3:+,$3}" >> "$EMITTED"; }
only() { printf '{"prs":[%s]}' "$1" > "$STATE"; emit | issues; }
rec queue_eject 8 '"sha":"a8"'; rec stage_start 8 '"stage":"developer"'
assert_eq "" "$(only "$(pr 8 merge)")" "AC61 an ejected head is not handed off when its fix round changed nothing"
assert_eq "8" "$(only "$(pr 8 merge | sed 's/"a8"/"b8"/')")" "AC61 a new head after the fix round is evidence again"
rec stage_start 9 '"stage":"developer"'
assert_eq "" "$(only "$(pr 9 ci)")" "AC61 a developer round alone does not make its head evidence again"
for n in 'reviewer CHANGES APPROVED' 'security RESTAMP_FAIL RESTAMP_PASS' 'docs RESTAMP_FAIL -'; do
  read -r role bad good <<< "$n"
  : > "$EMITTED"; printf '{"prs":[%s]}' "$(pr 8 ci)" > "$STATE"; emit >> "$EMITTED"
  rec "$role" 8 "\"verdict\":\"$bad\""; rec stage_start 8 '"stage":"developer"'
  assert_eq "" "$(only "$(pr 8 ci)")" "AC61 a $role $bad stands against its head"
  if [ "$good" = - ]; then rec "$role" 8; else rec "$role" 8 "\"verdict\":\"$good\""; fi
  assert_eq "8" "$(only "$(pr 8 ci)")" "AC61 a passing $role re-run makes that head evidence again"
done

# Work the routed stage does not show: the roles still open on the head.
printf '{"prs":[%s,%s]}' "$(pr 20 ready '"open":["qa"]')" "$(pr 21 qa '"open":["qa","reviewer"]')" > "$STATE"
assert_eq "" "$(emit | issues)" "AC61 QA that runs locally after ready is pending work, not a handoff"
assert_eq "20" "$(emit --qa-after-ci | issues)" "AC61 QA ahead of open reviews is not a handoff"
{
  emit --qa-after-ci
  printf '{"ts":"2099-01-01T00:00:00Z","event":"qa","role":"qa","verdict":"FAIL","repo":"o/r","issue":20}\n'
} > "$SANDBOX/qafail.jsonl"
again() { python3 -I "$TP" handoffs "$STATE" --log "$SANDBOX/qafail.jsonl" --repo o/r --qa-after-ci | issues; }
assert_eq "" "$(again)" "AC61 a QA FAIL is not handed off again while QA is open on the same head"
printf '{"ts":"2099-01-01T00:00:00Z","event":"qa","role":"qa","verdict":"PASS","repo":"o/r","issue":20}\n' >> "$SANDBOX/qafail.jsonl"
printf '{"prs":[%s]}' "$(pr 20 merge)" > "$STATE"
assert_eq "20" "$(again)" "AC61 a passed QA on that head is evidence again"

# The router names the roles with no current approval on the head.
out="$(python3 -I - "$GS" <<'TALOS_routerprobeQm4tZx8Kd'
import importlib, sys
sys.path.insert(0, sys.argv[1])
m = importlib.import_module("pipeline-next")


class Roles:
    qa_last = False
    when, required_when = {}, None

    def active_pr(self, *a):
        return ["qa", "reviewer"]


m.flow = lambda: Roles()
m.vcs = lambda verb, *a, **kw: (0, "", "")
for n, draft, labels in ((4, True, {"review:approved"}), (5, False, set())):
    m.opts = {"pr-draft": "true"}
    m.listed_draft[n] = draft
    print(m.next_stage(n, labels, set(), {"qa", "reviewer"}), ",".join(m.open_roles[n]))
TALOS_routerprobeQm4tZx8Kd
)"
assert_eq "$(printf 'ready qa\nqa qa,reviewer')" "$out" "AC61 the roles with no current approval are named"

# The driver writes the evidence while it routes: the real collect, router and
# provider verbs over PR 109 (issue 9), with a small fake GitHub behind `gh`.
export TALOS_RETRY_SLEEP_SCALE=0 GH_WORLD="$SANDBOX/world.json" TMPDIR="$SANDBOX/tmp"
mkdir -p "$SANDBOX/bin" "$TMPDIR"
cat > "$SANDBOX/bin/gh" <<'TALOS_ghfakeHs7pLq3Nd'
#!/usr/bin/env python3
import json, os, re, sys

argv = sys.argv[1:]
if argv[:2] == ["auth", "token"]:
    print("stub-token")
    sys.exit(0)
if argv[:2] != ["api", "-i"]:
    sys.exit(1)
method, path, i = "GET", "", 2
while i < len(argv):
    if argv[i] in ("-X", "-H", "--input"):
        method = argv[i + 1] if argv[i] == "-X" else method
        i += 2
    else:
        path, i = argv[i], i + 1
world = json.load(open(os.environ["GH_WORLD"]))
rest = re.sub(r"^repos/[^/]+/[^/]+/?", "", path)
sha = "%040x" % 9
repo = {"full_name": "o/r"}
ROLES = {"qa:pass": "qa", "docs:done": "docs", "review:approved": "reviewer", "security:approved": "security"}
pr = {"number": 109, "title": "PR", "state": "open", "draft": world["draft"], "body": "Closes #9",
      "head": {"ref": "fix/issue-9-x", "sha": sha, "repo": repo}, "base": {"ref": "main", "repo": repo},
      "labels": [{"name": l} for l in world["labels"]]}
issue = {"number": 9, "title": "t", "body": "- [ ] AC1. x (test)", "labels": [], "state": "open",
         "user": {"login": "tester"}, "assignees": [{"login": "tester"}]}
status, body = 200, None
if rest.startswith("pulls?"):
    body = [pr]
elif rest == "pulls/109":
    # Each read takes the next answer; the last one repeats.
    seen = world["mergeable"]
    body = dict(pr, mergeable=seen[0])
    if len(seen) > 1:
        world["mergeable"] = seen[1:]
        json.dump(world, open(os.environ["GH_WORLD"], "w"))
elif rest.startswith("pulls/109/files"):
    body = []
elif rest.startswith("issues?"):
    body = [issue]
elif rest.startswith("issues/109/comments"):
    texts = ["ok\n<!-- talos:approval sha=%s role=%s -->" % (sha, ROLES[l]) for l in world["labels"]]
    body = [{"id": k, "body": b, "user": {"login": "tester"}, "created_at": "2026-01-01T00:00:00Z"}
            for k, b in enumerate(texts + world["comments"], 1)]
elif rest.startswith("issues/9/comments"):
    body = []
elif rest == "issues/9":
    body = issue
elif rest.startswith("commits/%s/check-runs" % sha):
    if world["checks"] == "unreadable":
        status = 500
    else:
        done = world["checks"] != "pending"
        body = {"total_count": 1, "check_runs": [{"id": 1, "name": "ci", "status": "completed" if done else "queued",
                                                  "conclusion": world["checks"] if done else None}]}
elif rest.startswith("commits/%s/status" % sha):
    body = {"state": "pending", "statuses": []}
elif rest == "user":
    body = {"login": "tester"}
if body is None:
    status, body = (status if status != 200 else 404), {"message": "stub"}
sys.stdout.write("HTTP/2.0 %d X\r\nContent-Type: application/json\r\n\r\n%s" % (status, json.dumps(body)))
if status >= 400:
    sys.stderr.write("gh: stub (HTTP %d)\n" % status)
    sys.exit(1)
TALOS_ghfakeHs7pLq3Nd
chmod +x "$SANDBOX/bin/gh"
export PATH="$SANDBOX/bin:$PATH"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
ALL="qa:pass docs:done review:approved security:approved"
NOQA="docs:done review:approved security:approved"

# world <draft> <labels> <checks> [mergeable answers, JSON] [extra PR comment]
world() {
  python3 -I -c 'import json, sys
draft, labels, checks, mergeable, comment = sys.argv[1:6]
json.dump({"draft": draft == "true", "labels": labels.split(), "checks": checks, "mergeable": json.loads(mergeable),
           "comments": [comment] if comment else []}, open(sys.argv[6], "w"))' \
    "$1" "$2" "$3" "${4:-[true]}" "${5:-}" "$GH_WORLD"
  printf '{"vcs":{"provider":"github","repo":"o/r"},"base_branch":"main","markers":{"verify_authors":false},"merge":{"auto":true,"required_checks":["ci"]},"verify":{"qa_mode":"ci"},"roles":{"adversarial":false},"pr":{"draft":%s}}' \
    "$1" > "$PIPELINE_CONFIG"
  rm -f "${SANDBOX:?}/.git/talos/events.jsonl"
}
next_() {
  rm -f "${SANDBOX:?}/.git/talos-lease.ledger"   # a leased issue is never a candidate
  ANSWER="$(bash "$GS/talos.sh" next 2>"$SANDBOX/err")"
}
# recorded: the stage of every handoff in the events log.
recorded() {
  python3 -I -c 'import json, os, sys
lines = open(sys.argv[1]) if os.path.exists(sys.argv[1]) else []
print(" ".join(r["stage"] for r in map(json.loads, lines) if r["event"] == "engineering_handoff"))' \
    "$SANDBOX/.git/talos/events.jsonl"
}
# proof <expected stage|none> <label> <world arguments...>
proof() {
  local want="$1" label="$2"
  shift 2
  world "$@"
  next_
  [ "$want" != none ] || want=""
  assert_eq_ctx "$want" "$(recorded)" "AC61 $label" "answer: $ANSWER | $(cat "$SANDBOX/err")"
}

proof ready "a draft whose CI has not run is handed off" true "$ALL" pending
proof none "a draft with a red required check is not" true "$ALL" failure
proof ci "a ready PR waiting on CI is handed off" false "$ALL" pending
proof none "failed checks read at ci is not proof" false "$ALL" unreadable
proof qa "QA that waits on CI is handed off" false "$NOQA" pending
proof none "a red required check at qa is not proof" false "$NOQA" failure
proof none "a failed checks read at qa is not proof" false "$NOQA" unreadable
proof none "a PR that conflicts with its base is not handed off" false "$ALL" success '[false]'
proof none "an unknown mergeability is not proof" false "$ALL" success '[null]'
proof none "a PR built from an older spec is not handed off" false "$ALL" success '[true]' \
  $'spec: key=spec-0000000000000000\n<!-- talos:spec -->'
# The head and base just moved: the first read says null, and this pass merges.
proof merge "mergeability asked again before the merge answer records the handoff" false "$ALL" success '[null, true]'
assert_eq "action=merge pr=109 issue=9" "$ANSWER" "AC61 and that pass answers merge"
next_
assert_eq "merge" "$(recorded)" "AC61 the driver records a head once"
assert_eq "" "$(bash "$GS/pipeline-events.sh" cost --issue 9 2>/dev/null | grep orchestrator)" \
  "AC61 a handoff record is not counted as a stage run"
# `run` collects first and caches the state its first `next` answers from.
world false "$ALL" pending
bash "$GS/pipeline-status-file.sh" collect > "$SANDBOX/collect.cache" 2>"$SANDBOX/err"
TALOS_COLLECT_CACHE="$SANDBOX/collect.cache" next_
assert_eq_ctx "ci" "$(recorded)" "AC61 a state cached by run is as good as next's own" "$(cat "$SANDBOX/err")"

# ── AC62: follow-through ─────────────────────────────────────────────────────
: > "$LOG"
# 1: delayed CI, then merged. 2: fails and is repaired. 3: fails, unrepaired.
start 10:00 1; done_ 10:20 1 100; hand 10:30 1
ev 10:30 ci_timing 1 '"queued_at":"2026-01-01T10:10:00Z","started_at":"2026-01-01T10:15:00Z","completed_at":"2026-01-01T11:00:00Z"'
merged 11:30 1
merged 12:30 2
start 10:00 2; done_ 10:20 2 100; hand 10:40 2
start 10:50 2; done_ 11:00 2 50; hand 11:10 2 a2
start 10:00 3; done_ 10:20 3 100; hand 10:40 3
ev 11:00 qa 3 '"role":"qa","verdict":"FAIL"'
# 4: an infrastructure failure after the handoff keeps it.
start 10:00 4; done_ 10:20 4 200; hand 10:50 4
ev 11:00 qa 4 '"role":"qa","verdict":"FAIL","reason":"ci-pending"'
ev 11:01 run_end null '"role":"orchestrator","reason":"provider-quota"'   # an untargeted run names no issue
ev 11:02 run_end null '"role":"orchestrator","reason":"verify-timeout"'
ev 11:03 run_end 4 '"role":"orchestrator","reason":"ci-pending"'    # slow CI, no failure
start 11:50 5                                                    # unfinished
ev 09:00 trial_backlog 6 '"eligible_since":"2026-01-01T09:00:00Z"'
ev 09:00 trial_backlog 7 '"eligible_since":"2026-01-01T12:30:00Z"'   # eligible after the window
start 11:02 3; start 11:03 3                                   # one failure, a re-run, a replay
ev 09:00 run_end 4 '"role":"orchestrator","reason":"provider-quota"'   # before the window
ev 11:05 run_end 0 '"role":"orchestrator","reason":"rate-limited"'
ev 11:06 run_end 0 '"role":"orchestrator","reason":"cap","line":"stop action=wait reason=cap hint=resource:cpu"'
ev 11:07 run_end 0 '"role":"orchestrator","reason":"cap","line":"stop action=wait reason=cap held=1,2"'
R="$(report)"
assert_eq "3" "$(get "$R" engineering.completed)" "AC62 invalidated work leaves its cohort until repaired"
assert_eq "4" "$(get "$R" engineering.first_handoffs)" "AC62 a repair is never a new completion"
assert_eq "0.5" "$(get "$R" engineering.first_pass_yield)" "AC62 first-pass yield counts later failures"
assert_eq '{"product_failures":2,"infrastructure_failures":3}' "$(get "$R" failures)" \
  "AC62 infrastructure failures are not product defects"
assert_eq "3" "$(get "$R" rework.developer_reruns)" "AC62 rework counts developer re-runs"
assert_eq "300" "$(get "$R" ci.queue_s_p50)" "AC62 CI queue time"
assert_eq "2700" "$(get "$R" ci.execution_s_p50)" "AC62 CI execution time"
assert_eq "1800" "$(get "$R" ci.wait_after_handoff_s_p50)" "AC62 overlapping CI is not charged twice"
assert_eq "1800" "$(get "$R" waits.merge_s_p50)" "AC62 a merge-only wait starts when CI ends"
assert_eq "2400" "$(get "$R" cycle_time_s_p50)" "AC62 engineering cycle time runs to the first handoff"
assert_eq '{"eligible":1,"oldest_age_s":10800}' "$(get "$R" backlog)" "AC62 eligible backlog and age"
assert_eq "2" "$(get "$R" provider_throttling)" "AC62 runs stopped by a provider limit in the window"
assert_eq "1" "$(get "$R" resource_pressure)" "AC62 runs stopped by an exhausted resource in the window"
quiet="$(report --until 2026-01-01T10:30:00Z)"
assert_eq "null null" "$(get "$quiet" provider_throttling) $(get "$quiet" resource_pressure)" \
  "AC62 throttling and pressure with no record are unknown, not zero"
assert_eq "150.0" "$(get "$R" tokens_per_completed_issue)" "AC62 tokens per completed issue include rework"
start 11:55 4 qa                                  # a stage that never reported
assert_eq "null" "$(get "$(report)" tokens_per_completed_issue)" "AC62 incomplete usage is unknown"
assert_eq "1 2" "$(get "$R" delivered.count) $(get "$(report --as-of 2026-01-01T13:00:00Z)" delivered.count)" \
  "AC62 delivery is followed past the window"

# A repaired issue, a failed re-check, and work outside the window.
: > "$LOG"
start 10:00 1; hand 10:40 1; start 10:50 1
ev 10:50 ci_timing '"1"' '"queued_at":"2026-01-01T10:55:00Z","started_at":"2026-01-01T10:56:00Z","completed_at":"2026-01-01T11:05:00Z"'
hand 11:30 1 a2; merged 11:40 1
start 10:00 2; hand 10:40 2; ev 10:45 reviewer 2 '"role":"reviewer","verdict":"RESTAMP_FAIL"'
start 08:00 3; merged 09:00 4                       # before the window
start 10:00 5; ev 10:05 validator 5 '"role":"validator","verdict":"DUPLICATE"'
ev 09:00 trial_backlog 2 '"eligible_since":"2026-01-01T09:00:00Z"'   # failed, never repaired
ev 09:00 trial_backlog 5 '"eligible_since":"2026-01-01T09:00:00Z"'
start 10:00 6; hand 12:30 6                         # handed off after the window
ev 09:00 trial_backlog 6 '"eligible_since":"2026-01-01T09:00:00Z"'
ev 09:00 trial_backlog 7 '"eligible_since":"2026-01-01T09:00:00Z"'; merged 11:00 7
R="$(report --as-of 2026-01-01T13:00:00Z --log "$LOG")"
assert_eq "0 600" "$(get "$R" ci.wait_after_handoff_s_p50) $(get "$R" waits.merge_s_p50)" \
  "AC62 waits of repaired work start at the handoff that stands"
assert_eq '["o/r#1"] 2' "$(get "$R" engineering.issues) $(get "$R" failures.product_failures)" \
  "AC62 a failed re-check invalidates, and a log given twice is read once"
assert_eq '["o/r#2","o/r#6"]' "$(get "$R" pending)" \
  "AC62 pending is the window's unfinished work, an unrepaired failure included, rejected issues apart"
assert_eq '["o/r#7"]' "$(get "$R" unknown)" "AC62 unknown lists the window's merges only"
assert_eq '{"eligible":2,"oldest_age_s":10800}' "$(get "$R" backlog)" "AC62 backlog is judged at the window's end"

finish
