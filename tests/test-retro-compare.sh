#!/usr/bin/env bash
# test-retro-compare.sh -- the retro comparison: once a filed proposal's change
# has merged and 10 more merges have landed, `talos.sh retro` says whether its
# figure got better or worse, and `retro.every_merges` runs that at intervals.
# Every ledger record and event is made up; the provider is a pipeline-vcs.sh
# stub, so no test reads or files a real issue.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
unset PIPELINE_CONFIG TALOS_ROLE TALOS_RUN_STARTED TALOS_RUN_PID TALOS_PROFILE TALOS_HARNESS

INST="$SANDBOX/inst"; FX="$SANDBOX/fx"
mkdir -p "$INST/scripts" "$INST/templates" "$FX" "$SANDBOX/tmp" "$SANDBOX/.git/talos"
cp "$TALOS_ROOT"/scripts/*.{sh,py} "$INST/scripts/" && cp -R "$TALOS_ROOT/templates/prompts" "$INST/templates/" || exit 1
cat > "$INST/scripts/pipeline-vcs.sh" <<'TALOS_CompareVcsStub4Hn8Rw'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FX/vcs.log"
case "$1" in
  create-issue)
    cp "$3" "$FX/body"
    echo "https://github.com/acme/widget/issues/41" ;;
  list-default-commits|list-regresses)
    [ -f "$FX/$1" ] || exit 1
    cat "$FX/$1" ;;
esac
TALOS_CompareVcsStub4Hn8Rw
export FX TMPDIR="$SANDBOX/tmp" RUNNER_LOG="$SANDBOX/runner.log"
export STUB_CLAUDE_TEXT_FILE="$FX/reply" PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LOG="$SANDBOX/.git/talos/events.jsonl"; LEDGER="$SANDBOX/.git/talos/retro-proposals.jsonl"
LAST="$SANDBOX/.git/talos/retro-last.json"

config() { printf '{"vcs": {"provider": "github", "repo": "acme/widget"}%s}\n' "$1" > "$PIPELINE_CONFIG"; }
# ev DAY EVENT ISSUE PR [EXTRA]: one event of 2026-11-DAY.
ev() {
  local role="$2"; [ "$2" != merged ] || role=orchestrator
  printf '{"ts": "2026-11-%sT10:00:00Z", "repo": "acme/widget", "event": "%s", "role": "%s", "issue": %s, "pr": %s%s}\n' \
    "$1" "$2" "$role" "$3" "$4" "${5:+, $5}" >> "$LOG"
}
# blocked DAY ISSUE PR: one reviewer block after an approval (the first pass holds).
blocked() {
  ev "$1" reviewer "$2" "$3" '"verdict": "APPROVED"'
  ev "$1" reviewer "$2" "$3" '"verdict": "CHANGES"'
}
# Ten merges before the landing: #77-#79 on day 01, then #81-#87 on days 02-08.
# #77-#79 share the 10th merge's time, so they are outside the window, ten
# blocks and all. #100-#102 land together on day 10 (pr 1000): the window's 10
# merged runs hold 10 blocks and 210 tokens. Then merges #1-#10 on days 11-20:
# issues 1 and 2 each took a fix round and a reviewer block; 200 tokens.
fixture() {
  : > "$LOG"
  local n day extra
  for n in 1 2 3 4 5 6 7 8 9 10; do ev 01 reviewer 77 770 '"verdict": "CHANGES"'; done
  for n in 77 78 79; do ev 01 merged "$n" "${n}0"; done
  for n in 1 2 3 4 5 6 7; do
    day="0$((n + 1))"; extra=""; [ "$n" != 1 ] || extra='"model": "m1", "tokens": 210'
    ev "$day" developer "8$n" "8${n}0" "$extra"
    blocked "$day" "8$n" "8${n}0"
    ev "$day" merged "8$n" "8${n}0"
  done
  for n in 100 101 102; do blocked 10 "$n" 1000; ev 10 merged "$n" 1000; done
  for n in 1 2 3 4 5 6 7 8 9 10; do
    day=$((n + 10)); extra=""; [ "$n" != 1 ] || extra='"model": "m1", "tokens": 200'
    ev "$day" developer "$n" "$((n + 10))" "$extra"
    if [ "$n" -le 2 ]; then
      ev "$day" developer "$n" "$((n + 10))"
      ev "$day" reviewer "$n" "$((n + 10))" '"verdict": "CHANGES"'
    fi
    ev "$day" reviewer "$n" "$((n + 10))" '"verdict": "APPROVED"'
    ev "$day" merged "$n" "$((n + 10))"
  done
}
# rec ISSUE FIGURE VALUE [MERGED]: one ledger record as `retro --propose` writes it.
rec() {
  printf '{"issue": %s, "cause": "test-gap", "figure": "%s", "value": %s%s, "ts": "2026-11-01T00:00:00Z"}\n' \
    "$1" "$2" "$3" "${4:+, \"merged\": $4}" >> "$LEDGER"
}
provider() {  # reverts-JSON regresses-JSON
  printf '%s\n' "$1" > "$FX/list-default-commits"; printf '%s\n' "$2" > "$FX/list-regresses"
}
retro() {
  : > "$FX/vcs.log"
  OUT="$(bash "$INST/scripts/talos.sh" retro "$@" 2>"$FX/err" </dev/null)"; RC=$?; ERR="$(cat "$FX/err")"
}
creates() { grep -c '^create-issue' "$FX/vcs.log"; }
compares() { printf '%s\n' "$OUT" | grep '^retro-compare: ' ; }
# compared ISSUE: [result, revert_issue] of that proposal's comparison line, or "none".
compared() {
  python3 -I -c '
import json, sys
rows = [r for r in map(json.loads, open(sys.argv[1])) if r.get("compared") == int(sys.argv[2])]
print(json.dumps([rows[0]["result"], rows[0]["revert_issue"]]) if len(rows) == 1 else "none" if not rows else "twice")' \
    "$LEDGER" "$1"
}

config ''
fixture
provider '[]' '[]'

# ── AC1 ──────────────────────────────────────────────────────────────────────
: > "$LEDGER"
# Filed over a quiet window (2 blocks in 20 merges, 0.1 per PR): the value at
# filing is not the value before.
rec 100 gates.reviewer.blocks 2 20
rec 101 stages.developer.m1.tokens 5000 10
rec 102 gates.reviewer.first_pass_rate 0.5 10
retro --json
assert_not_contains "$OUT" "retro-compare" "AC1 retro --json runs no comparison"
retro
assert_eq "0" "$RC" "AC1 retro exits 0 ($ERR)"
assert_contains "$OUT" "merged PRs: 23" "AC1 the report still prints first"
assert_contains "$OUT" "retro-compare: #100 gates.reviewer.blocks 1.0 -> 0.2: better" "AC1 before is the 10 merges before the landing, and a fall of more than 10% is better"
assert_contains "$OUT" "retro-compare: #101 stages.developer.m1.tokens 21.0 -> 20.0: no difference" "AC1 a figure within 10% is no difference"
assert_contains "$OUT" "retro-compare: #102 gates.reviewer.first_pass_rate 1.0 -> 0.8: worse" "AC1 a first-pass rate that fell is worse"
assert_contains "$OUT" "retro-compare: filed revert proposal #41" "AC1 worse files a revert proposal"
assert_eq "1" "$(creates)" "AC1 exactly one issue is filed"
assert_contains "$(grep '^create-issue' "$FX/vcs.log")" "create-issue retro revert: #102 test-gap on gates.reviewer.first_pass_rate " "AC1 the revert proposal's title"
assert_not_contains "$(cat "$FX/vcs.log")" "label" "AC1 the revert proposal has no label"
assert_contains "$(cat "$FX/body" 2>/dev/null)" "Nothing applies it: a person approves this proposal or closes it." "AC1 the body says a person decides"
assert_eq '["better", null] ["no difference", null] ["worse", 41]' "$(compared 100) $(compared 101) $(compared 102)" "AC1 each comparison is recorded, the revert issue's number with it"
retro
assert_eq "0:" "$(creates):$(compares)" "AC1 a second retro compares none of them again"

# ── AC2 ──────────────────────────────────────────────────────────────────────
blocks() { : > "$LEDGER"; rec 100 gates.reviewer.blocks 10 10; retro; }
provider '[{"subject": "Revert \"feat: x (#11)\"", "date": "2026-11-21"}]' '[]'
blocks
assert_eq "retro-compare: #100 gates.reviewer.blocks 1.0 -> 0.2: no difference (reverts or fix-forwards rose)" "$(compares)" "AC2 fewer blocks with more reverts is not better"
assert_eq '["no difference", null]:0' "$(compared 100):$(creates)" "AC2 it is recorded, and nothing is filed"
provider '[{"subject": "Revert \"feat: x (#11)\" (#25)", "date": "2026-11-21"}]' '[]'
blocks
assert_contains "$(compares)" "no difference (reverts or fix-forwards rose)" "AC2 a squash-merged revert of PR 11 counts against 11, not its own PR 25"
provider '[]' '[{"regresses": 12, "date": "2026-11-21"}]'
blocks
assert_contains "$(compares)" "no difference (reverts or fix-forwards rose)" "AC2 fewer blocks with more fix-forwards is not better"
provider '[{"subject": "Revert \"feat: x (#11)\"", "date": "2026-11-21"}]' '[{"regresses": 810, "date": "2026-11-09"}]'
blocks
assert_contains "$(compares)" "1.0 -> 0.2: better" "AC2 better stands when the rate is not above the one before landing"
provider '[{"subject": "Revert \"feat: x\" (#25)", "date": "2026-11-21"}, {"subject": "feat: x (#11)", "date": "2026-11-11"}]' '[]'
blocks
assert_contains "$(compares)" "no difference (reverts or fix-forwards rose)" "AC4 a revert with no number inside its quotes counts against PR 11, whose subject is that title"
rm -f "${FX:?}/list-regresses"
blocks
assert_contains "$(compares)" "unknown (reverts or fix-forwards unreadable)" "AC2 a failed provider read is unknown"
assert_eq "none" "$(compared 100)" "AC2 and writes no ledger line"
provider '[]' '[]'

# ── AC3 ──────────────────────────────────────────────────────────────────────
: > "$LEDGER"
rec null gates.reviewer.blocks 10 10
rec 200 gates.reviewer.blocks 10 10
rec 201 gates.reviewer.blocks 10 10
rec 77 gates.reviewer.blocks 10 10
ev 11 merged 201 2010
before="$(cat "$LEDGER")"
retro
assert_eq "retro-compare: #? gates.reviewer.blocks: not comparable (no issue number)
retro-compare: #200 gates.reviewer.blocks: pending (not landed)
retro-compare: #201 gates.reviewer.blocks: pending (9/10 merges since it landed)
retro-compare: #77 gates.reviewer.blocks: not comparable (no Talos merge before it landed)" "$(compares)" "AC3 each uncompared proposal says why"
assert_eq "0" "$(creates)" "AC3 no issue is filed"
assert_eq "$before" "$(cat "$LEDGER")" "AC3 no ledger line is written"

# ── AC4 ──────────────────────────────────────────────────────────────────────
: > "$LOG"; : > "$LEDGER"; : > "$RUNNER_LOG"
rec 200 merged 1
every() { OUT="$(bash "$INST/scripts/pipeline-retro.sh" every-merges 2>"$FX/err" </dev/null)"; RC=$?; ERR="$(cat "$FX/err")"; }
last() { [ -f "$LAST" ] && python3 -I -c 'import json, sys; print(json.load(open(sys.argv[1]))["merged"])' "$LAST" || echo absent; }
ran() { [ -n "$(compares)" ] && echo ran || echo idle; }
printf 'PROPOSALS: []\n' > "$FX/reply"
ev 01 merged 1 11; ev 02 merged 2 12
every
assert_eq "0:idle:absent" "$RC:$(ran):$(last)" "AC4 retro.every_merges unset runs nothing and writes no retro-last.json ($ERR)"
assert_eq "" "$OUT$ERR" "AC4 unset prints nothing"
config ', "retro": {"every_merges": 2}'
: > "$LOG"; ev 01 merged 1 11
every
assert_eq "idle:absent" "$(ran):$(last)" "AC4 one merge of two: not yet"
ev 02 merged 2 12
every
assert_eq "0:ran:2" "$RC:$(ran):$(last)" "AC4 two merges: the retro runs ($ERR)"
ev 03 merged 3 13
every
assert_eq "idle:2" "$(ran):$(last)" "AC4 one merge since the last retro: not again"
ev 04 merged 4 14
every
assert_eq "ran:4" "$(ran):$(last)" "AC4 two more merges: it runs again"
assert_eq "" "$(cat "$RUNNER_LOG")" "AC4 without retro.propose no model runs"
config ', "retro": {"every_merges": 2, "propose": true}'
ev 05 merged 5 15; ev 06 merged 6 16
every
assert_contains "$OUT" "retro-propose: filed=0" "AC4 with retro.propose true, propose runs too ($ERR)"

finish
