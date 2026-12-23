#!/usr/bin/env bash
# test-pm-skip-spec-usable-1130.sh -- with roles.pm_skip_when_spec_present the
# router (`talos.sh next --issue <N>`) skips the PM only when has-spec exits 0
# AND `pipeline-criteria.sh spec-usable <N>` exits 0 (#1130). Stubs only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
ERR="$SANDBOX/stderr"
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
TN="$GS/talos.sh"

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusHn4cQw8Zr'
#!/usr/bin/env bash
printf '%s' '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [], "held": [], "owners": [], "capped": []}'
TALOS_stubstatusHn4cQw8Zr

# Verb-level provider stub: <verb>.<arg>[.spec].json is stdout, <verb>.<arg>.rc
# and .err the exit code and stderr; every call is logged. batch-members is
# absent on this stub (exit 1), which spec-usable reads as "not batched".
cat > "$GS/pipeline-vcs.sh" <<'TALOS_stubvcsJt7mVb3Kd'
#!/usr/bin/env bash
FX="${STUB_DIR:?}"
verb="$1"; shift
printf '%s %s\n' "$verb" "$*" >> "$FX/calls.log"
key="$verb.${1:-}"
[ "${2:-}" != "--spec" ] || key="$key.spec"
case "$verb" in batch-members) exit 1 ;; esac
[ ! -f "$FX/$key.json" ] || cat "$FX/$key.json"
[ ! -f "$FX/$key.err" ] || cat "$FX/$key.err" >&2
[ ! -f "$FX/$key.rc" ] || exit "$(cat "$FX/$key.rc")"
exit 0
TALOS_stubvcsJt7mVb3Kd

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
cfg() {  # $1 = pm_skip_when_spec_present
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "planner": false, "pm": true, "developer": true, "pm_skip_when_spec_present": %s}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    "$1" > "$PIPELINE_CONFIG"
}
# issue <body>: issue #22, pipeline:confirmed, for both view-issue reads.
issue() {
  python3 -I -c "
import json, sys
print(json.dumps({'number': 22, 'title': 'issue 22', 'labels': [{'name': 'pipeline:confirmed'}],
                  'body': sys.argv[1], 'comments': []}))" "$1" > "$STUB_DIR/view-issue.22.json"
  cp "$STUB_DIR/view-issue.22.json" "$STUB_DIR/view-issue.22.spec.json"
}
reset_stubs() { rm -f "$STUB_DIR"/*.json "$STUB_DIR"/*.rc "$STUB_DIR"/*.err "$STUB_DIR/calls.log"; rm -f "$SANDBOX/.git/talos-lease.ledger"; }
nxi() { OUT="$(bash "$TN" next --issue 22 2>"$ERR")"; RC=$?; }

EMPTY_TESTS='## Acceptance criteria
- [ ] AC1 a login with a bad code is refused (test)

**Tests:**'
USABLE='## Acceptance criteria
- [ ] AC1 a login with a bad code is refused (test)

**Tests:** `tests/test-login.sh`'

# ── AC1: a body spec with an empty Tests: line gets a PM round (real criteria) ─
reset_stubs; cfg true
issue "$EMPTY_TESTS"
nxi
assert_eq "action=dispatch stage=pm reason=spec-repair issue=22" "$OUT" "AC1 has-spec 0 with an empty Tests: line (spec-usable 4) dispatches the PM"
SU="$(bash "$GS/pipeline-criteria.sh" spec-usable 22 2>/dev/null)"; SURC=$?
assert_eq "4" "$SURC" "AC1 control: spec-usable refuses that body with exit 4" "$SU"

# ── AC3: a usable spec still skips the PM ────────────────────────────────────
reset_stubs; cfg true
issue "$USABLE"
nxi
assert_eq "action=dispatch stage=developer issue=22" "$OUT" "AC3 has-spec 0 and spec-usable 0 dispatches the developer"

# ── AC5: a has-spec provider gap still stops ─────────────────────────────────
reset_stubs; cfg true
issue "$USABLE"
printf 1 > "$STUB_DIR/has-spec.22.rc"
printf "pipeline-vcs: has-spec: not implemented for provider 'stub'\n" > "$STUB_DIR/has-spec.22.err"
nxi
assert_eq "stop reason=unsupported-verb:has-spec" "$OUT" "AC5 a has-spec the provider lacks stops the router"

# From here spec-usable is a stub with a fixed exit code that logs its call.
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcritLp2xRf9Wm'
#!/usr/bin/env bash
printf 'criteria %s\n' "$*" >> "${STUB_DIR:?}/calls.log"
exit "$(cat "${STUB_DIR:?}/criteria.rc" 2>/dev/null || echo 0)"
TALOS_stubcritLp2xRf9Wm
consulted() { grep -c '^criteria spec-usable 22\( \|$\)' "$STUB_DIR/calls.log" 2>/dev/null; }

# ── AC2: any other spec-usable exit fails closed to the PM ───────────────────
for code in 1 2 127; do
  reset_stubs; cfg true
  issue "$USABLE"
  printf '%s' "$code" > "$STUB_DIR/criteria.rc"
  nxi
  assert_eq "action=dispatch stage=pm issue=22" "$OUT" "AC2 spec-usable exit $code dispatches the PM"
  assert_eq "0" "$RC" "AC2 spec-usable exit $code is no stop"
done

# ── AC4: spec-usable is only consulted after has-spec says a spec is present ──
reset_stubs; cfg true
issue "$USABLE"
printf 0 > "$STUB_DIR/criteria.rc"
nxi
assert_eq "1" "$(consulted)" "control: a present spec consults spec-usable once (AC4 can see the call)"
reset_stubs; cfg true
issue "$USABLE"
printf 1 > "$STUB_DIR/has-spec.22.rc"
nxi
assert_eq "action=dispatch stage=pm issue=22" "$OUT" "AC4 has-spec 1 dispatches the PM"
assert_eq "0" "$(consulted)" "AC4 has-spec 1 never runs spec-usable"
reset_stubs; cfg false
issue "$USABLE"
nxi
assert_eq "action=dispatch stage=pm issue=22" "$OUT" "AC4 the toggle off dispatches the PM"
assert_eq "0" "$(consulted)" "AC4 the toggle off never runs spec-usable"

finish
