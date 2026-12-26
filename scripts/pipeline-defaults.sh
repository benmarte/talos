#!/usr/bin/env bash
# pipeline-defaults.sh -- the config schema table (#439, part of #437): every
# documented config key, its type and its default, in one place.
#
# Source this file (it defines functions and one variable, runs nothing).
# pipeline-config.sh and pipeline-cfg-cache.sh source it; nothing else should
# carry a copy of a default.
#
# Table format: TSV rows, one key per row, six tab-separated columns.
#
#   key   type   default   derived   env-override   scope
#
#   key           dot path; "*" stands for a dynamic segment
#                 (board.status_map.*, agents.roles.*.model, ...)
#   type          str | path | int | float | bool | enum | list | map | secret
#                 "secret" marks a key that holds a REFERENCE, `env:NAME`,
#                 never a value (#443, scripts/pipeline-secrets.sh): its
#                 default is always empty and a literal in the file is refused.
#                 "map" marks a structural row: its value is a mapping of
#                 ordinary config keys, never a value of its own, so it has no
#                 default and no env override (#1209).
#   default       the value used when the key is absent from every config
#                 layer, as `cfg KEY` / `pipeline-config.sh KEY` print it:
#                 bools are true/false, a list is its items joined by the
#                 two characters \n (decoded to newlines on output), empty
#                 means "empty string". For a derived key it stays empty.
#   derived       "derived" when the default is computed (from another key,
#                 git, the environment or a built-in list), so the table
#                 cannot state it; the caller keeps its own fallback. "-"
#                 otherwise.
#   env-override  name of an environment variable that overrides the key, or
#                 "-". It is the fourth config layer (#441): defaults, global
#                 file, repo file, then this variable when it is set and not
#                 empty. Only the already-documented per-key variables are
#                 listed; there is no generic TALOS_CFG_* mapping.
#   scope         "any" when the key may be set in the global file
#                 ($TALOS_HOME/talos.pipeline.*), "repo" when it describes one
#                 repository and is honoured only in the repo's own file (#441):
#                 a "repo" key found in the global file is dropped with one
#                 stderr note that names the key, never the value. The env
#                 variable of a "repo" key still applies (env is the last layer).
#                 "user" when it is one choice per machine (#1296): honoured
#                 from the global file's top level only, dropped with one note
#                 from the repo file and from a projects.<slug> section. A
#                 user-scoped "map" row (dashboard.remote, #1583) is dropped
#                 whole, with one note; its leaf rows name its keys.
#
#   Example row:  limits.warn_at<TAB>float<TAB>0.8<TAB>-<TAB>-<TAB>any
#
# Derived keys and where their default really comes from:
#   base_branch, repo, vcs.repo, board.owner   git remote / gh / other keys
#   agents.restamp_model, agents.restamp_effort, agents.roles.*.*
#                                              the chain role -> global ->
#                                              agents.model / agents.effort
#   merge.forbidden_files                      the built-in pattern list in
#                                              pipeline-vcs.sh
#   merge.approval_waiver_paths, merge.union_paths
#                                              built-in lists in the consumer
#   board.statuses.*, board.status_map.*      per-status values in the caller
#                                              (board.azure_states.<state> has
#                                              its own row for the four states
#                                              with a default; any other
#                                              state is empty)
#   pr.draft                                   scripts/pipeline-draft-check.sh
#                                              resolve (the one resolver, #435;
#                                              no second copy here)
#
# pr.ready_gate is not derived: off is its table default. The EFFECTIVE gate
# (qa-local only with pr.draft and roles.qa on) is `pipeline-draft-check.sh
# ready-gate` (#535), the one place that decides it.
#
# ci.parallel_with_qa is not derived either (true is its table default). The
# EFFECTIVE mode (also needs pr.draft, roles.qa, merge.required_checks and
# pr.ready_gate off) is `pipeline-draft-check.sh ci-parallel` (#836).
#
# execution.orchestrator is not derived either: code is its table default. The
# EFFECTIVE mode (llm also under vcs.provider file, which the code driver cannot
# run) is `talos.sh env`'s ORCHESTRATOR line (#602).
#
# verify.qa_mode is NOT derived here: pipeline-config.sh derives "ci" from
# merge.required_checks whenever a config file exists, so the table value
# (local) only answers when there is no config at all, where no check list
# exists and "local" is the derived value too.
#
# Lookup rule (see cfg in pipeline-cfg-cache.sh and pipeline-config.sh): a key
# that is set in a config layer wins; otherwise a caller-supplied default (even
# an empty one) wins; only a call with NO default argument falls back to this
# table. No script passes a literal default any more (#440,
# tests/test-callsite-literal-defaults.sh): a default is stated once, here, and
# tests/test-config-golden-defaults.sh pins every row.
#
# Bash 3.2 safe (no associative arrays, no ${var,,}); the lookups are plain
# parameter expansion, so a lookup spawns no process, python3 included.
# Tabs matter: keep a real tab between columns. tests/test-config-defaults-table.sh
# checks that every row has six fields.

# The split cache (_talos_defaults_split) is this process's own: drop anything
# an inherited environment preset, before any use (#483).
unset _TD_ROWS _TD_ROWS_SRC

IFS= read -r -d '' _TALOS_DEFAULTS_RAW <<'TALOS_Qz7vK2mXr9Lp' || true
base_branch	str		derived	PIPELINE_BASE_BRANCH	repo
repo	str		derived	-	repo
vcs.provider	enum	github	-	-	repo
vcs.source	enum	git	-	-	repo
vcs.tracker	enum		derived	-	repo
vcs.review	enum		derived	-	repo
vcs.ci	enum		derived	-	repo
vcs.repo	str		derived	PIPELINE_REPO	repo
vcs.token_env	str		-	-	any
vcs.token_command	str		-	-	any
vcs.commit_author	str		-	-	any
vcs.azure.org_url	str		-	-	repo
vcs.azure.project	str		-	-	repo
vcs.azure.work_item_type	str	Product Backlog Item	-	-	repo
vcs.azure.area_path	str		-	-	repo
vcs.file.source.path	path	plan.md	-	-	repo
board.enabled	bool	true	-	-	repo
board.stage_label	bool	false	-	-	repo
board.url	str		-	-	repo
board.project_number	int		-	PIPELINE_PROJECT_NUMBER	repo
board.owner	str		derived	PIPELINE_BOARD_OWNER	repo
board.token_command	str		-	-	any
board.status_field	str	Status	-	PIPELINE_STATUS_FIELD	repo
board.iteration_field	str		-	-	repo
board.statuses.*	str		derived	-	repo
board.status_map.*	str		derived	-	repo
board.azure_team	str		-	-	repo
board.azure_board	str		-	-	repo
board.azure_columns.*	str		-	-	repo
board.azure_states.ready	str	New	-	-	repo
board.azure_states.in_progress	str	Committed	-	-	repo
board.azure_states.in_review	str	Committed	-	-	repo
board.azure_states.done	str	Done	-	-	repo
board.azure_states.*	str		derived	-	repo
verify	list		-	-	repo
verify.commands	list		-	-	repo
verify.qa_mode	enum	local	-	-	repo
verify.targeted	bool	true	-	-	any
verify.ci_scope	enum	full	-	-	repo
verify.ci_covers	bool	true	-	-	repo
verify.targeted_commands	list		-	-	repo
verify.dev_tests	list		-	-	repo
verify.e2e	str		-	-	repo
verify.guide	str	VERIFY.md	-	-	repo
review.guide	str	REVIEW.md	-	-	repo
developer.checklist	str		-	-	repo
verify.e2e_artifacts.dir	str		-	-	repo
verify.e2e_artifacts.include	list		-	-	repo
verify.e2e_artifacts.max_files	int	12	-	-	repo
verify.e2e_artifacts.max_mb	int	25	-	-	repo
verify.walk.specs	list		-	-	repo
verify.walk.max_mb	int	50	-	-	repo
verify.walk.require_video	bool	false	-	-	repo
verify.walk.ui_paths	list		-	-	repo
verify.ready	list		-	-	repo
verify.teardown	list		-	-	repo
verify.ci_wait_s	int	900	-	-	any
verify.ci_requeue_stuck	bool	true	-	-	any
verify.timeout_ms	int	600000	-	-	any
tests.e2e_journeys	list		-	-	repo
tests.budget.max_test_to_prod_ratio	float	3	-	-	repo
tests.budget.free_test_lines	float	100	-	-	repo
tests.budget.forbid_ticket_named_files	bool	true	-	-	repo
tests.budget.forbid_ticket_named_funcs	bool		-	-	repo
tests.budget.browser_specs_only_for_journeys	bool		-	-	repo
tests.budget.override_label	str		-	-	repo
merge.auto	bool	true	-	-	any
merge.method	enum	squash	-	-	any
merge.required_checks	list		-	-	repo
merge.forbidden_files	list		derived	-	repo
merge.forbidden_files_replace	bool	false	-	-	repo
merge.forbidden_files_allow	list		-	-	repo
merge.approval_waiver_paths	list		derived	-	repo
merge.union_paths	list		derived	-	repo
merge.generated_paths	list		-	-	repo
merge.generate_command	str		-	-	repo
merge.auto_sync	bool	true	-	-	any
merge.require_current_base	bool	true	-	-	any
merge.queue	enum	off	-	-	any
merge.queue_ci	enum	pr	-	-	any
merge.queue_batch	int	1	-	-	any
merge.queue_parallel	int	1	-	-	any
merge.queue_branch_prefix	str	talos/queue/	-	-	any
merge.queue_timeout_s	int		derived	-	any
merge.queue_timeout_factor	int	2	-	-	any
merge.queue_retry	int	1	-	-	any
merge.queue_lock	enum	local	-	-	any
merge.queue_lock_ttl_s	int	600	-	-	any
merge.queue_solo_labels	list		-	-	any
merge.queue_solo_paths	list		-	-	any
merge.queue_precheck	str		-	-	repo
merge.queue_precheck_timeout_s	int	300	-	-	any
issues.label_filter	str	pipeline:ready	-	PIPELINE_LABEL_FILTER	repo
issues.skip_labels	list	pipeline:blocked\nwontfix	-	-	repo
issues.findings_label	str	talos:findings	-	-	any
issues.max_parallel	int	1	-	-	any
issues.assignee	str	self	-	-	any
issues.claim	bool	true	-	-	any
issues.prefer_current_sprint	bool	false	-	-	any
pipeline.consolidate_roles	bool	false	-	-	repo
pipeline.role_pilot_issue	int		-	-	repo
pipeline.role_pilot_issues	list		-	-	repo
pipeline.risk_areas	list		-	-	repo
pipeline.stages	list		-	-	repo
pipeline.stage_when.*	list		-	-	repo
identity.name	str		-	-	any
execution.isolation	enum	worktree	-	-	any
execution.worktree_warn_threshold	int	10	-	-	any
execution.orchestrator	enum	code	-	-	any
execution.context_budget_tokens	int	150000	-	-	any
roles.validator	bool	true	-	-	any
roles.pm	bool	true	-	-	any
roles.pm_skip_when_spec_present	bool	true	-	-	any
roles.qa	bool	true	-	-	any
roles.reviewer	bool	true	-	-	any
roles.security	bool	true	-	-	any
roles.adversarial	bool	false	-	-	any
roles.docs	bool	true	-	-	any
roles.docs_mode	enum	auto	-	-	any
roles.planner	bool	false	-	-	any
roles.designer	bool	false	-	-	any
roles.fix_on_first_findings	bool	false	-	-	any
roles.independent_risk	bool	false	-	-	repo
roles.required_when.*	list		-	-	repo
design.approval	enum	none	-	-	any
design.approvers	list		-	-	any
qa.unverifiable	enum	note	-	-	repo
qa.browser	enum	off	-	-	repo
docs.paths	list	README.md\ndocs/*\nscripts/pipeline-defaults.sh	-	-	any
comments.enabled	bool	true	-	-	any
comments.header	str	**Agent:** {role} (talos)	-	-	any
comments.templates_dir	path	templates/comments	-	-	any
notifications.slack_channel	str		-	PIPELINE_SLACK_CHANNEL	any
notifications.discord_channel	str		-	PIPELINE_DISCORD_CHANNEL	any
notifications.buzz_channel	str		-	PIPELINE_BUZZ_CHANNEL	any
notifications.buzz_relay	str		-	PIPELINE_BUZZ_RELAY	any
notifications.buzz_timeout_s	int	15	-	-	any
notifications.slack.webhook	secret		-	-	any
notifications.discord.webhook	secret		-	-	any
notifications.teams.webhook	secret		-	-	any
notifications.slack.bot_token	secret		-	-	any
notifications.discord.bot_token	secret		-	-	any
notifications.buzz.bot_key	secret		-	-	any
notifications.templates_dir	path	templates/notifications	-	-	any
notifications.threading	bool	true	-	-	any
notifications.events	list		-	-	any
notifications.cmd	str		-	-	any
notifications.cmd_timeout_s	int	10	-	-	any
agents.runner	enum	claude	-	-	any
agents.subagents	enum	auto	-	-	any
agents.runner_args	str		-	-	any
agents.runner_cmd	str		-	-	any
agents.claude_allowed_tools	list		-	-	any
agents.claude_permission_mode	enum		-	-	any
agents.model	str		-	-	any
agents.model_from	str		-	-	any
agents.model_match	str		-	-	any
agents.model_from_allow	list		-	-	any
agents.restamp_model	str		derived	-	any
agents.effort	enum		-	-	any
agents.restamp_effort	enum		derived	-	any
agents.roles.*.model	str		derived	-	any
agents.roles.*.runner	enum		derived	-	any
agents.roles.*.runner_cmd	str		derived	-	any
agents.roles.*.profile	str		derived	-	any
agents.roles.*.claude_allowed_tools	list		derived	-	any
agents.roles.*.claude_permission_mode	enum		derived	-	any
agents.roles.*.restamp_model	str		derived	-	any
agents.roles.*.effort	enum		derived	-	any
agents.roles.*.restamp_effort	enum		derived	-	any
agents.fallback	list		-	-	any
agents.roles.*.fallback	list		derived	-	any
agents.provider_down_s	int	900	-	-	any
agents.stage_timeout_s	int		-	-	any
agents.roles.*.stage_timeout_s	int		derived	-	any
agents.context_window	int		-	-	any
agents.roles.*.context_window	int		derived	-	any
agents.capture_usage	bool	true	-	-	any
agents.claude_api_credits	bool	false	-	-	any
agents.profile	str		-	TALOS_PROFILE	any
agents.mode	enum		-	-	any
projects.*	map		-	-	any
limits.max_fix_attempts	int	3	-	MAX_FIX_ATTEMPTS	any
limits.max_total_dispatches	int	8	-	-	any
limits.max_conflict_rounds	int	3	-	-	any
limits.same_area_rounds	int	2	-	-	any
limits.max_retries	int	5	-	-	any
limits.tokens_per_issue	int		-	-	any
limits.warn_at	float	0.8	-	-	any
spend.comment	bool	true	-	-	any
pr.draft	bool		derived	-	any
pr.ready_gate	enum	off	-	-	any
ci.parallel_with_qa	bool	true	-	-	any
ci.known_flakes	list		-	-	repo
markers.trusted_authors	list		-	-	repo
markers.verify_authors	bool	true	-	-	repo
hooks.pre_dispatch	str		-	-	any
hooks.post_stage	str		-	-	any
hooks.timeout_s	int	30	-	-	any
observers	list		-	-	repo
events.enabled	bool	true	-	-	any
events.path	path	talos/events.jsonl	-	-	any
map.enabled	bool	true	-	-	any
dashboard.autostart	bool	true	-	-	any
dashboard.port	int		-	-	user
dashboard.remote	map		-	-	user
dashboard.remote.port	int		-	-	user
dashboard.remote.team	str		-	-	user
dashboard.remote.aud	str		-	-	user
dashboard.remote.emails	list		-	-	user
dashboard.remote.certs_url	str		-	-	user
run.lanes_dir	path		-	-	any
run.max_lanes	int	4	-	-	any
run.on_wait	enum	exit	-	-	any
admission.mode	enum	static	-	-	any
admission.provider_slots	list		-	-	any
admission.verify_slots	int	0	-	-	any
retro.propose	bool	false	-	-	repo
retro.every_merges	int		-	-	repo
TALOS_Qz7vK2mXr9Lp
# Leading and trailing newline so every row can be matched as "\nKEY\t".
_TALOS_DEFAULTS_TSV=$'\n'"${_TALOS_DEFAULTS_RAW%$'\n'}"$'\n'

# _talos_defaults_row KEY -- find KEY's row (an exact key first, then a "*"
# template with the same number of segments) and set _TD_KEY (the matching
# table key), _TD_TYPE, _TD_DEFAULT (raw, still \n-encoded), _TD_DERIVED,
# _TD_ENV and _TD_SCOPE. Returns 1, with those empty, when the table has no such key.
_talos_defaults_row() {
  local _k="${1:-}" _rest _line _t _dots
  _TD_KEY="" _TD_TYPE="" _TD_DEFAULT="" _TD_DERIVED="" _TD_ENV="" _TD_SCOPE=""
  [ -n "$_k" ] || return 1
  case "$_TALOS_DEFAULTS_TSV" in
    *$'\n'"$_k"$'\t'*)
      # Bash 3.2's shortest-prefix removal over the whole table is
      # quadratic. Scan the rows already split by the integrity check.
      _talos_defaults_split
      for _t in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
        case "$_t" in
          "$_k"$'\t'*) _TD_KEY="$_k"; _line="${_t#*$'\t'}"; break ;;
        esac
      done
      [ -n "$_TD_KEY" ] || return 1
      ;;
    *)
      # Only the "*" template rows can match. Walking them as a pre-split array
      # (in table order, so the first match wins as before) replaces peeling the
      # whole ~16 KB table one row at a time, which copied the rest of the string
      # on every step and cost ~40 ms per lookup.
      _dots="${_k//[!.]/}"
      _line=""
      _talos_defaults_wild
      for _t in ${_TD_WILD[@]+"${_TD_WILD[@]}"}; do
        _rest="${_t#*$'\t'}"
        _t="${_t%%$'\t'*}"
        # shellcheck disable=SC2053  # $_t is deliberately a glob
        if [ "${_t//[!.]/}" = "$_dots" ] && [[ $_k == $_t ]]; then
          _TD_KEY="$_t"
          _line="$_rest"
          break
        fi
      done
      [ -n "$_TD_KEY" ] || return 1
      ;;
  esac
  _TD_TYPE="${_line%%$'\t'*}";    _line="${_line#*$'\t'}"
  _TD_DEFAULT="${_line%%$'\t'*}"; _line="${_line#*$'\t'}"
  _TD_DERIVED="${_line%%$'\t'*}"; _line="${_line#*$'\t'}"
  _TD_ENV="${_line%%$'\t'*}";     _line="${_line#*$'\t'}"
  _TD_SCOPE="$_line"
  return 0
}

# _talos_default KEY -- print KEY's table default (no trailing newline): empty
# for an unknown key and for a derived one (the caller keeps its own fallback).
_talos_default() {
  _talos_defaults_row "${1:-}" || return 0
  [ "$_TD_DERIVED" = "derived" ] && return 0
  printf '%s' "${_TD_DEFAULT//\\n/$'\n'}"
}

# _talos_defaults_split -- split the table into one array element per row
# (_TD_ROWS), once per process. The walkers below used to peel one row at a time
# off the front of the whole ~16 KB string (copying what was left on every step);
# word-splitting it once and looping over the array is linear, and cut each walk
# from ~30 ms to a few (#483). Newline is the only separator, so a row's empty
# columns (tab-separated) are untouched; a "*" in a key is never globbed.
_talos_defaults_split() {
  [ "${_TD_ROWS_SRC-x}" = "$_TALOS_DEFAULTS_TSV" ] && return 0
  local IFS=$'\n' _noglob=1
  case "$-" in *f*) _noglob=0 ;; esac
  set -f
  # shellcheck disable=SC2206  # the word-splitting is the point
  _TD_ROWS=($_TALOS_DEFAULTS_TSV)
  [ "$_noglob" -eq 0 ] || set +f
  _TD_ROWS_SRC="$_TALOS_DEFAULTS_TSV"
}

# _talos_defaults_wild -- the rows whose key is a "*" template (_TD_WILD), in
# table order, once per process.
_talos_defaults_wild() {
  [ "${_TD_WILD_SRC-x}" = "$_TALOS_DEFAULTS_TSV" ] && return 0
  _talos_defaults_split
  _TD_WILD=()
  local _r
  for _r in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
    case "${_r%%$'\t'*}" in *'*'*) _TD_WILD+=("$_r") ;; esac
  done
  _TD_WILD_SRC="$_TALOS_DEFAULTS_TSV"
}

# _talos_defaults_keys -- print every table key, one per line, in table order.
_talos_defaults_keys() {
  local _row
  _talos_defaults_split
  for _row in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
    printf '%s\n' "${_row%%$'\t'*}"
  done
}

# _talos_known_keys_json -- the table's keys as a JSON array of strings: the
# known-config-keys list pipeline-config.sh hands to its unknown-key check.
# Generated here so the list can never drift from the table.
_talos_known_keys_json() {
  local _row _out="[" _sep=$'\n  '
  _talos_defaults_split
  for _row in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
    _out="$_out$_sep\"${_row%%$'\t'*}\""
    _sep=$',\n  '
  done
  printf '%s\n]' "$_out"
}

# _talos_scope_env_json -- the rows that matter to the python loader as a JSON
# array of [key, scope, env-var] triples: every repo- or user-scoped key and
# every key that has an env override. pipeline-config.sh prepends it to the
# shared loader (_CFG_LOADER_PY) so the python side never carries its own copy
# of either list.
_talos_scope_env_json() {
  local _row _out="[" _sep=$'\n  ' _f _key _scope _env
  _talos_defaults_split
  for _row in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
    _key="${_row%%$'\t'*}"; _f="${_row#*$'\t'}"          # type default derived env scope
    _f="${_f#*$'\t'}"; _f="${_f#*$'\t'}"; _f="${_f#*$'\t'}"  # env scope
    _env="${_f%%$'\t'*}"; _scope="${_f#*$'\t'}"
    if [ "$_scope" != "any" ] || [ "$_env" != "-" ]; then
      _out="$_out$_sep[\"$_key\", \"$_scope\", \"$_env\"]"
      _sep=$',\n  '
    fi
  done
  printf '%s\n]' "$_out"
}

# _talos_env_guard -- unset a MAX_FIX_ATTEMPTS that is not an integer from 1 to
# 100, with one stderr line, before any layer reads it (#1151): it gates the
# attempt cap, so a bad value must leave the file or table cap in force. The line
# never spells the key in lower case: `talos.sh gate fix-round` reads that as the
# cap being reached.
_talos_env_guard() {
  case "${MAX_FIX_ATTEMPTS:-}" in
    "") return 0 ;;
    *[!0123456789]*|????*) ;;
    *) [ "$MAX_FIX_ATTEMPTS" -ge 1 ] && [ "$MAX_FIX_ATTEMPTS" -le 100 ] && return 0 ;;
  esac
  echo "pipeline-config: MAX_FIX_ATTEMPTS must be an integer from 1 to 100 -- ignoring it" >&2
  unset MAX_FIX_ATTEMPTS
}

# _talos_env_value KEY -- print the value of KEY's env override (no trailing
# newline) and return 0 when KEY has one and it is set and not empty; return 1
# otherwise. Pure shell, for the paths that run with no config file (no python3).
_talos_env_value() {
  _talos_defaults_row "${1:-}" || return 1
  case "$_TD_ENV" in -|"") return 1 ;; esac
  [ -n "${!_TD_ENV:-}" ] || return 1
  printf '%s' "${!_TD_ENV}"
}

# _talos_env_dump -- print every env override that is set and not empty as
# NUL-delimited key/value pairs, the --dump format. Wildcard keys never carry
# an env override, so no key is expanded.
_talos_env_dump() {
  local _row _key _f _env
  _talos_defaults_split
  for _row in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
    _key="${_row%%$'\t'*}"; _f="${_row#*$'\t'}"
    _f="${_f#*$'\t'}"; _f="${_f#*$'\t'}"; _f="${_f#*$'\t'}"
    _env="${_f%%$'\t'*}"
    if [ "$_env" != "-" ] && [ -n "${!_env:-}" ]; then
      printf '%s\0%s\0' "$_key" "${!_env}"
    fi
  done
}

# Last line of the file: pipeline-defaults-check.sh refuses a copy that lacks it
# (a truncated install), so keep it at the very end.
_TALOS_DEFAULTS_END=1
