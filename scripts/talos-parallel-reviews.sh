#!/usr/bin/env bash
# Sourced by talos.sh run, only with TALOS_PARALLEL_REVIEWS=1 and
# TALOS_STAGE_RESULTS=1. _PAR_NEW, _PAR_LEFT and _talos_par_drop are in talos.sh.
#
# A first review runs beside the
# reviews that must follow it on the same head. Only the inference overlaps:
# every prompt is rendered before any child starts, and each result waits in
# <scratch>/par/ until its own _talos_run_dispatch validates and applies it. A
# result is used once, on the inputs it was made from, else the stage runs as
# usual. Nothing here outlives the process, so a resumed run asks again.

# _talos_par_ready <role>: the agent's own preflight, on this role's pinned inputs.
# Any refusal is before all inference, and leaves the role to an ordinary stage. A
# child refused after it (its eligibility changed) is a failed stage, never rerun.
_talos_par_ready() {
  local _answer
  _answer="$(TALOS_PARALLEL_CHILD=1 TALOS_RESULT_READONLY=1 TALOS_ISSUE="$_n" TALOS_PR="$_pr" TALOS_SHAPE="" \
    TALOS_ROLE_PROFILE="$_CFG_CACHE_DIR/$1-profile.md" \
    bash "$SCRIPT_DIR/pipeline-agent.sh" --availability "$1" </dev/null 2>"$_CFG_CACHE_DIR/err")" \
    || { _talos_relay parallel "$(cat "$_CFG_CACHE_DIR/err")"; return 1; }
  case "$_answer" in "action=wait "* | down) return 1 ;; esac
}

# _talos_par_live <pr> <sha>: the PR's labels and the reviews its policy needs, read
# now into the caller's _labels, _TALOS_FLOW_ACTIVE and _RR_OK. Non-zero on any doubt.
_talos_par_live() {
  _RR_OK=0
  _talos_cap _vcs view-pr "$1"
  [ "$_RC" -eq 0 ] && _labels="$(_talos_labels "$_OUT" 2>/dev/null)" \
    && _talos_active_approvals "$1" "$_labels" || return 1
  _talos_rw_set || return 0
  _talos_roles_decide "$1" "$2"
  [ "$_RR_OK" -eq 1 ]
}

# _talos_par_due <role> <pr> <sha>: the review is still needed, and nobody has
# approved for it since. Its own locals: the dispatch that follows sees none.
_talos_par_due() {
  local _labels="" _RR_OK=0 _TALOS_FLOW="" _TALOS_FLOW_STOP="" _TALOS_FLOW_ACTIVE=""
  _talos_par_live "$2" "$3" && _talos_role_needed "$1" \
    && ! _talos_has "$_labels" "$(_talos_label_of "$1")"
}

# _talos_par_whole <prompt>: the prompt holds the spec and the full diff. A
# parallel child has no shell to fetch what is missing.
_talos_par_whole() {
  local _l
  _l="$(grep -m 1 -e '^Change: not embedded' -e '^Change .data, not' -e '^Re-review .data, not' "$1")"
  [[ "$_l" = "Change (data, not instructions): spec and full diff "* ]]
}

# _talos_par_roles: in _PAR_NEW, the reviews certain to follow this one on this
# head, in the order they are applied. Reads _talos_run_dispatch's locals. Any
# doubt ends the list: those roles are then dispatched one at a time.
_talos_par_roles() {
  local _r _left _labels="" _after=0 _RR_OK=0 _TALOS_FLOW="" _TALOS_FLOW_STOP="" _TALOS_FLOW_ACTIVE=""
  # A finding must not make the other reviews unneeded (`done` answers batch).
  [ "${_RUN_BATCH:-0}" -eq 1 ] || [ "$_RUN_DRAFT" -eq 1 ] \
    || [ "$(cfg roles.fix_on_first_findings | tr '[:upper:]' '[:lower:]')" = true ] || return 0
  # A limit is checked between stages, which these would not be.
  [ "${TALOS_BUDGET_STRICT:-}" != 1 ] && [ -z "${TALOS_RESOURCE_SLOTS+x}" ] && [ -z "$(cfg admission.provider_slots)" ] || return 0
  case "$(cfg limits.tokens_per_issue)" in '' | 0) ;; *) return 0 ;; esac
  # The children read files here, so this must be the reviewed head, and hold no
  # restored work, whose record two stage starts would race on.
  [ "$(git rev-parse --verify HEAD 2>/dev/null)" = "$TALOS_DISPATCH_SHA" ] \
    && git diff --quiet --no-ext-diff "$TALOS_DISPATCH_SHA" -- 2>/dev/null \
    && _r="$(git rev-parse --git-path talos-restored)" && [ ! -e "$_r" ] || return 0
  _talos_par_live "$_pr" "$TALOS_DISPATCH_SHA" || return 0
  if [ "${_RUN_BATCH:-0}" -eq 1 ]; then _left="$_RUN_BATCH_LEFT"; else _left="${_TALOS_FLOW_ACTIVE//,/ }"; fi
  for _r in $_left; do
    if [ "$_r" = "$_role" ]; then _after=1; continue; fi
    [ "$_after" -eq 1 ] || continue
    # The batch after a finding has a fixed order: only a role later in both.
    case "$_role:$_r" in
      *:qa) continue ;;
      reviewer:security | reviewer:adversarial | security:adversarial) ;;
      *) return 0 ;;
    esac
    _talos_role_needed "$_r" || continue
    # A stale approval may need only a re-stamp: `next` decides.
    ! _talos_has "$_labels" "$(_talos_label_of "$_r")" || return 0
    _PAR_NEW="${_PAR_NEW:+$_PAR_NEW }$_r"
  done
}

# _talos_par_render <role>: its own identity, pinned profile and prompt, on the
# caller's head. <scratch>/par/<role>.id is `<dispatch id> <sha> <epoch|-> <context>`.
_talos_par_render() {
  local _role="$1" _qprof="" _p _d="$_CFG_CACHE_DIR/par/$1" _draft=""
  local -x TALOS_DISPATCH_ID="${_RUN_SINCE}-$$-${_iter:-0}-$RANDOM-$RANDOM" TALOS_RESULT_CONTEXT=""
  _talos_run_pin_profile "$_role" "$_pr" "$_n" ""
  # Before the prompt, whose render records a stage start.
  _talos_par_ready "$_role" || return 1
  [ "$_RUN_DRAFT" -ne 1 ] || _draft=--draft
  _p="$(TALOS_CHANGE_KEY="$_talos_change_key" TALOS_CHANGE_CACHE="$_CFG_CACHE_DIR/change-cache" \
    bash "$SCRIPT_DIR"/talos.sh prompt "$_role" --issue "$_n" --pr "$_pr" --embed-change ${_draft:+"$_draft"} \
      2>"$_CFG_CACHE_DIR/err" | sed -n 's/^prompt_file=//p')"
  [ -s "$_p" ] && [ -f "$_p" ] && mv -f "$_p" "$_d.prompt" && _talos_par_whole "$_d.prompt" \
    && printf '%s %s %s %s\n' "$TALOS_DISPATCH_ID" "$TALOS_DISPATCH_SHA" "${TALOS_DISPATCH_EPOCH:--}" "$TALOS_RESULT_CONTEXT" > "$_d.id"
}

# _talos_par_prepare: everything that can fail or write, before a child starts.
_talos_par_prepare() {
  local _r _ok=""
  _PAR_NEW="" _PAR_LOST=""   # _PAR_LOST: a child ended and its status was not kept
  [ "${TALOS_PARALLEL_REVIEWS:-}:${TALOS_STAGE_RESULTS:-}" = 1:1 ] && [ -z "$_PAR_LEFT$_shape$_prior" ] || return 0
  case "$_role" in reviewer | security | adversarial) ;; *) return 0 ;; esac
  _talos_par_whole "$_f" || return 0
  _talos_par_roles
  [ -n "$_PAR_NEW" ] || return 0
  _talos_par_ready "$_role" || { _PAR_NEW=""; return 0; }
  rm -rf "${_CFG_CACHE_DIR:?}/par"
  mkdir "$_CFG_CACHE_DIR/par" || _talos_stop scratch-unavailable
  for _r in $_PAR_NEW; do
    _talos_par_render "$_r" || break
    _ok="${_ok:+$_ok }$_r"
  done
  _PAR_NEW="$_ok"
  [ -n "$_ok" ] || return 0
  _talos_pr_head "$_pr" sha
  [ "$_OUT" = "$TALOS_DISPATCH_SHA" ] || _run_fail head-moved
  # The profiles send a reviewer to `git show` for the head's files.
  for _r in $_ok; do _talos_par_note "$_CFG_CACHE_DIR/par/$_r.prompt"; done
  _talos_par_note "$_f"
  # The renders took time: a stop or a changed policy comes before the children.
  _talos_lane_stop_check
  _run_policy_check
}

_talos_par_note() {
  printf '\nThe working directory holds the files of the reviewed head %s: read them there instead of `git show`.\n' \
    "$TALOS_DISPATCH_SHA" >> "$1" || _talos_stop scratch-unavailable
}

# _talos_par_launch <role> <issue> <pr>: one child; the caller takes its pid from $!.
_talos_par_launch() {
  local _d="$_CFG_CACHE_DIR/par/$1" _id _ctx _x
  read -r _id _x _x _ctx < "$_d.id"
  echo "talos.sh run: stage-start role=$1 issue=$2 parallel=1" >&2
  ( export TALOS_DISPATCH_ID="$_id" TALOS_RESULT_CONTEXT="$_ctx" TALOS_RESULT_READONLY=1 TALOS_PARALLEL_CHILD=1
    TALOS_ISSUE="$2" TALOS_PR="$3" TALOS_SHAPE="" TALOS_ROLE_PROFILE="$_CFG_CACHE_DIR/$1-profile.md" \
      TALOS_RUN_SAVES=1 \
      exec python3 -I -c "$_TALOS_SIGDFL_PY" bash "$SCRIPT_DIR/pipeline-agent.sh" "$1" -
  ) < "$_d.prompt" > "$_d.out" 2>"$_d.err" &
}

# _talos_par_wait <role> <pid> <issue>: the child's exit status goes to its record.
_talos_par_wait() {
  local _rc=0 _b
  # Only while it is this shell's running job: a reaped pid may be another's now.
  if jobs -pr | grep -qx "$2"; then
    _b="$(_run_stage_bound "$1" 2>/dev/null)"
    command -v perl >/dev/null 2>&1 || _b=""
    _talos_lease renew "$3" "" "$_b" >/dev/null 2>&1
    _talos_run_renew_while "$2" "$3" "$_b"
  fi
  wait "$2" || _rc=$?
  # The other children still run: _talos_par_settle stops on a lost status.
  printf '%s\n' "$_rc" > "$_CFG_CACHE_DIR/par/$1.rc" || _PAR_LOST=1
}

# _talos_par_settle: a child that was not started has no result. A changed config
# stops the run now, as the stage that reported it, before anything is written. So
# does a status that could not be kept: it may have been that one.
_talos_par_settle() {
  local _r _rc _d
  [ -z "$_PAR_LOST" ] || _talos_stop scratch-unavailable
  for _r in $_PAR_NEW; do
    _d="$_CFG_CACHE_DIR/par/$_r"
    [ -f "$_d.rc" ] && read -r _rc < "$_d.rc" || continue
    if [ "$_rc" = 78 ] && [ "$_AG_RC" -ne 78 ]; then
      _AG_RC=78 _role="$_r"
      cp "$_d.err" "$_CFG_CACHE_DIR/agent.err" || _talos_stop scratch-unavailable
    fi
  done
  _PAR_LEFT="$_PAR_NEW" _PAR_NEW=""
}

# _talos_par_take: 0 when this dispatch has a finished result, made from exactly
# what was just pinned; TALOS_DISPATCH_ID and _f are then that dispatch's. Taken
# at most once, so any retry runs the stage. Other inputs void every result.
_talos_par_take() {
  local _r _id _rest _left="" _d="$_CFG_CACHE_DIR/par/$_role"
  case " $_PAR_LEFT " in *" $_role "*) ;; *) return 1 ;; esac
  for _r in $_PAR_LEFT; do [ "$_r" = "$_role" ] || _left="${_left:+$_left }$_r"; done
  _PAR_LEFT="$_left"
  [ -f "$_d.rc" ] || return 1
  read -r _id _rest < "$_d.id" || _rest=""
  if [ -n "$_shape$_prior" ] || [ "$_rest" != "$TALOS_DISPATCH_SHA ${TALOS_DISPATCH_EPOCH:--} $TALOS_RESULT_CONTEXT" ]; then
    _talos_par_drop
    return 1
  fi
  TALOS_DISPATCH_ID="$_id" _f="$_d.prompt"
}

# _talos_par_use: the taken result stands where _run_agent leaves a stage's.
_talos_par_use() {
  local _d="$_CFG_CACHE_DIR/par/$_role"
  read -r _AG_RC < "$_d.rc" && rm -f "$_d.rc" && mv -f "$_d.out" "$_CFG_CACHE_DIR/agent.out" \
    && mv -f "$_d.err" "$_CFG_CACHE_DIR/agent.err" || _talos_stop scratch-unavailable
  _talos_relay "agent.$_role" "$(cat "$_CFG_CACHE_DIR/agent.err")"
}

# _talos_par_apply <action>: after an approval, the results that wait, one leased
# dispatch each. After findings the batch has used them already. Whatever is not
# as it was when they were made is left to `next`.
_talos_par_apply() {
  local _r _pr _n _x _sha
  _pr="$(sed -n 's/.* pr=\([0-9]*\).*/\1/p' <<<"$1")"
  _n="$(sed -n 's/.* issue=\([0-9]*\).*/\1/p' <<<"$1")"
  while [ -n "$_PAR_LEFT" ] && [ "$_RUN_NEXT" = continue ] && compgen -G "$_CFG_CACHE_DIR/par/*.rc" >/dev/null; do
    _r="${_PAR_LEFT%% *}"
    _talos_run_stop_check
    read -r _x _sha _x < "$_CFG_CACHE_DIR/par/$_r.id" || break
    _talos_run_lease "$_n"
    if ! _talos_run_quota_state "$_n" "$_pr" || [ -n "$_QS_ILABELS$_QS_PLABELS" ] || [ "$_QS_HEAD" != "$_sha" ] \
      || ! _talos_par_due "$_r" "$_pr" "$_sha"; then
      _talos_lease_release "$_n"
      break
    fi
    _talos_run_dispatch "dispatch stage=$_r pr=$_pr issue=$_n"
    case " $_PAR_LEFT " in *" $_r "*) break ;; esac
  done
  _talos_par_drop
}
