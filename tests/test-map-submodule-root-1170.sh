#!/usr/bin/env bash
# test-map-submodule-root-1170.sh -- a map rendered in a git submodule records the
# submodule's checkout as the registry entry's root (#1170). Tests are named by
# the spec's id.
#   AC1 root is the submodule's physical path, not <super>/.git/modules
#   AC2 the Projects page reads the entry as a present checkout
#   AC3 a global save's live-run check reads the submodule's own lanes directory
#   AC4 a main checkout and its linked worktree still record the main checkout
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
unset PIPELINE_CONFIG TALOS_ROLE TALOS_RUN_STARTED TALOS_RUN_PID

new_repo() {  # <dir>: a repository with one commit, independent of ambient git config
  git init -q "$1"
  git -C "$1" config user.email "test@talos.invalid"
  git -C "$1" config user.name "talos-test"
  git -C "$1" commit -q --allow-empty -m init
}
render() {  # <checkout> <home>: `talos.sh map` as run in that checkout
  (cd "${1:?}" && TALOS_HOME="$2" bash "$TALOS" map > "$SANDBOX/out" 2>&1)
}
entry() {  # <home> <python expression over e, the acme/widget entry>; -B: no __pycache__ in scripts/
  python3 -I -B -c '
import json, os, sys, types
sys.path.insert(0, sys.argv[3])
import talos_settings_projects as projects
import talos_settings_save as save
e = json.load(open(sys.argv[1] + "/maps/index.json"))["acme/widget"]
print(eval(sys.argv[2]))' "$1" "$2" "$TALOS_ROOT/scripts" 2>&1
}

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$PIPELINE_CONFIG"

new_repo "$SANDBOX/lib"
new_repo "$SANDBOX/super"
git -C "$SANDBOX/super" -c protocol.file.allow=always submodule --quiet add "$SANDBOX/lib" sub
SUB="$(cd "$SANDBOX/super/sub" && pwd -P)"
SUB_LANES="$(cd "$SANDBOX/super/.git/modules/sub" && pwd -P)/talos/lanes"
H="$SANDBOX/th-sub"
render "$SANDBOX/super/sub" "$H"

assert_eq "$SUB" "$(entry "$H" 'e.get("root")')" "AC1 a render in a submodule records the submodule checkout as root"
assert_eq "True" "$(entry "$H" 'projects.present(e)')" "AC2 the entry's root is a present checkout"
assert_eq "False" "$(entry "$H" 'projects.facts(types.SimpleNamespace(links={}), {"acme/widget": e}, save.load_map(), "acme/widget")["badge"] == "folder missing"')" "AC2 the Projects page does not show folder missing"
assert_eq "$SUB_LANES" "$(entry "$H" 'os.path.realpath(save.lanes_of("acme/widget", e["root"]))')" "AC3 the live-run check reads the submodule's lanes"

new_repo "$SANDBOX/main"
git -C "$SANDBOX/main" worktree add -q -b lane-x "$SANDBOX/lane-wt" HEAD
MAIN="$(cd "$SANDBOX/main" && pwd -P)"
render "$SANDBOX/main" "$SANDBOX/th-main"
assert_eq "$MAIN" "$(entry "$SANDBOX/th-main" 'e.get("root")')" "AC4 from a main checkout root is that checkout"
render "$SANDBOX/lane-wt" "$SANDBOX/th-lane"
assert_eq "$MAIN" "$(entry "$SANDBOX/th-lane" 'e.get("root")')" "AC4 from a linked worktree root is the main checkout"

finish
