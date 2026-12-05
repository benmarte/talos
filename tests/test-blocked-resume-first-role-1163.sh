#!/usr/bin/env bash
# test-blocked-resume-first-role-1163.sh -- a blocked-PR resume gates on the
# first review role with findings, in reviewer, security, adversarial order, as
# the draft batch does, and hands the developer every such role's findings
# (#1163).
#
# Drives `talos.sh run --issue 9` on stubbed providers (the scaffolding of
# test-blocked-resume-freeform-1129.sh). No GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
unset TALOS_RUN_PID TALOS_LEASE_PID
ERR="$SANDBOX/stderr"

# ── run fixture: a copied scripts dir with stubbed providers ──────────────────
# <key> is the verb of pipeline-vcs.sh, else the script's name;
# $STUB_DIR/<key>.{out,err,rc} is what it answers (rc 0 by default).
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

cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagentHn4vRt7Qp'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
if [ -f "$d/message.$role" ]; then cat "$d/message.$role"; fi
cnt="$(grep -c "^agent $role\$" "$d/journal")"
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; fi
exit 0
TALOS_stubagentHn4vRt7Qp

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusBw8mKc3Yf'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
exit 0
TALOS_stubstatusBw8mKc3Yf

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
rev_order() { grep -oE 'agent [a-z]+|vcs record-attempt 9 [a-z]+ --pr 12|label-pr 12 --remove pipeline:blocked' "$STUB_DIR/journal" | tr '\n' '>' | sed 's/>$//'; }
# resumed <role>: the order a resumed fix round for <role> journals.
resumed() { printf 'vcs record-attempt 9 %s --pr 12>label-pr 12 --remove pipeline:blocked>agent developer' "$1"; }
prompt() { cat "$STUB_DIR/developer.prompt" 2>/dev/null; }
# line_of <text>: the line number of the first developer-prompt line holding it.
line_of() { prompt | grep -nF -- "$1" | head -n 1 | cut -d: -f1; }

# fixture: a PR (12, issue 9) at collect stage `blocked`, no PR-side state but
# its comments; a fix round that pushes a new head and records its prompt.
blocked_fixture() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE"; rm -rf "${LEASE:?}.lock.d"
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$PIPELINE_CONFIG"
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"blocked"}],"pr_total":1,"ignored":0,"blocked":[["PR",12]],"queued":[],"held":[],"owners":[],"capped":[]}' \
    > "$STUB_DIR/collect.json"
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
# comments_json <body>...: the PR's read-comments answer, one comment per body.
comments_json() {
  python3 -I -c 'import json, sys
print(json.dumps({"comments": [{"author": {"login": "bot"}, "body": b} for b in sys.argv[1:]]}))' "$@" > "$STUB_DIR/read-comments.12"
}
go() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=14000 bash "$GS/talos.sh" run --issue 9 --max-iterations 1 2>"$ERR")"; RC=$?; }
# takes <label> <role>: the last `go` ran the fix round for <role>.
takes() { assert_eq_ctx "$(resumed "$2")" "$(rev_order)" "$1" "$OUT $(cat "$ERR")"; }

REV="**Review:** CHANGES — 1 finding

- [Important] scripts/x.sh:12 — asserts nothing (the-reviewer-marker)"
SEC="**Security:** FINDINGS — 1 finding

- [High] scripts/y.sh:7 — unquoted input (the-security-marker)"
ADV="**Adversarial:** FINDINGS — 1 finding

- scripts/z.sh:3 — vacuous test (the-adversarial-marker)"

# ── AC1: the first role with findings names the round ─────────────────────────
blocked_fixture
comments_json "$(said reviewer "$REV")" "$(said security "$SEC")" \
  "$(said adversarial "A free-form note on the head, no verdict line.")"
go
takes "AC1 with reviewer and security findings the round is the reviewer's" reviewer

# ── AC3: every such role's findings reach the developer, in role order ────────
assert_contains "$(prompt)" "(the-reviewer-marker)" "AC3 the developer prompt holds the reviewer finding text"
assert_contains "$(prompt)" "(the-security-marker)" "AC3 the developer prompt holds the security finding text"
assert_not_contains "$(prompt)" "A free-form note on the head" "AC3 a role with no finding adds no block"
# The line numbers of: the reviewer header, its finding, the security header,
# its finding. A missing line leaves fewer than four numbers.
at="$(printf '%s\n' "$(line_of 'reviewer findings:')" "$(line_of '(the-reviewer-marker)')" \
  "$(line_of 'security findings:')" "$(line_of '(the-security-marker)')")"
assert_eq "4" "$(grep -c '^[0-9]' <<<"$at")" "AC3 each finding has its own '<role> findings:' line"
assert_eq "$(sort -n <<<"$at")" "$at" "AC3 the reviewer block comes before the security block"

# ── AC2: no reviewer comment, so security is first ────────────────────────────
blocked_fixture
comments_json "$(said security "$SEC")" "$(said adversarial "$ADV")"
go
takes "AC2 with security and adversarial findings the round is security's" security

# ── AC4: a role's newer approval replaces its own finding ─────────────────────
blocked_fixture
comments_json "$(said reviewer "$REV")" "$(said reviewer "**Review:** APPROVED — fixed")" \
  "$(said security "$SEC")"
go
takes "AC4 a reviewer CHANGES then APPROVED leaves the round to security" security
assert_not_contains "$(prompt)" "(the-reviewer-marker)" "AC4 the replaced reviewer finding is not handed over"

finish
