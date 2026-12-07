#!/usr/bin/env bash
# test-config-base-layer-1219.sh -- `talos.sh run` reads the repo config layer
# from origin/<base>:talos.pipeline.json, not the checkout's file (#1219).
#   AC1  every stage a run starts resolves repo-layer keys from the base's copy
#   AC2  under the base copy, a developer that branches from origin/<base> and
#        commits an unrelated file is not config-mutated
#   AC3  under the base copy, a checkout config that differs from it at the end
#        is a note (config-applies-after-merge), not config-mutated
#   AC4  an origin that cannot be read stops the run: config-base-unfetchable
#   AC5  a reachable origin with no base branch or no config there: the
#        checkout's layer and one config-base-absent note
#   AC6  a base copy whose base_branch is another branch: config-base-mismatch
#   AC7  an operator PIPELINE_CONFIG is read as today, no remote read (same)
#   AC8  no origin remote: the checkout's layer, no stop, no note (same)
#   AC9  under the base copy, an edit of the personal layer or the base copy is
#        still config-mutated (same)
#   AC10 outside a run, a committed checkout config edit is still 78 (same)
# AC11 is prose. The origin is a local bare repository in the sandbox: no
# network, no GitHub write, no LLM call.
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
unset PIPELINE_CONFIG TALOS_RUN_BASE_CONFIG

commit() { git commit -q --allow-empty -m "$1" && git rev-parse HEAD; }

# ── pipeline-agent.sh under a run's base copy (AC2, AC3, AC9, AC10) ──────────
# OLD tracks an older config; NEW (the base, origin/main) a newer one.
printf 'base\n' > base.txt
printf '{}\n' > "$REPO_CFG"
git add base.txt talos.pipeline.json
OLD="$(commit old)"
printf '{"issues": {"max_parallel": 1}}\n' > "$REPO_CFG"
git add talos.pipeline.json
NEW="$(commit new)"
git update-ref refs/remotes/origin/main "$NEW"
BASE_DIR="$SANDBOX/.home/run-scratch"
BASE_COPY="$BASE_DIR/talos.pipeline.json"
mkdir -p "$BASE_DIR"
git show "$NEW:talos.pipeline.json" > "$BASE_COPY"

# run_stage <start> <hook> [base]: from a clean <start>, a developer stage whose
# runner runs <hook>; with `base`, under the run's base copy.
run_stage() {
  git checkout -q -f --detach "$1"
  git branch -D br >/dev/null 2>&1
  : > "$RUNNER_LOG"
  if [ "${3:-}" = base ]; then
    PIPELINE_CONFIG="$BASE_COPY" TALOS_RUN_BASE_CONFIG="$BASE_COPY" STUB_CLAUDE_HOOK="$2" \
      bash "$AGENT" developer "the task text" >/dev/null 2>"$ERR" </dev/null
  else
    STUB_CLAUDE_HOOK="$2" bash "$AGENT" developer "the task text" >/dev/null 2>"$ERR" </dev/null
  fi
  RC=$?
  STDERR="$(cat "$ERR")"
}
NOTE="pipeline-agent: note reason=config-applies-after-merge role=developer file=$REPO_CFG"
notes() { printf '%s\n' "$STDERR" | grep -c 'reason=config-applies-after-merge'; }

# ── AC2: the developer branches from the base and commits an unrelated file ──
run_stage "$OLD" "git checkout -q -b br origin/main && printf 'x\\n' > unrelated.txt && git add unrelated.txt && git commit -qm unrelated" base
assert_eq "$NEW" "$(git rev-parse HEAD~1)" "AC2 the stage committed on top of the base"
assert_eq "0" "$RC" "AC2 branching from the base under the base copy is not exit 78"
assert_not_contains "$STDERR" "reason=config-mutated" "AC2 ... and prints no config-mutated line"
git checkout -q -f --detach "$OLD"; git branch -D br >/dev/null 2>&1; rm -f unrelated.txt

# ── AC3: the checkout's config differs from the base copy at the end ─────────
run_stage "$NEW" "printf '{\"x\": 1}\\n' > '$REPO_CFG'" base
assert_eq "0" "$RC" "AC3 an edited checkout config under the base copy is not exit 78"
assert_not_contains "$STDERR" "reason=config-mutated" "AC3 ... and prints no config-mutated line"
assert_contains "$STDERR" "$NOTE" "AC3 ... and prints the config-applies-after-merge note"
assert_eq "1" "$(notes)" "AC3 ... once"
run_stage "$OLD" "git checkout -q -b br origin/main && printf '{\"x\": 2}\\n' > '$REPO_CFG' && git commit -qam cfg" base
assert_eq "0" "$RC" "AC3 a config committed on the branch under the base copy is not exit 78"
assert_not_contains "$STDERR" "reason=config-mutated" "AC3 ... and prints no config-mutated line"
assert_contains "$STDERR" "$NOTE" "AC3 ... and prints the config-applies-after-merge note"
run_stage "$NEW" ":" base
assert_eq "0" "$RC" "AC3 a checkout equal to the base copy exits 0"
assert_eq "0" "$(notes)" "AC3 a checkout equal to the base copy prints no note"
git checkout -q -f --detach "$NEW"; git branch -D br >/dev/null 2>&1

# ── AC9: the personal layer and the base copy are still guarded ──────────────
run_stage "$NEW" "printf '{}\\n' > '$USER_CFG'" base
assert_eq "78" "$RC" "AC9 the personal layer edited under the base copy still exits 78"
assert_contains "$STDERR" "pipeline-agent: reason=config-mutated role=developer file=$USER_CFG" \
  "AC9 ... and the line names the personal layer"
printf '{"roles": {"pm": true}}\n' > "$USER_CFG"
run_stage "$NEW" "printf '{\"x\": 3}\\n' > '$BASE_COPY'" base
assert_eq "78" "$RC" "AC9 the base copy edited still exits 78"
assert_contains "$STDERR" "pipeline-agent: reason=config-mutated role=developer file=$BASE_COPY" \
  "AC9 ... and the line names the base copy"
git show "$NEW:talos.pipeline.json" > "$BASE_COPY"

# ── AC10: outside a run the checkout's config keeps the #1128 rule ───────────
run_stage "$NEW" "printf '{\"x\": 4}\\n' > '$REPO_CFG' && git commit -qam x"
assert_eq "78" "$RC" "AC10 a checkout config edited and committed outside a run still exits 78"
assert_contains "$STDERR" "pipeline-agent: reason=config-mutated role=developer file=$REPO_CFG" \
  "AC10 ... and the line names the checkout's config"
git checkout -q -f --detach "$NEW"

# ── talos.sh run with stubbed stages (AC1, AC4 to AC8) ───────────────────────
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1219Qe8Lw3Zr'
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
TALOS_stubbody1219Qe8Lw3Zr
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1219Mv4Tk9Pa'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
[ "${1:-}" = qa-run ] || exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
printf 'criteria %s\n' "$*" >> "$d/journal"
exit 0
TALOS_stubcrit1219Mv4Tk9Pa
# The stage logs the repo-layer key it resolves.
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagent1219Rb6Nc2Xd'
#!/usr/bin/env bash
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${STUB_DIR:?}"
cat > /dev/null
printf "agent %s ci_wait_s=%s\n" "$1" "$(bash "$(dirname "$0")/pipeline-config.sh" verify.ci_wait_s)" >> "$d/journal"
printf 'PASS: verified\n'
exit 0
TALOS_stubagent1219Rb6Nc2Xd
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1219Hw3Js7Ke'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatus1219Hw3Js7Ke

# cfg_json <ci_wait_s> [<extra members>]: a run config that differs only in a
# key nothing here reads.
cfg_json() {
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "comments": {"enabled": false}, "verify": {"timeout_ms": 2400000, "ci_wait_s": %s}%s}\n' "$1" "${2:-}"
}
printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
printf '0\n' > "$STUB_DIR/events.cost.line.rc"
python3 -I -c 'import json
spec = "**PM spec:** greeting\n\n**Acceptance criteria:**\n- [ ] AC1 `greet` prints hello (test)\n\n**Tests:** `tests/test-a.sh`\n"
print(json.dumps({"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open",
                  "comments": [{"body": spec}]}))' > "$STUB_DIR/view-issue.9"

# The checkout's commit tracks ci_wait_s 800; the base (origin main) 900.
cfg_json 800 > "$REPO_CFG"
git add talos.pipeline.json
RUN_CO="$(commit run-checkout)"
printf '%s' "$RUN_CO" > "$STUB_DIR/pr-head.12"
cfg_json 900 > "$REPO_CFG"
git add talos.pipeline.json
RUN_BASE="$(commit run-base)"
git rm -q talos.pipeline.json
RUN_NOCFG="$(commit run-nocfg)"
cfg_json 900 ', "base_branch": "dev"' > "$REPO_CFG"
git add talos.pipeline.json
RUN_DEV="$(commit run-dev)"
BARE="$SANDBOX/.home/origin.git"
git init -q --bare "$BARE"
git -C "$BARE" symbolic-ref HEAD refs/heads/main
ORIGIN_URL="$(git remote get-url origin)"
git remote set-url origin "$BARE"
git update-ref -d refs/remotes/origin/main

# set_base <commit>|none: what origin's main holds.
set_base() {
  if [ "$1" = none ]; then git -C "$BARE" update-ref -d refs/heads/main 2>/dev/null; return 0; fi
  git push -q -f "$BARE" "$1:refs/heads/main"
}

# run_driver: one pass of `talos.sh run` from a clean RUN_CO.
run_driver() {
  git checkout -q -f --detach "$RUN_CO"
  rm -f "$STUB_DIR/journal"
  reset_leases
  OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GS/talos.sh" run --max-iterations 1 2>"$ERR" </dev/null)"
  DRC=$?
  DERR="$(cat "$ERR")"
  JOURNAL="$(cat "$STUB_DIR/journal" 2>/dev/null)"
}

# ── AC1: the stage resolves repo-layer keys from the base's copy ─────────────
set_base "$RUN_BASE"
run_driver
assert_contains "$JOURNAL" "agent qa" "AC1 the run dispatched a stage"
assert_contains "$JOURNAL" "agent qa ci_wait_s=900" "AC1 the stage resolves the base's copy, not the checkout's"
assert_not_contains "$OUT" "stop reason=config-mutated" "AC1 ... and the run is not config-mutated"
assert_not_contains "$DERR" "config-base" "AC1 ... with no base note"
# Started from a subfolder of the checkout (#1110), the run still reads the
# base's copy: the tree lookup is from the repository root, not the folder.
TOP="$PWD"
mkdir -p "$TOP/sub/deeper"
cd "$TOP/sub/deeper" || exit 1
run_driver
cd "$TOP" || exit 1
rmdir "$TOP/sub/deeper" "$TOP/sub"
assert_contains "$JOURNAL" "agent qa ci_wait_s=900" "AC1 from a subfolder the stage still resolves the base's copy"
assert_not_contains "$DERR" "config-base-absent" "AC1 ... with no false config-base-absent note"

# ── AC4: an origin that cannot be read ───────────────────────────────────────
git remote set-url origin "$SANDBOX/no-such-origin.git"
run_driver
assert_contains "$OUT" "stop reason=config-base-unfetchable base=main" "AC4 an unreadable origin stops the run"
assert_eq "1" "$([ "$DRC" -ne 0 ] && echo 1 || echo 0)" "AC4 ... with a non-zero exit"
assert_not_contains "$JOURNAL" "agent " "AC4 ... before any stage"
git remote set-url origin "$BARE"

# ── AC5: the base branch is absent, or tracks no config ──────────────────────
set_base none
run_driver
assert_contains "$JOURNAL" "agent qa ci_wait_s=800" "AC5 no base branch: the stage reads the checkout's layer"
assert_eq "1" "$(printf '%s\n' "$DERR" | grep -c 'reason=config-base-absent.*base=main')" \
  "AC5 ... and stderr has one config-base-absent line naming the base"
set_base "$RUN_NOCFG"
run_driver
assert_contains "$JOURNAL" "agent qa ci_wait_s=800" "AC5 a base with no config: the stage reads the checkout's layer"
assert_eq "1" "$(printf '%s\n' "$DERR" | grep -c 'reason=config-base-absent.*base=main')" \
  "AC5 ... and stderr has one config-base-absent line naming the base"

# ── AC6: the base copy names another base branch ─────────────────────────────
set_base "$RUN_DEV"
run_driver
assert_contains "$OUT" "stop reason=config-base-mismatch" "AC6 a base copy naming another base stops the run"
assert_eq "1" "$([ "$DRC" -ne 0 ] && echo 1 || echo 0)" "AC6 ... with a non-zero exit"
assert_not_contains "$JOURNAL" "agent " "AC6 ... before any stage"

# ── AC7: an operator pointer, with an unreadable origin ──────────────────────
set_base "$RUN_BASE"
git remote set-url origin "$SANDBOX/no-such-origin.git"
git checkout -q -f --detach "$RUN_CO"
cp "$REPO_CFG" "$SANDBOX/.home/operator.json"
export PIPELINE_CONFIG="$SANDBOX/.home/operator.json"
run_driver
unset PIPELINE_CONFIG
assert_not_contains "$OUT" "config-base" "AC7 an operator pointer reads no base, even with an unreadable origin"
assert_contains "$JOURNAL" "agent qa ci_wait_s=800" "AC7 ... and the stage reads the pointer"
assert_not_contains "$DERR" "config-base" "AC7 ... with no base note"
git remote set-url origin "$BARE"

# ── AC8: no origin remote ────────────────────────────────────────────────────
git remote remove origin
run_driver
assert_contains "$JOURNAL" "agent qa ci_wait_s=800" "AC8 no origin: the stage reads the checkout's layer"
assert_not_contains "$OUT" "config-base" "AC8 ... with no stop"
assert_not_contains "$DERR" "config-base" "AC8 ... and no note"
git remote add origin "$ORIGIN_URL"

finish
