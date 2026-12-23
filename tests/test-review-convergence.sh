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
done

# A re-stamp posts an approval too, so its prompt must ask for the evidence.
assert_contains "$(cat "$TALOS_ROOT/templates/prompts/restamp.md")" 'add `--body-file -`; the body carries this head'\''s `Coverage` line' 'AC32 a re-stamp is told to send its coverage'

eval "$(sed -n "/^_TALOS_DATA_PY='/,/^'\$/p; /^_TALOS_PRIOR_PY=/,/^'\$/p" "$s/talos.sh")"
for role in reviewer security adversarial; do
  printf '%s findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\n- [Important] %s:1 — repro reload %s [cause=timer-expiry; fix=cancel; test=reload-once]\nEND_DATA_abcdefghijklmnopqrstuvwx\n\n' "$role" "$role" "$role"
done > "$SANDBOX/reports"
printf 'reviewer findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\n- [Important] reviewer:1 — unrelated\n- [Important] reviewer:1 — conflict [cause=timer-expiry; fix=restart; test=reload-once]\nEND_DATA_abcdefghijklmnopqrstuvwx\n' >> "$SANDBOX/reports"
python3 -I -B -c "$_TALOS_PRIOR_PY" "$SANDBOX/reports" "$SANDBOX/brief" "$s" developer
assert_eq 3 "$(grep -c '^Task ' "$SANDBOX/brief")" 'AC33 three timer reports become one task; ambiguous and conflicting reports stay separate'
for role in reviewer security adversarial; do
  assert_contains "$(cat "$SANDBOX/brief")" "repro reload $role" "AC33 retains $role repro"
done
finish
