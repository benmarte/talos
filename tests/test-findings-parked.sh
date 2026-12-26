#!/usr/bin/env bash
# test-findings-parked.sh -- findings issues an earlier version filed stay parked
# behind issues.findings_label (default talos:findings): `next` never routes an
# issue carrying it, "" opts out, and bootstrap-labels makes it.
# Stubs only: no GitHub read, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0 TMPDIR="$SANDBOX/tmp"
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
mkdir -p "$GS" "$STUB_DIR" "$TMPDIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
# One stub for every provider script: collect, view-issue and budget answer from
# $STUB_DIR; the rest succeed silently.
cat > "$SANDBOX/stub.sh" <<'TALOS_stubFp8wQz3Kx1Lm'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "$(basename "$0")" in
  pipeline-status-file.sh) cat "$d/collect.json"; exit 0 ;;
  pipeline-budget.sh) exit 0 ;;
  pipeline-vcs.sh) ;;
  *) [ "${3:-}" = "-" ] && cat > /dev/null; exit 0 ;;
esac
case "$1" in
  current-user) echo owner1 ;;
  list-issues) echo '[]' ;;
  view-issue) cat "$d/view.json" ;;
esac
exit 0
TALOS_stubFp8wQz3Kx1Lm
for s in vcs notify hooks status events status-file budget; do cp "$SANDBOX/stub.sh" "$GS/pipeline-$s.sh"; done

# reset [<issues object>]: a fresh stub state and config.
reset() {
  local empty='{}' # bash 3.2 keeps the backslash in "${1:-{\}}"
  rm -rf "${STUB_DIR:?}"/*; rm -f "$SANDBOX/.git/talos-lease.ledger"
  printf '{"vcs": {"provider": "github"}, "comments": {"enabled": false}, "issues": %s, "roles": {"validator": true}}' \
    "${1:-$empty}" > "$PIPELINE_CONFIG"
}
# route <labels,>: the queue pick, `next`, with one queued issue #7 carrying
# those labels (skip labels hold the ready queue; `next --issue <N>` names one).
route() {
  rm -f "$SANDBOX/.git/talos-lease.ledger"
  printf '{"prs": [], "pr_total": 0, "ignored": 0, "blocked": [], "queued": [7], "held": [], "owners": [], "capped": []}' > "$STUB_DIR/collect.json"
  python3 -I -c 'import json, sys; print(json.dumps({"number": 7, "title": "t", "body": "", "labels": [{"name": x} for x in sys.argv[1].split(",")]}))' \
    "$1" > "$STUB_DIR/view.json"
  bash "$GS/talos.sh" next 2> /dev/null
}

reset
assert_eq "action=wait reason=none" "$(route pipeline:ready,talos:findings)" "AC2 a ready issue carrying talos:findings is not routed"
assert_eq "action=dispatch stage=validator issue=7" "$(route pipeline:ready)" "AC2 the same issue without talos:findings is routed"

reset '{"findings_label": ""}'
assert_eq "action=dispatch stage=validator issue=7" "$(route pipeline:ready,talos:findings)" "AC4 opt-out: a ready issue routes as today"

: > "$GH_LOG"
bash "$GS/bootstrap-labels.sh" acme/widget > /dev/null
assert_contains "$(cat "$GH_LOG")" "label create talos:findings" "AC5 bootstrap-labels creates talos:findings"
assert_contains "$(cat "$GH_LOG")" "label create pipeline:ready" "AC5 alongside the pipeline labels"

finish
