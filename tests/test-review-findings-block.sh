#!/usr/bin/env bash
# test-review-findings-block.sh -- a real defect in the change's reach blocks and
# goes back to the developer; an old defect outside it is listed, never filed.
# Profile text only: no GitHub read, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"

flat() { tr '\n' ' ' < "$TALOS_ROOT/$1" | tr -s ' '; }

for role in reviewer security adversarial; do
  t="$(flat "agents/$role.md")"
  assert_contains "$t" "The change's reach is" "AC1 $role: defines the change's reach"
  assert_contains "$t" 'the functions or blocks holding a changed line' "AC1 $role: reach holds the changed functions"
  assert_contains "$t" 'every function they call inside the repository, followed through until the call leaves the repository' "AC1 $role: reach follows the calls"
  assert_contains "$t" 'the direct callers of each changed function' "AC1 $role: reach holds the direct callers"
  assert_contains "$t" 'A changed config key, verb or prompt also reaches the code that reads it' "AC1 $role: reach holds the readers of a changed key"
  assert_contains "$t" "\`Important\` = a real defect in the change's reach, on changed lines or not" "AC1 $role: a defect in the reach is Important"
  assert_not_contains "$t" 'a real defect anywhere in a file the PR changes' "AC1 $role: no longer blocks on the whole file"
  assert_contains "$t" 'On lines the PR did not change its text starts `pre-existing:`' "AC1 $role: unchanged lines are marked pre-existing:"
  assert_contains "$t" '`Nit` = style, wording, naming or test-footprint only' "AC1 $role: what a Nit may be"
  assert_contains "$t" 'a `Nit` never blocks' "AC1 $role: a Nit does not block"
  assert_not_contains "$t" 'PRE-EXISTING:' "AC1 $role: asks for no PRE-EXISTING line"
  assert_not_contains "$t" 'Pre-existing' "AC1 $role: has no Pre-existing tag"
  assert_not_contains "$t" "on the PR's own changed lines" "AC1 $role: no rule limits blocking to the PR's own lines"

  assert_contains "$t" "an old defect in a changed file outside the change's reach never blocks and is never filed" "AC2 $role: outside defects neither block nor get filed"
  assert_contains "$t" '`**Outside this PR:**`' "AC2 $role: outside defects are listed in the comment"

  assert_contains "$t" "The first review of a PR reads every function in the change's reach at the head" "AC3 $role: the first review reads the whole reach"
  assert_not_contains "$t" 'reads every changed file in full' "AC3 $role: no longer reads whole files"
  assert_contains "$t" 'lists every finding in that one comment' "AC3 $role: and lists every finding at once"
  assert_contains "$t" 'starts its text `missed-earlier:`' "AC3 $role: a late finding on reviewed lines is marked"
  assert_contains "$t" 'A defect this PR causes in another file is `Important`, cited on the changed line that causes it' "AC2 $role: breakage the PR causes elsewhere blocks"
  assert_contains "$t" 'Judge a path with no file at the head (deleted, renamed away, submodule) from the diff' "AC3 $role: a deleted path does not stop the review"
  assert_contains "$t" 'A head commit git lacks ends the stage `BLOCKED: environment:' "AC3 $role: a missing head is an environment fault"
done

for role in security adversarial; do
  p="$(flat "templates/prompts/$role.md")"
  assert_contains "$p" "wrong behaviour in the change's reach" "AC4 $role: the stage prompt's severity line names the reach"
  assert_contains "$p" 'their direct callers' "AC4 $role: and spells the reach out"
  assert_not_contains "$p" 'wrong behaviour anywhere in a file the PR changes' "AC4 $role: not the whole-file wording"
done

finish
