#!/usr/bin/env bash
# pipeline-vcs.sh — VCS provider adapter for Talos.
#
# Provides a uniform verb interface over GitHub, GitLab, Azure DevOps, or a
# local markdown file (plan.md) so orchestrator and subagent prompts never
# contain provider-specific CLI calls.
#
# Usage: pipeline-vcs.sh [--dry-run] <verb> [args...]
#
# Verbs:
#   capabilities                             Offline adapter plan as JSON. Exit
#                                            2 for an incompatible config.
#   list-issues                               List open issues / work items
#               [--no-body]                   github, github-api: leave `body` out of
#                                             every item (number, title, labels
#                                             only; #449). Default output unchanged.
#               [--issue <n>]                 github, github-api: one issue instead
#                                             of every page of the open-issue list
#                                             (#1208) — a one-item array in the same
#                                             shape, with the issue's `assignees` on
#                                             it, empty for a closed issue, a pull
#                                             request or an unknown number. The
#                                             scoped collect's read. Any other
#                                             provider exits 2 (`not implemented for
#                                             provider`), and the collect reads the
#                                             full list as before.
#   create-issue <title> <body-file> [--label l]  Create a new issue; --label
#                                             may be repeated (used by planner
#                                             to create sub-issues). Exits
#                                             non-zero if the POST fails.
#                                             Then runs assign-issue on the new
#                                             issue (messages on stderr only).
#   current-user                              Print the authenticated login (#466; github,
#                                             github-api, gitlab, azure). Exit 1 and no
#                                             output when it cannot be resolved (file
#                                             mode, no lookup), 3 when the lookup was
#                                             refused, 4 when it failed (github: a
#                                             transport failure, a 5xx, a rate limit;
#                                             #1497). Used by talos.sh to count only
#                                             trusted-author markers.
#   user-id <login>                           Print a GitHub user's numeric id
#                                             (GET users/<login>; github and
#                                             github-api only, #1592), for the
#                                             noreply address of vcs.commit_author's
#                                             Co-authored-by trailer. Exit 1 when it
#                                             cannot be read.
#   assign-issue <n>                          Assign issue <n> per issues.assignee
#                                             (#299) only when it has no assignee;
#                                             read back, and print "assign-issue:
#                                             #<n> assigned to <id>" only when the
#                                             write is confirmed. Every failure is
#                                             a stderr WARNING + exit 0. github,
#                                             github-api, gitlab, azure (not file).
#   assign-pr <n>                             Add the issues.assignee identity to PR/MR
#                                             <n> next to any other assignee (#775);
#                                             no write when it is already there. Run
#                                             by create-pr and before a fix round.
#                                             azure prints a no-op line (a pull
#                                             request has no assignee); same WARNING
#                                             + exit 0 failures as assign-issue.
#   issue-assignees <n>                       Print issue <n>'s assignee logins, one per
#                                             line (nothing when unassigned; #560).
#                                             Exit 1 on a failed read. github,
#                                             github-api, gitlab, azure; file exits 2.
#   unassign-issue <n> <login>                Take <login> off issue <n>, keeping any
#                                             other assignee (azure clears its single
#                                             field), read back; prints "unassign-issue:
#                                             #<n> unassigned <login>" (or "not assigned
#                                             to"). Exit 1 + WARNING when the login is
#                                             still there (#560).
#   list-assignees                            One JSON object {"<n>": ["login", ...]} of
#                                             the open issues that have an assignee
#                                             (#560). Exit 1 on a failed read.
#   list-sprint                               {"issues": [<n>, ...]}: this repo's open
#                                             issues in the iteration covering today on
#                                             the GitHub Project board.project_number
#                                             (owner: board.owner, else the repo's;
#                                             iteration field: board.iteration_field,
#                                             else the first on the items; #1136;
#                                             token: board.token_command when set,
#                                             #1593). Read
#                                             only. Exit 1 on a failed or unreadable
#                                             read, or past TALOS_BOARD_MAX_PAGES pages
#                                             of 100 (default 50); exit 2 for every
#                                             provider but github and github-api.
#   list-default-commits [--since YYYY-MM-DD] The base branch's commits, newest first, as
#                                             [{"sha", "subject", "date"}] (subject: the
#                                             first line of the message; #800). Read
#                                             only; the scoreboard's revert read. Exit 1
#                                             on a failed read, a read that hits its
#                                             page cap (never a partial list), and the
#                                             file provider.
#   list-regresses [--since YYYY-MM-DD]       One [{"number", "kind", "date",
#                                             "regresses"}] entry (kind issue|pr, date
#                                             the creation time) per `**Regresses:** #<n>`
#                                             line, at the start of a line, in the body
#                                             of an issue or PR of any state (#800); no
#                                             body is printed. Exit codes as above.
#   list-merged-prs [--since YYYY-MM-DD]      The PRs merged into the base branch, newest
#                                             merge first, as [{"number", "issue",
#                                             "title", "mergedAt"}] (#889; `issue` is the
#                                             issue the PR closes by `find-pr <n>
#                                             merged`'s rule, null when unknown). Read
#                                             only; the map's `--refresh` read. Exit 1
#                                             on a failed read or a hit page cap (never a
#                                             partial list); the file provider exits 2.
#   view-issue <n>                         View issue details
#             <n> --spec                     Compact form for stage handoff (#201):
#                                             same {title, body, labels, comments}
#                                             shape, but comments is at most the one
#                                             latest comment whose body starts with
#                                             "**PM spec:**" (or has it right under
#                                             the pm, threat or designer stage
#                                             header; #645, #1088). That prefix
#                                             alone decides:
#                                             a spec that quotes a "<!-- talos:" marker
#                                             is still the spec (#610). Every other
#                                             comment (marker comments, "**Agent:**"
#                                             stage verdicts, plain human replies --
#                                             the spec is the contract, not the thread)
#                                             is dropped. Reuses the paginated
#                                             read-comments path -- no new fetches.
#                                             Runs on github, github-api, gitlab and
#                                             azure; file mode falls back to plain
#                                             view-issue with a stderr note. A stage
#                                             comment counts only from a trusted author
#                                             (markers.trusted_authors and the
#                                             authenticated user, as read-attempt; #847).
#             <n> --since-stage               Delta form for the PM and validator (#548):
#                                             {title, body, labels, comments,
#                                             earlier_comments}, where comments holds
#                                             the latest stage comment (a "**PM spec:**"
#                                             or "**Agent:**" comment) plus what came
#                                             after it, bare "<!-- talos:" marker
#                                             comments dropped, and earlier_comments
#                                             counts the human comments before it
#                                             (read them with read-comments). With no
#                                             stage comment yet, every human comment
#                                             is new. Same read as --spec; same
#                                             fallback on gitlab, azure and file mode;
#                                             same trusted-authors-only stage comments.
#   comment-issue <n> <body>                  Post comment on issue <n>
#                 <n> --body-file <path|->    ...or read the body from a file, or from
#                                             stdin with "-" (heredoc; #342)
#                                             A positional <body> of exactly "-" is
#                                             refused (exit 1, nothing posted): it is
#                                             NOT stdin. Use `--body-file -` (#449).
#   post-threat-model <n> --body-file <path|->  (#1089) Post the issue's latest PM
#                                             spec (the one `view-issue --spec`
#                                             keeps), unchanged, from its
#                                             "**PM spec:**" line, then a blank line
#                                             and the given section, as one new
#                                             comment with LF line endings (CRLF
#                                             and lone CR are converted, #1099).
#                                             The threat stage sends only its
#                                             `## Threat model` section. Exit 1,
#                                             nothing posted, for a section with no
#                                             `## Threat model` line or an issue
#                                             with no PM spec comment; the size caps
#                                             apply to the combined comment. github,
#                                             github-api, gitlab, azure; file mode
#                                             exits 2.
#   post-design <n> --body-file <path|->      (#1658) The same for the designer
#                                             stage's `## Design` section. Each
#                                             distinct proposal is a new numbered
#                                             issue comment; an exact retry is a no-op.
#   draft-append <name> --body-file -         (#1089) Append stdin to
#                                             .talos/drafts/<name>.md in the
#                                             checkout and print
#                                             `path=<p> bytes=<total>`: a long body
#                                             is built in parts, then passed with
#                                             --body-file <p>, because a headless
#                                             claude session refuses a Bash command
#                                             over about 9 KB. <name> is
#                                             [a-z0-9-]+. No provider call.
#   close-issue <n> <body>                    Close issue with a comment
#               <n> --body-file <path|->      ...or read the comment from a file / stdin
#               <n> --no-comment              ...or close without a comment (a retry)
#   label-issue <n> [--add <l>] [--remove <l>]  Add/remove labels
#   check-epic-acceptance <n>                 Scan issue <n>'s body for unticked
#                                             "- [ ] " checklist boxes. Exits 0
#                                             (no output) when none remain —
#                                             including bodies with no checkboxes
#                                             at all. Exits non-zero and prints
#                                             each unticked item's text, one per
#                                             line, when any remain. github,
#                                             github-api, gitlab (#303).
#   has-spec <n>                              Exit 0 when issue <n>'s body already
#                                             IS a usable spec — an "acceptance
#                                             criteria" heading (case-insensitive,
#                                             `#`-prefixed or bold) followed by at
#                                             least one `- [ ]`/`- [x]` item, or the
#                                             `spec:ready` label — so the orchestrator
#                                             can skip the PM stage (#199). Exit 1
#                                             otherwise. Prints nothing either way.
#                                             GitHub only (github, github-api parity).
#   slug-for <title>                          Print the `<=40`-char slug for
#                                             `fix/issue-<n>-<slug>` / `feat/issue-
#                                             <n>-<slug>`: title lowercased,
#                                             non-alphanumeric runs collapsed to a
#                                             single '-', trimmed. Provider-agnostic
#                                             (#199).
#   create-pr <branch> <title> <body-file>    Open a pull / merge request
#                                             (<title> `-`: the first non-blank
#                                             line of stdin, #1540)
#             [--draft]                       ...as a DRAFT (#332): GitHub
#                                             `draft: true`, glab `--draft`, az
#                                             `--draft true`; `--draft` goes
#                                             after the three positionals. File
#                                             mode stays a no-op.
#   ready-pr <n>                              Mark a draft PR ready for review
#                                             (#332): GitHub GraphQL
#                                             markPullRequestReadyForReview (the
#                                             one mutation REST lacks), `glab mr
#                                             update --ready`, `az repos pr
#                                             update --draft false`. Exit 0 only
#                                             on success; every failure (bad or
#                                             non-numeric id, setup error, file
#                                             mode) is exit 2.
#   draft-pr <n>                              Convert a PR back to a draft
#                                             (#332): GitHub GraphQL
#                                             convertPullRequestToDraft, `glab mr
#                                             update --draft`, `az repos pr
#                                             update --draft true`.
#                                             Same exit contract as ready-pr.
#   pr-is-draft <n>                           Print `draft` or `ready` (#332).
#                                             Exit 0 = draft, 1 = ready, 2 =
#                                             unverified (fetch failed, bad or
#                                             non-numeric PR id, unparseable
#                                             response, unsupported provider:
#                                             file; setup error: no
#                                             token, unknown provider, missing
#                                             CLI; --dry-run). Exit 0 only with
#                                             stdout exactly `draft`, exit 1 only
#                                             with stdout exactly `ready` (enforced
#                                             for every provider by the dispatcher);
#                                             stdout is empty on every exit 2.
#                                             Callers dispatch QA / the CI wait
#                                             only on exit 1.
#   pr-ci-runs <n>                            Print the number of `pull_request`
#                                             workflow runs of THIS PR that
#                                             executed (#332): one listing for
#                                             the head branch, keeping runs whose
#                                             pull_requests[] names this PR and
#                                             dropping `skipped` ones (a draft
#                                             push skipped by the `draft != true`
#                                             guard is not CI that ran). github
#                                             only; every other provider exits 2,
#                                             and so does any setup error, a
#                                             failed, truncated or unparseable
#                                             listing, a run that cannot be
#                                             attributed to a PR (empty
#                                             pull_requests[], e.g. a fork) or a
#                                             total at GitHub's 1000-result cap
#                                             (never a short count). Call it
#                                             while the PR is OPEN: after
#                                             `merge-pr` deletes the head branch
#                                             every run reads as unattributed.
#   view-pr <n|branch>                        View PR details
#   list-prs                                  List open PRs
#   diff-pr <n>                               Show PR diff
#          <n> --git                          The diff with git headers
#                                             (`diff --git`, `new file mode`), for
#                                             parsers. gitlab builds it from the
#                                             MR diffs API and exits 1 when GitLab
#                                             withholds a file's content; the
#                                             other providers' diff has them.
#                                             github: a diff GitHub refuses with
#                                             406 (over 300 files / 20,000 lines)
#                                             is rebuilt from the paginated files
#                                             API (#1511), with one stderr note;
#                                             it exits 1 with nothing on stdout
#                                             when a file's patch is withheld or
#                                             the list is empty or reaches
#                                             GitHub's 3000-file cap. Any other
#                                             failure: no fallback.
#          <n> --stat                        Print a `git diff --stat`-style
#                                             per-file summary (path, additions,
#                                             deletions) instead of the full diff,
#                                             so reviewer/security/QA can decide
#                                             whether they need the full diff at
#                                             all (#201). Derived from the same
#                                             paginated PR-files endpoint pr-files
#                                             (#200) uses; gitlab counts the +/-
#                                             lines of the MR diffs, azure converts
#                                             `git diff --numstat` (#766). Same
#                                             output on all three; the file
#                                             provider has no PRs. There is no
#                                             --files flag: use pr-files.
#   checkout-pr <n>                           Check out PR branch locally
#   approve-pr <n> <body>                     Approve a PR with a comment
#              <n> --body-file <path|->       ...or read the comment from a file / stdin
#   label-pr <n> [--add <l>] [--remove <l>]   Add/remove labels on PR
#   pr-checks <n>                             Show CI check status: one line per
#                                             check run or commit status, "name
#                                             TAB pass|fail|pending|skipping|
#                                             cancel TAB elapsed TAB url". Exit
#                                             1 when any failed, 8 while any is
#                                             pending, else 0.
#   pr-checks-required <n>                    Exit 0 only when every check in
#                                             merge.required_checks passes on
#                                             the current head; exit 2 while
#                                             any is pending/missing, exit 1
#                                             on failure or an empty
#                                             merge.required_checks (#205);
#                                             gitlab and azure judge the head
#                                             pipeline / blocking policies then
#                                             (#737, #686).
#                                             A skipped or neutral check
#                                             is pending, not failed (#435): a
#                                             draft push leaves one until the
#                                             ready_for_review run replaces it.
#                                             It never passes, so a persistent
#                                             skip ends exit 2 at the deadline.
#                                             A GitHub read that fails is exit 2
#                                             too, never a pass, with a
#                                             `pr-checks-required: unread:` stderr
#                                             line that tells it from pending
#                                             (#1727). A last stderr line
#                                             `pr-checks-required: missing:
#                                             head=<full sha> <names>` (#1689)
#                                             names the required checks with no
#                                             run on that commit while nothing
#                                             there is under way; without it, or
#                                             when an answer was partial, they
#                                             are pending.
#              <n> --no-requeue               ...read only (#1727): azure sends
#                                             no requeue of a stuck policy
#                                             evaluation (it reads as pending)
#                                             and writes no marker; other
#                                             providers answer as without it
#              <n> --wait <seconds>          ...poll (30, 60, then 120 s steps) until not 2 or
#                                             <seconds> (digits, <= 3600, read in
#                                             base 10: 08 and 09 are valid, 0010
#                                             is 10; #449) pass;
#                                             github/github-api only (#355)
#   ref-checks-required <sha|branch>          The same judgement on a commit or
#                                             branch head, not a PR (#928): one
#                                             pr-checks line per required check
#                                             reported on the resolved sha, and
#                                             exit 0 / 1 / 2 as above. Exit 3
#                                             when it cannot judge (a bad or
#                                             unresolved ref, a failed or
#                                             unparseable read, an empty
#                                             merge.required_checks): one
#                                             stderr line, nothing on stdout.
#                                             file reads <git-common-dir>/
#                                             talos-checks/<sha>.tsv. No --wait.
#   merge-pr <n> [--sha <sha>]               Merge the PR (azure, #709: merge.method
#                                             squash/unset --squash true with the PR
#                                             title as commit message, merge --squash
#                                             false, rebase no flag; create-pr
#                                             passes the same --squash)
#                                             --sha (#941) merges only while the PR
#                                             head is still <sha>, which must match
#                                             ^[0-9a-f]{40}$ (anything else: exit 1,
#                                             no provider call, --dry-run too).
#                                             github: the merge PUT's `sha` (a moved
#                                             head is a 409, exit 1, branch kept);
#                                             gitlab: guarded API PUT with sha, else
#                                             `glab mr merge --sha`; azure: REST
#                                             PATCH with lastMergeSourceCommit
#                                             and the same completionOptions; file:
#                                             ignored. Without it: unchanged.
#                                             Driver snapshots (TALOS_MERGE_ISSUE,
#                                             *_PR_LABELS, *_ISSUE_LABELS, and for
#                                             a queue *_BASE_SHA and *_TREE) also
#                                             require the guarded final read. Exit
#                                             5: definite refusal; 6: completion
#                                             unverified, never blindly retry.
#   rate-limit                               The core and graphql quota of GitHub's
#                                             REST API (#1004): {"core": {"limit",
#                                             "remaining", "reset"}, "graphql": {...}}.
#                                             Costs no quota. Exit 2 on a provider
#                                             other than github/github-api.
#   enqueue-pr <n> [--sha <sha>]             Put the PR into its base branch's
#                                             GitHub merge queue (#932, the queue's
#                                             github mode): GraphQL enqueuePullRequest
#                                             with the head sha as expectedHeadOid;
#                                             never a merge, no REST fallback.
#                                             --sha <approved head> (#1526, what
#                                             gate merge passes): bound as the
#                                             expectedHeadOid (gitlab: the train's
#                                             sha); a head that moved from it is
#                                             exit 1 with nothing queued. A value
#                                             that is not 40 lowercase hex is a
#                                             usage error (exit 1, no provider
#                                             call, --dry-run too).
#                                             gitlab (#1466): the MR joins its
#                                             target branch's merge train (POST
#                                             merge_trains/merge_requests/<n> with
#                                             the head sha); `PR #<n> merged by the
#                                             merge train` once it merged; exit 4 =
#                                             the train dropped it at this head
#                                             (not added again until a new push).
#                                             Exit 0 = `Queued PR #<n>` or `PR #<n>
#                                             already queued`; 1 = the read or the
#                                             mutation failed or was refused; 2 = a
#                                             provider other than github/github-api/
#                                             gitlab (no provider call); 3 = the base
#                                             branch has no merge queue (gitlab: the
#                                             project has no merge trains).
#   update-branch <n>                        Update the PR's head branch by
#                                             merging its base into it
#                                             server-side (#289): GitHub
#                                             `PUT .../pulls/{n}/update-branch`
#                                             with expected_head_sha (gh and
#                                             github-api parity), GitLab
#                                             `glab mr rebase`. Exit 0 on
#                                             success; exit 1 on a head-moved
#                                             conflict (HTTP 409) or other
#                                             GitHub failure; exit 2 where
#                                             unsupported (azure, file mode) —
#                                             callers skip silently and fall
#                                             back to the developer merge-base
#                                             dispatch. Does NOT resolve
#                                             content conflicts on the PR's
#                                             own files: a 409 there means
#                                             the caller must dispatch the
#                                             developer merge-base task.
#   comment-pr <n> <body>                     Post comment on PR <n>
#              <n> --body-file <path|->       ...or read the body from a file, or from
#                                             stdin with "-". A positional <body> of
#                                             exactly "-" is refused like
#                                             comment-issue (#449).
#   find-pr <issue-n> [state]                 Find PRs for an issue (branch has
#                                             issue-<n> or title/body has #<n>).
#                                             state: open (default) | merged | all
#                                             merged: only the branch or a closing
#                                             keyword (Closes #<n>) counts (#298).
#                                             azure also matches PRs linked to the
#                                             work item. Exit 2 = find-pr is not
#                                             implemented for this provider (never
#                                             "no PR found").
#   check-pr-files <n>                        Exit 1 if the PR touches any
#                                             merge.forbidden_files pattern
#   pr-files <n>                              Print the PR's changed paths, one per
#                                             line -- no filtering, no exit-1 gate
#                                             (that's check-pr-files). Fully paginated
#                                             (#171 pattern) so PRs with >100 changed
#                                             files are never silently truncated.
#                                             Used by the Step 3e Phase 1 docs-mode
#                                             gate (#200) to decide whether the docs
#                                             stage needs to run at all. github,
#                                             github-api, gitlab (#303, MR diffs
#                                             API), azure (#304, last iteration's
#                                             changes); a failed fetch exits 1.
#                                             file mode fails open (empty stdout).
#   required-roles <n>                        (#835) Which review roles (reviewer,
#                                             security, adversarial) the PR needs,
#                                             the one resolver of roles.required_when.
#                                             One stdout line: `required-roles
#                                             head=<sha> roles=<csv> skipped=<csv|->
#                                             reason=<config-absent|no-match|matched|
#                                             partial|unclassified|unsupported-provider|
#                                             config-invalid|files-unreadable|
#                                             repeat-findings|history-unreadable>
#                                             matched=<up to 20 paths|-> matched_count=<n>`.
#                                             roles= is every enabled review role
#                                             unless the key is set and no changed
#                                             path matches any glob of any entry:
#                                             then the roles that have an entry are
#                                             skipped. With roles.independent_risk
#                                             true, security and adversarial are each
#                                             judged by their own entry (`partial`:
#                                             some path matched, a role is skipped),
#                                             the reviewer is never skipped, and a head
#                                             that moved or a file count that differs
#                                             from the PR's requires every role.
#                                             In automatic mode
#                                             (pipeline.consolidate_roles true, or not
#                                             set with independent_risk true) no
#                                             role is skipped unless independent_risk is
#                                             true, the reviewer is enabled with no
#                                             pipeline.stage_when condition,
#                                             pipeline.risk_areas is a valid non-empty
#                                             list, and no path, previous path, title or
#                                             label names an area (nor a path a
#                                             migration). Talos's own stage and approval
#                                             labels, by exact name, are not judged.
#                                             A key that is not set also needs QA
#                                             enabled and a valid required_when. From
#                                             the third round on nothing is skipped:
#                                             trusted findings on two earlier heads
#                                             (`repeat-findings`), or a review history
#                                             that cannot be read
#                                             (`history-unreadable`, head=-).
#                                             Fails closed: an unreadable or
#                                             empty file list, a path that is absolute
#                                             or has `..`, a backslash or a control
#                                             character, a rename whose previous name
#                                             matches, a provider other than github /
#                                             github-api, or an invalid value require
#                                             every enabled role. Exit 0 whenever it
#                                             decided; a caller that gets another exit
#                                             or an unparsable line requires every role.
#   forbidden-files-judge                     Print which of the NUL-terminated paths on
#                                             stdin check-pr-files would refuse (#1681).
#   check-pr-body <n>                         Exit 0 when the PR body has a `Positive
#                                             controls:` section and an `AC to test
#                                             map:` section, each with text; exit 1
#                                             with one stderr line per missing one
#                                             (`check-pr-body: missing positive-control
#                                             list` / `missing AC to test map`); exit 2
#                                             on a non-numeric <n>. Reads only the PR
#                                             body (the view-pr fetch), never the config
#                                             or the checklist file: the merge gate asks
#                                             only when developer.checklist is set. A
#                                             failed fetch exits 1 (fails closed). file
#                                             mode: not applicable (exit 0).
#   check-closing-keyword <n|branch> <issue>  Exit 1 if the PR body has a closing
#                                             keyword for <issue> while other PRs
#                                             for that issue are still open.
#                                             azure (#304) is link-based: the PR is
#                                             linked to work item <issue> and
#                                             another active PR is linked to it or
#                                             on an issue-<issue> branch.
#                                             Exits 0 + stdout marker when data
#                                             cannot be fetched or scanned;
#                                             `talos.sh gate merge` waits on it.
#   pr-closes-issue <n> <issue>               Print `closes` when the merged PR's
#                                             body has a closing keyword for <issue>
#                                             (azure: the PR is linked to work item
#                                             <issue>), else `part-of` (#822). Exit
#                                             0, or 2 with nothing on stdout when
#                                             the PR cannot be read (fail closed;
#                                             file mode). `talos.sh post-merge`
#                                             closes the issue only on `closes`.
#   batch-members <lead>                      The open issues whose body has a line
#                                             `Batched into: #<lead>` (#834): their
#                                             numbers, ascending, one per line, read
#                                             from list-issues. A lead with no member
#                                             prints nothing (exit 0); an unreadable
#                                             list exits 3, nothing on stdout (the
#                                             callers fail closed on exactly that).
#   ci-failure-excerpt <pr|sha>               The runner's failure lines from the log of
#                                             each failed job, once a required check is
#                                             red (#993, #1137): `job <name> (run <id>):`
#                                             then FAIL, expected:/actual:/missing:,
#                                             first failure: and RESULT: lines, or the
#                                             log's last 20 lines when it has none.
#                                             Every failed job, the required ones
#                                             first, then the run's job order; they
#                                             share 120 lines fairly (40 a job at
#                                             most, a job's unused share going to
#                                             the others), no aggregator guessing
#                                             (#1223). A PR whose
#                                             head has no failed required job reads
#                                             the candidate its trusted talos:queue
#                                             eject marker names at that head; a sha
#                                             never falls back. For stages that cannot
#                                             read CI logs. Another provider or an
#                                             unreadable log is one
#                                             `ci-failure-excerpt: unavailable (<why>)`
#                                             line; always exit 0.
#   rerun-ci <n>                             Re-run failed CI for the PR head SHA: only
#                                             each workflow's newest run is re-run (#1077)
#   rerun-ci --sha <sha>                      Re-run the failed jobs of each workflow's
#                                             newest run, when failed, of a commit
#                                             that is no PR (#950, the merge
#                                             queue's candidate). github
#                                             only; every other provider exits 1
#                                             with one stderr line. Exit 0 only when
#                                             a re-run started; 2 when no run has
#                                             failed yet but one is in progress
#                                             (ask again); 1 for no failed run.
#   pr-head <n>                               Print the current head SHA for a PR
#   pr-merge-commit <n>                       (#1661) Print the commit a merged PR became on
#                                             its base branch (squash or merge commit); exit 1
#                                             when not merged or unreadable. github, github-api,
#                                             gitlab, azure.
#   pr-head-ref <n>                           Print the PR's head branch name (#607).
#                                             Exits 1 with nothing on stdout when it
#                                             cannot be read. github, github-api,
#                                             gitlab, azure; file mode has no PR
#                                             (exit 1).
#   pr-state <n> [--labels]                   Print `open`, `closed` or `merged` for the
#                                             PR (#1057: `talos.sh run` asks before a
#                                             dispatch), then with --labels one label
#                                             name a line (#1681). Exits 1 with nothing
#                                             on stdout when either cannot be read.
#                                             github, github-api, gitlab, azure; file
#                                             mode has no PR.
#   pr-mergeable <n>                          Print MERGEABLE / CONFLICTING / UNKNOWN
#                                             for the PR's mergeability with its base
#                                             (#214). Exit 0/1/2 respectively. UNKNOWN
#                                             is retried up to 4 times (GitHub computes
#                                             it lazily), sleeping a
#                                             TALOS_RETRY_SLEEP_SCALE-scaled 2s between
#                                             attempts. github/github-api parity;
#                                             gitlab/azure best-effort off their own
#                                             merge-status fields, else UNKNOWN with a
#                                             stderr note; file mode: UNKNOWN (no PR
#                                             concept). Used before dispatching QA and
#                                             before QA's CI wait, since GitHub
#                                             schedules no `pull_request` run for a
#                                             CONFLICTING PR.
#   pr-behind <n>                             Is PR <n> behind its base (#1060)? Exit 0
#                                             (prints `current`): the base head is an
#                                             ancestor of the PR head, the commit the
#                                             API names as pr-head does (#1742; never
#                                             what a late refs/pull/<n>/head holds),
#                                             read from git after a fetch, else from
#                                             the compare API's behind_by. Exit 1
#                                             (prints `behind`): it is not. Exit 2:
#                                             cannot be read, the head included.
#                                             Conflicts are not looked at (see
#                                             conflict-files). github and github-api
#                                             only; the merge gate's stale-base step
#                                             reads it under merge.require_current_base.
#   base-protection <branch>                  Does <branch>'s protection or a ruleset
#                                             require status checks (#1042)? Exit 0
#                                             (prints `open`): none does, so a head
#                                             that has no checks of its own can be
#                                             merged. Exit 1 (prints `checks`): one
#                                             does. Exit 1 prints `checks-bypass` (#1081)
#                                             instead when the authenticated user may
#                                             merge past those checks: admin on the
#                                             repository, admins not enforced by the
#                                             branch protection, and every ruleset that
#                                             requires checks lists the admin role (or
#                                             the user) as a bypass actor. GitHub's 404
#                                             "Branch not protected" on the classic
#                                             read counts as no classic protection
#                                             (#1588); any other failure is exit 2.
#                                             Exit 2: cannot be read (nothing on
#                                             stdout; treat it as `checks`). github
#                                             and github-api only; the merge queue
#                                             reads it once per run.
#   cancel-pr-runs <n>                        Cancel the queued and in-progress workflow
#                                             runs of PR <n>'s head sha that the PR's own
#                                             events started (#1081: the merge queue's
#                                             ready-for-review runs after a merge). Exit 0:
#                                             none left (or none found); 1: a read or a
#                                             cancel failed; 2: a provider other than
#                                             github/github-api (nothing cancelled).
#   cancel-ref-runs <sha>                     Cancel the queued and in-progress workflow
#                                             runs at commit <sha>, whatever event
#                                             started them (#1138: the runs of a merge-
#                                             queue candidate the pass dropped). Exit 0:
#                                             none left (or none found); 1: a read or a
#                                             cancel failed; 2: a provider other than
#                                             github/github-api, or a sha that is not
#                                             40 hex (nothing cancelled).
#   conflict-files <n>                     Print the paths that conflict between
#                                             PR <n>'s head and origin/<base_branch>,
#                                             one per line (#256). Resolved with a
#                                             throwaway `git merge --no-commit` in a
#                                             detached temp worktree outside the
#                                             caller's own checkout -- `git status`/
#                                             `assert-sync` on the caller's checkout
#                                             are unaffected, and the temp worktree is
#                                             removed on every exit path. Exit 0 with
#                                             output when conflicting, exit 0 with no
#                                             output when clean, exit 2 when it cannot
#                                             be determined (fetch/worktree failure).
#                                             github, gitlab and azure (#766), backed
#                                             by one shared implementation (same
#                                             pattern as has-spec/post-approval): the
#                                             head is the commit pr-head names (#1742),
#                                             fetched through refs/pull/<n>/head or
#                                             refs/merge-requests/<n>/head, else by its
#                                             sha; exit 2 when it cannot be fetched. A
#                                             ref that holds another commit is never
#                                             judged. On azure it is the PR's source
#                                             branch. `file` exits 1 (no PRs).
#                                             Used by the Step 3c mergeability gate to
#                                             decide whether a CONFLICTING PR qualifies
#                                             for pipeline-mergebase.sh's mechanical
#                                             union-merge instead of a developer
#                                             merge-base dispatch.
#   check-approval-sha <n> --evidence-list    (#521) One line per contract approval role:
#                                             `evidence role=<r> label=<l> state=<s>`,
#                                             s = present (label on the PR), lost (label
#                                             absent, the role's marker is the exact line
#                                             post-approval writes for the current
#                                             head) or missing. Exit 0; a failed read
#                                             exits 1 with no evidence line.
#   check-approval-sha <n> --verdict-list     (#1673) One line per contract approval role:
#                                             `verdict role=<r> kind=<k> [sha=<sha>]`, k =
#                                             approval (the role's newest talos:approval
#                                             marker), reviewed (its newest talos:reviewed
#                                             findings marker; the role is the comment's
#                                             `**Agent:** <role>` first line) or none. The
#                                             last-line markers and trusted-author rule of
#                                             the verb below; no label is read. Exit 0.
#   check-approval-sha <n> [--stale-list] [--head <sha>]
#                                             Exit 1 if any approval label was earned
#                                             against a non-current head SHA (stale
#                                             approvals); respects
#                                             merge.approval_waiver_paths config
#                                             (code, tests, agent instructions and
#                                             pipeline config are never waivable).
#                                             --head <sha> (#1314) judges the labels
#                                             against <sha> instead of a fresh read
#                                             of the PR head (labels, comments and
#                                             waivers are read as ever). The flags
#                                             combine in any order (#1539): with both,
#                                             --stale-list prints against the head
#                                             --head names.
#                                             --stale-list additionally prints one
#                                             stdout line per stale role:
#                                             "stale role=<role> label=<label>
#                                             sha=<marker sha>"; a role stale
#                                             through a marker fault has no sha=
#                                             (match the line by its prefix).
#   check-approval-sha <n> --active-only      Check present labels only for active stages.
#   check-approval-sha <n> --require-roles    (#848) Opt-in last gate for a merge script:
#                                             the verb above, and in addition exit 1
#                                             with one stdout line `missing role=<role>
#                                             label=<label>` (and a stderr MISSING line)
#                                             per required role whose label is absent.
#                                             Required = the enabled approval roles
#                                             (roles.<role>), less the review roles
#                                             `required-roles` skips. Without the flag
#                                             a PR with no labels still exits 0. Takes
#                                             --stale-list, not --evidence-list (exit 2).
#   record-attempt <issue-n> <stage>          Record one attempt for the given blocking
#     [--pr <pr-n> | --idempotency-key <token>] [--conflict]
#                                             stage on the issue. Reads prior state,
#                                             computes new per-stage count and running
#                                             total, posts a <!-- talos:attempt --> marker
#                                             comment, and prints "stage=<s> count=<k>
#                                             total=<t>" on stdout. A round over a ceiling
#                                             is refused: nothing is recorded, exit 1.
#                                             --conflict (developer): a merge-conflict
#                                             round, counted only against
#                                             limits.max_conflict_rounds.
#                                             --pr <pr-n>: derives the idempotency key
#                                             itself as "<stage>-<pr-head-sha>" by
#                                             resolving the PR's current head SHA
#                                             server-side (same call as the pr-head verb).
#                                             Retry-stable by construction -- the exact
#                                             same command, run again in a fresh shell/
#                                             process, always recomputes the same key as
#                                             long as the PR head has not moved, so callers
#                                             never mint a token by hand (e.g. no
#                                             $(date +%s), which re-evaluates on every
#                                             invocation and defeats dedup on retry). Fails
#                                             closed (exit 1, nothing posted) if the head
#                                             SHA cannot be resolved. Mutually exclusive
#                                             with --idempotency-key.
#                                             --idempotency-key <token>: when the most
#                                             recent marker already carries this stage and
#                                             key, does not post again -- reprints the
#                                             existing counts unchanged and exits with the
#                                             status those counts imply. token must match
#                                             [A-Za-z0-9._-]+ (exit 1 otherwise). Only
#                                             dedupes an immediate retry within the same
#                                             orchestrator turn -- it does not persist
#                                             across process restarts. Use this only when
#                                             no PR exists yet (e.g. developer/validator/pm
#                                             stages before a PR is opened); prefer --pr
#                                             whenever a PR number is available. Omitted:
#                                             unchanged back-compat behaviour (always
#                                             posts).
#   read-attempt <issue-n>                    Print stage/count/total from the most
#                                             recent attempt marker on the issue.
#                                             Exits 0 (prints "stage= count=0 total=0")
#                                             when no marker exists yet.
#   read-comments <issue-or-pr-n>              Print every comment on an issue/PR (GitHub
#                                             treats PRs as issues for this endpoint) as
#                                             {"comments": [...]}, fully paginated (no
#                                             100-comment cap). Shared reader used by both
#                                             read-attempt and post-approval's duplicate-
#                                             marker check (#172). Fail-closed: prints
#                                             nothing and exits 1 on any page failure.
#   previous-comment <pr> <sha256>            (#1722) Print the one comment of
#                                             read-comments whose body has that
#                                             digest, byte for byte; exit 1 when
#                                             none does. Read-only.
#   upsert-pr-comment <pr> --marker <name> --body-file <path|->
#                                             Keep ONE marker comment on PR <pr> up to date
#                                             (#381, epic #334; github, github-api, azure
#                                             (#709: a PATCH of the thread comment, or a
#                                             new thread) and gitlab (#763: a PUT of the MR
#                                             note, or a new note); file exits 2 with `not
#                                             implemented for provider '<p>'`). <name> is a
#                                             TALOS_MARKERS member without `talos:` (e.g.
#                                             spend), else exit 2; a bare `-` argument exits
#                                             2. The body (a file, or stdin with `-`) gets a
#                                             blank line and `<!-- talos:<name> -->` as its
#                                             last line. The newest comment by the
#                                             authenticated user whose last non-blank line is
#                                             that marker (a Claude Code cloud-session footer
#                                             after it is skipped, #640) is PATCHed in place,
#                                             and a copy that differs only by that footer is
#                                             unchanged; else a new one
#                                             is POSTed; an identical body writes nothing.
#                                             Prints the comment URL, then `upserted pr=<n>
#                                             comment=created|updated|unchanged`. The body
#                                             reaches the API on stdin, never argv; the same
#                                             caps as approve-pr apply to the final body (over
#                                             either, an empty body, an unreadable file or a
#                                             closed stdin: exit 1). An unresolved login (GET
#                                             /user is 403 for an Actions GITHUB_TOKEN), an
#                                             unreadable comment list or a failed write is exit
#                                             1 and never a blind duplicate. Works on a merged
#                                             PR. --dry-run prints the planned calls, exit 0.
#   attach-files <pr> <file>...               Upload the files and keep ONE `talos:qa-evidence`
#                                             comment on PR <pr> up to date (#776; github,
#                                             github-api, gitlab, azure; file exits 2 `not
#                                             implemented for provider 'file'`). Each file is a
#                                             regular, non-symlink file (else exit 1 before any
#                                             call); its uploaded name keeps only
#                                             [A-Za-z0-9_.-] and is made unique. On all three
#                                             providers the files are committed to the
#                                             `talos-evidence` branch (created from the default
#                                             branch's head when absent) at pr-<n>/<sha8>/<name>
#                                             (#810): github, one contents-API commit per file,
#                                             linked ?raw=true; gitlab, one repository commits
#                                             API call, linked by its -/raw/ URL; azure, one Git
#                                             pushes API call, linked by its items URL. The
#                                             comment (a `QA evidence for <sha8>` heading,
#                                             images inline, other files as links, the marker)
#                                             goes through upsert-pr-comment's rules, so a later
#                                             round edits it. Prints the comment URL, then
#                                             `upserted ...`. A file that cannot be uploaded is
#                                             listed as `<name>: not attached (<code>: <reason,
#                                             120 characters at most>)` and so is every file
#                                             when the head SHA, the evidence branch or the
#                                             token is missing (the heading then reads `QA
#                                             evidence for PR #<n>`): the comment is still
#                                             posted and the verb exits 0 (#811). Non-zero: the
#                                             comment could not be posted, or (#1720) the PR's
#                                             head is not, or cannot be confirmed as, the commit
#                                             QA was dispatched on and tested; it is read again
#                                             before each upload and before the comment, and
#                                             then nothing more is uploaded or posted.
#                                             --dry-run prints the planned calls, exit 0.
#   attach-design <issue> <file>...           (#1659) attach-files for the designer: the files
#                                             go to the `talos-evidence` branch at
#                                             issue-<n>/design/<name> and ONE `talos:design`
#                                             comment on the ISSUE (a `Design for #<n>`
#                                             heading, images inline, the rest as links) is
#                                             created or edited, keeping the files an earlier
#                                             call listed. github, github-api, gitlab (an issue
#                                             note), azure (a work-item comment); file exits 2
#                                             `not implemented for provider 'file'`. Files are
#                                             checked as attach-files does (exit 1, no call).
#   attach-design <issue> --built [--pr <n>] <file>...   (#1661) The files are the built page,
#                                             PNGs from .talos/qa-shots, stored at
#                                             issue-<n>/design/built/<name>; they replace the
#                                             earlier Built files and the comment becomes a
#                                             Proposed / Built table, one row per PNG pixel
#                                             width, with a `Pull request:` line when --pr is
#                                             given. (A call without --built replaces the
#                                             Proposed files.)
#   attach-design <issue> --merged <pr> <sha8> [--section-file <file>]   (#1661) No file:
#                                             adds one `Built in PR <ref> (<sha8>)` line to
#                                             the comment (nothing when it has it), posting the
#                                             comment with the section when there is none.
#                                             <ref> is #<pr> on GitHub, !<pr> on GitLab and
#                                             Azure DevOps.
#   renders-mermaid                          (#1659) Exit 0 on github, github-api and gitlab
#                                             (a fenced mermaid block is drawn there), 1 on
#                                             azure and file. No provider call.
#   design-copy <issue> <repo path>           (#1659) Copy one stylesheet, font or image of the repo
#                                             into .talos/design under the same relative path, so
#                                             the mock links the app's own styles (the design
#                                             server serves only that folder). Prints the copied
#                                             path; exit 1, nothing written, for a symlink, a
#                                             path outside the repo or in .git/ or .talos/, and
#                                             any other file type. No provider call.
#   design-serve <port>                       (#1659) Serve .talos/design on 127.0.0.1:<port> in the
#                                             foreground (python3 http.server; host and folder
#                                             fixed, one port 1024-65535, else exit 1). The
#                                             designer's only server rule. No provider call.
#   design-kit                                (#1659) Prepare .talos/design for the designer's
#                                             diagram pictures: this install's
#                                             templates/mermaid/render.html and the pinned
#                                             mermaid@11.4.1 (npm, once) as mermaid.min.js.
#                                             Prints the directory; exit 1 says why. No
#                                             provider call.
#   evidence-prune [--merged] [--older-than <days>] [--list]
#                                             Remove the pr-<n>/ folders of finished PRs from
#                                             the `talos-evidence` branch in ONE commit (#817;
#                                             github, github-api, gitlab, azure; file exits 2
#                                             `not implemented for provider 'file'`). --merged
#                                             picks a merged or closed PR, --older-than <days>
#                                             a folder whose newest commit on the branch is
#                                             over <days> days old; both: either. An open PR,
#                                             and a PR whose state cannot be read, keep their
#                                             folder; paths outside pr-<n>/ are never touched.
#                                             The commit: github, the Git Data API (a tree with
#                                             sha null per file, a commit, the ref moved, no
#                                             force); azure, one pushes POST of delete changes;
#                                             gitlab, one commits POST of delete actions.
#                                             --list prints `would-prune pr=<n> reason=merged|
#                                             closed|older` per folder and writes nothing (the
#                                             global --dry-run prints the planned calls). Else
#                                             `pruned pr=<n> reason=...` per folder, then
#                                             `pruned folders=<k> files=<m>`. No branch:
#                                             `evidence-prune: no talos-evidence branch`; no
#                                             selection: `evidence-prune: nothing to prune`;
#                                             both exit 0. A refused read or write prints
#                                             `evidence-prune: <provider> refused (<status>):
#                                             <message>` and exits 1. No selector, <days> not a
#                                             positive integer or an unknown flag: usage, exit 2,
#                                             before any call.
#   edit-pr-body <pr> --body-file <path|->    Replace the description of PR <pr> (#455;
#                                             github, github-api: PATCH pulls/<n>;
#                                             gitlab: PUT merge_requests/<n>; azure:
#                                             PATCH pullRequests/<n>, which refuses a
#                                             body over 4000 characters (exit 1, never
#                                             truncated); file exits 2 `not implemented
#                                             for provider 'file'`). The body comes ONLY from
#                                             a file or stdin with `-`, never argv or a
#                                             positional (exit 2); a non-numeric <pr> or
#                                             a flag with no value is exit 2. The same
#                                             character and byte caps and the unsubstituted-
#                                             placeholder guard as comment-pr apply, and an
#                                             empty body, an unreadable file or a closed
#                                             stdin is exit 1, all before any call.
#                                             Prints `edited pr=<n> body`. Journaled in the
#                                             write log. --dry-run prints the planned call.
#   mark-needs-owner <n> <text> [--work-item] Park a pending owner decision
#                    <n> --body-file <path|->  (#345, epic #333): post ONE comment on issue
#                        [--work-item]        or PR <n> (gitlab/azure: the MR/PR, or with
#                                             --work-item the issue / work item; github
#                                             numbers both together) -- <text>, a blank line, then
#                                             `<!-- talos:needs-owner -->` as the last
#                                             line (no header; a text that already ends
#                                             in that marker line is not marked twice) --
#                                             and then add the label pipeline:needs-
#                                             owner. The text may come from a file or
#                                             from stdin with "-" (a closed or terminal
#                                             stdin exits 1); a text over 65536
#                                             characters or 120000 bytes, an empty text,
#                                             a text that looks like a flag, extra
#                                             arguments and a non-numeric <n> are all
#                                             refused with exit 1 before any call.
#                                             Idempotent only while the item is still
#                                             unanswered: when the newest TRUSTED marker
#                                             comment already has the same body (marker
#                                             line and surrounding whitespace ignored)
#                                             and no trusted human reply is newer, no
#                                             second comment is posted, the label is
#                                             still ensured and the exit is 0. Once the
#                                             item is answered the same text posts a new
#                                             comment. The existing comments are read
#                                             first; a failed read is exit 1, nothing
#                                             posted. Exit 0 only when the comment (or the
#                                             existing one) AND the label both succeed;
#                                             a failed comment POST is exit 1 and no label
#                                             call is made. stdout: `marked n=<n>
#                                             comment=<posted|existing>`. Both comment
#                                             and label use the issues REST endpoints,
#                                             which serve issues and PRs alike. Works on
#                                             an issue in any state. github, github-api;
#                                             azure (#709) takes a PR: the comment
#                                             is a PR thread, the label a PR label;
#                                             gitlab (#763) takes a merge request:
#                                             the comment is an MR note, the label an MR
#                                             label. With --work-item (#1649) <n> is an
#                                             issue / work item on both (github accepts
#                                             and ignores it); file exits 2 with
#                                             "not implemented for provider '<p>'".
#   list-needs-owner [--json] [--clear-answered]
#               [--issue <n>]                 One line per OPEN issue or PR carrying
#                                             pipeline:needs-owner, sorted by number:
#                                               needs-owner n=<n> kind=<issue|pr> answered=<yes|no> question=<text>
#                                             `question=` is ALWAYS THE LAST field and
#                                             runs to the end of the line: it is the first
#                                             non-blank line of the newest trusted marker
#                                             comment (an `**Agent:**` line and the marker
#                                             line skipped), whitespace collapsed to
#                                             single spaces, control characters removed,
#                                             at most 200 characters, so it can never
#                                             forge another field. Parse with --json (one
#                                             array of {n, kind, answered, question};
#                                             n is a number, answered is "yes" or "no")
#                                             rather than splitting lines. An item with
#                                             the label but no trusted marker comment
#                                             prints `question=(no marker comment)` and
#                                             `answered=no`. A marker comment counts only
#                                             when its last non-blank line is the marker
#                                             (before a cloud-session footer, #640);
#                                             with markers.verify_authors (default true)
#                                             it and every reply must be written by
#                                             markers.trusted_authors or the
#                                             authenticated identity -- an outsider's
#                                             comment neither supplies the question nor
#                                             answers it; unresolvable trust fails open
#                                             with `talos:marker-authors-unverified` on
#                                             stderr. answered=yes means a trusted
#                                             comment newer than that marker comment is
#                                             neither a Talos comment (`<!-- talos:` or a
#                                             leading `**Agent:**`) nor empty. Reads every
#                                             page of issues and comments; a failed or
#                                             unparseable fetch is exit 1 with EMPTY
#                                             stdout and nothing cleared, never an empty
#                                             list. No labelled item: exit 0, empty
#                                             stdout (`[]` with --json, so a JSON reader
#                                             always gets an array). --clear-answered removes the label
#                                             from every answered=yes item and prints
#                                             `cleared n=<n>` for each removal that
#                                             succeeded (after the listing; on stderr
#                                             with --json so stdout stays one JSON
#                                             array); a failed removal is exit 1. Without
#                                             the flag no label is changed. github,
#                                             github-api; azure (#709: active PRs only,
#                                             one labels read per PR, the label removed by
#                                             its id); gitlab (#763: open merge requests
#                                             only, kind=pr, the label removed with glab mr
#                                             update --unlabel); file exits 2 as above.
#               --issue <n>                   github, github-api: the same records for
#                                             one issue instead of the whole label
#                                             (#1208), the scoped collect's read. Its
#                                             comments are fetched only when it carries
#                                             the label, and its labels come from the
#                                             issue the collect already read (the pass
#                                             cache), so a scoped pass reads no other
#                                             issue's thread. Refused together with
#                                             --clear-answered, which writes. Any other
#                                             provider exits 2 (`not implemented for
#                                             provider`) and the collect lists the whole
#                                             label as before.
#   check-attempt <issue-n> [<stage> [--pr <pr-n>]]  Exit 1 (and print reason) when EITHER
#                                             ceiling leaves no room for another round;
#                                             exit 0 otherwise. Does NOT record a new
#                                             attempt — use record-attempt for that.
#                                             With <stage>, judges the round that
#                                             `record-attempt <issue-n> <stage> [--pr <pr-n>]`
#                                             would record next.
#   assert-sync                               Assert the working tree is clean AND level
#                                             with origin/<base_branch>. Exits 0 (no
#                                             output) on success. Exits 1 with a message
#                                             on dirty tree, behind-origin, or diverged.
#                                             Dirty-tree check runs BEFORE fetch so the
#                                             working tree is never read in a mixed state.
#                                             Used as an orchestrator precondition before
#                                             dispatching non-worktree-isolated stages.
#   post-approval <pr> <role> [--body-file p; required for reviewer/security] [--issue n] [--recover-only]
#                                             (github, github-api and azure (#684); with
#                                             pr-head, read-comments <pr> and
#                                             check-approval-sha on azure too)
#                                             --recover-only (#521): only the
#                                             duplicate-marker path below: the label
#                                             is applied when the exact marker exists
#                                             at the current head; otherwise exit 3,
#                                             nothing posted, no label applied.
#                                             Fetch head SHA from the PR, construct
#                                             the wrapped approval marker, post it as a
#                                             comment, and apply the approval label.
#                                             Roles: qa, reviewer, security, docs.
#                                             docs (#1687) is refused while the head
#                                             branch holds work that is not in the PR
#                                             head (`pipeline-worktree.sh docs-pushed`).
#                                             Eliminates marker format failures for any
#                                             stage that uses this verb (#146).
#                                             Duplicate-marker check (#172): before
#                                             posting, fetches every PR comment
#                                             (paginated) and skips the post (exit 0, no
#                                             comment-pr call) when an identical marker
#                                             already exists at the current head SHA --
#                                             the label is still applied defensively. A
#                                             failed comment fetch fails closed: exit 1,
#                                             nothing posted.
#                                             Self-check (#549): the verb then runs
#                                             check-approval-sha itself and prints ONE
#                                             result line ending `stamp ok`, or
#                                             `stamp FAILED (...)` with exit 1 -- no
#                                             stage runs a confirmation after it.
#                                             One pass shares its reads (#554): the PR,
#                                             its comments and the login are read once
#                                             before the writes and once after (see
#                                             "Per-pass read cache"); 7 REST calls, not 10.
#                                             --issue <n> tags the calling stage's
#                                             worktree for issue <n> (best effort; the
#                                             main checkout is never tagged).
#                                             A qa body's `AC<n> prose unverified
#                                             (<why>)` lines are posted under "Needs a
#                                             human" (#1095); with qa.unverifiable: fail
#                                             they refuse the approval (exit 1).
#   post-verdict <pr> qa --fail [--issue n] [--summary s] --body-file <path|->
#                                             (#814; github, github-api, azure, gitlab)
#                                             QA's FAIL in one call: renders qa-verdict
#                                             (comments.templates_dir, else the install's
#                                             copy), appends the talos:qa-verdict marker
#                                             (sha=<PR head> digest=<SHA-256 of the
#                                             text above it>), posts it, then adds
#                                             pipeline:blocked and removes pipeline:review
#                                             on the PR (and adds pipeline:blocked on
#                                             --issue), with a talos:blocked-by=qa line
#                                             that lets QA's later PASS clear that block
#                                             (post-approval qa, #1063). A `FAIL: ci-pending`
#                                             summary or first line is a wait: the comment
#                                             is posted, nothing is blocked. Under
#                                             qa.unverifiable: note (#1095) the
#                                             unverified prose lines move under "Needs a
#                                             human", and a body and --summary naming no
#                                             other failure are refused (exit 1, nothing
#                                             posted), except for a ci-pending wait. A
#                                             line outside the known report formats
#                                             counts as a failure.
#                                             The body is the DETAILS; SUMMARY is
#                                             --summary or its first non-blank line. One
#                                             comment per head and verdict content
#                                             (#1109): an identical repeat posts nothing
#                                             and still ensures the labels; a different
#                                             FAIL on the same head is posted. Any other role, no
#                                             --fail, a non-numeric --issue or an empty
#                                             body: exit 1, nothing posted.
#
# Config keys (from talos.pipeline.json via pipeline-config.sh):
#   vcs.provider          github | github-api | gitlab | azure | file   (default: github)
#   vcs.token_env         env-var name for the GitHub token (token transport;
#                         default: GITHUB_TOKEN then GH_TOKEN)
#   vcs.repo              owner/repo  (auto-detected if omitted)
#   vcs.azure.org_url     e.g. https://dev.azure.com/myorg
#   vcs.azure.project     Azure DevOps project name
#   vcs.file.source.path  path to plan.md  (default: plan.md)
#   base_branch           PR target branch
#   merge.method          squash | merge | rebase   (default: squash)
#   issues.assignee       self | <identity> | none   (default: self) -- who
#                         create-issue / assign-issue assign an issue to (#299);
#                         "" = none, with a stderr notice (#305)
#   limits.max_fix_attempts     max consecutive per-stage failures before
#                               pipeline:blocked (default: 3)
#   limits.max_total_dispatches absolute ceiling on total developer dispatches
#                               per issue — never resets (default: 8)
#   limits.max_conflict_rounds  merge-conflict rounds per issue, counted on
#                               their own (default: 3)
#   limits.max_retries          max retries per network call after a rate-limit
#                               / transient error, on top of the original try
#                               (default: 5, so up to 6 total attempts). Must be
#                               a non-negative integer — a non-numeric value is
#                               rejected with a warning and the default is used.
#                               Applies to every network verb in every adapter
#                               via the shared _with_retry helper (#173).
#                               Backoff: Retry-After header when the transport
#                               supplies one, else exponential starting at 2s,
#                               doubling each attempt — both are capped at 60s.
#                               Retried: HTTP 429 (curl paths: decided from the
#                               parsed status code, not text); GitHub 403
#                               secondary-rate-limit/abuse-detection bodies;
#                               gh/glab/az CLI errors whose stderr matches an
#                               anchored rate-limit phrase (never a bare
#                               number). Not retried: 401, 404, 422, and any
#                               other non-matching error — those fail
#                               immediately with today's behaviour.
#                               TALOS_RETRY_SLEEP_SCALE (default 1) scales every
#                               sleep and accepts decimals (e.g. 0.1); set to 0
#                               in tests for instant runs.
#
# --dry-run: print the underlying CLI command instead of running it.
#            For file mode: describe the edit without applying it.
#
# Exit behaviour:
#   Exits non-zero on real errors so the orchestrator can react.
#   File-not-found / missing CLI → descriptive stderr + exit 1.
#   Webhook-safe no-ops (create-pr / merge-pr in file mode) → exit 0 + message.
#
# Provider notes:
#   github      — ONE REST client. Transport: `gh api` when `gh` is on PATH and
#                 authenticated, else curl with GITHUB_TOKEN or GH_TOKEN.
#   github-api  — the same client pinned to the token transport (curl), for CI
#                 and containers: no `gh` needed; set GITHUB_TOKEN or GH_TOKEN.
#                 Projects v2 board updates also use the token (pipeline-status.sh).
#   gitlab  — best-effort; requires `glab` CLI authenticated.
#   azure   — best-effort; requires `az` CLI + azure-devops extension:
#               az extension add --name azure-devops
#               az devops configure --defaults organization=<org_url> project=<project>
#   file    — no VCS needed; edits a markdown checklist file (plan.md).
#
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# cfg() (#169): dumps the config once per invocation and answers lookups
# from that cache instead of re-parsing on every call. Guarded (#169 review):
# a partial install/sync may not yet ship pipeline-cfg-cache.sh: that is fatal
# (no per-call fallback: it would hide the fail-closed exit of a broken table).
if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
else
  echo "talos: pipeline-cfg-cache.sh missing; reinstall Talos" >&2
  exit 1
fi

# with_lock (#180 pattern, #262 review follow-up): `_vcs_shared_conflict_files`'s
# `git worktree add`/`remove` race the same shared git-common-dir metadata
# pipeline-worktree.sh's create/remove/sweep and pipeline-mergebase.sh's own
# worktree already serialize against. Guarded the same way as
# pipeline-cfg-cache.sh above: a missing helper is fatal, never an unlocked run.
if [ -f "$SCRIPT_DIR/pipeline-lock.sh" ]; then
  . "$SCRIPT_DIR/pipeline-lock.sh"
else
  echo "talos: pipeline-lock.sh missing; reinstall Talos" >&2
  exit 1
fi

# _talos_curl_bearer (#1608): the token transport's bearer header goes to curl
# as a config on stdin, never on argv. Guarded the same way: a missing helper
# is fatal, never a token on the command line.
if [ -f "$SCRIPT_DIR/pipeline-curl-auth.sh" ]; then
  . "$SCRIPT_DIR/pipeline-curl-auth.sh"
else
  echo "talos: pipeline-curl-auth.sh missing; reinstall Talos" >&2
  exit 1
fi

# ── Contract (#178): roles / labels / markers single source of truth ────────
# Makes TALOS_ROLES/TALOS_APPROVAL_LABELS/TALOS_APPROVAL_ROLES available
# script-wide. If pipeline-contract.sh is missing (partial install/sync),
# _vcs_shared_contract_env() (below, in the shared-helper block -- so test
# harnesses that `eval` only that byte range still work) is the single
# place that falls back to the pre-#178 literals instead of leaving these
# undefined; nothing here needs its own copy of that fallback.
[ -f "$SCRIPT_DIR/pipeline-contract.sh" ] && . "$SCRIPT_DIR/pipeline-contract.sh"

DRY_RUN=false
ALLOW_CLOSED=false
VERB=""
ARGS=()
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --allow-closed) ALLOW_CLOSED=true ;;
    *)
      [ -z "$VERB" ] && VERB="$arg" || ARGS+=("$arg")
      ;;
  esac
done

if [ -z "$VERB" ]; then
  echo "Usage: pipeline-vcs.sh [--dry-run] <verb> [args...]" >&2
  exit 1
fi

# A structured judgment runner can inspect a change, not publish its own
# decision. Default deny, including local mutations (checkout, draft-append),
# mixed read/write verbs (list-needs-owner --clear-answered) and future verbs.
# File-mode issue reads that assign IDs are excluded below, once resolved.
_VCS_READ=false
case "$VERB" in
  capabilities|resolve-repo|slug-for|current-user|user-id|issue-assignees|list-assignees|list-sprint|\
  list-issues|view-issue|has-spec|check-epic-acceptance|read-comments|previous-comment|read-attempt|check-attempt|\
  list-prs|view-pr|diff-pr|pr-files|pr-head|pr-head-ref|pr-merge-commit|pr-state|pr-behind|\
  pr-is-draft|pr-mergeable|pr-closes-issue|check-approval-sha|check-pr-body|check-pr-files|\
  check-closing-keyword|find-pr|base-protection|required-roles|pr-ci-runs|pr-checks|\
  pr-checks-required|ref-checks-required|ci-failure-excerpt|rate-limit|list-default-commits|\
  list-regresses|list-merged-prs) _VCS_READ=true ;;
esac
if [ "${TALOS_RESULT_READONLY:-}" = 1 ] && [ "$_VCS_READ" != true ]; then
  echo 'pipeline-vcs: reason=result-readonly' >&2
  exit 2
fi

# GitHub and github-api name two transports for one namespace. No other
# hosted adapters share issue numbers, closing keywords or PR ids.
_vcs_same_host() {
  [ "$1" = "$2" ] || [ "$1:$2" = github:github-api ] || [ "$1:$2" = github-api:github ]
}

_vcs_plan() {
  local policy checks
  if [ "$VERB" = capabilities ]; then
    policy="$("$SCRIPT_DIR/pipeline-config.sh" --vcs-policy 2>/dev/null)" || policy=""
  else
    # Resolve against the same typed config snapshot as credentials and repo.
    policy="$(_TALOS_VCS_POLICY=1 cfg_src vcs_policy)"
    # Preserve the legacy malformed-file fallback for non-mutating reads
    # only, never for invalid typed selections or for a capability report.
    if [ "$_VCS_READ" = true ] && { [ -z "$policy" ] || [ "$policy" = malformed ]; }; then
      policy="github git github github github none"
    fi
  fi
  read -r _HOST _SOURCE _TRACKER _REVIEW _CI checks _RUNNER _MODEL <<< "$policy"
  _PROBLEM=""
  if [ -z "$checks" ]; then
    _PROBLEM=config-unreadable
  elif [ "$_SOURCE" != git ]; then
    _PROBLEM=unsupported-source
  elif [ "$_HOST" = invalid ]; then
    _PROBLEM=unsupported-host
  elif ! _vcs_same_host "$_HOST" "$_TRACKER"; then
    _PROBLEM=incompatible-tracker
  elif ! _vcs_same_host "$_HOST" "$_REVIEW"; then
    _PROBLEM=incompatible-review
  elif [ "$_CI" = file ] && [ "$_HOST" != file ]; then
    [ "$checks" = checks ] || _PROBLEM=file-ci-requires-checks
  elif ! _vcs_same_host "$_HOST" "$_CI"; then
    _PROBLEM=incompatible-ci
  fi
  if [ "$VERB" = capabilities ]; then
    local ok=true cancel=false conditional=false hosted=false
    [ -z "$_PROBLEM" ] || ok=false
    case "$_CI" in github|github-api) cancel=true ;; esac
    case "$_REVIEW" in github|github-api|gitlab|azure) conditional=true; hosted=true ;; esac
    if [ "$_HOST" = file ]; then _HOST=none; _REVIEW=none; fi
    if [ "$_PROBLEM" = config-unreadable ]; then _HOST=""; fi
    # Only allowlisted identifiers, booleans and fixed reason codes reach JSON.
    printf '{"compatible":%s,"reason":"%s","source":"%s","host":"%s","tracker":"%s","review":"%s","ci":"%s","runner":"%s","model":"%s","hosted_review":%s,"conditional_merge":%s,"cancel_runs":%s}\n' \
      "$ok" "$_PROBLEM" "$_SOURCE" "$_HOST" "$_TRACKER" "$_REVIEW" "$_CI" "$_RUNNER" "$_MODEL" "$hosted" "$conditional" "$cancel"
    [ "$ok" = true ] && exit 0
    exit 2
  fi
  if [ -n "$_PROBLEM" ]; then
    echo "pipeline-vcs: $VERB: reason=$_PROBLEM" >&2
    [ "$VERB" != ref-checks-required ] || exit 3
    case "$VERB" in pr-is-draft|pr-ci-runs|ready-pr|draft-pr|pr-closes-issue|create-pr) exit 2 ;; esac
    [ "$_PROBLEM" != unsupported-host ] || exit 1
    exit 2
  fi
  if [ "${TALOS_RESULT_READONLY:-}" = 1 ] && [ "$_TRACKER" = file ]; then
    case "$VERB" in list-issues|view-issue) echo 'pipeline-vcs: reason=result-readonly' >&2; exit 2 ;; esac
  fi
  PROVIDER="$_REVIEW"
  case "$VERB" in
    list-issues|view-issue|comment-issue|label-issue|close-issue|create-issue|assign-issue|\
    issue-assignees|unassign-issue|list-assignees|list-sprint|has-spec|check-epic-acceptance|\
    read-attempt|check-attempt|record-attempt|post-threat-model|post-design|attach-design|batch-members)
      PROVIDER="$_TRACKER" ;;
    read-comments|mark-needs-owner)
      if [ "${#ARGS[@]}" -gt 1 ] && [ "${ARGS[${#ARGS[@]}-1]}" = --work-item ]; then PROVIDER="$_TRACKER"; fi ;;
    pr-checks|pr-checks-required|ref-checks-required|ci-failure-excerpt|pr-ci-runs|rerun-ci|cancel-pr-runs|cancel-ref-runs)
      PROVIDER="$_CI"
      if [ "$_CI" = file ] && [ "$_HOST" != file ]; then
        case "$VERB" in
          pr-checks|pr-checks-required) PROVIDER="$_REVIEW" ;; # resolve the PR head
          ref-checks-required) ;;
          rerun-ci)
            # Exit 2 means a run is still in progress: the queue would poll.
            echo "pipeline-vcs: rerun-ci: not supported by file CI" >&2; exit 1 ;;
          *) echo "pipeline-vcs: $VERB: not supported by file CI" >&2; exit 2 ;;
        esac
      fi ;;
  esac
}

if [ "$VERB" = capabilities ]; then _vcs_plan; fi

# ── Resolve config path for Python blocks (#116) ─────────────────────────────
# Mirrors the canonical project config in pipeline-config.sh (#526); passed as
# TALOS_CFG env var to Python blocks that need to detect config-parse failures.
_TALOS_CFG="${PIPELINE_CONFIG:-}"
if [ -n "${TALOS_RUN_BASE_BLOB:-}" ]; then
  _TALOS_CFG=""
elif [ -z "$_TALOS_CFG" ]; then
  # The canonical project config only (#526): no name list, no precedence.
  if [ -f "talos.pipeline.json" ]; then _TALOS_CFG="talos.pipeline.json"
  else
    # Run from a subfolder (#1110): the repo (or worktree) root's config.
    _TALOS_CFG_TOP="$(git rev-parse --show-toplevel 2>/dev/null)" || _TALOS_CFG_TOP=""
    if [ -n "$_TALOS_CFG_TOP" ] && [ -f "$_TALOS_CFG_TOP/talos.pipeline.json" ]; then
      _TALOS_CFG="$_TALOS_CFG_TOP/talos.pipeline.json"
    fi
  fi
fi

# ── Config-parse warning (#116) ───────────────────────────────────────────────
# When a config file exists but cannot be parsed, warn once here in-process.
# No sentinel file is written: there is nothing an unprivileged external process
# can pre-create to suppress this check. Each pipeline-vcs.sh invocation either
# parses the config successfully (silent) or emits exactly one warning (below).
# Direct callers of pipeline-config.sh receive silent default-fallback behaviour;
# that is the intended degradation path for non-pipeline invocations.
if [ -n "$_TALOS_CFG" ] && [ -f "$_TALOS_CFG" ]; then
  if ! python3 -I - "$_TALOS_CFG" 2>/dev/null <<'_CFG_PARSE_CHECK'
import sys, json
p = sys.argv[1]
try:
    # JSON only (#526): the config parser is json, like the loader's.
    json.load(open(p))
    sys.exit(0)
except Exception:
    sys.exit(1)
_CFG_PARSE_CHECK
  then
    printf 'pipeline-config: WARNING -- %s could not be parsed (malformed JSON); ALL configuration keys are using built-in defaults.\n' "$_TALOS_CFG" >&2
  fi
fi


_vcs_plan

# create-pr --draft (#332): a flag after the three positionals. Pulled out of
# ARGS here so every adapter sees the same positionals; _PR_DRAFT carries it.
_PR_DRAFT=false
if [ "$VERB" = "create-pr" ] && [ "${#ARGS[@]}" -gt 3 ]; then
  _cp_args=("${ARGS[@]:0:3}")
  for _cp_a in "${ARGS[@]:3}"; do
    if [ "$_cp_a" = "--draft" ]; then _PR_DRAFT=true; else _cp_args+=("$_cp_a"); fi
  done
  ARGS=("${_cp_args[@]}")
  unset _cp_args _cp_a
fi
# create-pr <branch> - <body-file> (#1540): the title is the first non-blank
# line of stdin (a quoted heredoc), so a title a stage wrote is never a shell word.
if [ "$VERB" = "create-pr" ] && [ "${ARGS[1]-}" = "-" ]; then
  _cp_t="$(grep -m 1 -v '^[[:space:]]*$' || true)"
  _cp_t="${_cp_t#"${_cp_t%%[![:space:]]*}"}"; _cp_t="${_cp_t%"${_cp_t##*[![:space:]]}"}"
  [ -n "$_cp_t" ] || { echo "pipeline-vcs: create-pr: no title on stdin" >&2; exit 1; }
  ARGS[1]="$_cp_t"; unset _cp_t
fi

# merge-pr --sha <sha> (#941): the head the gates approved. Pulled out of ARGS
# into _MERGE_SHA here, before the config reads and the repo auto-detect, so a
# bad value is a usage error (exit 1) with no provider call, --dry-run included.
# rerun-ci --sha <sha> (#950) takes the same flag: the commit to re-run, no PR.
# enqueue-pr --sha <sha> (#1526): the head the merge gate approved, the only one
# the provider's queue may take.
_MERGE_SHA=""
if [ "$VERB" = "merge-pr" ] || [ "$VERB" = "rerun-ci" ] || [ "$VERB" = "enqueue-pr" ]; then
  _ms_args=() _ms_i=0
  while [ "$_ms_i" -lt "${#ARGS[@]}" ]; do
    if [ "${ARGS[$_ms_i]}" = "--sha" ]; then
      _MERGE_SHA="${ARGS[$((_ms_i + 1))]-}"
      if ! [[ "$_MERGE_SHA" =~ ^[0-9a-f]{40}$ ]]; then
        # A plain case, not one inside $( ): macOS bash 3.2 cannot parse that.
        case "$VERB" in
          merge-pr) _ms_word=merged ;;
          enqueue-pr) _ms_word=queued ;;
          *) _ms_word=re-run ;;
        esac
        echo "pipeline-vcs: $VERB: --sha needs a 40-character lowercase hex commit sha (got '$_MERGE_SHA'); nothing $_ms_word" >&2
        exit 1
      fi
      _ms_i=$((_ms_i + 2))
    else
      _ms_args+=("${ARGS[$_ms_i]}")
      _ms_i=$((_ms_i + 1))
    fi
  done
  ARGS=(${_ms_args[@]+"${_ms_args[@]}"})
  unset _ms_args _ms_i
fi

# Empty label sets are valid; a partial snapshot must never select the
# unguarded CLI. The driver sends the two independent sets one name per line.
_MERGE_GUARD=""
if [ "$VERB" = merge-pr ] && [ -n "${TALOS_MERGE_ISSUE+x}${TALOS_MERGE_PR_LABELS+x}${TALOS_MERGE_ISSUE_LABELS+x}${TALOS_MERGE_BASE_SHA+x}${TALOS_MERGE_TREE+x}" ]; then
  _MERGE_GUARD=1
  if [ "$PROVIDER" = file ] || [ -z "$_MERGE_SHA" ] || ! [[ "${ARGS[0]-}" =~ ^[1-9][0-9]*$ && "${TALOS_MERGE_ISSUE-}" =~ ^[1-9][0-9]*$ ]] \
    || [ "${TALOS_MERGE_PR_LABELS+x}${TALOS_MERGE_ISSUE_LABELS+x}" != xx ] \
    || { [ -n "${TALOS_MERGE_BASE_SHA-}${TALOS_MERGE_TREE-}" ] && ! [[ "${TALOS_MERGE_BASE_SHA-}" =~ ^[0-9a-f]{40}$ && "${TALOS_MERGE_TREE-}" =~ ^[0-9a-f]{40}$ ]]; }; then
    echo 'pipeline-vcs: merge-pr: invalid landing snapshot; nothing merged' >&2
    exit 5
  fi
fi

# draft-append <name> --body-file - (#1089): a long body goes to a file in
# parts, each small enough for one Bash command. Local only, so it runs here,
# before any provider read. The stages that use it hold no Write tool: the name
# is plain characters and no symlink is followed, so it can write nowhere else.
_vcs_draft_append() {
  local _da_name="${ARGS[0]-}" _da_top _da_dir _da_file _da_p _da_shown
  if [ "${#ARGS[@]}" -ne 3 ] || [ "${ARGS[1]}" != "--body-file" ] || [ "${ARGS[2]}" != "-" ]; then
    echo "pipeline-vcs: draft-append: Usage: draft-append <name> --body-file - (the text comes only from stdin)" >&2
    return 2
  fi
  # The letters are spelled out: an [a-z] range matches upper case in some locales.
  case "$_da_name" in
    '' | *[!abcdefghijklmnopqrstuvwxyz0123456789-]*)
      echo "pipeline-vcs: draft-append: <name> must be [a-z0-9-]+; nothing written" >&2
      return 1
      ;;
  esac
  if [ -t 0 ] || ! { : 3<&0; } 2>/dev/null; then
    echo "pipeline-vcs: draft-append --body-file -: stdin is closed or a terminal; pipe the text in (heredoc)" >&2
    return 1
  fi
  _da_top="$(git rev-parse --show-toplevel 2>/dev/null)" && [ -n "$_da_top" ] || _da_top="$(pwd -P)"
  _da_dir="$_da_top/.talos/drafts"
  _da_file="$_da_dir/$_da_name.md"
  for _da_p in "$_da_top/.talos" "$_da_dir" "$_da_file"; do
    if [ -L "$_da_p" ]; then
      echo "pipeline-vcs: draft-append: '$_da_p' is a symlink; nothing written" >&2
      return 1
    fi
  done
  if [ -e "$_da_file" ] && [ ! -f "$_da_file" ]; then
    echo "pipeline-vcs: draft-append: '$_da_file' is not a regular file; nothing written" >&2
    return 1
  fi
  _da_shown="$_da_file"
  [ "$_da_top" != "$(pwd -P)" ] || _da_shown=".talos/drafts/$_da_name.md"
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] append stdin to $_da_shown"
    return 0
  fi
  . "$SCRIPT_DIR/pipeline-paths.sh"
  _talos_ignore_in_tree "$_da_top"
  if ! { mkdir -p "$_da_dir" && cat >> "$_da_file"; }; then
    echo "pipeline-vcs: draft-append: could not write '$_da_file'" >&2
    return 1
  fi
  printf 'path=%s bytes=%s\n' "$_da_shown" "$(wc -c < "$_da_file" | tr -d ' ')"
}
if [ "$VERB" = "draft-append" ]; then
  _vcs_draft_append
  exit $?
fi

# ── Config ────────────────────────────────────────────────────────────────────
REPO="$(cfg vcs.repo)"
BASE_BRANCH="$(cfg base_branch)"
MERGE_METHOD="$(cfg merge.method)"
AZURE_ORG="$(cfg vcs.azure.org_url)"
AZURE_PROJECT="$(cfg vcs.azure.project)"
FILE_PATH="$(cfg vcs.file.source.path)"

# vcs.token_command (#1590): a short-lived token for this call. Set, GH_TOKEN,
# GITHUB_TOKEN and the vcs.token_env variable carry the command's (cached)
# token, so gh prefers it to its stored login; a command that fails stops the
# verb here, never falling back to that login. --dry-run makes no call.
# No provider write can precede this, so a guarded merge exits 5 (not merged).
if [ "$DRY_RUN" != "true" ] && [ -n "$(cfg vcs.token_command)" ] && ! { [ "$_HOST" != file ] && [ "$PROVIDER" = file ]; }; then
  if [ ! -f "$SCRIPT_DIR/pipeline-token.sh" ]; then
    echo "talos: pipeline-token.sh missing; reinstall Talos" >&2
    exit $((_MERGE_GUARD ? 5 : 1))
  fi
  . "$SCRIPT_DIR/pipeline-token.sh"
  if ! _talos_token_export; then
    echo "pipeline-vcs: $VERB: reason=token-command-failed (vcs.token_command failed or printed no token)" >&2
    exit $((_MERGE_GUARD ? 5 : 1))
  fi
fi

# _repo_from_remote: print owner/repo (gitlab: group[/sub]/project) parsed from
# the origin remote, exit 0; exit 1 when the remote is not a github.com or
# gitlab.com URL (an SSH alias host, a self-hosted instance, a port-and-path
# form that does not split). No API call (#1037).
_repo_from_remote() {
  local _u _h _p
  _u="$(git remote get-url origin 2>/dev/null)" || return 1
  if [[ "$_u" =~ ^[A-Za-z][A-Za-z0-9+.-]*://([^@/]*@)?(github\.com|gitlab\.com)(:[0-9]+)?/(.+)$ ]]; then
    _h="${BASH_REMATCH[2]}" _p="${BASH_REMATCH[4]}"
  elif [[ "$_u" =~ ^([^@/:]+@)?(github\.com|gitlab\.com):(.+)$ ]]; then
    _h="${BASH_REMATCH[2]}" _p="${BASH_REMATCH[3]}"
  else
    return 1
  fi
  _p="${_p%/}"
  _p="${_p%.git}"
  if [ "$_h" = "github.com" ]; then
    [[ "$_p" =~ ^[^/]+/[^/]+$ ]] || return 1
  else
    [[ "$_p" =~ ^[^/]+(/[^/]+)+$ ]] || return 1
  fi
  printf '%s\n' "$_p"
}

# Auto-detect repo for github/gitlab if not set: the origin remote first (no
# call), `gh api` only when the remote does not parse (#1037). github-api uses
# only the git remote (no gh call) to avoid CLI dependency. A repo resolved
# cleanly is exported as PIPELINE_REPO (the vcs.repo env layer), so every verb
# process this one starts inherits it and never looks it up again. Not inside a
# run (_CFG_MEMORY, pipeline-cfg-cache.sh): its binding covers PIPELINE_REPO, so
# a nested config read would refuse the derived value as a changed environment.
if [ -z "$REPO" ] && [ "$PROVIDER" != "file" ]; then
  if [ "$PROVIDER" = azure ]; then
    # Never substitute the gh CLI's selected repository for an Azure origin.
    _REPO_UNPARSED=1
    REPO="$(git remote get-url origin 2>/dev/null)" || REPO=""
    REPO="${REPO%/}"
    REPO="${REPO%.git}"
  elif [ "$PROVIDER" = "github-api" ]; then
    REPO="$(git remote get-url origin 2>/dev/null \
      | sed 's|.*github\.com[:/]||; s|\.git$||' || echo "")"
  else
    REPO="$(_repo_from_remote)" || REPO=""
    [ -n "$REPO" ] || REPO="$(gh api 'repos/{owner}/{repo}' --jq .full_name 2>/dev/null)" || REPO=""
    if [ -n "$REPO" ]; then
      [ -n "${_CFG_MEMORY:-}" ] || export PIPELINE_REPO="$REPO"
    else
      _REPO_UNPARSED=1   # the remote as it is (self-hosted, Azure): not worth exporting
      REPO="$(git remote get-url origin 2>/dev/null \
        | sed 's|.*github.com[:/]||; s|.*gitlab.com[:/]||; s|\.git$||' \
        || echo "")"
    fi
  fi
fi
# resolve-repo: print the repo the auto-detect settled on and nothing else, for a
# caller that starts many verb processes (the collect pass) to resolve it once and
# export it. Exit 1 when nothing resolved or only the unparsed remote was left.
if [ "$VERB" = "resolve-repo" ]; then
  { [ -n "$REPO" ] && [ -z "${_REPO_UNPARSED:-}" ]; } || exit 1
  printf '%s\n' "$REPO"
  exit 0
fi
# ADO wants the repository name alone: vcs.repo "project/name" (the shape the
# git remote gives) is reduced to its last path segment. Empty stays empty (#705).
AZURE_REPO="${REPO##*/}"
# HTTPS and scp-style SSH origins both carry escaped names. The CLI and
# linked PR comparisons need the literal name; config already supplies it.
if [ "$PROVIDER" = azure ] && [ -n "${_REPO_UNPARSED:-}" ] && [[ "$AZURE_REPO" = *%* ]]; then
  AZURE_REPO="$(python3 -I -c '
import sys, urllib.parse
name = urllib.parse.unquote(sys.argv[1], errors="strict")
if name in (".", "..") or any(c in "/\\" or ord(c) < 32 or ord(c) == 127 for c in name):
    sys.exit(1)
print(name)' "$AZURE_REPO" 2>/dev/null)" || {
    echo "pipeline-vcs: invalid Azure repository segment; set vcs.repo" >&2
    exit $((_MERGE_GUARD ? 5 : 1))
  }
fi

# ── Dry-run wrapper ───────────────────────────────────────────────────────────
_run() {
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] $*"
    return 0
  fi
  "$@"
}

# ── Draft PR helpers (#332) ───────────────────────────────────────────────────
# `pr-is-draft` and `pr-ci-runs` feed gates, so they fail closed: any fetch
# failure, bad id or unparseable response is exit 2 with nothing on stdout --
# never an empty result and never "ready".

# _vcs_draft_unsupported <verb> <provider> -> exit 2, nothing on stdout.
_vcs_draft_unsupported() {
  echo "pipeline-vcs: $1: not supported for provider $2 (exit 2, unverified)" >&2
  exit 2
}

# _vcs_pr_id_numeric <id> -> 0 only for a non-empty all-digit id.
_vcs_pr_id_numeric() {
  case "${1:-}" in
    ''|*[!0-9]*) return 1 ;;
  esac
  return 0
}

# _vcs_require_pr_id <verb> <id> -> exit 1 (usage error) unless numeric.
_vcs_require_pr_id() {
  _vcs_pr_id_numeric "$2" && return 0
  echo "pipeline-vcs: $1: PR id must be numeric (got '${2:-}')" >&2
  exit 1
}

# _vcs_shared_pr_state <n> [--labels] (#1681): `pr-state` for every provider, the
# PR's JSON on stdin. Prints open, closed or merged, then with --labels one label
# name a line. Exit 1, nothing printed, when either cannot be read.
_vcs_shared_pr_state() {
  python3 -I -c '
import json, sys
STATES = {"open": "open", "opened": "open", "active": "open", "closed": "closed",
          "abandoned": "closed", "merged": "merged", "completed": "merged"}
try:
    d = json.load(sys.stdin)
    out = ["merged" if d.get("merged_at") else STATES[d.get("state") or d.get("status")]]
    if sys.argv[1] == "--labels":
        out += [l["name"] if isinstance(l, dict) else l for l in d["labels"]]
    print("\n".join(out))
except Exception:
    sys.exit(1)
' "${2:-}" || { echo "pipeline-vcs: pr-state: PR #$1 has no readable state" >&2; exit 1; }
}

# _vcs_shared_pr_is_draft <n> <json-field> <dry-run-text> <fetch-fn>
# <fetch-fn> is called with <n> and prints the provider's PR JSON.
_vcs_shared_pr_is_draft() {
  local _n="${1:-}" _field="$2" _dry="$3" _fetch="$4" _raw _state
  if ! _vcs_pr_id_numeric "$_n"; then
    echo "pipeline-vcs: pr-is-draft: PR id must be numeric (got '$_n') -- unverified" >&2
    exit 2
  fi
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] $_dry"
    return 0
  fi
  _raw="$("$_fetch" "$_n")" || {
    echo "pipeline-vcs: pr-is-draft: could not fetch PR #$_n -- unverified" >&2
    exit 2
  }
  _state="$(printf '%s' "$_raw" | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    sys.exit(2)
v = d.get(sys.argv[1]) if isinstance(d, dict) else None
if v is True:
    print("draft")
elif v is False:
    print("ready")
else:
    sys.exit(2)
' "$_field")" || {
    echo "pipeline-vcs: pr-is-draft: PR #$_n response has no boolean '$_field' -- unverified" >&2
    exit 2
  }
  printf '%s\n' "$_state"
  [ "$_state" = "draft" ] && exit 0
  exit 1
}

# ── Shared: evaluate a set of required checks against their current status ────
# (#205 review follow-up) Every provider's `pr-checks-required` normalizes its
# check data down to "<name><TAB>status" lines
# (status is one of pass|fail|pending) and feeds them here on stdin, so the
# pass/fail/pending decision -- and the "empty required_checks never passes
# vacuously" rule from #195 -- lives in exactly one place.
#
# Usage: printf '<name>\t<status>\n...' | _eval_required_checks "<required checks, newline-separated>"
# Exit codes:
#   0 -- every required check reports pass on the current head
#   1 -- merge.required_checks is empty (never a vacuous pass), OR at least one
#       required check has explicitly failed
#   2 -- no required check has failed, but at least one is pending or missing
#       from the status data (still worth polling again)
# Prints a one-line summary to stderr either way.
_eval_required_checks() {
  local _required="$1"
  python3 -I -c "
import sys

required = [l.strip() for l in sys.argv[1].splitlines() if l.strip()]
if not required:
    print('pr-checks-required: merge.required_checks is empty -- refusing to '
          'vacuously pass (see #195)', file=sys.stderr)
    sys.exit(1)

status = {}
for line in sys.stdin:
    parts = line.rstrip('\n').split('\t')
    if len(parts) >= 2 and parts[0]:
        status[parts[0]] = parts[1]

failed  = [n for n in required if status.get(n) == 'fail']
pending = [n for n in required if status.get(n) != 'pass' and n not in failed]
passed  = [n for n in required if status.get(n) == 'pass']

if failed:
    print('pr-checks-required: failed: ' + ', '.join(failed), file=sys.stderr)
    sys.exit(1)
if pending:
    print('pr-checks-required: pending or missing: ' + ', '.join(pending), file=sys.stderr)
    sys.exit(2)
print('pr-checks-required: all required checks passed: ' + ', '.join(passed), file=sys.stderr)
sys.exit(0)
" "$_required"
}

# _vcs_absent_checks <required names>: the ones with no `<name> TAB ...` row on
# stdin, joined with `, `. Read _vcs_say_missing before calling one missing.
_vcs_absent_checks() {
  local _rows _name _out=""
  _rows="$(cut -f1)"
  while IFS= read -r _name; do
    [ -n "$_name" ] || continue
    grep -qxF -- "$_name" <<<"$_rows" || _out="${_out:+$_out, }$_name"
  done <<<"$1"
  printf '%s' "$_out"
}

# _vcs_say_missing <sha> <names> (#1689): the last stderr line of a
# pr-checks-required that exits 2: these required checks have no run at all on
# commit <sha>, the one the checks were read for, and nothing under way can still
# start one. A caller prints it only when whole answers prove both; without the
# line, and without a full sha, a check is pending, never missing.
_vcs_say_missing() {
  case "${#1}:$1" in *:*[!0123456789abcdef]*) return 0 ;; 40:* | 64:*) ;; *) return 0 ;; esac
  [ -z "$2" ] || echo "pr-checks-required: missing: head=$1 $2" >&2
}

# ── Shared: ref-checks-required (#928) ───────────────────────────────────────
# A ref is a sha when it is 40 lowercase hex characters, else a branch name. The
# character lists are spelled out: a range such as a-z follows the locale's
# collation in bash 3.2.
_VCS_REF_CHARS='0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ._/-'
_vcs_ref_valid() {
  case "$1" in
    '' | -* | *..* | *[!$_VCS_REF_CHARS]*) return 1 ;;
  esac
}
_vcs_ref_is_sha() {
  [ "${#1}" -eq 40 ] || return 1
  case "$1" in *[!0123456789abcdef]*) return 1 ;; esac
}
# _vcs_ref_fail <reason>: the verb could not judge. One line, nothing on stdout,
# exit 3 (never 1: the queue reads 1 as a red batch).
_vcs_ref_fail() {
  echo "pipeline-vcs: ref-checks-required: $1" >&2
  exit 3
}
# _vcs_ref_checks_judge <required> <table>: <table> is the resolved sha's checks
# in the pr-checks shape (name TAB pass|fail|pending|skipping|cancel TAB elapsed
# TAB url). Prints the rows of required checks (exact names) and judges them as
# pr-checks-required does (cancel is a fail, skipping is pending): 0, 1 or 2,
# returned as _VCS_REF_JUDGED + that verdict. Only this offset tells the dispatch
# a verdict from a provider that could not start (exit 1, no judgement).
_VCS_REF_JUDGED=10
_vcs_ref_checks_judge() {
  local _rows _rc
  _rows="$(printf '%s\n' "$2" | python3 -I -c '
import sys
required = {l.strip() for l in sys.argv[1].splitlines() if l.strip()}
for line in sys.stdin:
    line = line.rstrip("\n")
    if line.split("\t", 1)[0] in required:
        print(line)
' "$1")" || _vcs_ref_fail "could not filter the checks"
  [ -z "$_rows" ] || printf '%s\n' "$_rows"
  printf '%s\n' "$_rows" | awk -F'\t' 'NF >= 2 { s = ($2 == "pass") ? "pass" : (($2 == "pending" || $2 == "skipping") ? "pending" : "fail"); print $1 "\t" s }' \
    | _eval_required_checks "$1"
  _rc=$?
  case "$_rc" in 0 | 1 | 2) return $((_VCS_REF_JUDGED + _rc)) ;; esac
  _vcs_ref_fail "could not judge the checks (exit $_rc)"
}

# ── Retry-with-backoff (#173) ─────────────────────────────────────────────────
# Single point of truth for retry/backoff — the only place this logic lives.
# Every network-facing verb in every adapter routes through it:
#   - _gitlab:     the `glab` shadow function defined at the top of _gitlab()
#   - _azure:      the `az`   shadow function defined at the top of _azure()
#   - _github:     _gh_try, _gh_req, _gh_diff and _gh_pages, via the
#                  _gh_once single-attempt helper (gh and curl alike)
# _file has no network calls and is deliberately not wired up.
#
# Usage: _with_retry <verb-label> <cmd...>
#   Runs <cmd...> once, with its stdout and stderr fully captured (never
#   streamed live) — a retried attempt's output is entirely suppressed, only
#   the final attempt (the one that succeeds, exhausts retries, or fails
#   non-retryably) ever reaches the real stdout/stderr.
#
#   Retryability is decided by one generic check: was $_WR_RETRYABLE set by
#   the attempt, or does the captured stderr match $_RETRY_STDERR_PATTERN?
#     - curl-based *_once helpers (which already parse the real HTTP status
#       code) set $_WR_RETRYABLE=1 themselves whenever that status is 429, or
#       403 with a secondary-rate-limit/abuse-detection body — retryability
#       for these is decided from the status, never by pattern-matching the
#       printed message text.
#     - gh/glab/az shadow functions have no status code to inspect (an
#       external CLI's stderr is all there is), so they fall back to
#       $_RETRY_STDERR_PATTERN — anchored phrases only (e.g. "HTTP 429",
#       "API rate limit exceeded", "secondary rate limit", "abuse detection",
#       "rate limited"), deliberately excluding a bare "429" so an unrelated
#       error that happens to mention an issue/PR number 429 is never
#       misclassified as a rate limit (#194 review).
#   Any other non-zero exit is treated as non-retryable and returned
#   immediately with its real exit code, output, and no delay (401/404/422/etc).
#
#   A retryable attempt may set global $_WR_RETRY_AFTER (seconds) before
#   returning non-zero, to honour a Retry-After/rate-limit hint; otherwise
#   backoff is exponential: 2s, 4s, 8s, ... Both are capped at 60s — an
#   untrusted Retry-After header can never force an arbitrarily long sleep
#   (#194 security). Every sleep is scaled by $TALOS_RETRY_SLEEP_SCALE
#   (default 1; tests set 0 for instant runs) — the scale accepts decimals
#   (e.g. 0.1), computed via awk since bash arithmetic is integer-only; a
#   non-numeric scale is rejected with a warning and the default is used.
#   Total attempts = limits.max_retries (default 5, must be a non-negative
#   integer or the default is used) plus the original try, i.e. up to 6
#   tries by default. --dry-run never reaches this helper: every verb
#   returns before its first network call when $DRY_RUN = true.
_RETRY_STDERR_PATTERN='HTTP 429|API rate limit exceeded|secondary rate limit|abuse detection|rate limited|too many requests'

# A rate limit that will not lift soon is a wait for the caller, not a failure
# (#1004). A GitHub answer that is a rate limit by the real signs (HTTP 403 or 429
# with x-ratelimit-remaining: 0, `API rate limit exceeded`, `secondary rate limit`
# or a Retry-After) sets _WR_RL_SPEC=1 and, when the answer says when, _WR_RL_EPOCH
# (the epoch the limit lifts). A limit that lifts within the 60 s retry cap is
# retried here as before. One that does not, or one still on after the retries,
# is recorded in <config cache dir>/rate-limited (the later epoch wins) and the
# verb ends `rate-limited reset=<epoch>` on stderr with exit 7, whatever it would
# have exited with, by _vcs_rl_exit_hook (a verb that carried on past the failed
# read, and exited 0, is not turned into a failure). A bare 429, with none of the
# signs above, keeps the retry-and-fail-with-1 behaviour. Poll loops read the
# record themselves (_vcs_rl_take): they wait for the reset instead of failing.
_VCS_RL_CODE=7
_WR_RL_SPEC=""
_WR_RL_EPOCH=""
_vcs_rl_file() { [ -n "${_CFG_CACHE_DIR:-}" ] && [ -d "$_CFG_CACHE_DIR" ] && printf '%s/rate-limited' "$_CFG_CACHE_DIR"; }
# _vcs_rl_core_reset -- the epoch the core quota resets at, from /rate_limit (it
# costs no quota), when the quota is spent; nothing otherwise.
_vcs_rl_core_reset() {
  local _rc_hdr _rc_raw
  [ -n "${_GH_XPORT:-}" ] || return 0
  _rc_hdr="$(mktemp)" || return 0
  _rc_raw="$(_gh_http GET rate_limit "$_GH_JSON" "$_rc_hdr" 2>/dev/null)" || _rc_raw=""
  rm -f "$_rc_hdr"
  printf '%s' "${_rc_raw%$'\n'*}" | python3 -I -c '
import json, sys
try:
    c = json.load(sys.stdin)["resources"]["core"]
    print(c["reset"] if c.get("remaining") == 0 and isinstance(c["reset"], int) else "")
except Exception:
    print("")' 2>/dev/null
}
# _vcs_rl_record [<epoch>] -- note a rate limit given up on. Without an epoch (the
# answer did not say when) the core quota's reset, else a minute from now.
_vcs_rl_record() {
  local _rr_f _rr_e="${1:-}" _rr_old
  _rr_f="$(_vcs_rl_file)" || return 0
  [ -n "$_rr_e" ] || _rr_e="$(_vcs_rl_core_reset)"
  case "$_rr_e" in ''|*[!0-9]*) _rr_e=$(( $(date +%s) + 60 )) ;; esac
  _rr_old="$(cat "$_rr_f" 2>/dev/null)"
  case "$_rr_old" in ''|*[!0-9]*) _rr_old=0 ;; esac
  [ "$_rr_e" -gt "$_rr_old" ] && printf '%s\n' "$_rr_e" > "$_rr_f"
  return 0
}
# _vcs_rl_peek -- print the recorded reset epoch; non-zero, nothing printed, when none.
_vcs_rl_peek() {
  local _rt_f _rt_e
  _rt_f="$(_vcs_rl_file)" || return 1
  _rt_e="$(cat "$_rt_f" 2>/dev/null)"
  case "$_rt_e" in ''|*[!0-9]*) return 1 ;; esac
  printf '%s' "$_rt_e"
}
# _vcs_rl_clear -- forget the record (a poll loop that has waited for it).
_vcs_rl_clear() {
  local _rc_f
  _rc_f="$(_vcs_rl_file)" || return 0
  : > "$_rc_f"
}
_vcs_rl_exit_hook() {
  local _rh_f _rh_e
  [ "${_TALOS_EXIT_STATUS:-0}" -ne 0 ] || return 0
  _rh_f="$(_vcs_rl_file)" || return 0
  _rh_e="$(cat "$_rh_f" 2>/dev/null)"
  case "$_rh_e" in ''|*[!0-9]*) return 0 ;; esac
  printf 'rate-limited reset=%s\n' "$_rh_e" >&2
  _TALOS_EXIT_OVERRIDE="$_VCS_RL_CODE"
}
# First in the list: the hook that removes the cache dir runs after it.
_TALOS_EXIT_HOOKS=('_vcs_rl_exit_hook' ${_TALOS_EXIT_HOOKS[@]+"${_TALOS_EXIT_HOOKS[@]}"})

_with_retry() {
  local _wr_verb="$1"; shift
  local _wr_max _wr_scale _wr_attempt=0 _wr_wait _wr_out _wr_err _wr_rc _wr_err_text
  _wr_max="$(cfg limits.max_retries)"
  # A delayed retry would replay the write without repeating the guard.
  [ -z "${_MERGE_GUARD:-}" ] || _wr_max=0
  case "$_wr_max" in
    ''|*[!0-9]*)
      printf 'pipeline-vcs: limits.max_retries must be a non-negative integer, got %s; using default 5\n' \
        "$_wr_max" >&2
      _wr_max=5
      ;;
  esac
  _wr_scale="${TALOS_RETRY_SLEEP_SCALE:-1}"
  if ! grep -qE '^[0-9]+(\.[0-9]+)?$' <<<"$_wr_scale"; then
    printf 'pipeline-vcs: TALOS_RETRY_SLEEP_SCALE must be a non-negative number, got %s; using default 1\n' \
      "$_wr_scale" >&2
    _wr_scale=1
  fi
  while :; do
    _WR_RETRY_AFTER=""
    _WR_RETRYABLE=""
    _WR_RL_SPEC=""
    _WR_RL_EPOCH=""
    _wr_out="$(mktemp)"
    _wr_err="$(mktemp)"
    "$@" >"$_wr_out" 2>"$_wr_err"
    _wr_rc=$?
    _wr_err_text="$(cat "$_wr_err")"

    if [ "$_wr_rc" -eq 0 ]; then
      cat "$_wr_out"
      [ -n "$_wr_err_text" ] && printf '%s\n' "$_wr_err_text" >&2
      rm -f "$_wr_out" "$_wr_err"
      return 0
    fi

    if [ -n "$_WR_RETRYABLE" ] || grep -qiE "$_RETRY_STDERR_PATTERN" <<<"$_wr_err_text"; then
      rm -f "$_wr_out" "$_wr_err"
      # #1004: a limit that lifts later than the retry cap is not waited out here.
      if [ "$_WR_RL_SPEC" = 1 ] && [ -n "$_WR_RL_EPOCH" ] && [ "$_WR_RL_EPOCH" -gt $(( $(date +%s) + 60 )) ]; then
        printf '%s\n' "$_wr_err_text" >&2
        printf 'pipeline-vcs: %s: rate-limited until %s; not retrying here\n' "$_wr_verb" "$_WR_RL_EPOCH" >&2
        _vcs_rl_record "$_WR_RL_EPOCH"
        return 1
      fi
      _wr_attempt=$((_wr_attempt + 1))
      if [ "$_wr_attempt" -gt "$_wr_max" ]; then
        printf 'pipeline-vcs: %s: rate-limited; exhausted %s retries; last error: %s\n' \
          "$_wr_verb" "$_wr_max" "$_wr_err_text" >&2
        [ "$_WR_RL_SPEC" != 1 ] || _vcs_rl_record "$_WR_RL_EPOCH"
        return 1
      fi
      if [ -n "${_WR_RETRY_AFTER:-}" ] && [ "$_WR_RETRY_AFTER" -gt 0 ] 2>/dev/null; then
        _wr_wait="$_WR_RETRY_AFTER"
      elif [ "$_WR_RL_SPEC" = 1 ] && [ -n "$_WR_RL_EPOCH" ] && [ "$_WR_RL_EPOCH" -gt "$(date +%s)" ]; then
        _wr_wait=$(( _WR_RL_EPOCH - $(date +%s) ))
      else
        _wr_wait=$(( 2 ** _wr_attempt ))
      fi
      [ "$_wr_wait" -gt 60 ] && _wr_wait=60
      printf 'pipeline-vcs: %s: rate-limited, retry %s/%s in %ss\n' \
        "$_wr_verb" "$_wr_attempt" "$_wr_max" "$_wr_wait" >&2
      sleep "$(awk -v w="$_wr_wait" -v s="$_wr_scale" 'BEGIN { printf "%.4f", w * s }')"
      continue
    fi

    cat "$_wr_out"
    [ -n "$_wr_err_text" ] && printf '%s\n' "$_wr_err_text" >&2
    rm -f "$_wr_out" "$_wr_err"
    return "$_wr_rc"
  done
}

# ── Flag-value guard (#455) ──────────────────────────────────────────────────
# A value flag given as the LAST argument used to die on an unbound `$2` (a bash
# error, exit 1). `_vcs_flag_needs_value <flag> <usage>` is exit 2 with a usage
# line instead, as the other verbs' argument checks answer.
_vcs_flag_needs_value() {
  echo "pipeline-vcs: ${VERB:-${_VERB:-?}}: $1 needs a value; Usage: $2" >&2
  exit 2
}

# ── Label arg parser (shared by label-issue / label-pr) ──────────────────────
# Parses [--add <label>]... [--remove <label>]... from $@
# Outputs: ADD_LABELS (space-separated), REMOVE_LABELS (space-separated), and
# the same labels as the arrays ADD_LABEL_ARR / REMOVE_LABEL_ARR, one element per
# label, so a label with a space or a quote survives (the github arm builds its
# argv from these, never an eval'd string). --add / --remove with no value: exit 2.
_parse_label_args() {
  ADD_LABELS=""
  REMOVE_LABELS=""
  ADD_LABEL_ARR=()
  REMOVE_LABEL_ARR=()
  local _pl_usage="${VERB:-${_VERB:-label-issue}} <n> [--add <label>]... [--remove <label>]..."
  while [ $# -gt 0 ]; do
    case "$1" in
      --add|--remove)
        [ $# -ge 2 ] || _vcs_flag_needs_value "$1" "$_pl_usage"
        if [ "$1" = "--add" ]; then
          ADD_LABELS="$ADD_LABELS $2"; ADD_LABEL_ARR+=("$2")
        else
          REMOVE_LABELS="$REMOVE_LABELS $2"; REMOVE_LABEL_ARR+=("$2")
        fi
        shift 2 ;;
      *) ADD_LABELS="$ADD_LABELS $1"; ADD_LABEL_ARR+=("$1"); shift ;;
    esac
  done
  ADD_LABELS="${ADD_LABELS# }"
  REMOVE_LABELS="${REMOVE_LABELS# }"
}

# ── Epic acceptance-checkbox scan (shared by check-epic-acceptance, #168) ────
# Reads an issue body on stdin and looks for GitHub checklist lines of the
# form "- [ ] text" (an unticked box; "- [x]"/"- [X]" are ticked and ignored).
# Exits 0 and prints nothing when zero unticked boxes remain — this includes
# bodies with NO checkboxes at all, since the gate only fires on checkboxes
# that exist (option 2 in issue #168). Exits 1 and prints each unticked box's
# text, one per line, when any remain.
_epic_acceptance_scan() {
  python3 -I -c "
import re, sys
body = sys.stdin.read()
unticked = [m.group(1).strip() for m in re.finditer(r'^\s*-\s*\[\s\]\s*(.*)\$', body, re.MULTILINE)]
if unticked:
    for item in unticked:
        print(item)
    sys.exit(1)
sys.exit(0)
"
}

# ── Spec-present scan (shared by has-spec, #199) ──────────────────────────────
# Reads a view-issue-shaped JSON document ({title, body, labels, comments}) on
# stdin. Exits 0 (issue body already IS a usable spec — PM can be skipped)
# when either:
#   - the issue carries the `spec:ready` label, or
#   - the body has a heading matching "acceptance criteria" (case-insensitive,
#     `#`-prefixed e.g. "## Acceptance criteria" or bold e.g.
#     "**Acceptance criteria**", optional trailing colon) followed — before
#     the next `#`-heading, if any — by at least one `- [ ]` / `- [x]` item.
# Exits 1 (PM should still run) otherwise. Prints nothing either way.
_has_spec_scan() {
  python3 -I -c "
import json, re, sys

d = json.load(sys.stdin)
body = d.get('body') or ''
labels = [l.get('name', '') for l in (d.get('labels') or [])]
if 'spec:ready' in labels:
    sys.exit(0)

def is_heading(line):
    s = line.strip()
    if s.startswith('#'):
        s = s.lstrip('#').strip()
    elif s.startswith('**') and s.endswith('**') and len(s) > 4:
        s = s[2:-2].strip()
    else:
        return False
    return s.rstrip(':').strip().lower() == 'acceptance criteria'

lines = body.splitlines()
heading_idx = next((i for i, l in enumerate(lines) if is_heading(l)), None)
if heading_idx is None:
    sys.exit(1)

checkbox_re = re.compile(r'^\s*-\s*\[[ xX]\]\s*\S')
for line in lines[heading_idx + 1:]:
    if line.strip().startswith('#'):
        break
    if checkbox_re.match(line):
        sys.exit(0)
sys.exit(1)
"
}

# ── JSON array length (shared by list-issues/list-prs cap-warning checks) ────
# Reads a JSON document on stdin; prints its element count if it parses as a
# JSON array, else 0. Never fails the caller — malformed/non-JSON input
# degrades to "0" (no cap warning fires), which is the safe default for
# providers whose list output isn't guaranteed to be JSON (#171).
_json_array_count() {
  python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
    print(len(d) if isinstance(d, list) else 0)
except Exception:
    print(0)
"
}

# ── Azure GitHub-shaped keys (#683) ────────────────────────────────────────────
# `_azure_normalise <issues|issue|prs>` reads the raw `az` JSON on stdin and
# prints it with the keys pipeline-next.py reads added next to the raw ones
# (the raw keys stay, existing azure callers read them): number, title, state,
# body and labels[{name}] (from the ';'-separated System.Tags) for work items;
# number, headRefName, baseRefName ('refs/heads/' stripped), isDraft and
# isCrossRepository for PRs. Input that is not the expected JSON passes
# through unchanged.
_azure_normalise() {
  python3 -I -c "
import json, sys

raw = sys.stdin.read()
kind = sys.argv[1]

def item(w):
    if not isinstance(w, dict):
        return w
    f = w.get('fields') or {}
    tags = [t.strip() for t in (f.get('System.Tags') or '').split(';')]
    w['number'] = w.get('id')
    w['title'] = f.get('System.Title')
    w['state'] = f.get('System.State')
    w['body'] = f.get('System.Description') or ''
    w['labels'] = [{'name': t} for t in tags if t]
    by = f.get('System.CreatedBy')
    w['author'] = {'login': (by.get('uniqueName') or '') if isinstance(by, dict) else (by or '')}
    return w

def branch(ref):
    ref = ref or ''
    return ref[len('refs/heads/'):] if ref.startswith('refs/heads/') else ref

def pr(p):
    if not isinstance(p, dict):
        return p
    p['number'] = p.get('pullRequestId')
    p['headRefName'] = branch(p.get('sourceRefName'))
    p['baseRefName'] = branch(p.get('targetRefName'))
    p['isDraft'] = bool(p.get('isDraft'))
    p['isCrossRepository'] = bool(p.get('forkSource'))
    return p

try:
    d = json.loads(raw)
    if kind == 'issue':
        d = item(d)
    elif isinstance(d, list):
        d = [item(x) if kind == 'issues' else pr(x) for x in d]
except Exception:
    sys.stdout.write(raw)
    sys.exit(0)
print(json.dumps(d))
" "$1"
}

# _azure_body_text: the list-issues array, or the one view-issue object, on
# stdin with each `body` (ADO's HTML description, cut to _VCS_AZURE_SCAN_CAP)
# turned into text lines. Input that is not JSON passes through unchanged.
_azure_body_text() {
  python3 -I -c '
import html, json, re, sys
raw = sys.stdin.read()
cap = int(sys.argv[1])
try:
    d = json.loads(raw)
except ValueError:
    sys.stdout.write(raw)
    sys.exit(0)
block = r"(?:p|div|li|ul|ol|h[1-6]|tr|blockquote|pre)"
for i in d if isinstance(d, list) else [d]:
    if isinstance(i, dict) and isinstance(i.get("body"), str):
        t = re.sub(r"<br(?=[\s/>])[^<>]*>|</" + block + ">", "\n", i["body"][:cap], flags=re.I)
        t = re.sub("<" + block + r"(?=[\s/>])[^<>]*>", "\x00", t, flags=re.I)
        t = re.sub(r"<[^<>]*>", "", t)
        # An opening block tag (\x00) breaks the line only if nothing has yet.
        t = re.sub("\x00+", "\n", re.sub("(^|\n)\x00+", r"\1", t))
        i["body"] = html.unescape(t)
print(json.dumps(d))
' "${_VCS_AZURE_SCAN_CAP:-65536}"
}

# _json_array_len: like _json_array_count, but exits non-zero when stdin is
# not a JSON array -- for callers where "unreadable" must not read as empty
# (#319).
_json_array_len() {
  python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    d = None
if not isinstance(d, list):
    sys.exit("pipeline-vcs: expected a JSON array")
print(len(d))
'
}

# ── Scoreboard reads (#800): list-default-commits and list-regresses ──────────
# Pages a read follows before it is a failed one: a capped list is never
# printed as if it were whole.
_VCS_READ_MAX_PAGES=20

# _vcs_read_since <verb> [--since YYYY-MM-DD] -- prints the date ('' when absent),
# non-zero with one usage line on anything else.
_vcs_read_since() {
  local _rs_verb="$1"; shift
  case "$#:${1:-}" in
    0:) return 0 ;;
    2:--since)
      if python3 -I -c 'import datetime, re, sys; assert re.fullmatch(r"\d{4}-\d{2}-\d{2}", sys.argv[1]); datetime.date.fromisoformat(sys.argv[1])' "$2" 2>/dev/null; then
        printf '%s' "$2"
        return 0
      fi ;;
  esac
  echo "pipeline-vcs: $_rs_verb: usage: $_rs_verb [--since YYYY-MM-DD]" >&2
  return 1
}

# _vcs_commits_shape <github|gitlab|azure> -- a provider's raw commit array (azure:
# its {"value": [...]} page) on stdin; prints [{sha, subject, date}], subject the
# first line of the message. Non-zero, nothing on stdout, on any other shape.
_vcs_commits_shape() {
  python3 -I -c '
import json, sys

provider = sys.argv[1]
try:
    raw = json.load(sys.stdin)
    if provider == "azure":
        raw = raw["value"]
    if not isinstance(raw, list):
        raise ValueError("not an array")
    out = []
    for c in raw:
        if provider == "github":
            msg, date = c["commit"]["message"], c["commit"]["committer"]["date"]
            sha = c["sha"]
        elif provider == "gitlab":
            msg, date, sha = c.get("message") or c["title"], c["committed_date"], c["id"]
        else:
            msg, date, sha = c["comment"], c["committer"]["date"], c["commitId"]
        lines = (msg or "").splitlines()
        out.append({"sha": sha, "subject": lines[0] if lines else "", "date": date})
except (ValueError, KeyError, TypeError, AttributeError):
    print("pipeline-vcs: list-default-commits: unreadable commit list", file=sys.stderr)
    sys.exit(1)
print(json.dumps(out))
' "$1"
}

# _vcs_merged_prs_shape <github|gitlab|azure> <since> <repo> -- a provider's raw list
# of PRs (azure: the merged `repos pr list` array) on stdin; prints [{number, issue,
# title, mergedAt}], newest merge first (#889). Only a merged PR (github: merged_at
# set; gitlab: state merged; azure: status completed) whose merge is on or after
# <since> (YYYY-MM-DD, '' for any) is kept. `issue` is the issue the PR closes, null
# when unknown, by the rule `find-pr <n> merged` uses: the branch `issue-<n>`, else a
# closing keyword before a reference to <repo>'s #<n> (bare #<n> always). Non-zero,
# nothing on stdout, on any other shape.
_vcs_merged_prs_shape() {
  python3 -I -c '
import datetime, json, re, sys

provider, since, repo = sys.argv[1:4]
try:
    raw = json.load(sys.stdin)
    if not isinstance(raw, list):
        raise ValueError("not an array")
    refs = [r"(?<![\w/])#(\d+)(?!\d)"]
    if re.fullmatch(r"[\w.-]+(?:/[\w.-]+)+", repo):
        r = re.escape(repo)
        refs += [r"(?<!\d)GH-(\d+)(?!\d)", r"(?<![\w/])" + r + r"#(\d+)(?!\d)",
                 r"https?://[^/\s]+/" + r + r"(?:/-)?/issues/(\d+)(?!\d)"]
    words = r"close[sd]?|fix(?:e[sd])?|resolve[sd]?" + (r"|implement(?:s|ed|ing)?" if provider == "gitlab" else "")
    closing = re.compile(r"(?<![\w-])(?:" + words + r")\s*:?\s*(?:" + "|".join(refs) + ")", re.I)

    def when(ts):
        d = datetime.datetime.fromisoformat(ts.replace("Z", "+00:00"))
        return d if d.tzinfo else d.replace(tzinfo=datetime.timezone.utc)

    floor = when(since + "T00:00:00Z") if since else None
    rows = []
    for p in raw:
        if provider == "github":
            num, title, body, head, at, ok = p["number"], p["title"], p.get("body"), (p.get("head") or {}).get("ref"), p.get("merged_at"), True
        elif provider == "gitlab":
            num, title, body, head, at = p["iid"], p["title"], p.get("description"), p.get("source_branch"), p.get("merged_at")
            ok = p.get("state") == "merged"
        else:
            num, title, body, head, at = p["pullRequestId"], p["title"], p.get("description"), (p.get("sourceRefName") or "").replace("refs/heads/", "", 1), p.get("closureDate")
            ok = p.get("status") == "completed"
        if not ok or not at:
            continue
        stamp = when(at)
        if floor and stamp < floor:
            continue
        m = re.search(r"(?:^|/)issue-(\d+)(?:-|$)", head or "")
        issue = int(m.group(1)) if m else None
        if issue is None:
            c = closing.search(((title or "") + " " + (body or ""))[:65536])
            if c:
                issue = int(next(g for g in c.groups() if g))
        rows.append((stamp, {"number": num, "issue": issue, "title": title or "", "mergedAt": at}))
except (ValueError, KeyError, TypeError, AttributeError):
    print("pipeline-vcs: list-merged-prs: unreadable PR list", file=sys.stderr)
    sys.exit(1)
rows.sort(key=lambda r: r[0], reverse=True)
print(json.dumps([r[1] for r in rows]))
' "$1" "$2" "$3"
}

# _vcs_regresses_items <github|gitlab|azure> [issue|pr] -- a provider's raw list of
# issues and PRs on stdin (azure: work items for `issue`, PRs for `pr`); prints
# [{number, kind, date, body}]. Azure work items store HTML, so their Description
# is turned back into the lines the author wrote (<strong> as **, blocks and <br>
# as line breaks). Non-zero, nothing on stdout, on any other shape.
_vcs_regresses_items() {
  python3 -I -c '
import html, json, re, sys

provider, kind = sys.argv[1], sys.argv[2]

def md(h):
    h = re.sub(r"(?is)<\s*(strong|b)\s*>(.*?)<\s*/\s*\1\s*>", r"**\2**", h)
    h = re.sub(r"(?i)<\s*(br|/p|/div|/li|/h[1-6]|/tr|/pre|/blockquote)\s*/?\s*>", "\n", h)
    h = re.sub(r"(?i)<\s*(p|div|li|h[1-6]|pre|blockquote)(\s[^<>]*)?>", "\n", h)
    return html.unescape(re.sub(r"<[^<>]*>", "", h))

try:
    raw = json.load(sys.stdin)
    if not isinstance(raw, list):
        raise ValueError("not an array")
    out = []
    for i in raw:
        if provider == "github":
            item = (i["number"], "pr" if "pull_request" in i else "issue", i["created_at"], i.get("body"))
        elif provider == "gitlab":
            item = (i["iid"], kind, i["created_at"], i.get("description"))
        elif kind == "issue":
            f = i["fields"]
            item = (i["id"], kind, f["System.CreatedDate"], md(f.get("System.Description") or ""))
        else:
            item = (i["pullRequestId"], kind, i["creationDate"], i.get("description"))
        out.append(dict(zip(("number", "kind", "date", "body"), item)))
except (ValueError, KeyError, TypeError, AttributeError):
    print("pipeline-vcs: list-regresses: unreadable issue or PR list", file=sys.stderr)
    sys.exit(1)
print(json.dumps(out))
' "$1" "${2:-}"
}

# _vcs_regresses_shape [<since YYYY-MM-DD>] -- one or more [{number, kind, date, body}]
# arrays back to back on stdin; prints [{number, kind, date, regresses}], one entry per
# `**Regresses:** #<n>` line (at the start of the line, whitespace, digits; case-sensitive,
# the rest of the line ignored) of items created on or after <since>. No body is printed.
_vcs_regresses_shape() {
  python3 -I -c '
import json, re, sys

since = sys.argv[1]
line_re = re.compile(r"\*\*Regresses:\*\*\s+#(\d+)")
data, dec, idx, out = sys.stdin.read(), json.JSONDecoder(), 0, []
try:
    while True:
        while idx < len(data) and data[idx].isspace():
            idx += 1
        if idx >= len(data):
            break
        items, idx = dec.raw_decode(data, idx)
        for i in items:
            if since and (i["date"] or "")[:10] < since:
                continue
            for line in (i["body"] or "").splitlines():
                m = line_re.match(line)
                if m:
                    out.append({"number": i["number"], "kind": i["kind"], "date": i["date"],
                                "regresses": int(m.group(1))})
except (ValueError, KeyError, TypeError, AttributeError):
    print("pipeline-vcs: list-regresses: unreadable issue or PR list", file=sys.stderr)
    sys.exit(1)
print(json.dumps(out))
' "${1:-}"
}

# ── Cap-reached warning (shared by every provider that still caps list-issues
# /list-prs instead of paginating: gitlab, azure — github/github-api now
# paginate those fully; github's find-pr still caps at --limit, #302) ────────
# Usage: _list_cap_warn <verb> <cap> <count> <reason> <noun>
# Prints a loud stderr warning naming the exact cap when <count> == <cap>,
# since landing exactly on a request cap means more items may exist beyond
# what was fetched — truncation must never be silent (#171).
_list_cap_warn() {
  local _lcw_verb="$1" _lcw_cap="$2" _lcw_count="$3" _lcw_reason="$4" _lcw_noun="$5"
  if [ "$_lcw_count" = "$_lcw_cap" ]; then
    printf 'pipeline-vcs: %s: WARNING result capped at %s (%s) -- some %s may be missing\n' \
      "$_lcw_verb" "$_lcw_cap" "$_lcw_reason" "$_lcw_noun" >&2
  fi
}

# ── multi-page merge for the gitlab and azure adapters ───────────────────────
# `glab api --paginate` (and `az rest` page by page) writes every page as a
# separate JSON array or object, back-to-back with no separator, not merged
# into one array. Reads that raw concatenated stdout on stdin and prints a
# single flattened JSON array containing every item from every page, in order.
_vcs_paginate_merge() {
  python3 -I -c "
import json, sys
data = sys.stdin.read()
dec = json.JSONDecoder()
idx, n, items = 0, len(data), []
while idx < n:
    while idx < n and data[idx].isspace():
        idx += 1
    if idx >= n:
        break
    obj, idx = dec.raw_decode(data, idx)
    items.extend(obj) if isinstance(obj, list) else items.append(obj)
print(json.dumps(items))
"
}

# ── REST comment normaliser (shared by read-comments, github and github-api,
# #177 slice 5) ───────────────────────────────────────────────────────────
# stdin: a raw REST comments array (GitHub's "user" field per comment).
# Prints {"comments": [...]}, each comment's author normalised to
# {"login": ...} (accepting either 'user' -- the REST shape -- or 'author'
# -- gh's own GraphQL shape -- so this also tolerates being handed an
# already-normalised list) and createdAt copied from created_at/createdAt.
# Both adapters hand-duplicated this exact python block in their own
# read-comments arm before this slice; extracted here so it is defined once.
_vcs_shared_normalize_comments() {
  python3 -I -c "
import json, sys

def _login(c):
    # REST payloads carry 'user'; some fixtures/older shapes carry 'author'
    # directly (gh's own --json comments GraphQL shape) -- accept either.
    u = c.get('user')
    if isinstance(u, dict) and u.get('login'):
        return u.get('login')
    a = c.get('author')
    return a.get('login', '') if isinstance(a, dict) else ''

# An error object, a bare scalar or an unparseable page is a failed read, never
# an empty comment list (the github-api paginator rejects a non-array page the
# same way); a non-object entry is just as malformed. Fail loudly, no stdout.
try:
    raw = json.load(sys.stdin)
except ValueError:
    sys.exit('pipeline-vcs: read-comments: response is not valid JSON')
if not isinstance(raw, list):
    sys.exit('pipeline-vcs: read-comments: response is not a JSON array of comments')
if not all(isinstance(c, dict) for c in raw):
    sys.exit('pipeline-vcs: read-comments: response holds a non-object comment entry')
comments = [dict(c, author={'login': _login(c)},
                  createdAt=c.get('created_at', c.get('createdAt', '')),
                  updatedAt=c.get('updated_at', c.get('updatedAt', ''))) for c in raw]
json.dump({'comments': comments}, sys.stdout)
"
}

# ── PM spec comment test (#645), shared by both filters below ────────────────
# _vi_spec_headers prints the stage headers a spec comment may sit under, one a
# line: comments.header with {role} replaced by pm, by threat, then by designer
# (empty lines when the key is empty). Each of them posts the spec, and the pm
# and threat prompts once handed them that header (#645, #1088), so a spec
# posted under it must be found: a body is a spec when its first non-blank line starts "**PM spec:**",
# or is exactly one of those headers and the next non-blank line starts
# "**PM spec:**". Nothing else may come before the spec prefix.
_vi_spec_headers() {
  local _h
  _h="$(cfg comments.header 2>/dev/null)" || _h=""
  printf '%s\n%s\n%s' "${_h//\{role\}/pm}" "${_h//\{role\}/threat}" "${_h//\{role\}/designer}"
}
# _vi_trust_load [--strict] <resolver-cmd> [args...] (#847)
#   Resolves the trust inputs exactly as each adapter's read-attempt does
#   (markers.trusted_authors, markers.verify_authors, _vcs_shared_reader_identity
#   with the adapter's own login resolver) into the environment the filters'
#   shared trust python reads: TRUSTED_AUTHORS, VERIFY_AUTHORS, CURRENT_USER,
#   CURRENT_USER_REFUSED, TALOS_CFG. Used on the --spec / --since-stage path only.
_vi_trust_load() {
  TRUSTED_AUTHORS="$(cfg markers.trusted_authors)"
  if [ "$1" = --strict ]; then
    VERIFY_AUTHORS=true
    shift
  else
    VERIFY_AUTHORS="$(cfg markers.verify_authors)"
  fi
  _vcs_shared_reader_identity "$VERIFY_AUTHORS" "$@"
  CURRENT_USER="$_RID_USER"
  CURRENT_USER_REFUSED="$_RID_REFUSED"
  TALOS_CFG="$_TALOS_CFG"
  export TRUSTED_AUTHORS VERIFY_AUTHORS CURRENT_USER CURRENT_USER_REFUSED TALOS_CFG
}
_VI_PM_SPEC_PY='
def is_pm_spec(c, hdrs):
    lines = [l.strip() for l in (c.get("body") or "").splitlines() if l.strip()]
    if not lines:
        return False
    if lines[0].startswith("**PM spec:**"):
        return True
    headers = [h.strip() for h in hdrs.split("\n") if h.strip()]
    return lines[0] in headers and len(lines) > 1 and lines[1].startswith("**PM spec:**")

# Author trust (#847): a stage comment counts only from the shared trust set
# (_vcs_shared_trust_py, the one read-attempt uses), so a commenter outside it
# can neither replace the spec nor plant a line the stages read. The caller
# runs _vcs_shared_trust_py first and passes TRUSTED_AUTHORS / VERIFY_AUTHORS /
# CURRENT_USER / CURRENT_USER_REFUSED / TALOS_CFG in the environment.
verify_authors, effective_trusted = load_trust()
author_check_active = author_check_enforced(verify_authors, effective_trusted)
warn_identity_refused("view-issue", verify_authors, effective_trusted)
_fail_open_warned = False

def author_trusted(c):
    global _fail_open_warned
    if author_check_active:
        a = c.get("author")
        return (a.get("login", "") if isinstance(a, dict) else "") in effective_trusted
    if verify_authors and not _fail_open_warned:
        # No list and no resolved identity: fail open once, as read-attempt does.
        _fail_open_warned = True
        print("pipeline-vcs: view-issue: [warn] markers.trusted_authors not configured -- author check skipped"
              + (" (config file could not be parsed)" if config_parse_failed() else ""), file=sys.stderr)
    return True
'

# ── Compact spec-only comment filter (shared by view-issue --spec, github and
# github-api, #201) ───────────────────────────────────────────────────────────
# $1: issue metadata JSON ({"title", "body", "labels"}).
# $2: a read-comments-shaped JSON document ({"comments": [...]}), each comment
#     carrying at least a "body" field -- the exact shape both providers'
#     read-comments verb already returns, so this needs no new fetch.
# Prints a view-issue-shaped JSON document ({title, body, labels, comments})
# whose comments list holds at most one entry: the latest comment whose body
# (left-stripped) starts with "**PM spec:**". That prefix alone decides (#610):
# a spec that quotes a "<!-- talos:" marker is still the spec. Every other
# comment stays out -- a marker comment (approval stamp, attempt record, spend
# table), a stage verdict ("**Agent:**") and a plain human comment alike --
# since the spec comment is the contract each stage implements against, not
# the discussion around it.
_vi_spec_filter() {
  local _vf_meta="$1" _vf_comments="$2"; shift 2
  # A design decision is an approval, even on repos that opt out of checking
  # ordinary marker authors. Resolve identity and require membership for both
  # the spec and its design history; never fall back to the discussion.
  case "${TALOS_DESIGN_REVIEW:-}" in 1 | owner) set -- --strict "$@" ;; esac
  # The comment payloads can exceed Linux's single-argument limit
  # (MAX_ARG_STRLEN, 128 KiB): issues with a large comment history hit
  # "Argument list too long" on the argv form, and every caller reads that as
  # state-unavailable. Feed the two JSON payloads on stdin instead, one line
  # each; the two spec headers stay the sole argv entry.
  (_vi_trust_load "$@"
  if [ "${TALOS_DESIGN_REVIEW:-}" = owner ]; then
    # A refused lookup (an app token) is an answer; one that failed is none. The
    # login is cached, so asking again costs no read.
    shift
    _vf_rc=0
    _vcs_shared_current_user fail-open "$@" >/dev/null || _vf_rc=$?
    DESIGN_AGENT_REFUSED=""
    [ "$_vf_rc" -ne 3 ] || DESIGN_AGENT_REFUSED=1
    DESIGN_APPROVERS="$(cfg design.approvers)"
    export DESIGN_AGENT_REFUSED DESIGN_APPROVERS
  fi
  printf '%s\n%s\n' "$_vf_meta" "$_vf_comments" | python3 -I -c "$(_vcs_shared_trust_py)
$_VI_PM_SPEC_PY
import json, sys

meta = json.loads(sys.stdin.readline())
comments = json.loads(sys.stdin.readline()).get('comments', [])
if not isinstance(comments, list):
    comments = []

owner = os.environ.get('TALOS_DESIGN_REVIEW') == 'owner'
review = owner or os.environ.get('TALOS_DESIGN_REVIEW') == '1'
if review:
    author_check_active = True
spec_comments = [c for c in comments if is_pm_spec(c, sys.argv[1]) and author_trusted(c)]
kept = [spec_comments[-1]] if spec_comments else []

result = {
    'title': meta.get('title', ''),
    'body': meta.get('body') or '',
    'labels': meta.get('labels', []),
    'comments': kept,
}
if review or os.environ.get('TALOS_DESIGN_REVIEW') == 'history':
    import re
    versions = (int(v) for c in spec_comments for v in re.findall(
        r'^## Design\\s+kind: (?:flow|ui)\\s+Design v([1-9][0-9]{0,8})\\s*$', c['body'], re.M))
    result['design_version'] = max(versions, default=0)
    markers = ('<!-- talos:design -->', '<!-- talos:pm-design -->')
    result['design_comments'] = [
        c for c in comments if author_trusted(c)
        and (c.get('body') or '').rstrip('\r\n').rsplit('\n', 1)[-1] in markers
        and not is_pm_spec(c, sys.argv[1])
    ]
if owner:
    # The owner's gate (talos_design.py owner_review): every spec revision, who
    # Talos is and who may decide, and what was said since the last request.
    mark = '<!-- talos:owner-design -->'
    result['design_comments'] = [
        c for c in comments if author_trusted(c) and not is_pm_spec(c, sys.argv[1])
        and body_last_line(c.get('body')) in ('<!-- talos:design -->', mark)
    ]
    result['spec_comments'] = spec_comments
    # Who wrote the description, and on Azure its text as a comment reads back.
    result.update((k, meta[k]) for k in ('author', 'design_body') if k in meta)
    result['design_owner'] = {
        'agent': os.environ.get('CURRENT_USER', ''), 'refused': os.environ.get('DESIGN_AGENT_REFUSED') == '1',
        'trust': bool(effective_trusted),
        'approvers': [a.strip() for a in os.environ.get('DESIGN_APPROVERS', '').splitlines() if a.strip()]}
    names = {str(l.get('name') if isinstance(l, dict) else l).casefold() for l in result['labels']}
    asked = any('<!-- talos:owner-design request=' in c['body'] for c in result['design_comments'])
    result['design_decision'] = asked and bool(names & {'design:approved', 'design:changes'})
    result['design_feedback'] = [
        dict(c, trusted=author_trusted(c)) for c in comments
        if not is_talos_comment(c.get('body') or '') and not is_pm_spec(c, sys.argv[1])
    ] if asked and 'design:changes' in names else []
print(json.dumps(result))
" "$(_vi_spec_headers)")
}

# _vi_spec_answer <n> <events-fn> <meta> <comments> <resolver-cmd> [args...]: the
# --spec document. Under the owner's gate, and only while a decision label is on
# an issue whose review was requested, it also carries the label history
# (design_events): <events-fn> <n> prints [{label, action: add|remove, actor,
# human, at}], every page or a failure. null says it could not be read, so
# nothing is approved; a rate limit fails the verb, which makes it a wait.
_vi_spec_answer() {
  local _va_n="$1" _va_fn="$2" _va_out _va_ev
  shift 2
  if [ "${TALOS_DESIGN_REVIEW:-}" != owner ]; then
    _vi_spec_filter "$@"
    return
  fi
  _va_out="$(_vi_spec_filter "$@")" || return 1
  case "$_va_out" in
    *'"design_decision": true'*) ;;
    *) printf '%s\n' "$_va_out"; return 0 ;;
  esac
  if ! _va_ev="$("$_va_fn" "$_va_n")" || [ -z "$_va_ev" ]; then
    ! _vcs_rl_peek >/dev/null || return 1
    echo "pipeline-vcs: view-issue: could not read the label history of issue #$_va_n; no design decision counts" >&2
    _va_ev=null
  fi
  printf '%s\n%s\n' "$_va_out" "$_va_ev" | python3 -I -c '
import json, sys
doc = json.loads(sys.stdin.readline())
doc["design_events"] = json.loads(sys.stdin.read())
print(json.dumps(doc))'
}

# ── Delta comment filter (view-issue --since-stage, #548) ─────────────────────
# $1: issue metadata JSON, $2: a read-comments-shaped JSON document, as for
# _vi_spec_filter. Prints {title, body, labels, comments, earlier_comments}.
# A stage comment (body starting "**PM spec:**", the prefix _vi_spec_filter
# keys on, or "**Agent:**") marks how far the pipeline has read; the
# latest one is the boundary. comments is the boundary comment itself (what the
# last stage found or asked) plus every non-marker comment after it; with no stage
# comment yet, every human comment. So an owner's clarification posted since the
# last stage is always there. earlier_comments counts the human comments before
# the boundary, which `read-comments` still returns.
_vi_delta_filter() {
  local _vf_meta="$1" _vf_comments="$2"; shift 2
  (_vi_trust_load "$@"; printf '%s\n%s\n' "$_vf_meta" "$_vf_comments" | python3 -I -c "$(_vcs_shared_trust_py)
$_VI_PM_SPEC_PY
import json, sys

meta = json.loads(sys.stdin.readline())
comments = json.loads(sys.stdin.readline()).get('comments', [])
if not isinstance(comments, list):
    comments = []

def body_of(c):
    return (c.get('body') or '').lstrip()

def is_stage(c):
    b = body_of(c)
    return (b.startswith('**Agent:**') or is_pm_spec(c, sys.argv[1])) and author_trusted(c)

def is_human(c):
    return not is_stage(c) and '<!-- talos:' not in body_of(c)

cut = -1
for i, c in enumerate(comments):
    if is_stage(c):
        cut = i

print(json.dumps({
    'title': meta.get('title', ''),
    'body': meta.get('body') or '',
    'labels': meta.get('labels', []),
    'comments': [c for i, c in enumerate(comments) if i >= cut and (i == cut or is_human(c))],
    'earlier_comments': sum(1 for c in comments[:cut + 1] if is_human(c)),
}))
" "$(_vi_spec_headers)")
}

# ── diff --stat formatting (shared by diff-pr --stat, github and github-api,
# #201) ────────────────────────────────────────────────────────────────────────
# Reads a JSON array of {"filename", "additions", "deletions"} on stdin (the
# shape both providers' PR-files endpoint already returns -- the same data
# pr-files (#200) consumes) and prints a `git diff --stat`-style summary: one
# " <path> | +<additions> -<deletions>" line per file, then a
# "<n> files changed, <a> insertions(+), <d> deletions(-)" total line.
_diff_stat_format() {
  python3 -I -c "
import json, sys

try:
    files = json.load(sys.stdin)
except Exception:
    files = []
if not isinstance(files, list):
    files = []

lines = []
total_add = total_del = 0
for f in files:
    path = f.get('filename', '')
    if not path:
        continue
    add = int(f.get('additions', 0) or 0)
    dele = int(f.get('deletions', 0) or 0)
    total_add += add
    total_del += dele
    lines.append(f' {path} | +{add} -{dele}')

noun = 'file' if len(lines) == 1 else 'files'
lines.append(f' {len(lines)} {noun} changed, {total_add} insertions(+), {total_del} deletions(-)')
print('\n'.join(lines))
"
}

# ─────────────────────────────────────────────────────────────────────────────
# SHARED ATTEMPT/APPROVAL MARKER HELPERS (#177 slice 1)
#   Provider-independent marker-parsing logic. Each adapter owns its own fetch
#   and write; everything downstream of "already-normalised JSON in hand"
#   lives here, defined exactly once, so the adapters cannot drift on regexes,
#   ceiling math, or message wording again.
#
#   Where the two adapters previously drifted on wording (an em dash vs a
#   double hyphen), this refactor keeps the `_github` adapter's original
#   wording throughout (both read equally well; picking one avoids a second,
#   silent choice being made per call site).
# ─────────────────────────────────────────────────────────────────────────────

# _vcs_shared_read_attempt
#   stdin:  normalised comments JSON, {"comments":[{"author":{"login":...},
#           "body":...}, ...]} -- the shape the `read-comments` verb produces.
#   env:    TRUSTED_AUTHORS, TALOS_CFG -- same contract read-attempt has
#           always used. VERIFY_AUTHORS, CURRENT_USER (#187) -- effective
#           trust set is TRUSTED_AUTHORS ∪ {CURRENT_USER} when
#           VERIFY_AUTHORS is not "false" and CURRENT_USER is non-empty;
#           VERIFY_AUTHORS defaults to "true" when unset. CURRENT_USER_REFUSED
#           (#453) -- "1" when the GET /user lookup ran and was refused: only
#           TRUSTED_AUTHORS counts then, and an empty list rejects every
#           marker (fail closed) with one stderr line saying how to fix it.
#           TALOS_CONTRACT_ROLES_ENV (#178) -- KNOWN_STAGES, derived from
#           scripts/pipeline-contract.sh's TALOS_ROLES.
#   stdout: "stage=<s> count=<k> total=<t>[ conflicts=<c>][ key=<tok>]" (or
#           "stage= count=0 total=0" when no marker exists), preceded by any
#           `talos:marker-authors-unverified` passthrough line.
#   stderr: one `talos:marker-authors-rejected authors=<comma list>` line
#           when the trust set is enforced and at least one marker was
#           skipped for having an untrusted author (#187).
#   exit:   0 normally; 1 when stdin is unparseable or the most recent
#           marker is present but corrupt/unrecognised (fail-closed --
#           corrupt markers never silently fall through to zero attempts).
_vcs_shared_read_attempt() {
  _vcs_shared_contract_env
  python3 -I -c "$(_vcs_shared_trust_py)
import json, os, re, sys

# Stage-1 permissive detector: matches any HTML comment that looks like it
# could be a talos:attempt marker.  Used to distinguish 'no marker present'
# (safe) from 'marker present but unparseable' (corrupt → fail-closed).
LOOSE_RE = re.compile(r'<!--\s*talos:attempt\b[^>]*-->')

# Stage-2 strict extractor: only matches a syntactically valid marker.
# Group 4 (conflicts=<n>, the merge-conflict rounds, #1688) and group 5
# (key=<token>, #172 --idempotency-key) are optional; pre-existing markers
# without them continue to parse unchanged.
MARKER_RE = re.compile(
    r'<!--\s*talos:attempt\s+stage=(\S+)\s+count=(\d+)\s+total=(\d+)'
    r'(?:\s+conflicts=(\d+))?(?:\s+key=([A-Za-z0-9._-]+))?\s*-->$',
    re.MULTILINE
)
# Single source of truth: scripts/pipeline-contract.sh's TALOS_ROLES,
# passed in via TALOS_CONTRACT_ROLES_ENV (#178) -- never hand-restate the
# role list here.
KNOWN_STAGES = set(os.environ.get('TALOS_CONTRACT_ROLES_ENV', '').split())

# Author trust set (#187), parsed by _vcs_shared_trust_py (one definition for
# every reader): markers.trusted_authors unioned with the authenticated user
# when markers.verify_authors is not explicitly false and that identity
# resolved. When neither is available: fail-open, once per invocation, with
# the pre-#187 warning -- unless verify_authors is explicitly false, which
# fails open silently (opt-out).
verify_authors, effective_trusted = load_trust()
author_check_active = author_check_enforced(verify_authors, effective_trusted)
warn_identity_refused('read-attempt', verify_authors, effective_trusted)
fail_open_warned = False
rejected_authors_seen = []
_config_parse_failed_ra = config_parse_failed()

try:
    data = json.load(sys.stdin)
except Exception as exc:
    print(f'pipeline-vcs: read-attempt: could not parse issue data: {exc}', file=sys.stderr)
    sys.exit(1)

raw_comments = data.get('comments', [])

# GitHub returns comments oldest-first; search newest-first for the last marker.
found = None
for c in reversed(raw_comments):
    body   = c.get('body', '')
    author = c.get('author', {}).get('login', '') if isinstance(c.get('author'), dict) else ''

    # Require the marker to appear as the last non-whitespace line of the comment
    # body, so a quoted/fenced occurrence cannot win.
    last_line = body_last_line(body)

    # INVARIANT (issue #79): last-line check is unconditional — MUST precede
    # author_check_active block. Reordering these two sections silently reopens
    # the quoted-marker bypass. Do not move the lines below past author_check_active.
    # Stage 1: does this line look at all like a talos:attempt marker?
    if not LOOSE_RE.search(last_line):
        continue  # not a marker line — skip to next comment

    # Author trust check (#187): only when verify_authors resolved a
    # non-empty effective trust set (an explicit list and/or the current
    # user).
    if author_check_active:
        if author not in effective_trusted:
            if author not in rejected_authors_seen:
                rejected_authors_seen.append(author)
            continue  # skip; keep searching older comments
    elif verify_authors:
        # No explicit list AND no resolved identity — fail open, once per
        # invocation, exactly as an unset markers.trusted_authors always has.
        if not fail_open_warned:
            print('talos:marker-authors-unverified reader=read-attempt')
            if _config_parse_failed_ra:
                print(
                    'pipeline-vcs: read-attempt: [warn] markers.trusted_authors not configured '
                    '-- config file could not be parsed (see pipeline-config warning); '
                    'any commenter\'s marker is accepted',
                    file=sys.stderr,
                )
            else:
                print(
                    'pipeline-vcs: read-attempt: [warn] markers.trusted_authors not configured '
                    '— author check skipped',
                    file=sys.stderr,
                )
            fail_open_warned = True
    # else: markers.verify_authors is explicitly false — silent fail-open,
    # no warning (#187 opt-out).

    # Stage 2: the line IS marker-like; it must parse exactly or it is corrupt.
    # Corrupt markers NEVER fall through to zero — that would grant infinite retries.
    m = MARKER_RE.match(last_line)
    if not m:
        print(
            f'pipeline-vcs: read-attempt: corrupt marker (does not parse): '
            f'{last_line!r} — fail-closed',
            file=sys.stderr,
        )
        sys.exit(1)

    stage, count_str, total_str, conflicts_str, key_val = m.groups()
    # Semantic validation: stage must be known, values non-negative, count <= total.
    if stage not in KNOWN_STAGES:
        print(f'pipeline-vcs: read-attempt: unrecognised stage \"{stage}\" in marker — fail-closed', file=sys.stderr)
        sys.exit(1)
    count_val = int(count_str)
    total_val = int(total_str)
    if count_val < 0 or total_val < 0:
        print('pipeline-vcs: read-attempt: negative value in marker — fail-closed', file=sys.stderr)
        sys.exit(1)
    if total_val < count_val:
        print('pipeline-vcs: read-attempt: total < count in marker — fail-closed', file=sys.stderr)
        sys.exit(1)
    extra = ''.join(f' {k}={v}' for k, v in (('conflicts', conflicts_str), ('key', key_val)) if v)
    found = f'stage={stage} count={count_val} total={total_val}{extra}'
    break

# One machine-readable line per invocation (#187), never one per marker --
# a PR/issue with several untrusted-author markers would otherwise spam
# stderr with a near-duplicate line per marker.
if rejected_authors_seen:
    print('talos:marker-authors-rejected authors=' + ','.join(rejected_authors_seen), file=sys.stderr)

if found:
    print(found)
else:
    # No marker detected at all — treat as zero attempts (deliberate, not accidental).
    print('stage= count=0 total=0')
sys.exit(0)
"
}

# _vcs_shared_contract_env (#178)
#   Sources scripts/pipeline-contract.sh (via $SCRIPT_DIR, which every real
#   invocation of this script sets at the top, and which
#   tests/test-vcs-shared-markers.sh sets by hand before `eval`-ing this
#   function range in isolation) and derives the env vars the embedded
#   python3 blocks below read: TALOS_CONTRACT_ROLES_ENV (KNOWN_STAGES) and
#   TALOS_CONTRACT_APPROVAL_ENV (APPROVAL_LABELS/VALID_ROLES, "label=role"
#   pairs). Called at the top of every shared helper that needs them --
#   defined here, in the shared-helper block, rather than only at
#   top-of-script, so it still works when only this function range is
#   loaded. Side-effect-free to call more than once per process.
_vcs_shared_contract_env() {
  if [ -f "${SCRIPT_DIR:-}/pipeline-contract.sh" ]; then
    . "$SCRIPT_DIR/pipeline-contract.sh"
  elif [ "${TALOS_ROLES+set}" != "set" ]; then
    TALOS_ROLES=(developer qa reviewer security docs validator pm orchestrator planner threat designer)
    TALOS_APPROVAL_ROLES=(qa reviewer security docs)
    TALOS_APPROVAL_LABELS=("qa:pass|" "review:approved|" "security:approved|" "docs:done|")
  fi
  TALOS_CONTRACT_ROLES_ENV="${TALOS_ROLES[*]}"
  local _cev_i _cev_label _cev_pairs=""
  for _cev_i in "${!TALOS_APPROVAL_ROLES[@]}"; do
    _cev_label="${TALOS_APPROVAL_LABELS[$_cev_i]%%|*}"
    _cev_pairs="$_cev_pairs ${_cev_label}=${TALOS_APPROVAL_ROLES[$_cev_i]}"
  done
  TALOS_CONTRACT_APPROVAL_ENV="${_cev_pairs# }"
  export TALOS_CONTRACT_ROLES_ENV TALOS_CONTRACT_APPROVAL_ENV
}

# _vcs_shared_trust_py (#453)
#   Prints the python source every marker reader runs first (read-attempt,
#   check-approval-sha, the needs-owner reader): `python3 -I -c "$(_vcs_shared_trust_py)
#   ...the reader..."`. It is the one definition of the author trust set and of
#   what a Talos-written comment looks like, so the readers cannot drift apart.
#     load_trust()           -> (verify_authors, effective_trusted): the
#                               TRUSTED_AUTHORS list (JSON array, or one login
#                               per line) plus the CURRENT_USER login, the
#                               latter only when VERIFY_AUTHORS is not false.
#                               VERIFY_AUTHORS defaults to true when unset.
#     author_check_enforced(verify, trusted) -> whether the author check runs:
#                               a non-empty set, or CURRENT_USER_REFUSED=1 (the
#                               GET /user lookup ran and was refused; see
#                               _vcs_shared_current_user), in which case only
#                               markers.trusted_authors counts and an empty
#                               list rejects every marker.
#     warn_identity_refused(reader, verify, trusted) -> the one stderr line
#                               for that empty-list case, saying how to fix it.
#     config_parse_failed()  -> True when TALOS_CFG exists but does not parse (json only, #526).
#     strip_footer(body)     -> the body without the one footer a Claude Code
#                               cloud session appends (#640): a `---` line and
#                               CLOUD_FOOTER_LINE, blank lines around both.
#     body_last_line(body)   -> the last non-whitespace line before that
#                               footer, stripped; a marker only counts there,
#                               so a quoted or fenced one cannot win.
#     is_talos_comment(body) -> True for a comment Talos wrote or quoted: any
#                               `<!-- talos:` marker text, or an `**Agent:**`
#                               header. Such a comment is never a human reply.
_vcs_shared_trust_py() {
  cat <<'TALOS_PY_Vt4wQ9nHc2Rz'
import json, os, pathlib, sys

def load_trust():
    raw = os.environ.get('TRUSTED_AUTHORS', '').strip()
    trusted = []
    if raw:
        try:
            parsed = json.loads(raw)
            if not isinstance(parsed, list):
                raise ValueError('not a list')
            trusted = [str(a).strip() for a in parsed if str(a).strip()]
        except Exception:
            trusted = [a.strip() for a in raw.splitlines() if a.strip()]
    verify = os.environ.get('VERIFY_AUTHORS', 'true').strip().lower() not in ('false', '0', 'no', 'off')
    current = os.environ.get('CURRENT_USER', '').strip()
    if verify and current and current not in trusted:
        trusted.append(current)
    return verify, trusted

def identity_refused():
    # CURRENT_USER_REFUSED=1: the GET /user lookup ran and was refused (an
    # Actions GITHUB_TOKEN, a GitHub App token) or answered with no login.
    return os.environ.get('CURRENT_USER_REFUSED', '') in ('1', 'failed')

def author_check_enforced(verify, trusted):
    # True when the author check must run: a non-empty trust set, or a refused
    # identity lookup -- that is not "no identity check configured", so it
    # trusts markers.trusted_authors ONLY and an empty list rejects everything.
    return verify and (bool(trusted) or identity_refused())

def warn_identity_refused(reader, verify, trusted):
    if verify and not trusted and identity_refused():
        print('pipeline-vcs: ' + reader + ': [warn] the authenticated-user lookup (GET /user) was refused and '
              'markers.trusted_authors is not set -- every marker is rejected (fail closed). A GitHub Actions '
              'GITHUB_TOKEN or a GitHub App token cannot call it: set markers.trusted_authors to the logins that '
              'post Talos markers (e.g. github-actions[bot]).', file=sys.stderr)

def config_parse_failed():
    # Config-parse-failed detection for the marker-authors-unverified message (#116).
    # JSON only (#526): the config parser is json, like the loader's.
    cfg = os.environ.get('TALOS_CFG', '')
    if not cfg or not pathlib.Path(cfg).exists():
        return False
    try:
        json.load(open(cfg))
    except Exception:
        return True
    return False

# The footer a Claude Code cloud session appends to every comment it posts
# (#640): a `---` line, then this one attribution line, blank lines around both.
# Exactly one is skipped; any other trailing text stays the comment's end.
CLOUD_FOOTER_LINE = '_Generated by [Claude Code](https://claude.ai/code)_'

def strip_footer(body):
    lines = (body or '').replace('\r\n', '\n').rstrip().split('\n')
    if len(lines) >= 2 and lines[-1].strip() == CLOUD_FOOTER_LINE:
        i = len(lines) - 2
        while i >= 0 and not lines[i].strip():
            i -= 1
        if i >= 0 and lines[i].strip() == '---':
            return '\n'.join(lines[:i]).rstrip()
    return body or ''

def body_last_line(body):
    return strip_footer(body).rstrip().rsplit('\n', 1)[-1].strip()

def is_talos_comment(body):
    return '<!-- talos:' in body or body.lstrip().startswith('**Agent:**')

def spec_gate(comments):
    spec = any('spec: generation=' in (c.get('body') or '') for c in comments)
    # With no generation, a QA FAIL alone still spends the PASS before it.
    if not spec and not any('talos:qa-verdict ' in (c.get('body') or '') for c in comments):
        return None
    sys.path.insert(0, os.environ['SPEC_SCRIPT_DIR'])
    from talos_spec import Judgments
    verify, trusted = load_trust()
    # An unresolved login could hide the stamp while an older approver is
    # explicitly trusted. Only a refused lookup may use the list alone.
    if verify and os.getenv('CURRENT_USER_REFUSED') == 'failed':
        sys.exit('pipeline-vcs: cannot verify judgments: login lookup failed')
    if spec and verify and (not trusted or (not os.getenv('CURRENT_USER') and not identity_refused())):
        raise ValueError('cannot verify the spec generation')
    def rows(body):
        return strip_footer(body).replace('\r\n', '\n').rstrip().split('\n')
    # No trust set (never so with a generation): any author's FAIL counts, as
    # any author's PASS does; a reader that rejects every author still does.
    return Judgments(comments, set(trusted) if verify and trusted else None, rows)
TALOS_PY_Vt4wQ9nHc2Rz
}

# _vcs_shared_valid_login <login>
#   0 when <login> is shaped like a GitHub login: letters and digits with
#   single inner hyphens (at most 39 before any underscore), then at most one
#   `_<shortcode>` suffix (an Enterprise Managed User, e.g. `octocat_acme`),
#   then an optional `[bot]` (an app). Anything else -- empty, spaces, the raw
#   error JSON `gh api --jq` prints when GET /user is refused -- is not a login.
_vcs_shared_valid_login() {
  local _vl_re='^[A-Za-z0-9](-?[A-Za-z0-9])*(_[A-Za-z0-9]{1,39})?$' _vl_base="${1%"[bot]"}" _vl_handle
  # An Azure DevOps identity is a user principal name, `name@domain.tld` (#560):
  # `az account show --query user.name` prints one, so current-user and a claim
  # must accept it. A single @, no spaces, quotes or braces.
  local _vl_upn='^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$'
  if [[ "$1" =~ $_vl_upn ]] && [ "${#1}" -le 254 ]; then return 0; fi
  [[ "$_vl_base" =~ $_vl_re ]] || return 1
  _vl_handle="${_vl_base%%_*}"
  [ "${#_vl_handle}" -le 39 ]
}

# _vcs_shared_current_user <fail-open|fail-closed> <resolver-cmd> [args...]
#   Resolves and caches, once per process, the authenticated user's login
#   (#187) -- markers.verify_authors' "infer the current user as trusted"
#   half. The adapters keep owning their own fetch mechanics: _github calls this
#   as `_vcs_shared_current_user fail-open _gh_user_login` (a thin REST wrapper
#   next to the other _gh_* helpers). This
#   function owns the caching and the check of what came back (#453), and
#   tells four outcomes apart:
#     ok           the resolver exited 0 and its first line passes
#                  _vcs_shared_valid_login;
#     unavailable  it was not looked up: exit 127 (the command is not there) or
#                  exit 0 with nothing printed;
#     refused      it ran and failed: any other non-zero exit (the 403/401 of an
#                  Actions GITHUB_TOKEN or a GitHub App token), or exit 0 with a
#                  first line that is not a login (the raw error JSON `gh api
#                  --jq` prints). Never a trusted name.
#     failed       exit 4: the resolver got no reliable answer (a transport
#                  failure, a 5xx, a rate limit; #1497), so nothing says whether
#                  the token would be refused. Never a trusted name.
#   stdout: the login for `ok`, else the empty string.
#   exit:   0 for `ok`. Otherwise by mode:
#           fail-open   0 for `unavailable`, 3 for `refused`, 4 for `failed`
#                       (a caller that tells no difference treats it as 3;
#                       talos.sh's spec route fails closed on it). A reader treats
#                       `unavailable` as "identity unresolved" and degrades
#                       exactly as an unset markers.trusted_authors already
#                       does; on 3 it must trust markers.trusted_authors ONLY
#                       (an empty list rejects every marker), because a refused
#                       lookup is not the absence of an identity check.
#                       Best-effort callers (assign-issue) ignore the code.
#           fail-closed 1 for any of them (a write that must be made as that
#                       user, e.g. upsert-pr-comment, refuses).
#
#   Caching mirrors pipeline-cfg-cache.sh's cfg(): most call sites run
#   inside a `$(...)` command-substitution subshell, so a bare shell
#   variable set *inside* this function on a first call is invisible to a
#   second call made from a *different* subshell -- only a file on disk
#   (read/written identically by every subshell) survives across them.
#   Reuses the per-invocation cfg-cache directory (_CFG_CACHE_DIR, created
#   once at script start by pipeline-cfg-cache.sh) for that file when
#   available; the in-memory variable alone still makes repeat calls within
#   the same subshell free even when it is not. Both hold `<outcome>:<login>`.
_vcs_shared_current_user() {
  local _cu_mode="${1:-}"
  case "$_cu_mode" in
    fail-open|fail-closed) shift ;;
    *) echo "pipeline-vcs: internal error: _vcs_shared_current_user needs fail-open or fail-closed, got '$_cu_mode'" >&2; return 2 ;;
  esac
  local _cu_cache_file="" _cu_entry="" _cu_out _cu_rc
  [ -n "${_CFG_CACHE_DIR:-}" ] && _cu_cache_file="$_CFG_CACHE_DIR/current-user"
  if [ -n "${_VCS_CURRENT_USER_RESOLVED:-}" ]; then
    _cu_entry="${_VCS_CURRENT_USER_VALUE:-}"
  elif [ -n "$_cu_cache_file" ] && [ -f "$_cu_cache_file" ]; then
    _cu_entry="$(cat "$_cu_cache_file")"
  else
    _cu_out="$("$@" 2>/dev/null)"; _cu_rc=$?
    # First line, ends trimmed; inner whitespace stays so "bad login" is refused, not repaired.
    _cu_out="$(printf '%s\n' "$_cu_out" | head -1 | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
    if [ "$_cu_rc" -eq 127 ]; then
      _cu_entry="unavailable:"
    elif [ "$_cu_rc" -eq 4 ]; then
      _cu_entry="failed:"
    elif [ "$_cu_rc" -ne 0 ]; then
      _cu_entry="refused:"
    elif [ -z "$_cu_out" ]; then
      _cu_entry="unavailable:"
    elif _vcs_shared_valid_login "$_cu_out"; then
      _cu_entry="ok:$_cu_out"
    else
      _cu_entry="refused:"
    fi
    [ -n "$_cu_cache_file" ] && printf '%s' "$_cu_entry" > "$_cu_cache_file" 2>/dev/null
  fi
  _VCS_CURRENT_USER_VALUE="$_cu_entry"
  _VCS_CURRENT_USER_RESOLVED=1
  case "$_cu_entry" in
    ok:?*) printf '%s' "${_cu_entry#ok:}"; return 0 ;;
    refused:*) [ "$_cu_mode" = "fail-open" ] && return 3; return 1 ;;
    failed:*) [ "$_cu_mode" = "fail-open" ] && return 4; return 1 ;;
    *) [ "$_cu_mode" = "fail-open" ] && return 0; return 1 ;;
  esac
}

# _vcs_identity_run <cmd> [args...] -- the gitlab and azure identity lookups'
#   call (#1532), so their resolvers tell "failed" from "refused" as
#   _gh_user_login does. Success: <cmd>'s stdout, exit 0. Failure: its stderr
#   passes through and the exit is 127 (not there), 4 (no reliable answer:
#   stderr names a 5xx, a 429 or rate limit (_RETRY_STDERR_PATTERN), a timeout,
#   a connection error or a connection dropped mid-response (`unexpected EOF`,
#   a bare `: EOF` at line end), or the call timed out, 124) or 1 (refused: a
#   401, a 403, a 404, not signed in, the rest).
_vcs_identity_run() {
  local _ir_err _ir_out _ir_rc=0
  local _ir_re='HTTP 5[0-9]{2}|\(5[0-9]{2}\)|internal server error|bad gateway|service unavailable|gateway time-?out|timed out|timeout|deadline exceeded|connection (refused|reset|aborted|error)|connectionerror|max retries exceeded|could not resolve|no such host|name resolution|network is unreachable|unexpected eof|: eof$'
  _ir_err="$(mktemp "${TMPDIR:-/tmp}/talos-ir.XXXXXX")" || return 4
  _ir_out="$("$@" 2>"$_ir_err")" || _ir_rc=$?
  if [ "$_ir_rc" -eq 0 ]; then
    rm -f "$_ir_err"
    printf '%s\n' "$_ir_out"
    return 0
  fi
  cat "$_ir_err" >&2
  if [ "$_ir_rc" -ne 127 ]; then
    if [ "$_ir_rc" -eq 124 ] || grep -qiE "${_RETRY_STDERR_PATTERN:-HTTP 429}|$_ir_re" "$_ir_err"; then _ir_rc=4; else _ir_rc=1; fi
  fi
  rm -f "$_ir_err"
  return "$_ir_rc"
}

# _vcs_shared_print_current_user <resolver-cmd> [args...]
#   The `current-user` verb (#466): print the authenticated login through the
#   cached _vcs_shared_current_user. Exit 0 with the login; 1 when no identity
#   was resolved (the lookup was not possible); 3 when it ran and was refused
#   (an Actions GITHUB_TOKEN or a GitHub App token), the same two outcomes the
#   marker readers tell apart; 4 when it failed with no reliable answer (a
#   transport failure, a 5xx, a rate limit; #1497), which talos.sh's spec route
#   fails closed on instead of trusting markers.trusted_authors alone.
_vcs_shared_print_current_user() {
  local _pc_user _pc_rc=0
  _pc_user="$(_vcs_shared_current_user fail-open "$@")" || _pc_rc=$?
  [ "$_pc_rc" -ne 4 ] || return 4
  [ "$_pc_rc" -eq 0 ] || return 3
  [ -n "$_pc_user" ] || return 1
  printf '%s\n' "$_pc_user"
}

# _vcs_shared_reader_identity <verify_authors> <resolver-cmd> [args...]
#   For the readers that take a trust set (read-attempt, check-approval-sha):
#   sets _RID_USER (the login, or empty) and _RID_REFUSED (1 when the lookup
#   was refused or returned no valid login, failed for a transport or server
#   error, else empty). Only a definite refusal can narrow spec/QA trust.
_vcs_shared_reader_identity() {
  local _ri_verify="$1" _ri_rc=0; shift
  _RID_USER=""; _RID_REFUSED=""
  [ "$_ri_verify" = "true" ] || return 0
  _RID_USER="$(_vcs_shared_current_user fail-open "$@")" || _ri_rc=$?
  case "$_ri_rc" in 0) ;; 4) _RID_REFUSED=failed ;; *) _RID_REFUSED=1 ;; esac
  return 0
}

# ── Needs-owner label + marker verbs (#345, epic #333) ──────────────────────
# `mark-needs-owner` / `list-needs-owner`: park a pending owner decision on
# GitHub as the label pipeline:needs-owner plus a marker comment whose last
# line is `<!-- talos:needs-owner -->`, and read it back from any later
# session. The adapter supplies only its provider calls (the _gh_no_* helpers);
# the comment reader is this script's own `read-comments`.
#
# Everything read from GitHub (comment bodies, logins, the question text) is
# untrusted data. It is parsed by python3 -I from stdin or a file, never
# reaches a shell, eval, a regex built from it or a format string, and the
# only text printed is the sanitised `question` (one line, no control
# characters, at most 200 characters).
_TALOS_NEEDS_OWNER_LABEL="pipeline:needs-owner"
_TALOS_NEEDS_OWNER_LABEL_URL="pipeline%3Aneeds-owner"   # the label as a URL path segment

# _vcs_needs_owner_py <mode> <verb> [args...]   (payload on stdin)
#   render    stdin: the text. Prints the comment body: text, blank line, the
#             marker (a text already ending in the marker line is not marked
#             twice). Exit 3 when the text is empty.
#   mark-check <file>   stdin: read-comments JSON; <file>: the rendered body.
#             Prints `same` when the newest trusted marker comment has the same
#             body and is still unanswered, else `new`.
#   collect <script> <label>   stdin: a REST issues array. For each open item
#             carrying <label> it runs `bash <script> read-comments <n>`
#             (argv list, no shell) and prints one JSON object
#             {unverified, records: [{n, kind, answered, question}, ...]}
#             sorted by n; `unverified` is true when any item was read with no
#             resolved trust set. Any failure exits 1 with nothing on stdout.
#   format <text|json>   stdin: the collect object. Prints the listing.
#   answered  stdin: the collect object. Prints the n of every answered item;
#             exits 1, printing nothing, when `unverified` (#453): a listing
#             may fail open, a label removal may not.
# The trust set is _vcs_shared_trust_py's load_trust(), the one every marker
# reader uses. TRUSTED_AUTHORS, VERIFY_AUTHORS and CURRENT_USER come from env.
_vcs_needs_owner_py() {
  python3 -I -c "$(_vcs_shared_trust_py)"'
import re, subprocess, unicodedata

MARKER = "<!-- talos:needs-owner -->"
MARKER_RE = re.compile(r"^<!--\s*talos:needs-owner\s*-->$")
mode, verb = sys.argv[1], sys.argv[2]

def emit(text):
    sys.stdout.buffer.write(text.encode("utf-8", errors="replace"))

def read_stdin():
    return sys.stdin.buffer.read().decode("utf-8", errors="replace")

def die(msg):
    sys.stderr.write("pipeline-vcs: " + verb + ": " + msg + "\n")
    sys.exit(1)

def clean(text, limit):
    out = []
    for ch in text:
        cat = unicodedata.category(ch)
        if ch.isspace() or cat in ("Zs", "Zl", "Zp"):
            out.append(" ")
        elif cat[0] != "C":
            out.append(ch)
    return " ".join("".join(out).split())[:limit].strip()

def strip_marker(text):
    lines = [l.rstrip("\r") for l in strip_footer(text).rstrip().split("\n")]
    if lines and MARKER_RE.match(lines[-1].strip()):
        lines.pop()
    return "\n".join(lines).strip()

def body_of(c):
    b = c.get("body")
    return b if isinstance(b, str) else ""

def login_of(c):
    a = c.get("author")
    l = a.get("login") if isinstance(a, dict) else ""
    return l if isinstance(l, str) else ""

def is_reply(c):
    b = body_of(c)
    return bool(b.strip()) and not is_talos_comment(b)

def analyze(comments):
    verify, trusted = load_trust()
    active = verify and bool(trusted)
    def ok(c):
        return (not active) or login_of(c) in trusted
    res = {"marker": False, "body": "", "answered": False,
           "question": "(no marker comment)",
           "unverified": verify and not trusted, "rejected": []}
    idx = None
    for i in range(len(comments) - 1, -1, -1):
        c = comments[i]
        if not MARKER_RE.match(body_last_line(body_of(c))):
            continue
        if not ok(c):
            a = re.sub(r"[^A-Za-z0-9_.\[\]-]", "", login_of(c))
            if a not in res["rejected"]:
                res["rejected"].append(a)
            continue
        idx = i
        break
    if idx is None:
        return res
    res["marker"] = True
    res["body"] = strip_marker(body_of(comments[idx]))
    res["answered"] = any(is_reply(c) and ok(c) for c in comments[idx + 1:])
    res["question"] = "(empty marker comment)"
    for line in res["body"].split("\n"):
        s = line.strip()
        if s.startswith("**Agent:**"):
            continue
        q = clean(s, 200)
        if q:
            res["question"] = q
            break
    return res

def warn(unverified, rejected):
    if unverified:
        sys.stderr.write("talos:marker-authors-unverified reader=needs-owner\n")
        sys.stderr.write("pipeline-vcs: " + verb + ": [warn] markers.trusted_authors not configured and no authenticated identity resolved -- author check skipped\n")
    if rejected:
        sys.stderr.write("talos:marker-authors-rejected authors=" + ",".join(rejected) + "\n")

def comments_of(doc):
    cs = doc.get("comments") if isinstance(doc, dict) else None
    if not isinstance(cs, list):
        die("comments are not a list")
    return [c for c in cs if isinstance(c, dict)]

if mode == "render":
    text = strip_marker(read_stdin())
    if not text:
        sys.exit(3)
    emit(text + "\n\n" + MARKER + "\n")
elif mode == "mark-check":
    try:
        comments = comments_of(json.loads(read_stdin()))
        with open(sys.argv[3], "rb") as f:
            new_body = strip_marker(f.read().decode("utf-8", errors="replace"))
    except (ValueError, OSError):
        die("could not parse the comments")
    res = analyze(comments)
    warn(res["unverified"], res["rejected"])
    emit("same" if res["marker"] and not res["answered"] and res["body"] == new_body else "new")
elif mode == "collect":
    script, label = sys.argv[3], sys.argv[4]
    try:
        items = json.loads(read_stdin())
        if not isinstance(items, list):
            raise ValueError("not a list")
    except ValueError:
        die("could not parse the issue listing; nothing listed")
    found = {}
    for it in items:
        if not isinstance(it, dict):
            die("unexpected entry in the issue listing; nothing listed")
        n = it.get("number")
        if isinstance(n, bool) or not isinstance(n, int):
            die("an issue listing entry has no number; nothing listed")
        names = [l.get("name") for l in (it.get("labels") or []) if isinstance(l, dict)]
        if label in names and str(it.get("state", "open")).lower() != "closed":
            found[n] = "pr" if it.get("pull_request") is not None else "issue"
    records, unverified, rejected = [], False, []
    for n in sorted(found):
        r = subprocess.run(["bash", script, "read-comments", str(n)], stdin=subprocess.DEVNULL,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        if r.returncode != 0:
            die("could not fetch the comments of #%d (%s); nothing listed" % (n, clean(r.stderr.decode("utf-8", errors="replace"), 200)))
        try:
            comments = comments_of(json.loads(r.stdout.decode("utf-8", errors="replace")))
        except ValueError:
            die("could not parse the comments of #%d; nothing listed" % n)
        res = analyze(comments)
        unverified = unverified or res["unverified"]
        rejected += [a for a in res["rejected"] if a not in rejected]
        records.append({"n": n, "kind": found[n], "answered": "yes" if res["answered"] else "no",
                        "question": res["question"]})
    warn(unverified, rejected)
    emit(json.dumps({"unverified": unverified, "records": records}))
else:
    try:
        listing = json.loads(read_stdin())
        records = listing["records"]
        unverified = bool(listing["unverified"])
    except (ValueError, KeyError, TypeError):
        die("could not parse the listing")
    if mode == "format" and sys.argv[3] == "json":
        emit(json.dumps(records) + "\n")
    elif mode == "format":
        for r in records:
            emit("needs-owner n=%d kind=%s answered=%s question=%s\n" % (r["n"], r["kind"], r["answered"], r["question"]))
    elif mode == "answered":
        if unverified:
            # The listing may fail open on an unresolved trust set; removing a
            # label on the strength of "any commenter answered" may not.
            die("the author trust set is unverified (no markers.trusted_authors and no authenticated identity resolved); no label removed")
        for r in records:
            if r["answered"] == "yes":
                emit("%d\n" % r["n"])
' "$@"
}

# _vcs_shared_trust_env <user-cmd> -> sets _NO_TRUSTED / _NO_VERIFY / _NO_CURRENT
# for _vcs_needs_owner_py (same lookups read-attempt does; the login resolves
# fail-open, so an unresolved one is the `unverified` state).
_vcs_shared_trust_env() {
  _NO_TRUSTED="$(cfg markers.trusted_authors)"
  _NO_VERIFY="$(cfg markers.verify_authors)"
  _NO_CURRENT=""
  [ "$_NO_VERIFY" = "true" ] && _NO_CURRENT="$(_vcs_shared_current_user fail-open "$1")"
  return 0
}

# _vcs_shared_upsert_pr_comment <pr> <marker-name> <body-file> <read-fn> <write-fn> <user-cmd> [args...]
#   `upsert-pr-comment` (#381), once for the GitHub adapters and azure (#709: its
#   read-fn answers the same array, with an opaque `id` it can split). <body-file> holds
#   the FINAL body (text, a blank line, `<!-- talos:<name> -->`), already
#   size-checked by the pre-dispatch block. <read-fn> <pr> prints the REST
#   comments array (every page) and returns non-zero on any failure;
#   <write-fn> <METHOD> <issues-relative-path> <payload-file> sends the file as
#   the request body on STDIN, inside the retried command (a retry would
#   otherwise read an already consumed stdin), and prints the response;
#   <user-cmd> [args...] prints the authenticated login.
#   Finds the newest comment by that login whose last non-blank line is the
#   marker and PATCHes it, else POSTs; an identical body makes no write.
#   Fail-closed: an unresolved login, an unreadable comment list or a failed
#   write is exit 1, and nothing is posted unless the read succeeded.
_vcs_shared_upsert_pr_comment() {
  local _uc_n="$1" _uc_name="$2" _uc_file="$3" _uc_read="$4" _uc_write="$5"; shift 5
  local _uc_marker="<!-- talos:$_uc_name -->" _uc_user _uc_raw _uc_found
  local _uc_state _uc_id _uc_url _uc_resp _uc_method _uc_path _uc_design=""
  # attach-files bound its commit already; the marker by hand is held to the same one.
  [ "$_uc_name" != qa-evidence ] || [ -n "$_ATT_PR" ] || _vcs_evidence_bind "$_uc_n"
  # attach-design (its marker is `design`): the body is rendered from the state.
  [ -z "${_ATT_MARKER:-}" ] || { _uc_design=plain; [ -z "$_ATT_BUILT" ] || _uc_design=built; [ -z "$_ATT_MERGED" ] || _uc_design=merged; }
  # The login must be one we made: fail-closed, so a lookup that fails or prints
  # something that is not a GitHub login (`gh api --jq` prints the raw error JSON
  # to stdout when the request is refused: an Actions GITHUB_TOKEN, a GitHub App
  # token) stops the verb before any write.
  if ! _uc_user="$(_vcs_shared_current_user fail-closed "$@")"; then
    echo "pipeline-vcs: upsert-pr-comment: could not resolve the authenticated user (on GitHub, GET /user fails for an Actions GITHUB_TOKEN or a GitHub App token); nothing posted" >&2
    exit 1
  fi
  _uc_raw="$("$_uc_read" "$_uc_n")" || {
    echo "pipeline-vcs: upsert-pr-comment: could not read the comments of #$_uc_n; nothing posted" >&2
    exit 1
  }
  _uc_found="$(printf '%s' "$_uc_raw" | TALOS_DESIGN_MODE="$_uc_design" TALOS_DESIGN_WIDTHS="${_ATT_WIDTHS:-}" TALOS_DESIGN_PR="${_ATT_PR_REF:-}" TALOS_DESIGN_LINE="${_ATT_MERGED_LINE:-}" TALOS_DESIGN_SECTION_FILE="${_ATT_SECTION_FILE:-}" python3 -I -c "$(_vcs_shared_trust_py)
$(_vcs_design_py)"'
import json, os, re, sys
user, marker, path = sys.argv[1:4]
try:
    items = json.load(sys.stdin)
except ValueError:
    items = None
if not isinstance(items, list):
    sys.exit("the comments are not a JSON array")
# A copy that carries the cloud-session footer (#640) is the same comment.
def norm(s):
    return strip_footer((s or "").replace("\r\n", "\n")).rstrip()
new = norm(open(path, encoding="utf-8", errors="replace").read())
hit = None
for c in items:
    if not isinstance(c, dict):
        continue
    login = (c.get("user") or c.get("author") or {}).get("login") or ""
    body = norm(c.get("body"))
    if login.lower() == user.lower() and body_last_line(body) == marker:
        hit = c
mode, same = os.environ.get("TALOS_DESIGN_MODE", ""), False
if mode:
    new, same = design_update(norm(hit.get("body")) if hit else None, new, marker, mode)
    open(path, "w", encoding="utf-8").write(new)
if hit is None:
    print("created")
else:
    # A GitHub comment id, or azure'\''s `<pr>/<thread>/<comment>`: it goes into a URL path.
    hid = str(hit["id"])
    if not re.fullmatch(r"[0-9]+(/[0-9]+){0,2}", hid):
        sys.exit("the marker comment has no usable id")
    print("unchanged" if same or norm(hit.get("body")) == new else "updated",
          hid, hit.get("html_url") or "", sep="\t")
' "$_uc_user" "$_uc_marker" "$_uc_file")" || {
    echo "pipeline-vcs: upsert-pr-comment: could not parse the comments of #$_uc_n; nothing posted" >&2
    exit 1
  }
  IFS=$'\t' read -r _uc_state _uc_id _uc_url <<EOF
$_uc_found
EOF
  _vcs_evidence_fence publication || exit 1
  if [ "$_uc_state" != "unchanged" ]; then
    [ -z "$_uc_design" ] || _check_body_caps "$(cat "$_uc_file")"
    # JSON for the body, staged in a file the writer redirects to stdin: never argv.
    _TALOS_UPSERT_PAYLOAD_FILE="$(mktemp)"
    _talos_on_exit 'rm -f "$_TALOS_UPSERT_PAYLOAD_FILE"'
    python3 -I -c '
import json, sys
sys.stdout.write(json.dumps({"body": open(sys.argv[1], encoding="utf-8", errors="replace").read()}))
' "$_uc_file" > "$_TALOS_UPSERT_PAYLOAD_FILE" || {
      echo "pipeline-vcs: upsert-pr-comment: could not build the request body; nothing posted" >&2
      exit 1
    }
    if [ "$_uc_state" = "updated" ]; then
      _uc_method=PATCH; _uc_path="issues/comments/$_uc_id"
    else
      _uc_method=POST; _uc_path="issues/$_uc_n/comments"
    fi
    _uc_resp="$("$_uc_write" "$_uc_method" "$_uc_path" "$_TALOS_UPSERT_PAYLOAD_FILE")" || {
      echo "pipeline-vcs: upsert-pr-comment: $_uc_method $_uc_path failed; the comment on #$_uc_n was not changed" >&2
      exit 1
    }
    rm -f "$_TALOS_UPSERT_PAYLOAD_FILE"
    _uc_resp="$(printf '%s' "$_uc_resp" | python3 -I -c '
import json, sys
try:
    print(json.load(sys.stdin).get("html_url") or "")
except Exception:
    print("")
' 2>/dev/null)"
    [ -n "$_uc_resp" ] && _uc_url="$_uc_resp"
  fi
  # GitLab and Azure DevOps answer a comment with no html_url: attach-design's caller
  # still gets a link, to the issue the comment is on (_ATT_URL_FALLBACK).
  [ -n "${_uc_url:-}" ] || _uc_url="${_ATT_URL_FALLBACK:-}"
  [ -n "${_uc_url:-}" ] && printf '%s\n' "$_uc_url"
  printf 'upserted pr=%s comment=%s\n' "$_uc_n" "$_uc_state"
}

# _vcs_shared_attach_md <name> <url> -- the markdown for one uploaded file: an
# inline image for an image extension, a plain link for anything else (a video).
_vcs_shared_attach_md() {
  case "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')" in
    *.png|*.jpg|*.jpeg|*.gif|*.webp) printf '![%s](%s)\n' "$1" "$2" ;;
    *) printf '[%s](%s)\n' "$1" "$2" ;;
  esac
}

# _vcs_shared_attach_miss <manifest-file> <name> <message> [<http-status>]
#   `attach-files` (#811): appends `<name>: not attached (<status>: <message>)` to
#   the manifest for a file that could not be uploaded. The message is one line
#   (control characters and runs of whitespace become one space), cut at 120
#   characters, and its markdown characters are escaped, so a provider's text can
#   neither open an image or a link nor break the list line.
_vcs_shared_attach_miss() {
  python3 -I -c '
import re, sys
name, msg, status = sys.argv[1:4]
msg = re.sub(r"[\x00-\x1f\x7f-\x9f\s]+", " ", msg).strip()[:120]
msg = re.sub(r"([\\!\[\]<>`])", r"\\\1", msg)
reason = status + ": " + msg if status and msg else status or msg or "no response"
print("%s: not attached (%s)" % (name, reason))
' "$2" "$3" "${4:-}" >> "$1"
}

# _vcs_shared_attach_miss_all <manifest-file> <message> [<http-status>] -- every file
# of the run is not attached, for the same reason (the head, the branch, the token
# is missing, or the one push was refused).
_vcs_shared_attach_miss_all() {
  local _ma_name
  for _ma_name in ${_ATT_NAMES[@]+"${_ATT_NAMES[@]}"}; do
    _vcs_shared_attach_miss "$1" "$_ma_name" "$2" "${3:-}"
  done
}

# _vcs_shared_attach_post <pr> <sha8> <manifest-file> <read-fn> <write-fn> <user-cmd> [args...]
#   `attach-files` (#776), once for the three providers: <manifest-file> holds one
#   markdown line per uploaded file (_vcs_shared_attach_md, or the markdown GitLab
#   returned) or one `not attached` line (_vcs_shared_attach_miss, #811); <sha8>
#   is `PR #<n>` when the head could not be resolved. Builds the comment (a
#   `QA evidence for <sha8>` heading, images
#   inline, the rest as list items, then the marker) and hands it to
#   _vcs_shared_upsert_pr_comment, so a later round edits the same comment.
#   `attach-design` (#1659) sets _ATT_HEADING (`Design for #<n>`) and _ATT_MARKER
#   (`design`) first, and the comment is on an issue (<pr> is its number).
_TALOS_ATTACH_BODY_FILE=""
_ATT_HEADING="" _ATT_MARKER="" _ATT_URL_FALLBACK=""
# attach-design --built / --merged (#1661), set by the argument check below.
_ATT_BUILT="" _ATT_MERGED="" _ATT_MERGED_LINE="" _ATT_SECTION_FILE="" _ATT_PR_REF="" _ATT_SUB="design"

# QA evidence belongs to one commit (#1720). _ATT_HEAD is that commit, empty for
# attach-design and for a manual call whose head cannot be read (which uploads
# nothing and names no commit).
_ATT_PR="" _ATT_HEAD=""

# _vcs_evidence_live <pr>: the PR's head read now, never from the pass cache;
# nothing when it cannot be read.
_vcs_evidence_live() {
  local _el
  _el="$(TALOS_PASS_CACHE="" _GH_CACHE="-" VERB=pr-head ARGS=("$1"); _vcs_dispatch_provider 2>/dev/null)" || return 1
  _vcs_ref_is_sha "$_el" && printf '%s' "$_el"
}

# _vcs_evidence_bind <pr>: sets _ATT_PR and _ATT_HEAD, or exits 1. The commit is
# the one QA was dispatched on: from its environment, else (an inline qa-run has
# no identity) from the dispatch receipt. TALOS_EVIDENCE_HEAD, set by qa-run, is
# the commit it tested. Each can only narrow what is accepted. The live head is
# taken as it is only when there is none of them: a manual call.
_vcs_evidence_bind() {
  local _sd _path _record="" _want="" _live _why=""
  local _pat='^[0-9]+ ([0-9a-f]{40}) [0-9][0-9-]{0,79}( [0-9a-f]{32})?$'
  _ATT_PR="$1" _ATT_HEAD=""
  if [ "${TALOS_ROLE:-qa}" != qa ] || [ "${TALOS_PR:-$1}" != "$1" ]; then
    _why="this stage was not dispatched as qa on PR #$1"
  elif [ -n "${TALOS_DISPATCH_ID:-}${TALOS_DISPATCH_SHA:-}" ]; then
    _want="${TALOS_DISPATCH_SHA:-}"
    [[ "${TALOS_DISPATCH_ID:-}" =~ ^[0-9][0-9-]{0,79}$ ]] && _vcs_ref_is_sha "$_want" \
      || _why="the dispatch names no valid head"
  else
    . "$SCRIPT_DIR/pipeline-paths.sh"
    _sd="$(_talos_state_dir 2>/dev/null)" || _sd=""
    _path="$_sd/stage-start/qa-pr$1"
    if [ -n "$_sd" ] && { [ -e "$_path" ] || [ -L "$_path" ]; }; then
      [ ! -L "$_sd/stage-start" ] && [ -f "$_path" ] && [ ! -L "$_path" ] && _record="$(cat "$_path")"
      if [[ "$_record" =~ $_pat ]]; then _want="${BASH_REMATCH[1]}"; else _why="the qa dispatch receipt is unreadable"; fi
    elif [ -n "${TALOS_ROLE:-}${TALOS_RUN_STARTED:-}${TALOS_PR:-}" ]; then
      _why="the qa stage has no dispatch receipt"
    fi
  fi
  if [ -z "$_why" ] && [ -n "${TALOS_EVIDENCE_HEAD:-}" ]; then
    if _vcs_ref_is_sha "$TALOS_EVIDENCE_HEAD" && [ "${_want:-$TALOS_EVIDENCE_HEAD}" = "$TALOS_EVIDENCE_HEAD" ]; then
      _want="$TALOS_EVIDENCE_HEAD"
    else
      _why="the tested commit is not the dispatched head"
    fi
  fi
  if [ -z "$_why" ]; then
    _live="$(_vcs_evidence_live "$1")" || _live=""
    [ -z "$_want" ] || [ "$_live" = "$_want" ] || _why="the head is no longer $_want (now ${_live:-unreadable})"
  fi
  if [ -n "$_why" ]; then
    echo "pipeline-vcs: $VERB: PR #$1: $_why; nothing uploaded or posted, dispatch QA again" >&2
    exit 1
  fi
  _ATT_HEAD="$_live"
}

# _vcs_evidence_fence <step>: returns 1 unless the head is still _ATT_HEAD, right
# before a write. A head that cannot be read is not confirmed.
_vcs_evidence_fence() {
  [ -n "$_ATT_HEAD" ] || return 0
  [ "$(_vcs_evidence_live "$_ATT_PR")" != "$_ATT_HEAD" ] || return 0
  echo "pipeline-vcs: $VERB: PR #$_ATT_PR moved from $_ATT_HEAD, or its head could not be read, before the $1; no evidence posted, dispatch QA again" >&2
  return 1
}

_vcs_shared_attach_post() {
  local _ap_pr="$1" _ap_sha8="$2" _ap_manifest="$3" _ap_md _ap_mark="${_ATT_MARKER:-qa-evidence}"; shift 3
  _TALOS_ATTACH_BODY_FILE="$(mktemp)" && [ -n "$_TALOS_ATTACH_BODY_FILE" ] || {
    echo "pipeline-vcs: $VERB: could not create a temp file; nothing posted" >&2
    exit 1
  }
  _talos_on_exit 'rm -f "$_TALOS_ATTACH_BODY_FILE"'
  {
    printf '### %s\n' "${_ATT_HEADING:-QA evidence for $_ap_sha8}"
    while IFS= read -r _ap_md; do
      [ -n "$_ap_md" ] || continue
      case "$_ap_md" in
        '!'*) printf '\n%s\n' "$_ap_md" ;;
        *) printf '\n- %s\n' "$_ap_md" ;;
      esac
    done < "$_ap_manifest"
    printf '\n<!-- talos:%s -->' "$_ap_mark"
  } > "$_TALOS_ATTACH_BODY_FILE"
  # attach-design's body is rendered from the comment's state by the upsert, which
  # checks the size of what it rendered.
  [ -n "${_ATT_MARKER:-}" ] || _check_body_caps "$(cat "$_TALOS_ATTACH_BODY_FILE")"
  _vcs_shared_upsert_pr_comment "$_ap_pr" "$_ap_mark" "$_TALOS_ATTACH_BODY_FILE" "$@"
}

# The one renderer of the `talos:design` comment (#1659, #1661). The comment is
# Talos's: its whole state rides in one hidden `talos:design-state` comment (JSON,
# compressed), and every write renders the visible text from that state, so no
# provider's read-back of the text is parsed (Azure DevOps turns it into HTML and
# back) and a call keeps every part it does not own:
#   p  Proposed entries (a designer call replaces them)
#   b  Built entries (a --built call replaces them)
#   s  the spec's design section (--merged, when the issue had no comment)
#   pr the `Pull request:` reference (--built --pr)
#   m  the `Built in PR` lines (--merged)
# An entry: n name, u url, i image, w pixel width of a PNG, x why it is not attached.
_vcs_design_py() {
  cat <<'TALOS_PY_Dz6mKp3WqR8t'
import base64, re, zlib

_DESIGN_STATE = re.compile(r"<!-- talos:design-state ([A-Za-z0-9+/=]+) -->")
_DESIGN_FILE = re.compile(r"^(?:- )?(!?)\[([^\]]*)\]\(([^)\s]*)\)$")
_DESIGN_MISS = re.compile(r"^(?:- )?([A-Za-z0-9_.-]+): (not attached \(.*\))$")

def design_entries(text, widths):
    out = []
    for line in text.split("\n"):
        f, miss = _DESIGN_FILE.match(line), _DESIGN_MISS.match(line)
        if f:
            out.append({"n": f.group(2), "u": f.group(3), "i": bool(f.group(1)), "w": widths.get(f.group(2)), "x": ""})
        elif miss:
            out.append({"n": miss.group(1), "u": "", "i": False, "w": widths.get(miss.group(1)), "x": miss.group(2)})
    return out

def design_item(e):
    if e["x"]:
        return "%s: %s" % (e["n"], e["x"])
    return "%s[%s](%s)" % ("!" if e["i"] else "", e["n"], e["u"])

def design_render(st, heading, marker):
    blocks = [heading]
    if st["s"]:
        blocks.append(st["s"])
    rest = st["p"]
    if st["b"]:
        rows = ["| Width | Proposed | Built |", "| --- | --- | --- |"]
        for w in sorted({e["w"] for e in st["p"] + st["b"] if e["w"]}, reverse=True):
            cells = [" ".join(design_item(e) for e in st[k] if e["w"] == w).replace("|", "/") or "-" for k in ("p", "b")]
            rows.append("| %d px | %s | %s |" % (w, cells[0], cells[1]))
        blocks.append("\n".join(rows))
        rest = [e for e in st["p"] if not e["w"]]
    blocks += [design_item(e) if e["i"] else "- " + design_item(e) for e in rest]
    if st["pr"]:
        blocks.append("Pull request: " + st["pr"])
    blocks += st["m"]
    packed = base64.b64encode(zlib.compress(json.dumps(st, sort_keys=True).encode("utf-8"), 9))
    blocks += ["<!-- talos:design-state %s -->" % packed.decode("ascii"), marker]
    return "\n\n".join(blocks)

def design_update(old, new, marker, mode):
    """The comment after this call and whether it says what <old> says (None: no comment yet)."""
    widths = {}
    for line in os.environ.get("TALOS_DESIGN_WIDTHS", "").split("\n"):
        name, _, w = line.partition("\t")
        if w:
            widths[name] = int(w)
    st, found = {"p": [], "b": [], "s": "", "pr": "", "m": []}, _DESIGN_STATE.findall(old or "")
    if found:
        st = json.loads(zlib.decompress(base64.b64decode(found[-1])).decode("utf-8"))
    elif old is not None:
        st["p"] = design_entries(old, {})  # a comment with no state: its files were proposed
    before = json.dumps(st, sort_keys=True)
    if mode == "merged":
        path = os.environ.get("TALOS_DESIGN_SECTION_FILE", "")
        if old is None and path:
            st["s"] = open(path, encoding="utf-8", errors="replace").read().strip()
        if os.environ["TALOS_DESIGN_LINE"] not in st["m"]:
            st["m"].append(os.environ["TALOS_DESIGN_LINE"])
    elif mode == "built":
        st["b"] = design_entries(new, widths)
        st["pr"] = os.environ.get("TALOS_DESIGN_PR") or st["pr"]
    else:
        st["p"] = design_entries(new, widths)
    same = bool(found) and json.dumps(st, sort_keys=True) == before
    return design_render(st, new.split("\n")[0], marker), same
TALOS_PY_Dz6mKp3WqR8t
}

# evidence-prune (#817), once for the three providers. Each provider hands in four
# callbacks; a refusal sets _EP_ST (the HTTP status, empty when there was no
# answer) and _EP_MSG (the provider's message).
#   <list-fn> <file>    writes every path on the evidence branch to <file>, one per
#                       line; 0 = done, 3 = there is no such branch, else a refusal
#   <state-fn> <n>      prints merged, closed or open for PR <n>; non-zero or any
#                       other word = the state cannot be read (the folder stays)
#   <newest-fn> <n>     prints the date of the newest evidence-branch commit that
#                       touches pr-<n>; non-zero = unreadable (the folder stays)
#   <remove-fn> <file>  deletes the paths in <file> in ONE commit; non-zero = refused
_EP_ST="" _EP_MSG=""

# _vcs_ev_older <iso-date> <days> -- 0 when the date is more than <days> days ago.
_vcs_ev_older() {
  python3 -I -c '
import datetime as dt, re, sys
s = re.sub(r"Z$", "+00:00", sys.argv[1].strip())
s = re.sub(r"\.(\d+)", lambda m: "." + (m.group(1) + "000000")[:6], s)
try:
    t = dt.datetime.fromisoformat(s)
    if t.tzinfo is None:
        t = t.replace(tzinfo=dt.timezone.utc)
    old = dt.datetime.now(dt.timezone.utc) - t > dt.timedelta(days=int(sys.argv[2]))
except (ValueError, OverflowError):
    old = False
sys.exit(0 if old else 1)' "$1" "$2"
}

# _vcs_ev_refuse <provider> -- the one stderr line for a refused read or write.
_vcs_ev_refuse() {
  local _er_msg="${_EP_MSG//[[:cntrl:]]/ }"
  echo "evidence-prune: $1 refused (${_EP_ST:-no response}): ${_er_msg:0:300}" >&2
}

# _vcs_shared_evidence_prune <provider> <list-fn> <state-fn> <newest-fn> <remove-fn>
#   Selects the pr-<n>/ folders of the paths <list-fn> gives (nothing else on the
#   branch is looked at): a PR that is merged or closed with _EP_MERGED, one whose
#   newest evidence commit is over _EP_DAYS days old with --older-than. An open PR
#   is never selected and a state that cannot be read keeps its folder. _EP_LIST
#   only prints the selection; otherwise <remove-fn> is the one write.
_vcs_shared_evidence_prune() {
  local _ep_name="$1" _ep_listfn="$2" _ep_statefn="$3" _ep_newestfn="$4" _ep_removefn="$5"
  local _ep_dir _ep_rc=0
  _ep_dir="$(mktemp -d)" && [ -n "$_ep_dir" ] && [ -d "$_ep_dir" ] || { echo "evidence-prune: could not create a temp directory" >&2; return 1; }
  _vcs_ev_prune_run "$_ep_name" "$_ep_listfn" "$_ep_statefn" "$_ep_newestfn" "$_ep_removefn" "$_ep_dir" || _ep_rc=$?
  rm -rf "${_ep_dir:?}"
  return "$_ep_rc"
}

_vcs_ev_prune_run() {
  local _ep_name="$1" _ep_listfn="$2" _ep_statefn="$3" _ep_newestfn="$4" _ep_removefn="$5" _ep_dir="$6"
  local _ep_rc=0 _ep_n _ep_st _ep_reason _ep_date _ep_folders _ep_k=0 _ep_files
  "$_ep_listfn" "$_ep_dir/paths" || _ep_rc=$?
  case "$_ep_rc" in
    0) ;;
    3) echo "evidence-prune: no $_TALOS_EVIDENCE_BRANCH branch"; return 0 ;;
    *) _vcs_ev_refuse "$_ep_name"; return 1 ;;
  esac
  _ep_folders="$(python3 -I -c '
import re, sys
n = {int(m.group(1)) for m in (re.match(r"pr-([0-9]+)/.", l) for l in open(sys.argv[1]).read().split("\n")) if m}
print("\n".join(str(i) for i in sorted(n)))' "$_ep_dir/paths")" || { echo "evidence-prune: could not read the branch listing" >&2; return 1; }
  : > "$_ep_dir/sel"
  for _ep_n in $_ep_folders; do
    _ep_st="$("$_ep_statefn" "$_ep_n")" || continue
    case "$_ep_st" in merged|closed) ;; *) continue ;; esac
    _ep_reason=""
    [ "$_EP_MERGED" = "true" ] && _ep_reason="$_ep_st"
    if [ -z "$_ep_reason" ] && [ -n "$_EP_DAYS" ]; then
      _ep_date="$("$_ep_newestfn" "$_ep_n")" || _ep_date=""
      if [ -n "$_ep_date" ] && _vcs_ev_older "$_ep_date" "$_EP_DAYS"; then _ep_reason=older; fi
    fi
    [ -z "$_ep_reason" ] || printf '%s %s\n' "$_ep_n" "$_ep_reason" >> "$_ep_dir/sel"
  done
  if [ ! -s "$_ep_dir/sel" ]; then
    echo "evidence-prune: nothing to prune"
    return 0
  fi
  if [ "$_EP_LIST" = "true" ]; then
    while read -r _ep_n _ep_reason; do
      echo "would-prune pr=$_ep_n reason=$_ep_reason"
    done < "$_ep_dir/sel"
    return 0
  fi
  python3 -I -c '
import re, sys
sel = {l.split()[0] for l in open(sys.argv[2]) if l.strip()}
out = [l for l in open(sys.argv[1]).read().split("\n") if (re.match(r"pr-([0-9]+)/.", l) and re.match(r"pr-([0-9]+)", l).group(1) in sel)]
open(sys.argv[3], "w").write("".join(l + "\n" for l in out))' "$_ep_dir/paths" "$_ep_dir/sel" "$_ep_dir/del" \
    || { echo "evidence-prune: could not select the paths" >&2; return 1; }
  "$_ep_removefn" "$_ep_dir/del" || { _vcs_ev_refuse "$_ep_name"; return 1; }
  _ep_files="$(grep -c . "$_ep_dir/del" || true)"
  while read -r _ep_n _ep_reason; do
    echo "pruned pr=$_ep_n reason=$_ep_reason"
    _ep_k=$((_ep_k + 1))
  done < "$_ep_dir/sel"
  echo "pruned folders=$_ep_k files=$_ep_files"
}

# _vcs_shared_mark_needs_owner <n> <text> <post-fn> <label-fn> <user-fn> [<as-read-fn>]
#   <post-fn> <n> <body> posts the comment, <label-fn> <n> adds the label,
#   <user-fn> prints the authenticated login. <as-read-fn> (stdin body -> stdout)
#   is the new body as the provider will read it back, where it stores another
#   format. Each returns non-zero on failure.
_vcs_shared_mark_needs_owner() {
  local _mn_n="$1" _mn_text="$2" _mn_post="$3" _mn_label="$4" _mn_user="$5" _mn_read="${6:-cat}"
  local _mn_body _mn_comments _mn_tmp _mn_verdict _mn_how=posted
  _mn_body="$(printf '%s' "$_mn_text" | _vcs_needs_owner_py render mark-needs-owner)" || {
    echo "pipeline-vcs: mark-needs-owner: the text is empty; nothing posted" >&2
    exit 1
  }
  # gitlab and azure number issues and MRs/PRs apart, so --work-item must reach
  # the read too (#1649); github numbers them together.
  local _mn_wi=()
  case "$PROVIDER" in gitlab|azure) [ -z "$_TALOS_NEEDS_OWNER_WI" ] || _mn_wi=(--work-item) ;; esac
  _mn_comments="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "$_mn_n" ${_mn_wi[@]+"${_mn_wi[@]}"})" || {
    echo "pipeline-vcs: mark-needs-owner: could not read the comments of #$_mn_n; nothing posted" >&2
    exit 1
  }
  _vcs_shared_trust_env "$_mn_user"
  _mn_tmp="$(mktemp)" || exit 1
  printf '%s' "$_mn_body" | "$_mn_read" > "$_mn_tmp" || {
    rm -f "$_mn_tmp"
    echo "pipeline-vcs: mark-needs-owner: could not convert the text; nothing posted" >&2
    exit 1
  }
  _mn_verdict="$(printf '%s' "$_mn_comments" \
    | TRUSTED_AUTHORS="$_NO_TRUSTED" VERIFY_AUTHORS="$_NO_VERIFY" CURRENT_USER="$_NO_CURRENT" \
      _vcs_needs_owner_py mark-check mark-needs-owner "$_mn_tmp")" || {
    rm -f "$_mn_tmp"
    echo "pipeline-vcs: mark-needs-owner: could not check the existing comments of #$_mn_n; nothing posted" >&2
    exit 1
  }
  rm -f "$_mn_tmp"
  if [ "$_mn_verdict" = "same" ]; then
    _mn_how=existing
  else
    "$_mn_post" "$_mn_n" "$_mn_body" || {
      echo "pipeline-vcs: mark-needs-owner: could not post the comment on #$_mn_n; label not added" >&2
      exit 1
    }
  fi
  "$_mn_label" "$_mn_n" || {
    echo "pipeline-vcs: mark-needs-owner: could not add the label $_TALOS_NEEDS_OWNER_LABEL to #$_mn_n" >&2
    exit 1
  }
  printf 'marked n=%s comment=%s\n' "$_mn_n" "$_mn_how"
}

# _vcs_shared_list_needs_owner <items-fn> <remove-fn> <user-fn> [--json] [--clear-answered]
#   <items-fn> prints the REST issues array of the open items carrying the
#   label (PRs included, marked by a pull_request key), all pages, and returns
#   non-zero on any failure; <remove-fn> <n> removes the label. Fail-closed:
#   nothing is printed or cleared unless every fetch succeeded.
_vcs_shared_list_needs_owner() {
  local _ln_items="$1" _ln_remove="$2" _ln_user="$3"; shift 3
  local _ln_json=false _ln_clear=false _ln_a _ln_raw _ln_records _ln_n _ln_rc=0
  for _ln_a in "$@"; do
    case "$_ln_a" in
      --json) _ln_json=true ;;
      --clear-answered) _ln_clear=true ;;
    esac
  done
  _ln_raw="$("$_ln_items")" || {
    echo "pipeline-vcs: list-needs-owner: could not list the open items; nothing listed" >&2
    exit 1
  }
  _vcs_shared_trust_env "$_ln_user"
  _ln_records="$(printf '%s' "$_ln_raw" \
    | TRUSTED_AUTHORS="$_NO_TRUSTED" VERIFY_AUTHORS="$_NO_VERIFY" CURRENT_USER="$_NO_CURRENT" \
      _vcs_needs_owner_py collect list-needs-owner "$SCRIPT_DIR/pipeline-vcs.sh" "$_TALOS_NEEDS_OWNER_LABEL")" || exit 1
  if [ "$_ln_json" = "true" ]; then
    printf '%s' "$_ln_records" | _vcs_needs_owner_py format list-needs-owner json || exit 1
  else
    printf '%s' "$_ln_records" | _vcs_needs_owner_py format list-needs-owner text || exit 1
  fi
  [ "$_ln_clear" = "true" ] || return 0
  local _ln_answered
  _ln_answered="$(printf '%s' "$_ln_records" | _vcs_needs_owner_py answered list-needs-owner)" || exit 1
  for _ln_n in $_ln_answered; do
    if "$_ln_remove" "$_ln_n"; then
      if [ "$_ln_json" = "true" ]; then printf 'cleared n=%s\n' "$_ln_n" >&2; else printf 'cleared n=%s\n' "$_ln_n"; fi
    else
      echo "pipeline-vcs: list-needs-owner: could not remove the label from #$_ln_n" >&2
      _ln_rc=1
    fi
  done
  [ "$_ln_rc" -eq 0 ] || exit 1
}

# _vcs_shared_assign_issue <n> <get-fn> <add-fn> <self-resolver-cmd> [args...]
#   The policy half of assign-issue (#299), shared by github, github-api,
#   gitlab and azure. Each adapter supplies only its provider calls:
#     <get-fn> <n>        print the current assignee(s), one per line (nothing
#                         when unassigned); non-zero exit = could not read
#     <add-fn> <n> <id>   add <id> as an assignee; non-zero exit = rejected
#     <self-resolver...>  print the operator's identity (issues.assignee:
#                         self), cached via _vcs_shared_current_user
#   issues.assignee (default "self"): "none" returns before any provider
#   call, so it is exactly the pre-#299 behaviour; "" (key present but
#   empty) is "none" plus a one-line stderr notice (#305); any other value
#   is the identity assigned literally. The current assignee is read first and a
#   non-empty one is never touched -- a person who picked up the card keeps
#   it. After the write the field is read back, and success is reported only
#   when the identity is actually there (GitHub silently drops
#   non-collaborators; ADO rejects identities outside the project).
#   Every failure is a stderr WARNING and return 0: an assignment must never
#   fail the stage that asked for it, and must never read as success when it
#   did not land (#147). stdout: one "assign-issue: #<n> assigned to <id>"
#   line on verified success, nothing otherwise.
_vcs_shared_assign_issue() {
  local n="$1" get_fn="$2" add_fn="$3"; shift 3
  local want
  want="$(_vcs_assignee_want assign-issue)" || return 0

  case "$n" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: assign-issue: WARNING -- issue number must be an integer, got '$n'; not assigned" >&2
      return 0
      ;;
  esac
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] assign-issue #$n: read the current assignee; if empty, assign '$want' and read it back"
    return 0
  fi

  local current
  if ! current="$("$get_fn" "$n" 2>/dev/null)"; then
    echo "pipeline-vcs: assign-issue: WARNING -- could not read #$n's current assignee; leaving it untouched" >&2
    return 0
  fi
  current="$(printf '%s\n' "$current" | sed '/^[[:space:]]*$/d')"
  if [ -n "$current" ]; then
    echo "pipeline-vcs: assign-issue: #$n already assigned to $(printf '%s' "$current" | paste -sd, -); preserving" >&2
    return 0
  fi

  local id
  id="$(_vcs_assignee_id assign-issue "$n" "$want" "$@")" || return 0
  _vcs_assignee_write assign-issue "$n" "$id" "$get_fn" "$add_fn"
}

# _vcs_assignee_want <verb>
#   The policy half shared by assign-issue and assign-pr (#775), so the two
#   cannot drift: prints issues.assignee trimmed of surrounding whitespace
#   (#321), so "  " is "none" and a literal identity never reaches the
#   provider padded -- "self", or the identity to assign literally -- and
#   returns 1 when assignment is off. "none" is off silently; an explicit
#   empty value is off too (#305), never "self": clearing the key is read as
#   switching assignment off, with a one-line stderr notice.
_vcs_assignee_want() {
  local want
  want="$(cfg issues.assignee | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
  if [ -z "$want" ]; then
    echo "pipeline-vcs: $1: issues.assignee is empty -- treating it as 'none' (not assigning); remove the key for 'self'" >&2
    return 1
  fi
  [ "$(printf '%s' "$want" | tr '[:upper:]' '[:lower:]')" = "none" ] && return 1
  printf '%s\n' "$want"
}

# _vcs_unrouted_hint <verb> <n>
#   The tail of an assignment warning for an issue (#949): with claiming on,
#   Talos routes only issues assigned to the operator, so an issue left
#   unassigned does not route until someone assigns it or runs `talos.sh claim`.
#   Empty for a PR assignment, which has no such consequence.
_vcs_unrouted_hint() {
  [ "$1" = "assign-pr" ] && return 0
  printf '; Talos routes only assigned issues, so #%s will not route until it is assigned (or run: talos.sh claim %s)' "$2" "$2"
}

# _vcs_assignee_id <verb> <n> <want> [self-resolver-cmd args...]
#   The identity to assign: <want> itself, or for "self" identity.name (#560)
#   when it is set -- the login this operator claims under -- else the
#   authenticated login. Returns 1 with a stderr WARNING when "self" cannot
#   be resolved.
_vcs_assignee_id() {
  local verb="$1" n="$2" want="$3"; shift 3
  local id="$want"
  if [ "$(printf '%s' "$want" | tr '[:upper:]' '[:lower:]')" = "self" ]; then
    id="$(cfg identity.name | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
    [ -n "$id" ] || id="$(_vcs_shared_current_user fail-open "$@")"
    if [ -z "$id" ]; then
      echo "pipeline-vcs: $verb: WARNING -- could not resolve the operator identity (issues.assignee: self); #$n left unassigned$(_vcs_unrouted_hint "$verb" "$n")" >&2
      return 1
    fi
  fi
  printf '%s\n' "$id"
}

# _vcs_assignee_write <verb> <n> <id> <get-fn> <add-fn>
#   Add <id>, read the field back, and print "<verb>: #<n> assigned to <id>"
#   only when the read-back holds it. Every failure is a stderr WARNING and
#   return 0.
_vcs_assignee_write() {
  local verb="$1" n="$2" id="$3" get_fn="$4" add_fn="$5" add_err
  if ! add_err="$("$add_fn" "$n" "$id" 2>&1 >/dev/null)"; then
    echo "pipeline-vcs: $verb: WARNING -- could not assign #$n to '$id': $(printf '%s' "$add_err" | tail -1)$(_vcs_unrouted_hint "$verb" "$n")" >&2
    return 0
  fi
  if "$get_fn" "$n" 2>/dev/null | grep -qixF -- "$id"; then
    echo "$verb: #$n assigned to $id"
  else
    echo "pipeline-vcs: $verb: WARNING -- '$id' is not #$n's assignee on read-back (not assignable in this project?); left unassigned$(_vcs_unrouted_hint "$verb" "$n")" >&2
  fi
  return 0
}

# _vcs_shared_assign_pr <n> <get-fn> <add-fn> <self-resolver-cmd> [args...]
#   The assign-pr verb (#775): the same policy and provider calls as
#   assign-issue, except that a PR with another assignee gains the user next
#   to them -- <add-fn> adds, never replaces -- and a PR the user is already
#   on (case-insensitive) makes no write. Every failure is a stderr WARNING
#   and return 0, so opening or resuming a PR never stops on it.
_vcs_shared_assign_pr() {
  local n="$1" get_fn="$2" add_fn="$3"; shift 3
  local want
  want="$(_vcs_assignee_want assign-pr)" || return 0

  case "$n" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: assign-pr: WARNING -- PR number must be an integer, got '$n'; not assigned" >&2
      return 0
      ;;
  esac
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] assign-pr #$n: read the assignees; unless '$want' is one, add it and read it back"
    return 0
  fi

  local current id
  if ! current="$("$get_fn" "$n" 2>/dev/null)"; then
    echo "pipeline-vcs: assign-pr: WARNING -- could not read #$n's assignees; leaving them untouched" >&2
    return 0
  fi
  id="$(_vcs_assignee_id assign-pr "$n" "$want" "$@")" || return 0
  if grep -qixF -- "$id" <<<"$current"; then
    echo "pipeline-vcs: assign-pr: #$n already assigned to $id" >&2
    return 0
  fi
  _vcs_assignee_write assign-pr "$n" "$id" "$get_fn" "$add_fn"
}

# _vcs_shared_issue_assignees <n> <get-fn>
#   The `issue-assignees` verb (#560): the logins assigned to issue <n>, one
#   per line (nothing when unassigned), through the same per-provider read
#   assign-issue uses. Exit 1 on a bad number or a failed read -- a claim must
#   never read "unassigned" off a failed call.
_vcs_shared_issue_assignees() {
  local n="${1:-}" get_fn="$2" _ia_out
  case "$n" in
    ''|*[!0-9]*) echo "pipeline-vcs: issue-assignees: issue number must be an integer, got '$n'" >&2; return 1 ;;
  esac
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] issue-assignees #$n: read the assignees"
    return 0
  fi
  _ia_out="$("$get_fn" "$n")" || {
    echo "pipeline-vcs: issue-assignees: could not read #$n's assignees" >&2; return 1; }
  printf '%s\n' "$_ia_out" | sed '/^[[:space:]]*$/d'
}

# _vcs_shared_unassign_issue <n> <login> <get-fn> <remove-fn>
#   The `unassign-issue` verb (#560): take <login> off issue <n>, leaving any
#   other assignee. A login that is not assigned is left alone (no write). The
#   field is read back and success is reported only when <login> is gone. Exit
#   1, with a stderr WARNING, when the write fails or the read-back still shows
#   the login: the caller (a claim giving the issue up) must know.
#   stdout: "unassign-issue: #<n> unassigned <login>" or "... #<n> not assigned
#   to <login>".
_vcs_shared_unassign_issue() {
  local n="${1:-}" login="${2:-}" get_fn="$3" remove_fn="$4" _ua_cur _ua_err
  case "$n" in
    ''|*[!0-9]*) echo "pipeline-vcs: unassign-issue: issue number must be an integer, got '$n'" >&2; return 1 ;;
  esac
  if [ -z "$login" ]; then
    echo "pipeline-vcs: unassign-issue: usage: unassign-issue <n> <login>" >&2
    return 1
  fi
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] unassign-issue #$n: read the assignees; if '$login' is one, remove it and read it back"
    return 0
  fi
  _ua_cur="$("$get_fn" "$n" 2>/dev/null)" || {
    echo "pipeline-vcs: unassign-issue: WARNING -- could not read #$n's assignees; nothing changed" >&2; return 1; }
  if ! grep -qixF -- "$login" <<<"$_ua_cur"; then
    echo "unassign-issue: #$n not assigned to $login"
    return 0
  fi
  if ! _ua_err="$("$remove_fn" "$n" "$login" 2>&1 >/dev/null)"; then
    echo "pipeline-vcs: unassign-issue: WARNING -- could not unassign '$login' from #$n: $(printf '%s' "$_ua_err" | tail -1)" >&2
    return 1
  fi
  if "$get_fn" "$n" 2>/dev/null | grep -qixF -- "$login"; then
    echo "pipeline-vcs: unassign-issue: WARNING -- '$login' is still #$n's assignee on read-back" >&2
    return 1
  fi
  echo "unassign-issue: #$n unassigned $login"
}

# _vcs_shared_assignee_map <github|gitlab|azure>
#   The `list-assignees` verb's reducer (#560): a provider's open-issue listing
#   on stdin -> {"<n>": ["login", ...]} on stdout, assigned issues only. GitHub
#   items are `number` + assignees[].login and skip pull requests; GitLab `iid`
#   + assignees[].username; Azure `id` + fields.System.AssignedTo.uniqueName
#   (the form `current-user` prints). Exit 1 when stdin is not a JSON array.
_vcs_shared_assignee_map() {
  python3 -I -c '
import json, sys
kind = sys.argv[1]
try:
    items = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(items, list):
    sys.exit(1)
out = {}
for i in items:
    if not isinstance(i, dict):
        continue
    if kind == "github":
        n, who = i.get("number"), [a.get("login") for a in i.get("assignees") or [] if isinstance(a, dict)]
        if "pull_request" in i:
            continue
    elif kind == "gitlab":
        n, who = i.get("iid"), [a.get("username") for a in i.get("assignees") or [] if isinstance(a, dict)]
    else:
        n = i.get("id")
        v = (i.get("fields") or {}).get("System.AssignedTo")
        who = [v.get("uniqueName")] if isinstance(v, dict) else [v] if isinstance(v, str) else []
    who = [w for w in who if isinstance(w, str) and w]
    if isinstance(n, int) and not isinstance(n, bool) and who:
        out[str(n)] = who
print(json.dumps(out))
' "$1"
}

# _vcs_issue_number_from_url <create-issue output> -- the <n> of the last
# issue URL (recent glab versions print /-/work_items/<n>), or
# nothing, which _vcs_shared_assign_issue turns into a warning.
_vcs_issue_number_from_url() {
  printf '%s\n' "$1" | grep -oE '/(issues|-/work_items)/[0-9]+' | tail -1 | sed 's|.*/||'
}

# _vcs_mr_number_from_url <create-pr output> -- the <n> of the last
# ".../merge_requests/<n>" URL in it (glab prints the new MR's URL), or
# nothing, which _vcs_shared_assign_pr turns into a warning (#775).
_vcs_mr_number_from_url() {
  printf '%s\n' "$1" | grep -oE '/merge_requests/[0-9]+' | tail -1 | sed 's|.*/||'
}

# _vcs_shared_attempt_blocked <verb> <count> <total> <max-count> <max-total> <stage> [<test>]
#   <count> and <total> are the rounds that have run: a cap of N allows N
#   (#1688). Prints "pipeline-vcs: <verb>: BLOCKED — ..." to stderr for each
#   ceiling with no room left (total dispatches first, then per-stage
#   consecutive attempts). A replay of a recorded round passes <test> -gt: it
#   is one of those rounds, so only a ceiling it is over blocks it. Shared by
#   check-attempt and record-attempt in both adapters, so the two can no longer
#   drift on BLOCKED wording (`talos.sh` reads the count, key and cap from the
#   line). Returns 1 if either ceiling is blocked, 0 otherwise.
_vcs_shared_attempt_blocked() {
  local verb="$1" count="$2" total="$3" max_count="$4" max_total="$5" stage="$6" op="${7:--ge}"
  local blocked=false
  if [ "$total" "$op" "$max_total" ]; then
    echo "pipeline-vcs: ${verb}: BLOCKED — total dispatches (${total}) >= max_total_dispatches (${max_total})" >&2
    blocked=true
  fi
  if [ -n "$stage" ] && [ "$count" "$op" "$max_count" ]; then
    echo "pipeline-vcs: ${verb}: BLOCKED — ${stage} consecutive attempts (${count}) >= max_fix_attempts (${max_count})" >&2
    blocked=true
  fi
  [ "$blocked" = "true" ] && return 1
  return 0
}

# _vcs_shared_conflict_blocked <verb> <rounds> <max> [<test>]: the same, for
# the merge-conflict rounds and limits.max_conflict_rounds (#1688).
_vcs_shared_conflict_blocked() {
  [ "$2" "${4:--ge}" "$3" ] || return 0
  echo "pipeline-vcs: ${1}: BLOCKED — merge-conflict rounds (${2}) >= max_conflict_rounds (${3})" >&2
  return 1
}

# _vcs_attempt_message <stage> <count> <max-count> <pr-or-empty>
#   The attempt record's first line, the one a person reads (#1412). Nothing
#   reads it back: the marker line under it carries the state. <stage> is
#   `merge-conflict` for a conflict round. A refused round has no record; its
#   comment is `talos.sh`'s (#1688).
_vcs_attempt_message() {
  local stage="$1" count="$2" max_count="$3" pr="$4"
  local bt='`' ref='#' name sent under where spec=""
  local quiet="so you don't need to do anything."
  case "$PROVIDER" in gitlab | azure) ref='!' ;; esac
  case "$stage" in
    qa) name=QA ;;
    pm) name=PM ;;
    *) name="$(printf '%s' "${stage:0:1}" | tr '[:lower:]' '[:upper:]')${stage:1}" ;;
  esac

  if [ "$stage" = merge-conflict ]; then
    printf '**%s conflicts with its base branch (conflict round %s of %s).** Talos is asking the developer to merge it, %s' \
      "PR${pr:+ $ref$pr}" "$count" "$max_count" "$quiet"
    return 0
  fi

  if [ -n "$pr" ]; then
    sent="$name sent PR $ref$pr back"
    under="$sent to the developer"
    [ "$stage" != developer ] || { sent="PR $ref$pr went back to the developer"; under="$sent"; }
    # Name a comment only for a stage that posts one: a docs round (red CI), a
    # developer round (conflict, changed spec) and comments off have none.
    where="a problem such as a failed check, a merge conflict or a changed spec"
    case "$stage:$(cfg comments.enabled)" in
      qa:true | reviewer:true | security:true | adversarial:true)
        where="in the $name comment on the PR" ;;
    esac
    printf '**%s (round %s of %s).** The reason is %s. Talos is fixing it now, %s' "$under" "$count" "$max_count" "$where" "$quiet"
    return 0
  fi

  case "$stage" in pm | threat | designer) spec="The spec for this issue" ;; esac
  if [ "$stage" = threat ] || [ "$stage" = designer ]; then
    # Nothing is dispatched again on the same spec: `next` stops
    # threat-unresolved or design-unresolved.
    local missing="threat model" heading="## Threat model"
    [ "$stage" != designer ] || { missing="design"; heading="## Design"; }
    printf "**%s can't be used yet (try %s of %s).** It has no %s, so Talos waits for the spec to change. Add a %s%s%s section to the spec, then run Talos again." \
      "$spec" "$count" "$max_count" "$missing" "$bt" "$heading" "$bt"
  elif [ -n "$spec" ]; then
    printf "**%s can't be used yet (try %s of %s).** Talos is asking for a new one, %s" "$spec" "$count" "$max_count" "$quiet"
  else
    printf '**The %s stage has to run again (try %s of %s).** Talos is retrying it, %s' "$stage" "$count" "$max_count" "$quiet"
  fi
}

# _vcs_shared_record_attempt <issue-n> <stage> <post-fn> [--idempotency-key <token> | --pr <pr-n>]
#   Everything about record-attempt is provider-independent EXCEPT the actual
#   write, so this function does all of it: parses the record-attempt CLI
#   args, resolves an idempotency key (directly, or via the provider-agnostic
#   recursive `pr-head <pr-n>` call), reads prior state via the
#   provider-agnostic recursive `read-attempt` call, computes the new
#   stage/total counts, and -- unless an idempotent duplicate short-circuits
#   the write -- builds the marker body and calls `"$post_fn" <issue-n>
#   <marker-body>`, a caller-supplied function name that performs the actual
#   write and must print the created comment's URL (or the empty string on
#   failure) to stdout.
#   --conflict (stage developer): the round merges the base branch into a
#   conflicting PR (#1688). It counts against limits.max_conflict_rounds only:
#   the marker keeps the newest stage, count and total, adds conflicts=<n>, and
#   its key is "merge-conflict-<sha>".
#   A cap of N allows N rounds. A round with no room left is refused before
#   anything is posted: the BLOCKED line(s) on stderr, nothing recorded.
#   stdout: "stage=<s> count=<k> total=<t>" on success or idempotent replay
#           ("stage=developer conflicts=<c> total=<t>" with --conflict).
#   exit:   0 when the round is recorded (a replay: within the ceilings as
#           configured now); 1 on a bad/missing argument, a failed write, or
#           a refused round.
_vcs_shared_record_attempt() {
  local n="$1" stage="$2" post_fn="$3"
  shift 3
  local idem_key="" idem_key_seen=false pr_n="" conflict=false
  while [ $# -gt 0 ]; do
    case "$1" in
      --idempotency-key)
        idem_key="${2:-}"
        idem_key_seen=true
        shift 2 2>/dev/null || shift "$#"
        ;;
      --pr)
        pr_n="${2:-}"
        shift 2 2>/dev/null || shift "$#"
        ;;
      --conflict) conflict=true; shift ;;
      *) shift ;;
    esac
  done
  if [ -n "$pr_n" ] && [ "$idem_key_seen" = "true" ]; then
    echo "pipeline-vcs: record-attempt: --pr and --idempotency-key are mutually exclusive" >&2
    return 1
  fi
  if [ "$conflict" = "true" ] && [ "$stage" != developer ]; then
    echo "pipeline-vcs: record-attempt: --conflict is a developer round, got '$stage'" >&2
    return 1
  fi
  if [ -n "$pr_n" ]; then
    local pr_sha
    pr_sha="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head "$pr_n" ${REPO:+--repo "$REPO"} 2>/dev/null)" || {
      echo "pipeline-vcs: record-attempt: could not resolve head SHA for PR #$pr_n" >&2
      return 1
    }
    case "$pr_sha" in
      *[!0-9a-f]*|"")
        echo "pipeline-vcs: record-attempt: invalid SHA from pr-head: '$pr_sha'" >&2
        return 1
        ;;
    esac
    if [ "${#pr_sha}" -ne 40 ]; then
      echo "pipeline-vcs: record-attempt: SHA must be 40 hex chars, got ${#pr_sha}: '$pr_sha'" >&2
      return 1
    fi
    idem_key="${stage}-${pr_sha}"
    [ "$conflict" != "true" ] || idem_key="merge-conflict-${pr_sha}"
    idem_key_seen=true
  fi
  if [ "$idem_key_seen" = "true" ]; then
    case "$idem_key" in
      ''|*[!A-Za-z0-9._-]*)
        echo "pipeline-vcs: record-attempt: --idempotency-key must match [A-Za-z0-9._-]+, got '$idem_key'" >&2
        return 1
        ;;
    esac
  fi
  local max_stage max_total max_conflict
  max_stage="$(cfg limits.max_fix_attempts)"
  max_total="$(cfg limits.max_total_dispatches)"
  max_conflict="$(cfg limits.max_conflict_rounds)"
  # Read current state (fail-closed on parse error)
  local state
  state="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-attempt "$n" ${REPO:+--repo "$REPO"} 2>&1)"
  local rc=$?
  if [ $rc -ne 0 ]; then
    echo "pipeline-vcs: record-attempt: read-attempt failed: $state" >&2
    return 1
  fi
  # Pass through any machine-readable talos: markers from read-attempt to our
  # own stdout, then narrow state to only the parseable stage=...count=...total=
  # line (filters out both talos: markers and any stderr warnings captured via 2>&1).
  printf '%s\n' "$state" | grep '^talos:' || true
  state="$(printf '%s\n' "$state" | grep '^stage=')"
  local prev_stage prev_count prev_total prev_key conflicts
  prev_stage="$(printf '%s' "$state" | sed 's/stage=\([^ ]*\).*/\1/')"
  prev_count="$(printf '%s' "$state" | sed 's/.*count=\([0-9]*\).*/\1/')"
  prev_total="$(printf '%s' "$state" | sed 's/.*total=\([0-9]*\).*/\1/')"
  prev_key="$(printf '%s' "$state" | sed -n 's/.*key=\([^ ]*\).*/\1/p')"
  conflicts="$(printf '%s' "$state" | sed -n 's/.* conflicts=\([0-9]*\).*/\1/p')"
  conflicts="${conflicts:-0}"
  # Idempotency dedup (#172): a retry with the same stage and key as the
  # most-recent marker is already counted, so it does not post again. It
  # reprints the existing (unincremented) counts and judges them against the
  # limits in force NOW (#1151): within them it exits 0, so a PR whose cap was
  # raised gets its round; over a ceiling it prints the same BLOCKED line(s) as
  # a refused round. Only the newest marker's key is compared; a conflict key
  # names its own kind, so its marker may name any stage.
  if [ "$idem_key_seen" = "true" ] && [ -n "$prev_key" ] && [ "$prev_key" = "$idem_key" ] \
    && { [ "$conflict" = "true" ] || [ "$prev_stage" = "$stage" ]; }; then
    echo "pipeline-vcs: record-attempt: duplicate --idempotency-key '$idem_key' for stage=$stage; not posting again" >&2
    if [ "$conflict" = "true" ]; then
      printf 'stage=%s conflicts=%d total=%d\n' "$stage" "$conflicts" "$prev_total"
      _vcs_shared_conflict_blocked "record-attempt" "$conflicts" "$max_conflict" -gt
    else
      printf 'stage=%s count=%d total=%d\n' "$stage" "$prev_count" "$prev_total"
      _vcs_shared_attempt_blocked "record-attempt" "$prev_count" "$prev_total" "$max_stage" "$max_total" "$stage" -gt
    fi
    return $?
  fi
  # Refuse before anything is recorded, then compute the marker's counts.
  local new_stage="$stage" new_count=1 new_total msg_stage="$stage" msg_count msg_max="$max_stage"
  if [ "$conflict" = "true" ]; then
    _vcs_shared_conflict_blocked "record-attempt" "$conflicts" "$max_conflict" || return 1
    # A conflict round leaves the stage, its count and the total as they were.
    conflicts=$(( conflicts + 1 ))
    new_stage="${prev_stage:-$stage}" new_count="$prev_count" new_total="$prev_total"
    msg_stage=merge-conflict msg_count="$conflicts" msg_max="$max_conflict"
  else
    local ran=0
    [ "$prev_stage" != "$stage" ] || ran="$prev_count"
    _vcs_shared_attempt_blocked "record-attempt" "$ran" "$prev_total" "$max_stage" "$max_total" "$stage" || return 1
    new_count=$(( ran + 1 )) new_total=$(( prev_total + 1 ))
    msg_count="$new_count"
  fi
  # Build marker body (marker MUST be the last line of the comment).
  # conflicts=<n> appears once a conflict round ran; key=<token> only when
  # --idempotency-key or --pr supplied one.
  local suffix="" marker_body
  [ "$conflicts" -eq 0 ] || suffix=" conflicts=${conflicts}"
  [ "$idem_key_seen" != "true" ] || suffix="$suffix key=${idem_key}"
  marker_body="$(printf '%s\n<!-- talos:attempt stage=%s count=%d total=%d%s -->' \
    "$(_vcs_attempt_message "$msg_stage" "$msg_count" "$msg_max" "$pr_n")" \
    "$new_stage" "$new_count" "$new_total" "$suffix")"
  # Delegate the actual write to the adapter-supplied poster function. Its
  # exit status (not stdout emptiness) is the write-succeeded signal, because
  # the two adapters disagree on what a "successful but URL-less" write looks
  # like: gh always returns a URL on success, REST can succeed without one.
  local comment_url post_rc
  comment_url="$("$post_fn" "$n" "$marker_body")"
  post_rc=$?
  if [ "$post_rc" -ne 0 ]; then
    echo "pipeline-vcs: record-attempt: failed to post attempt marker for issue #$n" >&2
    return 1
  fi
  echo "pipeline-vcs: record-attempt: marker posted at ${comment_url:-<unknown>}" >&2
  if [ "$conflict" = "true" ]; then
    printf 'stage=%s conflicts=%d total=%d\n' "$stage" "$conflicts" "$new_total"
  else
    printf 'stage=%s count=%d total=%d\n' "$stage" "$new_count" "$new_total"
  fi
}

# _vcs_shared_check_approval_marker
#   stdin:  the same PR JSON both adapters already assemble for
#           check-approval-sha: {"headRefOid", "baseRefName",
#           "labels":[{"name":...}], "comments":[...]}. Only "labels" and
#           "comments" are read here -- headRefOid/baseRefName stay with the
#           SHA/waiver comparison (_vcs_shared_check_approval_sha, #177 slice 2).
#   env:    TRUSTED_AUTHORS, TALOS_CFG -- same contract check-approval-sha
#           has always used. VERIFY_AUTHORS, CURRENT_USER (#187) -- effective
#           trust set is TRUSTED_AUTHORS ∪ {CURRENT_USER} when
#           VERIFY_AUTHORS is not "false" and CURRENT_USER is non-empty;
#           VERIFY_AUTHORS defaults to "true" when unset. TALOS_CONTRACT_
#           APPROVAL_ENV (#178) -- APPROVAL_LABELS/VALID_ROLES, derived from
#           scripts/pipeline-contract.sh's TALOS_APPROVAL_LABELS/
#           TALOS_APPROVAL_ROLES.
#   stdout: JSON {"entries": [{"label", "role", "sha", "reason"}, ...]} in
#           APPROVAL_LABELS order, restricted to labels present on the PR --
#           for each entry exactly one of "sha"/"reason" is non-null. When no
#           approval label is present at all, stdout is instead the plain
#           diagnostic message check-approval-sha has always printed for that
#           case.
#   stderr: one `talos:marker-authors-rejected authors=<comma list>` line
#           when the trust set is enforced and at least one marker (across
#           any role) was skipped for having an untrusted author (#187).
#   exit:   0 with JSON entries when at least one approval label is present;
#           3 (no error -- a legitimate short-circuit) when no approval label
#           is present, in which case the caller should relay stdout as-is
#           and exit 0; 1 when stdin is unparseable.
_vcs_shared_check_approval_marker() {
  _vcs_shared_contract_env
  SPEC_SCRIPT_DIR="$SCRIPT_DIR" python3 -I -B -c "$(_vcs_shared_trust_py)
import json, os, re, sys

# Single source of truth: scripts/pipeline-contract.sh's TALOS_APPROVAL_LABELS
# / TALOS_APPROVAL_ROLES, passed in via TALOS_CONTRACT_APPROVAL_ENV (#178,
# "label=role" pairs) -- never hand-restate this mapping here.
APPROVAL_LABELS = {}
for _pair in os.environ.get('TALOS_CONTRACT_APPROVAL_ENV', '').split():
    _label, _role = _pair.split('=', 1)
    APPROVAL_LABELS[_label] = _role

# Fixed valid role set -- derived from APPROVAL_LABELS values, which in turn
# come only from the contract file above, never from config or API text
# (PR #68 precedent: injected text could forge an approval marker).
# Any marker whose role is not in this set is ignored (issue #128).
VALID_ROLES = set(APPROVAL_LABELS.values())

# Strict extractor: marker must be a syntactically valid talos:approval HTML comment.
MARKER_RE = re.compile(r'<!--\s*talos:approval\s+sha=([0-9a-f]+)\s+role=(\S+?)\s*-->')
# A findings comment's last line (#1673): its role is the comment's own Agent header line.
REVIEWED_RE = re.compile(r'<!--\s*talos:reviewed\s+sha=([0-9a-f]{40}|[0-9a-f]{64})\s*-->')
# The header is comments.header, as the other readers of a stage's comment take it;
# a re-stamp appends the suffix — re-stamp to it (#1722).
_pre, _, _post = (os.environ.get('TALOS_COMMENT_HEADER') or '**Agent:** {role} (talos)').partition('{role}')
AGENT_RE = re.compile(re.escape(_pre.strip()) + r'\s*([a-z0-9_-]+)\s*' + re.escape(_post.strip()) + r'(?: — re-stamp)?')

# Author trust set (#187): _vcs_shared_trust_py, the same definition
# read-attempt and the needs-owner reader use (see there for the rationale).
verify_authors, effective_trusted = load_trust()
author_check_active = author_check_enforced(verify_authors, effective_trusted)
warn_identity_refused('check-approval-sha', verify_authors, effective_trusted)
fail_open_warned = False
rejected_authors_seen = []
_config_parse_failed_cas = config_parse_failed()

try:
    data = json.load(sys.stdin)
except Exception as exc:
    print(f'pipeline-vcs: check-approval-sha: could not parse PR data: {exc}', file=sys.stderr)
    sys.exit(1)

label_names  = {lb.get('name', '') for lb in data.get('labels', [])}
raw_comments = data.get('comments', [])
gate = spec_gate(raw_comments)

# Which approval labels are present?
present = {label: role for label, role in APPROVAL_LABELS.items() if label in label_names}
active = os.environ.get('TALOS_ACTIVE_APPROVALS')
if active:
    roles = set(active.split(','))
    present = {label: role for label, role in present.items() if role in roles}
    if not present:
        print('check-approval-sha: no active approval labels present')
        sys.exit(3)

# The newest marker for a role under the gate's rules (last non-whitespace
# line, valid role, trusted author when the trust set resolved): its sha and
# that last line, or (None, None). Shared by the stale check and the evidence
# mode (#521).
def find_marker(role, verdicts=False):
    global fail_open_warned
    found = (None, None)
    for c in reversed(raw_comments):
        body   = c.get('body', '')
        author = c.get('author', {}).get('login', '') if isinstance(c.get('author'), dict) else ''

        # INVARIANT (issue #79): last-line check is unconditional — MUST precede
        # author_check_active block. Reordering these two sections silently reopens
        # the quoted-marker bypass. Do not move the lines below past author_check_active.
        # Last-line rule: strip trailing whitespace, take final newline-split segment.
        last_line = body_last_line(body)

        m = MARKER_RE.match(last_line)
        if m:
            marker_role = m.group(2)
        else:
            # --verdict-list (#1673): a talos:reviewed last line is the findings verdict of the header's role.
            m = REVIEWED_RE.match(last_line) if verdicts else None
            h = AGENT_RE.fullmatch(body.lstrip().split('\n', 1)[0].strip()) if m else None
            if not h:
                continue  # marker not on last line
            marker_role = h.group(1)
        if marker_role not in VALID_ROLES:
            # Unknown role value -- log and skip so the gate falls through to
            # the existing STALE path (fail-closed). Issue #128.
            print(
                'pipeline-vcs: check-approval-sha: ignoring marker with unknown role '
                + repr(marker_role) + ' (valid: ' + ', '.join(sorted(VALID_ROLES)) + ')',
                file=sys.stderr,
            )
            continue
        if marker_role != role:
            continue  # wrong role for this label

        # Author trust check (#187): only when verify_authors resolved a
        # non-empty effective trust set (an explicit list and/or the
        # current user).
        if author_check_active:
            if author not in effective_trusted:
                if author not in rejected_authors_seen:
                    rejected_authors_seen.append(author)
                continue  # skip; keep searching older comments
        elif verify_authors:
            # No explicit list AND no resolved identity — fail open, once
            # per invocation, exactly as an unset markers.trusted_authors
            # always has.
            if not fail_open_warned:
                print('talos:marker-authors-unverified reader=check-approval-sha')
                if _config_parse_failed_cas:
                    print(
                        'pipeline-vcs: check-approval-sha: [warn] markers.trusted_authors not configured '
                        '-- config file could not be parsed (see pipeline-config warning); '
                        'any commenter\'s marker is accepted',
                        file=sys.stderr,
                    )
                else:
                    print(
                        'pipeline-vcs: check-approval-sha: [warn] markers.trusted_authors not configured '
                        '— author check skipped',
                        file=sys.stderr,
                    )
                fail_open_warned = True
        # else: markers.verify_authors is explicitly false — silent
        # fail-open, no warning (#187 opt-out).

        if gate and MARKER_RE.match(last_line) and not gate.allows(c, role):
            continue
        found = (m.group(1), last_line)
        break
    return found

# --evidence-list (#521): one line per contract approval role, in contract
# order. present: the label is on the PR; lost: absent, but the marker under
# the rules above is the exact line post-approval writes for the PR's current
# head; missing: anything else. A lost stamp may be re-applied (post-approval
# --recover-only, which looks for that same line); a missing one never is. A
# marker the stale check would read but --recover-only would refuse (hand-made
# spacing, text after the closing arrow) is missing, so its stage re-runs
# instead of waiting on a recovery that cannot happen.
if os.environ.get('EVIDENCE_LIST') == 'true':
    head = str(data.get('headRefOid') or '')
    if not re.fullmatch(r'[0-9a-f]{40}', head):
        print('pipeline-vcs: check-approval-sha: no head SHA for the evidence read', file=sys.stderr)
        sys.exit(1)
    for label, role in APPROVAL_LABELS.items():
        if label in label_names:
            strict = gate and role != 'docs' and (gate.epoch or gate.failed(role))
            state = 'missing' if strict and not find_marker(role)[0] else 'present'
        else:
            _, line = find_marker(role)
            state = 'lost' if line == f'<!-- talos:approval sha={head} role={role} -->' else 'missing'
        print(f'evidence role={role} label={label} state={state}')
    if rejected_authors_seen:
        print('talos:marker-authors-rejected authors=' + ','.join(rejected_authors_seen), file=sys.stderr)
    sys.exit(0)

# --verdict-list (#1673): one line per contract approval role, in contract order:
# verdict role=<r> kind=approval|reviewed|none sha=<sha>, the role's newest last-line
# marker under the rules above, a talos:approval one or a talos:reviewed one
# (kind=reviewed: the role's findings). No label is read.
if os.environ.get('EVIDENCE_LIST') == 'verdict':
    for role in APPROVAL_LABELS.values():
        sha, line = find_marker(role, True)
        kind = 'none' if not sha else ('reviewed' if REVIEWED_RE.match(line) else 'approval')
        print(f'verdict role={role} kind={kind}' + (f' sha={sha}' if sha else ''))
    if rejected_authors_seen:
        print('talos:marker-authors-rejected authors=' + ','.join(rejected_authors_seen), file=sys.stderr)
    sys.exit(0)

if not present:
    # Inverse diagnostic (#146): when no approval labels are present but
    # talos:approval markers exist in comments, a stage likely posted the
    # marker without calling label-pr -- the mirror of the Case B diagnostic
    # shipped in #144/#142 for the other direction.
    no_label_marker_count = sum(
        1 for c in raw_comments
        if 'talos:approval sha=' in c.get('body', '')
    )
    if no_label_marker_count > 0:
        print(
            f'check-approval-sha: no approval labels present'
            f' (but {no_label_marker_count} approval marker(s) found in comments'
            f' - did a stage post a marker without applying its label?)'
        )
    else:
        print('check-approval-sha: no approval labels present')
    sys.exit(3)

# Strict extractor: marker must be a syntactically valid talos:approval HTML comment.
# Precompute once: does any comment contain near-miss marker text?
any_approval_text = any('talos:approval sha=' in c.get('body', '') for c in raw_comments)

entries = []
for label, role in present.items():
    # Find the most recent marker for this role (search comments newest-first).
    reason = None
    found_sha, _ = find_marker(role)

    if not found_sha:
        # Fail-closed: missing marker means the approval predates SHA stamping —
        # treat it as stale rather than assuming it is safe.
        print(f'pipeline-vcs: check-approval-sha: {label} has no SHA marker — treating as stale', file=sys.stderr)
        if any_approval_text:
            reason = 'found talos:approval text but no valid marker -- expected <!-- talos:approval sha=<40-hex-lowercase> role=<role> --> as the last non-whitespace line'
        else:
            reason = 'no SHA marker in PR comments'
    elif not re.fullmatch(r'[0-9a-f]{40}', found_sha):
        # Reject abbreviated SHAs at parse time.  An abbreviated SHA can expand to a
        # real but wrong commit (e.g. bed2e4a expands to bed2e4ae... not bed2e4a9...).
        # Stages must post the full 40-character SHA from pipeline-vcs.sh pr-head <PR>,
        # not git rev-parse HEAD, which returns whatever commit is checked out locally.
        reason = (
            f'marker SHA {found_sha!r} is not a valid 40-character commit SHA — '
            f'the {role} stage must obtain the SHA via '
            f'pipeline-vcs.sh pr-head <PR>, not git rev-parse HEAD '
            f'(which returns whatever commit is checked out locally)'
        )
        found_sha = None

    entries.append({'label': label, 'role': role, 'sha': found_sha, 'reason': reason})

# One machine-readable line per invocation (#187), never one per marker --
# a PR with several untrusted-author markers across roles would otherwise
# spam stderr with a near-duplicate line per marker.
if rejected_authors_seen:
    print('talos:marker-authors-rejected authors=' + ','.join(rejected_authors_seen), file=sys.stderr)

json.dump({'entries': entries}, sys.stdout)
sys.exit(0)
"
}

# _vcs_shared_check_approval_sha
#   stdin:  the same PR JSON both adapters assemble for check-approval-sha
#           ({"headRefOid", "baseRefName", "labels", "comments"} -- only
#           "headRefOid" and "baseRefName" are read here; the entries below
#           already carry whatever "labels"/"comments" produced).
#   env:    MARKER_ENTRIES -- stdout of _vcs_shared_check_approval_marker
#             (rc 0 case): {"entries": [{"label","role","sha","reason"}]}.
#           WAIVER_PATHS   -- merge.approval_waiver_paths config value (JSON
#             array, newline-delimited fallback, or empty for DEFAULT_WAIVER).
#           GUIDE_PATHS    -- review.guide and verify.guide, one per line (#789):
#             never waived, casefolded exact match, whatever the waiver says.
#           REPO_ROOT      -- repo root for the `git diff`/`git cat-file`
#             probes below (both adapters resolve this identically via
#             `git rev-parse --show-toplevel`; it is local-repo work, not
#             GitHub-API work, so it stays here rather than per-adapter).
#           STALE_LIST     -- "true" to additionally print one greppable
#             "stale role=<role> label=<label> sha=<marker sha>" stdout line
#             per stale entry (#590: no sha= when the marker gave no SHA that
#             exists in this repository).
#   stdout: "check-approval-sha: all approval labels are current" (plus, when
#           STALE_LIST=true and there ARE stale entries, the stale-role lines
#           instead) on success paths; STALE diagnostics go to stderr.
#   exit:   0 when every approval label is current or waived; 1 on stdin
#           parse failure, bad waiver config, or any stale/non-waivable entry.
#
# Waiver rules: a SHA-mismatched approval is stale unless every file changed
# between the marker SHA and head is covered by merge.approval_waiver_paths
# (default: *.md docs/** CHANGELOG.md *.example) AND none of the hard-coded
# non-waivable paths (scripts/**, tests/**, agents/**, skills/**,
# templates/prompts/**; at any depth: .claude/{agents,skills,commands,talos,
# rules,oracles}/**, .agents/**, .agent/**, .gemini/**, .pi/**, .codex/**, and any
# AGENTS.md, CLAUDE.md, GEMINI.md, AGENTS.override.md or CLAUDE.local.md;
# plus pipeline config filenames; all casefolded) --
# checked FIRST, before the config waiver, so config can never widen a waiver
# to cover them. The files judged are those changed since the marker plus those
# the base moved under the PR (between the marker's and the head's merge bases),
# kept only when in the PR's own three-dot diff at the marker or at the head:
# files that only arrived via a base-branch sync are excluded (#102), while a
# file reverted to the base, a deleted added file, or a conflict resolved by
# keeping the marker's copy verbatim stays judged. A failed listing at the
# marker or the head is stale; when the base-moved files cannot be listed,
# every file in the PR's own sets is judged (fail closed).
_vcs_shared_check_approval_sha() {
  python3 -I -c "
import fnmatch, json, os, subprocess, sys

# Hard-coded non-waivable: checked BEFORE the config waiver.
# The config can NEVER widen a waiver to cover these paths.
# Code (scripts/, tests/) and agent instructions (agents/, skills/,
# templates/prompts/ -- Talos's own layout, root-anchored), the runners'
# dot-directories (.claude/{agents,skills,commands,talos,rules,oracles}/, .agents/,
# .agent/, .gemini/, .pi/, .codex/ -- matched at ANY path-component boundary,
# so sub/.claude/rules/x.md counts, #431), and instruction files matched by
# basename at any depth (AGENTS.md, CLAUDE.md, GEMINI.md, AGENTS.override.md,
# CLAUDE.local.md, #428/#431) -- the instruction files are Markdown, so the
# default *.md waiver would otherwise cover them. docs/agents/ (not Talos's
# agents/) and templates/comments/** (rendered output text) stay waivable.
# Every comparison is casefolded: on a case-insensitive checkout (macOS,
# Windows) Skills/x lands in the real skills/ folder.
HARDCODED_NONWAIVABLE_PREFIXES = (
    'scripts/', 'tests/',
    'agents/', 'skills/', 'templates/prompts/',
)
HARDCODED_NONWAIVABLE_DOTDIRS = (
    '.claude/agents/', '.claude/skills/', '.claude/commands/',
    '.claude/talos/', '.claude/rules/', '.claude/oracles/', '.agents/',
    '.agent/', '.gemini/', '.pi/', '.codex/',
)
HARDCODED_NONWAIVABLE_EXACT    = (
    'talos.pipeline.yml', 'talos.pipeline.yaml', 'talos.pipeline.json',
    '.claude-pipeline.yaml', '.claude-pipeline.json',
    'pipeline.yaml', 'pipeline.json',
)
HARDCODED_NONWAIVABLE_BASENAMES = (
    'agents.md', 'claude.md', 'gemini.md',
    'agents.override.md', 'claude.local.md',
    'review.md', 'verify.md',
)
# The configured review.guide / verify.guide paths (#789): whole paths, one per
# line, so a renamed guide is never waived by *.md or docs/** either.
GUIDE_PATHS = {p.strip().casefold() for p in os.environ.get('GUIDE_PATHS', '').splitlines() if p.strip()}

# Default waiver paths -- used when the config key is absent or unparseable.
DEFAULT_WAIVER = ['*.md', 'docs/**', 'CHANGELOG.md', '*.example']

# Validation canaries: if a waiver entry matches any of these it is too broad
# (catch-all or covers non-waivable territory) and must be rejected.
# Generated to catch both basename-level and full-path-level matches.
VALIDATION_CANARIES = [
    'scripts/core.sh',      'scripts/pipeline-vcs.sh',
    'sub/dir/scripts/x.sh',
    'tests/test-vcs.sh',    'tests/run-tests.sh',
    'sub/dir/tests/y.sh',
    'talos.pipeline.yml',   'talos.pipeline.yaml',  'talos.pipeline.json',
    '.claude-pipeline.yaml', '.claude-pipeline.json',
    'pipeline.yaml',        'pipeline.json',
    'src/arbitrary.js',     'lib/main.py', 'cmd/server.go',
    'sub/dir/arbitrary.js',
]

def is_hardcoded_nonwaivable(path):
    low = path.casefold()
    for prefix in HARDCODED_NONWAIVABLE_PREFIXES:
        if low == prefix.rstrip('/') or low.startswith(prefix):
            return True
    for prefix in HARDCODED_NONWAIVABLE_DOTDIRS:
        # '/' + low + '/' so the prefix matches at the start or after any '/'.
        if '/' + prefix in '/' + low + '/':
            return True
    if low in HARDCODED_NONWAIVABLE_EXACT or low in GUIDE_PATHS:
        return True
    return os.path.basename(low) in HARDCODED_NONWAIVABLE_BASENAMES

# git diff --name-only -z: real paths, NUL-separated. Without -z git quotes
# non-ASCII, tab, newline and quote characters (core.quotePath), so
# skills/ü/SKILL.md would arrive as a quoted string and miss the prefix check.
def split_nul(out):
    return [f for f in out.split('\x00') if f]

def path_matches(path, patterns):
    base = os.path.basename(path)
    return any(fnmatch.fnmatch(base, p) or fnmatch.fnmatch(path, p) for p in patterns)

def validate_waiver_entries(entries):
    errors = []
    for entry in entries:
        for canary in VALIDATION_CANARIES:
            base = os.path.basename(canary)
            if fnmatch.fnmatch(base, entry) or fnmatch.fnmatch(canary, entry):
                errors.append(
                    f\"pipeline-vcs: ERROR: merge.approval_waiver_paths entry '{entry}'\"
                    f\" would waive '{canary}' — rejected (catch-all or covers non-waivable paths)\"
                )
                break
    return errors

# Resolve waiver paths from config (safe degradation: parse error -> defaults)
raw_waiver = os.environ.get('WAIVER_PATHS', '').strip()
if raw_waiver:
    try:
        parsed = json.loads(raw_waiver)
        if not isinstance(parsed, list):
            raise ValueError('not a list')
        waiver_entries = [str(e).strip() for e in parsed if str(e).strip()]
    except Exception:
        # Newline-delimited fallback (YAML scalar block)
        waiver_entries = [e.strip() for e in raw_waiver.splitlines() if e.strip()]
else:
    waiver_entries = DEFAULT_WAIVER

# Validate waiver config entries -- fail closed on bad config
errors = validate_waiver_entries(waiver_entries)
if errors:
    for e in errors:
        print(e, file=sys.stderr)
    sys.exit(1)

# An explicit entry under a non-waivable prefix (or naming a non-waivable
# file) is harmless -- is_hardcoded_nonwaivable wins -- but say so (#428).
for entry in waiver_entries:
    if is_hardcoded_nonwaivable(entry):
        print(
            f\"pipeline-vcs: check-approval-sha: note: merge.approval_waiver_paths entry '{entry}'\"
            ' ignored for agent-instruction paths',
            file=sys.stderr,
        )

# Parse PR data
try:
    data = json.load(sys.stdin)
except Exception as exc:
    print(f'pipeline-vcs: check-approval-sha: could not parse PR data: {exc}', file=sys.stderr)
    sys.exit(1)

head_sha = data.get('headRefOid', '').strip()
if not head_sha:
    print('pipeline-vcs: check-approval-sha: could not resolve head SHA', file=sys.stderr)
    sys.exit(1)

# Any git failure in the helpers below raises; each caller fails closed.
_own_root = os.environ.get('REPO_ROOT', '').strip() or None
def git_bytes(args, ok=(0,)):
    r = subprocess.run(['git'] + args, capture_output=True,
                       cwd=_own_root, timeout=30)
    if r.returncode not in ok:
        raise RuntimeError('git ' + args[0] + ' failed')
    return r.stdout

def git_out(*args):
    return os.fsdecode(git_bytes(list(args)))

# Three-dot diff: the files the PR itself touches at <rev> relative to
# origin/<base>. Files that arrived purely from a base-branch sync are absent
# from this set (they are already in the merge base). None when the listing
# fails: every stamp not at the head is then stale (#1463).
_own_cache = {}
def own_files_at(rev):
    if rev not in _own_cache:
        try:
            # text=True: a name that is not valid UTF-8 raises, so it fails closed.
            r = subprocess.run(
                ['git', 'diff', '--name-only', '-z', '--no-renames',
                 'origin/' + base_ref_name + '...' + rev],
                capture_output=True, text=True, cwd=_own_root, timeout=30)
            _own_cache[rev] = set(split_nul(r.stdout)) if r.returncode == 0 else None
        except Exception:
            _own_cache[rev] = None
    return _own_cache[rev]

# The files the base changed between the base commit the marker holds and the
# one the head holds (empty when they are the same commit): a conflict resolved
# by keeping the marker's copy verbatim drops the base's edit without touching
# the file between the marker and the head. Raises on any git failure; the
# caller then judges every file in the PR's own sets (fail closed).
def base_moved_files(marker_sha, head):
    old = git_out('merge-base', 'origin/' + base_ref_name, marker_sha).strip()
    new = git_out('merge-base', 'origin/' + base_ref_name, head).strip()
    if not old or not new:
        raise RuntimeError('no merge base')
    if old == new:
        return set()
    return set(split_nul(git_out('diff', '--name-only', '-z', '--no-renames', old, new)))

# With no base_ref_name no listing is tried: the filter is skipped and the full
# changed set is used.
base_ref_name = data.get('baseRefName', '').strip()
pr_own_files = own_files_at(head_sha) if base_ref_name else None

# A file both the PR and the base touched stays in the PR's own set, so a base
# merge that only appended a line to it (tests/timings.txt, CHANGELOG.md) would
# stale the approval. Skip it only when the file at the head is identical (mode
# and blob) to the file in the clean merge of the marker with the base commit
# the head already contains: then the base is the only thing that changed it. A
# file that conflicts in that merge has no clean result to compare, so it stays
# changed (#1463): a conflict resolution can move an approved hunk to another
# spot with the same context, which no patch comparison can tell apart. A file
# reverted to the base or deleted since the marker differs from that merge too.
# Any git failure keeps the file changed (fail-closed).
def changed_only_by_base(path, marker_sha, head):
    try:
        base_in_head = git_out('merge-base', 'origin/' + base_ref_name, head).strip()
        if not base_in_head:
            return False
        # merge-tree exits 1 when ANY path conflicts (CHANGELOG.md, which every PR
        # edits, nearly always does) and still writes the tree, then names the
        # conflicted paths. Every other path is judged on its own. Other exit
        # codes are real failures.
        merged_tree, *conflicted = split_nul(os.fsdecode(git_bytes(
            ['merge-tree', '--write-tree', '--no-messages', '--name-only', '-z',
             marker_sha, base_in_head], ok=(0, 1))))
        if path in conflicted:
            return False
        want = git_out('ls-tree', '-z', merged_tree, '--', path)
        got = git_out('ls-tree', '-z', head, '--', path)
        return bool(want) and want == got
    except Exception:
        return False

try:
    marker_data = json.loads(os.environ.get('MARKER_ENTRIES', '') or '{}')
except Exception:
    marker_data = {}
entries = marker_data.get('entries', [])

stale = []
for entry in entries:
    label, role = entry.get('label'), entry.get('role')
    found_sha = entry.get('sha')
    reason = entry.get('reason')

    if reason is not None:
        # Marker extraction already determined this label/role is stale
        # (no marker, unparseable marker, or an invalid-length SHA).
        stale.append((label, role, reason, None))
        continue

    if found_sha == head_sha:
        continue  # Approval is current

    # SHA mismatch -- check whether the delta is fully waivable
    repo_root = os.environ.get('REPO_ROOT', '').strip() or None
    try:
        # Probe whether the marker SHA actually exists in this repository before
        # attempting git diff.  git diff exits 128 for a missing SHA, which
        # produces a confusing error about an invalid revision range.  A missing
        # SHA is a different (and more serious) condition than a stale approval.
        probe = subprocess.run(
            ['git', 'cat-file', '-e', f'{found_sha}^{{commit}}'],
            capture_output=True, cwd=repo_root, timeout=10
        )
        if probe.returncode != 0:
            stale.append((label, role,
                f'marker SHA {found_sha} does not exist in this repository -- '
                f'the {role} stage posted an invalid SHA; it must re-run and '
                f're-post its marker using a SHA read from git, not reconstructed', None))
            continue
        if base_ref_name and pr_own_files is None:
            stale.append((label, role,
                f'cannot list the files the PR changes against origin/{base_ref_name}', found_sha))
            continue
        if base_ref_name:
            marker_own_files = own_files_at(found_sha)
            if marker_own_files is None:
                stale.append((label, role,
                    f'cannot list the files the PR changed at {found_sha} against origin/{base_ref_name}', found_sha))
                continue
            try:
                base_moved = base_moved_files(found_sha, head_sha)
            except Exception:
                # Fail closed: every own file is a candidate, so each is judged
                # by changed_only_by_base, which keeps it changed when git fails.
                base_moved = pr_own_files | marker_own_files
        result = subprocess.run(
            ['git', 'diff', '--name-only', '-z', '--no-renames', f'{found_sha}..{head_sha}'],
            capture_output=True, text=True,
            cwd=repo_root, timeout=30
        )
        if result.returncode != 0:
            raise RuntimeError(result.stderr.strip() or 'non-zero exit')
        changed = split_nul(result.stdout)
    except Exception as exc:
        # git diff failure -> treat delta as non-waivable (fail-closed)
        print(f'pipeline-vcs: check-approval-sha: git diff failed: {exc}', file=sys.stderr)
        stale.append((label, role, f'git diff failed: {exc}', found_sha))
        continue

    # Candidates: the files changed since the marker plus the files the base
    # moved under the PR. Keep those in the PR's own set at the marker or at the
    # head (a reverted or deleted file has left the head's set) to exclude
    # base-branch-only changes. A file the PR itself also touches is evaluated
    # normally -- fail-closed for same-file-touched-by-both (rule 2).
    # pr_own_files is None only without a base_ref_name: the filter is skipped.
    if pr_own_files is not None:
        own = pr_own_files | marker_own_files
        changed = changed + sorted(base_moved - set(changed))
        changed = [f for f in changed if f in own]
        changed = [f for f in changed if not changed_only_by_base(f, found_sha, head_sha)]

    # First check hard-coded non-waivable paths (checked before the config waiver -- config cannot override)
    blocked = [p for p in changed if is_hardcoded_nonwaivable(p)]
    if not blocked:
        # Then check config waiver list for remaining paths
        blocked = [p for p in changed if not path_matches(p, waiver_entries)]

    if blocked:
        stale.append((label, role,
            f'non-waivable files changed since {found_sha}: ' + ', '.join(blocked[:5]), found_sha))
    # else every changed file is waivable -- approval stands

# Each stale entry is (label, role, reason, sha): sha is the marker SHA the
# approval was earned at, or None for a marker fault (no usable SHA to diff from).
if stale:
    for label, role, reason, _sha in stale:
        print(f'pipeline-vcs: check-approval-sha: STALE {label} ({role}): {reason}', file=sys.stderr)
    if os.environ.get('STALE_LIST', '') == 'true':
        for label, role, _reason, sha in stale:
            print(f'stale role={role} label={label}' + (f' sha={sha}' if sha else ''))
    sys.exit(1)

print('check-approval-sha: all approval labels are current')
sys.exit(0)
"
}

# _vcs_shared_check_approval_run <pr-data> <stale-list true|false> <evidence true|false> <identity cmd...>
#   The back half of every provider's check-approval-sha: <pr-data> is the JSON
#   _vcs_shared_check_approval_marker reads (headRefOid, baseRefName, labels,
#   comments); <identity cmd...> prints the current user's login (see
#   _vcs_shared_reader_identity). Prints the verb's output and exits with its
#   status.
_vcs_shared_check_approval_run() {
  local pr_data="$1" stale_list_flag="$2" evidence_flag="$3"; shift 3
  local trusted_authors_cas verify_authors_cas
  trusted_authors_cas="$(cfg markers.trusted_authors)"
  verify_authors_cas="$(cfg markers.verify_authors)"
  _vcs_shared_reader_identity "$verify_authors_cas" "$@"
  local marker_out marker_rc marker_json
  marker_out="$(printf '%s' "$pr_data" | TRUSTED_AUTHORS="$trusted_authors_cas" VERIFY_AUTHORS="$verify_authors_cas" CURRENT_USER="$_RID_USER" CURRENT_USER_REFUSED="$_RID_REFUSED" TALOS_CFG="$_TALOS_CFG" EVIDENCE_LIST="$evidence_flag" TALOS_COMMENT_HEADER="$(cfg comments.header 2>/dev/null)" _vcs_shared_check_approval_marker)"
  marker_rc=$?
  if [ "$marker_rc" -eq 1 ]; then
    exit 1
  fi
  # --evidence-list (#521), --verdict-list (#1673): the per-role lines are the whole answer.
  if [ "$evidence_flag" != "false" ]; then
    printf '%s\n' "$marker_out"
    exit 0
  fi
  if [ "$marker_rc" -eq 3 ]; then
    # No approval labels present: marker_out IS the diagnostic message.
    printf '%s\n' "$marker_out"
    exit 0
  fi
  # marker_rc == 0: marker_out is zero or more machine-readable
  # `talos:...` passthrough lines followed by exactly one JSON payload
  # line -- relay the former to our own stdout (same convention
  # read-attempt/check-attempt use) and keep the latter for the waiver
  # comparison below.
  printf '%s\n' "$marker_out" | grep '^talos:' || true
  marker_json="$(printf '%s\n' "$marker_out" | grep -v '^talos:')"
  local waiver_paths repo_root
  waiver_paths="$(cfg merge.approval_waiver_paths)"
  repo_root="$(git rev-parse --show-toplevel 2>/dev/null)"
  printf '%s' "$pr_data" \
    | WAIVER_PATHS="$waiver_paths" GUIDE_PATHS="$(cfg review.guide)"$'\n'"$(cfg verify.guide)" REPO_ROOT="${repo_root:-}" MARKER_ENTRIES="$marker_json" STALE_LIST="$stale_list_flag" _vcs_shared_check_approval_sha
  exit $?
}

# _vcs_shared_check_approval <pr-n> <marker-fn> <identity cmd...> -- <flags...>
#   The whole body of every provider's check-approval-sha once its id check and
#   --dry-run are done: <marker-fn> <pr-n> prints the JSON
#   _vcs_shared_check_approval_run reads, non-zero or empty when the fetch
#   failed (exit 1, naming the PR); <identity cmd...> is the login lookup the
#   trust set resolves with; every flag after "--" is parsed in any order:
#   --stale-list, --evidence-list, --head <commit sha> (#1314); anything else
#   is ignored. --head judges the approval labels against that commit instead
#   of the PR's freshly read head; only the head is overridden (labels,
#   comments and waivers are read as ever).
_vcs_shared_check_approval() {
  local n="$1" marker_fn="$2"; shift 2
  local stale_list_flag="false" evidence_flag="false" head_override="" pr_data _require=0 _active_only=0
  local _VCS_ACTIVE _approval_head _approval_labels
  local -x TALOS_ACTIVE_APPROVALS=""
  local -a _identity=()
  while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do _identity+=("$1"); shift; done
  [ "$#" -gt 0 ] && shift
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --stale-list) stale_list_flag="true"; shift ;;
      --require-roles) _require=1; shift ;;
      --active-only) _active_only=1; shift ;;
      --evidence-list) evidence_flag="true"; shift ;;
      --verdict-list) evidence_flag="verdict"; shift ;;
      --head)
        head_override="${2:-}"
        [[ "$head_override" =~ ^[0-9a-f]{40}$ ]] || {
          echo "pipeline-vcs: check-approval-sha: --head needs a 40-hex commit sha" >&2
          exit 1
        }
        shift 2 ;;
      *) shift ;;
    esac
  done
  if [ "$((_require + _active_only))" -gt 0 ] && [ "$evidence_flag" != false ]; then
    echo "pipeline-vcs: usage: check-approval-sha <n> --require-roles [--stale-list] (not with --evidence-list or --verdict-list)" >&2
    exit 2
  fi
  pr_data="$("$marker_fn" "$n")" || pr_data=""
  if [ -z "$pr_data" ]; then
    echo "pipeline-vcs: check-approval-sha: could not fetch PR #$n data" >&2
    exit 1
  fi
  if [ -n "$head_override" ]; then
    pr_data="$(printf '%s' "$pr_data" | HEAD_OVERRIDE="$head_override" python3 -I -c '
import json, os, sys
d = json.load(sys.stdin)
d["headRefOid"] = os.environ["HEAD_OVERRIDE"]
json.dump(d, sys.stdout)')" || pr_data=""
    if [ -z "$pr_data" ]; then
      echo "pipeline-vcs: check-approval-sha: could not read PR #$n data" >&2
      exit 1
    fi
  fi
  if [ "$_require" -eq 1 ] || [ "$_active_only" -eq 1 ]; then
    _vcs_approval_snapshot "$n" "$pr_data" || exit 1
    TALOS_ACTIVE_APPROVALS="$_VCS_ACTIVE"
  fi
  if [ "$_require" -eq 1 ]; then
    local _out _rc
    _out="$(_vcs_shared_check_approval_run "$pr_data" "$stale_list_flag" "$evidence_flag" \
      ${_identity[@]+"${_identity[@]}"})"; _rc=$?
    if [ "$_rc" -ne 0 ]; then
      [ -z "$_out" ] || printf '%s\n' "$_out"
      exit "$_rc"
    fi
    _vcs_require_roles "$_approval_head" "$_approval_labels"
    exit $?
  fi
  _vcs_shared_check_approval_run "$pr_data" "$stale_list_flag" "$evidence_flag" \
    ${_identity[@]+"${_identity[@]}"}
}

# _vcs_shared_read_attempt_run <issue-n> <fetch-fn> <identity cmd...>
#   The whole body of every provider's read-attempt once its id check and
#   --dry-run are done: <fetch-fn> <issue-n> prints the issue's comments as
#   {"comments": [...]} (exit 1 naming the issue when it fails); the trust set
#   is resolved by _vi_trust_load with <identity cmd...> as the login lookup;
#   then _vcs_shared_read_attempt prints the counts.
_vcs_shared_read_attempt_run() {
  local n="$1" fetch_fn="$2" issue_data; shift 2
  issue_data="$("$fetch_fn" "$n")" || { echo "pipeline-vcs: read-attempt: could not fetch issue #$n data" >&2; exit 1; }
  _vi_trust_load "$@"
  printf '%s' "$issue_data" | _vcs_shared_read_attempt
}

# _vcs_shared_check_attempt <issue-n> <read-fn> [<stage> [--pr <pr-n>]]
#   The whole body of every provider's check-attempt once its id check and
#   --dry-run are done: <read-fn> <issue-n> prints the verb's read-attempt
#   answer. Exit 1 (with the reason) when either ceiling leaves no room for
#   another round; records nothing. With <stage> it judges the round
#   `record-attempt <stage>` would record next (the count continues at the newest
#   marker's own stage and starts at 0 at any other), so a gate can refuse before
#   spending work that record-attempt would then refuse. With --pr too, a newest
#   marker already keyed `<stage>-<head sha>` is a replay of a recorded round:
#   only a ceiling it is over refuses it.
_vcs_shared_check_attempt() {
  local n="$1" read_fn="$2" want_stage="${3:-}" pr_n="" pr_key="" pr_sha max_stage max_total state rc
  if [ "$#" -gt 3 ]; then
    if [ "$#" -eq 5 ] && [ "$4" = "--pr" ]; then pr_n="$5"; else
      echo "pipeline-vcs: check-attempt: usage: check-attempt <issue-n> [<stage> [--pr <pr-n>]]" >&2
      exit 1
    fi
  fi
  case "$want_stage" in
    *[!A-Za-z0-9._-]*) echo "pipeline-vcs: check-attempt: stage may only use letters, digits, '.', '_' and '-', got '$want_stage'" >&2; exit 1 ;;
  esac
  if [ -n "$pr_n" ]; then
    pr_sha="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head "$pr_n" ${REPO:+--repo "$REPO"} 2>/dev/null)" || pr_sha=""
    case "$pr_sha" in
      *[!0-9a-f]* | "") echo "pipeline-vcs: check-attempt: could not resolve head SHA for PR #$pr_n" >&2; exit 1 ;;
    esac
    pr_key="${want_stage}-${pr_sha}"
  fi
  max_stage="$(cfg limits.max_fix_attempts)"
  max_total="$(cfg limits.max_total_dispatches)"
  state="$("$read_fn" "$n" 2>&1)"
  rc=$?
  if [ $rc -ne 0 ]; then
    echo "pipeline-vcs: check-attempt: read-attempt failed: $state" >&2
    exit 1
  fi
  # Pass through any machine-readable talos: markers from read-attempt to our
  # own stdout, then narrow state to only the parseable stage=...count=...total=
  # line (filters out both talos: markers and any stderr warnings captured via 2>&1).
  printf '%s\n' "$state" | grep '^talos:' || true
  state="$(printf '%s\n' "$state" | grep '^stage=')"
  local cur_stage cur_count cur_total
  cur_stage="$(printf '%s' "$state" | sed 's/stage=\([^ ]*\).*/\1/')"
  cur_count="$(printf '%s' "$state" | sed 's/.*count=\([0-9]*\).*/\1/')"
  cur_total="$(printf '%s' "$state" | sed 's/.*total=\([0-9]*\).*/\1/')"
  local op=-ge
  if [ -n "$want_stage" ]; then
    local cur_key
    cur_key="$(printf '%s' "$state" | sed -n 's/.*key=\([^ ]*\).*/\1/p')"
    if [ -n "$pr_key" ] && [ "$cur_stage" = "$want_stage" ] && [ "$cur_key" = "$pr_key" ]; then
      op=-gt  # a replay of a recorded head: counted already
    elif [ "$cur_stage" != "$want_stage" ]; then
      cur_count=0
    fi
    cur_stage="$want_stage"
  fi
  if ! _vcs_shared_attempt_blocked "check-attempt" "$cur_count" "$cur_total" "$max_stage" "$max_total" "$cur_stage" "$op"; then
    exit 1
  fi
  echo "pipeline-vcs: check-attempt: ok (stage=$cur_stage count=$cur_count total=$cur_total; max_stage=$max_stage max_total=$max_total)"
  exit 0
}

# _vcs_shared_validate_stage <issue-n> <stage> [<id-check-fn>]
#   record-attempt's argument guards, in the order every provider applies them:
#   a missing number, a missing stage, <id-check-fn> record-attempt <issue-n>
#   (the provider's numeric-id check, when it has one), then a stage outside
#   [A-Za-z0-9._-] (it would corrupt the marker line). Returns 1 with the
#   message on stderr; 2 (a usage error) for a stage outside the known roles.
_vcs_shared_validate_stage() {
  local n="$1" stage="$2" id_check_fn="${3:-}"
  [ -n "$n" ]     || { echo "pipeline-vcs: record-attempt: missing issue number" >&2; return 1; }
  [ -n "$stage" ] || { echo "pipeline-vcs: record-attempt: missing stage argument" >&2; return 1; }
  [ -z "$id_check_fn" ] || "$id_check_fn" record-attempt "$n" || return 1
  case "$stage" in
    *[!A-Za-z0-9._-]*) echo "pipeline-vcs: record-attempt: stage may only use letters, digits, '.', '_' and '-', got '$stage'" >&2; return 1 ;;
  esac
  # A stage read-attempt would refuse (KNOWN_STAGES, from TALOS_ROLES) must not
  # be recorded: the marker would make every later record-attempt fail on its
  # read (#1046). A usage error, exit 2, before anything is read or posted.
  _vcs_shared_contract_env
  case " $TALOS_CONTRACT_ROLES_ENV " in
    *" $stage "*) ;;
    *) echo "pipeline-vcs: record-attempt: unknown stage \"$stage\" (known: $TALOS_CONTRACT_ROLES_ENV)" >&2; return 2 ;;
  esac
}

# _vcs_is_github -- true for the one GitHub implementation, whichever
# transport (vcs.provider github or github-api) serves it.
_vcs_is_github() {
  [ "$PROVIDER" = "github" ] || [ "$PROVIDER" = "github-api" ]
}

# _vcs_shared_check_pr_files (#177 slice 3)
#   stdin:  the PR's changed file paths, one per line. Both adapters fetch
#           this via their paginated `pr-files` mechanism (_gh_pages)
#           BEFORE calling this function, and that fetch already exits 1
#           (printing nothing) on failure -- so empty stdin here always means
#           "0 changed files", never "fetch failed". Fail-closed-on-fetch-
#           failure therefore lives at the call site, not in this function.
#   env:    CONFIGURED -- merge.forbidden_files config value (raw string).
#           REPLACE    -- merge.forbidden_files_replace config value.
#           ALLOW      -- merge.forbidden_files_allow config value.
#   stdout: a `talos:` transparency marker naming the active pattern count
#           and whether built-in defaults are in force (always), then either
#           a one-line pass confirmation or a fail banner plus one indented
#           path per offending file.
#   exit:   0 when no changed file matches an active pattern; 1 when an
#           allow-list entry is too broad for the active deny patterns
#           (fail-closed on bad config) or when >=1 forbidden file matched.
#
# _vcs_shared_forbidden_patterns
#   (#262 security-review follow-up) Single source of truth for the built-in
#   merge.forbidden_files default list -- factored out of
#   _vcs_shared_check_pr_files so pipeline-mergebase.sh's merge.union_paths
#   cross-check (exposed via the forbidden-files-patterns verb below) reuses
#   the SAME list rather than hand-duplicating it, so there is exactly one
#   definition.
#   env:    CONFIGURED -- merge.forbidden_files config value (raw string).
#           REPLACE    -- merge.forbidden_files_replace config value.
#   stdout: the effective forbidden-files patterns, one per line -- built-in
#           defaults unioned with CONFIGURED, unless REPLACE=true (then
#           CONFIGURED replaces the defaults wholesale).
#
# Built-in defaults — always active unless merge.forbidden_files_replace: true.
# #61 fix: merge.forbidden_files UNIONs with these defaults rather than
# replacing them wholesale, closing the silent neutering attack surface.
# .netrc and _netrc are LITERAL patterns (no glob chars); they generate
# canaries as of #76 (PR #90, commit b1d3199), so wildcard allow entries
# that match them are rejected. Deferral from issue #78 is resolved.
# #436 credential-file defaults, each matched at any depth (basename or path):
#   .npmrc, .pypirc          package-registry auth tokens
#   .git-credentials         plaintext git credential-store file
#   credentials.json, *-credentials.json, *_credentials.json
#                            cloud/service-account key files; deliberately NOT
#                            *credentials*.json, which would also refuse
#                            credentials-schema.json
#   .aws/credentials         AWS shared credentials (bare + nested: fnmatch's
#   */.aws/credentials       '*' crosses '/', so the second form is the nested one)
#   .docker/config.json      registry auth in the Docker client config
#   */.docker/config.json    (nested form, same reason)
# Every consumer matches case-insensitively (fnmatchcase on lowercased text), so
# .ENV and Credentials.JSON are caught too.
_vcs_shared_forbidden_patterns() {
  local _BUILTIN_DEFAULTS='.env
.env.*
*.pem
*.key
*.p12
*.pfx
*.secrets
secrets.*
*id_rsa*
*id_ecdsa*
*id_ed25519*
*id_dsa*
*.ppk
*.jks
*.keystore
*.pkcs12
*.kdbx
*.ovpn
.netrc
_netrc
.npmrc
.pypirc
.git-credentials
credentials.json
*-credentials.json
*_credentials.json
.aws/credentials
*/.aws/credentials
.docker/config.json
*/.docker/config.json'
  if [ -n "$CONFIGURED" ] && [ "$REPLACE" = "true" ]; then
    printf '%s\n' "$CONFIGURED"
  elif [ -n "$CONFIGURED" ]; then
    printf '%s\n%s\n' "$_BUILTIN_DEFAULTS" "$CONFIGURED"
  else
    printf '%s\n' "$_BUILTIN_DEFAULTS"
  fi
}

# _vcs_shared_check_pr_body (#831): the PR body on stdin, checked for the two
# sections a developer PR carries. A section is present when some line, once its
# leading `#`, `*`, `-`, `>` and spaces are stripped, starts with `Positive
# controls` or `AC to test map` (`AC-to-test map` too), any case, followed by a
# colon or the end of the line, and has text on that line after the colon or on
# the next non-blank line (a line that is itself a section label is not text).
# One stderr line per missing section; exit 1 when any is missing, 0 otherwise.
# It reads no config and no checklist file: the caller decides whether to ask.
_vcs_shared_check_pr_body() {
  python3 -I -c '
import re, sys
lines = sys.stdin.read().splitlines()
marks = " \t#*->"
SECTIONS = (("positive-control list", r"positive controls"),
            ("AC to test map", r"ac[ -]to[ -]test map"))
def label(line):
    t = line.lstrip(marks)
    for name, pat in SECTIONS:
        m = re.match(r"(?:%s)[*_ \t]*(?::(.*))?$" % pat, t, re.I)
        if m:
            return name, (m.group(1) or "")
    return None
def has_text(t):
    return bool(t.strip(" \t*>#-"))
missing = []
for name, _pat in SECTIONS:
    ok = False
    for i, line in enumerate(lines):
        hit = label(line)
        if not hit or hit[0] != name:
            continue
        if has_text(hit[1]):
            ok = True
            break
        for nxt in lines[i + 1:]:
            if not nxt.strip():
                continue
            ok = label(nxt) is None and has_text(nxt)
            break
        if ok:
            break
    if not ok:
        missing.append(name)
for name in missing:
    sys.stderr.write("check-pr-body: missing %s\n" % name)
sys.exit(1 if missing else 0)
'
}

# _vcs_shared_forbidden_judge <gate|paths> -- the ONE rule that says whether a
# changed path is forbidden: for check-pr-files (`gate`) and, through the
# forbidden-files-judge verb, for what pipeline-worktree.sh commits, pushes or
# saves (`paths`, #1681).
#   env:    PATTERNS -- the deny patterns (_vcs_shared_forbidden_patterns).
#           ALLOW    -- merge.forbidden_files_allow config value.
#   gate:   newline-separated paths on stdin, a verdict for people on stdout;
#           exit 1 for a forbidden path or an allow list that is refused.
#   paths:  NUL-terminated paths on stdin; on stdout `judged=<how many>` and then
#           the forbidden ones, NUL-terminated too. An allow list that is refused
#           is named on stderr and allows nothing. Exit 1 without deny patterns.
# A path is stripped of outer blanks, and one that holds line breaks is forbidden
# when any of its lines is, as the gate reads its list.
#
# merge.forbidden_files_allow -- explicit exclusions, checked BEFORE the deny
# patterns. Added 2026-08-22: the default `.env.*` correctly guards real dotenv
# files but over-matches a committed `.env.example` template, which is the file
# developers copy to `.env` before `docker compose up`. Without an allow list the
# only way to permit the template is to drop `.env.*` entirely and lose protection
# for `.env.local`, `.env.production`, etc.
# Semantic allow-list validation: reject any entry that would exempt a canary path
# derived from the active deny patterns. Character-stripping is whack-a-mole --
# entries like *[!x]* or [a-z]* bypass a strip-* check; matching canaries with the
# SAME fnmatch rule the gate uses is the only complete fix. Fail closed: any
# validation error or unexpected exception must exit non-zero.
_vcs_shared_forbidden_judge() {
  python3 -I -c '
import fnmatch, os, re, sys

mode = sys.argv[1]
patterns = [p.strip() for p in os.environ["PATTERNS"].splitlines() if p.strip()]
allow    = [a.strip() for a in os.environ.get("ALLOW", "").splitlines() if a.strip()]
if mode == "paths" and not patterns:
    sys.exit("pipeline-vcs: forbidden-files-judge: no deny pattern is configured")

def matches(path, globs):
    # Case-insensitive (#436): .ENV and Credentials.JSON are as secret as the lowercase forms.
    base = os.path.basename(path).lower()
    return any(fnmatch.fnmatchcase(base, g.lower()) or fnmatch.fnmatchcase(path.lower(), g.lower()) for g in globs)

def pat_to_literal(pat):
    # Replace bracket expressions ([abc], [!abc]) then remaining glob chars with x
    # so the result is a plain filename that the deny pattern was written to match.
    s = re.sub(r"\[[^\]]*\]", "x", pat)
    return s.replace("*", "x").replace("?", "x")

# Build canary paths from the active deny patterns so the check stays correct if
# defaults change. Three forms per pattern:
#   root      -- bare filename         catches bare globs like * and [a-z]*
#   nested    -- sub/dir/<name>        catches */* and **/*
#   prefixed  -- config/<name>         catches config/* (path check, not basename)
# Build canaries from ALL deny patterns -- wildcard and literal alike. Three
# forms per pattern (root, sub/dir/, config/) test allow globs along all path
# dimensions. Canaries from a LITERAL deny pattern carry a src_literal tag so
# that an allow entry which is an EXACT string match for that pattern is still
# permitted as a deliberate operator override (e.g. allowing ".env" when ".env"
# is a deny pattern). A wildcard allow entry (e.g. "*.env" or "?env") that
# happens to match a literal-pattern canary is REJECTED -- it is not an explicit
# operator decision.
canaries = []  # list of (canary_path, src_literal_or_None)
for pat in patterns:
    # A literal deny pattern (no glob chars) IS its canary.
    src = None if re.search(r"[*?\[\]]", pat) else pat
    lit = src or pat_to_literal(pat)
    if lit:
        canaries += [(lit, src), ("sub/dir/" + lit, src), ("config/" + lit, src)]

# #64 fix: when canary generation yields an empty set (all-literal deny list),
# fall back to built-in canaries so the validator is never vacuous.
# An empty canary set must NEVER mean every allow entry is permitted.
if not canaries:
    canaries = [(d + n, None) for n in ("x.env", "x.pem") for d in ("", "sub/dir/", "config/")]

errors = []
for entry in allow:
    for canary, src in canaries:
        # Exact literal override: the operator deliberately listed the guarded filename.
        if (src is None or entry != src) and matches(canary, [entry]):
            errors.append("pipeline-vcs: ERROR: merge.forbidden_files_allow entry \x27%s\x27 would exempt \x27%s\x27 \u2014 rejected" % (entry, canary))
            break  # one error per entry is sufficient
if errors:
    sys.stderr.buffer.write(("\n".join(errors) + "\n").encode("utf-8", "surrogateescape"))
    if mode == "gate":
        sys.exit(1)
    allow = []

def forbidden(path):
    lines = [l.strip() for l in re.split(r"[\r\n]", path)]
    return any(l and not matches(l, allow) and matches(l, patterns) for l in lines)

text = sys.stdin.buffer.read().decode("utf-8", "surrogateescape")
paths = [p for p in text.split("\0" if mode == "paths" else "\n") if p]
bad = [p for p in paths if forbidden(p)]
if mode == "paths":
    out = "".join(p + "\0" for p in ["judged=%d" % len(paths)] + bad)
elif bad:
    out = "FORBIDDEN FILES in PR \u2014 human review required before merge:\n" + "".join("  %s\n" % p.strip() for p in bad)
else:
    out = "no forbidden files [%s patterns: defaults=%s]\n" % (os.environ.get("PAT_COUNT", "0"), os.environ.get("DEFAULTS_ACTIVE", "in-force"))
sys.stdout.buffer.write(out.encode("utf-8", "surrogateescape"))
sys.exit(1 if bad and mode == "gate" else 0)
' "$1"
}

_vcs_shared_check_pr_files() {
  local _patterns _defaults_active
  _patterns="$(_vcs_shared_forbidden_patterns)"
  if [ -n "$CONFIGURED" ] && [ "$REPLACE" = "true" ]; then
    # Explicit opt-out: operator acknowledged they want replacement behaviour.
    echo "pipeline-vcs: WARNING: merge.forbidden_files_replace=true — built-in secret-protection defaults are SUPPRESSED; only configured patterns are active" >&2
    _defaults_active="replaced"
  else
    _defaults_active="in-force"
  fi
  # Transparency markers — always emitted on stdout so every run record is
  # auditable. Values are fixed literals or integers — never interpolated from
  # config text (guards against marker-injection via a crafted config value).
  local _pat_count
  _pat_count="$(printf '%s\n' "$_patterns" | grep -c '[^[:space:]]')" || _pat_count=0
  grep -qE '^[0-9]+$' <<<"$_pat_count" || _pat_count=0
  printf 'talos:forbidden-files-active patterns=%d defaults=%s\n' "$_pat_count" "$_defaults_active"
  [ "$_defaults_active" = "replaced" ] && \
    printf 'talos:forbidden-files-defaults-replaced patterns=%d\n' "$_pat_count"
  PATTERNS="$_patterns" PAT_COUNT="$_pat_count" DEFAULTS_ACTIVE="$_defaults_active" _vcs_shared_forbidden_judge gate
}

# GitLab flavor (#303) shared by _vcs_shared_check_closing_keyword,
# its sibling scan and _vcs_shared_find_pr: a closing keyword from GitLab's
# default issue_closing_pattern, an optional colon, whitespace, then a
# list. GitLab closes every reference in a list after one keyword --
# `Closes #1, #2 and #3`, `Closes issues #1 #2` -- so the target reference
# may follow other references (#N, group/proj#N or an .../issues/N URL),
# each with an optional `issue(s)` word and separated by spaces, a comma or
# `and`, as in GitLab's own pattern (spaces only, so a list never spans
# lines).
# Cost bound (the scan is linear): re.search tries a match at every
# position, but a match can only start on a keyword followed (after an
# optional colon) by WHITESPACE -- GitLab requires the space too, so
# `Fixes#42` and `Closes:#42` never close. No list item or separator holds
# such a keyword -- items end in a digit and hold no whitespace, separators are
# spaces, commas and `and` -- so a list stops before the next keyword, the
# lists of two keyword starts never overlap, and every character is walked
# from at most one keyword. Within one start every piece matches a given
# text one way only: items end on (?!\d), URL segments cannot contain `/`
# (one URL never swallows the next `https://`), and the separator is
# `(?: *,)? *(?:and +)?` rather than GitLab's ambiguous ` *,? *`, which
# splits each space run two ways. As a hard backstop that does not rely on
# that argument, a list holds at most 32 references before the target and
# callers scan only the first _VCS_GITLAB_SCAN_CAP characters of a
# description, so even an adversarial body costs at most 65536 starts x 33
# items. (Before this, a keyword needed no whitespace, so every `fix` in
# `fix#1 fix#1 ...` started a match that re-walked the rest of the list:
# quadratic, 2.9 s at 24 KB.)
# Interpolated into the python regex source as a raw string: keep it free
# of single quotes. The matching host_pat pins a /-/issues/N URL to the
# project's host; when the host is unknown (vcs.repo carries none and the
# origin remote has none either, or only an ssh alias -- see _gl_repo_host)
# any host still counts, as before, since there is nothing to compare
# against.
_VCS_GITLAB_CLOSING_PREFIX='(?:clos(?:e[sd]?|ing)|fix(?:e[sd]|ing)?|resolv(?:e[sd]?|ing)|implement(?:s|ed|ing)?):?\s+(?:(?:issues? +)?(?:(?:[\w.-]+(?:/[\w.-]+)*)?#\d+(?!\d)|https?://[^\s,/]+(?:/[^\s,/]+)*?/issues/\d+(?!\d))(?: *,)? *(?:and +)?){0,32}?(?:issues? +)?'
_VCS_GITLAB_SCAN_CAP=65536

# _vcs_shared_check_closing_keyword <issue_n> <pr_number> <pr_ref> <siblings-fetch-fn> [flavor] [host]
#   (#177 slice 4) Exit 0 when safe to merge; exit 1 when the candidate PR's
#   body (read from stdin) carries a closing keyword for <issue_n> AND
#   another OPEN PR still references the same issue (an unmerged sibling
#   from a multi-PR issue). See Rule 6 in the CLI usage comment near the top
#   of this file.
#
#   stdin:  the candidate PR's raw body text.
#   args:   issue_n           -- issue number the candidate PR claims to close.
#           pr_number         -- the candidate PR's own number (excluded from
#                                 the sibling scan; falls back to pr_ref in
#                                 the diagnostic message when empty).
#           pr_ref            -- the original PR ref argument (branch name or
#                                 number) the verb was invoked with -- used
#                                 only as a diagnostic fallback label.
#           siblings-fetch-fn -- caller-supplied function name, invoked with
#                                 no arguments ONLY when a closing keyword is
#                                 present (preserves the original lazy fetch:
#                                 no sibling-list API call when there is
#                                 nothing to gate on). Must print a JSON
#                                 array of open PRs, each with number, state,
#                                 title, headRefName and body, and exit 0
#                                 when that list is complete; exit
#                                 $_VCS_SIBLINGS_CAPPED when it is only the
#                                 part below a hard cap (#319); or exit any
#                                 other non-zero on fetch failure.
#           flavor            -- optional, default "github". "gitlab" (#303)
#                                 widens the keywords to GitLab's default
#                                 issue_closing_pattern (adds closing/fixing/
#                                 resolving and implement[s|ed|ing], optional
#                                 colon), accepts a comma/"and" list after
#                                 one keyword (`Closes #1, #2 and #3` closes
#                                 all three, as on GitLab) and the URL form
#                                 to a same-project
#                                 https://<host>/<repo>/-/issues/N. Only
#                                 the first _VCS_GITLAB_SCAN_CAP characters
#                                 of each body are scanned. The github
#                                 regexes are unchanged.
#           host              -- optional, gitlab flavor only: the project's
#                                 host. When set, a /-/issues/N URL counts
#                                 only on that host; empty = any host.
#   env:    REPO -- "owner/name", scopes the #N / owner/repo#N / URL
#                    reference forms to the current repository. A missing
#                    REPO is an adapter-side "can we even ask" guard (fail
#                    open before calling this function) -- not shared logic.
#   stdout: nothing on the common paths; a `talos:closing-keyword-unverified`
#           marker when the keyword scan fails (reason=keyword-scan-failed),
#           the sibling fetch fails or returns something this function cannot
#           parse, or when a capped list shows no sibling (reason=siblings-
#           capped: a sibling may sit past the cap, so a human must check).
#   exit:   0 with no marker is a verified answer (no closing keyword, no open
#           siblings); 0 with a marker is a skipped check, which `talos.sh gate
#           merge` turns into a wait (siblings-capped: a block); 1 blocked by
#           an open sibling.
#
# NOTE (#221, filed 2026-09-08): a sibling is currently counted whenever its
# title/body mentions #<issue_n> in ANY form (Closes, Part of, an unrelated
# comment, ...). #221 wants siblings counted only when their own body has a
# closing keyword or a literal "Part of #N" -- tightening `body_pat` in the
# sibling-scan block below (or wrapping it in a `closing_or_part_of` check)
# is the entire fix. This slice intentionally leaves that behaviour
# unchanged.
# _vcs_shared_sibling_blocked <pr> <siblings> <claim> <remedy> (#304)
#   The one sibling-gate diagnostic (stderr), shared by
#   _vcs_shared_check_closing_keyword and the link-based azure gate so the
#   wording cannot drift. <siblings> is already formatted ("11 #12").
_vcs_shared_sibling_blocked() {
  echo "pipeline-vcs: check-closing-keyword: PR #$1 $3 but open sibling PR(s) still reference the same issue: #$2 — merge the siblings first, or $4" >&2
}

# A sibling fetch exits with this status when it printed only the part of
# the open-PR list below a hard cap (#319). The gate still blocks on a
# sibling it saw, but never reads "none seen" as "none open".
_VCS_SIBLINGS_CAPPED=3

# _vcs_shared_siblings_capped <pr> <issue> (#319): the capped-list outcome
# (stderr warning + fixed-literal marker), shared with the azure gate.
_vcs_shared_siblings_capped() {
  echo "pipeline-vcs: check-closing-keyword: the open-PR list hit its cap, so a sibling of #$2 may be missing -- check the open PRs by hand before merging" >&2
  echo "talos:closing-keyword-unverified pr=$1 issue=$2 reason=siblings-capped"
}

# _vcs_shared_body_closes_issue <issue_n> [flavor] [host] (#822)
#   The one keyword scan: reads a PR body on stdin and prints `yes` when it
#   carries a closing keyword for <issue_n>, `no` when it does not, and
#   nothing (a failed scan) otherwise. env: REPO scopes the reference forms.
#   flavor / host: see _vcs_shared_check_closing_keyword. Shared by
#   check-closing-keyword and pr-closes-issue so there is one regex.
_vcs_shared_body_closes_issue() {
  local issue_n="$1" flavor="${2:-github}" host="${3:-}"

  # Check for a closing keyword for #<issue_n> in the PR body.
  # Patterns (case-insensitive):
  #   close/closes/closed/fix/fixes/fixed/resolve/resolves/resolved
  #   followed by optional whitespace and then one of:
  #     #N              — bare, implicitly current repo (unmodified)
  #     repo#N          — single-segment, no slash (unmodified)
  #     owner/repo#N    — scoped to current repo (case-insensitive)
  #     GH-N            — case-insensitive; left-guard prevents digit-prefix collision
  #     https://github.com/<owner>/<repo>/issues/N  — scoped to current repo
  python3 -I -c "
import re, sys
body = sys.stdin.read()
n    = sys.argv[1]
repo = sys.argv[2]   # owner/name — already stripped of .git suffix, passed from \$REPO
# Closing keywords (case-insensitive)
kw = r'(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)'
gitlab = sys.argv[3] == 'gitlab'
if gitlab:
    kw = r'$_VCS_GITLAB_CLOSING_PREFIX'
    body = body[:$_VCS_GITLAB_SCAN_CAP]
    host_pat = (re.escape(sys.argv[4]) + r'(?::\d+)?') if sys.argv[4] else r'[^/\s]+'
# Resolve owner and repo name for repo-scoped patterns (case-insensitive).
repo_lc = repo.lower()
if '/' in repo_lc:
    _owner_lc, _name_lc = repo_lc.split('/', 1)
else:
    _owner_lc = repo_lc; _name_lc = repo_lc
owner_esc = re.escape(_owner_lc)
name_esc  = re.escape(_name_lc)
n_esc = re.escape(n)
# Reference forms:
#   1. Hash forms — unified with boundary to prevent mid-token matches:
#      (?<!\w)(?<!/) ensures the engine cannot start a match in the middle of
#      a foreign owner/repo token (e.g. the 'repo' segment of 'other/repo#N').
#      Alternation (tried left-to-right):
#        a. owner/repo#N — must match current repo exactly (case-insensitive)
#        b. repo#N — single-segment (no slash), implicitly current-server; unscoped
#        c. #N — bare form (empty prefix)
#   2. GH-N  case-insensitive; left-guard prevents digit-prefix collision
#   3. URL — scoped to current repo (case-insensitive on owner/name)
ref_hash = (
    r'(?<!\w)(?<!/)(?:'
    + r'(?i:' + owner_esc + r'/' + name_esc + r')'   # 1a: owner/repo#N (scoped)
    + r'|[A-Za-z0-9_.-]+'                              # 1b: repo#N (single-segment)
    + r'|'                                              # 1c: bare #N (empty prefix)
    + r')#' + n_esc + r'(?!\d)'
)
ref_gh  = r'(?<![0-9])[Gg][Hh]-' + n_esc + r'(?!\d)'
ref_url = (r'https://github\.com/(?i:' + owner_esc + r'/' + name_esc + r')'
           + r'/issues/' + n_esc + r'(?!\d)')
if gitlab:
    ref_url = (r'https?://' + host_pat + r'/(?i:' + owner_esc + r'/' + name_esc + r')'
               + r'(?:/-)?/issues/' + n_esc + r'(?!\d)')
ref = r'(?:' + ref_hash + r'|' + ref_gh + r'|' + ref_url + r')'
pattern = (kw if gitlab else kw + r'\s+') + ref
if re.search(pattern, body, re.IGNORECASE):
    print('yes')
else:
    print('no')
" "$issue_n" "$REPO" "$flavor" "$host" 2>/dev/null
}

# _vcs_shared_pr_closes_issue <issue_n> [flavor] [host] (#822): the answer of
# `pr-closes-issue` for a PR body on stdin: `closes` or `part-of` on stdout. A
# scan that answered neither is exit 2 with nothing on stdout (fail closed).
_vcs_shared_pr_closes_issue() {
  local _has
  _has="$(_vcs_shared_body_closes_issue "$@")"
  case "$_has" in
    yes) echo closes ;;
    no) echo part-of ;;
    *)
      echo "pipeline-vcs: pr-closes-issue: could not scan the PR body for a closing keyword -- unverified" >&2
      exit 2
      ;;
  esac
}

# _vcs_shared_json_text_field <field> (#822): a JSON object on stdin; prints its
# string <field> (null or absent is the empty string, as for an empty PR body)
# and exits 2 for anything that is not an object or holds a non-string.
_vcs_shared_json_text_field() {
  python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    sys.exit(2)
v = d.get(sys.argv[1]) if isinstance(d, dict) else 0
if v is None:
    v = ""
if not isinstance(v, str):
    sys.exit(2)
sys.stdout.write(v)
' "$1"
}

# _vcs_pr_closes_unreadable <pr> (#822): the one stderr line for a PR whose body
# could not be read; the caller exits 2.
_vcs_pr_closes_unreadable() {
  echo "pipeline-vcs: pr-closes-issue: could not read PR #$1 -- unverified" >&2
}

_vcs_shared_check_closing_keyword() {
  local issue_n="$1" pr_number="$2" pr_ref="$3" siblings_fetch_fn="$4" flavor="${5:-github}" host="${6:-}"
  local pr_body has_closing
  pr_body="$(cat)"
  has_closing="$(printf '%s' "$pr_body" | _vcs_shared_body_closes_issue "$issue_n" "$flavor" "$host")"

  # No closing keyword → nothing to check. A scan that answered neither word
  # is not "no": say so, so the gate waits instead of reading it as clean.
  case "$has_closing" in
    yes) ;;
    no) return 0 ;;
    *)
      echo "pipeline-vcs: check-closing-keyword: could not scan the PR body for a closing keyword — skipping check" >&2
      echo "talos:closing-keyword-unverified pr=${pr_number:-$pr_ref} issue=$issue_n reason=keyword-scan-failed"
      return 0 ;;
  esac

  # Closing keyword found. Fetch open PRs for this issue (lazily -- only now
  # that we know we need them) and filter out the current PR by number.
  local siblings_json fetch_rc=0
  siblings_json="$("$siblings_fetch_fn")" || fetch_rc=$?
  if [ -z "$siblings_json" ] || { [ "$fetch_rc" -ne 0 ] && [ "$fetch_rc" -ne "$_VCS_SIBLINGS_CAPPED" ]; }; then
    echo "pipeline-vcs: check-closing-keyword: could not fetch open PR list — skipping sibling check" >&2
    echo "talos:closing-keyword-unverified pr=${pr_number:-$pr_ref} issue=$issue_n reason=sibling-fetch-failed"
    return 0
  fi

  # Find open siblings (any PR referencing #N in branch/title/body, excluding this PR).
  local sibling_result
  sibling_result="$(printf '%s' "$siblings_json" | python3 -I -c "
import json, re, sys
n    = sys.argv[1]
self = sys.argv[2]
repo = sys.argv[3]   # owner/name — passed from \$REPO, same as has_closing block
# Resolve repo components for scoped matching (case-insensitive).
repo_lc = repo.lower()
if '/' in repo_lc:
    _owner_lc, _name_lc = repo_lc.split('/', 1)
else:
    _owner_lc = repo_lc; _name_lc = repo_lc
owner_esc = re.escape(_owner_lc)
name_esc  = re.escape(_name_lc)
n_esc = re.escape(n)
# Four-branch pattern for sibling body matching (#113: added GH-N and URL forms):
#   Branch 1: own-repo qualified form — owner/repo#N (current repo only, case-insensitive)
#   Branch 2: bare #N — not preceded by a word char or slash
#     (?<!/) excludes foreign repo#N suffixes; (?<!\w) excludes alphanumeric prefixes
#   Branch 3: GH-N (case-insensitive) — same boundary guards as has_closing
#   Branch 4: https://github.com/<owner>/<repo>/issues/N (scoped to current repo)
own_repo_pat = r'(?<!\w)(?i:' + owner_esc + r'/' + name_esc + r')#' + n_esc + r'(?!\d)'
bare_pat      = r'(?<!\w)(?<!/)#' + n_esc + r'(?!\d)'
gh_pat        = r'(?<![0-9])[Gg][Hh]-' + n_esc + r'(?!\d)'
url_pat       = (r'https://github\.com/(?i:' + owner_esc + r'/' + name_esc + r')'
                 + r'/issues/' + n_esc + r'(?!\d)')
gitlab = sys.argv[4] == 'gitlab'
cap = $_VCS_GITLAB_SCAN_CAP if gitlab else None
if gitlab:
    host_pat = (re.escape(sys.argv[5]) + r'(?::\d+)?') if sys.argv[5] else r'[^/\s]+'
    url_pat = (r'https?://' + host_pat + r'/(?i:' + owner_esc + r'/' + name_esc + r')'
               + r'(?:/-)?/issues/' + n_esc + r'(?!\d)')
ref_pat = r'(?:' + own_repo_pat + r'|' + bare_pat + r'|' + gh_pat + r'|' + url_pat + r')'
# #221: a sibling counts only when one of the four reference forms above is
# introduced by a real closing keyword (close/closes/closed/fix/fixes/fixed/
# resolve/resolves/resolved, optionally followed by a colon) or by a
# Part of #N line -- a bare prose mention (See #42, Related to #42,
# owned by #42) must NOT count as a sibling.
kw_prefix     = r'(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s*'
if gitlab:
    kw_prefix = r'$_VCS_GITLAB_CLOSING_PREFIX'
partof_prefix = r'\bpart\s+of\s+'
body_pat = r'(?:' + kw_prefix + r'|' + partof_prefix + r')' + ref_pat
try: prs = json.load(sys.stdin)
except Exception: prs = []
siblings = []
for pr in prs:
    if str(pr.get('number','')) == self:
        continue
    ref = pr.get('headRefName','')
    hay = (pr.get('title','') + ' ' + (pr.get('body','') or ''))[:cap]
    branch_match = bool(re.search(r'(?:^|/)issue-' + n_esc + r'(?:-|$)', ref))
    body_match   = bool(re.search(body_pat, hay, re.IGNORECASE))
    if branch_match or body_match:
        siblings.append(str(pr.get('number','')))
if siblings:
    print('blocked:' + ','.join(siblings))
else:
    print('ok')
" "$issue_n" "${pr_number:-}" "$REPO" "$flavor" "$host" 2>/dev/null)"

  case "$sibling_result" in
    ok)
      [ "$fetch_rc" -eq "$_VCS_SIBLINGS_CAPPED" ] && _vcs_shared_siblings_capped "${pr_number:-$pr_ref}" "$issue_n"
      return 0
      ;;
    blocked:*)
      local sibling_list="${sibling_result#blocked:}"
      _vcs_shared_sibling_blocked "${pr_number:-$pr_ref}" "${sibling_list/,/ #}" \
        "carries 'Closes #${issue_n}'" "change this PR body to 'Part of #${issue_n}'"
      return 1
      ;;
    *)
      # Unexpected output from python3 — fail open.
      echo "pipeline-vcs: check-closing-keyword: unexpected sibling-check output — skipping" >&2
      echo "talos:closing-keyword-unverified pr=${pr_number:-$pr_ref} issue=$issue_n reason=sibling-check-failed"
      return 0
      ;;
  esac
}

# _vcs_shared_find_pr <issue_n>
#   (#177 slice 4) The issue-reference matching. State filtering (open/closed/
#   merged/all) is NOT shared: the GitHub REST list-PRs endpoint has no
#   `merged` state -- the GitHub adapter maps merged to state=closed plus an application-side
#   merged_at check, and normalises `state` to OPEN/CLOSED/MERGED and
#   `headRefName` (from `head.ref`) before calling this function. That
#   normalisation is genuinely provider-specific, so it stays in the
#   adapter; this function does only the part both sides agreed on anyway.
#   stdin:  a JSON array of PR objects, each already normalised by the
#           caller to {number, state, title, headRefName, body}.
#   args:   issue_n -- the issue number to match branches/bodies against.
#           state   -- the requested state (default open). For `merged` (#298)
#                      the body/title match is STRICT: only a closing keyword
#                      (close[sd]?|fix(e[sd])?|resolve[sd]?, optional `:`)
#                      directly before a reference to THIS repo's #N counts:
#                      bare #N always; GH-N, <repo>#N and an
#                      http(s)://<host>/<repo>[/-]/issues/N URL only when
#                      `repo` is known, <repo> compared case-insensitively.
#                      Another repo's `Closes other/repo#N` must not close
#                      ours, and a bare mention (`Depends on #N`, `Part of
#                      #N`) must not count at all, or the Step 1 heal closes
#                      the parent epic and unfinished dependencies. Other
#                      states keep the loose bare-#N match (adopt-orphaned-PR).
#           repo    -- optional current repo, "owner/name" (GitLab:
#                      "group[/sub]/project"). Empty or not of that shape
#                      means no identity to compare: fail closed and accept
#                      only a bare #N after the keyword.
#           flavor  -- optional, default "github". "gitlab" (#303) widens
#                      the merged-state keywords to GitLab's default
#                      issue_closing_pattern (closing/fixing/resolving,
#                      implement[s|ed|ing]) and accepts a comma/"and"
#                      list after one keyword, scanning only the first
#                      _VCS_GITLAB_SCAN_CAP characters; github is unchanged.
#           host    -- optional, gitlab flavor only: the project's host; a
#                      /-/issues/N URL then counts only on that host.
#   stdout: one JSON object per matching PR: {number, state, title, headRefName},
#           plus headRefOid (the PR's head commit) when the adapter supplied one.
_vcs_shared_find_pr() {
  local n="$1" state="${2:-open}" repo="${3:-}" flavor="${4:-github}" host="${5:-}"
  python3 -I -c "
import json, re, sys
n, state, repo = sys.argv[1], sys.argv[2], sys.argv[3]
n_esc = re.escape(n)
cap = None   # gitlab merged: scan only the first _VCS_GITLAB_SCAN_CAP chars
if state == 'merged':
    kw   = r'(?<![\w-])(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s*'
    host_pat = r'[^/\s]+'
    if sys.argv[4] == 'gitlab':
        cap = $_VCS_GITLAB_SCAN_CAP
        host_pat = (re.escape(sys.argv[5]) + r'(?::\d+)?') if sys.argv[5] else r'[^/\s]+'
        kw = r'(?<![\w-])' + r'$_VCS_GITLAB_CLOSING_PREFIX'
    refs = [r'(?<![\w/])#' + n_esc]
    if re.fullmatch(r'[\w.-]+(?:/[\w.-]+)+', repo):
        r_esc = re.escape(repo)
        refs += [r'(?<!\d)GH-' + n_esc,
                 r'(?<![\w/])' + r_esc + r'#' + n_esc,
                 r'https?://' + host_pat + r'/' + r_esc + r'(?:/-)?/issues/' + n_esc]
    body_re = re.compile(kw + r'(?:' + '|'.join(refs) + r')(?!\d)', re.IGNORECASE)
else:
    body_re = re.compile(r'#' + n_esc + r'(?!\d)')
try: prs = json.load(sys.stdin)
except Exception: prs = []
for pr in prs:
    ref = pr.get('headRefName','')
    hay = (pr.get('title','') + ' ' + (pr.get('body','') or ''))[:cap]
    branch_match = bool(re.search(r'(?:^|/)issue-' + n_esc + r'(?:-|$)', ref))
    body_match   = bool(body_re.search(hay))
    if branch_match or body_match:
        row = {k: pr.get(k) for k in ('number','state','title','headRefName')}
        if pr.get('headRefOid'):
            row['headRefOid'] = pr['headRefOid']
        print(json.dumps(row))
" "$n" "$state" "$repo" "$flavor" "$host"
}

# _vcs_shared_pr_mergeable <status-fetch-fn>
#   (#177 slice 4) The retry/backoff loop and MERGEABLE/CONFLICTING/UNKNOWN
#   exit-code contract.
#   <status-fetch-fn> is a caller-supplied function name, invoked with no
#   arguments on every attempt; it must print exactly one of MERGEABLE /
#   CONFLICTING / UNKNOWN (anything else is treated as "still computing" and
#   retried) -- translating the provider's native mergeable representation
#   (gh: MERGEABLE/CONFLICTING/UNKNOWN directly via `--json mergeable -q
#   .mergeable`; REST: true/false/null via `.mergeable`) is the adapter's
#   job. Retries up to 4 times, sleeping a TALOS_RETRY_SLEEP_SCALE-scaled 2s
#   between attempts -- same scale/default/validation as _with_retry, but
#   this is a value-based poll (GitHub computes mergeability lazily), not a
#   rate-limit retry, so it does not route through _with_retry itself.
#   stdout: exactly one of MERGEABLE / CONFLICTING / UNKNOWN.
#   exit:   0 MERGEABLE, 1 CONFLICTING, 2 UNKNOWN (still unresolved after retries).
_vcs_shared_pr_mergeable() {
  local status_fetch_fn="$1"
  local scale
  scale="${TALOS_RETRY_SLEEP_SCALE:-1}"
  if ! grep -qE '^[0-9]+(\.[0-9]+)?$' <<<"$scale"; then
    scale=1
  fi
  local attempt=0 pm_status
  while :; do
    pm_status="$("$status_fetch_fn")"
    case "$pm_status" in
      MERGEABLE)   echo MERGEABLE;   return 0 ;;
      CONFLICTING) echo CONFLICTING; return 1 ;;
    esac
    attempt=$((attempt + 1))
    [ "$attempt" -gt 4 ] && break
    sleep "$(awk -v s="$scale" 'BEGIN { printf "%.4f", 2 * s }')"
  done
  echo UNKNOWN
  return 2
}

# _vcs_fetch_commit <sha> <ref> (#1742): 0 when commit <sha> is in this clone,
#   fetched from origin when it is not: through <ref>, the provider's per-PR ref,
#   else by the sha itself. That ref can lag behind the PR's head, so it is only
#   a way to get the commit and what it points at is never the answer.
_vcs_fetch_commit() {
  git cat-file -e "$1^{commit}" 2>/dev/null && return 0
  git fetch -q origin "$2" 2>/dev/null && git cat-file -e "$1^{commit}" 2>/dev/null && return 0
  git fetch -q origin "$1" 2>/dev/null && git cat-file -e "$1^{commit}" 2>/dev/null
}

# _vcs_shared_conflict_files <pr-number> <base-branch> [<head-ref>]
#   (#256) Provider-agnostic conflict detection for the Step 3c mergeability
#   gate: is a CONFLICTING PR's only conflict something mechanical (e.g.
#   CHANGELOG.md) that pipeline-mergebase.sh can resolve without a developer
#   dispatch? The head judged is the commit `pr-head` names, read past the pass
#   cache (#1742); <head-ref> is the per-PR ref it is fetched through: GitHub's
#   `refs/pull/<n>/head` by default, gitlab passes
#   `refs/merge-requests/<iid>/head` (#766). A `refs/heads/<source branch>`
#   (azure, which has no per-PR ref) is the head itself.
#
#   The actual merge attempt runs in a throwaway DETACHED worktree created
#   OUTSIDE the caller's own checkout (mktemp -d under ${TMPDIR:-/tmp}) --
#   `git status`/`assert-sync` on the caller's checkout are provably
#   unaffected (no branch is created, no ref in the caller's checkout
#   moves). The temp worktree is removed on every return path below,
#   including the error paths -- there is exactly one cleanup call site,
#   reached by falling through rather than by an EXIT trap (this runs as a
#   plain function inside the caller's own process/subshell, not a
#   standalone script, so an EXIT trap here would fire at the wrong time --
#   see pipeline-worktree.sh's identical fall-through-cleanup convention).
#   Both `git worktree add` and the cleanup `git worktree remove` are
#   serialized with `with_lock` (same resource key/timeout pipeline-
#   worktree.sh's create/remove/sweep and pipeline-mergebase.sh's own
#   worktree use, #180/#262) -- they mutate the same shared git-common-dir
#   metadata a concurrent stage may be touching under issues.max_parallel > 1.
#
#   stdout: one conflicting path per line (git diff --diff-filter=U against
#           the aborted merge attempt); nothing when the merge is clean.
#   exit:   0 -- merge attempt completed (0 or more conflicts printed).
#           2 -- could not determine: missing args, no readable PR head, fetch
#               failure, or the merge/worktree machinery itself failed for a
#               reason other than a content conflict.
_vcs_shared_conflict_files() {
  local pr_n="$1" base="$2" head_ref="${3:-refs/pull/$1/head}"
  if [ -z "$pr_n" ] || [ -z "$base" ]; then
    echo "pipeline-vcs: conflict-files: missing PR number or base branch" >&2
    return 2
  fi

  # A full ref name, so a branch starting with '-' is never read as an option.
  local base_ref="$base"
  case "$base_ref" in refs/*) ;; *) base_ref="refs/heads/$base_ref" ;; esac
  if ! git fetch -q origin "$base_ref" 2>/dev/null; then
    echo "pipeline-vcs: conflict-files: git fetch origin $base failed" >&2
    return 2
  fi
  if ! git rev-parse -q --verify "origin/$base" >/dev/null 2>&1; then
    echo "pipeline-vcs: conflict-files: origin/$base does not resolve after fetch" >&2
    return 2
  fi
  local pr_head=""
  case "$head_ref" in
    refs/heads/*)
      if ! git fetch -q origin "$head_ref" 2>/dev/null; then
        echo "pipeline-vcs: conflict-files: git fetch origin $head_ref failed" >&2
        return 2
      fi
      pr_head="$(git rev-parse -q --verify FETCH_HEAD 2>/dev/null)"
      ;;
    *)
      # The verb's own stderr goes through: a rate limit there is the caller's wait.
      pr_head="$(TALOS_PASS_CACHE="" bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head "$pr_n" ${REPO:+--repo "$REPO"} </dev/null)"
      _vcs_ref_is_sha "$pr_head" || pr_head=""
      if [ -n "$pr_head" ] && ! _vcs_fetch_commit "$pr_head" "$head_ref"; then
        echo "pipeline-vcs: conflict-files: could not determine: PR #$pr_n head $pr_head cannot be fetched from origin" >&2
        return 2
      fi
      ;;
  esac
  if [ -z "$pr_head" ]; then
    echo "pipeline-vcs: conflict-files: could not resolve PR #$pr_n head" >&2
    return 2
  fi

  local tmpdir
  tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/talos-conflict-files.XXXXXX" 2>/dev/null)"
  if [ -z "$tmpdir" ]; then
    echo "pipeline-vcs: conflict-files: mktemp failed" >&2
    return 2
  fi

  # Locked the same way pipeline-worktree.sh's create/remove/sweep and
  # pipeline-mergebase.sh's own worktree add serialize against: `git
  # worktree add`/`remove` mutate the same shared git-common-dir metadata,
  # and this repo may be running other worktree-mutating stages
  # concurrently (issues.max_parallel > 1, #180).
  local _cf_lock_resource
  _cf_lock_resource="$(git rev-parse --git-common-dir 2>/dev/null || echo .git)/talos-worktree"

  local rc_out=2 paths=""
  if with_lock "$_cf_lock_resource" 10 -- \
      git worktree add -q --detach "$tmpdir" "$pr_head" >/dev/null 2>&1; then
    git -C "$tmpdir" -c user.email=talos@local -c user.name=talos-conflict-files \
      merge --no-commit --no-ff "origin/$base" >/dev/null 2>&1
    local merge_rc=$?
    case "$merge_rc" in
      0) rc_out=0 ;;
      1)
        paths="$(git -C "$tmpdir" diff --name-only --diff-filter=U 2>/dev/null)"
        rc_out=0
        ;;
      *)
        echo "pipeline-vcs: conflict-files: merge attempt exited $merge_rc" >&2
        rc_out=2
        ;;
    esac
  else
    echo "pipeline-vcs: conflict-files: could not create temp worktree for PR #$pr_n head" >&2
    rc_out=2
  fi

  # Single cleanup call site (see header comment) -- reached on every path above.
  with_lock "$_cf_lock_resource" 10 -- git worktree remove --force "$tmpdir" >/dev/null 2>&1
  rm -rf "$tmpdir" 2>/dev/null

  [ -n "$paths" ] && printf '%s\n' "$paths"
  return "$rc_out"
}

# ─────────────────────────────────────────────────────────────────────────────
# GITHUB CLIENT  (one REST client behind the `github` and `github-api` providers)
#   Transport: `gh api` when the gh CLI is on PATH and authenticated (it owns
#     auth and enterprise hosts), else curl with GITHUB_TOKEN / GH_TOKEN
#     (vcs.token_env names another variable); `github-api` pins curl. Both hand
#     the layers above the same status, headers and body, so retry, pagination
#     and error handling are written once. The token is never logged.
# ─────────────────────────────────────────────────────────────────────────────
_GH_ROOT="https://api.github.com"
_GH_JSON="application/vnd.github+json"
_GH_DIFF="application/vnd.github.v3.diff"
_GH_XPORT=""   # gh | curl, set by _gh_init
_GH_TOKEN=""   # token transport only
_GH_API=""     # repos/<owner>/<name>, relative to the API root
_GH_STATUS=""  # HTTP status of the last _gh_once
_GH_ERR_BODY=""  # the body of its last refusal (an HTTP status of 300 or more), for attach-files

# _gh_init -- set the repo path and, unless --dry-run (which makes no call),
# pick the transport: once per process. Exits 1 when neither transport is
# usable, or 5 in a guarded merge: it always runs before the merge request, so
# nothing was written. Call it from the main shell, never from a command substitution (the
# choice would not survive the subshell).
_gh_init() {
  [ -n "$_GH_API" ] && return 0
  _gh_cache_dir >/dev/null || :   # resolve the pass cache here, in the main shell, so the answer is kept
  local _env _tok=""
  if [ -n "$REPO" ]; then
    _GH_API="repos/$REPO"
  else
    _GH_API='repos/{owner}/{repo}'   # gh fills the placeholders from the checkout
  fi
  [ "$DRY_RUN" = "true" ] && return 0
  _env="$(cfg vcs.token_env)"
  # Match _talos_token_export before the indirect lookup. An invalid name
  # can terminate Bash before it reports that no merge request was sent.
  if [ -n "${_MERGE_GUARD:-}" ]; then
    case "$_env" in [0-9]* | *[!A-Za-z0-9_]*) echo 'github: invalid vcs.token_env name' >&2; exit 5 ;; esac
  fi
  [ -n "$_env" ] && _tok="${!_env:-}"
  [ -z "$_tok" ] && _tok="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
  if [ "$PROVIDER" != "github-api" ] && command -v gh >/dev/null 2>&1 && gh auth token >/dev/null 2>&1; then
    _GH_XPORT=gh
  elif [ -n "$_tok" ]; then
    _GH_XPORT=curl
    _GH_TOKEN="$_tok"
  else
    echo "github: no authenticated gh CLI and GITHUB_TOKEN or GH_TOKEN required" >&2
    exit $((${_MERGE_GUARD:-0} ? 5 : 1))
  fi
  if [ "$_GH_XPORT" = curl ] && [ -z "$REPO" ]; then
    echo "github: cannot determine the repository (set vcs.repo)" >&2
    exit $((${_MERGE_GUARD:-0} ? 5 : 1))
  fi
}

# _gh_http <METHOD> <path> <accept> <hdr-file> [<payload-file>] -- one HTTP
# exchange on the chosen transport. Prints the body, then "\n<status>" (what
# `curl -w '\n%{http_code}'` gives); the response headers go to <hdr-file>.
# Returns non-zero, with the transport's own stderr, when no response arrived.
_gh_http() {
  local _m="$1" _p="$2" _acc="$3" _hdr="$4" _data="${5:-}" _raw _r=0 _crlf=$'\r\n'
  if [ "$_GH_XPORT" = gh ]; then
    # The trailing x keeps $(...) from eating the newlines that end an empty body.
    _raw="$(gh api -i -X "$_m" -H "Accept: $_acc" ${_data:+-H "Content-Type: application/json" --input "$_data"} "$_p" 2>"$_hdr.err"; _r=$?; printf x; exit "$_r")" || _r=$?
    _raw="${_raw%x}"
    case "$_raw" in
      HTTP/*) ;;
      *) cat "$_hdr.err" >&2; rm -f "$_hdr.err"; return "${_r:-1}" ;;
    esac
    rm -f "$_hdr.err"
    printf '%s\n' "${_raw%%"$_crlf$_crlf"*}" > "$_hdr"
    local _line="${_raw%%$'\n'*}"
    _line="${_line#* }"
    printf '%s\n%s' "${_raw#*"$_crlf$_crlf"}" "${_line%% *}"
    return 0
  fi
  # The token reaches curl on stdin (#1608), so the body goes from its file.
  local _args=(-sS -w "\n%{http_code}" -D "$_hdr" -X "$_m"
    -H "Accept: $_acc" -H "X-GitHub-Api-Version: 2022-11-28")
  if [ -n "$_data" ]; then
    _talos_curl_bearer "$_GH_TOKEN" "${_args[@]}" -H "Content-Type: application/json" --data-binary @"$_data" "$_GH_ROOT/$_p"
  else
    _talos_curl_bearer "$_GH_TOKEN" "${_args[@]}" "$_GH_ROOT/$_p"
  fi
}

# ── Per-pass read cache (#554) ───────────────────────────────────────────────
# One approval is five verbs (pr-head, read-comments, comment-pr, label-pr,
# check-approval-sha), each its own process, and each used to read the same PR,
# its comments and the caller's login again. A pass that wants them shared makes
# a directory, writes its own pid to <dir>/owner and exports TALOS_PASS_CACHE
# (post-approval does); the verbs below it then read through that directory.
#   - Only successes are stored: a failed read is read again, never replayed.
#   - Any write through the client (_gh_once with a method other than GET)
#     empties the directory, so a read after a write is always live. The login
#     (`user`) survives: a write cannot change who the token belongs to.
#   - Comments are stored against the head SHA of the PR object cached beside
#     them (comments-<n>-<sha>), and read only while that PR object is still
#     the one cached: a new head never reads the old head's comments.
#   - The directory is honoured only for a process under the pass that owns it
#     (<dir>/owner is an ancestor of this process), so a stale exported variable
#     in someone's shell, or a directory left by a dead pass, caches nothing.
#     (This is hygiene, not a boundary: a caller that can plant a directory can
#     already post markers with the token it holds.)
#   - A standalone verb has no pass, so no cache: behaviour is unchanged.
_GH_CACHE=""   # unset = not resolved yet; "-" = off; else the directory

# _gh_cache_dir -- prints the pass directory and returns 0, or returns 1 (and
# prints nothing) when this process has none. Memoised for the process.
_gh_cache_dir() {
  local _cd="${TALOS_PASS_CACHE:-}" _own _p="$$" _i=0
  if [ -z "$_GH_CACHE" ]; then
    _GH_CACHE="-"
    if [ -n "$_cd" ] && [ -d "$_cd" ] && [ -O "$_cd" ] && [ ! -L "$_cd" ] && [ "$DRY_RUN" != "true" ]; then
      _own="$(cat "$_cd/owner" 2>/dev/null)"
      case "$_own" in
        ''|*[!0-9]*) ;;
        *)
          while [ "$_i" -lt 12 ] && [ -n "$_p" ] && [ "$_p" -gt 1 ] 2>/dev/null; do
            if [ "$_p" = "$_own" ]; then _GH_CACHE="$_cd"; break; fi
            _p="$(ps -o ppid= -p "$_p" 2>/dev/null | tr -d '[:space:]')"
            _i=$((_i + 1))
          done ;;
      esac
    fi
  fi
  [ "$_GH_CACHE" != "-" ] || return 1
  printf '%s' "$_GH_CACHE"
}
# _gh_cache_get <key> -- the stored body, else return 1.
_gh_cache_get() {
  local _cd
  _cd="$(_gh_cache_dir)" || return 1
  [ -s "$_cd/$1" ] || return 1
  cat "$_cd/$1"
}
# _gh_cache_put <key> -- stdin: the body to store (a no-op without a pass).
_gh_cache_put() {
  local _cd _t
  _cd="$(_gh_cache_dir)" && _t="$(mktemp "$_cd/.put.XXXXXX" 2>/dev/null)" || { cat >/dev/null; return 0; }
  cat > "$_t" && mv "$_t" "$_cd/$1" || rm -f "$_t"
}
# _gh_cache_clear -- a write happened: forget everything but the login.
_gh_cache_clear() {
  local _cd _f
  _cd="$(_gh_cache_dir)" || return 0
  for _f in "$_cd"/*; do
    [ -e "$_f" ] || continue
    [ "${_f##*/}" = owner ] || [ "${_f##*/}" = user ] || rm -f "$_f"
  done
}
# _gh_pull_cached <n> -- the pull request as REST prints it, from the pass cache
# when it holds one. Non-zero, nothing stored, when the read fails.
_gh_pull_cached() {
  local _pc
  if _pc="$(_gh_cache_get "pr-$1")"; then printf '%s' "$_pc"; return 0; fi
  _pc="$(_gh_try GET "$_GH_API/pulls/$1")" || return 1
  [ -n "$_pc" ] && printf '%s' "$_pc" | _gh_cache_put "pr-$1"
  printf '%s' "$_pc"
}
# _gh_issue_cached <n> <file> -- the issue as REST prints it, from the pass cache
# when it holds one. The body goes to <file>; nothing is printed, so the caller's
# own exit status is its own (#1208: a scoped collect reads issue N for its labels
# and its assignees, and the scoped needs-owner read wants the same object, so the
# pass asks for it once). Non-zero, nothing usable, when the read failed; the HTTP
# status of that failure is left in $_GH_STATUS (404: no such issue).
_gh_issue_cached() {
  local _ic
  if _ic="$(_gh_cache_get "issue-$1")"; then printf '%s' "$_ic" > "$2"; return 0; fi
  _gh_try GET "$_GH_API/issues/$1" > "$2" || return 1
  [ -s "$2" ] || return 1
  _gh_cache_put "issue-$1" < "$2"
}

# ── Cross-process repo cache (#1208) ─────────────────────────────────────────
# Three reads are repo-wide, slow-changing and asked by every pass: the assignee
# map (`list-assignees`), the needs-owner listing (`list-needs-owner`) and the
# base branch's protection (`base-protection`). The pass cache (#554) dies with
# its process, so a driver that ran `next` twice paid for all three twice, and a
# repo with 300 open issues paid three pages of the open-issue endpoint for the
# assignee map alone. These three verbs keep their own answer -- stdout, stderr
# and exit status -- in a user-private directory named for the repo, under the
# cache root pipeline-meta.sh uses, for two minutes: the collect cache's window
# (talos.sh `_talos_collect_get`), so the reuse never outlives the run that read
# it.
#   - A pass asks for it by exporting TALOS_REPO_CACHE (talos.sh `next` and
#     `run` do). A standalone verb asks for nothing and reads live, exactly as
#     the pass cache's rule goes: "a standalone verb has no pass, so no cache".
#   - Only these three read verbs, and never `list-needs-owner --clear-answered`,
#     which writes.
#   - Only an answer the verb's callers treat as one: a failed read
#     (exit 1 for the two listings, exit 2 for base-protection) is stored by
#     nobody and read live by the next process.
#   - Any REST write through the client empties the directory, exactly as it
#     empties the pass cache, so every write verb drops it. GraphQL is exempt:
#     through this client it is the sprint-board read and the draft/enqueue
#     mutations, none of which changes these three answers. That hook is the GitHub
#     client's, which is why the cache is GitHub-only: no other provider's writes
#     would clear it. Dropping needs no ask: the writing process (`talos.sh
#     claim`, `done`, `gate`, a standalone verb) is precisely one that never
#     exports TALOS_REPO_CACHE, and its writes change these very answers.
#   - A replay is byte-for-byte the live verb, so the state a warm pass builds is
#     the state a cold one builds.
#   - The TTL is the staleness bound: an owner reply posted outside Talos shows up
#     to two minutes late, which is what one run already does with its collect
#     cache today.
#   - The directory is user-private (0700, under the caller's own cache root), so
#     the answers in it are the ones that user's token gave -- including
#     base-protection's, which depends on whether that user may merge past the
#     base's checks.
_VCS_REPO_CACHE=""   # unset = not resolved yet; "-" = off; else the directory

# _vcs_repo_cache_path -- where this repo's cached answers live, whether or not
# this process asked for the reuse: the name depends on the repo alone, and the
# write that drops the cache comes from a process that never asked. The name is
# the host and the repo slug with every character outside [A-Za-z0-9_-] folded to
# '_', plus a hash of the raw pair so the fold cannot collide two repos into one
# directory, so it can never escape its root; nothing is created. Non-zero when there is
# no such name: a dry run, not GitHub, no repo the key can name, or a remote that
# did not parse. Whether this process uses the cache is _vcs_repo_cache_dir's
# question, not this one's.
_vcs_repo_cache_path() {
  local _key _sig
  [ "${DRY_RUN:-true}" != "true" ] || return 1
  _vcs_is_github || return 1
  [ -n "${REPO:-}" ] && [ -z "${_REPO_UNPARSED:-}" ] || return 1
  _key="$(printf '%s %s' "${GH_HOST:-github.com}" "$REPO" | tr -c 'A-Za-z0-9_-' '_')"
  [ -n "$_key" ] || return 1
  # The fold is not injective: `a-b/c`, `a/b-c` and `a/b.c` all fold to one
  # name, and two different repos sharing a directory means one repo replays
  # the other's assignee map. The hash of the raw host+repo makes the name
  # injective (a #1212 review note). When python3 cannot answer the name falls
  # back to the folded form alone -- reads and clears resolve the name through
  # this one function, so a machine is consistent with itself: the worst case
  # is the fold's collision, never a cache that is filled under one name and
  # dropped under another.
  _sig="$(printf '%s %s' "${GH_HOST:-github.com}" "$REPO" | python3 -I -c '
import hashlib, sys
sys.stdout.write(hashlib.sha256(sys.stdin.buffer.read()).hexdigest()[:16])' 2>/dev/null)" || _sig=""
  printf '%s/talos/repo/%s%s' "${XDG_RUNTIME_DIR:-${HOME:-/nonexistent}/.cache}" "$_key" "${_sig:+-$_sig}"
}

# _vcs_repo_cache_dir -- the directory this process may read from or write to,
# made on demand; non-zero (and silent) when there is none. Only a pass that
# asked for the reuse has one: TALOS_REPO_CACHE is what talos.sh `next` and `run`
# export, and a verb run on its own asks for nothing and reads live. Memoised for
# the process, like the pass cache.
_vcs_repo_cache_dir() {
  # Initialised, not merely declared: bash >= 4.4 leaves a bare `local _d`
  # UNSET, and the `[ -n "$_d" ]` below is reached with no assignment whenever
  # TALOS_REPO_CACHE is not exported -- which is every standalone verb. On
  # bash 5 under `set -u` that aborted the whole script with
  # `_d: unbound variable` (CI run 47652238103, pipeline-vcs.sh:5346: seven
  # shards of standalone list-assignees / list-needs-owner / base-protection
  # calls exiting 1 with empty stdout); macOS bash 3.2 expands it to empty and
  # never showed it.
  local _d=""
  if [ -z "$_VCS_REPO_CACHE" ]; then
    _VCS_REPO_CACHE="-"
    if [ -n "${TALOS_REPO_CACHE:-}" ]; then
      _d="$(_vcs_repo_cache_path)" || _d=""
    fi
    if [ -n "$_d" ]; then
      install -d -m 700 "$_d" 2>/dev/null || { mkdir -p "$_d" 2>/dev/null && chmod 700 "$_d" 2>/dev/null; }
      { [ -d "$_d" ] && [ ! -L "$_d" ] && [ -O "$_d" ]; } && _VCS_REPO_CACHE="$_d"
    fi
  fi
  [ "$_VCS_REPO_CACHE" != "-" ] || return 1
  printf '%s' "$_VCS_REPO_CACHE"
}

# _vcs_repo_cacheable -- 0 when this call's answer may be kept: one of the three
# reads, asked without a write flag, and with a directory to keep it in.
_vcs_repo_cacheable() {
  local _a
  case "$VERB" in
    list-assignees) [ "$#" -eq 0 ] || return 1 ;;
    list-needs-owner)
      for _a in "$@"; do
        [ "$_a" = "--clear-answered" ] && return 1
      done ;;
    base-protection) [ "$#" -eq 1 ] || return 1 ;;
    *) return 1 ;;
  esac
  _vcs_repo_cache_dir >/dev/null
}

# _vcs_repo_cache_storable <rc> -- 0 when this verb's exit status is an answer
# rather than a failed read, and so worth keeping.
_vcs_repo_cache_storable() {
  case "$VERB:$1" in
    list-assignees:0 | list-needs-owner:0 | base-protection:0 | base-protection:1) return 0 ;;
  esac
  return 1
}

# _vcs_repo_cache_key -- the entry name of this call: the verb and its arguments,
# hashed so no argument shape can reach the filesystem. Prints nothing when
# python3 cannot answer, which turns the call into an uncached one.
_vcs_repo_cache_key() {
  printf '%s\n' "$VERB" "$@" | python3 -I -c '
import hashlib, sys
sys.stdout.write(hashlib.sha256(sys.stdin.buffer.read()).hexdigest()[:32])' 2>/dev/null
}

# _vcs_repo_cache_get <key> <out-file> <err-file> -- 0 and the two files filled
# when a live entry answers this call; 1 on any miss. `_VCS_REPO_CACHE_RC` is the
# exit status the verb gave. An entry that is not ours, not a regular file, or a
# link on the path is no entry, and neither is one past the window.
_VCS_REPO_CACHE_RC=0
_vcs_repo_cache_get() {
  local _d _e _rc
  _VCS_REPO_CACHE_RC=0
  _d="$(_vcs_repo_cache_dir)" || return 1
  _e="$_d/$1"
  { [ -d "$_e" ] && [ ! -L "$_e" ] && [ -O "$_e" ]; } || return 1
  _rc="$(cat "$_e/rc" 2>/dev/null)" || return 1
  case "$_rc" in ''|*[!0-9]*) return 1 ;; esac
  [ -n "$(find "$_e/rc" -mmin -2 2>/dev/null)" ] || return 1
  { [ -f "$_e/out" ] && [ ! -L "$_e/out" ] && [ -O "$_e/out" ]; } || return 1
  { [ -f "$_e/err" ] && [ ! -L "$_e/err" ] && [ -O "$_e/err" ]; } || return 1
  cat "$_e/out" > "$2" || return 1
  cat "$_e/err" > "$3" || return 1
  _VCS_REPO_CACHE_RC="$_rc"
}

# _vcs_repo_cache_put <key> <rc> <out-file> <err-file> -- store one answer. The
# entry is filled in a private directory and moved into place with its status
# line last, so a reader never sees half an answer. A failure is silence: the
# next process reads live, as it would with no cache at all.
_vcs_repo_cache_put() {
  local _d _e _t
  _vcs_repo_cache_storable "$2" || return 0
  _d="$(_vcs_repo_cache_dir)" || return 0
  _t="$(mktemp -d "$_d/.put.XXXXXX" 2>/dev/null)" || return 0
  { [ -n "$_t" ] && [ -d "$_t" ]; } || return 0
  if cp "$3" "$_t/out" 2>/dev/null && cp "$4" "$_t/err" 2>/dev/null && printf '%s' "$2" > "$_t/rc" 2>/dev/null; then
    _e="$_d/$1"
    rm -rf -- "$_e" 2>/dev/null
    mv "$_t" "$_e" 2>/dev/null || rm -rf -- "${_t:?}"
  else
    rm -rf -- "${_t:?}"
  fi
  return 0
}

# _vcs_repo_cache_clear -- a write went through the client: forget this repo's
# stored answers. The directory's *name* is resolved here, not this process's
# leave to use it: the writer is normally a process that never asked for the
# reuse, and it is the one that invalidated the answers. Nothing is created, so a
# write in a repo that never cached costs one subshell and no directory.
_vcs_repo_cache_clear() {
  local _d _f
  _d="$(_vcs_repo_cache_path)" || return 0
  { [ -d "$_d" ] && [ ! -L "$_d" ] && [ -O "$_d" ]; } || return 0
  for _f in "$_d"/* "$_d"/.put.*; do
    [ -e "$_f" ] || continue
    rm -rf -- "$_f"
  done
  return 0
}

# _vcs_repo_cached_dispatch -- this verb, with its answer kept for the next
# process. The provider runs in a subshell so an adapter's own `exit` is this
# function's return, and the answer reaches the caller exactly as the live verb
# gave it. Anything not cacheable is dispatched as before.
_vcs_repo_cached_dispatch() {
  local _rc_key="" _rc_out="" _rc_err="" _rc_rc=0
  if _vcs_repo_cacheable ${ARGS[@]+"${ARGS[@]}"}; then
    _rc_key="$(_vcs_repo_cache_key ${ARGS[@]+"${ARGS[@]}"})"
    _rc_out="$(mktemp)"
    _rc_err="$(mktemp)"
  fi
  if [ -n "$_rc_key" ] && [ -n "$_rc_out" ] && [ -n "$_rc_err" ]; then
    if _vcs_repo_cache_get "$_rc_key" "$_rc_out" "$_rc_err"; then
      _rc_rc="$_VCS_REPO_CACHE_RC"
    else
      ( _vcs_dispatch_provider ) >"$_rc_out" 2>"$_rc_err"
      _rc_rc=$?
      _vcs_repo_cache_put "$_rc_key" "$_rc_rc" "$_rc_out" "$_rc_err"
    fi
    cat "$_rc_out"
    cat "$_rc_err" >&2
    rm -f "$_rc_out" "$_rc_err"
    return "$_rc_rc"
  fi
  rm -f "$_rc_out" "$_rc_err"
  _vcs_dispatch_provider
}

# _gh_once <METHOD> <path> <accept> <payload-file|""> [<next-file>] -- one
# attempt, shaped for _with_retry: the body on success; on a rate limit it sets
# $_WR_RETRYABLE (from the status, never message text) and $_WR_RETRY_AFTER.
# With <next-file> it writes the next page's Link (empty if none) there: a
# file, since a global would not survive _with_retry's command substitution.
_gh_once() {
  local _m="$1" _p="$2" _acc="$3" _data="${4:-}" _next_file="${5:-}"
  local _hdr _full _status _body _rc=0 _reset _rem _ra _rl=0 _sign=0 _now
  [ "$_m" = GET ] || _gh_cache_clear
  # A write drops the repo cache (#1208) -- but only REST writes. The GraphQL
  # calls through this client are the sprint-board read (a POST that reads,
  # `list-sprint`) and the draft/enqueue mutations, and none of them changes
  # the assignee map, the needs-owner list or the base protection. Clearing on
  # every non-GET let one board read empty the cache on every collect, which
  # nullified the reuse in exactly the sprint-driven lanes this issue is about
  # (a #1212 review note). The pass cache still clears on every non-GET: it
  # holds PR bodies and comments, which those mutations do change.
  [ "$_m" = GET ] || [ "$_p" = graphql ] || _vcs_repo_cache_clear
  _hdr="$(mktemp)"
  _full="$(_gh_http "$_m" "$_p" "$_acc" "$_hdr" "$_data")" || {
    _rc=$?
    printf 'github: %s failed (exit %s) on %s\n' "$_GH_XPORT" "$_rc" "$VERB" >&2
    rm -f "$_hdr"
    return 1
  }
  _status="${_full##*$'\n'}"
  _body="${_full%$'\n'*}"
  _GH_STATUS="$_status"
  [ -n "$_next_file" ] && grep -i '^link:' "$_hdr" \
    | grep -o '<[^>]*>; rel="next"' \
    | sed 's/<\([^>]*\)>; rel="next"/\1/' > "$_next_file"
  if [ "${_status:-0}" -ge 300 ] 2>/dev/null; then
    _GH_ERR_BODY="$_body"
    _ra="$(grep -i '^retry-after:' "$_hdr" 2>/dev/null | head -1 | sed 's/[^0-9]*//g' | tr -d '[:space:]')"
    [ "${#_ra}" -le 9 ] || _ra=999999999   # an untrusted header cannot overflow the arithmetic below
    _reset="$(grep -i '^x-ratelimit-reset:' "$_hdr" 2>/dev/null | sed 's/[^0-9]*//g' | tr -d '[:space:]')"
    [ "${#_reset}" -le 12 ] || _reset=""
    _rem="$(grep -i '^x-ratelimit-remaining:' "$_hdr" 2>/dev/null | head -1 | sed 's/[^0-9]*//g' | tr -d '[:space:]')"
    # #1004: the real signs of a rate limit: no quota left, its text, a Retry-After.
    if [ "$_rem" = "0" ] || [ -n "$_ra" ] || grep -qiE 'API rate limit exceeded|secondary rate limit|abuse detection' <<<"$_body"; then
      _sign=1
    fi
    # A 429 is a limit whatever it carries; a 403 only with a sign (any other 403 is a refusal).
    if [ "$_status" = "429" ] || { [ "$_status" = "403" ] && [ "$_sign" = 1 ]; }; then
      _rl=1
    fi
    if [ "$_rl" = 1 ]; then
      _WR_RETRYABLE=1
      _WR_RETRY_AFTER="$_ra"
      if [ "$_sign" = 1 ]; then
        _WR_RL_SPEC=1
        _now="$(date +%s)"
        if [ -n "$_ra" ]; then
          _WR_RL_EPOCH=$(( _now + 10#$_ra ))
        elif [ -n "$_reset" ] && [ "$_reset" -gt 0 ] 2>/dev/null; then
          _WR_RL_EPOCH="$_reset"
        fi
      fi
      printf 'github: HTTP %s on %s (rate-limited%s)\n' "$_status" "$VERB" "${_reset:+; reset at $_reset}" >&2
    elif [ -n "$_next_file" ]; then
      printf 'github: HTTP %s fetching page: %s\n' "$_status" "$_p" >&2
    elif [ "$_status" = "403" ] && [ "${_GH_QUIET_403:-}" = 1 ]; then
      : # the caller has a fallback or a line of its own for this refusal (#653)
    else
      printf 'github: HTTP %s on %s\n' "$_status" "$VERB" >&2
    fi
    rm -f "$_hdr"
    return 1
  fi
  rm -f "$_hdr"
  printf '%s' "$_body"
}

# _gh_try <METHOD> <path> [<json-payload>] -- _gh_once under _with_retry. Prints
# the body; returns 1 on failure (a best-effort caller can carry on). A payload
# is staged in a file and reaches the transport on stdin, never as an argument:
# argv caps one string at 128 KiB on Linux, which an escaped body can exceed.
_gh_try() {
  local _m="$1" _p="$2" _f="" _rc=0
  if [ $# -ge 3 ]; then
    _f="$(mktemp)" || return 1
    printf '%s' "$3" > "$_f" || { rm -f "$_f"; return 1; }
  fi
  _with_retry "$VERB" _gh_once "$_m" "$_p" "$_GH_JSON" "$_f" || _rc=$?
  [ -n "$_f" ] && rm -f "$_f"
  return "$_rc"
}

# _gh_req <METHOD> <path> [<json-payload>] -- _gh_try that exits 1 on failure.
_gh_req() {
  local _body
  _body="$(_gh_try "$@")" || exit 1
  printf '%s' "$_body"
}

# _gh_diff <path> -- the unified diff of a pull request. Returns 1 with nothing
# on stdout on a failure. Call it outside a command substitution: $_GH_STATUS
# then holds the refusal's status (406: the diff is over GitHub's limits, #1511).
_gh_diff() {
  local _f _body
  _f="$(mktemp)" || return 1
  if ! _with_retry "$VERB" _gh_once GET "$1" "$_GH_DIFF" "" > "$_f"; then
    rm -f "$_f"
    return 1
  fi
  _body="$(cat "$_f")"
  rm -f "$_f"
  printf '%s\n' "$_body"
}

# _gh_pr_git_diff_from_files <n> -- PR <n>'s diff rebuilt as a git unified diff
# from the paginated files API (#1511), for a PR whose diff GitHub refuses with
# 406 (over 300 files or 20,000 lines). The headers are built as
# _gl_pr_git_diff builds them (old path = previous_filename for a rename).
# Fails closed, never a partial diff (non-zero, nothing on stdout): a file whose
# patch GitHub withholds (no patch but changed lines), an empty list (a
# refused diff is never empty), a list of 3000 entries or more (GitHub silently
# caps the endpoint there, so it may be truncated), a path holding a newline.
# A file with no patch and no changed lines (binary, pure rename, mode change)
# gets its header lines only.
_gh_pr_git_diff_from_files() {
  local _files
  _files="$(_gh_pages "$_GH_API/pulls/$1/files?per_page=100")" || return 1
  printf '%s' "$_files" | python3 -I -c '
import json, sys
pr = sys.argv[1]
try:
    files = json.load(sys.stdin)
    if not files:
        sys.exit("pipeline-vcs: diff-pr: the files list of PR #%s is empty: GitHub refused the diff, so it cannot be empty" % pr)
    if len(files) >= 3000:
        sys.exit("pipeline-vcs: diff-pr: the files list of PR #%s holds %d entries, GitHub\x27s cap: it may be truncated" % (pr, len(files)))
    out = []
    for f in files:
        new = f["filename"]
        old = f.get("previous_filename") or new
        body = f.get("patch") or ""
        if "\n" in old + new:
            sys.exit("pipeline-vcs: diff-pr: a path holds a newline")
        if not body and (f.get("additions") or 0) + (f.get("deletions") or 0) > 0:
            sys.exit("pipeline-vcs: diff-pr: GitHub withholds the patch of " + new)
        added, deleted = f.get("status") == "added", f.get("status") == "removed"
        out.append("diff --git a/%s b/%s\n" % (old, new))
        if added or deleted:
            out.append("%s file mode 100644\n" % ("new" if added else "deleted"))
        if body:
            out.append("--- %s\n" % ("/dev/null" if added else "a/" + old))
            out.append("+++ %s\n" % ("/dev/null" if deleted else "b/" + new))
            out.append(body if body.endswith("\n") else body + "\n")
except (KeyError, TypeError, AttributeError):
    sys.exit("pipeline-vcs: diff-pr: the files list of PR #%s is not readable" % pr)
sys.stdout.buffer.write("".join(out).encode("utf-8"))
' "$1"
}

# _gh_rel_path <url> -- when <url> is on the API origin (https, same host and
# port) prints its path and query relative to the root, else prints the refused
# scheme://host:port and returns 1. Parsed with urllib.parse (#320); userinfo,
# backslashes, whitespace and control characters are refused outright, so curl
# cannot read a different host out of the same string.
_gh_rel_path() {
  python3 -I -c '
import sys
from urllib.parse import urlsplit

def origin(url):
    p = urlsplit(url)
    scheme = p.scheme.lower()
    port = p.port if p.port is not None else {"https": 443, "http": 80}.get(scheme)
    return p, (scheme, p.hostname or "", port)

try:
    p, got = origin(sys.argv[2])
except ValueError:
    print("<unparseable URL>")
    sys.exit(1)
odd = any(ord(c) <= 0x20 or c in "\\\x7f" for c in sys.argv[2])
if odd or p.username is not None or got[0] != "https" or got != origin(sys.argv[1])[1]:
    host = "".join(c for c in got[1] if c.isprintable() and c not in " \\") or "<no host>"
    port = "" if got[2] is None else ":%s" % got[2]
    print("%s://%s%s" % (got[0] or "<no scheme>", host, port))
    sys.exit(1)
print(p.path.lstrip("/") + ("?" + p.query if p.query else ""))
' "$_GH_ROOT" "$1"
}

# _gh_pages <path> [<max-pages> <noun> [<key> [strict]]] -- every page of a REST list
# endpoint, following Link: rel="next". Prints one JSON array; with <key> each
# page is an object whose list sits under <key> (check runs, workflow runs) and
# the result is {"total_count": N, "<key>": [...]}. <max-pages> stops there and
# warns on stderr (#302: a truncated lookup must never look like an empty one);
# with <strict> it is a failure instead (#800: one note, nothing on stdout).
# Returns 1 with NOTHING on stdout on any failed or wrong-shaped page (#319), so
# callers read non-zero as "no usable data". Next links are pinned to the API
# origin before a request carries a token (#320). A sixth argument, YYYY-MM-DD, is
# for a list newest-updated first (#889): it ends the read at the first page whose
# items were all updated before that date, which is not a cap.
_gh_pages() {
  local _gp_path="$1" _gp_max="${2:-}" _gp_noun="${3:-items}" _gp_key="${4:-}" _gp_strict="${5:-}" _gp_stop="${6:-}"
  local _gp_all _gp_body _gp_next_file _gp_pages=0 _gp_url _gp_ref
  _gp_all="[]"
  [ -n "$_gp_key" ] && _gp_all="{\"$_gp_key\": []}"
  _gp_next_file="$(mktemp)"
  while [ -n "$_gp_path" ]; do
    : > "$_gp_next_file"
    if ! _gp_body="$(_with_retry "$VERB" _gh_once GET "$_gp_path" "$_GH_JSON" "" "$_gp_next_file")"; then
      rm -f "$_gp_next_file"
      return 1
    fi
    # Both go in on stdin -- the merged result on the first line (json.dump
    # writes no newline), then the page -- because an env var this size hits
    # E2BIG (128 KB per string on Linux).
    _gp_all="$(printf '%s\n%s' "$_gp_all" "$_gp_body" | KEY="$_gp_key" URL="$_gp_path" python3 -I -c "
import json, os, sys
prev, _, page = sys.stdin.read().partition('\n')
prev = json.loads(prev)
key = os.environ['KEY']
try:
    page = json.loads(page)
except ValueError:
    page = None
if key:
    if not isinstance(page, dict) or not isinstance(page.get(key), list):
        sys.exit('github: page is not a JSON object with a ' + key + ' list: ' + os.environ['URL'])
    prev[key].extend(page[key])
    prev.setdefault('total_count', page.get('total_count'))
else:
    if not isinstance(page, list):
        sys.exit('github: page is not a JSON array: ' + os.environ['URL'])
    prev.extend(page)
json.dump(prev, sys.stdout)
")" || { rm -f "$_gp_next_file"; return 1; }
    _gp_url="$(cat "$_gp_next_file")"
    _gp_path=""
    _gp_pages=$((_gp_pages + 1))
    if [ -n "$_gp_url" ] && [ -n "$_gp_stop" ] && printf '%s' "$_gp_body" | python3 -I -c '
import json, sys
page = json.load(sys.stdin)
sys.exit(0 if isinstance(page, list) and page and all(isinstance(i, dict) and (i.get("updated_at") or "9") < sys.argv[1] for i in page) else 1)
' "$_gp_stop" 2>/dev/null; then
      _gp_url=""
    fi
    if [ -n "$_gp_url" ]; then
      if [ -n "$_gp_max" ] && [ "$_gp_pages" -ge "$_gp_max" ]; then
        if [ -n "$_gp_strict" ]; then
          printf 'pipeline-vcs: %s: read stopped at the %s-page cap (github page cap); a partial list of %s is not printed\n' \
            "$VERB" "$_gp_max" "$_gp_noun" >&2
          rm -f "$_gp_next_file"
          return 1
        fi
        printf 'pipeline-vcs: %s: WARNING result capped at %s pages (github page cap) -- some %s may be missing\n' \
          "$VERB" "$_gp_max" "$_gp_noun" >&2
        break
      fi
      if ! _gp_ref="$(_gh_rel_path "$_gp_url")"; then
        printf 'github: %s: refusing to follow pagination link to %s (not the API origin); no token sent\n' \
          "$VERB" "$_gp_ref" >&2
        rm -f "$_gp_next_file"
        return 1
      fi
      _gp_path="$_gp_ref"
    fi
  done
  rm -f "$_gp_next_file"
  printf '%s' "$_gp_all"
}

# _gh_comments <issue-or-pr-n> -- every comment as a JSON array.
_gh_comments() { _gh_pages "$_GH_API/issues/$1/comments?per_page=100"; }

# _gh_user_login -- resolver for _vcs_shared_current_user (#187): GET /user, print
# .login. Exit 1 ("refused", #453, #455; the marker readers then trust only
# markers.trusted_authors) for an HTTP 401, a 403 with none of _gh_once's
# rate-limit signs (an Actions GITHUB_TOKEN or a GitHub App token), any other
# 4xx, or a 2xx whose login is missing, null, empty or not a string. Exit 4
# ("failed", #1497) when no reliable answer came: the transport failed (no
# status), a 5xx, an HTTP 429, or a 403 that carries a rate-limit sign.
# One attempt, no exit: a failure is a state.
_gh_user_login() {
  local _ul_body _ul_login _ul_tmp
  # _gh_once's state lands in these locals: run in this shell, so its status is
  # readable, and nothing leaks to the caller. A transport failure sets none.
  local _GH_STATUS="" _GH_ERR_BODY="" _WR_RETRYABLE="" _WR_RETRY_AFTER="" _WR_RL_SPEC="" _WR_RL_EPOCH=""
  if _ul_login="$(_gh_cache_get user)"; then printf '%s\n' "$_ul_login"; return 0; fi
  _ul_tmp="$(mktemp)" || return 4
  if ! _gh_once GET user "$_GH_JSON" "" > "$_ul_tmp" 2>/dev/null; then
    rm -f "$_ul_tmp"
    case "$_GH_STATUS" in
      ''|5[0-9][0-9]) return 4 ;;
    esac
    [ -z "$_WR_RETRYABLE" ] || return 4
    return 1
  fi
  _ul_body="$(cat "$_ul_tmp")"
  rm -f "$_ul_tmp"
  _ul_login="$(printf '%s' "$_ul_body" | python3 -I -c "
import json, sys
try:
    login = json.load(sys.stdin).get('login')
except Exception:
    sys.exit(1)
if not isinstance(login, str) or not login.strip():
    sys.exit(1)
print(login)
" 2>/dev/null)" || return 1
  printf '%s\n' "$_ul_login" | _gh_cache_put user
  printf '%s\n' "$_ul_login"
}

# _gh_user_id <login> -- the `user-id` verb (#1592): GET users/<login>, print its
# numeric .id, the half of a GitHub noreply address (<id>+<login>@users.noreply.
# github.com) that vcs.commit_author's Co-authored-by trailer needs. Exit 1, no
# output, for a login that is not a user's (letters, digits, `-`, `_` only: no
# `[bot]`, no UPN; no call made), a failed call, or an answer without a
# positive integer id.
_gh_user_id() {
  local _ui_body
  case "$1" in '' | *[!A-Za-z0-9_-]*) echo "pipeline-vcs: user-id: not a user login" >&2; return 1 ;; esac
  _vcs_shared_valid_login "$1" || { echo "pipeline-vcs: user-id: not a user login" >&2; return 1; }
  _ui_body="$(_gh_try GET "users/$1")" || return 1
  printf '%s' "$_ui_body" | python3 -I -c "
import json, sys
try:
    v = json.load(sys.stdin).get('id')
except Exception:
    sys.exit(1)
if type(v) is not int or v <= 0:
    sys.exit(1)
print(v)
"
}

# _gh_num <verb> <kind> <value> -- exit 1 unless <value> is a plain number: it
# becomes a URL path segment, so nothing else may reach a request.
_gh_num() {
  case "$3" in
    ''|*[!0-9]*) echo "pipeline-vcs: $1: $2 number must be numeric (got '$3')" >&2; exit 1 ;;
  esac
}

# _gh_urlenc <text> [<safe-chars>] -- percent-encode <text> for a URL path or
# query value (default: everything but unreserved characters).
_gh_urlenc() {
  python3 -I -c 'import sys; from urllib.parse import quote; sys.stdout.write(quote(sys.argv[1], safe=sys.argv[2]))' "$1" "${2:-}"
}

# _gh_field <dotted.path> -- stdin: JSON. Prints that field (empty when it is
# absent or null); non-zero when stdin is not JSON.
_gh_field() {
  python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
for k in sys.argv[1].split("."):
    d = d.get(k) if isinstance(d, dict) else None
print("" if d is None else d)' "$1"
}

# _gh_body_json -- stdin: text. Prints {"body": <text>}; the body never rides on
# argv (#455).
_gh_body_json() {
  python3 -I -c '
import json, sys
sys.stdout.write(json.dumps({"body": sys.stdin.buffer.read().decode("utf-8", errors="replace")}))'
}

# _gh_pr_num <ref> -- prints the PR number for a number or a branch name (the
# open PR for that head, else the newest PR of any state). Non-zero when none.
_gh_pr_num() {
  case "$1" in
    ''|*[!0-9]*) ;;
    *) printf '%s' "$1"; return 0 ;;
  esac
  local _head="$1" _st _raw _n
  case "$_head" in *:*) ;; *) _head="${REPO%%/*}:$_head" ;; esac
  _head="$(_gh_urlenc "$_head" ':/')"
  for _st in open all; do
    _raw="$(_gh_try GET "$_GH_API/pulls?state=$_st&head=$_head&per_page=1")" || return 1
    _n="$(printf '%s' "$_raw" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
print(d[0]["number"] if isinstance(d, list) and d else "")')" || return 1
    [ -n "$_n" ] && { printf '%s' "$_n"; return 0; }
  done
  return 1
}

# _gh_pull <number|branch> -- the pull request, as REST prints it. Exits 1 when
# it cannot be read.
_gh_pull() {
  local _n
  _n="$(_gh_pr_num "$1")" || { echo "pipeline-vcs: $VERB: no pull request found for '$1'" >&2; exit 1; }
  _gh_req GET "$_GH_API/pulls/$_n"
}

# _gh_comments_obj <n> -- {"comments": [...]} for an issue or PR: every comment,
# each with author.login and createdAt next to the REST fields. Non-zero when
# any page fails.
_gh_comments_obj() {
  local _raw _ck="" _sha _obj
  # In a pass (#554) the comments are stored against the cached PR's head SHA.
  if _gh_cache_dir >/dev/null; then
    _sha="$(_gh_cache_get "pr-$1" | _gh_field head.sha 2>/dev/null)"
    [ -z "$_sha" ] || _ck="comments-$1-$_sha"
  fi
  if [ -n "$_ck" ] && _obj="$(_gh_cache_get "$_ck")"; then printf '%s' "$_obj"; return 0; fi
  _raw="$(_gh_comments "$1")" || return 1
  [ -n "$_raw" ] || return 1
  _obj="$(printf '%s' "$_raw" | _vcs_shared_normalize_comments)" || return 1
  [ -z "$_ck" ] || printf '%s' "$_obj" | _gh_cache_put "$_ck"
  printf '%s' "$_obj"
}

# _gh_design_events <issue> -- the design:* label history for the owner's gate
# (_vi_spec_answer): GET issues/<n>/events, every page. An event names the account
# that made it; an app's, or one an app made for a person, is not a person's.
_gh_design_events() {
  _gh_pages "$_GH_API/issues/$1/events?per_page=100" "" events | python3 -I -c '
import json, sys
out = []
for e in json.load(sys.stdin):
    if e.get("event") not in ("labeled", "unlabeled"):
        continue
    label = e["label"]["name"]
    if not label.casefold().startswith("design:"):
        continue
    who = e.get("actor") or {}
    out.append({"label": label, "action": "add" if e["event"] == "labeled" else "remove", "actor": who.get("login") or "",
                "human": who.get("type") == "User" and not e.get("performed_via_github_app"), "at": e["created_at"]})
print(json.dumps(out))'
}

# _gh_marker_data <pr> -- {"headRefOid", "baseRefName", "labels", "comments"} for
# the approval-marker readers, from two REST reads (the PR, every comment).
# Non-zero, nothing on stdout, when either fails.
_gh_marker_data() {
  local _pr _cm
  _pr="$(_gh_pull_cached "$1")" || return 1
  _cm="$(_gh_comments_obj "$1")" || return 1
  [ -n "$_pr" ] || return 1
  printf '%s\n%s' "$_cm" "$_pr" | python3 -I -c '
import json, sys
head, _, pr = sys.stdin.read().partition("\n")
pr = json.loads(pr)
json.dump({"headRefOid": (pr.get("head") or {}).get("sha", ""),
           "baseRefName": (pr.get("base") or {}).get("ref", ""),
           "labels": [{"name": l.get("name", "")} for l in pr.get("labels") or []],
           "comments": json.loads(head)["comments"]}, sys.stdout)'
}

# _gh_read_attempt <issue> -- read-attempt's answer for a GitHub issue: the
# verb's body, and what check-attempt reads in-process.
_gh_read_attempt() {
  _gh_num read-attempt issue "$1"
  _vcs_shared_read_attempt_run "$1" _gh_comments_obj _gh_user_login
}

# _gh_check_table <pr> [<required names>] -- _gh_sha_check_table for the PR's
# head commit. Non-zero when a read fails.
_gh_check_table() {
  local _sha
  _sha="$(_gh_pull_cached "$1" | _gh_field head.sha)" || return 1
  [ -n "$_sha" ] || return 1
  _gh_sha_check_table "$_sha" "${2:-}"
}
# _gh_sha_check_table <sha> [<required names>] -- one "name TAB state TAB elapsed
# TAB url" line per check on that commit: its check runs plus its legacy commit
# statuses. State is pass | fail | pending | skipping | cancel. The commit-status
# read is skipped when <required names> (newline separated) are all check runs
# already. Non-zero when a read fails. With `proof` as a third argument a last
# line `TAB complete` says that both answers were whole (#1689): each lists as
# many well-formed entries as its total_count. Only then does a name with no line
# have no check on that commit.
_gh_sha_check_table() {
  local _sha="$1" _runs _stat='{"statuses":[]}' _tbl _name
  _runs="$(_gh_pages "$_GH_API/commits/$_sha/check-runs?per_page=100" "" "check runs" check_runs)" || return 1
  _tbl="$(printf '%s\n%s' "$_runs" "$_stat" | _gh_check_table_py 3</dev/null)"
  local _need=0
  if [ -z "${2:-}" ]; then
    _need=1
  else
    while IFS= read -r _name; do
      [ -n "$_name" ] || continue
      printf '%s\n' "$_tbl" | cut -f1 | grep -qxF -- "$_name" || _need=1
    done <<<"$2"
  fi
  if [ "$_need" = 1 ]; then
    _stat="$(_gh_try GET "$_GH_API/commits/$_sha/status")" || return 1
    _tbl="$(printf '%s\n%s' "$_runs" "$_stat" | _gh_check_table_py 3</dev/null)"
  fi
  # (#1054) A required check whose newest run is cancelled or skipped is pending
  # while a newer run of its workflow for this sha is queued or in progress: a
  # `needs:` aggregate job has no check run in the newer run until its shards end.
  # The workflow runs are read once, and only when such a check is there to judge.
  if [ -n "${2:-}" ]; then
    local _wf _need_wf=0
    while IFS= read -r _name; do
      [ -n "$_name" ] || continue
      printf '%s\n' "$_tbl" | awk -F'\t' -v n="$_name" '$1 == n && ($2 == "cancel" || $2 == "skipping") { f = 1 } END { exit !f }' && _need_wf=1
    done <<<"$2"
    if [ "$_need_wf" = 1 ]; then
      _wf="$(_gh_pages "$_GH_API/actions/runs?head_sha=$_sha&per_page=100" "" "workflow runs" workflow_runs)" || return 1
      _tbl="$(printf '%s\n%s' "$_runs" "$_stat" | _gh_check_table_py 3<<<"$_wf")"
    fi
  fi
  printf '%s\n' "$_tbl"
  [ "${3:-}" = proof ] || return 0
  printf '%s\n%s' "$_runs" "$_stat" | python3 -I -c '
import json, sys
def whole(raw, key, *fields):
    d = json.loads(raw)
    total, items = d["total_count"], d[key]
    return type(total) is int and total == len(items) and all(isinstance(i[f], str) and i[f] for i in items for f in fields)
runs, _, stat = sys.stdin.read().partition("\n")
if whole(runs, "check_runs", "name", "status") and whole(stat, "statuses", "context", "state"):
    print("\tcomplete")' 2>/dev/null || :
}
# _gh_head_idle <sha> <table>: 0 when nothing on that commit can still start a
# check run (#1689): no check is pending and every workflow run is completed. A
# `needs:` job has no check run until its needs end, and a run held back by a
# concurrency group has none at all, so an absent check alone proves nothing. A
# read that fails, or lists fewer runs than its total_count, is no proof either.
_gh_head_idle() {
  local _wf
  ! grep -qE $'^[^\t]*\tpending(\t|$)' <<<"$2" || return 1
  _wf="$(_gh_pages "$_GH_API/actions/runs?head_sha=$1&per_page=100" "" "workflow runs" workflow_runs 2>/dev/null)" || return 1
  python3 -I -c '
import json, sys
d = json.load(sys.stdin)
total, runs = d["total_count"], d["workflow_runs"]
sys.exit(0 if type(total) is int and total == len(runs) and all(w["status"] == "completed" for w in runs) else 1)' <<<"$_wf" 2>/dev/null
}
# _gh_check_table_py reads the check runs and statuses on stdin; when fd 3 holds
# the sha's workflow runs (#1054), a cancelled or skipped check with a newer live
# run of its workflow reads as pending. Every call gives it an explicit fd 3
# (3<<<"$_wf", else 3</dev/null): it never reads the caller's fd 3 (#1065).
_gh_check_table_py() {
  python3 -I -c '
import json, os, re, sys
from datetime import datetime
runs, _, stat = sys.stdin.read().partition("\n")
runs = json.loads(runs).get("check_runs") or []
try:
    stat = json.loads(stat).get("statuses") or []
except ValueError:
    stat = []
try:
    wf = json.loads(os.fdopen(3).read() or "{}").get("workflow_runs") or []
except (OSError, ValueError, AttributeError):
    wf = []

def live(w):
    return w.get("status") != "completed"

def run_of(c):
    # The check suite names the workflow run; the details URL is the fallback.
    sid = (c.get("check_suite") or {}).get("id")
    m = re.search(r"/actions/runs/([0-9]+)", c.get("details_url") or "")
    for w in wf:
        if (sid is not None and w.get("check_suite_id") == sid) or (m and str(w.get("id")) == m.group(1)):
            return w

def superseded(c):
    r = run_of(c)
    if r is None:
        return False
    return live(r) or any(live(w) and w.get("workflow_id") == r.get("workflow_id")
                          and (w.get("id") or 0) > (r.get("id") or 0) for w in wf)

def secs(a, b):
    try:
        f = "%Y-%m-%dT%H:%M:%SZ"
        return max(0, int((datetime.strptime(b, f) - datetime.strptime(a, f)).total_seconds()))
    except Exception:
        return 0

def fmt(s):
    h, rest = divmod(s, 3600)
    m, sec = divmod(rest, 60)
    return (str(h) + "h" if h else "") + (str(m) + "m" if h or m else "") + str(sec) + "s" if s else "0"

# One run per check name: the most recently started (then the greater id), so a
# superseded run of the same name on this head never outvotes the newer one (#595).
newest = {}
for c in runs:
    if not c.get("name"):
        continue
    key = (c.get("started_at") or "", c.get("id") or 0)
    if c["name"] not in newest or key > newest[c["name"]][0]:
        newest[c["name"]] = (key, c)
for c in runs:
    if not c.get("name") or newest[c["name"]][1] is not c:
        continue
    if c.get("status") != "completed":
        state = "pending"
    else:
        state = {"success": "pass", "skipped": "skipping", "neutral": "skipping",
                 "cancelled": "cancel"}.get(c.get("conclusion"), "fail")
        if state in ("cancel", "skipping") and superseded(c):
            state = "pending"
    print("\t".join([c["name"], state, fmt(secs(c.get("started_at") or "", c.get("completed_at") or "")),
                     c.get("html_url") or c.get("details_url") or ""]))
for s in stat:
    if s.get("context"):
        state = {"success": "pass", "pending": "pending"}.get(s.get("state"), "fail")
        print("\t".join([s["context"], state, "0", s.get("target_url") or ""]))
'
}

# _gh_board_add_new <issue> [<label>...] (#523): a new pipeline issue goes on
# the project board, its status from its labels (pipeline:blocked wins, then
# dev/confirmed, then ready); an issue with no pipeline label stays off it.
# Only with board.enabled and board.project_number; a failed board step is one
# `warn reason=board-add-failed` line on stderr and never fails the verb. A
# step pipeline-status.sh could not make (the add or the edit failed, the board
# lacks the status) is its talos:board-unverified line with exit 0: failed too.
# Its stderr is dropped but for a `warn reason=board-token-needed` line (#1593);
# it picks the board token itself (board.token_command).
_gh_board_add_new() {
  local _ba_n="$1" _ba_st="" _ba_l _ba_out _ba_err
  shift
  [ -n "$_ba_n" ] || return 0
  case "$(cfg board.enabled | tr '[:upper:]' '[:lower:]')" in false) return 0 ;; esac
  [ -n "$(cfg board.project_number)" ] || return 0
  for _ba_l in "$@"; do
    case "$_ba_l" in
      pipeline:blocked) _ba_st=Blocked ;;
      pipeline:dev | pipeline:confirmed) [ "$_ba_st" = Blocked ] || _ba_st="In progress" ;;
      pipeline:ready) [ -n "$_ba_st" ] || _ba_st=Ready ;;
    esac
  done
  [ -n "$_ba_st" ] || return 0
  _ba_err="$(mktemp 2>/dev/null)" || _ba_err=/dev/null
  _ba_out="$(bash "$SCRIPT_DIR/pipeline-status.sh" "$_ba_n" "$_ba_st" 2>"$_ba_err")" || _ba_out=talos:board-unverified
  if [ "$_ba_err" != /dev/null ]; then
    grep '^warn reason=board-token-needed ' "$_ba_err" >&2
    rm -f "$_ba_err"
  fi
  case "$_ba_out" in
    *talos:board-unverified*) echo "warn reason=board-add-failed issue=$_ba_n" >&2 ;;
  esac
}

# Provider calls for _vcs_shared_assign_issue (#299). _gh_try, not _gh_req:
# _gh_req exits the whole script on failure, and a failed assignment must
# never fail the verb that asked for it.
_gh_assignees_get() {
  local _ag_body
  _ag_body="$(_gh_try GET "$_GH_API/issues/$1")" || return 1
  printf '%s' "$_ag_body" | python3 -I -c "
import json, sys
for a in json.load(sys.stdin).get('assignees') or []:
    print(a.get('login', ''))
"
}
# POST .../assignees ADDS to the list (PATCH .../issues/{n} would replace it).
_gh_assignee_add() {
  local _aa_payload
  _aa_payload="$(python3 -I -c "import json, sys; print(json.dumps({'assignees': [sys.argv[1]]}))" "$2")"
  _gh_try POST "$_GH_API/issues/$1/assignees" "$_aa_payload"
}
# DELETE .../assignees takes one login off and keeps the others.
_gh_assignee_remove() {
  local _ar_payload
  _ar_payload="$(python3 -I -c "import json, sys; print(json.dumps({'assignees': [sys.argv[1]]}))" "$2")"
  _gh_try DELETE "$_GH_API/issues/$1/assignees" "$_ar_payload" >/dev/null
}

# Provider calls for the needs-owner verbs (#345). _gh_try (not _gh_req) so a
# failure returns to the shared helper, which owns the exit code. The issues
# endpoints serve issues and PRs alike.
_gh_no_items() { _gh_pages "$_GH_API/issues?state=open&labels=$_TALOS_NEEDS_OWNER_LABEL_URL&per_page=100"; }
_LN_SCOPE_N=""
# _gh_no_items_one -- the REST issues array of the one issue $_LN_SCOPE_N names
# (#1208), for `list-needs-owner --issue <n>`: the shared collector reads that
# issue's comments only when it carries the label, so a scoped pass never lists
# the whole label nor reads another issue's thread. The issue object is the one
# the collect already read (the pass cache), so this asks for nothing again. An
# unknown number answers the empty array: there is no owner state to report.
_gh_no_items_one() {
  local _ni_f="" _ni_rc=0 _ni_out=""
  _ni_f="$(mktemp)" || return 1
  _gh_issue_cached "$_LN_SCOPE_N" "$_ni_f" || _ni_rc=$?
  if [ "$_ni_rc" -ne 0 ]; then
    rm -f "$_ni_f"
    [ "$_GH_STATUS" = "404" ] || return 1
    printf '[]'
    return 0
  fi
  _ni_out="$(python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(d, dict) or isinstance(d.get("number"), bool) or not isinstance(d.get("number"), int):
    sys.exit(1)
print(json.dumps([d]))' < "$_ni_f")" || { rm -f "$_ni_f"; return 1; }
  rm -f "$_ni_f"
  printf '%s' "$_ni_out"
}
_gh_no_post_comment() {
  local _np_payload
  _np_payload="$(printf '%s' "$2" | _gh_body_json)" || return 1
  _gh_try POST "$_GH_API/issues/$1/comments" "$_np_payload" >/dev/null
}
_gh_no_label_add() {
  _gh_try POST "$_GH_API/issues/$1/labels" "{\"labels\":[\"$_TALOS_NEEDS_OWNER_LABEL\"]}" >/dev/null
}
_gh_no_label_remove() {
  _gh_try DELETE "$_GH_API/issues/$1/labels/$_TALOS_NEEDS_OWNER_LABEL_URL" >/dev/null
}

# Provider calls for upsert-pr-comment (#381). The body is already in a file,
# which reaches the transport on stdin; the shared helper owns the exit code.
_gh_upc_read() { _gh_comments "$1"; }
_gh_upc_write() { _with_retry "$VERB" _gh_once "$1" "$_GH_API/$2" "$_GH_JSON" "$3"; }

# _gh_label_edit <issue|pr> <n> -- label-issue / label-pr (#455). The labels
# come from _parse_label_args' arrays: each is one JSON string or one URL path
# segment, never re-parsed by a shell. Additions are one POST and removals one
# DELETE each, so a concurrent label change is never overwritten; removing a
# label the item does not carry is not an error.
_gh_label_edit() {
  local _le_kind="$1" _le_n="$2" _le_lbl _le_err _le_rc _le_payload
  _gh_num "$VERB" "$_le_kind" "$_le_n"
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] POST $_GH_API/issues/$_le_n/labels labels=${ADD_LABELS:-<none>}; DELETE $_GH_API/issues/$_le_n/labels/<label> for: ${REMOVE_LABELS:-<none>}"
    return 0
  fi
  if [ "${#ADD_LABEL_ARR[@]}" -gt 0 ]; then
    _le_payload="$(python3 -I -c 'import json, sys; print(json.dumps({"labels": sys.argv[1:]}))' "${ADD_LABEL_ARR[@]}")"
    _gh_req POST "$_GH_API/issues/$_le_n/labels" "$_le_payload" >/dev/null || exit 1
  fi
  for _le_lbl in ${REMOVE_LABEL_ARR[@]+"${REMOVE_LABEL_ARR[@]}"}; do
    _le_err="$(mktemp)"
    _le_rc=0
    _gh_try DELETE "$_GH_API/issues/$_le_n/labels/$(_gh_urlenc "$_le_lbl")" >/dev/null 2>"$_le_err" || _le_rc=$?
    if [ "$_le_rc" -ne 0 ] && [ "$_GH_STATUS" != "404" ]; then
      cat "$_le_err" >&2
      rm -f "$_le_err"
      exit 1
    fi
    rm -f "$_le_err"
  done
  if [ "$_le_kind" = PR ]; then
    echo "Labels updated on PR #$_le_n"
  else
    echo "Labels updated on issue #$_le_n"
  fi
}

# _gh_comment_state_gate <issue|PR> <n> -- the closed-target check before a
# comment (comment-issue, comment-pr). Sets _GH_UNVERIFIED=true when the state
# could not be read (the comment goes ahead, flagged); exits 1 on a closed
# issue, or a PR closed without merging, unless --allow-closed.
_gh_comment_state_gate() {
  local _cs_kind="$1" _cs_n="$2" _cs_raw _cs_state _cs_merged _cs_path=issues
  _GH_UNVERIFIED=false
  [ "$ALLOW_CLOSED" = "true" ] && return 0
  [ "$_cs_kind" = PR ] && _cs_path=pulls
  if [ "$_cs_kind" = PR ]; then
    _cs_raw="$(_gh_pull_cached "$_cs_n" 2>/dev/null)" || _cs_raw=""
  else
    _cs_raw="$(_gh_try GET "$_GH_API/$_cs_path/$_cs_n" 2>/dev/null)" || _cs_raw=""
  fi
  if [ -z "$_cs_raw" ]; then
    echo "pipeline-vcs: warning: could not determine state of $_cs_kind #$_cs_n — proceeding" >&2
    _GH_UNVERIFIED=true
    return 0
  fi
  _cs_state="$(printf '%s' "$_cs_raw" | _gh_field state)"
  _cs_merged="$(printf '%s' "$_cs_raw" | _gh_field merged_at)"
  if [ "$_cs_state" = "closed" ] && [ -z "$_cs_merged" ]; then
    if [ "$_cs_kind" = PR ]; then
      echo "pipeline-vcs: comment-pr: PR #$_cs_n is CLOSED (not merged) — use --allow-closed to override" >&2
    else
      echo "pipeline-vcs: comment-issue: issue #$_cs_n is CLOSED (use --allow-closed to override)" >&2
    fi
    exit 1
  fi
}

# _gh_post_comment <n> <body> -- POST the comment and print its URL; exits 1 on failure.
_gh_post_comment() {
  local _pc_resp
  _pc_resp="$(_gh_req POST "$_GH_API/issues/$1/comments" "$(printf '%s' "$2" | _gh_body_json)")" || exit 1
  printf '%s' "$_pc_resp" | _gh_field html_url
}

# _gh_attach_files <pr> <file>... -- attach-files (#776). GitHub has no API for
# comment attachments, so each file is committed through the contents API to the
# `talos-evidence` branch (created from the default branch's head when absent) at
# pr-<n>/<sha8>/<name>, and the comment links its ?raw=true blob URL. _ATT_NAMES
# holds the upload names. A file that cannot be uploaded, or a step before the
# uploads that fails (the head SHA, the repository, the branch), becomes a `not
# attached` line with its reason and the comment is still posted (#811).
_TALOS_EVIDENCE_BRANCH="talos-evidence"
_AF_WHY="" _AF_ROOT=""

# _gh_attach_prepare -- reads the repository and makes sure the evidence branch
# exists. Sets _AF_ROOT (the repository URL); when a step fails sets _AF_WHY and
# returns 1.
_gh_attach_prepare() {
  local _ap_repo _ap_def _ap_base
  _ap_repo="$(_gh_try GET "$_GH_API")" || { _AF_WHY="could not read the repository"; return 1; }
  _ap_def="$(printf '%s' "$_ap_repo" | _gh_field default_branch)"
  _AF_ROOT="$(printf '%s' "$_ap_repo" | _gh_field html_url)"
  if [ -z "$_ap_def" ] || [ -z "$_AF_ROOT" ]; then
    _AF_WHY="could not read the repository's default branch and URL"
    return 1
  fi
  if ! _gh_try GET "$_GH_API/git/ref/heads/$_TALOS_EVIDENCE_BRANCH" >/dev/null 2>&1; then
    _ap_base="$(_gh_try GET "$_GH_API/git/ref/heads/$(_gh_urlenc "$_ap_def" /)" | _gh_field object.sha)"
    if [ -z "$_ap_base" ]; then
      _AF_WHY="could not read the head of the default branch '$_ap_def' to create $_TALOS_EVIDENCE_BRANCH"
      return 1
    fi
    _gh_try POST "$_GH_API/git/refs" "$(python3 -I -c 'import json, sys; print(json.dumps({"ref": "refs/heads/" + sys.argv[1], "sha": sys.argv[2]}))' "$_TALOS_EVIDENCE_BRANCH" "$_ap_base")" >/dev/null \
      || { _AF_WHY="could not create the $_TALOS_EVIDENCE_BRANCH branch"; return 1; }
  fi
}

_gh_attach_files() {
  local _af_pr="$1" _af_sha _af_sha8 _af_root _af_i=0
  local _af_f _af_name _af_old _af_pl _af_manifest
  shift
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] GET $_GH_API/pulls/$_af_pr (.head.sha); GET $_GH_API/git/ref/heads/$_TALOS_EVIDENCE_BRANCH, else POST $_GH_API/git/refs from the default branch; for each file PUT $_GH_API/contents/pr-$_af_pr/<sha8>/<name> (branch $_TALOS_EVIDENCE_BRANCH, body from a file); then upsert-pr-comment's calls for <!-- talos:qa-evidence -->"
    return 0
  fi
  _af_manifest="$(mktemp)" && [ -n "$_af_manifest" ] || { echo "pipeline-vcs: attach-files: could not create a temp file; nothing posted" >&2; exit 1; }
  _talos_on_exit 'rm -f "'"$_af_manifest"'"'
  _vcs_evidence_bind "$_af_pr"
  _af_sha="$_ATT_HEAD"
  if [ -z "$_af_sha" ]; then
    _af_sha8="PR #$_af_pr"
    _AF_WHY="could not resolve the head SHA of PR #$_af_pr"
  else
    _af_sha8="${_af_sha:0:8}"
    _AF_WHY=""
    _gh_attach_prepare || :
    _af_root="$_AF_ROOT"
  fi
  if [ -z "$_AF_WHY" ]; then
    _af_pl="$(mktemp)" && [ -n "$_af_pl" ] || _AF_WHY="could not create a temp file"
  fi
  if [ -n "$_AF_WHY" ]; then
    echo "pipeline-vcs: attach-files: $_AF_WHY; no file attached" >&2
    _vcs_shared_attach_miss_all "$_af_manifest" "$_AF_WHY"
    _vcs_shared_attach_post "$_af_pr" "$_af_sha8" "$_af_manifest" _gh_upc_read _gh_upc_write _gh_user_login
    return
  fi
  for _af_f in "$@"; do
    _af_name="${_ATT_NAMES[$_af_i]}"
    _af_i=$((_af_i + 1))
    _vcs_evidence_fence upload || { rm -f "${_af_pl:?}"; exit 1; }
    _gh_attach_put "$_af_f" "$_af_name" "pr-$_af_pr/$_af_sha8/$_af_name" "QA evidence for PR #$_af_pr at $_af_sha8: $_af_name" "$_af_root" "$_af_manifest" "$_af_pl"
  done
  rm -f "${_af_pl:?}"
  _vcs_shared_attach_post "$_af_pr" "$_af_sha8" "$_af_manifest" _gh_upc_read _gh_upc_write _gh_user_login
}

# _gh_attach_put <file> <name> <path> <commit message> <repo url> <manifest> <payload file>
#   One file committed to the evidence branch at <path> (contents API): its markdown
#   line, or its `not attached` line, is added to <manifest>.
_gh_attach_put() {
  local _ap_old
  # A file already at that path (a retried round at the same head) needs its blob sha.
  _ap_old="$(_gh_try GET "$_GH_API/contents/$3?ref=$_TALOS_EVIDENCE_BRANCH" 2>/dev/null | _gh_field sha)" || _ap_old=""
  # The JSON is staged in a file that reaches the transport on stdin: a video is
  # far over the 128 KiB a single argument can carry.
  if python3 -I -c '
import base64, json, sys
path, msg, branch, old, out = sys.argv[1:6]
body = {"message": msg, "branch": branch, "content": base64.b64encode(open(path, "rb").read()).decode("ascii")}
if old:
    body["sha"] = old
open(out, "w").write(json.dumps(body))
' "$1" "$4" "$_TALOS_EVIDENCE_BRANCH" "$_ap_old" "$7"; then
    # Not in a command substitution: _GH_STATUS and _GH_ERR_BODY must survive the call.
    _GH_STATUS=""; _GH_ERR_BODY=""
    if _with_retry "$VERB" _gh_once PUT "$_GH_API/contents/$3" "$_GH_JSON" "$7" >/dev/null; then
      _vcs_shared_attach_md "$2" "$5/blob/$_TALOS_EVIDENCE_BRANCH/$3?raw=true" >> "$6"
    else
      echo "pipeline-vcs: $VERB: could not upload '$2'; listed as not attached" >&2
      _vcs_shared_attach_miss "$6" "$2" "$(printf '%s' "$_GH_ERR_BODY" | _gh_field message 2>/dev/null)" "$_GH_STATUS"
    fi
  else
    _vcs_shared_attach_miss "$6" "$2" "could not read the file"
  fi
}

# _gh_attach_design <issue> <file>... -- attach-design (#1659): the files go to
# issue-<n>/design/<name> on the evidence branch and ONE `talos:design` comment on
# the issue lists them (a call replaces its own column's earlier files). As
# attach-files, a file or a step that fails is a `not attached` line and the
# comment is posted.
_gh_attach_design() {
  local _ad_n="$1" _ad_i=0 _ad_f _ad_name _ad_manifest _ad_pl="" _ad_root=""
  shift
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] GET $_GH_API; GET $_GH_API/git/ref/heads/$_TALOS_EVIDENCE_BRANCH, else POST $_GH_API/git/refs from the default branch; for each file PUT $_GH_API/contents/issue-$_ad_n/$_ATT_SUB/<name> (branch $_TALOS_EVIDENCE_BRANCH, body from a file); then upsert-pr-comment's calls on issue $_ad_n for <!-- talos:design -->"
    return 0
  fi
  _ad_manifest="$(mktemp)" && [ -n "$_ad_manifest" ] || { echo "pipeline-vcs: attach-design: could not create a temp file; nothing posted" >&2; exit 1; }
  _talos_on_exit 'rm -f "'"$_ad_manifest"'"'
  if [ -n "$_ATT_MERGED" ]; then  # --merged (#1661): no file, only the comment
    _ATT_HEADING="Design for #$_ad_n" _ATT_MARKER=design
    _vcs_shared_attach_post "$_ad_n" "" "$_ad_manifest" _gh_upc_read _gh_upc_write _gh_user_login
    return
  fi
  _AF_WHY=""
  _gh_attach_prepare || :
  _ad_root="$_AF_ROOT"
  [ -n "$_AF_WHY" ] || { _ad_pl="$(mktemp)" && [ -n "$_ad_pl" ] || _AF_WHY="could not create a temp file"; }
  _ATT_HEADING="Design for #$_ad_n" _ATT_MARKER=design
  if [ -n "$_AF_WHY" ]; then
    echo "pipeline-vcs: attach-design: $_AF_WHY; no file attached" >&2
    _vcs_shared_attach_miss_all "$_ad_manifest" "$_AF_WHY"
    _vcs_shared_attach_post "$_ad_n" "" "$_ad_manifest" _gh_upc_read _gh_upc_write _gh_user_login
    return
  fi
  for _ad_f in "$@"; do
    _ad_name="${_ATT_NAMES[$_ad_i]}"
    _ad_i=$((_ad_i + 1))
    _gh_attach_put "$_ad_f" "$_ad_name" "issue-$_ad_n/$_ATT_SUB/$_ad_name" "Design for #$_ad_n: $_ad_name" "$_ad_root" "$_ad_manifest" "$_ad_pl"
  done
  rm -f "${_ad_pl:?}"
  _vcs_shared_attach_post "$_ad_n" "" "$_ad_manifest" _gh_upc_read _gh_upc_write _gh_user_login
}

# evidence-prune on GitHub (#817): the callbacks of _vcs_shared_evidence_prune. The
# removal is the Git Data API's three calls (a tree without the paths, a commit on
# it, the ref moved to it); only the last one changes the branch.
_EP_GH_HEAD="" _EP_GH_TREE="" _EP_BODY=""

# _gh_ev_call <METHOD> <path> [<json>] -- one call; sets _EP_BODY, and on a refusal
# _EP_ST (the HTTP status) and _EP_MSG (GitHub's message). 0 on a 2xx.
_gh_ev_call() {
  local _ec_o _ec_e _ec_f="" _ec_rc=0
  _ec_o="$(mktemp)" && _ec_e="$(mktemp)" || return 1
  if [ $# -ge 3 ]; then
    _ec_f="$(mktemp)" && printf '%s' "$3" > "$_ec_f" || { rm -f "${_ec_o:?}" "${_ec_e:?}"; return 1; }
  fi
  _GH_STATUS=""; _GH_ERR_BODY=""
  # Not in a command substitution: _GH_STATUS and _GH_ERR_BODY must survive the call.
  _with_retry "$VERB" _gh_once "$1" "$2" "$_GH_JSON" "$_ec_f" >"$_ec_o" 2>"$_ec_e" || _ec_rc=$?
  _EP_BODY="$(cat "$_ec_o")"
  _EP_ST="$_GH_STATUS"
  _EP_MSG=""
  if [ "$_ec_rc" -ne 0 ]; then
    _EP_MSG="$(printf '%s' "$_GH_ERR_BODY" | _gh_field message 2>/dev/null)" || _EP_MSG=""
    [ -n "$_EP_ST" ] || _EP_MSG="$(cat "$_ec_e")"
  fi
  rm -f "${_ec_o:?}" "${_ec_e:?}" ${_ec_f:+"$_ec_f"}
  return "$_ec_rc"
}

_gh_ev_list() {
  _gh_ev_call GET "$_GH_API/git/ref/heads/$_TALOS_EVIDENCE_BRANCH" || { [ "$_EP_ST" = 404 ] && return 3; return 1; }
  _EP_GH_HEAD="$(printf '%s' "$_EP_BODY" | _gh_field object.sha)"
  [ -n "$_EP_GH_HEAD" ] || { _EP_ST=200; _EP_MSG="the branch head names no commit"; return 1; }
  _gh_ev_call GET "$_GH_API/git/trees/$_EP_GH_HEAD?recursive=1" || return 1
  # A truncated tree is a refused read: pruning from part of the branch could miss files.
  _EP_GH_TREE="$(printf '%s' "$_EP_BODY" | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(4)
if d.get("truncated"):
    sys.exit(3)
open(sys.argv[1], "w").write("".join(e["path"] + "\n" for e in d.get("tree") or [] if e.get("type") == "blob"))
print(d.get("sha") or "")' "$1")" || { _EP_ST=200; _EP_MSG="the evidence tree is truncated or unreadable; nothing pruned"; return 1; }
  [ -n "$_EP_GH_TREE" ] || { _EP_ST=200; _EP_MSG="the evidence tree has no sha"; return 1; }
}

# _gh_list_sprint (#1136) -- the `list-sprint` verb: every page of the items of
# the board project (GraphQL, 100 a page, bounded as pipeline-status.sh bounds
# its item walk), then the one parser, `pipeline-next.py sprint-items`. A partial
# board is never an answer. With board.token_command set (#1593) the reads go
# over curl with its token; this is the verb's last call, so the switch stays.
_TALOS_SPRINT_QUERY='query($owner: String!, $num: Int!, $after: String) {
  repositoryOwner(login: $owner) { ... on ProjectV2Owner { projectV2(number: $num) {
    items(first: 100, after: $after) {
      nodes {
        content { __typename ... on Issue { number state repository { nameWithOwner } } }
        fieldValues(first: 50) { nodes { __typename ... on ProjectV2ItemFieldIterationValue {
          startDate duration field { ... on ProjectV2IterationField { name } } } } }
      }
      pageInfo { hasNextPage endCursor }
    } } } } }'

_gh_list_sprint() {
  local _num _owner _max="${TALOS_BOARD_MAX_PAGES:-50}" _page=0 _after="" _payload _resp _pages=""
  _num="$(cfg board.project_number)"
  _owner="$(cfg board.owner)"
  [ -n "$_owner" ] || _owner="${REPO%%/*}"
  case "$_max" in ''|*[!0-9]*|0) _max=50 ;; esac
  case "$_num" in
    ''|*[!0-9]*) echo "pipeline-vcs: list-sprint: board.project_number is not set" >&2; return 1 ;;
  esac
  case "$REPO" in
    ?*/?*) ;;
    *) echo "pipeline-vcs: list-sprint: cannot determine the repository (set vcs.repo)" >&2; return 1 ;;
  esac
  [ "$DRY_RUN" = "true" ] && { echo "[dry-run] POST graphql repositoryOwner($_owner).projectV2($_num).items (100 a page, up to $_max pages) | the open issues of $REPO in the current iteration"; return 0; }
  if [ -n "$(cfg board.token_command)" ]; then
    declare -F _talos_token_get >/dev/null || . "$SCRIPT_DIR/pipeline-token.sh"
    _talos_token_get board.token_command || {
      echo "pipeline-vcs: list-sprint: reason=board-token-command-failed (board.token_command failed or printed no token)" >&2
      return 1
    }
    _GH_XPORT=curl _GH_TOKEN="$_TALOS_TOKEN"
  fi
  while :; do
    _page=$((_page + 1))
    if [ "$_page" -gt "$_max" ]; then
      echo "pipeline-vcs: list-sprint: read stopped at the $_max-page cap; a partial sprint is not printed" >&2
      return 1
    fi
    _payload="$(python3 -I -c '
import json, sys
print(json.dumps({"query": sys.argv[1], "variables": {"owner": sys.argv[2], "num": int(sys.argv[3]), "after": sys.argv[4] or None}}))' \
      "$_TALOS_SPRINT_QUERY" "$_owner" "$_num" "$_after")" || return 1
    _resp="$(_gh_try POST graphql "$_payload")" || return 1
    _pages="$_pages$_resp"$'\n'
    # The next page's cursor, empty on the last page.
    _after="$(printf '%s' "$_resp" | python3 -I -c '
import json, sys
info = json.load(sys.stdin)["data"]["repositoryOwner"]["projectV2"]["items"]["pageInfo"]
cursor = info.get("endCursor") or ""
if info.get("hasNextPage") and not cursor:
    sys.exit(1)
print(cursor if info.get("hasNextPage") else "")' 2>/dev/null)" || {
      echo "pipeline-vcs: list-sprint: project #$_num of '$_owner' could not be read" >&2
      return 1
    }
    [ -n "$_after" ] || break
  done
  printf '%s' "$_pages" | python3 -I "$SCRIPT_DIR/pipeline-next.py" sprint-items --repo "$REPO" --field "$(cfg board.iteration_field)"
}

_gh_ev_state() {
  _gh_ev_call GET "$_GH_API/pulls/$1" || return 1
  printf '%s' "$_EP_BODY" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
print("merged" if d.get("merged_at") else d.get("state") if d.get("state") in ("open", "closed") else "")'
}

_gh_ev_newest() {
  _gh_ev_call GET "$_GH_API/commits?sha=$_TALOS_EVIDENCE_BRANCH&path=pr-$1&per_page=1" || return 1
  printf '%s' "$_EP_BODY" | python3 -I -c '
import json, sys
c = (json.load(sys.stdin) or [{}])[0].get("commit") or {}
print((c.get("committer") or c.get("author") or {}).get("date") or "")'
}

_gh_ev_remove() {
  local _er_tree _er_commit
  _gh_ev_call POST "$_GH_API/git/trees" "$(python3 -I -c '
import json, sys
paths = [l for l in open(sys.argv[1]).read().split("\n") if l]
print(json.dumps({"base_tree": sys.argv[2], "tree": [{"path": p, "mode": "100644", "type": "blob", "sha": None} for p in paths]}))' "$1" "$_EP_GH_TREE")" || return 1
  _er_tree="$(printf '%s' "$_EP_BODY" | _gh_field sha)"
  [ -n "$_er_tree" ] || { _EP_ST=200; _EP_MSG="the new tree has no sha"; return 1; }
  _gh_ev_call POST "$_GH_API/git/commits" "$(python3 -I -c '
import json, sys
print(json.dumps({"message": "Prune QA evidence of finished PRs", "tree": sys.argv[1], "parents": [sys.argv[2]]}))' "$_er_tree" "$_EP_GH_HEAD")" || return 1
  _er_commit="$(printf '%s' "$_EP_BODY" | _gh_field sha)"
  [ -n "$_er_commit" ] || { _EP_ST=200; _EP_MSG="the new commit has no sha"; return 1; }
  # No force: a branch that moved since the read is refused, not overwritten.
  _gh_ev_call PATCH "$_GH_API/git/refs/heads/$_TALOS_EVIDENCE_BRANCH" "$(python3 -I -c '
import json, sys
print(json.dumps({"sha": sys.argv[1]}))' "$_er_commit")"
}

# ─────────────────────────────────────────────────────────────────────────────
# GITHUB ADAPTER  (providers `github` and `github-api`)
# ─────────────────────────────────────────────────────────────────────────────
_github() {
  _gh_init
  local verb="$1"; shift
  case "$verb" in
    assign-issue)
      _vcs_shared_assign_issue "${1:-}" _gh_assignees_get _gh_assignee_add _gh_user_login
      ;;
    assign-pr)
      # A PR is an issue on the issues API, so the issue calls serve it (#775).
      _vcs_shared_assign_pr "${1:-}" _gh_assignees_get _gh_assignee_add _gh_user_login
      ;;
    current-user)
      _vcs_shared_print_current_user _gh_user_login
      exit $?
      ;;
    user-id)
      _gh_user_id "${1:-}"
      exit $?
      ;;
    issue-assignees)
      _vcs_shared_issue_assignees "${1:-}" _gh_assignees_get || exit 1
      ;;
    unassign-issue)
      _vcs_shared_unassign_issue "${1:-}" "${2:-}" _gh_assignees_get _gh_assignee_remove || exit 1
      ;;
    list-assignees)
      # One paginated request, the list-issues endpoint (#560).
      local _la_raw
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues?state=open&per_page=100 (paginated; assignees per issue)"; return 0; }
      _la_raw="$(_gh_pages "$_GH_API/issues?state=open&per_page=100")" || exit 1
      printf '%s' "$_la_raw" | _vcs_shared_assignee_map github || exit 1
      ;;
    upsert-pr-comment)
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues/$1/comments?per_page=100 (paginated; newest own comment ending in <!-- talos:$2 -->); then PATCH $_GH_API/issues/comments/<id> (body on stdin), or POST $_GH_API/issues/$1/comments when there is none; no write when the body is unchanged"; return 0; }
      _vcs_shared_upsert_pr_comment "${1:-}" "${2:-}" "${3:-}" _gh_upc_read _gh_upc_write _gh_user_login
      ;;
    attach-files)
      _gh_attach_files "$@"
      ;;
    attach-design)
      _gh_attach_design "$@"
      ;;
    evidence-prune)
      # evidence-prune [--merged] [--older-than <days>] [--list] (#817): the pr-<n>/
      # folders of merged or closed (or old) PRs leave the evidence branch in one commit.
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/git/ref/heads/$_TALOS_EVIDENCE_BRANCH; GET $_GH_API/git/trees/<head>?recursive=1; per pr-<n> folder GET $_GH_API/pulls/<n> (merged_at, state) and, with --older-than, GET $_GH_API/commits?sha=$_TALOS_EVIDENCE_BRANCH&path=pr-<n>&per_page=1; then the one commit: POST $_GH_API/git/trees (base_tree, sha null per file), POST $_GH_API/git/commits, PATCH $_GH_API/git/refs/heads/$_TALOS_EVIDENCE_BRANCH (no force); no write with --list"; return 0; }
      _vcs_shared_evidence_prune github _gh_ev_list _gh_ev_state _gh_ev_newest _gh_ev_remove || exit 1
      ;;
    mark-needs-owner)
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues/$1/comments (read-comments); unless the newest trusted marker comment already has this body and is unanswered: POST $_GH_API/issues/$1/comments; POST $_GH_API/issues/$1/labels ($_TALOS_NEEDS_OWNER_LABEL)"; return 0; }
      _vcs_shared_mark_needs_owner "${1:-}" "${2-}" _gh_no_post_comment _gh_no_label_add _gh_user_login
      ;;
    list-needs-owner)
      # --issue <N> (#1208) is the scoped collect's read: the owner state of one
      # issue, never the label-wide list and never another issue's thread.
      # `--issue <n>` and `--clear-answered` do not go together, and the number is
      # numeric: both are refused for every provider by the argument check above.
      local _ln_scope="" _ln_rest=()
      while [ $# -gt 0 ]; do
        case "$1" in
          --issue) _ln_scope="${2:-}"; shift ;;
          *) _ln_rest+=("$1") ;;
        esac
        shift
      done
      if [ "$DRY_RUN" = "true" ]; then
        if [ -n "$_ln_scope" ]; then
          echo "[dry-run] GET $_GH_API/issues/$_ln_scope; read-comments $_ln_scope when it carries $_TALOS_NEEDS_OWNER_LABEL"
        else
          echo "[dry-run] GET $_GH_API/issues?state=open&labels=$_TALOS_NEEDS_OWNER_LABEL_URL&per_page=100 (paginated); read-comments per item"
        fi
        case " ${_ln_rest[*]-} " in
          *" --clear-answered "*) echo "[dry-run] for each answered item: DELETE $_GH_API/issues/<n>/labels/$_TALOS_NEEDS_OWNER_LABEL_URL" ;;
        esac
        return 0
      fi
      _LN_SCOPE_N="$_ln_scope"
      if [ -n "$_ln_scope" ]; then
        _vcs_shared_list_needs_owner _gh_no_items_one _gh_no_label_remove _gh_user_login ${_ln_rest[@]+"${_ln_rest[@]}"}
      else
        _vcs_shared_list_needs_owner _gh_no_items _gh_no_label_remove _gh_user_login ${_ln_rest[@]+"${_ln_rest[@]}"}
      fi
      ;;
    list-sprint)
      _gh_list_sprint || exit 1
      ;;
    list-default-commits)
      # The scoreboard's revert read (#800): the base branch's commits, newest first.
      # Without base_branch the commits endpoint answers for the default branch.
      local _ldc_since _ldc_ep="$_GH_API/commits?per_page=100" _ldc_raw
      _ldc_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      [ -n "$BASE_BRANCH" ] && _ldc_ep="${_ldc_ep}&sha=${BASE_BRANCH}"
      [ -n "$_ldc_since" ] && _ldc_ep="${_ldc_ep}&since=${_ldc_since}T00:00:00Z"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_ldc_ep (paginated via Link headers, up to $_VCS_READ_MAX_PAGES pages)"; return 0; }
      _ldc_raw="$(_gh_pages "$_ldc_ep" "$_VCS_READ_MAX_PAGES" commits "" strict)" || exit 1
      printf '%s' "$_ldc_raw" | _vcs_commits_shape github || exit 1
      ;;
    list-regresses)
      # The scoreboard's fix-forward read (#800): the `**Regresses:** #<n>` lines of
      # every issue and PR (the issues endpoint returns both, in any state).
      local _lr_since _lr_ep="$_GH_API/issues?state=all&per_page=100" _lr_raw
      _lr_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      [ -n "$_lr_since" ] && _lr_ep="${_lr_ep}&since=${_lr_since}T00:00:00Z"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_lr_ep (paginated via Link headers, up to $_VCS_READ_MAX_PAGES pages) | the **Regresses:** lines"; return 0; }
      _lr_raw="$(_gh_pages "$_lr_ep" "$_VCS_READ_MAX_PAGES" "issues and PRs" "" strict)" || exit 1
      _lr_raw="$(printf '%s' "$_lr_raw" | _vcs_regresses_items github)" || exit 1
      printf '%s' "$_lr_raw" | _vcs_regresses_shape "$_lr_since" || exit 1
      ;;
    list-merged-prs)
      # The map's merged read (#889): PRs merged into this config's base branch
      # since a date, newest first, with the issue each closes. REST has no merged
      # state, so closed PRs come newest-updated first and the read ends at the
      # first page older than --since (a merge is never older than its update).
      local _lm_since _lm_ep="$_GH_API/pulls?state=closed&sort=updated&direction=desc&per_page=100" _lm_raw
      _lm_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      [ -n "$BASE_BRANCH" ] && _lm_ep="${_lm_ep}&base=${BASE_BRANCH}"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_lm_ep (paginated via Link headers, up to $_VCS_READ_MAX_PAGES pages) | keep merged_at set${_lm_since:+ since $_lm_since}"; return 0; }
      _lm_raw="$(_gh_pages "$_lm_ep" "$_VCS_READ_MAX_PAGES" "merged PRs" "" strict "$_lm_since")" || exit 1
      printf '%s' "$_lm_raw" | _vcs_merged_prs_shape github "$_lm_since" "$REPO" || exit 1
      ;;
    list-issues)
      # The REST issues endpoint returns pull requests too (they carry a
      # `pull_request` key): drop them. --no-body (#449) leaves `body` out of
      # every item, for callers that only need number/title/labels.
      # --issue <N> (#1208) is the scoped collect's read: one GET issues/<N>
      # instead of every page of the open-issue list, with the item's `assignees`
      # kept so the claim filter needs no bulk list-assignees read either. A
      # closed issue, a pull request and an unknown number all answer the empty
      # list, which is exactly what the open-issue list did not hold.
      # The flag is found in any argument position (#1212 review): a leading
      # `--no-body` must not silently fall through to the full open-issue list.
      local _ls_has_scope=0 _ls_a
      for _ls_a in "$@"; do
        [ "$_ls_a" = "--issue" ] && { _ls_has_scope=1; break; }
      done
      if [ "$_ls_has_scope" -eq 1 ]; then
        local _ls_n="" _ls_nobody=0 _ls_f="" _ls_rc=0 _ls_out=""
        while [ $# -gt 0 ]; do
          case "$1" in
            --issue) _ls_n="${2:-}"; shift ;;
            --no-body) _ls_nobody=1 ;;
            *) echo "pipeline-vcs: list-issues: --issue takes one number and --no-body, got '$1'" >&2; exit 1 ;;
          esac
          shift
        done
        case "$_ls_n" in
          ''|*[!0-9]*) echo "pipeline-vcs: list-issues: --issue expects an issue number, got '$_ls_n'" >&2; exit 1 ;;
        esac
        [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues/$_ls_n (one issue, with its assignees)"; return 0; }
        _ls_f="$(mktemp)" || exit 1
        _gh_issue_cached "$_ls_n" "$_ls_f" || _ls_rc=$?
        if [ "$_ls_rc" -ne 0 ]; then
          if [ "$_GH_STATUS" != "404" ]; then rm -f "$_ls_f"; exit 1; fi
          rm -f "$_ls_f"; printf '[]'; return 0
        fi
        _ls_out="$(NO_BODY="$_ls_nobody" python3 -I -c '
import json, os, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(d, dict) or isinstance(d.get("number"), bool) or not isinstance(d.get("number"), int):
    sys.exit(1)
out = []
if "pull_request" not in d and str(d.get("state", "open")).lower() != "closed":
    item = {"number": d["number"], "title": d.get("title") or "",
            "labels": [{"name": l.get("name")} for l in (d.get("labels") or []) if isinstance(l, dict)],
            "body": d.get("body") or "",
            "author": {"login": (d.get("user") or {}).get("login", "")},
            "assignees": [{"login": a.get("login")} for a in (d.get("assignees") or []) if isinstance(a, dict)]}
    if os.environ.get("NO_BODY") == "1":
        del item["body"]
    out = [item]
print(json.dumps(out))' < "$_ls_f")" || { rm -f "$_ls_f"; exit 1; }
        rm -f "$_ls_f"
        printf '%s' "$_ls_out"
        return
      fi
      local _li_nobody=0 _li_raw
      [ "${1:-}" = "--no-body" ] && _li_nobody=1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues?state=open&per_page=100 (paginated via Link headers until exhausted)"; return 0; }
      _li_raw="$(_gh_pages "$_GH_API/issues?state=open&per_page=100")" || exit 1
      printf '%s' "$_li_raw" | NO_BODY="$_li_nobody" python3 -I -c "
import json, os, sys
items = json.load(sys.stdin)
out = [{'number': i.get('number'), 'title': i.get('title', ''),
        'labels': [{'name': l.get('name')} for l in (i.get('labels') or [])],
        'body': i.get('body') or '',
        'author': {'login': (i.get('user') or {}).get('login', '')}}
       for i in items if 'pull_request' not in i]
if os.environ.get('NO_BODY') == '1':
    for i in out:
        del i['body']
print(json.dumps(out))
"
      ;;
    view-issue)
      local _vi_n="${1:-}" _vi_spec=false _vi_since=false _vi_issue _vi_comments _vi_meta
      shift
      while [ $# -gt 0 ]; do
        case "$1" in
          --spec) _vi_spec=true ;;
          --since-stage) _vi_since=true ;;
        esac
        shift
      done
      _gh_num "$verb" issue "$_vi_n"
      if [ "$DRY_RUN" = "true" ]; then
        if [ "$_vi_spec" = "true" ]; then
          echo "[dry-run] GET $_GH_API/issues/$_vi_n; read-comments $_vi_n (filter to latest **PM spec:** comment, bare or under the pm or threat stage header line, dropping talos: markers and **Agent:** verdicts)"
        elif [ "$_vi_since" = "true" ]; then
          echo "[dry-run] GET $_GH_API/issues/$_vi_n; read-comments $_vi_n (keep the latest **PM spec:** / **Agent:** comment and the comments after it)"
        else
          echo "[dry-run] GET $_GH_API/issues/$_vi_n; GET $_GH_API/issues/$_vi_n/comments (paginated)"
        fi
        return 0
      fi
      _vi_issue="$(_gh_req GET "$_GH_API/issues/$_vi_n")" || exit 1
      if [ "$_vi_spec" = "true" ] || [ "$_vi_since" = "true" ]; then
        _vi_comments="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "$_vi_n" --work-item ${REPO:+--repo "$REPO"})" || exit 1
        _vi_meta="$(printf '%s' "$_vi_issue" | python3 -I -c "
import json, sys
d = json.load(sys.stdin)
print(json.dumps({'title': d.get('title', ''), 'body': d.get('body') or '',
                  'author': {'login': (d.get('user') or {}).get('login') or ''},
                  'labels': [{'name': l['name']} for l in d.get('labels', [])]}))
")"
        if [ "$_vi_spec" = "true" ]; then
          _vi_spec_answer "$_vi_n" _gh_design_events "$_vi_meta" "$_vi_comments" _gh_user_login
        else
          _vi_delta_filter "$_vi_meta" "$_vi_comments" _gh_user_login
        fi
        return
      fi
      _vi_comments="$(_gh_comments_obj "$_vi_n")" || exit 1
      printf '%s\n%s' "$_vi_comments" "$_vi_issue" | python3 -I -c "
import json, sys
head, _, issue = sys.stdin.read().partition('\n')
d = json.loads(issue)
print(json.dumps({
    'title': d.get('title', ''),
    'body': d.get('body') or '',
    'state': d.get('state', ''),
    'labels': [{'name': l['name']} for l in d.get('labels', [])],
    'comments': [dict(c, url=c.get('html_url', '')) for c in json.loads(head)['comments']]}))
"
      ;;
    comment-issue)
      local n="$1" body="$2"
      _gh_num "$verb" issue "$n"
      if [ "$DRY_RUN" = "true" ]; then
        if [ "$ALLOW_CLOSED" = "true" ]; then
          echo "[dry-run] POST $_GH_API/issues/$n/comments body=$body (--allow-closed; URL on stdout)"
        else
          echo "[dry-run] GET $_GH_API/issues/$n (state check); POST $_GH_API/issues/$n/comments body=$body (URL on stdout)"
        fi
        return 0
      fi
      _gh_comment_state_gate issue "$n"
      _gh_post_comment "$n" "$body"
      if [ "$_GH_UNVERIFIED" = "true" ]; then
        echo "talos:comment-state-unverified target=issue#$n reason=state-check-failed"
      fi
      ;;
    close-issue)
      local n="$1" body="${2:-resolved}"
      _gh_num "$verb" issue "$n"
      if [ "$DRY_RUN" = "true" ]; then
        if [ -n "$_TALOS_NO_COMMENT" ]; then
          echo "[dry-run] PATCH $_GH_API/issues/$n state=closed (--no-comment)"
        else
          echo "[dry-run] POST $_GH_API/issues/$n/comments body=$body; PATCH $_GH_API/issues/$n state=closed"
        fi
        return 0
      fi
      [ -n "$_TALOS_NO_COMMENT" ] || _gh_post_comment "$n" "$body" >/dev/null
      _gh_req PATCH "$_GH_API/issues/$n" '{"state":"closed"}' >/dev/null || exit 1
      echo "Closed issue #$n"
      ;;
    label-issue)
      local n="$1"; shift
      _parse_label_args "$@"
      _gh_label_edit issue "$n"
      ;;
    check-epic-acceptance)
      # Fetches the epic's body and delegates to the shared checklist scan.
      local n="${1:-}" _cea_issue
      [ -z "$n" ] && { echo "pipeline-vcs: check-epic-acceptance: missing issue number" >&2; exit 1; }
      _gh_num "$verb" issue "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues/$n | scan for unticked '- [ ]' checklist lines"; return 0; }
      _cea_issue="$(_gh_req GET "$_GH_API/issues/$n")" || exit 1
      printf '%s' "$_cea_issue" | _gh_field body | _epic_acceptance_scan
      ;;
    create-issue)
      local title="$1" body_file="$2"; shift 2
      local label_args=() _ci_resp _ci_payload
      while [ $# -gt 0 ]; do
        case "$1" in
          --label) [ $# -ge 2 ] || _vcs_flag_needs_value --label "create-issue <title> <body-file> [--label <label>]..."; label_args+=("$2"); shift 2 ;;
          *) shift ;;
        esac
      done
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] POST $_GH_API/issues title=$title labels=${label_args[*]:-<none>}"; return 0; }
      [ -r "$body_file" ] || { echo "pipeline-vcs: create-issue: cannot read '$body_file'" >&2; exit 1; }
      _ci_payload="$(python3 -I -c 'import json, sys; print(json.dumps({"title": sys.argv[1], "body": sys.stdin.read(), "labels": sys.argv[2:]}))' \
        "$title" ${label_args[@]+"${label_args[@]}"} < "$body_file")"
      _ci_resp="$(_gh_req POST "$_GH_API/issues" "$_ci_payload")" || exit 1
      printf '%s' "$_ci_resp" | python3 -I -c "
import json, sys
d = json.load(sys.stdin)
print(d.get('html_url') or d.get('url') or d.get('number', ''))
"
      # Assign the new issue (#299) -- stdout stays the URL alone.
      _vcs_shared_assign_issue "$(printf '%s' "$_ci_resp" | _gh_field number 2>/dev/null)" \
        _gh_assignees_get _gh_assignee_add _gh_user_login >&2
      _gh_board_add_new "$(printf '%s' "$_ci_resp" | _gh_field number 2>/dev/null)" ${label_args[@]+"${label_args[@]}"}
      ;;
    create-pr)
      local branch="$1" title="$2" body_file="$3" _cp_draft=false _cp_payload _cp_line _cp_n
      [ "$_PR_DRAFT" = "true" ] && _cp_draft=true
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] POST $_GH_API/pulls head=$branch base=${BASE_BRANCH:-<default branch>} title=$title draft=$_cp_draft"; return 0; }
      [ -r "$body_file" ] || { echo "pipeline-vcs: create-pr: cannot read '$body_file'" >&2; exit 1; }
      if [ -z "$BASE_BRANCH" ]; then
        BASE_BRANCH="$(_gh_req GET "$_GH_API" | _gh_field default_branch)"
        [ -n "$BASE_BRANCH" ] || { echo "pipeline-vcs: create-pr: could not resolve the default branch" >&2; exit 1; }
      fi
      _cp_payload="$(python3 -I -c 'import json, sys
print(json.dumps({"title": sys.argv[1], "head": sys.argv[2], "base": sys.argv[3],
                  "draft": sys.argv[4] == "true", "body": sys.stdin.read()}))' \
        "$title" "$branch" "$BASE_BRANCH" "$_cp_draft" < "$body_file")"
      # (#549) One line, `PR #<n> <url>`: the caller needs no view-pr to learn
      # either. The number is the API's own, else the URL's tail; an answer with
      # neither is a failure, never a guessed PR.
      _cp_line="$(_gh_req POST "$_GH_API/pulls" "$_cp_payload" | python3 -I -c '
import json, re, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(d, dict):
    sys.exit(1)
url = d.get("html_url") if isinstance(d.get("html_url"), str) else ""
num = d.get("number")
if not isinstance(num, int) or isinstance(num, bool):
    m = re.search(r"/pull/([0-9]+)$", url)
    num = int(m.group(1)) if m else None
if not url or num is None:
    sys.stderr.write("pipeline-vcs: create-pr: the API answer carries no PR number or URL\n")
    sys.exit(1)
print("PR #%d %s" % (num, url))')" || exit 1
      printf '%s\n' "$_cp_line"
      # Assign the new PR (#775) -- stdout stays the one PR line.
      _cp_n="${_cp_line#PR #}"
      _vcs_shared_assign_pr "${_cp_n%% *}" _gh_assignees_get _gh_assignee_add _gh_user_login >&2
      ;;
    ready-pr|draft-pr)
      # (#332) GraphQL is the one thing REST cannot do here: a PR's draft state
      # is only writable through a mutation on its node id.
      local _rd_n="${1:-}" _rd_mut=markPullRequestReadyForReview _rd_msg="is ready for review" _rd_node _rd_resp _rd_q
      _vcs_require_pr_id "$verb" "$_rd_n"
      [ "$verb" = "draft-pr" ] && { _rd_mut=convertPullRequestToDraft; _rd_msg="is a draft again"; }
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_rd_n (node id); POST graphql $_rd_mut"; return 0; }
      _rd_node="$(_gh_req GET "$_GH_API/pulls/$_rd_n" | _gh_field node_id)"
      [ -n "$_rd_node" ] || { echo "pipeline-vcs: $verb: could not read PR #$_rd_n" >&2; exit 1; }
      _rd_q="mutation(\$id: ID!) { $_rd_mut(input: {pullRequestId: \$id}) { pullRequest { isDraft } } }"
      local _rd_out _rd_route=ready_for_review
      [ "$verb" = "draft-pr" ] && _rd_route=convert_to_draft
      _rd_out="$(mktemp)" || exit 1
      # Not in a command substitution: _GH_STATUS must survive the call.
      if _GH_QUIET_403=1 _gh_try POST graphql "$(python3 -I -c '
import json, sys
print(json.dumps({"query": sys.argv[1], "variables": {"id": sys.argv[2]}}))' "$_rd_q" "$_rd_node")" > "$_rd_out"; then
        _rd_resp="$(cat "$_rd_out")"; rm -f "$_rd_out"
        printf '%s' "$_rd_resp" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
sys.exit(1 if d.get("errors") or not d.get("data") else 0)' \
          || { echo "pipeline-vcs: $verb: GitHub refused the change for PR #$_rd_n" >&2; exit 1; }
      elif [ "$_GH_STATUS" = 403 ]; then
        # A Claude Code cloud session refuses GraphQL and serves this one
        # change on its own REST route instead (#618).
        rm -f "$_rd_out"
        _gh_try POST "$_GH_API/pulls/$_rd_n/ccr/$_rd_route" '{}' >/dev/null \
          || { echo "pipeline-vcs: $verb: GitHub refused the change for PR #$_rd_n" >&2; exit 1; }
      else
        rm -f "$_rd_out"
        exit 1
      fi
      echo "PR #$_rd_n $_rd_msg"
      ;;
    pr-is-draft)
      # (#332) Fail closed: see _vcs_shared_pr_is_draft.
      _github_fetch_draft() { _gh_pull_cached "$1"; }
      _vcs_shared_pr_is_draft "${1:-}" draft "GET $_GH_API/pulls/${1:-} (.draft)" _github_fetch_draft
      ;;
    pr-ci-runs)
      # (#332) Number of `pull_request` workflow runs that executed for THIS PR:
      # the listed runs for its head branch whose pull_requests[] names this PR
      # (a reused branch name must not inflate it), minus `skipped` ones (a push
      # to a draft PR creates a run whose jobs the `draft != true` guard skips).
      # One paginated listing, so the count is one snapshot. Fail closed (exit
      # 2, never a short count) on a run with no pull_requests[] (a fork's), a
      # listing shorter than its total_count, or GitHub's 1000-result search cap.
      local _cr_n="${1:-}" _cr_head _cr_listing
      if ! _vcs_pr_id_numeric "$_cr_n"; then
        echo "pipeline-vcs: pr-ci-runs: PR id must be numeric (got '$_cr_n') -- unverified" >&2
        exit 2
      fi
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_cr_n (head branch); GET $_GH_API/actions/runs?event=pull_request&branch=<head>&per_page=100 (paginated)"; return 0; }
      _cr_head="$(_gh_try GET "$_GH_API/pulls/$_cr_n")" || {
        echo "pipeline-vcs: pr-ci-runs: could not fetch PR #$_cr_n -- unverified" >&2
        exit 2
      }
      _cr_head="$(printf '%s' "$_cr_head" | _gh_field head.ref)"
      [ -n "$_cr_head" ] || {
        echo "pipeline-vcs: pr-ci-runs: PR #$_cr_n has no head branch -- unverified" >&2
        exit 2
      }
      _cr_listing="$(_gh_pages "$_GH_API/actions/runs?event=pull_request&branch=$(_gh_urlenc "$_cr_head")&per_page=100" "" "workflow runs" workflow_runs)" || {
        echo "pipeline-vcs: pr-ci-runs: could not list workflow runs for PR #$_cr_n -- unverified" >&2
        exit 2
      }
      printf '%s' "$_cr_listing" | PR_N="$_cr_n" python3 -I -c '
import json, os, sys
n = int(os.environ["PR_N"])
page = json.load(sys.stdin)
total = page.get("total_count")
if type(total) is not int or total < 0 or total >= 1000:
    sys.exit(2)
runs = page["workflow_runs"]
if len(runs) != total:
    sys.exit(2)
count = 0
for run in runs:
    if not isinstance(run, dict):
        sys.exit(2)
    prs = run.get("pull_requests")
    if not isinstance(prs, list) or not prs:
        sys.exit(2)
    nums = []
    for p in prs:
        num = p.get("number") if isinstance(p, dict) else None
        if type(num) is not int:
            sys.exit(2)
        nums.append(num)
    if n in nums and run.get("conclusion") != "skipped":
        count += 1
print(count)
' || {
        echo "pipeline-vcs: pr-ci-runs: workflow runs for PR #$_cr_n are malformed, truncated, cannot be attributed to a PR, or are at GitHub's 1000-result cap -- unverified" >&2
        exit 2
      }
      ;;
    view-pr)
      local _vp_ref="${1:-}" _vp_pr
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_vp_ref"; return 0; }
      _vp_pr="$(_gh_pull "$_vp_ref")" || exit 1
      printf '%s' "$_vp_pr" | python3 -I -c "
import json, sys
d = json.load(sys.stdin)
head, base = d.get('head') or {}, d.get('base') or {}
print(json.dumps({'number': d.get('number'), 'title': d.get('title', ''),
                  'headRefName': head.get('ref', ''), 'headRefOid': head.get('sha', ''),
                  'baseRefName': base.get('ref', ''), 'baseRefOid': base.get('sha', ''),
                  'baseRepo': (base.get('repo') or {}).get('full_name', ''),
                  'labels': [{'name': l['name']} for l in d.get('labels', [])],
                  'url': d.get('html_url', ''), 'body': d.get('body') or ''}))
"
      ;;
    list-prs)
      # Lane scoping: only PRs targeting THIS config's base_branch, with baseRefName
      # so callers can verify. A repo-wide list let one lane adopt and merge another
      # lane's in-flight PR into the wrong base.
      local _lp_endpoint="$_GH_API/pulls?state=open&per_page=100" _lp_raw
      [ -n "$BASE_BRANCH" ] && _lp_endpoint="${_lp_endpoint}&base=${BASE_BRANCH}"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_lp_endpoint (paginated via Link headers until exhausted)"; return 0; }
      _lp_raw="$(_gh_pages "$_lp_endpoint")" || exit 1
      printf '%s' "$_lp_raw" | python3 -I -c "
import json, sys
items = json.load(sys.stdin)
def cross(i):
    # A fork PR (#346): head and base repos differ; a deleted fork has no head repo.
    h = ((i.get('head') or {}).get('repo') or {}).get('full_name')
    return h is None or h != ((i.get('base') or {}).get('repo') or {}).get('full_name')
print(json.dumps([{'number': i.get('number'), 'title': i.get('title', ''),
                   'headRefName': (i.get('head') or {}).get('ref', ''),
                   'baseRefName': (i.get('base') or {}).get('ref', ''),
                   'labels': [{'name': l.get('name')} for l in (i.get('labels') or [])],
                   'isCrossRepository': cross(i),
                   # (#1038) the head and the draft state, so collect asks neither pr-head nor pr-is-draft
                   'headRefOid': (i.get('head') or {}).get('sha', ''),
                   'isDraft': i.get('draft')}
                  for i in items]))
"
      ;;
    diff-pr)
      local _dp_n="${1:-}" _dp_stat=false _dp_raw
      shift
      while [ $# -gt 0 ]; do
        case "$1" in
          --stat) _dp_stat=true ;;
        esac
        shift
      done
      _gh_num "$verb" PR "$_dp_n"
      if [ "$DRY_RUN" = "true" ]; then
        if [ "$_dp_stat" = "true" ]; then
          echo "[dry-run] GET $_GH_API/pulls/$_dp_n/files?per_page=100 (paginated) | git-diff-stat-style summary"
        else
          echo "[dry-run] GET $_GH_API/pulls/$_dp_n (Accept: $_GH_DIFF)"
        fi
        return 0
      fi
      if [ "$_dp_stat" = "true" ]; then
        # Derived from the same paginated pr-files (#200) endpoint -- no new
        # fetch pattern, just additions/deletions instead of just paths.
        _dp_raw="$(_gh_pages "$_GH_API/pulls/$_dp_n/files?per_page=100")" || exit 1
        printf '%s' "$_dp_raw" | _diff_stat_format
        return
      fi
      # A diff over GitHub's limits (300 files / 20,000 lines) is refused with
      # 406 (#1511): only then rebuild it from the paginated files API, which
      # fails closed (a withheld patch, the 3000-file cap). Any other failure
      # stays a failure, with no files request. --git changes nothing here:
      # GitHub's diff already carries the git headers.
      # Not in a command substitution: _GH_STATUS must survive the call.
      _GH_STATUS=""
      _gh_diff "$_GH_API/pulls/$_dp_n" && return 0
      [ "$_GH_STATUS" = 406 ] || exit 1
      _gh_pr_git_diff_from_files "$_dp_n" || exit 1
      echo "pipeline-vcs: diff-pr: PR #$_dp_n is over GitHub's diff limits (the 406 above); its diff was rebuilt from the files API" >&2
      ;;
    checkout-pr)
      # A git operation, so gh's own helper wins when it is the transport (it
      # wires up fork remotes and upstream tracking); with a token only, fetch
      # GitHub's pull ref into a branch of the PR's head name.
      local _co_n="${1:-}" _co_branch
      _gh_num "$verb" PR "$_co_n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] gh pr checkout $_co_n (token only: GET $_GH_API/pulls/$_co_n; git fetch origin refs/pull/$_co_n/head:<head ref>; git checkout <head ref>)"; return 0; }
      if [ "$_GH_XPORT" = gh ]; then
        # A Claude Code cloud session refuses GraphQL, which `gh pr checkout`
        # needs (#618): only then take the REST + git path below.
        local _co_errf _co_rc=0
        _co_errf="$(mktemp "${TMPDIR:-/tmp}/talos-co.XXXXXX")" || return 1
        gh pr checkout "$_co_n" ${REPO:+--repo "$REPO"} 2>"$_co_errf" || _co_rc=$?
        if [ "$_co_rc" -eq 0 ] || ! grep -q 'GraphQL is not available' "$_co_errf"; then
          cat "$_co_errf" >&2; rm -f "$_co_errf"
          return "$_co_rc"
        fi
        rm -f "$_co_errf"
      fi
      _co_branch="$(_gh_req GET "$_GH_API/pulls/$_co_n" | _gh_field head.ref)"
      [ -n "$_co_branch" ] || { echo "pipeline-vcs: checkout-pr: could not resolve head ref for PR #$_co_n" >&2; exit 1; }
      git fetch origin "refs/pull/$_co_n/head:$_co_branch" && git checkout "$_co_branch"
      ;;
    approve-pr)
      local n="${1:-}" _ap_body="${2:-approved}"
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] POST $_GH_API/pulls/$n/reviews event=APPROVE body=$_ap_body"; return 0; }
      _gh_req POST "$_GH_API/pulls/$n/reviews" "$(printf '%s' "$_ap_body" | python3 -I -c '
import json, sys
print(json.dumps({"body": sys.stdin.read(), "event": "APPROVE"}))')" >/dev/null || exit 1
      echo "Approved PR #$n"
      ;;
    label-pr)
      local n="$1"; shift
      _parse_label_args "$@"
      _gh_label_edit PR "$n"
      ;;
    pr-checks)
      # The table `gh pr checks` printed: name, state, elapsed, link. Exit 1 when
      # any check failed, 8 while any is pending, else 0.
      local _pk_n="${1:-}" _pk_tbl
      _gh_num "$verb" PR "$_pk_n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_pk_n; GET $_GH_API/commits/<sha>/check-runs; GET $_GH_API/commits/<sha>/status"; return 0; }
      _pk_tbl="$(_gh_check_table "$_pk_n")" || exit 1
      [ -n "$_pk_tbl" ] && printf '%s\n' "$_pk_tbl"
      printf '%s\n' "$_pk_tbl" | cut -f2 | grep -qxE 'fail|cancel' && return 1
      printf '%s\n' "$_pk_tbl" | cut -f2 | grep -qxE 'pending' && return 8
      return 0
      ;;
    pr-checks-required)
      # Scoped to merge.required_checks (#205): an unrelated optional check stuck
      # pending must not burn the wait, and a required check GitHub has not
      # scheduled yet is pending, never an absent "pass". A read that fails reads
      # as "nothing reported": exit 2, never a pass, and says `unread:` (#1727).
      # A required check with no run on an idle head is also named `missing:`, with
      # the sha these reads were made for (#1689).
      local _n="${1:-}" _required _tbl _sha _rc=0 _absent=""
      _gh_num "$verb" PR "$_n"
      _required="$(cfg merge.required_checks)"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_n; GET $_GH_API/commits/<sha>/check-runs; evaluate against merge.required_checks"; return 0; }
      # Empty config never passes vacuously and needs no CI data to say so.
      [ -z "$_required" ] && { printf '' | _eval_required_checks "$_required"; return; }
      if _sha="$(_gh_pull_cached "$_n" | _gh_field head.sha)" && [ -n "$_sha" ] \
         && _tbl="$(_gh_sha_check_table "$_sha" "$_required" proof)"; then
        case "$_tbl" in
          *$'\tcomplete')
            _tbl="${_tbl%$'\tcomplete'}"
            _absent="$(printf '%s\n' "$_tbl" | _vcs_absent_checks "$_required")" ;;
        esac
      else
        _tbl=""; echo "pr-checks-required: unread: could not read the checks of PR #$_n" >&2
      fi
      printf '%s\n' "$_tbl" | awk -F'\t' 'NF >= 2 { s = ($2 == "pass") ? "pass" : (($2 == "pending" || $2 == "skipping") ? "pending" : "fail"); print $1 "\t" s }' \
        | _eval_required_checks "$_required" || _rc=$?
      [ "$_rc" -ne 2 ] || [ -z "$_absent" ] || ! _gh_head_idle "$_sha" "$_tbl" || _vcs_say_missing "$_sha" "$_absent"
      return "$_rc"
      ;;
    ref-checks-required)
      # ref-checks-required <sha|branch> (#928): commits/<ref> resolves the sha,
      # then the table pr-checks reads for a PR head. Any failed or unparseable
      # read exits 3 (_vcs_ref_fail), never a pass.
      local _rk_ref="${1:-}" _rk_required _rk_raw _rk_sha _rk_tbl
      _vcs_ref_valid "$_rk_ref" || _vcs_ref_fail "not a sha or a valid branch name"
      _rk_required="$(cfg merge.required_checks)"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/commits/<ref>; GET $_GH_API/commits/<sha>/check-runs; evaluate against merge.required_checks"; return 0; }
      _rk_raw="$(_gh_try GET "$_GH_API/commits/$(_gh_urlenc "$_rk_ref")")" || _vcs_ref_fail "could not resolve $_rk_ref"
      _rk_sha="$(printf '%s' "$_rk_raw" | _gh_field sha 2>/dev/null)" || _vcs_ref_fail "could not parse the commit of $_rk_ref"
      _vcs_ref_is_sha "$_rk_sha" || _vcs_ref_fail "could not parse the commit of $_rk_ref (no sha)"
      _rk_tbl="$(_gh_sha_check_table "$_rk_sha" "$_rk_required")" || _vcs_ref_fail "could not read the checks of $_rk_sha"
      _vcs_ref_checks_judge "$_rk_required" "$_rk_tbl"
      ;;
    merge-pr)
      local n="${1:-}" _mm=merge _mp_pr _mp_ref _mp_same _mp_body
      _gh_num "$verb" PR "$n"
      case "$MERGE_METHOD" in squash) _mm=squash ;; rebase) _mm=rebase ;; esac
      # --sha (#941): GitHub refuses the merge (409) when the head is no longer it.
      _mp_body="{\"merge_method\": \"$_mm\"${_MERGE_SHA:+, \"sha\": \"$_MERGE_SHA\"}}"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n; PUT $_GH_API/pulls/$n/merge merge_method=$_mm${_MERGE_SHA:+ sha=$_MERGE_SHA}; DELETE the head branch ref"; return 0; }
      _mp_pr="$(_gh_req GET "$_GH_API/pulls/$n")" || { [ -z "$_MERGE_GUARD" ] || exit 5; exit 1; }
      if [ -n "$_MERGE_GUARD" ]; then
        _vcs_landing_guard "$n" "$_mp_pr" || exit 5
        # Only explicit rejections release the pending landing. Timeouts, 5xx
        # and lost replies may hide a successful write. Recorded quota limits
        # still take precedence via _vcs_rl_exit_hook (exit 7).
        local _mp_result
        _mp_result="$(
          _GH_STATUS=""
          _gh_try PUT "$_GH_API/pulls/$n/merge" "$_mp_body" || {
            [[ "$_GH_STATUS" =~ ^(400|401|403|404|405|406|409|410|412|413|415|422|423|428|429|451)$ ]] && exit 5
            exit 1
          }
        )" || exit $?
        printf '%s' "$_mp_result" | python3 -I -c '
import json, sys
try:
    merged = json.load(sys.stdin)["merged"]
except (KeyError, TypeError, ValueError):
    sys.exit("pipeline-vcs: merge-pr: unreadable merge response")
sys.exit(0 if merged is True else 5 if merged is False else 1)' || exit $?
      else
        _gh_req PUT "$_GH_API/pulls/$n/merge" "$_mp_body" >/dev/null || exit 1
      fi
      # --delete-branch: the merge endpoint does not delete it. A fork's branch is not ours to delete.
      _mp_ref="$(printf '%s' "$_mp_pr" | _gh_field head.ref)"
      _mp_same="$(printf '%s' "$_mp_pr" | python3 -I -c "
import json, sys
d = json.load(sys.stdin)
print('yes' if ((d.get('head') or {}).get('repo') or {}).get('full_name') == ((d.get('base') or {}).get('repo') or {}).get('full_name') else 'no')")"
      if [ -n "$_mp_ref" ] && [ "$_mp_same" = yes ]; then
        _GH_QUIET_403=1 _gh_try DELETE "$_GH_API/git/refs/heads/$(_gh_urlenc "$_mp_ref" /)" >/dev/null \
          || echo "pipeline-vcs: merge-pr: PR #$n merged, but its branch '$_mp_ref' could not be deleted" >&2
      fi
      echo "Merged PR #$n"
      ;;
    rate-limit)
      # (#1004) the core and graphql quota, from GET /rate_limit, which costs no
      # quota: {"core": {"limit", "remaining", "reset"}, "graphql": {...}}.
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET rate_limit"; return 0; }
      _gh_req GET rate_limit | python3 -I -c '
import json, sys
res = json.load(sys.stdin).get("resources") or {}
out = {}
for k in ("core", "graphql"):
    r = res.get(k) or {}
    if not all(isinstance(r.get(f), int) and not isinstance(r.get(f), bool) for f in ("limit", "remaining", "reset")):
        sys.exit(1)
    out[k] = {f: r[f] for f in ("limit", "remaining", "reset")}
print(json.dumps(out))' \
        || { echo "pipeline-vcs: rate-limit: could not read the quota" >&2; exit 1; }
      ;;
    enqueue-pr)
      # (#932) the merge queue's github mode: the PR goes into its base branch's merge
      # queue. GraphQL only (REST has no merge-queue route) and never a merge:
      # no queue on the base is exit 3; a refused or failed call is exit 1, with
      # no REST fallback, no PUT .../merge and no branch delete.
      local _eq_n="${1:-}" _eq_vals _eq_node _eq_sha _eq_base _eq_repo _eq_q _eq_body _eq_resp _eq_state
      _gh_num "$verb" PR "$_eq_n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_eq_n (node id, head sha, base); POST graphql mergeQueue(branch: <base>) and isInMergeQueue; POST graphql enqueuePullRequest(pullRequestId, expectedHeadOid${_MERGE_SHA:+=$_MERGE_SHA}) unless the base has no queue or the PR is in it"; return 0; }
      _eq_vals="$(_gh_req GET "$_GH_API/pulls/$_eq_n" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
base = d.get("base") or {}
vals = [d.get("node_id"), (d.get("head") or {}).get("sha"), base.get("ref"), (base.get("repo") or {}).get("full_name")]
if not all(isinstance(v, str) and v and "\n" not in v for v in vals) or "/" not in vals[3]:
    sys.exit(1)
print("\n".join(vals))' 2>/dev/null)" \
        || { echo "pipeline-vcs: enqueue-pr: could not read PR #$_eq_n (node id, head sha, base)" >&2; exit 1; }
      { read -r _eq_node; read -r _eq_sha; read -r _eq_base; read -r _eq_repo; } <<< "$_eq_vals"
      # --sha (#1526): the head the merge gate approved. A moved head is refused
      # here; a push after this read is refused by GitHub (expectedHeadOid).
      if [ -n "$_MERGE_SHA" ]; then
        [ "$_eq_sha" = "$_MERGE_SHA" ] \
          || { echo "pipeline-vcs: enqueue-pr: PR #$_eq_n head moved from $_MERGE_SHA to $_eq_sha; nothing queued" >&2; exit 1; }
        _eq_sha="$_MERGE_SHA"
      fi
      # The payloads are built first: bash 3.2 misparses a quoted script nested
      # in two levels of "$( )".
      _eq_q='query($owner: String!, $name: String!, $branch: String!, $id: ID!) { repository(owner: $owner, name: $name) { mergeQueue(branch: $branch) { id } } node(id: $id) { ... on PullRequest { isInMergeQueue } } }'
      _eq_body="$(python3 -I -c '
import json, sys
owner, name = sys.argv[2].split("/", 1)
print(json.dumps({"query": sys.argv[1], "variables": {"owner": owner, "name": name, "branch": sys.argv[3], "id": sys.argv[4]}}))' \
        "$_eq_q" "$_eq_repo" "$_eq_base" "$_eq_node")" || exit 1
      _eq_resp="$(_gh_try POST graphql "$_eq_body")" \
        || { echo "pipeline-vcs: enqueue-pr: could not read the merge queue of '$_eq_base' for PR #$_eq_n" >&2; exit 1; }
      _eq_state="$(printf '%s' "$_eq_resp" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
data = d.get("data") or {}
repo, node = data.get("repository"), data.get("node")
if d.get("errors") or not isinstance(repo, dict) or not isinstance(node, dict):
    sys.exit(1)
print("off" if repo.get("mergeQueue") is None else "queued" if node.get("isInMergeQueue") is True else "on")' 2>/dev/null)" \
        || { echo "pipeline-vcs: enqueue-pr: GitHub refused the merge-queue read for PR #$_eq_n" >&2; exit 1; }
      case "$_eq_state" in
        off) echo "pipeline-vcs: enqueue-pr: base branch '$_eq_base' has no merge queue" >&2; exit 3 ;;
        queued) echo "PR #$_eq_n already queued"; return 0 ;;
      esac
      _eq_q='mutation($id: ID!, $sha: GitObjectID!) { enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $sha}) { mergeQueueEntry { id } } }'
      _eq_body="$(python3 -I -c '
import json, sys
print(json.dumps({"query": sys.argv[1], "variables": {"id": sys.argv[2], "sha": sys.argv[3]}}))' \
        "$_eq_q" "$_eq_node" "$_eq_sha")" || exit 1
      _eq_resp="$(_gh_try POST graphql "$_eq_body")" \
        || { echo "pipeline-vcs: enqueue-pr: could not enqueue PR #$_eq_n" >&2; exit 1; }
      printf '%s' "$_eq_resp" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
sys.exit(0 if not d.get("errors") and ((d.get("data") or {}).get("enqueuePullRequest") or {}).get("mergeQueueEntry") else 1)' 2>/dev/null \
        || { echo "pipeline-vcs: enqueue-pr: GitHub refused to enqueue PR #$_eq_n" >&2; exit 1; }
      echo "Queued PR #$_eq_n"
      ;;
    comment-pr)
      # PRs are issues for commenting purposes on GitHub
      local n="$1" body="$2"
      _gh_num "$verb" PR "$n"
      if [ "$DRY_RUN" = "true" ]; then
        if [ "$ALLOW_CLOSED" = "true" ]; then
          echo "[dry-run] POST $_GH_API/issues/$n/comments body=$body (--allow-closed; URL on stdout)"
        else
          echo "[dry-run] GET $_GH_API/pulls/$n (state check); POST $_GH_API/issues/$n/comments body=$body (URL on stdout)"
        fi
        return 0
      fi
      _gh_comment_state_gate PR "$n"
      _gh_post_comment "$n" "$body"
      if [ "$_GH_UNVERIFIED" = "true" ]; then
        echo "talos:comment-state-unverified target=pr#$n reason=state-check-failed"
      fi
      ;;
    edit-pr-body)
      # Replace the PR's description (#455). ARGS is `<n> <body>` here: the
      # pre-dispatch block validated the flags, the caps and the placeholders.
      local n="${1:-}" _eb_payload
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] PATCH $_GH_API/pulls/$n (body on stdin)"; return 0; }
      _eb_payload="$(printf '%s' "$2" | _gh_body_json)" \
        || { echo "pipeline-vcs: edit-pr-body: could not build the request body; nothing changed" >&2; exit 1; }
      _gh_req PATCH "$_GH_API/pulls/$n" "$_eb_payload" >/dev/null || exit 1
      echo "edited pr=$n body"
      ;;
    find-pr)
      # Issue-reference matching is _vcs_shared_find_pr. REST has no state=merged,
      # so this arm maps the state and hands over a {number, state, title,
      # headRefName, body} list. state=closed also returns unmerged PRs, so the
      # list is paginated (#302), up to _fp_max_pages with a warning at the cap.
      local n="$1" state="${2:-open}" _fp_max_pages=10 _fp_state _fp_raw
      case "$state" in
        merged) _fp_state=closed ;;   # merged PRs are closed with merged_at set
        *)      _fp_state="$state" ;;
      esac
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls?state=$_fp_state&per_page=100 (paginated via Link headers, up to $_fp_max_pages pages) | filter issue-$n / #$n"; return 0; }
      _fp_raw="$(_gh_pages "$_GH_API/pulls?state=$_fp_state&per_page=100" "$_fp_max_pages" PRs)" || exit 1
      printf '%s' "$_fp_raw" | STATE_FILTER="$state" python3 -I -c "
import json, sys, os
state_filter = os.environ.get('STATE_FILTER', 'open')
try: prs = json.load(sys.stdin)
except Exception: prs = []
out = []
for pr in prs:
    if state_filter == 'merged' and not pr.get('merged_at'):
        continue
    if pr.get('merged_at'):
        out_state = 'MERGED'
    elif (pr.get('state') or '').upper() == 'OPEN':
        out_state = 'OPEN'
    else:
        out_state = 'CLOSED'
    out.append({'number': pr.get('number'), 'state': out_state,
                'title': pr.get('title', ''),
                'headRefName': (pr.get('head') or {}).get('ref', ''),
                'headRefOid': (pr.get('head') or {}).get('sha') or '',
                'body': pr.get('body') or ''})
json.dump(out, sys.stdout)
" | _vcs_shared_find_pr "$n" "$state" "$REPO"
      ;;
    check-pr-body)
      # (#831) The body view-pr returns, checked by the shared checker. A failed
      # fetch exits 1 with no verdict: the gate fails closed.
      local n="${1:-}" _cb_body
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n | .body | check for the positive-control list and the AC to test map"; return 0; }
      _cb_body="$(_gh_pull "$n" | python3 -I -c "
import json, sys
sys.stdout.write(json.load(sys.stdin).get('body') or '')
" 2>/dev/null)" || { echo "pipeline-vcs: check-pr-body: could not fetch the body of PR #$n -- failing closed" >&2; exit 1; }
      printf '%s' "$_cb_body" | _vcs_shared_check_pr_body
      ;;
    check-pr-files|pr-files)
      # Every page (#171, #211): a >100-file PR is never silently truncated, and
      # a failed page exits non-zero with no partial output -- the fail-closed
      # behaviour the forbidden-files gate's stdin contract relies on.
      # check-pr-files hands the paths to _vcs_shared_check_pr_files (#177
      # slice 3); pr-files prints them.
      local n="${1:-}" _pf_raw
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n/files?per_page=100 (paginated via Link headers until exhausted) | print .filename, one per line"; return 0; }
      _pf_raw="$(_gh_pages "$_GH_API/pulls/$n/files?per_page=100")" || exit 1
      if [ "$verb" = "pr-files" ]; then
        printf '%s' "$_pf_raw" | _gh_paths
      else
        printf '%s' "$_pf_raw" | _gh_paths \
          | CONFIGURED="$(cfg merge.forbidden_files)" REPLACE="$(cfg merge.forbidden_files_replace)" ALLOW="$(cfg merge.forbidden_files_allow)" _vcs_shared_check_pr_files
      fi
      ;;
    rerun-ci)
      local n="${1:-}" _rr_sha _rr_runs _rr_ids _rr_id _rr_what _rr_running
      if [ -n "$_MERGE_SHA" ]; then
        # --sha (#950): a commit with no PR; there is no PR number to take.
        [ -z "$n" ] || { echo "pipeline-vcs: rerun-ci: --sha takes no PR number" >&2; exit 1; }
        _rr_sha="$_MERGE_SHA"; _rr_what="commit $_rr_sha"
        [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/actions/runs?head_sha=$_rr_sha; POST $_GH_API/actions/runs/<id>/rerun-failed-jobs for each failed run"; return 0; }
      else
        _gh_num "$verb" PR "$n"
        _rr_what="PR #$n"
        [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (head SHA); GET $_GH_API/actions/runs?head_sha=<sha>; POST $_GH_API/actions/runs/<id>/rerun-failed-jobs for each failed run"; return 0; }
        _rr_sha="$(_gh_req GET "$_GH_API/pulls/$n" | _gh_field head.sha)"
        [ -n "$_rr_sha" ] || { echo "pipeline-vcs: could not resolve head SHA for PR #$n" >&2; exit 1; }
      fi
      _rr_runs="$(_gh_pages "$_GH_API/actions/runs?head_sha=$_rr_sha&per_page=100" "" "workflow runs" workflow_runs)" || exit 1
      # Only each workflow's newest run counts (#1077): an older run that a newer
      # run of the same workflow superseded (often cancelled by a concurrency
      # group) is never re-run, or it cancels the current run. Newest = highest
      # run_number, then highest id; a run with no workflow_id is its own
      # workflow. Prints the ids of the failed newest runs, then `running` when
      # a newest run has not completed.
      _rr_ids="$(printf '%s' "$_rr_runs" | python3 -I -c "
import json, sys
newest = {}
for r in json.load(sys.stdin)['workflow_runs']:
    wf = r.get('workflow_id')
    key = ('wf', wf) if wf is not None else ('run', r['id'])
    rank = (r.get('run_number') or 0, r['id'])
    if key not in newest or rank > newest[key][0]:
        newest[key] = (rank, r)
running = False
for _, r in sorted(newest.values(), key=lambda t: t[0]):
    if r.get('conclusion') in ('failure', 'timed_out', 'cancelled'):
        print(r['id'])
    elif r.get('conclusion') is None and r.get('status') != 'completed':
        running = True
if running:
    print('running')")"
      _rr_running=false
      case $'\n'"$_rr_ids"$'\n' in *$'\nrunning\n'*) _rr_running=true; _rr_ids="$(printf '%s\n' "$_rr_ids" | grep -vx running || true)" ;; esac
      if [ -z "$_rr_ids" ]; then
        if [ "$_rr_running" = "true" ]; then
          # A newest run still in progress has no failed conclusion yet
          # (rerun-failed-jobs needs a finished run). --sha (#950) answers for
          # the queue, which reads a started re-run as exit 0: nothing re-run is
          # never 0, so 2 is "ask again"; the PR form just reports it.
          echo "rerun-ci: runs of $_rr_what ($_rr_sha) are still in progress; nothing to re-run yet"
          [ -n "$_MERGE_SHA" ] && return 2
          return 0
        fi
        if [ -n "$_MERGE_SHA" ]; then
          echo "rerun-ci: no failed runs found for $_rr_what ($_rr_sha)" >&2
          return 1
        fi
        echo "rerun-ci: no failed runs found for $_rr_what ($_rr_sha)"
        return 0
      fi
      while IFS= read -r _rr_id; do
        [ -n "$_rr_id" ] && { _gh_req POST "$_GH_API/actions/runs/$_rr_id/rerun-failed-jobs" '{}' >/dev/null || exit 1; }
      done <<< "$_rr_ids"
      echo "rerun-ci: re-ran failed runs for $_rr_what ($_rr_sha)"
      ;;
    cancel-pr-runs)
      # cancel-pr-runs <n> (#1081): cancel the queued and in-progress `pull_request`
      # workflow runs at the PR's head sha (what its ready_for_review event started
      # once the merge queue merged it). Exit 0: every such run was cancelled, or
      # none was found; 1: a read or a cancel failed. A run of any other event (the
      # candidate's push, a schedule) is never touched.
      local _cp_n="${1:-}" _cp_sha _cp_runs _cp_ids _cp_id _cp_cnt=0
      _gh_num "$verb" PR "$_cp_n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_cp_n (head SHA); GET $_GH_API/actions/runs?head_sha=<sha>&event=pull_request; POST $_GH_API/actions/runs/<id>/cancel for each queued or in-progress run"; return 0; }
      _cp_sha="$(_gh_req GET "$_GH_API/pulls/$_cp_n" | _gh_field head.sha)"
      [ -n "$_cp_sha" ] || { echo "pipeline-vcs: cancel-pr-runs: could not resolve head SHA for PR #$_cp_n" >&2; exit 1; }
      _cp_runs="$(_gh_pages "$_GH_API/actions/runs?head_sha=$_cp_sha&event=pull_request&per_page=100" "" "workflow runs" workflow_runs)" || exit 1
      _cp_ids="$(printf '%s' "$_cp_runs" | python3 -I -c "
import json, sys
for r in json.load(sys.stdin)['workflow_runs']:
    if isinstance(r, dict) and r.get('event') == 'pull_request' and r.get('status') in ('queued', 'in_progress', 'waiting', 'pending', 'requested') and isinstance(r.get('id'), int):
        print(r['id'])")" || exit 1
      while IFS= read -r _cp_id; do
        [ -n "$_cp_id" ] || continue
        _gh_req POST "$_GH_API/actions/runs/$_cp_id/cancel" '{}' >/dev/null || exit 1
        _cp_cnt=$((_cp_cnt + 1))
      done <<< "$_cp_ids"
      echo "cancel-pr-runs: cancelled $_cp_cnt run(s) of PR #$_cp_n ($_cp_sha)"
      ;;
    cancel-ref-runs)
      # cancel-ref-runs <sha> (#1138): cancel the queued and in-progress workflow runs
      # at <sha>, of any event. The merge queue calls it for a candidate it drops (a
      # stale re-cut, a bisection step, an eject, any exit that deletes the
      # candidate): those runs can never count, and on a small runner pool they hold
      # the runners the live candidate needs. Exit 0: every such run was cancelled,
      # or none was found; 1: a read or a cancel failed; 2: not a 40-hex sha.
      local _cr_sha="${1:-}" _cr_runs _cr_ids _cr_id _cr_cnt=0
      [[ "$_cr_sha" =~ ^[0-9a-f]{40}$ ]] || { echo "pipeline-vcs: cancel-ref-runs: <sha> must be 40 lowercase hex" >&2; exit 2; }
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/actions/runs?head_sha=$_cr_sha; POST $_GH_API/actions/runs/<id>/cancel for each queued or in-progress run"; return 0; }
      _cr_runs="$(_gh_pages "$_GH_API/actions/runs?head_sha=$_cr_sha&per_page=100" "" "workflow runs" workflow_runs)" || exit 1
      _cr_ids="$(printf '%s' "$_cr_runs" | python3 -I -c "
import json, sys
for r in json.load(sys.stdin)['workflow_runs']:
    if isinstance(r, dict) and r.get('head_sha') == sys.argv[1] and r.get('status') in ('queued', 'in_progress', 'waiting', 'pending', 'requested') and isinstance(r.get('id'), int):
        print(r['id'])" "$_cr_sha")" || exit 1
      while IFS= read -r _cr_id; do
        [ -n "$_cr_id" ] || continue
        _gh_req POST "$_GH_API/actions/runs/$_cr_id/cancel" '{}' >/dev/null || exit 1
        _cr_cnt=$((_cr_cnt + 1))
      done <<< "$_cr_ids"
      echo "cancel-ref-runs: cancelled $_cr_cnt run(s) at $_cr_sha"
      ;;
    update-branch)
      # update-branch <n> (#289): merge the base into the PR's head SERVER-SIDE
      # (PUT pulls/{n}/update-branch with expected_head_sha). Exit 0 on success,
      # 1 on a head-moved conflict (409) or any other failure; the caller
      # re-checks pr-mergeable and falls back to a developer merge-base task.
      local _ub_n="${1:-}" _ub_sha
      _gh_num "$verb" PR "$_ub_n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$_ub_n (head SHA); PUT $_GH_API/pulls/$_ub_n/update-branch expected_head_sha=<sha>"; return 0; }
      _ub_sha="$(_gh_try GET "$_GH_API/pulls/$_ub_n" 2>/dev/null | _gh_field head.sha)"
      [ -n "$_ub_sha" ] || { echo "pipeline-vcs: update-branch: could not resolve head SHA for PR #$_ub_n" >&2; exit 1; }
      _gh_try PUT "$_GH_API/pulls/$_ub_n/update-branch" "{\"expected_head_sha\":\"$_ub_sha\"}" >/dev/null 2>&1 || {
        echo "pipeline-vcs: update-branch: GitHub refused the branch update for PR #$_ub_n (head moved, or conflicts unresolved server-side)" >&2
        exit 1
      }
      echo "update-branch: PR #$_ub_n branch updated with its base"
      ;;
    check-closing-keyword)
      # check-closing-keyword <pr_branch_or_number> <issue_N>: exit 1 only when the
      # PR body closes <issue_N> AND other PRs for it are still open (the final
      # PR of a multi-PR issue finds its siblings merged and passes). FAIL-OPEN:
      # an unreadable PR or sibling list prints a machine-readable marker (a fixed
      # literal, never API text) and exits 0. The regex, sibling scan and message
      # are _vcs_shared_check_closing_keyword; this arm is fetch -> call.
      local pr_ref="${1:-}" issue_n="${2:-}" _cc_num _cc_raw _cc_body
      [ -z "$pr_ref" ]  && { echo "pipeline-vcs: check-closing-keyword: missing PR ref"     >&2; exit 1; }
      [ -z "$issue_n" ] && { echo "pipeline-vcs: check-closing-keyword: missing issue number" >&2; exit 1; }
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-closing-keyword $pr_ref $issue_n: GET $_GH_API/pulls/$pr_ref (body, closing keyword), then GET $_GH_API/pulls?state=open&per_page=100 (siblings)"; return 0; }
      # Repo-scope guard: with $REPO unresolved the URL/owner#N forms cannot be
      # scoped to this repository -- fail open with a fixed-literal marker.
      if [ -z "$REPO" ]; then
        echo "talos:closing-keyword-unverified pr=$pr_ref issue=$issue_n reason=repo-unresolved"
        return 0
      fi
      if _cc_num="$(_gh_pr_num "$pr_ref" 2>/dev/null)" \
          && _cc_raw="$(_gh_try GET "$_GH_API/pulls/$_cc_num" 2>/dev/null)" && [ -n "$_cc_raw" ]; then
        :
      else
        echo "pipeline-vcs: check-closing-keyword: could not fetch PR '$pr_ref' — skipping check" >&2
        echo "talos:closing-keyword-unverified pr=$pr_ref issue=$issue_n reason=pr-fetch-failed"
        return 0
      fi
      _cc_body="$(printf '%s' "$_cc_raw" | _gh_field body)"

      # Lazily fetches and normalises the open-PR list -- only invoked by the
      # shared function when a closing keyword is actually present. Every page
      # up to _max (#319): a sibling past the first 100 still counts. A list
      # that fills all _max pages is capped only if one probe past the cap finds
      # more PRs.
      _github_fetch_closing_siblings() {
        local _open_prs_raw _probe _max=100 _capped=0
        _open_prs_raw="$(_gh_pages "$_GH_API/pulls?state=open&per_page=100" "$_max" PRs)" || return 1
        [ -z "$_open_prs_raw" ] && return 1
        if [ "$(printf '%s' "$_open_prs_raw" | _json_array_len)" = "$((_max * 100))" ]; then
          _probe="$(_gh_try GET "$_GH_API/pulls?state=open&per_page=100&page=$((_max + 1))")" || return 1
          _probe="$(printf '%s' "$_probe" | _json_array_len)" || return 1
          [ "$_probe" = 0 ] || _capped=1
        fi
        printf '%s' "$_open_prs_raw" | python3 -I -c "
import json, sys
prs = json.load(sys.stdin)
if not isinstance(prs, list):
    prs = []
json.dump([dict(p, headRefName=(p.get('head') or {}).get('ref', '')) for p in prs], sys.stdout)
" || return 1
        [ "$_capped" = 0 ] || return "$_VCS_SIBLINGS_CAPPED"
      }

      printf '%s' "$_cc_body" | REPO="$REPO" \
        _vcs_shared_check_closing_keyword "$issue_n" "$_cc_num" "$pr_ref" _github_fetch_closing_siblings
      exit $?
      ;;
    pr-closes-issue)
      # pr-closes-issue <pr> <issue> (#822): `closes` when the PR body has a
      # closing keyword for <issue>, `part-of` when it does not. Fail closed:
      # an unreadable PR is exit 2, nothing on stdout. The scan is
      # _vcs_shared_body_closes_issue, the one check-closing-keyword uses.
      local _pc_n="${1:-}" _pc_issue="${2:-}" _pc_raw _pc_body
      if ! _vcs_pr_id_numeric "$_pc_n" || ! _vcs_pr_id_numeric "$_pc_issue"; then
        echo "pipeline-vcs: pr-closes-issue: PR and issue ids must be numeric (got '$_pc_n' '$_pc_issue') -- unverified" >&2
        exit 2
      fi
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] pr-closes-issue $_pc_n $_pc_issue: GET $_GH_API/pulls/$_pc_n (.body, closing keyword)"; return 0; }
      if [ -z "$REPO" ]; then
        echo "pipeline-vcs: pr-closes-issue: repository unresolved -- unverified" >&2
        exit 2
      fi
      if ! { _pc_raw="$(_gh_try GET "$_GH_API/pulls/$_pc_n" 2>/dev/null)" && [ -n "$_pc_raw" ] \
          && _pc_body="$(printf '%s' "$_pc_raw" | _vcs_shared_json_text_field body)"; }; then
        _vcs_pr_closes_unreadable "$_pc_n"
        exit 2
      fi
      printf '%s' "$_pc_body" | REPO="$REPO" _vcs_shared_pr_closes_issue "$_pc_issue"
      exit $?
      ;;
    pr-head)
      # pr-head <n> -- print the current head SHA for a PR (fail-closed: exits 1 if unresolvable)
      local n="${1:-}" sha
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (.head.sha)"; return 0; }
      sha="$(_gh_pull_cached "$n" | _gh_field head.sha)"
      [ -z "$sha" ] && { echo "pipeline-vcs: pr-head: could not resolve head SHA for PR #$n" >&2; exit 1; }
      printf '%s\n' "$sha"
      ;;
    pr-merge-commit)
      # pr-merge-commit <n> (#1661): the commit a merged PR became on its base branch
      # (the squash or merge commit), read fresh; exit 1 for a PR not merged.
      local n="${1:-}" sha
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (.merge_commit_sha)"; return 0; }
      sha="$(_gh_req GET "$_GH_API/pulls/$n" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
print((d.get("merged_at") and d.get("merge_commit_sha")) or "")' 2>/dev/null)" || sha=""
      [ -z "$sha" ] && { echo "pipeline-vcs: pr-merge-commit: could not resolve the merge commit of PR #$n" >&2; exit 1; }
      printf '%s\n' "$sha"
      ;;
    pr-head-ref)
      # pr-head-ref <n> -- print the PR's head branch name (fail-closed: exits 1 if unresolvable)
      local n="${1:-}" ref
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (.head.ref)"; return 0; }
      ref="$(_gh_pull_cached "$n" | _gh_field head.ref)"
      [ -z "$ref" ] && { echo "pipeline-vcs: pr-head-ref: could not resolve the head branch of PR #$n" >&2; exit 1; }
      printf '%s\n' "$ref"
      ;;
    pr-behind)
      # pr-behind <n> (#1060): is the PR behind its base? Exit 0: the PR head contains
      # the base head (prints `current`). Exit 1: it does not (prints `behind`; the PR
      # may or may not conflict, conflict-files answers that). Exit 2: cannot be read.
      # The PR head is the API's, read once and past the pass cache (#1742):
      # refs/pull/<n>/head can lag behind it and only serves to fetch that commit.
      # Read from git after a fetch of the base (the base head must be an ancestor
      # of the PR head); when git cannot answer, from the compare API's behind_by for
      # the same head. Nothing is trusted on a failure: never exit 0 then.
      local n="${1:-}" _pb_base _pb_base_sha _pb_head _pb_rc _pb_by
      _gh_num "$verb" PR "$n"
      _pb_base="$BASE_BRANCH"
      [ -z "$_pb_base" ] && _pb_base="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|^refs/remotes/origin/||')"
      [ -z "$_pb_base" ] && _pb_base="main"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (.head.sha); git fetch origin $_pb_base refs/pull/$n/head; git merge-base --is-ancestor <base> <head> (fallback GET $_GH_API/compare/$_pb_base...<head>)"; return 0; }
      _pb_head="$(_gh_try GET "$_GH_API/pulls/$n" | _gh_field head.sha)"
      _vcs_ref_is_sha "$_pb_head" || { echo "pipeline-vcs: pr-behind: could not determine whether PR #$n is behind $_pb_base (no head SHA)" >&2; exit 2; }
      if git fetch -q origin "$_pb_base" 2>/dev/null \
         && _pb_base_sha="$(git rev-parse -q --verify FETCH_HEAD 2>/dev/null)" && [ -n "$_pb_base_sha" ] \
         && _vcs_fetch_commit "$_pb_head" "refs/pull/$n/head"; then
        _pb_rc=0
        git merge-base --is-ancestor "$_pb_base_sha" "$_pb_head" 2>/dev/null || _pb_rc=$?
        case "$_pb_rc" in
          0) echo current; return 0 ;;
          1) echo behind; exit 1 ;;
        esac
      fi
      # git could not answer (fetch failure, a shallow clone without the history):
      # the provider's compare of the base with that head.
      _pb_by="$(_gh_try GET "$_GH_API/compare/$(_gh_urlenc "$_pb_base" /)...$_pb_head" | _gh_field behind_by)"
      case "$_pb_by" in
        ''|*[!0-9]*) echo "pipeline-vcs: pr-behind: could not determine whether PR #$n is behind $_pb_base" >&2; exit 2 ;;
        0) echo current; return 0 ;;
        *) echo behind; exit 1 ;;
      esac
      ;;
    base-protection)
      # base-protection <branch> (#1042): do the branch's protection or its rulesets
      # require status checks? A head that has none of its own (the queue's mechanical
      # sync) is refused by GitHub's merge then. Exit 0 `open`: neither does. Exit 1
      # `checks`: one does (strict or not). Exit 2: a read failed or was not what it
      # should be, nothing on stdout: the caller counts that as `checks`. Reads, in
      # order, the branch (`protected`), its required-status-checks protection when it
      # is protected, and the rules in force on it; stops at the first one that requires.
      # GitHub's 404 "Branch not protected" on that classic read (a branch only a
      # ruleset protects, #1588) counts as no classic protection; any other failure
      # of any read is exit 2.
      local _bp_br="${1:-}" _bp_enc _bp_raw _bp_rc
      [ -n "$_bp_br" ] || { echo "pipeline-vcs: base-protection: branch name required" >&2; exit 2; }
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/branches/<branch> (+ /protection/required_status_checks, $_GH_API/rules/branches/<branch>)"; return 0; }
      _bp_enc="$(_gh_urlenc "$_bp_br" /)"
      _bp_has() {  # <kind> <json on stdin>: 0 requires, 1 does not, 2 unreadable
        python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(2)
kind = sys.argv[1]
if kind == "branch":
    if not isinstance(d, dict) or not isinstance(d.get("protected"), bool):
        sys.exit(2)
    sys.exit(0 if d["protected"] else 1)
if kind == "classic":
    if not isinstance(d, dict):
        sys.exit(2)
    sys.exit(0 if d.get("contexts") or d.get("checks") else 1)
if not isinstance(d, list):
    sys.exit(2)
for r in d:
    p = r.get("parameters") if isinstance(r, dict) else None
    if isinstance(r, dict) and r.get("type") == "required_status_checks" and isinstance(p, dict) and p.get("required_status_checks"):
        sys.exit(0)
sys.exit(1)' "$1"
      }
      # #1081: a base that requires checks answers `checks-bypass` (still exit 1, so
      # every caller that reads only `open` stays on the safe side) when the
      # authenticated user may merge a head without its own passing checks: the
      # user has admin permission on the repository, the classic protection (if one
      # requires checks) does not enforce its rules for admins, and every ruleset
      # that requires checks lists the repository admin role (or the user) as a
      # bypass actor. Any read of that second look that fails reads `checks`.
      _bp_py() {  # <kind> [<user id>]; json on stdin. admin|enforce: 0 yes, 1 no. ids: the ruleset ids. bypass: 0 yes, 1 no, 3 a user actor needs the id
        python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(2)
kind = sys.argv[1]
if kind == "bnp":
    sys.exit(0 if isinstance(d, dict) and d.get("message") == "Branch not protected" else 1)
if kind == "admin":
    p = d.get("permissions") if isinstance(d, dict) else None
    sys.exit(0 if isinstance(p, dict) and p.get("admin") is True else 1)
if kind == "enforce":
    sys.exit(0 if isinstance(d, dict) and d.get("enabled") is False else 1)
if kind == "uid":
    i = d.get("id") if isinstance(d, dict) else None
    if type(i) is not int:
        sys.exit(1)
    print(i)
    sys.exit(0)
if kind == "ids":
    ids = set()
    for r in d if isinstance(d, list) else []:
        p = r.get("parameters") if isinstance(r, dict) else None
        if isinstance(r, dict) and r.get("type") == "required_status_checks" and isinstance(p, dict) and p.get("required_status_checks"):
            if type(r.get("ruleset_id")) is not int:
                sys.exit(1)
            ids.add(r["ruleset_id"])
    print("\n".join(str(i) for i in sorted(ids)))
    sys.exit(0)
users = False
for a in (d.get("bypass_actors") if isinstance(d, dict) else None) or []:
    if not isinstance(a, dict):
        continue
    if a.get("actor_type") == "RepositoryRole" and a.get("actor_id") == 5:
        sys.exit(0)
    if a.get("actor_type") == "User":
        if len(sys.argv) > 2 and a.get("actor_id") == int(sys.argv[2]):
            sys.exit(0)
        users = True
sys.exit(3 if users and len(sys.argv) < 3 else 1)' "$@"
      }
      # #1588: a classic-protection read (required_status_checks, enforce_admins) of a
      # branch that only a ruleset protects answers GitHub's 404 "Branch not
      # protected". Read outside a command substitution so $_GH_STATUS and
      # $_GH_ERR_BODY survive (both cleared first, so a transport failure or the
      # branch read's 200 is never taken for it). 0: the body in $_bp_raw. 3: that
      # 404 exactly (JSON, message `Branch not protected`), its stderr dropped.
      # 1: any other failure, its stderr passed on.
      _bp_classic() {  # <path>
        local _co _ce _crc=0
        _co="$(mktemp)" && _ce="$(mktemp)" || return 1
        _GH_STATUS=""; _GH_ERR_BODY=""
        _with_retry "$VERB" _gh_once GET "$1" "$_GH_JSON" "" >"$_co" 2>"$_ce" || _crc=$?
        _bp_raw="$(cat "$_co")"
        if [ "$_crc" -ne 0 ]; then
          _crc=1
          [ "$_GH_STATUS" = 404 ] && printf '%s' "$_GH_ERR_BODY" | _bp_py bnp && _crc=3
        fi
        [ "$_crc" -eq 3 ] || cat "$_ce" >&2
        rm -f "${_co:?}" "${_ce:?}"
        return "$_crc"
      }
      _bp_admin() {  # 0 when the user has admin permission on the repository (read once)
        [ "${_bp_adm:-}" = 1 ] && return 0
        _bp_raw="$(_gh_try GET "$_GH_API")" || return 1
        printf '%s' "$_bp_raw" | _bp_py admin && _bp_adm=1
      }
      _bp_ruleset_bypass() {  # <ruleset ids, one per line>: 0 when every one lists the admin role or the user
        local _id _uid=""
        while IFS= read -r _id; do
          [ -n "$_id" ] || continue
          _bp_raw="$(_gh_try GET "$_GH_API/rulesets/$_id")" || return 1
          _bp_rc=0; printf '%s' "$_bp_raw" | _bp_py bypass || _bp_rc=$?
          if [ "$_bp_rc" -eq 3 ]; then
            if [ -z "$_uid" ]; then
              _uid="$(_gh_try GET user | _bp_py uid)" || return 1
            fi
            _bp_rc=0; printf '%s' "$_bp_raw" | _bp_py bypass "$_uid" || _bp_rc=$?
          fi
          [ "$_bp_rc" -eq 0 ] || return 1
        done <<< "$1"
      }
      local _bp_cls=0 _bp_ids
      _bp_raw="$(_gh_try GET "$_GH_API/branches/$_bp_enc")" || exit 2
      _bp_rc=0; printf '%s' "$_bp_raw" | _bp_has branch || _bp_rc=$?
      case "$_bp_rc" in
        0)
          _bp_rc=0; _bp_classic "$_GH_API/branches/$_bp_enc/protection/required_status_checks" || _bp_rc=$?
          case "$_bp_rc" in 0) ;; 3) _bp_raw='{}' ;; *) exit 2 ;; esac
          _bp_rc=0; printf '%s' "$_bp_raw" | _bp_has classic || _bp_rc=$?
          case "$_bp_rc" in 0) _bp_cls=1 ;; 1) ;; *) exit 2 ;; esac ;;
        1) ;;
        *) exit 2 ;;
      esac
      if [ "$_bp_cls" -eq 1 ]; then
        # The classic protection requires checks: it must not be enforced for admins.
        # The rulesets are looked at too (they bind even where this one does not).
        # A "Branch not protected" 404 here (removed between the reads) reads `checks` too.
        { _bp_admin && _bp_classic "$_GH_API/branches/$_bp_enc/protection/enforce_admins" \
            && printf '%s' "$_bp_raw" | _bp_py enforce; } || { echo checks; exit 1; }
      fi
      _bp_raw="$(_gh_try GET "$_GH_API/rules/branches/$_bp_enc")" || { [ "$_bp_cls" -eq 1 ] && { echo checks; exit 1; }; exit 2; }
      _bp_rc=0; printf '%s' "$_bp_raw" | _bp_has rules || _bp_rc=$?
      case "$_bp_rc" in
        0)
          { _bp_ids="$(printf '%s' "$_bp_raw" | _bp_py ids)" && _bp_admin && _bp_ruleset_bypass "$_bp_ids"; } \
            && { echo checks-bypass; exit 1; }
          echo checks; exit 1 ;;
        1) [ "$_bp_cls" -eq 0 ] || { echo checks-bypass; exit 1; }
           echo open; return 0 ;;
        *) [ "$_bp_cls" -eq 0 ] || { echo checks; exit 1; }
           exit 2 ;;
      esac
      ;;
    pr-state)
      # pr-state <n> [--labels] (#1057, #1681): from the one pulls/<n> read.
      local n="${1:-}" _ps_pr
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (.state, .merged_at, .labels)"; return 0; }
      _ps_pr="$(_gh_req GET "$_GH_API/pulls/$n")" || exit 1
      printf '%s' "$_ps_pr" | _vcs_shared_pr_state "$n" "${2:-}"
      ;;
    pr-mergeable)
      # pr-mergeable <n> (#214): REST `mergeable` is true/false/null (null = not
      # computed yet) -> MERGEABLE / CONFLICTING / UNKNOWN; _vcs_shared_pr_mergeable
      # owns the retry loop and exit codes. Re-fetched per attempt (computed lazily).
      local n="${1:-}"
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/pulls/$n (.mergeable)"; return 0; }
      _github_fetch_mergeable() {
        case "$(_gh_req GET "$_GH_API/pulls/$n" | _gh_field mergeable)" in
          True)  echo MERGEABLE ;;
          False) echo CONFLICTING ;;
          *)     echo UNKNOWN ;;
        esac
      }
      _vcs_shared_pr_mergeable _github_fetch_mergeable
      exit $?
      ;;

    # ── Attempt counting ─────────────────────────────────────────────────────

    read-comments)
      # read-comments <issue-or-pr-n>: every comment as {"comments": [...]}, all
      # pages (PRs are issues here). The shared reader behind read-attempt and
      # post-approval's duplicate check (#172). Fail-closed: nothing on stdout and
      # exit 1 on any page failure.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: read-comments: missing issue/PR number" >&2; exit 1; }
      _gh_num "$verb" issue "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] GET $_GH_API/issues/$n/comments?per_page=100 (paginated)"; return 0; }
      _gh_comments_obj "$n" || { echo "pipeline-vcs: read-comments: could not fetch issue #$n data" >&2; exit 1; }
      ;;

    read-attempt)
      # read-attempt <issue-n>
      # Print "stage=<s> count=<k> total=<t>" from the most-recent attempt
      # marker on the issue. Prints "stage= count=0 total=0" when no marker
      # exists (new issue). Exits 0 always (read-only query).
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: read-attempt: missing issue number" >&2; exit 1; }
      _gh_num "$verb" issue "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] read-attempt $n: GET $_GH_API/issues/$n/comments (paginated) and extract the last talos:attempt marker"; return 0; }
      _gh_read_attempt "$n"
      ;;

    check-attempt)
      # check-attempt <issue-n>
      # Exit 1 (with reason) when EITHER ceiling is already reached for the
      # issue.  Does NOT record a new attempt -- callers do that with
      # record-attempt.  Reads limits.max_fix_attempts and
      # limits.max_total_dispatches from config.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: check-attempt: missing issue number" >&2; exit 1; }
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-attempt $n: compare current attempt state against configured ceilings"; return 0; }
      _vcs_shared_check_attempt "$n" _gh_read_attempt "${@:2}"
      ;;

    record-attempt)
      # record-attempt <issue-n> <stage> [--pr <pr-n> | --idempotency-key <token>]:
      # see _vcs_shared_record_attempt.
      local n="${1:-}" stage="${2:-}"
      _vcs_shared_validate_stage "$n" "$stage" || exit $?
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] record-attempt $n $stage: read prior state, post <!-- talos:attempt stage=$stage ... --> marker"; return 0; }
      # The write: POST the marker comment and print its URL (it may
      # legitimately be empty); non-zero only when the write itself failed.
      _github_post_attempt_marker() {
        local _resp
        _resp="$(_gh_try POST "$_GH_API/issues/$1/comments" "$(printf '%s' "$2" | _gh_body_json)")" || return 1
        [ -n "$_resp" ] || return 1
        printf '%s' "$_resp" | _gh_field html_url 2>/dev/null
        return 0
      }
      shift 2 2>/dev/null || shift "$#"
      _vcs_shared_record_attempt "$n" "$stage" _github_post_attempt_marker "$@"
      ;;

    check-approval-sha)
      # check-approval-sha <n> [--stale-list]: every approval label must have been
      # earned at the current head SHA (waivers: merge.approval_waiver_paths; code,
      # tests, agent instructions and pipeline config are never waivable).
      # Fail-closed. Marker extraction and the SHA/waiver logic are
      # _vcs_shared_check_approval_marker / _vcs_shared_check_approval_sha; see
      # _vcs_shared_check_approval.
      local n="${1:-}"
      _gh_num "$verb" PR "$n"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-approval-sha $n: verify all approval labels match current head SHA"; return 0; }
      _vcs_shared_check_approval "$n" _gh_marker_data _gh_user_login -- "${@:2}"
      ;;
    *) echo "pipeline-vcs: unknown verb: $verb" >&2; exit 1 ;;
  esac
}

# _gh_paths -- stdin: a JSON array of changed files. Prints each .filename.
_gh_paths() {
  python3 -I -c "
import json, sys
for f in json.load(sys.stdin):
    path = f.get('filename', '')
    if path:
        print(path)
"
}

# evidence-prune on GitLab (#817): the callbacks of _vcs_shared_evidence_prune over
# `glab api`; the project reference (_EP_PROJ) is set by the verb's arm. The removal
# is one repository/commits call with a `delete` action per file.
_EP_PROJ="" _EP_STAGE=""

# _gl_ev_call <glab api args...> -- one call; sets _EP_BODY, and on a failure _EP_ST
# (the HTTP status in glab's error text) and _EP_MSG (GitLab's message, else glab's
# own line). 0 on success.
_gl_ev_call() {
  local _gc_o _gc_e _gc_rc=0 _gc_r
  _gc_o="$(mktemp)" && _gc_e="$(mktemp)" || return 1
  glab api "$@" >"$_gc_o" 2>"$_gc_e" || _gc_rc=$?
  _EP_BODY="$(cat "$_gc_o")"
  _EP_ST=""
  _EP_MSG=""
  if [ "$_gc_rc" -ne 0 ]; then
    _gc_r="$(python3 -I -c '
import json, re, sys
body, err = open(sys.argv[1]).read(), open(sys.argv[2]).read().strip()
msg = ""
try:
    d = json.loads(body)
    m = (d.get("message") or d.get("error")) if isinstance(d, dict) else None
    msg = json.dumps(m) if isinstance(m, (dict, list)) else (m or "")
except ValueError:
    pass
if not msg:
    msg = re.sub(r"^(ERROR|glab):\s*", "", err.split("\n")[0])
m = re.search(r"\b([45][0-9][0-9])\b", err)
print((m.group(1) if m else "") + "\t" + msg)' "$_gc_o" "$_gc_e")" || _gc_r=""
    _EP_ST="${_gc_r%%$'\t'*}"
    _EP_MSG="${_gc_r#*$'\t'}"
  fi
  rm -f "${_gc_o:?}" "${_gc_e:?}"
  return "$_gc_rc"
}

_gl_ev_list() {
  _gl_ev_call "projects/$_EP_PROJ/repository/branches/$(_gh_urlenc "$_TALOS_EVIDENCE_BRANCH" /)" || { [ "$_EP_ST" = 404 ] && return 3; return 1; }
  _gl_ev_call --paginate "projects/$_EP_PROJ/repository/tree?ref=$_TALOS_EVIDENCE_BRANCH&recursive=true&per_page=100" || return 1
  # --paginate prints the pages back to back: [..][..]
  printf '%s' "$_EP_BODY" | python3 -I -c '
import json, sys
raw, dec, pos, out = sys.stdin.read(), json.JSONDecoder(), 0, []
while True:
    while pos < len(raw) and raw[pos].isspace():
        pos += 1
    if pos >= len(raw):
        break
    page, pos = dec.raw_decode(raw, pos)
    out += [i["path"] for i in page if i.get("type") == "blob" and i.get("path")]
open(sys.argv[1], "w").write("".join(p + "\n" for p in out))' "$1" \
    || { _EP_ST=200; _EP_MSG="the tree listing is unreadable"; return 1; }
}

_gl_ev_state() {
  _gl_ev_call "projects/$_EP_PROJ/merge_requests/$1" || return 1
  printf '%s' "$_EP_BODY" | python3 -I -c '
import json, sys
print({"merged": "merged", "closed": "closed", "opened": "open"}.get(json.load(sys.stdin).get("state"), ""))'
}

_gl_ev_newest() {
  _gl_ev_call "projects/$_EP_PROJ/repository/commits?ref_name=$_TALOS_EVIDENCE_BRANCH&path=pr-$1&per_page=1" || return 1
  printf '%s' "$_EP_BODY" | python3 -I -c '
import json, sys
c = (json.load(sys.stdin) or [{}])[0]
print(c.get("committed_date") or c.get("created_at") or "")'
}

_gl_ev_remove() {
  python3 -I -c '
import json, sys
out, branch, paths = sys.argv[1:4]
actions = [{"action": "delete", "file_path": p} for p in open(paths).read().split("\n") if p]
open(out, "w").write(json.dumps({"branch": branch, "commit_message": "Prune QA evidence of finished MRs", "actions": actions}))
' "$_EP_STAGE" "$_TALOS_EVIDENCE_BRANCH" "$1" || { _EP_ST=""; _EP_MSG="could not stage the commit"; return 1; }
  _gl_ev_call --method POST "projects/$_EP_PROJ/repository/commits" --input "$_EP_STAGE" --header 'Content-Type: application/json'
}

# ─────────────────────────────────────────────────────────────────────────────
# GITLAB ADAPTER  (best-effort — requires glab authenticated)
# ─────────────────────────────────────────────────────────────────────────────
# `glab api --paginate` emits adjacent arrays. Unlike the object-capable
# _vcs_paginate_merge, these endpoints must reject a non-array on *any* page.
IFS= read -r -d '' _GL_PAGES_PY <<'TALOS_gL9dS4tV2nWq' || true
import json, sys
def pages(text):
    dec, idx, out = json.JSONDecoder(), 0, []
    while True:
        while idx < len(text) and text[idx].isspace():
            idx += 1
        if idx >= len(text):
            if not out:
                sys.exit("pipeline-vcs: empty GitLab response")
            return out
        page, idx = dec.raw_decode(text, idx)
        if not isinstance(page, list):
            sys.exit("pipeline-vcs: expected a GitLab array")
        out.append(page)
TALOS_gL9dS4tV2nWq
# The gitlab check reads of pr-checks-required (#737) and ref-checks-required
# (#928), one script; argv[1] is the mode:
#   mr          stdin: the MR. "<head pipeline id> TAB <status|stale>", or "none",
#               then TAB and the MR's sha when a job that is absent can no longer
#               come (#1689): head_pipeline is null, not left out, or it is a
#               pipeline of that very sha whose status is a known final one
#   pipelines   stdin: a pipeline list, newest first. Its first id, or "none"
#   jobs <req>  stdin: the jobs pages. "<name> TAB <status>" per required job
#   ref <req>   the same rows in the pr-checks shape: name, status, elapsed (from
#               duration), url (web_url)
# Exact names; of several jobs with one name (a retry) the highest id decides.
# GitLab statuses: success passes; failed, canceled, canceling and anything
# unknown fail; the rest below are pending. Any parse failure exits 1.
IFS= read -r -d '' _GL_CHECKS_PY <<'TALOS_mW3nR8pXq2Lk' || true
STATUS = {"success": "pass", "failed": "fail", "canceled": "fail", "canceling": "fail"}
for s in ("created", "waiting_for_resource", "preparing", "pending", "running",
          "scheduled", "manual", "skipped"):
    STATUS[s] = "pending"
def status_of(raw):
    return STATUS.get(raw, "fail") if isinstance(raw, str) else "fail"
def fmt(s):
    h, rest = divmod(s, 3600)
    m, sec = divmod(rest, 60)
    return (str(h) + "h" if h else "") + (str(m) + "m" if h or m else "") + str(sec) + "s" if s else "0"
if sys.argv[1] == "mr":
    mr = json.load(sys.stdin)
    pipe = mr.get("head_pipeline")
    head = mr.get("sha") if isinstance(mr.get("sha"), str) else ""
    if not isinstance(pipe, dict):
        print("none\t\t" + (head if pipe is None and "head_pipeline" in mr else ""))
        sys.exit(0)
    pid = str(pipe.get("id"))
    if not pid.isdigit():
        sys.exit(1)
    sha, want = pipe.get("sha"), mr.get("sha")
    if sha is not None and want is not None and sha != want:
        print(pid + "\tstale")
    else:
        done = sha == head and pipe.get("status") in ("success", "failed", "canceled")
        print(pid + "\t" + status_of(pipe.get("status")) + "\t" + (head if done else ""))
    sys.exit(0)
if sys.argv[1] == "pipelines":
    pipes = json.load(sys.stdin)
    if not isinstance(pipes, list):
        sys.exit(1)
    if not pipes:
        print("none")
        sys.exit(0)
    pid = str(pipes[0].get("id"))
    if not pid.isdigit():
        sys.exit(1)
    print(pid)
    sys.exit(0)
required = [l.strip() for l in sys.argv[2].splitlines() if l.strip()]
best = {}
for page in pages(sys.stdin.read()):
    for job in page:
        jid = job.get("id")
        jid = jid if isinstance(jid, int) else -1
        if job.get("name") in required and (job["name"] not in best or jid > best[job["name"]][0]):
            best[job["name"]] = (jid, job)
for name in required:
    if name not in best:
        continue
    job = best[name][1]
    if sys.argv[1] == "jobs":
        print(name + "\t" + status_of(job.get("status")))
        continue
    dur = job.get("duration")
    secs = int(dur) if isinstance(dur, (int, float)) and not isinstance(dur, bool) and dur > 0 else 0
    url = job.get("web_url") if isinstance(job.get("web_url"), str) else ""
    print("\t".join([name, status_of(job.get("status")), fmt(secs), " ".join(url.split())]))
TALOS_mW3nR8pXq2Lk
_GL_CHECKS_PY="$_GL_PAGES_PY
$_GL_CHECKS_PY"

_gitlab() {
  if ! command -v glab >/dev/null 2>&1; then
    echo "pipeline-vcs: 'glab' not found. Install from https://gitlab.com/gitlab-org/cli" >&2
    exit $((_MERGE_GUARD ? 5 : 1))
  fi

  # Shadow `glab` for the same reason _github shadows `gh` (#173): a single
  # point of truth covering every call site below with zero edits. Defined
  # after the command-v check above so that pre-flight probe still resolves
  # the real binary. glab's rate-limit behaviour is not covered by a repo
  # test fixture today — GitLab returns HTTP 429 with a plain-text/JSON body
  # depending on endpoint; glab CLI surfaces this on stderr typically
  # containing "429" or "too many requests". Match both, best-effort; revisit
  # if a real glab rate-limit stderr sample becomes available.
  glab() { _with_retry "$VERB" command glab "$@"; }

  local verb="$1"; shift
  local RARG=""
  [ -n "$REPO" ] && RARG="-R $REPO"

  # _gl_label_update <issue|mr> <n> -- label-issue / label-pr (#455). Labels come
  # from _parse_label_args' arrays and go to glab as an argv array, never an eval'd
  # string: a label with a quote, `$(`, a space or a leading dash is one argument.
  _gl_label_update() {
    local _glu_args=(glab "$1" update "$2") _glu_lbl
    for _glu_lbl in ${ADD_LABEL_ARR[@]+"${ADD_LABEL_ARR[@]}"}; do _glu_args+=(--label "$_glu_lbl"); done
    for _glu_lbl in ${REMOVE_LABEL_ARR[@]+"${REMOVE_LABEL_ARR[@]}"}; do _glu_args+=(--unlabel "$_glu_lbl"); done
    [ -n "$REPO" ] && _glu_args+=(-R "$REPO")
    _run "${_glu_args[@]}"
  }

  # Provider calls for _vcs_shared_assign_issue (#299). Flags and output
  # shapes checked against upstream glab source in #305: `-F/--output json`
  # prints the client-go Issue, whose `assignees` is [{username, ...}];
  # update's "+" prefix goes to ToAdd and keeps the current assignees;
  # `glab api user` is GET /user, which returns `username`.
  _gl_assignees_get() {
    local _ag_json
    _ag_json="$(glab issue view "$1" --output json $RARG)" || return 1
    printf '%s' "$_ag_json" | python3 -I -c "
import json, sys
for a in json.load(sys.stdin).get('assignees') or []:
    print(a.get('username', ''))
"
  }
  # glab's "+" prefix ADDS to the assignee list instead of replacing it.
  _gl_assignee_add() {
    glab issue update "$1" --assignee "+$2" $RARG
  }
  # "!" removes one assignee and keeps the others (#560).
  _gl_assignee_remove() {
    glab issue update "$1" --assignee "!$2" $RARG
  }
  # The same two calls on a merge request (#775): `mr view --output json`
  # carries `assignees` as [{username, ...}], and `mr update --assignee +<u>`
  # adds without replacing.
  _gl_mr_assignees_get() {
    local _ag_json
    _ag_json="$(glab mr view "$1" --output json $RARG)" || return 1
    printf '%s' "$_ag_json" | python3 -I -c "
import json, sys
for a in json.load(sys.stdin).get('assignees') or []:
    print(a.get('username', ''))
"
  }
  _gl_mr_assignee_add() {
    glab mr update "$1" --assignee "+$2" $RARG
  }
  # Exit 4 when GET /user got no reliable answer, 1 when refused (#1532).
  _gl_current_user() {
    local _glcu_json
    _glcu_json="$(_vcs_identity_run glab api user)" || return $?
    printf '%s' "$_glcu_json" | python3 -I -c "import json, sys; print(json.load(sys.stdin).get('username', ''))"
  }

  # ── Provider calls for upsert-pr-comment and the needs-owner verbs (#763) ──
  # All three act on merge requests, as on azure: gitlab numbers issues and MRs
  # separately. Only mark-needs-owner --work-item acts on an issue (#1649).
  # MR <n>'s notes as the REST comments array _vcs_shared_upsert_pr_comment
  # reads, oldest first: [{"id": "<n>/<note id>", "user": {"login"}, "body"}].
  # Non-zero with no stdout on any fetch or parse failure.
  # attach-design (#1659) sets _GL_UPC_KIND=issues: its note is on the issue.
  _GL_UPC_KIND=merge_requests
  _gl_upc_read() {
    local _raw
    _raw="$(_gl_notes "$_GL_UPC_KIND" "$1")" || return 1
    printf '%s' "$_raw" | python3 -I -c '
import json, sys
print(json.dumps([{"id": "%s/%s" % (sys.argv[1], c["id"]), "user": {"login": c["author"]["login"]}, "body": c["body"]}
                  for c in json.load(sys.stdin)["comments"]]))
' "$1" 2>/dev/null
  }
  # <METHOD> <issues-relative-path> <payload-file>: the GitHub-shaped request
  # _vcs_shared_upsert_pr_comment makes, sent to the MR notes API. `POST
  # issues/<n>/comments` creates a note; `PATCH issues/comments/<n>/<note>`
  # (the id _gl_upc_read gave) rewrites that note with a PUT. The payload is a
  # JSON object with a "body" key, sent as the request body, never on argv.
  _gl_upc_write() {
    local _uw_n="" _uw_note="" _uw_method="" _uw_path=""
    case "$1 $2" in
      "POST issues/"*"/comments")
        _uw_n="${2#issues/}"; _uw_n="${_uw_n%/comments}"
        _uw_method=POST; _uw_path="notes" ;;
      "PATCH issues/comments/"*)
        IFS=/ read -r _uw_n _uw_note <<EOF
${2#issues/comments/}
EOF
        _uw_method=PUT; _uw_path="notes/$_uw_note" ;;
      *) return 1 ;;
    esac
    case "$_uw_n$_uw_note" in ''|*[!0-9]*) return 1 ;; esac
    glab api --method "$_uw_method" "projects/$(_gl_api_project)/$_GL_UPC_KIND/$_uw_n/$_uw_path" \
      --input "$3" --header 'Content-Type: application/json'
  }
  # _gl_attach_commit <dir> <commit message> <file>... -- the files (_ATT_NAMES, in
  # order) as ONE commit on the evidence branch at <dir>/<name> through the
  # repository commits API (glab api sends --input as the body, so the JSON is built
  # in a file). A branch that does not exist is created by `start_branch`, which
  # GitLab refuses for one that does; a path already on the branch is `update`, a
  # new one `create`. Sets _AF_ROOT (the project's web URL); on a failure returns 1
  # with the reason in _AF_WHY.
  _gl_attach_commit() {
    local _ac_dir="$1" _ac_msg="$2" _ac_i=0 _ac_f _ac_body _ac_err _ac_resp _ac_proj _ac_def _ac_start="" _ac_ex="" _ac_pairs=()
    shift 2
    _AF_WHY="" _AF_ROOT=""
    _ac_body="$(mktemp)" && [ -n "$_ac_body" ] || { echo "pipeline-vcs: $VERB: could not create a temp file; nothing posted" >&2; exit 1; }
    _ac_err="$(mktemp)" && [ -n "$_ac_err" ] || { rm -f "${_ac_body:?}"; echo "pipeline-vcs: $VERB: could not create a temp file; nothing posted" >&2; exit 1; }
    _ac_proj="$(_gl_api_project)"
    _ac_resp="$(glab api "projects/$_ac_proj" 2>"$_ac_err")" || { _AF_WHY="$(cat "$_ac_err")"; [ -n "$_AF_WHY" ] || _AF_WHY="could not read the project"; }
    if [ -z "$_AF_WHY" ]; then
      _ac_def="$(printf '%s' "$_ac_resp" | _gh_field default_branch 2>/dev/null)"
      _AF_ROOT="$(printf '%s' "$_ac_resp" | _gh_field web_url 2>/dev/null)"
      [ -n "$_ac_def" ] && [ -n "$_AF_ROOT" ] || _AF_WHY="could not read the project's default branch and URL"
    fi
    if [ -z "$_AF_WHY" ]; then
      # An absent branch starts from the default branch; the tree of an existing
      # one says which of the paths are already there.
      if ! glab api "projects/$_ac_proj/repository/branches/$(_gh_urlenc "$_TALOS_EVIDENCE_BRANCH" /)" >/dev/null 2>&1; then
        _ac_start="$_ac_def"
      else
        _ac_ex="$(glab api "projects/$_ac_proj/repository/tree?path=$_ac_dir&ref=$_TALOS_EVIDENCE_BRANCH&per_page=100" 2>/dev/null | python3 -I -c '
import json, sys
try:
    print("\n".join(i.get("path") or "" for i in json.load(sys.stdin)))
except Exception:
    print("")' 2>/dev/null)" || _ac_ex=""
      fi
      for _ac_f in "$@"; do
        _ac_pairs+=("$_ac_dir/${_ATT_NAMES[$_ac_i]}" "$_ac_f")
        _ac_i=$((_ac_i + 1))
      done
      python3 -I -c '
import base64, json, sys
out, branch, start, msg, existing = sys.argv[1:6]
have = set(existing.split("\n"))
rest = sys.argv[6:]
body = {"branch": branch, "commit_message": msg,
        "actions": [{"action": "update" if path in have else "create", "file_path": path, "encoding": "base64",
                     "content": base64.b64encode(open(f, "rb").read()).decode("ascii")}
                    for path, f in zip(rest[::2], rest[1::2])]}
if start:
    body["start_branch"] = start
open(out, "w").write(json.dumps(body))
' "$_ac_body" "$_TALOS_EVIDENCE_BRANCH" "$_ac_start" "$_ac_msg" "$_ac_ex" "${_ac_pairs[@]}" \
        || _AF_WHY="could not read the files"
    fi
    if [ -z "$_AF_WHY" ]; then
      _vcs_evidence_fence upload || { rm -f "${_ac_body:?}" "${_ac_err:?}"; exit 1; }
      : > "$_ac_err"
      if ! glab api --method POST "projects/$_ac_proj/repository/commits" --input "$_ac_body" \
        --header 'Content-Type: application/json' >/dev/null 2>"$_ac_err"; then
        # glab's own error is the reason; with none, a plain statement.
        cat "$_ac_err" >&2
        _AF_WHY="$(cat "$_ac_err")"
        [ -n "$_AF_WHY" ] || _AF_WHY="the commit was refused"
      fi
    fi
    rm -f "${_ac_body:?}" "${_ac_err:?}"
    [ -z "$_AF_WHY" ]
  }
  # <mr> <body>: mark-needs-owner's question, as a new MR note.
  _gl_no_post_comment() { glab mr note "$1" --message "$2" $RARG; }
  _gl_no_label_add() { glab mr update "$1" --label "$_TALOS_NEEDS_OWNER_LABEL" $RARG; }
  _gl_no_label_remove() { glab mr update "$1" --unlabel "$_TALOS_NEEDS_OWNER_LABEL" $RARG; }
  # The same two writes on issue <n> (mark-needs-owner --work-item, #1649).
  _gl_no_post_issue_comment() { glab issue note "$1" --message "$2" $RARG; }
  _gl_no_issue_label_add() { glab issue update "$1" --label "$_TALOS_NEEDS_OWNER_LABEL" $RARG; }
  # The open MRs carrying the label as the REST issues array list-needs-owner
  # collects: [{"number": <iid>, "state": "open", "labels": [{"name"}],
  # "pull_request": {}}]. Every page of the opened MRs filtered by the label,
  # filtered again here, so a server that ignores the filter lists nothing
  # extra. Non-zero with nothing printed on any failure or a non-array answer.
  _gl_no_items() {
    local _raw
    _raw="$(glab api --paginate "projects/$(_gl_api_project)/merge_requests?state=opened&labels=$_TALOS_NEEDS_OWNER_LABEL_URL&per_page=100")" || return 1
    printf '%s' "$_raw" | _vcs_paginate_merge | python3 -I -c '
import json, sys
try:
    mrs = json.load(sys.stdin)
    # _vcs_paginate_merge wraps an error object into a one-item list, so a
    # real MR is told by its iid.
    assert isinstance(mrs, list) and all(isinstance(m, dict) and isinstance(m.get("iid"), int) for m in mrs)
    out = [{"number": m["iid"], "state": "open",
            "labels": [{"name": l["name"] if isinstance(l, dict) else l} for l in m.get("labels") or []],
            "pull_request": {}}
           for m in mrs if sys.argv[1] in [l["name"] if isinstance(l, dict) else l for l in m.get("labels") or []]]
except Exception:
    sys.exit(1)
print(json.dumps(out))
' "$_TALOS_NEEDS_OWNER_LABEL"
  }

  # <remote-or-path> -> "<host><TAB><group/sub/project>" (#303). With
  # vcs.repo unset on a self-hosted instance the auto-detect leaves REPO as
  # the whole remote (https://host/g/p.git, ssh://git@host:22/g/p.git or
  # git@host:g/p.git); strip the scheme, user, host, port and .git so REST
  # paths and reference matching see the bare project path. A plain
  # "group/project" has no host.
  _gl_split_repo() {
    python3 -I -c '
import re, sys
r, host = sys.argv[1].strip(), ""
m = re.match(r"^[A-Za-z][\w+.-]*://(?:[^@/]*@)?([^/:]*)(?::\d*)?(?:/(.*))?$", r)
if m:
    host, path = m.group(1), m.group(2) or ""
elif re.match(r"^(?:[^@/:]+@)?[^/:]+:", r):
    left, path = r.split(":", 1)
    host = left.rsplit("@", 1)[-1]
else:
    path = r
path = path.strip("/")
if path.endswith(".git"):
    path = path[:-4]
print(host.lower() + "\t" + path)
' "$1"
  }
  _gl_repo_path() { _gl_split_repo "$REPO" | cut -f2; }
  # The project's host: from REPO when it carries one, else from the origin
  # remote; empty when neither does (callers then accept any host). A host
  # without a dot is an ssh alias (`git@gitlab-work:g/p.git` via
  # ~/.ssh/config), not the name in the project's https issue URLs, so it
  # counts as unknown too rather than rejecting every valid URL.
  _gl_repo_host() {
    local _h
    _h="$(_gl_split_repo "$REPO" | cut -f1)"
    [ -n "$_h" ] || _h="$(_gl_split_repo "$(git remote get-url origin 2>/dev/null)" | cut -f1)"
    case "$_h" in *.*) printf '%s' "$_h" ;; esac
  }
  # REST project reference for `glab api` (#303):
  # the URL-encoded project path (GitLab accepts it wherever :id goes), or
  # glab's own :id placeholder for the current directory's project.
  _gl_api_project() {
    local _p
    _p="$(_gl_repo_path)"
    if [ -n "$_p" ]; then
      python3 -I -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$_p"
    else
      echo ":id"
    fi
  }
  # MR iids are interpolated into REST paths -- accept digits only.
  _gl_require_iid() {
    case "$2" in
      ''|*[!0-9]*) echo "pipeline-vcs: $1: expected a numeric MR iid, got '$2'" >&2; return 1 ;;
    esac
  }
  # read-attempt's answer for issue <iid> (the arm's id check is already done):
  # the verb's body, and what check-attempt reads in-process.
  _gl_issue_notes() { _gl_notes issues "$1"; }
  _gl_read_attempt() { _vcs_shared_read_attempt_run "$1" _gl_issue_notes _gl_current_user; }
  # Buffer the CLI result before parsing: a failed later request can still
  # leave a complete, valid first page on stdout. Never route a partial list.
  _gl_records() {
    local _raw
    _raw="$(glab api --paginate "$1")" || return 1
    printf '%s' "$_raw" | python3 -I -c "$_GL_PAGES_PY"'
try:
    records = [r for page in pages(sys.stdin.read()) for r in page]
except ValueError:
    sys.exit("pipeline-vcs: unreadable GitLab page")
if any(not isinstance(r, dict) or type(r.get("iid")) is not int for r in records):
    sys.exit("pipeline-vcs: missing GitLab iid")
print(json.dumps(records))'
  }
  # glab MR list JSON on stdin -> the shared {number,state,title,
  # headRefName,body} PR shape (find-pr, check-closing-keyword).
  _gl_mrs_to_prs() {
    python3 -I -c '
import json, sys
mrs = json.load(sys.stdin)
json.dump([{"number": m["iid"],
            "state": {"opened": "OPEN", "merged": "MERGED"}.get(m.get("state", ""), "CLOSED"),
            "title": m.get("title", ""),
            "headRefName": m.get("source_branch") or m.get("sourceBranch") or "",
            "body": m.get("description") or ""} for m in mrs], sys.stdout)
'
  }
  # `_gl_normalise <issues|issue|prs|mr>` (#735): raw `glab ... --output json` on
  # stdin -> the same JSON with the keys pipeline-next.py reads added next to
  # the raw ones (which stay): number (from iid), title, state, body (from
  # description), labels[{name}] (glab prints plain strings); for MRs also
  # headRefName, baseRefName, isDraft and isCrossRepository (false only when
  # both project ids are present and equal: pipeline-next.py trusts `is False`).
  # Output that is not the expected array (issue, mr: object) is an error with
  # nothing on stdout.
  _gl_normalise() {
    python3 -I -c '
import json, sys

kind = sys.argv[1]

def labels(raw):
    return [l if isinstance(l, dict) else {"name": l} for l in (raw or [])]

def item(i):
    i["number"] = i.get("iid")
    i["body"] = i.get("description") or ""
    i["labels"] = labels(i.get("labels"))
    a = i.get("author")
    if isinstance(a, dict) and "login" not in a:
        i["author"] = dict(a, login=a.get("username", ""))
    return i

def pr(m):
    item(m)
    src, dst = m.get("source_project_id"), m.get("target_project_id")
    m["headRefName"] = m.get("source_branch") or m.get("sourceBranch") or ""
    m["baseRefName"] = m.get("target_branch") or m.get("targetBranch") or ""
    m["isDraft"] = bool(m.get("draft"))
    m["isCrossRepository"] = not (src is not None and src == dst)
    return m

try:
    d = json.loads(sys.stdin.read())
    if kind in ("issue", "mr"):
        assert isinstance(d, dict)
        d = (item if kind == "issue" else pr)(d)
    else:
        assert isinstance(d, list) and all(isinstance(x, dict) for x in d)
        d = [(item if kind == "issues" else pr)(x) for x in d]
except Exception:
    sys.exit("pipeline-vcs: glab did not print the expected JSON " + ("object" if kind in ("issue", "mr") else "array"))
print(json.dumps(d))
' "$1"
  }
  # The notes of issue or MR <n> (`_gl_notes <issues|merge_requests> <n>`) as
  # {"comments": [...]} in the read-comments shape (#735, #736): every page,
  # system notes dropped, oldest first. Returns non-zero with no stdout on an
  # API failure or output that is not notes.
  _gl_notes() {
    local _raw
    _raw="$(glab api --paginate "projects/$(_gl_api_project)/$1/$2/notes?per_page=100&order_by=created_at&sort=asc")" || return 1
    printf '%s' "$_raw" | _vcs_paginate_merge | python3 -I -c '
import json, sys
try:
    notes = json.load(sys.stdin)
    # _vcs_paginate_merge wraps an error object into a one-item list, so a
    # real note is told by its id.
    assert isinstance(notes, list) and all(isinstance(n, dict) and "id" in n for n in notes)
    import os
    review = os.environ.get("TALOS_DESIGN_REVIEW") in ("1", "owner")
    out = [{"id": n.get("id"), "body": n.get("body") or "",
            **({"url": n["url"]} if review and n.get("url") else {}),
            "author": {"login": (n.get("author") or {}).get("username", "")},
            "createdAt": n.get("created_at", ""), "updatedAt": n.get("updated_at", "")}
           for n in notes if not n.get("system")]
except Exception:
    sys.exit(1)
print(json.dumps({"comments": out}))
'
  }
  # Issue <n>'s design:* label history for the owner's gate (_vi_spec_answer):
  # GET projects/:id/issues/<n>/resource_label_events, every page. A deleted
  # label's event has no label; it cannot be a design label that is there now.
  _gl_design_events() {
    local _raw
    _raw="$(glab api --paginate "projects/$(_gl_api_project)/issues/$1/resource_label_events?per_page=100")" || return 1
    [ -n "$_raw" ] || return 1
    printf '%s' "$_raw" | _vcs_paginate_merge | python3 -I -c '
import json, sys
out = []
for e in json.load(sys.stdin):
    if e["action"] not in ("add", "remove"):
        sys.exit(1)
    label = (e["label"] or {}).get("name") or ""
    if label.casefold().startswith("design:"):
        who = (e.get("user") or {}).get("username") or ""
        out.append({"label": label, "action": e["action"], "actor": who, "human": bool(who), "at": e["created_at"]})
print(json.dumps(out))' 2>/dev/null
  }
  # MR <iid> as the approval-marker readers' input (#736): {"headRefOid",
  # "baseRefName", "labels", "comments"} from `glab mr view` (head sha from
  # .sha, else .diff_refs.head_sha; labels are plain strings) and the MR's
  # notes. Non-zero with no stdout when either read fails or the MR has no sha.
  _gl_marker_data() {
    local _mr _cm
    _mr="$(glab mr view "$1" --output json $RARG 2>/dev/null)" || return 1
    _cm="$(_gl_notes merge_requests "$1")" || return 1
    printf '%s\n%s' "$_cm" "$_mr" | python3 -I -c '
import json, sys
head, _, mr = sys.stdin.read().partition("\n")
mr = json.loads(mr)
sha = (mr.get("sha") or (mr.get("diff_refs") or {}).get("head_sha") or "").lower()
if not sha:
    sys.exit(1)
json.dump({"headRefOid": sha,
           "baseRefName": mr.get("target_branch") or "",
           "labels": [{"name": l["name"] if isinstance(l, dict) else l} for l in mr.get("labels") or []],
           "comments": json.loads(head)["comments"]}, sys.stdout)
' 2>/dev/null
  }
  # MR <iid>'s changed paths, one per line (#303): new_path covers added,
  # modified and renamed files. GET /projects/:id/merge_requests/:iid/diffs,
  # every page. Returns non-zero with no stdout on an API failure or an
  # empty/unparseable response -- never a short or empty "no files" list.
  # GitLab itself truncates MRs above its instance diff limits.
  _gl_pr_files() {
    local _diffs
    _diffs="$(_gl_mr_diffs "$1")" || return 1
    # Strict parse: an entry without new_path (e.g. an error object) is a
    # failure, not an MR with no files -- raises before anything is printed.
    printf '%s' "$_diffs" | python3 -I -c '
import json, sys
paths = [d["new_path"] for d in json.load(sys.stdin)]
for p in paths:
    print(p)
' 2>/dev/null
  }
  # MR <iid>'s diffs (#766), every page merged into one JSON array; the fetch
  # _gl_pr_files and `diff-pr --stat` share. Non-zero with no stdout on an API
  # failure or an empty response.
  _gl_mr_diffs() {
    local _raw
    _raw="$(glab api --paginate "projects/$(_gl_api_project)/merge_requests/$1/diffs?per_page=100")" || return 1
    [ -n "$_raw" ] || return 1
    printf '%s' "$_raw" | _vcs_paginate_merge
  }
  # MR <iid>'s diffs as a git unified diff (#1374): `glab mr diff` is not one a
  # parser can rely on, so the headers come from the API's own fields. A file
  # GitLab withholds (too_large, collapsed) fails the whole read.
  _gl_pr_git_diff() {
    local _diffs
    _diffs="$(_gl_mr_diffs "$1")" || return 1
    printf '%s' "$_diffs" | python3 -I -c '
import json, sys
out = []
for d in json.load(sys.stdin):
    old, new, body = d["old_path"], d["new_path"], d.get("diff") or ""
    if "\n" in old + new:
        sys.exit("pipeline-vcs: diff-pr: a path holds a newline")
    if not body and (d.get("too_large") or d.get("collapsed")):
        sys.exit("pipeline-vcs: diff-pr: GitLab withholds the diff of " + new)
    added, deleted = d.get("new_file"), d.get("deleted_file")
    out.append("diff --git a/%s b/%s\n" % (old, new))
    if added or deleted:
        out.append("%s file mode 100644\n" % ("new" if added else "deleted"))
    if body:
        out.append("--- %s\n" % ("/dev/null" if added else "a/" + old))
        out.append("+++ %s\n" % ("/dev/null" if deleted else "b/" + new))
        out.append(body if body.endswith("\n") else body + "\n")
sys.stdout.buffer.write("".join(out).encode("utf-8"))
'
  }
  # MR <iid>'s per-file additions and deletions in _diff_stat_format's input
  # shape (#766): the +/- lines of each file's hunks (the diff field has no
  # ---/+++ header, so a deleted line starting `--` still counts), path =
  # new_path. Strict like _gl_pr_files: an entry without new_path fails.
  _gl_pr_stat_json() {
    local _diffs
    _diffs="$(_gl_mr_diffs "$1")" || return 1
    printf '%s' "$_diffs" | python3 -I -c '
import json, sys
out = []
for d in json.load(sys.stdin):
    add = dele = 0
    in_hunk = False
    for line in (d.get("diff") or "").split("\n"):
        if line.startswith("@@"):
            in_hunk = True
        elif in_hunk and line.startswith("+"):
            add += 1
        elif in_hunk and line.startswith("-"):
            dele += 1
    out.append({"filename": d["new_path"], "additions": add, "deletions": dele})
print(json.dumps(out))
' 2>/dev/null
  }

  case "$verb" in
    assign-issue)
      _vcs_shared_assign_issue "${1:-}" _gl_assignees_get _gl_assignee_add _gl_current_user
      ;;
    assign-pr)
      _vcs_shared_assign_pr "${1:-}" _gl_mr_assignees_get _gl_mr_assignee_add _gl_current_user
      ;;
    current-user)
      _vcs_shared_print_current_user _gl_current_user
      exit $?
      ;;
    issue-assignees)
      _vcs_shared_issue_assignees "${1:-}" _gl_assignees_get || exit 1
      ;;
    unassign-issue)
      _vcs_shared_unassign_issue "${1:-}" "${2:-}" _gl_assignees_get _gl_assignee_remove || exit 1
      ;;
    list-assignees|list-issues|list-prs|find-pr)
      # `--state opened` is not a glab list flag. Use the project REST
      # endpoints so the state filter applies to every page, including find-pr.
      local _resource=issues _state=opened _ep _records
      case "$verb" in
        list-prs) _resource=merge_requests ;;
        find-pr)
          _resource=merge_requests
          case "${2:-open}" in merged|closed|all) _state="$2" ;; esac ;;
      esac
      _ep="projects/$(_gl_api_project)/$_resource?state=$_state&per_page=100"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api --paginate $_ep"; return 0; }
      _records="$(_gl_records "$_ep")" || exit 1
      case "$verb" in
        list-assignees) printf '%s' "$_records" | _vcs_shared_assignee_map gitlab ;;
        list-issues) printf '%s' "$_records" | _gl_normalise issues ;;
        list-prs) printf '%s' "$_records" | _gl_normalise prs ;;
        find-pr)
          printf '%s' "$_records" | _gl_mrs_to_prs | \
            _vcs_shared_find_pr "$1" "${2:-open}" "$(_gl_repo_path)" gitlab "$(_gl_repo_host)" ;;
      esac
      ;;
    list-default-commits)
      # The scoreboard's revert read (#800): the base branch's commits, newest
      # first, every page (`glab api --paginate` has no page cap to hit).
      local _gldc_since _gldc_ep _gldc_raw
      _gldc_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      _gldc_ep="projects/$(_gl_api_project)/repository/commits?per_page=100"
      [ -n "$BASE_BRANCH" ] && _gldc_ep="${_gldc_ep}&ref_name=${BASE_BRANCH}"
      [ -n "$_gldc_since" ] && _gldc_ep="${_gldc_ep}&since=${_gldc_since}T00:00:00Z"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api --paginate $_gldc_ep"; return 0; }
      _gldc_raw="$(glab api --paginate "$_gldc_ep")" || exit 1
      printf '%s' "$_gldc_raw" | _vcs_paginate_merge | _vcs_commits_shape gitlab || exit 1
      ;;
    list-regresses)
      # The scoreboard's fix-forward read (#800): the `**Regresses:** #<n>` lines
      # of every issue and merge request, in any state.
      local _glr_since _glr_q="scope=all&state=all&per_page=100" _glr_proj _glr_iss _glr_mrs
      _glr_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      [ -n "$_glr_since" ] && _glr_q="${_glr_q}&created_after=${_glr_since}T00:00:00Z"
      _glr_proj="projects/$(_gl_api_project)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api --paginate $_glr_proj/issues?$_glr_q; glab api --paginate $_glr_proj/merge_requests?$_glr_q | the **Regresses:** lines"
        return 0
      fi
      _glr_iss="$(glab api --paginate "$_glr_proj/issues?$_glr_q")" || exit 1
      _glr_mrs="$(glab api --paginate "$_glr_proj/merge_requests?$_glr_q")" || exit 1
      _glr_iss="$(printf '%s' "$_glr_iss" | _vcs_paginate_merge | _vcs_regresses_items gitlab issue)" || exit 1
      _glr_mrs="$(printf '%s' "$_glr_mrs" | _vcs_paginate_merge | _vcs_regresses_items gitlab pr)" || exit 1
      printf '%s\n%s\n' "$_glr_iss" "$_glr_mrs" | _vcs_regresses_shape "$_glr_since" || exit 1
      ;;
    list-merged-prs)
      # The map's merged read (#889): merge requests merged into the base branch
      # since a date, newest first, with the issue each closes. Every page
      # (`glab api --paginate` has no page cap to hit).
      local _glmp_since _glmp_ep _glmp_raw
      _glmp_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      _glmp_ep="projects/$(_gl_api_project)/merge_requests?state=merged&order_by=updated_at&sort=desc&per_page=100"
      [ -n "$BASE_BRANCH" ] && _glmp_ep="${_glmp_ep}&target_branch=${BASE_BRANCH}"
      [ -n "$_glmp_since" ] && _glmp_ep="${_glmp_ep}&updated_after=${_glmp_since}T00:00:00Z"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api --paginate $_glmp_ep"; return 0; }
      _glmp_raw="$(glab api --paginate "$_glmp_ep")" || exit 1
      printf '%s' "$_glmp_raw" | _vcs_paginate_merge | _vcs_merged_prs_shape gitlab "$_glmp_since" "$(_gl_repo_path)" || exit 1
      ;;
    view-issue)
      # The issue plus its notes (#735), normalised like the azure adapter's;
      # --spec and --since-stage filter the comments as on github. Fail closed
      # (nothing on stdout) when a read fails.
      local _glvi_n="${1:-}" _glvi_spec=false _glvi_since=false _glvi_out _glvi_cm _glvi_meta
      shift
      for _vi_a in "$@"; do
        case "$_vi_a" in
          --spec) _glvi_spec=true ;;
          --since-stage) _glvi_since=true ;;
        esac
      done
      case "$_glvi_n" in
        ''|*[!0-9]*) echo "pipeline-vcs: view-issue: expected a numeric issue number, got '$_glvi_n'" >&2; exit 1 ;;
      esac
      if [ "$DRY_RUN" = "true" ]; then
        _run glab issue view "$_glvi_n" --output json $RARG
        echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/issues/$_glvi_n/notes?per_page=100&order_by=created_at&sort=asc"
        return 0
      fi
      _glvi_out="$(glab issue view "$_glvi_n" --output json $RARG)" || exit 1
      _glvi_out="$(printf '%s\n' "$_glvi_out" | _gl_normalise issue)" || exit 1
      _glvi_cm="$(_gl_notes issues "$_glvi_n")" || { echo "pipeline-vcs: view-issue: could not fetch issue #$_glvi_n notes" >&2; exit 1; }
      if [ "$_glvi_spec" = "true" ] || [ "$_glvi_since" = "true" ]; then
        _glvi_meta="$(printf '%s' "$_glvi_out" | python3 -I -c "
import json, sys
d = json.load(sys.stdin)
print(json.dumps({'title': d.get('title') or '', 'body': d.get('body') or '', 'labels': d.get('labels') or [],
                  'author': d.get('author')}))
")" || exit 1
        if [ "$_glvi_spec" = "true" ]; then
          _vi_spec_answer "$_glvi_n" _gl_design_events "$_glvi_meta" "$_glvi_cm" _gl_current_user
        else
          _vi_delta_filter "$_glvi_meta" "$_glvi_cm" _gl_current_user
        fi
        return
      fi
      printf '%s\n%s' "$_glvi_cm" "$_glvi_out" | python3 -I -c "
import json, sys
head, _, item = sys.stdin.read().partition('\n')
d = json.loads(item)
d['comments'] = json.loads(head)['comments']
print(json.dumps(d))
"
      ;;
    comment-issue)
      local n="$1" body="$2"
      _run glab issue note "$n" --message "$body" $RARG
      ;;
    close-issue)
      local n="$1"
      if [ "$DRY_RUN" = "true" ]; then
        if [ -n "$_TALOS_NO_COMMENT" ]; then
          echo "[dry-run] glab issue close $n $RARG (--no-comment)"
        else
          echo "[dry-run] glab issue note $n --message <body> && glab issue close $n $RARG"
        fi
      else
        [ -n "$_TALOS_NO_COMMENT" ] || glab issue note "$n" --message "$2" $RARG \
          || { echo "pipeline-vcs: close-issue: comment on issue #$n was not posted; issue left open" >&2; return 1; }
        glab issue close "$n" $RARG
      fi
      ;;
    label-issue)
      local n="$1"; shift
      _parse_label_args "$@"
      _gl_label_update issue "$n"
      ;;
    create-issue)
      local title="$1" body_file="$2"; shift 2
      local label_args=()
      while [ $# -gt 0 ]; do
        case "$1" in
          --label) [ $# -ge 2 ] || _vcs_flag_needs_value --label "create-issue <title> <body-file> [--label <label>]..."; label_args+=("--label" "$2"); shift 2 ;;
          *) shift ;;
        esac
      done
      if [ "$DRY_RUN" = "true" ]; then
        _run glab issue create --title "$title" \
          --description "$(cat "$body_file")" \
          "${label_args[@]+"${label_args[@]}"}" $RARG
        return 0
      fi
      local _ci_url
      _ci_url="$(glab issue create --title "$title" \
        --description "$(cat "$body_file")" \
        "${label_args[@]+"${label_args[@]}"}" $RARG)" || return
      [ -n "$_ci_url" ] && printf '%s\n' "$_ci_url"
      # Assign the new issue (#299) -- stdout stays glab's own output.
      _vcs_shared_assign_issue "$(_vcs_issue_number_from_url "$_ci_url")" \
        _gl_assignees_get _gl_assignee_add _gl_current_user >&2
      ;;
    create-pr)
      local branch="$1" title="$2" body_file="$3"
      [ -z "$BASE_BRANCH" ] && BASE_BRANCH="$(glab repo view --format='%{default_branch}' 2>/dev/null || echo main)"
      local _draft_arg=""; [ "$_PR_DRAFT" = "true" ] && _draft_arg="--draft"
      if [ "$DRY_RUN" = "true" ]; then
        _run glab mr create --source-branch "$branch" --target-branch "$BASE_BRANCH" --yes \
          --title "$title" --description "$(cat "$body_file")" $RARG $_draft_arg
        return 0
      fi
      local _cp_url
      _cp_url="$(glab mr create --source-branch "$branch" --target-branch "$BASE_BRANCH" --yes \
        --title "$title" --description "$(cat "$body_file")" $RARG $_draft_arg)" || return
      [ -n "$_cp_url" ] && printf '%s\n' "$_cp_url"
      # Assign the new MR (#775) -- stdout stays glab's own output.
      _vcs_shared_assign_pr "$(_vcs_mr_number_from_url "$_cp_url")" \
        _gl_mr_assignees_get _gl_mr_assignee_add _gl_current_user >&2
      ;;
    ready-pr|draft-pr)
      # (#332) `glab mr update <n> --ready|--draft`.
      local _rd_n="${1:-}" _rd_flag="--ready"
      _vcs_require_pr_id "$VERB" "$_rd_n"
      [ "$VERB" = "draft-pr" ] && _rd_flag="--draft"
      _run glab mr update "$_rd_n" "$_rd_flag" $RARG
      ;;
    pr-is-draft)
      # (#332) glab's MR JSON carries a boolean `draft`. Fail closed.
      _gitlab_fetch_draft() {
        glab mr view "$1" --output json $RARG
      }
      _vcs_shared_pr_is_draft "${1:-}" draft \
        "glab mr view ${1:-} --output json $RARG" _gitlab_fetch_draft
      ;;
    pr-ci-runs)
      _vcs_draft_unsupported pr-ci-runs gitlab
      ;;
    view-pr)
      # JSON with labels[{name}] and headRefName, as on github and azure: the
      # label readers (gate merge, the merge queue) parse it (#1694).
      if [ "$DRY_RUN" = "true" ]; then
        _run glab mr view "$1" --output json $RARG
        return 0
      fi
      local _glvp_out
      _glvp_out="$(glab mr view "$1" --output json $RARG)" || exit 1
      printf '%s\n' "$_glvp_out" | _gl_normalise mr || exit 1
      ;;
    pr-state)
      # pr-state <iid> [--labels] (#1681): same contract as github.
      local n="${1:-}" _ps_mr
      _gl_require_iid pr-state "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab mr view $n --output json $RARG  # .state, .labels"
        return 0
      fi
      _ps_mr="$(glab mr view "$n" --output json $RARG)" || exit 1
      printf '%s' "$_ps_mr" | _vcs_shared_pr_state "$n" "${2:-}"
      ;;
    pr-head-ref)
      # pr-head-ref <iid> (#607) -- the MR's source branch, same contract as
      # github: a failed fetch or an answer without the branch exits 1 with no
      # stdout.
      local n="${1:-}" _phr_ref
      _gl_require_iid pr-head-ref "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab mr view $n --output json $RARG  # .source_branch"
        return 0
      fi
      _phr_ref="$(glab mr view "$n" --output json $RARG 2>/dev/null | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    d = {}
print(d.get('source_branch') or d.get('sourceBranch') or '')
" 2>/dev/null)"
      [ -z "$_phr_ref" ] && { echo "pipeline-vcs: pr-head-ref: could not resolve the head branch of MR !$n" >&2; exit 1; }
      printf '%s\n' "$_phr_ref"
      ;;
    pr-head)
      # pr-head <iid> (#736) -- the MR's head sha, same contract as github: a
      # failed fetch or an MR without a sha exits 1 with no stdout.
      local n="${1:-}" _ph_sha
      _gl_require_iid pr-head "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab mr view $n --output json $RARG  # .sha (else .diff_refs.head_sha)"
        return 0
      fi
      _ph_sha="$(glab mr view "$n" --output json $RARG 2>/dev/null | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    d = {}
print((d.get('sha') or (d.get('diff_refs') or {}).get('head_sha') or '').lower())
" 2>/dev/null)"
      [ -z "$_ph_sha" ] && { echo "pipeline-vcs: pr-head: could not resolve head SHA for MR !$n" >&2; exit 1; }
      printf '%s\n' "$_ph_sha"
      ;;
    pr-merge-commit)
      # pr-merge-commit <iid> (#1661), same contract as github: a squash or merge
      # commit, else (fast-forward) the MR's head, which is then on the target branch.
      local n="${1:-}" _pm_sha
      _gl_require_iid pr-merge-commit "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab mr view $n --output json $RARG  # .merge_commit_sha, .squash_commit_sha, .sha"; return 0; }
      _pm_sha="$(glab mr view "$n" --output json $RARG 2>/dev/null | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
if d.get("state") == "merged":
    print((d.get("merge_commit_sha") or d.get("squash_commit_sha") or d.get("sha") or "").lower())' 2>/dev/null)" || _pm_sha=""
      [ -z "$_pm_sha" ] && { echo "pipeline-vcs: pr-merge-commit: could not resolve the merge commit of MR !$n" >&2; exit 1; }
      printf '%s\n' "$_pm_sha"
      ;;
    read-comments)
      # read-comments <iid> (#736): every note of the MR as {"comments": [...]},
      # the shared reader behind post-approval's duplicate check. With
      # --work-item (#1633, as azure) the id is an issue and its notes are read
      # (post-merge's markers). Fail-closed: nothing on stdout and exit 1 on any
      # failure.
      local n="${1:-}" _rc_kind=merge_requests
      [ "${2:-}" = "--work-item" ] && _rc_kind=issues
      [ -z "$n" ] && { echo "pipeline-vcs: read-comments: missing MR number" >&2; exit 1; }
      _gl_require_iid read-comments "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/$_rc_kind/$n/notes?per_page=100&order_by=created_at&sort=asc"
        return 0
      fi
      _gl_notes "$_rc_kind" "$n" || { echo "pipeline-vcs: read-comments: could not fetch the $_rc_kind #$n notes" >&2; exit 1; }
      ;;
    read-attempt)
      # read-attempt <issue> (#736): as github, from the issue's notes.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: read-attempt: missing issue number" >&2; exit 1; }
      _gl_require_iid read-attempt "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] read-attempt $n: GET projects/$(_gl_api_project)/issues/$n/notes (paginated) and extract the last talos:attempt marker"; return 0; }
      _gl_read_attempt "$n"
      ;;
    check-attempt)
      # check-attempt <issue> (#736): exit 1 (with reason) when either ceiling
      # is already reached; records nothing. As github.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: check-attempt: missing issue number" >&2; exit 1; }
      _gl_require_iid check-attempt "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-attempt $n: compare current attempt state against configured ceilings"; return 0; }
      _vcs_shared_check_attempt "$n" _gl_read_attempt "${@:2}"
      ;;
    record-attempt)
      # record-attempt <issue> <stage> [--pr <mr> | --idempotency-key <token>]
      # (#736): see _vcs_shared_record_attempt; the write is an issue note.
      local n="${1:-}" stage="${2:-}"
      _vcs_shared_validate_stage "$n" "$stage" _gl_require_iid || exit $?
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] record-attempt $n $stage: read prior state, post <!-- talos:attempt stage=$stage ... --> marker"; return 0; }
      # Notes keep their markdown as typed, so the marker needs no conversion.
      _gl_post_attempt_marker() { glab issue note "$1" --message "$2" $RARG; }
      shift 2 2>/dev/null || shift "$#"
      _vcs_shared_record_attempt "$n" "$stage" _gl_post_attempt_marker "$@"
      ;;
    check-approval-sha)
      # check-approval-sha <iid> [--stale-list|--evidence-list] (#736): as
      # github; see _vcs_shared_check_approval (the fetch is _gl_marker_data).
      local n="${1:-}"
      _gl_require_iid check-approval-sha "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-approval-sha $n: verify all approval labels match current head SHA"; return 0; }
      _vcs_shared_check_approval "$n" _gl_marker_data _gl_current_user -- "${@:2}"
      ;;
    diff-pr)
      local _dp_stat=false _dp_json _dp_n="$1"
      [ "${2:-}" = "--stat" ] && _dp_stat=true
      if [ "$_dp_stat" = "true" ]; then
        _gl_require_iid diff-pr "$_dp_n" || exit 1
        if [ "$DRY_RUN" = "true" ]; then
          echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/merge_requests/$_dp_n/diffs?per_page=100 | git-diff-stat-style summary"
          return 0
        fi
        _dp_json="$(_gl_pr_stat_json "$_dp_n")" || {
          echo "pipeline-vcs: diff-pr: could not fetch the diffs of MR !$_dp_n" >&2
          exit 1
        }
        printf '%s' "$_dp_json" | _diff_stat_format
        return
      fi
      if [ "${2:-}" = "--git" ]; then
        _gl_require_iid diff-pr "$_dp_n" || exit 1
        if [ "$DRY_RUN" = "true" ]; then
          echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/merge_requests/$_dp_n/diffs?per_page=100 | git unified diff"
          return 0
        fi
        _gl_pr_git_diff "$_dp_n" || {
          echo "pipeline-vcs: diff-pr: could not build the diff of MR !$_dp_n" >&2
          exit 1
        }
        return
      fi
      _run glab mr diff "$_dp_n" $RARG
      ;;
    checkout-pr)
      _run glab mr checkout "$1" $RARG
      ;;
    approve-pr)
      local n="$1" body="${2:-}"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab mr approve $n $RARG  # note: body not posted separately on approve"
      else
        glab mr approve "$n" $RARG
        # glab mr approve has no --body; post comment separately if body given
        [ -n "$body" ] && glab mr note "$n" --message "$body" $RARG
      fi
      ;;
    label-pr)
      local n="$1"; shift
      _parse_label_args "$@"
      _gl_label_update mr "$n"
      ;;
    pr-checks)
      _run glab mr ci status "$1" $RARG
      ;;
    merge-pr)
      # --sha (#941): glab merges only while the source branch HEAD is it.
      if [ -n "$_MERGE_GUARD" ] && [ "$DRY_RUN" != true ]; then
        # `glab mr merge` reports a rejection only as text and exit 1. The same
        # merge endpoint through `glab api --include` prints the HTTP status
        # line first; its exit code and stderr decide nothing. `command` skips
        # the retry wrapper, which drops stdout when stderr mentions a 429.
        local _gm_proj _gm_raw _gm_st="" _gm_re='^HTTP/[0-9.]+ ([0-9]{3})([^0-9]|$)'
        _gm_proj="$(_gl_api_project)" && [ -n "$_gm_proj" ] \
          || { echo "pipeline-vcs: merge-pr: could not resolve the GitLab project; nothing merged" >&2; exit 5; }
        # Use the same repository override as the guard reads. --hostname
        # rejects custom ports; without an override api uses the checkout.
        _vcs_landing_guard "$1" || exit 5
        _gm_raw="$(command glab api --include --method PUT "projects/$_gm_proj/merge_requests/$1/merge" \
          -f "sha=$_MERGE_SHA" -F auto_merge=false ${REPO:+-R "$REPO"})" || :
        if [[ "$_gm_raw" =~ $_gm_re ]]; then _gm_st="${BASH_REMATCH[1]}"; fi
        case "$_gm_st" in
          2??) ;;
          *)
            echo "pipeline-vcs: merge-pr: no merge confirmed for MR !$1 (HTTP ${_gm_st:-none})" >&2
            if _vcs_merge_refused "$_gm_st"; then exit 5; fi
            exit 1 ;;
        esac
        # An accepted request is a landing only when the answer says merged.
        if ! printf '%s' "$_gm_raw" | python3 -I -c '
import json, re, sys
try:
    mr = json.loads(re.split(rb"\r?\n\r?\n", sys.stdin.buffer.read(), maxsplit=1)[1])
    sys.exit(0 if str(mr["iid"]) == sys.argv[1] and mr["state"] == "merged" else 1)
except (IndexError, KeyError, TypeError, ValueError):
    sys.exit(1)' "$1"; then
          _vcs_journal_write
          echo "pipeline-vcs: merge-pr: MR !$1 merge unverified; do not repeat the merge" >&2
          exit 6
        fi
        echo "Merged PR #$1"
        return 0
      fi
      # glab defaults to deferred auto-merge while a pipeline runs. The
      # landing lock and snapshot cannot authorize a later server-side write.
      _run glab mr merge "$1" ${_MERGE_SHA:+--sha "$_MERGE_SHA"} ${_MERGE_GUARD:+--auto-merge=false} $RARG
      ;;
    enqueue-pr)
      # (#1466) the native merge queue on GitLab: the MR joins its target branch's
      # merge train and the train merges it; never a direct merge. Reads, in
      # order: the project (no merge trains: exit 3), the MR (merged: say so),
      # the active train cars (on the train: already queued) and the MR's system
      # notes (the newest train-or-push note is a removal from the train: the
      # train dropped it at this head, exit 4, not added again until a push).
      local _eq_n="${1:-}" _eq_proj _eq_out _eq_state _eq_sha _eq_base
      _gl_require_iid enqueue-pr "$_eq_n" || exit 1
      _eq_proj="$(_gl_api_project)"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api projects/$_eq_proj (merge_trains_enabled); glab api projects/$_eq_proj/merge_requests/$_eq_n (state, sha, target branch); glab api --paginate projects/$_eq_proj/merge_trains?scope=active and .../merge_requests/$_eq_n/notes; glab api --method POST projects/$_eq_proj/merge_trains/merge_requests/$_eq_n -f sha=${_MERGE_SHA:-<head>} unless merged, queued or dropped"; return 0; }
      _eq_out="$(glab api "projects/$_eq_proj" | python3 -I -c '
import json, sys
print("on" if json.load(sys.stdin).get("merge_trains_enabled") is True else "off")' 2>/dev/null)" \
        || { echo "pipeline-vcs: enqueue-pr: could not read the project's merge train setting for MR !$_eq_n" >&2; exit 1; }
      [ "$_eq_out" = on ] || { echo "pipeline-vcs: enqueue-pr: the project has no merge trains" >&2; exit 3; }
      _eq_out="$(glab api "projects/$_eq_proj/merge_requests/$_eq_n" | python3 -I -c '
import json, re, sys
d = json.load(sys.stdin)
vals = [d.get("state"), d.get("sha"), d.get("target_branch")]
if not all(isinstance(v, str) and v and "\n" not in v for v in vals) or not re.fullmatch(r"[0-9a-f]{40}", vals[1]):
    sys.exit(1)
print("\n".join(vals))' 2>/dev/null)" \
        || { echo "pipeline-vcs: enqueue-pr: could not read MR !$_eq_n (state, head sha, target branch)" >&2; exit 1; }
      { read -r _eq_state; read -r _eq_sha; read -r _eq_base; } <<< "$_eq_out"
      case "$_eq_state" in
        merged) echo "PR #$_eq_n merged by the merge train"; return 0 ;;
        opened)
          # --sha (#1526): the head the merge gate approved; the train's POST
          # carries it, so GitLab refuses a push after this read too.
          [ -z "$_MERGE_SHA" ] || [ "$_eq_sha" = "$_MERGE_SHA" ] \
            || { echo "pipeline-vcs: enqueue-pr: MR !$_eq_n head moved from $_MERGE_SHA to $_eq_sha; nothing queued" >&2; exit 1; }
          _eq_sha="${_MERGE_SHA:-$_eq_sha}" ;;
        *) echo "pipeline-vcs: enqueue-pr: MR !$_eq_n is $_eq_state" >&2; exit 1 ;;
      esac
      _eq_out="$(glab api --paginate "projects/$_eq_proj/merge_trains?scope=active&per_page=100" | _vcs_paginate_merge | python3 -I -c '
import json, sys
cars = json.load(sys.stdin)
assert isinstance(cars, list) and all(isinstance(c, dict) and "merge_request" in c for c in cars)
on = any(str((c.get("merge_request") or {}).get("iid")) == sys.argv[1] and c.get("target_branch") == sys.argv[2] for c in cars)
print("queued" if on else "no")' "$_eq_n" "$_eq_base" 2>/dev/null)" \
        || { echo "pipeline-vcs: enqueue-pr: could not read the merge train of '$_eq_base' for MR !$_eq_n" >&2; exit 1; }
      [ "$_eq_out" != queued ] || { echo "PR #$_eq_n already queued"; return 0; }
      _eq_out="$(glab api --paginate "projects/$_eq_proj/merge_requests/$_eq_n/notes?per_page=100&order_by=created_at&sort=asc" | _vcs_paginate_merge | python3 -I -c '
import json, re, sys
notes = json.load(sys.stdin)
assert isinstance(notes, list) and all(isinstance(n, dict) and "id" in n for n in notes)
last = ""
for n in notes:
    b = (n.get("body") or "") if n.get("system") else ""
    if re.match(r"added \d+ commits?\b", b) or "merge train" in b:
        last = b
first = last.splitlines()[0] if last else ""
if first.startswith("removed this merge request from the merge train"):
    print(re.sub(r"[^ -~]", "?", first)[:200])' 2>/dev/null)" \
        || { echo "pipeline-vcs: enqueue-pr: could not read the notes of MR !$_eq_n" >&2; exit 1; }
      [ -z "$_eq_out" ] || { echo "pipeline-vcs: enqueue-pr: MR !$_eq_n was dropped from the merge train at its head: $_eq_out" >&2; exit 4; }
      glab api --method POST "projects/$_eq_proj/merge_trains/merge_requests/$_eq_n" -f "sha=$_eq_sha" > /dev/null \
        || { echo "pipeline-vcs: enqueue-pr: GitLab refused to add MR !$_eq_n to the merge train" >&2; exit 1; }
      echo "Queued PR #$_eq_n"
      ;;
    update-branch)
      # update-branch <n> (#289) — GitLab's equivalent of the server-side base
      # update: `glab mr rebase <iid>` rebases the MR onto its target branch.
      # Exit non-zero on failure; caller re-checks pr-mergeable.
      _run glab mr rebase "$1" $RARG
      ;;
    comment-pr)
      local n="$1" body="$2"
      _run glab mr note "$n" --message "$body" $RARG
      ;;
    edit-pr-body)
      # Replace the MR's description (#762). ARGS is `<n> <body>` here: the
      # pre-dispatch block validated the flags, the caps and the placeholders.
      # The body reaches the request through a JSON file, never argv or env.
      local n="${1:-}" _eb_proj _eb_tf
      _gl_require_iid edit-pr-body "$n" || exit 1
      _eb_proj="$(_gl_api_project)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api --method PUT projects/$_eb_proj/merge_requests/$n --input <file with {\"description\": <body>}>"
        return 0
      fi
      _eb_tf="$(mktemp)" && [ -n "$_eb_tf" ] \
        || { echo "pipeline-vcs: edit-pr-body: could not create a temp file; nothing changed" >&2; exit 1; }
      printf '%s' "$2" | python3 -I -c 'import json,sys; sys.stdout.write(json.dumps({"description": sys.stdin.read()}))' > "$_eb_tf" \
        || { rm -f "${_eb_tf:?}"; echo "pipeline-vcs: edit-pr-body: could not build the request body; nothing changed" >&2; exit 1; }
      glab api --method PUT "projects/$_eb_proj/merge_requests/$n" --input "$_eb_tf" \
        --header 'Content-Type: application/json' >/dev/null \
        || { rm -f "${_eb_tf:?}"; echo "pipeline-vcs: edit-pr-body: glab api PUT failed for MR !$n; nothing changed" >&2; exit 1; }
      rm -f "${_eb_tf:?}"
      echo "edited pr=$n body"
      ;;
    upsert-pr-comment)
      _gl_require_iid upsert-pr-comment "${1:-}" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/merge_requests/$1/notes?per_page=100 (newest own note ending in <!-- talos:$2 -->); then glab api --method PUT projects/$(_gl_api_project)/merge_requests/$1/notes/<note> (body from a file), or --method POST projects/$(_gl_api_project)/merge_requests/$1/notes when there is none; no write when the body is unchanged"; return 0; }
      _vcs_shared_upsert_pr_comment "${1:-}" "${2:-}" "${3:-}" _gl_upc_read _gl_upc_write _gl_current_user
      ;;
    attach-files)
      # attach-files <iid> <file>... (#776, #810): the files are ONE commit on the
      # `talos-evidence` branch at pr-<n>/<sha8>/<name> through the repository commits
      # API (glab api sends --input as the body, so the JSON is built in a file). A
      # branch that does not exist is created by `start_branch`, which GitLab refuses
      # for one that does; a path already on the branch is `update`, a new one
      # `create`. The note links each file by its -/raw/ URL on the branch.
      local _af_pr="${1:-}" _af_sha _af_sha8 _af_i=0 _af_f _af_name _af_manifest
      _gl_require_iid attach-files "$_af_pr" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab mr view $_af_pr --output json (head sha); glab api projects/$(_gl_api_project) (default branch, web_url); glab api projects/$(_gl_api_project)/repository/branches/$_TALOS_EVIDENCE_BRANCH; glab api projects/$(_gl_api_project)/repository/tree?path=pr-$_af_pr/<sha8>&ref=$_TALOS_EVIDENCE_BRANCH; one glab api --method POST projects/$(_gl_api_project)/repository/commits --input <json file> (every file at pr-$_af_pr/<sha8>/<name>, create or update, base64; start_branch when the branch is absent); then upsert-pr-comment's calls for <!-- talos:qa-evidence -->"; return 0; }
      _vcs_evidence_bind "$_af_pr"
      _af_sha="$_ATT_HEAD"
      _af_manifest="$(mktemp)" && [ -n "$_af_manifest" ] || { echo "pipeline-vcs: attach-files: could not create a temp file; nothing posted" >&2; exit 1; }
      _talos_on_exit 'rm -f "'"$_af_manifest"'"'
      if [ -z "$_af_sha" ]; then
        # No head to name: the comment says so (#811) instead of posting nothing.
        echo "pipeline-vcs: attach-files: could not resolve head SHA for MR !$_af_pr; no file attached" >&2
        _vcs_shared_attach_miss_all "$_af_manifest" "could not resolve the head SHA of PR #$_af_pr"
        _vcs_shared_attach_post "$_af_pr" "PR #$_af_pr" "$_af_manifest" _gl_upc_read _gl_upc_write _gl_current_user
        return
      fi
      _af_sha8="${_af_sha:0:8}"
      shift
      if _gl_attach_commit "pr-$_af_pr/$_af_sha8" "QA evidence for PR #$_af_pr at $_af_sha8" "$@"; then
        for _af_f in "$@"; do
          _af_name="${_ATT_NAMES[$_af_i]}"
          _af_i=$((_af_i + 1))
          _vcs_shared_attach_md "$_af_name" "$_AF_ROOT/-/raw/$_TALOS_EVIDENCE_BRANCH/pr-$_af_pr/$_af_sha8/$_af_name" >> "$_af_manifest"
        done
      else
        echo "pipeline-vcs: attach-files: could not store the files on $_TALOS_EVIDENCE_BRANCH; listed as not attached" >&2
        _vcs_shared_attach_miss_all "$_af_manifest" "$_AF_WHY"
      fi
      _vcs_shared_attach_post "$_af_pr" "$_af_sha8" "$_af_manifest" _gl_upc_read _gl_upc_write _gl_current_user
      ;;
    attach-design)
      # attach-design <issue> <file>... (#1659): as attach-files, with the files at
      # issue-<n>/design/<name> and ONE `talos:design` note on the ISSUE.
      local _ad_n="${1:-}" _ad_i=0 _ad_f _ad_name _ad_manifest
      _gl_require_iid attach-design "$_ad_n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api projects/$(_gl_api_project) (default branch, web_url); glab api projects/$(_gl_api_project)/repository/branches/$_TALOS_EVIDENCE_BRANCH; glab api projects/$(_gl_api_project)/repository/tree?path=issue-$_ad_n/$_ATT_SUB&ref=$_TALOS_EVIDENCE_BRANCH; one glab api --method POST projects/$(_gl_api_project)/repository/commits --input <json file> (every file at issue-$_ad_n/$_ATT_SUB/<name>, create or update, base64; start_branch when the branch is absent); then glab api --paginate projects/$(_gl_api_project)/issues/$_ad_n/notes (newest own note ending in <!-- talos:design -->), and PUT .../issues/$_ad_n/notes/<note> or POST .../issues/$_ad_n/notes"; return 0; }
      _ad_manifest="$(mktemp)" && [ -n "$_ad_manifest" ] || { echo "pipeline-vcs: attach-design: could not create a temp file; nothing posted" >&2; exit 1; }
      _talos_on_exit 'rm -f "'"$_ad_manifest"'"'
      shift
      _ATT_HEADING="Design for #$_ad_n" _ATT_MARKER=design _GL_UPC_KIND=issues
      if [ -n "$_ATT_MERGED" ]; then  # --merged (#1661): no file, only the comment
        _AF_ROOT=""
      elif _gl_attach_commit "issue-$_ad_n/$_ATT_SUB" "Design for #$_ad_n" "$@"; then
        for _ad_f in "$@"; do
          _ad_name="${_ATT_NAMES[$_ad_i]}"
          _ad_i=$((_ad_i + 1))
          _vcs_shared_attach_md "$_ad_name" "$_AF_ROOT/-/raw/$_TALOS_EVIDENCE_BRANCH/issue-$_ad_n/$_ATT_SUB/$_ad_name" >> "$_ad_manifest"
        done
      else
        echo "pipeline-vcs: attach-design: could not store the files on $_TALOS_EVIDENCE_BRANCH; listed as not attached" >&2
        _vcs_shared_attach_miss_all "$_ad_manifest" "$_AF_WHY"
      fi
      _ATT_URL_FALLBACK="${_AF_ROOT:+$_AF_ROOT/-/issues/$_ad_n}"
      _vcs_shared_attach_post "$_ad_n" "" "$_ad_manifest" _gl_upc_read _gl_upc_write _gl_current_user
      ;;
    evidence-prune)
      # evidence-prune [--merged] [--older-than <days>] [--list] (#817): the pr-<n>/
      # folders of merged or closed (or old) MRs leave the evidence branch in ONE
      # repository/commits call with a `delete` action per file.
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api projects/$(_gl_api_project)/repository/branches/$_TALOS_EVIDENCE_BRANCH; glab api --paginate projects/$(_gl_api_project)/repository/tree?ref=$_TALOS_EVIDENCE_BRANCH&recursive=true&per_page=100; per pr-<n> folder glab api projects/$(_gl_api_project)/merge_requests/<n> (state) and, with --older-than, glab api projects/$(_gl_api_project)/repository/commits?ref_name=$_TALOS_EVIDENCE_BRANCH&path=pr-<n>&per_page=1; then one glab api --method POST projects/$(_gl_api_project)/repository/commits --input <json file> (a delete action per file); no write with --list"; return 0; }
      _EP_PROJ="$(_gl_api_project)"
      _EP_STAGE="$(mktemp)" && [ -n "$_EP_STAGE" ] || { echo "pipeline-vcs: evidence-prune: could not create a temp file" >&2; exit 1; }
      _talos_on_exit 'rm -f "'"$_EP_STAGE"'"'
      _vcs_shared_evidence_prune gitlab _gl_ev_list _gl_ev_state _gl_ev_newest _gl_ev_remove || exit 1
      ;;
    mark-needs-owner)
      _gl_require_iid mark-needs-owner "${1:-}" || exit 1
      if [ -n "$_TALOS_NEEDS_OWNER_WI" ]; then
        [ "$DRY_RUN" = "true" ] && { echo "[dry-run] --work-item: glab api --paginate projects/$(_gl_api_project)/issues/$1/notes?per_page=100 (read-comments); unless the newest trusted marker note already has this body and is unanswered: glab issue note $1 --message <body>; glab issue update $1 --label $_TALOS_NEEDS_OWNER_LABEL"; return 0; }
        _vcs_shared_mark_needs_owner "${1:-}" "${2-}" _gl_no_post_issue_comment _gl_no_issue_label_add _gl_current_user
        return
      fi
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/merge_requests/$1/notes?per_page=100 (read-comments); unless the newest trusted marker note already has this body and is unanswered: glab mr note $1 --message <body>; glab mr update $1 --label $_TALOS_NEEDS_OWNER_LABEL"; return 0; }
      _vcs_shared_mark_needs_owner "${1:-}" "${2-}" _gl_no_post_comment _gl_no_label_add _gl_current_user
      ;;
    list-needs-owner)
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/merge_requests?state=opened&labels=$_TALOS_NEEDS_OWNER_LABEL_URL&per_page=100; read-comments per MR"
        case " $* " in
          *" --clear-answered "*) echo "[dry-run] for each answered MR: glab mr update <n> --unlabel $_TALOS_NEEDS_OWNER_LABEL" ;;
        esac
        return 0
      fi
      _vcs_shared_list_needs_owner _gl_no_items _gl_no_label_remove _gl_current_user "$@"
      ;;
    pr-mergeable)
      # glab mr view drops merge_status. For drafts the remaining detailed
      # status only describes readiness, not whether the branches conflict.
      local n="$1" _pm_json _pm_status _pm_path
      _vcs_require_pr_id "$VERB" "$n"
      _pm_path="projects/$(_gl_api_project)/merge_requests/$n"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api $_pm_path  # .merge_status"
        return 0
      fi
      _pm_json="$(glab api "$_pm_path" 2>/dev/null)" || _pm_json=""
      _pm_status="$(printf '%s' "$_pm_json" | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    d = {}
print('conflict' if d.get('has_conflicts') is True or d.get('detailed_merge_status') == 'conflict'
      else d.get('merge_status') or d.get('detailed_merge_status') or '')
" 2>/dev/null)"
      case "$_pm_status" in
        can_be_merged|mergeable)     echo MERGEABLE;   exit 0 ;;
        cannot_be_merged|conflict)   echo CONFLICTING; exit 1 ;;
        *)
          echo "pipeline-vcs: pr-mergeable: gitlab merge_status '$_pm_status' not conclusive — reporting UNKNOWN" >&2
          echo UNKNOWN
          exit 2
          ;;
      esac
      ;;
    pr-files)
      # pr-files <iid> (#303) -- same contract as github: one changed path
      # per line; a failed or empty fetch exits 1 with no stdout.
      local n="${1:-}"
      _gl_require_iid pr-files "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api --paginate projects/$(_gl_api_project)/merge_requests/$n/diffs?per_page=100"
        return 0
      fi
      _gl_pr_files "$n" || { echo "pipeline-vcs: pr-files: could not fetch the changed files of MR !$n" >&2; exit 1; }
      ;;
    check-pr-body)
      # (#831) The MR description, checked by the shared checker; a failed fetch fails closed.
      local n="${1:-}" _glcb_body
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab mr view $n --output json $RARG | .description | check for the positive-control list and the AC to test map"
        return 0
      fi
      _glcb_body="$(glab mr view "$n" --output json $RARG 2>/dev/null | python3 -I -c "
import json, sys
sys.stdout.write(json.load(sys.stdin).get('description') or '')
" 2>/dev/null)" || { echo "pipeline-vcs: check-pr-body: could not fetch the description of MR !$n -- failing closed" >&2; exit 1; }
      printf '%s' "$_glcb_body" | _vcs_shared_check_pr_body
      ;;
    check-pr-files)
      # Forbidden-files merge gate (#303): pr-files output through the same
      # shared matcher github uses. Fails closed on any fetch failure.
      local n="${1:-}"
      _gl_require_iid check-pr-files "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] pr-files $n | match against forbidden patterns"
        return 0
      fi
      local _glcpf_paths
      _glcpf_paths="$(_gl_pr_files "$n")" || {
        echo "pipeline-vcs: check-pr-files: could not fetch the changed files of MR !$n -- failing closed, do not merge" >&2
        exit 1; }
      printf '%s\n' "$_glcpf_paths" | CONFIGURED="$(cfg merge.forbidden_files)" REPLACE="$(cfg merge.forbidden_files_replace)" ALLOW="$(cfg merge.forbidden_files_allow)" _vcs_shared_check_pr_files
      ;;
    check-closing-keyword)
      # check-closing-keyword <iid|branch> <issue_N> (#303) -- github
      # semantics via _vcs_shared_check_closing_keyword: exit 1 when the MR
      # description closes #N while another opened MR references N. A
      # fetch failure fails open with the talos:closing-keyword-unverified
      # marker (fixed-literal reason), exactly as on github.
      local pr_ref="${1:-}" issue_n="${2:-}"
      [ -z "$pr_ref" ]  && { echo "pipeline-vcs: check-closing-keyword: missing MR ref"       >&2; exit 1; }
      [ -z "$issue_n" ] && { echo "pipeline-vcs: check-closing-keyword: missing issue number" >&2; exit 1; }
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] check-closing-keyword $pr_ref $issue_n: glab mr view (description), then glab api --paginate projects/$(_gl_api_project)/merge_requests?state=opened&per_page=100"
        return 0
      fi
      # The bare project path scopes the reference forms, never a URL.
      local _glck_repo _glck_json _glck_number _glck_body
      _glck_repo="$(_gl_repo_path)"
      if [ -z "$_glck_repo" ]; then
        echo "talos:closing-keyword-unverified pr=$pr_ref issue=$issue_n reason=repo-unresolved"
        return 0
      fi
      _glck_json="$(glab mr view "$pr_ref" --output json $RARG 2>/dev/null)"
      _glck_number="$(printf '%s' "$_glck_json" | python3 -I -c "import json,sys; print(json.load(sys.stdin).get('iid',''))" 2>/dev/null)"
      if [ -z "$_glck_number" ]; then
        echo "pipeline-vcs: check-closing-keyword: could not fetch MR '$pr_ref' — skipping check" >&2
        echo "talos:closing-keyword-unverified pr=$pr_ref issue=$issue_n reason=pr-fetch-failed"
        return 0
      fi
      _glck_body="$(printf '%s' "$_glck_json" | python3 -I -c "import json,sys; print(json.load(sys.stdin).get('description') or '')")"
      # Opened MRs only, every page (#319: `glab mr list` stopped at 100).
      # Non-zero on failure.
      _gl_fetch_closing_siblings() {
        local _out
        _out="$(_gl_records "projects/$(_gl_api_project)/merge_requests?state=opened&per_page=100")" || return 1
        printf '%s' "$_out" | _gl_mrs_to_prs
      }
      printf '%s' "$_glck_body" | REPO="$_glck_repo" \
        _vcs_shared_check_closing_keyword "$issue_n" "$_glck_number" "$pr_ref" _gl_fetch_closing_siblings gitlab "$(_gl_repo_host)"
      exit $?
      ;;
    pr-closes-issue)
      # pr-closes-issue <iid> <issue> (#822): as on github, from the MR
      # description. Fail closed: an unreadable MR is exit 2.
      local _pc_n="${1:-}" _pc_issue="${2:-}" _pc_repo _pc_raw _pc_body
      if ! _vcs_pr_id_numeric "$_pc_n" || ! _vcs_pr_id_numeric "$_pc_issue"; then
        echo "pipeline-vcs: pr-closes-issue: MR and issue ids must be numeric (got '$_pc_n' '$_pc_issue') -- unverified" >&2
        exit 2
      fi
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] pr-closes-issue $_pc_n $_pc_issue: glab mr view $_pc_n --output json (description, closing keyword)"; return 0; }
      _pc_repo="$(_gl_repo_path)"
      if [ -z "$_pc_repo" ]; then
        echo "pipeline-vcs: pr-closes-issue: project path unresolved -- unverified" >&2
        exit 2
      fi
      if ! { _pc_raw="$(glab mr view "$_pc_n" --output json $RARG 2>/dev/null)" && [ -n "$_pc_raw" ] \
          && _pc_body="$(printf '%s' "$_pc_raw" | _vcs_shared_json_text_field description)"; }; then
        _vcs_pr_closes_unreadable "$_pc_n"
        exit 2
      fi
      printf '%s' "$_pc_body" | REPO="$_pc_repo" _vcs_shared_pr_closes_issue "$_pc_issue" gitlab "$(_gl_repo_host)"
      exit $?
      ;;
    check-epic-acceptance)
      # check-epic-acceptance <N> (#303): the issue description through the
      # shared unticked-box scan. A failed fetch, or a response without a
      # description field, exits 1 so the epic sweep never closes the epic.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: check-epic-acceptance: missing issue number" >&2; exit 1; }
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab issue view $n --output json $RARG | .description | scan for unticked '- [ ]' checklist lines"
        return 0
      fi
      local _glcea_json _glcea_body
      _glcea_json="$(glab issue view "$n" --output json $RARG)" || exit 1
      _glcea_body="$(printf '%s' "$_glcea_json" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
if not isinstance(d, dict) or "description" not in d:
    sys.exit(1)
print(d["description"] or "")
' 2>/dev/null)" || {
        echo "pipeline-vcs: check-epic-acceptance: could not read the description of issue #$n -- not closing" >&2
        exit 1; }
      printf '%s' "$_glcea_body" | _epic_acceptance_scan
      ;;
    rerun-ci)
      # rerun-ci <iid> (#303): retry the failed/canceled jobs of the MR's
      # head pipeline -- GET /projects/:id/merge_requests/:iid (.head_pipeline)
      # then POST /projects/:id/pipelines/:pipeline_id/retry. Any failure,
      # including an MR with no pipeline, exits 1.
      local n="${1:-}"
      _gl_require_iid rerun-ci "$n" || exit 1
      local _glrc_proj
      _glrc_proj="$(_gl_api_project)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api --method POST projects/$_glrc_proj/pipelines/<head pipeline of MR !$n>/retry"
        return 0
      fi
      local _glrc_pid
      _glrc_pid="$(glab api "projects/$_glrc_proj/merge_requests/$n" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
p = d.get("head_pipeline") or d.get("pipeline") or {}
print(p.get("id") or "")
' 2>/dev/null)"
      case "$_glrc_pid" in
        ''|*[!0-9]*) echo "pipeline-vcs: rerun-ci: could not resolve a head pipeline for MR !$n" >&2; exit 1 ;;
      esac
      glab api --method POST "projects/$_glrc_proj/pipelines/$_glrc_pid/retry" >/dev/null || {
        echo "pipeline-vcs: rerun-ci: retry of pipeline $_glrc_pid failed" >&2; exit 1; }
      echo "rerun-ci: retried pipeline $_glrc_pid for MR !$n"
      ;;
    pr-checks-required)
      # pr-checks-required <iid> (#737): this verb gates a CI-wait loop that
      # trusts exit 0 as "every required check passed", so any read or parse
      # failure exits 1, never 0 or 2. The MR read is rerun-ci's, and its
      # head_pipeline is the pipeline judged. GitLab statuses: success passes;
      # failed, canceled, canceling and anything unknown fail; created,
      # waiting_for_resource, preparing, pending, running, scheduled, manual
      # and skipped are pending (a skipped or manual pipeline is never a pass).
      # A head pipeline whose sha is not the MR's is for an older commit:
      # pending. With merge.required_checks empty the pipeline's own status
      # stands in, like azure's blocking policies (#686); with names, each is
      # matched exactly against the pipeline's jobs (every page), and of several
      # jobs sharing a name (a retry) the highest id decides. No head pipeline
      # is pending (exit 2). The exit contract and summary lines are github's,
      # via _eval_required_checks.
      local n="${1:-}" _required _glpc_proj _glpc_mr _glpc_head _glpc_pid _glpc_state _glpc_sha
      local _glpc_jobs _glpc_norm _rc=0
      _gl_require_iid pr-checks-required "$n" || exit 1
      _required="$(cfg merge.required_checks)"
      _glpc_proj="$(_gl_api_project)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api projects/$_glpc_proj/merge_requests/$n; glab api --paginate projects/$_glpc_proj/pipelines/<head pipeline of MR !$n>/jobs; evaluate against merge.required_checks, or the head pipeline's status when it is empty"
        return 0
      fi
      _glpc_mr="$(glab api "projects/$_glpc_proj/merge_requests/$n")" || {
        echo "pipeline-vcs: pr-checks-required: could not read MR !$n" >&2; exit 1; }
      _glpc_head="$(printf '%s' "$_glpc_mr" | python3 -I -c "$_GL_CHECKS_PY" mr 2>/dev/null)" || {
        echo "pipeline-vcs: pr-checks-required: could not parse MR !$n" >&2; exit 1; }
      _glpc_pid="$(printf '%s' "$_glpc_head" | cut -f1)"
      _glpc_state="$(printf '%s' "$_glpc_head" | cut -f2)"
      _glpc_sha="$(printf '%s' "$_glpc_head" | cut -f3)"   # empty: no proof of absence
      if [ "$_glpc_pid" = "none" ]; then
        echo "pr-checks-required: pending or missing: no head pipeline on MR !$n" >&2
        _vcs_say_missing "$_glpc_sha" "$(_vcs_absent_checks "$_required" </dev/null)"
        exit 2
      fi
      if [ "$_glpc_state" = "stale" ]; then
        echo "pr-checks-required: pending or missing: head pipeline $_glpc_pid is not for the head commit of MR !$n" >&2
        exit 2
      fi
      if [ -z "$_required" ]; then
        printf 'pipeline %s\t%s\n' "$_glpc_pid" "$_glpc_state" | _eval_required_checks "pipeline $_glpc_pid"
        return
      fi
      _glpc_jobs="$(glab api --paginate "projects/$_glpc_proj/pipelines/$_glpc_pid/jobs?per_page=100")" || {
        echo "pipeline-vcs: pr-checks-required: could not read the jobs of pipeline $_glpc_pid" >&2; exit 1; }
      _glpc_norm="$(printf '%s' "$_glpc_jobs" | python3 -I -c "$_GL_CHECKS_PY" jobs "$_required" 2>/dev/null)" || {
        echo "pipeline-vcs: pr-checks-required: could not parse the jobs of pipeline $_glpc_pid" >&2; exit 1; }
      printf '%s\n' "$_glpc_norm" | _eval_required_checks "$_required" || _rc=$?
      # A pipeline still going may yet add a job; a finished one cannot (#1689).
      [ "$_rc" -ne 2 ] || _vcs_say_missing "$_glpc_sha" "$(printf '%s\n' "$_glpc_norm" | _vcs_absent_checks "$_required")"
      return "$_rc"
      ;;
    ref-checks-required)
      # ref-checks-required <sha|branch> (#928): repository/commits/<ref> resolves
      # the sha, then the newest pipeline of that sha (none: every check is
      # missing, exit 2) and its jobs, every page, judged as pr-checks-required
      # judges them (exact names, the highest id decides, the same status map).
      # Any failed or unparseable read exits 3 (_vcs_ref_fail), never a pass.
      local _grk_ref="${1:-}" _grk_required _grk_proj _grk_raw _grk_sha _grk_pid _grk_tbl=""
      _vcs_ref_valid "$_grk_ref" || _vcs_ref_fail "not a sha or a valid branch name"
      _grk_required="$(cfg merge.required_checks)"
      _grk_proj="$(_gl_api_project)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] glab api projects/$_grk_proj/repository/commits/<ref>; glab api projects/$_grk_proj/pipelines?sha=<sha>&order_by=id&sort=desc&per_page=1; glab api --paginate projects/$_grk_proj/pipelines/<id>/jobs; evaluate against merge.required_checks"
        return 0
      fi
      _grk_raw="$(glab api "projects/$_grk_proj/repository/commits/$(_gh_urlenc "$_grk_ref")")" || _vcs_ref_fail "could not resolve $_grk_ref"
      _grk_sha="$(printf '%s' "$_grk_raw" | _gh_field id 2>/dev/null)" || _vcs_ref_fail "could not parse the commit of $_grk_ref"
      _vcs_ref_is_sha "$_grk_sha" || _vcs_ref_fail "could not parse the commit of $_grk_ref (no sha)"
      _grk_raw="$(glab api "projects/$_grk_proj/pipelines?sha=$_grk_sha&order_by=id&sort=desc&per_page=1")" || _vcs_ref_fail "could not read the pipelines of $_grk_sha"
      _grk_pid="$(printf '%s' "$_grk_raw" | python3 -I -c "$_GL_CHECKS_PY" pipelines 2>/dev/null)" || _vcs_ref_fail "could not parse the pipelines of $_grk_sha"
      if [ "$_grk_pid" != none ]; then
        _grk_raw="$(glab api --paginate "projects/$_grk_proj/pipelines/$_grk_pid/jobs?per_page=100")" || _vcs_ref_fail "could not read the jobs of pipeline $_grk_pid"
        _grk_tbl="$(printf '%s' "$_grk_raw" | python3 -I -c "$_GL_CHECKS_PY" ref "$_grk_required" 2>/dev/null)" || _vcs_ref_fail "could not parse the jobs of pipeline $_grk_pid"
      fi
      _vcs_ref_checks_judge "$_grk_required" "$_grk_tbl"
      ;;
    *) echo "pipeline-vcs: unknown verb: $verb" >&2; exit 1 ;;
  esac
}

# ─────────────────────────────────────────────────────────────────────────────
# AZURE DEVOPS ADAPTER  (best-effort)
#   Prerequisites:
#     az extension add --name azure-devops
#     az devops configure --defaults organization=<org_url> project=<project>
#   Or set vcs.azure.org_url + vcs.azure.project in talos.pipeline.json
# ─────────────────────────────────────────────────────────────────────────────
# The ADO project name as `az` takes it: vcs.azure.project, else the `az devops
# configure` default with only its ends trimmed (a name may hold spaces, #1633).
# Returns non-zero when neither is set.
_azure_project() {
  local p="$AZURE_PROJECT"
  [ -n "$p" ] || p="$(az devops configure --list 2>/dev/null \
    | sed -n '/^project[[:space:]]*=/{s/^[^=]*=[[:space:]]*//;s/[[:space:]]*$//;p;}')"
  [ -n "$p" ] && printf '%s\n' "$p"
}

# The same name percent-encoded, for a URL path segment only.
_azure_project_path() {
  local p
  p="$(_azure_project)" && _gh_urlenc "$p"
}

# Post a comment to an Azure DevOps work item. `az boards work-item comment add`
# does not exist in the azure-devops extension, so use the REST comments endpoint
# via `az rest` (needs an absolute org URL + project name). Prints nothing on
# stdout unless called with a third argument `--print-url`; then, after a
# successful post, it prints the work item's web URL (built from the org,
# project and id, not parsed from the response) for record-attempt's log line.
_azure_post_comment() {
  local n="$1" body="$2"
  # Work-item comments render HTML (unlike PR threads) — convert markdown bodies.
  body="$(_md_to_html "$body")" \
    || { echo "pipeline-vcs: azure comment: could not convert the body to HTML; nothing posted" >&2; return 1; }
  local base_org="$AZURE_ORG" proj
  [ -z "$base_org" ] && base_org="$(az devops configure --list 2>/dev/null | awk -F'= *' '/^organization/{print $2}' | tr -d '[:space:]')"
  proj="$(_azure_project_path)"
  if [ -z "$base_org" ] || [ -z "$proj" ]; then
    echo "pipeline-vcs: azure comment needs an org URL + project — set vcs.azure.org_url and vcs.azure.project" >&2
    return 1
  fi
  base_org="${base_org%/}"
  local url="$base_org/$proj/_apis/wit/workItems/$n/comments?api-version=7.1-preview.3"
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] az rest --method post --url $url --body {\"text\":$body}"
    return 0
  fi
  local tmp; tmp="$(mktemp)"
  python3 -I -c 'import json,sys; open(sys.argv[1],"w").write(json.dumps({"text": sys.argv[2]}))' "$tmp" "$body" \
    || { rm -f "$tmp"; echo "pipeline-vcs: azure comment: could not build the request body; nothing posted" >&2; return 1; }
  # The created comment (its id) is kept for post-design's read-back (#1658).
  _AZ_POSTED="$(az rest --method post --url "$url" \
    --resource "499b84ac-1321-427f-aa17-267ca6975798" \
    --headers "Content-Type=application/json" --body "@$tmp")"
  local rc=$?
  rm -f "$tmp"
  [ "$rc" -eq 0 ] && [ "${3:-}" = "--print-url" ] && echo "$base_org/$proj/_workitems/edit/$n"
  return $rc
}

# Echo the ADO organization URL without a trailing "/": vcs.azure.org_url,
# else `az devops configure`'s default. Returns non-zero when neither is set.
_azure_org() {
  local base_org="$AZURE_ORG"
  [ -z "$base_org" ] && base_org="$(az devops configure --list 2>/dev/null | awk -F'= *' '/^organization/{print $2}' | tr -d '[:space:]')"
  [ -z "$base_org" ] && return 1
  echo "${base_org%/}"
}

# Echo the ADO Git REST base URL ({org}/{project}/_apis/git/repositories/{repo}).
# Returns non-zero if org/project/repo can't be resolved. Used by the PR verbs
# that az has no command for (labels, comment threads) — reached via `az rest`.
_azure_git_base() {
  local base_org proj repo="$AZURE_REPO" LC_ALL=C
  [ -n "$repo" ] || return 1
  base_org="$(_azure_org)" || return 1
  proj="$(_azure_project_path)" || return 1
  if [[ "$repo" = *[!a-zA-Z0-9._~-]* ]]; then
    repo="$(_gh_urlenc "$repo")" || return 1
  fi
  echo "$base_org/$proj/_apis/git/repositories/$repo"
}
ADO_RESOURCE="499b84ac-1321-427f-aa17-267ca6975798"  # Azure DevOps AAD app id (az rest --resource)

# attach-files on azure (#776, #810): the evidence is one commit on the
# `talos-evidence` branch through the Git REST API. `az rest` reads a --body file as
# text and would damage a video, so curl sends the calls with an Azure DevOps access
# token; the token travels in a curl config on stdin, never on argv, and a body is
# staged in a file (a video is far over the argv limit).
_AZ_TOK="" _AZ_GB="" _AZ_STAGE="" _AZ_ST="" _AZ_RESP="" _AZ_WHY="" _AZ_OID=""

# _az_ev_req <method> <url> [<body-file>] -- one call. Sets _AZ_ST (the HTTP status,
# empty when curl got no response) and _AZ_RESP (the body); returns 0 on a 2xx.
_az_ev_req() {
  local _r _cfg
  case "$2$_AZ_TOK" in *[[:cntrl:]]*|*'"'*) _AZ_ST=""; _AZ_RESP=""; return 5 ;; esac
  _cfg="url = \"${2//\\/\\\\}\"
header = \"Authorization: Bearer $_AZ_TOK\""
  if [ -n "${3:-}" ]; then
    _r="$(printf '%s\n' "$_cfg" | curl -q -g -sS -w '\n%{http_code}' -X "$1" -K - \
      -H 'Content-Type: application/json' --data-binary "@$3")" || _r=""
  else
    _r="$(printf '%s\n' "$_cfg" | curl -sS -w '\n%{http_code}' -X "$1" -K -)" || _r=""
  fi
  _AZ_ST="${_r##*$'\n'}"
  _AZ_RESP="${_r%$'\n'*}"
  case "$_AZ_ST" in [0-9][0-9][0-9]) ;; *) _AZ_ST=""; _AZ_RESP="" ;; esac
  case "$_AZ_ST" in 2??) return 0 ;; *) return 1 ;; esac
}

# _az_ev_refused -- after a refused _az_ev_req: _AZ_WHY is the provider's message.
_az_ev_refused() {
  _AZ_WHY=""
  [ -z "$_AZ_RESP" ] || _AZ_WHY="$(printf '%s' "$_AZ_RESP" | _gh_field message 2>/dev/null)" || _AZ_WHY=""
}

# _az_ev_head <branch> -- sets _AZ_OID to the head of that branch, empty when it does
# not exist. The refs filter is a prefix match, so the name is compared exactly.
# Returns 1 with _AZ_ST and _AZ_WHY set when the read is refused.
_az_ev_head() {
  _AZ_OID=""
  _az_ev_req GET "$_AZ_GB/refs?filter=heads/$(_gh_urlenc "$1" /)&api-version=7.1" || { _az_ev_refused; return 1; }
  _AZ_OID="$(printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
for r in json.load(sys.stdin).get("value") or []:
    if r.get("name") == "refs/heads/" + sys.argv[1]:
        print(r.get("objectId") or "")
        break' "$1" 2>/dev/null)" || _AZ_OID=""
}

# _az_ev_store <git-base> <dir> <commit message> <file>... -- commits the files
# (_ATT_NAMES, in order) to the evidence branch at <dir>/<name> (pr-<pr>/<sha8>, or
# issue-<n>/design, #1659) in ONE push, creating the
# branch from the default branch's head when it is absent. A path already on the
# branch (a retried round at the same head) goes in as `edit`, a new one as `add`.
# _AZ_STAGE is a scratch file. Returns 1 with _AZ_ST (empty for a failure that is
# not an HTTP answer) and _AZ_WHY set when a step is refused.
_az_ev_store() {
  local _es_dir="$2" _es_msg="$3" _es_def _es_bad _es_ex _es_i=0 _es_pairs=() _es_f
  _AZ_GB="$1"
  shift 3
  _AZ_ST=""
  _az_ev_head "$_TALOS_EVIDENCE_BRANCH" || return 1
  if [ -z "$_AZ_OID" ]; then
    _az_ev_req GET "$_AZ_GB?api-version=7.1" || { _az_ev_refused; return 1; }
    _es_def="$(printf '%s' "$_AZ_RESP" | _gh_field defaultBranch 2>/dev/null)"
    _es_def="${_es_def#refs/heads/}"
    [ -n "$_es_def" ] || { _AZ_WHY="could not read the repository's default branch"; return 1; }
    _az_ev_head "$_es_def" || return 1
    [ -n "$_AZ_OID" ] || { _AZ_WHY="could not read the head of the default branch '$_es_def' to create $_TALOS_EVIDENCE_BRANCH"; return 1; }
    python3 -I -c '
import json, sys
out, branch, oid = sys.argv[1:4]
open(out, "w").write(json.dumps([{"name": "refs/heads/" + branch, "oldObjectId": "0" * 40, "newObjectId": oid}]))
' "$_AZ_STAGE" "$_TALOS_EVIDENCE_BRANCH" "$_AZ_OID" || { _AZ_WHY="could not stage the branch creation"; return 1; }
    _az_ev_req POST "$_AZ_GB/refs?api-version=7.1" "$_AZ_STAGE" || { _az_ev_refused; return 1; }
    # A 200 can still carry a refused update.
    _es_bad="$(printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
v = (json.load(sys.stdin).get("value") or [{}])[0]
if v.get("success") is False:
    print("x" + str(v.get("customMessage") or ""))' 2>/dev/null)"
    if [ -n "$_es_bad" ]; then
      _AZ_ST=""
      _AZ_WHY="${_es_bad#x}"
      [ -n "$_AZ_WHY" ] || _AZ_WHY="could not create the $_TALOS_EVIDENCE_BRANCH branch"
      return 1
    fi
  fi
  _es_ex=""
  _az_ev_req GET "$_AZ_GB/items?scopePath=/$_es_dir&recursionLevel=OneLevel&versionDescriptor.version=$_TALOS_EVIDENCE_BRANCH&versionDescriptor.versionType=branch&api-version=7.1" \
    && _es_ex="$(printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
print("\n".join(i.get("path") or "" for i in json.load(sys.stdin).get("value") or []))' 2>/dev/null)" || _es_ex=""
  for _es_f in "$@"; do
    _es_pairs+=("/$_es_dir/${_ATT_NAMES[$_es_i]}" "$_es_f")
    _es_i=$((_es_i + 1))
  done
  python3 -I -c '
import base64, json, sys
out, branch, old, msg, existing = sys.argv[1:6]
have = set(existing.split("\n"))
rest = sys.argv[6:]
changes = [{"changeType": "edit" if path in have else "add", "item": {"path": path},
            "newContent": {"content": base64.b64encode(open(f, "rb").read()).decode("ascii"), "contentType": "base64encoded"}}
           for path, f in zip(rest[::2], rest[1::2])]
open(out, "w").write(json.dumps({"refUpdates": [{"name": "refs/heads/" + branch, "oldObjectId": old}],
                                 "commits": [{"comment": msg, "changes": changes}]}))
' "$_AZ_STAGE" "$_TALOS_EVIDENCE_BRANCH" "$_AZ_OID" "$_es_msg" "$_es_ex" "${_es_pairs[@]}" \
    || { _AZ_WHY="could not read the files"; return 1; }
  _vcs_evidence_fence upload || { rm -f "${_AZ_STAGE:?}"; exit 1; }
  _az_ev_req POST "$_AZ_GB/pushes?api-version=7.1" "$_AZ_STAGE" || { _az_ev_refused; return 1; }
}

# evidence-prune on azure (#817): the callbacks of _vcs_shared_evidence_prune, over
# the same curl calls as _az_ev_store (_AZ_GB and _AZ_TOK set by the verb's arm).
_EP_OID=""

# _az_ev_fail -- a refused _az_ev_req becomes the shared refusal (_EP_ST, _EP_MSG).
_az_ev_fail() {
  _az_ev_refused
  _EP_ST="$_AZ_ST"
  _EP_MSG="$_AZ_WHY"
  return 1
}

_az_ev_list() {
  _az_ev_head "$_TALOS_EVIDENCE_BRANCH" || { _EP_ST="$_AZ_ST"; _EP_MSG="$_AZ_WHY"; return 1; }
  [ -n "$_AZ_OID" ] || return 3
  _EP_OID="$_AZ_OID"
  _az_ev_req GET "$_AZ_GB/items?scopePath=/&recursionLevel=Full&versionDescriptor.version=$_TALOS_EVIDENCE_BRANCH&versionDescriptor.versionType=branch&api-version=7.1" || { _az_ev_fail; return 1; }
  printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
items = json.load(sys.stdin).get("value") or []
open(sys.argv[1], "w").write("".join(i["path"].lstrip("/") + "\n" for i in items
                                     if not i.get("isFolder") and i.get("gitObjectType") != "tree" and i.get("path")))' "$1" \
    || { _EP_ST="$_AZ_ST"; _EP_MSG="the item listing is unreadable"; return 1; }
}

_az_ev_state() {
  _az_ev_req GET "$_AZ_GB/pullRequests/$1?api-version=7.1" || return 1
  printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
print({"completed": "merged", "abandoned": "closed", "active": "open"}.get(json.load(sys.stdin).get("status"), ""))'
}

_az_ev_newest() {
  _az_ev_req GET "$_AZ_GB/commits?searchCriteria.itemVersion.version=$_TALOS_EVIDENCE_BRANCH&searchCriteria.itemVersion.versionType=branch&searchCriteria.itemPath=/pr-$1"'&searchCriteria.$top=1&api-version=7.1' || return 1
  printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
c = (json.load(sys.stdin).get("value") or [{}])[0]
print((c.get("committer") or c.get("author") or {}).get("date") or "")'
}

_az_ev_remove() {
  python3 -I -c '
import json, sys
out, branch, old, paths = sys.argv[1:5]
changes = [{"changeType": "delete", "item": {"path": "/" + p}} for p in open(paths).read().split("\n") if p]
open(out, "w").write(json.dumps({"refUpdates": [{"name": "refs/heads/" + branch, "oldObjectId": old}],
                                 "commits": [{"comment": "Prune QA evidence of finished PRs", "changes": changes}]}))
' "$_AZ_STAGE" "$_TALOS_EVIDENCE_BRANCH" "$_EP_OID" "$1" || { _EP_ST=""; _EP_MSG="could not stage the push"; return 1; }
  _az_ev_req POST "$_AZ_GB/pushes?api-version=7.1" "$_AZ_STAGE" || { _az_ev_fail; return 1; }
}

# Convert a markdown string to HTML for Azure DevOps HTML-rendered fields.
# ADO work-item Description and work-item comments render HTML, NOT markdown, so
# GitHub-flavored markdown bodies (e.g. planner-generated sub-issues) would
# otherwise show raw '#', '**', '- [ ]' text. PR comment threads DO render
# markdown, so this is applied only to work-item Description + comments, never PR
# threads. Passes the body through unchanged when it already looks like HTML.
# Prefers pandoc, then the python `markdown` lib, then a self-contained fallback
# (python3 is already a hard dependency of this adapter). A single newline in a
# paragraph stays a <br> on all three (GitHub renders it so, and Talos's spec
# fields are line-oriented); _az_comments_html_to_md turns it back into a newline.
# All three render the same HTML for the same body: pandoc emits no heading ids
# and no <input> task boxes, and a task box at the start of a list item becomes
# ☐ (unticked) or ☑ (ticked) on every path, whichever converter the host has.
_md_to_html() {
  local md="$1"
  [ -z "$md" ] && { printf ''; return 0; }
  # Already HTML? (first non-space char is '<') — pass through untouched.
  case "$(printf '%s' "$md" | sed -e 's/^[[:space:]]*//')" in
    '<'*) printf '%s' "$md"; return 0 ;;
  esac
  python3 -I - "$md" <<'PYEOF'
import sys, html, re, shutil, subprocess
src = sys.argv[1]

def boxes(h):
    # pandoc/markdown leave a task box as text: a leading [ ]/[x]/[X] in an <li>
    # (or in its first <p>) becomes the fallback's box; any other [ ] stays.
    return re.sub(r'(<li>(?:\s*<p>)?)\[( |x|X)\]\s*',
                  lambda m: m.group(1) + ('☐ ' if m.group(2) == ' ' else '☑ '), h)

if shutil.which('pandoc'):
    try:
        r = subprocess.run(['pandoc', '-f', 'gfm+hard_line_breaks-gfm_auto_identifiers-task_lists', '-t', 'html'],
                           input=src.encode('utf-8', 'surrogateescape'),
                           stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    except OSError:
        r = None
    if r is not None and r.returncode == 0:  # non-zero: fall through to the next converter
        sys.stdout.write(boxes(r.stdout.decode('utf-8', 'replace')))
        sys.exit(0)
try:
    import markdown  # best fidelity when the lib is installed
    sys.stdout.write(boxes(markdown.markdown(src, extensions=['tables', 'fenced_code', 'sane_lists', 'nl2br'])))
    sys.exit(0)
except Exception:
    pass

def inline(text):
    text = html.escape(text, quote=False)
    codes = []
    def stash(m):
        codes.append(m.group(1)); return "\x00%d\x00" % (len(codes) - 1)
    text = re.sub(r'`([^`]+)`', stash, text)
    text = re.sub(r'!\[([^\]]*)\]\(([^)\s]+)\)', r'<img src="\2" alt="\1">', text)
    text = re.sub(r'\[([^\]]+)\]\(([^)\s]+)\)', r'<a href="\2">\1</a>', text)
    text = re.sub(r'\*\*([^*]+)\*\*', r'<strong>\1</strong>', text)
    text = re.sub(r'(?<!\*)\*([^*]+)\*(?!\*)', r'<em>\1</em>', text)
    text = re.sub(r'(?<!\w)_([^_]+)_(?!\w)', r'<em>\1</em>', text)
    text = re.sub(r'\x00(\d+)\x00', lambda m: "<code>%s</code>" % codes[int(m.group(1))], text)
    return text

def cells(s):
    s = re.sub(r'^\|', '', s.strip()); s = re.sub(r'\|$', '', s)
    return [c.strip() for c in s.split('|')]

def is_sep(s):
    return bool(re.match(r'^\s*\|?\s*:?-{1,}:?\s*(\|\s*:?-{1,}:?\s*)+\|?\s*$', s))

lines = src.replace('\r\n', '\n').split('\n')
out = []; i = 0; n = len(lines)
while i < n:
    line = lines[i]
    m = re.match(r'^\s*```+\s*([A-Za-z0-9_+-]*)', line)
    if m:
        cls = ' class="language-%s"' % m.group(1) if m.group(1) else ''
        i += 1; buf = []
        while i < n and not re.match(r'^\s*```\s*$', lines[i]):
            buf.append(html.escape(lines[i], quote=False)); i += 1
        i += 1
        out.append('<pre><code%s>' % cls + '\n'.join(buf) + '</code></pre>'); continue
    m = re.match(r'^(#{1,6})\s+(.*)$', line)
    if m:
        lv = len(m.group(1))
        out.append('<h%d>%s</h%d>' % (lv, inline(m.group(2).strip()), lv)); i += 1; continue
    if '|' in line and i + 1 < n and is_sep(lines[i + 1]):
        header = cells(line); i += 2; rows = []
        while i < n and '|' in lines[i] and lines[i].strip():
            rows.append(cells(lines[i])); i += 1
        t = ['<table border="1" cellpadding="6" cellspacing="0">']
        t.append('<tr>' + ''.join('<th>%s</th>' % inline(c) for c in header) + '</tr>')
        for r in rows:
            t.append('<tr>' + ''.join('<td>%s</td>' % inline(c) for c in r) + '</tr>')
        t.append('</table>'); out.append('\n'.join(t)); continue
    if re.match(r'^\s*[-*+]\s+', line):
        items = []
        while i < n and re.match(r'^\s*[-*+]\s+', lines[i]):
            it = re.sub(r'^\s*[-*+]\s+', '', lines[i])
            it = re.sub(r'^\[( |x|X)\]\s*', lambda mm: '☐ ' if mm.group(1) == ' ' else '☑ ', it)
            items.append('<li>%s</li>' % inline(it)); i += 1
        out.append('<ul>' + ''.join(items) + '</ul>'); continue
    if re.match(r'^\s*\d+\.\s+', line):
        items = []
        while i < n and re.match(r'^\s*\d+\.\s+', lines[i]):
            it = re.sub(r'^\s*\d+\.\s+', '', lines[i]); items.append('<li>%s</li>' % inline(it)); i += 1
        out.append('<ol>' + ''.join(items) + '</ol>'); continue
    if line.strip() == '':
        i += 1; continue
    buf = [line]; i += 1
    while i < n and lines[i].strip() != '' and not re.match(r'^\s*(#{1,6}\s|```|[-*+]\s|\d+\.\s)', lines[i]):
        buf.append(lines[i]); i += 1
    out.append('<p>' + '<br>'.join(inline(b.strip()) for b in buf) + '</p>')
sys.stdout.write('\n'.join(out))
PYEOF
}

# {"comments": [...]} on stdin with every body turned from the HTML a work
# item stores (_azure_post_comment's _md_to_html) back into the markdown the
# spec readers match (#696): <strong>/<b> -> **x**, <em>/<i> -> *x*, <code>
# -> `x`, <li> -> a "- " line (a checkbox -- [ ] / [x] text, U+2610/2611/2612
# or <input type=checkbox> -- is kept as "[ ]" / "[x]"), <hN>text</hN> -> one
# line of N "#", a space and the text (#1101), other block tags ->
# newlines (runs collapsed), <pre> text kept as is, remaining tags dropped,
# entities unescaped. A <!-- ... --> marker, raw or as &lt;!-- ... --&gt;, is
# kept verbatim. Every scan is linear: untrusted text, as _ado_description_text.
# Non-zero with no stdout when stdin is not that JSON.
_az_comments_html_to_md() {
  python3 -I -c '
import html, json, re, sys
d = json.load(sys.stdin)
BLOCK = set("p div br li ul ol tr table blockquote pre".split())
TAG = re.compile(r"<(/?)([A-Za-z][A-Za-z0-9]*)(?![A-Za-z0-9])([^<>]*)>")
OPEN_PRE = re.compile(r"<pre(?![A-Za-z0-9])[^<>]*>", re.I)
HREF = re.compile(r"(?:^|\s)href\s*=\s*(\"[^\"]*\"|\x27[^\x27]*\x27|[^\s\"\x27<>=`]+)", re.I)
SRC = re.compile(r"(?:^|\s)src\s*=\s*(\"[^\"]*\"|\x27[^\x27]*\x27|[^\s\"\x27<>=`]+)", re.I)
ALT = re.compile(r"(?:^|\s)alt\s*=\s*(\"[^\"]*\"|\x27[^\x27]*\x27|[^\s\"\x27<>=`]+)", re.I)
CLOSE_PRE = re.compile(r"</pre\s*>", re.I)
CODE_TAG = re.compile(r"\s*<code(?![A-Za-z0-9])[^<>]*>", re.I)
LANG = re.compile(r"\sclass=\"(?:sourceCode |language-)?([A-Za-z0-9_+-]+)\"")

def convert(src):
    if not isinstance(src, str):
        return ""
    held = []
    def hold(text):
        held.append(text)
        return "\x01%d\x02" % (len(held) - 1)
    def spans(s, find_open, find_close, make):
        out, i = [], 0
        while True:
            a = find_open(s, i)
            if a is None:
                break
            b = find_close(s, a[1])
            if b is None:
                break
            out.append(s[i:a[0]])
            out.append(make(s[a[0]:a[1]], s[a[1]:b[0]], s[b[0]:b[1]]))
            i = b[1]
        out.append(s[i:])
        return "".join(out)
    def lit(token):
        def find(s, i):
            k = s.find(token, i)
            return None if k < 0 else (k, k + len(token))
        return find
    def rx(pattern):
        def find(s, i):
            m = pattern.search(s, i)
            return None if m is None else m.span()
        return find
    src = re.sub(r"[\x01-\x05]", "", src)
    links = []
    src = spans(src, lit("<!--"), lit("-->"), lambda o, mid, c: hold(o + mid + c))
    src = spans(src, lit("&lt;!--"), lit("--&gt;"), lambda o, mid, c: hold(html.unescape(o + mid + c)))
    def pre(o, mid, c):
        body = html.unescape(TAG.sub("", mid))
        # A block that names its language (mermaid, #1658) is a fence again, so
        # a re-post keeps its indentation.
        code = CODE_TAG.match(mid)
        lang = LANG.search(o + (code.group(0) if code else ""))
        if lang:
            body = "```" + lang.group(1) + "\n" + body.strip("\n") + "\n```"
        return "\n" + hold(body) + "\n"
    src = spans(src, rx(OPEN_PRE), rx(CLOSE_PRE), pre)
    src = re.sub(r">[ \t]*\n\s*<", "><", src)
    src = re.sub(r"(<li(?![A-Za-z0-9])[^<>]*>)\s*<p(?![A-Za-z0-9])[^<>]*>", r"\1", src, flags=re.I)
    def tag(m):
        closing, name, attrs = m.group(1), m.group(2).lower(), m.group(3)
        if name == "input":
            if closing or not re.search(r"(?:^|\s)type\s*=\s*[\"\x27]?checkbox\b", attrs, re.I):
                return ""
            bare = re.sub(r"\"[^\"]*\"|\x27[^\x27]*\x27", "", attrs)
            return "[x] " if re.search(r"(?:^|\s)checked(?=\s|=|/|$)", bare, re.I) else "[ ] "
        if name in ("strong", "b"):
            return "**"
        if name in ("em", "i"):
            return "*"
        if name == "code":
            return "`"
        if name == "li":
            return "\n" if closing else "\n- "
        if name == "img":
            # An image (attach-design, #1659) reads back as the markdown that made it.
            s, a = SRC.search(attrs), ALT.search(attrs)
            return "" if closing or not s else "![%s](%s)" % (a.group(1).strip("\"\x27") if a else "", s.group(1).strip("\"\x27"))
        if name == "a":
            if not closing:
                h = HREF.search(attrs)
                links.append(h.group(1).strip("\"\x27") if h else None)
                return "[" if h else ""
            url = links.pop() if links else None
            return "" if url is None else "](" + url + ")"
        if name in ("td", "th"):
            return "" if closing else "\x05"
        if len(name) == 2 and name[0] == "h" and name[1] in "123456":
            return "\x04" if closing else "\x03" + name[1]
        return "\n" if name in BLOCK else ""
    def heading(m):
        words = " ".join(m.group(2).split())
        if m.group(1) == "2" and words in ("**Design**", "*Design*"):
            words = "Design"
        return "\n" + "#" * int(m.group(1)) + " " + words + "\n" if words else "\n"
    text = re.sub("\x03([1-6])([^\x03\x04]*)\x04", heading, TAG.sub(tag, src))
    text = html.unescape(re.sub("\x03[1-6]|\x04", "\n", text))
    text = re.sub("^\x05", "", text, flags=re.M).replace("\x05", " | ")
    text = text.replace("☐", "[ ] ").replace("☑", "[x] ").replace("☒", "[x] ")
    lines = []
    for line in text.split("\n"):
        line = re.sub(r"^((?:- )?)\[([ xX])\]\s*", lambda m: m.group(1) + "[" + m.group(2) + "] ", line.strip()).rstrip()
        if line:
            lines.append(line)
    out = "\n".join(lines)
    for i in reversed(range(len(held))):
        out = out.replace("\x01%d\x02" % i, held[i])
    return out

for c in d["comments"]:
    c["body"] = convert(c.get("body"))
print(json.dumps(d))
' 2>/dev/null
}
# A markdown body on stdin as read-comments --work-item returns it once posted:
# the writer, then the reader, so mark-needs-owner compares like with like.
_az_wi_as_read() {
  local _h _j
  _h="$(_md_to_html "$(cat)")" || return 1
  # As _az_wi_comments_obj: an escaped marker means the whole body is unescaped.
  _j="$(printf '%s' "$_h" | python3 -I -c '
import html, json, sys
b = sys.stdin.read()
json.dump({"comments": [{"body": html.unescape(b) if "&lt;!--" in b else b}]}, sys.stdout)')" || return 1
  printf '%s' "$_j" | _az_comments_html_to_md \
    | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["comments"][0]["body"])'
}
# post-design on a work item (#1658) checks its round trip instead of guarding
# against inputs: the comment is posted, read back as every reader sees it, and
# compared with the markdown that was posted (carriage returns stripped from
# both). Any difference, or a read-back that fails, deletes the comment again.
# _az_post_design_diff <comment url> <markdown>: prints nothing when the read-back
# is identical, else one line naming the first line that differs (or the failure).
_az_post_design_diff() {
  local _raw _doc _back
  _raw="$(az rest --method get --resource "$ADO_RESOURCE" --url "$1?api-version=7.1-preview.3")" \
    || { echo "the comment could not be read back"; return 0; }
  # As _az_wi_comments_obj: an escaped marker means the whole body is unescaped.
  _doc="$(printf '%s' "$_raw" | python3 -I -c '
import html, json, sys
b = json.load(sys.stdin).get("text") or ""
json.dump({"comments": [{"body": html.unescape(b) if "&lt;!--" in b else b}]}, sys.stdout)')" \
    || { echo "the comment read back is not readable"; return 0; }
  _back="$(printf '%s' "$_doc" | _az_comments_html_to_md \
    | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["comments"][0]["body"])')" \
    || { echo "the comment read back could not be converted"; return 0; }
  printf '%s\0%s' "$2" "$_back" | python3 -I -c '
import json, sys
a, b = [t.replace("\r", "") for t in sys.stdin.buffer.read().decode("utf-8", "surrogateescape").split("\0")]
# The reader leaves out blank lines (a paragraph and a heading read back
# without one), so only the lines with text are compared.
keep = lambda t: [(i + 1, l) for i, l in enumerate(t.split("\n")) if l.strip()]
x, y = keep(a), keep(b)
if [l for _, l in x] != [l for _, l in y]:
    n = next((i for i in range(min(len(x), len(y))) if x[i][1] != y[i][1]), min(len(x), len(y)))
    at = x[n][0] if n < len(x) else len(a.split("\n")) + 1
    show = lambda l: json.dumps(l[n][1][:100] if n < len(l) else "")
    print("it reads back differently at line %d: posted %s, read back %s" % (at, show(x), show(y)))
' || echo "the read-back could not be compared"
}
# _az_post_design_verified <n> <markdown>: post a draft, read it back, promote it.
# The draft's first line is not `**PM spec:**`, so no reader takes it for the spec
# until it has been checked: a failure at any step (the post, the read-back, the
# comparison, the edit, the delete) leaves the previous spec the latest one.
# `comment-issue` is journalled once the draft exists, as a comment may remain.
_az_post_design_verified() {
  local _n="$1" _base _proj _url _id _why _draft _html _tmp="" _jn=1
  _base="$(_azure_org)" && _proj="$(_azure_project_path)" \
    || { echo "pipeline-vcs: post-design: needs org/project (vcs.azure.org_url, vcs.azure.project)" >&2; return 1; }
  # The adapter's retry wrapper, as _azure shadows `az` for its own verbs.
  az() { _with_retry "$VERB" command az "$@"; }
  { [ -n "${TALOS_WRITE_LOG:-}" ] && [ "$DRY_RUN" != "true" ]; } || _jn=0
  _draft="Design draft, being checked (not a spec yet)."$'\n\n'"$2"
  _AZ_POSTED=""
  _azure_post_comment "$_n" "$_draft" || return 1
  [ "$_jn" -eq 0 ] || printf '%s\n' comment-issue >>"$TALOS_WRITE_LOG" 2>/dev/null || true
  _url="$_base/$_proj/_apis/wit/workItems/$_n/comments"
  _id="$(printf '%s' "$_AZ_POSTED" | python3 -I -c 'import json,sys; print(int(json.load(sys.stdin)["id"]))' 2>/dev/null)" \
    || { echo "pipeline-vcs: post-design: posted a draft, but the reply names no comment to check; it is not a spec; look for it on work item #$_n." >&2; return 1; }
  _why="$(_az_post_design_diff "$_url/$_id" "$_draft")"
  if [ -z "$_why" ]; then
    # The edit replaces the draft's text with the checked markdown alone, so it now starts `**PM spec:**`.
    _html="$(_md_to_html "$2")" && _tmp="$(mktemp)" && [ -n "$_tmp" ] \
      && python3 -I -c 'import json,sys; open(sys.argv[1],"w").write(json.dumps({"text": sys.argv[2]}))' "$_tmp" "$_html" \
      && az rest --method patch --url "$_url/$_id?api-version=7.1-preview.3" --resource "$ADO_RESOURCE" \
           --headers "Content-Type=application/json" --body "@$_tmp" >/dev/null 2>&1 \
      && { rm -f "$_tmp"; return 0; }
    [ -z "$_tmp" ] || rm -f "$_tmp"
    _why="the draft could not be made the spec"
  else
    _why="design: refused, this provider's comment round-trip changed the spec ($_why)"
  fi
  if az rest --method delete --resource "$ADO_RESOURCE" --url "$_url/$_id?api-version=7.1-preview.3" >/dev/null 2>&1; then
    echo "pipeline-vcs: post-design: $_why; deleted the draft, nothing posted." >&2
  else
    echo "pipeline-vcs: post-design: $_why; the draft (comment $_id on work item #$_n) is not a spec and could not be deleted; delete it by hand." >&2
  fi
  return 1
}

# Untrusted ADO text (work-item HTML, branch names) is cut to this many
# characters before any regex runs over it (#304), as gitlab does.
_VCS_AZURE_SCAN_CAP=65536

# _ado_description_text (#304)
#   stdin:  an `az boards work-item show` JSON document.
#   stdout: its System.Description (HTML) as text, one non-empty stripped
#           line each, every checkbox rewritten as a `- [ ] ` / `- [x] ` line
#           for _epic_acceptance_scan: an <input type="checkbox"> (ticked
#           only by a `checked` attribute of its own, never by a value such
#           as value="checked"), U+2610 (unticked), U+2611/U+2612 (ticked),
#           and a line starting with [ ] or [x], e.g. <li>[ ] text</li>. A
#           box's text is the rest of its line or list item, on either side
#           of the box; on a line with several boxes each takes the text
#           after it, or the text before it when the line ends in a box.
#   exit:   0; 1 when the document is not a work item (no `fields` object);
#           3, printing nothing, when the description is longer than
#           _VCS_AZURE_SCAN_CAP (checked before any regex runs).
#   A missing System.Description is an empty one: ADO omits empty fields.
#   Linear: a tag match starts only at `<` and its [^<>]* stops at the next
#   `<`, and the lookahead after the name stops name/attribute backtracking;
#   an attribute match starts only at a name, and a quoted value stops at
#   the next matching quote; blank lines are dropped so the scan's leading
#   \s* never spans lines.
_ado_description_text() {
  python3 -I -c '
import html, json, re, sys
cap = int(sys.argv[1])
d = json.load(sys.stdin)
fields = d.get("fields") if isinstance(d, dict) else None
if not isinstance(fields, dict):
    sys.exit(1)
src = fields.get("System.Description") or ""
if not isinstance(src, str):
    sys.exit(1)
if len(src) > cap:
    sys.exit(3)
OPEN, DONE = "", ""   # in-line box markers (private use)
src = src.replace(OPEN, "").replace(DONE, "")
BLOCK = {"p", "div", "br", "li", "ul", "ol", "tr", "table", "blockquote", "pre",
         "h1", "h2", "h3", "h4", "h5", "h6"}
ATTR = re.compile(r"([^\s\"\x27<>/=]+)(?:\s*=\s*(\"[^\"]*\"|\x27[^\x27]*\x27|[^\s\"\x27<>=`]+))?")
def tag(m):
    name = m.group(2).lower()
    if name == "input" and not m.group(1):
        attrs = {}
        for a in ATTR.finditer(m.group(3)):
            attrs.setdefault(a.group(1).lower(), (a.group(2) or "").strip("\"\x27"))
        if attrs.get("type", "").lower() == "checkbox":
            return DONE if "checked" in attrs else OPEN
        return ""
    return "\n" if name in BLOCK else ""
text = re.sub(r"<(/?)([A-Za-z][A-Za-z0-9]*)(?![A-Za-z0-9])([^<>]*)>", tag, src)
text = html.unescape(text)
text = text.replace("☐", OPEN).replace("☑", DONE).replace("☒", DONE)
MARK = re.compile("([" + OPEN + DONE + "])")
lines = []
for line in text.splitlines():
    parts = MARK.split(line)
    segs, marks = parts[0::2], parts[1::2]
    if not marks:
        line = line.strip()
        if re.match(r"\[(?:\s|x|X)\]", line):
            line = "- " + line
        if line:
            lines.append(line)
        continue
    if len(marks) == 1:
        texts = [segs[0] + " " + segs[1]]
    elif segs[-1].strip():
        texts = segs[1:]
    else:
        texts = segs[:-1]
    for mark, t in zip(marks, texts):
        t = " ".join(t.split()) or "(checkbox without text)"
        lines.append(("- [ ] " if mark == OPEN else "- [x] ") + t)
print("\n".join(lines))
' "$_VCS_AZURE_SCAN_CAP"
}

# _az_refuse_at_file <verb> <what> <forms> <value> (#1194) -- the one emitter
# behind #1192's title rule: `az` reads a local file for an argument `@<file>`,
# and for `<key>=@<file>` too when <forms> is `kv` (a `--fields System.Tags=<v>`
# style argument). <what> is the phrase the caller wants named -- "title 'x'",
# "label 'x'", "body file '<path>'" -- so a message can name a *file* without
# ever echoing the content read from it. The `kv` pattern is deliberately not
# offered for free-form text: applied to a description it would refuse ordinary
# prose containing `=@`. Control characters in <what> are already scrubbed by
# the caller. Exit 2.
_az_refuse_at_file() {
  local forms="$3" form_text="@<file>"
  [ "$forms" = "kv" ] && form_text="@<file> or <key>=@<file>"
  case "$4" in
    @*) ;;
    *=@*) [ "$forms" = "kv" ] || return 0 ;;
    *) return 0 ;;
  esac
  printf "pipeline-vcs: %s: refusing %s: az would read a local file for the %s form\n" \
    "$1" "$2" "$form_text" >&2
  exit 2
}

# _az_refuse_title_at_file <verb> <title> (#1192) -- a title is such an argument.
# Same rule as the planner parser's title-at-file (pipeline-next.py).
_az_refuse_title_at_file() {
  _az_refuse_at_file "$1" "title '${2//[[:cntrl:]]/ }'" kv "$2"
}

# _az_refuse_issue_labels <verb> <create-issue flag args...> (#1194) -- create-issue
# turns every `--label` value into `System.Tags=<value>`, so a value in either
# form is a file read into the work item's tags. Scanned here rather than in the
# verb's own loop because the guard has to run before the extension check, which
# is itself an `az` call; a `--label` with no value is left to the verb's own
# usage error.
_az_refuse_issue_labels() {
  local verb="$1"; shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --label)
        [ $# -ge 2 ] || return 0
        _az_refuse_at_file "$verb" "label '${2//[[:cntrl:]]/ }'" kv "$2"
        shift 2 ;;
      *) shift ;;
    esac
  done
}

# _az_read_body <var> <verb> <path> (#1194) -- both verbs hand a body file's
# content to `az` as a single argument, so an absent, missing or unreadable path
# must never become an empty description published in silence: same rule, message
# and exit as _github's `[ -r "$body_file" ]` pre-flight. The read's own status is
# the test, which catches a directory and a vanished file too, not only a
# permission bit. Reads the content into <var>; never prints it.
_az_read_body() {
  local _az_rb=""
  if ! _az_rb="$(cat -- "$3" 2>/dev/null)"; then
    echo "pipeline-vcs: $2: cannot read '$3'" >&2
    exit 1
  fi
  printf -v "$1" '%s' "$_az_rb"
}

_azure() {
  # Before the extension check below, which is itself an `az` call (#1192, #1194):
  # every value these verbs hand to `az` is checked for the file-reading forms
  # first, so a bad one never reaches the CLI. Both bodies are read once here --
  # which is what lets a `@<file>` body and an unreadable body file be refused
  # before that same pre-flight -- and the arms below use these locals.
  local _az_pr_body="" _az_ci_body=""
  case "$1" in
    create-issue)
      _az_refuse_title_at_file "$1" "${2-}"
      _az_refuse_issue_labels "$1" "${@:4}"
      _az_read_body _az_ci_body "$1" "${3-}"
      ;;
    create-pr)
      _az_refuse_title_at_file "$1" "${3-}"
      _az_read_body _az_pr_body "$1" "${4-}"
      _az_refuse_at_file "$1" "body file '${4//[[:cntrl:]]/ }'" at "$_az_pr_body"
      ;;
  esac

  if ! command -v az >/dev/null 2>&1; then
    echo "pipeline-vcs: 'az' (Azure CLI) not found. Install from https://aka.ms/installazurecli" >&2
    exit $((_MERGE_GUARD ? 5 : 1))
  fi

  # Check for azure-devops extension
  if ! az extension list --query "[?name=='azure-devops']" -o tsv 2>/dev/null | grep -q azure-devops; then
    echo "pipeline-vcs: azure-devops extension missing. Run: az extension add --name azure-devops" >&2
    exit $((_MERGE_GUARD ? 5 : 1))
  fi

  # Shadow `az` for the same reason _github shadows `gh` (#173): a single
  # point of truth covering every call site below with zero edits. Defined
  # after the command-v / extension pre-flight checks above so those still
  # resolve the real binary. Azure DevOps REST throttling returns HTTP 429
  # or 503 with a "TF400733"/"rate limit" style message; the `az` CLI
  # surfaces this on stderr, typically containing "429" or "rate limit". No
  # repo test fixture reproduces az's real throttling body today — best
  # effort, revisit if a real sample becomes available.
  az() { _with_retry "$VERB" command az "$@"; }

  local ORG_ARG="" _az_project_args=()
  [ -n "$AZURE_ORG" ] && ORG_ARG="--org $AZURE_ORG"
  [ -n "$AZURE_ORG" ] && _az_project_args+=(--org "$AZURE_ORG")
  [ -n "$AZURE_PROJECT" ] && _az_project_args+=(--project "$AZURE_PROJECT")
  local _az_repo_args=(${_az_project_args[@]+"${_az_project_args[@]}"} --repository "$AZURE_REPO")

  # Without --repository, az lists PRs in *every* repository of the project.
  _az_pr_page() {
    [ -n "$AZURE_REPO" ] || { echo "pipeline-vcs: $VERB: cannot resolve Azure repository; set vcs.repo" >&2; return 1; }
    az repos pr list "$@" "${_az_repo_args[@]}" --output json
  }

  # Provider calls for _vcs_shared_assign_issue (#299). ADO has a single
  # System.AssignedTo; print both its uniqueName and displayName so the
  # read-back matches whichever form issues.assignee was given in. Older
  # az/ADO versions return the field as a "Name <upn>" string instead.
  _az_assignee_get() {
    local _ag_json
    _ag_json="$(az boards work-item show --id "$1" $ORG_ARG --output json)" || return 1
    printf '%s' "$_ag_json" | python3 -I -c "
import json, re, sys
v = (json.load(sys.stdin).get('fields') or {}).get('System.AssignedTo')
if isinstance(v, dict):
    for k in ('uniqueName', 'displayName'):
        if v.get(k):
            print(v[k])
elif v:
    print(v)
    m = re.search(r'<([^>]+)>', v)
    if m:
        print(m.group(1))
"
  }
  _az_assignee_set() {
    az boards work-item update --id "$1" --assigned-to "$2" $ORG_ARG --output none
  }
  # The work item's assignee as its unique name only (#560): the form
  # `current-user` prints, so a claim compares one name per person.
  _az_assignee_login() {
    local _al_json
    _al_json="$(az boards work-item show --id "$1" $ORG_ARG --output json)" || return 1
    printf '%s' "$_al_json" | python3 -I -c "
import json, re, sys
v = (json.load(sys.stdin).get('fields') or {}).get('System.AssignedTo')
if isinstance(v, dict):
    if v.get('uniqueName'):
        print(v['uniqueName'])
elif v:
    m = re.search(r'<([^>]+)>', v)
    print(m.group(1) if m else v)
"
  }
  # An empty --assigned-to clears the field (#560).
  _az_assignee_clear() {
    az boards work-item update --id "$1" --assigned-to "" $ORG_ARG --output none
  }

  # PR and work-item ids go into REST paths and az --id: digits only (#304).
  _az_require_id() {
    case "$2" in
      ''|*[!0-9]*) echo "pipeline-vcs: $1: expected a numeric id, got '$2'" >&2; return 1 ;;
    esac
  }
  # read-attempt's answer for work item <id> (the arm's id check is already
  # done): the verb's body, and what check-attempt reads in-process.
  _az_read_attempt() { _vcs_shared_read_attempt_run "$1" _az_wi_comments_obj _az_user_login; }
  # PR <id>'s policy evaluation records, a JSON array (rerun-ci, #304):
  # `az repos pr policy list --id <id>`, which calls GET _apis/policy/
  # evaluations?artifactId=vstfs:///CodeReview/CodeReviewId/<projectId>/<id>
  # without includeNotApplicable, so a policy that does not apply to the PR
  # has no record (rerun-ci only re-queues failed builds, so it needs none).
  # Returns non-zero with no stdout when the fetch fails or the response is
  # not a list of objects.
  _az_pr_policies() {
    local _azpp_json
    _azpp_json="$(az repos pr policy list --id "$1" $ORG_ARG --output json)" || {
      echo "pipeline-vcs: $VERB: could not list the policies of PR #$1" >&2; return 1; }
    printf '%s' "$_azpp_json" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
if not isinstance(d, list) or not all(isinstance(r, dict) for r in d):
    sys.exit(1)
' 2>/dev/null || {
      echo "pipeline-vcs: $VERB: could not parse the policies of PR #$1" >&2; return 1; }
    printf '%s' "$_azpp_json"
  }
  # PR <id>'s policy evaluations for pr-checks-required (#328), printed as
  # {"source": <the PR's lastMergeSourceCommit id, or "">, "project": <the
  # project id>, "complete": <whether the answer's own count is the number of
  # its records (#1689)>, "records": [...]}.
  # `az repos pr policy list` has no includeNotApplicable flag, so this is
  # the REST call (Policy - Evaluations - List, api-version 7.1-preview.1):
  # GET {org}/{projectId}/_apis/policy/evaluations?artifactId=vstfs:///
  # CodeReview/CodeReviewId/{projectId}/{id}&includeNotApplicable=true,
  # with the project id taken from `az repos pr show` (repository.project.
  # id), as az builds it. One $top=1000 page: a full page may be truncated,
  # so it fails like an unparseable one. Returns non-zero with no stdout on
  # any fetch or parse failure, before any REST call when the project id
  # is not a GUID.
  _az_pr_evaluations() {
    local _azpe_org _azpe_pr _azpe_meta _azpe_proj _azpe_raw
    _azpe_org="$(_azure_org)" || {
      echo "pipeline-vcs: $VERB: needs the organization (vcs.azure.org_url)" >&2; return 1; }
    _azpe_pr="$(az repos pr show --id "$1" $ORG_ARG --output json)" || {
      echo "pipeline-vcs: $VERB: could not read PR #$1" >&2; return 1; }
    # "<projectId> <sourceCommit>"; the commit may be empty.
    _azpe_meta="$(printf '%s' "$_azpe_pr" | python3 -I -c '
import json, re, sys
d = json.load(sys.stdin)
proj = ((d.get("repository") or {}).get("project") or {}).get("id")
src = (d.get("lastMergeSourceCommit") or {}).get("commitId") or ""
if not isinstance(proj, str) or not re.fullmatch(r"[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}", proj):
    sys.exit(1)
if not isinstance(src, str) or not re.fullmatch(r"(?:[0-9a-fA-F]{40})?", src):
    sys.exit(1)
print(proj + " " + src)
' 2>/dev/null)" || {
      echo "pipeline-vcs: $VERB: could not read the project id of PR #$1" >&2; return 1; }
    _azpe_proj="${_azpe_meta%% *}"
    _azpe_raw="$(az rest --method get --resource "$ADO_RESOURCE" \
      --url "$_azpe_org/$_azpe_proj/_apis/policy/evaluations?artifactId=vstfs%3A%2F%2F%2FCodeReview%2FCodeReviewId%2F$_azpe_proj%2F$1&includeNotApplicable=true&\$top=1000&api-version=7.1-preview.1")" || {
      echo "pipeline-vcs: $VERB: could not list the policies of PR #$1" >&2; return 1; }
    printf '%s' "$_azpe_raw" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
v = d["value"]
if not isinstance(v, list) or not all(isinstance(r, dict) for r in v) or len(v) >= 1000:
    sys.exit(1)
print(json.dumps({"source": sys.argv[1], "project": sys.argv[2], "complete": d.get("count") == len(v), "records": v}))
' "${_azpe_meta#* }" "$_azpe_proj" 2>/dev/null || {
      echo "pipeline-vcs: $VERB: could not parse the policies of PR #$1 (not a list of evaluations, or a full page of 1000 that may be truncated)" >&2
      return 1; }
  }
  # stdin: `work-item show --expand relations` JSON. Prints the id of each
  # linked PR, one per line; links look like
  # vstfs:///Git/PullRequestId/<project>%2F<repo>%2F<pr-id>. Exits 1 on
  # JSON that does not parse; a non-numeric id is dropped.
  _az_linked_pr_ids() {
    python3 -I -c '
import json, sys
for r in json.load(sys.stdin).get("relations") or []:
    url = r.get("url", "")
    if r.get("rel") == "ArtifactLink" and url.startswith("vstfs:///Git/PullRequestId/"):
        pid = url.replace("%2F", "/").replace("%2f", "/").rsplit("/", 1)[-1]
        if pid.isdigit():
            print(pid)
' 2>/dev/null
  }
  # `git diff --numstat <range>` as _diff_stat_format's input (#766). -z keeps
  # paths unquoted and gives a rename as `<a>\t<d>\t\0<old>\0<new>\0`, so it
  # shows under its new path; a binary file's `-` counts become 0.
  # Non-zero with no stdout when git fails.
  _az_numstat_json() {
    python3 -I -c '
import json, subprocess, sys
r = subprocess.run(["git", "diff", "--numstat", "-z", sys.argv[1]], capture_output=True)
if r.returncode != 0:
    sys.exit(1)
num = lambda v: 0 if v == "-" else int(v)
parts = r.stdout.decode("utf-8", "surrogateescape").split("\0")
out, i = [], 0
while i < len(parts) and parts[i]:
    add, dele, path = parts[i].split("\t", 2)
    i += 1
    if not path:
        path = parts[i + 1]
        i += 2
    out.append({"filename": path, "additions": num(add), "deletions": num(dele)})
print(json.dumps(out))
' "$1"
  }
  # PR <id>'s changed paths, one per line without ADO's leading "/" (#304):
  # the last iteration's changes against the common commit ($compareTo
  # defaults to 0), every $top/$skip page. REST, api-version 7.1:
  # GET .../pullRequests/{id}/iterations, then
  # GET .../pullRequests/{id}/iterations/{last}/changes. Returns non-zero
  # with no stdout on any fetch or parse failure -- never a short list.
  _az_pr_files() {
    local _gb _raw _it _page _next _skip=0 _paths=""
    _gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    _raw="$(az rest --method get --url "$_gb/pullRequests/$1/iterations?api-version=7.1" --resource "$ADO_RESOURCE")" || return 1
    _it="$(printf '%s' "$_raw" | python3 -I -c '
import json, sys
print(max(int(i["id"]) for i in json.load(sys.stdin)["value"]))
' 2>/dev/null)" || return 1
    while :; do
      _raw="$(az rest --method get --resource "$ADO_RESOURCE" \
        --url "$_gb/pullRequests/$1/iterations/$_it/changes?\$top=2000&\$skip=$_skip&api-version=7.1")" || return 1
      # First line: nextSkip (0 on the last page); then one path per line.
      _page="$(printf '%s' "$_raw" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
print(int(d.get("nextSkip") or 0))
for c in d["changeEntries"]:
    item = c["item"]
    if not item.get("isFolder"):
        # A delete has item.path null and its name in originalPath; a rename
        # carries both, and both names are tested. Neither is a parse failure.
        names = [n for n in (item.get("path"), c.get("originalPath")) if n]
        if not names:
            raise ValueError("change entry without a path")
        for p in dict.fromkeys(names):
            print(p[1:] if p.startswith("/") else p)
' 2>/dev/null)" || return 1
      _next="${_page%%$'\n'*}"
      [ "$_page" = "$_next" ] || _paths="$_paths${_page#*$'\n'}"$'\n'
      [ "$_next" -gt "$_skip" ] || break
      _skip="$_next"
    done
    printf '%s' "$_paths"
  }
  # Read through the first short page, probing once past ten full pages
  # (#319). Only the sibling gate can use a partial list to prove a blocker.
  _az_pr_pages() {
    local _page _len _raw="" _top=1000 _max=10 _skip=0 _capped=0
    while :; do
      _page="$(_az_pr_page --status "$1" --top "$_top" --skip "$_skip")" || return 1
      _len="$(printf '%s' "$_page" | _json_array_len)" || return 1
      _raw+="$_page"
      [ "$_len" -eq "$_top" ] || break
      _skip=$((_skip + _top))
      [ "$_skip" -lt "$((_top * _max))" ] && continue
      _page="$(_az_pr_page --status "$1" --top 1 --skip "$_skip")" || return 1
      _len="$(printf '%s' "$_page" | _json_array_len)" || return 1
      if [ "$_len" -gt 0 ]; then
        if [ "${2:-}" != siblings ]; then
          echo "pipeline-vcs: $VERB: Azure PR list exceeds $_skip records; a partial list is not printed" >&2
          return 1
        fi
        _capped="$_VCS_SIBLINGS_CAPPED"
      fi
      break
    done
    printf '%s' "$_raw" | _vcs_paginate_merge || return 1
    return "$_capped"
  }

  # Active sibling PRs of PR <self> for work item <n> (#304): PRs linked to
  # the work item plus PRs on an issue-<n> branch, space-separated, <self>
  # excluded. Preserve the capped status alongside any proven siblings.
  _az_closing_siblings() {
    local _self="$1" _n="$2" _wi _ids _id _pr _linked="" _active _rc=0
    _wi="$(az boards work-item show --id "$_n" --expand relations $ORG_ARG --output json)" || return 1
    _ids="$(printf '%s' "$_wi" | _az_linked_pr_ids)" || return 1
    for _id in $_ids; do
      [ "$_id" = "$_self" ] && continue
      _pr="$(az repos pr show --id "$_id" $ORG_ARG --output json)" || return 1
      _linked="${_linked:+$_linked,}$_pr"
    done
    _active="$(_az_pr_pages active siblings)" || _rc=$?
    [ "$_rc" = 0 ] || [ "$_rc" = "$_VCS_SIBLINGS_CAPPED" ] || return 1
    printf '[[%s],%s]' "$_linked" "$_active" | python3 -I -c '
import json, re, sys
me, n, cap = sys.argv[1], sys.argv[2], int(sys.argv[3])
linked, active = json.load(sys.stdin)
ids = {int(p["pullRequestId"]) for p in linked if p.get("status") == "active"}
branch = re.compile(r"(?:^|/)issue-" + n + r"(?:-|$)")
ids |= {int(p["pullRequestId"]) for p in active if branch.search((p.get("sourceRefName") or "")[:cap])}
ids.discard(int(me))
print(" ".join(str(i) for i in sorted(ids)))
' "$_self" "$_n" "$_VCS_AZURE_SCAN_CAP" 2>/dev/null || return 1
    return "$_rc"
  }
  # PR <id>'s threads as ADO answers them: GET .../pullRequests/{id}/threads
  # (api-version 7.1-preview.1), every thread in one response. Non-zero with
  # no stdout when the base cannot be resolved or the request fails.
  _az_threads_raw() {
    local _gb
    _gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    az rest --method get --resource "$ADO_RESOURCE" \
      --url "$_gb/pullRequests/$1/threads?api-version=7.1-preview.1"
  }
  # PR <id>'s thread comments as {"comments": [{"author": {"login"}, "body",
  # "createdAt", "updatedAt"}]} (#684; updatedAt, the edit time, #1514: the
  # content edit time lastContentUpdatedDate, else lastUpdatedDate, which may
  # also move on a non-content update, #1566), the shape the github reader gives the shared marker
  # code, from _az_threads_raw. System and deleted comments (and
  # threads) are skipped; the login is the author's uniqueName, empty when it
  # has none (#685: a displayName is not a verified identity, so such a comment
  # is never trusted). Returns non-zero with no stdout on any fetch or parse
  # failure.
  _az_comments_obj() {
    local _raw
    _raw="$(_az_threads_raw "$1")" || return 1
    printf '%s' "$_raw" | python3 -I -c '
import json, sys
out = []
for t in json.load(sys.stdin)["value"]:
    if t.get("isDeleted"):
        continue
    for c in t.get("comments") or []:
        if c.get("isDeleted") or c.get("commentType") == "system":
            continue
        a = c.get("author") or {}
        out.append({"author": {"login": a.get("uniqueName") or ""},
                    "body": c.get("content") or "",
                    "createdAt": c.get("publishedDate") or c.get("lastUpdatedDate") or "",
                    "updatedAt": c.get("lastContentUpdatedDate") or c.get("lastUpdatedDate") or ""})
json.dump({"comments": out}, sys.stdout)
' 2>/dev/null
  }
  # ── Provider calls for upsert-pr-comment and the needs-owner verbs (#709) ──
  # The authenticated user's login: the author a marker comment must carry.
  # Exit 4 when the lookup got no reliable answer, 1 when refused (#1532).
  _az_user_login() { _vcs_identity_run az account show --query user.name --output tsv; }
  # PR <id>'s thread comments as the REST comments array that
  # _vcs_shared_upsert_pr_comment reads, oldest first (the newest own marker
  # comment is the last match): [{"id": "<pr>/<thread>/<comment>", "user":
  # {"login": <uniqueName>}, "body"}]. System and deleted comments are skipped;
  # a comment without a uniqueName has an empty login, which never matches.
  # Non-zero with no stdout on any fetch or parse failure.
  _az_upc_read() {
    local _raw
    _raw="$(_az_threads_raw "$1")" || return 1
    printf '%s' "$_raw" | python3 -I -c '
import json, re, sys
rows = []
for t in json.load(sys.stdin)["value"]:
    if t.get("isDeleted"):
        continue
    for c in t.get("comments") or []:
        if c.get("isDeleted") or c.get("commentType") == "system":
            continue
        m = re.match(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?", c.get("publishedDate") or c.get("lastUpdatedDate") or "")
        # The fraction is compared as digits ("00Z" would sort after "00.5Z" as text).
        when = (m.group(1), (m.group(2) or "").ljust(9, "0")) if m else ("", "")
        rows.append((when, len(rows), {"id": "%s/%s/%s" % (sys.argv[1], t.get("id"), c.get("id")),
                                       "user": {"login": (c.get("author") or {}).get("uniqueName") or ""},
                                       "body": c.get("content") or ""}))
rows.sort(key=lambda r: r[:2])
json.dump([r[2] for r in rows], sys.stdout)
' "$1" 2>/dev/null
  }
  # _az_comment_send <post|patch> <url>   stdin: the comment text.
  #   post makes a new thread of one comment, patch rewrites one comment. The
  #   JSON body is staged in a file, never argv. Non-zero when the write fails.
  _az_comment_send() {
    local _cs_tf _cs_rc
    _cs_tf="$(mktemp)" || return 1
    [ -n "$_cs_tf" ] || return 1
    python3 -I -c '
import json, sys
text = sys.stdin.buffer.read().decode("utf-8", errors="replace")
if sys.argv[2] == "patch":
    body = {"content": text}
else:
    body = {"comments": [{"parentCommentId": 0, "content": text, "commentType": 1}], "status": 1}
open(sys.argv[1], "w").write(json.dumps(body))
' "$_cs_tf" "$1" || { rm -f "$_cs_tf"; return 1; }
    az rest --method "$1" --url "$2" --resource "$ADO_RESOURCE" \
      --headers "Content-Type=application/json" --body "@$_cs_tf" >/dev/null
    _cs_rc=$?
    rm -f "$_cs_tf"
    return "$_cs_rc"
  }
  # <METHOD> <issues-relative-path> <payload-file>: the GitHub-shaped request
  # _vcs_shared_upsert_pr_comment makes, sent to ADO. `POST issues/<pr>/comments`
  # is a new thread; `PATCH issues/comments/<pr>/<thread>/<comment>` (the id
  # _az_upc_read gave) rewrites that comment. The payload's {"body"} is the text.
  _az_upc_write() {
    # Initialised: bash 4+ leaves a bare `local` unset, and the POST branch
    # never reads a thread or comment id, so `set -u` would stop it.
    local _uw_gb="" _uw_pr="" _uw_th="" _uw_cm="" _uw_kind="" _uw_url="" _uw_body=""
    _uw_gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    case "$1 $2" in
      "POST issues/"*"/comments")
        _uw_pr="${2#issues/}"; _uw_pr="${_uw_pr%/comments}"
        _uw_kind=post; _uw_url="$_uw_gb/pullRequests/$_uw_pr/threads?api-version=7.1-preview.1" ;;
      "PATCH issues/comments/"*)
        IFS=/ read -r _uw_pr _uw_th _uw_cm <<EOF
${2#issues/comments/}
EOF
        _uw_kind=patch; _uw_url="$_uw_gb/pullRequests/$_uw_pr/threads/$_uw_th/comments/$_uw_cm?api-version=7.1-preview.1" ;;
      *) return 1 ;;
    esac
    case "$_uw_pr$_uw_th$_uw_cm" in ''|*[!0-9]*) return 1 ;; esac
    _uw_body="$(python3 -I -c '
import json, sys
sys.stdout.write(json.load(open(sys.argv[1], encoding="utf-8"))["body"])
' "$3")" || return 1
    printf '%s' "$_uw_body" | _az_comment_send "$_uw_kind" "$_uw_url"
  }
  # The same two calls on a WORK ITEM's comments, for attach-design (#1659): its
  # `talos:design` comment is on the issue. _az_wi_upc_read answers the array
  # _vcs_shared_upsert_pr_comment reads, with each body turned back into markdown
  # and the id as `<work item>/<comment>`; _az_wi_upc_write takes the same
  # GitHub-shaped requests (`POST issues/<n>/comments`, `PATCH issues/comments/<n>/<c>`).
  _az_wi_upc_read() {
    local _raw
    _raw="$(TALOS_WI_COMMENT_IDS=1 _az_wi_comments_obj "$1")" || return 1
    printf '%s' "$_raw" | _az_comments_html_to_md | python3 -I -c '
import json, sys
print(json.dumps([{"id": "%s/%s" % (sys.argv[1], c["id"]), "user": {"login": c["author"]["login"]}, "body": c["body"]}
                  for c in json.load(sys.stdin)["comments"]]))
' "$1" 2>/dev/null
  }
  _az_wi_upc_write() {
    local _ww_n="" _ww_c="" _ww_body _ww_html _ww_tf _ww_base _ww_proj _ww_rc
    case "$1 $2" in
      "POST issues/"*"/comments") _ww_n="${2#issues/}"; _ww_n="${_ww_n%/comments}" ;;
      "PATCH issues/comments/"*)
        IFS=/ read -r _ww_n _ww_c <<EOF
${2#issues/comments/}
EOF
        ;;
      *) return 1 ;;
    esac
    case "$_ww_n$_ww_c" in ''|*[!0-9]*) return 1 ;; esac
    _ww_body="$(python3 -I -c '
import json, sys
sys.stdout.write(json.load(open(sys.argv[1], encoding="utf-8"))["body"])
' "$3")" || return 1
    [ -n "$_ww_c" ] || { _azure_post_comment "$_ww_n" "$_ww_body"; return; }
    # An edit: the comment's text is the converted markdown, as _azure_post_comment sends it.
    _ww_html="$(_md_to_html "$_ww_body")" || return 1
    _ww_base="$(_azure_org)" && _ww_proj="$(_azure_project_path)" || return 1
    _ww_tf="$(mktemp)" && [ -n "$_ww_tf" ] || return 1
    python3 -I -c 'import json,sys; open(sys.argv[1],"w").write(json.dumps({"text": sys.argv[2]}))' "$_ww_tf" "$_ww_html" || { rm -f "$_ww_tf"; return 1; }
    az rest --method patch --url "$_ww_base/$_ww_proj/_apis/wit/workItems/$_ww_n/comments/$_ww_c?api-version=7.1-preview.3" \
      --resource "$ADO_RESOURCE" --headers "Content-Type=application/json" --body "@$_ww_tf" >/dev/null
    _ww_rc=$?
    rm -f "$_ww_tf"
    return "$_ww_rc"
  }
  # <pr> <body>: mark-needs-owner's question, as a new thread.
  _az_no_post_comment() {
    local _np_gb
    _np_gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    printf '%s' "$2" | _az_comment_send post "$_np_gb/pullRequests/$1/threads?api-version=7.1-preview.1"
  }
  _az_no_label_add() {
    local _la_gb _la_tf _la_rc
    _la_gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    _la_tf="$(mktemp)" || return 1
    [ -n "$_la_tf" ] || return 1
    python3 -I -c 'import json,sys;open(sys.argv[1],"w").write(json.dumps({"name":sys.argv[2]}))' "$_la_tf" "$_TALOS_NEEDS_OWNER_LABEL" || { rm -f "$_la_tf"; return 1; }
    az rest --method post --url "$_la_gb/pullRequests/$1/labels?api-version=7.1-preview.1" \
      --resource "$ADO_RESOURCE" --headers "Content-Type=application/json" --body "@$_la_tf" >/dev/null
    _la_rc=$?
    rm -f "$_la_tf"
    return "$_la_rc"
  }
  # The tag on work item <n> (mark-needs-owner --work-item, #1649).
  _az_no_issue_label_add() {
    bash "$SCRIPT_DIR/pipeline-vcs.sh" label-issue "$1" --add "$_TALOS_NEEDS_OWNER_LABEL" >/dev/null
  }
  # Remove the label from PR <pr> by its id (ADO rejects ':' in a URL path, as
  # label-pr works around). A label the PR does not carry is not an error; any
  # failed read or delete is.
  _az_no_label_remove() {
    local _lr_gb _lr_json _lr_id
    _lr_gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    _lr_json="$(az rest --method get --resource "$ADO_RESOURCE" \
      --url "$_lr_gb/pullRequests/$1/labels?api-version=7.1-preview.1")" || return 1
    _lr_id="$(printf '%s' "$_lr_json" | python3 -I -c '
import json, re, sys
for l in json.load(sys.stdin)["value"]:
    if l.get("name") == sys.argv[1]:
        if not re.fullmatch(r"[A-Za-z0-9-]+", str(l.get("id"))):
            sys.exit(1)
        print(l["id"])
        break
' "$_TALOS_NEEDS_OWNER_LABEL" 2>/dev/null)" || return 1
    [ -n "$_lr_id" ] || return 0
    az rest --method delete --resource "$ADO_RESOURCE" \
      --url "$_lr_gb/pullRequests/$1/labels/$_lr_id?api-version=7.1-preview.1" >/dev/null
  }
  # The active PRs as the REST issues array list-needs-owner collects:
  # [{"number", "state": "open", "labels": [{"name"}], "pull_request": {}}].
  # Every `az repos pr list` page, then one labels GET per PR (a PR list carries
  # no labels, #702). Don't fetch labels until the whole PR list is available.
  _az_no_items() {
    local _ni_gb _ni_active _ni_ids _ni_id _ni_lb _ni_lbs=""
    _ni_gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    _ni_active="$(_az_pr_pages active)" || return 1
    _ni_ids="$(printf '%s' "$_ni_active" | python3 -I -c '
import json, sys
print(" ".join(str(int(p["pullRequestId"])) for p in json.load(sys.stdin)))
' 2>/dev/null)" || return 1
    for _ni_id in $_ni_ids; do
      _ni_lb="$(az rest --method get --resource "$ADO_RESOURCE" \
        --url "$_ni_gb/pullRequests/$_ni_id/labels?api-version=7.1-preview.1")" || return 1
      # An indented JSON body has no raw newline inside a string: joining the lines is safe.
      _ni_lbs="$_ni_lbs$_ni_id $(printf '%s' "$_ni_lb" | tr -d '\n')"$'\n'
    done
    printf '%s\n%s' "$_ni_active" "$_ni_lbs" | python3 -I -c '
import json, sys
head, _, rest = sys.stdin.read().partition("\n")
labels = {}
for line in rest.split("\n"):
    if line.strip():
        pid, _, body = line.partition(" ")
        labels[int(pid)] = [{"name": l["name"]} for l in json.loads(body)["value"]]
json.dump([{"number": int(p["pullRequestId"]), "state": "open", "labels": labels[int(p["pullRequestId"])],
            "pull_request": {}} for p in json.loads(head)], sys.stdout)
' 2>/dev/null
  }
  # Work item <id>'s comments as {"comments": [{"author": {"login"}, "body",
  # "createdAt"}]} (#685), the shape _az_comments_obj gives: GET {org}/{project}/
  # _apis/wit/workItems/{id}/comments (api-version 7.1-preview.3), every page by
  # its continuationToken. Deleted comments are skipped; the login is the
  # creator's uniqueName, empty when it has none. The comments are sorted by
  # createdAt ascending once all pages are merged (#703). Returns non-zero with
  # no stdout when any page fails to fetch or parse, or the token never ends.
  _az_wi_comments_obj() {
    local _wb _wp _url _page _tok="" _toks=" " _pages="" _i=0
    _wb="$(_azure_org)" || _wb=""
    _wp="$(_azure_project_path)" || _wp=""
    if [ -z "$_wb" ] || [ -z "$_wp" ]; then
      echo "pipeline-vcs: $VERB: needs org/project (vcs.azure.org_url, vcs.azure.project)" >&2
      return 1
    fi
    while :; do
      _url="$_wb/$_wp/_apis/wit/workItems/$1/comments?api-version=7.1-preview.3"
      [ -n "$_tok" ] && _url="$_url&continuationToken=$_tok"
      _page="$(az rest --method get --resource "$ADO_RESOURCE" --url "$_url")" || return 1
      _page="$(printf '%s' "$_page" | python3 -I -c '
import html, json, os, sys, urllib.parse
d = json.load(sys.stdin)
out = []
for c in d["comments"]:
    if c.get("isDeleted"):
        continue
    a = c.get("createdBy") or {}
    body = c.get("text") or ""
    if "&lt;!--" in body:
        body = html.unescape(body)
    out.append({"author": {"login": a.get("uniqueName") or ""}, "body": body,
                "createdAt": c.get("createdDate") or c.get("modifiedDate") or ""})
    if os.environ.get("TALOS_DESIGN_REVIEW") in ("1", "owner"):
        out[-1]["updatedAt"] = c.get("modifiedDate") or ""
        if c.get("url"):
            out[-1]["url"] = c["url"]
    # _az_wi_upc_read (#1659) asks for the comment id; no other reader does.
    if os.environ.get("TALOS_WI_COMMENT_IDS"):
        out[-1]["id"] = c.get("id")
print(urllib.parse.quote(d.get("continuationToken") or "", safe=""))
print(json.dumps(out))
' 2>/dev/null)" || return 1
      _tok="${_page%%$'\n'*}"
      _pages="$_pages${_page#*$'\n'}"$'\n'
      [ -z "$_tok" ] && break
      case "$_toks" in *" $_tok "*) return 1 ;; esac
      _toks="$_toks$_tok "
      _i=$((_i + 1))
      [ "$_i" -ge 1000 ] && return 1
    done
    printf '%s' "$_pages" | python3 -I -c '
import json, re, sys
out = []
for line in sys.stdin:
    if line.strip():
        out.extend(json.loads(line))
# ADO lists newest first; every reader assumes GitHub'\''s oldest first. The
# fraction is compared as digits ("00Z" would otherwise sort after "00.5Z");
# sort is stable, so equal timestamps keep the API order.
def when(c):
    m = re.match(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?", c.get("createdAt") or "")
    return (m.group(1), (m.group(2) or "").ljust(9, "0")) if m else ("", "")
out.sort(key=when)
json.dump({"comments": out}, sys.stdout)
' 2>/dev/null
  }
  # Work item <id>'s design:* tag history for the owner's gate (_vi_spec_answer):
  # GET {org}/{project}/_apis/wit/workItems/{id}/updates, 200 at a time. An update
  # carries the whole System.Tags before and after, so the difference is what
  # its author changed. The time is System.ChangedDate's: the newest update's
  # own revisedDate is the year 9999.
  _az_design_events() {
    local _eb _ep _page _pages="" _skip=0 _count
    _eb="$(_azure_org)" && _ep="$(_azure_project_path)" || return 1
    while :; do
      _page="$(az rest --method get --resource "$ADO_RESOURCE" \
        --url "$_eb/$_ep/_apis/wit/workItems/$1/updates?\$top=200&\$skip=$_skip&api-version=7.1")" || return 1
      _page="$(printf '%s' "$_page" | python3 -I -c '
import json, sys
def tags(text):
    return {t.strip().casefold() for t in (text or "").split(";") if t.strip().casefold().startswith("design:")}
rows, out = json.load(sys.stdin)["value"], []
for u in rows:
    fields = u.get("fields") or {}
    if "System.Tags" not in fields:
        continue
    old, new = tags(fields["System.Tags"].get("oldValue")), tags(fields["System.Tags"].get("newValue"))
    if old == new:
        continue
    who, at = (u.get("revisedBy") or {}).get("uniqueName") or "", fields["System.ChangedDate"]["newValue"]
    out += [{"label": l, "action": a, "actor": who, "human": bool(who), "at": at}
            for a, some in (("remove", old - new), ("add", new - old)) for l in sorted(some)]
print(len(rows))
print(json.dumps(out))' 2>/dev/null)" || return 1
      _count="${_page%%$'\n'*}"
      _pages="$_pages${_page#*$'\n'}"$'\n'
      [ "$_count" -ge 200 ] || break
      _skip=$((_skip + 200))
      [ "$_skip" -lt 20000 ] || return 1
    done
    printf '%s' "$_pages" | python3 -I -c '
import json, sys
print(json.dumps([e for line in sys.stdin if line.strip() for e in json.loads(line)]))'
  }
  # PR <id> as `az repos pr show` prints it, with `labels` replaced by the PR
  # labels API's names as [{"name": ...}] (#702): `pr show` never carries labels
  # (it answers null). Non-zero with no stdout when either read fails.
  _az_pr_with_labels() {
    local _gb _pr _lb
    _gb="$(_azure_git_base)" || {
      echo "pipeline-vcs: $VERB: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
      return 1; }
    _pr="$(az repos pr show --id "$1" $ORG_ARG --output json)" || return 1
    _lb="$(az rest --method get --resource "$ADO_RESOURCE" \
      --url "$_gb/pullRequests/$1/labels?api-version=7.1-preview.1")" || return 1
    # Both bodies are indented, multi-line JSON: labels ride in the environment,
    # the PR on stdin.
    printf '%s' "$_pr" | LABELS_JSON="$_lb" python3 -I -c '
import json, os, sys
pr = json.load(sys.stdin)
labels = json.loads(os.environ["LABELS_JSON"])["value"]
if not isinstance(labels, list):
    sys.exit(1)
pr["labels"] = [{"name": l["name"]} for l in labels]
json.dump(pr, sys.stdout)
' 2>/dev/null
  }
  # PR <id> as the approval-marker readers' input (#684): {"headRefOid",
  # "baseRefName", "labels", "comments"} from _az_pr_with_labels and
  # _az_comments_obj. Non-zero with no stdout when either read fails or the PR
  # has no source commit.
  _az_marker_data() {
    local _pr _cm
    _pr="$(_az_pr_with_labels "$1")" || return 1
    _cm="$(_az_comments_obj "$1")" || return 1
    printf '%s\n%s' "$_cm" "$_pr" | python3 -I -c '
import json, sys
head, _, pr = sys.stdin.read().partition("\n")
pr = json.loads(pr)
sha = (pr.get("lastMergeSourceCommit") or {}).get("commitId") or ""
if not sha:
    sys.exit(1)
json.dump({"headRefOid": sha,
           "baseRefName": (pr.get("targetRefName") or "").replace("refs/heads/", "", 1),
           "labels": [{"name": l.get("name", "")} for l in pr.get("labels") or []],
           "comments": json.loads(head)["comments"]}, sys.stdout)
' 2>/dev/null
  }

  local verb="$1"; shift
  case "$verb" in
    assign-issue)
      _vcs_shared_assign_issue "${1:-}" _az_assignee_get _az_assignee_set _az_user_login
      ;;
    assign-pr)
      # An ADO pull request has no assignee field and its creator is the
      # signed-in account, so there is nothing to write (#775). issues.assignee
      # none (or empty) still switches the line off, as everywhere else.
      _vcs_assignee_want assign-pr >/dev/null || return 0
      case "${1:-}" in
        ''|*[!0-9]*)
          echo "pipeline-vcs: assign-pr: WARNING -- PR number must be an integer, got '${1:-}'; not assigned" >&2
          ;;
        *) echo "assign-pr: #$1 azure pull requests have no assignee; the creator is the account user" ;;
      esac
      ;;
    current-user)
      _vcs_shared_print_current_user _az_user_login
      exit $?
      ;;
    issue-assignees)
      _vcs_shared_issue_assignees "${1:-}" _az_assignee_login || exit 1
      ;;
    unassign-issue)
      _vcs_shared_unassign_issue "${1:-}" "${2:-}" _az_assignee_login _az_assignee_clear || exit 1
      ;;
    list-assignees)
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az boards query ${_az_project_args[*]-} --wiql \"SELECT [System.Id], [System.AssignedTo] FROM WorkItems ...\" --output json"
        return 0
      fi
      local _la_raw
      _la_raw="$(az boards query ${_az_project_args[@]+"${_az_project_args[@]}"} \
        --wiql "SELECT [System.Id], [System.AssignedTo] FROM WorkItems WHERE [System.State] NOT IN ('Closed', 'Done', 'Removed') ORDER BY [System.ChangedDate] DESC" \
        --output json)" || exit 1
      printf '%s' "$_la_raw" | _vcs_shared_assignee_map azure || exit 1
      ;;
    list-default-commits)
      # The scoreboard's revert read (#800): the commits API of the repo, newest
      # first, $top/$skip pages. Without base_branch it answers for the default
      # branch. A full last page at the page cap is a failed read.
      local _azdc_since _azdc_gb _azdc_q _azdc_raw _azdc_page _azdc_n _azdc_all="" _azdc_pages=0 _azdc_skip=0
      _azdc_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      _azdc_q="searchCriteria.\$top=100"
      [ -n "$BASE_BRANCH" ] && _azdc_q="${_azdc_q}&searchCriteria.itemVersion.version=${BASE_BRANCH}&searchCriteria.itemVersion.versionType=branch"
      [ -n "$_azdc_since" ] && _azdc_q="${_azdc_q}&searchCriteria.fromDate=${_azdc_since}"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az rest GET <git base>/commits?${_azdc_q}&searchCriteria.\$skip=<n>&api-version=7.1 (up to $_VCS_READ_MAX_PAGES pages)"; return 0; }
      _azdc_gb="$(_azure_git_base)" || {
        echo "pipeline-vcs: $verb: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
        exit 1; }
      while :; do
        _azdc_raw="$(az rest --method get --resource "$ADO_RESOURCE" \
          --url "$_azdc_gb/commits?${_azdc_q}&searchCriteria.\$skip=${_azdc_skip}&api-version=7.1")" || exit 1
        _azdc_page="$(printf '%s' "$_azdc_raw" | _vcs_commits_shape azure)" || exit 1
        _azdc_all="$_azdc_all$_azdc_page"$'\n'
        _azdc_n="$(printf '%s' "$_azdc_page" | _json_array_count)"
        [ "$_azdc_n" -lt 100 ] && break
        _azdc_pages=$((_azdc_pages + 1))
        if [ "$_azdc_pages" -ge "$_VCS_READ_MAX_PAGES" ]; then
          echo "pipeline-vcs: $verb: read stopped at the $_VCS_READ_MAX_PAGES-page cap (ADO commits API); a partial list of commits is not printed" >&2
          exit 1
        fi
        _azdc_skip=$((_azdc_skip + 100))
      done
      printf '%s' "$_azdc_all" | _vcs_paginate_merge || exit 1
      ;;
    list-regresses)
      # The scoreboard's fix-forward read (#800): the `**Regresses:** #<n>` lines of
      # every work item (WIQL, at most the 20000-item server ceiling) and every PR
      # (newest first, --top/--skip pages, stopping once a page is older than --since).
      # Reaching either cap is a failed read.
      local _azr_since _azr_where _azr_wi _azr_wic _azr_page _azr_stat _azr_prs="" _azr_pages=0 _azr_skip=0
      _azr_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      _azr_where="[System.Id] > 0"
      [ -n "$_azr_since" ] && _azr_where="[System.CreatedDate] >= '${_azr_since}'"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az boards query ${_az_project_args[*]-} --wiql \"SELECT [System.Id], [System.Description], [System.CreatedDate] FROM WorkItems WHERE $_azr_where\" --output json; az repos pr list --status all --top 100 --skip <n> ${_az_repo_args[*]} --output json (up to $_VCS_READ_MAX_PAGES pages) | the **Regresses:** lines"
        return 0
      fi
      _azr_wi="$(az boards query ${_az_project_args[@]+"${_az_project_args[@]}"} \
        --wiql "SELECT [System.Id], [System.Description], [System.CreatedDate] FROM WorkItems WHERE $_azr_where ORDER BY [System.CreatedDate] DESC" \
        --output json)" || exit 1
      _azr_wic="$(printf '%s' "$_azr_wi" | _json_array_len)" || { echo "pipeline-vcs: $verb: unreadable work item list" >&2; exit 1; }
      if [ "$_azr_wic" -ge 20000 ]; then
        echo "pipeline-vcs: $verb: read stopped at the ADO 20000-work-item ceiling; a partial list is not printed" >&2
        exit 1
      fi
      while :; do
        _azr_page="$(_az_pr_page --status all --top 100 --skip "$_azr_skip")" || exit 1
        _azr_stat="$(printf '%s' "$_azr_page" | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
print(len(d), min((p.get("creationDate") or "")[:10] for p in d) if d else "")
' 2>/dev/null)" || { echo "pipeline-vcs: $verb: unreadable PR list" >&2; exit 1; }
        _azr_prs="$_azr_prs$_azr_page"$'\n'
        [ "${_azr_stat%% *}" -lt 100 ] && break
        [ -n "$_azr_since" ] && [[ "${_azr_stat#* }" < "$_azr_since" ]] && break
        _azr_pages=$((_azr_pages + 1))
        if [ "$_azr_pages" -ge "$_VCS_READ_MAX_PAGES" ]; then
          echo "pipeline-vcs: $verb: read stopped at the $_VCS_READ_MAX_PAGES-page cap (az repos pr list); a partial list is not printed" >&2
          exit 1
        fi
        _azr_skip=$((_azr_skip + 100))
      done
      _azr_wi="$(printf '%s' "$_azr_wi" | _vcs_regresses_items azure issue)" || exit 1
      _azr_prs="$(printf '%s' "$_azr_prs" | _vcs_paginate_merge | _vcs_regresses_items azure pr)" || exit 1
      printf '%s\n%s\n' "$_azr_wi" "$_azr_prs" | _vcs_regresses_shape "$_azr_since" || exit 1
      ;;
    list-merged-prs)
      # The map's merged read (#889): completed PRs into the base branch since a
      # date, newest merge first. `az repos pr list` pages ($top/$skip) are ordered
      # by creation, so the read ends at the first page whose PRs were all created
      # 30 days before --since (a PR open longer than that is not read). A PR whose
      # branch and text name no issue takes its first linked work item. Reaching
      # the page cap is a failed read.
      local _azmp_since _azmp_page _azmp_stat _azmp_all="" _azmp_pages=0 _azmp_skip=0 _azmp_list _azmp_n _azmp_w _azmp_links=""
      _azmp_since="$(_vcs_read_since "$verb" "$@")" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr list --status completed --top 100 --skip <n> ${BASE_BRANCH:+--target-branch $BASE_BRANCH} ${_az_repo_args[*]} --output json (up to $_VCS_READ_MAX_PAGES pages); az repos pr work-item list --id <n> for a PR that names no issue"
        return 0
      fi
      while :; do
        _azmp_page="$(_az_pr_page --status completed --top 100 --skip "$_azmp_skip" ${BASE_BRANCH:+--target-branch "$BASE_BRANCH"})" || exit 1
        _azmp_stat="$(printf '%s' "$_azmp_page" | python3 -I -c '
import datetime, json, sys
d = json.load(sys.stdin)
floor = ""
if sys.argv[1]:
    floor = (datetime.date.fromisoformat(sys.argv[1]) - datetime.timedelta(days=30)).isoformat()
print(len(d), "old" if floor and d and all((p.get("creationDate") or "9")[:10] < floor for p in d) else "more")
' "$_azmp_since" 2>/dev/null)" || { echo "pipeline-vcs: $verb: unreadable PR list" >&2; exit 1; }
        _azmp_all="$_azmp_all$_azmp_page"$'\n'
        [ "${_azmp_stat%% *}" -lt 100 ] && break
        [ "${_azmp_stat#* }" = "old" ] && break
        _azmp_pages=$((_azmp_pages + 1))
        if [ "$_azmp_pages" -ge "$_VCS_READ_MAX_PAGES" ]; then
          echo "pipeline-vcs: $verb: read stopped at the $_VCS_READ_MAX_PAGES-page cap (az repos pr list); a partial list is not printed" >&2
          exit 1
        fi
        _azmp_skip=$((_azmp_skip + 100))
      done
      _azmp_list="$(printf '%s' "$_azmp_all" | _vcs_paginate_merge | _vcs_merged_prs_shape azure "$_azmp_since" "")" || exit 1
      for _azmp_n in $(printf '%s' "$_azmp_list" | python3 -I -c 'import json, sys; print(*[p["number"] for p in json.load(sys.stdin) if p["issue"] is None])'); do
        _azmp_w="$(az repos pr work-item list --id "$_azmp_n" $ORG_ARG --output json 2>/dev/null | python3 -I -c '
import json, sys
ids = sorted(int(w["id"]) for w in json.load(sys.stdin))
print(ids[0] if ids else "")
' 2>/dev/null)" || _azmp_w=""
        [ -z "$_azmp_w" ] || _azmp_links="$_azmp_links$_azmp_n $_azmp_w"$'\n'
      done
      printf '%s' "$_azmp_list" | python3 -I -c '
import json, sys
link = dict(l.split() for l in sys.argv[1].splitlines() if l.strip())
rows = json.load(sys.stdin)
for p in rows:
    if p["issue"] is None and str(p["number"]) in link:
        p["issue"] = int(link[str(p["number"])])
print(json.dumps(rows))
' "$_azmp_links" || exit 1
      ;;
    list-issues)
      # ADO has no `az boards work-item list`. Discover work items with a WIQL
      # query instead. The GitHub adapter's "open issues only" maps to ADO's
      # non-terminal states — which are Done/Removed/Closed, not just Closed —
      # so exclude all three.
      #
      # PAGINATION (#171, #278): `az boards query` has no --top/--page flag
      # (see `az boards query --help`) and WIQL has NO "SELECT TOP N" clause
      # either -- ADO rejects it with "TF51006: The query statement is missing
      # a FROM clause. The error is caused by «N»" (#278; the REST endpoint's
      # cap is a `$top` query parameter `az` never exposes). The only ceiling
      # left is the server's own: a flat WIQL query returns at most 20000 work
      # items (VS402337 beyond that). Warn loudly if a result lands exactly on
      # it, since more work items may exist beyond what we can fetch this way.
      local _azli_cap=20000
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az boards query ${_az_project_args[*]-} --wiql \"SELECT [System.Id], ... FROM WorkItems ...\" --output json"
        return 0
      fi
      local _azli_out
      _azli_out="$(az boards query ${_az_project_args[@]+"${_az_project_args[@]}"} \
        --wiql "SELECT [System.Id], [System.Title], [System.State], [System.Tags], [System.Description], [System.CreatedBy] FROM WorkItems WHERE [System.State] NOT IN ('Closed', 'Done', 'Removed') ORDER BY [System.ChangedDate] DESC" \
        --output json)" || exit 1
      local _azli_count
      _azli_count="$(printf '%s' "$_azli_out" | _json_array_count)"
      _list_cap_warn list-issues "$_azli_cap" "$_azli_count" "ADO flat-WIQL 20000-item server ceiling" "work items"
      # The body is the work item's HTML description (#834): block ends become
      # newlines and the other tags go, so a `Batched into:` line is a line.
      printf '%s\n' "$_azli_out" | _azure_normalise issues | _azure_body_text
      ;;
    view-issue)
      # The work item plus its comments (#696), each comment turned back from the
      # stored HTML into markdown; --spec and --since-stage filter them as on
      # github. The description becomes text lines for the plain read and
      # --since-stage, so a `Batched into:` line is a line (#1651); --spec keeps
      # the stored HTML, so spec keys hashed from it do not move. Fail closed
      # (nothing on stdout) when a read or a conversion fails.
      local _azvi_n="${1:-}" _azvi_spec=false _azvi_since=false _azvi_out _azvi_cm _azvi_meta
      shift
      for _vi_a in "$@"; do
        case "$_vi_a" in
          --spec) _azvi_spec=true ;;
          --since-stage) _azvi_since=true ;;
        esac
      done
      _az_require_id view-issue "$_azvi_n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        _run az boards work-item show --id "$_azvi_n" $ORG_ARG --output json
        echo "[dry-run] az rest GET .../workItems/$_azvi_n/comments (paginated)"
        return 0
      fi
      _azvi_out="$(az boards work-item show --id "$_azvi_n" $ORG_ARG --output json)" || exit 1
      _azvi_out="$(printf '%s\n' "$_azvi_out" | _azure_normalise issue)" || exit 1
      if [ "$_azvi_spec" != "true" ]; then
        _azvi_out="$(printf '%s\n' "$_azvi_out" | _azure_body_text)" || exit 1
      fi
      _azvi_cm="$(_az_wi_comments_obj "$_azvi_n")" || { echo "pipeline-vcs: view-issue: could not fetch work item #$_azvi_n comments" >&2; exit 1; }
      _azvi_cm="$(printf '%s' "$_azvi_cm" | _az_comments_html_to_md)" || { echo "pipeline-vcs: view-issue: could not read work item #$_azvi_n comments" >&2; exit 1; }
      if [ "$_azvi_spec" = "true" ] || [ "$_azvi_since" = "true" ]; then
        # The owner's gate looks for a design in the description, so it also gets
        # the text of that HTML, converted as the comments are.
        local _azvi_md='{}'
        if [ "$_azvi_spec:${TALOS_DESIGN_REVIEW:-}" = true:owner ]; then
          _azvi_md="$(printf '%s' "$_azvi_out" \
            | python3 -I -c 'import json, sys; json.dump({"comments": [{"body": json.load(sys.stdin).get("body")}]}, sys.stdout)' \
            | _az_comments_html_to_md)" || { echo "pipeline-vcs: view-issue: could not read work item #$_azvi_n description" >&2; exit 1; }
        fi
        # A CreatedBy that is only a display string names no account.
        _azvi_meta="$(printf '%s\n%s' "$_azvi_md" "$_azvi_out" | python3 -I -c "
import json, sys
head, _, item = sys.stdin.read().partition('\n')
d, text = json.loads(item), json.loads(head).get('comments')
by = (d.get('fields') or {}).get('System.CreatedBy')
print(json.dumps(dict({'title': d.get('title') or '', 'body': d.get('body') or '', 'labels': d.get('labels') or [],
                       'author': {'login': (by.get('uniqueName') if isinstance(by, dict) else '') or ''}},
                      **({'design_body': text[0]['body']} if text else {}))))
")" || exit 1
        if [ "$_azvi_spec" = "true" ]; then
          _vi_spec_answer "$_azvi_n" _az_design_events "$_azvi_meta" "$_azvi_cm" _az_user_login
        else
          _vi_delta_filter "$_azvi_meta" "$_azvi_cm" _az_user_login
        fi
        return
      fi
      printf '%s\n%s' "$_azvi_cm" "$_azvi_out" | python3 -I -c "
import json, sys
head, _, item = sys.stdin.read().partition('\n')
try:
    d = json.loads(item)
except ValueError:
    sys.stdout.write(item)
    sys.exit(0)
if isinstance(d, dict):
    d['comments'] = json.loads(head)['comments']
print(json.dumps(d))
"
      ;;
    comment-issue)
      _azure_post_comment "$1" "$2"
      ;;
    close-issue)
      local n="$1"
      [ -n "$_TALOS_NO_COMMENT" ] || _azure_post_comment "$n" "$2" || return 1
      # #298: honour the process's terminal state (e.g. "Closed" on Agile/
      # CMMI), resolved as pipeline-status.sh resolves "Done": the config key,
      # else the team board's column, else the default. A dry run reads no board.
      local done_state=""
      [ "$DRY_RUN" = "true" ] \
        || done_state="$(bash "$SCRIPT_DIR/pipeline-status.sh" --state-only "$n" Done)"
      [ -n "$done_state" ] || done_state="$(cfg board.azure_states.done)"
      if [ "$DRY_RUN" = "true" ]; then
        [ -z "$_TALOS_NO_COMMENT" ] || echo "[dry-run] close-issue $n: --no-comment, no comment posted"
        echo "[dry-run] az boards work-item update --id $n --state $done_state $ORG_ARG"
      else
        az boards work-item update --id "$n" --state "$done_state" $ORG_ARG --output none || return 1
      fi
      # A Done work item stays "open" on the board with its tags, so strip
      # every pipeline:* tag or the next run treats it as in flight. Goes
      # through label-issue's json-patch replace (--fields only appends).
      local tags tag stale_tags=()
      tags="$(az boards work-item show --id "$n" $ORG_ARG \
        --query fields.\"System.Tags\" -o tsv 2>/dev/null)" \
        || { echo "pipeline-vcs: close-issue: could not read the tags of work item #$n; pipeline:* tags not stripped" >&2; return 1; }
      while IFS= read -r tag; do
        tag="${tag#"${tag%%[![:space:]]*}"}"
        case "$tag" in pipeline:*) stale_tags+=(--remove "$tag") ;; esac
      done < <(printf '%s\n' "$tags" | tr ';' '\n')
      if [ ${#stale_tags[@]} -gt 0 ]; then
        _azure label-issue "$n" "${stale_tags[@]}" \
          || { echo "pipeline-vcs: close-issue: could not strip the pipeline:* tags of work item #$n" >&2; return 1; }
      fi
      return 0
      ;;
    label-issue)
      # Azure uses tags, not labels. Manage the whole System.Tags string.
      # `az boards work-item update` has no --tags flag, and its
      # `--fields System.Tags=...` path APPENDS (it issues a json-patch "add",
      # which ADO merges for tags) — so it can never REMOVE a tag. The only
      # reliable way to set the exact tag set is a json-patch "replace" via the
      # REST API. `az devops invoke` mishandles json-patch bodies, so use
      # `az rest`, which needs an absolute org URL (az devops defaults don't
      # apply to it).
      local n="$1"; shift
      _parse_label_args "$@"
      local base_org="$AZURE_ORG"
      if [ -z "$base_org" ]; then
        base_org="$(az devops configure --list 2>/dev/null \
          | awk -F'= *' '/^organization/{print $2}' | tr -d '[:space:]')"
      fi
      if [ -z "$base_org" ]; then
        echo "pipeline-vcs: azure label-issue needs an org URL — set vcs.azure.org_url or run 'az devops configure --defaults organization=<url>'" >&2
        exit 1
      fi
      # Fetch current tags
      local current_tags
      current_tags="$(az boards work-item show --id "$n" $ORG_ARG \
        --query fields.\"System.Tags\" -o tsv 2>/dev/null)" \
        || { echo "pipeline-vcs: azure label-issue: could not read the tags of work item #$n; no tag changed" >&2; return 1; }
      python3 -I - "$n" "$current_tags" "$ADD_LABELS" "$REMOVE_LABELS" \
        "$DRY_RUN" "$base_org" <<'PYEOF'
import json, os, subprocess, sys, tempfile
n, cur, add_s, rem_s = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
dry_run = sys.argv[5] == 'true'
base_org = sys.argv[6].rstrip('/')
tags = {t.strip() for t in cur.split(';') if t.strip()}
for t in add_s.split(): tags.add(t)
for t in rem_s.split(): tags.discard(t)
new_tags = '; '.join(sorted(tags))
url = f'{base_org}/_apis/wit/workitems/{n}?api-version=7.1'
ADO_RESOURCE = '499b84ac-1321-427f-aa17-267ca6975798'  # Azure DevOps AAD app id
# "replace" needs the field to exist; use "add" when the item has no tags yet.
op = 'replace' if cur.strip() else 'add'
patch = [{'op': op, 'path': '/fields/System.Tags', 'value': new_tags}]
if dry_run:
    print(f'[dry-run] az rest --method patch --url {url} --body {json.dumps(patch)}')
    sys.exit(0)
with tempfile.NamedTemporaryFile('w', suffix='.json', delete=False) as f:
    json.dump(patch, f)
    body_path = f.name
try:
    subprocess.run(['az', 'rest', '--method', 'patch', '--url', url,
                    '--resource', ADO_RESOURCE,
                    '--headers', 'Content-Type=application/json-patch+json',
                    '--body', f'@{body_path}'], check=True,
                   stdout=subprocess.DEVNULL)
finally:
    os.unlink(body_path)
PYEOF
      ;;
    create-issue)
      # Signature mirrors github: create-issue <title> <body-file> [--label L]...
      # Labels map to ADO Tags. Work-item type + area path come from config so new
      # items land on the right board (vcs.azure.work_item_type / vcs.azure.area_path).
      local title="$1"; shift 2
      # Every value below is refused in the prologue before this loop runs: the
      # title, each --label, which becomes `System.Tags=<label>`, and the body
      # file, read there once into `_az_ci_body` (#1194).
      local ci_tags=""
      while [ $# -gt 0 ]; do
        case "$1" in
          --label) [ $# -ge 2 ] || _vcs_flag_needs_value --label "create-issue <title> <body-file> [--label <label>]..."; ci_tags="${ci_tags:+$ci_tags; }$2"; shift 2 ;;
          *) shift ;;
        esac
      done
      local wtype ci_area ci_desc
      wtype="$(cfg vcs.azure.work_item_type)"
      ci_area="$(cfg vcs.azure.area_path)"
      ci_desc="$_az_ci_body"
      # ADO's Description is an HTML field — convert the markdown body so it
      # renders instead of showing raw '#'/'**'/'- [ ]' text.
      if [ -n "$ci_desc" ]; then
        ci_desc="$(_md_to_html "$ci_desc")" \
          || { echo "pipeline-vcs: azure create-issue: could not convert the body to HTML; nothing created" >&2; return 1; }
      fi
      local ci_args=(boards work-item create --title "$title" --type "$wtype")
      ci_args+=(${_az_project_args[@]+"${_az_project_args[@]}"})
      [ -n "$ci_area" ]       && ci_args+=(--area "$ci_area")
      [ -n "$ci_desc" ]       && ci_args+=(--description "$ci_desc")
      [ -n "$ci_tags" ]       && ci_args+=(--fields "System.Tags=$ci_tags")
      ci_args+=(--output json)
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az ${ci_args[*]}"
        return 0
      fi
      local _ci_out
      _ci_out="$(az "${ci_args[@]}")" || return
      [ -n "$_ci_out" ] && printf '%s\n' "$_ci_out"
      # Assign the new work item (#299) -- stdout stays az's JSON alone.
      _vcs_shared_assign_issue "$(printf '%s' "$_ci_out" \
          | python3 -I -c "import json, sys; print(json.load(sys.stdin).get('id', ''))" 2>/dev/null)" \
        _az_assignee_get _az_assignee_set _az_user_login >&2
      ;;
    create-pr)
      # The body file argument is read into _az_pr_body by the prologue above,
      # which refuses an absent or unreadable path and an `@<file>` body (#1194).
      local branch="$1" title="$2"
      [ -z "$BASE_BRANCH" ] && BASE_BRANCH="main"
      # #298: link the work item named by the issue-<N> branch convention and
      # transition it on completion. ADO ignores `Closes #N` on a squash
      # merge, so this link is the native close path when a human merges.
      local wi_args=""
      [[ "$branch" =~ (^|/)issue-([0-9]+)(-|$) ]] \
        && wi_args="--work-items ${BASH_REMATCH[2]} --transition-work-items true"
      local draft_args=""; [ "$_PR_DRAFT" = "true" ] && draft_args="--draft true"
      # merge.method (#709): the completion option a squash-only policy checks.
      local squash_args="--squash true"
      case "$MERGE_METHOD" in merge) squash_args="--squash false" ;; rebase) squash_args="" ;; esac
      _run az repos pr create \
        --source-branch "$branch" --target-branch "$BASE_BRANCH" \
        --title "$title" --description "$_az_pr_body" \
        $wi_args $squash_args "${_az_repo_args[@]}" --output json $draft_args
      ;;
    ready-pr|draft-pr)
      # (#332) `az repos pr update --draft false|true`.
      local _rd_n="${1:-}" _rd_state="false"
      _vcs_require_pr_id "$VERB" "$_rd_n"
      [ "$VERB" = "draft-pr" ] && _rd_state="true"
      _run az repos pr update --id "$_rd_n" --draft "$_rd_state" $ORG_ARG --output json
      ;;
    pr-is-draft)
      # (#332) `az repos pr show` carries a boolean `isDraft`. Fail closed.
      _azure_fetch_draft() {
        az repos pr show --id "$1" $ORG_ARG --output json
      }
      _vcs_shared_pr_is_draft "${1:-}" isDraft \
        "az repos pr show --id ${1:-} $ORG_ARG --output json" _azure_fetch_draft
      ;;
    pr-ci-runs)
      _vcs_draft_unsupported pr-ci-runs azure
      ;;
    view-pr)
      # `pr show` has no labels: merge in the labels API's (#702). A failed
      # read exits non-zero so "unread" is never taken for "no labels".
      if [ "$DRY_RUN" = "true" ]; then
        _run az repos pr show --id "$1" $ORG_ARG --output json
        echo "[dry-run] az rest --method get --url <git base>/pullRequests/$1/labels?api-version=7.1-preview.1"
      else
        _az_pr_with_labels "$1" || exit 1
        echo
      fi
      ;;
    pr-state)
      # pr-state <id> [--labels] (#1681): same contract as github. The labels are
      # a second read (`pr show` has none), made only when asked.
      local n="${1:-}" _ps_pr
      _az_require_id pr-state "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr show --id $n $ORG_ARG --output json  # .status, labels API"
        return 0
      fi
      if [ "${2:-}" = "--labels" ]; then
        _ps_pr="$(_az_pr_with_labels "$n")" || exit 1
      else
        _ps_pr="$(az repos pr show --id "$n" $ORG_ARG --output json)" || exit 1
      fi
      printf '%s' "$_ps_pr" | _vcs_shared_pr_state "$n" "${2:-}"
      ;;
    pr-head-ref)
      # pr-head-ref <id> (#607) -- the PR's source branch without refs/heads/,
      # same contract as github: a failed fetch or an answer without the branch
      # exits 1 with no stdout.
      local n="${1:-}" _phr_ref
      _az_require_id pr-head-ref "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr show --id $n $ORG_ARG --output json  # .sourceRefName"
        return 0
      fi
      _phr_ref="$(az repos pr show --id "$n" $ORG_ARG --output json 2>/dev/null | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    d = {}
print((d.get('sourceRefName') or '').replace('refs/heads/', '', 1))
" 2>/dev/null)"
      [ -z "$_phr_ref" ] && { echo "pipeline-vcs: pr-head-ref: could not resolve the head branch of PR #$n" >&2; exit 1; }
      printf '%s\n' "$_phr_ref"
      ;;
    pr-head)
      # pr-head <id> (#684) -- the PR's source commit sha, same contract as
      # github: a failed fetch or a PR without a source commit exits 1 with no
      # stdout.
      local n="${1:-}" _ph_sha
      _az_require_id pr-head "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr show --id $n $ORG_ARG --output json  # .lastMergeSourceCommit.commitId"
        return 0
      fi
      _ph_sha="$(az repos pr show --id "$n" $ORG_ARG --output json 2>/dev/null | python3 -I -c "
import json, sys
try:
    d = json.load(sys.stdin)
except Exception:
    d = {}
print(((d.get('lastMergeSourceCommit') or {}).get('commitId') or '').lower())
" 2>/dev/null)"
      [ -z "$_ph_sha" ] && { echo "pipeline-vcs: pr-head: could not resolve head SHA for PR #$n" >&2; exit 1; }
      printf '%s\n' "$_ph_sha"
      ;;
    pr-merge-commit)
      # pr-merge-commit <id> (#1661), same contract as github: a completed PR's
      # lastMergeCommit (the squash or merge commit on the target branch).
      local n="${1:-}" _pm_sha
      _az_require_id pr-merge-commit "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az repos pr show --id $n $ORG_ARG --output json  # .lastMergeCommit.commitId"; return 0; }
      _pm_sha="$(az repos pr show --id "$n" $ORG_ARG --output json 2>/dev/null | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
if d.get("status") == "completed":
    print(((d.get("lastMergeCommit") or {}).get("commitId") or "").lower())' 2>/dev/null)" || _pm_sha=""
      [ -z "$_pm_sha" ] && { echo "pipeline-vcs: pr-merge-commit: could not resolve the merge commit of PR #$n" >&2; exit 1; }
      printf '%s\n' "$_pm_sha"
      ;;
    read-comments)
      # read-comments <pr-id> (#684): every thread comment as {"comments": [...]},
      # the shared reader behind post-approval's duplicate check. With
      # --work-item (#685) the id is a work item and its comments are read, all
      # pages (the reader behind read-attempt). Fail-closed: nothing on stdout
      # and exit 1 on any failure.
      local n="${1:-}" _rc_wi=false _rc_cm
      [ "${2:-}" = "--work-item" ] && _rc_wi=true
      [ -z "$n" ] && { echo "pipeline-vcs: read-comments: missing PR number" >&2; exit 1; }
      _az_require_id read-comments "$n" || exit 1
      if [ "$_rc_wi" = "true" ]; then
        [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az rest GET .../workItems/$n/comments (paginated)"; return 0; }
        _rc_cm="$(_az_wi_comments_obj "$n")" || { echo "pipeline-vcs: read-comments: could not fetch work item #$n comments" >&2; exit 1; }
        # Markdown, not the stored HTML: callers match lines (#1642).
        printf '%s' "$_rc_cm" | _az_comments_html_to_md || { echo "pipeline-vcs: read-comments: could not read work item #$n comments" >&2; exit 1; }
        return 0
      fi
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az rest GET .../pullRequests/$n/threads (comments)"
        return 0
      fi
      _az_comments_obj "$n" || { echo "pipeline-vcs: read-comments: could not fetch PR #$n comments" >&2; exit 1; }
      ;;
    read-attempt)
      # read-attempt <work-item-id> (#685): as github, from the work item's comments.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: read-attempt: missing issue number" >&2; exit 1; }
      _az_require_id read-attempt "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] read-attempt $n: GET .../workItems/$n/comments (paginated) and extract the last talos:attempt marker"; return 0; }
      _az_read_attempt "$n"
      ;;
    check-attempt)
      # check-attempt <work-item-id> (#685): exit 1 (with reason) when either
      # ceiling is already reached; records nothing. As github.
      local n="${1:-}"
      [ -z "$n" ] && { echo "pipeline-vcs: check-attempt: missing issue number" >&2; exit 1; }
      _az_require_id check-attempt "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-attempt $n: compare current attempt state against configured ceilings"; return 0; }
      _vcs_shared_check_attempt "$n" _az_read_attempt "${@:2}"
      ;;
    record-attempt)
      # record-attempt <work-item-id> <stage> [--pr <pr-n> | --idempotency-key <token>]
      # (#685): see _vcs_shared_record_attempt; the write is a work-item comment.
      local n="${1:-}" stage="${2:-}"
      _vcs_shared_validate_stage "$n" "$stage" _az_require_id || exit $?
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] record-attempt $n $stage: read prior state, post <!-- talos:attempt stage=$stage ... --> marker"; return 0; }
      # Work-item comments render HTML and _md_to_html would escape the marker
      # line, so post the body as HTML already: the text line in <p>, then the
      # marker line untouched (a body starting with "<" is passed through).
      _azure_post_attempt_marker() {
        local _first="${2%%$'\n'*}"
        # After the escaping, the message's bold and code spans become HTML.
        _first="$(printf '%s' "$_first" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' \
          -e 's/\*\*\([^*]*\)\*\*/<b>\1<\/b>/g' -e 's/`\([^`]*\)`/<code>\1<\/code>/g')"
        _azure_post_comment "$1" "<p>${_first}</p>"$'\n'"${2##*$'\n'}" --print-url
      }
      shift 2 2>/dev/null || shift "$#"
      _vcs_shared_record_attempt "$n" "$stage" _azure_post_attempt_marker "$@"
      ;;
    check-approval-sha)
      # check-approval-sha <id> [--stale-list|--evidence-list] (#684): as github;
      # see _vcs_shared_check_approval (the fetch is _az_marker_data).
      local n="${1:-}"
      _az_require_id check-approval-sha "$n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] check-approval-sha $n: verify all approval labels match current head SHA"; return 0; }
      _vcs_shared_check_approval "$n" _az_marker_data _az_user_login -- "${@:2}"
      ;;
    list-prs)
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr list --status active --top 1000 --skip <n> ${_az_repo_args[*]} --output json"
        return 0
      fi
      local _azlp_out
      _azlp_out="$(_az_pr_pages active)" || exit 1
      printf '%s\n' "$_azlp_out" | _azure_normalise prs
      ;;
    diff-pr)
      # az has no PR-diff command. Fetch both refs and diff them — this reads the
      # change without touching the working tree, so reviewer/security stay safe.
      local n="$1" src tgt
      src="$(az repos pr show --id "$n" $ORG_ARG --query sourceRefName -o tsv 2>/dev/null | sed 's|refs/heads/||')"
      tgt="$(az repos pr show --id "$n" $ORG_ARG --query targetRefName -o tsv 2>/dev/null | sed 's|refs/heads/||')"
      if [ -z "$src" ]; then echo "pipeline-vcs: could not resolve PR #$n source branch" >&2; return 1; fi
      # Never guess the base: a PR into another branch would diff the wrong change.
      if [ -z "$tgt" ]; then echo "pipeline-vcs: could not resolve PR #$n target branch" >&2; return 1; fi
      local _dp_stat=false
      [ "${2:-}" = "--stat" ] && _dp_stat=true
      if [ "$DRY_RUN" = "true" ]; then
        if [ "$_dp_stat" = "true" ]; then
          echo "[dry-run] git fetch origin $tgt $src && git diff --numstat origin/$tgt...origin/$src | git-diff-stat-style summary"
        else
          echo "[dry-run] git fetch origin $tgt $src && git diff origin/$tgt...origin/$src"
        fi
        return 0
      fi
      # A failed fetch leaves an earlier fetch's refs: diffing them shows a stale head.
      # Full ref names, so a branch starting with '-' is never read as an option.
      if ! git fetch -q origin "refs/heads/$tgt" "refs/heads/$src" 2>/dev/null; then
        echo "pipeline-vcs: diff-pr: git fetch origin $tgt $src failed" >&2
        return 1
      fi
      if [ "$_dp_stat" = "true" ]; then
        local _dp_json
        _dp_json="$(_az_numstat_json "origin/$tgt...origin/$src")" || {
          echo "pipeline-vcs: diff-pr: git diff --numstat origin/$tgt...origin/$src failed" >&2
          return 1
        }
        printf '%s' "$_dp_json" | _diff_stat_format
        return
      fi
      git diff "origin/$tgt...origin/$src"
      ;;
    checkout-pr)
      # Detached checkout of the fetched head — a named `git checkout <branch>`
      # fails with "already checked out" while the developer worktree still holds
      # the branch. Detaching sidesteps that and lets QA run in its own worktree.
      local n="$1" src
      src="$(az repos pr show --id "$n" $ORG_ARG --query sourceRefName -o tsv 2>/dev/null | sed 's|refs/heads/||')"
      if [ -z "$src" ]; then echo "pipeline-vcs: could not resolve PR #$n source branch" >&2; return 1; fi
      # A failed fetch can leave an earlier fetch's FETCH_HEAD: a stale commit.
      if ! _run git fetch origin "refs/heads/$src"; then
        echo "pipeline-vcs: checkout-pr: git fetch origin $src failed" >&2
        return 1
      fi
      _run git checkout --detach FETCH_HEAD
      ;;
    approve-pr)
      local n="$1" body="${2:-}"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr set-vote --id $n --vote approve $ORG_ARG"
        [ -n "$body" ] && echo "[dry-run] (comment via PR thread REST)"
      else
        # set-vote may fail with "cannot approve your own pull request" in
        # single-account setups — expected and ignorable; the review:approved
        # label is the gate. Post the body as a PR thread (az has no comment cmd).
        az repos pr set-vote --id "$n" --vote approve $ORG_ARG 2>/dev/null || true
        if [ -n "$body" ]; then
          local gitbase; if gitbase="$(_azure_git_base)"; then
            local tf; tf="$(mktemp)"
            if python3 -I -c 'import json,sys;open(sys.argv[1],"w").write(json.dumps({"comments":[{"parentCommentId":0,"content":sys.argv[2],"commentType":1}],"status":1}))' "$tf" "$body"; then
              az rest --method post --url "$gitbase/pullRequests/$n/threads?api-version=7.1-preview.1" \
                --resource "$ADO_RESOURCE" --headers "Content-Type=application/json" --body "@$tf" >/dev/null 2>&1 || true
            else
              echo "pipeline-vcs: approve-pr: could not build the request body; approval comment was not posted on PR #$n" >&2
            fi
            rm -f "$tf"
          fi
        fi
      fi
      ;;
    label-pr)
      # ADO PRs DO support labels via the REST API (az has no command for it).
      local n="$1"; shift
      _parse_label_args "$@"
      local gitbase; gitbase="$(_azure_git_base)" || { echo "pipeline-vcs: azure label-pr needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2; return 1; }
      local l tf add_failed=0
      for l in $ADD_LABELS; do
        if [ "$DRY_RUN" = "true" ]; then echo "[dry-run] az rest POST $gitbase/pullRequests/$n/labels {\"name\":\"$l\"}"; continue; fi
        tf="$(mktemp)"; python3 -I -c 'import json,sys;open(sys.argv[1],"w").write(json.dumps({"name":sys.argv[2]}))' "$tf" "$l" \
          && az rest --method post --url "$gitbase/pullRequests/$n/labels?api-version=7.1-preview.1" \
          --resource "$ADO_RESOURCE" --headers "Content-Type=application/json" --body "@$tf" >/dev/null 2>&1 \
          || { echo "pipeline-vcs: label-pr add '$l' failed on PR #$n" >&2; add_failed=1; }
        rm -f "$tf"
      done
      # ADO rejects ':' in a URL path, and every Talos label has one, so DELETE
      # by label id (not name). Resolve names→ids from one GET.
      if [ -n "$REMOVE_LABELS" ]; then
        if [ "$DRY_RUN" = "true" ]; then
          for l in $REMOVE_LABELS; do echo "[dry-run] az rest DELETE (resolve id for '$l') $gitbase/pullRequests/$n/labels/<id>"; done
        else
          local labels_json; labels_json="$(az rest --method get \
            --url "$gitbase/pullRequests/$n/labels?api-version=7.1-preview.1" \
            --resource "$ADO_RESOURCE" 2>/dev/null)"
          for l in $REMOVE_LABELS; do
            local lid; lid="$(printf '%s' "$labels_json" | python3 -I -c "import sys,json;d=json.load(sys.stdin);print(next((x['id'] for x in d.get('value',[]) if x.get('name')==sys.argv[1]),''))" "$l" 2>/dev/null)"
            [ -z "$lid" ] && continue
            az rest --method delete --url "$gitbase/pullRequests/$n/labels/$lid?api-version=7.1-preview.1" \
              --resource "$ADO_RESOURCE" >/dev/null 2>&1 || true
          done
        fi
      fi
      return "$add_failed"
      ;;
    pr-checks)
      _run az repos pr show --id "$1" $ORG_ARG \
        --query "{status:status,mergeStatus:mergeStatus}" --output json
      ;;
    merge-pr)
      # merge.method (#709): squash (the default) completes with --squash true and
      # the PR title as the commit message, so a squash-only branch policy reads
      # as met; merge passes --squash false; rebase passes nothing (`az repos pr`
      # has no rebase flag). A title that cannot be read omits only the message.
      local _mp_args="" _mp_title=""
      case "$MERGE_METHOD" in
        merge) _mp_args="--squash false" ;;
        rebase) ;;
        *) _mp_args="--squash true"
           if [ "$DRY_RUN" != "true" ]; then
             _mp_title="$(az repos pr show --id "$1" $ORG_ARG --query title --output tsv 2>/dev/null)" || _mp_title=""
           fi ;;
      esac
      if [ -n "$_MERGE_SHA" ]; then
        # --sha (#941): `az repos pr update` has no source-commit flag, so the PR is
        # completed through REST with lastMergeSourceCommit = the sha (ADO refuses a
        # moved head) and completionOptions mapped as the flags above map today.
        # Before the write, a guarded failure is a proven refusal (exit 5).
        local _mp_gitbase _mp_url _mp_tf _mp_pre=1
        [ -z "$_MERGE_GUARD" ] || _mp_pre=5
        _mp_gitbase="$(_azure_git_base)" || { echo "pipeline-vcs: azure merge-pr needs org/project/repo" >&2; exit "$_mp_pre"; }
        _mp_url="$_mp_gitbase/pullRequests/$1?api-version=7.1"
        if [ "$DRY_RUN" = "true" ]; then
          echo "[dry-run] az rest PATCH $_mp_url {\"status\":\"completed\",\"lastMergeSourceCommit\":{\"commitId\":\"$_MERGE_SHA\"},\"completionOptions\":<merge.method>}"
          return 0
        fi
        _mp_tf="$(mktemp)" && [ -n "$_mp_tf" ] \
          || { echo "pipeline-vcs: merge-pr: could not create a temp file; nothing merged" >&2; exit "$_mp_pre"; }
        python3 -I -c '
import json, sys
path, sha, method, title = sys.argv[1:5]
opts = {}
if method == "merge":
    opts["squashMerge"] = False
elif method != "rebase":
    opts["squashMerge"] = True
    if title:
        opts["mergeCommitMessage"] = title
with open(path, "w") as f:
    json.dump({"status": "completed", "lastMergeSourceCommit": {"commitId": sha}, "completionOptions": opts}, f)
' "$_mp_tf" "$_MERGE_SHA" "$MERGE_METHOD" "$_mp_title" \
          || { rm -f "${_mp_tf:?}"; echo "pipeline-vcs: merge-pr: could not build the request body; nothing merged" >&2; exit "$_mp_pre"; }
        if [ -n "$_MERGE_GUARD" ]; then
          # `az rest` reports a rejection only as text. The guarded write takes
          # its HTTP status from curl; the token is read before the final guard.
          command -v curl >/dev/null || { rm -f "${_mp_tf:?}"; echo "pipeline-vcs: merge-pr needs curl; nothing merged" >&2; exit 5; }
          _AZ_TOK="$(az account get-access-token --resource "$ADO_RESOURCE" --query accessToken --output tsv 2>/dev/null)" || _AZ_TOK=""
          if [ -z "$_AZ_TOK" ]; then
            rm -f "${_mp_tf:?}"
            echo "pipeline-vcs: merge-pr: could not get an Azure DevOps access token (az login?); nothing merged" >&2
            exit 5
          fi
          if ! _vcs_landing_guard "$1"; then
            rm -f "${_mp_tf:?}"
            exit 5
          fi
          local _mp_rc=0
          _az_ev_req PATCH "$_mp_url" "$_mp_tf" || _mp_rc=$?
          if [ "$_mp_rc" != 0 ]; then
            rm -f "${_mp_tf:?}"
            [ "$_mp_rc" != 5 ] || { echo "pipeline-vcs: merge-pr: invalid request; nothing merged" >&2; exit 5; }
            echo "pipeline-vcs: merge-pr: no completion confirmed for PR $1 (HTTP ${_AZ_ST:-none})" >&2
            if _vcs_merge_refused "$_AZ_ST"; then exit 5; fi
            # A 409 is proof only when ADO's error type names the stale source commit.
            if [ "$_AZ_ST" = 409 ] \
              && [ "$(printf '%s' "$_AZ_RESP" | _gh_field typeKey 2>/dev/null)" = GitPullRequestStaleException ]; then exit 5; fi
            exit 1
          fi
          rm -f "${_mp_tf:?}"
          # ADO can accept a completion request while the PR is still active.
          # Do not run post-merge on an acknowledgement of queued work.
          if ! printf '%s' "$_AZ_RESP" | python3 -I -c '
import json, sys
try:
    pr = json.load(sys.stdin)
    sys.exit(0 if str(pr["pullRequestId"]) == sys.argv[1] and pr["status"] == "completed" else 1)
except (KeyError, TypeError, ValueError):
    sys.exit(1)' "$1"; then
            _vcs_journal_write
            echo "pipeline-vcs: merge-pr: PR $1 completion unverified; do not repeat the merge" >&2
            exit 6
          fi
        else
          az rest --method patch --url "$_mp_url" --resource "$ADO_RESOURCE" \
            --headers "Content-Type=application/json" --body "@$_mp_tf" --output json >/dev/null \
            || { rm -f "${_mp_tf:?}"; echo "pipeline-vcs: merge-pr: az rest PATCH failed for PR $1 (head moved from $_MERGE_SHA?)" >&2; exit 1; }
          rm -f "${_mp_tf:?}"
        fi
        echo "Merged PR #$1"
      elif [ -n "$_mp_title" ]; then
        _run az repos pr update --id "$1" --status completed $_mp_args --merge-commit-message "$_mp_title" $ORG_ARG --output json
      else
        _run az repos pr update --id "$1" --status completed $_mp_args $ORG_ARG --output json
      fi
      ;;
    update-branch)
      # update-branch <n> (#289) — not supported for azure: ADO has no
      # single server-side "update branch with base" PR endpoint talos can
      # call idempotently here. Exit 2; the caller skips silently and falls
      # back to the developer merge-base dispatch.
      echo "pipeline-vcs: update-branch: not implemented for azure" >&2
      exit 2
      ;;
    comment-pr)
      # az has no PR-comment command; post a thread via REST.
      local n="$1" body="$2"
      local gitbase; gitbase="$(_azure_git_base)" || { echo "pipeline-vcs: azure comment-pr needs org/project/repo" >&2; return 1; }
      local url="$gitbase/pullRequests/$n/threads?api-version=7.1-preview.1"
      if [ "$DRY_RUN" = "true" ]; then echo "[dry-run] az rest POST $url {\"comments\":[{\"content\":<body>}]}"; return 0; fi
      local tf; tf="$(mktemp)"
      python3 -I -c 'import json,sys;open(sys.argv[1],"w").write(json.dumps({"comments":[{"parentCommentId":0,"content":sys.argv[2],"commentType":1}],"status":1}))' "$tf" "$body" \
        || { rm -f "$tf"; echo "pipeline-vcs: azure comment-pr: could not build the request body; nothing posted" >&2; return 1; }
      az rest --method post --url "$url" --resource "$ADO_RESOURCE" \
        --headers "Content-Type=application/json" --body "@$tf" >/dev/null
      local rc=$?; rm -f "$tf"; return $rc
      ;;
    edit-pr-body)
      # Replace the PR's description (#762). ARGS is `<n> <body>` here: the
      # pre-dispatch block validated the flags, the caps and the placeholders.
      # ADO refuses a description over 4000 characters: refuse it here, never
      # truncate (also under --dry-run, before any request).
      local n="${1:-}" _eb_tf
      local gitbase; gitbase="$(_azure_git_base)" || { echo "pipeline-vcs: azure edit-pr-body needs org/project/repo" >&2; exit 1; }
      local url="$gitbase/pullRequests/$n?api-version=7.1"
      if [ "$(printf '%s' "$2" | python3 -I -c 'import sys; print(len(sys.stdin.read()))')" -gt 4000 ]; then
        echo "pipeline-vcs: edit-pr-body: body is longer than 4000 characters (Azure DevOps' pull request description limit); nothing changed." >&2
        exit 1
      fi
      if [ "$DRY_RUN" = "true" ]; then echo "[dry-run] az rest PATCH $url {\"description\":<body>}"; return 0; fi
      _eb_tf="$(mktemp)" && [ -n "$_eb_tf" ] \
        || { echo "pipeline-vcs: edit-pr-body: could not create a temp file; nothing changed" >&2; exit 1; }
      printf '%s' "$2" | python3 -I -c 'import json,sys; sys.stdout.write(json.dumps({"description": sys.stdin.read()}))' > "$_eb_tf" \
        || { rm -f "${_eb_tf:?}"; echo "pipeline-vcs: edit-pr-body: could not build the request body; nothing changed" >&2; exit 1; }
      az rest --method patch --url "$url" --resource "$ADO_RESOURCE" \
        --headers "Content-Type=application/json" --body "@$_eb_tf" >/dev/null \
        || { rm -f "${_eb_tf:?}"; echo "pipeline-vcs: edit-pr-body: az rest PATCH failed for PR $n; nothing changed" >&2; exit 1; }
      rm -f "${_eb_tf:?}"
      echo "edited pr=$n body"
      ;;
    upsert-pr-comment)
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az rest GET .../pullRequests/$1/threads (newest own comment ending in <!-- talos:$2 -->); then PATCH .../pullRequests/$1/threads/<thread>/comments/<comment> (body from a file), or POST .../pullRequests/$1/threads when there is none; no write when the body is unchanged"; return 0; }
      _vcs_shared_upsert_pr_comment "${1:-}" "${2:-}" "${3:-}" _az_upc_read _az_upc_write _az_user_login
      ;;
    attach-files)
      # attach-files <id> <file>... (#776, #810): the files are ONE commit on the
      # `talos-evidence` branch at pr-<n>/<sha8>/<name> (_az_ev_store: the Git
      # pushes API through curl and an Azure DevOps access token, since `az rest`
      # reads a --body file as text and would damage a video). The comment links
      # each file by its items URL on the branch, so any file type works.
      local _af_pr="${1:-}" _af_sha _af_sha8 _af_i=0 _af_f _af_name _af_gb _af_tok _af_manifest _af_why
      _az_require_id attach-files "$_af_pr" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az repos pr show --id $_af_pr (head sha); az account get-access-token --resource $ADO_RESOURCE; curl GET .../refs?filter=heads/$_TALOS_EVIDENCE_BRANCH, else GET the default branch's ref and POST .../refs; GET .../items?scopePath=/pr-$_af_pr/<sha8>; one curl POST .../pushes with every file at /pr-$_af_pr/<sha8>/<name> (add, or edit for a path already there; body from a file); then upsert-pr-comment's calls for <!-- talos:qa-evidence -->"; return 0; }
      _vcs_evidence_bind "$_af_pr"
      _af_sha="$_ATT_HEAD"
      _af_gb="$(_azure_git_base)" || {
        echo "pipeline-vcs: attach-files: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
        exit 1; }
      _af_manifest="$(mktemp)" && [ -n "$_af_manifest" ] || { echo "pipeline-vcs: attach-files: could not create a temp file; nothing posted" >&2; exit 1; }
      _talos_on_exit 'rm -f "'"$_af_manifest"'"'
      # A missing head or token is a reason in the comment (#811), not "nothing posted".
      _af_why=""
      if [ -z "$_af_sha" ]; then
        _af_sha8="PR #$_af_pr"
        _af_why="could not resolve the head SHA of PR #$_af_pr"
      else
        _af_sha8="${_af_sha:0:8}"
        _af_tok="$(az account get-access-token --resource "$ADO_RESOURCE" --query accessToken --output tsv 2>/dev/null)"
        [ -n "$_af_tok" ] || _af_why="could not get an Azure DevOps access token (az login?)"
      fi
      if [ -z "$_af_why" ]; then
        _AZ_STAGE="$(mktemp)" && [ -n "$_AZ_STAGE" ] || _af_why="could not create a temp file"
      fi
      if [ -n "$_af_why" ]; then
        echo "pipeline-vcs: attach-files: $_af_why; no file attached" >&2
        _vcs_shared_attach_miss_all "$_af_manifest" "$_af_why"
        _vcs_shared_attach_post "$_af_pr" "$_af_sha8" "$_af_manifest" _az_upc_read _az_upc_write _az_user_login
        return
      fi
      shift
      _AZ_TOK="$_af_tok"
      if _az_ev_store "$_af_gb" "pr-$_af_pr/$_af_sha8" "QA evidence for PR #$_af_pr at $_af_sha8" "$@"; then
        for _af_f in "$@"; do
          _af_name="${_ATT_NAMES[$_af_i]}"
          _af_i=$((_af_i + 1))
          _vcs_shared_attach_md "$_af_name" "$_af_gb/items?path=/pr-$_af_pr/$_af_sha8/$_af_name&versionDescriptor.version=$_TALOS_EVIDENCE_BRANCH&versionDescriptor.versionType=branch"'&$format=octetStream&api-version=7.1' >> "$_af_manifest"
        done
      else
        echo "pipeline-vcs: attach-files: could not store the files on $_TALOS_EVIDENCE_BRANCH (HTTP ${_AZ_ST:-none}); listed as not attached" >&2
        _vcs_shared_attach_miss_all "$_af_manifest" "$_AZ_WHY" "$_AZ_ST"
      fi
      rm -f "${_AZ_STAGE:?}"
      _vcs_shared_attach_post "$_af_pr" "$_af_sha8" "$_af_manifest" _az_upc_read _az_upc_write _az_user_login
      ;;
    attach-design)
      # attach-design <work item> <file>... (#1659): as attach-files, with the files at
      # /issue-<n>/design/<name> on the evidence branch (one push), listed in ONE
      # `talos:design` comment on the work item that a later round edits.
      local _ad_n="${1:-}" _ad_i=0 _ad_f _ad_name _ad_gb _ad_tok _ad_manifest _ad_why=""
      _az_require_id attach-design "$_ad_n" || exit 1
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az account get-access-token --resource $ADO_RESOURCE; curl GET .../refs?filter=heads/$_TALOS_EVIDENCE_BRANCH, else GET the default branch's ref and POST .../refs; GET .../items?scopePath=/issue-$_ad_n/$_ATT_SUB; one curl POST .../pushes with every file at /issue-$_ad_n/$_ATT_SUB/<name> (add, or edit for a path already there; body from a file); then az rest GET .../workItems/$_ad_n/comments (newest own comment ending in <!-- talos:design -->), and PATCH .../workItems/$_ad_n/comments/<comment> or POST .../workItems/$_ad_n/comments"; return 0; }
      _ad_gb="$(_azure_git_base)" || {
        echo "pipeline-vcs: attach-design: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
        exit 1; }
      _ad_manifest="$(mktemp)" && [ -n "$_ad_manifest" ] || { echo "pipeline-vcs: attach-design: could not create a temp file; nothing posted" >&2; exit 1; }
      _talos_on_exit 'rm -f "'"$_ad_manifest"'"'
      _ad_tok="$(az account get-access-token --resource "$ADO_RESOURCE" --query accessToken --output tsv 2>/dev/null)"
      [ -n "$_ad_tok" ] || [ -n "$_ATT_MERGED" ] || _ad_why="could not get an Azure DevOps access token (az login?)"
      if [ -z "$_ad_why" ] && [ -z "$_ATT_MERGED" ]; then
        _AZ_STAGE="$(mktemp)" && [ -n "$_AZ_STAGE" ] || _ad_why="could not create a temp file"
      fi
      _ATT_HEADING="Design for #$_ad_n" _ATT_MARKER=design
      if [ -n "$_ad_why" ]; then
        echo "pipeline-vcs: attach-design: $_ad_why; no file attached" >&2
        _vcs_shared_attach_miss_all "$_ad_manifest" "$_ad_why"
        _vcs_shared_attach_post "$_ad_n" "" "$_ad_manifest" _az_wi_upc_read _az_wi_upc_write _az_user_login
        return
      fi
      shift
      _AZ_TOK="$_ad_tok"
      if [ -n "$_ATT_MERGED" ]; then  # --merged (#1661): no file, only the comment
        :
      elif _az_ev_store "$_ad_gb" "issue-$_ad_n/$_ATT_SUB" "Design for #$_ad_n" "$@"; then
        for _ad_f in "$@"; do
          _ad_name="${_ATT_NAMES[$_ad_i]}"
          _ad_i=$((_ad_i + 1))
          _vcs_shared_attach_md "$_ad_name" "$_ad_gb/items?path=/issue-$_ad_n/$_ATT_SUB/$_ad_name&versionDescriptor.version=$_TALOS_EVIDENCE_BRANCH&versionDescriptor.versionType=branch"'&$format=octetStream&api-version=7.1' >> "$_ad_manifest"
        done
      else
        echo "pipeline-vcs: attach-design: could not store the files on $_TALOS_EVIDENCE_BRANCH (HTTP ${_AZ_ST:-none}); listed as not attached" >&2
        _vcs_shared_attach_miss_all "$_ad_manifest" "$_AZ_WHY" "$_AZ_ST"
      fi
      [ -z "$_AZ_STAGE" ] || rm -f "$_AZ_STAGE"  # --merged stages nothing
      _ATT_URL_FALLBACK="${_ad_gb%%/_apis/*}/_workitems/edit/$_ad_n"
      _vcs_shared_attach_post "$_ad_n" "" "$_ad_manifest" _az_wi_upc_read _az_wi_upc_write _az_user_login
      ;;
    evidence-prune)
      # evidence-prune [--merged] [--older-than <days>] [--list] (#817): the pr-<n>/
      # folders of completed or abandoned (or old) PRs leave the evidence branch in
      # ONE push of delete changes, over the same curl calls and token as attach-files.
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az account get-access-token --resource $ADO_RESOURCE; curl GET .../refs?filter=heads/$_TALOS_EVIDENCE_BRANCH; GET .../items?scopePath=/&recursionLevel=Full; per pr-<n> folder GET .../pullRequests/<n> (status) and, with --older-than, GET .../commits?searchCriteria.itemPath=/pr-<n>&searchCriteria.\$top=1; then one curl POST .../pushes with a delete change per file (oldObjectId = the head read); no write with --list"; return 0; }
      _AZ_GB="$(_azure_git_base)" || {
        echo "pipeline-vcs: evidence-prune: needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)" >&2
        exit 1; }
      _AZ_TOK="$(az account get-access-token --resource "$ADO_RESOURCE" --query accessToken --output tsv 2>/dev/null)"
      [ -n "$_AZ_TOK" ] || { echo "evidence-prune: azure refused (no response): could not get an Azure DevOps access token (az login?)" >&2; exit 1; }
      _AZ_STAGE="$(mktemp)" && [ -n "$_AZ_STAGE" ] || { echo "pipeline-vcs: evidence-prune: could not create a temp file" >&2; exit 1; }
      _talos_on_exit 'rm -f "'"$_AZ_STAGE"'"'
      _vcs_shared_evidence_prune azure _az_ev_list _az_ev_state _az_ev_newest _az_ev_remove || exit 1
      ;;
    mark-needs-owner)
      if [ -n "$_TALOS_NEEDS_OWNER_WI" ]; then
        [ "$DRY_RUN" = "true" ] && { echo "[dry-run] --work-item: az rest GET .../workItems/$1/comments (read-comments); unless the newest trusted marker comment already has this body and is unanswered: POST .../workItems/$1/comments; add the tag $_TALOS_NEEDS_OWNER_LABEL to work item $1"; return 0; }
        _vcs_shared_mark_needs_owner "${1:-}" "${2-}" _azure_post_comment _az_no_issue_label_add _az_user_login _az_wi_as_read
        return
      fi
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] az rest GET .../pullRequests/$1/threads (read-comments); unless the newest trusted marker comment already has this body and is unanswered: POST .../pullRequests/$1/threads; POST .../pullRequests/$1/labels ($_TALOS_NEEDS_OWNER_LABEL)"; return 0; }
      _vcs_shared_mark_needs_owner "${1:-}" "${2-}" _az_no_post_comment _az_no_label_add _az_user_login
      ;;
    list-needs-owner)
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr list --status active ${_az_repo_args[*]} (paginated); az rest GET .../pullRequests/<id>/labels per PR; read-comments per labelled PR"
        case " $* " in
          *" --clear-answered "*) echo "[dry-run] for each answered PR: az rest DELETE .../pullRequests/<n>/labels/<id of $_TALOS_NEEDS_OWNER_LABEL>" ;;
        esac
        return 0
      fi
      _vcs_shared_list_needs_owner _az_no_items _az_no_label_remove _az_user_login "$@"
      ;;
    pr-mergeable)
      # pr-mergeable <n> (#214) — best-effort: `az repos pr show --query
      # mergeStatus` returns ADO's own status ("succeeded", "conflicts",
      # "queued", "rejectedByPolicy", "failure", "notSet"). Only the two
      # conclusive values are trusted; anything else (including a fetch
      # failure) is reported as UNKNOWN with a stderr note, same contract as
      # the GitHub providers but without their lazy-computation retry loop.
      local n="$1"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr show --id $n $ORG_ARG --query mergeStatus --output tsv"
        return 0
      fi
      local _pm_status
      _pm_status="$(az repos pr show --id "$n" $ORG_ARG --query mergeStatus --output tsv 2>/dev/null)"
      case "$_pm_status" in
        succeeded)  echo MERGEABLE;   exit 0 ;;
        conflicts)  echo CONFLICTING; exit 1 ;;
        *)
          echo "pipeline-vcs: pr-mergeable: azure mergeStatus '$_pm_status' not conclusive — reporting UNKNOWN" >&2
          echo UNKNOWN
          exit 2
          ;;
      esac
      ;;
    find-pr)
      # find-pr <work-item-id> [open|merged|closed|all] (#298). ADO links PRs
      # to work items natively (create-pr passes --work-items), so the
      # authoritative answer is the work item's own ArtifactLink relations:
      # one `work-item show --expand relations`, then one `pr show` per
      # linked PR. When no linked PR is in the requested state, fall back to
      # the shared branch-convention / closing-keyword matcher over
      # `repos pr list` -- that catches PRs created before linking existed.
      local n="$1" state="${2:-open}"
      local az_status
      case "$state" in
        merged) az_status="completed" ;;
        closed) az_status="abandoned" ;;
        all)    az_status="all" ;;
        *)      az_status="active" ;;
      esac
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az boards work-item show --id $n --expand relations $ORG_ARG | az repos pr show --id <linked>; else az repos pr list --status $az_status ${_az_repo_args[*]} | filter issue-$n"
        return 0
      fi
      # Normalise an ADO PR object to the shared {number,state,title,
      # headRefName,body} shape; state is OPEN/MERGED/CLOSED like github-api.
      local _azfp_norm='
import json, sys
def norm(p):
    st = {"active": "OPEN", "completed": "MERGED"}.get(p.get("status", ""), "CLOSED")
    return {"number": p.get("pullRequestId"), "state": st,
            "title": p.get("title", ""),
            "headRefName": (p.get("sourceRefName") or "").replace("refs/heads/", "", 1),
            "body": p.get("description") or ""}
'
      local _azfp_wi _azfp_ids _azfp_id _azfp_pr _azfp_linked=""
      _azfp_wi="$(az boards work-item show --id "$n" --expand relations $ORG_ARG --output json 2>/dev/null)" || {
        echo "pipeline-vcs: find-pr: could not read work item #$n relations" >&2; exit 1; }
      _azfp_ids="$(printf '%s' "$_azfp_wi" | _az_linked_pr_ids)"
      for _azfp_id in $_azfp_ids; do
        _azfp_pr="$(az repos pr show --id "$_azfp_id" $ORG_ARG --output json 2>/dev/null)" || continue
        [ -n "$_azfp_pr" ] && _azfp_linked="${_azfp_linked:+$_azfp_linked,}$_azfp_pr"
      done
      # Work item links can cross repositories. `pr show --id` has no
      # --repository switch, so verify the target before adopting a linked PR.
      if [ -n "$_azfp_linked" ]; then
        _azfp_linked="$(printf '[%s]' "$_azfp_linked" | python3 -I -c "$_azfp_norm"'
state, repo, project = sys.argv[1:]
def matches(value, obj):
    return value and any(value.casefold() == (obj.get(k) or "").casefold() for k in ("id", "name"))
want = {"open": "OPEN", "merged": "MERGED", "closed": "CLOSED"}.get(state)
for raw in json.load(sys.stdin):
    target = raw.get("repository") or {}
    if not matches(repo, target) or (project and not matches(project, target.get("project") or {})):
        continue
    p = norm(raw)
    if want is None or p["state"] == want:
        print(json.dumps({k: p[k] for k in ("number", "state", "title", "headRefName")}))
' "$state" "$AZURE_REPO" "$(_azure_project)")" || exit 1
      fi
      if [ -n "$_azfp_linked" ]; then
        printf '%s\n' "$_azfp_linked"
        return 0
      fi
      local _azfp_list
      _azfp_list="$(_az_pr_pages "$az_status")" || {
        echo "pipeline-vcs: find-pr: az repos pr list failed" >&2; exit 1; }
      printf '%s' "$_azfp_list" | python3 -I -c "$_azfp_norm"'
json.dump([norm(p) for p in json.load(sys.stdin)], sys.stdout)
' | _vcs_shared_find_pr "$n" "$state"
      ;;
    pr-files)
      # pr-files <id> (#304) -- same contract as github: one changed path
      # per line; a failed fetch exits 1 with no stdout.
      local n="${1:-}"
      _az_require_id pr-files "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az rest GET .../pullRequests/$n/iterations, then .../iterations/<last>/changes (every page)"
        return 0
      fi
      _az_pr_files "$n" || { echo "pipeline-vcs: pr-files: could not fetch the changed files of PR #$n" >&2; exit 1; }
      ;;
    check-pr-body)
      # (#831) The PR description, checked by the shared checker; a failed fetch fails closed.
      local n="${1:-}" _azcb_body
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr show --id $n $ORG_ARG --output json | .description | check for the positive-control list and the AC to test map"
        return 0
      fi
      _azcb_body="$(az repos pr show --id "$n" $ORG_ARG --output json 2>/dev/null | python3 -I -c "
import json, sys
sys.stdout.write(json.load(sys.stdin).get('description') or '')
" 2>/dev/null)" || { echo "pipeline-vcs: check-pr-body: could not fetch the description of PR #$n -- failing closed" >&2; exit 1; }
      printf '%s' "$_azcb_body" | _vcs_shared_check_pr_body
      ;;
    check-pr-files)
      # Forbidden-files merge gate (#304): pr-files output through the same
      # shared matcher github uses. Fails closed on any fetch failure.
      local n="${1:-}"
      _az_require_id check-pr-files "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] pr-files $n | match against forbidden patterns"
        return 0
      fi
      local _azcpf_paths
      _azcpf_paths="$(_az_pr_files "$n")" || {
        echo "pipeline-vcs: check-pr-files: could not fetch the changed files of PR #$n -- failing closed, do not merge" >&2
        exit 1; }
      printf '%s\n' "$_azcpf_paths" | CONFIGURED="$(cfg merge.forbidden_files)" REPLACE="$(cfg merge.forbidden_files_replace)" ALLOW="$(cfg merge.forbidden_files_allow)" _vcs_shared_check_pr_files
      ;;
    check-closing-keyword)
      # check-closing-keyword <pr-id> <work-item-id> (#304). ADO closes a
      # work item through the PR's work-item link plus transitionWorkItems
      # (#298), not a keyword, so this gate is link-based: exit 1 when this
      # PR is linked to work item N and another ACTIVE PR is linked to N too
      # or sits on an issue-N branch. A fetch failure fails open with the
      # talos:closing-keyword-unverified marker (fixed-literal reason), as on
      # github.
      local pr_ref="${1:-}" issue_n="${2:-}"
      _az_require_id check-closing-keyword "$pr_ref" || exit 1
      _az_require_id check-closing-keyword "$issue_n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] check-closing-keyword $pr_ref $issue_n: az repos pr work-item list, then work item $issue_n's linked PRs and az repos pr list --status active ${_az_repo_args[*]}"
        return 0
      fi
      local _azck_linked
      _azck_linked="$(az repos pr work-item list --id "$pr_ref" $ORG_ARG --output json 2>/dev/null | python3 -I -c '
import json, sys
print("yes" if sys.argv[1] in {str(w["id"]) for w in json.load(sys.stdin)} else "no")
' "$issue_n" 2>/dev/null)"
      case "$_azck_linked" in
        no) return 0 ;;
        yes) ;;
        *)
          echo "pipeline-vcs: check-closing-keyword: could not read the work items linked to PR #$pr_ref — skipping check" >&2
          echo "talos:closing-keyword-unverified pr=$pr_ref issue=$issue_n reason=pr-fetch-failed"
          return 0
          ;;
      esac
      local _azck_siblings _azck_rc=0
      _azck_siblings="$(_az_closing_siblings "$pr_ref" "$issue_n")" || _azck_rc=$?
      if [ "$_azck_rc" -ne 0 ] && [ "$_azck_rc" -ne "$_VCS_SIBLINGS_CAPPED" ]; then
        echo "pipeline-vcs: check-closing-keyword: could not fetch the active PRs for work item #$issue_n — skipping sibling check" >&2
        echo "talos:closing-keyword-unverified pr=$pr_ref issue=$issue_n reason=sibling-fetch-failed"
        return 0
      fi
      if [ -z "$_azck_siblings" ]; then
        [ "$_azck_rc" -eq 0 ] || _vcs_shared_siblings_capped "$pr_ref" "$issue_n"
        return 0
      fi
      _vcs_shared_sibling_blocked "$pr_ref" "${_azck_siblings// / #}" \
        "is linked to work item #$issue_n, so completing it closes the item," "unlink work item #$issue_n from this PR"
      exit 1
      ;;
    pr-closes-issue)
      # pr-closes-issue <pr-id> <work-item-id> (#822): ADO closes through the
      # PR's work-item link, so `closes` = the PR is linked to the work item
      # (the same call as check-closing-keyword), `part-of` = it is not.
      # Fail closed: an unreadable link list is exit 2.
      local _pc_n="${1:-}" _pc_issue="${2:-}" _pc_linked
      if ! _vcs_pr_id_numeric "$_pc_n" || ! _vcs_pr_id_numeric "$_pc_issue"; then
        echo "pipeline-vcs: pr-closes-issue: PR and work item ids must be numeric (got '$_pc_n' '$_pc_issue') -- unverified" >&2
        exit 2
      fi
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] pr-closes-issue $_pc_n $_pc_issue: az repos pr work-item list --id $_pc_n"; return 0; }
      _pc_linked="$(az repos pr work-item list --id "$_pc_n" $ORG_ARG --output json 2>/dev/null | python3 -I -c '
import json, sys
print("yes" if sys.argv[1] in {str(w["id"]) for w in json.load(sys.stdin)} else "no")
' "$_pc_issue" 2>/dev/null)"
      case "$_pc_linked" in
        yes) echo closes ;;
        no) echo part-of ;;
        *) _vcs_pr_closes_unreadable "$_pc_n"; exit 2 ;;
      esac
      ;;
    check-epic-acceptance)
      # check-epic-acceptance <id> (#304): the work item's System.Description
      # (HTML) as text through the shared unticked-box scan. A failed fetch,
      # a response that is not a work item, or a description longer than the
      # scan cap exits 1 so the epic sweep never closes the epic.
      local n="${1:-}"
      _az_require_id check-epic-acceptance "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az boards work-item show --id $n $ORG_ARG | System.Description | scan for unticked checkboxes"
        return 0
      fi
      local _azcea_json _azcea_text _azcea_rc=0
      _azcea_json="$(az boards work-item show --id "$n" $ORG_ARG --output json)" || {
        echo "pipeline-vcs: check-epic-acceptance: could not fetch work item #$n -- not closing" >&2
        exit 1; }
      _azcea_text="$(printf '%s' "$_azcea_json" | _ado_description_text 2>/dev/null)" || _azcea_rc=$?
      case "$_azcea_rc" in
        0) ;;
        3)
          # Not scanned at all: one pending item on stdout, so the epic
          # sweep's pending comment never lists nothing.
          echo "pipeline-vcs: check-epic-acceptance: the description of work item #$n is longer than $_VCS_AZURE_SCAN_CAP characters -- not scanned, not closing" >&2
          echo "(description exceeds $_VCS_AZURE_SCAN_CAP characters; not scanned — review manually)"
          exit 1
          ;;
        *) echo "pipeline-vcs: check-epic-acceptance: could not read the description of work item #$n -- not closing" >&2; exit 1 ;;
      esac
      printf '%s' "$_azcea_text" | _epic_acceptance_scan
      ;;
    rerun-ci)
      # rerun-ci <id> (#304): re-queue every failed build-validation policy
      # evaluation -- `az repos pr policy list --id <id>`, then `az repos pr
      # policy queue --id <id> --evaluation-id <eval>` for each Build-type
      # record (policy type 0609b952-1397-4640-95ec-e00a01b2c241) whose
      # status is rejected or broken. A PR with no build policy has no CI to
      # re-queue: exit 2, wait for a human. Any failure exits 1.
      local n="${1:-}"
      _az_require_id rerun-ci "$n" || exit 1
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az repos pr policy queue --id $n --evaluation-id <each failed build policy of PR #$n> $ORG_ARG"
        return 0
      fi
      local _azrc_json _azrc_ids _azrc_id _azrc_count=0
      _azrc_json="$(_az_pr_policies "$n")" || exit 1
      _azrc_ids="$(printf '%s' "$_azrc_json" | python3 -I -c '
import json, re, sys
BUILD = "0609b952-1397-4640-95ec-e00a01b2c241"
builds = [r for r in json.load(sys.stdin)
          if ((r.get("configuration") or {}).get("type") or {}).get("id") == BUILD]
if not builds:
    print("none")
for r in builds:
    if r.get("status") in ("rejected", "broken"):
        if not re.fullmatch(r"[0-9a-fA-F-]{36}", r.get("evaluationId") or ""):
            sys.exit(1)
        print(r["evaluationId"])
' 2>/dev/null)" || { echo "pipeline-vcs: rerun-ci: could not parse the policies of PR #$n" >&2; exit 1; }
      if [ "$_azrc_ids" = "none" ]; then
        echo "pipeline-vcs: rerun-ci: PR #$n has no build-validation policy to re-queue -- not supported, wait for a human" >&2
        exit 2
      fi
      for _azrc_id in $_azrc_ids; do
        az repos pr policy queue --id "$n" --evaluation-id "$_azrc_id" $ORG_ARG --output none || {
          echo "pipeline-vcs: rerun-ci: re-queue of policy evaluation $_azrc_id failed" >&2; exit 1; }
        _azrc_count=$((_azrc_count + 1))
      done
      if [ "$_azrc_count" -eq 0 ]; then
        echo "rerun-ci: no failed build policies found for PR #$n"
      else
        echo "rerun-ci: re-queued $_azrc_count failed build policy evaluation(s) for PR #$n"
      fi
      ;;
    pr-checks-required)
      # pr-checks-required <id> (#318): each merge.required_checks name maps,
      # case-insensitively, to the PR's policy evaluations whose display name
      # (configuration.settings.displayName, else configuration.type.
      # displayName) matches it; several matches take the worst status.
      # PolicyEvaluationStatus: approved and notApplicable ("the policy does
      # not apply to this pull request", so it does not block completion)
      # pass, rejected and broken fail, queued and running are pending, and
      # anything else fails. The records come from _az_pr_evaluations, with
      # includeNotApplicable=true, so a policy whose path filter excludes the
      # PR has a notApplicable record instead of none (#328); a name with no
      # record is still missing (exit 2), never passed. An approved record
      # whose context says it is out of date is pending (#328): the REST
      # reference gives context no schema ("Internal context data"), so
      # context.isExpired true, or a context.lastMergeSourceCommitId other
      # than the PR's lastMergeSourceCommit, is read when present. The exit
      # contract and summary lines are github's, via _eval_required_checks.
      # With merge.required_checks empty (#686) the blocking policies
      # (configuration.isBlocking true) stand in for the list, named by
      # display name, else evaluationId; none at all is pending (exit 2),
      # never a pass. Any fetch or parse failure exits 1.
      # Stuck policy (#764): a Build evaluation that feeds the verdict and is
      # queued with no context.buildId never started a build. The first read
      # requeues it (PATCH .../policy/evaluations/<id>, api-version
      # 7.1-preview.1) and still reports it pending; the once-state is a
      # marker file <state dir>/azure-requeue/pr<N>-<evaluationId>-<source
      # commit>, written only after the PATCH succeeds (a new push gets its
      # own requeue). A later read that finds the marker sends no PATCH and
      # counts the check as failed (`stuck: <name>`, exit 1), so the driver
      # stops waiting. verify.ci_requeue_stuck false, or no resolvable state
      # dir, leaves it plain pending; a failed PATCH exits 1, no marker.
      local n="${1:-}" _required _azpc_json _azpc_norm _azpc_fallback="" _azpc_py
      local _azpc_stuck _azpc_hdr _azpc_proj _azpc_src _azpc_sd _azpc_id _azpc_name _azpc_marker _azpc_org _azpc_fail=""
      local _azpc_ro=""
      case " $* " in *" --no-requeue "*) _azpc_ro=1 ;; esac
      _az_require_id pr-checks-required "$n" || exit 1
      _required="$(cfg merge.required_checks)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az rest --method get --url <org>/<projectId>/_apis/policy/evaluations?artifactId=vstfs:///CodeReview/CodeReviewId/<projectId>/$n&includeNotApplicable=true; evaluate against merge.required_checks, or the PR's blocking policies when it is empty"
        return 0
      fi
      [ -z "$_required" ] && _azpc_fallback=1
      _azpc_json="$(_az_pr_evaluations "$n")" || exit 1
      # One script, two modes: argv[3] is the newline-separated ids of stuck
      # evaluations already requeued once (they count as failed), argv[4]
      # "stuck" prints "<project>\t<source>" and then "<id>\t<name>" for each
      # stuck evaluation that feeds the verdict, instead of the verdicts. After
      # the verdicts of a named list, a line "\t<source>" says that a name with no
      # verdict has no policy at all (#1689): the answer was whole, each of its
      # policies has a readable name and the source commit is known.
      IFS= read -r -d '' _azpc_py <<'TALOS_hQ4vNz8cXp1Rw' || true
import json, re, sys
BUILD = "0609b952-1397-4640-95ec-e00a01b2c241"
GUID = re.compile(r"[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}")
STATUS = {"approved": "pass", "notapplicable": "pass", "rejected": "fail",
          "broken": "fail", "queued": "pending", "running": "pending"}
RANK = {"pass": 0, "pending": 1, "fail": 2}
def is_stuck(r):
    if str(((r.get("configuration") or {}).get("type") or {}).get("id")).lower() != BUILD:
        return False
    if str(r.get("status")).lower() != "queued":
        return False
    ctx = r.get("context")
    bid = ctx.get("buildId") if isinstance(ctx, dict) else None
    return (bid is None or str(bid).strip() == "") and bool(GUID.fullmatch(str(r.get("evaluationId"))))
def out_of_date(r, source):
    ctx = r.get("context")
    if not isinstance(ctx, dict):
        return False
    if str(ctx.get("isExpired")).lower() == "true":
        return True
    seen = ctx.get("lastMergeSourceCommitId")
    return seen is not None and str(seen).lower() != source.lower()
d = json.load(sys.stdin)
fallback = sys.argv[2] == "1"
failed_ids = set(sys.argv[3].split())
stuck_mode = sys.argv[4] == "stuck"
wanted = {x.strip().casefold() for x in sys.argv[1].splitlines() if x.strip()}
if stuck_mode:
    print(d["project"] + "\t" + d["source"])
worst = {}
shown = {}
whole = d["complete"]
for r in d["records"]:
    conf = r.get("configuration") or {}
    if fallback and conf.get("isBlocking") is not True:
        continue
    name = (conf.get("settings") or {}).get("displayName") \
        or (conf.get("type") or {}).get("displayName")
    if fallback and not (isinstance(name, str) and name.strip()):
        name = r.get("evaluationId")
    if not isinstance(name, str) or not name.strip():
        whole = False
        continue
    name = " ".join(name.split())
    key = name.casefold()
    if stuck_mode:
        if is_stuck(r) and (fallback or key in wanted):
            print(r["evaluationId"] + "\t" + name)
        continue
    shown.setdefault(key, name)
    raw = str(r.get("status")).lower()
    status = STATUS.get(raw, "fail")
    if raw == "approved" and out_of_date(r, d["source"]):
        status = "pending"
    if r.get("evaluationId") in failed_ids:
        status = "fail"
    if RANK[status] >= RANK[worst.get(key, "pass")]:
        worst[key] = status
if fallback:
    for key in worst:
        print(shown[key] + "\t" + worst[key])
    sys.exit(0)
for req in sys.argv[1].splitlines():
    req = req.strip()
    if req and req.casefold() in worst:
        print(req + "\t" + worst[req.casefold()])
if whole and d["source"] and not stuck_mode:
    print("\t" + d["source"])
TALOS_hQ4vNz8cXp1Rw
      if [ "$(cfg verify.ci_requeue_stuck | tr '[:upper:]' '[:lower:]')" != "false" ]; then
        . "$SCRIPT_DIR/pipeline-paths.sh"
        _azpc_sd="$(_talos_state_dir 2>/dev/null)" || _azpc_sd=""
        _azpc_stuck="$(printf '%s' "$_azpc_json" | python3 -I -c "$_azpc_py" "$_required" "$_azpc_fallback" "" stuck 2>/dev/null)" || {
          echo "pipeline-vcs: pr-checks-required: could not parse the policies of PR #$n" >&2; exit 1; }
        _azpc_hdr="$(printf '%s\n' "$_azpc_stuck" | sed -n 1p)"
        _azpc_proj="${_azpc_hdr%%$'\t'*}"
        _azpc_src="${_azpc_hdr#*$'\t'}"
        # No state dir: no marker could be kept, so never requeue (no loop).
        [ -n "$_azpc_sd" ] || _azpc_stuck=""
        while IFS=$'\t' read -r _azpc_id _azpc_name; do
          [ -n "$_azpc_id" ] || continue
          _azpc_marker="$_azpc_sd/azure-requeue/pr$n-$_azpc_id-$_azpc_src"
          if [ -f "$_azpc_marker" ]; then
            echo "pr-checks-required: stuck: $_azpc_name (queued without a build after one requeue)" >&2
            _azpc_fail="$_azpc_fail $_azpc_id"
            continue
          fi
          [ -z "$_azpc_ro" ] || continue   # --no-requeue: stays pending
          _azpc_org="$(_azure_org)" || {
            echo "pipeline-vcs: pr-checks-required: needs the organization (vcs.azure.org_url)" >&2; exit 1; }
          az rest --method patch --resource "$ADO_RESOURCE" \
            --url "$_azpc_org/$_azpc_proj/_apis/policy/evaluations/$_azpc_id?api-version=7.1-preview.1" >/dev/null || {
            echo "pipeline-vcs: pr-checks-required: requeue of policy evaluation $_azpc_id failed" >&2; exit 1; }
          mkdir -p "$_azpc_sd/azure-requeue" && : > "$_azpc_marker" || {
            echo "pipeline-vcs: pr-checks-required: could not record the requeue of policy evaluation $_azpc_id" >&2; exit 1; }
          echo "pr-checks-required: requeued stuck policy evaluation $_azpc_id ($_azpc_name)" >&2
        done < <(printf '%s\n' "$_azpc_stuck" | sed 1d)
      fi
      _azpc_norm="$(printf '%s' "$_azpc_json" | python3 -I -c "$_azpc_py" "$_required" "$_azpc_fallback" "$_azpc_fail" "" 2>/dev/null)" || {
        echo "pipeline-vcs: pr-checks-required: could not parse the policies of PR #$n" >&2; exit 1; }
      if [ -n "$_azpc_fallback" ]; then
        if [ -z "$_azpc_norm" ]; then
          echo "pr-checks-required: pending or missing: no blocking policy evaluations on PR #$n" >&2
          exit 2
        fi
        _required="$(printf '%s\n' "$_azpc_norm" | cut -f1)"
      fi
      local _rc=0
      printf '%s\n' "$_azpc_norm" | _eval_required_checks "$_required" || _rc=$?
      # Azure lists a policy evaluation from the PR's creation on (#1689).
      [ "$_rc" -ne 2 ] || _vcs_say_missing "$(printf '%s\n' "$_azpc_norm" | awk -F'\t' '$1 == "" { print $2 }')" \
        "$(printf '%s\n' "$_azpc_norm" | _vcs_absent_checks "$_required")"
      return "$_rc"
      ;;
    ref-checks-required)
      # ref-checks-required <sha|branch> (#928): a branch resolves through
      # refs?filter=heads/<branch>, to the record named exactly refs/heads/<branch>
      # (the filter is a prefix match; none is exit 3). Then the commit's latest
      # statuses: each merge.required_checks name matches context.name or
      # genre/name, case-insensitively, and several matches take the worst.
      # succeeded passes; failed and error fail; pending and notSet are pending;
      # notApplicable is skipping (pending); anything else fails. Any failed or
      # unparseable read exits 3 (_vcs_ref_fail), never a pass.
      local _ark_ref="${1:-}" _ark_required _ark_gb _ark_raw _ark_sha _ark_tbl
      _vcs_ref_valid "$_ark_ref" || _vcs_ref_fail "not a sha or a valid branch name"
      _ark_required="$(cfg merge.required_checks)"
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] az rest GET <git base>/refs?filter=heads/<branch>&api-version=7.1 (a branch only); az rest GET <git base>/commits/<sha>/statuses?latestOnly=true&api-version=7.1; evaluate against merge.required_checks"
        return 0
      fi
      _ark_gb="$(_azure_git_base)" || _vcs_ref_fail "needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)"
      if _vcs_ref_is_sha "$_ark_ref"; then
        _ark_sha="$_ark_ref"
      else
        _ark_raw="$(az rest --method get --resource "$ADO_RESOURCE" \
          --url "$_ark_gb/refs?filter=heads/$(_gh_urlenc "$_ark_ref")&api-version=7.1")" || _vcs_ref_fail "could not resolve $_ark_ref"
        _ark_sha="$(printf '%s' "$_ark_raw" | python3 -I -c '
import json, sys
refs = json.load(sys.stdin)["value"]
if not isinstance(refs, list):
    sys.exit(1)
for r in refs:
    if isinstance(r, dict) and r.get("name") == "refs/heads/" + sys.argv[1]:
        print(str(r.get("objectId") or "").lower())
        break
' "$_ark_ref" 2>/dev/null)" || _vcs_ref_fail "could not parse the refs of $_ark_ref"
        [ -n "$_ark_sha" ] || _vcs_ref_fail "could not resolve $_ark_ref (no refs/heads/$_ark_ref)"
        _vcs_ref_is_sha "$_ark_sha" || _vcs_ref_fail "could not parse the refs of $_ark_ref (no sha)"
      fi
      _ark_raw="$(az rest --method get --resource "$ADO_RESOURCE" \
        --url "$_ark_gb/commits/$_ark_sha/statuses?latestOnly=true&api-version=7.1")" || _vcs_ref_fail "could not read the statuses of $_ark_sha"
      _ark_tbl="$(printf '%s' "$_ark_raw" | python3 -I -c '
import json, sys
STATE = {"succeeded": "pass", "failed": "fail", "error": "fail", "pending": "pending",
         "notset": "pending", "notapplicable": "skipping"}
RANK = {"pass": 0, "skipping": 1, "pending": 1, "fail": 2}
statuses = json.load(sys.stdin)["value"]
if not isinstance(statuses, list) or not all(isinstance(s, dict) for s in statuses):
    sys.exit(1)
worst = {}
for s in statuses:
    ctx = s.get("context") if isinstance(s.get("context"), dict) else {}
    name, genre = ctx.get("name"), ctx.get("genre")
    if not isinstance(name, str) or not name.strip():
        continue
    keys = {name.casefold()}
    if isinstance(genre, str) and genre.strip():
        keys.add((genre + "/" + name).casefold())
    state = STATE.get(str(s.get("state")).casefold(), "fail")
    url = s.get("targetUrl") if isinstance(s.get("targetUrl"), str) else ""
    for k in keys:
        if k not in worst or RANK[state] > RANK[worst[k][0]]:
            worst[k] = (state, url)
for req in sys.argv[1].splitlines():
    req = req.strip()
    if req and req.casefold() in worst:
        state, url = worst[req.casefold()]
        print("\t".join([req, state, "0", " ".join(url.split())]))
' "$_ark_required" 2>/dev/null)" || _vcs_ref_fail "could not parse the statuses of $_ark_sha"
      _vcs_ref_checks_judge "$_ark_required" "$_ark_tbl"
      ;;
    *) echo "pipeline-vcs: unknown verb: $verb" >&2; exit 1 ;;
  esac
}

# ─────────────────────────────────────────────────────────────────────────────
# FILE MODE ADAPTER
#   Work items are markdown checklist items in a local file.
#   Format:  - [ ] Title text <!-- id: N -->
#            (indented lines are the detail block)
#   IDs are auto-assigned on first list-issues call.
# ─────────────────────────────────────────────────────────────────────────────
# Read one complete SHA-bound status table. A duplicate check cannot turn a
# failure into a pass by appending a second row. Never follow a link into a
# checkout or print arbitrary file contents on a parse failure.
_vcs_file_checks() {
  local dir
  dir="$(git rev-parse --git-common-dir 2>/dev/null)" || _vcs_ref_fail "could not read the git directory"
  python3 -I - "$dir/talos-checks" "$1" <<'PY'
import os, stat, sys
states = ("pass", "fail", "pending", "skipping", "cancel")
seen = set()
try:
    directory = os.open(sys.argv[1], os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    fd = os.open(sys.argv[2] + ".tsv", os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW,
                 dir_fd=directory)
    if not stat.S_ISREG(os.fstat(fd).st_mode):
        raise OSError()
    with os.fdopen(fd, encoding="utf-8") as f:
        for line in f:
            if not line.strip():
                continue
            cols = line.rstrip("\n").split("\t")
            if (len(cols) != 4 or not cols[0].strip() or cols[1] not in states
                    or cols[0] in seen or "\0" in line):
                raise ValueError()
            seen.add(cols[0])
            print(line, end="")
except FileNotFoundError:
    pass  # no evidence yet
except (OSError, ValueError) as e:
    why = "parse" if isinstance(e, ValueError) else "read"
    print("pipeline-vcs: ref-checks-required: could not %s check evidence" % why, file=sys.stderr)
    sys.exit(3)
PY
}

# A hosted PR with file CI uses only the review adapter's head lookup.
# Fence the evidence read with fresh, uncached head reads, including on
# each --wait poll. Never substitute a branch tip or a hosted CI result.
_vcs_file_pr_checks() {
  local sha after table rc TALOS_PASS_CACHE=""
  _vcs_pr_id_numeric "${ARGS[0]-}" || return 2
  if [ "$DRY_RUN" = true ]; then
    echo "[dry-run] pr-head ${ARGS[0]}; read talos-checks/<head>.tsv; recheck pr-head"
    return 0
  fi
  sha="$(VERB=pr-head _vcs_dispatch_provider)" && _vcs_ref_is_sha "$sha" || return 2
  table="$(_vcs_file_checks "$sha")" || return 2
  after="$(VERB=pr-head _vcs_dispatch_provider)" && [ "$sha" = "$after" ] || {
    echo 'pipeline-vcs: PR head changed or unreadable; checks unverified' >&2
    return 2
  }
  if [ "$VERB" = pr-checks-required ]; then
    _vcs_ref_checks_judge "$(cfg merge.required_checks)" "$table" >/dev/null
    rc=$?
    return $((rc - _VCS_REF_JUDGED))
  fi
  [ -n "$table" ] || return 8
  printf '%s\n' "$table"
  printf '%s\n' "$table" | awk -F'\t' '
    $2 == "fail" || $2 == "cancel" { failed=1 }
    $2 == "pending" || $2 == "skipping" { pending=1 }
    END { exit failed ? 1 : (pending ? 8 : 0) }'
}

_file() {
  local verb="$1"; shift

  # Resolve the plan file path relative to the caller's working directory
  case "$FILE_PATH" in
    /*) : ;;                                       # already absolute
    *)  FILE_PATH="$(pwd)/$FILE_PATH" ;;
  esac

  # Delegate all file operations to an inline Python script
  DRY_RUN_FLAG=""
  [ "$DRY_RUN" = "true" ] && DRY_RUN_FLAG="--dry-run"

  case "$verb" in
    create-pr)
      echo "file mode: no PR created — developer should commit to branch and record it via comment-issue" >&2
      return 0
      ;;
    merge-pr)
      echo "file mode: no PR to merge — orchestrator should close-issue directly after verifying the branch" >&2
      return 0
      ;;
    ready-pr|draft-pr|pr-is-draft|pr-ci-runs|pr-closes-issue)
      # (#332, #822) No PR concept in file mode: exit 2 (unverified), nothing on stdout.
      _vcs_draft_unsupported "$verb" file
      ;;
    update-branch)
      # update-branch (#289) — no PR concept in file mode. Exit 2; caller skips.
      echo "file mode: update-branch not applicable in file mode" >&2
      exit 2
      ;;
    current-user)
      # No identity in file mode: nothing printed, exit 1 (not resolved).
      exit 1
      ;;
    assign-pr) # PARITY-EXCEPTION: local-only by design (no PRs)
      echo "file mode: assign-pr not applicable — no PRs in file mode" >&2
      return 0
      ;;
    issue-assignees|unassign-issue|list-assignees)
      # No assignees in file mode (#560): exit 2, nothing on stdout.
      echo "file mode: $verb not applicable in file mode" >&2
      exit 2
      ;;
    list-default-commits|list-regresses)
      # The scoreboard's reads (#800) have no file-mode source: exit 1, one note,
      # so the scoreboard shows the column as unknown rather than 0.
      echo "pipeline-vcs: $verb: not available for provider file (no commits or PR bodies to read)" >&2
      exit 1
      ;;
    diff-pr|pr-checks|list-prs|view-pr|find-pr|check-pr-files|check-pr-body|pr-files|rerun-ci|check-closing-keyword|check-epic-acceptance)
      # rerun-ci --sha (#950) must not look like a started re-run: exit 1.
      if [ "$verb" = "rerun-ci" ] && [ -n "$_MERGE_SHA" ]; then
        echo "pipeline-vcs: rerun-ci --sha: not supported for provider file" >&2
        return 1
      fi
      echo "file mode: $verb not applicable in file mode" >&2
      return 0
      ;;
    pr-checks-required)
      # Fail closed, not open (#205) -- see the matching comment in _gitlab.
      echo "pipeline-vcs: pr-checks-required: not supported for provider file (fail closed)" >&2
      return 1
      ;;
    ref-checks-required)
      # ref-checks-required <sha|branch> (#928): `git rev-parse --verify` peels
      # the ref to a commit (unresolvable: exit 3). The states are the file
      # <git-common-dir>/talos-checks/<sha>.tsv, one pr-checks-shaped line per
      # check (name TAB pass|fail|pending|skipping|cancel TAB elapsed TAB url);
      # nothing in Talos writes it yet. No file: every check is missing (exit 2).
      # An unreadable file or a malformed line exits 3 (_vcs_ref_fail).
      local _frk_ref="${1:-}" _frk_required _frk_sha _frk_tbl
      _vcs_ref_valid "$_frk_ref" || _vcs_ref_fail "not a sha or a valid branch name"
      _frk_required="$(cfg merge.required_checks)"
      [ "$DRY_RUN" = "true" ] && { echo "[dry-run] git rev-parse --verify <ref>^{commit}; read <git-common-dir>/talos-checks/<sha>.tsv; evaluate against merge.required_checks"; return 0; }
      _frk_sha="$(git rev-parse --verify --quiet "$_frk_ref^{commit}" 2>/dev/null)" || _vcs_ref_fail "could not resolve $_frk_ref"
      _vcs_ref_is_sha "$_frk_sha" || _vcs_ref_fail "could not resolve $_frk_ref (not a 40-character sha)"
      _frk_tbl="$(_vcs_file_checks "$_frk_sha")" || return 3
      _vcs_ref_checks_judge "$_frk_required" "$_frk_tbl"
      ;;
    pr-mergeable)
      # No PR concept in file mode; report UNKNOWN (exit 2) rather than a
      # bare 0 so callers that switch on this verb's stdout never mistake
      # "not applicable" for MERGEABLE.
      echo "file mode: pr-mergeable not applicable in file mode" >&2
      echo UNKNOWN
      exit 2
      ;;
    checkout-pr)
      echo "file mode: checkout-pr not applicable — use 'git checkout <branch>'" >&2
      return 0
      ;;
    approve-pr)
      echo "file mode: approve-pr not applicable — no PR review in file mode" >&2
      return 0
      ;;
    label-issue|label-pr)
      # Labels are not tracked in file mode — pipeline state is the checkbox
      echo "file mode: label tracking not applicable (pipeline state = checkbox)" >&2
      return 0
      ;;
    create-issue)
      local ci_title="$1"
      # --label args are ignored in file mode (state = checkbox)
      if [ "$DRY_RUN" = "true" ]; then
        echo "[dry-run] file: would append '- [ ] ${ci_title}' to ${FILE_PATH}"
        return 0
      fi
      touch "$FILE_PATH"
      FILE_PATH="$FILE_PATH" python3 -I - "$ci_title" <<'PYEOF'
import sys, re, os

title = sys.argv[1]
plan_path = os.environ['FILE_PATH']

try:
    with open(plan_path) as f:
        content = f.read()
except FileNotFoundError:
    content = ''

ids = [int(m.group(1)) for m in re.finditer(r'<!-- id: (\d+) -->', content)]
new_id = (max(ids) if ids else 0) + 1

line = f'\n- [ ] {title} <!-- id: {new_id} -->\n'
with open(plan_path, 'a') as f:
    f.write(line)

print(new_id)
PYEOF
      ;;
    *)
      # Delegate to Python for all file-mutation verbs
      FILE_PATH="$FILE_PATH" NO_COMMENT="${_TALOS_NO_COMMENT:-}" python3 -I - "$verb" $DRY_RUN_FLAG "$@" <<'PYEOF'
import sys, re, os, json, shutil, tempfile

verb = sys.argv[1]
dry_run = '--dry-run' in sys.argv
args = [a for a in sys.argv[2:] if a != '--dry-run']

plan_path = os.environ['FILE_PATH']

# ── Helpers ──────────────────────────────────────────────────────────────────

_ITEM_RE = re.compile(
    r'^(?P<indent>\s*)- \[(?P<check>[ x])\] (?P<title>[^<\n]+?)(?:\s*<!-- id: (?P<id>\d+) -->)?\s*$'
)

def load_file():
    try:
        with open(plan_path) as f:
            return f.read()
    except FileNotFoundError:
        print(f"pipeline-vcs: file not found: {plan_path}", file=sys.stderr)
        sys.exit(1)

def save_file(content):
    if dry_run:
        print(f"[dry-run] would write {plan_path}:")
        for i, line in enumerate(content.splitlines()[:10], 1):
            print(f"  {i}: {line}")
    else:
        # Encode BEFORE anything is opened (#453): an argv byte that is not valid
        # UTF-8 is a surrogate here, and writing it after open(..., 'w') used to
        # leave the plan at 0 bytes. Then write a temp file beside the plan and
        # replace it, so a failed write cannot leave a half-written plan either.
        try:
            data = content.encode('utf-8')
        except UnicodeEncodeError:
            print(f"pipeline-vcs: {verb}: the text is not valid UTF-8; {plan_path} left unchanged", file=sys.stderr)
            sys.exit(1)
        real_path = os.path.realpath(plan_path)
        tmp_path = None
        try:
            # mkstemp: an unpredictable name, created O_EXCL with mode 0600.
            fd, tmp_path = tempfile.mkstemp(prefix='.plan-', suffix='.tmp', dir=os.path.dirname(real_path))
            with os.fdopen(fd, 'wb') as f:
                f.write(data)
            shutil.copymode(real_path, tmp_path)
            os.replace(tmp_path, real_path)
        except OSError as exc:
            if tmp_path:
                try:
                    os.unlink(tmp_path)
                except OSError:
                    pass
            print(f"pipeline-vcs: {verb}: could not write {plan_path}: {exc}", file=sys.stderr)
            sys.exit(1)

def parse_items(content):
    """Return list of dicts: {id, title, checked, line_idx, detail_lines: [(idx, text)]}"""
    lines = content.split('\n')
    items = []
    i = 0
    while i < len(lines):
        m = _ITEM_RE.match(lines[i])
        if m:
            item_indent = m.group('indent')
            item = {
                'id':       m.group('id'),
                'title':    m.group('title').strip(),
                'checked':  m.group('check') == 'x',
                'line_idx': i,
                'detail_lines': [],
            }
            j = i + 1
            while j < len(lines):
                detail = lines[j]
                # Detail block: indented more than the item, or blank line with more content after
                if detail == '' or (detail.startswith(item_indent + '  ') and not _ITEM_RE.match(detail)):
                    item['detail_lines'].append((j, detail))
                    j += 1
                else:
                    break
            items.append(item)
            i = j
        else:
            i += 1
    return items

# A comment/resolution body is free text from an agent. A body line shaped like
# a checklist item would parse as a plan item -- adding one (`- [ ]`) or making
# a finished one (`- [x]`) -- so its `[` is escaped (`- \[ ] x`, which markdown
# still renders as a box) before it is written (#449).
_BODY_BOX_RE = re.compile(r'^(\s*[-*+]\s+)\[([ xX])\]')

def detail_lines_for(indent, text):
    """Indent every line of a free-text body into an item's detail block."""
    # The plan file is read back with universal newlines, so a lone \r (or \r\n)
    # in the body becomes a line break there: split on every one of them.
    text = text.replace('\r\n', '\n').replace('\r', '\n')
    return [indent + _BODY_BOX_RE.sub(r'\1\\[\2]', ln) for ln in text.split('\n')]

def ensure_ids(content):
    """Assign <!-- id: N --> to any item that lacks one. Returns updated content."""
    lines = content.split('\n')
    items = parse_items(content)
    # Find highest existing id
    max_id = max((int(it['id']) for it in items if it['id']), default=0)
    changed = False
    for item in items:
        if not item['id']:
            max_id += 1
            # Insert id comment into the line
            lines[item['line_idx']] = lines[item['line_idx']].rstrip() + f' <!-- id: {max_id} -->'
            changed = True
    return '\n'.join(lines) if changed else content, changed

def find_item(items, id_str):
    for it in items:
        if it['id'] == id_str:
            return it
    print(f"pipeline-vcs: no item with id {id_str} in {plan_path}", file=sys.stderr)
    sys.exit(1)

# ── Verb dispatch ─────────────────────────────────────────────────────────────

if verb == 'list-issues':
    content = load_file()
    content, changed = ensure_ids(content)
    if changed:
        save_file(content)
    items = parse_items(content)
    open_items = [it for it in items if not it['checked']]
    # Output as JSON array
    print(json.dumps([{'id': it['id'], 'title': it['title']} for it in open_items], indent=2))

elif verb == 'view-issue':
    n = args[0]
    for flag in ('--spec', '--since-stage'):
        if flag in args:
            # --spec (#201) and --since-stage (#548) are GitHub-only compact
            # forms; fall back to the plain full view rather than silently
            # ignoring the flag.
            print("pipeline-vcs: view-issue %s: not implemented for provider 'file' -- falling back to full view-issue" % flag, file=sys.stderr)
    content = load_file()
    content, changed = ensure_ids(content)
    if changed:
        save_file(content)
    items = parse_items(content)
    item = find_item(items, n)
    lines = content.split('\n')
    print(f"id: {item['id']}")
    print(f"title: {item['title']}")
    print(f"status: {'closed' if item['checked'] else 'open'}")
    if item['detail_lines']:
        print("detail:")
        for _, dl in item['detail_lines']:
            print(f"  {dl}")

elif verb == 'comment-issue':
    n, body = args[0], '\n'.join(args[1:]) if len(args) > 1 else (args[1] if len(args) > 1 else '')
    # Handle body as single arg or joined args
    body = args[1] if len(args) >= 2 else ''
    content = load_file()
    content, _ = ensure_ids(content)
    items = parse_items(content)
    item = find_item(items, n)
    lines = content.split('\n')
    # Determine indent (2 spaces more than item indent)
    item_line = lines[item['line_idx']]
    item_indent = len(item_line) - len(item_line.lstrip())
    detail_indent = ' ' * (item_indent + 2)
    # Insert comment lines after the last detail line (or right after item)
    insert_after = item['detail_lines'][-1][0] if item['detail_lines'] else item['line_idx']
    # Format body lines with detail indent
    comment_lines = detail_lines_for(detail_indent, body)
    for offset, cl in enumerate(comment_lines):
        lines.insert(insert_after + 1 + offset, cl)
    if dry_run:
        print(f"[dry-run] would append to item #{n} in {plan_path}:")
        for cl in comment_lines[:5]:
            print(f"  {cl}")
    else:
        save_file('\n'.join(lines))
        print(f"Commented on item #{n}")

elif verb == 'close-issue':
    n = args[0]
    body = args[1] if len(args) >= 2 else 'resolved'
    content = load_file()
    content, _ = ensure_ids(content)
    items = parse_items(content)
    item = find_item(items, n)
    lines = content.split('\n')
    # Check the box
    lines[item['line_idx']] = lines[item['line_idx']].replace('- [ ]', '- [x]', 1)
    # Append resolution note
    item_indent = len(lines[item['line_idx']]) - len(lines[item['line_idx']].lstrip())
    # --no-comment (#1633): tick the box, add no note.
    note_lines = [] if os.environ.get('NO_COMMENT') else detail_lines_for(' ' * (item_indent + 2), f'resolved: {body}')
    insert_after = item['detail_lines'][-1][0] if item['detail_lines'] else item['line_idx']
    lines[insert_after + 1:insert_after + 1] = note_lines
    if dry_run:
        appended = f" and append: {note_lines[0]}" if note_lines else " (--no-comment)"
        print(f"[dry-run] would close item #{n} in {plan_path}{appended}")
    else:
        save_file('\n'.join(lines))
        print(f"Closed item #{n}")

else:
    print(f"pipeline-vcs: unknown verb in file mode: {verb}", file=sys.stderr)
    sys.exit(1)
PYEOF
      ;;
  esac
}

# ── Comment-body normalisation ────────────────────────────────────────────────
# `comment-issue` / `comment-pr` take the body POSITIONALLY, but four lines above
# in the verb list `create-issue` / `create-pr` take a body *file*. That
# inconsistency is a trap: an agent composing a multi-KB markdown verdict
# reaches for `--body-file` by analogy — with this script's own siblings, and
# with `gh` — and the provider branches took "$2" as the body verbatim. The
# result was `gh issue comment N --body "--body-file"`: a comment whose entire
# content is the literal flag, the real verdict discarded, and exit 0.
#
# Silent, so it survives until someone audits comment content. Three verdicts
# were lost in a single pipeline run before it was noticed. Wanting a file is
# also legitimate rather than lazy — long markdown is hostile as a shell
# argument, and a body containing raw URLs can be refused outright by a
# permission rule, leaving a file as the only route.
#
# So accept both spellings, and refuse a body that is still a bare flag instead
# of posting it. Applied before dispatch, so every provider inherits it.
# Body text for `--body-file -` (#342). A closed fd 0 would make "$(cat)" read its
# own pipe and hang, and a terminal would wait for a human: both are an error.
_TALOS_STDIN_BODY=""
_read_stdin_body() {
  if [ -t 0 ] || ! { : 3<&0; } 2>/dev/null; then
    echo "pipeline-vcs: $VERB --body-file -: stdin is closed or a terminal; pipe the text in (heredoc)" >&2
    exit 1
  fi
  _TALOS_STDIN_BODY="$(cat)"
}
_TALOS_COMMENT_MAX=65536   # GitHub rejects longer comment bodies; cap every provider
# The body reaches `gh` / curl as ONE argument, and Linux caps a single argument
# (or environment string) at 128 KiB = 131072 bytes (MAX_ARG_STRLEN), failing the
# exec with "Argument list too long" where macOS has no such cap. 65536
# characters can be 262144 bytes of UTF-8, so the body is also capped by bytes,
# below that limit. Both caps are checked on stdin/file text, before any exec.
_TALOS_BODY_MAX_BYTES=120000

# edit-pr-body <pr> --body-file <path|-> (#455). Every provider with PRs (the
# others exit 2 `not implemented`, as upsert-pr-comment does); the body comes ONLY
# from --body-file (a path, or stdin with `-`), never a positional, so it never
# sits inside shell quotes. Usage errors exit 2 before any body is read. The
# comment block below then reads the file, applies both size caps and the
# placeholder guard, and rewrites ARGS to `<pr> <body>` for the adapters.
if [ "$VERB" = "edit-pr-body" ]; then
  _epb_usage="Usage: edit-pr-body <pr> --body-file <path|->"
  case "$PROVIDER" in
    github|github-api|gitlab|azure) ;;
    *)
      echo "pipeline-vcs: edit-pr-body: not implemented for provider '$PROVIDER'" >&2
      exit 2
      ;;
  esac
  case "${ARGS[0]-}" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: edit-pr-body: <pr> must be a number (got '${ARGS[0]-}'); $_epb_usage" >&2
      exit 2
      ;;
  esac
  if [ "${#ARGS[@]}" -eq 2 ] && [ "${ARGS[1]}" = "--body-file" ]; then
    echo "pipeline-vcs: edit-pr-body: --body-file needs a value; $_epb_usage" >&2
    exit 2
  fi
  if [ "${#ARGS[@]}" -ne 3 ] || [ "${ARGS[1]}" != "--body-file" ]; then
    echo "pipeline-vcs: edit-pr-body: the body comes only from --body-file <path|->; $_epb_usage" >&2
    exit 2
  fi
  unset _epb_usage
fi
case "$VERB" in
  comment-issue|comment-pr|edit-pr-body)
    # A positional "-" is NOT stdin (#449): it would post a one-character
    # comment, exit 0 and lose the hand-off text (it happened on #349). The
    # stdin form is `--body-file -`. Checked on the raw arguments, before the
    # `--body-file -` rewrite below, so a stdin body that is itself "-" is fine.
    if [ "${ARGS[1]-}" = "-" ] || { [ "${ARGS[1]-}" = "--body" ] && [ "${ARGS[2]-}" = "-" ]; }; then
      echo "pipeline-vcs: $VERB: a body of exactly '-' is not stdin; use: $VERB <number> --body-file - (text on stdin). Nothing posted." >&2
      exit 1
    fi
    _bp_from_file=0
    if [ "${#ARGS[@]}" -ge 3 ]; then
      case "${ARGS[1]}" in
        --body-file)
          _bp_from_file=1
          # "--body-file -" reads the body from stdin (#342): the route for text
          # that must never sit inside shell quotes (heredoc on stdin). Same
          # trailing-newline trimming as a file read below.
          if [ "${ARGS[2]}" = "-" ]; then
            _read_stdin_body
            ARGS=("${ARGS[0]}" "$_TALOS_STDIN_BODY")
          # A UTF-8 character is at most 4 bytes, so a file over 4x the
          # character cap cannot fit; refuse it without reading it (#306).
          elif [ -r "${ARGS[2]}" ] && [ "$(wc -c < "${ARGS[2]}")" -gt $((4 * _TALOS_COMMENT_MAX)) ]; then
            echo "pipeline-vcs: $VERB: body is longer than $_TALOS_COMMENT_MAX characters (GitHub's comment limit); nothing posted." >&2
            exit 1
          elif [ -r "${ARGS[2]}" ]; then
            ARGS=("${ARGS[0]}" "$(cat "${ARGS[2]}")")
          else
            echo "pipeline-vcs: $VERB --body-file: cannot read '${ARGS[2]}'" >&2
            exit 1
          fi
          ;;
        --body)
          ARGS=("${ARGS[0]}" "${ARGS[2]}")
          ;;
      esac
    fi
    case "${ARGS[1]-}" in
      --*)
        echo "pipeline-vcs: $VERB: body looks like a flag ('${ARGS[1]}'), not comment text." >&2
        echo "              Usage: $VERB <number> <body>            # body is POSITIONAL" >&2
        echo "              or:    $VERB <number> --body-file <path>" >&2
        exit 1
        ;;
    esac
    # Bare readable path guard (#94, #721): an agent that writes a verdict to a
    # file and passes the path positionally gets a one-line path as the comment,
    # exits 0, and never notices. Detect and reject so --body-file is used instead.
    # Relative paths count (the role prompts use .talos/<name>.body). The check
    # needs a single line with no whitespace that names a readable regular file,
    # so a body that merely looks path-like but is not a file on this machine is
    # posted as literal text (no over-rejection). A --body-file / stdin body is
    # file content, never a path argument, so it is not checked.
    if [ "$_bp_from_file" -eq 0 ] && [ -f "${ARGS[1]-}" ] && [ -r "${ARGS[1]-}" ]; then
      case "${ARGS[1]}" in
        *[[:space:]]*) ;;
        *)
          echo "pipeline-vcs: $VERB: body looks like a file path ('${ARGS[1]}'), not comment text." >&2
          echo "pipeline-vcs:   Use --body-file to post a file:" >&2
          printf 'pipeline-vcs:     bash scripts/pipeline-vcs.sh %s %s --body-file %s\n' \
            "$VERB" "${ARGS[0]}" "${ARGS[1]}" >&2
          exit 1
          ;;
      esac
    fi
    unset _bp_from_file
    # Unsubstituted template placeholder guard (#306): the stage-comment recipe
    # renders templates/comments/*.md with string.Template, and a variable the
    # agent forgot to export used to survive as a literal `${HEADER}` in a public
    # comment -- no role attribution, and readers keyed on the `**Agent:**`
    # header miss it. Refuse such a body before any provider sees it.
    #
    # The variable names are derived from the templates themselves (the shipped
    # copy next to this script plus the project's comments.templates_dir), so
    # the list cannot drift; the shipped names are also built in, so the guard
    # still holds when neither directory resolves. Only those names count: `$5`,
    # `${foo}`, `$PATH` are ordinary text. Matched fence pairs and inline code
    # spans are skipped -- templates never place a variable in code, and a
    # comment *about* a placeholder quotes it that way. An unclosed fence exempts
    # nothing. A body over $_TALOS_COMMENT_MAX characters is refused before the
    # scan (exit 3), and the scan is a single linear pass: no regex backtracks
    # across backticks, and inline code is found by walking backtick runs once.
    if [ "${#ARGS[@]}" -ge 2 ]; then
      _ph_left="$(printf '%s' "${ARGS[1]}" | _TALOS_COMMENT_MAX="$_TALOS_COMMENT_MAX" _TALOS_BODY_MAX_BYTES="$_TALOS_BODY_MAX_BYTES" python3 -I -c '
import glob, os, re, sys
TOKEN = re.compile(r"\$(?:(\$)|\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))")
FENCE = re.compile(r"\s{0,3}(`{3,}|~{3,})")
RUN = re.compile(r"`+")
def names(text):
    return {m.group(2) or m.group(3) for m in TOKEN.finditer(text) if not m.group(1)}
def strip_code(line):
    # A run of k backticks opens a span closed by the next run of exactly k;
    # an unmatched run is literal text. Each per-length cursor only moves
    # forward, so the whole line costs O(len(line)).
    runs = [m.span() for m in RUN.finditer(line)]
    by_len, cursor = {}, {}
    for i, (s, e) in enumerate(runs):
        by_len.setdefault(e - s, []).append(i)
    out, pos, i = [], 0, 0
    while i < len(runs):
        k = runs[i][1] - runs[i][0]
        same, c = by_len[k], cursor.get(k, 0)
        while c < len(same) and same[c] <= i:
            c += 1
        cursor[k] = c
        if c < len(same):
            out.append(line[pos:runs[i][0]])
            pos, i = runs[same[c]][1], same[c] + 1
        else:
            i += 1
    out.append(line[pos:])
    return "".join(out)
raw = sys.stdin.buffer.read()
body = raw.decode("utf-8", errors="replace")
if len(body) > int(os.environ["_TALOS_COMMENT_MAX"]):
    sys.exit(3)
if len(raw) > int(os.environ["_TALOS_BODY_MAX_BYTES"]):
    sys.exit(4)
# Variables of the shipped templates/comments/*.md (#306 fallback).
known = {"ATTENTION_REPORT", "BLOCKED_BY", "DETAILS", "HEADER", "PR", "SUMMARY", "VERDICT"}
for d in sys.argv[1:]:
    for path in glob.glob(os.path.join(d, "*.md")):
        try:
            with open(path, encoding="utf-8") as f:
                known |= names(f.read())
        except (OSError, UnicodeDecodeError) as e:
            print("pipeline-vcs: placeholder guard: skipping unreadable template %s (%s)" % (path, type(e).__name__), file=sys.stderr)
prose, fence, held = [], None, []
for line in body.splitlines():
    if fence is None:
        m = FENCE.match(line)
        if m:
            fence, held = m.group(1), [line]
        else:
            prose.append(line)
    else:
        held.append(line)
        m = FENCE.match(line)
        if m and m.group(1).startswith(fence):
            fence, held = None, []
prose += held
print(" ".join(sorted(names("\n".join(strip_code(l) for l in prose)) & known)))
' "$SCRIPT_DIR/../templates/comments" "$(cfg comments.templates_dir)")"
      _ph_rc=$?
      if [ "$_ph_rc" -eq 3 ]; then
        echo "pipeline-vcs: $VERB: body is longer than $_TALOS_COMMENT_MAX characters (GitHub's comment limit); nothing posted." >&2
        exit 1
      elif [ "$_ph_rc" -eq 4 ]; then
        echo "pipeline-vcs: $VERB: body is longer than $_TALOS_BODY_MAX_BYTES bytes (Linux caps one argument at 128 KiB); nothing posted." >&2
        exit 1
      elif [ "$_ph_rc" -ne 0 ]; then
        echo "pipeline-vcs: $VERB: could not check the body for unsubstituted template placeholders; nothing posted." >&2
        exit 1
      elif [ -n "$_ph_left" ]; then
        echo "pipeline-vcs: $VERB: body still contains unsubstituted template placeholder(s): $_ph_left -- nothing posted." >&2
        echo "              Export each variable before rendering the template (see SKILL.md \"Stage comment convention\")." >&2
        exit 1
      fi
    fi
    ;;
esac
# An empty body would blank the PR description; refuse it before any call.
if [ "$VERB" = "edit-pr-body" ] && [ -z "$(tr -d '[:space:]' <<<"${ARGS[1]-}")" ]; then
  echo "pipeline-vcs: edit-pr-body: the body is empty; nothing changed" >&2
  exit 1
fi

# mark-needs-owner / list-needs-owner (#345), upsert-pr-comment (#381) and
# attach-files (#776) are GitHub, GitLab (#763, merge requests) and Azure DevOps
# (#709); the label, marker and upload verbs have no file implementation. Exit 2, before any body is read from
# stdin or a file, so a caller reads it as "unsupported, skip" and not as the
# exit 1 of a failed call.
case "$VERB" in
  renders-mermaid)
    # (#1659) Does the provider draw a fenced mermaid block as a picture itself?
    # GitHub and GitLab do; Azure DevOps and the file mode do not, so there the
    # owner sees a picture only if the designer rendered one (and `diagram: not
    # rendered (browser off)` says why when it could not). Answers from the
    # provider name alone, with no provider call.
    case "$PROVIDER" in
      github | github-api | gitlab) exit 0 ;;
      *) exit 1 ;;
    esac
    ;;
  design-kit)
    # (#1659) The designer's local diagram page, in .talos/design (gitignored): this
    # install's render page (found from the scripts dir, so a repo with its own
    # templates/ dir does not hide it) and the pinned Mermaid, which npm fetches once;
    # the page itself takes nothing from the network. Exit 1 says why on stderr.
    _dk_dir=".talos/design" _dk_src="$SCRIPT_DIR/../templates/mermaid/render.html"
    [ -f "$_dk_src" ] || { echo "pipeline-vcs: design-kit: this install has no templates/mermaid/render.html; reinstall Talos" >&2; exit 1; }
    if [ "$DRY_RUN" = "true" ]; then
      echo "[dry-run] fill $_dk_dir with render.html and mermaid.min.js (npm install --ignore-scripts mermaid@11.4.1)"
      exit 0
    fi
    mkdir -p "$_dk_dir" && cp "$_dk_src" "$_dk_dir/render.html" \
      || { echo "pipeline-vcs: design-kit: could not write $_dk_dir" >&2; exit 1; }
    if [ ! -f "$_dk_dir/mermaid.min.js" ]; then
      npm install --no-save --ignore-scripts --prefix "$_dk_dir/vendor" mermaid@11.4.1 >"$_dk_dir/npm.log" 2>&1 \
        || { echo "pipeline-vcs: design-kit: npm could not install mermaid@11.4.1 (see $_dk_dir/npm.log)" >&2; exit 1; }
      cp "$_dk_dir/vendor/node_modules/mermaid/dist/mermaid.min.js" "$_dk_dir/mermaid.min.js" \
        || { echo "pipeline-vcs: design-kit: mermaid@11.4.1 has no dist/mermaid.min.js" >&2; exit 1; }
    fi
    echo "$_dk_dir"
    exit 0
    ;;
  design-write)
    # (#1659) design-write <issue> <name>: stdin to .talos/design/<name>, the way the browser
    # server saves a screenshot into its --output-dir: the designer stage has no Write or
    # Edit rule. Writes nowhere else: a name with a path separator or `..`, a symlink (the
    # name, .talos or .talos/design) and a number that is not an issue all exit 1 with
    # nothing written. Prints the path. No provider call.
    _dw_n="${ARGS[0]-}" _dw_name="${ARGS[1]-}" _dw_dir=".talos/design"
    case "$_dw_n" in
      '' | *[!0-9]*) echo "pipeline-vcs: design-write: <issue> must be a number (got '$_dw_n'); Usage: design-write <issue> <name>" >&2; exit 1 ;;
    esac
    [ "${#ARGS[@]}" -eq 2 ] && [ -n "$_dw_name" ] \
      || { echo "pipeline-vcs: design-write: exactly one name is required; Usage: design-write <issue> <name>" >&2; exit 1; }
    case "$_dw_name" in
      */* | *\\* | *..*) echo "pipeline-vcs: design-write: '$_dw_name' is not a plain file name; nothing written" >&2; exit 1 ;;
    esac
    _dw_clean="$(printf '%s' "$_dw_name" | LC_ALL=C sed 's/[^A-Za-z0-9_.-]/-/g; s/^[.-]*//')"
    [ -n "$_dw_clean" ] || { echo "pipeline-vcs: design-write: '$_dw_name' has no usable name; nothing written" >&2; exit 1; }
    _dw_clean="${_dw_clean:0:120}"
    if [ -L .talos ] || [ -L "$_dw_dir" ] || [ -L "$_dw_dir/$_dw_clean" ]; then
      echo "pipeline-vcs: design-write: .talos, $_dw_dir or '$_dw_clean' is a symlink; nothing written" >&2
      exit 1
    fi
    if [ "$DRY_RUN" = "true" ]; then
      echo "[dry-run] write stdin to $_dw_dir/$_dw_clean"
      exit 0
    fi
    [ -d "$_dw_dir" ] || mkdir -p "$_dw_dir" 2>/dev/null || { echo "pipeline-vcs: design-write: could not create $_dw_dir" >&2; exit 1; }
    cat > "$_dw_dir/$_dw_clean" || { echo "pipeline-vcs: design-write: could not write $_dw_dir/$_dw_clean" >&2; exit 1; }
    echo "$_dw_dir/$_dw_clean"
    exit 0
    ;;
  design-copy)
    # (#1659) design-copy <issue> <repo path>: copy ONE stylesheet, font or image of the repo
    # into .talos/design under the same relative path, so the designer's mock links its
    # own styles by a path the design server can serve (it serves only .talos/design; a
    # link to a repo path cannot load). Refuses, with nothing written: a path that is
    # absolute, holds `..`, `.git` or `.talos`, or has a character outside A-Za-z0-9_./@+-;
    # an extension outside .css .woff .woff2 .ttf .otf .png .jpg .jpeg .gif .svg .webp; a
    # missing file; a symlink (the file, a folder above it, or a folder it lands in under
    # .talos/design). Prints the copied path. No provider call.
    _dc_n="${ARGS[0]-}" _dc_rel="${ARGS[1]-}" _dc_dir=".talos/design"
    case "$_dc_n" in
      '' | *[!0-9]*) echo "pipeline-vcs: design-copy: <issue> must be a number (got '$_dc_n'); Usage: design-copy <issue> <repo path>" >&2; exit 1 ;;
    esac
    [ "${#ARGS[@]}" -eq 2 ] && [ -n "$_dc_rel" ] \
      || { echo "pipeline-vcs: design-copy: exactly one repo path is required; Usage: design-copy <issue> <repo path>" >&2; exit 1; }
    _dc_rel="${_dc_rel#./}"
    case "$_dc_rel" in
      /* | *[!A-Za-z0-9_./@+-]* | */ | *//* | ../* | */../* | */.. | .. | .git | .git/* | */.git | */.git/* | .talos | .talos/* | */.talos | */.talos/*)
        echo "pipeline-vcs: design-copy: '$_dc_rel' is not a plain path inside the repo (no .., .git or .talos); nothing copied" >&2
        exit 1 ;;
    esac
    case "$(printf '%s' "$_dc_rel" | tr 'A-Z' 'a-z')" in
      *.css | *.woff | *.woff2 | *.ttf | *.otf | *.png | *.jpg | *.jpeg | *.gif | *.svg | *.webp) ;;
      *) echo "pipeline-vcs: design-copy: '$_dc_rel' is not a stylesheet, font or image (.css .woff .woff2 .ttf .otf .png .jpg .jpeg .gif .svg .webp); nothing copied" >&2
         exit 1 ;;
    esac
    # No symlink anywhere on the way: the source file, its folders (the lexical path and
    # its realpath must agree), and .talos, .talos/design and the folders under it that
    # the copy lands in.
    _dc_bad="$(python3 -I -c '
import os, sys
root, rel = os.getcwd(), sys.argv[1]
src = os.path.join(root, rel)
if os.path.islink(src) or not os.path.isfile(src):
    print("the source is missing, is not a regular file or is a symlink")
elif os.path.realpath(src) != os.path.join(os.path.realpath(root), rel):
    print("a folder above the source is a symlink")
else:
    cur = root
    for part in [".talos", "design"] + os.path.dirname(rel).split("/"):
        cur = os.path.join(cur, part) if part else cur
        if os.path.islink(cur):
            print("the design folder, or a folder in it, is a symlink")
            break
' "$_dc_rel")" || _dc_bad="the path could not be checked"
    if [ -n "$_dc_bad" ]; then
      echo "pipeline-vcs: design-copy: '$_dc_rel': $_dc_bad; nothing copied" >&2
      exit 1
    fi
    if [ "$DRY_RUN" = "true" ]; then
      echo "[dry-run] copy $_dc_rel to $_dc_dir/$_dc_rel"
      exit 0
    fi
    mkdir -p "$_dc_dir/$(dirname "$_dc_rel")" && cp "$_dc_rel" "$_dc_dir/$_dc_rel" \
      || { echo "pipeline-vcs: design-copy: could not copy $_dc_rel to $_dc_dir/$_dc_rel" >&2; exit 1; }
    echo "$_dc_dir/$_dc_rel"
    exit 0
    ;;
  design-serve)
    # (#1659) design-serve <port>: serve .talos/design on 127.0.0.1 for the designer's browser,
    # in the foreground (the designer backgrounds it and ends it before its final message).
    # The designer's permission rule is this verb, not a `python3 -m http.server ...:*` rule:
    # http.server keeps the last of a repeated --directory or --bind, so a rule that lets words
    # follow would let it serve any folder to the network. Here the host and the folder are
    # fixed, and exactly one port from 1024 to 65535 is taken. No provider call.
    _ds_port="${ARGS[0]-}"
    case "$_ds_port" in
      '' | *[!0-9]*) echo "pipeline-vcs: design-serve: exactly one port from 1024 to 65535 is required (got '${ARGS[*]-}'); Usage: design-serve <port>" >&2; exit 1 ;;
    esac
    if [ "${#ARGS[@]}" -ne 1 ] || [ "${#_ds_port}" -gt 5 ] || [ "$_ds_port" -lt 1024 ] || [ "$_ds_port" -gt 65535 ]; then
      echo "pipeline-vcs: design-serve: exactly one port from 1024 to 65535 is required (got '${ARGS[*]-}'); Usage: design-serve <port>" >&2
      exit 1
    fi
    if [ "$DRY_RUN" = "true" ]; then
      echo "[dry-run] python3 -m http.server $_ds_port --bind 127.0.0.1 --directory .talos/design"
      exit 0
    fi
    [ -d .talos/design ] && [ ! -L .talos ] && [ ! -L .talos/design ] \
      || { echo "pipeline-vcs: design-serve: .talos/design is missing or a symlink; nothing served" >&2; exit 1; }
    exec python3 -m http.server "$_ds_port" --bind 127.0.0.1 --directory .talos/design
    ;;
  mark-needs-owner|list-needs-owner|upsert-pr-comment|attach-files|attach-design|evidence-prune|list-merged-prs)
    if [ "$PROVIDER" != "github" ] && [ "$PROVIDER" != "github-api" ] && [ "$PROVIDER" != "gitlab" ] && [ "$PROVIDER" != "azure" ]; then
      echo "pipeline-vcs: $VERB: not implemented for provider '$PROVIDER'" >&2
      exit 2
    fi
    ;;
  enqueue-pr)
    # (#932) GitHub's merge queue and (#1466) GitLab merge trains; no Azure equivalent.
    case "$PROVIDER" in
      github | github-api | gitlab) ;;
      *) echo "pipeline-vcs: $VERB: not implemented for provider '$PROVIDER'" >&2; exit 2 ;;
    esac
    ;;
  rate-limit|cancel-pr-runs|cancel-ref-runs|list-sprint)
    # (#1136) list-sprint reads a GitHub Projects v2 board; no GitLab or Azure iterations.
    # (#1004) rate-limit reads GitHub's quota; no other provider has one.
    # (#1081) cancel-pr-runs cancels GitHub Actions runs; nothing is cancelled elsewhere.
    # (#1138) cancel-ref-runs likewise: GitHub Actions runs at a commit.
    if [ "$PROVIDER" != "github" ] && [ "$PROVIDER" != "github-api" ]; then
      echo "pipeline-vcs: $VERB: not implemented for provider '$PROVIDER'" >&2
      exit 2
    fi
    ;;
esac

# Both size caps on a body that is already in a variable: characters (GitHub's
# own limit) and bytes (Linux's single-argument limit). The text goes to python
# on stdin, never through env or argv. Over either cap: exit 1, nothing posted.
_check_body_caps() {
  local _cb_rc=0
  printf '%s' "$1" | python3 -I -c '
import sys
raw = sys.stdin.buffer.read()
if len(raw.decode("utf-8", errors="replace")) > int(sys.argv[1]):
    sys.exit(3)
sys.exit(4 if len(raw) > int(sys.argv[2]) else 0)
' "$_TALOS_COMMENT_MAX" "$_TALOS_BODY_MAX_BYTES" || _cb_rc=$?
  case "$_cb_rc" in
    0) ;;
    3) echo "pipeline-vcs: $VERB: body is longer than $_TALOS_COMMENT_MAX characters (GitHub's limit); nothing posted." >&2; exit 1 ;;
    4) echo "pipeline-vcs: $VERB: body is longer than $_TALOS_BODY_MAX_BYTES bytes (Linux caps one argument at 128 KiB); nothing posted." >&2; exit 1 ;;
    *) echo "pipeline-vcs: $VERB: could not check the body size; nothing posted." >&2; exit 1 ;;
  esac
}

# _vcs_design_guard: with design.approval: owner, a write that would change the
# owner's gate is refused before the provider is asked: a design:review,
# design:approved or design:changes label, the gate's own marker, and on GitLab a
# quick action that moves such a label. It keeps an honest stage from doing this
# by accident. It is not what makes an approval valid: a shell check cannot stop
# whoever holds the token, so the gate counts label events by their actor
# (talos_design.py). TALOS_DESIGN_SYNC is set for talos.sh's own gate writes.
# With any other design.approval it reads and refuses nothing.
_vcs_design_guard() {
  local _dg_body="" _dg_read="" _dg_i=1 _dg_at="" _dg_f _dg_why _dg_labels=()
  case "$VERB" in
    label-issue|label-pr|create-issue|create-pr|comment-issue|comment-pr|edit-pr-body|close-issue|approve-pr|mark-needs-owner|upsert-pr-comment) ;;
    *) return 0 ;;
  esac
  [ -z "${TALOS_DESIGN_SYNC:-}" ] && [ "$(cfg design.approval)" = owner ] || return 0
  case "$VERB" in
    label-issue|label-pr) _dg_labels=(${ARGS[@]+"${ARGS[@]:1}"}) ;;
    create-issue)
      _dg_at=1
      while [ "$_dg_i" -lt "${#ARGS[@]}" ]; do
        [ "${ARGS[$_dg_i]}" != --label ] || _dg_labels+=("${ARGS[$((_dg_i + 1))]-}")
        _dg_i=$((_dg_i + 1))
      done ;;
    create-pr) _dg_at=2 ;;
    upsert-pr-comment) _dg_body="$(cat "${ARGS[2]:-/dev/null}")" ;;  # the staged body, its marker included
    *) _dg_body="${ARGS[1]-}" ;;
  esac
  if [ -n "$_dg_at" ] && [ -r "${ARGS[$_dg_at]-}" ] && [ ! -d "${ARGS[$_dg_at]}" ]; then
    # What is checked is what is sent: a pipe can be read once only, and a file
    # can change after the check.
    _dg_f="${_CFG_CACHE_DIR:-}/design-guard-body"
    cat "${ARGS[$_dg_at]}" > "$_dg_f" || { echo "pipeline-vcs: $VERB: could not check the body; nothing changed" >&2; exit 1; }
    ARGS[$_dg_at]="$_dg_f"
    _dg_body="$(cat "$_dg_f")"
  fi
  # A work item stores HTML: text that is no marker as written can be read back
  # as one, so the gate looks at what every reader will see.
  case "$PROVIDER:$VERB" in azure:*-pr | azure:*-pr-*) _dg_f=pr ;; *) _dg_f="$PROVIDER" ;; esac
  if [ "$_dg_f" = azure ] && [ -n "$_dg_body" ]; then
    _dg_read="$(printf '%s' "$_dg_body" | _az_wi_as_read)" \
      || { echo "pipeline-vcs: $VERB: could not check how the body reads back; nothing changed" >&2; exit 1; }
  fi
  _dg_why="$(printf '%s\0%s' "$_dg_body" "$_dg_read" | python3 -I -c '
import re, sys
provider, labels = sys.argv[1], sys.argv[2:]
gate = {"design:review", "design:approved", "design:changes"}

def names_gate(text):
    # Every separator an adapter or a CLI splits a label argument on.
    return any(t in gate for t in re.split(r"[\s,;~\"\x27]+", text.casefold()))

def refuse(why):
    print(why)
    sys.exit(0)

if any(names_gate(l) for l in labels):
    refuse("it names a design:review, design:approved or design:changes label")
body, read = sys.stdin.buffer.read().decode("utf-8", "replace").split("\0", 1)
if any(re.search(r"<!--\s*talos:owner-design", t, re.I) for t in (body, read)):
    refuse("the text holds, or reads back as, the marker of the design gate")
if provider == "gitlab":
    # GitLab runs a quick action on any line that is not in a closed code fence.
    # Only the plain form of one is skipped; with any other fence every line counts.
    lines, keep, held = body.replace("\r\n", "\n").replace("\r", "\n").split("\n"), [], None
    plain = not any(re.match(r"\s*(`{4,}|~{3,})", l) for l in lines)
    for l in lines:
        if held is not None:
            held.append(l)
            if l == "```":
                held = None
        elif plain and re.fullmatch(r"```[^`]*", l):
            held = [l]
        else:
            keep.append(l)
    for l in keep + (held or []):
        m = re.match(r"\s*/([a-z_]+)(?:\s+(.*))?$", l, re.I)
        if not m:
            continue
        verb, rest = m[1].lower(), (m[2] or "").strip()
        if verb in ("copy_metadata", "relabel"):
            refuse("/%s replaces or copies labels, the design gate included" % verb)
        # A move takes every other list label of the board off, whatever its target
        # and however that is quoted. Without a target GitLab does nothing.
        if verb == "board_move" and rest:
            refuse("/board_move takes the labels of the other board lists off, the design gate included")
        if verb in ("unlabel", "remove_label") and not rest:
            refuse("/%s without a label removes the design gate too" % verb)
        if verb in ("label", "labels", "unlabel", "remove_label") and (names_gate(rest) or re.search(r"~\d+(?![\w:-])", rest)):
            refuse("/%s names a design gate label, or a label by number" % verb)
' "$PROVIDER" ${_dg_labels[@]+"${_dg_labels[@]}"})" \
    || { echo "pipeline-vcs: $VERB: could not check the write against the design gate; nothing changed" >&2; exit 1; }
  [ -z "$_dg_why" ] || {
    echo "pipeline-vcs: $VERB: refused: $_dg_why. With design.approval: owner, only the owner decides on a design. Nothing changed." >&2
    exit 1
  }
}

# post-threat-model <n> --body-file <path|-> (#1089): the threat stage sends only
# its `## Threat model` section and Talos posts the latest PM spec above it, so
# the model never re-types a spec that does not fit one Bash command. The spec is
# the one `view-issue --spec` keeps, from its "**PM spec:**" line (a stage header
# above it is left out), unchanged but for its line endings: CRLF and lone CR
# become LF in it and in the section (#1099). The combined body then goes through
# the provider's own comment-issue. post-design (#1658) is the same verb for the
# designer stage's `## Design` section.
if [ "$VERB" = "post-threat-model" ] || [ "$VERB" = "post-design" ]; then
  case "$VERB" in post-design) _tm_heading="## Design" ;; *) _tm_heading="## Threat model" ;; esac
  _tm_n="${ARGS[0]-}"
  case "$_tm_n" in ''|*[!0-9]*) _tm_n="" ;; esac
  if [ -z "$_tm_n" ] || [ "${#ARGS[@]}" -ne 3 ] || [ "${ARGS[1]}" != "--body-file" ]; then
    echo "pipeline-vcs: $VERB: Usage: $VERB <n> --body-file <path|->" >&2
    exit 2
  fi
  case "$PROVIDER" in
    github|github-api|gitlab|azure) ;;
    *)
      echo "pipeline-vcs: $VERB: not implemented for provider '$PROVIDER'" >&2
      exit 2
      ;;
  esac
  if [ "${ARGS[2]}" = "-" ]; then
    _read_stdin_body
    _tm_section="$_TALOS_STDIN_BODY"
  else
    _tm_section="$(cat "${ARGS[2]}")" || { echo "pipeline-vcs: $VERB --body-file: cannot read '${ARGS[2]}'" >&2; exit 1; }
  fi
  _tm_section="$(printf '%s' "$_tm_section" | python3 -I -c '
import sys
sys.stdout.buffer.write(sys.stdin.buffer.read().replace(b"\r\n", b"\n").replace(b"\r", b"\n"))
')" || { echo "pipeline-vcs: $VERB: could not read the section; nothing posted." >&2; exit 1; }
  # The line `talos.sh next` looks for (THREAT_MODEL_RE, DESIGN_RE in pipeline-next.py).
  if ! grep -qE "^[[:blank:]]*${_tm_heading}[[:blank:]]*\$" <<<"$_tm_section"; then
    echo "pipeline-vcs: $VERB: the body has no \`$_tm_heading\` line; nothing posted." >&2
    exit 1
  fi
  # The designer runs before the threat stage: a threat model in its section
  # would make `next` skip that stage (#1658). Any HTML heading is refused too,
  # as a work item reads one back as a markdown heading.
  if [ "$VERB" = "post-design" ] && ! printf '%s' "$_tm_section" | python3 -I -c '
import html, re, sys
for line in sys.stdin.buffer.read().decode("utf-8", "replace").split("\n"):
    words = html.unescape(re.sub(r"<[^<>]*>|[#*_`]", " ", line)).split()
    if re.search(r"<h[1-6]\b", line, re.I) or " ".join(words).lower() == "threat model":
        sys.exit(1)
'; then
    echo "pipeline-vcs: post-design: the section holds a threat model or HTML heading; only the threat stage writes one. Nothing posted." >&2
    exit 1
  fi
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] view-issue $_tm_n --spec; then comment-issue $_tm_n (the latest PM spec, a blank line, the section)"
    exit 0
  fi
  _tm_review=0 _tm_owner=0
  if [ "$VERB" = post-design ]; then
    _tm_review=history
    # Publishing needs the trusted history, never the owner's label events.
    case "$(cfg design.approval)" in pm | owner) _tm_review=1 ;; esac
    [ "$(cfg design.approval)" != owner ] || _tm_owner=1
  fi
  _tm_spec="$(TALOS_DESIGN_REVIEW="$_tm_review" bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$_tm_n" --spec ${REPO:+--repo "$REPO"})" \
    || { echo "pipeline-vcs: $VERB: could not read the spec of issue #$_tm_n; nothing posted." >&2; exit 1; }
  # Both texts go on stdin: either may exceed Linux's single-argument limit.
  _tm_rc=0
  _tm_body="$(printf '%s\n%s' "$_tm_spec" "$_tm_section" | python3 -I -c '
import json, sys
data = sys.stdin.buffer.read().decode("utf-8", "surrogateescape").lstrip()
doc, end = json.JSONDecoder().raw_decode(data)
section = data[end:]
if section.startswith("\n"):
    section = section[1:]
comments = doc.get("comments")
body = comments[-1].get("body") if comments else None
at = body.find("**PM spec:**") if isinstance(body, str) else -1
if at < 0:
    sys.exit(3)
spec = body[at:].replace("\r\n", "\n").replace("\r", "\n")
if sys.argv[1] != "0":
    sys.path.insert(0, sys.argv[2])
    from talos_design import publish_design
    try:
        updated = publish_design(doc, spec, section, sys.argv[3], sys.argv[4], sys.argv[5] == "1")
    except ValueError as exc:
        sys.exit("pipeline-vcs: post-design: " + str(exc))
    if updated is None:
        sys.exit(4)
else:
    gap = "" if spec.endswith("\n\n") else "\n" if spec.endswith("\n") else "\n\n"
    updated = spec + gap + section
sys.stdout.buffer.write(updated.encode("utf-8", "surrogateescape"))
' "$_tm_review" "$SCRIPT_DIR" "$PROVIDER" "$BASE_BRANCH" "$_tm_owner")" || _tm_rc=$?
  if [ "$_tm_rc" -eq 4 ]; then
    echo "post-design: unchanged proposal for #$_tm_n"
    exit 0
  elif [ "$_tm_rc" -eq 3 ]; then
    echo "pipeline-vcs: $VERB: issue #$_tm_n has no PM spec comment; nothing posted." >&2
    exit 1
  elif [ "$_tm_rc" -ne 0 ]; then
    echo "pipeline-vcs: $VERB: could not read the spec of issue #$_tm_n; nothing posted." >&2
    exit 1
  fi
  _check_body_caps "$_tm_body"
  # A work item stores HTML, and what it reads back can differ from the markdown
  # (`&#35;# Threat model` becomes a heading, an unclosed `<!--` swallows the
  # section). Rather than guard against inputs, the comment is read back and
  # compared with what was posted; a difference deletes it (_az_post_design_verified).
  if [ "$VERB" = "post-design" ] && [ "$PROVIDER" = "azure" ]; then
    # This path posts by itself, so it never reaches the guard before the dispatch.
    ARGS=("$_tm_n" "$_tm_body")
    VERB=comment-issue
    _vcs_design_guard
    VERB=post-design
    _az_post_design_verified "$_tm_n" "$_tm_body"
    exit $?
  fi
  ARGS=("$_tm_n" "$_tm_body")
  VERB=comment-issue
  unset _tm_n _tm_section _tm_spec _tm_body _tm_rc _tm_heading _tm_review _tm_owner
fi

# approve-pr / close-issue / mark-needs-owner take free text too (a reviewer
# summary, a resolution note, the question for the owner). Accept `<n>
# --body-file <path|->` here, before dispatch, so every provider inherits it and
# the text never has to be typed inside shell quotes (#342). The positional
# `<n> <body>` form is unchanged. The comment-issue / comment-pr block above is
# not folded into this one: it interleaves the same caps with the placeholder
# scan.
# `close-issue <n> --no-comment` (#1633), a retried close: parsed here too, so
# every provider sees _TALOS_NO_COMMENT and skips its comment step.
_TALOS_NO_COMMENT=""
if [ "$VERB" = close-issue ] && [ "${#ARGS[@]}" -eq 2 ] && [ "${ARGS[1]}" = "--no-comment" ]; then
  ARGS=("${ARGS[0]}")
  _TALOS_NO_COMMENT=1
fi
# `mark-needs-owner <n> ... --work-item` (#1649): <n> is an issue, not an MR/PR.
_TALOS_NEEDS_OWNER_WI=""
if [ "$VERB" = mark-needs-owner ] && [ "${#ARGS[@]}" -ge 3 ] && [ "${ARGS[${#ARGS[@]}-1]}" = "--work-item" ]; then
  ARGS=("${ARGS[@]:0:${#ARGS[@]}-1}")
  _TALOS_NEEDS_OWNER_WI=1
fi
case "$VERB" in
  approve-pr|close-issue|mark-needs-owner)
    if [ "${#ARGS[@]}" -ge 3 ] && [ "${ARGS[1]}" = "--body-file" ]; then
      if [ "${ARGS[2]}" = "-" ]; then
        _read_stdin_body
        ARGS=("${ARGS[0]}" "$_TALOS_STDIN_BODY")
      elif [ -r "${ARGS[2]}" ] && [ "$(wc -c < "${ARGS[2]}")" -gt $((4 * _TALOS_COMMENT_MAX)) ]; then
        echo "pipeline-vcs: $VERB: body is longer than $_TALOS_COMMENT_MAX characters (GitHub's limit); nothing posted." >&2
        exit 1
      elif [ -r "${ARGS[2]}" ]; then
        ARGS=("${ARGS[0]}" "$(cat "${ARGS[2]}")")
      else
        echo "pipeline-vcs: $VERB --body-file: cannot read '${ARGS[2]}'" >&2
        exit 1
      fi
      _check_body_caps "${ARGS[1]}"
    fi
    ;;
esac

# check-pr-body <pr> (#831): the PR number is checked once for every provider; a
# non-numeric one is a usage error (exit 2), before any call.
case "$VERB" in
  check-pr-body)
    case "${ARGS[0]-}" in
      ''|*[!0-9]*)
        echo "pipeline-vcs: check-pr-body: <pr> must be a number (got '${ARGS[0]-}')" >&2
        exit 2
        ;;
    esac
    ;;
esac

# Argument checks for the needs-owner verbs (#345), once for every provider.
case "$VERB" in
  mark-needs-owner)
    case "${ARGS[0]-}" in
      ''|*[!0-9]*)
        echo "pipeline-vcs: mark-needs-owner: <n> must be a number (got '${ARGS[0]-}')" >&2
        exit 1
        ;;
    esac
    if [ "${#ARGS[@]}" -ne 2 ]; then
      echo "pipeline-vcs: mark-needs-owner: Usage: mark-needs-owner <n> <text> | <n> --body-file <path|-> [--work-item]" >&2
      exit 1
    fi
    case "${ARGS[1]}" in
      --*)
        echo "pipeline-vcs: mark-needs-owner: text looks like a flag ('${ARGS[1]}'); Usage: mark-needs-owner <n> <text> | <n> --body-file <path|-> [--work-item]" >&2
        exit 1
        ;;
    esac
    if [ -z "$(printf '%s' "${ARGS[1]}" | tr -d '[:space:]')" ]; then
      echo "pipeline-vcs: mark-needs-owner: the text is empty; nothing posted" >&2
      exit 1
    fi
    _check_body_caps "${ARGS[1]}"
    ;;
  list-needs-owner)
    # `--issue <n>` (#1208) asks the owner state of one issue instead of the
    # whole label; GitHub answers it, every other provider says it has no such
    # form and the collect reads the label-wide list as before.
    _vln_i=0
    while [ "$_vln_i" -lt "${#ARGS[@]}" ]; do
      case "${ARGS[$_vln_i]}" in
        --json|--clear-answered) ;;
        --issue)
          _vln_n="${ARGS[$((_vln_i + 1))]-}"
          case "$_vln_n" in
            ''|*[!0-9]*)
              echo "pipeline-vcs: list-needs-owner: --issue expects an issue number (got '$_vln_n')" >&2
              exit 1 ;;
          esac
          case " ${ARGS[*]-} " in
            *" --clear-answered "*)
              echo "pipeline-vcs: list-needs-owner: --issue and --clear-answered do not go together" >&2
              exit 1 ;;
          esac
          _vln_i=$((_vln_i + 1))
          ;;
        *)
          echo "pipeline-vcs: list-needs-owner: unknown argument '${ARGS[$_vln_i]}'; Usage: list-needs-owner [--json] [--clear-answered] [--issue <n>]" >&2
          exit 1
          ;;
      esac
      _vln_i=$((_vln_i + 1))
    done
    ;;
esac

# upsert-pr-comment <pr> --marker <name> --body-file <path|-> (#381). Its own
# block: the `--body-file` block above only matches `<n> --body-file <x>`, and
# this verb's body is not a positional. Validates everything and stages the
# FINAL body (text, a blank line, the marker) in a temp file, then rewrites ARGS
# to `<pr> <name> <file>` for the adapters; the body never travels as an argument
# to a command. Usage errors exit 2, a body that cannot be read, is empty or
# is over the caps exits 1, all before any call.
_TALOS_UPSERT_BODY_FILE=""
_TALOS_UPSERT_PAYLOAD_FILE=""
if [ "$VERB" = "upsert-pr-comment" ]; then
  _uc_usage="Usage: upsert-pr-comment <pr> --marker <name> --body-file <path|->"
  _uc_pr="${ARGS[0]-}"
  _uc_marker=""; _uc_src=""; _uc_have_marker=false; _uc_have_src=false
  _uc_i=1
  while [ "$_uc_i" -lt "${#ARGS[@]}" ]; do
    case "${ARGS[$_uc_i]}" in
      --marker|--body-file)
        if [ $((_uc_i + 1)) -ge "${#ARGS[@]}" ]; then
          echo "pipeline-vcs: upsert-pr-comment: ${ARGS[$_uc_i]} needs a value; $_uc_usage" >&2
          exit 2
        fi
        if [ "${ARGS[$_uc_i]}" = "--marker" ]; then
          _uc_marker="${ARGS[$((_uc_i + 1))]}"; _uc_have_marker=true
        else
          _uc_src="${ARGS[$((_uc_i + 1))]}"; _uc_have_src=true
        fi
        _uc_i=$((_uc_i + 2))
        ;;
      *)
        echo "pipeline-vcs: upsert-pr-comment: unexpected argument '${ARGS[$_uc_i]}' (the body comes only from --body-file <path|->); $_uc_usage" >&2
        exit 2
        ;;
    esac
  done
  case "$_uc_pr" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: upsert-pr-comment: <pr> must be a number (got '$_uc_pr'); $_uc_usage" >&2
      exit 2
      ;;
  esac
  if [ "$_uc_have_marker" != true ] || [ "$_uc_have_src" != true ]; then
    echo "pipeline-vcs: upsert-pr-comment: --marker and --body-file are both required; $_uc_usage" >&2
    exit 2
  fi
  _uc_known=false
  for _uc_m in "${TALOS_MARKERS[@]:-}"; do
    [ -n "$_uc_marker" ] && [ "$_uc_m" = "talos:$_uc_marker" ] && _uc_known=true
  done
  # One marker per role where a verb keeps one comment per stage: the observer
  # findings marker (talos:observer-findings) carries the role as a suffix, so
  # each stage upserts its own comment instead of overwriting the last one.
  if [ "$_uc_known" != true ]; then
    case "$_uc_marker" in
      observer-findings-*)
        _uc_suffix="${_uc_marker#observer-findings-}"
        case " ${TALOS_ROLES[*]:-} " in
          *" $_uc_suffix "*) _uc_known=true ;;
        esac ;;
    esac
  fi
  if [ "$_uc_known" != true ]; then
    echo "pipeline-vcs: upsert-pr-comment: --marker '$_uc_marker' is not a TALOS_MARKERS member (give the name without the talos: prefix, e.g. spend)" >&2
    exit 2
  fi
  if [ "$_uc_src" = "-" ]; then
    _read_stdin_body
    _uc_body="$_TALOS_STDIN_BODY"
  elif [ ! -r "$_uc_src" ]; then
    echo "pipeline-vcs: upsert-pr-comment --body-file: cannot read '$_uc_src'" >&2
    exit 1
  elif [ "$(wc -c < "$_uc_src")" -gt $((4 * _TALOS_COMMENT_MAX)) ]; then
    echo "pipeline-vcs: upsert-pr-comment: body is longer than $_TALOS_COMMENT_MAX characters (GitHub's comment limit); nothing posted." >&2
    exit 1
  else
    _uc_body="$(cat "$_uc_src")"
  fi
  if [ -z "$(printf '%s' "$_uc_body" | tr -d '[:space:]')" ]; then
    echo "pipeline-vcs: upsert-pr-comment: the body is empty; nothing posted" >&2
    exit 1
  fi
  _uc_body="$_uc_body"$'\n\n'"<!-- talos:$_uc_marker -->"
  _check_body_caps "$_uc_body"
  _TALOS_UPSERT_BODY_FILE="$(mktemp)"
  _talos_on_exit 'rm -f "$_TALOS_UPSERT_BODY_FILE"'
  printf '%s' "$_uc_body" > "$_TALOS_UPSERT_BODY_FILE"
  ARGS=("$_uc_pr" "$_uc_marker" "$_TALOS_UPSERT_BODY_FILE")
  unset _uc_usage _uc_pr _uc_marker _uc_src _uc_have_marker _uc_have_src _uc_i _uc_known _uc_m _uc_body
fi

# attach-files <pr> <file>... (#776). Every file is checked here, before any call
# and for every provider: a regular file that is not a symlink, else exit 1 with
# nothing uploaded. _ATT_NAMES holds each file's upload name, in argument order:
# only [A-Za-z0-9_.-] survive (a path separator becomes `-`, a leading `.` or `-`
# is dropped) and a name already taken (compared without case) gets `-2`, `-3` ...
# before its extension. The adapters upload and post the comment.
_ATT_NAMES=()
_ATT_WIDTHS=""
#
# attach-design <issue> <file>... (#1659) is checked the same way, for its <issue>.
if [ "$VERB" = "attach-files" ] || [ "$VERB" = "attach-design" ]; then
  _af_target=pr
  [ "$VERB" = "attach-files" ] || _af_target=issue
  _af_usage="Usage: $VERB <$_af_target> <file>..."
  [ "$VERB" != "attach-design" ] || _af_usage="Usage: attach-design <issue> [--built [--pr <n>]] <file>... | attach-design <issue> --merged <pr> <sha8> [--section-file <file>]"
  case "${ARGS[0]-}" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: $VERB: <$_af_target> must be a number (got '${ARGS[0]-}'); $_af_usage" >&2
      exit 1
      ;;
  esac
  # (#1661) `--built [--pr <n>] <file>...`: the files are the built page, stored under
  # design/built/ beside the comp; `--merged <pr> <sha8> [--section-file <file>]` takes
  # no file: it adds the one `Built in PR <ref> (<sha8>)` line (and, when the issue has
  # no design comment yet, the spec's design section) to the comment.
  # <ref> is the provider's own: `#<n>` on GitHub, `!<n>` on GitLab and Azure DevOps.
  _att_pr_ref() { case "$PROVIDER" in gitlab|azure) printf '!%s' "$1" ;; *) printf '#%s' "$1" ;; esac; }
  if [ "$VERB" = "attach-design" ] && [ "${ARGS[1]-}" = "--built" ]; then
    _ATT_BUILT=1 _ATT_SUB="design/built"
    _af_n="${ARGS[0]}"
    ARGS=("$_af_n" "${ARGS[@]:2}")
    if [ "${ARGS[1]-}" = "--pr" ]; then
      case "${ARGS[2]-}" in ''|*[!0-9]*) echo "pipeline-vcs: $VERB: --pr needs a number; $_af_usage" >&2; exit 1 ;; esac
      _ATT_PR_REF="$(_att_pr_ref "${ARGS[2]}")"
      ARGS=("$_af_n" "${ARGS[@]:3}")
    fi
  elif [ "$VERB" = "attach-design" ] && [ "${ARGS[1]-}" = "--merged" ]; then
    case "${ARGS[2]-}:${ARGS[3]-}" in
      [0-9]*:[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) : ;;
      *) echo "pipeline-vcs: $VERB: --merged needs a PR number and an 8-character sha; $_af_usage" >&2; exit 1 ;;
    esac
    case "${ARGS[2]}" in *[!0-9]*) echo "pipeline-vcs: $VERB: --merged needs a PR number; $_af_usage" >&2; exit 1 ;; esac
    _ATT_MERGED="${ARGS[2]}"
    _ATT_MERGED_LINE="Built in PR $(_att_pr_ref "${ARGS[2]}") (${ARGS[3]})"
    if [ "${ARGS[4]-}" = "--section-file" ]; then
      [ -f "${ARGS[5]-}" ] || { echo "pipeline-vcs: $VERB: --section-file '${ARGS[5]-}' is not a file; $_af_usage" >&2; exit 1; }
      _ATT_SECTION_FILE="${ARGS[5]}"
      [ "${#ARGS[@]}" -eq 6 ] || { echo "pipeline-vcs: $VERB: stray argument after --section-file; $_af_usage" >&2; exit 1; }
    elif [ "${#ARGS[@]}" -ne 4 ]; then
      echo "pipeline-vcs: $VERB: stray argument after the sha; $_af_usage" >&2
      exit 1
    fi
    ARGS=("${ARGS[0]}")
  fi
  if [ "${#ARGS[@]}" -lt 2 ] && [ -z "$_ATT_MERGED" ]; then
    echo "pipeline-vcs: $VERB: at least one file is required; $_af_usage" >&2
    exit 1
  fi
  for _af_f in "${ARGS[@]:1}"; do
    if [ -L "$_af_f" ]; then
      echo "pipeline-vcs: $VERB: '$_af_f' is a symlink; nothing uploaded" >&2
      exit 1
    elif [ ! -e "$_af_f" ]; then
      echo "pipeline-vcs: $VERB: '$_af_f' does not exist; nothing uploaded" >&2
      exit 1
    elif [ ! -f "$_af_f" ]; then
      echo "pipeline-vcs: $VERB: '$_af_f' is not a regular file; nothing uploaded" >&2
      exit 1
    fi
  done
  # attach-design takes files from fixed folders only, the way qa-run hands its e2e
  # artifacts to attach-files: the designer's two (.talos/design, which design-write
  # fills, and .talos/design-shots, the browser server's --output-dir), or with --built
  # QA's (.talos/qa-shots), and then only PNGs (a row is the image's pixel width). The
  # parent folder, symlinks followed, must be exactly one of them, so a file outside,
  # one nested in them and one reached through a symlinked folder are all refused,
  # before any call.
  if [ "$VERB" = "attach-design" ]; then
    _af_bad="$(TALOS_ATT_BUILT="$_ATT_BUILT" python3 -I -c '
import os, sys
root = os.path.realpath(os.getcwd())
built = bool(os.environ.get("TALOS_ATT_BUILT"))
names = ["qa-shots"] if built else ["design", "design-shots"]
ok = {os.path.join(root, ".talos", n) for n in names}
for p in sys.argv[1:]:
    if os.path.realpath(os.path.dirname(os.path.abspath(p))) not in ok:
        print("%s: not in %s" % (p, " or ".join(".talos/" + n for n in names)))
        break
    if built:
        with open(p, "rb") as fh:
            h = fh.read(24)
        if h[:8] != b"\x89PNG\r\n\x1a\n" or h[12:16] != b"IHDR":
            print("%s: not a PNG file" % p)
            break
' "${ARGS[@]:1}")" || _af_bad="the files could not be checked"
    if [ -n "$_af_bad" ]; then
      echo "pipeline-vcs: $VERB: $_af_bad; nothing uploaded" >&2
      exit 1
    fi
    unset _af_bad
  fi
  # Every proposal keeps its own evidence across redesigns. Stage exactly the
  # bytes we hash in the private invocation cache, not the live design files
  # that the designer or browser may replace before a provider uploads them.
  _af_snapshot=""
  if [ "$VERB" = attach-design ] && [ -z "$_ATT_BUILT$_ATT_MERGED" ]; then
    [ -n "$_CFG_CACHE_DIR" ] || { echo "pipeline-vcs: attach-design: no private cache; nothing uploaded" >&2; exit 1; }
    _af_snapshot="$_CFG_CACHE_DIR/proposal"
  fi
  # One line per file: <upload name><tab><pixel width of a PNG, else empty>.
  _af_manifest="$(python3 -I -c '
import os, re, sys
snapshot = sys.argv[2]
if snapshot:
    import hashlib
    os.mkdir(snapshot)
seen, out = set(), []
for p in sys.argv[3:]:
    # attach-design: the folder was checked above, the name is the file name alone
    n = os.path.basename(p) if os.path.isabs(p) or sys.argv[1] == "attach-design" else p
    while n.startswith("./"):
        n = n[2:]
    n = re.sub(r"[^A-Za-z0-9_.-]", "-", n)[-120:].lstrip(".-") or "file"
    stem, ext = os.path.splitext(n)
    k = 2
    while n.lower() in seen:
        n = "%s-%d%s" % (stem, k, ext)
        k += 1
    seen.add(n.lower())
    w = ""
    if sys.argv[1] == "attach-design":
        if snapshot:
            digest = hashlib.sha256()
            tmp = os.path.join(snapshot, ".upload")
            with os.fdopen(os.open(p, os.O_RDONLY | os.O_NOFOLLOW), "rb") as src, open(tmp, "xb") as dst:
                h = src.read(24)
                digest.update(h)
                dst.write(h)
                for chunk in iter(lambda: src.read(1024 * 1024), b""):
                    digest.update(chunk)
                    dst.write(chunk)
            n = digest.hexdigest() + "-" + n
            os.rename(tmp, os.path.join(snapshot, n))
        else:
            with open(p, "rb") as fh:
                h = fh.read(24)
        if h[:8] == b"\x89PNG\r\n\x1a\n" and h[12:16] == b"IHDR":
            w = str(int.from_bytes(h[16:20], "big"))
    out.append(n + "\t" + w)
print("\n".join(out))
' "$VERB" "$_af_snapshot" "${ARGS[@]:1}")" || {
    echo "pipeline-vcs: $VERB: could not prepare files; nothing uploaded" >&2
    exit 1
  }
  if [ -n "$_af_snapshot" ]; then ARGS=("${ARGS[0]}"); fi
  while IFS=$'\t' read -r _af_f _af_w; do
    [ -z "$_ATT_MERGED" ] || continue
    _ATT_NAMES+=("$_af_f")
    _ATT_WIDTHS="$_ATT_WIDTHS$_af_f"$'\t'"$_af_w"$'\n'
    if [ -n "$_af_snapshot" ]; then ARGS+=("$_af_snapshot/$_af_f"); fi
  done <<< "$_af_manifest"
  unset _af_usage _af_f _af_w _af_snapshot _af_manifest
fi

# evidence-prune [--merged] [--older-than <days>] [--list] (#817). The flags are read
# here, once for every provider and before any call: a selector is required, <days> is
# a positive integer and an unknown flag or a stray word is exit 2 with the usage.
# --list only prints what would go (the global --dry-run prints the planned calls).
_EP_MERGED=false _EP_DAYS="" _EP_LIST=false
if [ "$VERB" = "evidence-prune" ]; then
  _ep_usage="Usage: evidence-prune [--merged] [--older-than <days>] [--list]"
  _ep_i=0
  while [ "$_ep_i" -lt "${#ARGS[@]}" ]; do
    case "${ARGS[$_ep_i]}" in
      --merged) _EP_MERGED=true ;;
      --list) _EP_LIST=true ;;
      --older-than)
        _ep_i=$((_ep_i + 1))
        _EP_DAYS="${ARGS[$_ep_i]-}"
        if ! [[ "$_EP_DAYS" =~ ^[1-9][0-9]{0,8}$ ]]; then
          echo "pipeline-vcs: evidence-prune: --older-than needs a positive whole number of days (got '$_EP_DAYS'); $_ep_usage" >&2
          exit 2
        fi
        ;;
      *)
        echo "pipeline-vcs: evidence-prune: unknown argument '${ARGS[$_ep_i]}'; $_ep_usage" >&2
        exit 2
        ;;
    esac
    _ep_i=$((_ep_i + 1))
  done
  if [ "$_EP_MERGED" != "true" ] && [ -z "$_EP_DAYS" ]; then
    echo "pipeline-vcs: evidence-prune: give --merged, --older-than <days> or both; $_ep_usage" >&2
    exit 2
  fi
  unset _ep_usage _ep_i
fi

# ── assert-sync: working-tree precondition (provider-agnostic) ───────────────
# Called by the orchestrator before dispatching non-worktree-isolated stages.
# Provider-agnostic: exits before the provider dispatch so it works regardless
# of which VCS provider is configured.
if [ "$VERB" = "assert-sync" ]; then
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] assert-sync: would check dirty tree, fetch origin, compare HEAD to origin/<base_branch>"
    exit 0
  fi

  # Step 1: Dirty tree — refuse BEFORE fetching.
  # Do not stash, do not pull over uncommitted work. Pulling over a dirty tree
  # risks mixing in-progress work into what a non-isolated stage reads, or
  # silently discarding it on conflict.
  _as_dirty="$(git status --porcelain 2>/dev/null)"
  if [ -n "$_as_dirty" ]; then
    printf 'pipeline-vcs: assert-sync: ABORT -- working tree is dirty; commit or stash before running the pipeline.
Dirty files:
%s
' "$_as_dirty" >&2
    exit 1
  fi

  # Step 2: Resolve base branch (same logic as SKILL.md config defaults:
  # configured value first, then symbolic-ref, then fall back to 'main').
  _as_base="$BASE_BRANCH"
  if [ -z "$_as_base" ]; then
    _as_base="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|^refs/remotes/origin/||')"
  fi
  [ -z "$_as_base" ] && _as_base="main"

  # Step 3: Fetch — network failure is itself a reason to abort, not continue.
  if ! git fetch origin 2>/dev/null; then
    echo "pipeline-vcs: assert-sync: ABORT -- git fetch origin failed; check network connectivity." >&2
    exit 1
  fi

  # Step 4: Compare HEAD to origin/<base>.
  # Note: git rev-parse HEAD here answers "what commit is my working tree at?" —
  # a different question from "what commit does the PR point at?" (use pr-head for that).
  # The pr-head verb is for agents writing approval markers; this is a shell comparison
  # of two git refs to verify the working tree is current.
  _as_local="$(git rev-parse HEAD 2>/dev/null)"
  _as_origin="$(git rev-parse "origin/$_as_base" 2>/dev/null)"

  if [ -z "$_as_local" ] || [ -z "$_as_origin" ]; then
    echo "pipeline-vcs: assert-sync: ABORT -- could not resolve HEAD or origin/$_as_base" >&2
    exit 1
  fi

  if [ "$_as_local" = "$_as_origin" ]; then
    # Clean and level — exit 0, no output (safe to embed as a precondition
    # without cluttering orchestrator logs).
    exit 0
  fi

  _as_behind="$(git rev-list --count "HEAD..origin/$_as_base" 2>/dev/null || echo 0)"
  _as_ahead="$(git rev-list --count "origin/$_as_base..HEAD" 2>/dev/null || echo 0)"

  if [ "$_as_behind" -gt 0 ] && [ "$_as_ahead" -gt 0 ]; then
    # Diverged — both ahead and behind. Manual resolution required.
    printf 'pipeline-vcs: assert-sync: ABORT -- working tree has diverged from origin/%s (ahead %s, behind %s commits). Manual resolution required -- do NOT force-push; this may represent legitimate concurrent work.
  local:          %s
  origin/%s: %s
' \
      "$_as_base" "$_as_ahead" "$_as_behind" \
      "$_as_local" "$_as_base" "$_as_origin" >&2
    exit 1
  elif [ "$_as_behind" -gt 0 ]; then
    # Behind — stale checkout. Abort so non-isolated stages read current source.
    printf 'pipeline-vcs: assert-sync: ABORT -- working tree is behind origin/%s by %s commit(s). Run: git pull --ff-only
  local:          %s
  origin/%s: %s
' \
      "$_as_base" "$_as_behind" \
      "$_as_local" "$_as_base" "$_as_origin" >&2
    exit 1
  else
    # Ahead only — local has commits not yet pushed to origin/<base>.
    # The working tree is not stale; it is ahead of the remote.
    # Non-isolated stages reading this tree see a consistent, complete source
    # (even if not yet merged). Exits 0: ahead is not the failure mode this
    # check guards against. A warning is printed so a human with in-flight
    # local commits is aware — in normal automated use the orchestrator never
    # commits to the base branch, making this state unreachable automatically.
    printf 'pipeline-vcs: assert-sync: WARNING -- working tree is ahead of origin/%s by %s commit(s); non-isolated stages will read unpushed commits.\n'       "$_as_base" "$_as_ahead" >&2
    exit 0
  fi
fi

# ── has-spec: skip-PM detection (#199) ────────────────────────────────────────
# Exits 0 when issue <n>'s body already IS a usable spec (skip the PM stage),
# exits 1 when PM should still run. github, github-api, azure (#683) and
# gitlab (#736) — fetches via this script's own view-issue verb, so the
# providers share one code path and one scan (_has_spec_scan above).
if [ "$VERB" = "has-spec" ]; then
  if [ "$PROVIDER" != "github" ] && [ "$PROVIDER" != "github-api" ] && [ "$PROVIDER" != "azure" ] && [ "$PROVIDER" != "gitlab" ]; then
    echo "pipeline-vcs: has-spec: not implemented for provider '$PROVIDER'" >&2
    exit 1
  fi
  _hs_n="${ARGS[0]:-}"
  if [ -z "$_hs_n" ]; then
    echo "pipeline-vcs: has-spec: missing issue number" >&2
    exit 1
  fi
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] has-spec: view-issue $_hs_n | scan for an 'acceptance criteria' heading with a checklist item, or a spec:ready label"
    exit 0
  fi
  _hs_json="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$_hs_n" ${REPO:+--repo "$REPO"})" || {
    echo "pipeline-vcs: has-spec: could not fetch issue #$_hs_n" >&2
    exit 1
  }
  printf '%s' "$_hs_json" | _has_spec_scan
  exit $?
fi

# ── slug-for: branch-slug derivation (#199) ───────────────────────────────────
# Provider-agnostic (pure string transform, no VCS call): prints the slug
# component of `fix/issue-<N>-<slug>` / `feat/issue-<N>-<slug>` for a given
# issue title. Lowercases the title, collapses every run of non-alphanumeric
# characters to a single '-', trims leading/trailing '-', then truncates to 40
# characters (re-trimming a trailing '-' left by the cut). The fix/feat prefix
# choice itself is not this verb's job — the caller decides that from the
# title (feat/... when the title starts with "feat").
if [ "$VERB" = "slug-for" ]; then
  _sf_title="${ARGS[0]:-}"
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] slug-for: would derive a <=40-char slug from title '$_sf_title'"
    exit 0
  fi
  python3 -I -c "
import re, sys
title = sys.argv[1] if len(sys.argv) > 1 else ''
slug = re.sub(r'[^a-z0-9]+', '-', title.lower()).strip('-')
print(slug[:40].rstrip('-'))
" "$_sf_title"
  exit 0
fi

# ── forbidden-files-patterns: effective merge.forbidden_files list (#262) ────
# Provider-agnostic (pure config transform, no VCS call): prints the
# effective merge.forbidden_files patterns, one per line -- built-in
# defaults unioned with config, or replaced wholesale under
# merge.forbidden_files_replace. Single source of truth
# (_vcs_shared_forbidden_patterns) reused by check-pr-files's own deny list
# AND by pipeline-mergebase.sh, which cross-checks merge.union_paths (and
# each actual conflicting path) against this same list before ever
# mechanically resolving a conflict -- an operator widening union_paths must
# never be able to get forbidden-shaped content union-merged and pushed
# unreviewed.
if [ "$VERB" = "forbidden-files-patterns" ]; then
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] forbidden-files-patterns: print the effective merge.forbidden_files pattern list"
    exit 0
  fi
  CONFIGURED="$(cfg merge.forbidden_files)" REPLACE="$(cfg merge.forbidden_files_replace)" \
    _vcs_shared_forbidden_patterns
  exit 0
fi

# ── forbidden-files-judge: which of these paths check-pr-files refuses (#1681) ─
# Provider-agnostic too: NUL-terminated paths on stdin, `judged=<count>` and the
# forbidden ones on stdout, NUL-terminated (_vcs_shared_forbidden_judge).
# pipeline-worktree.sh asks it before it commits, pushes or saves.
if [ "$VERB" = "forbidden-files-judge" ]; then
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] forbidden-files-judge: print the paths on stdin that check-pr-files would refuse"
    exit 0
  fi
  export CONFIGURED REPLACE ALLOW PATTERNS
  CONFIGURED="$(cfg merge.forbidden_files)" REPLACE="$(cfg merge.forbidden_files_replace)" ALLOW="$(cfg merge.forbidden_files_allow)"
  PATTERNS="$(_vcs_shared_forbidden_patterns)"
  _vcs_shared_forbidden_judge paths
  exit $?
fi

# _vcs_hand_note KIND [--issue N] [--pr M] -- records a hand_note event (see
# pipeline-hooks.sh) for a call made by a person: no stage role (TALOS_ROLE) and
# not inside `talos.sh run` (TALOS_RUN_STARTED). It reads nothing from the
# provider, writes nothing on stdout and never fails the verb.
_vcs_hand_note() {
  [ "$DRY_RUN" != "true" ] && [ -z "${TALOS_ROLE:-}" ] && [ -z "${TALOS_RUN_STARTED:-}" ] \
    && [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ] || return 0
  bash "$SCRIPT_DIR/pipeline-hooks.sh" hand_note "$@" </dev/null >/dev/null || :
}

# _vcs_hand_event <event> <role> <issue> [--pr N] [--sha S] [--verdict V] [--once]
# -- records a `"source": "hand"` event (pipeline-hooks.sh hand_event) for what a
# verb proves when a person made the call: the same test as _vcs_hand_note (no
# TALOS_ROLE, not inside `talos.sh run`; a stage or a run writes these through
# `done`). Writes nothing on stdout and never fails the verb.
_vcs_hand_event() {
  [ "$DRY_RUN" != "true" ] && [ -z "${TALOS_ROLE:-}" ] && [ -z "${TALOS_RUN_STARTED:-}" ] \
    && [ -f "$SCRIPT_DIR/pipeline-hooks.sh" ] || return 0
  bash "$SCRIPT_DIR/pipeline-hooks.sh" hand_event "$@" </dev/null >/dev/null || :
}

# _vcs_hand_issue <pr> [<issue>] -- the issue a hand event belongs to: <issue>
# when the caller gave one, else the N of the PR's head ref `<type>/issue-<N>-<slug>`.
# Prints nothing (exit 1) when neither names a number.
_vcs_hand_issue() {
  local _hi_ref
  case "${2:-}" in
    ''|*[!0-9]*) ;;
    *) printf '%s\n' "$2"; return 0 ;;
  esac
  _hi_ref="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head-ref "$1" 2>/dev/null </dev/null)" || return 1
  [[ "$_hi_ref" =~ ^[^/]+/issue-([0-9]+)(-|$) ]] || return 1
  printf '%s\n' "${BASH_REMATCH[1]}"
}

# _vcs_hand_approval <pr> <role> <issue-or-empty> <sha> -- the role event a hand
# post-approval proves, its verdict the one the role's label means.
_vcs_hand_approval() {
  local _ha_verdict _ha_issue
  [ -z "${TALOS_ROLE:-}" ] && [ -z "${TALOS_RUN_STARTED:-}" ] && [ "$DRY_RUN" != "true" ] || return 0
  case "$2" in
    reviewer) _ha_verdict=APPROVED ;;
    security) _ha_verdict=CLEAR ;;
    qa) _ha_verdict=PASS ;;
    docs) _ha_verdict=pass ;;
    adversarial) _ha_verdict=approve ;;
    *) return 0 ;;
  esac
  _ha_issue="$(_vcs_hand_issue "$1" "$3")" || return 0
  _vcs_hand_event "$2" "$2" "$_ha_issue" --pr "$1" --sha "$4" --verdict "$_ha_verdict"
}

# _vcs_hand_pr_opened <pr> [<issue>] -- the pr-opened event a hand ready-pr /
# draft-pr proves, once per PR.
_vcs_hand_pr_opened() {
  local _hp_issue
  [ -z "${TALOS_ROLE:-}" ] && [ -z "${TALOS_RUN_STARTED:-}" ] && [ "$DRY_RUN" != "true" ] || return 0
  case "${1:-}" in ''|*[!0-9]*) return 0 ;; esac
  _hp_issue="$(_vcs_hand_issue "$1" "${2:-}")" || return 0
  _vcs_hand_event pr-opened orchestrator "$_hp_issue" --pr "$1" --once
}

# ── label-pr: approval-marker guard (#94) ────────────────────────────────────
# Recognised approval labels and their role names (same set as check-approval-sha).
# Two modes:
#   Default (no flag): after the label is applied, call check-approval-sha; if it
#     reports no current-head marker, print a loud WARNING to stderr and exit 0.
#     Non-fatal: profiles document label-then-stamp order; a fatal here deadlocks.
#   --require-marker: pre-apply check — fetch PR data directly, verify a marker
#     comment exists for the role being labelled; exit 1 if absent (label not applied).
#
# --require-marker is stripped from ARGS so provider functions never see it.
# _vcs_label_role <approval-label> -- the role that earns it; nothing for any other label.
_vcs_label_role() {
  case "$1" in
    qa:pass) echo qa ;; review:approved) echo reviewer ;;
    security:approved) echo security ;; adversarial:approved) echo adversarial ;; docs:done) echo docs ;;
  esac
}
# _vcs_stamped_roles <pr> -- on one line, the roles with a whole approval marker
# comment at the PR's current head. Non-zero when the PR cannot be read.
_vcs_stamped_roles() {
  local _sr_data
  _vcs_pr_id_numeric "$1" || return 1
  _gh_init
  _sr_data="$(_gh_marker_data "$1" 2>/dev/null)" || return 1
  (
    if [[ "$_sr_data" = *'spec: generation='* || "$_sr_data" = *'talos:qa-verdict '* ]]; then _vi_trust_load _gh_user_login; fi
    SPEC_SCRIPT_DIR="$SCRIPT_DIR" python3 -I -B -c "$(_vcs_shared_trust_py)"'
import json, re, sys
data = json.load(sys.stdin)
head = data.get("headRefOid")
if not head:
    sys.exit(1)
gate = spec_gate(data["comments"])
roles = set()
for c in data["comments"]:
    # Match the exact final line (#449), never a quote or a stamp embedded
    # in a later verdict. Keep the comment and its judgment together.
    marker = re.fullmatch(r"<!-- talos:approval sha=(\S+) role=([a-z]+) -->", body_last_line(c.get("body") or ""))
    if marker and marker[1] == head and (not gate or gate.allows(c, marker[2])):
        roles.add(marker[2])
print(" ".join(sorted(roles)))
' <<< "$_sr_data"
  )
}
# _vcs_label_stamped <approval-label> <stamped-roles> -- 0 when the label's role is among them.
_vcs_label_stamped() {
  local _ls_role
  _ls_role="$(_vcs_label_role "$1")"
  [ -n "$_ls_role" ] && case " $2 " in *" $_ls_role "*) return 0 ;; esac
  return 1
}
# _ADDING_APPROVAL_LABELS and _REQUIRE_MARKER are consumed by the post-dispatch block.
_REQUIRE_MARKER=false
_ADDING_APPROVAL_LABELS=""
_LABEL_PR_N=""
if [ "$VERB" = "label-pr" ] && [ "${#ARGS[@]}" -ge 1 ]; then
  _LABEL_PR_N="${ARGS[0]}"
  _lp_filtered=("${ARGS[0]}")
  _lp_i=1
  while [ "$_lp_i" -lt "${#ARGS[@]}" ]; do
    _lp_arg="${ARGS[$_lp_i]}"
    case "$_lp_arg" in
      --require-marker)
        _REQUIRE_MARKER=true ;;
      --add)
        _lp_ni=$((_lp_i + 1))
        [ "$_lp_ni" -lt "${#ARGS[@]}" ] \
          || _vcs_flag_needs_value --add "label-pr <n> [--add <label>]... [--remove <label>]... [--require-marker]"
        _lp_lbl="${ARGS[$_lp_ni]:-}"
        _lp_filtered+=("$_lp_arg" "$_lp_lbl")
        case "$_lp_lbl" in
          qa:pass|review:approved|security:approved|adversarial:approved|docs:done)
            _ADDING_APPROVAL_LABELS="$_ADDING_APPROVAL_LABELS $_lp_lbl" ;;
        esac
        _lp_i=$((_lp_ni + 1))
        continue ;;
      *)
        _lp_filtered+=("$_lp_arg") ;;
    esac
    _lp_i=$((_lp_i + 1))
  done
  ARGS=("${_lp_filtered[@]}")
  _ADDING_APPROVAL_LABELS="${_ADDING_APPROVAL_LABELS# }"

  # --require-marker: pre-apply check.  Fetch PR data and verify a marker comment
  # exists for each approval label being added.  Exit 1 (fatal) if absent.
  # Only implemented for the github provider (check-approval-sha is github-only).
  if [ "$_REQUIRE_MARKER" = "true" ] && [ -n "$_ADDING_APPROVAL_LABELS" ] \
      && [ "$DRY_RUN" != "true" ] && _vcs_is_github; then
    _lp_marker_found=false
    if _lp_stamped="$(_vcs_stamped_roles "$_LABEL_PR_N")"; then
      _lp_marker_found=true
      for _lp_lbl in $_ADDING_APPROVAL_LABELS; do
        _vcs_label_stamped "$_lp_lbl" "$_lp_stamped" || { _lp_marker_found=false; break; }
      done
    fi
    if [ "$_lp_marker_found" = "false" ]; then
      echo "pipeline-vcs: label-pr: ERROR -- --require-marker: no approval marker found at current head." >&2
      echo "pipeline-vcs: label-pr: Use post-approval to post the marker and apply the label in one step:" >&2
      printf 'pipeline-vcs:   bash scripts/pipeline-vcs.sh post-approval %s <role>\n' \
        "$_LABEL_PR_N" >&2
      exit 1
    fi
  fi
fi

# ── CI in parallel with QA (#836) ────────────────────────────────────────────
# With ci.parallel_with_qa on (`pipeline-draft-check.sh ci-parallel`, the one
# resolver) CI runs the full suite while the final QA works, so QA's approval
# needs a green required CI at the head: post-approval qa checks it, and
# `check-approval-sha <n> --require-ci` is the same read as a verb. Both use
# pr-checks-required, i.e. merge.required_checks (for example one aggregate job).

# _vcs_ci_parallel -- 0 when the effective mode is on, 1 when it is off, 2 when
# the resolver cannot answer (missing, non-zero exit, or neither `true` nor
# `false`). Fail closed: a caller treats 2 as a refusal, never as off.
_vcs_ci_parallel() {
  local _v
  [ -f "$SCRIPT_DIR/pipeline-draft-check.sh" ] || return 2
  _v="$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" ci-parallel 2>/dev/null)" || return 2
  case "$_v" in
    true) return 0 ;;
    false) return 1 ;;
    *) return 2 ;;
  esac
}

# _vcs_ci_read <pr> [<wait seconds>] -- one read of the required checks at the
# PR head. Sets _CI_KIND green | pending | failed | missing and _CI_NAMES (the
# check names, ", "-joined). pending is a check still running or not reported
# yet (pr-checks-required exit 2); missing is no usable answer at all (an empty
# merge.required_checks, an unreadable head, an unsupported provider).
_vcs_ci_read() {
  local _o _rc _w=()
  [ -z "${2:-}" ] || _w=(--wait "$2")
  _o="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-checks-required "$1" ${_w[@]+"${_w[@]}"} ${REPO:+--repo "$REPO"} 2>&1)"; _rc=$?
  _CI_NAMES=""
  case "$_rc" in
    0) _CI_KIND=green ;;
    2) _CI_KIND=pending
       _CI_NAMES="$(printf '%s\n' "$_o" | sed -n 's/^pr-checks-required: pending or missing: //p' | tail -n 1)" ;;
    1) if grep -q '^pr-checks-required: failed: ' <<<"$_o"; then
         _CI_KIND=failed
         _CI_NAMES="$(printf '%s\n' "$_o" | sed -n 's/^pr-checks-required: failed: //p' | tail -n 1)"
       else
         _CI_KIND=missing
       fi ;;
    *) _CI_KIND=missing ;;
  esac
}

# --require-ci on check-approval-sha: exit 1 with one `ci:` line unless the
# required checks are green; no `stale role=` line, so no caller strips a label
# for it. Green: the flag is dropped and the provider's own check runs as before.
if [ "$VERB" = "check-approval-sha" ]; then
  _rc_keep=() _rc_req=0
  for _rc_a in ${ARGS[@]+"${ARGS[@]}"}; do
    if [ "$_rc_a" = "--require-ci" ]; then _rc_req=1; else _rc_keep+=("$_rc_a"); fi
  done
  if [ "$_rc_req" -eq 1 ]; then
    ARGS=(${_rc_keep[@]+"${_rc_keep[@]}"})
    case "${ARGS[0]:-}" in
      '' | *[!0-9]*) ;;
      *)
        if [ "$DRY_RUN" != "true" ]; then
          _vcs_ci_read "${ARGS[0]}"
          if [ "$_CI_KIND" != green ]; then
            echo "check-approval-sha: ci: $_CI_KIND${_CI_NAMES:+: $_CI_NAMES}" >&2
            exit 1
          fi
        fi ;;
    esac
  fi
fi

# _vcs_ci_wait_budget -- the wait budget for a CI re-run: verify.ci_wait_s
# (default 900), at most the verb's own 3600 bound.
_vcs_ci_wait_budget() {
  local _b
  _b="$(cfg verify.ci_wait_s 2>/dev/null)"
  case "$_b" in '' | *[!0-9]*) _b=900 ;; esac
  [ "${#_b}" -gt 4 ] && _b=3600
  _b=$((10#$_b))
  [ "$_b" -gt 3600 ] && _b=3600
  printf '%s' "$_b"
}

# _vcs_ci_gate_qa <pr> <head sha> -- post-approval qa in parallel mode: 0 when
# the required checks at the head are green, else 1 with one refusal line
# `post-approval: qa refused: required CI <missing|pending|failed>: <names>`.
# A red check whose every failed name is in ci.known_flakes, with no
# talos:ci-rerun marker for the head yet, gets ONE rerun-ci (the marker is
# posted, so it counts toward gate merge's 2 per head) and one bounded wait;
# the approval stands only if that run is green. A name outside the list is
# never rerun here.
_vcs_ci_gate_qa() {
  local _pr="$1" _sha="$2" _flakes _name _all=1 _seen _com _cnt _tf _try _scale
  _vcs_ci_read "$_pr"
  if [ "$_CI_KIND" = failed ]; then
    _flakes="$(cfg ci.known_flakes 2>/dev/null)"
    if [ -n "$_flakes" ]; then
      _seen="$_CI_NAMES"
      while [ -n "$_seen" ]; do
        _name="${_seen%%, *}"
        if [ "$_name" = "$_seen" ]; then _seen=""; else _seen="${_seen#*, }"; fi
        grep -qxF -- "$_name" <<<"$_flakes" || _all=0
      done
    else
      _all=0
    fi
    if [ "$_all" -eq 1 ]; then
      _com="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "$_pr" ${REPO:+--repo "$REPO"} 2>/dev/null)" || _com=""
      _cnt="$(printf '%s' "$_com" | PA_MARKER="<!-- talos:ci-rerun $_sha -->" python3 -I -c "$(_vcs_shared_trust_py)
import json, os, sys
marker = os.environ.get('PA_MARKER', '')
try:
    data = json.load(sys.stdin)
except Exception:
    print('error')
    sys.exit(0)
print(sum(1 for c in data.get('comments', []) if body_last_line(c.get('body', '') or '') == marker))
")"
      case "$_cnt" in
        0)
          if bash "$SCRIPT_DIR/pipeline-vcs.sh" rerun-ci "$_pr" ${REPO:+--repo "$REPO"} >/dev/null 2>&1; then
            _tf="$(mktemp)" && [ -n "$_tf" ] || { echo "pipeline-vcs: post-approval: cannot create a temp file" >&2; return 1; }
            printf 'CI re-run 1 of 2 for this head (a known flake).\n<!-- talos:ci-rerun %s -->\n' "$_sha" > "$_tf"
            bash "$SCRIPT_DIR/pipeline-vcs.sh" comment-pr "$_pr" --body-file "$_tf" >/dev/null 2>&1 || {
              rm -f "${_tf:?}"
              echo "pipeline-vcs: post-approval: the CI re-run marker could not be posted for PR #$_pr; not re-running again" >&2
              return 1
            }
            rm -f "${_tf:?}"
            # A re-run replaces the failed check within moments; a read right after it
            # can still show the old red one, so a red answer is read again, a few times.
            _scale="${TALOS_RETRY_SLEEP_SCALE:-1}"
            case "$_scale" in '' | *[!0-9.]*) _scale=1 ;; esac
            for _try in 1 2 3; do
              _vcs_ci_read "$_pr" "$(_vcs_ci_wait_budget)"
              [ "$_CI_KIND" = failed ] || break
              [ "$_try" -lt 3 ] && sleep "$(awk -v k="$_scale" 'BEGIN { print 10 * k }')"
            done
          fi ;;
      esac
    fi
  fi
  [ "$_CI_KIND" = green ] && return 0
  echo "post-approval: qa refused: required CI $_CI_KIND${_CI_NAMES:+: $_CI_NAMES}" >&2
  return 1
}

# _vcs_queue_ejected_at <comments-json> <sha> (#1137): 0 when the PR's queue
# state is `ejected` at <sha>: its trusted comment ending in
# <!-- talos:queue --> written last carries the one data line `queue: ejected
# base=<b> head=<sha>`, with or without its ` left=<n>` (#1601; the quoted CI log
# below it is never read as data), as
# talos.sh's _TALOS_QUEUE_PY reads it. Written last is by updatedAt, else
# updated_at, else createdAt, as parsed UTC instants, a tie going to the later
# one in read-comments order; when any trusted marker's time is missing or
# unparseable, the last one in read-comments order is the state (#1553, #1566).
# That rule (STAMP, written(), newest()) has one copy, scripts/pipeline_queue_order.py,
# shared with _TALOS_QUEUE_PY (#1574); 3 when it cannot be read.
# 10 when it is not. 11 when such a comment
# exists and no author can be trusted (the login lookup was refused and
# markers.trusted_authors is not set). Any other status is a failed read: the
# caller refuses on everything but 10. The login is looked up only when a
# comment names the marker. (#1223) With a third argument `candidate`, an
# ejected state also prints the 40-hex sha of the one `Failing check: ... on
# candidate <branch> at <sha>: <url>` line above the first fence (none, or more
# than one, is 10), as _TALOS_QUEUE_PY's `candidate` reads it. A PR that left the
# queue for a label (#1694, `State: ejected. Reason: held by`) is not ejected: its
# head never failed, and an approval there is what unblocks it.
_vcs_pa_login() {
  local _o _rc=0
  _o="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" current-user ${REPO:+--repo "$REPO"} 2>/dev/null)" || _rc=$?
  [ "$_rc" -eq 1 ] && return 0   # no identity to resolve, not a refused one
  printf '%s\n' "$_o"
  return "$_rc"
}
_vcs_queue_ejected_at() {
  case "$1" in *talos:queue*) ;; *) return 10 ;; esac
  local _qe_order=""
  # The written-last rule is scripts/pipeline_queue_order.py's, read as text (a
  # builtin read, no fork); without it there is no answer, never an inline copy.
  if [ -r "$SCRIPT_DIR/pipeline_queue_order.py" ]; then
    IFS= read -r -d '' _qe_order < "$SCRIPT_DIR/pipeline_queue_order.py" || true
  fi
  [ -n "$_qe_order" ] || return 3
  (
    _vi_trust_load _vcs_pa_login
    printf '%s' "$1" | python3 -I -c "$(_vcs_shared_trust_py)$_qe_order"'
verify, trusted = load_trust()
enforced = author_check_enforced(verify, trusted)
queue = [c for c in json.load(sys.stdin).get("comments", [])
         if body_last_line(c.get("body") or "") == "<!-- talos:queue -->"]
if queue and enforced and not trusted:
    sys.exit(11)
marks = [(written(c), c) for c in queue
         if not enforced or (c.get("author") or {}).get("login") in trusted]
pick = newest(marks)
found = None if pick is None else strip_footer(pick["body"]).replace("\r\n", "\n")
above = (found or "").split("\n```")[0].split("\n")
data = [l.strip() for l in above if l.strip().startswith("queue:")]
ok = len(data) == 1 and re.match(r"queue: ejected base=\S+ head=" + sys.argv[1] + r"(?: left=[0-9]+)?\Z", data[0])
ok = ok and not any(l.strip().startswith("State: ejected. Reason: held by ") for l in above)
if ok and sys.argv[2:] == ["candidate"]:
    cand = re.compile(r"Failing check: .* on candidate \S+ at ([0-9a-f]{40}):(?: \S*)?\Z")
    shas = [m.group(1) for m in (cand.match(l.strip()) for l in above) if m]
    if len(shas) != 1:
        sys.exit(10)
    print(shas[0])
sys.exit(0 if ok else 10)
' "$2" ${3:+"$3"}
  )
}

# _pa_clear_qa_block <comments-json> <sha> <pr> [<issue>] (#1063): a QA PASS
# removes the pipeline:blocked its own FAIL applied. post-verdict records that
# with a `<!-- talos:blocked-by=qa -->` line in a blocking FAIL's comment (a
# ci-pending FAIL is a wait and carries none). The block is QA's while such a
# comment is newer than every approval marker role=qa of an earlier head; the
# approval at <sha> (a repeated call) does not end it. A block from any other
# source (a gate, a human) has no such comment and is never touched. The
# label calls are idempotent: removing an absent label is no error.
# The verdict comment must come from a trusted author, as for every marker
# reader (_vcs_shared_trust_py): anyone who can comment could otherwise forge the
# pair of lines and have a PASS lift a gate's or a person's block. With
# markers.verify_authors on and no trust set resolved (no markers.trusted_authors,
# no identity) nothing is cleared. An approval marker needs no author check:
# it can only end the clearing, never start it.
_pa_clear_qa_block() {
  local _cb_armed _cb_trusted _cb_verify _cb_user="" _cb_refused="" _cb_rc=0
  _cb_trusted="$(cfg markers.trusted_authors)"
  _cb_verify="$(cfg markers.verify_authors)"
  if [ "$_cb_verify" = "true" ]; then
    _cb_user="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" current-user ${REPO:+--repo "$REPO"} 2>/dev/null)" || _cb_rc=$?
    [ "$_cb_rc" -eq 0 ] || _cb_user=""
    [ "$_cb_rc" -ne 3 ] || _cb_refused=1
    [ "$_cb_rc" -ne 4 ] || return 1
  fi
  _cb_armed="$(printf '%s' "$1" | SPEC_SCRIPT_DIR="$SCRIPT_DIR" PA_SHA="$2" TRUSTED_AUTHORS="$_cb_trusted" VERIFY_AUTHORS="$_cb_verify" CURRENT_USER="$_cb_user" CURRENT_USER_REFUSED="$_cb_refused" TALOS_CFG="$_TALOS_CFG" python3 -I -B -c "$(_vcs_shared_trust_py)
import json, os, sys
sha = os.environ.get('PA_SHA', '')
verify, trusted = load_trust()
enforced = author_check_enforced(verify, trusted)
if verify and not enforced:
    print('no')   # trust unresolved: fail closed, clear nothing
    sys.exit(0)
try:
    data = json.load(sys.stdin)
except Exception:
    print('no')
    sys.exit(0)
armed = False
gate = spec_gate(data.get('comments', []))
for c in data.get('comments', []):
    if gate and not gate.current(c):
        continue
    last = body_last_line(c.get('body', '') or '')
    lines = [l.strip() for l in (c.get('body', '') or '').splitlines()]
    author = c.get('author', {}).get('login', '') if isinstance(c.get('author'), dict) else ''
    if last.startswith('<!-- talos:qa-verdict ') and '<!-- talos:blocked-by=qa -->' in lines:
        if enforced and author not in trusted:
            continue
        armed = True
    elif last.startswith('<!-- talos:approval ') and last.endswith(' role=qa -->') and ('sha=' + sha + ' ') not in last:
        armed = False
print('yes' if armed else 'no')
")"
  [ "$_cb_armed" = yes ] || return 0
  bash "$SCRIPT_DIR/pipeline-vcs.sh" label-pr "$3" --remove pipeline:blocked >/dev/null || {
    echo "pipeline-vcs: post-approval: label-pr failed for PR #$3" >&2
    return 1
  }
  [ -z "${4:-}" ] || bash "$SCRIPT_DIR/pipeline-vcs.sh" label-issue "$4" --remove pipeline:blocked >/dev/null || {
    echo "pipeline-vcs: post-approval: label-issue failed for issue #$4" >&2
    return 1
  }
}

# _qa_needs_human [SUMMARY] (#1095): a QA verdict body on stdin; QA reports a
# prose criterion it could not check (no harness, tool or permission) as its own
# line, `AC<n> prose unverified (<why>)`. Detection is broad: any line with an
# AC id and "prose unverified". Exit 10: no such line, nothing printed.
# Otherwise the body is printed with those lines listed under a "Needs a human"
# heading: a line that says only that (markdown around it allowed) is moved
# there, one with more text is also left in place. The exit status says whether
# anything else, SUMMARY included, could be a failure: 0 yes; 11 no. "No" is
# strict, because a defect read as harmless is never blocked: each other line
# must be blank or, to its end, a code fence, a non-failing line `qa-run`
# prints, or a report line agents/qa.md and the QA prompt require (the targeted
# run skip, the candidate gate, the all-green `CI per-job results` table). A new
# wording of one of those belongs in QUIET.
_qa_needs_human() {
  python3 -I -c '
import re, sys
AC = re.compile(r"\bAC\d+\b", re.I)
WORDS = re.compile(r"\bprose[\s-]+unverified\b", re.I)
BULLET = re.compile(r"^[-*+]\s+(?:\[[ xX]?\]\s+)?")
ONLY = re.compile(r"(?:[-*+]\s+)?(?:\[[ xX]?\]\s+)?[`*_]*(AC\d+)[`*_]*(?::[`*_]*)?\s+prose unverified\s+"
                  r"\(((?:[^()]|\([^()]*\))+)\)[`*_]*\.?", re.I)
HEAD = re.compile(r"(?:#{1,6}\s*|\*\*)Needs a human:?(?:\*\*)?:?", re.I)
SHA = r"[0-9a-f]{7,64}"
RED = SHA + r"(?:\+tests)?"  # a red commit, or the fallback red tree (#1153)
GREEN = r"green@head(?: frozen@head)?"
# One path token with a "." or "/"; the first of them splits it one way only.
PATHS = r"[\w()\[\]-]*[./][\w./()\[\]-]*"
VIDEO = (r"no e2e spec touched by the PR|no recording found for the touched spec\(s\)"
         r"|over the \d+ MB cap|upload failed \(exit \d+\)|verify\.e2e_artifacts\.dir and include are not set")
QUIET = re.compile("|".join([
    r"",
    r"```[A-Za-z]*",
    r"AC\d+ red@" + RED + " " + GREEN,
    r"AC\d+ " + GREEN + r" \(red: missing\)",
    r"AC\d+ guard green@head \(green at red@" + RED + r"\)",
    r"AC\d+ prose hand-checked",
    r"AC\d+ PASS same red@" + RED + " " + GREEN,
    r"AC\d+ PASS same " + GREEN + r" \(red: missing\)",
    r"AC\d+ PASS covered green@head",
    r"AC\d+ weakened-ack \(red-commit test fails at head; changed on purpose: [^()]*\)",
    r"qa-run: issue #\d+ PR #\d+ head " + SHA + r" red (?:none|" + RED + r") runner [\w-]+ tests (?:none|"
    + PATHS + r"(?: " + PATHS + r")*)",
    r"qa-run: verdict PASS \((?:prose only: \d+ criteria to hand-check; no tests to run"
    r"|\d+ test criteria green,(?: \d+ same,)? \d+ prose to hand-check)\)(?: e2e ok)?",
    r"qa-run: unverifiable prose policy: note \(report one you cannot check as .AC<n> prose unverified "
    r"\(<why>\).; it is not a FAIL\)",
    r"qa-run: e2e ok",
    r"qa-run: e2e artifacts (?:none found in \S+|upload failed \(exit \d+\)"
    r"|kept the first \d+ of \d+ files \(max_files \d+\)|skipped \d+ file\(s\) over the \d+ MB total \(max_mb\))",
    r"qa-run: work video (?:attached \(\d+ file\(s\)\)|skipped \d+ file\(s\) over the \d+ MB cap"
    r"|not attached \((?:" + VIDEO + r")\))",
    r"qa-run: targeted_commands from \S+",
    r"qa-run: PR #\d+.s branch is held by another worktree; running detached at " + SHA,
    r"note: (?:(?:no test file to run|the head run left tracked files modified"
    r"|(?:no test file exists at|could not check out) the red commit " + RED + r"); red proof skipped"
    r"|(?:no red commit found after the merge-base with \S+"
    r"|red commit " + SHA + r" is not tests-only \((?:[^()]|\([^()]*\))*\))"
    r"; red proof (?:skipped|from " + SHA + r"\+tests))",
    r"note: frozen run: \S+ differs from red commit " + SHA,
    r"[Tt]argeted run skipped: (?:CI is the full run \(merge\.required_checks\)"
    r"|CI ran the tests this change selects \(merge\.required_checks\)"
    r"|estimated \d+ ?s over budget; CI is the full run)",
    r"CI: the merge-queue candidate is the gate \(merge\.queue_ci: candidate\)",
    r"(?:#{1,6} )?(?:\*\*)?.?CI per-job results.?(?: table)?(?: \(head " + SHA + r"\))?:?(?:\*\*)?:?",
    r"\|\s*[Jj]ob\s*\|\s*[Rr]esult\s*\|(?:\s*(?:[Kk]nown )?[Ff]lake(?: named)?\s*\|)?",
    r"\|(?:\s*:?-+:?\s*\|)+",
    r"\|[^|]*\|\s*(?:pass|passed|success|green|skipping|skipped)\s*\|(?:\s*(?:-|–|—|none|no|n/a)?\s*\|)?",
]))
def quiet(line):
    s = line.strip()
    if ONLY.fullmatch(s):
        return True
    s = re.sub(r"^[-*+]\s+", "", s)
    s = s[:-1] if s.endswith(".") else s
    if s.count("`") == 2 and s[:1] == "`" and s[-1:] == "`":
        s = s[1:-1]
        s = s[:-1] if s.endswith(".") else s
    return QUIET.fullmatch(s) is not None
found, rest = [], []
for line in sys.stdin.buffer.read().decode("utf-8", "surrogateescape").split("\n"):
    s = line.strip()
    m = ONLY.fullmatch(s)
    if m:
        found.append("- %s prose unverified (%s)" % (m.group(1).upper(), m.group(2)))
    elif not HEAD.fullmatch(s):
        rest.append(line)
        plain = re.sub(r"[*_`~]", " ", s)
        if AC.search(plain) and WORDS.search(plain):
            found.append("- " + BULLET.sub("", s))
if not found:
    sys.exit(10)
parts = ["\n".join(rest).strip(), "### Needs a human\n\n" + "\n".join(found)]
sys.stdout.buffer.write(("\n\n".join(p for p in parts if p) + "\n").encode("utf-8", "surrogateescape"))
summary = (sys.argv[1] if len(sys.argv) > 1 else "").split("\n")
sys.exit(11 if all(quiet(l) for l in rest + summary) else 0)
' "${1:-}"
}
# qa.unverifiable: `fail` or, for every other value, the default `note`.
_qa_unverifiable() { if [ "$(cfg qa.unverifiable)" = fail ]; then echo fail; else echo note; fi; }

# The prompt publishes one atomic receipt per judging role and PR. A `run`
# carries its original ID and SHA through the runner: a superseding dispatch,
# a different checkout with no receipt, or a stripped runner environment must
# never silently turn the call into a manual approval. Inline prompts supply
# the same pair. Only a standalone call with no dispatch may use the live head.
_vcs_judgment() {
  local _pr="$1" _role="$2" _sd _path _record _pattern
  _judged_start=""; _judged_sha=""; _judged_epoch=""
  if [ "${TALOS_ROLE:-$_role}" != "$_role" ] || [ "${TALOS_PR:-$_pr}" != "$_pr" ]; then
    echo "pipeline-vcs: $VERB: $_role on PR #$_pr does not match the dispatched stage" >&2
    return 1
  fi
  # A full docs stage commits before stamping; a read-only delta judgment
  # must sign exactly the supplied head just like any other reviewer.
  [ "$_role" != docs ] || [ -n "${TALOS_RESULT_CONTEXT:-}" ] || return 0
  . "$SCRIPT_DIR/pipeline-paths.sh"
  _sd="$(_talos_state_dir 2>/dev/null)" || _sd=""
  _path="$_sd/stage-start/$_role-pr$_pr"
  if [ -z "$_sd" ] || { [ ! -e "$_path" ] && [ ! -L "$_path" ]; }; then
    [ -z "${TALOS_ROLE:-}${TALOS_RUN_STARTED:-}${TALOS_DISPATCH_ID:-}${TALOS_DISPATCH_SHA:-}${TALOS_PR:-}" ] && return 0
  elif [ ! -L "$_sd/stage-start" ] && [ -f "$_path" ] && [ ! -L "$_path" ] && _record="$(cat "$_path")"; then
    _pattern='^([0-9]+) ([0-9a-f]{40}) ([0-9][0-9-]{0,79})( ([0-9a-f]{32}))?$'
    if [[ "$_record" =~ $_pattern ]]; then
      _judged_start="${BASH_REMATCH[1]}"
      _judged_sha="${BASH_REMATCH[2]}"
      _judged_epoch="${BASH_REMATCH[5]:-}"
      if [ "${BASH_REMATCH[3]}" = "${TALOS_DISPATCH_ID:-}" ] \
        && [ "${TALOS_DISPATCH_SHA:-}" = "$_judged_sha" ]; then
        return 0
      fi
    fi
  fi
  echo "pipeline-vcs: $VERB: missing or mismatched $_role dispatch snapshot for PR #$_pr; dispatch again" >&2
  return 1
}

# The provider read validates the dispatch revision; it never replaces it.
_vcs_judged_head() {
  local _live
  _live="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head "$1" ${REPO:+--repo "$REPO"} 2>/dev/null)" || {
    echo "pipeline-vcs: $VERB: could not resolve head SHA for PR #$1" >&2
    return 1
  }
  if [[ ! "$_live" =~ ^[0-9a-f]{40}$ ]]; then
    echo "pipeline-vcs: $VERB: invalid SHA from pr-head: SHA must be 40 hex chars, got ${#_live}: '$_live'" >&2
    return 1
  fi
  if [ -n "$_judged_sha" ] && [ "$_live" != "$_judged_sha" ]; then
    echo "pipeline-vcs: $VERB: PR #$1 head moved since dispatch ($_judged_sha -> $_live); dispatch again" >&2
    return 1
  fi
  printf '%s' "${_judged_sha:-$_live}"
}

# #1744: the same invalidation applies to normal idempotence, a lost-label
# repair and retries of an interrupted same-head dispatch. A fresh call must
# present the generation it saw at stage start, never inherit one from here.
# With no generation, a trusted QA FAIL and a trusted QA PASS each end the other:
# neither is a duplicate of one from before its opposite.
_vcs_spec_duplicate() (
  case "$1" in
    *'spec: generation='* | *'talos:qa-verdict '* | *'talos:approval '*)
      _vi_trust_load _vcs_pa_login
      TALOS_COMMENT_HEADER="$(cfg comments.header)"
      export TALOS_COMMENT_HEADER ;;
  esac
  SPEC_SCRIPT_DIR="$SCRIPT_DIR" python3 -I -B -c "$(_vcs_shared_trust_py)"'
import json, re, sys
marker, role, recover, epoch = sys.argv[1:]
try:
    comments = json.load(sys.stdin)["comments"]
except (ValueError, KeyError, TypeError):
    sys.exit("pipeline-vcs: could not parse comments for duplicate check")
gate = spec_gate(comments)
if role != "docs" and recover != "1" and epoch != (gate.epoch if gate else ""):
    sys.exit("pipeline-vcs: spec changed since dispatch; dispatch again")
verify, trusted = load_trust()
approval = re.compile(r"<!-- talos:approval sha=[0-9a-f]+ role=" + re.escape(role) + r" -->")
posting_pass = approval.fullmatch(marker)
found = False
for c in reversed(comments):
    last = body_last_line(c.get("body") or "")
    if last != marker and not (posting_pass and approval.fullmatch(last)):
        continue
    if gate and not gate.allows(c, role):
        continue
    if verify:
        if os.getenv("CURRENT_USER_REFUSED") == "failed" or (not trusted and last == marker):
            sys.exit("pipeline-vcs: cannot verify verdict author: check login or markers.trusted_authors")
        author = c.get("author")
        if not isinstance(author, dict) or author.get("login") not in trusted:
            continue
    # As in check-approval-sha, a newer trusted approval supersedes the
    # earlier one even if the branch has since returned to the old SHA.
    found = last == marker
    break
print("found" if found else "none")
' "$2" "$3" "$4" "${_judged_epoch:-}" <<< "$1"
)

# ── post-approval: atomic marker-post + label (#146) ─────────────────────────
# github, github-api and azure (and gitlab, #736). For other providers, exit 1.
#
# Issue #128 note: post-approval is the single controlled surface through which
# all approval markers enter the system. Future provenance work (signed markers,
# dispatch-chain verification) instruments here. Do not add --skip-validation,
# --no-label, --raw-marker, or any bypass flag.
#
# Failure modes eliminated for stages that use this verb:
#   - Marker posted without <!-- --> wrapper (verb constructs wrapper always)
#   - sha=PLACEHOLDER_NOT_REAL (SHA always fetched from PR head, never caller-supplied)
#   - Correct marker posted, label never applied (verb does both atomically)
# Hand-construction of approval markers remains possible and remains the
# caller's responsibility -- these failures are eliminated for verb users only.
if [ "$VERB" = "post-approval" ]; then
  if [ "$PROVIDER" != "github" ] && [ "$PROVIDER" != "github-api" ] && [ "$PROVIDER" != "azure" ] && [ "$PROVIDER" != "gitlab" ]; then
    echo "pipeline-vcs: post-approval: not implemented for provider '$PROVIDER'" >&2
    exit 1
  fi

  _pa_n="${ARGS[0]:-}"
  _pa_role="${ARGS[1]:-}"
  _pa_body_file=""
  _pa_issue=""
  _pa_recover=0
  _pa_i=2
  while [ "$_pa_i" -lt "${#ARGS[@]}" ]; do
    case "${ARGS[$_pa_i]}" in
      --recover-only) _pa_recover=1; _pa_i=$((_pa_i + 1)) ;;
      --body-file)
        _pa_ni=$((_pa_i + 1))
        _pa_body_file="${ARGS[$_pa_ni]:-}"
        _pa_i=$((_pa_ni + 1))
        ;;
      --issue)
        _pa_ni=$((_pa_i + 1))
        _pa_issue="${ARGS[$_pa_ni]:-}"
        _pa_i=$((_pa_ni + 1))
        ;;
      *) _pa_i=$((_pa_i + 1)) ;;
    esac
  done
  if [ -n "$_pa_issue" ]; then
    case "$_pa_issue" in
      *[!0-9]*)
        echo "pipeline-vcs: post-approval: --issue must be an issue number, got '$_pa_issue'" >&2
        exit 1
        ;;
    esac
  fi

  # Validate PR number
  if [ -z "$_pa_n" ]; then
    echo "pipeline-vcs: post-approval: missing PR number" >&2
    exit 1
  fi
  case "$_pa_n" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: post-approval: PR number must be an integer, got '$_pa_n'" >&2
      exit 1
      ;;
  esac

  # Validate role -- same set as check-approval-sha VALID_ROLES (#128).
  # Single source of truth: scripts/pipeline-contract.sh's
  # TALOS_APPROVAL_ROLES/TALOS_APPROVAL_LABELS (#178) -- never hand-restate
  # this list or the role->label mapping below. _vcs_shared_contract_env
  # both sources the contract (idempotent) and falls back to the pre-#178
  # literals if pipeline-contract.sh is missing (partial install/sync), so
  # TALOS_APPROVAL_ROLES/TALOS_APPROVAL_LABELS are guaranteed set here.
  _vcs_shared_contract_env
  # "docs, qa, reviewer, security" -- same sorted, comma-joined wording
  # check-approval-sha's unknown-role diagnostic uses, built from the
  # contract array rather than hand-restated (#178).
  _pa_valid_roles_msg="$(printf '%s\n' "${TALOS_APPROVAL_ROLES[@]}" | sort | paste -sd, -)"
  _pa_valid_roles_msg="${_pa_valid_roles_msg//,/, }"
  if [ -z "$_pa_role" ]; then
    echo "pipeline-vcs: post-approval: missing role (valid: ${_pa_valid_roles_msg})" >&2
    exit 1
  fi
  _pa_role_valid=false
  _pa_label=""
  for _pa_i2 in "${!TALOS_APPROVAL_ROLES[@]}"; do
    if [ "${TALOS_APPROVAL_ROLES[$_pa_i2]}" = "$_pa_role" ]; then
      _pa_role_valid=true
      _pa_label="${TALOS_APPROVAL_LABELS[$_pa_i2]%%|*}"
      break
    fi
  done
  if [ "$_pa_role_valid" = "false" ]; then
    echo "pipeline-vcs: post-approval: unknown role '$_pa_role' (valid: ${_pa_valid_roles_msg})" >&2
    exit 1
  fi

  # (#699) a body that is not a regular file (`-`, /dev/stdin, a pipe) can be
  # read once: the emptiness check would drain it and the post would write
  # nothing. Copy it to a temp file now; every later read uses the copy.
  # --recover-only posts nothing, so it never reads stdin.
  _pa_body_arg="$_pa_body_file"
  _pa_body_stdin=0
  if [ "$_pa_recover" -eq 0 ] && [ -n "$_pa_body_file" ]; then
    case "$_pa_body_file" in
      - | /dev/stdin | /dev/fd/* | /proc/self/fd/*) _pa_body_stdin=1 ;;
      *) if [ -e "$_pa_body_file" ] && [ ! -f "$_pa_body_file" ]; then _pa_body_stdin=1; fi ;;
    esac
  fi
  if [ "$_pa_body_stdin" -eq 1 ]; then
    _pa_body_copy="$(mktemp)" && [ -n "$_pa_body_copy" ] || {
      echo "pipeline-vcs: post-approval: cannot create a temp file for --body-file '$_pa_body_arg'" >&2
      exit 1
    }
    _talos_on_exit 'rm -f "$_pa_body_copy"'
    _pa_body_src="$_pa_body_file"
    [ "$_pa_body_src" != "-" ] || _pa_body_src=/dev/stdin
    cat "$_pa_body_src" > "$_pa_body_copy" 2>/dev/null || : > "$_pa_body_copy"
    _pa_body_file="$_pa_body_copy"
  fi

  # Validate body-file if provided
  if [ -n "$_pa_body_file" ] && [ ! -r "$_pa_body_file" ]; then
    echo "pipeline-vcs: post-approval: --body-file: cannot read '$_pa_body_file'" >&2
    exit 1
  fi

  # Recovery can only restore an existing marker at the current head.
  _judged_sha=""
  [ "$_pa_recover" -eq 1 ] || _vcs_judgment "$_pa_n" "$_pa_role" || exit 1

  # (#661) reviewer and security approvals carry their review: a bare marker, or
  # a body file left over from an earlier run, would stamp the gate over no
  # review or another PR's. Not --recover-only (it posts nothing), not qa/docs.
  if [ "$_pa_recover" -eq 0 ] && { [ "$_pa_role" = "reviewer" ] || [ "$_pa_role" = "security" ]; }; then
    if [ -z "$_pa_body_file" ]; then
      echo "pipeline-vcs: post-approval: $_pa_role approval requires --body-file with the review text" >&2
      exit 1
    fi
    if [ -z "$(tr -d '[:space:]' < "$_pa_body_file")" ]; then
      echo "pipeline-vcs: post-approval: --body-file '$_pa_body_arg' is empty; the $_pa_role review text is required" >&2
      exit 1
    fi
    # A stdin body is fresh by construction (#699).
    if [ -n "$_judged_start" ] && [ "$_pa_body_stdin" -eq 0 ]; then
      _pa_mtime="$(python3 -I -c 'import os,sys; print(int(os.path.getmtime(sys.argv[1])))' "$_pa_body_file")" || _pa_mtime=""
      if [ -z "$_pa_mtime" ] || [ "$_pa_mtime" -lt "$_judged_start" ]; then
        echo "pipeline-vcs: post-approval: --body-file '$_pa_body_file' is stale (older than this $_pa_role stage's start); write a fresh review for this PR" >&2
        exit 1
      fi
    fi
  fi

  # (#1095) a QA approval lists the prose criteria QA could not check under
  # "Needs a human"; qa.unverifiable: fail makes any such line a FAIL instead,
  # so no approval is posted. The caller's body file is left as it is.
  if [ "$_pa_role" = qa ] && [ "$_pa_recover" -eq 0 ] && [ -n "$_pa_body_file" ]; then
    _pa_nh_rc=0
    _pa_nh="$(_qa_needs_human < "$_pa_body_file")" || _pa_nh_rc=$?
    case "$_pa_nh_rc" in
      10) ;;
      0 | 11)
        if [ "$(_qa_unverifiable)" = fail ]; then
          echo "pipeline-vcs: post-approval: qa refused: qa.unverifiable is fail and the verdict names an unverified prose criterion; record the FAIL with post-verdict $_pa_n qa --fail" >&2
          exit 1
        fi
        _pa_nh_file="$(mktemp)" && [ -n "$_pa_nh_file" ] || {
          echo "pipeline-vcs: post-approval: cannot create a temp file for the verdict" >&2
          exit 1
        }
        _talos_on_exit 'rm -f "$_pa_nh_file"'
        printf '%s\n' "$_pa_nh" > "$_pa_nh_file"
        _pa_body_file="$_pa_nh_file"
        ;;
      *)
        echo "pipeline-vcs: post-approval: cannot read the verdict body" >&2
        exit 1
        ;;
    esac
  fi

  if [ "$DRY_RUN" = "true" ]; then
    printf '[dry-run] post-approval: would fetch head SHA for PR #%s, post marker role=%s, add label %s\n' \
      "$_pa_n" "$_pa_role" "$_pa_label"
    exit 0
  fi

  # (#554) This pass shares one set of reads between the verbs it spawns (see
  # "Per-pass read cache"): the PR, its comments and the login are read once
  # before the writes and once after them. _talos_on_exit removes the directory.
  _pa_ci_flag=""
  _pa_cache="$(mktemp -d "${TMPDIR:-/tmp}/talos-pass.XXXXXX" 2>/dev/null)" && {
    printf '%s' "$$" > "$_pa_cache/owner" && export TALOS_PASS_CACHE="$_pa_cache" \
      && _talos_on_exit 'rm -rf "$_pa_cache"'
  }

  # (#549) Tag the calling stage's worktree for its issue, so the sweeps and the
  # post-merge `remove <N>` find it (#240). Best effort: the main checkout is
  # refused by `tag`, and a stage with no worktree has nothing to tag.
  if [ -n "$_pa_issue" ] && [ -f "$SCRIPT_DIR/pipeline-worktree.sh" ]; then
    bash "$SCRIPT_DIR/pipeline-worktree.sh" tag "$_pa_issue" >/dev/null 2>&1 || :
  fi

  # (#549) The verb checks its own stamp, so no stage runs a second command to
  # confirm it. Only "all approval labels are current" counts as ok:
  # check-approval-sha also exits 0 for "no approval labels present", which here
  # means the label never landed. Another role's stale approval (reported as a
  # `stale role=<other>` line, and never this role's) is that role's gate to
  # clear, so it does not fail this stamp; it is named on the line. Anything
  # else -- an unreadable PR, a stale entry of this role, no stale list at all
  # -- fails closed. Prints the one result line; its exit status is the verb's.
  # $1 = what was done ("marker posted and qa:pass label applied").
  _pa_result() {
    local _r_out _r_rc _r_why _r_stale
    _r_out="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" check-approval-sha "$_pa_n" --stale-list \
      ${_pa_ci_flag:+"$_pa_ci_flag"} ${REPO:+--repo "$REPO"} 2>&1)"; _r_rc=$?
    if [ "$_r_rc" -eq 0 ] && grep -q 'all approval labels are current' <<<"$_r_out"; then
      _vcs_hand_note approval-posted --pr "$_pa_n" --role "$_pa_role" ${_pa_issue:+--issue "$_pa_issue"}
      _vcs_hand_approval "$_pa_n" "$_pa_role" "$_pa_issue" "$_pa_sha"
      printf 'post-approval: PR #%s %s %s; stamp ok\n' "$_pa_n" "$_pa_role" "$1"
      return 0
    fi
    _r_stale="$(printf '%s\n' "$_r_out" | sed -n 's/^stale role=\([a-z]*\) label=.*/\1/p' | paste -sd, -)"
    if [ "$_r_rc" -ne 0 ] && [ -n "$_r_stale" ]; then
      case ",$_r_stale," in
        *",$_pa_role,"*) ;;
        *)
          _vcs_hand_note approval-posted --pr "$_pa_n" --role "$_pa_role" ${_pa_issue:+--issue "$_pa_issue"}
          _vcs_hand_approval "$_pa_n" "$_pa_role" "$_pa_issue" "$_pa_sha"
          printf 'post-approval: PR #%s %s %s; stamp ok (stale elsewhere: %s)\n' "$_pa_n" "$_pa_role" "$1" "$_r_stale"
          return 0
          ;;
      esac
    fi
    _r_why="$(printf '%s\n' "$_r_out" | grep -v '^[[:space:]]*$' | head -n 1 | tr -cd '[:print:]' | cut -c1-160)"
    printf 'post-approval: PR #%s %s %s; stamp FAILED (check-approval-sha rc=%s: %s)\n' \
      "$_pa_n" "$_pa_role" "$1" "$_r_rc" "${_r_why:-no output}"
    return 1
  }

  _pa_sha="$(_vcs_judged_head "$_pa_n")" || exit 1
  case "$_pa_role:$_pa_recover" in
    reviewer:0 | security:0 | adversarial:0)
      if [ -n "$_judged_sha" ] && ! python3 -I -B "$SCRIPT_DIR/talos_review.py" coverage "$_pa_body_file" "$_pa_sha"; then
        echo "pipeline-vcs: post-approval: missing or stale review coverage" >&2
        exit 1
      fi ;;
  esac

  # (#836) CI in parallel with QA: the qa approval needs a green required CI at
  # this head. In every other mode, and for docs, a required check that is red at
  # the head still refuses the stamp (#1137); green, pending or missing do not.
  # Checked before anything is posted, so a refusal leaves no marker and no
  # label. --recover-only re-applies a stamp earned earlier and posts nothing, so
  # it is not gated here (gate merge reads CI itself).
  # The self-check after the writes passes --require-ci in the parallel mode.
  _pa_gated=0
  case "$_pa_role:$_pa_recover" in qa:0 | docs:0) _pa_gated=1 ;; esac
  if [ "$_pa_gated" -eq 1 ]; then
    _pa_par_rc=1
    if [ "$_pa_role" = qa ]; then
      _pa_par_rc=0
      _vcs_ci_parallel || _pa_par_rc=$?
    fi
    case "$_pa_par_rc" in
      0)
        _pa_ci_flag="--require-ci"
        _vcs_ci_gate_qa "$_pa_n" "$_pa_sha" || exit 1
        ;;
      1)
        # The queue's candidate CI mode (#1081): the PR has no CI of its own (it is a
        # draft the merge queue merges after its candidate's CI), so a missing or
        # pending required CI is no reason to refuse; a required check that ran on
        # this head and is red still is.
        if [ -n "$(cfg merge.required_checks)" ] \
          || { [ -f "$SCRIPT_DIR/pipeline-draft-check.sh" ] \
            && [ "$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" queue-ci 2>/dev/null)" = candidate ]; }; then
          _vcs_ci_read "$_pa_n"
          if [ "$_CI_KIND" = failed ]; then
            echo "post-approval: $_pa_role refused: required CI failed${_CI_NAMES:+: $_CI_NAMES}" >&2
            exit 1
          fi
        fi
        ;;
      *)
        # The resolver could not answer: QA ran with no pre-QA CI wait in this
        # mode, so skipping the check could approve a red head. Refuse.
        echo "pipeline-vcs: post-approval: qa refused: ci.parallel_with_qa could not be resolved" >&2
        exit 1
        ;;
    esac
  fi

  # (#1687) A docs marker says the docs change is in this head, and a label
  # taken off later does not take the marker back. So none is posted from a
  # clone that still holds part of that change.
  if [ "$_pa_role:$_pa_recover" = docs:0 ]; then
    _pa_ref="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head-ref "$_pa_n" ${REPO:+--repo "$REPO"} 2>/dev/null)" && [ -n "$_pa_ref" ] || {
      echo "post-approval: docs refused: cannot read the head branch of PR #$_pa_n" >&2
      exit 1
    }
    _pa_why="$(bash "$SCRIPT_DIR/pipeline-worktree.sh" docs-pushed "$_pa_ref" "$_pa_sha" 2>&1)" || {
      echo "post-approval: docs refused: ${_pa_why##*docs-pushed: }" >&2
      exit 1
    }
  fi

  # Construct the marker body. The marker is a fixed template with only two
  # interpolated values: the SHA (validated 40-char hex from headRefOid) and
  # the role (validated member of _PA_VALID_ROLES). No config text, no API
  # response text, no caller-supplied strings enter the marker value (PR #68).
  _pa_marker="<!-- talos:approval sha=${_pa_sha} role=${_pa_role} -->"

  # ── Duplicate-marker detection (#172, restores what d7aedf2 removed) ──────
  # Fetch every PR comment (paginated via the shared read-comments verb --
  # _gh_comments; see the read-comments arm) and check whether this exact marker
  # already exists as the last non-whitespace line of any comment (same
  # last-line rule as read-attempt/check-approval-sha, #79). A different SHA
  # is a different marker string and always posts (re-stamp after a head
  # change). Fail-closed: if the fetch itself cannot complete, post nothing.
  _pa_comments_json="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "$_pa_n" \
    ${REPO:+--repo "$REPO"} 2>/dev/null)"
  _pa_comments_rc=$?
  if [ $_pa_comments_rc -ne 0 ] || [ -z "$_pa_comments_json" ]; then
    echo "pipeline-vcs: post-approval: could not fetch PR #$_pa_n comments for duplicate check" >&2
    exit 1
  fi
  # (#1137) A head the merge queue ejected failed its candidate's CI: no qa or
  # docs stamp for it, whatever the PR's own checks say.
  # Only "not ejected" (10) lets the stamp through: an unjudged state refuses.
  if [ "$_pa_gated" -eq 1 ]; then
    _pa_ej_rc=0
    _vcs_queue_ejected_at "$_pa_comments_json" "$_pa_sha" || _pa_ej_rc=$?
    case "$_pa_ej_rc" in
      10) ;;
      0) _pa_ej_why="the merge queue ejected this head (talos:queue); push a fix first" ;;
      11) _pa_ej_why="cannot tell whether the merge queue ejected this head: the login lookup was refused and markers.trusted_authors is not set; set it or fix the token, then run again" ;;
      *) _pa_ej_why="cannot tell whether the merge queue ejected this head: reading talos:queue failed (rc=$_pa_ej_rc); run again" ;;
    esac
    if [ "$_pa_ej_rc" -ne 10 ]; then
      echo "post-approval: $_pa_role refused: $_pa_ej_why" >&2
      exit 1
    fi
  fi
  _pa_dup="$(_vcs_spec_duplicate "$_pa_comments_json" "$_pa_marker" "$_pa_role" "$_pa_recover")" || exit 1
  if [ "$_pa_dup" = "found" ]; then
    echo "pipeline-vcs: post-approval: $_pa_role marker already exists at $_pa_sha; not posting again" >&2
    # Apply the label defensively — a missing label alongside an existing
    # marker must still self-heal (label-pr is idempotent).
    bash "$SCRIPT_DIR/pipeline-vcs.sh" label-pr "$_pa_n" --add "$_pa_label" >/dev/null || {
      echo "pipeline-vcs: post-approval: label-pr failed for PR #$_pa_n" >&2
      exit 1
    }
    [ "$_pa_role" != qa ] || _pa_clear_qa_block "$_pa_comments_json" "$_pa_sha" "$_pa_n" "$_pa_issue" || exit 1
    _pa_result "marker already present at $_pa_sha; $_pa_label label ensured"
    exit $?
  fi
  # --recover-only (#521): a stamp is only ever re-applied on its marker at the
  # current head. With none (the head moved, or the stamp was never earned),
  # nothing is posted and no label is applied: exit 3.
  if [ "$_pa_recover" -eq 1 ]; then
    echo "pipeline-vcs: post-approval: --recover-only: no $_pa_role marker at $_pa_sha; nothing posted, no label applied" >&2
    exit 3
  fi

  if [ -n "${_judged_epoch:-}" ]; then
    _pa_marker="spec: judged=$_judged_epoch"$'\n'"$_pa_marker"
  fi
  _pa_tmpfile="$(mktemp)"
  # (#169) composable hook, not a bare `trap ... EXIT` -- pipeline-cfg-cache.sh
  # already registered its own cleanup for the config cache dir, and a bare
  # `trap ... EXIT` here would silently clobber it.
  _talos_on_exit 'rm -f "$_pa_tmpfile"'
  if [ -n "$_pa_body_file" ]; then
    cat "$_pa_body_file" > "$_pa_tmpfile"
    printf '\n%s\n' "$_pa_marker" >> "$_pa_tmpfile"
  else
    printf '%s\n' "$_pa_marker" > "$_pa_tmpfile"
  fi

  # Post via comment-pr so write-time validation (#110/#132) applies automatically.
  # No _TALOS_POST_APPROVAL_INTERNAL guard needed: comment-pr is invoked as a
  # subprocess whose stderr is captured into _pa_comment_url via 2>&1 -- any
  # marker-detection warning it emits is absorbed into the output variable and
  # not forwarded to the caller's stderr. Do not re-add the guard: it was
  # blocked on #151 as an externally-settable bypass.
  _pa_comment_url=""
  _pa_comment_url="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" comment-pr "$_pa_n" \
    --body-file "$_pa_tmpfile" 2>&1)" || {
    echo "pipeline-vcs: post-approval: comment-pr failed for PR #$_pa_n" >&2
    rm -f "$_pa_tmpfile"
    exit 1
  }
  rm -f "$_pa_tmpfile"
  # (#661) a reviewer or security body is consumed: the next run cannot reuse
  # it. docs and qa bodies stay: the docs gate reads its stamp body again.
  case "$_pa_role" in
    reviewer | security) [ -z "$_pa_body_file" ] || [ "$_pa_body_stdin" -eq 1 ] || rm -f "$_pa_body_file" ;;
  esac

  # Apply approval label via label-pr (both halves in one operation --
  # label-without-marker eliminated (marker posts first); marker-without-label
  # remains possible if label-pr fails, surfaced loudly by exit 1 -- #144).
  # Do NOT pass --repo here: label-pr's _parse_label_args has no --repo case,
  # so it falls through to the catch-all and treats "--repo" as a label name.
  # label-pr resolves $REPO independently from the config.
  bash "$SCRIPT_DIR/pipeline-vcs.sh" label-pr "$_pa_n" --add "$_pa_label" >/dev/null || {
    echo "pipeline-vcs: post-approval: label-pr failed for PR #$_pa_n" >&2
    exit 1
  }
  [ "$_pa_role" != qa ] || _pa_clear_qa_block "$_pa_comments_json" "$_pa_sha" "$_pa_n" "$_pa_issue" || exit 1

  _pa_result "marker posted and $_pa_label label applied"
  exit $?
fi

# ── post-verdict: QA's FAIL verdict in one call (#814) ───────────────────────
# github, github-api, azure and gitlab, as post-approval. The FAIL counterpart of
# post-approval for role qa only: renders the qa-verdict template (comments.
# templates_dir, else the install's own copy, so it never depends on the cwd),
# appends `<!-- talos:qa-verdict sha=<PR head> digest=<sha256> -->` (a fixed
# template with only the validated SHA and the hex digest of the rendered text
# before it interpolated), posts it via comment-pr, then blocks the PR
# (pipeline:blocked added, pipeline:review removed) and with --issue the issue.
# One verdict comment per head and verdict content (#1109): a call whose marker
# (SHA and digest) is already a comment's last line posts nothing and still
# ensures the labels; a different FAIL on the same head is posted. The body is the DETAILS text; SUMMARY is
# --summary or the body's first non-blank line (200 characters at most).
_pv_labels() {  # block the PR (and the issue): label-pr/label-issue are idempotent
  # A ci-pending FAIL (#1028, #1063) is a wait, not a defect: nothing is blocked.
  [ "$_pv_cip" -eq 0 ] || return 0
  bash "$SCRIPT_DIR/pipeline-vcs.sh" label-pr "$_pv_n" --add pipeline:blocked --remove pipeline:review >/dev/null || {
    echo "pipeline-vcs: post-verdict: label-pr failed for PR #$_pv_n" >&2
    return 1
  }
  [ -z "$_pv_issue" ] || bash "$SCRIPT_DIR/pipeline-vcs.sh" label-issue "$_pv_issue" --add pipeline:blocked >/dev/null || {
    echo "pipeline-vcs: post-verdict: label-issue failed for issue #$_pv_issue" >&2
    return 1
  }
}
# previous-comment <pr> <sha256> (#1722): the one comment a review prompt names
# by digest, for a stage that may run this script and no pipe.
if [ "$VERB" = "previous-comment" ]; then
  if [[ ! "${ARGS[0]:-}" =~ ^[1-9][0-9]*$ || ! "${ARGS[1]:-}" =~ ^[a-f0-9]{64}$ ]]; then
    echo "pipeline-vcs: usage: previous-comment <pr> <sha256>" >&2
    exit 2
  fi
  # The child's own code: a rate limit stays 7, so the stage waits.
  _pc="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "${ARGS[0]}")" || exit $?
  printf '%s' "$_pc" | python3 -I "$SCRIPT_DIR/change_evidence.py" previous "${ARGS[1]}"
  exit
fi

if [ "$VERB" = "post-verdict" ]; then
  if [ "$PROVIDER" != "github" ] && [ "$PROVIDER" != "github-api" ] && [ "$PROVIDER" != "azure" ] && [ "$PROVIDER" != "gitlab" ]; then
    echo "pipeline-vcs: post-verdict: not implemented for provider '$PROVIDER'" >&2
    exit 1
  fi
  _pv_usage="usage: post-verdict <pr> qa --fail [--issue <n>] [--summary <one line>] --body-file <path|->"
  _pv_n="${ARGS[0]:-}"
  _pv_role="${ARGS[1]:-}"
  _pv_fail=0
  _pv_issue=""
  _pv_summary=""
  _pv_body_file=""
  _pv_i=2
  while [ "$_pv_i" -lt "${#ARGS[@]}" ]; do
    case "${ARGS[$_pv_i]}" in
      --fail) _pv_fail=1; _pv_i=$((_pv_i + 1)) ;;
      --issue | --summary | --body-file)
        [ $((_pv_i + 1)) -lt "${#ARGS[@]}" ] || { echo "pipeline-vcs: post-verdict: ${ARGS[$_pv_i]} needs a value ($_pv_usage)" >&2; exit 1; }
        case "${ARGS[$_pv_i]}" in
          --issue) _pv_issue="${ARGS[$((_pv_i + 1))]}" ;;
          --summary) _pv_summary="${ARGS[$((_pv_i + 1))]}" ;;
          *) _pv_body_file="${ARGS[$((_pv_i + 1))]}" ;;
        esac
        _pv_i=$((_pv_i + 2))
        ;;
      *) echo "pipeline-vcs: post-verdict: unknown argument '${ARGS[$_pv_i]}' ($_pv_usage)" >&2; exit 1 ;;
    esac
  done
  case "$_pv_n" in
    '' | *[!0-9]*) echo "pipeline-vcs: post-verdict: PR number must be an integer, got '$_pv_n' ($_pv_usage)" >&2; exit 1 ;;
  esac
  [ "$_pv_role" = "qa" ] || { echo "pipeline-vcs: post-verdict: only role qa is supported, got '$_pv_role'" >&2; exit 1; }
  [ "$_pv_fail" -eq 1 ] || { echo "pipeline-vcs: post-verdict: --fail is required ($_pv_usage)" >&2; exit 1; }
  case "$_pv_issue" in
    *[!0-9]*) echo "pipeline-vcs: post-verdict: --issue must be an issue number, got '$_pv_issue'" >&2; exit 1 ;;
  esac
  [ -n "$_pv_body_file" ] || { echo "pipeline-vcs: post-verdict: --body-file is required ($_pv_usage)" >&2; exit 1; }
  _pv_src="$_pv_body_file"
  [ "$_pv_src" != "-" ] || _pv_src=/dev/stdin
  [ "$_pv_src" = /dev/stdin ] || [ -r "$_pv_src" ] || { echo "pipeline-vcs: post-verdict: --body-file: cannot read '$_pv_body_file'" >&2; exit 1; }
  _pv_details="$(cat "$_pv_src" 2>/dev/null)" || _pv_details=""
  if [ -z "$(printf '%s' "$_pv_details" | tr -d '[:space:]')" ]; then
    echo "pipeline-vcs: post-verdict: the body is empty; the failing criteria are required" >&2
    exit 1
  fi
  # #1063: the verdict line `FAIL: ci-pending ...` (the driver's marker, #1028),
  # as the summary or as the body's first non-blank line, makes this FAIL a wait.
  _pv_cip=0
  _pv_first="$(printf '%s\n' "$_pv_details" | grep -m 1 -v '^[[:space:]]*$')" || _pv_first=""
  [[ "$_pv_summary" =~ ^[[:space:]]*FAIL:[[:space:]]+ci-pending([[:space:]]|$) || "$_pv_first" =~ ^[[:space:]]*FAIL:[[:space:]]+ci-pending([[:space:]]|$) ]] && _pv_cip=1
  # (#1095) Under qa.unverifiable: note an unverified prose criterion is no
  # failure: beside a real one (in the body or in --summary) it is listed under
  # "Needs a human"; alone it is not a FAIL at all, so nothing is posted or
  # blocked. A ci-pending wait always posts. Refusing (never turning it into a
  # PASS here) leaves the approval to post-approval and its gates.
  if [ "$(_qa_unverifiable)" = note ]; then
    _pv_nh_rc=0
    _pv_nh="$(printf '%s' "$_pv_details" | _qa_needs_human "$_pv_summary")" || _pv_nh_rc=$?
    case "$_pv_nh_rc" in
      10) ;;
      0) _pv_details="$_pv_nh" ;;
      11)
        if [ "$_pv_cip" -eq 0 ]; then
          echo "pipeline-vcs: post-verdict: refused: the body names no failure, only unverified prose criteria, and qa.unverifiable is note. If every test criterion is green and the code has no defect, record the PASS: post-approval $_pv_n qa --body-file - (they are listed under Needs a human). Otherwise name the failing criterion or the defect" >&2
          exit 1
        fi
        _pv_details="$_pv_nh"
        ;;
      *) echo "pipeline-vcs: post-verdict: cannot read the verdict body" >&2; exit 1 ;;
    esac
  fi
  if [ "$DRY_RUN" = "true" ]; then
    printf '[dry-run] post-verdict: would post the qa-verdict FAIL comment with a talos:qa-verdict marker on PR #%s%s\n' "$_pv_n" \
      "$([ "$_pv_cip" -eq 1 ] && echo ' (ci-pending: no block)' || echo ', add pipeline:blocked, remove pipeline:review')"
    exit 0
  fi

  _vcs_judgment "$_pv_n" "$_pv_role" || exit 1
  _pv_sha="$(_vcs_judged_head "$_pv_n")" || exit 1

  # Render first (#1109): the marker's digest is taken over the rendered comment.
  _pv_tpl="$(cfg comments.templates_dir 2>/dev/null)/qa-verdict.md"
  [ -f "$_pv_tpl" ] || _pv_tpl="$SCRIPT_DIR/../templates/comments/qa-verdict.md"
  [ -f "$_pv_tpl" ] || { echo "pipeline-vcs: post-verdict: no qa-verdict template (comments.templates_dir or $SCRIPT_DIR/../templates/comments)" >&2; exit 1; }
  _pv_header="$(cfg comments.header 2>/dev/null)" || _pv_header=""
  _pv_header="${_pv_header//\{role\}/qa}"
  _pv_tmpfile="$(mktemp)" && [ -n "$_pv_tmpfile" ] || { echo "pipeline-vcs: post-verdict: cannot create a temp file" >&2; exit 1; }
  _talos_on_exit 'rm -f "$_pv_tmpfile"'
  printf '%s' "$_pv_details" | PV_HEADER="$_pv_header" PV_SUMMARY="$_pv_summary" PV_ISSUE="$_pv_issue" PV_PR="$_pv_n" python3 -I -c '
import os, string, sys
details = sys.stdin.read().strip()
summary = os.environ["PV_SUMMARY"].strip() or next((l.strip() for l in details.splitlines() if l.strip()), "")
summary = " ".join(summary.split())[:200]
env = {"HEADER": os.environ["PV_HEADER"], "VERDICT": "FAIL", "SUMMARY": summary, "DETAILS": details,
       "ISSUE": os.environ["PV_ISSUE"], "PR": os.environ["PV_PR"]}
with open(sys.argv[1]) as f:
    sys.stdout.write(string.Template(f.read()).substitute(env).strip() + "\n")
' "$_pv_tpl" > "$_pv_tmpfile" || { echo "pipeline-vcs: post-verdict: cannot render $_pv_tpl" >&2; exit 1; }
  # A blocking FAIL records that the block is QA's (#1063), so QA's later PASS
  # may clear it; the verdict marker stays the comment's last line.
  [ "$_pv_cip" -eq 1 ] || printf '\n<!-- talos:blocked-by=qa -->\n' >> "$_pv_tmpfile"
  [ -z "$_judged_epoch" ] || printf 'spec: judged=%s\n' "$_judged_epoch" >> "$_pv_tmpfile"
  # The digest: lowercase SHA-256 of the text before the marker line, trailing
  # whitespace dropped (#1109), so the marker names the verdict's content.
  _pv_digest="$(python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read().rstrip()).hexdigest())' "$_pv_tmpfile")" || _pv_digest=""
  [[ "$_pv_digest" =~ ^[0-9a-f]{64}$ ]] || { echo "pipeline-vcs: post-verdict: cannot compute the verdict digest" >&2; exit 1; }
  _pv_marker="<!-- talos:qa-verdict sha=${_pv_sha} digest=${_pv_digest} -->"

  # One verdict comment per head and verdict content (#1109): a duplicate is a
  # comment whose last line is this exact marker (same SHA and same digest). A
  # legacy sha-only marker never matches, so a different FAIL is posted.
  _pv_comments="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "$_pv_n" ${REPO:+--repo "$REPO"} 2>/dev/null)" || _pv_comments=""
  [ -n "$_pv_comments" ] || { echo "pipeline-vcs: post-verdict: could not fetch PR #$_pv_n comments for duplicate check" >&2; exit 1; }
  _pv_dup="$(_vcs_spec_duplicate "$_pv_comments" "$_pv_marker" qa 0)" || exit 1
  case "$_pv_dup" in
    found)
      echo "pipeline-vcs: post-verdict: this qa verdict already exists at $_pv_sha; not posting again" >&2
      _pv_labels || exit 1
      printf 'post-verdict: PR #%s qa FAIL verdict already present at %s; %s\n' "$_pv_n" "$_pv_sha" \
        "$([ "$_pv_cip" -eq 1 ] && echo 'nothing blocked (ci-pending)' || echo 'blocked labels ensured')"
      exit 0
      ;;
    none) ;;
    *) echo "pipeline-vcs: post-verdict: could not parse PR #$_pv_n comments for duplicate check" >&2; exit 1 ;;
  esac

  # The judged line only counts directly above the marker (talos_spec.py). The
  # digest drops trailing whitespace, so it is the same with or without the gap.
  [ -n "$_judged_epoch" ] || printf '\n' >> "$_pv_tmpfile"
  printf '%s\n' "$_pv_marker" >> "$_pv_tmpfile"

  _pv_out="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" comment-pr "$_pv_n" --body-file "$_pv_tmpfile" 2>&1)" || {
    echo "pipeline-vcs: post-verdict: comment-pr failed for PR #$_pv_n: ${_pv_out:0:300}" >&2
    exit 1
  }
  _pv_labels || exit 1
  if [ "$_pv_cip" -eq 1 ]; then
    printf 'post-verdict: PR #%s qa FAIL verdict (ci-pending) posted at %s; nothing blocked\n' "$_pv_n" "$_pv_sha"
  else
    printf 'post-verdict: PR #%s qa FAIL verdict posted at %s; blocked labels applied\n' "$_pv_n" "$_pv_sha"
  fi
  exit 0
fi

# ── conflict-files: mechanical-merge eligibility check (#256) ────────────────
# github, gitlab and azure share one implementation -- see
# _vcs_shared_conflict_files's header comment; only the ref the PR head is
# fetched from differs. Same top-level-gated-block shape as has-spec/
# post-approval above (a verb backed by one shared helper, reachable from every
# provider without duplicating a case arm into each provider's own dispatch
# function).
if [ "$VERB" = "conflict-files" ]; then
  case "$PROVIDER" in
    github|github-api|gitlab|azure) ;;
    *)
      echo "pipeline-vcs: conflict-files: not implemented for provider '$PROVIDER'" >&2
      exit 1
      ;;
  esac
  _cf_n="${ARGS[0]:-}"
  if [ -z "$_cf_n" ]; then
    echo "pipeline-vcs: conflict-files: missing PR number" >&2
    exit 1
  fi
  case "$_cf_n" in
    ''|*[!0-9]*)
      echo "pipeline-vcs: conflict-files: PR number must be an integer, got '$_cf_n'" >&2
      exit 1
      ;;
  esac

  # Same base-branch resolution as assert-sync: configured value first, then
  # origin/HEAD's symbolic ref, else 'main'.
  _cf_base="$BASE_BRANCH"
  if [ -z "$_cf_base" ]; then
    _cf_base="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|^refs/remotes/origin/||')"
  fi
  [ -z "$_cf_base" ] && _cf_base="main"

  # The ref the PR head is fetched through; which commit it is, pr-head says
  # (#1742). azure has no per-PR ref: the head is the source branch, resolved as
  # azure diff-pr does (exit 2 when it is not).
  case "$PROVIDER" in
    gitlab) _cf_ref="refs/merge-requests/$_cf_n/head" ;;
    azure)
      _cf_src="$(az repos pr show --id "$_cf_n" ${AZURE_ORG:+--org "$AZURE_ORG"} --query sourceRefName -o tsv 2>/dev/null | sed 's|refs/heads/||')"
      if [ -z "$_cf_src" ]; then
        echo "pipeline-vcs: conflict-files: could not resolve PR #$_cf_n source branch" >&2
        exit 2
      fi
      _cf_ref="refs/heads/$_cf_src"
      ;;
    *) _cf_ref="refs/pull/$_cf_n/head" ;;
  esac

  if [ "$DRY_RUN" = "true" ]; then
    printf '[dry-run] conflict-files: git fetch origin %s %s; attempt a throwaway merge in a detached temp worktree; print conflicting paths\n' \
      "$_cf_ref" "$_cf_base"
    exit 0
  fi

  _vcs_shared_conflict_files "$_cf_n" "$_cf_base" "$_cf_ref"
  exit $?
fi

# ── required-roles (#835) ─────────────────────────────────────────────────────
# The one resolver of roles.required_when: pipeline-next.py, talos.sh (the run
# loop and the merge gate) and the PR record all read this line and none derives
# it again. stdin: the PR's changed files as the REST JSON array (filename, status,
# previous_filename); env: RR_ENABLED (the enabled review roles, comma-joined),
# RR_HEAD, RR_CONFIG (roles.required_when as JSON, empty when unset), RR_PROVIDER_OK
# and RR_FILES_OK (1 when the provider is github / the files were read),
# RR_INDEPENDENT (roles.independent_risk as JSON) and, for that mode, RR_CHANGED (the
# PR's own changed_files, read after the list). In automatic mode (see the usage header)
# a waiver also needs RR_POLICY (pipeline-config.sh --stage-policy: its auto_areas is
# the one verdict on the key and the risk policy, null when off) and RR_META ([title,
# label names] as JSON, from that same later read) to show no risk. RR_OWN_LABELS
# holds the exact names of the labels Talos itself sets, one per line. RR_HISTORY is
# `ask` first: the answer is then the one word `history` when only the PR's review
# history can still forbid the skip; the second call passes what that history says.
_VCS_REQUIRED_ROLES_PY='
import fnmatch, itertools, json, os, re, sys, unicodedata

REVIEW = ("reviewer", "security", "adversarial")
enabled = [r for r in REVIEW if r in os.environ.get("RR_ENABLED", "").split(",")]
head = os.environ.get("RR_HEAD", "")
if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", head):
    head = "-"

def say(roles, skipped, reason, matched=()):
    m = list(matched)
    print("required-roles head=%s roles=%s skipped=%s reason=%s matched=%s matched_count=%d" % (
        head, ",".join(roles) or "-", ",".join(skipped) or "-", reason, ",".join(m[:20]) or "-", len(m)))
    sys.exit(0)

def every(reason, matched=()):
    say(enabled, [], reason, matched)

def clean(p):
    if not isinstance(p, str) or not p or p.startswith("/") or "\\" in p:
        return False
    if any(unicodedata.category(c) in ("Cc", "Cf", "Cs", "Co", "Cn") for c in p):
        return False
    return ".." not in p.split("/")

def config(text):
    try:
        cfg = json.loads(text)
    except ValueError:
        return None
    if not isinstance(cfg, dict):
        return None
    for role, globs in cfg.items():
        if role not in REVIEW or not isinstance(globs, list) or not globs:
            return None
        for g in globs:
            if not clean(g) or g != g.strip() or g.count("**/") > 6:
                return None
    return cfg

def variants(g):
    # A `**` segment also matches zero directories: `**/x` matches `x`, `a/**/b` matches `a/b`.
    segs = g.split("/")
    opt = [i for i, s in enumerate(segs) if s == "**" and i < len(segs) - 1]
    for keep in itertools.product((True, False), repeat=len(opt)):
        drop = set(i for i, k in zip(opt, keep) if not k)
        yield "/".join(s for i, s in enumerate(segs) if i not in drop)

text = os.environ.get("RR_CONFIG", "").strip()
if text in ("", "null", "{}"):
    every("config-absent")
if os.environ.get("RR_PROVIDER_OK") != "1":
    every("unsupported-provider")
entries = config(text)
independent = os.environ.get("RR_INDEPENDENT")
if entries is None or independent not in ("true", "false"):
    every("config-invalid")
independent = independent == "true"

try:
    policy = json.loads(os.environ.get("RR_POLICY", ""))
    areas, conditional = policy["auto_areas"], "reviewer" in policy["when"]
except (ValueError, KeyError, TypeError):
    every("config-invalid")
auto = areas is not None
# A caller judges a conditional reviewer on its own later read, and could drop
# it after the specialists were skipped here: then nobody would review.
if auto and (not areas or not independent or "reviewer" not in enabled or conditional):
    every("config-invalid")

def risky(text, path=True):
    # Only automatic mode judges risk here: literal areas, and any migration path.
    low = text.casefold()
    return auto and (path and "migrat" in low or any(a in low for a in areas))

def segments_ok(p):
    # Git has no empty or `.` segment: such a path is malformed, such a glob never matches.
    return not independent or {"", "."}.isdisjoint(p.split("/"))

if not all(segments_ok(g) for gl in entries.values() for g in gl):
    every("config-invalid")
globs = {r: [v.lower() for g in gl for v in variants(g)] for r, gl in entries.items()}

def hits(path):
    low = path.lower()
    return {r for r, gl in globs.items() if any(fnmatch.fnmatchcase(low, g) for g in gl)}

if os.environ.get("RR_FILES_OK") != "1":
    every("files-unreadable")
try:
    files = json.loads(sys.stdin.read())
except ValueError:
    files = None
# GitHub lists at most 3000 files of a PR: a list that long may be cut short.
if not isinstance(files, list) or not files or len(files) >= 3000:
    every("files-unreadable")
if independent and (head == "-" or os.environ.get("RR_CHANGED") != str(len(files))):
    every("files-unreadable")
if auto:
    try:
        title, labels = json.loads(os.environ.get("RR_META", ""))
        texts = [title] + labels
    except (ValueError, TypeError):
        every("unclassified")
    if not all(isinstance(t, str) and t.strip() for t in texts):
        every("unclassified")
    own = os.environ.get("RR_OWN_LABELS", "").split("\n")
    if any(risky(t, False) for t in [title] + [l for l in labels if l not in own]):
        every("unclassified")
hit = {}
for f in files:
    p = f.get("filename") if isinstance(f, dict) else None
    if not clean(p) or not segments_ok(p) or risky(p):
        every("unclassified")
    prev = f.get("previous_filename")
    if f.get("status") in ("renamed", "copied") or prev is not None:
        if not clean(prev) or not segments_ok(prev) or risky(prev) or hits(prev):
            every("unclassified")
    if independent and f.get("status") not in (
            "added", "removed", "modified", "renamed", "copied", "changed", "unchanged"):
        every("unclassified")
    hit[p] = hits(p)
if independent and len(hit) != len(files):
    every("files-unreadable")
matched = [p for p, roles in hit.items() if roles]
if independent:
    keep = {"reviewer"}.union(*hit.values())
else:
    keep = set(REVIEW if matched else ())
skipped = [r for r in enabled if r in entries and r not in keep]
history = os.environ.get("RR_HISTORY", "")
if auto and skipped and history != "clear":
    if history == "ask":
        print("history")
        sys.exit(0)
    if history != "repeat-findings":
        # No decision about this head: like a failed read, it replaces no record.
        head, history = "-", "history-unreadable"
    every(history, matched)
if matched and not skipped:
    every("matched", matched)
say([r for r in enabled if r not in skipped], skipped, "partial" if matched else "no-match", matched)
'

# _vcs_pr_labels <pr>: the PR's labels, comma-joined (empty for none). Non-zero
# when the PR cannot be read: a caller then keeps every stage (never skips on an
# unreadable read). github reads the REST pull, gitlab the MR JSON and azure the
# labels API (`pr show` carries none); file has no PR and answers nothing.
_vcs_pr_labels() {
  local _rarg=()
  case "$PROVIDER" in
    github | github-api)
      _gh_init
      _gh_pull_cached "$1" 2>/dev/null | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
print(",".join(l.get("name", "") for l in d.get("labels") or [] if isinstance(l, dict)))'
      ;;
    gitlab)
      # glab prints labels as plain strings (older) or objects (newer).
      [ -n "$REPO" ] && _rarg=(-R "$REPO")
      glab mr view "$1" --output json ${_rarg[@]+"${_rarg[@]}"} 2>/dev/null | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
print(",".join(l.get("name", "") if isinstance(l, dict) else l for l in d.get("labels") or []))'
      ;;
    azure)
      local _gb
      _gb="$(_azure_git_base)" || return 1
      az rest --method get --resource "$ADO_RESOURCE" \
        --url "$_gb/pullRequests/$1/labels?api-version=7.1-preview.1" 2>/dev/null | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
print(",".join(l.get("name", "") for l in d.get("value") or [] if isinstance(l, dict)))'
      ;;
    *) return 1 ;;
  esac
}

# Resolve the same policy `collect` uses. Don't read PR metadata for an
# unconditional flow. When labels are unavailable, don't drop a stage.
_vcs_approval_roles() {
  local _pr="$1" _policy _labels
  _policy="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" flow)" || return 1
  _VCS_ACTIVE="${_policy##*$'\n'enabled=}"
  case "$_policy" in
    *$'\n'when=*)
      if _labels="$(_vcs_pr_labels "$_pr")"; then
        _policy="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --vcs "$SCRIPT_DIR/pipeline-vcs.sh" \
            --pr "$_pr" --labels "$_labels")" || return 1
        _VCS_ACTIVE="${_policy##*$'\n'active=}"
      fi ;;
  esac
  [[ "$_VCS_ACTIVE" =~ ^(-|[a-z]+(,[a-z]+)*)$ ]]
}

# required-roles <n>: see the usage header. Handled before the provider dispatch,
# so gitlab, azure and file answer too (every role, reason unsupported-provider).
_vcs_required_roles() {
  local _n="${ARGS[0]-}" _rt _en="" _head="" _files="[]" _pok=0 _fok=0 _role _ind="" _pull _changed="" _policy="" _meta="" _own="" _dec
  local _VCS_ACTIVE="${1:-}"
  case "$_n" in
    '' | *[!0-9]*) echo "pipeline-vcs: required-roles: PR number must be numeric (got '$_n')" >&2; exit 1 ;;
  esac
  case "$PROVIDER" in github | github-api) _gh_init ;; esac
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] required-roles $_n: read roles.required_when; GET ${_GH_API:-<repo>}/pulls/$_n (head sha) and ${_GH_API:-<repo>}/pulls/$_n/files?per_page=100 (paginated); print the decision"
    return 0
  fi
  if [ -z "${_VCS_ACTIVE:-}" ]; then _vcs_approval_roles "$_n" || return 1; fi
  for _role in reviewer security adversarial; do
    case ",$_VCS_ACTIVE," in *",$_role,"*) _en="${_en:+$_en,}$_role" ;; esac
  done
  # An unreadable config is a decision too: a string is no map, so config-invalid.
  _rt="$(bash "$SCRIPT_DIR/pipeline-config.sh" roles.required_when 2>/dev/null)" || _rt='"unreadable"'
  case "$_rt" in '' | '{}' | null) ;; *)
    case "$PROVIDER" in
      github | github-api)
        _pok=1
        _ind="$(bash "$SCRIPT_DIR/pipeline-config.sh" roles.independent_risk 2>/dev/null)" || _ind=""
        # A failed read leaves no JSON, so config-invalid.
        _policy="$(bash "$SCRIPT_DIR/pipeline-config.sh" --stage-policy 2>/dev/null)" || _policy=""
        _own="$(printf '%s\n' ${TALOS_STAGE_LABELS[@]+"${TALOS_STAGE_LABELS[@]%%|*}"} \
          ${TALOS_APPROVAL_LABELS[@]+"${TALOS_APPROVAL_LABELS[@]%%|*}"})"
        _head="$(_gh_pull_cached "$_n" 2>/dev/null | _gh_field head.sha 2>/dev/null)" || _head=""
        if _files="$(_gh_pages "$_GH_API/pulls/$_n/files?per_page=100" 2>/dev/null)"; then _fok=1; else _files="[]"; fi
        # A transport failure is not a new decision about this head. Keep all
        # reviews required, but do not replace a recorded waiver or block on drift.
        if [ "$_fok" != 1 ] || [ -z "$_policy" ] || [ -z "$_ind" ] || [ "$_rt" = '"unreadable"' ]; then _head=""; fi
        # Read the PR again, uncached: the list must be whole and of this head.
        # Any other answer leaves no head, so callers cannot use or record it.
        if [ "$_ind:$_fok" = true:1 ]; then
          _pull="$(_gh_try GET "$_GH_API/pulls/$_n" 2>/dev/null)" || _pull=""
          # `<count> <sha>`. Only a JSON integer is a count: not true, not "2".
          # Then one line of JSON: [title, label names], null for what is malformed.
          _pull="$(python3 -I -c '
import json, sys
d = json.load(sys.stdin)
n = d.get("changed_files")
print(n if type(n) is int else "", d["head"]["sha"])
labels = d.get("labels")
if isinstance(labels, list):
    labels = [l.get("name") if isinstance(l, dict) else None for l in labels]
else:
    labels = None
print(json.dumps([d.get("title"), labels]))' <<< "$_pull" 2>/dev/null)" || _pull=""
          _meta="${_pull#*$'\n'}"
          _pull="${_pull%%$'\n'*}"
          [ "${_pull#* }" = "$_head" ] || _head=""
          _changed="${_pull%% *}"
        fi ;;
    esac ;;
  esac
  _dec="$(_vcs_roles_judge ask)" || return 1
  if [ "$_dec" = history ]; then
    _dec="$(_vcs_review_history "$_n" "$_head")" || _dec=""
    _dec="$(_vcs_roles_judge "$_dec")" || return 1
  fi
  printf '%s\n' "$_dec"
}

# _vcs_roles_judge <RR_HISTORY>: the resolver over _vcs_required_roles's locals.
_vcs_roles_judge() {
  printf '%s' "$_files" | RR_ENABLED="$_en" RR_HEAD="$_head" RR_CONFIG="$_rt" RR_PROVIDER_OK="$_pok" RR_FILES_OK="$_fok" \
    RR_INDEPENDENT="$_ind" RR_CHANGED="$_changed" RR_POLICY="$_policy" RR_META="$_meta" RR_OWN_LABELS="$_own" \
    RR_HISTORY="$1" python3 -I -c "$_VCS_REQUIRED_ROLES_PY"
}

# _vcs_review_history <pr> <head>: `repeat-findings` when trusted review comments
# signed with a last-line talos:reviewed marker (a role's findings) name two or
# more distinct heads other than <head>, else `clear`. The heads are counted from
# the PR itself, so a resumed run sees the same. Non-zero, nothing printed, when
# the comments or the trust set cannot be read, or a review comment holds findings
# that no marker ties to one head. Read uncached: a finding may be seconds old.
_vcs_review_history() {
  local _raw
  [ "$(cfg comments.enabled)" = true ] || return 1
  _raw="$(_gh_comments "$1" 2>/dev/null)" && [ -n "$_raw" ] || return 1
  _raw="$(printf '%s' "$_raw" | _vcs_shared_normalize_comments 2>/dev/null)" || return 1
  (
    _vi_trust_load _gh_user_login
    printf '%s' "$_raw" | RH_HEAD="$2" RH_HEADER="$(cfg comments.header)" python3 -I -c "$(_vcs_shared_trust_py)"'
import re
header = os.environ["RH_HEADER"].strip()
verify, trusted = load_trust()
# An unresolved login could hide the findings it posted.
if "{role}" not in header or verify and (not trusted or os.environ.get("CURRENT_USER_REFUSED") == "failed"
                                         or not (os.environ.get("CURRENT_USER") or identity_refused())):
    sys.exit(1)
titles = {header.replace("{role}", r) + end for r in ("reviewer", "security", "adversarial")
          for end in ("", " — re-stamp")}
SIGNED = re.compile(r"<!--\s*talos:reviewed\s+sha=([0-9a-f]{40}|[0-9a-f]{64})\s*-->")
FOUND = re.compile(r"talos:reviewed|\*\*Blocked\*\*|\b(?:CHANGES|FINDINGS)\b")
heads = set()
for c in json.load(sys.stdin)["comments"]:
    if verify and c["author"]["login"] not in trusted:
        continue
    body = c.get("body")
    if not isinstance(body, str):
        sys.exit(1)
    if body.lstrip().split("\n", 1)[0].strip() not in titles:
        continue
    last = body_last_line(body)
    signed = SIGNED.fullmatch(last)
    if signed and len(SIGNED.findall(body)) == 1:
        heads.add(signed.group(1))
    elif not last.startswith("<!-- talos:approval ") and FOUND.search(body):
        sys.exit(1)
heads.discard(os.environ["RH_HEAD"])
print("repeat-findings" if len(heads) > 1 else "clear")' 2>/dev/null
  )
}

# These APIs can condition a merge on the source commit, not on mutable labels
# or the target tip. Serialize participating writers across linked worktrees,
# from before the uncached reads through the conditional write and receipt.
# This is not a lock on external users. Never use with_lock's unlocked timeout.
_vcs_landing_lock() {
  local dir
  [ "$DRY_RUN" != true ] && [ "$PROVIDER" != file ] || return 0
  case "$VERB" in
    merge-pr|label-pr|label-issue) ;;
    close-issue) [ "$PROVIDER" = azure ] || return 0 ;; # strips tags
    mark-needs-owner)
      # Azure work items delegate the actual write to a label-issue process.
      if [ "$PROVIDER" = azure ] && [ -n "$_TALOS_NEEDS_OWNER_WI" ]; then return 0; fi ;;
    list-needs-owner) case " ${ARGS[*]-} " in *" --clear-answered "*) ;; *) return 0 ;; esac ;;
    *) return 0 ;;
  esac
  dir="$(git rev-parse --git-common-dir 2>/dev/null)" || dir=""
  # Standalone CLI verbs can run outside git; a guarded landing never can.
  if [ -z "$dir" ] && [ -z "$_MERGE_GUARD" ]; then return 0; fi
  if [ -z "$dir" ] || ! _lock_acquire "$dir/talos-landing" 10 2>/dev/null; then
    echo "pipeline-vcs: $VERB: landing lock unavailable; nothing written" >&2
    exit 5
  fi
}

# _vcs_merge_refused <status> -- 0 when a guarded GitLab or Azure merge answered
# with an HTTP status that proves the write was rejected. The status must come
# from the transport, never from an exit code or error text. 408, 409, 423, 5xx
# and an empty status are not proof: the merge may have landed or be running.
_vcs_merge_refused() { [[ "$1" =~ ^(400|401|403|404|405|406|413|415|422|429)$ ]]; }

# No view-* normalization here: a missing labels field must not become [].
# Only GitHub permits different transports for the tracker and review host.
_vcs_landing_guard() {
  local n="$1" pr="${2-}" issue tip=null base="$BASE_BRANCH"
  if [ -z "$base" ]; then
    base="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null)" || base=""
    base="${base#refs/remotes/origin/}"
    base="${base:-main}"
  fi
  case "$PROVIDER" in
    github|github-api)
      issue="$(
        if [ "$PROVIDER" != "$_TRACKER" ]; then
          PROVIDER="$_TRACKER"; _GH_API=""; _gh_init
        fi
        _gh_req GET "$_GH_API/issues/$TALOS_MERGE_ISSUE"
      )" || return 1 ;;
    gitlab)
      pr="$(glab mr view "$n" --output json ${REPO:+-R "$REPO"})" || return 1
      issue="$(glab issue view "$TALOS_MERGE_ISSUE" --output json ${REPO:+-R "$REPO"})" || return 1
      # diff_refs.base_sha is the merge base, not today's branch tip.
      if [ -n "${TALOS_MERGE_BASE_SHA-}" ]; then
        tip="$(glab api "projects/$(_gl_api_project)/repository/branches/$(_gh_urlenc "$base")" ${REPO:+-R "$REPO"})" || return 1
      fi ;;
    azure)
      pr="$(_az_pr_with_labels "$n")" || return 1
      issue="$(az boards work-item show --id "$TALOS_MERGE_ISSUE" $ORG_ARG --output json)" || return 1
      if [ -n "${TALOS_MERGE_BASE_SHA-}" ]; then
        tip="$(az rest --method get --resource "$ADO_RESOURCE" \
          --url "$_mp_gitbase/refs?filter=heads/$(_gh_urlenc "$base")&api-version=7.1")" || return 1
      fi ;;
    *) return 1 ;;
  esac
  # Raw bodies can exceed argv limits. NUL cannot occur in JSON text.
  printf '%s\0%s\0%s' "$pr" "$issue" "$tip" | python3 -I -c '
import json, os, sys

provider, number, head, base = sys.argv[1:]
expected = os.environ.get("TALOS_MERGE_BASE_SHA")
def require(ok):
    if not ok:
        raise ValueError()

def labels(items, snapshot):
    require(isinstance(items, list))
    names = []
    for item in items:
        require(isinstance(item, dict) or provider == "gitlab" or
                (provider == "azure" and snapshot == "TALOS_MERGE_ISSUE_LABELS"))
        name = item["name"] if isinstance(item, dict) else item
        require(isinstance(name, str) and name and not any(c in name for c in "\0\r\n"))
        require(name not in ("pipeline:blocked", "pipeline:needs-owner"))
        names.append(name)
    saved = os.environ[snapshot]
    require(sorted(names) == (sorted(saved.split("\n")) if saved else []))

try:
    p, i, tip = map(json.loads, sys.stdin.buffer.read().split(b"\0"))
    if provider == "gitlab":
        pid, iid = p["iid"], i["iid"]
        require(p["state"] == i["state"] == "opened" and not p.get("draft"))
        require((p.get("sha") or p["diff_refs"]["head_sha"]) == head)
        require((p.get("target_branch") or p["targetBranch"]) == base)
        # Do not compete with an already scheduled merge.
        require(not p.get("merge_when_pipeline_succeeds"))
        if expected:
            require(tip["name"] == base and tip["commit"]["id"] == expected)
    elif provider == "azure":
        pid, iid = p["pullRequestId"], i["id"]
        require(p["status"] == "active" and not p.get("isDraft"))
        require(p["lastMergeSourceCommit"]["commitId"] == head)
        require(p["targetRefName"] == "refs/heads/" + base)
        if expected:
            require([r["objectId"] for r in tip["value"] if r["name"] == p["targetRefName"]] == [expected])
        # Match the terminal states excluded by list-issues, including custom
        # processes whose open states need not be named New or Active.
        state = i["fields"]["System.State"]
        require(isinstance(state, str) and state.strip() and
                state.strip().casefold() not in ("closed", "done", "removed"))
        tags = i["fields"].get("System.Tags", "")
        i["labels"] = [t.strip() for t in tags.split(";") if t.strip()]
    else:
        pid, iid = p["number"], i["number"]
        require(p["state"] == i["state"] == "open" and "pull_request" not in i and not p.get("draft"))
        require(p["head"]["sha"] == head and p["base"]["ref"] == base)
        require(not expected or p["base"]["sha"] == expected)
    require(str(pid) == number and str(iid) == os.environ["TALOS_MERGE_ISSUE"])
    labels(p["labels"], "TALOS_MERGE_PR_LABELS")
    labels(i["labels"], "TALOS_MERGE_ISSUE_LABELS")
except (AttributeError, KeyError, TypeError, ValueError):
    sys.exit("pipeline-vcs: merge-pr: stale or unreadable landing snapshot; nothing merged")
' "$PROVIDER" "$n" "$_MERGE_SHA" "$base"
}

# ── Main dispatch ─────────────────────────────────────────────────────────────
_vcs_dispatch_provider() {
  if [ "$_CI" = file ] && [ "$PROVIDER" != file ]; then
    case "$VERB" in pr-checks|pr-checks-required) _vcs_file_pr_checks; return ;; esac
  fi
  case "$PROVIDER" in
    github|github-api) _github "$VERB" "${ARGS[@]+"${ARGS[@]}"}" ;;
    gitlab)     _gitlab     "$VERB" "${ARGS[@]+"${ARGS[@]}"}" ;;
    azure)      _azure      "$VERB" "${ARGS[@]+"${ARGS[@]}"}" ;;
    file)       _file       "$VERB" "${ARGS[@]+"${ARGS[@]}"}" ;;
    *)
      echo "pipeline-vcs: unknown provider '$PROVIDER'. Valid: github | github-api | gitlab | azure | file" >&2
      exit 1
      ;;
  esac
}

# Write journal (#418): append the verb name (no body) to $TALOS_WRITE_LOG after
# a successful non-idempotent verb. Callers pass only a success (rc 0). Reached
# from the main flow below and from _vcs_draft_gate_dispatch, which exits itself
# and so skipped the journal for `create-pr --draft` (#449). Unset: no-op.
_vcs_journal_write() {
  { [ -n "${TALOS_WRITE_LOG:-}" ] && [ "$DRY_RUN" != "true" ]; } || return 0
  case "$VERB" in
    comment-issue|comment-pr|edit-pr-body|create-pr|create-issue|post-approval|post-verdict|approve-pr|merge-pr|close-issue|record-attempt)
      printf '%s\n' "$VERB" >>"$TALOS_WRITE_LOG" 2>/dev/null || true ;;
  esac
}

# Draft verbs (#332) answer a gate ("is this PR ready for QA?"), so an adapter's
# setup failure (no token, unknown provider, missing CLI: exit 1) must never read
# as a result. Run the verb in a subshell and let only its exact success shapes
# through; everything else, whatever the adapter exited with, is exit 2 with
# nothing on stdout (the adapter's stderr has already explained why).
#   pr-is-draft   exit 0 only with stdout "draft"; exit 1 only with stdout "ready"
#   pr-ci-runs    exit 0 only with a non-negative integer on stdout
#   ready-pr, draft-pr, create-pr --draft   exit 0 only when the provider call succeeded
# --dry-run verifies nothing: the pr-is-draft / pr-ci-runs preview goes to
# stderr and the exit is 2.
_vcs_draft_gate_dispatch() {
  local _g_out _g_rc
  _g_out="$(_vcs_dispatch_provider)"; _g_rc=$?
  case "$VERB" in
    pr-is-draft)
      if [ "$DRY_RUN" != "true" ]; then
        if [ "$_g_rc" -eq 0 ] && [ "$_g_out" = "draft" ]; then echo draft; exit 0; fi
        if [ "$_g_rc" -eq 1 ] && [ "$_g_out" = "ready" ]; then echo ready; exit 1; fi
      fi
      ;;
    pr-closes-issue)
      if [ "$DRY_RUN" != "true" ] && [ "$_g_rc" -eq 0 ]; then
        case "$_g_out" in
          closes|part-of) printf '%s\n' "$_g_out"; exit 0 ;;
        esac
      fi
      ;;
    pr-ci-runs)
      if [ "$DRY_RUN" != "true" ] && [ "$_g_rc" -eq 0 ]; then
        case "$_g_out" in
          ''|*[!0-9]*) ;;
          *) printf '%s\n' "$_g_out"; exit 0 ;;
        esac
      fi
      ;;
    *)
      if [ "$_g_rc" -eq 0 ]; then
        [ -n "$_g_out" ] && printf '%s\n' "$_g_out"
        _vcs_journal_write
        case "$VERB" in ready-pr|draft-pr) _vcs_hand_pr_opened "${ARGS[0]:-}" "$_HAND_ISSUE" ;; esac
        exit 0
      fi
      ;;
  esac
  [ "$DRY_RUN" = "true" ] && [ -n "$_g_out" ] && printf '%s\n' "$_g_out" >&2
  exit 2
}

# pr-checks-required <n> --wait <seconds> (#355): poll the verb in one call, so
# a worktree-isolated stage needs no inline `until ... sleep` loop. Same exit
# codes and stderr lines as a single read; 2 only when still pending at the
# deadline. The flag is validated for every provider (digits, at most 3600,
# else exit 2 with usage); only github and github-api poll, the others drop it
# and answer once, exactly as before. Without --wait nothing here runs. The
# deadline is the larger of wall time and the summed nominal sleeps, so
# TALOS_RETRY_SLEEP_SCALE=0 makes a test instant and still deterministic. The
# poll interval backs off 30 s -> 60 s -> 120 s (#554).
_vcs_pr_checks_required_dispatch() {
  local _w="" _keep=() _i=0 _a _start _slept=0 _polls=0 _el _left _step _scale _rc _rl_at
  while [ "$_i" -lt "${#ARGS[@]}" ]; do
    _a="${ARGS[$_i]}"
    if [ "$_a" = "--wait" ]; then
      _i=$((_i + 1))
      _w="${ARGS[$_i]-}"
      case "$_w" in
        ''|*[!0-9]*) _w="bad" ;;
        *) [ "${#_w}" -gt 4 ] && _w="bad" ;;
      esac
      # Digits only, so force base 10: `[ 08 -gt 3600 ]` and `$((_w - ...))` read
      # a leading zero as octal and fail on 08/09 (#449). `0010` waits 10 s.
      if [ "$_w" != "bad" ]; then
        _w=$((10#$_w))
        [ "$_w" -gt 3600 ] && _w="bad"
      fi
      if [ "$_w" = "bad" ]; then
        echo "pipeline-vcs: pr-checks-required: --wait needs <seconds>, digits, at most 3600" >&2
        echo "Usage: pipeline-vcs.sh pr-checks-required <n> [--wait <seconds>]" >&2
        exit 2
      fi
    else
      _keep+=("$_a")
    fi
    _i=$((_i + 1))
  done
  [ -z "$_w" ] && { _vcs_dispatch_provider; return; }
  ARGS=("${_keep[@]+"${_keep[@]}"}")
  if [ "$DRY_RUN" = "true" ] || { [ "$PROVIDER" != "github" ] && [ "$PROVIDER" != "github-api" ]; }; then
    _vcs_dispatch_provider; return
  fi
  _scale="${TALOS_RETRY_SLEEP_SCALE:-1}"
  case "$_scale" in ''|*[!0-9.]*) _scale=1 ;; esac
  _start=$SECONDS
  while :; do
    # A read that met a rate limit it gave up on (#1004) left its reset on record:
    # the read read as nothing reported (exit 2). Wait for the reset, within the
    # budget, instead of polling the API that is refusing us or failing at once.
    # Still on at the budget: the record stays, and the exit is 7.
    _vcs_rl_clear
    ( _vcs_dispatch_provider ); _rc=$?
    _rl_at="$(_vcs_rl_peek)" || _rl_at=""
    [ -n "$_rl_at" ] || [ "$_rc" -eq 2 ] || break
    _el=$((SECONDS - _start)); [ "$_slept" -gt "$_el" ] && _el=$_slept
    # TALOS_RETRY_SLEEP_SCALE=0 (tests) makes every sleep instant, so the wall
    # clock measures only the machine's load there: count the nominal sleeps (#593).
    case "$_scale" in 0 | 0.0 | 0.00) _el=$_slept ;; esac
    _left=$((_w - _el))
    [ "$_left" -le 0 ] && break
    if [ -n "$_rl_at" ]; then
      _step=$((_rl_at - $(date +%s))); [ "$_step" -lt 1 ] && _step=1
    else
      # Back off: 30 s, 60 s, then 120 s (#554) -- a CI run takes minutes, and every
      # poll is two REST reads, so a fixed 30 s step spent most of them on "pending".
      case "$_polls" in 0) _step=30 ;; 1) _step=60 ;; *) _step=120 ;; esac
    fi
    _polls=$((_polls + 1))
    [ "$_left" -lt "$_step" ] && _step=$_left
    # #1134: a `talos.sh run --stop` request (TALOS_STOP_FILE, set by the run's CI
    # wait) ends the wait at once as still pending (2); the run then stops.
    if _vcs_stop_requested; then _rc=2; break; fi
    sleep "$(awk -v s="$_step" -v k="$_scale" 'BEGIN { print s * k }')"
    _slept=$((_slept + _step))
    if _vcs_stop_requested; then _rc=2; break; fi
  done
  return "$_rc"
}

# A request in TALOS_STOP_FILE, and with TALOS_STOP_SINCE (the run's start, ns)
# only one written after it (#1696).
_vcs_stop_requested() {
  if [ -n "${TALOS_LANE_STOP:-}" ] && [ -f "$TALOS_LANE_STOP" ]; then return 0; fi
  local _t=""
  [ -n "${TALOS_STOP_FILE:-}" ] && [ -e "$TALOS_STOP_FILE" ] || return 1
  [ -n "${TALOS_STOP_SINCE:-}" ] || return 0
  read -r _t 2>/dev/null < "$TALOS_STOP_FILE" || :
  [[ "$_t" =~ ^[0-9]{1,19}$ ]] && [ "$_t" -gt "$TALOS_STOP_SINCE" ]
}

# ref-checks-required <sha|branch> (#928): the checks that need no provider call
# run here, before any provider's pre-flight: one valid ref, and a non-empty
# merge.required_checks (unlike pr-checks-required there is no pipeline or policy
# fallback). Either failing is exit 3. Then the provider's arm judges the ref.
# Only a verdict of _vcs_ref_checks_judge is 0, 1 or 2, and only then is stdout
# printed; any other exit (a provider that cannot start: no token, no CLI, an
# unknown provider) is 3, never 1, which the queue would read as a red batch.
_vcs_ref_checks_required_dispatch() {
  local _rk_out _rk_rc
  [ "${#ARGS[@]}" -eq 1 ] || _vcs_ref_fail "usage: ref-checks-required <sha|branch>"
  _vcs_ref_valid "${ARGS[0]}" || _vcs_ref_fail "not a sha or a valid branch name"
  [ -n "$(cfg merge.required_checks)" ] || _vcs_ref_fail "merge.required_checks is empty: nothing to judge"
  _rk_out="$(_vcs_dispatch_provider)"; _rk_rc=$?
  if [ "$DRY_RUN" = "true" ] && [ "$_rk_rc" -eq 0 ]; then
    printf '%s\n' "$_rk_out"; exit 0
  fi
  case "$_rk_rc" in
    $((_VCS_REF_JUDGED + 0)) | $((_VCS_REF_JUDGED + 1)) | $((_VCS_REF_JUDGED + 2)))
      [ -z "$_rk_out" ] || printf '%s\n' "$_rk_out"
      exit $((_rk_rc - _VCS_REF_JUDGED)) ;;
    3) exit 3 ;;   # the arm has printed its reason
  esac
  _vcs_ref_fail "the $PROVIDER provider could not run (exit $_rk_rc): nothing judged"
}

# ci-failure-excerpt <pr|sha> (#993): the runner's own failure lines from the
# log of each failed job, for a stage whose session cannot read CI logs.
# A PR number reads its head; 40 lowercase hex characters are a sha. github only
# (it runs `gh run view <run> --job <job> --log-failed`); every other provider, a
# log it cannot read or no failed required check is ONE
# `ci-failure-excerpt: unavailable (<reason>)` line, exit 0: the verb never fails
# a run. A red required check opens the excerpt to every failed GitHub Actions
# job at the sha, the required ones first (#1137), then the others in the run's
# job order. No job is guessed to be an aggregator (#1223): a red `ci-complete`
# shows beside the failed jobs it waited on, whatever their log's format.
# A PR number whose head has no failed required job (a PR the merge queue
# ejected has no CI runs of its own) reads instead the candidate sha that its
# newest trusted talos:queue comment names, when that comment is `queue: ejected`
# at the PR's current head (#1223); a sha argument never falls back. Per job: `job <name> (run
# <id>):`, then at most 40 lines of FAIL<2 spaces>, the expected:/actual:/missing:
# line after one, `first failure:` and `RESULT:`; a log with none of those
# contributes its last 20 non-blank lines instead (#1137). Every line has control
# characters stripped, is cut to 300 characters, and shows `<!--` as `<!- -`,
# `-->` as `- ->` (no line can carry a Talos marker, #1008) and three backticks as
# spaced ones (no line can close the fence it is quoted in); 120 lines in all,
# the headers included, shared fairly (#1223): each job gets an equal share of
# what the headers leave, a job that needs less gives the rest to the others.
_vcs_ci_failure_excerpt_filter() {
  python3 -I -c '
import collections, re, sys
cap = int(sys.argv[1])
ansi = re.compile(r"\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[@-_]")
ctrl = re.compile(r"[\x00-\x08\x0a-\x1f\x7f-\x9f]")
# `gh run view --log-failed` prefixes each line with "<job>\t<step>\t<timestamp> ".
pre = re.compile(r"^[^\t]*\t[^\t]*\t(?:\d{4}-\d\d-\d\dT[0-9:.]+Z ?)?")
keep = re.compile(r"^(?:FAIL  |RESULT:|\s*first failure:)")
follow = re.compile(r"^\s*(?:expected|actual|missing):")
out, prev, tail = [], False, collections.deque(maxlen=20)
for raw in sys.stdin.buffer.read().decode("utf-8", "replace").split("\n"):
    line = pre.sub("", raw, count=1)
    line = ctrl.sub("", ansi.sub("", line.replace("\t", " "))).rstrip()[:300]
    # #1008: no HTML comment opener or closer survives, so a log line cannot
    # carry a parseable Talos marker into a prompt or a trusted comment.
    line = line.replace("<!--", "<!- -").replace("-->", "- ->").replace("```", "` ` `")
    if line:
        tail.append(line)
    if keep.match(line):
        out.append(line)
        prev = line.startswith("FAIL  ")
    elif prev and follow.match(line):
        out.append(line)
        prev = False
    else:
        prev = False
    if len(out) >= cap:
        break
sys.stdout.write("".join(l + "\n" for l in out or list(tail)[-cap:]))
' "$1"
}
# The failed check runs of <sha> (the newest of each name), "name TAB run id TAB
# job id" per line: the required ones first (by name), then the others in the
# run's job order (run id, then job id; #1223). Nothing unless a required check
# is among them.
_vcs_ci_failure_excerpt_jobs() {
  python3 -I -c '
import json, re, sys
required = {l.strip() for l in sys.argv[1].splitlines() if l.strip()}
newest = {}
for c in json.load(sys.stdin).get("check_runs") or []:
    n = c.get("name")
    if n:
        key = (c.get("started_at") or "", c.get("id") or 0)
        if n not in newest or key > newest[n][0]:
            newest[n] = (key, c)
failed = []
for n, (_, c) in newest.items():
    if c.get("status") != "completed" or c.get("conclusion") in ("success", "skipped", "neutral"):
        continue
    url = c.get("html_url") or c.get("details_url") or ""
    run = re.search(r"/actions/runs/([0-9]+)", url)
    job = re.search(r"/job/([0-9]+)", url)
    job = job.group(1) if job else str(c.get("id") or "")
    order = (0, n, 0, 0) if n in required else (1, "", int(run.group(1)) if run else 0, int(job) if job.isdigit() else 0)
    failed.append((order, n, run, job))
if not any(o[0] == 0 for o, _, _, _ in failed):
    sys.exit(0)
for _, n, run, job in sorted(failed, key=lambda f: f[0]):
    if run:
        print(re.sub(r"[\x00-\x1f\x7f-\x9f]", " ", n) + "\t" + run.group(1) + "\t" + job)
' "$1"
}
# _vcs_ci_failure_excerpt_candidate <pr> <head> (#1223): the 40-hex sha of the
# merge-queue candidate the PR's trusted talos:queue comment written last
# (updatedAt, else updated_at, else createdAt; list order where a time is
# missing or unparseable) names, when
# that comment is `queue: ejected` at <head> and exactly one `Failing check: ...
# on candidate <branch> at <sha>: <url>` line above its first fence names one
# (_vcs_queue_ejected_at's rules). Nothing, and non-zero, otherwise.
_vcs_ci_failure_excerpt_candidate() {
  local _xc_json
  _xc_json="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" read-comments "$1" ${REPO:+--repo "$REPO"} 2>/dev/null)" || return 1
  [ -n "$_xc_json" ] || return 1
  _vcs_queue_ejected_at "$_xc_json" "$2" candidate
}
_vcs_ci_failure_excerpt_body() {
  local _x_ref="${ARGS[0]:-}" _x_sha _x_required _x_runs _x_jobs _x_name _x_run _x_job _x_log _x_lines _x_cand _x_pr="" _x_i _x_w _x_s _x_k _x_left
  local -a _x_names=() _x_runids=() _x_logs=() _x_got=() _x_want=() _x_share=()
  local _x_n=0 _x_why="no failed required job found" _x_out=""
  _x_unavailable() { printf 'ci-failure-excerpt: unavailable (%s)\n' "$1"; exit 0; }
  case "$PROVIDER" in
    github | github-api) ;;
    *) _x_unavailable "the $(printf '%s' "$PROVIDER" | tr -d '[:cntrl:]') provider has no CI log reader" ;;
  esac
  [ "${#ARGS[@]}" -eq 1 ] || _x_unavailable "usage: ci-failure-excerpt <pr|sha>"
  command -v gh >/dev/null 2>&1 || _x_unavailable "the gh CLI is not on PATH"
  _x_required="$(cfg merge.required_checks)"
  [ -n "$_x_required" ] || _x_unavailable "merge.required_checks is empty"
  _gh_init
  if [[ "$_x_ref" =~ ^[0-9a-f]{40}$ ]]; then
    _x_sha="$_x_ref"
  elif [[ "$_x_ref" =~ ^[0-9]+$ ]]; then
    _x_pr="$_x_ref"
    _x_sha="$(_gh_try GET "$_GH_API/pulls/$_x_ref" | _gh_field head.sha)" || _x_sha=""
    [[ "$_x_sha" =~ ^[0-9a-f]{40}$ ]] || _x_unavailable "could not read the head of PR #$_x_ref"
  else
    _x_unavailable "usage: ci-failure-excerpt <pr|sha>"
  fi
  _x_runs="$(_gh_pages "$_GH_API/commits/$_x_sha/check-runs?per_page=100" "" "check runs" check_runs)" \
    || _x_unavailable "could not read the check runs of $_x_sha"
  _x_jobs="$(printf '%s' "$_x_runs" | _vcs_ci_failure_excerpt_jobs "$_x_required")" \
    || _x_unavailable "could not parse the check runs of $_x_sha"
  # (#1223) A PR the merge queue ejected has no failed run of its own: its CI ran
  # on the queue's candidate. The candidate its talos:queue eject marker names at
  # this very head stands in; a sha argument never falls back.
  if [ -z "$_x_jobs" ] && [ -n "$_x_pr" ]; then
    _x_cand="$(_vcs_ci_failure_excerpt_candidate "$_x_pr" "$_x_sha")" || _x_cand=""
    if [[ "$_x_cand" =~ ^[0-9a-f]{40}$ ]]; then
      _x_runs="$(_gh_pages "$_GH_API/commits/$_x_cand/check-runs?per_page=100" "" "check runs" check_runs)" \
        || _x_unavailable "could not read the check runs of $_x_cand"
      _x_jobs="$(printf '%s' "$_x_runs" | _vcs_ci_failure_excerpt_jobs "$_x_required")" \
        || _x_unavailable "could not parse the check runs of $_x_cand"
    fi
  fi
  # Every failed job with lines, at most 60 (each shown job takes its header and
  # at least one line of the 120).
  while IFS=$'\t' read -r _x_name _x_run _x_job; do
    [ -n "$_x_run" ] || continue
    [ "$_x_n" -lt 60 ] || break
    _x_log="$(gh run view "$_x_run" ${REPO:+--repo "$REPO"} ${_x_job:+--job "$_x_job"} --log-failed 2>/dev/null)" \
      || { _x_why="could not read the log of run $_x_run"; continue; }
    _x_lines="$(printf '%s\n' "$_x_log" | _vcs_ci_failure_excerpt_filter 40)" || _x_lines=""
    [ -n "$_x_lines" ] || { _x_why="the log of run $_x_run is empty"; continue; }
    _x_names[_x_n]="$_x_name"; _x_runids[_x_n]="$_x_run"; _x_logs[_x_n]="$_x_log"; _x_got[_x_n]="$_x_lines"
    _x_want[_x_n]=$(($(printf '%s\n' "$_x_lines" | wc -l)))
    _x_n=$((_x_n + 1))
  done <<<"$_x_jobs"
  [ "$_x_n" -gt 0 ] || _x_unavailable "$_x_why"
  # (#1223) A fair share of the lines the headers leave: the job that wants the
  # fewest takes min(its lines, an equal share of what is left), and so on; on a
  # tie the later job goes first, so a remainder line falls to the earlier one.
  _x_left=$((120 - _x_n)); _x_k=$_x_n
  while IFS=$'\t' read -r _x_w _x_i; do
    [ -n "$_x_i" ] || continue
    _x_s=$((_x_left / _x_k))
    [ "$_x_w" -ge "$_x_s" ] || _x_s="$_x_w"
    _x_share[_x_i]="$_x_s"; _x_left=$((_x_left - _x_s)); _x_k=$((_x_k - 1))
  done <<<"$(for ((_x_i = 0; _x_i < _x_n; _x_i++)); do printf '%s\t%s\n' "${_x_want[$_x_i]}" "$_x_i"; done | sort -t "$(printf '\t')" -k1,1n -k2,2nr)"
  for ((_x_i = 0; _x_i < _x_n; _x_i++)); do
    _x_lines="${_x_got[$_x_i]}"
    [ "${_x_share[$_x_i]}" -ge "${_x_want[$_x_i]}" ] \
      || _x_lines="$(printf '%s\n' "${_x_logs[$_x_i]}" | _vcs_ci_failure_excerpt_filter "${_x_share[$_x_i]}")" || _x_lines=""
    [ -n "$_x_lines" ] || continue
    _x_out="${_x_out}job ${_x_names[$_x_i]} (run ${_x_runids[$_x_i]}):"$'\n'"$_x_lines"$'\n'
  done
  [ -n "$_x_out" ] || _x_unavailable "$_x_why"
  printf '%s' "$_x_out"
}
_vcs_ci_failure_excerpt() {
  local _x_out _x_rc=0
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] GET $_GH_API/pulls/<n> (head SHA); GET $_GH_API/commits/<sha>/check-runs; for a PR with no failed required job: GET $_GH_API/issues/<n>/comments (read-comments) and, when its talos:queue marker is ejected at the head, GET $_GH_API/commits/<candidate sha>/check-runs; gh run view <run> --job <job> --log-failed for every failed job (required first, then the run's job order) when a required check failed, the 120 lines shared fairly"
    return 0
  fi
  _x_out="$(_vcs_ci_failure_excerpt_body 2>/dev/null)" || _x_rc=$?
  if [ "$_x_rc" -ne 0 ] || [ -z "$_x_out" ]; then
    echo "ci-failure-excerpt: unavailable (the excerpt could not be read)"
  else
    printf '%s\n' "$_x_out"
  fi
  exit 0
}

# batch-members <lead> (#834): the numbers of the open issues whose body has a
# line `Batched into: #<lead>` (the number not followed by a digit) and that
# carry an `epic:<n>` label (the planner sets it on every member; only a user
# who can label can, so a stranger's issue cannot join a lead), ascending,
# one per line. One read, `list-issues` of whichever provider is configured, so
# every provider answers it the same way. Nothing on stdout and a non-zero exit
# when the list cannot be read (exit 3: callers fail closed on it and on nothing
# else, so a provider without the verb reads as unbatched); a lead with no member
# is no output and exit 0.
_vcs_batch_members() {
  local _bm_lead="${ARGS[0]:-}" _bm_list
  case "$_bm_lead" in
    '' | *[!0-9]*) echo "pipeline-vcs: batch-members: usage: batch-members <lead>" >&2; exit 2 ;;
  esac
  if [ "$DRY_RUN" = "true" ]; then
    echo "[dry-run] list-issues, then the open issues with a line 'Batched into: #$_bm_lead'"
    return 0
  fi
  _bm_list="$(VERB=list-issues; ARGS=(); _vcs_dispatch_provider)" \
    || { echo "pipeline-vcs: batch-members: could not read the issue list" >&2; exit 3; }
  printf '%s' "$_bm_list" | python3 -I -c '
import json, re, sys
lead = sys.argv[1]
line = re.compile(r"^[ \t]*Batched into:[ \t]*#" + lead + r"(?![0-9])", re.M)
def epic(i):
    for l in i.get("labels") or []:
        name = l.get("name") if isinstance(l, dict) else l
        if isinstance(name, str) and name.startswith("epic:"):
            return True
    return False
found = set()
for i in json.load(sys.stdin):
    n = i.get("number", i.get("id"))
    if isinstance(n, int) and not isinstance(n, bool) and epic(i) and line.search(i.get("body") or ""):
        found.add(n)
out = "".join("%d\n" % n for n in sorted(found))
sys.stdout.write(out)
' "$_bm_lead" || { echo "pipeline-vcs: batch-members: could not read the issue list" >&2; exit 3; }
}

# Use the same label snapshot as the stale-marker check. Fetching the PR a
# second time could credit a label that appeared after that check.
_vcs_approval_snapshot() {
  local _n="$1" _pr_data="$2" _input _policy
  _input="$(python3 -I -c '
import json, re, sys
data = json.load(sys.stdin)
head = data.get("headRefOid")
if not isinstance(head, str) or not re.fullmatch("[0-9a-f]{40}", head):
    sys.exit(1)
print(head)
for label in data["labels"]:
    name = label["name"]
    if not isinstance(name, str) or not name or "\n" in name or "\r" in name:
        sys.exit(1)
    print(name)
' <<< "$_pr_data")" || { echo "pipeline-vcs: check-approval-sha: invalid approval snapshot" >&2; return 1; }
  _approval_head="${_input%%$'\n'*}"
  _approval_labels="${_input#"$_approval_head"}"
  _policy="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --pr "$_n" --vcs "$SCRIPT_DIR/pipeline-vcs.sh" \
    --labels "${_approval_labels#$'\n'}")" || return 1
  _VCS_ACTIVE="${_policy##*$'\n'active=}"
  [[ "$_VCS_ACTIVE" =~ ^(-|[a-z]+(,[a-z]+)*)$ ]]
}

_vcs_require_roles() {
  local _head="$1" _labels="$2" _i _role _label _miss=0 _rr _sk=""
  local _RR_HEAD _RR_ROLES _RR_SKIPPED _RR_REASON _RR_MATCHED _RR_COUNT
  if _rr="$(_vcs_required_roles "$_VCS_ACTIVE")" && talos_review_decision "$_rr" "$_head"; then _sk="$_RR_SKIPPED"; fi
  for _i in "${!TALOS_APPROVAL_ROLES[@]}"; do
    _role="${TALOS_APPROVAL_ROLES[$_i]}"
    case ",$_VCS_ACTIVE," in *",$_role,"*) ;; *) continue ;; esac
    case ",$_sk," in *",$_role,"*) continue ;; esac
    _label="${TALOS_APPROVAL_LABELS[$_i]%%|*}"
    case "$_labels"$'\n' in *$'\n'"$_label"$'\n'*) continue ;; esac
    _miss=1
    printf 'missing role=%s label=%s\n' "$_role" "$_label"
    echo "pipeline-vcs: check-approval-sha: MISSING $_label ($_role)" >&2
  done
  [ "$_miss" -eq 0 ] || return 1
  echo "check-approval-sha: all approval labels are current"
}

# ready-pr / draft-pr --issue N (#897) names the issue for the hand pr-opened
# event; the provider never sees it.
_HAND_ISSUE=""
if [ "$VERB" = "ready-pr" ] || [ "$VERB" = "draft-pr" ]; then
  _hi_keep=() _hi_i=0
  while [ "$_hi_i" -lt "${#ARGS[@]}" ]; do
    if [ "${ARGS[$_hi_i]}" = "--issue" ] && [ "$((_hi_i + 1))" -lt "${#ARGS[@]}" ]; then
      _HAND_ISSUE="${ARGS[$((_hi_i + 1))]}"
      _hi_i=$((_hi_i + 2))
    else
      _hi_keep+=("${ARGS[$_hi_i]}")
      _hi_i=$((_hi_i + 1))
    fi
  done
  ARGS=(${_hi_keep[@]+"${_hi_keep[@]}"})
fi

# The scoped reads of `collect --issue <N>` (#1208) are GitHub's: one
# `GET issues/<N>` stands in for the open-issue pagination and for the
# label-wide needs-owner list. Every other provider answers exit 2 with the line
# pipeline-next.py reads as "no such verb", and the collect makes the bulk reads
# it always made -- a slower pass, never a different one.
if [ "$VERB" = "list-issues" ] || [ "$VERB" = "list-needs-owner" ]; then
  for _scoped_a in ${ARGS[@]+"${ARGS[@]}"}; do
    [ "$_scoped_a" = "--issue" ] || continue
    _vcs_is_github || { echo "pipeline-vcs: $VERB: --issue is not implemented for provider $PROVIDER" >&2; exit 2; }
    break
  done
fi

_vcs_design_guard
_DISPATCH_RC=0
_vcs_landing_lock
case "$VERB" in
  batch-members) _vcs_batch_members ;;
  ci-failure-excerpt) _vcs_ci_failure_excerpt ;;
  pr-checks-required) _vcs_pr_checks_required_dispatch ;;
  ref-checks-required) _vcs_ref_checks_required_dispatch ;;
  required-roles) _vcs_required_roles ;;
  pr-is-draft|pr-ci-runs|pr-closes-issue|ready-pr|draft-pr) _vcs_draft_gate_dispatch ;;
  create-pr) if [ "$_PR_DRAFT" = "true" ]; then _vcs_draft_gate_dispatch; else _vcs_dispatch_provider; fi ;;
  list-assignees|list-needs-owner|base-protection) _vcs_repo_cached_dispatch ;;
  *) _vcs_dispatch_provider ;;
esac
_DISPATCH_RC=$?

# ── Write journal (#418) ──────────────────────────────────────────────────────
# pipeline-agent.sh exports TALOS_WRITE_LOG to a runner when a failover chain is
# configured; a successful non-idempotent verb appends its name (no body) so a
# provider failure after a write is never rerun on another runner. Unset: no-op.
[ "$_DISPATCH_RC" -eq 0 ] && _vcs_journal_write

# The write already happened. A failed tree comparison must not become an
# ordinary merge failure or a retryable rate limit (even a cleanup DELETE).
if [ "$_DISPATCH_RC" -eq 0 ] && [ "$DRY_RUN" != true ] && [ -n "$_MERGE_GUARD" ] && [ -n "${TALOS_MERGE_TREE-}" ]; then
  _vcs_rl_clear
  _landed_tree="$TALOS_MERGE_TREE"
  unset TALOS_MERGE_TREE TALOS_MERGE_BASE_SHA TALOS_MERGE_ISSUE TALOS_MERGE_PR_LABELS TALOS_MERGE_ISSUE_LABELS
  bash "$SCRIPT_DIR/pipeline-landing.sh" verify "${ARGS[0]}" "$_landed_tree" || exit 6
fi

# ── Post-dispatch: hand_note for a hand-removed pipeline:blocked ──────────────
# A label-issue / label-pr that removed pipeline:blocked (see _vcs_hand_note for
# who counts as a hand). Only a succeeded call is recorded.
if [ "$_DISPATCH_RC" -eq 0 ] && { [ "$VERB" = "label-issue" ] || [ "$VERB" = "label-pr" ]; } \
    && [ "${#ARGS[@]}" -ge 2 ]; then
  case "${ARGS[0]}" in
    ''|*[!0-9]*) ;;
    *)
      for ((_hn_i = 1; _hn_i < ${#ARGS[@]} - 1; _hn_i++)); do
        if [ "${ARGS[$_hn_i]}" = "--remove" ] && [ "${ARGS[$((_hn_i + 1))]}" = "pipeline:blocked" ]; then
          _vcs_hand_note unblocked "--${VERB#label-}" "${ARGS[0]}"
          break
        fi
      done
      ;;
  esac
fi

# ── Post-dispatch: label-pr approval-marker warning (#94, #115) ──────────────
# After label-pr successfully adds a recognised approval label, verify that a
# matching marker comment exists at the current head.  Fetches headRefOid and
# comments directly — no label re-read, no race window (#115).  Exit remains 0
# (profiles label before stamping; the merge gate is the hard enforcement).
# Only runs for the github provider.
#
# Invariant: _ADDING_APPROVAL_LABELS is known locally; no remote label fetch is
# needed.  The only remote reads are headRefOid (cheap) and comments (already
# present in the PR object).  The race that plagued check-approval-sha cannot
# occur here because we never re-read the labels we just applied.
if [ "$VERB" = "label-pr" ] && [ -n "${_ADDING_APPROVAL_LABELS:-}" ] \
    && [ "${_REQUIRE_MARKER:-false}" = "false" ] && [ "$DRY_RUN" != "true" ] \
    && _vcs_is_github && [ "$_DISPATCH_RC" -eq 0 ]; then
  _pd_missing=false
  if _pd_stamped="$(_vcs_stamped_roles "$_LABEL_PR_N")"; then
    for _pd_lbl in $_ADDING_APPROVAL_LABELS; do
      _vcs_label_stamped "$_pd_lbl" "$_pd_stamped" || { _pd_missing=true; break; }
    done
  fi
  if [ "$_pd_missing" = "true" ]; then
    echo "pipeline-vcs: label-pr: WARNING — added approval label(s) but no approval marker found at current head." >&2
    echo "pipeline-vcs: label-pr: If you have not already posted your verdict reasoning, do so first." >&2
    echo "pipeline-vcs: label-pr: The gate will reject this PR. Post the marker:" >&2
    for _lp_wl in $_ADDING_APPROVAL_LABELS; do
      printf 'pipeline-vcs:   bash scripts/pipeline-vcs.sh post-approval %s %s\n' \
        "$_LABEL_PR_N" "$(_vcs_label_role "$_lp_wl")" >&2
    done
  fi
fi

# ── Post-dispatch: comment-pr hand-built marker warning (#146) ────────────────
# After comment-pr successfully posts, warn when the body's final non-whitespace
# line is a hand-built talos:approval HTML comment. The check is scoped to the
# last non-whitespace line only (#140: prose discussing the marker format does
# not trigger this). GitHub-only. Exit remains 0 (nudge, not a wall).
if [ "$VERB" = "comment-pr" ] && [ "$_DISPATCH_RC" -eq 0 ] \
    && [ "$DRY_RUN" != "true" ] \
    && _vcs_is_github; then
  _cp_warn_body="${ARGS[1]-}"
  if [ -n "$_cp_warn_body" ]; then
    printf '%s' "$_cp_warn_body" | python3 -I -c "
import re, sys
body = sys.stdin.read()
stripped = body.rstrip()
last_line = stripped.rsplit('\n', 1)[-1].strip()
MARKER_RE = re.compile(r'<!--\s*talos:approval\b[^>]*-->')
if MARKER_RE.match(last_line):
    sys.stderr.write(
        'pipeline-vcs: comment-pr: warning -- body ends with a hand-built'
        ' talos:approval marker; use post-approval instead to ensure'
        ' correct format and label application\n'
    )
" || true
  fi
fi

exit "$_DISPATCH_RC"
