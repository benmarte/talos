#!/usr/bin/env bash
# test-azure-title-at-file-1192.sh -- `az` reads a local file for an argument
# `@<file>` or `<key>=@<file>`, so the azure create-issue and create-pr adapters
# refuse such a title before any `az` call (#1192). Uses the tests/stubs/az stub;
# no credentials needed. Tests are named by the spec's criterion id (AC1 ...).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"

printf '{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}\n' > talos.pipeline.json
printf 'body\n' > "$SANDBOX/body.md"
printf 'file contents\n' > "$SANDBOX/local.txt"
AT="@$SANDBOX/local.txt"

# refused <label> <title> <args...>: run the verb; it must exit 2 with nothing on
# stdout, one stderr line naming the title and the `@` file form, and no az call.
refused() {
  local label="$1" title="$2" out rc err
  shift 2
  : > "$GH_LOG"
  out="$(bash "$VCS" "$@" 2>"$SANDBOX/err")"; rc=$?
  err="$(cat "$SANDBOX/err")"
  OUTPUT="$out$err"
  assert_eq "2" "$rc" "$label exits 2"
  assert_eq "" "$out" "$label prints nothing on stdout"
  assert_eq "1" "$(grep -c . "$SANDBOX/err")" "$label prints one stderr line"
  assert_contains "$err" "$title" "$label stderr names the title"
  assert_contains "$err" "@<file>" "$label stderr names the @ file form"
  assert_not_contains "$(cat "$GH_LOG")" "AZ ARGS:" "$label runs no az command"
}

# ── AC1 / AC2: create-pr ─────────────────────────────────────────────────────
refused "AC1 create-pr @<path>" "$AT" create-pr fix/issue-42-x "$AT" "$SANDBOX/body.md"
refused "AC2 create-pr x=@<path>" "x=$AT" create-pr fix/issue-42-x "x=$AT" "$SANDBOX/body.md"

# ── AC3: create-issue ────────────────────────────────────────────────────────
refused "AC3 create-issue @<path>" "$AT" create-issue "$AT" "$SANDBOX/body.md"
refused "AC3 create-issue x=@<path>" "x=$AT" create-issue "x=$AT" "$SANDBOX/body.md"

# ── AC4: --dry-run refuses too ───────────────────────────────────────────────
refused "AC4 create-pr --dry-run @<path>" "$AT" --dry-run create-pr fix/issue-42-x "$AT" "$SANDBOX/body.md"
assert_not_contains "$OUTPUT" "[dry-run] az" "AC4 create-pr --dry-run prints no [dry-run] az line"
refused "AC4 create-issue --dry-run @<path>" "$AT" --dry-run create-issue "$AT" "$SANDBOX/body.md"
assert_not_contains "$OUTPUT" "[dry-run] az" "AC4 create-issue --dry-run prints no [dry-run] az line"

# ── AC5: an @ elsewhere in the title, with no =@, still reaches az ───────────
for title in "Bump @types/node to 22" "mail me@"; do
  : > "$GH_LOG"
  bash "$VCS" create-pr fix/issue-42-x "$title" "$SANDBOX/body.md" >/dev/null 2>&1; rc=$?
  assert_eq "0" "$rc" "AC5 create-pr '$title' exits 0"
  assert_contains "$(grep 'AZ ARGS: \[repos\] \[pr\] \[create\]' "$GH_LOG")" "[--title] [$title]" \
    "AC5 create-pr passes '$title' to az unchanged"
  : > "$GH_LOG"
  bash "$VCS" create-issue "$title" "$SANDBOX/body.md" >/dev/null 2>&1; rc=$?
  assert_eq "0" "$rc" "AC5 create-issue '$title' exits 0"
  assert_contains "$(grep 'AZ ARGS: \[boards\] \[work-item\] \[create\]' "$GH_LOG")" "[--title] [$title]" \
    "AC5 create-issue passes '$title' to az unchanged"
done

finish
