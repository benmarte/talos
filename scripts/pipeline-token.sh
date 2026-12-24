#!/usr/bin/env bash
# pipeline-token.sh -- vcs.token_command (#1590): a short-lived token from a
# command, for pipeline-vcs.sh calls, stage sessions and `talos.sh git-credential`;
# board.token_command (#1593): the same, for board calls only.
#
# Source this file (it defines functions, runs nothing). The caller has cfg().
#
# The command prints the token on its first stdout line and, optionally, its
# expiry (epoch seconds) on the second. The answer is cached in
# ${XDG_RUNTIME_DIR:-$HOME/.cache}/talos/token/<key>.token (directory 0700,
# file 0600; <key> is a checksum of the command and the repository's absolute git
# common dir, so a user-level command never serves one repo another's token),
# holding the epoch to fetch
# again at (expiry - 300, or fetch time + 3000 without an expiry) and the token.
# The command's stderr is dropped and the token is never printed, logged or put
# in an event. TALOS_NOW overrides the clock (tests). Bash 3.2 safe.

_TALOS_TOKEN=""

# _talos_token_dir -- the user-private cache directory, made on demand.
_talos_token_dir() {
  local _d="${XDG_RUNTIME_DIR:-${HOME:-/nonexistent}/.cache}/talos/token"
  [ -d "$_d" ] || mkdir -p -m 700 "$_d" 2>/dev/null || return 1
  { [ -O "$_d" ] && [ ! -L "$_d" ] && chmod 700 "$_d" 2>/dev/null; } || return 1
  printf '%s' "$_d"
}

# _talos_token_repo -- this repository's identity: the absolute git common dir
# (one for a checkout and all its worktrees), else the working directory.
_talos_token_repo() {
  local _c
  _c="$(git rev-parse --git-common-dir 2>/dev/null)" && [ -n "$_c" ] && _c="$(cd "$_c" 2>/dev/null && pwd -P)" || _c=""
  [ -n "$_c" ] || _c="$(pwd -P)"
  printf '%s' "$_c"
}

# _talos_token_file <command> -- the cache file of that command in this repository.
_talos_token_file() {
  local _d
  _d="$(_talos_token_dir)" || return 1
  printf '%s/%s.token' "$_d" "$(printf '%s\n%s' "$1" "$(_talos_token_repo)" | cksum | awk '{ print $1 "-" $2 }')"
}

# _talos_token_get [<key>] -- the token of the command config key <key>
# (default vcs.token_command) in _TALOS_TOKEN. Rc 0: a token; 1: the command
# failed or printed none; 2: the key is unset.
_talos_token_get() {
  local _cmd _f _now _out _tok="" _exp="" _at=""
  _TALOS_TOKEN=""
  _cmd="$(cfg "${1:-vcs.token_command}")" || return 1
  [ -n "$_cmd" ] || return 2
  _now="${TALOS_NOW:-$(date +%s)}"
  # A pinned run checks revocation at each credential request. Keep the
  # standalone cache, but never let it substitute for a live command in run.
  _f=""
  if [ -z "${TALOS_RUN_POLICY:-}" ]; then _f="$(_talos_token_file "$_cmd")" || _f=""; fi
  if [ -n "$_f" ] && [ -f "$_f" ] && [ ! -L "$_f" ] && [ -O "$_f" ]; then
    { IFS= read -r _at; IFS= read -r _tok; } < "$_f"
    case "$_at" in
      '' | *[!0-9]*) ;;
      *) if [ -n "$_tok" ] && [ "$_now" -lt "$_at" ]; then _TALOS_TOKEN="$_tok"; return 0; fi ;;
    esac
  fi
  _out="$(bash -c "$_cmd" </dev/null 2>/dev/null)" || return 1
  _tok="${_out%%$'\n'*}"
  case "$_out" in *$'\n'*) _exp="${_out#*$'\n'}"; _exp="${_exp%%$'\n'*}" ;; esac
  _tok="$(printf '%s' "$_tok" | tr -d '[:space:]')"
  _exp="$(printf '%s' "$_exp" | tr -d '[:space:]')"
  [ -n "$_tok" ] || return 1
  case "$_exp" in '' | *[!0-9]*) _at=$((_now + 3000)) ;; *) _at=$((_exp - 300)) ;; esac
  if [ -n "$_f" ]; then
    local _t
    _t="$(mktemp "$_f.XXXXXX" 2>/dev/null)" && [ -n "$_t" ] && {
      { chmod 600 "$_t" && printf '%s\n%s\n' "$_at" "$_tok" > "$_t" && mv -f "$_t" "$_f"; } || rm -f "$_t"
    }
  fi
  _TALOS_TOKEN="$_tok"
}

# _talos_token_export [<key>] -- with the key (default vcs.token_command) set,
# export GH_TOKEN, GITHUB_TOKEN and the variable vcs.token_env names as its
# token. Rc as _talos_token_get.
_talos_token_export() {
  local _rc _env
  _talos_token_get "${1:-vcs.token_command}"; _rc=$?
  [ "$_rc" -eq 0 ] || return "$_rc"
  GH_TOKEN="$_TALOS_TOKEN" GITHUB_TOKEN="$_TALOS_TOKEN"
  export GH_TOKEN GITHUB_TOKEN
  _env="$(cfg vcs.token_env)"
  case "$_env" in '' | [0-9]* | *[!A-Za-z0-9_]*) ;; *) export "$_env=$_TALOS_TOKEN" ;; esac
  return 0
}

# _talos_token_host -- the provider host the credential helper answers for: the
# origin remote's when it is an http(s) URL, else the provider's default.
_talos_token_host() {
  local _h
  _h="$(git remote get-url origin 2>/dev/null)" || _h=""
  case "$_h" in
    http://* | https://*) _h="${_h#*://}"; _h="${_h%%/*}"; _h="${_h##*@}" ;;
    *) _h="" ;;
  esac
  if [ -z "$_h" ]; then
    case "$(cfg vcs.provider)" in
      gitlab) _h=gitlab.com ;;
      azure) _h=dev.azure.com ;;
      *) _h="${GH_HOST:-github.com}" ;;
    esac
  fi
  printf '%s' "$_h"
}

# _talos_token_stage_env <scripts-dir> -- a stage session's extra environment:
# GH_CONFIG_DIR at an empty directory (the operator's stored gh login is not
# visible) and, appended to GIT_CONFIG_COUNT for this process tree only, the
# `talos.sh git-credential` helper for the provider host, after an empty entry
# that clears the helpers inherited for that host. Rc 1 when the directory
# cannot be made.
_talos_token_stage_env() {
  local _d _g _p _h _n _q
  _d="$(_talos_token_dir)" || return 1
  for _g in "$_d"/gh-*; do   # directories of stages that have ended
    [ -d "$_g" ] || continue
    _p="${_g##*/gh-}"
    case "$_p" in '' | *[!0-9]*) continue ;; esac
    kill -0 "$_p" 2>/dev/null || rm -rf "${_g:?}"
  done
  _g="$_d/gh-$$"
  rm -rf "${_g:?}" && mkdir -m 700 "$_g" 2>/dev/null || return 1
  GH_CONFIG_DIR="$_g"; export GH_CONFIG_DIR
  _q="'\\''"; _q="${1//\'/$_q}"   # the scripts path single-quoted for git's shell
  _h="$(_talos_token_host)"
  _n="${GIT_CONFIG_COUNT:-0}"
  case "$_n" in '' | *[!0-9]*) _n=0 ;; esac
  export "GIT_CONFIG_KEY_$_n=credential.https://$_h.helper" "GIT_CONFIG_VALUE_$_n="
  _n=$((_n + 1))
  export "GIT_CONFIG_KEY_$_n=credential.https://$_h.helper" "GIT_CONFIG_VALUE_$_n=!bash '$_q/talos.sh' git-credential"
  GIT_CONFIG_COUNT=$((_n + 1)); export GIT_CONFIG_COUNT
}

# _talos_token_forget -- remove the cache files of the configured commands
# (vcs.token_command and board.token_command).
_talos_token_forget() {
  local _k _cmd _f
  for _k in vcs.token_command board.token_command; do
    _cmd="$(cfg "$_k")"
    [ -n "$_cmd" ] || continue
    _f="$(_talos_token_file "$_cmd")" && rm -f "$_f"
  done
  return 0
}
