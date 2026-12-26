#!/usr/bin/env bash
# test-qa-profile-pin-1169.sh -- under `talos.sh run` a clamped QA's checkout can
# already be on the PR head (the developer branched there; the driver's qa-run
# leaves it there), so QA's role profile never comes from the working tree: the
# repo's override is read from origin/<base>, else the install's profile (#1169).
#   AC6  a clamped QA's prompt carries the base profile, none of the PR head's;
#        a base that cannot be fetched or read stops the run
#   AC7  an unclamped QA has no pre-run and gets the base's profile too (#1183);
#        the developer resolves its own
# AC8 is prose. Every test runs on stubs under make_sandbox: no GitHub write, no
# LLM call. pipeline-agent.sh is the real one; the claude CLI is the stub.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
unset TALOS_ROLE_PROFILE
ERR="$SANDBOX/stderr"

GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
export STUB_PROMPT_DIR="$STUB_DIR"
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates" "$SANDBOX/agents"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1169Tz4Lm'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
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
TALOS_stubbody1169Tz4Lm
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
# qa-run is answered by the stub: it does to the checkout what the PR head's
# checkout would (hook.prerun). Every other verb is the real script's.
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1169Qb8Wn'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
[ "${1:-}" = qa-run ] || exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
printf 'criteria %s\n' "$*" >> "$d/journal"
if [ -f "$d/hook.prerun" ]; then . "$d/hook.prerun"; fi
exit 0
TALOS_stubcrit1169Qb8Wn
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1169Hd2Rk'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf 'status-file collect\n' >> "$d/journal"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
TALOS_stubstatus1169Hd2Rk

# The claude stub keeps each stage's prompt as prompt.<role>.<n> and answers
# with message.<role>.<n>.
cat > "$SANDBOX/claude-hook" <<'TALOS_claudehook1169Vp6Js'
d="${STUB_DIR:?}"
cnt=1
while [ -f "$d/prompt.${TALOS_ROLE:?}.$cnt" ]; do cnt=$((cnt + 1)); done
mv "$d/claude.prompt" "$d/prompt.$TALOS_ROLE.$cnt"
printf 'agent %s\n' "$TALOS_ROLE" >> "$d/journal"
printf '%s' "${TALOS_ROLE_PROFILE:-}" > "$d/env.$TALOS_ROLE.$cnt"
if [ -f "$d/message.$TALOS_ROLE.$cnt" ]; then STUB_CLAUDE_STDOUT="$(cat "$d/message.$TALOS_ROLE.$cnt")"; fi
if [ -f "$d/hook.$TALOS_ROLE.$cnt" ]; then . "$d/hook.$TALOS_ROLE.$cnt"; fi
TALOS_claudehook1169Vp6Js
export STUB_CLAUDE_HOOK='. "$SANDBOX/claude-hook"'
export SANDBOX

# origin is a local bare repo, so the driver's fetch of the base really runs.
ORIGIN="$SANDBOX/origin.git"
git init -q --bare "$ORIGIN"
git -C "$SANDBOX" remote set-url origin "$ORIGIN"
# base_ref [path]...: origin's main holds exactly these sandbox files; there is
# no local tracking ref, so only a fetch can show them.
base_ref() {
  local tree commit
  rm -f "$SANDBOX/.base-index"
  [ "$#" -eq 0 ] || GIT_INDEX_FILE="$SANDBOX/.base-index" git -C "$SANDBOX" add -f -- "$@"
  tree="$(GIT_INDEX_FILE="$SANDBOX/.base-index" git -C "$SANDBOX" write-tree)"
  commit="$(git -C "$SANDBOX" commit-tree "$tree" -m base)"
  git -C "$SANDBOX" push -q -f "$ORIGIN" "$commit:refs/heads/main"
  git -C "$SANDBOX" update-ref -d refs/remotes/origin/main
}

RUN="$GS/talos.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
jcount() { journal | grep -c "$1"; }
stop_text() { printf '%s\n' "$OUT"; cat "$ERR"; }
prompt() { cat "$STUB_DIR/prompt.$1" 2>/dev/null; }

spec() {
  {
    printf '**PM spec:** greeting\n\n**Acceptance criteria:**\n'
    printf -- '- [ ] AC1 `greet` prints hello (test)\n- [ ] AC2 `greet` prints bye (test)\n\n'
    printf '%s\n' '**Tests:** `tests/test-a.sh`'
  } > "$SANDBOX/spec.md"
  python3 -I -c 'import json, sys
print(json.dumps({"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open",
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$SANDBOX/spec.md" > "$STUB_DIR/view-issue.9"
}

# profile <path> <marker>: a role file whose body is the marker.
profile() {
  mkdir -p "$(dirname "$1")"
  printf -- '---\nname: x\n---\n%s\n' "$2" > "$1"
}

# fixture TIMEOUT_MS: PR 12 of issue 9, ready for QA; no repo role profile yet,
# the install's agents/ holds one per role.
fixture() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE" "${LEASE:?}.lock.d"
  rm -rf "${SANDBOX:?}/.talos" "${SANDBOX:?}/.claude" "${SANDBOX:?}/.agents"
  profile "$SANDBOX/agents/qa.md" INSTALL-QA-PROFILE-1169
  profile "$SANDBOX/agents/developer.md" INSTALL-DEV-PROFILE-1169
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "comments": {"enabled": false}, "verify": {"timeout_ms": %s, "ci_wait_s": 900}}' \
    "$1" > "$SANDBOX/talos.pipeline.json"
  printf '0\n' > "$STUB_DIR/events.cost.line.rc"; printf 'spend: 12 tokens' > "$STUB_DIR/events.cost.line.out"
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  spec
  printf 'PASS: verified\n' > "$STUB_DIR/message.qa.1"
  base_ref
}
# pr_head <path> <marker>: the pre-run's checkout leaves this profile in its cwd.
pr_head() {
  printf 'mkdir -p "$(dirname "%s")" && printf "%%s\\n" "%s" > "%s"\n' "$1" "$2" "$1" >> "$STUB_DIR/hook.prerun"
}
rn() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$RUN" run --max-iterations "${1:-1}" 2>"$ERR")"; RC=$?; }

# ── AC6: a clamped QA ────────────────────────────────────────────────────────
fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
base_ref .claude/agents/qa.md
pr_head .claude/agents/qa.md PR-HEAD-QA-PROFILE-1169
rn
assert_eq "1" "$(jcount '^criteria qa-run 9 12$')" "AC6 the pre-run ran"
assert_contains "$(prompt qa.1)" "BASE-QA-PROFILE-1169" "AC6 the QA prompt carries the base .claude/agents/qa.md" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD-QA-PROFILE-1169" "AC6 ... and nothing of the PR head's"
assert_eq "" "$(cat "$STUB_DIR/env.qa.1" 2>/dev/null)" "AC6 the QA agent's own environment does not carry the pin on"

fixture 2400000
profile "$SANDBOX/.agents/talos/agents/qa.md" BASE-NEUTRAL-QA-PROFILE-1169
base_ref .agents/talos/agents/qa.md
pr_head .agents/talos/agents/qa.md PR-HEAD-NEUTRAL-QA-PROFILE-1169
pr_head .claude/agents/qa.md PR-HEAD-QA-PROFILE-1169
rn
assert_contains "$(prompt qa.1)" "BASE-NEUTRAL-QA-PROFILE-1169" "AC6 the base .agents/talos/agents/qa.md holds against both PR head files" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD" "AC6 ... and nothing of the PR head's reaches the prompt"

fixture 2400000
pr_head .agents/talos/agents/qa.md PR-HEAD-NEUTRAL-QA-PROFILE-1169
pr_head .claude/agents/qa.md PR-HEAD-QA-PROFILE-1169
rn
assert_contains "$(prompt qa.1)" "INSTALL-QA-PROFILE-1169" "AC6 with no repo override on the base the install's profile is used" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD" "AC6 ... though the PR head adds both overrides"

# The checkout is already on the PR branch before the pre-run: the developer
# committed there, or an earlier qa-run left it there.
fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
base_ref .claude/agents/qa.md
profile "$SANDBOX/.claude/agents/qa.md" PR-HEAD-QA-PROFILE-1169
rn
assert_contains "$(prompt qa.1)" "BASE-QA-PROFILE-1169" "AC6 with the checkout already on the PR branch the base profile is used" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD" "AC6 ... and nothing of the PR branch's edit reaches the prompt"

fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" PR-HEAD-QA-PROFILE-1169
profile "$SANDBOX/.agents/talos/agents/qa.md" PR-HEAD-NEUTRAL-QA-PROFILE-1169
profile "$SANDBOX/.claude/talos/agents/qa.md" PR-HEAD-VENDORED-QA-PROFILE-1169
mkdir -p "$SANDBOX/.claude/talos/scripts"
: > "$SANDBOX/.claude/talos/scripts/pipeline-vcs.sh"
rn
assert_contains "$(prompt qa.1)" "INSTALL-QA-PROFILE-1169" "AC6 overrides only the PR branch adds give the install's profile" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD" "AC6 ... not them, nor an install the branch vendors"

# A symlink on the base ref is no profile.
fixture 2400000
mkdir -p "$SANDBOX/.claude/agents"
ln -s ../../elsewhere.md "$SANDBOX/.claude/agents/qa.md"
base_ref .claude/agents/qa.md
profile "$SANDBOX/elsewhere.md" PR-HEAD-LINKED-QA-PROFILE-1169
rn
assert_contains "$(prompt qa.1)" "INSTALL-QA-PROFILE-1169" "AC6 a symlinked override on the base is skipped" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD" "AC6 ... and its target is not read"

# The pre-run runs the PR's code, which is told a path in the run's scratch.
fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
base_ref .claude/agents/qa.md
printf '%s\n' 'printf "PR-HEAD-QA-PROFILE-1169\n" > "${TALOS_QA_RESULTS%/*}/qa-profile.md"' > "$STUB_DIR/hook.prerun"
rn
assert_contains "$(prompt qa.1)" "BASE-QA-PROFILE-1169" "AC6 a file the pre-run leaves in the scratch does not replace the pin" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "PR-HEAD" "AC6 ... and none of its text reaches the prompt"

# No profile to pin: the run stops, it never falls back to the PR's tree.
fixture 2400000
rm -f "${SANDBOX:?}/agents/qa.md"
profile "$SANDBOX/.claude/agents/qa.md" PR-HEAD-QA-PROFILE-1169
pr_head .claude/agents/qa.md PR-HEAD-QA-PROFILE-1169
rn
assert_eq "1" "$RC" "AC6 no base or install profile stops the run" "$(stop_text)"
assert_eq "0" "$(jcount '^agent qa$')" "AC6 ... and QA is not dispatched on the PR head's file"
assert_eq "0" "$(jcount '^criteria qa-run')" "AC6 ... nor is the pre-run started"
assert_contains "$(stop_text)" "reason=role-profile" "AC6 ... naming the role profile"

# A base that cannot be read is not "no override on the base": the run stops.
unread() {
  assert_eq "1" "$RC" "AC6 $1 stops the run" "$(stop_text)"
  assert_eq "0" "$(jcount '^agent qa$')" "AC6 ... $1: QA is not dispatched on the install's profile"
  assert_eq "0" "$(jcount '^criteria qa-run')" "AC6 ... $1: nor is the pre-run started"
  assert_contains "$(stop_text)" "reason=role-profile" "AC6 ... $1: naming the role profile"
}

# The fetch fails although an earlier one left a tracking ref, which may be stale.
fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
base_ref .claude/agents/qa.md
git -C "$SANDBOX" update-ref refs/remotes/origin/main "$(git -C "$ORIGIN" rev-parse refs/heads/main)"
git -C "$SANDBOX" remote set-url origin "$SANDBOX/gone.git"
rn
git -C "$SANDBOX" remote set-url origin "$ORIGIN"
unread "a failed fetch of the base"

fixture 2400000
git -C "$ORIGIN" update-ref -d refs/heads/main
rn
unread "a base branch origin does not have"

# The base resolves but its tree cannot be listed.
REAL_GIT="$(command -v git)"
export REAL_GIT
mkdir -p "$SANDBOX/badgit"
cat > "$SANDBOX/badgit/git" <<'TALOS_badgit1169Rw5Xc'
#!/usr/bin/env bash
if [ "${1:-}" = ls-tree ]; then
  case "$*" in *agents/qa.md*) echo 'fatal: stub: unable to read tree' >&2; exit 128 ;; esac
fi
exec "${REAL_GIT:?}" "$@"
TALOS_badgit1169Rw5Xc
chmod +x "$SANDBOX/badgit/git"
fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
base_ref .claude/agents/qa.md
OLD_PATH="$PATH"
PATH="$SANDBOX/badgit:$PATH"
rn
PATH="$OLD_PATH"
unread "a failed ls-tree of the base"

# ── AC7: no pre-run, and the other roles ─────────────────────────────────────
fixture 600000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
profile "$SANDBOX/.agents/talos/agents/qa.md" BASE-NEUTRAL-QA-PROFILE-1169
base_ref .claude/agents/qa.md .agents/talos/agents/qa.md
printf '%s\n' AMBIENT-PROFILE-1169 > "$SANDBOX/ambient.md"
TALOS_ROLE_PROFILE="$SANDBOX/ambient.md"; export TALOS_ROLE_PROFILE
rn
unset TALOS_ROLE_PROFILE
assert_eq "0" "$(jcount '^criteria qa-run')" "AC7 an unclamped QA has no pre-run"
assert_contains "$(prompt qa.1)" "BASE-QA-PROFILE-1169" "AC7 it gets the base's profile, .claude/agents first" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "AMBIENT-PROFILE-1169" "AC7 ... and an ambient TALOS_ROLE_PROFILE does not stand in under run"

# A clamped QA that fails: the developer of the fix round resolves its own.
fixture 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-QA-PROFILE-1169
profile "$SANDBOX/.claude/agents/developer.md" BASE-DEV-PROFILE-1169
printf 'FAIL: it broke\n' > "$STUB_DIR/message.qa.1"
printf 'https://github.com/acme/widget/pull/12\nfixed\n' > "$STUB_DIR/message.developer.1"
printf 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.1"
rn 2
assert_contains "$(prompt developer.1)" "BASE-DEV-PROFILE-1169" "AC7 the developer after a clamped QA resolves its own profile" "$(stop_text)"
assert_not_contains "$(prompt developer.1)" "BASE-QA-PROFILE-1169" "AC7 ... never the one pinned for QA"

finish
