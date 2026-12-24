#!/usr/bin/env bash
# pipeline-cfg-cache.sh -- per-invocation config cache for cfg().
#
# Source it (after SCRIPT_DIR is set) instead of defining a per-call wrapper
# around pipeline-config.sh. The first cfg() call dumps the whole resolved config
# once (`pipeline-config.sh --dump`: one python3 spawn, none without a config
# file) into a per-invocation cache dir; every later call is pure shell.
#
# Subshells: `x="$(cfg key)"` runs in a subshell that cannot write a "loaded"
# flag back, so the cache paths are created at source time (inherited by every
# subshell) and "dumped yet?" is a sentinel FILE, not a variable. The cache is
# per invocation: a config edit mid-run is not picked up.
#
# The cache dir is unique (mktemp -d) and removed on exit through a composable
# EXIT-trap registry (_talos_on_exit), so scripts that register their own EXIT
# hook never clobber each other. Bash 3.2 compatible.

# The config schema table (#439): the fallback for a cfg call with no default.
# It is loaded only when intact (pipeline-defaults-check.sh, shared with
# pipeline-config.sh): readable, complete (a truncated copy lacks its final
# sentinel) and holding a row for every security-relevant key. When it is not,
# such a call prints nothing, as an unknown key always did -- EXCEPT for a
# security-relevant key (merge.auto, limits.*, hooks.*, roles.qa/reviewer/security, the forbidden-files and
# approval-waiver lists, markers.*_authors), which fails closed (#440): one
# stderr line, then SIGTERM to the whole script. A `$(cfg ...)` runs in a
# subshell, where `exit` would only end the subshell and let the caller carry on
# with an empty value; $$ is always the main script, so the kill reaches it from
# anywhere (its EXIT hooks run). If the check helper itself is missing nothing
# can say which keys are safe, so every no-default lookup fails closed.
if [ -f "$SCRIPT_DIR/pipeline-defaults-check.sh" ] \
   && . "$SCRIPT_DIR/pipeline-defaults-check.sh" \
   && _talos_load_defaults "$SCRIPT_DIR/pipeline-defaults.sh"; then
  :
else
  if ! [ "$(type -t _talos_security_key)" = "function" ]; then _talos_security_key() { return 0; }; fi
  _talos_default() {
    _talos_security_key "${1:-}" || return 0
    echo "pipeline: pipeline-defaults.sh is missing or unusable; stopping rather than guess the default of ${1:-}" >&2
    kill -s TERM "$$"
    return 1
  }
fi

_TALOS_EXIT_HOOKS=()

# _talos_on_exit CMD -- register a shell command string to run at exit,
# in addition to (never instead of) any hook already registered.
_talos_on_exit() { _TALOS_EXIT_HOOKS+=("$1"); }

# A hook reads the status the script is leaving with in _TALOS_EXIT_STATUS and
# may set _TALOS_EXIT_OVERRIDE to leave with another one (pipeline-vcs.sh: a
# GitHub rate limit is exit 7, #1004). Every hook still runs first.
_talos_run_exit_hooks() {
  _TALOS_EXIT_STATUS=$?
  _TALOS_EXIT_OVERRIDE=""
  local _hook
  for _hook in "${_TALOS_EXIT_HOOKS[@]:-}"; do
    [ -n "$_hook" ] && eval "$_hook"
  done
  [ -z "$_TALOS_EXIT_OVERRIDE" ] || exit "$_TALOS_EXIT_OVERRIDE"
}

trap _talos_run_exit_hooks EXIT

_CFG_CACHE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/talos-cfg-cache.XXXXXX" 2>/dev/null)" || _CFG_CACHE_DIR=""
if [ -n "$_CFG_CACHE_DIR" ]; then
  _talos_on_exit 'rm -rf "$_CFG_CACHE_DIR"'
else
  echo "pipeline: [warn] reason=partial-read no config cache (mktemp failed) -- config keys read as their defaults" >&2
fi
_CFG_CACHE_FILE="$_CFG_CACHE_DIR/dump"
_CFG_CACHE_DONE="$_CFG_CACHE_DIR/done"
_CFG_CACHE_IDX="$_CFG_CACHE_DIR/index"

# A runner or QA command can write to scratch. A run therefore consumes the
# loader's pipe directly, never a path in scratch. The empty-key terminator
# is sent only after a successful exit (including all validators).
unset _CFG_MEMORY
_cfg_prime_memory() {
  local k v index=$'\n'
  while IFS= read -r -d '' k; do
    if [ -z "$k" ]; then
      case "$index" in *$'\nsources.vcs_policy\t'*) _CFG_MEMORY="$index"; return 0 ;; esac
      return 1
    fi
    IFS= read -r -d '' v || return 1
    case "$k" in *$'\t'* | *$'\n'*) return 1 ;; esac
    case "$v" in *$'\037'*) return 1 ;; esac
    index="$index$k"$'\t'"${v//$'\n'/$'\037'}"$'\n'
  done < <(_TALOS_VCS_POLICY=1 "$SCRIPT_DIR/pipeline-config.sh" --dump --strict "$@" && printf '\0')
  return 1
}

if [ -n "${TALOS_RUN_POLICY+x}${TALOS_RUN_SEAL+x}${TALOS_RUN_BASE_BLOB+x}${TALOS_RUN_PROJECT+x}${TALOS_RUN_DRAFT+x}" ] \
   || { [ -n "${TALOS_RUN_PID:-}" ] && [ -n "${TALOS_RUN_STARTED:-}" ]; }; then
  case "${0##*/}:${1:-}" in
    *:--prepare-run) ;; # The driver primes after installing its cleanup hooks.
    pipeline-agent.sh:--down-rows) ;; # Provider health is read during initial profile selection.
    pipeline-worktree.sh:save) _cfg_prime_memory --local-save ;;
    pipeline-vcs.sh:forbidden-files-judge)
      if [ "${_TALOS_SAVING:-}" = save ]; then _cfg_prime_memory --local-save; else _cfg_prime_memory; fi ;;
    *) _cfg_prime_memory ;;
  esac || { echo 'pipeline: reason=config-unreadable -- restart the run' >&2; exit 78; }
fi

# _cfg_build_index -- write the dump's pairs once as "\n<key>\t<value>" lines, a
# newline in a value stored as \037 (unit separator), so cfg() finds a key with a
# single read and a pattern match. A key holding a tab or newline, or a value
# already holding \037, leaves no index: cfg() then walks the dump as before.
_cfg_build_index() {
  [ -n "$_CFG_CACHE_DIR" ] && [ -f "$_CFG_CACHE_FILE" ] || return 0
  local _k _v _out=$'\n'
  while IFS= read -r -d '' _k && IFS= read -r -d '' _v; do
    case "$_k" in *$'\t'* | *$'\n'*) return 0 ;; esac
    case "$_v" in *$'\037'*) return 0 ;; esac
    _out="$_out$_k"$'\t'"${_v//$'\n'/$'\037'}"$'\n'
  done < "$_CFG_CACHE_FILE"
  printf '%s' "$_out" > "$_CFG_CACHE_IDX.tmp" && mv -f "$_CFG_CACHE_IDX.tmp" "$_CFG_CACHE_IDX"
}

# cfg KEY [DEFAULT] -- same contract as `pipeline-config.sh KEY [DEFAULT]`:
# prints the resolved value when KEY is set in a config layer; else DEFAULT
# when a second argument was given (even ""); else (#439) KEY's default from
# the config schema table in pipeline-defaults.sh -- empty for a derived or
# unknown key. The table lookup is pure shell: a call that falls back to it
# spawns nothing, and with no config file the dump spawns nothing either.
# Safe to call from any number of command-substitution subshells; the
# first call anywhere (in this process) to actually need the dump
# populates it, every other call just reads it.
cfg() {
  local _key="${1:-}" _default="${2:-}" _cfg_rc
  if [ -n "${_CFG_MEMORY:-}" ]; then
    local _v
    case "$_CFG_MEMORY" in
      *$'\n'"$_key"$'\t'*)
        _v="${_CFG_MEMORY#*$'\n'"$_key"$'\t'}"
        _v="${_v%%$'\n'*}"
        printf '%s' "${_v//$'\037'/$'\n'}"
        return 0 ;;
    esac
  elif [ -n "$_CFG_CACHE_DIR" ]; then
    if [ ! -e "$_CFG_CACHE_DONE" ]; then
      # stderr intentionally NOT redirected (#176): --dump's stderr is where
      # pipeline-config.sh's unknown-config-key warning (and the
      # verify.qa_mode / verify.timeout_ms / verify.ci_wait_s fail-closed
      # notices) lives, and this dump is the only pipeline-config.sh call
      # every cfg()-caching script makes (pipeline-vcs.sh, pipeline-notify.sh,
      # pipeline-status.sh, pipeline-agent.sh, pipeline-worktree.sh) --
      # swallowing stderr here meant none of them ever surfaced a config
      # typo. --dump's "no config file found" case exits before touching
      # python3 and never wrote to stderr, so there was never a routine
      # message this redirect was hiding.
      "$SCRIPT_DIR/pipeline-config.sh" --dump > "$_CFG_CACHE_FILE"
      _cfg_rc=$?
      if [ "$_cfg_rc" -eq 4 ]; then
        # An unknown or unusable LLM profile (#539): the reason line is already
        # on stderr. Running on an empty dump would mean the defaults of every
        # key (merge.auto, the limits, the hooks), so stop the whole script,
        # the way a security key without a table default does below.
        # (Marked done so a cfg call racing the signal does not dump and print again.)
        : > "$_CFG_CACHE_FILE"
        : > "$_CFG_CACHE_DONE"
        kill -s TERM "$$"
        return 1
      fi
      [ "$_cfg_rc" -eq 0 ] \
        || echo "pipeline: [warn] reason=partial-read the config was not dumped whole (exit $_cfg_rc)" >&2
      _cfg_build_index
      : > "$_CFG_CACHE_DONE"
    fi
    local _k _v
    if [ -f "$_CFG_CACHE_IDX" ]; then
      # One read of the whole index and a pattern match: a lookup used to walk
      # the dump pair by pair, ~20 ms for a key that is not set.
      _v=""
      IFS= read -r -d '' _v < "$_CFG_CACHE_IDX" || :
      case "$_v" in
        *$'\n'"$_key"$'\t'*)
          _v="${_v#*$'\n'"$_key"$'\t'}"
          _v="${_v%%$'\n'*}"
          printf '%s' "${_v//$'\037'/$'\n'}"
          return 0 ;;
      esac
    elif [ -f "$_CFG_CACHE_FILE" ]; then
      while IFS= read -r -d '' _k && IFS= read -r -d '' _v; do
        if [ "$_k" = "$_key" ]; then
          printf '%s' "$_v"
          return 0
        fi
      done < "$_CFG_CACHE_FILE"
    fi
  fi
  if [ "$#" -lt 2 ]; then _talos_default "$_key"; return $?; fi
  printf '%s' "$_default"
}

# _talos_resolved_base (#1218): the base branch a verify command is judged
# against, exported to it as TALOS_BASE_BRANCH: base_branch (any config layer,
# PIPELINE_BASE_BRANCH included), else the full branch name origin/HEAD names in
# the current directory's repository, else main. The explicit empty default is
# base_branch's table default (derived, so empty): it keeps a copy without
# pipeline-defaults.sh from stopping on a key that is not security-relevant.
_talos_resolved_base() {
  local _b
  _b="$(cfg base_branch "")"
  [ -n "$_b" ] || { _b="$(git symbolic-ref -q refs/remotes/origin/HEAD 2>/dev/null)" && _b="${_b#refs/remotes/origin/}"; }
  printf '%s' "${_b:-main}"
}

# cfg_src NAME / cfg_prof PROFILE KEY (#539): the dump's profile pairs. They are
# header data, not config keys (so not in the schema table): `sources.<NAME>`
# (harness, harness_origin, profile, profile_origin, profile_mode, profiles,
# profile_skipped; present only in a profile-aware run) and `profile.<PROFILE>.<KEY>`
# (a profile's resolved agents.<KEY>, plus mode / runner / cli / usable / reason).
# Empty when absent, never a table default.
_CFG_SRC_PREFIX="sources"
_CFG_PROF_PREFIX="profile"
cfg_src() { cfg "$_CFG_SRC_PREFIX.$1" ""; }
cfg_prof() { cfg "$_CFG_PROF_PREFIX.$1.$2" ""; }

# Resolve after layering: a table default on a role would mask the global key.
# An explicit zero survives until the caller switches off the timer.
_talos_stage_timeout() {
  local _role="$1" _profile="${2:-}" _t
  if [ -n "$_profile" ]; then
    _t="$(cfg_prof "$_profile" "roles.$_role.stage_timeout_s")"
    [ -n "$_t" ] || _t="$(cfg_prof "$_profile" stage_timeout_s)"
  else
    _t="$(cfg "agents.roles.$_role.stage_timeout_s")"
    [ -n "$_t" ] || _t="$(cfg agents.stage_timeout_s)"
  fi
  case "$_role" in
    developer) printf '%s' "${_t:-21600}" ;;
    *) printf '%s' "${_t:-7200}" ;;
  esac
}

# talos_claim_resolve -- multi-user claiming (#560): resolve, once per run,
# whether this operator claims issues and under which login. Sets and exports
# TALOS_CLAIM_STATE to `on:<login>` or `off:<reason>`; every child process of
# the run (talos.sh next from run, collect from next, ...) inherits it and
# resolves nothing. Call it plainly, not inside $(...): a subshell cannot set
# the variable for the caller.
#
#   off:disabled          issues.claim is false
#   off:assignee-none     issues.assignee is none or empty: a claim needs an
#                         assignment, so no assignment means no claiming
#   off:identity-unresolved   no login could be resolved (file mode, no
#                         lookup): claiming is off and the old behaviour stands
#   off:identity-refused  issues.assignee is self, identity.name is unset and
#                         the `current-user` lookup was refused (exit 3: an
#                         Actions token, a GitHub App token): `next` and `run`
#                         stop and name issues.assignee as the fix (#1592)
#   off:identity-failed   issues.assignee is self, identity.name is unset and
#                         the `current-user` lookup failed transiently (exit 4:
#                         a 5xx, a rate limit, a timeout): `next` and `run` end
#                         on a retryable wait, `claim` is off, `sweep` acts on
#                         no issue and collect fails (#1605). Set in the
#                         caller's shell but never exported, so a child process
#                         or the next invocation looks up again
#   on:<login>            issues.assignee when it names someone, else
#                         identity.name, else the `current-user` verb's login
#                         (pipeline-vcs.sh caches that lookup in its own
#                         per-process cfg-cache dir)
# A login the `current-user` lookup answered is also exported as
# TALOS_CURRENT_USER, so collect seeds its pass cache with it and one `next`
# reads /user once (#1592: `next` resolves before collect's pass exists).
_talos_trim() { printf '%s' "$1" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//'; }
talos_claim_resolve() {
  case "${TALOS_CLAIM_STATE:-}" in on:?*|off:?*) return 0 ;; esac
  local _tc_state _tc_assignee _tc_lc _tc_me="" _tc_rc=0
  unset TALOS_CURRENT_USER
  if [ "$(cfg issues.claim | tr '[:upper:]' '[:lower:]')" = "false" ]; then
    _tc_state="off:disabled"
  else
    _tc_assignee="$(_talos_trim "$(cfg issues.assignee)")"
    _tc_lc="$(printf '%s' "$_tc_assignee" | tr '[:upper:]' '[:lower:]')"
    if [ -z "$_tc_assignee" ] || [ "$_tc_lc" = "none" ]; then
      _tc_state="off:assignee-none"
    else
      if [ "$_tc_lc" = "self" ]; then
        _tc_me="$(_talos_trim "$(cfg identity.name)")"
        if [ -z "$_tc_me" ]; then
          _tc_me="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" current-user 2>/dev/null)" || _tc_rc=$?
          _tc_me="$(printf '%s\n' "$_tc_me" | head -n 1)"
          [ "$_tc_rc" -ne 0 ] || [ -z "$_tc_me" ] || { TALOS_CURRENT_USER="$_tc_me"; export TALOS_CURRENT_USER; }
        fi
      else
        _tc_me="$_tc_assignee"
      fi
      if [ -n "$_tc_me" ]; then _tc_state="on:$_tc_me"
      elif [ "$_tc_rc" -eq 3 ]; then _tc_state="off:identity-refused"
      elif [ "$_tc_rc" -eq 4 ]; then _tc_state="off:identity-failed"
      else _tc_state="off:identity-unresolved"; fi
    fi
  fi
  TALOS_CLAIM_STATE="$_tc_state"
  if [ "$_tc_state" = "off:identity-failed" ]; then export -n TALOS_CLAIM_STATE
  else export TALOS_CLAIM_STATE; fi
}

# _talos_repo -> prints "owner/name": the `repo` or `vcs.repo` key, else the
# origin remote (_talos_remote_slug, pipeline-paths.sh). Shared by
# pipeline-hooks.sh and pipeline-eval.sh (#1014); nothing when none resolves.
_talos_repo() {
  local repo
  repo="$(cfg repo)"
  [ -n "$repo" ] || repo="$(cfg vcs.repo)"
  [ -n "$repo" ] || repo="$(_talos_remote_slug "$(git remote get-url origin 2>/dev/null)")"
  printf '%s' "$repo"
}
