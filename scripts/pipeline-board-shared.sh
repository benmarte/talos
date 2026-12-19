#!/usr/bin/env bash
# pipeline-board-shared.sh — GitHub Projects v2 helpers shared by
# pipeline-status.sh (sets an issue's Status column) and bootstrap-board.sh
# (provisions the Status field's options). Extracted (#266) so the two
# scripts share one implementation of "resolve the board owner" and
# "resolve a project's GraphQL node id" instead of each carrying its own
# copy of the same lookup logic.
#
# Source this file (after SCRIPT_DIR is set); every function requires
# cfg() to already be defined in the caller's scope for _board_resolve_owner.
# Guarded like every other pipeline-*.sh's cfg-cache source (a partial
# install/sync may not yet ship this file) — callers must fall back
# gracefully if sourcing this fails, same pattern as pipeline-cfg-cache.sh.
# This file itself needs pipeline-curl-auth.sh next to it (the token reaches
# curl on stdin, never argv) and exits the caller when it is missing.

# _talos_curl_bearer (#1608): the token goes to curl on stdin, never on argv.
# A missing helper is fatal (exit from the sourcing script), never a token on
# the command line.
if [ -f "$SCRIPT_DIR/pipeline-curl-auth.sh" ]; then
  . "$SCRIPT_DIR/pipeline-curl-auth.sh"
else
  echo "talos: pipeline-curl-auth.sh missing; reinstall Talos" >&2
  exit 1
fi

# board.token_command (#1593): a token for board calls only, read with
# vcs.token_command's runner, cache and expiry (pipeline-token.sh). A Project
# owned by a personal account refuses an app installation token, so its board
# calls need a classic token with the `project` scope (plus `repo` for a
# private repository: adding an issue to a project resolves the issue under
# the token making the add).
_BOARD_TOKEN=""

# _board_token_scope -- with board.token_command set, its token in _BOARD_TOKEN
# and, when the gh CLI is installed, a gh() function that runs every gh call of
# the calling script with GH_TOKEN and GITHUB_TOKEN set to it. A function is not
# inherited by a child process, so a child script (pipeline-vcs.sh) keeps the
# vcs token. Rc 0: scoped, or the key is unset; 1: the command failed or
# printed no token.
_board_token_scope() {
  [ -n "$(cfg board.token_command)" ] || return 0
  if ! declare -F _talos_token_get >/dev/null; then
    [ -f "$SCRIPT_DIR/pipeline-token.sh" ] || return 1
    . "$SCRIPT_DIR/pipeline-token.sh"
  fi
  _talos_token_get board.token_command || return 1
  _BOARD_TOKEN="$_TALOS_TOKEN"
  if type -P gh >/dev/null 2>&1; then
    gh() { GH_TOKEN="$_BOARD_TOKEN" GITHUB_TOKEN="$_BOARD_TOKEN" command gh "$@"; }
  fi
  return 0
}

# _board_token_hint TEXT -- TEXT is a failed board call's error. With
# vcs.token_command set, board.token_command unset and TEXT a permission
# refusal, print `warn reason=board-token-needed owner=<OWNER>` on stderr, once
# per run (a marker named after PIPELINE_RUN_ID; without one, every call).
_board_token_hint() {
  local _d _m
  [ -n "$(cfg vcs.token_command)" ] && [ -z "$(cfg board.token_command)" ] || return 0
  case "$1" in
    *"not accessible by integration"* | *INSUFFICIENT_SCOPES* | *FORBIDDEN* | *"HTTP 403"* \
      | *"does not have permission"* | *"required scopes"*) ;;
    *) return 0 ;;
  esac
  if [ -n "${PIPELINE_RUN_ID:-}" ]; then
    _d="${XDG_RUNTIME_DIR:-${HOME:-/nonexistent}/.cache}/talos"
    mkdir -p -m 700 "$_d" 2>/dev/null
    _m="$_d/board-token-needed-$(printf '%s' "$PIPELINE_RUN_ID" | tr -c 'A-Za-z0-9_-' '_')"
    [ ! -d "$_d" ] || (set -C; : > "$_m") 2>/dev/null || return 0
  fi
  echo "warn reason=board-token-needed owner=$(printf '%s' "${OWNER:-}" | tr -c 'A-Za-z0-9_.-' '_')" >&2
}

# _board_gql TOKEN QUERY_JSON — POST a GraphQL request to the GitHub API via
# curl using TOKEN for auth. Prints the raw JSON response body on stdout.
# The query stays on -d (not a secret); the token goes through the helper.
_board_gql() {
  local _token="$1" _query="$2"
  _talos_curl_bearer "$_token" -sS \
    -H "Content-Type: application/json" \
    -d "$_query" \
    "https://api.github.com/graphql"
}

# _board_gql_error_message RAW_JSON — prints the joined GraphQL error
# message(s) on stdout when RAW_JSON carries a top-level "errors" array
# (e.g. GitHub's EXCESSIVE_PAGINATION when a connection asks for more than
# 100 records); prints nothing when there is none. Never fails the caller's
# shell.
_board_gql_error_message() {
  printf '%s' "$1" | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
    errs = d.get('errors')
    if errs:
        msgs = [e.get('message', '') for e in errs if isinstance(e, dict)]
        msgs = [m for m in msgs if m]
        print('; '.join(msgs) if msgs else 'GraphQL request failed')
except Exception:
    pass
" 2>/dev/null
}

# _board_resolve_owner USE_TOKEN_PATH ENV_OVERRIDE DRY_RUN — resolves the
# project owner: ENV_OVERRIDE > board.owner config > first path component of
# vcs.repo > (gh repo view, only when gh is the active transport and this isn't
# a dry run). Config is read before the network (#554): `gh repo view` is a
# GraphQL call, and a configured repo makes it redundant. Requires cfg() to
# already be defined in the caller's scope. Prints the resolved owner
# (possibly empty) on stdout.
_board_resolve_owner() {
  local _use_token_path="$1" _env_override="$2" _dry_run="${3:-false}"
  local _default_owner="" _vcs_repo
  [ -z "$_env_override" ] && [ -z "$(cfg board.owner)" ] || { printf '%s' "${_env_override:-$(cfg board.owner)}"; return 0; }
  _vcs_repo="$(cfg vcs.repo)"
  [ -n "$_vcs_repo" ] && _default_owner="${_vcs_repo%%/*}"
  if [ -z "$_default_owner" ] && [ "$_use_token_path" = "false" ] && [ "$_dry_run" = "false" ]; then
    _default_owner="$(gh repo view --json owner -q .owner.login 2>/dev/null || echo "")"
  fi
  printf '%s' "$_default_owner"
}

# _board_resolve_project_id_gh PROJECT_NUM OWNER — gh CLI path. Prints the
# project's GraphQL node id on stdout, or nothing if not found.
_board_resolve_project_id_gh() {
  local _proj_num="$1" _owner="$2"
  gh project list --owner "$_owner" --format json --limit 50 2>/dev/null \
    | python3 -I -c "
import sys, json
try:
    d = json.load(sys.stdin)
    n = int('$_proj_num')
    for p in d.get('projects', []):
        if p.get('number') == n:
            print(p.get('id',''))
            sys.exit(0)
    # A read that returns exactly its cap may have cut the project off (#523).
    if len(d.get('projects', [])) == 50:
        sys.stderr.write('board=list-capped n=50 read=projects\\n')
except Exception:
    pass
"
}

# _board_resolve_project_id_token PROJECT_NUM OWNER TOKEN — token
# (curl + GraphQL) path. Tries the owner as a user, then (only when the
# user attempt came back clean, i.e. no top-level GraphQL "errors" array —
# an actual error, e.g. a rate limit or a bad token, is not retried as an
# organization lookup) as an organization. Prints the project's GraphQL
# node id on stdout, or nothing if not found. Sets _BOARD_LAST_GQL_RAW to
# the raw response of whichever attempt ran last, so the caller can extract
# an error message (via _board_gql_error_message) when the id comes back
# empty.
_BOARD_LAST_GQL_RAW=""
_board_resolve_project_id_token() {
  local _proj_num="$1" _owner="$2" _token="$3"
  local _raw _id
  _raw="$(_board_gql "$_token" "{\"query\":\"query{user(login:\\\"$_owner\\\"){projectV2(number:$_proj_num){id}}}\"}")"
  _BOARD_LAST_GQL_RAW="$_raw"
  if [ -n "$(_board_gql_error_message "$_raw")" ]; then
    printf ''
    return 0
  fi
  _id="$(printf '%s' "$_raw" | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
    print(d['data']['user']['projectV2']['id'])
except Exception:
    pass
" 2>/dev/null)"
  if [ -z "$_id" ]; then
    _raw="$(_board_gql "$_token" "{\"query\":\"query{organization(login:\\\"$_owner\\\"){projectV2(number:$_proj_num){id}}}\"}")"
    _BOARD_LAST_GQL_RAW="$_raw"
    _id="$(printf '%s' "$_raw" | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
    print(d['data']['organization']['projectV2']['id'])
except Exception:
    pass
" 2>/dev/null)"
  fi
  printf '%s' "$_id"
}
