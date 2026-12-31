# Re-stamp dispatch

Read when the Step 3e re-stamp check or Step 4's `stale=` list names a role, or `docs-gate` answers `shape=restamp`. A re-stamp is a re-review by a role that already approved this PR, of the delta or, when the prompt names a reason, of the full diff and spec; the trigger and the `RESTAMP_FAIL` rules are in Step 3e.

- Same role and role profile as the full stage, never a different agent or prompt; spawned per the Spawning paragraph (usage form included).
- Prompt: `"${TALOS_HOME:-$HOME/.talos}/bin/talos" prompt <role> --issue <N> --pr <PR_NUMBER> --shape restamp --restamp-file F`. `F` (a heredoc) holds the approved SHA and stale file list, the current head SHA, `diff-pr <PR_NUMBER> --stat` and the role's previous verdict comment URL. The verb sets the header `**Agent:** <role> (talos) — re-stamp` and the scope instruction (delta, or full).
- Model: `"${TALOS_HOME:-$HOME/.talos}/bin/talos" config agents.roles.<role>.restamp_model`, then `agents.restamp_model`, else the role's resolved model (project config over the user-level file; `"${TALOS_HOME:-$HOME/.talos}/bin/talos" config` resolves the first two links itself).
- Effort: `agents.roles.<role>.restamp_effort`, then `agents.restamp_effort` (unset: `agents.effort`), else the role's normal effort; advisory on the native path. On the adapter path `agents` resolves it, but only when told this is a re-stamp, so run `TALOS_ISSUE=<N> TALOS_PR=<PR_NUMBER> TALOS_SHAPE=restamp "${TALOS_HOME:-$HOME/.talos}/bin/talos" agents <role> - < "$PROMPT_FILE"` (the built-in `claude` runner gets it as `--effort`).
- QA's re-stamp runs targeted tests only, never the full suite. A `RESTAMP_FAIL` is not merged against: it escalates to the role's full-stage re-dispatch on the next pass.
- Docs: Step 3e Phase 1 starts it, never the stale list. `F` is the file `docs-gate` names (`restamp-file=F`: the approved SHA, the head SHA, the docs-relevant paths changed between them and their diff), not a heredoc; delete it after the render. The pass is read-only (no edit, no commit) and runs no tests.
- Cost is separated through the `RESTAMP_PASS`/`RESTAMP_FAIL` verdict (`"${TALOS_HOME:-$HOME/.talos}/bin/talos" events cost`).
