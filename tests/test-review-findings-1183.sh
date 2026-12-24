#!/usr/bin/env bash
# test-review-findings-1183.sh -- the three live findings of the #1181 review
# (#1183): a stage that judges a PR never takes its role profile from the
# driver's checkout, the raw editor's pending list prints no literal secret, and
# a default branch with a slash is kept whole.
#   AC1  reviewer, security, adversarial and unclamped QA get the base profile
#   AC2  for them a base that cannot be fetched or read stops the run
#   AC3  the clamped QA pins before qa-run; the other roles resolve in cwd (same)
#   AC4  diff() masks a literal at or below a secret-typed key
#   AC5  diff() keeps non-secret values and the markers (same)
#   AC6  origin/HEAD on release/v2 gives BASE_BRANCH=release/v2
#   AC7  every script strips only the refs/remotes/origin/ prefix
#   AC8  main, a set base_branch and no origin/HEAD (same)
# AC9 is prose. Every test runs on stubs under make_sandbox: no GitHub write, no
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
cp "$TALOS_ROOT"/scripts/* "$GS/" 2>/dev/null
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1183Vn3Kq8Rt'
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
TALOS_stubbody1183Vn3Kq8Rt
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
# qa-run is answered by the stub (hook.prerun); every other verb is the real one.
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1183Hw6Pz2Md'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
[ "${1:-}" = qa-run ] || exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
printf 'criteria %s\n' "$*" >> "$d/journal"
if [ -f "$d/hook.prerun" ]; then . "$d/hook.prerun"; fi
exit 0
TALOS_stubcrit1183Hw6Pz2Md
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1183Jc9Lf4Xb'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf 'status-file collect\n' >> "$d/journal"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
TALOS_stubstatus1183Jc9Lf4Xb

# The claude stub keeps each stage's prompt as prompt.<role>.<n>.
cat > "$SANDBOX/claude-hook" <<'TALOS_claudehook1183Ty5Gd7Ws'
d="${STUB_DIR:?}"
cnt=1
while [ -f "$d/prompt.${TALOS_ROLE:?}.$cnt" ]; do cnt=$((cnt + 1)); done
mv "$d/claude.prompt" "$d/prompt.$TALOS_ROLE.$cnt"
printf 'agent %s\n' "$TALOS_ROLE" >> "$d/journal"
if [ -f "$d/message.$TALOS_ROLE.$cnt" ]; then STUB_CLAUDE_STDOUT="$(cat "$d/message.$TALOS_ROLE.$cnt")"; fi
if [ -f "$d/hook.$TALOS_ROLE.$cnt" ]; then . "$d/hook.$TALOS_ROLE.$cnt"; fi
TALOS_claudehook1183Ty5Gd7Ws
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

# profile <path> <marker>: a role file whose body is the marker.
profile() {
  mkdir -p "$(dirname "$1")"
  printf -- '---\nname: x\n---\n%s\n' "$2" > "$1"
}

spec() {
  {
    printf '**PM spec:** greeting\n\n**Acceptance criteria:**\n'
    printf -- '- [ ] AC1 `greet` prints hello (test)\n\n'
    printf '%s\n' '**Tests:** `tests/test-a.sh`'
  } > "$SANDBOX/spec.md"
  python3 -I -c 'import json, sys
print(json.dumps({"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open",
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$SANDBOX/spec.md" > "$STUB_DIR/view-issue.9"
}

# fixture <collect stage> <draft true|false> [<verify timeout ms>]: PR 12 of
# issue 9 at that stage; no repo role profile yet, the install holds one per role.
fixture() {
  local r
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE" "${LEASE:?}.lock.d"
  rm -rf "${SANDBOX:?}/.talos" "${SANDBOX:?}/.claude" "${SANDBOX:?}/.agents"
  for r in validator developer qa reviewer security adversarial; do
    profile "$SANDBOX/agents/$r.md" "INSTALL-$r-PROFILE-1183"
  done
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true, "adversarial": true}, "pr": {"draft": %s}, "comments": {"enabled": false}, "verify": {"timeout_ms": %s, "ci_wait_s": 900}}' \
    "$2" "${3:-600000}" > "$SANDBOX/talos.pipeline.json"
  printf '0\n' > "$STUB_DIR/events.cost.line.rc"; printf 'spend: 12 tokens' > "$STUB_DIR/events.cost.line.out"
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' \
    "$1" > "$STUB_DIR/collect.json"
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  spec
  printf 'APPROVED: fine\n' > "$STUB_DIR/message.reviewer.1"
  printf 'CLEAR: fine\n' > "$STUB_DIR/message.security.1"
  printf 'CLEAR: fine\n' > "$STUB_DIR/message.adversarial.1"
  printf 'PASS: verified\n' > "$STUB_DIR/message.qa.1"
  base_ref
}
# judge <role> [<verify timeout ms>]: the fixture whose next dispatch is <role>.
judge() {
  case "$1" in
    qa) fixture ready true "${2:-600000}" ;;
    *) fixture "$1" false "${2:-600000}" ;;
  esac
}
rn() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$RUN" run --max-iterations "${1:-1}" 2>"$ERR")"; RC=$?; }

# ── AC1: the base's profile, never the checkout's ────────────────────────────
for role in reviewer security adversarial qa; do
  judge "$role"
  profile "$SANDBOX/.claude/agents/$role.md" "BASE-$role-PROFILE-1183"
  base_ref ".claude/agents/$role.md"
  profile "$SANDBOX/.claude/agents/$role.md" "CHECKOUT-$role-PROFILE-1183"
  rn
  assert_contains "$(prompt "$role.1")" "BASE-$role-PROFILE-1183" "AC1 $role gets the override origin/main holds" "$(stop_text)"
  assert_not_contains "$(prompt "$role.1")" "CHECKOUT-" "AC1 $role: the checkout's edit never reaches the prompt"
  assert_eq "0" "$(jcount '^criteria qa-run')" "AC1 $role: no pre-run for an unclamped stage"

  judge "$role"
  profile "$SANDBOX/.agents/talos/agents/$role.md" "BASE-NEUTRAL-$role-PROFILE-1183"
  base_ref ".agents/talos/agents/$role.md"
  profile "$SANDBOX/.claude/agents/$role.md" "CHECKOUT-$role-PROFILE-1183"
  rn
  assert_contains "$(prompt "$role.1")" "BASE-NEUTRAL-$role-PROFILE-1183" "AC1 $role gets the base .agents/talos/agents override" "$(stop_text)"
  assert_not_contains "$(prompt "$role.1")" "CHECKOUT-" "AC1 $role: a checkout-only .claude/agents file does not outrank it"

  judge "$role"
  profile "$SANDBOX/.claude/agents/$role.md" "CHECKOUT-$role-PROFILE-1183"
  profile "$SANDBOX/.agents/talos/agents/$role.md" "CHECKOUT-NEUTRAL-$role-PROFILE-1183"
  rn
  assert_contains "$(prompt "$role.1")" "INSTALL-$role-PROFILE-1183" "AC1 $role gets the install's profile when the base has no override" "$(stop_text)"
  assert_not_contains "$(prompt "$role.1")" "CHECKOUT-" "AC1 $role: checkout-only overrides never reach the prompt"
done

# ── AC2: a base that cannot be fetched or read ───────────────────────────────
unread() {  # <label>
  assert_eq "1" "$RC" "AC2 $1 stops the run" "$(stop_text)"
  assert_eq "0" "$(jcount '^agent ')" "AC2 $1: no agent is dispatched"
  assert_contains "$(stop_text)" "reason=role-profile" "AC2 $1: naming the role profile"
}
for role in reviewer security adversarial qa; do
  judge "$role"
  profile "$SANDBOX/.claude/agents/$role.md" "CHECKOUT-$role-PROFILE-1183"
  git -C "$SANDBOX" remote set-url origin "$SANDBOX/gone.git"
  rn
  git -C "$SANDBOX" remote set-url origin "$ORIGIN"
  unread "$role, a failed fetch of the base"

  judge "$role"
  git -C "$ORIGIN" update-ref -d refs/heads/main
  rn
  unread "$role, a base branch origin does not have"
done

# ── AC3: the clamped QA's pin, and the roles that do not judge (same) ────────
# The pin is taken before qa-run: a base gone by the time it returns changes
# nothing.
judge qa 2400000
profile "$SANDBOX/.claude/agents/qa.md" BASE-qa-PROFILE-1183
base_ref .claude/agents/qa.md
profile "$SANDBOX/.claude/agents/qa.md" CHECKOUT-qa-PROFILE-1183
printf 'git -C "%s" update-ref -d refs/heads/main\n' "$ORIGIN" > "$STUB_DIR/hook.prerun"
rn
assert_eq "1" "$(jcount '^criteria qa-run 9 12$')" "AC3 the clamped QA's pre-run ran"
assert_contains "$(prompt qa.1)" "BASE-qa-PROFILE-1183" "AC3 its profile was pinned before qa-run" "$(stop_text)"
assert_not_contains "$(prompt qa.1)" "CHECKOUT-" "AC3 ... and nothing of the checkout's reaches the prompt"

# The developer and validator resolve in their cwd, .claude/agents first, and
# need no base at all.
fixture ready true
printf 'FAIL: it broke\n' > "$STUB_DIR/message.qa.1"
profile "$SANDBOX/.claude/agents/developer.md" CHECKOUT-developer-PROFILE-1183
profile "$SANDBOX/.agents/talos/agents/developer.md" CHECKOUT-NEUTRAL-developer-PROFILE-1183
printf 'https://github.com/acme/widget/pull/12\nfixed\n' > "$STUB_DIR/message.developer.1"
printf 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.1"
# Lose the base after QA without changing the run's guarded project identity.
printf 'git -C "%s" update-ref -d refs/heads/main\ngit -C "%s" update-ref -d refs/remotes/origin/main\n' \
  "$ORIGIN" "$SANDBOX" > "$STUB_DIR/hook.qa.1"
rn 2
assert_contains "$(prompt developer.1)" "CHECKOUT-developer-PROFILE-1183" "AC3 the developer resolves .claude/agents in its cwd" "$(stop_text)"
assert_not_contains "$(prompt developer.1)" "NEUTRAL-" "AC3 ... which comes first"

fixture ready true
printf '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[9],"held":[],"inflight":[],"owners":[],"capped":[],"priority":{}}' > "$STUB_DIR/collect.json"
printf '{"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open", "comments": []}' > "$STUB_DIR/view-issue.9"
profile "$SANDBOX/.claude/agents/validator.md" CHECKOUT-validator-PROFILE-1183
printf 'CONFIRMED: real\n' > "$STUB_DIR/message.validator.1"
git -C "$SANDBOX" remote set-url origin "$SANDBOX/gone.git"
rn
git -C "$SANDBOX" remote set-url origin "$ORIGIN"
assert_contains "$(prompt validator.1)" "CHECKOUT-validator-PROFILE-1183" "AC3 the validator resolves .claude/agents in its cwd" "$(stop_text)"

# ── AC4 / AC5: the raw editor's pending list ─────────────────────────────────
# pending <old json> <new json>: diff()'s lines as "key|before|after".
pending() {
  python3 -I -B -c 'import json, sys
sys.path.insert(0, sys.argv[1])
import talos_settings_raw as raw
for one in raw.diff(json.loads(sys.argv[2]), json.loads(sys.argv[3])):
    print("%s|%s|%s" % (one["key"], one["before"], one["after"]))' "$TALOS_ROOT/scripts" "$1" "$2" 2>&1
}
assert_eq 'notifications.slack.webhook|<masked>|"env:X"' \
  "$(pending '{"notifications":{"slack":{"webhook":"literal-on-disk"}}}' '{"notifications":{"slack":{"webhook":"env:X"}}}')" \
  "AC4 a literal being replaced shows as <masked>"
for key in slack.webhook discord.webhook teams.webhook slack.bot_token discord.bot_token buzz.bot_key; do
  n="${key%%.*}"; k="${key#*.}"
  out="$(pending "{\"notifications\":{\"$n\":{\"$k\":\"old-literal-1183\"}}}" "{\"notifications\":{\"$n\":{\"$k\":\"new-literal-1183\"}}}")"
  assert_eq "notifications.$key|<masked>|<masked>" "$out" "AC4 notifications.$key masks before and after"
done
assert_eq 'notifications.slack.webhook.url|(unset)|<masked>' \
  "$(pending '{}' '{"notifications":{"slack":{"webhook":{"url":"nested-literal-1183"}}}}')" \
  "AC4 a leaf below a secret-typed key is masked"
assert_eq 'notifications.slack.webhook|<masked>|(removed)' \
  "$(pending '{"notifications":{"slack":{"webhook":["listed-literal-1183"]}}}' '{}')" \
  "AC4 a list at a secret-typed key is masked"
assert_eq 'notifications.slack.webhook|"env:A"|<masked>' \
  "$(pending '{"notifications":{"slack":{"webhook":"env:A"}}}' '{"notifications":{"slack":{"webhook":"env:A and-literal-1183"}}}')" \
  "AC4 a value that only starts like a reference is masked"

assert_eq 'base_branch|"main"|"release/v2"' "$(pending '{"base_branch":"main"}' '{"base_branch":"release/v2"}')" \
  "AC5 a non-secret key keeps before and after"
assert_eq 'notifications.slack_channel|(unset)|"C123"' "$(pending '{}' '{"notifications":{"slack_channel":"C123"}}')" \
  "AC5 the (unset) marker stays"
assert_eq 'notifications.cmd|"say"|(removed)' "$(pending '{"notifications":{"cmd":"say"}}' '{}')" \
  "AC5 the (removed) marker stays"
assert_eq 'notifications.slack.webhook|(unset)|"env:X"' \
  "$(pending '{}' '{"notifications":{"slack":{"webhook":"env:X"}}}')" "AC5 (unset) stays on a secret-typed key too"

# ── AC6 / AC8: the default branch ────────────────────────────────────────────
env_base() { bash "$TALOS_ROOT/scripts/talos.sh" env 2>"$ERR" | grep '^BASE_BRANCH='; }
printf '{"vcs": {"provider": "github"}}' > "$SANDBOX/talos.pipeline.json"
git -C "$SANDBOX" symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/release/v2
assert_eq "BASE_BRANCH=release/v2" "$(env_base)" "AC6 a default branch with a slash is kept whole"
git -C "$SANDBOX" symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/main
assert_eq "BASE_BRANCH=main" "$(env_base)" "AC8 origin/HEAD on main gives main"
printf '{"vcs": {"provider": "github"}, "base_branch": "develop"}' > "$SANDBOX/talos.pipeline.json"
assert_eq "BASE_BRANCH=develop" "$(env_base)" "AC8 a set base_branch wins"
printf '{"vcs": {"provider": "github"}}' > "$SANDBOX/talos.pipeline.json"
git -C "$SANDBOX" symbolic-ref --delete refs/remotes/origin/HEAD
assert_eq "BASE_BRANCH=main" "$(env_base)" "AC8 with no origin/HEAD it is main"

# ── AC7: every script strips only the prefix ─────────────────────────────────
sites="$(grep -h 'symbolic-ref refs/remotes/origin/HEAD' "$TALOS_ROOT"/scripts/*.sh)"
assert_eq "" "$(printf '%s\n' "$sites" | grep -F "sed 's|.*/||'")" "AC7 no script shortens origin/HEAD to its last segment"
assert_eq "8" "$(printf '%s\n' "$sites" | grep -cF "sed 's|^refs/remotes/origin/||'")" \
  "AC7 each of the eight sites strips only the refs/remotes/origin/ prefix"

finish
