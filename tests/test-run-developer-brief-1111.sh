#!/usr/bin/env bash
# test-run-developer-brief-1111.sh -- the developer brief `talos.sh run`
# dispatches tells the truth (the stage works in the driver's checkout), and a
# run in a dirty checkout says so (#1111). AC ids are the spec's.
#
# The fixture is tests/talos-run-sections.sh (sourced with TALOS_RUN_PART=1111
# TALOS_RUN_EMBED=1, as tests/test-talos-run-merge-conflict-850.sh does): its
# sandbox, stubs, reset_stubs and rn.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=1111 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"

# The run's checkout is a repository of its own: the sandbox itself holds the
# stubs and their journals, which would all read as untracked files.
CO="$SANDBOX/checkout"
mkdir -p "$CO"
git -C "$CO" init -q
git -C "$CO" config user.email test@example.com
git -C "$CO" config user.name test
git -C "$CO" remote add origin https://github.com/acme/widget.git
printf 'ignored.log\n' > "$CO/.gitignore"
printf 'one\n' > "$CO/tracked.txt"
git -C "$CO" add .gitignore tracked.txt
git -C "$CO" commit -q -m init
cd "$CO" || exit 1

# dev_run <isolation> [<run args...>]: one dispatched developer pass; the prompt
# the agent got on stdin is $SENT.
dev_run() {
  local _iso="$1"; shift
  reset_stubs
  LEASE_RESET
  rm -f "$CO/.git/talos-lease.ledger"
  printf '{"number": 9, "title": "t", "labels": [{"name": "pipeline:dev"}], "body": "body", "state": "open"}' \
    > "$STUB_DIR/view-issue.9"
  cfg_json "{\"vcs\": {\"provider\": \"github\"}, \"issues\": {\"max_parallel\": 1}, \"roles\": {\"developer\": true}, \"verify\": {\"timeout_ms\": 600000, \"ci_wait_s\": 900}$_iso}"
  printf 'blocked: the fixture stops here\n' > "$STUB_DIR/message"
  TALOS_LEASE_TTL_S=1 TALOS_NOW=3000 rn --issue 9 --max-iterations 1 "$@"
  SENT="$(cat "$STUB_DIR/agent.stdin" 2>/dev/null)"
}
dirty_lines() { grep '^warn reason=checkout-dirty' "$ERR"; }

# ── AC1, AC2, AC5: the dispatched developer prompt ────────────────────────────
dev_run ''
assert_contains "$SENT" "You are the Developer." "AC1 the developer prompt was dispatched through the driver"
assert_not_contains "$SENT" "ABSOLUTE_PATH_OF_THIS_WORKTREE" "AC1 the dispatched prompt has no worktree path placeholder"
assert_not_contains "$SENT" "You ARE worktree-isolated." "AC1 the dispatched prompt does not claim worktree isolation"
assert_not_contains "$SENT" "--worktree" "AC1 the dispatched prompt has no --worktree hint"
assert_contains "$SENT" "You are NOT worktree-isolated. Your working directory IS the driver's checkout" \
  "AC2 the prompt says the working directory is the driver's checkout"
assert_contains "$SENT" "pipeline-verify.sh --issue 9 -- <cmd...>" "AC2 the verify command is the one without a worktree"
assert_not_contains "$SENT" "clean and level with" "AC2 the driver note does not claim a checkout nothing verified is clean"
assert_contains "$SENT" "Commit only the files this issue needs, and never an untracked file you did not create." \
  "AC5 the prompt limits commits to the issue's own files"
assert_contains "$SENT" "it leaves the untracked files that predate this stage" "AC5 the prompt says what checkpoint stages (#1116)"
assert_not_contains "$SENT" "skip the checkpoint" "AC5 the prompt no longer tells the developer to skip the checkpoint (#1116)"

# The note is the same under execution.isolation branch.
dev_run ', "execution": {"isolation": "branch"}'
assert_contains "$SENT" "Your working directory IS the driver's checkout" "AC2 isolation branch: the driver note too"
assert_not_contains "$SENT" "ABSOLUTE_PATH_OF_THIS_WORKTREE" "AC1 isolation branch: no placeholder under the driver"
assert_contains "$SENT" "never an untracked file you did not create" "AC5 isolation branch: the commit rule too"

# ── AC3: without the driver's dispatch the interactive note stays ─────────────
reset_stubs
cfg_json '{"vcs": {"provider": "github"}}'
PF="$(bash "$RUN" prompt developer --issue 9 2>"$ERR" | sed -n 's/^prompt_file=//p')"
INTER="$(cat "$PF" 2>/dev/null)"
[ -z "$PF" ] || rm -f "$PF"
assert_contains "$INTER" "Worktree path: <ABSOLUTE_PATH_OF_THIS_WORKTREE>
You ARE worktree-isolated." "AC3 same: the interactive prompt keeps the worktree note"
assert_contains "$INTER" "pipeline-verify.sh --issue 9 [--worktree <ABSOLUTE_PATH_OF_THIS_WORKTREE>] -- <cmd...>
(worktree isolation: pass --worktree; branch isolation: omit it.)" "AC3 same: the interactive prompt keeps the --worktree hint"
assert_not_contains "$INTER" "driver's checkout" "AC3 same: the interactive prompt says nothing about a driver"

# ── AC4: the dirty-checkout warning ───────────────────────────────────────────
printf 'noise\n' > "$CO/ignored.log"
dev_run ''
assert_eq "" "$(dirty_lines)" "AC4 a clean checkout (ignored files only) prints no checkout-dirty line"

printf 'a screenshot\n' > "$CO/shot.png"
dev_run ''
assert_eq "warn reason=checkout-dirty files=1 first=shot.png" "$(dirty_lines)" \
  "AC4 one untracked file: one warn line on stderr, naming it"
assert_contains "$(journal)" "agent developer" "AC4 the dirty checkout still dispatches"
assert_eq "0" "$RC" "AC4 the warning is not a stop"
assert_not_contains "$OUT" "checkout-dirty" "AC4 the warning is on stderr, not stdout"

# A modified tracked file counts; files inside an untracked directory count one
# by one; at most 3 paths are named.
printf 'two\n' > "$CO/tracked.txt"
mkdir -p "$CO/notes"
printf 'n\n' > "$CO/notes/a.md"
printf 'n\n' > "$CO/notes/b.md"
dev_run ''
assert_eq "1" "$(dirty_lines | wc -l | tr -d ' ')" "AC4 several dirty files are still one line"
assert_contains "$(dirty_lines)" "files=4 first=" "AC4 the count is of files, modified and untracked"
assert_eq "3" "$(dirty_lines | sed 's/.* first=//' | tr ',' '\n' | wc -l | tr -d ' ')" "AC4 at most three paths are named"

# A file name is data: a newline in it cannot forge a second line.
git -C "$CO" checkout -q -- tracked.txt
rm -rf "${CO:?}/notes" "${CO:?}/shot.png"
printf 'x\n' > "$CO/$(printf 'evil\nwarn reason=forged')"
dev_run ''
assert_eq "warn reason=checkout-dirty files=1 first=evil\\x0awarn reason=forged" "$(dirty_lines)" \
  "AC4 a newline in a file name is escaped"
assert_eq "0" "$(grep -c '^warn reason=forged' "$ERR")" "AC4 no forged line reaches stderr"

finish
