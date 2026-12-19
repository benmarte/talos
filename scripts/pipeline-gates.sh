#!/usr/bin/env bash
# pipeline-gates.sh <pr> [--head <sha>] -- the talos-gates answer (#1589): one
# stdout line and an exit code saying whether a PR holds every stage approval at
# its head. Read-only: it only reads through pipeline-vcs.sh.
#   talos-gates: ok                  (0) every required role's approval is current
#   talos-gates: fail <reasons>      (1) reasons, space-separated, in this order:
#                                        `missing role=<r>` and `stale role=<r>`
#                                        from `check-approval-sha <pr>
#                                        --require-roles --stale-list`, then
#                                        `blocked` when the PR or its issue (the
#                                        `<prefix>/issue-<N>` head branch) has
#                                        pipeline:blocked
#   talos-gates: fail unreadable     (1) anything that cannot be read, never ok
# Approvals earned before commits that only merge the base branch still count:
# check-approval-sha applies the rule `gate merge` applies, with local git, so the
# caller needs the PR head's objects and origin/<base> in the clone.
# --head <sha> judges the approvals against that commit (the sha a status is
# posted on) instead of a fresh read of the PR head.
# .github/workflows/talos-gates.yml posts the answer as the `talos-gates` status.
set -u
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VCS="$SCRIPT_DIR/pipeline-vcs.sh"
# shellcheck source=pipeline-contract.sh
. "$SCRIPT_DIR/pipeline-contract.sh"

_unreadable() {
  echo "pipeline-gates: $1" >&2
  echo "talos-gates: fail unreadable"
  exit 1
}

# _blocked <view-pr|view-issue JSON on stdin>: prints `blocked` when the labels
# hold pipeline:blocked, and for a PR `issue=<N>` from its head branch. Exit 1
# when the JSON does not parse.
_blocked() {
  TALOS_BRANCH_PREFIX_ALT="$TALOS_BRANCH_PREFIX_ALT" python3 -I -c '
import json, os, re, sys
d = json.load(sys.stdin)
if "pipeline:blocked" in [l.get("name") for l in d.get("labels") or []]:
    print("blocked")
m = re.match(r"^(?:" + os.environ["TALOS_BRANCH_PREFIX_ALT"] + r")/issue-([0-9]{1,9})(?:-|$)",
             d.get("headRefName") or "")
if m:
    print("issue=" + m.group(1))'
}

pr="${1:-}"
case "$pr" in '' | *[!0-9]*) _unreadable "usage: pipeline-gates.sh <pr> [--head <sha>]" ;; esac
head_args=()
if [ "$#" -gt 1 ]; then
  [ "$#" -eq 3 ] && [ "$2" = "--head" ] && [[ "$3" =~ ^[0-9a-f]{40}$ ]] \
    || _unreadable "usage: pipeline-gates.sh <pr> [--head <40-hex sha>]"
  head_args=(--head "$3")
fi

ca_out="$(bash "$VCS" check-approval-sha "$pr" --require-roles --stale-list ${head_args[@]+"${head_args[@]}"})"
ca_rc=$?
reasons="$(printf '%s\n' "$ca_out" | sed -n 's/^\(missing role=[a-z]*\).*/\1/p; s/^\(stale role=[a-z]*\).*/\1/p' | awk '!seen[$0]++' | tr '\n' ' ')"
case "$ca_rc" in
  0) grep -qx 'check-approval-sha: all approval labels are current' <<<"$ca_out" \
       || _unreadable "check-approval-sha passed without its pass line" ;;
  1) [ -n "$reasons" ] || _unreadable "check-approval-sha could not read PR #$pr" ;;
  *) _unreadable "check-approval-sha exited $ca_rc" ;;
esac

pr_info="$(bash "$VCS" view-pr "$pr")" && pr_info="$(printf '%s' "$pr_info" | _blocked)" \
  || _unreadable "could not read PR #$pr"
issue="$(printf '%s\n' "$pr_info" | sed -n 's/^issue=//p')"
blocked="$(printf '%s\n' "$pr_info" | grep -x blocked)"
if [ -z "$blocked" ] && [ -n "$issue" ]; then
  blocked="$(bash "$VCS" view-issue "$issue")" && blocked="$(printf '%s' "$blocked" | _blocked)" \
    || _unreadable "could not read issue #$issue"
  blocked="$(printf '%s\n' "$blocked" | grep -x blocked)"
fi
reasons="$reasons${blocked:+blocked }"

if [ -z "$reasons" ]; then
  echo "talos-gates: ok"
  exit 0
fi
echo "talos-gates: fail ${reasons% }"
exit 1
