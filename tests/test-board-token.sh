#!/usr/bin/env bash
# tests/test-board-token.sh -- board.token_command: board calls (pipeline-status.sh,
# the create-issue board add) run under their own token while every other call
# keeps the vcs.token_command one. gh and curl are stubs that record the token
# each call saw. Offline.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
unset GH_TOKEN GITHUB_TOKEN GH_CONFIG_DIR PIPELINE_RUN_ID TALOS_NOW
INST="$SANDBOX/inst"; OUT="$SANDBOX/out"; mkdir -p "$INST" "$SANDBOX/bin" "$OUT"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"
BTOK="board-tok-B2q7"; VTOK="vcs-tok-A1x9"
cat > "$SANDBOX/bin/gh" <<'GHSHIM'
#!/usr/bin/env bash
case "$1:$*" in auth:*) c=auth ;; project:*) c=project ;; api:*graphql*) c=graphql ;; *) c=rest ;; esac
printf '%s/%s %s\n' "${GH_TOKEN-unset}" "${GITHUB_TOKEN-unset}" "$c" >> "$SANDBOX/gh.log"
case "$1 $2" in
  "auth "*) exit 0 ;;
  "project list") echo '{"projects":[{"number":3,"id":"PVT_1"}]}' ;;
  "project field-list") echo '{"fields":[{"name":"Status","id":"F1","options":[{"name":"Ready","id":"O0"},{"name":"In progress","id":"O1"},{"name":"In review","id":"O2"},{"name":"Done","id":"O3"},{"name":"Blocked","id":"O4"}]}]}' ;;
  "project item-add") [ -z "${GH_DENY:-}" ] || { echo "GraphQL: Resource not accessible by integration (addProjectV2ItemById)" >&2; exit 1; }; echo '{"id":"ITEM7"}' ;;
  "project item-edit") exit 0 ;;
  "api graphql") echo '{"data":{"repository":{"issue":{"projectItems":{"nodes":[]}}}}}' ;;
  *) printf 'HTTP/2.0 201 Created\r\nContent-Type: application/json\r\n\r\n{"number":7,"html_url":"https://github.com/acme/widget/issues/7"}' ;;
esac
GHSHIM
cat > "$SANDBOX/bin/curl" <<'CURLSHIM'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$SANDBOX/curl.argv"; cat >> "$SANDBOX/curl.cfg"
case "$*" in
  *api.github.com/repos/*) echo '{"node_id":"I_7"}' ;;
  *user\(login*) echo '{"data":{"user":{"projectV2":{"id":"PVT_1"}}}}' ;;
  *fields\(first*) echo '{"data":{"node":{"fields":{"nodes":[{"id":"F1","name":"Status","options":[{"id":"O2","name":"In review"}]}]}}}}' ;;
  *items\(first*) echo '{"data":{"node":{"items":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}' ;;
  *addProjectV2Item*) echo '{"data":{"addProjectV2ItemByContentId":{"item":{"id":"ITEM7"}}}}' ;;
  *) echo '{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"ITEM7"}}}}' ;;
esac
CURLSHIM
chmod +x "$SANDBOX/bin/gh" "$SANDBOX/bin/curl"; export PATH="$SANDBOX/bin:$PATH" SANDBOX
printf 'body\n' > "$SANDBOX/body.md"
# conf <provider> <vcs token> <board token> -- talos.pipeline.json; an empty token leaves its key out.
conf() {
  printf '{"vcs":{"provider":"%s","repo":"acme/widget"%s},"board":{"project_number":3,"owner":"benm"%s},"issues":{"assignee":"none"}}\n' "$1" \
    "${2:+,\"token_command\":\"printf $2\"}" "${3:+,\"token_command\":\"printf $3\"}" > talos.pipeline.json
  rm -rf "${HOME:?}/.cache/talos"; rm -f "$SANDBOX/gh.log"
}
move() { bash "$INST/scripts/pipeline-status.sh" 7 "In review" >>"$OUT/$1.out" 2>>"$OUT/$1.err"; RC=$?; }
create() { bash "$INST/scripts/pipeline-vcs.sh" create-issue "New thing" "$SANDBOX/body.md" --label pipeline:ready >>"$OUT/$1.out" 2>>"$OUT/$1.err"; RC=$?; }
seen() { sort -u "$SANDBOX/gh.log" | tr '\n' '|'; }

conf github "$VTOK" "$BTOK"; move ac1
assert_eq "$BTOK/$BTOK graphql|$BTOK/$BTOK project|" "$(seen)" "AC1 a pipeline-status.sh board move runs every gh call with the board token"
rm -f "$SANDBOX/gh.log"; create ac1
assert_eq "0 $BTOK/$BTOK project|$VTOK/$VTOK auth|$VTOK/$VTOK rest|" "$RC $(seen)" \
  "AC1 create-issue posts the issue with the vcs token and makes its board add with the board token"

conf github "$VTOK" ""; export PIPELINE_RUN_ID=run-1593 GH_DENY=1
create ac2; _r1=$RC; create ac2; _r2=$RC; move ac2
assert_eq "0 0 0 1" "$_r1 $_r2 $RC $(grep -c '^warn reason=board-token-needed owner=benm$' "$OUT/ac2.err")" \
  "AC2 a refused board call under only vcs.token_command warns board-token-needed once per run and every verb succeeds"
unset PIPELINE_RUN_ID GH_DENY

conf github "" ""; GH_TOKEN=ambient-tok move ac3
assert_eq "ambient-tok/unset graphql|ambient-tok/unset project|" "$(seen)" "AC3 with neither key set board calls see the ambient environment unchanged"

conf github-api "$VTOK" "$BTOK"; move ac4
assert_eq "0 #7 → In review" "$RC $(tail -n 1 "$OUT/ac4.out")" "AC4 the token path move succeeds with the board token"
assert_contains "$(cat "$SANDBOX/curl.cfg")" "Bearer $BTOK" "AC4 positive control: curl got the board token on stdin"
assert_not_contains "$(cat "$OUT"/* "$SANDBOX/curl.argv" "$(git rev-parse --git-common-dir)/talos/events.jsonl" 2>/dev/null)" "$BTOK" \
  "AC4 the board token appears in no stdout or stderr or events line or curl argv"
finish
