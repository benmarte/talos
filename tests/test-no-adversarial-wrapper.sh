#!/usr/bin/env bash
# test-no-adversarial-wrapper.sh -- the adversarial-stage custom-runner wrapper
# under tools/ is gone, and docs/reference.md shows the native
# `agents.roles.adversarial.profile` setup (#1214) instead (#1245).
#
# The wrapper's name is built from two parts below, so this file never
# contains it and cannot match itself once committed.
set -u
. "$(dirname "$0")/helpers.sh"

NEEDLE="adversarial-""opus"

# ── AC1: the wrapper, tools/ and every reference to it are gone ──────────────
assert_file_absent "$TALOS_ROOT/tools/$NEEDLE.sh" "AC1 tools/$NEEDLE.sh does not exist"
assert_eq "" "$(git -C "$TALOS_ROOT" ls-files -- tools)" "AC1 tools/ has no tracked file"

# The released sections of CHANGELOG.md (from the first `## [<version>]`
# heading after `## [Unreleased]` down) are history and may name it.
unreleased_changelog() {
  awk '/^## \[Unreleased\]/ { seen = 1; print; next }
       seen && /^## \[/ { exit }
       { print }' "$TALOS_ROOT/CHANGELOG.md"
}

hits=""
while IFS= read -r -d '' path; do
  f="$TALOS_ROOT/$path"
  [ -f "$f" ] || continue   # listed but deleted in the work tree
  if [ "$path" = "CHANGELOG.md" ]; then
    unreleased_changelog | grep -q -F -- "$NEEDLE" && hits="$hits $path"
  elif grep -q -I -F -- "$NEEDLE" "$f"; then
    hits="$hits $path"
  fi
done < <(git -C "$TALOS_ROOT" ls-files -z)
assert_eq "" "$hits" "AC1 no tracked file names the wrapper outside released CHANGELOG sections"

# ── AC2: the adversarial-backend docs use roles.adversarial.profile ─────────
section=$(awk '/^### Local models and a second backend/ { on = 1; print; next }
               on && /^##/ { exit }
               on { print }' "$TALOS_ROOT/docs/reference.md")
assert_contains "$section" "### Local models and a second backend" "AC2 the section exists"
assert_contains "$section" '"roles": { "adversarial": { "profile": "claude"' \
  "AC2 the section has a \"profile\": \"claude\" example under roles.adversarial"
assert_contains "$section" '](#profiles)' "AC2 the section links to the Profiles section"
assert_not_contains "$section" 'runner_cmd": "sh tools/' "AC2 the section no longer wires a tools/ wrapper"

finish
