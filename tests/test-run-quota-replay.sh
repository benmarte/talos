#!/usr/bin/env bash
# test-run-quota-replay.sh -- under `talos.sh run --wait-retry` the dispatch a
# Claude usage limit interrupted is replayed (#1681). AC ids are the spec's. The
# fixture is talos-run-sections.sh's part 0 with a real checkout (a tracked file
# and a pushable origin), `next` answered by a wrapper $GS/talos.sh from
# next.seq, and the agent stub ending a stage on the quota line.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

mv "$GS/talos.sh" "$GS/talos-real.sh"
cat > "$GS/talos.sh" <<'TALOS_wrapQr81mWz4Kd9'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
case "${1:-}" in
  next)
    echo "$*" >> "$d/journal"
    n="$(grep -c '^next' "$d/journal")"
    line="$(sed -n "${n}p" "$d/next.seq")"
    printf '%s\n' "${line:-action=wait reason=none}"
    exit 0 ;;
esac
exec bash "$(dirname "$0")/talos-real.sh" "$@"
TALOS_wrapQr81mWz4Kd9
printf '%s\n' '#!/usr/bin/env bash' 'echo "criteria $*" >> "${STUB_DIR:?}/journal"' > "$GS/pipeline-criteria.sh"

# A `sleep` that runs $STUB_DIR/probe once, at tick <probe.at> (default 1) of the
# run's wait, and counts the ticks after it.
mkdir -p "$SANDBOX/bin"
cat > "$SANDBOX/bin/sleep" <<'TALOS_sleepQr81nVb6Ys3'
#!/bin/sh
d="${STUB_DIR:?}"
if grep -q '^wait-retry ' "${RUN_ERR:?}" 2>/dev/null; then
  echo tick >> "$d/ticks"
  if [ -f "$d/probe" ] && [ "$(grep -c . "$d/ticks")" -ge "$(cat "$d/probe.at" 2>/dev/null || echo 1)" ]; then
    mv "$d/probe" "$d/probe.run"; : > "$d/ticks"; . "$d/probe.run"
  fi
fi
exec /bin/sleep "$@"
TALOS_sleepQr81nVb6Ys3
chmod +x "$SANDBOX/bin/sleep"
PATH="$SANDBOX/bin:$PATH"; export RUN_ERR="$ERR"

ORIGIN="$HOME/origin-1681.git"
git init -q --bare "$ORIGIN"
git remote set-url origin "$ORIGIN"
printf '/*\n' >> .git/info/exclude
printf 'one\n' > work.txt
git add -f work.txt && git commit -qm init && git branch -qM main && git push -q origin main

BR=fix/issue-9-x
DEV='action=dispatch stage=developer issue=9'
REV='action=dispatch stage=reviewer pr=12 issue=9'
SEC='action=dispatch stage=security pr=12 issue=9'
END='stop reason=end-of-script'
PR_URL='https://github.com/acme/widget/pull/12'
OK='rm -f "$d/agerr" "$d/agrc"'
WORK="git checkout -q -b $BR && git push -q origin $BR && printf 'two\n' >> work.txt"

cfg() {  # $1 = pr.draft
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "pm": false, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": '"${1:-false}"'}, "run": {"lanes_dir": "'"$SANDBOX"'/no-lanes"},"verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
}
fx() {  # $@ = the next answers
  git checkout -qf main
  git branch -qD "$BR" 2>/dev/null; git push -q origin ":$BR" 2>/dev/null
  rm -rf "${SANDBOX:?}/.git/talos" "${SANDBOX:?}/.talos" "${SANDBOX:?}/.talos-lane-home"
  rm -f "${SANDBOX:?}/.git"/talos-fix-resume.*
  reset_stubs; LEASE_RESET; cfg
  printf '%s\n' "$@" > "$STUB_DIR/next.seq"
  printf '*.pem\n' > "$STUB_DIR/forbidden-files-patterns"
  printf '{"number": 7, "title": "u", "labels": [{"name": "pipeline:ready"}], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.7"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'open\n' > "$STUB_DIR/pr-state.12"
}
hook() { printf '%s\n' "$2" >> "$STUB_DIR/hook.$1"; }  # $1 = <role>.<n> ; $2 = shell
say() { printf '%b\n' "$2" > "$STUB_DIR/message.$1"; }  # $1 = <role>.<n>
quota() {  # $1 = <role>.<n> ; $2 = retry_after_s ; $3 = unread
  [ -z "${3:-}" ] || hook "$1" 'printf "%s\n" "pipeline-agent: note reason=quota-reset-unread" > "$d/agerr"'
  [ -n "${3:-}" ] || hook "$1" ': > "$d/agerr"'
  hook "$1" 'printf "%s\n" "pipeline-agent: provider-quota-exhausted retry_after_s='"${2:-2}"'" >> "$d/agerr"; printf 75 > "$d/agrc"'
}
agents() { journal | sed -n 's/^agent //p' | tr '\n' ' ' | sed 's/ $//'; }
count() { journal | grep -c "$1"; }
run() { TALOS_RETRY_SLEEP_SCALE="${SCALE:-0}" rn --wait-retry "$@"; }
remote_head() { git -C "$ORIGIN" rev-parse "refs/heads/$BR" 2>/dev/null; }

# AC6 an untargeted run replays issue 9's developer before anything else.
fx "$DEV" 'action=dispatch stage=developer issue=7'
hook developer.1 "$WORK"; hook developer.1 'git rev-parse HEAD > "$d/pushed"'; quota developer.1
hook developer.2 "$OK"; hook developer.2 'git log -1 --format="%D|%s" > "$d/at2"'
say developer.2 "$PR_URL"
run --max-iterations 1
assert_eq "developer:9: developer:9:" "$(tr '\n' ' ' < "$STUB_DIR/agent.env" | sed 's/ $//')" "AC6 the next agent call is issue 9's developer, issue 7 is not dispatched" "$(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/at2" 2>/dev/null)" "$BR|wip(#9): checkpoint" "AC6 the replay runs on the branch, over a local checkpoint commit"
assert_eq "$(cat "$STUB_DIR/pushed")" "$(remote_head)" "AC6 the remote branch head is unchanged"
assert_file_exists "$SANDBOX/.git/talos/handoff/9.json" "AC6 the checkpoint has its handoff note"

# AC7 a developer that opened its PR before the limit is done, not replayed.
fx "$DEV" "$REV" "$END"
hook developer.1 'printf "{\"number\": 12}\n" > "$d/find-pr.9"'; quota developer.1
hook reviewer.1 "$OK"; say reviewer.1 'APPROVED: ok'
run --issue 9 --max-iterations 2
assert_eq "1" "$(count 'hooks post_stage developer.* --verdict PR_OPENED')" "AC7 the PR-opened record is written once" "$(cat "$ERR")"
assert_eq "1" "$(count '^criteria red-check 9 ')" "AC7 the red check runs"
assert_eq "developer reviewer" "$(agents)" "AC7 the next agent call is not a developer"

# AC8 / AC9 a fix round is replayed past its gate, also after a partial push.
for _case in "AC8:" "AC9:printf cccccccccccccccccccccccccccccccccccccccc > \"\$d/pr-head.12\""; do
  _ac="${_case%%:*}"
  fx "$REV" "$END"
  say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong (the-finding-1681)'
  hook developer.1 "${_case#*:}"; quota developer.1
  hook developer.2 "$OK"; hook developer.2 'cp "$d/agent.stdin" "$d/developer.prompt"; printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'
  say developer.2 'pushed'
  run --issue 9 --max-iterations 2
  assert_eq "reviewer developer developer" "$(agents)" "$_ac the next agent call is the developer for the same PR" "$(cat "$ERR")"
  assert_eq "1" "$(count '^vcs record-attempt 9 reviewer --pr 12')" "$_ac exactly one attempt marker across both passes"
  assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "the-finding-1681" "$_ac the replayed round carries the findings"
done

# AC10 the reviewer is not run again for a limit that hit security.
fx "$REV" "$SEC" "$END"
say reviewer.1 'APPROVED: ok'
quota security.1; hook security.2 "$OK"; say security.2 'CLEAR: ok'
run --issue 9 --max-iterations 2
assert_eq "reviewer security security" "$(agents)" "AC10 security runs again on the same head, the reviewer does not" "$(cat "$ERR")"
# AC10 and a draft batch resumes at the role the limit interrupted.
fx "$REV" "$END"; cfg true
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong (the-reviewer-1681)'
quota security.1; hook security.2 "$OK"; say security.2 'FINDINGS: 1\n1. work.txt:2 leak (the-security-1681)'
hook developer.1 'cp "$d/agent.stdin" "$d/developer.prompt"; printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'
say developer.1 'pushed'
run --issue 9 --max-iterations 2
assert_eq "reviewer security security developer" "$(agents)" "AC10 a batch resumes at security" "$(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "the-reviewer-1681" "AC10 the round keeps the findings from before the wait"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "the-security-1681" "AC10 the round has the findings from after the wait"

# AC10 and so does a review the fix-round gate asked for first (#1673): the
# round keeps its stage and its findings.
fx "$REV" "$END"
printf 'verdict role=reviewer kind=reviewed sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n' > "$STUB_DIR/check-approval-sha.12"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong (the-reviewer-1681)'
quota security.1; hook security.2 "$OK"; say security.2 'FINDINGS: 1\n1. work.txt:2 leak (the-security-1681)'
hook developer.1 'cp "$d/agent.stdin" "$d/developer.prompt"; printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'
say developer.1 'pushed'
run --issue 9 --max-iterations 2
assert_eq "reviewer security security developer 1" "$(agents) $(count '^vcs record-attempt 9 reviewer --pr 12')" "AC10 a gate-asked review resumes the reviewer's round" "$(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "the-reviewer-1681" "AC10 that round keeps the findings from before the wait"

# AC11 the lease is held, and renewed, for the whole wait.
fx "$DEV" "$END"
quota developer.1 8; hook developer.2 "$OK"; say developer.2 "$PR_URL"
printf 7 > "$STUB_DIR/probe.at"
printf '%s\n' 'env -u TALOS_RUN_PID bash "'"$GS"'/talos-real.sh" next --issue 9 > "$d/second" 2>/dev/null' > "$STUB_DIR/probe"
TALOS_LEASE_TTL_S=4 TALOS_LEASE_RENEW_S=1 SCALE=1 run --issue 9 --max-iterations 1
assert_contains "$(cat "$STUB_DIR/second" 2>/dev/null)" "action=wait reason=lease" "AC11 a second lease acquire fails during the wait" "$(cat "$ERR")"

# AC12 a block added during the wait: one pass, then a named stop, work kept.
fx "$REV" 'action=wait reason=blocked' "$END"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
hook developer.1 "$WORK"; quota developer.1; hook developer.2 "$OK"
printf '%s\n' 'printf "open\npipeline:blocked\n" > "$d/pr-state.12"' > "$STUB_DIR/probe"
SCALE=0.01 run --issue 9
assert_contains "$OUT" "stop reason=quota-resume-stale issue=9" "AC12 the run stops quota-resume-stale" "$(cat "$ERR")"
assert_eq "1" "$RC" "AC12 the stop exits 1"
assert_eq "2" "$(count '^next')" "AC12 it takes one next pass after the wait"
assert_eq "reviewer developer" "$(agents)" "AC12 nothing is dispatched after the block"
assert_eq "wip(#9): checkpoint" "$(git log -1 --format=%s "$BR")" "AC12 the checkpoint commit is still on the local branch"

# AC12 the state and the block labels are read from the PR on every provider.
pstate() {  # $1 = provider
  printf '{"vcs": {"provider": "%s", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}' \
    "$1" > "$SANDBOX/pstate.json"
  PIPELINE_CONFIG="$SANDBOX/pstate.json" bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" pr-state 9 --labels 2>/dev/null | tr '\n' ' '
}
assert_eq "open pipeline:blocked " "$(STUB_GITLAB_MR_VIEW='{"iid":9,"state":"opened","labels":["pipeline:blocked"]}' pstate gitlab)" \
  "AC12 gitlab: an open MR and its block label"
assert_eq "closed " "$(STUB_GITLAB_MR_VIEW='{"iid":9,"state":"closed","labels":[]}' pstate gitlab)" "AC12 gitlab: a closed MR"
_lb='{"value":[{"name":"pipeline:needs-owner"}]}'
for _case in active:open abandoned:closed completed:merged; do
  assert_eq "${_case#*:} pipeline:needs-owner " \
    "$(STUB_AZURE_PR_9='{"pullRequestId":9,"status":"'"${_case%%:*}"'"}' STUB_AZURE_PR_LABELS="$_lb" pstate azure)" \
    "AC12 azure: a ${_case%%:*} PR and its block label"
done
assert_eq "" "$(STUB_AZURE_PR_LABELS_FAIL=1 pstate azure)" "AC12 azure: unread labels are not read as no labels"

# AC9 one failed provider read, before or after the wait, keeps the replay.
_fail='printf 1 > "$d/pr-state.12.rc"'
_heal='rm -f "$d/pr-state.12.rc"'
for _case in before after; do
  fx "$REV" "$END"
  say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
  hook developer.1 'printf cccccccccccccccccccccccccccccccccccccccc > "$d/pr-head.12"'; quota developer.1
  hook developer.2 "$OK"; hook developer.2 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'
  say developer.2 'pushed'
  if [ "$_case" = before ]; then
    hook developer.1 "$_fail"; printf '%s\n' "$_heal" > "$STUB_DIR/probe"
  else
    # Set at the first tick of the limit's wait, healed two ticks later.
    printf '%s\n' "$_fail; echo '$_heal' > \"\$d/probe\"; echo 2 > \"\$d/probe.at\"" > "$STUB_DIR/probe"
  fi
  SCALE=0.001 run --issue 9 --max-iterations 2
  assert_contains "$(cat "$ERR")" "reason=quota-resume-unread" "AC9 ($_case) the failed read is retried"
  assert_eq "reviewer developer developer" "$(agents)" "AC9 ($_case) the developer is still replayed" "$(cat "$ERR")"
done
# AC9 a state that stays unreadable is a named stop, never a "changed" one.
fx "$REV" "$END"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
hook developer.1 "$_fail"; quota developer.1; hook developer.2 "$OK"
run --issue 9 --max-iterations 2
assert_contains "$OUT" "stop reason=quota-resume-unread issue=9" "AC9 the run stops quota-resume-unread" "$(cat "$ERR")"
assert_eq "5 1" "$(grep -c '^wait-retry .*reason=quota-resume-unread' "$ERR") $RC" "AC9 after five bounded retries, exit 1"
assert_eq "reviewer developer" "$(agents)" "AC9 no other stage runs on the half-done round"

# AC11 a lease another run took during the wait is left alone.
fx "$DEV" 'action=wait reason=lease' "$END"
quota developer.1; hook developer.2 "$OK"
printf '%s\n' 'n="$(date +%s)"; printf "issue=9 held=%s expires=%s pid=%s\n" "$n" "$((n + 1800))" '"$$"' > '"$LEASE" > "$STUB_DIR/probe"
SCALE=0.001 run --issue 9
assert_eq "1" "$(grep -c "^issue=9 .* pid=$$\$" "$LEASE")" "AC11 the other run's lease survives" "$(cat "$ERR")"

# AC7 a PR-opened developer that left work: nothing may be tested or merged over it.
fx "$DEV" "$END"
hook developer.1 "$WORK"; hook developer.1 'printf "{\"number\": 12}\n" > "$d/find-pr.9"'; quota developer.1
run --issue 9 --max-iterations 1
assert_contains "$OUT" "stop reason=quota-work-unpushed issue=9 pr=12" "AC7 unpushed work is a named stop" "$(cat "$ERR")"
assert_eq "1" "$(count 'hooks post_stage developer.* --verdict PR_OPENED')" "AC7 the PR-opened record is still written"
assert_eq "wip(#9): checkpoint|$(git rev-parse "$BR~1")" "$(git log -1 --format=%s "$BR")|$(remote_head)" \
  "AC7 the work is committed and the remote head is unchanged"
# AC12 and QA never runs over it after a replay was given up.
fx "$REV" 'action=dispatch stage=qa pr=12 issue=9' "$END"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
hook developer.1 "$WORK"; quota developer.1; hook developer.2 "$OK"
printf '%s\n' 'printf cccccccccccccccccccccccccccccccccccccccc > "$d/pr-head.12"; rm -f "$d/agerr" "$d/agrc"' > "$STUB_DIR/probe"
SCALE=0.01 run --issue 9
assert_contains "$OUT" "stop reason=quota-work-unpushed issue=9" "AC12 QA over unpushed work stops the run" "$(cat "$ERR")"
assert_eq "reviewer developer" "$(agents)" "AC12 QA is not run"

# AC13 another issue is never dispatched over unpushed work, dirty or committed.
for _case in ":" "git commit -qam held"; do
  fx 'action=dispatch stage=developer issue=7'
  git checkout -q -b "$BR"; printf 'two\n' >> work.txt; eval "$_case"
  run --max-iterations 1
  assert_contains "$OUT" "stop reason=lane-holds-other-issue issue=7 holder=9" "AC13 ($_case) the run stops" "$(cat "$ERR")"
  assert_eq "" "$(agents)" "AC13 ($_case) no agent runs"
done

# AC14 successive unread resets back off, never above 6 h.
fx "$DEV" "$END"
for _i in 1 2 3 4 5 6 7; do quota "developer.$_i" 900 unread; done
hook developer.8 "$OK"; say developer.8 "$PR_URL"
run --issue 9 --max-iterations 1
assert_eq "900 1800 3600 7200 14400 21600 21600" "$(sed -n 's/^wait-retry sleep=\([0-9]*\) reason=provider-quota.*/\1/p' "$ERR" | tr '\n' ' ' | sed 's/ $//')" \
  "AC14 three waits are 900, 1800, 3600 and none is above 21600"
# AC14 the dated reset form, read on a fixed clock by the real agent script.
fx "$END"
_at="$(python3 -I -c 'import datetime; print(int(datetime.datetime(2026, 12, 25, 4, 0, tzinfo=datetime.timezone.utc).timestamp()))')"
agent() { printf 'p' | TALOS_NOW=$((_at - 200000)) STUB_CLAUDE_EXIT=1 STUB_CLAUDE_STDOUT="$1" bash "$TALOS_ROOT/scripts/pipeline-agent.sh" developer - 2>&1 >/dev/null; }
assert_contains "$(agent "You've hit your limit · resets Dec 24 at 11pm (America/New_York)")" "provider-quota-exhausted retry_after_s=200000" \
  "AC14 the wait ends at the dated reset time"
_out="$(agent "You've hit your limit")"
assert_contains "$_out" "reason=quota-reset-unread" "AC14 an unread reset is named"
assert_contains "$_out" "provider-quota-exhausted retry_after_s=900" "AC14 an unread reset is 900 s"

# AC6 with no runner left, the agent's own failover checkpoint is not pushed.
fx "$END"
git checkout -q -b "$BR"
cfg_json '{"vcs": {"provider": "github"}, "agents": {"runner": "codex", "fallback": ["claude"]}}'
printf 'p' | TALOS_WAIT_RETRY=1 TALOS_ISSUE=9 STUB_CODEX_EXIT=75 STUB_CLAUDE_EXIT=1 STUB_CLAUDE_STDOUT="You've hit your limit" \
  STUB_CLAUDE_HOOK='printf "three\n" >> work.txt' bash "$TALOS_ROOT/scripts/pipeline-agent.sh" developer - >/dev/null 2>"$ERR"
assert_eq "wip(#9): checkpoint" "$(git log -1 --format=%s)" "AC6 the last failover checkpoint is committed" "$(cat "$ERR")"
assert_eq "$(git rev-parse HEAD~1)" "$(remote_head)" "AC6 and not pushed"

# AC15 run --stop ends the wait; the same lane is claimed again afterwards.
fx "$DEV" "$DEV" "$END"; : > "$SANDBOX/.talos-lane-home"
hook developer.1 "$WORK"; quota developer.1 50; hook developer.2 "$OK"; say developer.2 "$PR_URL"
printf '%s\n' 'bash "'"$GS"'/talos-real.sh" run --stop > /dev/null' > "$STUB_DIR/probe"
SCALE=0.01 run --lane auto --issue 9 --max-iterations 1
assert_contains "$OUT" "stop reason=stop-requested" "AC15 run --stop ends the run during the wait" "$(cat "$ERR")"
assert_eq "0" "$(grep -c . "$STUB_DIR/ticks")" "AC15 within one tick"
run --lane auto --issue 9 --max-iterations 1
assert_not_contains "$(cat "$ERR")" "reason=dirty" "AC15 the lane is not skipped as dirty" "$OUT"
assert_eq "developer developer" "$(agents)" "AC15 the later run claims the lane and dispatches"
finish
