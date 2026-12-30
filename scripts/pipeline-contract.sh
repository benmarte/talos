#!/usr/bin/env bash
# pipeline-contract.sh -- single source of truth for Talos's roles, labels and
# `talos:` markers. Sourceable, not executable: plain bash arrays and functions,
# no side effects, bash 3.2 (indexed arrays only, no `declare -A`).
#
# Consumers: pipeline-vcs.sh (derives its embedded Python's role and label sets
# from these arrays, passed in via env), bootstrap-labels.sh (the label arrays),
# install.sh (copies this file) and tests/test-contract.sh (asserts every label
# or marker string in prose is a member of the arrays below).

# ── Roles ──────────────────────────────────────────────────────────────────
# Every stage name recognised in `talos:attempt` markers, and the role half
# of the `talos:<role>` plugin-namespaced subagent identifiers
# (skills/pipeline/SKILL.md's `Agent(subagent_type: "talos:developer", ...)`
# form) -- those identifiers are this list prefixed with "talos:", not a
# separately maintained set.
TALOS_ROLES=(
  developer qa reviewer security adversarial docs validator pm orchestrator planner threat designer
)

# ── Runners ────────────────────────────────────────────────────────────────
# Every value `agents.runner` accepts, as "id|Display name". The id is what
# pipeline-agent.sh's case arms match; the display name is the column header
# in the docs/reference.md harness table. tests/
# test-runner-conformance.sh drives one stage through each entry and checks
# this list against the code.
TALOS_RUNNERS=(
  "claude|Claude Code"
  "pi|pi"
  "codex|Codex CLI"
  "gemini|Gemini CLI"
  "antigravity|Antigravity"
  "custom|Custom/local"
)

# ── Commands ───────────────────────────────────────────────────────────────
# Every Talos command, i.e. every playbook at skills/<command>/SKILL.md. The
# canonical Claude Code form is /talos:<command> (the plugin namespaces it).
# install.sh --global copies each one to ${TALOS_HOME:-$HOME/.talos}/skills/
# <command>/SKILL.md, where any harness can be pointed at it, and registers the
# checkout as the `talos` plugin so Claude Code gets /talos:<command>.
# tests/test-commands-manifest.sh checks this list against the skills/ tree, so
# a playbook and its entry land together.
TALOS_COMMANDS=(pipeline setup)

# The subset of TALOS_ROLES that carries an approval label (gated by
# check-approval-sha / post-approval), in the same order as
# TALOS_APPROVAL_LABELS below -- index i's role owns index i's label.
# `adversarial` is optional (roles.adversarial, default false, #237) -- its
# label is only ever present on a PR where the stage actually ran, so
# check-approval-sha needs no config-awareness of its own (see the label's
# comment below).
TALOS_APPROVAL_ROLES=(qa reviewer security adversarial docs)

# Parse one required-roles answer. A waiver is only a disjoint, well-formed
# no-match or partial decision at the revision being judged. A partial one
# (roles.independent_risk) names the paths that matched and never skips the
# reviewer. Callers ignore all fields on failure, leaving every enabled
# approval required.
talos_review_decision() {
  local _list _name _commas _seen=","
  case "$1" in *$'\n'*) return 1 ;; esac
  [[ "$1" =~ ^required-roles\ head=([0-9a-f]{40}|[0-9a-f]{64})\ roles=([a-z,-]+)\ skipped=([a-z,-]+)\ reason=([a-z-]+)\ matched=(.*)\ matched_count=([0-9]+)$ ]] || return 1
  _RR_HEAD="${BASH_REMATCH[1]}"; _RR_ROLES="${BASH_REMATCH[2]}"; _RR_SKIPPED="${BASH_REMATCH[3]}"
  _RR_REASON="${BASH_REMATCH[4]}"; _RR_MATCHED="${BASH_REMATCH[5]}"; _RR_COUNT="${BASH_REMATCH[6]}"
  [ -z "${2:-}" ] || [ "$_RR_HEAD" = "$2" ] || return 1
  if [ "$_RR_REASON" = partial ]; then
    case ",$_RR_SKIPPED," in ,-, | *,reviewer,*) return 1 ;; esac
    case "$_RR_MATCHED" in '' | - | ,* | *, | *,,*) return 1 ;; esac
    # The resolver refuses a list of 3000 files or more.
    [[ "$_RR_COUNT" =~ ^([1-9][0-9]{0,2}|[12][0-9]{3})$ ]] || return 1
    # At most 20 paths are listed. A path may itself hold a comma.
    _commas="${_RR_MATCHED//[!,]/}"
    [ "$((${#_commas} + 1))" -ge "$((_RR_COUNT < 20 ? _RR_COUNT : 20))" ] || return 1
  else
    [ "$_RR_SKIPPED" = - ] || [ "$_RR_REASON:$_RR_MATCHED:$_RR_COUNT" = no-match:-:0 ] || return 1
  fi
  for _list in "$_RR_ROLES" "$_RR_SKIPPED"; do
    case "$_list" in -) continue ;; ,* | *, | *,,*) return 1 ;; esac
    for _name in ${_list//,/ }; do
      case "$_name" in reviewer | security | adversarial) ;; *) return 1 ;; esac
      case "$_seen" in *",$_name,"*) return 1 ;; esac
      _seen="$_seen$_name,"
    done
  done
}

# ── Labels ─────────────────────────────────────────────────────────────────
# Format: "name|color|description" (pipe-delimited -- label names contain
# ':', so a pipe is the field separator). This is the shape
# bootstrap-labels.sh has always used; kept so it can read it directly.

# pipeline:* state-machine labels applied by the orchestrator/subagents as
# an issue or PR moves through the pipeline.
TALOS_STAGE_LABELS=(
  "pipeline:ready|0e8a16|Queued for the pipeline — validator picks it up"
  "pipeline:confirmed|1d76db|Validated as real & in-scope — PM writes the spec"
  "pipeline:dev|5319e7|Spec ready — developer implements + opens PR"
  "pipeline:review|fbca04|PR open — QA then reviewer/security/docs"
  "pipeline:approved|0e8a16|All stages passed — orchestrator merges when CI is green"
  "pipeline:blocked|b60205|Halted — a human needs to act (see comments)"
  "pipeline:spec-unusable|b60205|With pipeline:blocked: parked on its own spec, holds no other issue"
  "pipeline:needs-owner|d93f0b|Waiting on an owner decision — the marker comment holds the question"
  "pipeline:merged|fbca04|Merged, but the issue close failed — the next sweep retries it"
  "pipeline:epic-decomposed|c5def5|Epic split into sub-issues — never routed to developer"
  "pipeline:epic-children-done|c5def5|All sub-issues closed but the epic's own acceptance boxes are still unticked — human review needed"
)

# Approval labels a gate stage applies once its own check passes. Parallel
# to TALOS_APPROVAL_ROLES (same index order: qa, reviewer, security,
# adversarial, docs). adversarial:approved is only required by the merge
# gate when roles.adversarial = true (SKILL.md Step 4); check-approval-sha
# only validates labels already present on the PR, so an absent label is
# simply never checked -- see the TALOS_APPROVAL_ROLES comment above.
TALOS_APPROVAL_LABELS=(
  "qa:pass|c2e0c6|QA verified acceptance criteria"
  "review:approved|c2e0c6|Code review approved"
  "security:approved|c2e0c6|Security review clear"
  "adversarial:approved|c2e0c6|Adversarial review clear"
  "docs:done|c2e0c6|Documentation updated"
)

# Display-only stage markers on an issue (board.stage_label, #873): the driver
# moves one `talos:stage:<role>` label at each stage start so the board card
# shows the stage. Deliberately NOT in TALOS_STAGE_LABELS/TALOS_APPROVAL_LABELS:
# those feed routing-side lists, and no routing code reads a marker.
TALOS_STAGE_MARKER_LABELS=(
  "talos:stage:validator|ededed|Display only: the issue's current Talos stage is validator"
  "talos:stage:pm|ededed|Display only: the issue's current Talos stage is pm"
  "talos:stage:designer|ededed|Display only: the issue's current Talos stage is designer"
  "talos:stage:developer|ededed|Display only: the issue's current Talos stage is developer"
  "talos:stage:reviewer|ededed|Display only: the issue's current Talos stage is reviewer"
  "talos:stage:security|ededed|Display only: the issue's current Talos stage is security"
  "talos:stage:adversarial|ededed|Display only: the issue's current Talos stage is adversarial"
  "talos:stage:docs|ededed|Display only: the issue's current Talos stage is docs"
  "talos:stage:qa|ededed|Display only: the issue's current Talos stage is qa"
)

# Everything else bootstrap-labels.sh creates: human-applied override
# labels, the epic marker, and the priority ladder.
TALOS_MISC_LABELS=(
  "spec:ready|0e8a16|Human-applied: issue body is already a usable spec — force-skips the PM stage"
  "skip-qa|ededed|Human-applied: skip QA/review/security gates (docs-only or hotfix); CI + forbidden-files still run"
  "epic|e4e669|Epic — planner decomposes into sub-issues"
  "p0|b60205|Priority: critical — dispatched first"
  "p1|d93f0b|Priority: high"
  "p2|fbca04|Priority: normal"
  "design:review|fbca04|Set by Talos: this design waits for an approver (design.approval: owner)"
  "design:approved|0e8a16|Added by a design approver: build this design. Only an account in design.approvers counts"
  "design:changes|d93f0b|Added by a design approver: change this design as a comment says"
  "talos:findings|c5def5|Pipeline-filed review findings: the queue skips it until removed; next --issue still runs it"
)

# ── Markers ────────────────────────────────────────────────────────────────
# Every `talos:` string emitted as a machine-readable marker -- either an
# HTML-comment marker in a PR/issue comment (talos:approval, talos:attempt)
# or a plain "talos:foo ..." diagnostic line on stdout/in a comment.
# Namespaced subagent identifiers (`talos:<role>`) are NOT listed here --
# see the TALOS_ROLES comment above. This list is also the vocabulary of
# upsert-pr-comment --marker; a marker that must never be replaced is in
# TALOS_APPEND_MARKERS below instead.
TALOS_MARKERS=(
  talos:approval
  talos:attempt
  talos:refused          # the comment of a round a ceiling refused (#1688); no reader
  talos:unfinished       # a hand-dispatched stage's saved or skipped work (#1687); no reader
  talos:needs-owner
  talos:reviewed
  talos:test-budget
  talos:observer-findings
  talos:qa-verdict
  talos:blocked-by
  talos:ci-rerun
  talos:review-roles
  talos:forbidden-files-active
  talos:forbidden-files-defaults-replaced
  talos:closing-keyword-unverified
  talos:comment-state-unverified
  talos:marker-authors-unverified
  talos:marker-authors-rejected
  talos:board-unverified
  talos:verify
  talos:runner
  talos:failover
  talos:failover-refused
  talos:usage
  talos:canary-skipped
  talos:worktree-sweep
  talos:checkout
  talos:pr-branch
  talos:spend
  talos:budget
  talos:qa-evidence
  talos:design           # the designer's picture comment on an issue (#1659)
  talos:design-state     # that comment's hidden state, the renderer's input (#1661)
  talos:pm-design        # PM decision on one revision of the issue's proposal
  talos:owner-design     # the request for an owner's design decision; explains, never approves
  talos:queue
  talos:spec
  talos:test-audit
  talos:agent            # last line of a Claude agents dir copy install.sh wrote (#1616)
  talos:killed           # the work of a developer/docs stage killed by a signal was saved (#1682)
)

# Append-only markers: posted only as a new comment (comment-pr), never an
# upsert-pr-comment target, so no later write replaces one; readers take the
# newest. Disjoint from TALOS_MARKERS on purpose.
TALOS_APPEND_MARKERS=(
  talos:rereview         # voids the reviewer's and adversarial's older approvals of a PR (#1714)
)

# ── Branch prefixes ────────────────────────────────────────────────────────
# The conventional prefixes of a pipeline branch `<prefix>/issue-<N>-<slug>`: the
# one list every parser of such a branch reads (the PR-to-issue mapping of
# pipeline-next.py, the queue, the sweep, the worktree and status scripts). A
# developer is told to use `fix/` unless the change is a feature (`feat/`); the
# rest are accepted so a PR on any conventional prefix is still adopted.
# TALOS_BRANCH_PREFIX_ALT is the regex alternation (`fix|feat|...`) and
# TALOS_BRANCH_PREFIX_CSV the comma-joined list, both derived here.
TALOS_BRANCH_PREFIXES=(fix feat refactor chore docs test perf ci build style)
TALOS_BRANCH_PREFIX_ALT="" TALOS_BRANCH_PREFIX_CSV=""
for _talos_bp in "${TALOS_BRANCH_PREFIXES[@]}"; do
  TALOS_BRANCH_PREFIX_ALT="${TALOS_BRANCH_PREFIX_ALT:+$TALOS_BRANCH_PREFIX_ALT|}$_talos_bp"
  TALOS_BRANCH_PREFIX_CSV="${TALOS_BRANCH_PREFIX_CSV:+$TALOS_BRANCH_PREFIX_CSV,}$_talos_bp"
done
unset _talos_bp

# ── talos_contract_check_label_length ────────────────────────────────────
# GitHub rejects label names > 50 chars and descriptions > 100 chars on
# both create and edit (422 "description is too long" / "name is too
# long") -- #250 found `skip-qa`'s description was 105 chars, which made
# bootstrap-labels.sh fail on every real repo while the `gh` stub (which
# accepts any length) let the test suite stay green. This is the one
# place that limit is encoded; tests/test-contract.sh calls it for every
# entry in TALOS_STAGE_LABELS/TALOS_APPROVAL_LABELS/TALOS_MISC_LABELS
# (must pass) and for a synthetic over-long entry (must fail), so a
# future contract edit that regresses this is caught before it reaches
# `gh`.
#
# $1: a "name|color|description" entry, same shape as the *_LABELS
#     arrays. Prints an error and returns 1 if the name is > 50 chars or
#     the description is > 100 chars; silent, returns 0 otherwise.
talos_contract_check_label_length() {
  local entry="$1" name rest desc
  name="${entry%%|*}"; rest="${entry#*|}"
  desc="${rest#*|}"
  if [ "${#name}" -gt 50 ]; then
    echo "label name '$name' is ${#name} chars (GitHub max 50)" >&2
    return 1
  fi
  if [ "${#desc}" -gt 100 ]; then
    echo "label '$name' description is ${#desc} chars (GitHub max 100): $desc" >&2
    return 1
  fi
  return 0
}
