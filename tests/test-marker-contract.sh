#!/usr/bin/env bash
# tests/test-marker-contract.sh
# Asserts that all five approving agent profiles share a byte-identical
# approval paragraph (the post-approval contract: head SHA from the API, marker
# last, label applied, check-approval-sha) after normalising role-specific tokens.
# #548 collapsed the old multi-bullet Rules block into this one paragraph.
# RED (exit 1) when any profile's block is altered; GREEN (exit 0) after all
# patches applied.
#
# Non-vacuity proof: the test counts extracted lines and asserts content against
# known-present strings before comparing hashes, so four empty strings cannot
# hash equal and silently pass.
#
# Coverage (important):
#   This test checks TWO sets of profiles:
#   1. Plugin-shipped profiles in $TALOS_ROOT/agents/{reviewer,security,qa,docs,adversarial}.md
#      (always checked).
#   2. Repo-level overrides in $TALOS_ROOT/.claude/agents/{reviewer,security,qa,docs,adversarial}.md
#      (checked when the file exists; skipped when absent).
#   GREEN means: every profile that IS present carries the byte-identical shared
#   Rules block.  It does NOT guarantee that a profile absent from .claude/agents/
#   will remain absent — a future addition without the contract would be caught
#   on the next test run.
#
# Mutation discipline (repo-level section):
#   Mutation that makes the override assertions fail: place a
#   .claude/agents/security.md that lacks the Rules: block or contains a
#   divergent block — the corresponding assert_eq exits 1 naming the role.
set -u
. "$(dirname "$0")/helpers.sh"

AGENTS_DIR="$TALOS_ROOT/agents"
REPO_AGENTS_DIR="$TALOS_ROOT/.claude/agents"

# ── Extraction helper ─────────────────────────────────────────────────────────
# extract_rules_block <file>
# Prints every line from "^Rules:" up to (but not including) "^Final message:".
# Then normalises the two token classes that legitimately differ per role:
#   [--body-file .talos/<role>-*.body] → --body-file <f>  (required for reviewer/security only)
#   --body-file - --issue <issue-n> <<'TALOS_<rand>'  → --body-file <FILE> --issue <issue-n>
#     (reviewer/security feed the review on stdin, #699)
#   [--body-file -] --issue <issue-n> <<'TALOS_<rand>'  → --body-file <FILE> --issue <issue-n>
#     (qa/adversarial have no Write tool and feed an optional verdict on stdin, #712)
#   post-approval <PR> ROLE --issue  →  ... --body-file <FILE> --issue
#     (docs takes no body file: its docs-posted comment is posted separately, #712)
#   role=<value>  →  role=ROLE
#   `<label>`     →  `LABEL`  (only the label in the "does not satisfy" bullet)
extract_rules_block() {
    local file="$1"
    awk '
        /^\*\*Approval/ { found = 1 }
        found && /^$/    { found = 0 }
        found            { print }
    ' "$file" \
    | sed \
        -e 's/\*\*Approval ([^)]*)/**Approval (WHEN)/' \
        -e 's/post-approval <PR> [a-z]*/post-approval <PR> ROLE/' \
        -e 's/<[a-z]*-file>/<FILE>/' \
        -e 's|\.talos/[a-z-]*\.body|<FILE>|' \
        -e "s/\[--body-file -\] \(--issue <issue-n>\) <<'TALOS_<rand>'/--body-file <FILE> \1/" \
        -e "s/--body-file - \(--issue <issue-n>\) <<'TALOS_<rand>'/--body-file <FILE> \1/" \
        -e 's/\[--body-file <FILE>\]/--body-file <FILE>/' \
        -e 's/post-approval <PR> ROLE --issue/post-approval <PR> ROLE --body-file <FILE> --issue/' \
        -e 's/`review:approved`/`LABEL`/g' \
        -e 's/`security:approved`/`LABEL`/g' \
        -e 's/`adversarial:approved`/`LABEL`/g' \
        -e 's/`qa:pass`/`LABEL`/g' \
        -e 's/`docs:done`/`LABEL`/g'
}

# ── Non-vacuity checks (always expected to pass) ──────────────────────────────
# These prove the extraction is real: four empty strings would hash equal and
# silently pass the equality test; we guard against that here.

REVIEWER_BLOCK=$(extract_rules_block "$AGENTS_DIR/reviewer.md")

# 1. Block must be non-empty.
if [ -n "$REVIEWER_BLOCK" ]; then
    pass "extract_rules_block: reviewer.md yields non-empty block"
else
    fail "extract_rules_block: reviewer.md yields non-empty block" "got empty string — awk pattern broken?"
fi

# 2. Block must contain the SHA rule (proves the right section was extracted).
case "$REVIEWER_BLOCK" in
    *"reads the PR head SHA itself"*)
        pass "extracted block contains SHA rule" ;;
    *)
        fail "extracted block contains SHA rule" "missing head-SHA sentence in reviewer extract" ;;
esac

# 3. Block must contain the git rev-parse prohibition.
case "$REVIEWER_BLOCK" in
    *"never \`git rev-parse HEAD\`"*)
        pass "extracted block contains git-rev-parse prohibition" ;;
    *)
        fail "extracted block contains git-rev-parse prohibition" "missing prohibition line in reviewer extract" ;;
esac

# 4. Block must contain the check-approval-sha confirmation step.
case "$REVIEWER_BLOCK" in
    *"check-approval-sha"*)
        pass "extracted block contains check-approval-sha step" ;;
    *)
        fail "extracted block contains check-approval-sha step" "missing check-approval-sha in reviewer extract" ;;
esac

# 5. Line count >= 5 (the paragraph wraps over at least 5 lines).
line_count=$(printf '%s' "$REVIEWER_BLOCK" | grep -c '^' || true)
if [ "$line_count" -ge 5 ]; then
    pass "extracted block has >= 5 lines (non-vacuous; got $line_count)"
else
    fail "extracted block has >= 5 lines" "got $line_count — too short, extraction may be broken"
fi

# ── Hash equality: all four profiles must agree ───────────────────────────────
REVIEWER_BLOCK=$(extract_rules_block "$AGENTS_DIR/reviewer.md")
SECURITY_BLOCK=$(extract_rules_block "$AGENTS_DIR/security.md")
QA_BLOCK=$(extract_rules_block "$AGENTS_DIR/qa.md")
DOCS_BLOCK=$(extract_rules_block "$AGENTS_DIR/docs.md")
ADVERSARIAL_BLOCK=$(extract_rules_block "$AGENTS_DIR/adversarial.md")
ADVERSARIAL_HASH=$(printf '%s' "$ADVERSARIAL_BLOCK" | sha256sum | awk '{print $1}')

REVIEWER_HASH=$(printf '%s' "$REVIEWER_BLOCK" | sha256sum | awk '{print $1}')
SECURITY_HASH=$(printf '%s' "$SECURITY_BLOCK" | sha256sum | awk '{print $1}')
QA_HASH=$(printf '%s' "$QA_BLOCK" | sha256sum | awk '{print $1}')
DOCS_HASH=$(printf '%s' "$DOCS_BLOCK" | sha256sum | awk '{print $1}')

# Print hashes for transparency.
printf '  reviewer: %s\n' "$REVIEWER_HASH"
printf '  security: %s\n' "$SECURITY_HASH"
printf '  qa:       %s\n' "$QA_HASH"
printf '  docs:     %s\n' "$DOCS_HASH"

assert_eq "$REVIEWER_HASH" "$SECURITY_HASH" \
    "reviewer == security Rules block (byte-identical after normalisation)"
assert_eq "$REVIEWER_HASH" "$QA_HASH" \
    "reviewer == qa Rules block (byte-identical after normalisation)"
assert_eq "$REVIEWER_HASH" "$DOCS_HASH" \
    "reviewer == docs Rules block (byte-identical after normalisation)"
assert_eq "$REVIEWER_HASH" "$ADVERSARIAL_HASH" \
    "reviewer == adversarial Rules block (byte-identical after normalisation)"

# ── Diff on failure (informational) ──────────────────────────────────────────
# Only runs if there was at least one hash mismatch above, to show exactly
# where the blocks differ.
if [ "$REVIEWER_HASH" != "$SECURITY_HASH" ] || \
   [ "$REVIEWER_HASH" != "$QA_HASH" ]       || \
   [ "$REVIEWER_HASH" != "$DOCS_HASH" ]; then
    SCRATCHPAD="${TMPDIR:-/tmp}"
    printf '%s' "$REVIEWER_BLOCK" > "$SCRATCHPAD/rules_reviewer.txt"
    printf '%s' "$SECURITY_BLOCK" > "$SCRATCHPAD/rules_security.txt"
    printf '%s' "$QA_BLOCK"       > "$SCRATCHPAD/rules_qa.txt"
    printf '%s' "$DOCS_BLOCK"     > "$SCRATCHPAD/rules_docs.txt"
    for other in security qa docs; do
        if [ "$(cat "$SCRATCHPAD/rules_${other}.txt" | sha256sum | awk '{print $1}')" \
             != "$REVIEWER_HASH" ]; then
            printf '\n  --- diff reviewer vs %s ---\n' "$other"
            diff "$SCRATCHPAD/rules_reviewer.txt" "$SCRATCHPAD/rules_${other}.txt" || true
        fi
    done
fi

# ── Repo-level override check ─────────────────────────────────────────────────
# When a consumer repo places .claude/agents/<role>.md, that file wins over the
# plugin-shipped copy (SKILL.md line 24).  The shipped Rules block is the
# canonical contract; every override must carry it byte-identically.
#
# Logic: iterate the four review roles.  If no override file exists, skip with a
# pass (no drift possible).  If the override exists but has no Rules: block, fail
# loudly — the most likely mistake is copying a minimal profile.  If the block
# exists, compare its hash against the canonical shipped hash.
#
# Mutation: remove this section → a bad .claude/agents/security.md passes silently.
_canonical_hash="$REVIEWER_HASH"
for _role in reviewer security qa docs adversarial; do
    _override="$REPO_AGENTS_DIR/$_role.md"
    if [ ! -f "$_override" ]; then
        pass "repo-level override absent: .claude/agents/$_role.md — skipped (no drift possible)"
        continue
    fi
    # Override exists — extract its Rules block.
    _override_block="$(extract_rules_block "$_override")"
    if [ -z "$_override_block" ]; then
        fail "repo-level override .claude/agents/$_role.md: Rules block present" \
             "Rules: block missing in override — the shared contract is absent; add it or the gate will reject stamps"
        continue
    fi
    _override_hash="$(printf '%s' "$_override_block" | sha256sum | awk '{print $1}')"
    assert_eq "$_canonical_hash" "$_override_hash" \
        "repo-level .claude/agents/$_role.md == shipped agents/$_role.md Rules block (byte-identical after normalisation)"
done

# ── The finding is posted before the blocking label (#1690) ──────────────────
# A stage stopped between the two commands must not leave a blocked PR or issue
# with no finding. Read from each profile's blocking step only: the profiles
# name the same verbs elsewhere.
for _spec in 'reviewer|- Changes needed:|comment-pr <pr> --body-file' \
             'security|- Findings:|comment-pr <pr> --body-file' \
             'adversarial|- Findings:|comment-pr <pr> --body-file' \
             'validator|- Anything else:|comment-issue <N> --body-file' \
             'developer|10. On failure:|post the blocked template'; do
    IFS='|' read -r _role _start _post <<< "$_spec"
    _text="$(awk -v start="$_start" 'index($0, start) == 1 { f = 1 } /^$/ { f = 0 } f' \
        "$AGENTS_DIR/$_role.md" | tr '\n' ' ')"
    _before_post="${_text%%"$_post"*}"
    _before_label="${_text%%--add pipeline:blocked*}"
    if [ "$_before_post" != "$_text" ] && [ "$_before_label" != "$_text" ] \
       && [ "${#_before_post}" -lt "${#_before_label}" ]; then
        pass "AC1 $_role: the finding is posted before pipeline:blocked is added"
    else
        fail "AC1 $_role: the finding is posted before pipeline:blocked is added" \
             "post at ${#_before_post}, label at ${#_before_label} of ${#_text}"
    fi
done

finish
