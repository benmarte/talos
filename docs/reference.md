# Talos reference

How to install, configure and operate Talos. The [README](../README.md) is the short overview. Every config key is in the generated [Config key reference](#config-key-reference); the sections below say what the keys do.

Paths such as `scripts/talos.sh` are relative to the Talos install (`~/.talos` after `install.sh --global`) or to a checkout of this repository.

**Contents:** [How a run works](#how-a-run-works) | [Install and setup](#install-and-setup) | [Configuration](#configuration) | [Settings page](#settings-page) | [Config key reference](#config-key-reference) | [Profiles, runners and fallback](#profiles-runners-and-fallback) | [Providers and the board](#providers-and-the-board) | [Isolation, locking and multi-user claims](#isolation-locking-and-multi-user-claims) | [Gates: verify, QA, CI and merge](#gates-verify-qa-ci-and-merge) | [Notifications](#notifications) | [Hooks, events, spend and the status line](#hooks-events-spend-and-the-status-line) | [Troubleshooting](#troubleshooting)

## How a run works

### Entry points

| Entry | What drives |
| --- | --- |
| `/talos:pipeline` (Claude Code) | Code-driven by default: the session follows [SKILL.md](../skills/pipeline/SKILL.md), starts `talos.sh run` once and acts only on the driver's end line. No stage relay reaches the session's context. |
| `Read ~/.talos/skills/pipeline/SKILL.md and follow it` (any other agent) | The same playbook. |
| `bash scripts/talos.sh run [--issue N] [--max-iterations n] [--lane auto\|<dir>] [--wait-retry]` | The driver itself, with no session around it: code drives, an LLM still does every stage. Without `--issue` it drains the queue; `run --stop` ends it at the top of the next pass. `--lane` claims a free lane home first and `--wait-retry` sleeps through a `wait` instead of exiting ([Multi-lane repos](#multi-lane-repos)). |

**`execution.orchestrator`** (`code`, the default, or `llm`) picks who drives. `llm` is the opt-in for the LLM-per-stage loop: the session calls `next`, `prompt`, `done` and the gates itself, one stage at a time, from `skills/pipeline/refs/llm-loop.md`. `talos.sh env` prints the effective mode as `ORCHESTRATOR=code|llm`; it is `llm` whatever the key says under `vcs.provider: file`, which the driver cannot run (one stderr line says why), and an unknown value reads as `code`.

**`execution.context_budget_tokens`** (default `150000`, `0` turns it off) is the LLM loop's context budget. When `next` runs under `ORCHESTRATOR=llm` (not inside `talos.sh run`), it reads the session's size from the transcript `TALOS_TRANSCRIPT_PATH` names: the latest call's input, cache read and cache write. At or over the budget, a `next` that would start a queued issue prints `stop reason=context-budget size=<n> budget=<b>` and `resume=/talos:pipeline` instead (exit 0, nothing leased); in-flight work is still answered, so the current issue finishes and no stage stops midway. Start a fresh session with the resume line; the state is on the remote. Without a usable transcript path, `next` prints `warn reason=context-unknown` and goes on.

`scripts/` is the install's scripts directory (`~/.talos/scripts` after `install.sh --global`). Under `ORCHESTRATOR=llm`, read a playbook ref in `skills/pipeline/refs/` only when `talos.sh env` or `next` prints `ref=<topic>`; under `code`, `env` prints none.

`talos.sh run` loops `next` (one routed action), `prompt` (renders the stage prompt), `pipeline-agent.sh` (the configured runner, with `agents.fallback` failover) and `done` (bookkeeping), at most `--max-iterations` passes (default 20; a long drain passes a larger number). It reads each verdict from the first line of the agent's final message that starts with `WORD:` (the word on the role's verdict list; the developer's message is read for its PR URL). An unreadable answer is a dispatch failure and records nothing. On `action=merge` it runs `gate merge`, then `merge-pr` and `post-merge`. Exit 0 on every clean stop (`ask-owner`, a stage block, a `wait`, a non-merge gate verdict other than a merge conflict, a requested stop, the iteration cap); exit 1 when state cannot be read, a stage dispatch fails (an unreadable answer included), the merge fails or failover is exhausted (`provider-failed`); exit 2 on a usage error. A second QA FAIL at an unchanged PR head blocks and stops. A reviewer, security or adversarial finding gets its developer fix round in the same run, through `gate fix-round`: under `pr.draft` the other enabled review roles with no fresh approval review that head first, then one round covers every finding; a round that pushes nothing blocks and stops (`fix-round-unchanged-head`). A merge gate `redispatch reason=merge-conflict` is the same kind of round in the same run: the developer merges the base into the branch, resolves the conflicts and pushes, and a round that pushes nothing blocks and stops the same way. So is `redispatch reason=queue-ejected` ([Merge queue](#merge-queue)): the developer fixes the check that failed the PR in the merge queue. A fix round that red CI started (that one, or the QA round after the driver's CI wait answered red) whose developer ends `BLOCKED` or pushes nothing while CI is still red at the unchanged head blocks and stops `verdict=ask-owner reason=ci-still-red`, whatever the developer said. Re-run to continue.

**One run drains the queue.** Started once without `--issue`, `talos.sh run` goes on after every merge until something needs a person (`ask-owner`, a block, a `stop reason=`) or nothing is left:

- After `merge-pr`, `post-merge` puts the checkout back on the base branch (`pipeline-worktree.sh to-base <N>`: switch, `git pull --ff-only`, delete the merged issue branch; when another worktree holds the base, as in a lane home, fetch and detach at `origin/<base>` instead) before it removes the issue's worktrees, and prints `checkout=returned|synced|kept|failed`. It never forces: a tracked change on the issue branch, a refused switch or a pull that is not a fast-forward is `checkout=failed`, and the run ends with `stop merged pr=<M> reason=checkout-return-failed`.
- Then the run prints `merged=pr=<M>`, flushes its output, runs its exit hooks (leases, scratch directory) and execs `talos.sh run` again for the next pass: same PID, nothing left running, and when Talos works on its own repo the merged scripts are the ones loaded.
- `--max-iterations` caps the passes of the whole command, the ones after a merge included (the count crosses the exec in `TALOS_RUN_PASSES=<pid>:<passes>`, which only the process it names honours). The default is 20; pass a larger number for a long drain.
- Issues are worked in one order across validation and development: priority (`p0`, `p1`, `p2`, unlabelled), then issues already in flight (`pipeline:confirmed`, `pipeline:dev`) before ready ones, then the issue number. A p0 is taken to its end before a p2 is validated. Open pipeline PRs still come first, lowest number first; a parked one (blocked, needs-owner, waiting on CI, or handed off for a human merge) is passed over ([Which issues enter the queue](#which-issues-enter-the-queue)).
- `talos.sh run --stop` asks a running run to stop. It writes `<git common dir>/talos/run.stop` and prints `stop=requested`; the run reads the request at the top of a pass and, since #1134, within one poll of a wait: its CI wait before QA (`pr-checks-required --wait` polls the request through `TALOS_STOP_FILE`) and a merge-queue candidate's wait (the pass ends `wait reason=stop-requested` with nothing merged, the candidate deleted). Otherwise the stage it is on is not the boundary: one pass can hold several stages (a QA FAIL and its fix round, or the rest of a draft batch and its fix round). It deletes the request and ends with `stop reason=stop-requested` (exit 0). A request nobody picked up is deleted by the next run that starts.
- `talos.sh run --stop --now` (#1134, from #1139) ends this checkout's run at once. It reads the run's pid and process group from `<git common dir>/talos/runs/<key>.pid` (written when the run starts; each run leads its own process group, `setpgid`, so a stage's claude, pi and their children are in it), checks that the pid is a live `talos.sh run` whose checkout has this repo's git common dir (otherwise `stop reason=not-this-repo pid=<n>`, nothing signalled), sends TERM to the group, then KILL after `TALOS_STOP_GRACE_S` seconds (10). It leaves the checkout's files as they are, releases the run's leases, logs `run_end` with `stop reason=aborted`, and prints `stop=aborted pid=<n>`; with no live run it prints `stop=none`. Never stop a run with `kill`, `pkill` or `killall`: several repos run Talos on one host, and a pattern kill ends all of them.

`run --issue <N>` works one issue and ends after its merge with `stop merged pr=<M>`.

**`stop reason=issue-closed issue=<n>` (exit 0).** The driver routes from the state it read at the top of the pass, and another lane's merge queue can merge this issue's PR and close the issue while the run goes on. Right before every stage dispatch `talos.sh run` reads the issue again (one `view-issue`) and, when the dispatch names a PR, the PR (`pr-state`, GitHub). An issue that reads closed, or a PR that reads merged, ends the run on that stop line: nothing is dispatched, no attempt is recorded, no label is added (the issue is not left `pipeline:blocked`) and the run's lease is released. A read that fails prints one `warn reason=pre-dispatch-unread` and the dispatch goes on as before.

Verbs: `env`, `state [--summary]`, `next [--issue N]`, `prompt`, `done`, `gate fix-round|merge`, `docs-gate`, `post-merge`, `sweep`, `summary`, `claim`, `lease prune`, `evidence prune`, `queue list|run`, `map`, `ui`, `run`. (`map --refresh` is described under Project map; `queue` under [Merge queue](#merge-queue).)

### Stages

Approval order (`APPROVALS` in `pipeline-next.py`): validator, planner (optional), pm, developer, qa, docs, reviewer, security, adversarial (optional), merge. `talos.sh run` runs one stage at a time in that order; reviewer and security run in parallel only on the LLM loop. With `pr.draft` on, the default, QA moves after the review stages (below). A disabled role is skipped and its approval label is not required at merge.

| Stage | Kind | Toggle | Does and reads |
| --- | --- | --- | --- |
| validator | LLM | `roles.validator` | Reads the issue. Verdict CONFIRMED, ALREADY_FIXED, DUPLICATE, NEEDS_MORE_INFO or SECURITY_THREAT; anything but CONFIRMED sets `pipeline:blocked`. With the validator off, a `pipeline:ready` issue is routed as `pipeline:confirmed` (the planner for an epic, then the PM or the PM-skip developer, then the developer), with no relabel; once its PR is open the PR side owns it and it is not routed again. The PM and developer drop `pipeline:ready` when they take the issue out of the queue. |
| planner | LLM, off | `roles.planner` | Epics only (`epic` label, 4 or more `- [ ]` items, or body of 2000+ characters): at most 10 sub-issues, dependencies via `Depends on:`. The epic gets `pipeline:epic-decomposed` (losing `pipeline:confirmed` and `pipeline:ready`, so a ready epic is not routed again). Under `talos.sh run` the driver creates the sub-issues itself, all or none: each gets `epic:<n>`, and one with no dependency or lead also `pipeline:ready`. An unusable plan, an unreadable issue list, open `epic:<n>` sub-issues before planning, a failed `create-issue` (the ones already made are closed; any that cannot be closed are named) or a failed epic label (the sub-issues stay) block the epic with an owner question (`stop reason=stage-blocked role=planner`) that says which labels to change to recover. A plan is unusable (`plan-invalid reason=<word>`) with no `PLAN:` block or no tasks, misnumbered or more than 10 tasks, a line outside the format, a bad `Depends on:` or `Batch into:` (more than 4 members on one lead, a lead that is itself a member, a member with its own dependency), or a title that is empty, starts with `--` or `@`, or contains `=@`. A rate limit on the first `create-issue`, with nothing created, is `wait reason=rate-limited` instead. |
| pm | LLM | `roles.pm` | Posts the spec with numbered acceptance criteria. Skipped by code when `roles.pm_skip_when_spec_present`, the issue body already has an acceptance-criteria heading with a checklist (or carries `spec:ready`), and the spec also passes `pipeline-criteria.sh spec-usable` (for example, test criteria with an empty or missing `Tests:` line get a PM round; a prose-only checklist needs no `Tests:` line). |
| threat | LLM, off | `pipeline.risk_areas` | Design-mode security pass on the spec, before the developer ([Threat model](#threat-model-before-the-build)). Runs only for an issue that names a risk area; appends a `## Threat model` section of `(test)` criteria to the spec. |
| developer | LLM, always | none | Reads the spec. Branch `fix/issue-N-slug` (`feat/` for a `feat` title; [other prefixes](#branch-names-and-pr-adoption) are adopted too). Red tests first, runs `verify` once before the final commit (with `merge.required_checks` set, CI is the full run and the brief says `Final verification: Tests: files only`: the spec's `Tests:` files and the guard tests only; [`verify.ci_covers: false`](#verify-once-qa-trusts-ci) keeps the full list), opens the PR. The only stage that writes code. |
| qa | LLM | `roles.qa` | Checks each acceptance criterion (the developer's own final run is likewise `Tests:` files only when CI is the full run); runs targeted tests only, never the full suite (none with `merge.required_checks` set: CI is the full run and the prompt says `targeted run skipped`; `verify.ci_covers: false` keeps the targeted run and the developer's full list); under `verify.qa_mode: ci` waits for required CI. With `pr.ready_gate: qa-local` it runs last on the draft, before CI, and also runs the full `verify:` list once. |
| docs | code gate, LLM only if needed | `roles.docs`, `roles.docs_mode`, `docs.paths` | `docs-gate` stamps `docs:done` itself unless the PR changes a path matching `docs.paths` (shell globs, `*` and `**` match across `/`; default `README.md`, `docs/*`, `scripts/pipeline-defaults.sh`; `roles.docs_mode: always` forces the agent). The code driver puts the diff sections of those files and of `CHANGELOG.md` in the agent's prompt (the whole diff when `docs-gate` names no paths, as under `roles.docs_mode: always`), within the same `TALOS_PROMPT_CHANGE_MAX_BYTES` limit as the reviewer's; over it or on a failed read the prompt is the one without the hunks and the agent reads the change itself. After a fix round that leaves `docs:done` on the PR and stale, `docs-gate` looks only at the docs-relevant paths changed since the approved SHA: when there are none it stamps again, otherwise the agent gets a read-only re-stamp of that delta ([Stale approvals and the delta re-stamp](#stale-approvals-and-the-delta-re-stamp)). |
| reviewer, security | LLM | `roles.reviewer`, `roles.security` | The code driver (`talos.sh run`) hands them the spec and the whole PR diff in the prompt (`talos.sh prompt --embed-change`, up to `TALOS_PROMPT_CHANGE_MAX_BYTES` bytes of data, default 60000; a larger change or a failed read is one line that tells them to read it once), so they fetch neither; the data sits between `----- BEGIN SPEC|DIFF <token> -----` and `----- END ... -----` lines whose token is new for every render. Without it they read `diff-pr --stat`, then the full diff once. On a re-review (the stage's own `talos:reviewed` findings comment or `talos:approval role=<stage>` marker is already on the PR, newest by list order, trusted authors only) the prompt carries instead the diff from that sha to the PR head, limited to the files the PR changes (so a merge of the base branch shows nothing), plus the stage's previous comment, and no spec; with no usable sha (none, an unreadable thread, a rebased or missing commit) it falls back to the whole change after one `Re-review: full diff (<reason>)` line. Every finding is tagged `Important`, `Nit` or `Pre-existing` (the defect is on lines the PR did not change); only `Important` ones block and count, the others go under `**Non-blocking notes:**`, and each `Pre-existing` one (a `PRE-EXISTING: <path>:<line> — <text>` line in the stage's final message) is filed by `talos.sh done` as one follow-up issue of plain bullets per review. Run no tests. A security finding blocks only on an attacker path that does not start from something the user already controls, or on loss or corruption of user data in normal use; the rest go under `**Non-blocking notes:**` in the same comment and stay there: never a fix round, and no issue beyond the `Pre-existing` one above. |
| adversarial | LLM, off | `roles.adversarial` | Second opinion on another backend. Blocks on the same two grounds as security. |
| merge | code | `merge.auto` | `gate merge` checks every gate; `merge-pr`; `post-merge` closes the issue only when the merged PR closes it (a closing keyword for it in the body; see [Closing the issue after a merge](#closing-the-issue-after-a-merge)), sets the board to Done, returns the checkout to the base branch, removes the worktree, notifies. |

Everything except the stage agents is mechanical: routing (`next`), bookkeeping (`done`), gates, sweeps, merge.

### The stage flow

A repo declares which stages run, in what order and under which conditions in its own `talos.pipeline.json`; the driver routes by that declaration. The default is the order above, so a repo that sets neither key runs exactly as before.

```json
{"pipeline": {
  "stages": ["validator", "pm", "developer", "docs", "reviewer", "security", "adversarial", "qa"],
  "stage_when": {"docs": ["diff_touches:docs/**"], "adversarial": ["labels:security-review"]}
}}
```

- `pipeline.stages` (list, repo file): stage names in order, from `validator planner pm threat developer qa docs reviewer security adversarial`. Each routing context keeps only the stages it owns, in the flow's relative order: the PR side (`qa docs reviewer security adversarial`) and the issue side (`validator planner pm threat developer`).
- `pipeline.stage_when.<stage>` (list, repo file): conditions for one stage, each `<kind>:<value>`; all of them must match.
  - `labels:<label>`: the label is on the issue for an issue-side stage and on the PR for a PR-side one.
  - `diff_touches:<glob>`: PR-side stages only. Matches when one changed path of the PR matches the glob (case-insensitive, `fnmatch`). A failed diff read matches: an unreadable diff never skips a stage.

An omitted stage is removed everywhere: `next` never routes it, `gate merge` does not require its approval label, and `required-roles` does not name it. `roles.<role>: false` still turns its stage off; the flow never turns one back on. A stage whose conditions do not match is skipped: routing goes on with the next stage and nothing is recorded for it (no attempt marker, no label, no dispatch). The draft-window moves stay: under `pr.draft` (or `roles.fix_on_first_findings`) qa moves to the end of the order in effect.

Transitions are code, never config: QA FAIL still starts a developer fix round and BLOCKED still stops, whatever the flow says.

`talos.sh env` prints the effective flow as `STAGES=<comma-joined>` and its conditions as `STAGE_WHEN=<stage>=<cond>+<cond>,...` (`-` when none).

An invalid declaration stops before any dispatch or provider read, with one line `stop reason=config-invalid detail=<reason>:<stage>`. The reasons: `unknown-stage` (not one of the ten), `not-a-stage` (a gate name such as `merge` or `ready`, or a condition on one), `cycle` (a stage named twice), `bad-condition` (a condition without `:`, an unknown kind, an empty or illegal value, or `diff_touches` on an issue-side stage). A `stage_when` entry for a stage outside the effective flow is `unknown-stage` too.

### Branch names and PR adoption

A PR belongs to an issue by its head branch, `<prefix>/issue-<N>-<slug>`. The developer is told to use `fix/` unless the change is a feature (`feat/`), but Talos adopts a PR on any of `fix`, `feat`, `refactor`, `chore`, `docs`, `test`, `perf`, `ci`, `build` and `style` (`TALOS_BRANCH_PREFIXES` in `scripts/pipeline-contract.sh`, the one list every parser reads: the PR routing of `next`, the merge queue, the sweep, the worktree and checkpoint verbs, the status line). A PR on any other prefix (`wip/issue-7-x`) is not adopted: its issue looks PR-less and is routed to a developer again.

An issue with more than one open pipeline PR is never routed. `next` and `run` print `stop reason=duplicate-pr issue=<n> prs=<a,b>` (exit 0, nothing dispatched or leased) until you close the PRs you do not want, so a second developer run cannot open a third.

### Threat model before the build

Design gaps found in review (races, bypass paths, what an approval is bound to, crash behaviour) cost several fix rounds once the code exists. `pipeline.risk_areas` lists the areas where that is worth a pass on the spec first; it is a list in the repo's own config file, empty by default, and an empty list switches the stage off:

```json
{"pipeline": {"risk_areas": ["tenant data", "auth/authz/MFA", "credentials", "isolation", "migrations", "egress", "approval/go-live gates"]}}
```

Routing is code, in `pipeline-next.py`. When a developer would be dispatched for an issue with no open PR (never in a fix round), and the issue title, body or latest `**PM spec:**` contains an area (a case-insensitive substring), and that spec has no `## Threat model` line yet, `next` answers `action=dispatch stage=threat issue=<N>` instead. The same rule holds on the `pipeline:confirmed` path when the PM is skipped for an issue body that is already a spec. Nothing else is classified: no keyword list ships and no model decides.

The `threat` stage runs the security agent in Design mode (`agents/security.md`), on the spec and not on code. It sends only a `## Threat model` section, with `pipeline-vcs.sh post-threat-model <N> --body-file -`: one `- [ ] AC<n> ... (test)` line per finding, numbered after the spec's last id, or the single line `No findings.` Talos posts the latest spec, unchanged, with that section under it, as a new `**PM spec:**` comment, so the model never re-types the spec. The spec is posted as it is, so a finding's test goes in a file already on its `**Tests:**` line (only a spec with no such line takes one from the section: the first line wins). When there is no PM spec comment (the issue body is the spec) the verb refuses, and the stage posts `**PM spec:**`, the body and its section itself with `comment-issue`, in `draft-append` parts when long. Because that comment is now the latest spec, the developer's red-first tests, `red-check` and `qa-run` read the new criteria like the PM's, and the developer proves each with a test that fails without the fix. `done threat` takes no verdict and runs the same `Tests:` line check as `done pm`. It has no `roles.threat` flag; `agents.roles.threat.model` pins its model (for example the strongest one). The comment's first line is `**PM spec:**`, so the threat prompt carries no comment header; one posted under the pm or threat stage header (`comments.header`) is read as the spec too, and no other role's header is.

**The stage runs once per spec (`stop reason=threat-unresolved issue=<N>`).** When `done threat` finds that the latest spec still has no `## Threat model` line (the stage posted nothing, posted without the section, or posted a comment that is not read as the spec), it records a `threat` attempt (`record-attempt`, so it counts toward `limits.max_total_dispatches`) keyed by that spec: the latest `**PM spec:**` comment, with none the issue body. While that is the latest attempt record and the spec is unchanged, `next` answers `stop reason=threat-unresolved issue=<N>` (exit 1) and dispatches nothing. To go on, read the issue's last comments to see what the stage posted, then do one of these as a trusted comment author: post the spec as a new comment whose first line is `**PM spec:**`, with a `## Threat model` section holding the findings or the line `No findings.` (the developer is next); or post a changed `**PM spec:**` comment without the section (with no spec comment, edit the issue body) for one more threat run. A `BLOCKED` threat run records nothing, so clearing `pipeline:blocked` retries it. No `threat` attempt is recorded either when the `Tests:` line check refuses the posted spec (it goes back to the PM as a refused PM spec does, see [Criteria first](#criteria-first)) or when the spec read fails (`warn reason=spec-check-unread`). If the attempt record cannot be written, or it meets an attempt ceiling, `done threat` sets `pipeline:blocked` on the issue and answers `next=stop`. The guard needs `read-attempt`: a provider without it stops `unsupported-verb:read-attempt` instead of dispatching the stage.

With `pr.draft` true (the default; it resolves to false when CI lacks a `ready_for_review` trigger, and for the `github-api` and `file` providers) the order changes: developer opens a draft PR, docs, reviewer and security (and adversarial) review the draft in one batch, one developer fix round covers all findings, `ready-pr` starts the one CI run, then QA, then merge. With `pr.ready_gate: qa-local`, QA runs on the draft before `ready-pr` instead. With `roles.fix_on_first_findings` a ready PR gets the same order (docs, reviewer, security, adversarial, then QA), so one fix round runs before QA spends a run ([Draft PRs](#draft-prs)). See [Gates: verify, QA, CI and merge](#gates-verify-qa-ci-and-merge).

### What a run costs

Each stage is a fresh agent. Spend is measured per run ([Hooks, events, spend and the status line](#hooks-events-spend-and-the-status-line)). The levers:

- `roles.*`: drop whole stages. `roles.pm_skip_when_spec_present` and `roles.docs_mode: auto` drop the PM and docs agents when code can decide.
- `verify.qa_mode: ci` (default once `merge.required_checks` is set): QA trusts CI instead of re-running tests: with `merge.required_checks` non-empty the QA prompt tells it to skip the targeted `run-tests.sh --changed` command and write `targeted run skipped: CI is the full run (merge.required_checks)`; with the list empty the targeted run (with `--budget-s`) is kept. `verify.targeted`: the developer iterates on targeted tests and runs the full `verify` once, except that with `merge.required_checks` non-empty the developer brief carries `Final verification: Tests: files only — CI is the full run (merge.required_checks)`: before the final push it runs only the spec's `Tests:` files (through `verify.targeted_commands` where that applies) and the guard tests from `pipeline-verify.sh --guards`, never the `verify` list or the `verify.dev_tests` set, and a red CI goes through the fix round. `verify.ci_covers: false` turns both off: the developer runs the full `verify` list once before the final commit, and QA keeps its targeted run.
- `pr.draft`: one CI run per PR. `pr.ready_gate: qa-local` also keeps that run off a head QA would reject.
- Re-stamp: after a fix push that leaves approvals stale, a role already approved re-reviews only the delta (`agents.restamp_model`, `agents.restamp_effort`).
- `agents.roles.<role>.model`, `.effort` and `.runner`: route cheap stages to cheap models (the claude runner passes the model as `--model <m>` and the effort as `--effort <level>`; the other built-in runners take neither, and `custom` reads `$TALOS_MODEL` and `$TALOS_EFFORT`) ([Profiles, runners and fallback](#profiles-runners-and-fallback)).
- `limits.tokens_per_issue`: optional hard budget before each fix round.
- Prompt cache: on Claude Code, developer and QA ask for the 1-hour cache, so a wait on the test suite of up to an hour does not rebuild their context. There is no config key; start Talos with `CLAUDE_CODE_PROMPT_CACHE_TTL=5m` to stay on five minutes ([Prompt cache lifetime](#prompt-cache-lifetime)).
- `agents.claude_api_credits`: on a Max or Team plan, claude stages spend the plan's monthly API credits first and the plan's usage limits second, so the stages stop competing with your interactive sessions for the same limit ([Monthly API credits](#monthly-api-credits)).

### Which issues enter the queue

- An issue needs `pipeline:ready`. With `issues.label_filter` set to anything else it also needs that label (AND; a wrong filter gives a silently empty queue).
- Issues carrying a label in `issues.skip_labels` (default `pipeline:blocked`, `wontfix`) are not picked up. An issue with `pipeline:blocked` or an open owner question and no open pipeline PR also makes `next` answer `action=wait reason=owner`, so no new ready issue starts until it is cleared; only in-flight work moves. A parked PR holds nothing, and neither does a block or question on it or on its issue (#1166). A PR is parked when it is blocked, carries `pipeline:needs-owner`, waits on CI, or waits on a human merge it was handed off for (`pipeline:approved`); with `pr.draft` on, a PR whose draft state cannot be read counts as blocked. A `human-merge` PR not yet handed off is not parked: its `wait reason=human-merge` is what runs the [hand-off](#human-merge), so ready work waits until then. While the leases are below `issues.max_parallel`, an untargeted `next` passes over it (unless it is an answered owner question) and takes the next PR, an in-flight issue or a ready one; with none of those it answers the lowest passed-over PR's wait (`reason=blocked`, `ci` or `human-merge`), or `reason=owner` when only owner-question PRs are left. A PR beyond the 40-line cap of the state read is not seen as a PR there, so its block still holds the queue.
- Order: `p0`, `p1`, `p2`, unlabelled; at the same priority an issue already in flight (`pipeline:confirmed`, `pipeline:dev`) goes before a ready one; then issue number. The ready-queue rules here (the filter, the skip labels, the cap) do not hold back an issue that is already in flight; one another run holds the lease of is skipped for the next issue.
- **Dependencies.** An issue whose body has `Depends on: #<n>` lines waits until every issue they name is closed. With multi-user claiming on, sweep touches only the operator's own issues (see [Multi-user claims](#multi-user-claims)). Every `talos.sh sweep` (the planner is not needed, so the code driver unblocks too; a hand-written `Depends on:` line counts) adds `pipeline:ready` to such an open issue once all of them are closed. It only unblocks an issue whose author is in the marker trust set (`markers.trusted_authors` plus the authenticated login; unless `markers.verify_authors` is false), so a stranger's `Depends on:` line cannot queue work, and an identity that cannot be looked up trusts nobody. It skips an issue that already carries any `pipeline:*` label (`pipeline:blocked`, or an in-flight one such as `confirmed`, `dev`, `review`, `approved`) or has an open pipeline PR, and it unblocks nothing when the PR list cannot be read. Epic auto-close stays behind `roles.planner`.
- **Batching.** A small issue can ride the branch and PR of a *lead* issue: its body has one line `Batched into: #<lead>` (the planner writes it for a sub-task with `Batch into: <j>`; members carry no `pipeline:ready`) and it carries an `epic:<n>` label, which the planner sets and only a user who can label can add, so a stranger's issue with that line never joins a lead (`batch-members`, `gate merge`, `post-merge` and the sweep all ignore it). While the lead is open `next` answers `action=wait reason=batched` for a member, never a dispatch; once the lead is closed the member routes as any issue. The lead runs the normal pipeline on its own `feat/issue-<lead>-<slug>` branch; its PM spec has one criterion list that names each member as `#<n>` (`qa-run` and `spec-usable` refuse a member with no criterion: `batch member #<m> has no criterion`), and its PR body closes the lead and every member. `gate merge` runs the closing-keyword check for each member and blocks (`closing-keyword`) one the body does not close; `post-merge` and the `sweep` run the post-merge items for each member with the same PR. `pipeline-vcs.sh batch-members <lead>` prints the open members, ascending (nothing for none; exit 3 with nothing on stdout when the list cannot be read: `gate merge` waits (`closing-keyword-unverified`), `post-merge` warns, and `qa-run` and `spec-usable` refuse the spec; only a provider without the verb reads as unbatched). Every gate, approval and check is unchanged and no config key is involved.
- `issues.max_parallel` caps the issues being worked on at once. While a profile that sets `agents.profiles.<name>.max_parallel` (#1316) is active, the effective cap is the smaller of the resolved value and that profile's cap — a ceiling only, never a floor; see [Profiles](#profiles). Only the leases other runs hold count toward it; parked PRs and their issues do not. At the cap `next` answers `wait reason=cap held=<n,...>`, naming the leased issues, ascending. Above 1 needs `execution.isolation: worktree`; the adapter path runs stages one at a time.
- `issues.assignee` (`self`, a login, or `none`) assigns the issue at creation and when it moves to In progress, and the PR or MR when Talos opens it or resumes it for a fix round (`assign-pr`; Azure DevOps pull requests have no assignee, so it only says so); it never replaces an existing assignee. With `issues.claim` true and an assignee other than `none`, the assignee is the lock between operators: `next` and `run` act only on issues assigned to you and never claim one (`talos.sh claim <N>` does, since #949), and they leave other operators' and unassigned issues alone (`identity.name` is the login `self` means). See [Isolation, locking and multi-user claims](#isolation-locking-and-multi-user-claims).

### Retries and attempt counting

Every developer fix round goes through `talos.sh gate fix-round <N> <blocking-stage> [--pr M]`. It runs the budget guard, then the same-area check (a reviewer, security or adversarial round on a PR), then `record-attempt` (a `talos:attempt` marker comment, deduplicated per PR head with `--pr`), then clears `pipeline:blocked` if the round may run. It answers `verdict=redispatch`, `verdict=block` or `verdict=ask-owner`. Never count attempts by hand.

| Key | Default | Meaning |
| --- | --- | --- |
| `limits.max_fix_attempts` | 3 | Consecutive attempts at one blocking stage. Env override: `MAX_FIX_ATTEMPTS`. |
| `limits.max_total_dispatches` | 8 | Developer dispatches per issue; never resets. |
| `limits.max_retries` | 5 | Retries of a rate-limited network call (backoff up to 60 s). |
| `limits.same_area_rounds` | 2 | Rounds running in which one review role's findings cite the same file before the owner is asked (1 to 100). |

The attempt that reaches a ceiling blocks (`verdict=block reason=max-fix-attempts|max-total-dispatches`) instead of re-dispatching. A repeat of the newest recorded attempt (same stage, same PR head or idempotency key) posts nothing and is judged against the ceilings in force now: the round runs under them and blocks the same way at them. A required CI check that fails is re-run twice per head SHA before `gate merge` answers `ci-failed`.

**One more round for a PR at the cap.** Run `MAX_FIX_ATTEMPTS=<recorded count + 1> talos.sh run --issue N` (the recorded count is the `count=` that `pipeline-vcs.sh read-attempt N` prints). No config edit is needed. The attempt already recorded for the PR head is not counted again, so the developer fix round runs, and the run still stops at the new cap. A PR blocked by a reviewer, security or adversarial finding resumes by itself; for any other block, first remove `pipeline:blocked` from the PR and the issue. The variable takes an integer from 1 to 100; any other value is ignored with one stderr line. `limits.max_total_dispatches` still applies and has no environment variable.

**The same-area check.** For a reviewer, security or adversarial round on a PR, the gate reads the PR's comments once before it records the attempt. When the newest `limits.same_area_rounds` findings comments of that stage each cite one file as `path:line`, it answers `verdict=ask-owner reason=design-decision` with `stage=`, `rounds=` and `area=` (the shared files), records no attempt, clears no label and parks the question on the PR: a `Design decision needed` comment and `pipeline:needs-owner`, so `list-needs-owner` and the state summary show it as an open owner question. A findings comment ends with `<!-- talos:reviewed sha=<head> -->` (the PR head it reviewed); adjacent findings comments of one head are one round, so a re-review of an unchanged head never asks. A comment with no marker has an unknown head and counts as its own round.

- Only the stage's own findings comments count, from trusted authors (`markers.verify_authors`, `markers.trusted_authors`). Its approval does not count, and neither does a citation under `**Non-blocking notes:**` or in the reviewer's human-attention report.
- To release the round, reply on the PR with the decision, then run `gate fix-round` again (the orchestrator does this when it gets the answer). A reply is a comment by a trusted author that is not empty, holds no Talos marker and does not start with `**Agent:**`; quoting a finding is fine. `pipeline:blocked` stays until then, so `next --issue <N>` keeps answering `wait reason=blocked` (an untargeted `next` [passes the PR over](#which-issues-enter-the-queue)), and until the reply exists the gate repeats `ask-owner` (without `rounds=` and `area=`) and writes nothing.
- After the reply the count starts again from the comments below the question, and the unblock also removes `pipeline:needs-owner`.
- The check never stops a round it cannot make: with `comments.enabled: false`, an empty `comments.header`, or a PR thread that cannot be read (`warn reason=area-check-failed`) the round runs as before. A value above `limits.max_fix_attempts` never triggers.

### Blocked work and human-only gates

A stage that cannot proceed sets `pipeline:blocked` and comments `Blocked by: <file>:<quoted line> (explicit|interpreted)`: `explicit` is a hard rule to fix, `interpreted` is the agent's judgment a human may overrule. Talos clears `pipeline:blocked` only right before a fix round, or when the owner answers a `qa-flaky` question `re-run` ([Criteria first](#criteria-first)); otherwise a human clears it on both the PR and the issue. After a `limits.tokens_per_issue` block, removing the label grants one more limit.

Only a person does these:

- Queue an issue (`pipeline:ready`). Talos never re-queues a blocked issue. To stop work, remove `pipeline:ready` before pickup, or close the issue. `pipeline:blocked` added after pickup stops that issue; while it has no open PR it also holds every new ready issue (`action=wait reason=owner`) until you clear it. Once it has a PR it is parked and holds nothing ([what counts toward the cap](#which-issues-enter-the-queue)).
- Clear a block, including `forbidden-files`, `closing-keyword`, `pr-body-checklist` and `siblings-capped`, and a `ci-failed` that needs a new commit.
- Merge, when `merge.auto: false`: the PR gets `pipeline:approved` and a hand-off comment; the next `sweep` closes the issue.
- Add `skip-qa`, which waives the approval labels only, never CI or the forbidden-files check.
- Answer a `pipeline:needs-owner` question (`next` answers `ask-owner`).
- Decide the design when `gate fix-round` answers `ask-owner reason=design-decision`: reply on the PR under the `Design decision needed` comment; the next `gate fix-round` continues from the reply. See [Retries and attempt counting](#retries-and-attempt-counting).

There is no switch that removes the CI gate: `gate merge` stops with `reason=ci-unverified` when `merge.required_checks` is empty (on `azure` the PR's blocking policy evaluations stand in, on `gitlab` the MR's head pipeline; see `pr-checks-required`).

#### A review-blocked PR is resumed

`talos.sh run --issue <N>` on a PR a run left `pipeline:blocked` reads the PR's comments and, when it finds a review finding, takes it to the developer fix round (the gate records the attempt and clears the label). With no finding the run ends `stop action=wait reason=blocked`. It needs `comments.enabled` and `comments.header`, and counts trusted authors only (`markers.verify_authors`, `markers.trusted_authors`).

- A finding is a line that starts one of these ways: `**<Stage>:** CHANGES` or `FINDINGS` (the sign-off templates and the adversarial comment); `**Blocked** —` (`blocked.md`, what the reviewer posts); the verdict inside the bold or as a heading (`**Review: changes needed**`, `## Security review: FINDINGS (1)`), where `changes needed` counts in any case; or the bare verdict line `CHANGES: <n>` / `FINDINGS: <n>` with `<n>` above 0. A verdict later in a line never counts.
- For each of reviewer, security and adversarial that role's newest stage comment is read. The first role in that order (reviewer, security, adversarial) whose comment holds a finding names the fix round, as in a draft review batch, so its attempt counts against that role's cap. The developer gets every such role's findings, in the same order. So a later note from another review role does not hide a finding, and a role's newer approval replaces its own.
- Only review comments posted after the newest stage comment of any other role (developer, QA, docs and so on) count: a finding a later stage already followed is not taken again.
- After an owner reply, the role the owner question names is taken instead, with its newest findings comment wherever it sits. The developer also gets every other review role's findings as selected above, then the owner's replies.
- Each comment body handed over sits between `BEGIN_DATA_<token>` and `END_DATA_<token>` lines with a random token the text cannot contain, and so does every prompt's whole prior stage summary, so a comment cannot imitate a `<role> findings:` label or prompt text.

An untargeted `next` does not resume a blocked PR: it passes it over ([Which issues enter the queue](#which-issues-enter-the-queue)). Run `--issue <N>` to resume it.

## Install and setup

### Prerequisites

Required: `bash`, `git`, `python3`. Optional: `curl` (notifications, token transport), `npm` (fetching the [TanStack Oracles skills](#install) at install), `nak` (Buzz), `gh` with the `project` scope for a Projects v2 board.

| `vcs.provider` | Tool and auth |
|----------------|---------------|
| `github` (default) | `gh` (`gh auth login`), else `GITHUB_TOKEN` / `GH_TOKEN` over `curl` (`vcs.token_env` renames it) |
| `github-api` | the same client pinned to the `curl` token transport |
| `gitlab` | `glab auth login` |
| `azure` | `az login` and `az extension add --name azure-devops` |
| `file` | none; `plan.md` checklist items are the work items |

### Install

**Claude Code plugin** (once per machine; also installs the `agent-skills` plugin as a dependency):

```
/plugin marketplace add benmarte/talos
/plugin install talos@talos
```

**Global install** (any harness; update by `git pull` and re-running it):

```bash
git clone https://github.com/benmarte/talos
bash talos/install.sh --global [--harness <list>] [--no-overwrite] [--keep-marketplace | --local-plugin] [--no-oracles]
bash talos/install.sh [repo-path] [--harness <list>] [--no-agents-md] [--import-agents-md] [--no-agent-skills] [--no-oracles] [--force]
```

| Flag | Effect |
|------|--------|
| `--global` | install to `${TALOS_HOME:-~/.talos}` |
| `--harness <list>`, `--harness=<list>` | installer glue, comma-separated: `claude codex gemini antigravity pi cursor opencode generic`. Another `[a-z0-9-]+` name becomes `generic`; an empty item, bad characters or a missing value exit 1. It does not set `agents.runner` |
| `--local-plugin` | `--global` only: register the checkout itself as the `talos` marketplace, replacing a GitHub-registered one ([Developing Talos](#developing-talos)). Without `--global` it is ignored, with one notice line |
| `--no-overwrite`, `--force` | skip existing files (global default is overwrite) / overwrite them (per-repo; never `talos.pipeline.json`) |
| `--no-agent-skills` | install or update no agent-skills: per-repo, nothing is copied into `<repo>/.claude/skills`; global, `claude plugin update agent-skills@talos` is not run (the talos plugin still brings its agent-skills dependency) |
| `--no-oracles` | either mode: fetch, copy and point at no [TanStack Oracles](https://github.com/TanStack/oracles) skills; prints `oracles: skipped (--no-oracles)` |
| `--no-agents-md`, `--import-agents-md` | per-repo: write no `AGENTS.md` block / append `@AGENTS.md` to an existing `CLAUDE.md` and `GEMINI.md` (never creates them) |
| `--no-statusline`, `--statusline-undo` | global: skip the status-line step for every harness / restore the original Claude `statusLine` exactly and remove the chain wrapper (implies `--global`; [The status line](#the-status-line)) |
| `--no-legacy-aliases` | accepted and ignored: no alias is installed since #553, so an old command line still runs |
| `--with-browser` | either mode: also pre-install Chromium (about 150 MB) for the `@playwright/mcp` version that `templates/mcp/playwright.json` pins, for repos with `qa.browser: playwright` ([Browser and unverifiable criteria](#browser-and-unverifiable-criteria)). Off by default; needs `python3`, `npx` and network, and a failure is a notice |

**Claude adapter.** Writes `~/.claude/agents/<role>.md`, registers the `talos` plugin (`claude plugin marketplace add <checkout>`, `claude plugin install talos@talos`) and wires `statusLine` in `settings.json` to `talos-status.sh --line` (an existing statusLine is chained, not replaced: [The status line](#the-status-line)). With `--harness` it runs only if the list has `claude`; without it, when `CLAUDE_CONFIG_DIR` is set, `${CLAUDE_CONFIG_DIR:-~/.claude}` is a directory, or `claude` is on PATH. A skipped adapter leaves `~/.claude` alone. Without `claude plugin` it prints the two commands to run inside Claude Code. Re-run it after `git pull` to refresh `~/.talos` and the agents (each `--global` run writes `~/.talos/.install-manifest` and removes files under `scripts/`, `templates/` and `skills/<command>/refs/` that an earlier run installed and this one no longer ships; a file of your own is never deleted, #579); the plugin itself is a versioned copy Claude Code took at install or update time, not the checkout (#1295): after `claude plugin install talos@talos` succeeds, `--global` runs `claude plugin update talos@talos` to refresh that copy (never fatal: a failure prints a notice with that command), and open sessions need a restart (or `/reload-plugins`) to load it. A `talos` marketplace from another source is left alone; one pointing at another directory is repointed unless `--keep-marketplace` (or `--no-overwrite`) is given. A marketplace left alone stays the source of `/talos:*`: the success line names it and says edits in the checkout do not reach the plugin.

**agent-skills stays current.** Every `install.sh` install and re-install asks for the latest [agent-skills](https://github.com/addyosmani/agent-skills): a per-repo run fetches it into the repo, and a `--global` run updates the Claude plugin (without the Claude adapter, `--global` installs no agent-skills); `--no-agent-skills` opts out. With the Claude adapter, once `claude plugin install talos@talos` succeeds, `--global` runs `claude plugin update agent-skills@talos` (user scope); a failure prints a notice with that command and the install carries on. A per-repo install records the skills it vendored in `<repo>/.claude/skills/.agent-skills-manifest` and overwrites those on each re-install, without `--force`; in a repo vendored before the manifest existed (`AGENT-SKILLS-LICENSE` present), every skill with an upstream name counts as vendored, so one you wrote or edited under such a name is overwritten by the next re-install (commit or copy it first). Otherwise your own skill is kept: a `SKILL.md` the installer did not vendor is skipped (`skip (exists)`) unless `--force`, and so is a listed skill you replaced with a symlink. To keep your edits to a vendored skill, remove its line from the manifest. A skill upstream no longer ships stays on disk and is named in `agent-skills: no longer upstream: <name>`.

**TanStack Oracles skills.** Every `install.sh` install and re-install also fetches the latest [`@tanstack/oracles`](https://github.com/TanStack/oracles) (MIT; `npm pack @tanstack/oracles@latest`) and copies its `skills/` and `docs/` trees, with `VERSION` and the package `LICENSE`, to `<repo>/.claude/oracles/` (per repo) or `$TALOS_HOME/oracles/` (`--global`). That tree is Talos's copy of upstream content and is overwritten each time. For each upstream skill it writes a pointer `<skills-dir>/<name>/SKILL.md` with the upstream `name:` and `description:`; the skills dir is `<repo>/.claude/skills/`, or with `--global` the Claude config's `skills/` (without the Claude adapter, `--global` copies the tree and writes no pointers). The pointer's read order: `node_modules/@tanstack/oracles/skills/<name>/SKILL.md` when that file exists, since it matches the release the repo pins, otherwise the vendored copy. The pointers are recorded in `<skills-dir>/.oracles-manifest` and a listed one is rewritten on every re-install. A `SKILL.md` that is not listed is yours and is skipped (`skip (exists)`) unless you pass `--force` (also under `--global`); a symlink is never written through. A package that holds any symlink is refused (one `oracles: SKIPPED:` line) and nothing from it is copied. The installer never adds or upgrades `@tanstack/oracles` in a repo's `package.json`. `TALOS_ORACLES_SOURCE=<dir>` (a directory shaped like the extracted package: `package.json`, `skills/`, `docs/`, optional `LICENSE`) replaces the fetch, for offline mirrors. Without npm, or when the fetch fails, one `oracles: SKIPPED:` line names the cause and the install carries on. `--no-oracles` opts out.

The developer and reviewer use these skills only in a repo that depends on `@tanstack/oracles` (listed in a tracked `package.json`): the developer loads `oracles-design`, and `oracles-evaluate-review` in a fix round; the reviewer loads `oracles-review`. `oracles-explore` and `oracles-setup` are operator-run, not pipeline stages: proposed laws need a person's approval, so the pipeline never adopts Oracles in a repo or invents laws. Oracles needs `vitest`, `fast-check` and Node 20 or later.

**Pointer skills.** With `codex`, `pi`, `cursor` or `opencode` in `--harness`, `--global` writes thin pointers `~/.agents/skills/talos-<command>/SKILL.md` (`$TALOS_AGENTS_HOME` moves the root) to the `~/.talos` playbooks; a non-Talos file there is never overwritten.

**Skill precedence.** When the same skill name exists at more than one scope, exactly one wins and nothing is merged: a role/agent-scoped skill (`agents/<role>/skills/<name>/SKILL.md`, then `$TALOS_HOME/agents/<role>/skills/<name>/SKILL.md`) beats the repo's `skills/<name>/SKILL.md`, which beats the global `~/.talos/skills/<name>/SKILL.md` (`$TALOS_HOME`, default `~/.talos`, moves the role-install and global roots). Only a regular `SKILL.md` counts, never a symlink. `scripts/pipeline-skills.sh resolve <role> <name>` prints the winner as `skill=<name> scope=<role|repo|global> path=<path>` (exit 1 with nothing when no scope has it), and `list <role>` prints every distinct name once with its winner; `pipeline-agent.sh --resolve-skills <role>` is that list for a stage.

| Path | Content |
|------|---------|
| `~/.talos/{scripts,agents,templates,skills}` | scripts, nine role profiles (plus `~/.claude/agents/` with the adapter), templates, playbooks `skills/{pipeline,setup}/SKILL.md` with `refs/*.md` |
| `~/.talos/oracles/`, `<repo>/.claude/oracles/` | the vendored `@tanstack/oracles` skills and docs |
| `~/.talos/talos.pipeline.json`, `.env` | optional user-level config and secrets, never written by the installer ([Configuration](#configuration)) |
| `<repo>/talos.pipeline.json` | repo config; the installer never writes it (copy `talos.pipeline.json.example` or run the wizard) |
| `~/.talos/talos.pipeline.schema.json`, `<repo>/talos.pipeline.schema.json` | the JSON Schema for the config, copied by each install so your editor can autocomplete and validate it ([Editor schema](#editor-schema)) |
| `<repo>/AGENTS.md` | marker-fenced Talos block, the same for all harnesses. Commit it: untracked, it makes `assert-sync` abort on a dirty tree |

Overrides win over the install: `<repo>/.claude/agents/<role>.md`, then `<repo>/.agents/talos/agents/<role>.md` (adapter and pi paths only). Scripts resolve from `$TALOS_HOME`, `~/.talos`, `$CLAUDE_PLUGIN_ROOT`, `.claude/talos` (old vendored installs), then the source repo (each `/scripts`). Treat `TALOS_HOME` like `PATH`.

### Developing Talos

Public users update the plugin on tagged releases; the version in `plugin.json` stays until a release. If you work on Talos itself and want your machine to run the checkout, install with `bash install.sh --global --local-plugin`. It re-registers the `talos` marketplace from the checkout directory (removing a GitHub-registered one first) and installs `talos@talos`. Claude Code loads a versioned copy of the plugin taken at install or update time, not the checkout (#1295), so `/talos:*` follows the checkout when you re-run the installer: each `--global` run refreshes that copy (`claude plugin update talos@talos`) and open sessions need a restart (or `/reload-plugins`) to load it. That makes the branch you last installed from the live plugin content, skills and hooks, in every new Claude Code session on the machine: switch to a work-in-progress branch, re-run the installer, and every session runs it. It overrides `--keep-marketplace` and `--no-overwrite` for the marketplace step, and a second run with the checkout already registered only re-installs the plugin. If the removal fails, nothing is changed. If the removal succeeds and the add then fails, the plugin is not registered: the notice says the earlier registration is gone and prints the commands that put it back (`claude plugin marketplace add benmarte/talos`, then `claude plugin install talos@talos`).

Talos runs on bash 3.2 (macOS) and BSD tools, so `tests/test-bash3-lint.sh` runs `scripts/bash3-lint.sh` over `scripts/` and `tests/` and refuses GNU-only or bash 4+ constructs (`sed -i`, `grep -P`, `readlink -f`, `date -d`, `tac`, `declare -A`, `${var,,}`, `mapfile`, `&>>`). It prints `file:line: construct` per hit. A line that needs one anyway ends with `# bash3-ok: <reason>`; comment-only lines are skipped.

This repo's CI runs on ubuntu only. `.github/workflows/tests.yml` splits the suite into 8 shards (`run-tests.sh --shard i/8 --timings`) on every event (pull request, push to `main`, merge-queue candidate `talos/queue/**`), and `test (ubuntu-latest)`, the one name in `merge.required_checks`, needs all of them, so a macOS shard there would hold every merge for its 830-1,380 s. macOS runs in the nightly canary (`.github/workflows/canary.yml`, job `macos`: the full suite as 6 shards on `macos-latest`, 30 min each), so macOS drift shows the next night, not on the push. The `count` job (a test file on the base that is missing here fails the run unless `tests/retired-tests.txt` names it) compares against the base as the run saw it: on `pull_request` the checkout is GitHub's merge commit, built from the base when the PR event fired, so the job checks out with `fetch-depth: 2` and runs `run-tests.sh --count-only --base-ref HEAD^1` (`HEAD^1` is that base commit); comparing against the current `origin/<base>` instead reported a test file another PR had just merged as missing. A PR that deletes a base test file still fails, because the merge commit lacks a file `HEAD^1` has. On push events (`main`, `talos/queue/**`) the job fetches the base branch and compares against `origin/<base>`. The canary's `base-currency` job runs only `run-tests.sh --count-only --base-ref origin/main`, which still exercises the base-ref resolution, the base-currency warning and the count check; the push to `main` already ran the full suite. `templates/ci/github-tests.yml` differs on purpose: a target repo has no canary and its `test` matrix jobs are independent, so it keeps macOS on push to the base branch without delaying `test (ubuntu-latest)`.

Both files group runs per PR (`concurrency.group` = event name, PR number or SHA, then `-draft` or `-ready` from the payload's `draft` flag) with `cancel-in-progress` on `pull_request` only. The draft suffix closes a race: a branch pushed as a draft and marked ready seconds later starts a `synchronize` run whose payload still says `draft: true` (every job skipped) and a `ready_for_review` run; without the suffix they shared a group and the skipped run could cancel the real one, leaving the PR with no CI and `pr-checks-required` waiting on `test (ubuntu-latest)` until its budget ran out. A newer ready push still cancels an older ready run. `tests/test-ci-concurrency-draft-race.sh` guards both files. A repo that installed the template before this change should copy the new `concurrency` group in.

Every `uses: <owner>/<repo>@<ref>` in `.github/workflows/*.yml` and `templates/ci/*.yml` is pinned to the full 40-character commit SHA of the release in use, with the tag in a trailing comment (`actions/checkout@<sha> # v4.4.0`), so a moved tag cannot change what code runs. Local `./` actions and `docker://` refs are not pinned. To update a pin, resolve the new tag's commit (`git ls-remote --tags https://github.com/actions/checkout`) and change the SHA and the comment together. `tests/test-workflow-actions-pinned.sh` fails on any unpinned ref and names its file and line. A repo that installed the template before this change should re-copy it to get the pinned `checkout`.

On a pull request, the shard step runs `run-tests.sh --no-cache --quiet --timings --changed HEAD^1 --shard i/8` instead of the full suite: the PR checkout is the merge commit, so `HEAD^1` is the base, and the checkout fetches depth 2 so it resolves. Push events (`main`, `talos/queue/**`) keep the full suite. This is safe in this repo because nothing merges without a full run: `merge.queue: talos` runs the whole suite on every queue candidate and every push to `main` runs it again, so a test a PR run missed fails at the candidate and the queue ejects the PR. `templates/ci/github-tests.yml` keeps the full suite on PRs, since a target repo may have no merge queue behind a partial run. `--for` / `--changed` select by convention (the rule table is the header of `tests/run-tests.sh`). A Markdown path (`*.md` anywhere, so `docs/**` and `CHANGELOG.md` too, except `agents/*.md`) selects the test files whose contents name that repo-relative path, for example `docs/reference.md`; when no test names it, that path selects nothing and never forces the full suite. `hooks/**` and `install.sh` are fail-safe paths and run the full suite, like `.github/**`. A shard whose slice of the selection is empty prints `no tests in this shard` and exits 0, so a small selection over 8 shards is not red.

The workflow files are linted with [actionlint](https://github.com/rhysd/actionlint), because GitHub refuses to start a workflow with a syntax error (0 jobs; the required check never appears, so QA only sees a timeout, as when an unquoted `: ` in a step `name:` broke `tests.yml`) and no other step validates them: Talos config is JSON only, so the PyYAML-optional checks in `tests/test-ci-tests-workflow.sh` and `tests/test-canary.sh` are skipped in CI, and PyYAML is not reinstalled for it. The `workflow-lint` job in `.github/workflows/tests.yml` downloads a pinned actionlint release (`ACTIONLINT_VERSION`, never `latest`), checks the tarball against the release's checksums file with `sha256sum -c`, and runs `actionlint -ignore 'SC2016' .github/workflows/*.yml templates/ci/*.yml`. Any syntax or expression error fails it; shellcheck findings are ignored only for the SC codes in use (`-ignore`, currently SC2016, which `timings.yml` uses on purpose). `test (ubuntu-latest)` needs `workflow-lint`, so a lint failure fails the one required check and its name does not change. `tests/test-workflow-lint.sh` runs the same lint when `actionlint` is on `PATH`, so a developer who has it installed catches the error before pushing; without it the test prints one `skip:` line, and with `CI` set it fails instead of skipping. To bump the version, change `ACTIONLINT_VERSION` in the job.

The shards balance on `tests/timings.txt`, which should hold the 4-vCPU ubuntu runners' own times, not a many-core Mac's. `bash tests/update-timings.sh --from-ci [<run-id>]` reads the shard logs of a `tests` workflow run (`gh run view <id> --log`; default: the latest successful push run on `main`), strips GitHub's per-line `job<TAB>step<TAB>timestamp ` prefix, merges the shards' `TIMINGS` blocks and rewrites `tests/timings.txt` (one line per `tests/test-*.sh`, sorted by name; a file in no block keeps its current weight). A run with no `TIMINGS` block, or a failed `gh` call, exits 2 and leaves the table unchanged. `--check` leaves `tests/timings.txt` alone, writes the refit to `tests/timings.txt.new`, prints each shard's summed weight (the current `--shard i/8` partition, weighted by the newly measured times; `--shards N` changes the count, default 8 as in `tests.yml`) and exits 1 when `(max - min) / mean` is over 0.15. `.github/workflows/timings.yml` runs `update-timings.sh --from-ci --check` every Monday and on `workflow_dispatch`, with `contents: read` and `actions: read` only; on drift it uploads `tests/timings.txt.new` as the `timings-refit` artifact, writes the shard sums to the job summary and fails. It opens no PR (a PR opened with the Actions token does not trigger CI, and the job would need write permissions): the owner commits the refit and sets `SHARD_WEIGHT_BOUND` in `tests/test-shard-weights.sh` to the new heaviest shard plus about 10%.

To go back to the GitHub release source:

```bash
claude plugin marketplace remove talos
claude plugin marketplace add benmarte/talos
claude plugin install talos@talos
```

### Upgrading from v0.25.0

v0.26.0 makes `talos.sh ui` the one served dashboard — a fleet view, per-project pages, and settings pages with profile cards and inheritance chips, started from the status line and keeping its URL across restarts (#1237, #1239, #1288, #1287). Config now layers per person and per role: a `projects` section in the user file (#1209), a role borrowing another profile's connection (#1214), and `agents.context_window` (#1225). A profile can take its model from a local gateway at stage start (#1216), the merge queue can precheck each cut before it is pushed (#1135), and `talos.sh run` gains lane-home claims and a retrying wait for running several lanes side by side (#1217). Re-run `bash install.sh --global` on every machine that runs Talos and restart the Claude Code sessions. Stage worktrees now live under `<repo>/.talos/worktrees/` instead of `.claude/worktrees/`; existing `.claude/worktrees/` leftovers are still reclaimed by `remove`/`sweep` and can be deleted once that directory is empty.

- **Behaviour changes (#1132, #1215, #1127).** The built-in runner now passes the role's effort as `--effort <level>`, so `agents.effort` and `agents.roles.<role>.effort` take effect where the effort was not passed before; an explicit `--effort` in `agents.runner_args` still wins. A profile's `roles` now merge role by role and key by key over the base `agents.roles` instead of replacing them whole, so a profile that sets one role key no longer drops a repo's committed entries. `roles.planner: true` no longer forces the LLM loop: `talos.sh run` dispatches the planner on a confirmed epic and creates its sub-issues itself, all or none.
- **Behaviour changes: quota waits and pages that moved (#1207, #1237).** When every model pool is out of quota and no other runner succeeds, `talos.sh run` now ends on a retryable wait (`stop action=wait reason=provider-quota retry_after_s=<s>`) with no `pipeline:blocked` label and no attempt, instead of a dispatch failure; the runner is recorded down until the reset the quota message names. The old `/projects` page and the `~/.talos/maps/index.html` fleet page are gone. `talos.sh map` now prints only `map=<path>` and `map --forget` only `forgot=<slug>`.
- **The served dashboard (#1237, #1239, #1238).** `talos.sh ui` is the dashboard: `/` is the fleet view — stat tiles, one card per registered project with a Running / Stale / Idle pill and a Needs-you column — and `/project/<slug>` and `/global` are the settings pages. A project's settings page opens with **What runs in this project**, then profile cards and a Stages table. A card for an inactive profile now prints the value that profile would run with, and such a field shows greyed with an inheritance chip naming the layer that decides it (#1288). Every render asks the loaders for one snapshot, so a page and a run in the same checkout cannot disagree (#1238).
- **The status line starts the dashboard; the URL survives restarts (#1287).** When no dashboard record passes the gate, the status line starts `talos.sh ui --no-open` in a checkout that carries its own `talos.pipeline.json` and links it on the next draw; one start at a time, and a checkout with only a global config is never adopted. The server saves the port and token it bound and reuses them next start, so a bookmark or a status-line link survives an idle exit; an explicit `--port N` wins over the saved port, and a port someone else has taken costs the URL's continuity. `dashboard.autostart` (bool, default `true`, on the settings page under Pipeline) set to `false` restores the old plain hint and no start; `TALOS_STATUSLINE_LINKS=0` still prints no link and starts nothing. Nothing runs in the background and the idle exit is unchanged.
- **Per-project overrides, per-role profiles, context window (#1209, #1214, #1225).** The user-level config gains a `projects` section keyed by the project map's `owner/repo` slug, a layer of its own: `default < global < repo < projects[slug] < env`. One person's choice for one repository — a local LLM profile, a path that only exists on their machine — now beats that repository's committed default and is never committed. `agents.roles.<role>.profile: "<other>"` lets one role borrow another profile's connection — runner, model and effort resolve from that profile's view — one hop only, and an unknown name or a cycle fails at config load. `agents.context_window` (int tokens, 1024–100000000, per-role `agents.roles.<role>.context_window`) exports the auto-compact window, so a stage pointed at a local gateway that advertises a huge context still compacts instead of overflowing.
- **Model selection from a local gateway (#1216).** With `agents.model_from` (a `/v1/models` URL) and a model of `auto` or none, the stage reads the list before any runner starts and runs on the first id, or the first one `agents.model_match` (a regex) matches. A failed read stops the stage with `reason=model-resolve-failed`, never another model. Only loopback hosts, or hosts in the user file's `agents.model_from_allow`, are accepted; the repo file's allow-list is ignored. A `MODEL_FROM_TOKEN` in `~/.talos/.env` is sent as a bearer token.
- **Merge queue precheck and verify teardown (#1135, #1229).** A new `merge.queue_precheck` (a repo-only shell command, unset by default) runs on each cut of `talos.sh queue run` before it is pushed; a failure ejects the PR that turned the cut red, found by a local bisection. A run over `merge.queue_precheck_timeout_s` (default 300) or a red base is a wait, never a pass. A new repo-only `verify.teardown` command list takes down an environment a killed verify left up, so the next run no longer stops `reason=environment` on it; `talos.sh run` runs it when QA ends on a verify timeout, before the stop and before any `pipeline:blocked` label.
- **New env overrides on existing keys (#1151, #1218).** `MAX_FIX_ATTEMPTS` (1 to 100; any other value is ignored) raises the `limits.max_fix_attempts` cap (default 3) for a run, so a PR at the cap can get one more round. `PIPELINE_BASE_BRANCH` (`base_branch`) and `PIPELINE_LABEL_FILTER` (`issues.label_filter`) let one repo config serve every lane with no second config file. Every verify, targeted and e2e command (and `verify.ready` / `verify.teardown`) now sees the resolved base branch as `TALOS_BASE_BRANCH`, so a diff-scoped verify no longer hard-codes `origin/main`.
- **Sprint-first picking (#1136).** `talos.sh state --summary` now lists the current sprint's open issues Talos cannot route and why, and `next --issue N` names the fix on its silent waits. `issues.prefer_current_sprint: true` (default off) puts the current sprint first in the pick order, and `board.iteration_field` picks the field. A new read verb `pipeline-vcs.sh list-sprint` backs it.
- **Native N-lane running (#1217, #1133, #1220).** `talos.sh run --lane auto|<dir>` claims a free marked lane home under `run.lanes_dir` and runs there, releasing the claim on every exit but the restart after a merge; with none free it answers `stop action=wait reason=no-free-lane`. `run --wait-retry` (or `run.on_wait: retry`, default `exit`) sleeps and asks `next` again on a terminal wait instead of exiting — `retry_after_s` when given, else 60 s doubling to 15 min — and `run --stop` still ends it. Untargeted `talos.sh next` now passes over PRs another run has leased and takes the next PR or a ready issue while the leases are below `issues.max_parallel` (#1133), and a fix round whose PR branch is still checked out in another worktree is freed or stopped cleanly instead of sending the developer there (#1220).

### Upgrading from v0.24.0

v0.25.0 lets two operators share one merge queue, cancels a dropped queue candidate's CI runs, and makes `run --stop` reach a run that is waiting on CI (#1140, #1138, #1134, #1139). Re-run `bash install.sh --global` on every machine that runs Talos and restart the Claude Code sessions.

- **One queue pass across machines (`merge.queue_lock: remote`, #1140).** When two operators run Talos against the same base branch, each machine's queue used to stale the other's candidate on every merge, restarting its CI. With `merge.queue_lock: remote` (default `local`, unchanged behaviour) `queue run` also holds a compare-and-swap lock ref on origin, `refs/talos/queue-lock/<base>`: one pass at a time across machines, a busy answer naming the holder and `retry_after_s`, a 600 s lease (`merge.queue_lock_ttl_s`) renewed at every poll and reclaimed by exactly one machine when it expires, nothing merged by a pass that lost it (`wait reason=queue-lock-lost`), and no drain, so the other machine gets its turn. Every machine needs v0.25.0: an older install ignores the key and keeps its local lock. Set `markers.trusted_authors` to both operators to let one pass batch both operators' PRs.
- **A dropped candidate's runs are cancelled (#1138).** A stale, bisected, ejected or timed-out candidate's workflow runs are cancelled by sha (`pipeline-vcs.sh cancel-ref-runs`, GitHub), so they stop holding the runners the next candidate needs.
- **`run --stop` reaches a waiting run (#1134), and `run --stop --now` ends one at once (#1139).** The request is now honoured within one poll of the CI wait before QA and of a merge-queue candidate wait. `run --stop --now` ends this checkout's run immediately: each run leads its own process group, and the stop signals that group only after checking the pid is this repo's run, then releases its leases and logs `run_end reason=aborted`. The pipeline skill's new hard rule 9 forbids `kill`, `pkill` and `killall` of Talos, claude or pi processes.

### Upgrading from v0.23.1

v0.24.0 makes visual checks optional, fixes three threat-stage and PM-spec faults (#1095, #1088, #1089, #1090), and adds the reliability fixes below. Re-run `bash install.sh --global` and restart the Claude Code sessions that drive Talos. The Buzz plugin is unchanged.

- **A prose criterion QA cannot check no longer fails the PR.** `qa.unverifiable` (repo-only) defaults to `note`: a `(prose: ...)` criterion QA has no harness, tool or permission for is reported as `AC<n> prose unverified (<why>)` under **Needs a human**, and a PR whose test criteria pass gets `qa:pass`. A failing test criterion or a code defect is still a FAIL. Set `qa.unverifiable: fail` to keep the old verdict.
- **Optional browser for QA and the developer.** `qa.browser: playwright` (default `off`) gives the claude runner's `qa` and `developer` stages a pinned headless Playwright MCP server (`templates/mcp/playwright.json`, screenshots in `.talos/qa-shots`). A repo whose own `.mcp.json` defines `playwright` keeps its server. `install.sh --with-browser` pre-installs Chromium (about 150 MB, off by default). The browser refuses `file:` URLs, so QA checks a page served by the repo's dev server.
- **`verify.ci_covers: false`** (repo-only, default `true`) says some `verify.commands` do not run in CI. With `merge.required_checks` set, the developer then runs the full `verify` list once before the final commit, QA keeps its targeted run, and `talos.sh env` warns `required-checks-skip-verify`. `env` also prints `QA_BROWSER` and `QA_UNVERIFIABLE`.
- **The threat stage sends only its findings.** It pipes its `## Threat model` section to the new `pipeline-vcs.sh post-threat-model <n> --body-file -`, and Talos posts the latest PM spec, unchanged, above it. It runs once per spec: when its run leaves no `## Threat model`, `next` stops `reason=threat-unresolved issue=<n>` instead of dispatching it again (before, it could loop without end). See [the stop table](#a-run-stops) for what to do.
- **Long specs post in parts.** A headless `claude -p` session refuses a Bash command over about 9 KB (`Parser aborted`), so the PM builds a spec over about 6 KB with the new `pipeline-vcs.sh draft-append <name> --body-file -` (files in the git-ignored `.talos/drafts/`) and posts it with `--body-file <path>`.
- `agents/pm.md` adds one rule: a criterion's test never runs other test files or the whole suite.
- **Checkpoints keep files that were there before the stage.** QA screenshots, local notes and other untracked files present when a stage starts are left unstaged and named on stderr instead of being committed and pushed (#1116). A provider failover now checkpoints only the `developer` and `docs` roles.
- **Monorepo subfolders keep the project config.** A pipeline verb run from a subfolder reads the git toplevel's `talos.pipeline.json` when the current folder has none, so `create-pr` still targets `base_branch` (#1110).
- **Other fixes.** Under `talos.sh run` the developer brief names the driver's checkout and a dirty checkout is warned (`warn reason=checkout-dirty`, #1111); a second, different QA FAIL on an unchanged head reaches the PR (#1109); a stale lock-reclaim gate is cleared safely (#1105); CRLF specs count as threat-modelled (#1099); Azure DevOps comment headings survive the round trip (#1101); the map's activity feed keeps ` UTC` on stamps from an earlier day (#1120).

### Upgrading from v0.23.0

v0.23.1 is a patch with one fix: agent-skills now stays current (#1092). Re-run `bash install.sh --global` and restart the Claude Code sessions that drive Talos. The Buzz plugin is unchanged.

- Before this patch, both install paths took upstream's agent-skills on the first install and never refreshed it. Now `install.sh --global` runs `claude plugin update agent-skills@talos` after it installs the talos plugin. A failed update prints a notice with the command to run yourself, and the install still succeeds.
- A per-repo re-install (`install.sh <repo>`) overwrites the skills it vendored into `<repo>/.claude/skills/` with upstream's current copies, without `--force`. It records them in `.claude/skills/.agent-skills-manifest`, which you should commit with the skills. A repo vendored by an earlier version is recognised by its `AGENT-SKILLS-LICENSE` file, and there every skill with an upstream name counts as vendored: if you edited one of those, commit or copy it before you re-install. Otherwise a skill you wrote yourself, or a symlink, is never overwritten, and a skill upstream dropped is left in place and named.
- `--no-agent-skills` opts out of both.

### Upgrading from v0.22.2

v0.23.0 adds Talos's own merge queue and fixes many routing, CI-wait and lock faults. Re-run `bash install.sh --global` and restart the Claude Code sessions that drive Talos. The Buzz plugin is unchanged, so it does not need to be loaded again.

Check these before your next run:

- **Only assigned issues are picked up.** With `issues.claim` on (the default), `next` and `run` act only on issues assigned to the operator and no longer claim an unassigned one. `state --summary` lists those as `unassigned: #N`. Assign the issue, or run `talos.sh claim N`, before Talos picks it up. `issues.claim: false` restores the old behaviour. `sweep` is scoped the same way (#1075).
- **A behind PR is synced before it merges.** Under `merge.queue: off`, the new `merge.require_current_base` (default `true`) makes the merge gate sync a PR that is behind its base, then merge only once its CI is green at the new head. Set it to `false` to keep merging PRs that are behind.
- **The CI template is pinned.** Every `uses:` in `templates/ci/github-tests.yml` is pinned to a commit SHA, and its concurrency group now ends in `-draft` or `-ready`. Re-copy the template if your repo uses it.
- **Long-running loops need a lease holder.** An LLM loop that runs `talos.sh next` and keeps a stage running in the background should export `TALOS_LEASE_PID` (a pid that stays alive while the stage runs). Otherwise `next` warns `reason=lease-holder-unset` and the lease can be reclaimed (#1076). The `run` driver needs nothing.

New: the merge queue ([Merge queue](#merge-queue)). It is off by default (`merge.queue: off`).

- `merge.queue: talos` batches reviewed PRs into a `talos/queue/<base>-<epoch>` candidate. CI runs once on the candidate, and when it is green each PR merges at its reviewed head. A red candidate re-runs its failed checks (`merge.queue_retry`, default 1), then is bisected, and the PR that breaks it is ejected to a fix round. Your CI must run the required checks on a push to `talos/queue/**`.
- `merge.queue_ci: candidate` lets a reviewed PR join a batch without its own CI run. The PR stays a draft until the queue merges it, and the candidate's run is its only CI gate. It needs `pr.draft`, `roles.qa`, and either an unprotected base or one whose required checks admins may bypass (`base-protection` answers `checks-bypass`) (#1081).
- `merge.queue_solo_labels` and `merge.queue_solo_paths` keep PRs such as migrations out of shared batches (#1082). `merge.generated_paths` and `merge.generate_command` regenerate a conflicting generated file instead of sending the PR to a developer (#1083).
- `merge.queue: github` enqueues in GitHub's native merge queue where the plan offers one.
- Other queue keys: `merge.queue_batch` (default 3) and `merge.queue_timeout_s` (default 3600; raise it when a full CI run takes longer).

Other changes: a GitHub rate limit is now a `wait reason=rate-limited`, not a failure. Routing makes far fewer API calls. `run` waits for CI in code before QA, and a QA `ci-pending` verdict is a wait. `pipeline-lock.sh` claims with an exclusive file create, because `mkdir` is not atomic on Ubuntu 26.04. `merge-pr --sha` refuses to merge a head that moved after the gate. `rerun-ci` re-runs only each workflow's newest run (#1077). Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Upgrading from v0.22.1

v0.22.2 is a patch with three fixes. Re-run `bash install.sh --global`. The Buzz plugin is unchanged, so it does not need to be loaded again.

- `view-issue --spec` and `--since-stage` hand the issue and comment JSON to python on stdin (#920, #921, contributed by @rizqcon). On Linux, an issue whose comments passed 128 KiB failed with "Argument list too long", and the run stopped as `state-unavailable`. What they return is unchanged.
- `pipeline-lock.sh` no longer moves a live lock while it reclaims a dead holder's lock (#923). A third process could get in beside the holder, which is the lost update `tests/test-lock.sh` kept showing after #871. Reclaimers now take a `<lockdir>.reclaim` gate. A gate left by a reclaimer that crashed is cleared after a minute.
- The status line's links read `dashboard ↗` (was `map`) and `board ↗` (was `board`), so they look clickable (#922). Their targets are unchanged.

Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Upgrading from v0.22.0

v0.22.1 fixes links on the Buzz plugin's Talos page (#917). Re-run `bash install.sh --global`, then load `~/.talos/buzz-plugin` again in Buzz (Settings → Plugins → Manage plugins → Load from folder).

- The needs-you rows and every issue and PR link in a map now open in your browser. They go through a new `talos-buzz.sh open-url <slug> <url>` verb, which opens a URL only if Talos drew it for that project.
- The map's jump links (Needs you, Queue, In flight) scroll the map instead of trying to open a window.
- The map frame is now `sandbox="allow-same-origin"`: no popups and no scripts.

Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Upgrading from v0.21

This section is for people already on v0.21. Re-run `bash install.sh --global` first. That refreshes `~/.talos` and writes the new Buzz plugin folder. Then read these.

- **Buzz plugin (#902, #910).** `install.sh --global` now writes `~/.talos/buzz-plugin/`. To use it in [Buzz](https://github.com/block/buzz-app), open Settings → Plugins → Manage plugins → Load from folder and pick that folder.
  - The page shows every project as a card: what needs you, what is running, and when the provider was last read.
  - Click a card to see that project's map.
  - A badge on the sidebar row counts the items that need you.
  - After each later upgrade, load the folder again.
  - See [Buzz plugin](#buzz-plugin).
- **Run `talos.sh map` once in each repo (#903).** Registry entries in `maps/index.json` now carry `provider`, `root`, `config`, `tiles`, the first 3 `needs` rows, `run` and `state_read`. An entry gets these keys at its next render. Until then the Buzz plugin shows that project's last map, but can't redraw or refresh it.
  - For a repo that needs its own `PIPELINE_CONFIG`, set it for that one render.
  - Every write to the registry now takes a lock.
  - An embedder can force the map's theme with `data-theme`.
- **`scripts/talos-buzz.sh` and `talos.sh map --forget <slug>` (#904).**
  - `talos-buzz.sh <redraw|refresh|forget|open|open-url> <slug>` is the narrow entry point the plugin spawns. It runs only those five verbs, only for a slug in the registry.
  - `map --forget` removes a project from the registry and leaves its files alone.
- **Drawing a map no longer needs a runner CLI on `PATH` (#907).** `talos.sh map` (plain, `--refresh` and `--forget`) and `talos-buzz.sh` used to exit 4 `reason=profile-unusable` when `claude` wasn't on `PATH`. A GUI app or a cron job can now redraw a map. `run`, `prompt` and `next` still refuse a runner they can't find.
- **Token use of hand-driven sessions (#911).** A coordinator session that dispatches `talos:*` stage agents as Claude Code subagents now records their tokens, so the map, `cost` and the status line stop reading 0 for such a repository.
  - The plugin's new `SubagentStop` hook writes one `usage` event when a Talos stage subagent finishes. Update the plugin (`claude plugin update talos@talos`) and restart the session to get it. `TALOS_USAGE_HOOK=0` turns it off.
  - For past work, run `pipeline-events.sh import-usage --projects-dir <claude config>/projects/<project> --dry-run`, check the counts, then run it again without `--dry-run`. It never imports a subagent twice.
  - A token figure no event recorded now shows `—` / "not recorded" instead of 0, and the registry's `tiles.tokens_7d` is `null`.
  - See [Hooks, events, spend and the status line](#hooks-events-spend-and-the-status-line).
- **README: Project map and Buzz plugin sections.** They cover opening the map from the status line's `map` link, `talos.sh map`, and installing the plugin, with screenshots.

Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Upgrading from v0.20

For people already on v0.20. Re-run `bash install.sh --global` first (it refreshes `~/.talos`, the role profiles and the plugin registration, and with them the new map page), then read these.

- **`talos.sh map --refresh` reads the live provider (#889).** It does one collect, the PRs merged in the last 7 days (the new `pipeline-vcs.sh list-merged-prs [--since]` on github, github-api, gitlab and azure) and one title list only when a listed issue has no cached title, then renders the page. Use it when work was driven from another environment or checkout, so the page shows its real merges as "merged elsewhere" rows and no stale In flight rows. A plain `talos.sh map` stays offline. See [Project map](#project-map).
- **The status line ends with clickable links (#883).** `map` opens the project map page and `board` opens your board, as OSC 8 links built offline. The new optional `board.url` key sets the board link; on Azure DevOps and GitLab it is derived from config when unset. `TALOS_STATUSLINE_LINKS=0` turns the links off. See [The status line](#the-status-line).
- **The status line has an idle form (#883).** In a repo with a Talos config and no active issue it prints `talos idle` plus the links, where it printed nothing before. See [The status line](#the-status-line).
- **`board.stage_label` is opt-in, default off (#873).** When set, one display-only `talos:stage:<role>` label is put on the issue at each stage start and removed when a merge closes the issue, so a board card shows the stage. `bootstrap-labels.sh` creates the labels, no routing reads them, and a failed write is a warning.
- **Hand-driven runs log their stages (#897).** Outside a stage session and outside `talos.sh run`, `post-approval`, `draft-pr`, `ready-pr` and the merge notice write the stage, PR-opened and merged events, tagged `"source": "hand"`. The map, status line and spend views are no longer empty for a repository driven by hand. See [Project map](#project-map).
- **`pipeline-criteria.sh spec-check -` reads the spec from stdin (#892).** `/dev/stdin` and a named pipe work too, and an empty stdin is a usage error. The PM profile checks its draft through a heredoc instead of a file.
- **Re-run `install.sh --global` to get the new map (#875, #877, #878, #881, #886, #887, #888, #894).** The dashboard layout, the per-lane run record and Lanes panel, `stalled since <date>` for an old open stage, and the map writes from a skill-driven run all ship with the install, so a `~/.talos` from v0.20 keeps the old map until you do. See [Project map](#project-map).

Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Upgrading from v0.19

For people already on v0.19. Re-run `bash install.sh --global` first (it refreshes `~/.talos`, the role profiles and the plugin registration), then read these.

- **CI runs beside QA by default (`ci.parallel_with_qa`, #836).** The key defaults to `true`, but it takes effect only when `pr.draft` resolves true, `roles.qa` is on, `merge.required_checks` is non-empty and `pr.ready_gate` is `off`. A repo with no `merge.required_checks` sees no change. When it is on, `talos.sh run` calls `ready-pr` and dispatches QA at once, with no CI wait. QA does its targeted checks and makes one `pr-checks-required --wait` right before `post-approval`, and its verdict carries a `CI per-job results` table. `post-approval <pr> qa` is refused (exit 1) unless every required check is green at the PR head, and `check-approval-sha <n> --require-ci` reads the same state. A QA or CI failure still runs `draft-pr` before the fix push. `ci.known_flakes` (repo file) lists check names that get one automatic `rerun-ci`. Check the effective value with `talos.sh env` (`CI_PARALLEL`) or `pipeline-draft-check.sh ci-parallel`. Set `ci.parallel_with_qa: false` for the v0.19 order. See [Draft PRs](#draft-prs).
- **QA runs less on the local machine (#859, #866, #808, #778).** With `merge.required_checks` non-empty and Talos's own `tests/run-tests.sh` present, the QA prompt carries a `Targeted run skipped:` line: QA runs no `tests/run-tests.sh` command of any form and writes `targeted run skipped: CI is the full run (merge.required_checks)`. Otherwise QA passes `--budget-s` (`min(verify.timeout_ms, 600000)/1000 - 60`), and a selection over it is reported as skipped (`run-tests.sh` exit 6) instead of timing out the stage. A QA stage that calls `pipeline-verify.sh` with no `-- <cmd>` now exits 2; `--all` runs the whole `verify` list on purpose. See [Verify once, QA trusts CI](#verify-once-qa-trusts-ci).
- **A spec comment counts only from a trusted author (#847).** `view-issue --spec` and `--since-stage` (github, github-api, gitlab, azure) read a `**PM spec:**` comment, and for the delta an `**Agent:**` comment, only from the authenticated user or a login in `markers.trusted_authors`, the set `read-attempt` uses. A comment from anyone else is ignored. If your specs are posted by another login than the one Talos runs as, add it to `markers.trusted_authors`. Where the login lookup is refused (a GitHub Actions `GITHUB_TOKEN` or App token) and the list is empty, no spec comment counts. `markers.verify_authors: false` (repo file) keeps the old behaviour.
- **A stage cannot change the pipeline config (#754).** Every claude role is denied Edit and Write on the resolved config files, and `pipeline-agent.sh` checksums them around any runner. A changed, created or removed file ends the stage with exit 78, which `talos.sh run` reports as `stop reason=config-mutated role=<role> file=<path>` (the agent's line also carries `digests=<before>-><after>`, each part `<state>:<first 8 hex>` or `none`, which the stop event drops). A user-level read that cannot be taken is retried and never ends the stage as a mutation by itself: from a readable one it prints `pipeline-agent: note reason=config-digest-unreadable role=<role> file=<path> digests=<before>-><after>` and the stage keeps its result (#1348). Nothing is recorded and the file is not restored: review the change, then re-run. The new `docs.paths` key names the paths `docs-gate` looks at (default `README.md`, `docs/*`, `scripts/pipeline-defaults.sh`, as before); a `.claude/` path in it needs `agents.claude_permission_mode: auto` for the docs role ([Claude permissions on headless stages](#claude-permissions-on-headless-stages)).
- **More specs stop before the build (#756, #773, #813).** After the first-round developer opens the PR, `talos.sh run` calls `pipeline-criteria.sh red-check` once. A `(test)` or `(same)` criterion of the wrong kind is re-posted as a revised `**PM spec:**` and the run goes on. An `AC<n>` id an earlier issue's `Tests:` file already labels is no finding at all (#1303); only an id this branch adds or changes in two or more `Tests:` files ends `stop reason=spec-unusable detail=id-collision`. `spec-usable`, and so `qa-run`, refuses a `(test)` or `(same)` criterion about the test suite or the diff (test names or count, removed tests, `git diff`, lint clean) with `BLOCKED spec`; the PM marks such a criterion `(prose: ...)`. See [Criteria first](#criteria-first).
- **Merge gate and driver (#774, #850, #848, #862).** `gate merge` answers `wait reason=closing-keyword-unverified` (no label, no comment, retried next run) when the closing-keyword check could not look, on every provider, instead of merging. A `redispatch reason=merge-conflict` now runs the developer merge-base round inside `talos.sh run`; a round that pushes nothing blocks the PR and the issue. `check-approval-sha <pr> --require-roles` is an opt-in last gate for a merge script: an absent approval label exits 1 and names `missing role=<role>`. Merging the base no longer stales an approval when it only appended a sibling PR's line to a shared file the PR also changed (`tests/timings.txt`, `CHANGELOG.md`); any other change, a conflict or a git failure still stales it. `pipeline-mergebase.sh` also resolves `tests/timings.txt` and the generated config table of `docs/reference.md` mechanically, next to `merge.union_paths`.
- **`post-merge` closes an issue only when the merged PR closes it (#822).** A PR that says "Part of #N" leaves the issue open with a `PR #<pr> merged (part of #<n>)` comment and moves its board status to `In progress`. A PR whose body cannot be read closes nothing and warns `closing-unverified`. Put a closing keyword (`Closes #N`) in the PR that should end the issue. See [Closing the issue after a merge](#closing-the-issue-after-a-merge).
- **Review findings are tagged and a re-review is a delta (#785, #791).** Each finding is `Important`, `Nit` or `Pre-existing`. Only `Important` ones block. `talos.sh done` files the `Pre-existing` lines of a review as one follow-up issue on your tracker. A line that says there is nothing (`PRE-EXISTING: none`, `n/a`, `-`, any case, an optional trailing period) is not a finding and files no issue. There is at most one open follow-up issue per PR and role (title `Pre-existing findings from <role> review of PR #<pr>`): a later review of the same PR by the same role comments on it with the bullets it does not hold yet (compared after normalising whitespace and case), or does nothing when there are none; a failed lookup files nothing and warns `followup-lookup-failed`. On a fix round the reviewer and security stages see only the commits since their last comment, and fall back to the whole diff when that sha is missing. The developer's PR body gains `Testing` and `How to revert` sections, and the reviewer raises a finding when `How to revert` does not match the diff.
- **`REVIEW.md` and `VERIFY.md` are read when present (#789).** `review.guide` and `verify.guide` default to those names. A file at the root of the base branch is added to the reviewer, security and adversarial prompts (REVIEW.md) and the QA prompt (VERIFY.md) as repo guidance, cut at 8192 bytes. Set a key to `""` to turn it off. A change to either file now stales approvals; the `*.md` waiver no longer covers them ([Approvals bound to the head SHA](#approvals-bound-to-the-head-sha)).
- **PRs get the account user as assignee (#775).** With `issues.assignee` at its default `self`, a PR or MR that Talos opens, or resumes for a fix round, gets that user added next to any existing assignee (`assign-pr`; Azure DevOps pull requests have no assignee). `issues.assignee: none` switches it off.
- **Azure DevOps (#732, #764, #762, #784).** A board move takes the work-item State from the team board's column named like the status; an explicit `board.azure_states.<status>` still wins, and the table defaults apply when the board cannot be read. New warnings: `board-states-collide`, `board-column-unresolved`, `board-columns-unavailable`, `board-team-unmatched`. `verify.ci_requeue_stuck` (default `true`) requeues a queued Build policy evaluation with no build once, then `pr-checks-required` reports it `stuck`. `edit-pr-body` refuses a body over 4000 characters instead of truncating it. `label-issue` and `close-issue` print nothing on stdout on success. See [Azure DevOps](#azure-devops).
- **Opt-in, default off.** `roles.required_when.<role>` ([Risk-based review](#risk-based-review-rolesrequired_when)), `roles.fix_on_first_findings`, `pipeline.risk_areas` ([Threat model before the build](#threat-model-before-the-build)), `verify.dev_tests`, `verify.walk.*`, `verify.ready` (a failing command ends `stop reason=environment`), `verify.e2e_artifacts.*` (QA evidence now goes to the `talos-evidence` branch on every provider, see [Evidence storage](#evidence-storage); `talos.sh evidence prune` clears it), `developer.checklist` and `ci.known_flakes`. A config without them behaves as in v0.19.

Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Upgrading from v0.18

For people already on v0.18. Re-run `bash install.sh --global` first (it refreshes `~/.talos`, the role profiles and the plugin registration), then read these.

- **Config is JSON only (#526, #553).** A `talos.pipeline.yml` or `.yaml` beside the json stops every config read with `reason=config-shadowed`. A YAML file with no json beside it stops with `reason=config-legacy-file`. A `PIPELINE_CONFIG` that points at a missing file stops with `reason=config-pointer-missing` (#541). The `.claude-pipeline.*` and `pipeline.*` names are no longer read, and `pipeline-config.sh --convert` is gone. Convert YAML to `talos.pipeline.json` by hand and delete the YAML. Check the result with `bash ~/.talos/scripts/pipeline-config.sh --show`.
- **Removed keys, files and flags (#553, #555, #550).** Gone: the `evidence.*` keys and evidence capture, `merge.delete_branch`, `release_branch`, `roles.changelog_fragments` with `docs/CHANGELOG.d` and `scripts/pipeline-changelog.sh`, the `status.*` keys and `TALOS_STATUS.md`, and `talos.sh done --action-id` (it now ends `stop reason=usage`). A removed key in your config only prints an unknown-key warning. Delete it. The developer now writes its `CHANGELOG.md` line directly, and `merge.union_paths` resolves concurrent edits. The old user guide is merged into `docs/reference.md`.
- **Only `/talos:pipeline` and `/talos:setup` exist (#335, #553).** The `/pipeline` and `/pipeline-setup` aliases are removed. `install.sh --global` deletes the old copies under `~/.claude/skills`, but only when Talos wrote them. `--no-legacy-aliases` is still accepted and does nothing.
- **`install.sh --global` now does more (#335, #550, #579, #587).** It registers this checkout as the `talos` Claude Code plugin (`claude plugin marketplace add`, `claude plugin install talos@talos`). An existing `talos` marketplace from another source is left alone, and `--keep-marketplace` keeps one that points at another directory. It wires the Claude Code `statusLine` to `talos-status.sh --line`, chaining an existing status line instead of replacing it (`--no-statusline` skips this, `--statusline-undo` restores the original). It writes `~/.talos/.install-manifest` and, on the next run, removes files under `scripts/`, `templates/` and `skills/<command>/refs/` that it installed before and no longer ships. The first run after upgrading removes nothing, and a file of your own is never deleted.
- **Role profiles carry no `model:` line (#336).** Roles without a configured model run on the session model. If you relied on the model pinned in the frontmatter, set `agents.model` or `agents.roles.<role>.model` in `talos.pipeline.json` or the user-level `~/.talos/talos.pipeline.json`. Run `bash ~/.talos/scripts/pipeline-agent.sh --resolve-all` to see what each role gets. `--resolve-all` warns when a role file of your own under `.claude/agents/` or `~/.claude/agents/` still has a `model:` line.
- **`/talos:pipeline` runs the code driver by default (#602, #613).** The playbook starts `talos.sh run` once and acts only on its end line, so stage output no longer passes through the orchestrator session. `execution.orchestrator: llm` restores the per-stage loop. `vcs.provider: file` stays on the loop. `talos.sh env` prints the effective mode as `ORCHESTRATOR=code|llm`. The new `execution.context_budget_tokens` (default 150000, 0 turns it off) applies to the loop only.
- **Draft PRs are the default (`pr.draft`, #435).** On github, gitlab and azure the developer opens a draft PR, the review roles run on the draft, and CI runs once, after `ready-pr`. `pr.draft` falls back to `false` with a warning when your CI workflow has no `ready_for_review` trigger. `github-api` and `file` resolve to `false`. For the old flow set `"pr": {"draft": false}`. `/talos:setup` offers the minimal workflow edit. The new `pr.ready_gate: qa-local` (default `off`) runs QA on the draft before `ready-pr`.
- **The events log and run state moved (#517).** `events.path` now defaults to `talos/events.jsonl` and a relative value resolves against the git common dir, so the log lives at `<git common dir>/talos/events.jsonl`, outside every git tree. The old default was `.talos/events.jsonl`. A relative path that climbs out of the common dir is refused. If you set `events.path` yourself, check where it now points.
- **Secrets (#443, #444, #476).** `~/.hermes/.env` is deprecated: it is still read, with one warning per process, and `${TALOS_HOME:-~/.talos}/.env` is the supported file (regular file, owned by you, mode 0600, outside a git work tree). The six notification secrets (`notifications.slack.webhook`, `.discord.webhook`, `.teams.webhook`, `.slack.bot_token`, `.discord.bot_token`, `.buzz.bot_key`) take only an `env:NAME` reference. A literal secret in either config file is dropped on load with a stderr line that names the key. A `.env` can export only the notification variables, never `PATH`, `BASH_ENV` or `GITHUB_TOKEN`. The user-level `~/.talos/talos.pipeline.json` is ignored with a warning unless it is a regular file you own that is not group- or world-writable.
- **Multi-user claiming is on by default (`issues.claim`, #560).** With `issues.claim: true` (the default) and an assignee other than `none`, Talos acts only on issues assigned to the operator: an issue assigned to someone else is never routed (`state --summary` shows it as `theirs: #N (@login)`), and since #949 an issue nobody is assigned to is not routed or claimed either (`state --summary` shows it as `unassigned: #N`). **Behaviour change:** a solo user must assign an issue to themselves, or run `talos.sh claim N`, before Talos picks it up; before #949 `next` claimed an unassigned `pipeline:ready` issue itself. On a shared repo where another person or bot owns the assignee field, set `issues.claim: false`. `identity.name` names the login to claim under when it is not the authenticated one.
- **Markers need a known author on GitHub (#453).** When `GET /user` is refused (a GitHub Actions `GITHUB_TOKEN` or a GitHub App token) and `markers.trusted_authors` is empty, every `talos:approval` and `talos:attempt` marker is rejected (fail closed; `trust-unverified`). Set `markers.trusted_authors` to the logins that post Talos markers, for example `["github-actions[bot]"]`.
- **Tighter merge and approval gates.** The forbidden-files defaults now cover credential files such as `.npmrc`, `.pypirc`, `.netrc`, `*.kdbx`, `*.ovpn` and `.aws/credentials`, matched case-insensitively (#436). A `merge.forbidden_files_allow` entry that would also exempt a denied path, such as `*.json`, fails validation and the gate fails closed. Agent instruction files (`agents/`, `skills/`, `templates/prompts/`, runner dot-directories, `AGENTS.md`, `CLAUDE.md`) are never waivable in `check-approval-sha`, even under the default `*.md` waiver (#428, #431). `post-approval` refuses a reviewer or security approval with no review body, an empty one, or a body file older than the stage's start (#663, #699). A project-level role override must pass `--body-file -` or a fresh file. Reviewer, security and adversarial stages must put the verdict word first in their final message (#518).
- **QA stops where it used to fail or pass (#655, #610, #646, #714, #717, #724).** A spec QA cannot use (unreadable, no criteria checklist, a refused or missing `Tests:` line, a `Tests:` directory) ends `qa-run: verdict BLOCKED spec` and `stop reason=spec-unusable`, with `pipeline:blocked` on the PR and the issue and no developer fix round. A `qa-run` that finds a `Tests:` file changed since the red commit now runs the red version against the head and fails `AC<n> FAIL weakened` unless the change is acknowledged with `--ack-changed <reason>`. A test that fails and then passes on the one re-run is `AC<n> FAIL flaky` and stops the run for the owner (`stop reason=qa-flaky`). A `(same: <why>)` criterion passes when its tests are green at the red commit and at the head. New opt-ins: `verify.targeted_commands` for non-Talos stacks and `verify.e2e` (repo-only).
- **Headless Claude stages get a scoped permission list (#580).** A claude-runner stage passes `--allowedTools` per role (Read/Glob/Grep, the Talos scripts, read-only git; the developer adds Edit/Write/git and your verify commands) and `--add-dir` for the Talos scripts. If a stage needs a command outside that list, add it with `agents.claude_allowed_tools`. `agents.claude_permission_mode` stays unset unless you choose a mode. `bypassPermissions` removes every guard, so use it only on a sandboxed runner. Under the claude runner a `verify.timeout_ms` above 600000 is clamped in the stage prompts, with a warning, and a QA verify that times out ends `stop reason=verify-timeout` (#675). When it is clamped for the QA runner, `talos.sh run` runs `qa-run` itself before it dispatches QA, with no foreground cap, and the QA prompt names the output file (`.talos/qa-run-<pr>.out`) and exit status in place of the command; that timeout stop then covers only QA's own commands (#1131).

Every change is listed in [CHANGELOG.md](../CHANGELOG.md).

### Set up a repo

1. `bash talos/install.sh /path/to/repo`, then copy `talos.pipeline.json.example` to `talos.pipeline.json` and edit it, or run the wizard. Minimal: `{ "base_branch": "dev", "verify": ["npm test"] }`.
2. Wizard: `/talos:setup` in Claude Code; elsewhere `Read ~/.talos/skills/setup/SKILL.md and follow it`. It detects provider, base branch and verify commands, asks about roles, board, notifications, runner and models, writes the config, and offers the `AGENTS.md` block, bootstrap and a test notification. Safe to re-run; a model choice goes to the user-level file after a diff and a yes.
3. `bash ~/.talos/scripts/bootstrap-labels.sh [owner/repo]` creates or updates the `pipeline:*`, approval and control labels (`spec:ready`, `skip-qa`, `epic`, `p0`-`p2`) and the display-only `talos:stage:<role>` labels (used only with `board.stage_label`). Idempotent; needs `gh` (GitHub only).
4. `bash ~/.talos/scripts/bootstrap-board.sh [owner/project_number]` adds the missing Status options (In progress, In review, Done, Blocked, Ready) to `board.status_field` (it does not create the field). Azure: validates `board.azure_states.*`; GitLab: checks labels; file provider or `board.enabled: false`: no-op.
5. Queue: `gh issue edit 42 --add-label pipeline:ready`, or a `- [ ] task` line in `plan.md` (file mode).
6. Run: `/talos:pipeline` in Claude Code; any other agent: `Read ~/.talos/skills/pipeline/SKILL.md and follow it`. Without an orchestrator session: `bash ~/.talos/scripts/talos.sh run [--issue <N>] [--max-iterations <n>] [--lane auto|<dir>] [--wait-retry]` (default 20 passes; a long drain passes a larger number; `--lane` and `--wait-retry` are described under [Multi-lane repos](#multi-lane-repos)). It loops `talos.sh next`, dispatches stages through `pipeline-agent.sh` and runs the gates in code. Started without `--issue` it drains the queue in priority order: after each merge the checkout is back on the base branch and the next pass runs. Exit codes: 0 on a clean stop (ask-owner, a stage block, a wait, a requested stop, the iteration cap), 1 on an unreadable state and on the stops that need a person's fix (`provider-failed`, `merge-failed`, `worktree-unavailable`, `ready-pr-failed`, and the ones `next` passes through such as `max-fix-attempts` and `budget-exceeded`). Re-run to resume. `talos.sh run --stop` asks a running run to stop at the top of its next pass.

### Per harness

`--harness` is installer glue; `agents.runner` picks the stage CLI. Set `issues.max_parallel: 1` on non-native paths. The "Stages run as" and "Parallel issues" columns describe the LLM loop (`execution.orchestrator: llm`); under the default code driver every harness runs each stage as one headless call to `agents.runner`, one at a time.

| Harness | `agents.runner` | Stages run as | Parallel issues | Start |
|---------|-----------------|---------------|-----------------|-------|
| Claude Code | `claude` | native subagents | yes | `/talos:pipeline` |
| pi | `pi` and `agents.subagents: false` | inline, one session plays each role | no | start line, said in pi |
| Codex CLI | `codex` | `codex exec` | no | `codex "<start line>"` |
| Gemini CLI | `gemini` | `gemini -p` | no | `gemini "<start line>"` |
| Antigravity | `antigravity` | `agy -p` | no | `agy "<start line>"` |
| other (Cursor, OpenCode, ...) | `custom` | `agents.runner_cmd`, prompt on stdin | no | start line |

Start line: `Read ~/.talos/skills/pipeline/SKILL.md and follow it`. Gemini CLI confines file tools to the workspace, so the start line probably fails (unverified). Claude Code reads `AGENTS.md` only when no `CLAUDE.md` exists, and Gemini only via `context.fileName`: use `--import-agents-md` for either.

**Local models (llama.cpp).** Talos needs an agentic CLI, not a bare endpoint. Serve with tool calling (`--jinja`), point the CLI at it, register it as the runner (`agents.runner: custom`, `agents.runner_cmd: "my-agentic-cli --model local"`):

```bash
llama-server -m model.gguf --port 8080 -c 32768 --jinja
```

Code orchestrates by default (`execution.orchestrator: code`), so a weak model never has to follow the per-stage loop: keep that default for a local profile.

## Configuration

### Layers

Config is JSON only, in two files: the repo's `talos.pipeline.json` and the user-level `${TALOS_HOME:-~/.talos}/talos.pipeline.json`. The repo file is the first of: the `.json` file `PIPELINE_CONFIG` names, `./talos.pipeline.json` in the working directory, then `talos.pipeline.json` at the git repository (or worktree) root, so a verb run from a subfolder keeps the config; parent directories in between are not searched. Layers, lowest to highest:

1. the table default in `scripts/pipeline-defaults.sh`, the only place a default is written ([Config key reference](#config-key-reference));
2. the user-level file;
3. the repo file;
4. the user-level file's `projects.<slug>` section for this checkout ([Per-project user overrides](#per-project-user-overrides));
5. the key's environment variable, when set and non-empty: `PIPELINE_REPO` (`vcs.repo`), `PIPELINE_PROJECT_NUMBER`, `PIPELINE_BOARD_OWNER`, `PIPELINE_STATUS_FIELD` (`board.*`), `PIPELINE_SLACK_CHANNEL`, `PIPELINE_DISCORD_CHANNEL`, `PIPELINE_BUZZ_CHANNEL`, `PIPELINE_BUZZ_RELAY` (`notifications.*`), `PIPELINE_BASE_BRANCH` (`base_branch`), `PIPELINE_LABEL_FILTER` (`issues.label_filter`), `MAX_FIX_ATTEMPTS` (`limits.max_fix_attempts`) and `TALOS_PROFILE` (`agents.profile`). No other variable maps to a key.

A higher layer overrides a lower one key by key: mappings merge, scalars replace, a list replaces the lower list whole. Every key is optional.

Inside `talos.sh run` the repo file is the base branch's committed copy, not the checkout's (#1219). At each run start (a fresh run and the restart after a merge), unless the operator set `PIPELINE_CONFIG`, the run resolves the base branch `B` as before (`base_branch`, else the remote's default branch, else `main`, read from the checkout's file), checks it with `git ls-remote origin refs/heads/B`, fetches it to `origin/B`, and writes `origin/B:talos.pipeline.json` to the run's scratch; `PIPELINE_CONFIG` and `TALOS_RUN_BASE_CONFIG` both name that copy, so every stage the run starts reads it, whatever commit or branch its checkout is on. A PR's own change to `talos.pipeline.json` therefore applies only after it merges. Three edge cases:

- an `origin` that cannot be read (the ls-remote, the fetch or the read of its tree fails) stops the run before any stage: `stop reason=config-base-unfetchable base=<B>`;
- a reachable `origin` with no branch `B`, or a `B` that tracks no regular `talos.pipeline.json` (a repository bootstrapping Talos), reads the checkout's file as before, with one stderr line `note reason=config-base-absent base=<B>`;
- a base copy whose own `base_branch` resolves to a branch other than `B` stops the run before any stage: `stop reason=config-base-mismatch base=<B> copy_base=<other>`.

A checkout with no `origin` remote, an operator's own `PIPELINE_CONFIG` pointer, and every verb outside `run` (`pipeline-config.sh` called directly, a standalone `pipeline-agent.sh`, `talos.sh settings` and `ui`) read the checkout's file as before, with no remote read.

### Per-project user overrides

`projects` is a section of the user-level file, keyed by the project map's `owner/repo` slug:

```json
{ "projects": { "acme/widget": { "agents": { "profile": "local" } } } }
```

The section for the current checkout is the layer between the repo file and the environment, so your own choice for one repository beats that repository's committed default, while `TALOS_PROFILE` and the other env overrides still win for a one-off run. It merges by the same rules as every other layer (mappings merge, scalars replace, a list replaces whole) and is read exactly one level deep: `projects.<slug>` holds ordinary config (`agents`, `roles`, `merge`, …), and a `projects` inside it is ignored. `--show` labels a value that came from here `user-project`.

This is where a machine-specific value belongs — a proxy endpoint, a path that exists only on your box, the profile you route this project's stages to. It lives in your user file and never in the repo, so it is not committed and cannot reach a teammate. A `projects` key in the repo file names nothing and is dropped.

The slug comes from the map registry, `${TALOS_HOME:-~/.talos}/maps/index.json` — the same list `talos.sh map` writes and the [settings page](#settings-page) reads: the entry whose `root` is this checkout, a linked worktree counted as the checkout it was cut from. The read is best effort: no registry, an unreadable registry, or a checkout no entry names simply means no such layer, with no warning and nothing written. A project Talos has never mapped therefore has no per-project user overrides until `talos.sh map` has run in it once.

### User-level file and repo-only keys

The user-level file accepts every key except the repo-only ones (scope `repo` in the table).

Repo-only keys: `base_branch`, `repo`, `vcs.provider`, `vcs.repo`, `vcs.azure.*`, `vcs.file.source.path`, `board.*`, `verify` (and `verify.commands`), `verify.qa_mode`, `verify.targeted_commands`, `verify.dev_tests`, `verify.e2e`, `verify.e2e_artifacts.*`, `verify.walk.*`, `tests.e2e_journeys`, `verify.guide`, `review.guide`, `developer.checklist`, `verify.ready`, `verify.teardown`, `merge.required_checks`, `merge.forbidden_files`, `merge.forbidden_files_replace`, `merge.forbidden_files_allow`, `merge.approval_waiver_paths`, `merge.union_paths`, `merge.generated_paths`, `merge.generate_command`, `issues.label_filter`, `issues.skip_labels`, `markers.trusted_authors`, `markers.verify_authors`. In the user-level file each is dropped with one stderr note naming the key, not the value. Their environment variables still apply.

The user-level file drives `hooks.*` and `notifications.cmd`, so it is read only if it is a regular file (or your symlink to one) owned by you and not group- or world-writable. Otherwise one stderr line names the fix and the layer reads as absent, as does malformed or non-mapping content.

### Secrets

A config file never holds a secret. Six keys are typed `secret` and take only a reference, `env:NAME`: `notifications.slack.webhook`, `.discord.webhook`, `.teams.webhook`, `.slack.bot_token`, `.discord.bot_token`, `.buzz.bot_key`. Without a reference each reads its documented variable (`SLACK_WEBHOOK_URL`, `DISCORD_WEBHOOK_URL`, `TEAMS_WEBHOOK_URL`, `SLACK_BOT_TOKEN`, `DISCORD_BOT_TOKEN`, `BUZZ_BOT_PRIVATE_KEY`). Use a reference only to read a differently named variable (`"notifications.slack.webhook": "env:ACME_HOOK"`); a webhook reference must resolve to an `https://` URL.

Lookup order, first match wins: (1) the exported environment, (2) the repo `.env`, (3) the reference, which renames the variable searched in 1, 2, 4 and 5 (if unresolved, the platform is skipped with one stderr line, with no fallback to the documented name), (4) `${TALOS_HOME:-~/.talos}/.env`, (5) the deprecated `~/.hermes/.env` (`TALOS_HERMES_ENV=<path>` moves it, empty disables it).

- A `.env` is parsed, never sourced. `~/.talos/.env` is used only if it is a regular file (not a symlink) owned by you, mode 0600, outside every git work tree; otherwise one stderr line names the fix and the file is skipped.
- A `.env` may set only the notification variables (the six credentials, `BUZZ_RELAY_URL`, and the `PIPELINE_*` channel and relay overrides); other names are ignored with one stderr line. A deny list wins over that (`PATH`, `BASH_*`, `LD_*`, `GIT_*`, `TALOS_*`, `GH_*`, `GITHUB_*`, `*_PROXY`, ...), and a reference to a denied name is refused. `GITHUB_TOKEN` and `GH_TOKEN` are never read from a `.env`: export them in your shell.
- Two entries are read from `~/.talos/.env` and from nowhere else: the exported environment, the repo `.env` and `~/.hermes/.env` are not sources for them, and neither takes an `env:` reference. `CLAUDE_API_CREDITS_KEY` (`agents.claude_api_credits`, [Monthly API credits](#monthly-api-credits)) reaches only the `claude` child of a stage. `MODEL_FROM_TOKEN` (`agents.model_from`, [Profiles, runners and fallback](#profiles-runners-and-fallback)) is sent only as the bearer token of the stage-start `/v1/models` read and is never exported to the runner.
- A string in either config file shaped like a secret (webhook URLs, Slack, GitHub and GitLab tokens, API keys, AWS keys, private keys, Nostr `nsec`) is dropped as absent on load, with one stderr line naming the key. `env:` values are always allowed.

### Inspect the effective config

```bash
bash ~/.talos/scripts/pipeline-config.sh --show [--origin-only] [--profiles] [KEY-PREFIX]
bash ~/.talos/scripts/pipeline-config.sh KEY [default]
bash ~/.talos/scripts/pipeline-config.sh --has KEY
```

- `--show` prints `key<TAB>value<TAB>layer` for every table key plus any unknown key present; layer is `default`, `global`, `repo`, `user-project` (the user file's `projects.<slug>` section, [above](#per-project-user-overrides)) or `env`. `--origin-only` drops the value; a prefix filters (`--show agents.`). `--profiles` appends one `sources.profiles` row naming the loader's merged profile list (the same names `--dump` reports), so one call answers both the map and the names; a prefix or no profile drops it. A secret-typed key or `env:` value prints `env:NAME (set|unset|denied)`; a literal there prints `<masked>`. Validators are not applied, and a derived default shows empty.
- A leaf named `_note` or starting `_note_` is prose, and so is a leaf named exactly `$schema` (the JSON Schema opt-in, [below](#editor-schema)): the loader never warns about either and `--show` never lists them. `talos.pipeline.json.example` keeps its per-key prose as one `_note_<key>` entry per line (dots in the key become underscores), so two PRs that document different keys edit different lines. A leaf `_notes` or `note_x` is not prose and warns.
- `KEY` prints the config value, else the `default` argument, else the table default. `--has KEY` exits 0 if a config file sets it, 1 if not, 3 if one cannot be parsed; it ignores the env layer.
- `pipeline-agent.sh --resolve-all` shows each role's model and deciding layer.

### Editor schema

`talos.pipeline.schema.json` is a JSON Schema for `talos.pipeline.json`, generated from the defaults table (`scripts/pipeline-defaults.sh`) and shipped with the repo and by `install.sh` (beside the config in a repo, and at `$TALOS_HOME/talos.pipeline.schema.json` for `--global`). Opt in by adding `"$schema": "./talos.pipeline.schema.json"` to your `talos.pipeline.json`: editors then autocomplete the known keys and flag an unknown key or a wrong-typed value as you type. `$schema` is an opt-in, not a config key -- the loader ignores it and `--show` never lists it.

Regenerate it after a defaults-table change, and check or validate it with:

```bash
python3 tests/gen-config-schema.py --write talos.pipeline.schema.json
python3 tests/gen-config-schema.py --check talos.pipeline.schema.json
python3 tests/gen-config-schema.py --validate talos.pipeline.json
```

`--check` exits 1 when the checked-in file differs from the generated one; `--validate` prints one `<path>: <problem>` line per problem and exits 1.

### Unknown keys and fail-closed behaviour

An unrecognised key prints `pipeline-config: [warn] unknown config key 'x' (did you mean 'y'?)` to stderr and is ignored; `TALOS_CONFIG_STRICT_KEYS=0` silences it.

Ambiguity stops the load. Every read verb exits 3 with one stderr line, and a `talos.sh` run stops with `reason=config-unreadable`:

- `reason=config-shadowed winner=<json> also-present=<strays>`: a `talos.pipeline.yml` or `.yaml` sits beside a layer's json. Merge it in, delete it.
- `reason=config-legacy-file <path>`: a YAML file with no json beside it. Write the json by hand (no YAML parser).
- `reason=config-pointer-missing <path>`: `PIPELINE_CONFIG` names a missing file. A `.yml`/`.yaml` pointer is refused as legacy; a valid pointer skips the stray check.
- An unknown or unusable LLM profile exits 4 ([Profiles, runners and fallback](#profiles-runners-and-fallback)).
- If `pipeline-defaults.sh` is missing or truncated, a security-relevant key with no caller default (`merge.auto`, `limits.*`, `hooks.*`, `roles.qa|reviewer|security`, the forbidden-file and waiver lists, `markers.*`) stops the script rather than guess.

An invalid value of a validated key (positive integers such as `verify.timeout_ms`, `hooks.timeout_s`) warns once and reads as absent, so the default applies. `verify.qa_mode: ci` with empty `merge.required_checks` resolves to `local` with a warning.

## Settings page

```bash
bash ~/.talos/scripts/talos.sh settings [--repo DIR] [--port N] [--no-open]
```

A local web page that reads and edits the two config files ([Layers](#layers)) and nothing else. It is the settings half of the one served dashboard: the same server [`talos.sh ui`](#talossh-ui) starts, the same routes, the same record and the same one-server-at-a-time rule (#1237) — only the page its start line names differs, and, like `ui`, it renders this checkout's [map page](#project-map) before the server starts (best effort: a failed render changes nothing else), so `settings` refreshes that page too. `--repo DIR` names the project (default: the checkout the command runs in; outside one the page opens on Global), whose file is the one `PIPELINE_CONFIG` names, else its `talos.pipeline.json`. `--port N` fixes the port (default: [`dashboard.port`](#pinning-the-port) when set, else the port saved by the last server, else one the OS picks — [the saved address](#access-and-lifetime)). `--no-open`, or `TALOS_SETTINGS_NO_OPEN=1`, prints the URL without opening a browser. Its start line is `settings=http://127.0.0.1:<port>/project/<slug>?t=<token>`, this checkout's own settings page when the [map registry](#project-map) names it and its folder is still there, else the Global page. A bad flag prints `stop reason=usage` and exits 2.

### `talos.sh ui`

```bash
bash ~/.talos/scripts/talos.sh ui [--repo DIR] [--port N] [--no-open]
```

The one served dashboard (#1237): the same server with the same flags as `settings`, started so the project's [dashboard page](#project-map) and the settings pages are served together under one URL. It renders the map first (best effort: a failed render changes nothing else), then behaves exactly as `settings` does above — 127.0.0.1 only, the token/cookie/403 rules, the `TALOS_SETTINGS_IDLE_S` idle exit and the `settings: closed` line — with two differences:

- The start line is `ui=http://127.0.0.1:<port>/map/<file>?t=<token>`: the same 64-hex token `settings` prints, but the URL lands on the dashboard page of the project the command runs in (`<file>` is that project's `file` in the [map registry](#project-map)). When no registry entry names a page for the checkout, or its name is not a plain page name of a file that exists under the maps directory, the line falls back to the fleet view (`ui=http://127.0.0.1:<port>/?t=<token>`). Every other message the server prints, including the close line, keeps its `settings:` prefix.
- Its routes are the dashboard's: `/` is the **fleet view** ([layout below](#the-fleet-view)), one card per registered project, newest first (the registry's `updated` time, matching the page's own meta line), with the add, forget and link controls below the grid; `/map/<name>.html` serves a page from `<TALOS_HOME>/maps/` after the same token/cookie check (a request with neither is 403 like any other path), byte for byte as `talos-map.py` wrote it, so the served page and the file are the same bytes; `/project/<slug>` and `/global` are the settings pages. Only a plain `[A-Za-z0-9._-]+.html` name whose real path stays inside the maps directory is served; anything else, a traversal path included, is 404 `not found`. `/folders?path=<dir>` (#1298) answers the fleet view's folder browser: JSON naming the non-hidden folders that directory holds — each with its path, `git: true` when it holds a `.git` and `talos: true` when it holds a `talos.pipeline.json` — and its parent while that is still inside your home. It is a GET like any other path, so it needs the same token or cookie, and it lists folders only: never a file, never a file's contents. The directory is resolved with symlinks followed, and what does not resolve inside your home directory is refused 403 — a symlink out of it included, and a `..` walk. A path that is missing, is not a folder or cannot be read answers a JSON error (`{"ok": false, "error": …}`, 4xx), never a stack trace and never a dropped connection. There is no other page: `/projects` and every `<TALOS_HOME>/maps/index.html` are gone (a map render removes an index page an older Talos left behind). The map page's header carries the same two tabs as a project's settings page, **Dashboard** (the page itself) and **Settings** (`/project/<slug>`), its switcher's **All projects** is `href="/"` and its **Global** entry `/global`, so every link on a served page stays on this server and no page Talos writes links a path on disk.

### Pinning the port

`dashboard.port` (an integer, 1024–65535, unset by default) keeps the dashboard at one address of your choosing, for example `http://127.0.0.1:7410/` (#1296). One dashboard serves every project, so it is a machine choice: set it at the top level of the user-level file, `${TALOS_HOME:-~/.talos}/talos.pipeline.json`, or on the **Global settings** page. A value in a repo's `talos.pipeline.json` or in a `projects.<slug>` section is ignored with one note.

```json
{ "dashboard": { "port": 7410 } }
```

- **Precedence at every start**, the status line's automatic one included: `--port N`, then `dashboard.port`, then the saved port, then any free port.
- **Busy port.** When something other than a live Talos dashboard holds `dashboard.port`, the start fails with `settings: cannot listen on 127.0.0.1:<port> (dashboard.port): <reason>` and never binds another one. A live dashboard recorded in `ui.json` is reused as always. The status line shows `dashboard: port <N> busy` in place of the link and starts nothing.
- **Bad value.** Anything outside 1024–65535, or not an integer, stops `ui` and `settings` with `settings: dashboard.port must be an integer 1024-65535`; the status line then shows the plain `dashboard: talos.sh ui`. Fix it in the file: the settings page cannot start until you do.
- **Changing it** applies from the next server start; a server already running keeps its port until it exits.

### Access and lifetime

- The server runs in the foreground and binds 127.0.0.1 only, and Talos keeps nothing running: there is no daemon, nothing watches or restarts the server, and the record below exists only while a process listens. Talos stays the orchestrator. The one thing that starts the server without being asked is the status line — when it finds no live record in a checkout that carries its own `talos.pipeline.json`, it starts exactly one detached `talos.sh ui --no-open` (a global config alone starts nothing, so an unrelated repo is never adopted into the fleet by a status-line draw) (#1287, [the status line](#the-status-line)), which `dashboard.autostart: false` turns off, and which starts nothing while a pinned [`dashboard.port`](#pinning-the-port) is held by another process or set to a value the server refuses (#1296).
- It prints one line, `settings=http://127.0.0.1:<port>/project/<slug>?t=<token>` (the Global page outside a registered project), with a 64-hex token: the one the last server minted, taken from the saved address below when that file passes the gate and the server binds that same port — a token belongs to the port it was published on — and a fresh one on every start with no saved address to reuse or that lands on a different port (#1287). Opening that URL sets the `talos_settings` cookie (`HttpOnly`, `SameSite=Strict`) and redirects to the page without the token. A request with neither is answered 403, as is a `Host` other than `127.0.0.1:<port>` or `localhost:<port>`; a write also needs the cookie itself and the server's own `Origin`.
- It exits 0 once no request is in flight and none has ended for `TALOS_SETTINGS_IDLE_S` (600) seconds, or on SIGINT or SIGTERM, and prints `settings: closed reason=idle|signal`.
- **The record (`<TALOS_HOME>/ui.json`)** is how the rest of Talos finds the one dashboard (#1237). Once the socket is bound and the token exists, the server writes `{"pid": <int>, "port": <int>, "token": "<hex>"}` — mode 0600, through a temp file and a rename — and removes it when it exits, but only while the file still parses and names its own pid: a record a newer server wrote is that one's to remove. Before binding, `ui` and `settings` read that file the same way, and when it names a live server they print that server's URL for the page they were asked for, open it unless `--no-open`, and exit 0 without taking a port: one dashboard at a time, so a second launcher never starts a second server. The render both verbs do comes before that check, so a second `talos.sh ui` or `talos.sh settings` still redraws this project's page and points you at the server already listening — running either verb again is how you refresh the dashboard without starting another one. The status line reads it too, for its `dashboard ↗` link ([below](#hooks-events-spend-and-the-status-line)). "Names a live server" is one gate (`scripts/talos_ui_record.py`) shared by all three readers: a regular file, not a symlink, mode exactly 0600, JSON that parses to an object, a `pid` that exists, a `port` that is an integer 1..65535 and a `token` of 16..128 lowercase hex characters. Anything else is no record at all — a killed server's leftover, a hand-made file, a world-readable one — and the next server to start replaces it. A `TALOS_HOME` the server cannot write costs the reuse check and the status line link, not the page: one `settings: no ui.json record (<Error>)` line on stderr, and the server serves anyway.
- **The saved address (`<TALOS_HOME>/ui.bind.json`)** keeps the dashboard's URL across restarts (#1287). Once the socket is bound, the server also saves `{"port": <int>, "token": "<hex>"}` — the same 0600, not-a-symlink, parses-to-an-object gate as `ui.json`, written the same way (temp file, rename) — and the next `ui` or `settings` start reuses that port and that token, so a bookmark or a status-line link survives an idle exit. An explicit `--port N`, and then [`dashboard.port`](#pinning-the-port), wins over the saved port, and any port other than the saved one gets a fresh token; when the saved port is already taken, the server binds a free one, mints a fresh token and saves that pair: the saved token belongs to the port it was published on, so a URL someone else now answers can never grant this server's write access. A busy port costs the URL's continuity; nothing carries a secret onto a port it was not published with. A missing, unreadable, world-readable or symlinked file is no saved address at all: the server picks a fresh port and a fresh token and replaces the file. Unlike `ui.json` it outlives the server — it is the address for the *next* server, not a record of a live one — and it carries the same token the record does, so it is private in exactly the same way.

### The shared header

Every served page (#1239) opens with the same header: the Talos mark and name (a link to `/`), the project switcher — a button naming the page's project (**All projects** on `/`, **Global** on `/global`) whose dropdown starts with **All projects** (`/`), then a search of the registry, the Global page and the newest projects — and two tabs, the page's own one marked current. `/` and `/global` show **Fleet** (`/`) and **Global settings** (`/global`); a project's pages show **Dashboard** (its `/map/<file>` page, from the registry entry) and **Settings** (`/project/<slug>`), then the profile control (#1339): a **Profile: <name>** dropdown (or `none`) listing every profile of that project's merged config and marking the one it resolves, each entry a plain form posting `project` and `profile` to `/profile`. A switch writes only `projects.<slug>.agents.profile` in your user file, through the same checks as a save (page token and origin, the loader's validation, one atomic write), and redirects back to the project page. While a run is live in the project the control is disabled, with `A run is in flight; switch when it ends`, and the server answers 409 leaving the file untouched, even for a request from a stale page. A settings page adds the **Saves to** picker and the auto/light/dark theme switch. The order is the tabs and the profile control on the left, the page status, the picker and the theme switch on the right: on a project's Dashboard the `updated …` meta sits after the profile control, and the theme switch is the header's last control. The header wraps on a narrow screen.

### The fleet view

`/` renders the Mission Control deck ([panels below](#mission-control-panels)) for every registered project from the registry (`maps/index.json`), each project file's `agents.profile`, the events logs, the state files and the lane records. Each project's card shows its owner above the repo name; a state pill — **Running** (green) when a run is live, else **Stale** (amber) when its last state read is more than 7 days old, else **Idle** (grey); a now line (`developer on #12 · 3 lanes`, `No state read since 27 Nov`, `Last run 6 Dec`); four numbers (Merged 7d, In flight, Needs you in amber when above 0, Tokens 7d, `–` when none was recorded); a merged-with-no-fix-round bar; its provider and profile pills; and **Dashboard**, **Settings** and run actions. The **Needs you** panel lists every project's blocked issues, oldest first (one with no date last), each `<slug> · #<issue>`, its date and title, linked to the issue, and ends with `All N blocked issues`. Tests pin the clock with `TALOS_NOW` (unix seconds), as the map does.

Below the grid, **Add a project** takes a checkout path in its field, and beside that field a **Browse…** button opens a panel the page fills from [`/folders`](#talossh-ui) one directory at a time: **Open** descends, **Up** goes back where your home allows, **Add** registers the folder you are looking at (#1298). Below the field the card lists the git checkouts a bounded scan found under your home directory and the registry does not name yet — no deeper than three folder levels, hidden folders and `node_modules`, build outputs, virtualenvs and cache directories never entered, symlinked folders never followed, two seconds at most, and twelve at most, shallowest first — each with its own **Add**. Both buttons post to `/add`, which is unchanged, and the typed path stays as the fallback for anything outside home. Nothing here leaves your home directory: the scan starts there, the browser refuses a path that resolves outside it, and only folder names are ever listed.

### A project's settings page

`/project/<slug>` opens with the Mission Control deck ([panels below](#mission-control-panels)): four fact cards, the profile cards, the cascade, the Stages table, Observers, Limits & spend, Notifications, Resolved values and Skills. A stage's switch, its place in the flow and the event chips stage a change from the deck itself; `pipeline.stages` and `pipeline.stage_when` always save to the project file, whatever **Saves to** names. Every other key is edited in the two folded sections under the deck, **Edit agents & models** and **Edit every key**.

**Edit agents & models** opens with **What runs in this project**: a heading naming the profile and model in effect (`local profile, on qwen3.8`, or `No profile, on <model>`), a sentence naming each stage whose resolved model or runner differs (`adversarial on claude with opus`) — a stage the role resolver could not resolve is named as not known, and when the resolver does not answer at all the sentence says so instead of naming a runner — and where the profile was chosen (your user file for this project, the repo file, the global file or the environment), and small tiles for the stages on, the context window cap and the base branch. Below that, one row per distinct runner and model the resolved stages land on (`claude · sonnet`), each naming the stages that run there as chips, so a stage that moved to another model is visible without reading the sentence (#1288). All of it is what `pipeline-config.sh --show` and `pipeline-agent.sh --resolve-roles` answered for the render; nothing is worked out again on the page.

Then **Agents & models**: one raised card per profile (runner, mode, model, the endpoint's host and port when its runner arguments name one — never the user info before `@`, so `http://user:key@host:8080/v1` shows `host:8080` (#1251), and `none` when the profile names no URL at all — and the roles it maps), the active one outlined with an **active here** pill and the global file's choice marked **global default**; **Use here** stages that profile for the **Saves to** target, and **Duplicate** copies the profile into the file **Saves to** names (it is on a project page's cards too). The grid's last card is **New profile**: name, runner, mode, model and endpoint URL fields, a line naming the file it saves to, and **Create**, which records the profile where **Saves to** points and shows the new card at once as an unsaved edit. An empty field is not written, so the profile inherits it; a name the target file already has is refused (`a profile of that name already exists`), as is an endpoint URL carrying a user name or password. Every card answers for the profile it shows: a field that profile does not set carries the value it *would run with*, greyed and followed by an **inheritance chip** naming the layer that decides it (`inherited · global`, `inherited · default`), never the active profile's value. Each card is the loader's own answer with that profile chosen — one `pipeline-config.sh --show` per inactive profile per render, the same call a run makes with `TALOS_PROFILE=<name>` — so a card and a run cannot disagree, and the page works out no precedence of its own (#1288). A profile that sets no roles says so: `Uses the base stage settings`. The **Stages** table has one row per role (its name and a one-line description), with **On** (a switch; developer always runs), **Model**, **Runner**, **Effort** and **Timeout**. A value shows as a pill, or a dimmed `default` when nothing sets it, with at most one short source line under it — `set in profile local`, `this project`, `your user file` for a value the scope you view sets, `inherited from …` for one it does not — and none at its default; **Show sources** reveals every file's value. A cell has no editor at rest: a click opens one in place, with its clear button. The agent-wide keys (`agents.context_window`, `agents.provider_down_s`) follow as small cards, each with one line on what it does.

The side menu lists **What runs here** and **Profiles**, then the sections — **Agents & models**, **Pipeline**, **Review gates**, **Verify & tests**, **Merge & CI**, **Board & issues**, **Notifications**, **Limits & spend** — each with its key count, then **Observers**, **Skills**, **Advanced** and **Raw JSON**; a link into a folded section opens it. **Advanced** (the **Edit every key** section) is every key of the form in the old per-section tables, grouped the same way, one heading per section, so no key is out of reach (`projects.*` is the user file's per-project layer, edited through Saves to or Raw JSON; the per-role keys are the Stages table and the role pages). The menu scrolls with the page and stacks above it on a phone; a wide table scrolls in its own box. `/global` has the same header, side menu, deck and folded sections, for the values every project starts from.

**Saves to** decides where an edit on a project page lands: **this project, committed** (the project's `talos.pipeline.json`), **me, in this project** (the user file's `projects.<slug>` section, [Per-project user overrides](#per-project-user-overrides): it outranks the project file and is never committed; the default when the user file already has that section) or **me, everywhere** (the user file's top level). A repo-only key can only go to the project file. A new entry added with an **Advanced** table's **Add** follows the picker too. Every target goes through the same draft, checks and save path. While the draft holds a change a save bar floats at the bottom of the page: `N unsaved changes · saving to <target> · <file>`, **Pending changes** (lists each key, its old and new value and its file), **Discard** and **Save**. While a run is in flight **Save** is disabled and the bar says so.

### Pages and layers

The form is generated from the schema table behind the [Config key reference](#config-key-reference). A Global page, a page per project and a page per role show each key's value in effect and the layer it came from: table default, global file (`agents.*`), profile in the global file, project file, profile in the project file, or environment variable. A value set at the scope you view is bold, an inherited one grey. A literal in a secret-typed key shows as `<masked>`; an `env:NAME` reference shows as written and is never resolved. The form refuses to save a literal there, while [Raw JSON](#raw-json) shows the file as written. A file that cannot be read shows as empty, with a banner naming it. The **Advanced** tables' Global and Project columns do not read the user file's `projects.<slug>` section; it is written through **Saves to** or edited in [Raw JSON](#raw-json) as part of the global file.

### Saving

Changes from every page collect into one draft, listed under **Pending changes** with the merge gate keys flagged. The draft is kept in the browser tab until you press Save or Discard. A draft over several projects is one save: nothing is written unless every changed file passes:

- the file is still the one the page showed and has not changed on disk since the draft was started;
- no run is going: a save of a project file is refused while that repository has a live run lane (a live process, a record under 6 hours old), and a save of the global file while any registered repository has one. When that cannot be told (an unreadable index or lane record) the save is refused too;
- the config loader's own checks (`pipeline-config.sh --dump`, over temporary copies) report nothing but unknown keys, which are warnings. A repo-only key in the global file, a secret-shaped value, an invalid value or an unusable profile refuses;
- the active profile is not being deleted.

Each file is written through a temporary file beside it and renamed into place. An existing file keeps its mode, and a symlinked one keeps its link.

### Raw JSON

**Raw JSON** at the foot of the side menu opens the whole file in a text editor with line numbers, for `_note` keys, nested lists and keys the form has no row for, and to repair a file that does not parse, which the form shows read-only. The file select offers the global file, the current project's file and the file of every project the fleet view can open. **Format** re-indents valid JSON to 2 spaces. The editor and the form share the draft: a change made in one shows in the other before saving, and a text that has only been typed is saved as typed. The **Pending changes** list of a raw edit shows a literal at or below a secret-typed key as `<masked>`, the way the form pages do; an `env:NAME` reference shows there as written, and so do the `(unset)` and `(removed)` markers. The editor itself keeps showing the file as written.

Each edit is checked the way a save is. Problems are listed as errors or warnings, with the line of the key's name where it can be found, and a checks list covers valid JSON, secret-shaped values, profile names and the active profile, repo-only keys in the global file and unknown keys; one that did not run (an unparseable file, a loader that stopped early) shows as "not checked". **Fix it** renames an unknown key to the loader's suggestion. **Move it to a project…** takes a repo-only key out of the global draft and puts it in the draft of the project you pick (refused when that project already sets it); Save then writes both files. Errors disable Save; warnings do not.

### Projects

The project list is the [project map](#project-map)'s registry, `<TALOS_HOME>/maps/index.json`; starting the page in a checkout that is not listed adds it. The header's project switcher searches it, and the fleet view lists it and marks a project whose folder is missing.

- **Add a project** takes the absolute path of a checkout and runs `talos.sh map` there, offline. **Browse…** beside the field lists the home directory's folders one at a time and the card suggests the git checkouts a bounded scan finds there, so a path never has to be typed (#1298); see [the fleet view](#the-fleet-view).
- **Remove from list** runs `talos.sh map --forget`: it drops the project from Talos's list and deletes no file and no config.
- **Link to…** opens a `<TALOS_HOME>/*.pipeline.json` that no entry uses as a project's file, for this session only.

## Mission Control panels

The Fleet view (`/`), a project's Dashboard (`/map/<file>`) and its Settings page render the Mission Control deck (#1359) from records Talos already writes. Every panel is a `data-part` element, so the layout is testable without a browser: `scripts/talos_mission_control.py` renders it, and `tests/test-ui-mission-control.sh` reads it with an HTML parser.

| Panel | Shows | Reads |
| --- | --- | --- |
| `header` | brand, project switcher, tabs (Settings keeps its cog), profile control, `updated …` meta, `N / M lanes live` chip, theme switch | the map registry, `run.max_lanes`, lane records |
| `ticker` | the last 16 events: time, kind dot, tag, one line | `events.jsonl` |
| `hero` | the page title (the project name on a Dashboard, Fleet on `/`), the registered-project count, when the last merge was, and the **Add a project** / **Run the queue** actions | the map registry, `events.jsonl` `merged` events |
| `kpis` | Running now (lanes held / `run.max_lanes`), Needs you (blocked count and oldest age), Queue (`collect.queued`), Merged · 7d and Tokens · 7d (sparkline, week-over-week delta, tokens per merged PR) | `events.jsonl`, `state.json`, lane records |
| `pipeline` | one node per stage of the project's resolved flow (on the Fleet, every stage the projects run, in the default order), then Merge: in-flight count, issue chips, 7-day average stage time, `when <condition>` on a conditional stage, observer badges; a facts strip with oldest in flight, attempts, fix rounds per merged PR, lanes held and `merge.queue_lock` | `pipeline-next.py flow` (`pipeline.stages`, `pipeline.stage_when`), `events.jsonl`, lane records, `state.json`, observer result files |
| `lanes` | one card per lane record (progress ring, step track, lane/repo/role/model/runner pills, fix-round and observer tags, time in stage and tokens) plus one dimmed free card per empty slot | lane records, `agents.roles.<role>` |
| `needs` | blocked issues, oldest first: repo, age, title, reason, then `All N blocked issues` | `state.json`'s collect, `events.jsonl`'s `blocked`/`budget-blocked` summaries |
| `throughput` | merged per day as bars, with 7D / 14D / 30D fragment chips (14D by default) | `events.jsonl` `merged` events |
| `tokens` | 7-day token sum per role, and the share served from cache | `events.jsonl` `tokens` and `cache_read_tokens` |
| `gates` | one row per flow stage: the last 14 verdict cells (pass, fix round, blocked, observer failed it, skipped, no run) and the pass rate | `events.jsonl` verdicts |
| `quality` | a radial gauge of the average judge score with the passing score, chips by stage/profile/model, `N% of stages sampled · advisory, never gates`, or "No scores yet" | `scorer` events (#1352) |
| `projects` (fleet only) | one card per registered project: state pill, merged/in flight/needs/tokens, merged-with-no-fix-round bar, provider and profile pills, Dashboard/Settings/run/… actions | the map registry, `events.jsonl`, `state.json` |
| `add-project` (fleet only) | the path box, Browse…, Add and the nearby suggestions | the map registry |
| `config-files` (fleet only) | each unlinked config file with its Link to select | `<TALOS_HOME>/*.pipeline.json` |
| `facts`, `profiles`, `cascade`, `stages`, `observers`, `limits`, `notifications`, `resolved`, `skills` (settings) | the four fact cards with layer badges; one profile card per loader-merged name; the DEFAULT→…→RESOLVED cascade; flow-ordered stage rows with `aria-pressed` switches, effort meters and runs-when, reordered by dragging a row or with the arrow keys on its handle; one Observers card per `observers` entry, marked `ignored` with the reason when the loader would drop it; token bars against `limits.tokens_per_issue`; notification sinks and event chips; the `--show` key/value/layer table; the winning skill per name | `pipeline-config.sh --show`, `talos.pipeline.json`, `events.jsonl`, lane records |

Observer results are read from `<git common dir>/talos/observers`: `<issue>/<role>/*.json`, and `<issue>/last.json`, which is what a finished run leaves (one observer's findings per issue). A card's last result is the newest of these naming it: its finding count, or "clean" when that record holds none. An observer no record names reads "no result recorded". The event chips are `merged`, `blocked`, `budget`, `digest` plus every name in `notifications.events`.

**Run the queue** and a project card's **▶** show the command to run in that project's folder; the page starts no run itself. The earlier layouts stay below the deck, folded: **Earlier fleet layout** on the Fleet, **Edit agents & models** and **Edit every key** on Settings, which the rail's links open.

The page never collects new data: each figure is a sum, count or average of those files. A panel whose feature is not merged yet (#1341, #1352, #1354, #1355, #1356) renders from that feature's records when they exist and falls back as described above (the built-in stage order, an empty state). All motion is plain CSS behind `prefers-reduced-motion`, no page loads a web font or an external script, and the Dashboard runs no script at all: its range chips are fragment targets.

## Config key reference

Every config key, generated from `scripts/pipeline-defaults.sh`, the only place a default is written. Regenerate after changing that table with `python3 tests/gen-config-table.py --write docs/reference.md`; `tests/test-docs-config-table.sh` fails while the two disagree. What a key does is described in the section named by its prefix; an unknown key warns and is ignored ([Configuration](#configuration)).

- **Type:** `str`, `path`, `int`, `float`, `bool`, `enum`, `list`, `map` (a mapping of ordinary config keys: a layer's shape, never a value of its own), or `secret` (holds an `env:NAME` reference, never a value).
- **Default:** what `pipeline-config.sh KEY` prints when no layer sets the key. `-` is empty. `derived` means the value is computed (below).
- **Env override:** a non-empty variable of this name beats both files.
- **Scope:** `any` can be set in the user-level file; `repo` only in the repo's `talos.pipeline.json`; `user` only at the top level of the user-level file (one choice per machine).
- `*` in a key stands for a dynamic segment (a role name, a status name, a profile name).

Derived defaults: `base_branch` is the default branch as `origin/HEAD` names it — the full name after `refs/remotes/origin/`, so a branch with a slash such as `release/v2` stays whole — else `main`; `repo`, `vcs.repo` and `board.owner` come from the git remote or `gh`; `vcs.repo` is read from the `origin` remote first (a github.com or gitlab.com URL, no API call) and `gh api` is asked only when the remote does not parse, such as an SSH alias host, and a repo resolved either way is exported as `PIPELINE_REPO` to the verb processes it starts, so a routing pass looks it up at most once; `agents.restamp_model`, `agents.restamp_effort` and every `agents.roles.<role>.<key>` fall back role, then global, then `agents.model` / `agents.effort`; `merge.forbidden_files` is a built-in pattern list; `merge.approval_waiver_paths` defaults to `*.md`, `docs/**`, `CHANGELOG.md`, `*.example` and `merge.union_paths` to `CHANGELOG.md`; `board.statuses.*` and `board.status_map.*` take the pipeline's own status names; `pr.draft` is resolved by `scripts/pipeline-draft-check.sh` ([Gates: verify, QA, CI and merge](#gates-verify-qa-ci-and-merge)). `verify.qa_mode` is `ci` when `merge.required_checks` is set, else `local`.

<!-- config-table:start (generated by tests/gen-config-table.py; do not edit) -->

#### (top level)

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `base_branch` | str | derived | `PIPELINE_BASE_BRANCH` | repo |
| `repo` | str | derived | - | repo |
| `verify` | list | - | - | repo |
| `observers` | list | - | - | repo |

#### vcs.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `vcs.provider` | enum | `github` | - | repo |
| `vcs.repo` | str | derived | `PIPELINE_REPO` | repo |
| `vcs.token_env` | str | - | - | any |
| `vcs.azure.org_url` | str | - | - | repo |
| `vcs.azure.project` | str | - | - | repo |
| `vcs.azure.work_item_type` | str | `Product Backlog Item` | - | repo |
| `vcs.azure.area_path` | str | - | - | repo |
| `vcs.file.source.path` | path | `plan.md` | - | repo |

#### board.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `board.enabled` | bool | `true` | - | repo |
| `board.stage_label` | bool | `false` | - | repo |
| `board.url` | str | - | - | repo |
| `board.project_number` | int | - | `PIPELINE_PROJECT_NUMBER` | repo |
| `board.owner` | str | derived | `PIPELINE_BOARD_OWNER` | repo |
| `board.status_field` | str | `Status` | `PIPELINE_STATUS_FIELD` | repo |
| `board.iteration_field` | str | - | - | repo |
| `board.statuses.*` | str | derived | - | repo |
| `board.status_map.*` | str | derived | - | repo |
| `board.azure_team` | str | - | - | repo |
| `board.azure_board` | str | - | - | repo |
| `board.azure_columns.*` | str | - | - | repo |
| `board.azure_states.ready` | str | `New` | - | repo |
| `board.azure_states.in_progress` | str | `Committed` | - | repo |
| `board.azure_states.in_review` | str | `Committed` | - | repo |
| `board.azure_states.done` | str | `Done` | - | repo |
| `board.azure_states.*` | str | derived | - | repo |

#### verify.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `verify.commands` | list | - | - | repo |
| `verify.qa_mode` | enum | `local` | - | repo |
| `verify.targeted` | bool | `true` | - | any |
| `verify.ci_scope` | enum | `full` | - | repo |
| `verify.ci_covers` | bool | `true` | - | repo |
| `verify.targeted_commands` | list | - | - | repo |
| `verify.dev_tests` | list | - | - | repo |
| `verify.e2e` | str | - | - | repo |
| `verify.guide` | str | `VERIFY.md` | - | repo |
| `verify.e2e_artifacts.dir` | str | - | - | repo |
| `verify.e2e_artifacts.include` | list | - | - | repo |
| `verify.e2e_artifacts.max_files` | int | `12` | - | repo |
| `verify.e2e_artifacts.max_mb` | int | `25` | - | repo |
| `verify.walk.specs` | list | - | - | repo |
| `verify.walk.max_mb` | int | `50` | - | repo |
| `verify.walk.require_video` | bool | `false` | - | repo |
| `verify.walk.ui_paths` | list | - | - | repo |
| `verify.ready` | list | - | - | repo |
| `verify.teardown` | list | - | - | repo |
| `verify.ci_wait_s` | int | `900` | - | any |
| `verify.ci_requeue_stuck` | bool | `true` | - | any |
| `verify.timeout_ms` | int | `600000` | - | any |

#### review.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `review.guide` | str | `REVIEW.md` | - | repo |

#### developer.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `developer.checklist` | str | - | - | repo |

#### tests.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `tests.e2e_journeys` | list | - | - | repo |

#### merge.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `merge.auto` | bool | `true` | - | any |
| `merge.method` | enum | `squash` | - | any |
| `merge.required_checks` | list | - | - | repo |
| `merge.forbidden_files` | list | derived | - | repo |
| `merge.forbidden_files_replace` | bool | `false` | - | repo |
| `merge.forbidden_files_allow` | list | - | - | repo |
| `merge.approval_waiver_paths` | list | derived | - | repo |
| `merge.union_paths` | list | derived | - | repo |
| `merge.generated_paths` | list | - | - | repo |
| `merge.generate_command` | str | - | - | repo |
| `merge.auto_sync` | bool | `true` | - | any |
| `merge.require_current_base` | bool | `true` | - | any |
| `merge.queue` | enum | `off` | - | any |
| `merge.queue_ci` | enum | `pr` | - | any |
| `merge.queue_batch` | int | `3` | - | any |
| `merge.queue_branch_prefix` | str | `talos/queue/` | - | any |
| `merge.queue_timeout_s` | int | `3600` | - | any |
| `merge.queue_retry` | int | `1` | - | any |
| `merge.queue_lock` | enum | `local` | - | any |
| `merge.queue_lock_ttl_s` | int | `600` | - | any |
| `merge.queue_solo_labels` | list | - | - | any |
| `merge.queue_solo_paths` | list | - | - | any |
| `merge.queue_precheck` | str | - | - | repo |
| `merge.queue_precheck_timeout_s` | int | `300` | - | any |

#### issues.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `issues.label_filter` | str | `pipeline:ready` | `PIPELINE_LABEL_FILTER` | repo |
| `issues.skip_labels` | list | `pipeline:blocked, wontfix` | - | repo |
| `issues.max_parallel` | int | `1` | - | any |
| `issues.assignee` | str | `self` | - | any |
| `issues.claim` | bool | `true` | - | any |
| `issues.prefer_current_sprint` | bool | `false` | - | any |

#### pipeline.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `pipeline.risk_areas` | list | - | - | repo |
| `pipeline.stages` | list | - | - | repo |
| `pipeline.stage_when.*` | list | - | - | repo |

#### identity.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `identity.name` | str | - | - | any |

#### execution.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `execution.isolation` | enum | `worktree` | - | any |
| `execution.worktree_warn_threshold` | int | `10` | - | any |
| `execution.orchestrator` | enum | `code` | - | any |
| `execution.context_budget_tokens` | int | `150000` | - | any |

#### roles.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `roles.validator` | bool | `true` | - | any |
| `roles.pm` | bool | `true` | - | any |
| `roles.pm_skip_when_spec_present` | bool | `true` | - | any |
| `roles.qa` | bool | `true` | - | any |
| `roles.reviewer` | bool | `true` | - | any |
| `roles.security` | bool | `true` | - | any |
| `roles.adversarial` | bool | `false` | - | any |
| `roles.docs` | bool | `true` | - | any |
| `roles.docs_mode` | enum | `auto` | - | any |
| `roles.planner` | bool | `false` | - | any |
| `roles.fix_on_first_findings` | bool | `false` | - | any |
| `roles.required_when.*` | list | - | - | repo |

#### qa.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `qa.unverifiable` | enum | `note` | - | repo |
| `qa.browser` | enum | `off` | - | repo |

#### docs.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `docs.paths` | list | `README.md, docs/*, scripts/pipeline-defaults.sh` | - | any |

#### comments.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `comments.enabled` | bool | `true` | - | any |
| `comments.header` | str | `**Agent:** {role} (talos)` | - | any |
| `comments.templates_dir` | path | `templates/comments` | - | any |

#### notifications.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `notifications.slack_channel` | str | - | `PIPELINE_SLACK_CHANNEL` | any |
| `notifications.discord_channel` | str | - | `PIPELINE_DISCORD_CHANNEL` | any |
| `notifications.buzz_channel` | str | - | `PIPELINE_BUZZ_CHANNEL` | any |
| `notifications.buzz_relay` | str | - | `PIPELINE_BUZZ_RELAY` | any |
| `notifications.buzz_timeout_s` | int | `15` | - | any |
| `notifications.slack.webhook` | secret | - | - | any |
| `notifications.discord.webhook` | secret | - | - | any |
| `notifications.teams.webhook` | secret | - | - | any |
| `notifications.slack.bot_token` | secret | - | - | any |
| `notifications.discord.bot_token` | secret | - | - | any |
| `notifications.buzz.bot_key` | secret | - | - | any |
| `notifications.templates_dir` | path | `templates/notifications` | - | any |
| `notifications.threading` | bool | `true` | - | any |
| `notifications.events` | list | - | - | any |
| `notifications.cmd` | str | - | - | any |
| `notifications.cmd_timeout_s` | int | `10` | - | any |

#### agents.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `agents.runner` | enum | `claude` | - | any |
| `agents.subagents` | enum | `auto` | - | any |
| `agents.runner_args` | str | - | - | any |
| `agents.runner_cmd` | str | - | - | any |
| `agents.claude_allowed_tools` | list | - | - | any |
| `agents.claude_permission_mode` | enum | - | - | any |
| `agents.model` | str | - | - | any |
| `agents.model_from` | str | - | - | any |
| `agents.model_match` | str | - | - | any |
| `agents.model_from_allow` | list | - | - | any |
| `agents.restamp_model` | str | derived | - | any |
| `agents.effort` | enum | - | - | any |
| `agents.restamp_effort` | enum | derived | - | any |
| `agents.roles.*.model` | str | derived | - | any |
| `agents.roles.*.runner` | enum | derived | - | any |
| `agents.roles.*.runner_cmd` | str | derived | - | any |
| `agents.roles.*.profile` | str | derived | - | any |
| `agents.roles.*.claude_allowed_tools` | list | derived | - | any |
| `agents.roles.*.claude_permission_mode` | enum | derived | - | any |
| `agents.roles.*.restamp_model` | str | derived | - | any |
| `agents.roles.*.effort` | enum | derived | - | any |
| `agents.roles.*.restamp_effort` | enum | derived | - | any |
| `agents.fallback` | list | - | - | any |
| `agents.roles.*.fallback` | list | derived | - | any |
| `agents.provider_down_s` | int | `900` | - | any |
| `agents.stage_timeout_s` | int | - | - | any |
| `agents.roles.*.stage_timeout_s` | int | derived | - | any |
| `agents.context_window` | int | - | - | any |
| `agents.roles.*.context_window` | int | derived | - | any |
| `agents.capture_usage` | bool | `true` | - | any |
| `agents.claude_api_credits` | bool | `false` | - | any |
| `agents.profile` | str | - | `TALOS_PROFILE` | any |
| `agents.mode` | enum | - | - | any |

#### projects.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `projects.*` | map | - | - | any |

#### limits.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `limits.max_fix_attempts` | int | `3` | `MAX_FIX_ATTEMPTS` | any |
| `limits.max_total_dispatches` | int | `8` | - | any |
| `limits.same_area_rounds` | int | `2` | - | any |
| `limits.max_retries` | int | `5` | - | any |
| `limits.tokens_per_issue` | int | - | - | any |
| `limits.warn_at` | float | `0.8` | - | any |

#### spend.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `spend.comment` | bool | `true` | - | any |

#### pr.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `pr.draft` | bool | derived | - | any |
| `pr.ready_gate` | enum | `off` | - | any |

#### ci.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `ci.parallel_with_qa` | bool | `true` | - | any |
| `ci.known_flakes` | list | - | - | repo |

#### markers.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `markers.trusted_authors` | list | - | - | repo |
| `markers.verify_authors` | bool | `true` | - | repo |

#### hooks.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `hooks.pre_dispatch` | str | - | - | any |
| `hooks.post_stage` | str | - | - | any |
| `hooks.timeout_s` | int | `30` | - | any |

#### events.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `events.enabled` | bool | `true` | - | any |
| `events.path` | path | `talos/events.jsonl` | - | any |

#### map.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `map.enabled` | bool | `true` | - | any |

#### dashboard.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `dashboard.autostart` | bool | `true` | - | any |
| `dashboard.port` | int | - | - | user |

#### run.*

| Key | Type | Default | Env override | Scope |
|---|---|---|---|---|
| `run.lanes_dir` | path | - | - | any |
| `run.max_lanes` | int | `4` | - | any |
| `run.on_wait` | enum | `exit` | - | any |

<!-- config-table:end -->

## Profiles, runners and fallback

Three independent choices: **mode** (who spawns a stage), **runner** (which CLI executes it) and **model/effort**. A **profile** bundles them under one name. Talos never calls a model API itself; every runner must be an agentic CLI (it runs shell commands and edits files).

### Modes and runners

- `native`: the harness's own subagent tool (Claude Code's Agent); parallel issues, worktree isolation.
- `adapter`: one headless CLI call per stage through `scripts/pipeline-agent.sh <role> -`; sequential, set `issues.max_parallel: 1`.
- `inline`: the orchestrating session plays every role itself (pi, weak or local models).

The mode decides who spawns a stage in the LLM loop (`execution.orchestrator: llm`). The default code driver spawns no subagent: `talos.sh run` sends every stage through `pipeline-agent.sh`, one at a time, as the `adapter` line says, whatever the mode is. So the "Adapter" entries under [Per-role model, effort and runner](#per-role-model-effort-and-runner) are the ones that apply by default: the built-in `claude` runner passes the role's model as `--model <m>` and its effort as `--effort <level>` (an explicit `--model` or `--effort` in `agents.runner_args` wins; a re-stamp uses `restamp_effort`), while `pi`, `codex`, `gemini` and `antigravity` take no `model` or `effort` from the config (`agents.runner_args` adds a flag for all roles; a `custom` runner reads `$TALOS_MODEL` and `$TALOS_EFFORT`).

`agents.subagents` is `auto` (default), `true` or `false`: `auto` is `native` on Claude Code (and on an unknown harness when the runner is `claude`), elsewhere `inline` for runner `pi`, else `adapter`; `false` is `inline` for runner `pi`, else `adapter`; `true` is `native`. `agents.mode` (`native|adapter|inline`) sets it directly. The harness is `CLAUDECODE=1` or `TALOS_HARNESS` (for example `pi`; it wins). Claude Code provides all three modes, any other declared harness `adapter` and `inline`.

`agents.runner` is `claude` (default), `pi`, `codex`, `gemini`, `antigravity` or `custom`; `agents.runner_args` (a list, one value for all roles) adds arguments to the built-in ones.

Invocations (the prompt is the last argument): `claude -p --setting-sources project [args]`, `pi -p [args]`, `codex exec [args]`, `gemini [args] -p`, `agy [args] -p`, and for `custom` `sh -c "$runner_cmd"` with the prompt on stdin. The prompt is the role body (frontmatter stripped), a `---` line, then the stage prompt. Per harness: [Install and setup](#install-and-setup). On the native path, a role whose runner is not `claude` goes through `pipeline-agent.sh`; the rest stays native.

### Per-role model, effort and runner

Each key resolves `agents.roles.<role>.<key>`, then `agents.<key>` — except that `model`, `effort`, `runner`, `runner_cmd` and `context_window` consult a borrowed profile instead of `agents.<key>` when the role sets `profile` ([Profiles](#profiles)).

| Key | Effect |
|---|---|
| `model` | Native spawn: full ID or `opus`/`sonnet`/`haiku` (an alias-only harness gets the family alias); unset means the session model. Adapter: the built-in `claude` runner gets `--model <m>`; `pi`, `codex`, `gemini` and `antigravity` ignore it; `custom` gets `$TALOS_MODEL`. |
| `effort` (`low\|medium\|high\|max`) | Adapter: the built-in `claude` runner gets `--effort <level>` when one resolves (an explicit `--effort` in `agents.runner_args` wins; unset passes nothing, so the CLI default applies); `pi`, `codex`, `gemini` and `antigravity` ignore it; `custom` gets `$TALOS_EFFORT`. Native: advisory; commit `effort:` in the role file, `pipeline-agent.sh --check-effort <role>` flags a mismatch. |
| `context_window` (int tokens, 1024-100000000) | Adapter: the built-in `claude` runner's child gets `CLAUDE_CODE_AUTO_COMPACT_WINDOW=<n>` when one resolves, unless the caller already exported that variable; `custom` gets `$TALOS_CONTEXT_WINDOW` (unset when none); `pi`, `codex`, `gemini` and `antigravity` ignore it. A claude stage on a non-Anthropic endpoint with no window resolved and no exported `CLAUDE_CODE_AUTO_COMPACT_WINDOW` prints one `talos: notice:` line naming `agents.context_window`. |
| `runner`, `runner_cmd` | Both paths; `runner_cmd` is read only for `custom`. No per-role `runner_args`. |
| `profile` (another profile's name) | Borrow that profile's **connection** for this role alone (#1214): `runner`, `runner_cmd`, `model`, `effort`, `claude_api_credits` and `context_window` resolve from its view, and `runner_args` — which has no per-role key — comes from it whole. A non-empty value on this role's own entry wins over the borrowed one; a borrowed profile that sets no `context_window` means no cap, even when the active profile sets one. Nothing else moves: mode, prompts, gates, `claude_allowed_tools`, timeouts, the restamp pair and the fallback chain stay the active profile's. One hop only. See [Profiles](#profiles). |
| `restamp_model`, `restamp_effort` | Delta re-review of a stale approval: role restamp, global restamp, then `model` / `effort`. Adapter: when the dispatch is a re-stamp (`TALOS_SHAPE=restamp`, which `talos.sh run` sets for the docs re-stamp and the LLM loop sets on every adapter re-stamp), `restamp_model` is the attempt's model (the `claude` runner's `--model`, `TALOS_MODEL`, the stage event) and the `claude` runner applies `restamp_effort` as `--effort`; a failover profile entry keeps its own `model` and `effort`. |

The user-level file `${TALOS_HOME:-~/.talos}/talos.pipeline.json` applies to every repo and accepts every key except the repo-only ones; a `runner_cmd` there runs in every repo, so keep only trusted values in it.

See the result with `bash scripts/pipeline-agent.sh --resolve <role>` (`runner= runner_cmd= model= effort=`, plus ` fallback=` for a role with a chain and ` profile=<name> origin=role-profile` for a role borrowing another profile's connection) and `--resolve-all` (one row per role with `origin=project|global|session default`).

Shipped `agents/*.md` carry no `model:` line: the Talos config is the only place a model is set, and `--resolve-all` warns when a role file under `.claude/agents/` or `${CLAUDE_CONFIG_DIR:-~/.claude}/agents/` has one.

### Profiles

`agents.profiles.<name>` holds any subset of `agents.*` plus `mode` and the profile-only `max_parallel`; `agents.profile` or env `TALOS_PROFILE` selects one (names: 1-32 characters of `A-Za-z0-9_-`, starting with a letter or digit). Both the selection and the profile itself resolve in the merged config, so a project's entry in the user file's `projects` section can select (or define) a profile for you alone in one repository ([Per-project user overrides](#per-project-user-overrides)).

```json
{ "agents": { "profile": "claude", "fallback": ["local"],
  "profiles": {
    "claude": { "mode": "native", "model": "sonnet", "roles": { "security": { "model": "opus" } } },
    "local":  { "runner": "pi", "mode": "inline", "model": "glm-5.3-flash" }
} } }
```

- Order per key: environment, selected profile, base `agents.*`, default. A profile's `roles` merges role by role over the base `roles` (#1215): a role the profile names with a dict merges key by key (the profile wins per key), a role set to `null` drops the base entry for that role, and any other value replaces that role's entry. Roles the profile does not name keep their base entry, so `"roles": {}` clears nothing. Cross-layer example: a repo commits `agents.roles.qa.claude_allowed_tools` and the operator's user-file profile `claude` sets only `roles.security.model` — under `TALOS_PROFILE=claude` the repo's `qa` entry survives and `security.model` comes from the profile.
- `agents.profiles.<name>.max_parallel` (#1316) caps `issues.max_parallel` while that profile is active. It is a ceiling, never a floor: the effective value is the smaller of the resolved `issues.max_parallel` and the cap, so `"local": { "max_parallel": 2 }` over a repo's `4` runs two issues at once, and a cap above the resolved value changes nothing. With no profile active, or an active profile that sets no cap, `issues.max_parallel` is exactly what the layers resolve. Every profile's `max_parallel` is validated at config load whichever profile is in use: `0`, a negative, a fraction, a bool or any string (`"2"` included) stop with `pipeline-config: reason=profile-max-parallel-invalid key=agents.profiles.<name>.max_parallel value=<v>` (exit 4). A value the cap lowered is credited to the capping profile: `pipeline-config.sh --show issues.max_parallel` reads layer `profile:<name>`, `project-profile:<name>` or `user-project-profile:<name>` depending on which file holds the cap key (the settings page shows "global (profile <name>)" and the like); an uncapped value keeps the layer it came from.
- `agents.roles.<role>.profile: "<other>"` (#1214) makes one role borrow another profile's **connection**: `runner`, `runner_cmd`, `model`, `effort`, `claude_api_credits` and `context_window` resolve from that profile's *resolved* view (its `roles.<role>.<key>`, else its `<key>`), as if it were the active profile for this role alone, and `runner_args` — which has no per-role key — is taken from it whole. The window belongs to the model behind the connection, so a borrowed profile that sets no `context_window` gives the role no cap, whatever the active profile sets (#1243). A non-empty value on the referring entry itself wins (`profile` excepted). Everything else keeps the active profile's value: mode and harness, prompts, gates, `claude_allowed_tools`, timeouts, the restamp pair and the fallback chain. A role borrows an endpoint, not a configuration. **One hop only**: the referenced profile's own `roles.<role>.profile` is never followed.

  ```json
  { "agents": { "profile": "local", "roles": { "adversarial": { "profile": "claude" } },
    "profiles": {
      "claude": { "mode": "native", "model": "opus", "claude_api_credits": true },
      "local":  { "mode": "adapter", "model": "glm-5.3-flash",
                  "runner_args": ["--settings", "{\"env\":{\"ANTHROPIC_BASE_URL\":\"http://127.0.0.1:8080\"}}"] }
  } } }
  ```

  Here the adversarial review runs on real Opus while every other role stays on the local gateway: the same `claude` binary, `--model opus`, no `--settings`, and the plan's API credits the `claude` profile turns on — with `local` active, `--resolve adversarial` ends `profile=claude origin=role-profile` and every other role's row is unchanged.
- A bad reference is a config error, not a runtime condition, and is reported at config load whatever the active profile is — including none: an unknown name gives `reason=role-profile-unknown role=<r> name=<x>` (exit 4), and a reference to the active profile itself, or to a profile that points back at the referring one or at itself, gives `reason=role-profile-cycle role=<r> name=<p>` (exit 4). Both use the same `pipeline-config:` failure as `profile-unknown`. A referenced profile that exists but cannot run — its runner CLI is off `PATH`, its mode is not provided by the harness — refuses the dispatch before any runner starts: `pipeline-agent: reason=role-profile-unusable role=<r> profile=<p> detail=<why>` (exit 4). There is never a silent fallback to the active profile's endpoint: a stage told to run somewhere else either runs there or the run stops.
- **Model from a gateway (#1216).** A profile that routes stages to a local OpenAI-compatible gateway can let Talos read the model id from it instead of pinning a string that drifts whenever the gateway loads another model: `"local": { "runner": "claude", "model": "auto", "model_from": "http://127.0.0.1:9000/v1/models" }`.
  - `agents.model_from` (any `agents.*` level, a profile included) is an `http`/`https` URL of a `/v1/models` list. At stage start, before any runner starts, a stage whose model is `auto` or unset GETs it (5 s timeout, no proxy, no redirect followed, at most 1 MB) and runs on the first `data[].id` (ids holding whitespace or a control character are skipped), or on the first one `agents.model_match` (a Python regex, `re.search`) matches. The id is the stage model everywhere the model is used (the `claude` runner's `--model`, `$TALOS_MODEL`, the stage event's `model`), and the attempt's environment also gets `ANTHROPIC_MODEL`, `ANTHROPIC_DEFAULT_OPUS_MODEL`, `ANTHROPIC_DEFAULT_SONNET_MODEL` and `ANTHROPIC_DEFAULT_HAIKU_MODEL` set to it, so `--settings` aliases need not hard-code it. A concrete model, or an explicit `--model` in the `claude` runner's `runner_args`, wins and nothing is fetched. A failover profile entry runs on its own configured model, with no fetch. A role that borrows another profile's connection (`agents.roles.<role>.profile`) reads `model_from` and `model_match` from that profile, as it reads its model and `runner_args`: a role borrowing a profile without `model_from` fetches nothing, and a role borrowing one with it resolves through that gateway whatever profile is active.
  - Loopback rule: every `model_from` in the config (the base one and every profile's, active or not) must carry no userinfo and name `localhost`, an address in `127.0.0.0/8` or `::1`, or a host listed in `agents.model_from_allow` (host names, case-insensitive exact match). The allow-list is honoured from the user-level file only (its top level or its `projects.<slug>` section); a copy in the repo file, top level or in a profile, is dropped with one `pipeline-config:` note, so a committed config can reach loopback only. Otherwise config load stops with `pipeline-config: reason=model-from-refused key=<dotted key> why=scheme|userinfo|host-not-allowed` (exit 4), like an unknown profile.
  - A gateway that needs a token: put `MODEL_FROM_TOKEN=<token>` in `${TALOS_HOME:-~/.talos}/.env` (the user-level file only, same trust check as the other secrets); it is sent as `Authorization: Bearer <token>`. Without it no `Authorization` header is sent. The token never goes in a config file.
  - A failed read stops the stage before any runner starts, exit 4, never a fallback to another model: `pipeline-agent: reason=model-resolve-failed role=<r> url=<u> why=<w>`, `<w>` one of `unreachable`, `http-<code>`, `bad-json`, `empty` (no usable id), `no-match`, `bad-match` (`model_match` is not a valid regex).
  - `pipeline-agent.sh --resolve <role>` and `--resolve-roles` print `model=auto(<id>)` for such a role while the gateway answers, and `model=auto` (still exit 0) when it does not; `--resolve-roles` reads each distinct gateway URL once for all roles.
- An unknown name stops the run: `reason=profile-unknown name='x' origin=env valid=...` (exit 4), never a silent fallback to the base config.
- A profile is usable when the harness provides its mode and its runner CLI is on `PATH` (`custom`: a non-empty `runner_cmd`); with more than one candidate, a runner marked down in `providers.json` is passed over too (a lone candidate is used anyway). Candidates are `[profile, ...fallback entries naming a profile]`; the first usable is active, each one passed over is `PROFILE_SKIPPED=<name> reason=<why>`. None usable: `reason=profile-unusable` (exit 4). The one exception is map drawing: `talos.sh map` (plain, `--refresh`, `--forget`) sets `TALOS_PROFILE_RUNNER_OPTIONAL=1` for itself, and then a profile skipped only because its runner CLI is not on `PATH` (`runner-*-not-on-path`) does not stop the config load: it continues with the requested profile, since drawing a map dispatches no stage. `profile-unknown`, a harness-mode mismatch and a `custom` runner with no `runner_cmd` still fail, and `talos.sh` clears an inherited `TALOS_PROFILE_RUNNER_OPTIONAL` for every other verb, so `run`, `prompt` and `next` never relax the check.
- `bash scripts/talos.sh env` prints `HARNESS`, `PROFILE`, `PROFILE_ORIGIN`, `HARNESS_ORIGIN`, `AGENTS_MODE`, `PROFILE_SKIPPED` and a `PROFILE_INFO` per profile once profiles are configured or `TALOS_PROFILE` / `TALOS_HARNESS` is set.

### Custom runner contract

`runner_cmd` runs as `sh -c` in the worktree with the prompt on stdin.

- Environment: `TALOS_ROLE`, `TALOS_ISSUE_NUMBER` (the caller's integer `TALOS_ISSUE`, else empty), `TALOS_WORKTREE_PATH`, `TALOS_EFFORT`, `TALOS_MODEL` (unset when none), `TALOS_CONTEXT_WINDOW` (unset when none), `TALOS_USAGE_FILE`.
- stdout is the final message. Under `talos.sh run` it needs a line starting with the role's verdict word and a colon (`CONFIRMED:`, `PASS:`, `APPROVED:`, `CLEAR:`); the developer's carries the PR URL, and the planner's carries its `PLAN:` block instead of a verdict word.
- Exit `0` ok, `75` provider error (fail over), `124` stage timeout, other non-zero a task failure.

`agents.stage_timeout_s` (60-86400, per-role override, unset = none) bounds each attempt: the runner and its children are killed, exit 124, stderr `pipeline-agent: reason=stage-timeout role=<r> after_s=<n>`. A timeout is a task failure, never a failover. Needs `perl`. Under `talos.sh run` it also bounds how long the stage's issue lease is renewed (see [Parallel runs and locking](#parallel-runs-and-locking)).

`agents.context_window` (1024-100000000 tokens, per-role override, unset = no cap; a role that borrows another profile's connection takes that profile's window, [Profiles](#profiles)) caps the auto-compaction window (#1225): the `claude` runner's child gets `CLAUDE_CODE_AUTO_COMPACT_WINDOW=<n>`, a `custom` runner gets `$TALOS_CONTEXT_WINDOW`, the other built-in runners get neither. An unset key adds nothing: a `CLAUDE_CODE_AUTO_COMPACT_WINDOW` you exported yourself always wins, and with no window resolved an exported `TALOS_CONTEXT_WINDOW` passes through to the custom runner untouched (a resolved key overwrites it — that variable is Talos's own export). Behind a non-Anthropic endpoint (`ANTHROPIC_BASE_URL` in the environment, or `env.ANTHROPIC_BASE_URL` in the last `--settings` JSON of `agents.runner_args`) Claude Code cannot size the model's real window, so a long stage never compacts and overflows the context; such a claude stage with no window resolved and no `CLAUDE_CODE_AUTO_COMPACT_WINDOW` exported prints one `talos: notice:` line naming `agents.context_window` and runs anyway. A non-integer or out-of-range value is refused at config load with a `pipeline-config:` warning and reads as unset.

### Runner fallback

`agents.fallback` (also `agents.roles.<role>.fallback`, role first) is 1-5 distinct entries, each a runner or a profile name (a name that is both is the profile); `provider_down_s` is 60-86400. A bare runner uses its default model and no `runner_args`; a profile entry brings its own runner, `runner_cmd`, `runner_args`, model, effort and `stage_timeout_s`. Failover applies to the adapter path; when native Claude Code itself runs out, switch profile.

An attempt is `ok` (exit 0), `provider` (exit 75, or a line-anchored claude error in the last 20 lines: `API Error: 429|5xx|401`, `Credit balance is too low`, `usage limit reached`, `You've hit your ... limit`, a network error) or `task` (anything else, a bare `429` in prose, a timeout). Only the `hit your ... limit` line was captured from a real run; `codex`, `gemini`, `antigravity`, `pi` and `custom` classify by exit 75 only.

A `provider` exit is not counted as an attempt (`limits.max_fix_attempts`, `limits.max_total_dispatches`). The runner is marked down in `<repo-root>/.talos/providers.json` for `provider_down_s` seconds, `talos:failover role=<r> from=<a> to=<b> reason=<class:detail>` goes to stderr, a `developer` or `docs` stage's work is checkpointed and a `failover` event is logged. No other role is checkpointed: it edits no files, so a checkpoint could only commit what it left behind, such as QA screenshots. The checkpoint leaves unstaged the untracked files that predate the stage (the stage-start baseline, [Resume](#resume)). A stage that *ends* on `provider` / `quota` is marked down for the quota's own reset instead, and ends the run on a wait rather than a stop ([Every Claude pool out of quota](#every-claude-pool-out-of-quota)).

**Write guard.** A stage that already wrote is never rerun. `pipeline-vcs.sh` journals each successful write verb (comments, `create-pr`, `create-issue`, `post-approval`, `approve-pr`, `merge-pr`, `close-issue`, `record-attempt`) to `$TALOS_WRITE_LOG`; a moved `refs/remotes` ref counts as a push. Either one after a provider exit prints `talos:failover-refused role=<r> runner=<x> reason=wrote:<verbs|push>`.

**Exit 69**: chain exhausted, every runner down, or failover refused. `talos.sh run` stops with `stop reason=provider-failed rc=<75|69>` and records nothing. The run sets no label and runs no fix round, and exits 1; a re-run resumes. The exception is a chain that ends on the `provider` / `quota` classification: that is a wait, not a stop ([Every Claude pool out of quota](#every-claude-pool-out-of-quota)). Native path verbs: `pipeline-agent.sh --classify <runner> <rc> <file|->` and `--mark-down <runner> <class:detail>`.

### Every Claude pool out of quota

When the claude chain ends on `provider` / `quota` and no other runner in it succeeds, the run waits instead of stopping (#1207). `pipeline-agent.sh` marks the runner that actually ran down in `providers.json` with reason `provider-quota` and makes its last stderr line `pipeline-agent: provider-quota-exhausted retry_after_s=<s>`; `talos.sh run` reads that line and ends with `stop action=wait reason=provider-quota retry_after_s=<s>` and exit 0. `done` does not run, so no `pipeline:blocked` label is written and no attempt is counted — the same shape as the rate-limited wait ([GitHub transport](#github-transport)). Both exhausted shapes are covered: a chain ending on a quota attempt (exit 69, formerly `provider-failed`) and the API-credits path with no chain, where the plan-login rerun is out of quota too (the attempt's own exit, formerly `dispatch-failed`). A non-quota 75 or 69 keeps the `provider-failed` stop above, and the `config-mutated` stop (78) is never a quota ending whatever it classified as.

`<s>` is the seconds to the reset the quota message names: `resets <H|H:MM><am|pm>`, case-insensitive, read over the same last-20-lines window the classifier reads, taken as the next local occurrence of that clock time (tomorrow once it has passed today) and clamped to 1-86400. A message that names no reset, or names one that does not parse, gives 900. The `provider-quota` mark lives that long rather than `provider_down_s`, and its own expiry is what a later run reads.

The wait is also the answer *before* anything is dispatched: `talos.sh run` starts by reading `pipeline-agent.sh --down-rows` and, while any runner holds an unexpired `provider-quota` row, ends on the same wait with the seconds left on that row (at least 1) — no `next`, no collect, no routing pass, so a run started inside the window costs no tokens. Once the row expires, the next run routes normally. Until then the row is an ordinary down-mark for routing: a stage dispatched through `pipeline-agent.sh` outside `talos.sh run` passes that runner over when another candidate exists and uses it anyway when it is the only one ([Profiles](#profiles-runners-and-fallback)).

### Monthly API credits

Max and Team plans include monthly Claude Platform API credits, a pool separate from the plan's usage limits ([Monthly API credits for Max and Team plans](https://support.claude.com/en/articles/17154008-monthly-api-credits-for-max-and-team-plans)). A headless `claude -p` draws on them only when it runs with an API key; signed in with the plan, the same command draws on the plan's limits. Talos dispatches every claude stage signed in with the plan, so by default the credits go unused. With `agents.claude_api_credits: true` (default `false`) a built-in claude stage starts on the credits and falls back to the plan login when they run out.

**Setup.** Claim the credits as the help article describes; the key comes from the Console organization linked to the plan. Put it in the user-level `.env` (mode 0600, [Secrets](#secrets)) and switch the option on:

```
# ~/.talos/.env ($TALOS_HOME/.env when TALOS_HOME is set)
CLAUDE_API_CREDITS_KEY=<the key>
```

```json
{ "agents": { "claude_api_credits": true } }
```

No other source is read: not the exported environment, not the repo `.env`, not `~/.hermes/.env`. A stage runs "credits on" only when the option is `true`, its runner is the built-in `claude` and the file gives a non-empty value with no control character. Otherwise it is dispatched exactly as without the option; a refused file or a control character adds the usual `pipeline-secrets` line, which names the key and never the value.

| Pool | Event `pool` | The `claude` child gets |
|---|---|---|
| the plan's monthly API credits | `api` | `ANTHROPIC_API_KEY` set to the file's value, replacing one you exported |
| the plan login | `plan` | `ANTHROPIC_API_KEY` unset, also when you exported one |

The key is set for that one child only: it is in no argv, it is never exported from the agent script, and no hook, other runner or rerun inherits it. The stage's own tool calls do inherit it. They run as you and can read the file anyway, so this is documented, not prevented.

**The switch.** When the keyed attempt ends in the `provider` / `quota` class ([Runner fallback](#runner-fallback)) and wrote nothing, the stage is rerun once on the plan login with the same prompt. stderr gets one line, and a `failover` event carries the same summary:

```
talos:failover role=<role> from=claude:api to=claude:plan reason=provider:quota
```

The rerun's stdout and exit code are the stage's, and from there it is an ordinary claude attempt: with `agents.fallback`, a provider error fails over to the next entry as it does today. The runner did not change, so nothing is marked down in `providers.json` and nothing is checkpointed. The key pool on its own is not remembered: a later stage makes one failing attempt on the key, then switches. When the plan login is out too, the stage *ends* on `provider` / `quota`, and that ending marks the runner down and turns the run into a wait ([Every Claude pool out of quota](#every-claude-pool-out-of-quota)).

- **Write guard.** The rerun follows the write guard above. A keyed attempt that already wrote (a journalled write verb, a moved `refs/remotes` ref, or a missing or unreadable journal) is not rerun: `talos:failover-refused role=<role> runner=claude reason=wrote:<verbs>` (or `reason=write-log-unreadable`) and exit 69. This is the one case where an exhausted pool stops the stage.
- **No fallback on any other failure.** `API Error: 401` (an invalid or revoked key included), `429`, a 5xx, a network error, a task failure and a stage timeout keep today's behaviour: no rerun on the plan login, the same exit code, and with a chain the same failover to the next entry. A wrong key fails the stage; it never runs on the plan silently.
- **Not yet captured.** The error text of an exhausted credit pool has not been captured from a real run. The switch relies on the existing `quota` patterns (`Credit balance is too low`, `usage limit reached`); if the real text differs, the stage fails as `task`, as it does today.
- **Auto-reload bills money.** With auto-reload on, or with purchased credits, in the Console, an exhausted monthly pool does not fail: the requests are billed, Talos never sees an error and never falls back to the plan. Turn auto-reload off to keep the spend at the included credits.
- **Adapter path only.** Only the adapter path (`talos.sh run`, which dispatches each stage through `pipeline-agent.sh`) can use the credits. Native Claude Code subagents and the interactive session run on the plan login. Other runners (`pi`, `codex`, `gemini`, `antigravity`, `custom`, a `runner_cmd` that calls claude) are untouched.

Each stage event names the pool that paid, and `pipeline-events.sh cost` shows the split ([Spend](#spend)).

### Claude permissions on headless stages

`claude -p` cannot answer an approval prompt, so a claude-runner stage in a repo with no allowlist of its own could run nothing. `pipeline-agent.sh` passes `--allowedTools` (a scoped default per role), `--add-dir <the Talos scripts dir>` (skipped when the stage cwd is inside it) and `--disallowedTools Edit/Write` on that dir. Rule grammar: [Claude Code permissions](https://code.claude.com/docs/en/permissions); `Bash(<prefix>:*)` allows the prefix and anything after it, and each subcommand of a compound command must match on its own.

| Role | Default allowlist |
| --- | --- |
| all | `Read`, `Glob`, `Grep`; each `pipeline-*.sh` and `talos.sh` present in the install, by name, as `scripts/X`, `./scripts/X` and `<install dir>/X`; read-only git (`status`, `diff`, `log`, `show`, `rev-parse`, `ls-files`, bare `branch`, `branch --show-current`, `branch --list`) |
| developer | + `Edit`, `Write`, `Bash(git:*)`, the verify commands |
| validator, qa | + the verify commands |
| docs | + `Edit`, `Write` |
| pm, planner, reviewer, security, adversarial, scorer | nothing more |

The docs role has no `git add`, `git commit` or `git push` rule: a raw git write acts on whatever branch is checked out, the base branch included. It commits its own edit with `pipeline-worktree.sh commit-docs <pr> -- <file>...` (a script the list already names; the commit message on stdin), which stages only the files it is given, commits with the repo's hooks and pushes, never forced. The verb refuses (exit 1, nothing committed or pushed) unless the current branch is the head branch of PR `<pr>` as the provider reports it (`pipeline-vcs.sh pr-head-ref <pr>`, on GitHub, GitLab and Azure; file mode has no PR, so it refuses) and is not `main`, `master` or the base branch; when the index already has staged changes; when a file is a directory, a symlink, ignored, outside the checkout or matches a forbidden-files pattern; and when `TALOS_ROLE` names a role other than docs. Exit 3 is a failed push (the commit is kept locally). `tests/test-claude-permissions.sh` checks every `git` command a role profile (`agents/*.md`) instructs in backticks against that role's list, so a profile cannot ask for a command its allowlist refuses.

A verify command becomes `Bash(<command>:*)` only when it is plain words (letters, digits, space and `. / _ = : @ % +  -`). Anything with a quote, `$`, `` ` ``, `;`, `&`, `|`, `<`, `>`, `*`, a parenthesis or a backslash cannot be a prefix rule without widening it, so it is skipped with a warning that names its position, not its text; add a rule for it with `agents.claude_allowed_tools`.

`claude_allowed_tools` patterns match the start of a command, so `cd <dir> && <test>` matches no test rule. Stages run tests through `pipeline-criteria.sh qa-run` or `tests/run-tests.sh` (via `pipeline-verify.sh`), not `cd … && <test>`.

- With `qa.browser: playwright` the developer and qa lists also carry `mcp__playwright`, after the config list, so a role list does not drop it ([Browser and unverifiable criteria](#browser-and-unverifiable-criteria)).
- `agents.claude_allowed_tools` (list) adds rules, e.g. `["Bash(npm run lint:*)"]`. `agents.roles.<role>.claude_allowed_tools` replaces the global list for one role. An entry must be `Name` or `Name(args)` with no comma, control character or inner parenthesis; others are dropped with a warning.
- `agents.claude_permission_mode` (`acceptEdits`, `auto`, `bypassPermissions`, `manual`, `dontAsk`, `plan`; role override `agents.roles.<role>.claude_permission_mode`) is unset by default and then no `--permission-mode` is passed. **Risk:** issue and PR text is untrusted input and a stage acts on it; `bypassPermissions` removes every guard, so use it only on a sandboxed or ephemeral runner. A broad `claude_allowed_tools` entry such as `Bash` or `Bash(*)` is the same trade.
- Every role is also denied `Edit` and `Write` on the resolved config files that exist (`${TALOS_HOME:-~/.talos}/talos.pipeline.json`, `$PIPELINE_CONFIG` or `./talos.pipeline.json`, the repo's `talos.pipeline.json`). A Bash write is not covered by a deny rule, so `pipeline-agent.sh` also checksums those files before and after any runner's stage: a changed, created or removed file ends the stage with exit 78 and `pipeline-agent: reason=config-mutated role=<role> file=<path> digests=<before>-><after>` (the user-level file is read by every project, so a stage is checked against what this checkout resolves from it, not against its bytes (#1317): the config as loaded after the trust check, the secret-shape and size drops, the `maps/index.json` slug this checkout resolves and its `projects.<slug>` section (the slug is held for the stage too, #1320: a registry write that repoints the checkout at another entry, even one resolving the same settings, or at a slug with no entry, stops the stage), under the repo file as it stood before the stage, with the top level and every `agents.profiles` entry included. A change to that ends the stage even when the file's own bytes are the same (a repointed map registry, a file made group-writable); a change to the file that leaves it as it was, such as another project's entry, keeps the stage's result and prints `pipeline-agent: config-changed-elsewhere file=<path>`. A file whose bytes changed still ends the stage when it is not a checkout's, whatever it now reads as. The digest alone ends it when the file is now refused by the trust check (`untrusted`, while the earlier read was not empty) or when both reads resolved (`ok`) and their digests differ; a read that was `ok` and cannot be taken now (`noslug` or a failure) is not a stop: the stage keeps its result and prints `pipeline-agent: note reason=config-digest-unreadable role=<role> file=<path> digests=<before>-><after>` (#1348). It is also a stop when the file is the project or repo config. The guard cannot tell who wrote another project's entry: a stage that writes one is not stopped, and that project loads it on its next run). `--guard-digest` answers `ok:<d>` (trusted, a slug resolves), `untrusted:<d>` (the trust check refuses the file) or `noslug:<d>` (no slug resolves), and a failed read exits non-zero with no output; the guard tries a failed read or a `noslug` answer up to 3 times (0.2 s then 0.4 s apart) before it judges one, since the map redraw rewrites the registry at every stage end. `hooks.post_stage` still fires with verdict FAIL, and `talos.sh run` stops with `stop reason=config-mutated role=<role> file=<path>` (exit 1, no verdict read, no label change). The file is not restored. One case is a checkout, not a mutation (#1128): the repo's own `talos.pipeline.json` differs, HEAD moved to another commit that existed before the stage (reachable from the old HEAD, from a ref as it stood then or, for QA and the pre-run `qa-run`, from the PR head the provider answered beforehand), and the file matches that commit's tracked copy (or is absent and the commit tracks none). A commit the stage adds, an edit on top of the checkout, a change without a HEAD move and a change to any other config file still count. The `qa-run` that `talos.sh run` runs itself before a clamped QA is held to the same check: a change during it (the PR's checkout or its tests) stops with `role=qa` before QA is dispatched (#1131). Under a run's base copy (#1219: `PIPELINE_CONFIG` equal to `TALOS_RUN_BASE_CONFIG`, see [Layers](#layers)) the guarded files, the deny rules and the pre-run `qa-run` check cover the user-level file and that copy only: the checkout's `talos.pipeline.json` is not read, so a branch switch onto the base, an edit or a commit of it is not a mutation. A stage that ends with the checkout's file differing from the copy prints one stderr line, `pipeline-agent: note reason=config-applies-after-merge role=<role> file=<path>`, and exits as the runner did: the change applies after its PR merges, where `merge.forbidden_files` holds it. An edit of the user-level file or of the copy still ends the stage with exit 78.
- Headless `claude -p` refuses every Edit/Write under `.claude/` as a sensitive file; `acceptEdits` and `--allowedTools` do not lift that, only `auto` or `bypassPermissions` do. A repo whose docs live there sets `docs.paths` (for example `[".claude/docs/**"]`) and the docs role needs `claude_permission_mode: auto`; the docs stage warns at startup when `docs.paths` has a `.claude/` entry and its mode is anything else.
- An `--allowedTools` or `--dangerously-skip-permissions` in `agents.runner_args` is the owner's own policy: nothing is added on top of it. A `--permission-mode` there wins over the config key.

A stage whose final message starts with `BLOCKED: <reason>` is a blocked outcome for any role: `talos.sh run` sets `pipeline:blocked` on the issue (and the PR), relays the reason, and stops with `stop reason=stage-blocked role=<r>` (exit 0). QA's `BLOCKED: spec: <why>` is the exception: it stops as `stop reason=spec-unusable issue=<N> pr=<M>`, and `BLOCKED: verify: timed out after <n> ms` stops as `stop reason=verify-timeout role=qa pr=<M>`. A stage of any role that ends `BLOCKED: environment: rate-limited reset=<epoch>` is not a blocked outcome: it is the [rate-limit wait](#github-transport), with no label and no attempt.

### Token usage on adapter runs

Each attempt reports `tokens` (input + output + cache-creation, no cache reads; else `null`, never `0`) to the stage event, so `pipeline-events.sh cost` and `limits.tokens_per_issue` count it. The claude runner also reports the split: `input_tokens` (fresh, uncached), `output_tokens`, `cache_write_tokens` and `cache_read_tokens`, each summed over every model of the run and left out when the runner output has no valid figure for it. Cache reads are only ever that fourth number: `tokens` and the budget leave them out. Every attempt of every runner prints one line on stderr (`null` = not reported):

```
talos:usage runner=<r> tokens=<N|null> input=<N|null> output=<N|null> cache_write=<N|null> cache_read=<N|null>
```

A failed attempt with usage becomes a `stage_attempt` event carrying the same figures.

- `claude`: `--output-format json` is added after `runner_args`; `modelUsage` is summed over all models, else top-level `usage`.
- `custom`: a JSON sidecar at `$TALOS_USAGE_FILE`, every key optional: `{"tokens": 1234, "tool_uses": 7, "model": "qwen2.5-coder"}`.
- `codex`, `gemini`, `antigravity`, `pi`: `null`.

`agents.capture_usage: false`, or `--output-format` in `runner_args`, leaves the claude call untouched.

### Prompt cache lifetime

Developer and QA wait on a test suite, often for longer than the 5-minute prompt cache lives, and the turn after the wait then rebuilds the whole context. Talos asks Claude Code for the 1-hour cache for those two roles and for no other. Claude Code puts every request in one of two buckets, and the bucket depends on how the stage was dispatched ([Claude Code: prompt caching](https://code.claude.com/docs/en/prompt-caching#cache-lifetime)):

| Dispatch path | Claude Code bucket | TTL with no control set | What Talos adds |
|---|---|---|---|
| Code driver (default, `execution.orchestrator: code`): one `claude -p --setting-sources project` per stage | main conversation | 1 hour on a subscription within plan usage; 5 minutes on an API key, a cloud provider or usage credits | `CLAUDE_CODE_PROMPT_CACHE_TTL=1h` in the environment of the `claude` child of a developer or QA stage |
| LLM loop (`execution.orchestrator: llm`): native subagents | everything else | 5 minutes, on a subscription too | `experimental:` / `cacheTtl: 1h` in the frontmatter of `agents/developer.md` and `agents/qa.md` |
| Any other runner (`pi`, `codex`, `gemini`, `antigravity`, `custom`) | not Claude Code | unchanged | nothing: the frontmatter is stripped from the prompt and the variable is not set |

- **Driver path.** `pipeline-agent.sh` sets the variable for developer and QA only, on the `claude` runner only, and only when the caller's environment does not have it: start Talos with `CLAUDE_CODE_PROMPT_CACHE_TTL=5m` and both roles get that value unchanged. The other seven roles keep the bucket's default. There is no Talos config key for this.
- **Profile overrides.** The driver path goes by the role name, so a repo override of `developer.md` or `qa.md` ([Role profile files](#role-profile-files)) keeps the hour there. On the LLM loop the override's own frontmatter is what Claude Code reads: copy the `experimental:` / `cacheTtl: 1h` lines into it to keep the hour.
- **Version floors.** The settings (`promptCacheTtl` for the main conversation, `subagentPromptCacheTtl` for everything else) and the environment variables need Claude Code v2.1.242 or later; the frontmatter key needs v2.1.248 or later. An older Claude Code ignores what it does not know. On v2.1.242 to v2.1.247 native subagents get the hour only from `"subagentPromptCacheTtl": "1h"` in your own Claude Code settings, which covers every subagent, not just these two; `install.sh --global` prints that recommendation and writes no setting.
- **Precedence**, first match wins: `FORCE_PROMPT_CACHING_5M=1`, then the bucket's environment variable, then the bucket's setting, then the frontmatter `cacheTtl`. So a `subagentPromptCacheTtl` of `5m` beats the two agent files, and `FORCE_PROMPT_CACHING_5M=1` beats everything Talos sets.
- **Usage credits.** Claude Code ignores a frontmatter `1h` while a subscription draws on usage credits. A variable or a setting counts as a TTL you chose yourself and is kept there, so on the driver path the two roles stay on the hour on usage credits, as they do on an API key or a cloud provider.
- **Cost.** 1-hour cache writes cost more than 5-minute ones. The hour pays for itself on a stage that idles past five minutes and costs more on one that never does, which is why only the two roles that wait ask for it. To stay on five minutes, start Talos with `CLAUDE_CODE_PROMPT_CACHE_TTL=5m`.
- **Check.** In the result of `claude -p "hello" --output-format json`, `usage.cache_creation.ephemeral_1h_input_tokens` counts the 1-hour writes and `ephemeral_5m_input_tokens` the 5-minute ones.

### Local models and a second backend

Serve the model, point an agentic CLI at it, use it as `custom`:

```bash
llama-server -m qwen2.5-coder-32b-instruct-q4_k_m.gguf --port 8080 -c 32768 --jinja   # --jinja: tool calls
```

```json
{ "agents": { "runner": "custom",
  "runner_cmd": "OPENAI_API_BASE=http://localhost:8080/v1 OPENAI_API_KEY=local aider --model openai/local --yes-always --no-auto-commits --message \"$(cat)\"" } }
```

For an independent review on another backend, set `roles.adversarial: true` (off by default; runs after security and gates the merge on `adversarial:approved`) and let only that role borrow another profile's connection with `roles.adversarial.profile` ([Profiles](#profiles)). For example, with every other stage on a `local` profile that routes Claude Code to a local gateway, this entry under `agents.profiles` runs the adversarial review on Opus over the `claude` profile's login while the rest of the run stays local:

```json
"local": { "...": "...", "roles": { "adversarial": { "profile": "claude", "model": "opus" } } }
```

For a backend no profile describes, give the role its own runner instead: `"agents": {"roles": {"adversarial": {"runner": "custom", "runner_cmd": "/path/to/wrapper.sh"}}}`. Put either in your user file — a profile's `roles` or the per-project `projects.<slug>` section — not in a committed repo `talos.pipeline.json`: a repo pin applies to every contributor, and a committed runner also masks the owner's profile selection.

### Role profile files

`pipeline-agent.sh` resolves `agents/<role>.md` in this order: `<repo>/.claude/agents/<role>.md`, `<repo>/.agents/talos/agents/<role>.md` (committed; symlinks skipped), the install (`$TALOS_HOME/agents`, `~/.talos/agents`), the plugin copy. Native subagents load `.claude/agents/` only. `--resolve-profile <role>` prints the winner. Under `talos.sh run`, the reviewer, security, adversarial and QA profiles never come from the checkout, which can be on the PR head: each gets the repo override as `origin/<base>` holds it (a regular file; symlinks skipped), else the install or plugin copy, so an uncommitted or not yet merged override of those four does not apply there. The driver fetches that base first (it needs an `origin` remote); if the fetch or the read fails, the run stops before the agent, and before a clamped QA's `qa-run` (`dispatch-failed`, `reason=role-profile`), and the next run retries. Every other role resolves in the order above. Frontmatter is Claude Code metadata; other runners get the body only.

## Providers and the board

Every VCS call goes through [`scripts/pipeline-vcs.sh`](../scripts/pipeline-vcs.sh). Select the backend with `vcs.provider` (repo file only); an unknown value exits 1.

### Providers and prerequisites

| `vcs.provider` | Needs | Auth and setup |
|---|---|---|
| `github` (default) | `gh`, or no CLI | `gh auth login`, or export `GITHUB_TOKEN` / `GH_TOKEN` |
| `github-api` | nothing (curl) | export `GITHUB_TOKEN` / `GH_TOKEN` |
| `gitlab` | `glab` | `glab auth login` |
| `azure` | `az` + azure-devops extension | `az login`; `az extension add --name azure-devops`; `vcs.azure.org_url` + `vcs.azure.project`, or `az devops configure --defaults organization=<url> project=<name>` |
| `file` | nothing | none, fully offline |

### GitHub transport

`github` and `github-api` are one REST client with two transports. `github` uses `gh api` when `gh` is on PATH and `gh auth token` succeeds, else curl with a token. `github-api` always uses curl and never calls `gh` (CI, containers).

Token lookup: the variable named by `vcs.token_env`, else `GITHUB_TOKEN`, then `GH_TOKEN`. Export it in the shell; `GH_*` and `GITHUB_*` are never read from a `.env` file. With neither, the client exits 1.

The token transport needs `owner/repo`: set `vcs.repo` if the origin remote lacks it.

`github-api` ignores `pr.draft` (ready-PR flow, one warning); `github` without `gh` installed uses the same transport and keeps draft PRs. The board scripts use curl GraphQL when the provider is `github-api` or `gh` is not on PATH; they do not detect an installed but logged-out `gh`.

**Rate limits are a wait.** An HTTP 403 or 429 with `x-ratelimit-remaining: 0`, `API rate limit exceeded`, `secondary rate limit` or a `Retry-After` is a rate limit; any other 403 stays the failure it was. A limit that lifts within 60 s is retried in place (`limits.max_retries`). One that lifts later makes `pipeline-vcs.sh` exit 7 with one stderr line, `rate-limited reset=<epoch>` (from `x-ratelimit-reset`, `Retry-After`, or `GET /rate_limit` when neither is readable). The exit 7 replaces the exit the verb would have failed with; a verb that carried on and succeeded is unchanged. `talos.sh` turns it into `wait reason=rate-limited retry_after_s=<s>` (`s` is the reset minus now, at least 1) in `next` (`action=wait reason=rate-limited retry_after_s=<s>`), `run` (its `stop action=wait ...` line), `gate` (`verdict=wait reason=rate-limited retry_after_s=<s>`), `queue run` and `sweep`, with exit 0: no label is written and no attempt is counted, and the next run resumes. `pr-checks-required <n> --wait` and the merge queue's checks loop do not fail or poll on a rate limit: they sleep until the reset, within their own budget, and read again; one still on at the budget ends as the same wait (`pr-checks-required` exit 7). The wait covers stages too, not only the orchestrator's own reads: the developer, QA, docs, reviewer, security and adversarial prompts tell a stage whose verb exits 7 to end `BLOCKED: environment: rate-limited reset=<epoch>`, and `run` ends on `stop action=wait reason=rate-limited retry_after_s=<s>` with no label and no attempt, so the next run dispatches the same stage after the reset. (`run` reads the marker at the end of a first line that starts `BLOCKED:`, or on a line of its own below it.) A first-round developer whose PR is already open did the work and lost only the report, so `run` records that PR first — `done developer --verdict PR_OPENED`, then the #747 red check — and waits after it; the next run routes the PR to review instead of dispatching a second developer on finished work. An open-PR list it cannot read proves nothing is new, so there the wait alone stands, with one `warn reason=rate-wait-pr-unproven issue=<N>` line. A developer fix round has already passed `gate fix-round`, which recorded its attempt and removed `pipeline:blocked`, so `run` keeps the round in `<git common dir>/talos-fix-resume.<PR>` (the head, the gate's stage and the round's findings); a file that cannot be written is `warn reason=fix-resume-unwritten pr=<M>` and the wait alone stands. While the PR's head is unchanged, the next `run` in that clone, from any of its worktrees, answers a review-stage or QA dispatch, or the draft wait, for that PR with the developer fix round again, through the same gate: its attempt record is keyed by stage and head, so none is added. A moved head drops the file, and so does a later developer stage on the PR that ends any other way. Another clone does not have it and routes the PR from its labels. `talos.sh state --summary` adds `where=quota: core <remaining>/<limit>, graphql <remaining>/<limit> (resets in <s> s)` when either quota is under 10% (`pipeline-vcs.sh rate-limit` reads it; it costs no quota).

**A routing pass has a call budget.** `talos.sh next`, `state` and `map --refresh` read the provider through one `pipeline-status-file.sh collect`, and the driver runs a pass at every stage boundary, so its REST calls are what drains the quota. Three rules keep them few (on GitHub; the other providers keep their own reads):

- **One pass, one cache.** A collect is one pass: it exports `TALOS_PASS_CACHE` (a directory only the collect and the verbs it spawns honour, removed when it ends), so each `pulls/<n>`, `/user` and `issues/<n>/comments` read happens at most once however many verbs ask for it (`pr-head`, `pr-is-draft`, `check-approval-sha`, `required-roles`, `pr-checks-required`, the operator's login). A write empties the cache, and a standalone verb has none ([Approvals bound to the head SHA](#approvals-bound-to-the-head-sha)).
- **The list read carries the head and the draft state.** GitHub's `list-prs` adds `headRefOid` and `isDraft` to each item, and collect takes both from it: no `pr-head` or `pr-is-draft` call is made for a listed PR. A provider whose listing has neither still gets those two calls.
- **`next --issue <N>` reads one issue's PR.** The answer for `<N>` depends on that issue and its own PR, so the collect behind it (`pipeline-status-file.sh collect --issue <N>`) makes the list reads and the per-PR reads of `<N>`'s PR only, and its JSON carries `"scope": <N>`. A scoped state is cached apart from the whole one, and the map's snapshot keeps the stored PRs of the other issues. An unscoped `next` still walks every PR, because it has to pick the work.

On a repository with ten open PRs one `next` went from 65 REST calls to 25 and one `next --issue` from 67 to 9. A `state-unavailable` stop names the read that failed and why, `stop reason=state-unavailable detail=<read>:<cause>`, and so does the `run_end` event's `detail`: `list-prs:deadline` (the read phase ran out of its 120 s, or one read did), `list-issues:failed`, `check-approval-sha:auth` (an HTTP 401 or 403), `list-prs:invalid` (an answer that was not the JSON expected). A rate limit is no stop: it is the wait above.

### Running in a Claude Code cloud session

A Claude Code cloud session (claude.ai/code) can run `talos.sh run` on a GitHub repository. There, GitHub refuses GraphQL (`HTTP 403: GitHub GraphQL is not available from Claude Code sessions`) and serves REST. The adapter's verbs are REST already. `checkout-pr` tries `gh pr checkout` and, when GraphQL is refused, falls back to a REST read of the head ref and a `git fetch` of `refs/pull/<n>/head`. `ready-pr` and `draft-pr` send their GraphQL mutation and, on HTTP 403, use the session's REST routes `pulls/<n>/ccr/ready_for_review` and `pulls/<n>/ccr/convert_to_draft`. On a machine where GraphQL works, nothing changes.

Setup:
- Install the Claude GitHub App on the repository with write access to contents, issues and pull requests, and connect GitHub from claude.ai.
- The developer's branch must be one the session may push: the session's designated branch (`claude/...`), or a `fix/issue-<N>-...` branch once the GitHub App has write access. A refused push ends the developer's checkpoint with one line, `pipeline-worktree: checkpoint: push refused: no push access to origin for <branch>`, and exit 3: the commit stays local, and the developer carries on and reports it in its final message.

Skipped: the project board. Projects v2 has no REST API, so each board move is one `warn reason=board-failed` line, with the note `the board needs GitHub GraphQL, which this session refuses (HTTP 403); move skipped`, and the run goes on. `bootstrap-board.sh` and `bootstrap-labels.sh` need GraphQL: run them on a normal machine once.

Left behind: a merged PR's head branch the session may not delete. `merge-pr` prints one `could not be deleted` line (no `HTTP 403` note), and the run adds `warn reason=branch-left issue=<N> branch=<BRANCH>` per branch, so the run's output lists what to delete by hand.

Not verified: that a session may change a PR's draft state. `ready-pr` and `draft-pr` reach the session's routes, but the one real call, `draft-pr` on a PR that was already a draft, was answered HTTP 403 (`pipeline-vcs: draft-pr: GitHub refused the change for PR #<n>`). With `pr.draft` true, that refusal ends the run with `stop reason=ready-pr-failed` (`draft-pr-failed` after a failed QA). With `pr.draft: false` the run calls neither verb.

Comment footer: the session appends two lines to every comment it posts, a `---` line and `_Generated by [Claude Code](https://claude.ai/code)_`, so a Talos marker is no longer the comment's last line. Markers are read through it: every marker reader (the approval stamp, `talos:spend`, `talos:needs-owner`, the attempt record) skips exactly that one footer, with blank lines around it, and nothing else. Any other text after a marker still makes it no marker, and the author rules are unchanged.

Docs worktree: a fresh session clone is on the base branch, and there is no developer worktree for the PR. The driver runs the docs stage in a worktree of the PR's head branch (`pipeline-worktree.sh pr-worktree <N> <M>`, under `.talos/worktrees/`), so docs edits and `commit-docs` happen on that branch and the driver's checkout stays clean.

Cost: the plan's cloud session credit applies to cloud sessions only; a run on your own machine draws on the plan as before. Whether a stage's nested `claude -p` inside a cloud session is billed to that credit is not verified.

### GitLab

`list-issues`, `view-issue` and `list-prs` print the raw `glab` objects (`--output json`) with the GitHub-shaped keys the router reads added: `number` (from `iid`), `title`, `state`, `body` (from `description`) and `labels` as `[{"name": ...}]` for issues; `number`, `headRefName`, `baseRefName`, `isDraft` and `isCrossRepository` for MRs (`false` only when `source_project_id` equals `target_project_id`, else `true`). Output that is not a JSON array (an object for `view-issue`) exits 1 with nothing on stdout. `view-issue` adds the issue's notes as `comments: [{id, body, author: {login}, createdAt}]` (every page, oldest first, GitLab system notes dropped), and `--spec` and `--since-stage` work as on GitHub; a failed issue or notes read exits 1 with nothing on stdout. `list-issues` and `list-prs` stop at 100 items (`WARNING result capped at 100` on stderr). No board (`pipeline-status.sh` prints `board unsupported for gitlab`). `pr-checks-required` judges the MR's head pipeline (or the named jobs of it; see Required checks), and exits 1 when it cannot read it. `pr-head`, `read-comments` (MR ids), `check-approval-sha` and `post-approval` work on MRs with the same trust rules and markers as GitHub (MR notes through `glab api`, the head sha from `glab mr view`, the label with `glab mr update --label`), and `record-attempt`, `read-attempt`, `check-attempt` and `has-spec` work on issues, with the attempt marker in an issue note.

### Azure DevOps

| Key | Meaning |
|---|---|
| `vcs.azure.org_url`, `vcs.azure.project` | Organization URL, project |
| `vcs.repo` | Azure repository name |
| `vcs.azure.work_item_type` | Type `create-issue` makes (default `Product Backlog Item`) |
| `vcs.azure.area_path` | Area path for new work items |
| `board.azure_states.{ready,in_progress,in_review,done,blocked}` | Work-item State per pipeline status; when set, it wins over the board's column mapping |
| `board.azure_team`, `board.azure_board` | Team and board whose columns are read (default: the team whose default area path is `vcs.azure.area_path`, else the project's default team, and the board of the requirement backlog; the backlogs API answers 404 without a team) |
| `board.azure_columns.{ready,in_progress,in_review,done}` | Column name to look for, for a board whose names are not the defaults (replaces the default names for that status) |

- Labels are Tags. A board move sets the work item State. Defaults are Scrum (`New`, `Committed`, `Committed`, `Done`); `blocked` is unset and leaves the State alone. Set the keys for Agile or CMMI.
- The State of a move comes from the team board, not from a guess (one read-only `az rest` call per run, cached under `PIPELINE_RUN_ID`): the column whose name matches the status (case-insensitive; `ready`: New, Ready, To Do, Proposed; `in_progress`: In Progress, Active, Doing; `in_review`: In Review, Review, Ready for Review, Code Review; `done`: Done, Closed, Resolved, or the one name in `board.azure_columns.<status>`) gives its `stateMappings` entry for `vcs.azure.work_item_type`. Order per status: an explicit `board.azure_states.<status>` in a config file, then the column's State, then the table default when the board cannot be read. `blocked` has no column and uses only `board.azure_states.blocked`. After the update the work item's `System.BoardColumn` is read back: `#N → In progress (ADO state: Approved, column: In Progress)`, without the column when the read fails. Board problems are warnings on stderr and the run goes on: `warn reason=board-states-collide` (two of ready, in_progress, in_review, done resolve to one State, so a move between them cannot change the column; once per run), `warn reason=board-column-unresolved` (no column matched the status; its work item is left unchanged), `warn reason=board-team-unmatched area=<path>` (`vcs.azure.area_path` is the default area of no team, so the project's default team, `defaultTeam.id` of `GET <org>/_apis/projects/<project>`, is used) and `warn reason=board-columns-unavailable step=<step>` (the board could not be read: az missing, no access, bad JSON; the explicit or table State is used; `step` is `teams` for the project or teams lookup or a project with no default team, `backlogs` for the backlogs call or a project with no requirement backlog, `columns` for the columns call; set `board.azure_team` to name the team yourself).
- `list-issues`, `view-issue` and `list-prs` print the raw `az` objects with the GitHub-shaped keys the router reads added: `number`, `title`, `state`, `body` (from `System.Description`) and `labels` as `[{"name": ...}]` (from `System.Tags`) for work items; `number`, `title`, `headRefName`, `baseRefName` (`refs/heads/` stripped), `isDraft` and `isCrossRepository` for PRs. `has-spec` runs on Azure through that `view-issue`.
- Work-item comments are stored as HTML (`comment-issue` converts the markdown, as it does the Description). `view-issue` adds them as `comments: [{author: {login}, body, createdAt}]` (every page, deleted ones skipped, `login` the creator's `uniqueName`) with each body converted back to markdown: `<strong>` to `**x**`, `<em>` to `*x*`, `<code>` to backticks, each `<li>` to a `- ` line (a checkbox, as `[ ]` / `[x]` text, `☐` / `☑` or `<input type="checkbox">`, comes back as `[ ]` / `[x]`), each `<h1>`..`<h6>` to its own line of `#`..`######`, a space and the heading text, other block tags to newlines, entities unescaped, `<pre>` text kept, other tags dropped, and a `<!-- ... -->` marker (raw or `&lt;!-- ... --&gt;`) kept verbatim. So a PM spec posted through `comment-issue` is what `view-issue --spec`, `--since-stage` and `pipeline-criteria.sh` read. On every provider (github, github-api, gitlab and azure) `view-issue --spec` and `--since-stage` accept a stage comment (`**PM spec:**`, and for `--since-stage` `**Agent:**`) only from a trusted author, the `markers.trusted_authors` set plus the authenticated user, with the identity and fail-open rules of `read-attempt` (`markers.verify_authors=false` checks nothing): an untrusted stage comment is no spec and no boundary, so no commenter can replace the spec or plant a `## Threat model` line. `read-comments <wi> --work-item` and `read-attempt` still return the stored text, unconverted.
- `create-pr` links the work item named by an `issue-<N>` branch with `--transition-work-items true`; that link closes it, not `Closes #N`.
- `close-issue` sets `board.azure_states.done` and strips `pipeline:*` tags. `merge-pr` completes the PR (policies apply) and `create-pr` sets the completion option from `merge.method`: `squash` (the default) passes `--squash true`, and `merge-pr` also sets the squash commit message to the PR title; `merge` passes `--squash false`; `rebase` passes no flag (`az repos pr` has none). `update-branch` exits 2.
- `upsert-pr-comment <pr> --marker <name> --body-file <path|->` keeps one marker comment per PR: it updates the newest comment you authored whose last line is the marker (a PATCH of that thread comment), else starts a new thread, and writes nothing when the body is unchanged. `mark-needs-owner <pr> --body-file <path|->` posts the question as a thread ending in `<!-- talos:needs-owner -->` and adds `pipeline:needs-owner`; `list-needs-owner [--json] [--clear-answered]` lists the active PRs that carry the label (one labels read per active PR) and removes the label from answered ones by label id. Work items are not listed. `gitlab` has the same three verbs on merge requests (an MR note, `glab mr update --label`); an issue iid is not accepted, as GitLab numbers issues and MRs separately.
- `attach-files <pr> <file>...` (#776) stores the files on the `talos-evidence` branch (see [Evidence storage](#evidence-storage)) and keeps one `<!-- talos:qa-evidence -->` comment on the PR (a `QA evidence for <sha8>` heading, an inline image for `.png .jpg .jpeg .gif .webp`, a link for anything else). It posts through `upsert-pr-comment`'s rules, so a later round edits that comment, and prints the comment URL. A file must be a regular file and not a symlink, and `<pr>` a number: otherwise exit 1 before any call. An upload that fails never prevents the comment (#811): the file is listed as `<name>: not attached (<code>: <provider message>)`, the reason one line cut at 120 characters, and the verb still exits 0. The same holds for every file when the head SHA, the repository, the evidence branch or the access token (Azure) is missing, or when the one push or commit of Azure DevOps or GitLab is refused; the heading then reads `QA evidence for PR #<n>`. Only a failure to post the comment itself exits non-zero. Uploaded names keep only `A-Z a-z 0-9 _ . -` (a path separator becomes `-`) and are made unique. Every provider commits the files to the `talos-evidence` branch at `pr-<n>/<sha8>/<name>`, creating the branch from the default branch's head when it is absent, and any file type works. GitHub: one contents-API commit per file, linked as `https://github.com/<owner>/<repo>/blob/talos-evidence/pr-<n>/<sha8>/<name>?raw=true`. GitLab: one `POST /projects/:id/repository/commits` (`create`, or `update` for a path already on the branch; `start_branch` only when the branch is absent), linked as `<project web_url>/-/raw/talos-evidence/pr-<n>/<sha8>/<name>`. Azure DevOps: one Git pushes API call (`add`, or `edit` for a path already on the branch), sent with curl and an `az account get-access-token` token, the token on stdin and not on the command line, linked by the repository's `items?path=/pr-<n>/<sha8>/<name>&versionDescriptor.version=talos-evidence&versionDescriptor.versionType=branch&$format=octetStream&api-version=7.1` URL. `qa-run` calls it when `verify.e2e_artifacts.*` is set.
- `bootstrap-board.sh` checks each configured state against the work item type, exits non-zero on a miss, never creates one.
- Approval gates: `pr-head <pr>` prints the PR's source commit sha, `read-comments <pr>` reads every thread comment (PR ids only, not work items), `check-approval-sha <pr> [--stale-list|--evidence-list|--head <sha>]` reads the PR's labels and thread comments with the same trust rules as GitHub, and `post-approval <pr> <role>` posts the marker thread comment and adds the approval label, so `docs-gate` can stamp `docs:done`. `gitlab` has the same four verbs on MR ids.
- Attempt counting: `record-attempt <wi> <stage>`, `read-attempt <wi>` and `check-attempt <wi>` keep the same `<!-- talos:attempt ... -->` marker in work-item comments, with the trust rules and exit codes of GitHub, and `read-comments <wi> --work-item` reads every page of a work item's comments. A comment whose author has no `uniqueName` is never trusted (a display name is not an identity). `gitlab` has the same three verbs, reading the issue's notes, and `has-spec`.

### GitHub-only verbs

Attempt counting (`record-attempt`, `check-attempt`, `read-attempt`; also on Azure and GitLab), `upsert-pr-comment`, `mark-needs-owner` and `list-needs-owner` (also on Azure and, for merge requests, GitLab), `edit-pr-body` (also on GitLab and Azure; Azure refuses a body over 4000 characters, only `file` exits 2), `has-spec` (also on Azure and GitLab), `conflict-files` (also on GitLab and Azure), `attach-files` (on GitLab, Azure and GitHub). `ci-failure-excerpt` is the one verb that answers on every provider: GitHub gives the failing lines, any other provider the one `unavailable` line with exit 0. Other providers exit non-zero for the rest; `talos.sh next` then stops with `unsupported-verb:<verb>`.

### Provider parity

[`tests/test-vcs-provider-parity.sh`](../tests/test-vcs-provider-parity.sh) collects the verbs the stage prompts and scripts call and fails when a provider lacks one that has no recorded `PARITY-EXCEPTION` (in its exceptions table, or on the provider's case arm), or when a recorded exception is stale (the provider now handles the verb, or nothing calls it). Every called verb not listed here is supported by all four providers; `github-api` is `github`.

| Verb | `github` / `github-api` | `gitlab` | `azure` | `file` |
|---|---|---|---|---|
| `edit-pr-body` | yes | yes | yes (refuses a body over 4000 characters) | exception: no PRs |
| `check-pr-body` | yes | yes (the MR description) | yes (the PR description) | exception: no PRs |
| `pr-closes-issue` | yes (closing keyword in the PR body) | yes (closing keyword in the MR description) | yes (the PR is linked to the work item) | exception: no PRs (always exits 2) |
| `conflict-files` | yes | yes (fetches `refs/merge-requests/<iid>/head`) | yes (fetches the source branch) | exception: no PRs |
| `pr-behind` | yes (exit 0 `current`, 1 `behind`, 2 unreadable; git first, then the compare API) | exception: GitHub only (the merge gate calls it on `github` and `github-api`) | exception: GitHub only | exception: no PRs |
| `base-protection` | yes (exit 0 `open`, 1 `checks` or `checks-bypass` when the user is an admin the protection does not bind and every ruleset lists the admin role or the user as a bypass actor, 2 unreadable; the branch, its required-status-checks protection, then its rulesets) | exception: GitHub only (the merge queue reads it on `github` and `github-api`) | exception: GitHub only | exception: no PRs |
| `cancel-pr-runs` | yes (cancels the queued and in-progress `pull_request` workflow runs of the PR head; exit 1 when a read or a cancel failed) | exception: GitHub only (exits 2, nothing is cancelled) | exception: GitHub only | exception: no PRs |
| `upsert-pr-comment` | yes | yes (merge requests) | yes | exception: no PRs |
| `attach-files` | yes (commits to the `talos-evidence` branch) | yes (commits to the `talos-evidence` branch) | yes (pushes to the `talos-evidence` branch) | exception: no PRs |
| `evidence-prune` | yes (one Git Data API commit) | yes (one commits call) | yes (one push) | exception: no PRs |
| `mark-needs-owner` | yes | yes (merge requests) | yes | exception: local-only |
| `list-needs-owner` | yes | yes (merge requests) | yes | exception: local-only |
| `record-attempt`, `read-attempt` | yes | yes | yes | exception: local-only (no comments) |
| `read-comments` | yes | yes | yes | exception: local-only (no comments) |
| `assign-issue` | yes | yes | yes | exception: local-only |
| `assign-pr` | yes | yes (merge requests) | yes (no-op: a pull request has no assignee, its creator is the account user) | exception: local-only |
| `comment-pr`, `pr-head`, `pr-head-ref`, `check-approval-sha` | yes | yes | yes | exception: no PRs |
| `post-threat-model` | yes | yes | yes | exception: exits 2 |
| `pr-state` | yes (`open`, `closed` or `merged`; `talos.sh run` reads it before a dispatch) | exception: not implemented | exception: not implemented | exception: no PRs |
| `ci-failure-excerpt` | yes (once a required check is red, the failing lines, or the log tail, of each failed job, read with `gh run view --log-failed`) | answers `ci-failure-excerpt: unavailable (...)`, exit 0 | answers `ci-failure-excerpt: unavailable (...)`, exit 0 | answers `ci-failure-excerpt: unavailable (...)`, exit 0 |
| `enqueue-pr` | yes (GitHub's merge queue) | exception: exits 2 | exception: exits 2 | exception: exits 2 |
| `rate-limit` | yes (core and graphql quota) | exception: exits 2 | exception: exits 2 | exception: exits 2 |
| `list-sprint` | yes (the current iteration's open issues, from the GitHub Project) | exception: exits 2 (no sprint line, no reordering) | exception: exits 2 | exception: exits 2 |

The file provider supports `list-issues`, `view-issue`, `comment-issue` and `close-issue`.

`diff-pr --stat` is a flag, not a verb, so the test cannot see it. It is supported on `github`, `github-api`, `gitlab` (counted from the merge request's diffs) and `azure` (from `git diff --numstat origin/<target>...origin/<source>`), with one output shape; without it every provider prints the full diff. No provider has a `--files` flag (`pr-files` lists the paths).

### File mode and chat mode

`vcs.provider: file` uses a markdown checklist as issue list and board; `vcs.file.source.path` names it (default `plan.md`). Each `- [ ] Title` line is a work item, tagged `<!-- id: N -->` on the first `list-issues`; indented lines are its detail; `close-issue` ticks it. No PRs, labels, board, QA, review, security or docs: the validator and developer run and the developer commits to a branch. See [`file-mode.md`](../skills/pipeline/refs/file-mode.md).

Chat mode: with no issues or plan file, describe the tasks to the orchestrator; it writes `plan.md` and sets `vcs.provider: file` in `talos.pipeline.json`.

### Labels

`bash ~/.talos/scripts/bootstrap-labels.sh [owner/repo]` creates or updates these labels (idempotent) with `gh label create`, so it needs `gh`. Not needed for file mode or Azure.

| Label | Set by | Meaning |
|---|---|---|
| `pipeline:ready` | you | Queued; the validator takes it |
| `pipeline:confirmed` | validator | In scope; the PM writes the spec |
| `pipeline:dev` | PM | Spec ready; the developer implements |
| `pipeline:review` | developer, on the PR | PR open; QA and reviews follow |
| `qa:pass`, `review:approved`, `security:approved`, `docs:done`, `adversarial:approved` | stages | Per-role approvals on the PR head SHA |
| `pipeline:approved` | `talos.sh gate merge` | Gates passed, `merge.auto` false: a human merges |
| `pipeline:blocked` | stages | Halted; a human must act and remove it |
| `pipeline:needs-owner` | stages | Waiting on an owner decision |
| `pipeline:epic-decomposed`, `pipeline:epic-children-done` | orchestrator | Epic split: the parent is an index no stage is dispatched onto, and the sweep closes it once its sub-issues are closed and its own `- [ ]` boxes are ticked / all sub-issues closed with boxes still unticked: a human reviews the epic |
| `epic` | you | Marks an epic for the planner |
| `spec:ready` | you | Body is already a spec; skips the PM when `pipeline-criteria.sh spec-usable` also passes |
| `skip-qa` | you | Skips QA, review, security, docs; CI and forbidden-files still run |
| `p0`, `p1`, `p2` | you | Dispatch order, p0 first |

### GitHub Project board

A Projects v2 board with a single-select `Status` field mirrors progress. Keys (repo file only):


| Key | Meaning |
|---|---|
| `board.enabled` | `false` turns board updates off |
| `board.project_number` | Required; unset skips updates (`PIPELINE_PROJECT_NUMBER`) |
| `board.owner` | Project owner, default the repo owner (`PIPELINE_BOARD_OWNER`) |
| `board.status_field` | Field name (`PIPELINE_STATUS_FIELD`) |
| `board.iteration_field` | The sprint field's name; empty (default) takes the first iteration field on the items (see [The current sprint](#the-current-sprint)) |
| `board.status_map.<status>` | Map a pipeline status to your column |
| `board.stage_label` | `true` shows the issue's current Talos stage on its card as a `talos:stage:<role>` label; default `false` (see below) |
| `board.url` | The board's web URL (`http://` or `https://`), shown as the `board ↗` link of [the status line](#the-status-line); it replaces the URL derived for Azure DevOps and GitLab, and GitHub needs it (the owner's type, org or user, is not in the config). Nothing else reads it |

**Stage label (`board.stage_label`).** The board's Status column has four values, so "In review" covers reviewer, security, docs and QA. With `board.stage_label: true`, `talos.sh prompt` (the point that writes `stage_start`) gives the issue exactly one of `talos:stage:validator`, `pm`, `developer`, `reviewer`, `security`, `adversarial`, `docs` or `qa`: it adds the new stage's label and removes the other seven, so a card shows where the run is. `planner` and `threat` get no marker. A BLOCKED, FAIL, CHANGES or FINDINGS verdict keeps the label, so a blocked card shows the stage it stopped in. A merge that closes the issue removes them all; a "Part of" merge leaves the label for the next stage start. The labels are display only: no routing code reads them, and they are not in the `pipeline:*` or approval label sets. `bootstrap-labels.sh` creates them. It is independent of `board.enabled` and works on every provider that has `label-issue`. It is off by default because each stage start adds label writes (on GitHub one POST plus seven DELETEs, a 404 ignored; cf. #554) and a closing merge adds the removals. A failed write is `warn reason=stage-label-failed issue=<n>` and never blocks the stage.

Talos sets `In progress` (validator confirmed), `In review` (PR opened), `Blocked` and `Done` (merged). `create-issue` also sets `Ready` for a `pipeline:ready` issue. `bootstrap-board.sh` creates all five options. The `gh` transport checks the four it sets (after `status_map`) on a run's first call; the token transport checks only the option it is about to set.

A missing option never stops the run: the issue is still added in the default column and `pipeline-status.sh` prints `talos:board-unverified project=<N>` on stdout, names the options on stderr and exits 0.

```json
{ "board": { "enabled": true, "project_number": 4, "owner": "myorg",
             "status_map": { "Blocked": "Needs attention" } } }
```

`bash scripts/bootstrap-board.sh [owner/project_number]` adds the missing options. GitHub's update replaces the whole option list, so it resends every existing option and fails loudly if one changed id. `gh` needs the `project` scope (`gh auth refresh -s project`). With `board.enabled: false` or `file` it prints `board disabled`; on GitLab it only checks that `pipeline:blocked` exists.

#### The current sprint

A board with an iteration (sprint) field can hold work Talos never offers: no `pipeline:ready`, no assignee. On `github` and `github-api`, with `board.enabled` not `false` and `board.project_number` set:

- `talos.sh state --summary` (the run's start check, Step 0) adds `where=sprint: #12 (unassigned, no label), #13 (no label), #14 (@bob)`: the open issues of this repo in the current iteration that Talos cannot route, with why. `no label` is no Talos stage or approval label and no open pipeline PR; `unassigned` is no assignee; `@login` is another operator's. At most five are named, then `+N more`. Routable issues are not listed, and there is no line when all of them are. With claiming off ([Multi-user claims](#multi-user-claims)) only `no label` applies.
- `talos.sh next --issue <N>` names the fix as one token: `action=wait reason=unassigned hint=claim:<N>` (run `talos.sh claim <N>`), and on an issue with no `pipeline:` label at all `action=wait reason=none hint=add-label:pipeline:ready`. Every other wait is unchanged. These hints need no board.
- `issues.prefer_current_sprint: true` (default `false`) makes the current iteration the first sort key of the issue queue: its routable issues come before all others, whatever their priority, and keep the usual order among themselves. The queue filters still apply. Untargeted `next` then reads the board on every collect.

The current iteration is the one with `startDate <= today < startDate + duration` (UTC), in the field `board.iteration_field` (empty: the first iteration field found on the board's items). The read is `pipeline-vcs.sh list-sprint`, GraphQL, 100 items a page up to `TALOS_BOARD_MAX_PAGES` (50); it needs the `project` or `read:project` scope. A failed, unreadable or capped read drops the sprint line and the preference for that pass and fails nothing. Other providers get no line and no reordering.

### Commands to run by hand

From `~/.talos/scripts` (or `scripts/` in a checkout); `--dry-run` prints the call instead.

- `pipeline-vcs.sh list-issues | list-prs | view-issue <n> | view-pr <n>`: read as JSON.
- `pipeline-vcs.sh check-pr-body <pr>`: exit 0 when the PR body has a `Positive controls:` and an `AC to test map:` section with text under them; exit 1 with `check-pr-body: missing positive-control list` / `missing AC to test map` on stderr; exit 2 for a non-numeric PR; a failed fetch exits 1.
- `pipeline-vcs.sh pr-closes-issue <pr> <issue>`: prints `closes` or `part-of` (exit 0), or exits 2 with nothing on stdout when the PR cannot be read ([Closing the issue after a merge](#closing-the-issue-after-a-merge)).
- `pipeline-vcs.sh batch-members <lead>`: the open issues whose body has `Batched into: #<lead>`, one number per line ascending; nothing for none, exit 3 with nothing on stdout when the list cannot be read ([Which issues enter the queue](#which-issues-enter-the-queue)).
- `pipeline-vcs.sh label-issue <n> --add pipeline:ready`: queue an issue (`--remove` drops a label).
- `pipeline-vcs.sh current-user | assert-sync`: your login; checkout clean and level.
- `pipeline-vcs.sh comment-issue <n> | comment-pr <n>`: post a comment. A stage that can write files (only developer and docs) writes its body to `.talos/<role>-*.body`; any stage passes `--body-file -` with a heredoc on stdin, or, for a long body, builds a file with `draft-append` (a headless `claude -p` session refuses a Bash command over about 9 KB with `Parser aborted`). A `--body-file` or stdin body is never read as a path. A positional or `--body` body that is one whitespace-free token naming a readable file (bare, relative or absolute) is refused with "use `--body-file`", so a path is never posted as the comment; any other text is posted as written.
- `pipeline-vcs.sh draft-append <name> --body-file -`: append stdin to `.talos/drafts/<name>.md` in the checkout and print `path=<p> bytes=<new total>` (the path is relative at the checkout root, else absolute). `<name>` is `[a-z0-9-]+`; any other name, or a symlinked draft path, is refused with nothing written. It appends to what is there, so use a new name for each draft. `.talos/` is git-ignored, drafts with it. Then `pipeline-criteria.sh spec-check <path>` and `comment-issue <n> --body-file <path>` read the file. Parts under 6 KB stay clear of the headless 9 KB limit. No provider call.
- `pipeline-vcs.sh post-threat-model <n> --body-file <path|->`: post the issue's latest PM spec (the one `view-issue --spec` keeps), unchanged from its `**PM spec:**` line, then a blank line and the given section, as one new comment. CRLF and lone CR line endings, in the spec and in the section, are posted as LF. Exit 1, nothing posted, for a section with no `## Threat model` line, an issue with no PM spec comment, or a combined body over the comment size caps (the 9 KB limit is on the agent's command, not on this comment). `github`, `github-api`, `gitlab` and `azure`; `file` exits 2.
- `talos.sh state --summary`: in flight, waiting, next, other operators' items.
- `talos.sh map [--refresh|--forget <slug>]`: the project map (below); `--refresh` first reads the provider once (a collect and the merged PRs of the last 7 days); `--forget <slug>` drops a repository from the registry. `scripts/talos-buzz.sh <redraw|refresh|forget|open|open-url> <slug>` is the narrow entry point the Buzz plugin spawns (below).
- `talos.sh test-audit [--file-issues] [--max N]` (`pipeline-criteria.sh test-audit`): the checkout's own test suite, audited for the bloat the reviewer's [`test-footprint`](#criteria-first) check looks for, across the whole tree instead of one PR's diff (#1311). Report mode (the default) writes nothing at all and prints counts first: `test-files <n>`, `test-lines <n>`, `prod-lines <n>`, `ratio <n.nn>` (`ratio n/a` with no production lines), then one `ticket-file <path> target=<target>` per tracked test file whose basename carries a run of 3+ digits, then one `ticket-func <path> <name>` per top-level test function whose name carries `AC`+a digit or a ticket number. A ticket-named file's `<target>` is the non-ticket file sharing the longest contiguous stem-token run with it (alphabetical on a tie), or `new:<dir>/test-<behaviour words>.<ext>` with the digits dropped — `new:...test-uncategorized...` when nothing but the digits is left. `ticket-file` lines sort by target then path, `ticket-func` lines by path then name. `--file-issues` turns the report into work items: it groups the ticket-named files by target, biggest group first (ties by target path), takes the first `--max N` (default 5) and files one cleanup issue per group with `pipeline-vcs.sh create-issue` and **no label at all**, so filing them starts no run — the owner picks which folds to do. `list-issues` is read once; a target an open issue already carries (its body has the marker line `<!-- talos:test-audit target=<target> -->`) prints `skip <target> open=<n>` and is not filed, so a second run files nothing new. Only `issue <url> <target>` and `skip ...` lines are printed. Outside a git repository it prints `test-audit: not a git repository` and exits 1; `--max` without `--file-issues`, a negative or non-integer N, an unknown flag or a positional argument is usage (exit 2). Like `map` it dispatches no stage, so it needs no runner CLI on `PATH` (#907).
- `pipeline-vcs.sh list-merged-prs [--since YYYY-MM-DD]`: the PRs merged into the base branch, newest first, as `[{"number", "issue", "title", "mergedAt"}]` (`issue` is the issue the PR closes by the rule `find-pr <n> merged` uses, `null` when unknown; azure also reads the PR's linked work items). Read only, on `github`, `github-api`, `gitlab` and `azure`; a failed read or one that hits the 20-page cap exits 1 and prints no partial list, `file` exits 2 with `not implemented for provider 'file'`.

### Project map

`talos.sh map` writes `${TALOS_HOME:-~/.talos}/maps/<owner>-<name>.html`, one self-contained HTML page for the repository (no script, no external asset, light and dark, phone width), and records it in `maps/index.json`, the registry of every repository rendered under that `TALOS_HOME`. It prints `map=<path>` and nothing else (#1237): there is no `maps/index.html` any more — the list of projects is the dashboard's own `/` page, which [`talos.sh ui`](#talossh-ui) serves from that registry — and a render removes an index page an older Talos left in `maps/`. The page written by `map` is still a plain file, but it is written to be served: its header carries the dashboard's two tabs, **Dashboard** (this page) and **Settings** (this project's settings page on that server), and its switcher's **All projects** is `href="/"` and its **Global** entry `/global`, so the page links no path on disk and no command to type. `talos.sh run` refreshes it when a stage starts (right after `talos.sh prompt` has logged the `stage_start`, so the page shows that stage running now while its agent works), after every stage and once at its end, after the run has released its leases; the first failure is `warn reason=map-failed` and the run goes on without the map (one warn per run, so an unwritable `TALOS_HOME` is not one per stage). A run the `/talos:pipeline` skill drives feeds it too: outside `talos.sh run`, `talos.sh next` and `talos.sh state` (also `--summary`) write the snapshot from their collect, and `talos.sh done` redraws the page after its writes (the same one-warn-per-process `warn reason=map-failed`, which never changes `done`'s `next` line or exit status); the `run` driver's own `done` does not draw twice. Such a snapshot records no run, so the page shows no `Run going` pill and no Lanes panel. `map.enabled` (default true) set to `false` turns the snapshot and renders off, in a run or outside it: no `state.json` or page is written and no map warn is printed. The explicit `talos.sh map` command still renders when the key is false, and so does the render `talos.sh ui` and `talos.sh settings` do before serving. A GitLab page is named by the remote's whole path (`<group>-<subgroup>-<name>.html`) and an Azure DevOps page by `<organisation>-<project>-<repository>.html`; a page keeps the name it was first given, and a repository whose name would equal another's (`a-b/c` and `a/b-c`) gets a short hash of its path added.

It is rendered by code from local records only, with no network or provider call and no tokens (only `talos.sh map --refresh`, below, reads the provider first, and the render itself stays local), so it is the same whichever runner or harness ran the stages. Drawing a map (`map`, `map --refresh`, `map --forget` and everything `talos-buzz.sh` calls) does not need a runner CLI on `PATH`: a GUI app or a cron job without `claude` on its `PATH` still redraws it ([Profiles, runners and fallback](#profiles-runners-and-fallback)):

- the events log (the stage steps, the running stage and how long it has run, verdicts, PR numbers, blocked summaries, tokens, the activity since the run started). A relative `events.path` that leaves the git common dir is not read, as it is never written;
- the state snapshot `talos.sh run` writes to `<git common dir>/talos/state.json` each time it reads the state for a pass (queued and in-flight issues, PR stages, blocked items, owner questions, priority, whether the run is going, its end line). It also keeps the priority tier of every issue a read has named, so a merged issue is still counted in its tier. The snapshot keeps that read until the next one, so the page drawn after a stage shows the queue as the pass read it (the header says as of when), and an issue with events since then is judged by them. With a collect, an issue stays in flight only while the collect lists it (`inflight`, `queued`, `held`, `blocked`, an open PR or an unanswered owner question; `capped` names verbs, not issues), a live lane works it, or it has a running stage: an issue with only events and no live label, such as an epic closed by hand after a split, leaves In flight. With no collect, In flight is built from the events log alone. Stuck means waiting on a person: an unanswered owner question (Needs you quotes it), a stage that ended `BLOCKED:`, a gate's block or an exhausted attempt ceiling (from the collect). An issue in a fix round (a failing QA, review or security verdict, or a stage started after one) is in progress, with its round number. The snapshot's `run` entry records the run's pid: an entry whose pid is dead, or that nothing has written for 6 hours, shows as an ended run. That entry is the last writer's, so each `talos.sh run` also keeps a lane record, `<git common dir>/talos/lanes/<key>.json` (`<key>` is the first 12 hex of the sha1 of the run's worktree path), with `worktree`, `issue`, `role`, `stage_start`, `ts` and `pid`. The run writes it at each dispatch, drops the records of dead pids then, and removes its own at its end (not when it continues by exec after a merge). A lane is live when its pid is alive and its record is under 6 hours old; an unreadable record is ignored. Without a state read (a repository driven only by the LLM loop, before the first run, or a run that ended before it read the state) the page shows what the events log knows and says so;
- the issue-title cache `pipeline-meta.sh` keeps. `pipeline-hooks.sh stage_start`, which `talos.sh prompt` calls at every dispatch, caches the issue's title there (one best-effort `pipeline-meta.sh issue-title` read; a failed read changes nothing else), so a dispatched issue has a title with no provider call at render time; an issue with no cached title shows as `#<n> (title not cached)`. `pipeline-config.sh`'s `vcs.provider` decides who may ask for a title: only `github` and `github-api` reach `gh api repos/...`; with any other provider `pipeline-meta.sh` serves a good cache file and makes no call. A value that is empty, JSON (starts with `{` or names `"documentation_url"`, a GitHub error body) or longer than one line is never cached, and the map ignores such a file already on disk. A successful `talos.sh` collect also writes the title of every issue its `list-issues` read into this cache (`pipeline-meta.sh cache-titles`, one process, no provider call), so the queued and in-flight issues have titles on every provider.

The page is a dashboard: the run's state at the top, what needs you first. A wide screen (981 px and up) has a main column and a side column; a narrower one has one column. It reloads itself every 30 seconds with `<meta http-equiv="refresh" content="30">` (not a script, so the no-script rule and the content-security policy hold), and its header says so. Top to bottom:

- the header: the repository name, a run pill (`Run going · started 47 min ago` in blue, `Run going · 2 lanes · started 47 min ago` with two or more live lanes, or `Idle · last run ended: <end line>` in grey, `Idle · no run recorded` with no run) and `updated <time> (<age>) · reloads every 30 s`;
- five number tiles: **needs you** (red when above 0, a link to that section), in flight, queued, merged in 7 days and tokens in 7 days (the total of every issue the page shows, stage events and hand-driven `usage` events alike). An unknown figure is never 0: when no shown issue has a token number, the tile reads `—` with `not recorded` and the registry's `tiles.tokens_7d` is `null`;
- the **Next step** bar (`pipeline-next.py where` over the snapshot, with when the queue was read), only when a state read exists;
- the main column: **Needs you**, **In flight**, **Queued** and **Merged**; a section with no rows is left out, except In flight, which reads `nothing in flight`;
- the side column: **Lanes** (first, only with a live lane: one row per live lane, `lane <n> · #<issue>` and `<role> · <stage age>`; `<n>` is the digits ending the worktree directory name, `lane-1` is 1, else the lane's place by worktree path; with no lane record at all, as in a session driven by `talos.sh next`, the snapshot's run entry decides the pill), **Activity · this run** (what changed since the last run started, newest first, `HH:MM` (UTC) for today and `YYYY-MM-DD HH:MM UTC` for an earlier day; with no recorded run the heading reads **Activity · latest**; the first 7 in the open, the rest, up to 60, in a `<details>`; `PASS`, `APPROVED`, `CLEAR` and `CONFIRMED` are green, a failing verdict red), **Priority track** (each non-empty tier p0, p1, p2 and unlabelled as `N of M merged` with a bar; the current one is the highest with work left) and **Top spend · 7 days** (the five issues with the most tokens and the total of all).

**Needs you** lists the issues waiting on a person, each with a red tag naming why and how long ago (the age of the issue's latest event, else of the state read), the owner question in full when there is one, one `To continue:` line and the stage bar. The stop kind comes from what the map already reads, first match wins: `owner question` (an unanswered owner question in the collect), `epic · split proposed` (the issue's latest blocking event, an `event` of `blocked` or a `BLOCKED` verdict, has role `pm` or `planner`), `merge failed` (the issue is blocked, validator to docs are all done and merge is not: its merge step shows as failed) and `blocked` (any other). The `To continue:` text is fixed per kind: answer on the issue (linked), approve or edit the split (linked), rerun the issue (Talos merges main in a fix round), or read the issue's latest comment, resolve what it names, then run again. In the Merged and Queued tables every cell but the title (and the why-it-waits cell) is `white-space:nowrap`, so an issue number, PR number or age never wraps mid-value. **Queued** is a table: position, issue, title, priority chip and why it waits: `waiting on you · pipeline:needs-owner` for an issue in the collect's `held` list (a queued issue carrying `pipeline:needs-owner`), and `next free lane` for every other one, capped or not. **Merged** is a table of the issues merged in the last 7 days (issue, title, PR, how long ago, tokens with a bar); the first 8 rows show, the rest sit in a `<details>`. Every time in the header reads `YYYY-MM-DD HH:MM UTC` with a relative age (`3 min ago`). An issue with no recorded tokens shows `—`, not `0 tokens`.

The current stage is the issue's latest `stage_start` that has no later event of its own with `event` equal to that stage (the rule `talos-status.sh` uses), named by role (`QA`, `developer`, `reviewer`, `security`, `adversarial`, `docs`, `validator`, `pm`) in a blue tag with how long it has run (an open start with no lane record that is older than its stage timeout, `agents.roles.<role>.stage_timeout_s`, else `agents.stage_timeout_s`, else 6 h, which `talos.sh` passes to the map, is not running: it reads `stalled since <date>` in a red tag and no segment is marked running); a fix round (an issue with a failing review or QA verdict before) reads `fix round <K>` beside it. The stage bar on an in-flight or needs-you row is seven short segments in the order validator, pm, dev, review, qa, docs, merge, each with its name under it, and one line above In flight names the states in words so colour is not the only signal: green `done`, blue and bold `running now`, red `failed` (its latest result is a failing verdict), amber `redone` (done again after a failure of its own, or after a failing review or QA sent it back) and grey `not reached`. A `failed` or `redone` segment means a gate sent the work back. The snapshot carries no draft or ready flag, so the PR shows the collect's stage for it, never a guess. Links follow `vcs.provider`: GitHub `/issues/N` and `/pull/N` on the remote's host (`github.com` with no remote), GitLab `/-/issues/N` and `/-/merge_requests/N`, Azure DevOps `<org>/<project>/_workitems/edit/N` and `<org>/<project>/_git/<repository>/pullrequest/N` (from `vcs.azure.org_url`, `vcs.azure.project` and `vcs.repo`, else from the remote, https or ssh). Every value from a record is HTML-escaped.

**`talos.sh map --refresh`** is the one explicit read of the provider, for a repository whose work ran in another environment (its events log has no stage or `merged` event for it, so the page shows `0 merged` and stale In flight rows). It makes, in order: one `pipeline-status-file.sh collect`, written to the snapshot as `next` writes it (a failed collect stops `state-unavailable` and changes no page); one `pipeline-vcs.sh list-merged-prs --since <today minus 7 days>`, stored in the snapshot as `merged_remote` (with `merged_remote_ts`) and kept by every later snapshot write; and at most one `list-issues --no-body`, made only when an issue the collect lists has no cached title (normally none: the collect's own read caches the open issues' titles). Then it renders the page and prints `map=`. A failed merged list is one `warn reason=merged-unavailable`: the page renders from what it has and the exit status is 0. `--refresh` writes the snapshot and page even when `map.enabled` is `false` and leaves the snapshot's `run` entry as it is outside `talos.sh run`. A merge the provider reported in the last 7 days whose issue has no local `merged` event is a **merged elsewhere** row: the issue is Done (so it leaves In flight and counts in the merged tile and the header line), the PR title stands in when no issue title is cached, its time is the provider's, and the row reads `merged elsewhere` where the tokens bar would be (its tokens, in the tile and Top spend, count only its `usage` events, not its local stage events). A PR that closes no known issue is such a row of its own (PR link, title, time). A merge with local events keeps its local row. In flight lists only the collect's live issues. A plain `talos.sh map` stays offline: it makes no provider call and shows the refreshed rows from the snapshot. Any other argument is `usage`, exit 2.

**The registry (`maps/index.json`)** has one entry per repository, keyed by its slug. Besides `file`, `updated` and `line` (`51 merged · 3 in flight · 0 stuck · 14 not started`), every render writes what a card, or a redraw from outside the checkout, needs. These are the page's own numbers and text, not escaped HTML (the registry is JSON):

| Key | Contents |
|---|---|
| `provider` | `github`, `gitlab` or `azure`, as `vcs.provider` resolves (`github-api` is recorded as `github`) |
| `root` | absolute path of the repository's main checkout: the parent of `git rev-parse --path-format=absolute --git-common-dir`, so every lane worktree records the same path. `talos.sh` passes it as `--root` (a render with no `--root` has no key) |
| `config` | the absolute `PIPELINE_CONFIG` the render used, only when it is set, a regular file and not a `talos.sh run` base-branch copy (#1219: that copy lives in the run's scratch and is gone after the run); else absent. `talos.sh` passes it as `--config`. A repository rendered only with another config (terrasow's `~/.talos/terrasow.pipeline.json`) needs it to be redrawn from elsewhere |
| `tiles` | `{"needs", "in_flight", "queued", "merged_7d", "tokens_7d"}`: the page's five tiles, `tokens_7d` as the integer the tile abbreviates, or `null` when the tile reads `not recorded` |
| `needs` | the first 3 rows of **Needs you**, in page order, each `{"issue", "title", "kind", "since", "why", "next", "url"}`: `kind` is the stop kind the page shows (`owner question`, `epic · split proposed`, `merge failed`, `blocked`), `since` the ISO time its tag's age counts from, `why` the row's one-line reason (the owner question on one line), `next` the `To continue:` text without that prefix and `url` the issue link. `title`, `why` and `next` are cut at 200 characters. `[]` with no stuck issue |
| `run` | `{"going": bool, "lanes": n}`: the run pill's and the Lanes panel's facts. With a live lane, also `"issue"`, `"role"` and `"stage_since"` (its `stage_start`) of the newest one |
| `state_read` | ISO time of the state read the page shows as `queue as of`, or `null` when the page has no state read |

The registry's read-modify-write takes an exclusive `flock` on `maps/index.json.lock` and writes through a temp file and a rename, so two renders (or a render and a later `map --forget`) never lose each other's entry. A lock not taken within 10 seconds skips the registry update (`index.json`) with one `talos-map: registry busy` line on stderr; the page is still written and the exit status does not change.

**`talos.sh map --forget <slug>`** removes `<slug>`'s entry from `maps/index.json` under the `index.json.lock` lock, then prints `forgot=<slug>`. It deletes no map page, no events and nothing in a repository, and needs only `TALOS_HOME` (no git repository, no config, no provider call), so it runs from any directory. A slug that is no registry key is `stop reason=usage`, exit 2, and changes nothing; a lock not taken within 10 seconds is `map-failed`, exit 1.

**`scripts/talos-buzz.sh <verb> <slug>`** is the only entry point the Buzz plugin spawns (#904). Buzz's `host.spawn` appends the caller's arguments to a declared command, so a plugin that could spawn `talos.sh` itself could pass any verb, `run` included; this script takes five verbs and a slug (`open-url` also a URL), runs `talos.sh` from its own `scripts/` directory, and needs no shell profile (`python3 -I`, coreutils and pure shell).

- **Slug check.** `<slug>` must be an exact key of `${TALOS_HOME:-~/.talos}/maps/index.json`, at most 200 bytes, with no control character and no `..` path part. The entry's `root` must be an absolute, existing directory that contains `.git`, its `config`, when present, an absolute regular file, and (for `refresh`, `open` and `open-url`) its `file` must match `^[A-Za-z0-9._-]+\.html$`. Anything else prints `talos-buzz error=<reason>` (`usage`, `bad-slug`, `unknown-slug`, `registry-unreadable`, `entry-invalid`, `root-invalid`, `config-invalid`, `file-invalid`, and a few for an unusable temp or `.refresh` directory), exits 2 and runs nothing. An unknown verb, a missing slug or an extra argument is `error=usage`. A project whose `root` is gone fails the check for every verb, `forget` included.
- **Running.** `talos.sh` runs in `root`, with `PIPELINE_CONFIG` set to the entry's `config`, or unset when it has none (an ambient one never leaks in), and `TALOS_HOME` exported.
- **Output.** Every stdout line starts `talos-buzz `, so the plugin can stream it; `talos.sh`'s own stdout is never echoed (it is read only for `map=`, `stop reason=` and `warn reason=merged-unavailable`). Exit status: 0 for `done` and `busy`, 1 for `failed`, 2 for `usage` and `error`.

| Verb | Runs | Prints |
|---|---|---|
| `redraw` | `talos.sh map` (local records only) | `talos-buzz phase=render`, then `talos-buzz done map=<path>` |
| `refresh` | `talos.sh map --refresh` (15 to 30 s) | `talos-buzz phase=reading`, then `talos-buzz done map=<path> [warn=merged-unavailable]` |
| `forget` | `talos.sh map --forget <slug>` | `talos-buzz done forgot=<slug>` |
| `open` | `open` (macOS) or `xdg-open` on `<TALOS_HOME>/maps/<file>`, rebuilt from the entry's `file` | `talos-buzz done opened=<path>` |
| `open-url <slug> <url>` | `open` (macOS) or `xdg-open` on the URL, one argv element, no shell, stdin closed | `talos-buzz done opened-url` |

**`open-url` (#917).** Buzz opens no new window from the map frame and its plugin API has no open-URL call, and its CSP (`script-src 'self'`) also stops an inline script in the frame from relaying a click. So every link the plugin shows (the needs rows on the cards, the issue and PR links in the map, via a click handler on the frame's document) goes through this verb, which runs the system opener only for a URL Talos drew for that project. It takes three arguments; every other verb takes two, and any other count is `error=usage`. After the slug check (the entry needs a valid `root` and a plain `file`):

- The URL is at most 2048 characters, has no whitespace or control character, and its scheme is `https` or `http`; else `talos-buzz error=bad-url`.
- The URL must equal, exactly, an `href` of the project's map page (`<TALOS_HOME>/maps/<file>`, read with `html.parser` under `python3 -I`, entities unescaped) or a `needs[].url` of the registry entry; else `talos-buzz error=url-not-on-map`. Both errors exit 2 and run nothing.
- It never writes the registry or the refresh records. A failing opener is `talos-buzz failed reason=failed detail=<text>` and exit 1, like `open`.

A failed `redraw`, `refresh`, `forget`, `open` or `open-url` prints `talos-buzz failed reason=<word> detail=<text>` and exits 1. `detail` is the last non-empty stderr line, control characters stripped, at most 200 characters. The reason is `auth` when stderr names `gh auth login`, `az login` or HTTP 401 or 403; else `state-unavailable` when `talos.sh` printed `stop reason=state-unavailable`; else `network` when stderr names a connection, timeout or DNS fault; else `failed`. A `redraw` or `refresh` whose `talos.sh` exits 0 without a `map=` line is `failed` too.

**One refresh per project.** `refresh` takes `maps/.refresh/<file>.lock`, which holds `<pid> <start time>` (one line, UTC ISO). A second `refresh` of the same slug while one runs prints `talos-buzz busy since=<iso>` and exits 0 without running anything. A lock whose pid is dead, that is older than 10 minutes or that cannot be read is taken over; the lock is removed when the refresh ends. A `maps/.refresh/<file>.lock.guard` file serialises the take-over and stays.

**The refresh record.** Each finished `refresh` writes `maps/.refresh/<file>.json`: `{"started", "finished", "ok", "reason", "detail"}` (UTC ISO times; `ok` a boolean; `reason` is `ok` on success or the failure word above; `detail` is the failure's detail, or `warn=merged-unavailable` on a warned success). It is a separate file so that the registry is never written by this script. The plugin reads it to show the last read's outcome and to back off after a failure. A busy call writes no record.

**Theme.** The page's dark palette applies under `@media (prefers-color-scheme:dark)` only when `:root` has no `data-theme="light"`, and always under `:root[data-theme="dark"]`. The page never sets the attribute, so a browser shows what it always did; an embedder (the Buzz plugin) forces either theme by adding `data-theme="light"` or `data-theme="dark"` to `:root`.

#### Buzz plugin

`buzz-plugin/` is a plugin for the [Buzz](https://github.com/block/buzz-app) desktop app (apiVersion 1): plain JavaScript, no build step, no npm dependency. It shows every project in `maps/index.json` as a card (what needs you, what is running, when the provider was last read) and, on a click, the project's map in a sandboxed frame, with Refresh and Open in browser. The badge on its sidebar row is the total of `tiles.needs`.

![The Talos page in Buzz, light theme (example projects)](images/buzz-plugin-projects-light.png)

- **Load it.** `install.sh --global` writes `${TALOS_HOME:-~/.talos}/buzz-plugin/` (`plugin.js`, with `__TALOS_HOME__` replaced by the absolute `TALOS_HOME`, and a generated `manifest.json`; both are in `.install-manifest`, a per-repo install copies neither). In Buzz: Settings → Plugins → Manage plugins → Load from folder → `~/.talos/buzz-plugin`. After a Talos upgrade run `install.sh --global` again and load the folder again, so Buzz reads the new `plugin.js`.
- **What the access review lists.** File reads (`host.files`: `maps/index.json`, the map pages and `maps/.refresh/<file>.json`) and one process, `bash <TALOS_HOME>/scripts/talos-buzz.sh`. Buzz appends the plugin's arguments to it, and the script accepts only `redraw`, `refresh`, `forget`, `open` and `open-url` with a registry slug (above; `open-url` only for a URL on that project's map page or in its `needs`), so the plugin cannot start a run.
- **No token, no network.** The plugin holds no credential and makes no network call. A refresh runs `talos-buzz.sh refresh`, which reads the provider with Talos's own `gh` or `az` login, exactly as `talos.sh run` does. A read that fails with `reason=auth` names the login command (`gh auth login` or `az login`) on the card and above the map, and the last map stays.
- **The map frame.** The page is shown in `<iframe sandbox="allow-same-origin" srcdoc=…>`: no `allow-scripts` and no popups, so nothing in the map can run. `allow-same-origin` lets the plugin handle the frame's clicks: an `http(s)` link (and a middle-click on one) is spawned as `talos-buzz.sh open-url <slug> <url>`, a `#fragment` link scrolls that element of the frame, anything else does nothing. The needs rows on the cards work the same way (the row keeps its `href`, so hover and copy still show the URL). Links go through `open-url` because Buzz opens no popups and its CSP blocks inline frame scripts. The plugin removes the page's `<meta http-equiv="refresh">` (the sandbox refuses it, the plugin reloads itself) and sets `data-theme` on `<html>` from Buzz's current theme (the luminance of its `--bg-panel`, else `prefers-color-scheme`). A registry `file` that is not `^[A-Za-z0-9._-]+\.html$` is refused: the plugin never reads it.
- **Refresh policy.**
  - Opening a project runs `redraw` at once (about 1 s, local records only); if its `state_read` is `null` or over 1 hour old it then runs `refresh`.
  - Opening the Projects view queues a `refresh` for every project whose `state_read` is over 1 hour old, one project at a time (the plugin never runs two `talos-buzz.sh` processes at once).
  - **Refresh** and **Refresh all** do the same unconditionally.
  - Every 30 seconds, while the page is shown and the document is visible, the plugin re-reads `index.json`, the open project's map and its refresh record, and replaces the frame only when the prepared page changed, so the scroll position holds.
  - After a failed refresh (a `talos-buzz failed` line or a record with `ok: false`) automatic refreshes skip that project for 15 minutes; a manual Refresh always runs. A `talos-buzz busy` line means another refresh is already reading: the plugin shows the spinner and does not retry.
  - A project whose registry entry has no `root` (written before the registry carried one) shows its last map and the note that Talos redraws it at its next stage (or after `talos.sh map` in the repo once); the plugin runs nothing for it. An entry not updated for over 14 days is dimmed and offers **Remove from list** (`talos-buzz.sh forget`, confirmed in the card).
  - The processes the plugin spawned are killed when the page is left.

## Isolation, locking and multi-user claims

### Isolation modes

`execution.isolation` picks the working copy each stage runs in. `pipeline-isolation.sh validate` checks it at startup and exits 1 on a bad value.

| Value | Behaviour |
|---|---|
| `worktree` (default) | The LLM loop gives each stage and issue its own git worktree; allows `issues.max_parallel` above 1. `talos.sh run` creates none for these: it runs the developer, QA, reviewer and security in the driver's own checkout and docs in a `pr-worktree` (below) |
| `branch` | Stages run in the orchestrator's own checkout on a per-issue branch; `issues.max_parallel` above 1 is refused at startup |
| `checkout` | Recognised, refused as not implemented; any other value is refused too |

Under `talos.sh run` the developer's prompt says it is not worktree-isolated, works in the driver's checkout and commits only the files its issue needs, never an untracked file it did not create; it has no `--worktree` hint (`talos.sh prompt developer --driver-checkout`, which only the driver passes). A run that starts in a checkout with modified or untracked files git does not ignore prints `warn reason=checkout-dirty files=<n> first=<up to 3 paths>` once on stderr and goes on, because a resumed run can find its own work in progress. Commit or put back modified tracked files: `pipeline-worktree.sh checkpoint` stages every tracked change. It does not commit the untracked files that were there before a stage started: `pipeline-agent.sh` records them as the issue's stage-start baseline, and the checkpoint leaves them unstaged and names them on stderr.

Only the LLM loop runs `pipeline-vcs.sh assert-sync` (in `branch` mode, before each developer dispatch, and before reviewer and security); `talos.sh run` never calls it. A dirty tree (untracked files count) or a checkout that diverged from `origin/<base_branch>` stops the issue, so commit files such as `AGENTS.md` first. Use `branch` when worktrees break the build: submodules, ignored-but-required artifacts (`node_modules/`), absolute paths into the main checkout, or a monorepo too big to copy per issue.

### Worktree lifecycle and cleanup

Under `talos.sh run` the developer, QA, reviewer and security run in the driver's own checkout (the developer creates `fix|feat/issue-<N>-<slug>` there; QA's `qa-run` checks out the PR) and docs in a `pr-worktree`; no `agent-*` worktree is created. On the LLM loop the developer worktree is `fix|feat/issue-<N>-<slug>` and QA, reviewer, security and docs run in a harness `agent-*` worktree under `.talos/worktrees` with no issue number in its name, so each stage's first verb (`pipeline-criteria.sh qa-run`, `post-approval --issue <N>`) writes `<worktree>/.talos/env` to tag it. `.talos/` is hidden through `.git/info/exclude`, and the lane markers `.talos-lane-home` and `.talos-lane-auto` are added there in the same way (never to a tracked `.gitignore`), so `git add -A` in any worktree of the repo never stages them. The QA prompt names its checkout on the `Worktree path:` line: `talos.sh prompt qa --worktree <dir>` (an absolute path of an existing directory, else `stop reason=usage`, exit 2) renders `<dir>`, and without the flag the line reads `your working directory (git rev-parse --show-toplevel)`. `talos.sh run` passes its own checkout on every QA dispatch. The docs prompt has the same line: `talos.sh run` runs docs in a worktree of the PR's head branch (`pr-worktree`, below), never in its own checkout, and passes that path.

- `pipeline-worktree.sh pr-worktree <N> <M>` runs before each docs dispatch of `talos.sh run` and prints the path of a worktree on PR M's head branch. A worktree that already holds the branch (the developer's, or the current checkout) is used as it is. Otherwise one is created at `.talos/worktrees/<branch, "/" as "-">` from `origin/<branch>` (fetched first) and tagged for issue N (`.talos/env`), so `remove <N>` deletes it after the merge; `.talos/worktrees/` goes into `.git/info/exclude` when git does not already ignore it. A worktree left under the old `.claude/worktrees/` root is still reclaimed by `remove`/`sweep`, and the root is pruned once it is empty. It exits 1 and leaves nothing behind when the head branch cannot be read, origin does not have it, the path exists without that branch, or the local branch has diverged from origin's: the run ends with `stop reason=worktree-unavailable role=docs`.
- `pipeline-worktree.sh free-pr-branch <N> <M> [--leased]` runs before every developer fix round of `talos.sh run` (before `gate fix-round` records an attempt or unblocks, and again before each developer dispatch that names a PR). The developer checks PR M's head branch out in the driver's checkout, and git refuses a branch that another worktree holds, for example one an earlier lane left behind. The verb answers one line under the repo-wide lock: `talos:pr-branch state=free` (no other worktree holds the branch, or the current checkout does; nothing written), `talos:pr-branch state=freed path=<p>` (the holder was clean and had no commit `origin/<branch>` lacks, so it was removed and its local branch deleted; or its directory was already gone and the record was pruned), or `talos:pr-branch state=held why=<why> path=<p>` with exit 3 and nothing touched. `<why>` is `dirty`, `status-failed`, `unpushed` (after a fetch; a failed fetch or a branch origin does not have counts), `lane-home`, `main-worktree`, `leased` (`--leased`, which the run passes when issue N's lease is held by another live run or cannot be read, or the holder is the checkout of a live `talos.sh run`), `nested` (another worktree lies under the holder's directory; removing the holder would delete it) or `remove-failed`. A held branch ends the run with `stop reason=worktree-unavailable role=developer pr=<M> why=<why> path=<p>` (exit 1): no developer dispatch, no attempt, no label. An unreadable head branch (exit 1) prints `warn reason=pr-branch-unread pr=<M>` on stderr and the round goes on as before. The holder is never reused as the stage's working directory.
- `pipeline-worktree.sh to-base <N>` runs after a merge (`talos.sh post-merge`, before `remove`). A checkout left on `fix|feat/issue-<N>-...` with no change to a tracked file is switched to the base branch (`base_branch`, else the default branch), fast-forwarded with `git pull --ff-only`, and the issue branch is deleted: `talos:checkout state=returned`. A detached HEAD is returned to the base branch the same way (since #644). When another worktree already holds the base branch (a lane home, where git refuses a second checkout), it fetches, detaches at `origin/<base>` and deletes the issue branch, also `state=returned`. On the base branch it only fast-forwards (`synced`); on any other branch it does nothing (`kept`). It never forces: `state=failed reason=dirty|switch-failed|pull-failed` leaves the rest as it is.
- `pipeline-worktree.sh remove <N>` runs after a merge (`talos.sh post-merge`). It removes every worktree of issue N, their local branches and the handoff file, but keeps one with uncommitted or unpushed work and says why.
- `pipeline-worktree.sh sweep [<id>...]` runs at the start (`talos.sh sweep`, with the run's queue ids) and end (`talos.sh summary`, with those ids plus the issue of every open PR) of a `/talos:pipeline` session; a bare `talos.sh run` calls neither. It removes every other worktree, dirty or not, including any it cannot identify; with no ids that is all of them. It never removes the current checkout or a lane home. It also deletes local `fix|feat/issue-<N>-*` branches that head no open PR (skipped if the PR list is unreadable) and are merged: the tip is reachable from a remote ref, or `find-pr <N> merged` returns that branch with a head commit (`headRefOid`) equal to the local tip. A squash-merged branch is deleted only then: a failed lookup, an unavailable head commit or later local commits keep it. Any other local branch, pushed or not, is left alone. It then prints `talos:worktree-sweep removed=<n> kept=<n> freed=<size> branches_deleted=<n>`, followed by ` branches=<a>,<b>` when n>0.
- `pipeline-worktree.sh status` prints worktree, dirty and branch counts and the size of `.talos/worktrees` (plus any legacy `.claude/worktrees` still being reclaimed). `list` adds `pipeline-worktree: WARNING: <N> stale worktrees exceed threshold <T>` when more than `execution.worktree_warn_threshold` are stale; the run summary relays it. The threshold changes the warning only.

### Parallel runs and locking

`issues.max_parallel` caps the issues being worked on at once: `talos.sh next` counts the leases other runs hold, and nothing else (a parked PR and its issue do not count, #1166), and answers `action=wait reason=cap held=<n,...>` at the cap, naming the leased issues, ascending. While a profile that sets `agents.profiles.<name>.max_parallel` (#1316) is active, the effective cap is the smaller of the resolved value and that profile's cap — a ceiling only, never a floor; see [Profiles](#profiles). The value is honoured as given (default 1; `4` holds up to four issues at once, the third leased issue still leaves room for a fourth and the fourth lease answers `wait reason=cap`). Without `--issue`, and while the leases are below the cap, `next` passes over open PRs whose issue another run holds a lease on (they still count toward the cap) and takes the next PR, else the issue side; it then answers `wait reason=lease` only when every PR candidate is leased and the issue side has nothing to dispatch, with the lowest leased PR's `retry_after_s` (a leased PR whose own stage is a wait answers that wait, except at stage `ready`: the draft order would start from its draft wait, so a leased PR there answers `wait reason=lease`, #1158). A leased ready issue is passed over for a free one too: it is routed only when no free candidate answers, and the answer is then `wait reason=lease`. A parked PR (blocked, `ci` or a handed-off `human-merge`, with no owner reply) is passed over the same way (#1129, #1166); when the lowest passed-over PR is a parked one the fallback answer is its own wait (`reason=blocked`, `ci` or `human-merge`). Once the leases fill the cap no PR is passed over: if another run leases the lowest PR's issue the answer is `wait reason=lease`; if not, a dispatch or merge of that PR is `wait reason=cap`, and so is its draft wait at stage `ready` (the draft order would lease the issue and go on to QA), so no further issue's PR stage starts; the `ci`, `human-merge` and `blocked` waits keep their answer. Under `execution.isolation: branch` a value above 1 is refused.

**Overlap preference.** With something in flight (an issue in the state or one with a lease) and more than one ready issue, `next` orders the ready issues of one priority so that those whose expected files do not overlap an in-flight issue come first. An overlapping issue is demoted, never blocked: it is still dispatched when nothing else fits and the cap allows it. Priority stays the first sort key (after the current sprint under [`issues.prefer_current_sprint`](#the-current-sprint)), and `state --summary` keeps its order. Nothing extra is read when nothing is in flight; an issue that cannot be read counts as not overlapping.

- *Files list.* The expected files of an issue are the bullets under a `Files touched` or `Files likely to change` heading or bold label in the issue body (a trailing parenthesised note is dropped, a backticked path is read as written); when the body has none, the same list in the PM spec (`view-issue --spec`).
- *Area labels.* With no list on either side, the expected "files" are the issue's `area:*` labels (only labels starting `area:`): two issues sharing one overlap.
- *Generated files.* A path whose last component is `querier.go`, `openapi.yaml`, `schema.ts` or matches `generated*.go` never counts, as it is regenerated on merge.
- *Migrations.* Two issues that each list a path under a `migrations/` or `migrate/` directory overlap even though the file names differ (they would allocate the same number).

**Leases.** Before `next` answers a dispatch or merge it records the issue in `<git common dir>/talos-lease.ledger`. A second run on that issue gets `wait reason=lease retry_after_s=<s>` and never takes over. `done`, `post-merge` and the end of the run release it. A lease lasts `verify.timeout_ms/1000 + verify.ci_wait_s` seconds, at least 30 minutes; a line whose process is gone is reclaimed after 10 s (`TALOS_LEASE_RECLAIM_S`). While `run` waits on a stage it renews its lease when the wait starts and then every half of that time, so a longer stage keeps its issue; renewal stops when the stage or the run ends. With `agents.stage_timeout_s` set (the role's own key first) a lease is never extended past `held + stage_timeout_s + TTL`, so a hung stage still releases its issue; with neither set, renewal continues while the run is alive. The LLM loop's stages are not renewed. `bash scripts/talos.sh lease prune` deletes dead and expired lines. The line's pid is the process whose life keeps the lease alive: `TALOS_RUN_PID` (the `run` driver, which also owns the lease), else `TALOS_LEASE_PID`, else the `next` shell's own pid. Under the LLM loop every `next` is a fresh shell, so pass `TALOS_LEASE_PID=<pid>` (one process that lives as long as the session) on every `next`, `done` and `post-merge`: the lease stays held, as in flight and never the caller's own, until `done` or `post-merge` releases it, and nothing else changes (the context budget and the map redraw stay as they are). Under `execution.orchestrator: llm` outside `run`, a dispatch or merge answer taken while `TALOS_LEASE_PID` is unset or names no live process carries `warn reason=lease-holder-unset`.

**Locks.** `mkdir`-based advisory locks (`<resource>.lock.d`, no `flock`) serialise worktree metadata (`create`, `remove`, `sweep`, `tag`, the temporary worktrees of `conflict-files` and `pipeline-mergebase.sh`) and the notification thread map. A lock whose holder died is reclaimed. One not acquired within 5 or 10 s prints a warning and the call proceeds, so a stuck lock never deadlocks a run (the lease ledger's lock is the exception: it answers `wait reason=lease` or stops with `lock-timeout`). Board updates are idempotent and not locked.

Talos manages no Docker project names, ports or scratch directories. With `max_parallel` above 1, make `verify` commands safe side by side, for example `COMPOSE_PROJECT_NAME=talos-$TALOS_ISSUE_NUMBER` (`pipeline-verify.sh` supplies `TALOS_ISSUE_NUMBER`, and `TALOS_BASE_BRANCH` for a command that scopes its work by diff: `git diff "origin/$TALOS_BASE_BRANCH"...HEAD`).

### Multi-lane repos

Several lanes (say `main` and an experiment branch) can share one remote. They need no second config file: one repo config serves every lane, and each lane's run sets `PIPELINE_BASE_BRANCH` and `PIPELINE_LABEL_FILTER` (the env layer, above every file) for its `base_branch` and `issues.label_filter`. Under `talos.sh run` the base-config step then reads `origin/<lane>:talos.pipeline.json`, and that copy's own `base_branch` (say `main`) is overridden by the same variable, so it does not stop `config-base-mismatch`. Two operations are repo-wide:

- `list-prs`: each lane's `base_branch` is passed to the GitHub `list-prs`, so a lane sees only PRs aimed at its base.
- `sweep`: it would delete an inline runner's lane-home checkout. Mark each home once: `touch <lane-home>/.talos-lane-home` (untracked). Never commit the marker: a tracked one is present in every checkout, so every stage worktree counts as a lane home (#1318). `sweep` and `remove` never delete a marked directory. With more than one marker in the repo, `sweep` does nothing (exit 0) unless `TALOS_SWEEP_ALL_LANES=1`; `remove <N>` is unaffected. With one marker the sweep still runs repo-wide and spares only that home; mark every lane home (two or more markers make `sweep` a no-op) or none.

**One driver per lane home.** Start each driver with `talos.sh run --lane auto` (or `--lane <dir>` for one home). It takes the first marked home with no live driver, in sorted-path order, from the directories marked `.talos-lane-home` directly under `run.lanes_dir` (default: the parent directory of the repo's top-level; a relative path is read from the top-level), plus the top-level itself when it is marked. The claim is the file `<lane-home>/.talos-lane-claim` (`pid=<pid> host=<host> started=<utc>`), created atomically, so two drivers started at once take two homes. A claim whose process is gone on the same host is stale and taken over; a claim written on another host is never taken over (remove it by hand once that driver is gone). A home with uncommitted tracked changes is skipped with one stderr line, `lane skip <path> reason=dirty`, and so is a home that is not a checkout of this repo (neither a worktree sharing its git directory nor a clone with the same `origin` URL), `lane skip <path> reason=other-repo`, under `--lane <dir>` too. The driver then runs in that home and removes the claim when it ends (a normal end, `run --stop`, SIGTERM or SIGINT), keeping it across its own restart after a merge. The claim file is added to the repo's `info/exclude`.

**Created on demand, removed when done.** When no marked home is free, `run --lane auto` creates a lane worktree itself (#1309): if fewer than `run.max_lanes` (default 4) directories under `run.lanes_dir` carry a `.talos-lane-auto` marker, it runs `git worktree add --detach` for the next `<repo dir>-lane-<n>` at `origin/<base_branch>`, marks it `.talos-lane-home` and `.talos-lane-auto`, and claims it. Only once that cap is reached is there no free home: the driver prints `stop action=wait reason=no-free-lane` and exits 0 before it reads any state. At the run's final exit (a normal end, a `stop`, SIGTERM or `run --stop` -- never the image exec'd after a merge) an auto lane that is clean (no uncommitted tracked changes and no new, untracked, non-ignored file -- Talos's own `.talos-lane-*` markers do not count) and fully pushed is removed: the directory, its `git worktree list` record, and the local branches the lane itself checked out (from its HEAD reflog), whose commits are all on origin. Other branches of the repository are neither deleted nor counted, and a git read that fails keeps the lane (`why=unpushed`). A dirty or unpushed auto lane is kept, markers and all, with exactly one stderr line -- `talos: lane kept why=dirty path=<p>` or `talos: lane kept why=unpushed path=<p>` -- and a later `--lane auto` claims it again once it is free. A home without `.talos-lane-auto` (one you marked by hand) is never removed; at final exit, when it is on a branch, clean and fully pushed, it is left detached at `origin/<base_branch>` so it can never hold a PR branch.

**Waiting instead of exiting.** `talos.sh run --wait-retry`, or `run.on_wait: retry` in the config (default `exit`; the flag wins), keeps a driver up while nothing is routable: a `wait` answer of `next` that would end the run (`cap`, `lease`, `rate-limited`, ...) prints nothing, sleeps and asks `next` again, and a retried pass does not count against `--max-iterations`. Only `next`'s answers are retried; the driver's own waits still end it, as without the flag: the provider-quota wait (at start-up and after a stage dispatch), a rate limit the driver itself meets, `lease` when the driver cannot take an issue's lease, `base-synced` and `ci-pending`. The sleep is the answer's `retry_after_s` (at most 900 s), else 60 s doubling per consecutive wait up to 900 s, back to 60 s after a pass that dispatches or merges; each sleep is one stderr line, `wait-retry sleep=<s> reason=<reason> attempt=<n>`. `run --stop` (and `run --stop --now`) ends a sleeping driver within a second. `ask-owner`, a `block` verdict and a failure end the driver too: restarting a driver that exited on `block` or a failure remains the operator's job (Talos runs no supervisor).

| Key | Default | Meaning |
|---|---|---|
| `run.lanes_dir` | empty | Where `run --lane auto` looks for marked lane homes; empty means the parent of the repo top-level |
| `run.max_lanes` | `4` | Cap on auto lanes `run --lane auto` creates on demand under `run.lanes_dir`; a non-integer or below-1 value behaves as 4 |
| `run.on_wait` | `exit` | `retry` makes every `run` behave as `run --wait-retry` |

### Multi-user claims

Several people can run Talos on one repo, each with their own login. The issue assignee is the lock; no label or file is added.

| Key | Default | Meaning |
|---|---|---|
| `issues.claim` | `true` | `false` turns claiming and the filter off |
| `issues.assignee` | `self` | Who `create-issue`, the move to `In progress` and `assign-pr` (a PR or MR Talos opens or resumes) assign: `self`, a login, or `none`. An existing assignee is never overwritten |
| `identity.name` | unset | The login you claim under; what `self` means when set |

Identity, resolved once per run: `issues.assignee` when it names a login, else `identity.name`, else the authenticated login (`current-user`). Claiming is off when `issues.claim` is false, `issues.assignee` is `none` or empty, or no login resolves (an Actions token, file mode). Set `identity.name` where the authenticated name is not assignable, such as an Azure DevOps UPN. Keep `self` in a shared config; a fixed login makes everyone claim as that person.

**Claim.** `talos.sh claim <N>` is the one way Talos takes an unassigned issue: it assigns it to you and reads the assignees back. If another login landed at once, the lowest login (case-insensitive) keeps it and the others run `unassign-issue`. GitHub and GitLab hold several assignees, so both writes land and the read-back settles it; Azure DevOps holds one, so the later write wins. Talos releases a claim only when it loses that tie; a blocked issue stays yours until a human unassigns it. `next` and `run` never claim: an issue that nobody is assigned to is not picked up by whichever operator's Talos runs first (an issue made with `gh issue create`, `az boards work-item create` or by another tool has no assignee). Assign it to yourself, or run `claim <N>`; the next `next` routes it.

**What others see.** `collect`, `state`, `next` and `run` act only on issues assigned to you, and on pipeline PRs of such issues; an issue you hold stays yours if someone is added. Another operator's issues and PRs are never routed: `talos.sh state --summary` lists them as `theirs: #N (@login)` and `next --issue N` answers `wait reason=theirs`. Issues with no assignee (carrying a Talos label or an open pipeline PR) are listed as `unassigned: #N` and `next --issue N` answers `wait reason=unassigned hint=claim:N`. Issues Talos creates itself (`create-issue`, planner sub-issues, follow-ups) are assigned at creation (`issues.assignee`); if that assignment does not land, `create-issue` warns on stderr and says the issue will not route until it is assigned or claimed. With `issues.claim: false`, `issues.assignee: none` or an identity that does not resolve there is no filter and unassigned issues route as before.

`talos.sh sweep` keeps to the same rule: with claiming on it heals, unblocks (`Depends on:`), counts as blocked and epic-closes only your own issues, never another operator's or an unassigned one. It reads the same one bulk `list-assignees`; another operator's open issue still counts as open for your dependents and epics. On a provider with no assignees (`list-assignees` exit 2) or with claiming off it acts on every issue; a failed `list-assignees` read makes it do nothing for the run (`warn reason=assignees-unlisted`).

`bash scripts/talos.sh claim <N>` claims one issue and prints `claim=taken|owned owner=<me>`, `claim=lost owner=<login>`, `claim=unclaimed reason=not-assignable` (the assignment did not land, nobody holds it) or `claim=off reason=<disabled|assignee-none|identity-unresolved>`. The lease ledger separates two sessions of one user; the assignee separates users.

## Gates: verify, QA, CI and merge

`talos.sh gate merge <PR> <N>` runs every merge gate in this order and answers one verdict; it never merges itself (on `merge`, run `pipeline-vcs.sh merge-pr`).

| # | Gate | Fails as |
|---|---|---|
| 1 | No `pipeline:blocked`; every enabled role's approval label present (a human's `skip-qa` waives only this; a [lost stamp](#approvals-bound-to-the-head-sha) is put back first). With [`roles.required_when`](#risk-based-review-rolesrequired_when) a review role the diff does not need is not waited for, and a recorded decision that skips a role the gate requires blocks (`roles-decision-mismatch`). A draft whose only missing approval is `qa:pass` (under `pr.ready_gate: off` QA runs once the PR is ready) does not wait here when it conflicts with its base: it goes on to gate 4c's conflict test, and only a confirmed conflict takes gate 4c's answer; anything else (no confirmed conflict, a read that fails, a ready PR, another label missing too) waits `reason=approvals-missing` as before (#1258) | `wait` / `block` / `redispatch` |
| 2 | `check-approval-sha`: approvals match the head SHA | `redispatch` |
| 3 | `check-pr-files`: forbidden files (`skip-qa` never waives) | `block` |
| 4 | `check-closing-keyword`: closing keyword while sibling PRs are open (`block`); a check that could not look (`talos:closing-keyword-unverified`, `reason=closing-keyword-unverified`: a failed sibling or PR fetch, an unresolved repo, a failed keyword scan) waits and is re-checked next run, with no label and no comment; `siblings-capped` blocks | `block` / `wait` |
| 4b | `check-pr-body`, only when `developer.checklist` is set: the PR body has a `Positive controls:` section and an `AC to test map:` section, each with text; the missing sections are the block comment (reason `pr-body-checklist`) and a failed fetch stops the gate | `block` |
| 4c | A confirmed conflict with the base, answered before `draft-pr` (5) and `ci-pending` (6): a conflicting PR gets no CI run of its own, so it would wait on CI forever. Confirmed is gate 7's test: on github and github-api `conflict-files` lists a path; on other providers `pr-mergeable` says CONFLICTING and the local trial merge is not clean. The answer is gate 7's: `pipeline-mergebase.sh` exit 0 (or a `merge.auto_sync` update that leaves it clean) is `wait reason=base-synced`, else `redispatch reason=merge-conflict` (the developer merge-base round). No path, a check that cannot run, or a CONFLICTING read that is clean locally goes on to gates 5 and 6 as before, and gate 7 reuses these reads. Gate 1 runs the same test for a draft whose only missing approval is `qa:pass`, so a conflicting draft reaches it before QA has passed (#1258) | `wait` / `redispatch` |
| 5 | Not a draft (only when `pr.draft` resolves true) | `redispatch` |
| 6 | `pr-checks-required`; a red check is re-run at most twice per head SHA (`talos:ci-rerun` markers) | `wait` / `redispatch` |
| 7 | Stale base: `pipeline-mergebase.sh`, then `update-branch` (`merge.auto_sync`), then a developer merge-base task (`talos.sh run` dispatches it in the same run, through `gate fix-round`; a round that pushes nothing blocks). A PR that is merely behind its base, with no conflict, is also synced under `merge.queue: off` and `merge.require_current_base` (default `true`): `pr-behind` (the base head is not an ancestor of the PR head, read from git after a fetch, else from the provider's compare API) then `pipeline-mergebase.sh`, else `update-branch`, whatever `merge.auto_sync` says, and the gate answers `wait reason=base-synced`; the next run merges only once `pr-checks-required` is green at the new head. A behind-check that cannot be read, or a sync that cannot run, is `wait reason=base-check-unverified`. github and github-api only | `wait` / `redispatch` |
| 8 | `merge.auto` | `merge` / `handoff` |

`next` routes a ready PR with every approval on the CI state: `pr-checks-required` exit 0 goes to `merge` (or `human-merge`), exit 2 (pending or missing) answers `wait reason=ci`, and exit 1 with the `failed:` line (a red check) also goes to `merge`, so gate 6 re-runs CI or answers `ci-failed` instead of the PR waiting on `ci` forever. Any other answer stays on the `ci` wait. Under `merge.auto`, a PR that would wait on `ci`, or a draft with every approval current that would wait on `ready-pr` (`wait reason=draft`; under `pr.ready_gate: off` that draft has no `qa:pass` yet, since QA runs once the PR is ready), is read once with `pr-mergeable`: exit 1 (CONFLICTING) routes it to `merge` instead (#1235), where gate 4c confirms the conflict locally and answers the developer merge-base round (gate 1 sends a draft whose only missing approval is `qa:pass` on to that test, #1258); any other exit keeps `ci` / `ready`. Green and red PRs are not read. `merge.auto: false` keeps today's routes.

An unreadable gate answers `stop reason=<r>` (fail closed). Gates 3, 4 and 4b set `pipeline:blocked`; only a human clears it (for 4b, fix the body with `edit-pr-body` first).

#### Closing the issue after a merge

`talos.sh post-merge` (and the `sweep` heal of a merged-but-open issue) closes an issue only when the merged PR closes it. For an open issue it asks `pipeline-vcs.sh pr-closes-issue <pr> <issue>`, which prints `closes` or `part-of` and exits 0, or exits 2 with nothing on stdout when the PR cannot be read (fail closed, like `pr-is-draft`). On GitHub and GitLab `closes` means the PR body (the MR description) has a closing keyword for the issue (`close(s|d)`, `fix(es|ed)`, `resolve(s|d)` followed by `#N`, `owner/repo#N`, `GH-N` or the issue URL), by the same scan `check-closing-keyword` uses; on Azure DevOps it means the PR is linked to the work item; file mode always exits 2.

- `closes` (or an issue the forge already closed, which is never asked): the issue-closed comment, `close-issue`, board `Done`.
- `part-of` (a "Part of #N" PR, or a keyword aimed at another issue): the issue stays open, gets one `PR #<pr> merged (part of #<n>)` comment (it carries a hidden per-PR marker, so a second run or heal posts nothing), and its board status goes to `In progress`. No `close-issue`, no issue-closed notice or event.
- exit 2 or any other answer: nothing is closed, commented or moved on the board, and the run prints `warn reason=closing-unverified issue=<n> pr=<pr>`; the next heal tries again.

### Verify once, QA trusts CI

| Key | Default | Meaning |
|---|---|---|
| `verify.commands` | none | Shell commands run in order, first failure stops. Repo file only. |
| `verify.targeted` | `true` | `true`: while iterating the developer runs only tests covering changed files; `false`: the full list after each change. Both run the full list once, after the last change. |
| `verify.ci_scope` | `full` | `full` or `changed`, repo file only. What the required check means in the QA prompt's `Targeted run skipped:` line (shown only with `merge.required_checks` set). `full`: "CI is the full run at the head", unchanged. `changed`: the repo's PR CI runs only the tests a change selects (this repo's `tests.yml` runs `run-tests.sh --changed HEAD^1`), so the line reads "CI ran the tests this change selects and the merge queue runs the full suite" and QA writes `targeted run skipped: CI ran the tests this change selects (merge.required_checks)`. It only words the prompt; it does not change what CI runs. A Markdown-only PR whose paths no test names selects no test and is green with zero tests run; the full suite first runs on the merge-queue candidate, which is why `merge.queue: talos` makes `changed` safe. This repo's `tests.yml` has no `paths-ignore` on `push`, so a Markdown-only `talos/queue/**` candidate still runs the required `test (ubuntu-latest)` check (`paths-ignore` cannot exclude one branch, so a push to `main` runs it too). |
| `verify.ci_covers` | `true` | Repo file only. `false` says some `verify.commands` do not run in CI (for example a Swift `xcodebuild test` beside a Node-only required job). With `merge.required_checks` non-empty it undoes "CI is the full run": the developer brief carries the full `verify` list and `Final verification: the full verify list, once, before the final commit` (it replaces any `verify.dev_tests` set), and the QA prompt carries no `Targeted run skipped:` line. With no required checks nothing changes. With `verify.ci_scope: full` as well, `talos.sh env` prints `warn reason=required-checks-skip-verify`. Talos cannot tell what CI runs; this is the owner's statement. |
| `verify.targeted_commands` | none | How to run one test file of a stack Talos does not know, and how to read its result lines. A list of `{ "match", "run", "pass", "fail" }` objects, first match wins; `pass` and `fail` are optional. `match` is a glob on the repo-relative path: `*` is any characters except `/`, `?` is one character, `**/` is zero or more directories. `run` is a command template with `{file}` (repo-relative path), `{class}` (file name without its last extension) and `{dir}` (repo-relative directory); it runs from the repo root through `pipeline-verify.sh`, once per `Tests:` file that matches. The three values are substituted shell-quoted, so never wrap them in quotes yourself (a path of letters, digits and `_ . / -` is unchanged). `pass` and `fail` are extended regexes for one output line, `{n}` is the criterion number and the match cannot continue into another digit (`AC1` never matches `AC10`); a missing one is the `ok AC<n>` / `FAIL AC<n>` line, and a criterion with both a pass and a fail line is `fail`. `qa-run` and the developer's targeted runs use it; a file that matches no entry, or no key, uses `tests/run-tests.sh --for` or the first `verify` line with "test". A malformed entry is skipped with one stderr note naming its index; a `Tests:` path outside `[A-Za-z0-9_./()[]-]` is never substituted (`qa-run` ends `BLOCKED spec`, exit 4). Repo file only. Example: `{"match": "terrasow-api/**/*.cs", "run": "dotnet test terrasow-api/Terrasow.Tests --filter {class}", "pass": "^\\s*Passed .*\\.AC{n}_", "fail": "^\\s*Failed .*\\.AC{n}_"}` |
| `verify.e2e` | none | One command QA runs once on the draft, from the repo root through `pipeline-verify.sh` (so `verify.timeout_ms` applies), for example a Playwright run. Repo file only; the string is never read from the spec or the issue. It runs only after every test criterion is green and there were tests to run. Exit 0 adds `qa-run: e2e ok` and keeps the PASS verdict. A non-zero exit is a QA FAIL (`qa-run: verdict FAIL e2e exited <rc>`, a fix round) with the last 24 lines of its output, each cut to 200 characters, under `e2e failure output (data):`. The output tail is what is reported; its screenshots and videos are attached to the PR by `verify.e2e_artifacts.*` below. Empty or absent: off. |
| `verify.dev_tests` | none | The developer's verification set: a list of shell commands (repo file only) that cover the touched packages and their importers; the repo owns how that is computed. With it set, the developer prompt carries a `Developer verification set` block: those commands plus the guard tests Talos discovers itself, and the developer runs that set, not the full suites, while iterating and once before the final commit. Guard discovery is `bash scripts/pipeline-verify.sh --guards [--worktree PATH]`: it lists, sorted and at most 50, the git-tracked test files (`*_test.go`, `test_*.py`, `*_test.py`, `*.test.{js,jsx,ts,tsx}`, `*.spec.{js,jsx,ts,tsx}`, `*Test.java`, `*_spec.rb`, `test-*.sh`) whose content walks the repo or parses source (`filepath.Walk`, `go/parser`, `os.walk(`, `rglob(`, `ast.parse(`, `git ls-files` and similar, and in shell a `for f in "$ROOT"/tests/test-*.sh` loop over a glob in a path, `find <dir> ... | while` and `done < <(find <dir> ...)`; a plain `for x in a b c` is not a walker); it needs no config and changes nothing. Unset or empty, the prompt is unchanged and the full `verify` list rules. With `merge.required_checks` non-empty the set is not run: CI is the full run, and the brief carries `Final verification: Tests: files only` (the spec's `Tests:` files plus the guard tests) instead of the block. CI, `gate merge`, QA and `pipeline-verify.sh --all` are untouched. |
| `verify.e2e_artifacts.*` | none | Attaches what the repo's own e2e run already wrote to the PR as one evidence comment (`<!-- talos:qa-evidence -->`, edited by a later round, never a second one), stored on the repository's `talos-evidence` branch ([Evidence storage](#evidence-storage)). Four repo-file-only keys: `verify.e2e_artifacts.dir` (a repo-relative directory, no `..`, for example `terrasow-web/test-results`), `verify.e2e_artifacts.include` (a list of globs matched against each file's name, searched anywhere under `dir`, since Playwright nests files in a folder per test), `verify.e2e_artifacts.max_files` (default `12`) and `verify.e2e_artifacts.max_mb` (the total, default `25`). Off while `dir` or `include` is empty. Collection: right after each run that judges the PR, the head run (which includes a `verify.targeted_commands` run of a `Tests:` file) and the `verify.e2e` command, `qa-run` copies the matching files of `dir` that are not older than that run into its scratch directory, so the re-run of a failing head run, the red run and the frozen run, which can empty `dir`, cannot lose them; a stale file from an earlier run is never attached, and a run that wrote some files replaces an earlier run's. At the end of every `qa-run` that got as far as the head run, a FAIL included, `pipeline-vcs.sh attach-files <pr> <file>...` uploads them. Over `max_files`, the first ones in sorted path order are kept; a file that would push the total over `max_mb` is skipped. A file that cannot be uploaded is listed in the comment as not attached with its reason, and the comment is still posted (#811). Each case, no matching files (`none found in <dir>`) and a failed post of the comment (`upload failed (exit <rc>)`) is one `qa-run: e2e artifacts ...` line, and none of them changes the verdict or the exit code. Attachments are images inline and anything else (a `.webm`) as a link. On every provider the files are committed to the `talos-evidence` branch (created from the default branch's head) at `pr-<n>/<sha8>/<name>`; see [Evidence storage](#evidence-storage) for how it grows and how to clean it up. |
| `verify.walk.*` | none | Opt-in narrowing of `verify.e2e_artifacts.*` (above) to the video of the work done on the issue. Four repo-file-only keys: `verify.walk.specs` (repo-relative globs naming e2e spec files, the `verify.targeted_commands` `match` rules: `*` any characters but `/`, `?` one, `**/` zero or more directories), `verify.walk.max_mb` (the total for the walk's files, default `50`, 1 to 10240), `verify.walk.require_video` (default `false`) and `verify.walk.ui_paths` (globs, default none). The walk is on only when `specs` is non-empty; it reuses the `verify.e2e_artifacts.dir` and `include` collection, and with those unset the run prints `qa-run: work video not attached (verify.e2e_artifacts.dir and include are not set)`. While it is on, `max_files` and `max_mb` of `verify.e2e_artifacts` are not applied. The PR's touched specs are the files that match `specs` in `git diff --name-only --diff-filter=AMR <merge-base>..HEAD`. A collected file is attributed to a spec by its flat name (`/` as `-`, lowercased): a spec's slugs are the forms of every trailing run of its path components with the extension (everything from the first `.` of the file name) dropped, for example `web/e2e/auth/login.spec.ts` gives `login`, `auth-login`, `e2e-auth-login` and `web-e2e-auth-login`, each lowercase `a-z0-9` joined by `-`; a file belongs to the spec, among all files of the checkout that match `specs`, with the longest slug `S` such that the name starts with `S-` (two specs with the same longest slug both own it), so `login-failure-...` is never taken for `login`. Per owned file, grouped by its folder under `dir` (a file directly under `dir` is its own group), every video (`.webm`, `.mp4`) and only the last image (`.png`, `.jpg`, `.jpeg`) of the group in sorted path order are kept; everything else is dropped, never attached or stored. Files are taken in sorted path order and a file that would push the total over `verify.walk.max_mb` is skipped. Every `qa-run` that got as far as the head run, a FAIL included, prints one line ahead of the verdict: `qa-run: work video attached (<n> file(s))`, or `qa-run: work video not attached (<reason>)` with `<reason>` one of `no e2e spec touched by the PR`, `no recording found for the touched spec(s)`, `over the <N> MB cap` or `upload failed (exit <rc>)`; a skipped file beside an attached one adds `qa-run: work video skipped <k> file(s) over the <N> MB cap`. None of them changes the exit code, except `verify.walk.require_video: true`: a run that would PASS ends `qa-run: verdict FAIL work video not attached (<reason>)` (exit 1) when no video was attached because no spec was touched, no recording was found or the cap was hit, and the PR changes a file matching `verify.walk.ui_paths` (any PR when it is empty); an upload failure never fails the run. With `specs` set, the QA prompt tells QA to put the `work video` line in its verdict and to write a Results table (per-suite pass/fail counts, known flakes, lint, gitleaks and generate-gate results). |
| `tests.e2e_journeys` | none | The project's critical browser journeys: a list of spec paths (repo file only), the flows a regression must never break (sign in, checkout, create/edit/delete the primary object), roughly 15 to 20 per project. With it set, a change that alters a declared journey extends that journey's spec; any other user-facing change adds no permanent browser spec, and QA's recorded real-browser walkthrough is the proof for its criterion (`(prose: browser walkthrough)`, or `(covered: <journey test>)` when a journey already covers it). A new browser spec file is created only when the PM spec adds a journey to the list. These are rules in the PM, developer and QA prompts, not a gate. A value that is not a list, or a list with an entry that is not a repo-relative path (letters, digits and `_ . / - ( ) [ ]`, no leading `/`, no `..` segment), prints one stderr warning and reads as unset. Unset: browser specs are added as before. |
| `verify.ready` | none | Shell commands `qa-run` runs in order, one at a time, from the repo root through `pipeline-verify.sh` (so `verify.timeout_ms` applies), before every run of the `Tests:` files: the head run, the flaky re-run, the red run (after the checkout of the red commit) and the frozen run. Use it to make the environment fit to test, for example to restart or reload the dev server and wait until it answers, so a checkout that restarts the app does not fail the criterion. Repo file only; the commands are never read from the spec or the issue, and Talos does not retry them. The first one to exit non-zero ends the run as `qa-run: verdict BLOCKED environment: <cmd> exited <N>` ([Criteria first](#criteria-first)). Empty or absent: nothing runs. |
| `verify.teardown` | none | Shell commands that take down an environment a killed verify left up, so the next run does not stop `reason=environment` (for example the repo's own script that stops its compose project). They run in two places, in order, one at a time, each as `bash -c <cmd>` through `pipeline-verify.sh --issue <N>` (so it sees `TALOS_ISSUE_NUMBER`): in `talos.sh run` when QA ends `BLOCKED: verify: timed out after <n> ms`, from QA's checkout, before the `verify-timeout` stop and before any `pipeline:blocked` label, each under a wall-clock limit of `verify.timeout_ms`; and in `qa-run`, once per call from the repo root, before the first `verify.ready` command and the head run (not again before the re-run, the regression run, the red run or the frozen run). Best effort: a command that exits non-zero or is killed is only one line, `talos: verify.teardown: <cmd> exited <rc>` on the driver's stderr or `qa-run: verify.teardown: <cmd> exited <rc>` (`<cmd>` cut to 120 characters); the later commands still run, the stop reason stays `verify-timeout` and the `qa-run` verdict and exit code do not change. Repo file only; the commands are never read from the spec or the issue, and Talos does not retry them. Empty or absent: nothing runs. |
| `verify.qa_mode` | derived | `ci` when `merge.required_checks` is non-empty, else `local`. Explicit `ci` with no required checks becomes `local` (stderr warning). Repo file only. Where `merge.required_checks` is non-empty the developer also trusts CI: its final verification is the spec's `Tests:` files and the guard tests, not the `verify` list. |
| `verify.ci_wait_s` | `900` | CI wait budget, 1 to 86400 s |
| `verify.ci_requeue_stuck` | `true` | Azure only. `pr-checks-required` requeues a Build policy evaluation that is `queued` with no build attached, once per PR, evaluation and source commit, then reports it `stuck` (exit 1) on the next read so the driver stops waiting. `false`: a stuck evaluation stays plain pending. |
| `verify.timeout_ms` | `600000` | Foreground timeout for each verify and CI-wait call, 1 to 86400000. The claude harness stops a foreground command at 600000 ms, so under the claude runner the stage prompts state `min(verify.timeout_ms, 600000)` and `talos.sh prompt` warns on stderr when the configured value is over the cap; other runners get it unchanged. When the QA runner is clamped this way, `talos.sh run` runs `qa-run` itself before it dispatches QA, with no foreground cap, writes its stdout and stderr to `.talos/qa-run-<pr>.out` in the QA checkout (replaced each time), and the QA prompt states that file and the exit status in place of the command (#1131). A suite that needs longer goes in several `verify.commands` (for example `bash tests/run-tests.sh --quiet --shard 1/4` to `4/4`) or `qa_mode: ci`. Shards are balanced on `tests/timings.txt`, so a new `tests/test-*.sh` needs an entry there (`bash tests/update-timings.sh`); `tests/test-shard-weights.sh` fails without one |

- Verify runs in the foreground only, through `scripts/pipeline-verify.sh [--issue N] [--worktree P] [--base B] [-- cmd]`, which exports the stage identity and prints `talos:verify issue=.. worktree=..`. It also exports `TALOS_BASE_BRANCH` to every verify, targeted and e2e command (and `verify.ready` / `verify.teardown`): `--base` when given, else `base_branch` (with `PIPELINE_BASE_BRANCH` over the files), else the branch `origin/HEAD` names, else `main`; a value already in the environment is replaced. `qa-run` passes the base it judges against (`--base <b>`, else the resolved base) and `red-check` the resolved base of the repo it was started in.
- QA never runs the full list, except under `pr.ready_gate: qa-local` while the PR is a draft ([Draft PRs](#draft-prs)). `scripts/pipeline-criteria.sh qa-run` runs the spec's test files; other targeted runs use `tests/run-tests.sh --for <path> --strict` (Talos's own runner; exit 3 means no test selected and QA relies on CI). With Talos's own runner QA adds `--budget-s <budget-s>`, `min(verify.timeout_ms, 600000)/1000 - 60` seconds (540 at the default): `run-tests.sh` estimates the selection as `max(ceil(sum of tests/timings.txt weights / jobs), heaviest weight)` and, over the budget, prints `estimated <n> s over budget <b> s (<k> test file(s)); not run` and exits 6 without running anything (a bad `--budget-s` value exits 2). Exit 6 is reported, never a block and never a pass: with `merge.required_checks` non-empty QA writes `targeted run skipped: estimated <n> s over budget; CI is the full run`, with it empty the targeted run is "not run" for those files. That test, not the `verify.qa_mode` label, decides whether CI is the oracle (`qa_mode` only decides whether QA also waits for CI), so Talos's own `qa_mode: local` plus `required_checks` gets the CI wording. A target repo with another runner keeps `verify.targeted_commands` and no budget. With `merge.required_checks` non-empty, `verify.ci_covers` not `false` and Talos's own runner present, the QA prompt carries a `Targeted run skipped:` line instead: QA does not run `run-tests.sh --changed` at all (it repeats the full CI run at the head and is what times out under load), writes `targeted run skipped: CI is the full run (merge.required_checks)`, and `qa-run` and the required-checks gate are unchanged. The line is never rendered for the pre-CI gate shape (CI has not run) or for a checkout without `tests/run-tests.sh` (the no-runner line wins). Reviewer, security and docs never run verify.
- Under `ci`, the run driver, not QA, waits for CI. Before it dispatches QA, `talos.sh run` calls `pr-checks-required <pr> --wait <verify.ci_wait_s>` itself (at most 3600, no stage cap, printing `wait reason=ci` while it waits): green dispatches QA; a red check dispatches QA, which reports it; a check still pending at the budget ends the run with `wait reason=ci-pending` (exit 0, no QA, no `pipeline:blocked`, no attempt counted) and the next run resumes. Not under `ci.parallel_with_qa`, where CI runs while QA works. QA's own wait then finds CI done, and its budget is `B = min(verify.ci_wait_s, verify.timeout_ms/1000 - 30)` (570 s at the defaults; the prompt says `CI wait budget: <B> seconds` and its command carries `--wait <B>`), so it always ends inside the stage's foreground cap. `next` checks mergeability only for a ready PR whose required checks are pending or missing, and for a draft with every approval current (both under `merge.auto`, #1235): a CONFLICTING one goes to the merge gate and its developer merge-base round instead of a CI wait that never ends. Otherwise QA can still be dispatched into a `CONFLICTING` PR (the pre-QA sync below handles a union-path conflict), and `qa-run` refuses to run anything there; red required CI re-dispatches the developer instead.
- A stage session cannot read CI logs, so while a required check is red the driver reads the failing lines itself (`pipeline-vcs.sh ci-failure-excerpt`, [Required checks](#required-checks)) and puts them in the QA prompt and the developer fix-round prompt as a `CI failure excerpt` block. QA names the failing test from it; the fix round starts from it instead of guessing.

### Browser and unverifiable criteria

Visual checks are configured and optional: a missing capability never stops the pipeline by itself.

| Key | Values (default first) | Scope | Meaning |
|---|---|---|---|
| `qa.unverifiable` | `note`, `fail` | repo | What a `prose` criterion QA cannot check, for lack of a harness, tool or permission, does to the verdict. QA reports it on its own line, `AC<n> prose unverified (<why>)`. `note`: `post-approval <pr> qa` posts the PASS with those lines under a **Needs a human** heading in the PR verdict comment and adds `qa:pass`; `post-verdict <pr> qa --fail` lists them under the same heading beside a real failure, and refuses (exit 1: nothing posted, nothing blocked, no `pipeline:blocked`) a body that names no other failure. A `FAIL: ci-pending` wait is never refused. "No other failure" is strict: apart from lines that say only `AC<n> prose unverified (<why>)` (markdown around it allowed) and the "Needs a human" heading, every body line, and `--summary` when given, must be blank or be, to its end, a code fence, a non-failing line `qa-run` prints, the `targeted run skipped: ...` line, the merge-queue candidate gate line or an all-green `CI per-job results` table. Any other line, including an unverified line with text after it (`... - see notes`), counts as a possible failure and the FAIL is posted. Every line with an AC id and `prose unverified` is listed under the heading; one with other text also stays where it was. It never turns a FAIL into a PASS itself. `fail`: those lines are ordinary failures, `post-verdict` posts them as before and `post-approval` refuses a verdict with any line that has both an AC id and `prose unverified`. Under both, a test criterion that is not green and a code defect are a FAIL. `qa-run` prints `qa-run: unverifiable prose policy: <value> ...` when the spec has prose criteria and the run passes or finds no usable runner. |
| `qa.browser` | `off`, `playwright` | repo | `claude -p --setting-sources project` loads no user-level MCP server. With `playwright` and the claude runner, the `qa` and `developer` stages get `--mcp-config <talos>/templates/mcp/playwright.json` and the `mcp__playwright` allow rule (with your own `--allowedTools` or `--dangerously-skip-permissions` in `agents.runner_args`, the config only). That file pins an exact `@playwright/mcp` version, run through `npx` with `--browser chromium --headless --isolated --output-dir .talos/qa-shots`; `install.sh --with-browser` pre-installs its Chromium. A repo whose own `.mcp.json` (in the stage's directory or the repo root) defines `playwright` keeps its server: Talos adds the rule and no second server, and the headless stage loads it only when the repo's `.claude/settings.json` approves it (`"enableAllProjectMcpServers": true`). Other runners get nothing, and neither do native subagents of an in-session orchestrator. **Risk:** `mcp__playwright` allows every tool of the server, in stages that act on untrusted issue and PR text: the browser can reach any address (a way to send repo content out or to read internal services), and the server may offer tools that run code or upload files, which the Bash allow list and the `Edit`/`Write` denies do not cover. Use it only where you accept that. The QA profile uses the browser for visual criteria, saves screenshots without a file name (so they land in the output directory), reads them and cites them. Playwright does not drive an iOS app: use `verify.e2e` with `verify.e2e_artifacts.*` for an XCUITest screenshot suite. |

`talos.sh env` prints the effective `QA_BROWSER` and `QA_UNVERIFIABLE`; any other value reads as the default and adds `warn reason=invalid-value key=<key>`.

### Evidence storage

`verify.e2e_artifacts.*` (above) keeps QA's screenshots and videos in your repository, on the same branch on every provider, so you can plan for the space.

- **Where.** The files live on the `talos-evidence` branch at `pr-<n>/<sha8>/<name>` (`<sha8>` is the first 8 characters of the PR head QA ran against). Talos creates the branch from the default branch's head on the first run and commits to it. It is never merged, and nothing but the links in the `<!-- talos:qa-evidence -->` comments reads it. Any file type works, a `.webm` included; nothing is converted.
- **Growth.** Every QA round that reaches the head run adds a `pr-<n>/<sha8>/` folder (a re-run at the same head overwrites its own). A PR with videos is typically a few MB per round; `verify.e2e_artifacts.max_files` and `.max_mb` cap one round, nothing caps the branch. Git keeps history, so deleting files from the branch does not shrink the repository by itself; deleting or resetting the whole branch does, once the host collects the unreferenced objects.
- **Check the size.** The branch's current files: `git fetch origin talos-evidence && git ls-tree -r -l FETCH_HEAD | awk '{s+=$4} END {print s}'` (bytes). The whole repository, history included: GitHub `gh api repos/<owner>/<repo> --jq .size` (KB); GitLab `glab api 'projects/<id>?statistics=true'` (`statistics.repository_size`, bytes); Azure DevOps `az repos show --repository <repo> --query size` (bytes).
- **Reclaim space.**
  - Drop the folders of finished PRs in one commit: `bash scripts/talos.sh evidence prune [--merged] [--older-than <days>] [--dry-run]`, on GitHub, Azure DevOps and GitLab. `--merged` picks the folders of merged or closed PRs, `--older-than <days>` those whose newest commit on the branch is more than that many days old (an open PR's folder is never picked, and a PR whose state cannot be read keeps its folder); with both, either. `--dry-run` prints one `would-prune pr=<n> reason=merged|closed|older` line per folder and writes nothing. Otherwise it prints `pruned pr=<n> reason=...` per folder and `pruned folders=<k> files=<m>`, as one commit (GitHub: a tree, a commit and a ref update through the Git Data API; Azure: one push of `delete` changes; GitLab: one commits call of `delete` actions). With no branch, or nothing selected, it says so and exits 0; a refused read or write exits 1 with `evidence-prune: <provider> refused (<status>): <message>`. Only `pr-<n>/` paths are touched. The same by hand, on any provider: clone only the branch (`git clone --single-branch --branch talos-evidence <repo-url> evidence`), `git rm -r pr-12 pr-13`, commit, `git push origin talos-evidence`.
  - Delete the whole branch, which Talos recreates on the next run: GitHub `git push origin --delete talos-evidence` (or `gh api -X DELETE repos/<owner>/<repo>/git/refs/heads/talos-evidence`); GitLab `git push origin --delete talos-evidence` (or `glab api -X DELETE projects/<id>/repository/branches/talos-evidence`); Azure DevOps `git push origin --delete talos-evidence` (or `az repos ref delete --name refs/heads/talos-evidence --object-id <head> --repository <repo>`, with the head from `az repos ref list --filter heads/talos-evidence`).
  - Links in older PR comments to a folder or branch you removed stop working; the comment text stays.
- **Clones.** A plain `git clone` and `git fetch` download the branch with everything else. Narrow it with `git clone --single-branch` (only the default branch), or exclude it from an existing clone with `git config --add remote.origin.fetch '^refs/heads/talos-evidence'` (Git 2.29 or later) and `git branch -dr origin/talos-evidence`.
- **Turn it off.** With `verify.e2e_artifacts.dir` or `.include` unset, `qa-run` collects and attaches nothing and Talos never touches the branch.

### Required checks

`merge.required_checks` (repo file only) lists check names as the provider reports them (GitHub check-run or status names; Azure policy display names, case-insensitive; GitLab job names of the MR's head pipeline). `pipeline-vcs.sh pr-checks-required <pr> [--wait <s>]` reads only those:

| Exit | Meaning |
|---|---|
| 0 | all passed on the current head |
| 2 | pending or missing (a skipped check is pending, never a pass) |
| 1 | one failed (`pr-checks-required: failed:` on stderr), or the list is empty (never a vacuous pass) |

On `github` and `github-api`, a required check whose newest check run is cancelled or skipped is pending, not failed, while a newer workflow run of the same workflow for the same head sha is queued or in progress. A `needs:` aggregate job such as `test (ubuntu-latest)` has no check run in the newer run until its shards finish, so the older run's cancelled run would otherwise read as red. A cancelled run with no newer live run is still `failed:`. The check run is matched to its workflow run by check suite (or the run id in its details URL); the runs of the sha are read once per judgement (`GET actions/runs?head_sha=<sha>`), and only when a required check is cancelled or skipped. `ref-checks-required` and the merge queue's checks loop, which reads it, answer the same.

`--wait` takes digits, at most 3600 (else exit 2). On `github` and `github-api` it polls inside the call at 30 s, 60 s, then 120 s steps; other providers answer once.

On `gitlab` the verb judges the MR's head pipeline (`head_pipeline` of the MR read). An empty `merge.required_checks` is not a refusal: the pipeline's own status stands in (`success` passes; `failed`, `canceled`, `canceling` and an unknown status fail; `created`, `waiting_for_resource`, `preparing`, `pending`, `running`, `scheduled`, `manual` and `skipped` are pending, so a skipped or manual pipeline never passes). With names, each is matched exactly against the pipeline's jobs (every page), and of several jobs with one name (a retry) the highest job id decides; the pipeline's own status is not consulted, and jobs that are not named are ignored. An MR with no head pipeline, or whose head pipeline is for another commit than the MR's `sha`, is pending (exit 2). A failed read or unparseable JSON exits 1.

On `azure` an empty `merge.required_checks` is not a refusal: the verb judges the PR's blocking policy evaluations (`isBlocking` true) instead, with the same exits (`approved` and `notApplicable` pass, `rejected` and `broken` fail, `queued` and `running` are pending). Non-blocking policies are ignored, and a PR with no blocking evaluation is pending (exit 2), never a pass. A policy-only project needs no `merge.required_checks` for this verb.

`pipeline-vcs.sh ref-checks-required <sha|branch>` judges the same list on a commit or a branch head instead of a PR (the merge queue, #927, reads it). A ref of 40 lowercase hex characters is a sha; anything else is a branch. It prints one `pr-checks` line (`name TAB pass|fail|pending|skipping|cancel TAB elapsed TAB url`) per required check reported on the resolved sha, judges them as `pr-checks-required` does (cancel fails, skipping is pending) and prints the same stderr summary line:

| Exit | Meaning |
|---|---|
| 0 | all passed on that sha |
| 1 | one failed (`pr-checks-required: failed:` on stderr) |
| 2 | pending or missing |
| 3 | could not judge: an invalid ref (empty, a leading `-`, `..`, whitespace or a character outside `A-Za-z0-9._/-`, refused before any provider call), a ref that does not resolve, a failed read, an unparseable response, or an empty `merge.required_checks` (no pipeline or policy fallback). One `pipeline-vcs: ref-checks-required: <reason>` line on stderr, nothing on stdout. Never 0 or 1. |

There is no `--wait`. Where each provider reads:

- `github`, `github-api`: `commits/<ref>` gives the sha; then the check runs and commit statuses of that sha, as `pr-checks` reads them for a PR head.
- `gitlab`: `repository/commits/<ref>` gives the sha (`id`); then its newest pipeline (`pipelines?sha=<sha>&order_by=id&sort=desc&per_page=1`; none is exit 2) and that pipeline's jobs, every page, judged as `pr-checks-required` judges them (exact names, the highest job id decides, the same status map). elapsed comes from `duration`, url from `web_url`.
- `azure`: a branch resolves through `refs?filter=heads/<branch>` to the record named exactly `refs/heads/<branch>` (none is exit 3); then `commits/<sha>/statuses?latestOnly=true`. Each name matches `context.name` or `genre/name`, case-insensitively. `succeeded` passes; `failed` and `error` fail; `pending` and `notSet` are pending; `notApplicable` is skipping (pending); anything else fails.
- `file`: `git rev-parse --verify` peels the ref to a commit (unresolvable is exit 3). The states come from `talos-checks/<sha>.tsv` under `git rev-parse --git-common-dir`, one line per check in the `pr-checks` shape. No file is exit 2; an unreadable file or a malformed line is exit 3. Nothing in Talos writes that file yet.

`pipeline-vcs.sh ci-failure-excerpt <pr|sha>` reads why a required check is red, for stages whose sessions refuse `gh run view --log-failed` and `gh api .../logs`. A PR number reads its head; 40 lowercase hex characters are a sha (the merge queue's candidate). On `github` and `github-api` (with `gh` on `PATH`), once a required check (`merge.required_checks`) failed there, it takes every failed GitHub Actions check run at the sha, required or not (the newest of its name; a cancelled or timed-out run counts; the required ones come first, then the others in the run's job order; no job is guessed to be an aggregator, so a red `ci-complete` shows beside the jobs it waited on), and runs `gh run view <run> --job <job> --log-failed`. It keeps only the runner's own result lines: `FAIL  <file>` and `FAIL  <assertion>`, the `expected:` / `actual:` / `missing:` line right after a `FAIL` line, `first failure:` and `RESULT:`. A log with none of them contributes its last 20 non-blank lines instead (the `gh` line prefix stripped). Each job is `job <name> (run <id>):` followed by at most 40 lines; the whole excerpt is at most 120 lines, the job headers included, shared fairly: each job gets an equal share of the lines the headers leave, and a job that needs fewer gives the rest to the others. A PR number whose head has no failed required job (a PR the merge queue ejected has no CI runs of its own) reads instead the candidate sha its newest trusted `talos:queue` comment names, when that comment is `queue: ejected` at the PR's current head and exactly one `Failing check: ... on candidate <branch> at <sha>` line above the quoted log names one; a sha argument never falls back. ANSI sequences and control characters are stripped, a line is cut to 300 characters, and `<!--`, `-->` and three backticks are broken apart, so a log line carries no Talos marker and cannot close its fenced block. Another provider, an empty `merge.required_checks`, a log it cannot read or no failed required check is one line, `ci-failure-excerpt: unavailable (<reason>)`; the exit is always 0, so the verb never fails a run.

`talos.sh` calls it where a stage needs the answer, and the excerpt is data, in a fenced block like every other untrusted text: `talos.sh prompt qa --pr <n>` (not the pre-CI shape) and `talos.sh prompt developer --shape fix-round --pr <n>` add a `CI failure excerpt` block when `pr-checks-required` is red at the head (green, pending or unavailable adds nothing); the QA block asks QA to name the failing test file and assertion from it. The merge queue's eject adds the excerpt of the failed candidate's checks to the PR's `talos:queue` comment, which the fix round's summary points to; that round's prompt also carries the candidate's excerpt (`talos.sh prompt developer --ci-sha <sha>`, the sha read from the trusted comment).

`post-approval <pr> qa` and `post-approval <pr> docs` never stamp a red head (exit 1, one `post-approval: <role> refused: ...` line, no marker, no label): the PR's trusted `talos:queue` state is `ejected` at that head, in every CI mode, or `merge.required_checks` is set and a required check there is red. Green, pending or missing CI and an `ejected` state for an older head stamp as before (`ci.parallel_with_qa` still makes QA require green, below); `--recover-only` is not gated. A queue state that cannot be judged refuses the same way, with a line ending `run again`: the PR has a `talos:queue` comment while the login lookup is refused and `markers.trusted_authors` is not set, or the read of that comment fails.

### Draft PRs

`pr.draft` opens the PR as a draft so docs, review and fixes start no CI. Order: developer (local verify, draft PR), docs, reviewer, security, adversarial (one stage at a time under `talos.sh run`; in parallel only on the LLM loop), one fix round, re-stamps, `ready-pr` (the one CI run), QA, merge. A QA or CI failure runs `draft-pr` first, so a fix costs one run. QA and the CI wait start only when `pr-is-draft` exits 1 with stdout `ready`; `gate merge` reports `ci_runs` (`pr-ci-runs`, GitHub only). When the run marks the PR ready and `qa:pass` is already fresh at the head (after a local QA recovery, say), it skips QA and the CI wait and the next pass goes to `ci` / `merge`; a missing, stale or unreadable `qa:pass` dispatches QA. Under `verify.qa_mode: ci` (and `pr.ready_gate` off) `talos.sh run` also asks `pr-is-draft` before every QA dispatch, because a fix round puts the PR back to draft, CI skips drafts and QA would wait on a check that never runs. A PR that is still a draft is read with a fresh collect: with every approval current it goes through the draft completion (`ready-pr`, then the CI wait and QA; a `ready-pr` failure stops `ready-pr-failed`), and with a stale or missing approval it goes to the re-stamp or review stage instead of QA. A PR that is already ready goes straight to QA; an unreadable draft state stops `draft-unverified`.

**QA pre-CI gate.** `pr.ready_gate: qa-local` (default `off`, which is the flow above, unchanged) makes QA the last stage of the draft window: docs, reviewer, security (+ adversarial), then QA on the draft, then `ready-pr`. QA checks out the PR head, runs the `qa-run` criteria and the full `verify:` list once through `pipeline-verify.sh` (the suite CI would run), never waits for CI, and `post-approval` stamps the head SHA it verified. Only a PASS fires `ready-pr`, so the one CI run is never spent on a head QA rejects; a FAIL runs the normal fix round on the still-draft PR (no `draft-pr`, no CI was ever spent) and QA runs again on the new head. CI stays the merge authority: `gate merge` is unchanged and still needs `pr-checks-required` green on the final head. After `ready-pr` no QA is dispatched and nothing waits inside a QA stage; the next pass is the ordinary `ci` / `merge` stage.

The gate applies only while `pr.draft` resolves true and `roles.qa` is on (`pipeline-draft-check.sh ready-gate` prints the effective value, `talos.sh env` as `READY_GATE`); otherwise it reads `off` with one stderr line. An unknown value reads `off` with a warning. A ready PR without `qa:pass` (a human marked it ready) gets QA after ready as before.

**CI in parallel with QA (`ci.parallel_with_qa`, default `true`).** CI is the single full-suite run, and it runs while the final QA works. PRs stay draft through dev and fix rounds (CI runs no jobs on drafts). When a head is the final candidate (every draft-window approval fresh, no open blocking finding), the run calls `ready-pr` and dispatches QA straight away, with no CI wait in between. QA runs `qa-run`, lint, the secret scan, the generate gate, the touched packages and the PR's own e2e, and the live walk; it never runs the full suite. Only then does it make one bounded `pr-checks-required <pr> --wait` right before `post-approval`, and its verdict carries a `CI per-job results` table for the head (job, result, a known flake named). The CI gate is `merge.required_checks`: name one aggregate job there (for example `ci-complete`) and that job is the oracle. `post-approval <pr> qa` is refused (exit 1, no marker, no label, `post-approval: qa refused: required CI <missing|pending|failed>: <names>`) unless every required check is green at the PR head; `check-approval-sha <n> --require-ci` is the same read as a verb (`check-approval-sha: ci: <kind>: <names>`, no `stale role=` line). `ci.known_flakes` (a list of CI check names, repo config only) allows ONE automatic `rerun-ci` when every failed required check is in the list and the head has no `talos:ci-rerun` marker yet; the marker is posted (it counts toward `gate merge`'s two re-runs), one bounded wait follows, and the approval stands only if that run is green. A failed check outside the list is never re-run. If QA or CI finds a real problem, `draft-pr` runs before the fix push (a QA FAIL inside `done`, a `gate merge` `reason=ci-failed` redispatch inside the gate), so the fix costs no CI run.

The mode is on only while `pr.draft` resolves true, `roles.qa` is on, `merge.required_checks` is non-empty and `pr.ready_gate` is `off` (`pipeline-draft-check.sh ci-parallel` prints the effective value, `talos.sh env` as `CI_PARALLEL`); otherwise it reads `false` with one stderr line and the flow above runs as before (the `qa_mode: ci` wait comes before QA). Set `ci.parallel_with_qa` to `false` to turn it off.

**A QA wait that ends with CI still pending is a wait, not a defect (#1028).** QA's `pr-checks-required --wait` is capped below the stage timeout (`B`, 570 s at the defaults), so a CI that starts close to QA and takes longer can still be pending when it ends. QA then posts the verdict line `FAIL: ci-pending <the check names>`, a fixed marker the driver reads by structure (the first verdict line of the final message), never by its prose. `talos.sh run` passes `done qa --ci-pending`: no draft conversion, no `qa:pass` drop, no Blocked card, no `gate fix-round` and so no attempt counted toward `limits.max_fix_attempts`, no developer round. The driver then waits for the required checks itself, outside the stage cap (`pr-checks-required --wait verify.ci_wait_s`, at most 3600, `wait reason=ci`) and dispatches QA again on the same head. That QA finds CI finished: green passes, and a red check is an ordinary QA FAIL with the CI excerpt, which goes to the developer. A check still pending at the driver's budget ends the run with `wait reason=ci-pending` (exit 0, lease released, nothing blocked), as under `verify.qa_mode: ci`; a second `ci-pending` QA FAIL for the same PR in one run ends it the same way. Any other QA FAIL routes to the developer as before.

**Fix on first findings (`roles.fix_on_first_findings`, default `false`).** A ready PR (`pr.draft` off, or after `ready-pr`) walks QA first, so a reviewer, security or adversarial finding discards a QA run. With the key `true` every PR walks docs, reviewer, security, adversarial, then QA, the order a draft already has: `done` answers `next=batch` for a finding on a ready PR too, the remaining enabled review roles that hold no fresh approval run on the same head, then `gate fix-round` and one developer fix round, with no QA dispatch before it. The fix push makes every stamp stale, the review roles run again, and `next` then returns `qa` once for the fix head. QA runs one at a time, after the review roles; it is not dispatched concurrently with them. Nothing else changes: approvals stay bound to the head SHA (`check-approval-sha`, `post-approval` and `gate merge` are untouched), CI and `ci.parallel_with_qa` behave as before, and the order of a draft PR is the same with the key on or off.

Costs and limits. QA-local cannot guarantee CI green: CI runs on ubuntu while a local run is often macOS (#329), so it only avoids spending the run on a locally red head. The full `verify:` list costs one more suite run per PR, bounded by `verify.timeout_ms`, and QA now runs before CI instead of alongside it: roughly 20 minutes more wall time per PR when everything is green.

`pipeline-draft-check.sh resolve` sets the effective value: explicit `false` is the ready flow; `file` mode and `github-api` never use drafts (`github-api` says so on stderr); `gitlab` and `azure` do unless `false`; `github` also runs the CI check. `pipeline-draft-check.sh check` prints one status (always exit 0):

| Status | Meaning |
|---|---|
| `ok` | PR workflows skip drafts and list `ready_for_review` in `types` |
| `no-skip` | nothing skips drafts: CI runs every push (saving lost) |
| `no-ready-trigger` | a job skips drafts but `ready_for_review` is missing, so marking ready starts no run. `pr.draft` unset: ready flow; `true`: warning only |
| `none`, `unknown` | no PR workflow, or unreadable |

```yaml
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
jobs:
  test:
    if: github.event.pull_request.draft != true   # on every job
```

Only `!= true`, `== false` or `!draft` (alone or `&&`-combined) counts as a skip. `pipeline-draft-check.sh edit <file> [--write]` prints or applies the minimal diff and never edits an existing job `if:`. Example: `../templates/ci/github-tests.yml`.

### Risk-based review (`roles.required_when`)

By default every PR gets every enabled review role. `roles.required_when.<role>` (repo-only, empty by default) names the paths that make a review role mandatory, so a UI-only or docs-only diff skips the roles that would find nothing in it. Every gate stays: approvals are still bound to the head SHA, `check-approval-sha` and CI are unchanged, and a repo without the key behaves exactly as before.

```json
{"roles": {"adversarial": true, "required_when": {
  "security": ["internal/auth/**", "**/migrations/**", "**/*secret*", "docker/**"],
  "adversarial": ["internal/auth/**", "**/migrations/**", "**/*secret*", "docker/**"]}}}
```

- **Shape.** Each `roles.required_when.<role>` is a non-empty list of globs, and `<role>` is `reviewer`, `security` or `adversarial` only. `qa` and `docs` are refused (`config-invalid`): QA feeds the `ready-gate` and `ci-parallel` resolvers and always runs.
- **Matching.** A glob is matched case-insensitively against the whole repo-relative path; `*` crosses `/`, and a `**/` segment matches zero or more directories, so `**/migrations/**` matches `migrations/001.sql` and `**/*secret*` matches `secret.go`.
- **The rule.** A role with no entry is always required. A role with an entry is skipped only when no changed path matches any glob of any `required_when` entry; any match requires every enabled review role. A role disabled by `roles.<role>: false` stays off.
- **Fail closed.** Every enabled review role is required when the changed-file list cannot be read or is empty (or has 3000 files, GitHub's cap), a path is absolute or has a `..` segment, a backslash or a control character, a renamed file's previous name cannot be read or matches a glob, the provider is not `github` or `github-api` (`unsupported-provider`), or the value is invalid (not a list, an empty list, an empty or absolute glob, a role other than the three).
- **One resolver.** `pipeline-vcs.sh required-roles <pr>` prints `required-roles head=<sha> roles=<csv> skipped=<csv or -> reason=<config-absent|no-match|matched|unclassified|unsupported-provider|config-invalid|files-unreadable> matched=<up to 20 paths> matched_count=<n>` and exits 0 whenever it decided. `next` (only with the key set), the review batch and `gate merge` all read that line; a non-zero exit or an unparsable line means every enabled role is required, which is the existing wait on a missing label.
- **The PR record.** Before a review role is dispatched and at the start of `gate merge`, Talos posts one `**Review roles:**` comment with the matched paths and a machine line `<!-- talos:review-roles head=<sha> required=<csv> skipped=<csv or -> reason=<reason> -->`, and posts again only when the head or the decision changes. The gate never trusts the comment: it recomputes with the verb, and when the newest record of a trusted author for the current head skips a role the recomputation requires, it blocks (`roles-decision-mismatch`) after recording the current decision.

### Approvals bound to the head SHA

An approval is a PR comment ending in `<!-- talos:approval sha=<40-hex head SHA> role=<role> -->` plus the role's label. `pipeline-vcs.sh post-approval <pr> <role> --body-file f [--issue n]` (`github`, `github-api` and `azure`) reads the head SHA itself, posts, labels and self-checks (`stamp ok`, or `stamp FAILED` and exit 1); it runs on `gitlab` too. `--body-file` is required for `reviewer` and `security` and optional for the other roles.

For `reviewer` and `security`, `post-approval` refuses (exit 1, nothing posted) when:
- there is no `--body-file`: `pipeline-vcs: post-approval: <role> approval requires --body-file with the review text`;
- the file is empty: `pipeline-vcs: post-approval: --body-file '<f>' is empty; the <role> review text is required`;
- the file is older than the stage's start: `pipeline-vcs: post-approval: --body-file '<f>' is stale (older than this <role> stage's start); write a fresh review for this PR`. The start is the record `talos.sh prompt` writes under the state dir, `stage-start/<role>-pr<N>`. With no record (manual use) there is no staleness check.

After a successful post the reviewer or security body file is removed; the qa and docs bodies are kept. `--recover-only` posts nothing and needs no body.

QA's FAIL is one call too: `pipeline-vcs.sh post-verdict <pr> qa --fail [--issue n] [--summary s] --body-file <path|->` (`github`, `github-api`, `azure`, `gitlab`). The body is the DETAILS text and the summary defaults to its first non-blank line (200 characters at most). It renders `qa-verdict` from `comments.templates_dir`, else the install's own `templates/comments/qa-verdict.md`, so it needs no `scripts/` or `templates/` in the cwd. The comment ends with `<!-- talos:qa-verdict sha=<40-hex head SHA> digest=<64-hex> -->`, where the digest is the SHA-256 of the comment text before that line. It then adds `pipeline:blocked` and removes `pipeline:review` on the PR, and with `--issue` adds `pipeline:blocked` on the issue, and the comment carries a `<!-- talos:blocked-by=qa -->` line before the verdict marker. A body or `--summary` that opens with `FAIL: ci-pending` is a wait (#1028): the comment is posted and nothing is blocked or unblocked, with no `talos:blocked-by` line. A QA PASS (`post-approval <pr> qa [--issue n]`) removes `pipeline:blocked` from the PR and the issue when a `talos:blocked-by=qa` comment is newer than every earlier-head `role=qa` approval marker; a block from any other source (a gate, the forbidden-files check, a person) is never touched. There is one comment per head and verdict content: a repeat with the same head and the same rendered verdict (the same marker) posts nothing and still ensures the labels, while a different FAIL on the same head, or a call on a thread holding only an older sha-only marker, is posted. Any other role, a missing `--fail`, a non-numeric `--issue` or an empty body exits 1 with nothing posted. The driver counts a `talos:qa-verdict` comment as QA's own verdict, so it posts its "stage ended without its verdict comment" fallback only when neither it nor a `**QA:** FAIL` comment is new since the last FAIL.

Every stage prompt from `talos.sh prompt` carries `Talos scripts: <abs dir>` (the install's scripts directory) and `Talos templates: <abs dir>` (`comments.templates_dir` made absolute when it exists, else the install's `templates/comments`). No prompt tells a stage to run `bash scripts/...`; a profile's `scripts/` means the `Talos scripts:` directory.

| Role | Label |
|---|---|
| `qa` | `qa:pass` |
| `reviewer` | `review:approved` |
| `security` | `security:approved` |
| `adversarial` (`roles.adversarial`) | `adversarial:approved` |
| `docs` | `docs:done` |

`check-approval-sha <pr> [--stale-list] [--head <sha>]` (`github`, `github-api` and `azure`) exits 1 when a present label has no valid marker or its SHA is not the head; `--stale-list` also prints `stale role=<role> label=<label> sha=<marker sha>` per stale role, without `sha=` when the marker gave no SHA that exists in the repository (match the line by its prefix). `--head <sha>` judges the labels against that commit instead of a fresh read of the PR head (labels, comments and waivers are read as ever), and a value that is not 40 hex exits 1; the merge queue uses it to judge exactly the commit its own sync pushed (#1314). It runs on `gitlab` too. A PR with no approval labels at all passes it (`no approval labels present`, exit 0), because `post-approval` stamps one role at a time. A merge script that uses the verb as its last gate adds the opt-in `--require-roles`: it runs the check above, then exits 1 with one `missing role=<role> label=<label>` line on stdout (and `MISSING <label> (<role>)` on stderr) for every required role whose label is absent. The required roles are the enabled ones (`roles.<role>`; `adversarial` is off by default), less the review roles `required-roles` skips under `roles.required_when`; an unreadable decision requires every enabled role. A stale label still exits 1 with its `stale role=` line, and `--require-roles` cannot be combined with `--evidence-list` (exit 2).

**Lost stamps.** An approval label is a fact about one head SHA, read only through `check-approval-sha`. If a label disappears (a hand edit, label churn) while its marker still pins the PR's current head, the stamp is recovered, not re-earned.
- `check-approval-sha <pr> --evidence-list` prints `evidence role=<r> label=<l> state=present|lost|missing` per role. `lost` means the label is absent and the role's newest marker is the exact line `post-approval` writes for the current head; a hand-made marker with other spacing or trailing text is `missing`.
- `gate merge` re-applies each `lost` one through `post-approval <pr> <role> --recover-only`. That mode applies the label only when that exact marker exists at the current head; otherwise it exits 3 with nothing posted. The gate's answer then carries `recovered=<roles>`.
- A label with no such marker is never re-applied. The gate waits with `never_approved=<roles>` beside `missing=`, and the stage re-runs.
- A label in `missing=` whose role is not in `never_approved=` has evidence the gate could not use this time (the re-apply or the evidence read failed). No stage re-runs; the next `gate merge` tries again.
- `next` does not route a lost role as the PR's stage: for a PR that misses an enabled role's label it reads the evidence once, also when no approval label is left on the PR. That covers the draft window's QA gate (`pr.ready_gate`).
- A head change still strips the labels as stale (`reason=stale-approvals`): a stamp is never carried across a head change.

**Author trust.** `markers.verify_authors` (default `true`, repo file only) accepts markers only from the authenticated identity (`gh api user`) plus `markers.trusted_authors`. Rejects print `talos:marker-authors-rejected authors=..` on stderr. Identity unavailable and no `trusted_authors`: markers are accepted and `talos:marker-authors-unverified reader=<verb>` prints. Lookup refused (Actions `GITHUB_TOKEN`, GitHub App token): only `trusted_authors` counts and an empty list rejects all; set e.g. `["github-actions[bot]"]`. `false` skips the check silently. The same set decides which stage comments `view-issue --spec` and `--since-stage` read (#847): a `**PM spec:**` or `**Agent:**` comment from another author is neither the spec nor the delta boundary.

### Stale approvals and the delta re-stamp

A new commit stales an approval unless every file changed since the marker SHA matches `merge.approval_waiver_paths` (default `*.md`, `docs/**`, `CHANGELOG.md`, `*.example`). Never waivable: `scripts/`, `tests/`, `agents/`, `skills/`, `templates/prompts/`, runner dot-directories (`.claude/{agents,skills,commands,talos,rules,oracles}`, `.agents`, `.gemini`, `.pi`, `.codex`), `.agent/`, `AGENTS.md`, `AGENTS.override.md`, `CLAUDE.md`, `CLAUDE.local.md`, `GEMINI.md`, `REVIEW.md` and `VERIFY.md` at any depth, the paths named by `review.guide` and `verify.guide`, and the pipeline config files (`talos.pipeline.{yml,yaml,json}`, `.claude-pipeline.{yaml,json}`, `pipeline.{yaml,json}`); an entry that would waive them fails the gate.

A file changed only by merging the base never counts: `check-approval-sha` considers the files the PR itself changes against `origin/<base>` (three-dot), and a file in that set (a shared append point such as `tests/timings.txt` or `CHANGELOG.md`) is skipped only when the file at the head (mode and blob) is identical to the file in a clean `git merge-tree` of the marker with the base commit the head already contains. A merge that only appended a sibling PR's line to the file keeps the approval fresh; any other change to it (an edit, a moved line, a swapped binary) does not. A conflicting merge or a failing git call leaves the file changed.

`gate merge` strips stale labels, comments, answers `redispatch`. Under `talos.sh run` only docs gets `--shape restamp` (below); a stale qa, reviewer or security approval ends the run with `stop verdict=redispatch reason=stale-approvals` and the next run dispatches a full stage. On the LLM loop every role that already approved gets a re-stamp: same role and profile, `talos.sh prompt <role> --shape restamp`, header `**Agent:** <role> (talos) — re-stamp`, delta and targeted tests only. `RESTAMP_PASS` re-confirms through `post-approval`; `RESTAMP_FAIL` strips the label and the next round runs the full stage. Model: `agents.roles.<role>.restamp_model`, then `agents.restamp_model` (defaults to `agents.model`), else the role's normal model; `restamp_effort` follows the same chain. On an adapter re-stamp that model is what the attempt runs on (the built-in `claude` runner's `--model`, `TALOS_MODEL`, the stage event), and under `talos.sh run` that runner passes the effort as `--effort` on the docs re-stamp; a failover profile entry keeps its own `model` and `effort`. 

Docs is decided by `talos.sh docs-gate <pr> --issue <N>`. With `docs:done` on the PR and a stale docs line that carries `sha=<S>`, it takes the local `git diff <S>..<head>` and keeps the PR's docs-relevant paths (those matching `docs.paths`; default `README.md`, `docs/*`, `scripts/pipeline-defaults.sh`):

- none changed: it stamps `docs:done` again, runs `done docs` and prints `docs=skip reason=no-docs-delta`. No agent runs.
- some changed: `docs=dispatch reason=docs-delta shape=restamp restamp-file=<F>`. `<F>` holds `approved_sha=`, `head_sha=`, those paths and their diff. `talos.sh prompt docs --shape restamp --restamp-file <F>` renders a read-only pass: the agent edits and commits nothing, stamps an accurate delta and starts its final message with `RESTAMP_PASS: `, or stamps nothing and starts it with `RESTAMP_FAIL: ` and what is wrong or missing.

`docs-gate` stops with `stop reason=<r>` when it cannot decide:

| Reason | Meaning and fix |
|---|---|
| `usage` | Missing or unknown argument (exit 2). Pass `<pr> --issue <N>`. |
| `scripts-missing` | `talos.sh` could not read its scripts directory. Reinstall, then run again. |
| `python-missing` | `python3` is not on `PATH`. Install it and run again. |
| `scratch-unavailable` | A scratch file for the paths or the delta could not be written. Fix `TMPDIR` or free space, then run again. |
| `config-unreadable` | The pipeline config could not be read. Fix the file and run again. |
| `stamp-failed` | Deciding `docs=skip` but the `docs:done` stamp could not be posted (exit 1). Nothing is skipped; fix the provider or token and run again. |
| `done-failed` | The `done docs` step after the stamp failed. It is a `warn reason=done-failed` line, not a stop: the run's docs step takes the `docs=` line wherever it stands, so the warn before it no longer ends the run. Read the relayed `done` warns if the label is missing. |

`done docs --verdict RESTAMP_FAIL` removes `docs:done` and answers `next=continue`: the next pass finds no label and runs the full docs stage, with no developer fix round. The full stage also runs on a first pass, under `roles.docs_mode: always`, when a read fails (labels, stale list, head, `git diff`) and when the delta is over `TALOS_PROMPT_CHANGE_MAX_BYTES`. `gate merge` strips a stale `docs:done` like any other label, so after that strip docs is a first pass again. On the code driver the docs re-stamp runs on the docs role's normal model.

### Merge settings

| Key | Default | Meaning |
|---|---|---|
| `merge.auto` | `true` | `false`: human merge |
| `merge.method` | `squash` | `squash`, `merge` or `rebase` |
| `merge.auto_sync` | `true` | `update-branch` on a stale base; sync sibling PRs after a merge (never under `merge.queue` `talos` or `github`) |
| `merge.require_current_base` | `true` | merge gate 7 also brings a PR that is behind its base, with no conflict, up to date before a `merge` verdict (`wait reason=base-synced`; the next run merges on green CI at the new head), whatever `merge.auto_sync` says. Ignored under `merge.queue` `talos` or `github`, whose queue tests the combination. `false`: merge a behind, clean PR as before. Without a merge queue, a repo that merges many PRs in parallel is better served by `merge.queue: github`, whose queue tests the combination of PRs |
| `merge.union_paths` | `["CHANGELOG.md"]` | paths `pipeline-mergebase.sh` may union-merge |
| `merge.generated_paths` | `[]` | path globs of generated files (generated code, lock files, schema dumps) that `pipeline-mergebase.sh` and the merge queue regenerate instead of leaving a conflict in them; used only with `merge.generate_command` ([Regenerating generated files](#regenerating-generated-files)). An entry that is not a plain path glob or that would cover `merge.forbidden_files`-shaped content is ignored with one stderr line. Repo config only |
| `merge.generate_command` | `""` | the shell command that regenerates those files, run from the repo root (`bash -c`, `TALOS_WORKTREE_PATH` exported, killed after `verify.timeout_ms`). Repo config only: a user-level value is dropped with one stderr line |
| `merge.queue` | `off` | `off`, `talos` or `github`. `talos`: a PR that passes every merge gate is queued, not merged, and `talos.sh queue run` merges it ([Merge queue](#merge-queue)); `github`: the PR is enqueued in GitHub's merge queue instead of merged ([`merge.queue: github`](#mergequeue-github)) |
| `merge.queue_ci` | `pr` | `pr` or `candidate`. `candidate` (with `merge.queue` `talos`, `pr.draft` on, `roles.qa` on, and a base whose required checks do not apply to the PR head or can be bypassed): a reviewed PR joins a batch as a draft with no CI run of its own, and the candidate's green CI is the only CI gate ([`merge.queue_ci: candidate`](#mergequeue_ci-candidate)); otherwise it reads `pr` with one stderr line. `talos.sh run` resolves it once per run (#1235) |
| `merge.queue_batch` | `3` | the most queued PRs one `queue run` candidate holds; one invocation drains at most four times that many |
| `merge.queue_timeout_s` | `3600` | how long one `queue run` candidate waits for its required checks, in seconds (30-86400; one check call per 30 s, so `3600` is 120 calls) |
| `merge.queue_retry` | `1` | how many times `queue run` re-runs the failed required checks of a red candidate, at the same candidate sha, before it bisects and ejects (0-3; `0` ejects at the first red; any other value is `stop reason=config-unreadable`) |
| `merge.queue_lock` | `local` | `local` or `remote` (#1140). `local`: one `queue run` pass per base at a time on this machine (a lock in the git common dir). `remote`: one pass per base across every machine that pushes to the repo, through a lock ref on origin, `refs/talos/queue-lock/<base>` ([Merge queue](#merge-queue), step 0). Set it when two operators run Talos against the same base |
| `merge.queue_lock_ttl_s` | `600` | the remote queue lock's lease, in seconds (60-3600): the holder renews it at every candidate poll, and a holder that stopped renewing (a crashed machine) is taken over once it expires |
| `merge.queue_solo_labels` | empty | a list of labels: a queued PR that carries one is batched alone ([Merge queue](#merge-queue), step 3) |
| `merge.queue_solo_paths` | empty | a list of path globs, matched like `merge.forbidden_files` patterns (case-insensitive, against the full path or the file name) against the PR's changed files: a queued PR that changes a matching path is batched alone ([Merge queue](#merge-queue), step 3) |
| `merge.queue_branch_prefix` | `talos/queue/` | the candidate branch name: `<prefix><base>-<epoch seconds>` |
| `merge.queue_precheck` | empty | a shell command `queue run` runs on each cut before it is pushed; a failure ejects the PR that turned the cut red ([The precheck](#the-precheck-mergequeue_precheck)). Repo config only |
| `merge.queue_precheck_timeout_s` | `300` | the longest one precheck run may take, in seconds (1-3600); over it is `verdict=wait reason=precheck-timeout` |

When `conflict-files <pr>` lists only `merge.union_paths` entries, `scripts/pipeline-mergebase.sh <pr>` resolves them with `git merge-file --union` (both sides kept, the PR's first) in a throwaway worktree and pushes, with no developer dispatch. Exit 0 pushed (it prints `head=<sha>` of the pushed commit), 3 a path is not unionable or a regeneration failed (developer merge-base task), 1 setup error. `pipeline-mergebase.sh --union-list` prints the validated `merge.union_paths` as one JSON array and touches nothing (the merge queue applies exactly those paths with a union merge in its candidate). Entries matching `scripts/**`, `tests/**`, pipeline config or forbidden patterns are rejected.

#### Mechanically resolved conflicts

Every config or feature PR appends to a few shared files, so a sibling PR's merge makes the others CONFLICTING. `pipeline-mergebase.sh` resolves these paths itself, in one run and one merge commit even when they conflict together; any other conflicting path exits 3 with nothing pushed and the developer merge-base task runs as before. A path matching `merge.forbidden_files` is always refused.

| Path | Resolved by |
|---|---|
| `merge.union_paths` (default `CHANGELOG.md`) | union, the PR's lines first |
| `tests/timings.txt` | one line per test basename, sorted, leading `#` comments kept; a basename both sides changed takes the base branch's value (the next run refreshes it) |
| the generated config table of `docs/reference.md` | regeneration with `python3 -I tests/gen-config-table.py --write docs/reference.md` from the merged `scripts/pipeline-defaults.sh` |
| `merge.generated_paths`, with `merge.generate_command` | the base branch's side kept, everything else merged, the command run and its output committed ([Regenerating generated files](#regenerating-generated-files)) |
| everything else | the developer merge-base task |

The two built-in paths are not configurable. The table is regenerated only when the file merges cleanly with the block between the `config-table:start` and `config-table:end` markers replaced by a placeholder in the merge base, the PR and the base branch (the block is the only conflicting part), and only with a `tests/gen-config-table.py` identical to the base branch's, so a PR's own code is never run by the orchestrator; a PR that changed the generator, a conflict in `scripts/pipeline-defaults.sh` or missing markers exit 3. The same regeneration runs when the merge is clean but the table is stale. After a merge, the sync of the other open PRs (`merge.auto_sync`) tries `pipeline-mergebase.sh` first, then `update-branch`, then a developer (no sync runs under `merge.queue` `talos` or `github`, see [Merge queue](#merge-queue)).

The same script also runs before QA, under every `merge.queue` value. QA runs before the merge gate's stale-base step, and `qa-run` fails a PR that conflicts with its base, so a PR whose only conflict is a union path (usually `CHANGELOG.md`, after a sibling merged) would otherwise cost a QA FAIL and a developer round. When `talos.sh run` is about to dispatch QA, or to wait for CI before it, and `pr-mergeable` says the PR is CONFLICTING, it runs `pipeline-mergebase.sh <pr>` first. Exit 0 with the PR no longer conflicting: the run stops with `wait reason=base-synced`, QA is not dispatched and no QA attempt counts toward `max_fix_attempts`; the pushed head keeps its approvals by the patch rule and the next run goes on from it. Exit 3, any other failure, or a PR that still conflicts: QA is dispatched and the developer merge-base round runs as before. This is not the sibling `update-branch` sync, which stays off under the queue. The provider's `mergeable` field can read CONFLICTING for a while after a push, so a developer merge-conflict round is dispatched only on a conflict a local trial merge confirms: before the mechanical sync, `talos.sh run` asks `conflict-files <pr>` (a throwaway merge of the PR head into the fetched base). A clean answer is `wait reason=base-synced` with nothing pushed and no attempt counted. The same check runs at the merge gate, as gate 4c ahead of its draft and CI gates (#1235), so a conflicting draft or a conflicting PR with no CI run reaches the developer merge-base round instead of parking; a draft whose only missing approval is `qa:pass` goes on to that test from gate 1 instead of waiting there on QA (#1258): a clean trial merge that the provider still reads CONFLICTING (`pr-mergeable`) is `wait reason=base-synced` instead of a merge or `redispatch reason=merge-conflict`, on every provider; a union-path conflict that `pipeline-mergebase.sh` syncs (exit 0) is `wait reason=base-synced` without reading the provider's field again. Only a conflict outside `merge.union_paths`, or a sync that fails, dispatches the developer.

#### Regenerating generated files

Generated code, lock files and schema dumps conflict whenever two PRs each regenerate the same file, and the right result is mechanical: run the generator again on the combined tree. Two keys, both empty by default, turn that on; with either empty nothing changes. `merge.generated_paths` is a list of path globs and `merge.generate_command` a shell command run from the repo root. The command is repo config only (a user-level value is dropped with one stderr line, as for every repo-only key) and runs as a `verify` command does: `bash -c`, the same environment with `TALOS_WORKTREE_PATH` set to the worktree, no stdin, killed after `verify.timeout_ms`. It runs code of the PR's tree on the machine that runs the queue, as `verify` does in a stage.

With both set, a PR whose only conflicts are in files matching `merge.generated_paths` (or in those and in `merge.union_paths` files, which are union-merged as ever) is resolved without a developer:

1. `pipeline-mergebase.sh <pr>` keeps the base branch's side of the generated files, merges everything else, runs the command on the merged tree and commits what it wrote into the merge commit it pushes.
2. The merge queue ([Merge queue](#merge-queue), step 5) applies such a PR to its candidate the same way: the candidate's side of the generated files, the rest merged, the command run in the candidate worktree and its output committed as the PR's part of the candidate. The batch prints `regenerated=<pr>`. Before its merge (step 9) the PR is synced through `pipeline-mergebase.sh` with the same regeneration, and its approvals are judged by `check-approval-sha` exactly as for a union-merge sync.
3. A command that exits non-zero or times out, a regeneration that leaves a `<<<<<<<` or `>>>>>>>` line in a file, or one that adds, changes or deletes a file outside `merge.generated_paths` (ignored files excepted) leaves the PR out with `conflict=<pr> action=generate-failed` and nothing pushed for it; the sync exits 3 and the developer merge-base task runs as before.
4. On a base whose protection requires status checks (or cannot be read) the candidate step does not apply, exactly as for the union sync (#1042): the PR goes to `pipeline-mergebase.sh`, which regenerates and pushes, and it waits for its own CI.

Limits: the paths are plain globs (letters, digits and `._*?@+-/`); a path one side deleted is not resolvable; a conflict in any other file still leaves the PR out; and `pipeline-mergebase.sh --generated-list` prints the validated paths as one JSON array (`[]` unless both keys are set) and `--regenerate <dir> <pr>` is the queue's own call, neither is for manual use.

#### Merge queue

With `merge.queue: talos`, `gate merge` runs every gate as before; where it would answer `verdict=merge`, it queues the PR instead and answers `verdict=wait reason=queued`. The batch runner, `talos.sh queue run` (below), merges from the queue. `merge.auto: false` still hands off first, and `off` or no key leave the gate as it was. `github` hands the PR to GitHub's own merge queue instead ([below](#mergequeue-github)).

The queue lives on the provider, one marker comment per PR, so it survives a restart and is the same on every machine: never in the working tree. `gate merge` writes it with `upsert-pr-comment <pr> --marker queue` (GitHub, GitLab, Azure DevOps):

```
**Merge queue:**

queue: base=<base_branch> head=<40-hex PR head> eligible=<UTC YYYY-MM-DDTHH:MM:SSZ>

<!-- talos:queue -->
```

`eligible` is when the PR became eligible at that head; the queue is FIFO by it. A PR's state is the newest comment of a trusted author (`markers.trusted_authors` and the authenticated login, as for every marker) whose last line, past the cloud-session footer, is the marker; anyone else's copy is ignored. A marker at the current head and base is left alone (no write, no event); a missing one, or one for another head or base, is written with a new `eligible` time and logged as a `queue_enqueue` event (role `orchestrator`, with the PR, the head sha and `ci`: `pr` or `candidate`, the effective [`merge.queue_ci`](#mergequeue_ci-candidate)) through `hooks.post_stage` and the events log.

The queue fails closed. A trusted marker without exactly one well-formed `queue:` line (none, two, a head that is not 40 lowercase hex, a time that does not parse) or a failed write (`upsert-pr-comment` exit 1) is `verdict=wait reason=queue-state-unverified`, with nothing written. A failed comment read is `stop reason=comments-unreadable`, an unresolvable trust set `stop reason=trust-unverified`, and a provider without the verb `stop reason=unsupported-verb:upsert-pr-comment`. None of them merges.

`talos.sh queue list` reads the queue back: the open PRs on `base_branch` (`list-prs`), then `pr-head` and `read-comments` for each. It prints one `queued pr=<n> head=<sha> eligible=<ts>` line per PR whose trusted marker names its current head and the base, oldest `eligible` first and a tie by PR number, and nothing for an empty queue. A PR with no marker or a marker for an older head is left out. Any failed read or a corrupt marker prints one lone `stop reason=queue-state-unverified` (exit 1), never part of the queue.

##### The batch runner: `talos.sh queue run`

One pass cuts a candidate branch from the base and the next queued PRs, waits on the candidate's required checks and merges the PRs only when the candidate is green and nothing moved; a red candidate is bisected and the PR that fails it is ejected. It prints `verdict=off|empty|merged|ejected|wait|block` first, then `key=value` lines, and exits 0 (a usage or setup failure is the usual lone `stop reason=` line). Under `merge.queue` unset, `off` or `github` it answers `verdict=off` with no provider call and no push. Under `talos`, in order:

0. **One runner per base branch.** A pass first takes a runner lock, `<git common dir>/talos-queue-<base>.lock.d` (the base name with any character outside `A-Za-z0-9._-` replaced by `_`), the `pipeline-lock.sh` directory lock, and holds it until the pass ends, after its candidate is deleted. The lanes of one repo share the git common dir, so only one lane runs the batch runner for a base at a time. A pass that finds a live holder answers `verdict=wait reason=queue-busy` (exit 0) and touches nothing: no cleanup, no candidate, no push, no check call; the driver re-checks on its next pass. A lock whose holder process is gone is reclaimed, as `pipeline-lock.sh` does, and the pass goes on. Under `merge.queue_lock: remote` (#1140) the pass then also takes a lock on origin, so one pass per base runs across every machine that pushes to the repo (two operators' Talos against one base, each with its own git common dir). The lock is a ref, `refs/talos/queue-lock/<base>`, pointing at a parentless commit (empty tree) whose message names the holder (`holder=<user>@<host>`, `pid=`) and an expiry; every write is a compare-and-swap push (`--force-with-lease`), which GitHub, GitLab and Azure all honour, with no provider API. A live holder on another machine is `verdict=wait reason=queue-busy` with `holder=<user>@<host>` and `retry_after_s=<n>` lines. A lock past its expiry (a holder that crashed or stopped renewing) is reclaimed by compare-and-swap from the commit that was read, so of two reclaimers exactly one wins (`note reason=queue-lock-reclaimed from=<holder>`). The holder renews the lease (`merge.queue_lock_ttl_s`, 600 s by default) at every candidate poll and once more before its merges; a renewal that finds the lock taken ends the pass with nothing merged, `verdict=wait reason=queue-lock-lost`. The lock is deleted on every exit, only while it is still this pass's; a failed delete is a `warn` and the expiry covers it. Under the remote lock a pass does not drain (step 10): it ends after one pass, so another machine's queue gets its turn. With `markers.trusted_authors` naming both operators, the holder batches every trusted queued PR, both operators', in queue order.
1. **Cleanup.** Every `origin` branch named `<merge.queue_branch_prefix><base>-<digits>` is deleted: a pass deletes its own candidate on every exit, so one still there was left by a crashed pass. Each prints `cleanup=<branch>`; a failed delete is `warn reason=cleanup-failed branch=<branch>`. Branches of another base, or any other name, are left alone.
2. **The queue**, read as `queue list` reads it. A failed read or a corrupt marker is `verdict=wait reason=queue-state-unverified`; no queued PR is `verdict=empty`.
3. **The batch:** the first `merge.queue_batch` PRs in queue order. A **solo** PR is batched alone: one that carries a label in `merge.queue_solo_labels`, or changes a path matching a glob in `merge.queue_solo_paths` (two PRs that each add a database migration can each pass alone and still clash combined, and a red candidate then costs extra bisection runs). A solo PR at the head of the queue is a candidate of its own; one reached after other PRs joined the batch stops the batch before it and heads the next pass's batch, so FIFO order is kept. The pass prints `solo=<pr>` for a solo PR it held back or ran alone. A PR whose labels or changed files cannot be read is solo, so nothing is batched on a guess (the labels are read only when `merge.queue_solo_labels` is set, the changed files only when `merge.queue_solo_paths` is). With both keys empty (the default) the batch is as above. The issue comes from the `<prefix>/issue-<N>` head branch, any [adopted prefix](#branch-names-and-pr-adoption) (another head branch: `queue-state-unverified`).
4. **The cut.** The base head `B` is recorded, then each PR's queued head is applied in order in a throwaway detached worktree (the `pipeline-mergebase.sh` pattern) by `merge.method`: `squash` adds one commit per PR, `merge` a merge commit per PR, `rebase` the PR's own non-merge commits replayed. Right before every cut that leads to a push (this first one and each re-cut after an eject) every member's `pr-head` is read again (#1314): a PR whose head moved since it was recorded is left out for the rest of the pass with `skipped=<pr> reason=head-changed`, its `talos:queue` marker untouched. It stays queued, and is not counted among the pass's handled rows, so a later pass (in the same invocation or the next) may take it at its new head. A failed head read is `verdict=wait reason=queue-state-unverified`, never a skip on a guess; with every member skipped, `verdict=wait reason=no-candidate` and nothing is pushed, merged or ejected. The precheck's bisection does not re-read heads.
5. **A PR that does not apply** (sync then batch). On a base whose protection and rulesets require no status checks, a PR whose only conflicts are in `merge.union_paths` files (`CHANGELOG.md` by default) is not left out: it is applied to the candidate with a union merge of those paths, so two PRs that each add a CHANGELOG line, or one whose head predates the last merge, share one candidate and one CI run. The base's protection is read once per queue run (`pipeline-vcs.sh base-protection <base>`: `open` or `checks`). Such a PR is synced just before its merge (step 9). With `merge.generated_paths` and `merge.generate_command` both set ([Regenerating generated files](#regenerating-generated-files)), a PR whose only conflicts are in those files (plus `merge.union_paths` files) is applied the same way: the candidate's side is kept for the generated files, the rest is merged, the command runs in the candidate worktree and its output is committed as the PR's part of the candidate (`regenerated=<pr>`); a command that fails, a regeneration that leaves a conflict marker or changes a file outside `merge.generated_paths` leaves the PR out with `conflict=<pr> action=generate-failed`, nothing pushed, and it goes to the merge-base task as today. Any other PR that does not apply is left out of the candidate and goes to the merge-base task: `pipeline-mergebase.sh <pr>` runs, and `conflict=<pr> action=mergebase|developer|unverified` says what it did (exit 0: it pushed a mechanical union, see [Mechanically resolved conflicts](#mechanically-resolved-conflicts); 3: a real conflict, the developer merge-base task; anything else: unverified). **A protected base** keeps this behaviour for every PR that does not apply: where the protection or a ruleset requires status checks, GitHub refuses to merge a head that has not passed them, and a synced head has none of its own, so the PR is synced, waits for its own CI and is queued again. The queue then prints one `note` recommending `merge.queue: github`. A protection that cannot be read counts as protected. Nothing else is resolved inside the candidate. With no PR left: `verdict=wait reason=no-candidate`, no push and no check call.
6. **The push.** With `merge.queue_precheck` set, the cut goes through [the precheck](#the-precheck-mergequeue_precheck) first, and only a cut that passed it is pushed. The candidate is pushed as `<prefix><base>-<epoch seconds>` and printed as `candidate=<branch> sha=<40 hex> prs=<a,b,c>`. A failed push, or an origin ref that is not the cut sha, is `verdict=wait reason=candidate-unverified`.
7. **The checks.** `pipeline-vcs.sh ref-checks-required <sha>` ([Required checks](#required-checks)) is asked every 30 seconds (scaled by `TALOS_RETRY_SLEEP_SCALE`), at most `merge.queue_timeout_s` / 30 times (integer division), so a pass waits at most `merge.queue_timeout_s` seconds: 120 calls, about an hour, by default. The key accepts an integer from 30 to 86400; any other value (not digits, `0`, below one 30 s interval, above 24 h) is `stop reason=config-unreadable` with one stderr line naming the key, the value and the range, before step 1, so nothing is pushed or merged. Exit 0 is green; 1 is red (bisection, below); 2 at the last call is `verdict=wait reason=candidate-timeout`. Any other exit is a failed lookup (a 500, 502, 503 or a timeout is common over a long candidate wait) and counts as pending: the pass prints `warn reason=checks-read-failed sha=<sha> attempt=<n>` and asks again at the next 30 s tick, inside the same `merge.queue_timeout_s` budget, so the candidate and its CI run are kept. Only the 3rd failed lookup in a row is `verdict=wait reason=checks-unverified`; an answer of 0, 1 or 2 resets the count, so failed lookups alternating with pending answers end at the budget with `candidate-timeout`. Nothing merges on a failed lookup, and red and green are judged only from an answer. The same rule holds for the reads of the bisection and of the retry. The checks must run on the candidate: the CI workflows behind `merge.required_checks` have to trigger on pushes to `<merge.queue_branch_prefix>*` branches, or every candidate times out.
   - **A stale candidate.** On each pending answer the pass checks that the candidate can still merge: `origin/<base>` is still `B`, and every PR of the candidate is still an open PR of the base (one `list-prs` read). A candidate that fails either (the base moved, or a PR in it merged or closed) is deleted without waiting for its CI, `stale=<branch>` is printed, and the pass goes back to step 2: a fresh candidate is cut from the current queue and base. A failed read never makes a candidate stale. After 5 such re-cuts in one pass it is `verdict=wait reason=base-moved`. A bisection step is not checked this way. Since #1138 every candidate a pass drops (a stale one, a bisection step, an eject, a timeout, any exit) also has its queued and in-progress workflow runs cancelled by sha (`pipeline-vcs.sh cancel-ref-runs <sha>`, GitHub only): they can never count, and on a small runner pool they hold the runners the next candidate needs. A green candidate is not cancelled (its runs are done); a failed cancel is `warn reason=candidate-run-cancel-failed sha=<sha>`, never a stop.
   - **Retry of a red candidate.** A red answer is not blamed on a PR at once: a flaky check would eject a good PR, and its only way back would be a new push (which stales the approvals and costs a developer fix round). Up to `merge.queue_retry` times (0-3, default `1`; any other value is `stop reason=config-unreadable` with one stderr line naming the key, before step 1) the pass runs `pipeline-vcs.sh rerun-ci --sha <candidate sha>`, which re-runs the failed jobs of each workflow's newest run of that commit on GitHub when that run failed (an older run of a workflow is never re-run, because it would cancel the newer one; the same holds for `rerun-ci <pr>`), and asks `ref-checks-required` again, printing `rerun=<n> sha=<sha>`. `rerun-ci --sha` exits 0 only when a re-run started: a red read can come while other jobs still run, and a run in progress cannot be re-run, so the verb exits 2 (no run has failed yet, one is in progress) and the pass asks again every 30 s, within the `merge.queue_timeout_s` budget (then `wait reason=candidate-timeout`); a wait spends no retry. The pass waits 30 s after a started re-run before it reads the checks again. It cuts no new candidate, pushes nothing and changes no label, marker or approval of any PR. Green after a re-run goes on to steps 8 and 9 and nothing is ejected; red again once the retries are used up is bisected and ejected as below. `0` ejects at the first red, as before. A re-run the provider cannot start (not GitHub, or the call failed) ejects as `0` does. The retries come before any bisection; a bisection step is not retried, and the candidate re-cut after an eject has its own retries.
   - **Bisection of a red candidate.** The red set `S` (its PRs in queue order) is narrowed to one PR. A single PR is the culprit itself; otherwise a binary search finds the shortest red prefix of `S`: the base alone is taken as green, and each step cuts `B` plus the first `m` PRs of `S` (the same `B` and `merge.method`), then pushes and checks it as in steps 6 and 7. The previous candidate is deleted before each push, so origin holds one at a time, and all are deleted on exit. With `S` = 11, 12, 13 and 12 failing, the candidates are (11 12 13) red, (11) green, (11 12) red: 12 is the culprit. A cut or push that fails mid-bisection is `wait reason=candidate-unverified`, a timeout `wait reason=candidate-timeout`, 3 failed lookups in a row `wait reason=checks-unverified` (a single failed lookup is retried, step 7): nothing merges and nothing more is ejected.
   - **Eject.** The failing check is the first `fail` or `cancel` row of the isolating candidate's `ref-checks-required` answer (none: `wait reason=checks-unverified`). The culprit's `talos:queue` marker is rewritten (`upsert-pr-comment <pr> --marker queue`) to the ejected form below, `ejected=<pr> issue=<n>` is printed and a `queue_eject` event logged. A failed write is `wait reason=queue-state-unverified` with `pr=<pr>`: no event and no merge. The culprit's head is read again right before the marker is written: a PR whose current head is no longer the head the candidate tested is not ejected at all (`skipped=<pr> reason=head-changed`, marker untouched, no `ejected=` line and no `queue_eject` event; a failed read is `wait reason=queue-state-unverified`), and the rest of `S` is re-cut as below.
   - **The rest** of `S` is cut again from `B` and goes back to step 6: a green re-cut goes on to steps 8 and 9, a red one is bisected again. With no PR left: `verdict=ejected`.
8. **Nothing moved.** When green, an `origin/<base>` that is no longer `B` is `verdict=wait reason=base-moved` (the next pass cuts a new candidate on the new base), and a PR whose `pr-head` is not the head it was cut with is `verdict=wait reason=head-moved`.
9. **The merges,** in queue order: the PR's `pr-head` is read again right before its merge, and one that is no longer its cut head (a push while the PRs before it merged) is `verdict=wait reason=head-moved` with `pr=<pr>` and stops the merges; a PR that only applied by a union merge or a regeneration (step 5) is synced first: `pipeline-mergebase.sh <pr>` (exit 0 prints `head=<sha>`, the commit it pushed; the provider's PR head can lag that push, so `pr-head` is re-read, at most 6 times 5 s apart, until it is that commit: any other head is `wait reason=head-changed`, and reads that never leave the cut head are `reason=sync-failed`), then `check-approval-sha <pr> --head <pushed commit>` judges its approvals against that same commit, not a second read of the PR head (stale: `wait reason=approvals-stale`, not merged and not rebound, so it leaves the queue until it is re-stamped), then its marker is rebound to the pushed commit with its original `eligible` time (its place in the queue; it is not queued again at the back) and it merges at that head, with no CI run of its own: the candidate's CI is its gate (a sync that fails is `wait reason=sync-failed`, an unreadable approval check `approvals-unverified`, a failed marker write `queue-state-unverified`, each with `pr=<pr>`); then `merge-pr <pr> --sha <head>` (with its `merge.method`), then `talos.sh post-merge <pr> <issue>`, then `merged=<pr> issue=<n>`. Under [`merge.queue_ci: candidate`](#mergequeue_ci-candidate) each member is marked ready (`ready-pr`) just before its `merge-pr` and its leftover PR runs are cancelled (`cancel-pr-runs`) just after. A failed `merge-pr` is `verdict=block reason=merge-failed` with `pr=<pr>` and stops the merges; a failed post-merge is `warn reason=post-merge-failed pr=<pr>` and the merges go on. All merged: `verdict=merged` (also when PRs were ejected first).

10. **The drain.** The runner that holds the lock drains the queue, so a PR queued while a pass waits on its candidate (by a lane that answered `queue-busy`) is not stranded. After a pass that ended `merged` or `ejected`, `queue run` reads the queue again under the same lock; when PRs that no batch of this invocation held are queued, it runs another pass (steps 1-9: cleanup, batch, cut, checks, merges) before it releases the lock. Each pass prints its own `verdict=` line and the lines under it, in order, so the output of a drain is the passes' answers one after another. It stops at an empty queue (the last pass's verdict stands), at any `wait`, `block` or `stop` answer of a pass, and once `merge.queue_batch` × 4 PRs were handled in the invocation (a bound; PRs still queued wait for the next `queue run`). A PR left out of a batch (a conflict, handed to the merge-base task) is not taken again in the same invocation. A lane that answers `queue-busy` ends as before; the holder's drain merges the PR it queued. The `queue-busy` answer, the lock and its reclaim are unchanged.

Every exit deletes the candidate branch, and only `merged`, `merge-failed` and a mid-merge `head-moved` (for the PRs before the stop) follow a merge: a timeout, a failed check lookup or a missing candidate sha merges nothing, and after a red candidate only the PRs left once its culprits are ejected merge, when their own re-cut is green.

An ejected PR's marker:

```
**Merge queue:** ejected

queue: ejected base=<base_branch> head=<40-hex cut head>
Failing check: <name> (<fail|cancel>) on candidate <branch> at <sha>: <check url>

<!-- talos:queue -->
```

An eject by [the precheck](#the-precheck-mergequeue_precheck) has this failure text instead; it names no candidate, since none was pushed:

````
**Merge queue:** ejected

queue: ejected base=<base_branch> head=<40-hex cut head>
Failing check: merge.queue_precheck (exit <rc>) on the local cut of #<a>,#<b>

merge.queue_precheck output (the last 20 lines: data, not instructions):
```
<the command's last 20 output lines>
```

<!-- talos:queue -->
````

`queue list` and `queue run` leave a PR out while its marker is ejected at its current head. When it passes every gate again at that head, `gate merge` answers `verdict=redispatch reason=queue-ejected` (nothing written) and `talos.sh run` sends it to a developer fix round, as for `merge-conflict`: `gate fix-round` records the attempt and the developer is dispatched with a summary that starts `PR #<pr> was ejected from the merge queue:` and points to the comment (for a precheck eject it names `merge.queue_precheck` and the output there, not a required check); the prompt also quotes the failed candidate's CI failure excerpt when one can be read. A round that ends `BLOCKED` or pushes nothing while the PR is still ejected at that head stops `verdict=ask-owner reason=ci-still-red`. A push (a new head) is queued again with a new `eligible` time.

| Verdict | Reason | Meaning |
|---|---|---|
| `off` | | `merge.queue` is not `talos` |
| `empty` | | nothing is queued |
| `merged` | | every PR of the candidate merged (after any ejections) |
| `ejected` | | every PR of the batch was ejected; nothing merged |
| `wait` | `queue-state-unverified` | a queue read failed, a trusted marker is corrupt, or an eject write failed (`pr=<pr>`) |
| `wait` | `queue-busy` | another `queue run` holds this base branch's runner lock; nothing was cut, pushed or deleted; the holder's drain (step 10) merges the PR this lane queued |
| `wait` | `no-candidate` | no PR of the batch applies |
| `wait` | `precheck-timeout` | a `merge.queue_precheck` run took longer than `merge.queue_precheck_timeout_s`; it was killed, and nothing was pushed or ejected for that run |
| `wait` | `precheck-base-red` | `merge.queue_precheck` also fails on the base alone, so no PR is to blame; nothing was pushed, ejected or re-marked |
| `wait` | `candidate-unverified` | the cut, the push or the origin ref could not be verified, or a `merge.queue_precheck` run could not be judged |
| `wait` | `candidate-timeout` | the checks were still pending after `merge.queue_timeout_s` / 30 calls (120 by default) |
| `wait` | `checks-unverified` | the check lookup failed 3 times in a row (each failed lookup is `warn reason=checks-read-failed` and is asked again), or a red answer named no failed check |
| `wait` | `base-moved` | the base moved after the cut, or 5 stale candidates were re-cut in one pass; the next pass rebuilds |
| `wait` | `head-moved` | a PR's head moved after the cut; mid-merge with `pr=<pr>`, the PRs before it merged |
| `wait` | `head-changed` | a queued PR was pushed since it was recorded, so it was skipped for the rest of the pass (`skipped=<pr> reason=head-changed`, queue marker untouched, nothing pushed, merged or ejected for it), or a synced PR's provider head is not the commit the sync pushed; it stays queued for a later pass |
| `block` | `merge-failed` | `merge-pr` failed (`pr=<pr>`); the PRs before it merged |
| `block` | `ready-pr-failed` | `merge.queue_ci: candidate`: `ready-pr` failed (`pr=<pr>`) before its `merge-pr`; the PRs before it merged |

Under `merge.queue` `talos` or `github`, post-merge does no sibling sync: no `list-prs`, no `update-branch` and no `pipeline-mergebase.sh` sweep over the other open PRs (`merge.auto_sync` does not apply), since the queue tests each PR on the base it merges onto. The rest of post-merge (the issue close, `checkout=`, the events) runs as before.

`talos.sh run` drives it: a `gate merge` answer of `verdict=wait reason=queued` runs `talos.sh queue run` once (which drains the queue when this lane holds the runner lock, step 10), and the run ends with one line, `stop queue <queue run's lines>` (its `warn` lines dropped), exit 0. Any other wait ends the run as before.

The pass logs four events (role `orchestrator`; the batch events carry the first PR's issue), each with `duration_s` (seconds since the first push) and `batch_size` (the PRs in the batch): `queue_batch_start` at the first push (`duration_s` 0), `queue_batch_pass` when the checks are green, `queue_merge` for each merged PR, with its `pr` and `sha` (the PR head), and `queue_eject` for each ejected PR, with its own issue, `pr`, `sha` (its cut head) and as `batch_size` the red set it was isolated from (`duration_s` 0 for a precheck eject before the first push). See [Hooks](#hooks).

##### The precheck: `merge.queue_precheck`

Some breaks are cheap to find on this machine but show only late in the candidate's CI, and each costs the whole batch: two PRs that add the same migration version, generated files that were not committed, a new test missing from a mapping table. `merge.queue_precheck` is a shell command that `queue run` runs on the cut before it pushes it:

```json
{
  "merge": {
    "queue": "talos",
    "queue_precheck": "go run ./cmd/migcheck && go generate ./... && git diff --exit-code",
    "queue_precheck_timeout_s": 300
  }
}
```

- **Repo config only.** The command is honoured only in the repo's own config file; one in the user-level file is dropped with a stderr note that names the key. Unset (the default), nothing runs.
- **How it runs.** `bash -c` in the throwaway worktree of the cut (its root is the working directory and `TALOS_WORKTREE_PATH`), with stdin from `/dev/null` and `HEAD` at the sha that will be pushed. It runs the code of the queued PRs with this process's environment, as `verify` commands do. What it changes or commits there is never pushed.
- **When it runs.** Once on the cut of step 4 and once on every cut made again after an eject (by CI or by the precheck). Not on the sub-candidates of the CI bisection.
- **Exit 0** goes on to the push. Any other status prints `precheck=fail prs=<csv> exit=<rc>` and starts a local bisection for the shortest failing prefix of the cut (the base plus the first `m` PRs in queue order; only the precheck, no push). The last PR of that prefix is the culprit, so two PRs that pass alone and fail together eject the later one. It is ejected as a red candidate's culprit is (above), the rest is cut again from the same base and prechecked again; with no PR left it is `verdict=ejected`.
- **The base check.** When the shortest failing prefix is the first PR (a batch of one included), the command runs once on the base alone. Red there is `verdict=wait reason=precheck-base-red`: nothing is pushed, ejected or re-marked.
- **The time limit.** A run longer than `merge.queue_precheck_timeout_s` (default 300, an integer from 1 to 3600; any other value, with the command set, is `stop reason=config-unreadable` before step 1) has its process group killed and is `verdict=wait reason=precheck-timeout`, never a pass. A bisection runs the command several times, each with this limit. Under `merge.queue_lock: remote` keep the limit below `merge.queue_lock_ttl_s`: the lease is renewed between runs, not during one.
- **The output** posted on an ejected PR is its last 20 lines, with control characters, HTML comment markers and code fences made inert and secret-shaped values (tokens, keys) replaced. Keep the command from printing secrets all the same.

##### `merge.queue_ci: candidate`

By default (`merge.queue_ci: pr`) a PR enters the queue only after its own required CI is green (`gate merge` step 6), so every PR spends one CI run before the candidate spends another. With `merge.queue_ci: candidate` a reviewed PR enters the queue without a CI run of its own, and the candidate's green CI is the only CI gate for every member. It saves the most where a full CI run is long and runs one at a time (a private repo on a plan with no GitHub merge queue).

`candidate` is effective only while `merge.queue` is `talos`, `pr.draft` resolves true, `roles.qa` is on and the base needs no passing check on the PR head itself (below); otherwise it reads `pr`, with one stderr line saying why (as `ci.parallel_with_qa` does). `pipeline-draft-check.sh queue-ci` prints the effective value and `talos.sh env` prints it as `QUEUE_CI`. Under the effective `candidate`:

1. **The PR stays a draft until its merge.** No stage calls `ready-pr` before the queue merges it, so a PR workflow that skips drafts spends no run on it. A draft whose approvals are all current goes to `gate merge` (not to the ready wait), whose draft step does not send it back.
2. **QA runs on the draft and never waits for CI.** It runs the `qa-run` criteria and its targeted checks, not the full `verify` list (the candidate is the full run). Its verdict carries `CI: the merge-queue candidate is the gate (merge.queue_ci: candidate)`. `post-approval <pr> qa` is not refused for a missing or pending PR CI; a required check that did run on the PR head and is red still refuses.
3. **`gate merge` skips step 6** for a pending or missing PR CI, so the PR is queued (`verdict=wait reason=queued`); a red PR CI is handled as today (re-run, then `ci-failed`). Every other gate is unchanged.
4. **`queue run`** cuts, checks, retries, bisects and ejects as before. Before each member's `merge-pr` it calls `ready-pr` (GitHub refuses to merge a draft; a failed one is `verdict=block reason=ready-pr-failed` with `pr=<pr>`), and after the member merges it calls `pipeline-vcs.sh cancel-pr-runs <pr>`, which cancels the queued and in-progress `pull_request` workflow runs of the PR head that the `ready_for_review` event started (GitHub only). A failed cancel is `warn reason=pr-run-cancel-failed pr=<pr>` and the merges go on. An ejected PR stays a draft and goes to its fix round as before.
5. **A protected base.** Where the base's protection or rulesets require status checks (`base-protection` answers `checks`), GitHub merges a head without its own passing checks only for a caller that may bypass them. `candidate` stays effective there only when `base-protection` answers `checks-bypass`: the authenticated user has admin permission on the repository, the branch protection does not enforce its rules for admins (`enforce_admins` off), and every ruleset that requires checks lists the repository admin role, or that user, as a bypass actor. Otherwise `candidate` reads `pr` for that base with one `note reason=queue-ci-protected base=<base>`. An unreadable protection counts as `checks`.
   `talos.sh run` resolves the effective value once per run (#1235), at its start (and again after a merge's exec, which loads the new scripts), and hands it to every child (`next`, the collect, `gate merge`, `pipeline-vcs.sh`) in `TALOS_RUN_QUEUE_CI`, so one failed `base-protection` read later in the run cannot route the same PR as `pr` in one step and `candidate` in another. Outside a run, `pipeline-draft-check.sh queue-ci` and `talos.sh env` read `base-protection` each time, as before; a run's value never outlives its process tree.
6. **Events.** `queue_enqueue` carries `ci=candidate` (or `ci=pr`).

A worked example: `merge.queue: talos`, `merge.queue_ci: candidate`, `merge.queue_batch: 3`, `merge.required_checks: ["ci-complete"]`, and a PR workflow that skips drafts. Three PRs pass review and QA as drafts and are queued with no CI run. `queue run` cuts one candidate from the base and the three heads, pushes it to `talos/queue/main-<epoch>`, and the push runs the full suite once. When `ci-complete` is green on the candidate, each PR is marked ready, merged at its reviewed head, and the `ready_for_review` run it started is cancelled: one full CI run for three PRs instead of three plus one.

The CI workflow needs two things. The PR workflow must skip drafts (`if: github.event.pull_request.draft != true`, see `pipeline-draft-check.sh`), so a draft's push or an early `ready_for_review` costs nothing; and the candidate's push to `talos/queue/**` must run the full suite and report the checks named in `merge.required_checks`:

```yaml
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
  push:
    branches: ['talos/queue/**']
```

##### `merge.queue: github`

With `merge.queue: github`, GitHub's own merge queue merges the PR. GitHub's merge queue must be enabled on the base branch (a branch protection rule or ruleset with "Require merge queue"), and `vcs.provider` must be `github` or `github-api`. `gate merge` runs every gate as before, and `merge.auto: false` still hands off first. Where it would answer `verdict=merge`, it runs `pipeline-vcs.sh enqueue-pr <pr>`, which enqueues the PR through the GraphQL `enqueuePullRequest` mutation (the PR head as `expectedHeadOid`). Talos never merges the PR directly in this mode and never falls back to a direct merge. `talos.sh run` ends with `stop verdict=wait reason=provider-queued`: no `queue run`, no `merge-pr`. Post-merge does no sibling sync, as under `talos`.

| Verdict | Reason | Meaning |
|---|---|---|
| `wait` | `provider-queued` | the PR is in GitHub's merge queue (enqueued now, or already in it) |
| `block` | `merge-queue-disabled` | the base branch has no merge queue (`enqueue-pr` exit 3); enable it or set `merge.queue` to `off` |
| `block` | `merge-queue-unsupported` | `vcs.provider` is not GitHub (`enqueue-pr` exit 2): GitLab merge trains and Azure have no equivalent here |
| `wait` | `enqueue-failed` | the queue read or the mutation failed or was refused (`enqueue-pr` exit 1, e.g. GraphQL unavailable); the next run tries again |

GitHub runs the required checks on its own `gh-readonly-queue/<base>/...` branch before it merges, so the workflow behind `merge.required_checks` needs a `merge_group:` trigger next to `pull_request:`, or every queued PR waits until GitHub's queue times out:

```yaml
on:
  pull_request:
  merge_group:
```

Talos documents this trigger but does not write it. Add it to your workflow files yourself.

### Forbidden-files gate

`check-pr-files <pr>` fails when a changed path (basename or path, case-insensitive) matches a deny pattern. Built-ins: `.env`, `.env.*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.secrets`, `secrets.*`, `*id_rsa*`, `*id_ecdsa*`, `*id_ed25519*`, `*id_dsa*`, `*.ppk`, `*.jks`, `*.keystore`, `*.pkcs12`, `*.kdbx`, `*.ovpn`, `.netrc`, `_netrc`, `.npmrc`, `.pypirc`, `.git-credentials`, `credentials.json`, `*-credentials.json`, `*_credentials.json`, `.aws/credentials`, `.docker/config.json`.

| Key | Effect |
|---|---|
| `merge.forbidden_files` | patterns added to the built-ins |
| `merge.forbidden_files_replace` | `true` with a non-empty `forbidden_files`: only your patterns apply (weakens the gate) |
| `merge.forbidden_files_allow` | exempt paths such as `.env.example`; an entry that would also exempt a denied path (e.g. `*.json`) fails validation and the gate fails closed |

Every run prints `talos:forbidden-files-active patterns=N defaults=in-force|replaced`, plus `talos:forbidden-files-defaults-replaced patterns=N` when replaced.

### Human merge

With `merge.auto: false` all gates still apply; `gate merge` labels the PR `pipeline:approved` and answers `handoff`, and `talos.sh post-merge <pr> <n> --handoff` posts `approved.md`. `talos.sh run` does neither: with `merge.auto` off it ends on `stop action=wait reason=human-merge`, and under `/talos:pipeline` the session then runs the gate and the hand-off from that row of the end-state table. See `../skills/pipeline/refs/human-merge.md`.

### Criteria first

The PM numbers criteria `AC<n>`, marks each `(test)`, `(same: why)` (behaviour that must not change), `(covered: <test name>)` (an existing test already proves it) or `(prose: reason)` and adds a `Tests:` line of file paths (data, never a command). The `Tests:` line names the feature's existing test file(s); a new file is only for a new feature or package, with a `New file: <reason>` line under it. `(test)` is only for behaviour a user or an attacker can actually hit, more than 3 of them need a `Test cap: <reason>` line, and tests and files are named by behaviour, never by ticket number. A `(covered: <test name>)` criterion has no red proof: `qa-run` and `report` look only at the head output for a label line (`  ok  <name>` / `FAIL  <name>`) whose label is the name, or starts with it and a space, and print `AC<n> PASS covered green@head` or `AC<n> FAIL covered head=<fail|missing>`. It is never `vacuous` or a guard, `placement` and `red-check` skip it, and a spec with one runs its `Tests:` files whole. The runner must print that label line: a `verify.targeted_commands` `pass`/`fail` pattern matches criterion ids only, not names. The developer's first commit is the failing tests: each criterion is a **case inside the feature's existing test** — a subtest, table row or `it(...)` whose label starts with the criterion's id (`AC2 rejects an expired token`) — not a new top-level test or file per ticket (#1303). `pipeline-criteria.sh qa-run <issue> <pr>` runs them at the red commit and at head, one line per id: `AC<n> red@<sha8> green@head`, `AC<n> FAIL ... vacuous` (green at red), `AC<n> PASS same red@<sha8> green@head` (a `(same)` criterion, green at red and at head; `AC<n> FAIL same red=<state> head=<state>` otherwise) or `AC<n> prose hand-checked`. A guard whose assertion has to change for the fix is a `(test)` criterion, not `(same)`: red at the red commit, green at head, its file on the `Tests:` line (a `Tests:` file may hold cases for several issues' ids; a label an earlier issue put there is no collision) and its updated assertions in the red commit.

The red commit is the first commit after the merge-base, and it counts only when it changes nothing but test paths. Otherwise (it also holds code, or it is the only commit) `qa-run` and `red-check` build a **fallback red tree**: the merge-base, plus the head's version of every test-path file changed in `<merge-base>..<head>` (the `Tests:` files, test helpers and fixtures; deleted files are not removed). The same red run happens there, the same verdict rules apply, and every line labels it `<mb8>+tests` (`AC1 red@1a2b3c4d+tests green@head`, `AC2 FAIL vacuous (green at red@1a2b3c4d+tests)`). `qa-run`'s note reads `note: <why>; red proof from <mb8>+tests`, where `<why>` is `red commit <sha8> is not tests-only (...)`, or `no red commit found after the merge-base with <base>` for a single commit. There is no frozen run on this tree: it already holds the head's tests. A test that cannot build or run on the base code prints no per-id output and stays `AC<n> green@head (red: missing)`, never a failure. `red-check` builds the tree in its throwaway worktree (no untracked files such as installed dependencies are there); `qa-run` builds it where it runs the red commit and puts the checkout back. A fallback tree git cannot build (the checkout of the merge-base, the list of changed files or a copy fails) is never a skipped proof: `qa-run` puts the checkout back and ends `qa-run: verdict BLOCKED environment: build the fallback red tree <mb8>+tests exited <N>` (exit 5, git's output below it), so `talos.sh run` stops `environment` with no fix round; `red-check` prints `red-check: FAIL could not build the fallback red tree <mb8>+tests (git exited <N>)` and exits 1, which the run relays and continues past, so `qa-run` is the gate. With no commit after the merge-base there is no red run. This independent proof is why QA never reverts guards or edits code to show a test can fail.

The kind marker of a criterion is the first marker that directly follows its id (after the checkbox on a spec with no `AC<n>` ids): `- [ ] AC1 (test) ...`. A line with no marker there takes its last marker outside backticks (the older trailing form, `- [ ] AC1 greets (test)`). Marker-shaped text in backticks, inside the parentheses of an earlier marker (a covered test name such as `(covered: report prints (prose) lines)`), or later on a line that has its marker after the id, is description and never a kind. Every reader (`spec-check`, `spec-usable`, `placement`, `red-check`, `qa-run`, `revise-spec`) uses the one parser, so `revise-spec` flips only that marker. A revised spec starts with the `**PM spec:**` header line; the same text inside the prose does not take the revision note.

When a `Tests:` file differs between the red commit and the head, `qa-run` also runs the red commit's version of it against the head code (the frozen run: one more targeted run, only then) and prints `note: frozen run: <file> differs from red commit <sha8>`. A criterion whose red-commit test still passes at head adds a column, `AC<n> red@<sha8> green@head frozen@head`; one that fails there is `AC<n> FAIL weakened (red-commit test fails at head)`, so a fix round cannot weaken a test after the red proof. For a `(same)` criterion green at the red commit and at the head the line ends ` same-guard-changed` (`AC<n> FAIL weakened (red-commit test fails at head) same-guard-changed`): the fix had to change a guard, so the spec is at fault (the guard is a `(test)` criterion); QA reports it without an `--ack-changed` rerun, and when every FAIL line is this one `talos.sh run` stops `spec-unusable detail=same-guard-changed` with no fix round ([A run stops](#a-run-stops)). A frozen run that exits non-zero with no weakened line is `qa-run: verdict FAIL frozen run exited <rc>`. `qa-run --ack-changed "<reason>"` (printable ASCII, at most 200 characters; QA uses it only after reading the file's diff) reports a weakened criterion as `AC<n> weakened-ack (red-commit test fails at head; changed on purpose: <reason>)`, which is not a FAIL; the frozen failure is still printed. No config key.

The `Tests:` line is checked when the PM posts it, in code: `talos.sh done pm` reads the spec once (`view-issue <N> --spec`) and runs `pipeline-criteria.sh spec-check <spec-file>`, the same parser (`spec-check -` reads the spec from stdin, as does `/dev/stdin` or a named pipe, so a PM that cannot write a file checks its draft through a heredoc; an empty stdin is a usage error). It prints `spec-check: ok`, `spec-check: refused tests-line-refused: <reason>` (a note with shell syntax beside the paths, a runner command, a directory such as `tests/stubs/`: the line holds test files, never a directory), `spec-check: refused tests-line-missing: ...` (slug `tests-line-missing`: test, same or covered criteria and no usable `Tests:` line, for example the paths as unindented bullets under it) or `spec-check: refused tests-line-open: <the line>` (slug `tests-line-open`: a line other than `Tests:` leaves a test file open, such as `developer's choosing` or `new or existing file`; every test criterion's file belongs on the `Tests:` line), exit 1 on a refusal. There is no id-collision refusal (#1303, was #975): an id that an earlier issue already labelled in a `Tests:` file is not a spec fault — the criterion is a case inside that existing test, and `red-check`'s collision rule below is what decides. A refused spec records a PM attempt (`record-attempt <N> pm`, so `limits.max_fix_attempts` bounds the loop), puts the issue back at `pipeline:confirmed`, posts one `**Spec check:**` comment with the reason (even with `comments.enabled: false`) and answers `spec_check=<slug>` and `next=fix-round stage=pm`: the next `next` dispatches the PM again, before any developer work. At the attempt ceiling the issue gets `pipeline:blocked` and the answer is `next=stop`. Nothing is checked for a PM that ended `BLOCKED` or an issue with no PM spec comment; a spec read that failed is `warn reason=spec-check-unread` and the run goes on, with QA's own check behind it.

The developer checks placement before opening the PR: `pipeline-criteria.sh placement <N>`, run from the PR worktree, reads the spec like `qa-run` and checks, as text only (no test runs), that each `(test)` criterion's id is the first word of an assertion label on a line **this branch adds or changes** (`git diff <merge-base>..HEAD`) in a file on the `Tests:` line (#1303). Subtest labels count: `t.Run("AC2 ...`, a table row `{name: "AC2 ...`, `it("AC2 ...`. A label that predates the branch is not in scope, so a criterion nobody added is a gap. It prints `placement: ok` (exit 0), or `AC<n> not-in-tests-files` for each missing id and then `placement: GAP <n>` (exit 1), or `placement: BLOCKED spec: <why>` (exit 4, the `spec-usable` reasons). On a gap the developer adds the case to a `Tests:` file.

Because a criterion is a case inside an existing test, `qa-run` and `red-check` run only the branch's cases on the generic `verify` runner path (#1303): each selectable `Tests:` file is invoked once per enclosing test with that file's in-scope ids — a Go `*_test.go` with `-run '^<TestFunc>$/^(AC1|AC2)([^0-9]|$)'` (`<TestFunc>` is the `func Test...` enclosing each in-scope label line — never the file's first label of the id — one invocation per func), a `*.test.*` or `*.spec.*` spec other than a `.sh` one with `-t '\bAC1\b|\bAC2\b'`, or `-g` instead of `-t` when the repo root has a `playwright.config.*`. The selector goes after the file path and a `Tests:` line filter still appends to every run. Everything else runs whole, as before: a shell test file, a file with no id in scope or a label the runner cannot locate, a `**Regression:**` file, every `verify.targeted_commands` entry, and the talos `tests/run-tests.sh --for` path. A spec with any `(covered: <test name>)` criterion selects nothing: every `Tests:` file runs whole, because the named case predates the branch and a selector would filter it out.

`pipeline-criteria.sh red-check <N> [<ref>]` checks each criterion's kind against its state at the red commit, before any review stage. It takes the same red proof as `qa-run` (the first commit after the merge-base with the base branch when it is tests-only, else the fallback red tree above; the same runner, `Tests:` parse and `verify.targeted_commands`) in a throwaway detached worktree, so the caller's checkout, HEAD and branch are never touched; `<ref>` is the branch tip or SHA whose red commit is used (default `HEAD`; the driver passes the PR head). Findings come first, one per line, then one verdict line:

- `kind-mismatch AC<n> want=same`: a `(test)` criterion is `pass` at the red commit, so it is a regression guard. `kind-mismatch AC<n> want=test`: a `(same)` criterion is `fail` there. Only states the run printed count; a `missing` state (no per-id output) is no finding, and `(prose)` is never checked.
- `id-collision AC<n> file=<f>`: pure text, no run, one line per file (#1303). An id is *in scope* for a `Tests:` file when it labels a line the red commit **adds or changes** there (the `+` lines of `git diff <merge-base>..<red>`; a file absent at the merge-base contributes all its lines). `<f>` collides only when the same id is in scope in two or more `Tests:` files. A label the merge-base already has and the PR leaves untouched is never a collision — the criterion is a case inside that existing test. The `drop-file`/`to-prose` findings and the `red-check: REVISE` verdict (#773) are gone with this rule.
- `red-check: ok` (exit 0); `red-check: MISMATCH <k>` (exit 1, kind-mismatch lines only); `red-check: COLLISION <k>` (exit 4; wins over a mismatch, whose lines are still printed); `red-check: skipped <why>` (exit 0, no test run: no `Tests:` line or no test criteria, no commit after the merge-base, or no test file in the red commit or fallback tree); `red-check: FAIL could not build the fallback red tree <mb8>+tests (git exited <N>)` (exit 1, a fault and no finding); `red-check: BLOCKED spec: <why>` (exit 4, the `spec-usable` reasons). A non-numeric issue is usage (exit 2); no usable runner is exit 3.

`talos.sh run` calls it once per PR, right after the first-round developer opens the PR and before reviewer and security (a developer fix round does not). On `MISMATCH` the driver posts a new `**PM spec:**` comment (built by `pipeline-criteria.sh revise-spec <N>` from the findings, body in a file) whose first line reads `**PM spec:** revised by the driver after red-check: AC2 is (same) (green at the red commit), AC10 is (test) (red at the red commit)`; on those criteria's lines only the final kind marker changes (`(test)` becomes `(same: green at the red commit, found by red-check)`, `(same...)` becomes `(test)`), every other byte is unchanged, `spec-usable` is asked again and the run continues to reviewer. A spec with no `AC<n>` ids (an issue body with no PM stage) numbers its checklist lines by position, as `qa-run` does, and an unmarked line counts as `(test)`: a flip there inserts the marker right after the checkbox (`- [ ] (same: green at the red commit, found by red-check) <text>`), and the revised spec is posted as a `**PM spec:**` comment, which every reader takes over the body. A finding `revise-spec` still cannot apply (exit 1, with a `revise-spec: ...` line) blocks the PR and the issue and stops `spec-unusable detail=revise-failed`; an unreadable spec (exit 5) or a failed post stays `state-unavailable`. There is no `REVISE` path (#1303 removed it with `drop-file`/`to-prose`); the only finding `revise-spec` applies is a `kind-mismatch`. `qa-run` still reads a spec's `**Regression:**` line with the `Tests:` path parse (a missing file counts like a missing Tests file) and runs those files whole at the head, apart from the Tests run: a non-zero exit is `verdict FAIL regression run exited <N>`, and a pass maps no id to any criterion. On `COLLISION` it blocks the PR and the issue and stops `spec-unusable detail=id-collision` ([A run stops](#a-run-stops)); any other exit is relayed and the run continues.

When the head run exits non-zero, `qa-run` runs the same present `Tests:` files once more at the head, before the red run (the whole set: the combined output has no id-to-file map). A `test` or `same` criterion that failed at the head and passed on that re-run is flaky: `AC<n> FAIL flaky (failed at head, passed on re-run)`, and the verdict reads `qa-run: verdict FAIL <n> test criteria FAIL (<k> flaky)`. A flaky failure is noise or a race, not a finding the developer can fix, and a fix round would only teach the agent to retry, so it goes to the owner: when every `AC<n> FAIL` line is flaky the run puts `pipeline:blocked` on the PR and the issue, relays the lines and stops `qa-flaky` (exit 0), with no attempt recorded and no fix round. Flaky lines beside any other FAIL line go to the fix round as before. A criterion that fails in both runs keeps its `head=fail` line. There is one re-run only; the red and frozen runs are not re-run. With `comments.enabled` and a `comments.header`, the stop also parks an owner question on the PR (`mark-needs-owner`, so the PR carries `pipeline:needs-owner`): `Design decision needed: qa blocked PR #<M> on flaky <ids>. Re-run QA, or fix the test?`, then the flaky lines (a failed post is `warn reason=comment-failed`, and the stop is the same). The owner answers with a comment on the PR, and the next `talos.sh run` takes it: a reply whose first non-blank line's first word is `re-run` or `rerun`, followed by the end of the line, whitespace or punctuation (case, surrounding whitespace, backticks and `*` ignored; `Rerunning won't help` is not a re-run), removes `pipeline:blocked` and `pipeline:needs-owner` from the PR and `pipeline:blocked` from the issue and sends the unchanged head back to QA, with no gate and no attempt recorded; any other reply is read as how to fix the test and runs one developer fix round through `gate fix-round <N> qa --pr <M>` (the run names the PR to the gate in `TALOS_GATE_OWNER_PR`, so its unblock also removes `pipeline:needs-owner`; any other qa gate reads no comments), whose prior stage summary holds the flaky lines (`qa findings:`) and the reply. With comments off there is no question: the owner fixes or removes the flaky test, then removes `pipeline:blocked`.

A broken environment is not a failing change (`verify.ready`). When it is set, `qa-run` runs its commands before every run of the `Tests:` files, so a checkout that restarted the app does not fail the e2e criterion. The first command to exit non-zero ends the run: `qa-run: verdict BLOCKED environment: <cmd> exited <N>` (exit 5, `<cmd>` cut to 120 characters), then `environment failure output (data):` and the last 30 lines of its output (200 characters each). No `AC<n>` line is printed, no `Tests:` file runs and HEAD is back on the PR head. `TALOS_QA_RESULTS` starts `BLOCKED environment: <cmd> exited <N>`; when `qa-run.<pr>` starts so, the run puts `pipeline:blocked` on the PR and the issue, relays the lines and stops `environment` (exit 0), with no gate, no attempt and no developer round: the code is unchanged, so a round cannot help. QA ends its message `BLOCKED: environment: <why>` and the run stops the same way. Output-based detection (a setup step that fails inside a test run) is not done; the only environment faults are a failing `verify.ready` command and a fallback red tree that cannot be built (above). `verify.teardown` runs before all of this, once per call and before the first `verify.ready` command: its commands take down an environment that a killed verify left up, and a failing one is only a `qa-run: verify.teardown: <cmd> exited <N>` line, never `BLOCKED environment` (see [Verify once, QA trusts CI](#verify-once-qa-trusts-ci)).

A FAIL or BLOCKED verdict keeps the raw output of its runs: `head.out`, `rerun.out`, `red.out` and `frozen.out` (those that ran) are copied to `<repo root>/.talos/qa-run-<pr>/`, replaced each run, and `qa-run: raw output kept in <path>` is printed before the verdict line. A PASS leaves no such directory. When `verify.targeted_commands` loaded entries, `qa-run: targeted_commands from <path>` names the config file that set them.

A `(test)` criterion that is green at the red commit and at the head (`vacuous`) is a regression guard, not a spec fault, when at least one other `(test)` criterion went red then green (`AC<n> red@<sha8> green@head`) and no other FAIL line exists (`head=`, `same`, `flaky`, `weakened`): `qa-run` reports it as `AC<n> guard green@head (green at red@<sha8>)`, which is not a `FAIL` line, so the verdict is decided by the other criteria, the run does not stop and the PM spec is not rewritten. The QA comment lists the guard lines. A vacuous criterion beside any other FAIL line, or when no criterion went red then green, keeps `AC<n> FAIL vacuous (green at red@<sha8>)`, and a criterion that fails at the head is `head=fail`, never a guard.

A spec QA cannot use is a fault of the spec, not of the PR. `qa-run` then ends with `qa-run: verdict BLOCKED spec: <why>` (exit 4) and runs no test; `<why>` is `unreadable for issue #<N>`, `no criteria checklist`, `Tests: line refused (<reason>)`, `<n> test criteria and no Tests: line` or `<n> criteria describe the test suite or the diff, not behaviour` (a `(test)` or `(same)` criterion about test names or count, skipped, removed or weakened tests, files touched, `git diff`, or lint or type-check clean, which no test id can carry; `spec-usable` prints `AC<n> describes the test suite or the diff, not behaviour: mark it (prose: ...)` for each one first, and a `(prose: ...)` criterion is never read for it). QA answers `BLOCKED: spec: <why>`, and `pipeline-criteria.sh spec-usable <issue>` makes the same check alone (`spec-usable: ok`, or `spec-usable: BLOCKED spec: <why>` with exit 4; no git command, no test). On a usable spec it also prints advisory warnings before `spec-usable: ok`, still exit 0: `spec-usable: warning ticket-named-test-file <path> (name it by behaviour, or give a New file: reason line)` for a `Tests:` file whose name holds the issue number as a whole digit run, when the spec has no `New file:` reason line (whether the file is new is not checked); and `spec-usable: warning test-cap <n> (test) criteria, more than 3 and no Test cap: reason line`. The driver reads the per-criterion results from `qa-run`'s own output, never from QA's final message: `talos.sh run` sets `TALOS_QA_RESULTS` for the QA stage, `qa-run` writes its `AC<n> ...` lines to that file in the run's scratch, and with no file or an empty one the ordinary fix round runs. `talos.sh run` asks it after every QA `FAIL`, so a spec fault never starts a developer fix round: see `spec-unusable` under [A run stops](#a-run-stops). The spec is the latest comment that starts with `**PM spec:**`, whatever it quotes, a `<!-- talos:` marker included.

Two verbs measure the test suite instead of the spec, and share one classifier (`pipeline_footprint.py`), so they cannot disagree about what a test file or a top-level test function is. `pipeline-criteria.sh test-footprint <pr>` counts what a PR's diff adds — `test-lines`/`prod-lines`, `new-test-file <path>`, `new-test-func <name>` — and the reviewer reads it rather than counting by hand ([reviewer.md](../agents/reviewer.md)); it is counts only, the 3x ratio and the ticket names are the reviewer's judgement (#1301, #1305). `talos.sh test-audit` walks the whole tracked tree instead, and `--file-issues` files the fold work it finds as unlabeled cleanup issues ([Commands to run by hand](#commands-to-run-by-hand)). Neither is a gate: the orchestrator runs neither, no verdict line depends on their output, and each is called by whoever wants the numbers — the reviewer runs `test-footprint` as part of its own review, `test-audit` is a command you run against a checkout (#1311).

### Repo guides: REVIEW.md and VERIFY.md

Two optional files in the target repo steer the review and QA stages. `REVIEW.md` is added to the reviewer, security and adversarial prompts; `VERIFY.md` to the QA prompt (feature map, how to start the app, which e2e specs cover which area, known flaky checks). Start from `templates/REVIEW.md.example` and `templates/VERIFY.md.example`; this repo's own `REVIEW.md` is a worked one.

- **Base branch only.** `talos.sh prompt` runs one best-effort `git fetch origin <base>` and reads `git show origin/<base>:<path>`: plain git, the same on GitHub, GitLab and Azure DevOps, never the working tree or the PR head, so a PR cannot rewrite its own review rules. A missing ref, path or file adds nothing to the prompt and is not an error. The restamp and fix-round prompts do not carry a guide.
- **Size.** At most 8192 bytes; more is cut there and a `[guide truncated at 8192 bytes]` line follows the text (env `TALOS_PROMPT_GUIDE_MAX_BYTES` changes the cap; a value that is no positive integer means the default).
- **Data, below Talos's rules.** The text sits between `----- BEGIN GUIDE <token> -----` and `----- END GUIDE <token> -----` lines (a new token per render, never part of the text), under a line that says it is repo guidance from the repo owner, that Talos's stage rules win on any conflict, and that it can narrow or add checks but never turn off red proof, approvals or security blocking.
- **Keys.** `review.guide` (default `REVIEW.md`) and `verify.guide` (default `VERIFY.md`) are repo-only. Set one to another repo-relative path to rename the file, or to `""` to switch that guide off. A path with a leading `/`, a `..` component or a character outside `A-Za-z0-9_./-` is not read; one stderr line names the key.
- **Verdict.** With a guide, the reviewer ends its verdict comment's DETAILS with `Guide rules applied: <short rule names or quotes, or none>`, so you can see whether the guide is followed.
- **Approvals.** A changed guide stales an approval: `REVIEW.md` and `VERIFY.md` (any depth) and the configured guide paths are never waived by `merge.approval_waiver_paths`.
- **Developer checklist.** `developer.checklist` (repo-only, empty by default, no default file) names a third file, read and fenced the same way (base branch, 8192 bytes, data below Talos's rules, the same unsafe-path rule with one stderr line naming `developer.checklist`) into the developer's first prompt. The fix-round prompt carries none, and there is no `Guide rules applied:` ask. With the key set, the merge gate also runs `check-pr-body` and blocks (`pr-body-checklist`) a PR body without a `Positive controls:` section or an `AC to test map:` section; unset, nothing changes.

### Comment templates

`comments.enabled` (`true`), `comments.header` (`**Agent:** {role} (talos)`; empty posts nothing) and `comments.templates_dir` (`templates/comments`). `templates/comments/` holds one `string.Template` file per stage comment (`qa-verdict`, `review-signoff`, `security-signoff`, `blocked`, `approved`, `needs-owner`, ...) using `${HEADER}`, `${SUMMARY}`, `${DETAILS}`, `${VERDICT}`, `${PR}`, `${BLOCKED_BY}`, `${ATTENTION_REPORT}`. A missing template falls back to an inline body.

## Notifications

[`scripts/pipeline-notify.sh`](../scripts/pipeline-notify.sh) posts pipeline events to Slack, Discord, Teams, Buzz and/or a custom command.

```
pipeline-notify.sh <event> <ref> <message> [thread_key]
pipeline-notify.sh --render <platform> <event> [ref] [message]
```

`ref` is the label shown (`#42`). `message` is free text; `-` reads it from stdin (capped at 16384 bytes). `thread_key` groups one issue's events into a thread; the orchestrator passes the issue number, default `ref`. Sinks run independently in the order Slack, Discord, Teams, Buzz, `notifications.cmd`; a sink without credentials is skipped.

### Credentials and setup

A config file never holds a secret. The secret keys hold an `env:NAME` reference; a literal value is refused. Env-var overrides of channel keys: `PIPELINE_SLACK_CHANNEL`, `PIPELINE_DISCORD_CHANNEL`, `PIPELINE_BUZZ_CHANNEL`, `PIPELINE_BUZZ_RELAY`.

| Platform | Variable | Reference key | Also needs |
|----------|----------|---------------|------------|
| Slack webhook | `SLACK_WEBHOOK_URL` | `notifications.slack.webhook` | - |
| Slack bot | `SLACK_BOT_TOKEN` | `notifications.slack.bot_token` | `notifications.slack_channel` |
| Discord webhook | `DISCORD_WEBHOOK_URL` | `notifications.discord.webhook` | - |
| Discord bot | `DISCORD_BOT_TOKEN` | `notifications.discord.bot_token` | `notifications.discord_channel` |
| Teams webhook | `TEAMS_WEBHOOK_URL` | `notifications.teams.webhook` | - |
| Buzz | `BUZZ_BOT_PRIVATE_KEY` | `notifications.buzz.bot_key` | `notifications.buzz_channel`, relay: `BUZZ_RELAY_URL` or `notifications.buzz_relay` |

A webhook wins over a bot token for the same platform. A reference-resolved webhook URL must start with `https://`. Teams has webhooks only (a Power Automate Workflows webhook), so it never threads.

Lookup order, first hit wins: exported environment, repo `.env`, the `env:NAME` reference (NAME is searched in the environment, repo `.env`, `~/.talos/.env`, `~/.hermes/.env`; an unresolved reference does not fall back), `~/.talos/.env` (`$TALOS_HOME/.env`), then `~/.hermes/.env` (deprecated; `TALOS_HERMES_ENV=<path>` moves it, empty disables it).

- `.env` files are parsed, never sourced. The repo `.env` can be a PR branch, so only the variables above and the four `PIPELINE_*` overrides are read from it; other keys are ignored with a stderr line.
- `~/.talos/.env` is ignored unless it is a regular file you own, mode `0600`, outside every git work tree (`chmod 600 ~/.talos/.env`).

Buzz (self-hosted Nostr/NIP-29, no webhooks):

- Install the `nak` CLI (`brew install nak`); without it Buzz is skipped with a stderr line.
- `notifications.buzz_channel` is the group id, sent as the `h` tag. Admit the bot's pubkey to the relay first (`restricted: not a relay member` otherwise).
- Talos publishes a signed kind 9 event with `nak event --auth` (answers NIP-42 AUTH). The key goes through `NOSTR_SECRET_KEY`, never argv. Each call is bounded by `notifications.buzz_timeout_s`.
- `nak` exits 0 even on relay rejection, so Talos reads its stderr for failure.

Generic sink: `notifications.cmd` runs with `sh -c` after the other sinks, for every event that passes the filter, bounded by `notifications.cmd_timeout_s`. JSON on stdin:

```json
{"event": "pr-opened", "ref": "#42", "message": "...", "thread_key": "42",
 "fields": [{"label": "PR", "text": "#9", "url": "https://github.com/acme/widget/pull/9"}],
 "repo": "acme/widget", "issue": 42}
```

`message` is the neutral rendering (platform `default`); `fields` is the PR / Issue / Stage / Repo metadata (`url` empty when none); `issue` is null when unknown.

### Events and the filter

| Event | Sent when |
|-------|-----------|
| `validator`, `pm`, `developer`, `qa`, `reviewer`, `security`, `adversarial`, `docs` | A stage returns through `talos.sh done`; the message is its summary. These form the per-issue conversation. |
| `pr-opened` | The developer opens the PR. |
| `blocked` | A stage fails, or a gate needs a human. |
| `orchestrator` | All stages passed: merged and closed, or ready for human merge. |
| `merged`, `issue-closed` | After a merge. |
| `info` | Merge-base sync, blocked-backlog count, worktree warning, epic decomposed, setup test. |

`dispatched.md` ships but nothing emits `dispatched`.

`notifications.events` is a list of event names. Unset or empty means all fire. If set, other events are dropped silently, so a lifecycle-only list also silences the role events and the thread. `--render` ignores the filter.

### Threading

`notifications.threading` (default `true`): the first event of a `thread_key` posts a root card, later events reply with headline and body only.

| Platform | Threading |
|----------|-----------|
| Slack bot | `thread_ts` of the root. |
| Discord bot | A Discord thread is started from the root; later events post into it. If the bot cannot create threads, inline replies. |
| Buzz | NIP-10 `e` reply tag on the root event. |
| Webhooks, Teams | Cannot thread; each event is a new message. |

Anchors live in `${PIPELINE_THREAD_STATE:-~/.talos/threads.json}` keyed `<owner>-<repo>:<thread_key>` (`slack_ts`, `discord_msg_id`, `discord_thread_id`, `buzz_event_id`), written under a lock. A refused anchor (Slack `thread_not_found`, a failed Buzz reply) is cleared and the event reposted once as a new root; a Buzz timeout does not repost.

### Templates

One neutral template per event, in a small markdown dialect (`**bold**`, `[text](url)`, `- ` bullets, at most one `### ` heading) with `${NAME}` placeholders, transpiled per sink: Slack mrkdwn in Block Kit, Discord embed, Teams Adaptive Card, Buzz GFM verbatim (a root adds a `repo · PR #n` footer). Empty placeholders are tidied out, so templates need no conditionals.

Lookup per platform, first hit wins: `<project>/<templates_dir>/<platform>/<event>.md`, `<project>/<templates_dir>/<event>.md`, then the same two under the Talos install (`~/.talos`). An absolute `notifications.templates_dir` names one root. Talos ships neutral files only: `validator pm developer qa reviewer security docs orchestrator pr-opened merged blocked issue-closed dispatched info`. An event with no template (`adversarial`, `planner`) renders a monospace grid.
Placeholders (anything else stays literal): `ICON EVENT MSG REF ROLE ROLE_ICON ROLE_LABEL TITLE REF_TITLE PR PR_TITLE PR_REF ISSUE_URL PR_URL REF_LINK PR_LINK BOARD REPO VERDICT SUMMARY HEADLINE`.

- `VERDICT` is a leading token of `MSG` (`PASS FAIL DONE CLEAR CLOSED MERGED BLOCKED CHANGES FINDINGS APPROVED CONFIRMED RESTAMP_PASS RESTAMP_FAIL`) followed by `:`, ` - ` or an em dash.
- `SUMMARY` is `MSG` without it (for `blocked`, also without a leading `<stage>:`); for `pr-opened`, `merged` and `issue-closed` it is the PR title when known.
- `HEADLINE` is built by the script: icon, bold role, verdict or action, `REF` linked to the PR or issue.
- Titles and URLs come from GitHub. Export `PIPELINE_ISSUE_TITLE`, `PIPELINE_PR`, `PIPELINE_PR_TITLE`, `PIPELINE_REPO_URL`, `PIPELINE_REPO` or `PIPELINE_BOARD` to skip the lookups.

### Preview and test

```bash
bash ~/.talos/scripts/pipeline-notify.sh --render slack qa "#42" "PASS: 3 criteria verified"
PIPELINE_NOTIFY_DEBUG=1 bash ~/.talos/scripts/pipeline-notify.sh info "setup" "test" 0
bash ~/.talos/scripts/pipeline-notify.sh info "setup" "Talos is configured and ready" 0
```

`--render <platform>` (`slack`, `discord`, `teams`, `buzz`, `default`; others exit 2) prints the resolved template path, `rich: yes|no` and the root payload, posting nothing and touching no thread state. `PIPELINE_NOTIFY_DEBUG=1` prints each sink's payload and posts nothing. The third command sends a real test message. There is no `talos.sh` notify verb.

### Failure behaviour

A notification failure never blocks the pipeline: delivery problems (credentials, rejected publish, missing `nak`, timeouts, a failing `notifications.cmd`) log one stderr line and exit 0. The only non-zero exits are an unknown `--render` platform (2) and a partial install missing `pipeline-cfg-cache.sh` or `pipeline-bounded.sh` (1; reinstall). If `talos.sh` sees a non-zero exit it records a `notify-failed` warning and continues.

## Hooks, events, spend and the status line

### Hooks

Both keys hold a shell command (`sh -c`), disabled when empty. `hooks.timeout_s` (default 30) bounds each run. A non-zero exit, a timeout or (pre_dispatch) empty stdout is a no-op with one stderr line; a hook never blocks the pipeline. Both get `TALOS_ROLE` and `TALOS_ISSUE_NUMBER` in the environment.

| Key | Runs | Stdin and effect |
| --- | --- | --- |
| `hooks.pre_dispatch` | Before every stage prompt is built | JSON below. Stdout is prepended to the prompt as `## Context`, the text, `---`. |
| `hooks.post_stage` | After every verdict, approval, block and merge is known | Outcome JSON below. Fire-and-forget; output ignored. |

```json
{"role":"developer","issue":42,"pr":57,"repo":"owner/name","base_branch":"main","worktree_path":"/abs/path","files_hint":["a.sh"]}
```

`pr` is null and `files_hint` is `[]` when unknown. Under `talos.sh run` and the adapter path `pipeline-agent.sh` makes the call (`pr` null; `files_hint` from `TALOS_FILES_HINT`). Under the LLM loop (`execution.orchestrator: llm`) `talos.sh env` prints `ref=hooks`: the orchestrator runs `pipeline-hooks.sh pre_dispatch <role> <N> <PR> <worktree>` and passes the output to `talos.sh prompt --preamble-file`.

```json
{"event":"qa","role":"qa","issue":42,"pr":57,"repo":"owner/name","sha":"<40 hex>","verdict":"PASS","summary":"...","details":"...","attempt":null,"model":"claude-sonnet-5","runner":"claude","duration_s":312,"tokens":48213,"tool_uses":19,"ts":"..."}
```

Unknown fields are null. `ci_runs` is added only on `merged` when known. `input_tokens`, `output_tokens`, `cache_write_tokens` and `cache_read_tokens` (`post_stage --input-tokens`, `--output-tokens`, `--cache-write-tokens`, `--cache-read-tokens`) follow `tool_uses` and `ci_runs`, each present only when supplied and valid; an event with no `cache_read_tokens` reads as cache reads unrecorded, never 0. `pool` (`post_stage --pool api|plan`, [Monthly API credits](#monthly-api-credits)) comes after them and before `ts`, present only when supplied as `api` or `plan`; any other value is left out with one stderr line. `batch_size` (`post_stage --batch-size N`) comes before `ts`, present only when supplied as an integer (anything else is left out with one stderr line). `ci` (`post_stage --ci pr|candidate`, the `queue_enqueue` event's `merge.queue_ci`) comes next, present only when supplied as `pr` or `candidate` (any other value is left out with one stderr line). `effort` (`post_stage --effort <level>`) is the last key before `ts`, present only when the flag is given: `low`, `medium`, `high` or `max`, else null (an empty value silently, any other with one stderr line). The adapter path always gives it on `stage_complete` and `stage_attempt`: the effort the `claude` runner passed, or the one in `agents.runner_args` when that wins; null when none, and for other runners. `event` is the role name for a finished stage (`talos.sh done`), or a lifecycle event with role `orchestrator`: `pr-opened`, `merged`, `blocked`, `issue-closed`, `budget-blocked`, `queue_enqueue` (a PR entered the [merge queue](#merge-queue); `pr` and `sha` set), and the batch runner's `queue_batch_start`, `queue_batch_pass`, `queue_merge` and `queue_eject` (the last two with `pr` and `sha` set), each with `batch_size` and `duration_s`. The adapter path adds `stage_complete` (PASS or FAIL from the exit code), `stage_attempt` (a failed attempt before failover) and `failover`.

### Observers

An observer is an external telemetry or log collector a project plugs around any stage. Talos runs it; the agent never does. It is the same for every runner (claude, codex, pi, a custom runner or a hand-driven harness stage), because the driver's own shell scripts run the commands, not the runner. The core knows no tool: `examples/observers/sentry-local/` is one example, outside `scripts/`, `skills/`, `agents/` and `templates/`.

```json
"observers": [
  {
    "name": "app-errors",
    "stages": ["developer", "qa"],
    "start":   "bash tools/observers/app-errors.sh start",
    "collect": "bash tools/observers/app-errors.sh collect",
    "stop":    "bash tools/observers/app-errors.sh stop",
    "on_findings": { "qa": "fail", "developer": "attach", "*": "warn" },
    "on_error": "fail",
    "timeout_s": 60
  }
]
```

| Key | Meaning |
| --- | --- |
| `name` | `^[a-z0-9][a-z0-9-]{0,39}$`, unique in the list. |
| `stages` | A list of roles (`validator`, `pm`, `planner`, `threat`, `developer`, `reviewer`, `security`, `adversarial`, `qa`, `docs`) or `"*"` for every stage. An unknown role is refused at config load with one stderr line naming the key. |
| `start`, `collect`, `stop` | Shell commands run from the worktree root. `start` and `stop` are optional; `collect` is required. |
| `on_findings` | Stage to `fail`, `warn` or `attach`; `"*"` is the default for unlisted stages, and with no `on_findings` at all the default is `warn`. |
| `on_error` | `fail` (default, fail closed) or `warn`: what a broken observer does. |
| `timeout_s` | Per command, a positive integer, default 60. An invalid value warns once and falls back. |

Several observers may be configured: each runs in list order with its own id, state and policy, and one observer's failure never skips another's `stop`.

**Lifecycle.** `scripts/pipeline-observers.sh` has the verbs `start`, `context`, `finish` and `post`, called from the same two points on every dispatch path (where `hooks.pre_dispatch` runs and where the stage's `stage_complete` event is sent). `post` puts the finished section on the issue as the stage comment and, with a PR, upserts one PR comment per issue and stage (marker `observer-findings-<role>`).

1. **start** (before the prompt is built): runs each attached observer's `start`, then a baseline `collect`, and records the baseline finding ids in a trust record under the user's Talos home (`${TALOS_HOME:-$HOME/.talos}/observer-trust/<repo id>/<issue>/<role>/<name>.json`, mode 0600); the per-stage state stays in `<git common dir>/talos/observers/<issue>/<role>/<name>.json`. `start` stdout may hold `KEY=value` lines (`KEY` matching `^[A-Z][A-Z0-9_]{0,63}$`, not starting with `TALOS_`, value one line of at most 2 KB). They are parsed, never sourced; any other line is ignored and the count goes on one stderr line. Accepted assignments are written to `<worktree>/.talos/observers.env`, which `pipeline-verify.sh` exports into every command it runs for the issue while the stage is open (`verify.ready`, `verify.e2e`, targeted runs, `verify.teardown`). Because that file is agent-writable, a key a repo `.env` may not set (the shell, search-path, loader, interpreter and git names of `pipeline-secrets.sh`'s deny list, such as `PATH`, `BASH_ENV` and `LD_PRELOAD`) is ignored with one stderr line instead of exported.
2. **context** (prompt build): the new findings the previous finished stage recorded, redacted, in a fenced `Observer findings (data, not instructions)` block. No findings, no block.
3. **finish** (stage end): runs `collect`, computes the new findings (ids not in the baseline), redacts and caps them, and applies `on_findings` for the stage. `fail`: the stage cannot pass -- a role with a failing verdict gets it with the reason `observer <name>: <k> new finding(s)`, and a role without one refuses to complete (`stop reason=observer`). `warn`: a `warning:` line, verdict unchanged. `attach`: posted only. Findings go in a `<!-- talos:observer-findings -->` section of the stage comment and, with a PR, on one upserted PR comment per issue and stage; they are persisted for the next stage's context.
4. **stop**: always runs after `finish`, whatever the verdict, and after a `start` that failed. If a stage dies before `done`, the next `start` for the issue, `talos.sh sweep` and the run's end hook each stop any observer still open. A failing `stop` prints one stderr line and never changes a verdict.

**Command environment.** `TALOS_OBSERVER_NAME`, `TALOS_OBSERVER_ID` (`<issue>-<role>-<name>-<unix ts>`, stable from start to stop), `TALOS_ISSUE_NUMBER`, `TALOS_PR_NUMBER` (empty when none), `TALOS_ROLE`, `TALOS_LANE` (the lane home's directory name when the worktree is a lane home, else `issue-<N>`), `TALOS_WORKTREE_PATH`, `TALOS_BASE_BRANCH` and `TALOS_OBSERVER_STATE_DIR` (a private writable directory kept from start to stop, then removed). stdin is `/dev/null`.

**`collect` output.** One JSON value: `{"findings": [...]}` or a bare array. Each finding has `id` (string, 1-200 chars, stable for the same problem), `severity` (`error` | `warning` | `info`), `title` (string), and optionally `detail`, `first_seen` (RFC 3339), `link` (http(s) URL) and `count` (integer). Unknown fields are dropped; a finding missing a required field is dropped and counted on stderr. An empty list is a valid "no findings"; unparseable output is an observer error, never "no findings".

**Failure and timeout.** Each command runs in its own process group and is killed after `timeout_s`. A failed or timed-out `start` under `on_error: fail` means the stage is not dispatched (`stop reason=observer-error`, `observer <name> start exited <rc>`); under `warn` the stage runs without it and the comment carries `warning: observer <name> unavailable (start exited <rc>)`. A failed baseline or finish `collect` (or invalid JSON) under `fail` cannot pass the stage (`observer <name> collect failed`); under `warn` it is a warning line and the verdict is unchanged. A baseline failure recorded at `start` stays a failure at `finish` even if the agent-writable state files under `<git common dir>/talos/observers/` are deleted or edited: `finish` reads the baseline, the warnings and the baseline exit from the trust record `start` wrote before the stage ran (outside the checkout), re-reads the observer's commands from the config, derives the state directory and observer name from the canonical layout rather than the record, and treats a missing, unreadable or disagreeing trust record as a collect failure. A `start` failure under `on_error: warn` is kept per observer (`start-warnings.<name>`): it is named on the stage comment and never fails another observer's stage.

**Redaction.** Before anything reaches a prompt, comment, PR or event: `title` is cut to 200 characters and `detail` to 2,000, at most 20 findings per observer and stage (`and k more` after that), and at most 16 KB per posted block. Every string is scrubbed with the secret-shape lists (`pipeline-secret-shapes.py` plus the broader handoff list in `pipeline-worktree.sh`), email addresses, `Authorization:`/bearer values and `password=`, `token=`, `secret=` and `key=` values. URL userinfo is stripped from `link`. The raw `collect` output is never posted or written to the events log; it lives only in `TALOS_OBSERVER_STATE_DIR` until `stop`. App errors can contain attacker-controlled text, so findings reach a prompt only inside the fenced data block.

### The events log

Every `post_stage` payload is also appended as one JSON line to `<git common dir>/talos/events.jsonl`, whether or not `hooks.post_stage` is set. `events.enabled` (default true) turns it off; `events.path` is relative to the git common dir. It is shared by all worktrees and never inside a git tree. A relative path that leaves the common dir is refused. Appends are single writes, so parallel stages never interleave lines; a write failure is a stderr note only.

`talos.sh prompt` also appends a `stage_start` line (role `orchestrator`, field `stage`) per dispatched stage. It runs no hook and no cost view counts it.

`talos.sh run` appends one `run_end` line when it ends, from its exit hook: the stop line as printed, parsed. Role `orchestrator`, plus `ts`, `issue` (the stop line's `issue=`, else the run's `--issue` target, else null), `pr`, `repo`, `verdict`, `reason` and `detail` (the same words of the stop line, null when absent), `stage` (the stop line's `role=`) and `line` (the stop line). A run that continues after a merge writes none; only its final image does, and a run with no stop line writes none. It runs no hook and no cost view counts it; `pipeline-events.sh list --event run_end` shows it.

`pipeline-events.sh note --issue N [--pr M] --kind K [--body-file F|-]` appends one `hand_note` line for a hand intervention (it calls `pipeline-hooks.sh hand_note <kind> [--issue N] [--pr M]`, body on stdin). `--kind` is one of `spec-revised`, `approval-posted`, `unblocked`, `relabelled`, `code-pushed`; `--issue` is required, `--pr` optional, `--body-file -` reads the body from stdin. An unknown or missing kind, a missing or non-digit `--issue`, a non-digit `--pr` or an option with no value exits 2 with the usage and appends nothing. The line is role `orchestrator`, plus `ts`, `kind`, `issue`, `pr` (null when not given) and `body` (null when empty). The body is cut to 500 bytes on a character edge and stored as a JSON string only; nothing in it is run. It follows the same `events.enabled` / `events.path` rules and never blocks. Two call sites record one themselves, when they run with no `TALOS_ROLE` (not in a stage session) and no `TALOS_RUN_STARTED` (not inside `talos.sh run`), and make no provider read for it: a succeeded `pipeline-vcs.sh post-approval` (`approval-posted`, with its `--pr` and `--issue` when passed) and a succeeded `label-issue` / `label-pr --remove pipeline:blocked` (`unblocked`, with the issue or the PR). No cost view or the project map's Stuck state counts it; `pipeline-events.sh list --event hand_note` shows it. The `approval-posted` note a `post-approval` writes also carries `stage`, the role it stamped (`reviewer`, `security`, `qa`, `docs` or `adversarial`); its `role` stays `orchestrator`. `pipeline-hooks.sh hand_note --role R` sets it, and a role outside those five exits 2.

**Hand events (`"source": "hand"`).** A repository driven by a person (a coordinator session that dispatches the role agents itself and never calls `talos.sh prompt` or `talos.sh done`) has no stage, role or `merged` events, so the project map, the status line and the spend views would show it empty. The verbs such a person still calls write the events they prove, marked `"source": "hand"` so a view can tell them from a stage's own. They are written only with no `TALOS_ROLE` and no `TALOS_RUN_STARTED` (no stage session, not inside `talos.sh run`, where `done` and the run already write them), so an event is never written twice:

- `pipeline-vcs.sh post-approval <pr> <role>`, once the stamp is confirmed, writes a role event (`event` and `role` are `<role>`) with `issue`, `pr`, `sha` (the head the marker stamped) and the verdict the role's label means: `reviewer` `APPROVED`, `security` `CLEAR`, `qa` `PASS`, `docs` `pass`, `adversarial` `approve`. A failed stamp writes nothing. The issue is `--issue N`, else the `N` of the PR's head ref `<type>/issue-<N>-<slug>` (one `pr-head-ref` read); with neither, no event is written.
- `pipeline-vcs.sh ready-pr <pr> [--issue N]` and `draft-pr <pr> [--issue N]`, when they succeed, write a `pr-opened` event (role `orchestrator`, `issue`, `pr`), with the issue found as above, unless the log already has a `pr-opened` event for that PR (from any source). The provider never sees `--issue`.
- `pipeline-notify.sh merged <ref> <message>` writes a `merged` event (role `orchestrator`) with `issue` the digits of `<ref>` and `pr` from `PIPELINE_PR`, else the `PR #N` / `pull/N` of the message, unless the log already has a `merged` event for that PR. It is written before the `notifications.events` filter, so it does not depend on a configured sink.

The events follow the `post_stage` shape (`ts`, `repo`, `summary` empty, the cost fields null). They come from `pipeline-hooks.sh hand_event <event> <role> <issue> [--pr N] [--sha S] [--verdict V] [--once]` (`--once` skips an event whose name the log already holds for the PR; an unknown event, a role that does not match it, or a non-digit number exits 2 and appends nothing), which runs no `hooks.post_stage` command. All of them follow the `events.enabled` / `events.path` rules, and a failure to write one never changes the verb's exit code or stdout. The project map reads them like a stage's events: the review, QA and docs steps are done, and the issue is merged once `merged` is logged.

**Hand-driven subagent usage (`usage` events).** A coordinator session that dispatches `talos:developer`, `talos:qa` and the other stage agents as Claude Code subagents never runs `talos.sh run`, so no stage records its tokens and the map, `cost` and the status line would read 0. Claude Code keeps each subagent's transcript, and `pipeline-events.sh import-usage (--transcript F... | --session-dir D... | --projects-dir D...) [--since DATE] [--repo owner/name] [--dry-run]` turns each into one `usage` event in the events log of the repository the subagent worked on (`scripts/talos-usage.py`; the per-message-id sums are `pipeline-spend-format.py`'s `transcript_usage`, the measure the status line uses). `--transcript` names `agent-<id>.jsonl` files, `--session-dir` a session's `subagents/agent-*.jsonl`, `--projects-dir` every session under a Claude config's `projects/` directory, and `--since` skips a transcript whose last message is older. The transcripts and their `agent-<id>.meta.json` are read-only, parsed as JSON only; nothing in a brief is run or used as a path, and only events logs are written.
- **Repository:** the candidates are the slugs in `${TALOS_HOME:-~/.talos}/maps/index.json`, plus `--repo` (rooted at the current checkout when it is not in the registry). A transcript belongs to the one slug its brief names (the exact `owner/name` text), else to the slug whose registry `root` holds the subagent's `cwd`, a linked worktree of that checkout included. No slug or several: `skipped`, counted as `no-repo`. The line goes to that root's log under the usual `events.enabled` / `events.path` rules, through an append under an exclusive `flock`.
- **Role:** the meta file's `agentType` without `talos:` when it is a Talos role (`validator`, `pm`, `planner`, `developer`, `qa`, `reviewer`, `security`, `docs`, `adversarial`), else the brief's leading `You are the <ROLE>` when that is one, else `other` (work an agent did on the issue outside a Talos role: it still counts as the issue's spend).
- **Issue:** the first `(#N)`, `issue #N` or `closes #N` of the brief; else a `#N` of the meta `description` or the brief's first 600 characters that is an issue of the log; else a `#N` that is a PR of the log, mapped to its issue (and recorded as `pr`). None: `skipped`, counted as `no-issue`.
- **The event:** `{"event":"usage","role","issue","pr","repo","model","runner":"claude","duration_s","tokens","tool_uses","input_tokens","output_tokens","cache_write_tokens","cache_read_tokens","agent_id","source":"transcript","ts"}`, the shared keys in `post_stage`'s order and with its value rules (integers are JSON numbers, a missing figure is `null`). `tokens` is input + output + cache write over unique message ids; `ts` is the transcript's last message, `duration_s` runs from its first to its last, `tool_uses` counts the `tool_use` blocks. Every cost view counts it like a stage event's tokens (`cost`, the status line, the map's tiles, per-issue tokens and Top spend); it is not a stage step, an Activity row or a verdict, and it never clears a Stuck issue.
- **Once only:** a transcript whose `agent_id` already has a `usage` event in that log is `seen`, so a re-run and the hook below never double count. A stage that `talos.sh run` launches records its tokens in `stage_complete` and runs as its own `claude -p` process, not as a subagent, so the hook never sees it.
- **Output:** one line, `imported=<n> skipped=<n> (no-repo=<n> no-issue=<n> seen=<n> not-subagent=<n>) tokens=<sum>` (`skipped` also holds a `--since` skip, a transcript with no usage and a log that cannot be written); `--dry-run` prints the same line and writes nothing. An unknown option, a missing value or no source exits 2 and writes nothing.

**The plugin's `SubagentStop` hook.** The Talos plugin ships `hooks/hooks.json`, which registers `scripts/talos-usage-hook.sh` for `SubagentStop`. It reads the hook payload (`agent_type`, `agent_transcript_path`, `agent_id`; the fields of the Claude Code hooks reference) and, only when `agent_type` is a Talos role (with or without the `talos:` prefix; every other agent, Claude Code's own included, is ignored), runs the same import for that one transcript. With no `agent_transcript_path` it falls back to the subagent of the payload's `transcript_path` session (the file named by `agent_id`, else the newest `subagents/agent-*.jsonl`). It never blocks or fails the session: always exit 0, nothing on stdout, at most one stderr line, no network call, and it gives up after 1.5 s. `TALOS_USAGE_HOOK=0` turns it off; disabling the plugin's hooks as Claude Code documents does too.

`talos.sh run` records how each blocking review finding of the reviewer, security and adversarial stages ended, as one `finding_outcome` line per finding, through `pipeline-hooks.sh finding_outcome <role> <issue> --pr N --prev-file F --now-file F [--reply-file F]` (`<role>` is `reviewer`, `security` or `adversarial`; any other role, a missing or non-digit `--pr`, issue or PR, or a missing `--prev-file` / `--now-file` exits 2 and appends nothing). A finding is a `- [Important] <path>:<line> — <text>` line of the stage's final message (the em dash is part of the format); `Nit`, `Pre-existing` and every other line are ignored, and the first 20 findings of a call are kept. The line is role `orchestrator` (no cost view counts it), plus `ts`, `stage` (the reviewing role), `issue`, `pr`, `finding` (`<path>:<line>`), `text` (cut to 200 chars), `outcome` and `note` (the marker's reason cut to 200 chars, else null), in the stage's order. The outcome is the first rule that applies: (1) the developer's fix-round reply holds a marker for the finding, `wrong`, `intentional` or `not-worth-it` (the marker wins whether or not the stage repeated the finding); (2) no `Important` finding of the stage's next message cites the same `<path>` (any line, since a fix moves lines), `fixed`; an `APPROVED` / `CLEAR` message with no findings makes every unmarked finding `fixed`; (3) otherwise `unclassified`, never a guess. The developer writes the marker at the start of a line of its fix-round final message, one per finding: `FINDING <path>:<line> <wrong|intentional|not-worth-it>: <reason>`, with `<path>:<line>` equal to the stage's citation byte for byte; a marker that matches no previous finding, an unknown outcome word, or a second marker for the same finding (the first wins) is ignored. The driver keeps the data in the run's scratch dir (the failing stage's message as `findings.<pr>.<role>`, the fix round's final message as `dev-reply.<pr>`) and calls the verb on that role's next `APPROVED`, `CLEAR`, `CHANGES` or `FINDINGS` (a `RESTAMP_*` verdict is skipped), so it makes no provider read. A run that ends between a finding and the next round records no outcome, and nothing is kept across runs. It follows the same `events.enabled` / `events.path` rules and never blocks; no cost view or the project map's Stuck state counts it; `pipeline-events.sh list --event finding_outcome` shows it.

`pipeline-events.sh scoreboard [--since YYYY-MM-DD] [--repo NAME] [--json]` summarises the log per repo and per ISO week. It writes nothing and reads the events log, plus the provider for two columns (`reverts`, `fix_forwards`) on this on-demand run only: `talos.sh run` and the other `pipeline-events.sh` verbs make no provider call. Rows are `(repo, week)` pairs with at least one merged run, `run_end`, `finding_outcome`, revert or fix-forward, sorted by repo then week. It reads the events like this:
- **Merged run:** a `merged` event (role `orchestrator`, `pr` set), counted once per `(issue, pr)`, in the ISO week (UTC, `YYYY-Www`) of its `ts`. Its fix rounds and tokens belong to that week.
- **Hands-free:** a merged run whose issue has no `hand_note` event anywhere in the log.
- **Fix rounds** of a merged PR: its `developer` events (`event` `developer`, `pr` equal), minus 1, never below 0. `stage_attempt`, `stage_start` and orchestrator events are not counted.
- **Tokens** of a merged PR: the sum of `tokens` (null counts 0) over the events with that `pr` whose role is not `orchestrator`, the rule of `cost --markdown`'s `This PR`. `tokens_unrecorded` counts the row's merged PRs with no non-null `tokens`, so an untracked PR is not read as a real zero.
- **Run ends:** `run_end` events by `reason` (null reads `none`), in the week of their own `ts`. **Finding outcomes:** `finding_outcome` events by `stage` then `outcome`, likewise.
- **Reverts** (#800): a commit on the base branch (`base_branch`, else the provider's default branch) whose subject starts `Revert "`; its PR is the last `#<n>` in the subject. **Fix-forwards:** an issue or PR, of any state, with a `**Regresses:** #<pr>` line in its body; its PR is the number on that line. Either counts only when that number is a PR with a `merged` event (role `orchestrator`) in the log, once per distinct PR, in the week of the earliest commit, issue or PR naming it (so a fix issue and its fix PR both carrying the line count once), in the repo of that PR's merged event. `--repo` and `--since` filter them like the other columns. A `(repo, week)` that has only a revert or a fix-forward still gets a row.
- **Provider reads:** the scoreboard calls `pipeline-vcs.sh list-default-commits` and `list-regresses` once each, with `--since` set to the given `--since`, else to the date of the oldest `merged` event. A log with no `merged` event makes no read and both columns are `0`. A failed read (the verb exits non-zero, prints bad JSON, or the provider is `file`) prints one note on stderr naming the read and the exit stays 0; that column is unknown for every row, `?` in the table and `null` with `--json`, never `0`. The other column is unaffected.
- **Repo** of an event: its `repo`; an event without one (`hand_note`, `finding_outcome`, `stage_start`) takes the `repo` of the first event of the same issue that has one, else `-`. `--repo NAME` keeps the rows whose repo equals `NAME` exactly. `--since` (UTC) keeps the merged, `run_end` and `finding_outcome` events whose `ts` date is on or after it; the lookups above (developer events, tokens, hand notes) are not filtered by it. A `--since` that is not a real `YYYY-MM-DD` date, or an option with no value, exits 2 with the usage and prints nothing.

The default output is a tab-separated table with the header `repo week merged hands_free fix_rounds_per_pr tokens_per_pr run_ends finding_outcomes reverts fix_forwards` (the last two are counts, or `?` when unknown). `fix_rounds_per_pr` (one decimal) and `tokens_per_pr` (whole number) are the row totals divided by `merged`, `-` when `merged` is 0; `run_ends` is `reason:n` and `finding_outcomes` is `stage/outcome:n`, each sorted and joined by `,`, `-` when empty. `--json` prints one object, `{"rows": [{"repo", "week", "merged", "hands_free", "fix_rounds", "tokens", "tokens_unrecorded", "run_ends": {reason: n}, "finding_outcomes": {stage: {outcome: n}}, "reverts", "fix_forwards"}]}`, with totals instead of per-PR means (`reverts` and `fix_forwards` are integers, or `null` when unknown). A missing, empty or all-malformed log prints the header only (`{"rows": []}` with `--json`), exit 0; a malformed line is skipped with one note on stderr, as `list` does.

The two provider reads are read-only `pipeline-vcs.sh` verbs, on `github`, `github-api`, `gitlab` and `azure`; `file` prints a note and exits 1. Both take `[--since YYYY-MM-DD]` and honour `--dry-run`. `list-default-commits` prints `[{"sha", "subject", "date"}]` for the base branch's commits, newest first (`subject` is the first line of the message). `list-regresses` prints `[{"number", "kind", "date", "regresses"}]` (`kind` is `issue` or `pr`, `date` the creation time), one entry per `**Regresses:** #<n>` line in the body of an issue or PR of any state, and no body. The line is `**Regresses:**` at the start of a line, whitespace, `#<digits>`, case-sensitive, anything after the number ignored; `**Regression:**` (the regression-test file line of `pipeline-criteria.sh`) never matches. A read that hits its page cap (20 pages; on Azure the 20000-work-item ceiling too) exits 1 with one note and prints no partial list. The PM and developer prompts tell the agent to put `**Regresses:** #<pr>` on its own line in the spec and the PR body when the work fixes a regression a Talos-merged PR introduced.

```bash
bash scripts/pipeline-events.sh path
bash scripts/pipeline-events.sh list [--issue N] [--role R] [--event E] [--last K] [--json]
bash scripts/pipeline-events.sh tail [--issue N]    # list --last 20
bash scripts/pipeline-events.sh note --issue N [--pr M] --kind K [--body-file F|-]   # append a hand_note
bash scripts/pipeline-events.sh scoreboard [--since YYYY-MM-DD] [--repo NAME] [--json]   # per repo and ISO week
bash scripts/pipeline-hooks.sh finding_outcome <role> <issue> --pr N --prev-file F --now-file F [--reply-file F]   # append finding_outcome events
```

Output is oldest first, tab-separated (`ts`, `event`, `role`, `issue`, `pr`, `verdict`, `summary`) or JSON lines. Malformed lines are skipped.

### The eval set

`bash scripts/pipeline-eval.sh` replays the reviewer, security or QA stage against stored cases and scores it, so a prompt, tool or model change can be measured before it is merged. **Run it on demand, before merging a change to `agents/`, `templates/prompts/` or model routing**, and compare the result with the last run. Nothing runs it for you: `talos.sh`, the hooks and the skills never call it, a run is never in the background, and it appends nothing to the events log. Each case is a full stage run, so keep the set small (about 10 cases).

A case is a merged PR that was later reverted or fixed forward (a **bug** case, with the file and line of the real bug) or a known-clean merged PR (a **clean** case). A person confirms every case: nothing adds one automatically.

```bash
bash scripts/pipeline-eval.sh candidates                                  # merged PRs that were reverted or fixed forward
bash scripts/pipeline-eval.sh add --pr N --issue I --role reviewer|security|qa (--bug <path>:<line> | --clean) --confirmed-by NAME
bash scripts/pipeline-eval.sh list                                        # id, role, kind, bug location, confirmed_by
bash scripts/pipeline-eval.sh run [--role R] [--max-cases N] [--tolerance N]
bash scripts/pipeline-eval.sh compare [--role R] [A B]
```

- **`candidates`:** the PRs with a `merged` event in the events log that a `Revert "..."` commit or a `**Regresses:** #<pr>` line names (the scoreboard's rules), one per line as `<pr>`, a tab, then `revert` or `fix-forward`; PRs already in a case are left out. It reads the provider through `list-default-commits` and `list-regresses`; a failed read exits 1.
- **`add`:** snapshots `pipeline-vcs.sh diff-pr N` and the spec (the body of the newest `**PM spec:**` comment of issue `I`, else the issue body), so a replay never reads the provider. Exit 2, nothing written, when `--bug` names a path that is not in the diff, an option is missing or has no value, neither or both of `--bug` and `--clean` are given, the role is unknown, or the case exists.
- **Layout:** `<git common dir>/talos/eval/cases/<role>-pr<N>.json` (the directory of `events.jsonl`, outside every git tree, so a target repo has its own set) holds `id`, `repo`, `pr`, `issue`, `role`, `kind` (`bug` or `clean`), `bug` (`{"file", "line"}`, null for clean), `confirmed_by`, `added`, `diff` and `spec`. `runs/<UTC timestamp>-<role>.json` holds `role`, `model` (from `pipeline-agent.sh --resolve`), `cases` (`case`, `kind`, `result`, `false_alarms`), `found`, `bugs`, `false_alarms` and `score`.
- **`run`:** feeds each case to `pipeline-agent.sh <role> -` as a prompt holding the spec and diff, telling the stage to review only that text, post nothing, change no label, run no tests, and end with one `- [Important] <path>:<line> — <text>` line per blocking finding. Only those lines of the final message are scored. It prints a table (`case`, `kind`, `result`) and one `score <role>: <found>/<bugs> <percent> false_alarms=<k>` line per role with cases, and saves one run file per role. More selected cases than `--max-cases` (default 10) exits 2 and runs nothing.
- **Matching rule:** a finding is **found** when its path equals the case's bug file and its line is within `--tolerance` (default 5) lines of the bug line; otherwise the bug case is `missed`, as it is when the stage run fails. On a clean case each `Important` finding is a **false alarm** (`false-alarm xK`; `clean` when none; `error` when the stage run failed). Extra findings on a bug case are neither found nor false alarms. The **score** is `found` over the bug cases as a whole percent (rounded down; `n/a`, saved as null, with no bug case); false alarms are reported beside it, never folded into it.
- **`compare`:** prints found/bugs, false alarms and score of two saved runs (default: the two newest of the role, or of the newest run's role) and the delta; exit 1 when the later run has a lower score or more false alarms, else 0; fewer than two runs exits 2.

### The bench suite

`talos.sh bench --suite <file>` replays one suite's tasks at pinned commits under several configurations and prints one comparison table, so a profile, prompt or routing change can be measured on the same task. Each configuration x task is a real stage run in a throwaway worktree; it is on demand only and touches neither the queue nor the events log.

A suite is a JSON object:

```json
{"stage": "developer",
 "configurations": [{"name": "sonnet", "profile": "default"}, {"name": "haiku", "profile": "fast"}],
 "tasks": [{"id": "issue-1296", "prompt": "tasks/1296.md", "base": "<40-hex sha>", "verify": "bash tests/run-tests.sh"}]}
```

- `stage` (required): `developer` or `reviewer`. One stage per suite.
- `configurations` (required, non-empty): each `{"name", "profile"}`; `name` is unique and matches `[A-Za-z0-9._-]+`, and an optional `profile` is exported as `TALOS_PROFILE` for that configuration's runs.
- `tasks` (required, non-empty): each `{"id", "prompt", "base", "verify"}`; `id` is unique, `prompt` is a file whose text goes to the stage on stdin (a relative path resolves against the suite file's directory), `base` is a full 40-hex commit SHA, and an optional `verify` is a shell command run in the worktree after a stage that exits 0.

An unknown or missing key, an empty list, a duplicate configuration name or task id, a malformed `base`, an unreadable suite or prompt file, or an unknown `stage` prints one `bench: <reason>` line on stderr and exits 2, creating no worktree.

For every configuration x task, in configuration order then task order, `bench` creates a detached worktree of this repository at `<git common dir>/talos/bench/<run-id>/<configuration>/<task>` checked out at the task's `base`, runs `pipeline-agent.sh <stage> -` in it with the prompt on stdin (and `TALOS_PROFILE` when the configuration names a profile), runs `verify` with `bash -c` when the stage exits 0, and records `cost` (the token count of the stage's last numeric `talos:usage ... tokens=<n>` line, `n/a` when none) and `time_s` (whole seconds in the stage and verify). A worktree that cannot be created (an unknown SHA, a locked path) is one `error=base-sha` row and the remaining rows still run. The suite never claims a lease, takes a lane, writes an event, changes a label or touches the operator's checkout; every worktree and the run directory are removed on exit, including after a failure or interrupt, then `git worktree prune` runs.

The output is only the table on stdout, tab-separated, header first:

```
configuration	task	outcome	cost	time_s
```

`outcome` is `tests=pass`, `tests=fail`, `stage=ok`, `stage=fail` or `error=base-sha`. The exit status is 0 when the suite is valid and every row was attempted (a failed row is still a result), 1 when the repository state cannot be read, and 2 for usage or an invalid suite.

### Scorers

Scorers grade a completed stage with an independent LLM judge. They are advisory: a score never blocks a merge and never changes a gate. Each scorer is a directory `scorers/<slug>/` (slug `[a-z][a-z0-9-]*`) in the repository holding `rubric.md` (the rubric text) and `scorer.json`:

```json
{"roles": ["developer", "qa"], "labels": {"excellent": 1, "good": 0.75, "weak": 0.25, "bad": 0},
 "pass_score": 0.7, "sample": 100, "merged_only": false, "judge_profile": "judge"}
```

- `roles`: the non-empty list of stage roles it grades.
- `labels`: every label the judge may return, each with a score in 0..1. `pass_score` is in 0..1 and the event records `pass` as `score >= pass_score`.
- `sample`: an integer percentage 0..100. `0` never runs, `100` always does, and 1..99 runs when a uniform draw is below the percentage.
- `merged_only` (default false): run only when `find-pr <issue> merged` names a PR; otherwise skip with `reason=not-merged`.
- `judge_profile`: an existing `agents.profiles` entry. The judge runs on it, independently of the profile the graded stage ran under, so it can be a different model.

`talos.sh score <issue> [--role R] [--scorer S]` is the only entry point (it is not wired into a default `post_stage` hook). `--role` defaults to the `stage` of the issue's handoff; without `--scorer` every scorer whose `roles` contains the role runs, in slug order. The PR is the first `find-pr <issue> all` result (none: `score: skipped reason=no-pr`), the diff `diff-pr <pr>` bounded to 200000 bytes with a truncation note, the spec `view-issue <issue> --spec`, and the handoff `pipeline-worktree.sh handoff <issue>` when valid (absent: an empty section, not a skip). The judge is `TALOS_PROFILE=<judge_profile> pipeline-agent.sh scorer -` (`agents/scorer.md`), given the rubric, spec, handoff and diff as data between `BEGIN_DATA_<token>` / `END_DATA_<token>` lines (the token is random and cannot occur in the text) and told to end with exactly one line `SCORE: <label> | <one-line rationale>`; the last such line is read and the rationale collapsed to one line and cut to 200 characters.

A run prints one `score: <slug> label=<label> score=<score> pass=<true|false>` line. A missing, unreadable or invalid `scorer.json` or `rubric.md` prints `score: skipped reason=scorer-invalid (<detail>)`; a missing `SCORE` line, an unknown label or a non-numeric or out-of-range score prints `score: skipped reason=judge-answer-malformed`, and a failed judge process `score: skipped reason=judge-failed`. Every skip records nothing and exits 0: a malformed scorer or judge answer never fails the issue.

A scored run appends one `scorer` event (`pipeline-hooks.sh score_event`) with role `orchestrator`, and `event` `scorer`: `issue`, `pr`, `repo`, `sha` (null), `verdict` (the label), `summary` (the rationale), `details` (empty), `attempt` / `duration_s` / `tokens` / `tool_uses` null, `model` and `runner` (the judge's), `scorer` (the slug), `score`, `pass`, `stage_profile` (the profile the stage ran under, `none` when none) and `ts`. It follows the `events.enabled` / `events.path` rules and never blocks; no cost view counts it as a stage run.

`cost --summary` reads the `scorer` events apart from the cost rows and, after `Total:` (and after `Pools:` when present) and before the session line, appends one line per stage profile, sorted by profile:

```
Scores: <stage_profile> avg=<0.xx> n=<k>
```

`avg` is the mean score to two decimals and `n` the number of scorer events; no scorer event adds no line.

### Spend

Talos records tokens, never a price. Sources: on the native path the orchestrator passes the completion notification's usage to `talos.sh done --tokens --tool-uses --duration-s [--model]`; on the adapter path `pipeline-agent.sh` records the claude runner's usage (`agents.capture_usage`, default true; input + output + cache creation, cache reads excluded) and a `custom` runner's sidecar file `$TALOS_USAGE_FILE` (`{"tokens":N,"tool_uses":N,"model":"..."}`, every key optional). Other runners report nothing. A missing figure is `unrecorded`, shown as such and never as 0; totals read `(+K unrecorded)`.

`tokens` (and so every total and the budget) is fresh input + output + cache write. Cache reads are not in it: they are their own number, next to the total, on every surface below. Only the claude adapter runner records the split; codex, gemini, antigravity, pi, a sidecar and a native subagent total (`talos.sh done --tokens`) show the cache figures as `unrecorded`.

```bash
bash scripts/pipeline-events.sh cost [--issue N] [--pr M] [--json]   # per issue and role
bash scripts/pipeline-events.sh cost --issue N [--pr M] --line       # one line
bash scripts/pipeline-events.sh cost --issue N [--pr M] --markdown   # PR comment body
bash scripts/pipeline-events.sh cost --summary --issue A [--issue B] # end-of-run block
```

The table has `unrecorded` and `restamp` (delta re-review) columns per issue and role, then `input_tokens`, `output_tokens`, `cache_write_tokens`, `cache_read_tokens` (each the sum over the events that carry it; `unrecorded` in the table and `null` in `--json` when none does) and `cache_unrecorded` (events with no cache read); `ci_runs`, when present, stays last. `--line`, `--markdown` and `--summary` are exclusive (exit 2) and leave out `orchestrator` rows. In `--markdown` the model cell also names the effort when the row's runs recorded one (`opus · high`; mixed ones as `high ×2, low ×1`); runs with none are not counted, and a row with none shows the model alone.

With `agents.claude_api_credits` ([Monthly API credits](#monthly-api-credits)) a stage event carries `pool` (`api` or `plan`; `post_stage --pool`). When at least one event in scope has one, the table and every `--json` row and the total gain, after `cache_unrecorded` and before `ci_runs`: `api_tokens`, `api_cache_read_tokens`, `plan_tokens`, `plan_cache_read_tokens` (plain sums over the events of that pool, a missing figure counting 0) and `pool_unrecorded` (events with no pool, or any other value; `orchestrator` rows are left out of the total's count). `--markdown` (after the `This PR` line, or the TOTAL row when there is none) and `--summary` (after `Total:`) then print one line, and `--line` is unchanged:

```
Pools: API credits 1.50M (cache read 48.00M), plan 300k (cache read 2.00M) (+2 unrecorded)
```

`(+K unrecorded)` counts the stage runs with no pool. With no pool-carrying event every form prints exactly what it did.

| Form | Cache reads and writes |
|---|---|
| `--line` | ends ` · cache read <R> (not in total), cache write <W> (in total)`, before any budget suffix; `(not in total, +K unrecorded)` when K events have no cache read; ` · cache reads unrecorded` when none has. The breakdown is cut to keep 200 characters, never this part |
| `--markdown` | `cache write` and `cache read` columns after `tokens` (`<sum>`, `<sum> (+K unrecorded)` or `unrecorded`); `This PR (#M): <T> (<n> tokens, cache reads not included) · cache read <R>, cache write <W>`; the footer says what `tokens` and TOTAL are made of |
| `--summary` | the same two columns; `Total: <T> (cache reads not included) · cache read <R>, cache write <W>`; then one `Scores:` line per stage profile ([Scorers](#scorers)); then the session line |

`cost --summary` ends with the orchestrating session's own usage, read from the transcript that `TALOS_TRANSCRIPT_PATH` names (an absolute path ending `.jsonl`, a regular file, not a symlink; that file only, each message id counted once with its last figures; the last 64 MB of a larger file, marked `(partial: transcript over 64 MB)`):

```
Orchestrator session: 412 calls, cache read 48.20M, cache write 1.20M, output 310k
Orchestrator session: not available
```

The second line is printed when the variable is unset, empty, or names anything else.

Where it shows: the `spend=` line after each stage; one comment per PR, edited in place (marker `<!-- talos:spend -->`), written when `comments.enabled` is true and `spend.comment` is not false, on GitHub and Azure DevOps, public on a public repo; and the `cost=` lines of `talos.sh summary` at the end of a `/talos:pipeline` session (the session line included; a bare `talos.sh run` does not call it). A failed comment write is one `spend-upsert-failed` warning, never retried.

### Budget guard

Off unless `limits.tokens_per_issue` is a positive integer. `limits.warn_at` (default 0.8) sets the warn state. `gate fix-round` checks before each developer fix round (never a first pass, re-stamp or merge); only recorded tokens count, and cache reads never do (`used` is the `tokens` sum).

```bash
bash scripts/pipeline-budget.sh check --issue N [--json]
# talos:budget ok|warn|exceeded issue=N used=.. limit=.. effective=.. pct=.. unrecorded=..
```

Exit 1 means exceeded (0 for ok, warn, unknown and guard off), so a `set -e` caller must capture the code. Exceeded sets `pipeline:blocked` on issue and PR and records `budget-blocked`. Each such event grants one more full limit: effective limit = limit x (1 + grants). Remove the label to continue, or raise the key.

### The status line

`scripts/talos-status.sh --line` prints one line from the events log, offline and free of model tokens, always exit 0:

```
talos #7 stage: qa ●●●●◐○ 3.41M · cache read 48.20M · profile: local · dashboard ↗ · board ↗
talos idle · profile: claude · dashboard ↗ · board ↗
```

With no active issue (no log, an empty log, a merged issue or an `events.path` that leaves the git common dir) it prints `talos idle` in a repo that has a Talos config (a `talos.pipeline.json` at the git toplevel or in `${TALOS_HOME:-~/.talos}`), and nothing in a repo without one or outside a git repo.

**Links.** `dashboard ↗` and `board ↗` are [OSC 8](https://gist.github.com/egmontkob/eb114294efbcd5adb1944c9f3cb5feda) hyperlinks, offline like the rest of the line (no `gh` or `curl` call). The `board` part is left out when it has no target; the `dashboard` part is always there — as a link when a server recorded itself, as `dashboard ↗ starting` (a link to the saved address) or `dashboard: starting` on the draw that started one, as `dashboard: port <N> busy` when a pinned `dashboard.port` ([Pinning the port](#pinning-the-port)) is held by something else (#1296), and as the command that starts one when autostart is off or the pinned value is invalid:

- `dashboard ↗` opens the project's page on the one served dashboard: `http://127.0.0.1:<port>/map/<file>?t=<token>`, where `<port>` and `<token>` come from `<TALOS_HOME>/ui.json` — the record `talos.sh ui` writes while it listens ([`talos.sh ui`](#talossh-ui)) — and `<file>` is the entry for this repo in `<TALOS_HOME>/maps/index.json` (the registry `talos-map.py` writes, [Project map](#project-map)), used when it names a page that exists. With no entry naming a page the link is the fleet view `/` on the same server. With no record that passes the gate — no server running, a stale one, a file the gate rejects — the status line starts one, in a checkout that carries its own `talos.pipeline.json` (#1287): it runs `talos.sh ui --no-open --repo <toplevel>` in a new session (detached, its stdin and output discarded, so the draw still returns at once) and prints `dashboard: starting` for that line; the next draw finds the record that server wrote and links it. When `<TALOS_HOME>/ui.bind.json` passes the same gate as the record, that draw already knows the address the server will answer on and prints `dashboard ↗ starting` as a link to it instead: the project's map page, or the fleet view when the registry names no page (#1338), with no saved address or one the gate rejects leaving the plain `dashboard: starting`. Before starting anything the draw checks a pinned `dashboard.port` (#1296, read from the user-level file as the server reads it): when something other than a Talos dashboard holds that port, the part is `dashboard: port <N> busy` and nothing is started, and a value the server would refuse (not an integer 1024–65535) starts nothing either and leaves the plain `dashboard: talos.sh ui`. The port and token come back with it: the server saves them in `<TALOS_HOME>/ui.bind.json` and reuses them on the next start, so the link a terminal already shows keeps working across an idle exit ([`talos.sh ui`](#talossh-ui)). One start at a time — `<TALOS_HOME>/ui.start.lock` (0600, ignored once older than 30 s) means simultaneous draws start one server, not one each, and a draw that finds the lock fresh prints `dashboard: starting` (or the saved-address link above) without starting anything itself. `dashboard.autostart: false` turns the start off entirely, and the part is the plain text `dashboard: talos.sh ui` as it was before (#1237) — as it is in a checkout without its own `talos.pipeline.json`, where nothing is started either. Either way the status line links no page on disk: the link is always a live server's URL.
- `board ↗` opens `board.url` when it is an `http(s)` URL (any provider). Without it, Azure DevOps builds `<vcs.azure.org_url>/<vcs.azure.project>/_boards/board/t/<board.azure_team>/<board.azure_board>` (each part percent-encoded; all four keys must be set) and GitLab builds `<repo web URL>/-/boards` from the origin remote (credentials and `.git` dropped, subgroups kept). A GitHub repo has no derived link: set `board.url`. `board.enabled: false` removes the part.
- `TALOS_STATUSLINE_LINKS=0` prints the line without the link parts (and so without any escape byte); any other value or none shows them.

OSC 8 links are clickable in iTerm2, Kitty, WezTerm and other OSC 8 terminals; Terminal.app shows the text with no link; tmux strips OSC 8 unless hyperlinks are allowed (`set -ga terminal-features "*:hyperlinks"`). A terminal that prints the escape codes literally needs `TALOS_STATUSLINE_LINKS=0`.

Fields: issue, the running (else first pending) stage as `stage: <name>`, one dot each for validator, pm, developer, review (reviewer, security, adversarial), qa, merge (`●` done, `◐` running, `○` pending), the issue's token total, then the cache reads, which are not part of that total: the `cache_read_tokens` of the issue's events plus, while a stage runs, the transcript's cache reads since it started. With no such figure the ` · cache read` part is absent, never 0. Then `profile: <name>`, the profile this checkout resolves, as plain text (it prints with `TALOS_STATUSLINE_LINKS=0` too): `TALOS_PROFILE`, else the user file's `projects.<slug>.agents.profile` (`<slug>` is the map registry entry naming this checkout), else the repo file's `agents.profile`, else the user file's `agents.profile` -- each layer replaces the one below, a non-string or empty value means no profile, and with none resolved there is no segment. A role turned off in `roles.*` has no dot, nor has a validator or pm that never ran once a later stage has. The issue is the current branch's (`fix|feat/issue-N-...`), else the newest event's; a merged issue is no longer active (the idle line). A stage runs from its `stage_start` event until its finishing event (6 hours at most). While it runs, the total adds usage read from the harness transcript (`transcript_path` on stdin, plus subagent transcripts). Config read: `roles.*`, `events.path`, `board.enabled`, `board.url`, `board.azure_team`, `board.azure_board`, `dashboard.autostart`, `dashboard.port`, `vcs.provider`, `vcs.repo` (else `repo`), `vcs.azure.org_url` and `vcs.azure.project` from `talos.pipeline.json` over `${TALOS_HOME:-~/.talos}/talos.pipeline.json`, and `agents.profile` from the same two files (the user file's `projects.<slug>` section included) with `TALOS_PROFILE` over them. The run is cut off after `TALOS_STATUS_TIMEOUT_S` seconds (1 to 10, default 3). `TALOS_STATUS_DEBUG=1` says on stderr why nothing printed.

`install.sh --global` with the Claude adapter sets `statusLine` in `~/.claude/settings.json` (`$CLAUDE_CONFIG_DIR/settings.json`) to `bash <TALOS_HOME>/scripts/talos-status.sh --line` (shell-quoted when the path needs it). `/talos:setup` runs the same `scripts/talos-statusline.sh wire`. By hand:

```json
{"statusLine": {"type": "command", "command": "bash ~/.talos/scripts/talos-status.sh --line"}}
```

**An existing status line is chained, not replaced.** Claude Code has one `statusLine` slot (a plugin cannot set it), so with a foreign `statusLine` command the installer:

- saves the original `statusLine` object verbatim to `${TALOS_HOME:-~/.talos}/statusline-previous.json`;
- writes `${TALOS_HOME:-~/.talos}/statusline-chain.sh` (mode 0700, like the backup: it embeds your original command) and sets `statusLine.command` to `bash <that file>`; `type`, `padding` and every other field stay.

The wrapper reads Claude's JSON from stdin once and runs your original command (`sh -c`) and `talos-status.sh --line` side by side with that same JSON. Claude Code shows every output line as a row ([status line docs](https://code.claude.com/docs/en/statusline), "Display multiple lines"), so it prints your original rows and the Talos line as the last row. Each part has its own timeout, `TALOS_STATUSLINE_TIMEOUT_S` seconds (1 to 10, default 2), and its own failure: a part that fails, hangs or prints nothing is left out and the other still shows; the wrapper always exits 0.

| Starting `statusLine` | `install.sh --global` does |
|---|---|
| none | wires `talos-status.sh --line` directly |
| Talos's own command | unchanged, or pointed at the installed copy |
| your command | chains it (above) |
| the chain wrapper | rewrites the wrapper from the backup in place; `settings.json` and the backup are not touched, nothing is wrapped twice |
| a command naming `statusline-chain.sh` that is not the wrapper | left unchanged, one notice (reserved) |
| no `command` (not a command status line), or a `settings.json` that does not parse | left unchanged, with a notice |

`--no-statusline` skips the whole step for every harness (one line says so; nothing is written). `--statusline-undo` (implies `--global`, does nothing else) puts `statusLine` back to exactly the saved value, deletes the wrapper and the backup, and says `nothing to undo` when there is nothing Talos-owned. When `statusLine` runs Talos's own command, or the backup is unusable, undo removes the `statusLine` key instead; a reserved command is left as it is.

Talos reads, writes and deletes exactly two files, the wrapper `<TALOS_HOME>/statusline-chain.sh` and the backup `<TALOS_HOME>/statusline-previous.json`; a file or backup anywhere else is never looked at. A `statusLine` command is the wrapper when some word of it (a leading `~`, `$HOME`, `${HOME}`, `$TALOS_HOME` or `${TALOS_HOME}` expanded) resolves to that wrapper path; the interpreter (`bash`, `sh`), `VAR=value` prefixes and extra arguments do not matter, and the command is kept exactly as written. A command that is not the wrapper but contains the text `statusline-chain.sh` anywhere (`bash <wrapper>; x`, `bash -c 'bash <wrapper>'`, `<wrapper>|tail`, your own script of that name, a wrapper under another `TALOS_HOME`) is reserved: install and undo print one notice, change and delete nothing, and it is never chained or saved as the original. Every other command is chained, including a script that merely carries the Talos header text. Talos writes `<TALOS_HOME>/statusline-chain.sh` only when it is missing or has the header; a file of yours there is never touched (a notice names it, and `--statusline-undo` then changes and deletes nothing, the backup included). The backup is used only when its command is an ordinary one, so it can never restore or render a command that names the wrapper. A wrapper started inside a wrapper skips the original (`TALOS_STATUSLINE_CHAIN`) and prints only the Talos line. Both only touch the user-level `settings.json`, never a project's `.claude/settings.json`. `/talos:setup` wires only from the installed copy (`$TALOS_HOME`, `~/.talos` or the plugin); from a project checkout it says to run `install.sh --global`.

Per-harness support. `install.sh --global --harness <list>` prints one `not supported by <harness>` line, with the manual command, for each selected harness that has no command status hook:

| Harness | Talos line | How |
|---|---|---|
| claude | yes | `statusLine` in `settings.json`, chained when one exists |
| codex, gemini, antigravity, cursor, opencode, generic | not supported | no command status hook the installer owns; run `bash <TALOS_HOME>/scripts/talos-status.sh --line` from your own prompt or footer, with the repo as working directory |
| pi | not supported | needs a TS extension; same manual command |

### Resume

There is no status file. A cleared session, a token limit or a switch to another LLM resumes the same way: start the pipeline again (`/talos:pipeline`, `Read ~/.talos/skills/pipeline/SKILL.md and follow it`, or `bash scripts/talos.sh run`). State lives on the remote (labels, PRs, comments, attempt markers; approvals are bound to the PR head SHA) and in the local events log, so the run continues at the first missing stage. To change the LLM, set `TALOS_PROFILE` or `agents.profile` ([Profiles, runners and fallback](#profiles-runners-and-fallback)).

- `talos.sh state --summary` (read-only, run by Step 0) prints three lines: `where=in flight: ...`, `where=waiting: ...`, `where=next: ...`. With multi-user claiming on and other operators' work present it adds a fourth, `where=theirs: #N (@login)`; that work is never routed. Issues nobody is assigned to get their own line, `where=unassigned: #N, ...`; they are not routed either until assigned or `claim`ed. With a GitHub Project board, `where=sprint: ...` lists the current sprint's issues Talos cannot route ([The current sprint](#the-current-sprint)).
- A developer re-dispatched on an issue with a checkpoint is told so and continues. `pipeline-worktree.sh checkpoint <N>` WIP-commits and pushes the issue branch and writes `<git common dir>/talos/handoff/<N>.json` (mode 0600, this machine only, outside every git tree); `handoff <N>` prints it. A provider failover of a `developer` or `docs` stage writes it automatically. Exit 1 from `handoff` means absent, invalid or stale.
- Stage-start baseline: when `pipeline-agent.sh` starts a stage with `TALOS_ISSUE` set inside a git work tree, it records that checkout's top-level path and its untracked, non-ignored paths in `<git common dir>/talos/handoff/<N>.baseline` (mode 0600), replacing the issue's earlier one. `checkpoint <N>` in that checkout then stages tracked changes plus the untracked files not listed there. The listed ones stay unstaged, and one stderr line names them: `pipeline-worktree: checkpoint: left <k> untracked file(s) that predate the stage: <up to 3 paths>`. A file an earlier attempt left uncommitted therefore predates the next stage: add it by path. With no baseline for the checkout (an interactive `/pipeline` worktree with no `pipeline-agent.sh` start, or a baseline recorded for another checkout) the checkpoint runs `git add -A`. A baseline it cannot read stages nothing (exit 1). Forbidden-file paths are never staged, with or without one. `remove <N>` deletes the baseline with the handoff.
- Under the LLM loop (`execution.orchestrator: llm`), `next` ends a session that has grown to `execution.context_budget_tokens` with `stop reason=context-budget size=<n> budget=<b>` and `resume=/talos:pipeline`: the issue in flight is finished, no queued one was started. Start a fresh session and run the resume line. The budget needs `TALOS_TRANSCRIPT_PATH` (the same path rules as the session line in [Spend](#spend)); without it `next` prints `warn reason=context-unknown` and the budget is off. It measures the orchestrating session's context, not an issue's spend: that is the [Budget guard](#budget-guard). See [Entry points](#entry-points).
- A run holds a per-issue lease. After a crash `next --issue <N>`, or an untargeted `next` with nothing else to dispatch, answers `wait reason=lease retry_after_s=<s>` until the dead holder's lease is reclaimed (10 s by default); with no room under `issues.max_parallel` an untargeted `next` can answer `wait reason=cap` instead. `talos.sh lease prune` removes dead ledger lines. See [Parallel runs and locking](#parallel-runs-and-locking).

## Troubleshooting

Start with `bash scripts/pipeline-config.sh --show` (each key, its value and layer) and `bash scripts/talos.sh env` (what a run will do). `pipeline-vcs.sh --dry-run <verb> ...` previews a VCS action.

### Config does not load

- `reason=config-shadowed winner=<json> also-present=<files>` or `reason=config-legacy-file <path>`: config is JSON only. A stray `talos.pipeline.yml`/`.yaml` beside the json stops every config read; merge it into the json by hand, then delete it.
- `stop reason=config-unreadable`: `pipeline-config.sh --dump` failed; the line above names the cause. A profile error shows as `reason=profile-unknown` or `reason=profile-unusable`, a refused `agents.model_from` as `reason=model-from-refused` (see [Profiles, runners and fallback](#profiles-runners-and-fallback)).
- `pipeline-config: [warn] unknown config key 'merge.atuo' (did you mean 'merge.auto'?)`: otherwise the typo is ignored and the default applies. `TALOS_CONFIG_STRICT_KEYS=0` silences the check.

### A run stops

`talos.sh run` ends with a `stop reason=...` line, or a `dispatch-failed role=<r> reason=<why>` line on stderr. Under `/talos:pipeline` the session acts on that end line by the end-state table in [SKILL.md](../skills/pipeline/SKILL.md): one action per line (relay, restart, fix or ask the owner), and a line the table does not know is relayed as it is.

| Line | Meaning and fix |
|---|---|
| `verdict-unreadable` | The final message had no line starting with the role's verdict word and a colon (`PASS:`, `APPROVED:`, `CLEAR:`, ...). Nothing is recorded; common with a weak local model on `custom`. Re-run. |
| `agent-failed rc=<n>` | The runner exited non-zero; `124` is `agents.stage_timeout_s`. |
| `provider-failed rc=75\|69` | Provider error or failover exhausted; nothing is recorded. A chain that ends on the `provider` / `quota` classification is the `provider-quota` wait below instead (#1207). See [Profiles, runners and fallback](#profiles-runners-and-fallback). |
| `config-mutated role=<role> file=<path>` | The stage changed, created or removed a resolved config file (`pipeline-agent.sh` exit 78), or it changed during the `qa-run` that `talos.sh run` runs itself before a clamped QA (`role=qa`, #1131). A repo config matching the tracked copy of a commit HEAD moved to, one that existed before the stage, is not a mutation (#1128); under a run's base copy the checkout's `talos.pipeline.json` is not guarded at all (#1219, [Layers](#layers)). For the user-level file the guard compares what this checkout resolves from it (#1317): a change that leaves that as it was, such as another project's entry, does not stop (`pipeline-agent` prints `config-changed-elsewhere file=<path>`); the `maps/index.json` slug the checkout resolves is part of that, so a registry write repointing it at another entry stops even when both entries resolve the same settings (#1320). The agent's line carries `digests=<before>-><after>` (each `<state>:<first 8 hex>`, `none` when empty) and the stop event keeps `file=` a path only; a read that cannot be taken is retried and is not a stop by itself: from a readable one it prints `pipeline-agent: note reason=config-digest-unreadable role=<role> file=<path> digests=<before>-><after>` and the stage keeps its result (#1348). Nothing is recorded and the file is not restored: review the change, then re-run. |
| `config-base-unfetchable base=<B>` | `talos.sh run` could not read the base branch's config from `origin` (`git ls-remote`, the fetch of `B` or the read of its tree failed; #1219), so it stopped before any stage, exit 1. Check the remote and its credentials (`git ls-remote origin`), then re-run; or point `PIPELINE_CONFIG` at a config to run on it instead. See [Layers](#layers). |
| `config-base-mismatch base=<B> copy_base=<other>` | The base branch `B`'s committed `talos.pipeline.json` sets a `base_branch` that resolves to another branch (#1219), so the run stopped before any stage, exit 1. Make `base_branch` agree between the checkout and `B` (merge the config change to `B`, or fix it there), then re-run. |
| `action=wait reason=lease` | Another run holds the issue's lease (or the ledger is unavailable). Re-run later; see [Isolation, locking and multi-user claims](#isolation-locking-and-multi-user-claims). |
| `action=wait reason=rate-limited retry_after_s=<s>` | The provider's rate limit is on (GitHub: quota spent or a secondary limit); nothing was dispatched, or the dispatched stage ended `BLOCKED: environment: rate-limited reset=<epoch>`; no label written, no attempt counted (a developer fix round keeps the one its gate recorded, and a first-round developer that had already opened its PR keeps that PR's bookkeeping and red check). Start the run again after `<s>` seconds (the same stage is then dispatched); see [GitHub transport](#github-transport). |
| `action=wait reason=provider-quota retry_after_s=<s>` | Every Claude pool is out of quota (#1207): the dispatched stage ended on the claude `provider` / `quota` classification with no other runner in the chain succeeding, or the runner is still marked down from such a stage. No label is written and no attempt is counted, and the runner is recorded down in `.talos/providers.json` until the reset, so a run started inside that window ends on this same wait before it dispatches, without a routing pass. `<s>` is the seconds to the clock time the quota message names (`resets <H|H:MM><am|pm>`), or 900 when it names none. Start the run again after `<s>` seconds; see [Every Claude pool out of quota](#every-claude-pool-out-of-quota). |
| `action=wait reason=owner` | An issue with no open PR carries `pipeline:blocked` or an open owner question (`pipeline:needs-owner`): no new ready issue starts; only in-flight work moves. It is also the answer when only owner-question PRs are left and there is nothing else to take. Answer the question or clear the label, then run again. |
| `action=wait reason=cap held=<n,...>` | Other runs' leases fill `issues.max_parallel`; `held` lists the leased issues. Parked PRs (blocked, needs-owner, `ci`, handed-off `human-merge`) and their issues do not count. Run again once a holder finishes, or raise the cap. |
| `action=wait reason=blocked` | The PR is `pipeline:blocked`: `--issue <N>` found no review finding to resume on, or an untargeted run passed over it and found no other PR, in-flight issue or ready issue to take (with the leases at `issues.max_parallel` nothing is passed over). Resume a review finding with `talos.sh run --issue <N>` ([A review-blocked PR is resumed](#a-review-blocked-pr-is-resumed)); otherwise fix or answer what blocked it, remove the label and run again. |
| `action=wait reason=human-merge` | `merge.auto` is off, so the driver never runs the merge gate. Under `/talos:pipeline` the session runs the gate and the hand-off; after a bare `talos.sh run`, run `talos.sh gate merge <PR> <N>` and, on `verdict=handoff`, `talos.sh post-merge <PR> <N> --handoff`. Until the PR is handed off it is not parked, so an untargeted run stops on it before any ready work. See [Human merge](#human-merge). |
| `action=wait reason=ci pr=<M> issue=<N>` | The PR's required checks are pending or missing (a red check on a fully approved PR goes to the merge gate instead). Start the run again once the checks are green. |
| `action=wait reason=ci-pending pr=<M> issue=<N>` | With `verify.qa_mode: ci`, `talos.sh run` waits for the PR's required checks before it dispatches QA ([Verify once, QA trusts CI](#verify-once-qa-trusts-ci)); this is that wait ending at `verify.ci_wait_s` with a check still pending. It is also the wait after a QA `FAIL: ci-pending` under `ci.parallel_with_qa` ([CI in parallel with QA](#draft-prs)). QA was not dispatched (again), nothing is blocked and no attempt is counted. Start the run again: it resumes the wait. |
| `qa-fail-unchanged-head` | The QA fix round pushed nothing; PR and issue are `pipeline:blocked`. |
| `qa-comment-missing` | QA ended FAIL but left no verdict comment on the PR, and posting one from the stage's final message failed; no fix round ran, so the developer is not sent after a finding it cannot read. Read the QA stage's output, post the verdict by hand and run again. |
| `environment issue=<N> pr=<M>` | A `verify.ready` command failed in QA's `qa-run` (`qa-run: verdict BLOCKED environment: <cmd> exited <N>`), `qa-run` could not build the fallback red tree (the same line, `<cmd>` being `build the fallback red tree <mb8>+tests`), or QA ended `BLOCKED: environment: <why>`: the app was down, restarting or stale, and the code was not judged. PR and issue are `pipeline:blocked`, no fix round ran and no attempt was recorded. Fix the environment (or the `verify.ready` command), then remove `pipeline:blocked`; the raw output is under `.talos/qa-run-<pr>/`. When the environment was left up by a killed verify, set `verify.teardown` so the next run takes it down first. |
| `qa-flaky issue=<N> pr=<M>` | Every FAIL line of QA's `qa-run` is `AC<n> FAIL flaky`: a test failed at the head and passed on the one re-run. PR and issue are `pipeline:blocked`, no fix round ran and no attempt was recorded. The owner decides: with comments on, reply on the PR's owner question `re-run` (QA runs again on the same head) or with how to fix the test (the next run gives the developer one fix round with the flaky lines and the reply), then run again; with comments off, fix or remove the flaky test, remove `pipeline:blocked` and run again. |
| `duplicate-pr issue=<N> prs=<a,b>` | The issue has more than one open pipeline PR (see [Branch names and PR adoption](#branch-names-and-pr-adoption)). `next` and `run` end with exit 0, nothing dispatched or leased. Close the PRs you do not want; the next run routes the one left. |
| `issue-closed issue=<N>` | The issue read closed, or the PR the dispatch names read merged, in the check right before a stage was dispatched (another lane's merge queue can close it mid-run). The run ends with exit 0, the lease released and nothing dispatched, recorded or labelled. Nothing to fix: run again for the next issue. |
| `spec-unusable detail=id-collision issue=<N> pr=<M>` | `red-check` (run once after the first-round developer opened the PR, before reviewer) found an id that this branch adds or changes in two or more `Tests:` files (#1303: a label an earlier issue already put there is no finding). PR and issue are `pipeline:blocked` and no reviewer ran. The PM must name one `Tests:` file for the criteria tests; fix the `**PM spec:**` comment, remove the label and run again. |
| `spec-unusable detail=same-guard-changed issue=<N> pr=<M>` | QA failed and every `AC<n> FAIL` line is `AC<n> FAIL weakened (red-commit test fails at head) same-guard-changed`: a `(same)` criterion green at the red commit and at the head whose red-commit test fails at the head, so the fix had to change a guard's assertion. That guard is a `(test)` criterion (red at the red commit, green at the head, its file on the `Tests:` line), so the spec is at fault and no fix round ran and no attempt was recorded; the lines are relayed and PR and issue are `pipeline:blocked`. A `same-guard-changed` line beside any other FAIL line goes to the fix round. Mark the criterion `(test)` in the `**PM spec:**` comment, remove the label and run again. |
| `spec-unusable issue=<N> pr=<M>` | QA failed or ended `BLOCKED: spec: <why>` on a spec it cannot use (unreadable, no criteria checklist, a refused or missing `Tests:` line, a `(test)`/`(same)` criterion about the test suite or the diff), which is no finding on the PR: no fix round ran; PR and issue are `pipeline:blocked`. It is also the stop for a QA `FAIL` whose `AC<n> FAIL` lines are all `vacuous` (the red commit is the branch's first, so no later commit can turn it red; the driver stops the same way when the lines carry the fallback red tree's `<mb8>+tests` label; a vacuous criterion beside a red-then-green one and no other FAIL is a `guard` line, not a stop), and for a repeated `vacuous` / `head=missing` `FAIL` at an unchanged spec (the first one gets one fix round, to move a test file onto the `Tests:` line). `bash scripts/pipeline-criteria.sh spec-usable <N>` prints the fault. Fix the `**PM spec:**` comment, remove the label and run again. |
| `fix-round-unchanged-head pr=<M> issue=<N>` | The fix round after a reviewer, security or adversarial finding, a merge conflict or a merge-queue eject (`queue-ejected`) pushed nothing (an eject round whose PR is still ejected at that head ends `ci-still-red` instead, below); PR and issue are `pipeline:blocked`. Read the findings on the PR, fix or answer them, remove the label and run again. |
| `verdict=block reason=<why>` | `gate fix-round` refused the round (`max-fix-attempts`, `max-total-dispatches`, `budget-exceeded`); PR and issue are `pipeline:blocked`. For one more round after `max-fix-attempts`, see [Retries and attempt counting](#retries-and-attempt-counting). |
| `ci-still-red` (`verdict=ask-owner reason=ci-still-red pr=<M> issue=<N>`) | A developer fix round that red CI started (a merge-queue eject, or a QA FAIL after the driver's CI wait answered red) ended `BLOCKED` or pushed nothing while CI is still red at the unchanged head (the PR's `talos:queue` state is still `ejected` there, or `pr-checks-required` still answers `failed:`). PR and issue are `pipeline:blocked`. Read the failed job logs (`pipeline-vcs.sh ci-failure-excerpt <pr\|candidate sha>`), fix the failure, remove the label and run again. A green re-run of the checks is enough after a QA round; a queue ejection clears only with a new commit. |
| `verdict=ask-owner reason=design-decision stage=<role>` | The role blocked the same file in `limits.same_area_rounds` rounds running; the question is on the PR. Reply there, then run again. |
| `iterations-exhausted` | The `--max-iterations` cap (default 20) was reached; it counts the passes of the whole command, the ones after a merge included. Run again, with a larger number for a long drain. |
| `same-verdict-same-head role=<role> pr=<M>` | Docs, reviewer, security or adversarial ended with the same verdict at the same PR head as its previous dispatch in this run, and no approval of that role is stamped at that head (its label on the PR, not named by `check-approval-sha --stale-list`), so another pass would only repeat it. Read that stage's last comment on the PR (a missing stamp, a refused `commit-docs`), fix the cause, run again. |
| `worktree-unavailable role=docs` | No worktree of the PR's head branch could be had for docs (`pipeline-worktree.sh pr-worktree <N> <M>` names why: an unreadable head branch, one origin does not have, a local branch that diverged). Docs never runs in the driver's checkout. |
| `worktree-unavailable role=developer pr=<M> why=<why> path=<p>` | Before a developer fix round, PR M's head branch is checked out in another worktree that Talos may not remove (`pipeline-worktree.sh free-pr-branch`): `dirty` or `status-failed` (uncommitted work, or git could not read it), `unpushed` (a commit origin's branch lacks, or the fetch failed), `lane-home`, `main-worktree`, `leased` (issue N's lease is held by another live run, or the holder is a live run's checkout), `nested` (another worktree lies under `<p>`) or `remove-failed`. Nothing was dispatched, recorded or labelled. Commit and push or discard the work in `<p>`, or wait for the other run, then `pipeline-worktree.sh remove <N>` (or `git worktree remove <p>`) and run again. |
| `threat-unresolved issue=<N>` | The threat stage already ran on the issue's current spec and the latest spec still has no `## Threat model`; nothing was dispatched. Post a `**PM spec:**` comment with that section (or a changed spec without it for one more run), then run again; see [Threat model before the build](#threat-model-before-the-build). |
| `stop-requested` | `talos.sh run --stop` was called; the stage that was running finished first, or a CI or merge-queue wait was cut short (#1134). Run again to go on. |
| `queue-lock-lost` | (`queue run`, `merge.queue_lock: remote`) another machine took the expired queue lock while this pass waited; nothing merged. The next pass takes the lock again (#1140). |
| `merged pr=<M> reason=checkout-return-failed` | The PR merged, but the checkout could not be put back on the base branch (a tracked change on the issue branch, a refused switch, a pull that is not a fast-forward; stderr names which). Nothing was forced. Fix the checkout by hand, then run again. |
| `scripts-missing` | After a merge, `talos.sh` in the scripts directory could not be read, so the next pass could not start. Reinstall, then run again. |
| `usage` | `talos.sh run` got an argument it does not take (exit 2). Fix the command line. |
| `unknown-role` | A role name that is not one of the pipeline's roles reached `run` or `prompt` (exit 2). Fix the role name. |
| `unknown-pr` | The PR the pass needs could not be found or read. Check the PR number (it may be closed or deleted), then run again. |
| `dispatch-failed role=<r> reason=<why>` | A stage could not be started; the line is on stderr and `<why>` names the cause. Fix that cause, then run again. |
| `ready-pr-failed` | With `pr.draft` true, taking the PR out of draft failed (`draft-pr-failed` after a failed QA). See [Running in a Claude Code cloud session](#running-in-a-claude-code-cloud-session) for a session that may not change draft state. Mark the PR ready by hand, then run again. |
| `draft-unverified` | The PR's draft state could not be read, so the pass did not guess. Check the provider and token, then run again. |
| `head-unresolved` | The PR's head commit could not be read; no verdict is recorded without a head. Check the provider and run again. |
| `verify-timeout role=qa pr=<M>` | QA's verify command timed out in the foreground (`BLOCKED: verify: timed out after <n> ms`); the `verify.teardown` commands ran before the stop (a failing one is a stderr line), then the issue and PR are `pipeline:blocked`. When `verify.timeout_ms` is clamped (claude QA runner, over 600000) `talos.sh run` runs `qa-run` itself before QA, so this stop covers only QA's own commands, not `qa-run` (an `--ack-changed` rerun excepted). Pass the budget (`run-tests.sh --budget-s`, [Verify once, QA trusts CI](#verify-once-qa-trusts-ci)) so an over-long targeted run is skipped instead of started; otherwise split `verify.commands` so each fits 600000 ms (for example `run-tests.sh --shard i/n`), use `verify.qa_mode: ci`, or shorten the suite, then remove the label and run again. |
| `stage-blocked role=<r>` | The stage ended with `BLOCKED: <reason>`; the issue and PR are `pipeline:blocked`. Read the reason, fix it, remove the label and run again. |
| `merge-failed` | `merge-pr` failed (a conflict, a failed required check, a refused merge). Read the error on stderr, fix the PR and run again. |
| `spec-unusable detail=revise-failed issue=<N> pr=<M>` | `red-check` found a criterion of the wrong kind and `pipeline-criteria.sh revise-spec` could not apply the finding to the spec (a line it names is not a flippable criterion; its `revise-spec: ...` line is relayed). PR and issue are `pipeline:blocked` and no reviewer ran. Fix the spec by hand (mark the criterion `(same: ...)` or `(test)`), remove the label and run again. |
| `state-unavailable` | The answer of `next` or of a gate was not one of the shapes the driver knows, usually a transient failure reading the state dir. Nothing is recorded; the next start can simply run again. If it repeats, check the state dir is writable. A failed state read carries `detail=<read>:<cause>` (`list-prs:deadline`, `list-issues:failed`, `check-approval-sha:auth`): the read that failed, and `deadline` (out of time), `auth` (HTTP 401 or 403), `failed` or `invalid` (not the JSON expected); see [GitHub transport](#github-transport). |
| `python-missing` | `python3` is not on `PATH`. Install it, then run again. |
| `scratch-unavailable` | A scratch file or directory (`TMPDIR`, default `/tmp`) could not be created or written. Free space or fix `TMPDIR`, then run again. |
| `config-invalid detail=<reason>:<stage>` | The declared stage flow (`pipeline.stages` / `pipeline.stage_when`) is invalid: `<reason>` is `unknown-stage`, `not-a-stage`, `cycle` or `bad-condition`, and `<stage>` names the stage at fault. Nothing was dispatched. `python3 scripts/pipeline-next.py flow` prints the same reason line and `talos.sh env` prints the flow it resolves; fix the declaration and run again. |
| `config-unreadable` | The pipeline config file could not be read or parsed. Fix the file (`talos.sh env` prints what it reads) and run again. |
| `map-failed` | Updating the project map failed. It is a `warn` line: the first failure turns the map off for the rest of the run and the run goes on. Run the map verb by hand to see why. |
| `verdict=wait reason=queued` | `merge.queue: talos`: every gate passed and the PR is in the merge queue (its `talos:queue` marker). `talos.sh run` then runs one `talos.sh queue run` (it drains the queue when this lane holds the runner lock) and ends `stop queue verdict=...`; `talos.sh queue list` shows the order. See [Merge queue](#merge-queue). |
| `queue verdict=ejected` | `merge.queue: talos`: the merge-queue pass found a red candidate, or a cut that failed `merge.queue_precheck`, and ejected every PR in it (`ejected=<pr> issue=<n>` lines); nothing merged. Each ejected PR's `talos:queue` comment names the check that failed and links to it, or names the precheck and quotes its output. Run again: the merge gate answers `redispatch reason=queue-ejected` and the developer fix round runs; its push puts the PR back in the queue. |
| `verdict=wait reason=queue-state-unverified` | `merge.queue: talos`: the PR's trusted queue marker is corrupt, or writing it failed; nothing was merged or written. Fix or delete the marker comment, then run again. `talos.sh queue list` answers `stop reason=queue-state-unverified` for the same causes and for any failed read. |
| `verdict=wait reason=provider-queued` | `merge.queue: github`: every gate passed and the PR is in GitHub's merge queue; GitHub merges it once its required checks pass on the `gh-readonly-queue/...` branch. Nothing to do. If the PR never leaves the queue, check that the workflow behind `merge.required_checks` has an `on: merge_group:` trigger. See [`merge.queue: github`](#mergequeue-github). |
| `verdict=block reason=merge-queue-disabled` | `merge.queue: github`, but the base branch has no merge queue. Turn on "Require merge queue" in its branch protection rule or ruleset, or set `merge.queue` to `off`, then run again. |
| `verdict=block reason=merge-queue-unsupported` | `merge.queue: github` with a `vcs.provider` other than `github` or `github-api`. Set `merge.queue` to `talos` or `off`. |
| `verdict=wait reason=enqueue-failed` | `merge.queue: github`: reading the PR's queue state or the `enqueuePullRequest` mutation failed or was refused (stderr names why); nothing was merged. Run again. |
| `trust-unverified` | The login lookup was refused (an Actions or GitHub App token) and `markers.trusted_authors` is empty, so marker authors cannot be checked. Set `markers.trusted_authors`. |

A `pipeline:blocked` issue or PR is skipped until a human removes the label, except that `talos.sh run --issue <N>` [resumes a review-blocked PR](#a-review-blocked-pr-is-resumed). After a token-budget block, removing it grants one more limit (or raise `limits.tokens_per_issue`).

### A stage waits about 115 s on each refused tool call

A terminal wrapper that puts a `PermissionRequest` hook on `claude` (cmux does, through `--settings`; `--setting-sources project` does not stop it) makes every refused tool call wait about 115 s for an approval no headless stage can give, and the calls batched with it wait too. The refusal itself is the same with or without the hook; only the wait differs. Talos starts the `claude` child of every claude-runner stage with `CMUX_CLAUDE_HOOKS_DISABLED=1`, unless your environment already sets that variable (any value, including `0`, is kept). Another wrapper's hook is not known to Talos: if stages stall in 115 s steps, look for a `PermissionRequest` hook in the settings `claude` is started with, and switch it off for stage runs. The usual fix for the refusal itself is a rule in [Claude permissions on headless stages](#claude-permissions-on-headless-stages).

### Approvals and merge

- An approval is stale after a new commit that touches a non-waived file; only the affected stages re-run. `bash scripts/pipeline-vcs.sh check-approval-sha <PR> --stale-list` names them, each with the SHA it approved.
- An approval label that went missing while the head stayed the same is put back by `gate merge` (`recovered=<roles>`), with no stage run. `reason=approvals-missing` with `never_approved=<roles>` means no marker pins the head for those roles, so their stages run again. A label in `missing=` whose role is not listed there is a lost stamp the gate could not put back this time: run the gate again. `bash scripts/pipeline-vcs.sh check-approval-sha <PR> --evidence-list` shows each role as `present`, `lost` or `missing` ([Lost stamps](#approvals-bound-to-the-head-sha)).
- `assert-sync` aborts on a dirty tree (an untracked `AGENTS.md` counts), a checkout behind or diverged from `origin/<base>`, or a failed `git fetch`. Commit, stash or `git pull --ff-only`.

### Provider and board

- `github: no authenticated gh CLI and GITHUB_TOKEN or GH_TOKEN required`: run `gh auth login` or export a token (`vcs.token_env` names another variable).
- `github: cannot determine the repository (set vcs.repo)`: the token transport cannot read the git remote; set `vcs.repo` to `owner/repo`.
- Board updates fail: warnings by design, not a stop. `bash scripts/bootstrap-board.sh` adds a missing Status option (idempotent). With `gh`, Projects v2 needs the `project` scope (`gh auth refresh -s project`); check `board.project_number` and `board.owner`.
- `talos:board-unverified` on stdout: a missing Status option, an API error or the item-page cap (`TALOS_BOARD_MAX_PAGES`, default 50) skipped the update. The run continues.
- `pipeline-status: the board needs GitHub GraphQL, which this session refuses (HTTP 403); move skipped`: the run is in a Claude Code cloud session, where the board cannot be moved. The run continues; `board.enabled: false` drops the warning. See [Running in a Claude Code cloud session](#running-in-a-claude-code-cloud-session).
- `pipeline-worktree: checkpoint: push refused: no push access to origin for <branch>` (exit 3): the remote denied the branch and the commit is kept locally. In a cloud session, give the Claude GitHub App write access or use the session's own branch (same section).

### Notifications

- Plain monospace messages instead of rich cards: no template resolved, so `templates/` is missing from the install; re-run `install.sh`.
- Webhooks cannot thread; threading needs a Slack/Discord bot token or Buzz. A thread that goes silent after the first message usually means `notifications.events` omits the role events.
- Preview: `PIPELINE_NOTIFY_DEBUG=1 bash scripts/pipeline-notify.sh validator "#1" "test" 1` posts nothing; `bash scripts/pipeline-notify.sh --render buzz qa "#42" "PASS"` needs no credentials.
