# Talos refactor tracker

**Integration:** `refactor/integration` · **Frozen baseline:** `main` at `0ed214839f2ff2338e5c4095d554e5a393ab76bd` · **Execution:** direct development, not Talos orchestration.

Keep the working CLI, deterministic driver, installed layouts, provider behavior, recovery semantics, independent judgments and native verification. Replace duplicate decisions behind those interfaces; do not start a second engine or split files for their size alone. A rewrite would have to recreate implicit behavior before closing the known races.

## Working agreement

- Start each child from current `refactor/integration`. Use `refactor/NN-topic`; never branch from another unfinished topic. Target `refactor/integration` explicitly for merges and PRs, never the repository default. Batch related changes, not unrelated fixes.
- No feature work, merge, release, automation or direct push to `main` during the refactor. The freeze is a working agreement, not a changed GitHub ruleset. Existing main-bound PRs #1676, #1683 and #1708 require reconciliation before cutover; do not automatically merge or close them.
- Do not run a Talos pipeline against this repo. Exercise individual contracts through isolated tests. Use disposable remotes and provider fixtures; reserve live credentials and destructive scenarios for an explicitly authorized test project.
- Evidence for every check mark: commit on integration, targeted green checks, behavioral regression cases for failure modes. Record measured before/after values for optimizations, not extrapolations. Mark partial work as open. Roll back by reverting the affected topic on integration, not by resetting main.
- At cutover compare `main` to the baseline, reconcile any drift, and require explicit owner approval for a single release PR. No automatic promotion.

## Delivery board

**7 of 26 acceptance items closed. Not release-ready.** This counts checks, not effort. The first five engineering branches are integrated. No live-provider acceptance, matched workload benchmark or release qualification has run.

**Next:** `refactor/07-dispatch-identity` (A3) — give inline stages an explicit per-attempt receipt, then race two reviews on one PR, reverse their completion order, and prove neither can sign the other's input. Follow with `refactor/08-landing` (A5) for the final provider write boundary. In parallel, `refactor/09-stage-policy` (B3) can unify the remaining policy readers without changing the CLI.

Work in dependency order within each row. Independent rows can proceed concurrently. Codes stay stable as branches close.

### A · Trust and recovery — `refactor/01-safety`

- [x] A1. Never reclaim an unreadable, malformed or ambiguous lease. Renew before each landing and abort on lost ownership.
- [x] A2. Bind sync to tested head and base. Refuse concurrent branch movement, missing merge receipts, changed bases, revoked exemptions and stale approvals.
- [ ] A3. Capture dispatch revision before verification and prompt rendering. Approval and blocking verdicts must never stamp a later revision, including overlapping dispatches.
- [x] A4. Refuse fallback after writes even when the terminal classification was quota. Preserve recoverable state.
- [ ] A5. Close residual check-to-merge races using provider-side conditions or explicit serialization. Prove tested and landed tree equivalence, interrupted-merge recovery and issue-only label invalidation.

### B · Verification and routing

- [x] B1. `refactor/02-selection`: invalidate workflow-dependent cached tests; make failed diffs explicit, select shared coverage once and batch file searches.
- [x] B2. `refactor/03-routing`: handle conditional validator fallthrough, declared order, duplicate PRs outside display bounds and blocked provider reads.
- [ ] B3. Align draft completion, role configuration, required-when, conditions and the merge gate with a single executable policy. Test disabled, omitted, invalid and conditional stages across all entry points.
- [ ] B4. Report actual PR vs candidate CI scope. Map script and Python changes conservatively, share shard selection and remove redundant setup. Replace prose-only tests with behavior where appropriate. Retain full release coverage.

### C · Portability and surfaces

- [x] C1. `refactor/04-providers`: correct GitLab CLI filters and pagination; scope Azure PRs and preserve project names containing spaces. Verify normalized results, errors and page boundaries.
- [x] C2. `refactor/05-dashboard`: prevent in-flight settings saves from dropping newer drafts, resolve the project registry once per Fleet poll, remove dead imports and helpers.
- [ ] C3. Separate model, runner, source control, work tracker, code review and CI capabilities. Validate combinations before writes; distinguish Git hosting from a different VCS. Support mixed providers with conformance cases for pagination, auth, cancellation, conditional writes and failures.
- [ ] C4. Safe large-prompt transport, fallback-aware context and timeouts, isolated profile health, normalized usage and strict unknown-usage budgets. Verify each supported harness, including custom stdin.

### D · Reduce repeated work

- [ ] D1. Remove dead shell state and unreachable alternatives, consolidate duplicate freshness and marker parsing. Preserve public and dynamic dispatch contracts.
- [ ] D2. Batch tree comparisons per revision pair; share role resolution and provider reads per snapshot. Check dispatch capacity before overlap analysis. Give observers one owner. Measure subprocess and provider counts.
- [ ] D3. Use one dashboard event snapshot; incrementally import appended usage. Check rotations, truncation, concurrent writers and idle refresh.
- [ ] D4. Treat CI pending as a wait, not a quality failure. Retain independently attested QA evidence only while head, base, spec, policy, environment and relevant inputs match. No model dispatch just to poll CI.
- [ ] D5. Build bounded impact evidence once. Supply stage-specific deltas and on-demand detail, measure rendered context and tool output. Never reuse a judgment as independent evidence.

### E · Deterministic engine and diagnostics

- [ ] E1. Version stage results; validate roles, verdicts, evidence and immutable inputs. Move comments, labels and approval writes into the driver, idempotent across interruption.
- [ ] E2. Record immutable run, attempt, issue, PR, head, base, spec and policy identity with verdict, duration, usage and side effects. Separate process success from acceptance. Redact secrets.
- [ ] E3. Explain and replay saved decisions offline without writes. Add capability reports and fault-injected adapter traces that reproduce stale reads, missing evidence and write interruptions.
- [ ] E4. Budget the full issue. Detect non-convergence, bound retries and offer actionable escalation. Schedule against provider, inference, CPU, memory, CI and overlapping files, not just lane counts.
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
| A3 | `7a4260b9` — `post-approval-dispatch`, body, stdin and QA driver fixtures passed. Driver refuses moved heads and superseded receipts. Inline clients without IDs still share a role/PR receipt. | Partial |
| A4, C4 | `ccb89e25` — `provider-quota-wait` (46), `runner-failover` (274), `llm-profiles` (188), `api-credits` (230) passed. Automatic health is profile-specific; startup still honors repository-wide quota waits. | A4 closed; C4 partial |
| B1 | `bd9e6273` — five selection/cache fixtures, 217 passing assertions, including overlapping mappings, failed discovery, strict mode and workflow invalidation. | Closed |
| B2 | `56594a97` — `stage-flow`, `collect`, `talos-next` and `talos-state-next` passed, including duplicate detection beyond the visible list. | Closed |
| B3, B4 | `7a4260b9` — draft completion, CI scope, prompt goldens, install ownership, QA profiles, CI parallelism and driver fixtures passed. Remaining work includes central policy evaluation and shared shard setup. | Partial |
| C1 | `591dd851` — 218 provider fixture assertions plus GitHub, GitLab and Azure routing scenarios passed. No live calls. | Closed for fixtures |
| C2 | `131e6f28` — settings and live update fixtures (69 + 9) passed. Chromium exercised delayed saves, recovery and reload for both editors. | Closed |
| D1, D2 | `7a4260b9`, `131e6f28` — removed unused state and imports; a driver dispatch has one observer owner; Fleet shares its registry read. Observer and live-update fixtures passed. No end-to-end speed claim. | Partial |
| D4, E2 | `7a4260b9` — `stage-start`, `hooks-post-stage`, `run-end-event`, `retro-report` and pending-CI fixtures passed. Events carry dispatch identity and pending waits no longer count as failed reviews. Evidence reuse and full input identity are open. | Partial |

The audit's seven-day window recorded 90.49M non-cache-read tokens, 55.1% on repeated issue/role pairs, and 31 CI-pending verdicts among 67 QA failures. These are historical observations, not estimates of recoverable waste. Re-estimate after A–C using measured throughput. No calendar estimate overrides a release gate.
