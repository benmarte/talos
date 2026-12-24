#!/usr/bin/env bash
# test-scoped-collect-perf-1208.sh -- a scoped routing pass reads only what its
# answer depends on, and the repo-wide slow-changing reads are reused across
# processes (#1208). In a repo with 300 open issues and 30 open PRs one
# `talos.sh next --issue N` still cost 41-80 core REST calls: `list-issues` and
# `list-assignees` each paged every open issue, `list-needs-owner` listed the
# whole label and read every other issue's thread, and the base branch's
# protection was read again by every process, so nothing carried over.
#   AC1 (test) a scoped collect makes no paginated open-issue list read (neither
#       the list-issues nor the list-assignees pagination) and reads issue N with
#       a single issue read
#   AC2 (test) a scoped collect makes no label-wide needs-owner list read and no
#       comments read for any issue other than N
#   AC3 (test) a second unscoped next process for the same repo within the TTL
#       replays assignees, needs-owner and base protection from the cache (no
#       branch-protection or ruleset read, no label-wide needs-owner read, the
#       open-issue endpoint paginated once not twice); after a write verb the
#       next pass re-reads all of them
#   AC4 (test) a warm `next --issue N` (second scoped process, same repo, within
#       the TTL) makes fewer than 15 REST calls
#   AC5 (same) `next --issue N` answers the same action and stage for issues in
#       each stage and in each wait as before -- green on base by construction
#   AC6 (test) the unscoped state and answer are unchanged (a cold pass still
#       reads the full open-issue list) and a cache replay is byte-for-byte the
#       live verb body -- re-marked from (same) in the fix round: the replay
#       clause asserts the new cache, which no test can show green at the red
#       commit (the QA verdict on #1212 asked for exactly this re-mark)
#
# The real scripts run in a copy of the scripts dir whose pipeline-vcs.sh is a
# recording wrapper around the real one; `gh` is a fake GitHub REST API that
# paginates its listings, so every page shows up as its own logged call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
# A Talos run exports these; a profile the sandbox config does not define makes
# every config read fail closed, so the fixture's own config decides.
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE
# A stage session exports the repo and base through the config env column: the
# fixture's own config and git remote must decide, not the caller's.
unset PIPELINE_REPO PIPELINE_BASE_BRANCH

export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
# What `talos.sh next` and `talos.sh run` export: the pass asks pipeline-vcs.sh to
# reuse the repo-wide reads across its processes. The last section checks that a
# verb run on its own asks for nothing and reads live.
export TALOS_REPO_CACHE=1
# issues.claim on (the default, with issues.assignee self), the draft window and
# the QA stage, and the queue's candidate CI mode: that combination is what makes
# every collect read the base branch's protection.
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "roles": {"adversarial": false}, "pr": {"draft": true}, "merge": {"queue": "talos", "queue_ci": "candidate"}}\n' > "$PIPELINE_CONFIG"

SCR="$SANDBOX/scripts"
BIN="$SANDBOX/bin"
export GH_FX="$SANDBOX/fx.json" GH_CALLS="$SANDBOX/gh.calls" VERB_LOG="$SANDBOX/verbs.log"
mkdir -p "$BIN"
cp -R "$TALOS_ROOT/scripts" "$SCR"
mv "$SCR/pipeline-vcs.sh" "$SCR/pipeline-vcs-real.sh"
cat > "$SCR/pipeline-vcs.sh" <<'TALOS_verbwrapKd7Qp2Wm'
#!/usr/bin/env bash
# Records the provider verb, then runs the real script from the same directory.
printf '%s\n' "${1:-}" >> "${VERB_LOG:?}"
exec bash "$(dirname "$0")/pipeline-vcs-real.sh" "$@"
TALOS_verbwrapKd7Qp2Wm

cat > "$BIN/gh" <<'TALOS_ghstubXv9Rn4Tb'
#!/usr/bin/env python3
# A small fake GitHub REST API behind `gh api -i`. The open-issue and open-PR
# listings honour per_page and answer a Link rel="next" while items remain, so a
# pass that pages them logs one call per page.
import json, os, re, sys
from urllib.parse import parse_qs

argv = sys.argv[1:]
if argv[:2] == ['auth', 'token']:
    print('stub-token')
    sys.exit(0)
if argv[:2] != ['api', '-i']:
    sys.exit(1)
method, path, i = 'GET', '', 2
while i < len(argv):
    if argv[i] in ('-X', '-H', '--input'):
        i += 2
    else:
        path = argv[i]
        i += 1
fx = json.load(open(os.environ['GH_FX']))
with open(os.environ['GH_CALLS'], 'a') as f:
    f.write('%s %s\n' % (method, path))
rest = re.sub(r'^repos/[^/]+/[^/]+/?', '', path)
head, _, query = rest.partition('?')
qs = parse_qs(query)
clean = rest.split('?')[0]
status, body, extra = 200, None, []
_failing = False
for _fk, _fc in (fx.get('fail') or {}).items():
    if rest.startswith(_fk):
        status, body, _failing = _fc, {'message': 'stub failure'}, True


def names(item):
    return [l.get('name') for l in (item.get('labels') or [])]


def listing(items, path_base):
    """One page of `items`, plus the Link header that asks for the next one."""
    per = int(qs.get('per_page', ['30'])[0])
    num = int(qs.get('page', ['1'])[0])
    start = (num - 1) * per
    if start + per < len(items):
        # The caller's own query order is kept, so every page of one listing logs
        # the same path prefix.
        keep = '&'.join(p for p in query.split('&') if p and not p.startswith('page='))
        extra.append('Link: <https://api.github.com/repos/acme/widget/%s?%s&page=%d>; rel="next"'
                     % (path_base, keep, num + 1))
    return items[start:start + per]


if _failing:
    pass
elif method != 'GET':
    body = {'ok': True}
else:
    m = re.match(r'^issues/(\d+)/comments$', clean)
    if head == 'issues' and 'labels' in qs:
        # The REST issues endpoint serves pull requests too (they carry a
        # `pull_request` key), and the label-wide needs-owner read keeps them:
        # an owner question parked on a PR is answered from this listing.
        _lab = [x for x in fx['issues'] if qs['labels'][0] in names(x)]
        _lab += [dict(p, state='open',
                      pull_request={'url': 'https://github.com/acme/widget/pull/%d' % p['number']})
                 for p in fx['prs'] if qs['labels'][0] in names(p)]
        body = listing(sorted(_lab, key=lambda x: x['number']), 'issues')
    elif head == 'issues':
        body = listing(fx['issues'], 'issues')
    elif head == 'pulls':
        body = listing(fx['prs'], 'pulls')
    elif m:
        body = fx['comments'].get(m.group(1), [])
    elif re.match(r'^pulls/\d+$', clean):
        body = next((p for p in fx['prs'] if p['number'] == int(clean.split('/')[1])), None)
    elif re.match(r'^issues/\d+$', clean):
        body = next((x for x in fx['issues'] if x['number'] == int(clean.split('/')[1])), None)
    elif clean == 'user':
        body = {'login': 'tester'}
    elif clean == 'rate_limit':
        body = {'resources': {}}
    elif re.match(r'^branches/[^/]+/protection/required_status_checks$', clean):
        body = fx.get('protection', {'required_status_checks': None})
    elif re.match(r'^branches/[^/]+/protection/enforce_admins$', clean):
        body = {'enabled': False}
    elif re.match(r'^branches/[^/]+$', clean):
        body = {'name': clean.split('/')[1], 'protected': fx.get('branch_protected', False)}
    elif re.match(r'^rules/branches/[^/]+$', clean):
        body = fx.get('rules', [])
    elif re.match(r'^rulesets/\d+$', clean):
        body = {}
    elif re.match(r'^pulls/\d+/files$', clean):
        body = []
    elif re.match(r'^commits/[0-9a-f]+/check-runs$', clean):
        body = {'total_count': 0, 'check_runs': []}
    elif re.match(r'^commits/[0-9a-f]+/status$', clean):
        body = {'state': 'pending', 'statuses': []}
    elif re.match(r'^issues/\d+/labels$', clean):
        body = []
    elif clean == '':
        body = fx.get('repo', {'full_name': 'acme/widget', 'permissions': {'admin': False}})
if body is None:
    status = 404
    body = {'message': 'Not Found'}
out = 'HTTP/2.0 %d X\r\nContent-Type: application/json\r\n' % status
out += ''.join(h + '\r\n' for h in extra)
sys.stdout.write(out + '\r\n' + json.dumps(body))
if status >= 400:
    sys.stderr.write('gh: stub (HTTP %d)\n' % status)
    sys.exit(1)
TALOS_ghstubXv9Rn4Tb
chmod +x "$BIN/gh"
export PATH="$BIN:$PATH"

# ── the fixture ──────────────────────────────────────────────────────────────
# 300 open issues (1..300), every one assigned to the operator, and 30 open PRs
# (1001..1030) closing issues 1..30. Issues 50, 60 and 70 carry
# pipeline:needs-owner with a marker comment of their own, so one label-wide read
# costs three comment reads. Issues 1..8 hold the stage table AC5 walks.
python3 -I - "$GH_FX" <<'TALOS_fxbuildYc3Hs8Lp'
import json, sys

APPROVALS = [('qa', 'qa:pass'), ('docs', 'docs:done'), ('reviewer', 'review:approved'),
             ('security', 'security:approved')]
# issue -> (approval roles, draft, extra PR labels, issue labels)
STAGES = {
    1: ([], False, [], []),
    2: (['qa'], False, [], []),
    3: (['qa', 'docs'], False, [], []),
    4: (['qa', 'docs', 'reviewer'], False, [], []),
    5: (['qa', 'docs', 'reviewer', 'security'], False, [], []),
    6: ([], True, [], []),
    7: ([], False, ['pipeline:blocked'], []),
    8: ([], False, [], ['pipeline:needs-owner']),
    # 9: the owner question parked on the PR, not the issue (#582, #639): the
    # label-wide read answers PR entries too, so `next --issue 9` resumes the
    # PR (#1212 adversarial note: the scoped shortcut must not drop them).
    9: ([], False, ['pipeline:needs-owner'], []),
}
prs, comments, issues = [], {}, []
for k in range(1, 301):
    labels = ['pipeline:needs-owner'] if k in (50, 60, 70) else []
    if k == 8:
        labels = STAGES[8][3]
    if k == 1:
        labels = ['pipeline:ready']
    issues.append({'number': k, 'title': 'issue %d' % k, 'body': 'b', 'state': 'open',
                   'labels': [{'name': l} for l in labels], 'user': {'login': 'tester'},
                   'assignees': [{'login': 'tester'}]})
    if labels:
        comments[str(k)] = [{'id': 900000 + k, 'user': {'login': 'tester'},
                             'created_at': '2026-11-01T00:00:00Z',
                             'body': '**Agent:** pm (talos)\n\nWhich option?\n\n<!-- talos:needs-owner -->'}]
for n in range(1001, 1031):
    k = n - 1000
    held, draft, pr_labels, _ = STAGES.get(k, ([], False, [], []))
    sha = '%040x' % n
    prs.append({'number': n, 'title': 'PR %d' % n, 'draft': draft,
                'head': {'ref': 'fix/issue-%d-x' % k, 'sha': sha, 'repo': {'full_name': 'acme/widget'}},
                'base': {'ref': 'main', 'repo': {'full_name': 'acme/widget'}},
                'labels': [{'name': l} for l in pr_labels], 'body': 'Closes #%d' % k})
    comments[str(n)] = [{'id': n * 10 + i, 'user': {'login': 'tester'},
                         'created_at': '2026-11-01T00:00:00Z',
                         'body': 'ok\n<!-- talos:approval sha=%s role=%s -->' % (sha, APPROVALS[i][0])}
                        for i in range(len(held))]
# PR 1009 (issue 9's): a needs-owner marker with an owner reply after it, so
# the label-wide read says answered and the scoped pass must resume the PR.
comments['1009'] = [
    {'id': 91009, 'user': {'login': 'tester'}, 'created_at': '2026-11-02T00:00:00Z',
     'body': '**Agent:** pm (talos)\n\nWhich approach: A or B?\n\n<!-- talos:needs-owner -->'},
    {'id': 91010, 'user': {'login': 'tester'}, 'created_at': '2026-11-03T00:00:00Z',
     'body': 'A -- go with approach A.'}]
json.dump({'prs': prs, 'issues': issues, 'comments': comments}, open(sys.argv[1], 'w'))
TALOS_fxbuildYc3Hs8Lp

TALOS="$SCR/talos.sh"
SF="$SCR/pipeline-status-file.sh"
reset_calls() { : > "$GH_CALLS"; : > "$VERB_LOG"; reset_leases; }
drop_repo_cache() { rm -rf "${HOME:?}/.cache/talos/repo"; }
calls() { cat "$GH_CALLS"; }
# n_calls REGEX: how many logged REST calls matched (0 when none).
n_calls() { grep -Ec "$1" "$GH_CALLS" || true; }
# other_comment_reads ALLOWED: the comment threads read that are not issue N nor
# one of its own PRs (ALLOWED is a grep -E alternation of the allowed numbers).
other_comment_reads() {
  grep -Eo 'GET repos/acme/widget/issues/[0-9]+/comments' "$GH_CALLS" | grep -Ev "/($1)/comments" | sort -u || true
}

# ── AC1 / AC2: the scoped collect's read set ─────────────────────────────────
drop_repo_cache; reset_calls
OUT="$(bash "$SF" collect --issue 3 2>"$SANDBOX/err")"; RC=$?
assert_eq "0" "$RC" "AC1 the scoped collect exits 0" "$(cat "$SANDBOX/err")"
assert_eq "0" "$(n_calls '^GET repos/acme/widget/issues\?')" \
  "AC1 the scoped collect pages the open-issue list not at all (no list-issues, no list-assignees pagination)"
assert_eq "GET repos/acme/widget/issues/3" \
  "$(grep -Eo 'GET repos/acme/widget/issues/[0-9]+$' "$GH_CALLS" | sort -u | tr '\n' ' ' | sed 's/ $//')" \
  "AC1 issue 3 is read with a single issue read, and it is the only issue read"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/issues/3$')" \
  "AC1 the scoped collect reads issue 3 once, not once per repo-wide read that wants it"
assert_eq "0" "$(n_calls '^GET repos/acme/widget/issues\?state=open&labels=')" \
  "AC2 the scoped collect makes no label-wide needs-owner list read"
assert_eq "" "$(other_comment_reads '3|1003')" \
  "AC2 the scoped collect reads no comments thread but issue 3's and its own PR's"
assert_contains "$(calls)" "GET repos/acme/widget/pulls?state=open" "AC1 control: the scoped collect still reads the PR list"
python3 -I -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d.get("scope")==3 else 1)' <<<"$OUT" \
  && pass "AC1 control: the scoped state still carries its scope" \
  || fail "AC1 control: the scoped state still carries its scope" "no scope=3 in: $(printf '%s' "$OUT" | head -c 200)"

# ── AC3: the repo-wide reads carry across processes ──────────────────────────
drop_repo_cache; reset_calls
bash "$TALOS" next >/dev/null 2>"$SANDBOX/err"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/branches/main')" \
  "AC3 the cold pass reads the base branch" "$(cat "$SANDBOX/err")"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/rules/branches/main')" \
  "AC3 the cold pass reads the rules in force on the base branch"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/issues\?state=open&labels=')" \
  "AC3 the cold pass reads the label-wide needs-owner list"
assert_eq "6" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC3 the cold pass pages the open-issue endpoint twice: the issue list and the assignee map"

reset_calls
bash "$TALOS" next >/dev/null 2>"$SANDBOX/err"
assert_eq "0" "$(n_calls '^GET repos/acme/widget/branches/|^GET repos/acme/widget/rules')" \
  "AC3 the warm pass reads no branch protection and no ruleset"
assert_eq "0" "$(n_calls '^GET repos/acme/widget/issues\?state=open&labels=')" \
  "AC3 the warm pass makes no label-wide needs-owner read"
assert_eq "3" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC3 the warm pass paginates the open-issue endpoint once, not twice"

reset_calls
bash "$SCR/pipeline-vcs.sh" label-issue 3 --add pipeline:dev >/dev/null 2>"$SANDBOX/err"
reset_calls
bash "$TALOS" next >/dev/null 2>"$SANDBOX/err"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/rules/branches/main')" \
  "AC3 the pass after a write verb re-reads the base branch's rules" "$(cat "$SANDBOX/err")"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/issues\?state=open&labels=')" \
  "AC3 the pass after a write verb re-reads the label-wide needs-owner list"
assert_eq "6" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC3 the pass after a write verb re-reads the assignee map as well as the issue list"

# The drop hook is the client's, not the asking pass's: `talos.sh claim`, `done`,
# `gate` and every verb run on its own never export TALOS_REPO_CACHE (only
# `next` and `run` ask for the reuse), yet their writes change exactly the three
# answers the cache holds. A write from such a process must still empty the
# directory, or the next pass replays the pre-write world for the rest of the TTL.
drop_repo_cache; reset_calls
bash "$TALOS" next >/dev/null 2>&1                     # the cold pass fills the cache
reset_calls
env -u TALOS_REPO_CACHE bash "$SCR/pipeline-vcs.sh" label-issue 3 --add pipeline:dev >/dev/null 2>"$SANDBOX/err"
assert_contains "$(calls)" "repos/acme/widget/issues/3/labels" \
  "AC3 control: the write from a process that never asked for the cache went through the client" \
  "$(cat "$SANDBOX/err")"
reset_calls
bash "$TALOS" next >/dev/null 2>&1
assert_eq "1" "$(n_calls '^GET repos/acme/widget/rules/branches/main')" \
  "AC3 a write that did not ask for the cache drops it: the base rules are re-read" "$(cat "$SANDBOX/err")"
assert_eq "1" "$(n_calls '^GET repos/acme/widget/issues\?state=open&labels=')" \
  "AC3 a write that did not ask for the cache drops it: the needs-owner list is re-read"
assert_eq "6" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC3 a write that did not ask for the cache drops it: the assignee map is re-read"

# ── AC4: a warm scoped pass is cheap ─────────────────────────────────────────
drop_repo_cache; reset_calls
bash "$TALOS" next --issue 3 >/dev/null 2>&1          # the cold scoped pass warms the cache
reset_calls
OUT="$(bash "$TALOS" next --issue 3 2>"$SANDBOX/err")"
WARM="$(wc -l < "$GH_CALLS" | tr -d ' ')"
if [ "$WARM" -lt 15 ] 2>/dev/null; then
  pass "AC4 a warm next --issue N makes fewer than 15 REST calls ($WARM)"
else
  fail "AC4 a warm next --issue N makes fewer than 15 REST calls" "$WARM calls: $(calls)"
fi

# ── AC5: the scoped answer is unchanged, stage by stage and wait by wait ─────
for CASE in "1 action=dispatch stage=qa pr=1001 issue=1" \
            "2 action=dispatch stage=docs pr=1002 issue=2" \
            "3 action=dispatch stage=reviewer pr=1003 issue=3" \
            "4 action=dispatch stage=security pr=1004 issue=4" \
            "5 action=merge pr=1005 issue=5" \
            "6 action=dispatch stage=docs pr=1006 issue=6" \
            "7 action=wait reason=blocked issue=7 pr=1007 on=pr" \
            "8 action=ask-owner issue=8 question=Which option?" \
            "9 action=dispatch stage=developer pr=1009 issue=9"; do
  set -- $CASE
  N="$1"; shift
  reset_calls
  OUT="$(bash "$TALOS" next --issue "$N" 2>"$SANDBOX/err")"
  assert_eq "$*" "$OUT" "AC5 next --issue $N answers $*" "$(cat "$SANDBOX/err")"
done

# ── AC6: the unscoped state, and a replay is the live body ───────────────────
drop_repo_cache; reset_calls
COLD="$(bash "$SF" collect 2>"$SANDBOX/err")"; RC=$?
assert_eq "0" "$RC" "AC6 the unscoped collect exits 0" "$(cat "$SANDBOX/err")"
assert_eq "6" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC6 a cold unscoped pass still reads the full open-issue list"
reset_calls
WARM="$(bash "$SF" collect 2>"$SANDBOX/err")"
assert_eq "$COLD" "$WARM" "AC6 the warm unscoped state is the cold one"
assert_eq "0" "$(n_calls '^GET repos/acme/widget/issues\?state=open&labels=')" \
  "AC6 control: the warm unscoped pass served needs-owner from the cache"

# The reuse is asked for, never assumed: a verb outside such a pass reads live,
# and reads live again (#554's rule for the pass cache, one level up).
drop_repo_cache; reset_calls
env -u TALOS_REPO_CACHE bash "$SCR/pipeline-vcs.sh" list-assignees >/dev/null 2>&1
assert_eq "3" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC6 control: a verb outside a pass reads the assignee map live"
reset_calls
env -u TALOS_REPO_CACHE bash "$SCR/pipeline-vcs.sh" list-assignees >/dev/null 2>&1
assert_eq "3" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC6 control: and reads it live again, with nothing asked for"

# byte for byte: the verb's stdout, stderr and exit status, replayed
drop_repo_cache
bash "$SCR/pipeline-vcs.sh" list-assignees >"$SANDBOX/live.out" 2>"$SANDBOX/live.err"; LIVE_RC=$?
reset_calls
bash "$SCR/pipeline-vcs.sh" list-assignees >"$SANDBOX/replay.out" 2>"$SANDBOX/replay.err"; REPLAY_RC=$?
assert_eq "0" "$(n_calls '.')" "AC6 the replayed list-assignees made no REST call at all"
assert_eq "$LIVE_RC" "$REPLAY_RC" "AC6 the replay keeps the verb's exit status"
if cmp -s "$SANDBOX/live.out" "$SANDBOX/replay.out" && cmp -s "$SANDBOX/live.err" "$SANDBOX/replay.err"; then
  pass "AC6 the replay is byte-for-byte the live body"
else
  fail "AC6 the replay is byte-for-byte the live body" "stdout or stderr differs"
fi

# positive control for what is stored: a failed read is no answer, so the next
# pass reads live rather than replaying the failure.
drop_repo_cache
python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d["fail"]={"issues?state=open&per_page=100": 500}; json.dump(d, open(sys.argv[1], "w"))' "$GH_FX"
bash "$SCR/pipeline-vcs.sh" list-assignees >/dev/null 2>&1
python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d["fail"]={}; json.dump(d, open(sys.argv[1], "w"))' "$GH_FX"
reset_calls
bash "$SCR/pipeline-vcs.sh" list-assignees >"$SANDBOX/after.out" 2>/dev/null; AFTER_RC=$?
assert_eq "0" "$AFTER_RC" "AC6 control: the pass after a failed read succeeds"
assert_eq "3" "$(n_calls '^GET repos/acme/widget/issues\?state=open&per_page=100')" \
  "AC6 control: a failed read is not stored, so the next pass reads live"

finish
