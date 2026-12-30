# helpers.sh — shared assertions and sandbox setup for talos tests.
# Source this from every test file. Requires TALOS_ROOT to be exported
# by run-tests.sh (falls back to the repo root relative to this file).

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
STUBS_DIR="$TALOS_ROOT/tests/stubs"

# Hermetic user-level config (#336). pipeline-config.sh layers
# ${TALOS_HOME:-$HOME/.talos}/talos.pipeline.* under every project config, so a
# developer's real ~/.talos (or an ambient TALOS_HOME) would otherwise answer
# lookups in any test that does not call make_sandbox. Point it at a path that
# no local user can create -- every test file sources this helper, so the fix
# holds for `bash tests/<file>.sh` as well as for the runner. make_sandbox
# replaces this with a clean sandbox HOME (and unsets TALOS_HOME); a test that
# exercises a user-level file does so inside its own sandbox. The path sits
# below /dev/null (a character device, never a directory) rather than under
# $TMPDIR, where another account on a shared host could pre-create it with a
# config (#340). pipeline-config.sh only tests `[ -f "$dir/talos.pipeline.*" ]`,
# so a non-directory parent reads as "no user-level file" on macOS and Linux.
export TALOS_HOME="/dev/null/talos-test-no-user-config"
# Tests never join a developer's live lane directory (#1713).
unset TALOS_FLEET_DIR TALOS_DETACHED TALOS_LANE_STOP

# Hermetic legacy secrets file (#476). pipeline-secrets.sh falls back to
# $HOME/.hermes/.env, and a test must never read the real one. An empty
# TALOS_HERMES_ENV switches the fallback off for every test file; make_sandbox
# points it at a path inside the sandbox, where a test that exercises the
# fallback writes its file (an ambient TALOS_HERMES_ENV is overwritten here).
export TALOS_HERMES_ENV=""

# Hermetic Oracles fetch (#1144). install.sh fetches @tanstack/oracles with npm;
# point it at a source that cannot exist, so no test reaches the real npm or the
# network. A test of the Oracles step sets or unsets this itself.
export TALOS_ORACLES_SOURCE="/dev/null/talos-test-no-oracles"

# Hermetic file modes (#443). The global config is refused when it is group- or
# world-writable (pipeline-secrets.sh, the config-file trust check), and a test
# writes one with a plain redirect, so the mode it gets is the caller's umask: a
# 002 umask (a Linux login shell, some CI runners) makes it 0664 and the loader
# reads it as absent. Pin 022 for every test file; the trust check itself is
# never weakened, and tests that want a bad mode chmod it explicitly.
umask 022

_PASS=0
_FAIL=0

# Result-line protocol: `  ok  <label>` on stdout, `FAIL  <label>` on stderr,
# and the failure detail on the line after it at six spaces. `pipeline-criteria.sh
# map` reads exactly those shapes, so nothing else a helper prints may look like
# one. A multi-line label or detail (a CI log in an `expected:` value, say) used
# to spill its continuation lines at column 0, where a line reading `FAIL  AC2
# ...` inside the message was counted as a real AC2 result (#1283). Indent every
# line of the message at six spaces -- deeper than any accepted result shape --
# so a quoted value can never start a result. Single-line output is unchanged.
pass() { _PASS=$((_PASS + 1)); printf '  ok  %s\n' "${1//$'\n'/$'\n      '}"; }

fail() {
  _FAIL=$((_FAIL + 1))
  printf 'FAIL  %s\n' "${1//$'\n'/$'\n      '}" >&2
  [ -n "${2:-}" ] && printf '      %s\n' "${2//$'\n'/$'\n      '}" >&2
}

assert_eq() {  # $1=expected $2=actual $3=label
  if [ "$1" = "$2" ]; then pass "$3"; else fail "$3" "expected: $1 | actual: $2"; fi
}

assert_contains() {  # $1=haystack $2=needle $3=label
  case "$1" in
    *"$2"*) pass "$3" ;;
    *) fail "$3" "missing: $2 | in: $(printf '%s' "$1" | head -c 300)" ;;
  esac
}

assert_not_contains() {  # $1=haystack $2=needle $3=label
  case "$1" in
    *"$2"*) fail "$3" "unexpected: $2" ;;
    *) pass "$3" ;;
  esac
}

assert_file_exists() {  # $1=path $2=label
  if [ -f "$1" ]; then pass "$2"; else fail "$2" "file not found: $1"; fi
}

assert_file_absent() {  # $1=path $2=label
  if [ -e "$1" ]; then fail "$2" "file should not exist: $1"; else pass "$2"; fi
}

assert_exit_code() {  # $1=expected $2=actual $3=label
  assert_eq "$1" "$2" "$3"
}

# assert_eq_ctx -- like assert_eq, but appends extra diagnostic context (e.g.
# a captured stderr stream) to the failure message only. Passing tests print
# nothing extra; failing tests get the context that would otherwise be
# silently redirected to /dev/null, which is exactly what a flaky CI failure
# needs to be diagnosable from the log alone (#208).
assert_eq_ctx() {  # $1=expected $2=actual $3=label $4=context
  if [ "$1" = "$2" ]; then
    pass "$3"
  else
    fail "$3" "expected: $1 | actual: $2 | stderr: ${4:-<empty>}"
  fi
}

# safe_mktemp_dir [template] — `mktemp -d` that fails closed (#459). Prints the
# new directory, or returns 1 with nothing on stdout when mktemp fails or the
# result is empty or not a directory. An unchecked `X="$(mktemp -d)"` leaves X
# empty, and a later `rm -rf "$X/..."` then deletes from `/`. Use it as
#   X="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-foo.XXXXXX")" || exit 1
# (`exit`, not `return`, at file level: inside `$(...)` the helper can only
# return, so the caller has to stop the test). tests/test-unsafe-cleanup-guard.sh
# fails on a `$(mktemp` assignment with no `||` after it.
safe_mktemp_dir() {
  local _smd_dir
  _smd_dir="$(mktemp -d "$@")" || return 1
  if [ -z "$_smd_dir" ] || [ ! -d "$_smd_dir" ]; then
    printf 'safe_mktemp_dir: ERROR: mktemp -d returned %s\n' "${_smd_dir:-an empty path}" >&2
    return 1
  fi
  printf '%s\n' "$_smd_dir"
}

# _is_trap_owner — true only in the process that ran make_sandbox (or that set
# _SANDBOX_OWNER="${BASHPID:-$$}" itself). A test file that installs its own EXIT
# trap guards the body with it: `trap '_is_trap_owner && { ...; }' EXIT`.
#
# _sandbox_cleanup — make_sandbox's EXIT-trap body. Removes $SANDBOX only in the
# process that created it (see the owner note at the trap in make_sandbox).
# BASHPID is bash >= 4; bash 3.2 falls back to $$, where the race cannot occur.
_is_trap_owner() { [ "${BASHPID:-$$}" = "${_SANDBOX_OWNER:-}" ]; }
_sandbox_cleanup() {
  _is_trap_owner || return 0
  [ -n "${SANDBOX:-}" ] || return 0
  rm -rf "$SANDBOX"
}

# make_sandbox — create an isolated temp dir with a git repo + fake origin.
# Sets SANDBOX and cds into it. Cleaned up automatically on exit.
#
# WARNING (#121): make_sandbox cds into a temp dir and registers an EXIT trap
# that deletes it. This function must only be called inside a subprocess
# (e.g. "bash tests/my-test.sh") — never sourced into the caller's own shell.
# Sourcing it changes the caller's CWD to a directory that gets deleted when
# the subprocess exits, stranding the caller in a non-existent path.
#
# The guard below detects the sourced case by comparing BASH_SOURCE[-1]
# (the outermost file in the call stack) with $0 (the running script). When
# a test file is executed directly ("bash tests/test-foo.sh"), both equal the
# test file path. When helpers.sh is sourced into an interactive shell,
# BASH_SOURCE[-1] differs from $0 — the guard fires and returns 1.
make_sandbox() {
  # Guard: refuse when called from a sourced context.
  # BASH_SOURCE[-1] (bash 4+) is spelled out portably for bash 3.2 (macOS).
  _msb_outer="${BASH_SOURCE[${#BASH_SOURCE[@]}-1]:-}"
  if [ -n "$_msb_outer" ] && [ "$_msb_outer" != "$0" ]; then
    printf 'make_sandbox: ERROR: do not source test files -- run them directly:\n' >&2
    printf '  bash %s\n' "$_msb_outer" >&2
    printf 'Sourcing make_sandbox cds the caller shell into a temp dir that is\n' >&2
    printf 'deleted on exit, stranding the caller in a non-existent path.\n' >&2
    unset _msb_outer
    return 1
  fi
  unset _msb_outer

  # Isolate from ambient identity/override env vars (#208). A developer shell
  # (or a Talos agent invoking this very suite from inside a worktree) commonly
  # exports one or more of these -- CLAUDE_CONFIG_DIR in particular routinely
  # points at a real ~/.claude on a machine with Claude Code installed. Left
  # ambient, they redirect install_talos's "global" install (and the role/
  # identity vars pipeline-agent.sh reads) outside the per-test sandbox: two
  # tests racing on the same real path under the parallel runner, or a test
  # silently overwriting a developer's real ~/.talos or ~/.claude.
  #
  # XDG_RUNTIME_DIR (#252): pipeline-status.sh's board sentinel cache resolves
  # to "${XDG_RUNTIME_DIR:-$HOME/.cache}/talos" -- on a machine/CI runner
  # where XDG_RUNTIME_DIR is set ambiently (common under a systemd user
  # session), leaving it exported here would make every test write its
  # sentinel to that *real*, shared location instead of the sandboxed HOME
  # set below -- exactly how the real ~/.cache/talos got poisoned with a
  # stale cross-owner cache in the first place.
  #
  # TALOS_CLAIM_STATE, TALOS_COLLECT_CACHE, TALOS_RUN_PID (#554, #560): what
  # `talos.sh run` exports, so every stage it starts inherits them. Left set,
  # a test's collect skips its own config and current-user stub and reads
  # list-assignees under the run's login; its `next` reads, overwrites and
  # drops the live run's cached state; its leases carry the run's pid.
  #
  # TALOS_REPO_CACHE (#1208): also exported by `talos.sh next`/`run`, and the
  # same inheritance. Left set, a test's standalone cacheable verbs
  # (list-assignees, list-needs-owner, base-protection) replay a previous
  # call's body from the sandbox HOME instead of reading the fixture live --
  # e.g. `TALOS_REPO_CACHE=1 bash tests/test-needs-owner.sh` answers its
  # unlabelled second fixture with the first fixture's listing. A test that
  # wants the reuse exports it itself, as test-scoped-collect-perf-1208.sh
  # does.
  #
  # TALOS_MODEL, TALOS_RUNNER (#419, #539): the stage's own attempt.
  # `pipeline-worktree.sh checkpoint` falls back to both, so a test's handoff
  # would record a runner and model the test never passed.
  #
  # TALOS_TRANSCRIPT_PATH (#604): the session transcript `cost --summary` reads
  # for its last line; a test's report must not end with the caller's session.
  # MAX_FIX_ATTEMPTS (#1151): an owner's one-off cap for a run reaches its
  # stages, whose test runs pin the configured cap.
  #
  # TALOS_PROFILE, TALOS_HARNESS, TALOS_PROFILE_RUNNER_OPTIONAL (#1211): the
  # profile/harness an operator selects in their own environment, and the
  # map-only runner opt-out `talos.sh map` exports. Left set, they change the
  # suite's results: with TALOS_PROFILE=local exported, every sandboxed test
  # that loads config stops reason=profile-unknown on a sandbox config that
  # defines no `local` profile. A test that wants a profile or harness sets it
  # after make_sandbox, as tests already do today.
  #
  # TALOS_RUN_QUEUE_CI, TALOS_RUN_QUEUE_CI_NOTE (#1235): the run's resolved
  # merge.queue_ci, exported to every child of a `talos.sh run`. Left set (a QA
  # stage running the suite inside a run), every sandboxed queue-ci answers the
  # outer run's value instead of the test's config.
  #
  # CLAUDE_CODE_AUTO_COMPACT_WINDOW, TALOS_CONTEXT_WINDOW (#1225): an operator
  # who caps their own Claude Code's auto-compaction exports the first; both
  # travel to runner children. Left set, they answer precedence checks for the
  # operator instead of for the test. A test that wants one sets it after
  # make_sandbox, as tests/test-context-window.sh does.
  unset TALOS_HOME CLAUDE_PLUGIN_ROOT CLAUDE_CONFIG_DIR TALOS_AGENTS_HOME XDG_RUNTIME_DIR \
        TALOS_ISSUE TALOS_ISSUE_NUMBER TALOS_ROLE TALOS_PR TALOS_WORKTREE_PATH \
        TALOS_DISPATCH_ID TALOS_DISPATCH_SHA TALOS_RUN_STARTED \
        TALOS_CLAIM_STATE TALOS_COLLECT_CACHE TALOS_REPO_CACHE TALOS_RUN_PID TALOS_MODEL TALOS_RUNNER \
        TALOS_RUN_QUEUE_CI TALOS_RUN_QUEUE_CI_NOTE \
        TALOS_TRANSCRIPT_PATH MAX_FIX_ATTEMPTS \
        TALOS_PROFILE TALOS_HARNESS TALOS_PROFILE_RUNNER_OPTIONAL \
        CLAUDE_CODE_AUTO_COMPACT_WINDOW TALOS_CONTEXT_WINDOW
  # PIPELINE_CONFIG, TALOS_RUN_BASE_CONFIG (#1219): `talos.sh run` points both at
  # its base-branch copy of the repo config, and every stage inherits them. Left
  # set, a sandbox's own talos.pipeline.json would never be read. An operator's
  # own PIPELINE_CONFIG (not the run's copy) is left as it was.
  if [ -n "${PIPELINE_CONFIG:-}" ] && [ "$PIPELINE_CONFIG" = "${TALOS_RUN_BASE_CONFIG:-}" ]; then
    unset PIPELINE_CONFIG
  fi
  unset TALOS_RUN_BASE_CONFIG TALOS_RUN_BASE_BLOB TALOS_RUN_PROJECT TALOS_RUN_STAGE \
        TALOS_RUN_POLICY TALOS_RUN_SEAL TALOS_RUN_DRAFT TALOS_RUN_MODELS
  # PIPELINE_BASE_BRANCH, PIPELINE_LABEL_FILTER, TALOS_BASE_BRANCH (#1218): a lane
  # run sets the first two for its whole run and pipeline-verify.sh exports the
  # third to the tests it runs. Left set, they would answer base_branch and
  # issues.label_filter for the lane instead of for the test's own config.
  unset PIPELINE_BASE_BRANCH PIPELINE_LABEL_FILTER TALOS_BASE_BRANCH

  # Fail closed (#448): a failed mktemp must not leave SANDBOX empty with the
  # EXIT trap armed and the caller still in its own directory (every later
  # `git init` or write would land in the cwd). About 100 callers do not write
  # `|| exit 1`, so the helper exits itself: this point is only reachable from a
  # directly executed test file (the sourced case returned above), so exiting
  # ends that test, never an interactive shell.
  SANDBOX="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-test.XXXXXX")" || {
    printf 'make_sandbox: ERROR: mktemp -d failed under %s -- not continuing\n' "${TMPDIR:-/tmp}" >&2
    SANDBOX=""
    exit 1
  }
  # Owner-guarded (#565): bash >= 5 installs a fatal-signal handler once an EXIT
  # trap exists, and a forked child inherits it until it execs or clears traps.
  # A `( sleep 30 ) & kill "$!"` that wins the race (Linux schedules the parent
  # first; macOS runs the child first, so it never showed locally) makes the
  # child run THIS trap and delete the live test's sandbox. Only the process
  # that created the sandbox may remove it.
  _SANDBOX_OWNER="${BASHPID:-$$}"
  trap '_sandbox_cleanup' EXIT
  cd "$SANDBOX" || exit 1
  git init -q
  git remote add origin git@github.com:acme/widget.git
  # Hermetic HOME. pipeline-notify.sh reads webhooks and bot credentials from
  # ${TALOS_HOME:-$HOME/.talos}/.env and the legacy ~/.hermes/.env (#443,
  # scripts/pipeline-secrets.sh), so on a developer machine with Slack/Discord/
  # Buzz configured the real values bleed into the sandbox and invert
  # credential-absence assertions ("without private key produces no buzz output"
  # starts finding a key). Kept as a subdirectory so HOME is never the repo root
  # itself, and seeded with a gitconfig so suites that commit still resolve an
  # identity. NOTE: this HOME sits inside the sandbox's own git work tree, and
  # the .env trust check refuses a .env inside any work tree -- so a test that
  # needs a user-level .env to be READ points TALOS_HOME at a directory outside
  # it (see tests/test-secret-refs.sh, which drops the sandbox repo first).
  mkdir -p "$SANDBOX/.home"
  export HOME="$SANDBOX/.home"
  export TALOS_HERMES_ENV="$HOME/.hermes/.env"
  printf '[user]\n\tname = talos-test\n\temail = test@talos.invalid\n' > "$HOME/.gitconfig"
  # Hermetic `claude` (#335). install.sh --global registers the talos plugin
  # through `claude plugin ...`, which on a machine with Claude Code would write
  # that user's Claude config and fetch the agent-skills dependency over the
  # network. Put a stub first on PATH so no test reaches the real binary; it
  # keeps its state and log under the sandbox HOME (inside the already-untracked
  # .home, so the sandbox repo's `git status` is unchanged). A test of the
  # "no claude on PATH" cases builds its own stripped PATH, as it always did.
  export CLAUDE_STUB_STATE="$HOME/.claude-stub/state"
  export CLAUDE_PLUGIN_LOG="$HOME/.claude-stub/plugin.log"
  unset CLAUDE_STUB_NO_PLUGIN CLAUDE_STUB_LIST_RAW CLAUDE_STUB_ADD_FAIL CLAUDE_STUB_INSTALL_FAIL CLAUDE_STUB_UPDATE_RC
  mkdir -p "$HOME/.claude-stub"
  export PATH="$STUBS_DIR/plugin-claude:$PATH"
  # Hermetic `origin` (#1219). `talos.sh run` reads the base branch's config from
  # origin, and the sandbox origin above (git@github.com:...) can never be
  # fetched. `git remote get-url origin` must stay that URL (slug derivation
  # reads it, and url.*.insteadOf would rewrite it), so ssh itself is stubbed:
  # every ssh URL serves SANDBOX_ORIGIN_REPO, an empty bare repository by
  # default, where no base branch exists (the run reads the checkout's layer
  # and notes config-base-absent). A push is refused, as the network did. A test
  # that wants a base branch pushes to that repository or points the variable
  # at its own.
  # An ambient GIT_CONFIG_COUNT (a CI or agent host's url.*.insteadOf, say) would
  # send that URL elsewhere than ssh: the sandbox's git reads no such list.
  unset GIT_CONFIG_COUNT
  git init -q --bare "$HOME/.origin-empty.git"
  export SANDBOX_ORIGIN_REPO="$HOME/.origin-empty.git"
  cat > "$HOME/.git-ssh-origin" <<'TALOS_sshstub1219Fp6Rk2Yw'
#!/bin/sh
# git's "simple" ssh variant: <host> <command>.
for _a in "$@"; do _cmd="$_a"; done
case "$_cmd" in
  git-upload-pack\ *) exec git upload-pack "${SANDBOX_ORIGIN_REPO:?}" ;;
esac
echo "sandbox ssh: no network" >&2
exit 128
TALOS_sshstub1219Fp6Rk2Yw
  chmod +x "$HOME/.git-ssh-origin"
  export GIT_SSH_COMMAND="$HOME/.git-ssh-origin" GIT_SSH_VARIANT=simple
}

# use_stubs — put the gh/curl/nak stubs first on PATH and reset their logs.
# Sets GH_LOG, CURL_LOG, NAK_LOG, and NAK_ENV_LOG (files the stubs append every
# invocation to; NAK_ENV_LOG carries nak's NOSTR_* environment, #281).
use_stubs() {
  export PATH="$STUBS_DIR:$PATH"
  export GH_LOG="$SANDBOX/gh.log"
  export CURL_LOG="$SANDBOX/curl.log"
  export CURL_QUEUE="$SANDBOX/curl.queue"        # optional: one canned response per line
  export CURL_LINK_QUEUE="$SANDBOX/curl.link.queue"  # optional: Link: next URL per call
  export NAK_LOG="$SANDBOX/nak.log"
  export NAK_QUEUE="$SANDBOX/nak.queue"     # optional: "fail"/"reject"/"hang" or canned event JSON per line
  export NAK_ENV_LOG="$SANDBOX/nak.env.log" # NOSTR_* env vars seen by the nak stub
  export VERIFY_LOG="$SANDBOX/verify.log"   # one line per simulated `verify:` run (#195)
  : > "$GH_LOG"; : > "$CURL_LOG"; : > "$CURL_QUEUE"; : > "$CURL_LINK_QUEUE"
  : > "$NAK_LOG"; : > "$NAK_QUEUE"; : > "$NAK_ENV_LOG"; : > "$VERIFY_LOG"
}

# ── bounded runs (#1122) ─────────────────────────────────────────────────────
# run_bounded <seconds> <command...>: run a command (not a shell function) with
# a time limit. GitHub's macOS runner has no `timeout`, so no test calls it
# directly: timeout, then gtimeout, then a python3 timer that kills the
# command's process group (the order of talos-statusline.sh's _run). Exits 124
# when the bound is hit, else with the command's own status. close_fds=False:
# the command keeps the caller's fds (Popen would otherwise close fd 3).
run_bounded() {
  local _rb_s="$1"
  shift
  if command -v timeout >/dev/null 2>&1; then
    timeout "$_rb_s" "$@"
  elif command -v gtimeout >/dev/null 2>&1; then
    gtimeout "$_rb_s" "$@"
  else
    python3 -I -c 'import os, signal, subprocess, sys
try:
    p = subprocess.Popen(sys.argv[2:], start_new_session=True, close_fds=False)
except OSError as e:
    print("run_bounded: %s: %s" % (sys.argv[2], e.strerror), file=sys.stderr)
    sys.exit(127 if isinstance(e, FileNotFoundError) else 126)
try:
    rc = p.wait(float(sys.argv[1]))
except subprocess.TimeoutExpired:
    try:
        os.killpg(p.pid, signal.SIGKILL)
    except OSError:
        pass
    p.wait()
    sys.exit(124)
sys.exit(rc if rc >= 0 else 128 - rc)' "$_rb_s" "$@"
  fi
}

# finish — print summary for this file and exit non-zero on any failure.
# ── wall-clock checks (#593) ─────────────────────────────────────────────────
# A test that times work shares the CPU with the rest of the suite, so a fixed
# number of seconds fails under load. These judge against the same run instead.
# wall_s: the time in seconds (two decimals) on a clock every process shares.
# Not time.monotonic(): each call here is a new process, and on macOS that
# clock counts from the process's own start, so any wait would read 0.
wall_s() { python3 -I -c 'import time; print("%.2f" % time.time())'; }
# since_s <wall_s value>: the seconds elapsed since then.
since_s() { python3 -I -c 'import sys, time; print("%.2f" % (time.time() - float(sys.argv[1])))' "$1"; }
# assert_cut_short <label> <elapsed> <baseline> <uncut>: a timeout cut a long
# wait short. <baseline> is the same command without the long wait, timed in
# this run; a wait that was NOT cut adds all of <uncut> to it, a cut one only
# the timeout, so "less than half of <uncut> over the baseline" holds under any
# load that slows both runs alike.
assert_cut_short() {
  if python3 -I -c 'import sys; e, b, u = map(float, sys.argv[1:4]); sys.exit(0 if e - b < u / 2 else 1)' "$2" "$3" "$4"; then
    pass "$1"
  else
    fail "$1" "elapsed ${2}s over a ${3}s baseline: the ${4}s wait was not cut short"
  fi
}
# assert_linear <label> <t_small> <t_big> <ratio>: the big input (ratio x the
# small one) took at most 4 x ratio x the small input's time, plus a 1 s floor
# for process start-up. A linear scan takes about ratio x; a quadratic one
# ratio^2 x and fails.
assert_linear() {
  if python3 -I -c 'import sys; s, b, r = map(float, sys.argv[1:4]); sys.exit(0 if b <= 4 * r * s + 1.0 else 1)' "$2" "$3" "$4"; then
    pass "$1"
  else
    fail "$1" "${3}s for the input ${4}x the size of one that took ${2}s: not linear"
  fi
}

finish() {
  printf '%s: %d passed, %d failed\n' "$(basename "$0")" "$_PASS" "$_FAIL"
  [ "$_FAIL" -eq 0 ]
}
