#!/usr/bin/env bash
# pipeline-hooks.sh — external commands wired into the pipeline at fixed
# points, sharing one never-block-the-pipeline contract:
#
#   pre_dispatch  runs before a stage's prompt is built; its stdout is
#                 prepended to that prompt (#181).
#   post_stage    runs after every verdict, approval, block or merge is
#                 known; receives a JSON outcome event on stdin, fire-and-
#                 forget (#182). The same payload is also appended as one
#                 JSON line to the local events log (#183) -- see
#                 events.enabled / events.path below -- independently of
#                 whether hooks.post_stage is configured at all.
#
# Usage: pipeline-hooks.sh pre_dispatch <role> <issue> [<pr>] [<worktree_path>] [files_hint...]
#        pipeline-hooks.sh post_stage <event> <role> <issue> [--pr N] [--sha S]
#          [--verdict V] [--summary "..." | --summary - | --summary-file F]
#          [--details-file F] [--attempt stage:count:total] [--duration-s N] [--tokens N] [--tool-uses N]
#          [--ci-runs N] [--model M] [--runner R] [--effort E]
#          [--input-tokens N] [--output-tokens N] [--cache-write-tokens N] [--cache-read-tokens N]
#          [--pool api|plan] [--batch-size N] [--attempt-index N]
#        pipeline-hooks.sh stage_start <role> <issue> [--pr N] [--no-title]
#        pipeline-hooks.sh stage_effect <role> <issue> <pr> <effect> <state>
#        pipeline-hooks.sh stage_interrupted <role> <issue> --attempt-index N [--pr N]
#          [--runner R] [--duration-s N] [--writes F] [--qa-results F]
#        pipeline-hooks.sh run_end <stop line> [--issue N]
#        pipeline-hooks.sh hand_note <kind> [--issue N] [--pr M] [--role R] < body
#        pipeline-hooks.sh hand_event <event> <role> <issue> [--pr N] [--sha S] [--verdict V] [--once]
#        pipeline-hooks.sh finding_outcome <role> <issue> --pr N --prev-file F --now-file F [--reply-file F]
#        pipeline-hooks.sh score_event <issue> --pr N --scorer S --label L --score X
#          [--pass-score P] [--model M] [--runner R] [--stage-profile P] [--rationale R] [--sha S]
#          [--stage R --quality-batch 32hex [--judge-usage < agent-stderr]]
#
# run_end appends one `run_end` event when a `talos.sh run` ends (talos.sh's run
# exit hook calls it with the stop line as printed). The line's verdict=,
# reason=, detail=, issue= and pr= words become fields, its role= word is the
# field `stage` (the event's role stays `orchestrator`, so no cost view counts
# it), and --issue N is the run's target when the line names no issue. Same
# only-appends, events.enabled / events.path and never-block contract as
# stage_start.
#
# hand_note appends one `hand_note` event for a hand intervention (a person acting
# outside a stage session): role `orchestrator` (so no cost view counts it),
# `kind` (one of spec-revised, approval-posted, unblocked, relabelled,
# code-pushed; any other exits 2), `issue` and `pr` (null when not given), `body`
# (stdin, cut to 500 bytes on a character edge, null when empty) and `ts`.
# `pipeline-events.sh note` is its front end. --role R (reviewer, security, qa,
# docs or adversarial; any other exits 2) adds a `stage` field naming the role the
# note is about; `role` stays `orchestrator`. Same only-appends, events.enabled /
# events.path and never-block contract as stage_start.
#
# hand_event (#897) appends one event a hand-driven run proves but no stage wrote,
# in the shape post_stage writes plus "source": "hand": EVENT is a role
# (reviewer, security, qa, docs, adversarial; ROLE is the same word) or merged /
# pr-opened (ROLE orchestrator); anything else exits 2. --once appends nothing when
# the log already has an event of that name for --pr. It runs no hooks.post_stage
# command. Same only-appends, events.enabled / events.path and never-block contract
# as stage_start.
#
# finding_outcome appends one `finding_outcome` event per blocking review finding of
# the stage's previous round (role reviewer, security or adversarial; any other
# exits 2), saying how it ended: role `orchestrator` (so no cost view counts it),
# `stage`, `issue`, `pr`, `finding` (`<path>:<line>`), `text` (cut to 200 chars),
# `outcome`, `note` (the marker's reason, cut to 200 chars, else null), `cause`
# (#1555: the marker's cause when it is one of spec-gap, missed-case,
# two-sources-of-truth, test-gap, environment, false-alarm; else null) and `ts`.
# A finding is a `- [Important] <path>:<line> — <text>` line of --prev-file (the
# stage's previous final message; the first 20). A marker is a
# `FINDING <path>:<line> <fixed|wrong|intentional|not-worth-it> [<cause>]: <reason>`
# line of --reply-file (the developer's fix-round final message; the first marker
# of a finding wins, one naming no previous finding is ignored). Its outcome,
# first rule that applies: a wrong / intentional / not-worth-it marker's word;
# `fixed` when no `Important` line of --now-file (the stage's final message now)
# cites the same <path>; else `unclassified` (a `fixed` marker sets only the note
# and the cause). It reads three files and makes no provider call.
# Same only-appends, events.enabled / events.path and never-block contract as
# stage_start.
#
# handoffs STATE_FILE [--leased CSV] [--qa-after-ci] [--list | --only CSV]
# (#1727) appends one `engineering_handoff` event (role `orchestrator`) per
# candidate PR of the collect state, once per head (talos_throughput.py says
# which); `--only` appends the PRs the caller proved alone, and `--list`
# appends nothing and prints each candidate's `<pr> <issue> <head>`. The evidence the
# throughput report counts; same only-appends and never-block contract as
# stage_start.
#
# score_event (#1352) appends one advisory `scorer` event from a sampled
# LLM-as-judge run (scripts/pipeline-score.sh is its caller): role
# `orchestrator` (no cost view counts it as a stage run), `scorer` (the rubric
# slug), `verdict` (the judge's label), `score` (0..1) and `pass` (score >=
# --pass-score, false when the flag is absent), `stage_profile` (the profile the
# graded stage ran under, `none` when empty), `model` / `runner` (the judge's),
# `summary` (the rationale, one line, at most 200 characters), plus the shared
# keys with `sha` null unless --sha is given. A non-digit issue or PR, a bad
# slug, a missing label, or a score that is not a number in 0..1 exits 2 and
# appends nothing. Same only-appends, events.enabled / events.path and
# never-block contract as stage_start.
#
# stage_effect records a structured judgment write, never its body or a hook
# invocation. started is an attempt; failed can mean a partial write. Only
# applied confirms completion. Without a complete dispatch and result identity
# there is no attributable receipt. Same append-only contract as stage_start.
#
# stage_interrupted (#2867) appends one `stage_interrupted` event for a runner
# launch whose dispatch was killed before stage_complete: role `orchestrator`,
# the role in `stage`, the dispatch identity of stage_start, `attempt_index`,
# `runner`, `duration_s` and never a verdict. `observed_writes` (the known verb
# names in the stage's write journal, --writes) and `observed_criteria` (its
# `AC<n> PASS|FAIL|prose` words, --qa-results, at most 50) are null when the file
# could not be read. The stage could write both files, so `verified` is always
# false: a reader may show them, never approve, skip or resume on them. Without a
# run, dispatch and attempt identity nothing is appended. Same only-appends
# contract as stage_start: no hooks.post_stage command delays a stopping run.
#
# stage_start (#550) appends one `stage_start` event to the events log when a
# stage is dispatched, so the status line can show it running: by `talos.sh
# prompt`, or by pipeline-agent.sh at the first runner launch of a standalone
# stage (with --no-title: no provider call there). It only appends: the
# hooks.post_stage command is not run, and the event is recorded under role
# `orchestrator` (the dispatched role is in `stage`), so no cost or spend report
# counts it as a stage run. Same events.enabled / events.path rules and
# never-block contract as post_stage; a malformed argument is the only exit 2.
# It also caches the issue's title (`pipeline-meta.sh issue-title`, best effort)
# so the project map shows it with no provider call (#875).
#
# Config (talos.pipeline.json via pipeline-config.sh, read through the cfg()
# cache — see pipeline-cfg-cache.sh):
#   hooks.pre_dispatch   shell command to run before each stage's prompt is
#                        built. Default "" — disabled.
#   hooks.post_stage     shell command to run after every verdict, approval,
#                        merge or block. Default "" — disabled.
#   hooks.timeout_s      positive integer seconds either hook is allowed to
#                        run. Validated by pipeline-config.sh's shared
#                        _validate_int_key() (#205 pattern, same as
#                        verify.timeout_ms / verify.ci_wait_s): a non-integer
#                        or non-positive value warns once on stderr and falls
#                        back to the default. Default: 30.
#   events.enabled       whether every post_stage payload is also appended,
#                        as one JSON line, to the local events log (#183).
#                        Default: true.
#   events.path          path to the events log, relative to the GIT COMMON
#                        dir (`git rev-parse --git-common-dir`, so every
#                        linked worktree of the same repo appends to the one
#                        file and the log sits outside every git tree, #517)
#                        unless already absolute. Default:
#                        "talos/events.jsonl" -- the canonical run-state
#                        directory from scripts/pipeline-paths.sh. Read with
#                        scripts/pipeline-events.sh. A relative value whose
#                        normalized form climbs out of the common dir ("../x")
#                        is refused by the WRITER: one stderr note, no append,
#                        still exit 0 (the never-block contract); talos-
#                        status.sh refuses it the same way on the READ side,
#                        and an absolute path stays the hooks-writes-it /
#                        status-refuses-it asymmetry.
#
# Contract (mirrors pipeline-notify.sh): NEVER blocks the pipeline. A
# non-zero exit, a timeout, or (pre_dispatch only) empty stdout from the
# hook command is a silent no-op — with exactly one line on stderr
# explaining why. Both verbs always exit 0; callers never branch on failure.
#
# pre_dispatch stdin JSON (built with python3 json.dumps — never
# string-concatenated):
#   {"role":"developer","issue":42,"pr":57,"repo":"owner/name",
#    "base_branch":"main","worktree_path":"/abs/path","files_hint":["a.sh"]}
# Fields the caller did not supply (pr, files_hint) are null / [] rather than
# omitted, so the hook can rely on the shape.
#
# post_stage stdin JSON:
#   {"event":"qa","role":"qa","issue":42,"pr":57,"repo":"owner/name",
#    "sha":"<40hex or null>","verdict":"PASS","summary":"...","details":"...",
#    "attempt":{"stage":"qa","count":1,"total":3},"model":"claude-sonnet-5",
#    "runner":"claude","duration_s":312,"tokens":48213,"tool_uses":19,
#    "ts":"2026-09-07T14:00:00Z"}
# pr/sha/verdict/model/runner are null when the caller did not supply them
# (or they can't be resolved); attempt/duration_s/tokens/tool_uses are null
# unless the caller passes --attempt/--duration-s/--tokens/--tool-uses (#202).
# --attempt-index N numbers actual runner launches within a driver dispatch.
# It is separate from --attempt, which describes a stage retry round.
# --tokens and --tool-uses are validated as non-negative integers -- an
# invalid or missing value is null in the payload, with one stderr note for
# an invalid (non-empty, non-numeric) value. Schema field order is stable:
# tokens and tool_uses are appended after duration_s, never inserted earlier.
# --ci-runs N (#332) records how many pull_request CI runs the PR consumed
# (pipeline-vcs.sh pr-ci-runs); the merged event carries it. Unlike the fields
# above it adds a "ci_runs" key (after tool_uses) only when supplied and valid,
# so every payload without it is unchanged.
# --input-tokens / --output-tokens / --cache-write-tokens / --cache-read-tokens
# (#604) split a run's usage: fresh (uncached) input, output, cache writes and
# cache reads. They follow the ci_runs rule: validated like --tokens, and each
# adds its key ("input_tokens", "output_tokens", "cache_write_tokens",
# "cache_read_tokens", after tool_uses and ci_runs, before ts) only when
# supplied and valid. `tokens` stays input + output + cache write: cache reads
# are never in it. An event with no valid cache_read_tokens is "cache-unrecorded"
# to every reader (pipeline-events.sh cost, talos-status.sh), never a zero.
# --effort E (#1132) names the reasoning effort the stage ran with; the claude
# runner on the adapter path passes it. Only when the flag is given does the
# payload get an "effort" key (the last one before ts): low, medium, high or max,
# else null (an empty value silently, any other value with one stderr line).
# --pool api|plan (#616) names what paid for a claude stage: the plan's monthly
# API credits or the plan login (agents.claude_api_credits). It adds a "pool"
# key after the #604 keys and before ts; any other value prints one stderr line
# and the key is left out, and an event without it is "pool-unrecorded" to
# pipeline-events.sh cost.
# --batch-size N (#930) is the number of PRs in a merge-queue batch (the
# queue_batch_start, queue_batch_pass and queue_merge events of `talos.sh queue
# run`; for queue_eject, #931, the red set the ejected PR was isolated from). It
# follows the ci_runs rule: a "batch_size" key right before ts, only
# when supplied and a valid integer (one stderr note otherwise).
# --ci pr|candidate (#1081) is which CI gate a queue_enqueue event's PR waits on
# (the queue's candidate CI mode): a "ci" key right after batch_size, only when supplied; any
# other value prints one stderr line and the key is left out.
# model comes from agents.roles.<role>.model, falling back to agents.model;
# runner from agents.runner. ts is UTC ISO-8601.
#
# Environment exported to both hook commands: TALOS_ROLE, TALOS_ISSUE_NUMBER,
# TALOS_WORKTREE_PATH — same names/values pipeline-agent.sh already exports
# to runner_cmd. post_stage callers rarely have a worktree path handy, so
# TALOS_WORKTREE_PATH is commonly empty for that verb.
#
# On pre_dispatch success (exit 0, non-empty stdout, within the timeout)
# this script prints, and only this:
#   ## Context
#   <hook stdout>
#   ---
# On any pre_dispatch no-op case it prints nothing on stdout. post_stage
# never prints anything on stdout — it is fire-and-forget — but this helper
# is itself foreground and returns only once the hook command has exited or
# been killed at the timeout (rule 17: no background children left behind).
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# cfg() (#169): dumps the config once per invocation and answers lookups
# from that cache instead of re-parsing on every call. Guarded (#169 review):
# a partial install/sync may not yet ship pipeline-cfg-cache.sh: that is fatal
# (no per-call fallback: it would hide the fail-closed exit of a broken table).
if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
else
  echo "talos: pipeline-cfg-cache.sh missing; reinstall Talos" >&2
  exit 1
fi

# _talos_state_dir (#517): the one canonical resolver for the run-state
# directory that roots events.path. Hard dependency, the same fail-closed
# pattern as pipeline-cfg-cache.sh above -- without it the log would be back
# inside the git tree (the #517 dogfood bug).
if [ -f "$SCRIPT_DIR/pipeline-paths.sh" ]; then
  . "$SCRIPT_DIR/pipeline-paths.sh"
else
  echo "talos: pipeline-paths.sh missing; reinstall Talos" >&2
  exit 1
fi

# talos_bounded / talos_pos_int (#552): the one portable "run under a timeout"
# shared with pipeline-notify.sh (notifications.cmd, the Buzz nak call).
if [ -f "$SCRIPT_DIR/pipeline-bounded.sh" ]; then
  . "$SCRIPT_DIR/pipeline-bounded.sh"
else
  echo "talos: pipeline-bounded.sh missing; reinstall Talos" >&2
  exit 1
fi

# ── Shared helpers (pre_dispatch and post_stage both use these) ────────────

# _hooks_timeout_s -> prints hooks.timeout_s: a positive integer, else 30.
# pipeline-config.sh already validates the key; this is the backstop so a
# non-integer can never reach `sleep`.
_hooks_timeout_s() { talos_pos_int "$(cfg hooks.timeout_s)" 30; }

# _events_log_path and _events_path_leaves_common, the resolver of events.path
# and its containment check, are pipeline-paths.sh's (sourced above).

# Only driver-owned events have a dispatch identity. Keep the historical
# payload shape for standalone callers and never forward arbitrary env text.
_hooks_dispatch_context() {
  TALOS_HOOK_RUN="" TALOS_HOOK_DISPATCH="" TALOS_HOOK_INPUT_SHA=""
  if [[ "${PIPELINE_RUN_ID:-}" =~ ^[a-zA-Z0-9._:-]{1,100}$ ]]; then
    TALOS_HOOK_RUN="$PIPELINE_RUN_ID"
  fi
  if [[ "${TALOS_DISPATCH_ID:-}" =~ ^[0-9-]{1,80}$ ]]; then
    TALOS_HOOK_DISPATCH="$TALOS_DISPATCH_ID"
    if [[ "${TALOS_DISPATCH_SHA:-}" =~ ^[a-f0-9]{40}$ ]]; then
      TALOS_HOOK_INPUT_SHA="$TALOS_DISPATCH_SHA"
    fi
  fi
  TALOS_HOOK_INPUTS="" TALOS_HOOK_RESULT="" TALOS_HOOK_EFFECT=""
  if [ -n "$TALOS_HOOK_INPUT_SHA" ] && [[ "${TALOS_RESULT_CONTEXT:-}" =~ ^[a-f0-9]{40}:spec-[a-f0-9]{16}:[a-f0-9]{64}:[a-f0-9]{64}$ ]]; then
    TALOS_HOOK_INPUTS="$TALOS_RESULT_CONTEXT"
    if [[ "${TALOS_RESULT_DIGEST:-}" =~ ^[a-f0-9]{64}$ ]]; then
      case "${TALOS_RESULT_EFFECT:-}" in
        approval | qa-failure | findings | blocked | restamp | restamp-failure)
          TALOS_HOOK_RESULT="$TALOS_RESULT_DIGEST"; TALOS_HOOK_EFFECT="$TALOS_RESULT_EFFECT" ;;
      esac
    fi
  fi
  export TALOS_HOOK_INPUTS TALOS_HOOK_RESULT TALOS_HOOK_EFFECT
  export TALOS_HOOK_RUN TALOS_HOOK_DISPATCH TALOS_HOOK_INPUT_SHA
}

# _events_append <json_line> -- appends one JSON object, as a single line, to
# the events log (see _events_log_path), when events.enabled (default true).
# Best-effort only: any failure (disabled, unresolvable path, mkdir/write
# error) is a stderr note, never a non-zero return -- this must never affect
# post_stage's own always-exit-0 contract.
#
# Concurrency: a single `printf '%s\n' >>` is one O_APPEND write syscall; on
# POSIX a write below PIPE_BUF (a JSON event line is well under the 4KB
# typical minimum) is atomic, so concurrent post_stage calls (e.g. several
# stages finishing at once under issues.max_parallel) interleave whole lines,
# never partial ones. No flock/lockfile needed.
_events_append() {
  local json_line="$1"
  local enabled path_cfg log_path log_dir
  enabled="$(cfg events.enabled)"
  [ "$enabled" = "false" ] && return 0

  # Containment at the WRITER (mirrors talos-status.sh's refusal, fix round
  # of #517 / PR #527 review): a RELATIVE events.path whose normalized form
  # climbs out of the git common dir is refused -- one stderr note and a
  # skipped append, never a non-zero exit (the never-block contract). An
  # absolute events.path is still used as-is: the documented
  # hooks-writes-it / status-refuses-it asymmetry. The second cfg read is a
  # per-invocation cache hit (pipeline-cfg-cache.sh), not a second parse.
  path_cfg="$(cfg events.path)"
  case "$path_cfg" in
    /*|'') : ;;
    *)
      if _events_path_leaves_common "$path_cfg"; then
        echo "pipeline-hooks: events.path '$path_cfg' leaves the git common dir -- appending skipped" >&2
        return 0
      fi
      ;;
  esac

  log_path="$(_events_log_path)"
  if [ -z "$log_path" ]; then
    echo "pipeline-hooks: events log path could not be resolved -- skipping" >&2
    return 0
  fi

  log_dir="$(dirname "$log_path")"
  if ! mkdir -p "$log_dir" 2>/dev/null; then
    echo "pipeline-hooks: could not create events log directory ($log_dir) -- skipping" >&2
    return 0
  fi

  if ! printf '%s\n' "$json_line" >> "$log_path" 2>/dev/null; then
    echo "pipeline-hooks: could not write to events log ($log_path) -- skipping" >&2
  fi
  return 0
}

# _validate_nonneg_int <flag_label> <raw_value> -> prints <raw_value> back out
# when it is empty (not supplied) or a valid non-negative integer; otherwise
# prints nothing and writes one stderr note. Used for --tokens/--tool-uses
# (#202): a bad value must degrade to null in the payload, never abort
# post_stage's always-exit-0 contract.
_validate_nonneg_int() {
  local flag_label="$1" raw="$2"
  [ -z "$raw" ] && return 0
  case "$raw" in
    ''|*[!0-9]*)
      echo "pipeline-hooks: --$flag_label value '$raw' is not a non-negative integer -- using null" >&2
      return 0
      ;;
  esac
  printf '%s' "$raw"
}

# _hooks_run <hook_cmd> <timeout_s> <stdin_json> <role> <issue> <worktree>
# Runs <hook_cmd> with <stdin_json> on stdin under talos_bounded and sets:
#   _HOOKS_RUN_RC   the command's exit code, or non-zero if it was killed at the
#                   timeout (both mean "no-op" to the caller, on purpose)
#   _HOOKS_RUN_OUT  captured stdout, only populated when _HOOKS_RUN_RC = 0
_hooks_run() {
  local hook_cmd="$1" timeout_s="$2" stdin_json="$3"
  local role="$4" issue="$5" worktree="$6"

  _HOOKS_RUN_RC=1
  _HOOKS_RUN_OUT=""

  local in_file out_file
  in_file="$(mktemp "${TMPDIR:-/tmp}/talos-hook-in.XXXXXX" 2>/dev/null)" || {
    echo "pipeline-hooks: hook skipped (mktemp failed)" >&2
    return 0
  }
  out_file="$(mktemp "${TMPDIR:-/tmp}/talos-hook-out.XXXXXX" 2>/dev/null)" || {
    rm -f "$in_file"
    echo "pipeline-hooks: hook skipped (mktemp failed)" >&2
    return 0
  }
  printf '%s' "$stdin_json" > "$in_file"

  TALOS_ROLE="$role" TALOS_ISSUE_NUMBER="$issue" TALOS_WORKTREE_PATH="$worktree" \
    talos_bounded "$timeout_s" sh -c "$hook_cmd" < "$in_file" > "$out_file" 2>/dev/null

  _HOOKS_RUN_RC="$_BOUNDED_RC"
  [ "$_BOUNDED_RC" -eq 0 ] && _HOOKS_RUN_OUT="$(cat "$out_file" 2>/dev/null)"
  rm -f "$in_file" "$out_file"
  return 0
}

# pre_dispatch ROLE ISSUE [PR] [WORKTREE_PATH] [FILES_HINT...]
pre_dispatch() {
  local role="${1:-}" issue="${2:-}" pr="${3:-}" worktree="${4:-}"
  local _shift_n=$(( $# >= 4 ? 4 : $# ))
  shift "$_shift_n" 2>/dev/null || true
  local files_hint=("$@")

  local hook_cmd
  hook_cmd="$(cfg hooks.pre_dispatch)"
  if [ -z "$hook_cmd" ]; then
    return 0
  fi

  local timeout_s
  timeout_s="$(_hooks_timeout_s)"

  local repo base_branch
  repo="$(_talos_repo)"
  base_branch="$(cfg base_branch)"

  # ── Build the stdin JSON via python3 json.dumps (never string-concat) ──────
  local stdin_json
  stdin_json="$(TALOS_HOOK_ROLE="$role" TALOS_HOOK_ISSUE="$issue" TALOS_HOOK_PR="$pr" \
    TALOS_HOOK_REPO="$repo" TALOS_HOOK_BASE="$base_branch" TALOS_HOOK_WT="$worktree" \
    python3 -I -c '
import json
import os
import sys


def _int_or_none(raw):
    raw = (raw or "").strip()
    if raw == "":
        return None
    try:
        return int(raw)
    except ValueError:
        return raw


payload = {
    "role": os.environ.get("TALOS_HOOK_ROLE", ""),
    "issue": _int_or_none(os.environ.get("TALOS_HOOK_ISSUE")),
    "pr": _int_or_none(os.environ.get("TALOS_HOOK_PR")),
    "repo": os.environ.get("TALOS_HOOK_REPO", ""),
    "base_branch": os.environ.get("TALOS_HOOK_BASE", ""),
    "worktree_path": os.environ.get("TALOS_HOOK_WT", ""),
    "files_hint": sys.argv[1:],
}
json.dump(payload, sys.stdout)
' ${files_hint[@]+"${files_hint[@]}"})"

  _hooks_run "$hook_cmd" "$timeout_s" "$stdin_json" "$role" "$issue" "$worktree"

  if [ "$_HOOKS_RUN_RC" -ne 0 ]; then
    echo "pipeline-hooks: hooks.pre_dispatch exited non-zero or timed out (rc=$_HOOKS_RUN_RC) -- skipping" >&2
    return 0
  fi
  if [ -z "$_HOOKS_RUN_OUT" ]; then
    echo "pipeline-hooks: hooks.pre_dispatch produced no output -- skipping" >&2
    return 0
  fi

  printf '## Context\n%s\n---\n' "$_HOOKS_RUN_OUT"
  return 0
}

# Length cap (characters) shared by --summary, --summary - and --summary-file.
_HOOKS_SUMMARY_MAX=4096

# _hooks_usage -- the usage text, shared by the bad-verb and missing-value exits.
_hooks_usage() {
  echo "Usage: pipeline-hooks.sh pre_dispatch <role> <issue> [<pr>] [<worktree_path>] [files_hint...]" >&2
  echo "       pipeline-hooks.sh stage_start <role> <issue> [--pr N] [--no-title]" >&2
  echo "       pipeline-hooks.sh stage_effect <role> <issue> <pr> <effect> <state>" >&2
  echo "       pipeline-hooks.sh stage_interrupted <role> <issue> --attempt-index N [--pr N] [--runner R] [--duration-s N] [--writes F] [--qa-results F]" >&2
  echo "       pipeline-hooks.sh run_end <stop line> [--issue N]" >&2
  echo "       pipeline-hooks.sh hand_note <kind> [--issue N] [--pr M] [--role R] < body" >&2
  echo "       pipeline-hooks.sh hand_event <event> <role> <issue> [--pr N] [--sha S] [--verdict V] [--once]" >&2
  echo "       pipeline-hooks.sh finding_outcome <role> <issue> --pr N --prev-file F --now-file F [--reply-file F]" >&2
  echo "       pipeline-hooks.sh score_event <issue> --pr N --scorer S --label L --score X [--pass-score P] [--model M] [--runner R] [--stage-profile P] [--rationale R] [--sha S]" >&2
  echo "       pipeline-hooks.sh post_stage <event> <role> <issue> [--pr N] [--sha S] [--verdict V] [--summary \"...\" | --summary - | --summary-file F] [--details-file F] [--attempt stage:count:total] [--duration-s N] [--tokens N] [--tool-uses N] [--ci-runs N] [--model M] [--runner R] [--effort E] [--input-tokens N] [--output-tokens N] [--cache-write-tokens N] [--cache-read-tokens N] [--pool api|plan] [--batch-size N] [--attempt-index N]" >&2
}

# _hooks_need_value OPTION ARGC -- exit 2 with usage when a value-taking
# option is the last argument.
_hooks_need_value() {
  if [ "$2" -lt 2 ]; then
    echo "pipeline-hooks: $1 needs a value" >&2
    _hooks_usage
    exit 2
  fi
}

# post_stage EVENT ROLE ISSUE [--pr N] [--sha S] [--verdict V] [--summary S]
#            [--summary-file F] [--details-file F] [--attempt stage:count:total] [--duration-s N]
#            [--tokens N] [--tool-uses N] [--ci-runs N] [--model M] [--runner R]
#            [--input-tokens N] [--output-tokens N] [--cache-write-tokens N] [--cache-read-tokens N]
#            [--pool api|plan] [--batch-size N] [--effort E] [--attempt-index N]
# --runner R (#418): the runner the stage actually ran on. pipeline-agent.sh
# passes it only for a stage that ran on a failover-chain runner; the event's
# runner is then R and its model is null (a fallback runner uses its own
# default model) unless --model is given. Without the flag nothing changes.
# Event "failover" (#418) is recorded under role "orchestrator", like
# "budget-blocked", so it never counts as an unrecorded stage run.
post_stage() {
  local event="${1:-}" role="${2:-}" issue="${3:-}"
  local _shift_n=$(( $# >= 3 ? 3 : $# ))
  shift "$_shift_n" 2>/dev/null || true

  local pr="" sha="" verdict="" summary="" details_file="" attempt="" duration_s="" tokens="" tool_uses="" ci_runs="" model_arg="" runner_arg=""
  local summary_file="" summary_stdin=0
  local input_tokens="" output_tokens="" cache_write_tokens="" cache_read_tokens="" pool="" batch_size="" ci_gate=""
  local effort="" effort_set="" attempt_index=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --pr|--sha|--verdict|--summary|--summary-file|--details-file|--attempt|--attempt-index|--duration-s|--tokens|--tool-uses|--ci-runs|--model|--runner|--input-tokens|--output-tokens|--cache-write-tokens|--cache-read-tokens|--pool|--batch-size|--ci|--effort)
        # A value flag as the last argument used to loop forever (`shift 2`
        # with one argument left shifts nothing): exit 2 with usage instead.
        _hooks_need_value "$1" $#
        ;;
    esac
    case "$1" in
      --pr) pr="$2"; shift 2 ;;
      --sha) sha="$2"; shift 2 ;;
      --verdict) verdict="$2"; shift 2 ;;
      --summary)
        # `--summary -` reads the summary from stdin (never put free text
        # in a command line); a later --summary / --summary-file wins.
        summary="$2"; summary_file=""; summary_stdin=0
        [ "$2" != "-" ] || summary_stdin=1
        shift 2 ;;
      --summary-file) summary_file="$2"; summary=""; summary_stdin=0; shift 2 ;;
      --details-file) details_file="$2"; shift 2 ;;
      --attempt) attempt="$2"; shift 2 ;;
      --attempt-index) attempt_index="$2"; shift 2 ;;
      --duration-s) duration_s="$2"; shift 2 ;;
      --tokens) tokens="$2"; shift 2 ;;
      --tool-uses) tool_uses="$2"; shift 2 ;;
      --ci-runs) ci_runs="$2"; shift 2 ;;
      --model) model_arg="$2"; shift 2 ;;
      --runner) runner_arg="$2"; shift 2 ;;
      --input-tokens) input_tokens="$2"; shift 2 ;;
      --output-tokens) output_tokens="$2"; shift 2 ;;
      --cache-write-tokens) cache_write_tokens="$2"; shift 2 ;;
      --cache-read-tokens) cache_read_tokens="$2"; shift 2 ;;
      --pool) pool="$2"; shift 2 ;;
      --batch-size) batch_size="$2"; shift 2 ;;
      --ci) ci_gate="$2"; shift 2 ;;
      --effort) effort="$2"; effort_set=1; shift 2 ;;
      *) shift ;;
    esac
  done

  # --summary - / --summary-file: read at most the cap in bytes, then cap the
  # characters, so every summary source shares one length limit.
  if [ "$summary_stdin" = "1" ]; then
    summary="$(head -c "$((_HOOKS_SUMMARY_MAX * 4))")"
  elif [ -n "$summary_file" ]; then
    if [ -f "$summary_file" ]; then
      # Redirection, never a path argument: a path starting with `-` is not
      # parsed as an option, and the file is opened exactly once.
      summary="$(head -c "$((_HOOKS_SUMMARY_MAX * 4))" < "$summary_file")"
    else
      echo "pipeline-hooks: --summary-file '$summary_file' is not a file -- using an empty summary" >&2
    fi
  fi
  summary="${summary:0:_HOOKS_SUMMARY_MAX}"

  # #202: --tokens/--tool-uses are validated non-negative integers -- an
  # invalid value becomes empty here (-> null in the payload below) with one
  # stderr note; missing (never supplied) is already empty and silent.
  tokens="$(_validate_nonneg_int tokens "$tokens")"
  tool_uses="$(_validate_nonneg_int tool-uses "$tool_uses")"
  ci_runs="$(_validate_nonneg_int ci-runs "$ci_runs")"
  # #604: the usage split; an invalid value drops that one key (see the header).
  input_tokens="$(_validate_nonneg_int input-tokens "$input_tokens")"
  output_tokens="$(_validate_nonneg_int output-tokens "$output_tokens")"
  cache_write_tokens="$(_validate_nonneg_int cache-write-tokens "$cache_write_tokens")"
  cache_read_tokens="$(_validate_nonneg_int cache-read-tokens "$cache_read_tokens")"
  # #930: the merge-queue batch size; an invalid value drops the key.
  batch_size="$(_validate_nonneg_int batch-size "$batch_size")"
  # #1081: the CI gate of a queued PR; anything but pr or candidate drops the key.
  case "$ci_gate" in
    ''|pr|candidate) ;;
    *) echo "pipeline-hooks: --ci value is not pr or candidate -- leaving it out" >&2; ci_gate="" ;;
  esac
  # #1132: the effort the stage ran with; anything outside the config enum reads
  # as unknown (null).
  case "$effort" in
    ''|low|medium|high|max) ;;
    *) echo "pipeline-hooks: --effort value is not low, medium, high or max -- the event records null" >&2; effort="" ;;
  esac
  # #616: the pool that paid; anything but api or plan drops the key.
  case "$pool" in
    ''|api|plan) ;;
    *) echo "pipeline-hooks: --pool value is not api or plan -- leaving it out" >&2; pool="" ;;
  esac

  local hook_cmd
  hook_cmd="$(cfg hooks.post_stage)"

  local repo
  repo="$(_talos_repo)"

  local model runner
  runner="$(cfg agents.runner)"
  # #418: a stage that ran on a failover-chain runner names that runner.
  [ -z "$runner_arg" ] || runner="$(printf '%s' "$runner_arg" | LC_ALL=C tr -d '\000-\037\177')"
  # #379: the model the stage ran with. --model (the spawn `model:` the
  # orchestrator passed) wins. Otherwise a re-stamp verdict follows the
  # restamp_model chain the orchestrator spawned with (skills/pipeline/SKILL.md
  # restamp_model): role restamp -> global restamp -> role model ->
  # agents.model. Any other verdict: role model -> agents.model. Empty stays
  # empty, which the payload records as null ("session default").
  model="$(printf '%s' "$model_arg" | LC_ALL=C tr -d '\000-\037\177')"
  model="${model:0:100}"
  # A model outside [A-Za-z0-9._:-]+ is dropped (one stderr line); the hook
  # still fires, with the configured model chain below as the fallback.
  case "$model" in
    *[!A-Za-z0-9._:-]*)
      echo "pipeline-hooks: --model value is outside [A-Za-z0-9._:-] -- ignoring it" >&2
      model=""
      ;;
  esac
  if [ -z "$model" ]; then
    case "$verdict" in
      RESTAMP_PASS|RESTAMP_FAIL)
        model="$(cfg "agents.roles.$role.restamp_model")"
        [ -n "$model" ] || model="$(cfg agents.restamp_model)"
        ;;
    esac
  fi
  if [ -z "$runner_arg" ]; then
    [ -n "$model" ] || model="$(cfg "agents.roles.$role.model")"
    [ -n "$model" ] || model="$(cfg agents.model)"
  fi

  local details=""
  [ -n "$details_file" ] && [ -f "$details_file" ] && details="$(cat "$details_file")"

  local ts
  ts="$(python3 -I -c 'import datetime; print(datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))')"

  local attempt_stage="" attempt_count="" attempt_total=""
  if [ -n "$attempt" ]; then
    attempt_stage="${attempt%%:*}"
    local _rest="${attempt#*:}"
    attempt_count="${_rest%%:*}"
    attempt_total="${_rest#*:}"
  fi

  # ── Build the stdin JSON via python3 json.dumps (never string-concat) ──────
  local stdin_json
  _hooks_dispatch_context
  if [ -z "$TALOS_HOOK_RUN" ] || [ -z "$TALOS_HOOK_DISPATCH" ] || ! [[ "$attempt_index" =~ ^[1-9][0-9]{0,14}$ ]]; then
    attempt_index=""
  fi
  stdin_json="$(TALOS_HOOK_EVENT="$event" TALOS_HOOK_ROLE="$role" TALOS_HOOK_ISSUE="$issue" \
    TALOS_HOOK_ATTEMPT_INDEX="$attempt_index" \
    TALOS_HOOK_PR="$pr" TALOS_HOOK_REPO="$repo" TALOS_HOOK_SHA="$sha" \
    TALOS_HOOK_VERDICT="$verdict" TALOS_HOOK_SUMMARY="$summary" TALOS_HOOK_DETAILS="$details" \
    TALOS_HOOK_ATTEMPT_STAGE="$attempt_stage" TALOS_HOOK_ATTEMPT_COUNT="$attempt_count" \
    TALOS_HOOK_ATTEMPT_TOTAL="$attempt_total" TALOS_HOOK_MODEL="$model" TALOS_HOOK_RUNNER="$runner" \
    TALOS_HOOK_DURATION="$duration_s" TALOS_HOOK_TOKENS="$tokens" TALOS_HOOK_TOOL_USES="$tool_uses" \
    TALOS_HOOK_CI_RUNS="$ci_runs" TALOS_HOOK_TS="$ts" \
    TALOS_HOOK_INPUT_TOKENS="$input_tokens" TALOS_HOOK_OUTPUT_TOKENS="$output_tokens" \
    TALOS_HOOK_CACHE_WRITE_TOKENS="$cache_write_tokens" TALOS_HOOK_CACHE_READ_TOKENS="$cache_read_tokens" \
    TALOS_HOOK_POOL="$pool" TALOS_HOOK_BATCH_SIZE="$batch_size" TALOS_HOOK_CI="$ci_gate" \
    TALOS_HOOK_EFFORT="$effort" TALOS_HOOK_EFFORT_SET="$effort_set" \
    python3 -I -c '
import json
import os
import sys


def _int_or_none(raw):
    raw = (raw or "").strip()
    if raw == "":
        return None
    try:
        return int(raw)
    except ValueError:
        return raw


attempt = None
_stage = os.environ.get("TALOS_HOOK_ATTEMPT_STAGE", "")
if _stage:
    attempt = {
        "stage": _stage,
        "count": _int_or_none(os.environ.get("TALOS_HOOK_ATTEMPT_COUNT")),
        "total": _int_or_none(os.environ.get("TALOS_HOOK_ATTEMPT_TOTAL")),
    }

payload = {
    "event": os.environ.get("TALOS_HOOK_EVENT", ""),
    "role": os.environ.get("TALOS_HOOK_ROLE", ""),
    "issue": _int_or_none(os.environ.get("TALOS_HOOK_ISSUE")),
    "pr": _int_or_none(os.environ.get("TALOS_HOOK_PR")),
    "repo": os.environ.get("TALOS_HOOK_REPO", ""),
    "sha": os.environ.get("TALOS_HOOK_SHA") or None,
    "verdict": os.environ.get("TALOS_HOOK_VERDICT") or None,
    "summary": os.environ.get("TALOS_HOOK_SUMMARY", ""),
    "details": os.environ.get("TALOS_HOOK_DETAILS", ""),
    "attempt": attempt,
    "model": os.environ.get("TALOS_HOOK_MODEL") or None,
    "runner": os.environ.get("TALOS_HOOK_RUNNER") or None,
    "duration_s": _int_or_none(os.environ.get("TALOS_HOOK_DURATION")),
    "tokens": _int_or_none(os.environ.get("TALOS_HOOK_TOKENS")),
    "tool_uses": _int_or_none(os.environ.get("TALOS_HOOK_TOOL_USES")),
}
if os.environ["TALOS_HOOK_RUN"]:
    payload["run_id"] = os.environ["TALOS_HOOK_RUN"]
if payload["event"] in ("stage_attempt", "stage_complete") and os.environ["TALOS_HOOK_ATTEMPT_INDEX"]:
    payload["attempt_index"] = int(os.environ["TALOS_HOOK_ATTEMPT_INDEX"])
if os.environ["TALOS_HOOK_DISPATCH"] and (payload["event"] in ("stage_complete", payload["role"]) or "attempt_index" in payload):
    payload["dispatch_id"] = os.environ["TALOS_HOOK_DISPATCH"]
    if os.environ["TALOS_HOOK_INPUT_SHA"]:
        payload["input_sha"] = os.environ["TALOS_HOOK_INPUT_SHA"]
        if payload["event"] in ("stage_attempt", "stage_complete"):
            payload["sha"] = payload["sha"] or payload["input_sha"]
    if os.environ["TALOS_HOOK_INPUTS"]:
        payload["result_version"] = 1
        payload.update(zip(("base_sha", "spec_key", "policy_digest", "environment_digest"),
                           os.environ["TALOS_HOOK_INPUTS"].split(":")))
        if payload["event"] == payload["role"] and os.environ["TALOS_HOOK_RESULT"]:
            payload["result_digest"] = os.environ["TALOS_HOOK_RESULT"]
            payload["effect"] = os.environ["TALOS_HOOK_EFFECT"]
if payload["event"] == "qa" and payload["verdict"] == "FAIL" and os.environ.get("TALOS_QA_CI_PENDING") == "1":
    payload["reason"] = "ci-pending"
# #332: ci_runs only when supplied, so a payload without it is unchanged.
_ci_runs = _int_or_none(os.environ.get("TALOS_HOOK_CI_RUNS"))
if _ci_runs is not None:
    payload["ci_runs"] = _ci_runs
# #604: the usage split, each key only when supplied (same rule as ci_runs).
for _key in ("input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens"):
    _n = _int_or_none(os.environ.get("TALOS_HOOK_" + _key.upper()))
    if _n is not None:
        payload[_key] = _n
# #616: the pool that paid, only when supplied.
if os.environ.get("TALOS_HOOK_POOL"):
    payload["pool"] = os.environ["TALOS_HOOK_POOL"]
# #930: the merge-queue batch size, only when supplied (the ci_runs rule).
_batch = _int_or_none(os.environ.get("TALOS_HOOK_BATCH_SIZE"))
if _batch is not None:
    payload["batch_size"] = _batch
# #1081: which CI gate a queued PR waits on, only when supplied.
if os.environ.get("TALOS_HOOK_CI"):
    payload["ci"] = os.environ["TALOS_HOOK_CI"]
# #1132: the effort, only when --effort was given (null when it named none).
if os.environ.get("TALOS_HOOK_EFFORT_SET"):
    payload["effort"] = os.environ.get("TALOS_HOOK_EFFORT") or None
payload["ts"] = os.environ.get("TALOS_HOOK_TS", "")
json.dump(payload, sys.stdout)
')"

  # Local audit log (#183): written from the same payload regardless of
  # whether hooks.post_stage is configured -- independent concerns, see
  # _events_append.
  _events_append "$stdin_json"

  if [ -z "$hook_cmd" ]; then
    return 0
  fi

  local timeout_s
  timeout_s="$(_hooks_timeout_s)"

  _hooks_run "$hook_cmd" "$timeout_s" "$stdin_json" "$role" "$issue" ""

  if [ "$_HOOKS_RUN_RC" -ne 0 ]; then
    echo "pipeline-hooks: hooks.post_stage exited non-zero or timed out (rc=$_HOOKS_RUN_RC) -- skipping" >&2
  fi
  return 0
}

# stage_start ROLE ISSUE [--pr N] [--no-title]: see the header.
stage_start() {
  local role="${1:-}" issue="${2:-}" pr="" title=1
  case "$role" in ''|*[!a-z-]*) _hooks_usage; exit 2 ;; esac
  case "$issue" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
  shift 2
  if [ "${1:-}" = "--pr" ]; then
    case "${2:-}" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
    pr="$2"
    shift 2
  fi
  [ "${1:-}" != "--no-title" ] || title=""
  _hooks_dispatch_context
  _hooks_stage_marker stage_start "$role" "$issue" "$pr"
  # #875: cache the issue's title for the project map, which makes no provider
  # call. Best effort: pipeline-meta.sh always exits 0 and a failed read is not
  # kept; nothing it prints reaches stdout.
  if [ -n "$title" ] && [ -f "$SCRIPT_DIR/pipeline-meta.sh" ]; then
    bash "$SCRIPT_DIR/pipeline-meta.sh" --repo "$(cfg vcs.repo)" issue-title "$issue" >/dev/null 2>&1 || true
  fi
}

stage_effect() {
  [ "$#" -eq 5 ] || { _hooks_usage; exit 2; }
  case "$1" in reviewer | security | adversarial | qa | docs) ;; *) _hooks_usage; exit 2 ;; esac
  [[ "$2" =~ ^[1-9][0-9]*$ && "$3" =~ ^[1-9][0-9]*$ ]] || { _hooks_usage; exit 2; }
  case "$5" in started | applied | failed) ;; *) _hooks_usage; exit 2 ;; esac
  # The driver may not have a decision yet. Use the explicit effect, not an
  # inherited decision or the runner status.
  local TALOS_RESULT_EFFECT="$4"
  _hooks_dispatch_context
  if [ -z "$TALOS_HOOK_RUN" ] || ! [[ "$TALOS_HOOK_DISPATCH" =~ ^[0-9]+(-[0-9]+)*$ ]] || [ -z "$TALOS_HOOK_RESULT" ]; then
    echo "pipeline-hooks: invalid stage effect or incomplete result identity -- skipping" >&2
    return 2
  fi
  _hooks_stage_marker stage_effect "$1" "$2" "$3" "$5"
}

# stage_interrupted ROLE ISSUE --attempt-index N [...]: see the header.
stage_interrupted() {
  local role="${1:-}" issue="${2:-}" pr=""
  local -x TALOS_ST_INDEX="" TALOS_ST_RUNNER="" TALOS_ST_DURATION="" TALOS_ST_WRITES="" TALOS_ST_QA=""
  case "$role" in ''|*[!a-z-]*) _hooks_usage; exit 2 ;; esac
  [[ "$issue" =~ ^[1-9][0-9]*$ ]] || { _hooks_usage; exit 2; }
  shift 2
  while [ $# -gt 0 ]; do
    _hooks_need_value "$1" $#
    case "$1" in
      --pr) [[ "$2" =~ ^[1-9][0-9]*$ ]] || { _hooks_usage; exit 2; }; pr="$2" ;;
      --attempt-index) TALOS_ST_INDEX="$2" ;;
      --runner) case "$2" in ''|*[!a-z]*) _hooks_usage; exit 2 ;; esac; TALOS_ST_RUNNER="$2" ;;
      --duration-s) TALOS_ST_DURATION="$(_validate_nonneg_int duration-s "$2")" ;;
      --writes) TALOS_ST_WRITES="$2" ;;
      --qa-results) TALOS_ST_QA="$2" ;;
      *) _hooks_usage; exit 2 ;;
    esac
    shift 2
  done
  _hooks_dispatch_context
  if [ -z "$TALOS_HOOK_RUN" ] || [ -z "$TALOS_HOOK_DISPATCH" ] || ! [[ "$TALOS_ST_INDEX" =~ ^[1-9][0-9]{0,14}$ ]]; then
    echo "pipeline-hooks: interrupted attempt has no complete identity -- skipping" >&2
    return 0
  fi
  _hooks_stage_marker stage_interrupted "$role" "$issue" "$pr"
}

_hooks_stage_marker() {
  local json
  json="$(TALOS_ST_EVENT="$1" TALOS_ST_STAGE="$2" TALOS_ST_ISSUE="$3" TALOS_ST_PR="$4" TALOS_ST_STATE="${5:-}" python3 -I -c '
import datetime, json, os
e = os.environ
record = {
    "event": e["TALOS_ST_EVENT"], "role": "orchestrator", "stage": e["TALOS_ST_STAGE"],
    "issue": int(e["TALOS_ST_ISSUE"]), "pr": int(e["TALOS_ST_PR"]) if e["TALOS_ST_PR"] else None,
    "ts": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
}
for k, name in (("run_id", "TALOS_HOOK_RUN"), ("dispatch_id", "TALOS_HOOK_DISPATCH"), ("input_sha", "TALOS_HOOK_INPUT_SHA")):
    if e[name]:
        record[k] = e[name]
if e["TALOS_HOOK_INPUTS"]:
    record["result_version"] = 1
    record.update(zip(("base_sha", "spec_key", "policy_digest", "environment_digest"),
                      e["TALOS_HOOK_INPUTS"].split(":")))
if record["event"] == "stage_effect":
    record.update(effect=e["TALOS_HOOK_EFFECT"], state=e["TALOS_ST_STATE"], result_digest=e["TALOS_HOOK_RESULT"])
if record["event"] == "stage_interrupted":
    import re, stat
    # The stage could write these files: open no link or device, read a bounded
    # prefix, and keep only words from a fixed vocabulary, never its text.
    def observed(path):
        if not path:
            return None
        try:
            fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            try:
                if not stat.S_ISREG(os.fstat(fd).st_mode):
                    return None
                return os.read(fd, 65536).decode("utf-8", "replace").splitlines()
            finally:
                os.close(fd)
        except OSError:
            return None
    VERBS = {"comment-issue", "comment-pr", "edit-pr-body", "create-pr", "create-issue", "post-approval",
             "post-verdict", "approve-pr", "merge-pr", "close-issue", "record-attempt"}
    writes, results = observed(e["TALOS_ST_WRITES"]), observed(e["TALOS_ST_QA"])
    found = [re.match(r"AC[0-9]{1,4} (?:PASS|FAIL|prose)(?= |$)", line) for line in results or ()]
    record.update(
        attempt_index=int(e["TALOS_ST_INDEX"]), runner=e["TALOS_ST_RUNNER"] or None,
        duration_s=int(e["TALOS_ST_DURATION"]) if e["TALOS_ST_DURATION"] else None, verified=False,
        observed_writes=None if writes is None else sorted(VERBS.intersection(writes)),
        observed_criteria=None if results is None else [m.group(0) for m in found if m][:50])
print(json.dumps(record))
')" || return 0
  _events_append "$json"
}

# handoffs STATE_FILE [--leased CSV] [--qa-after-ci]: see the header.
handoffs() {
  local state="${1:-}" log lines line
  [ -n "$state" ] || { _hooks_usage; exit 2; }
  shift
  [ "$(cfg events.enabled)" != "false" ] || return 0
  log="$(_events_log_path)" && [ -n "$log" ] || return 0
  lines="$(python3 -I "$SCRIPT_DIR/talos_throughput.py" handoffs "$state" --log "$log" \
    --repo "$(_talos_repo)" "$@")" || return 0
  case " $* " in *" --list "*) [ -z "$lines" ] || printf '%s\n' "$lines"; return 0 ;; esac
  while IFS= read -r line; do
    [ -z "$line" ] || _events_append "$line"
  done <<< "$lines"
}

# run_end STOP_LINE [--issue N]: see the header.
run_end() {
  local line="${1:-}" issue=""
  [ -n "$line" ] || { _hooks_usage; exit 2; }
  shift
  if [ "${1:-}" = "--issue" ]; then
    case "${2:-}" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
    issue="$2"
  fi
  _hooks_dispatch_context
  _events_append "$(TALOS_RE_LINE="$line" TALOS_RE_ISSUE="$issue" TALOS_RE_REPO="$(_talos_repo)" TALOS_RE_SCRIPTS="$SCRIPT_DIR" python3 -I -c '
import datetime, json, os, sys
e = os.environ
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, e["TALOS_RE_SCRIPTS"])
from talos_events import digits
words = {}
for w in e["TALOS_RE_LINE"].split():
    k, eq, v = w.partition("=")
    if eq and k not in words:
        words[k] = v
def text(k):
    return words.get(k) or None
issue = digits(words.get("issue")) or digits(e["TALOS_RE_ISSUE"])
print(json.dumps({
    "event": "run_end", "role": "orchestrator", "stage": text("role"),
    **({"run_id": e["TALOS_HOOK_RUN"]} if e["TALOS_HOOK_RUN"] else {}),
    "issue": issue, "pr": digits(words.get("pr")), "repo": e["TALOS_RE_REPO"] or None,
    "verdict": text("verdict"), "reason": text("reason"), "detail": text("detail"),
    "line": e["TALOS_RE_LINE"][:1024],
    "ts": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
}))
')"
}

# hand_note KIND [--issue N] [--pr M] [--role R], body on stdin: see the header.
hand_note() {
  local kind="${1:-}" issue="" pr="" role=""
  case "$kind" in
    spec-revised|approval-posted|unblocked|relabelled|code-pushed) ;;
    *) _hooks_usage; exit 2 ;;
  esac
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --issue|--pr)
        case "${2:-}" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
        if [ "$1" = "--issue" ]; then issue="$2"; else pr="$2"; fi
        shift 2 ;;
      --role)
        case "${2:-}" in reviewer|security|qa|docs|adversarial) role="$2" ;; *) _hooks_usage; exit 2 ;; esac
        shift 2 ;;
      *) _hooks_usage; exit 2 ;;
    esac
  done
  # python3 reads the body straight from stdin, so it never passes through a
  # shell word or an environment variable; json.dumps keeps the line one line.
  _events_append "$(TALOS_HN_KIND="$kind" TALOS_HN_ISSUE="$issue" TALOS_HN_PR="$pr" TALOS_HN_ROLE="$role" \
    TALOS_HN_REPO="$(_talos_repo)" python3 -I -c '
import datetime, json, os, sys
e = os.environ
text = sys.stdin.buffer.read(4096).decode("utf-8", "replace")
body = text.encode("utf-8")[:500].decode("utf-8", "ignore")
note = {
    "event": "hand_note", "role": "orchestrator", "kind": e["TALOS_HN_KIND"],
    "repo": e["TALOS_HN_REPO"],
    "issue": int(e["TALOS_HN_ISSUE"]) if e["TALOS_HN_ISSUE"] else None,
    "pr": int(e["TALOS_HN_PR"]) if e["TALOS_HN_PR"] else None,
    "body": body or None,
    "ts": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
}
if e["TALOS_HN_ROLE"]:
    note["stage"] = e["TALOS_HN_ROLE"]
print(json.dumps(note))
')"
}

# hand_event EVENT ROLE ISSUE [--pr N] [--sha S] [--verdict V] [--once]: see the header.
hand_event() {
  local event="${1:-}" role="${2:-}" issue="${3:-}" pr="" sha="" verdict="" once=0
  case "$event:$role" in
    reviewer:reviewer|security:security|qa:qa|docs:docs|adversarial:adversarial|merged:orchestrator|pr-opened:orchestrator) ;;
    *) _hooks_usage; exit 2 ;;
  esac
  case "$issue" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
  shift 3
  while [ $# -gt 0 ]; do
    case "$1" in
      --pr)
        case "${2:-}" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
        pr="$2"; shift 2 ;;
      --sha)
        case "${2:-}" in ''|*[!0-9a-fA-F]*) _hooks_usage; exit 2 ;; esac
        sha="$2"; shift 2 ;;
      --verdict)
        case "${2:-}" in ''|*[!A-Za-z_-]*) _hooks_usage; exit 2 ;; esac
        verdict="$2"; shift 2 ;;
      --once) once=1; shift ;;
      *) _hooks_usage; exit 2 ;;
    esac
  done
  # --once: one event of this name per PR, whoever wrote the first.
  if [ "$once" -eq 1 ] && [ -n "$pr" ]; then
    TALOS_HE_LOG="$(_events_log_path 2>/dev/null)" TALOS_HE_EVENT="$event" TALOS_HE_PR="$pr" TALOS_HE_SCRIPTS="$SCRIPT_DIR" python3 -I -c '
import os, sys
e = os.environ
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, e["TALOS_HE_SCRIPTS"])
import talos_events
for r in talos_events.read_events(e["TALOS_HE_LOG"], kinds=(e["TALOS_HE_EVENT"],)):
    if str(r.get("pr")) == e["TALOS_HE_PR"]:
        sys.exit(0)
sys.exit(1)' && return 0
  fi
  _events_append "$(TALOS_HE_EVENT="$event" TALOS_HE_ROLE="$role" TALOS_HE_ISSUE="$issue" TALOS_HE_PR="$pr" \
    TALOS_HE_SHA="$sha" TALOS_HE_VERDICT="$verdict" TALOS_HE_REPO="$(_talos_repo)" python3 -I -c '
import datetime, json, os
e = os.environ
print(json.dumps({
    "event": e["TALOS_HE_EVENT"], "role": e["TALOS_HE_ROLE"], "issue": int(e["TALOS_HE_ISSUE"]),
    "pr": int(e["TALOS_HE_PR"]) if e["TALOS_HE_PR"] else None, "repo": e["TALOS_HE_REPO"],
    "sha": e["TALOS_HE_SHA"] or None, "verdict": e["TALOS_HE_VERDICT"] or None,
    "summary": "", "details": "", "attempt": None, "model": None, "runner": None,
    "duration_s": None, "tokens": None, "tool_uses": None,
    "source": "hand",
    "ts": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
}))
')"
}

# finding_outcome ROLE ISSUE --pr N --prev-file F --now-file F [--reply-file F]: see the header.
finding_outcome() {
  local role="${1:-}" issue="${2:-}" pr="" prev="" now="" reply="" out line
  case "$role" in reviewer|security|adversarial) ;; *) _hooks_usage; exit 2 ;; esac
  case "$issue" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --pr)
        case "${2:-}" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
        pr="$2"; shift 2 ;;
      --prev-file|--now-file|--reply-file)
        [ -n "${2:-}" ] || { _hooks_usage; exit 2; }
        case "$1" in --prev-file) prev="$2" ;; --now-file) now="$2" ;; *) reply="$2" ;; esac
        shift 2 ;;
      *) _hooks_usage; exit 2 ;;
    esac
  done
  [ -n "$pr" ] && [ -n "$prev" ] && [ -n "$now" ] || { _hooks_usage; exit 2; }
  local history=""
  if [[ "${TALOS_DISPATCH_SHA:-}" =~ ^[a-f0-9]{40}$ ]]; then
    [ "$(cfg events.enabled)" != false ] || return 0
    history="$(_events_log_path)" || return 0
  fi
  out="$(TALOS_FO_ROLE="$role" TALOS_FO_ISSUE="$issue" TALOS_FO_PR="$pr" \
    TALOS_FO_REPO="$(_talos_repo)" TALOS_FO_HISTORY="$history" \
    TALOS_FO_PREV="$prev" TALOS_FO_NOW="$now" TALOS_FO_REPLY="$reply" TALOS_FO_SCRIPTS="$SCRIPT_DIR" python3 -I -c '
import datetime, json, os, re, sys
e = os.environ
sys.dont_write_bytecode = True  # no __pycache__ in the install
sys.path.insert(0, e["TALOS_FO_SCRIPTS"])
import talos_events
def read(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            return f.read().splitlines()
    except OSError:
        return []
if e["TALOS_FO_HISTORY"]:
    from itertools import islice
    from talos_review import record
    try:
        replied = os.path.getmtime(e["TALOS_FO_REPLY"])
    except OSError:
        replied = 0.0
    rows = record(e["TALOS_FO_HISTORY"], e["TALOS_FO_REPO"], int(e["TALOS_FO_ISSUE"]),
                  int(e["TALOS_FO_PR"]), e["TALOS_FO_ROLE"], e["TALOS_DISPATCH_SHA"],
                  read(e["TALOS_FO_NOW"]), read(e["TALOS_FO_REPLY"]), replied)
    for row in islice(rows, 20):
        print(json.dumps(row))
    sys.exit(0)
IMPORTANT = re.compile(r"- \[Important\] (\S+):(\d+) — (.*)")
def findings(lines):
    return [(m.group(1), m.group(1) + ":" + m.group(2), m.group(3).strip())
            for m in (IMPORTANT.fullmatch(ln) for ln in lines) if m]
prev = findings(read(e["TALOS_FO_PREV"]))[:20]
cited = {path for path, _, _ in findings(read(e["TALOS_FO_NOW"]))}
known = {cit for _, cit, _ in prev}
CAUSES = talos_events.FINDING_CAUSES
marks = {}
if e["TALOS_FO_REPLY"]:
    for ln in read(e["TALOS_FO_REPLY"]):
        m = re.fullmatch(r"FINDING (\S+:\d+) (fixed|wrong|intentional|not-worth-it)(?: (\S+))?:[ \t]*(.*)", ln)
        if m and m.group(1) in known and m.group(1) not in marks:
            cause = m.group(3) if m.group(3) in CAUSES else None
            marks[m.group(1)] = (m.group(2), m.group(4).strip()[:200], cause)
ts = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
for path, cit, text in prev:
    outcome, note, cause = marks.get(cit, ("fixed", None, None))
    # a developer cannot claim fixed: the next message of the stage decides it
    if outcome == "fixed":
        outcome = "unclassified" if path in cited else "fixed"
    print(json.dumps({
        "event": "finding_outcome", "role": "orchestrator", "stage": e["TALOS_FO_ROLE"],
        "repo": e["TALOS_FO_REPO"],
        "issue": int(e["TALOS_FO_ISSUE"]), "pr": int(e["TALOS_FO_PR"]),
        "finding": cit, "text": text[:200], "outcome": outcome, "note": note or None,
        "cause": cause, "ts": ts,
    }))
')" || out=""
  # One append per event: each line is its own write, as every other event.
  while IFS= read -r line; do
    [ -z "$line" ] || _events_append "$line"
  done <<<"$out"
}

# score_event ISSUE --pr N --scorer S --label L --score X [--pass-score P] [--model M]
#               [--runner R] [--stage-profile P] [--rationale R] [--sha S]: see the header.
score_event() {
  local stage="" quality_batch="" judge_usage=""
  local issue="${1:-}" pr="" scorer="" label="" score="" pass_score="" model="" runner="" stage_profile="" rationale="" sha=""
  case "$issue" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --judge-usage) judge_usage=1; shift ;;
      --pr|--scorer|--label|--score|--pass-score|--model|--runner|--stage-profile|--rationale|--sha|--stage|--quality-batch)
        _hooks_need_value "$1" $#
        case "$1" in
          --pr)            case "$2" in ''|*[!0-9]*) _hooks_usage; exit 2 ;; esac; pr="$2" ;;
          --scorer)        case "$2" in ''|[!a-z]*|*[!a-z0-9-]*) _hooks_usage; exit 2 ;; esac; scorer="$2" ;;
          --label)         [ -n "$2" ] || { _hooks_usage; exit 2; }; label="$2" ;;
          --score)         score="$2" ;;
          --pass-score)    pass_score="$2" ;;
          --model)         model="$2" ;;
          --runner)        runner="$2" ;;
          --stage-profile) stage_profile="$2" ;;
          --stage)         [[ "$2" =~ ^[a-z][a-z0-9_-]*$ ]] || exit 2; stage="$2" ;;
          --quality-batch) [[ "$2" =~ ^[0-9a-fA-F]{32}$ ]] || exit 2; quality_batch="$2" ;;
          --rationale)     rationale="$2" ;;
          --sha)           sha="$2" ;;
        esac
        shift 2 ;;
      *) _hooks_usage; exit 2 ;;
    esac
  done
  [ -n "$pr" ] && [ -n "$scorer" ] && [ -n "$label" ] && [ -n "$score" ] || { _hooks_usage; exit 2; }
  if [ -n "$stage$quality_batch$judge_usage" ]; then
    [ -n "$stage" ] && [ -n "$quality_batch" ] && [[ "$issue" =~ ^[1-9][0-9]*$ && "$pr" =~ ^[1-9][0-9]*$ ]] || exit 2
    stage_profile="${stage_profile:-unknown}"
  fi
  local json
  # The score and the threshold are numbers in 0..1: anything else is a usage
  # error (exit 2), never a half-written event.
  json="$(TALOS_SE_ISSUE="$issue" TALOS_SE_PR="$pr" TALOS_SE_SCORER="$scorer" \
    TALOS_SE_LABEL="$label" TALOS_SE_SCORE="$score" TALOS_SE_PASS_SCORE="$pass_score" \
    TALOS_SE_MODEL="$model" TALOS_SE_RUNNER="$runner" TALOS_SE_STAGE_PROFILE="$stage_profile" \
    TALOS_SE_STAGE="$stage" TALOS_SE_BATCH="$quality_batch" TALOS_SE_USAGE="$judge_usage" \
    TALOS_SE_RATIONALE="$rationale" TALOS_SE_SHA="$sha" TALOS_SE_REPO="$(_talos_repo)" \
    python3 -I -c '
import datetime, json, os, re, sys
e = os.environ
def unit(name, required):
    raw = (e[name] or "").strip()
    if raw == "":
        if required:
            sys.exit(2)
        return None
    try:
        v = float(raw)
    except ValueError:
        sys.exit(2)
    if v != v or v < 0 or v > 1:
        sys.exit(2)
    return v
score = unit("TALOS_SE_SCORE", True)
pass_score = unit("TALOS_SE_PASS_SCORE", False)
rationale = " ".join(e["TALOS_SE_RATIONALE"].split())[:200]
event = {
    "event": "scorer", "role": "orchestrator", "issue": int(e["TALOS_SE_ISSUE"]),
    "pr": int(e["TALOS_SE_PR"]), "repo": e["TALOS_SE_REPO"], "sha": e["TALOS_SE_SHA"] or None,
    "verdict": e["TALOS_SE_LABEL"], "summary": rationale, "details": "",
    "attempt": None, "model": e["TALOS_SE_MODEL"] or None, "runner": e["TALOS_SE_RUNNER"] or None,
    "duration_s": None, "tokens": None, "tool_uses": None,
    "scorer": e["TALOS_SE_SCORER"], "score": score,
    "pass": pass_score is not None and score >= pass_score,
    "stage_profile": e["TALOS_SE_STAGE_PROFILE"] or "none",
    "ts": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
}
if e["TALOS_SE_BATCH"]:
    event.update(stage=e["TALOS_SE_STAGE"], quality_batch=e["TALOS_SE_BATCH"])
if e["TALOS_SE_USAGE"]:
    # One trusted-format marker per attempt. Never include diagnostics or
    # silently count unreported usage as zero, including on failover.
    keys = ("tokens", "input", "output", "cache_write", "cache_read")
    marker = re.compile(r"talos:usage runner=([a-z]+)" + "".join(
        " " + k + r"=(null|[0-9]{1,15})" for k in keys))
    attempts = []
    for line in sys.stdin:
        match = marker.fullmatch(line.rstrip("\r\n"))
        if match:
            runner, *counts = match.groups()
            attempts.append(counts)
    if attempts:
        if runner != event["runner"]:
            event.update(runner=runner, model=None)
        for key, values in zip(keys, zip(*attempts)):
            if "null" not in values:
                event["judge_" + key + ("" if key == "tokens" else "_tokens")] = sum(map(int, values))
print(json.dumps(event))
')" || { _hooks_usage; exit 2; }
  _events_append "$json"
}

VERB="${1:-}"
if [ "${TALOS_ROLE:-}" = scorer ] && [ "${TALOS_RESULT_READONLY:-}" = 1 ] &&
   [[ "${TALOS_QUALITY_BATCH:-}" =~ ^[a-fA-F0-9]{32}$ ]]; then
  # The scheduled judge has one dedicated score receipt. It is not a stage
  # dispatch and must not trigger project hooks or stage usage accounting.
  case "$VERB" in pre_dispatch|post_stage) exit 0 ;; esac
fi
case "$VERB" in
  stage_start)
    shift
    stage_start "$@"
    ;;
  stage_effect)
    shift
    stage_effect "$@"
    ;;
  stage_interrupted)
    shift
    stage_interrupted "$@"
    ;;
  run_end)
    shift
    run_end "$@"
    ;;
  handoffs)
    shift
    handoffs "$@"
    ;;
  hand_note)
    shift
    hand_note "$@"
    ;;
  hand_event)
    shift
    hand_event "$@"
    ;;
  finding_outcome)
    shift
    finding_outcome "$@"
    ;;
  score_event)
    shift
    score_event "$@"
    ;;
  pre_dispatch)
    shift
    pre_dispatch "$@"
    ;;
  post_stage)
    shift
    post_stage "$@"
    ;;
  *)
    _hooks_usage
    exit 2
    ;;
esac
