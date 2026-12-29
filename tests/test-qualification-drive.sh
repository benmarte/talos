#!/usr/bin/env bash
# test-qualification-drive.sh -- qualification/drive.py runs a plan's sessions
# unattended, checkpoints every transition and resumes. Offline: fake talos, gh,
# ps and lsof; the target is a local repo with a fake GitHub origin.
#   AC1 a live run in another Talos home, or an unreadable home, keeps every session waiting; past
#       --max-wait the driver pauses (exit 3) with the reason in the checkpoint, and resumes when clear
#   AC2 an unattended run prepares each attempt once (branch from trial_base, labels, twelve assigned
#       issues), runs one lane per arm lane, collects every session and writes the verdict
#   AC3 a lane that stops on a provider wait invalidates the attempt; the retry gets its own base and label
#   AC4 a driver killed mid-session is recovered on resume: its lanes are stopped through run --stop,
#       the trial config is restored and the attempt is invalid (driver-lost), never collected
#   AC5 a foreign `talos run` driver appearing mid-session invalidates the attempt (interference); a
#       session out of attempts is abandoned, and the next one waits for the driver to go
#   AC6 only the trial home's config is written and it is restored byte for byte; ~/.talos never appears
#   AC7 install-home fills the trial home from the candidate with HOME and the Claude dir sandboxed; the
#       preflight refuses, before any branch or issue exists and again on resume: a non-subscription or
#       non-first-party Claude login, a changed or missing home asset, and a base or label the
#       effective config resolves differently from the attempt's
#   AC8 the session sets issues.max_parallel to the arm's lane count, so every lane works under the
#       lease cap (L4 and L8); the preflight refuses an effective cap below it (a profile ceiling),
#       TALOS_RESOURCE_SLOTS and a lane home left by an earlier attempt, before any GitHub write; a lane
#       stopped on `cap` is a harness fault: the driver pauses with no quota wait, the attempt does not
#       count, and an attempt the old driver filed as `provider-wait reason=cap` is read the same way;
#       lanes run with PYTHONDONTWRITEBYTECODE=1
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
TRIAL="$TALOS_ROOT/qualification/trial.py"
DRIVE="$TALOS_ROOT/qualification/drive.py"
REAL="$(cd "$SANDBOX" && pwd -P)"
ROOT="$REAL/qual"
TARGET="$ROOT/target"
BIN="$REAL/bin"
OTHER="$REAL/other-home"
GHSTATE="$REAL/gh"
mkdir -p "$ROOT/home" "$BIN" "$OTHER/runs.d" "$GHSTATE" "$REAL/userhome"
G="-c user.name=t -c user.email=t@example.invalid"

git init -q "$TARGET"
printf '# t\n' > "$TARGET/README.md"
git -C "$TARGET" add -A && git -C "$TARGET" $G commit -qm baseline
BASELINE="$(git -C "$TARGET" rev-parse HEAD)"
printf 'seed\n' > "$TARGET/seed.txt"
git -C "$TARGET" add -A && git -C "$TARGET" $G commit -qm seed
TRIAL_BASE="$(git -C "$TARGET" rev-parse HEAD)"
git -C "$TARGET" branch -M main
git -C "$TARGET" remote add origin https://github.com/acme/qual-fixture.git
printf '{"main": "%s"}\n' "$TRIAL_BASE" > "$GHSTATE/refs.json"
printf '{"repo":"acme/qual-fixture","target":"%s","trial_root":"%s","baseline":"%s","trial_base":"%s","base_branch":"main"}\n' \
  "$TARGET" "$ROOT" "$BASELINE" "$TRIAL_BASE" > "$ROOT/target.json"
printf '{"agents":{"model":"claude-sonnet-5-5"}}\n' > "$ROOT/home/talos.pipeline.json"
HOME_SHA="$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")"
python3 -I "$TRIAL" corpus --out "$ROOT/corpus" >/dev/null
python3 -I "$TRIAL" plan --out "$ROOT/plan.json" --pairs 2 --window 0.03 --follow 0.3 >/dev/null

cat > "$BIN/talos" <<'EOF'
#!/usr/bin/env python3
import json, os, subprocess, sys, time
a, home = sys.argv[1:], os.environ.get("TALOS_HOME", "")
runs = os.path.join(home, "runs.d")
def cfg():
    try:
        return json.load(open(os.path.join(home, "talos.pipeline.json")))
    except OSError:
        return {}
if a[:2] == ["config", "--dump"]:
    sys.stdout.write("agents.runner\0claude\0agents.model\0claude-sonnet-5-5\0")
elif a[:1] == ["install"]:
    import shutil
    with open(os.path.join(os.environ["HOME"], "install-env.txt"), "w") as f:
        f.write("%s %s\n" % (os.environ["HOME"], os.environ["CLAUDE_CONFIG_DIR"]))
    for d in ("bin", "agents", "skills/pipeline"):
        os.makedirs(os.path.join(home, d), exist_ok=True)
    shutil.copy2(os.path.realpath(sys.argv[0]), os.path.join(home, "bin", "talos"))
    for r in ("validator", "pm", "designer", "planner", "developer", "reviewer", "security", "adversarial", "qa", "docs"):
        open(os.path.join(home, "agents", r + ".md"), "w").write("# " + r + "\n")
    open(os.path.join(home, "skills", "pipeline", "SKILL.md"), "w").write("# pipeline\n")
elif a[:3] == ["config", "get", "base_branch"]:
    print(os.environ.get("FAKE_BASE_OVERRIDE") or os.environ.get("PIPELINE_BASE_BRANCH", "main"))
elif a[:3] == ["config", "get", "issues.label_filter"]:
    print(os.environ.get("FAKE_LABEL_OVERRIDE") or os.environ.get("PIPELINE_LABEL_FILTER", "pipeline:ready"))
elif a[:3] == ["config", "get", "run.lanes_dir"]:
    print(cfg().get("run", {}).get("lanes_dir", ""))
elif a[:3] == ["config", "get", "issues.max_parallel"]:
    # The real default is 1; FAKE_PARALLEL_CAP stands for an active profile's ceiling.
    print(os.environ.get("FAKE_PARALLEL_CAP") or cfg().get("issues", {}).get("max_parallel", 1))
elif a[:2] == ["config", "get"]:
    sec, key = a[2].split(".", 1)
    v = cfg().get(sec, {}).get(key)
    if v is None:
        sys.exit(1)
    print(v)
elif a[:2] == ["agents", "--resolve"]:
    print("runner=claude runner_cmd= model=claude-sonnet-5-5 effort= fallback=")
elif a[:2] == ["throughput", "report"]:
    print(json.dumps({"engineering": {"per_hour": 2.0, "first_pass_yield": 1.0}, "delivered": {"per_hour": 1.0},
                      "all_attempts": {"tokens_per_completed_issue": 100}, "failures": {"product_failures": 0},
                      "backlog": {"eligible": 0}}))
elif a[:2] == ["run", "--list"]:
    rows = []
    for name in sorted(os.listdir(runs)) if os.path.isdir(runs) else []:
        try:
            rows.append(json.load(open(os.path.join(runs, name))))
        except (OSError, ValueError):
            pass
    print(json.dumps(rows))
elif a[:2] == ["run", "--stop"]:
    open(os.path.join(home, "stop." + a[2]), "w").close()
elif a[:1] == ["run"] and "--refill" in a:
    once = os.environ.get("FAKE_QUOTA_ONCE")
    if once and not os.path.exists(once):
        open(once, "w").close()
        print("stop action=wait reason=provider-quota")
        sys.exit(0)
    cap = os.environ.get("FAKE_CAP_ONCE")
    if cap and not os.path.exists(cap):
        open(cap, "w").close()
        print("stop action=wait reason=cap held=1,2")
        sys.exit(0)
    # The router's issue-lease cap: at most issues.max_parallel lanes hold work.
    slots, mine = os.path.join(home, "slots.d"), None
    os.makedirs(slots, exist_ok=True)
    for i in range(1, int(cfg().get("issues", {}).get("max_parallel", 1)) + 1):
        try:
            os.close(os.open(os.path.join(slots, str(i)), os.O_CREAT | os.O_EXCL | os.O_WRONLY))
            mine = os.path.join(slots, str(i))
            break
        except FileExistsError:
            pass
    if mine is None:
        print("stop action=wait reason=cap held=%s" % ",".join(sorted(os.listdir(slots))))
        sys.exit(0)
    with open(os.path.join(home, "lane-env.log"), "a") as f:
        f.write("%s\n" % os.environ.get("PYTHONDONTWRITEBYTECODE", "-"))
    os.makedirs(runs, exist_ok=True)
    rid = "r%d" % os.getpid()
    rec = os.path.join(runs, rid + ".json")
    json.dump({"id": rid, "status": "Running", "result": "", "worktree": os.getcwd()}, open(rec, "w"))
    with open(os.path.join(home, "launches.log"), "a") as f:
        f.write("%s %s %s\n" % (os.environ.get("PIPELINE_BASE_BRANCH"), os.environ.get("PIPELINE_LABEL_FILTER"), a[a.index("--refill") + 1]))
    common = subprocess.run(["git", "rev-parse", "--path-format=absolute", "--git-common-dir"], capture_output=True, text=True).stdout.strip()
    os.makedirs(os.path.join(common, "talos"), exist_ok=True)
    end, stopped = time.time() + float(os.environ.get("FAKE_LANE_SECONDS", "1")), False
    while time.time() < end:
        if os.path.exists(os.path.join(home, "stop." + rid)):
            stopped = True
            break
        time.sleep(0.05)
    with open(os.path.join(common, "talos", "events.jsonl"), "a") as f:
        f.write(json.dumps({"event": "stage_complete", "role": "developer", "repo": "acme/qual-fixture", "duration_s": 1,
                            "tokens": 10, "prompt_bytes": 100,
                            "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}) + "\n")
    os.remove(rec)
    os.remove(mine)
    print("stop reason=%s" % ("stop-requested" if stopped else "none"))
else:
    sys.exit(2)
EOF
cat > "$BIN/gh" <<'EOF'
#!/usr/bin/env python3
import json, os, sys
a, st = sys.argv[1:], os.environ["GHSTATE"]
def load(name, empty):
    p = os.path.join(st, name)
    return json.load(open(p)) if os.path.exists(p) else empty
def save(name, doc):
    json.dump(doc, open(os.path.join(st, name), "w"))
def flag(name):
    return [a[i + 1] for i, x in enumerate(a) if x == name]
if a[0] == "api":
    path = next(x for x in a if x.startswith("repos/"))
    if "-X" in a:
        f = dict(v.split("=", 1) for v in flag("-f"))
        refs = load("refs.json", {})
        refs[f["ref"][len("refs/heads/"):]] = f["sha"]
        save("refs.json", refs)
    elif path == "repos/acme/qual-fixture":
        print('{"full_name":"acme/qual-fixture","private":true,"visibility":"private"}')
    elif path.endswith("/actions/permissions/workflow"):
        print('{"default_workflow_permissions":"read","can_approve_pull_request_reviews":false}')
    elif "/actions/" in path or path.endswith("/environments"):
        print('{"total_count":0}')
    elif "/git/ref/heads/" in path:
        b = path.split("/git/ref/heads/", 1)[1]
        refs = load("refs.json", {})
        if b not in refs:
            sys.stderr.write("gh: Not Found (HTTP 404)\n")
            sys.exit(1)
        print(json.dumps({"object": {"sha": refs[b]}}))
    else:
        sys.exit(1)
elif a[:2] == ["label", "list"]:
    print(json.dumps([{"name": n} for n in load("labels.json", [])]))
elif a[:2] == ["label", "create"]:
    save("labels.json", load("labels.json", []) + [a[2]])
elif a[:2] == ["issue", "list"]:
    want = flag("--label")[0]
    print(json.dumps([{"number": i["number"], "title": i["title"]} for i in load("issues.json", []) if want in i["labels"]]))
elif a[:2] == ["issue", "create"]:
    issues = load("issues.json", [])
    n = len(issues) + 1
    issues.append({"number": n, "title": flag("--title")[0], "labels": flag("--label"), "assignee": flag("--assignee")[0]})
    save("issues.json", issues)
    print("https://github.com/acme/qual-fixture/issues/%d" % n)
else:
    sys.exit(1)
EOF
cat > "$BIN/claude" <<'EOF'
#!/bin/sh
case "${FAKE_AUTH:-ok}" in
  ok) echo '{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"max","email":"a@example.invalid"}' ;;
  console) echo '{"loggedIn":true,"authMethod":"console","apiProvider":"firstParty"}' ;;
  bedrock) echo '{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"bedrock","subscriptionType":"max"}' ;;
  out) echo '{"loggedIn":false}' ;;
esac
EOF
cat > "$BIN/ps" <<'EOF'
#!/bin/sh
[ -f "${FAKE_PS:-/nonexistent}" ] && cat "$FAKE_PS"
exit 0
EOF
cat > "$BIN/lsof" <<'EOF'
#!/bin/sh
printf 'p1\nn/elsewhere\n'
EOF
chmod 755 "$BIN"/*

PY_DIR="$(dirname "$(command -v python3)")"; GIT_DIR_BIN="$(dirname "$(command -v git)")"
drive() {  # [env...] -- drive args; sets OUT RC
  local envs=(GHSTATE="$GHSTATE")
  while [ "$1" != "--" ]; do envs+=("$1"); shift; done; shift
  OUT="$(env -i PATH="$BIN:/usr/bin:/bin:$GIT_DIR_BIN:$PY_DIR" HOME="$REAL/userhome" TALOS_HOME="$ROOT/home" \
    FAKE_PS="$REAL/ps.txt" "${envs[@]}" \
    python3 -I "$DRIVE" --config "$ROOT/target.json" --plan "$ROOT/plan.json" --corpus "$ROOT/corpus" \
    --talos "$ROOT/home/bin/talos" --other-home "$OTHER" --poll 0.2 --stop-grace 0.2 --quota-wait 0 "$@" 2>&1)"
  RC=$?
}
state() { python3 -I -c "import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))" "$1/state.json" "$2"; }
until_state() {  # dir expr: wait (bounded, 30 s) until the checkpoint makes expr true
  local i=0
  while [ $i -lt 150 ]; do
    [ -f "$1/state.json" ] && [ "$(state "$1" "$2" 2>/dev/null)" = "True" ] && return 0
    i=$((i + 1)); sleep 0.2
  done
  return 1
}

# AC7 install-home --------------------------------------------------------------
OUT="$(env -i PATH="$BIN:/usr/bin:/bin:$GIT_DIR_BIN:$PY_DIR" HOME="$REAL/userhome" TALOS_HOME="$ROOT/home" \
  python3 -I "$TRIAL" install-home --config "$ROOT/target.json" --talos "$BIN/talos" 2>&1)"
assert_contains "$OUT" "trial: install-home=$ROOT/home roles=10" "AC7 install-home fills the trial home ($OUT)"
assert_eq "$ROOT/install-sandbox $ROOT/install-sandbox/claude" "$(cat "$ROOT/install-sandbox/install-env.txt")" "AC7 the installer saw only sandboxed HOME and Claude dir"
HOME_SHA="$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")"

# AC1 -------------------------------------------------------------------------
A="$ROOT/drive-a"
printf '{"id":"x1","status":"Running","result":""}' > "$OTHER/runs.d/x1.json"
drive -- --state "$A" --max-wait 0.01
assert_exit_code 3 "$RC" "AC1 a live run elsewhere pauses the driver"
assert_contains "$OUT" "paused other-runs other-runs home=1 live=1" "AC1 the pause names the busy home by number"
assert_eq "other-runs home=1 live=1" "$(state "$A" 'd["waiting"]["reason"]')" "AC1 the reason is in the checkpoint"
assert_eq "[]" "$(state "$A" 'd["sessions"]["s01"]["attempts"][0].get("issues", [])')" "AC1 nothing was filed while waiting"
rm -f "$OTHER/runs.d/x1.json"
printf 'not json' > "$OTHER/runs.d/bad.json"; chmod 000 "$OTHER/runs.d"
drive -- --state "$A" --max-wait 0.01
chmod 755 "$OTHER/runs.d"; rm -f "$OTHER/runs.d/bad.json"
assert_contains "$OUT" "paused other-runs" "AC1 an unreadable home is busy, not clear"

# AC7 preflight before any GitHub write (and on every resume) -------------------
writes() { printf '%s %s' "$(test -f "$GHSTATE/issues.json" && echo issues || echo no-issues)" "$(python3 -I -c 'import json,sys; print(sorted(json.load(open(sys.argv[1]))))' "$GHSTATE/refs.json")"; }
for case in "FAKE_AUTH=console|claude-auth-not-subscription" "FAKE_AUTH=bedrock|claude-provider-not-first-party" \
            "FAKE_AUTH=out|claude-not-logged-in" "FAKE_LABEL_OVERRIDE=pipeline:ready|effective-config-mismatch key=issues.label_filter want=trial:s01" \
            "FAKE_BASE_OVERRIDE=main|effective-config-mismatch key=base_branch want=trial/s01" "ANTHROPIC_API_KEY=k|paid-route-env" \
            "FAKE_PARALLEL_CAP=1|arm-mismatch key=issues.max_parallel want=4" "TALOS_RESOURCE_SLOTS=provider=1|resource-slots-env"; do
  drive "${case%%|*}" -- --state "$A" --max-wait 0.01
  assert_contains "$OUT" "stop reason=${case#*|}" "AC7 preflight refuses ${case%%=*}"
  assert_eq "no-issues ['main']" "$(writes)" "AC7 nothing written to GitHub after ${case%%=*}"
done
printf '# changed\n' > "$ROOT/home/agents/qa.md"
drive -- --state "$A" --max-wait 0.01
assert_contains "$OUT" "paused stop reason=home-assets-changed since install-home: agents/qa.md" "AC7 a changed role profile refused"
printf '# qa\n' > "$ROOT/home/agents/qa.md"
mv "$ROOT/home/skills/pipeline/SKILL.md" "$REAL/skill.bak"
drive -- --state "$A" --max-wait 0.01
assert_contains "$OUT" "paused stop reason=home-assets-missing" "AC7 a missing playbook refused"
mv "$REAL/skill.bak" "$ROOT/home/skills/pipeline/SKILL.md"
mkdir -p "$ROOT/target-lane-1" && touch "$ROOT/target-lane-1/.talos-lane-home"
drive -- --state "$A" --max-wait 0.01
assert_contains "$OUT" "paused stop reason=lane-homes-left names=target-lane-1" "AC8 a lane home left by an earlier attempt refused"
rm -rf "${ROOT:?}/target-lane-1"
assert_eq "no-issues ['main']" "$(writes)" "AC7 still nothing written to GitHub"
assert_eq "$HOME_SHA" "$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")" "AC7 every refusal restored the trial config"

# AC2 + AC3 -------------------------------------------------------------------
drive FAKE_QUOTA_ONCE="$REAL/quota-once" -- --state "$A" --max-wait 0.01
assert_exit_code 0 "$RC" "AC2 the plan runs to the end unattended ($(printf '%s' "$OUT" | tail -2))"
assert_contains "$OUT" "finished sessions=8 collected=8 abandoned=0" "AC2 every session collected"
assert_contains "$(state "$A" 'd["sessions"]["s01"]["attempts"][0]["reason"]')" "provider-wait reason=provider-quota lane=" "AC3 a provider wait invalidates the attempt"
assert_eq "trial/s01-a2 trial:s01-a2 collected" "$(state "$A" '" ".join(d["sessions"]["s01"]["attempts"][1][k] for k in ("base","label","status"))')" "AC3 the retry has its own base and label"
assert_eq "False" "$(state "$A" 'any("a2" in str(d["sessions"][s]["attempts"]) for s in d["sessions"] if s != "s01")')" "AC3 other sessions needed no retry"
ISSUES="$(python3 -I -c 'import json,sys; i=json.load(open(sys.argv[1])); print(len(i), len({(x["title"], tuple(x["labels"])) for x in i}), all(x["assignee"]=="@me" for x in i))' "$GHSTATE/issues.json")"
assert_eq "108 108 True" "$ISSUES" "AC2 twelve assigned issues per attempt (9 attempts), none filed twice"
assert_eq "$TRIAL_BASE" "$(python3 -I -c 'import json,sys; r=json.load(open(sys.argv[1])); print(r["trial/s05"])' "$GHSTATE/refs.json")" "AC2 each base branch starts at trial_base"
L4="$(grep -c '^trial/s01-a2 ' "$ROOT/home/launches.log")"; L8="$(grep -c '^trial/s02 ' "$ROOT/home/launches.log")"
assert_eq "4 8" "$L4 $L8" "AC2 one lane per arm lane (L4 then L8)"
assert_eq "" "$(grep -rh 'reason=cap' "$A"/s0*/ || true)" "AC8 no lane stopped on the lease cap"
assert_eq "1" "$(sort -u "$ROOT/home/lane-env.log")" "AC8 every lane ran with PYTHONDONTWRITEBYTECODE=1"
assert_eq 8 "$(ls -d "$A"/results/s?? | wc -l | tr -d ' ')" "AC2 eight collected sessions"
assert_contains "$(cat "$A/results/verdict.json")" '"defaults_changed": false' "AC2 the verdict is written, advice only"
drive -- --state "$A" --max-wait 0.01
assert_contains "$OUT" "finished sessions=8 collected=8" "AC2 a rerun after the end changes nothing"
assert_eq 108 "$(python3 -I -c 'import json,sys; print(len(json.load(open(sys.argv[1]))))' "$GHSTATE/issues.json")" "AC2 the rerun filed nothing"
assert_eq "$HOME_SHA" "$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")" "AC6 trial config restored byte for byte"
[ -e "$REAL/userhome/.talos" ]; assert_exit_code 1 $? "AC6 ~/.talos never created"
assert_eq "" "$(ls "$TALOS_ROOT/qualification" | grep __pycache__ || true)" "AC6 no bytecode left in the checkout"

# AC8 a lane stopped on the lease cap is a harness fault ---------------------------
C="$ROOT/drive-c"
drive FAKE_CAP_ONCE="$REAL/cap-once" -- --state "$C" --max-attempts 1 --max-wait 0.01
assert_exit_code 3 "$RC" "AC8 a lane on cap pauses the driver"
assert_contains "$OUT" "paused stop reason=harness-fault harness-fault reason=cap lane=" "AC8 the pause names the harness fault"
assert_contains "$OUT" "held=1,2; not retried" "AC8 the pause names the held issues"
assert_eq "invalid False" "$(state "$C" 'd["sessions"]["s01"]["attempts"][0]["status"]+" "+str("resume_after" in d["sessions"]["s01"]["attempts"][0])')" "AC8 the attempt is invalid with no quota wait"
assert_eq "1" "$(state "$C" 'len(d["sessions"]["s01"]["attempts"])')" "AC8 no new attempt until rerun"
assert_eq "$HOME_SHA" "$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")" "AC8 the trial config restored after the fault"
python3 -I - "$C/state.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
d["sessions"]["s01"]["attempts"][0]["reason"] = "provider-wait reason=cap lane=4"  # as the old driver filed it
d.pop("paused", None)
json.dump(d, open(sys.argv[1], "w"))
PY
drive -- --state "$C" --max-attempts 1 --max-wait 0.01
assert_exit_code 0 "$RC" "AC8 the rerun completes ($(printf '%s' "$OUT" | tail -1))"
assert_eq "trial/s01-a2 collected" "$(state "$C" '" ".join(d["sessions"]["s01"]["attempts"][1][k] for k in ("base","status"))')" "AC8 an old cap provider-wait is not counted against --max-attempts 1"
assert_eq "False" "$(state "$C" 'str("resume_after" in d["sessions"]["s01"]["attempts"][0])')" "AC8 an old cap provider-wait gets no quota wait"
assert_eq "$HOME_SHA" "$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")" "AC8 restored after the rerun"

# AC4 + AC5 -------------------------------------------------------------------
B="$ROOT/drive-b"
drive FAKE_LANE_SECONDS=60 -- --state "$B" --detach
PID="$(printf '%s' "$OUT" | sed -n 's/.*drive pid=\([0-9]*\).*/\1/p')"
until_state "$B" 'd["sessions"]["s01"]["attempts"][0]["status"] == "running" and len(d["sessions"]["s01"]["attempts"][0]["lanes"]) == 4'
assert_exit_code 0 $? "AC4 the detached driver reached a running session"
i=0; while [ "$(ls "$ROOT/home/runs.d" | wc -l | tr -d ' ')" -lt 4 ] && [ $i -lt 100 ]; do i=$((i + 1)); sleep 0.1; done
kill -9 "$PID"
assert_eq 4 "$(ls "$ROOT/home/runs.d" | wc -l | tr -d ' ')" "AC4 its four lanes outlive it"
drive FAKE_LANE_SECONDS=60 -- --state "$B" --max-wait 0.02 --detach
until_state "$B" 'd["sessions"]["s01"]["attempts"][-1]["status"] == "running" and len(d["sessions"]["s01"]["attempts"]) == 2'
assert_exit_code 0 $? "AC4 the resumed driver started a second attempt"
assert_eq "invalid driver-lost" "$(state "$B" '" ".join(d["sessions"]["s01"]["attempts"][0][k] for k in ("status","reason"))')" "AC4 the lost attempt is invalid, not collected"
OLD="$(state "$B" '" ".join(str(l["pid"]) for l in d["sessions"]["s01"]["attempts"][0]["lanes"])')"
ALIVE=0; for p in $OLD; do kill -0 "$p" 2>/dev/null && ALIVE=$((ALIVE + 1)); done
assert_eq 0 "$ALIVE" "AC4 the lost attempt's lanes were stopped"
printf '99999 1 /opt/other/talos run --lane auto\n' > "$REAL/ps.txt"
until_state "$B" 'd["sessions"]["s01"]["status"] == "abandoned" and "waiting" in d'
assert_exit_code 0 $? "AC5 interference ended the attempt and the session"
assert_contains "$(state "$B" 'd["sessions"]["s01"]["attempts"][1]["reason"]')" "interference other-drivers count=1" "AC5 the reason names a foreign driver"
assert_eq "other-drivers count=1" "$(state "$B" 'd["waiting"]["reason"]')" "AC5 the next session waits for it"
until_state "$B" '"paused" in d or d.get("waiting", {}).get("reason")' >/dev/null
rm -f "$REAL/ps.txt"
assert_eq "$HOME_SHA" "$(shasum -a 256 < "$ROOT/home/talos.pipeline.json")" "AC6 restored after recovery and interference"
for f in "$ROOT"/home/runs.d/*.json; do [ -e "$f" ] && touch "$ROOT/home/stop.$(basename "$f" .json)"; done
pkill -f "$DRIVE" 2>/dev/null || true

finish
