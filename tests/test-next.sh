#!/usr/bin/env bash
# test-next.sh -- sprint issues Talos cannot route, with the fix, and the
# optional current-sprint preference (#1136):
#   AC1  the sprint parser returns only the open issues of this repo whose
#        iteration covers today
#   AC2  list-sprint exits 2 with nothing on stdout for the file provider
#   AC3  collect --sprint yes lists the unroutable sprint issues and why
#   AC4  a failed or non-JSON list-sprint leaves the state as it was
#   AC5  without --sprint yes there is no list-sprint call
#   AC6  state --summary reads the sprint once, next (preference off) never
#   AC7  the `where=sprint:` line
#   AC8  next --issue on an unlabelled issue names the label to add
#   AC9  next --issue on an unassigned issue names the claim
#   AC10 every other reason=none and reason=theirs stay bare
#   AC11 with issues.prefer_current_sprint the current sprint comes first
#   AC12 without it the pick order is unchanged
#   AC13 the two new keys are in the defaults table
# AC14-AC17 are prose.
#
# Everything runs on stubs under make_sandbox: no GitHub call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
unset PIPELINE_REPO PIPELINE_BASE_BRANCH PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER TALOS_NOW

export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
NEXT_PY="$TALOS_ROOT/scripts/pipeline-next.py"
ERR="$SANDBOX/stderr"

# ── AC1: the parser ──────────────────────────────────────────────────────────
python3 -I - "$SANDBOX/pages.json" <<'TALOS_pagesHv3Kq9TzLm'
import json, sys

def value(field, start, days):
    return {'__typename': 'ProjectV2ItemFieldIterationValue', 'startDate': start,
            'duration': days, 'field': {'name': field}}

def item(n, *values, kind='Issue', state='OPEN', repo='acme/widget'):
    content = {'__typename': kind, 'number': n, 'state': state, 'repository': {'nameWithOwner': repo}}
    if kind == 'DraftIssue':
        content = {'__typename': kind}
    return {'content': content, 'fieldValues': {'nodes': [{'__typename': 'ProjectV2ItemFieldTextValue'}] + list(values)}}

def page(items, more):
    return {'data': {'repositoryOwner': {'projectV2': {'items': {
        'nodes': items, 'pageInfo': {'hasNextPage': more, 'endCursor': 'c1' if more else None}}}}}}

NOW = value('Sprint', '2026-12-01', 14)
PAST = value('Sprint', '2026-11-17', 14)
FUTURE = value('Sprint', '2026-12-15', 14)
QUARTER = value('Quarter', '2026-10-01', 90)
first = [item(11, NOW), item(13, NOW, state='CLOSED'), item(14, NOW, kind='PullRequest'),
         item(0, NOW, kind='DraftIssue'), item(15, NOW, repo='other/repo'), item(16, PAST)]
second = [item(17, FUTURE), item(18, PAST, QUARTER), item(19), item(12, NOW),
          item(20, value('Sprint', '2026-12-05', 7)), item(21, value('Sprint', '2026-11-28', 7)),
          item(22, QUARTER)]
with open(sys.argv[1], 'w') as f:
    f.write(json.dumps(page(first, True)) + '\n' + json.dumps(page(second, False)) + '\n')
TALOS_pagesHv3Kq9TzLm
# 2026-12-05 12:00:00 UTC
NOON="$(python3 -I -c 'import calendar; print(calendar.timegm((2026, 12, 5, 12, 0, 0)))')"
OUT="$(TALOS_NOW="$NOON" python3 -I "$NEXT_PY" sprint-items --repo acme/widget --field "" < "$SANDBOX/pages.json" 2>"$ERR")"
assert_eq '{"issues": [11, 12, 20]}' "$OUT" "AC1 only this repo's open issues of the iteration covering today (first iteration field)" "$(cat "$ERR")"
OUT="$(TALOS_NOW="$NOON" python3 -I "$NEXT_PY" sprint-items --repo acme/widget --field Quarter < "$SANDBOX/pages.json" 2>"$ERR")"
assert_eq '{"issues": [18, 22]}' "$OUT" "AC1 board.iteration_field picks which field's iteration counts" "$(cat "$ERR")"
OUT="$(printf '{"errors": [{"message": "no"}]}' | python3 -I "$NEXT_PY" sprint-items --repo acme/widget --field "" 2>/dev/null)"
assert_eq "1|" "$?|$OUT" "AC1 a GraphQL error is no answer: exit 1, nothing on stdout"

# ── AC2: the file provider ───────────────────────────────────────────────────
printf '{"vcs": {"provider": "file"}, "board": {"project_number": 1}}\n' > "$PIPELINE_CONFIG"
OUT="$(bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" list-sprint 2>/dev/null)"
assert_eq "2|" "$?|$OUT" "AC2 list-sprint exits 2 with nothing on stdout for the file provider"

# ── AC3, AC4, AC5: collect ───────────────────────────────────────────────────
export FX="$SANDBOX/fx"
mkdir -p "$FX"
cat > "$SANDBOX/vcs-stub.sh" <<'TALOS_vcsstubRw5Nc2Jd'
#!/usr/bin/env bash
# Answers a verb from $FX/<verb> (exit code from $FX/<verb>.rc), logs every call.
printf '%s\n' "$1" >> "${FX:?}/calls.log"
cat "$FX/$1" 2>/dev/null
[ -f "$FX/$1.rc" ] && exit "$(cat "$FX/$1.rc")"
exit 0
TALOS_vcsstubRw5Nc2Jd
python3 -I - "$FX" <<'TALOS_collectfxPm7Qs4Xb'
import json, sys
d = sys.argv[1]
def put(name, value):
    with open('%s/%s' % (d, name), 'w') as f:
        f.write(json.dumps(value))
put('list-issues', [{'number': n, 'labels': [{'name': 'pipeline:ready'}] if n == 4 else []} for n in range(1, 6)])
put('list-assignees', {'2': ['me'], '3': ['bob'], '4': ['me'], '5': ['me']})
put('list-prs', [{'number': 50, 'headRefName': 'fix/issue-5-x', 'baseRefName': 'main', 'isCrossRepository': False,
                  'headRefOid': 'a' * 40, 'isDraft': False, 'labels': []}])
put('list-needs-owner', [])
put('list-sprint', {'issues': [1, 2, 3, 4, 5]})
TALOS_collectfxPm7Qs4Xb
: > "$FX/check-approval-sha"
collect() {  # extra collect options
  : > "$FX/calls.log"
  python3 -I "$NEXT_PY" collect --vcs "$SANDBOX/vcs-stub.sh" --roles qa --me me --merge-auto true \
    --required-checks no --pr-draft false --talos-labels pipeline:ready,pipeline:dev,qa:pass \
    --branch-prefixes fix,feat --base-branch main "$@" 2>"$ERR"
}
key() { python3 -I -c 'import json, sys; print(json.dumps(json.load(sys.stdin).get(sys.argv[1]), sort_keys=True))' "$1"; }

OUT="$(collect --sprint yes --prefer-sprint false)"
assert_eq '{"current": [1, 2, 3, 4, 5], "prefer": false, "unroutable": [{"n": 1, "why": ["unassigned", "no-label"]}, {"n": 2, "why": ["no-label"]}, {"n": 3, "owner": "bob", "why": ["theirs"]}]}' \
  "$(printf '%s' "$OUT" | key sprint)" "AC3 exactly the unassigned, the unlabelled and the other operator's issue are unroutable" "$(cat "$ERR")"

BASE="$(collect)"
assert_eq "0" "$(grep -cx 'list-sprint' "$FX/calls.log")" "AC5 without --sprint yes there is no list-sprint call"
assert_eq "null" "$(printf '%s' "$BASE" | key sprint)" "AC5 without --sprint yes the state has no sprint key"

printf '1' > "$FX/list-sprint.rc"
OUT="$(collect --sprint yes --prefer-sprint true)"; RC=$?
assert_eq "0|$BASE" "$RC|$OUT" "AC4 a failed list-sprint leaves no sprint key and the rest of the state unchanged" "$(cat "$ERR")"
assert_eq "1" "$(grep -cx 'list-sprint' "$FX/calls.log")" "AC4 control: the failing list-sprint was called"
rm -f "$FX/list-sprint.rc"
printf 'not json' > "$FX/list-sprint"
OUT="$(collect --sprint yes --prefer-sprint true)"; RC=$?
assert_eq "0|$BASE" "$RC|$OUT" "AC4 a non-JSON list-sprint leaves no sprint key and the rest of the state unchanged" "$(cat "$ERR")"

# ── AC7-AC10: the answers, on a stubbed collect and provider ─────────────────
GS="$SANDBOX/gs"
mkdir -p "$GS"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusBn8Wq3Lf'
#!/usr/bin/env bash
cat "${FX:?}/collect.json"
TALOS_stubstatusBn8Wq3Lf
cat > "$GS/pipeline-vcs.sh" <<'TALOS_stubviewZk4Tm7Vh'
#!/usr/bin/env bash
case "$1" in
  view-issue) cat "${FX:?}/view.$2" ;;
  *) echo "pipeline-vcs: $1: not implemented for provider 'stub'" >&2; exit 2 ;;
esac
TALOS_stubviewZk4Tm7Vh
printf '{"vcs": {"provider": "github"}}\n' > "$PIPELINE_CONFIG"
state() {  # $1 = extra members of the collect state
  printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [], "inflight": [], "owners": [], "capped": []%s}' \
    "${1:+, $1}" > "$FX/collect.json"
}
view() { printf '{"title": "t", "body": "b", "labels": [%s]}' "${2:-}" > "$FX/view.$1"; }
talos() { reset_leases; OUT="$(bash "$GS/talos.sh" "$@" 2>"$ERR")"; }
sprint_line() { printf '%s\n' "$OUT" | grep '^where=sprint:' || true; }

state '"sprint": {"current": [12, 13, 14], "prefer": false, "unroutable": [{"n": 12, "why": ["unassigned", "no-label"]}, {"n": 13, "why": ["no-label"]}, {"n": 14, "why": ["theirs"], "owner": "bob"}]}, "unassigned": [12]'
talos state --summary
assert_eq "where=sprint: #12 (unassigned, no label), #13 (no label), #14 (@bob)" "$(sprint_line)" "AC7 the sprint line names each issue and why" "$(cat "$ERR")"
assert_eq "where=in flight: nothing
where=waiting: nothing
where=next: nothing queued
where=unassigned: #12
where=sprint: #12 (unassigned, no label), #13 (no label), #14 (@bob)" "$OUT" "AC7 the sprint line comes after the existing lines"
MANY="$(python3 -I -c 'import json; print(json.dumps([{"n": n, "why": ["no-label"]} for n in range(1, 7)] + [{"n": 7, "why": ["theirs"], "owner": "$(touch pwned)"}]))')"
state "\"sprint\": {\"current\": [], \"prefer\": false, \"unroutable\": $MANY}"
talos state --summary
assert_eq "where=sprint: #1 (no label), #2 (no label), #3 (no label), #4 (no label), #5 (no label), +2 more" "$(sprint_line)" "AC7 at most five entries, then +N more"
state '"sprint": {"current": [], "prefer": false, "unroutable": [{"n": 7, "why": ["theirs"], "owner": "$(touch pwned)"}]}'
talos state --summary
assert_eq "where=sprint: #7 (@?)" "$(sprint_line)" "AC7 a login that is not a login is printed as ?"
state '"sprint": {"current": [3], "prefer": false, "unroutable": []}'
talos state --summary
assert_eq "" "$(sprint_line)" "AC7 an empty list prints no sprint line"
state
talos state --summary
assert_eq "" "$(sprint_line)" "AC7 no sprint key prints no sprint line"

state
view 3 '{"name": "enhancement"}'
talos next --issue 3
assert_eq "action=wait reason=none hint=add-label:pipeline:ready" "$OUT" "AC8 an issue with no pipeline: label names the label to add" "$(cat "$ERR")"
state '"me": "me", "theirs": [], "unassigned": [4]'
talos next --issue 4
assert_eq "action=wait reason=unassigned hint=claim:4" "$OUT" "AC9 an unassigned issue names the claim" "$(cat "$ERR")"
state
view 5 '{"name": "pipeline:epic-decomposed"}'
talos next --issue 5
assert_eq "action=wait reason=none" "$OUT" "AC10 an issue carrying a pipeline: label keeps the bare reason=none" "$(cat "$ERR")"
view 6 '{"name": "pipeline:ready"}'
talos next --issue 6
assert_eq "action=wait reason=none" "$OUT" "AC10 a ready issue the queue cut keeps the bare reason=none" "$(cat "$ERR")"
state '"me": "me", "theirs": [{"kind": "issue", "n": 8, "issue": 8, "owner": "bob"}], "unassigned": []'
talos next --issue 8
assert_eq "action=wait reason=theirs" "$OUT" "AC10 reason=theirs stays bare" "$(cat "$ERR")"

# ── AC6, AC11, AC12: the whole chain over a fake GitHub ──────────────────────
SCR="$SANDBOX/scripts"
BIN="$SANDBOX/bin"
export GH_FX="$SANDBOX/gh.json" VERB_LOG="$SANDBOX/verbs.log"
mkdir -p "$BIN"
cp -R "$TALOS_ROOT/scripts" "$SCR"
mv "$SCR/pipeline-vcs.sh" "$SCR/pipeline-vcs-real.sh"
cat > "$SCR/pipeline-vcs.sh" <<'TALOS_verbwrapXs6Dh1Qp'
#!/usr/bin/env bash
printf '%s\n' "${1:-}" >> "${VERB_LOG:?}"
exec bash "$(dirname "$0")/pipeline-vcs-real.sh" "$@"
TALOS_verbwrapXs6Dh1Qp
cat > "$BIN/gh" <<'TALOS_ghstubJc9Fv2Ny'
#!/usr/bin/env python3
# A small fake GitHub behind `gh api -i`: REST lists and the board's GraphQL.
import json, os, re, sys

argv = sys.argv[1:]
if argv[:2] == ['auth', 'token']:
    print('stub-token')
    sys.exit(0)
if argv[:2] != ['api', '-i']:
    sys.exit(1)
path, payload, i = '', None, 2
while i < len(argv):
    if argv[i] in ('-X', '-H', '--input'):
        if argv[i] == '--input':
            payload = json.load(open(argv[i + 1]))
        i += 2
    else:
        path = argv[i]
        i += 1
fx = json.load(open(os.environ['GH_FX']))
rest = re.sub(r'^repos/[^/]+/[^/]+/?', '', path)
body = None
c = re.match(r'issues/(\d+)/comments', rest)
if path == 'graphql':
    v = payload['variables']
    if (v['owner'], v['num']) == ('acme', 1):
        body = fx['pages'][1 if v.get('after') == 'c1' else 0]
elif rest.startswith('pulls?'):
    body = []
elif rest.startswith('issues?'):
    body = fx['issues']
elif c:
    body = []
elif re.match(r'issues/\d+$', rest):
    body = next((x for x in fx['issues'] if x['number'] == int(rest.split('/')[1])), None)
elif rest == 'user':
    body = {'login': 'tester'}
status = 200 if body is not None else 404
sys.stdout.write('HTTP/2.0 %d X\r\nContent-Type: application/json\r\n\r\n%s' % (status, json.dumps(body)))
if status >= 400:
    sys.stderr.write('gh: stub (HTTP %d)\n' % status)
    sys.exit(1)
TALOS_ghstubJc9Fv2Ny
chmod +x "$BIN/gh"
export PATH="$BIN:$PATH"
# Issue 1 is a p0 and issue 2 a p1 outside the sprint; issue 3 (p1) and the
# unlabelled issue 4 are in it. Issue 4 is on the second page of the board.
python3 -I - "$GH_FX" <<'TALOS_ghfxLd2Ks8Wr'
import datetime, json, sys
start = (datetime.datetime.now(datetime.timezone.utc).date() - datetime.timedelta(days=3)).isoformat()
def issue(n, *labels):
    return {'number': n, 'title': 'issue %d' % n, 'body': 'b', 'state': 'open', 'user': {'login': 'tester'},
            'labels': [{'name': l} for l in labels], 'assignees': [{'login': 'tester'}]}
def item(n):
    return {'content': {'__typename': 'Issue', 'number': n, 'state': 'OPEN', 'repository': {'nameWithOwner': 'acme/widget'}},
            'fieldValues': {'nodes': [{'__typename': 'ProjectV2ItemFieldIterationValue', 'startDate': start,
                                       'duration': 14, 'field': {'name': 'Sprint'}}]}}
def page(n, more):
    return {'data': {'repositoryOwner': {'projectV2': {'items': {
        'nodes': [item(n)], 'pageInfo': {'hasNextPage': more, 'endCursor': 'c1' if more else None}}}}}}
json.dump({'issues': [issue(1, 'pipeline:ready', 'p0'), issue(2, 'pipeline:ready', 'p1'),
                      issue(3, 'pipeline:ready', 'p1'), issue(4)],
           'pages': [page(3, True), page(4, False)]}, open(sys.argv[1], 'w'))
TALOS_ghfxLd2Ks8Wr
chain_cfg() {  # $1 = issues.prefer_current_sprint
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"project_number": 1}, "issues": {"prefer_current_sprint": %s}}\n' "$1" > "$PIPELINE_CONFIG"
}
chain() { reset_leases; : > "$VERB_LOG"; OUT="$(bash "$SCR/talos.sh" "$@" 2>"$ERR")"; }
sprint_reads() { grep -cx 'list-sprint' "$VERB_LOG"; }

chain_cfg false
chain state --summary
assert_eq "1" "$(sprint_reads)" "AC6 state --summary reads the sprint once" "$(cat "$ERR")"
assert_eq "where=sprint: #4 (no label)" "$(sprint_line)" "AC6 the summary shows what the board read found, across pages" "$(cat "$ERR")"
chain next
assert_eq "0" "$(sprint_reads)" "AC6 next with the preference off never reads the sprint"
assert_eq "action=dispatch stage=validator issue=1" "$OUT" "AC12 with the preference off the pick order is unchanged" "$(cat "$ERR")"

chain_cfg true
chain next
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC11 the current-sprint issue comes before an off-sprint p1 and p0" "$(cat "$ERR")"
chain state --summary
assert_contains "$OUT" "where=next: start issue #3" "AC11 the summary's next: line names the same issue" "$(cat "$ERR")"

# ── AC13: the defaults table ─────────────────────────────────────────────────
row() { grep "^$(printf '%s' "$1" | sed 's/\./\\./g')	" "$TALOS_ROOT/scripts/pipeline-defaults.sh" | cut -f2,3; }
assert_eq "bool	false" "$(row issues.prefer_current_sprint)" "AC13 issues.prefer_current_sprint is a bool, default false"
assert_eq "str	" "$(row board.iteration_field)" "AC13 board.iteration_field is a str, default empty"
resolve() { SCRIPT_DIR="$TALOS_ROOT/scripts" bash -c '. "$SCRIPT_DIR/pipeline-cfg-cache.sh"; cfg "$1"' _ "$1" 2>&1; }
printf '{}\n' > "$PIPELINE_CONFIG"
assert_eq "false|" "$(resolve issues.prefer_current_sprint)|$(resolve board.iteration_field)" "AC13 cfg resolves both defaults"
printf '{"issues": {"prefer_current_sprint": true}, "board": {"iteration_field": "Sprint"}}\n' > "$PIPELINE_CONFIG"
assert_eq "true|Sprint" "$(resolve issues.prefer_current_sprint)|$(resolve board.iteration_field)" "AC13 cfg resolves both set values"

finish
