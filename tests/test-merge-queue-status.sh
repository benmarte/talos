#!/usr/bin/env bash
# test-merge-queue-status.sh -- the queue state a PR shows (#1468): its one
# talos:queue comment (position and state, edited in place) and `talos.sh queue
# status`. Tests are named by the spec's criterion id.
#
# The fixture is tests/test-merge-queue-parallel.sh's: tests/talos-run-sections.sh
# sourced with TALOS_RUN_PART=930 TALOS_RUN_EMBED=1, a local bare `origin` and a
# vcs stub whose upsert-pr-comment edits what read-comments answers. No network,
# no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=930 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

export TALOS_RETRY_SLEEP_SCALE=0
MARK='<!-- talos:queue -->'

# ── fixtures ─────────────────────────────────────────────────────────────────
ORIGIN="$SANDBOX/origin.git"
SEED="$SANDBOX/seed"
export Q_ORIGIN="$ORIGIN" Q_SEED="$SEED"
# origin's configured URL is a GitHub one (the CI link is built from it); git
# itself is sent to the local bare repo.
git remote set-url origin "https://x-token@github.com/acme/widgets.git"
git config "url.$ORIGIN.insteadOf" "https://x-token@github.com/acme/widgets.git"

GQ="$SANDBOX/gq"
mkdir -p "$GQ"
cp "$GS"/* "$GQ/"
for s in pipeline-mergebase.sh pipeline-worktree.sh pipeline-status.sh pipeline-draft-check.sh; do
  printf '%s' "$STUB_BODY" > "$GQ/$s"
done

sg() { git -C "$SEED" "$@"; }
og() { git --git-dir="$ORIGIN" "$@"; }
origin_reset() {
  rm -rf "${ORIGIN:?}" "${SEED:?}"
  git init -q --bare "$ORIGIN"
  og symbolic-ref HEAD refs/heads/main
  og config core.logAllRefUpdates false
  git init -q "$SEED"
  sg symbolic-ref HEAD refs/heads/main
  sg config user.name talos-test
  sg config user.email test@talos.invalid
  sg config commit.gpgsign false
  printf 'base\n' > "$SEED/base.txt"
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
q_pr() {  # <pr> <issue> <file>: one queued PR on feat/issue-<issue>-q
  local _pr="$1" _br="feat/issue-$2-q" _h
  sg checkout -q -B "$_br" main
  printf 'x\n' >> "$SEED/$3"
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
q_cfg() {  # [extra merge members]
  printf '{"vcs": {"provider": "github"}, "base_branch": "main", "merge": {"queue": "talos", "queue_batch": 1, "queue_retry": 0, "method": "squash"%s}}' \
    "${1:-}" > "$SANDBOX/talos.pipeline.json"
}
q_reset() {
  reset_stubs
  LEASE_RESET
  Q_LIST=""; Q_SEQ=0
  export LIST_PRS="[]" LIST_ISSUES="[]"
  printf 'owner' > "$STUB_DIR/current-user"
  printf 'talos:checkout state=kept' > "$STUB_DIR/worktree.out"
  origin_reset
  cat > "$STUB_DIR/hook.merge-pr" <<'TALOS_mergehk1468Tq6LmZ2'
git -C "$Q_SEED" checkout -q main
git -C "$Q_SEED" merge -q --squash "$4" >/dev/null 2>&1
git -C "$Q_SEED" commit -q -m "merged #$2"
git -C "$Q_SEED" push -q origin main
TALOS_mergehk1468Tq6LmZ2
  # The provider's upsert: one marker comment per PR, edited in place. Every
  # body written is kept in history.<pr>, every comment created in created.<pr>.
  cat > "$STUB_DIR/hook.upsert-pr-comment" <<'TALOS_upserthk1468Vb9XcK4'
python3 -I -c '
import json, os, sys
d, pr = sys.argv[1], sys.argv[2]
mark = "<!-- talos:queue -->"
body = sys.stdin.read().rstrip("\n")
# merged-fail.<pr>: the `merged.` write for that PR fails (#1551).
if "State: merged." in body and os.path.exists(os.path.join(d, "merged-fail." + pr)):
    sys.exit(1)
path = os.path.join(d, "read-comments." + pr)
try:
    with open(path) as f:
        cs = json.load(f)["comments"]
except (OSError, ValueError):
    cs = []
mine = [c for c in cs if c["body"].rstrip().endswith(mark)]
if mine:
    mine[-1]["body"] = body + "\n\n" + mark
else:
    cs.append({"author": {"login": "owner"}, "body": body + "\n\n" + mark})
    open(os.path.join(d, "created." + pr), "a").write("x\n")
with open(path, "w") as f:
    json.dump({"comments": cs}, f)
open(os.path.join(d, "history." + pr), "a").write(body + "\n----\n")
print("upserted pr=%s comment=%s" % (pr, "updated" if mine else "created"))
' "$d" "$2"
exit $?
TALOS_upserthk1468Vb9XcK4
}
# The first check read records `queue status` as it is while the candidates run;
# red_file <file>: a candidate whose tree holds <file> is red.
checks_hook() {  # [red file]
  cat > "$STUB_DIR/hook.ref-checks-required" <<'TALOS_checkhk1468Hs3WpQ8'
[ -f "$d/status.mid" ] || bash "$(dirname "$0")/talos.sh" queue status > "$d/status.mid" 2>&1
TALOS_checkhk1468Hs3WpQ8
  [ -z "${1:-}" ] || cat >> "$STUB_DIR/hook.ref-checks-required" <<TALOS_redhk1468Fk7RdM5
if git --git-dir="\$Q_ORIGIN" cat-file -e "\$2:$1" 2>/dev/null; then
  printf 'unit\tfail\t1m\thttps://ci.example/run/77\n'; exit 1
fi
TALOS_redhk1468Fk7RdM5
}
qr() { OUT="$(bash "$GQ/talos.sh" queue run </dev/null 2>"$ERR")"; RC=$?; }
qs() { OUT="$(bash "$GQ/talos.sh" queue status </dev/null 2>"$ERR")"; RC=$?; }
jc() { journal | grep -c -E "$1"; }
comment_of() { python3 -I -c 'import json,sys; print("\n".join(c["body"] for c in json.load(open(sys.argv[1]))["comments"]))' "$STUB_DIR/read-comments.$1"; }
history_of() { cat "$STUB_DIR/history.$1" 2>/dev/null; }
states_of() { history_of "$1" | grep '^State: ' | sed -e 's/`talos\/queue\/main-[0-9]*`/CAND/' -e's/ \[CI\](.*)//' | uniq | tr '\n' '|'; }
count_of() { cat "$STUB_DIR/$1" 2>/dev/null | grep -c .; }

# ── AC1: enqueue posts one comment naming the position ────────────────────────
q_reset; q_cfg ', "auto": true'; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt
comments_json > "$STUB_DIR/read-comments.12"
printf '{"labels":[{"name":"qa:pass"},{"name":"review:approved"},{"name":"security:approved"},{"name":"docs:done"},{"name":"pipeline:review"}]}' > "$STUB_DIR/view-pr.12"
printf '{"labels":[{"name":"pipeline:review"}]}' > "$STUB_DIR/view-issue.42"
printf 'false' > "$STUB_DIR/draft-check"
printf '2' > "$STUB_DIR/pr-ci-runs"
OUT="$(bash "$GQ/talos.sh" gate merge 12 42 </dev/null 2>"$ERR")"; RC=$?
assert_contains "$OUT" "reason=queued" "AC1 the gate queues the PR"
assert_eq "1" "$(count_of created.12)" "AC1 enqueuing posts one queue-state comment"
assert_contains "$(comment_of 12)" "State: queued, position 2." "AC1 the comment names the PR's position"

# ── AC1: later changes edit that comment ──────────────────────────────────────
q_reset; q_cfg; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; checks_hook
qr
assert_eq "State: building, position 1, in candidate CAND.|State: merged.|" "$(states_of 11)" \
  "AC1 the first PR's comment goes from building to merged"
assert_eq "State: queued, position 2.|State: building, position 1, in candidate CAND.|State: merged.|" \
  "$(states_of 12)" "AC1 the second PR's comment goes from queued to building to merged"
assert_contains "$(history_of 11)" "[CI](https://github.com/acme/widgets/commit/" "AC1 building links the candidate's CI"
assert_not_contains "$(history_of 11)" "x-token" "AC1 the link carries no credential from the remote URL"
assert_eq "0|0" "$(count_of created.11)|$(count_of created.12)" "AC1 no second comment is ever created"
assert_eq "1" "$(comment_of 12 | grep -c '^queue: ')" "AC1 the edited comment keeps one data line"

# ── AC3: queue status while a candidate runs ──────────────────────────────────
q_reset; q_cfg ', "queue_parallel": 2'; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; q_pr 13 43 a13.txt; checks_hook
qr
assert_eq "position=1 pr=11 state=building candidate=CAND-A
position=2 pr=12 state=building candidate=CAND-B
position=3 pr=13 state=queued candidate=-" \
  "$(python3 -I -c '
import re, sys
seen = {}
def name(m):
    return "candidate=CAND-" + seen.setdefault(m.group(1), "ABC"[len(seen)])
print(re.sub(r"candidate=(talos/queue/main-[0-9]+)", name, open(sys.argv[1]).read()), end="")' "$STUB_DIR/status.mid")" \
  "AC3 one line per queued PR: position, PR, state and candidate"

q_reset; q_cfg; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt
qs
assert_eq "0|position=1 pr=11 state=queued candidate=-
position=2 pr=12 state=queued candidate=-" "$RC|$OUT" "AC3 queued PRs, no candidate yet"
assert_eq "0" "$(jc '^vcs upsert-pr-comment ')" "AC3 queue status writes nothing"
printf '1' > "$STUB_DIR/read-comments.11.rc"
qs
assert_eq "0|position=1 pr=12 state=queued candidate=-|skipped pr=11 reason=marker-unreadable" "$RC|$(paste -sd'|' - <<< "$OUT")" \
  "AC3 a PR whose comments cannot be read is left out and named, the rest listed (#1694)"

# ── AC4 (#1514): a failed end-of-pass reload still resets what was built ─────
q_reset; q_cfg ', "queue_parallel": 2'; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; q_pr 13 43 a13.txt
# From the first merge on, PR 13's head cannot be read: the reload fails.
printf 'printf 1 > "$d/pr-head.13.rc"\n' >> "$STUB_DIR/hook.merge-pr"
qr
assert_eq "State: queued, position 1." "$(comment_of 12 | grep '^State: ')" "AC4 the PR of the unmerged candidate goes back to queued"

# ── #1551: a PR merged in the pass is never counted as queued again ─────────
# Its `merged.` write fails (merged-fail.11), then the pass ends before a reload.
assert_merged_skipped() {  # <id> <|-joined State lines> <PRs behind...>
  local _id="$1" _want="$2"; shift 2
  assert_contains "$OUT$(cat "$ERR")" "queue-comment-failed pr=11" "$_id control: PR 11's merged. write failed"
  assert_not_contains "$(history_of 11)" "State: queued" "$_id the merged PR's comment never says queued"
  assert_eq "$_want" "$(for p in "$@"; do comment_of "$p" | grep '^State: '; done | paste -sd'|' -)" \
    "$_id the PRs behind it keep their true positions"
}
q_reset; q_cfg ', "queue_batch": 2'; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; q_pr 13 43 a13.txt
: > "$STUB_DIR/merged-fail.11"
{ printf '[ ! -f "$d/merge-pr.$2.rc" ] || return 0\n'; cat "$STUB_DIR/hook.merge-pr"; } > "$SANDBOX/mh" && mv "$SANDBOX/mh" "$STUB_DIR/hook.merge-pr"
printf 1 > "$STUB_DIR/merge-pr.12.rc"
qr
assert_contains "$OUT" "reason=merge-failed" "AC1 control: PR 12's merge-pr fails after PR 11 merged"
assert_merged_skipped AC1 'State: queued, position 1.|State: queued, position 2.' 12 13
q_reset; q_cfg ', "queue_parallel": 2'; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; q_pr 13 43 a13.txt
: > "$STUB_DIR/merged-fail.11"
printf 'printf 1 > "$d/pr-head.13.rc"\n' >> "$STUB_DIR/hook.merge-pr"
qr
assert_contains "$OUT" "verdict=merged" "AC2 control: PR 11 merged and the pass ended on the failed reload"
assert_merged_skipped AC2 'State: queued, position 1.' 12

# ── AC5 (#1514): origin's URL reaches the CI-link builder on stdin ───────────
REAL_PY="$(command -v python3)"
mkdir -p "$SANDBOX/pyshim"
printf '#!/usr/bin/env bash\ncase "$*" in *ssh.dev.azure.com*) printf "%%s\\n" "$@" >> "%s" ;; esac\nexec "%s" "$@"\n' \
  "$SANDBOX/pyshim.argv" "$REAL_PY" > "$SANDBOX/pyshim/python3"
chmod +x "$SANDBOX/pyshim/python3"
q_reset; q_cfg; q_pr 11 41 a11.txt
PATH="$SANDBOX/pyshim:$PATH" qr
assert_contains "$(cat "$SANDBOX/pyshim.argv" 2>/dev/null)" "ssh.dev.azure.com" "AC5 control: the shim logged the link builder's call"
assert_not_contains "$(cat "$SANDBOX/pyshim.argv" 2>/dev/null)" "x-token" "AC5 no argument of the link builder holds the remote URL's token"
assert_contains "$(history_of 11)" "[CI](https://github.com/acme/widgets/commit/" "AC5 the building comment still links its commit's CI"

# ── AC2: an ejected PR's comment says ejected and why ─────────────────────────
q_reset; q_cfg; q_pr 11 41 a11.txt; q_pr 12 42 a12.txt; checks_hook a11.txt
qr
assert_contains "$(comment_of 11)" "State: ejected. Reason:" "AC2 the comment says ejected"
assert_contains "$(comment_of 11)" "Failing check: unit (fail)" "AC2 the comment gives the reason"
assert_eq "0" "$(count_of created.11)" "AC2 the ejection edits the one comment"

# A pass that ends with its candidate unmerged leaves no PR saying building.
q_reset; q_cfg ', "queue_timeout_s": 30'; q_pr 11 41 a11.txt
printf '2' > "$STUB_DIR/ref-checks-required.rc"
qr
assert_contains "$OUT" "reason=candidate-timeout" "AC1 the pass times out"
assert_contains "$(comment_of 11)" "State: queued, position 1." "AC1 a dropped candidate's PR is queued again"

# ── a failed merge-pr / ready-pr right after a union sync (#1513) ─────────────
# PR 11 changes only CHANGELOG.md, which main changed too: it applies to the
# candidate by a union merge and is synced (the real pipeline-mergebase.sh) at
# step 9; then the <verb> for it fails. PRs 12 and 13 are queued behind it.
cp "$TALOS_ROOT/scripts/pipeline-mergebase.sh" "$GQ/mergebase-real.sh"
printf '%s\n' 'printf "mergebase %s\n" "$*" >> "$STUB_DIR/journal"' \
  'exec bash "$(dirname "$0")/mergebase-real.sh" "$@"' > "$GQ/pipeline-mergebase.sh"
synced_then_fail() {  # <verb> [extra merge members]
  q_reset; q_cfg "${2:-}"
  [ -z "${2:-}" ] || printf 'candidate' > "$STUB_DIR/draft-check"
  printf 'open\n' > "$STUB_DIR/base-protection.out"
  printf '.github/workflows/*\n' > "$STUB_DIR/forbidden-files-patterns.out"
  printf '%s' 'printf "%s" "$(git --git-dir="$Q_ORIGIN" rev-parse "refs/heads/feat/issue-$(($2 + 30))-q")" > "$d/pr-head.$2"' > "$STUB_DIR/hook.pr-head"
  { printf '[ ! -f "$d/merge-pr.$2.rc" ] || return 0\n'; cat "$STUB_DIR/hook.merge-pr"; } > "$SANDBOX/mh" && mv "$SANDBOX/mh" "$STUB_DIR/hook.merge-pr"
  printf '# Changelog\n' > "$SEED/CHANGELOG.md"; sg add -A; sg commit -qm cl; sg push -q origin main
  q_pr 11 41 CHANGELOG.md; q_pr 12 42 a12.txt; q_pr 13 43 a13.txt
  printf 'main\n' >> "$SEED/CHANGELOG.md"; sg commit -qam main; sg push -q origin main
  printf 1 > "$STUB_DIR/$1.11.rc"
  qr
}
behind() { printf '%s|%s' "$(comment_of 12 | grep '^State: ')" "$(comment_of 13 | grep '^State: ')"; }
BEHIND='State: queued, position 2.|State: queued, position 3.'
synced_then_fail merge-pr
assert_contains "$OUT" "reason=merge-failed" "AC1 the merge-pr after the union sync fails"
assert_eq "1" "$(jc '^mergebase 11$')" "AC1 PR 11 was union-synced before its merge-pr"
assert_contains "$(comment_of 11)" "State: queued, position 1." "AC1 the synced PR's comment is rewritten off building"
assert_eq "$BEHIND" "$(behind)" "AC2 the PRs behind the synced one name their true positions"
synced_then_fail ready-pr ', "queue_ci": "candidate"'
assert_contains "$OUT" "reason=ready-pr-failed" "AC3 the ready-pr after the union sync fails"
assert_eq "1" "$(jc '^mergebase 11$')" "AC3 PR 11 was union-synced before its ready-pr"
assert_contains "$(comment_of 11)" "State: queued, position 1." "AC3 the synced PR's comment is rewritten off building"
assert_eq "$BEHIND" "$(behind)" "AC3 the PRs behind the synced one name their true positions"

finish
