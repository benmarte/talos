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
# q_reg <pr> <issue> <head> [<eligible>]: PR <pr> on feat/issue-<issue>-q queued at <head>
Q_LIST=""
q_reg() {
  printf '%s' "$3" > "$STUB_DIR/pr-head.$1"
  python3 -I -c 'import json, sys; print(json.dumps({"comments": [{"author": {"login": "owner"}, "body": sys.argv[1]}]}))' \
    "$(printf '**Merge queue:**\n\nqueue: base=main head=%s eligible=%s\n\n%s' "$3" "${4:-2026-11-01T00:00:$1Z}" "$MARK")" \
    > "$STUB_DIR/read-comments.$1"
  Q_LIST="$Q_LIST${Q_LIST:+,}{\"number\":$1,\"baseRefName\":\"main\",\"headRefName\":\"feat/issue-$2-q\",\"isCrossRepository\":false}"
  export LIST_PRS="[$Q_LIST]"
}
# q_pr <pr> <issue> <file> [<eligible>]: one queued PR adding a line to <file>
# (queued at $Q_FAKE instead of its head when set)
q_pr() {
  sg checkout -q -B "feat/issue-$2-q" main
  printf 'pr%s\n' "$1" >> "$SEED/$3"
  sg add -A; sg commit -q -m "pr$1: $3"; sg push -q -f origin "feat/issue-$2-q"
  sg checkout -q main
  q_reg "$1" "$2" "${Q_FAKE:-$(sg rev-parse "feat/issue-$2-q")}" "${4:-}"
}
reset_stubs; LEASE_RESET
printf 'owner' > "$STUB_DIR/current-user"
printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
printf 3 > "$STUB_DIR/mergebase.rc"
# q_cfg <method> [<queue_batch>, default 1]
q_cfg() { printf '{"vcs": {"provider": "github"}, "base_branch": "main", "merge": {"queue": "talos", "queue_batch": %s, "queue_retry": 0, "method": "%s"}}' "${2:-1}" "$1" > "$SANDBOX/talos.pipeline.json"; }
q_cfg squash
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
qc() { python3 -I -c 'import json, sys; print("\n".join(c["body"] for c in json.load(open(sys.argv[1]))["comments"]))' "$STUB_DIR/read-comments.$1"; }
# gate_ok <pr> <issue>: gate merge with every approval current, CI green, not a draft
gate_ok() {
  printf '{"labels":[{"name":"qa:pass"},{"name":"review:approved"},{"name":"security:approved"},{"name":"docs:done"},{"name":"pipeline:review"}]}' > "$STUB_DIR/view-pr.$1"
  printf '{"labels":[{"name":"pipeline:review"}]}' > "$STUB_DIR/view-issue.$2"
  OUT="$(bash "$GQ/talos.sh" gate merge "$1" "$2" </dev/null 2>"$ERR")"
}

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
C11="$(qc 11)"
assert_eq "1|0" "$(grep -c 'merge conflict.*`base.txt`' <<< "$C11")|$(cat "$STUB_DIR/created.11" 2>/dev/null | grep -c .)" \
  "AC2 the PR's one queue comment says it left for a merge conflict in base.txt"
assert_not_contains "$(tq status)" "pr=11 " "AC2 queue status no longer lists 11"

# ── AC3: fixed, approvals current: gate merge queues it behind 13 ────────────
Q_LIST="${Q_LIST%,\{*}"  # 12 merged: no longer an open PR
q_pr 13 43 a13.txt 2026-11-02T00:00:00Z
sg checkout -q feat/issue-41-q; sg merge -q -X theirs main -m fix >/dev/null 2>&1; sg push -q origin feat/issue-41-q
sg rev-parse HEAD | tr -d '\n' > "$STUB_DIR/pr-head.11"; sg checkout -q main
printf 'false' > "$STUB_DIR/draft-check"; printf '2' > "$STUB_DIR/pr-ci-runs"
gate_ok 11 41
assert_contains "$OUT" "reason=queued" "AC3 gate merge queues the fixed PR again"
assert_eq "13 11" "$(tq list | sed -n 's/^queued pr=\([0-9]*\) .*/\1/p' | tr '\n' ' ' | sed 's/ $//')" \
  "AC3 it is queued behind the PR already queued"

# ── #1561 AC1: rebase, a cherry-pick conflict but a clean net diff ───────────
q_cfg rebase; Q_LIST=""; rm -f "$STUB_DIR/journal"
sg checkout -q -B feat/issue-51-q main
printf 'pr21\nmain moved\n' > "$SEED/base.txt"; sg commit -q -am "pr21: edit"
printf 'base\nmain moved\n' > "$SEED/base.txt"; printf 'x\n' > "$SEED/a21.txt"; sg add -A; sg commit -q -m "pr21: restore"
sg push -q -f origin feat/issue-51-q; H21="$(sg rev-parse HEAD)"; sg checkout -q main
printf 'main21\nmain moved\n' > "$SEED/base.txt"; sg commit -q -am main21; sg push -q origin main
q_reg 21 51 "$H21"
assert_contains "$(tq run)" "conflict=21 " "AC1 the rebase cut leaves 21 out at queue run"
gate_ok 21 51
assert_eq "1|0|1" "$(grep -c '^reason=queued$' <<< "$OUT")|$(grep -c queue-ejected <<< "$OUT")|$(qc 21 | grep -c "^queue: base=main head=$H21 eligible=")" \
  "AC1 gate merge at the same head queues it again (reason=queued, marker at the head), never queue-ejected"

# ── #1561 AC4: a queued head missing locally keeps its place; 33 still merges ─
q_cfg squash; Q_LIST=""; rm -f "$STUB_DIR/journal"
Q_FAKE=cccccccccccccccccccccccccccccccccccccccc q_pr 32 62 a32.txt; q_pr 33 63 a33.txt
M32="$(qc 32)"; OUT="$(tq run)"
assert_contains "$OUT" "skipped=32 reason=head-missing" "AC4 a missing queued head prints skipped=32 reason=head-missing"
assert_eq "0|0|1|$M32" "$(grep -cE '^(conflict|left)=32' <<< "$OUT")|$(journal | grep -c '^mergebase 32')|$(journal | grep -c '^vcs merge-pr 33 ')|$(qc 32)" \
  "AC4 no conflict= or left= line, no merge base task, marker unchanged, and 33 merges in the same pass"

# ── #1561 AC5, AC6: an apply a pre-commit hook refuses; the gate re-queues it ─
Q_LIST=""; rm -f "$STUB_DIR/journal"; q_pr 34 64 a34.txt
mkdir -p "$SANDBOX/hk"; printf '#!/bin/sh\nexit 1\n' > "$SANDBOX/hk/pre-commit"; chmod +x "$SANDBOX/hk/pre-commit"
git config core.hooksPath "$SANDBOX/hk"; OUT="$(tq run)"; git config --unset core.hooksPath
assert_eq "1|0|0|1|0" "$(grep -cx 'left=34 reason=apply-failed' <<< "$OUT")|$(grep -c '^conflict=34' <<< "$OUT")|$(journal | grep -c '^mergebase 34')|$(qc 34 | grep -c 'apply failed on `main`')|$(qc 34 | grep -c 'merge conflict')" \
  "AC5 left=34 reason=apply-failed, no conflict= line, no merge base task, comment says apply failed, never merge conflict"
gate_ok 34 64
assert_eq "1|0|1" "$(grep -c '^reason=queued$' <<< "$OUT")|$(grep -c queue-ejected <<< "$OUT")|$(qc 34 | grep -c "^queue: base=main head=$(cat "$STUB_DIR/pr-head.34") eligible=")" \
  "AC6 gate merge at the same head queues an apply-failed PR again, never queue-ejected"

# ── #1562 AC1: batch 2, 53 conflicts only with 52; 52's candidate red ────────
q_cfg squash 2; Q_LIST=""; rm -f "$STUB_DIR/journal"
q_pr 52 72 s52.txt; q_pr 53 73 s52.txt
printf '%s\n' 'git -C "$Q_ORIGIN" show "$2:s52.txt" 2>/dev/null | grep -qx pr52 && { printf "unit\tfail\t1m\thttps://ci.example/1\n"; exit 1; }' > "$STUB_DIR/hook.ref-checks-required"
OUT="$(tq run)"
assert_eq "1|0|0|1|1|0|0|0" "$(grep -cx 'skipped=53 reason=batch-conflict' <<< "$OUT")|$(grep -cE '^(conflict|left)=53' <<< "$OUT")|$(journal | grep -c '^mergebase 53')|$(grep -c '^ejected=52 ' <<< "$OUT")|$(journal | grep -c '^vcs merge-pr 53 ')|$(qc 53 | grep -c 'queue: ejected')|$(cat "$STUB_DIR/created.53" 2>/dev/null | grep -c .)|$(git worktree list | grep -c talos-queue)" \
  "AC1 53 skipped for a batch conflict (no conflict=/left= line, no merge base task), 52 ejected, 53 cut alone and merged once, never ejected, no new comment, no queue worktree left"

# ── #1562 AC2: batch 2, 54's candidate green; 55 then conflicts with the base ─
rm -f "$STUB_DIR/hook.ref-checks-required"; Q_LIST=""; rm -f "$STUB_DIR/journal"
q_pr 54 74 s54.txt; q_pr 55 75 s54.txt; H55="$(cat "$STUB_DIR/pr-head.55")"
OUT="$(tq run)"
assert_eq "1|1|1|1|0|1" "$(grep -cx 'skipped=55 reason=batch-conflict' <<< "$OUT")|$(journal | grep -c '^vcs merge-pr 54 ')|$(grep -cx 'conflict=55 action=developer' <<< "$OUT")|$(journal | grep -c '^mergebase 55')|$(journal | grep -c '^vcs merge-pr 55 ')|$(qc 55 | grep -c "^queue: ejected base=main head=$H55")" \
  "AC2 55 skipped while 54 merges, then a later pass leaves it for its conflict with the new base"
assert_contains "$(qc 55)" 'merge conflict in `s54.txt` on `main`' "AC2 55's comment names the shared file on main"

# ── #1562 AC3: batch 2, 57 conflicts with 56 and with main itself ────────────
Q_LIST=""; rm -f "$STUB_DIR/journal"
q_pr 56 76 s56.txt
sg checkout -q -B feat/issue-77-q main
printf 'pr57\n' >> "$SEED/s56.txt"; printf 'pr57\n' >> "$SEED/b57.txt"; sg add -A; sg commit -q -m "pr57"; sg push -q -f origin feat/issue-77-q
H57="$(sg rev-parse HEAD)"; sg checkout -q main; q_reg 57 77 "$H57"
printf 'main57\n' >> "$SEED/b57.txt"; sg add -A; sg commit -q -m main57; sg push -q origin main
OUT="$(tq run)"
assert_eq "1|1|0|1" "$(grep -cx 'conflict=57 action=developer' <<< "$OUT")|$(journal | grep -c '^mergebase 57')|$(grep -c '^skipped=57' <<< "$OUT")|$(qc 57 | grep -c "^queue: ejected base=main head=$H57")" \
  "AC3 57 leaves the queue as a base conflict: conflict=57, one merge base task, no skip"
assert_contains "$(qc 57)" 'merge conflict in `b57.txt` on `main`' "AC3 57's comment names only the path that conflicts on main"
q_cfg squash

# ── #1601 AC1-AC3: a second leave at the same head and base goes to the owner ─
Q_LIST=""; rm -f "$STUB_DIR/journal"; q_pr 36 66 a36.txt; H36="$(cat "$STUB_DIR/pr-head.36")"
q_left() { git config core.hooksPath "$SANDBOX/hk"; tq run >/dev/null; git config --unset core.hooksPath; gate_ok 36 66; }
q_left
assert_eq "1|1" "$(grep -c '^reason=queued$' <<< "$OUT")|$(qc 36 | grep -c "^queue: base=main head=$H36 eligible=[0-9TZ:-]* left=1$")" \
  "AC1 one leave at a head: gate merge queues it again and the marker counts one departure"
rm -f "$STUB_DIR/bodies"; q_left
assert_eq "verdict=block|1|1|0" "$(sed -n 1p <<< "$OUT")|$(grep -c '^reason=queue-left-twice$' <<< "$OUT")|$(journal | grep -c '^vcs label-pr 36 --add pipeline:blocked')|$(qc 36 | grep -c '^queue: base=')" \
  "AC2 a second leave at the same head and base blocks the PR instead of queueing it"
assert_eq "1" "$(grep -A3 '^\[comment-pr 36 ' "$STUB_DIR/bodies" | grep "$H36" | grep '`main`' | grep -c 'apply failed')" \
  "AC2 the owner comment names the head and base and the leave reason"
sg checkout -q feat/issue-66-q; printf 'fix\n' >> "$SEED/a36.txt"; sg commit -q -am fix; sg push -q origin feat/issue-66-q
H36="$(sg rev-parse HEAD)"; printf '%s' "$H36" > "$STUB_DIR/pr-head.36"; sg checkout -q main
gate_ok 36 66
assert_eq "1|1" "$(grep -c '^reason=queued$' <<< "$OUT")|$(qc 36 | grep -c "^queue: base=main head=$H36 eligible=[0-9TZ:-]*$")" \
  "AC3 a new head resets the count: gate merge queues the PR again"

# An old ejected marker (no left=) counts one leave; a second leave by merge conflict blocks
Q_LIST=""; q_pr 37 67 a37.txt; H37="$(cat "$STUB_DIR/pr-head.37")"
python3 -I -c 'import json, sys; print(json.dumps({"comments": [{"author": {"login": "owner"}, "body": sys.argv[1]}]}))' \
  "$(printf 'queue: ejected base=main head=%s\nState: ejected. Reason: merge conflict on `main`.\n\n%s' "$H37" "$MARK")" > "$STUB_DIR/read-comments.37"
gate_ok 37 67
assert_eq "1" "$(qc 37 | grep -c "^queue: base=main head=$H37 eligible=[0-9TZ:-]* left=1$")" "AC1 an old ejected marker without left= counts as one leave"
printf 'main37\n' >> "$SEED/a37.txt"; sg add -A; sg commit -q -m main37; sg push -q origin main
OUT="$(tq run)"; gate_ok 37 67
assert_eq "verdict=block|1|1" "$(sed -n 1p <<< "$OUT")|$(grep -c '^reason=queue-left-twice$' <<< "$OUT")|$(qc 37 | grep -c "^queue: ejected base=main head=$H37 left=2$")" \
  "AC2 a second leave by merge conflict also blocks the PR"

finish
