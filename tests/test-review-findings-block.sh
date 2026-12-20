#!/usr/bin/env bash
# test-review-findings-block.sh -- a real defect anywhere in a file the PR
# changes blocks and goes back to the developer; nothing is filed for later.
# Profile text only: no GitHub read, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"

flat() { tr '\n' ' ' < "$TALOS_ROOT/$1" | tr -s ' '; }

for role in reviewer security adversarial; do
  t="$(flat "agents/$role.md")"
  assert_contains "$t" '`Important` = a real defect anywhere in a file the PR changes, on changed lines or not' "AC1 $role: a defect anywhere in a changed file is Important"
  assert_contains "$t" 'On lines the PR did not change its text starts `pre-existing:`' "AC1 $role: unchanged lines are marked pre-existing:"
  assert_contains "$t" '`Nit` = style, wording, naming or test-footprint only' "AC1 $role: what a Nit may be"
  assert_contains "$t" 'a `Nit` never blocks' "AC1 $role: a Nit does not block"
  assert_not_contains "$t" 'PRE-EXISTING:' "AC1 $role: asks for no PRE-EXISTING line"
  assert_not_contains "$t" 'Pre-existing' "AC1 $role: has no Pre-existing tag"
  assert_not_contains "$t" "on the PR's own changed lines" "AC1 $role: no rule limits blocking to the PR's own lines"

  assert_contains "$t" 'a defect in a file the PR does not change never blocks and is never filed' "AC2 $role: outside defects neither block nor get filed"
  assert_contains "$t" '`**Outside this PR:**`' "AC2 $role: outside defects are listed in the comment"

  assert_contains "$t" 'The first review of a PR reads every changed file in full' "AC3 $role: the first review reads whole files"
  assert_contains "$t" 'lists every finding in that one comment' "AC3 $role: and lists every finding at once"
  assert_contains "$t" 'starts its text `missed-earlier:`' "AC3 $role: a late finding on reviewed lines is marked"
  assert_contains "$t" 'A defect this PR causes in another file is `Important`, cited on the changed line that causes it' "AC2 $role: breakage the PR causes elsewhere blocks"
  assert_contains "$t" 'Judge a path with no file at the head (deleted, renamed away, submodule) from the diff' "AC3 $role: a deleted path does not stop the review"
  assert_contains "$t" 'A head commit git lacks ends the stage `BLOCKED: environment:' "AC3 $role: a missing head is an environment fault"
done

for role in security adversarial; do
  assert_contains "$(flat "templates/prompts/$role.md")" 'wrong behaviour anywhere in a file the PR changes' "AC1 $role: the stage prompt's severity line agrees"
done

finish
