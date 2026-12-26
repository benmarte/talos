#!/usr/bin/env bash
# test-claude-permissions.sh -- headless claude stages get a scoped permission
# allowlist (#580). `claude -p` cannot answer an approval prompt, so a repo with
# no allowlist of its own left every Bash call a stage needs "requires approval".
# pipeline-agent.sh now passes, for the claude runner only:
#   --allowedTools <scoped default per role> [+ agents.claude_allowed_tools]
#   --add-dir <the Talos scripts dir>   (when the stage cwd is not inside it)
#   --disallowedTools Edit/Write on that dir (the install is read-only to a stage)
#   --permission-mode <m>               only when agents.claude_permission_mode is set
# against the claude stub (argv recorded in $RUNNER_LOG). The rule grammar
# (`Bash(<prefix>:*)`, one rule per argv word, `--` before the prompt) was checked
# against the real CLI; see docs/reference.md.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
install_talos

AGENT="$HOME/.talos/scripts/pipeline-agent.sh"
SCRIPTS="$(cd "$HOME/.talos/scripts" && pwd)"
# The stage cwd is a project dir beside the install, never a parent of it (a real
# ~/.talos is outside the repo).
mkdir -p "$SANDBOX/proj" && cd "$SANDBOX/proj" || exit 1
export RUNNER_LOG="$SANDBOX/runner.log"
ERR="$SANDBOX/agent.err"
set_cfg() { printf '%s\n' "$1" > talos.pipeline.json; }

# run_role <role>: argv of the claude stub in $ARGV, stderr in $STDERR.
run_role() {
  : > "$RUNNER_LOG"
  bash "$AGENT" "$1" "the task text" >/dev/null 2>"$ERR" </dev/null
  ARGV="$(grep '^CLAUDE ARGS' "$RUNNER_LOG" | head -n 1)"
  LOG_ALL="$(cat "$RUNNER_LOG")"
  STDERR="$(cat "$ERR")"
}
has() { assert_contains "$ARGV" "[$1]" "$2"; }
hasnt() { assert_not_contains "$ARGV" "[$1]" "$2"; }

set_cfg '{"verify": ["bash tests/test-greet.sh", "npm test"]}'

# ── validator: the base set, the verify commands, nothing that writes ────────
run_role validator
has "--allowedTools" "validator: --allowedTools is passed"
has "Read" "validator: Read"
has "Glob" "validator: Glob"
has "Grep" "validator: Grep"
has "Bash(bash scripts/pipeline-vcs.sh:*)" "validator: pipeline-vcs.sh by the relative scripts/ path"
has "Bash(bash ./scripts/pipeline-vcs.sh:*)" "validator: pipeline-vcs.sh by the ./scripts/ path"
has "Bash(bash $SCRIPTS/pipeline-vcs.sh:*)" "validator: pipeline-vcs.sh by the install dir"
has "Bash(bash ~${SCRIPTS#"$(cd "$HOME" && pwd)"}/pipeline-vcs.sh:*)" "validator: pipeline-vcs.sh by the ~/ path (an agent writes ~/.talos/scripts/...)"
has "Bash(bash scripts/talos.sh:*)" "validator: talos.sh by the relative path"
has "Bash(bash $SCRIPTS/talos.sh:*)" "validator: talos.sh by the install dir"
has "Bash(git status:*)" "validator: read-only git status"
has "Bash(git diff:*)" "validator: read-only git diff"
has "Bash(git log:*)" "validator: read-only git log"
has "Bash(git show:*)" "validator: read-only git show"
has "Bash(git rev-parse:*)" "validator: read-only git rev-parse"
has "Bash(git ls-files:*)" "validator: read-only git ls-files"
has "Bash(git branch)" "validator: git branch with no arguments only"
hasnt "Bash(git branch:*)" "validator: no prefix rule on git branch (it would allow -D)"
has "Bash(bash tests/test-greet.sh:*)" "validator: a verify command (it reproduces the issue)"
has "Bash(npm test:*)" "validator: every verify command"
hasnt "Edit" "validator: no Edit"
hasnt "Write" "validator: no Write"
hasnt "Bash(git:*)" "validator: not all of git"
has "--add-dir" "validator: --add-dir"
has "$SCRIPTS" "validator: the install dir is the --add-dir"
has "--disallowedTools" "validator: the install dir is denied to Edit and Write"
has "Edit(/$SCRIPTS/**)" "validator: Edit denied under the install dir (// absolute form)"
has "Write(/$SCRIPTS/**)" "validator: Write denied under the install dir"
hasnt "--permission-mode" "validator: no permission mode when unset"
assert_not_contains "$ARGV" "--dangerously-skip-permissions" "validator: never skips permissions"
# `--allowedTools` is variadic; stdin must never be parsed as a rule.
assert_eq "[--]" "${ARGV##* }" "validator: -- terminates the option list"
assert_contains "$LOG_ALL" "the task text" "validator: task reaches the runner"

# ── per role ─────────────────────────────────────────────────────────────────
run_role developer
has "Edit" "developer: Edit"
has "Write" "developer: Write"
has "Bash(git:*)" "developer: git"
has "Bash(bash tests/test-greet.sh:*)" "developer: the verify commands"
has "Bash(bash scripts/pipeline-vcs.sh:*)" "developer: the base set"

run_role qa
has "Bash(bash tests/test-greet.sh:*)" "qa: the verify commands"
hasnt "Edit" "qa: no Edit"
hasnt "Write" "qa: no Write"
hasnt "Bash(git:*)" "qa: not all of git"

run_role docs
has "Edit" "docs: Edit"
has "Write" "docs: Write"
hasnt "Bash(git:*)" "docs: not all of git"
hasnt "Bash(npm test:*)" "docs: no verify commands"

for r in reviewer security pm adversarial planner; do
  run_role "$r"
  has "Bash(bash scripts/pipeline-vcs.sh:*)" "$r: the base set"
  hasnt "Edit" "$r: no Edit"
  hasnt "Bash(npm test:*)" "$r: no verify commands"
done

# ── docs commits its own edit, and nothing wider (#607) ──────────────────────
# allows <argv> <command>: does a Bash rule after --allowedTools permit the command?
# The two shapes the default list uses: `Bash(<prefix>:*)` (the prefix alone, or
# followed by a space) and `Bash(<the exact command>)`.
allows() {
  local _body _rest="${1#*"[--allowedTools] "}"
  _rest="${_rest%%" [--"*}"
  while [[ "$_rest" == *"[Bash("* ]]; do
    _rest="${_rest#*"[Bash("}"
    _body="${_rest%%")]"*}"
    case "$_body" in
      *":*") _body="${_body%":*"}"; [[ "$2" == "$_body" || "$2" == "$_body "* ]] && return 0 ;;
      *) [ "$2" = "$_body" ] && return 0 ;;
    esac
  done
  return 1
}

run_role docs
DOCS_ARGV="$ARGV"
# Its one git write is a verb of a script the list already names: commit-docs pushes
# only the PR's head branch (tests/test-worktree-commit-docs.sh). A raw git write
# pushes whatever branch is checked out, so the role has none.
DOCS_COMMIT="bash scripts/pipeline-worktree.sh commit-docs 9 -- docs/reference.md"
if allows "$ARGV" "$DOCS_COMMIT"; then pass "AC1 docs may run: $DOCS_COMMIT"; else fail "AC1 docs may run: $DOCS_COMMIT" "no rule allows it"; fi
GIT_WRITES=("git add docs/reference.md" "git add -A" "git add -f .env" "git commit -m docs" "git commit --no-verify -m docs"
            "git commit --amend" "git push" "git push origin HEAD" "git push --force" "git push -f"
            "git push --force-with-lease" "git push origin HEAD --force" "git push origin +HEAD" "git push origin main"
            "git push origin HEAD:main" "git push --delete origin main" "git reset --hard origin/main"
            "git checkout main" "git switch main" "git rebase main" "git branch -D main")
for c in "${GIT_WRITES[@]}"; do
  if allows "$ARGV" "$c"; then fail "AC1 docs may not run: $c" "a rule allows it"; else pass "AC1 docs may not run: $c"; fi
done

# The read-only roles write nothing: no Edit, no Write, no raw git write (commit-docs
# itself refuses every role but docs: tests/test-worktree-commit-docs.sh).
for r in qa reviewer security validator pm adversarial planner; do
  run_role "$r"
  hasnt "Edit" "AC2 $r: no Edit"
  hasnt "Write" "AC2 $r: no Write"
  allowed=""
  for c in "${GIT_WRITES[@]}"; do
    allows "$ARGV" "$c" && allowed="$allowed [$c]"
  done
  assert_eq "" "$allowed" "AC2 $r: no rule allows a git write"
done

# ── a role profile asks for nothing its allowlist refuses (#607) ─────────────
# instructed_git <profile>: the git commands a profile tells its role to run, one per
# line: each backticked span that starts with `git ` and each `git ...` line of a
# fenced block, outside a sentence that forbids it (never / do not / must not).
instructed_git() {
  python3 -I -c '
import re, sys
text = open(sys.argv[1], encoding="utf-8").read()
text = re.sub(r"\A---\n.*?\n---\n", "", text, flags=re.S)
def fence(m):
    for line in m.group(1).splitlines():
        if line.strip().startswith("git "):
            print(line.strip())
    return ""
text = re.sub(r"^[ \t]*```[^\n]*\n(.*?)^[ \t]*```[ \t]*$", fence, text, flags=re.S | re.M)
for para in re.split(r"\n[ \t]*\n", text):
    spans = []
    def keep(m):
        spans.append(" ".join(m.group(1).split()))
        return "\x00%d\x00" % (len(spans) - 1)
    flat = " ".join(re.sub(r"`([^`]+)`", keep, para).split())
    for sentence in re.split(r"(?<=[.!?])\s+", flat):
        if re.search(r"\b(never|do not|don.t|must not)\b", sentence, re.I):
            continue
        for i in re.findall(r"\x00(\d+)\x00", sentence):
            if spans[int(i)].startswith("git "):
                print(spans[int(i)])
' "$1"
}

printf '%s\n' 'Then run `git push --force` to publish, and `bash x.sh`.' '' \
  'IMPORTANT: never run `git checkout`, `git switch`, or' '`git pull` in your working directory.' \
  > "$SANDBOX/profile.md"
assert_eq "git push --force" "$(instructed_git "$SANDBOX/profile.md")" \
  "AC3 an instructed git command is read, a forbidden one (wrapped over two lines) is not"

for f in "$TALOS_ROOT"/agents/*.md; do
  r="$(basename "$f" .md)"
  run_role "$r"
  refused=""
  while IFS= read -r c; do
    [ -n "$c" ] || continue
    allows "$ARGV" "$c" || refused="$refused [$c]"
  done <<EOF
$(instructed_git "$f")
EOF
  assert_eq "" "$refused" "AC3 $r: its allowlist permits every git command its profile instructs"
done
# The docs profile commits through commit-docs, written as its allowlist permits it.
DOCS_VERB="$(grep -o '`bash scripts/pipeline-worktree.sh commit-docs [^`]*`' "$TALOS_ROOT/agents/docs.md" | head -n 1 | tr -d '`')"
if [ -n "$DOCS_VERB" ] && allows "$DOCS_ARGV" "$DOCS_VERB"; then
  pass "AC3 docs: the profile commits with commit-docs, which its allowlist permits"
else
  fail "AC3 docs: the profile commits with commit-docs, which its allowlist permits" "in agents/docs.md: ${DOCS_VERB:-<no commit-docs command>}"
fi

# ── the judge roles read only (scorer, retro) ────────────────────────────────
# Their data is in the prompt and their calling scripts make every write, so an
# injected line must find no script, git or verify rule to run. span: the
# --allowedTools rules alone (the retro prompt follows `--`).
span() { local _s="${1#*"[--allowedTools] "}"; printf '%s' "${_s%%" [--"*}"; }
set_cfg '{"verify": ["bash tests/test-greet.sh", "npm test"]}'
reads_only() {  # <label>: $ARGV allows Read Glob Grep and no Bash rule
  for t in --allowedTools Read Glob Grep; do has "$t" "$1: $t"; done
  assert_not_contains "$(span "$ARGV")" "[Bash(" "$1: no Bash rule in --allowedTools"
  for c in "bash scripts/pipeline-vcs.sh create-issue x" "bash scripts/talos.sh done 1"; do
    if allows "$ARGV" "$c"; then fail "$1 may not run: $c" "a rule allows it"; else pass "$1 may not run: $c"; fi
  done
}
run_role scorer
assert_not_contains "$STDERR" "role definition not found" "AC2 scorer finds its installed role profile"
assert_contains "$LOG_ALL" "CLAUDE ARGS" "AC2 scorer invokes the claude runner"
reads_only "AC4 scorer"
TALOS_ROLE_PROFILE="$TALOS_ROOT/templates/prompts/retro.md" run_role retro
reads_only "AC5 retro"
for r in developer qa docs validator reviewer security pm adversarial planner; do
  run_role "$r"
  for t in "Bash(bash scripts/pipeline-vcs.sh:*)" "Bash(bash scripts/talos.sh:*)" "Bash(git status:*)"; do
    has "$t" "AC6 $r keeps $t"
  done
done
set_cfg '{"agents": {"roles": {"scorer": {"claude_allowed_tools": ["Bash(mine:*)"]}}}}'
run_role scorer
has "Bash(mine:*)" "AC7 scorer: agents.roles.scorer.claude_allowed_tools still applies"
has "--add-dir" "AC7 scorer: --add-dir"
has "Edit(/$SCRIPTS/**)" "AC7 scorer: Edit denied on the scripts dir"

# ── the usage-capture variant and the text variant both carry them ───────────
set_cfg '{"agents": {"capture_usage": false}}'
run_role validator
has "--allowedTools" "text mode (capture_usage false): --allowedTools"
assert_not_contains "$ARGV" "[--output-format]" "text mode: no --output-format"
set_cfg '{}'
run_role validator
has "--output-format" "json mode: --output-format json still added"
has "--allowedTools" "json mode: --allowedTools"
has "--add-dir" "json mode: --add-dir"

# ── agents.claude_allowed_tools extends the default (role-first) ─────────────
set_cfg '{"agents": {"claude_allowed_tools": ["Bash(npm run lint:*)", "Edit(docs/**)"]}}'
run_role validator
has "Bash(npm run lint:*)" "config: agents.claude_allowed_tools is added"
has "Edit(docs/**)" "config: a path rule is added"
has "Bash(bash scripts/pipeline-vcs.sh:*)" "config: the default is still there"
set_cfg '{"agents": {"claude_allowed_tools": ["Bash(npm run lint:*)"], "roles": {"qa": {"claude_allowed_tools": ["Bash(make e2e:*)"]}}}}'
run_role qa
has "Bash(make e2e:*)" "config: agents.roles.qa.claude_allowed_tools is added for qa"
hasnt "Bash(npm run lint:*)" "config: the role list wins over the global one (role-first)"
run_role docs
has "Bash(npm run lint:*)" "config: other roles keep the global list"

# an entry that could change the command line or the rule list is dropped
set_cfg '{"agents": {"claude_allowed_tools": ["--dangerously-skip-permissions", "Bash(ok:*)", "Bash(a\nb:*)", "", "Bash(unbalanced", "Edit)(x", "Bash(a,b:*)"]}}'
run_role validator
hasnt "--dangerously-skip-permissions" "config: a flag-shaped entry is never passed"
has "Bash(ok:*)" "config: the valid entry beside the bad ones is kept"
assert_contains "$STDERR" "claude_allowed_tools" "config: a dropped entry is warned about"
assert_not_contains "$ARGV" "unbalanced" "config: an unbalanced rule is dropped"
assert_not_contains "$ARGV" "Edit)(x" "config: a mis-nested rule is dropped"
assert_not_contains "$ARGV" "Bash(a,b:*)" "config: a rule with a comma is dropped"
assert_not_contains "$ARGV" "Bash(a
b:*)" "config: a rule with a newline is dropped"

# ── agents.claude_permission_mode: explicit opt-in ───────────────────────────
set_cfg '{"agents": {"claude_permission_mode": "bypassPermissions"}}'
run_role developer
has "--permission-mode" "mode: --permission-mode is passed when set"
has "bypassPermissions" "mode: with the configured value"
set_cfg '{"agents": {"claude_permission_mode": "acceptEdits", "roles": {"docs": {"claude_permission_mode": "dontAsk"}}}}'
run_role docs
has "dontAsk" "mode: the role value wins"
run_role developer
has "acceptEdits" "mode: other roles use the global value"
set_cfg '{"agents": {"claude_permission_mode": "yolo"}}'
run_role developer
hasnt "--permission-mode" "mode: an unknown mode is not passed"
assert_contains "$STDERR" "claude_permission_mode" "mode: an unknown mode is warned about"
set_cfg '{"agents": {"claude_permission_mode": "--dangerously-skip-permissions"}}'
run_role developer
assert_not_contains "$ARGV" "--dangerously-skip-permissions" "mode: a flag-shaped mode is never passed"

# ── verify commands: only what a prefix rule can say safely ──────────────────
set_cfg '{"verify": ["make test && wipe it", "echo $(id)", "x*", "bash -c \"a\"", "cat `id`", "a;b", "a|b", "a>b", "(sub)", "back\\slash", "good --flag value", "bash tests/run-tests.sh --quiet", "npm run test:unit"]}'
run_role developer
has "Bash(good --flag value:*)" "verify: a plain command is mapped"
has "Bash(bash tests/run-tests.sh --quiet:*)" "verify: a command with flags is mapped"
has "Bash(npm run test:unit:*)" "verify: a colon inside the command is kept"
for bad in 'wipe it' '$(id)' 'x*' 'bash -c' '`id`' 'a;b' 'a|b' 'a>b' '(sub)' 'back\slash'; do
  assert_not_contains "$ARGV" "$bad" "verify: '$bad' never reaches the rule list"
done
assert_contains "$STDERR" "verify" "verify: skipped commands are warned about"
assert_not_contains "$STDERR" "wipe it" "verify: the warning does not echo the command text"
# nothing that came from verify may begin with '-' after --allowedTools (flag injection)
set_cfg '{"verify": ["--dangerously-skip-permissions", "-x"]}'
run_role developer
assert_not_contains "$ARGV" "--dangerously-skip-permissions" "verify: a flag-shaped command is skipped"
assert_not_contains "$ARGV" "[Bash(--" "verify: no rule begins with a flag"

# ── an explicit --allowedTools / skip flag in runner_args wins ───────────────
set_cfg '{"agents": {"runner_args": ["--allowedTools", "Bash(mine:*)"]}}'
run_role developer
assert_contains "$ARGV" "[Bash(mine:*)]" "runner_args: the owner's --allowedTools is passed"
assert_not_contains "$ARGV" "Bash(bash scripts/pipeline-vcs.sh:*)" "runner_args: the default allowlist is not added on top"
set_cfg '{"agents": {"runner_args": ["--dangerously-skip-permissions"], "claude_permission_mode": "plan"}}'
run_role developer
assert_not_contains "$ARGV" "--allowedTools" "runner_args: skip-permissions leaves no allowlist to add"
assert_not_contains "$ARGV" "--permission-mode" "runner_args: and no second permission mode"
set_cfg '{"agents": {"runner_args": ["--permission-mode", "plan"], "claude_permission_mode": "dontAsk"}}'
run_role developer
assert_not_contains "$ARGV" "[dontAsk]" "runner_args: the owner's --permission-mode is the one that counts"

# ── other runners are untouched ──────────────────────────────────────────────
set_cfg '{"agents": {"runner": "codex"}}'
: > "$RUNNER_LOG"
bash "$AGENT" developer "x" >/dev/null 2>&1 </dev/null
assert_not_contains "$(cat "$RUNNER_LOG")" "--allowedTools" "codex: no claude flags"

# ── TALOS_PARALLEL_CHILD: read-only direct Claude, or nothing is launched ────
# parallel <agent args...>, after optional VAR=value words: status in $PRC.
PCTX="$(printf '%040d:spec-%016d:%064d:%064d' 1 2 3 4)"
parallel() {
  local _env=()
  while [[ "$1" == *=* ]]; do _env+=("$1"); shift; done
  : > "$RUNNER_LOG"
  printf 'the task text' | env TALOS_PARALLEL_CHILD=1 TALOS_RESULT_READONLY=1 TALOS_RESULT_CONTEXT="$PCTX" \
    ANTHROPIC_BASE_URL= TALOS_ROLE_PROFILE="$TALOS_ROOT/agents/reviewer.md" ${_env[@]+"${_env[@]}"} \
    bash "$AGENT" "$@" >/dev/null 2>"$ERR"
  PRC=$?
  STDERR="$(cat "$ERR")"
}
refused() {  # <detail> <label>
  assert_eq "4" "$PRC" "parallel: $2 exits 4"
  assert_contains "$STDERR" "reason=parallel-ineligible detail=$1" "parallel: $2 names $1"
  assert_eq "" "$(cat "$RUNNER_LOG")" "parallel: $2 launches no runner"
}
set_cfg '{"agents": {"model": "opus"}}'
for r in reviewer security adversarial; do
  parallel "$r" -
  assert_eq "0" "$PRC" "parallel: $r runs"
  assert_eq "CLAUDE ARGS: [-p] [--setting-sources] [] [--model] [opus] [--output-format] [json] [--restricted] [--safe-mode] [--disable-slash-commands] [--strict-mcp-config] [--no-session-persistence] [--tools] [Read,Grep,Glob] [--allowedTools] [Read] [Grep] [Glob] [--]" \
    "$(grep '^CLAUDE ARGS' "$RUNNER_LOG")" "parallel: $r gets exactly the restricted argv"
done
parallel --availability reviewer
assert_eq "0" "$PRC" "parallel: an eligible preflight passes"
assert_eq "" "$(cat "$RUNNER_LOG")" "parallel: the preflight launches no runner"

parallel developer -;                                       refused role "a writing role"
parallel TALOS_PARALLEL_CHILD=yes reviewer -;               refused flag "a value other than 1"
parallel TALOS_RESULT_READONLY= reviewer -;                 refused readonly "a writable result"
parallel TALOS_RESULT_CONTEXT=structured reviewer -;        refused result-context "a malformed context"
parallel TALOS_ROLE_PROFILE= reviewer -;                    refused role-profile "an unpinned profile"
parallel ANTHROPIC_BASE_URL=http://127.0.0.1:9 reviewer -;  refused gateway "a gateway endpoint"
parallel CLAUDE_CODE_USE_BEDROCK=1 reviewer -;              refused gateway "a provider override"
parallel ANTHROPIC_API_KEY=test reviewer -;                 refused gateway "API billing"

while IFS='|' read -r detail json; do
  set_cfg "$json"
  parallel reviewer -
  refused "$detail" "config $json"
  parallel --availability reviewer
  refused "$detail" "preflight of $json"
done <<'CASES'
model|{}
runner|{"agents": {"model": "opus", "runner": "codex"}}
runner|{"agents": {"model": "opus", "roles": {"reviewer": {"runner": "custom", "runner_cmd": "claude -p"}}}}
runner-args|{"agents": {"model": "opus", "runner_args": ["--dangerously-skip-permissions"]}}
fallback|{"agents": {"model": "opus", "fallback": ["codex"]}}
api-credits|{"agents": {"model": "opus", "claude_api_credits": true}}
accounting|{"agents": {"model": "opus", "capture_usage": false}}
permission-mode|{"agents": {"model": "opus", "claude_permission_mode": "bypassPermissions"}}
allowed-tools|{"agents": {"model": "opus", "roles": {"reviewer": {"claude_allowed_tools": ["Bash(x:*)"]}}}}
observers|{"agents": {"model": "opus"}, "observers": [{"name": "x", "stages": ["reviewer"], "collect": "true"}]}
CASES

# A refusal comes before the owner's commands run, not only before the runner.
set_cfg "{\"agents\": {\"model\": \"opus\"}, \"vcs\": {\"token_command\": \"touch $SANDBOX/ran\"}, \"hooks\": {\"pre_dispatch\": \"touch $SANDBOX/ran\", \"post_stage\": \"touch $SANDBOX/ran\"}}"
parallel reviewer -
refused hooks "a configured hook"
assert_file_absent "$SANDBOX/ran" "parallel: no token command or hook ran"

# ── cwd inside the scripts dir (Talos developing itself): no --add-dir ───────
set_cfg '{}'
mkdir -p "$SANDBOX/self"
cp -R "$HOME/.talos/scripts" "$SANDBOX/self/scripts"
: > "$RUNNER_LOG"
( cd "$SANDBOX/self/scripts" && bash "$SANDBOX/self/scripts/pipeline-agent.sh" validator "x" >/dev/null 2>&1 </dev/null )
ARGV="$(grep '^CLAUDE ARGS' "$RUNNER_LOG" | head -n 1)"
hasnt "--add-dir" "self-hosting: no --add-dir when the scripts are inside the cwd"
hasnt "--disallowedTools" "self-hosting: and nothing is denied"

# ── #1540: a profile never instructs a body through a refused idiom ──────────
# The headless permission checker has no rule for `read`-assigned variables,
# `mkdir` or `cat >` writes, so a profile that tells its role to assemble a
# verdict or comment body that way sends the role to a command it cannot run.
# Every body must reach its verb on stdin (one command, quoted heredoc) or, for
# the developer's PR body, as a file the Write tool wrote. AC1: the idioms are
# gone from every profile, and every concrete --body-file route is stdin or the
# developer's Write-tool file. (`<path>` names draft-append's assembled file --
# a verb's output, not one the role writes -- and has no verdict.)
for f in "$TALOS_ROOT"/agents/*.md; do
  r="$(basename "$f" .md)"
  ids=""
  for idiom in 'read -r' 'mkdir' 'cat >'; do
    grep -qF -- "$idiom" "$f" && ids="$ids [$idiom]"
  done
  assert_eq "" "$ids" "AC1 $r: no read/mkdir/cat body idiom in its profile"
  stray=""
  while IFS= read -r b; do
    [ -n "$b" ] || continue
    b="${b%]}"   # `[--body-file -]` is the optional-argument form of the same route
    case "$b" in
      -|'<path>') : ;;
      .talos/developer-pr-"<N>".body) [ "$r" = developer ] || stray="$stray [$b]" ;;
      *) stray="$stray [$b]" ;;
    esac
  done <<BODYFILES
$(grep -oE -- '--body-file [^ `]+' "$f" | sed 's/^--body-file //')
BODYFILES
  assert_eq "" "$stray" "AC1 $r: every body reaches its verb on stdin or the Write-tool file"
done
if grep -q 'Write tool' "$TALOS_ROOT/agents/developer.md"; then
  pass "AC1 developer: the PR body is written with the Write tool"
else
  fail "AC1 developer: the PR body is written with the Write tool" "agents/developer.md never names the Write tool"
fi
# AC2: the fix widens no allowlist -- no role gains a Bash rule for the idioms
# its profile no longer needs (scripts/pipeline-agent.sh does not change).
for r in developer qa docs reviewer security validator pm adversarial planner; do
  run_role "$r"
  widened=""
  for c in 'read -r X' 'mkdir -p .talos' 'cat > .talos/b.body' 'printf %s x' 'cd .talos' 'rm -f .talos/b.body'; do
    allows "$ARGV" "$c" && widened="$widened [$c]"
  done
  assert_eq "" "$widened" "AC2 $r: its allowlist gains no rule for read/mkdir/cat/printf/cd/rm"
done

finish
