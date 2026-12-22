#!/usr/bin/env bash
# test-queue-union-sync-every-member.sh -- merge queue (#1042): every member of a
# candidate that no longer merges into the base once the members before it have
# merged is synced before its merge-pr. Fixture as tests/test-queue-sync-then-batch.sh.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
export TALOS_RETRY_SLEEP_SCALE=0
export Q_ORIGIN="$SANDBOX/origin.git" Q_SEED="$SANDBOX/seed"
git remote set-url origin "$Q_ORIGIN"
GQ="$SANDBOX/gq"; mkdir -p "$GQ"; cp "$GS"/* "$GQ/"
for s in pipeline-worktree.sh pipeline-status.sh; do printf '%s' "$STUB_BODY" > "$GQ/$s"; done
cp "$TALOS_ROOT/scripts/pipeline-mergebase.sh" "$GQ/mergebase-real.sh"
cat > "$GQ/pipeline-mergebase.sh" <<'TALOS_mbshimR4kW8pZt2'
printf 'mergebase %s\n' "$*" >> "${STUB_DIR:?}/journal"
[ ! -f "$STUB_DIR/mergebase.fail.$1" ] || exit 1
exec bash "$(dirname "$0")/mergebase-real.sh" "$@"
TALOS_mbshimR4kW8pZt2
sg() { git -C "$Q_SEED" -c user.name=t -c user.email=t@t.invalid -c commit.gpgsign=false "$@"; }
entry() {  # <line>: a CHANGELOG line at the top of Unreleased, committed
  awk -v l="$1" '{ print } /^## / { print l }' "$Q_SEED/CHANGELOG.md" > "$Q_SEED/cl" && mv "$Q_SEED/cl" "$Q_SEED/CHANGELOG.md"
  sg commit -qam "$1"
}
main_entry() { sg checkout -q main; entry '- main entry'; sg push -q origin main; }
q_pr() {  # <pr> <CHANGELOG|file>: one queued PR, eligible in call order
  local br="feat/issue-$(($1 + 30))-q" h
  sg checkout -q -B "$br" main
  if [ "$2" = CHANGELOG ]; then entry "- pr$1 entry"; else echo x > "$Q_SEED/$2"; sg add -A; sg commit -qm "$2"; fi
  sg push -q origin "$br"; h="$(sg rev-parse HEAD)"; sg checkout -q main
  printf '%s' "$br" > "$STUB_DIR/branch.$1"; printf '%s' "$h" > "$STUB_DIR/pr-head.$1"
  printf '{"comments":[{"author":{"login":"owner"},"body":"**Merge queue:**\\n\\nqueue: base=main head=%s eligible=2026-11-01T00:00:%sZ\\n\\n<!-- talos:queue -->"}]}' "$h" "$1" > "$STUB_DIR/read-comments.$1"
  printf '{"number": %s, "headRefName": "%s", "baseRefName": "main", "labels": [], "state": "open"}' "$1" "$br" > "$STUB_DIR/view-pr.$1"
  LIST="$LIST${LIST:+,}{\"number\":$1,\"baseRefName\":\"main\",\"headRefName\":\"$br\",\"isCrossRepository\":false}"
  export LIST_PRS="[$LIST]"
}
q_reset() {
  reset_stubs; LEASE_RESET; LIST=""; export LIST_PRS="[]" LIST_ISSUES="[]"
  printf 'owner' > "$STUB_DIR/current-user"; printf 'open\n' > "$STUB_DIR/base-protection.out"
  printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
  printf '.github/workflows/*\n' > "$STUB_DIR/forbidden-files-patterns.out"
  printf '%s' 'printf "%s" "$(git --git-dir="$Q_ORIGIN" rev-parse "refs/heads/$(cat "$d/branch.$2")")" > "$d/pr-head.$2"' > "$STUB_DIR/hook.pr-head"
  printf '%s' 'if [ "$1" = merge-pr ]; then
    { g() { git -C "$Q_SEED" -c user.name=t -c user.email=t@t.invalid -c commit.gpgsign=false "$@"; }
      g fetch -q origin && g checkout -q main && g reset -q --hard origin/main && g merge -q --squash "$4" \
        && g commit -qm "squash #$2" && g push -q origin main; } >/dev/null 2>&1 || { g reset -q --hard; exit 1; }
  fi' > "$STUB_DIR/hook.merge-pr"
  printf '{"vcs": {"provider": "github"}, "base_branch": "main", "merge": {"queue": "talos", "queue_batch": 3, "method": "squash"}}' > "$SANDBOX/talos.pipeline.json"
  rm -rf "${Q_ORIGIN:?}" "${Q_SEED:?}"
  git init -q --bare "$Q_ORIGIN"; git -C "$Q_ORIGIN" symbolic-ref HEAD refs/heads/main
  git init -q "$Q_SEED"; sg symbolic-ref HEAD refs/heads/main
  sg config user.name t; sg config user.email t@t.invalid; sg config commit.gpgsign false
  printf '# Changelog\n\n## [Unreleased]\n- old entry\n' > "$Q_SEED/CHANGELOG.md"
  sg add -A; sg commit -qm base; sg remote add origin "$Q_ORIGIN"; sg push -q origin main
}
# run; the verdict line and the syncs and merges in the order they happened
qr() {
  OUT="$(bash "$GQ/talos.sh" queue run </dev/null 2>"$ERR")"
  GOT="$(printf '%s\n' "$OUT" | sed -n 1p): $(journal | sed -n -e 's/^mergebase \([0-9]*\)$/sync\1/p' -e 's/^vcs merge-pr \([0-9]*\) .*/merge\1/p' | tr '\n' ' ')"
}
BOTH='verdict=merged: sync11 merge11 sync12 merge12 '

q_reset; q_pr 11 CHANGELOG; q_pr 12 CHANGELOG; main_entry; qr
assert_eq "$BOTH" "$GOT" "AC1 two union-applied members: each is synced before its merge"
# PR 11 predates a base entry, PR 12 does not. Keeping the tested union order
# means PR 12 now applies plainly to the landed tree, as it did to the cut.
q_reset; q_pr 11 CHANGELOG; main_entry; q_pr 12 CHANGELOG; qr
assert_eq 'verdict=merged: sync11 merge11 merge12 ' "$GOT" "AC1 no extra sync when a tested union preserves the clean application of PR 12"
q_reset; q_pr 11 a.txt; q_pr 12 CHANGELOG; main_entry; qr
assert_eq 'verdict=merged: merge11 sync12 merge12 ' "$GOT" "AC2 first applies plainly: only the second is synced"
q_reset; q_pr 11 CHANGELOG; q_pr 12 CHANGELOG; main_entry; q_pr 13 c.txt
: > "$STUB_DIR/mergebase.fail.12"; qr
assert_eq 'verdict=wait: sync11 merge11 sync12 ' "$GOT" "AC3 a failed sync: wait, the members after it are not merged"
assert_eq "reason=sync-failed pr=12" "$(printf '%s\n' "$OUT" | grep -E '^(reason|pr)=' | sort -r | tr '\n' ' ' | sed 's/ $//')" "AC3 reason and pr"

finish
