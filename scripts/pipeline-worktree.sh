#!/usr/bin/env bash
# pipeline-worktree.sh — lifecycle for per-issue developer worktrees and
# Claude Code harness worktrees.
#
# The developer subagent runs with isolation:"worktree" and implements on a
# branch named fix/issue-<N>-<slug> (or feat/issue-<N>-<slug>). Once that
# worktree has commits it is NOT auto-removed, so it must be cleaned up
# explicitly after the PR merges. The orchestrator also runs `sweep`
# unconditionally at the END of every run (skills/pipeline/SKILL.md Step 5),
# in addition to the Step 1 startup backstop — otherwise worktrees pile up on
# disk between runs.
#
# `sweep` reclaims two categories of worktree:
#   - issue-pattern:   <prefix>/issue-<N>-... — created by the developer/QA
#                       stages for one issue.
#   - harness worktrees: branches named worktree-agent-<hash>, created by the
#                       Claude Code harness itself (not by Talos) for agent
#                       sessions. Talos only reclaims these after the fact —
#                       it never creates or controls them.
#
# Safety: a worktree in either category is NEVER deleted (by `sweep` or
# `remove`) while it has uncommitted changes, commits its upstream doesn't
# have yet ("unpushed"), or whose dirty state simply can't be determined
# (a broken/corrupted worktree fails `git status --porcelain` closed, not
# open). When no upstream is configured (or it can no longer be resolved,
# e.g. deleted on the remote and pruned) the ahead-check falls back to the
# repo's default branch instead of assuming "nothing to lose" — this applies
# equally to issue worktrees with real, never-pushed commits and to harness
# worktrees, which have no PR/push precedent at all. Such worktrees are
# listed in the command's output (path, branch, reason) instead of being
# silently skipped. A worktree whose directory no longer exists (prunable) is
# always reclaimed, regardless of dirty/unpushed state — there is no working
# tree left to preserve.
#
# Verbs:
#   remove <issue-number>   Remove EVERY worktree for issue <N> -- the
#                           developer worktree AND any Claude Code harness
#                           (`agent-*`) worktree tagged to <N> (#240) -- and
#                           delete their now-merged local branches. Idempotent:
#                           a no-op (exit 0) when no matching worktree exists.
#                           The issue's saved work (`save`) that was never
#                           restored is moved to
#                           refs/talos/kept/<N>/<role>-<sha8>, which nothing
#                           deletes, with one line `talos:saved-work state=kept
#                           why=unrestored ref=<ref> commit=<sha> restore=<cmd>`
#                           per ref (#1687).
#   sweep [<open-id>...]    Remove every non-main worktree whose issue is NOT
#                           in the open-id list -- developer AND harness
#                           worktrees alike, regardless of dirty/unpushed
#                           state (#240): an untagged or otherwise
#                           unidentifiable worktree counts as "not open".
#                           Preserves ONLY worktrees tagged/identified with an
#                           open id (plus lane homes and the current
#                           checkout, as always). Also deletes merged local
#                           pipeline branches (#677): name `<prefix>/issue-<N>-*`,
#                           not main/master/the configured base, not the head
#                           of an open PR (`pipeline-vcs.sh list-prs` once; on
#                           failure, branch cleanup is skipped -- fail safe),
#                           and merged: tip reachable from a remote ref, or
#                           `find-pr <N> merged` returns it with a head commit
#                           equal to the tip (lookup failure, no head commit or
#                           later local commits keep the branch). Any other branch is kept.
#                           Runs `git worktree prune` afterward. Prints one
#                           line per removal/deletion and a summary line
#                           `talos:worktree-sweep removed=<n> kept=<n>
#                           freed=<size> branches_deleted=<n>`, plus
#                           ` branches=<a>,<b>` when n>0.
#   tag <issue-number>      Write <current worktree toplevel>/.talos/env
#                           (the #186 KEY=value format) so `remove`/`sweep`
#                           can identify this worktree even when it isn't a
#                           developer worktree (QA/reviewer/security/docs
#                           harness worktrees, #240). Idempotent (overwrites).
#                           Refuses -- with a clear error, exit 1 -- to run in
#                           the main worktree (the one whose toplevel is the
#                           parent directory of the repo's shared
#                           `git-common-dir`), so the orchestrator's own
#                           checkout can never be mistaken for a disposable
#                           issue worktree.
#   status                  Print worktree/dirty/branch counts and the total
#                           size of .talos/worktrees (plus any legacy
#                           .claude/worktrees left to reclaim).
#   list                    Print "id<TAB>path<TAB>branch" for each issue and
#                           harness worktree (id is "-" for harness entries).
#                           When the count of non-active worktrees (excluding
#                           lane homes and the current checkout) exceeds
#                           execution.worktree_warn_threshold (default 10),
#                           prints a final warning line.
#   create <n> <branch>     Create a worktree for issue <n> on a new local
#                           <branch> off origin/<default-branch> (best-effort
#                           default: origin/HEAD, else local main/master), at
#                           .talos/worktrees/<branch, "/" -> "-">. Prints
#                           the absolute worktree
#                           path on stdout. After creating it, writes
#                           <worktree>/.talos/env with two plain `KEY=value`
#                           lines (TALOS_ISSUE_NUMBER, TALOS_WORKTREE_PATH;
#                           raw values, no quoting) so `pipeline-verify.sh`
#                           can resolve stage identity with zero arguments
#                           from inside that worktree (#186). This file is
#                           PARSED line-by-line by the reader, never
#                           `source`d, so no shell quoting is needed even
#                           when the worktree path contains spaces. This is
#                           a PER-WORKTREE file at that worktree's own root.
#                           It is NOT run state: the shared events log lives
#                           at <git-common-dir>/talos/events.jsonl (#517),
#                           resolved once via _talos_state_dir (`git rev-parse
#                           --git-common-dir`), outside every git tree and
#                           shared by every worktree of this repo. Same
#                           ".talos/" name, different resolution: this
#                           in-tree .talos/ is auto-ignored via
#                           .git/info/exclude by _talos_ignore_in_tree
#                           (#517 -- one appended line, never a tracked
#                           .gitignore), so a stage's `git add -A` can never
#                           commit it. `create` acquires the same
#                           repo-wide lock as `remove`/`sweep` (#180) since
#                           `git worktree add` races their mutation of the
#                           shared git-common-dir metadata. `tag` (#240)
#                           writes the very same per-worktree file from
#                           inside an already-created worktree instead.
#   checkpoint <issue-number> [--local] [--runner R] [--model M]
#                           WIP-commit and push the issue branch, then refresh
#                           the handoff file (#419). The current branch must
#                           match <prefix>/issue-<N>- (exit 1 otherwise), so
#                           it works in a worktree and in the orchestrator's own
#                           checkout, and can never commit on main. Stages with
#                           `git add -A` (never .talos/ or .claude/worktrees/)
#                           and unstages every path check-pr-files would refuse
#                           (merge.forbidden_files and _allow included). With a
#                           stage-start baseline for this checkout (#1116:
#                           <handoff dir>/<N>.baseline, written by
#                           pipeline-agent.sh), it stages tracked changes and
#                           the untracked files not listed there; the listed ones
#                           predate the stage, stay unstaged and are named in one
#                           stderr line. Another checkout's baseline is ignored;
#                           an unreadable one stages nothing (exit 1). Commit
#                           `wip(#<N>): checkpoint` (no [skip ci]); nothing to
#                           commit is fine. Pushes `HEAD:refs/heads/<branch>`
#                           (never forced, outside the repo-wide lock) unless
#                           --local. The handoff fields come as one JSON object
#                           on stdin (stage, criteria_done, criteria_remaining,
#                           last_verify, decisions, next_step); omitted fields
#                           keep their previous value. Exit: 0 ok; 1 refused or
#                           git failure; 2 usage; 3 push failed (commit kept,
#                           handoff written); 4 handoff rejected (commit and
#                           push done, previous handoff kept).
#   handoff <issue-number>  Print the validated handoff JSON; exit 1 with one
#                           line when it is absent, invalid or stale. Read-only,
#                           works from any directory of the repo.
#   save <issue-number> <developer|docs>
#                           Take a stage's unfinished work out of the current
#                           checkout (#1681): local commits origin does not have,
#                           tracked changes, new files, deletions and a merge in
#                           progress become one commit under
#                           refs/talos/wip/<N>/<role>. Every worktree of the clone
#                           sees that ref; it is never pushed, so the work stays on
#                           this machine. No hook runs, nothing is signed. Files
#                           `checkpoint` would leave out (the stage-start baseline,
#                           forbidden-files patterns) stay on disk; a file that is
#                           as the base committed it is not left out. Then, for
#                           developer, the checkout is detached at origin/<base>
#                           and the local issue branch deleted; for docs it stays
#                           on its branch, at origin's head. A developer that has
#                           not made the issue's branch yet is saved too. An earlier
#                           save still there is renamed <ref>-<sha8> first. One stdout line,
#                           exit 0: `talos:saved-work state=saved ref=<ref>
#                           commit=<sha>` or `state=nothing` (nothing done). Exit 1
#                           with one stderr line and the checkout as it was when a
#                           tracked change cannot be saved: it matches a forbidden
#                           pattern, a rebase, cherry-pick or revert is in progress
#                           (finish or abort it), or git refuses.
#                           Not covered: a checkout with a checked-out submodule or
#                           a nested repository (git keeps their files elsewhere).
#                           Both verbs check that first. `save` then answers
#                           `state=unsupported why=submodule`, exit 0, and writes and
#                           moves nothing; `restore` keeps a ref, why=submodule.
#   save-covers             Read-only, no output: exit 0 when `save` covers the
#                           current checkout, 1 when it does not or git could not
#                           list it. pipeline-agent.sh asks before it leaves a
#                           stage's work to the run.
#   restore <issue-number> <developer|docs>
#                           Put saved work back in the current checkout: the
#                           branch, its local commits, the rest as uncommitted
#                           changes (new files intent-to-add, so `git diff` shows
#                           them) and the merge in progress with its index: what
#                           git staged is staged, a conflict is unresolved, and
#                           `git add <file>` and `git commit` finish it as if it had
#                           never been saved. For docs, local commits come back as
#                           changes too. Work saved before a branch was made comes
#                           back on a detached HEAD. The ref is removed, and the
#                           checkout is marked while any of the work is
#                           uncommitted or unpushed (no failover checkpoints it).
#                           A guarded config file the stage changed is not put
#                           back (#1687): the commit is then also kept under
#                           refs/talos/kept/, and a `state=held why=guarded-config
#                           path=<file> base=<sha> ref=<ref>` line follows. A
#                           config change the stage committed is undone in one
#                           commit on top of it.
#                           One stdout line, exit 0: `talos:saved-work state=none`,
#                           `state=restored commit=<sha> branch=<name|none>
#                           [merge=<sha>]`, or
#                           `state=kept why=<why> ref=<ref> commit=<sha>`, nothing
#                           touched: head-moved (origin's branch is not part of the
#                           saved history), origin-unread (origin could not be read,
#                           so that is unknown), checkout-dirty, branch-held (by another
#                           worktree), branch-ahead (the local branch has other
#                           commits), checkout-refused, submodule (above). One
#                           `state=kept why=older` line per renamed ref. Exit 1
#                           when git failed half-way; the ref is still there.
#                           Both verbs: 2 usage.
#   to-base <issue-number>  After issue <N>'s PR merged (#601): put the CURRENT
#                           checkout back on the base branch (`base_branch`,
#                           else the default branch). One line on stdout,
#                           `talos:checkout state=<state>`, exit 0:
#                             returned  it was on <prefix>/issue-<N>-... with
#                                       no staged or unstaged change to a
#                                       tracked file: switched to the base,
#                                       `git pull --ff-only`, the issue branch
#                                       deleted with `git branch -D` (a squash
#                                       merge is not an ancestor). Recovery
#                                       supplies TALOS_LANDING_HEAD and keeps
#                                       any branch not verified at that tip.
#                             synced    it was on the base: only the pull
#                             kept      any other branch, another issue's
#                                       branch: nothing done
#                             returned  also from a detached HEAD (#644), same
#                                       checks; no branch to delete
#                             failed reason=dirty|switch-failed|pull-failed
#                                       a tracked change on the issue branch
#                                       (nothing touched), a refused switch, a
#                                       pull that is not a fast-forward (run
#                                       once, never retried); stderr says more
#                           Never forced: no `checkout -f`, `reset`, `stash` or
#                           `clean`. Exit 2 for a missing or non-numeric <N>.
#                           Not under the repo-wide lock: the pull is a network
#                           call, and only this checkout and its own branch
#                           are touched.
#   pr-worktree <issue> <pr>
#                           The checkout a PR-side stage that writes (docs) runs
#                           in (#640): prints the absolute path of a worktree on
#                           PR <pr>'s head branch (`pipeline-vcs.sh
#                           pr-head-ref`). A worktree that already holds that
#                           branch (the developer's, or the current checkout) is
#                           used as it is, with no git write. Otherwise one is
#                           created at <main checkout>/.talos/worktrees/<branch,
#                           "/" -> "-"> from origin/<branch> (fetched first): on
#                           the local branch fast-forwarded to it when one
#                           exists, else on a new tracking branch. The new
#                           worktree is tagged for <issue> (.talos/env, as
#                           `create`), and `.talos/worktrees/` goes into
#                           info/exclude when git does not already ignore it,
#                           so the main checkout stays clean. Under the
#                           repo-wide lock. Exit 1, nothing left behind, when
#                           the head branch is unreadable or not a valid branch
#                           name, origin has no such branch, the path exists
#                           without that branch, or the local branch has
#                           diverged from origin's; 2 usage.
#   free-pr-branch <issue> <pr> [--leased]
#                           Before a developer fix round of `talos.sh run`
#                           (#1220): frees PR <pr>'s head branch (`pipeline-vcs.sh
#                           pr-head-ref`) for the current checkout when another
#                           worktree holds it. Under the repo-wide lock. One
#                           stdout line:
#                             talos:pr-branch state=free  (exit 0) no worktree
#                                       holds the branch, or the current
#                                       checkout does; no git write
#                             talos:pr-branch state=freed path=<p>  (exit 0)
#                                       the holder was removed and its local
#                                       branch deleted (it had no commit
#                                       origin/<branch> lacks), or its record
#                                       named a missing directory and was pruned
#                             talos:pr-branch state=held why=<why> path=<p>
#                                       (exit 3) nothing touched. <why>:
#                                       dirty (a `git status --porcelain`
#                                       line), status-failed, unpushed (a
#                                       commit origin/<branch> lacks, after a
#                                       fetch; a failed fetch or no such origin
#                                       branch counts), lane-home
#                                       (.talos-lane-home), main-worktree,
#                                       leased (--leased given, or the holder
#                                       is the checkout of a live `talos.sh
#                                       run`: its runs/<key>.pid names a live
#                                       pid), nested (another worktree record
#                                       lies under the holder's directory),
#                                       remove-failed (git could not remove
#                                       the holder or prune its record)
#                           Exit 1 with one stderr line when the head branch is
#                           unreadable or not a valid branch name, or outside a
#                           repository; 2 usage.
#   docs-pushed <branch> [<sha>]
#                           Read-only (#1687): exit 0 when nothing of <branch> is
#                           missing from <sha>, the PR head (default: origin's
#                           branch, fetched): no local commit it lacks, and, in
#                           the worktree that holds <branch>, no uncommitted change
#                           or new file the stage-start record (<N>.dirty) does
#                           not hold with the same content
#                           (with TALOS_DOCS_SKIP=1, `docs-gate`'s own stamp, only
#                           uncommitted *.md or docs/ edits). Exit 1 with one
#                           stderr line otherwise, or when it cannot tell.
#                           `post-approval <pr> docs` and `talos.sh run` ask.
#   commit-docs <pr> -- <file>...
#                           The docs stage's one git write (#607): stage the
#                           named files, commit them and push. The headless docs
#                           role has no `git add`, `git commit` or `git push`
#                           rule, because those act on whatever branch is
#                           checked out; this verb checks first. Refused (exit
#                           1, nothing committed or pushed) unless the current
#                           branch is the head branch of PR <pr> as the provider
#                           reports it (`pipeline-vcs.sh pr-head-ref`: github,
#                           gitlab, azure; unreadable = refused) and is
#                           not main, master or the base branch; when the index
#                           already has staged changes; when a <file> is a
#                           directory, a symlink, ignored, outside the checkout
#                           or one check-pr-files would refuse (a deleted
#                           tracked file is fine); and when TALOS_ROLE names a
#                           role other than docs. The commit message is stdin
#                           (`docs: update docs (#<pr>)` when empty); the repo's
#                           commit hooks run. Pushes `HEAD:refs/heads/<branch>`,
#                           never forced. Exit: 0 ok (also `nothing to commit`);
#                           1 refused or git failure; 2 usage; 3 push failed
#                           (commit kept locally).
#
# The handoff lives at <git common dir>/talos/handoff/<N>.json (the #517
# relocation: the old <repo-root>/.talos/ path IS inside the tree in a normal
# clone): mode 0600 in a 0700 directory, outside every git tree, never staged
# or pushed, this machine only.
# It is size-capped (8 KiB) and schema-checked, and a value that looks like a
# credential, or contains the value of a *TOKEN*/*KEY*/*SECRET*/*PASSWORD*
# environment variable, is rejected, never redacted. A rejection is advisory
# (exit 4, previous handoff kept): the commit and push stand. `sweep` leaves it;
# `remove <N>` deletes it along with the worktree.
#

# `remove` and `sweep` act on the repository containing the current working
# directory and run `git worktree prune` afterward — including when nothing
# matched for removal. `create` does not prune (it only adds). Safe to run
# from the orchestrator's main checkout (worktrees are listed repo-wide).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# The branch prefixes of `<prefix>/issue-<N>-...` (#1073): the one shared list,
# TALOS_BRANCH_PREFIX_ALT of pipeline-contract.sh (a regex alternation), exported for
# the embedded Python. Fatal when missing: a guessed list would adopt or leave
# the wrong branches.
if [ -f "$SCRIPT_DIR/pipeline-contract.sh" ]; then
  # shellcheck disable=SC1091
  . "$SCRIPT_DIR/pipeline-contract.sh"
fi
if [ -z "${TALOS_BRANCH_PREFIX_ALT:-}" ]; then
  echo "pipeline-worktree: pipeline-contract.sh is missing or lists no branch prefixes; reinstall Talos" >&2
  exit 1
fi
export TALOS_BRANCH_PREFIX_ALT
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

# _talos_state_dir / _talos_ignore_in_tree (#517): the one canonical
# resolvers in pipeline-paths.sh -- the handoff location and the .talos/
# self-ignore rule. Hard dependency, the same fail-closed pattern as
# pipeline-cfg-cache.sh above.
if [ -f "$SCRIPT_DIR/pipeline-paths.sh" ]; then
  . "$SCRIPT_DIR/pipeline-paths.sh"
else
  echo "talos: pipeline-paths.sh missing; reinstall Talos" >&2
  exit 1
fi
# pipeline-lock.sh (#180): `git worktree add/remove` races on the same
# repo's shared .git metadata when two stages run concurrently
# (issues.max_parallel > 1) -- serialize remove/sweep bodies below. Guarded
# like pipeline-cfg-cache.sh above: a missing helper is fatal, never an
# unlocked run.
if [ -f "$SCRIPT_DIR/pipeline-lock.sh" ]; then
  . "$SCRIPT_DIR/pipeline-lock.sh"
else
  echo "talos: pipeline-lock.sh missing; reinstall Talos" >&2
  exit 1
fi

# Lock is keyed on the repo's shared git dir (via --git-common-dir, which
# resolves to the SAME path from any of that repo's worktrees) so concurrent
# `remove`/`sweep` invocations from different worktree checkouts of the same
# repo still serialize against each other, and different repos never share a
# lock.
_WT_GIT_COMMON_DIR="$(git rev-parse --git-common-dir 2>/dev/null || echo .git)"
_WT_LOCK_RESOURCE="$_WT_GIT_COMMON_DIR/talos-worktree"

verb="${1:-}"; shift || true

# Emit "path<TAB>branch<TAB>id" for every worktree whose checked-out branch is
# <prefix>/issue-<id>-...  Parses `git worktree list --porcelain`.
_issue_worktrees() {
  git worktree list --porcelain 2>/dev/null | python3 -I -c '
import os, re, sys

def emit(path, branch):
    if not (path and branch):
        return
    m = re.search(r"refs/heads/(?:" + os.environ["TALOS_BRANCH_PREFIX_ALT"] + r")/issue-(\d+)-", branch)
    if m:
        short = branch[len("refs/heads/"):]
        print("\t".join([path, short, m.group(1)]))

path = branch = None
for line in sys.stdin:
    line = line.rstrip("\n")
    if line.startswith("worktree "):
        path, branch = line[len("worktree "):], None
    elif line.startswith("branch "):
        branch = line[len("branch "):]
    elif line == "":
        emit(path, branch)
        path = branch = None
emit(path, branch)  # final block may have no trailing blank line
'
}

# Emit "path<TAB>branch" for every worktree whose checked-out branch is
# worktree-agent-<hash> — the naming the Claude Code harness uses for its own
# agent-session worktrees. Same porcelain-parsing shape as _issue_worktrees.
_harness_worktrees() {
  git worktree list --porcelain 2>/dev/null | python3 -I -c '
import re, sys

def emit(path, branch):
    if not (path and branch):
        return
    if re.match(r"refs/heads/worktree-agent-", branch):
        short = branch[len("refs/heads/"):]
        print("\t".join([path, short]))

path = branch = None
for line in sys.stdin:
    line = line.rstrip("\n")
    if line.startswith("worktree "):
        path, branch = line[len("worktree "):], None
    elif line.startswith("branch "):
        branch = line[len("branch "):]
    elif line == "":
        emit(path, branch)
        path = branch = None
emit(path, branch)
'
}

# True when $1 is a lane HOME checkout — a long-lived working directory for a
# pipeline lane (canonical or an LLM-experiment branch), not a disposable
# per-issue worktree. Marked by an untracked .talos-lane-home file, which never
# propagates into worktrees created from a branch.
#
# Why: all lanes share ONE git repo, so `sweep` is repo-wide. An inline runner
# (agents.runner: pi) checks out <prefix>/issue-<N>-* directly in its lane home,
# which makes that home match _issue_worktrees. Sweeping from another lane would
# delete a live lane's working directory mid-run.
_is_lane_home() {
  [ -f "$1/.talos-lane-home" ]
}

# True when $1 is the checkout we are running from (or an ancestor of it).
#
# In inline/no-subagent harnesses (agents.runner: pi) the developer stage works
# directly in the orchestrator's own checkout rather than a disposable
# worktree, so that checkout ends up with fix/issue-<N>-* checked out and
# therefore MATCHES _issue_worktrees. Removing it deletes the running session's
# working directory: every later command fails with "no such file or
# directory" and the run cannot recover in place. Never remove the checkout we
# are standing in — in subagent mode this is a no-op, because the orchestrator
# sits in the main checkout while issue worktrees live elsewhere.
_is_self() {
  local target here
  target="$(cd "$1" 2>/dev/null && pwd -P)" || return 1
  here="$(pwd -P)"
  [ "$here" = "$target" ] && return 0
  # A bare `case` with no matching pattern exits 0, so the fallthrough must be
  # an explicit `return 1` — otherwise this reports every path as self.
  case "$here" in "$target"/*) return 0 ;; esac
  return 1
}

# The repo's best-effort default branch: origin/HEAD if known locally, else a
# local main/master. Used only as the "base ref" fallback for branches with no
# upstream configured. Empty (and exit 1) when neither is resolvable.
_default_branch_ref() {
  local ref b
  ref="$(git symbolic-ref -q --short refs/remotes/origin/HEAD 2>/dev/null)"
  if [ -n "$ref" ]; then printf '%s' "$ref"; return 0; fi
  for b in main master; do
    if git show-ref --verify --quiet "refs/heads/$b"; then
      printf '%s' "$b"
      return 0
    fi
  done
  return 1
}

# True when local branch $1 has commits ahead of its upstream/base ref --
# i.e. genuinely unpushed work. Used for BOTH issue-pattern and harness
# worktrees (issue #170 review round 2: these were two near-duplicate
# functions -- _ahead_of_upstream compared only against the upstream and
# treated "no upstream configured" as fail-open "not ahead", while
# _ahead_of_base fell back to the default branch. That divergence was itself
# a bug: an issue worktree with real, committed-but-never-pushed work (no PR
# opened yet, so no upstream at all) read as "not ahead" and was silently
# swept. There is exactly one safe rule now, applied everywhere: no upstream
# (or an unresolvable one) always falls back to comparing against the repo's
# default branch, never to "nothing to lose".
#
# `--verify --quiet` is required: a bare `rev-parse --symbolic-full-name`
# prints the literal, unresolved "$branch@{upstream}" token to stdout when the
# upstream can't be resolved (exit 128) instead of leaving it empty, so a
# careless "$(...)" capture can read that token back as if it were a real ref
# and feed it to `git rev-list --count`, which then fails silently (stderr
# redirected) and reads back as "0 commits ahead" -- exactly the bug this
# guards against, both for a deleted+pruned remote branch and for no upstream
# at all. Any unresolvable base (no upstream and no default branch), or any
# later failure to compute the ahead count, fails safe toward "ahead" so the
# worktree is preserved rather than guessed away.
#
# A branch that IS the resolved default branch itself (base == branch, e.g. a
# lane home checked out on main) is never "ahead" of itself.
_ahead_of_base() {
  local branch="$1" base ahead
  base="$(git rev-parse --verify --quiet --abbrev-ref --symbolic-full-name "$branch@{upstream}" 2>/dev/null)"
  if [ -z "$base" ]; then
    base="$(_default_branch_ref)" || return 0
    [ "$base" = "$branch" ] && return 1
  fi
  ahead="$(git rev-list --count "$base..$branch" 2>/dev/null)" || return 0
  [ -z "$ahead" ] && return 0
  [ "$ahead" -gt 0 ]
}

# Single "is this worktree safe to delete" gate, shared by remove and sweep
# for both worktree categories (issue-pattern and harness). Prints a reason
# ("status failed", "dirty", "unpushed", or "dirty,unpushed") when worktree
# $1 (branch $2) must be preserved. Prints nothing when every check succeeds
# and it is safe to remove.
#
# The status check captures `git status --porcelain`'s output and exit code
# SEPARATELY and checks the exit code first: a broken/corrupted worktree
# (bad index, permission error, etc.) also prints nothing to stdout, which is
# indistinguishable from a genuinely clean tree if only `-n "$(...)"` is
# tested -- that misread it as clean and let a worktree whose real state is
# unknown be force-removed with no trace. Any non-zero status short-circuits
# straight to "status failed" without also running the ahead check, since a
# worktree we can't even inspect can't be trusted for anything else either.
_preserve_reason() {
  local path="$1" branch="$2" status_out status_rc unpushed=""
  status_out="$(git -C "$path" status --porcelain 2>/dev/null)"
  status_rc=$?
  if [ "$status_rc" -ne 0 ]; then
    printf 'status failed'
    return
  fi
  _ahead_of_base "$branch" && unpushed="unpushed"
  if [ -n "$status_out" ] && [ -n "$unpushed" ]; then
    printf 'dirty,unpushed'
  elif [ -n "$status_out" ]; then
    printf 'dirty'
  else
    printf '%s' "$unpushed"
  fi
}

# ── #240: unified worktree identification, used by remove/sweep/tag/status ──
#
# Prior to #240, `remove`/`sweep` only ever recognized two hard-coded
# patterns: developer worktrees (<prefix>/issue-<N>-...) and the Claude Code
# harness's own worktree-agent-<hash> branches. Neither pattern covers a
# harness worktree the ORCHESTRATOR spawned for QA/reviewer/security/docs
# (branch/dir named "agent-*" by the harness, no issue number anywhere in
# it) -- those only ever got reclaimed when the harness itself judged them
# "unchanged", which QA's scratch files (.bak, temp configs) defeat forever.
# `tag <N>` (below) lets any stage record its own issue number in a
# per-worktree file; `_wt_issue_of` is the single place that now resolves
# "which issue does this worktree belong to" for every verb, checking (in
# order) the developer path/branch pattern, then the tag file.

# Emit "path" for EVERY worktree in the repo (main and linked alike) --
# generalizes _issue_worktrees/_harness_worktrees's pattern-scoped listings
# for callers (remove/sweep/status) that must consider every worktree, not
# just the two legacy patterns.
_wt_all_worktrees() {
  git worktree list --porcelain 2>/dev/null | awk '/^worktree /{print substr($0,10)}'
}

# Absolute path of the MAIN worktree, resolved from worktree $1 (default:
# cwd). Every worktree of a repo -- main or linked -- resolves the SAME
# `git rev-parse --git-common-dir`; git always creates the shared `.git` as
# a plain directory directly under the main worktree's own toplevel, so that
# common dir's parent directory IS the main worktree's path, from anywhere.
_wt_main_worktree_path_for() {
  local path="${1:-.}" common_dir common_abs
  common_dir="$(git -C "$path" rev-parse --git-common-dir 2>/dev/null)" || return 1
  case "$common_dir" in
    # -P (physical, symlinks resolved) so this matches `git rev-parse
    # --show-toplevel`'s own resolution -- git always resolves symlinks in
    # its output, and on macOS $TMPDIR (what test sandboxes live under) is
    # itself a symlink, so a plain `pwd` here would silently never equal
    # `--show-toplevel` for the very worktree it IS the main one of (#240
    # review: _wt_is_main_worktree fails to recognize the main worktree).
    /*) common_abs="$common_dir" ;;
    *) common_abs="$(cd "$path" && cd "$(dirname "$common_dir")" 2>/dev/null && pwd -P)/$(basename "$common_dir")" ;;
  esac
  [ -z "$common_abs" ] && return 1
  dirname "$common_abs"
}

# True when worktree $1 (default: cwd) IS the main worktree -- see
# _wt_main_worktree_path_for above for why this comparison is reliable from
# any worktree of the repo.
_wt_is_main_worktree() {
  local path="${1:-.}" toplevel main_path
  toplevel="$(git -C "$path" rev-parse --show-toplevel 2>/dev/null)" || return 1
  main_path="$(_wt_main_worktree_path_for "$path")" || return 1
  [ "$toplevel" = "$main_path" ]
}

# Read a validated TALOS_ISSUE_NUMBER from <path>/.talos/env (the file `tag`
# and `create` write, #186/#240 format). PARSES the file line-by-line --
# never `source`s it, matching the format's own no-shell-quoting contract --
# and only accepts an all-digits value; anything else (missing file, missing
# key, non-numeric value) yields nothing.
_wt_tag_issue() {
  local path="$1" envfile="$1/.talos/env" line val
  [ -f "$envfile" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      TALOS_ISSUE_NUMBER=*)
        val="${line#TALOS_ISSUE_NUMBER=}"
        case "$val" in
          ''|*[!0-9]*) ;;
          *) printf '%s' "$val"; return 0 ;;
        esac
        ;;
    esac
  done < "$envfile"
}

# _wt_stage_writer <checkout> (#1692): why a stage may still be writing there, or
# nothing. A check that cannot be made is a writer.
_wt_stage_writer() (
  # shellcheck disable=SC1091
  [ -f "$SCRIPT_DIR/pipeline-lanes.sh" ] && . "$SCRIPT_DIR/pipeline-lanes.sh" && _talos_stage_writer "$1" \
    || echo "claimed: pipeline-lanes.sh is missing; reinstall Talos"
)

# Resolve the issue number worktree $1 belongs to, or print nothing when it
# can't be identified. Checked in order: (1) the worktree directory's own
# basename contains "issue-<N>" (what `create` and QA's convention both
# produce), (2) the checked-out branch matches
# <prefix>/issue-<N>-..., (3) the #186/#240 tag file.
_wt_issue_of() {
  local path="$1" base branch id
  base="${path##*/}"
  if [[ "$base" =~ issue-([0-9]+) ]]; then
    printf '%s' "${BASH_REMATCH[1]}"
    return 0
  fi
  branch="$(git -C "$path" symbolic-ref -q --short HEAD 2>/dev/null)"
  if [[ "$branch" =~ ^($TALOS_BRANCH_PREFIX_ALT)/issue-([0-9]+)- ]]; then
    printf '%s' "${BASH_REMATCH[2]}"
    return 0
  fi
  id="$(_wt_tag_issue "$path")"
  [ -n "$id" ] && printf '%s' "$id"
}

# Count non-active worktrees (issue-pattern + harness, excluding lane homes
# and the current checkout) — mirrors what `sweep` would consider removing.
# Takes the already-fetched `_issue_worktrees`/`_harness_worktrees` output as
# $1/$2 rather than calling them again itself: `list` is the only caller, and
# it already fetched both once to print them, so re-running `git worktree
# list --porcelain` (and re-parsing it) a second time per category here would
# be pure overhead.
_stale_worktree_count() {
  local issue_listing="$1" harness_listing="$2"
  local count=0 wt_path
  while IFS=$'\t' read -r wt_path _wt_branch _wt_id; do
    [ -z "$wt_path" ] && continue
    _is_lane_home "$wt_path" && continue
    _is_self "$wt_path" && continue
    count=$((count + 1))
  done <<<"$issue_listing"
  while IFS=$'\t' read -r wt_path _wt_branch; do
    [ -z "$wt_path" ] && continue
    _is_lane_home "$wt_path" && continue
    _is_self "$wt_path" && continue
    count=$((count + 1))
  done <<<"$harness_listing"
  printf '%d' "$count"
}

# _wt_prune_legacy_root -- reclaim the old .claude/worktrees root once every
# worktree under it is gone. rmdir refuses a non-empty directory, so a legacy
# root that still holds work is never touched (#1349).
_wt_prune_legacy_root() {
  local main
  main="$(_wt_main_worktree_path_for '.')" || return 0
  [ -d "$main/.claude/worktrees" ] || return 0
  rmdir "$main/.claude/worktrees" 2>/dev/null || true
}

# _wt_remove_body <issue-number> -- the actual work of `remove`, run under
# the repo-wide lock (#180) so a concurrent `remove`/`sweep` from another
# stage can't race `git worktree remove`/`git branch -D` against this one.
#
# #240: matches EVERY worktree whose issue (per _wt_issue_of) is <N> -- the
# developer worktree AND any harness (agent-*) worktree QA/reviewer/security/
# docs tagged to <N> -- not just the <prefix>/issue-<N>-... pattern.
_wt_remove_body() {
  n="${1:-}"
  removed=0
  while IFS= read -r wt_path; do
    [ -z "$wt_path" ] && continue
    _wt_is_main_worktree "$wt_path" && continue
    wt_id="$(_wt_issue_of "$wt_path")"
    [ "$wt_id" = "$n" ] || continue
    wt_branch="$(git -C "$wt_path" symbolic-ref -q --short HEAD 2>/dev/null)"
    if _is_lane_home "$wt_path"; then
      echo "pipeline-worktree: refusing to remove lane home $wt_path (.talos-lane-home present)"
      continue
    fi
    if _is_self "$wt_path"; then
      echo "pipeline-worktree: refusing to remove the current checkout ($wt_path) — inline mode implements in place; branch $wt_branch left alone"
      continue
    fi
    if [ -d "$wt_path" ]; then
      reason="$(_wt_stage_writer "$wt_path")"
      [ -n "$reason" ] || reason="$(_preserve_reason "$wt_path" "$wt_branch")"
      if [ -n "$reason" ]; then
        echo "pipeline-worktree: preserving worktree for issue #$wt_id ($wt_path, $wt_branch) — reason: $reason"
        continue
      fi
    fi
    git worktree remove --force "$wt_path" 2>/dev/null || true
    # Branch is merged (PR completed) — force-delete; squash merges are not
    # ancestors, so `-d` would refuse.
    [ -n "$wt_branch" ] && git branch -D "$wt_branch" 2>/dev/null
    removed=$((removed + 1))
    echo "pipeline-worktree: removed worktree for issue #$n ($wt_path, $wt_branch)"
  done < <(_wt_all_worktrees)
  git worktree prune 2>/dev/null || true
  _wt_prune_legacy_root
  [ "$removed" -eq 0 ] && echo "pipeline-worktree: no worktree for issue #$n (already clean)"
  # #419: the handoff goes with the worktree it described (a preserved
  # worktree keeps it).
  if [ "$removed" -gt 0 ]; then
    hf_dir="$(_wt_handoff_dir)" && [ -n "$hf_dir" ] \
      && rm -f "$hf_dir/$n.json" "$hf_dir/$n.baseline" "$hf_dir/$n.dirty" \
      || echo "pipeline-worktree: could not resolve the handoff directory; handoff for #$n left in place"
  fi
  # #1687: only `restore` removes saved work, and only what it put back. What no
  # stage came back for moves to a name nothing deletes (_wt_wip_keep).
  local kept
  while read -r wt_ref wt_sha; do
    [ -n "$wt_ref" ] || continue
    if kept="$(_wt_wip_keep "$n" "$wt_ref" "$wt_sha")" && git update-ref -d "$wt_ref" "$wt_sha"; then
      echo "talos:saved-work state=kept why=unrestored ref=$kept commit=$wt_sha restore=git checkout -b talos-kept-$n-${kept##*/} $kept"
    else
      echo "talos:saved-work state=kept why=unrestored ref=$wt_ref commit=$wt_sha restore=git checkout -b talos-kept-$n-${wt_sha:0:8} $wt_ref"
    fi
  done < <(git for-each-ref --format='%(refname) %(objectname)' "refs/talos/wip/$n/")
  exit 0
}

# _wt_sweep_body <keep-id>... -- the actual work of `sweep`, run under the
# repo-wide lock (#180) for the same reason as _wt_remove_body.
_wt_sweep_body() {
  keep=" $* "   # space-delimited so we can match " <id> " exactly
  # Multi-lane interlock: sweep is repo-wide, but per-issue worktrees belong to
  # ONE lane (their issue id is only in that lane's queue). With several lanes
  # sharing this repo, a sweep run from lane A deletes lane B's in-flight
  # developer worktree. Lane homes are protected by .talos-lane-home; the
  # disposable per-issue worktrees deliberately are not — they must stay
  # removable by their OWN lane. So when more than one lane home exists, do
  # nothing unless the operator explicitly opts in.
  _lane_home_count=0
  while IFS= read -r _p; do
    [ -f "$_p/.talos-lane-home" ] && _lane_home_count=$((_lane_home_count + 1))
  done < <(git worktree list --porcelain 2>/dev/null | awk '/^worktree /{print substr($0,10)}')
  if [ "$_lane_home_count" -gt 1 ] && [ -z "${TALOS_SWEEP_ALL_LANES:-}" ]; then
    echo "pipeline-worktree: $_lane_home_count lanes share this repo — skipping sweep (it is repo-wide and would delete another lane's in-flight worktree)."
    echo "pipeline-worktree: per-issue 'remove <N>' is unaffected. To override: TALOS_SWEEP_ALL_LANES=1 pipeline-worktree.sh sweep ..."
    git worktree prune 2>/dev/null || true
    exit 0
  fi
  # #240: the ONLY thing that preserves a worktree here is being identified
  # (_wt_issue_of: developer pattern, then tag file) with an id in the keep
  # list -- i.e. an issue the orchestrator says is still open (still in the
  # run's queue, or the id of an issue with an open PR, per SKILL.md Step 5).
  # Dirty working trees and unpushed commits no longer preserve a worktree on
  # their own: real work lives on a pushed PR branch, and this is a repo-wide
  # sweep, not a per-issue `remove` -- scratch left behind by a QA/reviewer/
  # security/docs harness worktree (agent-*, never tagged, or tagged to an
  # issue whose PR already closed) is garbage, not work in progress.
  # `remove <N>` (above) is unaffected and still honors _preserve_reason for
  # the one issue it targets.
  local removed=0 kept=0 freed_kb=0 wt_id wt_kb is_open wt_writer
  while IFS= read -r wt_path; do
    [ -z "$wt_path" ] && continue
    _wt_is_main_worktree "$wt_path" && continue
    if _is_lane_home "$wt_path"; then
      echo "pipeline-worktree: refusing to sweep lane home $wt_path (.talos-lane-home present)"
      continue
    fi
    if _is_self "$wt_path"; then
      echo "pipeline-worktree: refusing to sweep the current checkout ($wt_path)"
      continue
    fi
    if [ ! -d "$wt_path" ]; then
      git worktree remove --force "$wt_path" 2>/dev/null || true
      echo "pipeline-worktree: reclaimed prunable worktree ($wt_path)"
      removed=$((removed + 1))
      continue
    fi
    wt_id="$(_wt_issue_of "$wt_path")"
    is_open=false
    if [ -n "$wt_id" ]; then
      case "$keep" in *" $wt_id "*) is_open=true ;; esac
    fi
    if [ "$is_open" = true ]; then
      echo "pipeline-worktree: keeping worktree for issue #$wt_id ($wt_path) — open"
      kept=$((kept + 1))
      continue
    fi
    wt_writer="$(_wt_stage_writer "$wt_path")"
    if [ -n "$wt_writer" ]; then
      echo "pipeline-worktree: keeping worktree $wt_path — $wt_writer"
      kept=$((kept + 1))
      continue
    fi
    wt_kb="$(_wt_dir_size_kb "$wt_path")"
    git worktree remove --force "$wt_path" 2>/dev/null || true
    freed_kb=$((freed_kb + wt_kb))
    removed=$((removed + 1))
    if [ -n "$wt_id" ]; then
      echo "pipeline-worktree: swept worktree for issue #$wt_id ($wt_path)"
    else
      echo "pipeline-worktree: swept unidentified worktree ($wt_path)"
    fi
  done < <(_wt_all_worktrees)

  _wt_sweep_branches "$keep"

  git worktree prune 2>/dev/null || true
  _wt_prune_legacy_root
  local br_field=""
  [ "$_WT_BRANCHES_DELETED" -gt 0 ] && br_field=" branches=$_WT_BRANCHES_NAMES"
  echo "talos:worktree-sweep removed=$removed kept=$kept freed=$(_wt_format_kb "$freed_kb") branches_deleted=$_WT_BRANCHES_DELETED$br_field"
  exit 0
}

# Delete merged Talos pipeline branches (#677). A local branch goes only if ALL
# hold: its name is `<prefix>/issue-<N>-...`; it is not main/master/the
# configured base and heads no open PR (`pipeline-vcs.sh list-prs` queried once
# via _wt_open_pr_heads); and it is merged -- its tip is an ancestor of some
# refs/remotes/* ref, or `pipeline-vcs.sh find-pr <N> merged` returns a PR whose
# headRefName is the branch and whose head commit (headRefOid) equals the local
# tip (squash merges; later local commits or no head commit keep the branch).
# `git branch -D` follows those
# checks (a squash-merged tip is not an ancestor, so `-d` would refuse); a
# branch still checked out by a kept worktree is refused by git regardless.
# Every other branch is kept silently. Sets _WT_BRANCHES_DELETED (count) and
# _WT_BRANCHES_NAMES (comma-separated) for the summary line.
#
# Fails SAFE: if the open-PR lookup fails, branch cleanup is skipped entirely;
# if the merged-PR lookup fails, that branch is kept.
_WT_BRANCHES_DELETED=0
_WT_BRANCHES_NAMES=""
_wt_sweep_branches() {
  local base_branch open_heads rc=0 br n merged tip
  _WT_BRANCHES_DELETED=0
  _WT_BRANCHES_NAMES=""
  base_branch="$(_wt_configured_base_branch)"
  open_heads="$(_wt_open_pr_heads)" || rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "pipeline-worktree: sweep: could not list open PRs -- skipping stale local-branch cleanup"
    return 0
  fi
  open_heads=" $(printf '%s' "$open_heads" | tr '\n' ' ') "
  while IFS= read -r br; do
    [ -z "$br" ] && continue
    case "$br" in main|master) continue ;; esac
    [ -n "$base_branch" ] && [ "$br" = "$base_branch" ] && continue
    n="$(printf '%s' "$br" | sed -n -E "s#^($TALOS_BRANCH_PREFIX_ALT)/issue-([0-9]+)-.*#\\2#p")"
    [ -z "$n" ] && continue
    case "$open_heads" in *" $br "*) continue ;; esac
    if ! _wt_branch_on_remote "$br"; then
      merged="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" find-pr "$n" merged 2>/dev/null)" || continue
      tip="$(git rev-parse --verify --quiet "refs/heads/$br")" || continue
      printf '%s\n' "$merged" | BR="$br" TIP="$tip" python3 -I -c '
import json, os, sys
for line in sys.stdin:
    try:
        pr = json.loads(line)
        if pr.get("headRefName") == os.environ["BR"] and pr.get("headRefOid") == os.environ["TIP"]:
            sys.exit(0)
    except Exception:
        pass
sys.exit(1)' || continue
    fi
    if git branch -D "$br" >/dev/null 2>&1; then
      echo "pipeline-worktree: deleted stale local branch $br"
      _WT_BRANCHES_DELETED=$((_WT_BRANCHES_DELETED + 1))
      _WT_BRANCHES_NAMES="$_WT_BRANCHES_NAMES${_WT_BRANCHES_NAMES:+,}$br"
    fi
  done < <(git for-each-ref --format='%(refname:short)' refs/heads/)
}

# True when branch $1's tip is an ancestor of some refs/remotes/* ref.
_wt_branch_on_remote() {
  local tip ref
  tip="$(git rev-parse --verify --quiet "refs/heads/$1")" || return 1
  while IFS= read -r ref; do
    git merge-base --is-ancestor "$tip" "$ref" 2>/dev/null && return 0
  done < <(git for-each-ref --format='%(refname)' refs/remotes/)
  return 1
}

# The repo's `base_branch` config, falling back to the resolved default
# branch (stripped of its "origin/" prefix) when unconfigured.
_wt_configured_base_branch() {
  local b
  b="$(cfg base_branch 2>/dev/null)"
  if [ -z "$b" ]; then
    b="$(_default_branch_ref 2>/dev/null)"
    b="${b#origin/}"
  fi
  printf '%s' "$b"
}

# Print one headRefName per line for every currently open PR (queried once
# via `pipeline-vcs.sh list-prs`), or return non-zero if that call fails --
# callers must treat a non-zero return as "unknown", never as "no open PRs".
_wt_open_pr_heads() {
  local raw
  raw="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" list-prs 2>/dev/null)" || return 1
  [ -z "$raw" ] && return 0
  printf '%s' "$raw" | python3 -I -c '
import json, sys
try:
    items = json.load(sys.stdin)
except Exception:
    items = []
for i in items:
    ref = (i or {}).get("headRefName")
    if ref:
        print(ref)
' 2>/dev/null
}

# KB used on disk by path $1 (0 if it does not exist or du is unavailable) --
# used to compute sweep's "freed=" summary. `du -sk` is available on both
# GNU and BSD du, unlike `du -sh`'s unit-suffixed, unsummable output.
_wt_dir_size_kb() {
  local kb
  kb="$(du -sk "$1" 2>/dev/null | awk '{print $1}')"
  printf '%d' "${kb:-0}"
}

# Human-readable size for a KB count (e.g. "512K", "3.4M", "1.2G").
_wt_format_kb() {
  python3 -I -c "
kb = $1
units = ['K', 'M', 'G', 'T']
f = float(kb)
i = 0
while f >= 1024 and i < len(units) - 1:
    f /= 1024
    i += 1
print(f'{int(f)}{units[i]}' if f == int(f) else f'{f:.1f}{units[i]}')
"
}

# _wt_tag_body <issue-number> -- the actual work of `tag` (#240), run under
# the same lock as remove/sweep/create for consistency (it only touches this
# worktree's own .talos/env, so it can't race their git-common-dir mutations,
# but a mutating verb should not be the one exception to #180's lock rule).
#
# Refuses to run in the MAIN worktree: tagging it would make the
# orchestrator's own checkout indistinguishable from a disposable issue
# worktree to `remove`/`sweep`, which would then delete it out from under
# the running session.
_wt_tag_body() {
  local n="${1:-}" toplevel
  case "$n" in
    ''|*[!0-9]*)
      echo "usage: pipeline-worktree.sh tag <issue-number>" >&2
      exit 2
      ;;
  esac
  if _wt_is_main_worktree "."; then
    echo "pipeline-worktree: tag: refusing to tag the main worktree -- this would make the orchestrator's own checkout look like a disposable issue worktree to remove/sweep" >&2
    exit 1
  fi
  toplevel="$(git rev-parse --show-toplevel 2>/dev/null)" || {
    echo "pipeline-worktree: tag: not inside a git worktree" >&2
    exit 1
  }
  # #517: .talos/env is deliberately in-tree (the #186 race rationale at
  # :687) -- self-ignore it via info/exclude BEFORE the first write, never
  # via a tracked .gitignore commit.
  _talos_ignore_in_tree "$toplevel"
  mkdir -p "$toplevel/.talos"
  # Same plain KEY=value format as `create` writes (#186) -- parsed by the
  # reader, never `source`d. Overwriting on every call is what makes this
  # idempotent.
  {
    printf 'TALOS_ISSUE_NUMBER=%s\n' "$n"
    printf 'TALOS_WORKTREE_PATH=%s\n' "$toplevel"
  } > "$toplevel/.talos/env"
  echo "pipeline-worktree: tagged $toplevel for issue #$n"
  exit 0
}

# _wt_status_body -- counts of worktrees/dirty-worktrees/local-branches, plus
# the total on-disk size of the main worktree's .talos/worktrees directory and
# any legacy .claude/worktrees left to reclaim.
# Read-only; does not need the #180 lock.
_wt_status_body() {
  local total=0 dirty=0 branches main_path size_kb=0
  while IFS= read -r wt_path; do
    [ -z "$wt_path" ] && continue
    _wt_is_main_worktree "$wt_path" && continue
    total=$((total + 1))
    if [ -d "$wt_path" ] && [ -n "$(git -C "$wt_path" status --porcelain 2>/dev/null)" ]; then
      dirty=$((dirty + 1))
    fi
  done < <(_wt_all_worktrees)
  branches="$(git for-each-ref --format='%(refname)' refs/heads/ 2>/dev/null | wc -l | tr -d ' ')"
  main_path="$(_wt_main_worktree_path_for '.')"
  if [ -n "$main_path" ] && [ -d "$main_path/.talos/worktrees" ]; then
    size_kb="$((size_kb + $(_wt_dir_size_kb "$main_path/.talos/worktrees")))"
  fi
  # Legacy root: still sized until its last worktree is reclaimed (#1349).
  if [ -n "$main_path" ] && [ -d "$main_path/.claude/worktrees" ]; then
    size_kb="$((size_kb + $(_wt_dir_size_kb "$main_path/.claude/worktrees")))"
  fi
  echo "pipeline-worktree: status worktrees=$total dirty=$dirty branches=$branches size=$(_wt_format_kb "$size_kb")"
  exit 0
}

# _wt_create_body <issue-number> <branch> -- create a worktree for issue
# <n> off the repo's default branch, on a new local <branch>, and write its
# per-worktree .talos/env (#186). Run under the worktree lock (dispatched via
# with_lock below) since `git worktree add` mutates the same shared
# git-common-dir metadata that `remove`/`sweep` race on (#180).
_wt_create_body() {
  local n="$1" branch="$2" base slug wt_path
  base="$(_default_branch_ref)" || {
    echo "pipeline-worktree: create: could not resolve a default branch (no origin/HEAD, no local main/master)" >&2
    exit 1
  }
  slug="$(printf '%s' "$branch" | tr '/' '-')"
  wt_path="$PWD/.talos/worktrees/$slug"
  if [ -e "$wt_path" ]; then
    echo "pipeline-worktree: create: $wt_path already exists" >&2
    exit 1
  fi
  git fetch origin "${base#origin/}" -q 2>/dev/null || true
  if ! git worktree add -q -b "$branch" "$wt_path" "$base"; then
    echo "pipeline-worktree: create: git worktree add failed for branch $branch off $base" >&2
    exit 1
  fi
  # #517: the per-worktree .talos/env is deliberately in-tree -- self-ignore
  # .talos/ via info/exclude BEFORE the first write, never via a tracked
  # .gitignore commit, so a stage's git add -A can never commit it.
  _talos_ignore_in_tree "$wt_path"
  mkdir -p "$wt_path/.talos"
  # Plain KEY=value lines, raw value, no shell quoting. This file is PARSED
  # by pipeline-verify.sh's reader, never `source`d, so it is safe even when
  # $wt_path contains spaces or shell metacharacters -- see the format note
  # in that script's header comment. Keep both scripts' notion of this
  # format in sync if it ever changes.
  {
    printf 'TALOS_ISSUE_NUMBER=%s\n' "$n"
    printf 'TALOS_WORKTREE_PATH=%s\n' "$wt_path"
  } > "$wt_path/.talos/env"
  printf '%s\n' "$wt_path"
  exit 0
}

# _wt_pr_worktree_body <issue> <pr> -- the work of `pr-worktree` (#640).
_wt_pr_worktree_no() { echo "pipeline-worktree: pr-worktree: $*" >&2; exit 1; }
_wt_pr_worktree_body() {
  local n="$1" pr="$2" ref main wt slug line cur="" writer
  ref="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head-ref "$pr" 2>/dev/null)" || ref=""
  ref="$(printf '%s' "$ref" | head -n 1)"
  [ -n "$ref" ] || _wt_pr_worktree_no "could not read the head branch of PR #$pr"
  git check-ref-format --branch "$ref" >/dev/null 2>&1 \
    || _wt_pr_worktree_no "the head branch of PR #$pr is not a valid branch name"
  # A worktree that already holds the branch is the one to use (porcelain:
  # `worktree <path>` opens each record, `branch refs/heads/<b>` names it).
  while IFS= read -r line; do
    case "$line" in
      "worktree "*) cur="${line#worktree }" ;;
      "branch refs/heads/$ref")
        [ -d "$cur" ] || continue
        writer="$(_wt_stage_writer "$cur")"
        [ -z "$writer" ] || _wt_pr_worktree_no "$cur holds $ref and is in use ($writer)"
        printf '%s\n' "$cur"; exit 0 ;;
    esac
  done <<EOF_WT
$(git worktree list --porcelain 2>/dev/null)
EOF_WT
  main="$(git worktree list --porcelain 2>/dev/null | sed -n '1s/^worktree //p')"
  [ -n "$main" ] && [ -d "$main" ] || _wt_pr_worktree_no "not inside a git repository"
  slug="$(printf '%s' "$ref" | tr '/' '-')"
  wt="$main/.talos/worktrees/$slug"
  [ ! -e "$wt" ] || _wt_pr_worktree_no "$wt exists and does not hold $ref"
  GIT_TERMINAL_PROMPT=0 git fetch -q origin "+refs/heads/$ref:refs/remotes/origin/$ref" 2>/dev/null \
    || _wt_pr_worktree_no "could not fetch $ref from origin"
  if git show-ref --verify -q "refs/heads/$ref"; then
    git worktree add -q "$wt" "$ref" 2>/dev/null || _wt_pr_worktree_no "git worktree add failed for $ref"
    if ! git -C "$wt" merge -q --ff-only "refs/remotes/origin/$ref" >/dev/null 2>&1; then
      git worktree remove --force "$wt" 2>/dev/null
      _wt_pr_worktree_no "the local $ref has diverged from origin's; nothing created"
    fi
  else
    git worktree add -q --track -b "$ref" "$wt" "refs/remotes/origin/$ref" 2>/dev/null \
      || _wt_pr_worktree_no "git worktree add failed for $ref"
  fi
  # The main checkout stays clean: .talos/worktrees/ is ignored there, by the
  # repository's own rules or by one info/exclude line (never a tracked file).
  if ! git -C "$main" check-ignore -q "$wt" 2>/dev/null; then
    _talos_ignore_in_tree "$main" '/.talos/worktrees/'
  fi
  _talos_ignore_in_tree "$wt"
  mkdir -p "$wt/.talos"
  {
    printf 'TALOS_ISSUE_NUMBER=%s\n' "$n"
    printf 'TALOS_WORKTREE_PATH=%s\n' "$wt"
  } > "$wt/.talos/env"
  printf '%s\n' "$wt"
  exit 0
}

# _wt_free_pr_branch_body <issue> <pr> [--leased] -- the work of `free-pr-branch`
# (#1220): a PR branch checked out in another worktree is freed for a developer
# fix round in the current checkout, or named as held. One stdout line.
_wt_free_pr_branch_no() { echo "pipeline-worktree: free-pr-branch: $*" >&2; exit 1; }
_wt_free_pr_branch_held() { printf 'talos:pr-branch state=held why=%s path=%s\n' "$1" "$2"; exit 3; }
_wt_free_pr_branch_body() {
  local pr="$2" leased="$3" ref top line cur="" first="" main="" holder="" status_out sd key pid _rest ahead all="" wtp
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || _wt_free_pr_branch_no "not inside a git repository"
  ref="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head-ref "$pr" 2>/dev/null)" || ref=""
  ref="$(printf '%s' "$ref" | head -n 1)"
  [ -n "$ref" ] || _wt_free_pr_branch_no "could not read the head branch of PR #$pr"
  git check-ref-format --branch "$ref" >/dev/null 2>&1 \
    || _wt_free_pr_branch_no "the head branch of PR #$pr is not a valid branch name"
  # The holder: the worktree record whose `branch` line names the branch (the
  # first record is the main worktree). The current checkout holding it is free.
  while IFS= read -r line; do
    case "$line" in
      "worktree "*) cur="${line#worktree }"; [ -n "$first" ] || first="$cur"
        all="$all$cur
" ;;
      "branch refs/heads/$ref")
        [ "$cur" != "$top" ] || { echo "talos:pr-branch state=free"; exit 0; }
        [ -n "$holder" ] || { holder="$cur"; [ "$cur" != "$first" ] || main=1; } ;;
    esac
  done <<EOF_WT
$(git worktree list --porcelain 2>/dev/null)
EOF_WT
  [ -n "$holder" ] || { echo "talos:pr-branch state=free"; exit 0; }
  [ -z "$main" ] || _wt_free_pr_branch_held main-worktree "$holder"
  if [ ! -d "$holder" ]; then
    # Its directory is gone: nothing to preserve, the record is pruned.
    git worktree prune 2>/dev/null
    git worktree list --porcelain 2>/dev/null | grep -qxF "worktree $holder" \
      && _wt_free_pr_branch_held remove-failed "$holder"
    printf 'talos:pr-branch state=freed path=%s\n' "$holder"
    exit 0
  fi
  _is_lane_home "$holder" && _wt_free_pr_branch_held lane-home "$holder"
  [ "$leased" != 1 ] || _wt_free_pr_branch_held leased "$holder"
  # The checkout of a live `talos.sh run` (talos.sh _talos_run_pidfile, #1134):
  # runs/<first 12 hex of sha1(top-level path)>.pid naming a live pid.
  if sd="$(_talos_state_dir 2>/dev/null)"; then
    key="$(git -C "$holder" rev-parse --show-toplevel 2>/dev/null || printf '%s' "$holder")"
    key="$(printf '%s' "$key" | python3 -I -c 'import hashlib,sys; print(hashlib.sha1(sys.stdin.buffer.read()).hexdigest()[:12])')"
    pid=""
    [ -z "$key" ] || read -r pid _rest 2>/dev/null < "$sd/runs/$key.pid" || :
    case "$pid" in ''|*[!0-9]*) : ;; *) ! kill -0 "$pid" 2>/dev/null || _wt_free_pr_branch_held leased "$holder" ;; esac
  fi
  [ -z "$(_wt_stage_writer "$holder")" ] || _wt_free_pr_branch_held leased "$holder"
  # Nested: another worktree record under the holder. `git status` cannot see
  # it (Talos's own worktree-root exclude hides it), and removing the
  # holder would delete it with whatever uncommitted work it holds.
  while IFS= read -r wtp; do
    case "$wtp" in "$holder"/*) _wt_free_pr_branch_held nested "$holder" ;; esac
  done <<EOF_ALL
$all
EOF_ALL
  status_out="$(git -C "$holder" status --porcelain 2>/dev/null)" || _wt_free_pr_branch_held status-failed "$holder"
  [ -z "$status_out" ] || _wt_free_pr_branch_held dirty "$holder"
  # Unpushed: a commit origin's branch lacks, after a fetch. A failed fetch or
  # no such origin branch proves nothing pushed, so it counts as unpushed.
  GIT_TERMINAL_PROMPT=0 git fetch -q origin "+refs/heads/$ref:refs/remotes/origin/$ref" 2>/dev/null \
    || _wt_free_pr_branch_held unpushed "$holder"
  ahead="$(git rev-list --count "refs/remotes/origin/$ref..refs/heads/$ref" 2>/dev/null)" || ahead=""
  [ "$ahead" = 0 ] || _wt_free_pr_branch_held unpushed "$holder"
  git worktree remove --force "$holder" 2>/dev/null || _wt_free_pr_branch_held remove-failed "$holder"
  git branch -q -D "$ref" 2>/dev/null || :
  git worktree prune 2>/dev/null
  printf 'talos:pr-branch state=freed path=%s\n' "$holder"
  exit 0
}

# ── #419: checkpoint / handoff ───────────────────────────────────────────────
# The handoff directory: <git common dir>/talos/handoff, from any directory
# of the repo (#517: it used to be <repo-root>/.talos/handoff, which IS
# inside the tree in a normal clone -- the dogfood finding #4 bug). Outside
# every git tree and shared by all worktrees; `sweep` deletes worktrees,
# never this.
_wt_handoff_dir() {
  local state
  state="$(_talos_state_dir)" || return 1
  printf '%s/handoff' "$state"
}

# The one validator for a handoff, used on write AND on read. Never echoes a
# rejected value (it may be a secret), only the field name. Args: <mode>
# <issue> <dir> [<branch> <head> <runner> <model>]; `write` reads the optional
# JSON object from stdin.
_WT_HF_PY='
import datetime, json, os, re, stat, subprocess, sys

mode, issue, hdir = sys.argv[1], int(sys.argv[2]), sys.argv[3]
MAXB = 8192
CONTENT = ("stage", "criteria_done", "criteria_remaining", "last_verify", "decisions", "next_step")
FILEKEYS = ("v", "issue", "branch", "head") + CONTENT + ("runner", "model", "ts")
REQUIRED = ("v", "issue", "branch", "head", "stage", "criteria_done", "criteria_remaining", "decisions", "next_step", "ts")
CRED = [re.compile(p) for p in (
    r"gh[pousr]_", r"github_pat_", r"glpat-", r"(?<![A-Za-z0-9])sk-", r"xox[abposr]-",
    r"AKIA[0-9A-Z]{16}", r"-----BEGIN", r"eyJ[\w-]+\.[\w-]+\.[\w-]+",
    r"://[^/\s:@]*:[^/\s@]*@",
    r"hooks\.slack\.com/services/", r"/api/(v\d+/)?webhooks/", r"office(365)?\.com/webhook", r"nsec1")]
CRED += [re.compile(p, re.I) for p in (r"bearer ", r"(token|secret|password|api[_-]?key)\s*[=:]")]
ENVVALS = [v for k, v in os.environ.items() if len(v) >= 8 and re.search("TOKEN|KEY|SECRET|PASSWORD", k, re.I)]
# A 32+ character run is a credential only when one of its -/_ segments is 20+
# characters mixing letters and digits: a random token, even behind a prefix,
# while branch slugs and snake/kebab-case names pass (#538).
LONG_RUN = re.compile(r"[A-Za-z0-9_-]{32,}")
RANDOM_SEG = re.compile(r"(?=[A-Za-z0-9]*[A-Za-z])(?=[A-Za-z0-9]*[0-9])[A-Za-z0-9]{20,}")


def random_run(v):
    return any(RANDOM_SEG.fullmatch(seg) for run in LONG_RUN.findall(v) for seg in re.split(r"[-_]", run))


class Bad(Exception):
    pass


def text(name, v, maxlen, charset=None, scan=True):
    if not isinstance(v, str) or len(v) > maxlen or (charset and not v):
        raise Bad(name)
    if re.search(r"[\x00-\x1f\x7f]", v) or (charset and not re.fullmatch(charset, v)):
        raise Bad(name)
    if scan and (any(c.search(v) for c in CRED) or random_run(v) or any(e in v for e in ENVVALS)):
        raise Bad(name + " (looks like a credential)")


def ints(name, v):
    if not isinstance(v, list) or len(v) > 100 or not all(type(i) is int and 0 < i < 10000 for i in v):
        raise Bad(name)


def content(c):
    text("stage", c["stage"], 40, r"[a-z0-9 :_-]+")
    ints("criteria_done", c["criteria_done"])
    ints("criteria_remaining", c["criteria_remaining"])
    lv = c.get("last_verify")
    if lv is not None:
        if not isinstance(lv, dict) or set(lv) - {"cmd", "rc", "failing"} or not {"cmd", "rc"} <= set(lv):
            raise Bad("last_verify")
        text("last_verify.cmd", lv["cmd"], 200)
        if type(lv["rc"]) is not int:
            raise Bad("last_verify.rc")
        f = lv.setdefault("failing", [])
        if not isinstance(f, list) or len(f) > 20:
            raise Bad("last_verify.failing")
        for x in f:
            text("last_verify.failing", x, 120, r"[A-Za-z0-9_./:\[\]-]+")
    d = c["decisions"]
    if not isinstance(d, list) or len(d) > 8:
        raise Bad("decisions")
    for x in d:
        text("decisions", x, 200)
    text("next_step", c["next_step"], 200)


def whole(d):
    if not isinstance(d, dict) or set(d) - set(FILEKEYS) or any(k not in d for k in REQUIRED):
        raise Bad("keys")
    if type(d["v"]) is not int or d["v"] != 1 or type(d["issue"]) is not int or d["issue"] != issue:
        raise Bad("v/issue")
    text("branch", d["branch"], 200, r"(%s)/issue-%d-[A-Za-z0-9._/-]*" % (os.environ["TALOS_BRANCH_PREFIX_ALT"], issue), False)
    text("head", d["head"], 64, r"[0-9a-f]{40}|[0-9a-f]{64}", False)
    text("ts", d["ts"], 20, r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", False)
    for k in ("runner", "model"):
        if k in d:
            text(k, d[k], 80, r"[A-Za-z0-9._:/@+-]+")
    content(d)
    if len(json.dumps(d, separators=(",", ":"))) + 1 > MAXB:
        raise Bad("size")


def load(path):
    st = os.lstat(path)
    if not stat.S_ISREG(st.st_mode) or st.st_size > MAXB:
        raise Bad("file")
    fd = os.open(path, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0))
    with os.fdopen(fd, "rb") as fh:
        d = json.loads(fh.read(MAXB + 1).decode("utf-8"))
    whole(d)
    return d


target = os.path.join(hdir, "%d.json" % issue)
if mode == "read":
    try:
        d = load(target)
    except FileNotFoundError:
        sys.exit("pipeline-worktree: handoff: no handoff for #%d" % issue)
    except (Bad, ValueError, OSError) as e:
        sys.exit("pipeline-worktree: handoff: invalid handoff for #%d (%s)" % (issue, e))

    def git(*a):
        return subprocess.run(("git",) + a, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode

    ref = next((r for r in ("refs/heads/" + d["branch"], "refs/remotes/origin/" + d["branch"])
                if git("rev-parse", "--verify", "--quiet", r + "^{commit}") == 0), None)
    if ref is None or git("merge-base", "--is-ancestor", d["head"], ref) != 0:
        sys.exit("pipeline-worktree: handoff: stale handoff for #%d (branch gone or head not on it)" % issue)
    print(json.dumps(d, separators=(",", ":")))
    sys.exit(0)

# mode == write
branch, head, runner, model = sys.argv[4:8]
tmp = None
try:
    raw = sys.stdin.read()
    new = {}
    if raw.strip():
        if len(raw) > MAXB:
            raise Bad("input too large")
        new = json.loads(raw)
        if not isinstance(new, dict) or set(new) - set(CONTENT):
            raise Bad("input keys")
    try:
        prev = load(target)
        if prev["branch"] != branch:
            prev = {}
    except (OSError, ValueError, Bad):
        prev = {}
    doc = {"v": 1, "issue": issue, "branch": branch, "head": head, "stage": "checkpoint",
           "criteria_done": [], "criteria_remaining": [], "decisions": [], "next_step": ""}
    for k in CONTENT:
        if k in prev:
            doc[k] = prev[k]
    doc.update(new)
    for k, v in (("runner", runner or os.environ.get("TALOS_RUNNER", "")), ("model", model or os.environ.get("TALOS_MODEL", ""))):
        if v:
            doc[k] = v
    doc["ts"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    whole(doc)
    if any(os.path.islink(p) for p in (os.path.dirname(hdir), hdir, target)):
        raise Bad("symlink")
    os.umask(0o077)
    os.makedirs(hdir, mode=0o700, exist_ok=True)
    os.chmod(hdir, 0o700)
    tmp = os.path.join(hdir, ".%d.%d.tmp" % (issue, os.getpid()))
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as fh:
        fh.write(json.dumps(doc, separators=(",", ":")) + "\n")
    os.replace(tmp, target)
    tmp = None
except (Bad, ValueError, OSError) as e:
    sys.stderr.write("pipeline-worktree: checkpoint: handoff rejected (advisory), previous kept: %s; the commit and push stand\n" % e)
    sys.exit(4)
finally:
    if tmp:
        try:
            os.unlink(tmp)
        except OSError:
            pass
'

# stdin as text, only when something is actually piped in: a terminal, or a
# pipe that stays silent for 2 s, counts as "no handoff fields" (a caller that
# inherits an idle stdin, like the failover path, must not hang). Capped.
_wt_read_stdin() {
  python3 -I -c '
import os, select, sys
try:
    if not os.isatty(0) and select.select([0], [], [], 2.0)[0]:
        sys.stdout.buffer.write(sys.stdin.buffer.read(16385))
except (OSError, ValueError):
    pass
'
}

# Unstage every staged path under .talos/ or .claude/worktrees/ (Talos-internal,
# never work) and every one the PR gate would refuse, naming each on stderr. The
# rule is check-pr-files' own, merge.forbidden_files_allow included: the paths go
# to `pipeline-vcs.sh forbidden-files-judge` (#1681). A path that is exactly as
# origin/<base> has it, or as the commit of <base> being merged has it, is the
# base's and stays staged: unstaging it would make the merge revert it (#1681).
_wt_unstage_forbidden() {
  local p base f="$_CFG_CACHE_DIR/forbidden" rc=0
  local -a bases=()
  base="refs/remotes/origin/$(_wt_configured_base_branch)"
  if git rev-parse -q --verify "$base^{commit}" >/dev/null; then
    bases=("$base")
    while IFS= read -r p; do
      ! git merge-base --is-ancestor "$p" "$base" 2>/dev/null || bases+=("$p")
    done < <(cat "$(git rev-parse --git-path MERGE_HEAD)" 2>/dev/null)
  fi
  : > "$f.err"
  git diff --cached --name-only --no-renames -z > "$f.staged" \
    && _TALOS_SAVING="${_WT_VERB:-}" bash "$SCRIPT_DIR/pipeline-vcs.sh" forbidden-files-judge < "$f.staged" > "$f.judged" 2> "$f.err" \
    && python3 -I -c '
import subprocess, sys
staged, judged = ([p for p in open(f, "rb").read().split(b"\0") if p] for f in sys.argv[1:3])
if judged[:1] != [b"judged=%d" % len(staged)]:
    sys.exit(1)   # not the answer to this question
bad = set(judged[1:])
hits = [p for p in staged if p in bad or p.startswith((b".talos/", b".claude/worktrees/"))]
for base in sys.argv[3:] if hits else []:
    d = subprocess.run(["git", "diff", "--cached", "--name-only", "--no-renames", "-z", base], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE)
    if d.returncode == 0:
        hits = [p for p in hits if p in d.stdout.split(b"\0")]
sys.stdout.buffer.write(b"".join(p + b"\0" for p in hits))
' "$f.staged" "$f.judged" ${bases[@]+"${bases[@]}"} > "$f" || rc=1
  grep '^pipeline-vcs: ERROR: merge.forbidden_files_allow ' "$f.err" >&2 || :
  if [ "$rc" -ne 0 ]; then
    # Fail closed: nothing may be committed or pushed without the rule.
    # (read-tree, not reset: reset would also end a merge in progress.)
    git read-tree HEAD 2>/dev/null || true
    echo "pipeline-worktree: ${_WT_VERB:-checkpoint}: could not resolve the forbidden-files patterns -- nothing staged" >&2
    exit 1
  fi
  while IFS= read -r -d '' p; do
    GIT_LITERAL_PATHSPECS=1 git reset -q HEAD -- "$p" 2>/dev/null || GIT_LITERAL_PATHSPECS=1 git rm -q --cached -- "$p" 2>/dev/null
    echo "pipeline-worktree: ${_WT_VERB:-checkpoint}: not staging path: $p (forbidden-file pattern or Talos-internal)" >&2
  done < "$f"
}

# Lock-guarded handoff write; the commit and the push stay outside it (a push
# inside the repo-wide lock would starve create/remove/sweep for its 10 s wait).
_wt_hf_write() {
  printf '%s' "$_WT_CP_INPUT" | python3 -I -c "$_WT_HF_PY" write "$1" "$2" "$3" "$4" "$5" "$6"
}

# Stage the checkpoint's changes, from the top level: `git add -A`, except that
# the untracked files in this checkout's stage-start baseline (#1116,
# _talos_write_baseline) are left alone and named in one stderr line. No
# baseline, or one recorded for another checkout: plain `git add -A`. A baseline
# that cannot be read is not "no baseline": rc 1, nothing staged. Args:
# <baseline file> <top-level path>.
_wt_stage_changes() {
  python3 -I -c '
import os, subprocess, sys
baseline, top, verb = sys.argv[1:4]


def git(*args, **kw):
    return subprocess.run(("git",) + args, check=True, **kw)


try:
    records = None
    if os.path.lexists(baseline):
        fd = os.open(baseline, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0))
        with os.fdopen(fd, "rb") as fh:
            records = fh.read().split(b"\0")
        if len(records) < 2 or not records[0] or records[-1]:
            raise OSError("not a baseline")
except OSError:
    sys.exit("pipeline-worktree: %s: cannot read the stage-start baseline -- nothing staged" % verb)
try:
    if records is None or records[0] != os.fsencode(top):
        git("add", "-A")
        sys.exit(0)
    old = set(records[1:-1])
    out = git("ls-files", "--others", "--exclude-standard", "-z", stdout=subprocess.PIPE).stdout
    untracked = [p for p in out.split(b"\0") if p]
    new = [p for p in untracked if p not in old]
    left = [p for p in untracked if p in old]
    git("add", "-u")
    if new:
        git("--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul",
            input=b"".join(p + b"\0" for p in new))
except (OSError, subprocess.SubprocessError):
    sys.exit("pipeline-worktree: %s: git add failed" % verb)
if left:
    # File names are data: no control character reaches the terminal.
    names = ["".join(c if c.isprintable() else "?" for c in p.decode("utf-8", "replace")) for p in left[:3]]
    line = "pipeline-worktree: %s: left %d untracked file(s) that predate the stage: %s\n" % (verb, len(left), ", ".join(names))
    sys.stderr.buffer.write(line.encode("utf-8"))
' "$1" "$2" "${_WT_VERB:-checkpoint}"
}

_wt_checkpoint_body() {
  local n="${1:-}" local_only=0 runner="" model="" branch top hdir head rc rc_push=0 rc_hf=0 state
  shift || true
  case "$n" in
    ''|*[!0-9]*) echo "usage: pipeline-worktree.sh checkpoint <issue-number> [--local] [--runner R] [--model M]" >&2; exit 2 ;;
  esac
  while [ $# -gt 0 ]; do
    case "$1" in
      --local) local_only=1 ;;
      --runner|--model)
        [ $# -ge 2 ] || { echo "pipeline-worktree: checkpoint: $1 needs a value" >&2; exit 2; }
        if [ "$1" = "--runner" ]; then runner="$2"; else model="$2"; fi
        shift ;;
      *) echo "usage: pipeline-worktree.sh checkpoint <issue-number> [--local] [--runner R] [--model M]" >&2; exit 2 ;;
    esac
    shift
  done
  branch="$(git symbolic-ref -q --short HEAD 2>/dev/null)" || branch=""
  if ! [[ "$branch" =~ ^($TALOS_BRANCH_PREFIX_ALT)/issue-${n}- ]]; then
    echo "pipeline-worktree: checkpoint: current branch '${branch:-<detached>}' is not <prefix>/issue-$n-... -- nothing staged" >&2
    exit 1
  fi
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || { echo "pipeline-worktree: checkpoint: not inside a git worktree" >&2; exit 1; }
  hdir="$(_wt_handoff_dir)" || { echo "pipeline-worktree: checkpoint: cannot resolve the run-state directory" >&2; exit 1; }
  _WT_CP_INPUT="$(_wt_read_stdin)"
  cd "$top" || exit 1
  _wt_stage_changes "$hdir/$n.baseline" "$top" || exit 1
  _wt_unstage_forbidden
  git diff --cached --quiet; rc=$?
  if [ "$rc" -eq 1 ]; then
    git commit -q -m "wip(#$n): checkpoint" || { echo "pipeline-worktree: checkpoint: git commit failed" >&2; exit 1; }
  elif [ "$rc" -ne 0 ]; then
    echo "pipeline-worktree: checkpoint: git diff --cached failed" >&2
    exit 1
  fi
  head="$(git rev-parse HEAD 2>/dev/null)" || exit 1
  state=local
  if [ "$local_only" -eq 0 ]; then
    local push_err
    if push_err="$(GIT_TERMINAL_PROMPT=0 git push -q -u origin "HEAD:refs/heads/$branch" 2>&1)"; then
      [ -z "$push_err" ] || printf '%s\n' "$push_err" >&2
      state=pushed
      rm -f "$(git rev-parse --git-path talos-restored)"   # restored work is on origin
    else
      rc_push=3
      state=push-failed
      # A remote that denies this branch (a Claude Code cloud session without
      # push access, #618) gets one line naming it; any other failure keeps git's own.
      if grep -qiE "HTTP 403|returned error: 403|doesn't have GitHub access|Permission to .* denied|permission denied" <<<"$push_err"; then
        echo "pipeline-worktree: checkpoint: push refused: no push access to origin for $branch" >&2
      else
        printf '%s\n' "$push_err" >&2
        echo "pipeline-worktree: checkpoint: push failed; the commit is kept locally" >&2
      fi
    fi
  fi
  with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_hf_write "$n" "$hdir" "$branch" "$head" "$runner" "$model" || rc_hf=$?
  echo "pipeline-worktree: checkpoint #$n ${head:0:8} $state"
  [ "$rc_hf" -eq 0 ] || exit 4
  exit "$rc_push"
}

_wt_handoff_body() {
  local n="${1:-}" hdir
  case "$n" in
    ''|*[!0-9]*) echo "usage: pipeline-worktree.sh handoff <issue-number>" >&2; exit 2 ;;
  esac
  hdir="$(_wt_handoff_dir)" || { echo "pipeline-worktree: handoff: not inside a git repository" >&2; exit 1; }
  python3 -I -c "$_WT_HF_PY" read "$n" "$hdir" || exit 1
  exit 0
}

# ── #1681: unfinished work under a private ref ───────────────────────────────
# One commit under refs/talos/wip/<N>/<role>: its tree is the checkout as the
# stage left it, its first parent the stage's HEAD, further parents a merge in
# progress. Every worktree of the clone sees it, nothing pushes it. Two lines of
# its message: `Talos-Branch:` the issue branch it was on (empty: on none), and
# `Talos-Index:` its last parent, a commit that holds the index of a merge or of
# unresolved files, one directory per stage (0 to 3), with MERGE_MSG as message.

# Git for these verbs: no hook of the repository runs.
_wt_wip_git() { git -c core.hooksPath=/dev/null "$@"; }
# _wt_wip_keep <issue> <wip ref> <commit>: refs/talos/kept/<N>/<role>-<short sha>
# holds <commit>; prints that name. Nothing deletes it (#1687).
_wt_wip_keep() {
  local role="${2##*/}" kept
  kept="refs/talos/kept/$1/${role%%-*}-${3:0:8}"
  _wt_wip_git update-ref "$kept" "$3" && printf '%s\n' "$kept"
}
# _wt_wip_held <commit> <start> <at> (#1687): the guarded config files of this
# checkout whose version in <commit> or in <at>, the stage's own HEAD, the stage
# made: it is not the version at <start>, the commit the work began on, on the
# base branch, or of a merge parent. A file reached through a link is both the
# link and its target, each only when it is inside the checkout. One `<sha> <file>`
# line each, <sha> the commit whose version the checkout goes back to: <start>, or
# the base branch as the work had merged it, when the base changed the file since.
_wt_wip_held() {
  local wip="$1" start="$2" at="$3" rels rel v new c base was now from
  base="refs/remotes/origin/$(_wt_configured_base_branch)"
  was="$(git merge-base "$start" "$base")" && now="$(git merge-base "$wip" "$base")" || was="$start" now="$start"
  _guard_collect
  rels="$(python3 -I -c 'import os, sys
top, seen = os.path.realpath("."), []
for f in sys.argv[1:]:
    for p in (os.path.join(os.path.realpath(os.path.dirname(f)), os.path.basename(f)), os.path.realpath(f)):
        if p.startswith(top + os.sep) and p not in seen:
            seen.append(p)
            print(os.path.relpath(p, top))' ${_GUARD_FILES[@]+"${_GUARD_FILES[@]}"})" || return 1
  while IFS= read -r rel; do
    [ -n "$rel" ] || continue
    for v in "$wip" "$at"; do
      new="$(git rev-parse -q --verify "$v:$rel")" || new=-
      for c in "$start" "$base" $(_wt_wip_merge "$wip"); do
        [ "$new" != "$(git rev-parse -q --verify "$c:$rel" || echo -)" ] || continue 2
      done
      from="$start"
      [ "$(git rev-parse -q --verify "$was:$rel")" = "$(git rev-parse -q --verify "$now:$rel")" ] || from="$now"
      printf '%s %s\n' "$from" "$rel"
      break
    done
  done <<<"$rels"
}
# _wt_wip_unhold <at> <held lines> (#1687): <at>, or one commit on top of it with
# those files as _wt_wip_held says, so a push carries no config change.
_wt_wip_unhold() (
  export GIT_INDEX_FILE="$_CFG_CACHE_DIR/held.index"
  git read-tree "$1" || exit 1
  while IFS=' ' read -r from p; do
    [ -n "$p" ] || continue
    entry="$(git --literal-pathspecs ls-tree "$from" -- "$p")" || exit 1
    if [ -n "$entry" ]; then
      read -r mode _ sha _ <<<"$entry"
      git update-index --add --cacheinfo "$mode,$sha,$p" || exit 1
    else
      git update-index --force-remove -- "$p" || exit 1
    fi
  done <<<"$2"
  tree="$(git write-tree)" || exit 1
  if [ "$tree" = "$(git rev-parse "$1^{tree}")" ]; then printf '%s\n' "$1"; exit 0; fi
  printf 'chore(talos): leave the guarded config as it was\n' | _wt_wip_commit "$tree" -p "$1"
)
_wt_wip_field() { git log -1 --format=%B "$1" | sed -n "s/^Talos-$2: //p" | head -n 1; }

# Index entries (`ls-files -s -z`) to entries of that tree, and (`ls-tree -r -z`)
# back, as `update-index -z --index-info` reads them. pack leaves out the paths
# named in <file>.
_WT_STAGES_PY='
import re, sys
skip = set(open(sys.argv[2], "rb").read().split(b"\0")) if sys.argv[1] == "pack" else ()
for r in sys.stdin.buffer.read().split(b"\0")[:-1]:
    if r.split(b"\t", 1)[1] in skip:
        continue
    r = re.sub(rb"^(\d+ \w+) (\d)\t", rb"\1 0\t\2/", r) if sys.argv[1] == "pack" else re.sub(rb"^(\d+) \w+ (\w+)\t(\d)/", rb"\1 \2 \3\t", r)
    sys.stdout.buffer.write(r + b"\0")
'

# _wt_wip_stages: the commit for `Talos-Index:`, from the index GIT_INDEX_FILE
# names. Intent-to-add entries are new files, not staged content: left out.
_wt_wip_stages() (
  set -o pipefail
  t="$_CFG_CACHE_DIR/stages"; rm -f "$t.index"
  git diff --name-only --no-renames --diff-filter=A -z > "$t.new" \
    && git ls-files -s -z | python3 -I -c "$_WT_STAGES_PY" pack "$t.new" | GIT_INDEX_FILE="$t.index" git update-index -z --index-info \
    && tree="$(GIT_INDEX_FILE="$t.index" git write-tree)" \
    && { cat "$(git rev-parse --git-path MERGE_MSG)" 2>/dev/null || :; } | _wt_wip_commit "$tree"
)

# _wt_wip_commit <tree> [-p <parent>]...: a commit with the message on stdin. Not
# `git commit`: no hook, no signature, no identity needed, no branch moves.
_wt_wip_commit() {
  GIT_AUTHOR_NAME=talos GIT_AUTHOR_EMAIL=talos@localhost GIT_COMMITTER_NAME=talos GIT_COMMITTER_EMAIL=talos@localhost \
    git commit-tree "$@"
}

# _wt_wip_index <file>: <file> becomes the checkout's index, under git's own lock.
_wt_wip_index() {
  local idx; idx="$(git rev-parse --git-path index)"
  (set -C; cat "$1" > "$idx.lock") 2>/dev/null && mv "$idx.lock" "$idx"
}

# _wt_wip_unpack <commit> <branch or empty> <at>: the checkout, detached at
# <commit> and clean, is at <at> again, on <branch>, with the rest as uncommitted
# changes. Only the index and refs change, no file does. New files are
# intent-to-add, so `git diff` shows them. A merge gets its own index back, so
# what git staged from the base stays staged and a conflict stays unresolved.
_wt_wip_unpack() {
  local wip="$1" branch="$2" at="$3" stages t="$_CFG_CACHE_DIR/unpack" parents
  if [ -n "$branch" ]; then
    _wt_wip_git update-ref "refs/heads/$branch" "$at" && _wt_wip_git symbolic-ref HEAD "refs/heads/$branch"
  else
    _wt_wip_git update-ref --no-deref HEAD "$at"
  fi || return 1
  stages="$(_wt_wip_field "$wip" Index)"
  [ -n "$stages" ] || { _wt_wip_git reset -q -N HEAD; return; }
  rm -f "$t"
  (
    set -o pipefail
    export GIT_INDEX_FILE="$t"
    git ls-tree -r -z "$stages" | python3 -I -c "$_WT_STAGES_PY" unpack | git update-index -z --index-info || exit 1
    git diff-index --cached --name-only --no-renames --diff-filter=D -z "$wip" > "$t.new" || exit 1
    [ ! -s "$t.new" ] || git --literal-pathspecs add -f -N --pathspec-from-file="$t.new" --pathspec-file-nul || exit 1
    git update-index -q --refresh >/dev/null || :
  ) && _wt_wip_index "$t" || return 1
  git log -1 --format=%B "$stages" > "$t.msg"
  [ -z "$(cat "$t.msg")" ] || cat "$t.msg" > "$(git rev-parse --git-path MERGE_MSG)" || return 1
  parents="$(_wt_wip_merge "$wip")"
  [ -z "$parents" ] || printf '%s\n' "$parents" > "$(git rev-parse --git-path MERGE_HEAD)"
}

# _wt_wip_merge <commit>: the commits its merge in progress was merging, one a line.
_wt_wip_merge() {
  git rev-list --parents -n 1 "$1" | tr ' ' '\n' | sed 1,2d | grep -vxF "$(_wt_wip_field "$1" Index)"
}

# _wt_wip_foreign: `yes` when a repository of its own is inside this checkout: a
# checked-out submodule (an entry of kind 160000 with a .git), or an untracked,
# not ignored directory that is one (listed with a final slash). Git keeps its
# files elsewhere, so one commit here cannot hold them. `no`: none. Nothing: git
# could not list them.
_wt_wip_foreign() (
  cd "$(git rev-parse --show-toplevel)" && python3 -I -c '
import os, subprocess
def ls(*args):
    return subprocess.run(("git", "ls-files", "-z") + args, check=True, stdout=subprocess.PIPE).stdout.split(b"\0")[:-1]
links = [r.split(b"\t", 1)[1] for r in ls("-s") if r.startswith(b"160000 ")]
found = any(os.path.lexists(os.path.join(p, b".git")) for p in links) or any(p.endswith(b"/") for p in ls("--others", "--exclude-standard"))
print("yes" if found else "no")
'
)

# _wt_save_body <issue> <developer|docs> -- the work of `save`. The checkout is
# left only after the ref holds all of it; until then its own index and HEAD are
# not written, so every refusal leaves it as it was.
_wt_save_no() { echo "pipeline-worktree: save: $* -- nothing moved" >&2; exit 1; }
_wt_save_body() {
  local n="$1" role="$2" top hdir branch at idx tmp to tree wip ref old m held=--remotes=origin stages=""
  local -a parents
  top="$(git rev-parse --show-toplevel 2>/dev/null)" && cd "$top" && hdir="$(_wt_handoff_dir)" || _wt_save_no "not inside a git worktree"
  m="$(_wt_stage_writer "$top")"
  [ -z "$m" ] || _wt_save_no "a stage is still writing here ($m)"
  # A lane home's markers and claim are not work (#1687): saving them would take
  # them out of the home.
  _talos_ignore_in_tree "$top"
  _talos_ignore_in_tree "$top" .talos-lane-claim
  case "$(_wt_wip_foreign)" in
    yes) echo "talos:saved-work state=unsupported why=submodule"; exit 0 ;;
    no) ;;
    *) _wt_save_no "git could not list the checkout" ;;
  esac
  at="$(git rev-parse -q --verify 'HEAD^{commit}')" || _wt_save_no "HEAD is not a commit"
  for m in rebase-merge rebase-apply sequencer CHERRY_PICK_HEAD REVERT_HEAD; do
    [ ! -e "$(git rev-parse --git-path "$m")" ] || _wt_save_no "a rebase, cherry-pick or revert is in progress ($m)"
  done
  branch="$(git symbolic-ref -q --short HEAD)" || branch=""
  # A developer that has not made the issue's branch yet: its files are saved for
  # no branch. Commits another local branch holds stay there.
  # The slug is optional, as for the collector (pipeline-next.py BRANCH_TAIL).
  if [ "$role" != docs ] && ! [[ "$branch" =~ ^($TALOS_BRANCH_PREFIX_ALT)/issue-${n}(-|$) ]]; then
    branch="" held='--glob=refs/*'
  fi
  idx="$(git rev-parse --git-path index)"; tmp="$_CFG_CACHE_DIR/save.index"
  [ ! -e "$idx.lock" ] || _wt_save_no "$idx.lock exists"
  # Git compares a file's content, not only its size and times, when the index is
  # no newer than the file. The copy is made older than every file, so an edit in
  # the second of the last index write is seen whatever `cp` did to the time.
  { cp "$idx" "$tmp" && touch -t 200001010000 "$tmp"; } || _wt_save_no "cannot copy the index"
  _WT_VERB=save
  export GIT_INDEX_FILE="$tmp"
  parents=(-p "$at")
  m="$(git rev-parse --git-path MERGE_HEAD)"
  if [ -f "$m" ] || [ -n "$(git ls-files -u)" ]; then
    stages="$(_wt_wip_stages)" || _wt_save_no "git could not write the commit"
    [ ! -f "$m" ] || while IFS= read -r m; do parents+=(-p "$m"); done < "$m"
    parents+=(-p "$stages")
  fi
  _wt_stage_changes "$hdir/$n.baseline" "$top" || _wt_save_no "git add failed"
  _wt_unstage_forbidden
  git diff --quiet || _wt_save_no "a change to a tracked file cannot be saved"
  if [ -z "$stages" ] && git diff --cached --quiet && [ -z "$(git rev-list -n 1 HEAD --not "$held")" ]; then
    echo "talos:saved-work state=nothing"; exit 0
  fi
  # Where the checkout goes: known before anything is written.
  if [ "$role" = docs ]; then
    [ -n "$branch" ] || _wt_save_no "there is docs work on a detached HEAD"
    GIT_TERMINAL_PROMPT=0 git fetch -q origin "+refs/heads/$branch:refs/remotes/origin/$branch" 2>/dev/null || :
    to="$branch"
  else
    to="$(_wt_configured_base_branch)"
  fi
  git rev-parse -q --verify "refs/remotes/origin/$to^{commit}" >/dev/null || _wt_save_no "origin/$to is unknown"
  tree="$(git write-tree)" || _wt_save_no "git could not write the commit"
  wip="$(printf 'wip(#%s): unfinished %s work\n\nTalos-Branch: %s\n%s' "$n" "$role" "$branch" "${stages:+Talos-Index: $stages
}" | _wt_wip_commit "$tree" "${parents[@]}")" || _wt_save_no "git could not write the commit"
  unset GIT_INDEX_FILE
  # An earlier save that was never restored gets a name of its own first.
  ref="refs/talos/wip/$n/$role"
  old="$(git rev-parse -q --verify "$ref")" || old=""
  [ -z "$old" ] || _wt_wip_git update-ref "$ref-${old:0:8}" "$old" || _wt_save_no "git update-ref failed"
  _wt_wip_git update-ref "$ref" "$wip" "$old" && [ "$(git rev-parse -q --verify "$ref^{tree}")" = "$tree" ] \
    || _wt_save_no "git update-ref failed"
  # The work is safe: the index and then HEAD become that commit, no file changes.
  if ! { _wt_wip_index "$tmp" && _wt_wip_git checkout -q --detach "$wip"; }; then
    _wt_save_no "could not leave ${branch:-the checkout} (the work is also in $ref)"
  fi
  if [ "$role" = docs ]; then
    _wt_wip_git checkout -q --no-track -B "$branch" "refs/remotes/origin/$to"
  else
    _wt_wip_git checkout -q --detach "refs/remotes/origin/$to"
  fi || {
    # An untracked file is in the way of the target: put the work back.
    _wt_wip_unpack "$wip" "$branch" "$at" || _wt_save_no "could not go back to ${branch:-$at} (the work is in $ref)"
    if [ -n "$old" ]; then _wt_wip_git update-ref "$ref" "$old"; else _wt_wip_git update-ref -d "$ref" "$wip"; fi
    _wt_save_no "git refused to check out origin/$to"
  }
  [ "$role" = docs ] || [ -z "$branch" ] || _wt_wip_git branch -q -D "$branch" >&2 || :
  rm -f "$(git rev-parse --git-path talos-restored)"   # restored work has left
  echo "talos:saved-work state=saved ref=$ref commit=$wip"
  exit 0
}

# _wt_restore_body <issue> <developer|docs> -- the work of `restore`.
_wt_restore_body() {
  local n="$1" role="$2" ref wip branch org="" at merge why="" r top start held="" kept="" p
  ref="refs/talos/wip/$n/$role"
  if top="$(git rev-parse --show-toplevel 2>/dev/null)"; then cd "$top" || exit 1; fi
  if ! wip="$(git rev-parse -q --verify "$ref^{commit}")"; then
    echo "talos:saved-work state=none"
  else
    branch="$(_wt_wip_field "$wip" Branch)"; at="$(git rev-parse "$wip^1")"
    case "$(_wt_wip_foreign)" in
      yes) why=submodule ;;
      no) ;;
      *) echo "pipeline-worktree: restore: git could not list the checkout (the work is in $ref)" >&2; exit 1 ;;
    esac
    if [ -z "$why" ] && [ -n "$branch" ]; then
      org="refs/remotes/origin/$branch"
      if ! GIT_TERMINAL_PROMPT=0 git fetch -q origin "+refs/heads/$branch:$org" 2>/dev/null; then
        # 2: origin has no such branch. Anything else leaves the head unknown, and
        # an old tracking ref must not stand in for it.
        r=0; GIT_TERMINAL_PROMPT=0 git ls-remote --exit-code origin "refs/heads/$branch" >/dev/null 2>&1 || r=$?
        if [ "$r" -eq 2 ]; then org=""; else why=origin-unread; fi
      fi
    fi
    if [ -n "$why" ]; then :
    elif [ -n "$org" ] && ! git merge-base --is-ancestor "$org" "$wip"; then why=head-moved
    elif ! git diff --quiet HEAD || [ -n "$(git rev-list -n 1 HEAD --not --glob='refs/*')" ]; then why=checkout-dirty
    elif [ -n "$branch" ] && _wt_base_held_elsewhere "$branch"; then why=branch-held
    elif [ -n "$branch" ] && git show-ref -q --verify "refs/heads/$branch" && [ -n "$(git rev-list -n 1 "refs/heads/$branch" --not "$wip")" ]; then why=branch-ahead
    fi
    if [ -z "$why" ]; then
      # A guarded config file the stage changed is never put back (#1687); read
      # before the checkout moves. It stays in the commit, under a kept name.
      start="$(git merge-base "${org:-HEAD}" "$wip")" || start="$(git rev-parse HEAD)"
      held="$(_wt_wip_held "$wip" "$start" "$at")" || { echo "pipeline-worktree: restore: cannot read the config files (the work is in $ref)" >&2; exit 1; }
      if [ -n "$held" ]; then
        kept="$(_wt_wip_keep "$n" "$ref" "$wip")" || { echo "pipeline-worktree: restore: git update-ref failed (the work is in $ref)" >&2; exit 1; }
      fi
      _wt_wip_git checkout -q --detach "$wip" || why=checkout-refused
    fi
    if [ -n "$why" ]; then
      echo "talos:saved-work state=kept why=$why ref=$ref commit=$wip"
    else
      # Docs skips its push on a clean tree, so its own commits come back as
      # changes too.
      [ "$role" != docs ] || [ -z "$org" ] || at="$org"
      [ -z "$held" ] || at="$(_wt_wip_unhold "$at" "$held")" \
        || { echo "pipeline-worktree: restore: cannot leave the config as it was (the work is in $kept)" >&2; exit 1; }
      _wt_wip_unpack "$wip" "$branch" "$at" || { echo "pipeline-worktree: restore: could not go back to ${branch:-$at} (the work is in $ref)" >&2; exit 1; }
      [ -z "$org" ] || _wt_wip_git branch -q --set-upstream-to="origin/$branch" "$branch" >/dev/null 2>&1 || :
      while IFS=' ' read -r from p; do
        [ -n "$p" ] || continue
        if git cat-file -e "$from:$p" 2>/dev/null; then
          _wt_wip_git --literal-pathspecs checkout -q "$from" -- "$p"
        else
          _wt_wip_git --literal-pathspecs rm -q -f --cached --ignore-unmatch -- "$p" && rm -f "./$p"
        fi || { echo "pipeline-worktree: restore: could not leave $p as it was (the work is in $kept)" >&2; exit 1; }
      done <<<"$held"
      # The mark of restored work (_fo_restored in pipeline-agent.sh).
      printf '%s\n' "$wip" > "$(git rev-parse --git-path talos-restored)" \
        || { echo "pipeline-worktree: restore: cannot mark the restored work (it is also in $ref)" >&2; exit 1; }
      # What is untracked now predates the stage that starts.
      _talos_write_baseline "$n" || :
      merge="$(_wt_wip_merge "$wip" | head -n 1)"
      _wt_wip_git update-ref -d "$ref" "$wip"
      echo "talos:saved-work state=restored commit=$wip branch=${branch:-none}${merge:+ merge=$merge}"
      while IFS=' ' read -r from p; do
        [ -z "$p" ] || echo "talos:saved-work state=held why=guarded-config path=$p base=$from ref=$kept commit=$wip"
      done <<<"$held"
    fi
  fi
  for r in $(git for-each-ref --format='%(refname)' "$ref-*"); do
    echo "talos:saved-work state=kept why=older ref=$r commit=$(git rev-parse "$r")"
  done
  exit 0
}

# _wt_base_held_elsewhere <base> -- success when a worktree other than this
# checkout has refs/heads/<base> checked out (#842).
_wt_base_held_elsewhere() {
  local top
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || return 1
  git worktree list --porcelain 2>/dev/null | awk -v top="$top" -v ref="refs/heads/$1" '
    /^worktree / { path = substr($0, 10) }
    $0 == "branch " ref && path != top { found = 1 }
    END { exit found ? 0 : 1 }'
}

# _wt_to_base_body <issue-number> -- the work of `to-base` (#601). stdout is the
# one state line (git's own stdout goes to stderr); every path exits 0, the
# state line is the answer.
_wt_to_base_body() {
  local n="$1" branch base worktrees
  branch="$(git symbolic-ref -q --short HEAD 2>/dev/null)" || branch=""
  base="$(_wt_configured_base_branch)"
  if [ -n "$base" ] && [ "$branch" = "$base" ]; then
    if git pull --ff-only -q >&2; then
      echo "talos:checkout state=synced"
    else
      echo "pipeline-worktree: to-base: git pull --ff-only failed on $base; left as it is" >&2
      echo "talos:checkout state=failed reason=pull-failed"
    fi
    exit 0
  fi
  # A detached HEAD (a stage's fallback left it, #644) is returned like the
  # issue's branch; any other branch is left alone.
  local from="${branch:-the detached HEAD}"
  if [ -n "$branch" ] && ! [[ "$branch" =~ ^($TALOS_BRANCH_PREFIX_ALT)/issue-${n}- ]]; then
    echo "talos:checkout state=kept"
    exit 0
  fi
  # A tracked change, staged or not, or a state git cannot report: hands off.
  if ! git diff --quiet >&2 || ! git diff --cached --quiet >&2; then
    echo "pipeline-worktree: to-base: $from has changes to tracked files; checkout left as it is" >&2
    echo "talos:checkout state=failed reason=dirty"
    exit 0
  fi
  # The base is checked out by another worktree (a lane home, #842): git
  # refuses a second checkout of it, so fetch and detach at origin/<base>.
  if [ -n "$base" ] && _wt_base_held_elsewhere "$base"; then
    if ! git fetch -q origin "$base" >&2; then
      echo "pipeline-worktree: to-base: git fetch origin $base failed; $from kept" >&2
      echo "talos:checkout state=failed reason=pull-failed"
      exit 0
    fi
    if ! git checkout -q --detach "origin/$base" -- >&2; then
      echo "pipeline-worktree: to-base: could not detach $from at origin/$base" >&2
      echo "talos:checkout state=failed reason=switch-failed"
      exit 0
    fi
  else
    if [ -z "$base" ] || ! git checkout -q "$base" -- >&2; then
      echo "pipeline-worktree: to-base: could not switch from $from to ${base:-the base branch (none resolved)}" >&2
      echo "talos:checkout state=failed reason=switch-failed"
      exit 0
    fi
    if ! git pull --ff-only -q >&2; then
      echo "pipeline-worktree: to-base: on $base, but git pull --ff-only failed; $from kept" >&2
      echo "talos:checkout state=failed reason=pull-failed"
      exit 0
    fi
  fi
  # The PR is merged; a squash merge is not an ancestor, so `-d` would refuse.
  if [ -n "$branch" ] && [ -n "${TALOS_LANDING_HEAD:-}" ]; then
    # Do not delete a newer tip between inspection and deletion. A branch
    # checked out elsewhere is not ours, even when its tip still matches.
    if ! worktrees="$(git worktree list --porcelain)" || [ -z "$worktrees" ] \
      || grep -Fxq "branch refs/heads/$branch" <<< "$worktrees" \
      || ! git update-ref --no-deref -d "refs/heads/$branch" "$TALOS_LANDING_HEAD" 2>/dev/null; then
      echo "pipeline-worktree: to-base: kept branch $branch (busy or tip not verified at the merged head)" >&2
    fi
  elif [ -n "$branch" ]; then
    git branch -D "$branch" >&2 \
      || echo "pipeline-worktree: to-base: could not delete $branch (the next sweep removes it)" >&2
  fi
  echo "talos:checkout state=returned"
  exit 0
}

# _wt_docs_left <worktree> <record> (#1687): what changed there since the docs
# stage started: the files its stage-start record (_TALOS_DIRTY_PY) does not hold
# with the same content, Talos's own left out. Two lines, the first three names
# of each: the tracked ones, then the untracked ones.
_wt_docs_left() {
  python3 -I -c "$_TALOS_DIRTY_PY"'
import sys
top, record = sys.argv[1:3]
old = load(record, top)
left = [(s, p) for s, p, h in changed(top) if h is None or old.get(p) != h]
own = (b".talos/", b".claude/worktrees/", b".talos-lane-")
for names in ([p for s, p in left if s != b"??"], [p for s, p in left if s == b"??" and not p.startswith(own)]):
    print(", ".join("".join(c if c.isprintable() else "?" for c in p.decode("utf-8", "replace")) for p in names[:3]))' "$1" "$2"
}
# _wt_docs_pushed_body <branch> [<sha>] (#1687) -- the work of `docs-pushed`: is
# the docs change of <branch> in <sha>, the PR head (default: origin's branch,
# fetched here)? Anything that cannot be read is a no.
_wt_docs_pushed_no() { echo "pipeline-worktree: docs-pushed: $*" >&2; exit 1; }
_wt_docs_pushed_body() {
  local b="$1" sha="${2:-}" at="refs/remotes/origin/$1" base ahead dirty line cur="" holder="" list rc=0 n="" hdir left new
  git rev-parse --git-dir >/dev/null 2>&1 || _wt_docs_pushed_no "git cannot read this checkout"
  base="$(_wt_configured_base_branch)"
  case "$b" in main | master | "$base") exit 0 ;; esac   # docs never commits there
  git show-ref -q --verify "refs/heads/$b" || rc=$?
  [ "$rc" -ne 1 ] || exit 0
  [ "$rc" -eq 0 ] || _wt_docs_pushed_no "cannot read $b"
  if [ -z "$sha" ] || ! git cat-file -e "$sha^{commit}" 2>/dev/null; then
    GIT_TERMINAL_PROMPT=0 git fetch -q origin "+refs/heads/$b:$at" 2>/dev/null \
      || _wt_docs_pushed_no "could not read $b from origin"
    sha="${sha:-$at}"
  fi
  ahead="$(git rev-list -n 1 "$sha..refs/heads/$b" 2>/dev/null)" \
    || _wt_docs_pushed_no "cannot compare $b with the PR head"
  [ -z "$ahead" ] || _wt_docs_pushed_no "$b holds commits that are not in the PR head: push them (commit-docs), or update a stale local branch"
  # The checkout that holds the branch is the docs stage's own (pr-worktree).
  list="$(git worktree list --porcelain 2>/dev/null)" || _wt_docs_pushed_no "cannot list the worktrees"
  while IFS= read -r line; do
    case "$line" in
      "worktree "*) cur="${line#worktree }" ;;
      "branch refs/heads/$b") holder="$cur" ;;
    esac
  done <<<"$list"
  [ -n "$holder" ] && [ -d "$holder" ] || exit 0
  # TALOS_DOCS_SKIP: `docs-gate`'s own stamp, where no docs stage wrote anything;
  # only a documentation edit left by another stage counts then.
  if [ "${TALOS_DOCS_SKIP:-}" = 1 ]; then
    dirty="$(git -C "$holder" --no-optional-locks status --porcelain --untracked-files=no -- '*.md' docs 2>/dev/null)" \
      || _wt_docs_pushed_no "cannot read $holder"
    [ -z "$dirty" ] || _wt_docs_pushed_no "$holder has documentation edits that are not committed (commit-docs)"
    exit 0
  fi
  [[ "$b" =~ ^($TALOS_BRANCH_PREFIX_ALT)/issue-([0-9]+)(-|$) ]] && n="${BASH_REMATCH[2]}"
  hdir="$(_wt_handoff_dir)" && left="$(_wt_docs_left "$holder" "$hdir/$n.dirty")" \
    || _wt_docs_pushed_no "cannot read $holder"
  { IFS= read -r dirty; IFS= read -r new || :; } <<<"$left"
  [ -z "$dirty" ] || _wt_docs_pushed_no "$holder has changes that are not committed: $dirty (commit-docs)"
  [ -z "$new" ] || _wt_docs_pushed_no "$holder has new files that were never committed: $new (commit-docs)"
  exit 0
}

# _wt_commit_docs_body <pr> -- <file>... -- the work of `commit-docs` (#607).
# Every check comes before the first write; a refusal after `git add` unstages
# what it staged (the index was clean before, so nothing else is touched).
_wt_commit_docs_no() { echo "pipeline-worktree: commit-docs: $* -- nothing committed" >&2; exit 1; }
_wt_commit_docs_body() {
  local usage="usage: pipeline-worktree.sh commit-docs <pr> -- <file>..." pr="${1:-}" branch base head_ref top msg p staged state
  case "$pr" in ''|*[!0-9]*) echo "$usage" >&2; exit 2 ;; esac
  { [ "${2:-}" = "--" ] && [ $# -ge 3 ]; } || { echo "$usage" >&2; exit 2; }
  shift 2
  # pipeline-agent.sh exports the role of a headless stage; unset is a harness subagent.
  [ "${TALOS_ROLE:-docs}" = "docs" ] || _wt_commit_docs_no "this verb is the docs stage's alone"
  branch="$(git symbolic-ref -q --short HEAD 2>/dev/null)" || _wt_commit_docs_no "the checkout is not on a branch"
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || _wt_commit_docs_no "not inside a git worktree"
  base="$(_wt_configured_base_branch)"
  case "$branch" in
    main|master|"$base") _wt_commit_docs_no "the checkout is on '$branch', a base branch" ;;
  esac
  head_ref="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" pr-head-ref "$pr" 2>/dev/null)" || head_ref=""
  [ -n "$head_ref" ] || _wt_commit_docs_no "could not read the head branch of PR #$pr"
  [ "$branch" = "$head_ref" ] || _wt_commit_docs_no "the checkout is on '$branch', not the head branch of PR #$pr"
  git diff --cached --quiet 2>/dev/null || _wt_commit_docs_no "the index already has staged changes"
  for p in "$@"; do
    # A regular file, or a tracked one that was deleted: never a directory or a symlink.
    if [ -L "$p" ] || { [ -e "$p" ] && [ ! -f "$p" ]; } \
       || { [ ! -e "$p" ] && ! GIT_LITERAL_PATHSPECS=1 git ls-files --error-unmatch -- "$p" >/dev/null 2>&1; }; then
      _wt_commit_docs_no "not a file of this checkout: $p"
    fi
  done
  # No -f: git itself refuses an ignored path, and a path outside the checkout.
  if ! GIT_LITERAL_PATHSPECS=1 git add -- "$@" >&2; then
    git reset -q 2>/dev/null || true
    _wt_commit_docs_no "git add refused a path"
  fi
  staged="$(git diff --cached --name-only)"
  (cd "$top" && _WT_VERB=commit-docs _wt_unstage_forbidden) || exit 1
  if [ "$(git diff --cached --name-only)" != "$staged" ]; then
    git reset -q 2>/dev/null || true
    _wt_commit_docs_no "a file matches a forbidden-files pattern"
  fi
  state="nothing to commit"
  if [ -n "$staged" ]; then
    msg="$(_wt_read_stdin)"
    [ -n "$(printf '%s' "$msg" | tr -d '[:space:]')" ] || msg="docs: update docs (#$pr)"
    # The repo's commit hooks run: there is no --no-verify.
    if ! git commit -q -m "$msg" >&2; then
      git reset -q 2>/dev/null || true
      _wt_commit_docs_no "git commit failed"
    fi
    state=pushed
  fi
  if ! GIT_TERMINAL_PROMPT=0 git push -q origin "HEAD:refs/heads/$branch" >&2; then
    echo "pipeline-worktree: commit-docs: push failed; the commit is kept locally" >&2
    exit 3
  fi
  echo "pipeline-worktree: commit-docs #$pr $(git rev-parse --short=8 HEAD) $state"
  exit 0
}

case "$verb" in
  list)
    issue_listing="$(_issue_worktrees)"
    harness_listing="$(_harness_worktrees)"
    [ -n "$issue_listing" ] && printf '%s\n' "$issue_listing" | awk -F'\t' '{print $3"\t"$1"\t"$2}'
    [ -n "$harness_listing" ] && printf '%s\n' "$harness_listing" | awk -F'\t' '{print "-\t"$1"\t"$2}'
    count="$(_stale_worktree_count "$issue_listing" "$harness_listing")"
    threshold="$(cfg execution.worktree_warn_threshold)"
    if [ "$count" -gt "$threshold" ] 2>/dev/null; then
      echo "pipeline-worktree: WARNING: $count stale worktrees exceed threshold $threshold"
    fi
    ;;

  remove)
    if [ -z "${1:-}" ]; then
      echo "usage: pipeline-worktree.sh remove <issue-number>" >&2
      exit 2
    fi
    with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_remove_body "$@"
    ;;

  sweep)
    with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_sweep_body "$@"
    ;;

  create)
    if [ -z "${1:-}" ] || [ -z "${2:-}" ]; then
      echo "usage: pipeline-worktree.sh create <issue-number> <branch>" >&2
      exit 2
    fi
    with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_create_body "$1" "$2"
    ;;

  tag)
    if [ -z "${1:-}" ]; then
      echo "usage: pipeline-worktree.sh tag <issue-number>" >&2
      exit 2
    fi
    with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_tag_body "$1"
    ;;

  status)
    _wt_status_body
    ;;

  checkpoint)
    _wt_checkpoint_body "$@"
    ;;

  handoff)
    _wt_handoff_body "$@"
    ;;

  save-covers)
    [ "$#" -eq 0 ] || { echo "usage: pipeline-worktree.sh save-covers" >&2; exit 2; }
    [ "$(_wt_wip_foreign)" = no ]
    ;;

  save | restore)
    case "$#:${1:-}:${2:-}" in
      2:*[!0-9]*:* | 2::*) : ;;
      2:*:developer | 2:*:docs) "_wt_${verb}_body" "$1" "$2" ;;
    esac
    echo "usage: pipeline-worktree.sh $verb <issue-number> <developer|docs>" >&2
    exit 2
    ;;

  to-base)
    case "${1:-}" in
      ''|*[!0-9]*) echo "usage: pipeline-worktree.sh to-base <issue-number>" >&2; exit 2 ;;
    esac
    [ "$#" -eq 1 ] || { echo "usage: pipeline-worktree.sh to-base <issue-number>" >&2; exit 2; }
    _wt_to_base_body "$1"
    ;;

  commit-docs)
    _wt_commit_docs_body "$@"
    ;;

  docs-pushed)
    case "$#:${1:-}" in
      [12]:?*) _wt_docs_pushed_body "$@" ;;
    esac
    echo "usage: pipeline-worktree.sh docs-pushed <branch> [<sha>]" >&2
    exit 2
    ;;

  pr-worktree)
    case "${1:-}:${2:-}" in
      *[!0-9:]* | :* | *:) echo "usage: pipeline-worktree.sh pr-worktree <issue-number> <pr-number>" >&2; exit 2 ;;
    esac
    [ "$#" -eq 2 ] || { echo "usage: pipeline-worktree.sh pr-worktree <issue-number> <pr-number>" >&2; exit 2; }
    with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_pr_worktree_body "$1" "$2"
    ;;

  free-pr-branch)
    _fpb_leased=0
    if [ "$#" -eq 3 ] && [ "$3" = --leased ]; then _fpb_leased=1; set -- "$1" "$2"; fi
    case "${1:-}:${2:-}" in
      *[!0-9:]* | :* | *:) echo "usage: pipeline-worktree.sh free-pr-branch <issue-number> <pr-number> [--leased]" >&2; exit 2 ;;
    esac
    [ "$#" -eq 2 ] || { echo "usage: pipeline-worktree.sh free-pr-branch <issue-number> <pr-number> [--leased]" >&2; exit 2; }
    with_lock "$_WT_LOCK_RESOURCE" 10 -- _wt_free_pr_branch_body "$1" "$2" "$_fpb_leased"
    ;;

  *)
    echo "usage: pipeline-worktree.sh <remove <n> | sweep [<open-id>...] | list | create <n> <branch> | tag <n> | checkpoint <n> [--local] [--runner R] [--model M] | handoff <n> | save <n> <developer|docs> | save-covers | restore <n> <developer|docs> | to-base <n> | commit-docs <pr> -- <file>... | docs-pushed <branch> [<sha>] | pr-worktree <n> <pr> | free-pr-branch <n> <pr> [--leased] | status>" >&2
    exit 2
    ;;
esac
