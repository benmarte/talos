# Harness, runners, adapter, inline mode, failover

Read when `talos.sh env` prints `ref=harness`: `agents.subagents` is false, the global runner is not `claude`, a role's runner is not `claude`, a fallback chain is set, or `AGENTS_MODE` is `inline` or `adapter`. The "spawn" steps it replaces are the LLM loop's (`refs/llm-loop.md`: the Spawning paragraph and Step 3).

**Settings.** `agents.runner` (`claude|pi|codex|gemini|antigravity|custom`) and `agents.subagents` (`auto` = true when the global runner is `claude`). **Profiles:** when Step 0 prints `AGENTS_MODE`, use it instead of that inference: `native` = `subagents: true`, `inline` = the pi inline mode, `adapter` = `subagents: false` with `pipeline-agent.sh`. `PROFILE` is the LLM in use (switch it with `TALOS_PROFILE`; else the first usable of `[profile, ...fallback]` for `HARNESS`); relay each `PROFILE_SKIPPED` line once. The runner is resolved per role: `agents.roles.<role>.runner` else `agents.runner` (`pipeline-agent.sh --resolve <role>` shows it). On the native path (`subagents: true`) a `claude` role spawns natively; any other role goes through `pipeline-agent.sh <role> -` even while the rest of the pipeline stays native. The adapter path exports the resolved effort as `TALOS_EFFORT` (empty when unset).

**Role profile order** (adapter and pi-inline paths): `$PWD/.claude/agents/<role>.md`; `$PWD/.agents/talos/agents/<role>.md` (a symlink is ignored); the install's `agents/`; self-relative fallbacks. `bash scripts/pipeline-agent.sh --resolve-profile <role>` prints the one that wins. A natively run role is overridden in `.claude/agents/`.

**Native path detail.** `model:` of a spawn is `agent.<role>.model` (`agents.roles.<role>.model`, else `agents.model`; the project config wins over the user-level file), else the session model. The shipped `agents/*.md` carry no `model:` line. A value may be a full model ID or one of the aliases `opus`/`sonnet`/`haiku`; a harness that accepts only aliases takes the family alias for a full ID, and the config value itself is never rewritten (`--resolve-all` shows the routing). Effort has no per-spawn parameter and the orchestrator never writes a tracked file: config effort is advisory, so relay `agent.<role>.effort_notice` when Step 0 printed one (`bash scripts/pipeline-agent.sh --check-effort <role>` prints it). The adapter path applies `TALOS_EFFORT`.

**`subagents: false` + `runner: pi`: inline mode.** You act as each stage role yourself. For every "spawn a subagent" step:
1. `bash scripts/pipeline-agent.sh --resolve-profile <role>` prints one absolute path (non-zero with the locations searched when there is none). Read it; strip the YAML frontmatter, use only the body.
2. Adopt the role: role body plus stage prompt are your current instructions, carried out inline.
3. Run `talos.sh done` after each stage, then continue. pi runs in the orchestrator's checkout (developer: branch from a clean tree; dirty means stop).

**`subagents: false` + any other runner.** Replace every "spawn" step with:

```bash
TALOS_ISSUE=<N> TALOS_PR=<PR> bash scripts/pipeline-agent.sh <role> - < "$PROMPT_FILE"
```

`PROMPT_FILE` is the `prompt_file=` path (the prompt text never touches a command line). A re-stamp also sets `TALOS_SHAPE=restamp` (`refs/restamp.md`). Always set `TALOS_ISSUE` to the issue number, and `TALOS_PR` to the PR number once one exists (omit it for a first developer or validator/PM stage): the stage's `stage_complete` event, and so `cost --issue` and the spend line, are keyed on them; without `TALOS_ISSUE` the stage's tokens belong to no issue. The adapter finds the role definition itself and combines it with the stage prompt. There are no native subagents: developer stages run sequentially, `max_parallel: 1`.

**Adapter mode only: render with `TALOS_PROMPT_ONLY=1 bash scripts/talos.sh prompt <role> ...`.** `pipeline-agent.sh` writes the stage's one `stage_start` when it launches the runner, so this render writes none and moves no stage label. Everything else (budget check, fresh review pin) is unchanged. Set it on that one command, never `export` it, and never for a stage you spawn natively or act inline: nothing else would record that start. `talos.sh run` ignores it.

**Usage on these paths.** Adapter-path spawns record the duration for every runner, the configured model, and the input/output/cache split for claude; only dollar cost is unrecorded (a completion without usage is expected for the rest, not a bug: omit `--tokens`, `--tool-uses`, `--duration-s`); what is missing shows as `unrecorded` in the spend line, not as zero.

**Provider failover.** `agents.fallback` reruns a provider-error death (exit 75: rate limit, quota, overload, auth, network) on the next runner unless the attempt wrote. Exit **69** = exhausted, or refused after a write: no `record-attempt`, no fix round. Set `pipeline:blocked` on the issue (and PR), relay the stderr line, post the blocked template (`.talos/orchestrator-blocked.body`) with BLOCKED_BY="talos.pipeline.json:agents.fallback (explicit)". The owner resumes by removing `pipeline:blocked` (each block grants one more limit) or raising `limits.tokens_per_issue`.

**Kill guards (#1134, from #1139).** A run is stopped with `talos.sh run --stop` (after its stage) or `talos.sh run --stop --now` (this checkout's run, its process group only, at once). Never `kill`, `pkill` or `killall` Talos, claude or pi processes: several repos run Talos on one host, and a pattern kill ends all of them. Back the rule with a harness guard that refuses `pkill`, `killall` and a `kill` of a PID that is not this repo's run (`<git common dir>/talos/runs/<key>.pid`), with a message pointing at `run --stop --now`:
- **pi:** an extension with a `tool_call` hook on `bash`: `if (/\b(pkill|killall)\b/.test(cmd) || /\bkill\b/.test(cmd)) return { block: true, reason: "use talos.sh run --stop --now" }`.
- **Claude Code:** a `PreToolUse` hook on `Bash` (settings.json `hooks.PreToolUse`, matcher `Bash`) whose command reads the tool input on stdin and exits 2 with that message when the command matches the same patterns.
