#!/usr/bin/env bash
# test-pm-spec-checklist-refusal.sh -- a PM spec with no criteria checklist is
# refused at `done pm`, before any developer work, and the PM prompt shows the
# line form the parser reads. Stubs under make_sandbox: no GitHub, no LLM.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0

# The scripts, with pipeline-vcs.sh and the relays as one journaling stub.
GS="$SANDBOX/gs"
export STUB_DIR="$SANDBOX/stub"
mkdir -p "$GS" "$STUB_DIR"
cp "$TALOS_ROOT"/scripts/* "$GS/"
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  cat > "$GS/$s" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STUB_DIR/journal"
[ "${1:-}" != view-issue ] || cat "$STUB_DIR/issue.json"
prev=""
for a in "$@"; do
  if [ "$prev" = "--body-file" ] && [ -f "$a" ]; then cat "$a" > "$STUB_DIR/body"; fi
  prev="$a"
done
STUB
done
printf '%s' '{"vcs": {"provider": "github"}, "comments": {"enabled": false}}' > "$SANDBOX/talos.pipeline.json"
printf 'greet\n' > "$SANDBOX/summary.txt"

# run_pm <criterion line>: `done pm` on a spec holding that line.
run_pm() {
  rm -f "$STUB_DIR/journal" "$STUB_DIR/body"
  python3 -I -c 'import json, sys
spec = "**PM spec:** greet\n\n%s\n\n**Tests:** `tests/test-greet.sh`\n" % sys.argv[1]
print(json.dumps({"title": "t", "body": "", "labels": [], "comments": [{"body": spec}]}))' "$1" > "$STUB_DIR/issue.json"
  OUT="$(bash "$GS/talos.sh" done pm --issue 9 --summary-file "$SANDBOX/summary.txt" 2>/dev/null < /dev/null)"
}

run_pm '- AC1: `greet` prints hello (test)'
assert_contains "$OUT" "spec_check=criteria-missing" "AC1 plain bullets: the spec is refused"
assert_eq "next=fix-round stage=pm" "$(printf '%s\n' "$OUT" | tail -n 1)" "AC1 plain bullets: the PM again, no developer"
assert_contains "$(cat "$STUB_DIR/journal")" "record-attempt 9 pm" "AC1 plain bullets: the refusal is an attempt"
assert_contains "$(cat "$STUB_DIR/journal")" "label-issue 9 --add pipeline:confirmed --remove pipeline:dev" "AC1 plain bullets: back to pipeline:confirmed"
assert_contains "$(cat "$STUB_DIR/body" 2>/dev/null)" "no criteria checklist" "AC1 plain bullets: the comment names the missing checklist"

run_pm '- [ ] AC1 (test) `greet` prints hello'
assert_eq "next=continue" "$(printf '%s\n' "$OUT" | tail -n 1)" "AC2 a checklist spec goes on to the developer"
assert_not_contains "$OUT" "spec_check=" "AC2 a checklist spec is not refused"

_rc=0; grep -q -- '- \[ \] AC1 (test) ' "$TALOS_ROOT/.claude/agents/pm.md" || _rc=$?
assert_eq "0" "$_rc" "AC3 pm.md shows a literal criterion line"

finish
