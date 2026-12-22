#!/usr/bin/env bash
# Recorded dispatches, not adjacent records or live provider state, explain the run.
set -u
. "$(dirname "$0")/helpers.sh"
SANDBOX="$(safe_mktemp_dir)" || exit 1
_SANDBOX_OWNER="${BASHPID:-$$}"
trap _sandbox_cleanup EXIT
cd "$SANDBOX" || exit 1
# An offline copy has neither checkout nor config, hooks, or any provider adapter.
cp "$TALOS_ROOT/scripts/pipeline-events.sh" "$TALOS_ROOT/scripts/talos_events.py" . || exit 1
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
finish
