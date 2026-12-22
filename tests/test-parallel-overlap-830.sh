#!/usr/bin/env bash
# test-parallel-overlap-830.sh -- the issue walk of pipeline-next.py prefers
# ready issues whose expected files do not overlap the files of the issues in
# flight (#830, part of #826). Expected files come from a "Files touched" list
# in the issue body (else the PM spec), and from `area:*` labels when there is
# no list. A generated file never overlaps; two migrations always do. Overlap
# demotes, never blocks. Runs `pipeline-next.py issue-side` against a stub
# provider: no GitHub read, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
unset TALOS_RESOURCE_SLOTS TALOS_RISK_ORDER

NEXT="$TALOS_ROOT/scripts/pipeline-next.py"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$STUB_DIR"

cat > "$SANDBOX/vcs.sh" <<'TALOS_stubvcs830Qm7'
#!/usr/bin/env bash
# view-issue <n> [--spec]: $STUB_DIR/view-issue.<n>[.spec].json (the spec read
# falls back to the plain answer); every call is logged.
printf '%s\n' "$*" >> "${STUB_DIR:?}/calls.log"
[ "$1" = "view-issue" ] || exit 1
f="$STUB_DIR/view-issue.$2.json"
if [ "${3:-}" = "--spec" ] && [ -f "$STUB_DIR/view-issue.$2.spec.json" ]; then f="$STUB_DIR/view-issue.$2.spec.json"; fi
[ -f "$f" ] || exit 1
cat "$f"
TALOS_stubvcs830Qm7

# issue <n> <labels,|-> <body> : issue #n's plain view-issue answer.
issue() {
  python3 -I -c "
import json, sys
labels = [] if sys.argv[2] == '-' else [{'name': x} for x in sys.argv[2].split(',')]
print(json.dumps({'number': int(sys.argv[1]), 'title': 'issue ' + sys.argv[1], 'labels': labels, 'body': sys.argv[3], 'comments': []}))" \
    "$1" "$2" "$3" > "$STUB_DIR/view-issue.$1.json"
}
# spec <n> <comment body> : issue #n's --spec answer, one PM spec comment.
spec() {
  python3 -I -c "
import json, sys
print(json.dumps({'title': 't', 'body': '', 'labels': [], 'comments': [{'body': sys.argv[2]}]}))" \
    "$1" "$2" > "$STUB_DIR/view-issue.$1.spec.json"
}
# files <path...> : a body with a Files touched list.
files() {
  local _b=$'Part of #1\n\n## Files touched\n' _p
  for _p in "$@"; do _b="$_b- $_p"$'\n'; done
  printf '%s' "$_b"
}
# state <queued,|-> <inflight,|-> [priority-json]
state() {
  python3 -I -c "
import json, sys
ids = lambda s: [] if s == '-' else [int(x) for x in s.split(',')]
d = {'prs': [], 'pr_total': 0, 'ignored': 0, 'blocked': [], 'queued': ids(sys.argv[1]), 'held': [],
     'inflight': ids(sys.argv[2]), 'owners': [], 'capped': []}
if len(sys.argv) > 3 and sys.argv[3]: d['priority'] = json.loads(sys.argv[3])
print(json.dumps(d))" "$1" "$2" "${3-}" > "$SANDBOX/state.json"
}
# walk <max-parallel|-> <leased,|-> [options] : the issue-side answer into OUT.
walk() {
  local _l="" _m=()
  [ "$2" = "-" ] || _l="$2"
  [ "$1" = "-" ] || _m=(--max-parallel "$1")
  shift 2
  OUT="$(python3 -I "$NEXT" issue-side "$SANDBOX/state.json" --vcs "$SANDBOX/vcs.sh" \
    --roles "${WALK_ROLES:-validator}" --label-filter pipeline:ready --skip-labels '' \
    ${_m[@]+"${_m[@]}"} --pm-skip false --leased "$_l" "$@" 2>"$SANDBOX/why")"
  RC=$?
}
reset() { rm -f "$STUB_DIR"/*; }

# ── AC1: the cap arithmetic (existing behaviour, pinned) ──────────────────────
reset
for _n in 1 2 3 4 5; do issue "$_n" "pipeline:ready" ""; done
state "5" "-"
walk 4 "1,2,3"
assert_eq "action=dispatch stage=validator issue=5" "$OUT" "AC1 max-parallel 4 dispatches a ready issue while 3 leases are held"
walk 4 "1,2,3,4"
assert_eq "action=wait reason=cap held=1,2,3,4" "$OUT" "AC1 max-parallel 4 answers wait reason=cap at 4 leases"
walk - "1"
assert_eq "action=wait reason=cap held=1" "$OUT" "AC1 max-parallel unset answers wait reason=cap at one lease"

reset
state "2,3" "1"
walk 1 "1"
assert_eq "action=wait reason=cap held=1" "$OUT" "a full lane never starts new work"
assert_eq "" "$(cat "$STUB_DIR/calls.log" 2>/dev/null)" "no provider reads to rank undispatchable issues"
issue 4 "pipeline:confirmed" ""
state "2,3" "1,4"
walk 1 "1"
assert_eq "action=dispatch stage=developer issue=4" "$OUT" "a full ready queue still resumes an unleased in-flight issue"
assert_eq "view-issue 4" "$(cat "$STUB_DIR/calls.log")" "resumption reads only that issue"

# ── AC2: a files list that overlaps an in-flight issue is demoted ─────────────
reset
issue 1 "pipeline:dev" "$(files scripts/a.sh)"
issue 2 "pipeline:ready" "$(files scripts/a.sh)"
issue 3 "pipeline:ready" "$(files scripts/b.sh)"
state "2,3" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC2 the ready issue with a disjoint files list is dispatched first"
rm "$STUB_DIR/view-issue.3.json"
state "2" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=2" "$OUT" "AC2 an overlapping issue is still dispatched when nothing else fits"
# A trailing parenthesised note is not part of the path, and a backticked path counts.
reset
issue 1 "pipeline:dev" "$(files 'scripts/a.sh (walk ~690)')"
issue 2 "pipeline:ready" "$(files '`scripts/a.sh` the walk')"
issue 3 "pipeline:ready" "$(files scripts/b.sh)"
state "2,3" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC2 a bullet note is stripped and a backticked path is read"
# A backticked word inside the trailing note is not the path.
reset
issue 1 "pipeline:dev" "$(files 'scripts/a.sh (the `issue_side` walk)')"
issue 2 "pipeline:ready" "$(files scripts/a.sh)"
issue 3 "pipeline:ready" "$(files scripts/b.sh)"
state "2,3" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC2 a backticked word in a bullet note is not read as the path"
# A padded heading or bullet line cannot stall the walk.
reset
_pad="$(python3 -I -c "print(' ' * 60000)")"
issue 1 "pipeline:dev" "## Files touched${_pad}x"$'\n- scripts/a.sh'
issue 2 "pipeline:ready" "$(files scripts/a.sh)${_pad}"
state "2" "1"
_t0=$SECONDS
walk 4 "1"
if [ $((SECONDS - _t0)) -le 10 ]; then pass "AC2 a padded heading or bullet line is read in bounded time"; else fail "AC2 a padded heading or bullet line is read in bounded time"; fi

# ── AC3: area labels stand in for a missing files list ────────────────────────
reset
issue 1 "pipeline:dev,area:api" "no list here"
issue 2 "pipeline:ready,area:api" "no list here"
issue 3 "pipeline:ready,area:web" "no list here"
state "2,3" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC3 without any files list the area label decides"
issue 1 "pipeline:dev,bug" "no list here"
issue 2 "pipeline:ready,bug" "no list here"
issue 3 "pipeline:ready,bug" "no list here"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=2" "$OUT" "AC3 only an area: label counts (the queue order stays)"

# ── AC4: the PM spec's list is used when the body has none ────────────────────
reset
issue 1 "pipeline:dev" "$(files scripts/a.sh)"
issue 2 "pipeline:ready" "no list in the body"
issue 3 "pipeline:ready" "$(files scripts/b.sh)"
spec 2 $'**PM spec:** #2\n\n**Files likely to change:**\n- scripts/a.sh (the walk)\n- docs/x.md\n\n**Branch name:** x'
state "2,3" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC4 a files list in the PM spec marks #2 as overlapping"
if grep -q '^view-issue 2 --spec' "$STUB_DIR/calls.log"; then pass "AC4 the spec is read with view-issue --spec"; else fail "AC4 the spec is read with view-issue --spec"; fi

# ── AC5: a generated file is never an overlap ─────────────────────────────────
for _g in internal/db/x/querier.go api/openapi.yaml web/schema.ts authz/generated_x.go; do
  reset
  issue 1 "pipeline:dev" "$(files "$_g")"
  issue 2 "pipeline:ready" "$(files "$_g")"
  issue 3 "pipeline:ready" "$(files scripts/b.sh)"
  state "2,3" "1"
  walk 4 "1"
  assert_eq "action=dispatch stage=validator issue=2" "$OUT" "AC5 a shared $_g does not overlap, the queue order stays"
done

# ── AC6: two migrations overlap whatever their names ──────────────────────────
reset
issue 1 "pipeline:dev" "$(files db/migrations/0042_a.sql)"
issue 2 "pipeline:ready" "$(files db/migrations/0043_b.sql)"
issue 3 "pipeline:ready" "$(files scripts/b.sh)"
state "2,3" "1"
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "AC6 an issue adding a migration waits behind a disjoint one"

# ── AC7: priority stays the first key ─────────────────────────────────────────
reset
issue 1 "pipeline:dev" "$(files scripts/a.sh)"
issue 2 "pipeline:ready,p0" "$(files scripts/a.sh)"
issue 3 "pipeline:ready,p2" "$(files scripts/b.sh)"
state "2,3" "1" '{"2": 0, "3": 2}'
walk 4 "1"
assert_eq "action=dispatch stage=validator issue=2" "$OUT" "AC7 a better priority is dispatched before a non-overlapping worse one"
assert_eq 'view-issue 2' "$(cat "$STUB_DIR/calls.log")" "no overlap reads for an untied priority"
rm -f "$STUB_DIR/calls.log"
state "2,3" "1"
walk 4 -
assert_eq "action=dispatch stage=developer issue=1" "$OUT" "an in-flight resume precedes a ready tie"
assert_eq 'view-issue 1' "$(cat "$STUB_DIR/calls.log")" "resuming never ranks an unreached tie"
reset
issue 2 "pipeline:ready" "$(files scripts/a.sh)"
issue 3 "pipeline:ready" "$(files scripts/b.sh)"
state "2,3" "-"
walk 4 "-"
assert_eq "action=dispatch stage=validator issue=2" "$OUT" "AC7 with nothing in flight the queue order is untouched"
if grep -q -- '--spec' "$STUB_DIR/calls.log"; then fail "AC7 no overlap read with nothing in flight"; else pass "AC7 no overlap read with nothing in flight"; fi

# Resource headroom is independent of the lane count. No issue reads for
# overlap, risk, or routing when nothing could be admitted.
reset
export TALOS_RISK_ORDER=high-first
state "2,3" "1"
for resource in provider inference cpu memory ci; do
  TALOS_RESOURCE_SLOTS="{\"$resource\":0}" walk 4 1 --explain true
  assert_eq "0|action=wait reason=cap hint=resource:$resource" "$RC|$OUT" "$resource exhaustion holds the ready queue"
  assert_eq "schedule resources=$resource" "$(cat "$SANDBOX/why")" "explain names the $resource constraint"
done
for invalid in 'not-json' '{}' '[]' '{"inference":true}' '{"cpu":-1}' '{"memory":0.5}' '{"ci":"1"}' \
               '{"provider":0,"provider":1}' '{"secret-key":1}'; do
  TALOS_RESOURCE_SLOTS="$invalid" walk 4 1 --explain true
  assert_eq '1|stop reason=state-unavailable' "$RC|$OUT" "invalid snapshot fails closed: $invalid"
done
assert_eq 'schedule resources=invalid' "$(cat "$SANDBOX/why")" "malformed input is not reflected"
assert_eq "" "$(cat "$STUB_DIR/calls.log" 2>/dev/null)" "closed admission never reads issues"
issue 1 "pipeline:dev" "$(files scripts/a.sh)"
issue 2 "pipeline:ready" "$(files scripts/b.sh)"
issue 3 "pipeline:ready" "$(files db/migrations/0042_private.sql)"
TALOS_RESOURCE_SLOTS='{"ci":1,"cpu":1,"memory":1,"provider":1,"inference":1}' walk 2 1 --explain true
assert_eq "action=dispatch stage=validator issue=3" "$OUT" "free slots are net of leases and a migration wins a tie"
assert_contains "$(cat "$SANDBOX/why")" 'issue=3 risk=migration' "explain names a migration, not its path"
assert_not_contains "$(cat "$SANDBOX/why")" 'private' "explain omits private filenames"
assert_eq $'view-issue 1\nview-issue 2\nview-issue 3' "$(cat "$STUB_DIR/calls.log")" "risk and overlap share the issue reads"
issue 1 "pipeline:dev" "$(files db/migrations/0041_a.sql)"
walk 2 1 --explain true
assert_eq "action=dispatch stage=validator issue=2" "$OUT" "overlap still demotes a risky migration"
assert_contains "$(cat "$SANDBOX/why")" 'issue=3 overlap=demoted' "overlap explains why risk lost"

reset
state "2,3" "-"
issue 2 "pipeline:ready" "$(files web/index.html)"
issue 3 "pipeline:ready" "no list"
spec 3 $'## Files touched\n- src/AUTH/token.py'
unset TALOS_RISK_ORDER
walk 2 - --risk-areas auth
assert_eq 'action=dispatch stage=validator issue=2' "$OUT" "risk areas alone do not change the queue order"
export TALOS_RISK_ORDER=high-first
walk 2 - --risk-areas auth --explain true
assert_eq 'action=dispatch stage=validator issue=3' "$OUT" "a configured risk area in the PM file list wins a tie"
assert_contains "$(cat "$SANDBOX/why")" 'issue=3 risk=path' "path signal is explained"
issue 3 "pipeline:ready,area:AUTH" "$(files web/login.html)"
walk 2 - --risk-areas auth --explain true
assert_eq 'action=dispatch stage=validator issue=3' "$OUT" "area labels can signal risk independently"
assert_contains "$(cat "$SANDBOX/why")" 'issue=3 risk=area' "area signal is explained"
state "2,3" "-" '{"2":0,"3":1}'
rm -f "$STUB_DIR/calls.log"
walk 2 - --risk-areas auth
assert_eq 'action=dispatch stage=validator issue=2' "$OUT" "risk never jumps priority"
assert_eq 'view-issue 2' "$(cat "$STUB_DIR/calls.log")" "an untied first choice does not fetch lower priority bodies"

reset
state "2,3" "1,4"
issue 1 "pipeline:dev" ""
issue 4 "pipeline:confirmed" ""
TALOS_RESOURCE_SLOTS='{"ci":0,"inference":0}' walk 4 -
assert_eq 'action=wait reason=cap hint=resource:inference' "$OUT" "a hard limit takes precedence over CI pressure on resumes"
TALOS_RESOURCE_SLOTS='{"ci":0}' WALK_ROLES=pm walk 4 - --explain true
assert_eq 'action=dispatch stage=pm issue=4' "$OUT" "CI pressure passes over a developer to resume spec work"
assert_eq $'view-issue 1\nview-issue 4' "$(cat "$STUB_DIR/calls.log")" "no ready or overlap reads under CI pressure"
state "-" "1"
TALOS_RESOURCE_SLOTS='{"ci":0}' walk 4 -
assert_eq 'action=wait reason=cap hint=resource:ci' "$OUT" "a deferred sole developer is not an empty queue"
TALOS_RESOURCE_SLOTS='{"ci":0}' walk 4 - --issue 1
assert_eq 'action=wait reason=cap hint=resource:ci' "$OUT" "a pin cannot override missing developer capacity"

finish
