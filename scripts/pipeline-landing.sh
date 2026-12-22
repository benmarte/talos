#!/usr/bin/env bash
# Sourced by the driver. One pending landing per base under the queue lock.
# Journal intent before the provider call, not after an acknowledgement which
# can be lost. A retry reconciles bookkeeping, never replays merge-pr.
_landing_init() {
  local base="$1" state
  state="$(_talos_state_dir)" || return 1
  _LAND_LOCK="${state%/talos}/talos-queue-${base//[!A-Za-z0-9._-]/_}"
  _LAND_FILE="$state/landing-${base//[!A-Za-z0-9._-]/_}"
}

_landing_scope() {
  local origin provider org project defaults
  origin="$(git remote get-url origin 2>/dev/null)" || return 1
  provider="$(cfg vcs.provider)"
  set -- "$origin" "$(_talos_base_branch)" "$provider" "$(cfg vcs.repo)" "$(cfg vcs.tracker)" "$(cfg vcs.review)"
  if [ "$provider" = azure ]; then
    # Match the Azure adapter's REST target, including CLI defaults.
    org="$(cfg vcs.azure.org_url)"
    project="$(cfg vcs.azure.project)"
    if [ -z "$org" ] || [ -z "$project" ]; then
      defaults="$(az devops configure --list 2>/dev/null)" || return 1
      [ -n "$org" ] || org="$(awk -F'= *' '/^organization/{print $2}' <<< "$defaults" | tr -d '[:space:]')"
      [ -n "$project" ] || project="$(sed -n '/^project[[:space:]]*=/{s/^[^=]*=[[:space:]]*//;s/[[:space:]]*$//;p;}' <<< "$defaults")"
    fi
    org="${org%/}"
    [ -n "$org" ] && [ -n "$project" ] || return 1
    set -- "$@" "$org" "$project"
  fi
  printf '%s\0' "$@" | git hash-object --stdin
}

_landing_begin() {
  local scope tmp
  [ ! -e "$_LAND_FILE" ] && [ ! -L "$_LAND_FILE" ] || return 1
  scope="$(_landing_scope)" || return 1
  tmp="$(mktemp "$_LAND_FILE.XXXXXX")" || return 1
  if printf '%s %s %s %s %s %s\n' "$scope" "$1" "$2" "$3" "${4:--}" "${5:--}" > "$tmp" && ln "$tmp" "$_LAND_FILE"; then
    rm -f "$tmp"
    return 0
  fi
  rm -f "$tmp"
  return 1
}

# A merged PR is identified by the provider's merge commit, not whatever the
# branch happens to point to now. A later fast-forward is harmless for healing.
_landing_verify() {
  local pr="$1" tree="$2" base="$3" sha tip actual
  [[ "$pr" =~ ^[1-9][0-9]*$ ]] && { [ "$tree" = - ] || [[ "$tree" =~ ^[a-f0-9]{40}$ ]]; } || return 1
  git check-ref-format "refs/heads/$base" >/dev/null || return 1
  sha="$(TALOS_PASS_CACHE= bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-merge-commit "$pr")" || return 1
  [[ "$sha" =~ ^[a-f0-9]{40}$ ]] || return 1
  tip="refs/remotes/origin/$base"
  GIT_TERMINAL_PROMPT=0 git fetch -q --no-tags origin "+refs/heads/$base:$tip" || return 1
  git --no-replace-objects merge-base --is-ancestor "$sha" "$tip" || return 1
  [ "$tree" != - ] || return 0
  actual="$(git --no-replace-objects rev-parse --verify "$sha^{tree}")" && [ "$actual" = "$tree" ]
}

# post-merge deliberately exits zero on several recoverable failures. Do not
# release the only recovery record until all reported checkouts and writes
# succeeded, including batch members. Display and notification warnings alone
# must not hold up a landing.
_landing_finish() {
  local line ok=""
  [ "$1" -eq 0 ] || return 1
  while IFS= read -r line; do
    case "$line" in
      checkout=returned|checkout=kept|checkout=synced) ok=1 ;;
      checkout=*) return 1 ;;
      "warn reason="*)
        line="${line#warn reason=}"
        case "${line%% *}" in
          trust-unverified|comments-unreadable|comment-failed|close-failed|board-failed|\
          closing-unverified|issue-state-unverified|worktree-remove-failed|batch-members-unreadable) return 1 ;;
        esac ;;
    esac
  done <<< "$2"
  [ "$ok" = 1 ] && rm -f "$_LAND_FILE"
}

_landing_recover() {
  local scope pr issue head tree ci extra live result args
  [ -e "$_LAND_FILE" ] || [ -L "$_LAND_FILE" ] || return 0
  [ -f "$_LAND_FILE" ] && [ ! -L "$_LAND_FILE" ] || return 1
  read -r scope pr issue head tree ci extra < "$_LAND_FILE" || return 1
  [[ "$pr" =~ ^[1-9][0-9]*$ && "$issue" =~ ^[1-9][0-9]*$ && "$head" =~ ^[a-f0-9]{40}$ ]] \
    && [ -z "$extra" ] && { [ "$ci" = - ] || _talos_isnum "$ci"; } || return 1
  [ -z "${1:-}" ] || [ "$1" = "$issue" ] || return 1
  live="$(_landing_scope)" && [ "$scope" = "$live" ] || return 1
  live="$(TALOS_PASS_CACHE= _vcs pr-head "$pr")" && [ "$live" = "$head" ] || return 1
  _landing_verify "$pr" "$tree" "$(_talos_base_branch)" || return 1
  args=(post-merge "$pr" "$issue" --heal)
  [ "$ci" = - ] || args+=(--ci-runs "$ci")
  result="$(TALOS_LANDING_RECOVERY=1 bash "$SCRIPT_DIR/talos.sh" "${args[@]}" </dev/null)" || return 1
  _landing_finish 0 "$result" || { printf '%s\n' "$result" >&2; return 1; }
  _talos_emit recovered "pr=$pr issue=$issue"
  _LAND_RECOVERED="$pr"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -u
  [ "$#" -eq 3 ] && [ "$1" = verify ] && [[ "$3" =~ ^[0-9a-f]{40}$ ]] || exit 2
  SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)" || exit 1
  base="$(bash "$SCRIPT_DIR/pipeline-config.sh" base_branch)" || exit 1
  [ -n "$base" ] || base="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|^refs/remotes/origin/||')"
  _landing_verify "$2" "$3" "${base:-main}" || {
    echo "pipeline-landing: merged tree or target could not be verified; do not repeat the merge" >&2
    exit 1
  }
fi
