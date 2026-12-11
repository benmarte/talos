#!/usr/bin/env bash
# Skill precedence across role/agent, repo and global scopes (#1356).
# A duplicate name resolves to exactly one skill: role > repo > global, never a
# merge.
set -u
. "$(dirname "$0")/helpers.sh"

make_sandbox

SKILLS="$TALOS_ROOT/scripts/pipeline-skills.sh"
AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
GLOBAL="$HOME/.talos"
ROLE="developer"

mk_skill() {  # <skills-root> <name>
  mkdir -p "$1/$2"
  printf -- '---\nname: %s\ndescription: fixture\n---\n' "$2" > "$1/$2/SKILL.md"
}

# ── AC1: role > repo > global, first candidate wins ───────────────────────────
mk_skill "$PWD/agents/$ROLE/skills" shared
mk_skill "$PWD/skills" shared
mk_skill "$GLOBAL/skills" shared


out="$(bash "$SKILLS" resolve "$ROLE" shared)"; rc=$?
assert_eq "0" "$rc" "AC1 resolve exits 0 with all three scopes present"
assert_eq "skill=shared scope=role path=$PWD/agents/$ROLE/skills/shared/SKILL.md" "$out" \
  "AC1 with all three scopes the role-scoped skill wins"

mv "$PWD/agents" "$PWD/agents.off"
out="$(bash "$SKILLS" resolve "$ROLE" shared)"; rc=$?
assert_eq "0" "$rc" "AC1 resolve exits 0 with repo and global present"
assert_eq "skill=shared scope=repo path=$PWD/skills/shared/SKILL.md" "$out" \
  "AC1 with role absent repo beats global"

mv "$PWD/skills" "$PWD/skills.off"
out="$(bash "$SKILLS" resolve "$ROLE" shared)"; rc=$?
assert_eq "0" "$rc" "AC1 resolve exits 0 with only global present"
assert_eq "skill=shared scope=global path=$GLOBAL/skills/shared/SKILL.md" "$out" \
  "AC1 with only global present global wins"

# ── AC2: the winner is visible, and a duplicate is one line ───────────────────
mk_skill "$PWD/agents/$ROLE/skills" shared
mk_skill "$PWD/skills" shared
out="$(bash "$AGENT" --resolve-skills "$ROLE")"; rc=$?
assert_eq "0" "$rc" "AC2 --resolve-skills exits 0"
assert_contains "$out" "skill=shared scope=role path=$PWD/agents/$ROLE/skills/shared/SKILL.md" \
  "AC2 --resolve-skills prints the winning scope and path"
assert_eq "1" "$(printf '%s\n' "$out" | grep -c '^skill=shared ')" \
  "AC2 a name in two scopes appears exactly once"

# ── AC3: unsafe names exit 2 before any path is built ─────────────────────────
out="$(bash "$SKILLS" resolve ../escape shared 2>/dev/null)"; rc=$?
assert_eq "2" "$rc" "AC3 an invalid role name exits 2"
assert_eq "" "$out" "AC3 an invalid role name prints no path"

out="$(bash "$SKILLS" resolve "$ROLE" ../escape 2>/dev/null)"; rc=$?
assert_eq "2" "$rc" "AC3 an invalid skill name exits 2"
assert_eq "" "$out" "AC3 an invalid skill name prints no path"

out="$(bash "$AGENT" --resolve-skills ../escape 2>/dev/null)"; rc=$?
assert_eq "2" "$rc" "AC3 --resolve-skills rejects an invalid role"
assert_eq "" "$out" "AC3 --resolve-skills prints no path for an invalid role"

finish
