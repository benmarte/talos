#!/usr/bin/env bash
# Tests for global install (#164): precedence order, skew-case, and back-compat.
#
# Verification approach (spec requirement): each probe location is populated with
# a WORKING but DISTINGUISHABLE copy that prints a unique token. Wrong precedence
# produces the wrong token -- not a file-not-found error. A test that passes
# because a path does not exist proves nothing.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"

# ── Helpers ───────────────────────────────────────────────────────────────────
# Write a minimal but executable pipeline-vcs.sh at a location with a
# distinguishable identity token so we can prove which copy executed.
_plant_script() {
  local dir="$1" token="$2"
  mkdir -p "$dir"
  printf '#!/usr/bin/env bash\necho "%s"\n' "$token" > "$dir/pipeline-vcs.sh"
  chmod +x "$dir/pipeline-vcs.sh"
  # Also plant pipeline-config.sh and pipeline-paths.sh (needed by some scripts)
  printf '#!/usr/bin/env bash\necho "%s"\n' "$token" > "$dir/pipeline-config.sh"
  chmod +x "$dir/pipeline-config.sh"
  cp "$TALOS_ROOT/scripts/pipeline-paths.sh" "$dir/pipeline-paths.sh" 2>/dev/null || \
    printf '#!/usr/bin/env bash\n_resolve_talos_dir() { echo "%s"; }\n' "$dir" \
    > "$dir/pipeline-paths.sh"
  # Also plant notify and agent for probe purposes
  printf '#!/usr/bin/env bash\necho "%s"\n' "$token" > "$dir/pipeline-notify.sh"
  chmod +x "$dir/pipeline-notify.sh"
  printf '#!/usr/bin/env bash\necho "%s"\n' "$token" > "$dir/pipeline-agent.sh"
  chmod +x "$dir/pipeline-agent.sh"
}

# Run the SKILL.md probe loop for scripts dir and return which dir it resolves to.
# This simulates exactly what the orchestrator's first step does.
_probe_scripts_dir() {
  local home_dir="$1"
  shift
  # Accept optional TALOS_HOME override as env var prefix
  env HOME="$home_dir" "$@" bash -c '
    for d in \
      "${TALOS_HOME:+$TALOS_HOME/scripts}" \
      "$HOME/.talos/scripts" \
      "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" \
      ".claude/talos/scripts" \
      "scripts"; do
      [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }
    done
  '
}

# ── Test 1: Full 5-location precedence order ──────────────────────────────────
# Populate all five locations with distinguishable working copies.
# Assert the winner at each priority level by removing higher-priority locations
# one at a time and confirming the next one in the chain takes over.
T1_HOME="$SANDBOX/t1-home"
T1_PLUGIN="$SANDBOX/t1-plugin"
mkdir -p "$T1_HOME"

_plant_script "$T1_HOME/.talos/scripts"         "TOKEN-GLOBAL"
_plant_script "$T1_PLUGIN/scripts"              "TOKEN-PLUGIN"
mkdir -p "$SANDBOX/.claude/talos/scripts"
_plant_script "$SANDBOX/.claude/talos/scripts"  "TOKEN-VENDORED"
mkdir -p "$SANDBOX/scripts"
_plant_script "$SANDBOX/scripts"                "TOKEN-SOURCE"

# Level 2 (~/.talos) wins over plugin, vendored, source.
got="$(HOME="$T1_HOME" CLAUDE_PLUGIN_ROOT="$T1_PLUGIN" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token="$(bash "$got/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-GLOBAL" "$token" "~/.talos wins over plugin, vendored, source (level 2 > 3,4,5)"

# Level 3 (plugin) wins over vendored, source when global absent.
got2="$(HOME="$T1_HOME/absent" CLAUDE_PLUGIN_ROOT="$T1_PLUGIN" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token2="$(bash "$got2/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-PLUGIN" "$token2" "plugin wins over vendored, source when global absent (level 3 > 4,5)"

# Level 4 (vendored) wins over source when global and plugin both absent.
got3="$(HOME="$T1_HOME/absent" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token3="$(bash "$got3/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-VENDORED" "$token3" "vendored wins over source when global and plugin absent (level 4 > 5)"

# Level 5 (source) used when only source exists.
rm -rf "${SANDBOX:?}/.claude/talos/scripts"
got4="$(HOME="$T1_HOME/absent" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token4="$(bash "$got4/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-SOURCE" "$token4" "source fallback used when all others absent (level 5)"

# Restore vendored for skew test below.
_plant_script "$SANDBOX/.claude/talos/scripts" "TOKEN-VENDORED"

# ── Test 2: TALOS_HOME override (level 1) ────────────────────────────────────
T2_OVERRIDE="$SANDBOX/t2-override"
_plant_script "$T2_OVERRIDE/scripts" "TOKEN-OVERRIDE"

got5="$(TALOS_HOME="$T2_OVERRIDE" HOME="$T1_HOME" CLAUDE_PLUGIN_ROOT="$T1_PLUGIN" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token5="$(bash "$got5/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-OVERRIDE" "$token5" "\$TALOS_HOME override beats global install (level 1 > 2)"

# ── Test 3: Skew case -- stale vendored + fresh global -> global wins ─────────
# This is the primary scenario the feature exists to solve.
# A user has an old .claude/talos/ install AND a new ~/.talos/ install.
# The global install must win.
T3_HOME="$SANDBOX/t3-home"
_plant_script "$T3_HOME/.talos/scripts"        "TOKEN-FRESH-GLOBAL"
_plant_script "$SANDBOX/.claude/talos/scripts" "TOKEN-STALE-VENDORED"

got6="$(HOME="$T3_HOME" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token6="$(bash "$got6/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-FRESH-GLOBAL" "$token6" \
  "skew case: fresh ~/.talos/ beats stale .claude/talos/ (the whole point of #164)"

# ── Test 4: Back-compat -- vendored-only, no global -> vendored still works ───
T4_HOME="$SANDBOX/t4-home-absent"
mkdir -p "$T4_HOME"   # HOME exists but no .talos/ inside

# Ensure only vendored is present.
rm -rf "${SANDBOX:?}/scripts"   # no source dir
got7="$(HOME="$T4_HOME" \
  bash -c 'for d in "${TALOS_HOME:+$TALOS_HOME/scripts}" "$HOME/.talos/scripts" "${CLAUDE_PLUGIN_ROOT:+$CLAUDE_PLUGIN_ROOT/scripts}" ".claude/talos/scripts" "scripts"; do [ -n "$d" ] && [ -f "$d/pipeline-vcs.sh" ] && { echo "$d"; break; }; done')"
token7="$(bash "$got7/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-STALE-VENDORED" "$token7" \
  "back-compat: vendored .claude/talos/ still works when no global install exists"

# ── Test 5: pipeline-paths.sh _resolve_talos_dir() ───────────────────────────
# Verify the function itself returns the correct directory.
T5_HOME="$SANDBOX/t5-home"
_plant_script "$T5_HOME/.talos/scripts" "TOKEN-PATHS-GLOBAL"

resolved="$(HOME="$T5_HOME" bash -c '. '"$TALOS_ROOT"'/scripts/pipeline-paths.sh
_resolve_talos_dir pipeline-vcs.sh')"
[ -n "$resolved" ] && pass "_resolve_talos_dir() returns a non-empty directory" \
  || fail "_resolve_talos_dir() returns a non-empty directory"
token_resolved="$(bash "$resolved/pipeline-vcs.sh" 2>/dev/null)"
assert_eq "TOKEN-PATHS-GLOBAL" "$token_resolved" \
  "_resolve_talos_dir() returns ~/.talos/scripts when global install present"

# _resolve_talos_dir() returns 1 and prints nothing when nothing resolves.
rm -rf "${SANDBOX:?}/scripts" "${SANDBOX:?}/.claude/talos/scripts"
rc_empty=0
empty="$(HOME="$T4_HOME" bash -c '. '"$TALOS_ROOT"'/scripts/pipeline-paths.sh
_resolve_talos_dir pipeline-vcs.sh' 2>/dev/null)" || rc_empty=$?
[ -z "$empty" ] && pass "_resolve_talos_dir() prints nothing when unresolvable" \
  || fail "_resolve_talos_dir() prints nothing when unresolvable (got: $empty)"

# ── Test 6: --global writes and installs correctly ───────────────────────────
T6_HOME="$SANDBOX/t6-home"
T6_CLAUDE="$SANDBOX/t6-claude"
mkdir -p "$T6_HOME" "$T6_CLAUDE"

gout="$(HOME="$T6_HOME" CLAUDE_CONFIG_DIR="$T6_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills 2>&1)"
rc_global=$?
assert_eq "0" "$rc_global" "--global exits 0"

assert_file_exists "$T6_HOME/.talos/scripts/pipeline-paths.sh" \
  "--global writes pipeline-paths.sh to ~/.talos/scripts/"
assert_file_exists "$T6_HOME/.talos/scripts/pipeline-vcs.sh" \
  "--global writes pipeline-vcs.sh to ~/.talos/scripts/"
assert_file_exists "$T6_HOME/.talos/agents/developer.md" \
  "--global writes agents to ~/.talos/agents/"
n_tmpl="$(ls "$T6_HOME/.talos/templates/notifications/"*.md 2>/dev/null | wc -l | tr -d ' ')"
src_tmpl="$(ls "$TALOS_ROOT/templates/notifications/"*.md 2>/dev/null | wc -l | tr -d ' ')"
assert_eq "$src_tmpl" "$n_tmpl" "--global writes all notification templates"
assert_file_absent "$T6_CLAUDE/skills/pipeline" \
  "--global writes no /pipeline alias to ~/.claude/skills/ (#553)"
assert_file_absent "$T6_CLAUDE/skills/pipeline-setup" \
  "--global writes no /pipeline-setup alias to ~/.claude/skills/ (#553)"
# The resume skill is gone (#550); there is no bare copy of resume at all
# (neither resume/, which would clash with the built-in /resume, nor the old
# provisional talos-resume/, #335).
assert_file_absent "$T6_CLAUDE/skills/talos-resume" \
  "--global creates no ~/.claude/skills/talos-resume/ (#335)"
assert_file_absent "$T6_CLAUDE/skills/resume" \
  "--global creates no ~/.claude/skills/resume/ (would clash with the built-in /resume, #348)"
assert_file_absent "$T6_CLAUDE/skills/setup" \
  "--global creates no ~/.claude/skills/setup/ (/talos:setup comes from the plugin, #335)"

# #166: --global ALSO writes every role profile to ~/.claude/agents/ (the path
# Claude Code's native subagent discovery actually reads), not just
# ~/.talos/agents/ (the path pipeline-agent.sh reads for pi/codex/gemini/
# antigravity). Before the fix ~/.claude/agents/ never receives agents at all,
# so this loop fails RED on unfixed install.sh.
for agent in validator pm developer qa reviewer security adversarial docs planner; do
  assert_file_exists "$T6_CLAUDE/agents/$agent.md" \
    "--global writes $agent role profile to \$CLAUDE_CONFIG_DIR/agents/ (#166)"
done
# ~/.talos/agents/<role>.md is the source as is; the Claude copy is the source
# plus the <!-- talos:agent --> ownership marker line. The scorer judge profile
# ships like the stage roles (talos.sh score runs it); retro's profile is a
# prompt template and ships with templates/.
agent_copies_ok() {  # $1=label
  local r
  for r in developer scorer; do
    if cmp -s "$TALOS_ROOT/agents/$r.md" "$T6_HOME/.talos/agents/$r.md"; then pass "AC6 $1: ~/.talos/agents/$r.md is the source"
    else fail "AC6 $1: ~/.talos/agents/$r.md is the source"; fi
    if { cat "$TALOS_ROOT/agents/$r.md"; echo '<!-- talos:agent -->'; } | cmp -s - "$T6_CLAUDE/agents/$r.md"; then
      pass "AC6 $1: the Claude agents/$r.md is the source plus the marker"
    else fail "AC6 $1: the Claude agents/$r.md is the source plus the marker"; fi
  done
}
agent_copies_ok "first run"
if cmp -s "$TALOS_ROOT/templates/prompts/retro.md" "$T6_HOME/.talos/templates/prompts/retro.md"; then
  pass "AC3 --global writes templates/prompts/retro.md matching the source"
else fail "AC3 --global writes templates/prompts/retro.md matching the source"; fi

# #166: re-running --global is idempotent -- second run produces the same
# content, no errors.
gout_again="$(HOME="$T6_HOME" CLAUDE_CONFIG_DIR="$T6_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills 2>&1)"
rc_again=$?
assert_eq "0" "$rc_again" "--global re-run exits 0 (idempotent, #166)"
agent_copies_ok "re-run"

# #166: --no-overwrite preserves a locally-edited ~/.claude/agents/<role>.md.
printf '\nLOCAL EDIT TOKEN\n' >> "$T6_CLAUDE/agents/developer.md"
HOME="$T6_HOME" CLAUDE_CONFIG_DIR="$T6_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-overwrite --no-agent-skills >/dev/null 2>&1
assert_contains "$(cat "$T6_CLAUDE/agents/developer.md")" "LOCAL EDIT TOKEN" \
  "--no-overwrite preserves a locally-edited \$CLAUDE_CONFIG_DIR/agents/<role>.md (#166)"

# Restore overwrite semantics (default) so a follow-up --global re-run cleans up.
HOME="$T6_HOME" CLAUDE_CONFIG_DIR="$T6_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills >/dev/null 2>&1
agent_copies_ok "re-run over a marked copy carrying a local edit"

# ── Test 7: per-repo install writes NO scripts ───────────────────────────────
T7_REPO="$SANDBOX/t7-repo"
mkdir -p "$T7_REPO"
bash "$TALOS_ROOT/install.sh" "$T7_REPO" --no-agent-skills >/dev/null 2>&1

assert_file_absent "$T7_REPO/.claude/talos/scripts" \
  "per-repo install writes no scripts directory (spec: config only)"
assert_file_absent "$T7_REPO/.claude/talos/templates" \
  "per-repo install writes no templates directory"
assert_file_absent "$T7_REPO/.claude/agents/developer.md" \
  "per-repo install writes no agents"
assert_file_absent "$T7_REPO/.claude/skills/pipeline/SKILL.md" \
  "per-repo install writes no skill to repo"

# ── Test 8: repo-level .claude/agents/<role>.md wins over the global profile ──
# Claude Code's own subagent discovery precedence (documented in SKILL.md's
# "Subagent names" section) checks <repo>/.claude/agents/<role>.md before
# ~/.claude/agents/<role>.md. We cannot literally drive a Claude Code session
# from a bash test, so this proves the outcome with DISTINGUISHABLE content at
# each candidate path and a resolution helper that mirrors SKILL.md's own
# documented rule -- asserting on file existence alone would be worthless
# (a wrong-precedence bug still leaves both files present).
_resolve_agent_profile() {  # $1=repo_dir $2=claude_config_dir $3=role
  if [ -f "$1/.claude/agents/$3.md" ]; then
    echo "$1/.claude/agents/$3.md"
  else
    echo "$2/agents/$3.md"
  fi
}

T8_HOME="$SANDBOX/t8-home"
T8_CLAUDE="$SANDBOX/t8-claude"
T8_REPO="$SANDBOX/t8-repo"
mkdir -p "$T8_HOME" "$T8_REPO/.claude/agents"

HOME="$T8_HOME" CLAUDE_CONFIG_DIR="$T8_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills >/dev/null 2>&1
printf -- '---\nname: developer\n---\nTOKEN-REPO-OVERRIDE\n' > "$T8_REPO/.claude/agents/developer.md"

winning_path="$(_resolve_agent_profile "$T8_REPO" "$T8_CLAUDE" developer)"
assert_eq "$T8_REPO/.claude/agents/developer.md" "$winning_path" \
  "repo-level .claude/agents/developer.md is the winning path per SKILL.md's documented order (#166)"
assert_contains "$(cat "$winning_path")" "TOKEN-REPO-OVERRIDE" \
  "content at the winning path is the repo-level override, not the global install (#166)"
assert_not_contains "$(cat "$T8_CLAUDE/agents/developer.md")" "TOKEN-REPO-OVERRIDE" \
  "the global ~/.claude/agents/developer.md written by --global is untouched by the repo-level override (#166)"
# ── Test 9: --global scripts/templates match repo structurally (#276) ───────
# Compare the shipped trees, not a fixed name list the installer can drift from.
T9_HOME="$SANDBOX/t9-home"
T9_CLAUDE="$SANDBOX/t9-claude"
mkdir -p "$T9_HOME" "$T9_CLAUDE"
HOME="$T9_HOME" CLAUDE_CONFIG_DIR="$T9_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills >/dev/null 2>&1

# test-approval-sha.sh writes .vcs-hypothetical-catchall.sh.tmp into scripts/ while it
# runs; in a shard shared with this file it is not part of the install (#835).
# Ignore generated Python bytecode, not source files or unexpected scripts.
compare_scripts() {
  python3 - "$1" "$2" <<'PY'
import filecmp
import os
import re
import sys

def entries(root, prefix=""):
    with os.scandir(root) as paths:
        for p in paths:
            name = prefix + p.name
            if p.is_dir(follow_symlinks=False):
                # Only files count, including scripts inside cache directories.
                yield from entries(p.path, name + "/")
            elif not (p.is_file(follow_symlinks=False) and
                      (re.search(r"\.pyc(?:\.[0-9]+)?\Z", p.name) or p.name == ".vcs-hypothetical-catchall.sh.tmp")):
                yield name, p.path

def compare(left, right):
    source, installed = dict(entries(left)), dict(entries(right))
    for name in sorted(source.keys() | installed.keys()):
        if name not in installed or name not in source:
            sys.exit(f"Only in {left if name in source else right}: {name}")
        if not filecmp.cmp(source[name], installed[name], shallow=False):
            sys.exit(f"Files differ: {left}/{name} and {right}/{name}")

try:
    compare(*sys.argv[1:])
except OSError as error:
    print(error, file=sys.stderr)
    sys.exit(2)
PY
}
assert_scripts_match() {
  local scripts_diff
  if scripts_diff="$(compare_scripts "$1" "$2" 2>&1)"; then
    pass "$3"
  else
    fail "$3" "$scripts_diff"
  fi
}
assert_scripts_match "$TALOS_ROOT/scripts" "$T9_HOME/.talos/scripts" \
  "--global scripts/ matches repo scripts/ structurally (#276)"

templates_diff="$(diff -rq "$TALOS_ROOT/templates" "$T9_HOME/.talos/templates" 2>&1 || true)"
[ -z "$templates_diff" ] && pass "--global templates/ matches repo templates/ structurally (#276)" \
  || fail "--global templates/ matches repo templates/ structurally (#276)" "$templates_diff"

# #468: the stage prompt templates ship with --global, and the installed verb renders
# from the copy next to it (<scripts dir>/../templates/prompts).
for t9_tpl in validator planner pm developer qa reviewer security docs adversarial restamp _stop-rule; do
  assert_file_exists "$T9_HOME/.talos/templates/prompts/$t9_tpl.md" \
    "--global installs templates/prompts/$t9_tpl.md (#468)"
done
t9_out="$(cd "$SANDBOX" && bash "$T9_HOME/.talos/scripts/talos.sh" prompt pm --issue 9)"
t9_file="${t9_out#prompt_file=}"
assert_contains "$(cat "$t9_file" 2>/dev/null)" "You are the Project Manager. Issue #9 has been CONFIRMED." \
  "the installed talos.sh renders a stage prompt from the installed templates (#468)"
[ -f "$t9_file" ] && rm -f "${t9_file:?}"

# ── Test 9b: scripts/*.py ships with --global, and cost --line works from it ─
# (#393) install.sh used to copy *.sh only, so pipeline-spend-format.py never
# reached ~/.talos/scripts and `cost --line` printed nothing on a global install.
assert_file_exists "$T9_HOME/.talos/scripts/pipeline-spend-format.py" \
  "--global installs scripts/pipeline-spend-format.py next to the .sh scripts (#393)"
mkdir -p "$SANDBOX/.git/talos"
printf '%s\n' '{"event":"developer","role":"developer","issue":7,"pr":null,"verdict":"PASS","tokens":1500,"tool_uses":3,"duration_s":60,"ts":"2026-10-03T00:00:00Z"}' \
  > "$SANDBOX/.git/talos/events.jsonl"
t9_line="$(cd "$SANDBOX" && bash "$T9_HOME/.talos/scripts/pipeline-events.sh" cost --issue 7 --line 2>/dev/null)"
assert_eq "talos: #7 developer done — 2k tokens, 3 tools, 1m00s · issue total 2k (dev 2k) · cache reads unrecorded" "$t9_line" \
  "cost --line works from the installed copy (#393)"
rm -f "$SANDBOX/.git/talos/events.jsonl"

# ── Test 10: a NEW scripts/*.sh is installed with zero install.sh edits ─────
# Build a scratch copy of just what install.sh reads from $SRC, add a brand
# new script, and prove --global installs it -- covering "adding a new
# scripts/foo.sh requires no install.sh edit" (#276).
T10_SRC="$SANDBOX/t10-src"
mkdir -p "$T10_SRC"
cp "$TALOS_ROOT/install.sh" "$T10_SRC/install.sh"
cp -R "$TALOS_ROOT/scripts" "$T10_SRC/scripts"
cp -R "$TALOS_ROOT/agents" "$T10_SRC/agents"
cp -R "$TALOS_ROOT/templates" "$T10_SRC/templates"
cp -R "$TALOS_ROOT/skills" "$T10_SRC/skills"
# A new command is one skills/<name>/SKILL.md plus one manifest entry in the
# fixture's own copy of the contract (#363); install.sh is not edited.
mkdir -p "$T10_SRC/skills/newcmd"
printf '# newcmd playbook\n' > "$T10_SRC/skills/newcmd/SKILL.md"
echo 'TALOS_COMMANDS+=(newcmd)' >> "$T10_SRC/scripts/pipeline-contract.sh"
printf '#!/usr/bin/env bash\necho new\n' > "$T10_SRC/scripts/pipeline-newthing.sh"
chmod +x "$T10_SRC/scripts/pipeline-newthing.sh"
# Include CPython's unfinished atomic writes (.pyc.<decimal id>).
find "${T10_SRC:?}/scripts" -type f \( -name '*.pyc' -o -regex '.*\.pyc\.[0-9][0-9]*' \) -delete || exit 1
find "${T10_SRC:?}/scripts" -depth -type d -name __pycache__ -empty -delete || exit 1
# A shipped script can already occupy the old drift probe's path.
mkdir -p "$T10_SRC/scripts/lib/__pycache__" || exit 1
touch "$T10_SRC/scripts/lib/__pycache__/extra.sh" || exit 1

T10_HOME="$SANDBOX/t10-home"
T10_CLAUDE="$SANDBOX/t10-claude"
mkdir -p "$T10_HOME" "$T10_CLAUDE"
HOME="$T10_HOME" CLAUDE_CONFIG_DIR="$T10_CLAUDE" \
  bash "$T10_SRC/install.sh" --global --no-agent-skills >/dev/null 2>&1

assert_file_exists "$T10_HOME/.talos/scripts/pipeline-newthing.sh" \
  "a newly added scripts/*.sh is installed by --global with no install.sh edit (#276)"
# install.sh runs under set -e: a skill missing from the fixture would abort the
# install after the scripts are copied and the assertion above would still pass.
# Asserting the last install line's output makes a missing fixture file fail here (#348).
assert_file_exists "$T10_CLAUDE/agents/docs.md" \
  "the partial-source install ran through the adapter's last role profile (#348)"
assert_file_exists "$T10_HOME/.talos/skills/newcmd/SKILL.md" \
  "a new command in skills/ plus a manifest entry is installed to ~/.talos/skills/ with no install.sh edit (#363)"
assert_file_absent "$T10_CLAUDE/skills/newcmd" \
  "a new command gets no bare Claude copy: /talos:<command> comes from the plugin (#335)"
assert_scripts_match "$T10_SRC/scripts" "$T10_HOME/.talos/scripts" \
  "--global matches clean scripts/ (#1715)"

# Repeat with interpreter debris in the scratch source only. The structural
# comparison ignores it, but the installer must not copy it.
cache_parent="$(mktemp -d "$T10_SRC/scripts/lib/orphan.XXXXXXXX")" || exit 1
[ -n "$cache_parent" ] && [ -d "$cache_parent" ] || exit 1
mkdir -p "$cache_parent/__pycache__" "$T10_SRC/scripts/__pycache__" || exit 1
touch "$cache_parent/__pycache__/old.cpython-313.pyc" || exit 1
touch "$T10_SRC/scripts/__pycache__/talos_design.cpython-313.pyc.140123456789120" || exit 1
touch "$T10_SRC/scripts/__pycache__/probe.cpython-313.pyc" "$T10_SRC/scripts/probe.pyc" || exit 1
T10_DIRTY="$SANDBOX/t10-dirty"
mkdir -p "$T10_DIRTY"
HOME="$T10_DIRTY" CLAUDE_CONFIG_DIR="$T10_DIRTY/.claude" \
  bash "$T10_SRC/install.sh" --global --no-agent-skills >/dev/null 2>&1
assert_eq "0" "$?" "--global succeeds with Python caches in source (#1715)"
assert_scripts_match "$T10_SRC/scripts" "$T10_DIRTY/.talos/scripts" \
  "AC1 matches scripts despite a source-only cache parent"
assert_file_absent "$T10_DIRTY/.talos/scripts/lib/${cache_parent##*/}" \
  "AC1 omits the cache-only parent"
assert_file_absent "$T10_DIRTY/.talos/scripts/__pycache__/probe.cpython-313.pyc" \
  "--global does not install cached bytecode (#1715)"
assert_file_absent "$T10_DIRTY/.talos/scripts/probe.pyc" \
  "--global does not install loose bytecode (#1715)"

# Isolate each mutation; the sandbox owns the copies, never the installed files.
installed="$T10_DIRTY/.talos/scripts"
for drift in debug.pyc lib/__pycache__ missing same-size; do
  copy="$(mktemp -d "$SANDBOX/drift.XXXXXXXX")" || exit 1
  [ -n "$copy" ] && [ -d "$copy" ] && cp -R "$installed/." "$copy/" || exit 1
  case "$drift" in
    missing) rm "${copy:?}/pipeline-newthing.sh" || exit 1 ;;
    same-size) printf '#!/usr/bin/env bash\necho old\n' > "$copy/pipeline-newthing.sh" || exit 1 ;;
    *)
      mkdir -p "$copy/$drift" || exit 1
      (set -C; : > "$copy/$drift/${copy##*/}.sh") || exit 1 ;;
  esac
  compare_scripts "$installed" "$copy" 2>/dev/null
  assert_eq "1" "$?" "AC1 detects installed script drift: $drift"
done
diff -rq "$T10_HOME/.talos/scripts" "$installed"
assert_eq "0" "$?" "AC1 drift probes leave the original install unchanged"

# ── Test 11: playbooks land under ~/.talos/skills; ~/.claude copies unchanged ─
# (#363) Every command in TALOS_COMMANDS is copied to <talos home>/skills/<command>/
# SKILL.md. The Claude skills dir holds no Talos skill (#553); the commands
# themselves come from the plugin.
. "$TALOS_ROOT/scripts/pipeline-contract.sh"
T11_HOME="$SANDBOX/t11-home"
T11_CLAUDE="$SANDBOX/t11-claude"
mkdir -p "$T11_HOME" "$T11_CLAUDE"
t11_out="$(env -u TALOS_HOME HOME="$T11_HOME" CLAUDE_CONFIG_DIR="$T11_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills 2>&1)"
assert_eq "0" "$?" "--global exits 0 with the command manifest (#363)"
assert_contains "$t11_out" "$T11_HOME/.talos/skills" "the --global banner names ~/.talos/skills (#363)"

for cmd in "${TALOS_COMMANDS[@]}"; do
  assert_file_exists "$T11_HOME/.talos/skills/$cmd/SKILL.md" \
    "--global installs $cmd to ~/.talos/skills/$cmd/SKILL.md (#363)"
done
# The playbook's on-demand refs (#547) sit next to its SKILL.md, wherever a pointer
# skill sends the agent to read it: every repo ref is installed.
for ref in "$TALOS_ROOT"/skills/pipeline/refs/*.md; do
  assert_file_exists "$T11_HOME/.talos/skills/pipeline/refs/$(basename "$ref")" \
    "--global installs the pipeline ref $(basename "$ref") next to SKILL.md (#547)"
done
skills_diff="$(diff -rq "$TALOS_ROOT/skills" "$T11_HOME/.talos/skills" 2>&1 || true)"
[ -z "$skills_diff" ] && pass "~/.talos/skills matches repo skills/ structurally (#363)" \
  || fail "~/.talos/skills matches repo skills/ structurally (#363)" "$skills_diff"
assert_eq "" "$(ls "$T11_CLAUDE/skills" 2>/dev/null)" \
  "the Claude skills dir holds no Talos skill: no bare alias (#363, #553)"

# TALOS_HOME redirects the copies.
T11B_HOME="$SANDBOX/t11b-home"
T11B_TALOS="$SANDBOX/t11b-talos"
mkdir -p "$T11B_HOME"
env HOME="$T11B_HOME" CLAUDE_CONFIG_DIR="$SANDBOX/t11b-claude" TALOS_HOME="$T11B_TALOS" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills >/dev/null 2>&1
skills_diff="$(diff -rq "$TALOS_ROOT/skills" "$T11B_TALOS/skills" 2>&1 || true)"
[ -z "$skills_diff" ] && pass "TALOS_HOME=<dir> puts the playbooks in <dir>/skills (#363)" \
  || fail "TALOS_HOME=<dir> puts the playbooks in <dir>/skills (#363)" "$skills_diff"
assert_file_absent "$T11B_HOME/.talos" "TALOS_HOME=<dir> writes nothing to ~/.talos (#363)"

# --no-overwrite keeps a local edit; the default re-run restores the source.
echo "local edit" > "$T11_HOME/.talos/skills/pipeline/SKILL.md"
env -u TALOS_HOME HOME="$T11_HOME" CLAUDE_CONFIG_DIR="$T11_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills --no-overwrite >/dev/null 2>&1
assert_eq "local edit" "$(cat "$T11_HOME/.talos/skills/pipeline/SKILL.md")" \
  "--no-overwrite leaves an edited ~/.talos/skills/pipeline/SKILL.md untouched (#363)"
env -u TALOS_HOME HOME="$T11_HOME" CLAUDE_CONFIG_DIR="$T11_CLAUDE" \
  bash "$TALOS_ROOT/install.sh" --global --no-agent-skills >/dev/null 2>&1
cmp -s "$TALOS_ROOT/skills/pipeline/SKILL.md" "$T11_HOME/.talos/skills/pipeline/SKILL.md" \
  && pass "the default re-run overwrites an edited ~/.talos/skills/pipeline/SKILL.md (#363)" \
  || fail "the default re-run overwrites an edited ~/.talos/skills/pipeline/SKILL.md (#363)"

finish
