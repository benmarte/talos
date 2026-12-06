#!/bin/sh
# adversarial-opus.sh -- Talos custom runner for the adversarial stage.
#
# Under the Claude Code LOCAL profile (ANTHROPIC_BASE_URL on loopback, e.g. the
# sushi proxy, and/or CLAUDE_CONFIG_DIR=~/.claude-local) it runs the stage on
# REAL opus: the local proxy answers ANY model name with the loaded local
# model, and the local profile remaps every alias (ANTHROPIC_DEFAULT_{OPUS,
# SONNET,HAIKU}_MODEL, ANTHROPIC_MODEL, ANTHROPIC_AUTH_TOKEN=local), so a plain
# --model opus through it is silently the local model. This wrapper clears that
# env and runs claude against api.anthropic.com with the main profile's login.
#
# Under any OTHER profile it is a passthrough: no env scrub, the model is the
# role's configured model ($TALOS_MODEL, e.g. fable from the user config), so
# the stage behaves like the built-in claude runner.
#
# An opt-in example, NOT wired by this repo's talos.pipeline.json (#1227): the
# committed repo config names no runner, so you enable this yourself from your
# user file — the `projects.<slug>` section for this repo, or a profile's
# `roles` (a profile's roles replace the base roles whole, so under a profile
# put it in agents.profiles.<name>.roles.adversarial) — with
# runner=custom, runner_cmd="sh tools/adversarial-opus.sh".
#
# Custom runner contract (docs/reference.md): prompt on stdin, final message on
# stdout (first line `CLEAR: ...` / `FINDINGS: <n>` for this role), exit 0 ok,
# 75 provider error, 124 timeout (the caller's _tmo), other non-zero task
# failure. $TALOS_MODEL names the configured model; $TALOS_USAGE_FILE takes the
# optional usage sidecar.
#
# Flags mirror pipeline-agent.sh's claude branch for this role: -p
# --setting-sources project --output-format json, and the same --allowedTools
# (Read/Glob/Grep, bash of the Talos scripts under the invoked/physical/~ forms
# plus ./scripts, read-only git, agents.claude_allowed_tools). The claude
# branch also denies Edit/Write on config files; this allowlist has no
# Edit/Write at all, so headless claude refuses them anyway. Not mirrored:
# agents.runner_args (none configured) and agents.claude_api_credits (the
# local-profile branch draws on the plan login).
#
# TALOS_OPUS_DRY_RUN=1 prints the resolved mode/model/config-dir and exits 0
# without calling claude (smoke test hook).

set -u

# A cmux PermissionRequest hook would stall a headless stage (#750).
[ -n "${CMUX_CLAUDE_HOOKS_DISABLED+x}" ] || { CMUX_CLAUDE_HOOKS_DISABLED=1; export CMUX_CLAUDE_HOOKS_DISABLED; }

LOCAL_PROFILE=0
case "${ANTHROPIC_BASE_URL:-}" in
  http://127.0.0.1* | http://localhost* | http://[::1]*) LOCAL_PROFILE=1 ;;
esac
case "${CLAUDE_CONFIG_DIR:-}" in
  */.claude-local | .claude-local) LOCAL_PROFILE=1 ;;
esac

if [ "$LOCAL_PROFILE" -eq 1 ]; then
  unset ANTHROPIC_BASE_URL ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_MODEL \
        ANTHROPIC_SMALL_FAST_MODEL ANTHROPIC_DEFAULT_OPUS_MODEL \
        ANTHROPIC_DEFAULT_SONNET_MODEL ANTHROPIC_DEFAULT_HAIKU_MODEL \
        CLAUDE_CODE_SUBAGENT_MODEL
  # The local profile dir has no credentials; the main profile has the login.
  CLAUDE_CONFIG_DIR="${TALOS_OPUS_CONFIG_DIR:-$HOME/.claude}"; export CLAUDE_CONFIG_DIR
  MODEL="${TALOS_OPUS_MODEL:-opus}"
else
  MODEL="${TALOS_MODEL:-}"
fi
case "$MODEL" in "" | *[!A-Za-z0-9._:-]*) MODEL="" ;; esac

if [ -n "${TALOS_OPUS_DRY_RUN:-}" ]; then
  echo "mode=$([ "$LOCAL_PROFILE" -eq 1 ] && echo local-profile-opus || echo passthrough) model=${MODEL:-<session default>} config_dir=${CLAUDE_CONFIG_DIR:-<default>}"
  exit 0
fi

PROMPT="$(cat)"
[ -n "$PROMPT" ] || { echo "adversarial-opus: empty prompt on stdin" >&2; exit 1; }

# The Talos scripts dir, from the prompt's `Talos scripts:` line, else ./scripts.
SD="$(printf '%s\n' "$PROMPT" | sed -n 's/^Talos scripts:  *//p' | head -n 1)"
[ -n "$SD" ] || SD="$PWD/scripts"
SP="$(cd "$SD" 2>/dev/null && pwd -P)" || SP="$SD"

# Build the claude argv (positional params).
set -- -p --setting-sources project --output-format json
[ -n "$MODEL" ] && set -- "$@" --model "$MODEL"
set -- "$@" --allowedTools Read Glob Grep
for _f in "$SD"/pipeline-*.sh "$SD"/talos.sh; do
  [ -f "$_f" ] || continue
  _n="${_f##*/}"
  case "$_n" in *[!A-Za-z0-9._-]*) continue ;; esac
  set -- "$@" "Bash(bash scripts/$_n:*)" "Bash(bash ./scripts/$_n:*)" "Bash(bash $SD/$_n:*)"
  [ "$SP" = "$SD" ] || set -- "$@" "Bash(bash $SP/$_n:*)"
  case "$HOME" in
    "") ;;
    /*) case "$SD" in "$HOME"/*) set -- "$@" "Bash(bash ~${SD#"$HOME"}/$_n:*)" ;; esac
        case "$SP" in "$HOME"/*) set -- "$@" "Bash(bash ~${SP#"$HOME"}/$_n:*)" ;; esac ;;
  esac
done
set -- "$@" \
  "Bash(git status:*)" "Bash(git diff:*)" "Bash(git log:*)" "Bash(git show:*)" \
  "Bash(git rev-parse:*)" "Bash(git ls-files:*)" "Bash(git branch)" \
  "Bash(git branch --show-current)" "Bash(git branch --list:*)"
# The scripts dir must be readable when it is outside the worktree (installed
# runs); it is inside for the lanes, where the claude branch adds nothing.
case "$PWD/" in "$SD"/*) : ;; *) case "$SD/" in "$PWD"/*) : ;; *) set -- "$@" --add-dir "$SD" ;; esac ;; esac
# The merged agents.claude_allowed_tools, as the claude branch appends it.
_tools="$(bash "$SD/pipeline-config.sh" agents.claude_allowed_tools 2>/dev/null)" || _tools=""
if [ -n "$_tools" ]; then
  while IFS= read -r _t; do
    [ -n "$_t" ] || continue
    case "$_t" in *[,\(\)]*) continue ;; esac
    set -- "$@" "$_t"
  done <<EOF
$_tools
EOF
fi

# Run it. stderr goes to a file for provider classification.
TMPD="$(mktemp -d "${TMPDIR:-/tmp}/talos-opus.XXXXXX" 2>/dev/null)" || TMPD=""
[ -n "$TMPD" ] || { echo "adversarial-opus: mktemp -d failed" >&2; exit 1; }
trap 'rm -rf "$TMPD"' EXIT INT TERM
ERR="$TMPD/err"
claude "$@" -- "$PROMPT" >"$TMPD/out" 2>"$ERR"
RC=$?

# claude --output-format json -> final message on stdout + usage sidecar.
# A provider error exits 75 so the orchestrator can treat it as one.
python3 -I - "$TMPD/out" "$TMPD/err" "${TALOS_USAGE_FILE:-}" "$RC" <<'PY'
import json, re, sys
raw = open(sys.argv[1], errors="replace").read()
err = open(sys.argv[2], errors="replace").read()
usage_file, rc = sys.argv[3], int(sys.argv[4])
PROVIDER = re.compile(
    r"API Error: (401|429|5\d\d)|overloaded[_ ]error|Credit balance is too low"
    r"|usage limit reached|hit your .{0,40}limit|Unable to connect|ECONNRESET|timed? ?out",
    re.I)
def emit(text):
    sys.stdout.write(text if text.endswith("\n") or not text else text + "\n")
try:
    o = json.loads(raw)
except Exception:
    o = None
if o is None or not isinstance(o, dict):
    emit(raw.strip() or err.strip())
    sys.exit(rc if rc else (75 if PROVIDER.search(raw + err) else 1))
text = o.get("result")
text = text if isinstance(text, str) else ""
if o.get("is_error") or o.get("subtype") not in (None, "success"):
    emit(text or raw)
    sys.exit(75 if PROVIDER.search(text + raw + err) else (rc or 1))
if rc:                      # verdict text arrived but the CLI exited non-zero
    emit(text or raw)
    sys.exit(rc)
if usage_file:
    u = o.get("usage") or {}
    n = lambda k: u.get(k) if isinstance(u.get(k), int) else 0
    models = list((o.get("modelUsage") or {}).keys())
    side = {"tokens": n("input_tokens") + n("output_tokens") + n("cache_creation_input_tokens"),
            "model": (models[0][:100] if models else None)}
    if not side["tokens"]:
        side["tokens"] = None
    try:
        with open(usage_file, "w") as f:
            json.dump(side, f)
    except Exception:
        pass
emit(text)
PY
PYRC=$?
[ "$PYRC" -eq 0 ] || cat "$ERR" >&2
exit "$PYRC"
