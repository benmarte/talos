#!/usr/bin/env bash
# Tests for the per-project user override layer (#1209). The user-level config
# file gains a `projects` dict keyed by the map registry's `owner/repo` slug.
# When the current checkout's root is registered under that slug, its section
# merges ABOVE the repo file and BELOW env:
#
#   default < global < repo < projects[slug] < env
#
# so a personal, per-project, never-committed choice (a local LLM profile, a
# machine path) beats the team's repo default. The slug comes from the map
# registry (${TALOS_HOME:-~/.talos}/maps/index.json), read best effort: no
# registry, an unreadable one, or a root no entry names means no such layer.
# Absent the `projects` key, resolution is byte-identical to before, and the
# section is read exactly one level deep.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
USER_DIR="$HOME/.talos"
ERR="$SANDBOX/stderr"
REPO="$SANDBOX"          # make_sandbox's own git checkout
ROOT="$(cd "$REPO" && pwd -P)"
OTHER="$SANDBOX/other"   # a second checkout, never registered

reset_all() {
  rm -rf "$USER_DIR" "${REPO:?}/talos.pipeline.json" "${REPO:?}/other"
  unset PIPELINE_CONFIG TALOS_PROFILE MAX_FIX_ATTEMPTS
  mkdir -p "$USER_DIR"
  cd "$REPO" || exit 1
}
user_json() { printf '%s' "$1" > "$USER_DIR/talos.pipeline.json"; }
proj_json() { printf '%s' "$1" > "$REPO/talos.pipeline.json"; }
# A second checkout, for the cases where this one must match nothing.
second_repo() {
  mkdir -p "$OTHER"
  git -c init.defaultBranch=main init -q "$OTHER"
}
# The map registry: the only source of a checkout's slug (owner/repo -> entry).
registry() {
  mkdir -p "$USER_DIR/maps"
  printf '%s' "$1" > "$USER_DIR/maps/index.json"
}
reg_o_r() { registry "{\"o/r\": {\"root\": \"$ROOT\"}}"; }
get() { bash "$CFG_SH" "$1" "${2:-}" 2>"$ERR"; }
# One value out of the NUL-pair --dump stream.
pair() {
  python3 -I -c '
import sys
pairs = sys.stdin.buffer.read().split(b"\x00")
want = sys.argv[1].encode()
for i in range(0, len(pairs) - 1, 2):
    if pairs[i] == want:
        sys.stdout.write(pairs[i + 1].decode("utf-8", "replace"))
        break
' "$1"
}
dump() { bash "$CFG_SH" --dump 2>"$ERR" | tr '\0' '\n'; }
dumped() { bash "$CFG_SH" --dump 2>/dev/null | pair "$1"; }
show() { bash "$CFG_SH" --show "$@" 2>"$ERR"; }
lines_naming() { grep -c "$1" "$ERR" || true; }

# ── AC1: projects.<slug> overrides the repo file ─────────────────────────────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "local-model" "$(get agents.model "")" \
  "AC1 overrides the repo file: projects.<slug>.agents.model wins"
second_repo
printf '%s' '{"agents": {"model": "repo-model"}}' > "$OTHER/talos.pipeline.json"
_other="$( cd "$OTHER" && bash "$CFG_SH" agents.model "" 2>/dev/null )"
assert_eq "repo-model" "$_other" \
  "AC1 a repo not in the registry matches nothing"
# The same user file, a section for a different project: inert here.
reset_all
reg_o_r
user_json '{"projects": {"other/repo": {"agents": {"model": "not-mine"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "repo-model" "$(get agents.model "")" \
  "AC1 another project's section does not apply to this repo"

# ── AC2: the section merges with the existing rules ──────────────────────────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"roles": {"security": {"model": "opus"}}}}}}'
proj_json '{"agents": {"model": "repo-model", "roles": {"security": {"model": "sonnet", "effort": "high"}, "qa": {"model": "haiku"}}}}'
assert_eq "opus" "$(get agents.roles.security.model "")" \
  "AC2 merges dicts: projects.<slug> replaces the one leaf it sets"
assert_eq "high" "$(get agents.roles.security.effort "")" \
  "AC2 merges dicts: the repo's sibling leaf under the same role survives"
assert_eq "haiku" "$(get agents.roles.qa.model "")" \
  "AC2 merges dicts: the repo's other roles survive"
assert_eq "repo-model" "$(get agents.model "")" \
  "AC2 merges dicts: the repo's agents.model survives a projects agents block"
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model", "effort": "high"}}'
assert_eq "local-model" "$(get agents.model "")" \
  "AC2 replaces scalars: a projects scalar wins over the repo's"
assert_eq "high" "$(get agents.effort "")" \
  "AC2 replaces scalars: only the leaf the section sets changes"
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"fallback": ["pi"]}}}}'
proj_json '{"agents": {"fallback": ["claude", "codex"]}}'
assert_eq "pi" "$(get agents.fallback "")" \
  "AC2 replaces lists whole: a projects list does not append to the repo's"

# ── AC3: --show names the layer, --dump carries the value ────────────────────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model", "effort": "high"}}'
assert_eq "$(printf 'agents.model\tlocal-model\tuser-project')" "$(show agents.model | awk -F'\t' '$1 == "agents.model"')" \
  "AC3 --show labels a value won from this layer user-project"
assert_eq "local-model" "$(dumped agents.model)" \
  "AC3 --dump carries the winning value of the user-project layer"
# A key the section does not set keeps its own layer.
assert_eq "$(printf 'agents.effort\thigh\trepo')" "$(show agents.effort)" \
  "AC3 --show still labels a repo key repo when the section sets another one"

# ── AC4: a malformed section is ignored, with one line naming projects ───────
reset_all
reg_o_r
user_json '{"projects": "not-a-mapping", "agents": {"model": "global-model"}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "repo-model" "$(get agents.model "")" \
  "AC4 ignores a non-mapping projects section: resolution continues"
assert_eq "1" "$(lines_naming projects)" \
  "AC4 warns with exactly one stderr line naming projects for a malformed section"
assert_not_contains "$(cat "$ERR")" "unknown config key" \
  "AC4 the warning is not the generic unknown-key warning"
assert_eq "0" "$(bash "$CFG_SH" --dump >/dev/null 2>&1; echo $?)" \
  "AC4 a malformed section never fails the load"
# projects.<slug> not a mapping: one line, naming the section's own path.
reset_all
reg_o_r
user_json '{"projects": {"o/r": "not-a-mapping"}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "repo-model" "$(get agents.model "")" \
  "AC4 ignores a non-mapping projects.<slug> body: resolution continues"
assert_eq "1" "$(lines_naming projects)" \
  "AC4 warns with exactly one stderr line for a malformed projects.<slug> body"
assert_not_contains "$(cat "$ERR")" "unknown config key" \
  "AC4 a malformed projects.<slug> body is not reported as an unknown key"
# No registry at all is not a malformed section: the layer simply does not apply.
reset_all
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "repo-model" "$(get agents.model "")" \
  "AC4 with no registry the section matches nothing and resolution continues"
assert_eq "" "$(cat "$ERR")" \
  "AC4 an unmatched section warns nothing"

# ── AC5: a real key inside the section is not an unknown key ─────────────────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{}'
get agents.model "" >/dev/null
assert_eq "" "$(cat "$ERR")" \
  "AC5 no unknown-key warning for a well-formed key under projects.<slug>"
assert_not_contains "$(dump)" "projects.o/r.agents.model" \
  "AC5 the section is consumed as structural: it never leaks into --dump"
# A typo inside the section still warns, named by its full path.
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"modle": "local-model"}}}}'
proj_json '{}'
get agents.model "" >/dev/null
assert_contains "$(cat "$ERR")" "unknown config key 'projects.o/r.agents.modle' (did you mean 'agents.mode'?)" \
  "AC5 rejects a typo inside the section: named by its full path, suggested against the plain keys"
assert_eq "1" "$(lines_naming 'unknown config key')" \
  "AC5 a typo inside the section is warned about once, not once per layer"
# A repo-only key in the section is dropped as it is in the global layer.
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"verify": {"commands": ["make test"]}}}}'
proj_json '{"verify": {"commands": ["make repo"]}}'
assert_eq "make repo" "$(get verify.commands "")" \
  "AC5 a repo-only key in the section does not override the repo file"
assert_contains "$(cat "$ERR")" "repo-only" \
  "AC5 a repo-only key in the section is dropped with the repo-only note"

# ── AC6: env still outranks the section (pins the layer sits below env) ──────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"limits": {"max_fix_attempts": 7}}}}'
proj_json '{"limits": {"max_fix_attempts": 3}}'
assert_eq "7" "$(get limits.max_fix_attempts)" \
  "AC6 the section outranks the repo file"
assert_eq "9" "$(MAX_FIX_ATTEMPTS=9 bash "$CFG_SH" limits.max_fix_attempts 2>"$ERR")" \
  "AC6 env still wins over projects.<slug>: the key's env override outranks it"
reset_all
reg_o_r
user_json '{"agents": {"profiles": {"team": {"runner": "custom", "runner_cmd": "/bin/true", "model": "team-model"}, "mine": {"runner": "custom", "runner_cmd": "/bin/true", "model": "my-model"}}}, "projects": {"o/r": {"agents": {"profile": "mine"}}}}'
proj_json '{}'
assert_eq "mine" "$(dumped sources.profile)" \
  "AC6 with no TALOS_PROFILE the section's agents.profile selects the profile"
assert_eq "my-model" "$(get agents.model "")" \
  "AC6 the profile the section selects is the one applied"
assert_eq "team" "$(TALOS_PROFILE=team bash "$CFG_SH" --dump 2>/dev/null | pair sources.profile)" \
  "AC6 TALOS_PROFILE still wins over projects.<slug>.agents.profile"

# ── AC7: an unregistered repo resolves exactly as if the section were absent ──
reset_all
second_repo
user_json '{"agents": {"model": "global-model"}, "projects": {"o/r": {"agents": {"model": "local-model"}}}}'
printf '%s' '{"agents": {"model": "repo-model"}}' > "$OTHER/talos.pipeline.json"
_with="$( cd "$OTHER" && bash "$CFG_SH" --dump 2>"$ERR" | tr '\0' '\n' )"
assert_eq "" "$(cat "$ERR")" \
  "AC7 an unregistered repo warns nothing and errors nothing"
reset_all
second_repo
user_json '{"agents": {"model": "global-model"}}'
printf '%s' '{"agents": {"model": "repo-model"}}' > "$OTHER/talos.pipeline.json"
_without="$( cd "$OTHER" && bash "$CFG_SH" --dump 2>/dev/null | tr '\0' '\n' )"
assert_eq "$_without" "$_with" \
  "AC7 a repo whose root is not in the registry dumps byte-identically to no section"
assert_eq "0" "$( [ -e "$USER_DIR/maps" ] && echo 1 || echo 0 )" \
  "AC7 a read never writes the registry"

# ── AC8: no matching section means no change at all (the no-regression pin) ───
reset_all
reg_o_r
user_json '{"agents": {"model": "global-model"}, "projects": {"other/repo": {"agents": {"model": "x"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
_with="$(dump)"
reset_all
reg_o_r
user_json '{"agents": {"model": "global-model"}}'
proj_json '{"agents": {"model": "repo-model"}}'
_without="$(dump)"
assert_eq "$_without" "$_with" \
  "AC8 an unmatched projects section dumps byte-identically to the file without it"
assert_not_contains "$_with" "projects" \
  "AC8 nothing named projects leaks into the dump"

# ── AC9: the section is read exactly one level deep ──────────────────────────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}, "projects": {"o/r": {"agents": {"model": "nested-model"}}}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "local-model" "$(get agents.model "")" \
  "AC9 a nested projects inside projects.<slug> creates no second override level"
assert_not_contains "$(dump)" "nested-model" \
  "AC9 the nested section does not affect resolution"
assert_not_contains "$(dump)" "projects" \
  "AC9 no projects key of any depth leaks into the dump"

# ── a dotted slug: one registry key, dots and all (fix round) ────────────────
# A GitHub repo name may hold dots (acme/widget.io), so a slug can. The loader
# reads the section by dict lookup, and the settings page must address it as
# one segment: the chip's dot-path escapes the slug's dots, and the save path
# recovers them (the adversarial finding: an unescaped slug saved the choice
# under projects["acme/widget"]["io"], where no loader ever reads it).
reset_all
registry "{\"o/r.io\": {\"root\": \"$ROOT\"}}"
user_json '{"projects": {"o/r.io": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
assert_eq "local-model" "$(get agents.model "")" \
  "AC10 dotted slug: the loader merges projects.<slug> for a slug holding dots"
cat > "$SANDBOX/chip_roundtrip.py" <<'PY'
# The chip's save round-trip for a dotted slug: build the key the page builds,
# apply it through the page's save path, read it back the way the page reads.
import importlib.util, json, sys

def main():
    spec = importlib.util.spec_from_file_location("talos_settings_page", sys.argv[1])
    page = importlib.util.module_from_spec(spec)
    sys.modules["talos_settings_page"] = page
    spec.loader.exec_module(page)
    save = page.talos_settings_save
    slug = "o/r.io"
    key = page.project_profile_key(slug)
    parts = page.project_profile_parts(slug)
    data = {}
    save.apply_change(data, {"op": "set", "key": key, "value": "local"}, [])
    if data != {"projects": {slug: {"agents": {"profile": "local"}}}}:
        return "the save wrote %s" % json.dumps(data)
    if page.dig(data, parts) != "local":
        return "the page reads back %r" % page.dig(data, parts)
    save.apply_change(data, {"op": "set", "key": key, "value": ""}, [])
    if data != {}:
        return "clearing left %s" % json.dumps(data)
    return "ok"

try:
    print(main())
except Exception as error:  # a missing helper is a failed assertion, not a crash
    print("raised %s: %s" % (type(error).__name__, error))
PY
_chip="$(python3 -I -B "$SANDBOX/chip_roundtrip.py" "$TALOS_ROOT/scripts/talos-settings.py" 2>&1)"
assert_eq "ok" "$_chip" \
  "AC10 dotted slug: the chip key round-trips through the save path to projects.<slug>.agents.profile"

# ── a linked worktree maps to the checkout it was cut from, on any git ───────
# The reviewer finding: the parent-checkout lookup used `git rev-parse
# --path-format=absolute`, which needs git >= 2.39; on an older git it fails
# and the worktree silently resolved to no user-project layer. The shim below
# is an old git: it rejects that one flag and passes everything else through.
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
git -C "$REPO" commit -q --allow-empty -m seed
wt="$SANDBOX/wt"
git -C "$REPO" worktree add --detach -q "$wt" HEAD || exit 1
printf '%s' '{"agents": {"model": "repo-model"}}' > "$wt/talos.pipeline.json"
assert_eq "local-model" "$( cd "$wt" && bash "$CFG_SH" agents.model "" 2>/dev/null )" \
  "AC1 linked worktree: the parent checkout's slug selects the layer"
_real_git="$(command -v git)"
mkdir -p "$SANDBOX/oldgit"
cat > "$SANDBOX/oldgit/git" <<SHIM
#!/bin/sh
for arg in "\$@"; do
  [ "\$arg" = "--path-format=absolute" ] && exit 129
done
exec "$_real_git" "\$@"
SHIM
chmod +x "$SANDBOX/oldgit/git"
assert_eq "local-model" "$( cd "$wt" && PATH="$SANDBOX/oldgit:$PATH" bash "$CFG_SH" agents.model "" 2>/dev/null )" \
  "AC1 linked worktree on a pre-2.39 git: the layer still applies"
git -C "$REPO" worktree remove --force "$wt" 2>/dev/null

# ── a read never writes the user file back ───────────────────────────────────
reset_all
reg_o_r
user_json '{"projects": {"o/r": {"agents": {"model": "local-model"}}}}'
proj_json '{"agents": {"model": "repo-model"}}'
_before="$(shasum -a 256 "$USER_DIR/talos.pipeline.json" | cut -d' ' -f1)"
get agents.model "" >/dev/null
dump >/dev/null
show agents. >/dev/null
assert_eq "$_before" "$(shasum -a 256 "$USER_DIR/talos.pipeline.json" | cut -d' ' -f1)" \
  "reading the layer never writes the user file"

finish
