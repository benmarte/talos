# Talos

> *The bronze automaton that patrols your backlog.*

**[Website: benmarte.github.io/talos](https://benmarte.github.io/talos/)** · [Install](#install) · [Quickstart](#quickstart) · [Reference](docs/reference.md)

Talos turns the issues you queue into merged pull requests. Label an issue `pipeline:ready`, and Talos checks that it is real, writes a spec with acceptance criteria, has a developer agent build it test-first, reviews the pull request for quality and security, proves every criterion with your own tests, and merges it, posting each step on the issue and the PR. One queue, any model, any harness, any tracker.

Talos is an agnostic **issue-to-PR orchestrator**. Label an issue `pipeline:ready` and Talos walks it through validator, spec, developer, docs, review, security, QA and a squash merge, with your own test commands as the gate. It keeps nothing resident: the state lives in labels and comments on the issue and PR, plus a local events log.

It is code-driven by default: `/talos:pipeline` starts `scripts/talos.sh run`, the deterministic orchestrator, once. Code decides the next step, runs the gates and calls the model only for the stage work itself; the session acts only when the driver stops on something that needs judgment. `execution.orchestrator: llm` opts back into the loop where the session dispatches each stage as a subagent.

- **Trackers:** GitHub (the `gh` CLI or a token), GitLab, Azure DevOps, or a local `plan.md` checklist.
- **Harnesses:** Claude Code natively; pi, Codex CLI, Gemini CLI, Antigravity, or any agentic CLI (including a local llama.cpp model) as the stage runner.
- **Notifications:** Slack, Discord, Teams, Buzz and a generic command sink.
- **Safe by default:** approvals bound to the PR head SHA, draft PRs with one CI run that works in parallel with the final QA (`ci.parallel_with_qa`; the CI gate is `merge.required_checks`, for example one aggregate `ci-complete` job), a forbidden-files gate, secrets only by reference, and an opt-in token budget guard (`limits.tokens_per_issue`, unset by default).

## Why Talos

- **Any LLM, any harness, any tracker.** Pick the model for each project and each role with [profiles](#switching-llms-profiles): Claude, another hosted API, or a model on your own machine. Run the stages from Claude Code or any agentic CLI ([per harness](docs/reference.md#per-harness)), and work from GitHub, GitLab, Azure DevOps or a plain `plan.md` ([providers](docs/reference.md#providers-and-prerequisites)).
- **Code drives, models do the stage work.** Routing, gates and merges are deterministic code; each stage is a fresh agent with one job. State lives in labels, comments and a local events log, so a stopped run resumes from any session, on any model ([the stage flow](docs/reference.md#the-stage-flow)).
- **Safe by default.** Approvals name the commit they reviewed ([head SHA](docs/reference.md#approvals-bound-to-the-head-sha)), your own tests and required checks decide, a [forbidden-files gate](docs/reference.md#forbidden-files-gate) blocks keys and credential files, and one role, such as an adversarial review, can run on a second model ([per-role overrides](docs/reference.md#per-role-model-effort-and-runner)).
- **Watch it work.** A [status line](#status-line) in your terminal for every harness, a live Fleet dashboard across your projects and a [map for each project](#project-map), [settings pages](docs/reference.md#settings-page), a [Buzz plugin](#buzz-plugin), and a read-only view [on your phone](#from-your-phone-cloudflare-tunnel) behind your own login.
- **Settings per project, kept on your machine.** One user file holds each project's profile, models and switches, editable on the settings pages, so a choice that only fits your machine never lands in the repo ([per-project user overrides](docs/reference.md#per-project-user-overrides)).
- **Its own identity on GitHub.** `talos.sh github-app` gives agents a GitHub App of yours, so they act as `<app>[bot]` with tokens that last an hour instead of your login ([GitHub App identity](docs/reference.md#github-app-identity)), and the `talos-gates` status lets GitHub refuse a merge that skipped a stage ([Talos gates](docs/reference.md#talos-gates-as-a-required-check)).
- **Merges in order.** An optional [merge queue](docs/reference.md#merge-queue) (`merge.queue`) tests each PR on top of the ones ahead of it, with Talos's own queue or your provider's, and shows its position on the PR.
- **Tells the room.** Slack, Discord, Teams, Buzz or a command of your own hear when work moves ([notifications](docs/reference.md#notifications-1)).

## What's new in v0.29.0

Read the [upgrade and rollback instructions](docs/reference.md#upgrading-from-v0280) before updating. Stop active runs, finish pending merges and back up the Talos home first.

- **Less repeated review.** With a complete [independent risk policy](docs/reference.md#automatic-selection-pipelineconsolidate_roles), routine issues can combine triage and specification. Developers see related findings together. After two blocked revisions, all enabled specialists join on subsequent revisions. Mandatory reviews start on the first revision. Use `pipeline.consolidate_roles: false` to opt out.
- **Safer handoffs.** Talos checks test mappings before implementation, binds judgments to the revision under review and supports [owner approval of designs](docs/reference.md#design-before-the-build). Interrupted work is saved locally. `talos.sh run --handoff` shows where to resume.
- **More useful lanes.** [Multi-lane runs](docs/reference.md#multi-lane-repos) can release clean checkouts while CI runs, refill from an explicit issue list and wait out temporary limits. Each run keeps its starting settings. You can cap concurrent verification, set stage timeouts and try [parallel reviews](docs/reference.md#parallel-review-inference) separately.
- **Dashboard controls.** [Fleet](docs/reference.md#the-fleet-view) can show lanes across participating local installations. Choose a project folder, start a detached issue run, or stop an individual lane after its stage or immediately.
- **Measure the results.** [Replay a run](docs/reference.md#replay-a-recorded-run), compare [completed work per hour](docs/reference.md#throughput-trial) and inspect [quality reports](docs/reference.md#quality-reviews). Before switching hosts, check [provider capabilities](docs/reference.md#providers-and-prerequisites) with `bash scripts/pipeline-vcs.sh capabilities`.

## How it works

An issue moves by label: `pipeline:ready` (you queue it), validator, PM spec, developer (opens the PR), then docs, reviewer and security, QA, and the merge. Each stage is a fresh agent that posts its verdict as a comment and an approval label bound to the PR head SHA; code, not an LLM, routes between stages, runs the gates and merges. With draft PRs (the default) review runs on the draft, a single fix round covers all findings, and CI runs once before QA. A real defect a review finds in the change's reach (the functions holding a changed line, what they call, and their direct callers) is fixed in the same PR, on changed lines or not; one outside the reach is only listed in the review comment for you. A dispatched reviewer, security or adversarial approval must say what it checked at that head (behaviour, callers, boundaries, edge cases), and findings that reviewers label alike reach the developer as one task ([approvals](docs/reference.md#approvals-bound-to-the-head-sha)); the [quality report](docs/reference.md#quality-reviews) counts repeat findings and cost per merged issue. Every stage except the developer can be switched off with `roles.*`, and only a person queues work, clears a block or merges when `merge.auto` is false.

The order is a repo's own choice: `pipeline.stages` lists the stages in sequence and `pipeline.stage_when.<stage>` gives per-stage conditions (`labels:<label>`, `diff_touches:<glob>`) that must all match, so a stage can be dropped or skipped entirely. With neither key set, the order above is the default and routing is unchanged. Details: [The stage flow](docs/reference.md#the-stage-flow).

To see what will be built before it is built, set `roles.designer: true` (default `false`): a `designer` stage after the PM spec adds a `## Design` section to it, with Mermaid diagrams for CLI and backend changes and, for UI changes, an HTML comp from the repo's own styles; with `qa.browser: playwright` the designer screenshots the comp and renders the diagrams to pictures and shows them on the issue; once the change is built, QA adds screenshots of the built page next to the comp (UI) and the merge adds a `Built in PR` line (CLI and backend). Details: [Design before the build](docs/reference.md#design-before-the-build).

For specs that touch risky ground, list the areas in `pipeline.risk_areas` (for example `["tenant data", "auth/authz/MFA", "credentials", "isolation", "migrations", "egress", "approval/go-live gates"]`; empty by default, which switches this off). An issue whose title, body or spec names one gets a `threat` stage between the PM spec and the developer: the security agent reads the spec, not code, and appends a `## Threat model` section of `(test)` criteria that the developer proves with tests and QA maps like the PM's. Details: [Threat model before the build](docs/reference.md#threat-model-before-the-build).

## Install

Claude Code plugin (installs the required [agent-skills](https://github.com/addyosmani/agent-skills) plugin as a dependency):

```
/plugin marketplace add benmarte/talos
/plugin install talos@talos
```

Any harness, or to share one copy across repos:

```bash
git clone https://github.com/benmarte/talos
bash talos/install.sh --global     # installs to ~/.talos (re-run after git pull)
```

`install.sh` builds native Talos from the checkout (it needs Go, the version in `go.mod` or newer) and runs its installer, which puts the program at `~/.talos/bin/talos`. Your settings and the scripts of an earlier install stay as they were. Running jobs keep the program they started with, and `install.sh --rollback` brings back the version the last update replaced ([details](docs/reference.md#install)).

Re-running `install.sh` also brings agent-skills to upstream's latest: the Claude plugin with `--global`, the repo's `.claude/skills` copies with a per-repo run (`--no-agent-skills` opts out; [what is overwritten](docs/reference.md#install)).

With `--global`, the re-run also refreshes the `talos` plugin itself: Claude Code runs a versioned copy of the plugin taken at install or update time, not the checkout, so `install.sh` updates that copy (`claude plugin update talos@talos`) after installing it. Restart open Claude Code sessions (or run `/reload-plugins`) to load it.

`install.sh` also ships the latest [TanStack Oracles](https://github.com/TanStack/oracles) skills: the package's `skills/` and `docs/` go to `<repo>/.claude/oracles/` (`--global`: `~/.talos/oracles/`), with pointer skills in `.claude/skills/` (`--global`: the Claude config's `skills/`) that read the repo's `node_modules` copy first and the vendored one otherwise. Your repo's `@tanstack/oracles` dependency is never added or upgraded. The developer and reviewer use the skills only in repos that depend on Oracles; `oracles-explore` and `oracles-setup` are operator-run. `--no-oracles` opts out; `TALOS_ORACLES_SOURCE=<dir>` replaces the npm fetch ([details](docs/reference.md#install)).

Installing from source needs `bash`, `git` and Go (the `go.mod` version or newer). Native Talos, its dashboard and the default installer need no Python. The pipeline needs no tracker CLI: Talos calls the GitHub, GitLab and Azure DevOps APIs with a token, and `gh`, `glab` or `az` is only a login fallback. Some optional integrations still use one, such as `gh` with the `project` scope for a Projects v2 board. `python3` is needed only by the legacy Bash path (the shell scripts in `~/.talos/scripts`, such as `talos.sh`, and `TALOS_INSTALLER=bash`), the external qualification harness in `qualification/` and this repository's own development tools; your project may need it for its own build or tests. Details: [Install and setup](docs/reference.md#install-and-setup). Upgrading: [from v0.28.0](docs/reference.md#upgrading-from-v0280), [from v0.27.0](docs/reference.md#upgrading-from-v0270), [from v0.26.0](docs/reference.md#upgrading-from-v0260), [from v0.25.0](docs/reference.md#upgrading-from-v0250), [from v0.24.0](docs/reference.md#upgrading-from-v0240), [from v0.23.0](docs/reference.md#upgrading-from-v0230), [from v0.22.2](docs/reference.md#upgrading-from-v0222), [from v0.22.1](docs/reference.md#upgrading-from-v0221), [from v0.22.0](docs/reference.md#upgrading-from-v0220), [from v0.21](docs/reference.md#upgrading-from-v021), [from v0.20](docs/reference.md#upgrading-from-v020), [from v0.19](docs/reference.md#upgrading-from-v019), [from v0.18](docs/reference.md#upgrading-from-v018).

## Quickstart

```bash
bash talos/install.sh /path/to/repo           # per-repo setup; then copy talos.pipeline.json.example (or run /talos:setup)
talos bootstrap-labels                        # from inside the repo (needs install.sh --global): creates the pipeline:* labels
gh issue edit 42 --add-label pipeline:ready   # queue an issue
```

Then, in Claude Code, inside the repo:

```
/talos:setup       # once: detects your provider and test command, writes the config
/talos:pipeline    # drives the queue; re-run it to resume after a stop
```

Without Claude Code: `talos run` (the same driver `/talos:pipeline` starts; `talos` is the installed program, `~/.talos/bin/talos`), or tell any agentic CLI `Read ~/.talos/skills/pipeline/SKILL.md and follow it`. A minimal config is `{ "base_branch": "main", "verify": ["npm test"] }`; every key is in the [config reference](docs/reference.md#config-key-reference). `talos.sh run` also works from a Claude Code cloud session (claude.ai/code) on a GitHub repository, without the project board: [Running in a Claude Code cloud session](docs/reference.md#running-in-a-claude-code-cloud-session).

To work several issues at once, give each driver its own checkout: mark each one with `touch <checkout>/.talos-lane-home` and start `talos run --lane auto` once per lane. Each driver claims a free checkout, and when none is marked free it creates a lane worktree on demand (up to `run.max_lanes`, default 4) and removes it again when the run is done. The merge queue lands their PRs one at a time. See [Multi-lane repos](docs/reference.md#multi-lane-repos). `talos_throughput.py report` measures completed engineering per hour, so lane counts can be compared ([Throughput trial](docs/reference.md#throughput-trial)). If several test suites at once overload the machine, `admission.verify_slots` (off by default) limits how many run at a time: [Limiting concurrent test runs](docs/reference.md#limiting-concurrent-test-runs).

## Repo guides: REVIEW.md and VERIFY.md

Two optional files on your base branch tell the stages what you know about the repo. `REVIEW.md` (what failure looks like here, paths to skip, how to report) goes into the reviewer, security and adversarial prompts; `VERIFY.md` (how to start the app, which specs cover which area, flaky checks) goes into the QA prompt. Both are repo guidance below Talos's own rules: they can narrow or add checks, never turn off a gate. Start from [templates/REVIEW.md.example](templates/REVIEW.md.example) and [templates/VERIFY.md.example](templates/VERIFY.md.example); the details are in [docs/reference.md](docs/reference.md#repo-guides-reviewmd-and-verifymd).

## Status line

`install.sh --global` wires Claude Code's status line to `scripts/talos-status.sh` (an existing one is chained, shown above the Talos line, and `--statusline-undo` restores it), which reads the local events log (no network call, no model tokens):

```
talos #7 stage: qa ●●●●◐○ 3.41M · cache read 48.20M · profile: local · dashboard ↗ · board ↗
```

One dot per stage (validator, pm, developer, review, qa, merge): done, running, pending, then the tokens spent on the issue so far, then its cache reads, which are not part of that total (the part is absent when no run recorded them). The running (else first pending) stage is labelled `stage: <name>`, and `profile: <name>` names the profile this checkout resolves as plain text, so it shows with the links off too: `TALOS_PROFILE`, else the user file's `projects.<slug>.agents.profile`, else the repo file's `agents.profile`, else the user file's `agents.profile` (each layer replaces the one below; no profile resolved means no segment). The line ends with clickable [OSC 8](https://gist.github.com/egmontkob/eb114294efbcd5adb1944c9f3cb5feda) `dashboard ↗` (this project's page on the [served dashboard](#project-map)) and `board ↗` links, built offline. When no dashboard is running, the draw starts one — a detached `talos.sh ui --no-open` that stays up until you stop it, one start at a time — and says `dashboard: starting` (or `dashboard ↗ starting`, already a link to the saved address, when one exists); the next draw links it, and the server keeps the port and token it bound, so that URL survives a restart. After `talos.sh ui --stop` or the Fleet view's **Turn off dashboard** button the draw starts nothing and says `dashboard: stopped (talos.sh ui)` until a plain `talos.sh ui` starts it again. When a pinned `dashboard.port` ([Pinning the port](docs/reference.md#pinning-the-port)) is held by something else, the draw starts nothing and says `dashboard: port <N> busy` (#1296). `dashboard.autostart: false` turns the start off and leaves the plain `dashboard: talos.sh ui` hint. `board` needs the optional `board.url` on GitHub (Azure DevOps and GitLab derive it), and `TALOS_STATUSLINE_LINKS=0` turns the links off and starts nothing. In a repo with a Talos config and no active issue it prints `talos idle` plus the links. `install.sh --global --harness antigravity,cursor,pi` wires the same line for Antigravity CLI, Cursor CLI and pi (an existing line is chained; `--statusline-undo --harness antigravity,cursor,pi` restores them, and `--statusline-undo` alone undoes Claude); for Codex, Gemini CLI, OpenCode and `generic` the installer prints a tmux `status-right` line and the manual command, and never edits `~/.tmux.conf`. After a cleared session or an LLM switch, run `/talos:pipeline` (or `talos.sh run`) again: the work is resumed from GitHub labels, the PR and the events log, with no extra file to maintain. See [Hooks, events, spend and the status line](docs/reference.md#hooks-events-spend-and-the-status-line).

A repository driven by hand from a Claude Code session (stage agents dispatched as subagents, no `talos.sh run`) gets its tokens into the status line, the map and `cost` through the plugin's `SubagentStop` hook, or by running `pipeline-events.sh import-usage` over the session's transcripts; the map shows `not recorded`, never 0, when nothing was recorded (see [the events log](docs/reference.md#the-events-log)).

`talos.sh map` renders a one-page [project map](docs/reference.md#project-map) of the queue (the [Buzz plugin](docs/reference.md#buzz-plugin) shows every project and its map inside Buzz), `talos.sh evidence prune` removes the QA evidence of finished PRs from the [`talos-evidence` branch](docs/reference.md#evidence-storage) in one commit, and `agents.claude_api_credits: true` lets claude stages on a Max or Team plan start on its [monthly API credits](docs/reference.md#monthly-api-credits).

## Project map

Every repository Talos works on gets a one-page map in your browser: what needs you, what's in flight and at which stage, what merged in the last 7 days and what it cost in tokens. It's a plain HTML file with no script, no login and no Buzz, and it reloads itself every 30 seconds. `talos.sh ui` serves it, together with every other project's map and the settings pages, as one dashboard on your own machine, where the fleet view and each project's page [update live](docs/reference.md#live-updating). Links that leave Talos, such as an issue or PR on GitHub, GitLab or Azure DevOps, open in a new tab; links between Talos's own pages stay in the same one.

![The project map in a browser](docs/images/project-map-browser.png)

![The fleet view at / on the served dashboard (example projects)](docs/images/dashboard-fleet.png)

**Opening it:**

- **From the status line:** the Talos status line ends with a clickable `dashboard ↗` link (see [Status line](#status-line)). Cmd-click it (Ctrl-click on Linux) in any terminal that supports links, such as iTerm2, Ghostty, WezTerm, kitty or VS Code. It is this repo's page on the served dashboard: when no dashboard is running, the draw that finds none starts one and prints `dashboard: starting` (already a link to the saved address, `dashboard ↗ starting`, when one exists), and the next draw links it. The server keeps the port and token it bound, so the link a terminal already shows keeps working across a restart; `dashboard.autostart: false` turns that start off, and a stop you asked for (below) holds until a plain `talos.sh ui` and leaves the plain `dashboard: talos.sh ui` hint.
- **The one dashboard:** run `talos.sh ui` in the repo. It renders the map, serves it on a local server (127.0.0.1 only, up until you stop it, and reusing the port and token of the last server so the URL stays put across restarts) and prints a `ui=http://127.0.0.1:<port>/map/<file>?t=<token>` link that opens this repo's page. `/` on that server is the **fleet view**: the Mission Control deck (KPI tiles, the live pipeline, Lanes, Throughput, Gate verdicts and more) above one card per project Talos has drawn a map for, newest first (most recently active), each linking its map and its settings. See [Mission Control panels](docs/reference.md#mission-control-panels). The **Add a project** panel opens your local desktop’s folder chooser. Confirm the checkout path with **Add** or type a path instead, and git checkouts already under home but not yet registered are listed as suggestions, each with its own **Add** — a bounded scan, three levels deep at most. On macOS they are not listed: drawing the page never reads Documents, Desktop or network volumes, which each ask for privacy permission, so use **Choose folder…** or type the path. The typed path stays as the fallback, and neither the browser nor the scan ever leaves your home directory or lists a file. See [The fleet view](docs/reference.md#the-fleet-view). Every page shares one header: a project's pages carry **Dashboard** and **Settings** tabs (its map and its [settings page](docs/reference.md#settings-page)), `/` and `/global` carry **Fleet** and **Global settings**, and the project switcher's **All projects** goes back to the fleet view — every link stays on that one server. A project's pages also carry a **Profile: <name>** dropdown beside their tabs: it lists every profile of the project's config, marks the one it resolves, and switches it in one click by writing `projects.<slug>.agents.profile` in your user file (disabled, with `A run is in flight; switch when it ends`, while a run is live). While it runs, a second `talos.sh ui` or `talos.sh settings` redraws this repo's page, prints the first server's URL and exits instead of starting another one. To turn it off, run `talos.sh ui --stop` (`ui: stopped`, or `ui: not running`) or press **Turn off dashboard** at the foot of the fleet view and confirm; either writes `~/.talos/ui.stopped`, so the status line does not start it again until you run `talos.sh ui` yourself. `TALOS_SETTINGS_IDLE_S=<seconds>` brings back the old idle exit. To have it start at login, run `talos.sh ui --install-service` once (opt-in: a launchd agent on macOS, a systemd `--user` unit on Linux; it honours the stop above, `install.sh --global` restarts it after an update, and `talos.sh ui --uninstall-service` removes it; the native `talos ui --install-service` on macOS instead runs its own copy, `<TALOS_HOME>/bin/talos-ui`, which only that command updates (an update leaves it on its build), so the privacy prompts for Documents and network volumes are not asked again for every new build path). See [Access and lifetime](docs/reference.md#access-and-lifetime) and [Keeping the dashboard up](docs/reference.md#keeping-the-dashboard-up). To reach it from a phone, see [From your phone](#from-your-phone-cloudflare-tunnel).
- **A fixed address:** set `dashboard.port` (1024–65535, unset by default) in `~/.talos/talos.pipeline.json`, or on the **Global settings** page, and the dashboard is always at `http://127.0.0.1:<port>/`. Every start uses `--port N` first, then `dashboard.port`, then the port of the last server, then any free one. When something else holds the pinned port the start fails and names it instead of moving, and the status line says `dashboard: port <N> busy`. See [Pinning the port](docs/reference.md#pinning-the-port).
- **By hand:** run `talos.sh map` in the repo. It prints the page's path, `~/.talos/maps/<owner>-<name>.html`, which you can open with `open <path>` on macOS or `xdg-open <path>` on Linux. The page itself renders from local records with nothing running; its header links go to the served dashboard, so serve it with `talos.sh ui` to follow them. The same run saves a copy of the fleet view as `~/.talos/maps/fleet.html`, without its **Add a project** and config-file forms, for the [Buzz plugin](#buzz-plugin); `~/.talos/maps/index.json` is the registry both fleet views read.
- **cmux users:** cmux opens Cmd-clicked files in its own preview. Set `"app": { "openSupportedFilesInCmux": false }` in `~/.config/cmux/cmux.json` to open the map in your browser instead.

**Keeping it current:**

- **On the served dashboard:** the fleet view and a project's page update themselves within a few seconds, with no page load, and never swap a part you are using. The server stays up on its own; with an idle exit turned on (`TALOS_SETTINGS_IDLE_S`), an open page, even in a hidden tab, keeps it running (a tab the browser suspends does not). When a page loses the server it says `Not updating since HH:MM`, retries, and resumes by itself. After you upgrade Talos, restart `talos.sh ui`. See [Live updating](docs/reference.md#live-updating).
- **During a run:** `talos.sh run` (or `/talos:pipeline`) redraws the saved map file at every stage.
- **Without a run:** `talos.sh map` redraws it from local records, with no network call. `talos.sh map --refresh` also reads GitHub, Azure DevOps or GitLab first, which helps when the work ran in another checkout or environment.

Details are in [docs/reference.md](docs/reference.md#project-map).

## From your phone: Cloudflare Tunnel

`talos.sh tunnel` puts a read-only copy of the dashboard at an address of your own, such as `https://fleet.example.com`, behind a login page. It uses a [Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/) (no open port on your router) and [Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/policies/access/) (only the emails you list get in). Off by default.

**What a visitor gets:** the fleet view and each project's map, updating live. Settings, profile switches, adding a project and turning the dashboard off are not served there, logged in or not.

**You need** a domain on Cloudflare, a Zero Trust team (its name is the `<team>` in `<team>.cloudflareaccess.com`), and `cloudflared` (`brew install cloudflared`).

1. **Create the login page.** In Cloudflare's Zero Trust dashboard add a **self-hosted** Access application for your hostname, with an **Allow** policy for your email. Copy its **Application Audience (AUD) Tag**. (The command in step 2 without `--aud` prints these steps.)
2. **Set up the tunnel** while no Talos run is live. The first time, Cloudflare opens in your browser to authorize your domain:

   ```bash
   bash ~/.talos/scripts/talos.sh tunnel setup fleet.example.com \
     --team <team> --aud <AUD tag> --email you@example.com
   ```

   It creates the tunnel and its DNS record, writes `~/.cloudflared/config.yml` and sets `dashboard.remote` in your user file (`~/.talos/talos.pipeline.json`), never in the repo. Add one `--email` per person.
3. **Keep the tunnel running.** Run the service commands `setup` prints at the end. On macOS there are four, because `cloudflared service install` alone leaves a service that never starts the tunnel; on Linux it is `sudo cloudflared service install`.
4. **Keep the dashboard running, and open its remote port:**

   ```bash
   bash ~/.talos/scripts/talos.sh ui --stop
   bash ~/.talos/scripts/talos.sh ui                     # opens the remote port, 7411
   bash ~/.talos/scripts/talos.sh ui --install-service   # optional: start at login
   ```
5. **Check it,** then open the address on your phone and log in:

   ```bash
   bash ~/.talos/scripts/talos.sh tunnel verify
   ```

   Every line should say `ok`: the public address meets the login page, the remote port refuses a request without a login, no write is accepted, the dashboard serves a page in time, the tunnel's rules are strict, and the tunnel is connected. `talos.sh doctor` runs the same check.

The address answers only while this machine is on and awake (on macOS, also logged in). `talos.sh tunnel remove` undoes the setup and lists what is left to delete in Cloudflare. Details: [Remote access](docs/reference.md#remote-access-dashboardremote) and [`talos.sh tunnel`](docs/reference.md#talossh-tunnel).

## Buzz plugin

If you use [Buzz](https://github.com/block/buzz-app), the Talos plugin shows the Fleet view of every project on your Mac, and each project's map, in a Buzz page. The Fleet view comes from a saved copy (`maps/fleet.html`), so Buzz needs no server or token; load the plugin folder in Buzz again after upgrading. A badge on its sidebar row counts the items that need you.

![The Fleet view that Buzz's Talos page shows, here as the served dashboard draws it; the saved copy in Buzz has no Add a project button (example projects)](docs/images/dashboard-fleet.png)

**Install it:**

1. Run `bash install.sh --global`. It writes the plugin to `~/.talos/buzz-plugin/`.
2. In Buzz, open **Settings → Plugins → Manage plugins → Load from folder**. Press ⌘⇧G, paste `~/.talos/buzz-plugin` and choose the folder.
3. Approve the access review. It lists two things:
   - reading files (the Talos maps in `~/.talos/maps`);
   - one process, `talos`, which runs `~/.talos/scripts/talos-buzz.sh`. That script can only redraw, refresh or forget a project's map, open a page of your local dashboard (starting `talos.sh ui` when none runs), or open a link that map shows; it can't start a run.
4. Open **Talos** in the sidebar.

A project appears after Talos draws its map once: run `talos.sh map` in the repo, or start a Talos run there.

**Using it:**

- **Fleet view:** the page opens on the saved Fleet view. It is saved again whenever Talos draws a map.
- **Cards:** when there is no usable `fleet.html`, you see one card per project instead: projects that need you come first, with the top three items (each opens its issue), then running projects.
- **Project view:** click a project's **Dashboard** link on the Fleet view, or its card, to see its map. **Refresh** redraws it and reads GitHub, Azure DevOps or GitLab again with Talos's own `gh`, `az` or `glab` login. The page updates by itself when the read finishes. **Open in browser** opens the same map on the served dashboard in your browser.
- **Links:** on a project's map and the cards, issue and PR links open GitHub, Azure DevOps or GitLab; on the Fleet view they do nothing. Links to other Talos pages (Settings and the like) open the dashboard in your browser, and so does picking a profile from a project map's **Profile:** menu: the switch happens on the served dashboard. The range and group chips switch panels inside Buzz.
- **Theme:** the plugin follows Buzz's light or dark theme.

The plugin holds no token and makes no network call of its own. **After you upgrade Talos**, run `install.sh --global` again and load the folder in Buzz again, so Buzz picks up the new `plugin.js`. The refresh rules and the security model are in [docs/reference.md](docs/reference.md#buzz-plugin).

## Configuration

A run keeps its starting settings across stages, retries and automatic restarts. Start a new run to use edited settings. Credentials and `run --stop` stay live; changing a command or losing trusted configuration stops the run rather than switching policy. See [Layers](docs/reference.md#layers).

Talos reads two JSON files: the repo's `talos.pipeline.json` and your user-level `~/.talos/talos.pipeline.json`. Inside `talos.sh run` the repo file is the base branch's committed copy, read from `origin` at run start, so a PR's own change to `talos.pipeline.json` applies once it merges ([Layers](docs/reference.md#layers)). The user file can also hold a `projects` section keyed by `owner/repo`: the entry for the checkout you are in is a config layer of its own, above the repo file and below the environment — your own choice for one repository (a local LLM profile, a path that exists only on your machine) that is never committed. See [Per-project user overrides](docs/reference.md#per-project-user-overrides). Edit them by hand, or run `bash ~/.talos/scripts/talos.sh settings` for a local page (127.0.0.1 only, up until `talos.sh ui --stop`) that shows every key at every layer, edits it per role, profile and project, and offers the raw JSON with the same checks. See [Settings page](docs/reference.md#settings-page). `talos.sh ui` serves that page together with the project's [map](#project-map): the link it prints opens the dashboard, and the dashboard's **Settings** tab links into the settings form. Editors can autocomplete and check the file against the shipped JSON Schema: add `"$schema": "./talos.pipeline.schema.json"` to it ([Editor schema](docs/reference.md#editor-schema)).

![The settings page's profile cards: the active profile framed, each value marked with the file it comes from or the layer it inherits from (example profiles)](docs/images/settings-profile-cards.png)

![The settings page's Stages panel: the project's flow in its order, with each stage's switch, model, runner, effort, condition and timeout (example project)](docs/images/settings-page.png)

## Switching LLMs: profiles

A profile bundles a mode, a runner, a model and per-role overrides under one name. Select one with `agents.profile` or per run with `TALOS_PROFILE`; `agents.fallback` lists what to switch to when a provider is down. A profile can also cap concurrency: `agents.profiles.<name>.max_parallel` (#1316) is a ceiling on `issues.max_parallel` that applies only while that profile is active — never a floor — so a `local` profile that sets `2` holds a repo configured for `4` to two issues at once ([Profiles](docs/reference.md#profiles)). For one project on your machine only, set `agents.profile` in that project's entry of the user file's `projects` section — on the settings page, set **Saves to** to "me, in this project" and press **Use here** on a profile card, or switch it from the **Profile** dropdown in the dashboard header ([Per-project user overrides](docs/reference.md#per-project-user-overrides)). The profile grid ends with a **New profile** card (name, runner, mode, model and endpoint) that writes the profile where **Saves to** points, and **Duplicate** copies one into that file.

```json
{ "agents": { "profile": "claude", "fallback": ["local"],
  "profiles": {
    "claude": { "mode": "native", "model": "sonnet", "roles": { "security": { "model": "opus" } } },
    "local":  { "runner": "pi", "mode": "inline", "model": "glm-5.3-flash" }
} } }
```

```bash
TALOS_PROFILE=local bash ~/.talos/scripts/talos.sh run
```

A single role can borrow another profile's *connection*: `agents.roles.<role>.profile: "<other>"` resolves that stage's runner, model, effort and `runner_args` from the named profile while everything else (mode, prompts, gates, tools, timeouts) stays the active profile's — so the adversarial review can run on real Opus while every other stage stays on the local gateway ([Profiles](docs/reference.md#profiles)).

An unknown profile name stops the run instead of silently using another one. When every Claude pool is out of quota the run waits instead of failing: it ends on `stop action=wait reason=provider-quota retry_after_s=<s>` with no `pipeline:blocked` label and no attempt counted, and the runner stays marked down until the reset the quota message names, so a run started inside that window waits before it dispatches. With `run --wait-retry` the run sleeps through that wait and dispatches the stage again by itself. When a developer or docs stage ends without a verdict (a usage limit, a crash, a timeout, a signal, `run --stop --now`), `talos.sh run` saves its unfinished work to a local ref and gives it back to the next stage of that role; a checkout with a checked-out submodule or a nested repository is not covered by that save. See [Profiles, runners and fallback](docs/reference.md#profiles-runners-and-fallback), [Every Claude pool out of quota](docs/reference.md#every-claude-pool-out-of-quota) and [The unfinished work of a stage the limit ended](docs/reference.md#the-unfinished-work-of-a-stage-the-limit-ended).

## Documentation

- [docs/reference.md](docs/reference.md): everything else. How a run works, install per harness, configuration and secrets, the generated config key tables, profiles and runners, providers and the board, isolation and multi-user claims, gates, notifications, hooks, observers and events, troubleshooting.
- [Browser and unverifiable criteria](docs/reference.md#browser-and-unverifiable-criteria): visual checks are optional. A prose criterion QA cannot check is listed under "Needs a human" instead of failing (`qa.unverifiable`), and `qa.browser: playwright` gives the Claude runner's developer, QA and designer stages a headless browser (`install.sh --with-browser` pre-installs Chromium).
- [Evidence storage](docs/reference.md#evidence-storage): QA's e2e screenshots and videos (`verify.e2e_artifacts`) live on the `talos-evidence` branch of your repository on every provider; how it grows and how to clean it up.
- [Critical browser journeys](docs/reference.md#verify-once-qa-trusts-ci): list your critical flows' spec paths in the repo's `tests.e2e_journeys`, and other user-facing changes add no permanent browser spec; QA's recorded walkthrough proves them.
- [Test budget](docs/reference.md#verify-once-qa-trusts-ci): on by default with the repo's `tests.budget.*` rules — a 3x test/prod line limit once a PR adds more than 100 test lines (`free_test_lines`) and no ticket-named test files; ticket-named functions and new-browser-specs-only-for-journeys stay opt-in. `talos.sh run` sends an over-budget PR back to the developer once, then blocks it, with no LLM call; the developer checks the same limit locally with `pipeline-criteria.sh test-budget --branch` before opening the PR; `tests.budget.override_label` plus a `tests-justified: <reason>` comment skips it.
- [Test-suite audit](docs/reference.md#commands-to-run-by-hand): `talos.sh test-audit` reports the bloat your own suite has grown — the test/prod line totals, every test file and test function named after a ticket, and the file in the same directory each one folds into (or a proposed new one) — and `--file-issues` files the folds as unlabeled cleanup issues, so nothing starts a run you did not ask for. The reviewer's `test-footprint` check reads one PR's diff; this reads the whole tree.
- [Where runs lose time](docs/reference.md#where-runs-lose-time): `talos.sh retro` reports, from the records Talos already keeps, merged PRs and fix rounds, each review gate's blocks and first-pass rate, stop reasons, tokens and duration per stage and model, and blocking findings by cause (from the developer's `FINDING` markers), with the issues behind each figure; the report itself uses no model, no network and no writes. Once a filed proposal's change has merged and 10 more merges have landed, the same command also says whether its figure got better or worse and files a revert proposal for worse ([Comparing a landed proposal](docs/reference.md#comparing-a-landed-proposal)); `retro.every_merges: N` has `talos.sh run` do it every N merges. With the repo's `retro.propose: true`, `talos.sh retro --propose` asks a model for at most three improvement proposals from that report, drops any whose cause, figure or cited issues do not check out in code, and files the rest as unlabeled issues for you to approve or close ([Retro proposals](docs/reference.md#retro-proposals)); `--dry-run` files nothing.
- [The bench suite](docs/reference.md#the-bench-suite): `talos.sh bench --suite <file>` replays a suite's tasks at pinned commits under each configuration in throwaway worktrees and prints one comparison table, so a profile, prompt or routing change is measured on the same task; it is on demand only and touches neither the queue nor the events log.
- [Scorers](docs/reference.md#scorers): an independent LLM judge grades a completed stage against a `scorers/<slug>/` rubric, advisory only (`talos.sh score <issue> [--role R] [--scorer S]`); a scored run logs one `scorer` event and `cost --summary` prints the mean score per stage profile.
- [CHANGELOG.md](CHANGELOG.md): one line per change.
- [skills/pipeline/SKILL.md](skills/pipeline/SKILL.md): the orchestrator playbook; [agents/](agents/): the ten stage role profiles and the scorer judge.
