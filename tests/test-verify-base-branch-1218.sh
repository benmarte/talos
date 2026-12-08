#!/usr/bin/env bash
# test-verify-base-branch-1218.sh -- verify commands see the resolved base
# branch as TALOS_BASE_BRANCH, and one repo config serves every lane through the
# per-run PIPELINE_BASE_BRANCH / PIPELINE_LABEL_FILTER overrides (#1218).
#   AC1  pipeline-verify.sh -- <cmd>: TALOS_BASE_BRANCH is the configured base_branch
#   AC2  pipeline-verify.sh --all: every verify: line sees the same value
#   AC3  no base_branch anywhere: the branch origin/HEAD names, else main
#   AC4  an inherited TALOS_BASE_BRANCH is replaced by the resolved base
#   AC5  PIPELINE_BASE_BRANCH overrides base_branch over the repo file
#   AC6  PIPELINE_LABEL_FILTER overrides issues.label_filter (config and talos.sh env)
#   AC7  repo file base_branch main + PIPELINE_BASE_BRANCH=<lane>: verify sees <lane>
#   AC8  talos.sh run under PIPELINE_BASE_BRANCH=<lane> reads origin/<lane>'s config
#        and does not stop config-base-mismatch on that copy's base_branch main
#   AC9  qa-run (--base and without) and red-check give their commands the base
#   AC10 an empty override leaves the repo file's value (same)
#   AC11 the talos:verify stderr line is unchanged (same)
# AC12-AC14 are prose. Everything runs in the sandbox: the origin is a local
# bare repository, no network, no GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
install_talos

VERIFY="$TALOS_ROOT/scripts/pipeline-verify.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
unset PIPELINE_CONFIG TALOS_RUN_BASE_CONFIG PIPELINE_BASE_BRANCH PIPELINE_LABEL_FILTER TALOS_BASE_BRANCH

# ── pipeline-verify.sh and pipeline-config.sh in a plain repo (AC1-AC7, AC10, AC11)
PROJ="$HOME/p1218"
GHOME="$HOME/g1218"
mkdir -p "$PROJ" "$GHOME" || exit 1
cd "$PROJ" || exit 1
git init -q -b main
git commit -q --allow-empty -m root
export TALOS_HOME="$GHOME"
# probe.sh <tag>: the base branch a command sees.
printf '#!/usr/bin/env bash\nprintf "%%s=%%s\\n" "$1" "${TALOS_BASE_BRANCH-<unset>}"\n' > "$HOME/probe.sh"
PROBE="$HOME/probe.sh"
proj_json() { printf '%s\n' "$1" > "$PROJ/talos.pipeline.json"; }
vrun() { OUT="$(bash "$VERIFY" --issue 1218 --worktree "$PROJ" "$@" 2>"$HOME/v.err")"; RC=$?; VERR="$(cat "$HOME/v.err")"; }

# ── AC1 ──
proj_json '{"base_branch": "release/v2"}'
vrun -- bash "$PROBE" cmd
assert_eq "0" "$RC" "AC1 the command exits 0"
assert_eq "cmd=release/v2" "$OUT" "AC1 the command sees TALOS_BASE_BRANCH=release/v2 (the configured base_branch)"

# ── AC2 ──
proj_json "{\"base_branch\": \"release/v2\", \"verify\": [\"bash $PROBE one\", \"bash $PROBE two\"]}"
vrun --all
assert_eq "0" "$RC" "AC2 --all exits 0"
assert_eq "one=release/v2
two=release/v2" "$OUT" "AC2 every verify: line sees TALOS_BASE_BRANCH=release/v2"

# ── AC3 ──
proj_json '{}'
git update-ref refs/remotes/origin/release/x HEAD
git symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/release/x
vrun -- bash "$PROBE" cmd
assert_eq "cmd=release/x" "$OUT" "AC3 no base_branch: the branch origin/HEAD names, whole (release/x)"
git symbolic-ref --delete refs/remotes/origin/HEAD
vrun -- bash "$PROBE" cmd
assert_eq "cmd=main" "$OUT" "AC3 no base_branch and no origin/HEAD: main"

# ── AC4 ──
proj_json '{"base_branch": "release/v2"}'
OUT="$(TALOS_BASE_BRANCH=stale/inherited bash "$VERIFY" --issue 1218 --worktree "$PROJ" -- bash "$PROBE" cmd 2>/dev/null)"
assert_eq "cmd=release/v2" "$OUT" "AC4 an inherited TALOS_BASE_BRANCH is replaced by the resolved base"

# ── AC5 ──
assert_eq "lane/a" "$(PIPELINE_BASE_BRANCH=lane/a bash "$CFG_SH" base_branch 2>/dev/null)" \
  "AC5 PIPELINE_BASE_BRANCH overrides the repo file's base_branch"

# ── AC6 ──
proj_json '{"issues": {"label_filter": "pipeline:ready"}}'
assert_eq "lane:a" "$(PIPELINE_LABEL_FILTER=lane:a bash "$CFG_SH" issues.label_filter 2>/dev/null)" \
  "AC6 PIPELINE_LABEL_FILTER overrides the repo file's issues.label_filter"
ENV_OUT="$(CLAUDE_CONFIG_DIR="$HOME/cc" PIPELINE_LABEL_FILTER=lane:a bash "$TALOS_ROOT/scripts/talos.sh" env 2>/dev/null </dev/null)"
assert_eq "LABEL_FILTER=lane:a" "$(printf '%s\n' "$ENV_OUT" | grep '^LABEL_FILTER=')" \
  "AC6 talos.sh env prints the override on its LABEL_FILTER= line"

# ── AC7 ──
proj_json '{"base_branch": "main"}'
OUT="$(PIPELINE_BASE_BRANCH=lane/b bash "$VERIFY" --issue 1218 --worktree "$PROJ" -- bash "$PROBE" cmd 2>/dev/null)"
assert_eq "cmd=lane/b" "$OUT" "AC7 one config (base_branch main) and PIPELINE_BASE_BRANCH=lane/b: the command sees lane/b"

# ── AC10 ──
proj_json '{"base_branch": "release/v2", "issues": {"label_filter": "pipeline:ready"}}'
assert_eq "release/v2" "$(PIPELINE_BASE_BRANCH='' bash "$CFG_SH" base_branch 2>/dev/null)" \
  "AC10 an empty PIPELINE_BASE_BRANCH leaves the repo file's base_branch"
assert_eq "pipeline:ready" "$(PIPELINE_LABEL_FILTER='' bash "$CFG_SH" issues.label_filter 2>/dev/null)" \
  "AC10 an empty PIPELINE_LABEL_FILTER leaves the repo file's issues.label_filter"

# ── AC11 ──
vrun -- true
assert_eq "talos:verify issue=1218 worktree=$PROJ" "$VERR" "AC11 the talos:verify stderr line is unchanged"
unset TALOS_HOME

# ── qa-run and red-check (AC9) ───────────────────────────────────────────────
QREPO="$HOME/q1218"
QLOG="$HOME/q1218.log"
mkdir -p "$QREPO" || exit 1
cd "$QREPO" || exit 1
git init -q -b main
git remote add origin git@github.com:acme/widget.git
mkdir scripts tools svc
cp "$TALOS_ROOT"/scripts/* scripts/
cat > scripts/pipeline-vcs.sh <<'TALOS_vcs1218Kq7Wd3Np9Zx'
#!/usr/bin/env bash
case "$1" in
  view-issue)
    python3 -I -c 'import json, sys
print(json.dumps({"title": "t", "body": "issue body", "labels": [],
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$QA_SPEC_FILE" ;;
  pr-mergeable) echo MERGEABLE ;;
  checkout-pr) : ;;
  pr-head) git rev-parse feat/issue-7-greet ;;
  pr-head-ref) echo feat/issue-7-greet ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_vcs1218Kq7Wd3Np9Zx
# The targeted entry and the e2e command log the base they see.
{
  printf '#!/usr/bin/env bash\n'
  printf 'printf "tc=%%s\\n" "${TALOS_BASE_BRANCH-<unset>}" >> "%s"\n' "$QLOG"
  printf 'if [ -f feature.txt ]; then echo "  Passed Greet.Tests.AC1_Greets [2 ms]"; exit 0; fi\n'
  printf 'echo "  Failed Greet.Tests.AC1_Greets [2 ms]"; exit 1\n'
} > tools/fake-dotnet.sh
printf '#!/usr/bin/env bash\nprintf "e2e=%%s\\n" "${TALOS_BASE_BRANCH-<unset>}" >> "%s"\n' "$QLOG" > tools/e2e.sh
printf 'base\n' > README.md
git add -A
git commit -q -m base
git update-ref refs/remotes/origin/main HEAD
git update-ref refs/remotes/origin/rel/x HEAD
git update-ref refs/remotes/origin/release/v2 HEAD
git checkout -q -b feat/issue-7-greet
mkdir -p svc/tests
printf '// the test\n' > svc/tests/GreetTests.cs
git add -A
git commit -q -m "test(#7): AC1 greet (red first)"
printf 'done\n' > feature.txt
git add feature.txt
git commit -q -m "feat(#7): greet"
export QA_SPEC_FILE="$HOME/q1218-spec.md"
{
  printf '**PM spec:** greeting\n\n**Acceptance criteria**\n'
  printf -- '- [ ] AC1 `greet` prints hello (test)\n\n'
  printf '**Tests:** `svc/tests/GreetTests.cs`\n'
} > "$QA_SPEC_FILE"
ENTRY='{"match":"svc/**/*.cs","run":"bash tools/fake-dotnet.sh {file}","pass":"^[[:space:]]*Passed .*\\.AC{n}_","fail":"^[[:space:]]*Failed .*\\.AC{n}_"}'
printf '{"base_branch": "release/v2", "verify": {"targeted_commands": [%s], "e2e": "bash tools/e2e.sh"}}\n' "$ENTRY" \
  > "$QREPO/talos.pipeline.json"
qlog() { sort -u "$QLOG" 2>/dev/null | tr '\n' ' '; }

rm -f "$QLOG"
OUT="$(bash scripts/pipeline-criteria.sh qa-run 7 9 --base rel/x 2>&1)"; RC=$?
assert_contains "$OUT" "qa-run: verdict PASS" "AC9 qa-run --base rel/x: a PASS verdict"
assert_eq "e2e=rel/x tc=rel/x " "$(qlog)" "AC9 qa-run --base rel/x: the targeted entry and verify.e2e see TALOS_BASE_BRANCH=rel/x"

rm -f "$QLOG"
OUT="$(bash scripts/pipeline-criteria.sh qa-run 7 9 2>&1)"; RC=$?
assert_contains "$OUT" "qa-run: verdict PASS" "AC9 qa-run without --base: a PASS verdict"
assert_eq "e2e=release/v2 tc=release/v2 " "$(qlog)" "AC9 qa-run without --base: they see the resolved base (release/v2)"

rm -f "$QLOG"
OUT="$(bash scripts/pipeline-criteria.sh red-check 7 2>&1)"; RC=$?
assert_contains "$OUT" "red-check: ok" "AC9 red-check: ok"
assert_eq "tc=release/v2 " "$(qlog)" "AC9 red-check: the targeted entry sees the resolved base (release/v2)"

# ── talos.sh run with stubbed stages (AC8) ───────────────────────────────────
cd "$SANDBOX" || exit 1
ERR="$SANDBOX/agent.err"
REPO_CFG="$SANDBOX/talos.pipeline.json"
printf '{"roles": {"pm": true}}\n' > "$HOME/.talos/talos.pipeline.json"
export TALOS_RETRY_SLEEP_SCALE=0
commit() { git commit -q --allow-empty -m "$1" && git rev-parse HEAD; }
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1218Hx4Rm8Vq2'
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
TALOS_stubbody1218Hx4Rm8Vq2
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1218Pw3Ln6Tb5'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
[ "${1:-}" = qa-run ] || exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
printf 'criteria %s\n' "$*" >> "$d/journal"
exit 0
TALOS_stubcrit1218Pw3Ln6Tb5
# The stage logs the repo-layer key it resolves.
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagent1218Jc9Sd2Fk7'
#!/usr/bin/env bash
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${STUB_DIR:?}"
cat > /dev/null
printf "agent %s ci_wait_s=%s\n" "$1" "$(bash "$(dirname "$0")/pipeline-config.sh" verify.ci_wait_s)" >> "$d/journal"
printf 'PASS: verified\n'
exit 0
TALOS_stubagent1218Jc9Sd2Fk7
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1218Ge5Ub1Ym4'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatus1218Ge5Ub1Ym4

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

# The checkout tracks ci_wait_s 800 (no base_branch); origin's main 900; the
# lane branch 950 with its file's base_branch main (one config for every lane).
cfg_json 800 > "$REPO_CFG"
git add talos.pipeline.json
RUN_CO="$(commit run-checkout)"
printf '%s' "$RUN_CO" > "$STUB_DIR/pr-head.12"
cfg_json 900 > "$REPO_CFG"
git add talos.pipeline.json
RUN_MAIN="$(commit run-main)"
cfg_json 950 ', "base_branch": "main"' > "$REPO_CFG"
git add talos.pipeline.json
RUN_LANE="$(commit run-lane)"
BARE="$HOME/origin1218.git"
git init -q --bare "$BARE"
git -C "$BARE" symbolic-ref HEAD refs/heads/main
git remote set-url origin "$BARE"
git update-ref -d refs/remotes/origin/main 2>/dev/null
git push -q "$BARE" "$RUN_MAIN:refs/heads/main"
git push -q "$BARE" "$RUN_LANE:refs/heads/lane/v2"

git checkout -q -f --detach "$RUN_CO"
rm -f "$STUB_DIR/journal"
reset_leases
OUT="$(PIPELINE_BASE_BRANCH=lane/v2 TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GS/talos.sh" run --max-iterations 1 2>"$ERR" </dev/null)"
DERR="$(cat "$ERR")"
JOURNAL="$(cat "$STUB_DIR/journal" 2>/dev/null)"
assert_contains "$JOURNAL" "agent qa" "AC8 the run dispatched a stage"
assert_contains "$JOURNAL" "agent qa ci_wait_s=950" "AC8 the stage resolves origin/lane/v2's copy, not main's or the checkout's"
assert_not_contains "$OUT" "config-base-mismatch" "AC8 a lane copy whose file base_branch is main does not stop config-base-mismatch"
assert_not_contains "$DERR" "config-base" "AC8 ... and prints no config-base note"

finish
