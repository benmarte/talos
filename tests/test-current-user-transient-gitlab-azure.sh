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

# id|provider|stub setting|want exit|what the lookup answered
while IFS='|' read -r id prov setting want what; do
  cu "$prov" "$setting"
  assert_eq "$want:" "$RC:$OUT" "$id $prov current-user: $what exits $want with empty stdout"
done <<'TALOS_cuT1532rows9x'
AC1|gitlab|STUB_GITLAB_USER_ERR=glab: 503 Service Unavailable (HTTP 503)|4|a 503
AC1|gitlab|STUB_GITLAB_USER_ERR=Get "https://gitlab.com/api/v4/user": context deadline exceeded (Client.Timeout exceeded while awaiting headers)|4|a timeout
AC1|gitlab|STUB_GITLAB_USER_FAIL=1|3|a 401 (refused)
AC2|azure|STUB_AZURE_ACCOUNT_ERR=HTTPSConnectionPool(host='login.microsoftonline.com', port=443): Max retries exceeded (Caused by NewConnectionError: [Errno 111] Connection refused)|4|a connection error
AC2|azure|STUB_AZURE_ACCOUNT_ERR=Please run 'az login' to setup account.|3|not logged in (refused)
TALOS_cuT1532rows9x

# AC3: the same transient answer is exit 4 on all three providers.
got=""
for row in "github|STUB_CURRENT_USER_STATUS=503" "gitlab|STUB_GITLAB_USER_ERR=glab: 502 Bad Gateway (HTTP 502)" \
  "azure|STUB_AZURE_ACCOUNT_ERR=The operation timed out"; do
  cu "${row%%|*}" "${row#*|}"
  got="$got ${row%%|*}=$RC:$OUT"
done
assert_eq " github=4: gitlab=4: azure=4:" "$got" "AC3 a transient identity failure is current-user exit 4 on github, gitlab and azure"

finish
