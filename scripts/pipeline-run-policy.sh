#!/usr/bin/env bash
# Sourced by talos.sh run. A continuation is an exec of the same driver, not
# a new run in the same directory. Nothing in the policy needs a cleanup hook.
_run_policy_enter() {
  unset TALOS_RUN_STAGE
  if [ "$_fresh" -eq 0 ]; then
    [ "${TALOS_RUN_PID:-}" = "$$" ] && [ -n "${TALOS_RUN_POLICY:-}" ] && [ -n "${TALOS_RUN_SEAL:-}" ] \
      && [ -n "${TALOS_RUN_DRAFT:-}" ] && [ -n "${TALOS_RUN_QUEUE_CI:-}" ] || _talos_stop config-unreadable
    return
  fi
  [ -z "${TALOS_RUN_POLICY+x}${TALOS_RUN_SEAL+x}${TALOS_RUN_PROJECT+x}${TALOS_RUN_BASE_BLOB+x}" ] || _talos_stop config-unreadable
  unset TALOS_RUN_DRAFT TALOS_RUN_MODELS TALOS_RUN_QUEUE_CI TALOS_RUN_QUEUE_CI_NOTE
  case "${PIPELINE_CONFIG:-}" in '' | /*) ;; *) export PIPELINE_CONFIG="$PWD/$PIPELINE_CONFIG" ;; esac
  case "${TALOS_HOME:-}" in '' | /*) ;; *) export TALOS_HOME="$PWD/$TALOS_HOME" ;; esac
}

_run_policy_publish() {
  local mode="$1" base="$2" answer
  answer="$(bash "$SCRIPT_DIR/pipeline-config.sh" "$mode" "$base")" || {
    [ "$?" -ne 5 ] || _talos_stop "config-base-mismatch base=$base"
    _talos_stop config-unreadable
  }
  TALOS_RUN_SEAL="${answer%% *}" TALOS_RUN_POLICY="${answer#* }"
  [[ "$TALOS_RUN_SEAL" =~ ^[0-9a-f]{64}$ ]] && [ -n "$TALOS_RUN_POLICY" ] || _talos_stop config-unreadable
  export TALOS_RUN_POLICY TALOS_RUN_SEAL
}

_run_policy_start() {
  local base project
  if [ "$_fresh" -eq 1 ]; then
    base="$(_talos_base_branch)"
    _talos_run_base_config || _talos_stop "config-base-unfetchable base=$base"
    # Canonical without a base blob: bind the path chosen at startup, even
    # when absent. A docs worktree must not supply its own project layer.
    if [ -z "${TALOS_RUN_BASE_BLOB:-}" ]; then
      project="$(cfg_src project)"
      [ -n "$project" ] || [ -z "${PIPELINE_CONFIG:-}" ] || _talos_stop config-unreadable
      [ -n "$project" ] || project="$(git rev-parse --show-toplevel)/talos.pipeline.json"
      case "$project" in /*) ;; *) project="$PWD/$project" ;; esac
      export TALOS_RUN_PROJECT="$project"
    fi
    TALOS_RUN_PID="$$"
    [ -n "${TALOS_RUN_STARTED:-}" ] || TALOS_RUN_STARTED="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    PIPELINE_RUN_ID="${PIPELINE_RUN_ID:-${TALOS_RUN_PID}-${TALOS_RUN_STARTED//[^0-9A-Za-z]/}}"
    export TALOS_RUN_PID TALOS_RUN_STARTED PIPELINE_RUN_ID
    _run_policy_publish --pin-run "$base"
    _cfg_prime_memory || _talos_stop config-unreadable
    case "$_CFG_MEMORY" in
      *'.model_from'$'\t'*)
        TALOS_RUN_MODELS="$(bash "$SCRIPT_DIR/pipeline-agent.sh" --run-models $_TALOS_ROLES)" || _talos_stop model-resolve-failed
        export TALOS_RUN_MODELS ;;
    esac
    TALOS_RUN_DRAFT="$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" resolve 2>/dev/null)" || _talos_stop config-unreadable
    export TALOS_RUN_DRAFT
    TALOS_RUN_QUEUE_CI="$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" queue-ci 2>"$_CFG_CACHE_DIR/run-queue-ci.err")" || _talos_stop config-unreadable
    TALOS_RUN_QUEUE_CI_NOTE="$(sed -n 's/^note reason=queue-ci-protected base=\([A-Za-z0-9._\/-]*\)$/\1/p' "$_CFG_CACHE_DIR/run-queue-ci.err" | head -n 1)"
    export TALOS_RUN_QUEUE_CI TALOS_RUN_QUEUE_CI_NOTE
    _run_policy_publish --seal-run "$base"
  else
    _run_policy_check
  fi
  [ "$TALOS_RUN_DRAFT" = true ] && _RUN_DRAFT=1 || _RUN_DRAFT=0
  [ "$TALOS_RUN_QUEUE_CI" = candidate ] && _RUN_QCI=1 || _RUN_QCI=0
  local gate
  gate="$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" ready-gate 2>/dev/null)" || _talos_stop config-unreadable
  [ "$gate" = qa-local ] || [ "$_RUN_QCI" -eq 1 ] && _RUN_GATE=1 || _RUN_GATE=0
}

# Recheck outside the untrusted subprocess. Its exit status or files in
# scratch cannot attest to the settings the driver is about to act on.
_run_policy_check() {
  bash "$SCRIPT_DIR/pipeline-config.sh" --run-check </dev/null || _talos_stop config-unreadable
}
