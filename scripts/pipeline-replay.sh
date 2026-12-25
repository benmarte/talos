#!/usr/bin/env bash
# Sourced only by the run driver.
# ── run: a Claude usage limit (#1681) ────────────────────────────────────────
# What the stopped stage leaves unfinished goes out of the checkout first, to a
# private local ref (`pipeline-worktree.sh save`): whatever runs next, here or in
# another lane, sees only what the PR holds. The stage that owns it gets it back
# right before its next prompt (_talos_run_restore), from any run. Under
# --wait-retry the run then sleeps in its own process and execs itself once. The
# new image replays a developer stage or a review batch from the resume record
# while the state it was made from still holds; any other stage is asked for
# again through `next`. State that cannot be read is never an answer: it is asked
# again, then the run stops quota-resume-unread.
_RUN_QN=0            # consecutive waits on a reset that could not be read
_TALOS_KEEP_LEASE="" # set for the exec of a replay: the lease crosses it
_RUN_BATCH_FIRST="" _RUN_BATCH_SUM="" _RUN_BATCH_LEFT=""  # the review batch being run
_RUN_BACK=""         # `<issue> <role> <dir>`: what <dir> holds unfinished is saved if the run ends
_RUN_UNSUPPORTED=""  # set when a save answers state=unsupported: the work stayed
_RUN_SAVED=""        # the commit of the last save that moved work
_RUN_SAVED_ISSUE=""  # and the issue it was saved for

# _talos_run_unsaved <issue> <dir>: the end of a run whose checkout holds work
# that could not be taken out of it or put back whole.
_talos_run_unsaved() {
  _talos_emit stop "reason=work-unsaved issue=$1 path=$(cd "$2" && git rev-parse --show-toplevel)"
  _talos_end 1
}

# _talos_run_save <issue> <role> <dir>: the unfinished work in <dir> goes to its
# ref. 1: it could not, and the checkout is as it was. A checkout the save does
# not cover keeps the work too: 0, one line says why, _RUN_UNSUPPORTED is set.
_talos_run_save() {
  local _o _rc=0
  _o="$(cd "$3" && TALOS_RUN_STAGE="$(pwd -P)" bash "$SCRIPT_DIR/pipeline-worktree.sh" save "$1" "$2" 2>"$_CFG_CACHE_DIR/err" < /dev/null)" || _rc=$?
  _talos_relay save "$(cat "$_CFG_CACHE_DIR/err" 2>/dev/null)"
  grep '^talos:saved-work state=saved ' <<<"$_o" >&2 || :
  case "$_o" in "talos:saved-work state=saved "*) _RUN_SAVED="${_o##* commit=}" _RUN_SAVED_ISSUE="$1" ;; esac
  case "$_o" in "talos:saved-work state=unsupported "*)
    _RUN_UNSUPPORTED=1
    echo "talos.sh run: work not saved issue=$1 why=submodule path=$(cd "$3" && pwd) -- a checked-out submodule or nested repository is not covered, the work stays in the checkout" >&2 ;;
  esac
  [ "$_rc" -eq 0 ]
}

# _talos_run_give_back: a run that ends while _RUN_BACK is set saves that work:
# a developer or docs stage ended without a verdict (#1687: a crash, a timeout, a
# changed config, a signal), or the prompt of restored work failed. Called by the
# exit hook, so every such ending is covered, a signal the run can catch included.
_talos_run_give_back() {
  local _n _role _dir
  [ -n "$_RUN_BACK" ] || return 0
  read -r _n _role _dir <<<"$_RUN_BACK"
  _RUN_BACK=""
  if ! _talos_run_save "$_n" "$_role" "$_dir"; then
    _RUN_SAVE_FAILED=1
    echo "talos.sh run: work-unsaved issue=$_n path=$_dir" >&2
  fi
}

# _talos_run_restore <issue> <role> <dir>: saved work comes back into <dir>. What
# the stage's prompt says about it goes to <scratch>/saved-work (empty: nothing
# was saved); _RUN_BACK is set when the checkout holds it again.
_talos_run_restore() {
  local _o _rc=0
  _o="$(cd "$3" && TALOS_RUN_STAGE="$(pwd -P)" bash "$SCRIPT_DIR/pipeline-worktree.sh" restore "$1" "$2" 2>"$_CFG_CACHE_DIR/err" < /dev/null)" || _rc=$?
  _talos_relay restore "$(cat "$_CFG_CACHE_DIR/err" 2>/dev/null)"
  [ "$_rc" -eq 0 ] || _talos_run_unsaved "$1" "$3"
  case "$_o" in "talos:saved-work state=restored "*) _RUN_BACK="$1 $2 $(cd "$3" && pwd)" ;; esac
  _talos_saved_work_note "$2" <<<"$_o" | _talos_scratch "$_CFG_CACHE_DIR/saved-work" || _talos_stop scratch-unavailable
}

# _talos_run_prov_file: providers.json, where pipeline-agent.sh _prov_path has it
# (common dir -> repo root -> .talos/providers.json).
_talos_run_prov_file() {
  local _cd
  _cd="$(git rev-parse --git-common-dir 2>/dev/null)" && [ -n "$_cd" ] || return 0
  printf '%s/.talos/providers.json' "$(cd "$(dirname "$_cd")" 2>/dev/null && pwd)"
}

# _talos_run_mark_left [<key>]: `<seconds left> <key>` for the interrupted
# connection, or the active default before routing. Never wait on a sibling. A
# missing, unreadable or corrupt file reads as "nothing is down". `down_until` is
# compared on the same wall clock _prov_down uses.
_talos_run_mark_left() {
  local _key="${1:-}" _path
  _path="$(_talos_run_prov_file)"
  [ -f "$_path" ] || return 0
  local _op=watch
  if [ -z "$_key" ]; then
    _op=default
    _talos_provider_key _key "$(cfg_src profile)" "$(cfg agents.runner)"
  fi
  python3 -I "$SCRIPT_DIR/pipeline-admission.py" "$_op" "$_path" "$_key"
}

# _talos_run_keep_lease <issue>: renew this run's lease, or take it again if it
# lapsed. Another run's lease is left alone (the replay then finds it is not held).
_talos_run_keep_lease() {
  _talos_lease renew "$1" >/dev/null 2>&1 || _talos_lease acquire "$1" >/dev/null 2>&1 || :
}

# _talos_run_ticks <seconds> <issue or empty> [<key> <file>]: sleep in this process,
# in ticks of TALOS_RETRY_SLEEP_SCALE seconds, until <seconds> have passed on the
# clock (a suspended machine does not add to them). Every tick honours `run
# --stop`; the lease of <issue> is renewed at half its TTL. With <runner> it also
# ends when that runner's row is taken out of providers.json before it expires.
# A fifth argument names the wait in the handoff file, written once per call;
# `ci` writes nothing: that caller waits in short chunks and has recorded the stage.
_talos_run_ticks() {
  [ "${5:-}" = ci ] || _talos_hand "${5:-wait}" "${2:-0}"
  local _s="$1" _n="$2" _r="${3:-}" _t=0 _t0=$SECONDS _last=$SECONDS _scale="${TALOS_RETRY_SLEEP_SCALE:-1}" _ivl="${TALOS_LEASE_RENEW_S:-}"
  local _file="${4:-}" _seen="" _cur _row=""
  [[ "$_scale" =~ ^[0-9]+(\.[0-9]+)?$ ]] || _scale=1
  case "$_ivl" in
    '' | *[!0-9]*) _ivl="$(_talos_lease_ttl_s)"; _ivl=$((${_ivl:-1800} / 2)) ;;
  esac
  [ -z "$_n" ] || _talos_run_keep_lease "$_n"
  if [ -n "$_file" ]; then
    # Snapshot first so a removal between announcing and watching cannot be missed.
    IFS= read -r -d '' _seen 2>/dev/null < "$_file" || :
    _row="$(_talos_run_mark_left "$_r")"
    [ -n "$_row" ] || return 0
  fi
  while [ "$_t" -lt "$_s" ] && [ $((SECONDS - _t0)) -le "$_s" ]; do
    _talos_run_stop_check
    if [ -n "$_n" ] && [ $((SECONDS - _last)) -ge "$_ivl" ]; then
      _talos_run_keep_lease "$_n"
      _last=$SECONDS
    fi
    # Read only when the file changed; once the row has expired it may go.
    if [ -n "$_file" ] && [ $((SECONDS - _t0)) -lt "${_row%% *}" ]; then
      _cur=""
      IFS= read -r -d '' _cur 2>/dev/null < "$_file" || :
      if [ "$_cur" != "$_seen" ]; then
        [ -n "$(_talos_run_mark_left "$_r")" ] || break
        _seen="$_cur"
      fi
    fi
    [ "$_scale" = 0 ] || sleep "$_scale"
    _t=$((_t + 1))
  done
  _talos_run_stop_check
}

# _talos_run_quota_sleep <seconds> <issue or empty> <key> [<note>]: the wait for
# a usage limit: one stderr line that says who waits, until when and which file
# ends it sooner, then the sleep. A model wait watches only its own row.
_talos_run_quota_sleep() {
  local _u _file=""
  _u="$(python3 -I -c 'import datetime, sys
print((datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1" 2>/dev/null)"
  local _connection="$3"
  case "$3" in model:*) _connection="${3%:*}" ;; esac
  [ -z "$(_talos_run_mark_left "$3")" ] || _file="$(_talos_run_prov_file)"
  echo "wait-retry sleep=$1 reason=provider-quota attempt=$((_RUN_QN > 1 ? _RUN_QN : 1)) runner=${_connection##*:} until=$_u${4:+ $4}${_file:+ file=$_file}" >&2
  _talos_run_ticks "$1" "$2" "$3" "$_file" wait-provider-quota
}

# _talos_run_mark_wait <issue or empty>: sleep for as long as a runner is marked
# out of quota.
_talos_run_mark_wait() {
  local _m
  while _m="$(_talos_run_mark_left)"; [ -n "$_m" ]; do
    _talos_run_blocks_note
    _talos_run_quota_sleep "${_m%% *}" "$1" "${_m#* }"
    _talos_collect_drop
  done
}

# _talos_run_state_read <issue or empty> <cmd>...: a read that decides how the run
# goes on. Status 2 ("could not be read") is not an answer: under --wait-retry the
# read is made again after 30 s, doubling, or after a rate limit's reset, with
# <issue>'s lease renewed. Five retries, then 2 stands. _RUN_READ_S adds up what
# was slept here.
_RUN_READ_S=0
_talos_run_state_read() {
  local _sn="$1" _rc _i=0 _w _TALOS_RL_MODE=""   # a rate limit is waited out here
  shift
  while :; do
    _rc=0 _RC=0
    "$@" || _rc=$?
    [ "$_rc" -eq 2 ] && [ "$_i" -lt 5 ] && [ "${_RUN_ON_WAIT:-}" = retry ] || return "$_rc"
    _w=$((30 << _i))
    _i=$((_i + 1))
    [ "$_RC" -ne 7 ] || _w="$(_talos_rl_retry_s "$_ERR")"
    _RUN_READ_S=$((_RUN_READ_S + _w))
    echo "wait-retry sleep=$_w reason=quota-resume-unread attempt=$_i" >&2
    _talos_run_ticks "$_w" "$_sn"
  done
}

# _talos_run_quota_unread <issue>: the state stayed unreadable. Nothing is lost:
# the saved work and the kept round stay.
_talos_run_quota_unread() {
  _talos_emit stop "reason=quota-resume-unread issue=$1"
  _talos_end 1
}

# _talos_run_quota_state <issue> <pr or empty>: what a replay depends on, read
# now, in _QS_HEAD (the PR's head), _QS_ILABELS / _QS_PLABELS (the
# pipeline:blocked / pipeline:needs-owner labels) and _QS_KEY (the spec). 1: the
# issue or the PR is not open. 2: a provider read failed, so nothing is known.
# The states of an issue that is no longer open (Azure DevOps: Done, Removed).
_TALOS_GONE_STATES=" closed merged done removed "
_talos_run_quota_state() {
  local _n="$1" _pr="$2" _rc=0 _py='import json, sys
try:
    d = json.load(sys.stdin)
    state = str(d["state"]).lower()
    names = [l["name"] if isinstance(l, dict) else l for l in d["labels"]]
except Exception:
    sys.exit(2)
if state in sys.argv[1].split():
    sys.exit(1)
print("\n".join(n for n in names if n in ("pipeline:blocked", "pipeline:needs-owner")))'
  _QS_HEAD="" _QS_PLABELS=""
  _talos_cap _vcs view-issue "$_n"
  [ "$_RC" -eq 0 ] || return 2
  _QS_ILABELS="$(python3 -I -c "$_py" "$_TALOS_GONE_STATES" <<< "$_OUT" 2>/dev/null)" || _rc=$?
  [ "$_rc" -eq 0 ] || { [ "$_rc" -eq 1 ] && return 1; return 2; }
  if [ -n "$_pr" ]; then
    _talos_cap _vcs pr-state "$_pr" --labels
    [ "$_RC" -eq 0 ] || return 2
    case "${_OUT%%$'\n'*}" in open) ;; closed | merged) return 1 ;; *) return 2 ;; esac
    _QS_PLABELS="$(grep -xE 'pipeline:(blocked|needs-owner)' <<<"$_OUT" || :)"
    _talos_cap _vcs pr-head "$_pr"
    [ "$_RC" -eq 0 ] && _QS_HEAD="${_OUT%%$'\n'*}" && [ -n "$_QS_HEAD" ] || return 2
  fi
  _talos_cap _vcs view-issue "$_n" --spec
  [ "$_RC" -eq 0 ] && _QS_KEY="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-key <<< "$_OUT" 2>/dev/null)" || return 2
}

# _talos_run_collect: the in-flight read of the image after a wait; 2 on a rate
# limit. Any other failure is the caller's, in _RC.
_talos_run_collect() {
  _talos_run_capture collect bash "$SCRIPT_DIR"/pipeline-status-file.sh collect
  [ "$_RC" -ne 7 ] || return 2
}

# _talos_run_quota_new_pr: the PR the interrupted developer opened, in the
# caller's _np (reads _n and _o0); 2 when the list cannot be read. The list is
# read here, not in a subshell, so that a rate limit reaches the caller in _RC.
_talos_run_quota_new_pr() {
  _talos_cap _vcs find-pr "$_n" open
  [ "$_RC" -eq 0 ] && _np="$(_run_new_pr "$_n" "$_o0" "$_OUT")" || return 2
}

# The resume record (argv: write|read, the record, the prior summary file, the
# batch summary file, then for `write` the fields in KEYS order; `read` writes
# the two summaries back to those files and prints the fields NUL-terminated).
_TALOS_RESUME_PY='
import json, sys
KEYS = "role issue pr line shape batch_first batch_left fix_stage fix_head ci_sha red head issue_labels pr_labels spec_key".split()
mode, path, prior, batch = sys.argv[1:5]
def slurp(p):
    return open(p, "rb").read().decode("utf-8", "surrogateescape") if p else ""
def spill(p, text):
    with open(p, "wb") as f:
        f.write(text.encode("utf-8", "surrogateescape"))
if mode == "write":
    d = dict(zip(KEYS, sys.argv[5:]), prior=slurp(prior), batch_sum=slurp(batch))
    with open(path, "w") as f:
        json.dump(d, f)
else:
    with open(path) as f:
        d = json.load(f)
    spill(prior, d["prior"])
    spill(batch, d["batch_sum"])
    sys.stdout.write("".join(d[k] + "\0" for k in KEYS))
'

# A fix already has its durable brief from the gate. A partially completed
# batch additionally needs its remaining roles, findings and original head.
_talos_run_keep_batch() {
  [ "${_RUN_BATCH:-0}" -eq 1 ] || return 0
  case "$_role" in reviewer | security | adversarial) ;; *) return 0 ;; esac
  local _rc=0 _tmp _dst _dir
  _talos_run_state_read "$_n" _talos_run_quota_state "$_n" "$_pr" || _rc=$?
  [ "$_rc" -ne 2 ] || _talos_run_quota_unread "$_n"
  [ "$_rc" -eq 0 ] || return 0
  [ -z "${TALOS_DISPATCH_SHA:-}" ] || [ "$_QS_HEAD" = "$TALOS_DISPATCH_SHA" ] || return 0
  _dir="$(_talos_state_dir)" || _talos_stop scratch-unavailable
  _dst="$_dir/provider-batch.$_n"
  _tmp="$(mktemp "$_dst.XXXXXX")" || _talos_stop scratch-unavailable
  python3 -I -c "$_TALOS_RESUME_PY" write "$_tmp" "" "$_RUN_BATCH_SUM" \
    "$_role" "$_n" "$_pr" "$_a" "$_shape" "$_RUN_BATCH_FIRST" "$_RUN_BATCH_LEFT" \
    "$_RUN_FIX_STAGE" "$_RUN_FIX_HEAD" "${_RUN_CI_SHA:-}" "${_RUN_RED:-}" \
    "$_QS_HEAD" "$_QS_ILABELS" "$_QS_PLABELS" "$_QS_KEY" &&
    mv -f "$_tmp" "$_dst" || _talos_stop scratch-unavailable
  _RUN_BATCH_RECORD="$_dst"
}

# A batch carrying its own block cannot be found by the ready walk. Only
# resume under the ordinary lease cap, after rechecking the saved snapshot.
_talos_run_pending() {
  local _path _n _role _wait _leases _cap _v _rc _f=()
  local _prior="$_CFG_CACHE_DIR/resume.prior" _sum="$_CFG_CACHE_DIR/review-fail.summary"
  # An internal dispatch (a fix, re-stamp or draft stage) need not be the
  # role next would name. Recheck that role on every pass; never carry a
  # stale "down" verdict past its expiry or removal.
  local _entry _keep=""
  for _entry in ${_RUN_DEFERRED:-}; do
    _n="${_entry%%:*}" _role="${_entry#*:}"
    if [ -n "${_target_issue:-}" ] && [ "$_target_issue" != "$_n" ]; then
      _keep="${_keep:+$_keep }$_entry"
      continue
    fi
    _wait="$(_talos_provider_answer "${_role%%:*}" "${_role#*:}")" || _talos_stop config-invalid
    [ -n "$_wait" ] || continue
    _keep="${_keep:+$_keep }$_entry"
    TALOS_PROVIDER_DEFERRED="${TALOS_PROVIDER_DEFERRED:+$TALOS_PROVIDER_DEFERRED,}$_n"
    _pending_wait="$(_talos_provider_earlier "$_pending_wait" "$_wait")"
  done
  _RUN_DEFERRED="$_keep"
  [ -n "$_stopf" ] || return 1
  for _path in "${_stopf%/*}"/provider-batch.*; do
    [ -f "$_path" ] && [ ! -L "$_path" ] || continue
    _n="${_path##*.}"
    _talos_isnum "$_n" && { [ -z "$_target_issue" ] || [ "$_target_issue" = "$_n" ]; } || continue
    case ",$TALOS_PROVIDER_DEFERRED," in *",$_n,"*) continue ;; esac
    if [ -n "${TALOS_RESOURCE_SLOTS+x}" ]; then
      python3 -I "$SCRIPT_DIR/pipeline-next.py" resume-capacity || return 1
    fi
    _leases="$(_talos_lease_live_issues)"
    case ",$_leases," in *",$_n,"*) continue ;; esac
    _cap="$(cfg issues.max_parallel)"
    set -- ${_leases//,/ }
    [ "$#" -lt "$_cap" ] || continue
    _talos_lease acquire "$_n" >"$_CFG_CACHE_DIR/lease.line" || continue
    if [ ! -f "$_path" ]; then _talos_lease_release "$_n"; continue; fi
    _f=()
    while IFS= read -r -d '' _v; do _f+=("$_v"); done \
      < <(python3 -I -c "$_TALOS_RESUME_PY" read "$_path" "$_prior" "$_sum")
    [ "${#_f[@]}" -eq 15 ] && [ "${_f[1]}" = "$_n" ] || _talos_run_quota_unread "$_n"
    _role="${_f[0]}"
    _rc=0
    _talos_run_state_read "$_n" _talos_run_resume_holds || _rc=$?
    [ "$_rc" -ne 2 ] || _talos_run_quota_unread "$_n"
    if [ "$_rc" -ne 0 ]; then
      rm -f "$_path"
      _talos_lease_release "$_n"
      continue
    fi
    _wait="$(_talos_provider_answer "$_role" "${_f[4]}")" || _talos_stop config-invalid
    if [ -n "$_wait" ]; then
      _talos_lease_release "$_n"
      TALOS_PROVIDER_DEFERRED="${TALOS_PROVIDER_DEFERRED:+$TALOS_PROVIDER_DEFERRED,}$_n"
      _pending_wait="$(_talos_provider_earlier "$_pending_wait" "$_wait")"
      continue
    fi
    rm -f "$_path"
    _talos_run_replay
    return 0
  done
  return 1
}

_talos_run_provider_wait() {
  local _s="${1#*retry_after_s=}" _key="${1#*account=}" _note=""
  _s="${_s%% *}" _key="${_key%% *}"
  case "$1" in
    *" reason=provider-slot "*)
      _talos_run_wait_retry "$1" ;;
    *)
      if [ "${_RUN_ON_WAIT:-}" != retry ]; then _talos_emit stop "$1"; _talos_end; fi
      case "$_key" in model:*) _note="model=${_key##*:}" ;; esac
      _talos_run_quota_sleep "$_s" "" "$_key" "$_note" ;;
  esac
  _talos_run_continue "$_max" "$((_iter - 1))" "$_issue"
}

_talos_run_set_aside() {
  if [ -n "$_RUN_BACK" ]; then
    _RUN_BACK=""
    _talos_run_save "$_n" "$_role" "${_cwd:-.}" || _talos_run_unsaved "$_n" "${_cwd:-.}"
    [ -z "$_RUN_UNSUPPORTED" ] || _talos_run_unsaved "$_n" "${_cwd:-.}"
  fi
  _talos_run_keep_batch
  ! _talos_lease_mine "$_n" || _talos_lease release-own "$_n" >/dev/null
  if [ -n "$_issue" ]; then _talos_run_provider_wait "$1"; fi
  if [ "${_RUN_BATCH:-0}" != 1 ] && { [ -n "$_shape" ] || [[ "${_RUN_ACT:-}" != "dispatch stage=$_role "* ]]; }; then
    _RUN_DEFERRED="${_RUN_DEFERRED:+$_RUN_DEFERRED }$_n:$_role:$_shape"
  fi
  _talos_run_continue "$_max" "$((_iter - 1))" "$_issue"
}

# _talos_run_quota_stage <retry_after_s> <shape as dispatched>: the dispatch just
# run hit the usage limit. Never returns: the run ends on the provider-quota wait,
# or under --wait-retry sleeps it out and execs. Reads _talos_run_dispatch's
# locals (_a _role _n _pr _shape _prior _f _cwd _qawt _o0 _o0ok) and the loop's
# _iter, _max and _issue.
_talos_run_quota_stage() {
  local _s="$1" _k=1 _rc=0 _np="" _unsaved="" _q _r _m _file="" _to _RUN_BATCH_RECORD=""
  rm -f "${_f:?}"
  _RUN_BACK="" _RUN_READ_S=0 _RUN_UNSUPPORTED=""
  case "$_role" in developer | docs) _talos_run_save "$_n" "$_role" "${_cwd:-.}" || _unsaved=1 ;; esac
  [ "$_role" != qa ] || _talos_run_verify_teardown "$_n" "$_qawt"
  # A first-round developer whose PR is open did the work (as in the #1189
  # rate-limit branch): it is recorded and not replayed.
  if [ "$_role" = developer ] && [ -z "$_pr" ]; then
    _talos_run_state_read "$_n" _talos_run_quota_new_pr || _rc=$?
    if [ "$_rc" -eq 0 ] && [ -n "$_np" ] && [ "$_o0ok" -eq 1 ]; then
      # A stage the limit ended may have no final message: the summary is ours.
      printf 'PR #%s is open; the provider usage limit ended the stage before its report.\n' "$_np" \
        | _talos_scratch "$_CFG_CACHE_DIR/quota-opened" || _talos_stop scratch-unavailable
      _talos_run_record_pr_opened "$_np" "$_n" "$_CFG_CACHE_DIR/quota-opened"
      _talos_run_red_check "$_np" "$_n" later
    elif [ "$_rc" -ne 0 ] || [ -n "$_np" ]; then
      # A PR may be open that the list from before the stage did not show.
      _talos_warn rate-wait-pr-unproven "issue=$_n"
    fi
  fi
  [ -z "$_unsaved" ] || _talos_run_unsaved "$_n" "${_cwd:-.}"
  local _answer=""
  if [ -z "$_issue" ] && [ -z "$_RUN_UNSUPPORTED" ] && [ "$_rc" -eq 0 ] &&
     { [ -n "$(cfg admission.provider_slots)" ] || [ "${_RUN_ON_WAIT:-}" = retry ]; }; then
    _answer="$(_talos_provider_answer "$_role" "$_shape")" || _talos_stop config-invalid
    case "$_answer" in
      *" model="* | *" reason=provider-slot "*) _talos_run_set_aside "$_answer" ;;
      *" reason=provider-quota "*) [ -z "$(cfg admission.provider_slots)" ] || _talos_run_set_aside "$_answer" ;;
    esac
  fi
  _talos_run_keep_batch
  # Work the save does not cover stays where it is: no wait, no replay over it.
  if [ "${_RUN_ON_WAIT:-}" != retry ] || [ -n "$_RUN_UNSUPPORTED" ]; then
    _talos_emit stop "action=wait reason=provider-quota retry_after_s=$_s"
    _talos_flush
    exit 0
  fi
  [ "$_rc" -eq 0 ] || _talos_run_quota_unread "$_n"
  # What pipeline-agent.sh read in the message. An unread reset backs off.
  _q="$(sed -n 's/^pipeline-agent: note reason=quota-limit //p' "$_CFG_CACHE_DIR/agent.err" | tail -n 1)"
  _r="$(sed -n 's/^runner=\([A-Za-z0-9._-]*\).*/\1/p' <<<"$_q")"
  _m="$(sed -n 's/.* \(model=[a-z]*\).*/\1/p' <<<"$_q")"
  case "$_q" in
    *" reset=unread")
      _m="${_m:+$_m }reset=unread"
      _RUN_QN=$((_RUN_QN + 1))
      _s=900
      while [ "$_k" -lt "$_RUN_QN" ] && [ "$_s" -lt 21600 ]; do _s=$((_s * 2)); _k=$((_k + 1)); done
      [ "$_s" -le 21600 ] || _s=21600 ;;
    *) _RUN_QN=0 ;;
  esac
  TALOS_RUN_QN="$$:$_RUN_QN"; export TALOS_RUN_QN
  # A batch is already durable in case a stop arrives during the sleep.
  # Keep the same snapshot for this image's replay, not a second state read.
  if [ -n "$_RUN_BATCH_RECORD" ]; then
    _file="$_CFG_CACHE_DIR/resume.json"
    cp "$_RUN_BATCH_RECORD" "$_file" || _talos_stop scratch-unavailable
  elif [ -z "$_np" ] && [ "$_role" = developer ]; then
    _talos_run_state_read "$_n" _talos_run_quota_state "$_n" "$_pr" || _rc=$?
    [ "$_rc" -ne 2 ] || _talos_run_quota_unread "$_n"
    if [ "$_rc" -eq 0 ]; then
      _file="$_CFG_CACHE_DIR/resume.json"
      python3 -I -c "$_TALOS_RESUME_PY" write "$_file" "$_prior" "" \
        "$_role" "$_n" "$_pr" "$_a" "$2" "" "" "$_RUN_FIX_STAGE" "$_RUN_FIX_HEAD" \
        "${_RUN_CI_SHA:-}" "${_RUN_RED:-}" "$_QS_HEAD" "" "" "$_QS_KEY" \
        || { _file=""; _talos_warn resume-unwritten "issue=$_n"; }
    fi
  fi
  # `done` freed the lease of a recorded PR: another lane may take it on.
  if [ -n "$_np" ] && [ "$_o0ok" -eq 1 ]; then _k=""; else _k="$_n"; fi
  # <retry_after_s> counts from the end of the stage, so what the reads above
  # slept is part of it.
  _s=$((_s - _RUN_READ_S)); [ "$_s" -ge 1 ] || _s=1
  local _profile="" _quota_key
  if [[ "$_q" =~ " profile="([A-Za-z0-9_-]+) ]]; then _profile="${BASH_REMATCH[1]}"; fi
  _talos_provider_key _quota_key "$_profile" "${_r:-unknown}"
  case "$_m" in model=*) _quota_key="model:$_quota_key:${_m#model=}"; _quota_key="${_quota_key%% *}" ;; esac
  _talos_run_quota_sleep "$_s" "$_k" "$_quota_key" "$_m"
  # Scratch goes with the exec, so the record crosses it in the state directory.
  if [ -n "$_file" ]; then
    _to="$(_talos_state_dir)/resume-$$.json"
    mv -f "$_file" "$_to" && _TALOS_KEEP_LEASE=1 || { _to=""; _talos_warn resume-unwritten "issue=$_n"; }
  fi
  TALOS_RUN_RESUME="$$:$_n:${_to:-}"; export TALOS_RUN_RESUME
  # Only a replay or a finished developer keeps the pass it used.
  [ -n "$_k" ] && [ -z "${_to:-}" ] && _iter=$((_iter - 1))
  _talos_run_continue "$_max" "$_iter" "$_issue"
}

# _talos_run_resume <issue> <record>: the image after a wait. A record whose
# state still holds is replayed, outside the pass count; for any other the lease
# goes and the run takes ordinary passes: what was unfinished is under its ref.
_talos_run_resume() {
  local _n="$1" _rc=1 _v _f=() _prior="$_CFG_CACHE_DIR/resume.prior" _sum="$_CFG_CACHE_DIR/review-fail.summary"
  while IFS= read -r -d '' _v; do _f+=("$_v"); done \
    < <(python3 -I -c "$_TALOS_RESUME_PY" read "$2" "$_prior" "$_sum" 2>/dev/null)
  if [ "${#_f[@]}" -eq 15 ]; then
    _rc=0
    _talos_run_state_read "$_n" _talos_run_resume_holds || _rc=$?
    [ "$_rc" -ne 2 ] || _talos_run_quota_unread "$_n"
  fi
  if [ "$_rc" -eq 0 ]; then
    [ -z "${_f[5]}" ] || rm -f "${_stopf%/*}/provider-batch.$_n"
    _talos_run_replay
    return 0
  fi
  # Another run's lease is left to that run.
  ! _talos_lease_mine "$_n" || _talos_lease_release "$_n"
  _iter=$((_iter - 1))         # the pass that was interrupted is not counted
}

# _talos_lease_mine <issue>: this process holds <issue>'s lease. 2: the ledger
# cannot be read.
_talos_lease_mine() {
  _talos_lease_scan "$(_talos_lease_file)" "$1" "$(_talos_now)" || return 2
  [ "$(_talos_lease_line_pid "$_LS_BEST")" = "$$" ]
}

# _talos_run_resume_holds: nothing the record (_f, in KEYS order) was made from
# has changed, and this run still holds the lease. 2: not all of it can be read.
_talos_run_resume_holds() {
  local _l
  _talos_run_quota_state "$_n" "${_f[2]}" || return $?
  [ "$_QS_HEAD" = "${_f[11]}" ] && [ "$_QS_KEY" = "${_f[14]}" ] || return 1
  case "${_f[3]}" in
    "dispatch stage=developer reason=spec-changed "*)
      # A completed or superseded checkpoint must not grant a second write.
      local _file
      _file="$(_talos_run_fix_file "${_f[2]}")" || return 2
      [ -f "$_file" ] && [ ! -L "$_file" ] &&
        { printf '%s\n%s\n' "${_f[8]}" "${_f[7]}"; cat "$_prior"; } | cmp -s - "$_file" || return 1
      _talos_spec_state "$_n" "${_f[2]}"
      [ "$_SPEC_STATE" = changed ] && [ "$_SPEC_STAMP_KEY" != "${_f[7]##* }" ] || return 1 ;;
  esac
  for _l in $_QS_ILABELS; do grep -qx "$_l" <<< "${_f[12]}" || return 1; done
  for _l in $_QS_PLABELS; do grep -qx "$_l" <<< "${_f[13]}" || return 1; done
  _talos_lease_mine "$_n"
}

# _talos_run_replay: the recorded dispatch (_f) again, then what its caller would
# have done with it. A fix round skips the gate, whose attempt is recorded; a
# review batch goes on at the role the limit interrupted.
_talos_run_replay() {
  local _pr="${_f[2]}" _line="${_f[3]}" _shape="${_f[4]}" _batch="${_f[5]}" _left="${_f[6]}"
  local _RUN_CI_SHA="${_f[9]}" _RUN_RED="${_f[10]}"
  _RUN_FIX_STAGE="${_f[7]}" _RUN_FIX_HEAD="${_f[8]}"
  [ -s "$_prior" ] || _prior=""
  if [ -n "$_batch" ]; then
    # The limit may have come after the role posted its approval.
    if [ -n "$_left" ] && _talos_run_approval_fresh "${_left%% *}" "$_pr"; then
      case "$_left" in *' '*) _left="${_left#* }" ;; *) _left="" ;; esac
    fi
    # No role left: the round starts at its gate (#1673 asks for reviews there).
    # The lease is held either way. $_left is role names, one word each.
    if [ -z "$_left" ]; then _talos_run_review_round "$_pr" "$_n" "$_batch" "$_sum" 0
    else _talos_run_batch "$_pr" "$_n" "$_batch" "$_sum" 1 $_left; fi
  elif [ "$_shape" != fix-round ]; then
    _talos_run_dispatch "$_line" "$_shape" "$_prior"
  elif [ "$_RUN_FIX_STAGE" = qa ]; then
    printf '%s\n' "$_RUN_FIX_HEAD" | _talos_scratch "$_CFG_CACHE_DIR/qa-fail-head.$_pr" || _talos_stop scratch-unavailable
    _talos_run_dispatch "$_line" fix-round "$_prior"
    _talos_run_ci_still_red "$_pr" "$_n" "$_RUN_FIX_HEAD"
  else
    _talos_run_dispatch "$_line" fix-round "$_prior"
    case "$_line" in
      "dispatch stage=developer reason=spec-changed "*) : ;;
      *) _talos_run_fix_unchanged "$_pr" "$_n" "$_RUN_FIX_HEAD" ;;
    esac
  fi
}
