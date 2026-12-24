#!/usr/bin/env bash
# test-qa-flaky-owner-1242.sh -- a qa-flaky stop parks a `qa` owner question on
# the PR, and the answered path routes the owner's reply: `re-run` sends the PR
# back to QA unchanged, any other reply runs one developer fix round through
# `gate fix-round <N> qa --pr <M>` with the flaky lines and the reply (#1242).
#   AC1  comments on: the qa-flaky stop parks the question (mark-needs-owner)
#   AC2  ... and still blocks PR and issue and stops qa-flaky, exit 0
#   AC3  comments off: no question, the stop unchanged
#   AC4  a failed mark-needs-owner is warn reason=comment-failed, same stop
#   AC5  an answered qa question with a fix reply: gate fix-round qa + developer
#   AC6  ... whose summary holds the flaky lines and the reply, delimited
#   AC7  a `re-run` reply: no gate, no developer, labels cleared, lease freed
#   AC8  gate fix-round qa clears pipeline:needs-owner on an answered question
#   AC9  ... and not without a question
#   AC10 an answered reviewer question still gives the reviewer's round
#   AC11 an unanswered qa question gets no gate and no developer
# AC1-AC4 drive `talos.sh run` on the scaffolding of test-qa-flaky-e2e-717.sh;
# AC5-AC11 drive `talos.sh run --issue 9` and `talos.sh gate fix-round` on the
# scaffolding of test-prior-summary-delimit-1178.sh. AC12 and AC13 are prose.
# No GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
unset TALOS_RUN_PID TALOS_LEASE_PID
ERR="$SANDBOX/stderr"

# ── fixture: a copied scripts dir with stubbed providers ─────────────────────
# <key> is the verb of pipeline-vcs.sh, else the script's name;
# $STUB_DIR/<key>[.<arg1>].{out,rc} is what it answers (rc 0 by default);
# $STUB_DIR/hook.<key> is sourced first with the call's arguments.
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ -f "$d/hook.$key" ]; then . "$d/hook.$key"; fi
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > "$d/notify.stdin"; fi
a1="${2:-}"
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
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagent1242Qm7Vx3Kp'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
cnt="$(grep -c "^agent $role\$" "$d/journal")"
if [ -f "$d/message.$role.$cnt" ]; then cat "$d/message.$role.$cnt"; fi
if [ "$role" = qa ] && [ -f "$d/results.qa.$cnt" ] && [ -n "${TALOS_QA_RESULTS:-}" ]; then
  cat "$d/results.qa.$cnt" > "$TALOS_QA_RESULTS"
fi
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; fi
exit 0
TALOS_stubagent1242Qm7Vx3Kp
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1242Rw4Jn8Ls'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
exit 0
TALOS_stubstatus1242Rw4Jn8Ls

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
HDR='"comments": {"enabled": true, "header": "**Agent:** {role} (talos)"}'
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
reset_stubs() {  # reset_stubs <comments member>
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE"; rm -rf "${LEASE:?}.lock.d"
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": true}, %s, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    "$1" > "$PIPELINE_CONFIG"
  printf '%s\n' 0 > "$STUB_DIR/events.cost.line.rc"; printf '%s' "spend: 12 tokens" > "$STUB_DIR/events.cost.line.out"
}

FL1='AC1 FAIL flaky (failed at head, passed on re-run)'
FL2='AC2 FAIL flaky (failed at head, passed on re-run)'
REPLY_LINE='Reply re-run to send the PR back to QA unchanged, or reply with how to fix the test to have the developer fix it in this PR.'

# ── AC1-AC4: the qa-flaky stop parks the question ────────────────────────────
# flaky_fixture <comments member>: PR 12 (issue 9) goes to QA, whose qa-run
# lines are AC1 and AC2 flaky; the question body is copied as the call sees it.
flaky_fixture() {
  reset_stubs "$1"
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  {
    printf '**PM spec:** greeting\n\n**Acceptance criteria:**\n'
    printf -- '- [ ] AC1 `greet` prints hello (test)\n- [ ] AC2 `greet` prints bye (test)\n\n'
    printf '%s\n' '**Tests:** `tests/test-a.sh`'
  } > "$SANDBOX/drv-spec.md"
  python3 -I -c 'import json, sys
print(json.dumps({"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open",
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$SANDBOX/drv-spec.md" > "$STUB_DIR/view-issue.9"
  printf 'https://github.com/acme/widget/pull/12\nfixed\n' > "$STUB_DIR/message.developer.1"
  printf 'FAIL: see the results\n' > "$STUB_DIR/message.qa.1"
  printf '%s\n%s\n' "$FL1" "$FL2" > "$STUB_DIR/results.qa.1"
  printf 'cp "$4" "$d/question.body"\n' > "$STUB_DIR/hook.mark-needs-owner"
}
rn() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GS/talos.sh" run --max-iterations 5 2>"$ERR")"; RC=$?; }
asks() { journal | grep -c '^vcs mark-needs-owner '; }
devs() { journal | grep -c '^agent developer$'; }

flaky_fixture "$HDR"
rn
assert_eq_ctx "1" "$(asks)" "AC1 comments on: the qa-flaky stop calls mark-needs-owner once" "$OUT $(tail -n 5 "$ERR")"
assert_contains "$(journal)" "vcs mark-needs-owner 12 --body-file " "AC1 the question is parked on PR 12 with --body-file"
Q="$(cat "$STUB_DIR/question.body" 2>/dev/null)"
assert_eq "Design decision needed: qa blocked PR #12 on flaky AC1,AC2. Re-run QA, or fix the test?" \
  "$(head -n 1 <<<"$Q")" "AC1 line 1 names qa, PR #12 and the flaky ids in qa-run order"
assert_eq "Design decision needed: qa blocked PR #12 on flaky AC1,AC2. Re-run QA, or fix the test?

Flaky lines:
$FL1
$FL2

$REPLY_LINE" "$Q" "AC1 the body is the question shape: line 1, the flaky lines, the reply line"
assert_eq "0" "$RC" "AC2 comments on: exit 0"
assert_eq "stop reason=qa-flaky issue=9 pr=12" "$(grep '^stop ' <<<"$OUT")" "AC2 comments on: stop reason=qa-flaky issue=9 pr=12"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC2 comments on: the PR is blocked"
assert_contains "$(journal)" "vcs label-issue 9 --add pipeline:blocked" "AC2 comments on: the issue is blocked"
assert_not_contains "$(journal)" "record-attempt" "AC2 comments on: no gate, so no attempt is recorded"
assert_eq "0" "$(devs)" "AC2 comments on: no developer"

flaky_fixture '"comments": {"enabled": false}'
rn
assert_eq "0" "$(asks)" "AC3 comments off: no mark-needs-owner question"
assert_eq "0" "$RC" "AC3 comments off: exit 0"
assert_eq "stop reason=qa-flaky issue=9 pr=12" "$(grep '^stop ' <<<"$OUT")" "AC3 comments off: the stop is unchanged"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC3 comments off: the PR is blocked"
assert_eq "0" "$(devs)" "AC3 comments off: no developer"

flaky_fixture "$HDR"
printf 1 > "$STUB_DIR/mark-needs-owner.rc"
rn
assert_eq "1" "$(asks)" "AC4 the failing mark-needs-owner was called"
assert_contains "$OUT" "warn reason=comment-failed" "AC4 a failed mark-needs-owner is warn reason=comment-failed"
assert_eq "0" "$RC" "AC4 a failed mark-needs-owner: exit 0"
assert_eq "stop reason=qa-flaky issue=9 pr=12" "$(grep '^stop ' <<<"$OUT")" "AC4 a failed mark-needs-owner: still stop reason=qa-flaky"

# ── AC5-AC11: the answered path ──────────────────────────────────────────────
# owner_fixture <answered|unanswered|none> [config comments member]: PR 12
# (issue 9) at collect stage `blocked`; a fix round pushes a new head and keeps
# its prompt.
owner_fixture() {
  reset_stubs "${2:-$HDR}"
  sed 's/"draft": true/"draft": false/' "$PIPELINE_CONFIG" > "$PIPELINE_CONFIG.new" && mv "$PIPELINE_CONFIG.new" "$PIPELINE_CONFIG"
  case "$1" in
    none) printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"blocked"}],"pr_total":1,"ignored":0,"blocked":[["PR",12]],"queued":[],"held":[],"owners":[],"capped":[]}' ;;
    *) printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":true,"stage":"blocked"}],"pr_total":1,"ignored":0,"blocked":[["PR",12]],"queued":[],"held":[],"owners":[{"n":12,"status":"%s","question":"Design decision needed"}],"capped":[]}' "$1" ;;
  esac > "$STUB_DIR/collect.json"
  printf '{"number": 9, "title": "t", "labels": [], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.9"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'https://github.com/acme/widget/pull/12\nfixed the test\n' > "$STUB_DIR/message.developer.1"
  cat > "$STUB_DIR/hook.developer.1" <<'HOOK'
cp "$d/agent.stdin" "$d/developer.prompt"
printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"
HOOK
}
said() { printf '**Agent:** %s (talos)\n\n%s' "$1" "$2"; }
comments_json() {
  python3 -I -c 'import json, sys
print(json.dumps({"comments": [{"author": {"login": "bot"}, "body": b} for b in sys.argv[1:]]}))' "$@" > "$STUB_DIR/read-comments.12"
}
go() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 bash "$GS/talos.sh" run --issue 9 --max-iterations 1 2>"$ERR")"; RC=$?; }
rev_order() { journal | grep -oE 'agent [a-z]+|vcs record-attempt 9 [a-z]+ --pr 12|label-pr 12 --remove pipeline:blocked' | tr '\n' '>' | sed 's/>$//'; }
attempts() { journal | grep -c '^vcs record-attempt '; }
prompt() { cat "$STUB_DIR/developer.prompt" 2>/dev/null; }

QA_C="$(said qa "**QA:** FAIL — 1 test criteria FAIL (1 flaky)

$FL1")"
Q_QA="Design decision needed: qa blocked PR #12 on flaky AC1. Re-run QA, or fix the test?

Flaky lines:
$FL1

$REPLY_LINE

<!-- talos:needs-owner -->"
FIX="Fix the test in this PR: poll ListIDPLinks for up to 5 s before asserting."

# AC5: the fix reply goes to one qa fix round.
owner_fixture answered
comments_json "$QA_C" "$Q_QA" "$FIX"
go
assert_eq_ctx "vcs record-attempt 9 qa --pr 12>label-pr 12 --remove pipeline:blocked>agent developer" "$(rev_order)" \
  "AC5 a fix reply runs gate fix-round 9 qa --pr 12, then the developer" "$OUT $(tail -n 5 "$ERR")"
assert_eq "1" "$(attempts)" "AC5 the gate ran once"
assert_eq "1" "$(devs)" "AC5 one developer fix-round dispatch"
assert_not_contains "$OUT" "state-unavailable" "AC5 the run does not stop reason=state-unavailable"

# AC6: the developer's prior stage summary, each body in its own block.
cat > "$SANDBOX/skel.py" <<'TALOS_skelpy1242Hb5Tz9Wc'
import re, sys
lines = open(sys.argv[1], encoding="utf-8").read().split("\n")
BEGIN = re.compile(r"BEGIN_DATA_([A-Za-z0-9]{16,})")
def stop(word):
    print(word)
    sys.exit(0)
start = next((i for i, l in enumerate(lines) if l.startswith("Prior stage summary:")), None)
if start is None:
    stop("no-summary-line")
outer = BEGIN.fullmatch(lines[start + 1])
if not outer or "END_DATA_" + outer.group(1) not in lines[start + 2:]:
    stop("no-outer-block")
inner = lines[start + 2:lines.index("END_DATA_" + outer.group(1), start + 2)]
i = k = 0
while i < len(inner):
    m = BEGIN.fullmatch(inner[i])
    if not m:
        print(inner[i])
        i += 1
        continue
    if m.group(1) == outer.group(1) or "END_DATA_" + m.group(1) not in inner[i + 1:]:
        stop("bad-inner-block")
    j = inner.index("END_DATA_" + m.group(1), i + 1)
    k += 1
    open("%s.%d" % (sys.argv[2], k), "w", encoding="utf-8").write("\n".join(inner[i + 1:j]))
    print("[block %d]" % k)
    i = j + 1
TALOS_skelpy1242Hb5Tz9Wc
skel() { rm -f "$1".*; python3 -I "$SANDBOX/skel.py" "$STUB_DIR/developer.prompt" "$1" 2>&1; }
block() { cat "$SANDBOX/b.$1" 2>/dev/null; }
assert_eq "qa findings:
[block 1]

The owner answered the design question:
[block 2]" "$(skel "$SANDBOX/b")" "AC6 a qa findings block, then the owner's reply, each in its own delimiter block"
assert_eq "$FL1" "$(block 1)" "AC6 the qa findings block holds the question's flaky lines"
assert_eq "$FIX" "$(block 2)" "AC6 the reply block holds the owner's reply"

# AC5: a reply whose first word only begins with `rerun` is a fix reply: it goes
# to the developer, not back to QA.
NOT_RERUN="Rerunning won't help; fix the wait in the test"
owner_fixture answered
comments_json "$QA_C" "$Q_QA" "$NOT_RERUN"
go
assert_eq_ctx "vcs record-attempt 9 qa --pr 12>label-pr 12 --remove pipeline:blocked>agent developer" "$(rev_order)" \
  "AC5 reply [$NOT_RERUN]: a fix reply, gate fix-round 9 qa --pr 12 then the developer" "$OUT $(tail -n 5 "$ERR")"
assert_eq "1" "$(devs)" "AC5 reply [$NOT_RERUN]: one developer fix-round dispatch"
assert_contains "$(prompt)" "$NOT_RERUN" "AC5 reply [$NOT_RERUN]: the reply is in the developer's summary"

# AC7: a re-run reply sends the PR back to QA unchanged: the first word is
# re-run or rerun, then end of line, whitespace or punctuation.
for reply in 'Re-run' '`rerun` please' 'Rerun.' 'rerun please'; do
  owner_fixture answered
  comments_json "$QA_C" "$Q_QA" "$reply"
  go
  assert_eq_ctx "0" "$(attempts)" "AC7 reply [$reply]: no gate, no attempt recorded" "$OUT $(tail -n 5 "$ERR")"
  assert_eq "0" "$(devs)" "AC7 reply [$reply]: no developer"
  assert_contains "$(journal)" "vcs label-pr 12 --remove pipeline:blocked" "AC7 reply [$reply]: pipeline:blocked removed from PR 12"
  assert_contains "$(journal)" "vcs label-pr 12 --remove pipeline:needs-owner" "AC7 reply [$reply]: pipeline:needs-owner removed from PR 12"
  assert_contains "$(journal)" "vcs label-issue 9 --remove pipeline:blocked" "AC7 reply [$reply]: pipeline:blocked removed from issue 9"
  assert_eq "0" "$(grep -c '^issue=9 ' "$LEASE" 2>/dev/null || true)" "AC7 reply [$reply]: issue 9's lease is released"
  assert_eq "stop reason=iterations-exhausted max=1" "$(grep '^stop ' <<<"$OUT")" "AC7 reply [$reply]: the run goes on to its next pass"
done

# AC8 / AC9: gate fix-round qa and pipeline:needs-owner. The run's answered
# route names the PR in TALOS_GATE_OWNER_PR (AC5 shows the run path removes the
# label); without it a qa gate reads no comments, as test-talos-gate.sh pins.
gate() { OUT="$(TALOS_GATE_OWNER_PR="${1-12}" TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 bash "$GS/talos.sh" gate fix-round 9 qa --pr 12 2>"$ERR")"; RC=$?; }
owner_fixture answered
comments_json "$QA_C" "$Q_QA" "$FIX"
go
assert_contains "$(journal)" "vcs label-pr 12 --remove pipeline:needs-owner" "AC8 the run's fix round: its gate fix-round 9 qa --pr 12 removes pipeline:needs-owner"
owner_fixture answered
comments_json "$QA_C" "$Q_QA" "$FIX"
gate
assert_eq_ctx "verdict=redispatch" "$(head -n 1 <<<"$OUT")" "AC8 the qa gate redispatches" "$OUT $(tail -n 5 "$ERR")"
assert_contains "$(journal)" "vcs label-pr 12 --remove pipeline:needs-owner" "AC8 an answered owner question: the qa gate removes pipeline:needs-owner"
assert_contains "$(journal)" "vcs label-pr 12 --remove pipeline:blocked" "AC8 ... beside the pipeline:blocked removal"

for hint in 12 ''; do
  owner_fixture none
  comments_json "$QA_C"
  gate "$hint"
  assert_eq "verdict=redispatch" "$(head -n 1 <<<"$OUT")" "AC9 the qa gate redispatches (hint [$hint])"
  assert_not_contains "$(journal)" "pipeline:needs-owner" "AC9 no owner question: no pipeline:needs-owner removal (hint [$hint])"
  assert_contains "$(journal)" "vcs label-pr 12 --remove pipeline:blocked" "AC9 ... the pipeline:blocked removal is today's (hint [$hint])"
done
owner_fixture answered
comments_json "$QA_C" "$Q_QA" "$FIX"
gate ''
assert_eq "record-attempt label-pr label-issue" "$(journal | sed -n 's/^vcs \([a-z-]*\).*/\1/p' | tr '\n' ' ' | sed 's/ $//')" \
  "AC9 without the run's hint the qa gate's calls are today's (no comment read, no needs-owner removal)"

# AC10: an answered reviewer question is the reviewer's round, as before.
REV="**Review:** CHANGES — 1 finding

- [Important] scripts/x.sh:12 — asserts nothing (the-reviewer-marker)"
Q_REV="Design decision needed: reviewer blocked PR #12 on scripts/x.sh in 2 rounds running. Which design should the next fix round implement?

<!-- talos:needs-owner -->"
owner_fixture answered
comments_json "$(said reviewer "$REV")" "$Q_REV" "Use the second design."
go
assert_eq_ctx "vcs record-attempt 9 reviewer --pr 12>label-pr 12 --remove pipeline:blocked>agent developer" "$(rev_order)" \
  "AC10 an answered reviewer question runs the reviewer's fix round" "$OUT $(tail -n 5 "$ERR")"
assert_contains "$(prompt)" "reviewer findings:" "AC10 the summary has the reviewer's findings block"
assert_contains "$(prompt)" "(the-reviewer-marker)" "AC10 ... with the reviewer's findings"
assert_contains "$(prompt)" "The owner answered the design question:" "AC10 ... and the owner's reply lead"
assert_contains "$(prompt)" "Use the second design." "AC10 ... and the reply"

QA_RED="$(said qa '**QA:** FAIL — CI red on linux-arm64')"
ASK_RED="Design decision needed: qa blocked PR #12 on red CI.

<!-- talos:needs-owner -->"
owner_fixture answered
comments_json "$QA_RED" "$ASK_RED" "Fix the ARM fixture."
go
assert_eq_ctx "vcs record-attempt 9 qa --pr 12>label-pr 12 --remove pipeline:blocked>agent developer" "$(rev_order)" \
  "answered QA failure goes directly to one gated developer round" "$OUT $(cat "$ERR")"
assert_contains "$(prompt)" "CI red on linux-arm64" "QA report reaches the developer"
assert_contains "$(prompt)" "Fix the ARM fixture." "owner answer reaches the developer"
owner_fixture answered
comments_json "$QA_RED" "$ASK_RED" "Fix the ARM fixture."
printf 'echo "max_fix_attempts" >&2; exit 1\n' > "$STUB_DIR/hook.record-attempt"
go
assert_contains "$OUT" "reason=max-fix-attempts" "owner reply cannot override attempt limits"
assert_eq 0 "$(devs)" "no developer after a refused attempt"
for latest in "$(said qa '**QA:** PASS
**QA:** FAIL — quoted')" "$(said qa 'no verdict')"; do
  owner_fixture answered
  comments_json "$QA_RED" "$latest" "$ASK_RED" "Fix the ARM fixture."
  go
  assert_contains "$OUT" "pr=12 issue=9 detail=owner-finding-unavailable" "no finding names the affected PR"
  assert_eq 0 "$(attempts)" "no stale QA attempt"
done

owner_fixture answered
printf 1 > "$STUB_DIR/read-comments.12.rc"
go
assert_contains "$OUT" "pr=12 issue=9 detail=comments-unreadable" "distinguish provider failure from an absent finding"
assert_eq 0 "$(attempts)" "unreadable owner evidence cannot spend a round"

# AC11: an unanswered qa question waits for the owner.
for state in unanswered none; do
  owner_fixture "$state"
  comments_json "$QA_C" "$Q_QA"
  go
  assert_eq_ctx "0" "$(attempts)" "AC11 an unanswered qa question ($state owner entry): no gate" "$OUT $(tail -n 5 "$ERR")"
  assert_eq "0" "$(devs)" "AC11 an unanswered qa question ($state owner entry): no developer"
done

finish
