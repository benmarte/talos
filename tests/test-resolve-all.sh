#!/usr/bin/env bash
# Tests for `pipeline-agent.sh --resolve-all` (#336): one line per role showing
# the model, the re-stamp model and which config layer decided it, plus a
# warning for a role file that still carries a frontmatter `model:` line. Also
# pins that `--resolve <role>` output did not change.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

AGENT_SH="$TALOS_ROOT/scripts/pipeline-agent.sh"
USER_DIR="$HOME/.talos"
ERR="$SANDBOX/stderr"
TAB="$(printf '\t')"
ROLES="validator pm developer qa reviewer security adversarial docs planner threat designer"

reset_cfg() {
  rm -rf "$USER_DIR" "${SANDBOX:?}"/talos.pipeline.* "${SANDBOX:?}/.claude" "${HOME:?}/.claude"
  unset PIPELINE_CONFIG TALOS_HOME CLAUDE_CONFIG_DIR
  mkdir -p "$USER_DIR"
}
user_json() { printf '%s' "$1" > "$USER_DIR/talos.pipeline.json"; }
proj_json() { printf '%s' "$1" > "$SANDBOX/talos.pipeline.json"; }
all() { bash "$AGENT_SH" --resolve-all 2>"$ERR"; }
line_for() { printf '%s\n' "$1" | grep "^role=$2 " ; }

# ── AC9: one line per role, all eleven, in a stable order ──────────────────────
reset_cfg
user_json '{"agents": {"model": "sonnet", "roles": {"security": {"model": "opus"}}}}'
proj_json '{"agents": {"roles": {"qa": {"model": "haiku", "restamp_model": "sonnet"}}}}'
out="$(all)"; rc=$?
assert_eq "0" "$rc" "AC9: --resolve-all exits 0"
assert_eq "11" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "AC9: exactly one line per role (eleven)"
got_roles="$(printf '%s\n' "$out" | sed 's/^role=\([a-z]*\) .*/\1/' | tr '\n' ' ' | sed 's/ $//')"
assert_eq "$ROLES" "$got_roles" "AC9: all eleven roles listed in pipeline order"
assert_eq "role=qa model=haiku restamp_model=sonnet origin=project" "$(line_for "$out" qa)" "AC9: project role model + role re-stamp -> origin project"
assert_eq "role=security model=opus restamp_model=sonnet origin=global" "$(line_for "$out" security)" "AC9: user-level role model -> origin global"
assert_eq "role=docs model=sonnet restamp_model=sonnet origin=global" "$(line_for "$out" docs)" "AC9: role with no key falls to user-level agents.model -> origin global"

# project agents.model decides -> project
reset_cfg
user_json '{"agents": {"model": "sonnet"}}'
proj_json '{"agents": {"model": "haiku"}}'
assert_eq "role=pm model=haiku restamp_model=haiku origin=project" "$(line_for "$(all)" pm)" "AC9: project agents.model overrides the user-level one -> origin project"

# nothing configured anywhere -> session default
reset_cfg
rm -rf "$USER_DIR"
out="$(all)"
assert_eq "11" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "AC9: eleven lines with no config at all"
assert_eq "role=developer model= restamp_model= origin=session default" "$(line_for "$out" developer)" "AC9: no model anywhere -> origin session default"

# re-stamp chain across layers: role -> global re-stamp -> agents.model
reset_cfg
user_json '{"agents": {"model": "sonnet", "restamp_model": "haiku"}}'
proj_json '{"agents": {"roles": {"docs": {"restamp_model": "opus"}}}}'
out="$(all)"
assert_eq "role=docs model=sonnet restamp_model=opus origin=global" "$(line_for "$out" docs)" "AC9: role re-stamp from the project layer"
assert_eq "role=qa model=sonnet restamp_model=haiku origin=global" "$(line_for "$out" qa)" "AC9: global re-stamp from the user-level layer"

# ── AC9: leftover frontmatter model: line is warned about ────────────────────
reset_cfg
user_json '{"agents": {"model": "sonnet"}}'
all >/dev/null
assert_eq "0" "$(wc -c < "$ERR" | tr -d ' ')" "AC9: no warning when no role file carries model:"
mkdir -p "$SANDBOX/.claude/agents" "$HOME/.claude/agents"
printf -- '---\nname: qa\nmodel: opus\ntools: Read\n---\nbody\n' > "$SANDBOX/.claude/agents/qa.md"
printf -- '---\nname: docs\nmodel: haiku\n---\nbody\n' > "$HOME/.claude/agents/docs.md"
printf -- '---\nname: pm\ntools: Read\n---\nA body line:\nmodel: opus\n' > "$SANDBOX/.claude/agents/pm.md"
all >/dev/null
err="$(cat "$ERR")"
assert_contains "$err" "/.claude/agents/qa.md still sets model:" "AC9: warns about a repo role file with model:"
assert_contains "$err" "$HOME/.claude/agents/docs.md" "AC9: warns about a ~/.claude role file with model:"
assert_not_contains "$err" "pm.md" "AC9: a model: line in the body (not frontmatter) is not flagged"
assert_eq "2" "$(printf '%s\n' "$err" | grep -c 'model:')" "AC9: one warning per offending file"
assert_eq "0" "$(printf '%s\n' "$(all)" | grep -c 'warn')" "AC9: warnings go to stderr, not stdout"
CLAUDE_CONFIG_DIR="$SANDBOX/cc" bash "$AGENT_SH" --resolve-all >/dev/null 2>"$ERR"
assert_not_contains "$(cat "$ERR")" "$HOME/.claude/agents/docs.md" "AC9: \$CLAUDE_CONFIG_DIR replaces ~/.claude when set"

# ── Control characters in a (user-level) value cannot forge a row ────────────
reset_cfg
user_json '{"agents": {"model": "sonnet", "roles": {"qa": {"model": "evil\nrole=docs model=forged origin=project\u001b[31m"}}}}'
out="$(all)"
assert_eq "11" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "a newline in a model value cannot add a row to the table"
assert_eq "1" "$(printf '%s\n' "$out" | grep -c '^role=docs ')" "a forged role=docs row is not printed"
assert_eq "role=docs model=sonnet restamp_model=sonnet origin=global" "$(line_for "$out" docs)" "the real docs row is unaffected by the forged value"
if printf '%s' "$out" | LC_ALL=C grep -q "$(printf '\033')"; then
  fail "no ESC byte reaches the --resolve-all table"
else
  pass "no ESC byte reaches the --resolve-all table"
fi
assert_contains "$(line_for "$out" qa)" "model=evilrole=docs%20model=forged%20origin=project[31m" "control characters are stripped, the rest of the value is kept (spaces percent-encoded)"

# ── A space or % in a value is percent-encoded: it cannot forge a column (#457) ──
reset_cfg
user_json '{"agents": {"model": "sonnet", "roles": {"qa": {"model": "x runner_origin=project 100%", "restamp_model": "r origin=global", "runner": "codex fb runner_origin=project"}}}}'
row="$(line_for "$(all)" qa)"
assert_contains "$row" "model=x%20runner_origin=project%20100%25 " "a model value with spaces and % is one encoded token"
assert_contains "$row" "restamp_model=r%20origin=global " "a restamp_model value with spaces is one encoded token"
assert_contains "$row" "runner=codex%20fb%20runner_origin=project runner_origin=global" "a runner value with spaces is one encoded token, and the real origin column follows"
assert_eq "1" "$(printf '%s\n' "$row" | tr ' ' '\n' | grep -c '^runner_origin=')" "exactly one runner_origin= column per row, whatever the values hold"
assert_eq "1" "$(printf '%s\n' "$row" | tr ' ' '\n' | grep -c '^origin=')" "exactly one origin= column per row, whatever the values hold"

# ── C1 controls (U+0080-U+009F, UTF-8 c2 80..c2 9f) are stripped too (#340) ──
reset_cfg
user_json '{"agents": {"model": "sonnet", "roles": {"qa": {"model": "a\u009b[31mb\u0085c\u009fd café"}}}}'
out="$(all)"
if printf '%s' "$out" | LC_ALL=C grep -q "$(printf '\302\233')"; then
  fail "no C1 CSI (c2 9b) reaches the --resolve-all table"
else
  pass "no C1 CSI (c2 9b) reaches the --resolve-all table"
fi
assert_eq "0" "$(printf '%s' "$out" | LC_ALL=C grep -c "$(printf '\302[\200-\237]')")" "no C1 control byte pair survives anywhere in the table"
assert_contains "$(line_for "$out" qa)" "model=a[31mbcd%20café " "C1 controls are stripped, legitimate non-ASCII text is kept"

# ── runner / runner_cmd origin (#340) ────────────────────────────────────────
# Roles with neither set keep the exact existing line (no new columns).
reset_cfg
user_json '{"agents": {"model": "sonnet"}}'
assert_eq "role=qa model=sonnet restamp_model=sonnet origin=global" "$(line_for "$(all)" qa)" "no runner configured: the line has no runner columns"
# A user-level runner/runner_cmd applies to every role and is reported as global.
reset_cfg
user_json '{"agents": {"model": "sonnet", "runner": "custom", "runner_cmd": "my-wrapper"}}'
out="$(all)"
assert_eq "role=qa model=sonnet restamp_model=sonnet origin=global runner=custom runner_origin=global runner_cmd_origin=global${TAB}runner_cmd=my-wrapper" "$(line_for "$out" qa)" "user-level runner + runner_cmd are reported with origin global"
# A project role-level runner overrides it and is reported as project.
reset_cfg
user_json '{"agents": {"runner": "codex"}}'
proj_json '{"agents": {"roles": {"qa": {"runner": "gemini"}}}}'
out="$(all)"
assert_eq "role=qa model= restamp_model= origin=session default runner=gemini runner_origin=project" "$(line_for "$out" qa)" "project role runner wins and is reported as project"
assert_eq "role=docs model= restamp_model= origin=session default runner=codex runner_origin=global" "$(line_for "$out" docs)" "only runner set: no runner_cmd columns"
# Only runner_cmd set.
reset_cfg
proj_json '{"agents": {"runner_cmd": "x"}}'
assert_eq "role=pm model= restamp_model= origin=session default runner_cmd_origin=project${TAB}runner_cmd=x" "$(line_for "$(all)" pm)" "only runner_cmd set: no runner columns"
# A forged value cannot add a row or an escape through the runner columns.
reset_cfg
user_json '{"agents": {"runner_cmd": "a\nrole=docs forged\u001b\u009b[0m"}}'
out="$(all)"
assert_eq "11" "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" "a newline in runner_cmd cannot add a row"
assert_contains "$(line_for "$out" qa)" "runner_cmd_origin=global${TAB}runner_cmd=arole=docs forged[0m" "runner_cmd is sanitised like the model"

# -- runner_cmd rows parse unambiguously (#342) ------------------------------
# A runner_cmd with spaces, or one that carries the text "runner_cmd_origin=",
# must not be mistaken for the origin column: the value is the last field, after
# a TAB (control characters, TAB included, are stripped from every value), so
# `cut -f2-` returns it whole and the origin is a plain column before the TAB.
reset_cfg
user_json '{"agents": {"runner": "custom", "runner_cmd": "my wrapper --flag runner_cmd_origin=project  x"}}'
proj_json '{"agents": {"roles": {"pm": {"runner_cmd": "pm cmd"}}}}'
out="$(all)"
row="$(line_for "$out" qa)"
assert_eq "my wrapper --flag runner_cmd_origin=project  x" "$(printf '%s\n' "$row" | cut -f2- | sed 's/^runner_cmd=//')" "#342: a runner_cmd with spaces and an embedded runner_cmd_origin= is the whole TAB-delimited last field"
assert_eq "2" "$(printf '%s\n' "$row" | awk -F'\t' '{print NF}')" "#342: exactly one TAB per row, whatever the value holds"
assert_eq "runner_cmd_origin=global" "$(printf '%s\n' "$row" | cut -f1 | tr ' ' '\n' | grep '^runner_cmd_origin=')" "#342: the origin column is unambiguous (before the TAB)"
assert_eq "runner_cmd_origin=project" "$(line_for "$out" pm | cut -f1 | tr ' ' '\n' | grep '^runner_cmd_origin=')" "#342: a role-level runner_cmd reports its own origin"
assert_eq "pm cmd" "$(line_for "$out" pm | cut -f2- | sed 's/^runner_cmd=//')" "#342: role-level value with spaces"
# Roles with no runner_cmd keep the exact line and no TAB.
reset_cfg
user_json '{"agents": {"model": "sonnet", "runner": "codex"}}'
row="$(line_for "$(all)" qa)"
assert_eq "role=qa model=sonnet restamp_model=sonnet origin=global runner=codex runner_origin=global" "$row" "#342: a role with no runner_cmd keeps its columns and order"
assert_eq "0" "$(printf '%s\n' "$row" | grep -c "$TAB")" "#342: no TAB when runner_cmd is unset"

# ── AC10: --resolve <role> output unchanged, byte for byte ───────────────────
reset_cfg
proj_json '{"agents": {"model": "opus", "effort": "high", "runner": "custom", "runner_cmd": "cat", "roles": {"qa": {"model": "haiku", "runner": "codex"}}}}'
assert_eq "runner=custom runner_cmd=cat model=opus effort=high" "$(bash "$AGENT_SH" --resolve developer 2>/dev/null)" "AC10: --resolve output format unchanged (global values)"
assert_eq "runner=codex runner_cmd=cat model=haiku effort=high" "$(bash "$AGENT_SH" --resolve qa 2>/dev/null)" "AC10: --resolve output format unchanged (role override)"
reset_cfg
rm -rf "$USER_DIR"
assert_eq "runner=claude runner_cmd= model= effort=" "$(bash "$AGENT_SH" --resolve qa 2>/dev/null)" "AC10: --resolve output unchanged with no config"
bash "$AGENT_SH" --resolve 2>/dev/null; assert_eq "2" "$?" "AC10: --resolve with no role still exits 2"

finish
