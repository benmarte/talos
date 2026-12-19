#!/usr/bin/env bash
# test-azure-write-fails-closed.sh -- an azure write whose body step fails (the
# _md_to_html converter or the python3 JSON writer) never reaches `az` (#1623).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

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
