# Go qualification trial (#1722, #1727, #1738)

A disposable, private trial of the Go candidate on a synthetic project. Every
helper here is offline. The exceptions are `guard --remote` and `score-review`,
which make read-only `gh` calls, `guard --preflight`, which runs `claude auth
status`, and `drive.py`, the one step that writes to GitHub and starts Talos.
The operator runs `drive.py`.

| File | What it is |
|---|---|
| `trial.py` | guard, install-home, seed, corpus, plan, session, replay, collect, verdict, lanes, score-review |
| `drive.py` | runs the plan's sessions one after another, unattended, with a durable checkpoint |
| `seed/` | the synthetic `notes` project (stdlib Python, 6 unit tests) |
| `checklist/` | measures the #1722 risk checklist block with the candidate's own review code |

## What is measured and what is not

- **#1727 AC65, live.** Two comparisons, each in matched pairs with ABBA rotation:
  - lanes: L4 vs L8, queue batch 1, parallel 1;
  - queue: Q11 vs Q32, lanes fixed at 4.
  
  Each session has a common window, its own base branch (`trial/sNN`) and its own
  label (`trial:sNN`), and runs the same twelve issue bodies.

  The verdict advises only and never changes a default. It says advance only if
  `engineering.per_hour` gains in every pair, with mean > 2·SE, and nothing
  regresses: tokens per completed issue (more than 10% worse), delivered per hour,
  first-pass yield, product failures or eligible backlog. Any unknown value makes
  the result insufficient.
- **#1722, offline (`replay`).** Bytes of real renders, with no model and no tokens.
  - `switch_off_vs_on`: what `pipeline.consolidate_roles` changes on identical
    inputs, measured on the same candidate.
  - `actual_grouping`: grouping by identical cause tags, which runs in both arms
    and has no off switch. It is reported apart and is never attributed to the
    switch.
  - `claims.savings` is `null`. No savings are claimed.
  - The checklist's added cost compares the pre-checklist commit with the
    candidate: the template delta comes from real renders, the block from
    `checklist/`.
- **#1722, live.** Events now carry `prompt_bytes`. It is the size handed to the
  runner, only for an attempt that actually launched; unknown stays unknown and
  retries are counted. The plan has no consolidation arm, so live prompt bytes
  describe sessions and compare nothing.
- **#1738.** The guard requires `admission.provider_slots` unset and
  `admission.mode` static. The behaviour is covered by Go tests and is not
  measured live.

## One-time bootstrap (operator)

Use a shell with no paid route: no `ANTHROPIC_*`, `CLAUDE_CODE_USE_*`, Bedrock,
Vertex or OpenAI variables. The guard names any it finds and refuses.

```sh
R=<trial root>                          # holds target/, home/, talos and target.json
export TALOS_HOME=$R/home
export PATH=$TALOS_HOME/bin:$PATH
Q=<candidate checkout>/qualification

python3 -I $Q/trial.py guard --config $R/target.json --phase bootstrap --talos $R/talos --remote
python3 -I $Q/trial.py install-home --config $R/target.json --talos $R/talos
```

`install-home` runs the candidate's own installer:
- HOME, the Claude config and the agents home are all under
  `$R/install-sandbox`;
- with `--harness generic` it writes no Claude plugin, status line, agent skills
  or oracles;
- the trial home gets `bin/talos` (the candidate), `agents/`, `skills/` and
  `templates/`, and the hashes go in `home-assets.json`.

Next, seed the project:

```sh
python3 -I $Q/trial.py seed --out $R/seed
```

Copy `$R/seed/` into `$R/target`, commit it on `main` and push. Then set
`"trial_base": "<that commit>"` in `$R/target.json`.

```sh
python3 -I $Q/trial.py corpus --out $R/corpus --talos $TALOS_HOME/bin/talos   # spec-checks every issue
python3 -I $Q/trial.py plan --out $R/plan.json --pairs 3 --window 120 --follow 360
python3 -I $Q/trial.py replay --candidate $TALOS_HOME/bin/talos --before <binary built at the pre-checklist commit> \
  --source <candidate checkout> --out $R/replay
(cd <candidate checkout> && go test -count=1 -run 'TestMovedHeadsNeverLand|TestStaleCandidateIsCutAgain|TestRedDropsWhatWasBuiltOnIt|TestSpeculativeCandidateIsTakenOver|TestRedCandidateIsBisected|TestRemoteLock|TestConflictWithABatchPeerIsOnlySkipped' ./internal/queue/)
```

To check one session's launch conditions by hand without launching anything,
apply its arm, run the preflight, then restore:

```sh
python3 -I $Q/trial.py session start --config $R/target.json --plan $R/plan.json --session s01
PIPELINE_BASE_BRANCH=trial/s01 PIPELINE_LABEL_FILTER=trial:s01 python3 -I $Q/trial.py guard --config $R/target.json \
  --phase trial --plan $R/plan.json --session s01 --talos $TALOS_HOME/bin/talos --remote --preflight
python3 -I $Q/trial.py session end --config $R/target.json --plan $R/plan.json --session s01
```

## Launch (operator, once the other lanes are clear)

```sh
python3 -I $Q/drive.py --config $R/target.json --plan $R/plan.json --corpus $R/corpus \
  --talos $TALOS_HOME/bin/talos --state $R/drive --other-home $HOME/.talos --detach
```

Pass `--other-home` once for every Talos home on the machine. The driver starts
in a new process session with no terminal and prints its pid, log
(`$R/drive/drive.log`) and checkpoint (`$R/drive/state.json`). No shell needs to
stay open.

Each attempt, in order:

1. **Wait.** Every `--other-home` and the trial home must show no live run in
   `run --list`, and the process table must have no foreign `talos run` driver.
   An unreadable home counts as busy. The driver waits up to `--max-wait`
   (default 720 min), then exits 3, paused, with the reason in the checkpoint.
2. **Apply the arm and preflight**, before any GitHub write:
   - target identity and history;
   - no paid env;
   - Claude settings;
   - `claude auth status`: `claude.ai` with a subscription, first-party API;
   - the trial home's assets as installed, with the candidate first on `PATH`;
   - every role on Claude 5.5 with no fallback;
   - the arm's keys;
   - the effective `base_branch` and `issues.label_filter`;
   - the remote: private, read-only Actions, no secrets.

   On any refusal it restores the config and pauses (exit 3).
3. **Prepare**, idempotent: the attempt's branch from `trial_base`, its label and
   twelve issues assigned to `@me`, found again by label and title, checkpointed
   one issue at a time. Then the other-runs check runs once more.
4. **Run.** One foreground `talos run --lane auto --refill … --max-iterations 200`
   per lane of the arm, polled every `--poll` seconds (default 60).
5. **End.** The attempt ends after the window when every lane has exited, or at
   the follow-through limit, through `run --stop`, then `--now`. The driver then
   restores the config byte for byte and collects the window into
   `$R/drive/results/sNN/`.

An attempt is **invalid**, and the session gets one more attempt
(`--max-attempts`, default 2) with base `trial/sNN-a2` and label `trial:sNN-a2`,
in these cases:
- a lane stops on a provider wait (quota, rate limit, provider slot): the
  driver waits `--quota-wait`, default 60 min, first;
- another run appears;
- the trial config changes under the attempt;
- the driver was lost while the attempt ran.

A session out of attempts is **abandoned**, and its pair counts as incomplete.

A lane that stops on `cap` or `no-free-lane` is a **harness fault**, not a
provider limit. `cap` is the router's issue-lease cap, `issues.max_parallel`
(default 1), with `held=` the leased issues; `run.max_lanes` caps only lane
worktrees. Each session sets `issues.max_parallel` to the arm's lane count, and
the preflight checks the effective value (after any profile `max_parallel`),
refuses `TALOS_RESOURCE_SLOTS`, and refuses lane homes left by an earlier
attempt (`lane-homes-left`). On a harness fault the driver stops the lanes,
restores the config, marks the attempt invalid without counting it, and pauses
(exit 3) with no quota wait. An attempt an older driver filed as
`provider-wait reason=cap` is read the same way. Lanes run with
`PYTHONDONTWRITEBYTECODE=1`, so verify runs leave no bytecode to dirty a lane or
land in a PR; new seeds also carry a `.gitignore` for it.

**Resume.** Run the same command again. One driver holds `$R/drive/drive.lock`,
and the checkpoint refuses a changed plan or config. An attempt that was running
when the driver died is recovered: its runs are stopped, the config is restored
and the attempt is marked invalid. It is never collected.

**Stop.** `kill <pid>` stops the driver; its lanes keep going until a resume
stops them. To stop them now:

```sh
TALOS_HOME=$R/home talos run --list
TALOS_HOME=$R/home talos run --stop <id>
```

When every session is done, the driver writes `$R/drive/results/verdict.json`.

## Never

- It never touches `~/.talos`, a real profile, a repo default or a Claude
  setting. The only config it writes is `$TALOS_HOME/talos.pipeline.json`
  inside the trial root, restored after every session.
- It never uses a paid API, a gateway, a fallback runner or any model other than
  Claude 5.5.
- It never publishes the private answer key.

## Caveats

- `$R/target.json` names the private repository, so it stays in the trial root.
  The repository's name and local paths never go in tracked files.
- `corpus/answer-key.json` is private. The review cases (R1–R4 defects, C1–C2
  controls) are not driven. Score them with `score-review` after opening their
  PRs by hand.
- `run --list` sees runs from Talos with run control. Older installs are covered
  by the process-table check.
- Invalid attempts leave their branches, issues and PRs in the disposable repo.
