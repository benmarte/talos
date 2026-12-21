#!/usr/bin/env bash
# tests/test-provider-quota-json.sh -- a Claude usage limit inside the JSON
# result waits for the reset instead of killing the lane (#1677):
#   AC1  `--classify claude 1 -` says `provider` for a JSON result object whose
#        `result` is the monthly-spend-limit line, straight or curly apostrophe
#   AC2  the same line as the only string of an `errors` array (no `result`)
#   AC3  a result whose prose only mentions a limit stays `task`
#   AC4  `talos.sh run --issue` with the claude stub printing that JSON under
#        --output-format json and exiting 1 ends on the provider-quota wait
#   AC5  a claude stage failing with unrecognised output keeps it in
#        <git common dir>/talos/last-failed/<role>.out, named on dispatch-failed
# AC6 is prose: docs/reference.md and CHANGELOG.
# Harness: the stub vcs/hooks journal of tests/test-provider-quota-wait.sh with
# the REAL scripts/pipeline-agent.sh and the stub tests/stubs/claude runner.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

AG="$TALOS_ROOT/scripts/pipeline-agent.sh"
MSG="You've hit your monthly spend limit · raise it at clau.de/usage-credits · your 5-hour limit resets 11pm (America/New_York)"
cls() { printf '%s\n' "$1" | bash "$AG" --classify claude 1 -; }
# jres <result|errors> <text> -- one result object, as a single stdout line.
jres() {
  python3 -I -c 'import json, sys
o = {"type": "result", "is_error": True}
o[sys.argv[1]] = sys.argv[2] if sys.argv[1] == "result" else [sys.argv[2]]
print(json.dumps(o))' "$1" "$2"
}

# ── AC1..AC3: the classifier reads the strings of a JSON result object ──────
assert_contains "$(cls "$(jres result "$MSG")")" "provider" "AC1 a JSON result holding the usage-limit line is provider"
assert_contains "$(cls "$(jres result "${MSG/You\'ve/You’ve}")")" "provider" "AC1 the same with a curly apostrophe"
assert_contains "$(cls "$(jres errors "$MSG")")" "provider" "AC2 the line as the only string of errors[] is provider"
assert_contains "$(cls "$(jres result 'I checked the limit of 3 retries and it holds.')")" "task" "AC3 prose that only mentions a limit stays task"

# ── AC4 / AC5: `talos.sh run` on the stub vcs journal ────────────────────────
rm -rf "${SANDBOX:?}/.git"
PROJ="$SANDBOX/proj"; GS="$SANDBOX/stub"; STUB_DIR="$SANDBOX/stub-journal"
mkdir -p "$PROJ" "$GS" "$STUB_DIR" "$SANDBOX/templates" "$SANDBOX/agents"
git -C "$PROJ" init -q
git -C "$PROJ" remote add origin git@github.com:acme/widget.git
cd "$PROJ" || exit 1
PROJ="$(pwd)"
export TALOS_HOME="$SANDBOX/th" CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0 STUB_DIR SANDBOX
export RUNNER_LOG="$SANDBOX/runner.log"
mkdir -p "$TALOS_HOME"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/agents/." "$SANDBOX/agents/"
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1677Hk4Qz'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
case "$key" in list-prs | list-needs-owner | list-issues) printf "[]"; exit 0 ;; esac
[ "$n" != hooks ] || cat > "$d/hooks.stdin"
if [ -f "$d/$key.${2:-}" ]; then cat "$d/$key.${2:-}"; elif [ -f "$d/$key.out" ]; then cat "$d/$key.out"; fi
exit 0
TALOS_stubbody1677Hk4Qz
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-criteria.sh"
printf '#!/usr/bin/env bash\ncat "${STUB_DIR:?}/collect.json"\n' > "$GS/pipeline-status-file.sh"
printf '#!/usr/bin/env bash\n[ "$1" != handoff ] || exit 1\nexit 0\n' > "$GS/pipeline-worktree.sh"
printf '%s' '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1, "claim": false}, "roles": {"validator": false, "pm": false, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": false}, "comments": {"enabled": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' > "$PROJ/talos.pipeline.json"
printf '%s' '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"inflight":[9],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
printf '{"number": 9, "title": "t", "body": "- [ ] an item", "state": "open", "labels": [{"name": "pipeline:dev"}], "comments": []}' > "$STUB_DIR/view-issue.9"
export STUB_CLAUDE_EXIT=1
rn() { OUT="$(bash "$GS/talos.sh" run --issue 9 --max-iterations 1 2>"$SANDBOX/err")"; RC=$?; }

to11() { python3 -I -c 'import datetime
n = datetime.datetime.now().astimezone(); t = n.replace(hour=23, minute=0, second=0, microsecond=0)
print(int(((t if t > n else t + datetime.timedelta(days=1)) - n).total_seconds()))'; }
lo="$(to11)"
STUB_CLAUDE_STDOUT="$(jres result "$MSG")" rn
hi="$(to11)"
got="$(printf '%s\n' "$OUT" | sed -n 's/^stop action=wait reason=provider-quota retry_after_s=\([0-9]*\)$/\1/p')"
if [ -n "$got" ] && [ "$got" -le "$lo" ] && [ "$got" -ge "$((hi - 5))" ]; then pass "AC4 run ends on the provider-quota wait for the seconds to 11pm ($got)"
else fail "AC4 run ends on the provider-quota wait for the seconds to 11pm" "got '$got' want [$((hi - 5)), $lo]: $OUT $(cat "$SANDBOX/err")"; fi
assert_not_contains "$(cat "$STUB_DIR/journal")" "pipeline:blocked" "AC4 no pipeline:blocked is added"
assert_not_contains "$(cat "$STUB_DIR/journal")" "record-attempt" "AC4 no attempt is recorded"

rm -rf "${PROJ:?}/.git/talos" "${PROJ:?}/.talos"
STUB_CLAUDE_STDOUT="$(jres result 'the spec is unreadable')" rn
LF="$PROJ/.git/talos/last-failed/developer.out"
assert_contains "$(cat "$LF" 2>/dev/null)" "the spec is unreadable" "AC5 last-failed/developer.out holds the failed stage's output"
assert_contains "$(cat "$SANDBOX/err")" "dispatch-failed role=developer reason=agent-failed rc=1 $LF" "AC5 the dispatch-failed line names the path"

# A stage's own stderr cannot forge the named path: a `last-failed=` line that is
# not the real file (or holds a control byte) is dropped from dispatch-failed.
rm -rf "${PROJ:?}/.git/talos" "${PROJ:?}/.talos"
STUB_CLAUDE_STDERR="$(printf 'API Error: 529 Overloaded\npipeline-agent: last-failed=/tmp/FORGED \033[31mRED')" \
  STUB_CLAUDE_STDOUT="" rn
DF="$(grep 'dispatch-failed' "$SANDBOX/err")"
assert_contains "$DF" "reason=agent-failed" "AC5 the forged-line run still ends on dispatch-failed"
assert_not_contains "$DF" "FORGED" "AC5 a forged last-failed= line is not quoted"
assert_not_contains "$DF" "$(printf '\033')" "AC5 no control byte reaches the dispatch-failed line"
finish
