#!/usr/bin/env bash
# test-design-reply-fix-round.sh -- the owner's reply to a `Design decision needed`
# question reaches the developer's fix-round prompt, as data, next to the blocking
# findings; an untrusted author's reply never does (#1424).
# The scaffolding of test-prior-summary-delimit-1178.sh: `talos.sh run --issue 9`
# on stubbed providers. No GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
unset TALOS_RUN_PID TALOS_LEASE_PID
ERR="$SANDBOX/stderr"

GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
mkdir -p "$SANDBOX/templates/prompts"
cp -R "$TALOS_ROOT/templates/prompts/." "$SANDBOX/templates/prompts/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ -f "$d/hook.$key" ]; then . "$d/hook.$key"; fi
if [ "$key" = "list-prs" ]; then printf "[]"; exit 0; fi
if [ "$key" = "list-needs-owner" ]; then printf "[]"; exit 0; fi
if [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > "$d/notify.stdin"; fi
a1="${2:-}"
if [ -f "$d/$key.$a1.out" ]; then cat "$d/$key.$a1.out"
elif [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"
elif [ -f "$d/$key" ]; then cat "$d/$key"; fi
exit 0
'
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh; do
  printf '%s' "$STUB_BODY" > "$GS/$s"
done

cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagentWq7mZk2Lx'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
if [ -f "$d/message.$role" ]; then cat "$d/message.$role"; fi
cnt="$(grep -c "^agent $role\$" "$d/journal")"
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; fi
exit 0
TALOS_stubagentWq7mZk2Lx

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusHd4pRs9Nv'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
exit 0
TALOS_stubstatusHd4pRs9Nv

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
prompt() { cat "$STUB_DIR/developer.prompt" 2>/dev/null; }
# first_agent: the role of the first stage the run dispatched.
first_agent() { journal | sed -n 's/^agent //p' | head -n 1; }
# line_of <exact line>: the number of the first developer-prompt line equal to it.
line_of() { prompt | grep -nxF -- "$1" | head -n 1 | cut -d: -f1; }

# fixture: a PR (12, issue 9) at collect stage $2, no PR-side state but its
# comments; a fix round that pushes a new head and records its prompt.
# $1 = `answered` (an owner-flagged PR with a reply) or `none`.
fixture() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE"; rm -rf "${LEASE:?}.lock.d"
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$PIPELINE_CONFIG"
  if [ "$1" = none ]; then
    printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[["PR",12]],"queued":[],"held":[],"owners":[],"capped":[]}' "$2" > "$STUB_DIR/collect.json"
  else
    printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":true,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[["PR",12]],"queued":[],"held":[],"owners":[{"n":12,"status":"answered","question":"Which design?"}],"capped":[]}' "$2" > "$STUB_DIR/collect.json"
  fi
  printf '{"number": 9, "title": "t", "labels": [], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.9"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'https://github.com/acme/widget/pull/12\nfixed the findings\n' > "$STUB_DIR/message.developer"
  cat > "$STUB_DIR/hook.developer.1" <<'HOOK'
cp "$d/agent.stdin" "$d/developer.prompt"
printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"
HOOK
}

# said <role> <body>: that role's stage comment (header, blank line, body).
said() { printf '**Agent:** %s (talos)\n\n%s' "$1" "$2"; }
# comments_json <login> <body>...: the PR's read-comments answer, one comment
# per body, all by <login>.
comments_json() {
  python3 -I -c 'import json, sys
print(json.dumps({"comments": [{"author": {"login": sys.argv[1]}, "body": b} for b in sys.argv[2:]]}))' "$@" > "$STUB_DIR/read-comments.12"
}
go() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 bash "$GS/talos.sh" run --issue 9 --max-iterations 1 2>"$ERR")"; RC=$?; }

REV="**Review:** CHANGES — 1 finding

- [Important] scripts/x.sh:12 — asserts nothing (the-reviewer-marker)"
Q_REV="Design decision needed: reviewer blocked PR #12 on scripts/x.sh in 2 rounds running. Which design should the next fix round implement?

<!-- talos:needs-owner -->"
REPLY="Use the second design: keep the parser (the-owner-reply)."

# AC1: a PR left blocked whose question has a trusted reply: the developer's
# prompt holds the findings, then the reply
fixture none blocked
comments_json bot "$(said reviewer "$REV")" "$Q_REV" "$REPLY"
go
assert_eq developer "$(first_agent)" "AC1 the round is the developer's"
assert_contains "$(prompt)" "(the-reviewer-marker)" "AC1 the prompt holds the blocking findings"
assert_contains "$(prompt)" "$REPLY" "AC1 the prompt holds the owner's reply"
a="$(line_of "reviewer findings:")"; b="$(line_of "The owner answered the design question:")"; c="$(line_of "$REPLY")"
assert_eq "ok" "$({ [ -n "$a" ] && [ -n "$b" ] && [ -n "$c" ] && [ "$a" -lt "$b" ] && [ "$b" -lt "$c" ]; } && echo ok || echo "$a $b $c")" "AC1 findings, then the reply"

# AC2: an owner-flagged PR whose question has its reply, at any stage on the
# unchanged head: the developer goes first, not the stage that blocked
for st in blocked review; do
  fixture answered "$st"
  comments_json bot "$(said reviewer "$REV")" "$Q_REV" "$REPLY"
  go
  assert_eq developer "$(first_agent)" "AC2 stage $st: the first dispatch is the developer"
  assert_contains "$(prompt)" "$REPLY" "AC2 stage $st: the prompt holds the reply"
done

# AC3: a reply from an untrusted author is never put in a prompt
fixture none blocked
printf 'owner' > "$STUB_DIR/current-user"
python3 -I -c 'import json, sys
cs = [("owner", sys.argv[1]), ("owner", sys.argv[2]), ("stranger", sys.argv[3])]
print(json.dumps({"comments": [{"author": {"login": a}, "body": b} for a, b in cs]}))' \
  "$(said reviewer "$REV")" "$Q_REV" "$REPLY" > "$STUB_DIR/read-comments.12"
go
assert_not_contains "$(prompt)" "the-owner-reply" "AC3 an untrusted reply is not in the prompt"

# AC4: a fix round with no design question gets the prompt it got before
fixture none blocked
comments_json bot "$(said reviewer "$REV")"
go
assert_contains "$(prompt)" "(the-reviewer-marker)" "AC4 the findings are in the prompt"
assert_not_contains "$(prompt)" "The owner answered the design question:" "AC4 no reply block without a question"

finish
