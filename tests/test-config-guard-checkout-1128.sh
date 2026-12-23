#!/usr/bin/env bash
# test-config-guard-checkout-1128.sh -- the #754 config guard no longer reads a
# clean checkout of another commit as a config mutation (#1128).
#   AC1  the stage detaches HEAD at a commit with a different tracked repo config
#   AC2  ... at a commit that tracks no repo config
#   AC3  `talos.sh run`'s pre-run qa-run does the same: QA is dispatched
#   AC4  HEAD moved, then the config edited away from that commit's copy, also
#        when the stage commits the edit: 78 (same)
#   AC5  the config edited without moving HEAD: 78 (same)
#   AC6  HEAD moved and the user-level config changed: 78 (same)
# AC7 is prose. Every test runs on stubs under make_sandbox: no GitHub write, no
# LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
install_talos

AGENT="$HOME/.talos/scripts/pipeline-agent.sh"
export RUNNER_LOG="$SANDBOX/runner.log"
export TALOS_RETRY_SLEEP_SCALE=0
ERR="$SANDBOX/agent.err"
USER_CFG="$HOME/.talos/talos.pipeline.json"
REPO_CFG="$PWD/talos.pipeline.json"
printf '{"roles": {"pm": true}}\n' > "$USER_CFG"
unset PIPELINE_CONFIG

# Three commits: START and OTHER track different repo configs, NONE tracks none.
commit() { git commit -q --allow-empty -m "$1" && git rev-parse HEAD; }
printf 'base\n' > base.txt
printf '{}\n' > "$REPO_CFG"
git add base.txt talos.pipeline.json
START="$(commit start)"
printf '{"issues": {"max_parallel": 1}}\n' > "$REPO_CFG"
git add talos.pipeline.json
OTHER="$(commit other)"
git rm -q talos.pipeline.json
NONE="$(commit none)"

# run_stage HOOK: from a clean START, a developer stage whose runner runs HOOK.
run_stage() {
  git checkout -q -f --detach "$START"
  : > "$RUNNER_LOG"
  STUB_CLAUDE_HOOK="$1" bash "$AGENT" developer "the task text" >/dev/null 2>"$ERR" </dev/null
  RC=$?
  STDERR="$(cat "$ERR")"
}

# ── AC1: a checkout of a commit with a different tracked config ──────────────
run_stage "git checkout -q --detach $OTHER"
assert_eq "$OTHER" "$(git rev-parse HEAD)" "AC1 the stage left HEAD at the other commit"
assert_eq "0" "$RC" "AC1 a checkout that changes the tracked repo config is not exit 78"
assert_not_contains "$STDERR" "reason=config-mutated" "AC1 ... and prints no config-mutated line"

# ── AC2: a checkout of a commit that tracks no config ────────────────────────
run_stage "git checkout -q --detach $NONE"
assert_file_absent "$REPO_CFG" "AC2 the checkout removed the repo config"
assert_eq "0" "$RC" "AC2 a checkout that removes the tracked repo config is not exit 78"
assert_not_contains "$STDERR" "reason=config-mutated" "AC2 ... and prints no config-mutated line"

# ── AC4: HEAD moved, and the config no longer matches that commit's copy ─────
LINE="pipeline-agent: reason=config-mutated role=developer file=$REPO_CFG"
run_stage "git checkout -q --detach $OTHER && printf '{\"x\": 1}\\n' > '$REPO_CFG'"
assert_eq "78" "$RC" "AC4 a config edited after the checkout still exits 78"
assert_contains "$STDERR" "$LINE" "AC4 ... and names the repo config"
run_stage "git checkout -q --detach $OTHER && rm -f '$REPO_CFG'"
assert_eq "78" "$RC" "AC4 a config removed where the new commit tracks one still exits 78"
run_stage "git checkout -q --detach $NONE && printf '{\"x\": 1}\\n' > '$REPO_CFG'"
assert_eq "78" "$RC" "AC4 a config created where the new commit tracks none still exits 78"
assert_contains "$STDERR" "$LINE" "AC4 ... and names the repo config"
rm -f "${REPO_CFG:?}"

# ── AC4: a commit the stage adds is not a checkout ───────────────────────────
run_stage "printf '{\"x\": 1}\\n' > '$REPO_CFG' && git commit -qam x"
assert_eq "78" "$RC" "AC4 a config edited and committed by the stage still exits 78"
assert_contains "$STDERR" "$LINE" "AC4 ... and names the repo config"
run_stage "git rm -q talos.pipeline.json && git commit -qm x"
assert_eq "78" "$RC" "AC4 a config removal committed by the stage still exits 78"
run_stage "git checkout -q --detach $NONE && printf '{\"x\": 1}\\n' > '$REPO_CFG' && git add talos.pipeline.json && git commit -qm x"
assert_eq "78" "$RC" "AC4 a config created and committed by the stage still exits 78"
rm -f "${REPO_CFG:?}"
# A replace ref the stage writes does not make its commit an older one.
run_stage "printf '{\"x\": 1}\\n' > '$REPO_CFG' && git commit -qam x && n=\$(git rev-parse HEAD) && git replace -f --graft $NONE \"\$n\""
assert_eq "78" "$RC" "AC4 a replace ref does not hide the stage's own commit"
git replace -d "$NONE" >/dev/null 2>&1
# A clean filter the stage sets up does not make an edit match the tracked copy.
run_stage "git checkout -q --detach $OTHER && git config filter.t.clean 'git cat-file blob $OTHER:talos.pipeline.json' && printf 'talos.pipeline.json filter=t\\n' > .git/info/attributes && printf '{\"x\": 1}\\n' > '$REPO_CFG'"
assert_eq "78" "$RC" "AC4 a clean filter does not hide an edit"
rm -f .git/info/attributes
git config --unset filter.t.clean

# ── AC5: an edit without moving HEAD ─────────────────────────────────────────
run_stage "printf '{\"x\": 1}\\n' > '$REPO_CFG'"
assert_eq "78" "$RC" "AC5 a config edited without moving HEAD still exits 78"
assert_contains "$STDERR" "$LINE" "AC5 ... and names the repo config"

# ── AC6: the user-level file keeps the checksum rule ─────────────────────────
run_stage "git checkout -q --detach $OTHER && printf '{}\\n' > '$USER_CFG'"
assert_eq "78" "$RC" "AC6 HEAD moved and the user config changed: exit 78"
assert_contains "$STDERR" "pipeline-agent: reason=config-mutated role=developer file=$USER_CFG" \
  "AC6 ... and the line names the user-level file"
printf '{"roles": {"pm": true}}\n' > "$USER_CFG"

# ── AC1: the PR head the stage fetches (no local ref held it before) ─────────
# FETCHED is made in a second clone; only the provider's pr-head names it.
git clone -q . "$SANDBOX/elsewhere" 2>/dev/null
git -C "$SANDBOX/elsewhere" checkout -q --detach "$START"
printf '{"issues": {"max_parallel": 2}}\n' > "$SANDBOX/elsewhere/talos.pipeline.json"
git -C "$SANDBOX/elsewhere" -c user.name=t -c user.email=t@example.invalid commit -qam fetched
FETCHED="$(git -C "$SANDBOX/elsewhere" rev-parse HEAD)"
VCS="$HOME/.talos/scripts/pipeline-vcs.sh"
cp "$VCS" "$SANDBOX/vcs.real"
printf '#!/usr/bin/env bash\n[ "$1" = pr-head ] && [ "$2" = 12 ] && echo %s\n' "$FETCHED" > "$VCS"
FETCH="git fetch -q '$SANDBOX/elsewhere' HEAD && git checkout -q --detach FETCH_HEAD"
git checkout -q -f --detach "$START"
TALOS_PR=12 STUB_CLAUDE_HOOK="$FETCH" bash "$AGENT" qa "the task text" >/dev/null 2>"$ERR" </dev/null
RC=$?
assert_eq "$FETCHED" "$(git rev-parse HEAD)" "AC1 the QA stage left HEAD at the fetched PR head"
assert_eq "0" "$RC" "AC1 the PR head fetched during the stage is a checkout"
git checkout -q -f --detach "$START"
TALOS_PR=12 STUB_CLAUDE_HOOK="$FETCH && printf '{\"x\": 1}\\n' > '$REPO_CFG' && git commit -qam x" \
  bash "$AGENT" qa "the task text" >/dev/null 2>"$ERR" </dev/null
RC=$?
assert_eq "78" "$RC" "AC4 a config committed on top of the fetched PR head still exits 78"
cp "$SANDBOX/vcs.real" "$VCS"

# ── AC3: talos.sh run's pre-run qa-run checks out the other commit ───────────
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1128Vr5Xn'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
if [ "$n" = "hooks" ] || [ "${3:-}" = "-" ]; then cat > /dev/null; fi
a1="${2:-}"
if [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"; elif [ -f "$d/$key.out" ]; then cat "$d/$key.out"; fi
rc=0
if [ -f "$d/$key.$a1.rc" ]; then rc="$(cat "$d/$key.$a1.rc")"; elif [ -f "$d/$key.rc" ]; then rc="$(cat "$d/$key.rc")"; fi
exit "$rc"
TALOS_stubbody1128Vr5Xn
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
# qa-run is answered by the stub; every other verb is the real script's.
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1128Hd2Qs'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
[ "${1:-}" = qa-run ] || exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
printf 'criteria %s\n' "$*" >> "$d/journal"
if [ -f "$d/hook.prerun" ]; then . "$d/hook.prerun"; fi
exit 0
TALOS_stubcrit1128Hd2Qs
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagent1128Ky7Mb'
#!/usr/bin/env bash
# #1169: before a clamped QA the driver asks for the role profile to pin.
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${STUB_DIR:?}"
cat > /dev/null
printf "agent %s\n" "$1" >> "$d/journal"
printf 'PASS: verified\n'
exit 0
TALOS_stubagent1128Ky7Mb
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1128Ng4Lc'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatus1128Ng4Lc

# Two commits whose tracked config differs only in a key nothing here reads.
cfg_json() {
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "comments": {"enabled": false}, "verify": {"timeout_ms": 2400000, "ci_wait_s": %s}}\n' "$1"
}
git checkout -q -f --detach "$START"
cfg_json 900 > "$REPO_CFG"
git add talos.pipeline.json
RUN_START="$(commit run-start)"
cfg_json 800 > "$REPO_CFG"
git add talos.pipeline.json
RUN_OTHER="$(commit run-other)"
git checkout -q -f --detach "$RUN_START"
export PIPELINE_CONFIG="$REPO_CFG"

printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
printf '%s' "$RUN_OTHER" > "$STUB_DIR/pr-head.12"   # no local ref holds it
printf '0\n' > "$STUB_DIR/events.cost.line.rc"
python3 -I -c 'import json
spec = "**PM spec:** greeting\n\n**Acceptance criteria:**\n- [ ] AC1 `greet` prints hello (test)\n\n**Tests:** `tests/test-a.sh`\n"
print(json.dumps({"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open",
                  "comments": [{"body": spec}]}))' > "$STUB_DIR/view-issue.9"
printf 'git checkout -q --detach %s\n' "$RUN_OTHER" > "$STUB_DIR/hook.prerun"
cat >> "$STUB_DIR/hook.prerun" <<'TALOS_xQk58Zgmb3UeBv'
printf '%s' "${TALOS_RUN_SETTINGS:-}" > "$d/pin"
printf '{"roles":{"pm":false}}\n' > "$HOME/.talos/talos.pipeline.json"
bash "$(dirname "$0")/pipeline-config.sh" roles.pm > "$d/pm"
TALOS_xQk58Zgmb3UeBv

OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GS/talos.sh" run --max-iterations 1 2>"$ERR")"
journal="$(cat "$STUB_DIR/journal" 2>/dev/null)"
assert_contains "$journal" "criteria qa-run 9 12" "AC3 the driver ran qa-run before QA"
assert_eq "$RUN_OTHER" "$(git rev-parse HEAD)" "AC3 the pre-run left HEAD at the other commit"
assert_not_contains "$OUT" "stop reason=config-mutated" "AC3 the checkout is not a config mutation"
assert_contains "$journal" "agent qa" "AC3 the QA agent is dispatched"

assert_eq true "$(cat "$STUB_DIR/pm")" "AC2 pre-run reads the policy from run start"
pin="$(cat "$STUB_DIR/pin")"
if [ -n "$pin" ] && [ ! -e "$pin" ]; then pass "AC4 driver cleans up its pin"; else fail "AC4 driver cleans up its pin" "missing or retained pin"; fi

# Enter the driver's same-PID continuation after a change to the approval
# default and a live edit. QA must still require security review.
git checkout -q -f --detach "$RUN_START"
sed 's/, "security": true//' "$REPO_CFG" > "$SANDBOX/resume-config"
mv "$SANDBOX/resume-config" "$REPO_CFG"
printf '{}\n' > "$USER_CFG"
printf 'bash "$(dirname "$0")/pipeline-config.sh" roles.security > "$d/security"\n' > "$STUB_DIR/hook.prerun"
TALOS_LEASE_TTL_S=1800 TALOS_NOW=13000 bash -c '
  dir="$(mktemp -d "/tmp/talos-run.$$.XXXXXXXX")" || exit 1
  [ -n "$dir" ] && [ -d "$dir" ] || exit 1
  export TALOS_RUN_PID=$$ PIPELINE_RUN_ID=resume TALOS_RUN_PASSES="$$:1" TALOS_RUN_SETTINGS="$dir/settings"
  TALOS_RUN_DIGEST="$(bash "$1/pipeline-config.sh" --pin-run "$TALOS_RUN_SETTINGS")" || exit 1
  export TALOS_RUN_DIGEST
  printf "{\"roles\":{\"security\":false}}\n" > "$2"
  sed -i.bak "/^roles.security[[:space:]]/s/true/false/" "$1/pipeline-defaults.sh"
  exec bash "$1/talos.sh" run --max-iterations 2
' _ "$GS" "$USER_CFG" > /dev/null 2>"$ERR"
assert_eq true "$(cat "$STUB_DIR/security")" "AC4 resumed driver retains the original security approval"

finish
