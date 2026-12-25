#!/usr/bin/env bash
# test-run-quota-replay.sh -- what `talos.sh run` does with a stage a Claude usage
# limit interrupted (#1681): its unfinished work is saved outside the checkout and
# comes back to the stage that owns it, and under --wait-retry the dispatch is
# replayed after the wait. AC ids are the spec's. The fixture is
# talos-run-sections.sh's part 0 with a real checkout (tracked files, a pushable
# origin), `next` answered by a wrapper $GS/talos.sh from next.seq, and the agent
# stub ending a stage on the quota lines.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
exec < /dev/null

# A stage that hits the limit on every call would be replayed for ever: the 13th
# agent call of a case ends the run (exit 64), so a broken run fails its asserts.
mv "$GS/pipeline-agent.sh" "$GS/agent-stub.sh"
cp "$TALOS_ROOT/scripts/pipeline-agent.sh" "$GS/agent-resolver.sh"
cat > "$GS/pipeline-agent.sh" <<'TALOS_boundQr81wKc5Js'
#!/usr/bin/env bash
[ "$1" != --availability ] || exec bash "$(dirname "$0")/agent-resolver.sh" "$@"
if [ "$1" != --base-profile ] && [ "$(grep -c '^agent ' "${STUB_DIR:?}/journal")" -ge 12 ]; then
  echo "agent stub: more than 12 agent calls" >&2; exit 64
fi
exec bash "$(dirname "$0")/agent-stub.sh" "$@"
TALOS_boundQr81wKc5Js
# What may be saved is the PR gate's rule: the real script answers it.
{ printf '%s\n' '#!/usr/bin/env bash' "[ \"\$1\" != forbidden-files-judge ] || exec bash '$TALOS_ROOT/scripts/pipeline-vcs.sh' \"\$@\""; cat "$GS/pipeline-vcs.sh"; } > "$SANDBOX/vcs-stub"
mv "$SANDBOX/vcs-stub" "$GS/pipeline-vcs.sh"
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
printf '/*\n!/new.txt\n' >> .git/info/exclude
printf 'one\n' > work.txt; printf 'readme\n' > README.md; printf 'k\n' > key.pem; printf 'E=1\n' > .env.example
git add -f work.txt README.md key.pem .env.example && git commit -qm init && git branch -qM main && git push -q origin main

BR=fix/issue-9-x
DEV='action=dispatch stage=developer issue=9'
REV='action=dispatch stage=reviewer pr=12 issue=9'
SEC='action=dispatch stage=security pr=12 issue=9'
END='stop reason=end-of-script'
PR_URL='https://github.com/acme/widget/pull/12'
OK='rm -f "$d/agerr" "$d/agrc"'
# A developer's work: a pushed branch, then a local commit, an edit and a new file.
WORK="git checkout -q -b $BR && printf 'pushed\n' >> work.txt && git commit -qam pushed && git push -q origin $BR; printf 'two\n' >> work.txt; git commit -qam 'test: red'; printf 'three\n' >> work.txt; printf 'new\n' > new.txt"
# What a later stage finds: branch, HEAD's subject, changes, contents.
SEEN='echo "$(git symbolic-ref -q --short HEAD)|$(git log -1 --format=%s)|$(git diff --name-only | tr "\n" " ")|$(tail -n 1 work.txt)|$(cat new.txt 2>/dev/null)" > "$d/seen"'
BACK="$BR|test: red|new.txt work.txt |three|new"
CLEAN="|init||one|"
# Another push to the PR branch, and the provider's answer for it.
MOVE='(git clone -q -b '"$BR $ORIGIN"' "$d/c" && cd "$d/c" && git commit -q --allow-empty -m other && git push -q) 2>/dev/null; printf cccccccccccccccccccccccccccccccccccccccc > "$d/pr-head.12"'
refs() { git for-each-ref --format='%(refname)' refs/talos | tr '\n' ' ' | sed 's/ $//'; }
REF=refs/talos/wip/9/developer

cfg() {  # $1 = pr.draft
  cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "pm": false, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": '"${1:-false}"'}, "run": {"lanes_dir": "'"$SANDBOX"'/no-lanes"},"verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
}
fx() {  # $@ = the next answers
  git worktree prune; git for-each-ref --format='delete %(refname)' refs/talos | git update-ref --stdin
  git checkout -qf main; rm -f new.txt
  git branch -qD "$BR" 2>/dev/null; git push -q origin ":$BR" 2>/dev/null
  rm -rf "${SANDBOX:?}/.git/talos" "${SANDBOX:?}/.talos" "${SANDBOX:?}/.talos-lane-home"
  rm -f "${SANDBOX:?}/.git"/talos-fix-resume.*
  reset_stubs; LEASE_RESET; cfg
  printf '%s\n' "$@" > "$STUB_DIR/next.seq"
  printf '{"number": 7, "title": "u", "labels": [{"name": "pipeline:ready"}], "body": "body", "state": "open"}' > "$STUB_DIR/view-issue.7"
  printf '{"labels": [], "state": "open"}' > "$STUB_DIR/view-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf 'open\n' > "$STUB_DIR/pr-state.12"
}
hook() { printf '%s\n' "$2" >> "$STUB_DIR/hook.$1"; }  # $1 = <role>.<n> ; $2 = shell
say() { printf '%b\n' "$2" > "$STUB_DIR/message.$1"; }  # $1 = <role>.<n>
quota() {  # $1 = <role>.<n> ; $2 = retry_after_s ; $3 = unread
  hook "$1" 'printf "%s\n" "pipeline-agent: note reason=quota-limit runner=claude reset='"${3:-read}"'" > "$d/agerr"'
  hook "$1" 'printf "%s\n" "pipeline-agent: provider-quota-exhausted retry_after_s='"${2:-2}"'" >> "$d/agerr"; printf 75 > "$d/agrc"'
}
agents() { journal | sed -n 's/^agent //p' | tr '\n' ' ' | sed 's/ $//'; }
count() { journal | grep -c "$1"; }
run() { TALOS_RETRY_SLEEP_SCALE="${SCALE:-0}" rn --wait-retry "$@"; }
remote_head() { git -C "$ORIGIN" rev-parse "refs/heads/$BR" 2>/dev/null; }

# AC16 an untargeted run replays issue 9's developer before anything else, on the
# work it left; during the wait the checkout holds none of it.
fx "$DEV" 'action=dispatch stage=developer issue=7'
hook developer.1 "$WORK"; hook developer.1 'git rev-parse HEAD > "$d/head"'; quota developer.1
printf '%s\n' 'echo "$(git status --porcelain)|$(git symbolic-ref -q --short HEAD)|$(git branch --list "fix/*")" > "$d/during"' > "$STUB_DIR/probe"
hook developer.2 "$OK"; hook developer.2 "$SEEN"; hook developer.2 'git rev-parse HEAD > "$d/head2"; cp "$d/agent.stdin" "$d/developer.prompt"'
say developer.2 "$PR_URL"
SCALE=0.01 run --max-iterations 1
assert_eq "developer:9: developer:9:" "$(tr '\n' ' ' < "$STUB_DIR/agent.env" | sed 's/ $//')" "AC16 the next agent call is issue 9's developer, issue 7 is not dispatched" "$(cat "$ERR")"
assert_eq "||" "$(cat "$STUB_DIR/during" 2>/dev/null)" "AC16 during the wait the checkout is clean and on no issue branch"
assert_eq "$BACK" "$(cat "$STUB_DIR/seen" 2>/dev/null)" "AC16 the replay finds the branch, the edit and the new file"
assert_eq "$(cat "$STUB_DIR/head")" "$(cat "$STUB_DIR/head2" 2>/dev/null)" "AC16 at the same HEAD"
assert_eq "pushed" "$(git -C "$ORIGIN" log -1 --format=%s "$BR")" "AC16 the remote branch head is unchanged"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "is back in this checkout" "AC16 the prompt says the work was restored"
assert_eq "" "$(refs)" "AC16 the ref is gone once the work is back"

# AC7 a developer that opened its PR before the limit is done, not replayed.
fx "$DEV" "$REV" "$END"
hook developer.1 "$WORK"; hook developer.1 'printf "{\"number\": 12}\n" > "$d/find-pr.9"'; quota developer.1
hook reviewer.1 "$OK"; hook reviewer.1 "$SEEN"; say reviewer.1 'APPROVED: ok'
run --issue 9 --max-iterations 2
assert_eq "1" "$(count 'hooks post_stage developer.* --verdict PR_OPENED')" "AC7 the PR-opened record is written once" "$(cat "$ERR")"
assert_eq "1" "$(count '^criteria red-check 9 ')" "AC7 the red check runs"
assert_eq "developer reviewer" "$(agents)" "AC7 the next agent call is not a developer"
assert_eq "$CLEAN $REF" "$(cat "$STUB_DIR/seen" 2>/dev/null) $(refs)" "AC7 the work it left is saved, the next stage does not see it"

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
fx "$REV" "$SEC" "$SEC" "$END"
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
printf '%s\n' 'env -u TALOS_RUN_PID -u TALOS_RUN_STARTED -u TALOS_RUN_PROJECT -u TALOS_RUN_BASE_BLOB -u TALOS_RUN_POLICY -u TALOS_RUN_SEAL -u TALOS_RUN_DRAFT -u TALOS_RUN_QUEUE_CI -u TALOS_RUN_QUEUE_CI_NOTE bash "'"$GS"'/talos-real.sh" next --issue 9 > "$d/second" 2>/dev/null' > "$STUB_DIR/probe"
TALOS_LEASE_TTL_S=4 TALOS_LEASE_RENEW_S=1 SCALE=1 run --issue 9 --max-iterations 1
assert_contains "$(cat "$STUB_DIR/second" 2>/dev/null)" "action=wait reason=lease" "AC11 a second lease acquire fails during the wait" "$(cat "$ERR")"

# AC19 a block added during the wait: nothing is dispatched, the work is kept.
fx "$REV" "$END"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
hook developer.1 "$WORK"; quota developer.1; hook developer.2 "$OK"
printf '%s\n' 'printf "open\npipeline:blocked\n" > "$d/pr-state.12"' > "$STUB_DIR/probe"
SCALE=0.01 run --issue 9
assert_eq "reviewer developer" "$(agents)" "AC19 no agent is dispatched after the block" "$(cat "$ERR")"
assert_eq "$REF" "$(refs)" "AC19 the saved work is still there when the run ends"
assert_eq "0" "$(grep -c '^issue=9 ' "$LEASE")" "AC19 the lease is not left behind"

# AC19 with the answers `next` really gives then: the blocked wait does not send
# the PR to the fix round (#639), whose gate would lift the owner's label.
WAIT='action=wait reason=blocked'
FINDING='{"comments": [{"author": {"login": "bot"}, "body": "**Agent:** reviewer (talos)\n\n**Review:** CHANGES — work.txt:1 wrong."}]}'
state() {  # $1 = the PR's stage ; $2 = the blocked list ; prints the collect
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[%s],"queued":[],"held":[],"owners":[],"capped":[]}' "$1" "$2"
}
# blocks <collect entries>: a probe, the owner blocks during the wait.
blocks() { printf "printf 'open\npipeline:blocked\n' > \"\$d/pr-state.12\"; printf '%%s' '%s' > \"\$d/collect.json\"\n" "$(state blocked "$1")"; }
lifted() { journal | grep -Ec 'label-(pr|issue) .*--remove pipeline:blocked'; }
for _case in 'the PR:["PR", 12]' 'the issue:["issue", 9]'; do
  fx "$REV" "$WAIT" "$END"; state reviewer "" > "$STUB_DIR/collect.json"; printf '%s' "$FINDING" > "$STUB_DIR/read-comments.12"
  say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
  hook developer.1 "$WORK"; quota developer.1; hook developer.2 "$OK"
  blocks "${_case#*:}" > "$STUB_DIR/probe"
  SCALE=0.01 run --issue 9 --max-iterations 3
  assert_eq "reviewer developer 2 $REF" "$(agents) $(lifted) $(refs)" "AC19 the owner blocks ${_case%%:*}: no fix round, the label stays (2: the gate before the wait), the work is kept" "$(cat "$ERR")"
done
# AC19 a block set while the developer ran, before the limit, holds too.
fx "$REV" "$WAIT" "$END"; state blocked '["PR", 12]' > "$STUB_DIR/collect.json"; printf '%s' "$FINDING" > "$STUB_DIR/read-comments.12"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
hook developer.1 'printf "open\npipeline:blocked\n" > "$d/pr-state.12"'; quota developer.1; hook developer.2 "$OK"
run --issue 9 --max-iterations 3
assert_eq "reviewer developer 2" "$(agents) $(lifted)" "AC19 a block set while the developer ran holds after the wait" "$(cat "$ERR")"

# AC19 and one the reviewer itself set before the limit: this run cannot tell it
# from a person's, the next one takes it to the fix round (#639).
fx "$REV" "$WAIT" "$END" "$WAIT" "$END"; state blocked '["PR", 12]' > "$STUB_DIR/collect.json"; printf '%s' "$FINDING" > "$STUB_DIR/read-comments.12"
hook reviewer.1 'printf "open\npipeline:blocked\n" > "$d/pr-state.12"'; quota reviewer.1
hook developer.1 "$OK"; hook developer.1 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'; say developer.1 'pushed'
run --issue 9 --max-iterations 3
assert_eq "reviewer 0" "$(agents) $(lifted)" "AC19 a reviewer blocked the PR and then hit the limit: the run holds" "$(cat "$ERR")"
run --issue 9 --max-iterations 1
assert_eq "reviewer developer 2" "$(agents) $(lifted)" "AC19 the next run starts the fix round" "$(cat "$ERR")"

# AC19 / #639: a run that waits before its first stage takes on the block it saw
# before the wait, not one that appeared during it.
mark() {  # a runner that is out of quota for an hour; the probe ends the wait
  mkdir -p .talos
  python3 -I -c 'import datetime, json
u = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=3000)
json.dump({"claude": {"reason": "provider-quota", "down_until": u.strftime("%Y-%m-%dT%H:%M:%SZ")}}, open(".talos/providers.json", "w"))'
  printf '%s\n' 'rm -f .talos/providers.json' >> "$STUB_DIR/probe"
}
for _wait in 'a runner out of quota' 'a wait of next'; do
  for _seen in before during; do
    fx "$WAIT" "$END"; printf '%s' "$FINDING" > "$STUB_DIR/read-comments.12"
    [ "$_wait" != 'a wait of next' ] || printf '%s\n' 'action=wait reason=cap retry_after_s=3' "$WAIT" "$END" > "$STUB_DIR/next.seq"
    if [ "$_seen" = before ]; then state blocked '["PR", 12]' > "$STUB_DIR/collect.json"; _want="developer 2"
    else state qa "" > "$STUB_DIR/collect.json"; blocks '["PR", 12]' > "$STUB_DIR/probe"; _want=" 0"; fi
    [ "$_wait" = 'a wait of next' ] || mark
    hook developer.1 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'; say developer.1 'pushed'
    SCALE=0.01 run --issue 9 --max-iterations 1
    assert_eq "$_want" "$(agents) $(lifted)" "AC19 the run starts on $_wait, the block came $_seen it" "$(cat "$ERR")"
  done
done

# AC36 an issue that is no longer open gets no replay, and no dispatch at all.
is_state() { printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:ready"}], "body": "body", "state": "%s"}' "$1"; }
for _st in closed done Removed; do
  fx "$REV" "$END"
  say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
  hook developer.1 "$WORK"; quota developer.1; hook developer.2 "$OK"
  printf '%s\n' "printf '%s' '$(is_state "$_st")' > \"\$d/view-issue.9\"" > "$STUB_DIR/probe"
  SCALE=0.01 run --issue 9 --max-iterations 2
  assert_eq "reviewer developer" "$(agents)" "AC36 the issue reads $_st after the wait: no agent is dispatched" "$(cat "$ERR")"
done
fx "$DEV" "$END"; is_state Removed > "$STUB_DIR/view-issue.9"
rn --issue 9 --max-iterations 1
assert_eq "stop reason=issue-closed issue=9 |" "$(grep '^stop ' <<<"$OUT" | head -n 1) |$(agents)" "AC36 the check before a dispatch knows Removed too" "$(cat "$ERR")"

# AC19 the state and the block labels are read from the PR on every provider.
pstate() {  # $1 = provider
  printf '{"vcs": {"provider": "%s", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}' \
    "$1" > "$SANDBOX/pstate.json"
  PIPELINE_CONFIG="$SANDBOX/pstate.json" bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" pr-state 9 --labels 2>/dev/null | tr '\n' ' '
  return "${PIPESTATUS[0]}"
}
assert_eq "open pipeline:blocked " "$(STUB_GITLAB_MR_VIEW='{"iid":9,"state":"opened","labels":["pipeline:blocked"]}' pstate gitlab)" \
  "AC19 gitlab: an open MR and its block label"
assert_eq "closed " "$(STUB_GITLAB_MR_VIEW='{"iid":9,"state":"closed","labels":[]}' pstate gitlab)" "AC19 gitlab: a closed MR"
_lb='{"value":[{"name":"pipeline:needs-owner"}]}'
for _case in active:open abandoned:closed completed:merged; do
  assert_eq "${_case#*:} pipeline:needs-owner " \
    "$(STUB_AZURE_PR_9='{"pullRequestId":9,"status":"'"${_case%%:*}"'"}' STUB_AZURE_PR_LABELS="$_lb" pstate azure)" \
    "AC19 azure: a ${_case%%:*} PR and its block label"
done
_got="$(STUB_AZURE_PR_LABELS_FAIL=1 pstate azure)"; assert_eq "1 " "$? $_got" "AC19 azure: unread labels are not read as no labels"

# AC9 one failed provider read, before or after the wait, keeps the replay.
_fail='printf 1 > "$d/pr-state.12.rc"'
_heal='rm -f "$d/pr-state.12.rc"'
for _case in before after; do
  fx "$REV" "$END"
  say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
  hook developer.1 'printf cccccccccccccccccccccccccccccccccccccccc > "$d/pr-head.12"'; quota developer.1 "$([ "$_case" = before ] && echo 100 || echo 2)"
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
  [ "$_case" = after ] || assert_contains "$(cat "$ERR")" "wait-retry sleep=70 reason=provider-quota" "AC9 the 30 s that retry took count towards the limit's 100"
done
# AC9 the list of the issue's PRs is rate limited: its reset is waited for (60 s
# when it is not known), not the 30 s of an unexplained failure.
fx "$DEV" "$DEV" "$END"
hook developer.1 "$WORK"; hook developer.1 'printf 7 > "$d/find-pr.9.rc"; echo "rate-limited reset=0" > "$d/find-pr.9.err"'; quota developer.1 100
printf '%s\n' 'rm -f "$d/find-pr.9.rc" "$d/find-pr.9.err"' > "$STUB_DIR/probe"
hook developer.2 "$OK"; say developer.2 "$PR_URL"
SCALE=0.001 run --issue 9 --max-iterations 1
assert_eq "60 40 developer developer" "$(sed -n 's/^wait-retry sleep=\([0-9]*\) .*/\1/p' "$ERR" | tr '\n' ' ')$(agents)" "AC9 a rate limit on the PR list is waited out, then the rest of the usage limit" "$(cat "$ERR")"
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

# AC18 the PR head moved during the wait: QA runs without the work, and the next
# developer is told where it is.
fx "$REV" 'action=dispatch stage=qa pr=12 issue=9' "$REV" "$END"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'; say reviewer.2 'CHANGES: 1 findings\n1. work.txt:2 wrong'
hook developer.1 "$WORK"; quota developer.1
printf '%s\n' "$MOVE" > "$STUB_DIR/probe"
hook qa.1 "$OK"; hook qa.1 "$SEEN"; hook qa.1 'git for-each-ref refs/talos > "$d/refs"'; say qa.1 'PASS: ok'
hook developer.2 'cp "$d/agent.stdin" "$d/developer.prompt"; printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'; say developer.2 'pushed'
SCALE=0.01 run --issue 9 --max-iterations 4
assert_eq "reviewer developer qa reviewer developer" "$(agents)" "AC18 the round is not replayed on the moved head" "$(cat "$ERR")"
assert_eq "$CLEAN" "$(cat "$STUB_DIR/seen" 2>/dev/null)" "AC18 QA's checkout holds none of the saved work"
assert_contains "$(cat "$STUB_DIR/refs" 2>/dev/null)" "$REF" "AC18 the ref is still there"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "$(git rev-parse "$REF") ($REF)" "AC18 the next developer prompt names the ref and its commit"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "head-moved" "AC18 and why the work is not in the checkout"

# AC20 a docs edit reaches the PR: the replayed stage sees it as a change.
DOCS='action=dispatch stage=docs pr=12 issue=9'
fx "$DOCS" "$DOCS" "$END"
git branch -q "$BR"; git push -q origin "$BR"
printf '%s\n' "$BR" > "$STUB_DIR/pr-head-ref.12"; printf 'README.md\n' > "$STUB_DIR/pr-files.12"
hook docs.1 'printf "edited\n" >> README.md'; quota docs.1
hook docs.2 "$OK"; hook docs.2 'git diff --name-only > "$d/seen"; TALOS_ROLE=docs bash "'"$GS"'/pipeline-worktree.sh" commit-docs 12 -- README.md >&2 < /dev/null'
say docs.2 'docs updated'
run --issue 9 --max-iterations 2
assert_eq "docs docs" "$(agents)" "AC20 docs is asked for again" "$(cat "$ERR")"
assert_eq "README.md" "$(cat "$STUB_DIR/seen" 2>/dev/null)" "AC20 it finds the edit as an uncommitted change"
assert_eq "edited" "$(git -C "$ORIGIN" show "$BR:README.md" | tail -n 1)" "AC20 the edit is on the remote branch when docs is done"
git worktree list --porcelain | sed -n 's/^worktree //p' | tail -n +2 | while IFS= read -r _w; do git worktree remove --force "$_w"; done

# AC21 a forbidden tracked file was edited: named, nothing moved.
fx "$DEV" "$DEV"
hook developer.1 "$WORK"; hook developer.1 'printf "secret\n" >> key.pem'; quota developer.1
run --issue 9
assert_contains "$OUT" "stop reason=work-unsaved issue=9 path=" "AC21 the run stops work-unsaved" "$(cat "$ERR")"
assert_eq "1 secret three $BR " "$RC $(tail -n 1 key.pem) $(tail -n 1 work.txt) $(git symbolic-ref -q --short HEAD) $(refs)" "AC21 exit 1, the edits are still in the checkout, no ref"
assert_eq "9 NOT saved|" "$(handoff_wip)|$(refs)" "AC21 the status record says the work is not saved" "$(handoff_ended)"

# AC33 an edit of a tracked file the repo allows is saved like any other.
fx "$DEV" "$DEV" "$END"
cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "pm": false}, "pr": {"draft": false}, "merge": {"forbidden_files_allow": [".env.example"]}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
hook developer.1 "$WORK"; hook developer.1 'printf "E=2\n" > .env.example'; quota developer.1
hook developer.2 "$OK"; hook developer.2 'cat .env.example > "$d/seen"'; say developer.2 "$PR_URL"
run --issue 9 --max-iterations 1
assert_eq "developer developer E=2" "$(agents) $(cat "$STUB_DIR/seen" 2>/dev/null)" "AC33 the run waits, and the replayed developer finds the edit" "$OUT $(cat "$ERR")"

# AC22 a stage that had posted its result is not run twice: `next` is asked.
fx 'action=dispatch stage=pm issue=9' "$DEV" "$END"
cfg_json '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": false, "pm": true}, "pr": {"draft": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}'
quota pm.1; hook developer.1 "$OK"; say developer.1 "$PR_URL"
run --issue 9 --max-iterations 1
assert_eq "pm" "$(agents | cut -d' ' -f1-1)" "AC22 setup: the PM ran" "$(cat "$ERR")"
assert_eq "pm developer" "$(agents)" "AC22 the PM is not run again, and its pass is not counted"
fx "$REV" 'action=dispatch stage=qa pr=12 issue=9' "$END"
quota reviewer.1; hook qa.1 "$OK"; say qa.1 'PASS: ok'
run --issue 9 --max-iterations 1
assert_eq "reviewer qa" "$(agents)" "AC22 a review is asked for through next" "$(cat "$ERR")"
# AC22 in a batch: security's approval is on the head, so the round goes on.
fx "$REV" "$END"; cfg true
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong (the-reviewer-1681)'
hook security.1 'printf "{\"labels\": [{\"name\": \"security:approved\"}], \"state\": \"open\"}" > "$d/view-pr.12"'; quota security.1
hook developer.1 "$OK"; hook developer.1 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"'; say developer.1 'pushed'
run --issue 9 --max-iterations 2
assert_eq "reviewer security developer" "$(agents)" "AC22 a batch role whose approval is on the head is not run again" "$(cat "$ERR")"

# AC23 the wait names its runner and its end; removing the row ends it.
fx "$DEV" "$DEV" "$END"
mkdir -p .talos
hook developer.1 'python3 -I -c "import datetime, json
u = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=3000)
json.dump({n: {\"reason\": r, \"down_until\": u.strftime(\"%Y-%m-%dT%H:%M:%SZ\")} for n, r in ((\"claude\", \"provider-quota\"), (\"pi\", \"provider:exit75\"))}, open(\".talos/providers.json\", \"w\"))"'
quota developer.1 3000; hook developer.2 "$OK"; say developer.2 "$PR_URL"
printf 3 > "$STUB_DIR/probe.at"
printf '%s\n' 'printf "{\"pi\": {}}" > .talos/providers.json' > "$STUB_DIR/probe"
_at="$(date -u +%Y-%m-%dT%H)"
SCALE=0.01 run --issue 9 --max-iterations 1
_line="$(grep '^wait-retry ' "$ERR" | head -n 1)"
_end="$(sed -n 's/.* until=\([^ ]*\).*/\1/p' <<<"$_line")"
assert_contains "$_line" "wait-retry sleep=3000 reason=provider-quota attempt=1 runner=claude until=" "AC23 the wait line names the runner"
assert_contains "$_line" "/.talos/providers.json" "AC23 and the file"
assert_eq "yes" "$(python3 -I -c 'import datetime, sys
left = (datetime.datetime.strptime(sys.argv[1], "%Y-%m-%dT%H:%M:%SZ") - datetime.datetime.now(datetime.timezone.utc).replace(tzinfo=None)).total_seconds()
print("yes" if 2700 < left <= 3000 else left)' "$_end")" "AC23 and the time it ends"
assert_eq "developer developer" "$(agents)" "AC23 the run goes on once the row is removed" "$(cat "$ERR")"
_t="$(grep -c . "$STUB_DIR/ticks")"
if [ "$_t" -le 3 ]; then pass "AC23 within a few ticks of the removal"; else fail "AC23 within a few ticks of the removal" "ticks: $_t"; fi

# AC24 a quota replay uses the same base decision even if origin goes away.
fx "$DEV" "$END"
quota developer.1; hook developer.2 "$OK"; say developer.2 "$PR_URL"
mkdir -p "$HOME/.talos"
printf '{"agents":{"model":"first"}}' > "$HOME/.talos/talos.pipeline.json"
hook developer.2 'bash "$(dirname "$0")/pipeline-config.sh" agents.model > "$d/replayed-model"'
cat > "$SANDBOX/bin/git" <<'TALOS_gitQr81pLm5Tx'
#!/bin/sh
if [ "${1:-}" = ls-remote ] && [ -f "$STUB_DIR/ls-remote.fail" ]; then rm -f "$STUB_DIR/ls-remote.fail"; exit 128; fi
PATH="${PATH#*:}" exec git "$@"
TALOS_gitQr81pLm5Tx
chmod +x "$SANDBOX/bin/git"
hook developer.1 ': > "$d/ls-remote.fail"'
hook developer.1 'printf "%s" "{\"agents\":{\"model\":\"second\"}}" > "$HOME/.talos/talos.pipeline.json"'
( unset PIPELINE_CONFIG; run --issue 9 --max-iterations 1; printf '%s\n' "$OUT" > "$STUB_DIR/out" )
rm -f "$SANDBOX/bin/git"
assert_file_exists "$STUB_DIR/ls-remote.fail" "AC24 no second base lookup after the wait"
assert_eq first "$(cat "$STUB_DIR/replayed-model" 2>/dev/null)" "the quota replay keeps the interrupted stage's model"
rm -f "$HOME/.talos/talos.pipeline.json"
assert_eq "developer developer 1" "$(agents) $(count '^next')" "AC24 the stage is still replayed" "$(cat "$ERR" "$STUB_DIR/out")"
assert_eq "" "$(find "$SANDBOX/.git/talos" -name 'resume-*')" "AC24 no resume record is left"

# AC14 successive unread resets back off, never above 6 h.
fx "$DEV" "$END"
for _i in 1 2 3 4 5 6 7; do quota "developer.$_i" 900 unread; done
hook developer.8 "$OK"; say developer.8 "$PR_URL"
run --issue 9 --max-iterations 1
assert_eq "900 1800 3600 7200 14400 21600 21600" "$(sed -n 's/^wait-retry sleep=\([0-9]*\) reason=provider-quota.*/\1/p' "$ERR" | tr '\n' ' ' | sed 's/ $//')" \
  "AC14 three waits are 900, 1800, 3600 and none is above 21600"
assert_eq "7" "$(grep -c '^wait-retry .* reset=unread$' "$ERR")" "AC14 the wait lines say the reset was not read"
# AC14 the dated reset form, read on a fixed clock by the real agent script.
fx "$END"
_at="$(python3 -I -c 'import datetime; print(int(datetime.datetime(2026, 12, 25, 4, 0, tzinfo=datetime.timezone.utc).timestamp()))')"
agent() { printf 'p' | TALOS_NOW=$((_at + ${AT:--200000})) STUB_CLAUDE_EXIT=1 STUB_CLAUDE_STDOUT="$1" bash "$TALOS_ROOT/scripts/pipeline-agent.sh" developer - 2>&1 >/dev/null; }
assert_contains "$(agent "You've hit your limit · resets Dec 24 at 11pm (America/New_York)")" "provider-quota-exhausted retry_after_s=200000" \
  "AC14 the wait ends at the dated reset time"
assert_contains "$(agent "You've hit your limit · resets 11pm (America/New_York)")" "provider-quota-exhausted retry_after_s=$((200000 - 2 * 86400))" \
  "AC14 a clock time is read in the zone it names"
assert_contains "$(TZ=Asia/Tokyo agent "You've hit your limit · resets 11pm (America/New_York)")" "provider-quota-exhausted retry_after_s=$((200000 - 2 * 86400))" \
  "AC14 whatever the machine's own zone is"
# AC14 a clock time that passed in the last 2 hours is that reset, late, not tomorrow's.
for _case in "-1:1:read" "0:900:unread" "1:900:unread" "3700:900:unread" "7200:900:unread" "7201:79199:read"; do
  _s="${_case#*:}"
  assert_eq "reset=${_s#*:} retry_after_s=${_s%:*}" \
    "$(AT="${_case%%:*}" agent "You've hit your limit · resets 11pm (America/New_York)" | sed -n -e 's/^pipeline-agent: note reason=quota-limit .*\(reset=.*\)/\1/p' -e 's/^pipeline-agent: provider-quota-exhausted //p' | tr '\n' ' ' | sed 's/ $//')" \
    "AC14 resets 11pm, read ${_case%%:*} s after 11pm (midnight is at 3600)"
done
assert_contains "$(agent "You've hit your limit · resets 11pm (Mars/Olympus)")" "provider-quota-exhausted retry_after_s=900" "AC14 an unknown zone is an unread reset"
_out="$(agent "You've hit your limit")"
assert_contains "$_out" "note reason=quota-limit runner=claude reset=unread" "AC14 an unread reset is named"
assert_contains "$_out" "provider-quota-exhausted retry_after_s=900" "AC14 an unread reset is 900 s"

# #1736: have the real agent create the mark and the dispatch diagnostic.
# The driver must replay the interrupted dispatch, not wait on a sibling at
# restart or start a new pass through next.
for _key in claude profile:work:claude; do
  fx "$DEV" "$END"
  if [ "$_key" != claude ]; then
    base_cfg ', "agents":{"profile":"work","profiles":{"work":{"runner":"claude","model":"sonnet","mode":"native"}}}'
  fi
  agent "You've hit your limit" > "$STUB_DIR/quota.err"
  mv .talos/providers.json "$STUB_DIR/mark"
  hook developer.1 'cp "$d/mark" .talos/providers.json; cp "$d/quota.err" "$d/agerr"; printf 75 > "$d/agrc"'
  hook developer.2 "$OK"; say developer.2 "$PR_URL"
  # First change only a sibling, then remove the matching mark. Leave
  # unrelated entries until restart; bound a broken global wait at tick 6.
  export QUOTA_TEST_KEY="$_key"
  cat > "$STUB_DIR/probe" <<'PROBE'
python3 -I -c 'import json, os
p = ".talos/providers.json"
rows = json.load(open(p))
row = rows[os.environ["QUOTA_TEST_KEY"]]
rows.update({"profile:other:claude": row, "profile:work:pi": row})
json.dump(rows, open(p,"w"))'
echo 3 > "$d/probe.at"
cat > "$d/probe" <<'REMOVE'
python3 -I -c 'import json, os
p = ".talos/providers.json"
rows = json.load(open(p))
del rows[os.environ["QUOTA_TEST_KEY"]]
json.dump(rows, open(p,"w"))'
touch "$d/reset"
echo 6 > "$d/probe.at"
echo 'rm -f .talos/providers.json; touch "$d/late"' > "$d/probe"
REMOVE
PROBE
  SCALE=0.001 run --issue 9 --max-iterations 1
  assert_contains "$(grep '^wait-retry ' "$ERR")" "file=$(pwd)/.talos/providers.json" "$_key watches the agent's file"
  assert_file_exists "$STUB_DIR/reset" "$_key changing another connection does not wake the wait"
  assert_file_absent "$STUB_DIR/late" "$_key removal wakes the wait despite other marks"
  assert_eq "developer developer 1" "$(agents) $(count '^next')" "$_key replays the interrupted developer before routing" "$(cat "$ERR")"
  unset QUOTA_TEST_KEY
done

# AC17 run --stop ends the wait within a tick; a later run in another worktree,
# without --wait-retry, starts the developer on the saved work.
fx "$DEV" "$DEV" "$END"
hook developer.1 "$WORK"; quota developer.1 5000; hook developer.2 "$OK"; hook developer.2 "$SEEN"; say developer.2 "$PR_URL"
printf '%s\n' 'bash "'"$GS"'/talos-real.sh" run --stop > /dev/null' > "$STUB_DIR/probe"
SCALE=0.01 run --issue 9 --max-iterations 1
assert_contains "$OUT" "stop reason=stop-requested" "AC17 run --stop ends the run during the wait" "$(cat "$ERR")"
assert_eq "0 $REF" "$(grep -c . "$STUB_DIR/ticks") $(refs)" "AC17 within one tick, the work saved"
git worktree add -q --detach "$HOME/lane-1681" origin/main
( cd "$HOME/lane-1681" && rn --issue 9 --max-iterations 1 )
assert_eq "developer developer" "$(agents)" "AC17 the later run dispatches the developer" "$(cat "$ERR")"
assert_eq "$BACK" "$(cat "$STUB_DIR/seen" 2>/dev/null)" "AC17 on the saved work, in the other worktree"
git worktree remove --force "$HOME/lane-1681"

# AC32 a stage that does not start gives the work back: the ref is there again.
# Issue 7's run ends first, and an owner's question holds 9 between its two stages.
fx 'action=wait reason=owner issue=7 on=issue' "$DEV" 'action=wait reason=owner issue=9 on=issue' "$DEV" "$END"
rn --issue 7 --max-iterations 1
hook developer.1 "$WORK"; quota developer.1; rn --issue 9 --max-iterations 1
assert_eq "0 $REF" "$RC $(refs)" "AC32 without --wait-retry the work is saved and the run ends on the wait" "$OUT $(cat "$ERR")"
assert_contains "$OUT" "stop action=wait reason=provider-quota retry_after_s=2" "AC32 on the same line as before"
assert_eq "9 saved to a local ref" "$(handoff_wip)" "AC32 the status record's newest run is issue 9's, saved" "$(handoff_ended)"
_hold="$(handoff_ended | grep 'On hold')"
rn --issue 9 --max-iterations 1
assert_eq "developer|9 saved to a local ref|$REF three" "$(agents)|$(handoff_wip)|$(refs) $(git show "$REF:work.txt" 2>/dev/null | tail -n 1)" \
  "AC32 a restart the owner holds runs no stage, its record still says saved, and the ref has the work" "$(handoff_ended)"
_held="$(handoff_ended | grep 'On hold')"
if [ -n "$_held" ] && [ "$_held" != "$_hold" ]; then pass "AC32 and it says the issue is on hold"; else fail "AC32 and it says the issue is on hold" "before: $_hold | held: $_held"; fi
mv "$SANDBOX/templates/prompts/developer.md" "$SANDBOX/developer.md.off"
rn --issue 9 --max-iterations 1
mv "$SANDBOX/developer.md.off" "$SANDBOX/templates/prompts/developer.md"
assert_eq "developer $REF |" "$(agents) $(refs) $(git status --porcelain)|$(git symbolic-ref -q --short HEAD)" "AC32 a prompt that cannot be rendered: no stage, the work saved again" "$(cat "$ERR")"

# AC32 and so does one whose agent fails, whatever it exits with, a stage that
# changed the config included (#1687).
for _case in 69:provider-failed 75:provider-failed 1:dispatch-failed 70:dispatch-failed 78:config-mutated; do
  fx "$DEV" "$DEV" "$END"
  hook developer.1 "$WORK"; quota developer.1; rn --issue 9 --max-iterations 1
  hook developer.2 'printf "pipeline-agent: ended\n" > "$d/agerr"; printf '"${_case%%:*}"' > "$d/agrc"'; hook developer.2 "$SEEN"
  rn --issue 9 --max-iterations 1
  assert_contains "$OUT" "reason=${_case#*:}" "AC32 the agent ends ${_case%%:*}: the run stops as before" "$(cat "$ERR")"
  assert_eq "$BACK $REF |" "$(cat "$STUB_DIR/seen" 2>/dev/null) $(refs) $(git status --porcelain | sed 's/^ *\([A-Z]\) .*/\1/' | sort -r | tr '\n' '|' | sed 's/|$//')|$(git symbolic-ref -q --short HEAD)" \
    "AC32 the agent ends ${_case%%:*}: the work is saved again, the checkout is clean" "$(cat "$ERR")"
  assert_eq "9 saved to a local ref|$REF" "$(handoff_wip)|$(refs)" "AC32 the agent ends ${_case%%:*}: the status record agrees" "$(handoff_ended)"
done
# AC32 and when it cannot be saved again, the run says where it is.
fx "$DEV" "$DEV" "$END"
hook developer.1 "$WORK"; quota developer.1; rn --issue 9 --max-iterations 1
assert_eq "9 saved to a local ref|$REF" "$(handoff_wip)|$(refs)" "AC32 setup: the first run's record says saved" "$(handoff_ended)"
hook developer.2 'printf "secret\n" >> key.pem; printf "pipeline-agent: ended\n" > "$d/agerr"; printf 1 > "$d/agrc"'
rn --issue 9 --max-iterations 1
assert_eq "path=$(pwd)|1|three secret|" "$(sed -n 's/^talos.sh run: work-unsaved issue=9 //p' "$ERR")|$(grep -c 'key.pem' "$ERR")|$(tail -n 1 work.txt) $(tail -n 1 key.pem)|$(refs)" \
  "AC32 work that cannot be saved again stays, named once with its path" "$OUT $(cat "$ERR")"
assert_eq "9 NOT saved|" "$(handoff_wip)|$(refs)" "AC32 the newest record says not saved, whatever the older run's says" "$(handoff_ended)"
# AC32 and one that `run --stop --now` ends: a TERM to the run's own process group.
fx "$DEV" "$DEV" "$END"
hook developer.1 "$WORK"; quota developer.1; rn --issue 9 --max-iterations 1
hook developer.2 "$OK"; hook developer.2 "$SEEN"
hook developer.2 '[ "$(ps -o pgid= -p "$$" | tr -d " ")" != "$TALOS_RUN_PID" ] || { echo TERM >> "$d/journal"; kill -TERM -- "-$TALOS_RUN_PID"; sleep 20; }'
rn --issue 9 --max-iterations 1
assert_eq "1 $BACK $REF |" "$(count '^TERM$') $(cat "$STUB_DIR/seen" 2>/dev/null) $(refs) $(git status --porcelain)|$(git symbolic-ref -q --short HEAD)" "AC32 the run is ended while the stage works: the work is saved again" "$(cat "$ERR")"
# The same recovery path, interrupted through the run's own control channel.
fx "$DEV" "$DEV" "$END"
hook developer.1 "$WORK"
hook developer.1 'folder="${TALOS_LANE_STOP%/stop}"; bash "$d/../gs/talos.sh" run --stop "${folder##*/}" --now; sleep 10'
hook developer.2 "$OK"; hook developer.2 "$SEEN"; say developer.2 "$PR_URL"
rn --issue 9 --max-iterations 1
assert_eq "$REF" "$(refs)" "Stop now retained the developer's work"
rn --issue 9 --max-iterations 1
assert_eq "$BACK" "$(cat "$STUB_DIR/seen" 2>/dev/null)" "the next run restores the interrupted developer edits"
# AC32 and one the provider's rate limit stops between the restore and the agent.
fx "$REV" "$REV" "$END"
say reviewer.1 'CHANGES: 1 findings\n1. work.txt:1 wrong'
hook developer.1 "$WORK"; quota developer.1; rn --issue 9 --max-iterations 1
rm -f "$STUB_DIR/agerr" "$STUB_DIR/agrc"
printf 'pipeline-vcs: rate-limited provider=github retry_after_s=60\n' > "$STUB_DIR/assign-pr.12.err"; printf 7 > "$STUB_DIR/assign-pr.12.rc"
rn --issue 9 --max-iterations 1
assert_contains "$OUT" "reason=rate-limited" "AC32 setup: the rate limit ends the run before the agent" "$(cat "$ERR")"
assert_eq "reviewer developer $REF " "$(agents) $(refs) $(git status --porcelain)" "AC32 the work is saved again then too" "$(cat "$ERR")"

# Files written before the issue's branch is made are saved and come back.
fx "$DEV" "$DEV" "$END"
hook developer.1 'printf "new\n" > new.txt'; quota developer.1
hook developer.2 "$OK"; hook developer.2 "$SEEN"; hook developer.2 'cp "$d/agent.stdin" "$d/developer.prompt"'; say developer.2 "$PR_URL"
printf '%s\n' 'git status --porcelain > "$d/during"' > "$STUB_DIR/probe"
SCALE=0.01 run --issue 9 --max-iterations 1
assert_eq "" "$(cat "$STUB_DIR/during")" "AC16 a new file from before the branch does not stay in the checkout" "$(cat "$ERR")"
assert_eq "|init|new.txt |one|new" "$(cat "$STUB_DIR/seen" 2>/dev/null)" "AC16 it is back for the next developer"
assert_contains "$(cat "$STUB_DIR/developer.prompt" 2>/dev/null)" "on no issue branch yet" "AC16 whose prompt says that no branch was made"
finish
