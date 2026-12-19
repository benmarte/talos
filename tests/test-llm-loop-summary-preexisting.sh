#!/usr/bin/env bash
# test-llm-loop-summary-preexisting.sh -- the LLM playbook's stage-return rule
# keeps a review's `PRE-EXISTING:` lines in the done summary file (#1279).
# #1272 (PR #1277) made the playbook copy those lines into the file `talos.sh
# done` reads (skills/pipeline/refs/llm-loop-stages.md), so `done` files them
# into one findings issue per PR; llm-loop.md's `**Stage return
# (always).**` bullet must describe that file as carrying them verbatim too,
# or a driver trims them away and nothing is filed. The two refs must also
# stay inside the byte ceilings they already have (8000 for llm-loop.md is
# test-code-driven-default.sh's AC9, 7505 for llm-loop-stages.md is #1272's 7340 + 165 for #1581).
#
# It reads the two docs files; it runs no Talos verb.
set -u
. "$(dirname "$0")/helpers.sh"

LOOP_MD="$TALOS_ROOT/skills/pipeline/refs/llm-loop.md"
STAGES_MD="$TALOS_ROOT/skills/pipeline/refs/llm-loop-stages.md"
LOOP_MAX_BYTES=8000   # test-code-driven-default.sh AC9's ceiling
STAGES_MAX_BYTES=7505 # main's 7240 at #1272 + 100, + 165 for the findings-label rule (#1581; test-llm-loop-followup-rule.sh)
OLD_SENTENCE='The file holds the 2-3 line summary as data.'

# _check_loop <file>: exit 0 when the file meets AC1, 1 (with the offending
# detail on stderr) when it does not: the stage-return bullet must name a
# review's `PRE-EXISTING:` lines and say verbatim, and the file must no
# longer describe the summary file as holding only the 2-3 line summary.
_check_loop() {
  local f="$1" bullet whole need
  bullet="$(grep -m1 -F '**Stage return (always).**' "$f" 2>/dev/null)"
  if [ -z "$bullet" ]; then
    printf 'no **Stage return (always).** bullet\n' >&2
    return 1
  fi
  for need in 'PRE-EXISTING:' 'verbatim'; do
    case "$bullet" in
      *"$need"*) ;;
      *) printf 'the stage-return bullet lacks %s\n' "$need" >&2; return 1 ;;
    esac
  done
  whole="$(cat "$f")"
  case "$whole" in
    *"$OLD_SENTENCE"*)
      printf 'the file still describes the summary file as only the 2-3 line summary: %s\n' "$OLD_SENTENCE" >&2
      return 1 ;;
  esac
  return 0
}

_check_loop "$LOOP_MD"
assert_exit_code 0 "$?" "AC1 llm-loop.md's stage-return bullet keeps a review's PRE-EXISTING: lines in the summary file verbatim, and the summary-only sentence is gone"

# AC2: the two refs stay inside their existing byte ceilings (plain wc -c
# comparisons; green already at the red commit).
loop_size="$(wc -c < "$LOOP_MD" | tr -d ' ')"
[ "$loop_size" -le "$LOOP_MAX_BYTES" ]
assert_exit_code 0 "$?" "AC2 llm-loop.md is within its byte budget ($loop_size <= $LOOP_MAX_BYTES bytes)"
stages_size="$(wc -c < "$STAGES_MD" | tr -d ' ')"
[ "$stages_size" -le "$STAGES_MAX_BYTES" ]
assert_exit_code 0 "$?" "AC2 llm-loop-stages.md is within its byte budget ($stages_size <= $STAGES_MAX_BYTES bytes)"

# Positive controls: each check turns red on the old wording / an over-budget file.
CTL="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-llm-loop-summary.XXXXXX")" || exit 1
trap 'rm -rf "${CTL:?}"' EXIT
printf '%s\n' '- **Stage return (always).** When a subagent returns, run `talos.sh done <role> --issue <N> --summary-file .talos/summary.body`. The file holds the 2-3 line summary as data.' > "$CTL/old-loop.md"
_check_loop "$CTL/old-loop.md" 2>/dev/null
assert_exit_code 1 "$?" "control: AC1 is red on the old stage-return bullet"
head -c 8001 /dev/zero | tr '\0' 'x' > "$CTL/big.md"
big_size="$(wc -c < "$CTL/big.md" | tr -d ' ')"
[ "$big_size" -le "$LOOP_MAX_BYTES" ]
assert_exit_code 1 "$?" "control: AC2's byte comparison is red on an over-budget file ($big_size bytes)"

finish
