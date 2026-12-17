#!/usr/bin/env bash
# test-merge-queue-approved-head.sh -- under `merge.queue: github` or `native`
# the provider's queue only ever takes the head `gate merge` read before its
# approval checks: the gate passes it as `enqueue-pr <pr> --sha <head>` and each
# adapter (GitHub expectedHeadOid, GitLab train sha) refuses a moved head.
#   AC1, AC2       gate merge over the journaling stubs of talos-run-sections.sh
#   AC3, AC4, AC6  the real pipeline-vcs.sh on the gh and curl stubs
#   AC5            the real pipeline-vcs.sh over a glab stub holding one MR
# No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=approved-head TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
H=feedfacefeedfacefeedfacefeedfacefeedface
jc() { journal | grep -c -E "$1"; }
mq() {  # <merge.queue> <vcs.provider> [pr-head answer] [pr-head rc]: PR 12 at the merge stage, every gate green
  merge_fixture "$ALL_APPROVALS" ", \"merge\": {\"queue\": \"$1\"}, \"vcs\": {\"provider\": \"$2\"}"
  draft_ready
  printf '0\n' > "$STUB_DIR/enqueue-pr.rc"; printf 'Queued PR #12' > "$STUB_DIR/enqueue-pr.out"
  printf '%s' "${3:-$H}" > "$STUB_DIR/pr-head.12"; printf '%s\n' "${4:-0}" > "$STUB_DIR/pr-head.12.rc"
  rm -f "$STUB_DIR/journal"; OUT="$(bash "$RUN" gate merge 12 9 </dev/null 2>"$ERR")"; RC=$?
}

# ── AC1: the head read before the approval checks is the head enqueued ───────
for m in "github github" "native github" "native gitlab"; do
  mq $m
  assert_eq "0|verdict=wait
reason=provider-queued|1" "$RC|$OUT|$(jc "^vcs enqueue-pr 12 --sha $H\$")" "AC1 merge.queue/provider=$m: enqueue-pr 12 --sha <the head read>"
  assert_eq "vcs pr-head 12>vcs check-approval-sha 12>" "$(journal | grep -oE '^vcs (pr-head|check-approval-sha) 12' | head -n 2 | tr '\n' '>')" "AC1 merge.queue/provider=$m: the head is read before check-approval-sha"
done

# ── AC2: a head read that fails or is not 40 hex stops, nothing queued ───────
for c in "github github $H 1" "native gitlab not-a-sha 0"; do
  mq $c
  assert_eq "1|stop reason=head-unresolved|0|0" "$RC|$OUT|$(jc '^vcs enqueue-pr')|$(jc '^vcs merge-pr')" "AC2 ($c): stop reason=head-unresolved, no enqueue-pr, no merge-pr"
done

# ── AC3, AC4, AC6: the real GitHub enqueue-pr on both transports ─────────────
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
S=0123456789abcdef0123456789abcdef01234567
eq() {  # <pipeline-vcs.sh args...>, the PR's head is $S
  : > "$CURL_LOG"; : > "$GH_LOG"
  OUT="$(STUB_GH_FIXTURES=1 STUB_GH_MERGE_QUEUE=on STUB_PR_HEAD_SHA="$S" bash "$VCS" "$@" </dev/null 2>"$ERR")"; RC=$?
}
mut() { grep '^https://api.github.com/graphql	' "$CURL_LOG" | grep -c -- enqueuePullRequest; }
for leg in gh curl; do
  github_leg "$leg"
  eq enqueue-pr 9 --sha "$H"
  assert_eq "1|0|0" "$RC|$(mut)|$(grep -c graphql "$CURL_LOG")" "AC3 $leg: a moved head exits 1 with no queue read and no enqueuePullRequest"
  assert_contains "$(cat "$ERR")" "head moved" "AC3 $leg: stderr says the head moved"
  assert_contains "$(cat "$ERR")" "$H" "AC3 $leg: stderr names the approved head"
  assert_contains "$(cat "$ERR")" "$S" "AC3 $leg: stderr names the PR's head"
  eq enqueue-pr 9 --sha "$S"
  assert_eq "0|Queued PR #9|1" "$RC|$OUT|$(mut)" "AC3 $leg: a matching head is enqueued"
  assert_contains "$(grep -- enqueuePullRequest "$CURL_LOG")" "\"sha\": \"$S\"" "AC3 $leg: expectedHeadOid is the --sha value"
  for bad in abc - ABCDEF0123456789ABCDEF0123456789ABCDEF01 dry; do
    case "$bad" in
      -) eq enqueue-pr 9 --sha ;;
      dry) eq --dry-run enqueue-pr 9 --sha abc ;;
      *) eq enqueue-pr 9 --sha "$bad" ;;
    esac
    assert_eq "1|0|0" "$RC|$(grep -c . "$GH_LOG")|$(grep -c . "$CURL_LOG")" "AC4 $leg --sha '$bad': exit 1, no provider call"
    assert_contains "$(cat "$ERR")" "40-character lowercase hex" "AC4 $leg --sha '$bad': stderr names the sha format"
  done
done
eq enqueue-pr 9
assert_eq "0|Queued PR #9|1" "$RC|$OUT|$(mut)" "AC6 no --sha: enqueued at the read head, as before"
assert_contains "$(grep -- enqueuePullRequest "$CURL_LOG")" "\"sha\": \"$S\"" "AC6 no --sha: expectedHeadOid is the read head"

# ── AC5: the real GitLab enqueue-pr refuses a moved head ─────────────────────
GLT="$SANDBOX/glab-train"
mkdir -p "$GLT/bin"
cat > "$GLT/bin/glab" <<'TALOS_Vh3qN8rLx2Tw'
#!/usr/bin/env bash
d="$(dirname "$0")/.."
printf '%s\n' "$*" >> "$d/log"
case "$*" in
  "api projects/acme%2Fwidget") printf '{"merge_trains_enabled": true}' ;;
  "api projects/acme%2Fwidget/merge_requests/7")
    printf '{"iid": 7, "state": "opened", "sha": "0123456789abcdef0123456789abcdef01234567", "target_branch": "main"}' ;;
  "api --paginate projects/acme%2Fwidget/merge_trains?"* | "api --paginate projects/acme%2Fwidget/merge_requests/7/notes?"*) printf '[]' ;;
  "api --method POST projects/acme%2Fwidget/merge_trains/merge_requests/7 -f sha="*) printf '[]' ;;
  *) echo "ERROR: 404 Not Found" >&2; exit 1 ;;
esac
TALOS_Vh3qN8rLx2Tw
chmod +x "$GLT/bin/glab"
git remote set-url origin git@gitlab.com:acme/widget.git
printf '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}}\n' > talos.pipeline.json
eqg() { : > "$GLT/log"; OUT="$(PATH="$GLT/bin:$PATH" bash "$VCS" enqueue-pr 7 --sha "$1" </dev/null 2>"$ERR")"; RC=$?; }
posts() { grep -c '^api --method POST projects/acme%2Fwidget/merge_trains/merge_requests/7' "$GLT/log"; }
eqg "$H"
assert_eq "1|0" "$RC|$(posts)" "AC5 a moved MR head exits 1 with no merge train POST"
assert_contains "$(cat "$ERR")" "head moved" "AC5 stderr says the head moved"
eqg "$S"
assert_eq "0|Queued PR #7|1" "$RC|$OUT|$(grep -c "^api --method POST projects/acme%2Fwidget/merge_trains/merge_requests/7 -f sha=$S\$" "$GLT/log")" "AC5 a matching head joins the train with sha=<the --sha value>"

finish
