#!/usr/bin/env bash
# test-class-fix-prompts.sh -- a fix covers the whole defect class: the
# validator and PM search for every other site of a defect pattern, and the
# reviewer blocks a PR that leaves the same defect at a sibling as an
# `incomplete fix`, even in a file the PR has not changed yet. Profile text only:
# no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"

flat() { tr '\n' ' ' < "$TALOS_ROOT/agents/$1.md" | tr -s ' '; }
PM="$(flat pm)"; VAL="$(flat validator)"; REV="$(flat reviewer)"

assert_contains "$PM" '**Same defect elsewhere**' "AC1 pm names the Same defect elsewhere rule"
assert_contains "$PM" 'search for every other site of it' "AC1 pm searches for every other site of the pattern"
assert_contains "$PM" 'cover each one or name why it is out of scope' "AC1 pm covers each site or names why it is out of scope"

assert_contains "$VAL" 'a `Same defect elsewhere:` line' "AC2 validator verdict carries a Same defect elsewhere line"
assert_contains "$VAL" 'every provider package: `internal/ghvcs`, `internal/glvcs`, `internal/azvcs` and `internal/filevcs`' "AC2 validator searches every provider package"

assert_contains "$REV" 'its text starts `incomplete fix:`' "AC3 reviewer tags the finding incomplete fix"
assert_contains "$REV" 'is `Important` even in a file the PR does not change yet' "AC3 reviewer makes a sibling with the same defect Important, not Outside this PR"
assert_contains "$REV" 'unless the spec names why it is out of scope' "AC3 reviewer exempts a sibling the spec names as out of scope"

finish
