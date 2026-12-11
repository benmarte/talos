#!/usr/bin/env bash
# pipeline-skills.sh -- resolve a skill name across role/agent, repo and global
# scopes (#1356).
#
# Precedence, highest first. The first candidate that counts wins; two skills
# with the same name are never merged:
#   1. role/agent: $PWD/agents/<role>/skills/<name>/SKILL.md, then
#                  ${TALOS_HOME:-$HOME/.talos}/agents/<role>/skills/<name>/SKILL.md
#   2. repo:       $PWD/skills/<name>/SKILL.md
#   3. global:     ${TALOS_HOME:-$HOME/.talos}/skills/<name>/SKILL.md
#
# A candidate counts only when its SKILL.md is a regular file reached without a
# symlink at the file or its skill directory. <role> and <name> must match
# [a-z][a-z0-9-]*; anything else exits 2 before a path is built.
#
# Usage: pipeline-skills.sh resolve <role> <name>
#          one line: skill=<name> scope=<role|repo|global> path=<path>
#          exit 1 with nothing on stdout when no scope has the skill.
#        pipeline-skills.sh list <role>
#          one line per distinct name found, sorted by name; a name in several
#          scopes prints exactly one line, the winner.
set -u

_valid_name() {
  case "$1" in
    "" | [!abcdefghijklmnopqrstuvwxyz]* | *[!abcdefghijklmnopqrstuvwxyz0123456789-]*) return 1 ;;
  esac
  return 0
}

# _candidate <SKILL.md>: print it and return 0 only when it is a regular file,
# not a symlink, with no symlinked skill directory.
_candidate() {
  local _p="$1"
  [ -f "$_p" ] || return 1
  [ ! -L "$_p" ] || return 1
  [ ! -L "${_p%/SKILL.md}" ] || return 1
  printf '%s\n' "$_p"
}

# _resolve <role> <name>: print the winning line, or return 1 with no output.
_resolve() {
  local _role="$1" _name="$2" _talos="${TALOS_HOME:-$HOME/.talos}" _p
  for _p in "$PWD/agents/$_role/skills/$_name/SKILL.md" \
            "$_talos/agents/$_role/skills/$_name/SKILL.md"; do
    _candidate "$_p" >/dev/null || continue
    printf 'skill=%s scope=role path=%s\n' "$_name" "$_p"
    return 0
  done
  _p="$PWD/skills/$_name/SKILL.md"
  if _candidate "$_p" >/dev/null; then
    printf 'skill=%s scope=repo path=%s\n' "$_name" "$_p"
    return 0
  fi
  _p="$_talos/skills/$_name/SKILL.md"
  if _candidate "$_p" >/dev/null; then
    printf 'skill=%s scope=global path=%s\n' "$_name" "$_p"
    return 0
  fi
  return 1
}

# _names <root>...: every valid distinct skill name with a counting candidate
# under one of the roots, unsorted (the caller sorts).
_names() {
  local _root _d _n
  for _root in "$@"; do
    [ -d "$_root" ] || continue
    for _d in "$_root"/*/; do
      [ -d "$_d" ] || continue
      _n="${_d%/}"
      _n="${_n##*/}"
      _valid_name "$_n" || continue
      _candidate "$_root/$_n/SKILL.md" >/dev/null || continue
      printf '%s\n' "$_n"
    done
  done
}

_usage() {
  echo "Usage: pipeline-skills.sh resolve <role> <name> | list <role>" >&2
  exit 2
}

case "${1:-}" in
  resolve)
    [ "$#" -eq 3 ] || _usage
    _valid_name "$2" && _valid_name "$3" || _usage
    _resolve "$2" "$3" || exit 1
    ;;
  list)
    [ "$#" -eq 2 ] || _usage
    _valid_name "$2" || _usage
    _talos="${TALOS_HOME:-$HOME/.talos}"
    _names "$PWD/agents/$2/skills" "$_talos/agents/$2/skills" "$PWD/skills" "$_talos/skills" \
      | LC_ALL=C sort -u \
      | while IFS= read -r _n; do _resolve "$2" "$_n"; done
    ;;
  *) _usage ;;
esac
