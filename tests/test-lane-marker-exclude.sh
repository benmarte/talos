#!/usr/bin/env bash
# test-lane-marker-exclude.sh -- #1318: the lane markers `.talos-lane-home` and
# `.talos-lane-auto` are excluded through info/exclude, like `.talos/`, so no
# `git add -A` can commit one and turn every checkout of the repo into a lane
# home. One criterion per block; every assertion label starts with its AC id.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

WTS="$TALOS_ROOT/scripts/pipeline-worktree.sh"

# mk_repo <dir> -- a fixture repo on main with one commit, no .gitignore and a
# pristine info/exclude.
mk_repo() {
  git init -q "$1" || { echo "mk_repo: git init failed in $1" >&2; exit 1; }
  git -C "$1" config user.email "test@talos.invalid"
  git -C "$1" config user.name "talos test"
  git -C "$1" symbolic-ref HEAD refs/heads/main
  printf 'base\n' > "$1/base.txt"
  git -C "$1" add base.txt
  git -C "$1" commit -q -m root || { echo "mk_repo: root commit failed in $1" >&2; exit 1; }
}

# lines <file> -- its line count, 0 when absent.
lines() { if [ -f "$1" ]; then wc -l < "$1" | tr -d ' '; else echo 0; fi; }

# ── AC4: checkpoint never stages the lane markers ───────────────────────────
R4="$SANDBOX/ac4"
mk_repo "$R4"
W4="$(cd "$R4" && bash "$WTS" create 12 "fix/issue-12-demo" 2>"$SANDBOX/ac4-create.log")"
[ -n "$W4" ] && [ -d "$W4" ] || { echo "AC4 setup: create made no worktree" >&2; exit 1; }
: > "$W4/.talos-lane-home"
: > "$W4/.talos-lane-auto"
printf 'work\n' > "$W4/feature.txt"
ck_out="$(printf '%s' '{"stage":"developer","criteria_done":[1],"criteria_remaining":[],"last_verify":{"cmd":"true","rc":0,"failing":[]},"decisions":[],"next_step":"done"}' \
  | (cd "$W4" && bash "$WTS" checkpoint 12 --local) 2>&1)"; ck_rc=$?
assert_eq_ctx "0" "$ck_rc" "AC4 checkpoint --local exits 0" "$ck_out"
committed="$(git -C "$W4" show --stat --name-only --format= HEAD)"
assert_contains "$committed" "feature.txt" "AC4 checkpoint commits the other new file"
assert_not_contains "$committed" ".talos-lane-home" "AC4 checkpoint does not commit .talos-lane-home"
assert_not_contains "$committed" ".talos-lane-auto" "AC4 checkpoint does not commit .talos-lane-auto"
status="$(git -C "$W4" status --porcelain)"
assert_not_contains "$status" ".talos-lane-home" "AC4 git status does not list .talos-lane-home"
assert_not_contains "$status" ".talos-lane-auto" "AC4 git status does not list .talos-lane-auto"

# ── AC5: this repository tracks neither marker ──────────────────────────────
tracked="$(git -C "$TALOS_ROOT" ls-files .talos-lane-home .talos-lane-auto)"; ls_rc=$?
assert_eq "0" "$ls_rc" "AC5 git ls-files runs at the Talos repository's top level"
assert_eq "" "$tracked" "AC5 neither lane marker is tracked"

# ── AC7: the default call appends the three lines, once ─────────────────────
R7="$SANDBOX/ac7"
mk_repo "$R7"
EXCL7="$R7/.git/info/exclude"
before7="$(lines "$EXCL7")"
_talos_ignore_in_tree "$R7"
assert_eq "$((before7 + 3))" "$(lines "$EXCL7")" "AC7 the default call appends exactly three lines"
for pat in .talos/ .talos-lane-home .talos-lane-auto; do
  assert_eq "1" "$(grep -cxF "$pat" "$EXCL7")" "AC7 $pat is a line of info/exclude, once"
done
_talos_ignore_in_tree "$R7"
assert_eq "$((before7 + 3))" "$(lines "$EXCL7")" "AC7 a second call appends nothing"
assert_eq "" "$(git -C "$R7" ls-files -- .gitignore)" "AC7 the repo tracks no .gitignore"
assert_file_absent "$R7/.gitignore" "AC7 no .gitignore is created"

# An info/exclude without a final newline keeps the user's last rule intact.
R7N="$SANDBOX/ac7-nonl"
mk_repo "$R7N"
EXCL7N="$R7N/.git/info/exclude"
printf '.env' > "$EXCL7N"
_talos_ignore_in_tree "$R7N"
assert_eq "$(printf '.env\n.talos/\n.talos-lane-home\n.talos-lane-auto')" "$(cat "$EXCL7N")" \
  "AC7 an exclude without a final newline keeps its last rule on its own line"

# ── AC8: an explicit pattern appends that pattern only ──────────────────────
R8="$SANDBOX/ac8"
mk_repo "$R8"
EXCL8="$R8/.git/info/exclude"
before8="$(lines "$EXCL8")"
_talos_ignore_in_tree "$R8" .talos-lane-claim
assert_eq "$((before8 + 1))" "$(lines "$EXCL8")" "AC8 an explicit pattern appends exactly one line"
assert_eq "1" "$(grep -cxF .talos-lane-claim "$EXCL8")" "AC8 that line is .talos-lane-claim"

finish
