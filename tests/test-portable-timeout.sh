#!/usr/bin/env bash
# test-portable-timeout.sh -- #1122: GitHub's macOS runner has neither
# `timeout` nor actionlint. Tests bound a command with helpers.sh's
# run_bounded (timeout, then gtimeout, then a python3 timer), and the canary's
# macOS job installs the pinned actionlint. Tests are named by criterion id.
# No network, no real gh; canary.yml is read as text.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

# The word the scan below looks for, as data: this file holds no bare call.
W=timeout

# A PATH holding every tool on this one except timeout and gtimeout, as links in
# a sandbox dir (the first match on PATH wins, as in a normal lookup).
MINBIN="$SANDBOX/minbin"
mkdir -p "$MINBIN"
python3 -I - "$MINBIN" "$PATH" <<'PYEOF'
import os, sys
dest, path = sys.argv[1], sys.argv[2]
for d in path.split(os.pathsep):
    if not os.path.isabs(d) or not os.path.isdir(d):
        continue
    for name in os.listdir(d):
        src = os.path.join(d, name)
        if name in {"timeout", "gtimeout"} or not os.access(src, os.X_OK) or os.path.isdir(src):
            continue
        try:
            os.symlink(src, os.path.join(dest, name))
        except FileExistsError:
            pass
PYEOF
assert_eq "" "$(env PATH="$MINBIN" sh -c 'command -v timeout; command -v gtimeout' 2>/dev/null)" "AC1 the minimal PATH has neither timeout nor gtimeout"

# min_bounded <seconds> <cmd...>: run_bounded on that minimal PATH.
min_bounded() {
  env PATH="$MINBIN" "$BASH" -c '. "$1"; shift; run_bounded "$@"' _ "$TALOS_ROOT/tests/helpers.sh" "$@"
}

# ── AC1: the bound is hit without timeout/gtimeout ──────────────────────────
T0="$(wall_s)"
min_bounded 5 true; rc=$?
BASE="$(since_s "$T0")"
assert_eq "0" "$rc" "AC1 a command inside the bound exits 0"
T0="$(wall_s)"
min_bounded 1 sleep 5; rc=$?
ELAPSED="$(since_s "$T0")"
assert_eq "124" "$rc" "AC1 run_bounded 1 sleep 5 exits 124"
assert_cut_short "AC1 run_bounded 1 sleep 5 is cut short (${ELAPSED}s, baseline ${BASE}s)" "$ELAPSED" "$BASE" 5
# The whole process group dies: a surviving child would hold the pipe open.
T0="$(wall_s)"
out="$(min_bounded 1 sh -c 'sleep 30 & wait')"; rc=$?
ELAPSED="$(since_s "$T0")"
assert_eq "124" "$rc" "AC1 a command with a child process exits 124"
assert_cut_short "AC1 the child is killed with the command (${ELAPSED}s, baseline ${BASE}s)" "$ELAPSED" "$BASE" 30

# ── AC2: the command's own status and stdout ────────────────────────────────
out="$(min_bounded 5 sh -c 'exit 3')"; rc=$?
assert_eq "3" "$rc" "AC2 run_bounded 5 sh -c 'exit 3' exits 3"
out="$(min_bounded 5 sh -c 'echo passed through; exit 3')"; rc=$?
assert_eq "3" "$rc" "AC2 a command that prints still exits with its own code"
assert_eq "passed through" "$out" "AC2 the command's stdout is passed through"

# ── AC3: timeout first, then gtimeout ───────────────────────────────────────
STUB="$SANDBOX/stubbin"
mkdir -p "$STUB"
# stub_bound <name>: a fake bounding tool that logs its name and arguments.
stub_bound() {
  printf '#!/bin/sh\necho "%s $*" >> "$STUB_BOUND_LOG"\nexit 7\n' "$1" > "$STUB/$1"
  chmod +x "$STUB/$1"
}
export STUB_BOUND_LOG="$SANDBOX/bound.log"
stub_bound gtimeout
: > "$STUB_BOUND_LOG"
env PATH="$STUB:$MINBIN" "$BASH" -c '. "$1"; run_bounded 9 echo hi' _ "$TALOS_ROOT/tests/helpers.sh" >/dev/null 2>&1; rc=$?
assert_eq "7|g$W 9 echo hi" "$rc|$(cat "$STUB_BOUND_LOG")" "AC3 with no timeout on PATH, gtimeout is the one called"
stub_bound timeout
: > "$STUB_BOUND_LOG"
env PATH="$STUB:$PATH" "$BASH" -c '. "$1"; run_bounded 9 echo hi' _ "$TALOS_ROOT/tests/helpers.sh" >/dev/null 2>&1; rc=$?
assert_eq "7|$W 9 echo hi" "$rc|$(cat "$STUB_BOUND_LOG")" "AC3 a stub timeout first on PATH is the one called"

# ── AC4: no bare timeout/gtimeout outside helpers.sh ────────────────────────
# bare_calls <dir>: file:line of every call in a shell or python file under
# <dir>: the word in command position with an argument. helpers.sh is exempt.
bare_calls() {
  python3 -I - "$1" <<'PYEOF'
import os, re, sys
root = sys.argv[1]
word = r"g?timeout"
shell = re.compile(
    r"(?:^|[;&|({`!]|(?<![\w-])(?:then|do|else|elif|if|while|until|exec|time|nohup|command|env|xargs)\s)"
    r"\s*(?:[A-Za-z_]\w*=(?:\"[^\"]*\"|'[^']*'|[^\s\"']*)\s+)*"
    + word + r"(?=\s+[-0-9\"'$])")
argv = re.compile(r"[\[(]\s*['\"]" + word + r"['\"]\s*,")
for base, dirs, files in os.walk(root):
    dirs.sort()
    for name in sorted(files):
        path = os.path.join(base, name)
        rel = os.path.relpath(path, root)
        if rel == "helpers.sh" or os.path.islink(path):
            continue
        with open(path, errors="replace") as f:
            lines = f.read().split("\n")
        first = lines[0] if lines else ""
        is_sh = name.endswith((".sh", ".bash")) or re.match(r"#!.*\b(ba|z|da)?sh\b", first)
        if not (is_sh or name.endswith(".py")):
            continue
        for i, line in enumerate(lines, 1):
            if line.lstrip().startswith("#"):
                continue
            if (is_sh and shell.search(line)) or argv.search(line):
                print("%s:%d" % (rel, i))
PYEOF
}
# Positive control.
FIX="$SANDBOX/ac4-fixture"
mkdir -p "$FIX/sub"
{
  printf '%s 5 sleep 1\n' "$W"
  printf '  out="$(%s 10 bash x)"; rc=$?\n' "$W"
  printf 'A=1 B="two words" g%s "$N" bash x\n' "$W"
  printf 'if true; then %s -k 1 2 x; fi\n' "$W"
  printf 'env PATH="$P" %s 3 x\n' "$W"
} > "$FIX/bad.sh"
printf '#!/bin/sh\nexec %s 5 x\n' "$W" > "$FIX/sub/stub"
printf 'subprocess.run(["%s", "5", "x"])\n' "$W" > "$FIX/sub/bad.py"
{
  printf '# %s 5 in a comment\n' "$W"
  printf 'command -v %s >/dev/null; command -v g%s\n' "$W" "$W"
  printf 'run_bounded 5 sleep 1\n'
  printf 'echo "a lock %s answers; Verify %s: 600000 ms"\n' "$W" "$W"
} > "$FIX/good.sh"
printf '%s 5 x\n' "$W" > "$FIX/helpers.sh"
assert_eq "bad.sh:1 bad.sh:2 bad.sh:3 bad.sh:4 bad.sh:5 sub/bad.py:1 sub/stub:2" \
  "$(bare_calls "$FIX" | tr '\n' ' ' | sed 's/ $//')" "AC4 the scan reports every planted bare call and nothing else"
assert_eq "" "$(bare_calls "$TALOS_ROOT/tests")" "AC4 no file under tests/ other than helpers.sh calls a bare timeout or gtimeout"

# ── AC5: the fd-3 isolation test passes without timeout/gtimeout ────────────
# inner_fails <log>: an inner run's failures, relabelled so their AC ids are not
# read as this file's.
inner_fails() { grep -A1 '^FAIL' "$1" | head -20 | sed 's/^FAIL  /inner failure: /'; }
env PATH="$MINBIN" "$BASH" "$TALOS_ROOT/tests/test-check-table-fd3-isolation.sh" > "$SANDBOX/ac5.out" 2>&1; rc=$?
assert_eq_ctx "0" "$rc" "AC5 test-check-table-fd3-isolation.sh passes without timeout/gtimeout" "$(inner_fails "$SANDBOX/ac5.out")"
# Positive control: the fallback hands fd 3 to the command, so a verb that
# blocks on it is still caught (a timer that closed fd 3 would pass AC5 blindly).
env PATH="$MINBIN" "$BASH" "$TALOS_ROOT/tests/test-fd3-isolation-bound.sh" > "$SANDBOX/ac5b.out" 2>&1; rc=$?
assert_eq_ctx "0" "$rc" "AC5 without timeout/gtimeout a verb that blocks on fd 3 is still reported as a hang" "$(inner_fails "$SANDBOX/ac5b.out")"

# ── AC6: the canary's macOS job installs the pinned actionlint ──────────────
CANARY="$TALOS_ROOT/.github/workflows/canary.yml"
TESTS_YML="$TALOS_ROOT/.github/workflows/tests.yml"
# job_block <file> <job> -- the lines of one top-level job under `jobs:`.
job_block() {
  awk -v job="$2" '
    /^jobs:/ { injobs = 1; next }
    injobs && /^[^ #]/ { injobs = 0 }
    injobs && /^  [A-Za-z0-9_-]+:/ { cur = $1; sub(/:$/, "", cur); on = (cur == job) }
    injobs && on { print }
  ' "$1"
}
# version_of <job block>: its ACTIONLINT_VERSION value.
version_of() {
  printf '%s\n' "$1" | sed -n "s/^[[:space:]]*ACTIONLINT_VERSION:[[:space:]]*['\"]\{0,1\}\([0-9][0-9.]*\).*/\1/p"
}
mac="$(job_block "$CANARY" macos | grep -v '^[[:space:]]*#')"
want="$(version_of "$(job_block "$TESTS_YML" workflow-lint)")"
assert_contains "$want" "." "AC6 tests.yml's workflow-lint job pins a version"
assert_eq "$want" "$(version_of "$mac")" "AC6 the canary's macos job pins the same actionlint version"
# The install step: from its `- name:` line to the next step.
step="$(printf '%s\n' "$mac" | awk '/^      - / { on = /actionlint/ } on')"
assert_contains "$step" 'releases/download/v${ACTIONLINT_VERSION}' "AC6 the step downloads that version's release"
assert_contains "$step" 'actionlint_${ACTIONLINT_VERSION}_darwin_${arch}.tar.gz' "AC6 the step downloads the darwin asset"
assert_contains "$step" 'arm64) arch=arm64' "AC6 an arm64 runner gets the arm64 asset"
assert_contains "$step" 'x86_64) arch=amd64' "AC6 an x86_64 runner gets the amd64 asset"
assert_contains "$step" 'actionlint_${ACTIONLINT_VERSION}_checksums.txt' "AC6 the step downloads the release's checksums file"
assert_contains "$step" 'grep " ${tarball}\$" checksums.txt | shasum -a 256 -c -' "AC6 the tarball is checked against the checksums file"
assert_contains "$step" 'shell: bash' "AC6 the step runs with pipefail, so a missing checksum line fails it"
assert_contains "$step" '>> "${GITHUB_PATH}"' "AC6 actionlint is put on PATH for later steps"
install_at="$(printf '%s\n' "$mac" | grep -n 'name: Install actionlint' | head -1 | cut -d: -f1)"
shard_at="$(printf '%s\n' "$mac" | grep -n 'name: Run test shard' | head -1 | cut -d: -f1)"
if [ -n "$install_at" ] && [ -n "$shard_at" ] && [ "$install_at" -lt "$shard_at" ]; then
  pass "AC6 the install step runs before the test shard step"
else
  fail "AC6 the install step runs before the test shard step" "install line: ${install_at:-none}, shard line: ${shard_at:-none}"
fi

# ── AC7 (same): CI never skips the lint (#1006) ─────────────────────────────
NOLINT="$SANDBOX/empty-path"
mkdir -p "$NOLINT"
env CI=true PATH="$NOLINT" "$BASH" "$TALOS_ROOT/tests/test-workflow-lint.sh" --probe >/dev/null 2>&1; rc=$?
assert_eq "2" "$rc" "AC7 with CI set and no actionlint on PATH the lint probe still fails"

finish
