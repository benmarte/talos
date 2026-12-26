#!/usr/bin/env bash
# test-config-defaults-table.sh -- the config schema table (#439, epic #437):
# scripts/pipeline-defaults.sh holds every key's type and default, the known-keys
# list is generated from it, and `cfg KEY` / `pipeline-config.sh KEY` fall back
# to it when the key is absent and the caller gave no default.
#
# Spawn cost (zero python3 with no config, one with a config) is asserted in
# tests/test-config-cache.sh next to the existing per-invocation cache tests.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

DEFAULTS_SH="$TALOS_ROOT/scripts/pipeline-defaults.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
PROJ="$SANDBOX/project"
mkdir -p "$PROJ" || exit 1
cd "$PROJ" || exit 1

# ── The table is well formed ─────────────────────────────────────────────────
# The check lives in tests/check-defaults-table.py and counts nothing: a new key
# needs no edit here (#853).
_out="$(python3 -I "$TALOS_ROOT/tests/check-defaults-table.py" "$DEFAULTS_SH" 2>&1)"
assert_eq "" "$_out" \
  "every row has six fields, a unique key, a valid type/derived/env/scope column, and a default of the right shape"

# ── (d) the table's key set is the old known-keys list: no key lost ──────────
OLD_KEYS="base_branch repo vcs.provider vcs.repo vcs.token_env vcs.token_command board.token_command vcs.commit_author vcs.azure.org_url
vcs.azure.project vcs.azure.work_item_type vcs.azure.area_path vcs.file.source.path
vcs.source vcs.tracker vcs.review vcs.ci
board.enabled board.stage_label board.url board.project_number board.owner board.status_field board.iteration_field board.statuses.*
board.status_map.* board.azure_team board.azure_board board.azure_columns.* board.azure_states.* board.azure_states.ready board.azure_states.in_progress
board.azure_states.in_review board.azure_states.done verify verify.commands verify.qa_mode
verify.targeted verify.ci_scope verify.ci_covers qa.unverifiable qa.browser verify.targeted_commands verify.dev_tests verify.e2e verify.guide review.guide developer.checklist verify.e2e_artifacts.dir verify.e2e_artifacts.include verify.e2e_artifacts.max_files verify.e2e_artifacts.max_mb verify.walk.specs verify.walk.max_mb verify.walk.require_video verify.walk.ui_paths verify.ready verify.teardown verify.ci_wait_s verify.ci_requeue_stuck verify.timeout_ms merge.auto merge.method
merge.required_checks merge.forbidden_files
merge.forbidden_files_replace merge.forbidden_files_allow merge.approval_waiver_paths
merge.union_paths merge.generated_paths merge.generate_command merge.auto_sync merge.require_current_base merge.queue merge.queue_ci merge.queue_batch merge.queue_parallel merge.queue_branch_prefix merge.queue_timeout_s merge.queue_timeout_factor merge.queue_retry merge.queue_lock merge.queue_lock_ttl_s merge.queue_solo_labels merge.queue_solo_paths merge.queue_precheck merge.queue_precheck_timeout_s issues.label_filter issues.skip_labels issues.findings_label
issues.max_parallel issues.assignee issues.claim issues.prefer_current_sprint pipeline.consolidate_roles pipeline.role_pilot_issue pipeline.role_pilot_issues pipeline.risk_areas pipeline.stages pipeline.stage_when.* identity.name execution.isolation execution.worktree_warn_threshold execution.orchestrator execution.context_budget_tokens
roles.validator roles.pm roles.pm_skip_when_spec_present roles.qa roles.reviewer
roles.security roles.adversarial roles.docs roles.docs_mode roles.planner roles.designer roles.fix_on_first_findings roles.independent_risk roles.required_when.* design.approval design.approvers docs.paths
comments.enabled comments.header comments.templates_dir
notifications.slack_channel notifications.discord_channel notifications.buzz_channel
notifications.buzz_relay notifications.buzz_timeout_s notifications.templates_dir
notifications.threading notifications.events notifications.cmd
notifications.cmd_timeout_s notifications.slack.webhook notifications.discord.webhook notifications.teams.webhook notifications.slack.bot_token notifications.discord.bot_token notifications.buzz.bot_key agents.runner agents.subagents agents.runner_args
agents.runner_cmd agents.model agents.model_from agents.model_match agents.model_from_allow agents.restamp_model agents.effort agents.restamp_effort
agents.roles.*.model agents.roles.*.runner agents.roles.*.runner_cmd agents.roles.*.profile
agents.roles.*.restamp_model agents.roles.*.effort agents.roles.*.restamp_effort
agents.claude_allowed_tools agents.claude_permission_mode agents.roles.*.claude_allowed_tools agents.roles.*.claude_permission_mode
agents.fallback agents.roles.*.fallback agents.provider_down_s agents.stage_timeout_s agents.roles.*.stage_timeout_s agents.context_window agents.roles.*.context_window agents.capture_usage agents.claude_api_credits agents.profile agents.mode projects.* limits.max_fix_attempts
limits.max_total_dispatches limits.max_conflict_rounds limits.same_area_rounds limits.max_retries limits.tokens_per_issue limits.warn_at
spend.comment pr.draft pr.ready_gate ci.parallel_with_qa ci.known_flakes markers.trusted_authors markers.verify_authors
hooks.pre_dispatch hooks.post_stage hooks.timeout_s observers events.enabled events.path map.enabled
dashboard.autostart dashboard.port dashboard.remote dashboard.remote.port dashboard.remote.team dashboard.remote.aud
dashboard.remote.emails dashboard.remote.certs_url run.lanes_dir run.max_lanes run.on_wait admission.mode admission.provider_slots admission.verify_slots retro.propose retro.every_merges tests.e2e_journeys
tests.budget.max_test_to_prod_ratio tests.budget.free_test_lines tests.budget.forbid_ticket_named_files tests.budget.forbid_ticket_named_funcs
tests.budget.browser_specs_only_for_journeys tests.budget.override_label"

_table_keys="$( . "$DEFAULTS_SH"; _talos_defaults_keys | LC_ALL=C sort )"
_old_sorted="$(printf '%s\n' $OLD_KEYS | LC_ALL=C sort)"
assert_eq "$_old_sorted" "$_table_keys" "the table's key set equals the old _KNOWN_CONFIG_KEYS_JSON list"

# The JSON handed to the unknown-key check is generated from the table.
_json="$( . "$DEFAULTS_SH"; _talos_known_keys_json )"
_json_keys="$(printf '%s' "$_json" | python3 -I -c 'import json,sys; print("\n".join(sorted(json.load(sys.stdin))))')"
assert_eq "$_old_sorted" "$_json_keys" "_talos_known_keys_json is valid JSON naming exactly the table keys"

# ── (a) no config: the table answers; an explicit default still wins ─────────
assert_eq "true" "$(bash "$CFG_SH" board.enabled)" \
  "(a) pipeline-config.sh board.enabled with no config prints the table value (true)"
assert_eq "false" "$(bash "$CFG_SH" board.enabled false)" "an explicit default argument wins over the table"
assert_eq "" "$(bash "$CFG_SH" board.enabled "")" "an explicit empty default also wins over the table"
assert_eq "squash" "$(bash "$CFG_SH" merge.method)" "a string key falls back to the table (merge.method)"
assert_eq "0.8" "$(bash "$CFG_SH" limits.warn_at)" "a float key falls back to the table (limits.warn_at)"
assert_eq "600000" "$(bash "$CFG_SH" verify.timeout_ms)" "an int key falls back to the table (verify.timeout_ms)"
assert_eq "2" "$(bash "$CFG_SH" limits.same_area_rounds)" "AC9 limits.same_area_rounds has a table row: 2 with no config"
assert_eq "$(printf 'pipeline:blocked\nwontfix')" "$(bash "$CFG_SH" issues.skip_labels)" \
  "a list default prints one item per line, like a list read from config"
assert_eq "" "$(bash "$CFG_SH" no.such.key)" "an unknown key with no default prints nothing"
assert_eq "x" "$(bash "$CFG_SH" no.such.key x)" "an unknown key with a default prints the default"

# Derived keys: the table has no default, the caller's fallback stays in charge.
for _k in base_branch vcs.repo board.owner agents.restamp_model merge.forbidden_files pr.draft; do
  assert_eq "" "$(bash "$CFG_SH" "$_k")" "derived key $_k: no default argument prints nothing"
  assert_eq "caller" "$(bash "$CFG_SH" "$_k" caller)" "derived key $_k: the caller's fallback is kept"
done
assert_eq "dev" "$(bash "$CFG_SH" agents.roles.dev.model dev)" "a wildcard derived key keeps the caller's fallback"
# verify.qa_mode (#440): with no config there is no check list, so the derived
# value is "local"; the table states it so the playbook needs no `local` literal.
assert_eq "local" "$(bash "$CFG_SH" verify.qa_mode)" "verify.qa_mode with no config prints the table value (local)"
assert_eq "caller" "$(bash "$CFG_SH" verify.qa_mode caller)" "verify.qa_mode: the caller's fallback is kept"
# board.azure_states.<state> (#440): the four states with a default have a row.
assert_eq "New Committed Committed Done" "$(for _s in ready in_progress in_review done; do printf '%s ' "$(bash "$CFG_SH" board.azure_states.$_s)"; done | sed 's/ $//')" \
  "board.azure_states.<state> falls back to the table for the four states with a default"
assert_eq "" "$(bash "$CFG_SH" board.azure_states.blocked)" "board.azure_states.blocked has no default"

# ── AC7 retro.every_merges: repo-scope int, no default (unset is off) ─────────
_row="$( . "$DEFAULTS_SH"; _talos_defaults_row retro.every_merges; printf '%s|%s|%s' "$_TD_TYPE" "$_TD_DEFAULT" "$_TD_DERIVED" )"
assert_eq "int||-" "$_row" "AC7 retro.every_merges is an int with no default"
mkdir -p "$SANDBOX/th7" || exit 1
printf '{"retro": {"every_merges": 3}}\n' > "$SANDBOX/th7/talos.pipeline.json"
assert_eq "SENT" "$(TALOS_HOME="$SANDBOX/th7" bash "$CFG_SH" retro.every_merges SENT 2>/dev/null)" \
  "AC7 retro.every_merges in the user-level file is dropped, as retro.propose is"
assert_contains "$(TALOS_HOME="$SANDBOX/th7" bash "$CFG_SH" retro.every_merges 2>&1)" "retro.every_merges" \
  "AC7 and the note names it"

# ── (h) pr.draft: no second copy of #435's resolver ──────────────────────────
_row="$( . "$DEFAULTS_SH"; _talos_defaults_row pr.draft; printf '%s|%s' "$_TD_DERIVED" "$_TD_DEFAULT" )"
assert_eq "derived|" "$_row" "pr.draft is marked derived with no default of its own"

# ── (b) an explicit config value wins; absent keys still fall back ───────────
cat > talos.pipeline.json <<'TALOS_JSONq4Lm9Tz2Vb'
{"board": {"enabled": false}, "merge": {"method": "rebase"}, "limits": {"warn_at": 0.5}}
TALOS_JSONq4Lm9Tz2Vb
assert_eq "false" "$(bash "$CFG_SH" board.enabled)" "(b) an explicit config value wins over the table (no default arg)"
assert_eq "false" "$(bash "$CFG_SH" board.enabled true)" "an explicit config value wins over the caller's default"
assert_eq "rebase" "$(bash "$CFG_SH" merge.method)" "an explicit string value wins over the table"
assert_eq "0.5" "$(bash "$CFG_SH" limits.warn_at)" "an explicit numeric value wins over the table"
assert_eq "3" "$(bash "$CFG_SH" limits.max_fix_attempts)" "a key absent from a present config falls back to the table"
assert_eq "7" "$(bash "$CFG_SH" limits.max_fix_attempts 7)" "a key absent from a present config keeps the caller's default"
assert_eq "local" "$(bash "$CFG_SH" verify.qa_mode)" "verify.qa_mode keeps its computed default with a config present"

# ── (f) --has KEY ────────────────────────────────────────────────────────────
bash "$CFG_SH" --has board.enabled; _rc=$?
assert_eq "0" "$_rc" "(f) --has exits 0 for a key set in the config"
bash "$CFG_SH" --has limits.max_fix_attempts; _rc=$?
assert_eq "1" "$_rc" "(f) --has exits 1 for an absent key, even one with a table default"
bash "$CFG_SH" --has board; _rc=$?
assert_eq "0" "$_rc" "--has exits 0 for a section that is set"
bash "$CFG_SH" --has board.enabled.nope; _rc=$?
assert_eq "1" "$_rc" "--has exits 1 for a path below a leaf"
bash "$CFG_SH" --has ""; _rc=$?
assert_eq "1" "$_rc" "--has with an empty key exits 1"
assert_eq "" "$(bash "$CFG_SH" --has board.enabled)" "--has prints nothing on stdout"

# An empty value is still "set"; a null one is not.
cat > talos.pipeline.json <<'TALOS_JSONr8Hc5Wp3Ne'
{"issues": {"assignee": ""}, "hooks": {"post_stage": null}}
TALOS_JSONr8Hc5Wp3Ne
bash "$CFG_SH" --has issues.assignee; _rc=$?
assert_eq "0" "$_rc" "--has exits 0 for a key set to the empty string"
bash "$CFG_SH" --has hooks.post_stage; _rc=$?
assert_eq "1" "$_rc" "--has exits 1 for a key set to null"

rm -f "${PROJ:?}/talos.pipeline.json"
bash "$CFG_SH" --has board.enabled; _rc=$?
assert_eq "1" "$_rc" "--has exits 1 when no config file exists"

# The user-level layer counts as a file layer.
mkdir -p "$SANDBOX/th" || exit 1
printf '{"agents": {"model": "m1"}}\n' > "$SANDBOX/th/talos.pipeline.json"
TALOS_HOME="$SANDBOX/th" bash "$CFG_SH" --has agents.model; _rc=$?
assert_eq "0" "$_rc" "--has sees a key set only in the user-level file"
TALOS_HOME="$SANDBOX/th" bash "$CFG_SH" --has agents.effort; _rc=$?
assert_eq "1" "$_rc" "--has exits 1 for an agents key the user-level file does not set"

# ── cfg(): the same rule, from the per-invocation cache ──────────────────────
cat > "$SANDBOX/probe-cfg.sh" <<'TALOS_PROBEs2Fk7Qy4Bc'
#!/usr/bin/env bash
set -u
SCRIPT_DIR="$1"
. "$SCRIPT_DIR/pipeline-cfg-cache.sh"
printf '%s\n' "[$(cfg board.enabled)]" "[$(cfg board.enabled false)]" "[$(cfg limits.warn_at)]" \
  "[$(cfg limits.warn_at "")]" "[$(cfg base_branch develop)]" "[$(cfg base_branch)]" "[$(cfg no.such.key)]"
TALOS_PROBEs2Fk7Qy4Bc
_want="$(printf '%s\n' '[true]' '[false]' '[0.8]' '[]' '[develop]' '[]' '[]')"
assert_eq "$_want" "$(bash "$SANDBOX/probe-cfg.sh" "$TALOS_ROOT/scripts")" \
  "cfg with no config: table default without a default arg, caller's default (even empty) otherwise"

cat > talos.pipeline.json <<'TALOS_JSONt6Jd1Mx8Rg'
{"board": {"enabled": false}, "limits": {"warn_at": 0.5}}
TALOS_JSONt6Jd1Mx8Rg
_want="$(printf '%s\n' '[false]' '[false]' '[0.5]' '[0.5]' '[develop]' '[]' '[]')"
assert_eq "$_want" "$(bash "$SANDBOX/probe-cfg.sh" "$TALOS_ROOT/scripts")" \
  "cfg with a config: an explicit value wins; an absent key still falls back"
rm -f "${PROJ:?}/talos.pipeline.json"

# ── pipeline.consolidate_roles: only a JSON true turns it on ─────────────────
cat > "$SANDBOX/probe-roles.sh" <<'TALOS_PROBEc5Rt8Lw2Hn'
#!/usr/bin/env bash
set -u
SCRIPT_DIR="$1"
. "$SCRIPT_DIR/pipeline-cfg-cache.sh"
printf '%s' "$(cfg pipeline.consolidate_roles)"
TALOS_PROBEc5Rt8Lw2Hn
roles_direct() { bash "$CFG_SH" pipeline.consolidate_roles 2>"$SANDBOX/roles.err"; }
roles_cached() { bash "$SANDBOX/probe-roles.sh" "$TALOS_ROOT/scripts" 2>/dev/null; }
roles_pin() {
  env TALOS_HOME="$SANDBOX/no-home" TALOS_RUN_PID="$$" TALOS_RUN_STARTED=2026-01-01T00:00:00Z PIPELINE_RUN_ID=fixture \
    PIPELINE_CONFIG="$PROJ/talos.pipeline.json" TALOS_RUN_PROJECT="$PROJ/talos.pipeline.json" \
    bash "$CFG_SH" --pin-run main >/dev/null 2>&1
}
assert_eq "false false" "$(roles_direct) $(roles_cached)" "consolidate_roles is off with no config"
policy='"vcs":{"provider":"github","repo":"acme/widget"},"roles":{"independent_risk":true,"required_when":{"security":["src/auth/**"]}}'
printf '{%s,"pipeline":{"risk_areas":["auth"]}}\n' "$policy" > talos.pipeline.json
assert_eq "true true" "$(roles_direct) $(roles_cached)" "a complete independent risk policy selects consolidation by default"
roles_pin; assert_eq 0 "$?" "a complete policy pins without an explicit consolidation flag"
printf '{%s,"pipeline":{"risk_areas":["auth"],"consolidate_roles":false}}\n' "$policy" > talos.pipeline.json
assert_eq "false false" "$(roles_direct) $(roles_cached)" "repo opt-out wins over a complete policy"
for _v in true false; do
  printf '{"pipeline": {"consolidate_roles": %s}}\n' "$_v" > talos.pipeline.json
  assert_eq "$_v $_v" "$(roles_direct) $(roles_cached)" "consolidate_roles $_v reads the same directly and through cfg"
  roles_pin; assert_eq "0" "$?" "a run starts with consolidate_roles $_v"
done
for _v in '"true"' 1 1.0 '[true]' '["true"]' '{"x": true}'; do
  printf '{"pipeline": {"consolidate_roles": %s}}\n' "$_v" > talos.pipeline.json
  assert_eq "false false" "$(roles_direct) $(roles_cached)" "consolidate_roles $_v never turns selection on"
  roles_direct >/dev/null
  assert_contains "$(cat "$SANDBOX/roles.err")" "pipeline.consolidate_roles must be true or false" "consolidate_roles $_v is named"
  roles_pin; assert_eq "3" "$?" "a run refuses to start with consolidate_roles $_v"
done
printf '{"pipeline": {"consolidate_roles": false}, "pipeline.consolidate_roles": true}\n' > talos.pipeline.json
assert_eq "false false" "$(roles_direct) $(roles_cached)" "a literal dotted key does not stand in for consolidate_roles"

rm -f "${PROJ:?}/talos.pipeline.json"

# ── A partial install without the table still works, with one warning ────────
NOTAB="$SANDBOX/no-table-scripts"
mkdir -p "$NOTAB" || exit 1
for f in "$TALOS_ROOT"/scripts/*.sh; do
  _b="$(basename "$f")"
  [ "$_b" = "pipeline-defaults.sh" ] && continue
  ln -s "$f" "$NOTAB/$_b"
done
assert_eq "x" "$(bash "$NOTAB/pipeline-config.sh" board.enabled x 2>/dev/null)" \
  "pipeline-config.sh without pipeline-defaults.sh still honours a caller default"
assert_eq "" "$(bash "$NOTAB/pipeline-config.sh" board.enabled 2>/dev/null)" \
  "pipeline-config.sh without pipeline-defaults.sh prints nothing for a key with no default"
_warn="$(bash "$NOTAB/pipeline-config.sh" board.enabled 2>&1 >/dev/null)"
assert_contains "$_warn" "pipeline-defaults.sh missing" "the missing table is reported once on stderr"
cat > "$SANDBOX/probe-cfg-notab.sh" <<'TALOS_PROBEu9Wn3Lz6Kd'
#!/usr/bin/env bash
set -u
SCRIPT_DIR="$1"
. "$SCRIPT_DIR/pipeline-cfg-cache.sh"
printf '[%s][%s]' "$(cfg board.enabled)" "$(cfg board.enabled x)"
TALOS_PROBEu9Wn3Lz6Kd
assert_eq "[][x]" "$(bash "$SANDBOX/probe-cfg-notab.sh" "$NOTAB" 2>"$SANDBOX/notab.err")" \
  "cfg without pipeline-defaults.sh degrades to the caller's default"
assert_contains "$(cat "$SANDBOX/notab.err")" "pipeline-defaults.sh missing" \
  "cfg without pipeline-defaults.sh surfaces the missing-table warning (stderr not swallowed)"

# ── The lookups are bash 3.2 safe: run them under /bin/bash (3.2 on macOS) ───
_v="$(/bin/bash -c '. "$1"; _talos_default board.enabled; _talos_default issues.skip_labels | wc -l | tr -d " "' _ "$DEFAULTS_SH")"
assert_eq "true1" "$(printf '%s' "$_v" | tr -d '\n')" "the table lookups work under /bin/bash"

finish
