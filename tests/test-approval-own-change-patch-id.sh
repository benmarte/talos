#!/usr/bin/env bash
# check-approval-sha keeps a stamp across a rebase or base merge whose files
# merge cleanly with the base, judges a file that conflicts with the base as
# changed (fail closed: patch-id never keeps a stamp), and treats the stamp as
# stale when the PR's own files cannot be listed (#1463).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
git config user.email "test@talos.invalid"
git config user.name "talos-test"
printf '{}' > cfg.json
export PIPELINE_CONFIG="$SANDBOX/cfg.json"

check() { # <head> <marker>
  STUB_PR_HEAD_SHA="$1" STUB_PR_BASE_REF_NAME="main" \
  STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
  STUB_PR_COMMENTS_JSON="$(printf '[{"body":"ok\\n<!-- talos:approval sha=%s role=qa -->"}]' "$2")" \
  bash "$VCS" check-approval-sha 9 2>&1
}
lines() { # <first> <last> -- a file with those two lines at the ends
  printf '%s\n' "$1" l2 l3 l4 l5 l6 l7 l8 l9 l10 l11 "$2"
}

# shared.sh merges cleanly (the base edits its far end). conf.sh is never merged
# by git (-merge), so a base edit to it conflicts and is resolved by hand.
printf 'conf.sh -merge\n' > .gitattributes
lines l1 l12 > shared.sh
lines l1 l12 > conf.sh
printf 'bin0\0one' > bin.dat
git add .gitattributes shared.sh conf.sh bin.dat
git commit -q -m base
BASE0="$(git rev-parse HEAD)"

git checkout -q -b pr "$BASE0"
lines pr-own l12 > shared.sh
lines pr-own l12 > conf.sh
printf 'bin0\0pr' > bin.dat
git commit -q -am "pr: own change"
MARKER="$(git rev-parse HEAD)"

git checkout -q -b basebr "$BASE0"
lines l1 base-edit > shared.sh
git commit -q -am "sibling: same file"
BASE1="$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$BASE1"

# Rebased onto the newer base: the shared file merges cleanly.
git checkout -q -b rebased "$BASE1"
lines pr-own base-edit > shared.sh
lines pr-own l12 > conf.sh
printf 'bin0\0pr' > bin.dat
git commit -q -am "pr: own change"
REBASED="$(git rev-parse HEAD)"
out="$(check "$REBASED" "$MARKER")"; rc=$?
assert_exit_code 0 "$rc" "AC1 rebase onto a base editing the same file keeps the approval"
assert_not_contains "$out" "STALE" "AC1 rebase: no STALE line"

# Merged the base instead.
git checkout -q -b merged "$MARKER"
git merge -q --no-edit "$BASE1" >/dev/null 2>&1
out="$(check "$(git rev-parse HEAD)" "$MARKER")"; rc=$?
assert_exit_code 0 "$rc" "AC1 merging a base editing the same file keeps the approval"

# A base that conflicts with the PR's file: even a resolution to the same own
# change is stale, because a conflict resolution can move the approved hunk.
git checkout -q -b conflictbase "$BASE1"
lines l1 base-edit > conf.sh
git commit -q -am "sibling: conflicting edit"
git update-ref refs/remotes/origin/main "$(git rev-parse HEAD)"
lines pr-own base-edit > conf.sh
lines pr-own base-edit > shared.sh
printf 'bin0\0pr' > bin.dat
git commit -q -am "pr: own change, conflict resolved"
out="$(check "$(git rev-parse HEAD)" "$MARKER")"; rc=$?
assert_exit_code 1 "$rc" "AC1 a conflict resolved to the same own change is stale (fail closed)"
assert_contains "$out" "conf.sh" "AC1 conflict: names the conflicting file"
assert_not_contains "$out" "shared.sh" "AC1 conflict: the cleanly merging file is not named"
git update-ref refs/remotes/origin/main "$BASE1"

# Each variant is the rebased head plus one change to the PR's own work.
stale_after() { # <label> <file> <command...>
  local label="$1" file="$2"; shift 2
  git checkout -q --detach "$REBASED"
  "$@"
  git commit -q -am "$label"
  out="$(check "$(git rev-parse HEAD)" "$MARKER")"; rc=$?
  assert_exit_code 1 "$rc" "AC2 $label is stale"
  assert_contains "$out" "$file" "AC2 $label names the file"
}
extra_line() { printf 'extra\n' >> shared.sh; }
indent() { lines '  pr-own' base-edit > shared.sh; }
no_eol() { printf '%s' "$(cat shared.sh)" > shared.sh; }
mode() { git update-index --chmod=+x shared.sh; chmod +x shared.sh; }
binary() { printf 'bin0\0other' > bin.dat; }
stale_after "one extra own line" shared.sh extra_line
stale_after "a whitespace-only own edit" shared.sh indent
stale_after "dropping the final newline" shared.sh no_eol
stale_after "a mode change" shared.sh mode
stale_after "a swapped binary" bin.dat binary

# A hunk moved between two places with identical context has the same patch-id.
# Only a file that conflicts with the base may be judged by patch-id.
routes() { # <block given the extra line>
  local b
  for b in health admin; do
    printf '%s\n' "- path: /$b" '  methods:' '  - GET' '  - POST' '  cors: false'
    [ "$b" != "$1" ] || printf '  auth: none\n'
    printf '%s\n' '  timeout: 30' '  retries: 2' '  log: true'
  done
}
git checkout -q --detach "$BASE0"
routes none > routes.yml
git add routes.yml
git commit -q -m routes
ROUTES0="$(git rev-parse HEAD)"
routes health > routes.yml
git commit -q -am "pr: open health"
APPROVED="$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$ROUTES0"
moved_is_stale() { # <label> <start>
  git checkout -q --detach "$2"
  routes admin > routes.yml
  git commit -q -am "move the line"
  out="$(check "$(git rev-parse HEAD)" "$APPROVED")"; rc=$?
  assert_exit_code 1 "$rc" "AC2 $1 is stale"
  assert_contains "$out" "routes.yml" "AC2 $1 names the file"
}
moved_is_stale "a moved hunk on an unchanged base" "$APPROVED"
git checkout -q --detach "$ROUTES0"
printf 'other\n' > other.txt
git add other.txt
git commit -q -m sibling
git update-ref refs/remotes/origin/main "$(git rev-parse HEAD)"
moved_is_stale "a moved hunk after a rebase" "$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$BASE1"

# AC3: the listing of the PR's own files fails. The delta since the marker is
# waivable (README.md), so only the failed listing can stale the stamp.
git checkout -q --detach "$MARKER"
printf 'doc\n' > README.md
git add README.md
git commit -q -m docs
DOCS="$(git rev-parse HEAD)"
out="$(check "$DOCS" "$MARKER")"; rc=$?
assert_exit_code 0 "$rc" "AC3 control: the waivable delta is current when git works"

# A git wrapper that fails only the three-dot listing.
mkdir -p "$SANDBOX/fakebin"
REAL_GIT="$(command -v git)"
{
  printf '#!/usr/bin/env bash\n'
  printf 'case "$*" in "diff "*...*) exit 128 ;; esac\n'
  printf 'exec "%s" "$@"\n' "$REAL_GIT"
} > "$SANDBOX/fakebin/git"
chmod +x "$SANDBOX/fakebin/git"
out="$(PATH="$SANDBOX/fakebin:$PATH" check "$DOCS" "$MARKER")"; rc=$?
assert_exit_code 1 "$rc" "AC3 failed own-file listing is stale"
assert_contains "$out" "STALE qa:pass (qa)" "AC3 names the stale approval"

finish
