#!/usr/bin/env bash
# test-design-providers-api.sh -- design.approval: owner (#1660) on github-api:
# the read (`design-state`) and the write step (`design-sync`) against its stub.
#   AC74 the flow   AC76 who may approve
# The cases common to all providers are tests/design-provider-lib.sh; the whole
# label flow on GitHub is tests/test-design-label.sh.
set -u
. "$(dirname "$0")/helpers.sh"
. "$(dirname "$0")/design-gate-lib.sh"
. "$TALOS_ROOT/tests/design-provider-lib.sh"

# ── AC74: github-api ─────────────────────────────────────────────────────────
p_cfg() { PROVIDER_UNDER_TEST=github-api cfg; }
p_cfg
P_BODY="Plain body."
: > "$HISTORY"; P_ON=""
export STUB_LAST_EDITED=null
export GITHUB_TOKEN=stub-token STUB_COMMENT_STORE="$SANDBOX/api-comments.json"
printf '[]' > "$STUB_COMMENT_STORE"
LOG="$CURL_LOG"
API_ISSUE=""
# every call that pops the stub's queue gets the issue (the writes ignore it)
before() { : > "$CURL_LOG"; for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do printf '%s\n' "$API_ISSUE"; done > "$CURL_QUEUE"; }
p_show() {
  API_ISSUE="$(python3 -I -c 'import json, sys
print(json.dumps({"number": 22, "node_id": "I_22", "title": "Login hardening", "body": sys.argv[1], "state": "open", "user": {"login": "x"}, "labels": [{"name": l} for l in sys.argv[2:]]}))' "$P_BODY" "$@")"
  before
}
p_history() { p_event 'out = [{"id": i + 1, "event": "labeled" if on == "on" else "unlabeled", "created_at": at, "label": {"name": name, "color": "fff"},
        "actor": {"login": who, "type": "User"}, "performed_via_github_app": {"slug": "an-app"} if kind == "bot" else None} for i, (at, who, kind, on, name) in enumerate(rows)]
out[:0] = [{"id": 0, "event": "assigned", "created_at": "2026-01-01T00:00:00Z", "actor": None}]'; }
p_reset() { printf '[]' > "$STUB_COMMENT_STORE"; P_BODY="Plain body."; }
p_body() { P_BODY="$1"; }
p_text() { cat "$STUB_COMMENT_STORE"; }
p_edited() { export STUB_LAST_EDITED="${1:-null}"; }
P_BAD='[{"id": 1, "event": "labeled", "label": {"name": "design:approved"}, "actor": {"login": "owner", "type": "User"}, "performed_via_github_app": null}]'
state() { before; bash "$VCS" design-state "$1" 2>>"$ERR"; }
p_count() { python3 -I -c 'import json, sys; print(sum(sys.argv[2] in c["body"] for c in json.load(open(sys.argv[1]))))' "$STUB_COMMENT_STORE" "$1"; }
p_writes() { awk -F'\t' '$4 != "GET" && $1 !~ /graphql$/' "$CURL_LOG" | grep -c . || true; }
p_break() {
  case "$1:$2" in
    read:on) export STUB_COMMENT_READ_FAIL=1 ;; read:off) unset STUB_COMMENT_READ_FAIL ;;
    login:on) export STUB_CURRENT_USER_STATUS=401 ;; login:off) unset STUB_CURRENT_USER_STATUS ;;
    write:on) export STUB_COMMENT_WRITE_FAIL=1 ;; write:off) unset STUB_COMMENT_WRITE_FAIL ;;
  esac
}
flow AC74 github-api 3
assert_eq "$A" "$(st hash)" "AC74 github-api: the hash is the SHA-256 of the section, as with the gh CLI"
who github-api "1:500 1:403 4:502"
export STUB_LABEL_EVENTS_FAIL=1 STUB_LABEL_EVENTS_STATUS=403 CURL_RATE_LIMIT_REMAINING=0
CURL_RATE_LIMIT_RESET="$(( $(date +%s) + 3600 ))"; export CURL_RATE_LIMIT_RESET
assert_eq "unreadable rate-limited" "$(st state why)" "AC76 github-api: a rate limit on the history is said to be one"
unset STUB_LABEL_EVENTS_FAIL STUB_LABEL_EVENTS_STATUS CURL_RATE_LIMIT_REMAINING CURL_RATE_LIMIT_RESET

finish
