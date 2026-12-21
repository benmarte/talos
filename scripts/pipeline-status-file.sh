#!/usr/bin/env bash
# pipeline-status-file.sh -- `collect`: the normalised run state as JSON.
#
# Usage: pipeline-status-file.sh collect [--issue <N>]
#
# --issue <N> (#1038) scopes the per-PR reads to the PR(s) of issue N and adds
# "scope": N to the JSON: `talos.sh next --issue N` needs nothing else. #1208
# scoped the list reads to it too: the open-issue list is not paged at all, one
# `list-issues --issue <N>` carries the issue's labels and its assignees, and
# `list-needs-owner --issue <N>` answers its owner state, so a scoped pass costs
# the same whether the repo has 10 open issues or 3000. A provider without those
# two scoped reads falls back to the bulk lists, same answer and all.
# A collect is one pass: it exports TALOS_PASS_CACHE
# (pipeline-vcs.sh, "Per-pass read cache") so each pulls/<n>, /user and comments
# read is made once, and takes each PR's head and draft state from the list-prs
# item when it carries them (headRefOid, isDraft) instead of one pr-head and one
# pr-is-draft call per PR. A failed read names itself in the file named by
# TALOS_STATE_DETAIL_FILE (`<read>:<cause>`), which talos.sh puts on its stop line.
#
# The GitHub (or other provider) state as one JSON object on stdout, from read
# verbs of pipeline-vcs.sh only: no worktree, commit, push, label or comment.
# `talos.sh state` and `talos.sh next` consume it (#470), and `talos.sh run`
# reads its `inflight` list. (Until #550 this script also maintained the tracked
# status file and its Resume block; that is gone -- a new session resumes from
# `talos.sh state`, and the name stays only because callers know it.)
#
# Output: {"prs": [...], "pr_total": n, "ignored": n, "blocked": [...],
# "queued": [...], "held": [...], "inflight": [...], "owners": [...],
# "capped": [...]}
#   prs       the open pipeline PRs, ascending, each {n, issue, head, owner, stage},
#             plus `handoff_due`: true on a `human-merge` PR without
#             pipeline:approved (not yet handed off, so not parked, #1166).
#             A pipeline PR has a head branch matching ^<prefix>/issue-<digits>
#             (-|$) (prefix: TALOS_BRANCH_PREFIXES of pipeline-contract.sh), baseRefName equal to the base branch, and either a Talos label
#             (exactly a name in the stage or approval lists of pipeline-contract.sh)
#             or a listing that says isCrossRepository is false: a fork PR cannot
#             claim a pipeline slot by its branch name. Only the lowest-numbered PRs
#             are looked up (pr-head, check-approval-sha, pr-is-draft,
#             pr-checks-required), plus every higher one that carries the approval
#             label of every enabled role (and neither pipeline:blocked nor
#             pipeline:needs-owner), so 300 PRs cost the same reads as 40.
#             stage comes from pipeline-next.py, first match wins. With the QA
#             pre-CI gate on (`pipeline-draft-check.sh ready-gate` = qa-local,
#             passed as --ready-gate, #535) a draft PR routes qa last. With
#             roles.fix_on_first_findings (#833, --fix-on-first-findings true) a
#             ready PR does too: docs, reviewer, security, adversarial, then qa.
#             With roles.required_when (#835, --required-when yes) each PR's
#             review roles are narrowed by `pipeline-vcs.sh required-roles`; --roles
#             still lists every enabled role, qa and docs are never gated.
#   ignored   open PRs with a pipeline-style branch and no Talos label, from a fork
#   blocked   [["PR"|"issue", n], ...] carrying pipeline:blocked
#   queued    open issues labelled pipeline:ready, p0 p1 p2 unlabelled, then number
#   held      the queued ones that also carry pipeline:needs-owner
#   inflight  (#519) the issues `talos.sh run` resumes mid-state-machine: labelled
#             pipeline:confirmed or pipeline:dev, not in
#             `queued`, not blocked or needs-owner, and with no open pipeline PR
#             (the PR side owns that work; a stale pipeline:dev beside an open PR
#             must never re-dispatch a developer)
#   owners    list-needs-owner --json items {n, status, question}, or null when the
#             provider has no such verb; status is answered|unanswered|unverified.
#             On a scoped collect it holds issue N's own entry, or is empty when N
#             carries no pipeline:needs-owner (#1208) -- the label was read with N,
#             so there is nothing left for the provider to answer.
#   capped    the list verbs whose result was capped
#   me, theirs, unassigned   (#560, #949) only while multi-user claiming is on
#             (issues.claim, an issues.assignee other than none, and a
#             resolvable identity; see talos_claim_resolve): `me` is the
#             operator's login, `theirs` the other operators' items, each
#             {kind: "issue"|"PR", n, issue, owner} -- an open issue assigned
#             to someone else, or a pipeline PR whose issue is -- and
#             `unassigned` the issues with no assignee that carry a Talos label
#             or an open pipeline PR: never routed and never claimed by `next`
#             (`talos.sh claim <N>` takes one). Everything above is then the
#             operator's own: the theirs and unassigned items are left out of
#             prs, blocked, queued, held, inflight and owners, and their PRs
#             cost no per-PR read. One bulk
#             `list-assignees` read; exit 2 (file mode) keeps the unfiltered
#             state, any other failure fails the run.
#   sprint    (#1136) only with a board (board.enabled not false,
#             board.project_number set) on an unscoped collect, for
#             `state --summary` or under issues.prefer_current_sprint:
#             {current: [n], prefer: bool, unroutable: [{n, why, owner}]};
#             `current` the open issues of the iteration covering today
#             (`list-sprint`), `why` of theirs | unassigned, no-label. A failed
#             or unsupported list-sprint leaves the key out and fails nothing.
#
# Fail closed: list-prs, list-issues, pr-head, check-approval-sha or
# list-needs-owner exiting non-zero (list-needs-owner exit 2, an unsupported
# provider, excepted) exits 1 with no JSON. The whole read phase has a deadline
# (120 s; TALOS_STATUS_READ_DEADLINE overrides it, 1..3600): a read verb still
# running when it passes is killed and the run fails. INT, TERM or HUP kills the
# running read verb's process group before the script exits. Every python is
# `python3 -I`.
#
# Exit codes: 0 done; 1 usage, config or read failure (nothing on stdout); 7 a
# read verb met the provider's rate limit (#1004): one `rate-limited reset=<epoch>`
# line on stderr, nothing on stdout (talos.sh turns it into a wait).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
  # cfg() (#169): config lookups from a per-invocation cache.
  # shellcheck disable=SC1091
  . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
else
  # No per-call fallback (#440): it ran pipeline-config.sh under 2>/dev/null
  # inside $(...), so a broken defaults table (exit 3) would read as "role off".
  echo "talos: pipeline-cfg-cache.sh missing; reinstall Talos" >&2
  exit 1
fi

# The Talos label list (#454): a PR counts as the pipeline's when it carries a
# label named in the contract, not one that merely starts `pipeline:`. A missing
# file leaves the arrays unset; collect then fails the read.
if [ -f "$SCRIPT_DIR/pipeline-contract.sh" ]; then
  # shellcheck disable=SC1091
  . "$SCRIPT_DIR/pipeline-contract.sh"
fi

_sf_err() { echo "pipeline-status-file: $*" >&2; }

# `collect --issue <N>` (#1038) is the scoped read: the list reads, and the per-PR
# reads of issue N's own PR only. Any other argument is usage.
_sf_scope=""
if [ "${1:-}" = "collect" ] && [ "$#" -eq 1 ]; then
  :
elif [ "${1:-}" = "collect" ] && [ "${2:-}" = "--issue" ] && [ "$#" -eq 3 ] && [[ "${3:-}" =~ ^[0-9]{1,9}$ ]]; then
  _sf_scope="$3"
else
  echo "usage: pipeline-status-file.sh collect" >&2
  exit 1
fi

# pipeline-next.py (#557) does the reading: the PR list, the issue queue, the
# stage of every open pipeline PR. A missing module fails closed: no stage is
# ever guessed, the run stops.
if [ ! -r "$SCRIPT_DIR/pipeline-next.py" ]; then
  echo "talos: pipeline-next.py missing; reinstall Talos" >&2
  exit 1
fi

# _sf_role_on KEY: the table default decides: enabled when not false (default
# true) / true (default false).
_sf_role_on() {
  local v
  v="$(cfg "$1" | tr '[:upper:]' '[:lower:]')"
  if [ "$(_talos_default "$1")" = "true" ]; then [ "$v" != "false" ]; else [ "$v" = "true" ]; fi
}

BASE_BRANCH="$(cfg base_branch 2>/dev/null)"
if [ -z "$BASE_BRANCH" ]; then
  BASE_BRANCH="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|^refs/remotes/origin/||')"
fi
[ -z "$BASE_BRANCH" ] && BASE_BRANCH="main"

roles="" auto="true" checks="no" draft="false" ready_gate="off" queue_ci="pr" fix_first="false" talos_labels=""
# Names only (entries are name|color|description), comma-joined; no name has a comma.
for e in ${TALOS_STAGE_LABELS[@]+"${TALOS_STAGE_LABELS[@]}"} ${TALOS_APPROVAL_LABELS[@]+"${TALOS_APPROVAL_LABELS[@]}"}; do
  talos_labels="${talos_labels}${e%%|*},"
done
if [ -z "$talos_labels" ]; then
  _sf_err "pipeline-contract.sh is missing or lists no labels; reinstall Talos"
  exit 1
fi
_sf_role_on roles.qa && roles="${roles}qa,"
_sf_role_on roles.docs && roles="${roles}docs,"
_sf_role_on roles.reviewer && roles="${roles}reviewer,"
_sf_role_on roles.security && roles="${roles}security,"
_sf_role_on roles.adversarial && roles="${roles}adversarial,"
[ "$(cfg merge.auto | tr '[:upper:]' '[:lower:]')" = "false" ] && auto="false"
[ -n "$(cfg merge.required_checks | tr -d '[:space:]')" ] && checks="yes"
# The same effective value Step 0 uses (#435): default true, false on github-api/file.
[ "$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" resolve 2>/dev/null)" = "true" ] && draft="true"
# The QA pre-CI gate (#535), from its one resolver; anything but qa-local is off.
[ "$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" ready-gate 2>/dev/null)" = "qa-local" ] && ready_gate="qa-local"
# The queue's candidate CI mode (#1081): `candidate` routes a draft PR with every approval current to
# the merge gate (the queue merges it) instead of the ready-pr wait.
[ "$(bash "$SCRIPT_DIR/pipeline-draft-check.sh" queue-ci 2>/dev/null)" = "candidate" ] && queue_ci="candidate"
# roles.fix_on_first_findings (#833, default false): qa is routed after the review roles.
_sf_role_on roles.fix_on_first_findings && fix_first="true"
# roles.required_when (#835): only whether the key is set; next asks the one
# resolver (`pipeline-vcs.sh required-roles`) per PR. An unreadable config
# reads as set, so next asks and the verb answers config-invalid (every role).
required_when="no"
_sf_rw="$(bash "$SCRIPT_DIR/pipeline-config.sh" roles.required_when 2>/dev/null)" || _sf_rw='"unreadable"'
case "$_sf_rw" in '' | '{}' | null) ;; *) required_when="yes" ;; esac

# A signal that reaches only this bash waits for the read phase to finish (bash
# runs its trap after the foreground command), bounded by the read deadline; one
# that reaches python3 stops the running read verb first (pipeline-next.py's handler).
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 131' QUIT
trap 'exit 143' TERM

# The repo, resolved once per pass (#1037), before the first verb below: with
# vcs.repo and PIPELINE_REPO unset, every verb process would derive it again. One
# resolve-repo (the origin remote, the API only for a remote that does not parse)
# is exported as PIPELINE_REPO and the verbs this pass starts inherit it. A failed
# resolve leaves them to derive it themselves, as before.
sf_repo="$(cfg vcs.repo)"
if [ -z "$sf_repo" ]; then
  sf_repo="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" resolve-repo 2>/dev/null </dev/null)" || sf_repo=""
  [ -z "$sf_repo" ] || export PIPELINE_REPO="$sf_repo"
fi

# The pass cache (#1038, see "Per-pass read cache" in pipeline-vcs.sh): this
# collect is one pass, so every pulls/<n>, /user and comments read below it
# (the operator's login included) happens once, however many verbs ask. Removed
# on every way out; no directory means no cache, as before.
_sf_pass="$(mktemp -d "${TMPDIR:-/tmp}/talos-pass.XXXXXX" 2>/dev/null)" || _sf_pass=""
if [ -n "$_sf_pass" ] && [ -d "$_sf_pass" ]; then
  _talos_on_exit 'rm -rf "${_sf_pass:?}"'   # the registry of pipeline-cfg-cache.sh: a raw trap would replace its cleanup
  printf '%s' "$$" > "$_sf_pass/owner" && export TALOS_PASS_CACHE="$_sf_pass"
  # The login a `current-user` lookup above this pass already read (#1592,
  # talos_claim_resolve, the claim it resolved): the pass's /user answer.
  case "${TALOS_CURRENT_USER:-}" in
    '' | *[!A-Za-z0-9._@-]*) ;;
    *) [ "${TALOS_CLAIM_STATE:-}" != "on:$TALOS_CURRENT_USER" ] ||
         printf '%s\n' "$TALOS_CURRENT_USER" > "$_sf_pass/user" ;;
  esac
fi

# The operator (#560): with claiming on, collect keeps to the operator's issues.
# Empty when issues.claim is false, issues.assignee is none or no identity
# resolves, and collect then reads no assignee at all.
me=""
talos_claim_resolve
case "${TALOS_CLAIM_STATE:-}" in on:?*) me="${TALOS_CLAIM_STATE#on:}" ;; esac
# A failed `current-user` lookup (#1605): whose issues is unknown, so fail
# rather than read everyone's.
if [ "${TALOS_CLAIM_STATE:-}" = "off:identity-failed" ]; then
  [ -z "${TALOS_STATE_DETAIL_FILE:-}" ] || printf 'current-user:failed\n' > "$TALOS_STATE_DETAIL_FILE"
  _sf_err "current-user lookup failed: the operator's issues are unknown"
  exit 1
fi

# The sprint (#1136): the board is read only when someone will use the answer,
# `talos.sh state --summary` (TALOS_SPRINT_CALLER=summary) or
# issues.prefer_current_sprint, and never on an --issue scoped collect.
sprint="" prefer="false"
[ "$(cfg issues.prefer_current_sprint | tr '[:upper:]' '[:lower:]')" = "true" ] && prefer="true"
if [ -z "$_sf_scope" ] && { [ "$prefer" = "true" ] || [ "${TALOS_SPRINT_CALLER:-}" = "summary" ]; } \
   && [ "$(cfg board.enabled | tr '[:upper:]' '[:lower:]')" != "false" ] && [ -n "$(cfg board.project_number)" ]; then
  sprint="yes"
fi

# design.approval: owner (#1660) counts only with the designer role on.
design_owner=""
if _sf_role_on roles.designer && [ "$(cfg design.approval)" = "owner" ]; then design_owner="owner"; fi

python3 -I "$SCRIPT_DIR/pipeline-next.py" collect \
  ${_sf_scope:+--issue "$_sf_scope"} \
  ${design_owner:+--design-approval "$design_owner"} \
  ${sprint:+--sprint "$sprint" --prefer-sprint "$prefer"} \
  --vcs "$SCRIPT_DIR/pipeline-vcs.sh" --roles "$roles" --me "$me" \
  --merge-auto "$auto" --required-checks "$checks" --pr-draft "$draft" --ready-gate "$ready_gate" --queue-ci "$queue_ci" --fix-on-first-findings "$fix_first" --required-when "$required_when" \
  --talos-labels "$talos_labels" --branch-prefixes "${TALOS_BRANCH_PREFIX_CSV:-}" --base-branch "$BASE_BRANCH" \
  --meta "$SCRIPT_DIR/pipeline-meta.sh" --repo "$sf_repo" </dev/null
