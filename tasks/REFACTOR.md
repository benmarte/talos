# Talos refactor tracker

**Integration:** `refactor/integration` · **Frozen baseline:** `main` at `0ed214839f2ff2338e5c4095d554e5a393ab76bd` · **Execution:** direct development, not Talos orchestration.

Keep the working CLI, deterministic driver, installed layouts, provider behavior, recovery semantics, independent judgments and native verification. Replace duplicate decisions behind those interfaces; do not start a second engine or split files for their size alone. A rewrite would have to recreate implicit behavior before closing the known races.

## Working agreement

- Start each child from current `refactor/integration`. Use `refactor/NN-topic`; never branch from another unfinished topic. Target `refactor/integration` explicitly for merges and PRs, never the repository default. Batch related changes, not unrelated fixes.
- No feature work, merge, release, automation or direct push to `main` from this program. The freeze is a working agreement, not a changed GitHub ruleset. Drafts [#1676](https://github.com/benmarte/talos/pull/1676) and [#1708](https://github.com/benmarte/talos/pull/1708) target main with automatic merge off. Reconcile rather than automatically merging, closing or retargeting them.
- Do not run a Talos pipeline against this repo. Exercise individual contracts through isolated tests. Use disposable remotes and provider fixtures; reserve live credentials and destructive scenarios for an explicitly authorized test project.
- Evidence for every check mark: commit on integration, targeted green checks, behavioral regression cases for failure modes. Record measured before/after values for optimizations, not extrapolations. Mark partial work as open. Roll back by reverting the affected topic on integration, not by resetting main.
- At cutover compare `main` to the baseline, reconcile any drift, and require explicit owner approval for a single release PR. No automatic promotion.

## Delivery board

**13 of 26 acceptance items closed. Not release-ready.** Fourteen engineering branches are integrated. This counts checks, not effort. The 6–10 week planning range still includes live providers, matched workloads and release qualification. New policies are opt-in, not assumed safe to enable everywhere.

**Main drift:** [#1683](https://github.com/benmarte/talos/pull/1683) merged on main outside the program at `72aec2e20c` after the branch point. Do not reset main. The quota/retry change overlaps the runner, worktree, VCS and driver. Keep the original comparison baseline.

**Next branches** (start each at the then-current integration tip):

1. `refactor/18-quota-reconciliation` (F3/A4): reconcile #1683 on a child. Exercise wait/retry, checkpoint and resume, quota after writes and clean worktree recovery together.
2. `refactor/19-landing-recovery` (A5): serialize the final write or require a provider condition. Race an issue-only label edit, terminate after a successful merge and restore bookkeeping exactly once.
3. `refactor/20-ci-selection` (B4) and `refactor/21-runtime-reads` (D1–D2, D5): measure equivalent selection, tree, API and rendered context workloads before and after. Retain full release coverage.
4. `refactor/22-receipt-coverage` (E1–E2): broaden the opt-in judgment protocol beyond first-shape PR judgments; qualify interrupted writes and incomplete side-effect records.
5. `refactor/23-portability` (C3–C4): qualify the live provider and harness matrix; retain explicit refusals for unrelated issue namespaces and unsupported source controls.
6. `refactor/24-matched-workloads` (E5, F1–F3): compare actual throughput and confirmed findings before changing any defaults. Rehearse recovery and rollback before requesting release approval.

Work in dependency order within each row. Independent rows can proceed concurrently. Codes stay stable as branches close.

### A · Trust and recovery — `refactor/01-safety`

- [x] A1. Never reclaim an unreadable, malformed or ambiguous lease. Renew before each landing and abort on lost ownership.
- [x] A2. Bind sync to tested head and base. Refuse concurrent branch movement, missing merge receipts, changed bases, revoked exemptions and stale approvals.
- [x] A3. Capture dispatch revision before verification and prompt rendering. Approval and blocking verdicts must never stamp a later revision, including overlapping dispatches.
- [x] A4. Refuse fallback after writes even when the terminal classification was quota. Preserve recoverable state.
- [ ] A5. Close residual check-to-merge races using provider-side conditions or explicit serialization. Prove tested and landed tree equivalence, interrupted-merge recovery and issue-only label invalidation.

### B · Verification and routing

- [x] B1. `refactor/02-selection`: invalidate workflow-dependent cached tests; make failed diffs explicit, select shared coverage once and batch file searches.
- [x] B2. `refactor/03-routing`: handle conditional validator fallthrough, declared order, duplicate PRs outside display bounds and blocked provider reads.
- [x] B3. Align draft completion, role configuration, required-when, conditions and the merge gate with a single executable policy. Test disabled, omitted, invalid and conditional stages across all entry points.
- [ ] B4. Report actual PR vs candidate CI scope. Map script and Python changes conservatively, share shard selection and remove redundant setup. Replace prose-only tests with behavior where appropriate. Retain full release coverage.

### C · Portability and surfaces

- [x] C1. `refactor/04-providers`: correct GitLab CLI filters and pagination; scope Azure PRs and preserve project names containing spaces. Verify normalized results, errors and page boundaries.
- [x] C2. `refactor/05-dashboard`: prevent in-flight settings saves from dropping newer drafts, resolve the project registry once per Fleet poll, remove dead imports and helpers.
- [ ] C3. Separate model, runner, source control, work tracker, code review and CI capabilities. Validate combinations before writes; distinguish Git hosting from a different VCS. Support mixed providers with conformance cases for pagination, auth, cancellation, conditional writes and failures.
- [ ] C4. Safe large-prompt transport, fallback-aware context and timeouts, isolated profile health, normalized usage and strict unknown-usage budgets. Verify each supported harness, including custom stdin.

### D · Reduce repeated work

- [ ] D1. Remove dead shell state and unreachable alternatives, consolidate duplicate freshness and marker parsing. Preserve public and dynamic dispatch contracts.
- [ ] D2. Batch tree comparisons per revision pair; share role resolution and provider reads per snapshot. Check dispatch capacity before overlap analysis. Give observers one owner. Measure subprocess and provider counts.
- [x] D3. Use one dashboard event snapshot; incrementally import appended usage. Check rotations, truncation, concurrent writers and idle refresh.
- [x] D4. Treat CI pending as a wait, not a quality failure. Retain independently attested QA evidence only while head, base, spec, policy, environment and relevant inputs match. No model dispatch just to poll CI.
- [ ] D5. Build bounded impact evidence once. Supply stage-specific deltas and on-demand detail, measure rendered context and tool output. Never reuse a judgment as independent evidence.

### E · Deterministic engine and diagnostics

- [ ] E1. Version stage results; validate roles, verdicts, evidence and immutable inputs. Move comments, labels and approval writes into the driver, idempotent across interruption.
- [ ] E2. Record immutable run, attempt, issue, PR, head, base, spec and policy identity with verdict, duration, usage and side effects. Separate process success from acceptance. Redact secrets.
- [x] E3. Explain and replay saved decisions offline without writes. Add capability reports and fault-injected adapter traces that reproduce stale reads, missing evidence and write interruptions.
- [x] E4. Budget the full issue. Detect non-convergence, bound retries and offer actionable escalation. Schedule against provider, inference, CPU, memory, CI and overlapping files, not just lane counts.
- [ ] E5. Pilot content-addressed evidence reuse and deterministic risk routing. Compare unique confirmed defects per role, escaped defects, retries and cost on matched tasks before relaxing any optional checks. Mandatory protections remain mandatory.

### F · Release qualification

- [ ] F1. Direct integration tests on macOS and Linux. Rehearse install, upgrade, rollback, configuration compatibility, duplicate execution, concurrent writers, cancellation and recovery. Validate browser surfaces and provider/harness matrix separately from fixtures.
- [ ] F2. Compare matched workloads against the baseline. Record median and tail latency, tokens per comparable completion, cache writes/reads, subprocesses, API calls, test CPU and elapsed time, unique defects and regressions. No claim of savings from removing verification.
- [ ] F3. Resolve existing PR overlap, review the integration diff, publish migration notes and obtain release approval. Main remains unchanged until this final gate.

## Evidence ledger

| Work | Evidence | Status |
|---|---|---|
| Isolation | Integration branched from `0ed2148`; existing local edits and audit artifact excluded. Requested a graceful stop for existing clone-local runs. | Set up |
| A1, A2 | `7a4260b9` — `queue-run` (129 assertions), `merge-queue-remote-lock-1140`, `mergebase`, candidate, union sync, sync-then-batch and status fixtures passed. | Closed at preflight; A5 still open |
| A3 | `7a4260b9`, `134a91c1` — dispatch, body, stdin, hand-note, hand-stage, stage start, observers and both prompt suites passed. Reverse-order inline QA, moved-and-restored head, missing identity and superseded blocking verdicts tested. | Closed |
| A5 | `f9a3878c` — `queue-run` (130), mergebase, union, generated file, candidate and sync-then-batch fixtures passed. Sync checks the tested prefix tree, not just parents. No claim of atomic provider writes. | Partial |
| A4, C4 | `ccb89e25` — `provider-quota-wait` (46), `runner-failover` (274), `llm-profiles` (188), `api-credits` (230) passed. Automatic health is profile-specific; startup still honors repository-wide quota waits. | A4 closed; C4 partial |
| B1 | `bd9e6273` — five selection/cache fixtures, 217 passing assertions, including overlapping mappings, failed discovery, strict mode and workflow invalidation. | Closed |
| B2 | `56594a97` — `stage-flow`, `collect`, `talos-next` and `talos-state-next` passed, including duplicate detection beyond the visible list. | Closed |
| B3 | `f9a3878c`, `41188046`, `4900ccad` — stage flow, required-when (144), require-roles, shared markers, draft QA, docs, gate, collect, routing goldens, state, driver, overlap and call-budget fixtures passed. The final approval check uses one label snapshot. | Closed |
| B4 | `7a4260b9` — CI scope, prompt goldens, install ownership, QA profiles, CI parallelism and driver fixtures passed. Shared shard setup still open. | Partial |
| C1 | `591dd851` — 218 provider fixture assertions plus GitHub, GitLab and Azure routing scenarios passed. No live calls. | Closed for fixtures |
| C2 | `131e6f28` — settings and live update fixtures (69 + 9) passed. Chromium exercised delayed saves, recovery and reload for both editors. | Closed |
| D1, D2 | `7a4260b9`, `131e6f28` — removed unused state and imports; a driver dispatch has one observer owner; Fleet shares its registry read. Observer and live-update fixtures passed. No end-to-end speed claim. | Partial |
| D4, E2 | `7a4260b9` — `stage-start`, `hooks-post-stage`, `run-end-event`, `retro-report` and pending-CI fixtures passed. Events carry dispatch identity and pending waits no longer count as failed reviews. Evidence reuse and full input identity are open. | Partial |
| D3 | `3fac2059` — event snapshot, live update, midnight and router golden passed. Two concurrent Fleet draws, three projects sharing one 512-row log: cold 1 open / 512 rows parsed, unchanged 0 / 0, append 1 / 1. Growth still reads the prefix to verify it. Usage import is separate. | Partial |
| E2, E3 | `0a87af7b` — replay, log, spend report and shared reader passed. Replay separates runner success, verdicts and gaps in a snapshot. It does not reconstruct unrecorded inputs or re-run live policy. | Partial |
| C4, E4 | `bc913b3d` — runner conformance, profiles, fallback, API credits, usage (197), strict budget (111), review findings, prompt, driver fix rounds and pending CI passed. Five stdin adapters carried 200 KiB tasks; Antigravity is argument-limited. Strict mode checks before dispatch, not mid-inference. Live harness behavior remains open. | Partial |
| D3 | `5aa46510` — import-usage (70). Eight 65-row transcripts, 128 events: idle transcript parses 1,032 → 16; one new agent 1,161 → 145. One immutable usage row per completed agent; no retroactive corrections. | Closed |
| D4, E1–E2 | `070f1025` — structured result and hook fixtures passed. Parallel green CI uses one QA dispatch instead of two on the pending case; red CI routes to a fix; pending stops without a stamp. Tested head, spec and policy drift, invalid outputs and interrupted finding writes. | D4 closed for opt-in driver; E1–E2 partial |
| C3, E3 | `c7bceda1`, `0a87af7b` — 88 capability assertions, parity, cancellation, auth, interrupted writes, stale reads and offline replay passed. Git is still required; incompatible issue namespaces are refused. | E3 closed for recorded decisions; C3 partial |
| E4, E5 | `eec03f1e`, `070f1025`, `bc913b3d` — risk/overlap, capacity, leases, strict spend and repeated findings across different revisions passed. Supplied slots are snapshots, not atomic reservations. `2043f410` adds matched-input reporting, not live defect attribution. | E4 closed for opt-in admission; E5 partial |
| D5, E5 | `a8368590`, `ab5bc5b1` — 41 diff-cache checks plus prompt and GitHub transport parity. A warm hit reads PR metadata, not a second patch. Tampered, oversized or unverified data never becomes reusable evidence. | Partial |

The audit's seven-day window recorded 90.49M non-cache-read tokens, 55.1% on repeated issue/role pairs, and 31 CI-pending verdicts among 67 QA failures. These are historical observations, not estimates of recoverable waste. Re-estimate after A–C using measured throughput. No calendar estimate overrides a release gate.
