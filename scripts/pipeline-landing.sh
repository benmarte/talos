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

# Read the shared, epic-label-qualified list while the forge still has the
# open issues. An unsupported, partial or malformed answer is not an empty list.
_landing_batch() {
  local members m
  members="$(TALOS_PASS_CACHE= _vcs batch-members "$1")" || return 1
  _LAND_IDS="$1"
  [ -n "$members" ] || return 0
  while IFS= read -r m; do
    [[ "$m" =~ ^[1-9][0-9]*$ && ",$_LAND_IDS," != *",$m,"* ]] || return 1
    _LAND_IDS="$_LAND_IDS,$m"
  done <<< "$members"
}

_landing_begin() {
  local scope tmp
  [ "${_LAND_IDS%%,*}" = "$2" ] || return 1
  [ ! -e "$_LAND_FILE" ] && [ ! -L "$_LAND_FILE" ] || return 1
  scope="$(_landing_scope)" || return 1
  tmp="$(mktemp "$_LAND_FILE.XXXXXX")" || return 1
  _LAND_KEY="$scope $1 $2 $3 ${4:--} ${5:--} $_LAND_IDS"
  if printf '%s %s -\n' "$_LAND_KEY" "$$" > "$tmp" && ln "$tmp" "$_LAND_FILE"; then
    rm -f "$tmp"
    return 0
  fi
  rm -f "$tmp"
  return 1
}

# Six-field records predate the membership snapshot. Never guess which issues
# disappeared on merge, or silently upgrade such a record to a solo landing.
_landing_read() {
  local extra m seen=,
  [ -f "$_LAND_FILE" ] && [ ! -L "$_LAND_FILE" ] || return 1
  { IFS= read -r _LAND_LINE && ! IFS= read -r extra && [ -z "$extra" ]; } < "$_LAND_FILE" || return 1
  read -r _LAND_SCOPE _LAND_PR _LAND_LEAD _LAND_HEAD _LAND_TREE _LAND_CI _LAND_IDS _LAND_PID _LAND_STEPS extra <<< "$_LAND_LINE"
  [[ "$_LAND_PR" =~ ^[1-9][0-9]*$ && "$_LAND_LEAD" =~ ^[1-9][0-9]*$ && "$_LAND_HEAD" =~ ^[a-f0-9]{40}$ ]] \
    && { [ "$_LAND_TREE" = - ] || [[ "$_LAND_TREE" =~ ^[a-f0-9]{40}$ ]]; } \
    && { [ "$_LAND_CI" = - ] || _talos_isnum "$_LAND_CI"; } || return 1
  if [ -z "$_LAND_IDS" ]; then
    _talos_warn landing-members-unknown "issue=$_LAND_LEAD"
    return 1
  fi
  [[ "$_LAND_IDS" =~ ^[1-9][0-9]*(,[1-9][0-9]*)*$ && "${_LAND_IDS%%,*}" = "$_LAND_LEAD" \
    && "$_LAND_PID" =~ ^[1-9][0-9]*$ && "$_LAND_STEPS" =~ ^-(,[1-9][0-9]*[.][a-z-]+)*$ && -z "$extra" ]] || return 1
  for m in ${_LAND_STEPS//,/ }; do
    [ "$m" != - ] || continue
    [[ ",$_LAND_IDS," = *",${m%%.*},"* ]] || return 1
    case "${m#*.}" in
      requeued|closed|closes|part-of|silent|siblings|retry|labelled|cleared|stage|board|removed|\
      board-first|board-second|board-last|stage-first|stage-second|stage-last|\
      cleared-first|cleared-second|cleared-last|labelled-first|labelled-second|labelled-last|\
      design|notice|merged-notice|closed-notice|merged-event|closed-event|spend) ;;
      *) return 1 ;;
    esac
  done
  for m in ${_LAND_IDS//,/ }; do
    [[ "$seen" != *",$m,"* ]] || return 1
    seen="$seen$m,"
  done
  _LAND_KEY="$_LAND_SCOPE $_LAND_PR $_LAND_LEAD $_LAND_HEAD $_LAND_TREE $_LAND_CI $_LAND_IDS"
}

_landing_has() { [[ "$_LAND_STEPS," = *",$1.$2,"* ]]; }

# The child doing the writes takes over the record under its parent's base
# lock. If the parent dies, a still-live child is not another run's leftover.
_landing_save() {
  local tmp token line next="$_LAND_KEY $$ $1"
  IFS= read -r token < "$_LAND_LOCK.lock.d/pid" && [ "$token" = "$TALOS_LANDING_LOCK" ] \
    && [ ! -L "$_LAND_FILE" ] && IFS= read -r line < "$_LAND_FILE" && [ "$line" = "$_LAND_LINE" ] || return 1
  tmp="$(mktemp "$_LAND_FILE.XXXXXX")" || return 1
  if printf '%s\n' "$next" > "$tmp" && mv -f "$tmp" "$_LAND_FILE"; then
    _LAND_LINE="$next"; _LAND_STEPS="$1"
    return 0
  fi
  rm -f "$tmp"
  return 1
}

_landing_mark() {
  _landing_has "$1" "$2" || _landing_save "$_LAND_STEPS,$1.$2" || {
    _talos_warn landing-write-failed "issue=$1"
    return 1
  }
}

# Only GitHub's complete open list proves closure by absence. Never treat an
# unreadable label set as proof that an open issue has not been requeued.
_landing_state() {
  local provider data
  provider="$(cfg vcs.provider)"
  case "$provider" in
    github|github-api)
      if [ -z "$_land_open" ]; then
        _talos_cap _vcs list-issues
        [ "$_RC" -eq 0 ] || return 1
        _land_open="$_OUT"
      fi
      data="$_land_open" ;;
    *)
      _talos_cap _vcs view-issue "$1"
      [ "$_RC" -eq 0 ] || return 1
      data="$_OUT" ;;
  esac
  _land_state="$(python3 -I -c '
import json, sys
data = json.load(sys.stdin)
if sys.argv[2] in ("github", "github-api"):
    if not isinstance(data, list) or any(type(i.get("number")) is not int or i["number"] <= 0 for i in data):
        sys.exit(1)
    matches = [i for i in data if i["number"] == int(sys.argv[1])]
    if not matches:
        print("closed")
        sys.exit()
    data, = matches
labels = data["labels"]
if not isinstance(labels, list):
    sys.exit(1)
names = [l.get("name") if isinstance(l, dict) else l for l in labels]
if not all(isinstance(n, str) and n for n in names):
    sys.exit(1)
print("ready" if "pipeline:ready" in names else "open")
' "$1" "$provider" <<< "$data" 2>/dev/null)"
}

# Phase one is a barrier across the recorded batch: no closes, board moves,
# syncs, worktree removals or sends until all required comments succeeded.
_landing_prepare_issue() {
  local n="$1" mode marker found
  _PM_ISSUE="$n"
  _landing_has "$n" requeued && return 0
  _landing_state "$n" || { _talos_warn issue-state-unverified "issue=$n"; return 1; }
  if [ "$_land_state" = ready ] || { [ "$_land_state" = open ] && _landing_has "$n" closed \
    && [ -n "$_land_open" ]; }; then
    _landing_mark "$n" requeued
    return $?
  fi
  [ "$_land_state" != closed ] || _landing_mark "$n" closed || return 1
  _talos_cap _vcs pr-closes-issue "$_LAND_PR" "$n"
  case "$_RC:$_OUT" in
    0:closes) mode=closes; marker=issue-closed ;;
    0:part-of) mode=part-of; marker=part-of ;;
    *) _talos_warn closing-unverified "issue=$n pr=$_LAND_PR"; return 1 ;;
  esac
  if { _landing_has "$n" closes || _landing_has "$n" part-of; } && ! _landing_has "$n" "$mode"; then
    _talos_warn closing-unverified "issue=$n pr=$_LAND_PR"; return 1
  fi
  _talos_issue_comments "$n"
  if [ "$_RC" -ne 0 ] || ! found="$(python3 -I -c "$_TALOS_COMMENT_PY"'
import json, sys
comments = json.load(sys.stdin)["comments"]
if not isinstance(comments, list) or not all(isinstance(c.get("body"), str) for c in comments):
    sys.exit(1)
trusted = set(sys.argv[3].splitlines())
if sys.argv[2] == "1" and any(sys.argv[1] in c["body"] and not login(c) for c in comments):
    sys.exit(1)
print(int(any(sys.argv[1] in c["body"] and (sys.argv[2] == "0" or login(c) in trusted) for c in comments)))
' "<!-- talos:$marker pr=$_LAND_PR -->" "$_TRUST_ON" "$_TRUST_SET" <<< "$_OUT" 2>/dev/null)"; then
    _talos_warn comments-unreadable "issue=$n"; return 1
  fi
  if _talos_cfg_is roles.designer true; then _land_comments[$i]="$_OUT"; fi
  if ! _landing_has "$n" "$mode"; then
    if [ "$found" = 1 ]; then
      # A lost comment response is indistinguishable from a previous send.
      _landing_mark "$n" silent || return 1
    elif [ -n "$(cfg comments.header)" ]; then
      _talos_merge_comment "$_LAND_PR" "$n" "$mode" || { _talos_warn comment-failed "issue=$n"; return 1; }
    fi
    _landing_mark "$n" "$mode" || return 1
  fi
}

# Reserve a best-effort board or label write before attempting it. A lost
# response consumes one try. Required reads, comments and closes never expire.
_landing_optional() {
  local n="$1" step="$2" try=first reason=close-label-failed
  if _landing_has "$n" "$step" || _landing_has "$n" "$step-last"; then return 0; fi
  if _landing_has "$n" "$step-second"; then try=last
  elif _landing_has "$n" "$step-first"; then try=second
  fi
  _landing_mark "$n" "$step-$try" || return 1
  case "$step" in
    labelled) _talos_run_capture close-label _vcs label-issue "$n" --add pipeline:merged ;;
    cleared) _talos_run_capture close-label _vcs label-issue "$n" --remove pipeline:merged ;;
    stage) _talos_stage_label - "$n"; reason=stage-label-failed ;;
    board)
      reason=board-failed
      _talos_run_capture board bash "$SCRIPT_DIR/pipeline-status.sh" "$n" "$3"
      case "$_OUT" in *talos:board-unverified*) _RC=1 ;; esac ;;
  esac
  if [ "$_RC" -eq 0 ]; then
    _landing_mark "$n" "$step"
  else
    [ "$step" = stage ] || _talos_warn "$reason" "issue=$n"
    if [ "$try" = last ]; then
      _talos_warn landing-retries-exhausted "issue=$n step=$step"
    else
      _talos_warn landing-retry "issue=$n step=$step"
    fi
  fi
}

_landing_complete_issue() {
  local n="$1" mode=part-of board="In progress"
  _PM_ISSUE="$n"
  _landing_has "$n" requeued && return 0
  if _landing_has "$n" closes; then
    mode=closes; board=Done
    # The comment barrier and sibling sync may have taken minutes. Recheck
    # before writing; never close a newly queued or reopened issue.
    local _land_open=""
    _landing_state "$n" || { _talos_warn issue-state-unverified "issue=$n"; return 1; }
    if [ "$_land_state" = ready ] || { [ "$_land_state" = open ] && [ -n "$_land_open" ] && _landing_has "$n" closed; }; then
      _landing_mark "$n" requeued
      return $?
    fi
    [ "$_land_state" != closed ] || _landing_mark "$n" closed || return 1
    if ! _landing_has "$n" closed; then
      _talos_run_capture close-issue _vcs close-issue "$n" --no-comment
      if [ "$_RC" -ne 0 ]; then
        _talos_warn close-failed "issue=$n"
        _landing_mark "$n" retry || return 1
        _landing_optional "$n" labelled
        return 1
      fi
      _landing_mark "$n" closed || return 1
    fi
    if _landing_has "$n" retry || _landing_has "$n" silent; then
      _landing_optional "$n" cleared || return 1
    fi
    if _talos_cfg_is board.stage_label true; then _landing_optional "$n" stage || return 1; fi
  fi
  # Azure close-issue already sets Done. Repeating it can reclose a reopen.
  if [ "$mode" != closes ] || [ "$(cfg vcs.provider)" != azure ]; then
    _landing_optional "$n" board "$board" || return 1
  fi
  if ! _landing_has "$n" removed; then
    _talos_merge_remove "$n" && _landing_mark "$n" removed || return 1
  fi
  if _talos_cfg_is roles.designer true && ! _landing_has "$n" design; then
    _landing_mark "$n" design || return 1
    _talos_design_built "$_LAND_PR" "$n" "${_land_comments[$i]}" design-comment-failed
  fi
  _landing_has "$n" silent || _talos_merge_messages "$_LAND_PR" "$n" "$mode" "$2" 0 journal
}

_landing_post_merge() {
  local n i=0 ready=1 _land_comments=() _land_open="" _land_state _TALOS_TRUST_SOFT=1 TALOS_PASS_CACHE=""
  _landing_init "$(_talos_base_branch)" && _landing_read && [ "$_LAND_KEY" = "${TALOS_LANDING_KEY:-}" ] \
    && [ "$_LAND_PR:$_LAND_LEAD" = "$1:$2" ] && [ "$_LAND_SCOPE" = "$(_landing_scope)" ] \
    && _landing_save "$_LAND_STEPS" || { _talos_warn landing-write-failed "issue=$2"; return 1; }
  _PM_ISSUE="$2"
  _talos_trust
  if [ "$_TRUST_ON" = 1 ] && [ -z "$_TRUST_SET" ]; then
    ready=0
  else
    for n in ${_LAND_IDS//,/ }; do
      _landing_prepare_issue "$n" || { ready=0; break; }
      i=$((i + 1))
    done
  fi
  if [ "$ready" = 1 ] && ! _landing_has "$2" requeued && ! _landing_has "$2" siblings; then
    _PM_ISSUE="$2"
    if _landing_mark "$2" siblings; then _talos_siblings "$2" "$1"; else ready=0; fi
  fi
  i=0
  for n in ${_LAND_IDS//,/ }; do
    if _landing_has "$n" requeued; then
      _talos_emit checkout kept
    elif _talos_merge_checkout "$n" "$_LAND_HEAD" && [ "$ready" = 1 ]; then
      _landing_complete_issue "$n" "$4"
    fi
    i=$((i + 1))
  done
}

# A merged PR is identified by the provider's merge commit, not whatever the
# branch happens to point to now. A later fast-forward is harmless for healing.
# With a reviewed head and no tested tree, the landed tree must be the one that
# merging exactly that head produces: ancestry alone would accept later commits.
_landing_verify() {
  local pr="$1" tree="$2" base="$3" head="${4:-}" sha tip actual
  [[ "$pr" =~ ^[1-9][0-9]*$ ]] && { [ "$tree" = - ] || [[ "$tree" =~ ^[a-f0-9]{40}$ ]]; } || return 1
  git check-ref-format "refs/heads/$base" >/dev/null || return 1
  sha="$(TALOS_PASS_CACHE= bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-merge-commit "$pr")" || return 1
  [[ "$sha" =~ ^[a-f0-9]{40}$ ]] || return 1
  tip="refs/remotes/origin/$base"
  GIT_TERMINAL_PROMPT=0 git fetch -q --no-tags origin "+refs/heads/$base:$tip" || return 1
  git --no-replace-objects merge-base --is-ancestor "$sha" "$tip" || return 1
  if [ "$tree" = - ]; then
    [ -n "$head" ] || return 0
    tree="$(git --no-replace-objects merge-tree --write-tree "$sha^1" "$head" 2>/dev/null)" || return 1
  fi
  actual="$(git --no-replace-objects rev-parse --verify "$sha^{tree}")" && [ "$actual" = "$tree" ]
}

# post-merge deliberately exits zero on several recoverable failures. Do not
# release the only recovery record until all reported checkouts and writes
# succeeded, including batch members. Display and notification warnings alone
# must not hold up a landing.
_landing_finish() {
  local line checked=0 pending="" key="$_LAND_KEY" commas="${_LAND_IDS//[0-9]/}"
  [ "$1" -eq 0 ] || pending=1
  while IFS= read -r line; do
    case "$line" in
      checkout=returned|checkout=kept|checkout=synced) checked=$((checked + 1)) ;;
      checkout=*) pending=1 ;;
      "warn reason="*)
        _talos_emit warn "${line#warn }"
        line="${line#warn reason=}"
        case "${line%% *}" in
          trust-unverified|comments-unreadable|comment-failed|close-failed|landing-retry|\
          closing-unverified|issue-state-unverified|worktree-remove-failed|batch-members-unreadable|\
          landing-write-failed) pending=1 ;;
        esac ;;
    esac
  done <<< "$2"
  [ "$checked" -eq "$((${#commas} + 1))" ] && [ -z "$pending" ] \
    && _landing_read && [ "$_LAND_KEY" = "$key" ] && rm -f "$_LAND_FILE"
}

# What the provider says became of the recorded merge: 0 it landed, 3 it did not
# and no longer can, 1 anything else. The head is read before the state: once it
# has moved, the write bound to the recorded head is refused, so a later `open`
# also rules out a landing between the two reads. An open PR still at that head
# proves nothing (the write may be in flight), nor does a state that contradicts
# bookkeeping already started for a confirmed merge.
_landing_outcome() {
  local base live state
  base="$(_talos_base_branch)"
  live="$(TALOS_PASS_CACHE= _vcs pr-head "$_LAND_PR")" && [[ "$live" =~ ^[a-f0-9]{40}$ ]] || return 1
  if [ "$live" = "$_LAND_HEAD" ] && _landing_verify "$_LAND_PR" "$_LAND_TREE" "$base"; then return 0; fi
  state="$(TALOS_PASS_CACHE= _vcs pr-state "$_LAND_PR")" || return 1
  if [ "$state" = merged ] && [ "$live" != "$_LAND_HEAD" ]; then
    _landing_verify "$_LAND_PR" "$_LAND_TREE" "$base" "$_LAND_HEAD"
    return $?
  fi
  [ "$_LAND_STEPS" = - ] || return 1
  if [ "$state" = closed ] || { [ "$state" = open ] && [ "$live" != "$_LAND_HEAD" ]; }; then return 3; fi
  return 1
}

# _landing_resume <record line> <other>: with <other> set, the run is not for
# these issues. It may retire a dead record, never do their bookkeeping.
_landing_resume() {
  local live result args rc=0
  _landing_read && [ "$_LAND_LINE" = "$1" ] || return 1
  live="$(_landing_scope)" && [ "$_LAND_SCOPE" = "$live" ] || return 1
  _landing_outcome || rc=$?
  if [ "$rc" -eq 3 ]; then
    _landing_read && [ "$_LAND_LINE" = "$1" ] && rm -f "$_LAND_FILE" || return 1
    echo "talos: landing retired pr=$_LAND_PR issue=$_LAND_LEAD why=not-merged" >&2
    return 0
  fi
  [ "$rc" -eq 0 ] || { _talos_warn landing-unverified "pr=$_LAND_PR"; return 1; }
  [ -z "$2" ] || return 1
  args=(post-merge "$_LAND_PR" "$_LAND_LEAD" --heal)
  [ "$_LAND_CI" = - ] || args+=(--ci-runs "$_LAND_CI")
  result="$(TALOS_LANDING_LOCK="$_LOCK_ACQUIRED_TOKEN" TALOS_LANDING_KEY="$_LAND_KEY" \
    bash "$SCRIPT_DIR/talos.sh" "${args[@]}" </dev/null)"
  rc=$?
  grep '^saved_work=' <<< "$result" >&2 || :
  _landing_finish "$rc" "$result" || return 1
  _talos_emit recovered "pr=$_LAND_PR issue=$_LAND_LEAD"
  _LAND_RECOVERED="$_LAND_PR"
}

# _landing_unrelated <issue>: a readable record that does not name this target.
# The run can work on it; _landing_begin still refuses a second landing, so
# nothing merges until the record is settled.
_landing_unrelated() {
  [[ "$1" =~ ^[1-9][0-9]*$ ]] && _landing_read && [[ ",$_LAND_IDS," != *",$1,"* ]] || return 1
  echo "talos: landing pending pr=$_LAND_PR issue=$_LAND_LEAD; issue $1 can go on but not merge" >&2
}

_landing_recover() {
  local other=""
  [ -e "$_LAND_FILE" ] || [ -L "$_LAND_FILE" ] || return 0
  _landing_read || return 1
  [ -z "${1:-}" ] || [[ ",$_LAND_IDS," = *",$1,"* ]] || other=1
  _landing_settle "$other" || _landing_unrelated "${1:-}"
}

# Proof of an ordinary landing in progress: another live process owns the base
# lock, and the record, when there is one, can be read. Anything less is no
# reason to wait: the caller stops.
_landing_held() {
  local holder=""
  IFS= read -r holder 2>/dev/null < "$_LAND_LOCK.lock.d/pid" || return 1
  [[ "$holder" =~ ^([1-9][0-9]*):. ]] || return 1
  holder="${BASH_REMATCH[1]}"
  [ "$holder" != "$$" ] && kill -0 "$holder" 2>/dev/null || return 1
  if [ -e "$_LAND_FILE" ] || [ -L "$_LAND_FILE" ]; then _landing_read; fi
}

# _landing_lock <the run's --issue or empty> [<pr> <issue>]: take the base lock at
# the start of an image or, with a PR, right before its merge. 0: held. 1 (start
# only): not held, and this run can go on without it. A targeted run never waits
# here. An untargeted one ends on `action=wait reason=landing-busy`, as nothing of
# its own was sent; under --wait-retry it first sleeps five times, from 30 s
# doubling, and a stop request ends each sleep. A merge that waited is gated again
# in a new image, never sent on the old answer, and its pass is counted, so
# --max-iterations bounds the repeats. Uses the run's _iter and _max.
_landing_lock() {
  local miss=0 try=0
  until _lock_acquire "$_LAND_LOCK" "$miss" 2>/dev/null; do
    if [ -n "$1" ]; then
      if [ -z "${2:-}" ] && _landing_unrelated "$1"; then return 1; fi
      _talos_stop "merge-failed recovery=busy"
    fi
    if [ -z "${2:-}" ]; then
      [ -e "$_LAND_FILE" ] || [ -L "$_LAND_FILE" ] || return 1   # settled meanwhile
    fi
    if ! _landing_held; then
      # The lock can change hands between the two reads: look once more.
      [ "$miss" -eq 0 ] || _talos_stop "merge-failed recovery=busy"
      miss=1
      continue
    fi
    miss=0
    if [ "${_RUN_ON_WAIT:-}" != retry ] || [ "$try" -eq 5 ]; then
      _talos_emit stop "action=wait reason=landing-busy${2:+ pr=$2 issue=$3}"
      _talos_end
    fi
    if [ "$try" -eq 0 ] && [ -n "${2:-}" ]; then
      _talos_lease release-own "$3" >/dev/null 2>&1 || _talos_warn lease-release-failed "issue=$3"
    fi
    try=$((try + 1))
    _talos_run_read_wait landing-busy "$try" "${3:-}"
  done
  if [ -n "${2:-}" ] && [ "$try" -gt 0 ]; then
    _lock_release "$_LAND_LOCK"
    _talos_run_continue "$_max" "$_iter"
  fi
}

_landing_settle() {
  local m held="" rc=0
  [ "$_LAND_PID" = "$$" ] || [ "$_LAND_PID" = "${TALOS_RUN_PID:-}" ] || ! _talos_lease_pid_live "$_LAND_PID" || return 1
  # pipeline-lock tracks one token per process. Isolate the ledger lock so
  # acquiring a lease cannot overwrite the queue lock's ownership token.
  for m in ${_LAND_IDS//,/ }; do
    ( _talos_lease acquire "$m" ) >/dev/null
    rc=$?
    [ "$rc" -ne 0 ] || held="$held $m"
    # A lease this run already had is good, and stays held: after a retired
    # record the run goes on with the issue.
    if [ "$rc" -eq 1 ]; then
      _talos_lease check "$m" >/dev/null
      rc=$?
      [ "$rc" -ne 0 ] || [ -n "$_LS_BEST" ] || rc=1
    fi
    if [ "$rc" -ne 0 ]; then
      [ "$rc" -eq 1 ] || _talos_warn lease-unavailable "issue=$m"
      break
    fi
  done
  if [ "$rc" -eq 0 ]; then _landing_resume "$_LAND_LINE" "$1"; rc=$?; fi
  for m in $held; do
    ( _talos_lease release-own "$m" ) >/dev/null || _talos_warn lease-release-failed "issue=$m"
  done
  return "$rc"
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
