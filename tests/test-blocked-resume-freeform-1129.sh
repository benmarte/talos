#!/usr/bin/env bash
# test-blocked-resume-freeform-1129.sh -- a review-blocked PR resumes from any
# review role's free-form finding, and an untargeted `next` passes over a
# blocked PR (#1129).
#
# AC1-AC5 drive `talos.sh run --issue 9` on stubbed providers (the scaffolding of
# test-blocked-template-resume.sh); AC6-AC8 drive untargeted `talos.sh next`
# (the collect fixture shape of test-next-pr-side-lease-1133.sh). No GitHub
# write, no LLM call.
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

cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagentWq3mZt8Lc'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
if [ -f "$d/message.$role" ]; then cat "$d/message.$role"; fi
cnt="$(grep -c "^agent $role\$" "$d/journal")"
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; fi
exit 0
TALOS_stubagentWq3mZt8Lc

cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatusKd9pRx2Vn'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
exit 0
TALOS_stubstatusKd9pRx2Vn

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
rev_order() { grep -oE 'agent [a-z]+|vcs record-attempt 9 [a-z]+ --pr 12|label-pr 12 --remove pipeline:blocked' "$STUB_DIR/journal" | tr '\n' '>' | sed 's/>$//'; }
dev_count() { journal | grep -c '^agent developer$'; }
# resumed <role>: the order a resumed fix round for <role> journals.
resumed() { printf 'vcs record-attempt 9 %s --pr 12>label-pr 12 --remove pipeline:blocked>agent developer' "$1"; }
prompt() { cat "$STUB_DIR/developer.prompt" 2>/dev/null; }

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
FINDING="- [Important] scripts/x.sh:12 — asserts nothing (the-blocked-finding)"
# takes <label> <role>: the last `go` ran the fix round for <role>.
takes() { assert_eq_ctx "$(resumed "$2")" "$(rev_order)" "$1" "$OUT $(cat "$ERR")"; }
# stays <label>: the last `go` dispatched no developer and ended on the wait.
stays() {
  assert_eq "0" "$(dev_count)" "$1: no developer dispatch"
  assert_contains "$OUT" "action=wait reason=blocked" "$1: the run ends on the blocked wait"
}

# ── AC1: the free-form "changes needed" verdict, heading and bold ─────────────
blocked_fixture
comments_json "$(said reviewer "## Review: changes needed (draft review, 2 findings)

$FINDING")"
go
takes "AC1 a '## Review: changes needed' heading resumes to the reviewer fix round" reviewer
assert_contains "$(prompt)" "(the-blocked-finding)" "AC1 the developer prompt holds the finding text"
blocked_fixture
comments_json "$(said reviewer "**Review: changes needed**

$FINDING")"
go
takes "AC1 a bold '**Review: changes needed**' resumes to the reviewer fix round" reviewer
blocked_fixture
comments_json "$(said reviewer "## Review: Changes Needed

$FINDING")"
go
takes "AC1 'Changes Needed' counts in any case" reviewer

# ── AC2: the bare final-message verdict line ──────────────────────────────────
blocked_fixture
comments_json "$(said adversarial "FINDINGS: 2
$FINDING")"
go
takes "AC2 a bare 'FINDINGS: 2' line resumes to the adversarial fix round" adversarial
blocked_fixture
comments_json "$(said reviewer "Draft review of the head.

CHANGES: 1
$FINDING")"
go
takes "AC2 a bare 'CHANGES: 1' line resumes to the reviewer fix round" reviewer
blocked_fixture
comments_json "$(said security "FINDINGS: 0")"
go
stays "AC2 a bare 'FINDINGS: 0' line"

# ── AC3: not only the last stage comment ──────────────────────────────────────
blocked_fixture
comments_json "$(said reviewer "**Review:** CHANGES — 1 finding

$FINDING")" "$(said adversarial "A free-form note on the head, no verdict line.")"
go
takes "AC3 a later adversarial note does not hide the reviewer finding" reviewer
assert_contains "$(prompt)" "(the-blocked-finding)" "AC3 the developer prompt holds the reviewer finding text"
blocked_fixture
comments_json "$(said reviewer "**Review:** CHANGES — 1 finding")" \
  "$(said security "**Security:** FINDINGS — 1 finding

$FINDING")" "$(said adversarial "A free-form note.")"
go
takes "AC3 the first review role with a finding, in reviewer, security, adversarial order, wins" reviewer

# ── AC4: a role's newer APPROVED comment supersedes its finding ───────────────
blocked_fixture
comments_json "$(said reviewer "**Review:** CHANGES — 1 finding

$FINDING")" "$(said reviewer "**Review:** APPROVED — fixed")"
go
stays "AC4 a reviewer CHANGES then APPROVED"

# ── AC5: a finding another role's stage already followed is not resurrected ───
blocked_fixture
comments_json "$(said reviewer "**Review:** CHANGES — 1 finding

$FINDING")" "$(said developer "Fixed the finding and pushed.")"
go
stays "AC5 a finding followed by a developer stage comment"

# ── next fixture: collect and verb stubs ──────────────────────────────────────
NGS="$SANDBOX/ngs"
mkdir -p "$NGS"
cp "$TALOS_ROOT"/scripts/* "$NGS/"
cp "$GS/pipeline-status-file.sh" "$NGS/"
cat > "$NGS/pipeline-vcs.sh" <<'TALOS_stubvcsPz6hNc4Ym'
#!/usr/bin/env bash
# Verb-level provider stub: $STUB_DIR/<verb>.<arg>.json, else no output (an
# issue always reads: a provider never answers view-issue with nothing).
FX="${STUB_DIR:?}"
if [ -f "$FX/$1.${2:-}.json" ]; then cat "$FX/$1.${2:-}.json"
elif [ "$1" = view-issue ]; then echo '{"body": ""}'; fi
exit 0
TALOS_stubvcsPz6hNc4Ym
printf '#!/usr/bin/env bash\nexit 0\n' > "$NGS/pipeline-budget.sh"

next_reset() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE"; rm -rf "${LEASE:?}.lock.d"
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 2}, "roles": {"validator": true, "pm": true}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$PIPELINE_CONFIG"
}
issue() {  # $1 = number, $2 = label
  printf '{"number": %s, "title": "issue %s", "labels": [{"name": "%s"}], "body": ""}' "$1" "$1" "$2" \
    > "$STUB_DIR/view-issue.$1.json"
}
pr() {  # $1 = PR, $2 = issue, $3 = stage
  printf '{"n": %s, "issue": %s, "head": "a4f9", "owner": false, "stage": "%s"}' "$1" "$2" "$3"
}
open_state() {  # $1 = prs (comma-joined), $2 = queued, $3 = inflight; PR 12 is blocked-listed
  printf '{"prs": [%s], "pr_total": 0, "ignored": 0, "blocked": [["PR", 12]], "queued": [%s], "held": [], "owners": [], "inflight": [%s], "capped": []}' \
    "$1" "${2:-}" "${3:-}" > "$STUB_DIR/collect.json"
}
nx() { OUT="$(TALOS_NOW=1000000 bash "$NGS/talos.sh" next 2>"$ERR")"; }
action() { grep -E '^(action|stop)' <<<"$OUT"; }
check() { assert_eq_ctx "$1" "$(action)" "$2" "$(cat "$ERR")"; }

# ── AC6: a blocked PR is passed over for the next PR ──────────────────────────
next_reset
open_state "$(pr 12 9 blocked), $(pr 14 11 qa)"
nx
check "action=dispatch stage=qa pr=14 issue=11" "AC6 a blocked lower PR is passed over for the higher PR"
# summary <stage of PR 14>: the `next:` line of `state --summary` on that state.
summary() {
  next_reset
  open_state "$(pr 12 9 blocked), $(pr 14 11 "$1")"
  OUT="$(TALOS_NOW=1000000 bash "$NGS/talos.sh" state --summary 2>"$ERR")"
  grep '^where=next:' <<<"$OUT"
}
assert_eq_ctx "where=next: dispatch qa on PR #14 (#11)" "$(summary qa)" "AC6 the summary names the PR its dispatch is of" "$(cat "$ERR")"
assert_eq_ctx "where=next: merge PR #14 (#11)" "$(summary merge)" "AC6 the summary names the PR its merge is of" "$(cat "$ERR")"

# ── AC7: ... and for an in-flight issue ───────────────────────────────────────
next_reset
issue 21 pipeline:dev
open_state "$(pr 12 9 blocked)" "" 21
nx
check "action=dispatch stage=developer issue=21" "AC7 with only a blocked PR the in-flight issue is dispatched"

# ── AC8: the blocked PR holds no ready issue (#1166) ──────────────────────────
next_reset
issue 81 pipeline:ready
open_state "$(pr 12 9 blocked)" 81
nx
check "action=dispatch stage=validator issue=81" "AC8 with only a blocked PR the ready issue is dispatched"

finish
