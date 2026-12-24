# design-owner.sh -- shared setup of the owner-approval suites (test-design-*.sh).
# Source it after helpers.sh, make_sandbox and use_stubs. It copies the install,
# stubs only the scripts that need no provider, and drives the real talos.sh and
# pipeline-vcs.sh against the gh, curl, glab and az stubs. The labels keep their
# history in design_state.py, as each provider reports it.

export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0
export STUB_ISSUE_TITLE='Login' STUB_ISSUE_BODY='Login flow.' STUB_ISSUE_AUTHOR=reporter
export STUB_DESIGN_STATE="$SANDBOX/labels.json" PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
ERR="$SANDBOX/stderr"
STATE_PY="$TALOS_ROOT/tests/fixtures/design_state.py"
GS="$SANDBOX/scripts"
mkdir -p "$GS" "$SANDBOX/templates" "$SANDBOX/agents" "$SANDBOX/shim"
cp "$TALOS_ROOT"/scripts/* "$GS/" 2>/dev/null
cp -R "$TALOS_ROOT"/templates/. "$SANDBOX/templates/"
cp "$TALOS_ROOT"/agents/*.md "$SANDBOX/agents/"
export STUB_COLLECT="$SANDBOX/collect.json"
printf '#!/usr/bin/env bash\ncat "$STUB_COLLECT"\n' > "$GS/pipeline-status-file.sh"
for _s in pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$_s"
done
TN="$GS/talos.sh"
VCS="$GS/pipeline-vcs.sh"
DESIGNER='action=dispatch stage=designer issue=22'
DEVELOPER='action=dispatch stage=developer issue=22'
THREAT='action=dispatch stage=threat issue=22'

# The HTML converter of a work item is the built-in one on every machine (no
# pandoc, no markdown module). STUB_CONVERT_FAIL=1 makes it fail.
printf '#!/bin/bash\nexit 127\n' > "$SANDBOX/shim/pandoc"
cat > "$SANDBOX/shim/python3" <<EOF
#!/bin/bash
if [ "\${1:-}" = "-I" ] && [ "\${2:-}" = "-" ]; then
  [ "\${STUB_CONVERT_FAIL:-}" != 1 ] || exit 1
  s="\$(cat)"; shift 2
  exec "$(command -v python3)" -I -c "import sys; sys.modules['markdown'] = None"\$'\n'"\$s" "\$@"
fi
exec "$(command -v python3)" "\$@"
EOF
chmod +x "$SANDBOX/shim/pandoc" "$SANDBOX/shim/python3"
_PLAIN_PATH="$PATH"

# collect [<prs JSON>] [<inflight JSON>]: what the state collect answers.
collect() {
  printf '{"prs":%s,"pr_total":0,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[],"inflight":%s}' \
    "${1:-[]}" "${2:-[]}" > "$STUB_COLLECT"
}

# use_provider <github|github-api|gitlab|azure>: the stubs, the accounts and the log.
# CFG_* are the config members a test varies; write_cfg writes them.
use_provider() {
  PROVIDER="$1" AGENT=talos OWNER=owner STRANGER=stranger
  PATH="$_PLAIN_PATH"
  unset STUB_GH_FIXTURES STUB_GITLAB_STATE_DIR STUB_AZURE_STATE_DIR STUB_AZURE_POST_AUTHOR
  VCS_CFG="{\"provider\":\"$1\",\"repo\":\"acme/widget\"}"
  CALLS="$GH_LOG"
  case "$1" in
    github) export STUB_DESIGN_KIND=github; CALLS="$GH_LOG.rest" ;;
    github-api) export STUB_DESIGN_KIND=github STUB_GH_FIXTURES=1 GITHUB_TOKEN=stub-token; CALLS="$CURL_LOG" ;;
    gitlab) export STUB_DESIGN_KIND=gitlab STUB_GITLAB_STATE_DIR="$SANDBOX/gl" ;;
    azure)
      AGENT=talos@acme.test OWNER=owner@acme.test STRANGER=stranger@acme.test
      VCS_CFG='{"provider":"azure","repo":"widget","azure":{"org_url":"https://dev.azure.com/acme","project":"proj"}}'
      export STUB_DESIGN_KIND=azure STUB_AZURE_STATE_DIR="$SANDBOX/az" STUB_AZURE_POST_AUTHOR="$AGENT"
      export STUB_AZURE_WI_COMMENTS='{"comments":[]}'
      PATH="$SANDBOX/shim:$PATH" ;;
  esac
  export PATH STUB_CURRENT_USER="$AGENT" STUB_COMMENT_STORE="$SANDBOX/comments.json"
  CFG_APPROVAL=owner CFG_APPROVERS="[\"$OWNER\"]" CFG_DESIGNER=true CFG_PIPELINE='{}' CFG_MORE=''
  write_cfg
}
write_cfg() {
  printf '{"vcs":%s,"comments":{"enabled":false},"issues":{"max_parallel":4,"assignee":"%s"},"roles":{"validator":true,"planner":false,"pm":true,"pm_skip_when_spec_present":false,"designer":%s},"design":{"approval":"%s","approvers":%s},"pipeline":%s%s}' \
    "$VCS_CFG" "${CFG_ASSIGNEE:-self}" "$CFG_DESIGNER" "$CFG_APPROVAL" "$CFG_APPROVERS" "$CFG_PIPELINE" "$CFG_MORE" > "$PIPELINE_CONFIG"
}

state() { python3 -I "$STATE_PY" "$@"; }
# fresh [<label>...]: issue 22 without comments, history or leases.
fresh() {
  printf '[]' > "$STUB_COMMENT_STORE"
  rm -rf "$SANDBOX/gl" "$SANDBOX/az"
  mkdir -p "$SANDBOX/gl" "$SANDBOX/az"
  : > "$SANDBOX/az/wi_posts"
  rm -f "$STUB_DESIGN_STATE"
  state seed 22 "${@:-pipeline:dev}"
  collect
  reset_log
}
reset_log() { : > "$GH_LOG"; : > "$GH_LOG.rest"; : > "$CURL_LOG"; }
labels() { state labels 22; }
gate_labels() { labels | tr ',' '\n' | grep '^design:' | paste -sd, -; }
bodies() { state bodies "${1:-22}"; }
requests() { bodies | grep -c 'talos:owner-design request=' || true; }
history_reads() { grep -cE 'issues/22/events|resource_label_events|workItems/22/updates' "$CALLS" || true; }
writes() {
  case "$PROVIDER" in
    github*) awk -F'\t' '$4 ~ /^(POST|DELETE|PATCH|PUT)$/' "$CALLS" | grep -c . ;;
    gitlab) grep -cE '^GLAB (issue (note|update)|api --method (POST|PUT|DELETE))' "$CALLS" ;;
    azure) grep -cE '\[rest\] \[--method\] \[(post|patch|delete)\]' "$CALLS" ;;
  esac || true
}

nx() { reset_leases; OUT="$(bash "$TN" next --issue 22 2>"$ERR")"; RC=$?; }
# expect <answer> <label>: what `next --issue 22` prints, and nothing else.
expect() { nx; assert_eq_ctx "$1" "$OUT" "$2" "$(tail -n 5 "$ERR")"; }
# waits <hint> <label>: the gate's wait, for a person or one that clears by itself.
waits() {
  case "$1" in
    design-sync | design-events-unread | design-identity | design-changed) expect "action=wait reason=owner issue=22 hint=$1" "$2" ;;
    *) expect "action=wait reason=owner issue=22 on=issue hint=$1" "$2" ;;
  esac
}
prompt() {
  local out file
  out="$(bash "$TN" prompt "$@" --issue 22 2>"$ERR")" || { echo "$out"; return 1; }
  file="$(sed -n 's/^prompt_file=//p' <<<"$out")"
  [ -f "$file" ] || { echo "$out"; return 1; }
  cat "$file"
  rm -f "${file:?}"
}

SPEC='**PM spec:** login

**Acceptance criteria:**

- [ ] AC1 a valid login starts a session (test)

**Tests:** `tests/test-login.sh`'
# design <the step in the middle>: a flow that reads back unchanged everywhere.
design() { printf '## Design\nkind: flow\n```mermaid\nflowchart TD\n    login --> %s\n```\nThe login ends in %s.\n' "$1" "$1"; }
say_spec() { bash "$VCS" comment-issue 22 "${1:-$SPEC}" >/dev/null 2>"$ERR" || fail 'the spec could not be posted' "$(cat "$ERR")"; }
propose() { design "$1" | bash "$VCS" post-design 22 --body-file - >/dev/null 2>"$ERR" || fail "post-design $1" "$(cat "$ERR")"; }
finish_designer() { OUT="$(bash "$TN" done designer --issue 22 --summary-file - <<<'Design attached.' 2>"$ERR")"; RC=$?; }
# says <account> <text>; label <account> <add|remove> <label>: other people's acts.
says() { state comment 22 "$1" <<<"$2"; }
label() { state act 22 "$@"; }
# asked [<step>]: a spec with a design whose review was requested.
asked() { say_spec; propose "${1:-session}"; nx; }
