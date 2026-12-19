#!/usr/bin/env bash
# pipeline-curl-auth.sh — the one way a Talos script hands a bearer token to
# curl. Sourced by pipeline-vcs.sh (_gh_http) and pipeline-board-shared.sh
# (_board_gql, and through it pipeline-status.sh's issue node-id lookup and
# bootstrap-board.sh).
#
# A `-H "Authorization: Bearer <token>"` argument puts the token in curl's
# argv, where any local user reads it from `ps` or /proc/<pid>/cmdline. Here
# the header goes to curl as a config on stdin (`-K -`), so it never reaches
# argv. Stdin is therefore taken: a request body must go as
# `--data-binary @<file>` or `-d <text>`, never `@-`.

# _talos_curl_bearer TOKEN [curl args...] -- runs `curl -K - <curl args...>`
# with `header = "Authorization: Bearer TOKEN"` on stdin; prints what curl
# prints and returns its exit status. A token holding any control character is
# refused (stderr message, return 1, no curl call): a newline would end the
# config line and let the rest of the token add curl options of its own. The
# value is quoted for curl's config syntax (\ and " escaped), as _cfg_q in
# pipeline-notify.sh does.
_talos_curl_bearer() {
  local _tok="$1"
  shift
  case "$_tok" in
    *[[:cntrl:]]*)
      echo "talos: the GitHub token holds a control character; refusing to send it" >&2
      return 1 ;;
  esac
  _tok="${_tok//\\/\\\\}"
  printf 'header = "Authorization: Bearer %s"\n' "${_tok//\"/\\\"}" | curl -K - "$@"
}
