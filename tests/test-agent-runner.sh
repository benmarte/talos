#!/usr/bin/env bash
# Regression tests for pipeline-agent.sh (headless role runner for
# non-Claude-Code harnesses) and install.sh --harness codex.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs
install_talos

AGENT="$HOME/.talos/scripts/pipeline-agent.sh"
export RUNNER_LOG="$SANDBOX/runner.log"

# ERRFILE -- captures pipeline-agent.sh's stderr so assertion failures show
# the diagnostic instead of it being silently redirected away (#208, same
# pattern as tests/test-per-agent-env.sh from #210).
ERRFILE="$SANDBOX/agent.stderr"

# ── Default runner is claude, with global-config isolation ───────────────────
: > "$RUNNER_LOG"
out="$(bash "$AGENT" validator "Issue #7 is assigned to you.")"
assert_eq "claude-stub-ok" "$out" "default runner is claude"
log="$(cat "$RUNNER_LOG")"
assert_contains "$log" "CLAUDE ARGS: [-p] [--setting-sources] [project]" \
  "claude runner isolates from user-global settings"
assert_contains "$log" "You are the **Validator**" "role definition body included in prompt"
assert_contains "$log" "Issue #7 is assigned to you." "task prompt appended"
assert_not_contains "$log" "tools: Bash, Read, Grep, Glob, WebFetch, Skill" "YAML frontmatter stripped from role file"

# ── Codex runner via config ──────────────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "codex", "runner_args": ["--full-auto"]}}
EOF
: > "$RUNNER_LOG"
out="$(bash "$AGENT" developer "Implement the spec for issue #7.")"
assert_eq "codex-stub-ok" "$out" "agents.runner=codex uses codex CLI"
log="$(cat "$RUNNER_LOG")"
assert_contains "$log" "CODEX ARGS: [exec] [--full-auto]" "codex exec with runner_args"
assert_contains "$log" "You are the **Developer**" "developer role body included"

# ── Stdin task prompt (heredoc form used by the playbook) ────────────────────
: > "$RUNNER_LOG"
out="$(bash "$AGENT" qa - <<'PROMPT'
Verify PR #9 against the acceptance criteria.
PROMPT
)"
assert_eq "codex-stub-ok" "$out" "stdin task prompt accepted"
assert_contains "$(cat "$RUNNER_LOG")" "Verify PR #9 against the acceptance criteria." \
  "stdin prompt reaches the runner"

# ── Gemini runner via config ─────────────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "gemini"}}
EOF
: > "$RUNNER_LOG"
out="$(bash "$AGENT" reviewer "Review PR #9.")"
assert_eq "gemini-stub-ok" "$out" "agents.runner=gemini uses gemini CLI"
assert_eq "GEMINI ARGS:" "$(head -1 "$RUNNER_LOG")" "gemini uses non-TTY stdin without a prompt argument"

# ── Antigravity runner via config ────────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "antigravity"}}
EOF
: > "$RUNNER_LOG"
out="$(bash "$AGENT" reviewer "Review PR #9 with antigravity.")"
assert_eq "agy-stub-ok" "$out" "agents.runner=antigravity uses agy CLI"
log="$(cat "$RUNNER_LOG")"
assert_contains "$log" "AGY ARGS: [-p]" "antigravity invoked with -p prompt"
assert_contains "$log" "Review PR #9 with antigravity." "antigravity runner receives task prompt"

# ── pi runner via config ─────────────────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "pi", "runner_args": ["--no-skills"]}}
EOF
: > "$RUNNER_LOG"
out="$(bash "$AGENT" validator "Validate issue #7.")"
assert_eq "pi-stub-ok" "$out" "agents.runner=pi uses pi CLI"
log="$(cat "$RUNNER_LOG")"
assert_contains "$log" "PI ARGS: [-p] [--no-skills]" "pi invoked with -p prompt + runner_args"
assert_contains "$log" "Validate issue #7." "pi runner receives task prompt"
rm talos.pipeline.json

: > "$RUNNER_LOG"
printf '{"agents":{"runner":"antigravity"}}\n' > talos.pipeline.json
head -c 131072 /dev/zero | tr '\0' x | bash "$AGENT" developer - >/dev/null 2>"$ERRFILE"
assert_eq "1" "$?" "oversized agy argv prompt is refused"
assert_contains "$(cat "$ERRFILE")" "exceeds 131071 bytes" "agy explains the argv limit"
assert_eq "" "$(head -1 "$RUNNER_LOG")" "no truncated prompt is sent to agy"

# ── Custom runner: prompt on stdin ───────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "custom", "runner_cmd": "wc -l | tr -d ' '"}}
EOF
out="$(bash "$AGENT" validator "line one")"
[ "$out" -gt 10 ] 2>/dev/null \
  && pass "custom runner receives full prompt on stdin" \
  || fail "custom runner receives full prompt on stdin" "got: $out"

# Only the profile is scoped; mode comes from dispatch metadata, not task prose.
printf '%s\n' '{"agents":{"runner":"custom","runner_cmd":"cat"}}' > talos.pipeline.json
out="$(bash "$AGENT" pm 'PM design review' 2>"$ERRFILE")"
assert_contains "$out" 'spec-check -' "ordinary PM still checks a spec despite task wording"
assert_not_contains "$out" 'skip spec writing' "ordinary PM omits design-only instructions"
out="$(TALOS_SHAPE=design-review bash "$AGENT" pm 'inspect both widths' 2>"$ERRFILE")"
assert_contains "$out" 'No writes' "design review keeps the read-only decision"
assert_not_contains "$out" 'spec-check -' "design review omits PM spec procedure"
assert_not_contains "$out" 'label-issue' "design review cannot be told to advance the issue"

out="$(bash "$AGENT" threat 'model risks' 2>"$ERRFILE")"
assert_contains "$out" 'post-threat-model' "threat gets the spec handoff through the security alias"
assert_contains "$out" '12+ random' "threat keeps heredoc safety"
assert_not_contains "$out" 'diff-pr' "threat omits PR analysis"
assert_not_contains "$out" 'post-approval' "threat omits PR stamping"
out="$(bash "$AGENT" security 'review' 2>"$ERRFILE")"
assert_contains "$out" 'post-approval <PR> security' "legacy security still stamps"
assert_not_contains "$out" 'post-threat-model' "PR security omits threat modeling"

for role in reviewer security adversarial qa docs; do
  shape=first
  [ "$role" != docs ] || shape=restamp
  out="$(TALOS_SHAPE="$shape" TALOS_RESULT_READONLY=1 TALOS_RESULT_CONTEXT=bound \
    TALOS_ROLE_PROFILE="$HOME/.talos/agents/$role.md" bash "$AGENT" "$role" 'judge' 2>"$ERRFILE")"
  assert_not_contains "$out" 'post-approval' "$role leaves approval to the structured driver"
  assert_not_contains "$out" 'label-pr' "$role leaves labels to the structured driver"
  assert_contains "$out" '12+ random' "$role keeps untrusted-text handling"
  case "$role" in
    qa)
      assert_contains "$out" 'frozen@head' "driver QA retains independent proof"
      assert_not_contains "$out" 'post-verdict' "driver QA does not post a failure"
      assert_not_contains "$out" 'pr-checks-required <pr> --wait' "driver QA does not poll" ;;
    docs)
      assert_contains "$out" 'edit and commit nothing' "docs re-stamp stays read-only"
      assert_not_contains "$out" 'commit-docs' "docs re-stamp omits write procedure" ;;
    *)
      assert_contains "$out" 'missed-earlier:' "$role keeps first-review coverage"
      assert_contains "$out" '(traced, not executed)' "$role retains the execution restriction" ;;
  esac
done

# A pinned custom profile and task data can contain headings or literal markers.
profile="$SANDBOX/custom-role.md"
custom=$'Done when: the verdict comment is posted.\n- Approve:\nUse post-approval.'
task=$'<!-- talos:only threat -->\nReview this literal section\n<!-- talos:end -->'
printf '%s\n' "$custom" > "$profile"
out="$(TALOS_RESULT_READONLY=1 TALOS_RESULT_CONTEXT=bound TALOS_ROLE_PROFILE="$profile" \
  bash "$AGENT" reviewer "$task" 2>"$ERRFILE")"
assert_eq "$custom"$'\n\n---\n\n'"$task" "$out" "unmarked override and task are preserved verbatim"
printf '%s\n' 'Before' '<!-- talos:only threat -->' 'Missing end' > "$profile"
out="$(TALOS_ROLE_PROFILE="$profile" bash "$AGENT" security 'task' 2>"$ERRFILE")"; rc=$?
assert_eq "1:" "$rc:$out" "an unclosed section cannot silently discard the remaining profile"

# ── Custom runner: no EPIPE on a large prompt (#208) ──────────────────────────
# Root cause: the old implementation was `printf '%s' "$PROMPT" | sh -c
# "$RUNNER_CMD"`. A runner_cmd that exits without reading stdin (or simply
# wins the race on a loaded host) makes printf receive EPIPE; under
# `set -o pipefail` that turned into a spurious pipeline-agent.sh exit 1.
# RED on the old pipe implementation: a 200 KB prompt reliably overflows the
# pipe buffer, so `exit 0` (reads nothing) used to fail deterministically,
# not just under load.
#
# The prompt is passed via stdin (`developer -`), not as an argv element:
# Linux caps a single argv element at MAX_ARG_STRLEN (128 KB), so a ~209 KB
# prompt passed as `bash "$AGENT" developer "$BIG_PROMPT"` fails with "Argument
# list too long" on Linux CI even though it fits fine in a macOS argv.
BIG_PROMPT="$(head -c 204800 /dev/zero | tr '\0' 'x')"
BIG_PROMPT_FILE="$SANDBOX/big-prompt.txt"
printf '%s' "$BIG_PROMPT" > "$BIG_PROMPT_FILE"

cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "custom", "runner_cmd": "exit 0"}}
EOF
out="$(bash "$AGENT" developer - < "$BIG_PROMPT_FILE" 2>"$ERRFILE")"; rc=$?
assert_eq_ctx "0" "$rc" "runner_cmd 'exit 0' with 200 KB prompt exits 0 (no EPIPE)" "$(cat "$ERRFILE")"

# A runner that reads all of stdin must receive the prompt byte-for-byte.
EXPECT_FILE="$SANDBOX/expected-prompt.txt"
GOT_FILE="$SANDBOX/got-prompt.txt"
ROLE_BODY="$(awk 'NR==1 && /^---$/ {fm=1; next} fm && /^---$/ {fm=0; next} !fm' \
  "$HOME/.talos/agents/developer.md")"
printf '%s\n\n---\n\n%s' "$ROLE_BODY" "$BIG_PROMPT" > "$EXPECT_FILE"
cat > talos.pipeline.json <<EOF
{"agents": {"runner": "custom", "runner_cmd": "cat > $GOT_FILE"}}
EOF
out="$(bash "$AGENT" developer - < "$BIG_PROMPT_FILE" 2>"$ERRFILE")"; rc=$?
assert_eq_ctx "0" "$rc" "full-stdin runner exits 0" "$(cat "$ERRFILE")"
expect_bytes="$(wc -c < "$EXPECT_FILE" | tr -d ' ')"
got_bytes="$(wc -c < "$GOT_FILE" | tr -d ' ')"
assert_eq "$expect_bytes" "$got_bytes" "runner_cmd receives the prompt byte-for-byte (wc -c)"
if diff -q "$EXPECT_FILE" "$GOT_FILE" >/dev/null 2>&1; then
  pass "runner_cmd receives the prompt byte-for-byte (diff)"
else
  fail "runner_cmd receives the prompt byte-for-byte (diff)" "expected vs got prompt differ"
fi

# A runner's own exit code must propagate exactly.
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "custom", "runner_cmd": "exit 3"}}
EOF
bash "$AGENT" developer - < "$BIG_PROMPT_FILE" >/dev/null 2>"$ERRFILE"; rc=$?
assert_eq_ctx "3" "$rc" "runner_cmd exit code propagates exactly (exit 3)" "$(cat "$ERRFILE")"

# The prompt temp file/dir must be cleaned up afterward, pass or fail.
# Use a private TMPDIR for this one invocation (#215 QA) instead of a glob
# over the shared ${TMPDIR:-/tmp} namespace: that glob races against any
# other test (e.g. tests/test-per-agent-env.sh) creating/removing its own
# talos-prompt.* dirs concurrently under the parallel test runner.
_PRIVATE_TMPDIR="$SANDBOX/tmp"
mkdir -p "$_PRIVATE_TMPDIR"
TMPDIR="$_PRIVATE_TMPDIR" bash "$AGENT" developer - < "$BIG_PROMPT_FILE" >/dev/null 2>&1
_prompt_tmp_after="$(find "$_PRIVATE_TMPDIR" -mindepth 1 -maxdepth 1 -name 'talos-prompt.*' 2>/dev/null | wc -l | tr -d ' ')"
assert_eq "0" "$_prompt_tmp_after" "prompt temp dir is removed after the runner exits"

cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "custom"}}
EOF
if bash "$AGENT" validator "x" >/dev/null 2>&1; then
  fail "custom runner without runner_cmd exits non-zero"
else
  pass "custom runner without runner_cmd exits non-zero"
fi

# ── mktemp -d failure fails closed, never falls back to a fixed path (#215) ──
# Regression for the PR #215 review finding: the old code did not check
# `mktemp -d`'s exit status, so a failure (e.g. an unwritable/nonexistent
# TMPDIR) left _PROMPT_DIR empty, _PROMPT_FILE became the literal path
# "/prompt", and the prompt (which may contain issue-thread text) was
# written there unconditionally on a root CI container -- with the EXIT
# trap's `rm -rf "$_PROMPT_DIR"` a no-op since _PROMPT_DIR was never set.
#
# A bare `TMPDIR=/nonexistent/dir` would also break pipeline-cfg-cache.sh's
# own `mktemp -d` (it shares TMPDIR), which silently falls back to
# cfg()-returns-default instead of erroring -- masking agents.runner=custom
# entirely and defeating this test before it reaches the code under test.
# Instead, shadow `mktemp` on PATH so only the prompt-dir call (matched by
# its "talos-prompt." template) fails; every other caller, including the
# config cache, still gets the real binary.
_REAL_MKTEMP="$(command -v mktemp)"
_FAKE_BIN="$SANDBOX/fakebin"
mkdir -p "$_FAKE_BIN"
cat > "$_FAKE_BIN/mktemp" <<EOF
#!/usr/bin/env bash
case "\$*" in
  *talos-prompt.*) exit 1 ;;
  *) exec "$_REAL_MKTEMP" "\$@" ;;
esac
EOF
chmod +x "$_FAKE_BIN/mktemp"

cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "custom", "runner_cmd": "cat > /dev/null"}}
EOF
if PATH="$_FAKE_BIN:$PATH" bash "$AGENT" developer "sensitive issue text" >/dev/null 2>"$ERRFILE"; then
  fail "custom runner exits non-zero when mktemp -d fails" "stderr: $(cat "$ERRFILE")"
else
  pass "custom runner exits non-zero when mktemp -d fails"
fi
assert_contains "$(cat "$ERRFILE")" "custom runner" \
  "mktemp -d failure error names the custom adapter"
assert_contains "$(cat "$ERRFILE")" "temp directory" \
  "mktemp -d failure error mentions the temp directory failure"
if [ -w / ]; then
  _prompt_leak="$(find "$SANDBOX" -mindepth 1 -name 'prompt' 2>/dev/null | head -1)"
  assert_eq "" "$_prompt_leak" \
    "mktemp -d failure never writes the prompt anywhere under \$SANDBOX"
else
  assert_file_absent "/prompt" \
    "mktemp -d failure never falls back to writing the prompt at the fixed /prompt path"
fi

# ── Error paths ───────────────────────────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "no-such-runner"}}
EOF
if bash "$AGENT" validator "x" >/dev/null 2>&1; then
  fail "unknown runner exits non-zero"
else
  pass "unknown runner exits non-zero"
fi
rm talos.pipeline.json

if bash "$AGENT" no-such-role "x" >/dev/null 2>&1; then
  fail "missing role definition exits non-zero"
else
  pass "missing role definition exits non-zero"
fi

out="$(bash "$AGENT" 2>&1)"; rc=$?
assert_eq "2" "$rc" "missing args exits 2"

# ── install.sh: pipeline-agent.sh ships with --global; --harness validation ──
assert_file_exists "$HOME/.talos/scripts/pipeline-agent.sh" \
  "pipeline-agent.sh installed by --global into ~/.talos/scripts/"

# --harness is an open list since #365: gemini is a known name, not an error.
# --no-agent-skills / --no-agents-md keep this call from cloning agent-skills or
# writing AGENTS.md into the sandbox repo.
if bash "$TALOS_ROOT/install.sh" "$SANDBOX" --harness gemini --no-agent-skills --no-agents-md >/dev/null 2>&1; then
  pass "--harness gemini exits 0"
else
  fail "--harness gemini exits 0"
fi

# ── TALOS_ROLE is exported to runner_cmd ──────────────────────────────────────
# Criterion (a): TALOS_ROLE is visible inside a custom runner_cmd for at least
# two different roles.  RED when the export is absent; GREEN after the fix.
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "custom", "runner_cmd": "printf '%s' \"$TALOS_ROLE\""}}
EOF

out="$(bash "$AGENT" developer "some task" 2>"$ERRFILE")"; rc=$?
assert_eq "developer" "$out" "TALOS_ROLE=developer visible in runner_cmd"
assert_eq_ctx "0" "$rc" "TALOS_ROLE test exits 0 (developer)" "$(cat "$ERRFILE")"

out="$(bash "$AGENT" reviewer "some task" 2>"$ERRFILE")"; rc=$?
assert_eq "reviewer" "$out" "TALOS_ROLE=reviewer visible in runner_cmd"
assert_eq_ctx "0" "$rc" "TALOS_ROLE test exits 0 (reviewer)" "$(cat "$ERRFILE")"

rm talos.pipeline.json

# ── Model resolution: all three levels ────────────────────────────────────────
# Criteria (b), (c), (d), (e), (f): test pipeline-config.sh directly because
# the resolution is in the config reader, not pipeline-agent.sh.

CONFIG_SH="$HOME/.talos/scripts/pipeline-config.sh"

# (b) Role-specific model wins over global
cat > talos.pipeline.json <<'EOF'
{"agents": {"model": "haiku-global", "roles": {"developer": {"model": "opus-role"}}}}
EOF

out="$(bash "$CONFIG_SH" agents.roles.developer.model 2>/dev/null)"; rc=$?
assert_eq "opus-role" "$out" "role-specific model wins over global"
assert_eq "0" "$rc" "role-specific model lookup exits 0"

# (c) Global model applies when role has no override
out="$(bash "$CONFIG_SH" agents.roles.reviewer.model 2>/dev/null)"; rc=$?
assert_eq "" "$out" "absent role entry returns empty (falls through to global)"
assert_eq "0" "$rc" "absent role entry exits 0"

out="$(bash "$CONFIG_SH" agents.model 2>/dev/null)"; rc=$?
assert_eq "haiku-global" "$out" "global model returned when role absent"
assert_eq "0" "$rc" "global model lookup exits 0"

rm talos.pipeline.json

# (d) No model at either level → empty (assert absence, not a default value)
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "claude"}}
EOF

out="$(bash "$CONFIG_SH" agents.roles.developer.model 2>/dev/null)"; rc=$?
assert_eq "" "$out" "no model at role level returns empty"
assert_eq "0" "$rc" "absent role model exits 0"

out="$(bash "$CONFIG_SH" agents.model 2>/dev/null)"; rc=$?
assert_eq "" "$out" "no model at global level returns empty"
assert_eq "0" "$rc" "absent global model exits 0"

# (e) Backwards compatibility: no roles: key → same empty results
# (already covered by the config above, which has no roles: key)

# (f) Exit-zero proof: valid config with both agents.model and role override exits 0
cat > talos.pipeline.json <<'EOF'
{"agents": {"runner": "claude", "model": "haiku-global", "roles": {"reviewer": {"model": "opus-rev"}}}}
EOF

out="$(bash "$CONFIG_SH" agents.roles.reviewer.model 2>/dev/null)"; rc=$?
assert_eq "opus-rev" "$out" "role override resolved correctly in full config"
assert_eq "0" "$rc" "full config resolution exits 0 (exit-zero proof)"

# Unknown/misspelled role falls back rather than erroring
out="$(bash "$CONFIG_SH" agents.roles.no_such_role.model 2>/dev/null)"; rc=$?
assert_eq "" "$out" "unknown role name returns empty (no error)"
assert_eq "0" "$rc" "unknown role name exits 0"

rm talos.pipeline.json

# ── --check-effort (#445): native-path effort notice, from config vs frontmatter
CE_DIR="$PWD/.claude/agents"
mkdir -p "$CE_DIR"
printf -- '---\nname: effortfix\neffort: low\n---\nbody\n' > "$CE_DIR/effortfix.md"
printf -- '---\nname: noeffort\n---\nbody\n' > "$CE_DIR/noeffort.md"

echo '{"agents": {"effort": "high"}}' > talos.pipeline.json
out="$(bash "$AGENT" --check-effort effortfix 2>"$ERRFILE")"; rc=$?
assert_eq "0" "$rc" "--check-effort exits 0 on a mismatch"
assert_contains "$out" "role 'effortfix'" "--check-effort notice names the role"
assert_contains "$out" "effort=high" "--check-effort notice names the config value"
assert_contains "$out" "effort=low" "--check-effort notice names the frontmatter value"
assert_eq "1" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "--check-effort prints exactly one line"

out="$(bash "$AGENT" --check-effort noeffort 2>"$ERRFILE")"
assert_contains "$out" "no effort:" "--check-effort notice says the frontmatter has no effort: when absent"

echo '{"agents": {"effort": "high", "roles": {"effortfix": {"effort": "low"}}}}' > talos.pipeline.json
out="$(bash "$AGENT" --check-effort effortfix 2>"$ERRFILE")"
assert_eq "" "$out" "--check-effort prints nothing when the role override matches the frontmatter"

echo '{"agents": {"roles": {"effortfix": {"effort": "high"}}}}' > talos.pipeline.json
out="$(bash "$AGENT" --check-effort effortfix 2>"$ERRFILE")"
assert_contains "$out" "effort=high" "--check-effort resolves the role-level effort"

echo '{"agents": {"model": "haiku"}}' > talos.pipeline.json
out="$(bash "$AGENT" --check-effort effortfix 2>"$ERRFILE")"
assert_eq "" "$out" "--check-effort prints nothing when no effort is configured"

echo '{"agents": {"effort": "high", "roles": {"effortfix": {"runner": "codex"}}}}' > talos.pipeline.json
out="$(bash "$AGENT" --check-effort effortfix 2>"$ERRFILE")"
assert_eq "" "$out" "--check-effort prints nothing for an adapter-path role (TALOS_EFFORT applies there)"

# Frontmatter hardening: only low|medium|high|max is ever echoed.
echo '{"agents": {"effort": "high"}}' > talos.pipeline.json
printf -- '---\nname: escfix\neffort: lo\033[31mw\n---\nbody\n' > "$CE_DIR/escfix.md"
out="$(bash "$AGENT" --check-effort escfix 2>"$ERRFILE")"
assert_contains "$out" "effort=<invalid>" "--check-effort prints <invalid> for an ESC byte in the value"
case "$out" in *$'\033'*) fail "--check-effort output carries no ESC byte" "ESC found" ;; *) pass "--check-effort output carries no ESC byte" ;; esac

long="$(head -c 5000 /dev/zero | tr '\0' 'a')"
printf -- '---\nname: longfix\neffort: %s\n---\nbody\n' "$long" > "$CE_DIR/longfix.md"
out="$(bash "$AGENT" --check-effort longfix 2>"$ERRFILE")"
assert_contains "$out" "effort=<invalid>" "--check-effort prints <invalid> for a 5000-char value"
assert_eq "1" "$(printf '%s' "$out" | wc -c | awk '{ print ($1 < 400) }')" "--check-effort output stays short for a 5000-char value"

printf -- '---\r\nname: crlf\r\neffort: "high"\r\n---\r\nbody\r\n' > "$CE_DIR/crlf.md"
out="$(bash "$AGENT" --check-effort crlf 2>"$ERRFILE")"
assert_eq "" "$out" "--check-effort parses a quoted CRLF value that matches config"
printf -- "---\nname: sq\neffort: 'high'\n---\nbody\n" > "$CE_DIR/sq.md"
out="$(bash "$AGENT" --check-effort sq 2>"$ERRFILE")"
assert_eq "" "$out" "--check-effort parses a single-quoted value"

printf -- '---\nname: cmt\neffort: high   # tuned for review\n---\nbody\n' > "$CE_DIR/cmt.md"
out="$(bash "$AGENT" --check-effort cmt 2>"$ERRFILE")"
assert_eq "" "$out" "--check-effort strips an inline YAML comment before comparing"

out="$(bash "$AGENT" --check-effort nosuchrole 2>"$ERRFILE")"
assert_contains "$out" "role file not found" "--check-effort says so when the role file does not exist"
assert_not_contains "$out" "no effort:" "--check-effort does not call a missing role file 'no effort:'"

rm -f "$CE_DIR/escfix.md" "$CE_DIR/longfix.md" "$CE_DIR/crlf.md" "$CE_DIR/sq.md" "$CE_DIR/cmt.md"

bash "$AGENT" --check-effort 'bad/role' >/dev/null 2>"$ERRFILE"; rc=$?
assert_eq "2" "$rc" "--check-effort rejects an invalid role name with exit 2"
bash "$AGENT" --check-effort >/dev/null 2>"$ERRFILE"; rc=$?
assert_eq "2" "$rc" "--check-effort with no role exits 2"

rm -f "$CE_DIR/effortfix.md" "$CE_DIR/noeffort.md" talos.pipeline.json

# ── AC3 (#754) a stage that leaves every config file byte-identical keeps the runner's rc ──
printf '{"roles": {"pm": true}}\n' > "$HOME/.talos/talos.pipeline.json"
printf '{"agents": {"runner": "claude"}}\n' > talos.pipeline.json
bash "$AGENT" validator "Issue #7." >/dev/null 2>"$ERRFILE"; rc=$?
assert_eq "0" "$rc" "AC3 config files untouched: a clean runner keeps exit 0"
STUB_CLAUDE_EXIT=3 bash "$AGENT" validator "Issue #7." >/dev/null 2>"$ERRFILE"; rc=$?
assert_eq "3" "$rc" "AC3 config files untouched: the runner's own exit code passes through"
assert_not_contains "$(cat "$ERRFILE")" "config-mutated" "AC3 config files untouched: no config-mutated line"
rm -f "$HOME/.talos/talos.pipeline.json" talos.pipeline.json

finish
