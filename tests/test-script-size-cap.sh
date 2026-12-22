#!/usr/bin/env bash
# test-script-size-cap.sh -- `install.sh --global` ships scripts/lib/, and no
# script grows past its size cap: 2,000 lines, or the count that
# tests/fixtures/script-size-allowlist.tsv (<path><TAB><max lines>) gives it.
# Counts are multiples of 500; a change that would pass one raises it to the next.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

# size_check <root> <allowlist> -- one line per script over its cap; rc 1 if any.
size_check() {
  local root="$1" allow="$2" rc=0 f lines max
  while IFS= read -r f; do
    f="${f#"$root"/}"
    lines="$(awk 'END { print NR }' "$root/$f")"
    max="$(awk -F '\t' -v p="$f" '$1 == p { print $2; exit }' "$allow")"
    [ "$lines" -le "${max:-2000}" ] && continue
    printf '%s: %s lines, cap %s\n' "$f" "$lines" "${max:-2000}"
    rc=1
  # `<(find` also makes `pipeline-verify.sh --guards` list this file (#832).
  done < <(find "$root/scripts" -type f \( -name '*.sh' -o -name '*.py' \) | LC_ALL=C sort)
  return "$rc"
}

# ── AC1: scripts/lib/ is installed, and a dropped lib file is pruned ─────────
SRC="$SANDBOX/src"
H="$SANDBOX/home"
mkdir -p "$SRC" "$H"
cp "$TALOS_ROOT/install.sh" "$SRC/"
cp -R "$TALOS_ROOT/scripts" "$TALOS_ROOT/agents" "$TALOS_ROOT/templates" "$TALOS_ROOT/skills" "$SRC/"
mkdir -p "$SRC/scripts/lib/vcs"
printf 'demo() { :; }\n' > "$SRC/scripts/lib/vcs/demo.sh"
printf 'DEMO = 1\n' > "$SRC/scripts/lib/vcs/demo.py"
_install() {
  env -u TALOS_HOME HOME="$H" bash "$SRC/install.sh" --global --harness generic \
    --no-agent-skills --no-oracles --no-statusline >"$SANDBOX/install.log" 2>&1
}
LIB="$H/.talos/scripts/lib/vcs"
_install
assert_eq "0" "$?" "AC1 --global exits 0"
assert_file_exists "$LIB/demo.sh" "AC1 scripts/lib/vcs/demo.sh is installed"
assert_file_exists "$LIB/demo.py" "AC1 scripts/lib/vcs/demo.py is installed"
rm -f "$SRC/scripts/lib/vcs/demo.sh"
_install
assert_file_absent "$LIB/demo.sh" "AC1 a lib file the repo dropped is removed"
assert_file_exists "$LIB/demo.py" "AC1 a lib file the repo still ships stays"

# ── AC2: the size cap ────────────────────────────────────────────────────────
F="$SANDBOX/cap"
mkdir -p "$F/scripts/lib"
_lines() { awk -v n="$1" 'BEGIN { for (i = 0; i < n; i++) print "#" }' > "$2"; }
_lines 2000 "$F/scripts/at-cap.sh"
_lines 2001 "$F/scripts/lib/unlisted.py"
_lines 2501 "$F/scripts/listed.sh"
printf 'scripts/listed.sh\t2500\n' > "$F/allow.tsv"
out="$(size_check "$F" "$F/allow.tsv")"
assert_eq "1" "$?" "AC2 an oversize script fails the check"
assert_contains "$out" "scripts/lib/unlisted.py: 2001 lines, cap 2000" "AC2 an unlisted script over 2,000 lines is named"
assert_contains "$out" "scripts/listed.sh: 2501 lines, cap 2500" "AC2 a listed script over its count is named"
assert_not_contains "$out" "at-cap.sh" "AC2 an unlisted script of exactly 2,000 lines passes"
out="$(size_check "$TALOS_ROOT" "$TALOS_ROOT/tests/fixtures/script-size-allowlist.tsv" 2>&1)"
assert_eq_ctx "0" "$?" "AC2 the repository as it stands passes" "$out"
out="$(awk -F '\t' '$2 % 500 != 0' "$TALOS_ROOT/tests/fixtures/script-size-allowlist.tsv")"
assert_eq "" "$out" "AC1 each listed count is a multiple of 500"

finish
