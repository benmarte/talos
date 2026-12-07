#!/usr/bin/env bash
# tests/test-profile-roles-merge.sh -- an active profile's agents.roles merge
# role by role and key by key over the base roles (#1215, option A), instead of
# replacing them whole: a dict role value in the profile merges key by key (the
# profile wins per key), null drops the base entry for that role, any other
# value replaces that role's entry, roles the profile does not name keep their
# base entry, and "roles": {} clears nothing. A profile defined in the user
# file can no longer silently discard a repo's committed agents.roles entries.
#
# Follows tests/test-llm-profiles.sh: stub runners and a copy of scripts/ in a
# sandbox. Repo layer = talos.pipeline.json in the checkout, user layer = the
# talos.pipeline.json under TALOS_HOME. Assertions read the key/value columns
# of `--show agents.roles`, not the layer column (a profile-merged value keeps
# its file-layer attribution -- out of scope here).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

INST="$SANDBOX/inst"
mkdir -p "$INST"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"
cp -R "$TALOS_ROOT/agents" "$INST/agents"
CONFIG="$INST/scripts/pipeline-config.sh"
printf '#!/usr/bin/env bash\nexit 2\n' > "$INST/scripts/pipeline-worktree.sh"

USERHOME="$SANDBOX/userhome"
mkdir -p "$USERHOME"

reset() {
  rm -rf "${SANDBOX:?}/.talos" talos.pipeline.json "${USERHOME:?}/talos.pipeline.json"
  unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE
}
set_repo() { printf '%s\n' "$1" > talos.pipeline.json; }
set_user() { printf '%s\n' "$1" > "$USERHOME/talos.pipeline.json"; }
# show_roles [ENV=val...]: the `--show agents.roles` rows, user layer from
# USERHOME; extra assignments go through env (a VAR=x function call would leak
# the variable into this shell).
show_roles() {
  env TALOS_HOME="$USERHOME" "$@" bash "$CONFIG" --show agents.roles 2>/dev/null
}
# role_val <key> <rows>: the value column of exactly that --show row ("" absent).
role_val() { awk -F'\t' -v k="$1" '$1 == k { print $2 }' <<<"$2"; }
# assert_no_rows <pattern> <rows> <label>: no row matches the grep pattern.
assert_no_rows() {
  if grep -q "$1" <<<"$2"; then
    fail "$3" "found: $(grep "$1" <<<"$2" | head -n 2)"
  else
    pass "$3"
  fi
}

# A repo that commits role entries the profile never mentions, and a user-file
# profile that names only `security` -- the issue's cross-layer shape.
REPO_BASE='{"agents": {"roles": {"qa": {"claude_allowed_tools": ["Bash(make e2e:*)"]}, "developer": {"model": "sonnet"}}}}'
USER_CLAUDE='{"agents": {"profiles": {"claude": {"mode": "native", "roles": {"security": {"model": "opus"}}}}}}'

# ── AC1: cross-role survival ─────────────────────────────────────────────────
reset
set_repo "$REPO_BASE"
set_user "$USER_CLAUDE"
rows="$(show_roles TALOS_PROFILE=claude)"
assert_eq "Bash(make e2e:*)" "$(role_val agents.roles.qa.claude_allowed_tools "$rows")" \
  "AC1 a user profile naming only security keeps the repo's roles.qa.claude_allowed_tools"
assert_eq "sonnet" "$(role_val agents.roles.developer.model "$rows")" \
  "AC1 and the repo's roles.developer.model survives"
assert_eq "opus" "$(role_val agents.roles.security.model "$rows")" \
  "AC1 the profile's own role is present too"

# ── AC2: key-by-key inside one role ─────────────────────────────────────────
reset
set_repo "$REPO_BASE"
set_user '{"agents": {"profiles": {"claude": {"mode": "native", "roles": {"security": {"model": "opus"}, "qa": {"model": "opus-max"}}}}}}'
rows="$(show_roles TALOS_PROFILE=claude)"
assert_eq "opus-max" "$(role_val agents.roles.qa.model "$rows")" \
  "AC2 the profile's roles.qa.model applies inside the base qa role"
assert_eq "Bash(make e2e:*)" "$(role_val agents.roles.qa.claude_allowed_tools "$rows")" \
  "AC2 and the base qa.claude_allowed_tools survives key by key"

# ── AC3: the profile key still wins ──────────────────────────────────────────
reset
set_repo '{"agents": {"roles": {"security": {"model": "haiku"}}}}'
set_user "$USER_CLAUDE"
assert_eq "opus" "$(role_val agents.roles.security.model "$(show_roles TALOS_PROFILE=claude)")" \
  "AC3 the profile's roles.security.model wins over the same base key"

# ── AC4: null drops a role ───────────────────────────────────────────────────
reset
set_repo "$REPO_BASE"
set_user '{"agents": {"profiles": {"claude": {"mode": "native", "roles": {"security": {"model": "opus"}, "qa": null}}}}}'
rows="$(show_roles TALOS_PROFILE=claude)"
assert_no_rows '^agents\.roles\.qa\.' "$rows" \
  "AC4 a profile setting roles.qa to null removes the base qa entry"
assert_eq "sonnet" "$(role_val agents.roles.developer.model "$rows")" \
  "AC4 and the unnamed developer role still lists"

# ── AC5: "roles": {} clears nothing ──────────────────────────────────────────
reset
set_repo "$REPO_BASE"
set_user '{"agents": {"profiles": {"claude": {"mode": "native", "roles": {}}}}}'
rows="$(show_roles TALOS_PROFILE=claude)"
assert_eq "Bash(make e2e:*)" "$(role_val agents.roles.qa.claude_allowed_tools "$rows")" \
  "AC5 an empty profile roles dict clears nothing: the qa row survives"
assert_eq "sonnet" "$(role_val agents.roles.developer.model "$rows")" \
  "AC5 and the developer row survives"

# ── AC6: no behavior change where roles are not involved ─────────────────────
# a. A profile that sets no roles leaves every agents.roles row exactly as the
#    base: the --show rows are byte-identical with and without the request.
reset
set_repo '{"agents": {"roles": {"qa": {"model": "haiku"}, "developer": {"model": "opus"}}}}'
set_user '{"agents": {"profiles": {"claude": {"mode": "native", "model": "fable"}}}}'
base_rows="$(show_roles)"
prof_rows="$(show_roles TALOS_PROFILE=claude)"
assert_eq "$base_rows" "$prof_rows" \
  "AC6 a profile with no roles changes no agents.roles row of --show"
# b. A config with no agents.profiles merges the file layers as today: repo
#    wins over user per key, and the dump carries no profile rows at all.
reset
set_repo '{"agents": {"roles": {"qa": {"model": "repo-qa"}}}}'
set_user '{"agents": {"roles": {"qa": {"model": "user-qa", "effort": "low"}}}}'
dump="$(TALOS_HOME="$USERHOME" bash "$CONFIG" --dump 2>/dev/null | tr '\0' '\n')"
assert_eq "repo-qa" "$(awk '/^agents\.roles\.qa\.model$/{getline; print}' <<<"$dump")" \
  "AC6 no profiles: the repo layer still wins for agents.roles.qa.model"
assert_eq "low" "$(awk '/^agents\.roles\.qa\.effort$/{getline; print}' <<<"$dump")" \
  "AC6 no profiles: the user layer's other role key survives"
assert_eq "" "$(grep '^sources\.profile' <<<"$dump" | head -n 1)" \
  "AC6 no profiles: the dump carries no sources.profile rows"

# ── AC7 (prose: docs) is docs/reference.md + the code comment, no harness. ───
# ── AC8 (prose: suite statement) is the four existing profile suites, run by
#    the verify list; nothing to assert here. ─────────────────────────────────

finish
