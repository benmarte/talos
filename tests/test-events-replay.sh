#!/usr/bin/env bash
# Recorded dispatches, not adjacent records or live provider state, explain the run.
set -u
. "$(dirname "$0")/helpers.sh"
SANDBOX="$(safe_mktemp_dir)" || exit 1
_SANDBOX_OWNER="${BASHPID:-$$}"
trap _sandbox_cleanup EXIT
cd "$SANDBOX" || exit 1
# An offline copy has neither checkout nor config, hooks, or any provider adapter.
cp "$TALOS_ROOT/scripts/"{pipeline-events.sh,talos_events.py,talos_outcomes.py} . || exit 1
log='captured events.jsonl'
cat > "$log" <<'EOF'
{"event":"stage_start","run_id":"run-a","dispatch_id":"2-1","role":"orchestrator","stage":"qa","issue":8,"pr":9,"input_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
{"event":"stage_start","run_id":"run-a","dispatch_id":"2-2","role":"orchestrator","stage":"qa","issue":8,"pr":9}
{"event":"stage_complete","run_id":"run-b","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"tokens":999,"verdict":"FAIL"}
{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-2","role":"qa","issue":8,"pr":9,"tokens":19,"cache_read_tokens":101,"duration_s":4,"verdict":"PASS","model":"PRIVATE"}
{"event":"qa","run_id":"run-a","dispatch_id":"2-2","role":"qa","issue":8,"pr":9,"verdict":"PASS","tokens":19,"summary":"PRIVATE"}
{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"tokens":13,"verdict":"PASS","details":"PRIVATE"}
{"event":"qa","run_id":"run-a","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"verdict":"FAIL","reason":"ci-pending"}
{"event":"stage_attempt","run_id":"run-a","issue":8,"pr":9,"role":"qa","tokens":33}
{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-3","role":"qa","issue":10,"pr":11,"tokens":0,"verdict":"FAIL"}
{"event":"run_end","role":"orchestrator","run_id":"run-b","reason":"ci-pending"}
{"event":"run_end","role":"orchestrator","run_id":"run-a","verdict":"merged","reason":"PRIVATE","line":"PRIVATE","repo":"PRIVATE"}
{"event":"stage_complete","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"verdict":"FAIL","tokens":999}
[]
{PRIVATE
EOF
replay() { bash ./pipeline-events.sh replay --file "$log" "$@"; }
cp "$log" before
out="$(replay --run-id run-a --json 2>&1)"
assert_eq_ctx 0 "$?" 'offline file works without a checkout' "$out"
assert_not_contains "$out" PRIVATE 'no log text, repo, model, unknown reason, or malformed fragment escapes'
python3 -I -c '
import json,sys
report = json.loads(sys.argv[1])
a,b,c = report["dispatches"]
assert a["execution"] == "PASS" and a["decision"] == "FAIL" and a["wait"] == "ci-pending"
assert a["usage"]["tokens"] == 13 and a["input_sha"] == "a"*40 and not a["gaps"]
assert b["order"]["decision"] < a["order"]["execution"] and b["repeat"] and not c["repeat"]
assert b["usage"]["cache_read_tokens"] == 101 and b["usage"]["duration_s"] == 4
assert c["decision"] is None and c["execution"] == "FAIL" and set(c["gaps"]) == {"start","decision","input_sha"}
assert report["roles"]["qa"] == dict(dispatches=3,repeat_dispatches=1,tokens=32,repeat_tokens=19,
    unrecorded=0,waits=1,wait_tokens=13,outcomes={"ci-pending":1,"PASS":1,"missing":1})
assert report["run_end"]["verdict"] == "merged" and report["run_end"]["reason"] == "other"
assert report["coverage"]["skipped_lines"] == 2 and report["coverage"]["unjoined_tokens"] == 33
' "$out"
assert_eq 0 "$?" 'reverse completions retain cost, order, wait vs failure, and missing decision'
assert_eq '' "$(cmp before "$log" 2>&1)" 'input snapshot was not edited'
assert_file_absent __pycache__ 'no bytecode written'
text="$(replay --dispatch-id 2-2 2>&1)"
assert_contains "$text" 'execution=PASS decision=PASS tokens=19' 'single dispatch shows execution and decision'
assert_not_contains "$text" PRIVATE 'text output is redacted too'
assert_not_contains "$text" '2-1' 'dispatch selection excludes other stages'
err="$(replay --dispatch-id 2-1 2>&1)"
assert_eq 1 "$?" 'dispatch alone refuses collisions across runs'
assert_contains "$err" '--run-id' 'ambiguous dispatch asks for explicit scope'
assert_contains "$(replay --dispatch-id 2-1 --run-id run-a)" 'decision=ci-pending tokens=13' 'explicit run disambiguates'
replay --run-id unknown >/dev/null 2>&1
assert_eq 1 "$?" 'missing selector match does not replay the whole file'
replay --run-id run-a --run-id run-b >/dev/null 2>&1
assert_eq 2 "$?" 'duplicate selectors cannot broaden scope'
err="$(replay --dispatch-id PRIVATE 2>&1)"
assert_eq 2 "$?" 'bad selector rejected'
assert_not_contains "$err" PRIVATE 'invalid argument is not echoed'

cat > "$log" <<'EOF'
{"run_id":"r","dispatch_id":"1","event":"stage_complete","role":"qa","issue":8,"verdict":"PASS","tokens":400,"input_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
{"run_id":"r","dispatch_id":"1","event":"qa","role":"qa","issue":8,"verdict":"PASS","input_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
{"run_id":"r","dispatch_id":"2","event":"stage_complete","role":"qa","issue":8,"verdict":"PASS","tokens":200}
{"run_id":"r","dispatch_id":"2","event":"stage_complete","role":"qa","issue":8,"verdict":"PASS","tokens":200}
{"run_id":"r","dispatch_id":"3","event":"qa","role":"qa","issue":8,"verdict":"PRIVATE"}
{"run_id":"r","dispatch_id":"4","event":"stage_complete","role":[],"issue":true,"verdict":{},"tokens":true}
{"run_id":"r","dispatch_id":"5","event":"stage_complete","role":"developer","issue":5,"pr":null,"verdict":"PASS","tokens":false,"duration_s":-2,"tool_uses":1e999}
{"run_id":"r","dispatch_id":"5","event":"developer","role":"developer","issue":5,"pr":6,"verdict":"PR_OPENED"}
{"run_id":"r","dispatch_id":"6","event":"reviewer","role":"reviewer","issue":5,"pr":6,"verdict":"CHANGES","tokens":20}
{"run_id":"r","dispatch_id":"7","event":"qa","role":"qa","issue":5,"pr":6,"verdict":"FAIL","summary":"FAIL: ci-pending PRIVATE"}
{"run_id":"r","dispatch_id":{},"event":"stage_start","role":"orchestrator","stage":"qa","issue":8}
EOF
out="$(replay --run-id r --json 2>&1)"
assert_not_contains "$out" PRIVATE 'untrusted verdict and legacy summary stay private'
python3 -I -c '
import json,sys
r = json.loads(sys.argv[1])
assert r["coverage"]["invalid_dispatches"] == 4 and r["coverage"]["missing_run_end"]
dev,review,qa = r["dispatches"]
assert dev["pr"] == 6 and dev["decision"] == "PR_OPENED" and all(v is None for v in dev["usage"].values())
assert r["roles"]["developer"]["tokens"] is None and r["roles"]["developer"]["unrecorded"] == 1
assert review["usage"]["tokens"] == 20 and review["execution"] is None and review["decision"] == "CHANGES"
assert qa["wait"] == "ci-pending" and r["roles"]["qa"]["tokens"] is None
' "$out"
assert_eq 0 "$?" 'conflicts quarantined, missing usage stays unknown, inline decision does not imply execution'

# Same successful runner, distinct write outcomes. A truncated log may have
# only a start or a completion; legacy decisions carry no receipt at all.
python3 -I - > "$log" <<'PY'
import json
def emit(did, event, stage="reviewer", **changes):
    row = dict(run_id="effects", dispatch_id=str(did), event=event, role=stage, issue=8, pr=9,
               result_version=1, input_sha="a"*40, base_sha="b"*40, spec_key="spec-"+"c"*16,
               policy_digest="d"*64, environment_digest="e"*64, details="PRIVATE")
    if event in ("stage_start", "stage_effect"):
        row.update(role="orchestrator", stage=stage)
    if event not in ("stage_start", "stage_complete"):
        row.update(result_digest="f"*64, effect="findings")
    row.update(changes)
    print(json.dumps(row))
for i in range(1, 5):
    emit(i, "stage_start")
    emit(i, "stage_complete", verdict="PASS", tokens=10, duration_s=2)
emit(1, "stage_effect", state="started")
emit(2, "stage_effect", state="started", effect="approval")
emit(3, "stage_effect", state="started")
emit(2, "stage_effect", state="applied", effect="approval")
emit(2, "reviewer", verdict="APPROVED", effect="approval")
emit(1, "stage_effect", state="failed")
emit(4, "reviewer", verdict="CHANGES")
emit(5, "stage_effect", "qa", effect="qa-failure", state="applied")
emit(6, "stage_effect", "docs", effect="restamp", state="started")
emit(7, "stage_effect", "docs", effect="blocked", state="started")
# A terminal receipt must not close a different attempt or leak untrusted text.
for i, conflict in enumerate((dict(input_sha="0"*40), dict(base_sha="0"*40), dict(pr=10),
        dict(spec_key="spec-"+"0"*16), dict(policy_digest="0"*64), dict(environment_digest="0"*64),
        dict(effect="blocked"), dict(result_digest="0"*64), dict(state="started"), dict(state="PRIVATE"),
        dict(effect="PRIVATE"), dict(result_version=True), dict(result_digest=[])), 10):
    emit(i, "stage_effect", state="started")
    emit(i, "stage_effect", **dict({"state":"applied"}, **conflict))
emit(30, "stage_effect", state="failed")
emit(30, "stage_effect", state="applied")
emit(31, "stage_effect", state="applied")
emit(31, "reviewer", verdict="APPROVED", effect="approval")
PY
out="$(replay --run-id effects --json 2>&1)"
assert_not_contains "$out" PRIVATE 'untrusted receipt fields and details stay out of replay'
python3 -I -c '
import json,sys
r = json.loads(sys.argv[1])
assert r["coverage"]["invalid_dispatches"] == 15
failed, applied, interrupted, legacy, orphan, docs, blocked = r["dispatches"]
assert r["roles"]["reviewer"]["tokens"] == 40 and r["roles"]["reviewer"]["dispatches"] == 4
assert failed["execution"] == "PASS" and failed["decision"] is None and failed["gaps"] == ["decision"]
assert failed["effect"] == "findings" and failed["effect_state"] == "failed" and failed["effect_uncertain"]
assert applied["decision"] == "APPROVED" and applied["effect_state"] == "applied" and not applied["effect_uncertain"]
assert not applied["gaps"] and applied["order"]["effect_applied"] < failed["order"]["effect_failed"]
assert applied["result_digest"] == "f"*64 and applied["base_sha"] == "b"*40 and applied["policy_digest"] == "d"*64
assert interrupted["effect_state"] == "started" and interrupted["effect_uncertain"]
assert set(interrupted["gaps"]) == {"decision", "effect_completion"}
assert legacy["effect_state"] is None and legacy["effect_uncertain"]
assert set(legacy["gaps"]) == {"effect_started", "effect_completion"}
assert orphan["execution"] is orphan["decision"] is None and "effect_started" in orphan["gaps"]
assert orphan["effect"] == "qa-failure" and orphan["effect_state"] == "applied"
assert docs["effect"] == "restamp" and blocked["effect"] == "blocked"
' "$out"
assert_eq 0 "$?" 'failed, applied, interrupted and legacy writes remain distinct; identity conflicts quarantined'
text="$(replay --run-id effects)"
assert_contains "$text" 'effect=findings state=failed uncertain=yes' 'partial failure is explicit in plain text'
assert_contains "$text" 'effect=findings state=started uncertain=yes' 'a start is not a completion'
assert_not_contains "$text" PRIVATE 'text replay never echoes arbitrary state or body fields'
finish
