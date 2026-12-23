#!/usr/bin/env bash
# test-merge-queue-remote-lock-1140.sh -- the remote queue lock (#1140), with the
# dropped-candidate run cancel (#1138) and the stop request inside a candidate wait
# (#1134). Under merge.queue_lock: remote, `queue run` also holds a lock ref on
# origin, refs/talos/queue-lock/<base>, so two machines (two git common dirs) never
# run a pass on one base at once. The ref points at a parentless lock commit naming
# the holder and an expiry; every write is a compare-and-swap push. Tests are named
# by the issue's criteria.
#
# The fixture is tests/test-merge-queue-runner-lock.sh's: a local bare `origin`,
# journaling stubs and TALOS_RETRY_SLEEP_SCALE=0. A second clone of origin plays the
# other machine. No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
MARK='<!-- talos:queue -->'

# ── fixtures (as tests/test-merge-queue-timeout-946.sh) ──────────────────────
ORIGIN="$SANDBOX/origin.git"
SEED="$SANDBOX/seed"
UPD="$SANDBOX/origin-updates.log"
export Q_ORIGIN="$ORIGIN" Q_SEED="$SEED"
git remote set-url origin "$ORIGIN"

GQ="$SANDBOX/gq"
mkdir -p "$GQ"
cp "$GS"/* "$GQ/"
for s in pipeline-mergebase.sh pipeline-worktree.sh pipeline-status.sh; do
  printf '%s' "$STUB_BODY" > "$GQ/$s"
done

sg() { git -C "$SEED" "$@"; }
origin_reset() {
  rm -rf "${ORIGIN:?}" "${SEED:?}"
  : > "$UPD"
  git init -q --bare "$ORIGIN"
  git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main
  cat > "$ORIGIN/hooks/update" <<TALOS_updhook965Lk3Rw8Tz
#!/bin/sh
printf '%s %s %s\n' "\$1" "\$2" "\$3" >> "$UPD"
TALOS_updhook965Lk3Rw8Tz
  chmod +x "$ORIGIN/hooks/update"
  git init -q "$SEED"
  sg symbolic-ref HEAD refs/heads/main
  sg config user.name talos-test
  sg config user.email test@talos.invalid
  sg config commit.gpgsign false
  printf 'base\n' > "$SEED/base.txt"
  printf '# Changelog\n\n## [Unreleased]\n\n' > "$SEED/CHANGELOG.md"
  sg add -A
  sg commit -q -m base
  sg remote add origin "$ORIGIN"
  sg push -q origin main
}
comments_json() {
  python3 -I -c '
import json, sys
out = []
for a in sys.argv[1:]:
    login, body = a.split("|", 1)
    out.append({"author": {"login": login}, "body": body.replace("\\n", "\n")})
print(json.dumps({"comments": out}))' "$@"
}
qbody() { printf '**Merge queue:**\\n\\nqueue: base=%s head=%s eligible=%s\\n\\n%s' "$1" "$2" "$3" "$MARK"; }
Q_LIST=""
Q_SEQ=0
q_pr() {  # <pr> <issue> <file> <line>: one queued PR on feat/issue-<issue>-q
  local _pr="$1" _n="$2" _br="feat/issue-$2-q" _h
  sg checkout -q -B "$_br" main
  printf '%s\n' "$4" >> "$SEED/$3"
  sg add -A
  sg commit -q -m "pr$_pr: $3"
  sg push -q -f origin "$_br"
  _h="$(sg rev-parse HEAD)"
  sg checkout -q main
  Q_SEQ=$((Q_SEQ + 1))
  printf '%s' "$_h" > "$STUB_DIR/pr-head.$_pr"
  comments_json "owner|$(qbody main "$_h" "$(printf '2026-11-01T00:00:%02dZ' "$Q_SEQ")")" > "$STUB_DIR/read-comments.$_pr"
  printf '{"number": %s, "headRefName": "%s", "baseRefName": "main", "labels": [], "state": "open"}' "$_pr" "$_br" > "$STUB_DIR/view-pr.$_pr"
  Q_LIST="$Q_LIST${Q_LIST:+,}{\"number\":$_pr,\"baseRefName\":\"main\",\"headRefName\":\"$_br\",\"isCrossRepository\":false}"
  export LIST_PRS="[$Q_LIST]"
}
q_cfg() {  # <merge.queue or -> [extra merge members]
  local _q=""
  [ "$1" = "-" ] || _q="\"queue\": \"$1\", "
  printf '{"vcs": {"provider": "github"}, "base_branch": "main", "merge": {%s"queue_batch": 3, "method": "squash"%s}}' \
    "$_q" "${2:-}" > "$SANDBOX/talos.pipeline.json"
}
q_reset() {
  reset_stubs
  LEASE_RESET
  Q_LIST=""; Q_SEQ=0
  export LIST_PRS="[]" LIST_ISSUES="[]"
  printf 'owner' > "$STUB_DIR/current-user"
  printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
  q_cfg talos
  origin_reset
}
q_three() { q_pr 11 41 a11.txt x11; q_pr 12 42 a12.txt x12; q_pr 13 43 a13.txt x13; }
qr() { OUT="$(bash "$GQ/talos.sh" queue run </dev/null 2>"$ERR")"; RC=$?; }
jc() { journal | grep -c -E "$1"; }
queue_left() { git -C "$ORIGIN" for-each-ref --format='%(refname:short)' refs/heads/talos/queue/ | grep -c .; }
line1() { printf '%s\n' "$OUT" | sed -n 1p; }
has_line() { grep -qx -- "$1" <<< "$OUT"; }
assert_line() { if has_line "$2"; then pass "$1"; else fail "$1" "no line '$2' in: $(printf '%s' "$OUT" | tr '\n' '|')"; fi; }


QREF="refs/talos/queue-lock/main"
lock_sha() { git -C "$ORIGIN" rev-parse -q --verify "$QREF" 2>/dev/null || true; }
lock_msg() { git -C "$ORIGIN" cat-file commit "$QREF" 2>/dev/null; }
plant_lock() {  # <holder> <expires epoch>: another machine's lock on origin
  local _t _c
  _t="$(sg mktree < /dev/null)"
  _c="$(printf 'talos queue lock\n\nholder=%s\npid=1\nexpires=%s\n' "$1" "$2" | sg commit-tree "$_t")"
  sg push -q -f origin "$_c:$QREF"
}
cands() { grep -c '^candidate=' <<< "$OUT"; }
merged_prs() { journal | sed -n 's/^vcs merge-pr \([0-9]*\) .*/\1/p' | tr '\n' ' ' | sed 's/ $//'; }
rl_cfg() { q_cfg talos ", \"queue_lock\": \"remote\"${1:+, $1}"; }
NOW="$(date +%s)"

# ── AC1: another machine holds a live lock -> queue-busy, nothing cut ────────
q_reset; q_three; rl_cfg
plant_lock other@host "$((NOW + 500))"
: > "$UPD"
qr
assert_eq "verdict=wait" "$(line1)" "AC1 a live remote lock: verdict=wait"
assert_line "AC1 reason=queue-busy" "reason=queue-busy"
assert_line "AC1 the holder is named" "holder=other@host"
assert_eq "1" "$(grep -c '^retry_after_s=' <<< "$OUT")" "AC1 retry_after_s is given"
assert_eq "0|0|0" "$(cands)|$(jc '^vcs ref-checks-required')|$(jc '^vcs merge-pr')" "AC1 no candidate, no check call, no merge"
assert_eq "0" "$(grep -c . "$UPD")" "AC1 nothing pushed or deleted on origin (the lock untouched)"
assert_contains "$(lock_msg)" "holder=other@host" "AC1 the lock is still the other machine's"

# After ls-remote identifies a live lease, a failed fetch or object read is
# not permission to take it. Exercise the real push against the bare remote.
export REAL_GIT="$(command -v git)"
mkdir -p "$SANDBOX/fault"
cat > "$SANDBOX/fault/git" <<'GIT_FAULT'
#!/bin/sh
case "$FAIL_READ:$*" in
  fetch:fetch*refs/talos/queue-lock/*|"object:cat-file commit $LOCKED") exit 1 ;;
  once:fetch*refs/talos/queue-lock/*) [ -e "$FAIL_ONCE" ] || { : > "$FAIL_ONCE"; exit 1; } ;;
esac
exec "$REAL_GIT" "$@"
GIT_FAULT
chmod +x "$SANDBOX/fault/git"
export LOCKED="$(lock_sha)"
for fault in fetch object; do
  PATH="$SANDBOX/fault:$PATH" FAIL_READ="$fault" qr
  assert_line "unreadable lease ($fault): wait without reclaim" "reason=queue-state-unverified"
  assert_eq "$LOCKED|0|0" "$(lock_sha)|$(cands)|$(grep -c . "$UPD")" "unreadable lease ($fault): no remote writes"
done
for expiry in bogus $'1\nexpires=9999999999'; do
  plant_lock other@host "$expiry"
  before="$(lock_sha)"
  qr
  assert_eq "verdict=wait|$before" "$(line1)|$(lock_sha)" "malformed or ambiguous expiry cannot authorize reclaim"
done

# ── AC2: an expired lock is reclaimed, the pass merges and releases it ───────
q_reset; q_three; rl_cfg
plant_lock other@host "$((NOW - 5))"
qr
assert_eq "verdict=merged" "$(line1)" "AC2 an expired remote lock is reclaimed: verdict=merged"
assert_line "AC2 the reclaim is reported" "note reason=queue-lock-reclaimed from=other@host"
assert_eq "3" "$(jc '^vcs merge-pr ')" "AC2 the pass merges the 3 PRs"
assert_eq "" "$(lock_sha)" "AC2 the lock ref is released at the end"

# ── AC3: released on every exit: merged, empty, wait (timeout), red/ejected ──
q_reset; q_three; rl_cfg
qr
assert_eq "verdict=merged|" "$(line1)|$(lock_sha)" "AC3 merged: lock released"
q_reset; rl_cfg
qr
assert_eq "verdict=empty|" "$(line1)|$(lock_sha)" "AC3 empty queue: lock released"
q_reset; q_three; rl_cfg; printf 2 > "$STUB_DIR/ref-checks-required.rc"
qr
assert_eq "verdict=wait|" "$(line1)|$(lock_sha)" "AC3 a timed-out candidate: lock released"

# ── AC4: a pass that loses its lease mid-poll merges nothing ─────────────────
q_reset; q_three; rl_cfg
printf '%s\n' 'if [ "$(grep -c "^vcs ref-checks-required " "$d/journal")" -le 1 ]; then t="$(git -C "$Q_SEED" mktree </dev/null)"; c="$(printf "talos queue lock\n\nholder=thief\nexpires=9999999999\n" | git -C "$Q_SEED" commit-tree "$t")"; git -C "$Q_SEED" push -q -f origin "$c:refs/talos/queue-lock/main"; exit 2; fi' \
  > "$STUB_DIR/hook.ref-checks-required"
qr
assert_eq "verdict=wait" "$(line1)" "AC4 a lost lease: verdict=wait"
assert_line "AC4 reason=queue-lock-lost" "reason=queue-lock-lost"
assert_eq "0" "$(jc '^vcs merge-pr ')" "AC4 nothing merged after the lease was lost"
assert_contains "$(lock_msg)" "holder=thief" "AC4 the other machine's lock is left alone (not deleted)"
assert_eq "0" "$(queue_left)" "AC4 the candidate is deleted"

# ── the drain (#1732): a PR queued while a pass waits is merged by the same run ────
# The lock ref is released between the passes and taken again: origin's update
# hook records one create and one delete per acquisition.
one_cfg() { rl_cfg '"queue_batch": 1'"${1:+, $1}"; }
lock_writes() { awk -v r="$QREF" '$1 == r { z = "0000000000000000000000000000000000000000"; printf "%s", ($2 == z ? "C" : ($3 == z ? "D" : "")) }' "$UPD"; }
late_pr() {  # [extra merge members]: PR 12 shows up in the queue once PR 11's candidate is checked
  q_reset; q_pr 11 41 a11.txt x11
  local _first="$LIST_PRS"
  q_pr 12 42 a12.txt x12; one_cfg "${1:-}"
  printf '%s\n' ': > "$d/late"' > "$STUB_DIR/hook.ref-checks-required"
  printf '[ -f "$d/late" ] || LIST_PRS=%q\n' "$_first" > "$STUB_DIR/hook.list-prs"
}
late_pr; : > "$UPD"
qr
assert_eq "11 12" "$(merged_prs)" "AC1 drain: the PR queued during the pass is merged by the same run"
assert_eq "CDCD|" "$(lock_writes)|$(lock_sha)" "AC1 drain: the lock ref is released and taken again between the passes"
q_reset; q_three; q_cfg talos ', "queue_batch": 1'
qr
assert_eq "11 12 13" "$(merged_prs)" "AC1 drain: control: the local lock drains all three"

# Another machine takes the lock right after the first pass released it.
steal() {  # <other lock's lifetime, s> [<stop file written at the same moment>]
  rm -f "$SANDBOX/stolen"
  cat > "$ORIGIN/hooks/post-receive" <<TALOS_posthook1732Vq7Nd2Kx
#!/bin/sh
while read -r old new ref; do
  [ "\$ref|\$new" = "$QREF|0000000000000000000000000000000000000000" ] || continue
  [ ! -e "$SANDBOX/stolen" ] || continue
  : > "$SANDBOX/stolen"
  [ -z "${2:-}" ] || echo 9000000000000000000 > "${2:-}"
  t="\$(git mktree </dev/null)"
  c="\$(printf 'talos queue lock\n\nholder=other@host\npid=1\nexpires=%s\n' "\$((\$(date +%s) + $1))" \\
    | GIT_AUTHOR_NAME=o GIT_AUTHOR_EMAIL=o@invalid GIT_COMMITTER_NAME=o GIT_COMMITTER_EMAIL=o@invalid git commit-tree "\$t")"
  git update-ref "$QREF" "\$c"
done
TALOS_posthook1732Vq7Nd2Kx
  chmod +x "$ORIGIN/hooks/post-receive"
}
late_pr '"queue_timeout_s": 60'; steal 500
qr
assert_eq "verdict=merged verdict=wait " "$(grep '^verdict=' <<< "$OUT" | tr '\n' ' ')" "AC2 drain: the first pass's answer, then wait"
assert_line "AC2 drain: reason=queue-busy at the limit" "reason=queue-busy"
assert_eq "1|11|1" "$(cands)|$(merged_prs)|$(grep -c '^holder=other@host$' <<< "$OUT")" "AC2 drain: nothing cut or merged under the other lock"
assert_contains "$(lock_msg)" "holder=other@host" "AC2 drain: the other machine's lock is left alone"
late_pr; steal 2
TALOS_RETRY_SLEEP_SCALE=1 qr
assert_eq "11 12" "$(merged_prs)" "AC2 drain: once the other lock ends, inside the limit, the queued PR merges"

# A lock read that fails during the wait is busy: never free, never the end.
export FAIL_ONCE="$SANDBOX/fail-once"
late_pr; steal 0
PATH="$SANDBOX/fault:$PATH" FAIL_READ=once qr
assert_eq "11 12" "$(merged_prs)" "AC2 drain: one failed lock read is retried, and the queued PR merges"
late_pr '"queue_timeout_s": 60'; steal 500
PATH="$SANDBOX/fault:$PATH" FAIL_READ=fetch qr
assert_line "AC2 drain: a lock that stays unreadable ends queue-busy at the limit" "reason=queue-busy"
assert_eq "1|11" "$(cands)|$(merged_prs)" "AC2 drain: an unreadable lock is never taken as free"
rm -f "${ORIGIN:?}/hooks/post-receive"

# A later pass that takes the last PR out of the queue still answers empty.
for lock in local remote; do
  late_pr; q_cfg talos ", \"queue_lock\": \"$lock\", \"queue_batch\": 1"
  printf '%s\n' 'sed "s/\"labels\": \[\]/\"labels\": [{\"name\": \"pipeline:blocked\"}]/" "$d/view-pr.12" > "$d/v12" && cp "$d/v12" "$d/view-pr.12"' >> "$STUB_DIR/hook.ref-checks-required"
  qr
  assert_eq "verdict=merged verdict=empty " "$(grep '^verdict=' <<< "$OUT" | tr '\n' ' ')" "AC2 drain: $lock lock: the pass that took the last PR out answers empty"
  assert_line "AC2 drain: $lock lock: and says why it left" "left=12 reason=blocked"
done

# The other holder merged what was left: no second answer, so `run` still reads merged.
late_pr; steal 0
printf 'if [ -e %q ]; then [ ! -e "$d/reread" ] || LIST_PRS="[]"; : > "$d/reread"; fi\n' "$SANDBOX/stolen" >> "$STUB_DIR/hook.list-prs"
qr
assert_eq "verdict=merged 11" "$(grep '^verdict=' <<< "$OUT" | tr '\n' ' ')$(merged_prs)" "AC2 drain: a queue the other holder emptied leaves the last pass's verdict"
late_pr; mkdir -p "$(git rev-parse --git-common-dir)/talos"
STOPF="$(git rev-parse --path-format=absolute --git-common-dir)/talos/run.stop"
steal 500 "$STOPF"
qr
assert_line "AC3 drain: a stop request between the passes: reason=stop-requested" "reason=stop-requested"
assert_eq "1|11" "$(cands)|$(merged_prs)" "AC3 drain: no second candidate"
rm -f "${STOPF:?}"

# ── AC6: a real second machine (another clone) holds the lock meanwhile ──────
q_reset; q_three; rl_cfg
M2="$SANDBOX/machine2"
rm -rf "$M2"; git clone -q "$ORIGIN" "$M2"
cp "$SANDBOX/talos.pipeline.json" "$M2/"
printf '%s\n' 'while [ ! -f "$d/go" ]; do sleep 0.1; done' > "$STUB_DIR/hook.ref-checks-required"
( cd "$M2" && bash "$GQ/talos.sh" queue run </dev/null > "$SANDBOX/m2.out" 2> "$SANDBOX/m2.err" ) & M2PID=$!
for _ in $(seq 1 100); do [ -n "$(lock_sha)" ] && [ "$(jc '^vcs ref-checks-required')" -ge 1 ] && break; sleep 0.1; done
assert_eq "yes" "$([ -n "$(lock_sha)" ] && echo yes)" "AC6 machine 2 holds the remote lock while its candidate waits"
rm -f "$STUB_DIR/hook.ref-checks-required"
qr
assert_eq "verdict=wait" "$(line1)" "AC6 machine 1: verdict=wait while machine 2 holds the lock"
assert_line "AC6 machine 1: reason=queue-busy" "reason=queue-busy"
: > "$STUB_DIR/go"
wait "$M2PID"
assert_eq "verdict=merged" "$(sed -n 1p "$SANDBOX/m2.out")" "AC6 machine 2 merges"
[ "$(sed -n 1p "$SANDBOX/m2.out")" = "verdict=merged" ] || sed 's/^/    m2: /' "$SANDBOX/m2.out" | head -12
assert_eq "" "$(lock_sha)" "AC6 machine 2 releases the lock"
rm -f "$STUB_DIR/go"

# ── AC7: merge.queue_lock local (the default) never touches the lock ref ─────
q_reset; q_three
qr
assert_eq "verdict=merged|" "$(line1)|$(git -C "$ORIGIN" for-each-ref refs/talos/ | grep -c . | sed 's/^0$//')" "AC7 local: merged, no ref under refs/talos/ on origin"
q_reset; q_three; q_cfg talos ', "queue_lock": "elsewhere"'
qr
assert_eq "stop reason=config-unreadable" "$(line1)" "AC7 an unknown merge.queue_lock is refused"
q_reset; q_three; q_cfg talos ', "queue_lock": "remote", "queue_lock_ttl_s": 5'
qr
assert_eq "stop reason=config-unreadable" "$(line1)" "AC7 merge.queue_lock_ttl_s under 60 is refused"

# ── #1138: a dropped candidate's runs are cancelled by sha ───────────────────
q_reset; q_three
printf '%s\n' 'if [ "$(grep -c "^vcs ref-checks-required " "$d/journal")" -le 1 ]; then git -C "$Q_SEED" commit -q --allow-empty -m moved && git -C "$Q_SEED" push -q origin main; exit 2; fi' \
  > "$STUB_DIR/hook.ref-checks-required"
qr
first="$(sed -n 's/^candidate=[^ ]* sha=\([0-9a-f]*\).*/\1/p' <<< "$OUT" | sed -n 1p)"
assert_eq "verdict=merged" "$(line1)" "1138 the base moved: re-cut and merged"
assert_eq "1" "$(jc "^vcs cancel-ref-runs $first\$")" "1138 the stale candidate's runs are cancelled by its sha"
q_reset; q_three; printf 1 > "$STUB_DIR/cancel-ref-runs.rc"
printf '%s\n' 'if [ "$(grep -c "^vcs ref-checks-required " "$d/journal")" -le 1 ]; then git -C "$Q_SEED" commit -q --allow-empty -m moved && git -C "$Q_SEED" push -q origin main; exit 2; fi' \
  > "$STUB_DIR/hook.ref-checks-required"
qr
assert_eq "verdict=merged" "$(line1)" "1138 a failed cancel never stops the pass"
assert_eq "1" "$(grep -c '^warn reason=candidate-run-cancel-failed sha=[0-9a-f]\{40\}$' <<< "$OUT")" "1138 a failed cancel is one warn naming the sha"
grep -q '^warn reason=candidate-run-cancel-failed' <<< "$OUT" || printf '%s\n' "$OUT" | grep -i 'warn\|cancel' | sed 's/^/    out: /' | head

# ── #1134: a stop request inside the candidate wait ends the pass, no merge ──
q_reset; q_three
printf '%s\n' 'echo 9000000000000000000 > "$(git rev-parse --git-common-dir)/talos/run.stop"; exit 2' > "$STUB_DIR/hook.ref-checks-required"
mkdir -p "$(git rev-parse --git-common-dir)/talos"
qr
assert_eq "verdict=wait" "$(line1)" "1134 a stop request during the wait: verdict=wait"
assert_line "1134 reason=stop-requested" "reason=stop-requested"
assert_eq "0|0" "$(jc '^vcs merge-pr ')|$(queue_left)" "1134 nothing merged, the candidate deleted"
assert_eq "yes" "$([ -e "$(git rev-parse --git-common-dir)/talos/run.stop" ] && echo yes)" "1134 the request is left for the run to end on"
rm -f "$(git rev-parse --git-common-dir)/talos/run.stop"

finish
