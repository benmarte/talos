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

# The emitter: which routed PR states are evidence.
pr() {  # <n> <stage> [extra JSON members]
  printf '{"n":%s,"issue":%s,"head":"a%s","owner":false,"stage":"%s"%s}' "$1" "$1" "$1" "$2" "${3:+,$3}"
}
STATE="$SANDBOX/state.json"
printf '{"prs":[%s,%s,%s,%s,%s,%s,%s]}' "$(pr 8 ready)" "$(pr 9 ci)" "$(pr 10 reviewer)" \
  "$(pr 11 merge '"unsettled":true')" "$(pr 12 ci '"owner":true')" "$(pr 13 human-merge)" "$(pr 14 qa)" > "$STATE"
EMITTED="$SANDBOX/emitted.jsonl"
: > "$EMITTED"
emit() { python3 -I "$TP" handoffs "$STATE" --log "$EMITTED" --repo o/r --leased 13 "$@"; }
issues() { python3 -I -c 'import json, sys; print(" ".join(str(json.loads(l)["issue"]) for l in sys.stdin))'; }
assert_eq "8 9" "$(emit | issues)" \
  "AC61 stale approvals, unsettled, owner-held and leased PRs are not handed off"
assert_eq "8 9 14" "$(emit --qa-after-ci | issues)" "AC61 QA that waits on CI is a handoff"
emit >> "$EMITTED"
assert_eq "" "$(emit)" "AC61 the same head is handed off once"
printf '{"ts":"2099-01-01T00:00:00Z","event":"stage_start","role":"orchestrator","stage":"developer","repo":"o/r","issue":8}\n' >> "$EMITTED"
assert_eq "8" "$(emit | issues)" "AC61 after a developer re-run the handoff is evidenced again"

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
printf '{"prs":[%s]}' "$(pr 20 merge)" > "$STATE"
assert_eq "20" "$(again)" "AC61 a passed QA on that head is evidence again"

# The router marks a PR whose red CI or conflict still needs work.
out="$(python3 -I - "$GS" <<'TALOS_routerprobeQm4tZx8Kd'
import importlib, sys
sys.path.insert(0, sys.argv[1])
m = importlib.import_module("pipeline-next")


class Policy:
    qa_last = False

    def active_pr(self, *a):
        return []


m.flow = lambda: Policy()
m.opts = {"required-checks": "yes", "merge-auto": "true"}
for n, checks, mergeable in ((1, 1, 0), (2, 0, 0), (3, 2, 1)):
    m.vcs = lambda verb, *a: (checks, "", "pr-checks-required: failed: ci") if verb == "pr-checks-required" else (mergeable, "", "")
    print(m.next_stage(n, set(), set(), set()), n in m.unsettled)


class Roles(Policy):
    def active_pr(self, *a):
        return ["qa", "reviewer"]


m.flow = lambda: Roles()
m.vcs = lambda verb, *a: (0, "", "")
for n, draft, labels in ((4, True, {"review:approved"}), (5, False, set())):
    m.opts = {"pr-draft": "true"}
    m.listed_draft[n] = draft
    print(m.next_stage(n, labels, set(), {"qa", "reviewer"}), ",".join(m.open_roles[n]))
TALOS_routerprobeQm4tZx8Kd
)"
assert_eq "$(printf 'merge True\nmerge False\nmerge True\nready qa\nqa qa,reviewer')" "$out" \
  "AC61 red CI and a conflict are marked unsettled, a green merge is not"

# The driver writes the evidence while it routes.
export STUB_DIR="$SANDBOX/stub"
mkdir -p "$STUB_DIR"
printf '#!/usr/bin/env bash\ncat "${STUB_DIR:?}/collect.json"\n' > "$GS/pipeline-status-file.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-vcs.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs": {"provider": "github", "repo": "o/r"}}' > "$PIPELINE_CONFIG"
printf '{"prs":[%s],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"inflight":[],"capped":[]}' \
  "$(pr 9 ci)" > "$STUB_DIR/collect.json"
bash "$GS/talos.sh" next >/dev/null 2>"$SANDBOX/err"
bash "$GS/talos.sh" next >/dev/null 2>>"$SANDBOX/err"
out="$(grep -c '"event": *"engineering_handoff"' "$SANDBOX/.git/talos/events.jsonl" 2>/dev/null)"
assert_eq_ctx "1" "$out" "AC61 talos.sh next records one handoff for a PR waiting on CI" "$(cat "$SANDBOX/err")"
assert_eq "" "$(bash "$GS/pipeline-events.sh" cost --issue 9 2>/dev/null | grep orchestrator)" \
  "AC61 a handoff record is not counted as a stage run"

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
ev 11:01 run_end 4 '"role":"orchestrator","reason":"provider-quota"'
ev 11:02 run_end 4 '"role":"orchestrator","reason":"verify-timeout"'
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
assert_eq '{"product_failures":2,"infrastructure_failures":2}' "$(get "$R" failures)" \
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

finish
