#!/usr/bin/env bash
# test-spec-changed-fix-round-1230.sh -- a new PM spec on an issue whose open PR
# was built from an older one routes the PR back to the developer (#1230).
# Each assertion label starts with the spec's AC id.
#   AC1, AC15  pipeline-next.py spec-key (and threat-key unchanged)
#   AC2, AC3   `done developer --verdict PR_OPENED` writes the PR's spec stamp
#   AC4-AC10   `next` rewrites a review, QA, merge or draft answer of a stale PR
#   AC11-AC14  `run`: the developer's spec-changed fix round, its backstop, the
#              stamp it leaves, and the red-check re-post's re-stamp
# Stubs only (the fixture shape of test-red-check-747.sh: a journaling verb-level
# vcs stub, a collect stub, an agent stub): no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

cd "$SANDBOX" || exit 1
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
unset TALOS_RUN_PID TALOS_LEASE_PID
ERR="$SANDBOX/stderr"
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
NEXT_PY="$GS/pipeline-next.py"

# The verb-level stub: $STUB_DIR/<verb>.<arg> (or .out/.err/.rc) answers, every
# call is journalled, hook.<verb> is sourced first (it moves the fixture state the
# way the call would), and a --body-file is kept as body.<verb> (the last one) and
# appended to bodies.<verb>.
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ -f "$d/hook.$key" ]; then . "$d/hook.$key"; fi
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
prev=""
for a in "$@"; do
  if [ "$prev" = "--body-file" ] && [ -f "$a" ]; then cat "$a" > "$d/body.$key"; { cat "$a"; printf "\n@@\n"; } >> "$d/bodies.$key"; fi
  prev="$a"
done
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > "$d/notify.stdin"; fi
a1="${2:-}"
if [ -f "$d/$key.$a1.err" ]; then cat "$d/$key.$a1.err" >&2; elif [ -f "$d/$key.err" ]; then cat "$d/$key.err" >&2; fi
if [ -f "$d/$key.$a1.out" ]; then cat "$d/$key.$a1.out"
elif [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"
elif [ -f "$d/$key.out" ]; then cat "$d/$key.out"
elif [ -f "$d/$key" ]; then cat "$d/$key"; fi
rc=0
if [ -f "$d/$key.$a1.rc" ]; then rc="$(cat "$d/$key.$a1.rc")"; elif [ -f "$d/$key.rc" ]; then rc="$(cat "$d/$key.rc")"; fi
exit "$rc"
'
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  printf '%s' "$STUB_BODY" > "$GS/$s"
done
cat > "$GS/pipeline-agent.sh" <<'TALOS_agentstubWq7Ld3Ks9Fy'
#!/usr/bin/env bash
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
cnt="$(grep -c "^agent $role\$" "$d/journal")"
cp "$d/agent.stdin" "$d/prompt.$role.$cnt"
if [ -f "$d/message.$role.$cnt" ]; then cat "$d/message.$role.$cnt"; fi
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; fi
exit 0
TALOS_agentstubWq7Ld3Ks9Fy
cat > "$GS/pipeline-status-file.sh" <<'TALOS_collectstubHv5Tn2Rq8Mz'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf 'status-file collect\n' >> "$d/journal"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
TALOS_collectstubHv5Tn2Rq8Mz
# red-check is the stub's to answer; every other verb is the real script.
cp "$TALOS_ROOT/scripts/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_critstubBp4Xc9Ue2Nw'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf "criteria %s\n" "$*" >> "$d/journal"
if [ "$1" = red-check ]; then
  [ ! -f "$d/red-check.out" ] || cat "$d/red-check.out"
  exit "$(cat "$d/red-check.rc" 2>/dev/null || echo 0)"
fi
exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
TALOS_critstubBp4Xc9Ue2Nw

RUN="$GS/talos.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
NOW=12000
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }

SPEC_OLD='**PM spec:** greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (test)
- [ ] AC2 the README names it (prose: doc wording)

**Tests:** `tests/test-greet.sh`
'
SPEC_NEW='**PM spec:** greeting, the owner moved the lane

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello in the QA lane (test)
- [ ] AC2 the README names it (prose: doc wording)

**Tests:** `tests/test-greet.sh`
'

# key_of <text>: the AC1 recipe, computed here on its own.
key_of() {
  printf '%s' "$1" | python3 -I -c 'import hashlib, sys
print("spec-" + hashlib.sha256(sys.stdin.buffer.read()).hexdigest()[:16])'
}
# key_file <file>: the same, of a file's bytes as they are (no newline stripped).
key_file() { python3 -I -c 'import hashlib, sys
print("spec-" + hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest()[:16])' "$1"; }
# spec_doc <labels JSON> [<spec text>]: a view-issue (and view-issue --spec) answer.
spec_doc() {
  python3 -I -c 'import json, sys
c = [{"body": sys.argv[2]}] if len(sys.argv) > 2 else []
print(json.dumps({"number": 9, "title": "t", "body": "the issue body", "labels": json.loads(sys.argv[1]),
                  "state": "open", "comments": c}))' "$@"
}
# stamp <key> [<login>]: PR 12's comments with one spec stamp.
stamp() {
  python3 -I -c 'import json, sys
body = "**Spec stamp:** PR #12 was built from this spec of issue #9.\n\nspec: key=%s\n\n<!-- talos:spec -->" % sys.argv[1]
print(json.dumps({"comments": [{"author": {"login": sys.argv[2]}, "body": body}]}))' "$1" "${2:-tester}"
}
# The upsert as the provider keeps it: the written body is PR 12's one stamp.
UPSERT_HOOK='python3 -I -c '"'"'import json, sys
body = open(sys.argv[1]).read().rstrip("\n") + "\n\n<!-- talos:spec -->"
json.dump({"comments": [{"author": {"login": "tester"}, "body": body}]}, open(sys.argv[2], "w"))'"'"' "$6" "$d/read-comments.12"
'
# cfg [<extra top-level members>]
cfg() {
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": %s}, "roles": {"validator": true, "qa": true, "reviewer": true}, "pr": {"draft": false}, "comments": {"enabled": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}%s}' \
    "${MAXP:-1}" "${1:-}" > "$PIPELINE_CONFIG"
}
# pr <n> <issue> <stage> [<owner>]
pr() { printf '{"n": %s, "issue": %s, "head": "a4f9", "owner": %s, "stage": "%s"}' "$1" "$2" "${4:-false}" "$3"; }
# state <prs> [<queued>] [<blocked>] [<owners>] [<held>]
state() {
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [%s], "queued": [%s], "held": [%s], "owners": [%s], "inflight": [], "capped": []}' \
    "$1" "${3:-}" "${2:-}" "${5:-}" "${4:-}" > "$STUB_DIR/collect.json"
}
# fresh [<labels>]: issue 9 with SPEC_NEW as its latest spec; PR 12 stamped
# with SPEC_OLD's key, by the account Talos runs as.
fresh() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -rf "${LEASE:?}"* "${SANDBOX:?}/.git/talos-spec-qa."*
  rm -f "${SANDBOX:?}/.git/talos-fix-resume.12"
  MAXP=1 cfg
  printf 'tester\n' > "$STUB_DIR/current-user.out"
  spec_doc "${1:-[]}" "$SPEC_NEW" > "$STUB_DIR/view-issue.9"
  stamp "$(key_of "$SPEC_OLD")" > "$STUB_DIR/read-comments.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  # A spec read that fails, only for `view-issue <n> --spec`, when spec.fail exists.
  printf 'if [ "${3:-}" = --spec ] && [ -f "$d/spec.fail" ]; then exit 1; fi\n' > "$STUB_DIR/hook.view-issue"
}
nx() { rm -rf "${LEASE:?}"*; OUT="$(TALOS_NOW=$NOW bash "$RUN" next "$@" 2>"$ERR")"; RC=$?; }
action() { grep -E '^(action|stop)' <<<"$OUT"; }
check() { assert_eq_ctx "$1" "$(action)" "$2" "$(cat "$ERR")"; }
CHANGED="action=dispatch stage=developer reason=spec-changed pr=12 issue=9"

# ── AC1: spec-key ────────────────────────────────────────────────────────────
D1="$(spec_doc '[]' "$SPEC_OLD")"
K1="$(python3 -I "$NEXT_PY" spec-key <<<"$D1" 2>"$ERR")"
assert_eq_ctx "$(key_of "$SPEC_OLD")" "$K1" "AC1 spec-key is spec- and 16 hex of the sha256 of the latest spec comment" "$(cat "$ERR")"
assert_eq "$K1" "$(python3 -I "$NEXT_PY" spec-key <<<"$D1" 2>/dev/null)" "AC1 the same document gives the same key"
K2="$(python3 -I "$NEXT_PY" spec-key <<<"$(spec_doc '[]' "$SPEC_NEW")" 2>/dev/null)"
assert_eq "$(key_of "$SPEC_NEW")" "$K2" "AC1 a changed spec gets its own key"
assert_eq "yes" "$([ -n "$K2" ] && [ "$K1" != "$K2" ] && echo yes || echo no)" "AC1 a changed spec gives a different key"
assert_eq "$(key_of "the issue body")" "$(python3 -I "$NEXT_PY" spec-key <<<"$(spec_doc '[]')" 2>/dev/null)" \
  "AC1 with no spec comment the key is the issue body's"
TM="$SPEC_OLD
## Threat model
- [ ] AC3 a replay is refused (test)"
assert_eq "$(key_of "$TM")" "$(python3 -I "$NEXT_PY" spec-key <<<"$(spec_doc '[]' "$TM")" 2>/dev/null)" \
  "AC1 a spec that has a ## Threat model line still gets a key"

# ── AC15: threat-key answers as before ───────────────────────────────────────
assert_eq "$(key_of "$SPEC_OLD")" "$(python3 -I "$NEXT_PY" threat-key <<<"$D1" 2>/dev/null)" \
  "AC15 threat-key of a spec without ## Threat model is its spec key, as before"
assert_eq "" "$(python3 -I "$NEXT_PY" threat-key <<<"$(spec_doc '[]' "$TM")" 2>/dev/null)" \
  "AC15 threat-key of a spec with ## Threat model is empty, as before"
assert_eq "$(key_of "the issue body")" "$(python3 -I "$NEXT_PY" threat-key <<<"$(spec_doc '[]')" 2>/dev/null)" \
  "AC15 threat-key with no spec comment is the issue body's key, as before"

# ── AC2, AC3: done developer writes the stamp ────────────────────────────────
SUM="$SANDBOX/summary.txt"
printf 'https://github.com/acme/widget/pull/12\nopened\n' > "$SUM"
dn() { rm -rf "${LEASE:?}"*; OUT="$(bash "$RUN" done developer --issue 9 --pr 12 --verdict PR_OPENED --summary-file "$SUM" 2>"$ERR" </dev/null)"; RC=$?; }

fresh
dn
assert_contains "$(journal)" "vcs upsert-pr-comment 12 --marker spec --body-file" "AC2 done developer PR_OPENED upserts PR 12's spec stamp"
assert_contains "$(cat "$STUB_DIR/body.upsert-pr-comment" 2>/dev/null)" "spec: key=$(key_of "$SPEC_NEW")" \
  "AC2 the stamp carries the AC1 key of issue 9's latest spec"
assert_contains "$(journal)" "vcs view-issue 9 --spec" "AC2 the key comes from view-issue --spec"
assert_contains "$OUT" "next=continue" "AC2 done still ends next=continue"
assert_eq "1" "$(. "$GS/pipeline-contract.sh"; for m in "${TALOS_MARKERS[@]}"; do [ "$m" = talos:spec ] && echo 1; done)" \
  "AC2 talos:spec is a TALOS_MARKERS member"
bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" --dry-run upsert-pr-comment 12 --marker spec --body-file "$SUM" >/dev/null 2>"$ERR.dry" </dev/null
assert_eq_ctx "0" "$?" "AC2 upsert-pr-comment takes --marker spec" "$(cat "$ERR.dry")"
# comments.enabled false is the fresh config: the stamp was written under it.
assert_contains "$(cat "$PIPELINE_CONFIG")" '"enabled": false' "AC2 control: the stamp above was written with comments.enabled false"

fresh
: > "$STUB_DIR/spec.fail"
dn
assert_contains "$OUT" "warn reason=spec-stamp-failed issue=9 pr=12" "AC3 a spec read that fails is warn reason=spec-stamp-failed"
assert_contains "$OUT" "next=continue" "AC3 done still ends next=continue when the spec read fails"
assert_not_contains "$(journal)" "upsert-pr-comment 12 --marker spec" "AC3 no stamp is written without the spec"
fresh
printf 1 > "$STUB_DIR/upsert-pr-comment.rc"
dn
assert_contains "$OUT" "warn reason=spec-stamp-failed issue=9 pr=12" "AC3 an upsert that fails is warn reason=spec-stamp-failed"
assert_contains "$OUT" "next=continue" "AC3 done still ends next=continue when the upsert fails"

# ── AC4: next --issue rewrites a review or QA dispatch of a stale PR ─────────
for ST in qa reviewer security adversarial docs; do
  fresh
  MAXP=1 cfg ', "roles": {"validator": true, "qa": true, "reviewer": true, "security": true, "adversarial": true, "docs": true}'
  state "$(pr 12 9 "$ST")"
  nx --issue 9
  check "$CHANGED" "AC4 next --issue 9 on a $ST dispatch of a stale PR answers the spec-changed round"
done
fresh
state "$(pr 12 9 qa)"
nx --issue 9
assert_contains "$(journal)" "vcs read-comments 12" "AC4 the stamp is read from PR 12's comments"
assert_eq "1" "$(journal | grep -c '^vcs view-issue 9 --spec$')" "AC4 one view-issue --spec read"

# ── AC5: merge, the draft wait and the untargeted PR side ────────────────────
fresh
state "$(pr 12 9 merge)"
nx --issue 9
check "$CHANGED" "AC5 an action=merge of a stale PR is rewritten"
fresh
state "$(pr 12 9 ready)"
nx --issue 9
check "$CHANGED" "AC5 the draft wait of a stale PR is rewritten"
fresh
state "$(pr 12 9 qa)"
nx
check "$CHANGED" "AC5 the untargeted next rewrites the PR side's dispatch"
fresh
state "$(pr 12 9 merge)"
nx
check "$CHANGED" "AC5 the untargeted next rewrites the PR side's merge"
fresh
state "$(pr 12 9 ready)"
nx
check "$CHANGED" "AC5 the untargeted next rewrites the PR side's draft wait"

# ── AC6: pipeline:dev with one open PR ───────────────────────────────────────
fresh '[{"name": "pipeline:dev"}]'
state "$(pr 12 9 qa)"
nx --issue 9
check "$CHANGED" "AC6 a pipeline:dev issue with a stale open PR answers the spec-changed round, not the open-a-PR dispatch"

# ── AC7: a current stamp routes as today ─────────────────────────────────────
for CASE in "qa:action=dispatch stage=qa pr=12 issue=9" "merge:action=merge pr=12 issue=9" \
            "ready:action=wait reason=draft pr=12 issue=9 ref=draft-order"; do
  fresh
  stamp "$(key_of "$SPEC_NEW")" > "$STUB_DIR/read-comments.12"
  state "$(pr 12 9 "${CASE%%:*}")"
  nx --issue 9
  check "${CASE#*:}" "AC7 a current stamp leaves the ${CASE%%:*} answer as it is"
done
fresh '[{"name": "pipeline:dev"}]'
stamp "$(key_of "$SPEC_NEW")" > "$STUB_DIR/read-comments.12"
state "$(pr 12 9 qa)"
nx --issue 9
check "action=dispatch stage=developer issue=9" "AC7 a current stamp leaves the pipeline:dev answer as it is"

# ── AC8: no stamp, or an untrusted one ───────────────────────────────────────
fresh
printf '{"comments": []}' > "$STUB_DIR/read-comments.12"
state "$(pr 12 9 qa)"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "AC8 a PR with no spec stamp routes as today"
fresh
stamp "$(key_of "$SPEC_OLD")" mallory > "$STUB_DIR/read-comments.12"
state "$(pr 12 9 qa)"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "AC8 a stamp by an author outside the trust set routes as today"
fresh
stamp "$(key_of "$SPEC_OLD")" mallory > "$STUB_DIR/read-comments.12"
MAXP=1 cfg ', "markers": {"trusted_authors": ["mallory"]}'
state "$(pr 12 9 qa)"
nx --issue 9
check "$CHANGED" "AC8 control: the same stamp by a trusted_authors login counts"

# ── AC9: waits, ask-owner and the owner-answered round are not rewritten ─────
fresh
state "$(pr 12 9 blocked)" "" '["PR", 12], ["issue", 9]'
nx
check "action=wait reason=blocked issue=9 pr=12 on=both" "AC9 the blocked wait is not rewritten"
fresh
state "$(pr 12 9 qa true)" "" "" '{"n": 9, "status": "unanswered", "question": "which db?"}'
nx
check "action=wait reason=owner issue=9 pr=12" "AC9 the owner wait is not rewritten"
fresh
state "$(pr 12 9 ci)"
nx
check "action=wait reason=ci pr=12 issue=9" "AC9 the ci wait is not rewritten"
fresh
state "$(pr 12 9 qa)" "" "" '{"n": 9, "status": "unanswered", "question": "which db?"}' 9
nx --issue 9
check "action=ask-owner issue=9 question=which db?" "AC9 action=ask-owner is not rewritten"
fresh
state "$(pr 12 9 qa true)" "" "" '{"n": 12, "status": "answered"}'
nx
check "action=dispatch stage=developer pr=12 issue=9" "AC9 the owner-answered developer round is not rewritten"
fresh
state "$(pr 12 9 qa)"
printf 'issue=9 held=%s expires=%s pid=%s\n' "$NOW" "$((NOW + 900))" "$$" > "$LEASE"
OUT="$(TALOS_NOW=$NOW bash "$RUN" next --issue 9 2>"$ERR")"
assert_contains "$(action)" "action=wait reason=lease" "AC9 the lease wait is not rewritten"
rm -rf "${LEASE:?}"*
fresh
MAXP=2 cfg
state "$(pr 12 9 qa)"
printf 'issue=5 held=%s expires=%s pid=%s\nissue=3 held=%s expires=%s pid=%s\n' "$NOW" "$((NOW + 900))" "$$" "$NOW" "$((NOW + 900))" "$$" > "$LEASE"
OUT="$(TALOS_NOW=$NOW bash "$RUN" next 2>"$ERR")"
check "action=wait reason=cap held=3,5" "AC9 the cap wait is not rewritten"
rm -rf "${LEASE:?}"*

# ── AC10: a failed read leaves the answer, and no other PR is read ───────────
fresh
printf 1 > "$STUB_DIR/read-comments.12.rc"
state "$(pr 12 9 qa)"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "AC10 a stamp read that fails leaves the answer unchanged"
assert_contains "$(cat "$ERR")" "spec-stamp-unread pr=12" "AC10 a stamp read that fails warns spec-stamp-unread on stderr"
fresh
: > "$STUB_DIR/spec.fail"
state "$(pr 12 9 qa)"
nx --issue 9
check "action=wait reason=spec-stamp-unread pr=12 issue=9" "AC10 a spec read that fails dispatches no QA"
assert_contains "$(cat "$ERR")" "spec-stamp-unread pr=12" "AC10 a spec read that fails warns spec-stamp-unread on stderr"
fresh
stamp "$(key_of "$SPEC_OLD")" > "$STUB_DIR/read-comments.14"
state "$(pr 12 9 qa), $(pr 14 11 qa)"
nx
check "$CHANGED" "AC10 control: the untargeted next answers PR 12's round"
assert_eq "0" "$(journal | grep -c '^vcs read-comments 14')" "AC10 the comparison reads no other PR's comments"

# ── AC11-AC13: run's spec-changed round ──────────────────────────────────────
# run_fixture: PR 12 at qa, stale; the developer's round pushes a new head and
# ends PR_OPENED, and the upsert keeps the stamp it writes as PR 12's comment.
run_fixture() {
  fresh
  state "$(pr 12 9 qa)"
  printf '%s' "$UPSERT_HOOK" > "$STUB_DIR/hook.upsert-pr-comment"
  printf 'https://github.com/acme/widget/pull/12\nimplemented the delta\n' > "$STUB_DIR/message.developer.1"
  printf 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.1"
}
drv() { rm -rf "${LEASE:?}"*; OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=$NOW bash "$RUN" run --issue 9 --max-iterations "${1:-1}" 2>"$ERR")"; RC=$?; }

run_fixture
drv 1
P="$(cat "$STUB_DIR/prompt.developer.1" 2>/dev/null)"
assert_eq_ctx "1" "$(journal | grep -c '^agent developer$')" "AC11 run dispatches the developer once on the spec-changed answer" "$OUT $(cat "$ERR")"
assert_eq "1" "$(journal | grep -c '^vcs record-attempt 9 developer --pr 12$')" "AC11 gate fix-round 9 developer --pr 12 runs once"
assert_eq "yes" "$(L1="$(journal | grep -n -m1 '^vcs record-attempt 9 developer --pr 12$' | cut -d: -f1)"; L2="$(journal | grep -n -m1 '^agent developer$' | cut -d: -f1)"; [ -n "$L1" ] && [ -n "$L2" ] && [ "$L1" -lt "$L2" ] && echo yes || echo no)" \
  "AC11 the gate runs before the developer"
assert_contains "$P" "Fix round: PR #12 is already open" "AC11 the developer gets the fix-round shape"
assert_contains "$P" "The spec of issue #9 changed after PR #12 was built" "AC11 the prior stage summary starts with the spec change"
assert_contains "$P" "$SPEC_NEW" "AC11 the developer gets the actual spec next selected"
assert_contains "$P" "implement the delta on the existing branch, push" "AC11 changes go to the existing branch"
assert_contains "$P" "open no new PR" "AC11 the summary tells it to open no new PR"
assert_eq "0" "$(journal | grep -c '^agent qa$')" "AC11 QA is not dispatched on the stale PR"
assert_not_contains "$OUT" "reason=lease" "AC11 the run takes no second lease (no lease wait)"

# AC13: the round's PR_OPENED leaves the new spec's key, so next answers the PR's stage.
assert_contains "$(cat "$STUB_DIR/read-comments.12")" "spec: key=$(key_of "$SPEC_NEW")" "AC13 after the round the stamp carries the new spec's key"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "AC13 the next next --issue 9 answers the PR's own stage, not spec-changed"

# A direct TERM in the agent wait must finish done, not just stage_complete.
run_fixture
printf 'kill -TERM "$TALOS_RUN_PID"\n' >> "$STUB_DIR/hook.developer.1"
drv 2
assert_contains "$(journal)" "hooks run_end stop reason=stop-requested --issue 9" "TERM closes the developer run"
assert_eq "0" "$(journal | grep -c '^agent qa$')" "TERM suppresses the next dispatch"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "TERM leaves the new stamp; no extra spec-changed round"

# AC12: a PR URL alone cannot verify that no change was needed.
run_fixture
rm -f "$STUB_DIR/hook.developer.1"
drv 3
assert_eq "0" "$RC" "AC12 the unchanged-head stop exits 0"
assert_eq "stop reason=fix-round-unchanged-head pr=12 issue=9" "$(printf '%s\n' "$OUT" | grep '^stop ')" "AC12 the run stops fix-round-unchanged-head"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC12 pipeline:blocked on the PR"
assert_contains "$(journal)" "vcs label-issue 9 --add pipeline:blocked" "AC12 pipeline:blocked on the issue"
assert_eq "1" "$(journal | grep -c '^agent developer$')" "AC12 exactly one developer dispatch"
assert_not_contains "$(journal)" "upsert-pr-comment" "AC12 no stamp for a bare URL"

# The answer is exact: an old or ambiguous verification cannot authorize a
# new head, a different issue's PR or even a different spec on the same PR.
A=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
VERIFIED="VERIFIED_NO_CHANGE: pr=12 spec=$K2 head=$A verify=PASS"
no_change() {
  run_fixture
  rm -f "$STUB_DIR/hook.developer.1"
  printf '%s\n' "$VERIFIED" > "$STUB_DIR/message.developer.1"
  printf 'PASS: verified at the same head\n' > "$STUB_DIR/message.qa.1"
}
no_change
drv 2
assert_contains "$(<"$STUB_DIR/prompt.developer.1")" "$VERIFIED" "AC81 the prompt names the exact verification receipt"
assert_eq_ctx "developer qa" "$(journal | awk '/^agent /{print $2}' | paste -sd' ' -)" "AC81 QA follows in the same run" "$OUT $(cat "$ERR")"
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC81 no block on verified no-change"
assert_contains "$(journal)" "label-pr 12 --remove qa:pass" "AC82 remove stale QA"
assert_not_contains "$(journal)" "--remove docs:done" "AC82 docs judged the same code"
assert_contains "$(<"$STUB_DIR/read-comments.12")" "spec: key=$K2" "AC83 correction stamped B"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "AC83 the same spec does not send the PR through the developer twice"

for bad in "pr=12" "${VERIFIED/pr=12/pr=14}" "${VERIFIED/$K2/$K1}" "${VERIFIED/PASS/FAIL}" \
           "BLOCKED: $VERIFIED" "$VERIFIED"$'\nBLOCKED: unable to verify' ""; do
  no_change
  printf '%s\n' "$bad" > "$STUB_DIR/message.developer.1"
  drv 2
  assert_not_contains "$(journal)" "upsert-pr-comment" "AC85 no stamp for <$bad>"
  assert_not_contains "$(journal)" "agent qa" "AC85 no QA for <$bad>"
done

no_change
printf '%s\n' "$A" reviewer 'reviewer findings: unsafe boundary' > "$SANDBOX/.git/talos-fix-resume.12"
drv 1
assert_contains "$OUT" "fix-round-unchanged-head" "AC86 a resumed finding still requires a push"
assert_not_contains "$(journal)" "upsert-pr-comment" "AC86 a finding cannot acknowledge a new spec"

SPEC_C="${SPEC_NEW/QA lane/third lane}"
for change in pushed verified retry interrupted; do
  no_change
  spec_doc '[]' "$SPEC_C" > "$STUB_DIR/C"
  printf 'cp "$d/C" "$d/view-issue.9"\n' > "$STUB_DIR/hook.developer.1"
  case "$change" in
    pushed)
      printf 'pr=12\n' > "$STUB_DIR/message.developer.1"
      printf 'printf %%040d 42 > "$d/pr-head.12"\n' >> "$STUB_DIR/hook.developer.1" ;;
    retry | interrupted)
      cp "$STUB_DIR/message.developer.1" "$STUB_DIR/message.developer.2"
      if [ "$change" = retry ]; then
        printf 'BLOCKED: environment: shell unavailable\n' > "$STUB_DIR/message.developer.1"
      else
        printf 'exit 69\n' >> "$STUB_DIR/hook.developer.1"
        drv 1
        assert_not_contains "$(journal)" "upsert-pr-comment" "AC84 interruption never acknowledged B"
      fi ;;
  esac
  drv 1
  case "$change" in
    retry | interrupted)
      assert_contains "$(<"$STUB_DIR/prompt.developer.2")" "$SPEC_NEW" "AC84 $change uses B"
      assert_not_contains "$(<"$STUB_DIR/prompt.developer.2")" "third lane" "AC84 $change never substitutes C" ;;
  esac
  assert_contains "$(<"$STUB_DIR/read-comments.12")" "spec: key=$K2" "AC84 $change stamps B"
  nx --issue 9
  check "$CHANGED" "AC84 $change leaves C for the next pass"
done

for rc in 0 1; do
  no_change
  printf '%s' "$rc" > "$STUB_DIR/upsert-pr-comment.rc"
  rm -f "$STUB_DIR/hook.upsert-pr-comment"
  drv 2
  assert_contains "$OUT" "spec-stamp-failed" "AC85 missing stamp is reported even on a silent no-op (rc=$rc)"
  assert_not_contains "$(journal)" "agent qa" "AC85 no QA after a failed stamp (rc=$rc)"
  assert_not_contains "$(journal)" "--remove qa:pass" "AC85 no label cleanup before the stamp is visible (rc=$rc)"
done

no_change
printf 'case "$*" in *"--remove qa:pass"*) exit 1 ;; esac\n' > "$STUB_DIR/hook.label-pr"
drv 2
assert_not_contains "$(journal)" "agent qa" "AC85 no QA if label removal failed"
assert_contains "$(<"$STUB_DIR/read-comments.12")" "spec: generation=" "AC82 invalidation survives failed label cleanup"
rm -f "$STUB_DIR/hook.label-pr"
drv 1
assert_eq "1" "$(journal | grep -c '^agent developer$')" "AC83 a committed checkpoint cannot repeat the developer"
assert_contains "$(journal)" "agent qa" "AC82 the interrupted correction resumes at QA"

# ── AC14: the red-check re-post re-stamps the PR ────────────────────────────
# A first-round developer opens PR 12; red-check finds a kind mismatch, the run
# re-posts the spec with the kind flipped. The comment-issue hook makes that post
# the latest spec, as the provider would.
fresh '[{"name": "pipeline:dev"}]'
spec_doc '[{"name": "pipeline:dev"}]' "$SPEC_OLD" > "$STUB_DIR/view-issue.9"
printf '{"comments": []}' > "$STUB_DIR/read-comments.12"
state ""
printf '%s' "$UPSERT_HOOK" > "$STUB_DIR/hook.upsert-pr-comment"
spec_doc '[]' "$SPEC_OLD" > "$STUB_DIR/view-issue.9.after"
printf '%s' "$(pr 12 9 reviewer)" > "$STUB_DIR/pr.after"
cat > "$STUB_DIR/hook.developer.1" <<'TALOS_devhookKr8Vt3Yp6Qa'
cp "$d/view-issue.9.after" "$d/view-issue.9"
printf '{"prs": [%s], "pr_total": 1, "ignored": 0, "blocked": [], "queued": [], "held": [], "owners": [], "inflight": [], "capped": []}' "$(cat "$d/pr.after")" > "$d/collect.json"
TALOS_devhookKr8Vt3Yp6Qa
printf 'https://github.com/acme/widget/pull/12\nopened\n' > "$STUB_DIR/message.developer.1"
printf 'APPROVED: fine\n' > "$STUB_DIR/message.reviewer.1"
cat > "$STUB_DIR/hook.comment-issue" <<'TALOS_cihookMf2Ws7Ld4Xb'
python3 -I -c 'import json, sys
d = json.load(open(sys.argv[2]))
d["comments"] = [{"body": open(sys.argv[1]).read()}]
json.dump(d, open(sys.argv[2], "w"))
open(sys.argv[3], "w").write(d["comments"][0]["body"])' "$4" "$d/view-issue.9" "$d/reposted.spec"
TALOS_cihookMf2Ws7Ld4Xb
printf 'kind-mismatch AC1 want=same\nred-check: MISMATCH 1\n' > "$STUB_DIR/red-check.out"
printf 1 > "$STUB_DIR/red-check.rc"
drv 2
REPOSTED="$(cat "$STUB_DIR/reposted.spec" 2>/dev/null)"
assert_contains "$REPOSTED" "revised by the driver after red-check" "AC14 control: the run re-posted the spec"
assert_contains "$(cat "$STUB_DIR/body.upsert-pr-comment" 2>/dev/null)" "spec: key=$(key_file "$STUB_DIR/reposted.spec")" \
  "AC14 the red-check re-post re-stamps PR 12 with the re-posted spec's key"
assert_eq "2" "$(cat "$STUB_DIR/bodies.upsert-pr-comment" 2>/dev/null | grep -c '^spec: key=')" \
  "AC14 the PR is stamped at PR_OPENED and again after the re-post"
assert_eq_ctx "1" "$(journal | grep -c '^agent reviewer$')" "AC14 the kind flip is not read as a spec change: the reviewer runs" "$OUT $(cat "$ERR")"
assert_eq "1" "$(journal | grep -c '^agent developer$')" "AC14 no spec-changed developer round follows the re-post"

# ── AC61-AC64 (#1402): a kind-marker-only spec change is no change to build ──
# The fixtures: SPEC_OLD's AC1 flipped to (same) (a marker-only change), the
# driver's revision note over the header line (AC63), AC2 becoming (test),
# a new criterion, a removed one and a changed Tests: line (AC62).
SPEC_MARK='**PM spec:** greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (same: green at the red commit, found by red-check)
- [ ] AC2 the README names it (prose: doc wording)

**Tests:** `tests/test-greet.sh`
'
SPEC_NOTE='**PM spec:** revised by the driver after red-check: AC1 is (same) (green at the red commit)

greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (same: green at the red commit, found by red-check)
- [ ] AC2 the README names it (prose: doc wording)

**Tests:** `tests/test-greet.sh`
'
SPEC_NOTEONLY='**PM spec:** revised by the driver after red-check: AC2 is (same) (green at the red commit)

greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (test)
- [ ] AC2 the README names it (prose: doc wording)

**Tests:** `tests/test-greet.sh`
'
SPEC_BECAME='**PM spec:** greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (test)
- [ ] AC2 the README names it (test)

**Tests:** `tests/test-greet.sh`
'
SPEC_ADDED='**PM spec:** greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (test)
- [ ] AC2 the README names it (prose: doc wording)
- [ ] AC3 the changelog names it (test)

**Tests:** `tests/test-greet.sh`
'
SPEC_REMOVED='**PM spec:** greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (test)

**Tests:** `tests/test-greet.sh`
'
SPEC_TLINE='**PM spec:** greeting

**Acceptance criteria:**
- [ ] AC1 `greet` prints hello (test)
- [ ] AC2 the README names it (prose: doc wording)

**Tests:** `tests/test-greet-2.sh`
'
# swap <text> <old> <new>: the text with one string replaced.
swap() { python3 -I -c 'import sys
sys.stdout.write(sys.argv[1].replace(sys.argv[2], sys.argv[3], 1))' "$@"; }
SPEC_HEAD="$(swap "$SPEC_OLD" '** greeting' '** greeting, and greet must also print goodbye')"
SPEC_APPENDED="$(swap "$SPEC_NOTE" 'red commit)' 'red commit), and greet must also print goodbye')"
# mk_of <spec text>: the #1402 stamp fields, as the writer computes them.
mk_of() { python3 -I "$NEXT_PY" spec-markers <<<"$(spec_doc '[]' "$1")"; }
# mk_key/mk_tests <spec text>: the two fields of mk_of, '' when there are none.
mk_key() { local m; m="$(mk_of "$1")"; printf '%s' "${m%% *}"; }
mk_tests() { local m; m="$(mk_of "$1")"; [ "$m" = "${m%% *}" ] && printf '' || printf '%s' "${m#* }"; }
# stamp3 <key> <markers> <tests> [<login>]: a #1402 stamp.
stamp3() {
  python3 -I -c 'import json, sys
body = "**Spec stamp:** PR #12 was built from this spec of issue #9.\n\nspec: key=%s\nspec: markers=%s\nspec: tests=%s\n\n<!-- talos:spec -->" % tuple(sys.argv[1:4])
print(json.dumps({"comments": [{"author": {"login": sys.argv[4] if len(sys.argv) > 4 else "tester"}, "body": body}]}))' "$@"
}
# stamp_old9 <spec>: PR 12 stamped as the writer would stamp that spec.
stamp_old9() { stamp3 "$(key_of "$1")" "$(mk_key "$1")" "$(mk_tests "$1")"; }
# latest <spec text>: issue 9's latest spec becomes this.
latest() { spec_doc '[]' "$1" > "$STUB_DIR/view-issue.9"; }

# AC61 unit: the marker key ignores kind markers and the header note, and the
# (test) ids come with it; a text change moves the key.
assert_eq "$(mk_key "$SPEC_OLD")" "$(mk_key "$SPEC_MARK")" "AC61 the marker key of a criterion-kind-only change is the stamped one's"
assert_eq "$(mk_key "$SPEC_OLD")" "$(mk_key "$SPEC_NOTE")" "AC61 the driver's revision note over the header line is not a text change"
assert_eq "AC1" "$(mk_tests "$SPEC_OLD")" "AC61 the (test) ids of the stamped spec are its marked criteria"
assert_eq "" "$(mk_tests "$SPEC_MARK")" "AC61 a spec whose only (test) flipped to (same) has no (test) ids"
assert_eq "$(mk_of "$SPEC_NOTEONLY")" "$(mk_of "$SPEC_OLD")" "AC61 a note alone changes neither the marker key nor the (test) ids"
assert_eq "changed" "$(python3 -I "$NEXT_PY" spec-marker-route "$(mk_key "$SPEC_OLD")" "$(mk_tests "$SPEC_OLD")" <<<"$(spec_doc '[]' "$SPEC_NEW")")" \
  "AC61 control: criterion text still moves the marker key"
# A positional (body) spec: an inserted (test) marker is the same kind as none.
POS='**Acceptance criteria:**
- [ ] greet prints hello
- [ ] the README names it
'
POS_T='**Acceptance criteria:**
- [ ] (test) greet prints hello
- [ ] the README names it
'
assert_eq "$(python3 -I "$NEXT_PY" spec-markers <<<"$(spec_doc '[]' "$POS")")" \
  "$(python3 -I "$NEXT_PY" spec-markers <<<"$(spec_doc '[]' "$POS_T")")" \
  "AC61 an explicit (test) marker on a positional line is the same spec as the bare line"

# AC61 routing: a marker-only latest spec leaves the QA answer; the developer
# is not dispatched.
for SPEC in "$SPEC_MARK" "$SPEC_NOTE"; do
  fresh
  stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
  latest "$SPEC"
  state "$(pr 12 9 qa)"
  nx --issue 9
  check "action=dispatch stage=qa pr=12 issue=9" "AC61 a stamp that names its markers routes a marker-only spec change to QA, not the developer"
done
fresh
stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
latest "$SPEC_MARK"
state "$(pr 12 9 qa)"
printf 'PASS: verified\n' > "$STUB_DIR/message.qa.1"
drv 1
assert_eq "0" "$(journal | grep -c '^agent developer$')" "AC61 run dispatches no developer round for a marker-only spec change"
assert_eq "1" "$(journal | grep -c '^agent qa$')" "AC61 run dispatches QA, the PR's own stage, instead"

# AC62: every other difference still answers the spec-changed round.
for CASE in "AC2 became (test):$SPEC_BECAME" "criterion text:$SPEC_NEW" "criterion added:$SPEC_ADDED" \
            "criterion removed:$SPEC_REMOVED" "the Tests: line:$SPEC_TLINE" \
            "the header line's words:$SPEC_HEAD" "words added to the driver's note:$SPEC_APPENDED"; do
  fresh
  stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
  latest "${CASE#*:}"
  state "$(pr 12 9 qa)"
  nx --issue 9
  check "$CHANGED" "AC62 a change of ${CASE%%:*} under a #1402 stamp still answers spec-changed"
done

# AC63: the note revise-spec itself writes is no change of text. The spec under
# test is that writer's output, not a hand-built shape.
for SRC in "$SPEC_OLD" "$(swap "$SPEC_OLD" '** greeting' '**')"; do
  fresh
  latest "$SRC"
  REVISED="$(bash "$GS/pipeline-criteria-real.sh" revise-spec 9 <<<'kind-mismatch AC1 want=same' 2>"$ERR")"
  assert_contains "$REVISED" "revised by the driver after red-check" "AC63 control: revise-spec wrote its note"
  assert_eq "$(mk_key "$SRC")" "$(mk_key "$REVISED")" "AC63 the revise-spec note does not move the marker key"
done

# A QA verdict recorded against the old spec does not count for the new one: a
# merge of a PR QA passed goes back to QA, never to the developer.
# with_qa [<login>]: add a QA approval to the comments document on stdin.
with_qa() {
  python3 -I -c 'import json, sys
d = json.load(sys.stdin)
d["comments"].append({"author": {"login": sys.argv[1]}, "body": "<!-- talos:approval sha=%s role=qa -->" % ("a" * 40)})
print(json.dumps(d))' "${1:-tester}"
}
QA_AGAIN="action=dispatch stage=qa pr=12 issue=9"
SPEC_COVERED="$(swap "$SPEC_OLD" '(prose: doc wording)' '(covered: the README names it)')"
for CASE in "the driver's note:$SPEC_NOTE" "(prose) became (covered):$SPEC_COVERED"; do
  fresh
  stamp_old9 "$SPEC_OLD" | with_qa > "$STUB_DIR/read-comments.12"
  latest "${CASE#*:}"
  state "$(pr 12 9 merge)"
  nx --issue 9
  check "$QA_AGAIN" "AC61 after ${CASE%%:*} a merge of a QA-passed PR goes back to QA"
done
fresh
stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
latest "$SPEC_NOTE"
state "$(pr 12 9 merge)"
nx --issue 9
check "action=merge pr=12 issue=9" "AC61 a PR no QA passed keeps its merge answer"
fresh
stamp_old9 "$SPEC_OLD" | with_qa mallory > "$STUB_DIR/read-comments.12"
latest "$SPEC_NOTE"
state "$(pr 12 9 merge)"
nx --issue 9
check "action=merge pr=12 issue=9" "AC61 a QA approval by an untrusted author is no QA verdict"
fresh
MAXP=1 cfg ', "roles": {"validator": true, "qa": false, "reviewer": true}'
stamp_old9 "$SPEC_OLD" | with_qa > "$STUB_DIR/read-comments.12"
latest "$SPEC_NOTE"
state "$(pr 12 9 merge)"
nx --issue 9
check "action=merge pr=12 issue=9" "AC61 with the qa role off no QA is dispatched"

# ── AC71-AC75 (#1426): the merge answer fails closed, the human-merge wait is routed ──
HM="action=wait reason=human-merge pr=12 issue=9"
UNREAD="action=wait reason=spec-stamp-unread pr=12 issue=9"
for CASE in stamp spec; do
  fresh
  if [ "$CASE" = stamp ]; then printf 1 > "$STUB_DIR/read-comments.12.rc"; else : > "$STUB_DIR/spec.fail"; fi
  state "$(pr 12 9 merge)"
  nx --issue 9
  check "$UNREAD" "AC71 a merge whose $CASE read fails is a retryable wait"
  assert_contains "$(cat "$ERR")" "warn reason=spec-stamp-unread pr=12" "AC71 the failed $CASE read still warns on stderr"
  drv 1
  assert_contains "$OUT" "stop $UNREAD" "AC71 run ends on the wait after a failed $CASE read"
done

fresh
state "$(pr 12 9 human-merge)"
nx --issue 9
check "$CHANGED" "AC73 a human-merge PR built from an older spec goes back to the developer"

for CASE in approved none qa-off; do
  fresh
  [ "$CASE" != qa-off ] || MAXP=1 cfg ', "roles": {"validator": true, "qa": false, "reviewer": true}'
  if [ "$CASE" = none ]; then stamp_old9 "$SPEC_OLD"; else stamp_old9 "$SPEC_OLD" | with_qa; fi > "$STUB_DIR/read-comments.12"
  latest "$SPEC_NOTE"
  state "$(pr 12 9 human-merge)"
  nx --issue 9
  WANT="$HM"; [ "$CASE" != approved ] || WANT="$QA_AGAIN"
  check "$WANT" "AC74 a marker-only change on a human-merge PR, QA approval case: $CASE"
done

fresh
MAXP=2 cfg
state "$(pr 12 9 human-merge)"
rm -rf "${LEASE:?}"*
printf 'issue=5 held=%s expires=%s pid=%s\nissue=3 held=%s expires=%s pid=%s\n' "$NOW" "$((NOW + 900))" "$$" "$NOW" "$((NOW + 900))" "$$" > "$LEASE"
OUT="$(TALOS_NOW=$NOW bash "$RUN" next 2>"$ERR")"
check "action=wait reason=cap held=3,5" "AC76 a stale human-merge PR starts no developer round over a full cap"
rm -rf "${LEASE:?}"*

fresh
: > "$STUB_DIR/spec.fail"
state "$(pr 12 9 human-merge)"
nx --issue 9
check "$HM" "AC75 a failed spec read keeps the human-merge wait"
assert_contains "$(cat "$ERR")" "spec-stamp-unread pr=12" "AC75 and warns on stderr"

fresh
stamp "$(key_of "$SPEC_NEW")" > "$STUB_DIR/read-comments.12"
state "$(pr 12 9 human-merge)"
drv 1
assert_contains "$OUT" "stop $HM" "AC78 run ends on the human-merge wait that names the PR and issue"

# ── #1452: an identity current-user cannot resolve hides no stamp ────────────
# no_me: current-user fails, so the trust set holds markers.trusted_authors alone.
no_me() { fresh; printf 1 > "$STUB_DIR/current-user.rc"; }
no_me
state "$(pr 12 9 merge)"
nx --issue 9
check "$UNREAD" "AC1 an unresolved identity that hides the stamp makes the merge wait"
assert_contains "$(cat "$ERR")" "warn reason=spec-stamp-unread pr=12" "AC1 and the unresolved identity warns on stderr"
no_me
state "$(pr 12 9 qa)"
nx --issue 9
check "action=dispatch stage=qa pr=12 issue=9" "AC2 an unresolved identity keeps the qa dispatch"
assert_contains "$(cat "$ERR")" "spec-stamp-unread pr=12" "AC2 and the unresolved identity warns on stderr"
no_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
state "$(pr 12 9 merge)"
nx --issue 9
check "$CHANGED" "AC3 an unresolved identity still reads a stamp trusted_authors covers"

# ── #1474: an untrusted stamp or QA approval makes the unresolved read unread ─
# append_stamp <login> <key> <markers> <tests>: add a #1402 stamp comment.
append_stamp() {
  python3 -I -c 'import json, sys
d = json.load(sys.stdin)
body = "**Spec stamp:** PR #12 was built from this spec of issue #9.\n\nspec: key=%s\nspec: markers=%s\nspec: tests=%s\n\n<!-- talos:spec -->" % tuple(sys.argv[2:5])
d["comments"].append({"author": {"login": sys.argv[1]}, "body": body})
print(json.dumps(d))' "$@"
}
no_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
append_stamp mallory "$(key_of "$SPEC_NEW")" "$(mk_key "$SPEC_NEW")" "$(mk_tests "$SPEC_NEW")" \
  < "$STUB_DIR/read-comments.12" > "$STUB_DIR/comments.after"
cp "$STUB_DIR/comments.after" "$STUB_DIR/read-comments.12"
state "$(pr 12 9 merge)"
nx --issue 9
check "$UNREAD" "AC1 an older trusted stamp hides no newer own stamp under an unresolved identity"
assert_contains "$(cat "$ERR")" "warn reason=spec-stamp-unread pr=12" "AC1 and the unresolved identity warns on stderr"
no_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
stamp_old9 "$SPEC_OLD" | with_qa mallory > "$STUB_DIR/read-comments.12"
latest "$SPEC_NOTE"
state "$(pr 12 9 merge)"
nx --issue 9
check "$UNREAD" "AC2 an untrusted QA approval under an unresolved identity makes the merge wait"
assert_contains "$(cat "$ERR")" "spec-stamp-unread pr=12" "AC2 and the unresolved identity warns spec-stamp-unread on stderr"
no_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
state "$(pr 12 9 merge)"
nx --issue 9
check "$CHANGED" "AC3 a trusted-only stamp still decides under an unresolved identity"
assert_not_contains "$(cat "$ERR")" "spec-stamp-unread" "AC3 and the trusted-only read prints no unread warning"

# A refused lookup (exit 3: an Actions or App token) trusts trusted_authors
# alone, so a stranger's stamp or QA approval is ignored as on main.
refused_me() { fresh; printf 3 > "$STUB_DIR/current-user.rc"; }
refused_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
append_stamp mallory "$(key_of "$SPEC_NEW")" "$(mk_key "$SPEC_NEW")" "$(mk_tests "$SPEC_NEW")" \
  < "$STUB_DIR/read-comments.12" > "$STUB_DIR/comments.after"
cp "$STUB_DIR/comments.after" "$STUB_DIR/read-comments.12"
state "$(pr 12 9 merge)"
nx --issue 9
check "$CHANGED" "AC1 a refused identity routes by the trusted stamp despite a stranger's stamp"
assert_not_contains "$(cat "$ERR")" "spec-stamp-unread" "AC1 and a refused identity prints no unread warning"
refused_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
stamp_old9 "$SPEC_OLD" | with_qa mallory > "$STUB_DIR/read-comments.12"
latest "$SPEC_NOTE"
state "$(pr 12 9 merge)"
nx --issue 9
check "action=merge pr=12 issue=9" "AC2 a refused identity ignores a stranger's QA approval"
assert_not_contains "$(cat "$ERR")" "spec-stamp-unread" "AC2 and a refused identity prints no unread warning"
# A refused lookup with no trusted author configured trusts nobody: a stamp
# nothing could verify is unread as on main.
refused_me
MAXP=1 cfg
stamp_old9 "$SPEC_OLD" > "$STUB_DIR/read-comments.12"
state "$(pr 12 9 merge)"
nx --issue 9
check "$UNREAD" "AC1 a refused identity with no trusted author reads the stamp unread"
assert_contains "$(cat "$ERR")" "warn reason=spec-stamp-unread pr=12" "AC1 and a refused identity with no trusted author warns on stderr"
# A lookup that failed (exit 4: a timeout, a 5xx, a rate limit) is no refusal:
# it fails closed like an unresolved identity, so the run's own stamp is never hidden.
failed_me() { fresh; printf 4 > "$STUB_DIR/current-user.rc"; }
failed_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["teammate"]}'
state "$(pr 12 9 merge)"
nx --issue 9
check "$UNREAD" "AC3 a failed lookup hides no own stamp: the merge waits"
assert_contains "$(cat "$ERR")" "warn reason=spec-stamp-unread pr=12" "AC3 and the failed lookup warns on stderr"
failed_me
MAXP=1 cfg ', "markers": {"trusted_authors": ["tester"]}'
stamp_old9 "$SPEC_OLD" | with_qa mallory > "$STUB_DIR/read-comments.12"
latest "$SPEC_NOTE"
state "$(pr 12 9 merge)"
nx --issue 9
check "$UNREAD" "AC4 an untrusted QA approval under a failed lookup makes the merge wait"

# done qa PASS: QA passed the spec next asked it about, so the stamp moves to that
# spec and QA is asked once.
dnq() { rm -rf "${LEASE:?}"*; OUT="$(bash "$RUN" done qa --issue 9 --pr 12 --verdict "${1:-PASS}" --summary-file "$SUM" 2>"$ERR" </dev/null)"; RC=$?; }
qa_fixture() {
  fresh
  stamp_old9 "$SPEC_OLD" | with_qa > "$STUB_DIR/read-comments.12"
  latest "${1:-$SPEC_NOTE}"
  state "$(pr 12 9 merge)"
}
# qa_asked: next has asked for that QA, as it has in a real flow.
qa_asked() { qa_fixture; nx --issue 9; check "$QA_AGAIN" "AC61 control: next asks QA again"; }
qa_asked
printf '%s' "$UPSERT_HOOK" > "$STUB_DIR/hook.upsert-pr-comment"
dnq
assert_contains "$(cat "$STUB_DIR/body.upsert-pr-comment" 2>/dev/null)" "spec: key=$(key_of "$SPEC_NOTE")" \
  "AC61 done qa PASS re-stamps the PR with the spec QA passed"
assert_contains "$OUT" "next=continue" "AC61 done qa PASS still ends next=continue"
with_qa < "$STUB_DIR/read-comments.12" > "$STUB_DIR/comments.after"
cp "$STUB_DIR/comments.after" "$STUB_DIR/read-comments.12"
state "$(pr 12 9 merge)"
nx --issue 9
check "action=merge pr=12 issue=9" "AC61 after that QA pass the PR merges: QA is not asked twice"
for CASE in "AC62 a change of text:$SPEC_NEW" "AC61 a marker edit:$SPEC_COVERED"; do
  qa_asked
  latest "${CASE#*:}"
  dnq
  assert_not_contains "$(journal)" "upsert-pr-comment 12 --marker spec" "${CASE%%:*} made while QA ran is not stamped as passed"
done
nx --issue 9
check "$QA_AGAIN" "AC61 so next asks QA about the edited spec"
# With PM design approval, the strict read includes design history. This
# issue has no design label, so only the spec identity controls the stamp.
for CASE in stable changed; do
  qa_asked
  printf '%s\n' '{"roles":{"qa":true,"pm":true,"designer":true},"design":{"approval":"pm"},"pipeline":{"stage_when":{"designer":["labels:needs-design"]}},"comments":{"enabled":false}}' > "$PIPELINE_CONFIG"
  if [ "$CASE" = changed ]; then
    spec_doc '[]' "$SPEC_NEW" > "$STUB_DIR/new-spec"
    printf '%s\n' 'if [ "${TALOS_DESIGN_REVIEW:-}" = 1 ] && [ "${3:-}" = --spec ]; then mv "$d/new-spec" "$d/view-issue.9"; fi' >> "$STUB_DIR/hook.view-issue"
  fi
  dnq
  if [ "$CASE" = stable ]; then
    assert_contains "$(cat "$STUB_DIR/body.upsert-pr-comment" 2>/dev/null)" "spec: key=$(key_of "$SPEC_NOTE")" \
      "AC61 matching strict design read stamps the spec QA passed"
  else
    assert_not_contains "$(journal)" "upsert-pr-comment 12 --marker spec" "AC61 a later strict design read cannot stamp an unreviewed spec"
    assert_contains "$OUT" "warn reason=spec-stamp-failed" "AC61 conflicting design read reports the failed stamp"
    nx --issue 9
    check "$CHANGED" "AC61 the new requirements still route to the developer"
  fi
done
qa_asked
dnq RESTAMP_PASS
assert_not_contains "$(journal)" "upsert-pr-comment 12 --marker spec" "AC61 a QA re-stamp of a delta does not move the spec stamp"
qa_fixture
dnq
assert_not_contains "$(journal)" "read-comments 12" "AC61 done qa reads nothing when next asked for no QA on a changed spec"
qa_asked
printf 1 > "$STUB_DIR/upsert-pr-comment.rc"
dnq
assert_contains "$OUT" "warn reason=spec-stamp-failed issue=9 pr=12" "AC61 a re-stamp that cannot be written is warned"
assert_contains "$OUT" "next=stop" "AC61 and ends the run rather than asking QA again and again"

# run: the merge answer of a QA-passed PR whose spec changed dispatches QA.
qa_fixture
printf 'PASS: verified\n' > "$STUB_DIR/message.qa.1"
drv 1
assert_eq_ctx "1" "$(journal | grep -c '^agent qa$')" "AC61 run dispatches QA for the old verdict" "$OUT $(cat "$ERR")"
assert_eq "0" "$(journal | grep -c '^agent developer$')" "AC61 and no developer round"
assert_contains "$(journal)" "vcs upsert-pr-comment 12 --marker spec" "AC61 and the run's QA pass moves the stamp"
# A draft PR that only awaits its merge (a conflict) is not passed over for ever.
qa_fixture
printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "reviewer": true}, "pr": {"draft": true}, "comments": {"enabled": false}, "merge": {"required_checks": ["ci"]}, "verify": {"qa_mode": "ci", "timeout_ms": 600000, "ci_wait_s": 900}}' > "$PIPELINE_CONFIG"
printf 'draft\n' > "$STUB_DIR/pr-is-draft.12"
printf 'PASS: verified\n' > "$STUB_DIR/message.qa.1"
drv 1
assert_eq_ctx "1" "$(journal | grep -c '^agent qa$')" "AC61 run dispatches that QA on a draft PR too" "$OUT $(cat "$ERR")"

# AC64: a pre-#1402 stamp (key only) routes every difference as today, and an
# untrusted #1402 stamp still routes as no stamp.
fresh
stamp "$(key_of "$SPEC_OLD")" > "$STUB_DIR/read-comments.12"
latest "$SPEC_MARK"
state "$(pr 12 9 qa)"
nx --issue 9
check "$CHANGED" "AC64 a PR stamped before #1402 routes a marker-only change as it does today"
for WHO in "tester:$CHANGED" "mallory:action=dispatch stage=qa pr=12 issue=9"; do
  fresh
  stamp3 "$(key_of "$SPEC_OLD")" "$(mk_key "$SPEC_OLD")" "$(mk_tests "$SPEC_OLD")" "${WHO%%:*}" > "$STUB_DIR/read-comments.12"
  latest "$SPEC_NEW"
  state "$(pr 12 9 qa)"
  nx --issue 9
  check "${WHO#*:}" "AC64 a #1402 stamp by ${WHO%%:*}: only a trusted one counts"
done

# The writer: done developer PR_OPENED stamps the marker fields too.
fresh
dn
assert_contains "$(cat "$STUB_DIR/body.upsert-pr-comment" 2>/dev/null)" "spec: markers=$(mk_of "$SPEC_NEW" | cut -d' ' -f1)" \
  "AC61 done developer PR_OPENED stamps the latest spec's marker key and (test) ids"
assert_contains "$(cat "$STUB_DIR/body.upsert-pr-comment" 2>/dev/null)" "spec: tests=AC1" \
  "AC61 the stamp names the (test) criteria of the spec it was built from"
for LINE in "spec: key=$(key_of "$SPEC_NEW")" "spec: markers=$(mk_key "$SPEC_NEW")" "spec: tests=AC1"; do
  assert_eq "1" "$(grep -cx "$LINE" "$STUB_DIR/body.upsert-pr-comment")" "AC61 the stamp holds '${LINE%%=*}=' on a line of its own"
done

# The writer's own stamp, read back: what done developer writes is what next reads.
# round_trip <latest spec> <answer> <label>
round_trip() {
  fresh
  latest "$SPEC_OLD"
  printf '%s' "$UPSERT_HOOK" > "$STUB_DIR/hook.upsert-pr-comment"
  dn
  latest "$1"
  state "$(pr 12 9 qa)"
  nx --issue 9
  check "$2" "$3"
}
round_trip "$SPEC_NEW" "$CHANGED" "AC62 a change of text answers spec-changed against the stamp done developer wrote"
round_trip "$SPEC_MARK" "action=dispatch stage=qa pr=12 issue=9" "AC61 a change of markers keeps QA against the stamp done developer wrote"

finish
