#!/usr/bin/env bash
# install.sh --global writes <claude-dir>/agents/<role>.md only when the file is
# absent or Talos wrote it: the <!-- talos:agent --> marker, or a copy from before
# the marker that is identical to the pre-run ~/.talos/agents/<role>.md or to a
# version listed in agents/shipped-hashes.txt. A user's own file is skipped unless
# --force is typed. Every run is in a throwaway HOME with a stub claude; never the
# real home directory.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
CFG="" # inst's second config: never one exported by the caller's shell

MARK='<!-- talos:agent -->'
STUB="$SANDBOX/claude-bin"; mkdir -p "$STUB"
printf '#!/bin/sh\nexit 0\n' > "$STUB/claude"; chmod +x "$STUB/claude"
newhome() {
  HOME="$SANDBOX/home-$1"
  case "$HOME" in "$SANDBOX"/*) ;; *) echo "refusing: HOME outside the sandbox" >&2; exit 1 ;; esac
  rm -rf "$HOME"; A="$HOME/.claude/agents"; mkdir -p "$A"
}
inst() {
  OUT="$(env -u CLAUDE_CONFIG_DIR -u TALOS_HOME ${CFG:+"CLAUDE_CONFIG_DIR=$CFG"} HOME="$HOME" PATH="$STUB:$PATH" bash "$TALOS_ROOT/install.sh" \
    --global --harness claude --no-agent-skills --no-oracles --no-statusline "$@" 2>&1 </dev/null)"; RC=$?
}
marked() { { cat "$TALOS_ROOT/agents/$1.md"; printf '%s\n' "$MARK"; } | cmp -s - "$2"; }
check() { if "$@"; then pass "$LABEL"; else fail "$LABEL"; fi; }

# One HOME walks a user's own reviewer.md through a fresh install, a re-run
# (now differing from the earlier ~/.talos copy), --no-overwrite and --force.
newhome own
printf -- '---\nname: reviewer\n---\nMY OWN REVIEWER\n' > "$A/reviewer.md"; cp "$A/reviewer.md" "$SANDBOX/mine"
inst
LABEL="AC1 fresh HOME: the run exits 0"; check [ "$RC" = 0 ]
LABEL="AC1 fresh HOME: the user's reviewer.md is byte-identical"; check cmp -s "$SANDBOX/mine" "$A/reviewer.md"
LABEL="AC1 fresh HOME: a skip line names reviewer.md with --force and the repo override"
check grep -qF "skip (not written by Talos): $A/reviewer.md  (pass --force to replace it; for one repo, put your profile in <repo>/.claude/agents/reviewer.md)" <<<"$OUT"
for role in validator pm developer qa security adversarial docs planner scorer; do
  LABEL="AC1 fresh HOME: $role.md is the source plus the marker line"; check marked "$role" "$A/$role.md"
done

# A pre-marker install of developer: the same older body in both copies.
printf -- '---\nname: developer\n---\nOLD BODY\n' | tee "$HOME/.talos/agents/developer.md" > "$A/developer.md"
inst
LABEL="AC1 re-run: reviewer.md differing from the earlier ~/.talos copy is byte-identical"
check cmp -s "$SANDBOX/mine" "$A/reviewer.md"
LABEL="AC1 re-run: the skip line is printed again"; check grep -qF "skip (not written by Talos): $A/reviewer.md" <<<"$OUT"
LABEL="AC3 a pre-marker copy identical to the pre-run ~/.talos copy becomes the source plus the marker"
check marked developer "$A/developer.md"

inst --force
LABEL="AC2 --force replaces the user's reviewer.md with the source plus the marker"; check marked reviewer "$A/reviewer.md"

# --no-overwrite alone in its own HOME: a user's reviewer.md and an edited marked qa.md.
newhome keep
cp "$SANDBOX/mine" "$A/reviewer.md"
{ cat "$TALOS_ROOT/agents/qa.md"; printf '%s\nLOCAL\n' "$MARK"; } > "$A/qa.md"; cp "$A/qa.md" "$SANDBOX/qa-edited"
inst --no-overwrite
LABEL="AC7 --no-overwrite leaves the user's reviewer.md byte-identical"; check cmp -s "$SANDBOX/mine" "$A/reviewer.md"
LABEL="AC7 --no-overwrite leaves an edited marked qa.md byte-identical"; check cmp -s "$SANDBOX/qa-edited" "$A/qa.md"

# A symlink at reviewer.md is left alone, with and without --force.
newhome link
printf 'LINK TARGET\n' > "$SANDBOX/target.md"; cp "$SANDBOX/target.md" "$SANDBOX/target-before"
ln -s "$SANDBOX/target.md" "$A/reviewer.md"
for f in "" --force; do
  inst $f
  LABEL="AC4 symlink ${f:-default}: reviewer.md is still the same symlink"
  check [ "$(readlink "$A/reviewer.md")" = "$SANDBOX/target.md" ]
  LABEL="AC4 symlink ${f:-default}: the target's bytes are unchanged"; check cmp -s "$SANDBOX/target-before" "$SANDBOX/target.md"
  LABEL="AC4 symlink ${f:-default}: a notice names the path"; check grep -qF "notice: $A/reviewer.md" <<<"$OUT"
done

# A second Claude config (#1656): ~/.talos is shared and already current, so only
# the shipped-version list can tell that an older unmarked copy is Talos's.
newhome two
CFG="$HOME/.claude-two"; mkdir -p "$CFG/agents" "$HOME/.talos/agents"
cp "$TALOS_ROOT/agents/reviewer.md" "$HOME/.talos/agents/reviewer.md"
OLD="$TALOS_ROOT/tests/fixtures/reviewer-shipped-old.md"
cp "$OLD" "$CFG/agents/reviewer.md"
# Run from a SHA-256 repository: its object format must not change the hash.
git init -q --object-format=sha256 "$SANDBOX/sha256-repo" || exit 1
pushd "$SANDBOX/sha256-repo" >/dev/null || exit 1
inst
popd >/dev/null || exit 1
LABEL="AC1 second config: an older shipped reviewer.md becomes the source plus the marker"
check marked reviewer "$CFG/agents/reviewer.md"
LABEL="AC1 second config: installed: is printed for it"; check grep -qF "installed: $CFG/agents/reviewer.md" <<<"$OUT"
sed 's/real correctness bugs first/MY OWN FOCUS/' "$OLD" > "$CFG/agents/reviewer.md"
cp "$CFG/agents/reviewer.md" "$SANDBOX/edited-old"
inst
LABEL="AC2 an edited old version is left byte-for-byte unchanged"; check cmp -s "$SANDBOX/edited-old" "$CFG/agents/reviewer.md"
LABEL="AC2 an edited old version is reported as not written by Talos"
check grep -qF "skip (not written by Talos): $CFG/agents/reviewer.md" <<<"$OUT"
CFG=""

# The list install.sh reads must hold every role profile as it is now.
eval "$(grep '^TALOS_AGENT_ROLES=' "$TALOS_ROOT/install.sh")"
for role in ${TALOS_AGENT_ROLES:?}; do
  line="$role $(GIT_DIR=/dev/null git hash-object --no-filters --stdin < "$TALOS_ROOT/agents/$role.md" | cut -c1-12)"
  LABEL="AC3 agents/shipped-hashes.txt has the line: $line"; check grep -qxF "$line" "$TALOS_ROOT/agents/shipped-hashes.txt"
done

finish
