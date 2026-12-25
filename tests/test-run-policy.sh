#!/usr/bin/env bash
# #1712: two drivers, a shared disposable home, separate dispatch journals.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_LEASE_TTL_S=1800 TALOS_NOW=23000
export POLICY_HOME="$HOME/.talos" POLICY_AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
mkdir -p "$POLICY_HOME/maps"
registry="$POLICY_HOME/maps/index.json"
user="$POLICY_HOME/talos.pipeline.json"
printf '{"acme/widget":{"root":"%s"}}' "$(pwd -P)" > "$registry"
settings() {
  cat > "$user.new" <<JSON
{"map":{"enabled":false},"vcs":{"token_command":"cat \"\$STUB_DIR/synthetic-access\""},
 "hooks":{"post_stage":"true opaque-hook"},"projects":{"acme/widget":{
 "roles":{"security":$2},"merge":{"auto":$2,"method":"$3"},
 "agents":{"profile":"primary","runner":"custom","runner_cmd":"true opaque-command",
 "runner_args":["opaque-argument"],"profiles":{
 "primary":{"model":"$1-main","roles":{"developer":{"profile":"borrowed","fallback":["backup"]}}},
 "borrowed":{"model":"$1-role"},"backup":{"model":"$1-backup"}}}}}}
JSON
  mv "$user.new" "$user"
}
# Real reads in independent children, including the actual runner resolver.
# Keep only decisions, not a config dump or the command printed by --resolve.
cat > "$HOME/read-policy" <<'CHILD'
SCRIPT_DIR="$1"; d="$STUB_DIR"
. "$SCRIPT_DIR/pipeline-cfg-cache.sh"
printf 'merge.auto\tbogus\n' > "$_CFG_CACHE_IDX"; : > "$_CFG_CACHE_DONE"
printf '%s %s %s %s %s\n' "$(cfg agents.model)" "$(cfg_prof backup model)" "$(cfg roles.security)" "$(cfg merge.auto)" "$(cfg merge.method)" > "$d/decisions"
bash "$POLICY_AGENT" --resolve developer | sed 's/.* model=/model=/' > "$d/role"
case "$TALOS_RUN_POLICY" in *opaque-*|*synthetic-access*) touch "$d/disclosed" ;; esac
. "$SCRIPT_DIR/pipeline-token.sh"
printf 'synthetic-value' > "$d/synthetic-access"
_talos_token_get && : > "$d/accepted"
rm -f "$d/synthetic-access"
_talos_token_get || : > "$d/revoked"
CHILD
# Both worktrees share the registry and common dir. Never wait indefinitely
# when a regression prevents a driver from reaching its dispatch.
# This fixture admits exactly the two concurrent drivers it exercises.
# The generic one-lane fixture would stop the second at the lease cap.
cfg_json '{"vcs":{"provider":"github"},"issues":{"max_parallel":2},"roles":{"validator":true}}'
git commit -qm initial --allow-empty || exit 1
export OTHER_LANE="$HOME/lane"
git worktree add -q --detach "$OTHER_LANE" HEAD || exit 1
mkfifo "$HOME/started" "$HOME/release" || exit 1
exec 7<>"$HOME/started" 8<>"$HOME/release"
settings first true squash
printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
cat > "$STUB_DIR/hook.validator.1" <<'FIRST'
echo ready > "$HOME/started"
read -r -t 30 _ < "$HOME/release" || exit 1
s="$(dirname "$0")"
bash "$HOME/read-policy" "$s" || exit 1
# Reject foreign or incomplete contexts even if they have plausible settings.
( cd "$OTHER_LANE" && bash "$s/pipeline-config.sh" merge.auto ) > /dev/null 2>&1 || touch "$d/lane-rejected"
TALOS_RUN_POLICY='{}' bash "$s/pipeline-config.sh" roles.security > /dev/null 2>&1 || touch "$d/pin-rejected"
( unset TALOS_RUN_POLICY TALOS_RUN_SEAL; bash "$s/pipeline-config.sh" merge.auto ) > /dev/null 2>&1 || touch "$d/lost-rejected"
FIRST
bash "$RUN" run --issue 9 --max-iterations 1 > "$HOME/first.out" 2> "$ERR" & first=$!
if read -r -t 30 _ <&7; then
  settings second false rebase
  (
    cd "$OTHER_LANE" || exit 1
    export STUB_DIR="$HOME/second" PIPELINE_CONFIG="$OTHER_LANE/talos.pipeline.json"
    mkdir -p "$STUB_DIR"
    cp "$SANDBOX/talos.pipeline.json" "$PIPELINE_CONFIG"
    sed 's/\[9\]/[10]/' "$SANDBOX/stub/collect.json" > "$STUB_DIR/collect.json"
    sed 's/"number": 9/"number": 10/' "$SANDBOX/stub/view-issue.9" > "$STUB_DIR/view-issue.10"
    printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
    printf 'bash "$HOME/read-policy" "$(dirname "$0")"\n' > "$STUB_DIR/hook.validator.1"
    bash "$RUN" run --issue 10 --max-iterations 1 > "$HOME/second.out" 2> "$HOME/second.err"
  )
fi
echo resume >&8
wait "$first"
exec 7>&- 8>&-
for pair in first:true:squash second:false:rebase; do
  IFS=: read -r name enabled method <<<"$pair"
  d="$STUB_DIR"; [ "$name" = first ] || d="$HOME/second"
  assert_eq "$name-main $name-backup $enabled $enabled $method" "$(cat "$d/decisions" 2>/dev/null)" "$name: policy reaches a fresh shell despite a replaced index"
  assert_contains "$(cat "$d/role" 2>/dev/null)" "model=$name-role" "$name: the runner uses its borrowed model"
  assert_contains "$(cat "$d/role" 2>/dev/null)" 'fallback=backup profile=borrowed' "$name: fallback and role connection survive"
  assert_file_absent "$d/disclosed" "$name: commands, hooks, token inputs and runner args stay out of the pin"
  assert_file_exists "$d/accepted" "$name: access worked before revocation"
  assert_file_exists "$d/revoked" "$name: revocation is live"
  assert_contains "$(cat "$d/journal" 2>/dev/null)" 'hooks post_stage validator validator' "$name: the original verdict was accepted"
done
for reason in pin lane lost; do assert_file_exists "$STUB_DIR/$reason-rejected" "$reason: no defaults or cross-lane use"; done

# Keep the agent stub's successful verdict. The parent must reject it itself.
for cause in command registry trust project fallback; do
  reset_stubs; LEASE_RESET; settings first true squash
  printf '{"acme/widget":{"root":"%s"}}' "$(pwd -P)" > "$registry"
  printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
  case "$cause" in
    command|fallback)
      edit=s/opaque-command/replaced-command/
      [ "$cause" != fallback ] || edit=s/backup/removed/g
      printf 'file="$POLICY_HOME/talos.pipeline.json"; sed %s "$file" > "$file.new" && mv "$file.new" "$file"\n' "$edit" ;;
    registry) printf 'rm "$POLICY_HOME/maps/index.json"\n' ;;
    trust) printf 'chmod 666 "$POLICY_HOME/talos.pipeline.json"\n' ;;
    project) printf 'cp "$PIPELINE_CONFIG" "$d/other"; mv "$d/other" "$PIPELINE_CONFIG"\n' ;;
  esac > "$STUB_DIR/hook.validator.1"
  rn --issue 9 --max-iterations 1
  assert_contains "$(journal)" 'agent validator' "$cause: mutation reached the runner"
  assert_contains "$OUT" 'stop reason=config-unreadable' "$cause: the parent refuses the result"
  assert_not_contains "$(journal)" 'post_stage validator' "$cause: no accepted verdict"
  assert_not_contains "$(cat "$ERR")$OUT" 'opaque-command' "$cause: no command disclosed"
done
rm -f "$registry"
reset_stubs; LEASE_RESET
rn --issue 9 --max-iterations 1
assert_contains "$OUT" 'stop reason=config-unreadable' 'cannot guess which project settings to apply'
assert_not_contains "$(journal)" 'agent validator' 'unverified project never dispatches'
shaped="ghp_$(printf 'a%.0s' {1..20})"
printf '{"agents":{"profile":"%s","profiles":{"%s":{"runner":"custom","runner_cmd":"true"}}}}' "$shaped" "$shaped" > "$user"
rn --issue 9 --max-iterations 1
assert_contains "$OUT" 'stop reason=config-unreadable' 'a dropped profile selection must never become default authorization'
assert_not_contains "$(cat "$ERR")$OUT" "$shaped" 'a secret-shaped profile identifier is not logged'
printf '{' > "$user"
assert_contains "$(bash "$RUN" run --stop 2>/dev/null)" 'stop=' 'an unreadable config cannot veto a stop'

# The real collect under the driver's own pin, vcs.repo and PIPELINE_REPO unset.
# Its answer is recorded; the canned state still routes the pass.
rm -f "$user" "$registry"
reset_stubs; LEASE_RESET
unset PIPELINE_REPO
export STUB_ISSUE_LIST='[]' STUB_PR_LABELS_JSON='[]' STUB_PR_HEAD_SHA=1111111111111111111111111111111111111111
export STUB_PR_LIST='[{"number": 11, "state": "OPEN", "title": "a", "headRefName": "fix/issue-1-a", "baseRefName": "main", "isCrossRepository": false, "labels": []}]'
cat > "$GS/pipeline-status-file.sh" <<'COLLECT'
#!/usr/bin/env bash
real="$(dirname "$POLICY_AGENT")/pipeline-status-file.sh"
bash "$real" collect > "$STUB_DIR/real.json" 2> "$STUB_DIR/real.err"
printf 'pin=%s rc=%s\n' "${TALOS_RUN_SEAL:+set}" "$?" >> "$STUB_DIR/real.rc"
cat "$STUB_DIR/collect.json"
COLLECT
printf 'CONFIRMED: real\n' > "$STUB_DIR/message"
rn --issue 9 --max-iterations 1
assert_eq 'pin=set rc=0' "$(sort -u "$STUB_DIR/real.rc" 2>/dev/null)" 'a derived repo does not break the binding of the run that collects'
assert_contains "$(cat "$STUB_DIR/real.json" 2>/dev/null)" '"n": 11' 'the pinned collect read the PR'
assert_contains "$(journal)" 'agent validator' 'the run dispatches after its collect'
finish
