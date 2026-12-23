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

# A repeated finding after a new head is the same judgment: head-bound evidence
# lines are no part of its fingerprint, so the non-converging stop still fires.
B=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
fingerprint() {  # <head> <finding>
  local head="$1" finding="$2"
  printf '{"version":1,"role":"reviewer","dispatch":"1","head":"%s","verdict":"CHANGES","summary":"ok","evidence":["%s","Coverage %s | behavior=a:1 saves | callers=b:2 retries | boundary=c:3 bytes | edges=d:4 reload","Policy %s","Origin timer-expiry missed-earlier %s a:1 seen"]}' "$head" "$finding" "$head" "$head" "$head" > "$SANDBOX/result"
  TALOS_DISPATCH_SHA="$head" python3 -I -B "$s/talos_result.py" validate reviewer CHANGES "$SANDBOX/result" "$SANDBOX/body" header | awk '{print $3}'
}
first="$(fingerprint "$TALOS_DISPATCH_SHA" 'a:1 race')"
assert_eq "$first" "$(fingerprint "$B" 'a:1 race')" 'AC35 the same finding at two heads has one fingerprint'
if [ "$first" != "$(fingerprint "$B" 'a:2 other')" ]; then pass 'AC35 another finding has another fingerprint'; else fail 'AC35 another finding has another fingerprint'; fi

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
printf 'reviewer findings:\nBEGIN_DATA_abcdefghijklmnopqrstuvwx\n- [Important] reviewer:1 — unrelated\n- [Important] reviewer:1 — conflict [cause=timer-expiry; fix=restart; test=reload-once]\nEND_DATA_abcdefghijklmnopqrstuvwx\n' >> "$SANDBOX/reports"
python3 -I -B -c "$_TALOS_PRIOR_PY" "$SANDBOX/reports" "$SANDBOX/brief" "$s" developer
assert_eq 3 "$(grep -c '^Task ' "$SANDBOX/brief")" 'AC33 three timer reports become one task; ambiguous and conflicting reports stay separate'
for role in reviewer security adversarial; do
  assert_contains "$(cat "$SANDBOX/brief")" "repro reload $role" "AC33 retains $role repro"
done
finish
