#!/usr/bin/env bash
# test-pipeline-status.sh — regression tests for the token-GraphQL board path
# in pipeline-status.sh (#248).
#
# GitHub's GraphQL API rejects items(first:>100) with an EXCESSIVE_PAGINATION
# error. This file covers:
#   1. items() is paginated (first:100 + after:<cursor>) and finds an issue
#      that only shows up on page 2 of a 108-item project.
#   2. A GraphQL "errors" array on any request (project id, fields, items,
#      add, update) makes the script print talos:board-unverified plus the
#      GraphQL message on stderr, and NEVER the "#N → status" success line,
#      while still exiting 0 (Rule 11: board failures never block the
#      pipeline).
#   3. No request in the script asks for more than 100 records on any
#      connection.
#   4. A page with hasNextPage=true and an empty/null endCursor bails out via
#      talos:board-unverified instead of re-issuing the identical query
#      forever (#248 review follow-up).
#   5. The items() pagination loop is capped at TALOS_BOARD_MAX_PAGES pages
#      and bails out via talos:board-unverified once the cap is hit, instead
#      of looping past it.
#   6. A non-numeric or zero TALOS_BOARD_MAX_PAGES override is rejected (with
#      a one-line stderr warning) and falls back to the default cap of 50
#      instead of silently disabling the cap (#248 second follow-up).
#
# Uses the curl stub (CURL_LOG + CURL_QUEUE) — no real network calls.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

STATUS="$TALOS_ROOT/scripts/pipeline-status.sh"

export GITHUB_TOKEN="test-secret-token-12345"

cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "github-api", "repo": "acme/widget"},
 "board": {"enabled": true, "project_number": 4, "owner": "acme", "status_field": "Status"}}
EOF

USER_RESP='{"data":{"user":{"projectV2":{"id":"PVT_1"}}}}'
FIELDS_RESP='{"data":{"node":{"fields":{"nodes":[{"id":"FIELD_1","name":"Status","options":[{"id":"OPT_READY","name":"Ready"},{"id":"OPT_INPROGRESS","name":"In progress"},{"id":"OPT_INREVIEW","name":"In review"},{"id":"OPT_DONE","name":"Done"},{"id":"OPT_BLOCKED","name":"Blocked"}]}]}}}}'
UPDATE_RESP='{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"ITEM_245"}}}}'

# Page 1: 100 items, none matching issue #245. hasNextPage=true, endCursor set.
PAGE1="$(python3 -c "
import json
items = [{'id': 'item-%d' % i, 'content': {'number': 1000 + i}} for i in range(100)]
print(json.dumps({'data': {'node': {'items': {
    'nodes': items,
    'pageInfo': {'hasNextPage': True, 'endCursor': 'CURSOR_1'}
}}}}))
")"

# Page 2: 8 more items, one of which is issue #245. hasNextPage=false.
PAGE2="$(python3 -c "
import json
items = [{'id': 'p2-%d' % i, 'content': {'number': 2000 + i}} for i in range(8)]
items[3] = {'id': 'ITEM_245', 'content': {'url': 'https://github.com/acme/widget/issues/245'}}
print(json.dumps({'data': {'node': {'items': {
    'nodes': items,
    'pageInfo': {'hasNextPage': False, 'endCursor': None}
}}}}))
")"

# ── Test 1: pagination finds an item that only exists on page 2 ─────────────
: > "$CURL_LOG"
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$PAGE1" "$PAGE2" "$UPDATE_RESP" > "$CURL_QUEUE"

out="$(bash "$STATUS" 245 "In review" 2>"$SANDBOX/err1.txt")"
rc=$?
log="$(cat "$CURL_LOG")"

assert_eq 0 "$rc" "pipeline-status: exits 0 on a successful paginated update"
assert_contains "$out" "#245 → In review" "pipeline-status: prints the success line once the item is found on page 2"
assert_contains "$log" "ITEM_245" "pipeline-status: update mutation uses the item id resolved from page 2"
assert_contains "$log" "CURSOR_1" "pipeline-status: second items page request carries the cursor from page 1"
assert_not_contains "$log" "first:200" "pipeline-status: no items() request asks for 200 records"
assert_contains "$log" "first:100" "pipeline-status: items() requests are capped at 100 records per page"
assert_contains "$log" "first:50" "pipeline-status: fields() still requests at most 50 records"

# ── Test 2: a GraphQL errors array on the items query fails loud ────────────
: > "$CURL_LOG"
ERROR_RESP='{"data":{"node":null},"errors":[{"type":"EXCESSIVE_PAGINATION","message":"Requesting 200 records on the connection exceeds the first limit of 100 records."}]}'
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$ERROR_RESP" > "$CURL_QUEUE"

out="$(bash "$STATUS" 246 "In review" 2>"$SANDBOX/err2.txt")"
rc=$?
err2="$(cat "$SANDBOX/err2.txt")"

assert_eq 0 "$rc" "pipeline-status: exits 0 even when the items query returns a GraphQL error (Rule 11)"
assert_contains "$out" "talos:board-unverified project=4" "pipeline-status: prints the board-unverified marker on a GraphQL errors array"
assert_not_contains "$out" "#246 → In review" "pipeline-status: never prints the success line when the update never happened"
assert_contains "$err2" "Requesting 200 records" "pipeline-status: GraphQL error message is surfaced on stderr"

# ── Test 3: hasNextPage=true with an empty endCursor bails, doesn't loop ────
: > "$CURL_LOG"
BAD_CURSOR_PAGE='{"data":{"node":{"items":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":null}}}}}'
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$BAD_CURSOR_PAGE" > "$CURL_QUEUE"

out="$(bash "$STATUS" 247 "In review" 2>"$SANDBOX/err3.txt")"
rc=$?
err3="$(cat "$SANDBOX/err3.txt")"
items_calls="$(grep -c 'graphql' "$CURL_LOG")"

assert_eq 0 "$rc" "pipeline-status: exits 0 when a page has hasNextPage=true but an empty endCursor"
assert_contains "$out" "talos:board-unverified project=4" "pipeline-status: prints the board-unverified marker on an empty endCursor"
assert_not_contains "$out" "#247 → In review" "pipeline-status: never prints the success line when pagination bails on empty endCursor"
assert_contains "$err3" "endCursor" "pipeline-status: empty-endCursor bail explains itself on stderr"
assert_eq 3 "$items_calls" "pipeline-status: the identical items() query is NOT re-issued after an empty endCursor (user + fields + one items call only)"

# ── Test 4: the page cap stops pagination instead of looping past it ───────
: > "$CURL_LOG"
CAP_PAGE1='{"data":{"node":{"items":{"nodes":[{"id":"cap-1","content":{"number":9001}}],"pageInfo":{"hasNextPage":true,"endCursor":"CAP_CURSOR_1"}}}}}'
CAP_PAGE2='{"data":{"node":{"items":{"nodes":[{"id":"cap-2","content":{"number":9002}}],"pageInfo":{"hasNextPage":true,"endCursor":"CAP_CURSOR_2"}}}}}'
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$CAP_PAGE1" "$CAP_PAGE2" > "$CURL_QUEUE"

out="$(TALOS_BOARD_MAX_PAGES=2 bash "$STATUS" 248 "In review" 2>"$SANDBOX/err4.txt")"
rc=$?
err4="$(cat "$SANDBOX/err4.txt")"
items_calls="$(grep -c 'graphql' "$CURL_LOG")"

assert_eq 0 "$rc" "pipeline-status: exits 0 once the page cap is reached"
assert_contains "$out" "talos:board-unverified project=4" "pipeline-status: prints the board-unverified marker once the page cap is reached"
assert_not_contains "$out" "#248 → In review" "pipeline-status: never prints the success line when pagination bails on the page cap"
assert_contains "$err4" "pagination exhausted after 2 pages" "pipeline-status: page-cap bail explains itself on stderr"
assert_eq 4 "$items_calls" "pipeline-status: pagination stops at the cap (user + fields + exactly 2 items calls, no 3rd)"

# ── Test 5: a non-numeric TALOS_BOARD_MAX_PAGES override falls back to the
#    default cap (50) instead of silently disabling it ─────────────────────
: > "$CURL_LOG"
PAGE_A1='{"data":{"node":{"items":{"nodes":[{"id":"a1-1","content":{"number":9101}}],"pageInfo":{"hasNextPage":true,"endCursor":"ABC_CURSOR_1"}}}}}'
PAGE_A2='{"data":{"node":{"items":{"nodes":[{"id":"a1-2","content":{"number":9102}}],"pageInfo":{"hasNextPage":true,"endCursor":"ABC_CURSOR_2"}}}}}'
PAGE_A3='{"data":{"node":{"items":{"nodes":[{"id":"a1-3","content":{"number":9103}}],"pageInfo":{"hasNextPage":true,"endCursor":"ABC_CURSOR_3"}}}}}'
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$PAGE_A1" "$PAGE_A2" "$PAGE_A3" "$ERROR_RESP" > "$CURL_QUEUE"

out="$(TALOS_BOARD_MAX_PAGES=abc bash "$STATUS" 249 "In review" 2>"$SANDBOX/err5.txt")"
rc=$?
err5="$(cat "$SANDBOX/err5.txt")"
log5="$(cat "$CURL_LOG")"
items_calls5="$(grep -c 'graphql' "$CURL_LOG")"

assert_eq 0 "$rc" "pipeline-status: exits 0 with a non-numeric TALOS_BOARD_MAX_PAGES override"
assert_contains "$err5" "TALOS_BOARD_MAX_PAGES='abc'" "pipeline-status: warns on stderr about the invalid override value"
assert_contains "$err5" "using default 50" "pipeline-status: falls back to the default page cap of 50"
assert_not_contains "$err5" "integer expression expected" "pipeline-status: never reaches the raw -gt comparison with a non-numeric cap (the cap is not silently disabled)"
assert_contains "$log5" "ABC_CURSOR_2" "pipeline-status: pagination advances past page 1 under the fallback default cap"
assert_contains "$out" "talos:board-unverified project=4" "pipeline-status: still bails cleanly via board-unverified once the queue's staged GraphQL error is hit"
assert_eq 6 "$items_calls5" "pipeline-status: pagination consumes all 3 fresh-cursor pages plus the staged error page (user + fields + 3 items + 1 error = 6 calls)"

# ── Test 6: TALOS_BOARD_MAX_PAGES=0 also falls back to the default cap ─────
: > "$CURL_LOG"
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$PAGE_A1" "$ERROR_RESP" > "$CURL_QUEUE"

out="$(TALOS_BOARD_MAX_PAGES=0 bash "$STATUS" 250 "In review" 2>"$SANDBOX/err6.txt")"
rc=$?
err6="$(cat "$SANDBOX/err6.txt")"
items_calls6="$(grep -c 'graphql' "$CURL_LOG")"

assert_eq 0 "$rc" "pipeline-status: exits 0 with TALOS_BOARD_MAX_PAGES=0"
assert_contains "$err6" "TALOS_BOARD_MAX_PAGES='0'" "pipeline-status: warns on stderr that 0 is not a positive integer"
assert_contains "$err6" "using default 50" "pipeline-status: falls back to the default page cap of 50 for a zero override"
assert_contains "$out" "talos:board-unverified project=4" "pipeline-status: still bails cleanly via board-unverified once the queue's staged GraphQL error is hit"
assert_eq 4 "$items_calls6" "pipeline-status: page 1 is processed normally under the fallback default cap (user + fields + 1 items + 1 error = 4 calls) instead of bailing at page 1 like an unvalidated cap of 0 would"

# ── Test 6b: an issue not on the board is added; the token stays off argv ──
: > "$CURL_LOG"
export CURL_ARGV_LOG="$SANDBOX/curl.argv.log"; : > "$CURL_ARGV_LOG"
NO_MATCH_PAGE='{"data":{"node":{"items":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}'
ADD_RESP='{"data":{"addProjectV2ItemByContentId":{"item":{"id":"ITEM_251"}}}}'
printf '%s\n' "$USER_RESP" "$FIELDS_RESP" "$NO_MATCH_PAGE" '{"node_id":"I_NODE_251"}' "$ADD_RESP" "$UPDATE_RESP" > "$CURL_QUEUE"

out="$(bash "$STATUS" 251 "In review" 2>"$SANDBOX/err6b.txt")"
rc=$?
assert_eq 0 "$rc" "AC2 pipeline-status: adding an issue not yet on the board exits 0"
assert_contains "$out" "#251 → In review" "AC2 pipeline-status: the added issue is moved"
assert_contains "$(cat "$CURL_LOG")" "I_NODE_251" "AC2 pipeline-status: the add uses the node id from the issue lookup"
assert_eq 0 "$(grep -c -- "$GITHUB_TOKEN" "$CURL_ARGV_LOG")" "AC2 pipeline-status: no curl argv line holds the token"
unset CURL_ARGV_LOG

# ── Test 7 (#298): gitlab reports the board as unsupported, not a GitHub owner miss ─
cat > talos.pipeline.json <<'EOF2'
{"vcs": {"provider": "gitlab"}, "board": {"enabled": true, "project_number": 4}}
EOF2
: > "$CURL_LOG"
out="$(bash "$STATUS" 157 "Done" 2>&1)"; rc=$?
assert_eq 0 "$rc" "#298 pipeline-status: gitlab board update stays non-fatal (exit 0)"
assert_contains "$out" "board unsupported for gitlab" "#298 pipeline-status: gitlab names the board as unsupported"
assert_not_contains "$out" "board.owner not set" "#298 pipeline-status: gitlab no longer falls through to the GitHub Projects path"
assert_eq "" "$(cat "$CURL_LOG")" "#298 pipeline-status: gitlab makes no GitHub GraphQL call"

# ── #299: moving to "In progress" claims an unassigned issue ────────────────
# The stubs keep the issue's assignee in STUB_ASSIGNEE_FILE, so these assert
# the field's value. Board disabled on purpose: assignee is an issue property,
# so the claim must not depend on board.enabled.
export STUB_ASSIGNEE_FILE="$SANDBOX/assignee.state"
export STUB_CURRENT_USER=operator1
_s299_cfg() {  # $1=provider $2=board.enabled [$3=assignee]
  local _as=""
  [ -n "${3:-}" ] && _as=", \"issues\": {\"assignee\": \"$3\"}"
  printf '{"vcs": {"provider": "%s", "repo": "acme/widget"}, "board": {"enabled": %s}%s}\n' "$1" "$2" "$_as" > talos.pipeline.json
}
for _p in github github-api gitlab azure; do
  _s299_cfg "$_p" false; rm -f "$STUB_ASSIGNEE_FILE"; : > "$CURL_QUEUE"
  out="$(bash "$STATUS" 42 "In progress" 2>/dev/null)"; rc=$?
  assert_eq 0 "$rc" "#299 $_p: pipeline-status exits 0 on the claim path"
  assert_eq "operator1" "$(cat "$STUB_ASSIGNEE_FILE" 2>/dev/null)" "#299 $_p: 'In progress' assigns an unassigned issue even with board.enabled: false"
  assert_not_contains "$out" "assign" "#299 $_p: assignment messages stay off pipeline-status stdout"

  printf 'human\n' > "$STUB_ASSIGNEE_FILE"
  bash "$STATUS" 42 "in PROGRESS" >/dev/null 2>&1
  assert_eq "human" "$(cat "$STUB_ASSIGNEE_FILE")" "#299 $_p: 'In progress' preserves an existing assignee"

  _s299_cfg "$_p" false none; rm -f "$STUB_ASSIGNEE_FILE"
  bash "$STATUS" 42 "In progress" >/dev/null 2>&1
  assert_file_absent "$STUB_ASSIGNEE_FILE" "#299 $_p: issues.assignee none skips the claim"

  _s299_cfg "$_p" false; rm -f "$STUB_ASSIGNEE_FILE"
  bash "$STATUS" 42 "In review" >/dev/null 2>&1
  assert_file_absent "$STUB_ASSIGNEE_FILE" "#299 $_p: statuses other than 'In progress' never assign"
done

# Board enabled (no project configured) claims too.
_s299_cfg github true; rm -f "$STUB_ASSIGNEE_FILE"
bash "$STATUS" 42 "In progress" >/dev/null 2>&1
assert_eq "operator1" "$(cat "$STUB_ASSIGNEE_FILE" 2>/dev/null)" "#299 github: 'In progress' assigns with board.enabled: true as well"
unset STUB_ASSIGNEE_FILE STUB_CURRENT_USER

finish
