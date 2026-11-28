#!/usr/bin/env bash
# test-config-repo-root-1110.sh -- issue #1110: the project config layer
# resolves from the repository (or worktree) root, so a verb run from a
# subfolder (web/ in a monorepo) keeps base_branch and every other project key.
#
# Lookup order: $PIPELINE_CONFIG, then ./talos.pipeline.json, then
# $(git rev-parse --show-toplevel)/talos.pipeline.json.
#
# Each case builds its own git repo inside the sandbox and runs from its web/
# subdirectory, with TALOS_HOME pointed at an empty dir so no user config leaks.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export TALOS_HOME="$SANDBOX/.talos-home"
mkdir -p "$TALOS_HOME"
unset PIPELINE_CONFIG

# new_repo <name> <root-config-json> -- a fresh repo with a web/ subdir; prints
# its physical root (what git rev-parse --show-toplevel reports).
new_repo() {
  local _r="$SANDBOX/$1"
  mkdir -p "$_r/web"
  git -C "$_r" init -q
  git -C "$_r" config user.name talos-test
  git -C "$_r" config user.email test@talos.invalid
  [ -n "$2" ] && printf '%s\n' "$2" > "$_r/talos.pipeline.json"
  (cd "$_r" && pwd -P)
}

# ---- AC1: base_branch from the root config, run from web/ ------------------
R1="$(new_repo r1 '{"base_branch":"dev"}')"
out="$(cd "$R1/web" && bash "$CFG_SH" base_branch 2>&1)"
assert_eq "dev" "$out" "AC1 subdirectory read of base_branch uses the repo-root config"

# ---- AC2: create-pr --dry-run targets the root config's base_branch --------
R2="$(new_repo r2 '{"base_branch":"dev","vcs":{"provider":"github","repo":"owner/repo"}}')"
printf 'body\n' > "$R2/web/pr.body"
out="$(cd "$R2/web" && bash "$VCS" --dry-run create-pr fix/x "T" pr.body 2>&1)"
assert_contains "$out" "base=dev" "AC2 create-pr --dry-run from web/ targets base=dev"
assert_not_contains "$out" "base=<default branch>" "AC2 create-pr --dry-run does not fall back to the default branch"

# ---- AC3: --dump names the absolute root path in sources.project -----------
dump="$(cd "$R1/web" && bash "$CFG_SH" --dump 2>/dev/null | tr '\0' '\n')"
proj="$(printf '%s\n' "$dump" | awk 'p { print; exit } $0 == "sources.project" { p = 1 }')"
assert_eq "$R1/talos.pipeline.json" "$proj" "AC3 --dump sources.project is the absolute root talos.pipeline.json"

# ---- AC4: a stray .yml beside the root json is refused, shadowed -----------
R4="$(new_repo r4 '{"base_branch":"dev"}')"
printf 'base_branch: x\n' > "$R4/talos.pipeline.yml"
rc=0; err="$(cd "$R4/web" && bash "$CFG_SH" base_branch 2>&1 >/dev/null)" || rc=$?
assert_eq "3" "$rc" "AC4 stray root talos.pipeline.yml: exit 3"
assert_eq "1" "$(printf '%s\n' "$err" | grep -c 'reason=config-shadowed')" "AC4 exactly one config-shadowed line"
assert_contains "$err" "winner=$R4/talos.pipeline.json" "AC4 shadowed line names the root json"
assert_contains "$err" "$R4/talos.pipeline.yml" "AC4 shadowed line names the root stray"

# ---- AC5: malformed root json -> pipeline-vcs.sh parse warning -------------
R5="$(new_repo r5 '{ not json')"
err="$(cd "$R5/web" && STUB_ISSUE_COMMENTS_JSON='[]' bash "$VCS" read-attempt 42 2>&1 >/dev/null)"
assert_contains "$err" "pipeline-config: WARNING -- $R5/talos.pipeline.json could not be parsed" \
  "AC5 parse warning names the root talos.pipeline.json"

# ---- AC6: a cwd config still wins over the root config ---------------------
R6="$(new_repo r6 '{"base_branch":"dev"}')"
printf '%s\n' '{"base_branch":"feature"}' > "$R6/web/talos.pipeline.json"
out="$(cd "$R6/web" && bash "$CFG_SH" base_branch 2>&1)"
assert_eq "feature" "$out" "AC6 cwd talos.pipeline.json wins over the root config"

# ---- AC7: PIPELINE_CONFIG still takes precedence ---------------------------
printf '%s\n' '{"base_branch":"release"}' > "$SANDBOX/release.json"
out="$(cd "$R1/web" && PIPELINE_CONFIG="$SANDBOX/release.json" bash "$CFG_SH" base_branch 2>&1)"
assert_eq "release" "$out" "AC7 PIPELINE_CONFIG pointer wins over the root config"

# ---- AC8: outside any git repo, no config -> default, silent ---------------
NOREPO="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-norepo-1110.XXXXXX")" || exit 1
[ -n "$NOREPO" ] && [ -d "$NOREPO" ] || exit 1
rc=0; errf="$SANDBOX/ac8.err"
out="$(cd "$NOREPO" && GIT_CEILING_DIRECTORIES="${NOREPO%/*}" bash "$CFG_SH" base_branch fallback 2>"$errf")" || rc=$?
assert_eq "fallback" "$out" "AC8 outside a repo prints the default"
assert_eq "0" "$rc" "AC8 outside a repo exits 0"
assert_eq "" "$(cat "$errf")" "AC8 outside a repo writes nothing to stderr"
rm -rf "${NOREPO:?}"

# ---- AC9: TALOS_HOME = repo root, stray at root -> reported once -----------
R9="$(new_repo r9 '{"base_branch":"dev"}')"
printf 'base_branch: x\n' > "$R9/talos.pipeline.yml"
rc=0; err="$(cd "$R9/web" && TALOS_HOME="$R9" bash "$CFG_SH" base_branch 2>&1 >/dev/null)" || rc=$?
assert_eq "1" "$(printf '%s\n' "$err" | grep -c 'reason=config-shadowed\|reason=config-legacy-file')" \
  "AC9 TALOS_HOME at the repo root: the stray is reported exactly once"
assert_eq "3" "$rc" "AC9 TALOS_HOME at the repo root: exit 3"

finish
