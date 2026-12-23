#!/usr/bin/env bash
# Exercise the custom runner at its stdin/stdout and usage-file boundary.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
export PATH="$SANDBOX:$PATH" TALOS_USAGE_FILE="$SANDBOX/usage.json"
export TALOS_MODEL=openai-codex/gpt-6.3-astra TALOS_EFFORT=high
export OPENAI_API_KEY=unused OPENAI_BASE_URL=https://unused.invalid ANTHROPIC_API_KEY=unused
printf 'Review this change.\nReturn a verdict.\n' >prompt
printf 'APPROVED: looks good\n' >expected

cat >omp <<'STUB'
#!/usr/bin/env bash
set -eu
cat >received
printf '%s\n' "$@" >args
[ -z "${OPENAI_API_KEY:-}${OPENAI_BASE_URL:-}${ANTHROPIC_API_KEY:-}" ] || exit 91
first='{"role":"assistant","model":"gpt-6.3-astra","stopReason":"toolUse","content":[{"type":"text","text":"Checking"},{"type":"toolCall","id":"a","name":"read","arguments":{"path":"a"}},{"type":"toolCall","id":"b","name":"read","arguments":{"path":"b"}}],"usage":{"input":10,"output":3,"cacheRead":100,"cacheWrite":2,"totalTokens":115}}'
usage=',"usage":{"input":20,"output":4,"cacheRead":200,"cacheWrite":1,"totalTokens":225}'
echo '{"type":"agent_start"}'
case "$SCENARIO" in
  missing) usage='' ;;
  unknown) usage=',"usage":{"totalTokens":225}' ;;
  *)
    echo "{\"type\":\"message_end\",\"message\":$first}"
    for id in a b; do
      cat <<JSON
{"type":"tool_execution_start","toolCallId":"$id","toolName":"read","args":{"path":"$id"}}
{"type":"tool_execution_end","toolCallId":"$id","toolName":"read","result":{"content":[{"type":"text","text":"PRIVATE-tool"}]}}
JSON
    done
    echo "{\"type\":\"turn_end\",\"message\":$first}"
    ;;
esac
last='{"role":"assistant","model":"gpt-6.3-astra","stopReason":"stop","content":[{"type":"thinking","thinking":"PRIVATE-thought"},{"type":"text","text":"APPROVED: looks good"}]'"$usage}"
cat <<JSON
{"type":"message_end","message":$last}
{"type":"turn_end","message":$last}
JSON
case "$SCENARIO" in
  malformed) echo '{"type":"tool_execution_end","result":"PRIVATE-broken"' ;;
  truncated) exit 0 ;;
  nonterminal) echo '{"type":"agent_end","isTerminal":false}'; exit 0 ;;
esac
echo "{\"type\":\"agent_end\",\"isTerminal\":true,\"messages\":[$last]}"
if [ "$SCENARIO" = failed ]; then exit 75; fi
STUB
chmod +x omp || exit 1

run() {
  rm -f "$TALOS_USAGE_FILE"
  SCENARIO="$1" python3 -I "$TALOS_ROOT/scripts/talos-omp.py" <prompt >out 2>err
  RC=$?
  assert_not_contains "$(cat out err; cat "$TALOS_USAGE_FILE" 2>/dev/null)" PRIVATE- "$1: no raw tool or thought content"
}
check_usage() {
  local label="$1: each assistant turn counted once, cache reads excluded from tokens"
  case "$1" in missing|unknown) label="$1: no invented token counts" ;; esac
  if python3 -I - "$1" "$TALOS_USAGE_FILE" <<'PY'
import json, pathlib, sys
scenario, path = sys.argv[1], pathlib.Path(sys.argv[2])
usage = json.loads(path.read_text()) if path.exists() else {}
expected = dict(tokens=40, input_tokens=30, output_tokens=7, cache_read_tokens=300, cache_write_tokens=3)
if scenario in ("missing", "unknown"):
    expected = dict.fromkeys(expected)
else:
    expected.update(tool_uses=2, model="gpt-6.3-astra")
assert {k: usage.get(k) for k in expected} == expected, usage
PY
  then pass "$label"; else fail "$label"; fi
}

run success
assert_eq_ctx 0 "$RC" 'subscription runner succeeds without API credentials' "$(cat err)"
assert_eq "$(cat prompt)" "$(cat received)" 'prompt reaches omp on stdin'
assert_contains "$(cat args)" $'--mode\njson' 'request JSON events from omp'
assert_contains "$(cat args)" $'--model\nopenai-codex/gpt-6.3-astra' 'subscription model selected'
assert_contains "$(cat args)" $'--thinking\nhigh' 'role effort selected'
if cmp -s expected out; then pass 'only the final verdict and one newline'; else fail 'unexpected verdict bytes' "$(od -c out)"; fi
check_usage success

for scenario in failed malformed truncated nonterminal; do
  run "$scenario"
  if [ "$scenario" = failed ]; then
    assert_eq 75 "$RC" 'preserve provider exit even after a complete answer'
    check_usage failed
  elif [ "$RC" -ne 0 ]; then pass "$scenario: stream rejected"; else fail "$scenario: stream accepted"; fi
  assert_eq 0 "$(wc -c <out | tr -d ' ')" "$scenario: no verdict"
done

for scenario in missing unknown; do
  run "$scenario"
  check_usage "$scenario"
done
finish
