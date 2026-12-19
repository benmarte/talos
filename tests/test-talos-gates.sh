#!/usr/bin/env bash
# talos-gates: scripts/pipeline-gates.sh answers whether a PR holds every stage
# approval at its head, and .github/workflows/talos-gates.yml posts that answer as
# a `talos-gates` commit status. The gate runs the real pipeline-vcs.sh over the
# gh stub and a real local history (the base-merge rule reads git), so it is
# offline; the workflow is read as text.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs
github_leg gh
GATES="$TALOS_ROOT/scripts/pipeline-gates.sh"
WF="$TALOS_ROOT/.github/workflows/talos-gates.yml"

printf 'a\n' > base.txt; git add base.txt; git commit -q -m base
git update-ref refs/remotes/origin/main HEAD
git checkout -q -b pr
printf 'one\n' > src.js; git add src.js; git commit -q -m one
MARK="$(git rev-parse HEAD)"
printf 'two\n' > src.js; git commit -q -am two
EDIT="$(git rev-parse HEAD)"
git checkout -q -b basebr refs/remotes/origin/main
printf 'b\n' > sib.txt; git add sib.txt; git commit -q -m sibling
git update-ref refs/remotes/origin/main HEAD
git checkout -q pr; git reset -q --hard "$MARK"
git merge -q --no-edit basebr >/dev/null 2>&1
MERGED="$(git rev-parse HEAD)"

# gate <head> <role>=<marker sha>...: labels and markers for those roles; extra
# stub settings come from the caller's environment. OUT, RC.
gate() {
  local head="$1" l="" c="" r lb; shift
  [ -z "${PR_EXTRA_LABEL:-}" ] || l="{\"name\":\"$PR_EXTRA_LABEL\"}"
  for r in "$@"; do
    case "${r%%=*}" in qa) lb=qa:pass ;; reviewer) lb=review:approved ;; security) lb=security:approved ;; docs) lb=docs:done ;; esac
    l="${l:+$l,}{\"name\":\"$lb\"}"
    c="${c:+$c,}{\"body\":\"<!-- talos:approval sha=${r#*=} role=${r%%=*} -->\"}"
  done
  OUT="$(STUB_PR_HEAD_SHA="$head" STUB_PR_LABELS_JSON="[$l]" STUB_PR_COMMENTS_JSON="[$c]" \
    STUB_PR_HEAD_REF_NAME=feat/issue-42-x bash "$GATES" 9 2>"$SANDBOX/g.err")"; RC=$?
}
ALL_AT() { printf 'qa=%s reviewer=%s security=%s docs=%s' "$1" "$1" "$1" "$1"; }

# shellcheck disable=SC2046
gate "$EDIT" $(ALL_AT "$EDIT")
assert_eq "talos-gates: ok|0" "$OUT|$RC" "AC1 every required approval at the head: ok and exit 0"

gate "$EDIT" qa="$EDIT" reviewer="$EDIT" docs="$EDIT"
assert_eq "talos-gates: fail missing role=security|1" "$OUT|$RC" "AC2 no security approval: fail missing role=security and exit 1"
gate "$EDIT" qa="$EDIT" reviewer="$MARK" security="$EDIT" docs="$EDIT"
assert_eq "talos-gates: fail stale role=reviewer|1" "$OUT|$RC" "AC2 reviewer approved before the last code commit: fail stale role=reviewer"

# shellcheck disable=SC2046
gate "$MERGED" $(ALL_AT "$MARK")
assert_eq "talos-gates: ok|0" "$OUT|$RC" "AC3 only a base merge after the approvals: ok"

# shellcheck disable=SC2046
PR_EXTRA_LABEL=pipeline:blocked gate "$EDIT" $(ALL_AT "$EDIT")
assert_eq "talos-gates: fail blocked|1" "$OUT|$RC" "AC4 the PR carries pipeline:blocked: fail blocked"
# shellcheck disable=SC2046
STUB_ISSUE_LABELS_JSON='[{"name":"pipeline:blocked"}]' gate "$EDIT" $(ALL_AT "$EDIT")
assert_eq "talos-gates: fail blocked|1" "$OUT|$RC" "AC4 the issue carries pipeline:blocked: fail blocked"
# shellcheck disable=SC2046
STUB_GH_API_FAIL=pr gate "$EDIT" $(ALL_AT "$EDIT")
assert_eq "talos-gates: fail unreadable|1" "$OUT|$RC" "AC4 the PR read fails: fail unreadable and exit 1"
# shellcheck disable=SC2046
STUB_ISSUE_LABELS_JSON='{' gate "$EDIT" $(ALL_AT "$EDIT")
assert_eq "talos-gates: fail unreadable|1" "$OUT|$RC" "AC4 the issue read fails: fail unreadable and exit 1"
OUT="$(bash "$GATES" 9x 2>/dev/null)"; RC=$?
assert_eq "talos-gates: fail unreadable|1" "$OUT|$RC" "AC4 a PR number that is not one: fail unreadable"

# wf_faults <file>: one word per broken safety property, empty when all hold.
wf_faults() {
  local t; t="$(sed 's/[[:space:]]*#.*//' "$1" 2>/dev/null)" || { echo unreadable; return; }
  grep -Eq '^[[:space:]]*pull_request_target:' <<<"$t" || echo no-target
  grep -Eq '^[[:space:]]*pull_request:' <<<"$t" && echo pull-request
  grep -Eq '^[[:space:]]*ref:.*(pull_request|head|refs/pull)' <<<"$t" && echo checks-out-head
  grep -Eq 'git[[:space:]]+(checkout|switch|worktree|reset|merge)' <<<"$t" && echo git-checkout
  grep -Eq '^[[:space:]]*statuses:[[:space:]]*write' <<<"$t" || echo no-statuses-write
  grep -Eq '^[[:space:]]*(contents|pull-requests):[[:space:]]*write|write-all' <<<"$t" && echo write-perm
  grep -Eq 'context=talos-gates' <<<"$t" || echo no-context
  grep -Eq '^[[:space:]]*if:[[:space:]]*github\.event\.pull_request\.head\.repo\.full_name[[:space:]]*==[[:space:]]*github\.repository[[:space:]]*$' <<<"$t" || echo posts-for-forks
  awk '/state=pending/ && !p {p=NR} /git[[:space:]]+fetch/ && !f {f=NR} END {exit !(p && f && p < f)}' <<<"$t" || echo late-pending
  grep -Eq '^[[:space:]]*if:[[:space:]]*failure\(\)' <<<"$t" || echo no-failure-post
  # A job's check run is named by its name: (else its id); one named talos-gates
  # that ends skipped would satisfy a required talos-gates status.
  awk '/^jobs:/ {j=1; next} j && /^[^ ]/ {j=0} j && /^  [^ ].*:$/ {if (id != "") print (nm != "" ? nm : id); id=$1; sub(/:$/, "", id); nm=""}
    j && /^    name:/ {nm=$0; sub(/^    name:[[:space:]]*/, "", nm); gsub(/["\047]|[[:space:]]+$/, "", nm)}
    END {if (id != "") print (nm != "" ? nm : id)}' <<<"$t" | grep -qx 'talos-gates' && echo check-run-named-context
}
assert_eq "" "$(wf_faults "$WF")" "AC5 the workflow: pull_request_target only, no PR head checkout, statuses write only, context talos-gates"
FIX="$SANDBOX/wf.yml"
for bad in 's/pull_request_target:/pull_request:/' 's/statuses: write/statuses: read/' \
  's/contents: read/contents: write/' 's/context=talos-gates/context=x/' \
  's|persist-credentials: false|ref: ${{ github.event.pull_request.head.sha }}|' \
  's/full_name == github.repository/full_name != github.repository/' \
  's/state=pending/state=success/' 's/if: failure()/if: success()/' \
  '/^    name: talos-gates judge$/d' 's/name: talos-gates judge/name: talos-gates/'; do
  sed "$bad" "$WF" > "$FIX"
  [ -n "$(wf_faults "$FIX")" ] && pass "AC5 control: $bad is caught" || fail "AC5 control: $bad is caught" "no fault"
done

finish
