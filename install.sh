#!/usr/bin/env bash
# install.sh -- build native Talos from this checkout and run its installer (see "Native installer" below); TALOS_INSTALLER=bash runs the v0.29.0 shell installer documented here.
#
# Global install (recommended for new setups):
#   bash install.sh --global [--keep-marketplace]
#   Writes scripts, agents, templates and the playbooks (skills/<command>/SKILL.md,
#   one per entry of TALOS_COMMANDS in scripts/pipeline-contract.sh, each with its
#   refs/*.md read on demand) to ~/.talos/ (the playbooks to ~/.talos/skills/).
#   Scripts are every scripts/*.sh and *.py, plus every *.sh and *.py at any
#   depth under scripts/lib/ (kept at the same relative path, not made
#   executable: they are sourced or imported). When the Claude adapter runs (see
#   --harness below) it also copies the role profiles to ~/.claude/agents/, so
#   Claude Code's native subagent discovery finds the current profiles instead
#   of a stale plugin copy (#1616: each copy ends with the line
#   <!-- talos:agent -->; a file there without it is the user's own and is
#   skipped with a notice unless --force is typed, except a copy from before the
#   marker that is identical to the pre-run ~/.talos/agents/<role>.md or to any
#   version of agents/<role>.md Talos has shipped (agents/shipped-hashes.txt,
#   #1656), which is updated and marked; a symlink is left alone; a project's
#   own profile goes in <repo>/.claude/agents/<role>.md), and registers this
#   checkout as the `talos` Claude
#   Code plugin so the commands are /talos:pipeline and /talos:setup, the same
#   as after `/plugin marketplace add benmarte/talos`.
#   Registration is `claude plugin marketplace add <this checkout>` (a local
#   directory marketplace; skipped when the Claude config already has a
#   marketplace named talos from a non-directory source, repointed when it
#   points at another directory, with one line naming the old and new paths;
#   --keep-marketplace leaves an existing talos marketplace untouched) and
#   `claude plugin install talos@talos`, both guarded: a failure prints a
#   notice and never aborts the install. Depending on its version, Claude Code
#   reads the plugin from the marketplace folder or from a versioned copy
#   (#1295), so after a successful install `--global` runs
#   `claude plugin update talos@talos` (often a no-op; never fatal: a
#   failure prints a notice with the command to run by hand), and open
#   sessions need a restart (or /reload-plugins) to load it; the marketplace
#   entry points at this checkout, so re-run it from the new location if the
#   checkout moves. Installing the plugin also
#   installs its agent-skills dependency from GitHub, even with
#   --no-agent-skills. After a successful install,
#   `claude plugin update agent-skills@talos` brings that dependency to
#   upstream's latest (#1092; skipped with --no-agent-skills; a failure prints a
#   notice). No `claude` on PATH, or one without
#   `claude plugin`: a notice with the two commands to run inside Claude Code,
#   and nothing is deleted.
#   Retired bare skills: ~/.claude/skills/pipeline, ~/.claude/skills/pipeline-setup
#   and ~/.claude/skills/talos-resume (the pre-namespace names, #335, #348) are
#   removed once the plugin is registered, but only when Talos wrote them (the
#   marker <!-- talos:alias -->, or a pre-alias full copy: frontmatter name plus
#   a Talos script or config name). A skill there that is not Talos's is never
#   overwritten or deleted, and a symlink on the path is skipped.
#   A single update (git pull + install.sh --global) reaches every repo and harness.
#   Re-runs overwrite existing ~/.talos/ files, and the ~/.claude/agents/ copies
#   Talos wrote, by default. Pass --no-overwrite to skip.
#   --with-browser (either mode, #1095) also runs `install-browser chromium` of the
#   @playwright/mcp version pinned in templates/mcp/playwright.json, for repos
#   that set qa.browser: playwright; off by default, a failure is a notice.
#   Stale files (#579): each run writes ~/.talos/.install-manifest, one path per
#   line relative to ~/.talos, for every file it ships under scripts/ (lib/
#   included), templates/, skills/<command>/refs/ and buzz-plugin/ (the Buzz plugin, #902:
#   buzz-plugin/*.js and manifest.template.json from the source, written with
#   __TALOS_HOME__ replaced by the absolute TALOS_HOME; the template becomes
#   manifest.json; --global only, a per-repo install never copies it). The next
#   run removes each previous
#   entry the source no longer ships (a regular file only, never a symlink; an
#   absolute entry, one with `..` or one outside those trees is ignored). A
#   file the installer never listed -- a user's own -- is never deleted, and a
#   run with no previous manifest removes nothing.
#
# --harness <list>  (both modes; the installer glue, NOT agents.runner, which
#   picks the CLI that runs stages)
#   A comma-separated list. Known names: claude, codex, gemini, antigravity,
#   pi, cursor, opencode, generic. Any other name matching [a-z0-9-]+ is
#   treated as generic (one line says so and points at agents.runner: custom
#   with agents.runner_cmd); an empty item, a name with other characters
#   (names are lower-case) or a missing value exits 1.
#   Everything under ${CLAUDE_CONFIG_DIR:-$HOME/.claude} is written by one
#   function, install_claude_adapter, which runs:
#     - with --harness: if and only if the list contains claude;
#     - without --harness: if and only if Claude is detected, i.e. any of
#       CLAUDE_CONFIG_DIR is set and non-empty; ${CLAUDE_CONFIG_DIR:-$HOME/.claude}
#       is a directory (a dangling symlink there is NOT detected); or
#       claude is on PATH.
#   The adapter also wires the Talos status line (#550, #585): statusLine in
#   <dir>/settings.json runs ~/.talos/scripts/talos-status.sh --line. Idempotent.
#   A statusLine that is already there is chained, not replaced: it is saved to
#   ~/.talos/statusline-previous.json and statusLine.command runs
#   ~/.talos/statusline-chain.sh, which prints the original's rows and then the
#   Talos line, each with its own timeout (scripts/talos-statusline.sh does the
#   work; /talos:setup calls the same script). A statusLine without a command and
#   a settings file that does not parse are left alone, with a notice.
#   --no-statusline   skip the status-line step for every harness (one line says so)
#   --statusline-undo restore statusLine exactly as it was before the chain,
#                     delete the wrapper and the backup, then exit 0 (implies --global)
#   --harness antigravity / cursor wire the same statusLine in
#   ~/.gemini/antigravity-cli/settings.json (stack_with_default: true) and
#   ~/.cursor/cli-config.json, chained and undone like Claude's (state files
#   per harness); --harness pi writes ~/.pi/agent/extensions/talos-status.ts
#   (undo deletes it) (#1443). codex, gemini, opencode and generic have no
#   command hook: one line prints the tmux fallback and the manual command.
#   Nothing is written for a harness that was not selected.
#   Override: --harness claude forces the adapter; a list without claude
#   skips it. A skipped adapter never deletes or refreshes an existing
#   ~/.claude tree; the installer says so. --global prints one line saying
#   whether the adapter ran and why.
#
#   Pointer skills for ~/.agents/skills are written by one function,
#   install_agents_pointers, which runs (--global only) iff the --harness list
#   contains codex, pi, cursor or opencode, the harnesses that read that
#   user-level directory. There is no detection: no --harness, claude,
#   antigravity, gemini, generic and unknown names write nothing under
#   ~/.agents, and per-repo mode never does. For each entry of TALOS_COMMANDS it
#   writes ${TALOS_AGENTS_HOME:-$HOME/.agents}/skills/talos-<command>/SKILL.md, a
#   thin pointer (marker <!-- talos:pointer -->) telling the agent to read
#   ~/.talos/skills/<command>/SKILL.md, so there is no second playbook to drift.
#   A SKILL.md there without the marker is never overwritten, even though
#   --global overwrites by default; a symlink anywhere on the path is skipped
#   with a notice. TALOS_AGENTS_HOME is a developer/QA-only override (like
#   TALOS_HOME and CLAUDE_CONFIG_DIR) so a manual run never touches the real
#   ~/.agents.
#
# Per-repo config (after global install):
#   bash install.sh [target-repo-path] [--harness <list>]
#                   [--no-agents-md] [--import-agents-md]
#   Writes talos.pipeline.* config and, for every harness, the Talos block in
#   <target>/AGENTS.md (scripts/pipeline-instructions.sh: created, appended or
#   repaired between its markers; commit the file). No scripts are copied into
#   the repo. Relies on the global install at ~/.talos/.
#   agent-skills is vendored into <target>/.claude/skills/ and refreshed from
#   upstream on every re-install (--no-agent-skills opts out); a skill Talos did
#   not vendor is kept unless --force (see vendor_agent_skills).
#   TanStack Oracles (both modes, #1144): the latest @tanstack/oracles is fetched
#   with `npm pack` (TALOS_ORACLES_SOURCE=<dir>, a directory shaped like the
#   extracted package, replaces the fetch), its skills/ and docs/ are copied to
#   <target>/.claude/oracles/ (--global: $TALOS_HOME/oracles/), and one pointer
#   skill per upstream skill is written to <target>/.claude/skills/ (--global:
#   the Claude config's skills/, with the Claude adapter only); see
#   install_oracles. The repo's package.json is never touched. --no-oracles
#   opts out; a failed fetch prints one SKIPPED: line and the install goes on.
#   --no-agents-md      write no AGENTS.md.
#   --import-agents-md  also append an `@AGENTS.md` import to <target>/CLAUDE.md
#                       and <target>/GEMINI.md when they exist (never creates
#                       them, never writes the block into them).
#
# Vendored (legacy, back-compat):
#   Existing .claude/talos/ installs keep working with zero user action.
#   The scripts probe order includes .claude/talos/scripts at position 4, so old
#   vendored copies are still found. Only run install.sh --global first if you
#   want a fresh install to benefit from the new centralized location.
#
# Probe order (used by SKILL.md and all scripts):
#   1. $TALOS_HOME/scripts        -- explicit override (skipped when unset)
#   2. ~/.talos/scripts           -- global install (NEW)
#   3. $CLAUDE_PLUGIN_ROOT/scripts -- Claude Code plugin
#   4. .claude/talos/scripts      -- legacy vendored, back-compat
#   5. scripts                    -- Talos source repo
#
# Notes:
#   talos.pipeline.* config files are NEVER overwritten by any install mode.
#   Git history is never modified. Nothing is committed.
set -euo pipefail

SRC="$(cd "$(dirname "$0")" && pwd)"

# ── Native installer (the default) ───────────────────────────────────────────
# A new install and every update build cmd/talos from this checkout with the
# Go toolchain on PATH (the `go` line of go.mod or newer, CGO off; GOTOOLCHAIN
# defaults to local, so nothing is downloaded) into a private temp directory,
# then run that program's `talos install` with the same arguments (the flags
# above; internal/install is the implementation). A failed build installs
# nothing. --global publishes $TALOS_HOME/bin/talos by an atomic rename, so a
# running job or dashboard keeps the program it started from; a rebuild of the
# same source changes nothing. It never writes talos.pipeline.* or anything
# under scripts/: the shell scripts of an earlier install stay as they were,
# and the installer prints a notice while they are there.
#   --rollback [flags]   no build: run bin/talos.previous (the program the last
#                        update replaced) as `install --global [flags]`, which
#                        brings back its own program and playbooks and keeps
#                        the replaced one as talos.previous, so a second
#                        --rollback undoes the first. Pass the flags of the
#                        original install (--harness, --no-statusline, ...).
#   TALOS_INSTALLER=bash runs the v0.29.0 shell installer below instead (the
#                        way back to the scripts; the test suite uses it).
case "${TALOS_INSTALLER:-go}" in
  bash) ;;
  go)
    _native_rollback=false
    _native_global=false
    _native_args=()
    for _native_arg in "$@"; do
      case "$_native_arg" in
        --rollback) _native_rollback=true; continue ;;
        --global|--statusline-undo) _native_global=true ;;
      esac
      _native_args+=("$_native_arg")
    done
    if [ "$_native_rollback" = true ]; then
      _native_prev="${TALOS_HOME:-$HOME/.talos}/bin/talos.previous"
      if [ -L "$_native_prev" ] || [ ! -f "$_native_prev" ] || [ ! -x "$_native_prev" ]; then
        echo "error: no previous native program at $(printf '%q' "$_native_prev"); nothing was changed. To go further back, run install.sh --global from an older checkout, or TALOS_INSTALLER=bash bash install.sh --global for the shell installer." >&2
        exit 1
      fi
      [ "$_native_global" = true ] || _native_args=(--global ${_native_args[@]+"${_native_args[@]}"})
      echo "Rolling back to $(printf '%q' "$_native_prev")"
      exec "$_native_prev" install ${_native_args[@]+"${_native_args[@]}"}
    fi
    _native_go="$(sed -n 's/^go \([0-9][0-9.]*\)$/\1/p' "$SRC/go.mod" 2>/dev/null)"
    if ! command -v go >/dev/null 2>&1; then
      echo "error: Talos installs as a native program, built from this checkout: install Go ${_native_go:-} or newer (https://go.dev/dl/) and run this again; nothing was installed. TALOS_INSTALLER=bash bash install.sh runs the v0.29.0 shell installer instead." >&2
      exit 1
    fi
    _native_tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-install.XXXXXX")" || { echo "error: no temporary directory for the build; nothing was installed" >&2; exit 1; }
    trap 'rm -rf "$_native_tmp"' EXIT
    # `talos version` names the checkout's commit and whether it had changes.
    # Read only (no index refresh), and only when $SRC is itself the top of a
    # Git work tree: an unpacked archive inside another repository must not
    # take that repository's commit. The values are stamped with -X, so the
    # build never depends on a VCS tool (-buildvcs=false) and stays
    # reproducible; anything unreadable or malformed stamps nothing.
    _native_ldflags=""
    _native_top="$(git -C "$SRC" rev-parse --show-toplevel 2>/dev/null)" || _native_top=""
    if [ -n "$_native_top" ] && [ "$(cd "$_native_top" 2>/dev/null && pwd -P)" = "$(cd "$SRC" && pwd -P)" ]; then
      _native_rev="$(git -C "$SRC" rev-parse --verify --quiet 'HEAD^{commit}' 2>/dev/null)" || _native_rev=""
      if [[ "$_native_rev" =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] \
        && _native_status="$(git --no-optional-locks -C "$SRC" status --porcelain --untracked-files=normal 2>/dev/null)"; then
        _native_mod=false
        [ -z "$_native_status" ] || _native_mod=true
        _native_ldflags="-X github.com/benmarte/talos/internal/buildinfo.revision=$_native_rev -X github.com/benmarte/talos/internal/buildinfo.modified=$_native_mod"
      fi
    fi
    echo "Building Talos from $(printf '%q' "$SRC") ($(go version 2>/dev/null || echo go))"
    if ! (cd "$SRC" && GOTOOLCHAIN="${GOTOOLCHAIN:-local}" CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "$_native_ldflags" -o "$_native_tmp/talos" ./cmd/talos); then
      echo "error: the build failed (it needs Go ${_native_go:-} or newer); nothing was installed. TALOS_INSTALLER=bash bash install.sh runs the v0.29.0 shell installer instead." >&2
      exit 1
    fi
    _native_rc=0
    "$_native_tmp/talos" install ${_native_args[@]+"${_native_args[@]}"} || _native_rc=$?
    exit "$_native_rc"
    ;;
  *)
    echo "error: TALOS_INSTALLER must be go (the default) or bash" >&2
    exit 1
    ;;
esac
# printable <text> -- <text> with every control character replaced by `?`, for
# paths, arguments and tool output echoed to the terminal (the install log must
# not carry an injected escape sequence). It lives in scripts/pipeline-paths.sh,
# shared with pipeline-instructions.sh (#1014). Sourced first: the argument
# parser below echoes with it.
if [ -f "$SRC/scripts/pipeline-paths.sh" ]; then
  # shellcheck source=scripts/pipeline-paths.sh
  . "$SRC/scripts/pipeline-paths.sh"
else
  echo "error: $SRC/scripts/pipeline-paths.sh is missing; this is not a complete Talos source tree" >&2
  exit 1
fi
TARGET=""
FORCE_MODE=""       # "overwrite" | "no-overwrite" | "" (default varies by mode)
# --harness: raw value, whether it was given (an empty value is an error, so it
# cannot double as "not given"), and the normalized comma-separated list.
HARNESS_RAW=""
HARNESS_GIVEN=false
HARNESSES=""
KNOWN_HARNESSES="claude codex gemini antigravity pi cursor opencode generic"
WITH_SKILLS=true
WITH_ORACLES=true
GLOBAL=false
WRITE_AGENTS_MD=true
IMPORT_AGENTS_MD=false
KEEP_MARKETPLACE=false
NO_STATUSLINE=false
STATUSLINE_UNDO=false
LOCAL_PLUGIN=false
WITH_BROWSER=false
AGENT_SKILLS_REPO="${TALOS_AGENT_SKILLS_REPO:-https://github.com/addyosmani/agent-skills}"

expect_harness=false
for arg in "$@"; do
  if [ "$expect_harness" = "true" ]; then
    case "$arg" in
      -*) echo "error: --harness needs a value (got '$(printable "$arg")')" >&2; exit 1 ;;
    esac
    HARNESS_RAW="$arg"; HARNESS_GIVEN=true; expect_harness=false; continue
  fi
  case "$arg" in
    --global)          GLOBAL=true ;;
    --force)           FORCE_MODE="overwrite" ;;
    --no-overwrite)    FORCE_MODE="no-overwrite" ;;
    --no-agent-skills) WITH_SKILLS=false ;;
    --no-oracles)      WITH_ORACLES=false ;;
    --no-agents-md)    WRITE_AGENTS_MD=false ;;
    --import-agents-md) IMPORT_AGENTS_MD=true ;;
    --no-legacy-aliases) ;;  # gone in #553 (no alias is installed any more); accepted so an old command line still runs
    --keep-marketplace)  KEEP_MARKETPLACE=true ;;
    --no-statusline)     NO_STATUSLINE=true ;;
    --statusline-undo)   STATUSLINE_UNDO=true; GLOBAL=true ;;
    --local-plugin)      LOCAL_PLUGIN=true ;;
    --with-browser)      WITH_BROWSER=true ;;
    --harness)       expect_harness=true ;;
    --harness=*)       HARNESS_RAW="${arg#*=}"; HARNESS_GIVEN=true ;;
    *)                 [ -z "$TARGET" ] && TARGET="$arg" ;;
  esac
done
if [ "$expect_harness" = "true" ]; then
  echo "error: --harness needs a value" >&2; exit 1
fi

# --local-plugin registers the plugin, which only --global does (#591).
if [ "$LOCAL_PLUGIN" = "true" ] && [ "$GLOBAL" != "true" ]; then
  echo "notice: --local-plugin only applies with --global (it registers the Claude Code plugin); ignored."
fi

# --force as typed: --global overwrites by default, but a user's own skill where
# an Oracles pointer would go still needs the flag (#1144).
FORCE_GIVEN=false
[ "$FORCE_MODE" = "overwrite" ] && FORCE_GIVEN=true

# Default overwrite semantics:
#   --global:   overwrite by default (re-run = update); --no-overwrite opts out.
#   per-repo:   skip-if-exists by default; --force opts in.
if [ "$GLOBAL" = "true" ]; then
  [ -z "$FORCE_MODE" ] && FORCE_MODE="overwrite"
else
  [ -z "$FORCE_MODE" ] && FORCE_MODE="no-overwrite"
fi
FORCE=false
[ "$FORCE_MODE" = "overwrite" ] && FORCE=true

# Validate and normalize --harness before anything is written. Unknown names
# that match [a-z0-9-]+ become "generic" (the normalized list is what is passed
# on, so an unknown name can never trigger a harness-specific notice downstream).
if [ "$HARNESS_GIVEN" = "true" ]; then
  case ",$HARNESS_RAW," in
    *,,*) echo "error: --harness has an empty item in '$(printable "$HARNESS_RAW")'. Known: ${KNOWN_HARNESSES// /, }" >&2; exit 1 ;;
  esac
  _rest="$HARNESS_RAW"
  while :; do
    _h="${_rest%%,*}"
    case "$_h" in
      *[!abcdefghijklmnopqrstuvwxyz0123456789-]*) echo "error: invalid --harness name '$(printable "$_h")' (lower-case letters, digits and - only). Known: ${KNOWN_HARNESSES// /, }" >&2; exit 1 ;;
    esac
    case " $KNOWN_HARNESSES " in
      *" $_h "*) ;;
      *) echo "note: unknown harness '$(printable "$_h")' treated as generic; set agents.runner: custom with agents.runner_cmd to drive it."
         _h="generic" ;;
    esac
    case ",$HARNESSES," in
      *",$_h,"*) ;;
      *) HARNESSES="${HARNESSES:+$HARNESSES,}$_h" ;;
    esac
    case "$_rest" in *,*) _rest="${_rest#*,}" ;; *) break ;; esac
  done
fi

has_harness() { case ",$HARNESSES," in *",$1,"*) return 0 ;; esac; return 1; }

# Decide whether the Claude adapter runs, and why (CLAUDE_ADAPTER, CLAUDE_WHY).
# Explicit list: runs iff it contains claude. No list: runs iff Claude is
# detected by any one of three signals (never `claude` on PATH alone: an
# existing ~/.claude, which every earlier --global created, must keep updating).
CLAUDE_DIR="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
claude_decide() {
  if [ "$HARNESS_GIVEN" = "true" ]; then
    if has_harness claude; then
      CLAUDE_ADAPTER=true;  CLAUDE_WHY="selected: --harness includes claude"
    else
      CLAUDE_ADAPTER=false; CLAUDE_WHY="not selected: --harness list has no claude"
    fi
  elif [ -n "${CLAUDE_CONFIG_DIR:-}" ]; then
    CLAUDE_ADAPTER=true;  CLAUDE_WHY="detected: CLAUDE_CONFIG_DIR is set"
  elif [ -d "$CLAUDE_DIR" ]; then
    CLAUDE_ADAPTER=true;  CLAUDE_WHY="detected: $CLAUDE_DIR exists"
  elif command -v claude >/dev/null 2>&1; then
    CLAUDE_ADAPTER=true;  CLAUDE_WHY="detected: claude is on PATH"
  else
    CLAUDE_ADAPTER=false; CLAUDE_WHY="not detected: no CLAUDE_CONFIG_DIR, no $CLAUDE_DIR, no claude on PATH"
  fi
}
claude_decide

# Harnesses that read user-level skills from ~/.agents/skills (no detection; the
# list must name one of them). Gemini CLI is deliberately absent: its file tools
# are confined to the workspace, so a skill cannot make it read ~/.talos.
AGENTS_POINTER_HARNESSES="codex pi cursor opencode"
AGENTS_DIR="${TALOS_AGENTS_HOME:-$HOME/.agents}"
AGENTS_POINTER_MARKER='<!-- talos:pointer -->'

# ── Install manifest (#579) ──────────────────────────────────────────────────
# _SHIPPED holds the paths (relative to $TALOS_HOME_DIR) this --global run ships
# under the managed trees; prune_and_write_manifest compares it with the previous
# run's manifest, removes what is no longer shipped, then records it.
_SHIPPED=()
ship() { _SHIPPED+=("$1"); }

# _manifest_entry_ok <rel> -- a previous-manifest entry may be acted on only when
# it is relative, has no `..` component and sits in a managed tree.
_manifest_entry_ok() {
  case "$1" in
    /*|..|../*|*/..|*/../*) return 1 ;;
    scripts/?*|templates/?*|skills/*/refs/?*|buzz-plugin/?*) return 0 ;;
  esac
  return 1
}

prune_and_write_manifest() {
  local manifest="$TALOS_HOME_DIR/.install-manifest" rel shipped_nl tmp
  shipped_nl="$(printf '%s\n' "${_SHIPPED[@]}")"
  if [ -f "$manifest" ] && [ ! -L "$manifest" ]; then
    while IFS= read -r rel || [ -n "$rel" ]; do
      [ -n "$rel" ] || continue
      _manifest_entry_ok "$rel" || continue
      grep -Fxq -- "$rel" <<<"$shipped_nl" && continue
      if [ -f "$TALOS_HOME_DIR/$rel" ] && [ ! -L "$TALOS_HOME_DIR/$rel" ]; then
        rm -f -- "${TALOS_HOME_DIR:?}/$rel"
        echo "  removed (no longer shipped): $(printable "$rel")"
      fi
    done < "$manifest"
  fi
  tmp="$(mktemp "$TALOS_HOME_DIR/.install-manifest.XXXXXX")" || {
    echo "  notice: could not write $(printable "$manifest"); stale files will not be pruned on the next run" >&2
    return 0
  }
  printf '%s\n' "$shipped_nl" > "$tmp"
  mv -f "$tmp" "$manifest"
}

# ── install_file helper ───────────────────────────────────────────────────────
# copy_atomic <src> <dest> -- copy beside the destination and rename over it
# (#977): a process that has the old file open keeps it, the next reader gets the
# new one. A failed copy leaves the destination as it was and removes the temp
# file. Returns 1 on any failure (callers may run it in a `||` or `if`, where
# set -e is off, so every step is checked).
copy_atomic() {
  local src="$1" dest="$2" dir tmp mode
  dir="$(dirname "$dest")"
  mkdir -p "$dir" || return 1
  tmp="$(mktemp "$dir/.install-file.XXXXXX")" || return 1
  # mktemp makes a 0600 file; give it the mode a plain cp would have created.
  mode=$(( 0666 & ~$(umask) ))
  [ -x "$src" ] && mode=$(( 0777 & ~$(umask) ))
  if ! { cp "$src" "$tmp" && chmod "$(printf '%o' "$mode")" "$tmp" && mv -f "$tmp" "$dest"; }; then
    rm -f "$tmp"
    return 1
  fi
}

install_file() {
  local src="$1" dest="$2"
  if [ -f "$dest" ] && [ "$FORCE" = "false" ]; then
    echo "  skip (exists): $(printable "$dest")  (pass --force to overwrite)"
    return
  fi
  copy_atomic "$src" "$dest" || return 1
  echo "  installed: $(printable "$dest")"
}

# install_file_fresh <src> <dest> -- install a generated artifact that must
# match the version that installed it: always copy_atomic, even where
# install_file would skip (the per-repo default, or --no-overwrite). The JSON
# Schema is generated from the defaults table, so a stale copy after an
# upgrade is worse than the (meaningless) edit a skip would preserve.
install_file_fresh() {
  local src="$1" dest="$2"
  copy_atomic "$src" "$dest" || return 1
  echo "  installed: $(printable "$dest")"
}
# ── agent-skills, per repo (#1092) ───────────────────────────────────────────
# vendor_agent_skills <clone> <skills-dir> -- copy every skills/<name>/SKILL.md of
# the upstream clone into <skills-dir>/<name>/. What Talos vendored is recorded in
# <skills-dir>/.agent-skills-manifest (one name per line, sorted), and a listed
# skill is overwritten on every re-install. With no manifest, a licence copy left
# by an earlier install means every existing upstream-named skill is vendored.
# Any other existing SKILL.md is the user's own: skipped unless --force. The
# manifest is written even when empty, before the licence, so a later run never
# takes a skipped skill for a vendored one. Never fatal.
vendor_agent_skills() {
  local clone="$1" skills="$2"
  local manifest="$2/.agent-skills-manifest"
  local legacy=false prev="" kept="" new=0 updated=0 skill_dir name dest lic tmp existed
  if [ -f "$manifest" ]; then
    prev="$(tr -d '\r' < "$manifest")"
  elif [ -f "$skills/AGENT-SKILLS-LICENSE" ]; then
    legacy=true
  fi
  for skill_dir in "$clone/skills"/*/; do
    [ -f "$skill_dir/SKILL.md" ] || continue
    name="$(basename "$skill_dir")"
    dest="$skills/$name/SKILL.md"
    existed=false
    if [ -f "$dest" ]; then
      existed=true
      if [ "$FORCE" = "false" ]; then
        if [ "$legacy" = "false" ] && ! grep -Fxq -- "$name" <<<"$prev"; then
          echo "  skip (exists): $(printable "$dest")"
          continue
        fi
        # A link is the user's doing: never write through or replace it.
        if [ -L "$skills/$name" ] || [ -L "$dest" ]; then
          echo "  skip (symlink): $(printable "$dest")  (pass --force to overwrite)"
          kept="$kept$name"$'\n'
          continue
        fi
      fi
    fi
    if copy_atomic "$skill_dir/SKILL.md" "$dest"; then
      kept="$kept$name"$'\n'
      if [ "$existed" = "true" ]; then updated=$((updated + 1)); else new=$((new + 1)); fi
    else
      echo "  notice: could not write $(printable "$dest")"
      [ "$existed" = "true" ] && kept="$kept$name"$'\n'
    fi
  done
  # A listed skill upstream no longer ships stays on disk, and stays listed.
  while IFS= read -r name || [ -n "$name" ]; do
    case "$name" in ""|.*|*/*) continue ;; esac
    [ -f "$clone/skills/$name/SKILL.md" ] && continue
    [ -f "$skills/$name/SKILL.md" ] || continue
    echo "  agent-skills: no longer upstream: $(printable "$name")"
    kept="$kept$name"$'\n'
  done <<<"$prev"
  mkdir -p "$skills" 2>/dev/null || true
  if tmp="$(mktemp "$skills/.install-file.XXXXXX" 2>/dev/null)" \
     && printf '%s' "$kept" | LC_ALL=C sort -u > "$tmp" \
     && chmod "$(printf '%o' $(( 0666 & ~$(umask) )))" "$tmp" \
     && mv -f "$tmp" "$manifest"; then
    # Ship the licence alongside the copy -- this is third-party MIT content.
    for lic in LICENSE LICENSE.md; do
      if [ -f "$clone/$lic" ]; then
        cp "$clone/$lic" "$skills/AGENT-SKILLS-LICENSE" \
          || echo "  notice: could not write $(printable "$skills")/AGENT-SKILLS-LICENSE"
        break
      fi
    done
  else
    [ -n "${tmp:-}" ] && rm -f "$tmp"
    echo "  notice: could not write $(printable "$manifest")"
  fi
  echo "  installed: $new new, updated: $updated skill(s) into $(printable "$skills")/"
}

# ── TanStack Oracles (#1144) ─────────────────────────────────────────────────
# Talos ships @tanstack/oracles' agent skills at upstream's latest. The package's
# skills/ and docs/ are vendored together (the skills link ../../docs/...), and
# each skill gets a pointer that prefers the copy in the repo's own node_modules,
# which matches the release the repo pins. The repo's dependencies are never
# added or upgraded. Never fatal. These functions run inside `if`/`||`, where
# set -e is off, so every step is checked.
ORACLES_PKG="@tanstack/oracles"
ORACLES_SRC=""       # the extracted package (oracles_fetch)
ORACLES_VERSION=""   # its package.json version (oracles_vendor)
ORACLES_WHY=""       # why a step failed, for the SKIPPED: line

# oracles_fetch <scratch-dir> -- set ORACLES_SRC to TALOS_ORACLES_SOURCE, or to
# the latest package, fetched with `npm pack` and extracted in the scratch dir.
oracles_fetch() {
  local tmp="$1" out
  if [ -n "${TALOS_ORACLES_SOURCE:-}" ]; then
    ORACLES_SRC="$TALOS_ORACLES_SOURCE"
    [ -d "$ORACLES_SRC" ] && return 0
    ORACLES_WHY="TALOS_ORACLES_SOURCE is not a directory: $ORACLES_SRC"
    return 1
  fi
  command -v npm >/dev/null 2>&1 || { ORACLES_WHY="npm not found"; return 1; }
  if ! out="$(cd "$tmp" && npm pack "$ORACLES_PKG@latest" </dev/null 2>&1)"; then
    ORACLES_WHY="'npm pack $ORACLES_PKG@latest' failed: $(printf '%s\n' "$out" | sed -n 1p | LC_ALL=C cut -c1-200)"
    return 1
  fi
  set -- "$tmp"/*.tgz
  if [ ! -f "$1" ] || ! tar -xzf "$1" -C "$tmp" >/dev/null 2>&1; then
    ORACLES_WHY="the $ORACLES_PKG tarball could not be extracted"
    return 1
  fi
  ORACLES_SRC="$tmp/package"
  [ ! -L "$ORACLES_SRC" ] || { ORACLES_WHY="the $ORACLES_PKG tarball's package/ is a symlink; nothing was copied"; return 1; }
}

# oracles_vendor <tree-dir> -- replace <tree-dir>'s skills/, docs/, VERSION and
# LICENSE with ORACLES_SRC's: Talos's copy of upstream content, rewritten on
# every install (any other file there is left alone). The copy is staged first,
# so a package that cannot be copied leaves the previous tree. A package holding
# any symlink is refused before anything is read from it (cp would follow one to
# a local file), and a symlinked <tree-dir> is not written through.
oracles_vendor() {
  local tree="$1" stage part links rc=0
  links="$(find "$ORACLES_SRC/." -type l 2>/dev/null)" \
    || { ORACLES_WHY="could not scan $ORACLES_SRC for symlinks"; return 1; }
  [ -z "$links" ] || { ORACLES_WHY="$ORACLES_SRC holds a symlink; nothing was copied"; return 1; }
  command -v python3 >/dev/null 2>&1 || { ORACLES_WHY="python3 not found"; return 1; }
  ORACLES_VERSION="$(python3 -I -c '
import json, re, sys
v = json.load(open(sys.argv[1], encoding="utf-8"))["version"]
if not isinstance(v, str) or not re.fullmatch(r"[0-9A-Za-z.+-]+", v):
    sys.exit(1)
print(v)' "$ORACLES_SRC/package.json" 2>/dev/null)" \
    || { ORACLES_WHY="no usable version in $ORACLES_SRC/package.json"; return 1; }
  if [ ! -d "$ORACLES_SRC/skills" ] || [ ! -d "$ORACLES_SRC/docs" ]; then
    ORACLES_WHY="$ORACLES_SRC has no skills/ and docs/"
    return 1
  fi
  [ -L "$tree" ] && { ORACLES_WHY="$tree is a symlink; nothing was written through it"; return 1; }
  ORACLES_WHY="could not copy the package into $tree"
  mkdir -p "$tree" 2>/dev/null || return 1
  stage="$(mktemp -d "$tree/.install-oracles.XXXXXX" 2>/dev/null)" || return 1
  [ -n "$stage" ] || return 1
  if mkdir "$stage/skills" "$stage/docs" \
     && cp -R "$ORACLES_SRC/skills/." "$stage/skills/" \
     && cp -R "$ORACLES_SRC/docs/." "$stage/docs/" \
     && printf '%s\n' "$ORACLES_VERSION" > "$stage/VERSION" \
     && { [ ! -f "$ORACLES_SRC/LICENSE" ] || cp "$ORACLES_SRC/LICENSE" "$stage/LICENSE"; }; then
    for part in skills docs VERSION LICENSE; do
      # rm first: mv onto a symlinked directory would move into its target.
      rm -rf "${tree:?}/${part:?}" || rc=1
      [ ! -e "$stage/$part" ] || mv "$stage/$part" "$tree/$part" || rc=1
    done
  else
    rc=1
  fi
  rm -rf "${stage:?}"
  return "$rc"
}

# oracles_frontmatter <SKILL.md> -- its name: and description: lines, byte for
# byte, with the indented lines of a value that continues.
oracles_frontmatter() {
  awk 'NR == 1 { if ($0 !~ /^---\r?$/) exit; next }
       /^---\r?$/ { exit }
       /^(name|description):/ { keep = 1; print; next }
       keep && /^[ \t]/ { print; next }
       { keep = 0 }' "$1"
}

# oracles_pointer <name> <fallback-dir> <frontmatter> -- the pointer skill's text.
oracles_pointer() {
  printf -- '---\n%s\n---\n' "$3"
  printf 'This is a Talos pointer to a TanStack Oracles skill; the skill is not copied here.\n'
  printf 'When `node_modules/@tanstack/oracles/skills/%s/SKILL.md` exists, read it in full and follow it: it matches the release this repo pins.\n' "$1"
  printf 'Otherwise read `%s/skills/%s/SKILL.md` in full and follow it.\n' "$2" "$1"
  printf 'Resolve its relative links from the file you read.\n'
}

# oracles_pointers <scratch-dir> <tree-dir> <skills-dir> <fallback-dir> -- one
# pointer per vendored skill; <fallback-dir> is <tree-dir> as the pointer names
# it. The pointers written are recorded in <skills-dir>/.oracles-manifest (one
# name per line, sorted) and a listed one is rewritten on every re-install; any
# other existing SKILL.md is the user's own, kept unless --force was passed. A
# symlink is never written through, with or without --force.
oracles_pointers() {
  local tmp="$1" tree="$2" skills="$3" fallback="$4"
  local manifest="$3/.oracles-manifest" prev="" kept="" count=0 skill_dir name dest fm listed
  [ -f "$manifest" ] && prev="$(tr -d '\r' < "$manifest")"
  for skill_dir in "$tree/skills"/*/; do
    [ -f "${skill_dir}SKILL.md" ] || continue
    name="$(basename "$skill_dir")"
    case "$name" in
      .*|*[!A-Za-z0-9._-]*) echo "  oracles: notice: unusable skill name, no pointer: $(printable "$name")"; continue ;;
    esac
    dest="$skills/$name/SKILL.md"
    listed=false
    grep -Fxq -- "$name" <<<"$prev" && listed=true
    fm="$(oracles_frontmatter "${skill_dir}SKILL.md")"
    if [ -L "$skills/$name" ] || [ -L "$dest" ]; then
      echo "  skip (symlink): $(printable "$dest")"
    elif [ -e "$dest" ] && [ "$listed" = "false" ] && [ "$FORCE_GIVEN" = "false" ]; then
      echo "  skip (exists): $(printable "$dest")  (pass --force to overwrite)"
    elif ! grep -q '^name:' <<<"$fm" || ! grep -q '^description:' <<<"$fm"; then
      echo "  oracles: notice: no name: and description: in skill $(printable "$name"), no pointer written"
    elif [ ! -d "$dest" ] \
         && oracles_pointer "$name" "$fallback" "$fm" > "$tmp/pointer" \
         && copy_atomic "$tmp/pointer" "$dest"; then
      kept="$kept$name"$'\n'
      count=$((count + 1))
      continue
    else
      echo "  oracles: notice: could not write $(printable "$dest")"
    fi
    [ "$listed" = "true" ] && kept="$kept$name"$'\n'
  done
  # A listed pointer upstream no longer ships stays on disk, and stays listed.
  while IFS= read -r name || [ -n "$name" ]; do
    case "$name" in ""|.*|*/*) continue ;; esac
    [ -f "$tree/skills/$name/SKILL.md" ] && continue
    [ -f "$skills/$name/SKILL.md" ] || continue
    echo "  oracles: no longer upstream: $(printable "$name")"
    kept="$kept$name"$'\n'
  done <<<"$prev"
  if ! { printf '%s' "$kept" | LC_ALL=C sort -u > "$tmp/manifest" && copy_atomic "$tmp/manifest" "$manifest"; }; then
    echo "  oracles: notice: could not write $(printable "$manifest")"
  fi
  echo "oracles: $ORACLES_VERSION ($ORACLES_PKG), $count skill(s) into $(printable "$skills")/"
}

# install_oracles <tree-dir> <skills-dir> <fallback-dir> -- the whole step. An
# empty <skills-dir> vendors the tree and writes no pointers.
install_oracles() {
  local tree="$1" skills="$2" fallback="$3" tmp
  echo ""
  if [ "$WITH_ORACLES" != "true" ]; then
    echo "oracles: skipped (--no-oracles)"
    return 0
  fi
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-oracles.XXXXXX" 2>/dev/null)" || tmp=""
  if [ -z "$tmp" ]; then
    echo "oracles: SKIPPED: no temporary directory"
    return 0
  fi
  if ! { oracles_fetch "$tmp" && oracles_vendor "$tree"; }; then
    echo "oracles: SKIPPED: $(printable "$ORACLES_WHY")"
  elif [ -n "$skills" ]; then
    oracles_pointers "$tmp" "$tree" "$skills" "$fallback"
  else
    echo "oracles: $ORACLES_VERSION ($ORACLES_PKG) into $(printable "$tree")/; no pointer skills (Claude Code adapter skipped)"
  fi
  rm -rf "${tmp:?}"
}

# install_global_oracles <skills-dir> -- --global: the tree goes to
# $TALOS_HOME/oracles/ and the pointers name it by absolute path.
install_global_oracles() {
  local tree="$TALOS_HOME_DIR/oracles"
  case "$tree" in /*) ;; *) tree="$PWD/$tree" ;; esac
  install_oracles "$tree" "$1" "$tree"
}

# ── Claude adapter ────────────────────────────────────────────────────────────
# Role profiles: the stage roles and the scorer judge, in install order (--global
# copies each to ~/.talos/agents/ and, with the Claude adapter, to the Claude
# agents dir). retro's profile is templates/prompts/retro.md (ships with templates/).
TALOS_AGENT_ROLES="validator pm developer qa reviewer security adversarial docs planner designer scorer"

# agent_source <role> -- the profile source: $SRC/agents first, then $SRC/.claude/agents.
agent_source() {
  local f
  for f in "$SRC/agents/$1.md" "$SRC/.claude/agents/$1.md"; do
    if [ -f "$f" ]; then printf '%s\n' "$f"; return 0; fi
  done
  return 1
}

# claude_marketplace_state -- how the Claude config knows the `talos`
# marketplace: "absent", "dir<TAB><path>", "other<TAB><source>", or "unknown"
# when the list cannot be read or parsed (never guess from that). Reads
# `claude plugin marketplace list --json`, so it only ever sees $CLAUDE_DIR.
claude_marketplace_state() {
  local json
  command -v python3 >/dev/null 2>&1 || { echo unknown; return 0; }
  json="$(claude plugin marketplace list --json </dev/null 2>/dev/null)" || { echo unknown; return 0; }
  printf '%s' "$json" | python3 -I -c '
import json, sys
try:
    data = json.load(sys.stdin)
except Exception:
    print("unknown"); sys.exit(0)
if not isinstance(data, list):
    print("unknown"); sys.exit(0)
for e in data:
    if isinstance(e, dict) and e.get("name") == "talos":
        path = e.get("path")
        if e.get("source") == "directory" and isinstance(path, str) and path and "\n" not in path and "\t" not in path:
            print("dir\t" + path)
        else:
            src = str(e.get("source", "?")).replace("\n", " ").replace("\t", " ")
            print("other\t" + src)
        break
else:
    print("absent")
' || echo unknown
}

# install_claude_plugin -- register this checkout as the `talos` Claude Code
# plugin (a local directory marketplace plus `claude plugin install`), so
# /talos:pipeline and /talos:setup exist for a global install as
# they do for a marketplace install (#335). Claude Code gives the plugin:skill
# form to plugin skills only, so copying SKILL.md files cannot do it. Never
# fatal: every step is guarded, and CLAUDE_PLUGIN_REGISTERED stays false unless
# `claude plugin install` exited 0, which is what allows stale-copy deletions.
# Some Claude Code versions load a versioned copy of the plugin, others read a
# directory marketplace's folder (#1295), so a successful install is always
# followed by `claude plugin update talos@talos`; installing the plugin also
# installs its agent-skills dependency from GitHub (network).
# CLAUDE_PLUGIN_FROM is where the registered plugin comes from, for the closing
# note: this checkout, or the marketplace that was left as is.
CLAUDE_PLUGIN_REGISTERED=false
CLAUDE_PLUGIN_FROM=""

# update_talos_plugin -- `claude plugin install` leaves an already-installed
# plugin as it is, so ask for the current version (#1295). Exit 0 also covers
# "already up to date", so success never claims a change. Never fatal.
update_talos_plugin() {
  local out
  if out="$(claude plugin update talos@talos --json </dev/null 2>&1)"; then
    echo "    talos: update check finished (talos@talos); nothing changes if it was already current"
  else
    echo "    notice: 'claude plugin update talos@talos' failed: $(printable "$(printf '%s' "$out" | tail -n 1 | LC_ALL=C cut -c1-200)") -- to update it yourself: claude plugin update talos@talos"
  fi
  echo "    to see which files Claude Code uses: claude plugin list --json, talos@talos entry. If readFromFolder is set, it reads the marketplace folder and installPath may be an old copy; if not, it loads the copy at installPath."
}

# update_agent_skills_plugin -- `claude plugin install` leaves an installed
# dependency as it is, so ask for upstream's latest (#1092). Never fatal.
update_agent_skills_plugin() {
  local out
  if out="$(claude plugin update agent-skills@talos --json </dev/null 2>&1)"; then
    echo "    agent-skills: updated to the latest (agent-skills@talos)"
  else
    echo "    notice: 'claude plugin update agent-skills@talos' failed: $(printable "$(printf '%s' "$out" | tail -n 1 | LC_ALL=C cut -c1-200)") -- to update it yourself: claude plugin update agent-skills@talos"
  fi
}

install_claude_plugin() {
  local state kind val out here there src_p val_p kept=false
  src_p="$(printable "$SRC")"
  # The path as one shell word, for a command the user pastes (#591). The quote
  # and its escape go through variables: bash 3.2 and 5 read a literal quote
  # inside a double-quoted ${var//...} differently.
  local sq="'" sq_esc="'\\''"
  local src_q="'${src_p//$sq/$sq_esc}'"
  local manual="register it from inside Claude Code: /plugin marketplace add $src_p, then /plugin install talos@talos"
  CLAUDE_PLUGIN_REGISTERED=false
  echo "  Plugin (/talos:<command>):"
  if ! command -v claude >/dev/null 2>&1; then
    echo "    notice: claude is not on PATH, so the talos plugin was not registered and there are no /talos:* commands yet; $manual."
    return 0
  fi
  if ! claude plugin --help >/dev/null 2>&1 </dev/null; then
    echo "    notice: this Claude Code has no 'claude plugin' subcommand (update it), so the talos plugin was not registered; $manual."
    return 0
  fi
  if [ ! -f "$SRC/.claude-plugin/marketplace.json" ]; then
    echo "    notice: $src_p/.claude-plugin/marketplace.json not found, so the talos plugin was not registered."
    return 0
  fi
  state="$(claude_marketplace_state)" || state="unknown"
  kind="${state%%$'\t'*}"; val=""
  case "$state" in *$'\t'*) val="${state#*$'\t'}" ;; esac
  val_p="$(printable "$val")"
  case "$kind" in
    absent) ;;
    dir)
      here="$(cd "$SRC" 2>/dev/null && pwd -P)" || here="$SRC"
      there="$(cd "$val" 2>/dev/null && pwd -P)" || there="$val"
      if [ "$here" = "$there" ]; then
        kind="same"
      elif [ "$LOCAL_PLUGIN" = "true" ]; then
        :  # an explicit request: repoint below, over --keep-marketplace and --no-overwrite
      elif [ "$KEEP_MARKETPLACE" = "true" ]; then
        echo "    notice: the talos marketplace points at $val_p, not this checkout ($src_p); left as is (--keep-marketplace), so /talos:* installs from there."
        kind="same"; kept=true
      elif [ "$FORCE" = "false" ]; then
        echo "    notice: the talos marketplace points at $val_p, not this checkout ($src_p); left as is (--no-overwrite), so /talos:* installs from there."
        kind="same"; kept=true
      fi ;;
    other)
      # A github or other non-directory source already provides the namespace:
      # re-adding would silently repoint it at this checkout, so leave it, unless
      # --local-plugin asks for exactly that (remove first: re-adding a name from
      # another source is not known to replace it).
      if [ "$LOCAL_PLUGIN" != "true" ]; then
        echo "    notice: the talos marketplace is already registered from a non-directory source ($val_p); left as is (pass --local-plugin to track this checkout instead)."
        kind="same"; kept=true
      elif ! out="$(claude plugin marketplace remove talos --json </dev/null 2>&1)"; then
        echo "    notice: 'claude plugin marketplace remove' failed, so the talos marketplace ($val_p) and plugin were left as they were: $(printable "$(printf '%s' "$out" | tail -n 1 | cut -c1-200)")"
        echo "            To track this checkout yourself: claude plugin marketplace remove talos, then claude plugin marketplace add $src_q, then claude plugin install talos@talos."
        return 0
      fi ;;
    *)
      echo "    notice: could not read 'claude plugin marketplace list --json', so the talos plugin was not registered; $manual."
      return 0 ;;
  esac
  if [ "$LOCAL_PLUGIN" = "true" ]; then
    echo "    --local-plugin: the talos marketplace is this checkout ($src_p). To switch back to the GitHub release source:"
    echo "      claude plugin marketplace remove talos"
    echo "      claude plugin marketplace add benmarte/talos"
    echo "      claude plugin install talos@talos"
  fi
  if [ "$kind" != "same" ]; then
    if out="$(claude plugin marketplace add "$SRC" --json </dev/null 2>&1)"; then
      if [ "$kind" = "dir" ]; then
        echo "    marketplace: talos repointed from $val_p to $src_p (pass --keep-marketplace to leave an existing registration as it is)"
      else
        echo "    marketplace: talos added from $src_p"
      fi
    else
      echo "    notice: 'claude plugin marketplace add' failed, so the talos plugin was not registered: $(printable "$(printf '%s' "$out" | tail -n 1 | cut -c1-200)")"
      # Still "other" here only after --local-plugin removed that registration (#591).
      if [ "$kind" = "other" ]; then
        echo "            the previous talos registration (source: $val_p) was already removed. To put it back: claude plugin marketplace add benmarte/talos, then claude plugin install talos@talos."
      fi
      return 0
    fi
  fi
  echo "    note: installing the plugin also installs its agent-skills dependency (github.com/addyosmani/agent-skills, needs network), even with --no-agent-skills."
  if out="$(claude plugin install talos@talos --json </dev/null 2>&1)"; then
    CLAUDE_PLUGIN_REGISTERED=true
    if [ "$kept" = "true" ]; then
      # The marketplace was left as is above, so the plugin is not this checkout.
      CLAUDE_PLUGIN_FROM="the talos marketplace left as is ($val_p)"
      echo "    registered: talos@talos (user scope), from $CLAUDE_PLUGIN_FROM, not from this checkout ($src_p), so edits here do not reach /talos:*; pass --local-plugin to track this checkout instead."
    else
      # One truth for the default path and --local-plugin: the marketplace is
      # this checkout; whether Claude Code reads it or a versioned copy depends
      # on the Claude Code version (#1295).
      local rerun="install.sh --global"
      [ "$LOCAL_PLUGIN" = "true" ] && rerun="install.sh --global --local-plugin"
      CLAUDE_PLUGIN_FROM="this checkout ($src_p)"
      echo "    registered: talos@talos (user scope). The marketplace is the local checkout $src_p; depending on its version, Claude Code reads the plugin from that folder or from a versioned copy, so restart open Claude Code sessions (or run /reload-plugins) to load it; re-run $rerun from the new location if you move it."
    fi
    update_talos_plugin
    [ "$WITH_SKILLS" = "true" ] && update_agent_skills_plugin
  else
    echo "    notice: 'claude plugin install talos@talos' failed: $(printable "$(printf '%s' "$out" | tail -n 1 | cut -c1-200)")"
    echo "            Nothing was deleted. After fixing that, re-run this installer or $manual."
  fi
  return 0
}

# Retired bare skills (#335, #553): the pre-namespace names /pipeline and
# /pipeline-setup were thin alias skills at ~/.claude/skills/<name>/SKILL.md
# carrying ALIAS_MARKER. They are no longer installed; an older install's copy
# is removed below.
ALIAS_MARKER='<!-- talos:alias -->'

# is_talos_full_copy <file> <frontmatter name> -- a copy an installer from
# before #335 wrote: a plain file whose frontmatter `name:` is the given command
# name and whose text names a Talos script or config file. That pair is the
# whole test for "a Talos copy that predates the alias marker"; a skill that
# merely shares the directory name does not match it.
is_talos_full_copy() {
  local f="$1" want="$2"
  [ -f "$f" ] && [ ! -L "$f" ] || return 1
  [ "$(awk 'NR==1 { if ($0 != "---") exit 1; next } /^---$/ { exit } /^name:/ { sub(/^name:[ \t]*/, ""); gsub(/"/, ""); print; exit }' "$f")" = "$want" ] || return 1
  grep -qE 'pipeline-vcs\.sh|pipeline-config\.sh|talos\.pipeline\.' "$f"
}

# remove_retired_bare_skill <dir name> <old frontmatter name> -- one retired bare
# skill under $CLAUDE_DIR/skills. A Talos-owned file (the alias marker, or an
# is_talos_full_copy match) is removed, but only once the plugin is registered,
# because until then that copy is the only way to run the command. A file that
# is not Talos's is never touched, and a symlink on the path is skipped.
remove_retired_bare_skill() {
  local name="$1" old="$2"
  local dir="$CLAUDE_DIR/skills/$1" dest
  dest="$dir/SKILL.md"
  if [ -L "$dir" ] || [ -L "$dest" ]; then
    if [ -L "$dir" ]; then echo "    notice: $(printable "$dir") is a symlink; left untouched."
    else echo "    notice: $(printable "$dest") is a symlink; left untouched."; fi
    return 0
  fi
  [ -f "$dest" ] || return 0
  grep -qxF "$ALIAS_MARKER" "$dest" || is_talos_full_copy "$dest" "$old" || return 0
  if [ "$CLAUDE_PLUGIN_REGISTERED" != "true" ]; then
    echo "    kept (the talos plugin is not registered, so this is still the only way to run it): $(printable "$dest")"
    return 0
  fi
  rm -f -- "${dest:?}"
  rmdir "$dir" 2>/dev/null || true
  echo "    removed: $(printable "$dest")"
}

# install_claude_statusline (#550, #585) -- wire the Talos status line into
# Claude Code's user settings (<dir>/settings.json, statusLine), chaining a
# status line that is already there. All of it is scripts/talos-statusline.sh;
# this only indents its output. Never aborts the install.
statusline_run() {  # <wire|undo> [settings-file [slot [stack]]] -- the script's output, indented
  local out file="${2:-$CLAUDE_DIR/settings.json}" slot="${3:-}" stack="${4:-}"
  case "$1" in
    wire) out="$(TALOS_STATUSLINE_SLOT="$slot" TALOS_STATUSLINE_STACK="$stack" TALOS_HOME="$TALOS_HOME_DIR" bash "$SRC/scripts/talos-statusline.sh" wire "$file" "$TALOS_HOME_DIR/scripts" 2>&1)" || true ;;
    *)    out="$(TALOS_STATUSLINE_SLOT="$slot" TALOS_STATUSLINE_STACK="$stack" TALOS_HOME="$TALOS_HOME_DIR" bash "$SRC/scripts/talos-statusline.sh" undo "$file" 2>&1)" || true ;;
  esac
  printf '%s\n' "$out" | sed 's/^/    /'
}

PI_EXT_MARK="Talos status line (installed by install.sh --global --harness pi)"
# pi_statusline <wire|undo> -- ~/.pi/agent/extensions/talos-status.ts: on turn_start,
# turn_end and every 5 s it runs `talos-status.sh --line` through pi.exec (no shell)
# in the session's directory and shows the output with ctx.ui.setStatus. A file at
# that path without the marker is the user's own and is never touched.
pi_statusline() {
  local dest="$HOME/.pi/agent/extensions/talos-status.ts" script="$TALOS_HOME_DIR/scripts/talos-status.sh" tmp
  if [ "$1" = "undo" ]; then
    if [ ! -e "$dest" ]; then echo "    nothing to undo ($(printable "$dest") is absent)"
    elif grep -q "$PI_EXT_MARK" "$dest" 2>/dev/null; then rm -f -- "${dest:?}"; echo "    removed: $(printable "$dest")"
    else echo "    notice: $(printable "$dest") is not a Talos extension, left in place"; fi
    return 0
  fi
  if [ -e "$dest" ] && ! grep -q "$PI_EXT_MARK" "$dest" 2>/dev/null; then
    echo "    notice: $(printable "$dest") exists and is not a Talos extension, left as it is"
    return 0
  fi
  case "$script" in *[[:cntrl:]]*) echo "    notice: the Talos path has a control character; the pi extension was not written"; return 0 ;; esac
  script="${script//\\/\\\\}"; script="${script//\"/\\\"}"
  mkdir -p "$(dirname "$dest")" 2>/dev/null || { echo "    notice: could not create $(printable "$(dirname "$dest")")"; return 0; }
  tmp="$(mktemp "$dest.XXXXXX" 2>/dev/null)" || { echo "    notice: could not write $(printable "$dest")"; return 0; }
  cat > "$tmp" <<TALOS_PI_EXT
// $PI_EXT_MARK. Do not edit; undo: bash install.sh --global --harness pi --statusline-undo
// Runs talos-status.sh --line (no shell, no network call) and shows its output.
const SCRIPT = "$script";
export default function (pi: any) {
  let ctx: any;
  let timer: any;
  const refresh = async () => {
    if (!ctx) return;
    try {
      const r = await pi.exec("bash", [SCRIPT, "--line"], { cwd: ctx.cwd, timeout: 3000 });
      ctx.ui.setStatus("talos", String(r.stdout || "").trim() || undefined);
    } catch {}
  };
  const track = (_e: any, c: any) => { ctx = c; void refresh(); };
  pi.on("turn_start", track);
  pi.on("turn_end", track);
  pi.on("session_start", (_e: any, c: any) => { ctx = c; timer = setInterval(refresh, 5000); void refresh(); });
  pi.on("session_shutdown", () => { clearInterval(timer); });
}
TALOS_PI_EXT
  mv -f -- "$tmp" "$dest" && chmod 0644 "$dest"
  echo "    installed: $(printable "$dest")"
}

# install_statuslines -- the status-line step for every selected harness. Only
# Claude Code has a command status hook the installer owns; each other selected
# harness gets one "not supported" line and the manual command.
install_statuslines() {
  local h script="$TALOS_HOME_DIR/scripts/talos-status.sh" extra
  if [ "$CLAUDE_ADAPTER" != "true" ] && [ -z "$HARNESSES" ] && [ "$NO_STATUSLINE" != "true" ]; then
    return 0
  fi
  echo ""
  if [ "$NO_STATUSLINE" = "true" ]; then
    echo "Status line: skipped (--no-statusline); nothing was written."
    return 0
  fi
  echo "Status line:"
  if [ "$CLAUDE_ADAPTER" = "true" ]; then
    echo "  Claude Code ($(printable "$CLAUDE_DIR")/settings.json):"
    statusline_run wire
  fi
  if has_harness antigravity; then
    echo "  Antigravity CLI ($(printable "$HOME")/.gemini/antigravity-cli/settings.json):"
    statusline_run wire "$HOME/.gemini/antigravity-cli/settings.json" antigravity 1
  fi
  if has_harness cursor; then
    echo "  Cursor CLI ($(printable "$HOME")/.cursor/cli-config.json):"
    statusline_run wire "$HOME/.cursor/cli-config.json" cursor
  fi
  if has_harness pi; then
    echo "  pi:"
    pi_statusline wire
  fi
  for h in codex gemini opencode generic; do
    has_harness "$h" || continue
    extra="no command status hook"
    echo "    $h has $extra; tmux: set -g status-right '#(cd #{q:pane_current_path} && bash $(printable "$script") --line)' and set -g status-interval 5 (~/.tmux.conf is not edited); or run bash $(printable "$script") --line from your own prompt or footer"
  done
}

# Ownership of <claude-dir>/agents/<role>.md (#1616). --global overwrites by
# default, but that directory is also where a user keeps their own subagents, so
# the copy Talos writes there ends with CLAUDE_AGENT_MARKER (the sources and
# ~/.talos/agents/ stay unmarked: pipeline-agent.sh reads those as prompts). A
# file is Talos's when it carries the marker, or when it is a copy from before
# the marker: unmarked and either identical to ~/.talos/agents/<role>.md as it
# was before this run (one run wrote both from one source; a user edit makes
# them differ), or identical to a version Talos has shipped (#1656: ~/.talos is
# shared by every Claude config, so another config's run may have moved it on).
# claude_agent_legacy_scan records the first kind before the ~/.talos Agents
# loop rewrites the copies it compares with.
CLAUDE_AGENT_MARKER='<!-- talos:agent -->'
CLAUDE_AGENT_LEGACY=" "

# claude_agent_shipped <file> <role> -- <file> is a version of the <role> profile
# listed in agents/shipped-hashes.txt. No list or no git: not shipped.
claude_agent_shipped() {
  local hash
  # GIT_DIR=/dev/null: the caller's repository may use SHA-256 object names.
  hash="$(GIT_DIR=/dev/null git hash-object --no-filters --stdin < "$1" 2>/dev/null)" || return 1
  grep -qxF "$2 ${hash:0:12}" "$SRC/agents/shipped-hashes.txt" 2>/dev/null
}

claude_agent_legacy_scan() {
  local agent dest old
  for agent in $TALOS_AGENT_ROLES; do
    dest="$CLAUDE_DIR/agents/$agent.md"; old="$TALOS_HOME_DIR/agents/$agent.md"
    [ -f "$dest" ] && [ ! -L "$dest" ] && [ -f "$old" ] && [ ! -L "$old" ] || continue
    grep -qxF "$CLAUDE_AGENT_MARKER" "$dest" && continue
    if cmp -s "$dest" "$old"; then CLAUDE_AGENT_LEGACY="$CLAUDE_AGENT_LEGACY$agent "; fi
  done
}

# install_claude_agent <src> <dest> <role> -- write <src> plus the marker line to
# <dest> when it is absent or Talos's (above), or when --force was typed. A
# symlink or other non-regular file is left alone; --no-overwrite skips any
# existing file, as install_file does; a user's own file is skipped with a line
# naming --force and the repo override.
install_claude_agent() {
  local src="$1" dest="$2" role="$3" tmp mode
  if [ -L "$dest" ] || { [ -e "$dest" ] && [ ! -f "$dest" ]; }; then
    echo "  notice: $(printable "$dest") is a symlink or not a regular file; left untouched."
    return 0
  fi
  if [ -f "$dest" ]; then
    if [ "$FORCE" = "false" ]; then
      echo "  skip (exists): $(printable "$dest")  (pass --force to overwrite)"
      return 0
    fi
    if ! grep -qxF "$CLAUDE_AGENT_MARKER" "$dest" && [ "$FORCE_GIVEN" = "false" ] \
       && [[ "$CLAUDE_AGENT_LEGACY" != *" $role "* ]] && ! claude_agent_shipped "$dest" "$role"; then
      echo "  skip (not written by Talos): $(printable "$dest")  (pass --force to replace it; for one repo, put your profile in <repo>/.claude/agents/$role.md)"
      return 0
    fi
  fi
  # As copy_atomic: write beside the destination, then rename over it.
  mkdir -p "$(dirname "$dest")" || return 1
  tmp="$(mktemp "$(dirname "$dest")/.install-file.XXXXXX")" || return 1
  mode=$(( 0666 & ~$(umask) ))
  if ! { { cat "$src" && { [ -z "$(tail -c 1 "$src")" ] || echo; } && printf '%s\n' "$CLAUDE_AGENT_MARKER"; } > "$tmp" \
         && chmod "$(printf '%o' "$mode")" "$tmp" && mv -f "$tmp" "$dest"; }; then
    rm -f "$tmp"
    return 1
  fi
  echo "  installed: $(printable "$dest")"
}

# install_claude_adapter -- the ONLY place --global writes under
# ${CLAUDE_CONFIG_DIR:-$HOME/.claude}: role profiles to <dir>/agents/ (Claude
# Code's native subagent discovery), the talos plugin registration (so
# /talos:<command> exists), the removal of the retired bare skills in
# <dir>/skills/, and the Oracles pointer skills there (install_oracles).
# Needs scripts/pipeline-contract.sh sourced.
install_claude_adapter() {
  local agent src_agent
  echo ""
  echo "Claude Code adapter ($(printable "$CLAUDE_DIR")):"
  for agent in $TALOS_AGENT_ROLES; do
    if src_agent="$(agent_source "$agent")"; then
      install_claude_agent "$src_agent" "$CLAUDE_DIR/agents/$agent.md" "$agent"
    fi
  done
  install_claude_plugin
  echo "  Retired bare skills ($(printable "$CLAUDE_DIR")/skills):"
  remove_retired_bare_skill pipeline pipeline
  remove_retired_bare_skill pipeline-setup pipeline-setup
  # The retired bare copy of resume (#348); /talos:resume itself is gone (#550).
  remove_retired_bare_skill talos-resume resume
  install_global_oracles "$CLAUDE_DIR/skills"
}

# install_agents_pointers -- the ONLY place --global writes under
# ${TALOS_AGENTS_HOME:-$HOME/.agents}: one thin pointer skill per TALOS_COMMANDS
# entry at <dir>/skills/talos-<command>/SKILL.md. Needs pipeline-contract.sh
# sourced and the ~/.talos/skills copies installed (the pointers name them).
# Not install_file: --global overwrites by default and a pointer must never
# replace a file that does not carry the marker. Never aborts the install.
AGENTS_POINTERS_WRITTEN=false
install_agents_pointers() {
  local h want="" skills="$AGENTS_DIR/skills" cmd name src dest desc
  for h in $AGENTS_POINTER_HARNESSES; do
    if has_harness "$h"; then want="${want:+$want, }$h"; fi
  done
  if [ -z "$want" ]; then
    echo "Agents pointer skills skipped (not selected: --harness has none of ${AGENTS_POINTER_HARNESSES// /, }; nothing is written under $(printable "$AGENTS_DIR"))."
    return 0
  fi
  echo ""
  echo "Agents pointer skills ($(printable "$skills"); selected: $want):"
  # Links and non-directories first, before any mkdir (a dangling link too).
  if [ -L "$AGENTS_DIR" ] || [ -L "$skills" ]; then
    [ -L "$AGENTS_DIR" ] && echo "  notice: $(printable "$AGENTS_DIR") is a symlink; nothing was written through it." \
                         || echo "  notice: $(printable "$skills") is a symlink; nothing was written through it."
    return 0
  fi
  if { [ -e "$AGENTS_DIR" ] && [ ! -d "$AGENTS_DIR" ]; } || { [ -e "$skills" ] && [ ! -d "$skills" ]; }; then
    echo "  notice: $(printable "$AGENTS_DIR") or $(printable "$skills") is not a directory; nothing was written."
    return 0
  fi
  for cmd in "${TALOS_COMMANDS[@]}"; do
    name="talos-$cmd"
    src="$SRC/skills/$cmd/SKILL.md"
    dest="$skills/$name/SKILL.md"
    desc="$(awk 'NR>1 && /^---$/{exit} /^description:/{print; exit}' "$src")"
    if [ -z "$desc" ]; then
      echo "  notice: $(printable "$src") has no description line; $name was not written."
      continue
    fi
    if [ -L "$skills/$name" ] || [ -L "$dest" ]; then
      [ -L "$skills/$name" ] && echo "  notice: $(printable "$skills")/$name is a symlink; nothing was written through it." \
                             || echo "  notice: $(printable "$dest") is a symlink; nothing was written through it."
      continue
    fi
    if { [ -e "$skills/$name" ] && [ ! -d "$skills/$name" ]; } || { [ -e "$dest" ] && [ ! -f "$dest" ]; }; then
      echo "  notice: $(printable "$skills")/$name is not a plain directory with a plain SKILL.md; nothing was written."
      continue
    fi
    if [ -f "$dest" ]; then
      if ! grep -qxF "$AGENTS_POINTER_MARKER" "$dest"; then
        echo "  warning: $(printable "$dest") exists and is not a Talos pointer; left untouched."
        continue
      fi
      if [ "$FORCE" = "false" ]; then
        echo "  skip (exists): $(printable "$dest")  (pass --force to overwrite)"
        continue
      fi
    fi
    if ! mkdir -p "$skills/$name" 2>/dev/null; then
      echo "  notice: could not create $(printable "$skills")/$name; $name was not written."
      continue
    fi
    {
      printf -- '---\nname: %s\n%s\n---\n%s\n' "$name" "$desc" "$AGENTS_POINTER_MARKER"
      cat <<'TALOS_POINTER_BODY' | sed "s/@CMD@/$cmd/g"
This is a thin Talos pointer; the playbook is not copied here, so it cannot drift.
Read `~/.talos/skills/@CMD@/SKILL.md` (or `$TALOS_HOME/skills/@CMD@/SKILL.md` when TALOS_HOME is set) with your file-read tool, then follow it exactly.
If that file does not exist, tell the user to run `bash install.sh --global` from the Talos repo, and stop.
TALOS_POINTER_BODY
    } > "$dest" 2>/dev/null || { echo "  notice: could not write $(printable "$dest")."; continue; }
    echo "  installed: $(printable "$dest")"
    AGENTS_POINTERS_WRITTEN=true
  done
}

# ── Browser for qa.browser (#1095) ───────────────────────────────────────────
# --with-browser pre-installs the Chromium of the @playwright/mcp version that
# templates/mcp/playwright.json pins (the one place that names it), about 150 MB.
# Optional: a failure prints a notice and never aborts the install.
install_browser() {
  [ "$WITH_BROWSER" = "true" ] || return 0
  local _pkg=""
  echo ""
  echo "Browser (qa.browser: playwright):"
  _pkg="$(python3 -I -c 'import json, sys
args = json.load(open(sys.argv[1]))["mcpServers"]["playwright"]["args"]
print(next(a for a in args if a.startswith("@playwright/mcp@")))' "$SRC/templates/mcp/playwright.json" 2>/dev/null)" || _pkg=""
  if [ -n "$_pkg" ] && command -v npx >/dev/null 2>&1 && npx -y "$_pkg" install-browser chromium; then
    echo "  Chromium installed for $(printable "$_pkg"); set \"qa\": {\"browser\": \"playwright\"} in a repo's talos.pipeline.json to use it."
  else
    echo "  notice: Chromium was not installed (needs python3, npx and network). Run it later: npx -y ${_pkg:-@playwright/mcp@<pinned version>} install-browser chromium" >&2
  fi
}

# ── GLOBAL INSTALL ────────────────────────────────────────────────────────────
if [ "$GLOBAL" = "true" ]; then
  TALOS_HOME_DIR="${TALOS_HOME:-$HOME/.talos}"
  if [ "$STATUSLINE_UNDO" = "true" ]; then
    echo "Undoing the Talos status line chain (state in $(printable "$TALOS_HOME_DIR"), settings in $(printable "$CLAUDE_DIR")):"
    if [ "$CLAUDE_ADAPTER" = "true" ]; then
      statusline_run undo
    else
      echo "    nothing to undo ($(printable "$CLAUDE_WHY"))"
    fi
    if has_harness antigravity; then echo "  Antigravity CLI:"; statusline_run undo "$HOME/.gemini/antigravity-cli/settings.json" antigravity 1; fi
    if has_harness cursor; then echo "  Cursor CLI:"; statusline_run undo "$HOME/.cursor/cli-config.json" cursor; fi
    if has_harness pi; then echo "  pi:"; pi_statusline undo; fi
    exit 0
  fi
  echo "Installing Talos globally into: $(printable "$TALOS_HOME_DIR")"
  if [ "$CLAUDE_ADAPTER" = "true" ]; then
    echo "(Skills -> $(printable "$TALOS_HOME_DIR")/skills, plus the talos plugin; Agents -> $(printable "$TALOS_HOME_DIR")/agents and $(printable "$CLAUDE_DIR")/agents)"
    _adapter_state="ran"
  else
    echo "(Skills -> $(printable "$TALOS_HOME_DIR")/skills, Agents -> $(printable "$TALOS_HOME_DIR")/agents)"
    _adapter_state="skipped"
  fi
  echo "Claude Code adapter $_adapter_state ($(printable "$CLAUDE_WHY")). Override: --harness claude forces it; a --harness list without claude skips it."
  echo ""

  # Scripts -- glob every *.sh (and *.py, below) in $SRC/scripts so a new script is picked up
  # automatically; a hardcoded list drifts from the repo (#276).
  echo "Scripts:"
  mkdir -p "$TALOS_HOME_DIR/scripts"
  for script_src in "$SRC"/scripts/*.sh; do
    [ -f "$script_src" ] || continue
    script="$(basename "$script_src")"
    install_file "$script_src" "$TALOS_HOME_DIR/scripts/$script"
    chmod +x "$TALOS_HOME_DIR/scripts/$script"
    ship "scripts/$script"
  done
  # Python helpers imported by the scripts (pipeline-spend-format.py, #393):
  # same install_file / --force rules, no chmod -- they are imported, not run.
  for script_src in "$SRC"/scripts/*.py; do
    [ -f "$script_src" ] || continue
    install_file "$script_src" "$TALOS_HOME_DIR/scripts/$(basename "$script_src")"
    ship "scripts/$(basename "$script_src")"
  done
  # scripts/lib/ (#1665): every *.sh and *.py at any depth, at the same relative
  # path. No chmod: a lib file is sourced or imported, not run.
  if [ -d "$SRC/scripts/lib" ]; then
    while IFS= read -r -d '' script_src; do
      [ -f "$script_src" ] || continue
      script="${script_src#"$SRC"/}"
      install_file "$script_src" "$TALOS_HOME_DIR/$script"
      ship "$script"
    done < <(find "$SRC/scripts/lib" \( -name '*.sh' -o -name '*.py' \) -print0)
  fi
  # An installed dashboard unit (talos.sh ui --install-service, #1586) restarts
  # onto the scripts just copied; skipped while ui.stopped exists, and a unit is
  # never installed here.
  if [ -f "$TALOS_HOME_DIR/scripts/talos-ui-service.sh" ]; then
    TALOS_HOME="$TALOS_HOME_DIR" bash "$TALOS_HOME_DIR/scripts/talos-ui-service.sh" restart || true
  fi

  # The JSON Schema for talos.pipeline.json (#1355), beside the user-level
  # config so a "$schema" pointing at it resolves for every repo.
  if [ -f "$SRC/talos.pipeline.schema.json" ]; then
    echo ""
    echo "Config schema:"
    install_file_fresh "$SRC/talos.pipeline.schema.json" "$TALOS_HOME_DIR/talos.pipeline.schema.json"
  fi

  # Buzz plugin (#902) -> ~/.talos/buzz-plugin/, loaded by hand from Buzz's
  # Settings. Every buzz-plugin/*.js is copied and manifest.template.json becomes
  # manifest.json, both with __TALOS_HOME__ replaced by the absolute TALOS_HOME
  # (JSON-escaped, so a path with a quote or a backslash still yields valid text).
  echo ""
  echo "Buzz plugin ($(printable "$TALOS_HOME_DIR")/buzz-plugin):"
  _BUZZ_HOME="$TALOS_HOME_DIR"
  case "$_BUZZ_HOME" in /*) ;; *) _BUZZ_HOME="$PWD/$_BUZZ_HOME" ;; esac
  _BUZZ_TMP="$(mktemp -d "${TMPDIR:-/tmp}/talos-buzz-install.XXXXXX" 2>/dev/null)" || _BUZZ_TMP=""
  for plugin_src in "$SRC"/buzz-plugin/*.js "$SRC"/buzz-plugin/manifest.template.json; do
    [ -f "$plugin_src" ] || continue
    plugin_name="$(basename "$plugin_src")"
    [ "$plugin_name" = "manifest.template.json" ] && plugin_name="manifest.json"
    plugin_dest="$TALOS_HOME_DIR/buzz-plugin/$plugin_name"
    if [ -n "$_BUZZ_TMP" ] && [ -d "$_BUZZ_TMP" ] && command -v python3 >/dev/null 2>&1 \
       && python3 -I -c '
import json, sys
home = json.dumps(sys.argv[2])[1:-1].encode("ascii")
sys.stdout.buffer.write(open(sys.argv[1], "rb").read().replace(b"__TALOS_HOME__", home))
' "$plugin_src" "$_BUZZ_HOME" > "$_BUZZ_TMP/$plugin_name"; then
      install_file "$_BUZZ_TMP/$plugin_name" "$plugin_dest"
      ship "buzz-plugin/$plugin_name"
    else
      echo "  notice: could not render $(printable "$plugin_name") (needs python3 and a temp dir); the Buzz plugin was not updated" >&2
      # Keep what an earlier run installed: an unlisted file would be pruned.
      [ -f "$plugin_dest" ] && ship "buzz-plugin/$plugin_name"
    fi
  done
  if [ -n "$_BUZZ_TMP" ] && [ -d "$_BUZZ_TMP" ]; then rm -rf "${_BUZZ_TMP:?}"; fi

  # Agents -> ~/.talos/agents/ (read by pipeline-agent.sh for pi/codex/gemini/
  # antigravity). The Claude copy (~/.claude/agents/) is install_claude_adapter's.
  # A repo-level .claude/agents/<role>.md still wins over either -- see
  # SKILL.md's subagent-name resolution rules.
  # Before the copies it compares with are rewritten (#1616).
  if [ "$CLAUDE_ADAPTER" = "true" ]; then claude_agent_legacy_scan; fi
  echo ""
  echo "Agents:"
  for agent in $TALOS_AGENT_ROLES; do
    if src_agent="$(agent_source "$agent")"; then
      install_file "$src_agent" "$TALOS_HOME_DIR/agents/$agent.md"
    fi
  done

  # Templates -- glob every subdirectory of $SRC/templates so a new template
  # dir (e.g. ci) is picked up automatically; a hardcoded list drifts from the
  # repo (#276).
  echo ""
  echo "Templates:"
  # The files at the top of templates/ (the REVIEW.md / VERIFY.md examples, #789).
  for tmpl in "$SRC"/templates/*; do
    [ -f "$tmpl" ] || continue
    install_file "$tmpl" "$TALOS_HOME_DIR/templates/$(basename "$tmpl")"
    ship "templates/$(basename "$tmpl")"
  done
  for dir_path in "$SRC"/templates/*/; do
    [ -d "$dir_path" ] || continue
    dir="$(basename "$dir_path")"
    for tmpl in "$dir_path"*; do
      [ -f "$tmpl" ] || continue
      install_file "$tmpl" "$TALOS_HOME_DIR/templates/$dir/$(basename "$tmpl")"
      ship "templates/$dir/$(basename "$tmpl")"
    done
    # One level deeper, globbed the same way so a nested template dir needs no
    # installer edit. #280 shipped notifications/<platform>/<event>.md here;
    # #284 flattened that back to a single notifications/<event>.md, which the
    # file loop above already installs. Kept because the cost is one no-op glob
    # and the alternative -- rediscovering this the next time a template dir
    # nests -- is a silently incomplete --global install (#276).
    for sub_path in "$dir_path"*/; do
      [ -d "$sub_path" ] || continue
      sub="$(basename "$sub_path")"
      for tmpl in "$sub_path"*; do
        [ -f "$tmpl" ] || continue
        install_file "$tmpl" "$TALOS_HOME_DIR/templates/$dir/$sub/$(basename "$tmpl")"
        ship "templates/$dir/$sub/$(basename "$tmpl")"
      done
    done
  done

  # Skills: every command in TALOS_COMMANDS (scripts/pipeline-contract.sh) goes
  # to ~/.talos/skills/<command>/ (harness-neutral: any agent can be pointed at
  # it). Claude's /talos:<command> names are
  # install_claude_adapter's. A new playbook needs a manifest entry, not an
  # installer edit.
  _CONTRACT="$SRC/scripts/pipeline-contract.sh"
  if [ ! -f "$_CONTRACT" ]; then
    echo "error: $(printable "$_CONTRACT") not found; cannot read the command manifest" >&2
    exit 1
  fi
  . "$_CONTRACT"
  echo ""
  echo "Orchestrator skills (~/.talos/skills):"
  # A playbook's refs (skills/<command>/refs/*.md, read on demand, #547) sit
  # next to it, wherever a pointer skill sends the agent to read it.
  for cmd in "${TALOS_COMMANDS[@]}"; do
    install_file "$SRC/skills/$cmd/SKILL.md" "$TALOS_HOME_DIR/skills/$cmd/SKILL.md"
    for ref in "$SRC/skills/$cmd/refs/"*.md; do
      [ -f "$ref" ] || continue
      install_file "$ref" "$TALOS_HOME_DIR/skills/$cmd/refs/$(basename "$ref")"
      ship "skills/$cmd/refs/$(basename "$ref")"
    done
  done
  # A command that left TALOS_COMMANDS keeps its old directory: say so, delete
  # nothing (the directory may hold edits, and this installer did not create it
  # as a unit it can prove is unmodified).
  for stale_dir in "$TALOS_HOME_DIR"/skills/*/; do
    [ -d "$stale_dir" ] || continue
    stale="$(basename "$stale_dir")"
    case " ${TALOS_COMMANDS[*]} " in *" $stale "*) continue ;; esac
    echo "  notice: $(printable "${stale_dir%/}") is not a current Talos command (current: ${TALOS_COMMANDS[*]}); it is left in place, never deleted: remove it yourself if it is stale."
  done

  # Remove what the previous run shipped and this one does not; record this run.
  echo ""
  echo "Install manifest ($(printable "$TALOS_HOME_DIR")/.install-manifest):"
  prune_and_write_manifest

  install_agents_pointers

  if [ "$CLAUDE_ADAPTER" = "true" ]; then
    install_claude_adapter
  else
    if [ -f "$CLAUDE_DIR/agents/developer.md" ]; then
      echo ""
      echo "Claude Code adapter skipped: $(printable "$CLAUDE_DIR") was not refreshed (nothing was changed or deleted). To refresh it, run: bash $(printable "$SRC")/install.sh --global --harness claude (or --harness claude,<others>)."
    fi
    install_global_oracles ""
  fi

  install_statuslines

  # Model hint (#336). Role models are set only in the Talos config (the agent
  # files carry no model:). Stay non-interactive and never write the user-level
  # file: just say so when it has no model keys. Asked of the freshly installed
  # pipeline-config.sh from a scratch dir so neither a repo config in the cwd
  # nor an ambient $PIPELINE_CONFIG can answer for the user-level file.
  _HINT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/talos-hint.XXXXXX" 2>/dev/null)" || _HINT_DIR=""
  _HINT_LAYERS=""
  if [ -n "$_HINT_DIR" ]; then
    _HINT_LAYERS="$(cd "$_HINT_DIR" && env -u PIPELINE_CONFIG TALOS_HOME="$TALOS_HOME_DIR" \
      bash "$TALOS_HOME_DIR/scripts/pipeline-config.sh" --show --origin-only agents. 2>/dev/null \
      | grep -E "$(printf '\t')(global|repo)\$" || true)"
    rm -rf "$_HINT_DIR"
  fi
  if ! grep -Eq '^agents\.(roles\.[^.]+\.)?model' <<<"$_HINT_LAYERS"; then
    echo ""
    echo "Models: no model set in a user-level Talos config ($(printable "$TALOS_HOME_DIR")/talos.pipeline.*), so every role inherits the session model -- run the setup skill (/talos:setup in Claude Code, or read $(printable "$TALOS_HOME_DIR")/skills/setup/SKILL.md) to choose one model for all roles or one per role."
  fi

  echo ""
  echo "Done. Global Talos install at $(printable "$TALOS_HOME_DIR")"
  echo ""
  echo "Next: run per-repo config in each repository:"
  echo "  bash $(printable "$SRC")/install.sh /path/to/your-repo"
  echo ""
  if [ "$CLAUDE_ADAPTER" = "true" ]; then
    echo "  NOTE: skills are discovered when a session starts. Restart any open"
    echo "        Claude Code session to pick up the newly installed skills."
    if [ "$CLAUDE_PLUGIN_REGISTERED" = "true" ]; then
      echo "        Commands: /talos:pipeline, /talos:setup (plugin talos@talos,"
      echo "        from $CLAUDE_PLUGIN_FROM; see the Plugin lines above)."
    else
      echo "        The talos plugin is not registered, so /talos:* commands are missing (see the plugin notice above)."
    fi
  fi
  echo "        Playbooks for any other agent: $(printable "$TALOS_HOME_DIR")/skills/<command>/SKILL.md"
  echo "        Reference (config keys, profiles, providers): $(printable "$SRC")/docs/reference.md"
  if [ "$AGENTS_POINTERS_WRITTEN" = "true" ]; then
    echo "        Pointer skills registered at: $(printable "$AGENTS_DIR")/skills/talos-<command>/SKILL.md"
  fi
  if [ "$CLAUDE_ADAPTER" = "true" ]; then
    echo "        Role profiles registered at: $(printable "$CLAUDE_DIR")/agents/<role>.md"
    echo "        Prompt cache: the developer and qa profiles ask for the 1-hour cache (needs Claude Code 2.1.248+). On 2.1.242 to 2.1.247 set \"subagentPromptCacheTtl\": \"1h\" in $(printable "$CLAUDE_DIR")/settings.json yourself; this installer writes no setting."
  fi
  install_browser
  exit 0
fi

# ── PER-REPO CONFIG INSTALL ───────────────────────────────────────────────────
[ -z "$TARGET" ] && TARGET="$(pwd)"

# Ensure target looks like a repo
if [ ! -d "$TARGET" ]; then
  echo "error: target directory not found: $(printable "$TARGET")" >&2
  exit 1
fi

# Legacy layout: Talos used to install into .claude/pipeline/
if [ -d "$TARGET/.claude/pipeline" ]; then
  echo "NOTE: legacy install detected at $(printable "$TARGET")/.claude/pipeline -- Talos now lives in .claude/talos/."
  echo "      Move any customized templates or .env out of the old directory, then remove it:"
  echo "        rm -rf $(printable "$TARGET")/.claude/pipeline"
  echo ""
fi

echo "Configuring Talos for repo: $(printable "$TARGET")"
echo "(scripts are NOT copied into repos -- run 'bash install.sh --global' once per machine)"
echo ""

# ── agent-skills ─────────────────────────────────────────────────────────────
# The role profiles delegate their methodology to these skills instead of
# restating it, so a vendored install without them runs every stage from a
# paragraph rather than a rubric. The PLUGIN gets them via a declared dependency;
# install.sh has to fetch them itself. For per-repo installs, agent-skills still
# goes into the repo's .claude/skills/ so role profiles can find them locally,
# and every re-install refreshes the vendored copies (vendor_agent_skills).
#
# Only skills/ is vendored. The roles invoke skills, never agents -- they have no
# Task tool -- so agent-skills' own agents would be dead weight in the target repo.
#
# Never fatal: a failure here degrades the install, it does not break it.
if [ "$WITH_SKILLS" = "true" ]; then
  echo "agent-skills (required by the role profiles -- Talos installs it for you):"
  if ! command -v git >/dev/null 2>&1; then
    echo "  SKIPPED: git not found. Install agent-skills manually:"
    echo "    $(printable "$AGENT_SKILLS_REPO")"
  else
    as_tmp="$(mktemp -d)"
    if git clone --depth 1 --quiet "$AGENT_SKILLS_REPO" "$as_tmp/agent-skills" 2>/dev/null \
       && [ -d "$as_tmp/agent-skills/skills" ]; then
      vendor_agent_skills "$as_tmp/agent-skills" "$TARGET/.claude/skills"
      echo "  source:    $(printable "$AGENT_SKILLS_REPO") (MIT, unmodified)"
      echo "  skip with: --no-agent-skills"
    else
      echo "  SKIPPED: could not fetch $(printable "$AGENT_SKILLS_REPO") (offline?)."
      echo "           The pipeline still runs; roles fall back to their embedded"
      echo "           instructions. Re-run this installer when you have network."
    fi
    rm -rf "$as_tmp"
  fi
else
  echo "agent-skills: skipped (--no-agent-skills)."
  echo "  The role profiles delegate their methodology to these skills; without"
  echo "  them each stage falls back to its embedded instructions."
fi

# TanStack Oracles: the vendored tree and one pointer per skill (#1144).
install_oracles "$TARGET/.claude/oracles" "$TARGET/.claude/skills" ".claude/oracles"

# AGENTS.md: one marker-fenced Talos block for every harness, written by
# scripts/pipeline-instructions.sh from this source tree (so it works before a
# global install). It creates, appends or repairs the block and prints any
# CLAUDE.md / GEMINI.md import notice; it never fails the install.
if [ "$WRITE_AGENTS_MD" = "true" ]; then
  echo ""
  echo "AGENTS.md (Talos block):"
  _INSTR_ARGS=()
  [ "$HARNESS_GIVEN" = "true" ] && _INSTR_ARGS+=(--harness "$HARNESSES")
  [ "$IMPORT_AGENTS_MD" = "true" ] && _INSTR_ARGS+=(--import-agents-md)
  bash "$SRC/scripts/pipeline-instructions.sh" write "$TARGET" ${_INSTR_ARGS[@]+"${_INSTR_ARGS[@]}"} \
    || echo "  warning: could not write the Talos block into $(printable "$TARGET")/AGENTS.md"
fi

# The JSON Schema ships beside the config so "$schema":
# "./talos.pipeline.schema.json" resolves in this repo.
if [ -f "$SRC/talos.pipeline.schema.json" ]; then
  install_file_fresh "$SRC/talos.pipeline.schema.json" "$TARGET/talos.pipeline.schema.json"
fi

# Offer to copy config example. talos.pipeline.json is NEVER overwritten; a
# legacy talos.pipeline.yml/.yaml beside it would fail the load closed (#526),
# so it is named with a manual migration hint instead of being left silent.
echo ""
if [ ! -f "$TARGET/talos.pipeline.json" ]; then
  echo "Config template:"
  echo "  Copy talos.pipeline.json.example to talos.pipeline.json and edit it:"
  echo "    cp $(printable "$SRC")/talos.pipeline.json.example $(printable "$TARGET")/talos.pipeline.json"
  if [ -f "$TARGET/talos.pipeline.yml" ] || [ -f "$TARGET/talos.pipeline.yaml" ]; then
    echo "  Legacy config present -- talos.pipeline.yml/.yaml will fail the load closed (reason=config-legacy-file)."
    echo "  Convert it to talos.pipeline.json by hand first (the old YAML converter is in git history)."
  fi
else
  echo "Config: talos.pipeline.json already exists -- not overwriting."
  if [ -f "$TARGET/talos.pipeline.yml" ] || [ -f "$TARGET/talos.pipeline.yaml" ]; then
    echo "  Legacy config present -- the json will not load while a talos.pipeline.yml/.yaml sits beside it (reason=config-shadowed)."
    echo "  Merge it into talos.pipeline.json by hand, then remove the legacy file."
  fi
fi

# ── /talos:pipeline availability ──────────────────────────────────────────────
# The commands come from the talos plugin, registered by install.sh --global
# (a local directory marketplace) or by the marketplace install. Per-repo
# installs no longer write scripts into the repo; run 'bash install.sh --global'
# first to register /talos:pipeline for all sessions on this machine.
#
# Skills are enumerated at session start, so a session already open in $TARGET
# will not see the skill until it restarts.
echo ""
echo "Done. Next steps:"
echo "  1. Edit $(printable "$TARGET")/talos.pipeline.json for your project"
echo "  2. Bootstrap labels (if using GitHub/GitLab/Azure):"

TALOS_HOME_DIR="${TALOS_HOME:-$HOME/.talos}"
if [ -f "$TALOS_HOME_DIR/scripts/bootstrap-labels.sh" ]; then
  echo "     bash $(printable "$TALOS_HOME_DIR")/scripts/bootstrap-labels.sh"
else
  echo "     bash <talos-scripts>/bootstrap-labels.sh"
  echo "     (run 'bash $(printable "$SRC")/install.sh --global' first to install scripts globally)"
fi
echo "  3. Add 'pipeline:ready' to a GitHub issue"
echo "  4. Start the pipeline (--harness picks installer glue; agents.runner picks the CLI that runs stages):"

# Harnesses the next steps cover: the explicit list, else claude when detected,
# else generic.
if [ "$HARNESS_GIVEN" = "true" ]; then
  _NEXT="$HARNESSES"
elif [ "$CLAUDE_ADAPTER" = "true" ]; then
  _NEXT="claude"
else
  _NEXT="generic"
fi

_START_PHRASE="Read ~/.talos/skills/pipeline/SKILL.md and follow it"
for _h in ${_NEXT//,/ }; do
  _caveat=""
  case "$_h" in
    claude)
      echo "     [claude] Open a Claude Code session in $(printable "$TARGET") and run: /talos:pipeline"
      continue ;;
    pi)
      echo "     [pi] in talos.pipeline.json set agents.runner: pi and agents.subagents: false"
      _start="$_START_PHRASE" ;;
    codex)
      echo "     [codex] in talos.pipeline.json set agents.runner: codex"
      _start="codex \"$_START_PHRASE\"" ;;
    gemini)
      echo "     [gemini] in talos.pipeline.json set agents.runner: gemini"
      _start="gemini \"$_START_PHRASE\""
      _caveat="Gemini CLI confines its file tools to the workspace, so this start line probably fails (a read of ~/.talos/skills is refused); whether adding ~/.talos to its workspace (for example /directory add ~/.talos) helps is unverified." ;;
    antigravity)
      echo "     [antigravity] in talos.pipeline.json set agents.runner: antigravity"
      _start="agy \"$_START_PHRASE\"" ;;
    *)
      echo "     [$_h] in talos.pipeline.json set agents.runner: custom and agents.runner_cmd"
      _start="$_START_PHRASE" ;;
  esac
  echo "          start: $_start"
  if [ -n "$_caveat" ]; then echo "          caveat: $_caveat"; fi
done

echo ""
echo "  Reference (config keys, profiles, providers): $(printable "$SRC")/docs/reference.md"

if [ "$CLAUDE_ADAPTER" = "true" ]; then
  echo ""
  echo "  NOTE: /talos:pipeline requires the talos plugin. If you have not run"
  echo "        'bash install.sh --global' yet, do so now -- or install the plugin:"
  echo "        /plugin marketplace add benmarte/talos"
  echo "        Skills are discovered at session start; restart any open session."
fi

install_browser
