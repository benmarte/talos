#!/usr/bin/env bash
# test-current-user-transient-gitlab-azure.sh -- `current-user` on gitlab and
# azure tells an identity lookup that got no reliable answer (a 5xx, a timeout,
# a connection error) from a refused one, as github does since #1497: exit 4
# with nothing on stdout. A 401 or a not-signed-in answer stays a refused
# lookup, current-user's exit 3 on every provider. Tests are named by criterion id.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs
export TALOS_RETRY_SLEEP_SCALE=0

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"

# cu <provider> <VAR=value> -- current-user under that provider and stub setting.
cu() {
  case "$1" in
    github) rm -f talos.pipeline.json ;;
    gitlab) printf '%s\n' '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}, "base_branch": "main"}' > talos.pipeline.json ;;
    azure) printf '%s\n' '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}, "base_branch": "main"}' > talos.pipeline.json ;;
  esac
  OUT="$(env "$2" bash "$VCS" current-user 2>/dev/null)"; RC=$?
}

# check <label> <provider> <VAR=value> <want exit>
check() { cu "$2" "$3"; assert_eq "$4:" "$RC:$OUT" "$1"; }
check "AC1 gitlab current-user: a 503 exits 4 with empty stdout" gitlab \
  "STUB_GITLAB_USER_ERR=glab: 503 Service Unavailable (HTTP 503)" 4
check "AC1 gitlab current-user: a timeout exits 4 with empty stdout" gitlab \
  'STUB_GITLAB_USER_ERR=Get "https://gitlab.com/api/v4/user": context deadline exceeded (Client.Timeout exceeded while awaiting headers)' 4
check "AC1 gitlab current-user: a 401 (refused) exits 3 with empty stdout" gitlab "STUB_GITLAB_USER_FAIL=1" 3
check "AC2 azure current-user: a connection error exits 4 with empty stdout" azure \
  "STUB_AZURE_ACCOUNT_ERR=HTTPSConnectionPool(host='login.microsoftonline.com', port=443): Max retries exceeded (Caused by NewConnectionError: [Errno 111] Connection refused)" 4
check "AC2 azure current-user: not logged in (refused) exits 3 with empty stdout" azure \
  "STUB_AZURE_ACCOUNT_ERR=Please run 'az login' to setup account." 3

# AC3: the same transient answer is exit 4 on all three providers.
got=""
for row in "github|STUB_CURRENT_USER_STATUS=503" "gitlab|STUB_GITLAB_USER_ERR=glab: 502 Bad Gateway (HTTP 502)" \
  "azure|STUB_AZURE_ACCOUNT_ERR=The operation timed out"; do
  cu "${row%%|*}" "${row#*|}"
  got="$got ${row%%|*}=$RC:$OUT"
done
assert_eq " github=4: gitlab=4: azure=4:" "$got" "AC3 a transient identity failure is current-user exit 4 on github, gitlab and azure"

# A dropped connection mid-response is a transport failure (exit 4); refused answers stay 3.
check "AC1 gitlab current-user: unexpected EOF exits 4 with empty stdout" gitlab \
  'STUB_GITLAB_USER_ERR=Get "https://gitlab.com/api/v4/user": unexpected EOF' 4
check "AC2 gitlab current-user: a bare EOF exits 4 with empty stdout" gitlab \
  'STUB_GITLAB_USER_ERR=Get "https://gitlab.com/api/v4/user": EOF' 4
check "AC3 azure current-user: unexpected EOF exits 4 with empty stdout" azure \
  'STUB_AZURE_ACCOUNT_ERR=Get "https://login.microsoftonline.com/common/oauth2/token": unexpected EOF' 4
check "AC4 gitlab current-user: a 403 exits 3 with empty stdout" gitlab "STUB_GITLAB_USER_ERR=glab: 403 Forbidden (HTTP 403)" 3
check "AC4 gitlab current-user: a 404 exits 3 with empty stdout" gitlab "STUB_GITLAB_USER_ERR=glab: 404 Not Found (HTTP 404)" 3
check "AC4 azure current-user: an expired token exits 3 with empty stdout" azure \
  "STUB_AZURE_ACCOUNT_ERR=AADSTS700082: The refresh token has expired due to inactivity. Please run 'az login' to setup account." 3

# _path_without <cmd>: a PATH on which <cmd> is not found; each dir holding it
# becomes one shim dir of links to its other entries (first wins).
_path_without() {
  local d f out="" shim="$SANDBOX/path-without-$1" IFS=:
  mkdir -p "$shim"
  for d in $PATH; do
    if [ -x "$d/$1" ]; then
      for f in "$d"/*; do
        [ "${f##*/}" = "$1" ] || [ -e "$shim/${f##*/}" ] || ln -s "$f" "$shim/${f##*/}"
      done
    else out="$out:$d"; fi
  done
  printf '%s%s' "$shim" "$out"
}
check "AC5 gitlab current-user: no glab on PATH exits 1 with empty stdout" gitlab "PATH=$(_path_without glab)" 1
check "AC5 azure current-user: no az on PATH exits 1 with empty stdout" azure "PATH=$(_path_without az)" 1

finish
