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
cat > live.py <<'TALOS_Rb6yKd2mQs9W'
# A provider that keeps its labels, for the cases that run the real collect.
import json, os, sys
os.chdir(os.environ['FX'])
verb, args = sys.argv[1], sys.argv[2:]
def load(name):
    return json.load(open(name)) if os.path.exists(name) else None
def names(d):
    return [l['name'] for l in d['labels']]
def label(name, add, remove):
    d = load(name)
    keep = [x for x in names(d) if x not in remove]
    d['labels'] = [{'name': x} for x in keep + [a for a in add if a not in keep]]
    json.dump(d, open(name, 'w'))
pr = load('pr')
if verb in ('label-issue', 'label-pr'):
    if os.path.exists('deny-marker') and 'pipeline:spec-unusable' in args:
        sys.exit(1)
    pairs = list(zip(args[1::2], args[2::2]))
    label(args[0] if verb == 'label-issue' else 'pr',
          [v for f, v in pairs if f == '--add'], [v for f, v in pairs if f == '--remove'])
elif verb == 'has-spec':
    issue = load(args[0])
    # A PM comment alone does not turn the fixture's plain prose into a body spec.
    sys.exit(0 if 'spec:ready' in names(issue) or '## Acceptance criteria\n- [ ]' in issue['body'] else 1)
elif verb == 'pr-state':
    print('\n'.join(['open'] + names(pr)))
elif verb == 'list-needs-owner' and pr and 'pipeline:needs-owner' in names(pr):
    print(json.dumps([{'n': 12, 'question': 'which?', 'answered': 'yes' if os.path.exists('replied') else 'no'}]))
elif verb == 'list-issues':
    print(json.dumps([dict(load(n), number=int(n)) for n in ('9', '10') if load(n) and ('--issue' not in args or n == args[-1])]))
elif verb == 'list-prs' and pr:
    print(json.dumps([dict(pr, number=12)]))
else:
    print('[]')
TALOS_Rb6yKd2mQs9W
cat > gs/pipeline-vcs.sh <<'TALOS_Ja3tUv6xkgpQ82'
echo "$*" >> "$FX/log"
[ ! -f "$FX/live" ] || case "$1" in list-* | label-* | pr-state | has-spec) exec python3 -I "$FX/live.py" "$@" ;; esac
# The real spec read and author filter, for the cases about who is trusted.
if [ -f "$FX/real" ]; then case "$*" in current-user | 'view-issue '*' --spec') exec bash "$REAL_VCS" "$@" ;; esac; fi
case "$1" in
  view-issue) [ "${3:-}" != --spec ] || [ ! -f "$FX/once" ] || { rm "$FX/once"; exit 3; }
    [ "${3:-}" != --spec ] || [ ! -f "$FX/offline" ] || exit 3; cat "$FX/$2" ;;
  read-comments) cat "$FX/comments" ;;
  current-user) echo tester ;;
  record-attempt) [ ! -f "$FX/full" ] && { [ ! -f "$FX/max" ] || [ "$(grep -c "^record-attempt $2 $3" "$FX/log")" -le "$(cat "$FX/max")" ]; } ;;
  pr-is-draft) echo ready; exit 1 ;;
  conflict-files) cat "$FX/conflicts" 2>/dev/null ;;
  pr-mergeable) [ ! -f "$FX/conflicts" ] || exit 1 ;;
  comment-issue) cat "$4" > "$FX/comment" ;;
  list-*) echo '[]' ;;
  view-pr) cat "$FX/pr" 2>/dev/null ;;
  pr-head) printf '%040d\n' "$(cat "$FX/head" 2>/dev/null || echo 0)" ;;
  batch-members) cat "$FX/members" 2>/dev/null ;;
  label-issue) [ ! -f "$FX/nolabel" ] || exit 1
    [ ! -f "$FX/undev" ] || [ "$*" != "label-issue 9 --remove pipeline:dev" ] || cp "$FX/undev" "$FX/9"
    [ ! -f "$FX/nodev" ] || [ "$*" != "label-issue 9 --remove pipeline:dev" ] || exit 1
    ;;
esac
TALOS_Ja3tUv6xkgpQ82
cat > gs/pipeline-agent.sh <<'TALOS_Hn4wPz8cVbT1'
cat > "$FX/prompt"; cat "$FX/prompt" >> "$FX/prompts"
# A first PM run posts its spec; a developer told the owner's answer pushes.
[ ! -f "$FX/posts" ] || mv "$FX/posts" "$FX/9"
[ ! -f "$FX/push" ] || ! grep -q 'The owner answered' "$FX/prompt" || echo 1 > "$FX/head"
# The PM asked for a repair posts the corrected spec.
if grep -q 'Correct only the Tests' "$FX/prompt" && [ -f "$FX/fixed" ]; then
  cp "$FX/fixed" "$FX/9"
  [ ! -f "$FX/flaky" ] || mv "$FX/flaky" "$FX/once"
fi
echo corrected
TALOS_Hn4wPz8cVbT1
cfg() { printf '{"vcs":{"provider":"github"},"pr":{"draft":true},"roles":{"pm":%s,"qa":%s,"pm_skip_when_spec_present":true,"validator":false,"docs":true,"security":true,"adversarial":true},"pipeline":{%s}}' "$1" "$2" "${3:-}" > "$PIPELINE_CONFIG"; }
state() { printf '{"prs":[%s],"queued":[%s],"blocked":[],"held":[],"owners":[],"capped":[],"ignored":0,"pr_total":0}' "${1:-}" "${2:-}" > state; }
issue() { python3 -I -c 'import json,sys
label,body,spec=sys.argv[1:]; print(json.dumps(dict(state="open",title="sample",labels=[{"name":l} for l in label.split(",")],body=body,comments=[dict(body="**PM spec:**\n"+spec)] if spec else [])))' "$1" "$2" "${3:-}" > "${4:-9}"; }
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
assert_contains "$out" 'stage=pm reason=spec-repair' 'AC51 skip fails closed'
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
assert_contains "$(cat log)" 'label-issue 9 --add pipeline:blocked --add pipeline:spec-unusable' 'AC53 ceiling parks only offender'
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
rm full
# Repair instructions belong to the repair dispatch, not to any prior summary.
prompt_pm() { local r; r=$(bash gs/talos.sh prompt pm --issue 9 --prior-file prior "$@" 2>&1); cat "${r##*prompt_file=}" 2>/dev/null; }
echo 'validator summary' > prior; issue pipeline:confirmed "$good"
assert_not_contains "$(prompt_pm)" 'Correct only the Tests' 'AC53 an ordinary PM prompt has no repair text'
assert_contains "$(prompt_pm --shape spec-repair)" 'Parser diagnostic:' 'AC53 the repair shape carries the diagnostic'
state; issue pipeline:confirmed,spec:ready ''; nx --issue 9
assert_contains "$out" 'stage=pm' 'AC54 an empty spec goes to the PM, not state-unavailable'
issue pipeline:confirmed "$good"; printf '10\n' > members; cfg true false; nx --issue 9
assert_contains "$out" 'stage=pm' 'AC54 QA off still checks a batch lead names its members'
rm members; cfg true true
issue pipeline:dev "$good (note; <!-- talos:attempt -->)"; nx --issue 9
assert_not_contains "$(cat err)" '<!--' 'AC53 the diagnostic cannot plant a marker'
printf '%s' '{"comments":[{"author":{"login":"tester"},"body":"x\n\nspec: key=spec-0123456789abcdef\n\n<!-- talos:spec -->"}]}' > comments
issue pipeline:review "$good"; pr reviewer; touch offline; nx --issue 9
assert_contains "$out" 'action=wait reason=spec-stamp-unread pr=12 issue=9' 'AC52 a failed spec read dispatches no review'
rm offline; issue pipeline:review "$good" 'Criteria: greet politely.'; nx --issue 9
assert_contains "$out" 'stage=pm' 'AC53 a PM spec without a checklist does not pass'

# A block label that cannot be written ends the run, with no repeated comment.
echo '{}' > comments; cfg true true '"stages":["developer","qa"]'
state '' 9; issue pipeline:ready "$bad"
rm -f .git/talos-lease.ledger; : > log; touch nolabel
out=$(bash gs/talos.sh run --max-iterations 3 2>err)
assert_contains "$out" 'stop reason=label-failed' 'AC53 a failed block label ends the run'
assert_eq 0 "$(grep -c '^comment-issue' log)" 'AC53 and posts no diagnostic'
rm nolabel
# Parking the offender lets the valid sibling run, with the real collect.
cp "$PIPELINE_CONFIG" config.stubbed
cp gs/pipeline-status-file.sh status.stubbed; cp "$TALOS_ROOT/scripts/pipeline-status-file.sh" gs/
# Keep the same checkout identity as make_sandbox's origin across runs.
printf '{"vcs":{"provider":"github","repo":"acme/widget"},"base_branch":"main","issues":{"claim":false},"pr":{"draft":true},"roles":{"validator":false},"pipeline":{"stages":["developer","qa"]}}' > "$PIPELINE_CONFIG"
echo '{"comments":[]}' > comments; touch live
again() { rm -f .git/talos-lease.ledger prompts; : > log; out=$(bash gs/talos.sh run --max-iterations 3 2>err); }
parks() { grep -c '^label-issue 9 --add pipeline:blocked' log; }
issue pipeline:ready "$bad"; issue pipeline:ready "$good" '' 10
again
assert_eq 1 "$(parks)" 'AC53 an untargeted run parks the offender once'
assert_contains "$(cat prompts 2>/dev/null)" '#10' 'AC53 and then runs the sibling'
issue pipeline:ready "$good" '' 10 # the stub developer opens no PR, which blocks #10
again
assert_eq 0 "$(parks)" 'AC53 a second run does not park it again'
assert_contains "$(cat prompts 2>/dev/null)" '#10' 'AC53 and still runs the sibling'
issue pipeline:ready,pipeline:blocked "$bad"; issue pipeline:ready,pipeline:blocked "$good" '' 10; nx
assert_contains "$out" 'action=wait reason=owner issue=9 on=issue also=10' 'AC53 any other block waits for a person, and each blocked issue is named (#1689)'
# An answered owner PR whose spec is unusable waits with its parked issue: one
# comment there, no new question, and the first reply reaches the next round.
pull() { printf '{"state":"open","body":"Closes #9","headRefName":"fix/issue-9-x","baseRefName":"main","isCrossRepository":false,"isDraft":false,"headRefOid":"%040d","labels":[{"name":"pipeline:needs-owner"}],"comments":[]}' 0 > pr; }
asked() { python3 -I -c 'import json,sys
finding="**Agent:** reviewer (talos)\n\n**Blocked** — 1 blocking\n\n- [Important] greet.sh:1 `echo` drops the name"
print(json.dumps(dict(comments=[dict(author=dict(login="tester"),body=b) for b in (finding, sys.argv[1]+"\n<!-- talos:needs-owner -->", sys.argv[2])])))' "$1" "$2" > comments; }
cp "$PIPELINE_CONFIG" config.qa
for role in reviewer qa; do
  cp config.qa "$PIPELINE_CONFIG"
  case $role in
    reviewer) sed 's/"developer","qa"/"developer","reviewer","qa"/' config.qa > "$PIPELINE_CONFIG"
      asked 'Design decision needed: reviewer blocked PR #12 on greet.sh.' 'use option B' ;;
    qa) asked $'Design decision needed: qa blocked PR #12 on a flaky test.\n\nAC1 FAIL flaky greet' 're-run' ;;
  esac
  issue pipeline:review "$bad"; issue pipeline:ready "$good" '' 10; pull; touch replied push; rm -f head
  again
  assert_eq '0 1' "$(grep -c '^mark-needs-owner' log) $(grep -c '^comment-issue 9 ' log)" "AC53 $role: the park is one comment on the issue"
  assert_contains "$(cat prompts 2>/dev/null)" '#10' "AC53 $role: and the sibling runs in the same pass"
  issue pipeline:ready "$good" '' 10
  again
  assert_eq '0 0 0' "$(grep -c '^mark-needs-owner' log) $(grep -c '^comment-issue 9 ' log) $(grep -c '^record-attempt 9 ' log)" "AC52 $role: a second run repeats nothing"
  rm 10; issue pipeline:review,pipeline:spec-unusable "$good" # corrected and unblocked
  again
  if [ "$role" = reviewer ]; then
    assert_contains "$(cat prompts 2>/dev/null)" 'use option B' 'AC52 the developer gets the original answer'
    assert_contains "$(cat prompts 2>/dev/null)" 'You are the Reviewer.' 'AC52 and the PR goes on to review'
  else
    assert_eq '0 1' "$(grep -c '^record-attempt 9 developer' log) $(grep -c '^label-pr 12 --remove pipeline:needs-owner' log)" 'AC52 a re-run reply still sends the PR back to QA'
    assert_contains "$(cat prompts 2>/dev/null)" 'You are QA.' 'AC52 and QA runs'
  fi
done
rm -f pr replied push head; cp config.stubbed "$PIPELINE_CONFIG"
# A usable spec drops the park label; a block added by hand then holds that issue
# and no other (#1689).
printf '{"vcs":{"provider":"github","repo":"acme/widget"},"base_branch":"main","issues":{"claim":false},"roles":{"validator":false},"pipeline":{"stages":["developer","qa"]}}' > "$PIPELINE_CONFIG"
echo '{"comments":[]}' > comments
cp "$PIPELINE_CONFIG" config.unpark
for route in usable no-checklist qa-off qa-excluded; do
  cp config.unpark "$PIPELINE_CONFIG"
  body="$good"
  case "$route" in
    no-checklist) body='Greet politely.' ;;
    qa-off) sed 's/"developer","qa"/"developer"/' config.unpark > "$PIPELINE_CONFIG"; body="$bad" ;;
    qa-excluded) sed 's/"stages":/"stage_when":{"qa":["labels:needs-qa"]},"stages":/' config.unpark > "$PIPELINE_CONFIG"; body="$bad" ;;
  esac
  issue pipeline:dev,pipeline:spec-unusable "$body"; issue pipeline:ready "$good" '' 10; nx
  assert_contains "$out" 'stage=developer issue=9' "AC53 $route permits the corrected issue"
  bash gs/pipeline-vcs.sh label-issue 9 --add pipeline:blocked; nx
  assert_contains "$out" 'stage=developer issue=10' "AC53 $route: a later hand-added block holds only its own issue"
done
cp config.unpark "$PIPELINE_CONFIG"
issue pipeline:dev,pipeline:spec-unusable "$good"; touch deny-marker; nx
assert_eq 'stop reason=label-failed' "$out" 'AC53 failed marker removal cannot authorize work'
rm deny-marker
# The PM's attempt limit, reached inside `done pm`, parks that issue only.
sed 's/"developer","qa"/"pm","developer","qa"/' "$PIPELINE_CONFIG" > config.pm; cp config.pm "$PIPELINE_CONFIG"
issue pipeline:confirmed 'Greet politely.'; issue pipeline:confirmed 'Greet politely.' "$bad" posts
issue pipeline:ready "$good" '' 10; echo 1 > max
again
assert_eq 2 "$(grep -c '^record-attempt 9 pm' log)" 'AC53 the PM runs up to the limit'
assert_contains "$(cat log)" 'label-issue 9 --add pipeline:blocked --add pipeline:spec-unusable' 'AC53 which parks the offender'
assert_contains "$(cat prompts 2>/dev/null)" '#10' 'AC53 and the sibling runs'
# Disabling the skip dispatches ordinary PM even with a checklist.
sed 's/"validator":false/"validator":false,"pm_skip_when_spec_present":false/' config.pm > "$PIPELINE_CONFIG"
echo 0 > max
for mode in queue targeted failed-write; do
  issue pipeline:confirmed "$good" "$bad"; issue pipeline:ready "$good" '' 10
  rm -f .git/talos-lease.ledger prompts; : > log
  args=()
  case "$mode" in targeted) args=(--issue 9) ;; failed-write) touch deny-marker ;; esac
  out=$(bash gs/talos.sh run ${args[@]+"${args[@]}"} --max-iterations 3 2>err)
  assert_eq 1 "$(grep -c '^record-attempt 9 pm' log)" "AC53 $mode: one refusal at the limit"
  case "$mode" in
    queue) assert_contains "$(cat prompts)" '#10' 'AC53 PM skip disabled: the queue advances' ;;
    targeted) assert_contains "$out" 'stop reason=stage-blocked role=pm' 'AC53 targeted PM exhaustion stops' ;;
    failed-write) assert_contains "$out" 'stop reason=label-failed' 'AC53 failed PM park ends the run'
      assert_not_contains "$(cat prompts)" '#10' 'AC53 a failed write is not a safe park'; rm deny-marker ;;
  esac
done
rm live max 10; cp config.stubbed "$PIPELINE_CONFIG"; cp status.stubbed gs/pipeline-status-file.sh
# A review finding on a PR whose mapping broke: repair, then the same fix round.
cfg true true; state '{"n":12,"issue":9,"stage":"blocked","head":"abc","owner":false}'
printf '%s' '{"comments":[{"author":{"login":"tester"},"body":"**Agent:** reviewer (talos)\n\n**Blocked** — 1 blocking\n\n- [Important] greet.sh:1 `echo` drops the name\n\nBlocked by: greet.sh:1 `echo` (explicit)"}]}' > comments
issue pipeline:blocked "$bad"; issue pipeline:blocked,pipeline:spec-unusable "$good" '' fixed
printf '{"state":"open","labels":[{"name":"pipeline:blocked"}],"headRefName":"fix/issue-9-x","comments":[]}' > pr
rm -f .git/talos-lease.ledger prompts; : > log
out=$(bash gs/talos.sh run --issue 9 --max-iterations 1 2>err)
assert_contains "$(cat prompts 2>/dev/null)" 'greet.sh:1' 'AC52 the findings reach the fix round after the repair'
assert_contains "$(cat log)" 'label-pr 12 --remove pipeline:blocked' 'AC53 and the PR resumes'
assert_contains "$(cat log)" 'label-issue 9 --remove pipeline:spec-unusable' 'AC53 a usable spec clears the park label'
# The same repair, where pipeline:dev cannot be removed: nothing runs after it.
issue pipeline:blocked "$bad"; rm -f .git/talos-lease.ledger prompts; : > log; touch nodev
out=$(bash gs/talos.sh run --issue 9 --max-iterations 3 2>err)
assert_eq 'stop reason=label-failed' "$(tail -n 1 <<< "$out")" 'AC53 a repair that keeps pipeline:dev ends the run, with nothing after it'
rm nodev
# Only the spec read inside `done` fails after a repair, on a PR with no stamp.
echo '{}' > comments; pr reviewer; issue pipeline:ready "$bad"
issue pipeline:dev "$good" '' fixed; issue spec:ready "$good" '' undev
printf '{"state":"open","labels":[],"headRefName":"fix/issue-9-x","comments":[]}' > pr
rm -f .git/talos-lease.ledger prompts; : > log; touch flaky
out=$(bash gs/talos.sh run --issue 9 --max-iterations 3 2>err)
assert_contains "$(cat log)" 'label-issue 9 --remove pipeline:dev' 'AC53 an unread spec still drops pipeline:dev'
assert_eq 'stop reason=state-unavailable' "$(tail -n 1 <<< "$out")" 'AC53 and ends the run, with nothing after it'
nx --issue 9
assert_contains "$out" 'pr=12' 'AC53 the next run adopts the PR'
assert_not_contains "$out" 'stage=developer' 'AC53 and sends no developer to an open PR'
rm undev
# Conditional QA as the only PR stage, on a conflicting PR: the gate answers the
# same on every turn of the repair loop.
printf 'exit 3\n' > gs/pipeline-mergebase.sh
cfg true true '"stages":["developer","pm","qa"],"stage_when":{"qa":["labels:needs-qa"]}'
issue pipeline:review "$bad"; rm fixed; echo '{}' > comments; echo greet.sh > conflicts; echo 1 > max
for label in needs-qa other; do
  state '{"n":12,"issue":9,"stage":"merge","head":"abc","owner":false}'
  printf '{"state":"open","body":"Closes #9","labels":[{"name":"qa:pass"},{"name":"%s"}],"headRefName":"fix/issue-9-x","comments":[]}' "$label" > pr
  rm -f .git/talos-lease.ledger prompts; : > log
  out=$(bash gs/talos.sh run --issue 9 --max-iterations 1 2>err)
  if [ "$label" = needs-qa ]; then
    assert_eq 0 "$(grep -c '^record-attempt 9 developer' log)" 'AC52 a refused correction starts no developer'
    assert_eq 2 "$(grep -c '^record-attempt 9 pm' log)" 'AC53 the PM is asked again up to the limit'
    assert_contains "$(cat log)" 'label-issue 9 --add pipeline:blocked' 'AC53 which parks the issue'
  else
    assert_eq 0 "$(grep -c '^record-attempt 9 pm' log)" 'AC54 QA not applicable asks for no repair'
    assert_contains "$(cat prompts 2>/dev/null)" 'conflicts with the base' 'AC54 and the conflict round goes on'
  fi
done
# issues.assignee names someone other than the token: that login claims, but only
# the token's login and trusted_authors may author the spec.
rm -f conflicts max; touch real; export REAL_VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh" STUB_CURRENT_USER=talos-user
as_token() { issue pipeline:dev "$1"; export STUB_ISSUE_BODY="$1" STUB_ISSUE_LABELS_JSON='[{"name":"pipeline:dev"}]'
  export STUB_ISSUE_COMMENTS_JSON="$(python3 -I -c 'import json,sys; print(json.dumps([{"user":{"login":"talos-user"},"body":"**PM spec:**\n"+sys.argv[1]}]))' "$2")"; }
claim() { printf '{"vcs":{"provider":"github","repo":"acme/widget"},"issues":{"assignee":"%s"},"roles":{"validator":false}}' "$1" > "$PIPELINE_CONFIG"; : > "$GH_LOG"; }
mine() { sed "s/^{/{\"me\":\"$1\",/" state > drop9; mv drop9 state; }  # as collect answers
state; mine alice; claim alice
as_token "$bad" "$good"; nx --issue 9
assert_contains "$out" 'stage=developer' 'AC53 claim login differs: the spec the token posted counts'
as_token 'Greet politely.' "$bad"; nx --issue 9
assert_contains "$out" 'stage=pm' 'AC51 claim login differs: an unmapped PM spec is refused'
printf '%s' '{"comments":[{"author":{"login":"talos-user"},"body":"x\n\nspec: key=spec-0123456789abcdef\n\n<!-- talos:spec -->"}]}' > comments
pr reviewer; mine alice; as_token "$good" "$good"; issue pipeline:review "$good"; nx
assert_contains "$out" 'reason=spec-changed pr=12' 'AC52 claim login differs: the token still authors the PR stamp'
state; mine talos-user; claim self; as_token "$bad" "$good"; nx --issue 9
assert_eq '1' "$(grep -c ' user$' "$GH_LOG")" 'AC54 a claim by the token login reads it once'
finish
