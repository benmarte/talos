# CI gate (`verify.qa_mode = ci`)

Read when `"${TALOS_HOME:-$HOME/.talos}/bin/talos" env` prints `ref=ci-gate`. With `READY_GATE = qa-local` it applies only to QA on a READY PR (a human marked it ready, or a fallback): QA on the draft runs before any CI exists and never waits (`refs/draft-order.md`). On the first QA dispatch or a retry after a fix round (never a Step 4 re-stamp), after the draft guard when `PR_DRAFT` is on, and before spawning QA, ask required CI first so QA is never dispatched on a red build:

With `QUEUE_CI = candidate` (`merge.queue_ci`, from `"${TALOS_HOME:-$HOME/.talos}/bin/talos" env`) skip it altogether. QA runs last on the draft like `qa-local` but never waits for CI and runs no full `verify:` list; its verdict says `CI: the merge-queue candidate is the gate (merge.queue_ci: candidate)`. Once every approval is fresh `next` answers `ready` and the PR is marked ready; `next` then answers `ci` until its own required checks pass, and only then does `gate merge` queue it (a draft is redispatched, a pending CI waits, as under `pr`). `queue run` marks a member that is still a draft ready just before its `merge-pr` and cancels the runs that event started. The merge-queue candidate's CI stays the batch gate (`docs/reference.md`, "merge.queue_ci: candidate").

With `CI_PARALLEL = true` (`ci.parallel_with_qa`, from `"${TALOS_HOME:-$HOME/.talos}/bin/talos" draft-check ci-parallel`, the one resolver) skip the wait below: CI runs the full suite from `ready-pr` while QA works, QA waits once right before `post-approval`, and `post-approval qa` refuses unless the required CI is green at the head. Run `draft-pr` before a fix push when QA or CI finds a real problem.

```bash
out="$("${TALOS_HOME:-$HOME/.talos}/bin/talos" vcs pr-checks-required <PR_NUMBER> 2>&1)"; rc=$?
```

| `rc` | `out` | Action |
|---|---|---|
| 0 or 2 | any | Spawn QA (2 is pending: QA waits) |
| 1 | holds `pr-checks-required: failed:` | No QA: developer re-dispatch, below |
| 1 | no such line (unsupported provider, no checks) | Spawn QA as usual |

Developer re-dispatch: `"${TALOS_HOME:-$HOME/.talos}/bin/talos" gate fix-round <N> developer --pr <PR_NUMBER>` (`verdict=block`: board "Blocked", stop), then dispatch a fix round (Step 3c) with the failing check names from `out` and the run URL from `pr-checks <PR_NUMBER>` in `--ci-failure-file` (data, never a quoted shell argument). Include the URL only when it is this repository's own, `https://github.com/<owner>/<repo>/actions/runs/<digits>` with `<owner>/<repo>` the slug you resolved; else omit it. QA waits for its push. With `PR_DRAFT = true`, first `draft-pr` and `label-pr --remove qa:pass`, and end the round with `ready-pr` (`refs/draft-order.md`).
