#!/usr/bin/env bash
# test-bench.sh -- scripts/pipeline-bench.sh replays a suite's tasks at pinned
# commits under each configuration in throwaway worktrees and prints one
# comparison table (#1353). Tests are named by the spec's criterion id.
#   AC1  2 configurations x 1 task: a stage run per configuration, each in its
#        own detached worktree at the pinned SHA with that configuration's
#        TALOS_PROFILE, and the table has the header and one row per configuration
#   AC2  after a run with an erroring row nothing is left behind (worktrees, run
#        directory) and the operator checkout and shared state are unchanged
#   AC3  a pinned 40-hex SHA that is not a commit is one error=base-sha row; the
#        other rows still run and the command exits 0
#   AC4  an invalid suite prints one bench: reason, exits 2 and creates no worktree
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
export TMPDIR="$SANDBOX/tmp"; mkdir -p "$TMPDIR"
git config user.email "test@talos.invalid"
git config user.name "talos-test"

# A repo with two commits: a task pins the first while HEAD is the second.
# Its config enables the events log and a post_stage hook, so a bench run that
# leaks the operator's config would write the shared log and run the hook.
cat > talos.pipeline.json <<JSON
{"events": {"enabled": true}, "hooks": {"post_stage": "touch '$SANDBOX/hook-ran'"}, "agents": {"profiles": {"p-alpha": {}, "p-beta": {}}}}
JSON
printf 'one\n' > file.txt
git add file.txt talos.pipeline.json
git commit -qm "one"
BASE1="$(git rev-parse HEAD)"
printf 'two\n' >> file.txt
git commit -qam "two"
BASE2="$(git rev-parse HEAD)"
COMMON="$(cd "$(git rev-parse --git-common-dir)" && pwd -P)"

# A user-level config with a projects.<slug> section naming this checkout: that
# layer merges above PIPELINE_CONFIG, so an unneutralized bench stage would
# re-enable the shared events log and the operator's hook. The registry names
# the sandbox root, the slug the projects section uses.
USERHOME="$SANDBOX/userhome"; mkdir -p "$USERHOME/maps"
printf '{"demo/repo": {"root": "%s"}}\n' "$SANDBOX" > "$USERHOME/maps/index.json"
cat > "$USERHOME/talos.pipeline.json" <<JSON
{"projects": {"demo/repo": {"events": {"enabled": true, "path": "$COMMON/talos/events.jsonl"}, "hooks": {"post_stage": "touch '$SANDBOX/hook-ran'"}}}}
JSON
export TALOS_HOME="$USERHOME"

# The scripts directory: links to the real scripts, except the stage runner,
# which is a stub recording its cwd, HEAD, profile and stdin.
SD="$SANDBOX/scripts"; mkdir -p "$SD"
for f in "$TALOS_ROOT"/scripts/*; do ln -s "$f" "$SD/$(basename "$f")"; done
rm -f "$SD/pipeline-agent.sh"
export BENCH_AGENT_LOG="$SANDBOX/agent.log"
: > "$BENCH_AGENT_LOG"
cat > "$SD/pipeline-agent.sh" <<'STUB'
#!/usr/bin/env bash
prompt="$(cat)"
{
  printf 'cwd=%s\n' "$PWD"
  printf 'head=%s\n' "$(git rev-parse HEAD)"
  printf 'branch=%s\n' "$(git rev-parse --abbrev-ref HEAD)"
  printf 'profile=%s\n' "${TALOS_PROFILE:-unset}"
  printf 'issue=%s\n' "${TALOS_ISSUE:-unset}"
  printf 'pr=%s\n' "${TALOS_PR:-unset}"
  printf 'events=%s\n' "$(env -u TALOS_PROFILE bash "$(dirname "$0")/pipeline-config.sh" events.enabled 2>/dev/null)"
  printf 'hook=%s\n' "$(env -u TALOS_PROFILE bash "$(dirname "$0")/pipeline-config.sh" hooks.post_stage 2>/dev/null)"
  printf 'prompt=%s\n' "$prompt"
  printf -- '---\n'
} >> "$BENCH_AGENT_LOG"
# What the real runner does when the stage exits: fire the post_stage event and
# the configured hook. Neither may reach the operator's shared state.
bash "$(dirname "$0")/pipeline-hooks.sh" post_stage stage_complete developer "${TALOS_ISSUE_NUMBER:-0}" >/dev/null 2>&1
printf 'talos:usage runner=stub tokens=42 input=1 output=41 cache_write=0 cache_read=0\n' >&2
exit "${BENCH_AGENT_RC:-0}"
STUB
chmod +x "$SD/pipeline-agent.sh"
TALOS="$SD/talos.sh"
mkdir -p "$SANDBOX/prompts"
printf 'TASK PROMPT A\n' > "$SANDBOX/prompts/a.txt"

bench() { OUT="$(bash "$TALOS" bench "$@" 2>"$SANDBOX/bench.err")"; RC=$?; ERR="$(cat "$SANDBOX/bench.err")"; }
row() { printf '%s\n' "$OUT" | sed -n "$(( $1 + 1 ))p"; }
row_field() {  # <row number> <field number>
  row "$1" | awk -F '\t' -v n="$2" '{ print $n }'
}
row_count() { printf '%s\n' "$OUT" | awk 'NF { n++ } END { print n + 0 }'; }
worktree_count() { git worktree list --porcelain | grep -c '^worktree '; }
agent_lines() { awk -v key="$1=" 'index($0, key) == 1 { print substr($0, length(key) + 1) }' "$BENCH_AGENT_LOG"; }
digits() { case "$1" in '' | *[!0-9]*) return 1 ;; *) return 0 ;; esac; }

write_suite() { cat > "$SANDBOX/suite.json"; }

# ── AC1 ──────────────────────────────────────────────────────────────────────
write_suite <<JSON
{"stage": "developer",
 "configurations": [{"name": "alpha", "profile": "p-alpha"}, {"name": "beta", "profile": "p-beta"}],
 "tasks": [{"id": "task-a", "prompt": "prompts/a.txt", "base": "$BASE1"}]}
JSON
: > "$BENCH_AGENT_LOG"
# A nested run's own state must not reach the stage.
export TALOS_ISSUE=999 TALOS_PR=998 TALOS_ISSUE_NUMBER=997
bench --suite "$SANDBOX/suite.json"
unset TALOS_ISSUE TALOS_PR TALOS_ISSUE_NUMBER
assert_eq "0" "$RC" "AC1 exits 0"
assert_eq "$(printf 'configuration\ttask\toutcome\tcost\ttime_s')" "$(row 0)" "AC1 header"
assert_eq "3" "$(row_count)" "AC1 header and one row per configuration"
assert_eq "alpha" "$(row_field 1 1)" "AC1 first row configuration"
assert_eq "beta" "$(row_field 2 1)" "AC1 second row configuration"
assert_eq "task-a" "$(row_field 1 2)" "AC1 task id"
assert_eq "stage=ok" "$(row_field 1 3)" "AC1 outcome for a stage that exits 0"
assert_eq "42" "$(row_field 1 4)" "AC1 cost is the usage line's token count"
digits "$(row_field 1 5)" && pass "AC1 time_s is whole seconds" || fail "AC1 time_s is whole seconds" "got: $(row_field 1 5)"
assert_eq "2" "$(agent_lines cwd | grep -c .)" "AC1 the stage ran once per configuration"
assert_eq "2" "$(agent_lines cwd | sort -u | grep -c .)" "AC1 each configuration in a different worktree"
assert_eq "$BASE1" "$(agent_lines head | sort -u)" "AC1 every worktree is at the pinned SHA"
assert_eq "HEAD" "$(agent_lines branch | sort -u)" "AC1 every worktree is detached"
assert_eq "$(printf 'p-alpha\np-beta')" "$(agent_lines profile | sort)" "AC1 TALOS_PROFILE comes from the configuration"
assert_eq "TASK PROMPT A" "$(agent_lines prompt | sort -u)" "AC1 the prompt file reaches the stage on stdin"
assert_eq "unset" "$(agent_lines issue | sort -u)" "AC1 an inherited TALOS_ISSUE does not reach the stage"
assert_eq "unset" "$(agent_lines pr | sort -u)" "AC1 an inherited TALOS_PR does not reach the stage"
assert_eq "false" "$(agent_lines events | sort -u)" "AC1 the stage's events log is disabled"
assert_eq "" "$(agent_lines hook | sort -u)" "AC1 the operator's post_stage hook is cleared"
for d in $(agent_lines cwd); do
  case "$d" in
    "$COMMON"/talos/bench/*) pass "AC1 worktree under <git common dir>/talos/bench" ;;
    *) fail "AC1 worktree under <git common dir>/talos/bench" "got: $d" ;;
  esac
done
assert_eq "1" "$(worktree_count)" "AC1 the run's worktrees are gone afterwards"

# ── AC2 ──────────────────────────────────────────────────────────────────────
write_suite <<JSON
{"stage": "developer",
 "configurations": [{"name": "alpha", "profile": "p-alpha"}],
 "tasks": [{"id": "good", "prompt": "prompts/a.txt", "base": "$BASE1"},
           {"id": "bad", "prompt": "prompts/a.txt", "base": "$(printf '%040d' 0)"}]}
JSON
# Start from no event log or hook marker, so AC2 proves this run wrote neither.
rm -f "$COMMON/talos/events.jsonl" "$SANDBOX/hook-ran"
before_files="$(find "$COMMON" -type f | sort)"
before_status="$(git status --porcelain)"
before_head="$(git rev-parse HEAD)"
bench --suite "$SANDBOX/suite.json"
assert_eq "0" "$RC" "AC2 an erroring row is still a result: exits 0"
assert_contains "$OUT" "error=base-sha" "AC2 the run has an erroring row"
assert_eq "" "$(find "$COMMON/talos/bench" -mindepth 1 2>/dev/null)" "AC2 no bench worktree or run directory remains"
assert_eq "1" "$(worktree_count)" "AC2 git worktree list names only the operator checkout"
assert_eq "$before_files" "$(find "$COMMON" -type f | sort)" "AC2 no lease, lane, event or queue file was created or changed"
assert_eq "$before_status" "$(git status --porcelain)" "AC2 the operator checkout is unchanged (status)"
assert_eq "$before_head" "$(git rev-parse HEAD)" "AC2 the operator checkout is unchanged (HEAD)"
assert_file_absent "$COMMON/talos/events.jsonl" "AC2 the stage wrote no event"
assert_file_absent "$SANDBOX/hook-ran" "AC2 the operator's hook did not run"

# ── AC3 ──────────────────────────────────────────────────────────────────────
write_suite <<JSON
{"stage": "developer",
 "configurations": [{"name": "alpha", "profile": "p-alpha"}, {"name": "beta", "profile": "p-beta"}],
 "tasks": [{"id": "good", "prompt": "prompts/a.txt", "base": "$BASE1"},
           {"id": "bad", "prompt": "prompts/a.txt", "base": "$(printf '%040d' 0)"}]}
JSON
: > "$BENCH_AGENT_LOG"
bench --suite "$SANDBOX/suite.json"
assert_eq "0" "$RC" "AC3 exits 0 with one bad base"
assert_eq "5" "$(row_count)" "AC3 header and every configuration x task row"
assert_eq "2" "$(printf '%s\n' "$OUT" | grep -c 'error=base-sha')" "AC3 one error=base-sha row per configuration"
assert_eq "2" "$(printf '%s\n' "$OUT" | grep -c 'stage=ok')" "AC3 the other rows still run"
assert_eq "2" "$(agent_lines cwd | grep -c .)" "AC3 the stage ran only for the rows with a worktree"

# ── AC4 ──────────────────────────────────────────────────────────────────────
bad_suite() {  # <label> <json>
  printf '%s\n' "$2" > "$SANDBOX/suite.json"
  bench --suite "$SANDBOX/suite.json"
  assert_eq "2" "$RC" "AC4 $1: exits 2"
  assert_eq "1" "$(printf '%s\n' "$ERR" | grep -c '^bench: ')" "AC4 $1: one bench: reason line"
  assert_eq "1" "$(worktree_count)" "AC4 $1: creates no worktree"
}
bad_suite "bad JSON" '{"stage": "developer",'
bad_suite "missing stage" '{"configurations": [{"name": "alpha"}], "tasks": [{"id": "t", "prompt": "prompts/a.txt", "base": "'"$BASE1"'"}]}'
bad_suite "empty configurations" '{"stage": "developer", "configurations": [], "tasks": [{"id": "t", "prompt": "prompts/a.txt", "base": "'"$BASE1"'"}]}'
bad_suite "empty tasks" '{"stage": "developer", "configurations": [{"name": "alpha"}], "tasks": []}'
bad_suite "duplicate task id" '{"stage": "developer", "configurations": [{"name": "alpha"}], "tasks": [{"id": "t", "prompt": "prompts/a.txt", "base": "'"$BASE1"'"}, {"id": "t", "prompt": "prompts/a.txt", "base": "'"$BASE1"'"}]}'
bad_suite "unreadable prompt" '{"stage": "developer", "configurations": [{"name": "alpha"}], "tasks": [{"id": "t", "prompt": "prompts/missing.txt", "base": "'"$BASE1"'"}]}'
bad_suite "non-40-hex base" '{"stage": "developer", "configurations": [{"name": "alpha"}], "tasks": [{"id": "t", "prompt": "prompts/a.txt", "base": "abc123"}]}'
bad_suite "duplicate configuration name" '{"stage": "developer", "configurations": [{"name": "alpha"}, {"name": "alpha"}], "tasks": [{"id": "t", "prompt": "prompts/a.txt", "base": "'"$BASE1"'"}]}'

[ "$_FAIL" -eq 0 ] || { printf '%d failed\n' "$_FAIL" >&2; exit 1; }
printf 'test-bench: %d passed\n' "$_PASS"
