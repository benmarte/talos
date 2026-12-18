#!/usr/bin/env bash
# test-llm-loop-followup-rule.sh -- the LLM playbook files review findings the
# way the code driver does (#1272). `talos.sh done` files only a review's
# `PRE-EXISTING:` lines (copied into its --summary-file), into
# one findings issue per PR (#785, #1498); a review's `**Non-blocking notes:**` stay in its
# comment. skills/pipeline/refs/llm-loop-stages.md and docs/reference.md's
# `| reviewer, security |` row must say the same, and the playbook ref must not
# grow past its budget.
#
# It reads the two docs files; it runs no Talos verb.
set -u
. "$(dirname "$0")/helpers.sh"

STAGES_MD="$TALOS_ROOT/skills/pipeline/refs/llm-loop-stages.md"
REFERENCE_MD="$TALOS_ROOT/docs/reference.md"
STAGES_MAX_BYTES=7505  # main's 7240 at #1272 + 100, + 165 for the findings-label rule (#1581)

# _check <ac> <file>: exit 0 when the file meets the criterion, 1 (with the
# offending text on stderr) when it does not. Sentences split at ". ", a "."
# at end of line, and line breaks.
_check() {
  python3 -I - "$@" <<'TALOS_kQ7vNz3pLx8wRt'
import re, sys

ac, path = sys.argv[1], sys.argv[2]
text = open(path, encoding="utf-8").read()


def sentences(s):
    out = []
    for line in s.splitlines():
        out.extend(p for p in re.split(r"\.(?: |$)", line) if p.strip())
    return out


NB = "Non-blocking notes"
if ac == "AC1":
    bad = [s for s in sentences(text)
           if NB in s and ("follow-up issue" in s or "create-issue" in s)]
    if bad:
        sys.stderr.write("files non-blocking notes: %s\n" % bad[0].strip())
        sys.exit(1)
elif ac == "AC2":
    if not any(NB in s and "comment" in s for s in sentences(text)):
        sys.stderr.write("no sentence keeps non-blocking notes in the comment\n")
        sys.exit(1)
    lines = [l for l in text.splitlines() if NB in l]
    if not lines:
        sys.stderr.write("no line names Non-blocking notes\n")
        sys.exit(1)
    for l in lines:
        for need in ("PRE-EXISTING:", "summary", "one findings issue per PR"):
            if need not in l:
                sys.stderr.write("the Non-blocking notes line lacks %r\n" % need)
                sys.exit(1)
elif ac == "AC4":
    rows = [l for l in text.splitlines() if l.startswith("| reviewer, security |")]
    if len(rows) != 1:
        sys.stderr.write("expected one `| reviewer, security |` row, found %d\n" % len(rows))
        sys.exit(1)
    i = rows[0].find("A security finding")
    if i < 0:
        sys.stderr.write("the row has no `A security finding` sentence\n")
        sys.exit(1)
    tail = rows[0][i:]
    if NB not in tail:
        sys.stderr.write("the security sentence no longer names Non-blocking notes\n")
        sys.exit(1)
    for bad in ("follow-up issue", "create-issue"):
        if bad in tail:
            sys.stderr.write("the security sentence still says %r\n" % bad)
            sys.exit(1)
else:
    sys.stderr.write("unknown criterion %s\n" % ac)
    sys.exit(2)
TALOS_kQ7vNz3pLx8wRt
}

_check AC1 "$STAGES_MD"
assert_exit_code 0 "$?" "AC1 llm-loop-stages.md pairs no Non-blocking notes sentence with a follow-up issue or create-issue"

_check AC2 "$STAGES_MD"
assert_exit_code 0 "$?" "AC2 llm-loop-stages.md keeps Non-blocking notes in the comment; only PRE-EXISTING: lines in the done summary are filed, one findings issue per PR"

size="$(wc -c < "$STAGES_MD" | tr -d ' ')"
[ "$size" -le "$STAGES_MAX_BYTES" ]
assert_exit_code 0 "$?" "AC3 llm-loop-stages.md is within its budget ($size <= $STAGES_MAX_BYTES bytes)"

_check AC4 "$REFERENCE_MD"
assert_exit_code 0 "$?" "AC4 docs/reference.md's reviewer, security row files no security Non-blocking notes as an issue"

# Positive controls: each check turns red on main's old wording.
CTL="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-followup-rule.XXXXXX")" || exit 1
trap 'rm -rf "${CTL:?}"' EXIT
printf '%s\n' 'Relay the finding as written. The `**Non-blocking notes:**` of a security or adversarial verdict are filed as one follow-up issue (`create-issue`), never a fix round.' > "$CTL/old-stages.md"
printf '%s\n' '| reviewer, security | LLM | x | Run no tests. A security finding blocks only on an attacker path; the rest go under `**Non-blocking notes:**` in the same comment and are filed as one follow-up issue, never a fix round. |' > "$CTL/old-reference.md"
_check AC1 "$CTL/old-stages.md" 2>/dev/null
assert_exit_code 1 "$?" "control: AC1 is red on the old playbook sentence"
_check AC2 "$CTL/old-stages.md" 2>/dev/null
assert_exit_code 1 "$?" "control: AC2 is red on the old playbook sentence"
_check AC4 "$CTL/old-reference.md" 2>/dev/null
assert_exit_code 1 "$?" "control: AC4 is red on the old reference row"

finish
