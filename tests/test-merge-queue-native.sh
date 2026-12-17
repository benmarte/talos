#!/usr/bin/env bash
# test-merge-queue-native.sh -- `merge.queue: native` (#1466) picks the
# provider's own merge queue: GitHub's merge queue, GitLab merge trains, and
# Talos's own queue where the provider has none. Tests are named by the spec's
# criterion id.
#   AC1, AC3  gate merge over the journaling stubs of tests/talos-run-sections.sh
#   AC2       the same gate on gitlab, then the real pipeline-vcs.sh enqueue-pr
#             over a glab stub that holds one merge train
# No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=native TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
jc() { journal | grep -c -E "$1"; }
# mq <merge.queue> <vcs.provider>: PR 12 (issue 9) at the merge stage, every gate green.
mq() {
  merge_fixture "$ALL_APPROVALS" ", \"merge\": {\"queue\": \"$1\"}, \"vcs\": {\"provider\": \"$2\"}"
  draft_ready
  printf '0\n' > "$STUB_DIR/enqueue-pr.rc"; printf 'Queued PR #12' > "$STUB_DIR/enqueue-pr.out"
}
gm() { rm -f "$STUB_DIR/journal"; OUT="$(bash "$RUN" gate merge 12 9 </dev/null 2>"$ERR")"; RC=$?; }

# ── AC1: native on GitHub makes the same merge-queue calls as github ─────────
for q in github native; do
  mq "$q" github; gm
  assert_eq "0|verdict=wait
reason=provider-queued" "$RC|$OUT" "AC1 merge.queue=$q on github: the PR waits provider-queued"
  assert_eq "1|0" "$(jc '^vcs enqueue-pr 12( --sha [0-9a-f]{40})?$')|$(jc '^vcs merge-pr')" "AC1 merge.queue=$q on github: one enqueue-pr 12, no merge-pr"
  eval "J_$q=\"\$(journal)\""
done
assert_eq "$J_github" "$J_native" "AC1 native and github make the same provider calls on github"

# ── AC2: native on GitLab goes to the merge train, never a direct merge ──────
mq native gitlab; gm
assert_eq "0|verdict=wait
reason=provider-queued" "$RC|$OUT" "AC2 merge.queue=native on gitlab: the MR waits provider-queued"
assert_eq "1|0" "$(jc '^vcs enqueue-pr 12( --sha [0-9a-f]{40})?$')|$(jc '^vcs merge-pr')" "AC2 merge.queue=native on gitlab: one enqueue-pr 12, no merge-pr"
mq github gitlab; gm
assert_eq "0|verdict=block
reason=merge-queue-unsupported|0|0" "$RC|$OUT|$(jc '^vcs enqueue-pr')|$(jc '^vcs merge-pr')" "AC2 merge.queue=github on gitlab still blocks merge-queue-unsupported, no merge train"

GLT="$SANDBOX/glab-train"
mkdir -p "$GLT/bin"
cat > "$GLT/bin/glab" <<'TALOS_kq7Wm2xPz9Lb'
#!/usr/bin/env bash
d="$(dirname "$0")/.."
printf '%s\n' "$*" >> "$d/log"
case "$*" in
  "api projects/acme%2Fwidget") printf '{"merge_trains_enabled": true}' ;;
  "api projects/acme%2Fwidget/merge_requests/7")
    printf '{"iid": 7, "state": "%s", "sha": "0123456789abcdef0123456789abcdef01234567", "target_branch": "main"}' "$(cat "$d/state")" ;;
  "api --paginate projects/acme%2Fwidget/merge_trains?"*) cat "$d/cars" 2>/dev/null || printf '[]' ;;
  "api --paginate projects/acme%2Fwidget/merge_requests/7/notes?"*) printf '[]' ;;
  "api --method POST projects/acme%2Fwidget/merge_trains/merge_requests/7 -f sha="*)
    printf '[{"merge_request": {"iid": 7}, "target_branch": "main", "status": "idle"}]' | tee "$d/cars" ;;
  *) echo "ERROR: 404 Not Found" >&2; exit 1 ;;
esac
TALOS_kq7Wm2xPz9Lb
chmod +x "$GLT/bin/glab"
git remote set-url origin git@gitlab.com:acme/widget.git
printf '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}}\n' > talos.pipeline.json
eqg() {  # <MR state>
  printf '%s' "$1" > "$GLT/state"; : > "$GLT/log"
  OUT="$(PATH="$GLT/bin:$PATH" bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" enqueue-pr 7 </dev/null 2>"$ERR")"; RC=$?
}
posts() { grep -c '^api --method POST projects/acme%2Fwidget/merge_trains/merge_requests/7 -f sha=0123456789abcdef0123456789abcdef01234567$' "$GLT/log"; }
eqg opened
assert_eq "0|Queued PR #7|1" "$RC|$OUT|$(posts)" "AC2 enqueue-pr adds the MR to the merge train at its head sha"
assert_eq "0" "$(grep -c 'merge_requests/7/merge\b' "$GLT/log")" "AC2 enqueue-pr never calls the MR merge endpoint"
eqg opened
assert_eq "0|PR #7 already queued|0" "$RC|$OUT|$(posts)" "AC2 an MR already on the train is not added again"
eqg merged
assert_eq "0|PR #7 merged by the merge train|0" "$RC|$OUT|$(posts)" "AC2 enqueue-pr reports the MR merged once the train merged it"

# ── AC3: native on Azure DevOps falls back to the Talos queue, one line ──────
mq native azure
printf '0\n' > "$STUB_DIR/read-comments.rc"; printf '{"comments":[]}' > "$STUB_DIR/read-comments.out"
printf '0\n' > "$STUB_DIR/upsert-pr-comment.rc"; printf 'upserted pr=12 comment=created' > "$STUB_DIR/upsert-pr-comment.out"
gm
assert_eq "0|verdict=wait" "$RC|$(printf '%s\n' "$OUT" | head -n 1)" "AC3 merge.queue=native on azure: the gate waits"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c '^reason=queued$')" "AC3 merge.queue=native on azure: the PR is queued in the Talos queue"
assert_eq "1" "$(printf '%s\n%s\n' "$OUT" "$(cat "$ERR")" | grep -c 'no native merge queue')" "AC3 merge.queue=native on azure: one fallback line"
assert_not_contains "$OUT" "merge-queue-unsupported" "AC3 merge.queue=native on azure: no merge-queue-unsupported block"
assert_eq "0|1" "$(jc '^vcs enqueue-pr')|$(jc '^vcs upsert-pr-comment 12 ')" "AC3 no enqueue-pr; the Talos queue marker is written"
OUT="$(bash "$RUN" queue run </dev/null 2>"$ERR")"
assert_not_contains "$(printf '%s\n' "$OUT" | head -n 1)" "verdict=off" "AC3 queue run serves merge.queue=native on azure"

finish
