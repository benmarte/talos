#!/usr/bin/env bash
# test-azure-write-fails-closed.sh -- an azure write whose body step fails (the
# _md_to_html converter or the python3 JSON writer) never reaches `az` (#1623).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs
unset PIPELINE_RUN_ID XDG_RUNTIME_DIR  # close-issue reads the board; no run cache

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}
EOF

# SHIM_FAIL=convert fails only the _md_to_html script, SHIM_FAIL=writer only the
# request-body JSON writer (keeping its temp path); the rest is the real python3.
export REAL_PY="$(command -v python3)" SHIM_TMP="$SANDBOX/shim.tmp"
mkdir -p "$SANDBOX/shim"
cat > "$SANDBOX/shim/python3" <<'EOF'
#!/bin/bash
if [ "${1:-}" = "-I" ] && [ "${2:-}" = "-" ]; then
  script="$(cat)"
  case "$SHIM_FAIL:$script" in convert:*"def boxes("*) exit 1 ;; esac
  shift 2; exec "$REAL_PY" -I -c "$script" "$@"
fi
case "$SHIM_FAIL:${3:-}" in writer:*'"w").write(json.dumps('*) printf '%s' "$4" > "$SHIM_TMP"; exit 1 ;; esac
exec "$REAL_PY" "$@"
EOF
chmod +x "$SANDBOX/shim/python3"

run() {  # $1=convert|writer, then the verb and its args; sets rc, err, log
  : > "$GH_LOG"; rm -f "$SHIM_TMP"
  err="$(SHIM_FAIL="$1" PATH="$SANDBOX/shim:$PATH" bash "$VCS" "${@:2}" 2>&1 >/dev/null)"; rc=$?
  log="$(cat "$GH_LOG")"
}
tmp_state() {  # the writer's temp file: removed | left | never-written
  [ -s "$SHIM_TMP" ] || { echo never-written; return; }
  if [ -e "$(cat "$SHIM_TMP")" ]; then echo left; else echo removed; fi
}

run convert comment-issue 5 "**hello**"
assert_eq 1 "$rc" "AC1 comment-issue exits non-zero when the conversion fails"
assert_contains "$err" "could not convert" "AC1 the failed conversion is reported"
assert_not_contains "$log" "[rest]" "AC1 no work-item comment is posted"

run convert close-issue 5 "**hello**"
assert_eq 1 "$rc" "AC1 close-issue exits non-zero when the conversion fails"
assert_not_contains "$log" "[work-item] [update]" "AC1 close-issue leaves the work item open"

run writer comment-issue 5 "**hello**"
assert_eq 1 "$rc" "AC2 comment-issue exits non-zero when the JSON writer fails"
assert_contains "$err" "could not build" "AC2 the failed writer is reported"
assert_not_contains "$log" "[rest]" "AC2 no work-item comment is posted"
assert_eq removed "$(tmp_state)" "AC2 the temp file is removed"

run writer close-issue 5 "**hello**"
assert_not_contains "$log" "[work-item] [update]" "AC2 close-issue leaves the work item open"

# #1629: close-issue stops at its first failed write. The tags give a later tag
# patch something to strip.
export STUB_AZURE_WORKITEM_TAGS="bug; pipeline:qa"

STUB_AZURE_WI_POST_FAIL=1 run none close-issue 5 "merged"
assert_eq 1 "$rc" "AC2 close-issue exits non-zero when the comment POST is refused"
assert_not_contains "$log" "[work-item] [update]" "AC2 a refused comment leaves the work item open"

cp talos.pipeline.json talos.pipeline.json.bak
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme"}}}
EOF
run none close-issue 5 "merged"
assert_eq 1 "$rc" "AC3 close-issue exits non-zero with no project configured"
assert_not_contains "$log" "[work-item] [update]" "AC3 no project leaves the work item open"
mv talos.pipeline.json.bak talos.pipeline.json

STUB_AZURE_WI_UPDATE_FAIL=1 run none close-issue 5 "merged"
assert_eq 1 "$rc" "AC4 close-issue exits non-zero when the state update fails"
assert_not_contains "$log" "System.Tags" "AC4 a failed state update neither reads nor patches the tags"

run none close-issue 5 "merged"
assert_eq 0 "$rc" "AC5 close-issue exits 0 when both writes succeed"
assert_contains "$log" "[work-item] [update] [--id] [5] [--state] [Done]" "AC5 the work item moves to the done state"
assert_contains "$(printf '%s\n' "$log" | grep '^AZ BODY:')" '"value": "bug"' "AC5 the pipeline:* tags are stripped"

# #1633: a failed tag strip or tag read is a failed close, and a label edit never
# patches from a tag set it could not read.
STUB_AZURE_WI_PATCH_FAIL=1 run none close-issue 5 "merged"
assert_eq 1 "$rc" "AC3 close-issue exits non-zero when the tag strip fails"
assert_contains "$err" "pipeline-vcs: close-issue:" "AC3 the failed strip is reported"
STUB_AZURE_TAGS_READ_FAIL=1 run none close-issue 5 "merged"
assert_eq 1 "$rc" "AC3 close-issue exits non-zero when the tag read fails"
assert_contains "$err" "pipeline-vcs: close-issue:" "AC3 the failed read is reported"
assert_contains "$log" "[work-item] [update]" "AC3 the read fails after the State update"
STUB_AZURE_TAGS_READ_FAIL=1 run none label-issue 5 --remove pipeline:qa
assert_eq 1 "$rc" "AC4 label-issue exits non-zero when the current-tag read fails"
assert_not_contains "$log" "[patch]" "AC4 no json-patch drops the other tags"
unset STUB_AZURE_WORKITEM_TAGS

# Agile/CMMI: with board.azure_states.done unset the state is the team board's.
STUB_AZURE_PROJECT='{"defaultTeam": {"id": "t1"}}' \
STUB_AZURE_BACKLOGS='{"value": [{"name": "Backlog items", "type": "requirement"}]}' \
STUB_AZURE_BOARD_COLUMNS='{"value": [{"name": "Done", "stateMappings": {"Product Backlog Item": "Closed"}}]}' \
  run none close-issue 5 "merged"
assert_contains "$log" "[--state] [Closed]" "close-issue takes the done state from the team board's Done column"
printf '# a heading\n' > body.md
run convert create-issue "A title" body.md
assert_eq 1 "$rc" "AC3 create-issue exits non-zero when the conversion fails"
assert_contains "$err" "could not convert" "AC3 the failed conversion is reported"
assert_not_contains "$log" "[work-item] [create]" "AC3 no work item is created"

run writer comment-pr 7 "a comment"
assert_eq 1 "$rc" "AC4 comment-pr exits non-zero when the JSON writer fails"
assert_contains "$err" "could not build" "AC4 the failed writer is reported"
assert_not_contains "$log" "[post]" "AC4 no thread is posted"
assert_eq removed "$(tmp_state)" "AC4 the temp file is removed"

run writer label-pr 7 --add pipeline:review
assert_eq 1 "$rc" "AC5 label-pr exits non-zero when the JSON writer fails"
assert_contains "$err" "label-pr add 'pipeline:review' failed on PR #7" "AC5 the label is reported as failed"
assert_not_contains "$log" "[post]" "AC5 no label is posted"

run writer approve-pr 7 "looks good"
assert_eq 0 "$rc" "AC6 approve-pr still exits 0: the vote and the label are the gate"
assert_contains "$err" "approval comment was not posted" "AC6 the missing comment is reported"
assert_not_contains "$log" "[post]" "AC6 no thread is posted"

finish
