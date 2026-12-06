#!/usr/bin/env bash
# Tests for #1227: the committed talos.pipeline.json names no runner, so every
# stage of a Talos-on-Talos run follows the contributor's own configuration.
#
# AC1  the committed repo file sets no agents.runner / agents.runner_cmd /
#      agents.model, no non-empty agents.profile, and no
#      agents.roles.<role>.runner / .runner_cmd / .model for any role.
# AC2  with the repo file as the project layer and no user-level file,
#      pipeline-agent.sh --resolve adversarial answers the built-in default:
#      runner=claude with an empty runner_cmd.
# AC3  a user-level file whose selected profile sets roles.adversarial to a
#      custom runner still routes the adversarial stage over this repo's
#      committed config (the user layer's profile-roles replacement is
#      unchanged by removing the repo pin; green on base by design, it pins
#      the routing the owner keeps in their own user file).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

REPO_CFG="$TALOS_ROOT/talos.pipeline.json"
AGENT_SH="$TALOS_ROOT/scripts/pipeline-agent.sh"
ERR="$SANDBOX/stderr"

# ── AC1: the committed repo file names no runner ─────────────────────────────
_set_keys="$(python3 -I - "$REPO_CFG" <<'PY'
import json, sys
with open(sys.argv[1]) as f:
    cfg = json.load(f)
agents = cfg.get("agents")
agents = agents if isinstance(agents, dict) else {}
bad = [k for k in ("runner", "runner_cmd", "model") if k in agents]
if agents.get("profile"):
    bad.append("profile")
roles = agents.get("roles")
roles = roles if isinstance(roles, dict) else {}
for role in sorted(roles):
    body = roles[role]
    if not isinstance(body, dict):
        continue
    bad += ["agents.roles.%s.%s" % (role, k)
            for k in ("runner", "runner_cmd", "model") if k in body]
print(",".join(bad))
PY
)" || _set_keys="unreadable talos.pipeline.json"
assert_eq "" "$_set_keys" \
  "AC1 the committed talos.pipeline.json sets no agents.runner/.runner_cmd/.model, no non-empty agents.profile and no per-role runner keys"

# The --resolve line is `runner=X runner_cmd=Y model=Z effort=W [fallback=...]`;
# runner_cmd may hold spaces, so it runs up to the " model=" boundary.
_runner_of() { printf '%s' "$1" | sed -n 's/^runner=\([^ ]*\) runner_cmd=.* model=.*/\1/p'; }
_rcmd_of() { printf '%s' "$1" | sed -n 's/^runner=[^ ]* runner_cmd=\(.*\) model=.*/\1/p'; }

# ── AC2: no user-level file: the built-in default answers ────────────────────
# make_sandbox unset TALOS_HOME and points HOME at an empty dir: no user file.
export PIPELINE_CONFIG="$REPO_CFG"
_line="$(bash "$AGENT_SH" --resolve adversarial 2>"$ERR")"
assert_eq "claude" "$(_runner_of "$_line")" \
  "AC2 with no user-level file, adversarial resolves to the built-in default runner=claude"
assert_eq "" "$(_rcmd_of "$_line")" \
  "AC2 the built-in default resolve carries an empty runner_cmd"

# ── AC3: a user-level profile still routes the stage ─────────────────────────
mkdir -p "$HOME/.talos"
cat > "$HOME/.talos/talos.pipeline.json" <<'JSON'
{"agents":{"profile":"mine","profiles":{"mine":{"roles":{"adversarial":{"runner":"custom","runner_cmd":"sh mine.sh"}}}}}}
JSON
_line="$(bash "$AGENT_SH" --resolve adversarial 2>"$ERR")"
assert_eq "custom" "$(_runner_of "$_line")" \
  "AC3 a user-level profile's roles.adversarial still routes the stage to the custom runner"
assert_eq "sh mine.sh" "$(_rcmd_of "$_line")" \
  "AC3 the profile's runner_cmd is the one the adversarial stage resolves"

finish
