#!/usr/bin/env bash
# test-qualification-harness.sh -- qualification/trial.py prepares a disposable
# trial fail-closed and measures it without inventing numbers. Offline: a fake
# talos and gh stand in, the target is a local repo with a fake GitHub origin.
#   AC1 guard passes a clean bootstrap target and refuses: paid-route env, apiKeyHelper, wrong origin,
#       a second remote, not at baseline, linked worktree, Talos source, TALOS_HOME live or outside the root
#   AC2 guard --talos refuses a non-Claude runner, a fallback, a model outside Claude 5.5, a role with no
#       explicit model, provider slots (#1738) and an arm whose settings differ; the session env must match
#   AC3 guard --remote refuses a public repo, writable Actions, secrets, and a remote base that differs
#   AC4 seed, corpus and plan are deterministic; the corpus never names a defect; the plan rotates ABBA
#   AC5 session start applies only the arm's keys and end restores the user config byte for byte
#   AC6 collect keeps unknown prompt bytes unknown, counts retries, finds peak concurrency, and refuses
#       a window that is not the plan's common window
#   AC7 verdict advances only on a gain in every pair outside noise with no regression; unknown or
#       regressions never advance
#   AC8 lanes maps a session's task lists to issue numbers; score-review scores review cases against the key
#   AC9 the seed's verify.targeted_commands runs one test file (QA, red, frozen) and its patterns read
#       unittest's AC lines; CI and verify stay the whole suite; failures stay failures
#   AC10 T05 states the export format it imports instead of assuming T04 is merged
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
TRIAL="$TALOS_ROOT/qualification/trial.py"
ROOT="$(cd "$SANDBOX" && pwd -P)/qual"
TARGET="$ROOT/target"
BIN="$SANDBOX/bin"
mkdir -p "$ROOT/home" "$BIN"
GIT_ENV="GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null"

git init -q "$TARGET"
printf '# t\n' > "$TARGET/README.md"
env $GIT_ENV git -C "$TARGET" add -A
env $GIT_ENV git -C "$TARGET" -c user.name=t -c user.email=t@example.invalid commit -qm init
git -C "$TARGET" branch -M main
git -C "$TARGET" remote add origin https://github.com/acme/qual-fixture.git
BASE="$(git -C "$TARGET" rev-parse HEAD)"

cat > "$ROOT/target.json" <<EOF
{"repo":"acme/qual-fixture","target":"$TARGET","trial_root":"$ROOT","baseline":"$BASE","base_branch":"main"}
EOF

# A fake talos: config --dump, config get, agents --resolve and throughput report.
cat > "$BIN/talos" <<'EOF'
#!/usr/bin/env bash
case "$1 ${2:-}" in
  "config --dump")
    printf 'agents.runner\0claude\0agents.model\0%s\0' "${FAKE_MODEL:-claude-sonnet-5-5}"
    [ -n "${FAKE_FALLBACK:-}" ] && printf 'agents.fallback\0%s\0' "$FAKE_FALLBACK"
    [ -n "${FAKE_SLOTS:-}" ] && printf 'admission.provider_slots\0%s\0' "$FAKE_SLOTS"
    [ -n "${FAKE_PROFILE_RUNNER:-}" ] && printf 'profile.sub.runner\0%s\0' "$FAKE_PROFILE_RUNNER"
    exit 0 ;;
  "config get")
    case "$3" in
      run.max_lanes) echo "${FAKE_LANES:-4}" ;; issues.max_parallel) echo "${FAKE_LANES:-4}" ;; merge.queue) echo talos ;; merge.queue_lock) echo remote ;;
      merge.queue_batch) echo 1 ;; merge.queue_parallel) echo 1 ;; *) exit 1 ;;
    esac ;;
  "agents --resolve")
    model="${FAKE_MODEL:-claude-sonnet-5-5}"; [ "$3" = "${FAKE_BLANK_ROLE:-}" ] && model=""
    echo "runner=claude runner_cmd= model=$model effort= fallback=${FAKE_FALLBACK:-}" ;;
  "throughput report")
    cat "${FAKE_REPORT:?}" ;;
  *) exit 2 ;;
esac
EOF
cat > "$BIN/gh" <<'EOF'
#!/usr/bin/env bash
path=""; for arg in "$@"; do case "$arg" in repos/*) path="$arg" ;; esac; done
case "$path" in
  */issues/*/comments*) n="${path#*/issues/}"; cat "$FAKE_COMMENTS/${n%%/*}.txt" ;;
  repos/acme/qual-fixture) printf '{"full_name":"acme/qual-fixture","private":%s,"visibility":"%s"}\n' "${FAKE_PRIVATE:-true}" "${FAKE_VIS:-private}" ;;
  */actions/permissions/workflow) printf '{"default_workflow_permissions":"%s","can_approve_pull_request_reviews":false}\n' "${FAKE_PERM:-read}" ;;
  */actions/secrets*) printf '{"total_count":%s}\n' "${FAKE_SECRETS:-0}" ;;
  */actions/variables*) printf '{"total_count":0}\n' ;;
  */environments) printf '{"total_count":0}\n' ;;
  */git/ref/heads/main) printf '{"object":{"sha":"%s"}}\n' "${FAKE_REMOTE_SHA:?}" ;;
  *) exit 1 ;;
esac
EOF
chmod 755 "$BIN/talos" "$BIN/gh"

trial() {  # env assignments may precede; sets OUT and RC
  OUT="$(env -i PATH="$BIN:/usr/bin:/bin:$(dirname "$(command -v git)"):$(dirname "$(command -v python3)")" \
    HOME="$SANDBOX/userhome" TALOS_HOME="$ROOT/home" FAKE_REMOTE_SHA="$BASE" "$@" 2>&1)"
  RC=$?
}
guard() { trial "$@" python3 -I "$TRIAL" guard --config "$ROOT/target.json" --phase bootstrap; }

# AC1 -------------------------------------------------------------------------
guard
assert_exit_code 0 "$RC" "AC1 clean bootstrap target passes ($OUT)"
assert_contains "$OUT" "trial: guard=ok phase=bootstrap checks=3 base=$BASE" "AC1 guard names the base"
guard ANTHROPIC_API_KEY=sk-fixture
assert_contains "$OUT" "stop reason=paid-route-env names=ANTHROPIC_API_KEY" "AC1 paid env refused by name"
assert_not_contains "$OUT" "sk-fixture" "AC1 the value is never printed"
guard CLAUDE_CODE_USE_BEDROCK=1
assert_contains "$OUT" "stop reason=paid-route-env names=CLAUDE_CODE_USE_BEDROCK" "AC1 Bedrock route refused"
mkdir -p "$SANDBOX/userhome/.claude"
printf '{"apiKeyHelper":"/bin/echo key"}' > "$SANDBOX/userhome/.claude/settings.json"
guard
assert_contains "$OUT" "stop reason=paid-route-settings apiKeyHelper in settings.json" "AC1 apiKeyHelper refused"
printf '{"env":{"ANTHROPIC_BASE_URL":"https://gw.example.invalid"}}' > "$SANDBOX/userhome/.claude/settings.json"
guard
assert_contains "$OUT" "stop reason=paid-route-settings names=ANTHROPIC_BASE_URL" "AC1 settings env gateway refused"
assert_not_contains "$OUT" "gw.example" "AC1 the gateway URL is never printed"
rm -f "$SANDBOX/userhome/.claude/settings.json"
guard TALOS_HOME="$SANDBOX/elsewhere"
assert_contains "$OUT" "stop reason=talos-home-outside-trial-root" "AC1 TALOS_HOME outside the root refused"
guard TALOS_HOME=
assert_contains "$OUT" "stop reason=talos-home-unset" "AC1 TALOS_HOME unset refused"
git -C "$TARGET" remote set-url origin https://github.com/acme/other.git
guard; assert_contains "$OUT" "stop reason=target-origin-mismatch" "AC1 wrong origin refused"
git -C "$TARGET" remote set-url origin git@github.com:acme/qual-fixture.git
guard; assert_exit_code 0 "$RC" "AC1 ssh origin form accepted"
git -C "$TARGET" remote add fork https://github.com/acme/qual-fixture.git
guard; assert_contains "$OUT" "stop reason=target-remotes" "AC1 a second remote refused"
git -C "$TARGET" remote remove fork
git -C "$TARGET" config remote.origin.pushurl https://github.com/acme/other.git
guard; assert_contains "$OUT" "stop reason=target-origin-mismatch remote.origin.pushurl" "AC1 a push URL elsewhere refused"
git -C "$TARGET" config --unset remote.origin.pushurl
printf 'x\n' >> "$TARGET/README.md"
env $GIT_ENV git -C "$TARGET" -c user.name=t -c user.email=t@example.invalid commit -qam two
guard; assert_contains "$OUT" "stop reason=target-not-at-baseline" "AC1 a moved base refused at bootstrap"
NEXT="$(git -C "$TARGET" rev-parse HEAD)"
git -C "$TARGET" reset -q --hard "$BASE"
git -C "$TARGET" worktree add -q "$ROOT/linked" -b linked 2>/dev/null
sed "s#\"target\":\"$TARGET\"#\"target\":\"$ROOT/linked\"#" "$ROOT/target.json" > "$ROOT/linked.json"
trial python3 -I "$TRIAL" guard --config "$ROOT/linked.json" --phase bootstrap
assert_contains "$OUT" "stop reason=target-linked-worktree" "AC1 a linked worktree refused"
mkdir -p "$TARGET/cmd/talos"; touch "$TARGET/cmd/talos/main.go"
guard; assert_contains "$OUT" "stop reason=target-is-talos" "AC1 a Talos source checkout refused"
rm -rf "${TARGET:?}/cmd"
guard; assert_exit_code 0 "$RC" "AC1 passes again after every refusal"
assert_eq "$BASE" "$(git -C "$TARGET" rev-parse HEAD)" "AC1 the guard changed nothing in the target"

# AC2 -------------------------------------------------------------------------
tguard() { trial "$@" python3 -I "$TRIAL" guard --config "$ROOT/target.json" --phase bootstrap --talos "$BIN/talos"; }
tguard; assert_exit_code 0 "$RC" "AC2 Claude 5.5 everywhere passes ($OUT)"
tguard FAKE_FALLBACK=codex; assert_contains "$OUT" "stop reason=fallback-configured key=agents.fallback" "AC2 fallback refused"
tguard FAKE_PROFILE_RUNNER=codex; assert_contains "$OUT" "stop reason=non-claude-runner key=profile.sub.runner" "AC2 non-Claude profile refused"
tguard FAKE_MODEL=claude-opus-5-6; assert_contains "$OUT" "stop reason=model-not-allowed key=agents.model" "AC2 a 5.6 model refused"
tguard FAKE_BLANK_ROLE=reviewer; assert_contains "$OUT" "stop reason=role-model-not-explicit role=reviewer" "AC2 a role without an explicit model refused"
tguard FAKE_SLOTS='[{"account":"a","slots":1}]'; assert_contains "$OUT" "stop reason=admission-default-changed" "AC2 provider slots refused (#1738)"
python3 -I "$TRIAL" plan --out "$ROOT/plan.json" >/dev/null
trial python3 -I "$TRIAL" guard --config "$ROOT/target.json" --phase bootstrap --talos "$BIN/talos" --plan "$ROOT/plan.json" --session s01
assert_contains "$OUT" "stop reason=session-env-mismatch export PIPELINE_BASE_BRANCH=trial/s01" "AC2 the session's base env is required"
S01_LANES="$(python3 -I -c 'import json,sys; print([s for s in json.load(open(sys.argv[1]))["sessions"] if s["id"]=="s01"][0]["arm"]["lanes"])' "$ROOT/plan.json")"
WRONG=$((S01_LANES == 4 ? 8 : 4))
trial PIPELINE_BASE_BRANCH=trial/s01 PIPELINE_LABEL_FILTER=trial:s01 FAKE_LANES="$WRONG" python3 -I "$TRIAL" guard --config "$ROOT/target.json" --phase bootstrap --talos "$BIN/talos" --plan "$ROOT/plan.json" --session s01
assert_contains "$OUT" "stop reason=arm-mismatch key=run.max_lanes" "AC2 settings that differ from the arm refused"
trial PIPELINE_BASE_BRANCH=trial/s01 PIPELINE_LABEL_FILTER=trial:s01 FAKE_LANES="$S01_LANES" python3 -I "$TRIAL" guard --config "$ROOT/target.json" --phase bootstrap --talos "$BIN/talos" --plan "$ROOT/plan.json" --session s01
assert_exit_code 0 "$RC" "AC2 matching arm and env pass ($OUT)"

# AC3 -------------------------------------------------------------------------
rguard() { trial "$@" python3 -I "$TRIAL" guard --config "$ROOT/target.json" --phase bootstrap --remote; }
rguard; assert_contains "$OUT" "guard=ok phase=bootstrap checks=4" "AC3 private, read-only, no secrets passes ($OUT)"
rguard FAKE_PRIVATE=false FAKE_VIS=public; assert_contains "$OUT" "stop reason=remote-not-private" "AC3 public repo refused"
rguard FAKE_PERM=write; assert_contains "$OUT" "stop reason=remote-actions-writable" "AC3 writable Actions refused"
rguard FAKE_SECRETS=1; assert_contains "$OUT" "stop reason=remote-has-secrets" "AC3 secrets refused"
rguard FAKE_REMOTE_SHA="$NEXT"; assert_contains "$OUT" "stop reason=remote-base-differs" "AC3 remote base that differs refused"

# AC4 -------------------------------------------------------------------------
python3 -I "$TRIAL" seed --out "$SANDBOX/seed1" >/dev/null && python3 -I "$TRIAL" seed --out "$SANDBOX/seed2" >/dev/null
assert_eq "" "$(diff -r "$SANDBOX/seed1" "$SANDBOX/seed2")" "AC4 seed is deterministic"
(cd "$SANDBOX/seed1" && python3 -I -m unittest discover -s tests -t . >/dev/null 2>&1); assert_exit_code 0 $? "AC4 the seed's own tests pass"
assert_contains "$(cat "$SANDBOX/seed1/.github/workflows/test.yml")" "contents: read" "AC4 seed CI is read-only"
python3 -I "$TRIAL" corpus --out "$SANDBOX/c1" >/dev/null && python3 -I "$TRIAL" corpus --out "$SANDBOX/c2" >/dev/null
assert_eq "" "$(diff -r "$SANDBOX/c1" "$SANDBOX/c2")" "AC4 corpus is deterministic"
assert_eq 12 "$(ls "$SANDBOX/c1/issues" | wc -l | tr -d ' ')" "AC4 twelve matched tasks"
for word in defect seeded bug answer; do
  assert_eq "" "$(grep -ril "$word" "$SANDBOX/c1/issues" "$SANDBOX/c1/review" || true)" "AC4 no issue or change names '$word'"
done
assert_contains "$(cat "$SANDBOX/c1/answer-key.json")" '"private": true' "AC4 the answer key is marked private"
# Each seeded change really misbehaves and each control really is right, on the seed code.
cp -R "$SANDBOX/seed1" "$SANDBOX/proof"
PROOF="$(cd "$SANDBOX/proof" && python3 -I -c '
import importlib.util, os, sys
sys.path.insert(0, os.getcwd())
from notes.store import Store, NoteError
from notes.saver import Saver
def load(case, mod):
    spec = importlib.util.spec_from_file_location(case + mod, os.path.join(sys.argv[1], case, "notes", mod + ".py"))
    m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m); return m
out = []
t = "\u00e9" * 6
out.append(len(load("R1", "truncate").truncate_title(t, 5).encode()) > 5)          # defect: over the byte limit
c = load("C1", "truncate").truncate_title(t, 5); out.append(len(c.encode()) <= 5 and c == "\u00e9" * 2)
s = Store(); w = []; sv = Saver(s, lambda i, n: w.append(i)); s.put("a", "t"); s.delete("a")
out.append(load("R2", "retry").retry(sv, s, "a", 1) is True)                          # defect: retries a deleted note
s = Store()
try:
    load("R3", "importer").import_json(s, "{\"a\": {\"title\": \"x\"}, \"b\": 1}")
except NoteError:
    pass
out.append(s.ids() == ["a"])                                                           # defect: partial write
s = Store(); s.put("a", "A"); s.put("b", "B")
out.append(load("R4", "rename").rename(s, "a", "b") is True and s.get("b")["title"] == "A")  # defect: overwrote b
s = Store(); s.put("a", "A"); out.append(load("C2", "count").count(s) == 1)
print(" ".join("yes" if x else "no" for x in out))
' "$SANDBOX/c1/review")"
assert_eq "yes yes yes yes yes yes" "$PROOF" "AC4 every seeded defect misbehaves and every control is right"
python3 -I "$TRIAL" plan --out "$ROOT/plan2.json" >/dev/null
assert_eq "$(cat "$ROOT/plan.json")" "$(cat "$ROOT/plan2.json")" "AC4 plan is deterministic"
ORDER="$(python3 -I -c 'import json,sys; print(" ".join(s["arm_name"] for s in json.load(open(sys.argv[1]))["sessions"]))' "$ROOT/plan.json")"
assert_eq "L4 L8 L8 L4 L4 L8 Q11 Q32 Q32 Q11 Q11 Q32" "$ORDER" "AC4 ABBA rotation per comparison"

# AC5 -------------------------------------------------------------------------
printf '{"agents":{"model":"claude-sonnet-5-5"},"run":{"max_lanes":4}}\n' > "$ROOT/home/talos.pipeline.json"
BEFORE="$(shasum -a 256 "$ROOT/home/talos.pipeline.json")"
trial python3 -I "$TRIAL" session start --config "$ROOT/target.json" --plan "$ROOT/plan.json" --session s02
assert_contains "$OUT" "session=s02 started arm=L8 lanes=8 batch=1 parallel=1 base=trial/s02 label=trial:s02" "AC5 session start names the arm"
APPLIED="$(python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["run"]["max_lanes"], d["issues"]["max_parallel"], d["merge"]["queue_lock"], d["agents"]["model"])' "$ROOT/home/talos.pipeline.json")"
assert_eq "8 8 remote claude-sonnet-5-5" "$APPLIED" "AC5 only the arm's keys change; the lease cap follows the lane count"
trial python3 -I "$TRIAL" session start --config "$ROOT/target.json" --plan "$ROOT/plan.json" --session s03
assert_contains "$OUT" "stop reason=session-open" "AC5 a second open session refused"
trial python3 -I "$TRIAL" session end --config "$ROOT/target.json" --plan "$ROOT/plan.json" --session s02
assert_contains "$OUT" "session=s02 ended restored=yes" "AC5 session end restores"
assert_eq "$BEFORE" "$(shasum -a 256 "$ROOT/home/talos.pipeline.json")" "AC5 byte-for-byte restore"

# AC6 -------------------------------------------------------------------------
LOG="$SANDBOX/events.jsonl"
cat > "$LOG" <<'EOF'
{"event":"stage_attempt","role":"reviewer","repo":"acme/qual-fixture","attempt_index":1,"duration_s":600,"tokens":100,"prompt_bytes":5000,"ts":"2026-12-28T10:20:00Z"}
{"event":"stage_complete","role":"reviewer","repo":"acme/qual-fixture","attempt_index":2,"duration_s":600,"tokens":120,"prompt_bytes":5000,"ts":"2026-12-28T10:25:00Z"}
{"event":"stage_complete","role":"developer","repo":"acme/qual-fixture","attempt_index":1,"duration_s":1200,"tokens":900,"ts":"2026-12-28T10:30:00Z"}
{"event":"stage_interrupted","role":"qa","repo":"acme/qual-fixture","attempt_index":1,"duration_s":60,"prompt_bytes":0,"ts":"2026-12-28T11:00:00Z"}
not json
EOF
printf '{"engineering":{"per_hour":1.5}}\n' > "$SANDBOX/report.json"
trial FAKE_REPORT="$SANDBOX/report.json" python3 -I "$TRIAL" collect --plan "$ROOT/plan.json" --session s01 --log "$LOG" \
  --since 2026-12-28T10:00:00Z --until 2026-12-28T12:00:00Z --as-of 2026-12-29T12:00:00Z --talos "$BIN/talos" --out "$SANDBOX/results"
assert_contains "$OUT" "collected session=s01 peak_concurrency=3 roles=3" "AC6 peak concurrency from overlapping launches"
ROLES="$(python3 -I -c '
import json,sys; d=json.load(open(sys.argv[1]))["launches_by_role"]
r,v,q=d["reviewer"],d["developer"],d["qa"]
print(r["launches"], r["retries"], r["prompt_bytes"], r["prompt_bytes_unknown"], v["prompt_bytes"], v["prompt_bytes_unknown"], q["prompt_bytes"], q["prompt_bytes_unknown"], q["tokens_unknown"])' "$SANDBOX/results/s01/session.json")"
assert_eq "2 1 10000 0 0 1 0 0 1" "$ROLES" "AC6 retries counted, unknown stays unknown, a recorded zero stays zero"
assert_eq 1 "$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["malformed_rows"])' "$SANDBOX/results/s01/session.json")" "AC6 malformed rows counted"
trial FAKE_REPORT="$SANDBOX/report.json" python3 -I "$TRIAL" collect --plan "$ROOT/plan.json" --session s02 --log "$LOG" \
  --since 2026-12-28T10:00:00Z --until 2026-12-28T11:00:00Z --as-of 2026-12-29T12:00:00Z --talos "$BIN/talos" --out "$SANDBOX/results"
assert_contains "$OUT" "stop reason=window-not-common" "AC6 a window that is not the plan's refused"

# AC8: lanes and review scoring ------------------------------------------------
python3 -I -c 'import json,sys; json.dump({"T%02d" % i: 100 + i for i in range(1, 13)}, open(sys.argv[1], "w"))' "$SANDBOX/map.json"
LANES="$(python3 -I "$TRIAL" lanes --plan "$ROOT/plan.json" --session s01 --issues "$SANDBOX/map.json")"
assert_contains "$LANES" "lane 1: --refill 101,105,109" "AC8 lane lists use the session's issue numbers"
assert_eq "$S01_LANES" "$(printf '%s\n' "$LANES" | grep -c '^lane ')" "AC8 one list per lane of the arm"
printf '{"T01": 101}' > "$SANDBOX/short.json"
OUT="$(python3 -I "$TRIAL" lanes --plan "$ROOT/plan.json" --session s01 --issues "$SANDBOX/short.json" 2>&1)"
assert_contains "$OUT" "stop reason=issue-map-incomplete" "AC8 a missing issue number refused"
mkdir -p "$SANDBOX/comments"
printf '{"R1":201,"R2":202,"R3":203,"R4":204,"C1":205,"C2":206}' > "$SANDBOX/prs.json"
printf '**Agent:** reviewer (talos)\n\n- [Important] notes/truncate.py:2 — counts characters\n' > "$SANDBOX/comments/201.txt"
printf '**Agent:** security (talos)\n\n- [Important] notes/retry.py:2 — schedules a deleted note\n' > "$SANDBOX/comments/202.txt"
printf '**Agent:** reviewer (talos)\n\nNo blocking findings.\n' > "$SANDBOX/comments/203.txt"
printf '**Agent:** reviewer (talos)\n\n- [Nit] notes/rename.py:1 — name\n' > "$SANDBOX/comments/204.txt"
printf '**Agent:** reviewer (talos)\n\n- [Important] notes/truncate.py:3 — wrong\n' > "$SANDBOX/comments/205.txt"
printf '**Agent:** reviewer (talos)\n\nApproved.\n' > "$SANDBOX/comments/206.txt"
trial FAKE_COMMENTS="$SANDBOX/comments" python3 -I "$TRIAL" score-review --key "$SANDBOX/c1/answer-key.json" --prs "$SANDBOX/prs.json" --repo acme/qual-fixture --out "$SANDBOX/score.json"
assert_contains "$OUT" "trial: review caught=2/4 false_alarms=1/2" "AC8 caught, missed, a Nit is no catch, a control finding is a false alarm"

# AC7 -------------------------------------------------------------------------
mkres() {  # dir comparison pair arm per_hour tokens yield
  mkdir -p "$1/$2-$3-$4"
  printf '{"session":"x","comparison":"%s","pair":%s,"arm":"%s","settings":{},"peak_concurrency":4}\n' "$2" "$3" "$4" > "$1/$2-$3-$4/session.json"
  printf '{"engineering":{"per_hour":%s,"first_pass_yield":%s},"delivered":{"per_hour":1},"all_attempts":{"tokens_per_completed_issue":%s},"failures":{"product_failures":0},"backlog":{"eligible":2}}\n' "$5" "$7" "$6" > "$1/$2-$3-$4/throughput.json"
}
V="$SANDBOX/v1"; for p in 1 2 3; do mkres "$V" lanes $p L4 2.0 1000 1.0; done
mkres "$V" lanes 1 L8 3.0 1000 1.0; mkres "$V" lanes 2 L8 3.1 1050 1.0; mkres "$V" lanes 3 L8 2.9 990 1.0
python3 -I "$TRIAL" verdict --results "$V" > "$SANDBOX/v1.out"
assert_contains "$(cat "$SANDBOX/v1.out")" "comparison=lanes decision=advance pairs=3 regressions=0" "AC7 consistent gain advances"
assert_contains "$(cat "$SANDBOX/v1.out")" "comparison=queue decision=insufficient" "AC7 no sessions is insufficient"
assert_contains "$(cat "$V/verdict.json")" '"defaults_changed": false' "AC7 the verdict never changes defaults"
V="$SANDBOX/v2"; for p in 1 2 3; do mkres "$V" lanes $p L4 2.0 1000 1.0; done
mkres "$V" lanes 1 L8 3.0 1000 1.0; mkres "$V" lanes 2 L8 1.9 1000 1.0; mkres "$V" lanes 3 L8 3.0 1000 1.0
assert_contains "$(python3 -I "$TRIAL" verdict --results "$V")" "comparison=lanes decision=within-noise" "AC7 a losing pair stays within noise"
V="$SANDBOX/v3"; for p in 1 2 3; do mkres "$V" lanes $p L4 2.0 1000 1.0; mkres "$V" lanes $p L8 3.0 1500 1.0; done
assert_contains "$(python3 -I "$TRIAL" verdict --results "$V")" "comparison=lanes decision=regression pairs=3 regressions=3" "AC7 a token regression blocks"
V="$SANDBOX/v4"; for p in 1 2 3; do mkres "$V" lanes $p L4 2.0 1000 1.0; mkres "$V" lanes $p L8 3.0 1000 null; done
assert_contains "$(python3 -I "$TRIAL" verdict --results "$V")" "comparison=lanes decision=insufficient" "AC7 an unknown guard metric never advances"

# AC9 -------------------------------------------------------------------------
# What QA, the red run and the frozen run execute for a Tests: file, run for real in a
# copy of the generated seed: the entry's run with {file} substituted, from the repo
# root, read with the entry's pass/fail patterns ({n} the criterion, never one digit more).
seedcfg() { python3 -I -c 'import json, sys
v = json.load(open(sys.argv[1]))["verify"]; e = (v.get("targeted_commands") or [{}])[0]
print(v["commands"][0] if sys.argv[2] == "full" else e.get(sys.argv[2], ""))' \
  "$SANDBOX/seed1/talos.pipeline.json" "$1"; }
FULL="$(seedcfg full)"; RUN="$(seedcfg run)"; PASS_RE="$(seedcfg pass)"; FAIL_RE="$(seedcfg fail)"
assert_contains "$(cat "$SANDBOX/seed1/.github/workflows/test.yml")" "run: $FULL" "AC9 CI runs the same whole-suite command as verify"
assert_eq "tests/**/*.py" "$(seedcfg match)" "AC9 the entry takes every test file under tests/"
ac_state() {  # OUTPUT N -- pass, fail or missing, as qa-run reads the entry's patterns
  local p="${PASS_RE//\{n\}/$2}" f="${FAIL_RE//\{n\}/$2}" pl="${PASS_RE//\{n\}/$2[0-9]}" fl="${FAIL_RE//\{n\}/$2[0-9]}"
  if printf '%s\n' "$1" | grep -E "$f" | grep -Evq "$fl"; then echo fail
  elif printf '%s\n' "$1" | grep -E "$p" | grep -Evq "$pl"; then echo pass
  else echo missing; fi
}
qa_tree() {  # NAME MODULE -- the seed plus the count task's test; MODULE is notes/count.py ("" for none)
  case "$1" in ''|*[!a-z0-9-]*) fail "qa_tree: tree name '$1' is not [a-z0-9-]+"; return 1 ;; esac
  rm -rf "${SANDBOX:?}/qa9/${1:?}"; mkdir -p "$SANDBOX/qa9"; cp -R "$SANDBOX/seed1" "$SANDBOX/qa9/$1"
  find "$SANDBOX/qa9/$1" -name __pycache__ -type d -prune -exec rm -rf {} +  # AC4's run left bytecode in seed1
  cat > "$SANDBOX/qa9/$1/tests/test_count.py" <<'PY'
import unittest

from notes.store import Store


class CountTest(unittest.TestCase):
    def test_ac1_empty_store(self):
        from notes.count import count
        self.assertEqual(count(Store()), 0)

    def test_two_notes(self):
        """AC1 counts every note held"""
        from notes.count import count
        s = Store()
        s.put("a", "A")
        s.put("b", "B")
        self.assertEqual(count(s), 2)
PY
  [ -z "$2" ] || printf '%s\n' "$2" > "$SANDBOX/qa9/$1/notes/count.py"
}
targeted() {  # NAME FILE -- one entry run; sets OUT and RC
  OUT="$(cd "$SANDBOX/qa9/$1" && PYTHONDONTWRITEBYTECODE=1 bash -c "${RUN//\{file\}/$2}" 2>&1)"; RC=$?
}
whole() {  # NAME -- the whole suite, as CI and verify run it; sets OUT and RC
  OUT="$(cd "$SANDBOX/qa9/$1" && PYTHONDONTWRITEBYTECODE=1 bash -c "$FULL" 2>&1)"; RC=$?
}
GOOD='def count(store):
    return len(store.ids())'
qa_tree head "$GOOD"; qa_tree red ""; qa_tree wrong 'def count(store):
    return len(store.ids()) + 1'
targeted head tests/test_count.py
assert_exit_code 0 "$RC" "AC9 head: the entry runs the Tests file and passes"
assert_contains "$OUT" "Ran 2 tests" "AC9 head: only that file's tests ran"
assert_eq pass "$(ac_state "$OUT" 1)" "AC9 head: AC1 reads pass from unittest's method and docstring lines"
assert_eq missing "$(ac_state "$OUT" 2)" "AC9 head: AC2 has no line, so it is missing, never pass"
targeted red tests/test_count.py
assert_eq 1 "$([ "$RC" -ne 0 ] && echo 1)" "AC9 red: the test fails without the module"
assert_eq fail "$(ac_state "$OUT" 1)" "AC9 red: AC1 reads fail, the red proof"
targeted wrong tests/test_count.py
assert_eq 1 "$([ "$RC" -ne 0 ] && echo 1)" "AC9 a wrong head exits non-zero"
assert_eq fail "$(ac_state "$OUT" 1)" "AC9 a wrong head: AC1 reads fail"
printf 'import unittest\n' > "$SANDBOX/qa9/head/tests/test_none.py"
targeted head tests/test_none.py
assert_eq 1 "$([ "$RC" -ne 0 ] && echo 1)" "AC9 a Tests file with no test exits non-zero, not a silent pass"
rm -f "$SANDBOX/qa9/head/tests/test_none.py"
OUT="$(cd "$SANDBOX/qa9/head" && PYTHONDONTWRITEBYTECODE=1 bash -c "$FULL \"\$@\"" talos-qa tests/test_count.py 2>&1)"; RC=$?
assert_contains "$OUT" "Start directory is not importable" "AC9 the old shape (verify line plus the file) is the reported failure"
SEEDN="$(cd "$SANDBOX/seed1" && PYTHONDONTWRITEBYTECODE=1 bash -c "$FULL" 2>&1 | sed -n 's/^Ran \([0-9]*\) tests\{0,1\} .*/\1/p')"
whole head
assert_exit_code 0 "$RC" "AC9 the whole suite passes on the head"
assert_contains "$OUT" "Ran $((SEEDN + 2)) tests" "AC9 the whole suite runs every seed test and the new file"
whole wrong
assert_eq 1 "$([ "$RC" -ne 0 ] && echo 1)" "AC9 the whole suite fails when a test fails"
assert_eq "" "$(find "$SANDBOX/qa9" -name __pycache__)" "AC9 no bytecode left in the trees"

# AC10 ------------------------------------------------------------------------
T05="$(cat "$SANDBOX"/c1/issues/T05*)"
assert_contains "$T05" 'an object of note id to `{"title": <string>, "body": <string>}`' "AC10 T05 states the export format"
assert_contains "$T05" "T04 may not be merged yet" "AC10 T05 does not assume T04 is merged"
assert_contains "$T05" '- [ ] AC1. `import_json(store, text)` stores every note of an exported document; any invalid note raises `NoteError` and stores nothing at all. (test)' "AC10 T05's criterion is unchanged"
assert_eq "" "$(grep -l "may not be merged" "$SANDBOX"/c1/issues/* | grep -v T05 || true)" "AC10 no other task changed"

finish
