# Talos refactor tracker

**Integration:** `refactor/integration` · **Frozen baseline:** `main` at `0ed214839f2ff2338e5c4095d554e5a393ab76bd` · **Execution:** direct development, not Talos orchestration.

Keep the working CLI, deterministic driver, installed layouts, provider behavior, recovery semantics, independent judgments and native verification. Replace duplicate decisions behind those interfaces; do not start a second engine or split files for their size alone. A rewrite would have to recreate implicit behavior before closing the known races.

## Working agreement

- Start each child from current `refactor/integration`. Use `refactor/NN-topic`; never branch from another unfinished topic. Target `refactor/integration` explicitly for merges and PRs, never the repository default. Batch related changes, not unrelated fixes.
- No feature work, merge, release, automation or direct push to `main` from this program. The freeze is a working agreement, not a changed GitHub ruleset. Do not automatically merge, close or retarget existing PRs.
- Do not run a Talos pipeline against this repo. Exercise individual contracts through isolated tests. Use disposable remotes and provider fixtures; reserve live credentials and destructive scenarios for an explicitly authorized test project.
- Evidence for every check mark: commit on integration, targeted green checks, behavioral regression cases for failure modes. Record measured before/after values for optimizations, not extrapolations. Mark partial work as open. Roll back by reverting the affected topic on integration, not by resetting main.
- At cutover compare `main` to the baseline, reconcile any drift, and require explicit owner approval for a single release PR. No automatic promotion.

## Delivery board

**22 of 26 acceptance items closed. Not release-ready.** Count acceptance criteria, not branches or effort. The remaining four require external evidence or a release decision. Keep the new policies opt-in. A historical log review is not a trial.

**Main drift:** [#1683](https://github.com/benmarte/talos/pull/1683) (`72aec2e20c`) and [#1708](https://github.com/benmarte/talos/pull/1708) (`ac0c802e83`) landed outside this program. Both changes are reconciled on integration. Keep `0ed214839f` as the original benchmark, not the deployment target.

**Remaining release gates, in order:**

1. **F1:** Name disposable GitHub, GitLab and Azure projects with scoped permissions, supported runner versions and a spending cap. Exercise real pagination, auth expiry, cancellation, conditional writes, lost acknowledgements, provider cleanup and actual inference including Pi inline. Verify live plugins separately. Never use this repository as the test project.
2. **E5 / F2:** Save paired trials of equivalent work including failures and retries. Pin the toolchain, required checks, input and trial slot. Independently adjudicate defects per role, escapes and regressions. Run the [offline comparison](../docs/reference.md#replay-a-recorded-run); include missing coverage. Do not drop protections or claim model savings from CLI timings.
3. **F3:** Exclude draft [#1676](https://github.com/benmarte/talos/pull/1676) (`7657a0e1`) from this release. Its gate expects the removed `designer_on` and `stage_allowed` and passes flags via the old `issue-side` path, not unified `next`. Do not resolve the textual conflicts by taking its router. A later port needs the shared stage policy, lease-aware routing, label and approval invalidation tests. If main incorporates it first, stop and requalify.
4. Fetch the then-current main, reconcile new drift on a child, review the full integration diff, run release CI and follow [migration and rollback](../docs/reference.md#trying-the-refactor-before-release). Only after owner approval open one release PR. No direct main update.

### A · Trust and recovery — `refactor/01-safety`

- [x] A1. Never reclaim an unreadable, malformed or ambiguous lease. Renew before each landing and abort on lost ownership.
- [x] A2. Bind sync to tested head and base. Refuse concurrent branch movement, missing merge receipts, changed bases, revoked exemptions and stale approvals.
- [x] A3. Capture dispatch revision before verification and prompt rendering. Approval and blocking verdicts must never stamp a later revision, including overlapping dispatches.
- [x] A4. Refuse fallback after writes even when the terminal classification was quota. Preserve recoverable state.
- [x] A5. Close residual check-to-merge races using provider-side conditions or explicit serialization. Prove tested and landed tree equivalence, interrupted-merge recovery and issue-only label invalidation.

### B · Verification and routing

- [x] B1. `refactor/02-selection`: invalidate workflow-dependent cached tests; make failed diffs explicit, select shared coverage once and batch file searches.
- [x] B2. `refactor/03-routing`: handle conditional validator fallthrough, declared order, duplicate PRs outside display bounds and blocked provider reads.
- [x] B3. Align draft completion, role configuration, required-when, conditions and the merge gate with a single executable policy. Test disabled, omitted, invalid and conditional stages across all entry points.
- [x] B4. Report actual PR vs candidate CI scope. Map script and Python changes conservatively, share shard selection and remove redundant setup. Replace prose-only tests with behavior where appropriate. Retain full release coverage.

### C · Portability and surfaces

- [x] C1. `refactor/04-providers`: correct GitLab CLI filters and pagination; scope Azure PRs and preserve project names containing spaces. Verify normalized results, errors and page boundaries.
- [x] C2. `refactor/05-dashboard`: prevent in-flight settings saves from dropping newer drafts, resolve the project registry once per Fleet poll, remove dead imports and helpers.
- [x] C3. Separate model, runner, source control, work tracker, code review and CI capabilities. Validate combinations before writes; distinguish Git hosting from a different VCS. Support mixed providers with conformance cases for pagination, auth, cancellation, conditional writes and failures.
- [x] C4. Safe large-prompt transport, fallback-aware context and timeouts, isolated profile health, normalized usage and strict unknown-usage budgets. Verify each supported harness, including custom stdin.

### D · Reduce repeated work

- [x] D1. Remove dead shell state and unreachable alternatives, consolidate duplicate freshness and marker parsing. Preserve public and dynamic dispatch contracts.
- [x] D2. Batch tree comparisons per revision pair; share role resolution and provider reads per snapshot. Check dispatch capacity before overlap analysis. Give observers one owner. Measure subprocess and provider counts.
- [x] D3. Use one dashboard event snapshot; incrementally import appended usage. Check rotations, truncation, concurrent writers and idle refresh.
- [x] D4. Treat CI pending as a wait, not a quality failure. Retain independently attested QA evidence only while head, base, spec, policy, environment and relevant inputs match. No model dispatch just to poll CI.
- [x] D5. Build bounded impact evidence once. Supply stage-specific deltas and on-demand detail, measure rendered context and tool output. Never reuse a judgment as independent evidence.

### E · Deterministic engine and diagnostics

- [x] E1. Version stage results; validate roles, verdicts, evidence and immutable inputs. Move comments, labels and approval writes into the driver, idempotent across interruption.
- [x] E2. Record immutable run, attempt, issue, PR, head, base, spec and policy identity with verdict, duration, usage and side effects. Separate process success from acceptance. Redact secrets.
- [x] E3. Explain and replay saved decisions offline without writes. Add capability reports and fault-injected adapter traces that reproduce stale reads, missing evidence and write interruptions.
- [x] E4. Budget the full issue. Detect non-convergence, bound retries and offer actionable escalation. Schedule against provider, inference, CPU, memory, CI and overlapping files, not just lane counts.
- [ ] E5. Pilot content-addressed evidence reuse and deterministic risk routing. Compare unique confirmed defects per role, escaped defects, retries and cost on matched tasks before relaxing any optional checks. Mandatory protections remain mandatory.

### F · Release qualification

- [ ] F1. Direct integration tests on macOS and Linux. Rehearse install, upgrade, rollback, configuration compatibility, duplicate execution, concurrent writers, cancellation and recovery. Validate browser surfaces and provider/harness matrix separately from fixtures.
- [ ] F2. Compare matched workloads against the baseline. Record median and tail latency, tokens per comparable completion, cache writes/reads, subprocesses, API calls, test CPU and elapsed time, unique defects and regressions. No claim of savings from removing verification.
- [ ] F3. Resolve existing PR overlap, review the integration diff, publish migration notes and obtain release approval. No promotion from integration before this gate.

## Required pilot before promotion

Wait until the active downstream project work is complete. Leave the installed plugin, its backing checkout and the working project's queue alone. No scheduled jobs or live judging during offline qualification.

- [ ] Freeze the downstream pilot revision and a representative task set with independently verified outcomes. Use a disposable copy, separate `TALOS_HOME`, scoped provider permissions and an approved spending limit. Never run both versions on a live queue.
- [ ] Rehearse the installed version against the candidate with identical inputs, check requirements and environment. Include a multi-commit change, a substantive review correction, CI waiting, a retry, cancellation and interrupted recovery. Save independent [measurements](../docs/reference.md#the-bench-suite). Use the same capture method on both sides; do not compare a new instrumented run to old partial logs.
- [ ] Inspect failed and unmatched trials first. Reject double writes, lost work, weaker verification, identity drift and new escapes. Record adjudicated defects **by role** and costs including failed attempts. Absence of judge scores or calls is unknown coverage, not a win. Recheck rollback, private data handling and the dashboard under the actual service account.
- [ ] Collect owner sign-off on pilot findings and the remaining host/harness matrix before even opening a release PR. Keep private logs and customer identifiers out of this tracker.

The [quality review](../docs/reference.md#quality-reviews) is a source of hypotheses, not approval. Start with `quality run --dry-run`. Confirm the cause, propose one change on a child branch, replay fixed tasks and check the next sprint for regressions. Never train on the judge's own output as ground truth.

## Evidence ledger

| Work | Evidence | Status |
|---|---|---|
| Isolation | Integration branched from `0ed2148`; existing local edits and audit artifact excluded. Requested a graceful stop for existing clone-local runs. | Set up |
| A1, A2 | `7a4260b9` — `queue-run` (129 assertions), `merge-queue-remote-lock-1140`, `mergebase`, candidate, union sync, sync-then-batch and status fixtures passed. | Closed at preflight |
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
| A4, F3 | `dfea3483` — #1683 reconciled. Quota replay (117), provider wait (61), timeout (64), checkpoint, saved-work recovery, profile health and failover passed. | Drift integrated |
| A5, C3 | `39d36666`, `16ac4bb7` — landing recovery (29), guard (43), SHA (129), queue-run (134), drain (29), status, candidate, lease and post-merge callers passed. Separate issue/PR holds, changed Azure authority, refused vs lost responses, untrusted markers, board failure, no duplicate close, and tested tree vs reachable merge commit. | Closed for cooperating writers; keep host protections |
| B4 | `24bb73fa` — 328 assertions across 13 fixtures including actionlint. Eight-shard selection listed the same 64/559 tests, 2.08–2.36 → 0.62–0.73 s. Full plan listed 559/559; listing is not execution. | Closed; no hosted timing claim |
| D1, D2 | `a85d9d69`, `f68a5f84`, `a35923fe` — Git calls for one/eight union conflicts 20/55 → 14/21, same trees. Routing policy reads 2 → 1; untied priority and resume 6 → 1 provider calls each. Twenty issues: open-start scans 220 → 20. Mergebase, routing, spec change (166), observer (137), prompt (248), prompt golden (40) and driver (130) passed. | Closed |
| F3, C2 | `66a35f81`, `0ad6af1d` — #1708 request deadlines coexist with shared snapshots. Blocked-read (44), tunnel, live update, links and snapshot checks passed. Browser rendered project dashboard and settings in a disposable project. | Drift integrated |
| D5 | `49193bef` — 512 assertions. Warm reviewer prompt 2,443 → 2,390 bytes; unchanged reviewer 4 → 3 provider reads. Docs selected 190 of 1,265,924 bytes with 205,473 peak Python allocation bytes. Oversized patches may use disk; later model reads unknown. | Closed; not a token estimate |
| C3, C4 | `c7bceda1`, `12745633`, `16ac4bb7` — capabilities (88), six headless runners (37), profiles (193), failover (274), timeout (64), API credits (230). Mixed GitHub transports and hosted review with local CI; Git required, unrelated namespaces refused. Five stdin runners carried 200 KiB. Antigravity accepted 131,071 bytes, rejected oversize/NUL. | Closed for offline contracts; live checks F1 |
| E1, E2 | `2ca68ff8`, `282a77ad` — stage results (40), approval dispatch (44), stage start (41), runner usage (211), replay (28), hooks, spend and retro passed. Opt-in judgments include docs re-stamps; edit-capable stages remain distinct. Repaired a partial comment/label write and refused a mid-write push. Failed or missing receipts are not proof of success. | Closed for driver judgments |
| E5, F2 | `282a77ad` — effectiveness (21) checks matching, indexed retries, partial costs, ambiguous samples and adjudicated IDs. No measured real-model spend, unique defect yield or escape rate yet. | Open |
| E5, F1, F2 | Local reports now separate CI waits, available costs, retries, review signals and optional advisory grading. Offline historical preflight found duplicate merges, unscoped records and no comparable judge or dispatch pairs. Bench export and paired failure costs support a prospective pilot; they cannot reconstruct the missing observations. | Open for independent pilot |
| F1 | macOS arm64 Bash 3.2/Python 3.9 and Ubuntu 24.04 arm64 Bash 5.2/Python 3.12. Eight installer selections, global/project install, upgrade from v0.28.0 and frozen baseline and reinstall rollback. 163 sampled hashes/modes restored, configs and user scripts preserved. Direct custom stdin, fallback and timeout exercised. At `a35923fe`, 579 assertions across 11 Linux fixtures with network disabled, including landing, results, usage and replay. | Open for live qualification |
| F2 | Ten alternating matched trials per local workload vs `0ed21483`, macOS. Median / nearest-rank p95 wall ms: flow 525.7 / 546.7 → 161.3 / 168.6 at `49193bef`; validator prompt 994 / 1,354 → 826 / 1,150 at `a35923fe`. CPU ms: flow 496.7 / 513.9 → 150.4 / 158.3; prompt 861 / 1,166 → 707 / 990. PATH launches 9 → 3 and 62 → 51 respectively, one stub read each. Same active stages, extra enabled-stage field; exact normalized 840-byte prompt. At n=10 p95 is the maximum. | Open for matched completions |

The audit's seven-day window recorded 90.49M non-cache-read tokens, 55.1% on repeated issue/role pairs, and 31 CI-pending verdicts among 67 QA failures. These are historical observations, not estimates of recoverable waste. Re-estimate after A–C using measured throughput. No calendar estimate overrides a release gate.
