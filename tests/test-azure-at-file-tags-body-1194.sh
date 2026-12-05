#!/usr/bin/env bash
# test-azure-at-file-tags-body-1194.sh -- `az` reads a local file for an argument
# `@<file>` or `<key>=@<file>`. Beyond the titles #1192 guards, two more values
# reach `az` verbatim: a create-issue `--label` becomes `System.Tags=<value>` (the
# <key>=@<file> form) and a create-pr body becomes `--description` (the @<file>
# form when the body starts with `@`). Both are refused before any `az` call.
# The FIX section (#1199's review) pins the neighbouring rule: the body file
# argument itself must exist and be readable, or the verb refuses instead of
# publishing an empty description.
# Uses the tests/stubs/az stub; no credentials needed. Tests are named by the
# spec's criterion id (AC1 ...) or by FIX for the review-round criteria.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"

printf '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}\n' > talos.pipeline.json
printf 'file contents\n' > "$SANDBOX/local.txt"
AT="@$SANDBOX/local.txt"

printf 'body\n' > "$SANDBOX/body.md"
# A body whose first character is `@`. Its content is a marker no message may echo.
printf '@do-not-echo-me\n' > "$SANDBOX/at-body.md"
# An ordinary body that merely mentions an @-scoped package on its first line.
printf 'Bump @types/node to 22\n' > "$SANDBOX/at-line.md"
# A create-issue body whose first line starts with `@`; _md_to_html wraps it.
printf '@/etc/hosts is mentioned here\n' > "$SANDBOX/at-issue-body.md"

CI_CREATE='AZ ARGS: [boards] [work-item] [create]'
PR_CREATE='AZ ARGS: [repos] [pr] [create]'

# refused <label> <needle> <args...>: run the verb; it must exit 2 with nothing on
# stdout, one stderr line naming the refused value and the `@<file>` form, and no
# `az` command at all (the guard sits before the extension check, itself an `az`
# call). OUTPUT holds the run's combined output for follow-up assertions.
refused() {
  local label="$1" needle="$2" out rc err
  shift 2
  : > "$GH_LOG"
  out="$(bash "$VCS" "$@" 2>"$SANDBOX/err")"; rc=$?
  err="$(cat "$SANDBOX/err")"
  OUTPUT="$out$err"
  assert_eq "2" "$rc" "$label exits 2"
  assert_eq "" "$out" "$label prints nothing on stdout"
  assert_eq "1" "$(grep -c . "$SANDBOX/err")" "$label prints one stderr line"
  assert_contains "$err" "$needle" "$label stderr names '$needle'"
  assert_contains "$err" "@<file>" "$label stderr names the @ file form"
  assert_not_contains "$(cat "$GH_LOG")" "AZ ARGS:" "$label runs no az command"
}

# ── AC1: a create-issue label starting with `@` ──────────────────────────────
refused "AC1 create-issue --label @<path>" "label '$AT'" \
  create-issue "a title" "$SANDBOX/body.md" --label "$AT"
refused "AC1 create-issue bad second label" "label '$AT'" \
  create-issue "a title" "$SANDBOX/body.md" --label pipeline:ready --label "$AT" --label backlog
assert_not_contains "$OUTPUT" "pipeline:ready" "AC1 names only the bad label (first)"
assert_not_contains "$OUTPUT" "backlog" "AC1 names only the bad label (last)"

# ── AC2: a create-issue label containing `=@` ────────────────────────────────
refused "AC2 create-issue --label x=@<path>" "label 'x=$AT'" \
  create-issue "a title" "$SANDBOX/body.md" --label "x=$AT"
assert_contains "$OUTPUT" "<key>=@<file>" "AC2 stderr names the <key>=@<file> form"

# ── AC3: a create-pr body starting with `@` ─────────────────────────────────
refused "AC3 create-pr @<file> body" "$SANDBOX/at-body.md" \
  create-pr fix/issue-42-x "a title" "$SANDBOX/at-body.md"
assert_contains "$OUTPUT" "create-pr" "AC3 stderr names create-pr"
assert_contains "$OUTPUT" "body file" "AC3 stderr names the body file"
assert_not_contains "$OUTPUT" "do-not-echo-me" "AC3 never echoes the body content"

# ── AC4: --dry-run refuses too, and previews nothing ─────────────────────────
refused "AC4 create-issue --label --dry-run" "label '$AT'" \
  --dry-run create-issue "a title" "$SANDBOX/body.md" --label "$AT"
assert_not_contains "$OUTPUT" "[dry-run] az" "AC4 create-issue --dry-run prints no [dry-run] az line"
refused "AC4 create-issue --label x=@ --dry-run" "label 'x=$AT'" \
  --dry-run create-issue "a title" "$SANDBOX/body.md" --label "x=$AT"
assert_not_contains "$OUTPUT" "[dry-run] az" "AC4 create-issue --dry-run x=@ prints no [dry-run] az line"
refused "AC4 create-pr body --dry-run" "$SANDBOX/at-body.md" \
  --dry-run create-pr fix/issue-42-x "a title" "$SANDBOX/at-body.md"
assert_not_contains "$OUTPUT" "[dry-run] az" "AC4 create-pr --dry-run prints no [dry-run] az line"

# ── AC5: an ordinary value still reaches az unchanged ────────────────────────
: > "$GH_LOG"
bash "$VCS" create-issue "a title" "$SANDBOX/body.md" --label "review@talos.invalid" >/dev/null 2>&1
assert_eq "0" "$?" "AC5 create-issue with label review@talos.invalid exits 0"
assert_contains "$(grep -F "$CI_CREATE" "$GH_LOG" | tail -1)" \
  "[--fields] [System.Tags=review@talos.invalid]" \
  "AC5 passes the label inside System.Tags unchanged"
: > "$GH_LOG"
bash "$VCS" create-pr fix/issue-42-x "a title" "$SANDBOX/at-line.md" >/dev/null 2>&1
assert_eq "0" "$?" "AC5 create-pr with an @ mid-line body exits 0"
assert_contains "$(grep -F "$PR_CREATE" "$GH_LOG" | tail -1)" \
  "[--description] [Bump @types/node to 22]" \
  "AC5 publishes that body verbatim as the description"

# ── AC6: the #1192 title guard still holds, on every dispatch path ───────────
refused "AC6 create-issue @<path> title" "$AT" create-issue "$AT" "$SANDBOX/body.md"
refused "AC6 create-issue x=@<path> title" "x=$AT" create-issue "x=$AT" "$SANDBOX/body.md"
refused "AC6 create-pr @<path> title" "$AT" create-pr fix/issue-42-x "$AT" "$SANDBOX/body.md"
refused "AC6 create-pr x=@<path> title" "x=$AT" create-pr fix/issue-42-x "x=$AT" "$SANDBOX/body.md"
refused "AC6 create-pr --draft @<path> title" "$AT" \
  create-pr fix/issue-42-x "$AT" "$SANDBOX/body.md" --draft
refused "AC6 create-pr --draft x=@<path> title" "x=$AT" \
  create-pr fix/issue-42-x "x=$AT" "$SANDBOX/body.md" --draft

# ── FIX (PR #1199 review): an absent or unreadable body file is refused ──────
# The prologue read made `create-pr <branch> <title>` (no body-file argument) and
# an unreadable body path publish an empty description and exit 0; on main the
# arm's `local body_file="$3"` aborted under `set -u` instead. Both verbs now
# refuse with _github's message, exit 1, before any `az` call.
missing_body() {  # missing_body <label> <args...>
  local label="$1" out rc
  shift
  : > "$GH_LOG"
  out="$(bash "$VCS" "$@" 2>"$SANDBOX/err")"; rc=$?
  OUTPUT="$out$(cat "$SANDBOX/err")"
  assert_eq "1" "$rc" "$label exits 1"
  assert_eq "" "$out" "$label prints nothing on stdout"
  assert_contains "$OUTPUT" "cannot read" "$label stderr says cannot read"
  assert_not_contains "$(cat "$GH_LOG")" "AZ ARGS:" "$label runs no az command"
}

mkdir -p "$SANDBOX/body.dir"
missing_body "FIX create-pr with no body-file argument" create-pr fix/issue-42-x "a title"
missing_body "FIX create-pr with a missing body file" create-pr fix/issue-42-x "a title" "$SANDBOX/no-such-body.md"
missing_body "FIX create-pr with a directory as body file" create-pr fix/issue-42-x "a title" "$SANDBOX/body.dir"
missing_body "FIX create-pr --dry-run with a missing body file" \
  --dry-run create-pr fix/issue-42-x "a title" "$SANDBOX/no-such-body.md"
assert_not_contains "$OUTPUT" "[dry-run] az" "FIX create-pr --dry-run prints no [dry-run] az line"
missing_body "FIX create-issue with a missing body file" create-issue "a title" "$SANDBOX/no-such-body.md"
missing_body "FIX create-issue --dry-run with a missing body file" \
  --dry-run create-issue "a title" "$SANDBOX/no-such-body.md"
assert_not_contains "$OUTPUT" "[dry-run] az" "FIX create-issue --dry-run prints no [dry-run] az line"

# Positive control: refusing an unreadable body must not refuse an empty one --
# an empty file is a deliberate empty description, not a malformed invocation.
: > "$GH_LOG"
printf '' > "$SANDBOX/empty-body.md"
bash "$VCS" create-pr fix/issue-42-x "a title" "$SANDBOX/empty-body.md" >/dev/null 2>&1
assert_eq "0" "$?" "FIX create-pr with an empty body file still creates"
assert_contains "$(cat "$GH_LOG")" "$PR_CREATE" "FIX an empty body still reaches az"
: > "$GH_LOG"
bash "$VCS" create-issue "a title" "$SANDBOX/empty-body.md" >/dev/null 2>&1
assert_eq "0" "$?" "FIX create-issue with an empty body file still creates"
assert_contains "$(cat "$GH_LOG")" "$CI_CREATE" "FIX an empty issue body still reaches az"

# ── AC7: a create-issue body starting with `@` is still handed over safely ───
: > "$GH_LOG"
bash "$VCS" create-issue "a title" "$SANDBOX/at-issue-body.md" >/dev/null 2>&1
assert_eq "0" "$?" "AC7 create-issue with an @-first body exits 0"
_ci_line="$(grep -F "$CI_CREATE" "$GH_LOG" | tail -1)"
assert_not_contains "$_ci_line" "[--description] [@" "AC7 the description never starts with @"
assert_contains "$_ci_line" "[--description] [<p>" "AC7 _md_to_html wraps the body as HTML"

finish
