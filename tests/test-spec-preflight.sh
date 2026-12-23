#!/usr/bin/env bash
# Effective-spec routing with the real router, parser and PM completion gate.
set -u
. "$(dirname "$0")/helpers.sh"
unset PIPELINE_CONFIG
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=init.defaultBranch GIT_CONFIG_VALUE_0=main
make_sandbox || exit 1
use_stubs
export FX="$SANDBOX" PIPELINE_CONFIG="$SANDBOX/config.json" CLAUDE_CONFIG_DIR="$SANDBOX/cc"
mkdir gs; cp -R "$TALOS_ROOT/scripts/." gs/; cp -R "$TALOS_ROOT/templates" .
for s in budget notify hooks events status; do printf 'exit 0\n' > "gs/pipeline-$s.sh"; done
printf 'cat "$FX/state"\n' > gs/pipeline-status-file.sh
cat > gs/pipeline-vcs.sh <<'TALOS_Ja3tUv6xkgpQ82'
echo "$*" >> "$FX/log"
case "$1" in
  view-issue) [ "${3:-}" != --spec ] || [ ! -f "$FX/offline" ] || exit 3; cat "$FX/$2" ;;
  read-comments) cat "$FX/comments" ;;
  current-user) echo tester ;;
  record-attempt) [ ! -f "$FX/full" ] ;;
  comment-issue) cat "$4" > "$FX/comment" ;;
  list-*) echo '[]' ;;
esac
TALOS_Ja3tUv6xkgpQ82
printf 'cat > "$FX/prompt"; echo corrected\n' > gs/pipeline-agent.sh
cfg() { printf '{"vcs":{"provider":"github"},"pr":{"draft":true},"roles":{"pm":%s,"qa":%s,"pm_skip_when_spec_present":true,"validator":false,"docs":true,"security":true,"adversarial":true},"pipeline":{%s}}' "$1" "$2" "${3:-}" > "$PIPELINE_CONFIG"; }
state() { printf '{"prs":[%s],"queued":[%s],"blocked":[],"held":[],"owners":[],"capped":[],"ignored":0,"pr_total":0}' "${1:-}" "${2:-}" > state; }
issue() { python3 -I -c 'import json,sys
label,body,spec=sys.argv[1:]; print(json.dumps(dict(state="open",title="sample",labels=[{"name":label}],body=body,comments=[dict(body="**PM spec:**\n"+spec)] if spec else [])))' "$1" "$2" "${3:-}" > "${4:-9}"; }
nx() { rm -f .git/talos-lease.ledger; : > log; out=$(bash gs/talos.sh next "$@" 2>err); reads=$(grep -c '^view-issue .* --spec' log); }
bad=$'## Acceptance criteria\n- [ ] return the greeting\n- [ ] accept a name\n- [ ] reject blanks\n- [ ] support Unicode'
good="$bad"$'\nTests: `tests/test-greet.sh`'
cfg true true; state; echo '{}' > comments
issue pipeline:dev "$bad"; nx --issue 9
echo "implementation: $out reads=$reads"
assert_contains "$out" 'stage=pm' 'AC51 dev cannot start four unmapped checks'
assert_contains "$(cat err)" '4 test criteria' 'AC51 reports parser diagnostic'
cfg true true '"stages":["developer","pm","qa"]'
for fault in tests-line-refused tests-line-open criterion-multi-file; do
  case $fault in
    tests-line-refused) text="$good (note; bad)" ;;
    tests-line-open) text="$good plus a new or existing file" ;;
    *) text=$'- [ ] AC1 greet in `a.sh` and `b.sh` (test)\nTests: `a.sh`, `b.sh`' ;;
  esac
  issue pipeline:confirmed "$good" "$text"; nx --issue 9
  assert_contains "$(cat err)" "$fault" "AC51 custom order rejects $fault"
done
cfg true true; issue pipeline:confirmed "$bad"; nx --issue 9
assert_contains "$out" 'stage=pm' 'AC51 skip fails closed'
pr() { state "{\"n\":12,\"issue\":9,\"stage\":\"$1\",\"head\":\"abc\",\"owner\":${2:-false}}" "${3:-}"; }
issue pipeline:ready "$bad"; pr reviewer false 9; nx --issue 9
echo "adoption: $out reads=$reads"
assert_eq '1' "$reads" 'AC52 one spec read on adoption'
assert_contains "$out" 'stage=pm' 'AC52 requeued draft goes to repair'
for stage in reviewer security adversarial docs qa ready; do
  pr "$stage"; nx; assert_contains "$out" 'stage=pm' "AC52 no $stage spend on resumed draft"
done
pr reviewer true; nx; assert_not_contains "$out" 'dispatch' 'AC52 owner hold wins'
pr reviewer; issue pipeline:dev "$bad"; nx --issue 9
assert_contains "$out" 'stage=pm' 'AC52 fix round gated'
printf '%s' '{"comments":[{"author":{"login":"tester"},"body":"**Spec stamp:** PR #12 was built from this spec of issue #9.\n\nspec: key=spec-0123456789abcdef\n\n<!-- talos:spec -->"}]}' > comments
issue pipeline:review "$bad" "$good"; nx
assert_contains "$out" 'reason=spec-changed pr=12 issue=9' 'AC53 corrected spec resumes existing PR'
issue pipeline:review "$good" "$bad"; nx
assert_eq '1' "$reads" 'AC52 stamped change shares its read'
assert_contains "$out" 'stage=pm' 'AC52 new invalid spec revokes authorization'
rm -f .git/talos-lease.ledger; : > log; touch full
out=$(bash gs/talos.sh run --issue 9 --max-iterations 1 2>err)
assert_contains "$(cat prompt 2>/dev/null)" '4 test criteria' 'AC53 PM receives exact fault'
assert_eq 1 "$(grep -c '^record-attempt 9 pm' log)" 'AC53 one failed correction consumes one attempt'
assert_contains "$(cat log)" 'label-issue 9 --add pipeline:blocked' 'AC53 ceiling parks only offender'
state '' 10; issue pipeline:ready "$good" '' 10; nx
assert_contains "$out" 'stage=developer issue=10' 'AC53 valid sibling still runs'
state; issue pipeline:dev "$bad"
for policy in 'false true' 'true true'; do
  cfg $policy '"stages":["developer","qa"]'; nx --issue 9
  assert_contains "$out" 'reason=spec-unusable' 'AC54 excluded PM gives actionable blocker'
done
cfg true false; nx --issue 9; assert_contains "$out" 'stage=developer' 'AC54 QA off needs no mapping'
cfg true true; touch offline; nx --issue 9
assert_contains "$out" 'state-unavailable' 'AC54 provider outage is not PM work'
rm offline
for text in '- [ ] explain greeting (prose: wording)' "$good" $'- [ ] AC1 keep greeting (same: covered)\nTests: `tests/test-greet.sh`'; do
  issue pipeline:dev "$text"; nx --issue 9; assert_contains "$out" 'stage=developer' 'AC54 prose, new and existing paths pass'
done
finish
