#!/usr/bin/env bash
# test-setup-skill-default-branch-1201.sh -- the documented setup one-liner keeps
# a slashed default branch whole (#1201, a pre-existing finding from the #1197
# review).
#
# skills/setup/SKILL.md Step 1 tells the agent to read the default branch with
# `git symbolic-ref refs/remotes/origin/HEAD | sed ...`. The greedy `s|.*/||`
# form cut `refs/remotes/origin/release/v2` down to `v2`, so a repo whose default
# branch contains a slash was set up against a branch that does not exist. The
# scripts/ sites were anchored in #1183 (PR #1197, AC7 of
# tests/test-review-findings-1183.sh); the documented line was out of that spec's
# scope and is fixed here. Pinned by id:
#   AC1  the documented line strips only the refs/remotes/origin/ prefix, and the
#        greedy form is gone from that line
#   AC2  the sed expression taken from that line prints `release/v2` for
#        `refs/remotes/origin/release/v2` and `main` for `refs/remotes/origin/main`
# AC3 is prose (a files-touched scope constraint: no scripts/ change; AC7 of
# tests/test-review-findings-1183.sh keeps pinning those).
# Pure text and sed reads of the repo's own file: no sandbox, no provider call.
set -u
. "$(dirname "$0")/helpers.sh"

SKILL="$TALOS_ROOT/skills/setup/SKILL.md"

# The documented default-branch detection line: the one that reads origin/HEAD.
line="$(grep -F 'symbolic-ref refs/remotes/origin/HEAD' "$SKILL" 2>/dev/null)"
assert_eq "1" "$(printf '%s\n' "$line" | grep -c . )" \
  "AC1 the skill documents exactly one origin/HEAD detection line"

# AC1: the anchored form is present, the greedy one is not.
assert_contains "$line" "sed 's|^refs/remotes/origin/||'" \
  "AC1 the documented line strips only the refs/remotes/origin/ prefix"
assert_eq "" "$(printf '%s\n' "$line" | grep -F "sed 's|.*/||'")" \
  "AC1 the documented line no longer shortens origin/HEAD to its last segment"

# AC2: run the sed expression the line documents, not a copy of it, so the test
# measures what an agent following the skill would type.
sed_expr="$(printf '%s' "$line" | sed -n "s/.*sed '\([^']*\)'.*/\1/p")"
assert_eq "1" "$(printf '%s\n' "$sed_expr" | grep -c .)" \
  "AC2 the documented line carries exactly one sed expression"
assert_eq "release/v2" "$(printf 'refs/remotes/origin/release/v2\n' | sed "$sed_expr")" \
  "AC2 a slashed default branch survives the documented sed"
assert_eq "main" "$(printf 'refs/remotes/origin/main\n' | sed "$sed_expr")" \
  "AC2 a plain default branch survives it too"

finish
