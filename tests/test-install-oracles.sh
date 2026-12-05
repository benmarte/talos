#!/usr/bin/env bash
# tests/test-install-oracles.sh -- install.sh ships TanStack Oracles' skills
# (@tanstack/oracles): the package's skills/ and docs/ are vendored, and one
# pointer skill per upstream skill is written (#1144).
#
# The package is a fixture directory passed as TALOS_ORACLES_SOURCE, or (for the
# fetch) a tarball written by an `npm` stub first on PATH. The real npm, the real
# `claude`, the real Claude config and the network are never touched.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

INSTALL="$TALOS_ROOT/install.sh"
BASH_BIN="$(command -v bash)"
SKILLS="oracles-design oracles-explore oracles-review"
SORTED="oracles-design
oracles-explore
oracles-review"

# make_package <dir> -- a directory shaped like the extracted package.
make_package() {
  local d="$1"
  mkdir -p "$d/skills/oracles-design" "$d/skills/oracles-explore" "$d/skills/oracles-review" "$d/docs"
  printf '{\n  "name": "@tanstack/oracles",\n  "version": "9.8.7"\n}\n' > "$d/package.json"
  printf -- '---\nname: oracles-design\ndescription: Write or change an oracle: laws, models & "histories" (50%% | \\n).\n---\nSee [the checklist](../../docs/oracle-checklist.md).\n' > "$d/skills/oracles-design/SKILL.md"
  printf -- "---\nname: oracles-explore\ndescription: 'First session in a repo: find bugs, propose potential laws.'\n---\nExplore.\n" > "$d/skills/oracles-explore/SKILL.md"
  printf -- '---\nname: oracles-review\ndescription: Challenge whether an oracle enforces its law.\n---\nReview.\n' > "$d/skills/oracles-review/SKILL.md"
  printf 'checklist v1\n' > "$d/docs/oracle-checklist.md"
  printf 'MIT fixture licence\n' > "$d/LICENSE"
}

# repo_inst <source> <target> [args...] -- a per-repo install. $OUT, $RC.
repo_inst() {
  local src="$1" t="$2"; shift 2
  mkdir -p "$t"
  OUT="$(TALOS_ORACLES_SOURCE="$src" "$BASH_BIN" "$INSTALL" "$t" --no-agents-md --no-agent-skills --harness claude "$@" 2>&1)"; RC=$?
}

same_file() { if cmp -s "$1" "$2"; then pass "$3"; else fail "$3" "differs: $1 vs $2"; fi; }
same_tree() { if diff -r "$1" "$2" >/dev/null 2>&1; then pass "$3"; else fail "$3" "differs: $1 vs $2"; fi; }
# fm_lines <file> -- its name: and description: lines.
fm_lines() { grep -E '^(name|description):' "$1" 2>/dev/null; }
# line_no <file> <fixed text> -- the first line holding the text.
line_no() { grep -nF -- "$2" "$1" 2>/dev/null | head -1 | cut -d: -f1; }
# before <file> <first> <second> -- 1 when both appear and <first> comes first.
before() {
  local a b
  a="$(line_no "$1" "$2")"; b="$(line_no "$1" "$3")"
  if [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]; then echo 1; else echo 0; fi
}

PKG="$SANDBOX/package"
make_package "$PKG"

# ── AC1, AC2: a first per-repo install ───────────────────────────────────────
T="$SANDBOX/repo"
S="$T/.claude/skills"
V="$T/.claude/oracles"
repo_inst "$PKG" "$T"
assert_eq "0" "$RC" "AC1 a per-repo install exits 0"
same_tree "$PKG/skills" "$V/skills" "AC1 skills/ is vendored to .claude/oracles/skills"
same_tree "$PKG/docs" "$V/docs" "AC1 docs/ is vendored to .claude/oracles/docs"
same_file "$PKG/LICENSE" "$V/LICENSE" "AC1 the package LICENSE goes beside them"
assert_eq "9.8.7" "$(cat "$V/VERSION" 2>/dev/null)" "AC1 VERSION holds the package.json version"
assert_contains "$OUT" "oracles: 9.8.7 (@tanstack/oracles), 3 skill(s) into $S/" "AC1 prints the oracles summary line"

for name in $SKILLS; do
  p="$S/$name/SKILL.md"
  assert_eq "$(fm_lines "$PKG/skills/$name/SKILL.md")" "$(fm_lines "$p")" "AC2 $name: the pointer copies name: and description: byte for byte"
  assert_eq "1" "$(before "$p" "node_modules/@tanstack/oracles/skills/$name/SKILL.md" ".claude/oracles/skills/$name/SKILL.md")" "AC2 $name: the pointer names node_modules before the vendored copy"
done
assert_eq "$SORTED" "$(cat "$S/.oracles-manifest" 2>/dev/null)" "AC2 the pointer names are listed, sorted, in .oracles-manifest"

# ── AC3: a re-install refreshes the vendored tree and the pointers ───────────
printf -- '---\nname: oracles-review\ndescription: Challenge the law itself, v2.\n---\nReview v2.\n' > "$PKG/skills/oracles-review/SKILL.md"
printf 'checklist v2\n' > "$PKG/docs/oracle-checklist.md"
repo_inst "$PKG" "$T"
assert_eq "0" "$RC" "AC3 a re-install exits 0"
same_file "$PKG/skills/oracles-review/SKILL.md" "$V/skills/oracles-review/SKILL.md" "AC3 the vendored skill is updated"
same_file "$PKG/docs/oracle-checklist.md" "$V/docs/oracle-checklist.md" "AC3 the vendored doc is updated"
assert_eq "$(fm_lines "$PKG/skills/oracles-review/SKILL.md")" "$(fm_lines "$S/oracles-review/SKILL.md")" "AC3 the oracles-review pointer carries the new description"
assert_not_contains "$OUT" "skip (exists): $S/oracles-" "AC3 a listed pointer is rewritten without --force"
assert_eq ".oracles-manifest
$SORTED" "$(ls -A "$S" | LC_ALL=C sort)" "AC3 the re-install leaves no temp file in the skills dir"
assert_eq "LICENSE
VERSION
docs
skills" "$(ls -A "$V" | LC_ALL=C sort)" "AC3 the re-install leaves no temp file in the vendored tree"

# ── AC4: the user's own skill is kept ────────────────────────────────────────
O="$SANDBOX/repo-own"
OS="$O/.claude/skills"
mkdir -p "$OS/oracles-review"
printf 'my own review skill, no trailing newline' > "$OS/oracles-review/SKILL.md"
cp "$OS/oracles-review/SKILL.md" "$SANDBOX/own.orig"
repo_inst "$PKG" "$O"
assert_eq "0" "$RC" "AC4 an install beside a user's own skill exits 0"
assert_contains "$OUT" "skip (exists): $OS/oracles-review/SKILL.md" "AC4 the user's own skill is skipped"
same_file "$SANDBOX/own.orig" "$OS/oracles-review/SKILL.md" "AC4 the user's own skill is unchanged byte for byte"
assert_eq "oracles-design
oracles-explore" "$(cat "$OS/.oracles-manifest" 2>/dev/null)" "AC4 the user's own skill is not listed"
# A listed pointer replaced by a symlinked directory is not written through.
mkdir -p "$SANDBOX/outside"
cp "$SANDBOX/own.orig" "$SANDBOX/outside/SKILL.md"
rm -rf "${S:?}/oracles-design"
ln -s "$SANDBOX/outside" "$S/oracles-design"
repo_inst "$PKG" "$T" --force
same_file "$SANDBOX/own.orig" "$SANDBOX/outside/SKILL.md" "AC4 a symlinked skill directory is not written through, even with --force"

# ── AC5: --no-oracles ────────────────────────────────────────────────────────
N="$SANDBOX/repo-none"
repo_inst "$PKG" "$N" --no-oracles
assert_eq "0" "$RC" "AC5 --no-oracles exits 0"
assert_file_absent "$N/.claude/oracles" "AC5 --no-oracles creates no .claude/oracles/"
assert_file_absent "$N/.claude/skills/.oracles-manifest" "AC5 --no-oracles writes no .oracles-manifest"
assert_contains "$OUT" "oracles: skipped (--no-oracles)" "AC5 --no-oracles says so"

# ── AC6: a source that cannot be read ────────────────────────────────────────
M="$SANDBOX/repo-missing"
repo_inst "$SANDBOX/no-such-package" "$M"
assert_eq "0" "$RC" "AC6 a missing source: the install exits 0"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep 'oracles' | grep -c 'SKIPPED:')" "AC6 a missing source: exactly one oracles SKIPPED: line"
assert_file_absent "$M/.claude/oracles" "AC6 a missing source: nothing is vendored"
assert_contains "$OUT" "Done. Next steps:" "AC6 a missing source: the install runs to Done."

# ── a package holding a symlink is refused before anything is copied ─────────
# cp follows a symlink at the top of the package, so one could pull any local
# file into the repo tree.
mkdir -p "$SANDBOX/secret-dir"
printf 'local secret\n' > "$SANDBOX/secret-dir/key"
for part in LICENSE docs skills nested; do
  P="$SANDBOX/package-link-$part"
  make_package "$P"
  case "$part" in
    LICENSE) rm "${P:?}/LICENSE"; ln -s "$SANDBOX/secret-dir/key" "$P/LICENSE" ;;
    nested)  ln -s "$SANDBOX/secret-dir/key" "$P/docs/key.md" ;;
    *)       rm -rf "${P:?}/${part:?}"; ln -s "$SANDBOX/secret-dir" "$P/$part" ;;
  esac
  R="$SANDBOX/repo-link-$part"
  repo_inst "$P" "$R"
  assert_eq "0" "$RC" "symlink $part: the install exits 0"
  assert_eq "1" "$(printf '%s\n' "$OUT" | grep 'oracles: SKIPPED:' | grep -c 'symlink')" "symlink $part: one SKIPPED: line names the symlink"
  assert_file_absent "$R/.claude/oracles" "symlink $part: nothing is vendored"
  assert_file_absent "$R/.claude/skills/.oracles-manifest" "symlink $part: no pointer is written"
done

# ── AC7: the fetch ───────────────────────────────────────────────────────────
NPM_BIN="$SANDBOX/npm-bin"
mkdir -p "$NPM_BIN" "$SANDBOX/tarball"
cp -R "$PKG" "$SANDBOX/tarball/package"
cat > "$NPM_BIN/npm" <<'TALOS_Wd8nR4kLqP2sY'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$NPM_LOG"
tar -czf "$PWD/tanstack-oracles-9.8.7.tgz" -C "$NPM_FIXTURE" package || exit 1
echo tanstack-oracles-9.8.7.tgz
TALOS_Wd8nR4kLqP2sY
chmod +x "$NPM_BIN/npm"
F="$SANDBOX/repo-fetch"
mkdir -p "$F"
export NPM_LOG="$SANDBOX/npm.log" NPM_FIXTURE="$SANDBOX/tarball"
: > "$NPM_LOG"
OUT="$(env -u TALOS_ORACLES_SOURCE PATH="$NPM_BIN:$PATH" "$BASH_BIN" "$INSTALL" "$F" --no-agents-md --no-agent-skills --harness claude 2>&1)"; RC=$?
assert_eq "0" "$RC" "AC7 an install that fetches exits 0"
assert_eq "pack @tanstack/oracles@latest" "$(cat "$NPM_LOG")" "AC7 the installer calls npm pack @tanstack/oracles@latest"
same_tree "$PKG/skills" "$F/.claude/oracles/skills" "AC7 the fetched tarball's skills are vendored"
assert_eq "9.8.7" "$(cat "$F/.claude/oracles/VERSION" 2>/dev/null)" "AC7 the fetched version is recorded"
# A tarball whose package/ is itself a symlink is refused too.
mkdir -p "$SANDBOX/tarball-link"
ln -s "$PKG" "$SANDBOX/tarball-link/package"
L="$SANDBOX/repo-fetch-link"
mkdir -p "$L"
OUT="$(env -u TALOS_ORACLES_SOURCE PATH="$NPM_BIN:$PATH" NPM_FIXTURE="$SANDBOX/tarball-link" "$BASH_BIN" "$INSTALL" "$L" --no-agents-md --no-agent-skills --harness claude 2>&1)"; RC=$?
assert_eq "0" "$RC" "symlink package/: the install exits 0"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep 'oracles: SKIPPED:' | grep -c 'symlink')" "symlink package/: one SKIPPED: line names the symlink"
assert_file_absent "$L/.claude/oracles" "symlink package/: nothing is vendored"

# ── AC8: --global with the Claude adapter ────────────────────────────────────
G="$SANDBOX/global"
mkdir -p "$G/claude/skills/oracles-explore"
cp "$SANDBOX/own.orig" "$G/claude/skills/oracles-explore/SKILL.md"
OUT="$(env CLAUDE_CONFIG_DIR="$G/claude" TALOS_HOME="$G/talos" TALOS_AGENTS_HOME="$G/agents" TALOS_ORACLES_SOURCE="$PKG" \
  "$BASH_BIN" "$INSTALL" --global --harness claude --no-statusline --no-agent-skills 2>&1)"; RC=$?
assert_eq "0" "$RC" "AC8 a global install exits 0"
same_tree "$PKG/skills" "$G/talos/oracles/skills" "AC8 skills/ is copied to \$TALOS_HOME/oracles"
same_tree "$PKG/docs" "$G/talos/oracles/docs" "AC8 docs/ is copied to \$TALOS_HOME/oracles"
for name in oracles-design oracles-review; do
  p="$G/claude/skills/$name/SKILL.md"
  assert_eq "$(fm_lines "$PKG/skills/$name/SKILL.md")" "$(fm_lines "$p")" "AC8 $name: the pointer is in the Claude config's skills dir"
  assert_eq "1" "$(before "$p" "node_modules/@tanstack/oracles/skills/$name/SKILL.md" "$G/talos/oracles/skills/$name/SKILL.md")" "AC8 $name: the fallback is the absolute \$TALOS_HOME copy"
done
# --global overwrites by default; a skill Talos did not write still needs --force.
same_file "$SANDBOX/own.orig" "$G/claude/skills/oracles-explore/SKILL.md" "AC4 a global install keeps the user's own skill without --force"

# ── AC9: the role profiles ───────────────────────────────────────────────────
# paragraph_with <file> <skill> -- the blank-line separated block naming it.
paragraph_with() { awk -v RS= -v want="\`$2\`" 'index($0, want)' "$1" | tr '\n' ' '; }
for pair in developer:oracles-design developer:oracles-evaluate-review reviewer:oracles-review; do
  role="${pair%%:*}"; name="${pair#*:}"
  para="$(paragraph_with "$TALOS_ROOT/agents/$role.md" "$name")"
  assert_contains "$para" "$name" "AC9 agents/$role.md names $name"
  assert_contains "$para" "only when the target repo depends on \`@tanstack/oracles\`" "AC9 agents/$role.md: $name applies only with the dependency"
  assert_eq "1" "$(grep -cxF -- "$name" "$TALOS_ROOT/tests/fixtures/agent-skills.txt")" "AC9 tests/fixtures/agent-skills.txt lists $name"
done

# ── AC10: agent-skills vendoring is untouched ────────────────────────────────
UP="$SANDBOX/upstream"
mkdir -p "$UP/skills/test-driven-development"
printf -- '---\nname: test-driven-development\n---\nfixture\n' > "$UP/skills/test-driven-development/SKILL.md"
git -C "$UP" init -q
git -C "$UP" add -A
git -C "$UP" -c user.email=t@t -c user.name=t commit -qm fixture
B="$SANDBOX/repo-both"
mkdir -p "$B"
OUT="$(TALOS_AGENT_SKILLS_REPO="$UP" TALOS_ORACLES_SOURCE="$PKG" "$BASH_BIN" "$INSTALL" "$B" --no-agents-md --harness claude 2>&1)"; RC=$?
assert_eq "0" "$RC" "AC10 an install with both fixtures exits 0"
same_file "$UP/skills/test-driven-development/SKILL.md" "$B/.claude/skills/test-driven-development/SKILL.md" "AC10 the agent-skills fixture skill is vendored"
assert_eq "test-driven-development" "$(cat "$B/.claude/skills/.agent-skills-manifest" 2>/dev/null)" "AC10 .agent-skills-manifest is written"

finish
