package main

// The orchestrator consumes the ordered v0.29 help text. --help also lists
// the standalone commands bundled into the native executable.
const protocolHelp = `usage: talos <verb>
verbs:
  env                                print every Step 0 setting, PR_DRAFT,
                                     ORCHESTRATOR (code|llm) and the
                                     per-role runner/model/effort as sanitised KEY=value lines,
                                     then, under ORCHESTRATOR=llm only, ref=<topic>
                                     for each playbook ref that applies to the run
  gate fix-round <N> <stage> [--pr M [--conflict]]
                                     the checks before a developer fix round:
                                     verdict=redispatch, verdict=block,
                                     verdict=ask-owner or verdict=review-first
  gate merge <pr> <issue>            every Step 4 merge gate, one verdict:
      [--head <sha>]                 merge|handoff|redispatch|wait|block;
                                     --head is the head the merge/enqueue
                                     binds to (the same sha ` + "`" + `merge-pr --sha` + "`" + `
                                     and the queue marker carry) and the head
                                     the approval check judges; a direct call
                                     without it binds its own early read
  docs-gate <pr> --issue <N>         does the docs stage need an LLM: docs=dispatch
                                     reason=<docs-paths|always|fetch-failed>
                                     [paths-file=<f>] | docs=skip
                                     reason=<role-off|no-docs-paths> (on
                                     no-docs-paths the verb stamped docs:done);
                                     with a stale docs:done on the PR, only the
                                     delta since its SHA: docs=dispatch
                                     reason=docs-delta shape=restamp
                                     restamp-file=<f> | docs=skip
                                     reason=no-docs-delta (stamped)
  post-merge <pr> <issue> [--ci-runs <n>] [--heal]
                                     what follows a merge, in order, once
  post-merge <pr> <issue> --handoff [--details-file F]
                                     the human-merge hand-off comment and relay
  sweep [<issue-id>...]              Step 1: heal merged-but-open issues,
                                     sweep worktrees, report blocked work,
                                     epics, dependencies
  summary [<issue-id>...]            Step 5: worktree sweep and warning, cost
                                     table
  prompt <role> --issue <N> [--pr <M>] [--shape first|fix-round|restamp|design-review|spec-repair] [--draft]
                                     [--preamble-file F] [--worktree DIR]
                                     [--embed-change]
                                     render a stage prompt from
                                     templates/prompts/<role>.md to a file:
                                     prompt_file=<path>; --shape restamp (qa,
                                     reviewer, security, adversarial, docs)
                                     takes --restamp-file F; --embed-change
                                     (review roles, docs with --pr) puts
                                     the spec and the PR diff in it, up to
                                     TALOS_PROMPT_CHANGE_MAX_BYTES (60000)
  done <role> --issue <N> [--pr <M>] [--verdict <V>] --summary-file <F|-> [--draft] [--ci-pending]
                                     [--shape design-review] (PM decision on a proposed design)
                                     [--shape spec-repair] (PM correction of a
                                     refused Tests: mapping)
                                     end-of-stage bookkeeping: board, role relay,
                                     post_stage, spend block, lifecycle event
  map [--refresh|--forget <slug>]    the project map: map=<html> (local
                                     records only; --refresh first reads the provider:
                                     one collect, the merged PRs of the last 7 days;
                                     --forget drops <slug> from the registry, forgot=<slug>)
  test-audit [--file-issues] [--max N]
                                     the checkout's own test suite, audited for
                                     bloat (#1311), read-only: test-files,
                                     test-lines, prod-lines, ratio; one
                                     ticket-file <path> target=<behaviour file>
                                     line per test file named after a ticket
                                     (` + "`" + `new:` + "`" + ` plus a proposed sibling when it
                                     folds into nothing); one ticket-func line
                                     per top-level test def named after a
                                     criterion id or an issue number.
                                     --file-issues files one cleanup issue per
                                     fold target, biggest fold first, at most
                                     --max N of them (default 5), skipping a
                                     target whose issue is still open; the
                                     issues carry no label, so none starts a run
  retro [--since YYYY-MM-DD] [--json]
                                     where this repository's runs lose time, from
                                     the events log: merged PRs and fix rounds,
                                     each gate's reviews, blocks and first-pass
                                     rate, stop reasons, tokens and duration per
                                     stage and model, with the issues behind each.
                                     Writes nothing and calls no provider, except
                                     that without --json and with filed proposals
                                     it then says whether each landed one's figure
                                     got better or worse, and files a revert
                                     proposal for worse; retro.every_merges: N
                                     makes run do that every N merges
  retro --propose [--since YYYY-MM-DD] [--dry-run]
                                     with retro.propose true: a model proposes at
                                     most three changes from that report; the
                                     ones whose cause, figure and issues check
                                     out in code are filed as issues with no
                                     label and recorded in the
                                     retro-proposals.jsonl ledger, never twice;
                                     --dry-run prints them and files nothing
  settings [--repo DIR] [--port N] [--no-open]
                                     the settings pages of the one served dashboard:
                                     shows and edits every config
                                     key at every layer, for every project of the
                                     map's registry, on 127.0.0.1, in the foreground:
                                     one settings=<url with token> line naming this
                                     checkout's project page (or /global), then it
                                     serves until stopped (ui --stop, the Fleet
                                     view's button, Ctrl-C) or, when set,
                                     TALOS_SETTINGS_IDLE_S idle seconds; --no-open (or
                                     TALOS_SETTINGS_NO_OPEN=1) opens no browser;
                                     while a server runs, this prints its URL and
                                     exits 0
  ui [--repo DIR] [--port N] [--no-open] [--service]
                                     the one served dashboard: renders this
                                     repository's map best-effort, then serves
                                     ` + "`" + `/` + "`" + ` (the fleet view), ` + "`" + `/map/<file>` + "`" + ` (the map
                                     pages) and the settings pages; one
                                     ui=<url with token> line naming
                                     the dashboard page (the fleet view when
                                     no page names this checkout), same lifetime
                                     and messages as ` + "`" + `settings` + "`" + `; a plain start
                                     removes <TALOS_HOME>/ui.stopped, --service
                                     exits 0 while it exists
  ui --stop                          asks the running dashboard to exit and
                                     writes <TALOS_HOME>/ui.stopped: ` + "`" + `ui: stopped` + "`" + `,
                                     or ` + "`" + `ui: not running` + "`" + ` with none (exit 0)
  ui --install-service               opt-in: a launchd agent (macOS) or a
                                     systemd --user unit that runs
                                     ` + "`" + `ui --no-open --service` + "`" + ` at login and
                                     after a crash; prints the unit path, or
                                     ` + "`" + `ui: no service manager found` + "`" + ` (exit 1)
  ui --uninstall-service             stops, unloads and deletes that unit, or
                                     ` + "`" + `ui: no service installed` + "`" + ` (exit 0)
  tunnel setup <hostname> --team <T> --aud <A> --email <E> [--email ...] [--port N]
                                     the Cloudflare Tunnel in front of
                                     dashboard.remote: logs in, creates and
                                     routes talos-<first label>, writes
                                     ~/.cloudflared/config.yml (the old one kept
                                     as config.yml.bak-<stamp>) and sets
                                     dashboard.remote in the user file; without
                                     cloudflared exit 1, without --aud the Zero
                                     Trust steps and exit 2
  tunnel verify                      ` + "`" + `verify <public|remote-jwt|remote-write|page|
                                     ingress|connected> ok|FAIL <reason>` + "`" + `, exit 1 on a FAIL
  tunnel remove                      drops the hostname rule (with a backup) and
                                     dashboard.remote, deletes the tunnel, lists
                                     what is left to delete by hand
  doctor                             this machine's checks: ` + "`" + `tunnel verify` + "`" + ` when
                                     dashboard.remote is set; doctor: ok|FAIL
  state [--summary]                  the normalised run state as one state=<JSON>
                                     line (talos state:
                                     same reads, same shape, no writes);
                                     --summary: three where= lines instead
                                     (in flight, waiting, next)
  next [--issue <N>]                 exactly one action for the orchestrator:
                                     PR-side first (action=dispatch
                                     stage=<role> pr=<M> issue=<N> |
                                     action=merge pr=<M> issue=<N>), then the
                                     issue queue: action=dispatch
                                     stage=<validator|planner|pm|developer>
                                     issue=<N> | action=ask-owner issue=<N>
                                     question=<sanitised> | action=wait
                                     reason=<draft|ci|human-merge|blocked|
                                     owner|lease|dependency|cap|none>
                                     [retry_after_s=<s>]; a planner or
                                     adversarial dispatch and the draft wait end
                                     in ref=<topic> (a playbook ref to read); a developer fix
                                     round past a ceiling is stop
                                     reason=max-fix-attempts|
                                     max-total-dispatches|budget-exceeded,
                                     a missing provider verb stop
                                     reason=unsupported-verb:<verb>
  claim <N>                          multi-user claiming (#560): assign issue N to
                                     this operator unless another holds it, read
                                     the assignees back, and give it up if a lower
                                     login also claimed it: claim=taken|owned
                                     owner=<me> | claim=lost owner=<login> |
                                     claim=unclaimed reason=not-assignable |
                                     claim=off reason=<disabled|assignee-none|
                                     identity-unresolved|identity-refused|
                                     identity-failed>
  run [--issue <N>] [--max-iterations <n>]
                                     the deterministic orchestrator (the default:
                                     the playbook starts it once): loops ` + "`" + `next` + "`" + `, dispatches
                                     the stage through talos agents with the
                                     rendered prompt on stdin, reads the verdict
                                     from the final-message convention and calls
                                     ` + "`" + `done` + "`" + `; a merge action runs ` + "`" + `gate merge` + "`" + `, then
                                     ` + "`" + `merge-pr` + "`" + ` and ` + "`" + `post-merge` + "`" + `; stops on
                                     ask-owner, wait and every gate verdict that
                                     is not merge. Without --issue it drains the
                                     queue: after a merge the checkout is back on
                                     the base branch and the next pass runs (the
                                     passes of the whole command are capped by
                                     --max-iterations, default 20; a long drain
                                     passes a larger number). With --issue it ends
                                     after that issue's merge
  run --detach --issue <N>           admit one independent bounded run; print run_id
  run --list                         local live and recent runs, including IDs
  run --status <id> | --logs <id>    local run details or private lifecycle log
  run --handoff                      refresh and print talos-status.md: where each run stopped, how to resume
  run --stop <id> [--now]            finish this stage, or interrupt this run now
  run --stop                         ask every live ` + "`" + `run` + "`" + ` of this clone to stop
                                     after its stage, or within one poll of a CI or
                                     merge-queue wait (#1134): stop=requested; each
                                     ends with stop reason=stop-requested, and a
                                     run started later ignores the request
  run --stop --now                   end this checkout's run at once (#1134): TERM,
                                     then KILL after TALOS_STOP_GRACE_S (10), to the
                                     run's process group only; leases released,
                                     run_end reason=aborted logged, files left as
                                     they are but a stage's unfinished work, which is
                                     saved (#1687): stop=aborted or stop
                                     reason=not-this-repo (nothing signalled). With
                                     no run of this checkout's own: one ` + "`" + `live
                                     pid=<p> path=<dir>` + "`" + ` line per live run, or
                                     stop=none (exit 1)
  lease prune                        the maintenance verb for the lease ledger:
                                     removes every line no reader counts as a
                                     lease (expired, a dead holder past the
                                     reclaim guard, a duplicate shadowed by a
                                     later-expiring line) under
                                     the lease lock; one ` + "`" + `pruned issue=<N>` + "`" + `
                                     line per removed line, nothing when there
                                     is nothing to remove (a silent no-op)
  queue list                         the merge queue (merge.queue: talos): one
                                     ` + "`" + `queued pr=<n> head=<sha> eligible=<ts>` + "`" + `
                                     line per queued PR at its current head,
                                     oldest first; ` + "`" + `skipped pr=<n>
                                     reason=marker-unreadable` + "`" + ` for one left out; a
                                     failed read is ` + "`" + `stop reason=queue-state-unverified` + "`" + `
  queue status                       one ` + "`" + `position=<n> pr=<n>
                                     state=<queued|building> candidate=<branch|->` + "`" + `
                                     line per queued PR, in queue order
  queue run                          one pass of the batch runner (merge.queue:
                                     talos): cut a candidate branch from the base
                                     and the next merge.queue_batch queued PRs,
                                     wait on its required checks, merge the PRs in
                                     queue order when green and nothing moved;
                                     verdict=off|empty|merged|wait|block, then
                                     key=value lines (see the header)
  evidence prune [--merged] [--older-than <days>] [--dry-run]
                                     removes the pr-<n>/ folders of finished PRs
                                     from the talos-evidence branch in one commit
                                     on github, gitlab and azure: --merged picks
                                     the folders of merged or closed PRs,
                                     --older-than <days> those whose newest commit is
                                     older (both: either); an open PR is never
                                     pruned. --dry-run prints one ` + "`" + `would-prune
                                     pr=<n> reason=...` + "`" + ` line per folder and writes
                                     nothing. Prints ` + "`" + `pruned pr=<n> reason=...` + "`" + `
                                     per folder, then ` + "`" + `pruned folders=<k>
                                     files=<m>` + "`" + `; no branch or nothing to remove
                                     exits 0 with a message; a refused read or
                                     write exits 1 with the provider's status
  quality run [--days N] [--dry-run]
  quality schedule [--weekday fri | --anchor YYYY-MM-DD --every-days N]
                   [--at HH:MM] [--install]
  quality due | status | disable    review local outcomes weekly or per sprint;
                                     run and schedule accept --scorer S --role R
                                     [--limit N] for optional paid judgments.
                                     No models or provider calls by default
  score <issue> [--role R] [--scorer S]
                                     run the sampled LLM-as-judge scorers of
                                     scorers/<slug>/ (rubric.md + scorer.json):
                                     one ` + "`" + `score: <slug> label=<l> score=<x>
                                     pass=<true|false>` + "`" + ` line per scored run,
                                     or one ` + "`" + `score: skipped reason=<why>` + "`" + ` line
                                     (scorer-invalid, no-pr, sample,
                                     not-merged, judge-failed,
                                     judge-answer-malformed); --role defaults
                                     to the handoff's stage, and without
                                     --scorer every scorer grading that role
                                     runs. Appends one advisory ` + "`" + `scorer` + "`" + ` event;
                                     never blocks a merge
  bench --suite <file> [--measurements <new.jsonl>]
                                     replay a suite's tasks at pinned commits
                                     under each configuration in throwaway
                                     worktrees and print one tab-separated
                                     comparison table (configuration, task,
                                     outcome, cost, time_s); exits 2 with one
                                     ` + "`" + `bench: <reason>` + "`" + ` line on an invalid suite
  git-credential get                 a git credential helper (vcs.token_command,
                                     #1590): reads git's request on stdin and
                                     answers username=x-access-token and the
                                     command's token for the provider host only;
                                     store and erase are ignored
  github-app create [--name <name>]  a GitHub App for the agents (github only,
                                     #1591): GitHub's manifest flow from a one-shot
                                     127.0.0.1 page; name <login>-agents, no
                                     webhook; the key goes to the macOS Keychain
                                     or a mode-0600 file under TALOS_HOME and is
                                     never printed; prints the install URL
  github-app token [--repo owner/name]
                                     an installation token for that repository
                                     (default the checkout's): the token line,
                                     then its expiry in epoch seconds, the
                                     format vcs.token_command reads
  github-app protect [--repo owner/name | --all] [--yes]
                                     an operator step, as you: changes the repo's
                                     rulesets (default branch: pull requests only,
                                     merge.required_checks, no force-push or
                                     deletion, no bypass actors); printed first,
                                     written only on a y answer or with --yes
  github-app doctor                  mints a token, prints the bot login and the
                                     repository count, checks a ruleset write as
                                     the app answers 403, and whether
                                     vcs.token_command, markers.trusted_authors
                                     and issues.assignee are set for the bot;
                                     exit 1 when a check fails
  help                              this text
`
