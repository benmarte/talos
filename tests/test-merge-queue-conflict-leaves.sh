#!/usr/bin/env bash
# test-merge-queue-conflict-leaves.sh -- a queued PR that no longer applies to the
# base leaves the queue in the same pass, so the PRs behind it still merge, and
# comes back through `gate merge` once fixed, at the back of the queue. Tests are
# named by the spec's criterion id.
#
# The fixture is tests/test-merge-queue-status.sh's: tests/talos-run-sections.sh
# sourced with TALOS_RUN_PART=930 TALOS_RUN_EMBED=1, a local bare `origin` and a
# vcs stub whose upsert-pr-comment edits what read-comments answers. No network,
# no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
MARK='<!-- talos:queue -->'
ORIGIN="$SANDBOX/origin.git"
SEED="$SANDBOX/seed"
export Q_ORIGIN="$ORIGIN" Q_SEED="$SEED"
git remote set-url origin "$ORIGIN"
GQ="$SANDBOX/gq"
mkdir -p "$GQ"
cp "$GS"/* "$GQ/"
for s in pipeline-mergebase.sh pipeline-worktree.sh pipeline-status.sh pipeline-draft-check.sh; do
  printf '%s' "$STUB_BODY" > "$GQ/$s"
done
sg() { git -C "$SEED" "$@"; }
git init -q --bare "$ORIGIN"
git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main
git init -q "$SEED"
sg symbolic-ref HEAD refs/heads/main
sg config user.name talos-test; sg config user.email test@talos.invalid; sg config commit.gpgsign false
printf 'base\n' > "$SEED/base.txt"
sg add -A; sg commit -q -m base; sg remote add origin "$ORIGIN"; sg push -q origin main
# q_pr <pr> <issue> <file> [<eligible>]: one queued PR on feat/issue-<issue>-q
Q_LIST=""
q_pr() {
  local _br="feat/issue-$2-q" _h
  sg checkout -q -B "$_br" main
  printf 'pr%s\n' "$1" >> "$SEED/$3"
  sg add -A; sg commit -q -m "pr$1: $3"; sg push -q -f origin "$_br"
  _h="$(sg rev-parse HEAD)"
  sg checkout -q main
  printf '%s' "$_h" > "$STUB_DIR/pr-head.$1"
  python3 -I -c 'import json, sys; print(json.dumps({"comments": [{"author": {"login": "owner"}, "body": sys.argv[1]}]}))' \
    "$(printf '**Merge queue:**\n\nqueue: base=main head=%s eligible=%s\n\n%s' "$_h" "${4:-2026-11-01T00:00:$1Z}" "$MARK")" \
    > "$STUB_DIR/read-comments.$1"
  Q_LIST="$Q_LIST${Q_LIST:+,}{\"number\":$1,\"baseRefName\":\"main\",\"headRefName\":\"$_br\",\"isCrossRepository\":false}"
  export LIST_PRS="[$Q_LIST]"
}
reset_stubs; LEASE_RESET
printf 'owner' > "$STUB_DIR/current-user"
printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
printf 3 > "$STUB_DIR/mergebase.rc"
printf '{"vcs": {"provider": "github"}, "base_branch": "main", "merge": {"queue": "talos", "queue_batch": 1, "queue_retry": 0, "method": "squash"}}' > "$SANDBOX/talos.pipeline.json"
printf 'git -C "$Q_SEED" merge -q --squash "$4" >/dev/null 2>&1; git -C "$Q_SEED" commit -q -m "merged #$2"; git -C "$Q_SEED" push -q origin main\n' > "$STUB_DIR/hook.merge-pr"
# The provider's upsert: one marker comment per PR, edited in place; a created one
# is counted in created.<pr>.
cat > "$STUB_DIR/hook.upsert-pr-comment" <<'TALOS_upsrtLv7Qm3Xr9Kd2'
python3 -I -c '
import json, os, sys
d, pr, mark = sys.argv[1], sys.argv[2], "<!-- talos:queue -->"
body, path = sys.stdin.read().rstrip("\n") + "\n\n" + mark, os.path.join(d, "read-comments." + sys.argv[2])
cs = json.load(open(path))["comments"] if os.path.exists(path) else []
mine = [c for c in cs if c["body"].rstrip().endswith(mark)]
if mine:
    mine[-1]["body"] = body
else:
    cs.append({"author": {"login": "owner"}, "body": body})
    open(os.path.join(d, "created." + pr), "a").write("x\n")
json.dump({"comments": cs}, open(path, "w"))
print("upserted pr=%s comment=%s" % (pr, "updated" if mine else "created"))' "$d" "$2"
exit 0
TALOS_upsrtLv7Qm3Xr9Kd2
tq() { bash "$GQ/talos.sh" queue "$1" </dev/null 2>"$ERR"; }

# ── AC1: batch 1, queue [11, 12], 11 conflicts with the base ─────────────────
q_pr 11 41 base.txt
printf 'main moved\n' >> "$SEED/base.txt"; sg commit -q -am main; sg push -q origin main
q_pr 12 42 a12.txt
OUT="$(tq run)"
assert_contains "$OUT" "conflict=11 action=developer" "AC1 one pass prints conflict=11"
assert_eq "verdict=merged|1|0" "$(sed -n 1p <<< "$OUT")|$(journal | grep -c '^vcs merge-pr 12 ')|$(journal | grep -c '^vcs merge-pr 11 ')" \
  "AC1 the same pass builds and merges 12, never 11"
assert_not_contains "$(tq list)" "pr=11 " "AC1 queue list no longer holds 11"

# ── AC2: one comment names the conflicting paths; queue status drops it ──────
C11="$(python3 -I -c 'import json, sys; print("\n".join(c["body"] for c in json.load(open(sys.argv[1]))["comments"]))' "$STUB_DIR/read-comments.11")"
assert_eq "1|0" "$(grep -c 'merge conflict.*`base.txt`' <<< "$C11")|$(cat "$STUB_DIR/created.11" 2>/dev/null | grep -c .)" \
  "AC2 the PR's one queue comment says it left for a merge conflict in base.txt"
assert_not_contains "$(tq status)" "pr=11 " "AC2 queue status no longer lists 11"

# ── AC3: fixed, approvals current: gate merge queues it behind 13 ────────────
Q_LIST="${Q_LIST%,\{*}"  # 12 merged: no longer an open PR
q_pr 13 43 a13.txt 2026-11-02T00:00:00Z
sg checkout -q feat/issue-41-q; sg merge -q -X theirs main -m fix >/dev/null 2>&1; sg push -q origin feat/issue-41-q
sg rev-parse HEAD | tr -d '\n' > "$STUB_DIR/pr-head.11"; sg checkout -q main
printf '{"labels":[{"name":"qa:pass"},{"name":"review:approved"},{"name":"security:approved"},{"name":"docs:done"},{"name":"pipeline:review"}]}' > "$STUB_DIR/view-pr.11"
printf '{"labels":[{"name":"pipeline:review"}]}' > "$STUB_DIR/view-issue.41"
printf 'false' > "$STUB_DIR/draft-check"; printf '2' > "$STUB_DIR/pr-ci-runs"
OUT="$(bash "$GQ/talos.sh" gate merge 11 41 </dev/null 2>"$ERR")"
assert_contains "$OUT" "reason=queued" "AC3 gate merge queues the fixed PR again"
assert_eq "13 11" "$(tq list | sed -n 's/^queued pr=\([0-9]*\) .*/\1/p' | tr '\n' ' ' | sed 's/ $//')" \
  "AC3 it is queued behind the PR already queued"

finish
