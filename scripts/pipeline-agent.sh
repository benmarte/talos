#!/usr/bin/env bash
# pipeline-agent.sh — run one pipeline role stage through a headless LLM CLI.
#
# Claude Code sessions spawn native subagents and never need this script.
# Harnesses without native subagents (Codex CLI, Gemini CLI, Antigravity CLI,
# any headless runner) use it wherever the orchestrator playbook says "spawn a
# subagent".
#
# Usage: pipeline-agent.sh <role> <task-prompt>
#        pipeline-agent.sh <role> -          # read task prompt from stdin
#        pipeline-agent.sh --resolve <role>  # print the resolved runner/
#                                             # runner_cmd/model for <role>
#                                             # and exit 0 -- no prompt is
#                                             # run. One line on stdout:
#                                             #   runner=<r> runner_cmd=<c> model=<m> effort=<e>
#                                             # (model=auto(<id>) when the
#                                             # model comes from
#                                             # agents.model_from, #1216)
#                                             # Shared with the orchestrator
#                                             # (skills/pipeline/SKILL.md) so
#                                             # both the adapter path and the
#                                             # native-path per-role dispatch
#                                             # decision use one resolution.
#        pipeline-agent.sh --resolve-all     # (#336) one line per role:
#                                             #   role=<r> model=<m> restamp_model=<m> origin=<project|global|session default>
#                                             # origin names the config layer
#                                             # that decided the model. Warns on
#                                             # stderr for a role file whose
#                                             # frontmatter still has model:.
#                                             # Columns are space-separated, so a
#                                             # value is percent-encoded: a space
#                                             # is %20 and a literal % is %25
#                                             # (a value cannot add a column).
#                                             # runner_cmd= is the last field,
#                                             # after a TAB, and is not encoded.
#                                             # (#539) In a profile-aware run
#                                             # (profiles configured, TALOS_PROFILE
#                                             # or TALOS_HARNESS set) a header
#                                             # line comes first:
#                                             #   profile=<name|none> profile_origin=<config|env|fallback|none> harness=<h>
#                                             # and each profile passed over gets
#                                             # one stderr warn naming why.
#        pipeline-agent.sh --resolve-profile <role>
#                                             # (#367) print the one absolute
#                                             # path of the role definition a
#                                             # stage run would use, exit 0.
#                                             # Exit 1 (stderr lists the
#                                             # locations searched) when there
#                                             # is none, 2 on a missing or
#                                             # invalid <role>. pi inline mode
#                                             # (skills/pipeline/SKILL.md) uses
#                                             # it: same order as a stage run.
#        pipeline-agent.sh --base-profile <role> <branch>
#                                             # (#1169) print the TEXT of the
#                                             # profile a stage that judges a
#                                             # PR runs on under `talos.sh run`:
#                                             # the repo override as origin's
#                                             # <branch> holds it (fetched
#                                             # first), else the install's.
#                                             # Nothing is read from the working
#                                             # tree's overrides. Exit as above;
#                                             # an unread base is 1.
#        pipeline-agent.sh --resolve-roles <role>...
#                                             # --resolve and --check-effort for
#                                             # every role in one process, five
#                                             # NUL-terminated fields per role
#                                             # (talos.sh env reads them).
#        pipeline-agent.sh --resolve-skills <role>
#                                             # (#1356) one line per distinct
#                                             # skill name: the winner across
#                                             # role/agent, repo and global
#                                             # scopes, from pipeline-skills.sh
#                                             # list. Never merged.
#
# The executed prompt = role definition body (the profile found by the order
# below, with its YAML frontmatter stripped — the frontmatter is Claude Code
# metadata) + a separator + the task prompt.
#
# Role definition lookup order (#367; _resolve_role_profile, one function for a
# stage run and --resolve-profile). The first file that exists wins:
#   1. $PWD/.claude/agents/<role>.md          repo override, always first
#   2. $PWD/.agents/talos/agents/<role>.md    harness-neutral repo override;
#                                              read here (adapter and pi inline
#                                              paths) and NEVER by the native
#                                              Claude path, which resolves
#                                              subagents from its own dirs.
#                                              A symlink (the file or a
#                                              directory on the way) is skipped.
#   3. the install's agents/ (via _resolve_talos_dir: $TALOS_HOME, ~/.talos,
#      $CLAUDE_PLUGIN_ROOT, .claude/talos, scripts)
#   4. self-relative fallbacks: <scripts>/../agents, <scripts>/../../agents,
#      <scripts>/../.claude/agents
# <role> must match [a-z][a-z0-9-]* (lowercase, starts with a letter); anything
# else exits 2 before any path is built.
# A stage run with TALOS_ROLE_PROFILE set skips the order and uses that file (it
# must be a regular file, no symlink: anything else exits 1, never the order).
# `talos.sh run` sets it for every stage that judges a PR (reviewer, security,
# adversarial and QA) to the profile it pinned with --base-profile (#1169, #1183;
# for a clamped QA before its own `qa-run`): the checkout can be on the PR head
# (the developer branches there, qa-run leaves it there), whose
# .claude/agents/<role>.md would otherwise define the stage that judges the PR.
# So under `talos.sh run` those four profiles come from origin/<base> (1 and 2, a
# regular file there; a symlink is skipped) or the install (3, an absolute path
# only, and <scripts>/../agents), never the checkout. A base that cannot be
# fetched or read is no profile at all: the run stops.
# --resolve-profile and --check-effort ignore it, and no child inherits it.
#
# TALOS_PARALLEL_CHILD=1 (internal; the driver sets it on concurrent inference
# children only) runs one read-only judge on direct Claude with Read, Grep and Glob
# and every customization off. _parallel_refusal holds the exact eligibility; anything
# else exits 4 before any token command, hook or runner, with
#   pipeline-agent: reason=parallel-ineligible detail=<why>
# Preflight with the same environment and `--availability <role>`: it runs the same
# gate and no inference (only the pinned TALOS_ROLE_PROFILE is left to the stage).
#
# --check-effort <role> (#445): native claude path only. Prints ONE notice line
#   when the resolved effort (agents.roles.<role>.effort, else agents.effort) is
#   non-empty and differs from the role file's effort: frontmatter (absent
#   counts as different); nothing on a match, an empty config, or an
#   adapter-path role (TALOS_EFFORT applies it there). Exit 0 (2 on a
#   missing/invalid <role>); writes no file.
#
# Failover verbs (#418, see agents.fallback below):
#   --resolve <role> appends " fallback=<a,b>" after effort= only when a chain
#   resolves; --resolve-all appends fallback= / fallback_origin= the same way.
#   --classify <runner> <rc> <file|->
#       print ok | provider | task for a finished runner from its exit code and
#       the last 20 lines of the text in <file> (- = stdin). Exit 0; 2 on a bad
#       argument. The native Claude path uses it on the text a dead subagent
#       returned (advisory).
#   --mark-down <runner> <class:detail>
#       record <runner> as down in .talos/providers.json for
#       agents.provider_down_s seconds.
#   --down-rows
#       (#539) one name<TAB>down_until<TAB>reason line per runner currently down,
#       from providers.json. With --profiles, return profile-specific and
#       runner-wide marks for pipeline-config.sh instead of bare-runner marks.
#
# Config keys (talos.pipeline.json via pipeline-config.sh):
#   agents.runner       claude (default) | pi | codex | gemini | antigravity | custom
#   agents.runner_args  list of extra CLI args appended to claude/pi/codex/gemini/agy
#   agents.runner_cmd   full shell command for runner=custom;
#                       receives the prompt on stdin
#   agents.claude_allowed_tools  (#580) list of claude permission rules added to the
#                       default allowlist of a claude-runner stage, e.g.
#                       "Bash(npm run lint:*)". Role-first:
#                       agents.roles.<role>.claude_allowed_tools replaces the global list.
#   agents.claude_permission_mode  (#580) acceptEdits | auto | bypassPermissions | manual |
#                       dontAsk | plan; unset (default) passes no --permission-mode.
#                       Role-first like the list. An explicit opt-in: see the risk note in
#                       docs/reference.md (issue text is untrusted input).
#   qa.browser          (#1095) off (default) | playwright: the claude runner's qa,
#                       developer and designer (#1659) stages get --mcp-config
#                       <talos>/templates/mcp/playwright.json (unless the repo's
#                       .mcp.json defines `playwright`) and the mcp__playwright rule.
#   agents.capture_usage  (#420) bool, default true. Records each attempt's token
#                       usage in the stage event. claude gets `--output-format
#                       json` (after agents.runner_args, before the prompt) and
#                       the script prints the message text only; `false`, or an
#                       --output-format already in agents.runner_args, leaves
#                       the invocation alone and tokens stay null. See the
#                       "Usage capture" block below.
#                       With it the event also carries input_tokens (fresh,
#                       uncached), output_tokens, cache_write_tokens and
#                       cache_read_tokens (#604). `tokens` is input + output +
#                       cache write: cache reads are never in it, nor in the
#                       limits.tokens_per_issue budget. Every attempt of every
#                       runner prints on stderr
#                         talos:usage runner=<r> tokens=<N|null> input=<N|null> output=<N|null> cache_write=<N|null> cache_read=<N|null>
#                       (null = not reported: codex, gemini, antigravity, pi and
#                       the custom sidecar have no split).
#   agents.claude_api_credits  (#616) bool, default false. A built-in claude stage
#                       starts on the plan's monthly API credits: the key is
#                       CLAUDE_API_CREDITS_KEY in ${TALOS_HOME:-~/.talos}/.env
#                       (that file only), given to the claude child alone as
#                       ANTHROPIC_API_KEY. When that pool is exhausted (the
#                       `provider` / `quota` class) and the attempt wrote
#                       nothing, the stage is rerun once on the plan login:
#                         talos:failover role=<r> from=claude:api to=claude:plan reason=provider:quota
#                       After a write the rerun is refused (exit 69); any other
#                       failure is today's. Each stage event names the pool
#                       (`pool`: api | plan). Off, another runner or no usable
#                       key: no change. See "API credits first" below.
#   agents.roles.<role>.runner      per-role override of agents.runner (#167).
#                                    Resolved role-first: this key wins when
#                                    set, else agents.runner, else "claude".
#   agents.roles.<role>.runner_cmd  per-role override of agents.runner_cmd,
#                                    same role-first precedence. Only read
#                                    when the resolved runner is "custom".
#                                    agents.runner_args stays global-only —
#                                    no agents.roles.<role>.runner_args (S1
#                                    scope, #167).
#   agents.effort               low | medium | high | max (#271). Reasoning
#                                effort per role, resolved role-first same
#                                as agents.model: agents.roles.<role>.effort
#                                wins, else agents.effort, else empty (the
#                                runner's own default — omitted means
#                                unchanged behaviour, exactly like model).
#                                --resolve prints it. On the native claude
#                                path there is no per-spawn Agent tool
#                                parameter for effort and the orchestrator
#                                never writes to a role file, so this key is
#                                advisory only there — commit `effort:` in
#                                the role's own frontmatter to apply it; a
#                                mismatch just gets a logged notice (see
#                                skills/pipeline/SKILL.md). On this adapter
#                                path the built-in claude runner passes it as
#                                `--effort <level>` (#1132); every runner gets
#                                it as TALOS_EFFORT in the environment (see
#                                below), so a runner_cmd can map it to its own
#                                flag. codex, gemini, pi and antigravity take
#                                no effort flag from the config.
#   agents.restamp_effort,
#   agents.roles.<role>.restamp_effort  Same chain as agents.restamp_model /
#                                agents.roles.<role>.restamp_model (#258):
#                                role restamp_effort -> global
#                                restamp_effort -> agents.effort. Resolved
#                                by pipeline-config.sh itself (unlike plain
#                                agents.effort, which pipeline-agent.sh
#                                resolves role-first below) — see
#                                skills/pipeline/SKILL.md's Step 3e re-stamp
#                                block for where it is used.
#   agents.fallback     (#418) ordered list of runner names (same ids as
#                       agents.runner), tried in turn when a runner dies with a
#                       PROVIDER error (rate limit, quota, overload, auth,
#                       network). A bare runner name: the runner uses its own
#                       default model, agents.runner_args is not forwarded to
#                       it, and a custom entry uses the role-first runner_cmd.
#                       An entry may instead name a PROFILE (#539,
#                       agents.profiles.<name>; a name that is both wins as the
#                       profile): the attempt then runs that profile's resolved
#                       runner, runner_cmd, runner_args, model, effort,
#                       context_window and stage_timeout_s (role override first, then the
#                       profile's own value, then base agents.*), and TALOS_MODEL
#                       names the model. A profile whose mode this harness cannot
#                       provide, or whose runner CLI is missing, is skipped with
#                       one `talos:failover ... reason=<why>` line, never run.
#   agents.roles.<role>.fallback  per-role override, role-first like runner.
#   agents.provider_down_s        seconds a provider stays marked down in
#                       .talos/providers.json (60-86400, default 900).
#                       Automatic marks are specific to the profile and runner;
#                       --mark-down applies across profiles. Without a chain only
#                       quota can trigger a retry. Stdout is buffered per attempt
#                       and only the final attempt's reaches the caller.
#   Exit codes with a chain: 75 from any runner is a provider error
#   (EX_TEMPFAIL, the contract for a custom runner_cmd); 69 (EX_UNAVAILABLE)
#   is ours: chain exhausted, every runner down, or failover refused because
#   the failed attempt had already written (see the write guard below).
#   A stage that ends failed with the final classification `provider` /
#   `quota` (#1207: every Claude pool out of quota) additionally marks the
#   runner that ran down as `provider-quota` until the reset the quota
#   message names (`resets <H|H:MM><am|pm>` or `resets <Mon> <D> at
#   <H|H:MM><am|pm>`, each with an optional `(<zone>)`; else 900 s). A limit
#   that names one model (#1681) marks no runner down. It ends with two stderr
#   lines, `pipeline-agent: note reason=quota-limit runner=<r> [profile=<p>] [model=<m>]
#   reset=<read|unread>` and `pipeline-agent: provider-quota-exhausted
#   retry_after_s=<s>`; `talos.sh run` turns them into a wait, not a stop. Under
#   `talos.sh run` a quota end with no other runner that can start makes no
#   checkpoint: the run saves the work itself (#1681). A checkout the save does
#   not cover (`pipeline-worktree.sh save-covers`) is checkpointed all the same.
#   A write-guard refusal ends the stage, even with no fallback configured.
#   agents.stage_timeout_s        (#540) wall-clock bound in seconds (integer
#                       60-86400) on each runner attempt; 0 disables it.
#                       Default: developer 21600, all other roles 7200.
#   agents.roles.<role>.stage_timeout_s  per-role override, role-first like
#                       agents.roles.<role>.effort.
#                       On expiry the runner AND its children are killed (TERM,
#                       then KILL after at most 3 s), the exit code is 124, and
#                       stderr gets one line:
#                         pipeline-agent: reason=stage-timeout role=<r> after_s=<n>
#                       A timeout is classified `task` (detail `timeout`), never
#                       a provider error: it does not fail over, and
#                       hooks.post_stage gets verdict FAIL like any non-zero
#                       exit. Each attempt gets the full bound. Needs perl (a
#                       warning and no timeout if it is missing); see "Stage
#                       timeout" below for how the kill works.
#   hooks.pre_dispatch  command run before the prompt is built (#181); its
#                       stdout, if non-empty, is prepended to the prompt
#                       under a "## Context" heading. Default "" (disabled).
#                       See pipeline-hooks.sh for the full contract.
#   hooks.timeout_s     seconds hooks.pre_dispatch / hooks.post_stage may run
#                       before being killed. Default 30.
#   hooks.post_stage    command run once the stage runner exits (#182); gets
#                       a JSON outcome event on stdin (event "stage_complete",
#                       verdict PASS/FAIL from the runner's exit code).
#                       Default "" (disabled). See pipeline-hooks.sh for the
#                       full contract.
#
# TALOS_STAGE_DURATION_S: if the caller sets this (seconds, integer), it is
# forwarded as hooks.post_stage's duration_s field; otherwise duration_s is
# the stage's own wall time in seconds, at least 1 (#532).
#
# runner_cmd environment: TALOS_ROLE, TALOS_ISSUE_NUMBER, TALOS_WORKTREE_PATH,
# TALOS_EFFORT, and TALOS_CONTEXT_WINDOW (#1225) are exported and visible to
# runner_cmd. So is TALOS_MODEL (#539):
# this attempt's model (the role-first agents.model, the restamp_model chain on a
# re-stamp, or the fallback profile's), unset when none is configured, so one
# runner_cmd can pass it to its CLI. TALOS_ROLE lets you
# route by role:
#   e.g. case "$TALOS_ROLE" in
#          developer|qa) exec pi -p --provider ds4 --model deepseek-v4-flash "$(cat)" ;;
#          *)            exec claude -p "$(cat)" ;;
#        esac
# TALOS_ISSUE_NUMBER is the issue number passed via TALOS_ISSUE=<N> in the caller's
# environment; empty string when the caller does not set TALOS_ISSUE. TALOS_PR=<M>
# (optional, digits) names the stage's PR: both land on the stage_complete event.
# TALOS_WORKTREE_PATH is the $PWD at the time pipeline-agent.sh was invoked.
# TALOS_USAGE_FILE (#420) is the path of the usage sidecar for THIS attempt, in a
# fresh mktemp -d directory that is removed when the attempt ends. A runner_cmd
# may write ONE JSON object there: {"tokens": N, "tool_uses": N, "model": "..."},
# every key optional. tokens/tool_uses must be integers 0..999999999999999 (no
# booleans, floats, strings or negatives); model must match [A-Za-z0-9._:-]{1,100}.
# Each field that is absent or invalid reads as null (never 0); a missing, empty
# or unparseable file records no usage. Local models count: tokens are never
# gated on a price.
# TALOS_EFFORT is the role's resolved agents.effort (#271, see the config-keys
# block above) — empty string when neither agents.roles.<role>.effort nor
# agents.effort is set. A runner_cmd maps it to its own CLI's effort/reasoning
# flag, e.g. case "$TALOS_EFFORT" in low) set -- --reasoning-effort low ;; esac.
# TALOS_CONTEXT_WINDOW is the role's resolved agents.context_window (#1225), in
# tokens — UNSET (not empty) when neither agents.roles.<role>.context_window
# nor agents.context_window is set (for a role with agents.roles.<role>.profile,
# the borrowed profile's view of those keys instead, #1243). A runner_cmd maps it to its own CLI's
# context/auto-compaction flag, e.g. [ -n "${TALOS_CONTEXT_WINDOW:-}" ] &&
# set -- --context "$TALOS_CONTEXT_WINDOW". Only custom runners see it; the
# claude runner gets the same value as CLAUDE_CODE_AUTO_COMPACT_WINDOW.
# TALOS_SHAPE (#1132) is read from the caller (talos.sh run passes the prompt's
# shape; the LLM loop sets it on a re-stamp, refs/restamp.md) and not passed on.
# `restamp` makes the stage's model follow the restamp_model chain (#1161) and the
# claude runner use the restamp_effort chain; a failover profile entry keeps its
# own model and effort.
# Verify scripts can assert they are running in the correct worktree:
#   if [ "${TALOS_ISSUE_NUMBER:-}" != "$EXPECTED" ]; then exit 1; fi
#
# Runner invocations:
#   claude       claude -p --setting-sources project [args] [--model <m>]
#                  [--effort <level>] [--output-format json] [permission flags]
#                  -- < <prompt-file>
#                (#668, #1132: --model / --effort only when one resolves and
#                 [args] does not already carry that flag.)
#                (the --output-format json capture flag is agents.capture_usage, #420)
#                (#580: a headless stage cannot answer an approval prompt, so it gets
#                 --allowedTools (a scoped default per role + agents.claude_allowed_tools),
#                 --add-dir <this scripts dir>, --disallowedTools Edit/Write on it, and
#                 --permission-mode only when agents.claude_permission_mode is set. See
#                 "Claude permissions" below. `--` ends the variadic flags before the prompt.)
#                (--setting-sources project keeps user-global CLAUDE.md
#                 instructions out of pipeline workers)
#                (#603: a developer or qa stage runs it with
#                 CLAUDE_CODE_PROMPT_CACHE_TTL=1h in its environment, unless the
#                 caller already set that variable; no other role or runner gets it.
#                 Claude Code reads it from v2.1.242 and ignores it before that.)
#                (#750: the claude child of every role also gets
#                 CMUX_CLAUDE_HOOKS_DISABLED=1, unless the caller already set it, so a
#                 cmux PermissionRequest hook cannot stall a refused tool call ~115 s.)
#                (#1225: when agents.context_window resolves (role-first, see
#                 _resolve_context_window) the claude child gets
#                 CLAUDE_CODE_AUTO_COMPACT_WINDOW=<tokens>, unless the caller
#                 already exported that variable. Unset key = nothing added.
#                 A claude stage on a non-Anthropic endpoint (ANTHROPIC_BASE_URL
#                 in the environment, or env.ANTHROPIC_BASE_URL in the last
#                 --settings JSON of runner_args) with no window resolved prints
#                 one `talos: notice:` line naming agents.context_window.)
#   pi           pi -p [args] < <prompt-file>
#   codex        codex exec [args] - < <prompt-file>
#   gemini       gemini [args] < <prompt-file>  # non-TTY headless mode
#   antigravity  agy [args] -p <prompt>
#                # text print mode requires argv (max 131071 bytes)
#   custom       prompt written to a temp file, then
#                sh -c "$runner_cmd" < <prompt-file>   (not a pipe -- #208)
#
# NOTE: the pi orchestrator playbook uses INLINE mode (agents.subagents: false,
# agents.runner: pi) and does NOT call this script — pi acts as each stage role
# itself, one role per turn. This pi case only covers running a single stage
# headlessly when explicitly requested.
#
# The runner must be an AGENTIC CLI (able to execute shell commands and edit
# files) — a bare model endpoint can generate text but cannot run a stage.
# Local models work through any agentic CLI that supports them (e.g. a
# runner_cmd wrapping an Ollama-backed coding agent).
#
# Exit code is the runner's exit code — the orchestrator reacts to failures.
# One exception (#754): 78 when the stage changed, created or removed a resolved
# config file (the user-level ${TALOS_HOME:-~/.talos}/talos.pipeline.json, the
# project file $PIPELINE_CONFIG or ./talos.pipeline.json, the repo's
# talos.pipeline.json). Each is checksummed before and after the stage, so a Bash
# write is caught too; stderr gets `pipeline-agent: reason=config-mutated
# role=<role> file=<path> digests=<before>-><after>`, each digest
# `<state>:<first 8 hex>` (`ok`, `untrusted` or `noslug`) or `none`. For the
# claude runner every role is also denied Edit/Write on those files
# (_claude_perm_build). A user-level read that cannot be taken -- a failed
# --guard-digest or an unresolved map registry -- is retried, and is never a
# mutation by itself: from a readable one it prints `pipeline-agent: note
# reason=config-digest-unreadable role=<role> file=<path> digests=<before>-><after>`
# and the stage keeps its result (#1348). Under a run's base copy
# (#1219: PIPELINE_CONFIG = TALOS_RUN_BASE_CONFIG) the files are the user-level
# one and that copy; a checkout config that differs from the copy at the end is
# one stderr line, `pipeline-agent: note reason=config-applies-after-merge
# role=<role> file=<path>`, not a stop.
# (hooks.post_stage, if configured, runs after the runner exits but before
# this script returns; it never changes the exit code.)
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=pipeline-paths.sh
. "$SCRIPT_DIR/pipeline-paths.sh"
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

# ── Per-role runner resolution (#167) ─────────────────────────────────────────
# Role-first: agents.roles.<role>.runner / .runner_cmd win over the global
# agents.runner / agents.runner_cmd when set. One function each, shared by
# --resolve below and the real dispatch further down, so there is exactly
# one place this precedence is decided.
# _rp_val <role> <key> -- resolve one of the four connection keys (#1214):
# runner, runner_cmd, model, effort. Precedence is the role's own entry first,
# then -- only when agents.roles.<role>.profile names another profile -- that
# profile's RESOLVED view for this role, then that view's global value; with no
# reference it is exactly the old role-then-global chain. The referenced
# profile's own `profile` key is never followed: one hop, and config load
# rejects a reference that would need a second.
#
# Only these keys redirect, plus runner_args, claude_api_credits and
# context_window (#1243, _resolve_context_window below: the window belongs to
# the model behind the connection). Everything else about the role -- mode and
# harness, prompts, gates, claude_allowed_tools, timeouts, the restamp pair,
# the fallback chain -- keeps the active profile's value, so a role borrows a
# connection and not a configuration.
_rp_val() {
  local _role="$1" _key="$2" _v _base _ref
  # Each key is spelled out here rather than composed from $_key: the
  # known-keys guard (#176) reads the literal path out of the source, and a
  # dynamic "…$_key" path would read as an undocumented key. cfg_prof takes
  # the composed path because the profile layer is not a table key.
  case "$_key" in
    runner)     _v="$(cfg "agents.roles.$_role.runner")";     _base="$(cfg agents.runner)" ;;
    runner_cmd) _v="$(cfg "agents.roles.$_role.runner_cmd")"; _base="$(cfg agents.runner_cmd)" ;;
    model)      _v="$(cfg "agents.roles.$_role.model")";      _base="$(cfg agents.model)" ;;
    effort)     _v="$(cfg "agents.roles.$_role.effort")";     _base="$(cfg agents.effort)" ;;
    *)          _v=""; _base="" ;;
  esac
  [ -z "$_v" ] || { printf '%s' "$_v"; return 0; }
  _ref="$(cfg "agents.roles.$_role.profile")"
  if [ -n "$_ref" ]; then
    _v="$(cfg_prof "$_ref" "roles.$_role.$_key")"
    [ -n "$_v" ] || _v="$(cfg_prof "$_ref" "$_key")"
    printf '%s' "$_v"
    return 0
  fi
  printf '%s' "$_base"
}

_resolve_runner() {
  _rp_val "$1" runner
}

_resolve_runner_cmd() {
  _rp_val "$1" runner_cmd
}

_resolve_model() {
  _rp_val "$1" model
}

# _resolve_effort (#271): same role-first precedence as _resolve_model above
# — agents.roles.<role>.effort wins, else the global agents.effort, else
# empty (the runner's own default, unchanged behaviour). Unlike
# agents.restamp_model/.restamp_effort, this chain has no config-derived
# default to lean on, so it is resolved here rather than in
# pipeline-config.sh, exactly like _resolve_model.
_resolve_effort() {
  _rp_val "$1" effort
}

# _resolve_context_window (#1225): same role-first precedence as _resolve_effort
# — agents.roles.<role>.context_window wins, else the global
# agents.context_window, else empty (no cap; unchanged behaviour). The profile
# layer is already folded into both keys by cfg, so an active profile's
# context_window applies with no extra work. #1243: a role that borrows another
# profile's connection (agents.roles.<role>.profile) takes the window like
# _rp_val takes the connection keys — after its own key, that profile's
# resolved roles.<role>.context_window, else its context_window (which already
# folds in the base agents.context_window), and never the active profile's: an
# empty result there means no cap. The config reader dropped a non-integer or
# out-of-range value (with its own warning), so anything that gets here is a
# token count.
_resolve_context_window() {
  local _role="$1" _w _ref
  _w="$(cfg "agents.roles.$_role.context_window")"
  [ -z "$_w" ] || { printf '%s' "$_w"; return 0; }
  _ref="$(cfg "agents.roles.$_role.profile")"
  if [ -n "$_ref" ]; then
    _w="$(cfg_prof "$_ref" "roles.$_role.context_window")"
    [ -n "$_w" ] || _w="$(cfg_prof "$_ref" context_window)"
    printf '%s' "$_w"
    return 0
  fi
  printf '%s' "$(cfg agents.context_window)"
}

# _claude_gateway (#1225): does a claude stage point at a non-Anthropic
# endpoint? The endpoint is ANTHROPIC_BASE_URL in this process's environment,
# else env.ANTHROPIC_BASE_URL in the last --settings JSON of RUNNER_ARGS
# (inline `{...}` or a readable file; the last occurrence wins, like
# _ra_effort's scan). An absent, unreadable or malformed settings value reads
# as "not a gateway" — detection never fails a stage. The host is compared
# after stripping scheme, userinfo, port and path; api.anthropic.com is
# Anthropic's own endpoint, so it is not a gateway.
_claude_gateway() {
  local _u="" _a _s="" _prev="" _host
  _u="${ANTHROPIC_BASE_URL:-}"
  if [ -z "$_u" ]; then
    for _a in ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"}; do
      case "$_a" in
        --settings=*) _s="${_a#--settings=}" ;;
        *) [ "$_prev" != "--settings" ] || _s="$_a" ;;
      esac
      _prev="$_a"
    done
    [ -n "$_s" ] || return 1
    case "$_s" in
      '{'*) ;;
      *) [ -r "$_s" ] || return 1
         _s="$(head -c 65536 "$_s" 2>/dev/null)" || return 1 ;;
    esac
    _u="$(printf '%s' "$_s" | python3 -I -c 'import json,sys
try:
    d = json.load(sys.stdin)
    v = d["env"]["ANTHROPIC_BASE_URL"]
except Exception:
    sys.exit(0)
if isinstance(v, str):
    sys.stdout.write(v)' 2>/dev/null)"
    [ -n "$_u" ] || return 1
  fi
  _host="${_u#*://}"
  _host="${_host%%[/?]*}"
  _host="${_host##*@}"
  _host="${_host%%:*}"
  _host="$(printf '%s' "$_host" | tr '[:upper:]' '[:lower:]')"
  [ -n "$_host" ] || return 1
  [ "$_host" != "api.anthropic.com" ]
}

# _ra_model: the model an explicit `--model <x>` / `--model=<x>` in RUNNER_ARGS
# names (the last one), empty when there is none (#668).
_ra_model() {
  local _a _prev="" _m=""
  for _a in ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"}; do
    case "$_a" in
      --model=*) _m="${_a#--model=}" ;;
      *) [ "$_prev" != "--model" ] || _m="$_a" ;;
    esac
    _prev="$_a"
  done
  printf '%s' "$_m"
}

# ── A profile's model from a gateway (#1216) ─────────────────────────────────
# agents.model_from (an OpenAI-compatible /v1/models URL; config load already
# refused a non-loopback host the user file does not allow-list) with a stage
# model of `auto` or none: the stage runs on the first `data[].id` the gateway
# lists, or the first one agents.model_match (a Python regex, re.search)
# matches. A concrete model, or an explicit --model in the claude runner's
# runner_args, fetches nothing. _MF_ID is the resolved id ("" = none), which
# _attempt_settings uses in place of auto/empty. _MF_OUT is the answer for the
# last URL and pattern fetched, `ok <id>` or `err <why>`; _MF_KEYS/_MF_OUTS cache
# one answer per distinct URL and pattern for this process.
_MF_ID="" _MF_OUT="" _MF_WHY="" _E_PROFILE=""
_MF_KEYS=() _MF_OUTS=()
# _mf_any: 0 when the config sets a model_from anywhere -- agents.model_from
# (the active profile's, folded in) or any profile's -- else 1, decided once per
# process (_MF_ANY: "" unchecked, 0/1). Without one, no role reads any
# model_from key: an unset key's cfg lookup falls back to the schema table
# (~12 ms), and --resolve-roles (the settings page) must not pay it per role.
_MF_ANY=""
_mf_any() {
  if [ -z "$_MF_ANY" ]; then
    local _p _ps
    _MF_ANY=1
    if [ -n "$(cfg agents.model_from)" ]; then
      _MF_ANY=0
    else
      _ps="$(cfg_src profiles)"
      local IFS=,
      for _p in $_ps; do
        if [ -n "$_p" ] && [ -n "$(cfg_prof "$_p" model_from)" ]; then _MF_ANY=0; break; fi
      done
    fi
  fi
  return "$_MF_ANY"
}
# _mf_cfg <role> url|match: agents.model_from / agents.model_match from the
# profile the role's model comes from -- the one agents.roles.<role>.profile
# borrows (#1214), as _rp_val reads the model and runner_args is read, else the
# active profile. Otherwise a role borrowing `claude` under an active `local`
# would carry the gateway id to the Anthropic connection, and a role borrowing
# `local` under `claude` would run on the literal `auto`.
_mf_cfg() {
  _mf_any || return 0
  local _ref
  _ref="${_E_PROFILE:-$(cfg "agents.roles.$1.profile")}"
  case "$2" in
    url)   if [ -n "$_ref" ]; then cfg_prof "$_ref" model_from; else cfg agents.model_from; fi ;;
    match) if [ -n "$_ref" ]; then cfg_prof "$_ref" model_match; else cfg agents.model_match; fi ;;
  esac
}
# _mf_wanted <role> <runner> <model>: 0 when this role's model comes from model_from.
_mf_wanted() {
  _mf_any || return 1
  [ -n "$(_mf_cfg "$1" url)" ] || return 1
  case "$3" in "" | auto) ;; *) return 1 ;; esac
  [ "$2" != claude ] || [ -z "$(_ra_model)" ]
}
# The fetch: GET with a 5 s timeout, no proxy, no redirect followed, at most
# 1 MB read. argv: url, pattern; the bearer token (or nothing) on stdin, so it
# is never in argv. Prints `ok <id>` or `err <why>`.
read -r -d '' _MF_PY <<'TALOS_PYmfQ3vX8kRz2Wd' || true
import json, re, sys, urllib.error, urllib.request
url, pat = sys.argv[1], sys.argv[2]
tok = sys.stdin.read().strip()
def done(s):
    sys.stdout.write(s)
    sys.exit(0)
rx = None
if pat:
    try:
        rx = re.compile(pat)
    except re.error:
        done("err bad-match")
if not re.match(r"https?://", url, re.I):
    done("err unreachable")
class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):
        return None
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), _NoRedirect)
req = urllib.request.Request(url, headers={"Accept": "application/json"})
if tok:
    req.add_header("Authorization", "Bearer " + tok)
try:
    resp = opener.open(req, timeout=5)
    code = resp.getcode()
    body = resp.read(1048577)
except urllib.error.HTTPError as e:
    done("err http-%d" % e.code)
except Exception:
    done("err unreachable")
if not 200 <= code < 300:
    done("err http-%d" % code)
try:
    if len(body) > 1048576:
        raise ValueError("too large")
    data = json.loads(body.decode("utf-8"))["data"]
    if not isinstance(data, list):
        raise ValueError("data")
except Exception:
    done("err bad-json")
ids = [d["id"] for d in data if isinstance(d, dict) and isinstance(d.get("id"), str)
       and d["id"] and not re.search(r"[\s\x00-\x1f\x7f-\x9f]", d["id"])]
if not ids:
    done("err empty")
if rx is not None:
    ids = [i for i in ids if rx.search(i)]
    if not ids:
        done("err no-match")
if "secret_shape" in globals() and (len(ids[0]) > 256 or ids[0].startswith("env:") or secret_shape(ids[0])):
    done("err unsafe-id")
done("ok " + ids[0])
TALOS_PYmfQ3vX8kRz2Wd
# _mf_fetch <role>: fill _MF_OUT for that role's URL and pattern, once per
# distinct pair per process (call it outside $(...) for the cache to outlive
# the call). The token is MODEL_FROM_TOKEN from the user-level .env only
# (talos_user_secret_get).
_mf_fetch() {
  local _url _pat _key _tok="" _i
  if [ -n "${TALOS_RUN_POLICY:-}" ] && [ -n "${TALOS_RUN_MODELS+x}" ]; then
    local _ref _model
    _key="${_E_PROFILE:-$(cfg "agents.roles.$1.profile")}"
    while read -r _ref _model; do
      if [ "$_ref" = "${_key:--}" ]; then _MF_OUT="ok $_model"; return 0; fi
    done <<<"$TALOS_RUN_MODELS"
    _MF_OUT="err run-model-missing"
    return 0
  fi
  _url="$(_mf_cfg "$1" url)"
  _pat="$(_mf_cfg "$1" match)"
  _key="$_url"$'\n'"$_pat"
  for _i in ${_MF_KEYS[@]+"${!_MF_KEYS[@]}"}; do
    if [ "${_MF_KEYS[$_i]}" = "$_key" ]; then _MF_OUT="${_MF_OUTS[$_i]}"; return 0; fi
  done
  if [ -f "$SCRIPT_DIR/pipeline-secrets.sh" ]; then
    # shellcheck source=pipeline-secrets.sh
    . "$SCRIPT_DIR/pipeline-secrets.sh"
    talos_user_secret_get _tok MODEL_FROM_TOKEN || _tok=""
  fi
  _MF_OUT="$(printf '%s' "$_tok" | python3 -I -c "$_MF_PY" "$_url" "$_pat" 2>/dev/null)" || _MF_OUT=""
  _tok=""
  case "$_MF_OUT" in "ok "?* | "err "?*) ;; *) _MF_OUT="err unreachable" ;; esac
  _MF_KEYS+=("$_key")
  _MF_OUTS+=("$_MF_OUT")
}
# _mf_resolve <role>: _mf_fetch, then 0 with _MF_ID set, or 1 with _MF_WHY set.
_mf_resolve() {
  _mf_fetch "$1"
  case "$_MF_OUT" in
    "ok "*) _MF_ID="${_MF_OUT#ok }"; _MF_WHY=""; return 0 ;;
    *) _MF_ID=""; _MF_WHY="${_MF_OUT#err }"; return 1 ;;
  esac
}

# _resolve_stage_timeout <role> [profile]: whole seconds or empty for no
# timeout. TALOS_STAGE_TIMEOUT_DIVISOR is a TEST SEAM:
# the config floor is 60 s, too long to wait in a test, so tests divide the
# configured seconds (60 / 30 = 2 s). Nothing sets it in production.
_resolve_stage_timeout() {
  local _t _d
  _t="$(_talos_stage_timeout "$@")"
  [ "$_t" != 0 ] || return 0
  command -v perl >/dev/null 2>&1 || return 0
  _d="${TALOS_STAGE_TIMEOUT_DIVISOR:-1}"
  case "$_d" in "" | 0 | *[!0-9]*) _d=1 ;; esac
  _t=$((_t / _d))
  [ "$_t" -ge 1 ] || _t=1
  printf '%s' "$_t"
}

# _resolve_fallback <role> (#418): role-first agents.fallback, one runner name
# per line (the config reader already validated the list; invalid reads absent).
_resolve_fallback() {
  local _role="$1" _f
  _f="$(cfg "agents.roles.$_role.fallback")"
  [ -n "$_f" ] || _f="$(cfg agents.fallback)"
  printf '%s' "$_f"
}

# _fallback_chain <role> <primary>: the resolved chain, one runner per line,
# without the primary (it varies by role, so config cannot check that). Notes
# each dropped entry once on stderr.
_fallback_chain() {
  local _role="$1" _primary="$2" _e _active=""
  _active="$(cfg "agents.roles.$_role.profile")"
  [ -n "$_active" ] || _active="$(cfg_src profile)"
  while IFS= read -r _e; do
    [ -n "$_e" ] || continue
    if [ "$_e" = "$_primary" ] && [ -z "$(cfg_prof "$_e" usable)" ]; then
      echo "pipeline-agent: agents.fallback lists the primary runner '$_primary' (role=$_role) -- dropped" >&2
    elif [ -n "$_active" ] && [ "$_e" = "$_active" ]; then
      echo "pipeline-agent: agents.fallback lists the active profile '$_active' (role=$_role) -- dropped" >&2
    else
      printf '%s\n' "$_e"
    fi
  done <<EOF
$(_resolve_fallback "$_role")
EOF
}

# Resolve gateway choices with the normal connection and argument rules,
# once per URL and pattern. Only model identifiers leave this invocation.
if [ "${1:-}" = --run-models ]; then
  shift
  [ -n "${TALOS_RUN_POLICY:-}" ] && [ "$#" -gt 0 ] || exit 3
  # Validate a gateway response before it can enter even the provisional
  # environment passed to the draft and queue resolvers.
  _shapes="$(cat "$SCRIPT_DIR/pipeline-secret-shapes.py")" && [ -n "$_shapes" ] || exit 3
  _MF_PY="$_shapes"$'\n'"$_MF_PY"
  _resolved_refs=" "
  for _role in "$@"; do
    _primary="$(_resolve_runner "$_role")"
    while IFS= read -r _E_PROFILE; do
      if [ -n "$_E_PROFILE" ]; then
        [ "$(cfg_prof "$_E_PROFILE" usable)" = yes ] || continue
        _ref="$_E_PROFILE"
        _runner="$(cfg_prof "$_ref" "roles.$_role.runner")"
        _model="$(cfg_prof "$_ref" "roles.$_role.model")"
        [ -n "$_runner" ] || _runner="$(cfg_prof "$_ref" runner)"
        [ -n "$_model" ] || _model="$(cfg_prof "$_ref" model)"
      else
        _ref="$(cfg "agents.roles.$_role.profile")"
        _runner="$_primary" _model="$(_resolve_model "$_role")"
      fi
      case "$_resolved_refs" in *" ${_ref:--} "*) continue ;; esac
      [ -n "$(_mf_cfg "$_role" url)" ] || continue
      RUNNER_ARGS=()
      while IFS= read -r _a; do [ -z "$_a" ] || RUNNER_ARGS+=("$_a"); done <<EOF
$(if [ -n "$_ref" ]; then cfg_prof "$_ref" runner_args; else cfg agents.runner_args; fi)
EOF
      _mf_wanted "$_role" "$_runner" "$_model" || continue
      _mf_resolve "$_role" && [[ "$_MF_ID" =~ ^[a-zA-Z0-9_./:+@-]+$ ]] || exit 4
      printf '%s %s\n' "${_ref:--}" "$_MF_ID"
      _resolved_refs="$_resolved_refs${_ref:--} "
    done < <(printf '\n'; _fallback_chain "$_role" "$_primary")
  done
  exit 0
fi

# ── Role definition lookup (#367) ─────────────────────────────────────────────
# One function decides the order for a stage run and for --resolve-profile (see
# the header). The role name reaches a path, so it is validated first: lowercase
# letters, digits and '-', starting with a letter: [a-z][a-z0-9-]* (no '/', no
# '..', no control chars). A glob range like [a-z] is locale-dependent in bash
# 3.2, so list the characters.
_valid_role_name() {
  case "$1" in
    "" | [!abcdefghijklmnopqrstuvwxyz]* | *[!abcdefghijklmnopqrstuvwxyz0123456789-]*) return 1 ;;
  esac
  return 0
}

# _neutral_profile <role>: print $PWD/.agents/talos/agents/<role>.md when it is
# a regular file reached without crossing a symlink (the file, or .agents,
# .agents/talos, .agents/talos/agents), else print nothing and return 1. A
# symlink is refused outright rather than checked for where it points: a
# committed link that resolves outside the repo must never be read as a profile.
_neutral_profile() {
  local _p="$PWD/.agents/talos/agents/$1.md" _x
  for _x in "$PWD/.agents" "$PWD/.agents/talos" "$PWD/.agents/talos/agents" "$_p"; do
    [ ! -L "$_x" ] || return 1
  done
  [ -f "$_p" ] || return 1
  printf '%s\n' "$_p"
}

# _resolve_role_profile <role> [install]: print the profile path (0), or explain
# on stderr and return 1 (not found) / 2 (invalid role name). With `install`
# (--base-profile), only the install's copy: no repo override, and no candidate
# that can be one (a $PWD-relative install, <scripts>/../../agents and
# <scripts>/../.claude/agents).
_resolve_role_profile() {
  local _role="$1" _only="${2:-}" _scripts _agents _neutral _c _alias
  if ! _valid_role_name "$_role"; then
    echo "pipeline-agent: invalid role name '$(printf '%s' "$_role" | tr -d '[:cntrl:]')' (lowercase letters, digits and '-' only, starting with a letter)" >&2
    return 2
  fi
  _scripts="$(_resolve_talos_dir pipeline-vcs.sh 2>/dev/null || true)"
  [ -z "$_only" ] || case "$_scripts" in /*) ;; *) _scripts="" ;; esac
  _agents="${_scripts:+$(cd "$_scripts/.." && pwd)/agents}"
  _neutral="$(_neutral_profile "$_role" || true)"
  # The threat role (#837) has no profile of its own: it is the security profile
  # in its Design mode, so the install's agents/security.md is its last resort.
  _alias="$_role"; [ "$_role" != threat ] || _alias=security
  if [ -n "$_only" ]; then
    set -- "${_agents:+$_agents/$_role.md}" "$SCRIPT_DIR/../agents/$_role.md" \
      "${_agents:+$_agents/$_alias.md}" "$SCRIPT_DIR/../agents/$_alias.md"
  else
    set -- "$PWD/.claude/agents/$_role.md" \
      "$_neutral" \
      "${_agents:+$_agents/$_role.md}" \
      "$SCRIPT_DIR/../agents/$_role.md" \
      "$SCRIPT_DIR/../../agents/$_role.md" \
      "$SCRIPT_DIR/../.claude/agents/$_role.md" \
      "${_agents:+$_agents/$_alias.md}" \
      "$SCRIPT_DIR/../agents/$_alias.md" \
      "$SCRIPT_DIR/../../agents/$_alias.md"
  fi
  for _c in "$@"; do
    [ -n "$_c" ] || continue
    if [ -f "$_c" ]; then printf '%s\n' "$_c"; return 0; fi
  done
  echo "pipeline-agent: role definition not found: $_role" >&2
  echo "  looked in: $PWD/.claude/agents/, $PWD/.agents/talos/agents/, ${_agents:-<no Talos install found>}/ (the install, via _resolve_talos_dir: \$TALOS_HOME, ~/.talos, \$CLAUDE_PLUGIN_ROOT, .claude/talos), $SCRIPT_DIR/../agents/, $SCRIPT_DIR/../../agents/, $SCRIPT_DIR/../.claude/agents/" >&2
  return 1
}

# _verb_resolve <role>: print the resolved runner/runner_cmd/model/effort and
# return, without running anything. Shared resolution for the orchestrator's
# native-path per-role dispatch decision (skills/pipeline/SKILL.md). Returns 2
# on a missing role, 1 on an unknown runner.
_verb_resolve() {
  local _role="${1:-}" _RESOLVED_RUNNER _fb _RP _m
  if [ -z "$_role" ]; then
    echo "Usage: pipeline-agent.sh --resolve <role>" >&2
    return 2
  fi
  _RESOLVED_RUNNER="$(_resolve_runner "$_role")"
  case "$_RESOLVED_RUNNER" in
    claude | pi | codex | gemini | antigravity | custom) : ;;
    *)
      echo "pipeline-agent: unknown agents.runner '$_RESOLVED_RUNNER' (role=$_role). Valid: claude | pi | codex | gemini | antigravity | custom" >&2
      return 1
      ;;
  esac
  # fallback= (#418): appended only when a chain resolves, so a role without
  # one keeps the exact line.
  _fb="$(_fallback_chain "$_role" "$_RESOLVED_RUNNER" 2>/dev/null | paste -sd, -)"
  # profile=/origin= (#1214): the last columns, and only on a role that
  # borrows another profile's connection -- every other row stays byte-identical.
  _RP="$(cfg "agents.roles.$_role.profile")"
  # model=auto(<id>) (#1216): a model that resolves through agents.model_from
  # shows the id the gateway lists now, or plain `auto` when it cannot be read.
  _m="$(_resolve_model "$_role")"
  if _mf_any && [ -n "$(_mf_cfg "$_role" url)" ]; then
    local RUNNER_ARGS _a
    RUNNER_ARGS=()
    while IFS= read -r _a; do
      [ -z "$_a" ] || RUNNER_ARGS+=("$_a")
    done <<EOF
$(if [ -n "$_RP" ]; then cfg_prof "$_RP" runner_args; else cfg agents.runner_args; fi)
EOF
    if _mf_wanted "$_role" "$_RESOLVED_RUNNER" "$_m"; then
      if _mf_resolve "$_role"; then _m="auto($_MF_ID)"; else _m="auto"; fi
    fi
  fi
  printf 'runner=%s runner_cmd=%s model=%s effort=%s%s%s\n' \
    "$_RESOLVED_RUNNER" \
    "$(_resolve_runner_cmd "$_role")" \
    "$_m" \
    "$(_resolve_effort "$_role")" \
    "${_fb:+ fallback=$_fb}" \
    "${_RP:+ profile=$_RP origin=role-profile}"
}
if [ "${1:-}" = "--resolve" ]; then
  _verb_resolve "${2:-}"
  exit $?
fi

# --resolve-all (#336): one line per role -- the model it will run on, its
# re-stamp model, and which config layer decided the model ("project" = the
# repo's talos.pipeline.*, "global" = the user-level file under
# ${TALOS_HOME:-$HOME/.talos}, "session default" = neither set one, so the
# role inherits the session model). Same role-first chain as _resolve_model;
# the re-stamp chain is role restamp -> agents.restamp_model -> agents.model.
# A role with a runner / runner_cmd set (#340) gets runner=/runner_origin= and
# runner_cmd=/runner_cmd_origin= appended; a role with neither has no new columns.
# The runner_cmd value is the last field, after a TAB (#342). Every other value
# is percent-encoded (space -> %20, % -> %25) by _col, so it stays one column.
# Also warns on stderr when a role file Claude Code would load still carries
# a frontmatter `model:` line: that line applies whenever the config resolves
# empty, so it defeats "the config is the only place a model is set".
if [ "${1:-}" = "--resolve-all" ]; then
  _ALL_ROLES="validator pm developer qa reviewer security adversarial docs planner threat designer"
  # key<TAB>value<TAB>layer for every agents.* key (#442); one python3 spawn.
  # "repo" is the project file; a key set by neither file (default, env) has no
  # origin to show here, so it stays empty.
  _LAYERS="$(bash "$SCRIPT_DIR/pipeline-config.sh" --show agents. 2>/dev/null)"
  _layer_of() {
    local _line _l
    while IFS= read -r _line; do
      case "$_line" in
        "$1"$'\t'*)
          _l="${_line##*$'\t'}"
          case "$_l" in
            repo) printf 'project' ;;
            global) printf 'global' ;;
          esac
          return 0 ;;
      esac
    done <<EOF
$_LAYERS
EOF
  }
  # Config values are untrusted text (the user-level file): strip control
  # characters, newlines and ESC included, so a value cannot forge a row or
  # drive the terminal. That is C0 + DEL and the UTF-8 C1 controls (U+0080-
  # U+009F, bytes c2 80..c2 9f; U+009B is a one-character CSI). Other UTF-8
  # text passes through. Only --resolve-all does this; --resolve stays as-is.
  _plain() {
    printf '%s' "$1" | python3 -I -c '
import re, sys
sys.stdout.buffer.write(re.sub(rb"[\x00-\x1f\x7f]|\xc2[\x80-\x9f]", b"", sys.stdin.buffer.read()))'
  }
  # A value in a space-separated column: _plain, then percent-encoded (% -> %25,
  # space -> %20) so it cannot end its column or start another (a model value
  # `x runner_origin=project` stays one token). Values without a space or a %
  # are unchanged. runner_cmd, the TAB-delimited last field, uses _plain alone.
  _col() {
    local _v _pct='%'
    _v="$(_plain "$1")"
    _v="${_v//"$_pct"/%25}"
    printf '%s' "${_v// /%20}"
  }
  # (#539) A profile-aware run opens with the profile and harness, and names each
  # profile it passed over; a run without profiles prints neither.
  if [ -n "$(cfg_src harness)" ]; then
    _pn="$(cfg_src profile)"; _po="$(cfg_src profile_origin)"
    printf 'profile=%s profile_origin=%s harness=%s\n' "$(_col "${_pn:-none}")" "$(_col "${_po:-none}")" "$(_col "$(cfg_src harness)")"
    while IFS= read -r _sk; do
      [ -z "$_sk" ] || echo "pipeline-agent: [warn] profile '$(_plain "${_sk%%:*}")' skipped: $(_plain "${_sk#*:}")" >&2
    done <<EOF
$(cfg_src profile_skipped)
EOF
  fi
  for _r in $_ALL_ROLES; do
    _m="$(_col "$(_resolve_model "$_r")")"
    if [ -n "$(cfg "agents.roles.$_r.model")" ]; then
      _origin="$(_layer_of "agents.roles.$_r.model")"
    elif [ -n "$(cfg agents.model)" ]; then
      _origin="$(_layer_of agents.model)"
    else
      _origin="session default"
    fi
    _rs="$(cfg "agents.roles.$_r.restamp_model")"
    [ -n "$_rs" ] || _rs="$(cfg agents.restamp_model)"
    [ -n "$_rs" ] || _rs="$(cfg agents.model)"
    # runner / runner_cmd (#340): appended, and only when one is set, so a role
    # with neither keeps the exact four-column line. A user-level runner applies
    # to every repo, so say which layer supplied it. Same role-first chain as
    # _resolve_runner / _resolve_runner_cmd.
    _extra=""
    _rv="$(cfg "agents.roles.$_r.runner")"
    if [ -n "$_rv" ]; then
      _extra="$_extra runner=$(_col "$_rv") runner_origin=$(_layer_of "agents.roles.$_r.runner")"
    else
      # Only an explicitly set agents.runner is shown: a table default (claude)
      # is not a configured value, so ask the layer map whether a file set it.
      _rv=""
      [ -z "$(_layer_of agents.runner)" ] || _rv="$(cfg agents.runner)"
      [ -z "$_rv" ] || _extra="$_extra runner=$(_col "$_rv") runner_origin=$(_layer_of agents.runner)"
    fi
    # runner_cmd is free text (spaces, even the words "runner_cmd_origin="), so it
    # goes LAST and after a TAB, which _plain strips from every value: its origin
    # comes first as an ordinary column, and `cut -f2-` on the TAB yields the
    # whole `runner_cmd=<value>` field no matter what the value holds (#342).
    _cmd=""
    _rv="$(cfg "agents.roles.$_r.runner_cmd")"
    if [ -n "$_rv" ]; then
      _extra="$_extra runner_cmd_origin=$(_layer_of "agents.roles.$_r.runner_cmd")"
      _cmd="$(printf '\trunner_cmd=%s' "$(_plain "$_rv")")"
    else
      _rv="$(cfg agents.runner_cmd)"
      if [ -n "$_rv" ]; then
        _extra="$_extra runner_cmd_origin=$(_layer_of agents.runner_cmd)"
        _cmd="$(printf '\trunner_cmd=%s' "$(_plain "$_rv")")"
      fi
    fi
    # fallback / fallback_origin (#418): pre-TAB columns, only when a chain resolves.
    _fb="$(_fallback_chain "$_r" "$(_resolve_runner "$_r")" 2>/dev/null | paste -sd, -)"
    if [ -n "$_fb" ]; then
      if [ -n "$(cfg "agents.roles.$_r.fallback")" ]; then
        _fbo="$(_layer_of "agents.roles.$_r.fallback")"
      else
        _fbo="$(_layer_of agents.fallback)"
      fi
      _extra="$_extra fallback=$(_col "$_fb") fallback_origin=$_fbo"
    fi
    printf 'role=%s model=%s restamp_model=%s origin=%s%s%s\n' "$_r" "$_m" "$(_col "$_rs")" "$_origin" "$_extra" "$_cmd"
    for _dir in "$PWD/.claude/agents" "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/agents"; do
      _f="$_dir/$_r.md"
      [ -f "$_f" ] || continue
      if awk 'NR==1 && /^---$/ {fm=1; next} fm && /^---$/ {exit} fm && /^model:/ {found=1} END {exit !found}' "$_f"; then
        echo "pipeline-agent: [warn] $_f still sets model: in its frontmatter; it applies whenever the config resolves empty -- remove the line so the Talos config is the only source" >&2
      fi
    done
    # (#367) The scan above covers only the two directories Claude Code loads:
    # the adapter strips frontmatter, so a model: line in the neutral file
    # $PWD/.agents/talos/agents/<role>.md never applies and is not warned about.
    # The neutral file itself is warned about when it is shadowed, or when the
    # native Claude path (which never reads it) would be the one running the
    # role: one stderr line per role, stdout untouched.
    _np="$(_neutral_profile "$_r" || true)"
    if [ -n "$_np" ]; then
      if [ -f "$PWD/.claude/agents/$_r.md" ]; then
        echo "pipeline-agent: [warn] $_np is shadowed by $PWD/.claude/agents/$_r.md; the adapter and pi inline paths read the .claude/agents file" >&2
      elif [ "$(_resolve_runner "$_r")" = "claude" ] && [ "$(cfg agents.subagents)" != "false" ]; then
        echo "pipeline-agent: [warn] $_np is read only by the adapter and pi inline paths; the native Claude path does not read it -- put the profile in $PWD/.claude/agents/$_r.md for role $_r" >&2
      fi
    fi
  done
  exit 0
fi

# --resolve-skills <role> (#1356): delegate to pipeline-skills.sh list, so a
# duplicate skill name resolves to exactly one winner (role/agent > repo >
# global) and nothing is merged. Invalid <role> is pipeline-skills.sh's exit 2.
if [ "${1:-}" = "--resolve-skills" ]; then
  if [ -z "${2:-}" ]; then
    echo "Usage: pipeline-agent.sh --resolve-skills <role>" >&2
    exit 2
  fi
  bash "$SCRIPT_DIR/pipeline-skills.sh" list "$2"
  exit $?
fi

# --resolve-profile <role> (#367): print the role definition a stage run would
# use, from the same _resolve_role_profile. pi inline mode finds its profile
# with this instead of re-deriving the order in prose.
if [ "${1:-}" = "--resolve-profile" ]; then
  if [ -z "${2:-}" ]; then
    echo "Usage: pipeline-agent.sh --resolve-profile <role>" >&2
    exit 2
  fi
  _resolve_role_profile "$2"
  exit $?
fi

# --base-profile <role> <branch> (#1169): the text of the profile a stage that
# judges a PR runs on (see the header). <branch> is fetched from origin first, and a base that
# cannot be fetched or listed exits 1: unread is not "no override there".
# `ls-tree` names the entry's mode, so only a regular file on the base is read: a
# symlink, a directory or a submodule there is skipped.
if [ "${1:-}" = "--base-profile" ]; then
  if [ -z "${2:-}" ] || [ -z "${3:-}" ]; then
    echo "Usage: pipeline-agent.sh --base-profile <role> <branch>" >&2
    exit 2
  fi
  if _valid_role_name "$2"; then
    _ref="refs/remotes/origin/$3"
    GIT_TERMINAL_PROMPT=0 git fetch --quiet origin "+refs/heads/$3:$_ref" < /dev/null > /dev/null 2>&1 \
      || { echo "pipeline-agent: cannot fetch $3 from origin: the base's role profile is unread" >&2; exit 1; }
    for _p in ".claude/agents/$2.md" ".agents/talos/agents/$2.md"; do
      _entry="$(git ls-tree "$_ref" -- "$_p")" \
        || { echo "pipeline-agent: cannot read $_p on origin/$3" >&2; exit 1; }
      case "$_entry" in
        "100644 blob "* | "100755 blob "*)
          _entry="${_entry#* blob }"
          git cat-file blob "${_entry%%$'\t'*}"
          exit $? ;;
      esac
    done
  fi
  _file="$(_resolve_role_profile "$2" install)" || exit $?
  cat "$_file"
  exit $?
fi

# --check-effort <role> (#445): the native-path effort notice, as a verb so the
# orchestrator playbook carries one call instead of the resolution prose. Config
# is advisory there (no per-spawn effort parameter; the orchestrator never writes
# a tracked file), so this only compares the resolved value with the role file's
# committed `effort:` frontmatter and names both on one stdout line.
# _verb_check_effort <role>: prints the notice (nothing when there is none).
_verb_check_effort() {
  local _role="${1:-}" _cfg _file _fm="" _show
  if [ -z "$_role" ]; then
    echo "Usage: pipeline-agent.sh --check-effort <role>" >&2
    return 2
  fi
  _valid_role_name "$_role" || { _resolve_role_profile "$_role" >/dev/null; return $?; }
  [ "$(_resolve_runner "$_role")" = "claude" ] || return 0
  _cfg="$(_resolve_effort "$_role")"
  # Same enum the config reader enforces (an invalid value reads as unset).
  case "$_cfg" in low | medium | high | max) : ;; *) return 0 ;; esac
  _file="$(_resolve_role_profile "$_role" 2>/dev/null || true)"
  if [ -n "$_file" ]; then
    # The raw value never reaches the output: CR, an inline YAML comment and one
    # pair of surrounding quotes are stripped, then only the four effort names
    # are accepted; anything else (control bytes, long text) prints <invalid>.
    _fm="$(awk 'NR==1 { if ($0 !~ /^---[ \t\r]*$/) exit; next }
      /^---[ \t\r]*$/ { exit }
      /^effort:/ { v = $0; sub(/^effort:[ \t]*/, "", v); sub(/\r$/, "", v)
        sub(/^#.*$/, "", v); sub(/[ \t]+#.*$/, "", v); sub(/[ \t]+$/, "", v)
        if (v ~ /^".*"$/ || v ~ /^\047.*\047$/) v = substr(v, 2, length(v) - 2)
        print v; exit }' "$_file" | head -c 64)"
    case "$_fm" in "" | low | medium | high | max) : ;; *) _fm="<invalid>" ;; esac
  fi
  [ -n "$_file" ] && [ "$_cfg" = "$_fm" ] && return 0
  if [ -z "$_file" ]; then _show="role file not found"
  elif [ -z "$_fm" ]; then _show="its frontmatter has no effort:"
  else _show="its frontmatter has effort=$_fm"; fi
  printf "talos: notice: role '%s' has effort=%s in config but %s -- native path uses the committed frontmatter; config effort is advisory here\n" \
    "$_role" "$_cfg" "$_show"
}
if [ "${1:-}" = "--check-effort" ]; then
  _verb_check_effort "${2:-}"
  exit $?
fi

# --resolve-roles <role>...: --resolve and --check-effort for every role in ONE
# process (talos.sh env resolves all nine roles with it instead of spawning two
# children per role). Five NUL-terminated fields per role: role, the --resolve
# exit status, its line, the --check-effort exit status ("" when it was not run:
# the resolve failed) and its notice. A line can hold a newline, so NUL is the
# only safe separator. No role is a usage error (2).
if [ "${1:-}" = "--resolve-roles" ]; then
  shift
  [ "$#" -gt 0 ] || { echo "Usage: pipeline-agent.sh --resolve-roles <role>..." >&2; exit 2; }
  # One gateway fetch per distinct URL (#1216): filled here, outside the
  # per-role $(...), so each role's _verb_resolve reads the cached answer. A
  # role borrowing a profile reads that profile's model_from (_mf_cfg). A
  # config with no model_from at all skips this and every per-role check.
  if _mf_any; then
    for _RR_ROLE in "$@"; do
      [ -z "$(_mf_cfg "$_RR_ROLE" url)" ] || _mf_fetch "$_RR_ROLE"
    done
  fi
  for _RR_ROLE in "$@"; do
    _RR_LINE="$(_verb_resolve "$_RR_ROLE")"; _RR_RC=$?
    _RR_CRC="" _RR_NOTICE=""
    if [ "$_RR_RC" -eq 0 ]; then _RR_NOTICE="$(_verb_check_effort "$_RR_ROLE")"; _RR_CRC=$?; fi
    printf '%s\0%s\0%s\0%s\0%s\0' "$_RR_ROLE" "$_RR_RC" "$_RR_LINE" "$_RR_CRC" "$_RR_NOTICE"
  done
  exit 0
fi

# ── Provider-error classification (#418) ──────────────────────────────────────
# _classify_exit <runner> <rc> <file>... sets CLASS (ok | provider | task) and
# CLASS_DETAIL (a short fixed token, e.g. 429) -- globals, not stdout, so the
# detail survives without a subshell. ONE function holds the whole table.
#   ok        rc 0.
#   provider  rc 75 (EX_TEMPFAIL) from ANY runner or runner_cmd, the one signal
#             that is stable and the documented contract for `custom`; else a
#             runner-specific, LINE-ANCHORED error shape in the last 20 lines of
#             each <file> (at most 64 KB). A bare "429" or "rate limit" in model
#             prose never matches, because every shape starts at the line start.
#   task      everything else, including any unrecognised non-zero exit. The
#             failure mode is the existing behaviour, never a silent provider
#             switch.
# Per-runner patterns. UNVERIFIED, except one: the claude "You've hit your
# monthly spend limit" line was captured from a real run on 2026-10-04 (#540).
# The others were not captured from a real CLI run (the only other observed
# signal is the spend-limit 429 in tasks/lessons.md); they are candidates and a
# pattern that stops matching only means a provider error falls back to `task`. A runner with no entry below (codex, gemini,
# antigravity, pi, custom) ships exit-75-only until its patterns are captured.
# The API credits switch (#616, _run_stage) relies on the claude `quota` class:
# it reruns a keyed attempt on the plan login only for that class. The
# credit-balance shape is NOT captured from a real run for that pool (the plan's
# monthly API credits); if the real text differs, an exhausted pool stays `task`
# and the stage fails as it does today, it never switches silently.
# _cls_window <file>...: the text the classifier and _quota_reset_s read: the
# last 20 lines (at most 64 KB) of each file, then (#1677) the strings Claude
# Code meant to show from each line of it that is a JSON object (or an array of
# objects) with "type":"result": its `result` string and each string of its
# `errors` array, one per line with newlines folded to spaces, so a line-anchored
# pattern is anchored to the start of that string and nowhere else. One Python
# reader (pipeline-window.py): bytes decoded with errors="replace", lines split on
# "\n" only, so no locale and no byte value cuts the read short.
_cls_window() {
  python3 -I "$SCRIPT_DIR/pipeline-window.py" window "$@" 2>/dev/null || :
}

# The model names a Claude limit message can carry.
_CLAUDE_MODELS='([Ff]able|[Hh]aiku|[Oo]pus|[Ss]onnet)'
CLASS="" CLASS_DETAIL=""
_classify_exit() {
  local _runner="$1" _rc="$2" _txt=""
  shift 2
  CLASS="task"; CLASS_DETAIL=""
  case "$_rc" in
    0) CLASS="ok"; return 0 ;;
    75) CLASS="provider"; CLASS_DETAIL="exit75"; return 0 ;;
  esac
  _txt="$(_cls_window "$@")"
  _cls_has() { LC_ALL=C grep -Eq "$1" <<<"$_txt"; }
  # #540: a stage that hit agents.stage_timeout_s (rc 124 AND the reason line
  # _tmo prints) is a task failure whatever else the runner printed before it
  # hung: a timeout never fails over. Checked before any runner-specific shape.
  if [ "$_rc" = 124 ] && _cls_has '^pipeline-agent: reason=stage-timeout '; then
    CLASS="task"; CLASS_DETAIL="timeout"
    unset -f _cls_has
    return 0
  fi
  case "$_runner" in
    claude)
      # The "You've hit your ... limit" line is the quota exit Claude Code really
      # prints (#540): straight or curly apostrophe, 0-4 words before "limit",
      # which must end the line or be followed by " ·" or "." -- so a sentence
      # that merely starts that way ("...your limit of 3 retries") stays `task`.
      # `<window> limit reached` (#1681) is one too, for the windows Claude has and
      # its model names only: "Retry limit reached" in a report stays `task`.
      if _cls_has '^(API Error: [0-9]{3} .*)?([Cc]redit balance is too low|(Claude AI )?[Uu]sage limit reached)' \
         || _cls_has "^([Cc]laude )?(5-hour|[Dd]aily|[Ww]eekly|[Mm]onthly|[Ss]ession|[Uu]sage|$_CLAUDE_MODELS( [0-9.]+)?) limit reached" \
         || _cls_has "^You('ve|’ve| have) hit your ([A-Za-z-]+ ){0,4}limit( ·|\\.|\$)"; then
        CLASS="provider"; CLASS_DETAIL="quota"
      elif _cls_has '^(API Error: 401( |$)|Invalid API key|API Error: .*authentication_error)'; then
        CLASS="provider"; CLASS_DETAIL="auth"
      elif _cls_has '^API Error: 429( |$)'; then
        CLASS="provider"; CLASS_DETAIL="429"
      elif _cls_has '^API Error: (5[0-9]{2}( |$)|.*overloaded_error)'; then
        CLASS="provider"; CLASS_DETAIL="overloaded"
      elif _cls_has '^((API Error|Error): .*(ECONNRESET|ETIMEDOUT|ENOTFOUND)|getaddrinfo ENOTFOUND|connect ETIMEDOUT|read ECONNRESET)'; then
        CLASS="provider"; CLASS_DETAIL="network"
      fi
      ;;
  esac
  unset -f _cls_has
  return 0
}

# _quota_reset_s <file>... (#1207): the seconds a provider-quota failure is
# worth waiting, and what the message said: `<secs> <read|unread> [<model>]`. The
# reset it names (case-insensitive) is read over the last 20 lines (at most
# 64 KB) of each file -- the same window _classify_exit reads: `resets
# <H|H:MM><am|pm>` is the next occurrence of that clock time (tomorrow when it
# has passed today), clamped 1..86400, unless it passed in the last 2 hours: then
# the message still names that reset, which is late, and it is unread (#1681).
# 2 hours cover the retries of an unread reset at 0, 15 and 45 minutes and at
# 1 h 45; a real reset 22 to 24 hours ahead costs only those. `resets <Mon> <D> at <H|H:MM><am|pm>`
# (#1681) is that date, at most 31 days ahead. Both are in the `(<zone>)` that
# follows, else in local time. No match, no parse or an unknown zone: `900
# unread`. <model> is the one model the limit is on. TALOS_NOW (epoch seconds)
# fixes the clock in tests.
# Callers set _QUOTA_RESET_S from it while the attempt's output files still
# exist (the credits path removes them inside _run_stage); the end-of-script
# quota block reads the global.
_QUOTA_RESET_S=""
_quota_reset_s() {
  _cls_window "$@" | python3 -I -c '
import datetime, os, re, sys
text = sys.stdin.read()
m = re.search(r"(?m)^(?:You(?:\x27ve|\u2019ve| have) hit your (?:[A-Za-z-]+ ){0,3}?|(?:[Cc]laude )?)" + sys.argv[1] + r"( [0-9.]+| [A-Za-z-]+){0,2} limit\b", text)
model = " " + m.group(1).lower() if m else ""
MONTHS = "jan feb mar apr may jun jul aug sep oct nov dec".split()
def done(secs, how):
    print("%d %s%s" % (secs, how, model)); sys.exit(0)
m = re.search(r"(?i)\bresets\s+(?:(%s)[a-z]*\.?\s+(\d{1,2})\s+at\s+)?(1[0-2]|0?[1-9])(?::([0-5]\d))?\s*([ap])m\b(?:\s*\(([A-Za-z0-9_+/-]+)\))?" % "|".join(MONTHS), text)
if not m:
    done(900, "unread")
mon, day, h, mi, ap, zone = m.groups()
fixed = os.environ.get("TALOS_NOW", "")
now = datetime.datetime.fromtimestamp(float(fixed)) if fixed.isdigit() else datetime.datetime.now()
try:
    now = now.astimezone()
    if zone:
        import zoneinfo
        now = now.astimezone(zoneinfo.ZoneInfo(zone))
    t = now.replace(hour=int(h) % 12 + (12 if ap.lower() == "p" else 0), minute=int(mi or 0), second=0, microsecond=0)
    if mon:
        t = t.replace(month=MONTHS.index(mon.lower()) + 1, day=int(day))
        # A date far behind is next year (December naming January).
        if now - t > datetime.timedelta(days=180):
            t = t.replace(year=t.year + 1)
    else:
        day = datetime.timedelta(days=1)
        if t <= now:
            t += day
        if now.timestamp() - (t - day).timestamp() <= 7200:
            done(900, "unread")
except Exception:
    done(900, "unread")
s = int(t.timestamp() - now.timestamp())
if not mon:
    s = min(86400, max(1, s))
elif s < 1 or s > 31 * 86400:
    done(900, "unread")
done(s, "read")
' "$_CLAUDE_MODELS" 2>/dev/null || printf '900 unread'
}
# _quota_model: the model the last quota message was about, or nothing.
_quota_model() { local _m="${_QUOTA_RESET_S#* }"; case "$_m" in *' '*) printf '%s' "${_m#* }" ;; esac; }

# _keep_failed <runner> <err-file> <out-file> (#1677): a claude attempt that
# ended `task` with a non-zero exit keeps the last 64 KB of its stderr and stdout
# (and, for a JSON-mode attempt, the raw object) in <git common dir>/talos/
# last-failed/<role>.out, overwritten each time and never committed, and names
# the path on stderr for `talos.sh run` to quote. Best effort: it never fails a stage.
_keep_failed() {
  local _cd _d _f
  [ "$1" = claude ] && [ "${RC:-0}" -ne 0 ] && [ "$CLASS" = task ] || return 0
  _cd="$(git rev-parse --git-common-dir 2>/dev/null)" && [ -n "$_cd" ] || return 0
  case "$_cd" in /*) : ;; *) _cd="$(cd "$_cd" 2>/dev/null && pwd)" || return 0 ;; esac
  _d="$_cd/talos/last-failed"; _f="$_d/$ROLE.out"
  ( umask 077
    mkdir -p "$_d" || exit 1
    { printf '== stderr ==\n'; tail -c 65536 "$2"; printf '\n== stdout ==\n'; tail -c 65536 "$3"
      [ -z "$_FAIL_RAW" ] || printf '\n== raw claude output ==\n%s\n' "$_FAIL_RAW"
    } >"$_f.$$" 2>/dev/null && mv "$_f.$$" "$_f" ) 2>/dev/null || return 0
  echo "pipeline-agent: last-failed=$_f" >&2
}

# ── Provider down-tracking (#418) ─────────────────────────────────────────────
# .talos/providers.json: {key: {"down_until", "reason", "since"}}, in the
# repository's common git directory's parent (like pipeline-events.sh path), so a
# worktree and the main checkout share it. Bookkeeping never blocks a stage: a
# missing repo, an unreadable or corrupt file reads as "nothing is down" with one
# warning, and a failed write only warns. Reads are lock-free; writes are atomic
# (temp file + rename) under with_lock.
if [ -f "$SCRIPT_DIR/pipeline-lock.sh" ]; then
  # shellcheck source=pipeline-lock.sh
  . "$SCRIPT_DIR/pipeline-lock.sh"
fi

_prov_path() {
  local _cd
  _cd="$(git rev-parse --git-common-dir 2>/dev/null)" || return $?  # git's own status
  [ -n "$_cd" ] || return 1
  case "$_cd" in
    /*) : ;;
    *) _cd="$(cd "$(dirname "$_cd")" 2>/dev/null && pwd)/$(basename "$_cd")" ;;
  esac
  printf '%s/.talos/providers.json' "$(dirname "$_cd")"
}

# The runner ids this script accepts for --classify, --mark-down and the
# providers.json filter: ONE list, read by _is_runner_id and _prov_down.
# tests/test-runner-failover.sh pins it to TALOS_RUNNERS.
_RUNNER_IDS="claude pi codex gemini antigravity custom"

# Automatic marks apply to one connection: profile:<name>:<runner>, or
# bare:<runner> (stored under the original runner key with scope=bare).
# Unscoped runner keys from --mark-down and older installs apply to both.
# _prov_down <file> [rows|profiles]: internal keys for the chain, or the
# name<TAB>down_until<TAB>reason rows for bare runners or profile selection.
_prov_down() {
  [ -f "$1" ] || return 0
  python3 -I - "$1" "$_RUNNER_IDS" "${2:-}" <<'PYEOF'
import datetime, json, re, sys
path, mode = sys.argv[1], sys.argv[3]
try:
    with open(path) as f:
        data = json.load(f)
    if not isinstance(data, dict):
        raise ValueError("not a mapping")
except Exception as e:
    sys.stderr.write("pipeline-agent: [warn] %r unreadable or corrupt (%s) -- treating every runner as up\n" % (path, type(e).__name__))
    sys.exit(0)
now = datetime.datetime.now(datetime.timezone.utc)
known = sys.argv[2].split()
for name, ent in data.items():
    try:
        until = datetime.datetime.strptime(ent["down_until"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc)
    except Exception:
        continue
    if until <= now:
        continue
    if name in known:
        if ent.get("scope") == "bare":
            if mode == "profiles":
                continue
            if not mode:
                name = "bare:" + name
    else:
        profile = re.fullmatch(r"profile:[A-Za-z0-9][A-Za-z0-9_-]{0,31}:([a-z]+)", name)
        if mode == "rows" or not profile or profile[1] not in known:
            continue
    if mode:
        why = "".join(c if c.isascii() and (c.isalnum() or c in ":._-") else "_" for c in str(ent.get("reason", "")))[:60]
        print("%s\t%s\t%s" % (name, ent["down_until"], why))
    else:
        print(name)
PYEOF
}

# _prov_write <file> <key> <reason> <seconds>: read-modify-write; expired
# entries are pruned. Run under with_lock by _prov_mark_down.
_prov_write() {
  python3 -I - "$1" "$2" "$3" "$4" <<'PYEOF'
import datetime, json, os, sys
path, runner, reason, secs = sys.argv[1:5]
fmt = "%Y-%m-%dT%H:%M:%SZ"
utc = datetime.timezone.utc
now = datetime.datetime.now(utc)
try:
    with open(path) as f:
        data = json.load(f)
    if not isinstance(data, dict):
        data = {}
except Exception:
    data = {}
keep = {}
for name, ent in data.items():
    try:
        if datetime.datetime.strptime(ent["down_until"], fmt).replace(tzinfo=utc) > now:
            keep[name] = ent
    except Exception:
        pass
reason = "".join(c for c in reason if 32 <= ord(c) != 127)[:200]
mark = {
    "down_until": (now + datetime.timedelta(seconds=0 if reason == "model-clear" else int(secs))).strftime(fmt),
    "reason": reason,
    "since": now.strftime(fmt),
}
if runner.startswith("bare:"):
    runner = runner[5:]
    mark["scope"] = "bare"
if reason == "model-clear":
    import re
    family = re.search(r"(?:^|[-_./:])(opus|sonnet|haiku|fable)(?=$|[^a-z])", secs.lower())
    if not family or runner + family[1] not in data:
        sys.exit(0)
    keep.pop(runner + family[1], None)
else:
    keep[runner] = mark
tmp = "%s.tmp.%d" % (path, os.getpid())
with open(tmp, "w") as f:
    json.dump(keep, f, indent=1, sort_keys=True)
    f.write("\n")
os.replace(tmp, path)
PYEOF
}

# _prov_mark_down <key> <class:detail> [secs]: record the connection as down.
# [secs] overrides agents.provider_down_s (#1207: a provider-quota mark lives
# until the parsed reset time, not the generic TTL); unchanged when absent.
_prov_mark_down() {
  local _file _secs
  _file="$(_prov_path)" || { echo "pipeline-agent: [warn] not in a git repository -- cannot record $1 as down" >&2; return 0; }
  if [ -n "${3:-}" ]; then _secs="$3"; else _secs="$(cfg agents.provider_down_s)"; fi
  # #517: providers.json deliberately stays in-tree (<root>/.talos/) --
  # self-ignore .talos/ via info/exclude before mkdir, never via a tracked
  # .gitignore commit. The helper is idempotent and never fails.
  _talos_ignore_in_tree
  mkdir -p "$(dirname "$_file")" 2>/dev/null || { echo "pipeline-agent: [warn] cannot create $(dirname "$_file") -- $1 not recorded as down" >&2; return 0; }
  if command -v with_lock >/dev/null 2>&1; then
    with_lock "$_file" 5 -- _prov_write "$_file" "$1" "$2" "$_secs" \
      || echo "pipeline-agent: [warn] could not write $_file" >&2
  else
    _prov_write "$_file" "$1" "$2" "$_secs" || echo "pipeline-agent: [warn] could not write $_file" >&2
  fi
  return 0
}

_is_runner_id() {
  local _id
  for _id in $_RUNNER_IDS; do
    [ "$_id" != "$1" ] || return 0
  done
  return 1
}

# --classify <runner> <rc> <file|->: print the class on stdout, exit 0.
if [ "${1:-}" = "--classify" ]; then
  _CL_FILE="${4:-}"
  if ! _is_runner_id "${2:-}" || [ -z "${3:-}" ] || [ -z "$_CL_FILE" ]; then
    echo "Usage: pipeline-agent.sh --classify <runner> <rc> <file|->" >&2
    exit 2
  fi
  case "$3" in *[!0-9]*) echo "pipeline-agent: --classify: <rc> must be an integer" >&2; exit 2 ;; esac
  if [ "$_CL_FILE" = "-" ]; then
    _CL_TMP="$(mktemp "${TMPDIR:-/tmp}/talos-classify.XXXXXX")" || exit 2
    cat >"$_CL_TMP"
    _CL_FILE="$_CL_TMP"
  elif [ ! -r "$_CL_FILE" ]; then
    echo "pipeline-agent: --classify: cannot read '$_CL_FILE'" >&2
    exit 2
  fi
  _classify_exit "$2" "$3" "$_CL_FILE"
  [ -z "${_CL_TMP:-}" ] || rm -f "$_CL_TMP"
  printf '%s\n' "$CLASS"
  exit 0
fi

# --mark-down <runner> <class:detail>: record the runner as down.
if [ "${1:-}" = "--mark-down" ]; then
  if ! _is_runner_id "${2:-}" || [ -z "${3:-}" ]; then
    echo "Usage: pipeline-agent.sh --mark-down <runner> <class:detail>" >&2
    exit 2
  fi
  _prov_mark_down "$2" "$3"
  exit 0
fi

# --down-rows (#539): name<TAB>down_until<TAB>reason per runner currently down,
# from the same reader the failover chain uses. pipeline-config.sh asks for it to
# skip a profile whose runner is down; it needs no config, so it never loads one.
# Exit 0 means the marks were read: a git that gave no answer or a reader that
# died is not "nothing down", and the caller says so (#1414).
if [ "${1:-}" = "--down-rows" ]; then
  _DR_FILE="$(_prov_path)" || {
    _DR_RC=$?
    if [ "$_DR_RC" -eq 128 ]; then
      # 128 is "not a checkout" and also a checkout git refuses (ownership):
      # only the first has no marks to read.
      case "$(git rev-parse --git-common-dir 2>&1 >/dev/null)" in
        *"dubious ownership"*|*safe.directory*) exit 3 ;;
      esac
      exit 0
    fi
    exit "$_DR_RC"
  }
  if [ "${2:-}" = --profiles ]; then _prov_down "$_DR_FILE" profiles; else _prov_down "$_DR_FILE" rows; fi
  exit
fi

# A probe runs just the connection resolver, without credentials, hooks or prompts.
_PROBE=""
if [ "${1:-}" = --availability ]; then _PROBE=1; shift; fi
ROLE="${1:-}"
unset TASK ROLE_BODY _HOOK_CONTEXT _OBS_CONTEXT
TASK="${2:-}"
# Export TALOS_ROLE so runner_cmd (runner=custom) can route by role.
# ROLE is kept as the local variable used for role-file lookup below.
TALOS_ROLE="$ROLE"
export TALOS_ROLE

# Export per-agent identity so verify: commands can self-check their environment.
# TALOS_ISSUE is set by the caller (e.g. TALOS_ISSUE=54 pipeline-agent.sh qa "<prompt>").
# Two-arg callers that do not set TALOS_ISSUE are unaffected: TALOS_ISSUE_NUMBER is
# exported as the empty string, which is distinct from an unset variable and lets
# verify scripts distinguish "Talos did not set this" from any real issue number.
# TALOS_WORKTREE_PATH is the working directory at invocation time — the worktree root.
#
# Validate TALOS_ISSUE: must be empty or a plain non-negative integer.
# Empty is allowed — two-arg callers never set TALOS_ISSUE and must keep working.
# Anything else (shell metacharacters, whitespace, non-digits) is rejected with exit 2.
_raw_issue="${TALOS_ISSUE:-}"
if [ -n "$_raw_issue" ]; then
  case "$_raw_issue" in
    *[!0-9]*)
      echo "pipeline-agent: TALOS_ISSUE must be a plain integer (got: $_raw_issue)" >&2
      exit 2
      ;;
  esac
fi
TALOS_ISSUE_NUMBER="$_raw_issue"
# TALOS_PR is the stage's PR when one exists (the run driver and an adapter-path
# orchestrator set it next to TALOS_ISSUE): recorded on the stage events, never
# exported to the runner. Empty is no PR; anything but digits is rejected.
_stage_pr="${TALOS_PR:-}"
case "$_stage_pr" in
  *[!0-9]*)
    echo "pipeline-agent: TALOS_PR must be a plain integer (got: $_stage_pr)" >&2
    exit 2
    ;;
esac
TALOS_WORKTREE_PATH="$PWD"
# TALOS_EFFORT (#271): role-first resolved agents.effort, same precedence as
# _resolve_model. Empty when neither the role nor the global key is set. The
# claude case below passes it as `--effort <level>` (#1132, see
# _claude_effort); a runner_cmd maps it to its own CLI's effort/reasoning flag.
TALOS_EFFORT="$(_resolve_effort "$ROLE")"
# _CTX_WINDOW (#1225): the role-first resolved agents.context_window, in tokens;
# empty when neither key is set (a borrowing role reads the borrowed profile's
# view, #1243). Used for the claude child's
# CLAUDE_CODE_AUTO_COMPACT_WINDOW and the custom runner's TALOS_CONTEXT_WINDOW,
# and to gate the gateway notice below. Deliberately not exported here: it is
# per-role state, and _run_runner scopes each export to one attempt.
_CTX_WINDOW="$(_resolve_context_window "$ROLE")"
# TALOS_SHAPE (#1132): the dispatch's prompt shape, for this script only: unset
# so a nested pipeline-agent.sh inside the stage never inherits it.
_STAGE_SHAPE="${TALOS_SHAPE:-}"
unset TALOS_SHAPE
_PARALLEL="${TALOS_PARALLEL_CHILD:-}"
unset TALOS_PARALLEL_CHILD
export TALOS_ISSUE_NUMBER TALOS_WORKTREE_PATH TALOS_EFFORT
# vcs.token_command (#1590): the stage session gets the command's token as
# GH_TOKEN, GITHUB_TOKEN (and the vcs.token_env variable), an empty GH_CONFIG_DIR
# and the `talos.sh git-credential` helper for HTTPS pushes (GIT_CONFIG_COUNT,
# appended). Unset: nothing changes. A failed command ends the stage before it starts.
# A parallel child has no shell and makes no commit: it gets neither this nor the
# commit identity below (which rewrites a hooks directory its siblings share).
if [ -z "$_PROBE$_PARALLEL" ] && [ -n "$(cfg vcs.token_command)" ]; then
  [ -f "$SCRIPT_DIR/pipeline-token.sh" ] || { echo "talos: pipeline-token.sh missing; reinstall Talos" >&2; exit 1; }
  . "$SCRIPT_DIR/pipeline-token.sh"
  if ! _talos_token_export; then
    echo "pipeline-agent: reason=token-command-failed role=$ROLE" >&2
    exit 1
  fi
  _talos_token_stage_env "$SCRIPT_DIR" || {
    echo "pipeline-agent: reason=token-command-failed role=$ROLE (no empty GH_CONFIG_DIR could be made)" >&2
    exit 1
  }
fi

# _commit_identity (#1592): vcs.commit_author (`Name <email>`) is the author and
# committer of every commit the stage makes, exported as GIT_AUTHOR_* and
# GIT_COMMITTER_* for every git child. In a git work tree each commit also gets
# a `Co-authored-by: <login> <<id>+<login>@users.noreply.github.com>` trailer
# for the issues.assignee login (self: identity.name, else the current-user
# login), the id from `pipeline-vcs.sh user-id`: a commit-msg hook in
# <git-dir>/talos-hooks, core.hooksPath for this process tree only (through
# GIT_CONFIG_COUNT), runs the repository's own hook of that name and then adds
# the trailer; every other hook of the repository is forwarded unchanged. Unset
# changes nothing; a value not shaped `Name <email>`, or an assignee id that
# cannot be read, says so in one stderr line and leaves that part out.
_COMMIT_HOOK_SH='#!/bin/sh
# Made by pipeline-agent.sh for vcs.commit_author: runs the repository hook of
# this name, then (commit-msg) adds the Co-authored-by trailer in ./trailer.
d=$(dirname "$0"); n=$(basename "$0"); o=$(cat "$d/orig" 2>/dev/null)
if [ -n "$o" ] && [ "$o" != "$d" ] && [ -f "$o/$n" ] && [ -x "$o/$n" ]; then
  "$o/$n" "$@" || exit $?
fi
if [ "$n" = commit-msg ] && [ -s "$d/trailer" ]; then
  git interpret-trailers --in-place --if-exists addIfDifferent --trailer "$(cat "$d/trailer")" "$1" || exit 1
fi
exit 0
'
_commit_identity() {
  local _ci _nm _em _who _id _gd _hd _orig _h _n
  local _re='^([^<>]*[^<>[:space:]])[[:space:]]*<([^<>[:space:]]+@[^<>[:space:]]+)>$'
  _ci="$(_talos_trim "$(cfg vcs.commit_author)")"
  [ -n "$_ci" ] || return 0
  if [[ ! "$_ci" =~ $_re ]]; then
    echo "pipeline-agent: [warn] vcs.commit_author is not 'Name <email>': commits keep the git author" >&2
    return 0
  fi
  _nm="${BASH_REMATCH[1]}" _em="${BASH_REMATCH[2]}"
  GIT_AUTHOR_NAME="$_nm" GIT_AUTHOR_EMAIL="$_em" GIT_COMMITTER_NAME="$_nm" GIT_COMMITTER_EMAIL="$_em"
  export GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL
  _gd="$(git rev-parse --absolute-git-dir 2>/dev/null)" || return 0
  _who="$(_talos_trim "$(cfg issues.assignee)")"
  case "$(printf '%s' "$_who" | tr '[:upper:]' '[:lower:]')" in
    '' | none) return 0 ;;
    self)
      _who="$(_talos_trim "$(cfg identity.name)")"
      [ -n "$_who" ] || _who="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" current-user 2>/dev/null | head -n 1)" ;;
  esac
  _id="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" user-id "$_who" 2>/dev/null)" || _id=""
  case "$_id" in '' | *[!0-9]*)
    echo "pipeline-agent: [warn] vcs.commit_author: no GitHub id for the assignee: no Co-authored-by trailer" >&2
    return 0 ;;
  esac
  # The repository's own hooks dir, read without an inherited GIT_CONFIG_COUNT
  # (a nested stage's would name talos-hooks itself).
  # Only one absolute, existing directory is used; any other answer leaves the
  # hooks alone (no core.hooksPath, no trailer) and keeps the author.
  _orig="$(env -u GIT_CONFIG_COUNT git rev-parse --path-format=absolute --git-path hooks 2>/dev/null)" || _orig=""
  case "$_orig" in /*) ;; *) _orig="" ;; esac
  case "$_orig" in *$'\n'*) _orig="" ;; esac
  if [ -z "$_orig" ] || [ ! -d "$_orig" ]; then
    echo "pipeline-agent: [warn] vcs.commit_author: no single repository hooks directory: hooks left alone, no Co-authored-by trailer" >&2
    return 0
  fi
  _hd="$_gd/talos-hooks"
  rm -rf "${_hd:?}" && mkdir -p "$_hd" || return 0
  printf 'Co-authored-by: %s <%s+%s@users.noreply.github.com>\n' "$_who" "$_id" "$_who" > "$_hd/trailer"
  printf '%s\n' "$_orig" > "$_hd/orig"
  printf '%s' "$_COMMIT_HOOK_SH" > "$_hd/commit-msg" && chmod +x "$_hd/commit-msg" || return 0
  for _h in "$_orig"/*; do
    case "${_h##*/}" in *.* | commit-msg) continue ;; esac
    [ -f "$_h" ] && [ -x "$_h" ] && cp -p "$_hd/commit-msg" "$_hd/${_h##*/}"
  done
  _n="${GIT_CONFIG_COUNT:-0}"
  case "$_n" in '' | *[!0-9]*) _n=0 ;; esac
  export "GIT_CONFIG_KEY_$_n=core.hooksPath" "GIT_CONFIG_VALUE_$_n=$_hd"
  GIT_CONFIG_COUNT=$((_n + 1)); export GIT_CONFIG_COUNT
}
[ -n "$_PROBE$_PARALLEL" ] || _commit_identity
# TALOS_MODEL (#539): the attempt's model, for a runner_cmd to hand to its CLI.
# _export_model sets it for the attempt about to run and unsets it when empty (or
# when the text holds a control character), so one attempt's model never reaches
# the next. Stage runs only: the --resolve verbs above exit before this point.
_export_model() {
  case "$1" in
    "" | *[[:cntrl:]]*) unset TALOS_MODEL ;;
    *) TALOS_MODEL="$1"; export TALOS_MODEL ;;
  esac
}
# _stage_model (#1161): the stage's own role model; a re-stamp dispatch takes the
# restamp_model chain (role, global) first, as pipeline-hooks.sh does.
_stage_model() {
  local _m=""
  if [ "$_STAGE_SHAPE" = restamp ]; then
    _m="$(cfg "agents.roles.$ROLE.restamp_model")"
    [ -n "$_m" ] || _m="$(cfg agents.restamp_model)"
  fi
  [ -n "$_m" ] || _m="$(_resolve_model "$ROLE")"
  printf '%s' "$_m"
}
_PRIMARY_MODEL="$(_stage_model)"
_export_model "$_PRIMARY_MODEL"

# _parallel_refusal: why this TALOS_PARALLEL_CHILD cannot run, or nothing. Settings
# the restricted child would have to ignore are refused, never silently dropped.
_parallel_refusal() {
  local _ref _args _credits _ctx='^[a-f0-9]{40}:spec-[a-f0-9]{16}:[a-f0-9]{64}:[a-f0-9]{64}$'
  _ref="$(cfg "agents.roles.$ROLE.profile")"
  if [ -n "$_ref" ]; then
    _args="$(cfg_prof "$_ref" runner_args)" _credits="$(cfg_prof "$_ref" claude_api_credits)"
  else
    _args="$(cfg agents.runner_args)" _credits="$(cfg agents.claude_api_credits)"
  fi
  if [ "$_PARALLEL" != 1 ]; then echo flag
  elif [ "$ROLE" != reviewer ] && [ "$ROLE" != security ] && [ "$ROLE" != adversarial ]; then echo role
  elif [ "${TALOS_RESULT_READONLY:-}" != 1 ]; then echo readonly
  elif [[ ! "${TALOS_RESULT_CONTEXT:-}" =~ $_ctx ]]; then echo result-context
  elif [ -z "$_PROBE" ] && [ -z "${TALOS_ROLE_PROFILE:-}" ]; then echo role-profile
  elif [ -n "$_ref" ] && [ "$(cfg_prof "$_ref" usable)" = no ]; then echo connection
  elif [ "$(_resolve_runner "$ROLE")" != claude ] || ! command -v claude >/dev/null 2>&1; then echo runner
  elif [ -n "$_args" ]; then echo runner-args
  elif [ -n "${CLAUDE_CODE_USE_BEDROCK:-}${CLAUDE_CODE_USE_VERTEX:-}${CLAUDE_CODE_USE_FOUNDRY:-}${ANTHROPIC_API_KEY:-}${ANTHROPIC_AUTH_TOKEN:-}" ] || _claude_gateway; then echo gateway
  elif [ -n "$(_fallback_chain "$ROLE" claude 2>/dev/null)" ]; then echo fallback
  elif [ "$_credits" = true ]; then echo api-credits
  elif [ "$(cfg agents.capture_usage)" = false ]; then echo accounting
  elif [ -n "$(cfg "agents.roles.$ROLE.claude_permission_mode")$(cfg agents.claude_permission_mode)" ]; then echo permission-mode
  elif [ -n "$(cfg "agents.roles.$ROLE.claude_allowed_tools")$(cfg agents.claude_allowed_tools)" ]; then echo allowed-tools
  elif [ -n "$(cfg hooks.pre_dispatch)$(cfg hooks.post_stage)" ]; then echo hooks
  else
    case "$(cfg observers)" in "" | "[]") ;; *) echo observers; return ;; esac
    # Unset, `auto` or a value the claude dispatch would not pass as --model.
    case "$_PRIMARY_MODEL" in "" | auto | *[[:cntrl:][:space:]]*) echo model ;; esac
  fi
}
if [ -n "$_PARALLEL" ]; then
  _refusal="$(_parallel_refusal)" || _refusal="${_refusal:-check-failed}"
  if [ -n "$_refusal" ]; then
    echo "pipeline-agent: reason=parallel-ineligible detail=$_refusal" >&2
    exit 4
  fi
fi

if [ -n "$_PROBE" ]; then
  RUNNER="$(_resolve_runner "$ROLE")"
  _ROLE_REF="$(cfg "agents.roles.$ROLE.profile")"
else

if [ -z "$ROLE" ] || [ -z "$TASK" ]; then
  echo "Usage: pipeline-agent.sh <role> <task-prompt|->" >&2
  exit 2
fi

# ── Locate the role definition ────────────────────────────────────────────────
# _resolve_role_profile (above) holds the order, shared with --resolve-profile:
# $PWD/.claude/agents, $PWD/.agents/talos/agents, the install's agents/, then
# the self-relative fallbacks (see the header). The repo overrides are $PWD
# relative, $PWD being the worktree root at invocation time; .claude/agents
# also covers vendored-install back-compat (install.sh has always written
# agents there).
# TALOS_ROLE_PROFILE (#1169, see the header) is a profile pinned by the caller.
if [ -n "${TALOS_ROLE_PROFILE:-}" ]; then
  if [ -L "$TALOS_ROLE_PROFILE" ] || [ ! -f "$TALOS_ROLE_PROFILE" ]; then
    echo "pipeline-agent: the pinned role profile is not a regular file: $TALOS_ROLE_PROFILE" >&2
    exit 1
  fi
  ROLE_FILE="$TALOS_ROLE_PROFILE"
else
  ROLE_FILE="$(_resolve_role_profile "$ROLE")" || exit $?
fi
unset TALOS_ROLE_PROFILE

# Strip YAML frontmatter (--- ... --- at the top) — Claude Code metadata only.
ROLE_BODY="$(awk 'NR==1 && /^---$/ {fm=1; next} fm && /^---$/ {fm=0; next} !fm' "$ROLE_FILE")" || exit 1

# #1687: outside `talos.sh run`, which restores by itself, what a killed agent's
# save took out of the checkout comes back here, and the prompt says so. Before
# the observers start, which a refusal here would leave open.
_SAVED_NOTE=""
if [ -z "${TALOS_RUN_SAVES:-}" ] && [ -n "$TALOS_ISSUE_NUMBER" ]; then
  case "$ROLE" in
    developer | docs)
      if [ -n "$(git for-each-ref --count=1 "refs/talos/wip/$TALOS_ISSUE_NUMBER/$ROLE" "refs/talos/wip/$TALOS_ISSUE_NUMBER/$ROLE-*" 2>/dev/null)" ]; then
        _o="$(bash "$SCRIPT_DIR/pipeline-worktree.sh" restore "$TALOS_ISSUE_NUMBER" "$ROLE" </dev/null)" || {
          echo "pipeline-agent: reason=work-unsaved role=$ROLE issue=$TALOS_ISSUE_NUMBER -- saved work could not be put back" >&2
          exit 1
        }
        _SAVED_NOTE="$(_talos_saved_work_note "$ROLE" <<<"$_o")"
      fi ;;
  esac
fi

# observers (#1341): Talos, never the agent, runs the stage's observers. start
# goes before the prompt is built (a start failure under on_error=fail stops the
# stage here), context adds the previous finished stage's findings to it.
if [ -f "$SCRIPT_DIR/pipeline-observers.sh" ] && [ -n "$TALOS_ISSUE_NUMBER" ]; then
  if ! bash "$SCRIPT_DIR/pipeline-observers.sh" start "$ROLE" "$TALOS_ISSUE_NUMBER" \
       ${_stage_pr:+--pr "$_stage_pr"} --worktree "$TALOS_WORKTREE_PATH" --base "$(cfg base_branch)" </dev/null; then
    echo "pipeline-agent: reason=observer-error role=$ROLE" >&2
    exit 10
  fi
  _OBS_CONTEXT="$(bash "$SCRIPT_DIR/pipeline-observers.sh" context "$ROLE" "$TALOS_ISSUE_NUMBER" </dev/null)"
fi

# hooks.pre_dispatch (#181): run the configured command (if any) and prepend
# its output to the prompt under a "## Context" heading. Delegated to
# pipeline-hooks.sh, which owns the disabled/failure/timeout/empty-output
# no-op contract -- this call site only prepends non-empty output, never
# branches on failure. Guarded the same way pipeline-cfg-cache.sh is above:
# a partial install/sync may not yet ship pipeline-hooks.sh.
if [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ]; then
  # files_hint (#181 review): populated only when the caller provides it --
  # today that means TALOS_FILES_HINT, newline-separated paths, if set.
  _HOOK_FILES_HINT=()
  if [ -n "${TALOS_FILES_HINT:-}" ]; then
    while IFS= read -r _hook_file; do
      [ -n "$_hook_file" ] && _HOOK_FILES_HINT+=("$_hook_file")
    done <<<"$TALOS_FILES_HINT"
  fi
  _HOOK_CONTEXT="$(bash "$SCRIPT_DIR/pipeline-hooks.sh" pre_dispatch \
    "$ROLE" "$TALOS_ISSUE_NUMBER" "" "$TALOS_WORKTREE_PATH" \
    ${_HOOK_FILES_HINT[@]+"${_HOOK_FILES_HINT[@]}"} </dev/null)"
fi

# ── Runner selection (role-first; #167) ───────────────────────────────────────
# agents.roles.<role>.runner wins over agents.runner (default claude) — see
# _resolve_runner above. Validated against the supported set up front so an
# invalid value fails clearly before any prompt-building work happens, and
# the resolution is announced once on stderr (talos:runner marker) so a run
# mixing per-role runners is legible in logs without re-deriving precedence.
RUNNER="$(_resolve_runner "$ROLE")"
case "$RUNNER" in
  claude | pi | codex | gemini | antigravity | custom) : ;;
  *)
    echo "pipeline-agent: unknown agents.runner '$RUNNER' (role=$ROLE). Valid: claude | pi | codex | gemini | antigravity | custom" >&2
    exit 1
    ;;
esac
# ── Borrowed connection (#1214) ──────────────────────────────────────────────
# agents.roles.<role>.profile makes this role use another profile's connection:
# the four connection keys resolve through _rp_val above, and the two keys with
# no per-role entry (runner_args, claude_api_credits) are read from the named
# profile's resolved view here. Config load already rejected an unknown name and
# a cycle; whether the profile it names can actually run is a runtime question,
# so it is asked HERE, before any runner starts. A role that cannot borrow the
# connection it was told to borrow fails with exit 4 instead of silently running
# on the active profile's endpoint — the silent fallback is the failure this key
# exists to prevent. _ROLE_REF stays set for the rest of the dispatch.
_ROLE_REF="$(cfg "agents.roles.$ROLE.profile")"
if [ -n "$_ROLE_REF" ] && [ "$(cfg_prof "$_ROLE_REF" usable)" = "no" ]; then
  echo "pipeline-agent: reason=role-profile-unusable role=$ROLE profile=$_ROLE_REF detail=$(cfg_prof "$_ROLE_REF" reason)" >&2
  exit 4
fi
if [ "${TALOS_RUN_SAVES:-}" != 1 ] && ! command -v perl >/dev/null 2>&1; then
  echo "pipeline-agent: [warn] perl is not installed -- no timeout applied (role=$ROLE)" >&2
fi
_STAGE_TMO="$(_resolve_stage_timeout "$ROLE")"
echo "talos:runner role=$ROLE runner=$RUNNER timeout_s=${_STAGE_TMO:-0}" >&2

# Write once, reopen on every attempt. Streaming the task directly preserves
# trailing newlines and avoids both exec's argv limit and a pipe writer getting
# EPIPE when the child exits early (#208). A failed write must not run a prefix.
_PROMPT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/talos-prompt.XXXXXX")" && [ -n "$_PROMPT_DIR" ] || {
  echo "pipeline-agent: $RUNNER runner: failed to create a temp directory for the prompt (mktemp -d)" >&2
  exit 1
}
_talos_on_exit 'rm -rf "$_PROMPT_DIR"'
_PROMPT_FILE="$_PROMPT_DIR/prompt"
_write_prompt() {
  if [ -n "${_HOOK_CONTEXT:-}" ]; then printf '%s\n' "$_HOOK_CONTEXT" || return 1; fi
  if [ -n "${_OBS_CONTEXT:-}" ]; then printf '%s\n' "$_OBS_CONTEXT" || return 1; fi
  printf '%s\n\n---\n\n' "$ROLE_BODY" || return 1
  if [ -n "$_SAVED_NOTE" ]; then printf '%s\n\n' "$_SAVED_NOTE" || return 1; fi
  if [ "$TASK" = - ]; then cat; else printf '%s' "$TASK"; fi
}
(umask 077 && _write_prompt >"$_PROMPT_FILE") || {
  echo "pipeline-agent: failed to write the stage prompt" >&2
  exit 1
}
unset TASK ROLE_BODY _HOOK_CONTEXT _OBS_CONTEXT

# agents.runner_args comes back newline-separated (list) — build an array. A
# redirected role takes the referenced profile's list whole (#1214): there is no
# per-role runner_args key to merge, and the gateway settings belong to whoever
# owns the connection.
if [ -n "$_ROLE_REF" ]; then
  _RUNNER_ARGS_SRC="$(cfg_prof "$_ROLE_REF" runner_args)"
else
  _RUNNER_ARGS_SRC="$(cfg agents.runner_args)"
fi
RUNNER_ARGS=()
while IFS= read -r line; do
  [ -n "$line" ] && RUNNER_ARGS+=("$line")
done <<EOF
$_RUNNER_ARGS_SRC
EOF

# Resolve only the selected connection, after switching arguments and before
# either Claude pool. A cached-down primary must not contact its gateway.
_WINDOW_NOTICE=""
_attempt_settings() {
  # #1713: only a driver's published lane, and only the selected connection
  # name. Never forward gateway URLs, arguments or credentials to the board.
  if [ -n "${TALOS_FLEET_DIR:-}" ] && [ -n "$_RUN_SAVES" ] && [ -n "${TALOS_RUN_PID:-}" ]; then
    python3 -I "$SCRIPT_DIR/talos_fleet.py" "$ROLE" "$TALOS_ISSUE_NUMBER" "$_FO_HEALTH" </dev/null 2>/dev/null || :
  fi
  _MF_ID=""
  if { [ -n "$_E_PROFILE" ] || [ "$1" = "$_FO_PRIMARY" ]; } && _mf_wanted "$ROLE" "$1" "$_FO_MODEL_NOW"; then
    if ! _mf_resolve "$ROLE"; then
      echo "pipeline-agent: reason=model-resolve-failed role=$ROLE why=$_MF_WHY" >&2
      exit 4
    fi
    _FO_MODEL_NOW="$_MF_ID"
  fi
  _export_model "$_FO_MODEL_NOW"
  if [ "$1" = claude ] && [ -z "$_WINDOW_NOTICE$_CTX_WINDOW" ] \
      && [ -z "${CLAUDE_CODE_AUTO_COMPACT_WINDOW+x}" ] && _claude_gateway; then
    _WINDOW_NOTICE=1
    printf 'talos: notice: claude stage routes to a non-Anthropic endpoint with no agents.context_window set -- long stages will not auto-compact; set agents.context_window (tokens) to cap the window\n' >&2
  fi
}

# ── Usage capture (#420) ──────────────────────────────────────────────────────
# One attempt = one _run_runner call. Its usage lands in _AT_TOKENS / _AT_TOOLS /
# _AT_MODEL (empty = unknown: the event then carries null, never 0, and no
# --tokens flag is passed) and, for claude, in the #604 split _AT_IN / _AT_OUT /
# _AT_CW / _AT_CR (empty = that event key is left out). Sources, per runner:
#   claude   `--output-format json` (agents.capture_usage): one result object; the
#            message text is its `result`, printed as text mode would print it.
#            tokens = input + output + cache-creation, EXCLUDING cache reads (D1),
#            summed over modelUsage (subagents included); a run with no
#            modelUsage falls back to the top-level usage object. Output that is
#            not a result object (or has no `result` string) is printed raw and
#            records nothing.
#            The split (#604): fresh input, output, cache write and cache read,
#            each summed over the same models (or read from the top-level usage)
#            on its own, so a figure that is missing or not a count in any model
#            leaves out that one field and nothing else. tokens never includes
#            the cache reads; they are only ever their own number.
#   custom   the TALOS_USAGE_FILE sidecar (see the header): tokens, no split.
#   other    nothing: no flag is added and tokens stay null (codex, gemini,
#            antigravity and pi have no committed, verified capture).
# Each attempt gets a fresh mktemp -d (_UDIR), removed when the attempt ends and
# again on exit, so one attempt's sidecar is never read as the next one's.
# Count runner calls, not chain entries: skipped runners do not consume a
# slot, and switching Claude pools starts a new attempt on the same runner.
_AT_INDEX=0
_AT_TOKENS="" _AT_TOOLS="" _AT_MODEL="" _AT_EFFORT="" _AT_CFG_MODEL="" _AT_RUNNER="" _UDIR="" _UDIR_TRAP=""
_AT_IN="" _AT_OUT="" _AT_CW="" _AT_CR=""
_usage_end() {
  [ -z "$_UDIR" ] || rm -rf "${_UDIR:?}"
  _UDIR=""
}
_usage_begin() {
  _usage_end
  _UDIR="$(mktemp -d "${TMPDIR:-/tmp}/talos-usage.XXXXXX" 2>/dev/null)" || _UDIR=""
  if [ -z "$_UDIR" ] || [ ! -d "$_UDIR" ]; then
    _UDIR=""
    return 0
  fi
  if [ -z "$_UDIR_TRAP" ]; then
    _UDIR_TRAP=1
    if command -v _talos_on_exit >/dev/null 2>&1; then
      _talos_on_exit '[ -z "${_UDIR:-}" ] || rm -rf "${_UDIR:?}"'
    else
      trap '[ -z "${_UDIR:-}" ] || rm -rf "${_UDIR:?}"' EXIT
    fi
  fi
}
# _usage_capture_wanted: 0 when claude should be asked for JSON output.
_usage_capture_wanted() {
  local _a
  [ "$(cfg agents.capture_usage)" != "false" ] || return 1
  for _a in ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"}; do
    case "$_a" in --output-format | --output-format=*) return 1 ;; esac
  done
  return 0
}
# _usage_py <claude|sidecar> <input-file> <kv-out-file>: the one parser. Writes
# `tokens=` / `tool_uses=` / `model=` lines (and, for `claude`, the #604 split:
# `input_tokens=` / `output_tokens=` / `cache_write_tokens=` /
# `cache_read_tokens=`) for the fields that validate to
# <kv-out-file>; for `claude` it also prints the message text on stdout. Exit 1
# (nothing printed) when the input is not usable as that source.
_usage_py() {
  python3 -I - "$1" "$2" "$3" <<'TALOS_USAGE_PY'
import json
import re
import sys

mode, src, out = sys.argv[1:4]
CAP = 10 ** 15
MODEL_RE = re.compile(r"[A-Za-z0-9._:-]{1,100}\Z")


def count(v):
    """A real integer in 0..CAP-1; never a bool, float, string or negative."""
    return v if type(v) is int and 0 <= v < CAP else None


def write_kv(tokens, tool_uses, model, split=()):
    lines = []
    if tokens is not None and tokens < CAP:
        lines.append("tokens=%d" % tokens)
    if tool_uses is not None:
        lines.append("tool_uses=%d" % tool_uses)
    if isinstance(model, str) and MODEL_RE.match(model):
        lines.append("model=" + model)
    for key, n in split:
        if n is not None and n < CAP:
            lines.append("%s=%d" % (key, n))
    with open(out, "w") as f:
        f.write("".join(l + "\n" for l in lines))


def claude_tokens(obj):
    """(tokens, model): D1 = input + output + cache creation, no cache reads."""
    mu = obj.get("modelUsage")
    if isinstance(mu, dict) and mu:
        total, best, model = 0, -1, None
        for name, u in mu.items():
            if not isinstance(u, dict):
                return None, None
            i, o = count(u.get("inputTokens")), count(u.get("outputTokens"))
            c = count(u.get("cacheCreationInputTokens", 0))
            if i is None or o is None or c is None:
                return None, None
            n = i + o + c
            total += n
            if n > best:
                best, model = n, name
        return total, model
    u = obj.get("usage")
    if isinstance(u, dict):
        i, o = count(u.get("input_tokens")), count(u.get("output_tokens"))
        c = count(u.get("cache_creation_input_tokens", 0))
        if i is not None and o is not None and c is not None:
            return i + o + c, None
    return None, None


# #604: event key, its modelUsage key, its top-level usage key.
SPLIT = (
    ("input_tokens", "inputTokens", "input_tokens"),
    ("output_tokens", "outputTokens", "output_tokens"),
    ("cache_write_tokens", "cacheCreationInputTokens", "cache_creation_input_tokens"),
    ("cache_read_tokens", "cacheReadInputTokens", "cache_read_input_tokens"),
)


def claude_split(obj):
    """[(event key, n or None)]: each figure on its own, from the source
    claude_tokens reads. None when it is missing or not a count in any model."""
    mu = obj.get("modelUsage")
    if isinstance(mu, dict) and mu:
        entries, col = list(mu.values()), 1
    else:
        entries, col = [obj.get("usage")], 2
    out = []
    for names in SPLIT:
        vals = [count(u.get(names[col])) if isinstance(u, dict) else None for u in entries]
        out.append((names[0], None if None in vals else sum(vals)))
    return out


def sidecar_object(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError("ambiguous sidecar")
    return obj


try:
    # A valid JSON prefix is not a report. Never charge a partial file (or
    # replace Claude's raw output with text extracted from only the prefix).
    limit = 64 * 1024 * 1024 if mode == "claude" else 65536
    with open(src, "rb") as f:
        raw = f.read(limit + 1)
    if len(raw) > limit:
        sys.exit(1)
    obj = json.loads(raw.decode("utf-8"), object_pairs_hook=sidecar_object if mode == "sidecar" else None)
except Exception:
    sys.exit(1)

if mode == "sidecar":
    if not isinstance(obj, dict):
        sys.exit(1)
    write_kv(count(obj.get("tokens")), count(obj.get("tool_uses")), obj.get("model"))
    sys.exit(0)

if isinstance(obj, list):
    results = [o for o in obj if isinstance(o, dict) and o.get("type") == "result"]
    obj = results[-1] if results else None
if not isinstance(obj, dict) or not isinstance(obj.get("result"), str):
    sys.exit(1)
tokens, model = claude_tokens(obj)
write_kv(tokens, None, model, claude_split(obj))
sys.stdout.buffer.write((obj["result"] + "\n").encode("utf-8", "replace"))
TALOS_USAGE_PY
}
# _usage_load <kv-file>: read the validated fields into _AT_*; every value is
# re-checked here (digits only, at most 15) so a bad line is simply ignored.
_usage_load() {
  local _k _v
  while IFS='=' read -r _k _v; do
    case "$_k" in
      tokens)
        case "$_v" in "" | *[!0-9]*) : ;; *) [ "${#_v}" -le 15 ] && _AT_TOKENS="$_v" ;; esac ;;
      tool_uses)
        case "$_v" in "" | *[!0-9]*) : ;; *) [ "${#_v}" -le 15 ] && _AT_TOOLS="$_v" ;; esac ;;
      model)
        case "$_v" in "" | *[!A-Za-z0-9._:-]*) : ;; *) _AT_MODEL="$_v" ;; esac ;;
      input_tokens | output_tokens | cache_write_tokens | cache_read_tokens)
        case "$_v" in "" | *[!0-9]*) continue ;; esac
        [ "${#_v}" -le 15 ] || continue
        case "$_k" in
          input_tokens) _AT_IN="$_v" ;;
          output_tokens) _AT_OUT="$_v" ;;
          cache_write_tokens) _AT_CW="$_v" ;;
          cache_read_tokens) _AT_CR="$_v" ;;
        esac ;;
    esac
  done <"$1"
}
# _usage_finish_claude <raw-stdout-file>: print the message text (or, when the
# output is not a usable result object, the raw stdout) and load the usage.
_FAIL_RAW=""
_usage_finish_claude() {
  # #1677: a failed attempt's raw object is kept for _keep_failed (last 64 KB).
  _FAIL_RAW=""
  [ "${RC:-0}" -eq 0 ] || _FAIL_RAW="$(python3 -I "$SCRIPT_DIR/pipeline-window.py" tail "$1" 2>/dev/null)"
  if _usage_py claude "$1" "$_UDIR/usage.kv" >"$_UDIR/text"; then
    cat "$_UDIR/text"
    _usage_load "$_UDIR/usage.kv"
  else
    cat "$1"
  fi
  _usage_end
}
# _usage_finish_sidecar <file>: load the custom runner's sidecar, if usable.
_usage_finish_sidecar() {
  if [ -f "$1" ] && [ ! -L "$1" ] && _usage_py sidecar "$1" "$_UDIR/usage.kv"; then
    _usage_load "$_UDIR/usage.kv"
  fi
  _usage_end
}
# _ra_effort: the same for `--effort <x>` / `--effort=<x>` (#1132).
_ra_effort() {
  local _a _prev="" _e=""
  for _a in ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"}; do
    case "$_a" in
      --effort=*) _e="${_a#--effort=}" ;;
      *) [ "$_prev" != "--effort" ] || _e="$_a" ;;
    esac
    _prev="$_a"
  done
  printf '%s' "$_e"
}
# _claude_effort (#1132): the effort the config gives this claude attempt. A
# failover profile entry brings its own (TALOS_EFFORT, set by _fo_apply_entry);
# any other attempt of a re-stamp dispatch takes the restamp_effort chain (role,
# global, agents.effort), else the role's normal effort. Empty = pass nothing.
_claude_effort() {
  local _e=""
  if [ -z "$_E_PROFILE" ] && [ "$_STAGE_SHAPE" = restamp ]; then
    _e="$(cfg "agents.roles.$ROLE.restamp_effort")"
    [ -n "$_e" ] || _e="$(cfg agents.restamp_effort)"
  fi
  printf '%s' "${_e:-$TALOS_EFFORT}"
}
# _config_model <runner>: the model the config gives an attempt on <runner>. An
# explicit --model in the claude runner's runner_args is what runs, so it wins.
_config_model() {
  local _m=""
  [ "$1" != claude ] || _m="$(_ra_model)"
  printf '%s' "${_m:-$_FO_MODEL_NOW}"
}
# _attempt_model <runner>: the model for this attempt's event: the config model
# the attempt recorded when it started (when it passes the event's charset; with
# no attempt, what the config gives <runner>), else what its own output
# reported. Empty = null.
_attempt_model() {
  local _m="$_AT_CFG_MODEL"
  [ -n "$_AT_RUNNER" ] || _m="$(_config_model "$1")"
  case "$_m" in "" | *[!A-Za-z0-9._:-]*) _m="" ;; esac
  [ "${#_m}" -le 100 ] || _m=""
  [ -n "$_m" ] || _m="$_AT_MODEL"
  printf '%s' "$_m"
}
# _usage_args <runner>: the --tokens/--tool-uses/--model/--effort flags for this
# attempt and the #604 split flags, one per line (empty when nothing is known), appended
# to an event's argv. With API credits on (#616), --pool names what paid for it.
_usage_args() {
  local _m
  [ -z "$_AT_RUNNER" ] || printf '%s\n%s\n' --attempt-index "$_AT_INDEX"
  [ -z "$_CR_POOL" ] || printf '%s\n%s\n' --pool "$_CR_POOL"
  [ -z "$_AT_TOKENS" ] || printf '%s\n%s\n' --tokens "$_AT_TOKENS"
  [ -z "$_AT_TOOLS" ] || printf '%s\n%s\n' --tool-uses "$_AT_TOOLS"
  [ -z "$_AT_IN" ] || printf '%s\n%s\n' --input-tokens "$_AT_IN"
  [ -z "$_AT_OUT" ] || printf '%s\n%s\n' --output-tokens "$_AT_OUT"
  [ -z "$_AT_CW" ] || printf '%s\n%s\n' --cache-write-tokens "$_AT_CW"
  [ -z "$_AT_CR" ] || printf '%s\n%s\n' --cache-read-tokens "$_AT_CR"
  _m="$(_attempt_model "$1")"
  [ -z "$_m" ] || printf '%s\n%s\n' --model "$_m"
  # #1132 (and #1161 for the model above): recorded by the attempt itself, since a
  # failover has already applied the next entry's values when a failed attempt is
  # flushed.
  [ -z "$_AT_EFFORT" ] || printf '%s\n%s\n' --effort "$_AT_EFFORT"
}
# A standalone stage (no `talos.sh run`, no dispatch ID of the caller's) that names
# its issue gets a run and dispatch ID of its own at its first runner launch, so its
# start, retries and end join in the events log. The IDs are never exported to the
# runner and never written to an approval receipt: they identify, they authorize
# nothing. A caller that names no issue stays unattributed; nothing is guessed.
unset _SA_RUN _SA_DISPATCH
_SA_RUN="" _SA_DISPATCH=""
# _stage_hook <pipeline-hooks.sh args...>: the hook under this stage's identity.
_stage_hook() {
  if [ -n "$_SA_DISPATCH" ]; then
    PIPELINE_RUN_ID="$_SA_RUN" TALOS_DISPATCH_ID="$_SA_DISPATCH" TALOS_DISPATCH_SHA="" \
      bash "$SCRIPT_DIR/pipeline-hooks.sh" "$@"
  else
    bash "$SCRIPT_DIR/pipeline-hooks.sh" "$@"
  fi
}
# _launch_begin: called right before a runner is executed, after every check that
# can still refuse it. Writes the stage_start once; a retry keeps the identity.
_launch_begin() {
  local _id
  [ -z "$_SA_DISPATCH$_RUN_SAVES${TALOS_DISPATCH_ID:-}" ] || return 0
  [[ "$TALOS_ISSUE_NUMBER" =~ ^[1-9][0-9]*$ && "$_stage_pr" =~ ^([1-9][0-9]*)?$ ]] || return 0
  # The roles the event readers can join (talos_outcomes.py VERDICTS).
  case "$ROLE" in
    validator | planner | pm | designer | threat | developer | qa | reviewer | security | adversarial | docs) ;;
    *) return 0 ;;
  esac
  [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ] || return 0
  _id="$(date +%s)-$$-$RANDOM-$RANDOM"
  [[ "$_id" =~ ^[0-9]+(-[0-9]+){3}$ ]] || return 0
  _SA_RUN="standalone-$_id" _SA_DISPATCH="$_id"
  _stage_hook stage_start "$ROLE" "$TALOS_ISSUE_NUMBER" ${_stage_pr:+--pr "$_stage_pr"} --no-title \
    </dev/null >/dev/null 2>&1 || :
}
# Record a failed attempt when another is about to start. Identified dispatches
# (a driver's or a standalone one) and strict budgets need explicit gaps, so one
# with no usage is recorded too. The final attempt is stage_complete.
_attempt_flush() {
  local _arg _args=()
  [ -n "$_AT_RUNNER" ] || return 0
  [ -n "$_AT_TOKENS$_SA_DISPATCH" ] || [ "${TALOS_BUDGET_STRICT:-}" = 1 ] \
    || { [ -n "${PIPELINE_RUN_ID:-}" ] && [ -n "${TALOS_DISPATCH_ID:-}" ]; } || return 0
  [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ] || return 0
  while IFS= read -r _arg; do
    [ -z "$_arg" ] || _args+=("$_arg")
  done <<EOF
$(_usage_args "$_AT_RUNNER")
EOF
  _stage_hook post_stage stage_attempt "$ROLE" "$TALOS_ISSUE_NUMBER" \
    ${_stage_pr:+--pr "$_stage_pr"} --verdict FAIL --runner "$_AT_RUNNER" --effort "" ${_args[@]+"${_args[@]}"} || true
  _AT_RUNNER="" _AT_TOKENS="" _AT_TOOLS="" _AT_MODEL="" _AT_EFFORT="" _AT_IN="" _AT_OUT="" _AT_CW="" _AT_CR=""
}
# _attempt_interrupted (#2867): a signal (`run --stop --now` sends TERM to the whole
# process group) ends this script before stage_complete, and the exit hooks then
# remove what the launch left. Record the launch first: its identity and what was
# seen of it, never a verdict. It runs ahead of every cleanup hook. _AT_LIVE is
# set from a launch until this script reports the stage's end itself.
_AT_LIVE="" _AT_WRITES=""
_attempt_interrupted() {
  [ -n "$_AT_LIVE" ] && [ -n "$_AT_RUNNER" ] && [ -n "$TALOS_ISSUE_NUMBER" ] || return 0
  _AT_LIVE=""
  [ -n "$_SA_DISPATCH" ] || { [ -n "${PIPELINE_RUN_ID:-}" ] && [ -n "${TALOS_DISPATCH_ID:-}" ]; } || return 0
  [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ] || return 0
  local _qa=""
  [ "$ROLE" != qa ] || _qa="${TALOS_QA_RESULTS:-}"
  _stage_hook stage_interrupted "$ROLE" "$TALOS_ISSUE_NUMBER" ${_stage_pr:+--pr "$_stage_pr"} \
    --attempt-index "$_AT_INDEX" --runner "$_AT_RUNNER" --duration-s "$((SECONDS - _STAGE_T0))" \
    ${_AT_WRITES:+--writes "$_AT_WRITES"} ${_qa:+--qa-results "$_qa"} </dev/null >/dev/null 2>&1 || :
}
_TALOS_EXIT_HOOKS=(_attempt_interrupted ${_TALOS_EXIT_HOOKS[@]+"${_TALOS_EXIT_HOOKS[@]}"})
# _usage_marker <runner>: one stderr line per attempt, so a caller that writes
# its own event (talos run, #422) can see what was recorded. The four #604
# figures follow tokens=, each null when the attempt did not report it.
_usage_marker() {
  echo "talos:usage runner=$1 tokens=${_AT_TOKENS:-null} input=${_AT_IN:-null} output=${_AT_OUT:-null} cache_write=${_AT_CW:-null} cache_read=${_AT_CR:-null}" >&2
}

# ── Stage timeout (#540) ──────────────────────────────────────────────────────
# _tmo <cmd> [args...] runs one runner attempt. With the limit disabled, outside
# `talos.sh run`, it is just `"$@"` (no extra process, nothing changed). Else
# the command runs under a small perl supervisor, because macOS ships no
# timeout/gtimeout/setsid and bash 3.2's job control cannot reach into a
# function. The supervisor forks the command into its OWN process group
# (setpgrp), waits with an alarm, and on expiry sends TERM then (after at most
# 3 s, or as soon as the leader is gone) KILL to the whole group, so the runner's
# children die with it. It exits 124 after printing the one reason line that
# _classify_exit keys on. It is the foreground parent of the attempt, so it is
# reaped when the attempt ends: there is no watcher to leak. A TERM/INT/HUP sent
# to the supervisor takes the group down too. A command that exits on its own
# passes its exit status through (128+N for a signal), and its stdin is /dev/null
# only when it would otherwise be a terminal (a process group that is not the
# foreground one is stopped on a tty read). perl is on every macOS and Linux CI
# box; without it the key is ignored with one warning rather than failing the stage.
read -r -d '' _TMO_PL <<'PLEOF' || true
use strict; use warnings; use Fcntl; use POSIX ();
my ($secs, $role, @cmd) = @ARGV;
my ($status, $reaped, $fired, $sig) = (0, 0, 0, 0);
# #1692: this group outlives a KILL of the driver's, so before the command starts
# the checkout gets a record of it, <mark>.<pgid>.<time>.<agent pid>, holding birth().
# in_use() in pipeline-lanes.sh reads it; keep the two birth formats alike.
my $mark = delete $ENV{_STAGE_MARK};
$mark = '' unless defined $mark;
my ($parent, $start) = ($$, join('.', time, grep { defined } delete $ENV{_STAGE_OWNER}));
sub birth {   # of this process: never the same for a later one with its pid
  my ($stat, $boot) = map {
    my $line; if (open(my $fh, '<', $_)) { $line = <$fh>; } defined $line ? $line : '';
  } "/proc/$$/stat", '/proc/sys/kernel/random/boot_id';
  my ($tick) = $stat =~ /^.*\)(?: \S+){19} (\d+)/;
  my ($id) = $boot =~ /^([0-9a-f-]{36})$/;
  return "$id/$tick" if $id && $tick;
  local @ENV{qw(LC_ALL TZ)} = qw(C UTC0);
  return join '_', split ' ', (`ps -p $$ -o lstart=` || '');
}
sub record_group {
  my ($file, $birth) = (join('.', $mark, $$, $start), birth());
  # Exclusive: nothing already at that name, a link or a FIFO, is opened.
  sysopen(my $fh, $file, O_WRONLY | O_CREAT | O_EXCL) or return 0;
  my $wrote = print {$fh} "$birth\n";
  # A supervisor gone by now may have been replaced before the record was there.
  return 1 if close($fh) && $wrote && getppid() == $parent;
  unlink $file;
  return 0;
}
# Waits recorded so far belong to earlier attempts: counted before the fork, so a
# command that records its own first is still credited.
my $credited = slot_waited();
my $pid = fork();
if (!defined $pid) { print STDERR "pipeline-agent: stage timeout: fork failed: $!\n"; exit 1; }
if (!$pid) {
  setpgrp(0, 0);
  open(STDIN, '<', '/dev/null') if -t STDIN;
  if ($mark ne '' && !record_group()) {
    print STDERR "pipeline-agent: reason=stage-unrecorded role=$role\n";
    POSIX::_exit(1);
  }
  # The bare block keeps perl's "Statement unlikely to be reached" compile
  # warning off every bounded stage's stderr (#540).
  { exec { $cmd[0] } @cmd; }
  print STDERR "pipeline-agent: $cmd[0]: command not found\n";
  POSIX::_exit(127);
}
setpgrp($pid, $pid);
sub stop_group {
  if (!$reaped) {
    kill 'TERM', -$pid;
    for (1 .. 30) {
      if (waitpid($pid, POSIX::WNOHANG()) == $pid) { $status = $?; $reaped = 1; last; }
      select(undef, undef, undef, 0.1);
    }
  }
  kill 'KILL', -$pid;
}
# A wait for a verify slot is not the stage's work (#1737): when the alarm fires,
# the seconds pipeline-admission.py recorded since the last one are added. The
# records outlive a failover: those of an earlier attempt are counted as credited.
sub slot_waited {
  my ($dir, $sum) = ($ENV{TALOS_ADMISSION_WAIT_DIR}, 0);
  return 0 unless $dir && opendir(my $dh, $dir);
  for my $name (grep { !/^\./ } readdir $dh) {
    open(my $fh, '<', "$dir/$name") or next;
    my $line = <$fh>;
    $sum += $1 if defined $line && $line =~ /^(\d+) /;
  }
  return $sum;
}
$SIG{ALRM} = sub {
  return if $reaped;
  my $waited = slot_waited();
  if ($waited > $credited) { alarm($waited - $credited); $credited = $waited; return; }
  $fired = 1; stop_group();
};
for my $s (qw(TERM INT HUP)) {
  $SIG{$s} = sub { $sig = $_[0]; stop_group(); };
}
alarm $secs;
while (!$reaped) {
  my $r = waitpid($pid, 0);
  if ($r == $pid) { $status = $?; $reaped = 1; }
  elsif ($r < 0 && !$!{EINTR}) { last; }
}
alarm 0;
# The record goes with the last of the group; one still alive after 2 s keeps it.
for (1 .. ($mark eq '' ? 0 : 20)) {
  if (!kill(0, -$pid) && $!{ESRCH}) { unlink join('.', $mark, $pid, $start); last; }
  select(undef, undef, undef, 0.1);
}
if ($fired) {
  # A killed runner may have left a partial stderr line. Keep the timeout
  # marker anchored so a preceding provider error cannot trigger failover.
  print STDERR "\npipeline-agent: reason=stage-timeout role=$role after_s=$secs\n";
  exit 124;
}
my %sigrc = (TERM => 143, INT => 130, HUP => 129);
exit($sigrc{$sig}) if $sig;
exit(($status & 127) ? 128 + ($status & 127) : $status >> 8);
PLEOF
# _stage_mark: the path the records above start with, next to this checkout's run
# record (talos.sh _talos_run_pidfile). Nothing outside a checkout; 1 under a run.
_stage_mark() {
  local _top _runs _key
  _top="$(git rev-parse --show-toplevel 2>/dev/null)" || { [ -z "$_RUN_SAVES" ]; return; }
  _runs="$(_talos_state_dir)/runs" && mkdir -p "$_runs" 2>/dev/null || return 1
  _key="$(printf '%s' "$_top" | python3 -I -c 'import hashlib,sys; print(hashlib.sha1(sys.stdin.buffer.read()).hexdigest()[:12])')" || return 1
  printf '%s/%s.stage' "$_runs" "$_key"
}
_tmo() {
  local _mark
  if [ -n "$_PROVIDER_SLOTS" ] && [ -n "$_RUN_SAVES" ]; then
    set -- python3 -I "$SCRIPT_DIR/pipeline-admission.py" provider "$_PROVIDER_SLOTS" "$_FO_HEALTH" "$_PROVIDER_MODE" "$@"
  fi
  # Without perl, stay in the recorded driver group; never fork an untracked group.
  if [ -z "$_STAGE_TMO" ] && { [ -z "$_RUN_SAVES" ] || ! command -v perl >/dev/null 2>&1; }; then
    "$@"
  else
    _mark="$(_stage_mark)" \
      || { echo "pipeline-agent: reason=stage-unrecorded role=$ROLE" >&2; return 1; }
    _STAGE_MARK="$_mark" _STAGE_OWNER="$$" perl -e "$_TMO_PL" "${_STAGE_TMO:-0}" "$ROLE" "$@"
  fi
}

# ── Claude permissions (#580) ────────────────────────────────────────────────
# `claude -p` has no one to answer an approval prompt: in a repo without its own
# allowlist every Bash call a stage needs ("bash scripts/pipeline-vcs.sh ...",
# the verify command, even `git ls-files`) was refused and the stage could not do
# its job. _claude_perm_build fills _CP_ARGS with the flags that fix it, for the
# claude runner only:
#   --permission-mode <m>      only when agents.claude_permission_mode is set
#   --add-dir <scripts dir>    so the install is readable (skipped when the stage
#                              cwd is inside it: Talos developing itself)
#   --allowedTools <rules...>  the scoped default for the role + the config list
#   --disallowedTools <rules>  Edit/Write under the install dir, which is read-only
#                              to a stage whatever the role may edit elsewhere
# The default allowlist (rule grammar: https://code.claude.com/docs/en/permissions,
# `Bash(<prefix>:*)` = the prefix and anything after it; each shell subcommand of a
# compound command must match on its own):
#   every role  Read Glob Grep; but for the judges, the pipeline-*.sh and talos.sh
#               scripts that exist in this install, by name, as scripts/X,
#               ./scripts/X and <install>/X (a script the repo ships under another
#               name is not allowed); read-only git
#   developer   + Edit Write Bash(git:*) + the verify commands
#   validator, qa  + the verify commands (they reproduce and run the tests)
#   docs        + Edit Write. It commits through `pipeline-worktree.sh commit-docs`
#               (#607), a script already on the list: a `git add` / `git commit` /
#               `git push` rule would act on whatever branch is checked out, the
#               base branch included, and the verb checks the PR's head branch first
#   scorer, retro  Read Glob Grep only (#1580): no scripts, no git, no verify
#               commands. A judge gets its data in the prompt and its calling script
#               makes every write, so an injected line finds nothing to run
# A verify command becomes `Bash(<command>:*)` only when it is plain words (letters,
# digits and . / _ = : @ % + - and spaces): anything else cannot be said as a prefix
# rule without widening it, so it is skipped with a warning (that names its position,
# never its text, which may hold a secret).
# agents.claude_allowed_tools entries must look like Name or Name(args without
# parentheses), with no comma or control character, and never start with `-`: an
# entry can then neither end the rule list nor become a flag.
# An explicit --allowedTools / --dangerously-skip-permissions in agents.runner_args
# is the owner's own policy: nothing is added on top of it.
_CP_ARGS=()
_CP_MODES="acceptEdits auto bypassPermissions manual dontAsk plan"
_cp_warn() { echo "pipeline-agent: [warn] $* (role=$ROLE)" >&2; }
# _cp_safe_path <path>: letters, digits and . _ / + @ = : % - only (no space, wildcard,
# parenthesis or comma), so it can sit inside a rule.
_cp_safe_path() { case "$1" in "" | *[!A-Za-z0-9._/+@=:%-]*) return 1 ;; esac; return 0; }
_cp_user_rule_ok() {
  [[ "$1" != *[[:cntrl:]]* && "$1" != *,* && "${#1}" -le 500 ]] || return 1
  [[ "$1" =~ ^[A-Za-z_][A-Za-z0-9_]*(\([^\(\)]*\))?$ ]]
}
_cp_verify_rule_ok() {
  [[ "${#1}" -le 200 && "$1" =~ ^[A-Za-z0-9./_][A-Za-z0-9\ ./_=:@%+-]*$ ]]
}
# _cp_docs_paths_warn <mode> (#754): headless claude refuses every Edit/Write under
# .claude/ as a sensitive file unless the mode is auto or bypassPermissions, so a
# docs.paths entry there needs the docs role in one of them. Fixed words only.
_cp_docs_paths_warn() {
  local _g
  case "$1" in auto | bypassPermissions) return 0 ;; esac
  while IFS= read -r _g; do
    case "$_g" in
      .claude/* | ./.claude/*)
        _cp_warn "docs.paths names a path under .claude/, which headless claude refuses to edit unless the docs role runs with claude_permission_mode: auto (or bypassPermissions)"
        return 0 ;;
    esac
  done <<EOF
$(cfg docs.paths)
EOF
}

# ── Browser (#1095) ───────────────────────────────────────────────────────────
# `--setting-sources project` loads no user-level MCP server, so a stage has no
# browser of its own. With qa.browser: playwright the qa, developer and designer (#1659) stages get
# Talos's pinned config (templates/mcp/playwright.json) and the mcp__playwright
# rule. A repo whose .mcp.json defines `playwright` keeps its own server: the
# rule only, no second server.
_cp_browser_wanted() {
  case "$ROLE" in developer | qa | designer) ;; *) return 1 ;; esac
  [ "$(cfg qa.browser)" = playwright ]
}
# _cp_repo_playwright: the stage cwd's or the repo root's .mcp.json defines it.
_cp_repo_playwright() {
  local _d
  for _d in "$PWD" "$(git rev-parse --show-toplevel 2>/dev/null)"; do
    [ -n "$_d" ] && [ -f "$_d/.mcp.json" ] || continue
    if python3 -I -c 'import json, sys
sys.exit(0 if "playwright" in json.load(open(sys.argv[1]))["mcpServers"] else 1)' "$_d/.mcp.json" 2>/dev/null; then
      return 0
    fi
  done
  return 1
}
# --mcp-config takes several values: another flag, or the `--` before the prompt,
# always follows it in the dispatch.
_cp_browser_config() {
  local _f _n=playwright.json
  ! _cp_repo_playwright || return 0
  # The designer's screenshots go to .talos/design-shots, as QA's go to .talos/qa-shots (#1659).
  [ "$ROLE" != designer ] || _n=playwright-design.json
  if _f="$(cd "$SCRIPT_DIR/../templates/mcp" 2>/dev/null && pwd)/$_n" && [ -f "$_f" ]; then
    _CP_ARGS+=(--mcp-config "$_f")
  else
    _cp_warn "qa.browser is playwright but this install has no templates/mcp/$_n; reinstall Talos"
  fi
}

_claude_perm_build() {
  local _a _own_allow=0 _skip=0 _own_mode=0 _mode _f _n _d _i=0 _line _rules=() _dirs=() _deny=() _tools _in_cwd=0 _phys _home _g _browser=0
  _CP_ARGS=()
  if [ -n "$_PARALLEL" ]; then
    _CP_ARGS=(--restricted --safe-mode --disable-slash-commands --strict-mcp-config
              --no-session-persistence --tools Read,Grep,Glob --allowedTools Read Grep Glob)
    return 0
  fi
  # The server is configuration, not a permission: it is added even when
  # runner_args owns the permissions.
  if _cp_browser_wanted; then _browser=1; _cp_browser_config; fi
  for _a in ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"}; do
    case "$_a" in
      --allowedTools | --allowed-tools | --allowedTools=* | --allowed-tools=*) _own_allow=1 ;;
      --dangerously-skip-permissions | --allow-dangerously-skip-permissions) _skip=1 ;;
      --permission-mode | --permission-mode=*) _own_mode=1 ;;
    esac
  done
  [ "$_skip" -eq 0 ] || return 0

  if [ "$_own_mode" -eq 0 ]; then
    _mode="$(cfg "agents.roles.$ROLE.claude_permission_mode")"
    [ -n "$_mode" ] || _mode="$(cfg agents.claude_permission_mode)"
    if [ -n "$_mode" ]; then
      case " $_CP_MODES " in
        *" $_mode "*) _CP_ARGS+=(--permission-mode "$_mode") ;;
        *) _cp_warn "agents.claude_permission_mode must be one of: $_CP_MODES -- ignoring it" ;;
      esac
    fi
    [ "$ROLE" != docs ] || _cp_docs_paths_warn "$_mode"
  fi
  [ "$_own_allow" -eq 0 ] || return 0

  # The scripts dir, as invoked and as resolved; relative to the cwd it is scripts/.
  _dirs=("$SCRIPT_DIR")
  _phys="$(cd "$SCRIPT_DIR" 2>/dev/null && pwd -P)"
  [ -z "$_phys" ] || [ "$_phys" = "$SCRIPT_DIR" ] || _dirs+=("$_phys")
  case "$PWD/" in "$SCRIPT_DIR"/*) _in_cwd=1 ;; esac
  case "$SCRIPT_DIR/" in "$PWD"/*) _in_cwd=1 ;; esac
  if [ "$_in_cwd" -eq 0 ]; then
    for _d in "${_dirs[@]}"; do
      _CP_ARGS+=(--add-dir "$_d")
      if _cp_safe_path "$_d"; then
        _deny+=("Edit(/$_d/**)" "Write(/$_d/**)")
      else
        _cp_warn "the Talos scripts dir has characters a permission rule cannot hold; a stage can read it but it is not denied to Edit/Write"
      fi
    done
  fi

  # The resolved config files are read-only to every role (#754), as is the scripts
  # dir; the checksum around the stage is what catches a Bash write.
  _guard_collect
  for _f in ${_GUARD_FILES[@]+"${_GUARD_FILES[@]}"}; do
    [ -f "$_f" ] || continue
    _d="$(cd "${_f%/*}" 2>/dev/null && pwd -P)"
    _phys="${_d:+$_d/${_f##*/}}"
    [ "$_phys" != "$_f" ] || _phys=""
    for _g in "$_f" "$_phys"; do
      [ -n "$_g" ] || continue
      if _cp_safe_path "$_g"; then
        _deny+=("Edit(/$_g)" "Write(/$_g)")
      else
        _cp_warn "a resolved config file has characters a permission rule cannot hold; a stage can read it but it is not denied to Edit/Write (the checksum still guards it)"
      fi
    done
  done

  _rules=(Read Glob Grep)
  _home="$(cd "$HOME" 2>/dev/null && pwd)"
  _cp_safe_path "$_home" || _home=""
  # The judges (scorer, retro) read only (#1580): their data is in the prompt and
  # their calling scripts make every write.
  case "$ROLE" in
    scorer | retro) ;;
    *)
      for _f in "$SCRIPT_DIR"/pipeline-*.sh "$SCRIPT_DIR"/talos.sh; do
        [ -f "$_f" ] || continue
        _n="${_f##*/}"
        case "$_n" in *[!A-Za-z0-9._-]*) continue ;; esac
        _rules+=("Bash(bash scripts/$_n:*)" "Bash(bash ./scripts/$_n:*)")
        for _d in "${_dirs[@]}"; do
          _cp_safe_path "$_d" || continue
          _rules+=("Bash(bash $_d/$_n:*)")
          # An agent writes the install as ~/.talos/scripts/X; the rule matches the command text.
          if [ -n "$_home" ]; then
            case "$_d" in "$_home"/*) _rules+=("Bash(bash ~${_d#"$_home"}/$_n:*)") ;; esac
          fi
        done
      done
      _rules+=("Bash(git status:*)" "Bash(git diff:*)" "Bash(git log:*)" "Bash(git show:*)"
               "Bash(git rev-parse:*)" "Bash(git ls-files:*)"
               "Bash(git branch)" "Bash(git branch --show-current)" "Bash(git branch --list:*)")
      ;;
  esac
  case "$ROLE" in
    developer) _rules+=(Edit Write "Bash(git:*)") ;;
    docs) _rules+=(Edit Write) ;;
    # The designer (#1659) has no Write or Edit rule, not even a path-scoped one (Claude
    # Code matches no write against `Write(path)`): it saves files as QA does, through
    # `pipeline-vcs.sh design-write` and the browser server's --output-dir. It serves
    # .talos/design for its browser with `pipeline-vcs.sh design-serve <port>`, which the
    # pipeline-vcs.sh rule above already allows. It gets no python3 rule: http.server keeps the
    # last of a repeated --directory, so a rule that lets words follow serves any folder.
  esac
  case "$ROLE" in
    developer | qa | validator)
      while IFS= read -r _line; do
        [ -n "$_line" ] || continue
        _i=$((_i + 1))
        if _cp_verify_rule_ok "$_line"; then
          _rules+=("Bash($_line:*)")
        else
          _cp_warn "verify command #$_i is not plain words, so no permission rule is made for it; add one with agents.claude_allowed_tools if the stage needs it"
        fi
      done <<EOF
$(cfg verify)
EOF
      ;;
  esac
  _tools="$(cfg "agents.roles.$ROLE.claude_allowed_tools")"
  [ -n "$_tools" ] || _tools="$(cfg agents.claude_allowed_tools)"
  while IFS= read -r _line; do
    [ -n "$_line" ] || continue
    if _cp_user_rule_ok "$_line"; then
      _rules+=("$_line")
    else
      _cp_warn "agents.claude_allowed_tools: dropped an entry that is not a permission rule (Name or Name(args), no comma, no parentheses inside)"
    fi
  done <<EOF
$_tools
EOF
  # After the config list, so a role list that replaces the global one keeps it.
  [ "$_browser" -eq 0 ] || _rules+=(mcp__playwright)
  _CP_ARGS+=(--allowedTools "${_rules[@]}")
  [ "${#_deny[@]}" -eq 0 ] || _CP_ARGS+=(--disallowedTools "${_deny[@]}")
}

# ── API credits first (#616) ──────────────────────────────────────────────────
# agents.claude_api_credits (bool, default false): a built-in claude attempt
# starts on the plan's monthly API credits and is rerun once on the plan login
# when that pool is exhausted (_run_stage, below the dispatch). The key is
# CLAUDE_API_CREDITS_KEY in the user-level ${TALOS_HOME:-~/.talos}/.env and is
# read from that file only, after its trust check (pipeline-secrets.sh): not
# from the exported environment, the repo .env or ~/.hermes/.env. Off, another
# runner, or no usable key: nothing below runs and the dispatch is unchanged.
#   _CR_KEY   the key, a shell variable that is never exported; empty = off
#   _CR_POOL  what the current claude attempt runs on, api | plan; empty = off
#             or another runner. The stage events carry it as `pool`.
# The key reaches the claude child as ANTHROPIC_API_KEY, set in a subshell
# around that one command (_cr_env): no argv holds it and no hook, other runner
# or rerun inherits it. The child's own tool calls do see it; they run as the
# same user, who can read the file anyway. The plan-login rerun has
# ANTHROPIC_API_KEY unset, whatever the caller exported.
# An inherited export of a name the key passes through would export the key:
# _CR_KEY, and the globals pipeline-secrets.sh parses the file into.
unset _CR_KEY _TS_VAL _TS_V _TS_K
_CR_POOL=""
_cr_load() {
  # #1214: the profile providing this connection decides who pays. A second
  # Claude profile may be a different endpoint; never reuse the first key.
  local _profile="${_E_PROFILE:-$_ROLE_REF}"
  if [ -n "$_profile" ]; then
    [ "$(cfg_prof "$_profile" claude_api_credits)" = "true" ] || return 0
  else
    [ "$(cfg agents.claude_api_credits)" = "true" ] || return 0
  fi
  [ -f "$SCRIPT_DIR/pipeline-secrets.sh" ] || return 0
  # shellcheck source=pipeline-secrets.sh
  . "$SCRIPT_DIR/pipeline-secrets.sh"
  talos_user_secret_get _CR_KEY CLAUDE_API_CREDITS_KEY || _CR_KEY=""
}
_cr_env() {
  case "$_CR_POOL" in
    api) (export ANTHROPIC_API_KEY="$_CR_KEY"; "$@") ;;
    plan) (unset ANTHROPIC_API_KEY; "$@") ;;
    *) "$@" ;;
  esac
}

# RC (#182): every branch below used to `exec` straight into the runner, so
# the runner's exit code WAS this script's exit code and nothing ran after
# it. hooks.post_stage needs to fire once the runner exits (event
# stage_complete, verdict derived from its exit code), so each branch now
# runs the runner as a normal foreground command and records its exit code
# in RC instead — the post-`esac` block below fires the hook, then exits
# with RC so callers still see exactly the runner's own exit status.
#
# agy -p - means a literal dash. Check the combined byte length (including
# role and context), and keep the exact argument for dispatch. A fallback
# that cannot carry this prompt is not a startable checkpoint target.
unset _AGY_PROMPT
_AGY_REASON=unchecked
_agy_prepare() {
  local LC_ALL=C _bytes
  if [ "$_AGY_REASON" = unchecked ]; then
    _AGY_REASON=prompt-unreadable
    _bytes="$(wc -c <"$_PROMPT_FILE")" || return 1
    if [ "$_bytes" -gt 131071 ]; then
      _AGY_REASON=prompt-too-large
    elif IFS= read -r -d '' _AGY_PROMPT <"$_PROMPT_FILE"; then
      _AGY_REASON=prompt-contains-nul
    elif [ "${#_AGY_PROMPT}" -eq "$_bytes" ]; then
      _AGY_REASON=""
    fi
  fi
  [ -z "$_AGY_REASON" ]
}

# _run_runner <runner> (#418): the one place a runner is invoked, so the
# failover loop below reruns exactly the same invocation (same built prompt,
# every argv shape unchanged). Without a chain it is called once, inline.
RC=0
_run_runner() {
_run_attempt_guard || return 78
# (body not indented, to keep the #420 diff small; tests/test-runner-conformance.sh finds the dispatch arms by pattern)
local RUNNER="$1"
_AT_INDEX=$((_AT_INDEX + 1))
_AT_TOKENS="" _AT_TOOLS="" _AT_MODEL="" _AT_EFFORT="" _AT_RUNNER="$RUNNER"
_AT_IN="" _AT_OUT="" _AT_CW="" _AT_CR=""
_AT_CFG_MODEL="$(_config_model "$RUNNER")"
_AT_WRITES="${TALOS_WRITE_LOG:-}" _AT_LIVE=1
# #1216: an attempt on the id agents.model_from resolved also gets it as the
# model alias variables, so a gateway's --settings aliases need not hard-code
# it. Scoped to this attempt by `local`; a failover entry with its own model
# (or none) gets none of them.
if [ -n "$_MF_ID" ]; then
  local -x ANTHROPIC_MODEL="$_MF_ID" ANTHROPIC_DEFAULT_OPUS_MODEL="$_MF_ID" \
    ANTHROPIC_DEFAULT_SONNET_MODEL="$_MF_ID" ANTHROPIC_DEFAULT_HAIKU_MODEL="$_MF_ID"
fi
case "$RUNNER" in
  claude)
    # #603: developer and QA wait on a test suite for longer than the 5-minute
    # prompt cache lives, so their claude child asks for the 1-hour one. A value
    # the caller set is kept; `local` ends it with this attempt, so no other
    # runner, hook or later attempt inherits it.
    case "$ROLE" in
      developer | qa) [ -n "${CLAUDE_CODE_PROMPT_CACHE_TTL+x}" ] || local -x CLAUDE_CODE_PROMPT_CACHE_TTL=1h ;;
    esac
    # #750: a terminal wrapper (cmux) puts a PermissionRequest hook on `claude`
    # that waits ~115 s for an answer no headless stage can give, once per
    # refused tool call. The variable switches that hook off, for every role;
    # kept and scoped the same way as the one above.
    [ -n "${CMUX_CLAUDE_HOOKS_DISABLED+x}" ] || local -x CMUX_CLAUDE_HOOKS_DISABLED=1
    # #1225: with agents.context_window resolved, the claude child caps its
    # auto-compaction at that many tokens (Claude Code reads
    # CLAUDE_CODE_AUTO_COMPACT_WINDOW; a gateway advertises a window it cannot
    # size, so without a cap a long stage never compacts). A value the caller
    # exported is kept — the operator's own setting wins. Scoped to this
    # attempt by `local`, like the two above; unset when no window resolves.
    [ -z "$_CTX_WINDOW" ] || [ -n "${CLAUDE_CODE_AUTO_COMPACT_WINDOW+x}" ] \
      || local -x CLAUDE_CODE_AUTO_COMPACT_WINDOW="$_CTX_WINDOW"
    # #668: the attempt's model goes to the CLI as --model, unless runner_args
    # already names one or the value would not pass _export_model's check.
    _CM_ARGS=()
    _cm="$_FO_MODEL_NOW"
    if [ -z "$(_ra_model)" ] && [ -n "$_cm" ]; then
      case "$_cm" in
        *[[:cntrl:][:space:]]*) ;;
        *) _CM_ARGS=(--model "$_cm") ;;
      esac
    fi
    # #1132: the attempt's effort goes as --effort, unless runner_args already
    # names one. The config reader drops a value outside its enum; one that gets
    # here anyway is refused too, never handed to the CLI. _AT_EFFORT is what the
    # stage events record.
    _AT_EFFORT="$(_ra_effort)"
    if [ -z "$_AT_EFFORT" ]; then
      _ce="$(_claude_effort)"
      case "$_ce" in
        "") ;;
        low | medium | high | max)
          _CM_ARGS+=(--effort "$_ce")
          _AT_EFFORT="$_ce" ;;
        *)
          echo "pipeline-agent: [warn] effort '$(printf '%s' "$_ce" | LC_ALL=C tr -d '\000-\037\177' | head -c 64)' must be one of low, medium, high, max -- not passed (role=$ROLE)" >&2 ;;
      esac
    fi
    _usage_end
    if _usage_capture_wanted; then _usage_begin; fi
    local _sources=project
    if [ -n "$_PARALLEL" ]; then
      _sources=""
      if [ -z "$_UDIR" ]; then
        echo "pipeline-agent: reason=parallel-accounting-unavailable role=$ROLE" >&2
        _AT_LIVE=""   # nothing was launched
        RC=1; return
      fi
    fi
    if [ -n "$_UDIR" ]; then
      # #420: JSON output; its message text is printed below, as text mode would.
      _claude_perm_build
      _launch_begin
      _cr_env _tmo claude -p --setting-sources "$_sources" \
        ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"} ${_CM_ARGS[@]+"${_CM_ARGS[@]}"} --output-format json \
        ${_CP_ARGS[@]+"${_CP_ARGS[@]}"} -- <"$_PROMPT_FILE" >"$_UDIR/raw"
      RC=$?
      _usage_finish_claude "$_UDIR/raw"
    else
      _claude_perm_build
      _launch_begin
      _cr_env _tmo claude -p --setting-sources project \
        ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"} ${_CM_ARGS[@]+"${_CM_ARGS[@]}"} \
        ${_CP_ARGS[@]+"${_CP_ARGS[@]}"} -- <"$_PROMPT_FILE"
      RC=$?
    fi
    ;;
  codex)
    _launch_begin
    _tmo codex exec ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"} - <"$_PROMPT_FILE"
    RC=$?
    ;;
  gemini)
    _launch_begin
    _tmo gemini ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"} <"$_PROMPT_FILE"
    RC=$?
    ;;
  antigravity)
    if ! _agy_prepare; then
      case "$_AGY_REASON" in
        prompt-too-large) echo "pipeline-agent: antigravity prompt exceeds 131071 bytes; use a stdin runner" >&2 ;;
        prompt-contains-nul) echo "pipeline-agent: antigravity cannot pass NUL in a prompt argument" >&2 ;;
        *) echo "pipeline-agent: failed to read the stage prompt" >&2 ;;
      esac
      RC=1; return
    fi
    _launch_begin
    _tmo agy ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"} -p "$_AGY_PROMPT"
    RC=$?
    ;;
  pi)
    # pi print mode — one-shot headless stage (inline mode is the pi default;
    # this case exists for callers that want a single headless stage).
    _launch_begin
    _tmo pi -p ${RUNNER_ARGS[@]+"${RUNNER_ARGS[@]}"} <"$_PROMPT_FILE"
    RC=$?
    ;;
  custom)
    local RUNNER_CMD="$_FO_CMD"
    [ -n "$_E_PROFILE" ] || RUNNER_CMD="$(_resolve_runner_cmd "$ROLE")"
    if [ -z "$RUNNER_CMD" ]; then
      echo "pipeline-agent: agents.runner=custom requires agents.runner_cmd (role=$ROLE)" >&2
      _AT_LIVE=""   # nothing was launched
      exit 1
    fi
    _launch_begin
    # #420: the usage sidecar (see the header). A fresh directory per attempt;
    # an inherited TALOS_USAGE_FILE never reaches the runner.
    unset TALOS_USAGE_FILE
    _usage_begin
    if [ -n "$_UDIR" ]; then
      TALOS_USAGE_FILE="$_UDIR/usage.json"
      export TALOS_USAGE_FILE
    fi
    # #1225: a custom runner has no Claude-Code variable to read, so the
    # resolved agents.context_window travels as TALOS_CONTEXT_WINDOW (tokens,
    # empty = unset: only a resolved window is exported). A runner_cmd maps it
    # to its own CLI's context/compaction flag. Scoped to this attempt.
    [ -z "$_CTX_WINDOW" ] || local -x TALOS_CONTEXT_WINDOW="$_CTX_WINDOW"
    _tmo sh -c "$RUNNER_CMD" <"$_PROMPT_FILE"
    RC=$?
    if [ -n "$_UDIR" ]; then
      _usage_finish_sidecar "$TALOS_USAGE_FILE"
    fi
    unset TALOS_USAGE_FILE
    ;;
    # No *) arm: RUNNER is already validated against the supported set
    # above, before the talos:runner marker is emitted -- an unknown value
    # exits there and never reaches this case.
esac
_run_attempt_guard
}

# Before *and* after each invocation: neither quota failover nor a checkpoint
# may follow a tampering attempt. Keep standalone stages' final guard below.
_run_attempt_guard() {
  [ -n "${TALOS_RUN_POLICY:-}" ] || return 0
  ! _guard_changed
}

# ── Runner failover (#418) ────────────────────────────────────────────────────
# Only with a chain (agents.fallback / agents.roles.<role>.fallback). Each
# attempt's stdout and stderr go to temp files (mode 600, removed on exit; no
# process substitution); stderr is replayed after every attempt, stdout only for
# the final one, so two runners' output is never concatenated. The rerun reuses
# the prompt built once above (no second pre_dispatch) and the same invocation.
#
# Write guard: a failover never reruns a stage that already wrote. The runner
# gets TALOS_WRITE_LOG; pipeline-vcs.sh appends each successful non-idempotent
# verb to it. A non-empty journal, a journal that is missing or unreadable (the
# runner deleted it, or it could not be emptied: fail closed), or a moved
# remote-tracking ref (a push moves one), after a
# provider exit means NO rerun: the provider is marked down,
# talos:failover-refused is emitted, exit 69. KNOWN
# GAP: a runner that calls raw `gh` instead of pipeline-vcs.sh is not seen (the
# role profiles forbid it). A sibling worktree's `git fetch` moves those refs too:
# pipeline-push-proof.py lets only a proven one pass (#1691), the rest is a push.
fi
_FO_FINAL="" _FO_PRIMARY="$RUNNER" _FO_CMD="" _FO_MODEL_NOW="$_PRIMARY_MODEL"
_FO_PROFILE="${_ROLE_REF:-$(cfg_src profile)}"
_talos_provider_key _FO_HEALTH "$_FO_PROFILE" "$RUNNER"
_fo_event() {  # <from> <to> <reason>
  [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ] || return 0
  bash "$SCRIPT_DIR/pipeline-hooks.sh" post_stage failover orchestrator "$TALOS_ISSUE_NUMBER" \
    --summary "role=$ROLE from=$1 to=$2 reason=$3" || true
}
_fo_switch() {
  echo "talos:failover role=$ROLE from=$1 to=$2 reason=$3" >&2
  _fo_event "$1" "$2" "$3"
}
# A chain entry is a bare runner name or, since #539, the name of a profile
# (a name that is both is the profile). _fo_entry <entry> sets _E_PROFILE (empty
# for a bare runner) and _E_RUNNER (the runner id the attempt runs on: the
# profile's, role override first).
_E_RUNNER="" _E_HEALTH=""
_pf_role() {  # <profile> <key>: profile.<p>.roles.<ROLE>.<key>, else profile.<p>.<key>
  local _v
  _v="$(cfg_prof "$1" "roles.$ROLE.$2")"
  [ -n "$_v" ] || _v="$(cfg_prof "$1" "$2")"
  printf '%s' "$_v"
}
_fo_entry() {
  _E_PROFILE=""; _E_RUNNER="${1:-$RUNNER}"
  if [ -z "$1" ]; then
    # Empty entry = primary, even when a fallback profile has the runner's name.
    _E_HEALTH="$_FO_HEALTH"
  elif [ -n "$(cfg_prof "$1" usable)" ]; then
    _E_PROFILE="$1"
    _E_RUNNER="$(_pf_role "$1" runner)"
  fi
  [ -z "$1" ] || _talos_provider_key _E_HEALTH "$_E_PROFILE" "$_E_RUNNER"
}
# _fo_skip <entry>: for a profile entry, why it cannot be attempted here (the
# loader's reason: harness mode, runner CLI); nothing when it can.
_fo_skip() {
  [ "$(cfg_prof "$1" usable)" = "no" ] || return 0
  cfg_prof "$1" reason
}
# _fo_apply_entry: set what one attempt runs with. A profile entry brings its own
# runner_args, runner_cmd, model, effort and stage_timeout_s; anything else (the
# primary, a bare runner) gets what a plain run has, so a profile's values never
# reach the next attempt.
_fo_apply_entry() {
  local _a
  _FO_MODEL_NOW=""
  TALOS_EFFORT="$_FO_EFFORT0"
  _STAGE_TMO="$_FO_TMO0"
  _CTX_WINDOW="$_FO_WINDOW0"
  if [ -n "$_E_PROFILE" ]; then
    RUNNER_ARGS=()
    while IFS= read -r _a; do
      [ -z "$_a" ] || RUNNER_ARGS+=("$_a")
    done <<EOF
$(cfg_prof "$_E_PROFILE" runner_args)
EOF
    _FO_MODEL_NOW="$(_pf_role "$_E_PROFILE" model)"
    _CTX_WINDOW="$(_pf_role "$_E_PROFILE" context_window)"
    TALOS_EFFORT="$(_pf_role "$_E_PROFILE" effort)"
    _STAGE_TMO="$(_resolve_stage_timeout "$ROLE" "$_E_PROFILE")"
  elif [ "$_E_RUNNER" = "$_FO_PRIMARY" ]; then
    _FO_MODEL_NOW="$_PRIMARY_MODEL"
  fi
  export TALOS_EFFORT
}
_fo_unavailable() {  # <runner>: 0 when a FALLBACK runner cannot be started
  case "$1" in
    custom)
      if [ -n "$_E_PROFILE" ]; then
        _FO_CMD="$(_pf_role "$_E_PROFILE" runner_cmd)"
        [ -z "$_FO_CMD" ]
      else
        [ -z "$(_resolve_runner_cmd "$ROLE")" ]
      fi ;;
    antigravity) ! command -v agy >/dev/null 2>&1 ;;
    *) ! command -v "$1" >/dev/null 2>&1 ;;
  esac
}
# Use the same role override and command checks for the checkpoint decision
# as for dispatch. A profile's default runner can be usable while its override isn't.
_fo_prepare_fallback() {
  _skip=""
  [ -z "$_E_PROFILE" ] || _skip="$(_fo_skip "$1")"
  if [ -z "$_skip" ] && _fo_unavailable "$_E_RUNNER"; then _skip=unavailable; fi
  if [ -z "$_skip" ] && [ "$_E_RUNNER" = antigravity ] && ! _agy_prepare; then
    _skip="$_AGY_REASON"
  fi
  [ -z "$_skip" ]
}
_PROVIDER_SLOTS="$(cfg admission.provider_slots)"
_PROVIDER_MODE="$(cfg admission.mode)"
# Each candidate uses the dispatcher's connection, CLI and model precedence.
# The prompt-size check for agy remains at dispatch, once a prompt exists.
_provider_answer() (
  local _entry _ref _model _arg _explicit _args=() RUNNER_ARGS=()
  while IFS= read -r _entry; do
    _fo_entry "$_entry"
    if [ -n "$_entry" ]; then
      [ -z "$_E_PROFILE" ] || [ -z "$(_fo_skip "$_entry")" ] || continue
      _fo_unavailable "$_E_RUNNER" && continue
      _ref="$_E_PROFILE" _model=""
      [ -z "$_ref" ] || _model="$(_pf_role "$_ref" model)"
    else
      _ref="$_ROLE_REF" _model="$_PRIMARY_MODEL"
    fi
    if [ "$_E_RUNNER" = claude ]; then
      RUNNER_ARGS=()
      while IFS= read -r _arg; do [ -z "$_arg" ] || RUNNER_ARGS+=("$_arg"); done <<EOF
$(if [ -n "$_ref" ]; then cfg_prof "$_ref" runner_args; elif [ -z "$_entry" ]; then cfg agents.runner_args; fi)
EOF
      _explicit="$(_ra_model)"
      _model="${_explicit:-$_model}"
    fi
    if [ -n "${TALOS_RUN_POLICY:-}" ] && [ -n "${TALOS_RUN_MODELS+x}" ] &&
       { [ -z "$_entry" ] || [ -n "$_ref" ]; } && _mf_wanted "$ROLE" "$_E_RUNNER" "$_model"; then
      _mf_resolve "$ROLE" && _model="$_MF_ID"
    fi
    _args+=("$_E_HEALTH" "$_model")
  done < <(printf '\n'; _fallback_chain "$ROLE" "$RUNNER")
  python3 -I "$SCRIPT_DIR/pipeline-admission.py" availability "$(_prov_path)" \
    "$_PROVIDER_SLOTS" "$_PROVIDER_MODE" "${_args[@]}"
)
if [ -n "$_PROBE" ]; then _provider_answer; exit $?; fi

_record_quota() {
  local _model
  _model="$(_quota_model)"
  if [ -n "$_model" ]; then
    _prov_mark_down "model:$_FO_HEALTH:$_model" provider-quota "${_QUOTA_RESET_S%% *}"
  else
    _prov_mark_down "$_FO_HEALTH" provider-quota "${_QUOTA_RESET_S%% *}"
    if [ -n "$_PROVIDER_SLOTS" ] && [ "$_PROVIDER_MODE" = adaptive ]; then
      python3 -I "$SCRIPT_DIR/pipeline-admission.py" quota "$_PROVIDER_SLOTS" "$_FO_HEALTH" adaptive
    fi
  fi
}

# _fo_startable <entry>...: 0 when one of these chain entries can be attempted.
# A subshell: _fo_entry's globals stay those of the attempt that just ended.
_fo_startable() (
  for _r in "$@"; do
    _fo_entry "$_r"
    _fo_prepare_fallback "$_r" && exit 0
  done
  exit 1
)
# _fo_restored (#1681, #1687): 0 while saved work that `restore` put back is in
# this checkout. `restore` marks it; the mark holds while anything is uncommitted
# or unpushed, or git cannot say, and is dropped here once neither is.
_fo_restored() {
  local _m _d
  _m="$(git rev-parse --git-path talos-restored 2>/dev/null)" && [ -f "$_m" ] || return 1
  _d="$(git status --porcelain --untracked-files=no 2>/dev/null)" \
    && _d="$_d$(git rev-list -n 1 HEAD --not --remotes 2>/dev/null)" || return 0
  [ -z "$_d" ] || return 0
  rm -f "$_m"
  return 1
}
# _fo_checkpoint [killed]: a failover's checkpoint, pushed for the next runner,
# or (`killed`) the unpushed one of a killed stage the save does not cover.
_fo_checkpoint() {
  local _tag="${1:-failover}"
  [ -n "$TALOS_ISSUE_NUMBER" ] || return 0
  # #1116: only the roles that edit files have work to save; any other role's
  # checkpoint could only commit what it left behind (QA screenshots).
  case "$ROLE" in developer | docs) : ;; *) return 0 ;; esac
  # #1681: restored work is never committed or pushed here (a checkpoint would
  # commit conflict markers). The next runner finds it in the checkout, and
  # `talos.sh run` saves it again if the stage fails.
  ! _fo_restored || return 0
  if [ -n "$(_stage_held)" ]; then
    echo "talos:$_tag checkpoint-skipped role=$ROLE why=stage-writing (the files stay in the worktree)" >&2
    return 0
  fi
  local _crc=0 _local=""
  [ "$_tag" != killed ] || _local=--local
  if [ -f "$SCRIPT_DIR/pipeline-worktree.sh" ]; then
    bash "$SCRIPT_DIR/pipeline-worktree.sh" checkpoint "$TALOS_ISSUE_NUMBER" $_local >/dev/null 2>&1 || _crc=$?
  else
    _crc=127
  fi
  if [ "$_crc" -ne 0 ]; then
    echo "talos:$_tag checkpoint-skipped role=$ROLE rc=$_crc (the files stay in the worktree)" >&2
  elif [ "$_tag" = killed ]; then
    echo "talos:killed checkpoint role=$ROLE (not pushed)" >&2
  fi
  return 0
}
# _killed_save <rc> (#1682, #1687): a developer or docs agent a signal killed
# saves its work as #1681's save does, to a local ref that is never pushed. Under
# `talos.sh run` (_RUN_SAVES) the run does that itself. A checkout the save does
# not cover gets a checkpoint instead, under a run too, also not pushed.
_killed_save() {
  [ -n "$TALOS_ISSUE_NUMBER" ] || return 0
  case "$ROLE" in developer | docs) : ;; *) return 0 ;; esac
  if ! bash "$SCRIPT_DIR/pipeline-worktree.sh" save-covers >/dev/null 2>&1; then
    _fo_checkpoint killed
    return 0
  fi
  [ -z "$_RUN_SAVES" ] || return 0
  local _o _src=0
  _o="$(bash "$SCRIPT_DIR/pipeline-worktree.sh" save "$TALOS_ISSUE_NUMBER" "$ROLE" 2>/dev/null)" || _src=$?
  case "$_src:$_o" in
    0:"talos:saved-work state=saved "*) echo "talos:killed saved role=$ROLE rc=$1 ${_o#talos:saved-work state=saved }" >&2 ;;
    0:"talos:saved-work state=nothing") : ;;
    *) echo "talos:killed save-skipped role=$ROLE rc=$_src (the files stay in the worktree)" >&2 ;;
  esac
}
_fo_refs() { python3 -I "$SCRIPT_DIR/pipeline-push-proof.py" snapshot; }
# _stage_held [<agent pid>] (#1692): why a stage may still be writing here, or
# nothing. With a pid, that agent's attempts only: not a stage it runs inside.
_stage_held() (
  _top="$(git rev-parse --show-toplevel 2>/dev/null)" && . "$SCRIPT_DIR/pipeline-lanes.sh" \
    && _talos_stage_writer "$_top" "$@" || echo "claimed: its stage records cannot be read"
)
# _fo_wrote <runner> <journal and snapshot good: true|false> <_fo_refs before>: the
# write guard above, and no rerun beside a live earlier attempt. A refusal overrides
# the provider classification too: provider:quota would have the driver rerun it.
_fo_wrote() {
  local _verbs _reason _held
  # Fail closed: a journal that could not be emptied, was deleted, or cannot be
  # read means "unknown", never "no writes" -- no rerun.
  if [ "$2" != true ] || [ ! -f "$TALOS_WRITE_LOG" ] || ! _verbs="$(sort -u "$TALOS_WRITE_LOG" 2>/dev/null)"; then
    _reason=write-log-unreadable
  else
    _verbs="$(paste -sd, - <<<"$_verbs")"
    if ! python3 -I "$SCRIPT_DIR/pipeline-push-proof.py" check <<<"$3" 2>/dev/null; then
      _verbs="${_verbs:+$_verbs,}push"
    fi
    _reason="wrote:$_verbs"
    if [ -z "$_verbs" ]; then
      _held="$(_stage_held "$$")"
      [ -n "$_held" ] || return 1
      _reason=stage-writing
      echo "pipeline-agent: an earlier attempt may still be writing here ($_held); check it before a rerun" >&2
    fi
  fi
  RC=69 CLASS=refused CLASS_DETAIL=""
  echo "talos:failover-refused role=$ROLE runner=$1 reason=$_reason" >&2
}

# _run_stage <runner> [chain journal emptied] (#616): _run_runner, with the API credits switch around a
# built-in claude attempt. Without a chain, guard even a single Claude pool:
# a quota wait is itself a request to retry.
# Credits on: the attempt runs with the key, buffered like a chain attempt so it
# can be classified. Only a `provider` / `quota` exit (the pool is exhausted)
# that wrote nothing is rerun, once, on the plan login: same prompt, same
# invocation, and from there it is an ordinary claude attempt (its stdout and
# exit code are the stage's; a chain handles its failure as it does today).
# After a write the guard above refuses the rerun: exit 69. Any other result of
# the keyed attempt is replayed as it was, for the caller to handle as today.
# The runner stays the same, so no provider is marked down and nothing is
# checkpointed. Both claude starts are buffered and classified here, each on its
# own output, and CLASS / CLASS_DETAIL are left for a chain (_CR_CLASSIFIED=1):
# the chain's buffer also holds the keyed attempt's stderr, and an exhausted-pool
# line there must not make a failed rerun look like a provider error. A refused
# rerun leaves CLASS=refused, which no chain fails over on.
_CR_OUT="" _CR_ERR="" _CR_WL="" _CR_TRAP="" _CR_CLASSIFIED=""
_run_stage() {
  local _snap _wl_ok="${2:-true}" _CR_KEY=""
  _CR_POOL="" _CR_CLASSIFIED=""
  [ "$1" != "claude" ] || _cr_load
  # #1677: a claude stage with no chain is buffered and classified too, key or
  # not, so a quota exit waits for the reset (a chain classifies its own attempts).
  if [ "$1" != "claude" ] || { [ -z "$_CR_KEY" ] && [ "${#CHAIN[@]}" -gt 0 ]; }; then
    # A driver retry needs the same write proof as failover, even for an
    # unchained custom runner. Local edits are saved; forge writes cannot
    # safely be repeated. The chain already owns a journal and snapshot.
    if [ -n "$_RUN_SAVES" ] && [ "${#CHAIN[@]}" -eq 0 ]; then
      local -x TALOS_WRITE_LOG="$_PROMPT_DIR/writes"
      : > "$TALOS_WRITE_LOG" || _wl_ok=false
      _snap="$(_fo_refs)" || _wl_ok=false
      _run_runner "$1" || return 78
      [ "$RC" != 124 ] || _fo_wrote "$1" "$_wl_ok" "$_snap" || :
    else
      _run_runner "$1"
    fi
    return
  fi
  # A chain exports its own write journal; without one the stage gets its own.
  _CR_WL=""
  _CR_OUT="$(mktemp "${TMPDIR:-/tmp}/talos-cr-out.XXXXXX")" && _CR_ERR="$(mktemp "${TMPDIR:-/tmp}/talos-cr-err.XXXXXX")" \
    && { [ "${#CHAIN[@]}" -gt 0 ] || _CR_WL="$(mktemp "${TMPDIR:-/tmp}/talos-cr-wr.XXXXXX")"; } || {
    echo "pipeline-agent: claude: cannot create temp files (mktemp)" >&2
    RC=1; return
  }
  if [ -z "$_CR_TRAP" ]; then
    _CR_TRAP=1
    if command -v _talos_on_exit >/dev/null 2>&1; then
      _talos_on_exit 'rm -f "$_CR_OUT" "$_CR_ERR" ${_CR_WL:+"$_CR_WL"}'
    elif [ "${#CHAIN[@]}" -gt 0 ]; then
      # This trap replaces the chain's, so it removes the chain's files too.
      trap 'rm -f "$_CR_OUT" "$_CR_ERR" "$_FO_OUT" "$_FO_ERR" "$TALOS_WRITE_LOG"' EXIT
    else
      trap 'rm -f "$_CR_OUT" "$_CR_ERR" ${_CR_WL:+"$_CR_WL"}' EXIT
    fi
  fi
  # `local` ends the stage's own journal with the stage, so no hook inherits it.
  [ -z "$_CR_WL" ] || local -x TALOS_WRITE_LOG="$_CR_WL"
  _snap="$(_fo_refs)" || _wl_ok=false
  _CR_CLASSIFIED=1
  [ -z "$_CR_KEY" ] || _CR_POOL=api
  _run_runner claude >"$_CR_OUT" 2>"$_CR_ERR" || return 78
  _classify_exit claude "$RC" "$_CR_ERR" "$_CR_OUT"
  cat "$_CR_ERR" >&2
  if [ -z "${TALOS_DETACHED:-}" ] && [ "$CLASS:$CLASS_DETAIL" = "provider:quota" ] && [ -n "$_CR_KEY" ] && ! _fo_wrote claude "$_wl_ok" "$_snap"; then
    _usage_marker claude
    _fo_switch claude:api claude:plan "provider:quota"
    _attempt_flush
    _CR_POOL=plan
    _run_runner claude >"$_CR_OUT" 2>"$_CR_ERR" || return 78
    _classify_exit claude "$RC" "$_CR_ERR" "$_CR_OUT"
    cat "$_CR_ERR" >&2
  fi
  # The chain guards its own final attempt. Only the last pool's reset applies.
  if [ -n "$_RUN_SAVES" ] && [ -n "$_CR_WL" ] && [ "$CLASS_DETAIL" = timeout ]; then
    _fo_wrote claude "$_wl_ok" "$_snap" || :
  fi
  if [ "$CLASS:$CLASS_DETAIL" = "provider:quota" ] && { [ -z "$_CR_WL" ] || ! _fo_wrote claude "$_wl_ok" "$_snap"; }; then
    _QUOTA_RESET_S="$(_quota_reset_s "$_CR_ERR" "$_CR_OUT")"
  fi
  _keep_failed claude "$_CR_ERR" "$_CR_OUT"
  [ "$CLASS" = refused ] || cat "$_CR_OUT"
  rm -f "$_CR_OUT" "$_CR_ERR" ${_CR_WL:+"$_CR_WL"}
}

_run_chain() {
  local _cands=() _down _r _i _n _nxt _snap _why _reasons="" _chain_txt _wl_ok _skip
  local _FO_TMO0="$_STAGE_TMO" _FO_EFFORT0="$TALOS_EFFORT" _FO_WINDOW0="$_CTX_WINDOW"
  _chain_txt="$(printf '%s,' "$RUNNER" "${CHAIN[@]}")"; _chain_txt="${_chain_txt%,}"
  _FO_OUT="$(mktemp "${TMPDIR:-/tmp}/talos-fo-out.XXXXXX")" && _FO_ERR="$(mktemp "${TMPDIR:-/tmp}/talos-fo-err.XXXXXX")" \
    && TALOS_WRITE_LOG="$(mktemp "${TMPDIR:-/tmp}/talos-fo-wr.XXXXXX")" || {
    echo "pipeline-agent: failover: cannot create temp files (mktemp)" >&2
    RC=1; return
  }
  export TALOS_WRITE_LOG
  if command -v _talos_on_exit >/dev/null 2>&1; then
    _talos_on_exit 'rm -f "$_FO_OUT" "$_FO_ERR" "$TALOS_WRITE_LOG"'
  else
    trap 'rm -f "$_FO_OUT" "$_FO_ERR" "$TALOS_WRITE_LOG"' EXIT
  fi
  _FO_PROV="$(_prov_path)" || { echo "pipeline-agent: [warn] not in a git repository -- provider down-tracking unavailable" >&2; _FO_PROV=""; }
  _down="$(_prov_down "$_FO_PROV")"
  for _r in "" "${CHAIN[@]}"; do
    # Keep the primary's down mark and write guard, but never switch a
    # detached job to a different provider, profile or billing pool.
    [ -z "${TALOS_DETACHED:-}" ] || [ -z "$_r" ] || break
    _fo_entry "$_r"
    if { [ -n "$_down" ] && grep -Fxq -e "$_E_RUNNER" -e "$_E_HEALTH" <<<"$_down"; } ||
       { [[ "$_AVAILABLE" = "ready "* ]] && [[ " $_AVAILABLE " != *" $_E_HEALTH "* ]]; }; then
      _reasons="$_reasons ${_r:-$RUNNER}:down-cached"
    else
      _cands+=("$_r")
    fi
  done
  _n="${#_cands[@]}"
  if [ "$_n" -gt 0 ] && [ -n "${_cands[0]}" ]; then
    _fo_switch "$RUNNER" "${_cands[0]}" "down-cached"
  fi
  _i=0
  while [ "$_i" -lt "$_n" ]; do
    _r="${_cands[$_i]}"
    _nxt=""; [ $((_i + 1)) -lt "$_n" ] && _nxt="${_cands[$((_i + 1))]}"
    _i=$((_i + 1))
    _fo_entry "$_r"
    if [ -z "$_r" ]; then
      _r="$RUNNER"
    else
      if ! _fo_prepare_fallback "$_r"; then
        _reasons="$_reasons $_r:$_skip"
        _fo_switch "$_r" "${_nxt:-none}" "$_skip"
        continue
      fi
      RUNNER_ARGS=()
    fi
    _fo_apply_entry
    _wl_ok=true
    : >"$TALOS_WRITE_LOG" 2>/dev/null || _wl_ok=false
    _snap="$(_fo_refs)" || _wl_ok=false
    _FO_FINAL="$_E_RUNNER" _FO_HEALTH="$_E_HEALTH"
    _attempt_flush
    _attempt_settings "$_E_RUNNER"
    _run_stage "$_E_RUNNER" "$_wl_ok" >"$_FO_OUT" 2>"$_FO_ERR"
    [ -z "$_GUARD_MUTATED" ] || return 78
    # The classifier reads what _run_runner printed: for claude in JSON mode that
    # is the extracted message text, so its line-anchored patterns still match.
    # (#616: an attempt with API credits on was already classified by _run_stage.)
    if [ -z "$_CR_CLASSIFIED" ]; then
      _classify_exit "$_E_RUNNER" "$RC" "$_FO_ERR" "$_FO_OUT"
      _keep_failed "$_E_RUNNER" "$_FO_ERR" "$_FO_OUT"
    fi
    cat "$_FO_ERR" >&2
    _usage_marker "$_E_RUNNER"
    if [ -n "$_RUN_SAVES" ] && [ "$CLASS_DETAIL" = timeout ] && _fo_wrote "$_r" "$_wl_ok" "$_snap"; then return; fi
    if [ "$CLASS" != "provider" ]; then
      cat "$_FO_OUT"
      return
    fi
    _why="provider:$CLASS_DETAIL"
    if [ "$CLASS_DETAIL" = quota ] && [ -z "$_CR_CLASSIFIED" ]; then
      _QUOTA_RESET_S="$(_quota_reset_s "$_FO_ERR" "$_FO_OUT")"
    fi
    # Record connection health even when the write guard forbids another
    # attempt. The refusal clears CLASS, so it can never schedule a quota wait.
    if [ "$CLASS_DETAIL" != quota ]; then _prov_mark_down "$_FO_HEALTH" "$_why"; fi
    if _fo_wrote "$_r" "$_wl_ok" "$_snap"; then
      [ "$_why" != provider:quota ] || [ -n "$(_quota_model)" ] || _prov_mark_down "$_FO_HEALTH" "$_why"
      return
    fi
    [ "$CLASS_DETAIL" != quota ] || _record_quota
    _reasons="$_reasons $_r:$_why"
    # #1681: with no runner to take over, `talos.sh run` saves the work itself,
    # where its save covers the checkout.
    if [ -z "$_RUN_SAVES" ] || [ "$CLASS_DETAIL" != quota ] \
      || { [ "$_i" -lt "$_n" ] && _fo_startable "${_cands[@]:$_i}"; } \
      || ! bash "$SCRIPT_DIR/pipeline-worktree.sh" save-covers >/dev/null 2>&1; then
      _fo_checkpoint
    fi
    [ -z "$_nxt" ] || _fo_switch "$_r" "$_nxt" "$_why"
  done
  echo "pipeline-agent: provider chain exhausted role=$ROLE chain=$_chain_txt reasons=${_reasons# } (agents.fallback)" >&2
  RC=69
}

# #1681: `talos.sh run` sets it for its own dispatch; no stage inherits it.
_RUN_SAVES="${TALOS_RUN_SAVES:-}"
unset TALOS_RUN_SAVES
_AVAILABLE=""
if [ -n "$_RUN_SAVES" ] && { [ -n "$_PROVIDER_SLOTS" ] || [ -s "$(_prov_path)" ]; }; then
  _AVAILABLE="$(_provider_answer)" || exit 78
  case "$_AVAILABLE" in
    "action=wait "*) echo "pipeline-agent: provider-wait $_AVAILABLE" >&2; exit 76 ;;
  esac
fi

CHAIN=()
while IFS= read -r _fb_entry; do
  [ -n "$_fb_entry" ] && CHAIN+=("$_fb_entry")
done <<EOF
$(_fallback_chain "$ROLE" "$RUNNER")
EOF
# Outside run a lone model can still be tried (and clear its mark), but a
# chain with a usable alternative should not spend an attempt on a held model.
if [ -z "$_RUN_SAVES" ] && [ "${#CHAIN[@]}" -gt 0 ] && [ -s "$(_prov_path)" ]; then
  _AVAILABLE="$(_PROVIDER_SLOTS="" _provider_answer)" || exit 78
fi
# The stage's wall time (#532): from the first attempt to the runner's exit,
# recorded on stage_complete unless the caller supplies TALOS_STAGE_DURATION_S.
_STAGE_T0=$SECONDS
# #1687: a mark whose work is committed and pushed by now ends before the stage.
_fo_restored || :
# #1116: what is untracked now predates the stage; a checkpoint leaves it alone.
if [ -n "$TALOS_ISSUE_NUMBER" ] && ! _talos_write_baseline "$TALOS_ISSUE_NUMBER"; then
  echo "pipeline-agent: [warn] could not record the stage-start baseline -- a checkpoint may commit untracked files that predate the stage (role=$ROLE)" >&2
fi
_guard_collect
# #1128: QA checks its PR out, so that PR's head is read before the stage.
_guard_pr=""
[ "$ROLE" != qa ] || _guard_pr="$_stage_pr"
_guard_record "$_guard_pr"
if [ "${#CHAIN[@]}" -eq 0 ]; then
  _attempt_settings "$RUNNER"
  _run_stage "$RUNNER"
  [ -n "$_GUARD_MUTATED" ] || _usage_marker "$RUNNER"
else
  _run_chain
fi
# A quota attempt or failover captures stderr in a disposable buffer. Report
# the guard outside both buffers so the driver can retain and name the edit.
if [ -n "$_GUARD_MUTATED" ]; then
  printf 'pipeline-agent: reason=config-mutated role=%s file=%s\n' "$ROLE" "$_GUARD_MUTATED" >&2
  _AT_LIVE=""   # stopped by the guard, not interrupted
  exit 78
fi
# #754: a stage that changed the pipeline's own config ends here, whatever the
# runner exited with; the post_stage hook below still fires, verdict FAIL.
_AGENT_RC="$RC"
if _guard_changed; then
  echo "pipeline-agent: reason=config-mutated role=$ROLE file=$_GUARD_MUTATED digests=$_GUARD_DIGESTS" >&2
  RC=78
elif [ -n "$_GUARD_UNRESOLVED" ]; then
  # #1348: the read could not be taken, which is not a change to stop on.
  echo "pipeline-agent: note reason=config-digest-unreadable role=$ROLE file=$_GUARD_UNRESOLVED digests=$_GUARD_DIGESTS" >&2
elif [ -n "$_GUARD_ELSEWHERE" ]; then
  # #1317: only other projects' entries in the user-level file changed.
  echo "pipeline-agent: config-changed-elsewhere file=$_GUARD_ELSEWHERE" >&2
fi
# #1682: a developer or docs agent a signal killed (exit 128 + 1..31) saves its
# work, so the lane is clean and the issue's next run resumes from it. The exit
# code is unchanged. After the config guard: the save changes the checkout.
case "$_AGENT_RC" in 129 | 13[0-9] | 14[0-9] | 15[0-9]) _killed_save "$_AGENT_RC" ;; esac
# #1219: under the run's base copy the checkout's config is not read; one that
# differs from the copy now (edited, or committed on the branch) applies only
# once its PR merges, so it is a note, never a stop.
if _guard_base_copy && [ -n "$_GUARD_TOP" ] && {
  if [ -n "${TALOS_RUN_BASE_BLOB:-}" ]; then
    [ "$(git hash-object --no-filters "$_GUARD_TOP/talos.pipeline.json" 2>/dev/null)" != "$TALOS_RUN_BASE_BLOB" ]
  else
    ! cmp -s "$_GUARD_TOP/talos.pipeline.json" "$PIPELINE_CONFIG"
  fi
}; then
  echo "pipeline-agent: note reason=config-applies-after-merge role=$ROLE file=$_GUARD_TOP/talos.pipeline.json" >&2
fi

# observers (#1341): finish after the runner exits, before post_stage, so the
# findings are on the same stage. stop always runs inside finish. A fail
# policy turns a passing exit into a failure; a warn only adds a line.
if [ -f "$SCRIPT_DIR/pipeline-observers.sh" ] && [ -n "$TALOS_ISSUE_NUMBER" ]; then
  _OBS_VERDICT="PASS"
  [ "$RC" -eq 0 ] || _OBS_VERDICT="FAIL"
  _OBS_RESULT="$(bash "$SCRIPT_DIR/pipeline-observers.sh" finish "$ROLE" "$TALOS_ISSUE_NUMBER" \
    ${_stage_pr:+--pr "$_stage_pr"} --verdict "$_OBS_VERDICT" 2>/dev/null)"
  _OBS_SECTION=""
  while IFS= read -r _OBS_LINE; do
    case "$_OBS_LINE" in
      reason=*)
        echo "pipeline-agent: observer ${_OBS_LINE#reason=}" >&2
        [ "$RC" -ne 0 ] || RC=1 ;;
      warning=*)
        echo "pipeline-agent: warning: ${_OBS_LINE#warning=}" >&2 ;;
      section=*) _OBS_SECTION="${_OBS_LINE#section=}" ;;
    esac
  done <<EOF
$_OBS_RESULT
EOF
  # Post the findings section: the stage comment on the issue and, with a PR,
  # one upserted PR comment. Best effort, it never changes the verdict.
  if [ -n "$_OBS_SECTION" ] && [ "$_OBS_SECTION" != "-" ]; then
    bash "$SCRIPT_DIR/pipeline-observers.sh" post "$ROLE" "$TALOS_ISSUE_NUMBER" "$_OBS_SECTION" \
      ${_stage_pr:+--pr "$_stage_pr"} >/dev/null 2>&1 || :
  fi
fi

# hooks.post_stage (#182): fire once, here, the moment the stage runner has
# exited -- this is the single adapter-path call site for the
# "stage_complete" event. Verdict is derived from RC: 0 -> PASS, anything
# else -> FAIL. Guarded the same way pipeline-hooks.sh itself is above: a
# partial install/sync may not yet ship it.
_AT_LIVE=""   # from here stage_complete is the launch's one record
if [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ]; then
  _POST_STAGE_VERDICT="PASS"
  [ "$RC" -eq 0 ] || _POST_STAGE_VERDICT="FAIL"
  _POST_STAGE_ARGS=(post_stage stage_complete "$ROLE" "$TALOS_ISSUE_NUMBER" --verdict "$_POST_STAGE_VERDICT")
  [ -z "$_stage_pr" ] || _POST_STAGE_ARGS+=(--pr "$_stage_pr")
  # duration_s (#532): the caller's TALOS_STAGE_DURATION_S when set, else
  # the stage's own wall seconds, at least 1.
  if [ -n "${TALOS_STAGE_DURATION_S:-}" ]; then
    _POST_STAGE_ARGS+=(--duration-s "$TALOS_STAGE_DURATION_S")
  else
    _stage_dur=$((SECONDS - _STAGE_T0))
    [ "$_stage_dur" -ge 1 ] || _stage_dur=1
    _POST_STAGE_ARGS+=(--duration-s "$_stage_dur")
  fi
  # #418 / #420: the event names the runner that ran (a role-routed primary, or
  # the failover runner that finished the stage), its model, and the usage the
  # attempt reported. Passing --runner makes post_stage skip its own config-model
  # fallback, so --model is passed here; --tokens / --tool-uses only when known
  # (a flag with no value is an error, and unknown must stay null, never 0).
  _PS_RUNNER="${_FO_FINAL:-$_FO_PRIMARY}"
  # --effort "" (#1132) so the event says `effort: null` when none was passed; a
  # level from _usage_args below comes later and wins.
  _POST_STAGE_ARGS+=(--runner "$_PS_RUNNER" --effort "")
  while IFS= read -r _ps_arg; do
    [ -z "$_ps_arg" ] || _POST_STAGE_ARGS+=("$_ps_arg")
  done <<EOF
$(_usage_args "$_PS_RUNNER")
EOF
  _stage_hook "${_POST_STAGE_ARGS[@]}"
fi

# #1207: the stage ended on the provider-quota classification -- every Claude
# pool out of quota. This covers both exhausted shapes: the chain ending on a
# quota attempt (RC 69, today's provider-failed stop) and the no-chain API
# credits path where the plan-pool rerun also exhausted (RC = that attempt's
# own code, today's dispatch-failed). `talos.sh run` turns this into a wait,
# not a stop: name the retry on the last stderr line, and align the runner's
# providers.json entry with the emitted seconds (the per-attempt provider:quota
# marks above stay; this last write is the one that carries the parsed reset
# time). The runner that ran, the same one the stage_complete event names. The
# 78 config-mutated stop is not a quota ending, whatever was classified.
if [ "$RC" -ne 0 ] && [ "$RC" -ne 78 ] && [ "$CLASS" = "provider" ] && [ "$CLASS_DETAIL" = "quota" ]; then
  _PQ_R="${_FO_FINAL:-$_FO_PRIMARY}"
  _PQ_M="$(_quota_model)"
  read -r _PQ_S _PQ_HOW _ <<<"${_QUOTA_RESET_S:-900 unread}"
  # #1681: a limit on one model says nothing about the runner's other models.
  [ "${#CHAIN[@]}" -gt 0 ] || _record_quota
  # The final connection may be a borrowed profile or a fallback.
  _PQ_PROFILE=""
  case "$_FO_HEALTH" in profile:*) _PQ_PROFILE="${_FO_HEALTH#profile:}"; _PQ_PROFILE="${_PQ_PROFILE%:*}" ;; esac
  echo "pipeline-agent: note reason=quota-limit runner=$_PQ_R${_PQ_PROFILE:+ profile=$_PQ_PROFILE}${_PQ_M:+ model=$_PQ_M} reset=$_PQ_HOW" >&2
  echo "pipeline-agent: provider-quota-exhausted retry_after_s=$_PQ_S" >&2
elif [ "$RC" -eq 0 ] && [ -s "$(_prov_path)" ]; then
  _PQ_M="${_AT_CFG_MODEL:-${_AT_MODEL:-}}"
  [ -z "$_PQ_M" ] || _prov_mark_down "model:$_FO_HEALTH:" model-clear "$_PQ_M"
fi
exit "$RC"
