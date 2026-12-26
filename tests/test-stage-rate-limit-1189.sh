#!/usr/bin/env bash
# A stage blocked only by the provider's rate limit is a wait (#1189).
#   AC1  QA `BLOCKED: environment: rate-limited reset=<epoch>`: the run's
#        rate-limited wait, no pipeline:blocked label, the lease released
#   AC2  ... also with the marker on a line of its own below the BLOCKED: line
#   AC3  ... and for developer, reviewer, security, docs and adversarial
#   AC4  their prompts and QA's name exit 7 and that ending
#   AC5  a QA environment block without the marker is the #751 stop (same) —
#        since #1540 it is dispatched once more first; the stop is unchanged
#   AC6  a reviewer block that is not an environment block is the #580 stop,
#        dispatched once (same)
# AC3 also holds a developer fix round: the next run goes back to the developer
# while the head is unchanged, and a first-round developer that had already
# opened its PR keeps that PR's bookkeeping and red check before the wait.
# AC7 is prose. `talos.sh run` is driven on stubs, as
# tests/test-qa-environment-751.sh does. No GitHub call, no LLM call.
# #1540 reuses ids AC3, AC4 and AC7 below for its environment re-dispatch: a
# stage that ends with an environment block (no rate marker) is dispatched once
# more in the same run; a second block ends the run on the environment stop;
# the rate marker keeps precedence.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1189Qw7Rm'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > "$d/notify.stdin"; fi
a1="${2:-}"
if [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"; elif [ -f "$d/$key.out" ]; then cat "$d/$key.out"; fi
rc=0
if [ -f "$d/$key.$a1.rc" ]; then rc="$(cat "$d/$key.$a1.rc")"; elif [ -f "$d/$key.rc" ]; then rc="$(cat "$d/$key.rc")"; fi
exit "$rc"
TALOS_stubbody1189Qw7Rm
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagent1189Hn4Vx'
#!/usr/bin/env bash
# #1169/#1183: the driver pins a judging role's profile before dispatch; the
# read is not a stage dispatch and must not appear in the agent journal.
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${STUB_DIR:?}"
cat > "$d/agent.stdin"
printf "agent %s\n" "$1" >> "$d/journal"
# #1540: message.<role>.<n> answers dispatch n (1-based) of that role; the
# plain message.<role> answers every dispatch when no per-dispatch file fits.
cnt="$(grep -c "^agent $1\$" "$d/journal")"
if [ -f "$d/message.$1.$cnt" ]; then cat "$d/message.$1.$cnt"; else cat "$d/message.$1" 2>/dev/null; fi
# A stage that pushes moves PR 12's head; hook.<role> is a snippet sourced here
# (a stage that opened a PR adds it to the issue's open list).
[ ! -f "$d/push.$1" ] || cp "$d/push.$1" "$d/pr-head.12"
if [ -f "$d/hook.$1" ]; then . "$d/hook.$1"; fi
exit 0
TALOS_stubagent1189Hn4Vx
# The red check is the only criteria call on these paths: journal it, pass it.
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1189Yp6Qs'
#!/usr/bin/env bash
printf "criteria %s\n" "$*" >> "${STUB_DIR:?}/journal"
exit 0
TALOS_stubcrit1189Yp6Qs
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1189Bk2Zp'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatus1189Bk2Zp
# The docs stage's two collaborators with a checkout: the worktree of the PR's
# branch is the sandbox itself.
cat > "$GS/pipeline-worktree.sh" <<'TALOS_stubwt1189Lc8Ty'
#!/usr/bin/env bash
[ "$1" = pr-worktree ] && printf '%s\n' "${SANDBOX:?}"
[ "$1" != handoff ] || exit 1
exit 0
TALOS_stubwt1189Lc8Ty
export SANDBOX

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
ERR="$SANDBOX/stderr"
NOW=12000
RESET=$((NOW + 120))
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }

# fixture ROLE MESSAGE -- issue 9 (and, past the developer, PR 12) at ROLE's
# stage; ROLE's agent answers MESSAGE.
fixture() {
  local role="$1" label=pipeline:review
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE" "${LEASE:?}.lock.d" "${SANDBOX:?}/.git/talos-fix-resume.12"
  printf '%s' '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "pm": false, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": false}, "comments": {"enabled": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$PIPELINE_CONFIG"
  if [ "$role" = developer ]; then
    label=pipeline:dev
    printf '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"inflight":[9],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  else
    printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' \
      "$role" > "$STUB_DIR/collect.json"
  fi
  printf '{"number": 9, "title": "t", "body": "- [ ] an item", "state": "open", "labels": [{"name": "%s"}], "comments": []}' \
    "$label" > "$STUB_DIR/view-issue.9"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'README.md\n' > "$STUB_DIR/pr-files.12"
  printf '%s\n' "$2" > "$STUB_DIR/message.$role"
}
rn() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=$NOW bash "$GS/talos.sh" run --issue 9 --max-iterations 1 2>"$ERR")"; RC=$?; }
stop_line() { printf '%s\n' "$OUT" | grep '^stop '; }

# assert_wait ID ROLE -- the run ended on the rate-limit wait and wrote no block.
assert_wait() {
  assert_contains "$(journal)" "agent $2" "$1 $2: the stage was dispatched" "$OUT $(cat "$ERR")"
  assert_eq "0" "$RC" "$1 $2: exit 0"
  assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "$1 $2: the rate-limited wait, to the reset" "$(cat "$ERR")"
  assert_not_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "$1 $2: the PR is not blocked"
  assert_not_contains "$(journal)" "vcs label-issue 9 --add pipeline:blocked" "$1 $2: the issue is not blocked"
  assert_not_contains "$(journal)" "hooks post_stage" "$1 $2: done did not run, so no attempt is recorded"
  assert_eq "0" "$(grep -c '^issue=9 ' "$LEASE" 2>/dev/null || true)" "$1 $2: the issue's lease is released"
}

# ── AC1: the marker ends the BLOCKED: line ───────────────────────────────────
fixture qa "BLOCKED: environment: rate-limited reset=$RESET"
rn
assert_wait AC1 qa
assert_not_contains "$OUT" "reason=environment" "AC1 qa: no environment stop"
assert_contains "$(cat "$ERR")" "BLOCKED: environment: rate-limited reset=$RESET" "AC1 qa: the stage's line is relayed"

# ── AC2: the marker on its own line ──────────────────────────────────────────
fixture qa "BLOCKED: environment: GitHub rate limit blocked the spec read

  rate-limited reset=$RESET  "
rn
assert_wait AC2 qa
assert_not_contains "$OUT" "reason=environment" "AC2 qa: no environment stop"

# ── AC3: every other role ────────────────────────────────────────────────────
for role in developer reviewer security docs adversarial; do
  fixture "$role" "BLOCKED: environment: rate-limited reset=$RESET"
  rn
  assert_wait AC3 "$role"
  assert_not_contains "$OUT" "reason=stage-blocked" "AC3 $role: no stage-blocked stop"
done

# ── AC3: a first-round developer whose PR already exists ─────────────────────
# The limit costs the report, not the work. Without the PR's bookkeeping the issue
# keeps pipeline:dev and the next run dispatches a second developer on finished
# work; without the red check the #747 criteria kinds are never looked at.
dev_opens_pr() {
  printf '%s\n' '{"number": 12, "state": "open", "title": "t", "headRefName": "x"}' > "$STUB_DIR/new-pr.9"
  printf 'cp "$d/new-pr.9" "$d/find-pr.9"\n' > "$STUB_DIR/hook.developer"
}
fixture developer "BLOCKED: environment: rate-limited reset=$RESET"
dev_opens_pr
rn
assert_eq "0" "$RC" "AC3 opened PR: exit 0"
assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "AC3 opened PR: the rate-limited wait" "$(cat "$ERR")"
assert_not_contains "$OUT" "reason=stage-blocked" "AC3 opened PR: no stage-blocked stop"
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC3 opened PR: neither the issue nor the PR is blocked"
assert_contains "$(journal)" "hooks post_stage developer developer 9 --pr 12 --verdict PR_OPENED" "AC3 opened PR: done recorded the PR the stage opened" "$(journal)"
assert_contains "$(journal)" "criteria red-check 9 " "AC3 opened PR: the #747 red check ran on that PR" "$(journal)"
assert_eq "0" "$(grep -c '^issue=9 ' "$LEASE" 2>/dev/null || true)" "AC3 opened PR: the issue's lease is released"

# No PR to show for it: the wait alone, nothing recorded.
fixture developer "BLOCKED: environment: rate-limited reset=$RESET"
rn
assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "AC3 no PR opened: the rate-limited wait" "$(cat "$ERR")"
assert_not_contains "$(journal)" "hooks post_stage" "AC3 no PR opened: nothing is recorded"
assert_not_contains "$(journal)" "criteria red-check" "AC3 no PR opened: no red check runs"

# An unreadable open-PR list proves nothing new (#656), so no PR is recorded.
fixture developer "BLOCKED: environment: rate-limited reset=$RESET"
dev_opens_pr
printf 'printf 1 > "$d/find-pr.9.rc"\n' >> "$STUB_DIR/hook.developer"
rn
assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "AC3 unreadable list: the rate-limited wait" "$(cat "$ERR")"
assert_not_contains "$(journal)" "hooks post_stage" "AC3 unreadable list: nothing is recorded for an unproven PR"
# An unreadable list is said, never taken for a list with no new PR in it.
assert_contains "$OUT" "warn reason=rate-wait-pr-unproven issue=9" "AC3 unreadable list: the unproven PR is warned about" "$(cat "$ERR")"

# ── AC3: a developer fix round that ends rate-limited is dispatched again ────
# The round's gate has unblocked the PR by then, so routing alone would send the
# unchanged head back to a review stage.
REC="$SANDBOX/.git/talos-fix-resume.12"
agents() { journal | grep '^agent ' | tr '\n' ' ' | sed 's/ $//'; }
pushed() { printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' > "$1"; }
# rate_limited_round -- the reviewer finds something and the fix round it starts
# ends on the rate limit; the journal is then cleared for the next run.
rate_limited_round() {
  fixture reviewer 'CHANGES: 1 findings
- [Important] README.md:1 -- the finding-marker-1189 is wrong'
  printf 'BLOCKED: environment: rate-limited reset=%s\n' "$RESET" > "$STUB_DIR/message.developer"
  rn
  assert_eq "agent reviewer agent developer" "$(agents)" "AC3 fix round: the finding started a fix round" "$OUT $(cat "$ERR")"
  assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "AC3 fix round: the rate-limited wait" "$(cat "$ERR")"
  assert_contains "$(journal)" "vcs record-attempt 9 reviewer --pr 12" "AC3 fix round: the gate recorded the round, keyed by stage and head"
  : > "$STUB_DIR/journal"
}

rate_limited_round
rn
assert_eq "agent developer" "$(agents)" "AC3 fix round: the next run dispatches the developer, no review stage" "$OUT $(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/agent.stdin")" "finding-marker-1189" "AC3 fix round: with the round's findings"
assert_contains "$(journal)" "vcs record-attempt 9 reviewer --pr 12" "AC3 fix round: through the same gate record, so the replay counts nothing"
assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "AC3 fix round: limited again, it waits again"
: > "$STUB_DIR/journal"
printf 'pushed the fix\n' > "$STUB_DIR/message.developer"
pushed "$STUB_DIR/push.developer"
rn
assert_eq "agent developer" "$(agents)" "AC3 fix round: a second wait still resumes the developer" "$OUT $(cat "$ERR")"
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC3 fix round: a pushed fix blocks nothing"
: > "$STUB_DIR/journal"
printf 'APPROVED\n' > "$STUB_DIR/message.reviewer"
rn
assert_eq "agent reviewer" "$(agents)" "AC3 fix round: once the fix is pushed, routing is normal again" "$OUT $(cat "$ERR")"

# In the draft window the same unchanged head can answer the draft wait instead:
# the developer goes first, and the PR is not marked ready.
rate_limited_round
printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' \
  > "$STUB_DIR/collect.json"
rn
assert_eq "agent developer" "$(agents)" "AC3 fix round: a draft wait on the unchanged head resumes the developer" "$OUT $(cat "$ERR")"
assert_not_contains "$(journal)" "vcs ready-pr" "AC3 fix round: nothing is marked ready first"

# A head someone else moved is a new head: it is routed as usual.
rate_limited_round
pushed "$STUB_DIR/pr-head.12"
printf 'APPROVED\n' > "$STUB_DIR/message.reviewer"
rn
assert_eq "agent reviewer" "$(agents)" "AC3 fix round: a moved head is reviewed" "$OUT $(cat "$ERR")"
assert_eq "no" "$([ -e "$REC" ] && echo yes || echo no)" "AC3 fix round: and the round's record is dropped"

fixture reviewer 'CHANGES: 1 finding
- [Important] README.md:1 -- recoverable-review'
printf 'exit 9\n' > "$STUB_DIR/hook.developer"
rn
assert_contains "$(cat "$REC" 2>/dev/null)" "recoverable-review" "a failed developer leaves the reserved brief intact"
rm -f "$STUB_DIR/hook.developer"
: > "$STUB_DIR/journal"
printf 'pushed the correction\n' > "$STUB_DIR/message.developer"
pushed "$STUB_DIR/push.developer"
rn
assert_eq "agent developer" "$(agents)" "the same head resumes the developer before review"
assert_contains "$(cat "$STUB_DIR/agent.stdin")" "recoverable-review" "interrupted round resumes the original report"
assert_eq no "$([ -e "$REC" ] && echo yes || echo no)" "the completed developer retires the checkpoint"

rate_limited_round
: > "$STUB_DIR/message.developer"
rn
assert_contains "$(cat "$ERR")" 'reason=decision-write' 'a zero-byte response cannot complete the developer round'
assert_contains "$(cat "$REC" 2>/dev/null)" 'finding-marker-1189' 'rejected bookkeeping retains the brief'
assert_not_contains "$OUT" 'fix-round-unchanged-head' 'rejected bookkeeping is not a completed round'

# ── AC4: the prompts ─────────────────────────────────────────────────────────
# Inline judging prompts pin the head via the gh stub, not the run's VCS stub.
export STUB_PR_HEAD_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
for role in qa developer reviewer security docs adversarial; do
  text="$(cd "$SANDBOX" && talos_prompt_text "$role" --issue 5 --pr 7)"
  rule="$(printf '%s\n' "$text" | grep 'exits 7')"
  assert_contains "$rule" "rate-limited" "AC4 $role prompt: the rule names exit 7 as the rate limit"
  assert_contains "$rule" 'BLOCKED: environment: rate-limited reset=<epoch>' "AC4 $role prompt: it gives the ending"
done

# ── AC5 / AC6: without the marker nothing changes ────────────────────────────
fixture qa 'BLOCKED: environment: verify.ready failed'
rn
assert_eq "stop reason=environment issue=9 pr=12" "$(stop_line)" "AC5 qa: the environment stop" "$(cat "$ERR")"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC5 qa: the PR is blocked"
assert_contains "$(journal)" "vcs label-issue 9 --add pipeline:blocked" "AC5 qa: the issue is blocked"

fixture reviewer 'BLOCKED: spec unreadable'
rn
assert_eq "stop reason=stage-blocked role=reviewer" "$(stop_line)" "AC6 reviewer: the stage-blocked stop" "$(cat "$ERR")"
assert_eq "agent reviewer" "$(agents)" "AC6 reviewer: a block that is not an environment block is dispatched once" "$OUT"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC6 reviewer: the PR is blocked"

# Only a BLOCKED: ending is read for the marker, and only a whole line or the
# BLOCKED: line's end counts: a quoted mention is not it.
fixture reviewer "BLOCKED: spec unreadable
the verb printed rate-limited reset=$RESET earlier"
rn
assert_eq "stop reason=stage-blocked role=reviewer" "$(stop_line)" "AC6 reviewer: a mention inside a later line is not the marker" "$(cat "$ERR")"

# ── #1540 AC3: an environment block is dispatched once more ──────────────────
# A refused verdict command is an environment fault, not a verdict: the driver
# dispatches the role once more in the same run. The refused answer is never
# recorded — done does not run for it, so no labels and no attempt.
fixture reviewer 'BLOCKED: environment: the approval command was refused by the shell'
printf 'APPROVED: clean\n' > "$STUB_DIR/message.reviewer.2"
rn
assert_eq "agent reviewer agent reviewer" "$(agents)" "AC3 reviewer: the refused dispatch is followed by a second dispatch" "$OUT $(cat "$ERR")"
assert_eq "0" "$RC" "AC3 reviewer: the run continues" "$(cat "$ERR")"
assert_eq "" "$(printf '%s\n' "$OUT" | grep '^stop reason=environment')" "AC3 reviewer: no environment stop" "$OUT"
assert_not_contains "$OUT" "reason=stage-blocked" "AC3 reviewer: no stage-blocked stop" "$OUT"
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC3 reviewer: neither the PR nor the issue is blocked" "$(journal)"
assert_eq "1" "$(journal | grep -c 'hooks post_stage reviewer')" "AC3 reviewer: only the answering dispatch is recorded" "$(journal)"
assert_not_contains "$(journal)" "--verdict BLOCKED" "AC3 reviewer: the refused dispatch records no attempt" "$(journal)"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c '^warn reason=environment-retry')" "AC3 reviewer: exactly one environment-retry warn" "$OUT"

# ── #1540 AC4: at most one re-dispatch per stage ─────────────────────────────
# Two consecutive environment blocks end the run: the environment stop names
# the issue and the PR, never stage-blocked, exit 0, one warn, two dispatches.
fixture reviewer 'BLOCKED: environment: the approval command was refused by the shell'
rn
assert_eq "agent reviewer agent reviewer" "$(agents)" "AC4 reviewer: exactly two dispatches, no third" "$OUT"
assert_eq "stop reason=environment issue=9 pr=12" "$(stop_line)" "AC4 reviewer: the environment stop names the issue and the PR" "$(cat "$ERR")"
assert_eq "0" "$RC" "AC4 reviewer: exit 0" "$(cat "$ERR")"
assert_not_contains "$OUT" "reason=stage-blocked" "AC4 reviewer: never stage-blocked" "$OUT"
assert_eq "1" "$(printf '%s\n' "$OUT" | grep -c '^warn reason=environment-retry')" "AC4 reviewer: exactly one environment-retry warn" "$OUT"

# A first-round developer that opened its PR before an environment block did the
# work: that PR is recorded and red-checked, never a second developer on it. An
# open-PR list unreadable after the stage, or before it, proves nothing, so no
# re-dispatch either.
for list in readable after-unreadable before-unreadable; do
  fixture developer 'BLOCKED: environment: pr-checks-required could not reach the provider'
  dev_opens_pr
  [ "$list" != after-unreadable ] || printf 'printf 1 > "$d/find-pr.9.rc"\n' >> "$STUB_DIR/hook.developer"
  [ "$list" != before-unreadable ] || { printf 1 > "$STUB_DIR/find-pr.9.rc"; printf 'rm -f "$d/find-pr.9.rc"\n' >> "$STUB_DIR/hook.developer"; }
  rn
  assert_eq "1" "$(journal | grep -c '^agent developer$')" "AC3 developer opened PR, $list list: one developer dispatch" "$OUT $(cat "$ERR")"
  assert_not_contains "$OUT" "warn reason=environment-retry " "AC3 developer opened PR, $list list: no re-dispatch" "$OUT"
  [ "$list" = readable ] || assert_contains "$OUT" "warn reason=environment-retry-pr-unproven issue=9" "AC3 developer $list list: the unproven PR is warned about" "$OUT"
done
fixture developer 'BLOCKED: environment: pr-checks-required could not reach the provider'
dev_opens_pr
rn
assert_contains "$(journal)" "hooks post_stage developer developer 9 --pr 12 --verdict PR_OPENED" "AC3 developer opened PR: done recorded the PR" "$(journal)"
assert_contains "$(journal)" "criteria red-check 9 " "AC3 developer opened PR: the #747 red check ran on it" "$(journal)"
# A re-dispatch that opens the PR and then blocks on the environment too: recorded.
fixture developer 'BLOCKED: environment: pr-checks-required could not reach the provider'
dev_opens_pr; printf '[ "$cnt" = 2 ] || rm -f "$d/find-pr.9"\n' >> "$STUB_DIR/hook.developer"
rn
assert_contains "$(journal)" "hooks post_stage developer developer 9 --pr 12 --verdict PR_OPENED" "AC3 developer re-dispatch opened PR: done recorded it" "$(journal)"

# ── #1540 AC7: the rate marker keeps precedence ──────────────────────────────
# An environment block that carries the rate marker is still the rate wait:
# no re-dispatch, the rate branch runs before the environment branch.
fixture reviewer "BLOCKED: environment: rate-limited reset=$RESET"
rn
assert_eq "agent reviewer" "$(agents)" "AC7 reviewer: the rate wait does not re-dispatch" "$OUT"
assert_eq "stop action=wait reason=rate-limited retry_after_s=120" "$(stop_line)" "AC7 reviewer: the rate branch keeps precedence" "$(cat "$ERR")"

finish
