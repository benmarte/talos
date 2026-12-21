#!/usr/bin/env bash
# test-run-wait-retry-quota.sh -- `talos.sh run --wait-retry` waits out a
# provider-quota limit instead of ending the run (#1681). AC ids are the spec's.
# The fixture is talos-run-sections.sh's part 0, `next` answered by a wrapper
# $GS/talos.sh (as in tests/test-run-wait-retry-driver-waits.sh); the agent stub
# ends the stage on the quota line pipeline-agent.sh prints (#1207).
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_wrapQ1681kTz7Nd'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    echo next >> "$d/journal"
    n="$(grep -c '^next$' "$d/journal")"
    line="$(sed -n "${n}p" "$d/next.seq")"
    printf '%s\n' "${line:-action=wait reason=none}"
    exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_wrapQ1681kTz7Nd

VAL='action=dispatch stage=validator issue=9'
PROV="$SANDBOX/.talos/providers.json"
fx() {  # $@ = the next answers
  reset_stubs; LEASE_RESET; rm -rf "${SANDBOX:?}/.talos/providers.json"
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "pr": {"draft": false}, "roles": {"validator": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
  printf '%s\n' "$@" > "$STUB_DIR/next.seq"
  printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
}
# The first validator call ends on the quota line (rc 75, as pipeline-agent.sh);
# the second sees the journal as it was when it started, then succeeds.
quota_first() {
  printf '%s\n' 'printf "%s\n" "pipeline-agent: provider-quota-exhausted retry_after_s=2" > "$d/agerr"; printf 75 > "$d/agrc"' > "$STUB_DIR/hook.validator.1"
  printf '%s\n' 'cp "$d/journal" "$d/journal.at2"; rm -f "$d/agerr" "$d/agrc"' > "$STUB_DIR/hook.validator.2"
}
agents() { journal | grep -c '^agent validator$'; }
run() { TALOS_RETRY_SLEEP_SCALE=0 rn --issue 9 --max-iterations 1 "$@"; }

# AC1/AC3 a dispatch that hits the limit: the run sleeps and dispatches again.
fx "$VAL" "$VAL" "$VAL"; quota_first; run --wait-retry
assert_contains "$(cat "$ERR")" "wait-retry sleep=2 reason=provider-quota" "AC1 the quota wait is slept on, not ended"
assert_eq "2" "$(agents)" "AC1 the same stage is dispatched again after the wait"
assert_not_contains "$OUT" "reason=provider-quota" "AC1 the retried wait prints no stop line"
assert_eq "0" "$RC" "AC1 the run exits 0"
assert_file_exists "$STUB_DIR/journal.at2" "AC3 the second dispatch ran"
assert_not_contains "$(cat "$STUB_DIR/journal.at2" 2>/dev/null)" "record-attempt" "AC3 the pass that hit the limit records no attempt"
assert_not_contains "$(cat "$STUB_DIR/bodies" 2>/dev/null)" "talos:attempt" "AC3 no talos:attempt marker is posted for it"

# AC1 a developer fix round that hits the limit is kept: the gate has unblocked
# the PR, so the next pass dispatches the developer again, not a review stage.
REV='action=dispatch stage=reviewer pr=12 issue=9'
fx "$REV" "$REV" "stop reason=end-of-script"
cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "qa": true, "docs": true, "reviewer": true, "security": false}, "pr": {"draft": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
draft_collect reviewer
printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
printf 'CHANGES: 1 findings\n1. scripts/x.sh:12 asserts nothing (the-fix-round-1681)\n' > "$STUB_DIR/message.reviewer.1"
cp "$STUB_DIR/message.reviewer.1" "$STUB_DIR/message.reviewer.2"
printf '%s\n' 'printf "%s\n" "pipeline-agent: provider-quota-exhausted retry_after_s=2" > "$d/agerr"; printf 75 > "$d/agrc"' > "$STUB_DIR/hook.developer.1"
printf '%s\n' 'rm -f "$d/agerr" "$d/agrc"; cp "$d/agent.stdin" "$d/developer.prompt"' > "$STUB_DIR/hook.developer.2"
printf 'pushed\n' > "$STUB_DIR/message.developer"
git -C "$SANDBOX" symbolic-ref -q --short HEAD > "$STUB_DIR/pr-head-ref.12"
cat > "$GS/pipeline-worktree.sh" <<'TALOS_wtstubQ1681xRm4Lp'
#!/usr/bin/env bash
[ "$1" = pr-worktree ] && printf '%s\n' "${SANDBOX:?}"
[ "$1" != handoff ] || exit 1
exit 0
TALOS_wtstubQ1681xRm4Lp
export SANDBOX
run --wait-retry
assert_eq "agent reviewer agent developer agent developer" "$(journal | grep '^agent ' | tr '\n' ' ' | sed 's/ $//')" "AC1 a fix round that hit the limit dispatches the developer again, no review stage" "$(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "the-fix-round-1681" "AC1 the second developer round carries the findings"

# AC2 a providers.json mark that is down at run start: sleep on it, then dispatch.
fx "$VAL" "$VAL"
mkdir -p "$SANDBOX/.talos"
python3 -I -c 'import datetime, json, sys
u = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=6)
json.dump({"claude": {"reason": "provider-quota", "down_until": u.strftime("%Y-%m-%dT%H:%M:%SZ")}}, open(sys.argv[1], "w"))' "$PROV"
TALOS_RETRY_SLEEP_SCALE=0.2 rn --issue 9 --max-iterations 1 --wait-retry
assert_contains "$(cat "$ERR")" "reason=provider-quota" "AC2 the mark is slept on"
assert_eq "1" "$(agents)" "AC2 the stage is dispatched once the mark has passed"
assert_not_contains "$OUT" "reason=provider-quota" "AC2 the run does not end on the mark"

# AC4 without --wait-retry the run ends on the wait, exit 0, as before.
fx "$VAL" "$VAL"; quota_first; run
assert_contains "$OUT" "stop action=wait reason=provider-quota retry_after_s=2" "AC4 the run ends on the provider-quota wait"
assert_eq "0" "$RC" "AC4 the run exits 0"
assert_eq "1" "$(agents)" "AC4 no second dispatch"
finish
