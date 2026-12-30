# Conflicting PR (`pr-mergeable` exit 1) and the merge-base task

Read when `pr-mergeable <PR>` exits 1 (`CONFLICTING`) after the developer opened the PR, when `gate merge` answers `redispatch` with `merge-conflict`, or when the sibling sync answers `developer`. After the code driver's `stop verdict=redispatch reason=merge-conflict` only items 1 and 2 apply; item 3 and its Step 3d are the LLM loop's (`refs/llm-loop.md`). No QA runs on a conflicting PR: GitHub schedules no `pull_request` run for it, so QA would hang.

Mechanical path first:
1. `"${TALOS_HOME:-$HOME/.talos}/bin/talos" vcs conflict-files <PR>` (exit 2 = cannot determine: go to step 3).
2. Every path in `merge.union_paths` (default `CHANGELOG.md`): `"${TALOS_HOME:-$HOME/.talos}/bin/talos" mergebase <PR>`. Exit 0 = pushed: a one-line comment, `post_stage merge-base` via the verb's `--summary`, no `record-attempt`. Then `pr-mergeable` again.
3. Otherwise the orchestrator never moves HEAD here (hard rule 4): ALWAYS `"${TALOS_HOME:-$HOME/.talos}/bin/talos" gate fix-round <N> developer --pr <PR> --conflict` (counts only against `limits.max_conflict_rounds`) and dispatch the developer merge-base task (worktree): branch, `git fetch origin && git merge origin/<BASE_BRANCH>` (a CHANGELOG conflict keeps BOTH entries, newest first), resolve, targeted verify, push. Then `pr-mergeable` again; at `MERGEABLE`/`UNKNOWN` continue to Step 3d. `verdict=block`: board "Blocked", stop.
