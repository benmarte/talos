#!/usr/bin/env bash
# pipeline-config.sh — read a dot-path key from the project pipeline config.
#
# Usage:   pipeline-config.sh KEY [default]
#          pipeline-config.sh --has KEY     exit 0 when KEY is set in a config
#                                           file, 1 when it is not, 3 when it
#                                           is not found and a config file
#                                           could not be parsed (also 3 when
#                                           the config set is dirty, #526)
#          pipeline-config.sh --project-layer
#          pipeline-config.sh --guard-digest USER_FILE
#                                           the config guard's two reads (#1317):
#                                           `ok:<d>` trusted with a slug,
#                                           `untrusted:<d>` refused by the trust
#                                           check, `noslug:<d>` no slug; a
#                                           failed read exits non-zero (#1348)
#          pipeline-config.sh --vcs-policy  typed adapter selections for pipeline-vcs.sh
#          pipeline-config.sh --stage-policy
#                                           typed flow and role switches for
#                                           pipeline-next.py, in one snapshot
#          pipeline-config.sh --show [--origin-only] [--profiles] [KEY-PREFIX]
#                                           every key with its value and the
#                                           layer that decided it (see below)
# Example: pipeline-config.sh board.project_number 1
#          pipeline-config.sh notifications.slack_channel ""
#          pipeline-config.sh merge.method squash
#
# Config files (#526, JSON only): exactly two, both canonical-named:
#   PROJECT  lookup order (#1110): $PIPELINE_CONFIG (an explicit pointer to a
#            .json file; a pointer at a .yml/.yaml file is refused like any
#            other legacy file, see the gate below), then ./talos.pipeline.json,
#            then $(git rev-parse --show-toplevel)/talos.pipeline.json (the repo
#            or worktree root, so a verb run from a subfolder keeps the config)
#   GLOBAL   ${TALOS_HOME:-$HOME/.talos}/talos.pipeline.json
#   No config found — returns the default (or empty string).
#
# Fail closed on ambiguity (#526): any OTHER talos.pipeline.* file in a layer
# directory stops the load with ONE stderr line, before any value resolves:
#   talos.pipeline.yml/.yaml beside that layer's talos.pipeline.json →
#     reason=config-shadowed winner=<json> also-present=<strays> rm <strays>
#     # or merge them into the winner first
#   talos.pipeline.yml/.yaml with no talos.pipeline.json in that dir →
#     reason=config-legacy-file <path> -- convert it by hand to
#     <dir>/talos.pipeline.json (the YAML converter is in git history, #553)
# Every read verb (KEY, --has, --show, --dump) exits 3 on it. Through talos.sh
# (the cfg cache primes on --dump) the run answers stop reason=config-unreadable
# and the specific line reaches the operator.
#
# Defaults (#439): a key absent from every config layer prints the default
# argument when one is given (even ""), else the key's default from the config
# schema table (pipeline-defaults.sh; empty for a derived key). With no config
# file at all, none of this spawns python3.
#
# Layers (#336, #441, #1209), lowest to highest: the table default, the global
# file ${TALOS_HOME:-$HOME/.talos}/talos.pipeline.json, the repo's own config,
# the global file's projects[<slug>] section for this checkout (one person's
# choice for one repository, never committed: <slug> is the map registry's
# owner/repo key for the current checkout), then the key's environment variable
# (the table's env column, e.g.
# PIPELINE_SLACK_CHANNEL; set and non-empty). Each layer overrides the one below
# it key by key; dicts merge, scalars replace, and a list in a higher layer
# replaces the lower layer's list whole (no union). The global file may set any
# key except the repo-only ones (the table's scope column), which are dropped
# with one stderr note naming the key -- see the shared loader below.
#
#   --dump          every resolved key as NUL-delimited pairs (one python3 spawn)
#                   plus a SOURCES header (#526): sources.project,
#                   sources.global, sources.env_keys (the set env-override
#                   variable NAMES) and sources.secrets_path — one command
#                   fully answers "where is talos configured".
#   --show          one line per key: key<TAB>value<TAB>layer, layer being
#                   default|global|repo|user-project|env (the table default, the
#                   global file, the repo file, the global file's
#                   projects[<slug>] section for this checkout, the key's
#                   environment variable). Lists every
#                   table key (a "*" row only for the keys present) plus any
#                   unknown key present. A list prints its items joined by the
#                   two characters \n; a control character in a key or value
#                   prints as \xNN. A secret never prints: a secret-typed key,
#                   or any value that starts with env:, prints as `env:NAME
#                   (set|unset)` (set: NAME is in the environment, the repo
#                   .env or ~/.talos/.env, the lookup a webhook send does) or,
#                   when it is a literal and not a reference, `<masked>`.
#                   --origin-only prints key<TAB>layer (no value column);
#                   KEY-PREFIX keeps the keys that start with it. Values are
#                   what the layers hold: the range validators of the single-key
#                   path are not applied, and a derived default is not computed
#                   (it shows empty, layer default). One python3 spawn.
#
# --has asks whether a config FILE sets a key; it ignores the env layer on
# purpose (callers use it to decide whether a block exists to edit, and an
# environment variable is not something to write a block over). Use --show to
# see the env layer.
#
# Parsing (#526): the loader's only parser is json. A legacy .yml/.yaml never
# reaches the parser: the gate above refuses it first.
#
set -u

# ── --dump (#169) ─────────────────────────────────────────────────────────────
# Prints the whole resolved config once as NUL-delimited key/value pairs
# (key NUL value NUL ...). Callers spawn python3 once per script invocation
# (cfg() in pipeline-cfg-cache.sh) and answer every lookup from the cached
# output in pure shell. A key absent from the dump means "absent in config":
# the caller applies its own default. The dump and a direct single-key read are
# the same program (_CFG_READ_PY below), so they agree byte for byte.

# ── Known config keys (#176, #439) ──────────────────────────────────────────
# Every documented config key, "*" standing in for a dynamic segment
# (board.status_map.*, agents.roles.*.model, etc.). The list is the key column
# of the config schema table in pipeline-defaults.sh (#439); it is generated
# from there (_talos_known_keys_json) and handed to python3 as argv, so it can
# never drift from the table.
#
# A partial install may not ship pipeline-defaults.sh yet: then the table is
# empty and the unknown-key check is skipped (an empty list matches nothing).
_CFG_SELF="${BASH_SOURCE[0]}"
case "$_CFG_SELF" in */*) _CFG_SELF_DIR="${_CFG_SELF%/*}" ;; *) _CFG_SELF_DIR="." ;; esac
# The table is loaded only when it is intact (pipeline-defaults-check.sh, shared
# with pipeline-cfg-cache.sh): readable, complete (it ends with its sentinel, so
# a truncated copy is refused) and holding a row for every security-relevant key.
if [ -f "$_CFG_SELF_DIR/pipeline-defaults-check.sh" ] \
   && . "$_CFG_SELF_DIR/pipeline-defaults-check.sh" \
   && _talos_load_defaults "$_CFG_SELF_DIR/pipeline-defaults.sh"; then
  _talos_env_guard
else
  echo "pipeline-config: pipeline-defaults.sh missing or unusable next to $0 -- no table defaults, unknown-key check off" >&2
  # Fail closed (#440): with no usable table, a key that has no caller default
  # reads empty -- fine for most keys, but not for the ones that gate a merge, a
  # dispatch budget or a hook. For those the lookup fails (status 1) instead of
  # guessing; the single-key path below turns that into exit 3 when the config
  # does not set the key either. The key list is _talos_security_key in
  # pipeline-defaults-check.sh; when that file is missing too nothing can say
  # which keys are safe to guess, so every key is treated as security-relevant.
  if ! [ "$(type -t _talos_security_key)" = "function" ]; then _talos_security_key() { return 0; }; fi
  _talos_default() { ! _talos_security_key "${1:-}"; }
  _talos_known_keys_json() { printf '[]'; }
  _talos_scope_env_json() { printf '[]'; }
  _talos_env_dump() { :; }
  _talos_env_value() { return 1; }
  _TALOS_DEFAULTS_TSV=""
fi

# ── Shared config loader (#336) ───────────────────────────────────────────────
# One place that finds the config files and one that parses + merges them,
# used by --dump, the single-key lookup and --has.
#
# Four file/env layers, the higher one wins per leaf key (#441, #1209):
#   1. user-level  ${TALOS_HOME:-$HOME/.talos}/talos.pipeline.json
#                  Every key is read except the repo-only ones (the table's
#                  scope column: keys that describe one repository -- board,
#                  verify commands, merge file lists, ...). A repo-only key
#                  found here is dropped and prints ONE stderr line that names
#                  the key and never its value. Untrusted input: parsed as data
#                  only (JSON), never sourced or evaluated; missing,
#                  unreadable, empty, malformed or non-mapping content
#                  behaves as absent (malformed/empty/non-mapping/unreadable
#                  prints one stderr warning; the lookup and its exit status
#                  are unaffected).
#                  The file must also be trusted (#443): a regular file (or a
#                  symlink you own to one), owned by the current user, not group-
#                  or world-writable, since hooks.* and notifications.cmd run
#                  commands. Otherwise ONE stderr line names it and the fix, and
#                  the layer is read as absent. The check is the shared one in
#                  pipeline-secrets.sh (the same stat helper as ~/.talos/.env),
#                  run inside the loader's python3 process: no extra spawn.
#   2. project     $PIPELINE_CONFIG (an explicit pointer; must be a .json file,
#                  a .yml/.yaml pointer is refused like any other legacy file),
#                  else ./talos.pipeline.json, else the git toplevel's
#                  talos.pipeline.json (#1110). The user-level layer sits
#                  under whichever one is found.
#   3. user-project the user file's projects.<slug> section, <slug> being the
#                  map registry's owner/repo key for the current checkout
#                  (#1209): one person's choice for one repository, kept on the
#                  machine that runs it and never committed. It merges above the
#                  repo file and is read one level deep only. No registry, an
#                  unreadable one, no matching root and no such key all mean no
#                  layer, with no error and nothing written; the top-level
#                  `projects` key is consumed either way, so it never reaches
#                  the resolved config. Every read of it costs one git call, and
#                  one registry read, only when the user file has the key.
#   4. env         the variable in the table's env column, when set and not
#                  empty. No generic TALOS_CFG_* scheme.
# The validators below (positive integers, spend, fallback, effort)
# run on the merged value, so they hold whichever layer supplied it.
# Secret shapes (#444): a string leaf of either FILE layer that looks like a
# secret (scripts/pipeline-secret-shapes.py: Slack/Discord/Teams webhooks and
# tokens, GitHub, AWS, private keys, Nostr nsec) is dropped as absent on load,
# with one stderr line that names the key and never the value; a value that
# starts `env:` is always allowed. TALOS_CONFIG_STRICT_KEYS does not affect it.

# ── Canonical config files and the stray/legacy gate (#526) ─────────────
# Exactly two config files exist, both JSON, both canonical-named: the repo's
# own talos.pipeline.json and the user-level ${TALOS_HOME:-$HOME/.talos}/
# talos.pipeline.json. No name list, no extension precedence, no legacy names
# (the old .claude-pipeline.* / pipeline.* names are simply not read anymore;
# an owner still on one converts the file by hand).
_CFG_PROJECT_NAME="talos.pipeline"

# The user-level config directory: $TALOS_HOME, else $HOME/.talos. Empty when
# neither variable is set (a corner case: no user-level layer at all).
_cfg_user_dir() {
  if [ -n "${TALOS_HOME:-}" ]; then printf '%s' "$TALOS_HOME"
  elif [ -n "${HOME:-}" ]; then printf '%s' "$HOME/.talos"
  fi
}

# The project layer directory (#1110), for canonical-path loads (no pointer):
# empty when it is the current directory (callers keep the bare relative names),
# else "<git toplevel>/" (worktree root in a linked worktree) when the cwd holds
# no talos.pipeline.* file and the toplevel does. Returns 1 when there is no
# project layer directory at all. Not in a repo, or no git: silent, status 1.
# Resolved once per process (_CFG_PROJECT_DIR_SET), the cwd never changes here.
_cfg_project_dir() {
  if [ -z "${_CFG_PROJECT_DIR_SET:-}" ]; then
    _CFG_PROJECT_DIR_SET=1 _CFG_PROJECT_DIR_RC=1 _CFG_PROJECT_DIR=""
    local _n _top
    for _n in json yml yaml; do
      [ -f "$_CFG_PROJECT_NAME.$_n" ] && { _CFG_PROJECT_DIR_RC=0; break; }
    done
    if [ "$_CFG_PROJECT_DIR_RC" = "1" ]; then
      _top="$(git rev-parse --show-toplevel 2>/dev/null)" || _top=""
      if [ -n "$_top" ]; then
        for _n in json yml yaml; do
          [ -f "$_top/$_CFG_PROJECT_NAME.$_n" ] && { _CFG_PROJECT_DIR="$_top/"; _CFG_PROJECT_DIR_RC=0; break; }
        done
      fi
    fi
  fi
  printf '%s' "$_CFG_PROJECT_DIR"
  return "$_CFG_PROJECT_DIR_RC"
}

# Prints the project config path, or nothing when there is none.
_locate_project_cfg() {
  if [ -n "${PIPELINE_CONFIG:-}" ]; then
    if [ -f "$PIPELINE_CONFIG" ]; then printf '%s' "$PIPELINE_CONFIG"; fi
  else
    local _d _p
    _d="$(_cfg_project_dir)" || return 0
    _p="$_d$_CFG_PROJECT_NAME.json"
    if [ -f "$_p" ]; then printf '%s' "$_p"; fi
  fi
}
# Resolve once in this shell so every $(...) caller below inherits the answer
# (one git spawn at most per invocation). A pointer never consults it.
[ -n "${PIPELINE_CONFIG:-}" ] || _cfg_project_dir >/dev/null || :

# Prints the user-level config path, or nothing when there is none.
_locate_user_cfg() {
  local _dir _p
  _dir="$(_cfg_user_dir)"
  [ -n "$_dir" ] || return 0
  _p="$_dir/$_CFG_PROJECT_NAME.json"
  if [ -f "$_p" ]; then printf '%s' "$_p"; fi
}

# ── The stray/legacy gate (#526) ──────────────────────────────────────
# One stderr line per layer directory with a problem, exit 3, before any
# value resolves. Strays are the talos.pipeline.yml/.yaml files; the layer's
# canonical json is always the winner.
#
#   second file beside the json  -> reason=config-shadowed winner=<json>
#       also-present=<strays> rm <strays>  # or merge them into the winner first
#   lone legacy file, no json    -> reason=config-legacy-file <path>
#       -- convert it by hand to <json> (the converter is in git history)
#
# The reason joins the env-reasons class through the existing plumbing: --dump
# exits 3, so talos.sh (cfg cache primed on --dump) stops with
# config-unreadable; --has and the single-key lookup exit 3 (an unknown
# answer, never "absent").
#
# An explicit PIPELINE_CONFIG pointer is a deliberate human decision: the
# operator named the winner themselves, so the project-directory stray check
# is skipped when the pointer is set (only canonical-path loads get the
# stray/legacy gate). The pointer itself is still gated: a pointer at a
# .yml/.yaml file is refused like any other legacy file -- by NAME (the
# case pattern matches the string, so the refusal fires even when the file
# does not exist; YAML is never parsed at load time, so a named-but-absent
# YAML pointer is the same named legacy state). A pointer at a file that is not
# there fails closed too (#541): reason=config-pointer-missing <path>, exit 3
# like the rest of the gate. An empty PIPELINE_CONFIG still means unset.
#
# _cfg_project_problem / _cfg_user_problem print the problem line (or nothing)
# and return 0 either way; _cfg_gate collects both and exits 3 when any printed.
# The python loader repr()s untrusted paths so a control byte can never forge
# a row or drive a terminal; the gate is pure shell, so it neutralises control
# bytes in place instead (a normal path prints unchanged, no quoting added).
_cfg_safe_path() { printf '%s' "$1" | tr '\001-\037\177' '?'; }

_cfg_project_problem() {
  local _strays="" _n _winner="$_CFG_PROJECT_NAME.json" _sep="" _cv_dir _cv_path
  if [ -n "${PIPELINE_CONFIG:-}" ]; then
    case "$PIPELINE_CONFIG" in
      *.yml|*.yaml)
        _cv_path="$(_cfg_safe_path "$PIPELINE_CONFIG")"
        case "$PIPELINE_CONFIG" in */*) _cv_dir="${PIPELINE_CONFIG%/*}" ;; *) _cv_dir="." ;; esac
        printf 'pipeline-config: reason=config-legacy-file %s -- convert it by hand to %s/%s.json (the YAML converter is in git history, #553)\n' \
          "$_cv_path" "$(_cfg_safe_path "$_cv_dir")" "$_CFG_PROJECT_NAME"
        return 0 ;;
      *)
        # An explicit pointer at a file that is not there fails closed (#541):
        # the operator named a winner, so silently loading defaults only would
        # run on a config nobody wrote (a typo'd path looked like success).
        if [ ! -f "$PIPELINE_CONFIG" ]; then
          printf 'pipeline-config: reason=config-pointer-missing %s\n' "$(_cfg_safe_path "$PIPELINE_CONFIG")"
        fi
        return 0 ;;
    esac
  fi
  # The project layer directory (#1110): the cwd (bare names, as before) or the
  # git toplevel (absolute names).
  _cv_dir="$(_cfg_project_dir)" || return 0
  _winner="$_cv_dir$_winner"
  for _n in "$_CFG_PROJECT_NAME.yml" "$_CFG_PROJECT_NAME.yaml"; do
    if [ -f "$_cv_dir$_n" ]; then _strays="$_strays$_sep$_cv_dir$_n"; _sep=" "; fi
  done
  [ -n "$_strays" ] || return 0
  _cv_path="$_winner"
  _winner="$(_cfg_safe_path "$_winner")"
  _strays="$(_cfg_safe_path "$_strays")"
  if [ -f "$_cv_path" ]; then
    printf 'pipeline-config: reason=config-shadowed winner=%s also-present=%s rm %s  # or merge them into the winner first\n' \
      "$_winner" "$(printf '%s' "$_strays" | tr ' ' ',')" "$_strays"
  else
    printf 'pipeline-config: reason=config-legacy-file %s -- convert it by hand to %s (the YAML converter is in git history, #553)\n' \
      "$_strays" "$_winner"
  fi
}

_cfg_user_problem() {
  local _dir _shown_dir _strays="" _n _winner _sep="" _has_winner _proj
  _dir="$(_cfg_user_dir)"
  [ -n "$_dir" ] || return 0
  # The user directory can be the project directory (TALOS_HOME=.): the project
  # gate already covered it, so never report the same files twice. The project
  # directory is the cwd or, run from a subfolder, the git toplevel (#1110).
  [ "$_dir" = "$PWD" ] && return 0
  if [ -z "${PIPELINE_CONFIG:-}" ] && _proj="$(_cfg_project_dir)" && [ -n "$_proj" ]; then
    _proj="${_proj%/}"
    [ "$_dir" = "$_proj" ] && return 0
    [ "$(cd "$_dir" 2>/dev/null && pwd -P)" = "$(cd "$_proj" 2>/dev/null && pwd -P)" ] && return 0
  fi
  _winner="$_dir/$_CFG_PROJECT_NAME.json"
  for _n in "$_CFG_PROJECT_NAME.yml" "$_CFG_PROJECT_NAME.yaml"; do
    if [ -f "$_dir/$_n" ]; then _strays="$_strays$_sep$_dir/$_n"; _sep=" "; fi
  done
  [ -n "$_strays" ] || return 0
  # Only the PRINTED text is sanitized (#541): every filesystem test uses the
  # real (possibly env-derived) path. Testing the sanitized one missed the real
  # json whenever TALOS_HOME held a control byte, and told the user to convert
  # instead of deleting the stray.
  _has_winner=0
  [ -f "$_winner" ] && _has_winner=1
  _shown_dir="$(_cfg_safe_path "$_dir")"
  _winner="$_shown_dir/$_CFG_PROJECT_NAME.json"
  _strays="$(_cfg_safe_path "$_strays")"
  if [ "$_has_winner" = "1" ]; then
    printf 'pipeline-config: reason=config-shadowed winner=%s also-present=%s rm %s  # or merge them into the winner first\n' \
      "$_winner" "$(printf '%s' "$_strays" | tr ' ' ',')" "$_strays"
  else
    printf 'pipeline-config: reason=config-legacy-file %s -- convert it by hand to %s (the YAML converter is in git history, #553)\n' \
      "$_strays" "$_winner"
  fi
}

_cfg_gate() {
  local _found=0 _line
  _line="$(_cfg_project_problem)"; if [ -n "$_line" ]; then printf '%s\n' "$_line" >&2; _found=1; fi
  _line="$(_cfg_user_problem)";     if [ -n "$_line" ]; then printf '%s\n' "$_line" >&2; _found=1; fi
  [ "$_found" = "0" ] && return 0
  return 3
}

# Python half of the loader. Handed to each python3 process as an argv string
# and exec()'d at the top of the resolver (they cannot import a shared module
# without a new installed file). Defines load_layers(project_path, user_path,
# env=True) -> (project, user, merged), and leaves the per-project section it
# merged in _USER_PROJECT (with _USER_PROJECT_KEY, the path it was read from)
# so --show can attribute a key to that layer (#1209).
# The scope/env data comes from the table in pipeline-defaults.sh: use
# _cfg_loader_src, which prepends it as _CFG_TABLE, never this variable raw.
read -r -d '' _CFG_LOADER_PY <<'PYLOADER' || true
import os
import re
import shutil
import sys

# Which file layers failed to parse ("project" / "user"): --has reads it so a
# parse error is not mistaken for "the key is absent" (#440).
_LOAD_ERRORS = []
_VCS_KEYS = ("provider", "source", "tracker", "review", "ci")
_VCS_DROPPED = False

def _vcs_policy(cfg, runners=None):
    # Keep the types until validation; a list or control character cannot
    # become a valid provider through the ordinary shell dump flattening.
    vcs = cfg.get("vcs", {})
    if "project" in _LOAD_ERRORS:
        return "malformed"
    if (_VCS_DROPPED or not isinstance(vcs, dict)
            or any("vcs." + k in cfg for k in _VCS_KEYS)):
        return "unreadable"
    providers = ("github", "github-api", "gitlab", "azure", "file")
    host = vcs.get("provider", "github")
    review = vcs.get("review", host)
    values = (host, vcs.get("source", "git"), vcs.get("tracker", host),
              review, vcs.get("ci", review))
    safe = [v if v in (("git",) if k == "source" else providers) else "invalid"
            for k, v in zip(_VCS_KEYS, values)]
    checks = cfg.get("merge", {})
    checks = checks.get("required_checks") if isinstance(checks, dict) else None
    has_checks = isinstance(checks, list) and checks and all(
        isinstance(c, str) and c.strip() and not re.search(r"[\x00-\x1f]", c) for c in checks)
    if runners is None:
        return " ".join(safe + ["checks" if has_checks else "none"])
    agents = cfg.get("agents", {})
    runner = agents.get("runner", "claude")
    if runner not in runners:
        runner = "invalid"
    model = ("configured" if agents.get("model") else
             "inherited" if agents.get("model_from") else "runner-default")
    return " ".join(safe + ["checks" if has_checks else "none", runner, model])

def _is_note(leaf):
    # Prose, never config: a leaf named _note or _note_<key> (#853), or exactly
    # $schema (the JSON Schema opt-in), is skipped by the unknown-key warning
    # and the --show listing.
    return leaf in ("_note", "$schema") or leaf.startswith("_note_")

def _warn(msg):
    sys.stderr.write("pipeline-config: [warn] %s\n" % msg)

def _partial(msg):
    # The answer goes on without something that could not be read. The served
    # dashboard never keeps an answer whose stderr says reason=partial-read (#1414).
    _warn("reason=partial-read %s" % msg)

def _parse_cfg_file(path):
    # JSON only (#526): the loader's only parser. A legacy YAML file never
    # reaches here - the shell gate (reason=config-shadowed / reason=config-legacy-file)
    # refuses every talos.pipeline.* file that is not the layer's canonical
    # json before any read verb spawns python3, and an explicit PIPELINE_CONFIG
    # pointer at a legacy YAML file is refused the same way.
    import json
    with open(path) as f:
        return json.load(f)

# Repo-only scope (#441): the table's scope column, as key templates ("*" is
# one dynamic segment). A leaf is repo-only when it equals a template, is a
# shorter prefix of one (a scalar where a mapping belongs), or sits below a
# template that ends in "*". The bare `verify:` list (the verify.commands alias)
# is its own template, so it never captures the any-scope verify.* siblings.
_REPO_ONLY = [k.split(".") for k, scope, _env in _CFG_TABLE if scope == "repo"]

def _is_repo_only(parts):
    return any(
        all(t == "*" or t == p for t, p in zip(tmpl, parts))
        and (len(parts) <= len(tmpl) or tmpl[-1] == "*")
        for tmpl in _REPO_ONLY)

def _drop_repo_only(obj, parts, shown):
    # Copy of the user-level mapping without its repo-only leaves, one stderr
    # note per dropped leaf. The note names the key (repr'd and cut, so a key
    # can never carry a newline or control sequence) and never the value.
    out = {}
    for k, v in obj.items():
        sub = parts + [str(k)]
        if isinstance(v, dict):
            kept = _drop_repo_only(v, sub, shown)
            if kept or not v:  # a mapping emptied by the drops is not left behind
                out[k] = kept
        elif _is_repo_only(sub):
            if v is not None:
                _warn("user-level config %s: ignoring repo-only key %s (set it "
                      "in the repo's config file, not the user-level one)"
                      % (shown, repr(".".join(sub))[:80]))
        else:
            out[k] = v
    return out

def _apply_env(merged):
    # Layer 4: each table key's environment variable, when set and non-empty.
    # Works on a deep copy so the project/user dicts layer_map() reads stay as
    # loaded. Wildcard keys never have an env variable.
    import copy
    out = copy.deepcopy(merged)
    for key, _scope, var in _CFG_TABLE:
        if var == "-" or "*" in key:
            continue
        val = os.environ.get(var)
        if not val:
            continue
        node = out
        parts = key.split(".")
        for part in parts[:-1]:
            if not isinstance(node.get(part), dict):
                node[part] = {}
            node = node[part]
        node[parts[-1]] = val
    return out

_SHAPE_LABELS = {
    "slack-token": "a Slack token", "slack-webhook": "a Slack webhook URL",
    "discord-webhook": "a Discord webhook URL", "teams-webhook": "a Teams webhook URL",
    "github-token": "a GitHub token", "github-pat": "a GitHub token",
    "gitlab-pat": "a GitLab token", "openai-key": "an API key",
    "aws-access-key": "an AWS access key", "private-key": "a private key",
    "nostr-nsec": "a Nostr secret key",
}
_GONE = object()
_MAX_NODES = 100000   # expanded values per layer value; real config is a few hundred
_MAX_DEPTH = 64
_SHAPES_WARNED = []

def _drop_secret_shaped(obj, what):
    # Copy of a file layer without its secret-shaped leaves (#444): a string, at
    # any depth of a mapping or list, that matches a shape from
    # pipeline-secret-shapes.py. Each is dropped as absent with ONE stderr line
    # naming the key (repr'd and cut) and the shape, never the value. A value
    # that starts `env:` is a reference and is never checked. Both file layers
    # go through here, so every reader of load_layers (the lookup, --has, --show)
    # sees the same thing, and TALOS_CONFIG_STRICT_KEYS cannot turn it off.
    try:
        secret_shape
    except NameError:
        if not _SHAPES_WARNED:
            _SHAPES_WARNED.append(1)
            _warn("the secret-shape check is not installed (pipeline-secret-shapes.py "
                  "is missing) -- config values are not checked; reinstall Talos")
        return obj
    # The parsed layer is a tree, but the walk is memo'd per container so a
    # deeply nested file is scanned once and bounded: a value whose expanded
    # size passes _MAX_NODES or whose depth passes _MAX_DEPTH is dropped, and
    # a node met again while it is still being walked is treated as
    # self-referential. Each is the same one-line form as a shape hit: the
    # key, never the value.
    memo = {}
    active = set()
    def drop(where, why):
        global _VCS_DROPPED
        if where == "vcs" or where in ("vcs." + k for k in _VCS_KEYS):
            _VCS_DROPPED = True
        _warn("%s: key %s %s -- ignoring it" % (what, repr(where)[:80], why))
        return _GONE, 0
    def walk(node, where, depth):
        # -> (cleaned node or _GONE, expanded size)
        if isinstance(node, (dict, list)):
            nid = id(node)
            if nid in memo:
                return memo[nid]
            if nid in active:
                return drop(where, "refers to itself (a self-referencing structure)")
            if depth >= _MAX_DEPTH:
                return drop(where, "is nested too deeply")
            active.add(nid)
            size = 1
            if isinstance(node, dict):
                out = {}
                for k, v in node.items():
                    kept, n = walk(v, where + "." + str(k) if where else str(k), depth + 1)
                    size += n
                    if kept is not _GONE:
                        out[k] = kept
            else:
                out = []
                for i, v in enumerate(node):
                    kept, n = walk(v, "%s[%d]" % (where, i), depth + 1)
                    size += n
                    if kept is not _GONE:
                        out.append(kept)
            active.discard(nid)
            if size > _MAX_NODES:
                memo[nid] = drop(where, "expands to too many values (nested too deep)")
            else:
                memo[nid] = (out, size)
            return memo[nid]
        shape = secret_shape(node)
        if shape is None:
            return node, 1
        # A pin must not promote a lower layer when an override was dropped.
        if _PIN_SLUG is not None:
            _run_invalid()
        _warn("%s: key %s holds %s; move the value to ~/.talos/.env and "
              "reference it as env:NAME -- ignoring it"
              % (what, repr(where)[:80], _SHAPE_LABELS.get(shape, "a secret")))
        return _GONE, 0
    kept = walk(obj, "", 0)[0]
    return {} if kept is _GONE else kept

# ── LLM profiles (#539) ───────────────────────────────────────────────────────
# agents.profiles.<name> holds any subset of the agents.* keys plus `mode`;
# agents.profile (env TALOS_PROFILE) selects one. The selected profile overlays
# agents.* key by key; its `roles` block merges role by role over the base
# roles (#1215: a dict role merges key by key with the profile winning per key,
# null drops that role, unnamed roles keep their base entry), so the
# order is env -> profile -> base agents.* -> table default. A run is
# "profile-aware" only when profiles are configured, a profile is requested or
# TALOS_HARNESS is set; anything else is untouched (byte-identical output).
#   mode      native  = the harness's own subagent tool (Claude Code's Agent)
#             adapter = one agentic CLI per stage, via pipeline-agent.sh
#             inline  = the orchestrator plays every role itself
#   harness   _HARNESS (name, origin) from the shell: claude-code provides all
#             three modes, any other declared harness adapter and inline, an
#             unknown harness is not restricted (nothing is refused on a guess).
#   usable    mode provided by the harness AND the runner's CLI on PATH (custom:
#             a non-empty runner_cmd). The candidates [profile, ...fallback
#             entries that name a profile] are walked in order and the first
#             usable one is active; each one passed over is listed with one
#             reason. A profile whose connection or whole runner is marked down
#             (until its down_until) is passed over too: `provider-down
#             until=<ts> reason=<class:detail>`. None usable, or an unknown name, stops the load: one
#             stderr reason line and exit 4 (not 3, so cfg() can tell a profile
#             failure, which must stop a script, from the older gate failures).
_PROFILE_MODES = ("native", "adapter", "inline")
_PROFILE_NAME_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,31}\Z")
_RUNNER_CLI = {"claude": "claude", "pi": "pi", "codex": "codex", "gemini": "gemini", "antigravity": "agy"}
_PROFILE_NAMES = []   # valid profile names; the fallback validator reads it
_PROFILE = {}         # the selection (see _apply_profile); empty = not profile-aware

def _check_profiles(agents, what):
    # Drop what a profile cannot hold: a bad mode, a bad name, a non-mapping.
    out = dict(agents)
    if out.get("mode") is not None and out["mode"] not in _PROFILE_MODES:
        _warn("%s: agents.mode must be native, adapter or inline -- got: %s -- ignoring it" % (what, repr(out["mode"])[:40]))
        del out["mode"]
    profs = out.get("profiles")
    if profs is None:
        return out
    if not isinstance(profs, dict):
        _warn("%s: agents.profiles must be a mapping -- ignoring it" % what)
        del out["profiles"]
        return out
    clean = {}
    for name, prof in profs.items():
        if not isinstance(name, str) or not _PROFILE_NAME_RE.match(name):
            _warn("%s: ignoring profile name %s (1-32 characters of A-Z a-z 0-9 _ -, starting with a letter or digit)" % (what, repr(name)[:40]))
        elif not isinstance(prof, dict):
            _warn("%s: agents.profiles.%s must be a mapping -- ignoring it" % (what, name))
        else:
            prof = dict(prof)
            if prof.get("mode") is not None and prof["mode"] not in _PROFILE_MODES:
                _warn("%s: agents.profiles.%s.mode must be native, adapter or inline -- got: %s -- ignoring it" % (what, name, repr(prof["mode"])[:40]))
                del prof["mode"]
            clean[name] = prof
    out["profiles"] = clean
    return out

def _check_agents(obj, what):
    # agents: must be a mapping in either file (it was warned about before #441
    # dropped the check). A scalar or list there is ignored, so it cannot erase
    # the other layer's agents.* keys.
    if obj.get("agents") is not None and not isinstance(obj["agents"], dict):
        _warn("%s: agents must be a mapping -- ignoring it" % what)
        return {k: v for k, v in obj.items() if k != "agents"}
    if isinstance(obj.get("agents"), dict):
        fixed = _check_profiles(obj["agents"], what)
        if fixed != obj["agents"]:
            obj = dict(obj)
            obj["agents"] = fixed
    return obj

def _harness_modes():
    # None = unknown harness: every mode is allowed.
    if _HARNESS[0] == "unknown":
        return None
    return _PROFILE_MODES if _HARNESS[0] == "claude-code" else ("adapter", "inline")

def _eff_mode(eff):
    # The mode of an effective agents.* mapping: agents.mode when set, else from
    # agents.subagents and the runner; `auto` is decided by the harness (an
    # unknown harness falls back to the old rule: native when the runner is claude).
    if eff.get("mode") in _PROFILE_MODES:
        return eff["mode"]
    sub = eff.get("subagents", "auto")
    sub = ("true" if sub else "false") if isinstance(sub, bool) else str(sub).strip().lower()
    runner = eff.get("runner") if isinstance(eff.get("runner"), str) and eff.get("runner") else "claude"
    if sub == "true":
        return "native"
    if sub != "false":
        if _HARNESS[0] == "claude-code" or (_HARNESS[0] == "unknown" and runner == "claude"):
            return "native"
    return "inline" if runner == "pi" else "adapter"

def _profile_state(eff):
    # (mode, runner, cli_present, skip_reason) of an effective agents.* mapping.
    mode = _eff_mode(eff)
    runner = eff.get("runner") if isinstance(eff.get("runner"), str) and eff.get("runner") else "claude"
    if runner == "custom":
        cli = bool(str(eff.get("runner_cmd") or "").strip())
    else:
        cli = bool(_RUNNER_CLI.get(runner) and shutil.which(_RUNNER_CLI[runner]))
    safe = re.sub(r"[^A-Za-z0-9._-]", "?", runner)[:20]
    modes = _harness_modes()
    reason = ""
    if modes is not None and mode not in modes:
        reason = "mode-%s-unsupported-by-%s" % (mode, _HARNESS[0])
    elif not cli:
        reason = "runner-custom-has-no-runner_cmd" if runner == "custom" else "runner-%s-not-on-path" % safe
    return mode, runner, cli, reason

def _down_connections():
    # {runner or profile:<name>:<runner>: (down_until, reason)}. The
    # one providers.json reader is pipeline-agent.sh's (--down-rows, the failover
    # chain's own), so no second parser lives here: an unreadable or corrupt file
    # reads as nothing down, with that reader's one warning on stderr.
    import subprocess
    if not _AGENT_SH or not os.path.isfile(_AGENT_SH):
        return {}
    try:
        res = subprocess.run(["bash", _AGENT_SH, "--down-rows", "--profiles"], stdout=subprocess.PIPE,
                             stdin=subprocess.DEVNULL, timeout=20)
    except Exception:
        res = None
    if res is None or res.returncode != 0:
        _partial("the provider-down marks were not read -- treating every runner as up")
        return {}
    down = {}
    for row in res.stdout.decode("utf-8", "replace").splitlines():
        parts = row.split("\t")
        if len(parts) == 3 and parts[0]:
            down[parts[0]] = (parts[1], parts[2])
    return down

def _profile_fail(line):
    sys.stderr.write("pipeline-config: %s\n" % line)
    sys.exit(4)

def _safe_role(rn):
    """A role name made safe to print in a reason line, like the runner names
    _profile_state sanitizes."""
    return re.sub(r"[^A-Za-z0-9._-]", "?", str(rn))[:40]

def _role_profile_refs(entries):
    """{role: referenced profile name} for the role entries of an agents.roles
    dict that name another profile (#1214). Non-dict entries and empty or
    non-string values are not references."""
    refs = {}
    if isinstance(entries, dict):
        for rn, rv in entries.items():
            if isinstance(rv, dict):
                p = rv.get("profile")
                if isinstance(p, str) and p.strip():
                    refs[str(rn)] = p.strip()
    return refs

def _role_profile_validate(agents, profs, names, active):
    """#1214: every agents.roles.<role>.profile -- the base one and every
    profile's own -- must name a profile that exists, must not name the profile
    that owns the entry, and must not name a profile that names it back or names
    itself: a role borrows a connection for ONE hop, and a chain of two profiles
    pointing at each other would be an infinite one.

    This runs at config load whatever the active profile is, including none: a
    redirect that can never dispatch is a config error, not a runtime condition,
    and it is reported the same way an unknown profile name is (_profile_fail,
    exit 4)."""
    valid = set(names)
    sites = [(active, rn, ref) for rn, ref in _role_profile_refs(agents.get("roles")).items()]
    for pn in names:
        for rn, ref in _role_profile_refs(profs[pn].get("roles")).items():
            sites.append((pn, rn, ref))
    for owner, rn, ref in sites:
        if ref not in valid:
            _profile_fail("reason=role-profile-unknown role=%s name=%s valid=%s"
                          % (_safe_role(rn), repr(ref)[:40], ",".join(sorted(names)) or "none"))
        if ref == owner:
            _profile_fail("reason=role-profile-cycle role=%s name=%s owner=%s"
                          % (_safe_role(rn), ref, owner or "base"))
        own = _role_profile_refs(profs[ref].get("roles")).get(rn, "")
        if own and (own == ref or own == owner):
            _profile_fail("reason=role-profile-cycle role=%s name=%s via=%s"
                          % (_safe_role(rn), ref, own))

def _profile_max_parallel_int(v):
    """#1316: the integer a profile's max_parallel means, or None when it means
    no integer at all. A bool is not a count; a float counts only when it is a
    finite whole number, so 2.0 means the cap 2 and 1.5 means nothing.

    The validator and the recorded cap both go through here, which is the point:
    a value that passes validation is exactly a value the applier can honour.
    A whole-number float recorded raw would fail the applier's int guard and
    silently cap nothing while the config reads as valid."""
    import math
    if isinstance(v, bool):
        return None
    if isinstance(v, int):
        return v
    if isinstance(v, float) and math.isfinite(v) and v == int(v):
        return int(v)
    return None

def _profile_max_parallel_validate(profs, names):
    """#1316: `agents.profiles.<name>.max_parallel` is a positive integer that
    caps the effective issues.max_parallel while that profile is active.

    Every profile is checked, not only the active one, and before any profile is
    selected: a cap that cannot be honoured is a config error rather than a
    runtime condition, so it is reported the same way a bad role reference is
    (_profile_fail, one reason line, exit 4) even when another profile is the
    one in use. A bool, a fraction, a negative, zero and any string -- "2"
    included, unlike the table's lenient int keys -- are all refused: a
    concurrency limit read as something else silently means a different one."""
    for pn in names:
        if "max_parallel" not in profs[pn]:
            continue
        v = profs[pn]["max_parallel"]
        n = _profile_max_parallel_int(v)
        if n is None or n < 1:
            _profile_fail("reason=profile-max-parallel-invalid key=agents.profiles.%s.max_parallel value=%s"
                          % (_safe_role(pn), repr(v)[:40]))

def _apply_profile_max_parallel(merged):
    """#1316: with a capping profile active, issues.max_parallel is the smaller of
    the resolved value and the cap. Never a floor: a cap above the resolved value
    changes nothing, and nothing at all is written when no cap is in force, so a
    config without one dumps and shows exactly as it did before.

    The cap is read from the profile's own body (_PROFILE["max_parallel"], set
    from profs[active] through _profile_max_parallel_int, so a whole-number
    float cap is the int the validator accepted it as), never from the resolved
    agents view: `agents.max_parallel` is not a key, and stays an unknown one
    that warns. A resolved value that is not an integer is left alone for the
    same reason the loader leaves it -- pipeline-isolation.sh refuses a
    non-integer max_parallel."""
    cap = _PROFILE.get("max_parallel")
    if not _PROFILE.get("active") or not isinstance(cap, int) or isinstance(cap, bool) or cap < 1:
        return merged
    issues = merged.get("issues")
    cur = issues.get("max_parallel") if isinstance(issues, dict) else None
    if not isinstance(cur, int) or isinstance(cur, bool) or cur <= cap:
        return merged
    out = dict(merged)
    out["issues"] = dict(issues)
    out["issues"]["max_parallel"] = cap
    _PROFILE["max_parallel_capped"] = True
    return out

def _apply_profile(merged):
    import copy
    _PROFILE.clear()
    agents = merged.get("agents") if isinstance(merged.get("agents"), dict) else {}
    profs = agents.get("profiles") if isinstance(agents.get("profiles"), dict) else {}
    names = [n for n in profs if isinstance(n, str) and _PROFILE_NAME_RE.match(n) and isinstance(profs[n], dict)]
    _PROFILE_NAMES[:] = names
    # #1214: the base role entries and every profile's own role entries are
    # checked for a bad `profile` reference before anything else, so the error
    # appears even when no profile is selected at all.
    _role_profile_validate(agents, profs, names, "")
    # #1316: likewise every profile's max_parallel must be a positive integer,
    # whichever profile turns out to be the active one.
    _profile_max_parallel_validate(profs, names)
    env_name = (os.environ.get("TALOS_PROFILE") or "").strip()
    cfg_name = agents.get("profile")
    cfg_name = cfg_name.strip() if isinstance(cfg_name, str) else ""
    requested, origin = (env_name, "env") if env_name else (cfg_name, "config")
    if not (names or requested or _HARNESS[1] == "env"):
        return merged
    base = {k: v for k, v in agents.items() if k not in ("profile", "profiles")}
    resolved, states = {}, {}
    for n in names:
        eff = dict(base)
        for k, v in profs[n].items():
            if k in ("profile", "profiles"):
                continue
            if k == "roles" and isinstance(v, dict) and isinstance(eff.get("roles"), dict):
                # #1215: the profile's roles merge role by role over the base
                # roles (a dict role merges key by key, profile wins per key;
                # null drops that role; any other value replaces it; a role the
                # profile does not name keeps its base entry). Deep-copy first:
                # every profile resolves against the same base dict.
                roles = copy.deepcopy(eff["roles"])
                for rn, rv in v.items():
                    if rv is None:
                        roles.pop(rn, None)
                    elif isinstance(rv, dict) and isinstance(roles.get(rn), dict):
                        roles[rn] = _deep_merge(roles[rn], copy.deepcopy(rv))
                    else:
                        roles[rn] = copy.deepcopy(rv)
                eff[k] = roles
            else:
                eff[k] = copy.deepcopy(v)
        resolved[n] = eff
        states[n] = _profile_state(eff)
    _PROFILE.update(aware=True, names=names, resolved=resolved, states=states,
                    requested=requested, origin=origin, active="", skipped=[],
                    mode=_eff_mode(base))
    if not requested:
        return merged
    if requested not in resolved:
        _profile_fail("reason=profile-unknown name=%s origin=%s valid=%s"
                      % (repr(requested)[:40], origin, ",".join(names) or "none"))
    fb = resolved[requested].get("fallback")
    cands = [requested] + [e for e in (fb if isinstance(fb, list) else [])
                           if isinstance(e, str) and e in resolved and e != requested]
    if _RUN_ACTIVE and requested == _RUN_REQUESTED:
        cands = [_RUN_ACTIVE]
    skipped = []
    active = ""
    # A profile failure affects just its connection; explicit runner marks
    # apply to every profile. Only worth asking when there is another
    # candidate to fall to; if every harness-usable candidate is down the first
    # one is used anyway (the mark is advisory, and a stopped run is worse).
    down = _down_connections() if len(cands) > 1 else {}
    held = []
    for c in cands:
        runner = states[c][1]
        mark = down.get(runner) or down.get("profile:%s:%s" % (c, runner))
        if states[c][3]:
            skipped.append((c, states[c][3]))
        elif mark:
            held.append(c)
            skipped.append((c, "provider-down until=%s reason=%s" % mark))
        else:
            active = c
            break
    if not active and held:
        active = held[0]
        skipped = [s for s in skipped if cands.index(s[0]) < cands.index(active)]
    # TALOS_PROFILE_RUNNER_OPTIONAL=1 (#907; only `talos.sh map` exports it): the
    # verbs that draw the map dispatch nothing, so when the only thing wrong is a
    # runner CLI missing from PATH they carry on with the requested profile. A
    # harness-mode or custom-runner fault still fails.
    if not active and os.environ.get("TALOS_PROFILE_RUNNER_OPTIONAL") == "1" and skipped \
            and all(re.match(r"runner-.*-not-on-path$", s[1]) for s in skipped):
        active = requested
    if not active:
        _profile_fail("reason=profile-unusable requested=%s harness=%s skipped=%s"
                      % (repr(requested)[:40], _HARNESS[0], ",".join("%s:%s" % s for s in skipped)))
    new_agents = dict(agents)
    # max_parallel is a profile-only key: it belongs to the resolved profile view
    # (so `profile.<name>.max_parallel` still dumps) but never to the agents view,
    # where it would surface as an `agents.max_parallel` row that no key reads.
    new_agents.update({k: v for k, v in resolved[active].items() if k != "max_parallel"})
    # The active view is checked a second time with the active profile as owner:
    # a role entry that resolves to the profile already running would borrow its
    # own connection back through itself.
    _role_profile_validate(new_agents, profs, names, active)
    out = dict(merged)
    out["agents"] = new_agents
    _PROFILE.update(active=active, origin=origin if active == requested else "fallback",
                    skipped=skipped, mode=states[active][0],
                    max_parallel=_profile_max_parallel_int(profs[active].get("max_parallel")))
    return out

# ── The per-project user layer (#1209) ───────────────────────────────────────
# The user file's top-level `projects` dict is keyed by the map registry's
# `owner/repo` slug: one person's choice for one repository, held on the machine
# that runs it and never committed. The section for the current checkout merges
# above the repo file and below env; every other checkout is untouched.
# Module state, because load_layers keeps returning the three layers it always
# has: _USER_PROJECT is the section as merged (--show attributes a key to it),
# _USER_PROJECT_KEY the dotted path it was read from, so a warning about a key
# inside it names the path the user wrote.
_USER_PROJECT = {}
_USER_PROJECT_KEY = ""

def _git_out(*args):
    # One git call, best effort: "" on any failure (no git, not a checkout, a
    # timeout). stderr is discarded: git's own message can echo a path. A git
    # that gave no answer at all is said so; "not a checkout" is an answer.
    import subprocess
    try:
        done = subprocess.run(["git"] + list(args), stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, stdin=subprocess.DEVNULL, timeout=10)
    except Exception:
        done = None
    if done is None or done.returncode < 0:
        _partial("git did not answer -- the user file's projects section may be missing")
        return ""
    # Exit 128 is also a repository git refuses (ownership): not "no checkout".
    # Only the kind of refusal is read; the message itself is never echoed.
    if done.returncode == 128 and (b"dubious ownership" in done.stderr or b"safe.directory" in done.stderr):
        _partial("git refused the checkout (ownership) -- the user file's projects section may be missing")
        return ""
    return done.stdout.decode("utf-8", "replace").strip() if done.returncode == 0 else ""

_PIN_SLUG = None

def _checkout_slug(user_path, verified_root=None):
    # The registry's `owner/repo` key for the current checkout, or "". The same
    # root-to-slug mapping the settings page uses (talos_settings_projects): the
    # entry whose `root` is this checkout, a linked worktree counted as the
    # checkout it was cut from. Best effort: no registry, an unreadable one, no
    # git and no matching entry all mean "no such layer", never an error.
    top = verified_root or _git_out("rev-parse", "--show-toplevel")
    if not top:
        return ""
    main = os.path.realpath(top)
    if not verified_root and not os.path.isdir(os.path.join(top, ".git")):
        # `.git` is a file: a linked worktree or a submodule. Only a common dir
        # that is `<checkout>/.git` names a parent checkout -- a submodule's git
        # dir sits under the superproject's, so a submodule stays itself.
        # `--path-format=absolute` needs git >= 2.39 and fails silently on an
        # older one, which would lose the parent here; `--git-common-dir` may
        # print a path relative to the cwd, so it is absolutized in python
        # (realpath against the cwd, the same rule as _talos_state_dir in
        # pipeline-paths.sh).
        common = _git_out("rev-parse", "--git-common-dir")
        if common:
            common = os.path.realpath(common)
            if os.path.basename(common) == ".git":
                main = os.path.dirname(common)
    import json
    try:
        registry = os.path.join(os.path.dirname(user_path), "maps", "index.json")
        with open(registry) as f:
            reg = json.load(f)
        if not isinstance(reg, dict) or not all(
                isinstance(entry, dict) and ("root" not in entry or
                    isinstance(entry["root"], str) and os.path.isabs(entry["root"]))
                for entry in reg.values()):
            raise ValueError("registry")
    except FileNotFoundError:
        if verified_root and os.path.lexists(registry):
            _run_invalid()
        return ""
    except (OSError, ValueError, RecursionError):
        if verified_root:
            _run_invalid()
        return ""
    for slug in sorted(reg):  # sorted: two entries naming one root pick the same one
        entry = reg[slug]
        root = entry.get("root") if isinstance(entry, dict) else None
        if isinstance(root, str) and root and os.path.realpath(root) == main:
            return slug
    return ""

def _take_projects_section(user, user_path, shown):
    # Consume the user file's top-level `projects` key and keep, in
    # _USER_PROJECT, the section for this checkout's slug. The key goes either
    # way: it names a layer, not a value, so it never reaches the resolved
    # config or --dump. The section is guarded exactly like the user layer it
    # sits in (secret shapes, repo-only keys, a non-mapping agents block), and
    # every message names the path the user wrote. Read one level deep only: a
    # `projects` inside the section is not a third level.
    global _USER_PROJECT, _USER_PROJECT_KEY
    if "projects" not in user:
        return
    section = user.pop("projects")
    if section is None:
        return
    if not isinstance(section, dict):
        _warn("user-level config %s: projects must be a mapping of \"owner/repo\" "
              "slugs -- ignoring it" % shown)
        return
    slug = _checkout_slug(user_path) if _PIN_SLUG is None else _PIN_SLUG
    if not slug or slug not in section:
        return
    body = section[slug]
    if not isinstance(body, dict):
        _warn("user-level config %s: projects.%s must be a mapping -- ignoring it"
              % (shown, repr(slug)[:60]))
        return
    # repr(slug): a key from the file can never carry a newline or a control
    # sequence into a message. `label` is the section's own path, in the two
    # shapes the guards print it in.
    label = "%s: projects.%s" % (shown, repr(slug)[:60])
    body = _drop_secret_shaped(body, "user-level config %s" % label)
    body = _drop_repo_only(_check_agents(body, "user-level config %s" % label), [], label)
    body = _drop_user_only(body, "user-level config %s" % label)
    if "projects" in body:
        _warn("user-level config %s: projects is read one level deep only -- "
              "ignoring it" % label)
        body = {k: v for k, v in body.items() if k != "projects"}
    if body:
        _USER_PROJECT = body
        _USER_PROJECT_KEY = "projects.%s" % slug

def _load_user_layer(user_path, project_path):
    if not user_path:
        return {}
    try:
        if project_path and os.path.realpath(user_path) == os.path.realpath(project_path):
            return {}  # the project file IS the user-level file: one layer only
    except Exception:
        pass
    # repr() of every name below: a key or path from the file can never carry
    # a newline or terminal control sequence into the message.
    shown = repr(user_path)
    # Trust check (#443): this file drives hooks.* and notifications.cmd, which
    # run commands, so it must be ours and not writable by anyone else. A file
    # that fails is refused with one line and read as absent: every key falls
    # back to the repo file or the defaults, never a crash.
    try:
        problem = trust_problem(os.geteuid(), "config-file", user_path)
    except NameError:
        problem = ("the trust check is not installed (pipeline-secrets.sh is missing)",
                   "reinstall Talos")
    except Exception as e:
        problem = ("the trust check failed (%s)" % type(e).__name__, "check the file")
    if problem:
        _warn("refusing global config %s: %s; %s -- using defaults" % (shown, problem[0], problem[1]))
        return {}
    try:
        raw = _parse_cfg_file(user_path)
    except Exception as e:
        # Type name only: a parser's message may echo file content.
        _LOAD_ERRORS.append("user")
        _warn("user-level config %s unreadable or malformed (%s) -- ignoring it"
              % (shown, type(e).__name__))
        return {}
    if raw is None:
        _warn("user-level config %s is empty -- ignoring it" % shown)
        return {}
    if not isinstance(raw, dict):
        _warn("user-level config %s must be a mapping -- ignoring it" % shown)
        return {}
    # Scanned first: it bounds the walk of a deeply nested file, which the
    # recursive drops below would otherwise follow (#444).
    raw = _drop_secret_shaped(raw, "user-level config %s" % shown)
    raw = _drop_repo_only(_check_agents(raw, "user-level config %s" % shown), [], shown)
    _take_projects_section(raw, user_path, shown)
    return raw

# ── A profile's model from a gateway (#1216) ─────────────────────────────────
# agents.model_from names an OpenAI-compatible /v1/models URL that
# pipeline-agent.sh reads at stage start. A committed repo config must not make
# that fetch reach any host it likes, so every model_from in the merged config
# (the base agents.* and every profile, whatever is active) must be http/https,
# carry no userinfo, and name a loopback host (localhost, 127.0.0.0/8, ::1) or a
# host in agents.model_from_allow. The allow-list is honoured from the user-level
# file only (its top level and its projects.<slug> section): a copy in the repo
# file, top level or in a profile, is dropped with one note. Anything else stops
# the load like an unknown profile: reason=model-from-refused, exit 4.
def _drop_repo_model_from_allow(project, what):
    agents = project.get("agents")
    if not isinstance(agents, dict):
        return project
    agents = dict(agents)
    if "model_from_allow" in agents:
        del agents["model_from_allow"]
        _warn("%s: ignoring agents.model_from_allow (honoured from the user-level "
              "file only)" % what)
    profs = agents.get("profiles")
    if isinstance(profs, dict):
        profs = dict(profs)
        for n, prof in profs.items():
            if isinstance(prof, dict) and "model_from_allow" in prof:
                profs[n] = {k: v for k, v in prof.items() if k != "model_from_allow"}
                _warn("%s: ignoring agents.profiles.%s.model_from_allow (honoured from "
                      "the user-level file only)" % (what, repr(n)[:40]))
        agents["profiles"] = profs
    out = dict(project)
    out["agents"] = agents
    return out

# A key of scope "user" (#1296, dashboard.port) is one choice per machine: it is
# honoured from the top level of the user-level file only, and a copy in the repo
# file or in a projects.<slug> section is dropped with one note. A deeper key
# (dashboard.remote.port) goes with its section's own row (dashboard.remote).
def _drop_user_only(obj, what):
    for key, scope, _var in _CFG_TABLE:
        if scope != "user" or key.count(".") != 1:
            continue
        section, leaf = key.split(".")
        body = obj.get(section)
        if isinstance(body, dict) and leaf in body:
            obj = dict(obj)
            obj[section] = {k: v for k, v in body.items() if k != leaf}
            _warn("%s: ignoring key '%s' (honoured from the user-level file's top "
                  "level only)" % (what, key))
    return obj

def _model_from_problem(url, allow):
    """'' when url may be fetched, else the why= token."""
    import ipaddress
    from urllib.parse import urlsplit
    if not isinstance(url, str):
        return "scheme"
    try:
        p = urlsplit(url)
        host = p.hostname or ""
    except ValueError:
        return "host-not-allowed"
    if p.scheme.lower() not in ("http", "https"):
        return "scheme"
    if "@" in p.netloc:
        return "userinfo"
    host = host.lower()
    if host == "localhost":
        return ""
    try:
        if ipaddress.ip_address(host).is_loopback:
            return ""
    except ValueError:
        pass
    if host and host in allow:
        return ""
    return "host-not-allowed"

def _model_from_validate(merged, user_only):
    ua = user_only.get("agents") if isinstance(user_only.get("agents"), dict) else {}
    allow = ua.get("model_from_allow")
    allow = set(h.strip().lower() for h in allow if isinstance(h, str) and h.strip()) \
        if isinstance(allow, list) else set()
    agents = merged.get("agents") if isinstance(merged.get("agents"), dict) else {}
    sites = [("agents.model_from", agents.get("model_from"))]
    profs = agents.get("profiles") if isinstance(agents.get("profiles"), dict) else {}
    for n in profs:
        if isinstance(profs[n], dict):
            sites.append(("agents.profiles.%s.model_from" % n, profs[n].get("model_from")))
    for key, url in sites:
        if url is None or (isinstance(url, str) and not url.strip()):
            continue
        why = _model_from_problem(url, allow)
        if why:
            _profile_fail("reason=model-from-refused key=%s why=%s"
                          % (re.sub(r"[^A-Za-z0-9._-]", "?", key)[:80], why))

def _deep_merge(base, over):
    out = dict(base)
    for k, v in over.items():
        if v is None and k in out:
            continue  # an empty project leaf does not erase the user-level one
        if isinstance(v, dict) and isinstance(out.get(k), dict):
            out[k] = _deep_merge(out[k], v)
        else:
            out[k] = v
    return out

def _file_layers(project_path, user_path):
    project = {}
    if project_path:
        try:
            project = _parse_cfg_file(project_path)
            if not isinstance(project, dict):
                _LOAD_ERRORS.append("project")
        except Exception:
            # Unparseable project config: treated as absent (the warning is
            # emitted once in-process by pipeline-vcs.sh at startup). Every
            # key falls back to the user-level layer or the caller default.
            project = {}
            _LOAD_ERRORS.append("project")
    if not isinstance(project, dict):
        project = {}
    project = _drop_secret_shaped(project, "config %s" % repr(project_path))
    project = _check_agents(project, "config %s" % repr(project_path))
    # agents.model_from_allow is the user's own list (#1216): never the repo's.
    project = _drop_repo_model_from_allow(project, "config %s" % repr(project_path))
    project = _drop_user_only(project, "config %s" % repr(project_path))
    # The per-project layer lives in the user file only (#1209); a `projects`
    # key here names nothing and is dropped with it, so it cannot leak into the
    # resolved config or the dump.
    project.pop("projects", None)
    return project, _load_user_layer(user_path, project_path)

_RUN_ACTIVE = _RUN_REQUESTED = ""
_RUN_USER_SOURCE = None
_RUN_PUBLISH = False

def load_layers(project_path, user_path, env=True):
    global _USER_PROJECT, _USER_PROJECT_KEY, _RUN_ACTIVE, _RUN_USER_SOURCE, _RUN_REQUESTED
    global _RUN_PUBLISH
    _USER_PROJECT, _USER_PROJECT_KEY = {}, ""
    if os.environ.get("TALOS_RUN_DIGEST") or os.environ.get("TALOS_RUN_SETTINGS"):
        pin = _read_run()
        project, user, _USER_PROJECT = pin["layers"]
        _USER_PROJECT_KEY, _RUN_ACTIVE = pin["project_key"], pin["active"]
        _RUN_USER_SOURCE = pin["user_source"]
        _RUN_REQUESTED = pin["requested"]
        _RUN_PUBLISH = pin["publish"]
    else:
        project, user = _file_layers(project_path, user_path)
    # default < global < repo < projects[slug] < env (#1209): the user file's
    # section for this checkout sits above the repo file, and _apply_env below
    # still sits above everything.
    merged = _deep_merge(_deep_merge(user, project), _USER_PROJECT)
    if not env:
        return project, user, merged
    _model_from_validate(merged, _deep_merge(user, _USER_PROJECT))
    merged = _apply_env(_apply_profile(merged))
    # After env, so the cap is the last word on concurrency: no env override of
    # issues.max_parallel exists, and a profile that caps is a deliberate limit.
    merged = _apply_profile_max_parallel(merged)
    if _PROFILE.get("active"):
        merged["agents"]["profile"] = _PROFILE["active"]
    return project, user, merged
PYLOADER

# The loader source handed to python: the table's scope/env rows as _CFG_TABLE,
# then the loader itself. Every python3 call below passes this, never
# $_CFG_LOADER_PY alone.
#
# The global file's trust check (#443) is the python function trust_problem from
# pipeline-secrets.sh (_TALOS_TRUST_LIB), prepended here so the loader and the
# .env check share one definition. Without that file the function is undefined
# and _load_user_layer refuses the global file (fail closed).
# shellcheck disable=SC1091
[ -f "$_CFG_SELF_DIR/pipeline-secrets.sh" ] && . "$_CFG_SELF_DIR/pipeline-secrets.sh"
#
# The secret-shape list (#444) is pipeline-secret-shapes.py, read here into
# _CFG_SHAPES_PY (a builtin read, no fork) and prepended too, so the loader scans
# both layers in the process that already parses them: no extra python3 spawn.
# Without the file secret_shape is undefined and the loader says so once.
_CFG_SHAPES_PY=""
if [ -r "$_CFG_SELF_DIR/pipeline-secret-shapes.py" ]; then
  read -r -d '' _CFG_SHAPES_PY < "$_CFG_SELF_DIR/pipeline-secret-shapes.py" || true
fi
# The harness the run is orchestrated from (#539): TALOS_HARNESS (a declared
# name; `claude` and `claudecode` are spellings of claude-code) wins over
# detection (CLAUDECODE=1 -> claude-code), else unknown. Prints `<name> <origin>`,
# origin env | detected | none. A TALOS_HARNESS that is not a name
# ([a-z0-9][a-z0-9._-]{0,31}) is ignored with one stderr line. Pure shell, no
# python3; the loader gets the answer as _HARNESS.
_cfg_harness() {
  local _h
  if [ -n "${TALOS_HARNESS:-}" ]; then
    _h="$(printf '%s' "$TALOS_HARNESS" | tr '[:upper:]' '[:lower:]')"
    case "$_h" in
      claude | claudecode | claude-code) printf 'claude-code env'; return 0 ;;
      *[!a-z0-9._-]* | [!a-z0-9]*) _h="" ;;
    esac
    if [ -n "$_h" ] && [ "${#_h}" -le 32 ]; then
      printf '%s env' "$_h"
      return 0
    fi
    echo "pipeline-config: [warn] TALOS_HARNESS is not a harness name (1-32 of a-z 0-9 . _ -) -- ignoring it" >&2
  fi
  if [ "${CLAUDECODE:-}" = "1" ]; then printf 'claude-code detected'; else printf 'unknown none'; fi
}
_cfg_loader_src() {
  local _hn _ho
  read -r _hn _ho <<EOF
$(_cfg_harness)
EOF
  # _AGENT_SH: pipeline-agent.sh, whose --down-rows is the providers.json reader
  # (a path holding a newline is not passed: the lookup is then skipped).
  local _as="$_CFG_SELF_DIR/pipeline-agent.sh"
  case "$_as" in *$'\n'*) _as="" ;; esac
  _as="${_as//\\/\\\\}"; _as="${_as//\"/\\\"}"
  printf '_CFG_TABLE = %s\n_HARNESS = ("%s", "%s")\n_AGENT_SH = "%s"\n%s\n%s\n%s' "$(_talos_scope_env_json)" "$_hn" "$_ho" "$_as" "${_TALOS_TRUST_LIB:-}" "$_CFG_SHAPES_PY" "$_CFG_LOADER_PY"
  if [ -n "${_CFG_RUN_PY:-}" ]; then printf '\n%s' "$_CFG_RUN_PY"; fi
}

# ── Runner-failover validators (#418) ────────────────────────────────────────
# One snippet exec()'d by the resolver. _validate_fallback_key(key, value) returns
# the value, or None after one stderr warning (callers read None as absent).
#   agents.fallback, agents.roles.<role>.fallback: a list of 1-5 runner ids, no
#     duplicates inside the list. "Not the primary" depends on the role, so
#     pipeline-agent.sh checks that at resolve time.
#   agents.provider_down_s: an integer 60-86400; the default (900) is the
#     caller's.
# _FALLBACK_RUNNERS restates TALOS_RUNNERS (scripts/pipeline-contract.sh);
# tests/test-runner-failover.sh asserts the two sets are equal.
read -r -d '' _CFG_FALLBACK_PY <<'PYFALLBACK' || true
import re

_FALLBACK_RUNNERS = ("claude", "pi", "codex", "gemini", "antigravity", "custom")

def _fb_reject(key, want, value):
    shown = repr(value)
    if len(shown) > 80:
        shown = shown[:77] + "..."
    sys.stderr.write(
        "pipeline-config: %s must be %s -- got: %s -- ignoring it\n"
        % (key, want, shown)
    )
    return None

def _is_fallback_key(key):
    parts = key.split(".")
    return key == "agents.fallback" or (
        len(parts) == 4 and parts[:2] == ["agents", "roles"] and parts[3] == "fallback")

def _validate_fallback_key(key, value):
    if value is None:
        return value
    if key == "agents.provider_down_s":
        iv = None
        if isinstance(value, bool):
            pass
        elif isinstance(value, int):
            iv = value
        elif isinstance(value, str) and re.fullmatch(r"[0-9]{1,6}", value):
            iv = int(value)
        if iv is None or not 60 <= iv <= 86400:
            return _fb_reject(key, "an integer from 60 to 86400 (seconds)", value)
        return iv
    if not _is_fallback_key(key):
        return value
    if not (isinstance(value, list) and 1 <= len(value) <= 5
            and all(isinstance(x, str) and (x in _FALLBACK_RUNNERS or x in _PROFILE_NAMES) for x in value)
            and len(set(value)) == len(value)):
        return _fb_reject(
            key, "a list of 1-5 distinct runners from " + "|".join(_FALLBACK_RUNNERS) + " or profile names",
            value)
    return value

def _fallback_apply(flat):
    for _fb_key in [k for k in flat if _is_fallback_key(k) or k == "agents.provider_down_s"]:
        _fb_val = _validate_fallback_key(_fb_key, flat[_fb_key])
        if _fb_val is None:
            del flat[_fb_key]
        else:
            flat[_fb_key] = _fb_val
PYFALLBACK

# ── Integer-key validator (#440, part of #437) ───────────────────────────────
# Same shape as the snippets above: one definition exec()'d by the resolver. Every int row of the table is either
# listed in _INT_KEYS (unit, lowest, highest accepted value) or has its own
# validator above (limits.tokens_per_issue, agents.provider_down_s), or is left to a consumer that already refuses or
# falls back with its own message (issues.max_parallel, #120; limits.max_retries,
# #194). tests/test-config-int-validators.sh checks that split row by row.
# _validate_int_key(key, value) -> the value as an int, or None after one stderr
# warning (callers read None as absent, so the table default applies).
# Accepted: an int, a whole float (12.0) or a string of digits; never a bool.
# Negative numbers, "abc", 1.5, and values above the key's highest are rejected.
read -r -d '' _CFG_INT_PY <<'PYINT' || true
import math
import re

_INT_KEYS = {
    "verify.timeout_ms": ("milliseconds", 1, 86400000),
    "verify.ci_wait_s": ("seconds", 1, 86400),
    "hooks.timeout_s": ("seconds", 1, 86400),
    "notifications.cmd_timeout_s": ("seconds", 1, 86400),
    "notifications.buzz_timeout_s": ("seconds", 1, 3600),
    "limits.max_fix_attempts": ("attempts", 1, 100),
    "limits.max_total_dispatches": ("dispatches", 1, 1000),
    "limits.same_area_rounds": ("rounds", 1, 100),
    "execution.worktree_warn_threshold": ("worktrees", 0, 10000),
    "execution.context_budget_tokens": ("tokens", 0, 100000000),
    "board.project_number": ("project number", 1, 2147483647),
    "agents.stage_timeout_s": ("seconds", 60, 86400),
    "agents.context_window": ("tokens", 1024, 100000000),
    "verify.e2e_artifacts.max_files": ("files", 1, 1000),
    "verify.e2e_artifacts.max_mb": ("megabytes", 1, 10240),
    "verify.walk.max_mb": ("megabytes", 1, 10240),
    "dashboard.port": ("port", 1024, 65535),
    "run.max_lanes": ("lanes", 1, 1000),
    "retro.every_merges": ("merges", 1, 100000),
}

def _int_spec(key):
    # agents.roles.<role>.stage_timeout_s (#540) and
    # agents.roles.<role>.context_window (#1225) are bounded like their global keys.
    parts = key.split(".")
    if len(parts) == 4 and parts[:2] == ["agents", "roles"]:
        if parts[3] == "stage_timeout_s":
            return _INT_KEYS["agents.stage_timeout_s"]
        if parts[3] == "context_window":
            return _INT_KEYS["agents.context_window"]
    return _INT_KEYS.get(key)

def _validate_int_key(key, value):
    spec = _int_spec(key)
    if spec is None or value is None:
        return value
    unit, lo, hi = spec
    iv = None
    if isinstance(value, bool):
        pass
    elif isinstance(value, int):
        iv = value
    elif isinstance(value, float):
        if math.isfinite(value) and value == int(value):
            iv = int(value)
    elif isinstance(value, str) and re.fullmatch(r"\s*[0-9]{1,18}\s*", value):
        iv = int(value)
    if iv is not None and lo <= iv <= hi:
        return iv
    what = "a positive integer" if lo >= 1 else "a non-negative integer"
    if iv is not None and iv > hi:
        sys.stderr.write(
            "pipeline-config: %s must be at most %d (%s) -- got: %r -- using default\n"
            % (key, hi, unit, value))
    else:
        sys.stderr.write(
            "pipeline-config: %s must be %s (%s) -- got: %r -- using default\n"
            % (key, what, unit, value))
    return None

def _int_apply(flat):
    for _int_key in [k for k in flat if _int_spec(k) is not None]:
        if _int_key in flat:
            _validated = _validate_int_key(_int_key, flat[_int_key])
            if _validated is None:
                # Same as an absent key: the caller gets the table default.
                del flat[_int_key]
            else:
                flat[_int_key] = _validated
PYINT

# ── --show (#442, part of #437) ───────────────────────────────────────────────
# One line per key, `key<TAB>value<TAB>layer`: every key of the table (a "*" row
# only for the keys that are present) and any unknown key present, with the layer
# that decided it. One python3 spawn does the loading and the layering; the shell
# only decides whether an `env:NAME` reference resolves (the lookup a webhook
# send makes, from pipeline-secrets.sh) and never holds, or prints, the value.
# Handed to python3 as argv, like the loader and the validators above.
read -r -d '' _CFG_SHOW_PY <<'PYSHOW' || true
import os
import re
import sys
exec(sys.argv[4])
_prefix = sys.argv[5]
_origin_only = sys.argv[6] == "1"
_with_profiles = sys.argv[7] == "1"

# The table rows: key, type, default, derived, env, scope.
_rows = [f for f in (ln.split("\t") for ln in sys.argv[3].split("\n"))
         if len(f) == 6 and f[0]]
_project, _user, _merged = load_layers(sys.argv[1], sys.argv[2])
_env_keys = set(k for k, _scope, var in _CFG_TABLE
                if var != "-" and "*" not in k and os.environ.get(var))

# Every leaf the merged config holds. A mapping with no leaf (an `{}` left by
# the repo-only drop, or written empty) has nothing in it, so it is not "set".
_present = {}
def _leaves(obj, path):
    if isinstance(obj, dict):
        for k, v in obj.items():
            _leaves(v, path + (k,))
    elif obj is not None:
        _present[".".join(str(p) for p in path)] = (path, obj)
_leaves(_merged, ())
_parents = set()
for _d in _present:
    _parts = _d.split(".")
    for _i in range(1, len(_parts)):
        _parents.add(".".join(_parts[:_i]))

def _matches(tmpl, parts):
    return len(tmpl) == len(parts) and all(t == "*" or t == p for t, p in zip(tmpl, parts))

# Listing order: the table's, a "*" row expanded to the present keys under it,
# then the unknown keys. A key that is the parent of a present key (the bare
# `verify` row of a verify: mapping) is not listed as a value of its own.
_order = []   # (dotted key, table row or None)
_seen = set()
for _row in _rows:
    _key = _row[0]
    if "*" in _key:
        for _d in sorted(_present):
            if _d not in _seen and _matches(_key.split("."), _d.split(".")):
                _seen.add(_d)
                _order.append((_d, _row))
    elif _key not in _seen and _key not in _parents:
        _seen.add(_key)
        _order.append((_key, _row))
for _d in sorted(_present):
    if _d not in _seen and not _is_note(_d.split(".")[-1]):
        _order.append((_d, None))

def _walk(obj, path):
    for p in path:
        if isinstance(obj, dict) and p in obj:
            obj = obj[p]
        else:
            return None
    return obj

def _layer(dotted, path):
    if dotted in _env_keys:
        return "env"
    # An issues.max_parallel the active profile lowered (#1316) is credited to
    # that profile, in the layer that holds its cap key. The settings page reads
    # these three names and labels them "global / project / user file (profile
    # <name>)"; the key has no env override, so env can never compete with it.
    if dotted == "issues.max_parallel" and _PROFILE.get("max_parallel_capped"):
        _cappath = ("agents", "profiles", _PROFILE["active"], "max_parallel")
        if _walk(_USER_PROJECT, _cappath) is not None:
            return "user-project-profile:%s" % _PROFILE["active"]
        if _walk(_project, _cappath) is not None:
            return "project-profile:%s" % _PROFILE["active"]
        if _walk(_user, _cappath) is not None:
            return "profile:%s" % _PROFILE["active"]
    # A key decided by the active profile (#539) is in the layer that defines
    # the profile (the per-project section over project over user-level), ahead
    # of the base key it replaced.
    if _PROFILE.get("active") and path[:1] == ("agents",) and dotted != "agents.profile":
        _ppath = ("agents", "profiles", _PROFILE["active"]) + tuple(path[1:])
        if _walk(_USER_PROJECT, _ppath) is not None:
            return "user-project"
        if _walk(_project, _ppath) is not None:
            return "repo"
        if _walk(_user, _ppath) is not None:
            return "global"
    # The user file's section for this checkout (#1209) sits above the repo
    # file, so it is asked before it.
    if _walk(_USER_PROJECT, path) is not None:
        return "user-project"
    if _walk(_project, path) is not None:
        return "repo"
    if _walk(_user, path) is not None:
        return "global"
    return "default"

_CTRL = re.compile("[\x00-\x1f\x7f-\x9f\u202a-\u202e\u2066-\u2069]")
_ESC = {"\t": "\\t", "\n": "\\n", "\r": "\\r"}
def _esc(text):
    # Config text is untrusted: a control character cannot forge a row or drive
    # the terminal, and a Unicode bidi override (U+202A-202E, U+2066-2069) cannot
    # reorder what a person reads. (A backslash is left alone, so a list's `\n`
    # joiner and a newline inside an item read the same; the output is for people.)
    return _CTRL.sub(lambda m: _ESC.get(m.group(0), ("\\x%02x" if ord(m.group(0)) < 256 else "\\u%04x") % ord(m.group(0))), text)

def _scalar(v):
    return ("true" if v else "false") if isinstance(v, bool) else str(v)

_REF = re.compile(r"env:[A-Za-z_][A-Za-z0-9_]*\Z")
_SECRETISH = re.compile(r"token|secret|passw|webhook|api_?key|bot_?key|credential|private", re.I)
def _nested_secretish(x):
    if isinstance(x, dict):
        return any(_SECRETISH.search(str(k)) or _nested_secretish(v) for k, v in x.items())
    if isinstance(x, list):
        return any(_nested_secretish(v) for v in x)
    return False

def _shown(typ, dotted, value):
    # The one place a value becomes text. A secret-typed key, an unknown key whose
    # name reads like a secret, and anything starting `env:` never print a value:
    # a well-formed reference prints as itself (the shell adds set|unset),
    # everything else as <masked>. A literal pasted in place of a reference lands
    # here, which is why the check is on the key's type, not on the value's shape.
    items = value if isinstance(value, list) else [value]
    texts = [_scalar(x) for x in items]
    secret = typ == "secret" or (typ is None and _SECRETISH.search(dotted))
    # A mapping inside a list is printed by str(): its own keys decide, so a
    # `token:` item under a harmless-sounding key cannot print in full.
    secret = secret or any(_nested_secretish(x) for x in items)
    if secret or any(t.startswith("env:") for t in texts):
        if isinstance(value, str) and _REF.match(value):
            return value
        return "<masked>"
    return "\\n".join(_esc(t) for t in texts)

out = sys.stdout.buffer
for _dotted, _row in _order:
    if not _dotted.startswith(_prefix):
        continue
    if _dotted in _present:
        _path, _value = _present[_dotted]
        _lay = _layer(_dotted, _path)
        _text = _shown(_row[1] if _row else None, _dotted, _value)
    else:
        _lay = "default"
        _text = _esc(_row[2])
    _line = _esc(_dotted) + "\t" + (_lay if _origin_only else _text + "\t" + _lay) + "\n"
    out.write(_line.encode("utf-8", "replace"))
# --profiles: the loader's own merged profile names, as one sources.* row, so a
# caller that needs both the map and the names makes one call, not two (#1339).
# Only the unfiltered call carries it, and an empty list prints no row.
if _with_profiles and not _prefix and _PROFILE.get("names"):
    _names = _esc(",".join(_PROFILE["names"]))
    _line = "sources.profiles\t" + ("profile" if _origin_only else _names + "\tprofile") + "\n"
    out.write(_line.encode("utf-8", "replace"))
PYSHOW

# ── SOURCES helpers (#526) ─────────────────────────────────────────────────
# What one --dump answers about "where is talos configured": sources.project,
# sources.global, sources.env_keys (the set env-override variable NAMES) and
# sources.secrets_path (the ~/.talos/.env store, named even when absent).
_cfg_secrets_path() {
  local _dir
  _dir="$(_cfg_user_dir)"
  [ -n "$_dir" ] || return 0
  printf '%s' "$_dir/.env"
}

# The table's env-override variable NAMES that are set and not empty right
# now, space-joined. Same table walk as _talos_env_dump in pipeline-defaults.sh,
# collecting names instead of values.
_cfg_env_keys_set() {
  local _row _f _env _out=""
  _talos_defaults_split
  for _row in ${_TD_ROWS[@]+"${_TD_ROWS[@]}"}; do
    _f="${_row#*$'\t'}"
    _f="${_f#*$'\t'}"; _f="${_f#*$'\t'}"; _f="${_f#*$'\t'}"
    _env="${_f%%$'\t'*}"
    if [ "$_env" != "-" ] && [ -n "${!_env:-}" ]; then _out="$_out $_env"; fi
  done
  printf '%s' "${_out# }"
}

# ── The resolver: --dump and a single-key read ───────────────────────────────
# One python3 program, one code path: it loads the layers, warns about unknown
# keys, then either dumps every resolved key (mode dump) or resolves the one
# key asked for (mode key). Both modes call the same validators and the same
# derived-default helpers, so a lookup against the dump (what cfg() in
# pipeline-cfg-cache.sh answers from) is byte-identical to a direct read.
# argv: mode, project cfg, user cfg, known-keys JSON, loader, fallback
# validators, int validators, then for dump: env keys set, secrets path; for
# key: key, default, "1" when there is no default to fall back to.
read -r -d '' _CFG_READ_PY <<'PYREAD' || true
import sys

mode = sys.argv[1]
exec(sys.argv[5])
exec(sys.argv[6])
exec(sys.argv[7])

def walk(obj, parts):
    for part in parts:
        if isinstance(obj, dict) and part in obj:
            obj = obj[part]
        else:
            return None
    return obj

# Merged project-over-user-level config (see the shared loader above). An
# unparseable project file is treated as absent: every key falls back to the
# user-level layer or its caller-supplied default.
_project_cfg, _user_cfg, cfg = load_layers(sys.argv[2], sys.argv[3])

# ── Unknown-key warning (#176) ──────────────────────────────────────────────
# Runs against the config exactly as parsed, before any derived key is
# synthesized, so only keys the user actually wrote are flagged.
import difflib
import json
import os

_KNOWN_CONFIG_KEYS = json.loads(sys.argv[4])

def _present_leaf_keys(obj, prefix, out):
    if isinstance(obj, dict):
        for k, v in obj.items():
            _present_leaf_keys(v, "%s.%s" % (prefix, k) if prefix else k, out)
    elif obj is not None:
        out.append(prefix)

def _key_matches(parts, template_parts):
    return len(parts) == len(template_parts) and all(
        t == "*" or t == p for t, p in zip(template_parts, parts)
    )

def _key_is_known(parts, templates):
    """Whether these segments name a key the table knows, including two
    structural exceptions: agents.profiles.<name>.<rest> holds any agents.<rest>
    key (#539), but a profile cannot select or define profiles; and
    agents.profiles.<name>.max_parallel (#1316) is a profile-only key, with no
    agents.* counterpart -- exactly that shape, so anything nested under it stays
    unknown."""
    if any(_key_matches(parts, t) for t in templates):
        return True
    if (len(parts) == 4 and parts[:2] == ["agents", "profiles"]
            and parts[3] == "max_parallel"):
        return True
    return (len(parts) >= 4 and parts[:2] == ["agents", "profiles"]
            and parts[3] not in ("profile", "profiles")
            and any(_key_matches(["agents"] + parts[3:], t) for t in templates))

def _warn_unknown(display, parts, templates):
    # `display` is the path as the user wrote it, `parts` the key to suggest a
    # correction for: a key inside projects.<slug> is named by its whole path
    # but is a plain config key, so it is matched against the plain names.
    candidates = []
    for t in templates:
        if len(t) == len(parts):
            candidates.append(".".join(tp if tp != "*" else p for tp, p in zip(t, parts)))
        else:
            candidates.append(".".join(t))
    match = difflib.get_close_matches(".".join(parts), candidates, n=1, cutoff=0.6)
    if match:
        sys.stderr.write(
            "pipeline-config: [warn] unknown config key %r "
            "(did you mean %r?)\n" % (display, match[0])
        )
    else:
        sys.stderr.write(
            "pipeline-config: [warn] unknown config key %r\n" % display
        )

def _warn_unknown_keys(cfg_obj):
    if os.environ.get("TALOS_CONFIG_STRICT_KEYS", "1") == "0":
        return
    if not isinstance(cfg_obj, dict) or not _KNOWN_CONFIG_KEYS:
        return
    present = []
    _present_leaf_keys(cfg_obj, "", present)
    templates = [t.split(".") for t in _KNOWN_CONFIG_KEYS]
    for key in present:
        if _is_note(key.split(".")[-1]):
            continue
        parts = key.split(".")
        # `projects` is structural (#1209): load_layers consumes the key out of
        # the user file, and the section it selected is checked below under the
        # path it was written at.
        if parts[0] == "projects":
            continue
        # A leaf the per-project section set is warned about below, under the
        # path the user wrote: once, not twice (#1209).
        if _USER_PROJECT and walk(_USER_PROJECT, parts) is not None:
            continue
        if _key_is_known(parts, templates):
            continue
        _warn_unknown(key, parts, templates)
    # The section this checkout's slug selected: its keys are ordinary config
    # keys, so they are checked against the same templates and named by the path
    # the user wrote, not by the merged key they decided (#1209).
    section = []
    if _USER_PROJECT:
        _present_leaf_keys(_USER_PROJECT, "", section)
    for key in section:
        parts = key.split(".")
        if _is_note(parts[-1]) or _key_is_known(parts, templates):
            continue
        _warn_unknown("%s.%s" % (_USER_PROJECT_KEY, key), parts, templates)

try:
    _warn_unknown_keys(cfg)
except Exception as _e:
    # The check must never take stdout down with it: a crash here would abort
    # the process before any value is printed, breaking every caller's lookup,
    # not just the warning. Fail loud, then continue.
    sys.stderr.write(
        "pipeline-config: [warn] unknown-key check unavailable: %s\n" % _e
    )

# ── Validators and derived defaults, shared by both modes ───────────────────

# verify.qa_mode: "ci" when merge.required_checks is a non-empty list (CI is
# already the suite oracle), "local" otherwise; an explicit value wins --
# EXCEPT "ci" with an empty/absent merge.required_checks, a fail-open trap (QA
# would pass vacuously with nothing to poll). That resolves to "local" with
# one stderr warning, whether the "ci" was derived or written.
def _qa_mode(value):
    required_checks = walk(cfg, ["merge", "required_checks"])
    has_required_checks = isinstance(required_checks, list) and len(required_checks) > 0
    if value is None:
        value = "ci" if has_required_checks else "local"
    if value == "ci" and not has_required_checks:
        sys.stderr.write(
            "pipeline-config: verify.qa_mode=ci with empty/absent "
            "merge.required_checks -- resolving to 'local' (ci mode would "
            "pass QA vacuously with no required checks to poll)\n"
        )
        value = "local"
    return value

# limits.tokens_per_issue / limits.warn_at / spend.comment (#378): the
# per-issue spend guard. Same fail-closed-to-absent shape as _validate_int_key
# (an invalid value warns once and returns None, so the caller's default
# applies), but none fits it: 0 is the silent "guard off" value for
# tokens_per_issue, warn_at is a decimal in (0, 1], spend.comment a strict bool.
def _validate_spend_key(key, value):
    if value is None:
        return value
    if key == "limits.tokens_per_issue":
        try:
            if isinstance(value, bool) or (isinstance(value, float) and value != int(value)):
                raise ValueError
            iv = int(value)
            if iv == 0:
                return None  # explicit off: silent, same as unset
            if iv < 0:
                raise ValueError
            return iv
        except (TypeError, ValueError, OverflowError):
            sys.stderr.write(
                "pipeline-config: %s must be a positive integer (tokens) -- "
                "got: %r -- treating the guard as off\n" % (key, value)
            )
            return None
    if key == "limits.warn_at":
        try:
            if isinstance(value, bool):
                raise ValueError
            fv = float(value)
            if not (0 < fv <= 1):  # also rejects nan; inf is > 1
                raise ValueError
            return fv
        except (TypeError, ValueError, OverflowError):
            sys.stderr.write(
                "pipeline-config: %s must be a number greater than 0 and at "
                "most 1 -- got: %r -- using default\n" % (key, value)
            )
            return None
    if key == "spend.comment":
        if not isinstance(value, bool):
            sys.stderr.write(
                "pipeline-config: %s must be true or false -- got: %r -- "
                "using default\n" % (key, value)
            )
            return None
        return value
    return value

# agents.restamp_model / agents.roles.<role>.restamp_model (#258): role
# restamp -> global restamp -> agents.model. `own` is the value at the key being
# resolved; a re-stamp dispatch defaults to the same cheap tier as agents.model.
def _restamp_model(own):
    if own is None or own == "":
        own = walk(cfg, ["agents", "restamp_model"])
        if own is None or own == "":
            own = walk(cfg, ["agents", "model"])
    return own

# agents.effort / agents.roles.<role>.effort / agents.restamp_effort /
# agents.roles.<role>.restamp_effort (#271): reasoning-effort lever. Anything
# outside low/medium/high/max is reported on stderr and treated as absent.
# restamp_effort chains role -> global -> agents.effort; `inherit` is the next
# link (a callable, so an unused link neither runs nor warns).
_EFFORT_VALUES = ("low", "medium", "high", "max")

def _valid_effort(effort_key, effort_value):
    if effort_value is None or effort_value == "":
        return None
    if effort_value not in _EFFORT_VALUES:
        sys.stderr.write(
            "pipeline-config: %s must be one of low, medium, high, max -- "
            "got: %r -- using default\n" % (effort_key, effort_value)
        )
        return None
    return effort_value

def _restamp_effort(effort_key, own, inherit):
    return _valid_effort(effort_key, own) or inherit()

def _is_effort_key(key):
    return key == "agents.effort" or (key.startswith("agents.roles.") and key.endswith(".effort"))

def _apply_effort(flat):
    for _ekey in [k for k in list(flat.keys()) if _is_effort_key(k)]:
        _evalue = _valid_effort(_ekey, flat[_ekey])
        if _evalue is None:
            del flat[_ekey]
        else:
            flat[_ekey] = _evalue

# verify.dev_tests (#832): a list of non-empty command strings. Anything else
# warns once on stderr and reads as empty, so the developer's set is today's.
def _validate_dev_tests(key, value):
    if key != "verify.dev_tests" or value is None:
        return value
    if isinstance(value, list) and all(isinstance(v, str) and v.strip() for v in value):
        return value
    sys.stderr.write(
        "pipeline-config: verify.dev_tests must be a list of non-empty command "
        "strings -- got: %r -- reading it as empty\n" % (value,)
    )
    return None

# tests.e2e_journeys (#1304): a list of repo-relative spec paths. Anything else
# is refused whole with one warning and reads as unset: the prompts then behave
# as with no journeys declared.
def _validate_journeys(key, value):
    if key != "tests.e2e_journeys" or value is None:
        return value
    import re
    if isinstance(value, list) and all(
            isinstance(v, str) and re.fullmatch(r"[A-Za-z0-9_./()\[\]-]+", v)
            and not v.startswith("/") and ".." not in v.split("/") for v in value):
        return value
    sys.stderr.write(
        "pipeline-config: tests.e2e_journeys must be a list of repo-relative spec "
        "paths -- got: %r -- reading it as unset\n" % (value,)
    )
    return None

# tests.budget.* (#1374): each rule key stands alone; an invalid value warns
# once on stderr and reads as unset.
def _validate_budget(key, value):
    if not key.startswith("tests.budget.") or value is None:
        return value
    name = key.rsplit(".", 1)[-1]
    if name == "max_test_to_prod_ratio":
        ok = (isinstance(value, (int, float)) and not isinstance(value, bool)
              and 0 <= value < float("inf"))
        want = "a number (0 turns the ratio rule off)"
    elif name == "free_test_lines":
        ok = (isinstance(value, (int, float)) and not isinstance(value, bool)
              and 0 <= value < float("inf"))
        want = "a number of lines (0 judges from the first test line)"
    elif name == "override_label":
        ok = (isinstance(value, str) and value != "" and value.strip() == value
              and "," not in value and "\n" not in value)
        want = "a label name"
    else:
        ok = isinstance(value, bool)
        want = "true or false"
    if ok:
        return value
    sys.stderr.write("pipeline-config: %s must be %s -- got: %r -- reading it as unset\n"
                     % (key, want, value))
    return None

# observers (#1341): a list of objects, each an external collector the driver
# runs around a stage (scripts/pipeline-observers.sh). An entry that cannot be
# run is dropped with one stderr line naming its key; the rest still load.
_OBS_ROLES = ("validator", "pm", "planner", "designer", "threat", "developer", "reviewer",
              "security", "adversarial", "qa", "docs")

def _validate_observers(key, value):
    if key != "observers" or value is None:
        return value
    import re
    if not isinstance(value, list):
        sys.stderr.write("pipeline-config: observers must be a list of objects -- reading it as empty\n")
        return []
    out, seen = [], set()
    for i, o in enumerate(value):
        where = "observers[%d]" % i
        if not isinstance(o, dict):
            sys.stderr.write("pipeline-config: %s must be an object -- dropped\n" % where)
            continue
        name = o.get("name")
        if not isinstance(name, str) or not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,39}", name):
            sys.stderr.write("pipeline-config: %s.name is invalid -- dropped\n" % where)
            continue
        if name in seen:
            sys.stderr.write("pipeline-config: observers '%s' is a duplicate name -- dropped\n" % name)
            continue
        stages = o.get("stages")
        if stages != "*" and not (
                isinstance(stages, list) and stages
                and all(isinstance(s, str) and s in _OBS_ROLES for s in stages)):
            sys.stderr.write("pipeline-config: observers '%s'.stages names an unknown role -- dropped\n" % name)
            continue
        if not isinstance(o.get("collect"), str) or not o["collect"].strip():
            sys.stderr.write("pipeline-config: observers '%s'.collect is required -- dropped\n" % name)
            continue
        of = o.get("on_findings")
        if of is not None and (not isinstance(of, dict) or any(
                (k != "*" and k not in _OBS_ROLES) or v not in ("fail", "warn", "attach")
                for k, v in of.items())):
            sys.stderr.write("pipeline-config: observers '%s'.on_findings is invalid -- dropped\n" % name)
            continue
        if o.get("on_error") not in (None, "fail", "warn"):
            sys.stderr.write("pipeline-config: observers '%s'.on_error is not fail or warn -- dropped\n" % name)
            continue
        t = o.get("timeout_s")
        if t is not None and (not isinstance(t, int) or isinstance(t, bool) or t <= 0):
            sys.stderr.write("pipeline-config: observers '%s'.timeout_s must be a positive integer -- using 60\n" % name)
            o = dict(o)
            o["timeout_s"] = 60
        for cmd_key in ("start", "stop"):
            if o.get(cmd_key) is not None and not isinstance(o.get(cmd_key), str):
                sys.stderr.write("pipeline-config: observers '%s'.%s must be a command string -- ignored\n" % (name, cmd_key))
                o = dict(o)
                o[cmd_key] = ""
        seen.add(name)
        out.append(o)
    return out

def _lookup(key, default, no_default):
    value = _validate_dev_tests(key, walk(cfg, key.split(".")))
    value = _validate_journeys(key, value)
    value = _validate_budget(key, value)
    value = _validate_observers(key, value)
    # "verify" is historically a flat list of shell commands; the dict form
    # (verify: {commands: [...], qa_mode: ..., ...}) reads as its commands.
    if key == "verify" and isinstance(value, dict):
        value = value.get("commands", [])
    if key == "verify.qa_mode":
        value = _qa_mode(value)
    if key == "agents.restamp_model" or (key.startswith("agents.roles.") and key.endswith(".restamp_model")):
        value = _restamp_model(value)
    def _agents_effort():
        return _valid_effort("agents.effort", walk(cfg, ["agents", "effort"]))
    def _global_restamp_effort():
        return _restamp_effort("agents.restamp_effort", walk(cfg, ["agents", "restamp_effort"]), _agents_effort)
    if _is_effort_key(key):
        value = _valid_effort(key, value)
    elif key == "agents.restamp_effort":
        value = _restamp_effort(key, value, _agents_effort)
    elif key.startswith("agents.roles.") and key.endswith(".restamp_effort"):
        value = _restamp_effort(key, value, _global_restamp_effort)
    value = _validate_int_key(key, value)
    value = _validate_spend_key(key, value)
    value = _validate_fallback_key(key, value)
    if value is None:
        if no_default:
            # No caller default and no table (pipeline-defaults.sh missing) for
            # a security-relevant key: fail closed (#440).
            sys.stderr.write(
                "pipeline-config: %s is not set in any config and pipeline-defaults.sh "
                "is missing, so its default is unknown; refusing to guess for a "
                "security-relevant key\n" % key)
            sys.exit(3)
        print(default, end="")
    elif key == "roles.required_when":
        # The whole map as JSON (#835): `required-roles` judges its shape itself.
        import json
        print(json.dumps(value, separators=(",", ":")), end="")
    elif key == "pipeline.stage_when":
        # The whole map as JSON (#1354): the flow resolver judges its shape itself.
        import json
        print(json.dumps(value, separators=(",", ":")), end="")
    elif isinstance(value, bool):
        # Python True/False to "true"/"false", so callers can do
        # [ "$(pipeline-config.sh board.enabled true)" = "true" ]
        print(str(value).lower(), end="")
    elif key == "verify.targeted_commands" and isinstance(value, list):
        # A list of objects (#716): JSON, never a Python repr, for the shell to parse.
        import json
        print(json.dumps(value), end="")
    elif key == "observers" and isinstance(value, list):
        # A list of objects (#1341): JSON, for pipeline-observers.sh to parse.
        import json
        print(json.dumps(value), end="")
    elif isinstance(value, list):
        # Lists come back newline-separated for easy shell iteration.
        print("\n".join(str(v) for v in value), end="")
    else:
        print(str(value), end="")

def _dump(env_keys, secrets_path):
    flat = {}

    def flatten(obj, prefix):
        if isinstance(obj, dict):
            for k, v in obj.items():
                flatten(v, "%s.%s" % (prefix, k) if prefix else k)
        elif obj is not None:
            flat[prefix] = obj

    flatten(cfg, "")

    _raw_verify = cfg.get("verify")
    if isinstance(_raw_verify, dict):
        flat["verify"] = _raw_verify.get("commands", [])
    flat["verify.qa_mode"] = _qa_mode(walk(cfg, ["verify", "qa_mode"]))
    if isinstance(flat.get("verify.targeted_commands"), list):
        import json
        flat["verify.targeted_commands"] = json.dumps(flat["verify.targeted_commands"])
    if "observers" in flat:
        import json
        flat["observers"] = json.dumps(_validate_observers("observers", flat["observers"]) or [])

    if "verify.dev_tests" in flat and _validate_dev_tests("verify.dev_tests", flat["verify.dev_tests"]) is None:
        del flat["verify.dev_tests"]

    # Judged on the unflattened value: a refused mapping was flattened into
    # tests.e2e_journeys.<k> pairs, and those go too.
    _journeys = walk(cfg, ["tests", "e2e_journeys"])
    if _journeys is not None and _validate_journeys("tests.e2e_journeys", _journeys) is None:
        for _jkey in [k for k in flat if (k + ".").startswith("tests.e2e_journeys.")]:
            del flat[_jkey]

    for _bname in ("max_test_to_prod_ratio", "free_test_lines", "forbid_ticket_named_files",
                   "forbid_ticket_named_funcs", "browser_specs_only_for_journeys",
                   "override_label"):
        _bkey = "tests.budget." + _bname
        if _bkey in flat and _validate_budget(_bkey, walk(cfg, _bkey.split("."))) is None:
            del flat[_bkey]

    # An invalid value warns once on stderr and is dropped: the caller then
    # gets the key's table default. The defaults are the CALLER's -- the dump
    # never injects them.
    _int_apply(flat)
    for _spend_key in ("limits.tokens_per_issue", "limits.warn_at", "spend.comment"):
        if _spend_key in flat:
            _validated = _validate_spend_key(_spend_key, flat[_spend_key])
            if _validated is None:
                del flat[_spend_key]
            else:
                flat[_spend_key] = _validated
    _fallback_apply(flat)

    # Derived restamp keys: the global one, and one for every role already
    # present under agents.roles (a role with no block resolves through a
    # direct read's identical chain, since a cache miss means "use the caller's
    # default").
    _roles_cfg = walk(cfg, ["agents", "roles"])
    _role_names = list(_roles_cfg) if isinstance(_roles_cfg, dict) else []
    _restamps = [("agents.restamp_model", walk(cfg, ["agents", "restamp_model"]))] + [
        ("agents.roles.%s.restamp_model" % r, walk(cfg, ["agents", "roles", r, "restamp_model"]))
        for r in _role_names
    ]
    for _rkey, _own in _restamps:
        _resolved = _restamp_model(_own)
        if _resolved is not None and _resolved != "":
            flat[_rkey] = _resolved
        elif _rkey in flat:
            del flat[_rkey]

    _apply_effort(flat)
    _global_restamp_effort = _restamp_effort(
        "agents.restamp_effort", walk(cfg, ["agents", "restamp_effort"]),
        lambda: flat.get("agents.effort"))
    _restamp_efforts = [("agents.restamp_effort", _global_restamp_effort)] + [
        ("agents.roles.%s.restamp_effort" % r,
         _restamp_effort("agents.roles.%s.restamp_effort" % r,
                         walk(cfg, ["agents", "roles", r, "restamp_effort"]),
                         lambda: _global_restamp_effort))
        for r in _role_names
    ]
    for _rekey, _resolved_effort in _restamp_efforts:
        if _resolved_effort:
            flat[_rekey] = _resolved_effort
        elif _rekey in flat:
            del flat[_rekey]

    # SOURCES header (#526), before every resolved pair: the project path as the
    # shell located it, the global path, the set env-override variable NAMES, and
    # the secrets store (named even when absent). Ordinary pairs, so the strict
    # NUL-pair cache reader (pipeline-cfg-cache.sh) parses the stream unchanged.
    out = sys.stdout.buffer

    def _dump_text(v):
        if isinstance(v, bool):
            return "true" if v else "false"
        if isinstance(v, list):
            return "\n".join(str(x) for x in v)
        return str(v)

    def _dump_pair(k, v):
        out.write(k.encode("utf-8", "surrogateescape"))
        out.write(b"\x00")
        out.write(_dump_text(v).encode("utf-8", "surrogateescape"))
        out.write(b"\x00")

    _dump_pair("sources.project", sys.argv[2])
    if _RUN_USER_SOURCE is not None:
        _dump_pair("sources.run_publish", "true" if _RUN_PUBLISH else "false")
    # The first personal file created mid-run did not supply this policy.
    _dump_pair("sources.global", sys.argv[3] if _RUN_USER_SOURCE is None else _RUN_USER_SOURCE)
    _dump_pair("sources.env_keys", env_keys)
    _dump_pair("sources.secrets_path", secrets_path)
    if os.environ.get("_TALOS_VCS_POLICY") == "1":
        _dump_pair("sources.vcs_policy", _vcs_policy(cfg))

    # Profile-aware runs only (#539; see the profile block in the shared loader):
    # the harness, the active profile and where it came from, the profiles passed
    # over (name:reason), and for every profile its mode / runner / CLI / usability
    # plus its resolved keys as profile.<name>.<key> (profile over base agents.*,
    # validated like the keys they overlay). pipeline-agent.sh reads these for a
    # fallback entry that names a profile.
    if _PROFILE.get("aware"):
        _dump_pair("sources.harness", _HARNESS[0])
        _dump_pair("sources.harness_origin", _HARNESS[1])
        _dump_pair("sources.profile", _PROFILE["active"])
        _dump_pair("sources.profile_origin", _PROFILE["origin"] if _PROFILE["active"] else "")
        _dump_pair("sources.profile_requested", _PROFILE["requested"])
        _dump_pair("sources.profile_mode", _PROFILE["mode"])
        _dump_pair("sources.profiles", ",".join(_PROFILE["names"]))
        _dump_pair("sources.profile_skipped", "\n".join("%s:%s" % sk for sk in _PROFILE["skipped"]))
        import contextlib
        import io
        for _pn in _PROFILE["names"]:
            _pf = {}
            _pstack = [("agents", _PROFILE["resolved"][_pn])]
            while _pstack:
                _pp, _po = _pstack.pop()
                for _pk, _pv in _po.items():
                    if isinstance(_pv, dict):
                        _pstack.append(("%s.%s" % (_pp, _pk), _pv))
                    elif _pv is not None:
                        _pf["%s.%s" % (_pp, _pk)] = _pv
            # The active profile was validated with the effective config above: say nothing twice.
            with contextlib.redirect_stderr(io.StringIO() if _pn == _PROFILE["active"] else sys.stderr):
                _int_apply(_pf)
                _apply_effort(_pf)
            _pmode, _prunner, _pcli, _preason = _PROFILE["states"][_pn]
            _pf["agents.mode"] = _pmode
            _pf["agents.runner"] = _prunner
            _pf["agents.cli"] = "present" if _pcli else "missing"
            _pf["agents.usable"] = "no" if _preason else "yes"
            _pf["agents.reason"] = _preason
            for _pk, _pv in _pf.items():
                _dump_pair("profile.%s.%s" % (_pn, _pk[len("agents."):]), _pv)

    for k, v in flat.items():
        _dump_pair(k, v)

if mode == "dump":
    _dump(sys.argv[8], sys.argv[9])
else:
    _lookup(sys.argv[8], sys.argv[9], sys.argv[10] == "1")
PYREAD

# ── The config guard's reads (#1317, pipeline-paths.sh) ───────────────────────
# --project-layer prints the project config file as this checkout locates it.
# --guard-digest USER_FILE takes that text back on stdin, so the project layer
# can be held at its pre-stage state, and prints `<ok|untrusted|noslug>:<digest>`
# of what load_layers resolves from it and USER_FILE: trust check, drops, the slug
# this checkout resolves from the map registry, the projects.<slug> section,
# and reachable profiles. Provider availability is not a file edit.
# The slug is digested with the
# config, not only used to pick the section (#1320): a registry write that
# repoints the checkout at another existing entry, even one resolving the same
# settings, or at a slug with no entry, is a change to what it resolves. The
# state says which read answered (#1348): `ok` when the trust check accepts the
# file and a slug resolves, `untrusted` when the trust check refuses it, and
# `noslug` when it is accepted but the registry resolves no entry for this
# checkout. The guard retries a failed read or a `noslug` answer before it
# judges one (pipeline-paths.sh _guard_view): only `ok` and `untrusted` are
# final. Both reads come before the gate: a project file that is gone is the
# guard's to judge, not a read error.
_CFG_RUN_PY=""
if [ -n "${TALOS_RUN_SETTINGS:-}${TALOS_RUN_DIGEST:-}" ] || [ "${1:-}" = --guard-digest ] || [ "${1:-}" = --pin-run ]; then
  [ -r "$_CFG_SELF_DIR/pipeline-run-settings.py" ] || exit 4
  read -r -d '' _CFG_RUN_PY < "$_CFG_SELF_DIR/pipeline-run-settings.py" || :
fi
if [ "${1:-}" = --check-run ]; then
  python3 -I -c 'import sys; exec(sys.argv[1]); _read_run()' "$(_cfg_loader_src)" || exit 4
  exit 0
fi
if [ "${1:-}" = --run-model ]; then
  python3 -I -c 'import sys; exec(sys.argv[1]); print(_read_run()["models"].get(sys.stdin.read(), "err unpinned"))' \
    "$(_cfg_loader_src)" || exit 4
  exit 0
fi
if [ "${1:-}" = --pin-run ]; then
  unset TALOS_RUN_SETTINGS TALOS_RUN_DIGEST
  _cfg_gate || exit 4
  _model_token=""
  talos_user_secret_get _model_token MODEL_FROM_TOKEN || _model_token=""
  printf '%s' "$_model_token" | python3 -I -c 'import sys; exec(sys.argv[1]); _pin_run(*sys.argv[2:])' \
    "$(_cfg_loader_src)" "${2:?}" "$(_locate_project_cfg)" "$(_locate_user_cfg)" "$(_cfg_user_dir)/talos.pipeline.json" \
    "$_TALOS_DEFAULTS_TSV" "${3:-}" || exit 4
  exit 0
fi
if [ "${1:-}" = "--project-layer" ]; then
  _GPROJ="$(_locate_project_cfg)"
  [ -z "$_GPROJ" ] || cat -- "$_GPROJ"
  exit 0
fi
if [ "${1:-}" = "--guard-digest" ]; then
  [ -z "$(_cfg_user_problem)" ] || exit 3
  python3 -I -c 'import sys
exec(sys.argv[2])
import hashlib, json
user = sys.argv[1]
merged = load_layers("/dev/stdin", user, env=False)[2]
_profile_slice(merged)
slug = _checkout_slug(user)
# Three states, so the guard can tell a refused file from an unresolved one and
# from a read that cannot be taken at all (#1348).
if trust_problem(os.geteuid(), "config-file", user) is not None:
    state = "untrusted"
else:
    try:
        raw = _parse_cfg_file(user)
        readable = isinstance(raw, dict) and isinstance(raw.get("projects", {}), dict)
    except Exception:
        readable = False
    # Not read as written is a failed read (non-zero, no output): the guard
    # retries it and never blames a change on it.
    if not readable:
        sys.exit(1)
    state = "ok" if slug else "noslug"
# The registry slug is part of the digest: the section it picks can resolve
# the same settings as another entry, and a new slug has no section at all.
text = json.dumps([slug, merged], sort_keys=True, default=str)
print("%s:%s" % (state, hashlib.sha256(text.encode()).hexdigest()))' \
    "${2:-}" "$(_cfg_loader_src)"
  exit $?
fi

# Every read verb below (KEY, --show, --dump, --has) refuses a dirty config
# set: one stderr line per layer problem, exit 3, before any value resolves.
if [ -z "${TALOS_RUN_SETTINGS:-}${TALOS_RUN_DIGEST:-}" ]; then _cfg_gate || exit 3; fi

if [ "${1:-}" = "--vcs-policy" ]; then
  . "$_CFG_SELF_DIR/pipeline-contract.sh" || exit 3
  python3 -I -c '
import sys
exec(sys.argv[3])
_, _, cfg = load_layers(sys.argv[1], sys.argv[2])
print(_vcs_policy(cfg, sys.argv[4:]))
' "$(_locate_project_cfg)" "$(_locate_user_cfg)" "$(_cfg_loader_src)" "${TALOS_RUNNERS[@]%%|*}"
  exit $?
fi

# The ordinary dump flattens maps and lists for shell consumers. The stage
# resolver must distinguish an absent declaration from a malformed one, and
# must see the role defaults from the same table as cfg().
if [ "${1:-}" = "--stage-policy" ]; then
  python3 -I -c '
import json, sys
exec(sys.argv[4])
_, _, cfg = load_layers(sys.argv[1], sys.argv[2])
if _LOAD_ERRORS or not sys.argv[3]:
    sys.exit(3)
pipeline = cfg.get("pipeline", {})
roles = cfg.get("roles", {})
if not isinstance(pipeline, dict) or not isinstance(roles, dict):
    sys.exit(3)
switches = {}
for row in sys.argv[3].splitlines():
    cols = row.split("\t")
    if len(cols) == 6 and cols[0].startswith("roles.") and cols[1] == "bool":
        role = cols[0][6:]
        value = roles.get(role)
        switches[role] = cols[2] if value is None else value
print(json.dumps({"stages": pipeline.get("stages", []),
                  "when": pipeline.get("stage_when", {}),
                  "roles": switches,
                  "required_when": roles.get("required_when") not in (None, {})}))
' "$(_locate_project_cfg)" "$(_locate_user_cfg)" "${_TALOS_DEFAULTS_TSV:-}" "$(_cfg_loader_src)"
  exit $?
fi

if [ "${1:-}" = "--show" ]; then
  shift
  _SHOW_ORIGIN="" _SHOW_PREFIX="" _SHOW_PROFILES=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --origin-only) _SHOW_ORIGIN=1 ;;
      --profiles) _SHOW_PROFILES=1 ;;
      -*) echo "pipeline-config: --show: unknown option (usage: --show [--origin-only] [--profiles] [KEY-PREFIX])" >&2; exit 2 ;;
      *) _SHOW_PREFIX="$1" ;;
    esac
    shift
  done
  # Sets _SS to set|unset|denied for the variable NAME; the value is discarded
  # at once. A denied name (the secrets path refuses it, #444) is never looked up,
  # so it never reports whether it is set.
  _show_ref_state() {
    _SS="unset"
    if [ "$(type -t _talos_dotenv_denied)" = "function" ] && _talos_dotenv_denied "$1"; then
      _SS="denied"
      return 0
    fi
    if [ "$(type -t _talos_secret_env_layers)" = "function" ] \
       && { _talos_secret_env_layers "$1" || _talos_user_env_get talos "$1" \
            || _talos_user_env_get hermes "$1"; }; then
      _SS="set"
    fi
    _TS_VAL=""
  }
  python3 -I -c "$_CFG_SHOW_PY" "$(_locate_project_cfg)" "$(_locate_user_cfg)" \
      "${_TALOS_DEFAULTS_TSV:-}" "$(_cfg_loader_src)" "$_SHOW_PREFIX" "$_SHOW_ORIGIN" "$_SHOW_PROFILES" \
    | while IFS= read -r _SL || [ -n "$_SL" ]; do
        _SR="${_SL#*$'\t'}"
        case "$_SR" in
          env:*$'\t'*)
            _SV="${_SR%%$'\t'*}"
            _show_ref_state "${_SV#env:}"
            printf '%s\t%s (%s)\t%s\n' "${_SL%%$'\t'*}" "$_SV" "$_SS" "${_SR#*$'\t'}" ;;
          *) printf '%s\n' "$_SL" ;;
        esac
      done
  exit "${PIPESTATUS[0]}"
fi

if [ "${1:-}" = "--dump" ]; then
  _DCFG="$(_locate_project_cfg)"
  _DUSER="$(_locate_user_cfg)"
  _DENV_KEYS="$(_cfg_env_keys_set)"
  _DSECRETS="$(_cfg_secrets_path)"
  # No config present (or unreadable) — nothing to dump; every lookup falls
  # back to its caller's default, same as "no config found" below.
  # Env overrides still apply (pure shell, no python3 spawn). The SOURCES
  # header still answers "where is talos configured": both file paths empty,
  # the set env-override variables named, the secrets store named even when
  # absent.
  if [ -z "${TALOS_RUN_SETTINGS:-}${TALOS_RUN_DIGEST:-}$_DCFG$_DUSER${TALOS_PROFILE:-}${TALOS_HARNESS:-}" ]; then
    printf 'sources.project\0%s\0' ""
    printf 'sources.global\0%s\0' ""
    printf 'sources.env_keys\0%s\0' "$_DENV_KEYS"
    printf 'sources.secrets_path\0%s\0' "$_DSECRETS"
    if [ "${_TALOS_VCS_POLICY:-}" = 1 ]; then
      printf 'sources.vcs_policy\0%s\0' "github git github github github none"
    fi
    _talos_env_dump
    exit 0
  fi
  python3 -I -c "$_CFG_READ_PY" dump "$_DCFG" "$_DUSER" "$(_talos_known_keys_json)" \
      "$(_cfg_loader_src)" "$_CFG_FALLBACK_PY" "$_CFG_INT_PY" "$_DENV_KEYS" "$_DSECRETS"
  _DRC=$?
  if [ "$_DRC" -ne 0 ] && [ -n "${TALOS_RUN_SETTINGS:-}${TALOS_RUN_DIGEST:-}" ]; then exit 4; fi
  if [ "$_DRC" -eq 4 ]; then exit 4; fi
  [ "$_DRC" -eq 0 ] || echo "pipeline-config: [warn] reason=partial-read the config loader did not finish (exit $_DRC)" >&2
  # --dump --strict (#1147): a loader that crashed or was killed shows in the
  # exit status, for a caller that must know the whole config was checked.
  if [ "${2:-}" = "--strict" ]; then exit "$_DRC"; fi
  exit 0
fi

# ── --has KEY (#439, #440) ────────────────────────────────────────────────────
# Exit 0 when KEY is set (a non-null value, a subtree counts) in any file layer,
# exit 1 when it is absent -- for the "is it configured at all" probes that used
# to pass a sentinel default (`unset` as the default argument). Never
# consults the table: a key that only has a table default is NOT set. No config
# file means exit 1 with no python3 spawn. Exit 3 when KEY was not found AND a
# config file could not be parsed (malformed), or when the config set is dirty
# (the #526 gate: reason=config-shadowed / config-legacy-file prints the
# specific line and every read verb exits 3 before python3 runs):
# the answer is unknown, and "absent" would send a caller to write a block over
# a config it could not read. A key found in the layer that did parse is still 0.
if [ "${1:-}" = "--has" ]; then
  _HKEY="${2:-}"
  [ -n "$_HKEY" ] || exit 1
  _HPROJ="$(_locate_project_cfg)"
  _HUSER="$(_locate_user_cfg)"
  if [ -z "${TALOS_RUN_SETTINGS:-}${TALOS_RUN_DIGEST:-}$_HPROJ$_HUSER" ]; then exit 1; fi
  python3 -I - "$_HPROJ" "$_HKEY" "$_HUSER" "$(_cfg_loader_src)" <<'PYEOF'
import sys
exec(sys.argv[4])
_project, _user, _merged = load_layers(sys.argv[1], sys.argv[3], env=False)
_obj = _merged
def _absent():
    if not _LOAD_ERRORS:
        return 1
    sys.stderr.write("pipeline-config: --has: a config file could not be parsed; "
                     "cannot tell whether the key is set\n")
    return 3
for _part in sys.argv[2].split("."):
    if isinstance(_obj, dict) and _part in _obj:
        _obj = _obj[_part]
    else:
        sys.exit(_absent())
sys.exit(0 if _obj is not None else _absent())
PYEOF
  exit $?
fi

KEY="${1:-}"
# Default (#439): an explicit second argument -- even "" -- is the caller's own
# fallback and wins over the table, so every `KEY "literal"` call keeps its
# behaviour. With no second argument the table default answers (empty for an
# unknown or derived key).
_NODEFAULT=""
if [ "$#" -ge 2 ]; then DEFAULT="$2"; else DEFAULT="$(_talos_default "$KEY")" || _NODEFAULT=1; fi

# Fail closed (#440): no caller default, no table (pipeline-defaults.sh missing)
# and the key is security-relevant -- stop rather than print a made-up value.
_cfg_fail_closed() {
  echo "pipeline-config: $KEY is not set in any config and pipeline-defaults.sh is missing, so its default is unknown; refusing to guess for a security-relevant key" >&2
  exit 3
}

[ -z "$KEY" ] && { printf '%s' "$DEFAULT"; exit 0; }

# ── Locate config files (shared loader, see above) ───────────────────────────
CFG="$(_locate_project_cfg)"
USER_CFG="$(_locate_user_cfg)"

# No config present — return default
if [ -z "${TALOS_RUN_SETTINGS:-}${TALOS_RUN_DIGEST:-}$CFG$USER_CFG${TALOS_PROFILE:-}${TALOS_HARNESS:-}" ]; then
  # The key's env override (#441) still applies: pure shell, no python3 spawn.
  if _ENVV="$(_talos_env_value "$KEY")"; then printf '%s' "$_ENVV"; else
    [ -z "$_NODEFAULT" ] || _cfg_fail_closed
    printf '%s' "$DEFAULT"
  fi
  exit 0
fi

# ── Parse and extract with Python ────────────────────────────────────────────
python3 -I -c "$_CFG_READ_PY" key "$CFG" "$USER_CFG" "$(_talos_known_keys_json)" \
    "$(_cfg_loader_src)" "$_CFG_FALLBACK_PY" "$_CFG_INT_PY" "$KEY" "$DEFAULT" "$_NODEFAULT"
