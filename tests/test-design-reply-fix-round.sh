#!/usr/bin/env bash
# test-design-reply-fix-round.sh -- the owner's reply to a `Design decision needed`
# question reaches the developer's fix-round prompt, as data, next to the blocking
# findings; an untrusted author's reply never does (#1424). `talos.sh run --issue 9`
# on stubbed providers (the scaffolding of test-prior-summary-delimit-1178.sh).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"; unset TALOS_RUN_PID TALOS_LEASE_PID
GS="$SANDBOX/gs"; STUB_DIR="$SANDBOX/stub"; export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates/prompts"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts/." "$SANDBOX/templates/prompts/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
case "$key" in list-prs | list-needs-owner | list-issues) printf "[]"; exit 0 ;; esac
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
a1="${2:-}"
if [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"; elif [ -f "$d/$key" ]; then cat "$d/$key"; fi
exit 0
'
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh; do
  printf '%s' "$STUB_BODY" > "$GS/$s"
done
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagentWq7mZk2Lx'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
cat > "$d/agent.stdin"
printf "agent %s\n" "$1" >> "$d/journal"
cat "$d/message.$1" 2>/dev/null
if [ "$1" = developer ]; then
  cp "$d/agent.stdin" "$d/developer.prompt"
  printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"
fi
exit 0
TALOS_stubagentWq7mZk2Lx
printf '#!/usr/bin/env bash\ncat "${STUB_DIR:?}/collect.json"\n' > "$GS/pipeline-status-file.sh"

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
prompt() { cat "$STUB_DIR/developer.prompt" 2>/dev/null; }
first_agent() { sed -n 's/^agent //p' "$STUB_DIR/journal" 2>/dev/null | head -n 1; }
said() { printf '**Agent:** %s (talos)\n\n%s' "$1" "$2"; }

# fixture <owner true|false> <stage>: PR 12 of issue 9; the next fix round pushes a new head.
fixture() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE"; rm -rf "${LEASE:?}.lock.d"
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' > "$PIPELINE_CONFIG"
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":%s,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[["PR",12]],"queued":[],"held":[],"owners":[{"n":12,"status":"answered","question":"Which design?"}],"capped":[]}' "$1" "$2" > "$STUB_DIR/collect.json"
  printf '{"number": 9, "title": "t", "labels": [], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.9"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'https://github.com/acme/widget/pull/12\nfixed\n' > "$STUB_DIR/message.developer"
}
# comments <login of the reply> <body>...: the findings and the question are by `owner`.
comments() {
  python3 -I -c 'import json, sys
a = sys.argv[2:]
print(json.dumps({"comments": [{"author": {"login": "owner" if i < len(a) - 1 else sys.argv[1]}, "body": b} for i, b in enumerate(a)]}))' "$@" > "$STUB_DIR/read-comments.12"
}
# comments_by <login> <body> ...: explicit author per comment.
comments_by() {
  python3 -I -c 'import json, sys
a = sys.argv[1:]
print(json.dumps({"comments": [{"author": {"login": a[i]}, "body": a[i + 1]} for i in range(0, len(a), 2)]}))' "$@" > "$STUB_DIR/read-comments.12"
}
go() { TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 bash "$GS/talos.sh" run --issue 9 --max-iterations 1 > /dev/null 2>&1; }

REV="$(said reviewer "**Review:** CHANGES — 1 finding

- [Important] scripts/x.sh:12 — asserts nothing (the-reviewer-marker)")"
Q="Design decision needed: reviewer blocked PR #12 on scripts/x.sh in 2 rounds running. Which design should the next fix round implement?

<!-- talos:needs-owner -->"
REPLY="Use the second design: keep the parser (the-owner-reply)."

# AC1: a PR left blocked whose question has a trusted reply: the prompt holds the findings, then the reply
fixture false blocked; comments owner "$REV" "$Q" "$REPLY"; go
assert_eq developer "$(first_agent)" "AC1 the round is the developer's"
assert_contains "$(prompt)" "(the-reviewer-marker)" "AC1 the prompt holds the blocking findings"
assert_contains "$(prompt)" "$REPLY" "AC1 the prompt holds the owner's reply"
assert_eq "findings reply" "$(prompt | grep -oE 'the-reviewer-marker|the-owner-reply' | sed 's/the-reviewer-marker/findings/; s/the-owner-reply/reply/' | tr '\n' ' ' | sed 's/ $//')" "AC1 the findings come before the reply"

# AC2: an owner-flagged PR whose question has its reply, head unchanged: the developer goes first
for st in blocked review; do
  fixture true "$st"; comments owner "$REV" "$Q" "$REPLY"; go
  assert_eq developer "$(first_agent)" "AC2 stage $st: the first dispatch is the developer"
  assert_contains "$(prompt)" "$REPLY" "AC2 stage $st: the prompt holds the reply"
done

# AC3: trust is enforced; a stranger's comment after the question is never put in a prompt,
# while the owner's reply after it still is (so the developer ran and the check can fail)
fixture false blocked; printf 'owner' > "$STUB_DIR/current-user"
comments_by owner "$REV" owner "$Q" stranger "the-stranger-text" owner "$REPLY"; go
assert_eq developer "$(first_agent)" "AC3 the round is the developer's"
assert_contains "$(prompt)" "$REPLY" "AC3 the trusted reply is in the prompt"
assert_not_contains "$(prompt)" "the-stranger-text" "AC3 an untrusted reply is not in the prompt"

# AC4: a fix round with no design question gets the prompt it got before
fixture false blocked; comments owner "$REV"; go
assert_contains "$(prompt)" "(the-reviewer-marker)" "AC4 the findings are in the prompt"
assert_not_contains "$(prompt)" "The owner answered the design question:" "AC4 no reply block without a question"
finish
